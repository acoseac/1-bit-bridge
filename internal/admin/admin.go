// Package admin serves the local-only web console for operating a running
// bridge instance — adding/removing library roots, pairing/revoking client
// devices, and surfacing scan + uptime stats.
//
// Trust model: the admin listener binds a loopback address (default
// 127.0.0.1:7789). Anyone on the host already has read access to the token
// store and sqlite DB, so adding an auth layer on top would be theatre.
// Loopback binding is enforced in two places — config.validateLoopbackAddress
// at load time and a RemoteAddr check in the Handler as a belt-and-braces
// runtime guard so a future misconfiguration (e.g. forgetting to bind the
// listener to 127.0.0.1) still refuses LAN traffic.
//
// Mutations (add root, pair device, revoke, settings edit) go through a
// single mutex on the Server so two operators hitting the UI simultaneously
// can't interleave a config.Save against each other. In practice the admin
// surface is single-user, so the mutex is a correctness guard rather than
// a performance concern.
package admin

import (
	"context"
	"crypto/tls"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"
	"golang.org/x/sync/singleflight"

	"github.com/acoseac/1-bit-bridge/internal/adminauth"
	"github.com/acoseac/1-bit-bridge/internal/advertise"
	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/backup"
	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/directmedia"
	bridgefs "github.com/acoseac/1-bit-bridge/internal/fs"
	"github.com/acoseac/1-bit-bridge/internal/handshakelog"
	"github.com/acoseac/1-bit-bridge/internal/integrity"
	"github.com/acoseac/1-bit-bridge/internal/logging"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/pairing"
	"github.com/acoseac/1-bit-bridge/internal/supervision"
	"github.com/acoseac/1-bit-bridge/internal/trash"
	"github.com/acoseac/1-bit-bridge/internal/upload"
)

// errMsgBadRemoteAddr is the refusal body for a request whose RemoteAddr does
// not parse — the loopback gate's fail-closed answer. (SonarCloud go:S1192.)
const errMsgBadRemoteAddr = "admin refused: bad remote addr"

// errMsgForeignHost is loopbackHostOnly's refusal body. It names the one
// case a person reading it can act on: a reverse proxy in front of the
// console that forwards the name the browser used.
const errMsgForeignHost = "admin refused: this console answers only to localhost or a loopback address " +
	"(a reverse proxy in front of it must send Host: 127.0.0.1)"

var logger = logging.Component("admin")

// adminMaxBodyBytes caps the JSON request body size every admin
// handler accepts. 1 MiB is generous for any current admin operation
// (token mint, settings patch, library-root edit, backup restore
// confirmation) but rejects multi-gigabyte payloads before the JSON
// decoder allocates. The loopback console binds loopback, and the
// home-network socket an operator may open beside it (adminLANAddress,
// backlog B989) answers anyone on that network, so the cap is what
// keeps a misbehaving tool or a visitor there from OOMing the server
// with a large request body.
const adminMaxBodyBytes = 1 << 20

// templateFS holds the console's page templates. Its glob starts with [^.]
// for the reason staticFS gives.
//
//go:embed templates/[^.]*.html
var templateFS embed.FS

// staticFS holds the console's assets, served under /static/. The pattern is
// static/[^.]*, never static/*. A glob's * matches a leading dot (`go doc
// embed`: "image/*" embeds "image/.tempfile"), and an editor leaves such a
// name beside the file it edits. Emacs's lock, `.#app.js`, is a dangling
// symlink on macOS and Linux, which failed the build ("cannot embed irregular
// file"). On Windows it is a regular file holding user@host.pid:boot, which
// was embedded and served, as was a Finder .DS_Store. [^.] refuses the leading
// dot and nothing else: a top-level `_name.js` still ships, and the walk
// below static/ still skips "." and "_" names.
// TestEveryEmbedPatternRefusesALeadingDot (cmd/bridge) pins it.
//
//go:embed static/[^.]*
var staticFS embed.FS

// Deps bundles the runtime state the admin console reads and mutates. All
// fields are required unless marked optional.
type Deps struct {
	CfgHolder *config.RuntimeConfig // live config snapshot holder
	CfgPath   string                // path to bridge.yaml, for Config.Save()
	Auth      *auth.Store           // token list / mint / revoke
	Manifest  *manifest.Store
	Scanner   *manifest.Scanner
	Resolver  *bridgefs.Resolver

	// UploadTokens are the tokens that can only add music, a store beside
	// Auth and no part of it: the Devices page lists and revokes them, and
	// whatever counts or names devices reads Auth alone.
	UploadTokens *auth.UploadStore

	// Upload stages files uploaded through the console and commits them
	// into a library root. Nil means the subsystem is not wired, which the
	// handlers report as 503 — distinct from the operator having the
	// feature turned off (403), so a misconfiguration does not read as a
	// setting.
	Upload *upload.Manager

	// Trash reports what emptying the trash for a root would reclaim. Nil
	// until the trash exists; the space widget then shows zero reclaimable,
	// which is the truth on a bridge without one.
	Trash func(root string) int64

	// TrashManager backs the console's delete surface. Gated separately from
	// uploads by library.allowDelete — enabling an additive feature must
	// never silently enable a destructive one.
	TrashManager *trash.Manager

	// Fingerprint is the self-signed TLS cert SHA-256 in colon-hex form.
	// Shown in the dashboard cert tile (the LAN pin operators verify) and
	// used as the pairing-QR fallback fingerprint.
	Fingerprint string

	// FingerprintForHost returns the cert fingerprint a device will capture
	// when it dials the given hostname (SNI), routed through the same SNI
	// cert switcher the listener serves with. The pairing-QR baker uses it
	// so the QR advertises the cert the device ACTUALLY sees — the public
	// domain's autocert/LE fingerprint for a public dial URL, the
	// self-signed LAN fingerprint otherwise. Pre-fix the QR always baked
	// the self-signed fingerprint, which a public-mode device (connecting
	// over the LE-served public endpoint) could never match. Wired in
	// cmd/bridge/main.go to certManager.FingerprintForServerName. Nil in
	// loopback wiring / tests — callers fall back to Fingerprint.
	FingerprintForHost func(host string) string

	// StartedAt is used to render uptime. Typically time.Now().UTC() at
	// the moment the serve command completes its init.
	StartedAt time.Time

	// Restart is called when the operator clicks "Restart now" on a
	// restart-required settings edit, and by "Install & restart". serve
	// wires the cancel SIGINT and SIGTERM reach, marked so serve exits
	// with supervision.RestartExitCode, which its supervisor relaunches.
	// Nil means os.Exit(supervision.RestartExitCode), for a caller with
	// no shutdown of its own to run.
	Restart func()

	// ScanCtx is the parent context for admin-triggered scans. serveCmd
	// should pass the same context it passes to scanner.RunPeriodic so a
	// shutdown cancels any admin-triggered scan along with the periodic
	// one. Nil defaults to context.Background() — only acceptable for
	// tests that don't care about goroutine cleanup.
	ScanCtx context.Context

	// Updater is the optional read-side of the update poller. Wired via
	// an adapter in cmd/bridge/main.go so this package doesn't import
	// internal/updater. Nil-safe — when absent, the dashboard's update
	// tile shows "not configured" and the /api/updates endpoint
	// returns the same fallback shape.
	Updater UpdateProvider

	// BackupSources is the resolved set of state-file paths the
	// admin's "Snapshot now" button hands to `backup.Snapshot`.
	// Injected from `cmd/bridge/main.go` via the same
	// `buildBackupSources` helper the CLI uses, so paths can't drift
	// between the two surfaces (CodeRabbit + Gemini both flagged the
	// prior local helper as a divergence risk on PR #44). Zero-value
	// is treated as "feature not wired" and the API endpoints return
	// 503 — fine for tests that don't construct the admin server
	// with backup wiring.
	BackupSources backup.Sources

	// LogPath is the path of the log file the console's export offers —
	// cmd/bridge's adminLogPath: the `packaging.DefaultLogPath()` the
	// service units point StandardOutput/StandardError at and the Windows
	// sign-in launcher redirects to, or, inside the Windows service, the
	// service's own log under %PROGRAMDATA% (backlog B618). `bridge logs`
	// reads the same file wherever the console runs inside the installed
	// bridge, but where the install check cannot tell whether the Windows
	// service is registered and a service's log an earlier install left is
	// there beside a bridge the sign-in launcher started (`bridge logs`
	// reads that log, the console the user's), and on a managed deployment
	// (the console offers no file, and `bridge logs`, which reads no
	// config, reads its default path). Injected rather than resolved here
	// so internal/admin needs no dependency on internal/packaging, matching
	// how BackupSources carries the other state-file paths.
	//
	// The path names a file and proves nothing about who writes it:
	// logging.Init writes to stderr, which only a service install or the
	// sign-in launcher redirects to the file, so a `bridge serve` run in
	// the foreground writes none, and the file named may be an earlier
	// launch's, or not there. What is offered is decided at each request by
	// a stat of the path (resolveLogFile), which asks nothing of whether the
	// file can be read: a managed deployment is refused whatever this
	// holds; a path whose stat fails, for a file not there or for a cause
	// of its own, and one that names a directory, get a reason naming the
	// path, which the Diagnostics page shows in place of its Download log
	// and Bug report bundle buttons; a file the stat finds is offered
	// whoever wrote it, the page naming its path and size, and one this
	// process may not read is offered too, its export then saying that its
	// read failed. Empty is a legitimate state, not a misconfiguration: the
	// path that cmd/bridge could not make (consoleLogPath: no home
	// directory to read, and on Windows outside the service no
	// %LOCALAPPDATA% either), for which the routes offer no file either.
	LogPath string

	// Tailscale is the read+refresh side of the Tailscale HTTPS
	// auto-pilot. Nil-safe — when absent, the dashboard's Tailscale
	// tile shows "not configured" and the /api/tailscale endpoints
	// return the same fallback shape. Wired via an adapter in
	// cmd/bridge/main.go so this package doesn't import
	// internal/tailscale or the cmd/bridge auto-pilot type.
	Tailscale TailscaleProvider

	// Endpoints is the list of URLs this bridge advertises to paired
	// devices — `/v1/health.endpoints` with each entry's class kept.
	// Wired to `api.(*Server).ReachableEndpoints` in cmd/bridge/main.go
	// (admin never imports internal/api; the dependency runs the other
	// way), so the pairing QR's `urls=` list and the Settings "Reachable
	// endpoints" panel come from the ONE enumeration the phone sees, with
	// the Tailscale MagicDNS + tailnet-IP entries the api layer appends
	// from the TailscaleProvider in `cli` and `tsnet` modes. Both
	// consumers used to call advertise.Endpoints directly, and lost every
	// Tailscale entry when PR #269 moved that append out of the advertise
	// package — a phone paired on Wi-Fi had no Tailscale fallback baked
	// in, though the pairing docblock promised it, and the panel could
	// never show the entry its own prose said to look for.
	//
	// Nil-safe: absent (test fixtures) → no list at all. The QR carries
	// the operator's primary alone, which always pairs, and the panel
	// shows its empty state. Deliberately NOT a fallback to the old
	// `advertise.Endpoints` walk — see advertisedEndpoints in pairing.go
	// for why a substitute list is worse than none. Production wiring is
	// pinned by a boot test in cmd/bridge
	// (TestServeBakesHealthEndpointsIntoThePairingQR), because nothing
	// here can tell a fixture from a forgotten line.
	Endpoints func() []advertise.Endpoint

	// PairingCodes issues the one-time code a pairing link carries beside
	// its token (internal/pairingcode). Wired in cmd/bridge to the SAME
	// store the v1 API redeems from (POST /v1/pairing/redeem), which is
	// why it lives in the serving process: a code issued anywhere else
	// could never be redeemed. Nil (test fixtures, a bridge that does not
	// issue codes): the link carries no code, as before, and every app
	// pairs with the token.
	PairingCodes PairingCodeIssuer

	// Pairing backs the admin-approval pairing flow. Optional — when
	// nil, /api/pairing returns an empty list and the approve / decline
	// handlers reply 503 (so a misconfigured deployment surfaces a
	// distinct error rather than silently dropping operator clicks).
	// The iOS-facing /v1/pairing/* endpoints are gated by the api
	// package's own pairing wiring; both sides receive the same Store
	// from cmd/bridge/main.go.
	Pairing *pairing.Store

	// UpscalePrecheck probes whether the upscale feature can run on
	// this host (sox on PATH, `sox --help` answers within 2 s). Called
	// for every stats snapshot, the SSE tick's included, and cached by
	// nothing in this package, so the wiring must be cheap: cmd/bridge
	// wires the shared TTL-cached probe (`soxToolchainCache.precheck`),
	// the one the upscale and analysis gates read, which is what keeps
	// `soxAvailable` and `enabled` on one probe (soxAvailability).
	// A closure rather than a transcode import (the MBIDProbe /
	// UpdateProvider decoupling pattern). Nil-safe — when absent the
	// Settings response omits the `upscaleSoxAvailable` field and the
	// UI hides the warning banner.
	UpscalePrecheck func() error

	// UpscaleSoxFLAC reports whether the host sox build has FLAC
	// support (hasFLAC) and whether that could be determined at all
	// (known). The bridge forces `-t flac` for every conversion, so a
	// sox WITHOUT FLAC passes UpscalePrecheck but fails every job at
	// runtime — this lets the Settings tile warn about that narrower
	// case. Wired to a transcode.ProbeSox closure in cmd/bridge/main.go
	// (same decoupling as UpscalePrecheck). Nil-safe: absent → the
	// FLAC field is omitted and no FLAC warning renders. known=false
	// (closure absent, or `sox --help` unparseable) is treated
	// conservatively as "don't assert" rather than "FLAC missing".
	UpscaleSoxFLAC func() (hasFLAC, known bool)

	// SoxCanDecode reports whether this host can decode a given
	// library-relative path for a rendition: sox by itself, or ffmpeg for a
	// container sox does not open (transcode.DecodeCheck, the question the
	// enqueue gates ask; until backlog B1860 it was sox's half alone, and an
	// ALAC file ffmpeg decodes wore the badge). Backs the Inspector's
	// `no_decoder` skip badge, so a track the enqueue gates refuse says WHY
	// on its tile instead of quietly never being processed.
	//
	// Wired to the same 30s-TTL ProbeSox cache as UpscalePrecheck /
	// UpscaleSoxFLAC (and, on the enqueue side, the batch coordinator, the
	// per-track enqueuer and the auto-optimize sweeper) so every surface
	// agrees. Nil-safe: absent → no badge, never a guessed one.
	//
	// Returns a CHECKER rather than being the check: the caller takes one
	// per request and reuses it across the page's rows, so a listing can't
	// straddle the cache TTL and badge two tracks by different probe
	// results. (The saving is consistency, not speed — the cached probe
	// measures ~35ns, so even a 2,000-row page would pay only ~70µs.)
	SoxCanDecode func() func(path string) bool

	// UpscaleStats returns a snapshot of the long-lived
	// transcode pool's counters (workers, queue length, in-
	// flight jobs, lifetime totals). Wired via a closure in
	// cmd/bridge/main.go so the admin package stays decoupled
	// from internal/transcode. The closure returns nil when
	// the feature is off by the live upscale gate (the flag
	// AND a usable sox, what /v1/health reads), though the
	// pool itself always exists; the admin endpoint then
	// reports `enabled: false` and omits the `pool` field
	// instead of surfacing zero-padded clutter ("0/0 queue,
	// 0 inflight" would suggest the feature is on but idle,
	// which is semantically wrong).
	UpscaleStats func() *UpscalePoolStats

	// UpscaleBusy is a CHEAP "is the pool actively processing" probe
	// (inflight or queued > 0) — counters + a map-len in memory, NO DB. The
	// SSE loop uses it to gate the live worker grid onto the fast (500 ms)
	// tick WHILE a batch runs, so sub-5s jobs are visible at per-second
	// resolution; idle bridges fall back to the 5 s medium tick (no cost).
	// Nil-safe: absent → never fast-tick the upscale frame.
	UpscaleBusy func() bool

	// ArtistImages enumerates the artist MBIDs with a cached image
	// file on disk (lowercase-keyed set). Wired to a closure over
	// `enrich.CachedArtistImages(artworkDir)` in cmd/bridge/main.go
	// (UpscalePrecheck decoupling pattern — admin never imports
	// internal/enrich). Feeds the dashboard's artist-image have/missing
	// coverage stats; called only inside the 60s-TTL enrichment-meta
	// snapshot, so the directory read stays off any hot path. Nil-safe:
	// absent → the artistImages coverage field is omitted.
	ArtistImages func() (map[string]string, error)

	// HarvestForceSubmit zeroes the Atlas bulk-harvest client's
	// last-submit stamp so its next tick (≤ PollInterval) re-submits the
	// full library — Atlas then re-attempts every unresolved bio /
	// description (submission is idempotent server-side). Returns whether
	// the nudge was actually applied. Wired in cmd/bridge/main.go only
	// when the harvest client is running; nil (or false) surfaces as
	// `harvestResubmitted: false` on the retry response.
	HarvestForceSubmit func() bool

	// FingerprintForget drops the in-process AcoustID outcome cache for a
	// path prefix ("" = the whole library), returning how many entries went.
	//
	// Paired with Store.ClearAcoustIDSuppression*: the persisted markers (a
	// no-match verdict, or an apply-time tag veto) and this cache are two
	// layers of the SAME suppression, and the sweeper consults the cache
	// FIRST. Clearing only the database would leave every file answered during
	// the current process suppressed until a restart, so "Retry missing" would
	// appear to work while doing nothing for exactly the files the operator
	// just watched fail.
	//
	// Wired in cmd/bridge/main.go on every bridge: the cache and the sweeper
	// are built whatever the switch says, which a live gate decides (#770,
	// #781). Nil (a harness) is a no-op. This said it was wired only with
	// fingerprinting enabled, and that no sweeper meant no cache to clear,
	// until 2026-09-29.
	FingerprintForget func(prefix string) int

	// EnrichSkipReasons returns the enricher's process-lifetime tally of
	// why it stopped short, keyed by bounded reason (no_search_terms /
	// no_mb_match / mb_error). Wired to enrich.Enricher.SkipReasons in
	// cmd/bridge/main.go — same decoupling as ArtistImages, so admin
	// still never imports internal/enrich. Nil-safe: absent → the
	// skipReasons field is omitted from the misses response.
	EnrichSkipReasons func() map[string]int64

	// ArtworkPath / ArtistImagePath / BookletPath resolve cache-file
	// paths for the inspector's loopback byte-serving routes
	// (/api/library/artwork|artist-image|booklet). Closures over
	// enrich.ArtworkCachePath / enrich.ArtistImagePath /
	// api.BookletPath in cmd/bridge/main.go — admin imports neither
	// package (ArtistImages decoupling precedent). The handlers
	// validate ids against the same bounded-alphabet regexes as the
	// /v1 twins BEFORE any path join, so the closures only ever see
	// traversal-free values. Nil-safe: absent → the routes 404 and
	// the UI falls back to icon-only tiles / no booklet links.
	// UPnPHostOnline reports whether the SSDP cache currently has a
	// live host for an upstream server UDN — a map lookup, no network.
	// Feeds the player's routed-album badge so a tap on an offline
	// upstream fails in the UI rather than inside an <audio> element.
	//
	// Nil-safe, and the nil case is deliberately reported as UNKNOWN
	// rather than offline: greying out every routed album because the
	// bridge couldn't ask would be worse than letting the user try.
	UPnPHostOnline func(udn string) bool

	// UPnPSources lists the configured upstream MediaServers for the
	// player's source facet: the routing key their tracks carry, a
	// display name, and current reachability. Config + SSDP cache only
	// — no DB — so the click-driven source panel costs nothing.
	//
	// Separate from UPnPHostOnline because that one takes the DEVICE's
	// UDN while the catalog only ever holds the ingest's stable routing
	// key; see UPnPSource for why those differ and what goes wrong when
	// one is passed to the other. Nil-safe: absent → the facet reports
	// only the filesystem source, and any routed tracks show as coming
	// from an unnamed upstream.
	UPnPSources func() []UPnPSource

	// UPnPWalkProgress reports the upstream walk in flight, if any.
	// Atomic reads on the ingester — no lock, no DB — which is what makes
	// it safe on the SSE fast tick. The sources snapshot beside it is NOT:
	// it issues a COUNT(*) per configured upstream, which is why that one
	// rides the 30s tick and this is a separate event rather than a field
	// added to it.
	//
	// Nil-safe: absent → the event is never published and the page keeps
	// its after-the-fact "last walk" line.
	UPnPWalkProgress func() UPnPWalkStatus

	// ProxyUPnPAudio streams an upstream UPnP MediaServer's bytes for a
	// routed track, Range-preserving and bit-exact. Wired to the SAME
	// upnpproxy.Proxy the /v1 download fast-path and the DLNA file
	// handler use, so all three observe one SSDP cache.
	//
	// Nil when the upnpUpstream feature is off; the player then badges
	// routed tracks unavailable and the audio route 503s.
	ProxyUPnPAudio func(w http.ResponseWriter, r *http.Request, rt *manifest.UPnPRouting) *RoutedAudioError

	// BeginPlaybackSession opens an updater session for the duration of
	// a byte stream and returns its closer. /v1's serveFile takes the
	// same lock so a self-update can't swap the binary mid-stream;
	// without it, an auto-install kills playback mid-track.
	BeginPlaybackSession func() (end func())

	// DirectMedia is direct media's guard (backlog B1004 PR 3b), the one
	// /v1's byte routes ask: /api/player/audio and /api/player/download
	// classify what they open, count it, and hold an eligible original to
	// the library hold, and their errors carry X-Onebit-Error-Code. Nil
	// while direct media is off at serve's start: the routes answer as
	// they did.
	DirectMedia *directmedia.Guard

	ArtworkPath     func(mbid string, size int) string
	ArtistImagePath func(mbid string) string
	BookletPath     func(mbid string) string

	// ArtworkThumbPath resolves a DERIVED serve tier under
	// <artworkDir>/thumbs/. Optional: nil disables derivation entirely
	// and every artwork route falls back to the pre-existing size
	// ladder, so a caller that does not wire it loses speed, never
	// correctness.
	//
	// Deliberately a separate closure from ArtworkPath rather than a
	// flag on it: derived tiers live in their own subdirectory, and the
	// separation is what keeps them out of /v1's ladder and out of
	// enrich.CachedArtistImages' enumeration. See
	// internal/manifest/artwork_thumbs.go for why that matters.
	//
	// `key` is an already-validated cache key (a cover id that passed
	// adminArtworkMBIDPattern, or "artist-"+a UUID); the implementation
	// re-validates before joining a path.
	ArtworkThumbPath func(key string, size int) string

	// BookletNudge prioritizes one release on the harvest booklet
	// fetch sweep (harvest client NudgeBookletFetch — non-blocking,
	// 32-buffered, drops are benign: the row still drains via
	// BookletsToFetch in order). Nil when the harvest client isn't
	// running.
	BookletNudge func(mbid string)

	// AnalysisActive reports the LIVE runtime state of the audio-
	// analysis feature: cmd/bridge's analysisActiveFn, the config flag
	// AND a usable sox, read per call, NOT the persisted flag alone. The
	// two differ only while sox is unusable: then the verdict stays false
	// whatever the flag says, and otherwise a PATCH of the flag moves it
	// at once, since the toggle is live (#781). Wiring this lets
	// /api/analysis/stats.enabled agree with /v1/health's `waveform`
	// flag, which reads the same closure. Nil-safe: when absent the
	// handler falls back to the persisted config + sox derivation (test
	// harnesses). This said until 2026-09-29 that the value stays at its
	// startup state after a PATCH, a restart-bound gate #781 retired.
	// Wired in cmd/bridge/main.go.
	AnalysisActive func() bool

	// AnalysisPoolStats returns a snapshot of the long-lived
	// analyze.Pool's counters. Reuses the UpscalePoolStats DTO —
	// analyze.PoolStats' field set matches transcode.PoolStats
	// one-for-one (ActiveWorkers stays empty; the analysis pool has no
	// per-worker grid). It answers whatever the gate says: serve builds
	// the pool on every bridge (#781) and wires this on every bridge.
	// The HANDLER leaves the `pool` field out while the live gate
	// (AnalysisActive) is closed, from the read that sets `enabled`, as
	// the upscale tile leaves its pool out: counters beside an off badge
	// read as a feature that is on and idle. Until 2026-09-29 the
	// handler set the field whenever this was wired, so the Jobs card
	// showed "0 queued · 0 in flight · 4 done" beside its off badge
	// (backlog B113). Nil (a test harness) omits the field too. Wired in
	// cmd/bridge/main.go.
	AnalysisPoolStats func() *UpscalePoolStats

	// DoctorRun executes the preflight checks and returns the report,
	// wired by cmd/bridge so internal/admin needs no dependency on
	// internal/doctor and the Deps assembly (config paths, roots, ports,
	// feature flags) lives in ONE place instead of being duplicated here
	// where it would drift from the CLI's.
	//
	// The wiring passes the ports this process actually bound, so the port
	// checks are answered from knowledge rather than deduced from a bind
	// probe — which is both faster and immune to the capability/dumpable=0
	// attribution problem that defeats every unprivileged probe.
	//
	// Nil disables the console's doctor panel (the handler says so rather
	// than erroring).
	DoctorRun func(ctx context.Context) *DoctorReport

	// OutputChecklist is the player checklist: Player, DAC, Music and
	// Phone, wired by cmd/bridge from the source `bridge doctor` prints
	// (internal/outputcheck) over the serving process's own GET
	// /v1/outputs builder, so the console and the doctor say the same
	// thing in the same words. ok is false when the bridge is not a
	// player, and the dashboard's panel stays hidden; nil hides it too.
	OutputChecklist func(ctx context.Context) ([]OutputCheckLine, bool)

	// PlayerOutput is the bridge's own player as the console's Player page
	// asks it (B601, handlers_player_output.go): cmd/bridge implements it
	// over serve's player, its boot plan and the box's DAC readings, so this
	// package imports no player package; its test tone plays through the
	// running player's backend. Nil leaves the page saying that no player is
	// wired here, and every route of it refusing.
	PlayerOutput PlayerOutput

	// PlayerControl is the bridge's own player as the console's player bar
	// drives it (B634, handlers_player_control.go): cmd/bridge implements it
	// over serve's player. Nil leaves every control route refusing
	// (player_not_wired) and the event stream sending no player frame.
	PlayerControl PlayerControl

	// CloudCopy is this bridge's sign-in to 1-bit Cloud, the plan of a copy there
	// and the copy (backlog B2023, handlers_cloudcopy.go, handlers_cloudcopy_plan.go
	// and handlers_cloudcopy_copy.go). Nil where this bridge does not offer that, as
	// serve decided once, by the settings it started with (Config.CloudCopyOffered):
	// its routes then answer 404 cloud_copy_disabled, and the menu has no entry for
	// its page.
	CloudCopy *cloudcopy.Job
	// CloudCopyShut is why there is no CloudCopy, which the page and the 404 say. The
	// console goes by these two alone and never asks the live settings.
	CloudCopyShut config.CloudCopyShut

	// AnalysisSweep returns the serve-side auto-analysis sweeper's
	// lifecycle snapshot (running / last sweep timestamps + counts /
	// next due). Ephemeral "since process start" state recorded by
	// cmd/bridge's sweepStatus, wired on every bridge, since the sweeper
	// runs on every bridge (a pass the gate refuses records nothing, so
	// the counts stay the last run's). Nil-safe — absent omits the
	// `sweep` field.
	AnalysisSweep func() *AnalysisSweepState

	// TriggerAnalysisSweep queues an out-of-band auto-analysis sweep by
	// nudging the sweeper's buffered-1 channel (non-blocking send,
	// coalescing — the "Analyze now" button). It only signals the
	// already-bgWriters-joined sweeper goroutine, so no goroutine or
	// WaitGroup concerns live on the admin side. Serve wires it on every
	// bridge (the sweeper runs whatever the live gate says, and a pass
	// the gate refuses stands down); nil, in a harness, makes the
	// endpoint 503.
	TriggerAnalysisSweep func() bool

	// AnalysisSchemaVersion is analyze.WaveformSchemaVersion, passed by
	// value so neither this package nor internal/manifest imports
	// internal/analyze (the existing import-avoidance around the
	// waveforms dir). Feeds the coverage query's fresh-vs-stale split;
	// empty disables the coverage tile.
	AnalysisSchemaVersion string

	// FingerprintState returns the acoustic-fingerprint job's full admin
	// snapshot: config flag, runtime active/degraded verdict, and the
	// sweeper's lifecycle recorder. Wired in cmd/bridge/main.go for
	// every serve (even feature-off — the card then explains WHY it's
	// off). Nil-safe: absent omits the `fingerprint` field (test
	// harnesses).
	FingerprintState func() *FingerprintJobState

	// TriggerFingerprintSweep — the fingerprint twin of
	// TriggerAnalysisSweep (the "Sweep now" button), wired on every
	// bridge the same way; nil makes the endpoint 503.
	TriggerFingerprintSweep func() bool

	// AutoOptimizeState returns the auto-optimize sweeper's admin
	// snapshot: the live config flag, the runtime active/degraded verdict,
	// and the sweeper's lifecycle recorder. Wired for every serve, the
	// sweeper running whatever the switches say since #781 (even
	// flag-off — the card then explains why nothing is happening).
	// Nil-safe: absent (a harness) omits the field.
	AutoOptimizeState func() *AutoOptimizeJobState

	// TriggerAutoOptimizeSweep — the auto-optimize twin of
	// TriggerAnalysisSweep. Serves BOTH the "Sweep now" button and the
	// hot-apply half of the settings PATCH: flipping
	// `upscale.autoOptimize.enabled` fires this instead of setting
	// RestartRequired, because the sweeper reads the flag live (the
	// TriggerDuplicatesPass precedent). Wired on every serve; nil (a
	// harness) leaves the PATCH persisting a value that takes effect on
	// restart.
	TriggerAutoOptimizeSweep func() bool

	// FingerprintDegraded reports the bounded reason acoustic
	// fingerprinting cannot run on this bridge right now ("" = it can).
	// Consulted by the settings PATCH so switching the feature ON can say
	// immediately that nothing will happen, rather than leaving the
	// operator to work it out from the Jobs card.
	//
	// Nil (tests, the CLI) simply omits that explanation.
	FingerprintDegraded func() string

	// InflightSessions reports how many file-serving requests
	// (/v1/read + /v1/download) are in flight right now.
	//
	// Wired to the same updater.Tracker the auto-installer consults before
	// swapping a binary. The admin restart path did NOT consult it, which
	// was survivable while a restart was an operator standing at the
	// console deciding to bounce their own bridge — and stops being
	// survivable the moment a control plane restarts on the operator's
	// behalf to apply a setting, because then the person whose stream is
	// cut never asked for anything.
	//
	// Nil means the count is unknown; the restart handler then says so
	// rather than claiming a clean drain it cannot verify.
	InflightSessions func() int64

	// TriggerCadenceRearm pokes every background loop whose schedule is
	// read from the live config, so a changed cadence is picked up now
	// rather than after the OLD interval elapses. On the 6 h scan default
	// that difference is what separates "applied" from indistinguishable
	// from ignored.
	//
	// Deliberately NOT the work-nudge channels: a rearm asks a loop to
	// re-read its schedule, never to run. Turning a settings save into a
	// backup run is not what the operator asked for.
	//
	// Nil when nothing is wired (tests, the CLI). The settings handler
	// still reports the cadence fields `live` in that case — the VALUE is
	// live regardless, since every loop re-reads its provider on the next
	// pass; the rearm only decides whether that pass is now or after the
	// current wait.
	TriggerCadenceRearm func()

	// UpdateChecksSwitched tells the updater that update.checkEnabled
	// changed (updater.Updater.ChecksSwitched, backlog B761). The settings
	// PATCH calls it once, after a save that changed the switch is
	// persisted and published, and never for a save that failed, which
	// changed nothing: off, it stops every update check under way and every
	// install not yet past its decision; on, it starts the poll loop's wait
	// again at a full interval, asking nothing. Not the cadence rearm, which
	// restarts every loop's wait. Nil when no updater is wired (tests): the
	// switch is live regardless, since the updater asks it at every check.
	UpdateChecksSwitched func()

	// UpdateChecksOffSave is asked by the settings PATCH before anything else
	// of it, for a save that turns update checks off as the live config
	// stands (backlog B761's round 3; updater.LockForChecksOff and
	// updater.ChecksOffRefused in serve): it takes the install marker's lock,
	// waiting as long as an install's swap may hold it, and decides under it
	// whether the off may be saved; release lets the lock go, once the save
	// is published and UpdateChecksSwitched told. It is taken before the
	// console's lock and the holder's, never under either. Its refusals wrap
	// ErrUpdateChecksOffLocked, ErrUpdateChecksOffRefused or
	// ErrUpdateChecksOffUnchecked, whose words say what to do and name no path;
	// a context's error is a stop. Nil when no updater is wired (tests): the
	// off is saved with no lock.
	UpdateChecksOffSave func(ctx context.Context) (release func(), err error)

	// CloudCopyOnSave is asked by the settings PATCH for a save that turns
	// cloudCopy.enabled on as the live config stands (backlog B2023), right
	// after UpdateChecksOffSave and as that one is: before the console's lock
	// and the holder's, never under either. The release a crash rollback puts
	// back does not start with that key, so an on is refused while this
	// version is on trial after its install. It decides under the install
	// marker's lock, which release lets go once the save is published; held
	// says that UpdateChecksOffSave holds that lock for this very save, and
	// then it is not asked for again. Its refusals match ErrCloudCopyOnTrial,
	// ErrCloudCopyOnUnchecked or ErrCloudCopyOnLocked; a context's error is a
	// stop. Nil when no updater is wired (tests): the on is saved unasked.
	CloudCopyOnSave func(ctx context.Context, held bool) (release func(), err error)

	// TriggerDuplicatesPass nudges the duplicates stamping sweeper
	// (cmd/bridge runDuplicatesSweeper) to re-evaluate suppression under
	// the CURRENT duplicates.filter policy — the hot-apply half of the
	// settings PATCH: flipping the policy fires this instead of setting
	// RestartRequired. Coalescing non-blocking send (nudgeTriggerClosure);
	// nil when unwired (test harnesses) — the PATCH then still persists
	// and the next full scan applies the policy.
	TriggerDuplicatesPass func() bool

	// DBFreeBytes reports free space on the volume holding the given
	// DIRECTORY — not a file. Wired by cmd/bridge to
	// transcode.AvailableDiskSpaceNearest, whose Windows implementation
	// is GetDiskFreeSpaceExW and refuses a file path outright.
	//
	// Injected rather than imported because internal/transcode imports
	// internal/manifest, so manifest cannot import it back, and
	// internal/admin deliberately does not import transcode either (the
	// ArtistImageMBIDs / UpscaleSoxFLAC precedent). Nil skips the
	// headroom check that guards a VACUUM against filling the volume,
	// and the floor under the covers made ahead (coversWanted).
	DBFreeBytes func(path string) (int64, error)

	// SmartMixRun / BackupRun expose the smart-mix regenerator's and
	// backup ticker's last/next-run recorders for the Jobs page cards.
	// Nil-safe: absent omits the field (feature off or test harness).
	SmartMixRun func() *JobRunState
	BackupRun   func() *JobRunState

	// DuplicatesSweepRun exposes the duplicates stamping sweeper's
	// recorder for the Jobs card. Nil-safe: absent omits the run field
	// (the card still renders policy + summary numbers).
	DuplicatesSweepRun func() *JobRunState

	// OrphanSweepStatus reports the background orphan-sidecar sweep's
	// refusal latch (integrity.OrphanSidecarSweeper.Status), so the Jobs
	// card's "Orphan sidecar GC" line can say the sweep is refusing rather
	// than "on" while every tick unlinks nothing. Nil when the sweep is not
	// running (its interval is zero, the default); the line then reads the
	// interval alone, as it always has.
	OrphanSweepStatus func() integrity.OrphanSweepStatus

	// VariantSweepStatus reports the variant integrity watcher's refusal
	// latch (integrity.VariantWatcher.Status), so the Jobs card's "Variant
	// integrity" line can say the watcher is refusing, a relocation or a
	// variants directory that reads as unmounted, rather than "on" while
	// every tick deletes nothing (backlog B131). Nil when the watcher is not
	// running (integrity.variantSweepIntervalSec: 0); the line then reads
	// the interval alone.
	VariantSweepStatus func() integrity.VariantSweepStatus

	// ProjectedSize estimates the on-disk size of a FLAC
	// variant produced from (sourceSize, sourceRate, sourceBits)
	// at (targetRate, targetBits). Wired to
	// `transcode.ProjectedSize` (with `DefaultCompressionFactor`
	// baked in) via a closure in cmd/bridge/main.go. A dependency
	// rather than a direct call so a test can stub the arithmetic; not
	// for import avoidance, since internal/admin does import
	// internal/transcode for pure functions + consts
	// (transcode.OutputDirFor, RequiredBytesWithMargin,
	// DefaultDiskSafetyMargin).
	//
	// WIRED, not ACTIVE: cmd/bridge wires it on every bridge, whatever
	// `upscale.enabled` says, and the projection endpoint asks
	// UpscaleActive, per request, whether it may answer. Nil (a harness
	// that wired nothing) answers the same 503 as the gate. Until
	// 2026-09-28 it was nil whenever upscaling was off AT BOOT, and that
	// nil was the endpoint's whole gate, so a Settings flip reached it only
	// through a restart.
	ProjectedSize func(sourceSize int64, sourceRate, sourceBits, targetRate, targetBits int) int64

	// AvailableDiskSpace probes free bytes on the volume holding
	// `dir`. Wired to `transcode.AvailableDiskSpaceNearest` on every
	// bridge: free space is a fact about the disk, so the variants-dir
	// panel reports it whether upscaling is on or not, and the
	// projection endpoint gates on UpscaleActive rather than on this
	// being set. Nil-safe: the panel then reports 0 free, and the
	// projection answers 503. Until 2026-09-28 it was nil whenever
	// upscaling was off at boot, so that panel read "0 B free".
	AvailableDiskSpace func(dir string) (int64, error)

	// OptimizeEligible is the per-track gate for kind="optimize"
	// projections / batches. Wired to `transcode.OptimizeEligible`
	// in cmd/bridge/main.go. Tracks failing the gate (DSD, lossy
	// codecs, or already-at-CarPlay-floor like 16/44.1) fold into
	// the projection's `unknownFormatFiles` counter so the UI's
	// "X tracks skipped" copy reconciles with the JSON payload.
	// Nil-safe: when absent the projection endpoint serves only
	// the upscale kind and surfaces a 503 for kind=optimize.
	OptimizeEligible func(sourcePath, codec string, sourceRate, sourceBits int) bool

	// TargetRateForOptimize returns the family-preserving target
	// rate (44100 or 48000) for a given source rate. Wired to
	// `transcode.TargetRateForOptimize` in cmd/bridge/main.go.
	// Called per-track inside the optimize projection loop so
	// mixed-family folders (44.1k + 96k FLAC sharing one album)
	// produce honest per-track size estimates.
	// Nil-safe alongside OptimizeEligible.
	TargetRateForOptimize func(sourceRate int) int

	// UpscaleActive is the LIVE upscale gate: `upscale.enabled` AND a
	// usable sox, read per request so the toggle hot-applies. cmd/bridge
	// wires the same closure the /v1 server receives through
	// `api.Server.WithUpscale` (`upscaleActiveFn`), so the console and
	// /v1/health cannot disagree about whether the feature is on.
	//
	// BatchCoordinator cannot answer this. The pool and its coordinator
	// are constructed unconditionally (PR #781's "always construct, never
	// stop"), so that adapter is never nil in production and its nil-ness
	// gates nothing. POST /api/upscale/batch reads this instead, before it
	// decodes a scope or walks anything, and so does GET
	// /api/library/browse-projection, before it reads the target, walks
	// the projection or probes the disk: ProjectedSize and
	// AvailableDiskSpace are wired on every bridge too.
	//
	// Nil reads as OFF, failing closed: the /v1 rule, pinned there by
	// `TestNilFeatureGatesReadAsOff`. That is the opposite of
	// OptimizeActive's nil below, which keeps its pre-existing
	// wired == active reading; the optimize kind needs both gates, so a nil
	// here refuses it too.
	UpscaleActive func() bool

	// OptimizeActive is the LIVE on/off gate for kind="optimize".
	//
	// Distinct from OptimizeEligible and TargetRateForOptimize, which say
	// whether the feature is WIRED at all (the upscale pool exists on this
	// bridge). This says whether it is switched ON right now, and it is
	// separate precisely so cmd/bridge can wire the closures once at boot —
	// the pool's own lifetime — while the operator's toggle stays hot.
	//
	// Nil keeps the pre-existing behaviour (wired == active).
	OptimizeActive func() bool

	// DSDRenderCaps is the LIVE DSD → PCM rendition capability, folded to
	// the two bools the eligibility SQL mirrors bind (this package never
	// imports transcode): `active` — DSD sources are eligible for the
	// optimize kind's compact tier and the pcm kind; `dst` — DST-compressed
	// DSDIFF is too. Wired in cmd/bridge/main.go to the same closure every
	// other DSD gate reads. Nil-safe: absent reads as (false, false), which
	// keeps every coverage number byte-identical to pre-v43.
	DSDRenderCaps func() (active, dst bool)

	// DSDRenderEligible is the per-track DSD gate the projection endpoint
	// consults for kind=optimize (the compact tier) and kind=pcm — wired to
	// transcode.DSDRenderEligible under the live caps. Nil-safe: absent,
	// DSD rows keep counting as "variants not possible".
	DSDRenderEligible func(sourcePath, codec string, isDSD bool, sourceRate int, compression string) bool

	// TargetRateForPCMRender resolves the faithful tier's rate (176400 /
	// 192000, by DSD family; 0 = ineligible). Wired to
	// transcode.TargetRateForPCMRender. Nil-safe alongside
	// DSDRenderEligible — absent, kind=pcm answers 503.
	TargetRateForPCMRender func(sourceRate int) int

	// DSDRenderToolchain reports whether ffmpeg with the dsd_* decoders is
	// on the bridge host (the doctor's verdict), with a bounded reason
	// when it is not. Backs the settings page's warning under the
	// `dsdRenderEnabled` switch and the PATCH report's `+reason`. Nil-safe:
	// absent, the switch carries no toolchain verdict.
	DSDRenderToolchain func() (ok bool, why string)

	// BatchCoordinator is the v1.3 admin Library Inspector's gateway
	// to the transcode.Coordinator. Wired to a closure-based adapter
	// in cmd/bridge/main.go (same decoupling pattern as
	// UpscaleStats / UpscaleEnqueuer). Nil-safe — when absent the
	// batch submit, list and cancel handlers answer 503.
	//
	// WIRED, not ACTIVE. cmd/bridge constructs the coordinator whatever
	// `upscale.enabled` says, so a non-nil value here says only that the
	// pool exists. Whether a submit may start work is UpscaleActive's
	// question.
	BatchCoordinator AdminBatchCoordinator

	// VariantDeleter is the admin-side gateway to the same
	// list/unlink/DeleteVariant/SSE-publish pipeline that powers
	// the public `DELETE /v1/upscale/variants` endpoint. Wired in
	// cmd/bridge to an adapter around `api.Server.RunVariantDelete`
	// so the admin console and the iOS app go through exactly one
	// code path on the way out — no risk of drift between the two
	// destructive surfaces. Nil-safe: when absent (a test harness;
	// cmd/bridge always wires it) the admin handler surfaces 503
	// service_unavailable, matching the `BatchCoordinator == nil` shape
	// on the same page.
	//
	// Wired whatever `upscale.enabled` says, and deliberately NOT gated
	// on UpscaleActive: an operator who switches upscaling off must still
	// be able to reclaim the disk its renditions use (see
	// apiUpscaleVariantsDelete).
	VariantDeleter AdminVariantDeleter

	// IsSupervised reports whether the current process is running
	// under launchd / systemd / Windows SCM — i.e. whether
	// `os.Exit(0)` will trigger an automatic relaunch. Threaded
	// through to `settingsResponse.IsSupervised` so the admin UI
	// can show "Restart now" (auto-relaunch promised) versus
	// "Stop now (manual restart required)" (operator must run the
	// service back up themselves). Wired in `cmd/bridge/main.go`
	// from `supervision.IsSupervised()`. Defaults to false in
	// test harnesses, which yields the conservative — never-
	// promise-relaunch — UI wording, never the lying one.
	IsSupervised bool

	// AdminAuth is the admin credentials + session store. Required
	// in public mode (the boundary middleware refuses to start
	// without it); ignored in loopback mode where there's no auth
	// layer at all. Wired in cmd/bridge/main.go.
	//
	// When non-nil AND IsPublic() is true, the session middleware
	// is active: pages require a valid session cookie and the API
	// returns JSON 401 on missing/invalid credentials. When nil,
	// the historical loopback-only behaviour is preserved.
	AdminAuth *adminauth.Store

	// LoginLimiter is the failed-login rate limiter. Required
	// alongside AdminAuth in public mode; ignored in loopback. The
	// limiter's own goroutine is managed by its NewRateLimiter /
	// Stop API — admin doesn't own its lifecycle.
	LoginLimiter *adminauth.RateLimiter

	// TLSConfig, when non-nil, makes Serve wrap the underlying
	// net.Listener in tls.NewListener using this config — i.e. the
	// admin console serves HTTPS instead of plain HTTP. Required
	// when the bridge terminates TLS for the admin console
	// itself (public mode + autocert.enabled). Nil when:
	//   - loopback mode (historical no-TLS contract); OR
	//   - public mode with AdminTLSTerminatedByProxy=true
	//     (reverse proxy fronts TLS, bridge serves plain HTTP on
	//     a private interface).
	//
	// Wired in cmd/bridge/main.go via certManager.AdminTLSConfig().
	TLSConfig *tls.Config

	// AutocertStatus surfaces a per-request snapshot of the
	// autocert.Manager's live state for the dashboard tile.
	// Nil-safe — when absent the tile renders "not configured"
	// and /api/autocert/status returns the same disabled shape.
	// Wired via a closure in cmd/bridge/main.go so this package
	// doesn't import internal/tlsacme.
	AutocertStatus func() AutocertStatusSnapshot

	// MDNSToggle is the hot-reload callback for the mDNS
	// advertiser. The Settings PATCH handler fires it after
	// persisting a `mdns.enabled` change, with the new resolved
	// value. main.go wires it to its mdnsLifecycle.Set; nil
	// (test wiring) means the change persists but the runtime
	// state doesn't flip — operator restart picks it up.
	MDNSToggle func(enabled bool)

	// TailscaleDisable stops the cli auto-pilot: it cancels its
	// ctx + clears the LE cert from certManager. The Settings PATCH
	// handler fires it once a change to disabled is saved and
	// published, and only where TailscaleRunning says that the
	// auto-pilot runs. It stops no built-in node, which runs until
	// the process ends, and transitions INTO cli/tsnet still require
	// restart (auto-pilot + listener composition need a clean boot).
	TailscaleDisable func()

	// TailscaleRunning says which Tailscale backend this process still
	// runs: cli (the auto-pilot, until it is stopped), tsnet (the built-in
	// node, until the process ends) or disabled (neither). It reads memory
	// alone and never the configured mode, which a save can have moved away
	// from what serve started. Nil where nothing is wired.
	TailscaleRunning func() config.TailscaleMode

	// UPnPUpstream is the admin-side gateway to the upstream
	// MediaServer feature (bridge PR E). Wired to an adapter around
	// the cmd/bridge upnpUpstreamLifecycle so the Devices page can
	// surface per-server discovery state + ingest stats + a
	// force-rescan button. Nil-safe — when absent (operator hasn't
	// enabled `upnpUpstream.enabled` in bridge.yaml), the relevant
	// admin endpoints return a stable error envelope the frontend
	// uses to hide the UPnP card.
	UPnPUpstream UPnPUpstreamProvider
}

// AutocertStatusSnapshot mirrors tlsacme.Status for the admin
// surface, defined here so the admin package stays decoupled from
// internal/tlsacme. Wired via the AutocertStatus closure.
type AutocertStatusSnapshot struct {
	Domain      string     `json:"domain,omitempty"`
	CertPresent bool       `json:"certPresent"`
	NotAfter    *time.Time `json:"notAfter,omitempty"`
	LastError   string     `json:"lastError,omitempty"`
	LastCheck   *time.Time `json:"lastCheck,omitempty"`
}

// AdminBatchCoordinator is the admin-side interface the Library
// Inspector's "Upscale this folder" button + the Jobs page consume.
// Implemented by an adapter in cmd/bridge/main.go around
// transcode.Coordinator — same UpscaleEnqueuer / UpscaleStats
// decoupling pattern. The methods mirror `api.BatchCoordinator`
// but use admin-package wire shapes (`AdminBatchRow`, etc.) so
// the admin package stays free of internal/api.
//
// `Submit` takes a `context.Context` so the HTTP request's
// cancellation propagates through to the coordinator and any
// downstream listings the coordinator does internally
// (manifest projection walk). Per Gemini high on PR #202.
//
// `SubmitOptimize` is the kind="optimize" sibling — it enrolls a
// path into a CarPlay-optimized batch (16-bit, family-preserving
// 44.1k/48k FLAC). The target params are auto-derived per-track
// (see transcode.TargetRateForOptimize) so there's no rate/bits
// argument; the result struct's `TargetRate`/`TargetBits` reflect
// the most common per-track resolution (mixed-family scopes use
// 0 to signal "varies"). Added in the Library Inspector tile-redesign
// PR alongside the per-tile "Generate CarPlay-optimized variants"
// affordance.
//
// `SubmitPaths` / `SubmitOptimizePaths` are the IDENTITY-scoped twins:
// the same work over an explicit set of tracks rather than a subtree,
// with `label` used only for the batch row's display path. They exist
// because an album is a set, not a subtree — its directory is the
// common ancestor of its tracks and is routinely shared with other
// albums, so a prefix submit would silently enqueue the neighbours.
// See variantScope.
type AdminBatchCoordinator interface {
	Submit(ctx context.Context, libraryRelPath string, targetRate, targetBits int) (AdminBatchSubmitResult, error)
	SubmitOptimize(ctx context.Context, libraryRelPath string) (AdminBatchSubmitResult, error)
	SubmitPaths(ctx context.Context, label string, paths []string, targetRate, targetBits int) (AdminBatchSubmitResult, error)
	SubmitOptimizePaths(ctx context.Context, label string, paths []string) (AdminBatchSubmitResult, error)
	SubmitPCMRender(ctx context.Context, libraryRelPath string) (AdminBatchSubmitResult, error)
	SubmitPCMRenderPaths(ctx context.Context, label string, paths []string) (AdminBatchSubmitResult, error)
	Cancel(idHex string) error
	ListBatches(limit int) ([]AdminBatchRow, error)
	Throughput() AdminBatchThroughput
}

// AdminBatchSubmitResult is the wire shape returned by the admin
// Submit endpoint. Mirrors transcode.SubmitResult + api.BatchSubmitResult
// field-for-field, but for Truncated, which has no twin in /v1. It lives
// here so the admin templates can JSON-decode without importing either of
// those packages.
type AdminBatchSubmitResult struct {
	BatchID            string `json:"batchID"`
	Path               string `json:"path"`
	TargetRate         int    `json:"targetRate"`
	TargetBits         int    `json:"targetBits"`
	TotalFiles         int    `json:"totalFiles"`
	AlreadyCovered     int    `json:"alreadyCovered"`
	ProjectedSizeBytes int64  `json:"projectedSizeBytes"`
	AvailableBytes     int64  `json:"availableBytes"`
	EnqueuedCount      int    `json:"enqueuedCount"`
	// Truncated says what ended the batch before its last track:
	// "queue_full", or "stopped" for anything else. Left out where nothing
	// did. It carries no count of the tracks left out, since some of them
	// may be converting for another batch.
	Truncated string `json:"truncated,omitempty"`
}

// AdminBatchRow is the per-row wire shape returned by the admin
// list endpoint (Jobs page consumer).
//
// `CreatedAt` / `UpdatedAt` are `time.Time` (RFC 3339-encoded on
// the wire) rather than int64 nanoseconds. JavaScript's Number
// type can't safely represent 64-bit ns timestamps — values above
// 2^53 round, causing the Jobs page to render a date a few
// hundred milliseconds off. The string form parses safely via
// `new Date(...)`. Per Gemini high on PR #202.
type AdminBatchRow struct {
	ID             string `json:"id"`
	Path           string `json:"path"`
	TargetRate     int    `json:"targetRate"`
	TargetBits     int    `json:"targetBits"`
	Status         string `json:"status"`
	TotalFiles     int    `json:"totalFiles"`
	ProcessedFiles int    `json:"processedFiles"`
	FailedFiles    int    `json:"failedFiles"`
	// SkippedFiles is the count of projection-eligible tracks that
	// Submit/SubmitOptimize did NOT enqueue (already at target,
	// lossy, DSD, unknown format, etc.). Distinct from FailedFiles
	// (per-job SoX failures during the run). The Jobs page renders
	// "X tracks skipped" as a sub-line whenever this is > 0.
	SkippedFiles int    `json:"skippedFiles,omitempty"`
	Error        string `json:"error,omitempty"`
	// Kind is the batch's job kind ("upscale" / "optimize" / "pcm"),
	// recorded at submit since migration v43; empty on older rows, which
	// the Jobs page derives from the (0, 16) optimize sentinel.
	Kind      string    `json:"kind,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// AdminBatchThroughput is the wire shape returned by the
// throughput proxy. Mirrors transcode.ThroughputSnapshot.
type AdminBatchThroughput struct {
	JobsPerHour float64 `json:"jobsPerHour"`
	EtaSeconds  float64 `json:"etaSeconds"`
	Samples     int     `json:"samples"`
}

// AdminBatchInsufficientDiskSpace is the typed-error shape
// returned when the coordinator's pre-flight refuses a submit.
type AdminBatchInsufficientDiskSpace struct {
	ProjectedBytes int64
	RequiredBytes  int64
	AvailableBytes int64
}

func (e *AdminBatchInsufficientDiskSpace) Error() string {
	return "upscale batch: insufficient disk space"
}

// AdminVariantDeleter is the admin-side interface the
// `DELETE /api/upscale/variants` handler consumes. The single
// `Delete` method takes a parsed admin-package request and
// returns a parsed admin-package response — the adapter in
// cmd/bridge/main.go translates to/from the `api` package's
// `VariantDeleteRequest` / `VariantDeleteResponse` shapes so the
// admin package stays free of `internal/api` (same decoupling
// pattern as `AdminBatchCoordinator`).
//
// Errors:
//   - `ErrAdminVariantDeleterUnavailable` (sentinel) → handler emits
//     503 service_unavailable. Distinguishes "feature off on this
//     bridge" from "feature on but listing failed".
//   - Any other error → handler emits 500 internal, with the error
//     surface text in the response body.
type AdminVariantDeleter interface {
	Delete(ctx context.Context, req AdminVariantDeleteRequest) (AdminVariantDeleteResponse, error)
}

// AdminVariantDeleteRequest is the parsed-and-validated input to
// the admin handler's call into the deleter. Exactly one of `All` /
// `Prefix` / `Path` / `Paths` is set on any valid request; the handler
// short-circuits the unscoped form behind a typed-phrase
// confirmation in the UI (matches the `bridge artwork --gc`
// `--confirm` CLI convention) plus the existing `?confirm=true`
// query gate for direct callers.
type AdminVariantDeleteRequest struct {
	All    bool
	Prefix string
	Path   string
	// Paths is the identity-scoped shape: an explicit set of exact
	// source paths, produced by expanding an `albumId` / `artistId`
	// query parameter against the library catalog. Not interchangeable
	// with Prefix — see variantScope for why an album cannot be
	// addressed as a directory.
	Paths []string
	// Kind narrows the deletion to one variant kind ("upscale" /
	// "optimize"); empty preserves pre-feature behaviour (deletes
	// BOTH kinds matching the path scope). Wire-shape mirror of
	// `api.VariantDeleteRequest.Kind`; the adapter in
	// cmd/bridge/main.go translates the field across the
	// admin↔api boundary. The Library Inspector's per-kind drawer
	// Delete buttons set this to scope the destructive action.
	Kind string
}

// AdminVariantDeleteResponse is the wire shape returned on
// success. Same field set as the public endpoint's response so
// the admin UI can render "deleted N variants, freed Y bytes"
// directly from this body.
type AdminVariantDeleteResponse struct {
	DeletedCount int      `json:"deletedCount"`
	FreedBytes   int64    `json:"freedBytes"`
	DeletedPaths []string `json:"deletedPaths"`
}

// ErrAdminVariantDeleterUnavailable is the sentinel error the
// `DELETE /api/upscale/variants` handler matches against to emit
// 503 — wired to wrap `api.ErrVariantDeleteUnavailable` in the
// cmd/bridge adapter so the admin package stays decoupled from
// the api package's error definitions.
var ErrAdminVariantDeleterUnavailable = errors.New("variant deleter not wired")

// UpscalePoolStats mirrors `transcode.PoolStats` field-for-
// field, Dropped aside (no console surface shows it: a drop is
// reported by the pool's drop-burst line and its batch's row, backlog
// B155), but lives here so the admin package compiles without
// importing internal/transcode. The wiring closure in
// cmd/bridge/main.go translates between the two value types.
type UpscalePoolStats struct {
	Workers  int    `json:"workers"`
	QueueCap int    `json:"queueCap"`
	QueueLen int    `json:"queueLen"`
	Inflight int    `json:"inflight"`
	Enqueued uint64 `json:"enqueued"`
	Done     uint64 `json:"done"`
	Failed   uint64 `json:"failed"`
	// ActiveWorkers is the live per-worker grid (one entry per worker
	// slot, Busy=false for idle). Drives the Jobs page's "Workers" panel.
	// Carries StartedAtUnixMs (not a ticking elapsed) so the SSE upscale
	// frame stays diff-stable while a job runs — the browser ticks the
	// elapsed display locally.
	ActiveWorkers []ActiveWorkerView `json:"activeWorkers,omitempty"`
}

// ActiveWorkerView is one worker's live slot in the upscale pool — the
// SSE worker grid on the Jobs page renders one row per entry. Mirror of
// transcode.ActiveJobView; cmd/bridge maps between the two so
// internal/admin doesn't import internal/transcode (same decoupling as
// the UpscaleStats closure).
type ActiveWorkerView struct {
	WorkerID         int    `json:"workerId"`
	Busy             bool   `json:"busy"`
	SourceRel        string `json:"sourceRel,omitempty"`
	SourceSampleRate int    `json:"sourceSampleRate,omitempty"`
	SourceBits       int    `json:"sourceBits,omitempty"`
	TargetSampleRate int    `json:"targetSampleRate,omitempty"`
	TargetBits       int    `json:"targetBits,omitempty"`
	Quality          string `json:"quality,omitempty"`
	Kind             string `json:"kind,omitempty"`
	StartedAtUnixMs  int64  `json:"startedAtUnixMs,omitempty"`
}

// AnalysisSweepState is the auto-analysis sweeper's lifecycle snapshot
// — the `sweep` object on /api/analysis/stats and the SSE `analysis`
// frame. Timestamps are *time.Time so `omitempty` genuinely drops the
// zero value (the PR #68 omitempty-time.Time lesson: a bare time.Time
// would emit "0001-01-01T00:00:00Z"). NextDueAt moves once per tick
// arm — deliberately NOT a ticking countdown, which would churn the SSE
// diff every frame (the PR #107 UptimeSec lesson); the browser computes
// the countdown locally.
type AnalysisSweepState struct {
	Running        bool                 `json:"running"`
	LastStartedAt  *time.Time           `json:"lastStartedAt,omitempty"`
	LastFinishedAt *time.Time           `json:"lastFinishedAt,omitempty"`
	NextDueAt      *time.Time           `json:"nextDueAt,omitempty"`
	Last           *AnalysisSweepCounts `json:"last,omitempty"`
}

// AnalysisSweepCounts is the last completed sweep's candidate
// breakdown — the exact per-run numbers from
// collectAnalysisCandidates and the enqueue pass after it (the SQL
// coverage tile is the approximate whole-library view; these are the
// sweeper's own truth).
//
// Every int field but Total is a bucket, and the buckets partition Total:
// each track lands in exactly one, except those a saturated queue left for
// the next sweep (QueueSaturated). The console's describeAnalysisSweep
// renders each bucket as a part of Total, so a new int field is a new part
// that line has to name. TestDescribeAnalysisSweepAccountsForEveryTrack
// fails until it does.
type AnalysisSweepCounts struct {
	Total       int `json:"total"`
	UpToDate    int `json:"upToDate"`
	DSDExcluded int `json:"dsdExcluded"`
	// WavPackAPE is how many WavPack and Monkey's Audio sources the sweep
	// passed over: the bridge serves them as they are and decodes nothing
	// of theirs (backlog B489).
	WavPackAPE int `json:"wavpackApe"`
	ZeroByte   int `json:"zeroByte"`
	Missing    int `json:"missing"`
	// Unreadable is how many candidates THIS sweep skipped because the
	// decoders have refused them repeatedly. Reported beside Missing and
	// never folded into it: one is a path the bridge could not address, the
	// other a file it addressed and could not read, and they have different
	// remedies.
	Unreadable int `json:"unreadable"`
	Enqueued   int `json:"enqueued"`
	// AlreadyQueued is how many candidates THIS sweep found already queued
	// or running (analyze.ErrDuplicateInflight). Kept apart from Enqueued,
	// which is only the work this sweep added: a track has no analysis row
	// until its job finishes, so every sweep during a long first analysis
	// re-offers the whole backlog, and counting those as enqueued reported
	// a full queue of old work as new, every sweep.
	AlreadyQueued  int  `json:"alreadyQueued"`
	QueueSaturated bool `json:"queueSaturated,omitempty"`
}

// AutoOptimizeJobState is the auto-optimize sweeper's card on
// /api/jobs. Enabled is the operator's three switches (upscale, the
// CarPlay kind, pre-generation), read live; Active the sweeper's own
// gate, the switches AND a usable sox, the predicate every sweep asks.
// DegradedReason is the bounded key for Enabled-but-not-Active
// ("sox_missing"), as on the analysis card. Active read the switches
// alone until 2026-09-28, so the card said "on" through every sweep a
// missing sox turned into failed jobs. Lifecycle fields follow
// AnalysisSweepState's shape and rules — pointer timestamps so
// omitempty genuinely drops them, and no ticking countdowns.
type AutoOptimizeJobState struct {
	Enabled        bool                     `json:"enabled"`
	Active         bool                     `json:"active"`
	DegradedReason string                   `json:"degradedReason,omitempty"`
	Running        bool                     `json:"running"`
	LastStartedAt  *time.Time               `json:"lastStartedAt,omitempty"`
	LastFinishedAt *time.Time               `json:"lastFinishedAt,omitempty"`
	NextDueAt      *time.Time               `json:"nextDueAt,omitempty"`
	Last           *AutoOptimizeSweepCounts `json:"last,omitempty"`
}

// AutoOptimizeSweepCounts is the last completed auto-optimize sweep's
// outcome. Remaining is the whole-library backlog under the same
// predicate the sweep selects on (so the card's number and the work
// cannot drift); the rest are that run's own tallies.
//
// DiskFloorReached and QueueSaturated are the two "stopped early"
// signals an operator needs in order to understand why pre-generation
// stalled — without them a sweep that enqueued nothing because the
// volume is nearly full is indistinguishable from one that had nothing
// to do.
//
// ChangedSinceScan counts candidates whose file changed on disk after the
// scan that wrote its row. They are passed over, not rendered: a rendition
// would record a version the serve path or the next sweep calls stale
// (cmd/bridge rendition_stamp.go). The scan that reads them offers them
// again.
//
// Ineligible, Unresolvable and ChangedSinceScan count every candidate the
// sweep looked at and passed over, so each can be larger than
// autoOptimize.maxPerSweep: that caps the jobs a sweep hands to the queue,
// and a sweep goes on past the rows it passes over (backlog B1861).
type AutoOptimizeSweepCounts struct {
	// Disabled marks a sweep that short-circuited because the feature
	// is off. Reported rather than omitted so an operator who just
	// toggled it sees the state reflected instead of frozen numbers.
	Disabled         bool  `json:"disabled,omitempty"`
	Enqueued         int   `json:"enqueued"`
	Regenerated      int   `json:"regenerated,omitempty"`
	AlreadyInflight  int   `json:"alreadyInflight,omitempty"`
	Ineligible       int   `json:"ineligible,omitempty"`
	Unresolvable     int   `json:"unresolvable,omitempty"`
	ChangedSinceScan int   `json:"changedSinceScan,omitempty"`
	Remaining        int   `json:"remaining"`
	ProjectedBytes   int64 `json:"projectedBytes,omitempty"`
	FreeBytes        int64 `json:"freeBytes,omitempty"`
	MinFreeBytes     int64 `json:"minFreeBytes,omitempty"`
	DiskFloorReached bool  `json:"diskFloorReached,omitempty"`
	QueueSaturated   bool  `json:"queueSaturated,omitempty"`
}

// FingerprintJobState is the acoustic-fingerprint card's snapshot on
// /api/jobs. Enabled is the config flag; Active the runtime verdict
// (flag AND enrich.enabled AND fpcalc AND AcoustID key, read live);
// DegradedReason the bounded key explaining an Enabled-but-inactive state
// ("enrichment_off" / "fpcalc_missing" / "no_api_key"). Lifecycle fields follow
// AnalysisSweepState's shape and rules (pointer timestamps, no ticking
// countdowns).
type FingerprintJobState struct {
	Enabled        bool                    `json:"enabled"`
	Active         bool                    `json:"active"`
	DegradedReason string                  `json:"degradedReason,omitempty"`
	Running        bool                    `json:"running"`
	LastStartedAt  *time.Time              `json:"lastStartedAt,omitempty"`
	LastFinishedAt *time.Time              `json:"lastFinishedAt,omitempty"`
	NextDueAt      *time.Time              `json:"nextDueAt,omitempty"`
	Last           *FingerprintSweepCounts `json:"last,omitempty"`
}

// FingerprintSweepCounts is the last completed fingerprint sweep's
// outcome: candidates examined, tracks the audio identified, and rows
// re-queued for the enricher.
type FingerprintSweepCounts struct {
	Candidates int `json:"candidates"`
	Resolved   int `json:"resolved"`
	Requeued   int `json:"requeued"`
	// KeyRefused says why a refused key ended a pass (backlog B1824):
	// "user_key_required" where AcoustID asks for a user key,
	// "user_key_invalid" where the one there is wrong or no header can carry
	// it, and "invalid" for every other refusal. Absent for every other pass.
	// The card then says that, and not the counts: Candidates is what the pass
	// set out to examine.
	KeyRefused string `json:"keyRefused,omitempty"`
}

// JobRunState is the minimal last/next-run shape shared by background
// jobs that don't carry a per-run breakdown (smart-mix regenerator,
// backup ticker). Same timestamp rules as AnalysisSweepState.
type JobRunState struct {
	Running        bool       `json:"running"`
	LastStartedAt  *time.Time `json:"lastStartedAt,omitempty"`
	LastFinishedAt *time.Time `json:"lastFinishedAt,omitempty"`
	NextDueAt      *time.Time `json:"nextDueAt,omitempty"`
}

// TailscaleProvider is the read+refresh side of the Tailscale auto-pilot
// the admin tile reads. The adapter in cmd/bridge/main.go wraps the
// process-scoped autopilot so the wire shape lives entirely in this
// package — keeps internal/admin decoupled from cmd/bridge's
// implementation choices (background renewer cadence, mint trigger
// strings, etc.).
type TailscaleProvider interface {
	Status() TailscaleStatus
	RefreshNow(ctx context.Context) TailscaleStatus
}

// TailscaleStatus is the JSON shape /api/tailscale/status returns.
// Mirrors `cmd/bridge/tailscaleStatus` but lives here so the admin
// package compiles without importing cmd/bridge.
//
// Optional time fields are pointers (Qodo on PR #102): a non-pointer
// `time.Time` with `json:",omitempty"` still serialises the zero
// value `"0001-01-01T00:00:00Z"` because `omitempty` doesn't recognise
// time-zero. Pointer form honours `omitempty` correctly. Matches the
// `tokenRow.ExpiresAt *time.Time` precedent.
//
// `MagicDNSURL` is the operator-facing bridge URL on the magic-DNS
// endpoint, including the configured listen port (NOT a hard-coded
// `:7788` — operators using non-default `cfg.ListenAddress` need the
// right URL surfaced for manual recovery, CodeRabbit on PR #102).
type TailscaleStatus struct {
	CLIAvailable bool `json:"cliAvailable"`
	// Mode is the configured tailscale.mode ("cli" / "tsnet" /
	// "disabled"). Threaded into the snapshot so the admin tile can
	// distinguish "operator set mode=disabled" from "mode=cli but the
	// tailscale CLI isn't on this host" — the two used to collapse into
	// an identical misleading "Disabled" badge because the tile read
	// only runtime CLI detection. Empty only in legacy snapshots.
	Mode string `json:"mode,omitempty"`
	// DisablePending reports that Mode is "disabled" while this process
	// still has its built-in node, which only a restart takes down: until
	// then the bridge may stay reachable through it.
	DisablePending bool `json:"disablePending,omitempty"`
	// Starting reports that the built-in node isn't up yet and that no start
	// of it has failed: the bridge keeps trying. The words are the page's
	// (renderTailscaleTile), and no error stands beside it.
	Starting bool `json:"starting,omitempty"`
	// PublicMode reports whether the bridge is in public/autocert mode,
	// where the Tailscale auto-pilot doesn't apply at all. The tile
	// hides itself in that case rather than showing a "Disabled"
	// badge that reads as a misconfiguration, unless DisablePending:
	// the built-in node works there too.
	PublicMode        bool       `json:"publicMode"`
	NodeName          string     `json:"nodeName,omitempty"`
	MagicDNSName      string     `json:"magicDNSName,omitempty"`
	HTTPSCertsEnabled bool       `json:"httpsCertsEnabled"`
	CertPresent       bool       `json:"certPresent"`
	CertNotAfter      *time.Time `json:"certNotAfter,omitempty"`
	CertPath          string     `json:"certPath,omitempty"`
	MagicDNSURL       string     `json:"magicDNSURL,omitempty"`
	LastError         string     `json:"lastError,omitempty"`
	LastChecked       *time.Time `json:"lastChecked,omitempty"`

	// BackendState is the upstream `ipnstate.Status.BackendState`
	// surfaced for consumers that need to gate on whether the embedded
	// tsnet node is fully up. One of: "NoState", "NeedsLogin",
	// "NeedsMachineAuth", "Stopped", "Starting", "Running". Empty when
	// the source is the CLI auto-pilot (cli-mode adapter) — that path
	// drives its own check via `CLIAvailable` + `MagicDNSName` for
	// existing consumers; new consumers consult this explicit field.
	BackendState string `json:"backendState,omitempty"`

	// TailscaleIPs are the local node's tailnet-assigned addresses
	// (CGNAT 100.x IPv4 + ULA fd7a:115c:a1e0::/48 IPv6) as strings,
	// surfaced so the api layer can advertise them in
	// `/v1/health.endpoints` for iOS clients that need an IP fallback
	// when MagicDNS resolution misses. Populated by BOTH sources since
	// PR #269: the tsnet path from `ipnstate.Status.Self.TailscaleIPs`,
	// the cli path from `tailscale status --json`'s `Self.TailscaleIPs`
	// (cmd/bridge/tailscale.go, toAdminStatus). This comment said
	// "empty in cli-mode" for four months after that stopped being
	// true. `omitempty` keeps the existing admin-tile JSON shape
	// unchanged when a source has none to report.
	TailscaleIPs []string `json:"tailscaleIPs,omitempty"`

	// UploadsHeldOff says, in tsnet mode, what holds the embedded node's
	// diagnostic-log uploads off where tailscale.uploadDiagnosticLogs allows
	// them (the launch environment, this process earlier, a stop that gave
	// up on a stalled start, or something else in it), and what makes the
	// setting apply; empty where the setting does not allow them or nothing
	// holds them off. A line of its own in the tile, so a node the tailnet
	// accepted keeps its badge (backlog B749, B830).
	UploadsHeldOff string `json:"uploadsHeldOff,omitempty"`
}

// UpdateProvider is the read-side of the updater used by the admin
// console. Implemented by the adapter in cmd/bridge/main.go around
// internal/updater.Updater. CheckNow takes a context so a slow GitHub
// response can be cancelled if the operator's browser disconnects, and
// Install and Rollback take the request's, which ends their wait for
// the install marker's lock.
//
// CheckNow, Install and Rollback return errors the admin handler classifies
// via errors.Is against the package-level sentinels below
// (ErrNoUpdate / ErrActiveSessions / ErrInstallNotSupported /
// ErrPathNotWritable / ErrUpdateChecksOff). The adapter is responsible for mapping
// internal/updater's typed errors onto these admin-facing sentinels
// so this package stays decoupled from internal/updater's API. CheckNow's
// only error is ErrUpdateChecksOff (backlog B761): a check that failed
// upstream answers its status, whose LastError says so.
type UpdateProvider interface {
	Status() UpdateStatus
	CheckNow(ctx context.Context) (UpdateStatus, error)
	Install(ctx context.Context, force bool) (UpdateStatus, error)
	Rollback(ctx context.Context, force bool) error
}

// Sentinel errors for the install / rollback paths. Defined in
// admin/ rather than re-exported from internal/updater so the wire
// shape lives entirely in this package — handlers_api.go classifies
// via errors.Is, not string-substring (which was the original
// implementation; PR #42 review flagged the fragility).
//
// The adapter in cmd/bridge/main.go translates internal/updater's
// equivalent errors to these via fmt.Errorf("%w: %s", ErrXxx, ...)
// so the admin handler can switch on errors.Is without reaching
// into the updater package.
var (
	ErrUpdateNoUpdate        = errors.New("no update available")
	ErrUpdateActiveSessions  = errors.New("active downloads in flight")
	ErrUpdateInstallInFlight = errors.New("an install is already in progress")
	// ErrUpdatePendingRestart: the candidate is already on disk and the
	// process has not restarted into it. A second install would re-run
	// the download and destroy the .bak the first one created, so the
	// remedy is Restart — which is why this is its own code rather than
	// falling through to the generic install-failed 502.
	ErrUpdatePendingRestart  = errors.New("this release is already installed and waiting for a restart")
	ErrUpdateNotSupported    = errors.New("self-install not supported on this platform")
	ErrUpdatePathNotWritable = errors.New("binary path not writable")
	// ErrUpdateConfigRefused: the new version's settings check refused
	// this bridge's settings, so nothing was installed (backlog B613). Its
	// own code, a 409, since the remedy is the settings, which the detail
	// names by line, and nothing went wrong in the install itself.
	ErrUpdateConfigRefused = errors.New("the new version refuses this bridge's settings")
	// ErrUpdateConfigCheckFailed: the new version's settings check did not
	// answer, so nothing was installed; trying again checks again.
	ErrUpdateConfigCheckFailed = errors.New("the new version could not check this bridge's settings")
	// ErrUpdateMarkerLocked: the install marker's lock could not be held
	// (another process holds it, or the data dir's filesystem keeps no
	// locks), so nothing was installed or rolled back (backlog B692).
	ErrUpdateMarkerLocked = errors.New("the install marker's lock cannot be held")
	// ErrUpdateRollbackRefused: the rollback would put the backup back over
	// a store a newer version may have changed, so nothing was rolled back.
	ErrUpdateRollbackRefused = errors.New("the rollback was refused")
	// ErrUpdateChecksOff: update checks are off (update.checkEnabled,
	// backlog B761), so a check or an install was refused, or stopped
	// under way, with nothing asked of GitHub for it or installed. A 409,
	// its own code: the switch is the remedy, and nothing went wrong. A
	// rollback, a status and the install's probation are never refused for
	// it.
	ErrUpdateChecksOff = errors.New("update checks are off")
	// ErrUpdateChecksOffLocked: a save that turns update checks off could not
	// hold the install marker's lock (another holder past its wait, or the
	// lock failed), so nothing was saved (backlog B761's round 3). A 409,
	// `marker-locked`, B692's code for the same lock.
	ErrUpdateChecksOffLocked = errors.New("the install marker's lock cannot be held for the off")
	// ErrUpdateChecksOffRefused: an off saved now would keep a crash rollback
	// from putting back a backup that refuses settings that write
	// update.checkEnabled, so nothing was saved (backlog B761's round 3). A
	// 409, `update-checks-off-refused`; the words say when it can be saved,
	// and how to turn the checks off without writing the key.
	ErrUpdateChecksOffRefused = errors.New("an off saved now would keep a crash rollback from putting the backup back")
	// ErrUpdateChecksOffUnchecked: whether an off saved now would keep a crash
	// rollback from putting the backup back could not be told, the backup's
	// check not answering (backlog B761's round 3) or the install marker not
	// read (its round 4), so nothing was saved, failing closed. A 409,
	// `update-checks-off-unchecked`, in words of each case's own.
	ErrUpdateChecksOffUnchecked = errors.New("whether an off saved now would keep a crash rollback from putting the backup back could not be told")
	// ErrCloudCopyOnTrial: this version is on trial after its install, and the
	// release it would be put back to does not start with cloudCopy in
	// bridge.yaml, so the switch was not turned on and nothing was saved
	// (backlog B2023). A 409, `cloud-copy-on-trial`.
	ErrCloudCopyOnTrial = errors.New("this version is on trial after its install")
	// ErrCloudCopyOnUnchecked: the install marker could not be read, so
	// whether this version is on trial is not known, and the same holds. A
	// 409, `cloud-copy-unchecked`.
	ErrCloudCopyOnUnchecked = errors.New("whether this version is on trial after its install could not be told")
	// ErrCloudCopyOnLocked: the install marker's lock could not be held for
	// the on, so nothing was saved. A 409, `marker-locked`, as for the same
	// lock elsewhere.
	ErrCloudCopyOnLocked = errors.New("the install marker's lock cannot be held for the on")
	// ErrUpdateBinaryInUse: another program held a file of the install or the
	// rollback past its wait, and the bridge's binary is where it was, so
	// nothing was done (backlog B898). A 409, `binary-in-use`: trying again
	// is the remedy.
	ErrUpdateBinaryInUse = errors.New("a file of the update was in use by another program")
	// ErrUpdateBinaryMissing: the bridge's binary is not on disk, left so by
	// a put-back that failed, or found so by the recovery latch, which
	// refuses every install and rollback until it is back. A 500,
	// `recovery-required`: the bridge log names the rename that puts it back.
	ErrUpdateBinaryMissing = errors.New("the bridge's program file is not on disk")
	// ErrUpdateMarkerNotRestored: an install or a rollback that failed could
	// not put the install marker back as it read it. A 500,
	// `marker-not-restored`, never `binary-in-use`, whatever ended it.
	ErrUpdateMarkerNotRestored = errors.New("the install marker could not be put back")
)

// UpdateStatus is the wire shape /api/updates returns. Decoupled from
// internal/updater so the admin package compiles without importing it.
//
// CanInstall is the platform-capability flag the dashboard template
// uses to gate the "Install & restart" button. False on Windows
// (and any future platform where the swap path is unimplemented) so
// the operator never sees a button that returns 501. The adapter
// in cmd/bridge/main.go fills this from runtime.GOOS at construction
// time — capability is fixed for the lifetime of the process.
type UpdateStatus struct {
	CurrentVersion   string     `json:"currentVersion"`
	LatestVersion    string     `json:"latestVersion,omitempty"`
	UpdateAvailable  bool       `json:"updateAvailable"`
	ReleaseNotesURL  string     `json:"releaseNotesURL,omitempty"`
	Channel          string     `json:"channel"`
	LastCheck        *time.Time `json:"lastCheck,omitempty"`
	LastError        string     `json:"lastError,omitempty"`
	MinClientVersion string     `json:"minClientVersion,omitempty"`
	CanInstall       bool       `json:"canInstall"`
	// CanRollback reports whether POST /api/updates/rollback would put a
	// previous binary back: one is on disk to roll back TO, and the install
	// marker does not refuse it. POST /api/updates/rollback has existed
	// with no caller since it shipped, and adding a button without this
	// flag would have been worse than no button: rollback is a binary
	// swap, so an operator pressing it with nothing staged gets an error
	// where they expected a recovery. Filled by the cmd/bridge adapter,
	// which stats the .bak the installer leaves beside the live binary and
	// asks the rollback's own check of the marker (backlog B707).
	CanRollback bool `json:"canRollback"`
	// RollbackRefusal says why Roll back is not offered beside a backup
	// that is on disk: the rollback would refuse to put it back, since the
	// version installed has opened the data dir, so its store may hold
	// changes the backup's version does not read, or the install marker
	// cannot be read (backlog B707). The Updates panel shows it in a row of
	// its own, as it shows a held update. Empty where the rollback would
	// run, and where there is no backup. Names no path.
	RollbackRefusal string `json:"rollbackRefusal,omitempty"`
	// Probation says where an install of the running version that awaits
	// its confirmation stands (backlog B660): the running start's own words
	// from updater.ProbationStatus, its own start taken off the count of
	// starts that did not end cleanly, so they speak of the starts before it.
	// Empty where no install of the running version awaits its
	// confirmation. ProbationLevel is "ok", "warn" or "fail", the Updates
	// panel's badge. Names no path and no value.
	Probation      string `json:"probation,omitempty"`
	ProbationLevel string `json:"probationLevel,omitempty"`
	// DeferredReason is the most-recent gate-refusal explanation
	// from the auto-installer. Empty when the previous cycle
	// either installed the candidate, found no candidate, or
	// hadn't yet polled. Currently the only populated reason is
	// the MinClientVersion compat gate ("would orphan device(s):
	// X"); future gates can extend the same field. Surfaced in
	// the dashboard as a yellow "held update" card.
	DeferredReason string `json:"deferredReason,omitempty"`
	// RejectedVersion is a release the operator rolled back on this
	// host. The auto-installer refuses to re-install it (only a
	// strictly newer release gets through), so surfacing it is what
	// explains a bridge that sees an update and deliberately never
	// takes it. Empty when nothing has been rolled back. Filled by the
	// cmd/bridge adapter from the updater's on-disk marker — the same
	// place the auto-install gate reads it, so the two can't disagree.
	RejectedVersion string `json:"rejectedVersion,omitempty"`
	// RejectedReason says why RejectedVersion is held back when it is not
	// an operator's rollback: it refused this bridge's settings, before
	// its install or at its first start (naming the line), or it predates
	// the settings check (backlog B613). Names no path and no value. The
	// "Held update" row shows it through DeferredReason while it holds.
	RejectedReason string `json:"rejectedReason,omitempty"`
	// InstallWarning is set on an install's answer when the new version
	// was installed without its settings check, because it predates it.
	InstallWarning string `json:"installWarning,omitempty"`
	// CheckEnabled is whether update checks are on (update.checkEnabled,
	// backlog B761). While it is false the status shows nothing a check
	// found before (no latest version, no update available, no notes, no
	// held update, no last error), the Updates panel and the Jobs card say
	// "update checks off" and offer neither Install nor Check now, and both
	// answer 409 update-checks-off. Roll back, the Rollback and Probation
	// rows are not the switch's.
	CheckEnabled bool `json:"checkEnabled"`
}

// Server owns the admin listener + mux. One per process.
type Server struct {
	deps Deps

	// mu serializes the roots add/remove critical sections (pre-checks
	// against Scanner.Roots(), manifest wipe, SetRoots fan-out) and the
	// settings PATCH's commit→side-effect ordering, plus token
	// mint/revoke, and the Player page's two writes, the only writers of
	// output.player in the process: each holds it from its read of the
	// player configuration its interruption check compares (before) to its
	// answer (after), so that configuration is the one its update changes
	// (handlers_player_output.go, lockPlayerWrite). The config
	// clone→Save→Store sequence itself is serialized process-wide by
	// CfgHolder.Update's write lock — see config.RuntimeConfig — which
	// begins after such a read.
	mu sync.Mutex

	// testExportCap / testExportPage shrink GET /api/export's history
	// paging so a test can reach the cap boundary without 100,000 rows
	// through SQLite under the race detector. Zero means "use the
	// consts", so production never touches them.
	//
	// Per-server fields rather than package vars: a package-level seam is
	// a write the race detector can pair with a concurrent handler's read
	// from an earlier test's still-live httptest server. Set before the
	// server serves anything, read once per request — the same
	// construction-time convention the other unexported fields here follow.
	testExportCap  int
	testExportPage int

	// testAfterResolve, when set, runs between the byte routes' resolution
	// of a source and their open of it (a test's).
	testAfterResolve func()

	// testPlayerWriteWaits, when set, is told each time one of the Player
	// page's writes finds mu held and is about to wait for it
	// (lockPlayerWrite). Tests only: nil in production, and set before the
	// server serves anything, as the two fields above are.
	testPlayerWriteWaits func()

	// testPairingWriteWaits, when set, is told each time a pairing write
	// (the mint, the rotation) finds mu held once its endpoint list is
	// read and is about to wait for it (lockPairingWrite). Tests only: nil
	// in production, and set before the server serves anything, as the
	// fields above are.
	testPairingWriteWaits func()

	// testSettingsWriteWaits, when set, is told each time a settings PATCH
	// finds mu held and is about to wait for it (lockSettingsWrite), after
	// its look at the update check's switch. Tests only: nil in production,
	// and set before the server serves anything, as the fields above are.
	testSettingsWriteWaits func()

	// testNow, when set, is the clock the smart mixes' views read to mark
	// the Christmas family out of season (now). Tests only: nil in
	// production, where it is time.Now, and set before the server serves
	// anything, as the fields above are.
	testNow func() time.Time

	// testAfterLoginCheck, when set, runs in a login (apiLogin) and a login
	// link's redemption (apiRedeemLoginTicket) between the check that let
	// it in and the session it admits (afterLoginCheck): the window a
	// rotation or a sign-out written by another process lands in
	// (adminauth.Admission). Tests only: nil in production. An atomic
	// pointer, as the scanner's hooks are, so a test may set or clear it
	// while the server serves.
	testAfterLoginCheck atomic.Pointer[func()]

	// testEndpoints, when set, holds or hears the steps of each wait for
	// the endpoint list (endpointsWithin): the caller's choice, the
	// provider's goroutine's claim and its end. Tests only: nil in
	// production. An atomic pointer, as testAfterLoginCheck is, read once
	// a wait, so a test may set it while the server serves.
	testEndpoints atomic.Pointer[endpointsSeams]

	// pageTmpls is one template bundle per page. Each bundle pre-parses
	// layout.html + the page's own .html file so rendering is a single
	// ExecuteTemplate("layout", …) call.
	pageTmpls map[string]*template.Template

	// loginTmpl is the standalone login template — does NOT extend
	// layout.html (the layout includes admin nav, which an unauthenticated
	// visitor must not see). Parsed once in New().
	loginTmpl *template.Template

	// bgScans tracks every spawnBackgroundScan goroutine in flight so
	// graceful shutdown waits for an admin-triggered scan to finish
	// (or its context to cancel) instead of letting the process exit
	// mid-write to the SQLite store. The ScanCtx is what each scan
	// observes for cancellation; this WG is the coordination point
	// for "have all spawned scans drained their post-scan cleanup
	// before we return from Serve". Capped by the same 5s shutdown
	// grace as the HTTP listener.
	bgScans sync.WaitGroup

	// bgBackups tracks every snapshot verification the console's create
	// started (verifyInBackground), joined in the same drain as bgScans: the
	// job runs on ScanCtx, which the shutdown cancels, and writes its
	// INCOMPLETE within backup.StopWriteBound (backlog B653).
	bgBackups sync.WaitGroup

	// artistImages caches the "which artists have a cached portrait"
	// set for the player's artist grid. One ReadDir behind a short TTL;
	// see cachedArtistImages for why it is neither uncached nor
	// permanent.
	artistImagesMu sync.Mutex
	artistImages   map[string]string
	artistImagesAt time.Time

	// composition cache (dashboard master-quality breakdown).
	// Manifest.FormatDistribution does a full-table json_extract scan,
	// far too expensive for the SSE hot path — cache the bucketed
	// snapshot for compositionCacheTTL. compositionSF single-flights the
	// recompute so the 30s SSE tick / initial-emit across N open tabs
	// collapses to one scan after expiry, not N concurrent scans.
	compositionMu sync.Mutex
	composition   compositionResponse
	compositionAt time.Time
	compositionSF singleflight.Group

	// analysis-coverage cache (Jobs page analysed-vs-eligible bar).
	// Plain-column SQL (single pass over tracks ⋈ track_analysis, ~ms
	// at 20k rows) but /api/jobs is POLLED — 30s TTL + singleflight so
	// N open tabs collapse to one query per window (the composition
	// cache's shape, lighter TTL since the query is cheap).
	analysisCoverageMu sync.Mutex
	analysisCoverage   *jobsAnalysisCoverage
	analysisCoverageAt time.Time
	analysisCoverageSF singleflight.Group
	// analysisCoverageGen rises on every invalidation. The query runs
	// OUTSIDE analysisCoverageMu (it is slow and detached), so a snapshot
	// that began before a clear can finish after it and publish pre-clear
	// numbers with a fresh timestamp — defeating the invalidation for a
	// whole TTL. The reader captures the generation before querying and
	// publishes only if it still matches. (CodeRabbit on #947.)
	analysisCoverageGen uint64

	// lastBackup caches what the jobs card shows of the backups folder:
	// the newest snapshot written, the newest whose database is verified,
	// and the newest's two verdicts (backupCard). Same TTL + singleflight
	// shape as analysisCoverage above, for the same reason: /api/jobs is
	// polled every 10s per open tab, and the underlying backup.ListContext
	// walks every snapshot directory reading a manifest out of each —
	// filesystem work that has no business happening once per poll per tab.
	//
	// A poll asks the backups folder's modification time first, one stat,
	// and lists again when it moved (backlog B653): a snapshot made or
	// removed moves it, and so does a verdict's write (backup's
	// stampChange), so a snapshot `bridge backup` takes in another process,
	// and the verdict serve's own verification writes, show at the next
	// poll. invalidateLastBackup() clears the entry too, for an
	// operator-triggered snapshot.
	lastBackupMu    sync.Mutex
	lastBackupAt    time.Time // when the cache was filled
	lastBackupStamp time.Time // the backups folder's modification time then
	lastBackupCard  backupCard
	lastBackupSF    singleflight.Group
	// lastBackupListings counts the listings the card has made, for a test.
	lastBackupListings atomic.Int64

	// enrichment cache (dashboard enrichment-progress breakdown). Same shape
	// and rationale as the composition cache above: EnrichmentBreakdown is a
	// full-table json_extract scan (the matched/missing split), too expensive
	// for the SSE hot path — cache the snapshot for enrichmentCacheTTL and
	// single-flight the recompute so the 30s SSE tick / initial-emit across N
	// open tabs collapses to one scan after expiry.
	enrichmentMu sync.Mutex
	enrichment   enrichmentResponse
	enrichmentAt time.Time
	enrichmentSF singleflight.Group

	// enrichment-meta cache (dashboard coverage stats: artist images /
	// artist bios / album descriptions). AtlasMetaBreakdownCounts is a
	// full-table json_extract CTE and the artist-image set is an
	// os.ReadDir — both far too expensive per tick, and both slow-moving
	// (they change on enrichment/harvest progress, not per request) — so
	// the composed part is cached for enrichmentMetaCacheTTL (60s,
	// composition pattern) and the recompute is single-flighted.
	enrichmentMetaMu sync.Mutex
	enrichmentMeta   enrichmentMetaPart
	enrichmentMetaAt time.Time
	enrichmentMetaSF singleflight.Group

	// enrichment-retry rate guard: POST /api/enrichment/retry is refused
	// (429) within enrichRetryMinInterval of the previous accepted call.
	// The reset itself is idempotent — this is UX politeness plus
	// protection against a panic-clicked button re-queueing the enricher
	// (and its MusicBrainz pacing budget) over and over.
	enrichRetryMu sync.Mutex
	enrichRetryAt time.Time

	// library-meta caches: inspector tile artwork/booklet refs, and the
	// About card's per-folder detail. Both front a
	// StreamTrackMetaRefsUnderPrefix json_extract subtree walk
	// (full-table at the root) — composition cost class — so each
	// path's response is cached for libMetaCacheTTL and the recompute
	// is single-flighted per path. Click-driven only; the SSE publisher
	// never touches these.
	//
	// Two caches rather than one keyed map: each is typed to its own
	// response DTO (so nothing hands writeJSON an `any`), keeps its own
	// libMetaCacheMaxEntries budget, and owns its own singleflight
	// Group — see the libMetaCache docblock for why sharing a Group
	// across two response types is unsafe. Both are keyed by bare
	// normalised path and swept together by libMetaInvalidateUnder.
	libMetaRefs   libMetaCache[libraryMetaRefsResponse]
	libMetaDetail libMetaCache[libraryMetaDetailResponse]
	// libMetaMisses backs GET /api/enrichment/misses. Keyed by bare
	// normalised path only — `facet` and `limit` narrow the cached
	// snapshot in the handler rather than joining the key, so switching
	// facets in the UI can't re-walk the library once per facet.
	libMetaMisses libMetaCache[enrichmentMissesResponse]

	// Per-album variant coverage for the album grid — see
	// album_coverage.go. Its own snapshot rather than a catalog field:
	// coverage moves on its own (a background sweep writes variants
	// without bumping the catalog epoch), and its eligibility half
	// depends on the runtime upscale target.
	coverage   atomic.Pointer[coverageSnapshot]
	coverageSF singleflight.Group

	// coverageRefreshing admits one background coverage refresher at a
	// time; see refreshCoverageAsync for why the singleflight alone is
	// not enough. The refresher joins catalogState.bgRefresh, so
	// shutdown drains it with the catalog's.
	coverageRefreshing atomic.Bool

	// failCoverageBuildForTests, when set, is consulted at the top of
	// buildAlbumCoverage and a non-nil error fails the build — the only
	// way a test can reach the "active filter, no snapshot" branch, since
	// the store is concrete and a real fault cannot be injected through
	// it. Per-server rather than a package variable, for the reason the
	// export cap's seam is: a package var is a write the race detector can
	// pair with a live handler's read in another test. Set before the
	// first request, never during one.
	failCoverageBuildForTests func() error

	// dbStats caches the database-accounting + retention row counts on
	// GET /api/diagnostics for databaseStatsTTL. That block is the only
	// database work on an endpoint the page polls every 5 s, and the
	// MIN(started_at) in it is a full table scan (~9 ms at 90k rows,
	// ~40 ms at 500k). The mutex is held across the recompute, which is
	// the single-flight. See handlers_diagnostics.go.
	dbStatsMu sync.Mutex
	dbStats   *databaseStatsSnapshot
	dbStatsAt time.Time

	// network lyrics-tier rollup (Jobs page card). A full scan with a JSON
	// extraction per row — measured 25.8 ms at 21,000 tracks — on an endpoint
	// polled every 10s per open tab. Same TTL + singleflight shape as
	// analysisCoverage above, for the same reason and by the same rule.
	lyricsStatsMu   sync.Mutex
	lyricsStatsSnap *lyricsStatsSnapshot
	lyricsStatsAt   time.Time
	lyricsStatsSF   singleflight.Group

	// library-meta retry guard: POST /api/library/enrichment/retry is
	// per-PATH rate-limited (60s per normalized folder) so an operator
	// can queue retries for DIFFERENT folders back-to-back while a
	// panic-clicked button on one folder still 429s. Upstream services
	// are protected by the enricher/harvest clients' own pacing — the
	// guard is UX politeness, not the rate limiter. The map is pruned
	// opportunistically (entries older than the window).
	libMetaRetryMu sync.Mutex
	libMetaRetryAt map[string]time.Time

	// libMetaHarvestAt is the library-wide gate for the retry's
	// HarvestForceSubmit facet — that facet is inherently global (the
	// harvest submit has no per-folder scope), so two different-folder
	// retries within the window only fire it once.
	libMetaHarvestAt time.Time

	// stats DB-read last-good cache. getStatsSnapshot bounds its four
	// best-effort DB reads with snapshotDBTimeout; on error/timeout it
	// serves this last-good statsDBPart so the dashboard tiles don't flash
	// zero during scan-time lock contention (mirrors the last-good degrade
	// getCompositionSnapshot already does for the heavier format scan).
	// getStatsSnapshot runs from BOTH the REST handler and the SSE
	// publisher, so guard with a dedicated mutex.
	statsMu      sync.Mutex
	statsDB      statsDBPart
	statsDBValid bool

	// boundAdminAddr is the address the loopback socket was actually
	// bound to, recorded in ServeListener once net.Listen succeeds. It
	// is used by originMatchesAdmin() so that CSRF validation reflects
	// the port the server is *currently* listening on rather than
	// the AdminAddress value in the live config (which may have been
	// updated via a PATCH before a restart). The home-network socket
	// never writes it: its requests carry their own socket's
	// description (descOf, backlog B989).
	boundAdminAddr string

	// consoleLAN is the home-network socket's plan once OpenConsoleLAN
	// has opened one, nil for no posture (console_lan.go).
	consoleLAN *consoleLAN

	// lanSourceNoted holds the kinds of source refusal the home-network
	// socket has logged, once each.
	lanSourceNoted lanSourceNoted

	// refusedScrapeNoted is set by the first noteRefusedScrape line, which
	// is the only one this process logs.
	refusedScrapeNoted atomic.Bool

	// foreignHostSeen holds the Host names loopbackHostOnly has refused,
	// so each is logged once (noteForeignHost), bounded by
	// foreignHostSeenCap: a page that rebinds a fresh name per request
	// must not grow it, or the journal, without limit. The home-network
	// socket keeps a set of its own (foreignHostSeenLAN), so its
	// refusals cannot use up loopback's.
	foreignHostMu      sync.Mutex
	foreignHostSeen    map[string]struct{}
	foreignHostSeenLAN map[string]struct{}

	// testCompositionFlight, when set, runs inside the composition
	// snapshot's flight before its scan, so a test holds an event
	// stream waiting on the snapshot. Nil in production.
	testCompositionFlight func()

	// testStatsRead, when set, runs as the stats reads begin, on their
	// context, and its error is theirs. Nil in production.
	testStatsRead func(ctx context.Context) error

	// library catalog snapshot for /api/player/*; see catalog.go
	catalogState

	// folders keeps the folder browser's answers; see folder_answers.go
	folders folderAnswers

	// heartsRead keeps what is a favorite; see player_hearts.go
	heartsRead atomic.Pointer[heartMarks]

	// thumbSF single-flights artwork thumbnail derivation, keyed on the
	// destination path. A grid paint is a dozen DIFFERENT covers so
	// these rarely coalesce; what it prevents is a reload landing
	// mid-derive and decoding the same image a second time.
	thumbSF singleflight.Group

	// ensureThumb is manifest.EnsureThumb, but in a test that holds a copy
	// or has one fail.
	ensureThumb func(src, dst string, targetPx int) (wrote bool, err error)

	// covers makes the album covers' copies ahead of their first look; see
	// covers_ahead.go.
	covers coversState
}

// pages maps the URL-friendly page name to its template filename.
var pages = map[string]string{
	"player":      "player.html",
	"stats":       "dashboard.html",
	"library":     "library.html",
	"upload":      "upload.html",
	"cloud":       "cloud.html",
	"duplicates":  "duplicates.html",
	"jobs":        "jobs.html",
	"devices":     "devices.html",
	"upnp":        "upnp.html",
	"history":     "history.html",
	"settings":    "settings.html",
	"diagnostics": "diagnostics.html",
	"output":      "output.html",
	// Rendered by the catch-all below. It is a real page with the real
	// shell on purpose: the bare `404 page not found` Go writes by
	// default has no nav, so a mistyped or stale link left the operator
	// with the browser Back button as the only way out.
	"notfound": "notfound.html",
}

// New constructs an admin Server. Call Handler to get the http.Handler for
// ListenAndServe, or Serve to run a background listener with graceful
// shutdown.
func New(deps Deps) (*Server, error) {
	if deps.CfgHolder == nil || deps.CfgHolder.Load() == nil || deps.CfgPath == "" {
		return nil, fmt.Errorf("admin: CfgHolder and CfgPath are required")
	}
	if deps.Auth == nil || deps.Manifest == nil || deps.Scanner == nil || deps.Resolver == nil {
		return nil, fmt.Errorf("admin: Auth, Manifest, Scanner, Resolver are required")
	}
	if deps.UploadTokens == nil {
		return nil, fmt.Errorf("admin: UploadTokens is required")
	}
	tmpls := make(map[string]*template.Template, len(pages))
	for name, file := range pages {
		t, err := template.New("").Funcs(tmplFuncs).ParseFS(
			templateFS,
			"templates/layout.html",
			"templates/"+file,
		)
		if err != nil {
			return nil, fmt.Errorf("admin: parse %s: %w", file, err)
		}
		tmpls[name] = t
	}
	// login.html is standalone — must NOT include layout.html (which
	// embeds the admin nav). Parsed into its own template object so
	// an unauthenticated visitor never sees nav links to gated pages.
	loginTmpl, err := template.New("").Funcs(tmplFuncs).ParseFS(
		templateFS,
		"templates/login.html",
		"templates/login_ticket.html",
	)
	if err != nil {
		return nil, fmt.Errorf("admin: parse login.html: %w", err)
	}
	srv := &Server{deps: deps, pageTmpls: tmpls, loginTmpl: loginTmpl}
	srv.warmAsk = make(chan struct{}, 1)
	srv.ensureThumb = manifest.EnsureThumb
	srv.covers = coversState{ask: make(chan struct{}, 1), now: time.Now, rest: restFor}
	return srv, nil
}

// Handler returns the root http.Handler for the admin console. Exposed
// separately so httptest can drive it without a real listener.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	// Pages.
	// The library player owns the root. Its sub-routes are handled
	// client-side but registered here too, so a deep link works on a
	// cold load and TestTemplateHrefsResolveToRegisteredRoutes keeps
	// doing its job (a hash router would make that guard vacuous — it
	// drops "#" hrefs).
	mux.HandleFunc("GET /{$}", s.pagePlayer)
	for _, p := range playerRoutes {
		mux.HandleFunc("GET "+p, s.pagePlayer)
	}
	// The operator dashboard, retitled. Kept at a stable path of its
	// own now that "/" is the player.
	mux.HandleFunc("GET /stats", s.pageStats)
	mux.HandleFunc("GET /library", s.pageLibrary)
	mux.HandleFunc("GET /upload", s.pageUpload)
	mux.HandleFunc("GET /cloud", s.pageCloud)
	mux.HandleFunc("GET /library/inspector", redirectRetiredInspector)
	mux.HandleFunc("GET /library/duplicates", s.pageDuplicates)
	mux.HandleFunc("GET /jobs", s.pageJobs)
	mux.HandleFunc("GET /devices", s.pageDevices)
	mux.HandleFunc("GET /upnp", s.pageUPnP)
	mux.HandleFunc("GET /history", s.pageHistory)
	// The page was "/data" while it carried playlists, favorites AND
	// telemetry. It carries only telemetry now, so the URL says so — and
	// the old one keeps working, the way every other retired console URL
	// here does.
	mux.HandleFunc("GET /data", redirectRetiredDataPage)
	mux.HandleFunc("GET /smartmixes", redirectRetiredSmartMixes)
	mux.HandleFunc("GET /settings", s.pageSettings)
	mux.HandleFunc("GET /diagnostics", s.pageDiagnostics)
	// The bridge's own player (B601): its status, its switch and its DAC.
	mux.HandleFunc("GET /output", s.pageOutput)

	// Orchestrator probes. Registered here, bypassed in
	// isAuthBypassPath, and deliberately body-less — see
	// handlers_probes.go for why there are two of them and why they
	// disclose nothing.
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("GET /readyz", s.readyz)

	// Catch-all 404. Go's ServeMux prefers the most specific pattern, so
	// this fires only when nothing above matched. Registered here rather
	// than at the bottom of the function so it reads next to the other
	// page routes; ordering is irrelevant to matching.
	//
	// One deliberate consequence, verified rather than assumed: a "/"
	// pattern also absorbs the method-mismatch case, so `POST /stats`
	// now renders 404 instead of Go's 405. Nothing in the product issues
	// one — the browser only GETs pages — and the alternative is
	// enumerating every registered pattern here just to tell the two
	// apart. API paths still answer JSON (see notFound), so a client
	// never gets an HTML body it can't parse.
	mux.HandleFunc("/", s.notFound)

	// JSON API.
	mux.HandleFunc("GET /api/stats", s.apiStats)
	// The home-network socket's state (backlog B989): the console's menu
	// line and both doctors read where the console answers from it.
	mux.HandleFunc("GET /api/console", s.apiConsole)
	mux.HandleFunc("GET /api/sources", s.apiSources)
	mux.HandleFunc("GET /api/enrichment", s.apiEnrichment)
	mux.HandleFunc("GET /api/enrichment/misses", s.apiEnrichmentMisses)
	mux.HandleFunc("POST /api/enrichment/retry", s.apiEnrichmentRetry)
	mux.HandleFunc("GET /api/endpoints", s.apiEndpoints)
	mux.HandleFunc("GET /api/events", s.apiEvents)
	mux.HandleFunc("GET /api/updates", s.apiUpdatesGet)
	mux.HandleFunc("POST /api/updates/check", s.managed(config.ManagedControlUpdates, s.apiUpdatesCheck))
	mux.HandleFunc("POST /api/updates/install", s.managed(config.ManagedControlUpdates, s.apiUpdatesInstall))
	mux.HandleFunc("POST /api/updates/rollback", s.managed(config.ManagedControlUpdates, s.apiUpdatesRollback))
	mux.HandleFunc("POST /api/scan", s.apiScan)

	// Upload. The PUT chunk route is the one csrfGuard's octet-stream
	// allowlist covers — see uploadOctetStreamRoutes, which is pinned to
	// exactly this prefix.
	mux.HandleFunc("GET /api/library/space", s.apiLibrarySpace)
	mux.HandleFunc("POST /api/library/trash", s.apiTrashAdd)
	mux.HandleFunc("GET /api/library/trash", s.apiTrashList)
	mux.HandleFunc("POST /api/library/trash/restore", s.apiTrashRestore)
	mux.HandleFunc("DELETE /api/library/trash", s.apiTrashPurge)
	mux.HandleFunc("POST /api/upload/sessions", s.apiUploadCreate)
	mux.HandleFunc("GET /api/upload/sessions", s.apiUploadList)
	mux.HandleFunc("GET /api/upload/sessions/{sid}", s.apiUploadStatus)
	mux.HandleFunc("PUT /api/upload/sessions/{sid}/files/{fid}", s.apiUploadChunk)
	mux.HandleFunc("POST /api/upload/sessions/{sid}/commit", s.apiUploadCommit)
	mux.HandleFunc("DELETE /api/upload/sessions/{sid}", s.apiUploadAbandon)
	mux.HandleFunc("GET /api/roots", s.apiRootsList)
	mux.HandleFunc("POST /api/roots", s.managed(config.ManagedControlRoots, s.apiRootsAdd))
	mux.HandleFunc("DELETE /api/roots", s.managed(config.ManagedControlRoots, s.apiRootsRemove))
	mux.HandleFunc("GET /api/devices", s.apiDevicesList)
	mux.HandleFunc("GET /api/playlists", s.apiPlaylistsList)
	mux.HandleFunc("GET /api/playlists/detail", s.apiPlaylistDetail)
	mux.HandleFunc("GET /api/playlists/export", s.apiPlaylistExport)
	// The undo for DELETE /v1/playlists/{id}, which only ever writes a
	// tombstone. NOT a managed control: this is the operator's own
	// playlist data, not an action a control plane owns.
	mux.HandleFunc("GET /api/playlists/deleted", s.apiDeletedPlaylistsList)
	mux.HandleFunc("POST /api/playlists/{id}/restore", s.apiPlaylistRestore)
	mux.HandleFunc("GET /api/favorites", s.apiFavorites)
	mux.HandleFunc("GET /api/history", s.apiHistorySummary)
	mux.HandleFunc("GET /api/history/events", s.apiHistoryEvents)
	mux.HandleFunc("GET /api/history/export", s.apiHistoryExport)
	// Everything a person made, in one file — the portability answer, where
	// the two lines above are per-type conveniences.
	mux.HandleFunc("GET /api/export", s.apiExport)
	mux.HandleFunc("GET /api/smart-playlists", s.apiSmartPlaylistsList)
	mux.HandleFunc("POST /api/smart-playlists/regenerate", s.apiSmartPlaylistsRegenerate)
	mux.HandleFunc("POST /api/smart-playlists/{slug}/regenerate", s.apiSmartPlaylistRegenerateOne)
	mux.HandleFunc("POST /api/smart-playlists/{slug}/save-as-playlist", s.apiSmartPlaylistSaveAsPlaylist)
	mux.HandleFunc("POST /api/smart-playlists/{slug}/cover", s.apiUploadSmartMixCover)
	mux.HandleFunc("DELETE /api/smart-playlists/{slug}/cover", s.apiDeleteSmartMixCover)
	mux.HandleFunc("POST /api/playlists/{id}/cover", s.apiUploadPlaylistCover)
	mux.HandleFunc("DELETE /api/playlists/{id}/cover", s.apiDeletePlaylistCover)
	mux.HandleFunc("GET /api/tokens", s.apiTokensList)
	mux.HandleFunc("POST /api/tokens", s.apiTokensMint)
	mux.HandleFunc("DELETE /api/tokens/{id}", s.apiTokensRevoke)
	mux.HandleFunc("POST /api/tokens/{id}/rotate", s.apiTokensRotate)
	mux.HandleFunc("PATCH /api/tokens/{id}", s.apiTokensSetLifecycle)
	mux.HandleFunc("GET /api/settings", s.apiSettingsGet)
	mux.HandleFunc("PATCH /api/settings", s.apiSettingsPatch)
	mux.HandleFunc("GET /api/upscale/stats", s.apiUpscaleStats)
	mux.HandleFunc("GET /api/analysis/stats", s.apiAnalysisStats)
	mux.HandleFunc("POST /api/analysis/sweep", s.apiAnalysisSweep)
	// Not managed controls: the operator's own library data, like the
	// playlist restore pair. See handlers_analysis_unreadable.go.
	mux.HandleFunc("GET /api/analysis/unreadable", s.apiUnreadableTracksList)
	mux.HandleFunc("POST /api/analysis/unreadable/retry", s.apiUnreadableTracksRetry)
	mux.HandleFunc("GET /api/jobs", s.apiJobs)
	mux.HandleFunc("GET /api/diagnostics", s.apiDiagnostics)
	mux.HandleFunc("POST /api/database/compact", s.apiDatabaseCompact)
	mux.HandleFunc("GET /api/doctor", s.apiDoctor)
	mux.HandleFunc("GET /api/output/checklist", s.apiOutputChecklist)
	// The Player page's routes (handlers_player_output.go). The three writes
	// (the switch, the OpenHome switch, the DAC) change output.player
	// through the live holder, and each route refuses, before anything is
	// read or written, where the player cannot run: a public bridge, a host
	// that is not Linux, a player block that does not read, a setting the
	// control plane owns. The test tone (B601) writes nothing: it plays
	// through the running player's DAC until its request ends, and no route
	// stops it.
	mux.HandleFunc("GET /api/output/player", s.apiPlayerOutputStatus)
	mux.HandleFunc("GET /api/output/player/dacs", s.apiPlayerOutputDACs)
	mux.HandleFunc("POST /api/output/player/enabled", s.apiPlayerOutputEnabled)
	mux.HandleFunc("POST /api/output/player/openhome", s.apiPlayerOutputOpenHome)
	mux.HandleFunc("POST /api/output/player/dac", s.apiPlayerOutputDAC)
	mux.HandleFunc("POST /api/output/player/tone", s.apiPlayerOutputTone)
	// The player bar's control of the bridge's own player (B634,
	// handlers_player_control.go): operations run one at a time on the
	// server, each with a record a tab reads back, every state ordered by
	// the publisher's revision. They write no config and take no lock of the
	// console's or bridge.yaml's; each refuses where no player is offered.
	mux.HandleFunc("GET /api/output/player/now", s.apiPlayerControlNow)
	mux.HandleFunc("GET /api/output/player/queue", s.apiPlayerControlQueue)
	mux.HandleFunc("GET /api/output/player/operation", s.apiPlayerControlOperation)
	mux.HandleFunc("POST /api/output/player/queue", s.apiPlayerControlReplace)
	mux.HandleFunc("POST /api/output/player/queue/append", s.apiPlayerControlAppend)
	mux.HandleFunc("POST /api/output/player/queue/delete", s.apiPlayerControlDelete)
	mux.HandleFunc("POST /api/output/player/transport", s.apiPlayerControlTransport)
	mux.HandleFunc("POST /api/output/player/switch-out", s.apiPlayerControlSwitchOut)
	// The sign-in to 1-bit Cloud, the plan of a copy there and the copy (backlog
	// B2023, handlers_cloudcopy.go, handlers_cloudcopy_plan.go and
	// handlers_cloudcopy_copy.go): none of them on the home-network socket, which
	// asks for no password.
	mux.HandleFunc("GET /api/cloud-copy/status", s.apiCloudCopyStatus)
	mux.HandleFunc("POST /api/cloud-copy/sign-in", s.apiCloudCopySignIn)
	mux.HandleFunc("POST /api/cloud-copy/sign-out", s.apiCloudCopySignOut)
	mux.HandleFunc("GET /api/cloud-copy/plan", s.apiCloudCopyPlan)
	mux.HandleFunc("POST /api/cloud-copy/plan", s.apiCloudCopyMakePlan)
	mux.HandleFunc("GET /api/cloud-copy/plan/files", s.apiCloudCopyPlanFiles)
	mux.HandleFunc("POST /api/cloud-copy/plan/cancel", s.apiCloudCopyCancelPlan)
	mux.HandleFunc("GET /api/cloud-copy/copy", s.apiCloudCopyCopy)
	mux.HandleFunc("GET /api/cloud-copy/copy/files", s.apiCloudCopyCopyFiles)
	mux.HandleFunc("POST /api/cloud-copy/copy", s.apiCloudCopyStart)
	mux.HandleFunc("POST /api/cloud-copy/copy/pause", s.apiCloudCopyPause)
	mux.HandleFunc("POST /api/cloud-copy/copy/resume", s.apiCloudCopyResume)
	mux.HandleFunc("POST /api/cloud-copy/copy/cancel", s.apiCloudCopyCancel)
	// Log export. All GET: reads, not mutations, so csrfGuard passes them
	// through as it does every other read on this listener. The exports are
	// downloads rather than JSON a cross-origin page could read back.
	mux.HandleFunc("GET /api/logs/status", s.apiLogStatus)
	mux.HandleFunc("GET /api/logs/export", s.apiLogExport)
	mux.HandleFunc("GET /api/logs/bundle", s.apiLogBundle)
	mux.HandleFunc("POST /api/fingerprint/sweep", s.apiFingerprintSweep)
	mux.HandleFunc("POST /api/upscale/auto-optimize/sweep", s.apiAutoOptimizeSweep)
	mux.HandleFunc("GET /api/duplicates/summary", s.apiDuplicatesSummary)
	mux.HandleFunc("GET /api/duplicates/groups", s.apiDuplicatesGroups)
	mux.HandleFunc("POST /api/duplicates/sweep", s.apiDuplicatesSweep)
	mux.HandleFunc("GET /api/library/browse", s.apiLibraryBrowse)

	// --- Web player read surface (internal/admin/handlers_player.go).
	// Every one of these is a slice of ONE cached catalog snapshot, so
	// two panels on a screen can't disagree about the library.
	mux.HandleFunc("GET /api/player/albums", s.apiPlayerAlbums)
	mux.HandleFunc("GET /api/player/albums/{id}", s.apiPlayerAlbumDetail)
	mux.HandleFunc("GET /api/player/artists", s.apiPlayerArtists)
	mux.HandleFunc("GET /api/player/artists/{id}", s.apiPlayerArtistDetail)
	mux.HandleFunc("GET /api/player/genres", s.apiPlayerGenres)
	mux.HandleFunc("GET /api/player/composers", s.apiPlayerComposers)
	mux.HandleFunc("GET /api/player/stats", s.apiPlayerStats)
	mux.HandleFunc("GET /api/player/sources", s.apiPlayerSources)
	// Playlists and smart mixes for the player. Separate from the
	// operator-facing /api/playlists and /api/smart-playlists, which are
	// summaries-only by design: these carry cover refs and hydrate their
	// tracks through the album path so they are actually playable.
	mux.HandleFunc("GET /api/player/playlists", s.apiPlayerPlaylists)
	mux.HandleFunc("GET /api/player/playlists/{id}", s.apiPlayerPlaylistDetail)
	// What the player's pages save (handlers_player_songs.go): a request
	// says what to add or to change and the store works on what it holds,
	// so no page ever sends a list back. A demo bridge takes none of the
	// three. The names have a route of their own, not one below playlists/,
	// where {id} may be any word.
	mux.HandleFunc("GET /api/player/playlist-names", s.apiPlayerPlaylistNames)
	mux.HandleFunc("POST /api/player/playlists", s.notInDemo(s.apiPlayerPlaylistCreate))
	mux.HandleFunc("POST /api/player/playlists/{id}/tracks", s.notInDemo(s.apiPlayerPlaylistAdd))
	mux.HandleFunc("POST /api/player/favorites", s.notInDemo(s.apiPlayerFavoriteSet))
	mux.HandleFunc("GET /api/player/mixes", s.apiPlayerMixes)
	mux.HandleFunc("GET /api/player/mixes/{slug}", s.apiPlayerMixDetail)
	// Favorites for the player. Separate from the operator-facing
	// /api/favorites, which serves the stored backup document verbatim:
	// this one joins it against the catalog so hearted albums are
	// albums and hearted tracks are playable.
	mux.HandleFunc("GET /api/player/favorites", s.apiPlayerFavorites)
	mux.HandleFunc("GET /api/library/collection-cover/{scope}/{key}", s.apiPlayerCollectionCover)
	mux.HandleFunc("GET /api/player/search", s.apiPlayerSearch)
	// Byte routes. No separate HEAD registration is needed — Go's
	// ServeMux matches a HEAD request against a GET pattern, verified
	// empirically rather than assumed. The handlers still check the
	// method, because that check is what rejects everything else.
	// (<audio> probes with HEAD before it streams, so this path is
	// load-bearing even though it needs no extra route.)
	mux.HandleFunc("GET /api/player/audio", s.markErrorCodes(s.apiPlayerAudio))
	mux.HandleFunc("GET /api/player/download", s.markErrorCodes(s.apiPlayerDownload))

	mux.HandleFunc("GET /api/library/browse-projection", s.apiLibraryBrowseProjection)
	mux.HandleFunc("GET /api/library/search", s.apiLibrarySearch)
	// Inspector metadata layer (handlers_library_meta.go): tile
	// artwork/booklet refs, About-card detail, folder-scoped retry,
	// and the loopback byte routes serving the enrichment caches.
	mux.HandleFunc("GET /api/library/enrichment", s.apiLibraryEnrichmentRefs)
	mux.HandleFunc("GET /api/library/enrichment/detail", s.apiLibraryEnrichmentDetail)
	mux.HandleFunc("POST /api/library/enrichment/retry", s.apiLibraryEnrichmentRetryScoped)
	mux.HandleFunc("GET /api/library/artwork/{mbid}", s.apiLibraryArtwork)
	mux.HandleFunc("GET /api/library/artist-image/{mbid}", s.apiLibraryArtistImage)
	mux.HandleFunc("GET /api/library/booklet/{mbid}", s.apiLibraryBooklet)
	mux.HandleFunc("POST /api/upscale/batch", s.apiUpscaleBatchSubmit)
	mux.HandleFunc("POST /api/upscale/failures/retry", s.apiVariantFailureRetry)
	mux.HandleFunc("GET /api/upscale/batches", s.apiUpscaleBatchList)
	mux.HandleFunc("DELETE /api/upscale/batches/{id}", s.apiUpscaleBatchCancel)
	mux.HandleFunc("DELETE /api/upscale/variants", s.apiUpscaleVariantsDelete)
	mux.HandleFunc("GET /api/upscale/target", s.apiUpscaleTargetGet)
	mux.HandleFunc("PATCH /api/upscale/target", s.apiUpscaleTargetPatch)
	mux.HandleFunc("GET /api/upscale/variants-dir", s.apiVariantsDirGet)
	mux.HandleFunc("POST /api/upscale/variants-dir", s.managed(config.ManagedControlVariantsDir, s.apiVariantsDirPatch))
	mux.HandleFunc("GET /api/upnp/servers", s.apiUPnPServers)
	mux.HandleFunc("GET /api/upnp/discovered", s.apiUPnPDiscovered)
	mux.HandleFunc("POST /api/upnp/servers", s.apiUPnPServerAdd)
	// UDN identity rides on the QUERY STRING, NOT a path segment. The
	// adapter accepts UDN OR ManualDescriptionURL as identity (the
	// fallback for SSDP-unreachable servers), and a manual URL like
	// `http://192.168.0.62:8200/rootDesc.xml` would never match a
	// single-segment `{udn}` wildcard — Go's net/http multiplexer
	// unescapes `%2F` to `/` and path-cleans before matching, so the
	// encoded URL splits into multiple segments. Query strings bypass
	// the cleaning entirely. Per Gemini HIGH on PR #357 round-2.
	mux.HandleFunc("DELETE /api/upnp/servers", s.apiUPnPServerRemove)
	mux.HandleFunc("PATCH /api/upnp/servers", s.apiUPnPServerUpdate)
	mux.HandleFunc("POST /api/upnp/rescan", s.apiUPnPRescan)
	mux.HandleFunc("GET /api/upnp/walk", s.apiUPnPWalk)
	mux.HandleFunc("POST /api/restart", s.managed(config.ManagedControlRestart, s.apiRestart))
	mux.HandleFunc("GET /api/pair-qr", s.apiPairQR)
	mux.HandleFunc("GET /api/backups", s.apiBackupsList)
	mux.HandleFunc("POST /api/backups", s.managed(config.ManagedControlBackups, s.apiBackupsCreate))
	mux.HandleFunc("GET /api/cert", s.apiCertInfo)
	mux.HandleFunc("GET /api/tailscale/status", s.apiTailscaleStatus)
	mux.HandleFunc("POST /api/tailscale/refresh-cert", s.apiTailscaleRefreshCert)
	mux.HandleFunc("GET /api/autocert/status", s.apiAutocertStatus)
	mux.HandleFunc("GET /api/pairing", s.apiPairingList)
	mux.HandleFunc("POST /api/pairing/{id}/approve", s.apiPairingApprove)
	mux.HandleFunc("POST /api/pairing/{id}/decline", s.apiPairingDecline)

	// Prometheus exposition: a console route like any other. In loopback
	// mode the boundary admits this host and nothing else; in public mode
	// the session middleware wants a signed-in session, and answers
	// without one only a scrape metrics.allowCidrs vouches for
	// (metricsScrapeVouched, backlog B171). The CSRF guard is a no-op for
	// GET, so the bare promhttp handler passes through safely.
	mux.Handle("GET "+metricsPath, promhttp.Handler())

	// Static. The embed keeps files at "static/app.css", not "app.css",
	// so we serve the fs directly — the request path already matches.
	mux.Handle("GET /static/", staticAssetHandler())

	// Login routes. Registered on the same mux as the other pages —
	// the sessionMiddleware's bypass list keeps /login reachable
	// without a session.
	mux.HandleFunc("GET /login", s.pageLogin)
	mux.HandleFunc("GET /login/ticket", s.pageLoginTicket)
	mux.HandleFunc("POST /login/ticket", s.apiRedeemLoginTicket)
	mux.HandleFunc("POST /login", s.apiLogin)
	mux.HandleFunc("POST /logout", s.apiLogout)
	// Behind the session gate, as every /api route is: the caller's
	// session is the one it keeps.
	mux.HandleFunc("POST /api/console-sessions/sign-out-others", s.apiSignOutOtherSessions)

	// Layer order (outer → inner):
	//   1. boundaryMiddleware — applies loopbackOnly in loopback
	//      mode, and the home-network socket's own source and Host
	//      rules on a request that arrived there (lanOnly, backlog
	//      B989); passthrough in public mode (the listener is
	//      already exposed beyond loopback by design).
	//   2. csrfGuard — Content-Type strict + Origin allowlist on
	//      body-bearing mutations. Defends against drive-by
	//      cross-origin browser POSTs.
	//   3. sessionMiddleware — public-mode only: requires a valid
	//      bridge_admin_session cookie. Loopback-mode passthrough.
	//      Bypass list covers /login, /static/*, /favicon*.
	//   4. mux — the actual handlers.
	//
	// The two layers defend different threats: boundary protects
	// the network surface; sessionMiddleware authenticates the
	// operator. csrfGuard sits between them so login POSTs get the
	// strict Content-Type + Origin check before reaching the
	// session-aware handler.
	return s.boundaryMiddleware(s.csrfGuard(s.sessionMiddleware(mux)))
}

// eligibilityOpts is the DSD-render capability every eligibility SQL
// mirror takes, read LIVE from Deps.DSDRenderCaps so the coverage bars,
// the projection endpoint and the sweep answer from one verdict. Absent
// caps fold to the zero value, under which every number is byte-identical
// to pre-v43.
func (s *Server) eligibilityOpts() manifest.EligibilityOpts {
	if s.deps.DSDRenderCaps == nil {
		return manifest.EligibilityOpts{}
	}
	active, dst := s.deps.DSDRenderCaps()
	return manifest.EligibilityOpts{DSDRender: active, DST: active && dst}
}

// scanCtx returns the parent context for admin-triggered scans.

func (s *Server) scanCtx() context.Context {
	if s.deps.ScanCtx != nil {
		return s.deps.ScanCtx
	}
	return context.Background()
}

// spawnBackgroundScan fires a scanner goroutine that survives the
// handler's request lifecycle. Used by `apiRootsAdd` / `apiRootsRemove`
// for both happy-path rescans and Save-failure compensating scans.
//
// The `contextcheck` linter requires the context to be captured
// outside the goroutine (not via a method call inside the closure),
// so we resolve `scanCtx()` up front and pass it through. Errors are
// logged (not returned) because the caller has already written the
// HTTP response; any failure here is operator-facing only, and cancels
// from a shutting-down `ScanCtx` are suppressed to keep logs quiet
// during normal teardown. Labelled so the log line identifies which
// handler path produced the error.
//
// `apiScan` calls this directly. All admin-initiated scans MUST
// route through this helper — don't reintroduce a raw `go func()`.
func (s *Server) spawnBackgroundScan(label string) {
	ctx := s.scanCtx()
	s.bgScans.Add(1)
	go func() {
		defer s.bgScans.Done()
		if _, err := s.deps.Scanner.Scan(ctx); err != nil && !errors.Is(err, ctx.Err()) && !errors.Is(err, context.Canceled) {
			logger.Error("background scan failed", "label", label, "err", err)
		}
	}()
}

// Serve binds to deps.Cfg.AdminAddress and blocks until ctx is done.
// Returns on listener error or after graceful shutdown. Intended for
// serveCmd; tests should use Handler + httptest.
func (s *Server) Serve(ctx context.Context) error {
	cfg := s.deps.CfgHolder.Load()
	addr := cfg.AdminAddress
	if addr == "" {
		addr = config.DefaultAdminAddress
	}
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		// Every way out of serve retires the home-network socket first, and
		// ServeListener, whose shutdown would, never runs (backlog B989).
		s.AbortConsoleLAN()
		return fmt.Errorf("admin listen %s: %w", addr, err)
	}
	return s.ServeListener(ctx, lis)
}

// ServeConsole opens plan's home-network socket, where OpenConsoleLAN has
// not opened one already, and serves the console on lis and on that
// socket until ctx is done (ServeListener). A nil plan is no posture.
func (s *Server) ServeConsole(ctx context.Context, lis net.Listener, plan *ConsoleLANPlan) error {
	if plan != nil && s.consoleLAN == nil {
		s.OpenConsoleLAN(ctx, plan)
	}
	return s.ServeListener(ctx, lis)
}

// ServeListener serves the console on lis, which the caller already
// bound, and blocks until ctx is done. Serve is the production path and
// listens itself. cmd/bridge's boot tests bind the port first and hand
// the listener over, so nothing can take it between the choice and the
// bind (backlog B313). Where OpenConsoleLAN opened a home-network socket,
// its loop runs from here, and the shutdown stops and joins it, retires
// the socket and shuts the loopback socket down, all within one window
// (backlog B989).
func (s *Server) ServeListener(ctx context.Context, lis net.Listener) error {
	s.boundAdminAddr = lis.Addr().String()
	if c := s.consoleLAN; c != nil {
		c.startLoop(ctx)
	}
	// Public-mode direct-TLS path (PR 3): wrap the TCP listener
	// in tls.NewListener using the cmd-side certManager's
	// AdminTLSConfig. Same SNI switcher serves the public API,
	// so the admin console gets the LE cert for the operator's
	// domain SNI and the self-signed cert for direct-IP /
	// unknown SNI. cmd-side wiring sets TLSConfig to nil for
	// loopback mode and for public mode with
	// AdminTLSTerminatedByProxy=true.
	//
	// The TLS branch also takes the handshakelog pair, on the RAW listener:
	// the CLI's own liveness probes of this port (probeAdminRunning on
	// every launcher repaint, waitForListen after a restart) connect and
	// close before any ClientHello, and each would otherwise log a
	// handshake failure. Plain HTTP has no handshake to fail, but net/http's
	// other lines name a client too (a handler's recovered panic, "http:
	// panic serving <addr>"), so its ErrorLog is handshakelog's as well,
	// never nil, the net/http default (B604's second round).
	scheme := "http"
	errorLog := handshakelog.ErrorLog()
	if s.deps.TLSConfig != nil {
		lis, errorLog = handshakelog.Wrap(lis)
		lis = tls.NewListener(lis, s.deps.TLSConfig)
		scheme = "https"
	}
	srv := &http.Server{
		Handler:  s.Handler(),
		ErrorLog: errorLog,
		// BaseContext derives every request's r.Context() from the
		// parent shutdown context. Long-lived endpoints (the SSE
		// stream at /api/events in particular) select on
		// r.Context().Done() to bail at shutdown — without
		// BaseContext, http.Server.Shutdown waits for the connection
		// to idle out, which an SSE handler never does, blocking the
		// 5 s grace window. Per-request handlers that already use
		// r.Context() (e.g. apiUpdatesCheck's GitHub poll) inherit
		// the same cancellation.
		BaseContext: func(_ net.Listener) context.Context { return ctx },
		// Slowloris-class defense. This socket binds loopback by
		// config validation (the home-network socket, where its
		// operator opened one, takes the same settings), but a
		// misbehaving client (or a buggy admin script) trickling
		// bytes 1/sec could otherwise tie up an FD indefinitely. Pre-fix only
		// `ReadHeaderTimeout` was set; adding `ReadTimeout` and
		// `IdleTimeout` closes the request-side gap (PR #75).
		//
		// `WriteTimeout` is deliberately left UNSET (zero) — the
		// admin handler exposes long-running synchronous endpoints
		// like `/api/updates/install` (binary download + swap) and
		// `/api/backups` (tarball snapshot) that legitimately take
		// minutes on large libraries. A 60s WriteTimeout would
		// tear the response connection mid-flight and leave the
		// operator's UI stuck on "loading" while the server-side
		// operation continues in the background. qodo bot review
		// on PR #75 caught this. The Slowloris-class write
		// trickle is not a meaningful threat on a loopback admin
		// listener — IdleTimeout reaps the kept-alive socket pool
		// which is the realistic FD-exhaustion vector. SSE clients
		// stay on a single long-lived request so neither ReadTimeout
		// nor IdleTimeout applies mid-stream.
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(lis) }()
	logger.Info("console listening", "url", fmt.Sprintf("%s://%s/", scheme, lis.Addr()))
	select {
	case <-ctx.Done():
		// One window for the whole shutdown (backlog B989, I7): the
		// home-network socket's loop is stopped and joined, its socket
		// retired and the loopback socket shut down, all by one deadline,
		// so a retirement under way at the stop takes no window of its own.
		deadline := time.Now().Add(s.shutdownWindow())
		if c := s.consoleLAN; c != nil {
			c.stopAndRetire(deadline)
		}
		shutCtx, cancel := context.WithDeadline(context.Background(), deadline)
		defer cancel()
		shutErr := srv.Shutdown(shutCtx)
		// Wait for any spawnBackgroundScan goroutine to finish before
		// returning — capped at the same 5s grace via shutCtx so a
		// stuck scanner can't wedge process exit indefinitely.
		// `s.deps.ScanCtx` is the scanner's cancellation source; the
		// outer process already cancels it during shutdown, so a
		// healthy scan honours the cancel and drains promptly.
		// The background catalog refresher joins this drain: it STREAMS
		// the store, so letting it outlive Store.Close is the same
		// reader-after-close class the scan wait exists for. So do the
		// folder browser's refreshes, whose wait comes first because it
		// also lets no more of them start.
		drained := make(chan struct{})
		go func() {
			s.WaitForFolderAnswers()
			s.bgScans.Wait()
			s.WaitForCatalogRefresh()
			s.WaitForBackupJobs()
			close(drained)
		}()
		select {
		case <-drained:
		case <-shutCtx.Done():
		}
		return shutErr
	case err := <-errCh:
		// The loopback socket's failure stops serve (adminErr); the
		// home-network socket is closed on that way out, by the same
		// one window.
		s.AbortConsoleLAN()
		// errors.Is, not ==: net/http returns ErrServerClosed unwrapped today,
		// so this is behaviour-identical now — but a wrapped one would read as
		// a real listener failure and turn a clean shutdown into an error
		// return. Matches how cmd/bridge and internal/dlna already test for it.
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}

// consoleShutdownWindow is the console's one shutdown window: the API's rule
// for its LAN and tailnet servers (CLAUDE.md, the dual-stack bullet).
const consoleShutdownWindow = 5 * time.Second

// shutdownWindow is consoleShutdownWindow, or the plan's own where a test
// gave one.
func (s *Server) shutdownWindow() time.Duration {
	if c := s.consoleLAN; c != nil && c.plan.ShutdownWindow > 0 {
		return c.plan.ShutdownWindow
	}
	return consoleShutdownWindow
}

// csrfGuard rejects drive-by cross-origin POSTs from a page running
// in the user's browser. Loopback binding alone doesn't defend
// against this threat — a malicious page at attacker.com runs in
// the same user-agent that has loopback access, so the OS-level
// allow-list is irrelevant.
//
// Two layered checks:
//
//  1. **Strict Content-Type on body-bearing mutations** (primary
//     defense). For POST/PATCH/PUT/DELETE with a body, Content-Type
//     must start with `application/json`. text/plain,
//     application/x-www-form-urlencoded, and multipart/form-data are
//     rejected with 415. Browsers MUST do a CORS preflight OPTIONS
//     for cross-origin application/json — and the admin mux doesn't
//     register OPTIONS handlers for /api/*, so the preflight fails
//     and the real request never fires. Bodyless mutating POSTs
//     (e.g. /api/scan, /api/restart) pass without a Content-Type
//     check because there's no JSON body to abuse — handlers that
//     DO read a body return 400 on empty input via the JSON
//     decoder's natural error path.
//
//  2. **Origin allowlist (reject-if-mismatched, not reject-if-
//     missing)**. When the Origin header is present, it must match
//     the configured AdminAddress host:port — and a literal "null"
//     (what a browser sends from an opaque origin, e.g. a form POST
//     from a `no-referrer` page) is PRESENT and MISMATCHED, so
//     originMatchesAdmin refuses it; the 2026-09-12 login-link
//     report was exactly that. When absent, allow — Firefox/Safari
//     sometimes omit Origin entirely for loopback navigations, and
//     failing closed locks legitimate operators out. Referer is
//     intentionally not consulted (same flakiness, no marginal
//     benefit beyond a strict Content-Type).
//
// GET / HEAD pass through unconditionally — no body to parse, no
// state mutation. OPTIONS (which we don't handle) returns 405 from
// the mux as today.
func (s *Server) csrfGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return
		}

		// Body-bearing mutating request? Require application/json.
		// Empty-body requests pass without Content-Type since there's
		// no decode surface to attack. net/http strips the
		// Transfer-Encoding header during request parsing and surfaces
		// chunked transfers via `r.TransferEncoding` and ContentLength
		// = -1, so a header-based "is the body chunked" check would be
		// dead code (CodeRabbit Major on PR #76). ContentLength != 0
		// catches both the known-length (>0) and chunked (-1) cases;
		// only ContentLength == 0 is the no-body case we want to
		// allow through.
		hasBody := r.ContentLength != 0 || len(r.TransferEncoding) > 0
		if hasBody {
			ct := r.Header.Get("Content-Type")
			// Strip parameters: "application/json; charset=utf-8"
			// → "application/json". Compare case-insensitively per
			// RFC 7231 §3.1.1.1 — "Application/JSON" is valid.
			if i := strings.Index(ct, ";"); i >= 0 {
				ct = ct[:i]
			}
			ct = strings.TrimSpace(strings.ToLower(ct))
			// application/octet-stream is permitted on the upload
			// chunk routes only. That relaxation keeps the property
			// this check exists for: octet-stream is not a CORS
			// simple content type and PUT is not a simple method, so
			// such a request is preflight-forced and the bridge
			// answers no preflight. multipart/form-data IS simple and
			// therefore stays refused everywhere, upload routes
			// included — see uploadOctetStreamRoutes.
			okCT := ct == "application/json" ||
				(ct == "application/octet-stream" && allowsOctetStreamBody(r.Method, r.URL.Path))
			if !okCT {
				http.Error(w, "admin refused: Content-Type must be application/json", http.StatusUnsupportedMediaType)
				return
			}
		}

		// Origin header check, when present. The loopback socket binds
		// to deps.Cfg.AdminAddress — a same-origin request from the
		// admin UI carries Origin: http://127.0.0.1:7789 (or
		// whatever the configured host:port resolves to in the
		// browser), and the home-network socket's its own authority
		// (originMatches, backlog B989). A cross-origin POST from
		// attacker.com would carry Origin: https://attacker.com.
		if origin := r.Header.Get("Origin"); origin != "" {
			if !s.originMatches(r, origin) {
				s.writeCrossOriginRefusal(w, r)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// errCodeCrossOrigin is the stable admin-API error code for an Origin
// the csrfGuard (and the long-lived GET Origin gate) refuse. The
// console's errorFromResponse reads it as e.code; never match the
// message text instead.
const errCodeCrossOrigin = "cross_origin"

// writeCrossOriginRefusal answers a mismatched Origin with the typed
// JSON envelope every other admin refusal uses. The allowlist itself is
// unchanged: a loopback Origin on another port stays refused (B193 /
// B471). In loopback mode the message names the admin listener's host
// and port — taken from the server, never the page URL — so an operator
// who forwarded the console onto a different local port sees what to
// change instead of a bare "403 Forbidden". An IPv6-bound listener
// yields `[::1]` in both the open-at URL and the `ssh -L` destination;
// an empty or unspecified host falls back to `127.0.0.1`. On the
// home-network socket the message names that socket's own URL and gives
// no tunnel advice, since the visitor is on the network already; on the
// loopback socket, while the home-network socket listens, one sentence
// more says where (backlog B989).
func (s *Server) writeCrossOriginRefusal(w http.ResponseWriter, r *http.Request) {
	msg := "admin refused: cross-origin request"
	if d := descOf(r); d.kind == socketLAN {
		if d.policy != nil {
			msg += ". This console must be opened at " + lanURL(d.policy) + "."
		}
		writeError(w, http.StatusForbidden, errCodeCrossOrigin, msg)
		return
	}
	cfg := s.deps.CfgHolder.Load()
	if cfg == nil || !cfg.IsPublic() {
		if host, port := s.adminListenHostPort(); port != "" {
			hintHost := adminHintHost(host)
			msg = fmt.Sprintf(
				"%s. This console must be opened at http://%s:%s. An SSH tunnel has to keep that port on both ends, for example ssh -L %s:%s:%s …",
				msg, hintHost, port, port, hintHost, port,
			)
		}
		if st := s.ConsoleLAN(); st.State == ConsoleLANListening && st.URL != "" {
			msg += " It also answers on your home network at " + st.URL + "."
		}
	}
	writeError(w, http.StatusForbidden, errCodeCrossOrigin, msg)
}

// adminListenHostPort returns the host and port halves of the address
// the admin listener is bound to (or configured for), used by the
// cross-origin refusal hint. Both empty when the address cannot be split.
func (s *Server) adminListenHostPort() (host, port string) {
	adminAddr := s.boundAdminAddr
	if adminAddr == "" {
		cfg := s.deps.CfgHolder.Load()
		if cfg == nil {
			return "", ""
		}
		adminAddr = cfg.AdminAddress
		if adminAddr == "" {
			adminAddr = config.DefaultAdminAddress
		}
	}
	host, port, err := net.SplitHostPort(adminAddr)
	if err != nil {
		return "", ""
	}
	return host, port
}

// adminHintHost formats the admin listen host for the cross-origin
// refusal's open-at URL and `ssh -L` destination. IPv6 literals are
// bracketed; an empty or unspecified address falls back to 127.0.0.1;
// localhost and IPv4 loopback stay as written.
func adminHintHost(host string) string {
	if host == "" {
		return "127.0.0.1"
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsUnspecified() {
			return "127.0.0.1"
		}
		if ip.To4() == nil {
			return "[" + host + "]"
		}
	}
	return host
}

// originMatchesAdmin compares an Origin header against the admin
// listener's allowed origin set. Three branches by deployment
// posture:
//
//  1. **Loopback mode** (historical): the admin listener binds
//     a loopback address and the browser carries
//     Origin: http://127.0.0.1:7789 (or http://localhost:7789).
//     Both sides must resolve to the same loopback listener.
//
//  2. **Public mode + direct TLS** (bridge terminates TLS itself
//     against the operator's domain): allowlist is the operator's
//     domain + admin listen port.
//
//  3. **Public mode + reverse proxy** (Caddy / nginx terminates
//     TLS, bridge serves plain HTTP on a private interface):
//     allowlist is the operator's domain, HOST-MATCH ONLY (no
//     port check). The bridge can't know which public port the
//     operator chose on their proxy — the browser's
//     Origin: https://bridge.example.com may resolve to :443 or
//     :8443 depending on the reverse-proxy config.  The session
//     cookie's SameSite=Strict + Secure attributes are the
//     load-bearing defense against rogue cross-origin browsers;
//     the host match is the additional pin.
//
// Empty Autocert.Domain in public mode falls back to the
// listener-bound address (test wiring). SNI normalization on the
// host comparison: case-insensitive + trailing-dot tolerant
// (mirrors the TLS-side normalization in PR 3).
func (s *Server) originMatchesAdmin(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		// Malformed or "null" Origin — refuse rather than guess.
		return false
	}
	// Use url.URL.Hostname() / Port() instead of net.SplitHostPort on
	// u.Host: those methods strip IPv6 brackets and handle the
	// no-port case in one step. SplitHostPort would surface IPv6
	// addresses like `[::1]:7789` as host="" + error on the no-port
	// variant, breaking origin like `http://[::1]:7789` (Gemini Major
	// on PR #76).
	originHost := u.Hostname()
	originPort := u.Port()
	if originPort == "" {
		// Default-port inference for origin scheme (port-elided
		// origin → "http://localhost"). Only http/https are
		// reasonable.
		switch strings.ToLower(u.Scheme) {
		case "https":
			originPort = "443"
		case "http":
			originPort = "80"
		default:
			return false
		}
	}
	cfg := s.deps.CfgHolder.Load()
	if cfg != nil && cfg.IsPublic() {
		return s.originMatchesPublicMode(originHost, originPort, cfg)
	}
	return s.originMatchesLoopbackMode(originHost, originPort)
}

// originMatchesLoopbackMode is the historical Origin allowlist:
// host:port match against the admin listener with loopback-name
// equivalence.
func (s *Server) originMatchesLoopbackMode(originHost, originPort string) bool {
	adminAddr := s.boundAdminAddr
	if adminAddr == "" {
		cfg := s.deps.CfgHolder.Load()
		adminAddr = cfg.AdminAddress
		if adminAddr == "" {
			adminAddr = config.DefaultAdminAddress
		}
	}
	adminHost, adminPort, err := net.SplitHostPort(adminAddr)
	if err != nil {
		// Misconfigured listener — treat as block to surface the
		// regression rather than silently accept.
		return false
	}
	if originPort != adminPort {
		return false
	}
	// Treat 127.0.0.1, ::1, and localhost as equivalent — they all
	// resolve to the same loopback listener.
	return loopbackHostname(originHost) && loopbackHostname(adminHost)
}

// originMatchesPublicMode is the public-mode allowlist. Falls back
// to the listener address when Autocert.Domain is unset (test
// wiring); enforces host equality only behind a reverse proxy
// (operator's public port is opaque to the bridge).
func (s *Server) originMatchesPublicMode(originHost, originPort string, cfg *config.Config) bool {
	expectedHost := strings.TrimSuffix(strings.ToLower(cfg.Autocert.Domain), ".")
	if expectedHost == "" {
		// No domain configured — fall back to listener address
		// (test wiring; production should always set Autocert.Domain
		// in public mode).
		adminAddr := s.boundAdminAddr
		if adminAddr == "" {
			adminAddr = cfg.AdminAddress
		}
		h, _, err := net.SplitHostPort(adminAddr)
		if err != nil {
			return false
		}
		expectedHost = strings.ToLower(h)
	}
	originHostNorm := strings.TrimSuffix(strings.ToLower(originHost), ".")
	if originHostNorm != expectedHost {
		return false
	}
	if cfg.Deployment.AdminTLSTerminatedByProxy {
		// Operator's reverse proxy chooses the public port;
		// SameSite=Strict + Secure cookies are the load-bearing
		// defense, host match is the pin.
		return true
	}
	// Direct-TLS path: enforce the admin listener port.
	adminAddr := s.boundAdminAddr
	if adminAddr == "" {
		adminAddr = cfg.AdminAddress
	}
	_, adminPort, err := net.SplitHostPort(adminAddr)
	if err != nil {
		return false
	}
	return originPort == adminPort
}

// loopbackHostname returns true if h is one of the conventional
// loopback names/literals. Used by the Origin allowlist so a
// browser that resolved http://localhost:7789 doesn't get rejected
// against an AdminAddress of 127.0.0.1:7789.
func loopbackHostname(h string) bool {
	// Trim the FQDN root dot as well as case-folding: "localhost." is a
	// fully-qualified spelling of localhost that browsers accept and send
	// verbatim in an Origin header, so without this an operator reaching
	// the console at http://localhost.:7789 fails Origin validation.
	// originMatchesPublicMode already normalises the trailing dot; this is
	// the loopback-side twin.
	h = strings.TrimSuffix(strings.ToLower(h), ".")
	if h == "localhost" {
		return true
	}
	// Accept either a bare IP literal or a bracketed IPv6 form
	// ("[::1]"). url.URL.Hostname() already strips brackets, but
	// callers in tests / older callers may pass a raw host string
	// from net.SplitHostPort. Trimming both bracket bytes is safe
	// — they're not valid IP-literal characters (Gemini Minor on
	// PR #76).
	if ip := net.ParseIP(strings.Trim(h, "[]")); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

// loopbackOnly is a belt-and-braces middleware that refuses non-loopback
// RemoteAddr connections on the loopback socket even if its listener was
// misconfigured. The primary defense is the loopback-only bind enforced by
// config validation; this catches regressions where that binding drifts.
// The one way the console answers beyond loopback in loopback mode is the
// home-network socket its operator opened (adminLANAddress, backlog B989),
// whose requests carry that socket's description and meet lanOnly in this
// middleware's place, never this one relaxed.
func loopbackOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			http.Error(w, errMsgBadRemoteAddr, http.StatusForbidden)
			return
		}
		ip := net.ParseIP(host)
		if ip == nil || !ip.IsLoopback() {
			http.Error(w, "admin refused: non-loopback remote", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// loopbackHostOnly refuses, with 421 Misdirected Request, a request whose
// Host names anything but this machine's loopback (backlog B170). It sits
// inside loopbackOnly in loopback mode and nowhere in public mode, whose
// session and autocert-domain rules are its own.
//
// The source address cannot answer this question. A page the operator's
// browser loads from a name its author controls can re-point that name at
// 127.0.0.1 (DNS rebinding): the browser then sends the page's requests to
// the console, from 127.0.0.1, and hands the page the answers, because to
// the browser they are the page's own origin. A GET of that kind carries no
// Origin, so csrfGuard, which reads only the Origin, lets every read
// through. The name is what gives it away: the browser sends it in Host,
// and nothing the page can do changes that.
//
// A loopback name or literal is accepted with any port, or none: an
// `ssh -L 17789:127.0.0.1:7789` tunnel sends `Host: localhost:17789`. That
// covers every adminAddress loopback mode takes (config's
// validateLoopbackAddress admits a loopback literal or "localhost" and
// nothing else), so the configured host always passes. An EMPTY Host is let
// through: every browser sends one, and only an HTTP/1.0 client can omit
// it.
func (s *Server) loopbackHostOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !hostIsLoopback(r.Host) {
			s.noteForeignHostOn(socketLoopback, r.Host)
			http.Error(w, errMsgForeignHost, http.StatusMisdirectedRequest)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// hostIsLoopback reports whether a Host header value (host, host:port,
// [v6]:port) names this machine's loopback, by loopbackHostname, the rule
// the Origin allowlist compares with. The host is read by url.URL's own
// Hostname, which drops the port and an IPv6 literal's brackets.
func hostIsLoopback(hostport string) bool {
	if hostport == "" {
		return true
	}
	return loopbackHostname((&url.URL{Host: hostport}).Hostname())
}

// foreignHostSeenCap bounds noteForeignHost's set. An operator's own
// misconfigured proxy sends one name; a page that rebinds sends one per
// domain it owns. Past this, silence is the right failure for a
// diagnostic.
const foreignHostSeenCap = 16

// maxLoggedHostLen cuts a refused Host before it reaches the journal: the
// value is the requester's to choose.
const maxLoggedHostLen = 100

// noteForeignHost logs a Host loopbackHostOnly refused, once per name. The
// line is how an operator whose reverse proxy forwards the browser's name
// learns what the 421 is about, and the record of a page that tried to
// reach the console under another name.
func (s *Server) noteForeignHost(hostport string) { s.noteForeignHostOn(socketLoopback, hostport) }

// noteForeignHostOn is noteForeignHost for the socket kind the request
// arrived on: each kind keeps a set of its own, each bounded at
// foreignHostSeenCap, so the home-network socket's refusals cannot use up
// loopback's, and its line's hint names its own authority (backlog B989).
func (s *Server) noteForeignHostOn(kind socketKind, hostport string) {
	name := (&url.URL{Host: hostport}).Hostname()
	if name == "" {
		name = hostport
	}
	if len(name) > maxLoggedHostLen {
		name = strings.ToValidUTF8(name[:maxLoggedHostLen], "")
	}
	s.foreignHostMu.Lock()
	set := &s.foreignHostSeen
	if kind == socketLAN {
		set = &s.foreignHostSeenLAN
	}
	if *set == nil {
		*set = make(map[string]struct{})
	}
	_, seen := (*set)[name]
	full := len(*set) >= foreignHostSeenCap
	if !seen && !full {
		(*set)[name] = struct{}{}
	}
	s.foreignHostMu.Unlock()
	if seen || full {
		return
	}
	hint := "the loopback console answers only to localhost or a loopback address; " +
		"a reverse proxy in front of it must send Host: 127.0.0.1"
	if kind == socketLAN {
		hint = "the home-network console answers only to its own address and port"
		if st := s.ConsoleLAN(); st.URL != "" {
			hint = "the home-network console answers only as " + st.URL
			if st.NameURL != "" {
				hint += " or " + st.NameURL
			}
		}
		hint += "; a reverse proxy in front of it must send that Host"
	}
	logger.Warn("console refused a request that names another host", "host", name, "hint", hint)
}

// metricsPath is the Prometheus route, which public mode's session
// middleware treats apart from every other page (sessionMiddleware).
const metricsPath = "/metrics"

// errMsgMetricsNeedsSession is public mode's answer to a /metrics request
// that is neither signed in nor a scrape metrics.allowCidrs vouches for. A
// status, not the login redirect every other page gets: a scraper follows a
// 302 to the login form and then reports HTML it cannot parse, where the
// answer is that it is not allowed.
const errMsgMetricsNeedsSession = "admin refused: /metrics on a public bridge needs a signed-in session, " +
	"or a scraper whose address metrics.allowCidrs lists and whose request carries no forwarding header (a direct scrape)"

// metricsForwardingHeaders are the request headers a proxy adds to say it
// relayed a request: RFC 7239's Forwarded, the de-facto X-Forwarded-*
// (HAProxy's option forwardfor, Caddy, Traefik, nginx configs, Apache
// mod_proxy, `tailscale serve`), nginx's X-Real-IP idiom, and Via, which RFC
// 9110 has a gateway add to every request it forwards. A Prometheus scrape
// sends none of them.
var metricsForwardingHeaders = [...]string{
	"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Real-IP", "Via",
}

// forwardedByAProxy reports whether r carries any header a proxy adds when
// it relays a request (metricsForwardingHeaders), whatever its value.
func forwardedByAProxy(r *http.Request) bool {
	for _, name := range metricsForwardingHeaders {
		if len(r.Header.Values(name)) > 0 {
			return true
		}
	}
	return false
}

// remoteIP is the connection's source address, or nil when RemoteAddr does
// not parse. A link-local IPv6 source arrives with its zone
// ("[fe80::1%en0]:port"), which net.ParseIP refuses, so the zone is dropped
// first: no CIDR names one, and a scraper on a range metrics.allowCidrs
// lists (fe80::/10) must match it.
func remoteIP(r *http.Request) net.IP {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return nil
	}
	if i := strings.LastIndexByte(host, '%'); i >= 0 {
		host = host[:i]
	}
	return net.ParseIP(host)
}

// metricsScrapeVouched reports whether public mode may answer a /metrics
// request without a session (backlog B171): it comes from an address
// metrics.allowCidrs lists, over a connection that carries no forwarding
// header. Nothing is implied, loopback included. A proxy on the bridge's
// own host relays every request from 127.0.0.1, and a relay that adds no
// header (a TCP relay, nginx's default proxy_pass) cannot be told from a
// local scraper at all,
// so only the operator can say that nothing on this host relays
// connections to the console, and listing 127.0.0.1/32 is how they say it.
// The header check is what keeps a listed address honest when a proxy that
// announces itself sits on it too.
func metricsScrapeVouched(r *http.Request, allow []string) bool {
	if len(allow) == 0 || forwardedByAProxy(r) {
		return false
	}
	ip := remoteIP(r)
	return ip != nil && ipInAnyCIDR(ip, allow)
}

// noteRefusedScrape logs, once per process, a public-mode /metrics request
// refused for want of a session that came from this host or a private
// network and carries no forwarding header: the scraper an upgrade past B171
// stops answering, since loopback was implied before. A refusal from a
// public address (a scanner), or of a request carrying a forwarding header
// (a proxy that announces itself), says nothing. A relay that adds no
// header reads as a local scraper here as it does to metricsScrapeVouched,
// so its first refusal logs the line too.
func (s *Server) noteRefusedScrape(r *http.Request) {
	ip := remoteIP(r)
	if ip == nil || !(ip.IsLoopback() || ip.IsPrivate()) || forwardedByAProxy(r) {
		return
	}
	if !s.refusedScrapeNoted.CompareAndSwap(false, true) {
		return
	}
	logger.Warn("a /metrics scrape without a session was refused",
		"hint", "on a public bridge a scraper needs its address in metrics.allowCidrs and a direct "+
			"connection; list 127.0.0.1/32 (and ::1/128) for one on this host only when nothing "+
			"on this host relays connections to the console")
}

// ipInAnyCIDR reports whether ip falls inside any of the given CIDRs.
func ipInAnyCIDR(ip net.IP, cidrs []string) bool {
	for _, c := range cidrs {
		_, network, err := net.ParseCIDR(strings.TrimSpace(c))
		if err != nil || network == nil {
			continue
		}
		if network.Contains(ip) {
			return true
		}
	}
	return false
}

// restart fires the configured restart callback (or exits with
// supervision.RestartExitCode by default). Called by the restart endpoint
// after a non-hot-reloadable settings change; the service manager
// (launchd / systemd / the SCM) relaunches the process.
func (s *Server) restart() {
	if s.deps.Restart != nil {
		s.deps.Restart()
		return
	}
	// Not os.Exit(0): the LaunchAgent `bridge init` writes relaunches an
	// unsuccessful exit only (KeepAlive {SuccessfulExit: false}), and the
	// Windows service's recovery actions answer a failure, so an exit 0
	// left the bridge down under both; systemd's Restart=always takes
	// either (backlog B201). This comment said until then that a plain
	// exit 0 "lands us back on our feet" under launchd.
	os.Exit(supervision.RestartExitCode)
}

// staticAssetHandler wraps the embedded-FS file server with two
// headers that native ES modules make load-bearing.
//
//  1. **Content-Type is forced from the extension.** http.FileServerFS
//     derives it from mime.TypeByExtension, which seeds a builtin
//     table and then consults OS sources — on Windows, the registry,
//     where ".js" is routinely re-registered as "text/plain" by other
//     installed software. A classic <script> survives a wrong MIME;
//     a <script type="module"> is MIME-checked UNCONDITIONALLY and
//     hard-fails. Windows is a supported target and this failure is
//     invisible on a macOS dev box, so the type is pinned here rather
//     than inherited. X-Content-Type-Options: nosniff goes with it —
//     once we assert the type, we mean it.
//
//  2. **Cache-Control: no-cache.** The ?v=<version> query busts only
//     the ENTRY module: relative `import` specifiers don't inherit a
//     parent's query string, so a version bump can otherwise leave one
//     module stale against another it imports. no-cache means
//     revalidate, not don't-store — FileServerFS still answers 304
//     from its ETag, and the console is loopback, so the round-trip is
//     free and correctness isn't.
func staticAssetHandler() http.Handler {
	fileServer := http.FileServerFS(staticFS)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ct := staticContentType(path.Ext(r.URL.Path)); ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-cache")
		fileServer.ServeHTTP(w, r)
	})
}

// staticContentType pins the media type for every extension the admin
// console actually ships. An unknown extension returns "" and falls
// through to the file server's own sniffing — this is a correction for
// known types, not a replacement content-type registry.
func staticContentType(ext string) string {
	switch strings.ToLower(ext) {
	case ".js", ".mjs":
		return "text/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".json":
		return "application/json; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".png":
		return "image/png"
	case ".webmanifest":
		return "application/manifest+json"
	default:
		return ""
	}
}

// RoutedAudioError is the admin-local translation of upnpproxy's
// pre-stream failure, so this package needs no upnpproxy import — the
// adapter in cmd/bridge converts.
type RoutedAudioError struct {
	Status  int
	Code    string
	Message string
}
