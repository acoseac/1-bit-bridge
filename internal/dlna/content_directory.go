package dlna

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
)

// upnpClassStorageFolder is the DIDL-Lite class every folder container
// advertises. A spec string, repeated across the browse response builder and
// the XML walker that parses it back — one spelling so the writer and the
// reader cannot disagree. (SonarCloud go:S1192.)
const upnpClassStorageFolder = "object.container.storageFolder"

// -----------------------------------------------------------------------------
// LibrarySource — the adapter interface ContentDirectory depends on
// -----------------------------------------------------------------------------

// LibrarySource is the data-source interface the ContentDirectory
// service depends on. The bridge's adapter (lands in
// cmd/bridge/main.go via PR 1 task #11) implements this against
// manifest.Store; tests can pass a `staticLibrary` literal for
// deterministic synthetic data.
//
// The interface is intentionally small. Adding new methods is a
// breaking change for adapter implementations (bridge-side adapter
// + any test stubs); think twice before extending.
//
// ListTrackInfos still returns the whole library. The SOAP Browse and
// Search handlers slice that list (clampPage) and cap one response at
// maxCDSPage entries. TotalMatches is the full count, so a control
// point that pages collects every track. The 5 MB TrackInfo slice is
// the list copy; the DIDL for an uncapped 50k-track browse was the
// 43 MiB body.
type LibrarySource interface {
	// ListTrackInfos returns every track in the library, in stable order.
	// Stable ordering is load-bearing for pagination correctness once it
	// lands — see comment above. RelativePath is the key to order on:
	// AbsolutePath is EMPTY for every UPnP-routed track (dlna_wiring.go
	// leaves it so the proxy fast-path takes over), so it is not a
	// stable key on a bridge with an upstream. BuildFolderIndex sorts
	// children that way for the same reason (#919).
	ListTrackInfos() []TrackInfo

	// TrackCount returns the number of tracks in the library. It exists
	// so metadata-only handlers (BrowseMetadata's ChildCount) can read a
	// scalar count WITHOUT going through ListTrackInfos, which returns a
	// full O(N) defensive copy of every TrackInfo — pure waste on a hot,
	// repeatedly-polled path for a 50k-track library. Implementations MUST
	// make this cheap (a cached slice length under a lock, NOT a fresh DB
	// COUNT(*) per call and NOT a ListTrackInfos round-trip).
	TrackCount() int

	// SearchTrackInfos returns the tracks whose title / artist / album
	// match the given free-text query, in best-match order, backing the
	// ContentDirectory Search action. The FULL result set is returned
	// (bounded by the implementation's own cap); the caller applies
	// StartingIndex / RequestedCount pagination. The production adapter
	// backs this with the SQLite FTS5 `tracks_fts` index; in-memory
	// fixtures do a case-insensitive substring scan. An empty / all-
	// punctuation query returns no matches.
	//
	// ctx carries the originating HTTP request's deadline / cancellation
	// — the production adapter runs an I/O-bound FTS query, so honouring
	// it lets a client-aborted Search stop the DB work early.
	SearchTrackInfos(ctx context.Context, query string) []TrackInfo

	// GetTrackInfo returns the track with the given TrackID, or
	// (zero-value, false) if not found. Used by the file handler to
	// resolve `/dlna/file/{trackID}` URLs back to absolute paths.
	TrackLookup // and CheckDataDir, for that handler too

	// Generation returns a value that CHANGES whenever the track list
	// might have changed (e.g. a manifest rescan replaced the cache).
	// The folder-index cache keys on it so a Browse can reuse a prior
	// `BuildFolderIndex` result across drill-down requests and only
	// rebuild when the library actually moves. A stable value across
	// calls means "nothing changed — reuse is safe".
	Generation() uint64
}

// folderIndexCache memoizes `BuildFolderIndex` across Browse requests,
// keyed on the library's `Generation()`. On a 50k-track library the
// index walk is O(N·log N) (~5 ms + heavy allocation) and pre-cache ran
// on every folder drill-down; this collapses it to once per generation
// (i.e. once per library change / TTL window). Lock-free read path: a
// concurrent miss may rebuild redundantly (last store wins), which is
// cheap and rare versus the per-request cost it removes.
type folderIndexCache struct {
	lib    LibrarySource
	cached atomic.Pointer[cachedFolderIndex]
}

type cachedFolderIndex struct {
	gen uint64
	idx *FolderIndex
}

func newFolderIndexCache(lib LibrarySource) *folderIndexCache {
	return &folderIndexCache{lib: lib}
}

// get returns the folder index for the current library generation,
// rebuilding (and republishing) only when the generation has advanced.
//
// Concurrency: the publish uses a CAS loop that NEVER regresses the
// cache to an older generation, so a slow builder for gen N can't clobber
// a freshly-published gen N+1 (which would cause spurious cache misses
// until the next rebuild). The generation is double-read around the
// track snapshot so we never cache a track list under a generation it
// doesn't match (a rescan landing between the two reads → retry).
func (c *folderIndexCache) get() *FolderIndex {
	for {
		gen := c.lib.Generation()
		if cur := c.cached.Load(); cur != nil && cur.gen == gen {
			return cur.idx
		}
		tracks := c.lib.ListTrackInfos()
		if c.lib.Generation() != gen {
			continue // library moved between the gen read and the snapshot
		}
		idx := BuildFolderIndex(tracks)
		newVal := &cachedFolderIndex{gen: gen, idx: idx}
		for {
			cur := c.cached.Load()
			if cur != nil && cur.gen >= gen {
				if cur.gen == gen {
					return cur.idx // someone published our generation
				}
				break // a newer generation is cached — re-read from the top
			}
			if c.cached.CompareAndSwap(cur, newVal) {
				return idx
			}
		}
	}
}

// TrackInfo is the bridge's adapter-layer Track shape. Mirrors the
// fields of `manifest.Track` that the DLNA layer needs, minus the
// bridge-API-specific fields (Variants, ArtworkMBID, ReplayGain) and
// PLUS:
//   - `TrackID` — the hash from `TrackID(libraryRoot, relativePath)`
//   - `AbsolutePath` — the on-disk path the file handler serves
//
// Pointer-typed `manifest.Track` optionals (Year, BitsPerSample,
// SampleRate, etc.) are flattened to value types here; the
// bridge-side adapter (PR 1 task #11) handles nil → 0 translation
// before populating this struct.
type TrackInfo struct {
	TrackID      string
	AbsolutePath string

	// RelativePath is the track's path relative to the library root,
	// using forward-slash separators. Populated by the bridge-side
	// adapter from `manifest.Track.Path` (which IS the relative
	// path); tests inject it directly. Surface (vs deriving from
	// `AbsolutePath` via LCP) is load-bearing for `BuildFolderIndex`
	// because LCP detection silently strips a top-level folder when
	// every track shares the same containing directory.
	//
	// Empty value MUST be tolerated — `BuildFolderIndex` falls back
	// to LCP-derived relative paths for callers that haven't been
	// updated yet (legacy test fixtures, future adapters that
	// haven't plumbed it through). The fallback is correct in the
	// common case (paths under distinct sub-folders) and degrades
	// gracefully to a flat hierarchy in the single-folder case.
	RelativePath string

	Title       string
	Artist      string
	AlbumArtist string
	Album       string
	Composer    string
	Genre       string
	Codec       string

	// FileExtension is the lowercase extension with leading dot,
	// e.g. ".dsf". Used both for MIME resolution and for the
	// DIDL-Lite <res> protocolInfo attribute.
	FileExtension string

	Size            int64
	DurationSeconds float64
	SampleRateHz    int
	BitsPerSample   int
	Channels        int
	IsDSD           bool
	Year            int
	TrackNumber     int

	// ArtworkKey is the track's cover key — the `/v1/artwork/{key}`
	// path segment, `artworkVersion ?? artworkMBID`, i.e. the value the
	// iOS client stores as the album's `artworkHash`. Empty = no cover
	// known. The CDS composes the per-request `<upnp:albumArtURI>` from
	// it (`ArtworkURLFor(serverURL, key)`) and ONLY when the server
	// mounts the artwork route (WithAlbumArtURIs), so a key on a bridge
	// without the route never becomes a URI that 404s. It replaced a
	// pre-resolved `ArtworkURL` field whose doc said the adapter filled
	// it from the request's server URL — the adapter has no request, and
	// nothing ever set it.
	ArtworkKey string

	// Variants are the offline-cached alternate renderings of this
	// track (upscaled hi-res FLAC and/or CarPlay/cellular-optimized
	// 16-bit FLAC). Each becomes an additional DIDL-Lite <res> element
	// so a renderer can pick a compatible rendering. Empty = source-only.
	// The bridge-side adapter pre-resolves each variant's on-disk
	// AbsolutePath here so the file handler never has to touch the
	// manifest DB. The DLNA package never imports manifest — this is
	// the decoupling boundary.
	Variants []VariantInfo
}

// VariantLocator answers, at REQUEST time, where one variant's sidecar
// is now — for the case where the path the index carries is no longer
// where the file sits.
//
// `track_variants.sidecar_path` is absolute, so moving the variants
// directory (or restoring the database onto a host that lays it out
// differently) leaves every recorded path reading ENOENT while every
// file sits, byte-identical, at its canonical place under the CURRENT
// directory. `/v1/download` and the admin player resolve that at lookup
// time; this index cannot, because it bakes the path into VariantInfo
// once per cache rebuild and a probe there would be a stat per variant
// of every track, behind a 30 s TTL.
//
// So it is asked ONLY on the open failure: free in the healthy case,
// and the one moment the answer changes the response. Returning ""
// means "nowhere", and the renderer gets the 410 it would have got
// anyway — this can add a served file, never remove one. Whether to
// ADOPT the row is the implementation's business, not this interface's;
// the wiring layer shares that decision with the API adapter.
//
// Optional, and an interface, for ArtworkSource's reason: the dlna
// package must not import manifest or integrity.
type VariantLocator interface {
	LocateVariantSidecar(ctx context.Context, sourcePath, variantID, recorded string) string
}

// VariantInfo describes one offline-cached alternate rendering of a
// track, surfaced as an additional DIDL-Lite <res>. The adapter
// pre-resolves AbsolutePath (the sidecar's on-disk path, authoritative
// from the track_variants DB row) so the file handler can serve it with
// the same security / freshness checks as the source without a DB query.
type VariantInfo struct {
	VariantID     string // e.g. "upscaled-v2-176400-24" / "optimized-v2-48000-16"
	AbsolutePath  string // sidecar path on disk (from the DB row, never reconstructed)
	FileExtension string // ".flac" (variants are always lossless FLAC today)
	Size          int64  // sidecar size in bytes
	BitDepth      int    // PCM bit depth (16/24/32) — variants are never DSD
	SampleRate    int    // Hz
}

// findVariant returns the VariantInfo with the given ID, or (zero,
// false). Linear scan — a track has at most a handful of variants.
func findVariant(variants []VariantInfo, variantID string) (VariantInfo, bool) {
	for _, v := range variants {
		if v.VariantID == variantID {
			return v, true
		}
	}
	return VariantInfo{}, false
}

// DIDLItemOpts is what the item builder (TrackInfo.DIDLItem) takes beside
// the track: the base its <res> URLs are built on (TrackBase), the base its
// albumArtURI is built on (ArtworkBase, "" for no albumArtURI), the
// renderer's User-Agent, the parent container, and which <res> elements the
// item carries. The two bases are apart (B634): Browse passes the one server
// URL its request names as both, so its bytes are what they were; the
// console's queue entries pass the track URI's base on 7790 and the DLNA
// listener's own endpoint for the artwork.
type DIDLItemOpts struct {
	TrackBase   string
	ArtworkBase string
	UserAgent   string
	ParentID    string
	Resources   DIDLResources
}

// DIDLItem is the DIDL-Lite `<item>` the ContentDirectory answers for t,
// built on o's bases: the one builder Browse, Search and the console's queue
// entries share (B634).
func (t TrackInfo) DIDLItem(o DIDLItemOpts) string { return DIDLForTrack(t.didlOpts(o)) }

// toDIDLOpts converts a TrackInfo + per-request fields into the
// DIDLTrackOpts shape that `DIDLForTrack` expects: one server URL for the
// track's <res> and its artwork alike, the source's and the variants' <res>.
//
// `albumArt` is the server-level gate (ServerConfig.Artwork != nil): the
// albumArtURI is composed from ArtworkKey against THIS request's serverURL
// only when the route that serves it is mounted.
func (t TrackInfo) toDIDLOpts(serverURL, userAgent, parentID string, albumArt bool) DIDLTrackOpts {
	o := DIDLItemOpts{TrackBase: serverURL, UserAgent: userAgent, ParentID: parentID}
	if albumArt {
		o.ArtworkBase = serverURL
	}
	return t.didlOpts(o)
}

// didlOpts is t as DIDLForTrack takes it, on o's bases.
func (t TrackInfo) didlOpts(o DIDLItemOpts) DIDLTrackOpts {
	artworkURL := ""
	if o.ArtworkBase != "" {
		artworkURL = ArtworkURLFor(o.ArtworkBase, t.ArtworkKey)
	}
	serverURL, userAgent, parentID := o.TrackBase, o.UserAgent, o.ParentID
	return DIDLTrackOpts{
		Resources:       o.Resources,
		TrackID:         t.TrackID,
		ParentID:        parentID,
		Title:           t.Title,
		Artist:          t.Artist,
		AlbumArtist:     t.AlbumArtist,
		Album:           t.Album,
		Composer:        t.Composer,
		Genre:           t.Genre,
		Year:            t.Year,
		TrackNumber:     t.TrackNumber,
		Size:            t.Size,
		DurationSeconds: t.DurationSeconds,
		SampleRateHz:    t.SampleRateHz,
		BitsPerSample:   t.BitsPerSample,
		Channels:        t.Channels,
		IsDSD:           t.IsDSD,
		Codec:           t.Codec,
		FileExtension:   t.FileExtension,
		ArtworkURL:      artworkURL,
		Variants:        t.Variants,
		ServerURL:       serverURL,
		UserAgent:       userAgent,
	}
}

// -----------------------------------------------------------------------------
// ContentDirectory SOAP handler
// -----------------------------------------------------------------------------

// ContentDirectoryServiceType is the canonical UPnP service type string
// for the ContentDirectory:1 service. Surfaced as a constant so the
// handler + the device description + the SCPD XML all reference the
// same value.
const ContentDirectoryServiceType = "urn:schemas-upnp-org:service:ContentDirectory:1"

// allTracksObjectID is the ObjectID for the single "All Tracks"
// container at the root level. Numeric string value (NOT human-
// readable like "all_tracks") to match the convention every other
// MediaServer in the wild uses — empirical evidence captured 2026-
// 05-28 against the Chord 2Go's own MPD-DLNA reference shows it
// uses numeric IDs ("1", "2", "3", "64") on all containers.
// mconnect Player (and similar music-centric controllers based on
// the Cling Java UPnP library) historically parse ObjectID as an
// integer internally; non-numeric strings like "all_tracks" caused
// silent drill-down rejection (mconnect issued root Browse(0)
// repeatedly but NEVER followed up with Browse(all_tracks, ...)
// regardless of class, searchable, or storageUsed shape).
// Per Gemini-rejected hypothesis batch + the 2Go reference shape
// from PR #314's investigation.
//
// **Don't reintroduce a non-numeric string ObjectID** at any new
// container site — re-opens the mconnect-class-of-issue PR #310
// → #313 → #314 → this PR all chased. The empirical fix is the
// numeric format.
const allTracksObjectID = "1"

// browseEnvelope is the input-side XML shape for a SOAP Browse request.
// The XML walks Envelope → Body → Browse → {ObjectID, BrowseFlag, …}.
// `xml:"Browse"` matches regardless of namespace prefix (Go's
// encoding/xml is permissive about namespaces by default).
type browseEnvelope struct {
	XMLName xml.Name   `xml:"Envelope"`
	Body    browseBody `xml:"Body"`
}

type browseBody struct {
	Browse browseAction `xml:"Browse"`
}

type browseAction struct {
	ObjectID       string `xml:"ObjectID"`
	BrowseFlag     string `xml:"BrowseFlag"`
	Filter         string `xml:"Filter"`
	StartingIndex  uint32 `xml:"StartingIndex"`
	RequestedCount uint32 `xml:"RequestedCount"`
	SortCriteria   string `xml:"SortCriteria"`
}

// searchEnvelope is the input-side XML shape for a SOAP Search request.
// Envelope → Body → Search → {ContainerID, SearchCriteria, …}. Same
// namespace-permissive matching as browseEnvelope.
type searchEnvelope struct {
	XMLName xml.Name   `xml:"Envelope"`
	Body    searchBody `xml:"Body"`
}

type searchBody struct {
	Search searchAction `xml:"Search"`
}

type searchAction struct {
	ContainerID    string `xml:"ContainerID"`
	SearchCriteria string `xml:"SearchCriteria"`
	Filter         string `xml:"Filter"`
	StartingIndex  uint32 `xml:"StartingIndex"`
	RequestedCount uint32 `xml:"RequestedCount"`
	SortCriteria   string `xml:"SortCriteria"`
}

// cdsConfig holds the server-level ContentDirectory switches.
type cdsConfig struct {
	albumArt bool
}

// CDSOption configures ContentDirectoryHandler.
type CDSOption func(*cdsConfig)

// WithAlbumArtURIs makes the CDS emit `<upnp:albumArtURI>` — composed per
// request as ArtworkURLFor(serverURL, TrackInfo.ArtworkKey) — on every item
// with a key and on every folder container whose direct child tracks carry
// one. The Server passes it exactly when ServerConfig.Artwork is wired, so
// the URI can never point at a route this listener does not mount.
func WithAlbumArtURIs() CDSOption {
	return func(c *cdsConfig) { c.albumArt = true }
}

// didlEnv is the per-request half of DIDL emission: the server URL the
// renderer reached us on (for `<res>` and albumArtURI) and whether the
// albumArtURI is emitted at all.
type didlEnv struct {
	serverURL string
	albumArt  bool
}

// ContentDirectoryHandler returns an http.HandlerFunc that dispatches
// incoming SOAP requests against the ContentDirectory:1 service. The
// handler:
//
//  1. Validates the request method (must be POST)
//  2. Parses the SOAPAction header to determine the action name
//  3. Dispatches: Browse → handleBrowse; anything else → InvalidAction
//  4. Browse: parses the XML body, dispatches on ObjectID, builds
//     the DIDL-Lite response, wraps in a SOAP envelope, writes
//     200 OK with text/xml.
//
// On parse errors or unsupported actions, returns a SOAPFault envelope
// with the appropriate UPnP error code. HTTP status is always 200 OK
// for successful action dispatch, 500 for SOAPFault (per SOAP 1.1 spec).
//
// `serverURLFunc` is called per-request to determine the absolute server
// URL the renderer should use for file fetches (typically
// `"http://" + r.Host` since the DLNA listener is HTTP-only on LAN).
// Injected as a function rather than a static string so the handler
// adapts to multi-interface deployments (one renderer dials us on one
// LAN address, another on a second interface's). The server's Host
// check runs first and admits only this host's permitted names and address
// classes (B687); it does not check the listener's exact address or port.
// For a specifically bound listener the server therefore ignores r.Host and
// uses the actual bound address and port (a pinned name keeps its name, on
// the bound port), including for an empty Host or localhost. Wildcard
// listeners keep the per-request Host behavior.
//
// `opts` are the server-level switches: WithAlbumArtURIs makes every item
// and every folder container that holds tracks carry `<upnp:albumArtURI>`
// composed against the per-request server URL. Off by default, and the
// server turns it on exactly when it mounts the route the URI points at.
func ContentDirectoryHandler(lib LibrarySource, serverURLFunc func(r *http.Request) string, opts ...CDSOption) http.HandlerFunc {
	var cfg cdsConfig
	for _, o := range opts {
		o(&cfg)
	}
	// One folder-index cache per handler (i.e. per server lifetime),
	// shared across all Browse requests. Generation-keyed, so it rebuilds
	// only when the library moves.
	fc := newFolderIndexCache(lib)
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}

		_, actionName := ParseSOAPAction(r.Header.Get("SOAPAction"))
		switch actionName {
		case "Browse":
			handleBrowse(w, r, lib, fc, didlEnv{serverURL: serverURLFunc(r), albumArt: cfg.albumArt})
		case "Search":
			handleSearch(w, r, lib, didlEnv{serverURL: serverURLFunc(r), albumArt: cfg.albumArt})
		case "GetSearchCapabilities":
			handleGetSearchCapabilities(w)
		case "GetSortCapabilities":
			handleGetSortCapabilities(w)
		case "GetSystemUpdateID":
			handleGetSystemUpdateID(w)
		default:
			writeSOAPFault(w, UPnPErrInvalidAction)
		}
	}
}

// searchCapsFields is the canonical SearchCaps value — the metadata
// fields a control point may reference in a SearchCriteria expression.
// We index title / artist / album (the fields mirrored into the SQLite
// FTS5 `tracks_fts` table), so we advertise exactly those. A control
// point reads this list to decide which fields it can build a Search
// query against; advertising a field we don't actually index would
// produce empty results for queries the controller believes are valid.
const searchCapsFields = "dc:title,upnp:artist,upnp:album"

// handleGetSearchCapabilities responds to the spec-mandatory
// CDS:1 GetSearchCapabilities action. Advertises the searchable fields
// (title / artist / album) — the spec signal that flips the Search
// action on in control points (BubbleUPnP, Linn Kazoo). An empty value
// would declare Search unsupported; we DO support it (see handleSearch).
func handleGetSearchCapabilities(w http.ResponseWriter) {
	body := SOAPResponseEnvelope(
		ContentDirectoryServiceType,
		"GetSearchCapabilities",
		`<SearchCaps>`+searchCapsFields+`</SearchCaps>`,
	)
	writeSOAPSuccess(w, body)
}

// handleGetSortCapabilities responds to the spec-mandatory
// CDS:1 GetSortCapabilities action. Returns an empty SortCaps
// string — declares that we don't support sortable fields (Browse
// honours SortCriteria="" only; a non-empty SortCaps would list
// sortable fields like "dc:title", "dc:date").
func handleGetSortCapabilities(w http.ResponseWriter) {
	body := SOAPResponseEnvelope(
		ContentDirectoryServiceType,
		"GetSortCapabilities",
		`<SortCaps></SortCaps>`,
	)
	writeSOAPSuccess(w, body)
}

// handleGetSystemUpdateID responds to the spec-mandatory CDS:1
// GetSystemUpdateID action. Returns a static "1" — controllers
// poll this between navigation steps to detect manifest changes;
// a stable "1" tells them "nothing has changed since last poll",
// which matches our wire contract (manifest updates flow through
// bridge sync + SSE, NOT through CDS UpdateID semantics — that
// would require eventing infrastructure we don't have).
//
// Returning a stable value is the correct behaviour for a
// best-effort CDS that doesn't maintain UpdateID state; the spec
// allows it explicitly. The downside is controllers can't detect
// our manifest changes via CDS poll alone — but the iOS client
// is the only consumer that cares about manifest freshness, and
// it has its own SSE path for that signal.
func handleGetSystemUpdateID(w http.ResponseWriter) {
	body := SOAPResponseEnvelope(
		ContentDirectoryServiceType,
		"GetSystemUpdateID",
		`<Id>1</Id>`,
	)
	writeSOAPSuccess(w, body)
}

// maxSOAPBodyBytes caps the SOAP Browse / GetProtocolInfo / Search
// envelope size we'll read into memory. 1 MB is two orders of
// magnitude above any well-formed UPnP SOAP request (typical Browse
// envelope is ~500 bytes); a body larger than that is either a
// renderer bug or a DoS attempt. Without the cap, `io.ReadAll`
// would OOM on a hostile payload. The handlers wrap r.Body in
// http.MaxBytesReader (not a bare io.LimitReader) so an over-limit body
// also tears down the TCP connection instead of being silently drained
// for keep-alive — matching the admin handlers' discipline on this
// LAN-exposed surface.
const maxSOAPBodyBytes = 1 << 20 // 1 MB

// handleBrowse processes a SOAP Browse request. ObjectID dispatch:
//
//   - "0"           → root: emits the `all_tracks` storage-folder container
//   - `allTracksObjectID` ("1")  → flat list of every track in the library
//   - Anything else → SOAPFault with UPnPErrNoSuchObject
//
// `BrowseFlag == "BrowseMetadata"` returns a single DIDL element
// describing the requested ObjectID itself (load-bearing for strict
// controller drill-down handshakes — see the dedicated branch
// below); `BrowseDirectChildren` returns the container's items.
//
// The dropped `music` ObjectID (PR #309) routes through the `default`
// arm and surfaces as a NoSuchObject SOAP fault — the cleanest signal
// to controllers that cached pre-PR stub IDs that the hierarchy is
// no longer available.
//
// Deeper hierarchy paths (music/artists/{hash}, music/albums/{hash}, etc.)
// are deferred to a v1.x follow-up — the "All Tracks" flat path is what
// Phase 0 confirmed real renderers (Chord 2go via mConnect Lite) walk
// by default, and serves as the minimum viable browse surface for v1.
func handleBrowse(w http.ResponseWriter, r *http.Request, lib LibrarySource, fc *folderIndexCache, emit didlEnv) {
	serverURL := emit.serverURL
	r.Body = http.MaxBytesReader(w, r.Body, maxSOAPBodyBytes)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeSOAPFault(w, UPnPErrActionFailed)
		return
	}
	var env browseEnvelope
	if err := xml.Unmarshal(body, &env); err != nil {
		writeSOAPFault(w, UPnPErrInvalidArgs)
		return
	}
	browse := env.Body.Browse
	ua := r.Header.Get("User-Agent")
	// Diagnostic logging for strict-controller investigations
	// (mPlayer Lite "empty All Tracks list" symptom, 2026-05-28).
	// Captures every Browse dispatch with enough detail to
	// reconstruct what each controller asked for + what we
	// returned. INFO level so it lands in `serve.log` by default
	// without needing a debug-mode toggle. Logged at TWO sites:
	// here (request) AND in the response-write path below
	// (NumberReturned / TotalMatches). UA is truncated to 100
	// chars defensively against pathological clients sending
	// unbounded UA strings. Per Gemini consult 2026-05-28.
	logBrowseRequest(r.RemoteAddr, browse, ua)

	var didlElements []string
	var numberReturned, totalMatches int

	// `BrowseMetadata` short-circuit. Per UPnP CDS spec, this flag
	// returns a SINGLE DIDL-Lite element describing the requested
	// ObjectID itself — NOT its children. Strict UPnP controllers
	// (mconnect Lite confirmed 2026-05-28) execute a sequential
	// validation handshake before rendering a container: call
	// BrowseMetadata to resolve parent mapping, permissions, and
	// the UI header title; THEN fire BrowseDirectChildren for
	// items. Empty DIDL here causes their XML parser to crash or
	// stall waiting for missing structural elements — surfacing
	// as an infinite "loading" spinner on the controller's UI
	// even though BrowseDirectChildren on the same ObjectID
	// returns items correctly. Per Gemini consult 2026-05-28.
	//
	// **Handled BEFORE the BrowseDirectChildren switch** so the
	// `all_tracks` case below doesn't pay the cost of building a
	// per-track DIDL slice only to have it discarded. Pre-fix the
	// BrowseDirectChildren path always ran (O(n) XML allocations
	// for n=121-track libraries; pure waste under metadata
	// handshakes that happen on every drill-down). Per Gemini
	// MAJOR + CodeRabbit MAJOR (outside-diff) on PR #310 round-1.
	if browse.BrowseFlag == "BrowseMetadata" {
		var selfDIDL string
		switch browse.ObjectID {
		case "", "0":
			selfDIDL = DIDLForContainer(DIDLContainerOpts{
				ID: "0", ParentID: "-1", Title: "1-bit Bridge",
				// MUST match the container count BrowseDirectChildren("0")
				// emits (All Tracks + Folders, PR #317) — strict
				// controllers (mconnect/Cling class) validate metadata
				// childCount against the children they fetch and can
				// abandon the drill-down on a mismatch. The stale "1"
				// pre-dated the Folders container.
				ChildCount: 2,
				UPnPClass:  "object.container",
			})
		case allTracksObjectID:
			selfDIDL = DIDLForContainer(DIDLContainerOpts{
				ID: allTracksObjectID, ParentID: "0", Title: "All Tracks",
				ChildCount: lib.TrackCount(),
				// `storageFolder` (reverting PR #313's playlist-
				// Container) — empirical evidence from the Chord
				// 2Go's own MPD-DLNA MediaServer (MiniDLNA-based)
				// captured 2026-05-28 shows storageFolder containers
				// ARE accepted by mconnect Player. The actual
				// blocker was `searchable="0"` (PR #310's choice);
				// the 2Go's reference emits `searchable="1"` on
				// every container + `<upnp:storageUsed>-1</upnp:
				// storageUsed>` for storageFolder spec compliance.
				// See the BrowseDirectChildren root branch below
				// for the full reference-vs-ours diff rationale.
				UPnPClass: upnpClassStorageFolder,
			})
		case foldersRootObjectID:
			// "Folders" root container — surfaced alongside All
			// Tracks per PR #316's folder-hierarchy work. Lets users
			// navigate the on-disk folder structure (Artist → Album
			// → Track) rather than scrolling a flat list.
			folderIndex := fc.get()
			selfDIDL = DIDLForContainer(DIDLContainerOpts{
				ID: foldersRootObjectID, ParentID: "0", Title: "Folders",
				ChildCount: len(folderIndex.TopLevelFolderIDs) + len(folderIndex.TopLevelTrackIDs),
				UPnPClass:  upnpClassStorageFolder,
			})
		default:
			// Could be a hashed folder ObjectID OR an individual track
			// ID. Build the index and try a folder match first, then a
			// track match, before falling through to NoSuchObject.
			folderIndex := fc.get()
			if node, ok := folderIndex.Folders[browse.ObjectID]; ok {
				selfDIDL = DIDLForContainer(DIDLContainerOpts{
					ID: node.ObjectID, ParentID: node.ParentID, Title: node.Name,
					ChildCount: len(node.ChildFolderIDs) + len(node.ChildTrackIDs),
					UPnPClass:  upnpClassStorageFolder,
					ArtworkURL: folderArtworkURL(folderIndex, node, emit),
				})
				break
			}
			// Individual-track BrowseMetadata. Strict control points
			// (BubbleUPnP / Kazoo) query a track's metadata before
			// playback / during playlist sync to read its duration,
			// resource constraints, and artwork URI; pre-fix this
			// returned a 701 NoSuchObject for legitimate tracks, which
			// made track details vanish or blocked playback on those
			// controllers. Derive the track's deterministic folder
			// parent so the emitted `<item parentID>` is consistent with
			// the Folders browse axis — `FolderObjectID` collapses a
			// top-level / empty-rel-path track to `foldersRootObjectID`
			// ("2") automatically.
			if t, ok := folderIndex.LookupTrack(browse.ObjectID); ok {
				parentID := FolderObjectID(relParentDirFromRelPath(t.RelativePath))
				selfDIDL = DIDLForTrack(t.toDIDLOpts(serverURL, ua, parentID, emit.albumArt))
				break
			}
			// Unknown ObjectID under BrowseMetadata — same `NoSuchObject`
			// signal the BrowseDirectChildren `default` arm produces.
			// Strict controllers + lenient ones agree on this code.
			logBrowseFault(browse, UPnPErrNoSuchObject)
			writeSOAPFault(w, UPnPErrNoSuchObject)
			return
		}
		didlElements = []string{selfDIDL}
		numberReturned = 1
		totalMatches = 1
		didlLite := WrapDIDLLite(didlElements...)
		innerXML := fmt.Sprintf(
			`<Result>%s</Result><NumberReturned>%d</NumberReturned><TotalMatches>%d</TotalMatches><UpdateID>1</UpdateID>`,
			escapeXMLText(didlLite), numberReturned, totalMatches,
		)
		body2 := SOAPResponseEnvelope(ContentDirectoryServiceType, "Browse", innerXML)
		logBrowseResponse(browse, numberReturned, totalMatches, len(body2))
		w.Header().Set("Content-Type", SOAPContentType)
		w.Header().Set(SOAPResponseHeader, "")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body2)
		return
	}

	// Folder index is built ON DEMAND (lazy) inside each switch arm
	// that needs it. The All Tracks case — the hot path under flat
	// library access — doesn't need the folder hierarchy and would
	// otherwise pay the O(N) build cost on every Browse. Per
	// Gemini HIGH review on PR #317.
	var folderIndex *FolderIndex

	switch browse.ObjectID {
	case "", "0":
		// Root container — emit `all_tracks` AND `folders`.
		folderIndex = fc.get()
		//
		// **Music container removed** (PR #309): the previous root
		// also exposed `Music` (`childCount=4`) but its `music`
		// Browse case returned 4 empty placeholder sub-containers
		// (Artists / Albums / Genres / Composers) with
		// `childCount=0` — the Music hierarchy was never actually
		// implemented (deferred as "v1.x scope" per the prior
		// inline comment). Strict third-party DLNA controllers
		// (mconnect Lite observed 2026-05-28) refused to render
		// the empty placeholder hierarchy AND occasionally bailed
		// to a "Browse failed" state that prevented navigation
		// to `all_tracks` too. Surfacing only the populated
		// `all_tracks` container keeps the CDS minimal-but-correct
		// for strict controllers; the Music hierarchy returns
		// once the by-Artist / by-Album / by-Genre indexes are
		// real. Removing the `music` Browse case below routes any
		// late-arriving cached request (controller cached the
		// stub IDs) to the `default` `NoSuchObject` SOAP fault,
		// which is the cleanest "this container is no longer
		// available" signal.
		rootContainers := []string{
			DIDLForContainer(DIDLContainerOpts{
				ID: allTracksObjectID, ParentID: "0", Title: "All Tracks",
				// Q28: source the All Tracks childCount from lib.TrackCount() —
				// the raw count the flat list actually enumerates in the
				// allTracksObjectID DirectChildren case (lib.ListTrackInfos)
				// and advertises in BrowseMetadata — NOT folderIndex.TrackCount()
				// (deduped by trackByID). On a TrackID collision the two diverge,
				// which is the exact childCount-vs-enumerated mismatch strict
				// controllers reject; unifying on the enumerated count removes it.
				ChildCount: lib.TrackCount(),
				// `storageFolder` — reverting PR #313's playlist-
				// Container change. PR #313 was driven by Gemini's
				// round-3 hypothesis that mconnect filters out
				// `object.container.storageFolder` from music-
				// browse UI. Real-device verification AFTER PR
				// #313 deployed showed mconnect STILL refused to
				// drill in — Gemini's class-blocker hypothesis was
				// wrong (twice across rounds 2 + 3).
				//
				// Empirical evidence from the Chord 2Go's own MPD-
				// DLNA MediaServer (MiniDLNA-based, captured 2026-
				// 05-28 via direct SOAP `curl` against the 2Go's
				// CDS at `http://<2go-ip>:8200/ctl/ContentDir`)
				// confirms that:
				//
				//   1. The 2Go itself emits `object.container.storage-
				//      Folder` containers (Browse Folders / Music /
				//      Pictures / Video). mconnect drills into them
				//      fine. So storageFolder IS accepted by
				//      mconnect — Gemini's class hypothesis was
				//      wrong.
				//
				//   2. The 2Go's containers emit `searchable="1"`
				//      (not "0"). mconnect almost certainly filters
				//      out non-searchable containers from drill-
				//      down candidates — THIS is the actual blocker
				//      our pre-fix shape hit.
				//
				//   3. The 2Go's storageFolder containers emit
				//      `<upnp:storageUsed>-1</upnp:storageUsed>`
				//      per the UPnP CDS spec's mandatory-attribute
				//      contract for storageFolder. We were missing
				//      this; some controllers reject storage-class
				//      containers without it.
				//
				// PR-pending corrective fix:
				//   - Revert class to storageFolder (matches 2Go
				//     reference)
				//   - Flip `searchable` from "0" to "1" via
				//     DIDLContainerOpts (separate field; default
				//     was "0" since PR #310)
				//   - Add `<upnp:storageUsed>-1</upnp:storage-
				//     Used>` emission inside DIDLForContainer when
				//     the class is a storageFolder subtype
				//
				// **Don't revert searchable to "0"** at any new
				// site — re-opens the mconnect class of issue the
				// 2Go reference proves. **Don't reintroduce
				// `playlistContainer`** here — it was a wrong-
				// hypothesis detour from Gemini round-3.
				UPnPClass: upnpClassStorageFolder,
			}),
			// "Folders" sibling container — emitted alongside All
			// Tracks per PR #316's folder-hierarchy work. Lets users
			// navigate the on-disk folder structure rather than
			// scrolling a flat list. ChildCount = top-level folder
			// count + tracks-at-library-root count.
			DIDLForContainer(DIDLContainerOpts{
				ID: foldersRootObjectID, ParentID: "0", Title: "Folders",
				ChildCount: len(folderIndex.TopLevelFolderIDs) + len(folderIndex.TopLevelTrackIDs),
				UPnPClass:  upnpClassStorageFolder,
			}),
		}
		// Honour StartingIndex / RequestedCount on the root too — strict
		// control points that probe with RequestedCount=1 (chunked
		// validation scans) would otherwise receive more elements than
		// requested. Same clamp the other arms use.
		lo, hi := clampPage(len(rootContainers), browse.StartingIndex, browse.RequestedCount)
		didlElements = rootContainers[lo:hi]
		numberReturned = len(didlElements)
		totalMatches = len(rootContainers)

	case foldersRootObjectID:
		// "Folders" drill-down — emit top-level folder containers +
		// any tracks that sit at the library root without a folder
		// prefix. Both are immediate children of the synthetic Folders
		// root container.
		folderIndex = fc.get()
		didlElements = browseFolderChildren(
			folderIndex,
			folderIndex.TopLevelFolderIDs,
			folderIndex.TopLevelTrackIDs,
			foldersRootObjectID,
			browse,
			emit,
			ua,
		)
		numberReturned = len(didlElements)
		totalMatches = len(folderIndex.TopLevelFolderIDs) + len(folderIndex.TopLevelTrackIDs)

	case allTracksObjectID:
		tracks := lib.ListTrackInfos()
		// Apply pagination per the SOAP Browse arguments via the shared
		// clamp (uint64-safe; a RequestedCount of 0 is maxCDSPage). See
		// clampPage.
		startIdx, endIdx := clampPage(len(tracks), browse.StartingIndex, browse.RequestedCount)
		slice := tracks[startIdx:endIdx]
		didlElements = make([]string, 0, len(slice))
		for _, t := range slice {
			// Pass `allTracksObjectID` ("1") as the parentID so the
			// emitted `<item parentID="1">` reflects the actual
			// container the items live in (PR #309). Strict
			// controllers use the parentID to resolve the
			// container→item relationship; pre-PR the hardcoded
			// "0" caused mconnect Lite to refuse to render the
			// children even though Browse returned 121 items. The
			// PR-pending change to numeric ObjectID also flips
			// this parentID in lockstep so the parent/child IDs
			// remain consistent.
			didlElements = append(didlElements, DIDLForTrack(t.toDIDLOpts(serverURL, ua, allTracksObjectID, emit.albumArt)))
		}
		numberReturned = len(slice)
		totalMatches = len(tracks)

	default:
		// Could be a hashed folder ObjectID. Build the index now
		// (deferred from the top of the function per Gemini HIGH on
		// PR #317 — saves the O(N) walk on every All Tracks browse).
		folderIndex = fc.get()
		if node, ok := folderIndex.Folders[browse.ObjectID]; ok {
			didlElements = browseFolderChildren(
				folderIndex,
				node.ChildFolderIDs,
				node.ChildTrackIDs,
				node.ObjectID,
				browse,
				emit,
				ua,
			)
			numberReturned = len(didlElements)
			totalMatches = len(node.ChildFolderIDs) + len(node.ChildTrackIDs)
			break
		}
		// A valid TRACK ObjectID (a leaf) has no direct children — the
		// spec-correct DirectChildren response is an EMPTY list, not a
		// NoSuchObject fault (which strict control points may treat as a
		// session error rather than "leaf has no children"). Fall through
		// with an empty DIDL (numberReturned/totalMatches stay 0).
		if _, ok := folderIndex.LookupTrack(browse.ObjectID); ok {
			break
		}
		logBrowseFault(browse, UPnPErrNoSuchObject)
		writeSOAPFault(w, UPnPErrNoSuchObject)
		return
	}

	// (BrowseMetadata short-circuited above the BrowseDirectChildren
	// switch — see the dedicated branch near the top of this
	// function. Per Gemini MAJOR + CodeRabbit MAJOR on PR #310
	// round-1, handling BrowseMetadata BEFORE the switch avoids
	// building the per-track DIDL slice on every drill-down
	// handshake.)

	didlLite := WrapDIDLLite(didlElements...)
	innerXML := fmt.Sprintf(
		`<Result>%s</Result><NumberReturned>%d</NumberReturned><TotalMatches>%d</TotalMatches><UpdateID>1</UpdateID>`,
		escapeXMLText(didlLite), numberReturned, totalMatches,
	)
	body2 := SOAPResponseEnvelope(ContentDirectoryServiceType, "Browse", innerXML)

	// Diagnostic logging — response side. Logged alongside the
	// request-side entry above so an operator scanning serve.log
	// for a specific controller's behaviour can correlate
	// (ObjectID, BrowseFlag) → (NumberReturned, TotalMatches,
	// didlBytes) within ~adjacent lines. Per Gemini consult
	// 2026-05-28.
	logBrowseResponse(browse, numberReturned, totalMatches, len(body2))

	w.Header().Set("Content-Type", SOAPContentType)
	w.Header().Set(SOAPResponseHeader, "")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body2)
}

// handleSearch processes a SOAP Search request — the CDS:1 action that
// lets control points (BubbleUPnP, Linn Kazoo) run a free-text query
// instead of fold-navigating. The SearchCriteria expression is parsed
// for its quoted search term(s) (see searchCriteriaTerms), which feed
// the library's FTS-backed SearchTrackInfos; the result set is paginated
// via the same clampPage helper Browse uses and emitted as a DIDL-Lite
// item list. ContainerID is accepted but ignored — we search the whole
// library regardless of the container the controller scopes from (our
// CDS surface is flat enough that container-scoped search would add
// complexity for no user benefit).
//
// Degradation, never fault: an unparseable / empty / class-only
// criteria yields zero matches (NumberReturned=0) rather than a SOAP
// fault, so a controller that sends an exotic expression sees an empty
// result rather than an error that might abort its session.
func handleSearch(w http.ResponseWriter, r *http.Request, lib LibrarySource, emit didlEnv) {
	serverURL := emit.serverURL
	r.Body = http.MaxBytesReader(w, r.Body, maxSOAPBodyBytes)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeSOAPFault(w, UPnPErrActionFailed)
		return
	}
	var env searchEnvelope
	if err := xml.Unmarshal(body, &env); err != nil {
		writeSOAPFault(w, UPnPErrInvalidArgs)
		return
	}
	search := env.Body.Search
	ua := r.Header.Get("User-Agent")
	logSearchRequest(r.RemoteAddr, search, ua)

	term := searchCriteriaTerms(search.SearchCriteria)
	var matches []TrackInfo
	if term != "" {
		matches = lib.SearchTrackInfos(r.Context(), term)
	}
	total := len(matches)
	startIdx, endIdx := clampPage(total, search.StartingIndex, search.RequestedCount)
	slice := matches[startIdx:endIdx]

	didlElements := make([]string, 0, len(slice))
	for _, t := range slice {
		// Emit each hit with a coherent parentID — the deterministic
		// folder ObjectID of the track's parent directory, same shape as
		// the BrowseMetadata track branch — so a controller can navigate
		// from a search result back into the Folders hierarchy.
		parentID := FolderObjectID(relParentDirFromRelPath(t.RelativePath))
		didlElements = append(didlElements, DIDLForTrack(t.toDIDLOpts(serverURL, ua, parentID, emit.albumArt)))
	}
	numberReturned := len(slice)

	didlLite := WrapDIDLLite(didlElements...)
	innerXML := fmt.Sprintf(
		`<Result>%s</Result><NumberReturned>%d</NumberReturned><TotalMatches>%d</TotalMatches><UpdateID>1</UpdateID>`,
		escapeXMLText(didlLite), numberReturned, total,
	)
	body2 := SOAPResponseEnvelope(ContentDirectoryServiceType, "Search", innerXML)
	logSearchResponse(numberReturned, total, len(body2))

	w.Header().Set("Content-Type", SOAPContentType)
	w.Header().Set(SOAPResponseHeader, "")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body2)
}

// searchCriteriaTerms extracts the free-text search term(s) from a UPnP
// SearchCriteria expression. UPnP criteria look like:
//
//	dc:title contains "blue train"
//	(upnp:class derivedfrom "object.item.audioItem") and (dc:title contains "miles")
//	upnp:artist contains "davis" or dc:creator contains "davis"
//	*                                  (everything — unsupported here)
//
// We pull every double-quoted literal that is NOT a UPnP class URN
// (those carry "object." and are structural, not search text), join
// them with spaces, and hand the result to the FTS layer — which does
// its own tokenisation, metacharacter stripping, and quoted-phrase
// construction (manifest.buildFTSMatchExpr). This deliberately ignores
// the field names and boolean operators: our index is a single
// title+artist+album FTS column, so "match any quoted text against the
// track's metadata" is the honest behaviour. Bare "*" and criteria with
// no usable quoted text return "" (→ zero matches, not a fault).
func searchCriteriaTerms(criteria string) string {
	criteria = strings.TrimSpace(criteria)
	if criteria == "" || criteria == "*" {
		return ""
	}
	quoted := extractQuotedStrings(criteria)
	terms := make([]string, 0, len(quoted))
	for _, q := range quoted {
		// Skip UPnP class URNs (the RHS of `upnp:class derivedfrom
		// "object.item..."`) — structural, not search text.
		if strings.Contains(q, "object.") {
			continue
		}
		if strings.TrimSpace(q) == "" {
			continue
		}
		terms = append(terms, q)
	}
	return strings.Join(terms, " ")
}

// extractQuotedStrings returns the contents of every double-quoted
// literal in s, honouring the UPnP backslash escape for an embedded
// quote (\"). Unterminated final quote is ignored. Pure / no I/O.
func extractQuotedStrings(s string) []string {
	var out []string
	var b strings.Builder
	inQuote := false
	escaped := false
	for _, r := range s {
		if !inQuote {
			if r == '"' {
				inQuote = true
				b.Reset()
			}
			continue
		}
		if escaped {
			b.WriteRune(r)
			escaped = false
			continue
		}
		switch r {
		case '\\':
			escaped = true
		case '"':
			out = append(out, b.String())
			inQuote = false
		default:
			b.WriteRune(r)
		}
	}
	return out
}

// logSearchRequest mirrors logBrowseRequest for the Search action,
// sharing identical attribute keys (remoteAddr, userAgent,
// startingIndex, requestedCount) so log aggregation can process Browse
// and Search dispatches uniformly. Container, criteria, filter, sort
// and the User-Agent are cut to dlnaLoggedFieldRunes. The response
// line does not repeat the criteria or the container.
func logSearchRequest(remoteAddr string, s searchAction, ua string) {
	packageLogger.Info("Search request",
		slog.String("remoteAddr", remoteAddr),
		slog.String("containerID", truncateRunes(s.ContainerID, dlnaLoggedFieldRunes)),
		slog.String("searchCriteria", truncateRunes(s.SearchCriteria, dlnaLoggedFieldRunes)),
		slog.String("filter", truncateRunes(s.Filter, dlnaLoggedFieldRunes)),
		slog.Uint64("startingIndex", uint64(s.StartingIndex)),
		slog.Uint64("requestedCount", uint64(s.RequestedCount)),
		slog.String("sortCriteria", truncateRunes(s.SortCriteria, dlnaLoggedFieldRunes)),
		slog.String("userAgent", truncateRunes(ua, dlnaLoggedFieldRunes)),
	)
}

// logSearchResponse records the page the Search returned. The request
// line already carries the criteria and the container.
func logSearchResponse(numberReturned, totalMatches, responseBytes int) {
	packageLogger.Info("Search response",
		slog.Int("numberReturned", numberReturned),
		slog.Int("totalMatches", totalMatches),
		slog.Int("responseBytes", responseBytes),
	)
}

// logBrowseRequest emits an INFO-level structured log line at every
// `Browse` SOAP dispatch. Surfaces the action shape (ObjectID,
// BrowseFlag, pagination window, controller UA) so post-hoc analysis
// of `serve.log` can reconstruct what each controller asked for —
// load-bearing for diagnosing strict-controller behaviour (mPlayer
// Lite, Linn Kazoo) where the rendering UI silently drops items the
// CDS returns. Logged via the file-scope `packageLogger` (defined in
// server.go); INFO level so it lands in `serve.log` by default
// without requiring a debug-mode toggle.
//
// ObjectID, Filter, SortCriteria and the User-Agent are cut to
// dlnaLoggedFieldRunes. 100 runes covers every real-world UA we've
// observed (BubbleUPnP / 1-bit / Linn Kazoo / mPlayer Lite / Music
// Player Daemon X.Y.Z all fit comfortably). The response and fault
// lines keep the browse flag and the page counts; the request line
// already named the object.
//
// Truncate by rune count (NOT bytes) so a multi-byte UTF-8 codepoint
// can't be cut mid-character, which would corrupt the log line and
// produce invalid UTF-8 in downstream JSON parsers consuming the slog
// handler's output. Per CodeRabbit + Gemini on PR #312 round-1.
func logBrowseRequest(remoteAddr string, b browseAction, ua string) {
	packageLogger.Info("Browse request",
		slog.String("remoteAddr", remoteAddr),
		slog.String("objectID", truncateRunes(b.ObjectID, dlnaLoggedFieldRunes)),
		slog.String("browseFlag", b.BrowseFlag),
		slog.String("filter", truncateRunes(b.Filter, dlnaLoggedFieldRunes)),
		slog.Uint64("startingIndex", uint64(b.StartingIndex)),
		slog.Uint64("requestedCount", uint64(b.RequestedCount)),
		slog.String("sortCriteria", truncateRunes(b.SortCriteria, dlnaLoggedFieldRunes)),
		slog.String("userAgent", truncateRunes(ua, dlnaLoggedFieldRunes)),
	)
}

// logBrowseResponse emits the response-side companion to
// `logBrowseRequest`. Captures NumberReturned + TotalMatches (the
// fields strict controllers consult for pagination) + the actual
// response body size (so we can detect cases where mPlayer Lite
// expects a chunked / size-capped response and our 100 KB+
// envelope exceeds its parser threshold). Per Gemini consult.
func logBrowseResponse(b browseAction, numberReturned, totalMatches, responseBytes int) {
	packageLogger.Info("Browse response",
		slog.String("browseFlag", b.BrowseFlag),
		slog.Int("numberReturned", numberReturned),
		slog.Int("totalMatches", totalMatches),
		slog.Int("responseBytes", responseBytes),
	)
}

// logBrowseFault closes the request/response pairing for the SOAP-fault exits.
//
// `logBrowseRequest` fires unconditionally at dispatch, so every arm that
// returns without a matching response line leaves an ORPHAN request in the log
// — and an orphan reads like a hang, which is exactly the failure this
// instrumentation exists to tell apart from a clean "no such object". Strict
// controllers (mconnect / Kazoo class) lead every drill-down with
// BrowseMetadata, so these are the arms most likely to be under a microscope.
func logBrowseFault(b browseAction, errCode int) {
	packageLogger.Info("Browse fault",
		slog.String("browseFlag", b.BrowseFlag),
		slog.Int("upnpErrorCode", errCode),
	)
}

// browseFolderChildren emits DIDL for the immediate children of a
// folder-style container — sub-folder containers FIRST, then tracks
// (every reference MediaServer we've inspected uses this ordering;
// alphabetic mix would be acceptable too but would break browsing
// muscle memory for users coming from MiniDLNA / MinimServer).
//
// Pagination is applied via the same uint64-clamp shape the
// `all_tracks` case uses (defends against `RequestedCount = 0xFFFFFFFF`
// overflow on 32-bit builds). `parentID` is the ObjectID of the
// container these children are emitted UNDER — feeds the items' /
// containers' `<parentID>` attribute for strict-controller
// parent/child reconciliation.
func browseFolderChildren(
	folderIndex *FolderIndex,
	childFolderIDs []string,
	childTrackIDs []string,
	parentID string,
	browse browseAction,
	emit didlEnv,
	ua string,
) []string {
	serverURL := emit.serverURL
	total := len(childFolderIDs) + len(childTrackIDs)
	if total == 0 {
		return nil
	}
	// Shared pagination clamp (uint64-safe; a RequestedCount of 0 is maxCDSPage).
	startIdx, endIdx := clampPage(total, browse.StartingIndex, browse.RequestedCount)

	// Emit folder containers first, then tracks. Iterate the combined
	// index space directly so pagination cuts at the requested
	// boundary regardless of which side (folders / tracks) it lands
	// on.
	//
	// Lookup-failure handling (`continue` on `!ok`) is defensive-only —
	// `childFolderIDs` / `childTrackIDs` are produced by the SAME
	// `FolderIndex` instance passed in, so a missing entry would
	// indicate a contract violation in `BuildFolderIndex`. Silent skip
	// keeps the wire response well-formed under any such bug rather
	// than emitting a partial DIDL element that strict controllers
	// would refuse to parse. Per CodeRabbit on PR #317.
	out := make([]string, 0, endIdx-startIdx)
	folderCount := len(childFolderIDs)
	for i := startIdx; i < endIdx; i++ {
		if i < folderCount {
			id := childFolderIDs[i]
			node, ok := folderIndex.Folders[id]
			if !ok {
				continue
			}
			out = append(out, DIDLForContainer(DIDLContainerOpts{
				ID: node.ObjectID, ParentID: parentID, Title: node.Name,
				ChildCount: len(node.ChildFolderIDs) + len(node.ChildTrackIDs),
				UPnPClass:  upnpClassStorageFolder,
				ArtworkURL: folderArtworkURL(folderIndex, node, emit),
			}))
			continue
		}
		// Track entry.
		trackIdx := i - folderCount
		id := childTrackIDs[trackIdx]
		t, ok := folderIndex.LookupTrack(id)
		if !ok {
			continue
		}
		out = append(out, DIDLForTrack(t.toDIDLOpts(serverURL, ua, parentID, emit.albumArt)))
	}
	return out
}

// folderArtworkURL is the cover a folder CONTAINER advertises: the first
// direct child track (in the node's sorted-by-path order) that carries an
// ArtworkKey, composed against the request's server URL. Empty when the
// server does not mount the artwork route, when the folder holds no tracks
// directly (an artist folder whose children are album folders advertises
// nothing — there is no single cover to name), or when none of its tracks
// has a key. Direct children only, deliberately: climbing into sub-folders
// would make a multi-disc album's parent inherit disc 1's cover by accident
// of sort order, and "the folder's own tracks" is the album-shaped case the
// Folders axis exists for. First-non-empty rather than a frequency count —
// tracks in one folder overwhelmingly share one key, the order is
// deterministic, and the cost is O(children) per emitted container.
func folderArtworkURL(folderIndex *FolderIndex, node FolderNode, emit didlEnv) string {
	if !emit.albumArt {
		return ""
	}
	return ArtworkURLFor(emit.serverURL, folderIndex.artworkKeyFor(node))
}

// maxCDSPage is the most entries one Browse or Search response returns.
// A RequestedCount of 0, or anything larger, is this many. 1000 is the
// largest count a measured control point asks for in one request
// (BubbleUPnP and foobar2000 playlist browse; JRiver's chunk is about
// the same). The bridge ingest and the 1-bit app ask for 200, and
// BubbleUPnP's folder browse asks for 16 then 500, so those requests
// come back whole. A 50,000-track page was a 43 MiB body and about
// 406 MiB of allocation; a page of 1000 is about a fiftieth of that.
// TotalMatches stays the full set.
const maxCDSPage = 1000

// clampPage computes the [lo, hi) slice window for a Browse or Search
// response honouring the SOAP StartingIndex / RequestedCount pagination
// arguments. A RequestedCount of 0, or one past maxCDSPage, is clipped
// to maxCDSPage. The caller still reports TotalMatches as the full set.
//
// Bound arithmetic runs in uint64 to defend against the int(uint32)
// overflow a renderer could trigger with RequestedCount = 0xFFFFFFFF
// (startIdx + int(count) → negative endIdx → slice panic on 32-bit
// builds). The returned ints are guaranteed in [0, total]. Per
// CodeRabbit Major on PR #303 — extracted so the root / All Tracks /
// folder-children arms share ONE implementation and can't drift.
func clampPage(total int, startingIndex, requestedCount uint32) (lo, hi int) {
	if requestedCount == 0 || requestedCount > maxCDSPage {
		requestedCount = maxCDSPage
	}
	n := uint64(total)
	startU := uint64(startingIndex)
	if startU > n {
		startU = n
	}
	endU := n
	if requestedCount > 0 {
		reqU := uint64(requestedCount)
		if reqU > n-startU {
			reqU = n - startU
		}
		endU = startU + reqU
	}
	return int(startU), int(endU)
}

// writeSOAPFault writes a SOAPFault response with the given UPnP error
// code and HTTP status 500 (per SOAP 1.1 spec for fault responses).
func writeSOAPFault(w http.ResponseWriter, code int) {
	w.Header().Set("Content-Type", SOAPContentType)
	w.Header().Set(SOAPResponseHeader, "")
	w.WriteHeader(http.StatusInternalServerError)
	_, _ = w.Write(SOAPFaultEnvelope(code))
}

// -----------------------------------------------------------------------------
// Test affordance — minimal in-memory LibrarySource impl
// -----------------------------------------------------------------------------

// StaticLibrary is an in-memory LibrarySource for tests + future use cases
// where the library is short-lived (e.g., a Phase 0 spike server). Not
// the production bridge adapter — that lives in cmd/bridge/main.go and
// queries manifest.Store directly.
//
// Exported (not test-only) so other internal/dlna tests and the eventual
// spike-script integration can use it without re-defining a synthetic
// LibrarySource per call site.
type StaticLibrary struct {
	Tracks []TrackInfo
	// Gen is the library generation surfaced via `Generation()`. A
	// StaticLibrary is immutable in normal use, so the default 0 is
	// fine (the folder-index cache builds once and reuses); tests that
	// mutate `Tracks` to simulate a rescan bump `Gen` to invalidate.
	Gen uint64
}

// Generation returns the static library's generation counter.
func (s *StaticLibrary) Generation() uint64 { return s.Gen }

// ListTrackInfos returns a stable-order slice of all tracks. Returns
// a defensive copy so callers can't mutate the internal slice.
func (s *StaticLibrary) ListTrackInfos() []TrackInfo {
	out := make([]TrackInfo, len(s.Tracks))
	copy(out, s.Tracks)
	return out
}

// TrackCount returns the number of tracks without copying the slice.
func (s *StaticLibrary) TrackCount() int { return len(s.Tracks) }

// SearchTrackInfos does a case-insensitive substring scan over title /
// artist / album. Fine for the in-memory fixture scale; the production
// adapter uses the FTS5 index instead.
func (s *StaticLibrary) SearchTrackInfos(_ context.Context, query string) []TrackInfo {
	return filterTrackInfosBySubstring(s.Tracks, query)
}

// filterTrackInfosBySubstring returns the tracks whose title, artist, or
// album contains the query as a case-insensitive substring, preserving
// input order. An empty / whitespace query returns nil (no matches).
// Shared by the in-memory LibrarySource fixtures; the production adapter
// uses the SQLite FTS5 index rather than this linear scan.
func filterTrackInfosBySubstring(tracks []TrackInfo, query string) []TrackInfo {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return nil
	}
	var out []TrackInfo
	for _, t := range tracks {
		if strings.Contains(strings.ToLower(t.Title), q) ||
			strings.Contains(strings.ToLower(t.Artist), q) ||
			strings.Contains(strings.ToLower(t.Album), q) {
			out = append(out, t)
		}
	}
	return out
}

// GetTrackInfo returns the track with the given TrackID, or
// (zero-value, false) if not found. O(n) scan — acceptable at the
// scale this stub is used (test fixtures + spike scripts).
func (s *StaticLibrary) GetTrackInfo(trackID string) (TrackInfo, bool) {
	for _, t := range s.Tracks {
		if t.TrackID == trackID {
			return t, true
		}
	}
	return TrackInfo{}, false
}

func (s *StaticLibrary) CheckDataDir(string) error { return nil } // it knows no data directory

// staticServerURL is a default `serverURLFunc` for tests / spike use.
// Production code passes a closure that reads `"http://" + r.Host`.
func staticServerURL(url string) func(r *http.Request) string {
	return func(r *http.Request) string {
		if url != "" {
			return url
		}
		return "http://" + r.Host
	}
}
