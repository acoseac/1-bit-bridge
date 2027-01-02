// Package api implements the HTTP/2 handlers for the v1 wire protocol (see
// PROTOCOL.md at the repo root).
//
// v1 endpoints exposed by this package:
//
//	GET /v1/health              — no auth, liveness / pairing probe
//	GET /v1/list                — directory listing (authed)
//	GET /v1/stat                — file metadata (authed)
//	GET /v1/read                — byte-range read; Range header required (authed)
//	GET /v1/download            — full-file streaming download (authed)
//	GET /v1/manifest            — library track manifest (authed)
//	GET /v1/artwork/{mbid}      — album artwork blob (authed)
//	GET /v1/artist-image/{mbid} — artist portrait by MusicBrainz ID (authed)
//
// Pairing itself is handled by the admin console (see internal/admin),
// not by a /v1 endpoint — the iOS client posts the bearer token and
// pinned fingerprint to the admin host once, then talks to /v1 only.
//
// Every response carries the X-Bridge-Protocol header. Authenticated
// endpoints run through the authed() middleware, which requires
// Authorization: Bearer <token> and validates via the auth.Store.
package api

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/admin"
	"github.com/acoseac/1-bit-bridge/internal/advertise"
	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/directmedia"
	"github.com/acoseac/1-bit-bridge/internal/formatgate"
	bridgefs "github.com/acoseac/1-bit-bridge/internal/fs"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/logging"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/pairing"
	"github.com/acoseac/1-bit-bridge/internal/upnpproxy"
	"github.com/acoseac/1-bit-bridge/internal/version"
)

// ManifestPage is the typed JSON-serializable shape returned by
// `BuildManifestPage`. Aliased to `manifest.Manifest` so the wire
// shape stays defined in exactly one place; the alias keeps the
// `api` package's interface contract type-safe without forcing
// callers to learn about `internal/manifest`.
//
// The `internal/api → internal/manifest` import is unidirectional:
// manifest never imports api (the existing `VariantLookup` /
// `VariantRecord` mirror pattern at api.go:105 / provider.go:26 is
// what defends the OTHER direction; `Manifest` doesn't need a
// mirror because nothing in manifest reaches into api for it).
type ManifestPage = manifest.Manifest

var logger = logging.Component("api")

// headerContentEncoding is the canonical HTTP header name written and
// deleted across the manifest gzip negotiation path. Extracted to
// satisfy SonarCloud go:S1192; the value is fixed by RFC 7231 §3.1.2.2.
const headerContentEncoding = "Content-Encoding"
const headerContentType = "Content-Type"
const contentTypeJSON = "application/json; charset=utf-8"

// manifestGzipPool reuses gzip.Writer instances across concurrent
// /v1/manifest requests. `gzip.NewWriter` allocates a ~256 KB
// LZ77 window buffer per call; under high concurrency (many iOS
// clients hitting album-sync at the same time) the per-request
// allocation cost is measurable in heap pressure AND GC pauses.
// Pool keeps the buffers warm.
//
// Lifecycle contract (see manifestHandler for the live usage):
//
//  1. Get → returns either a fresh writer (cold path, first request)
//     or a previously-Put one (warm path).
//  2. Reset(w) → re-binds the writer to the new ResponseWriter. MUST
//     come before any Write call; otherwise the gzip framing would
//     stream into whatever ResponseWriter the previous user had.
//  3. Write through the writer.
//  4. Close → writes the gzip trailer (CRC + ISIZE). MUST run
//     before Put or the response is truncated mid-trailer.
//  5. Put → returns the writer to the pool.
//
// `Close()` may fail when the client has disconnected mid-response
// (broken pipe writing the trailer). The writer's INTERNAL state
// is still clean — the next `Reset(w2)` re-binds cleanly to a
// fresh writer. Log the close error at debug per the same
// convention as writeJSON's encoder discard. The defer in
// manifestHandler runs Put unconditionally so a panic mid-stream
// (rare; the inner WriteManifest catches its own SQLite errors)
// still returns the buffer.
var manifestGzipPool = sync.Pool{
	New: func() any {
		// io.Discard as a sentinel target — every consumer calls
		// Reset(realWriter) immediately after Get, so the
		// io.Discard binding is never actually written to. NewWriter
		// requires a non-nil io.Writer at construction time.
		return gzip.NewWriter(io.Discard)
	},
}

// Server owns the http.Handler and the per-request state it needs.
type Server struct {
	cfgHolder              *config.RuntimeConfig
	store                  *auth.Store
	resolver               *bridgefs.Resolver
	manifest               ManifestProvider
	artworkDirs            ArtworkDirProvider
	mbidProbe              MBIDProbe
	enrichmentEnabled      func() bool
	deezerEnabled          func() bool
	updater                UpdaterStatus
	sessions               SessionTracker
	pairing                *pairing.Store
	pairingRateLimiter     *pairingRateLimiter          // POST /v1/pairing/requests: every request draws from it
	redeemRateLimiter      *pairingRateLimiter          // POST /v1/pairing/redeem: only its refusals do
	pairingCodes           PairingCodeTaker             // nil unless WithPairingCodes wired; POST /v1/pairing/redeem 404s without it
	certNotAfter           time.Time                    // zero when not wired (test harnesses)
	leCertNotAfterProvider func() time.Time             // public-mode autocert; nil unless WithLECertExpiry wired
	demoMode               bool                         // read-only demo posture; /v1/health advertises `demoMode`
	syncEvents             bool                         // favorites.changed, playlists.changed and library.changed are published
	variantStore           VariantStore                 // nil unless WithUpscale wired one; production wires it whatever the gate says
	directMedia            *directmedia.Guard           // nil unless WithDirectMedia wired it: direct media on at serve's start
	mediaResolver          *directmedia.Resolver        // nil unless the resolver was on at serve's start: POST /v1/media-url, directMediaV1
	afterResolve           func()                       // a test's: run between serveFile's and mediaURL's resolution and what follows it
	pairingStreamStep      atomic.Pointer[func(string)] // a test's: run before pairingEvents' "subscription" and before its "second look"
	upnpRouting            UPnPRoutingLookup            // nil unless WithUPnPRouting wired (UPnP upstream feature)
	upnpHostResolver       UPnPServerHostResolver       // nil unless WithUPnPHostResolver wired (UPnP upstream feature)
	upnpProxy              *upnpproxy.Proxy             // cached after both halves are wired; nil otherwise. See refreshUPnPProxy.
	upnpPublicProvider     UPnPUpstreamPublicProvider   // nil unless WithUPnPUpstreamPublicProvider wired (UPnP upstream advertisement on /v1/health)
	variantDeleter         VariantDeleter               // nil unless WithVariantDeleter wired (variant-lifecycle delete)
	inflightDropper        InflightDropper              // nil unless WithInflightDropper wired (transcode pool dedup)
	staleRendition         StaleRenditionFunc           // nil unless WithStaleRendition wired: told of every 410 variant_stale
	upscaleEnabled         func() bool                  // LIVE; mirrors cfg.Upscale.Enabled AND the sox probe
	carPlayOptimizeEnabled func() bool                  // LIVE predicate; gated AND-wise on upscaleEnabled by the wiring layer
	dsdRenderEnabled       func() bool                  // LIVE predicate: the DSD-render caps (operator flag ∧ ffmpeg decoders), gated AND-wise on upscaleEnabled by the wiring layer
	dlnaEnabled            atomic.Bool                  // the opt-in LAN-only DLNA MediaServer runs; serve may set it while requests are answered (B1981)
	rendererDiscovery      atomicRendererDiscoveryCache // nil unless WithRendererDiscovery wired — opt-in SSDP MediaRenderer cache for /v1/renderers
	upscaleEnqueuer        UpscaleEnqueuer              // nil unless WithUpscaleEnqueuer wired (Phase 2.5)
	walkableRootForTest    func(string) (string, error) // nil in production; a test's stand-in for fsutil.WalkableRoot (folderWalkPath)
	upscaleStatsProvider   UpscaleStatsProvider         // nil unless WithUpscaleStats wired (v1.2 management UI)
	analysisStore          AnalysisStore                // nil unless WithAnalysis wired one — /v1/waveform lookup; production wires it whatever the gate says
	lyricsStore            LyricsStore                  // nil unless WithLyrics wired — /v1/lyrics lookup + the "lyrics" health flag
	analysisEnabled        func() bool                  // LIVE; mirrors cfg.Analysis.Enabled AND the sox probe — gates the "waveform" health feature flag
	analysisStatsProvider  AnalysisStatsProvider        // nil unless WithAnalysisStats wired — /v1/analysis/stats
	batchCoordinator       BatchCoordinator             // nil unless WithBatchCoordinator wired (v1.3 operator-driven upscale)
	eventBroker            *eventBroker                 // nil disables /v1/events (back-compat for test harnesses); wired once at startup, see StartEventBroker
	eventStreamsEnd        context.Context              // nil in tests; serve sets it to the context the stop cancels. Only the event streams select on it.
	bookletStore           BookletStore                 // nil unless WithBooklets wired — /v1/booklet availability lookups
	bookletDir             string                       // on-disk PDF cache dir (WithBooklets)
	bookletNudge           func(mbid string)            // optional fetch-priority nudge for the 202 path (WithBooklets)
	manifestRateLimiter    *tokenRateLimiter            // per-token-ID token-bucket for /v1/manifest
	writeRateLimiter       *tokenRateLimiter            // per-token-ID token-bucket for every mutating route
	searchRateLimiter      *tokenRateLimiter            // per-token-ID token-bucket for /v1/search
	reachability           *reachabilityCache           // per-root probe TTL cache used by /v1/list, /v1/stat, /v1/health
	healthCounts           *healthCountsCache           // TTL cache for /v1/health scan-state COUNT(*) scans
	publicServers          *publicServersCache          // TTL cache for /v1/health UPnP upstream per-server COUNT(*) scans
	endpointsCache         *endpointsCache              // TTL cache for /v1/health advertised-endpoint interface walk
	fingerprint            string
	localOutputs           *localOutputs
	// bridgeOutput is serve's player as GET /v1/outputs lists it (B470 PR
	// 5b, WithBridgeOutput); nil lists none. Set before serving.
	bridgeOutput BridgeOutput
	// bridgeDSDChoice is serve's player as PUT /v1/outputs/{id}/dsd writes
	// its DAC's DSD choice through it (B728 B9 PR 3, WithBridgeDSDChoice); nil
	// serves no write. dsdChoiceTimeout, when set, is that route's budget in
	// place of dsdChoiceBudget's ten seconds: a test's, on this server alone.
	// Both set before serving.
	bridgeDSDChoice  BridgeDSDChoice
	dsdChoiceTimeout time.Duration
	startedAt        time.Time

	// clockNow is the clock GET /v1/smart-playlists reads (now): the
	// Christmas family's window and the time-of-day hour are both taken
	// from one reading of it. Nil is time.Now; a test sets a fixed
	// instant before the server serves anything.
	clockNow func() time.Time

	// certIPs are the IP addresses the certificate this bridge minted and
	// serves names (WithCertifiedAddrs, backlog B457): the interface walk
	// publishes an IPv6 address only while it is one of them, and an IPv4
	// address either way. Nil publishes the walk whole. Set before
	// serving, read-only after.
	certIPs map[netip.Addr]bool
	// heldBack says once per address that the walk left one out.
	heldBack heldBackLog

	// openDir opens the directory /v1/list lists (openListDir). New sets
	// it to fsutil.OpenDir; a test wraps it to change the directory inside
	// the window between the resolver's stat and the open, which no fixture
	// on disk can reach. Per server, never a package var, so no other
	// test's server sees it.
	openDir func(string) (*os.File, error)

	// deviceRegistrar binds the client's durable X-Device-Token recovery
	// token to the auth token currently presenting it. Nil unless
	// WithDeviceRegistrar is wired (test harnesses leave it nil). The
	// authed wrapper calls it at most once per (device,token) per
	// deviceRegistrarTTL via the in-memory debounce below, so the
	// single-row SQLite upsert stays off the per-request hot path in the
	// steady state. *manifest.Store satisfies the interface in production.
	deviceRegistrar DeviceRegistrar
	deviceSeenMu    sync.Mutex
	deviceSeen      map[string]deviceSeenEntry
	deviceInflight  map[deviceInflightKey]struct{} // (device,token) upserts in flight (stampede guard)

	// favoritesStore backs the /v1/favorites backup endpoints + the
	// "favorites" health-feature flag. Nil unless WithFavoritesStore
	// wired it (production passes the manifest store).
	favoritesStore FavoritesStore

	// playlistStore backs the /v1/playlists backup endpoints + the
	// "playlistBackup" health-feature flag. Nil unless WithPlaylistStore
	// is wired; when nil the routes return 404 (feature-off) and the flag
	// is omitted. *manifest.Store satisfies it in production.
	playlistStore PlaylistStore

	// playlistFileStore backs GET /v1/playlist-files + the "playlistFiles"
	// and "playlistFilesPaged" health-feature flags (backlogs B431, B442):
	// the playlist files the scanner read from the library, read-only. Nil unless WithPlaylistFileStore is
	// wired; serve wires it on every bridge, the demo included, because it
	// is library data, not user data. *manifest.Store satisfies it.
	playlistFileStore PlaylistFileStore
	// playlistCursors signs the feed's cursors with a key this process
	// draws on first use (playlistCursorSigner), so a cursor this bridge did
	// not make, or made before it restarted, is a 400.
	playlistCursors playlistCursorSigner

	// historyStore backs POST /v1/history/batch + the "playbackHistory"
	// health-feature flag. Nil unless WithHistoryStore is wired. Same
	// feature-off shape as playlistStore. *manifest.Store satisfies it.
	historyStore HistoryStore

	// atlasMetaStore backs GET /v1/atlas-meta/{release,artist}/{mbid} +
	// POST /v1/atlas-ingest + the "atlasEnrichment" health-feature flag. Nil
	// unless WithAtlasMeta is wired (gated on cfg.Atlas.Enabled). Same
	// feature-off shape as the others. *manifest.Store satisfies it.
	atlasMetaStore   AtlasMetaStore
	atlasMetaEnabled bool          // mirrors cfg.Atlas.Enabled
	atlasMetaTTL     time.Duration // served as ttlSeconds in the meta response

	// atlasHarvestCred backs POST /v1/atlas-harvest/credential — the iOS app
	// hands the bridge an App-Attest-minted bulk_harvest token here. Nil unless
	// WithAtlasHarvest is wired (gated on cfg.Atlas.HarvestEnabled).
	atlasHarvestCred AtlasHarvestCredentialSink
	// clearStoredHarvestCredential backs DELETE /v1/atlas-harvest/credential
	// on a bridge whose harvest is off, so no sink is wired: it forgets a
	// credential the state file still holds from when the harvest was on.
	clearStoredHarvestCredential func() error
	// atlasHarvestPinnedBase is cfg.Atlas.CanonicalHarvestBaseURL() — the only
	// Atlas host POST /v1/atlas-harvest/credential accepts. "" = unpinned,
	// which demo mode refuses. See refuseUnpinnedHarvestBaseURL.
	atlasHarvestPinnedBase string

	// smartPlaylistStore backs GET /v1/smart-playlists + the "smartPlaylists"
	// health-feature flag. Nil unless WithSmartPlaylistStore is wired (gated
	// on cfg.SmartPlaylists.EffectiveEnabled()). Same feature-off shape as the others;
	// read-only on the request path. *manifest.Store satisfies it.
	smartPlaylistStore SmartPlaylistStore
	// smartPlaylistsEnabled is the optional LIVE on/off predicate; nil
	// means "wired == enabled" (see WithSmartPlaylistEnabled).
	smartPlaylistsEnabled func() bool

	// coverStore resolves operator-uploaded custom cover hashes for the
	// smart-mix + playlist wire DTOs (the imageHash advertisement). Nil →
	// no imageHash advertised (iOS uses the auto-mosaic). Wired via
	// WithPlaylistCoverStore; *manifest.Store satisfies it.
	coverStore PlaylistCoverStore

	// tailscaleStatus is the embedded-tsnet status provider used by
	// `reachableEndpoints` to advertise the bridge's `*.ts.net` URL +
	// tailnet IPs in tsnet mode. Nil unless `WithTailscaleStatus` or
	// `SetTailscaleStatus` is wired by cmd/bridge. Stays nil in unit
	// tests that don't exercise the advertising path.
	//
	// 5s TTL cache below mirrors the `reachabilityCache` pattern —
	// `/v1/health` is unauthenticated, so the underlying tsnet
	// LocalClient IPC must not be invoked once per request under a
	// LAN-flood scenario. The lock serializes concurrent callers
	// onto a single in-flight Status() probe; subsequent callers
	// observe the cached value.
	tailscaleStatus        admin.TailscaleProvider
	tailscaleStatusMu      sync.Mutex
	tailscaleStatusCache   admin.TailscaleStatus
	tailscaleStatusFetched time.Time

	// tailscaleStatusLockFoundHeld, when set, is told each time a read of
	// the cached status finds tailscaleStatusMu held, its TryLock failing,
	// just before it calls Lock (lockTailscaleStatus). It says the lock was
	// found held, by another read or by a setter, not that the read then
	// waits for it: the holder can let go between the two. Tests only: nil
	// in production. An atomic pointer, so a test may set it while the
	// server serves (OnTailscaleStatusLockFoundHeldForTest).
	tailscaleStatusLockFoundHeld atomic.Pointer[func()]

	// What the routes below /v1/uploads answer from (uploads.go): the sign-ins
	// that may send music here, and the receiving half, nil until serve hands it
	// over. Each commit under way holds uploadCommits for reading.
	uploadTokens  *auth.UploadStore
	receiving     atomic.Pointer[UploadReceiving]
	uploadCommits sync.RWMutex
}

// ConfigHolder exposes the API server's live runtime-config holder so
// cmd wiring can share one source of truth with admin writers.
func (s *Server) ConfigHolder() *config.RuntimeConfig { return s.cfgHolder }

// ErrUpscaleQueueFull is the typed sentinel UpscaleEnqueuer
// returns when the underlying worker pool can't accept another
// job. The HTTP handler maps it to a 503 `queue_full` response.
// Defined in the api package so the handler can `errors.Is`
// without importing internal/transcode (which would invert the
// dependency direction — api defines abstractions, transcode is
// an implementation detail consumed via the adapter at
// cmd/bridge wiring).
var ErrUpscaleQueueFull = errors.New("upscale queue is full")

// ErrVariantSidecarUnavailable is the answer a VariantStore gives when
// the row EXISTS and must be KEPT but its sidecar cannot be served right
// now — the recorded path is gone and a file at the canonical location
// has a different size than the row records, i.e. a copy in flight
// (integrity.SidecarMismatched). serveVariant maps it to the same
// `410 variant_missing_on_disk` the client already handles, and does NOT
// run the reactive reap: that branch exists for a file deleted under the
// bridge's feet, and reaping a row whose file is still arriving would
// have the auto-optimize sweeper render over it. Without this the
// serve-side lookup had no way to say "missing, but not yours to
// delete", so the three reapers could not agree on the verdict the
// integrity package hands them.
var ErrVariantSidecarUnavailable = errors.New("variant sidecar unavailable")

// ErrVariantChanged is the serve reap's reading of a conditional delete
// that matched no row: the row it looked up was rewritten or removed
// before the delete. The request deletes nothing and publishes nothing.
// manifest.ErrVariantChanged is translated to this at the wiring point
// so the api package does not import the store.
var ErrVariantChanged = errors.New("variant changed since it was looked up")

// VariantStore is the optional interface the `?variant=<id>` branch
// of /v1/download uses to look up a variant's cached metadata.
// Nil-safe — when `s.variantStore` is nil the download handler
// returns 404 `variant_not_found` for any request that carries the
// parameter (matches the "feature unavailable" behaviour iOS
// already handles for pre-v1.2 bridges).
//
// **Freshness check happens in the api**, not here. The api has
// the canonical `bridgefs.Resolver` (path validation + traversal
// guard already exercised on every other handler), and uses the
// `os.FileInfo` it already stat'd for the source file in
// serveFile. This avoids a duplicate path-resolution code path in
// the manifest package — which Gemini bot review on PR #108
// identified as broken in single-root mode (the manifest's
// hand-rolled basename-stripping assumed multi-root layout) AND
// flagged by CodeQL as "uncontrolled data used in path
// expression". Both go away when the api owns the source-side
// stat call and only asks the variant store for "do you have
// this row, and what's its recorded provenance".
//
// `internal/manifest.Provider` satisfies this in production via
// a thin LookupVariant wrapper around the SQLite row read — wrapped
// again by cmd/bridge's variantStoreAdapter, which is where a row whose
// file moved with the variants dir is adopted before the record is
// handed back (see that type), and which returns
// ErrVariantSidecarUnavailable for a row whose file is present but not
// yet whole.
type VariantStore interface {
	LookupVariant(ctx context.Context, sourcePath, variantID string) (*VariantRecord, error)
}

// VariantRecord is the minimum metadata the api needs to (a) decide
// freshness and (b) serve the sidecar bytes. Mirrors the on-disk
// columns the manifest package writes. Pointer return from
// LookupVariant lets `nil` distinguish "no such row" from "row
// exists but freshness fails" — caller can still surface a
// targeted 404 vs 410 from the same return shape.
//
// `SourcePath` and `VariantID` are the CANONICAL row values
// (case-preserved, matching the SwiftData `Track.path` byte-for-
// byte). LookupVariant resolves case-insensitively (iOS sends
// `share.normalize`d paths) but the returned record carries
// the canonical form so the reactive cleanup path in
// `serveVariant` can delete the right row AND emit an SSE
// `upscale.deleted` event whose paths match `Track.path` for
// iOS-side reverse-index resolution. CodeRabbit Major on PR
// #209 caught this: without the canonical values, a case-folded
// request would silently no-op DeleteVariant while the SSE
// fired with the wrong-case path.
type VariantRecord struct {
	SourcePath    string
	VariantID     string
	SidecarPath   string
	SourceMTimeNS int64
	SourceSize    int64
	// SizeBytes and CreatedAt are the sidecar size and the row's
	// completion time as looked up. The reactive reap deletes only while
	// the row still records these, with SidecarPath (backlog B251).
	SizeBytes int64
	CreatedAt int64
}

// SessionTracker is the optional interface serveFile uses to record
// active file-serving requests so the updater can refuse to swap-
// and-restart while a download is in flight. Nil-safe — when
// `s.sessions` is nil serveFile skips the bookkeeping (test
// harnesses, pre-Phase-B bridges).
//
// `internal/updater.Tracker` satisfies this interface in production.
type SessionTracker interface {
	Begin()
	End()
}

// ManifestProvider is the interface /v1/manifest and /v1/health use to
// read the indexed library state. internal/manifest implements it via
// the Scanner + Store pair; tests can pass a small stub.
type ManifestProvider interface {
	// WriteManifest streams the legacy non-paginated manifest as JSON
	// straight to w. Bounding peak memory is mandatory: the prior
	// in-memory builder OOM-killed Pi-class hosts on 50k-track
	// libraries. Mid-stream errors are returned but unrecoverable on
	// the wire (headers and prefix already sent); the handler logs and
	// the truncated body fails iOS-side decode, which retries.
	//
	// `ctx` is checked inside the per-row stream loop so a client
	// disconnect mid-response (slow network, iOS app backgrounded)
	// terminates the SQLite scan instead of running it to EOF holding
	// connection resources.
	//
	// view is the formats the request declared (formats.go): every row,
	// tombstone and count is that view's.
	WriteManifest(ctx context.Context, w io.Writer, since time.Time, view formatgate.Set) error
	// BuildManifestPage is the v1.1 paginated-manifest variant used
	// when the client asks for `?limit=`. `cursor=""` requests the
	// first page. Callers iterate until the returned page's
	// `NextCursor` is nil. Returns a fully-materialised value because
	// per-page output is bounded by the page-size cap (5000) and the
	// JSON writer can buffer the whole page without OOM risk. A cursor
	// made for another view is manifest.ErrCursorOfAnotherView.
	BuildManifestPage(ctx context.Context, cursor string, limit int, view formatgate.Set) (*ManifestPage, error)
	IsScanning() bool
	// IsScanStalled reports a scan that is running but has committed
	// nothing for longer than the scanner's stall threshold — a wedged
	// scan, which must not be advertised to clients as active (see
	// `health`).
	IsScanStalled() bool
	LastFullScan() time.Time
	// TracksIndexed is the served count in the request's view, the
	// count its manifest's rows make.
	TracksIndexed(ctx context.Context, view formatgate.Set) int
	// PendingDeletions returns the total count of rows across tracks
	// and folders with missing_count > 0 — surfaced on ScanState — the
	// tracks of the request's view, as TracksIndexed's. May return 0
	// for an unwired or pre-v5 store; never errors today.
	PendingDeletions(ctx context.Context, view formatgate.Set) int64
}

// MBIDProbe is an optional interface the artwork + artist-image
// handlers use to distinguish three cache-miss states:
//
//   - "MBID known + enrichment still pending" → 202 + Retry-After so
//     iOS retries with backoff (the image may land any moment);
//   - "MBID known + enrichment COMPLETE, no image exists" → terminal
//     404 (`no_image`) so clients stop retrying — pre-fix this state
//     answered 202 forever, and every iOS coverage-sweep pass paid a
//     multi-minute retry ladder per imageless artist for bytes that
//     can never arrive (field-diagnosed 2026-08-06 on bridge.ars.md:
//     78 artists whose portraits Deezer simply doesn't have);
//   - "genuinely unknown MBID" → 404 (`not_found`).
//
// The pending check keys on `enriched_at = 0` on ANY track carrying
// the MBID: `MarkEnriched` stamps it on success AND on skip, and the
// enricher's IsTransient guard deliberately leaves it 0 on transient
// upstream failures — so "no track pending + no file on disk" means
// the enricher took every turn it will ever take.
//
// **Every method returns `(bool, error)`, and the error is load-bearing.**
// A database fault is not an answer — folding it into the bool made the
// Has* gate fail CLOSED (terminal 404 for artwork sitting on disk) in
// front of a pending probe that deliberately fails OPEN. Both faults are
// now classified in one place, `classifyArtworkMiss`, which answers 202
// on either: a wrong "pending" costs one bounded retry, a wrong terminal
// 404 costs the image for good.
//
// Nil-safe — when `s.mbidProbe` is nil the handlers fall back to the
// pre-v1.1 behaviour of 404-on-miss. `internal/manifest.Provider`
// satisfies this interface in production.
type MBIDProbe interface {
	HasTrackWithArtworkMBID(ctx context.Context, mbid string) (bool, error)
	HasTrackWithArtistMBID(ctx context.Context, mbid string) (bool, error)
	// ArtworkMBIDEnrichmentPending reports whether at least one track
	// carrying the MBID in `artworkMBID` still awaits enrichment.
	// Only consulted after HasTrackWithArtworkMBID returned true.
	ArtworkMBIDEnrichmentPending(ctx context.Context, mbid string) (bool, error)
	// ArtistMBIDEnrichmentPending mirrors the above for `artistMBID`.
	ArtistMBIDEnrichmentPending(ctx context.Context, mbid string) (bool, error)
	// ResolveArtworkVersionMBID resolves a bare 16-hex artwork
	// content-version tag (the `artworkVersion` manifest field) to the
	// servable artworkMBID of a track carrying it, or ("", nil) when
	// none does. Backs the /v1/artwork 16-hex alias: iOS keys its
	// cover fetches on `artworkVersion ?? artworkMBID`, so a bare
	// version tag must resolve server-side or those albums 400
	// forever.
	ResolveArtworkVersionMBID(ctx context.Context, version string) (string, error)
}

// UpdaterStatus is the optional interface the /v1/health handler uses
// to populate the additive `latestServerVersion` / `updateAvailable` /
// `updateReleaseNotesURL` / `minClientVersion` fields. Nil-safe — when
// `s.updater` is nil those fields stay omitempty-empty and the wire
// shape matches the pre-Phase-A response exactly.
//
// `internal/updater.Updater` satisfies this interface in production.
// The `MinClientVersion` returned here is read from
// `version.MinClientVersion` so it advertises the floor THIS bridge
// needs from its iOS clients (not the floor a candidate update would
// require — that's a Phase B / C concern). While update checks are off
// (UpdateInfo.ChecksOff, backlog B761) health advertises no update:
// `updateAvailable` false, no version and no notes.
type UpdaterStatus interface {
	UpdateInfo() UpdateInfo
}

// UpdateInfo is the wire shape /v1/health embeds. Lives in this
// package (not internal/updater) so the iOS-facing fields don't import
// the updater type machinery and tests can hand-craft an UpdaterStatus
// stub.
type UpdateInfo struct {
	LatestVersion    string
	UpdateAvailable  bool
	ReleaseNotesURL  string
	MinClientVersion string
	// ChecksOff says update checks are off (update.checkEnabled, backlog
	// B761): health then advertises no update, whatever the fields above
	// hold. Off rather than on, so that an UpdateInfo that says nothing of
	// the switch reads as checks on, as before it.
	ChecksOff bool
}

// New constructs a Server. fingerprint is the SHA-256 of the TLS cert, used
// for display in /v1/health (iOS pins by this value). mp can be nil during
// early boot / tests — /v1/manifest will return 503 until it's populated.
func New(cfg *config.Config, store *auth.Store, mp ManifestProvider, fingerprint string) *Server {
	holder := config.NewRuntimeConfig(cfg)
	return &Server{
		cfgHolder:           holder,
		store:               store,
		resolver:            bridgefs.New(cfg.LibraryRoots),
		manifest:            mp,
		pairingRateLimiter:  newPairingRateLimiter(),
		redeemRateLimiter:   newPairingRateLimiter(),
		manifestRateLimiter: newTokenRateLimiter(cfg.Limits.Manifest.EffectiveRPM(), cfg.Limits.Manifest.EffectiveBurst()),
		writeRateLimiter:    newTokenRateLimiter(cfg.Limits.Write.EffectiveRPM(), cfg.Limits.Write.EffectiveBurst()),
		searchRateLimiter:   newTokenRateLimiter(cfg.Limits.Search.EffectiveRPM(), cfg.Limits.Search.EffectiveBurst()),
		reachability:        newReachabilityCache(),
		openDir:             fsutil.OpenDir,
		healthCounts:        newHealthCountsCache(),
		publicServers:       newPublicServersCache(),
		endpointsCache:      newEndpointsCache(),
		fingerprint:         fingerprint,
		startedAt:           time.Now().UTC(),
	}
}

// WithArtworkDirs attaches an artwork cache dir provider. Separate from
// New to avoid churning every call site when optional features are added.
func (s *Server) WithArtworkDirs(ad ArtworkDirProvider) *Server {
	s.artworkDirs = ad
	return s
}

// WithMBIDProbe attaches an MBIDProbe so the artwork / artist-image
// handlers can return 202 + Retry-After for known-but-uncached MBIDs
// instead of a flat 404. Optional — omitting it preserves v1.0
// behaviour (404 on every cache miss). `internal/manifest.Provider`
// satisfies the interface in production.
func (s *Server) WithMBIDProbe(p MBIDProbe) *Server {
	s.mbidProbe = p
	return s
}

// WithEnrichmentEnabled attaches the live predicate for enrich.enabled,
// which the artwork and artist-image misses read per request
// (classifyArtworkMiss): while it is off, an MBID whose rows wait for the
// enricher answers the terminal 404 `no_image` rather than a 202 for a
// turn that is not coming (backlog B617). Nil (the default) is on.
func (s *Server) WithEnrichmentEnabled(f func() bool) *Server {
	s.enrichmentEnabled = f
	return s
}

// enrichmentOn is enrich.enabled as the predicate answers it now.
func (s *Server) enrichmentOn() bool {
	return s.enrichmentEnabled == nil || s.enrichmentEnabled()
}

// WithDeezerEnabled attaches the live predicate for enrich.deezerEnabled,
// which /v1/artist-image reads per request (backlog B761): a known artist's
// miss is pending for a lookup a row keeps only while this switch and
// enrich.enabled are on and a name kept is neither ended nor five failures
// in, and no_image otherwise; a row still waiting for the enricher is
// pending while enrich.enabled is on, whatever this switch says. Nil (the
// default) is on.
func (s *Server) WithDeezerEnabled(f func() bool) *Server {
	s.deezerEnabled = f
	return s
}

// deezerOn is enrich.deezerEnabled as the predicate answers it now.
func (s *Server) deezerOn() bool { return s.deezerEnabled == nil || s.deezerEnabled() }

// WithUpdater attaches an UpdaterStatus so /v1/health can advertise
// the latest available bridge release to iOS clients. Optional —
// omitting it preserves the pre-Phase-A wire shape (the four new
// `omitempty` fields stay absent from the JSON response).
func (s *Server) WithUpdater(u UpdaterStatus) *Server {
	s.updater = u
	return s
}

// WithSessionTracker attaches the inflight-download counter the
// updater consults before swapping the binary and restarting.
// Optional — omitting it disables the gate entirely (tests). The
// counter is incremented around `serveFile` so /v1/read and
// /v1/download both count.
func (s *Server) WithSessionTracker(t SessionTracker) *Server {
	s.sessions = t
	return s
}

// DeviceRegistrar binds a client's durable device-recovery token (the
// X-Device-Token header) to the auth token currently presenting it.
// Optional / nil-safe — when unwired, the authed path skips the bind
// entirely. *manifest.Store satisfies this in production.
type DeviceRegistrar interface {
	UpsertDeviceRegistration(ctx context.Context, deviceToken, tokenID, name string) error
}

// deviceSeenEntry is one in-memory debounce record: the last auth token
// we observed presenting a given device token, and when. Lets the authed
// path skip the SQLite upsert when neither the binding nor the TTL window
// has changed.
type deviceSeenEntry struct {
	tokenID string
	at      time.Time
}

// deviceInflightKey scopes the stampede guard to (deviceToken, tokenID), NOT
// deviceToken alone: a concurrent rebind — (dev, tokA) in flight, then
// (dev, tokB) — must still write tokB immediately rather than skip and defer
// the bind change to a later request (CodeRabbit Major, round 3 on PR #334).
type deviceInflightKey struct {
	deviceToken string
	tokenID     string
}

// deviceRegistrarTTL bounds how often the authed path re-touches the
// device_registrations row for an unchanged (device,token) pair. A bind
// change (re-pairing → new auth token for the same device token) always
// writes immediately regardless of the TTL.
const deviceRegistrarTTL = 5 * time.Minute

// deviceSeenReapInterval is the sweep cadence for the deviceSeen
// debounce map (see StartDeviceSeenReaper). Entries become dead weight
// at deviceRegistrarTTL (the touchDevice `fresh` check is strict <),
// so sweeping once per TTL bounds the map at ~2× the live-entry count
// without adding any per-request cost.
const deviceSeenReapInterval = deviceRegistrarTTL

// maxDeviceTokenLen caps the accepted X-Device-Token length. iOS emits a
// 32-byte hex token (64 chars); anything longer is rejected as garbage so
// a malicious client can't seed oversized rows.
const maxDeviceTokenLen = 128

// WithDeviceRegistrar wires the per-device recovery-token binding used by
// playlist backup + playback telemetry. Returns the receiver for chaining.
func (s *Server) WithDeviceRegistrar(r DeviceRegistrar) *Server {
	s.deviceRegistrar = r
	s.deviceSeen = make(map[string]deviceSeenEntry)
	s.deviceInflight = make(map[deviceInflightKey]struct{})
	return s
}

// WithDemoMode marks this server as the read-only public demo posture.
// It sets the `demoMode` flag in /v1/health.features — clients use it to
// label the source as a demo and hard-lock their sync UI — and
// GET /v1/events answers 404 events_not_supported before subscribing, so
// the public demo token occupies no broker slot. Pairing streams stay on
// the broker. The read-only enforcement for user data comes from the
// stores that were deliberately NOT wired in cmd/bridge when demo mode
// is on (playlist / favorites / history / device registrar), whose
// absence already yields the typed 404s and drops their five feature
// flags. Returns the receiver for chaining.
func (s *Server) WithDemoMode(enabled bool) *Server {
	s.demoMode = enabled
	return s
}

// validDeviceToken accepts a non-empty, bounded, lowercase-hex token. The
// hex constraint matches hex.EncodeToString output from the iOS Keychain
// generator and keeps the value safe to log / store / use as a SQL bind.
func validDeviceToken(t string) bool {
	if len(t) == 0 || len(t) > maxDeviceTokenLen {
		return false
	}
	for i := 0; i < len(t); i++ {
		c := t[i]
		if !(c >= '0' && c <= '9') && !(c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// touchDevice records the (device,token) binding, debounced in memory so
// the SQLite upsert only fires on first-seen, a binding change, or after
// deviceRegistrarTTL elapses. Best-effort: a write error is logged, not
// surfaced to the request (the binding self-heals on the next request).
func (s *Server) touchDevice(ctx context.Context, deviceToken, tokenID string) {
	// Defensive self-containment: the sole caller (authed) already guards
	// on a non-nil registrar, and WithDeviceRegistrar always creates the
	// deviceSeen/deviceInflight maps alongside it — but a future caller or
	// test stub calling this with no registrar wired would nil-map-write on
	// deviceInflight below. Guard here so the method is safe standalone.
	if s.deviceRegistrar == nil {
		return
	}
	now := time.Now()
	key := deviceInflightKey{deviceToken: deviceToken, tokenID: tokenID}
	s.deviceSeenMu.Lock()
	prev, ok := s.deviceSeen[deviceToken]
	fresh := ok && prev.tokenID == tokenID && now.Sub(prev.at) < deviceRegistrarTTL
	if fresh {
		s.deviceSeenMu.Unlock()
		return
	}
	// Reserve the (device,token) key while an upsert is in flight. Without
	// this, a cold-start burst of concurrent same-(device,token) requests
	// would all see fresh==false and each fire a (redundant, idempotent)
	// upsert, defeating the debounce exactly when the device first connects
	// (CodeRabbit Major, round 2). Scoping the key to (device,token) — not
	// device alone — keeps a concurrent rebind (dev,tokB while dev,tokA is in
	// flight) from being skipped, so a bind change still persists immediately
	// (CodeRabbit Major, round 3).
	if _, inflight := s.deviceInflight[key]; inflight {
		s.deviceSeenMu.Unlock()
		return
	}
	s.deviceInflight[key] = struct{}{}
	s.deviceSeenMu.Unlock()

	// Always release the in-flight reservation — even if the upsert
	// below panics. A SQL-driver / ctx-cancellation panic would
	// otherwise skip the delete and wedge this (device,token) key in
	// deviceInflight for the process lifetime, silently dropping every
	// future registration attempt for it (the fresh/inflight guards
	// above would keep short-circuiting). The closure MUST re-acquire
	// s.deviceSeenMu: deviceInflight is a shared map read/written
	// concurrently across request goroutines, and the lock was released
	// above before the DB call, so a bare `defer delete(...)` would be a
	// concurrent-map write race.
	defer func() {
		s.deviceSeenMu.Lock()
		delete(s.deviceInflight, key)
		s.deviceSeenMu.Unlock()
	}()

	// name="" on the header path — UpsertDeviceRegistration preserves any
	// name the pairing-approval path already captured.
	err := s.deviceRegistrar.UpsertDeviceRegistration(ctx, deviceToken, tokenID, "")
	if err != nil {
		// touchDevice runs on the request ctx, so a client disconnect
		// mid-upsert surfaces as context.Canceled/DeadlineExceeded — the
		// normal iOS-backgrounds-mid-request case, not a server fault.
		// Demote it to debug (same false-positive-alert rationale as the
		// manifest stream); a real DB fault still logs at warn.
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			httpLogger.Debug("device registration upsert cancelled", "err", err)
		} else {
			httpLogger.Warn("device registration upsert failed", "err", err)
		}
		return
	}

	// Record the debounce entry ONLY after a successful upsert. On
	// failure leave deviceSeen untouched so the next request retries
	// immediately rather than waiting out deviceRegistrarTTL (Gemini
	// HIGH + CodeRabbit Major round 1). Safe against the momentary window
	// where deviceSeen is set but the deferred delete hasn't run yet: a
	// concurrent same-key request hits the `fresh` short-circuit above and
	// never inspects deviceInflight.
	s.deviceSeenMu.Lock()
	s.deviceSeen[deviceToken] = deviceSeenEntry{tokenID: tokenID, at: now}
	s.deviceSeenMu.Unlock()
}

// WithUpscale wires the v1.2 PCM-upscaling feature into the
// server. `enabled` is the live gate, read per request: in
// production cmd/bridge's upscaleActiveFn, `cfg.Upscale.Enabled`
// AND a usable sox from the shared, 30 s-cached probe, so a true
// flag with no usable sox answers false (graceful degradation, the
// rest of the server keeps running) and installing sox answers true
// with no restart. `vs` is the VariantStore implementation that
// knows where the sidecars live; it may be nil only where no
// variant is ever served.
//
// Effect on the wire:
//   - /v1/health reports `upscaleEnabled` matching `enabled`.
//   - /v1/manifest emits per-Track `variants` slices iff
//     `enabled` (cleared in the manifest provider otherwise).
//   - /v1/download honors `?variant=<id>` whenever `vs != nil`,
//     `enabled` or not (serveVariant reads the store alone), and
//     answers 404 `variant_not_found` without one. That is the
//     contract, not an oversight: the gate stops new work and withdraws
//     nothing made (PROTOCOL.md's flag-off bullet, backlog B108), since
//     a client drops a rendition it gets a 404 for, and a client
//     holding a manifest from before the switch-off still lists it.
//     TestARenditionOnDiskIsServedWithUpscalingOff pins it. Don't gate
//     this read on `enabled`.
//
// Takes a PREDICATE, read per request, so the toggle hot-applies. The
// STORE is wired unconditionally: gating it on the boot value is what
// made the flag restart-bound, since a nil store cannot be filled in
// later. `enabled` decides whether the feature does NEW work; the
// store decides whether what exists can be served. Nil predicate reads
// as off.
func (s *Server) WithUpscale(enabled func() bool, vs VariantStore) *Server {
	s.upscaleEnabled = enabled
	s.variantStore = vs
	return s
}

// upscaleActive reports whether the upscale surface should answer.
func (s *Server) upscaleActive() bool {
	return s.upscaleEnabled != nil && s.upscaleEnabled()
}

// WithAnalysis wires the offline audio-analysis feature. `enabled`
// is the live gate, read per request: in production cmd/bridge's
// analysisActiveFn, `cfg.Analysis.Enabled` AND a usable sox from the
// shared probe, so a true flag with no usable sox answers false
// (graceful degradation). `as` is the AnalysisStore the /v1/waveform
// and /v1/spectrum handlers read; it may be nil only where no curve is
// ever served.
//
// Effect on the wire:
//   - /v1/health advertises the analysis feature flags (`waveform`,
//     `loudness`, `keyTempo`, `trackQuality`, `spectrum`) iff `enabled`.
//   - /v1/waveform and /v1/spectrum serve the cached curves iff
//     `as != nil`, `enabled` or not; 404 otherwise. That is the
//     contract: the gate stops new analysis and withdraws nothing
//     measured (PROTOCOL.md's flag-off bullet, backlog B108), and the
//     manifest's analysis fields have no gate at all.
//     TestACachedWaveformIsServedWithAnalysisOff pins it. Don't gate
//     these reads on `enabled`.
//
// Predicate + unconditional store, for the same reason as WithUpscale.
func (s *Server) WithAnalysis(enabled func() bool, as AnalysisStore) *Server {
	s.analysisEnabled = enabled
	s.analysisStore = as
	return s
}

// WithLyrics attaches the track_lyrics lookup behind GET /v1/lyrics and
// advertises the `lyrics` health feature. Optional; nil = the route
// answers 404 lyrics_not_found and the flag is absent (a pre-lyrics
// bridge shape).
func (s *Server) WithLyrics(ls LyricsStore) *Server {
	s.lyricsStore = ls
	return s
}

// analysisActive reports whether the analysis surface should answer.
func (s *Server) analysisActive() bool {
	return s.analysisEnabled != nil && s.analysisEnabled()
}

// WithAnalysisStats attaches the GET /v1/analysis/stats provider.
// Optional — when nil the endpoint returns the zero-value AnalysisStats
// (`enabled=false`). Mirrors WithUpscaleStats.
func (s *Server) WithAnalysisStats(p AnalysisStatsProvider) *Server {
	s.analysisStatsProvider = p
	return s
}

// WithCarPlayOptimize toggles the CarPlay-optimize feature
// advertisement (the `carPlayOptimize` entry in /v1/health.features).
// Caller is responsible for the AND-gate with upscale enablement —
// the wire-emit branch in /v1/health additionally requires
// `s.upscaleEnabled` (optimize shares the SoX pool with upscale and
// has no meaning without it).
//
// Takes a PREDICATE rather than a bool so the toggle hot-applies: the
// health handler calls it per request. A captured bool would keep
// advertising a capability the operator has switched off — and would
// keep NOT advertising one they switched on — until a restart, while the
// pre-generation sweeper reading the same setting live had already
// changed behaviour. Nil reads as off.
func (s *Server) WithCarPlayOptimize(enabled func() bool) *Server {
	s.carPlayOptimizeEnabled = enabled
	return s
}

// WithDSDRender wires the `dsdRender` health flag and the gate on the
// `pcm` kind of POST /v1/upscale: the DSD → PCM renditions. Takes a
// PREDICATE for the same reason WithCarPlayOptimize does — the operator
// flag hot-applies and the ffmpeg capability behind it is a 30 s-cached
// probe, so a captured bool would advertise a capability the bridge no
// longer has (or hide one it just gained) until a restart. The wiring
// layer folds `upscale.dsdRender.enabled` with the probe's HasDSD, so
// this predicate is the SAME answer every DSD gate on the bridge gives
// (transcode.DSDRenderCaps.Active). Nil reads as off.
func (s *Server) WithDSDRender(enabled func() bool) *Server {
	s.dsdRenderEnabled = enabled
	return s
}

// dsdRenderActive is the one predicate the health flag and the `pcm`
// kind gate share, so the two cannot disagree (the smartPlaylistsActive
// shape). Off unless upscaling is active AND the caps say so.
func (s *Server) dsdRenderActive() bool {
	return s.upscaleActive() && s.dsdRenderEnabled != nil && s.dsdRenderEnabled()
}

// dlnaArtworkActive is the `dlnaArtwork` feature gate — the DLNA listener
// is up AND the artwork read path is wired. cmd/bridge hands this server to
// the DLNA listener as its ArtworkSource whenever it starts the listener,
// so "listener up" is also "route mounted"; the second term is what keeps
// the flag honest on a bridge whose artwork dir is unwired (ServeArtwork
// would 503). dlnaOn is the health response's one reading of the first.
func (s *Server) dlnaArtworkActive(dlnaOn bool) bool {
	return dlnaOn && s.artworkDirs != nil
}

// WithDLNA toggles the `dlnaServer` advertisement in
// /v1/health.features. The bridge's actual DLNA MediaServer runs on
// its own parallel http.Server, which binds the wildcard and serves
// only the LAN-eligible interfaces' addresses and loopback (backlog
// B48; a tailnet peer is refused) — wired separately in
// `cmd/bridge/main.go`. This
// option is the iOS-visible capability flag so the app's
// `OutputPickerSheet` can surface DLNA-capable bridges as a
// renderer-discovery source candidate.
//
// **Public-mode refusal applies upstream**: caller MUST consult
// `dlna.ShouldEnableDLNA(cfg, deploymentMode)` before calling this
// with `enabled = true`. Passing `true` from a public-mode deploy
// would advertise a capability the actual server refuses to bind —
// the upstream gate enforces the safety invariant; this method is
// the bookkeeping for the capability advertisement. Serve calls it once
// the MediaServer runs, which may be while requests are answered (B1981).
func (s *Server) WithDLNA(enabled bool) *Server {
	s.dlnaEnabled.Store(enabled)
	return s
}

// RendererDiscoverySnapshotter is the abstraction the api package
// consumes for the renderer cache backing `GET /v1/renderers`. The
// concrete implementation lives in `internal/dlna/discovery` — this
// shape keeps the api package free of a hard dependency on the
// discovery package (which transitively pulls in net.UDPConn etc.).
//
// Returning a `[]any`-shaped slice would force the handler to do
// runtime type checks; returning a typed `[]discovery.RendererInfo`
// would create the dependency we're avoiding. The third option —
// re-declaring the wire DTO locally — duplicates the contract.
// We accept the duplication risk via a structural contract:
// `internal/dlna/discovery.RendererInfo` MUST stay structurally
// assignable to the local `RendererInfo` type below. A compile-
// time assertion in the wiring layer (`cmd/bridge/dlna_wiring.go`)
// catches any drift.
type RendererDiscoverySnapshotter interface {
	// Snapshot returns the live cache contents as a slice of
	// the api-local RendererInfo shape. Empty slice (NOT nil)
	// when no renderers are cached.
	Snapshot() []RendererInfo
}

// atomicRendererDiscoveryCache holds what WithRendererDiscovery wired, nil
// without it: requests read it while serve may set it (B1981).
type atomicRendererDiscoveryCache = atomic.Pointer[RendererDiscoverySnapshotter]

// RendererInfo is the api-package-local wire shape for
// `GET /v1/renderers`. Structurally mirrors
// `internal/dlna/discovery.RendererInfo`; the wiring adapter in
// `cmd/bridge/dlna_wiring.go` converts between the two via a
// trivial value copy.
//
// **JSON encoding stability**: field names + tags pinned by
// `renderer_dto_test.go` in the discovery package + the
// `renderers_handler_test.go` in this package. Changes require
// the Mirror-PR convention.
type RendererInfo struct {
	UDN                 string    `json:"udn"`
	FriendlyName        string    `json:"friendlyName"`
	Manufacturer        string    `json:"manufacturer,omitempty"`
	ModelDescription    string    `json:"modelDescription,omitempty"`
	ModelName           string    `json:"modelName,omitempty"`
	ControlURL          string    `json:"controlURL"`
	EventURL            string    `json:"eventURL,omitempty"`
	RenderingControlURL string    `json:"renderingControlURL,omitempty"`
	SinkProtocolInfos   []string  `json:"sinkProtocolInfos,omitempty"`
	LastSeenAt          time.Time `json:"lastSeenAt"`
}

// RenderersResponse is the top-level shape of `GET /v1/renderers`.
type RenderersResponse struct {
	Renderers []RendererInfo `json:"renderers"`
}

// WithRendererDiscovery wires the SSDP MediaRenderer cache that
// backs `GET /v1/renderers` AND the `rendererDiscovery` flag in
// `/v1/health.features`. Passing nil leaves the endpoint
// unregistered (returns 404) and the flag absent.
//
// **Capability flag gating**: presence of the flag in
// `/v1/health.features` is gated AND-wise on `s.dlnaEnabled`
// (sibling DLNA MediaServer must be running) so iOS clients get
// a consistent capability picture — running renderer discovery
// without the MediaServer is a coherent operator choice but
// outside the v1 supported surface. Like WithDLNA, it may be called
// while requests are answered.
func (s *Server) WithRendererDiscovery(snap RendererDiscoverySnapshotter) *Server {
	var found *RendererDiscoverySnapshotter
	if snap != nil {
		found = &snap
	}
	s.rendererDiscovery.Store(found)
	return s
}

// StaleRenditionFunc is told of every download that found a rendition stale
// (410 variant_stale): the source path the client asked for, the
// rendition's id as its row records it, and the stat the freshness check
// compared against. cmd/bridge wires it to render the rendition again: at
// once when the source's row is current, and after a rescan of the source's
// directory, which it asks for, when the file has changed since its row was
// written (staleRenditionHeal). With the auto-optimize sweep off, the
// default, it is the one path that renders a stale rendition again whatever
// the client and the operator do: a batch renders it only when one is
// submitted (backlog B100; it counted it covered until then), and a client
// asks for a new one only once it stops listing the old one. It runs on the
// request, so it must not block; ctx is the request's.
type StaleRenditionFunc func(ctx context.Context, clientPath, variantID string, sourceInfo os.FileInfo)

// WithStaleRendition wires the StaleRenditionFunc the download path tells
// of a stale rendition. Optional: unwired, a stale rendition answers 410
// until something renders it again.
func (s *Server) WithStaleRendition(fn StaleRenditionFunc) *Server {
	s.staleRendition = fn
	return s
}

// WithUpscaleEnqueuer attaches the long-lived transcode worker
// pool's job-submit interface so the v1.2 `POST /v1/upscale`
// endpoint can hand off track / folder requests. Optional —
// when nil the endpoint returns `503 upscale_disabled`, as it does
// while the live upscale gate is closed.
//
// Wired in cmd/bridge serve startup on every bridge, whatever
// `upscale.enabled` says: the pool is built on every bridge (#781),
// and the handler reads the live gate before it enqueues anything.
// This said "IFF `cfg.Upscale.Enabled && sox-on-PATH probe passed`"
// until 2026-09-29 (backlog B113). The adapter at the wiring point
// translates `transcode.ErrQueueFull` into the api package's
// `ErrUpscaleQueueFull` sentinel so the handler can map cleanly
// to the wire response.
func (s *Server) WithUpscaleEnqueuer(e UpscaleEnqueuer) *Server {
	s.upscaleEnqueuer = e
	return s
}

// StartPairingRateLimitGC kicks off the background sweep of the two
// per-IP pairing limiters, each on a hidden goroutine. Called once from
// `cmd/bridge` after `apiSrv := api.New(...).WithPairing(...)`. The
// returned func, called on shutdown, signals both goroutines to exit
// cleanly and waits for them. Tests don't need to call this — the GC
// interval is hours, so leaving it idle is harmless, and table-driven
// tests construct fresh limiters via `New` anyway.
func (s *Server) StartPairingRateLimitGC() (stopFn func()) {
	stop := make(chan struct{})
	var sweeps sync.WaitGroup
	for _, l := range []*pairingRateLimiter{s.pairingRateLimiter, s.redeemRateLimiter} {
		sweeps.Go(func() { l.runGC(stop) })
	}
	return func() {
		close(stop)
		sweeps.Wait()
	}
}

// StartTokenRateLimitReapers drains idle per-token entries from BOTH
// token-bucket maps — the /v1/manifest limiter and the write limiter — on
// a 10-minute tick. Mirrors StartPairingRateLimitGC's lifecycle contract:
// the caller defers the returned func so the goroutines exit cleanly on
// shutdown.
//
// Both, not just the manifest one: each limiter keeps its own map keyed by
// token ID, so a bridge with high client churn leaks an entry per
// ever-seen token in whichever map has no reaper. Test harnesses can skip
// the call; the reapers are purely a memory-pressure mitigation.
func (s *Server) StartTokenRateLimitReapers() (stopFn func()) {
	stop := make(chan struct{})
	started := false
	for _, l := range []*tokenRateLimiter{s.manifestRateLimiter, s.writeRateLimiter, s.searchRateLimiter} {
		if l == nil {
			continue
		}
		l.Start(stop)
		started = true
	}
	if !started {
		// No-op stopFn — no reaper goroutine was spawned (no limiter
		// wired). Same shape as the live path so callers can `defer`
		// it unconditionally.
		return func() {}
	}
	return func() { close(stop) }
}

// StartDeviceSeenReaper drops stale deviceSeen debounce entries on a
// fixed tick. The map is keyed by the client-supplied X-Device-Token
// header and entries are never deleted on the request path, so an
// authed client rotating device tokens would grow it without bound
// for the process lifetime (2026-07-21 review, Low). Reaping at
// deviceRegistrarTTL is behaviour-preserving: an entry at/past the
// TTL already fails the `fresh` check in touchDevice, so deleting it
// changes only memory footprint, never the upsert cadence.
// deviceInflight needs no sweep — its keys are released by defer on
// every touchDevice return path (pinned by
// TestTouchDeviceClearsInflightAfterUpsertPanic).
//
// Lifecycle mirrors StartTokenRateLimitReapers: call once from
// cmd/bridge, defer the returned stopFn. Test harnesses can skip the
// call — the reaper is purely a memory bound.
func (s *Server) StartDeviceSeenReaper() (stopFn func()) {
	if s.deviceSeen == nil {
		// Registrar not wired (WithDeviceRegistrar never called) —
		// no-op stopFn, same shape as StartTokenRateLimitReapers'
		// nil-limiter path so callers can `defer` unconditionally.
		return func() {}
	}
	stop := make(chan struct{})
	go func() {
		t := time.NewTicker(deviceSeenReapInterval)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case now := <-t.C:
				s.deviceSeenMu.Lock()
				s.reapDeviceSeen(now)
				s.deviceSeenMu.Unlock()
			}
		}
	}()
	return func() { close(stop) }
}

// reapDeviceSeen deletes debounce entries at/past deviceRegistrarTTL
// (the boundary matches touchDevice's strict-< freshness check).
// Caller MUST hold s.deviceSeenMu. Returns the drop count, mirroring
// manifestRateLimiter.reapIdle's shape.
func (s *Server) reapDeviceSeen(now time.Time) int {
	dropped := 0
	for k, e := range s.deviceSeen {
		if now.Sub(e.at) >= deviceRegistrarTTL {
			delete(s.deviceSeen, k)
			dropped++
		}
	}
	return dropped
}

// WithPairing attaches the in-memory pairing.Store that backs the
// admin-approval pairing flow (POST /v1/pairing/requests, GET/DELETE
// /v1/pairing/{id}). Optional — when nil the routes return 404
// `pairing_not_supported` and iOS falls back to manual token entry.
// Older bridges that don't ship this package keep the same wire
// behaviour for free (404 from the unregistered route).
func (s *Server) WithPairing(p *pairing.Store) *Server {
	s.pairing = p
	return s
}

// WithPairingCodes wires the one-time codes the console's pairing links
// carry (internal/pairingcode), enabling POST /v1/pairing/redeem. The
// console issues from the same store in the same process.
func (s *Server) WithPairingCodes(c PairingCodeTaker) *Server {
	s.pairingCodes = c
	return s
}

// WithCertExpiry attaches the on-disk TLS cert's NotAfter date so
// /v1/health can surface it to iOS. Wired from cmd/bridge after
// `tls.Inspect(certPath)`. Test harnesses can omit this; the
// HealthResponse field is `omitempty` (pointer) so the zero-time
// stays off the wire.
func (s *Server) WithCertExpiry(notAfter time.Time) *Server {
	s.certNotAfter = notAfter
	return s
}

// WithCertifiedAddrs makes the endpoint list (/v1/health, the pairing QR,
// the console's Reachable endpoints) publish an IPv6 address of the
// interface walk only while ips names it (backlog B457). cmd/bridge passes
// the IP addresses of the certificate it serves, from servertls.NamedIPs,
// and only when the bridge minted that certificate: an address a client
// that checks the certificate against the URL's host cannot use is left
// out, and `bridge cert rotate` and a restart bring it back. Each address
// left out is logged once. An IPv4 address is published whether or not ips
// names it, and the `.local` name, the Tailscale endpoints and
// customEndpoints are never judged. Without the call the walk is published
// whole.
func (s *Server) WithCertifiedAddrs(ips []net.IP) *Server {
	set := make(map[netip.Addr]bool, len(ips))
	for _, ip := range ips {
		if a, ok := netip.AddrFromSlice(ip); ok {
			set[a.Unmap()] = true
		}
	}
	s.certIPs = set
	return s
}

// certNames reports whether the served certificate names ip.
func (s *Server) certNames(ip net.IP) bool {
	a, ok := netip.AddrFromSlice(ip)
	return ok && s.certIPs[a.Unmap()]
}

// heldBackMessage is the line logged, once per address, for a walk
// address the endpoint list leaves out because the certificate does not
// name it.
const heldBackMessage = "address not advertised: the TLS certificate does not name it"

// heldBackLogMax bounds how many addresses heldBackLog remembers: a host's
// temporary IPv6 addresses change daily, so a long-running process would
// otherwise remember one more every day.
const heldBackLogMax = 64

// heldBackLog logs heldBackMessage once per address, for at most
// heldBackLogMax addresses.
type heldBackLog struct {
	mu   sync.Mutex
	seen map[netip.Addr]bool
}

// note logs that ip is not advertised, the first time it is held back.
func (l *heldBackLog) note(ip net.IP) {
	a, ok := netip.AddrFromSlice(ip)
	if !ok {
		return
	}
	a = a.Unmap()
	l.mu.Lock()
	if l.seen[a] || len(l.seen) >= heldBackLogMax {
		l.mu.Unlock()
		return
	}
	if l.seen == nil {
		l.seen = make(map[netip.Addr]bool)
	}
	l.seen[a] = true
	l.mu.Unlock()
	logger.Warn(heldBackMessage, "addr", a.String(),
		"hint", "a rotation would advertise it: bridge cert rotate, a restart, and a re-pair of every paired device")
}

// WithLECertExpiry wires the live Let's Encrypt cert expiry provider.
// Closure-based (not a stamped time.Time) because autocert renews the
// cert in the background — every /v1/health call should reflect the
// CURRENT cached cert's `NotAfter`, not whatever was on disk when the
// bridge started. cmd/bridge passes the same `autocert.Manager.Status`
// closure the admin tile reads from, so /v1/health and the admin tile
// always agree about expiry.
//
// Provider may return zero time when no cert is cached yet (autocert
// hasn't completed the first mint, or the manager isn't enabled).
// HealthResponse omits the field in that case — iOS treats absence as
// "no LE cert" (= LAN-only / loopback bridge), which is the right
// fallback for a public-mode bridge mid-first-handshake too.
//
// Pass `nil` (or skip the call) to opt out — loopback installs never
// wire it.
func (s *Server) WithLECertExpiry(provider func() time.Time) *Server {
	s.leCertNotAfterProvider = provider
	return s
}

// WithTailscaleStatus wires the embedded-tsnet status provider used by
// `reachableEndpoints` to advertise the bridge's `*.ts.net` URL +
// tailnet IPs in tsnet mode. Builder form for consistency with the
// surrounding chain in `cmd/bridge/main.go`. Pass `nil` (or skip the
// call entirely) to opt out — the advertising path no-ops cleanly.
//
// In `cli` / `disabled` modes the provider is consulted but the
// mode-gate in `reachableEndpoints` short-circuits before any
// advertisement is emitted, so wiring it unconditionally is safe.
func (s *Server) WithTailscaleStatus(p admin.TailscaleProvider) *Server {
	s.tailscaleStatusMu.Lock()
	s.tailscaleStatus = p
	s.tailscaleStatusMu.Unlock()
	return s
}

// SetTailscaleStatus is the deferred-setter counterpart to
// `WithTailscaleStatus`. Two-phase init sites in cmd/bridge that
// construct the api server BEFORE the tailscale status source is
// available call this after both are ready. Idiomatic for components
// whose lifecycles span early-setup + network-binding phases (the
// embedded tsnet Server is created after `api.New(...)` in some
// configurations and `newTailscaleAdminSource` needs it as input).
func (s *Server) SetTailscaleStatus(p admin.TailscaleProvider) {
	s.tailscaleStatusMu.Lock()
	s.tailscaleStatus = p
	s.tailscaleStatusMu.Unlock()
}

// tailscaleStatusTTL bounds how often `/v1/health` advertising will
// re-probe the underlying tsnet LocalClient. Mirrors `reachabilityTTL`
// (the existing 5-second cache for /v1/health-adjacent network probes).
// The endpoint is unauthenticated; without this cap a LAN flood could
// thrash the IPC channel. 5s is a comfortable upper bound on the
// time-to-discover-newly-approved-tsnet-node UX (iOS polls /v1/health
// every 15s so cache-miss latency is bounded by the cache TTL, not the
// poll cadence).
const tailscaleStatusTTL = 5 * time.Second

// cachedTailscaleStatus returns a per-Server 5s-TTL-cached snapshot of
// the embedded tsnet node's state. Uses `Status()` (cheap snapshot),
// NOT `RefreshNow(ctx)` — the admin tile uses the latter for "force a
// fresh probe" semantics; this code path is on an unauthenticated
// hot route and must not allow per-request IPC.
//
// Returns the zero value when no provider is wired (test harnesses,
// pre-tsnet bridges). Downstream callers gate on `BackendState ==
// "Running" && MagicDNSName != ""` so the zero value is safe to use
// without an explicit nil check at the call site.
func (s *Server) cachedTailscaleStatus() admin.TailscaleStatus {
	s.lockTailscaleStatus()
	defer s.tailscaleStatusMu.Unlock()
	if s.tailscaleStatus == nil {
		return admin.TailscaleStatus{}
	}
	if !s.tailscaleStatusFetched.IsZero() &&
		time.Since(s.tailscaleStatusFetched) < tailscaleStatusTTL {
		return s.tailscaleStatusCache
	}
	s.tailscaleStatusCache = s.tailscaleStatus.Status()
	s.tailscaleStatusFetched = time.Now()
	return s.tailscaleStatusCache
}

// lockTailscaleStatus takes tailscaleStatusMu for cachedTailscaleStatus.
// Where a test has set OnTailscaleStatusLockFoundHeldForTest, a read that
// finds the lock held (its TryLock fails) tells the test so before it calls
// Lock: the test learns that the lock was found held, never that the read has
// begun to wait for it, since the holder can let it go in between. A lock
// found free tells it nothing. With no hook, as in production, it is
// tailscaleStatusMu.Lock.
func (s *Server) lockTailscaleStatus() {
	if found := s.tailscaleStatusLockFoundHeld.Load(); found != nil {
		if s.tailscaleStatusMu.TryLock() {
			return
		}
		(*found)()
	}
	s.tailscaleStatusMu.Lock()
}

// OnTailscaleStatusLockFoundHeldForTest has f told each time a read of the
// cached Tailscale status finds the status cache's lock held
// (cachedTailscaleStatus): the one place such a read can wait, which a
// console request waiting for its endpoint list reaches through
// ReachableEndpoints. f is told before the read calls Lock, so it learns that
// the lock was found held, not that the read waits for it. A nil f tells
// nothing. Tests only.
func (s *Server) OnTailscaleStatusLockFoundHeldForTest(f func()) {
	if f == nil {
		s.tailscaleStatusLockFoundHeld.Store(nil)
		return
	}
	s.tailscaleStatusLockFoundHeld.Store(&f)
}

// EnableSyncEvents advertises syncEvents and is the serve-side statement
// that all three user-data topics are published. The demo leaves it unset:
// a demo bridge still has a broker for upscale events, and that broker
// does not make these topics exist. The complete-set health fixture sets
// it on its own, beside demoMode, because that fixture's job is every key
// the builder can emit.
func (s *Server) EnableSyncEvents() {
	s.syncEvents = true
}

// EventPublisher returns the broker as the Server-facing
// `EventPublisher` interface so upstream services (transcode pool,
// pairing store) can publish events without taking a hard dependency
// on the api package. When the broker isn't wired (test harnesses,
// pre-this-PR bridges) the returned publisher silently drops
// publishes — same back-compat shape every upstream path already
// handles.
func (s *Server) EventPublisher() EventPublisher {
	if s.eventBroker == nil {
		return nopEventPublisher{}
	}
	return s.eventBroker
}

// StartEventBroker spins up the in-process event-bus goroutine that
// backs GET /v1/events. Same pattern as `StartPairingRateLimitGC` —
// returns a stopFn that drains the broker on shutdown. Wired from
// cmd/bridge after `apiSrv := api.New(...)`.
//
// Called exactly once during `bridge serve` startup, BEFORE the HTTP
// server begins accepting connections — so the write to s.eventBroker
// here happens-before every handler read of it (EventPublisher, the
// /v1/health feature probe). That is the same wired-once-at-startup,
// read-only-during-serving contract every other Server field follows
// (pairing, historyStore, batchCoordinator, …); none of them — nor this
// one — needs per-field synchronization. A sync.Once / atomic.Pointer
// here would only half-guard (the reads stay unsynchronized either way)
// and would be inconsistent with the rest of the struct, so we keep the
// plain assignment.
func (s *Server) StartEventBroker() (stopFn func()) {
	if s.eventBroker == nil {
		s.eventBroker = newEventBroker()
	}
	return s.eventBroker.Start()
}

// EndEventStreamsWhen makes GET /v1/events and the pairing event stream
// return when ctx ends. The stop cancels ctx before it drains the
// listeners. Shutdown does not cancel a handler, and a stream never goes
// idle, so without this the drain waits out the grace. Ordinary requests
// are not children of ctx: a manifest page, a favorites write and an
// artwork read keep the request context and finish inside the grace.
//
// Called once during bridge serve startup, before the listeners accept,
// the same happens-before StartEventBroker documents. A nil ctx is not
// set; eventStreamDone then returns a nil channel, which blocks forever
// in select, so a test server that never calls this keeps its streams
// open until the client disconnects.
func (s *Server) EndEventStreamsWhen(ctx context.Context) {
	if ctx == nil {
		return
	}
	s.eventStreamsEnd = ctx
}

// eventStreamDone is the serve-shutdown signal the event-stream loops
// select on. A server that was not told when to end returns a nil
// channel, and a nil channel blocks forever in a select.
func (s *Server) eventStreamDone() <-chan struct{} {
	if s.eventStreamsEnd == nil {
		return nil
	}
	return s.eventStreamsEnd.Done()
}

// WithUpscaleStats attaches the snapshot provider for GET
// /v1/upscale/stats. Optional — when nil the endpoint returns the
// zero-value UpscaleStats (`enabled=false`, no pool, no sox
// availability), which iOS treats as "feature off" without
// distinguishing missing-endpoint from disabled-feature. Lets older
// bridges expose the route without the wiring overhead.
//
// Wired in cmd/bridge serve startup over the same sources the admin
// `/api/upscale/stats` tile reads (the pool, the live upscale gate and
// the shared sox probe) — the two surfaces stay in lockstep so the
// operator and a bearer-token client see the same numbers.
func (s *Server) WithUpscaleStats(p UpscaleStatsProvider) *Server {
	s.upscaleStatsProvider = p
	return s
}

// Resolver returns the internal path Resolver so the admin console can
// call SetRoots when adding or removing a library root at runtime. The
// api handlers and admin handlers deliberately share the same Resolver
// instance — otherwise a hot add/remove would update one without the
// other and /v1/list would serve stale top-level entries.
func (s *Server) Resolver() *bridgefs.Resolver { return s.resolver }

// StartedAt returns the server's construction timestamp. Used by the
// SSE pairing-event publisher in cmd/bridge to populate the
// `bridgeStartedAt` field, matching the polling endpoint's contract:
// iOS observes a value change between events and treats it as
// "bridge restarted, abandon this in-flight pairing request."
func (s *Server) StartedAt() time.Time { return s.startedAt }

func (s *Server) withAltSvc(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.cfgHolder.Load().DisableHTTP3 {
			_, requestPort, err := net.SplitHostPort(r.Host)
			if err != nil {
				// Default fallback for standard port/tsnet connections
				requestPort = "443"
			}
			w.Header().Set("Alt-Svc", fmt.Sprintf(`h3=":%s"; ma=2592000`, requestPort))
		} else {
			// Actively instruct the client to flush its cached protocol upgrade routes
			w.Header().Set("Alt-Svc", "clear")
		}
		next.ServeHTTP(w, r)
	})
}

// Handler returns the root http.Handler, pre-wrapped with the
// X-Bridge-Protocol middleware. Outermost wrapper is withAltSvc so
// protocol upgrades (or cache-clear directives) land even on 500
// panic recovery paths.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	// Iterate the single-source-of-truth registry (see
	// route_classification.go). `boundedRoute` entries get
	// per-route `SetWriteDeadline` via boundedHandler;
	// `streamingRoute` entries are registered raw so the
	// long-lived SSE / multi-GB-download paths aren't cut off
	// mid-write.
	//
	// Authed / rate-limit / manifest middleware chains are
	// baked into the registry entries' `handler` field — the
	// wrapping order matters there (authed before rate-limit
	// so the limiter keys on Token.ID, not IP).
	for _, rt := range s.routeRegistry() {
		h := rt.handler
		if rt.kind == boundedRoute {
			d := rt.writeDeadline
			if d == 0 {
				d = boundedRouteWriteDeadline
			}
			h = boundedHandlerWithDeadline(h, d)
		}
		mux.HandleFunc(rt.pattern, h)
	}
	// Chain order matters:
	//   - `recoverer` innermost so it can catch panics in the mux/handlers
	//     and emit a sanitized 500 before unwinding.
	//   - `requestLogging` wraps recoverer so the captured status (e.g.
	//     500 on the recovery path) and request_id are emitted on the
	//     same line.
	//   - `errorCodes` wraps logging, outside it so its ordering invariant
	//     holds, and marks /v1/read and /v1/download for
	//     X-Onebit-Error-Code while direct media is on (the handler itself
	//     while it is off).
	//   - `protocolHeader` wraps logging so the version header is injected.
	//   - `withAltSvc` outermost ensures protocol hints reach the client
	//     even on failure paths.
	return s.withAltSvc(protocolHeader(s.errorCodes(requestLogging(recoverer(mux)))))
}

// HealthResponse is the /v1/health JSON body. Field ordering must stay
// stable because the iOS side golden-decodes this shape (see PROTOCOL.md).
//
// `Endpoints` is the additive v1 extension that lets iOS self-discover
// LAN ↔ Tailscale alternates without re-pairing. Empty when the bridge
// can't enumerate interfaces (e.g. test harness) — iOS falls back to
// the URL it was paired on. Adding fields here is backwards-compatible:
// the iOS decoder uses Codable with default values for anything it
// doesn't know about.
//
// The four `*Update*` / `MinClientVersion` fields are the Phase A
// additive extension (see PROTOCOL.md "Updates" section). They are
// only populated when an UpdaterStatus has been wired via WithUpdater
// AND the updater has at least one successful poll cached; absent
// otherwise so the wire shape stays identical to the pre-update
// response on a bridge that doesn't yet have an updater. iOS treats
// all four as optional and falls back to "no update info" rather
// than a hard error if any are missing.
type HealthResponse struct {
	ProtocolVersion int       `json:"protocolVersion"`
	ServerVersion   string    `json:"serverVersion"`
	LibraryName     string    `json:"libraryName"`
	LibraryRoots    []string  `json:"libraryRoots"`
	CertFingerprint string    `json:"certFingerprint"`
	StartedAt       time.Time `json:"startedAt"`
	// ScanState is a pointer + omitempty so the UNAUTHENTICATED response
	// can drop it. It carries tracksIndexed, which is a library-size
	// inventory number a pre-pairing caller has no need for. iOS
	// declares it `ScanState?`, so its absence is decode-safe on every
	// shipped client — which is exactly why this one could move and
	// libraryName could not.
	ScanState           *ScanState `json:"scanState,omitempty"`
	Endpoints           []string   `json:"endpoints,omitempty"`
	LatestServerVersion string     `json:"latestServerVersion,omitempty"`
	// UpdateAvailable is a pointer so a genuine `false` (updater
	// wired, poll ran, no newer release) serializes explicitly rather
	// than being dropped by `omitempty` — otherwise a successful poll
	// with no update sends `latestServerVersion` but silently omits
	// `updateAvailable`, leaving clients unable to distinguish
	// "checked, up to date" from "not checked". Nil (no updater wired)
	// stays omitted. Same rationale as `UpscaleEnabled` below.
	UpdateAvailable       *bool  `json:"updateAvailable,omitempty"`
	UpdateReleaseNotesURL string `json:"updateReleaseNotesURL,omitempty"`
	MinClientVersion      string `json:"minClientVersion,omitempty"`
	// UpscaleEnabled mirrors the runtime config flag
	// `cfg.Upscale.Enabled` AND the result of the sox-on-PATH
	// startup probe (a true config setting whose probe failed
	// reports false here — see cmd/bridge/main.go's serve-side
	// degradation). iOS uses this to gate every variant-related
	// UI surface for that bridge: when false, the picker / glyph
	// / context menu items are all hidden so SMB and bridge rows
	// look identical. Pre-v1.2 servers omit the field entirely;
	// iOS treats absence as `false` (no variant chrome). Pointer
	// type so a true `false` value distinguishes "feature
	// supported but disabled" from "no field on the wire".
	UpscaleEnabled *bool `json:"upscaleEnabled,omitempty"`

	// CertNotAfter is the **on-disk self-signed TLS certificate's**
	// `NotAfter` (UTC). This is the cert that fronts LAN, mDNS,
	// IP-literal, and Tailscale-IP SNI handshakes — i.e. the cert
	// iOS captures + pins at pairing time. Lets iOS surface a
	// "Bridge cert expires in X days — re-pair to refresh" warning
	// before the cert actually expires and TLS handshakes start
	// failing at Apple's ATS layer (Apple's 397-day cap means
	// operators must re-pair roughly annually).
	//
	// **In public mode this is NOT the cert the public-domain
	// connection sees** — `LECertNotAfter` (below) carries the
	// Let's Encrypt cert's expiry, which is the operative cert when
	// iOS dials `https://<autocert.domain>/`. Both fields are
	// emitted in public mode so iOS / operator tooling can render
	// the right warning per posture (the self-signed cert is still
	// the pinned cert iOS used at pair-time, so its expiry still
	// matters for the "re-pair" prompt; the LE cert expiry matters
	// for the public-trust handshake).
	//
	// Additive field; pre-bridge-with-this-PR servers omit it and
	// iOS treats absence as "no expiry info, never warn". Pointer
	// (not bare `time.Time`) because Go's `omitempty` doesn't treat
	// the zero time as empty — and emitting `0001-01-01T00:00:00Z`
	// from a test harness or a parse failure would actively confuse
	// clients.
	CertNotAfter *time.Time `json:"certNotAfter,omitempty"`

	// LECertNotAfter is the public-domain Let's Encrypt certificate's
	// `NotAfter` (UTC), populated only in public mode (autocert
	// enabled + cert minted on disk). Surfaces the ~90-day LE rotation
	// expiry distinctly from `CertNotAfter` (the self-signed cert
	// pinned by iOS at LAN pair-time, capped at 397 days). Without
	// this, an operator glancing at `/v1/health` on a freshly-deployed
	// public VPS would see the 397-day self-signed expiry and
	// reasonably assume their LE cert lasts that long too — masking
	// the real ~60-day "rotation is about to happen" signal.
	//
	// Loopback bridges omit this field; pre-autocert servers omit it.
	// iOS treats absence as "no LE cert" (= LAN-only bridge). Pointer
	// for the same `omitempty`-vs-zero-time reason as `CertNotAfter`.
	LECertNotAfter *time.Time `json:"leCertNotAfter,omitempty"`

	// Features advertises capability flags the server supports.
	// Additive over the wire (omitempty); iOS consults this list to
	// skip belt-and-braces recovery paths when the server already
	// provides the underlying guarantee. Stable string keys, never
	// repurpose. Pre-feature-flag bridges omit the field entirely;
	// iOS treats absence as "feature absent" so any client-side
	// recovery path runs unconditionally on those bridges.
	//
	// Current keys (kept alpha-sorted on the wire):
	//   - "deleteVariants" (v1.3): bridge supports DELETE
	//     /v1/upscale/variants AND fires `upscale.deleted` SSE
	//     events on operator-driven cleanup + integrity-ticker
	//     reconciliation. iOS reads it on the same probe to know
	//     the wand chrome can revert passively when a variant
	//     disappears server-side. Gated on `variantDeleter != nil`
	//     AND `upscaleEnabled`.
	//   - "operatorDrivenUpscale" (v1.3): upscaling is managed in
	//     the bridge's admin Library Inspector, not per-tap from
	//     the iOS app. iOS gates ALL legacy upscale UI surfaces
	//     (BridgeUpscaleControl wand, TrackSourceGlyph, long-press
	//     "Upscale this track" menu items, BridgeUpscaleManagement
	//     Section) on the ABSENCE of this flag. Pre-v1.3 bridges
	//     omit it; iOS keeps the legacy wand UX alive against
	//     those. v1.3+ bridges advertise it; iOS surfaces only the
	//     mini-player haptic-press toggle + Settings device toggle
	//     for variant override.
	//   - "pairingEventsSupported" (v1.4): the bridge backs
	//     `GET /v1/pairing/{id}/events` with the same SSE broker
	//     that powers `/v1/events`. iOS's BridgeJoinSession can
	//     opt into the push transport up-front when the flag is
	//     present (vs probing then falling back to 2 s polling on
	//     404). Gated on `eventBroker != nil && pairing != nil`
	//     — both routes must be live for the consumer to see
	//     useful events.
	//   - "pushEventsSupported" (v1.4): the bridge backs
	//     `GET /v1/events` with a live SSE broker. Future iOS /
	//     third-party clients can branch on this flag rather than
	//     attempting the connect-and-fall-back dance on every cold
	//     start. Gated on `eventBroker != nil`.
	//   - "upscaleCompleteEvents": bridge publishes a per-job
	//     `upscale.complete` SSE event after `UpsertVariant` commits.
	//     iOS uses this to promote the wand chrome to "Ready" within
	//     ~1-2 s of bridge-side completion (vs the legacy 8 s first
	//     ladder rung), and skips 4-of-5 polling-ladder rungs when
	//     present, keeping only the +600 s safety backstop.
	//   - "variantBumpsIndex": UpsertVariant / DeleteVariant bump
	//     `tracks.indexed_at` for the parent row, so iOS delta-sync
	//     surfaces variant changes without needing a full rescan.
	//     iOS gates its +600s "silent fullRescan recovery" rung on
	//     absence of this flag.
	Features []string `json:"features,omitempty"`

	// Roots is the per-root reachability snapshot. Populated whenever the
	// bridge has at least one configured library root; absent on bridges
	// with zero roots (test harness). Lets iOS surface a "Library X
	// offline" hint in a single /v1/health call instead of paginating
	// /v1/list to discover offline roots. Probes are cached for
	// reachabilityTTL (5 s) so the steady-state /v1/health poll cadence
	// doesn't repeatedly stat every network mount.
	//
	// Pre-1.2 iOS ignores the field. iOS 1.2+ uses Reason as a stable
	// machine-readable code mapped to a localized UI string.
	Roots []RootStatus `json:"roots,omitempty"`

	// UPnPUpstreamServers advertises operator-configured upstream
	// MediaServers (e.g. a Chord 2Go) whose tracks the bridge ingests
	// into its manifest and proxies to iOS bit-exact. Lets iOS surface
	// a sub-source row per upstream inside the bridge's Library view
	// + a per-upstream filter in the source picker (Track.path
	// starts_with(pathPrefix) is the membership test).
	//
	// Populated only when the upstream feature is wired (operator set
	// `upnpUpstream.enabled = true` in bridge.yaml). Omitted entirely
	// on bridges where the feature is disabled, so pre-feature iOS
	// rejects nothing. Order matches the YAML config order so the iOS
	// UI is deterministic across health probes.
	//
	// Wire shape is the **public subset** — operator-internal fields
	// (control URL, manufacturer, raw manualDescriptionURL, per-walk
	// telemetry, error strings) stay on the admin surface
	// (`/api/upnp/servers`). iOS only needs name + identity +
	// pathPrefix membership key + display label + track count.
	UPnPUpstreamServers []UPnPUpstreamPublicServer `json:"upnpUpstreamServers,omitempty"`
}

// UPnPUpstreamPublicServer is the minimal per-upstream entry the bridge
// advertises on `/v1/health` for iOS UI consumption. See the field on
// HealthResponse for the rationale on the public-vs-admin split.
type UPnPUpstreamPublicServer struct {
	// Name is the operator-configured label (e.g. "Chord 2Go (cards)").
	// Always populated — `name` is YAML-required.
	Name string `json:"name"`

	// ConfiguredUDN is the canonical UPnP identity (`uuid:...`) the
	// operator pinned this entry to. Empty for manual-URL entries
	// (the bridge keys them on a hashed manualDescriptionURL
	// internally; iOS doesn't need that hash).
	ConfiguredUDN string `json:"configuredUDN,omitempty"`

	// PathPrefix is what the bridge prepends to every ingested
	// track's manifest Path so multi-upstream setups don't collide.
	// iOS uses this as the membership key for sub-source filtering:
	// `Track.path.starts_with(prefix)` identifies tracks routed via
	// this upstream. Always populated (defaults to a sanitized form
	// of Name when omitted in YAML; the validator fills the default).
	PathPrefix string `json:"pathPrefix"`

	// FriendlyName is the discovery-time display label from the
	// upstream's `<device><friendlyName>` (SSDP/description.xml). The
	// operator may know only the UDN — friendlyName lets iOS show the
	// device's own name (e.g. "Chord 2Go:2go-ars") instead of just
	// the operator's terse label. Empty when the upstream hasn't been
	// seen yet on the LAN; iOS falls back to Name in that case.
	FriendlyName string `json:"friendlyName,omitempty"`

	// RoutedTracks is the count of manifest tracks routed via this
	// upstream (`COUNT(*) FROM upnp_track_routing WHERE server_udn = ?`).
	// Lets iOS render a "(N tracks via 2Go)" subtitle without an
	// extra round-trip. Always populated; zero means the feature is
	// wired but no ingest has landed yet (warm-up window or per-server
	// error).
	RoutedTracks int `json:"routedTracks"`

	// DescriptionURL is the upstream's own SSDP LOCATION — the
	// description-XML URL the bridge itself fetched it from (e.g.
	// http://192.168.0.62:8200/rootDesc.xml).
	//
	// It exists so a client whose OWN SSDP discovery failed can still
	// add this server directly, without the operator hunting for the
	// address. iOS multicast is genuinely unreliable (local-network
	// permission, some APs filter it), and the app already accepts a
	// description URL in its manual add-server flow — this saves the
	// typing, it does not enable anything that was impossible before.
	//
	// It cannot be derived client-side: the path is vendor-specific
	// (MiniDLNA /rootDesc.xml, others /description.xml or /dd.xml), so
	// host:port alone is not enough.
	//
	// EMPTY IN PUBLIC MODE, deliberately. A publicly-reachable bridge
	// would otherwise hand every unauthenticated /v1/health caller a
	// private LAN address — useless to a remote client, and a small
	// disclosure of the operator's internal topology. Also empty for a
	// server the bridge has not seen on the LAN (nothing to report) and
	// for a manual-URL entry (the operator already has the URL).
	//
	// Treat it as a HINT, not a guarantee of reachability: it is
	// reachable from the BRIDGE, which is not the same as reachable
	// from the phone (a guest VLAN, or client isolation on the AP).
	DescriptionURL string `json:"descriptionURL,omitempty"`

	// Online reports whether this upstream is currently reachable from
	// the bridge. For a UDN-configured upstream it's true iff the device
	// is presently in the SSDP discovery cache (refreshed every M-SEARCH,
	// evicted after ServerTTL ≈ 180s) — so when the operator powers the
	// upstream (e.g. a Chord 2Go) OFF, this flips false within the TTL
	// window even though the BRIDGE itself stays reachable. A manual-URL
	// upstream is in that cache too, under the bridge's own key for it, but
	// this row asks for the configured UDN alone, so it reports true here
	// (its real reachability surfaces as a 503 `upnp_server_offline` on
	// fetch).
	// iOS uses this to stop offering tracks whose upstream is down instead
	// of letting the fetch 503 on tap. ALWAYS emitted (not omitempty —
	// `false` is the load-bearing value); a pre-feature bridge omits the
	// field, and iOS defaults a missing value to `true` (assume online).
	Online bool `json:"online"`
}

// UPnPUpstreamPublicProvider is the read interface the api.Server uses
// to populate HealthResponse.UPnPUpstreamServers. Production wiring is
// the bridge's upnpUpstreamLifecycle (which already exposes the
// equivalent admin-side data); tests pass a stub. Nil-safe — when the
// provider isn't wired (operator hasn't enabled the feature) the field
// is omitted entirely so the wire shape matches pre-feature bridges.
type UPnPUpstreamPublicProvider interface {
	// PublicServers returns the operator-configured servers in
	// config-declared order, with discovery state + routed-track count
	// merged. Called once per /v1/health request — keep the work
	// proportional to len(cfg.UPnPUpstream.Servers) (single-digit in
	// practice).
	//
	// `ctx` is the inbound HTTP request's context. Implementations
	// SHOULD propagate it through to any downstream database query
	// (e.g. the per-server `COUNT(*)` on the routing table) so a
	// client disconnect mid-/v1/health cancels the work rather than
	// letting it run to completion against a now-dead connection.
	// Mirrors how `probeAllRoots` receives `r.Context()` from the
	// health handler.
	PublicServers(ctx context.Context) []UPnPUpstreamPublicServer
}

// RootStatus reports the reachability of a single library root. Wire-DTO
// only — populated server-side from reachabilityStatus. Name is the
// root's basename (same identifier iOS sees on /v1/list); Reason is the
// stable code emitted by reachabilityCache.probe.
type RootStatus struct {
	Name      string `json:"name"`
	Reachable bool   `json:"reachable"`
	Reason    string `json:"reason,omitempty"`
}

// ScanState reports the scanner's current status. Real fields populate once
// the manifest package lands; the shape is stubbed in for iOS decoder
// stability.
type ScanState struct {
	// IsScanning means "a scan is running AND getting somewhere". A scan
	// wedged with no committed rows past the scanner's stall threshold
	// reports false here and sets ScanStalled instead — clients gate
	// their incremental syncs on this field, and a wedged scan must not
	// stall them indefinitely (see `health`).
	IsScanning bool `json:"isScanning"`

	// ScanStalled is the diagnostic half of the pair: a scan IS running,
	// it just isn't progressing. Additive and omitempty, so older clients
	// (which only read isScanning) are unaffected — ProtocolVersion
	// stays 1.
	ScanStalled bool `json:"scanStalled,omitempty"`
	// Pointer, not a value: `omitempty` does NOT drop a zero time.Time (it is
	// a struct, and encoding/json's emptiness rule does not know about it), so
	// the value form shipped "0001-01-01T00:00:00Z" on every bridge whose
	// first scan had not completed. iOS declares this `Date?` and would have
	// decoded a real, year-1 date instead of absence — the opposite of what
	// the tag advertises. Same trap this repo already fixed in three other
	// structs (cmd/bridge/tailscale.go, admin.go's tailscaleStatus,
	// handlers_jobs.go's scannerJobs), each citing Qodo on PR #102.
	LastFullScan  *time.Time `json:"lastFullScan,omitempty"`
	TracksIndexed int        `json:"tracksIndexed"`

	// PendingDeletions reports the count of rows across `tracks` and
	// `folders` whose missing_count is > 0 but haven't yet reached the
	// configured delete threshold — i.e. rows the scanner has marked
	// as "missing this pass" but is granting the configured grace
	// period before reaping. Surfaced for the admin dashboard "X rows
	// pending deletion" hint and as a diagnostic signal on /v1/health:
	// a steadily climbing value suggests a flaky mount or partial
	// network failure that errorSubtrees isn't catching. Pre-v1.2.x
	// bridges (before migration v5) omit the field entirely; iOS and
	// admin UI treat absence as "no pending deletions, nothing to
	// surface". Additive field, no protocol bump.
	PendingDeletions int64 `json:"pendingDeletions,omitempty"`
}

// ErrorResponse matches the shape documented in PROTOCOL.md ("short-code" +
// human detail). Keep this struct in sync with the error table there.
type ErrorResponse struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

// healthCallerIsAuthenticated reports whether this /v1/health request
// carries a valid bearer token.
//
// /v1/health is and must remain reachable without one: iOS fetches it
// before pairing exists, to read protocolVersion, certFingerprint and
// the endpoint list. So this is not a gate — it selects which of two
// payloads to send.
//
// Deliberately silent about failure. An invalid or absent token is not
// an error here, it just means "unauthenticated caller", and answering
// 401 would break every pre-pairing probe. Nothing is recorded either:
// the authed() middleware's client-version tracking and device binding
// are for real API traffic, and a health poll is not that.
func (s *Server) healthCallerIsAuthenticated(r *http.Request) bool {
	raw := extractBearer(r)
	if raw == "" || s.store == nil {
		return false
	}
	_, ok := s.store.Validate(raw)
	return ok
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfgHolder.Load()
	// The split. What an unauthenticated caller does NOT get:
	//
	//   - scanState (tracksIndexed) — the library's size
	//   - latestServerVersion / updateAvailable / updateReleaseNotesURL
	//
	// The update triple is the sharpest of the two. An unauthenticated
	// internet-wide scan of these endpoints could enumerate every bridge
	// and sort them by how far behind they are on patches — a targeting
	// index, handed out for free, and the field that makes it possible
	// is of no use whatsoever to a client deciding whether to pair.
	//
	// What an unauthenticated caller still gets, and why: protocolVersion,
	// certFingerprint, endpoints and minClientVersion ARE the pre-pairing
	// handshake. libraryName, libraryRoots, serverVersion and startedAt
	// are disclosure too — but iOS declares them non-optional, so removing
	// them fails Codable decoding outright on every shipped app rather
	// than degrading. Trimming those needs an iOS release that makes them
	// optional first; until then the honest move is to take the two that
	// are safe and say plainly that the rest is pending. See
	// PROTOCOL.md "Health disclosure".
	authed := s.healthCallerIsAuthenticated(r)
	scanState := ScanState{}
	// Gated on `authed` as well as on the manifest: an unauthenticated
	// caller never sees scanState, so computing it is work for a field
	// that is dropped. The counts are TTL-cached, but /v1/health is the
	// one endpoint that can be flooded without a credential, and the
	// cheapest request is the one that does nothing. (Gemini on #801.)
	if authed && s.manifest != nil {
		// A wedged scan is reported as NOT scanning, with the stall
		// surfaced separately. Clients defer their incremental syncs
		// while a scan is in flight — a good optimisation that becomes a
		// silent outage when the scan can never finish (2026-08-29:
		// scanner threads stuck uninterruptibly in `fuse_open` on a
		// network mount, so every phone stopped syncing indefinitely).
		// Serving a client mid-scan is safe — rows come from SQLite and
		// the client's delta cursor re-fetches anything committed later
		// — so the honest answer to "should you wait for me?" is no.
		scanning := s.manifest.IsScanning()
		stalled := scanning && s.manifest.IsScanStalled()
		scanState.IsScanning = manifest.AdvertisedScan(scanning, stalled)
		scanState.ScanStalled = stalled
		scanState.LastFullScan = nilIfZeroTime(s.manifest.LastFullScan())
		// TTL-cached: /v1/health is unauthenticated and can be flooded, so the
		// two COUNT(*) scans run at most ~once per healthCountsTTL rather than
		// per request. See healthCountsCache. tracksIndexed is the count of
		// the view the request declared (formats.go), the rows its manifest
		// holds, so the response varies on it.
		varyOnFormats(w.Header())
		scanState.TracksIndexed, scanState.PendingDeletions = s.healthCounts.counts(r.Context(), s.manifest, requestFormats(r))
	}
	resp := HealthResponse{
		ProtocolVersion: version.ProtocolVersion,
		ServerVersion:   version.ServerVersion,
		LibraryName:     cfg.LibraryName,
		LibraryRoots:    libraryRootBasenames(cfg.LibraryRoots),
		CertFingerprint: s.fingerprint,
		StartedAt:       s.startedAt,
		// TTL-cached for the same reason as the COUNT(*) scans above:
		// /v1/health is unauthenticated and unlimited, and the uncached
		// form ran a full interface enumeration (1 + N kernel dumps) per
		// request. See endpointsCache.
		Endpoints: s.HealthEndpoints(),
	}
	if authed {
		resp.ScanState = &scanState
	}
	if s.updater != nil {
		info := s.updater.UpdateInfo()
		// MinClientVersion stays UNAUTHENTICATED. It is the client-compat
		// floor, not server disclosure: iOS reads it before pairing to
		// decide whether to nudge the user toward an App Store update,
		// and it says nothing about this host's patch level. Dropping it
		// with the rest of this block would have broken that nudge — the
		// only reason it is called out is that it shares a source struct
		// with the three fields that do get withheld.
		resp.MinClientVersion = info.MinClientVersion
		if authed {
			// While update checks are off (backlog B761) nothing a check
			// found before is current, and none is advertised: an explicit
			// false, as for a bridge that has checked and found none, and
			// no version or notes. The client's floor above is no update.
			updateAvail := info.UpdateAvailable && !info.ChecksOff
			if !info.ChecksOff {
				resp.LatestServerVersion = info.LatestVersion
				resp.UpdateReleaseNotesURL = info.ReleaseNotesURL
			}
			// Local copy's address, not &info.UpdateAvailable directly —
			// robust if UpdateInfo ever returns a reused/looped struct.
			resp.UpdateAvailable = &updateAvail
		}
	}
	// Capability flag — non-nil pointer so the wire shape says
	// `false` explicitly (not omitted) when the server supports
	// the feature but has it turned off. Older servers without
	// the field surface as nil on iOS, which iOS treats as false.
	upscaleEnabled := s.upscaleActive()
	resp.UpscaleEnabled = &upscaleEnabled
	if !s.certNotAfter.IsZero() {
		notAfter := s.certNotAfter
		resp.CertNotAfter = &notAfter
	}
	// Public-mode autocert expiry — read live so background renewals
	// surface on the next /v1/health probe without restart. Zero
	// time means "no cert cached yet" (autocert hasn't completed the
	// first mint, or provider isn't wired); leave the field off the
	// wire in that case.
	if s.leCertNotAfterProvider != nil {
		if lena := s.leCertNotAfterProvider(); !lena.IsZero() {
			leNotAfter := lena
			resp.LECertNotAfter = &leNotAfter
		}
	}
	// Capability flags — see HealthResponse.Features doc above for the
	// stable-key convention. Order kept stable alphabetically so any
	// client comparing /v1/health response fingerprints (e.g. for
	// content-equality short-circuit caches) doesn't churn on every
	// poll. New keys append in alpha order.
	//
	// Gating rules:
	//   - `upscaleCompleteEvents`, `deleteVariants`, `operatorDrivenUpscale`:
	//     gated on the live upscale gate (`s.upscaleActive()`, the
	//     predicate `resp.UpscaleEnabled` reads) because iOS will skip
	//     4-of-5 ladder rungs when `upscaleCompleteEvents` is present
	//     and wait for an `upscale.complete` SSE event for a job it
	//     asked for. With the gate closed the bridge takes no such job
	//     (every enqueue path reads the same gate), so the flag goes
	//     with the feature. (Greptile P1 on PR #187.) Not because no
	//     event can come: since #781 serve builds the transcode pool
	//     and wires `SetOnJobComplete` on every bridge, and a job
	//     already rendering when the gate closed still completes and
	//     publishes one (a job still queued is dropped and publishes
	//     none, backlog B155). This said until 2026-09-29 that a bridge
	//     with upscale disabled has no pool and no callback (backlog
	//     B113).
	//   - `operatorDrivenUpscale` additionally requires a wired
	//     `batchCoordinator` — without it the /v1/upscale/batch
	//     endpoints surface 503 with nothing to fall back to.
	//     (CodeRabbit major on PR #204 round 2.)
	//   - `deleteVariants` additionally requires a wired
	//     `variantDeleter` so a feature-disabled deploy advertises
	//     honestly.
	//   - `pushEventsSupported` / `pairingEventsSupported`: gated on
	//     `s.eventBroker != nil` (and `s.pairing != nil` for the
	//     pairing variant). Orthogonal to `upscaleEnabled` — the
	//     event surfaces are wired by `StartEventBroker` whatever the
	//     upscale gate says.
	//
	// Alpha-sort stays correct by construction: each conditional
	// appends in lex order. Capacity 43 covers the current maximum
	// (atlasEnrichment + booklets + bridgeDSDChoice + bridgeOutput + carPlayOptimize +
	// cloudCopyReceiverV1 + deleteVariants +
	// demoMode + diagnosticsSummary + directMediaV1 + dlnaArtwork + dlnaServer + dsdRender +
	// dsdSilence +
	// favorites + favoritesRevisions + firstIndexedAt + keyTempo + localOutputs +
	// loudness + lyrics +
	// operatorDrivenUpscale + outputReading + pairingEventsSupported + playbackHistory +
	// playbackHistoryRead + playlistBackup + playlistFiles +
	// playlistFilesPaged + playlistListRevision +
	// playlistsCrossDevice + pushEventsSupported + rendererDiscovery +
	// sampleFormat + search + smartPlaylists + spectrum + syncEvents +
	// trackQuality + upscaleCompleteEvents + variantBumpsIndex + waveform +
	// wavpackApe).
	// `trackQuality` was missing from this enumeration — and so from the
	// count — until 2026-08-16; keep the list and the number in step when
	// adding a flag, since the list is the only thing that makes the
	// number checkable.
	feats := make([]string, 0, 43)
	// `atlasEnrichment` advertises the rich-tier Atlas metadata surface
	// (cfg.Atlas.Enabled): the bridge accepts POST /v1/atlas-ingest from the
	// closed-source app and serves GET /v1/atlas-meta/{release,artist}/{mbid}.
	// iOS gates its bio/description fetch-and-ferry flow on this. Alpha-sorts
	// first (`a` < `b`).
	if s.atlasMetaEnabled && s.atlasMetaStore != nil {
		feats = append(feats, "atlasEnrichment")
	}
	// `booklets` advertises GET /v1/booklet/{mbid} + the per-track
	// `bookletTag` manifest field (PDF album booklets, v1.8). Gated on the
	// booklet wiring (harvest-credential deployments only). Alpha-sorts
	// between `atlasEnrichment` and `carPlayOptimize` (a < b < c).
	if s.bookletStore != nil && s.bookletDir != "" {
		feats = append(feats, "booklets")
	}
	// `bridgeOutput` advertises that GET /v1/outputs lists the bridge's own
	// player, an element of kind bridge, whenever the player has an
	// identity (B470 PR 5b): serve's boot decision that the player is
	// enabled and serve holds its data directory's lock (bridgeOutputOn),
	// which probes, dials and starts nothing. A client tells a bridge older
	// than the element from one whose player has no identity yet by it.
	// Alpha-sorted between `bridgeDSDChoice` and `carPlayOptimize` (br < c).
	// `bridgeDSDChoice` advertises PUT /v1/outputs/{id}/dsd, the write of the
	// player's DAC's DSD choice (B728 B9 PR 3): exactly while the player's
	// gate holds and serve wired the write (WithBridgeDSDChoice). It sorts
	// between `booklets` and `bridgeOutput` (bo < bridgeD < bridgeO).
	bridgeOn := s.bridgeOutputOn()
	if bridgeOn && s.bridgeDSDChoice != nil {
		feats = append(feats, "bridgeDSDChoice")
	}
	if bridgeOn {
		feats = append(feats, "bridgeOutput")
	}
	upscaling := s.upscaleActive()
	if upscaling && s.carPlayOptimizeEnabled != nil && s.carPlayOptimizeEnabled() {
		feats = append(feats, "carPlayOptimize")
	}
	// `cloudCopyReceiverV1`: another bridge may send music here (upload.receiver,
	// uploads.go), so a bridge asks for this key before it uses /v1/uploads.
	// Never on a demo bridge, whose routes there are closed whatever the setting.
	if s.receivesUploads() {
		feats = append(feats, "cloudCopyReceiverV1")
	}
	if upscaling && s.variantDeleter != nil {
		feats = append(feats, "deleteVariants")
	}
	// `demoMode` advertises the read-only public demo posture: the
	// user-data stores (playlists / favorites / history) are unwired, so
	// their five flags are absent from this list and every user-data
	// mutation 404s with its typed code. Clients use this to label the
	// source as a demo and hard-lock their sync toggles rather than
	// present controls the server would refuse. Alpha-sorts between
	// `deleteVariants` and `diagnosticsSummary` (del < dem < dia).
	if s.demoMode {
		feats = append(feats, "demoMode")
	}
	// `diagnosticsSummary` advertises `/v1/diagnostics`. Always-on in
	// this build — the endpoint is unconditionally wired. Lexically
	// lands between `deleteVariants` and `dlnaServer`, which is why
	// the upscale gate above is split into two blocks instead of a
	// single contiguous one.
	feats = append(feats, "diagnosticsSummary")
	// `directMediaV1` advertises POST /v1/media-url (B1004 PR 3c): exactly
	// while the resolver was on at serve's start, whether or not its signer's
	// settings can run (a resolve the signer would answer is then 503
	// media_unavailable). Alpha-sorts between `diagnosticsSummary` and
	// `dlnaArtwork` (dia < dir < dl).
	if s.mediaResolver != nil {
		feats = append(feats, "directMediaV1")
	}
	// Read once for the four features that need the DLNA MediaServer: it may
	// start while this response is built (B1981), which then shows all of
	// them or none.
	dlnaOn := s.dlnaEnabled.Load()
	// `dlnaArtwork` advertises `/dlna/artwork/{key}` on the DLNA listener:
	// the same bytes as `/v1/artwork/{key}`, unauthenticated on the LAN
	// like `/dlna/file/`, so a renderer — which cannot send a bearer
	// token — can fetch the cover an `<upnp:albumArtURI>` names. An iOS
	// build gates emitting that URI to a renderer on this flag: a strict
	// renderer that 404s the albumArtURI may decline the whole item, so
	// the URI must never be emitted against a bridge that lacks the
	// route. AND-gated like `rendererDiscovery`: the DLNA listener must be
	// up (the route lives on its mux) and the artwork read path must be
	// wired (without it ServeArtwork answers 503 to every key). Alpha-sorts
	// between `diagnosticsSummary` and `dlnaServer` (dia < dlnaA < dlnaS).
	if s.dlnaArtworkActive(dlnaOn) {
		feats = append(feats, "dlnaArtwork")
	}
	// `dlnaServer` advertises the bridge's opt-in LAN-only DLNA
	// MediaServer (`internal/dlna/` package, a parallel http.Server that
	// serves only the LAN-eligible interfaces' addresses and loopback,
	// backlog B48). iOS clients can use this to choose between
	// SSDP-discovered renderers and bridge-routed DLNA delivery; the
	// actual MediaServer binding lives in cmd/bridge/main.go and refuses
	// to start in public deployment mode regardless of this flag.
	if dlnaOn {
		feats = append(feats, "dlnaServer")
	}
	// `dsdRender` advertises the DSD → PCM renditions: `POST /v1/upscale`
	// accepts DSD sources for `kind: "optimize"` (the compact
	// `optimized-dsd-*` tier) and the `kind: "pcm"` faithful tier, and
	// the manifest's `Track.variants` may carry `appliedGainDB`. Gated on
	// the same live predicate the kind gate uses (upscale active AND the
	// operator flag AND ffmpeg with the dsd_* decoders), so a client never
	// sees the flag on a bridge that would answer 503. Alpha-sorts between
	// `dlnaServer` and `dsdSilence` (dl < dsdR < dsdS).
	if s.dsdRenderActive() {
		feats = append(feats, "dsdRender")
	}
	// `dsdSilence` advertises GET/HEAD /dlna/silence/dsd/<fs>.dsf, the
	// stereo DSD silence a client plays instead of stopping a DSD cast.
	// Same gate as `dlnaServer`: the route lives on the DLNA listener,
	// which public mode never starts. Alpha-sorts between `dsdRender`
	// and `favorites` (dsdR < dsdS < f).
	if dlnaOn {
		feats = append(feats, "dsdSilence")
	}
	// `favorites` advertises GET/PUT /v1/favorites (the user-wide track +
	// album favorites backup singleton). Gated on the store being wired so
	// a deploy without it advertises honestly and iOS hides the backup
	// toggle. `favoritesRevisions` advertises the revision compare-and-swap,
	// the tombstones and the favorites ETag. Alpha-sorted
	// favorites < favoritesRevisions < firstIndexedAt < keyTempo.
	if s.favoritesStore != nil {
		feats = append(feats, "favorites", "favoritesRevisions")
	}
	// firstIndexedAt is a library fact. It is advertised once every
	// track row has a date, including on a demo bridge. The count is
	// cached with the other health counts: ready sticks for the
	// process, a miss is rechecked, and a timeout is not stored.
	if s.healthCounts.firstIndexedAtReady(r.Context(), s.manifest) {
		feats = append(feats, "firstIndexedAt")
	}
	if s.analysisActive() {
		// `keyTempo` advertises that this bridge fills Track.keyRoot /
		// keyMode (estimated musical key) and Track.bpm (when the source
		// has no BPM tag) from offline analysis. Same analysis-active gate
		// as `waveform`/`loudness`. Alpha-sorted between `firstIndexedAt`
		// and `localOutputs`.
		feats = append(feats, "keyTempo")
	}
	// `localOutputs` advertises GET /v1/outputs: on while output.mpd
	// resolves on and this host is Linux (the MPD gate, mpdOn), or while
	// serve's player is enabled with its data directory's lock (bridgeOn,
	// above; B470 PR 5b). The MPD gate is asked here on every request,
	// whatever bridgeOn says, never short-circuited by it: its true answer
	// starts the loopback track route (OnActive) and is the route's answer
	// (activeNow). Alpha-sorted between `keyTempo` and `loudness`.
	// `outputReading` (GET /v1/outputs/{id}/reading, below) is on the MPD
	// gate alone, asked once.
	mpdOn := s.localOutputs != nil && s.localOutputs.Active(r.Context())
	if mpdOn || bridgeOn {
		feats = append(feats, "localOutputs")
	}
	if s.analysisActive() {
		// `loudness` advertises that this bridge populates
		// Track.replayGainTrackDB from offline EBU R128 analysis when the
		// source carries no ReplayGain tag, so iOS can trust a present
		// value as either tag-curated or analysis-derived. Same
		// analysis-active gate as `waveform`. Alpha-sorted between
		// `localOutputs` and `lyrics`.
		feats = append(feats, "loudness")
	}
	// `lyrics` advertises GET /v1/lyrics?path=… plus the additive
	// Track.lyricsTag (Mirror-PR B1). Gated on the store being wired, not
	// on analysis. Alpha-sorted between `loudness` and
	// `operatorDrivenUpscale` (lo < ly < o).
	if s.lyricsStore != nil {
		feats = append(feats, "lyrics")
	}
	if s.upscaleActive() {
		if s.batchCoordinator != nil {
			feats = append(feats, "operatorDrivenUpscale")
		}
	}
	// `outputReading` advertises GET /v1/outputs/{id}/reading, the live
	// reading of an output's DAC and the bridge's verdict on it (B473 B3).
	// Its own key, on the MPD gate alone (B470 PR 5b): the reading probes
	// and dials MPD for any well-formed id, so a bridge whose localOutputs
	// is its player's alone has no reading route; and a bridge built
	// between B2 and B3 answers /v1/outputs and has none either, so a
	// client keyed on localOutputs alone would ask it for one. Alpha-sorted
	// between `operatorDrivenUpscale` and `pairingEventsSupported`.
	if mpdOn {
		feats = append(feats, "outputReading")
	}
	if s.eventBroker != nil && s.pairing != nil {
		feats = append(feats, "pairingEventsSupported")
	}
	// `playbackHistory` advertises POST /v1/history/batch;
	// `playbackHistoryRead` advertises the GET /v1/history all-devices
	// read feed (user-wide listening history). Both gated on the history
	// store being wired (one wiring backs both routes). Lexically
	// playbackHistory < playbackHistoryRead (prefix) < playlistBackup
	// (playb < playl), so they append in this order.
	if s.historyStore != nil {
		feats = append(feats, "playbackHistory", "playbackHistoryRead")
	}
	// `playlistBackup` advertises the /v1/playlists backup endpoints;
	// `playlistsCrossDevice` advertises that backups are USER-WIDE on
	// this bridge — any paired device can list/restore/update/delete any
	// playlist (restore is initiable from any device), and the
	// `playlist_conflict` 409 is never emitted. Both gated on
	// `s.playlistStore != nil` so a deploy without the store advertises
	// honestly and iOS hides the backup surface. `playlistListRevision`
	// advertises the list ETag and baseLastModifiedAt. Lexically
	// pairingEventsSupported < playlistBackup < playlistListRevision <
	// playlistsCrossDevice ('B' < 'L' < 's') < pushEventsSupported.
	if s.playlistStore != nil {
		feats = append(feats, "playlistBackup")
	}
	// `playlistFiles` advertises GET /v1/playlist-files, the playlist files
	// the scanner read from the library (backlog B431). Gated on the index
	// being wired, which serve does on every bridge, the demo included: it
	// is library data, read-only, not one of the user-data stores the demo
	// leaves unwired. Lexically playlistBackup < playlistFiles <
	// playlistListRevision ('B' < 'F' < 'L'), so it splits that block.
	// `playlistFilesPaged` says the feed is paged (backlog B442): `version`
	// and `nextCursor` on every page, `after` to read the next, a 410 for a
	// cursor the feed has moved past, and no file tooLarge for want of room.
	// A bridge with playlistFiles alone serves the single document of
	// B431, whose 8 MiB answer left later files tooLarge; a client that
	// imports from the feed asks for both. "playlistFiles" < "playlistFilesPaged"
	// (a prefix sorts first).
	if s.playlistFileStore != nil {
		feats = append(feats, "playlistFiles", "playlistFilesPaged")
	}
	if s.playlistStore != nil {
		feats = append(feats, "playlistListRevision", "playlistsCrossDevice")
	}
	if s.eventBroker != nil {
		feats = append(feats, "pushEventsSupported")
	}
	// `rendererDiscovery` advertises the bridge's SSDP MediaRenderer
	// cache + `GET /v1/renderers` endpoint (PR 5). Gated AND-wise
	// on `s.dlnaEnabled` (sibling DLNA MediaServer must be running
	// so the UDN namespace stays coherent) AND `s.rendererDiscovery
	// != nil` (operator opted in via `cfg.DLNA.Discovery.Enabled
	// = true` AND the LAN-eligible interface picker succeeded).
	// Alpha-sorted between `pushEventsSupported` and
	// `upscaleCompleteEvents` (p < r < u).
	if dlnaOn && s.rendererDiscovery.Load() != nil {
		feats = append(feats, "rendererDiscovery")
	}
	// sampleFormat is a library fact, like firstIndexedAt (backlog B513):
	// the manifest serves Track.sampleFormat, and the backfill of the rows
	// indexed before it is complete (a header pass ran to its end), so
	// every row that can have a kind has it and a client's one-time full
	// sync on seeing the key reads them all; a kind decided after that
	// reaches it by a delta. Cached like firstIndexedAt. Alpha-sorted
	// between rendererDiscovery and search (r < sa < se).
	if s.healthCounts.sampleFormatReady(r.Context(), s.manifest) {
		feats = append(feats, "sampleFormat")
	}
	// `search` advertises GET /v1/search. Gated on a RUNTIME fact, not a
	// config toggle: FTS5 is compiled into the SQLite driver or it is
	// not, for the process lifetime, and a bridge whose probe failed at
	// migration time must never advertise a capability its endpoint would
	// 503. Alpha-sorted between rendererDiscovery and smartPlaylists
	// (r < se < sm).
	if s.searchAvailable() {
		feats = append(feats, "search")
	}
	// `smartPlaylists` advertises GET /v1/smart-playlists (server-generated
	// dynamic feeds). Gated on the store being wired AND the live toggle,
	// so a hot-applied cfg.SmartPlaylists.Enabled=false stops advertising
	// a capability the endpoint now 404s — the two must not disagree.
	// Alpha-sorted between rendererDiscovery and upscaleCompleteEvents
	// (r < s < u).
	if s.smartPlaylistsActive() {
		feats = append(feats, "smartPlaylists")
	}
	// `spectrum` advertises GET /v1/spectrum?path=… plus the additive
	// `bandwidthHz` field on the manifest Track — the file-provenance
	// measurement. Gated on the SAME analysis switch as `waveform`, because
	// they are two products of one decode; a bridge advertising one always
	// has the machinery for the other, though an individual track may carry
	// a waveform and no spectrum (analysis predating wf6). Alpha-sorted
	// between smartPlaylists and trackQuality (sm < sp < t).
	if s.analysisActive() {
		feats = append(feats, "spectrum")
	}
	// `syncEvents` advertises that favorites.changed, playlists.changed and
	// library.changed are published on GET /v1/events. It is set only where
	// serve wires that publisher. A demo bridge leaves it unset. Alpha-sorted
	// between spectrum and trackQuality.
	if s.syncEvents {
		feats = append(feats, "syncEvents")
	}
	// `trackQuality` advertises the wf4 quality scalars —
	// Track.truePeakDB (48 kHz-rendering true peak), Track.drScore
	// (community DR), Track.audioMD5State (FLAC audio-checksum
	// verification). Same analysis-active gate as `waveform`; iOS treats
	// field absence as absence either way (additive), the flag exists
	// for discoverability. Alpha-sorted between `smartPlaylists` and
	// `upscaleCompleteEvents` (s < t < u).
	if s.analysisActive() {
		feats = append(feats, "trackQuality")
	}
	if s.upscaleActive() {
		feats = append(feats, "upscaleCompleteEvents")
	}
	feats = append(feats, "variantBumpsIndex")
	if s.analysisActive() {
		// Offline audio analysis is active — iOS may fetch
		// `GET /v1/waveform?path=…` for any track whose manifest row
		// carries a `waveformTag`. Alpha-sorted after `variantBumpsIndex`
		// (`w` > `v`).
		feats = append(feats, "waveform")
	}
	// `wavpackApe` advertises the client format gate (backlog B489): this
	// bridge indexes WavPack (.wv) and Monkey's Audio (.ape) files and
	// serves their rows only to a request that declares the format in
	// X-Bridge-Formats (`wavpack`, `ape`), so an app that plays them knows to
	// send it. Every bridge from this build on: the gate is not a setting.
	// Alpha-sorted last (`waveform` < `wavpackApe`: "wave" < "wavp").
	feats = append(feats, "wavpackApe")
	resp.Features = feats
	// Per-root reachability (v1.2 additive). Probed through the same TTL
	// cache the list/stat handlers use, so a 1Hz iOS /v1/health poll
	// doesn't restat network mounts every tick. Omitted entirely (via
	// omitempty) on bridges with no configured roots — test harness shape.
	if s.reachability != nil {
		resp.Roots = s.probeAllRoots(r.Context())
	}
	// UPnP upstream advertisement (additive, no protocol bump). Populated
	// only when the operator opted into `upnpUpstream.enabled = true` AND
	// cmd/bridge wired the public provider — pre-feature deploys serve
	// the same wire shape as before (`omitempty` drops the empty slice).
	// The provider is the chokepoint that translates configured-server
	// rows + discovery cache + manifest routed-track count into the
	// minimal public DTO; see UPnPUpstreamPublicServer for the field
	// rationale.
	if s.upnpPublicProvider != nil {
		// TTL-cached: /v1/health is unauthenticated and can be flooded, so
		// the per-server COUNT(*) scans on upnp_track_routing run at most
		// ~once per publicServersTTL rather than per request. See
		// publicServersCache.
		resp.UPnPUpstreamServers = s.publicServers.servers(r.Context(), s.upnpPublicProvider)
	}
	writeJSON(w, http.StatusOK, resp)
}

// HealthEndpoints is the endpoint URLs `/v1/health` serves now, its very
// snapshot: the same provider (reachableEndpoints) through the same cache
// (endpointsCache, endpointsTTL), so a caller has exactly what a client of
// `/v1/health` could have read: an address that disappears stays in it
// until the snapshot refreshes, and a walk that could list only part of the
// interfaces gives the part it listed. The player's Insert takes a host from
// it (B470 PR 5a4: 1-bit builds a track's URI from these endpoints). The
// slice is the cache's: read-only.
func (s *Server) HealthEndpoints() []string {
	return s.endpointsCache.endpoints(s.reachableEndpoints)
}

// reachableEndpoints is the flat, URL-only form of ReachableEndpoints —
// what `/v1/health.endpoints` carries (behind endpointsCache; see there
// for why the unauthenticated route is TTL-capped).
func (s *Server) reachableEndpoints() []string {
	return endpointURLs(s.ReachableEndpoints())
}

// ReachableEndpoints enumerates LAN + mDNS + Tailscale URLs for the
// bridge — THE list `/v1/health` advertises, with each entry's class
// kept. Fresh on each call so adding / removing a network interface
// (Tailscale up, Wi-Fi down) takes effect on the next heartbeat without
// requiring a restart. Cost is a `net.Interfaces()` + `.Addrs()` walk —
// cheap enough to not warrant caching for the host-network part.
//
// Exported because the admin console consumes the same list: the
// pairing QR bakes it into `onebit://pair?urls=` (so a phone paired on
// Wi-Fi has the Tailscale fallback recorded and can roam without a
// re-pair) and the Settings "Reachable endpoints" panel renders it with
// the class tags. Both used to call `advertise.Endpoints` directly and
// silently lost every Tailscale entry when PR #269 moved that append
// here — a refactor that unified the two Tailscale modes onto this one
// path and left the two admin-side consumers on the old one. Wired
// into `admin.Deps.Endpoints` in cmd/bridge/main.go; there is no second
// enumeration to keep in step. Admin calls are operator-driven and
// loopback / session-authed, so they take the fresh walk rather than
// the health route's cache; the Tailscale snapshot underneath still
// rides its own 5s TTL.
//
// In `tsnet` mode the embedded tsnet node's MagicDNSName + tailnet IPs
// are appended from `s.cachedTailscaleStatus()` (5s TTL — see
// `tailscaleStatusTTL`). The append happens BEFORE the class-stable
// sort + dedupe so that a duplicate URL (e.g. an operator who
// hardcoded the magic-DNS URL into `customEndpoints` as a pre-fix
// workaround) ends up classified as `ClassTailscaleDNS` rather than
// `ClassCustom`, keeping the URL ranked correctly in the iOS endpoint
// selector's hint order.
//
// Returns nil when the listen address cannot name a port (`:0` and
// parse failures) — the same "no advertisable address" answer the
// health route has always given.
func (s *Server) ReachableEndpoints() []advertise.Endpoint {
	cfg := s.cfgHolder.Load()
	_, portStr, err := net.SplitHostPort(cfg.ListenAddress)
	if err != nil {
		return nil
	}
	// `port` retained only for the >0 sanity check on the listen
	// address; everything downstream uses `portStr` directly so we
	// don't `strconv.Itoa(port)` once per synthesized endpoint.
	port, err := strconv.Atoi(portStr)
	if err != nil || port <= 0 {
		return nil
	}
	// **Public-mode short-circuit (PR 5)**: VPS deployments must
	// not leak internal hostnames / LAN IPs / Tailscale URLs to
	// iOS clients. The only endpoints the operator wants
	// advertised are the customEndpoints they explicitly declared
	// (operator's public domain via reverse proxy + optional
	// alt routes) and the autocert public domain. Skip the host-
	// interface walk + the Tailscale append entirely.
	if cfg.IsPublic() {
		eps := publicModeEndpoints(cfg, portStr)
		return classStableUnique(eps)
	}
	params := advertise.Params{
		Port:            port,
		CustomEndpoints: cfg.CustomEndpoints,
		// The live setting: a converted host name's `.local` endpoint is
		// listed only while the bridge's responder, the one that answers
		// it, is meant to run (backlog B739's second round).
		MDNS: cfg.EffectiveMDNSEnabled(),
	}
	if s.certIPs != nil {
		params.NamedByCert = s.certNames
		params.HeldBack = s.heldBack.note
	}
	eps := advertise.Endpoints(params)
	// Tailscale advertising now flows ENTIRELY through the api-layer
	// provider for both `cli` and `tsnet` modes. The advertise package
	// is no longer Tailscale-aware (no CLI shell-out, no utun
	// interface-walk gate). `disabled` mode skips this path entirely.
	//
	// Empty mode is resolved to "cli" here matching `config.TailscaleConfig
	// .EffectiveMode()`'s default at validate time. Operators with no
	// `tailscale:` block in YAML (the common pre-tsnet shape) carry
	// `cfg.Tailscale.Mode == ""`; treating that as a skip would silently
	// drop the host's Tailscale advertising those operators relied on
	// before PR #267 (a regression Gemini caught on PR #269).
	mode := cfg.Tailscale.Mode
	if mode == "" {
		mode = "cli"
	}
	if mode == "cli" || mode == "tsnet" {
		eps = s.appendTailscaleEndpoints(eps, portStr, mode)
	}
	return classStableUnique(eps)
}

// appendTailscaleEndpoints adds the local Tailscale node's
// MagicDNSName + tailnet IPs to `eps` when the cached `TailscaleProvider`
// snapshot reports the node is fully up. Gate logic differs by mode:
//
//   - `tsnet`: `BackendState == "Running"` (the embedded node's in-process
//     LE cert is provisioned only at Running; pre-auth states would
//     route iOS to a self-signed cert and trip ATS — the same failure
//     PR #267 closed).
//   - `cli`: `CertPresent` (the LE cert is on disk under
//     `data/tailscale/lecert/{...}.crt` once `tailscale cert` minted it;
//     pre-mint, the SNI switcher falls through to the self-signed cert
//     for any `.ts.net` SNI and ATS rejects → operator sees TLS error).
//     `BackendState` is intentionally NOT consulted in cli mode — the
//     cli-side `tailscale.Detect()` reads only `Self.{HostName,DNSName,
//     TailscaleIPs}` + `MagicDNSSuffix`, never the daemon's BackendState
//     (it's not a useful signal there: `tailscale status --json`
//     succeeding at all implies the daemon is up).
//
// No-op when:
//   - the provider isn't wired (`s.tailscaleStatus` nil — collapses
//     `cachedTailscaleStatus` to a zero value, which fails both gates),
//   - `MagicDNSName == ""` (MagicDNS can be tailnet-disabled in any
//     mode; the LE cert covers the hostname only so IP-only
//     advertising offers no usable TLS path).
func (s *Server) appendTailscaleEndpoints(eps []advertise.Endpoint, portStr string, mode string) []advertise.Endpoint {
	snap := s.cachedTailscaleStatus()
	if snap.MagicDNSName == "" {
		return eps
	}
	switch mode {
	case "tsnet":
		if snap.BackendState != "Running" {
			return eps
		}
	case "cli":
		if !snap.CertPresent {
			return eps
		}
	default:
		// Defensive — the caller already gates on mode but a future
		// refactor that widens the call site shouldn't accidentally
		// advertise without a known-good gate.
		return eps
	}
	magicDNS := strings.TrimSuffix(snap.MagicDNSName, ".")
	eps = append(eps, advertise.Endpoint{
		URL:   fmt.Sprintf("https://%s", net.JoinHostPort(magicDNS, portStr)),
		Class: advertise.ClassTailscaleDNS,
	})
	for _, ipStr := range snap.TailscaleIPs {
		// IP strings come from either `ipnstate.Status.Self.TailscaleIPs`
		// (tsnet mode) or `tailscale status --json`'s `Self.TailscaleIPs`
		// (cli mode) — both are guaranteed well-formed addresses.
		// `strings.Contains(":")` is a sufficient v4-vs-v6 discriminator
		// without `net.ParseIP`'s 16-byte allocation per IP.
		class := advertise.ClassTailscaleV4
		if strings.Contains(ipStr, ":") {
			class = advertise.ClassTailscaleV6
		}
		eps = append(eps, advertise.Endpoint{
			URL:   fmt.Sprintf("https://%s", net.JoinHostPort(ipStr, portStr)),
			Class: class,
		})
	}
	return eps
}

// publicModeEndpoints returns the endpoint set for a public-mode
// VPS deployment: the operator-declared customEndpoints and the
// autocert public domain. LAN / mDNS / Tailscale enumeration is
// intentionally skipped — those would leak VPS-internal
// hostnames (private RFC 1918 addresses, the host's docker0
// bridge, …) to iOS clients, and the operator's iOS app dials
// only the public domain anyway.
//
// The autocert domain is synthesized as `https://<domain>` when
// port is the https default (:443) or `https://<domain>:<port>`
// otherwise. Matching the shape `cmd/bridge/init.go` writes into
// the customEndpoints seed avoids near-duplicate entries when
// the operator declares the same domain in both fields and the
// dedupe downstream collapses the pair instead of admitting two
// URLs that differ only by the implicit https default
// (`https://h` vs `https://h:443` would otherwise be distinct
// strings to classStableUnique — Gemini medium on PR #295).
//
// **It is skipped entirely when customEndpoints already names that
// HOST**, because `portStr` is the port this process listens on,
// which is only the port clients dial when nothing remaps it. Behind
// a proxy that does — the hosted layout, where each bridge listens on
// a loopback high port and is published on one shared external port —
// synthesizing it advertises an address no client can reach, and iOS
// puts every advertised URL into its failover rotation. The operator
// declaring the host in customEndpoints is them saying what the real
// address is; the string dedupe downstream cannot see it, because the
// two URLs differ in the port.
func publicModeEndpoints(cfg *config.Config, portStr string) []advertise.Endpoint {
	eps := make([]advertise.Endpoint, 0, len(cfg.CustomEndpoints)+1)
	declared := make(map[string]bool, len(cfg.CustomEndpoints))
	for _, raw := range cfg.CustomEndpoints {
		if raw = strings.TrimSpace(raw); raw != "" {
			eps = append(eps, advertise.Endpoint{URL: raw, Class: advertise.ClassCustom})
			if h := endpointHost(raw); h != "" {
				declared[h] = true
			}
		}
	}
	if d := strings.TrimSpace(cfg.Autocert.Domain); d != "" && !declared[strings.ToLower(d)] {
		u := "https://" + d
		if portStr != "443" {
			u += ":" + portStr
		}
		eps = append(eps, advertise.Endpoint{URL: u, Class: advertise.ClassCustom})
	}
	return eps
}

// endpointHost is the lowercased hostname of an advertised URL, or "" if it has
// none. Used to decide whether the operator has already declared the autocert
// domain, which is a question about the HOST and not about the whole URL — the
// existing string dedupe downstream only collapses a byte-identical pair.
func endpointHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// classStableUnique applies the class-stable sort + dedupe that
// `ReachableEndpoints` returns. Sort happens BEFORE
// dedupe so that a duplicate URL across classes (the canonical
// case: an operator hardcoded the magic-DNS URL into
// `customEndpoints` as a pre-tsnet-auto-advertising workaround,
// producing both a `ClassCustom` and a `ClassTailscaleDNS` entry
// for the same URL) lands in the result under the lower-numbered
// (higher-priority) class — `ClassTailscaleDNS` (3) wins over
// `ClassCustom` (7). A dedupe-first pass would keep insertion-order
// (`ClassCustom` first) and demote the URL to the bottom of the
// ranking.
func classStableUnique(eps []advertise.Endpoint) []advertise.Endpoint {
	sort.SliceStable(eps, func(i, j int) bool {
		return eps[i].Class < eps[j].Class
	})
	seen := make(map[string]bool, len(eps))
	unique := eps[:0]
	for _, e := range eps {
		if seen[e.URL] {
			continue
		}
		seen[e.URL] = true
		unique = append(unique, e)
	}
	return unique
}

// endpointURLs flattens a classed endpoint list to its URLs, in order.
// A fresh slice, never a view: the health route parks the result in
// endpointsCache and shares it read-only across a TTL window. nil stays
// nil so reachableEndpoints keeps its pre-split shape on the no-port
// path — not that the wire can tell: HealthResponse.Endpoints is
// `omitempty`, which drops nil and empty alike.
func endpointURLs(eps []advertise.Endpoint) []string {
	if eps == nil {
		return nil
	}
	out := make([]string, len(eps))
	for i, e := range eps {
		out[i] = e.URL
	}
	return out
}

// manifestHandler serves GET /v1/manifest?since=<rfc3339> with the current
// library index (or a since-filtered delta), OR — if `?limit=` is set —
// one page of a paginated full-manifest walk driven by `?cursor=`.
// Returns 503 if no manifest provider is wired up yet (early boot /
// test harness).
//
// Query parameter combinations:
//   - no params               → full manifest, v1.0 behaviour
//   - ?since=<rfc3339>        → since-delta (never paginated, by
//     construction small)
//   - ?limit=N[&cursor=<opq>] → paginated full manifest (v1.1). Empty
//     cursor requests the first page; the
//     caller iterates until NextCursor is nil.
//
// `?limit=` + `?since=` together returns 400 — mixing the two would
// need a composite (timestamp, path) cursor for ordering stability,
// and since-deltas are bounded anyway.
//
// Every row, tombstone and count is the view the request declared in
// X-Bridge-Formats (formats.go), and the response varies on it. A page
// cursor continues only the view that made it: one made for another view
// is a 410 `manifest_cursor_view`, and the client starts again from the
// first page.
func (s *Server) manifestHandler(w http.ResponseWriter, r *http.Request) {
	if s.manifest == nil {
		writeError(w, http.StatusServiceUnavailable, "scan_in_progress", "manifest not ready")
		return
	}
	view := requestFormats(r)
	varyOnFormats(w.Header())
	// safeQuery preserves literal '+' in query values — load-bearing for
	// RFC3339 ?since= timestamps with positive timezone offsets like
	// 2026-05-23T15:40:00+02:00, which the stdlib's r.URL.Query() would
	// otherwise decode to a space and break time.Parse downstream. See
	// internal/api/query.go for the rationale.
	q := safeQuery(r)
	sinceRaw := q.Get("since")
	limitRaw := q.Get("limit")

	if sinceRaw != "" && limitRaw != "" {
		writeError(w, http.StatusBadRequest, "bad_request",
			"`since` and `limit` are mutually exclusive; pagination applies to full-manifest requests only")
		return
	}

	// Paginated path.
	if limitRaw != "" {
		limit, err := strconv.Atoi(limitRaw)
		if err != nil || limit <= 0 {
			writeError(w, http.StatusBadRequest, "bad_request",
				"limit must be a positive integer, got "+limitRaw)
			return
		}
		// Cap the page size at a reasonable ceiling so a client
		// requesting `limit=10000000` can't allocate a huge response
		// that DoSes the server or the iOS side's JSON decoder.
		const maxPageLimit = 5000
		if limit > maxPageLimit {
			limit = maxPageLimit
		}
		cursor := q.Get("cursor")
		body, err := s.manifest.BuildManifestPage(r.Context(), cursor, limit, view)
		if errors.Is(err, manifest.ErrCursorOfAnotherView) {
			writeError(w, http.StatusGone, "manifest_cursor_view",
				"this cursor was made for another set of formats; start again from the first page")
			return
		}
		if err != nil {
			writeErrorLog(w, r, http.StatusInternalServerError, "internal",
				"the bridge couldn't build this manifest page", err)
			return
		}
		// gzip the page on the wire, same as the legacy single-shot path
		// below — a max 5000-track page is several MB of JSON and shipped
		// uncompressed before this. `body` is fully built in memory here,
		// so no deferredStatusWriter is needed (no late-5xx window).
		writeJSONGzip(w, r, http.StatusOK, body)
		return
	}

	// Legacy single-shot path (full manifest or since-delta). Streamed
	// to bound peak memory on Pi-class hosts with 50k-track libraries —
	// the prior in-memory builder allocated >200 MB during a single
	// request and OOM-killed the process. Headers go out before the
	// first track row; mid-stream errors can only be logged.
	var since time.Time
	if sinceRaw != "" {
		parsed, err := time.Parse(time.RFC3339Nano, sinceRaw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request",
				"since must be an RFC3339 timestamp, got "+sinceRaw)
			return
		}
		since = parsed
	}
	// Defer WriteHeader until the streamer writes its first byte, so
	// failures inside WriteManifest's pre-stream DB reads (ListFolders,
	// CountTracks, EnrichmentCounts) can still surface as a structured
	// 5xx instead of a 200-with-truncated-body that breaks iOS-side
	// JSON decode (Qodo #1 on PR #70). Once any byte has gone out we
	// can only log the error — headers are committed.
	w.Header().Set(headerContentType, contentTypeJSON)

	// Negotiate gzip on the wire. JSON manifests compress 3–5× on
	// typical libraries (50k tracks: ~150 MB identity → ~30–40 MB
	// gzip). iOS URLSession sends `Accept-Encoding: gzip, deflate,
	// br` by default and transparently decompresses, so the win is
	// fully wire-side with no client change. SSE endpoints
	// (events.go, pairing.go) explicitly set Content-Encoding:
	// identity to defeat buffering middleware and have their own
	// trip-wire tests — which is why this gzip lives at the
	// manifest handler ONLY, not as global middleware.
	useGzip := acceptsGzip(r)
	if useGzip {
		addVary(w.Header(), "Accept-Encoding")
		w.Header().Set(headerContentEncoding, "gzip")
	}

	dw := &deferredStatusWriter{w: w, status: http.StatusOK}

	// Build the writer chain. The gzip writer sits between the
	// JSON encoder and the deferredStatusWriter so:
	//   - WriteManifest writes JSON tokens to gz
	//   - gz emits compressed bytes to dw
	//   - dw triggers WriteHeader(200) on the first compressed byte
	// The pre-stream-DB-error path stays intact: if WriteManifest
	// returns before producing any byte, gz hasn't been written
	// either, dw.written is false, and the early-error branch below
	// strips the encoding headers and emits a structured 5xx.
	var bodyWriter io.Writer = dw
	var gz *gzip.Writer
	if useGzip {
		gz = manifestGzipPool.Get().(*gzip.Writer)
		gz.Reset(dw)
		bodyWriter = gz
		// `Put` AFTER `Close` per the documented contract — see
		// manifestGzipPool's docblock. The defer is unconditional
		// so a panic mid-WriteManifest still returns the writer
		// to the pool (the Close path further down is the happy-
		// path trailer-flush; this defer is the safety net).
		defer manifestGzipPool.Put(gz)
	}

	// Pass r.Context() so a client disconnect mid-stream (slow network,
	// iOS backgrounded mid-sync, attacker slow-reading) interrupts the
	// SQLite scan within the next per-row check instead of running to
	// EOF holding the read lock and CPU.
	writeErr := s.manifest.WriteManifest(r.Context(), bodyWriter, since, view)

	// Flush the gzip trailer ONLY if any compressed byte already
	// reached the wire. `dw.written` is the authoritative signal:
	// gzip.Writer emits its 10-byte header on first Write, and that
	// first byte goes through dw — so gzip-was-touched ⇔ dw.written.
	// On the early-error path (WriteManifest returns before writing
	// anything), gz.Close() would emit a ~20-byte gzip header+trailer
	// for an empty stream, committing WriteHeader(200) and stealing
	// the structured 5xx the error branch below tries to emit. Skip
	// the close in that case and let the error path write a clean
	// uncompressed 500.
	if useGzip && dw.written {
		if closeErr := gz.Close(); closeErr != nil {
			if writeErr == nil {
				writeErr = closeErr
			} else {
				// A close error AFTER a non-nil writeErr (mid-
				// stream DB fault) is the broken-pipe trailer-
				// write — usually `connection reset by peer`.
				// Pre-pool this was silently masked; now log at
				// debug so production monitoring can correlate
				// trailer-failures with the underlying writeErr
				// when investigating a "client disconnect rate
				// spike" alert.
				logger.Debug("manifest gzip trailer Close failed",
					"err", closeErr, "writeErr", writeErr)
			}
		}
	} else if useGzip && writeErr == nil {
		// WriteManifest succeeded but produced zero bytes (empty
		// library — no tracks, no folders). The negotiation headers
		// were set up-front, but a zero-byte response with
		// Content-Encoding: gzip is invalid (gzip needs at least the
		// 10-byte header + 8-byte trailer). iOS URLSession honors
		// Content-Encoding and would surface a transport error trying
		// to decompress nothing. Strip the encoding headers so the
		// client sees a plain empty 200 — same shape as the pre-stream
		// error path below, without the 5xx.
		w.Header().Del(headerContentEncoding)
		dropVary(w.Header(), "Accept-Encoding")
	}

	if writeErr != nil {
		if !dw.written {
			// Headers haven't been committed yet. Strip the gzip-
			// negotiation headers BEFORE writeError so the JSON
			// error body isn't misinterpreted as gzip by the client
			// (URLSession would surface a transport error and
			// silently retry, masking the real DB failure).
			w.Header().Del(headerContentEncoding)
			dropVary(w.Header(), "Accept-Encoding")
			// A client that disconnected (or hit its own deadline)
			// before the first body byte is the normal iOS-backgrounds-
			// mid-sync case, NOT a server fault — demote to debug and
			// bail without a 5xx, mirroring the post-write branch below
			// (gemini medium review on PR #117). Otherwise a slow-network
			// drop during the initial CountTracks / first read would log
			// at Error and trigger the same false-positive monitoring
			// alerts that fix was meant to suppress.
			if errors.Is(writeErr, context.Canceled) || errors.Is(writeErr, context.DeadlineExceeded) {
				logger.Debug("manifest stream cancelled by client before first write", "err", writeErr)
				return
			}
			// writeErrorLog, not writeError(err.Error()): the wrapped
			// SQLite error can embed driver detail / DB-file path
			// fragments, and the 5xx contract keeps those out of wire
			// bodies (they land in the server log instead).
			writeErrorLog(w, r, http.StatusInternalServerError, "internal",
				"the bridge couldn't build the manifest", writeErr)
			return
		}
		// Demote client-disconnect errors to debug — context.Canceled
		// is the normal outcome when an iOS client backgrounds the app
		// mid-sync or a slow network drops the connection. Pre-fix
		// these surfaced at .Error() and would have triggered
		// false-positive alerts in production monitoring (gemini medium
		// review on PR #117). DeadlineExceeded gets the same treatment
		// — it represents a client-imposed deadline, not a server
		// failure. Any other mid-stream error (DB read fault, fs
		// unmount) still logs at .Error().
		if errors.Is(writeErr, context.Canceled) || errors.Is(writeErr, context.DeadlineExceeded) {
			logger.Debug("manifest stream cancelled by client", "err", writeErr)
		} else {
			logger.Error("manifest stream", "err", writeErr)
		}
	}
}

// deferredStatusWriter holds back WriteHeader until the wrapped writer
// is first written to. Used by the streaming-manifest path so a DB
// failure before the first body byte can still produce a structured
// HTTP error response. After the first Write, behaviour is identical
// to the underlying ResponseWriter.
type deferredStatusWriter struct {
	w       http.ResponseWriter
	status  int
	written bool
}

func (d *deferredStatusWriter) Write(b []byte) (int, error) {
	if !d.written {
		d.w.WriteHeader(d.status)
		d.written = true
	}
	return d.w.Write(b)
}

// libraryRootBasenames returns just the last path component for each
// configured root. We deliberately don't ship the full server-side absolute
// path to the iOS client — paths are library-relative on the wire, and the
// basename is enough context for the UI to show "Music", "Classical", etc.
func libraryRootBasenames(roots []string) []string {
	out := make([]string, len(roots))
	for i, r := range roots {
		out[i] = filepath.Base(r)
	}
	return out
}

// protocolHeader injects the X-Bridge-Protocol header on every response so
// the iOS side can catch version mismatches at handshake time without
// parsing the body.
func protocolHeader(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Bridge-Protocol", strconv.Itoa(version.ProtocolVersion))
		next.ServeHTTP(w, r)
	})
}

// authed wraps a handler so it only runs if the request carries a valid
// bearer token. Unauthenticated requests return a 401 JSON error.
//
// On a successful Validate, the matched token's ID is fed into
// auth.Store.RecordClientVersion alongside the request's
// X-Client-Version header so the updater can later refuse auto-installs
// that would orphan an old iOS client. The pre-check against
// `tok.LastClientVersion` (cheap — `Validate` returns a copy under
// the same mutex it took for LastUsedAt) skips the whole lock-+
// linear-scan in the common case where the version hasn't changed
// since last request.
//
// The matched Token is otherwise not propagated to the wrapped handler
// — if a future endpoint needs to know which client it's serving,
// thread it through the request context here at that point.
func (s *Server) authed(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		raw := extractBearer(r)
		if raw == "" {
			writeError(w, http.StatusUnauthorized, "unauthorized", "missing bearer token")
			return
		}
		tok, ok := s.store.Validate(raw)
		if !ok {
			writeError(w, http.StatusUnauthorized, "unauthorized", "invalid bearer token")
			return
		}
		if cv := r.Header.Get("X-Client-Version"); cv != "" && cv != tok.LastClientVersion {
			s.store.RecordClientVersion(tok.ID, cv)
		}
		ctx := withTokenID(r.Context(), tok.ID)
		// Extract + validate the durable device-recovery token once. It
		// drives per-device scoping for playlist backup + playback
		// telemetry and is threaded into the request context for those
		// handlers. When present and the registrar is wired, also bind it
		// to this auth token (debounced) — self-heals across re-pairings.
		if dt := r.Header.Get("X-Device-Token"); validDeviceToken(dt) {
			ctx = withDeviceToken(ctx, dt)
			if s.deviceRegistrar != nil {
				s.touchDevice(ctx, dt, tok.ID)
			}
		}
		// Thread the validated token ID + device token into the request
		// context so downstream middleware (rateLimitManifest keys the
		// per-client manifest bucket on tokenID) and the playlist/history
		// handlers don't re-extract or re-validate.
		next(w, r.WithContext(ctx))
	}
}

// extractBearer returns the token from an "Authorization: Bearer <token>"
// header, or "" if absent/malformed. The "Bearer" prefix is matched
// case-insensitively to match common client behavior.
func extractBearer(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if h == "" {
		return ""
	}
	const prefix = "bearer "
	if len(h) < len(prefix) {
		return ""
	}
	if !strings.EqualFold(h[:len(prefix)], prefix) {
		return ""
	}
	return strings.TrimSpace(h[len(prefix):])
}

// writeJSON serializes v as compact application/json with the given
// status code. Call this for every public-API success response.
//
// Compact (no SetIndent) because clients are exclusively machine
// consumers (iOS BridgeSourceClient, admin-tile XHR), and the largest
// responses — /v1/manifest pages and the polled /v1/upscale/stats —
// can run into tens of MB on big libraries where the indent overhead
// is unjustifiable. Admin endpoints (/api/...) live in
// internal/admin/handlers_api.go and run their own already-compact
// writeJSON.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set(headerContentType, contentTypeJSON)
	w.WriteHeader(status)
	// Encode errors usually mean the client disconnected mid-
	// response (`broken pipe` / `connection reset by peer`).
	// These are common in mobile networks (iOS app backgrounded,
	// Wi-Fi roam, Tailscale relay drop) and not operator-
	// actionable — log at debug level so they're visible under
	// the per-request log when investigating, but don't bubble
	// up to error-level alerts. Same level the broken-pipe
	// branch of writeErrorLog inherits.
	//
	// Headers + status are already written by the time Encode
	// fails so we can't surface anything on the wire; the body
	// is half-written and the client will fail to decode. The
	// log line is the only diagnostic surface.
	if err := json.NewEncoder(w).Encode(v); err != nil {
		logger.Debug("writeJSON: encode failed",
			"status", status, "err", err)
	}
}

// writeJSONGzip encodes v as JSON, gzip-compressing the body when the
// client accepts it (the same wire-side gzip the legacy /v1/manifest
// path applies). For FULLY-BUILT in-memory bodies only — the status is
// committed before encoding, so a mid-encode failure can only be logged
// (same contract as writeJSON). Falls back to plain writeJSON when the
// client doesn't accept gzip. Reuses manifestGzipPool per its documented
// Get→Reset→Write→Close→Put lifecycle (Close writes the trailer before
// Put).
func writeJSONGzip(w http.ResponseWriter, r *http.Request, status int, v any) {
	if !acceptsGzip(r) {
		writeJSON(w, status, v)
		return
	}
	w.Header().Set(headerContentType, contentTypeJSON)
	addVary(w.Header(), "Accept-Encoding")
	w.Header().Set(headerContentEncoding, "gzip")
	w.WriteHeader(status)
	gz := manifestGzipPool.Get().(*gzip.Writer)
	gz.Reset(w)
	// Defer Put so a panic in Encode still returns the writer to the pool
	// (LIFO: runs after the explicit Close on the normal path). Matches the
	// legacy manifest path's unconditional defer; a writer returned without
	// a successful Close is re-bound cleanly by the next Reset.
	defer manifestGzipPool.Put(gz)
	encErr := json.NewEncoder(gz).Encode(v)
	closeErr := gz.Close()
	if encErr != nil || closeErr != nil {
		// Headers + status already committed — can only log (usually a
		// client disconnect mid-response; same debug level as writeJSON).
		logger.Debug("writeJSONGzip: encode/close failed",
			"status", status, "encErr", encErr, "closeErr", closeErr)
	}
}

// writeError serializes an ErrorResponse with the given status + short code
// and human-readable message. Matches the table in PROTOCOL.md.
func writeError(w http.ResponseWriter, status int, code, message string) {
	if markedForErrorCodes(w) {
		w.Header().Set(directmedia.HeaderErrorCode, code)
	}
	writeJSON(w, status, ErrorResponse{Error: code, Message: message})
}

// writeErrorLog is writeError plus a structured-log record with the
// underlying error attached. Use this whenever the message exposed to
// the client would otherwise be the raw err.Error() string — record
// the diagnostic detail server-side under the per-request logger
// (request_id correlation) and respond with a sanitized, stable message
// the iOS surface can translate cleanly.
//
// userMsg should:
//   - For 4xx codes: be SPECIFIC and ACTIONABLE — the user can fix the
//     request. Examples: "request body must be JSON", "invalid path format".
//   - For 5xx codes: be GENERIC — the user can't act on the cause. Examples:
//     "the bridge encountered an internal error". NEVER include filesystem
//     paths, SQL fragments, or decoder internals in 5xx bodies; the typed
//     code + the server log already carry the diagnostic detail.
//
// Log level mirrors HTTP semantics: 4xx → Warn (client-side issue,
// expected on misbehaving callers and not actionable for the operator),
// 5xx → Error (server-side fault worth surfacing in alerting). Without
// this split, alerting on slog.Error counts would fire on every 400
// "bad JSON" and drown the real signals — caught by gemini bot review
// on PR #191. A 5xx whose error is this request's context being
// canceled is the client closing the connection: it is logged at Info
// and recorded as statusClientClosedRequest, so it is not a server
// error. A deadline the server set, and a canceled error whose request
// context is still live, stay Error at the status the caller passed.
//
// err is the original Go error, logged but not surfaced on the wire. May
// be nil — in that case the message is still emitted (so the helper works
// at sites where the failure is a state check, not a wrapped error).
func writeErrorLog(w http.ResponseWriter, r *http.Request, status int, code, userMsg string, err error) {
	if err != nil {
		status = statusForRequestFailure(r, status, err)
		logRequestFailed(r, status, code, err.Error())
	}
	writeError(w, status, code, userMsg)
}

// writeFileErrorLog is writeErrorLog for a failure on a library file the
// client named: it logs the library-relative path the client asked for, and
// the error without the absolute path an *os.PathError embeds (redactWalkErr).
// The bridge's privacy page promises that paths into the library appear
// library-relative, and only in error lines; os.Stat and os.Open errors put
// the absolute path in the journal beside a request that named the file
// relatively.
func writeFileErrorLog(w http.ResponseWriter, r *http.Request, status int, code, userMsg, libraryPath string, err error) {
	if err != nil {
		status = statusForRequestFailure(r, status, err)
		logRequestFailed(r, status, code, redactWalkErr(err), "path", libraryPath)
	}
	writeError(w, status, code, userMsg)
}

// statusClientClosedRequest is the status a client abort is recorded
// under. nginx uses 499 for a client that closed the connection before
// the response was read. The body may still be written; the client has
// stopped reading, and the code is not a protocol response the app
// decodes. ProtocolVersion stays 1.
const statusClientClosedRequest = 499

// clientWentAway reports that err is the request context being canceled
// because the client closed the connection. net/http cancels that
// context on close. The API servers do not parent an ordinary request
// on the serve context, so a serve stop does not cancel it; a deadline
// the server set is context.DeadlineExceeded and fails the first check.
// A canceled error while the request context is still live fails the
// second.
func clientWentAway(r *http.Request, err error) bool {
	if r == nil || !errors.Is(err, context.Canceled) {
		return false
	}
	return errors.Is(r.Context().Err(), context.Canceled)
}

// statusForRequestFailure keeps the caller's status except when a 5xx
// is a client abort, which is recorded as statusClientClosedRequest.
// A 4xx stays a 4xx.
func statusForRequestFailure(r *http.Request, status int, err error) int {
	if status >= http.StatusInternalServerError && clientWentAway(r, err) {
		return statusClientClosedRequest
	}
	return status
}

// logRequestFailed writes the request-failed line. code, loggedErr (the
// error's text, or the redacted text writeFileErrorLog computed) and each
// element of extra are strings, each logged through oneLine, a raw CR or LF
// written as its escape; status is an int. The request logger's attributes
// (request_id, method and path, bound at middleware.go:225-229) are not
// this function's and are unchanged. A client abort is Info, the
// same level as a finished request, so it is visible at the default
// log level and is not an alert.
func logRequestFailed(r *http.Request, status int, code, loggedErr string, extra ...string) {
	l := LoggerFromContext(r.Context())
	args := make([]any, 0, 6+len(extra))
	args = append(args, "code", oneLine(code), "status", status, "err", oneLine(loggedErr))
	for _, v := range extra {
		args = append(args, oneLine(v))
	}
	switch {
	case status == statusClientClosedRequest:
		l.Info("request failed", args...)
	case status >= http.StatusInternalServerError:
		l.Error("request failed", args...)
	default:
		l.Warn("request failed", args...)
	}
}

// oneLine is s with each LF and CR written as its two-character escape, \n
// and \r, by strings.ReplaceAll, a form the code scanner recognises.
func oneLine(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\n", `\n`), "\r", `\r`)
}

// nilIfZeroTime is what makes `omitempty` mean what it says on a time field.
//
// encoding/json does not treat a zero time.Time as empty — it is a struct —
// so a value field tagged omitempty ships "0001-01-01T00:00:00Z" and every
// client parses a real, very old date where it should have seen absence. Every
// optional time on a wire DTO in this package is therefore a *time.Time set
// through here; TestNoOmitemptyValueTimeOnTheWire fails the build if one is
// not.
func nilIfZeroTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	u := t.UTC()
	return &u
}
