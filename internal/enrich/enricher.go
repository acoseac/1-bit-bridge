package enrich

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
	"github.com/acoseac/1-bit-bridge/internal/ctxerr"
	"github.com/acoseac/1-bit-bridge/internal/enrichgate"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/logging"
	"github.com/acoseac/1-bit-bridge/internal/lrucache"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/metrics"
)

var logger = logging.Component("enricher")

// isValidMBID reports whether s is a well-formed MusicBrainz UUID. An
// embedded MUSICBRAINZ_ALBUMID tag is attacker-influenceable — it comes
// straight from the file's tags via stringOf (which only trims) and flows
// into the artwork-cache FILE PATH (ArtworkCachePath -> filepath.Join) and
// outbound CAA/Atlas URLs, so it MUST be validated before use. The
// /v1/artwork read handler already guards the identical value with the same
// UUID shape (api/artwork.go mbidPattern) "to prevent traversal and
// filesystem abuse"; this mirrors that guard on the enricher write side.
// Kept independent of the api package on purpose — the dependency direction
// is api -> enrich, so enrich must not import api.
//
// The shape is manifest.IsValidMBID's, the one the version-stale merge reads
// a file's id by: what this refuses and replaces, the merge reads as no id,
// so it keeps the replacement (backlog B188). It was a copy of the pattern
// until then.
func isValidMBID(s string) bool { return manifest.IsValidMBID(s) }

// IsValidMBID is isValidMBID exported for the WRITE sides outside this
// package, the same reason api.IsValidBookletMBID is exported: the value
// is the LEADING component of ArtworkCachePath's filepath.Join, and
// writeArtworkAtomicStream does os.MkdirAll(filepath.Dir(path)) — so a
// traversing value CREATES its own parent directories rather than
// failing.
//
// The caller that needs it is cmd/bridge's atlasCoverRefetcher, which
// receives an MBID chosen by the ATLAS UPSTREAM (the harvest results
// page), not by this bridge — the one ArtworkCachePath caller whose
// input no entry point had validated. Every other caller in this package
// validates at entry (tags, MB search, release-group, AcoustID).
func IsValidMBID(s string) bool { return isValidMBID(s) }

// maxLoggedValueLen bounds an untrusted value written to logs so a hostile
// tag can't flood the log. slog already quotes + escapes control chars in the
// value, so this only handles length.
const maxLoggedValueLen = 96

// truncateForLog bounds s to maxLoggedValueLen bytes at a UTF-8 rune boundary
// (never emitting a split sequence) with a marker appended when it was cut.
func truncateForLog(s string) string {
	if len(s) <= maxLoggedValueLen {
		return s
	}
	cut := maxLoggedValueLen
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "...(truncated)"
}

// Enricher is a long-running worker that pulls un-enriched tracks from
// the manifest store, looks them up against MusicBrainz / Deezer, caches
// artwork locally, and writes the enriched data back.
type Enricher struct {
	store  *manifest.Store
	mb     *MusicBrainzClient
	caa    *CoverArtClient
	itunes *ITunesClient // optional; nil disables the iTunes fallback
	deezer *DeezerClient

	// premiumCovers, when set, is tried BEFORE the CAA chain in
	// ensureArtworkCached — an authenticated Atlas fetch that yields the
	// cross-source premium canonical (Qobuz/Tidal-grade) when one exists,
	// caching it under the same path the CAA chain would use so /v1/artwork
	// serves it with zero iOS change. Wired at startup (cmd/bridge) only when
	// the Phase-H harvest credential store is available; nil = CAA-only
	// enrichment (the default).
	premiumCovers PremiumCoverFetcher

	// enabled and deezerEnabled are the live predicates for enrich.enabled
	// and enrich.deezerEnabled (WithEnabled, WithDeezerEnabled); nil means
	// on. See switch.go.
	enabled       func() bool
	deezerEnabled func() bool
	// switchEvery is how far apart the switches' contexts ask them, which
	// cancels a request on the wire; zero is enrichgate.Interval, a second.
	// A send and a write ask the switch themselves, whatever this is. A test
	// seam: a test that sets an hour shows a refusal is the gate's alone.
	switchEvery time.Duration

	// acoustic is the fingerprint verdict source. Nil (the default) means
	// acoustic fingerprinting is off, exactly like a nil premiumCovers.
	acoustic AcousticLookup
	// acousticEnabled is the optional LIVE on/off predicate; nil means
	// "wired == enabled" (see WithAcousticEnabled).
	acousticEnabled func() bool

	// CacheDir is the root where the cached JPEGs live. Album covers go
	// in <CacheDir>/<mbid>-<size>.jpg (see ArtworkCachePath); artist
	// images go in <CacheDir>/artist-<mbid>.jpg (see ArtistImagePath).
	//
	// **Same-partition requirement (best-effort, fallback-safe)**:
	// `linkOrCopy` uses `os.Link` to deduplicate identical JPEG
	// payloads across MBID + name-keyed entries — hard links only
	// work within one filesystem partition. The atomic-write
	// helper uses `os.CreateTemp(filepath.Dir(path), …)` so the
	// temp file is co-located with the final destination ON THE
	// SAME PARTITION by construction; that part is structural.
	// What's NOT structural: a future operator mounting
	// `<CacheDir>` itself across two partitions (e.g. symlinking
	// `<CacheDir>/portraits` to a different volume from
	// `<CacheDir>/covers`) would break the link path silently —
	// the writeArtworkAtomic copy fallback covers that case
	// cleanly, but operators benefit from knowing the design
	// expects a single-partition layout.
	CacheDir string

	// MBMinInterval is the minimum gap between MusicBrainz requests.
	// DERIVED from the MusicBrainzClient's base URL at construction, not a
	// fixed value: PublicMBMinInterval (1.1s, headroom over MB's anonymous
	// 1/s limit) against musicbrainz.org, SelfHostedMinInterval (150ms)
	// against an operator's own mirror. See pacing.go.
	MBMinInterval time.Duration
	// CAAMinInterval is the minimum gap between Cover Art Archive
	// requests. Derived the same way from the CoverArtClient's base:
	// PublicCAAMinInterval (500ms — CAA is more forgiving than MB but we
	// stay polite) against coverartarchive.org, SelfHostedMinInterval
	// against a mirror.
	CAAMinInterval time.Duration
	// ITunesMinInterval is the minimum gap between iTunes Search API
	// requests. Apple's unwritten convention is ~20 req/min; 3s sits
	// well under that. Only consulted when CAA misses and an iTunes
	// client was passed to NewEnricher.
	ITunesMinInterval time.Duration
	// DeezerMinInterval is the minimum gap between Deezer requests.
	// Deezer's unauth limit is ~50 req / 5s; 120ms is well under that.
	DeezerMinInterval time.Duration

	// BatchLimit is the maximum number of un-enriched tracks processed
	// per wakeup. Keeps the worker responsive to cancellation.
	BatchLimit int

	// PortraitPageLimit is how many rows' deferred portrait lookups a turn
	// reads (backlog B761); zero is defaultPortraitPageLimit.
	PortraitPageLimit int

	// CoverSize is the pixel tier NEW cover fetches request from
	// CAA/Atlas (250/500/1200 — CAA's native tiers). Zero falls back to
	// DefaultCoverSize via coverSize(), so an Enricher constructed
	// field-by-field in tests keeps working. Existing covers cached at
	// another tier are never re-fetched (ensureArtworkCached counts any
	// supported size as cached); /v1/artwork's size ladder serves
	// whichever tier exists.
	CoverSize int

	// PollInterval is how long to wait between empty-batch checks.
	PollInterval time.Duration

	// reports is one failure streak per upstream. The log level never
	// decides whether a track is retried or stamped.
	reports *upstreamReports

	// albumCache memoizes (artist, album) → albumResolution so tracks
	// on the same album share a single MB round-trip. Bounded LRU
	// (capacity albumCacheCap) so a long-running enricher on a
	// multi-decade library can't grow the working set indefinitely.
	// Stores both the release MBID and — when MB returned one — the
	// release-group MBID so the CAA release-group fallback doesn't
	// need a second MB lookup.
	albumCache *lrucache.Cache[string, albumResolution]

	// releaseGroupCache memoizes releaseMBID → releaseGroupMBID for
	// the embedded-MBID path where no SearchRelease happened. Keyed
	// on the release MBID alone; negative results cache as the empty
	// string so sibling tracks don't re-query a release that
	// genuinely has no release-group association. Bounded at
	// releaseGroupCacheCap.
	releaseGroupCache *lrucache.Cache[string, string]

	// artistCache memoizes artist-name → ArtistMBID so sibling tracks
	// by the same artist share the lookup + image-fetch. Bounded at
	// artistCacheCap.
	artistCache *lrucache.Cache[string, string]

	// deezerNegCache remembers a name done for good per artist MBID and
	// name key (`<mbid>\x00<artistNameKey>`, backlog B761: a blank or
	// other name of the artist is no miss of this one) so sibling tracks
	// don't each re-query; the store's account keeps it across restarts.
	// Lookup is presence-only via `Has` (a sibling-track read doesn't
	// promote the negative entry to MRU and outlive a positive Deezer
	// re-fetch). Bounded at deezerNegCacheCap — highest-fanout of
	// the four because every artist Deezer doesn't have ends up here.
	deezerNegCache *lrucache.Cache[string, struct{}]

	// progress counters exposed via ScanState.
	done    atomic.Int64
	skipped atomic.Int64

	// onOutcome, nil in production, hears each track's outcome once its
	// pass has made the outcome's writes (SetOnOutcomeForTest).
	onOutcome func(path string, o Outcome)
	// onIdle and onWake, nil in production, hear Run begin a wait between
	// its turns and a wake notification end one (SetOnIdleForTest,
	// SetOnWakeForTest). Set before Run starts.
	onIdle, onWake func()
	// now is the lookups' accounts' clock, nil for time.Now
	// (SetClockForTest); wake is WithWake's source of the channel that ends
	// Run's wait. Both set before Run starts (backlog B761).
	now  func() time.Time
	wake func() <-chan struct{}
	// storedIDs is the pass over the artist ids the old lookup stored wrong, nil
	// where none is wired (WithStoredArtistIDs, backlog B1911b).
	storedIDs *storedIDPass

	// skipReasons counts markSkipped calls per bounded reason key. The
	// keys are the skipReason* constants ONLY — never a formatted error
	// string, which would make the map unbounded in cardinality (a
	// per-host MB error message would mint a fresh key each time). The
	// variable detail rides the log line instead.
	skipReasonsMu sync.Mutex
	skipReasons   map[string]int64

	// caaFallbackHits counts how often the release-group fallback salvaged
	// an artwork fetch that the release-level lookup missed. Exposed as a
	// plain counter today; may surface on the admin stats page in v1.2.
	caaFallbackHits atomic.Int64

	// itunesFallbackHits counts how often the iTunes Search fallback
	// salvaged an artwork fetch that both CAA paths (release + release-
	// group) missed. Same exposure plan as caaFallbackHits.
	itunesFallbackHits atomic.Int64
}

// albumResolution bundles the release + release-group MBIDs that
// SearchRelease returns. Stored in albumCache so sibling tracks share
// both values.
type albumResolution struct {
	ReleaseMBID      string
	ReleaseGroupMBID string
}

// Cache size ceilings for the four enricher memoization caches.
// Sized to comfortably cover a 50k-track library on a Pi-class host:
// at ~200 B per entry the worst case is ~10 MB per cache (~40 MB
// aggregate), well below process headroom and finite for the
// long-running enricher loop. Pre-allocated map capacity at
// construction so the bulk-ingestion phase of a 50k-track scan
// doesn't trigger Go map bucket resizing mid-flight.
const (
	albumCacheCap        = 50_000
	releaseGroupCacheCap = 50_000
	artistCacheCap       = 50_000
	deezerNegCacheCap    = 100_000
)

// NewEnricher wires a store + MB/CAA/Deezer clients + cache dir into a
// worker. Sensible defaults applied if the numeric fields are zero.
// Deezer can be nil — artist-image lookup is simply skipped in that
// case.
func NewEnricher(store *manifest.Store, mb *MusicBrainzClient, caa *CoverArtClient, deezer *DeezerClient, cacheDir string) *Enricher {
	// The MB/CAA pacing comes FROM the clients, so it tracks the host each is
	// actually pointed at (see pacing.go). A nil client keeps the public
	// interval — it is only reachable from tests, and the safe direction for a
	// missing client is the slow one. iTunes and Deezer are always the public
	// third-party services, so their intervals stay fixed here.
	mbInterval, caaInterval := PublicMBMinInterval, PublicCAAMinInterval
	if mb != nil {
		mbInterval = mb.MinInterval()
	}
	if caa != nil {
		caaInterval = caa.MinInterval()
	}
	e := &Enricher{
		store:             store,
		mb:                mb,
		caa:               caa,
		deezer:            deezer,
		CacheDir:          cacheDir,
		MBMinInterval:     mbInterval,
		CAAMinInterval:    caaInterval,
		ITunesMinInterval: 3 * time.Second,
		DeezerMinInterval: 120 * time.Millisecond,
		BatchLimit:        100,
		CoverSize:         DefaultCoverSize,
		PollInterval:      15 * time.Second,
		albumCache:        lrucache.New[string, albumResolution](albumCacheCap),
		releaseGroupCache: lrucache.New[string, string](releaseGroupCacheCap),
		artistCache:       lrucache.New[string, string](artistCacheCap),
		deezerNegCache:    lrucache.New[string, struct{}](deezerNegCacheCap),
	}
	e.reports = newUpstreamReports()
	e.watchUpstreamAnswers()
	return e
}

// WithITunes attaches an iTunes Search client to the enricher. Used as
// a fallback artwork source when CAA returns 404 — most mainstream
// releases that CAA misses are present in iTunes, so this raises the
// artwork hit rate without changing the wire shape (the fetched bytes
// still cache under the MB-derived release MBID, and `/v1/artwork/{mbid}`
// continues to serve them transparently). Returns the receiver for
// fluent setup: `NewEnricher(...).WithITunes(itc)`.
func (e *Enricher) WithITunes(itc *ITunesClient) *Enricher {
	e.itunes = itc
	e.watchUpstreamAnswers()
	return e
}

// WithPremiumCovers attaches an authenticated Atlas premium-cover fetcher
// (Phase B). When set, ensureArtworkCached tries it BEFORE the CAA chain, so a
// release with a cross-source premium canonical (Qobuz/Tidal) caches the
// hi-res cover under the same MBID-keyed path /v1/artwork already serves —
// zero iOS change. Leave unset for CAA-only enrichment (the default). Returns
// the receiver for fluent setup.
func (e *Enricher) WithPremiumCovers(f PremiumCoverFetcher) *Enricher {
	e.premiumCovers = f
	return e
}

// Run loops until ctx is done, pulling un-enriched tracks and processing
// them in waves. Errors on individual tracks are logged but don't stop
// the loop.
//
// enrich.enabled is asked before each batch: off, the loop asks the store
// and the upstreams nothing, and asks the switch again after PollInterval,
// so turning it on takes effect within one. Each batch runs on the switch's
// context (enrichgate.CancelWhenOff), so turning it off stops the batch under
// way as a shutdown would: a request after the flip is refused at its send,
// an answer whose headers arrive after it is not taken, one on the wire is
// cancelled within a second (a cover whose body ended inside that second may
// be in the cache; nothing further goes out), and what the batch was
// enriching stays at enriched_at = 0 for the turn that follows the switch's.
// Off, or at the end, the stored artist ids' pass throws its list away: the
// library may change before the next turn (correctStoredIDs).
func (e *Enricher) Run(ctx context.Context) {
	defer e.storedIDs.drop()
	var report switchReport
	for {
		if ctx.Err() != nil {
			return
		}
		var wake <-chan struct{}
		if e.wake != nil {
			wake = e.wake()
		}
		on := e.on()
		report.note(on, e.deezerOn())
		pause := e.PollInterval
		if on {
			pause = e.turn(ctx)
		} else {
			e.storedIDs.drop()
		}
		if e.onIdle != nil {
			e.onIdle()
		}
		if !e.idle(ctx, pause, wake) {
			return
		}
	}
}

// runBatch enriches one batch on a context the switch cancels, or, where no
// track waits, takes a turn of the stored artist ids' pass, and returns how
// long Run waits before the next.
func (e *Enricher) runBatch(ctx context.Context) time.Duration {
	ctx, release := enrichgate.CancelWhenOff(ctx, e.on, e.switchEvery)
	defer release()
	batch, err := e.store.UnenrichedTracks(ctx, e.BatchLimit)
	if err != nil || len(batch) > 0 {
		// That pass's list is only as good as the library it was made from. A
		// track that waits changes it, and so can a scan in the long wait that
		// follows a failed listing.
		e.storedIDs.drop()
	}
	if err != nil {
		// A listing the shutdown or the switch stopped is not a failed one.
		if failure := ctxerr.WithoutCancellation(ctx, err); failure != nil {
			logger.Error("list unenriched", "err", failure)
		}
		return e.PollInterval
	}
	if len(batch) == 0 {
		return e.correctStoredIDs(ctx)
	}
	for i := range batch {
		if ctx.Err() != nil {
			break
		}
		e.enrichOne(ctx, &batch[i])
	}
	// Unconditional breather between batches.
	//
	// The MB/CAA pacers are NOT a substitute: they only sleep when a
	// network call is actually made, so a batch whose rows all resolve
	// from the LRU caches (or bail on an early check) completes in
	// milliseconds and immediately re-queries UnenrichedTracks. At the
	// old fixed 1.1s MB pace that was invisible; against a self-hosted
	// mirror at SelfHostedMinInterval it is not, and a batch that keeps
	// failing WITHOUT stamping enriched_at (the transient-error path)
	// would spin the DB as fast as the loop can turn.
	return interBatchPause
}

// interBatchPause is the floor on how often Run may re-poll the store. Small
// enough to be invisible against real enrichment work, large enough that a
// zero-progress batch cannot hot-spin.
const interBatchPause = 50 * time.Millisecond

// Done returns the number of tracks processed by this Enricher so far
// (the count resets when the process restarts; it's not persisted).
func (e *Enricher) Done() int64 { return e.done.Load() }

func (e *Enricher) enrichOne(ctx context.Context, t *manifest.Track) {
	// NOTE the ordering: the MBID scrub below runs BEFORE the
	// no-artist/album early return. It used to run after, so a file with a
	// crafted `musicbrainz_albumid` AND a blank artist or album tag was
	// markSkipped (which persists tags_json) with the hostile value intact
	// — and that persisted value is exactly what the booklet-cache writer
	// later consumed. Scrubbing first means every row that reaches storage
	// has been through the same validation (2026-07-20 review, F30).
	//
	// Defense-in-depth: reject a non-UUID embedded album MBID before it can
	// reach ArtworkCachePath / the CAA+Atlas URL builders. A crafted tag like
	// "../../evil" would otherwise escape cacheDir when writeArtworkAtomicStream
	// MkdirAll+renames. Treating it as ABSENT lets the track fall through to the
	// normal name-based search path below — identical to a file that carried no
	// MBID tag at all, so there is no new match-quality risk (that path already
	// exists). See isValidMBID.
	if t.MusicBrainzAlbumID != "" && !isValidMBID(t.MusicBrainzAlbumID) {
		// Bound the untrusted tag value before logging: the length cap defends
		// against log flooding from a hostile tag, and slog's text + JSON
		// handlers already escape control chars / newlines in string values
		// (CWE-117 log-injection defense). Pass the raw truncated value rather
		// than a pre-quoted %q form so the handler quotes exactly once, not
		// twice. (Gemini #491)
		logger.Warn("ignoring non-UUID embedded album MBID", "path", t.Path, "value", truncateForLog(t.MusicBrainzAlbumID))
		t.MusicBrainzAlbumID = ""
	}

	// Skip tracks that have no artist+album info to search by. Mark them
	// done anyway so we don't poll them forever. Runs AFTER the scrub above
	// so the persisted row can't retain an unvalidated MBID.
	if t.Artist == "" || t.Album == "" {
		// Nothing to search MusicBrainz by — this is the population acoustic
		// fingerprinting exists for, so consult it before giving up.
		m, outcome := e.applyAcousticFallback(ctx, t)
		if outcome == acousticApplied {
			// The fingerprint supplied an artist; fall through so the artist
			// image, the album ladder and MarkEnriched all run as normal.
			// Deliberately NOT a separate write path: everything downstream
			// treats a fingerprint-derived artist exactly like a tag-derived
			// one, which is what keeps the fallback from growing its own
			// half-parallel copy of enrichOne.
			e.enrichWithRecoveredArtist(ctx, t, m)
			return
		}
		e.markSkipped(ctx, t, acousticSkipReason(e, outcome, skipReasonNoSearchTerms),
			"no artist/album to search by")
		return
	}

	// If the file already carried an MBID, we don't need to search — just
	// try to grab artwork for it. The release-group MBID for the CAA
	// fallback gets resolved lazily in `ensureArtworkCached` only if the
	// release-level fetch misses, so files that hit on the first try
	// don't pay the extra MB round-trip.
	albumMBID := t.MusicBrainzAlbumID
	var rgMBID string
	if albumMBID == "" {
		// Cache by every input the ladder reads, so sibling tracks on the
		// same album share one MB call and two DIFFERENT albums never do.
		// See releaseCacheKey.
		key := releaseCacheKey(t.Artist, t.AlbumArtist, t.Album)
		if res, ok := e.albumCache.Get(key); ok {
			metrics.RecordMBCache("album", true)
			albumMBID = res.ReleaseMBID
			rgMBID = res.ReleaseGroupMBID
		} else {
			metrics.RecordMBCache("album", false)
			// Honor ctx during the pacer so SIGTERM doesn't sit
			// blocked for up to MBMinInterval per in-flight track.
			// `enrichOne` is void; bare return on shutdown matches the
			// existing `if ctx.Err() != nil { return }` shape below.
			res, err := e.searchReleaseWithFallbacks(ctx, t)
			if err != nil {
				// Shutdown cancellation looks like an MB error; don't
				// poison the skipped-cache or mark the track so a
				// future run can retry it normally. Nor a switch's
				// refusal, which MusicBrainz's client answers whatever
				// context it is handed (enrichgate.Refused): no answer.
				if ctx.Err() != nil || enrichgate.Refused(err) != nil {
					return
				}
				e.logUpstream(upstreamMusicBrainz, "MB search", err, "artist", t.Artist, "album", t.Album)
				if IsTransient(err) {
					// Network blip, 5xx, 429, or timeout — leave
					// `enriched_at` at 0 so the next pass picks
					// this track up again. PR #N: pre-fix, a 30-
					// second MusicBrainz outage permanently
					// poisoned every track currently being enriched
					// because every error went straight to
					// `markSkipped`. Persistent failures (404, JSON
					// decode, schema drift) still skip — those are
					// guaranteed to fail every retry and would loop
					// the worker indefinitely.
					//
					// CRITICAL: do NOT populate albumCache on a
					// transient error (qodo + gemini bot review on
					// PR #N). If we cached an empty resolution
					// here, the next iteration of the worker loop
					// would see a cache hit, fall into the
					// "albumMBID == \"\"" branch below, and call
					// `markSkipped(t, "no MB match")` — defeating
					// the entire transient-retry mechanism. Sibling
					// tracks on the same album DO re-query MB on
					// the next pass, but the per-process MB pacer
					// (1.1s) keeps the load polite. Acceptable
					// trade-off; preserving retry-ability is the
					// load-bearing contract this PR adds.
					return
				}
				// Persistent failure: cache the empty resolution so
				// sibling tracks on the same album don't re-hammer
				// MB with the same guaranteed-fail query (e.g.
				// schema drift, decode error). The cache is
				// process-local; restart clears it.
				e.albumCache.Set(key, albumResolution{})
				e.markSkipped(ctx, t, skipReasonMBError, err.Error())
				return
			}
			resolution := albumResolution{}
			// Validate the SEARCH RESULT, not just the embedded tag. Both
			// feed ArtworkCachePath / the CAA+Atlas URL builders, and the
			// MB base URL is operator-configurable (musicbrainz / atlas /
			// custom), so a hostile or misconfigured endpoint is a real
			// input channel — the tag-side scrub above does not cover it.
			// A rejected value is treated as "no match", which is the same
			// state a genuine miss produces (2026-07-20 review, F30).
			// Rejections are logged, matching resolveReleaseGroupMBID's
			// existing warning. Silence here made the two paths asymmetric
			// and, given the stated threat model (operator-configurable
			// endpoint), removed the only signal that an upstream is
			// serving garbage — the track would just look like an ordinary
			// no-match. Bounded + raw-valued per the CWE-117 note above.
			if res != nil {
				if isValidMBID(res.MBID) {
					resolution.ReleaseMBID = res.MBID
				} else if res.MBID != "" {
					logger.Warn("ignoring non-UUID release MBID from search",
						"artist", t.Artist, "album", t.Album, "value", truncateForLog(res.MBID))
				}
				if isValidMBID(res.ReleaseGroupMBID) {
					resolution.ReleaseGroupMBID = res.ReleaseGroupMBID
				} else if res.ReleaseGroupMBID != "" {
					logger.Warn("ignoring non-UUID release-group MBID from search",
						"artist", t.Artist, "album", t.Album, "value", truncateForLog(res.ReleaseGroupMBID))
				}
			}
			albumMBID = resolution.ReleaseMBID
			rgMBID = resolution.ReleaseGroupMBID
			e.albumCache.Set(key, resolution)
		}
		// Propagate to the track whether we hit cache or searched fresh.
		if albumMBID != "" {
			t.MusicBrainzAlbumID = albumMBID
		}
	}

	// Without a MusicBrainz match we'd normally markSkipped and bail
	// — but the scanner may have already stamped t.ArtworkMBID with a
	// `local-<sha256>` sentinel pulled from embedded ID3 APIC art or
	// a folder-level cover.jpg. That's exactly the obscure-album case
	// this fallback was designed to cover (no MB record but the user
	// curated artwork locally). Falling through here lets
	// resolveArtist below still fetch the artist image, and the
	// MarkEnriched at the bottom stamps the track done so the worker
	// doesn't loop on it. Without this relaxation, the local-artwork
	// feature would silently fail to fix the very case it targets.
	if albumMBID == "" {
		// Resolve the ARTIST before giving up on the album. The two halves are
		// independent — the artist search is a different, much more reliable
		// query (30-190ms and a far smaller candidate space than the release
		// search) — and this branch is not rare: a release-search miss used to
		// cost the track its artist MBID and artist image too, purely as
		// collateral. On the production library that was roughly half the
		// tracks losing an artist portrait for a reason unrelated to the artist.
		//
		// Same error contract as the success path below: a TRANSIENT MB failure
		// returns non-nil, and we return WITHOUT stamping so the worker retries
		// this track on the next batch. Persistent misses return nil and fall
		// through to markSkipped, which persists whatever resolveArtist did
		// manage to set.
		if err := e.resolveArtist(ctx, t); err != nil {
			return
		}
		// The text ladder ran clean and found nothing. Before stamping, see
		// whether the audio itself identifies the artist — the tags may be
		// wrong rather than merely obscure.
		// Consulted even when the artist ALREADY resolved: a track can have a
		// good artist tag and a junk album one ("CD 01"), in which case the
		// text ladder has nothing to search the album by and the fingerprint's
		// release-group hint is the only new information available. That is a
		// large population — on the test host, over a thousand of the
		// release-missing tracks sit under a generic disc folder.
		// applyAcousticFallback will not overwrite an artist the text path
		// already accepted.
		m, outcome := e.applyAcousticFallback(ctx, t)
		if outcome == acousticApplied {
			e.enrichWithRecoveredArtist(ctx, t, m)
			return
		}
		// PR #98's local-artwork contract, and the reason this used to be
		// part of the branch condition: a track whose cover the scanner
		// curated locally is NOT a failure just because MusicBrainz has no
		// release for it, so it is stamped rather than skipped.
		//
		// The condition governs the STAMP, never the consult. Gating
		// reachability on it made the fallback dead on any library with
		// folder.jpg files — on the test host that was 18,306 of 18,429
		// tracks, i.e. effectively the entire population the feature
		// targets. Whether the user curated artwork says nothing about
		// whether MusicBrainz knows the recording.
		if !strings.HasPrefix(t.ArtworkMBID, "local-") {
			e.markSkipped(ctx, t, acousticSkipReason(e, outcome, skipReasonNoMBMatch),
				"no acceptable release candidate")
			return
		}
		// Local artwork, no release match, nothing recovered: there is
		// nothing left to do but stamp, so do it here rather than falling
		// through. The artwork block below is local-guarded and would be a
		// no-op, but resolveArtist is NOT free on a second call — a cache
		// hit still reaches ensureArtistImageCached, which stats the
		// portrait path. Falling through would pay that per track, on the
		// largest population in the library (Gemini, PR #612).
		e.stampEnriched(ctx, t)
		return
	}

	// Fetch and cache 500px front cover. If the file already exists, we
	// skip the network round-trip entirely. On a release-level CAA miss,
	// `ensureArtworkCached` will lazily resolve + try the release-group
	// fallback, then iTunes (if configured) as a last resort.
	//
	// Local-artwork bypass: when the scanner has already stamped a
	// `local-<sha256>` ArtworkMBID, the cache file is on disk under
	// that sentinel and we skip BOTH the CAA round-trip AND iTunes
	// fallback. Treating the locally-curated bytes as authoritative is
	// the explicit V1 contract — embedded APIC + folder.jpg outrank
	// any remote source. Note the doubled-up safety: ensureArtworkCached
	// can only be reached when albumMBID != "" (see the bailout above)
	// AND when ArtworkMBID lacks the `local-` prefix, so an
	// `ensureArtworkCached("", ...)` call shape is structurally
	// impossible from this site.
	if !strings.HasPrefix(t.ArtworkMBID, "local-") {
		if cached, err := e.ensureArtworkCached(ctx, albumMBID, rgMBID, t.Artist, t.Album, e.coverSize()); err != nil {
			if enrichgate.Refused(err) != nil {
				// A switch refused the cover's request or its answer
				// (backlog B617): no answer, so no miss to stamp, and
				// the track waits at enriched_at = 0.
				return
			}
			// Suppress the Error log on a clean shutdown: ensureArtworkCached
			// returns ctx.Err() when a pacing sleepCtx trips on cancel, which
			// isn't a real artwork failure. Mirrors the ctx guard the album /
			// artist SearchRelease / SearchArtist paths already carry.
			if ctx.Err() == nil {
				e.logUpstream(upstreamCoverArt, "artwork", err, "mbid", albumMBID)
			}
			// Artwork miss isn't fatal — mark enriched so we don't retry
			// every 15 seconds. A future background pass can re-try.
		} else if cached {
			t.ArtworkMBID = albumMBID
		}
	}

	// Resolve artist MBID + fetch artist image (Deezer fallback). A
	// TRANSIENT MusicBrainz SearchArtist error propagates here so we skip
	// MarkEnriched and the worker retries this track on the next batch —
	// mirrors the album SearchRelease path. Persistent errors and any
	// Deezer/CAA image-fetch miss return nil (already logged inside).
	if err := e.resolveArtist(ctx, t); err != nil {
		return
	}

	e.stampEnriched(ctx, t)
}

// resolveArtist fills in t.ArtistMBID and ensures the artist image is
// cached locally. Best-effort: missing Deezer or missing MBID is not a
// failure. Sibling tracks by the same artist share one round-trip each.
func (e *Enricher) resolveArtist(ctx context.Context, t *manifest.Track) error {
	return e.lookUpArtist(ctx, t, false)
}

// lookUpArtist is resolveArtist, and with again it is the lookup of the pass
// over stored artist ids, which must tell why a search gave no id. An empty
// value in the cache then does not keep it from asking, and every failure is
// returned, an answer without a list included, and none is cached: the pass
// keeps its own account of them (storedIDPass), and an ordinary lookup asks
// for the artist as if the pass had not.
func (e *Enricher) lookUpArtist(ctx context.Context, t *manifest.Track, again bool) error {
	if t.Artist == "" {
		return nil
	}
	key := artistCacheKey(t.Artist, t.AlbumArtist)
	var artistMBID string
	// The name the Deezer portrait is searched by. Defaults to the tag and
	// is replaced with the canonical name of whatever the ladder actually
	// matched — see artistImageQueryName for why the tag is wrong.
	//
	// The cache stores `<mbid>\x00<canonicalName>` so a HIT carries the
	// canonical name too. Without it the hit path fell back to the raw tag,
	// which re-opens this function's own bug for the one case the on-disk
	// file doesn't already cover: a sibling whose portrait fetch failed
	// TRANSIENTLY leaves neither the cached file nor a deezerNegCache entry,
	// so the retry would query Deezer under the multi-credit tag, which finds
	// nobody, or an artist of that other name, whose portrait would be filed
	// under this MBID — permanently.
	//
	// NUL is the separator because it cannot occur in an MBID (hex+dashes)
	// and the sibling cache-KEY builders already rely on the same property.
	// A value with no NUL is read as a bare MBID so the decode is robust to
	// any entry written by a different path.
	imageName := t.Artist
	if cached, ok := e.artistCache.Get(key); ok && (cached != "" || !again) {
		metrics.RecordMBCache("artist", true)
		artistMBID, imageName = decodeArtistCacheValue(cached, imageName)
	} else {
		// A tag MusicBrainz cannot answer is not worth asking about, and
		// buildArtistLadder drops those rungs. An EMPTY ladder means every
		// rung was unanswerable — nothing left to ask.
		//
		// Returning here puts the track exactly where a clean miss would: it
		// falls through to the acoustic consult and then markSkipped, so no
		// exit semantics change. Nothing is cached, which keeps the PR #13
		// invariant that a clean no-match is never cached.
		//
		// Worth more than the saved request during an upstream outage. A 5xx
		// is transient, so it returns without stamping and the track retries
		// on every batch — for a real artist that is right, because the query
		// will succeed once MusicBrainz recovers, but for "CD 01" the retry is
		// futile forever. Those tracks spin instead of reaching the
		// fingerprint fallback, which is the one thing that could still
		// identify them, and which needs no MusicBrainz lookup to name the
		// artist.
		//
		// Built BEFORE the miss is recorded so a track that issues no request
		// is not counted as a cache miss — and after the cache probe, so the
		// hit path pays none of the folding.
		attempts := buildArtistLadder(t.Artist, t.AlbumArtist)
		if len(attempts) == 0 {
			return nil
		}
		metrics.RecordMBCache("artist", false)
		// Pacing now lives inside searchArtistWithFallbacks, which paces
		// EVERY rung — the politeness contract is per-request, and a
		// ladder that paced only its first rung would burst.
		res, matchedQuery, err := e.searchArtistWithFallbacks(ctx, attempts, t, again)
		if err != nil {
			// To an ordinary lookup an answer without a list is a miss like
			// any other, neither logged nor cached.
			if !again && errors.Is(err, errNoArtistList) {
				return nil
			}
			// A switch's refusal is no answer, whatever the context says
			// (enrichgate.Refused; backlog B617): nothing is cached or
			// logged, and enrichOne leaves the track unstamped.
			if r := enrichgate.Refused(err); r != nil {
				return r
			}
			// Don't cache transient errors session-wide — a network
			// blip would otherwise block sibling-track retries until
			// process restart. Matches the album-path behavior.
			if ctx.Err() == nil {
				e.logUpstream(upstreamMusicBrainz, "MB artist search", err, "artist", t.Artist)
			}
			// Shutdown/cancellation: propagate the ctx error so enrichOne
			// skips MarkEnriched (mirrors the album SearchRelease path) — no
			// spurious "mark enriched: context canceled" log, and the track
			// retries on the next run. Checked BEFORE IsTransient because a
			// cancel surfaces as context.Canceled, which IsTransient treats
			// as non-transient (→ would otherwise fall through to nil).
			if ctx.Err() != nil {
				return ctx.Err()
			}
			// Transient MB error (5xx / 429 / timeout / conn-refused):
			// propagate so enrichOne skips MarkEnriched and the worker
			// retries this track on the next batch when MB recovers —
			// mirrors the album SearchRelease invariant. Persistent errors
			// (404 / decode) fall through to nil so the track is stamped
			// enriched and doesn't spin.
			if again || IsTransient(err) {
				return err
			}
			// Persistent failure (4xx / decode): cache the empty
			// resolution so sibling tracks by the same artist don't
			// re-hammer the upstream with the same guaranteed-fail
			// query. Mirrors the album path's `albumCache.Set(key,
			// albumResolution{})` on its persistent branch — the artist
			// path was the one that never got it.
			//
			// The asymmetry was measurable: an Atlas-backed bridge
			// re-enriching a 19k-track library logged 106 identical
			// HTTP 400s for a single 2-character artist name (one per
			// track, ~2.5 min of enricher time at the 1.1s pacer) while
			// the album path, for the same class of rejection, logged 7.
			//
			// This is NOT the "no match" case the comment below refuses
			// to cache: a persistent error means the upstream declined
			// to evaluate the query at all, and the same input will be
			// declined identically for the life of the process. An
			// upstream fixed mid-session needs a restart (or the
			// operator's "Retry missing") to be picked up — the same
			// contract the album path already accepts.
			e.artistCache.Set(key, "")
			return nil
		}
		// Only positively cache non-empty MBIDs. Storing the empty string
		// for a "no match" result would session-cache the miss and block
		// sibling-track retries after metadata changes or upstream mismatches
		// — the exact stale behaviour PR #13's review flagged. Transient
		// errors are already handled by the early-return above (no cache
		// write), so this branch is strictly about positive hits. The
		// persistent-error branch above DOES cache "" — a rejected query is
		// not a no-match.
		//
		// The artist LADDER does not change this. It was tempting to start
		// caching no-matches once a miss could cost several rungs instead
		// of one, but measured on the 300 unresolved artists of the
		// production library the ladder generated 529 rungs, 1.76 for each,
		// and a search sends fewer requests where it stops before the last.
		// That is not worth trading away a documented invariant. See
		// buildArtistLadder.
		//
		// isValidMBID, not just != "": res.MBID lands in ArtistImagePath's
		// filepath.Join as the leading component. Same rationale as the
		// release-side validation above (F30).
		if res != nil && isValidMBID(res.MBID) {
			artistMBID = res.MBID
			imageName = artistImageQueryName(res, matchedQuery, t.Artist)
			// Store the canonical name alongside the MBID — see the
			// decode above for why a bare-MBID value is not enough.
			e.artistCache.Set(key, artistMBID+"\x00"+imageName)
		}
	}
	if artistMBID != "" {
		t.ArtistMBID = artistMBID
	}
	// Fetch Deezer image (the only source in v1 for artist portraits).
	// Cache file is keyed by artist MBID; name-keyed caching is not
	// implemented today — see /v1/artist-image for the MBID-only API.
	//
	// The portrait fetch is tier-2, like album artwork: any failure is
	// absorbed so an image miss never blocks the already-resolved ArtistMBID
	// from being committed via MarkEnriched. What the lookup came to rides
	// the stamp (notePortrait): a lookup the switch refused, its backoff
	// held or that failed is kept on the row for a later turn (backlog
	// B761). Only enrich.enabled's refusal returns, so no stamp is made.
	if artistMBID == "" {
		return nil
	}
	n := portraitName(imageName)
	o, err := e.portrait(ctx, artistMBID, n)
	if r := enrichgate.Refused(err); o == portraitStopped && r != nil {
		return r
	}
	notePortrait(t, artistMBID, n, o)
	return nil
}

// ensureArtistImageCached downloads and caches the artist's Deezer
// portrait. Returns (true, nil) if a file exists on disk after the
// call at the MBID-keyed path (which the /v1/artist-image handler
// reads). Pre-cached files are a no-op hit.
//
// Dedup strategy (v1.1, see plan §3): the canonical image is stored at
// a name-hashed path (`artist-name-<sha256>.jpg`), and the MBID-keyed
// path the handler reads is a hardlink into the canonical file. Two
// MBIDs pointing to the same artist name collapse into one Deezer
// fetch and one image payload on disk — the second MBID just creates
// another hardlink. Avoids the "alternate-entity twin cache" that
// would otherwise grow with MB's alternate-name MBIDs for popular
// artists (e.g. Nirvana UK vs Nirvana US).
//
// Hardlink fallback: on filesystems without hardlink support (should
// be none for our target deployments — macOS, Linux, NTFS on Windows —
// but doctored ZFS datasets with `xattr=sa` and similar edge cases can
// refuse `os.Link`), we fall back to a file copy. The dedup on network
// (no second Deezer call) is preserved either way.
func (e *Enricher) ensureArtistImageCached(ctx context.Context, mbid, artistName string) (bool, error) {
	mbidPath := ArtistImagePath(e.CacheDir, mbid)
	// Name-hashed canonical path — populated once per unique artist
	// name regardless of how many MBIDs we see for them.
	namePath := ArtistImagePathByName(e.CacheDir, artistName)
	// Both paths stay inside the cache, before anything is read, fetched,
	// linked or copied (backlog B168, its pre-merge review). Every caller
	// checks the MBID's shape first, so this is the layer under that check,
	// as writeArtworkAtomicStream's is for the canonical; it also covers the
	// hard link and linkOrCopy's copy to the MBID path, which that
	// primitive never sees. No cache directory refuses first, saying so:
	// both paths would be relative to the working directory, and the
	// containment check would call them outside a cache that is not there.
	if e.CacheDir == "" {
		return false, fmt.Errorf("artist image: no artwork cache directory (%w)", errPortraitLocal)
	}
	for _, p := range []string{mbidPath, namePath} {
		if fsutil.IsUnderAny(p, []string{e.CacheDir}) == "" {
			return false, fmt.Errorf("artist image path %q is outside the cache directory (%w)", filepath.Base(p), errPortraitLocal)
		}
	}
	// A portrait the route can serve is a regular file; anything else there
	// is this host's cache failing, before any request (backlog B761).
	if fi, err := os.Stat(mbidPath); err == nil {
		if fi.Mode().IsRegular() {
			return true, nil
		}
		return false, fmt.Errorf("artist image %q is no regular file (%w)", filepath.Base(mbidPath), errPortraitLocal)
	}
	// A blank name has no canonical file and asks Deezer nothing (backlog
	// B761): its lookup is no lookup, and no miss of the artist's.
	if strings.TrimSpace(artistName) == "" {
		return false, errPortraitBlank
	}
	if fi, err := os.Stat(namePath); err == nil {
		// Canonical already exists from a prior MBID for the same
		// artist name (or a prior session). Link and return without a
		// Deezer fetch, once it is a regular file, as the MBID path's is.
		if !fi.Mode().IsRegular() {
			err := fmt.Errorf("canonical artist image %q is no regular file (%w)", filepath.Base(namePath), errPortraitLocal)
			if kind := fsutil.NotAFile(fi.Mode()); kind != "" {
				err = fmt.Errorf("%w: %w", err, &fsutil.NotAFileError{Kind: kind})
			}
			return false, err
		}
		if err := linkOrCopy(namePath, mbidPath); err != nil {
			return false, fmt.Errorf("link canonical %q → mbid %q: %w: %w", namePath, mbidPath, errPortraitLocal, err)
		}
		return true, nil
	}
	// enrich.deezerEnabled, asked once a cached file has not answered: off,
	// Deezer is asked nothing (errDeezerOff). Each of the two requests then
	// runs on a context of its own that the switch cancels (deezerCall), and
	// the client admits it at its send and its answer at its arrival, so a
	// flip refuses the next request and cuts off one on the wire, as
	// errDeezerOff, never as "Deezer has no portrait".
	if !e.deezerOn() {
		return false, errDeezerOff
	}
	// The name's account, shared by every caller and kept through restarts
	// (backlog B761): one done for good, or waiting out its backoff, is not
	// asked.
	if err := e.portraitDue(ctx, mbid, artistName); err != nil {
		return false, err
	}
	var imgURL string
	if err := e.deezerCall(ctx, func(dctx context.Context) (err error) {
		imgURL, err = e.deezer.SearchArtist(dctx, artistName)
		return err
	}); err != nil {
		return false, err
	}
	if imgURL == "" {
		return false, nil
	}
	// Deezer image URLs are on their own CDN; second GET happens after
	// a second DeezerMinInterval pause.
	var data []byte
	if err := e.deezerCall(ctx, func(dctx context.Context) (err error) {
		data, err = e.deezer.FetchImage(dctx, imgURL)
		return err
	}); err != nil {
		return false, err
	}
	// Through the cover writes' primitive (backlog B168), for its two
	// checks: the path stays inside the cache, and the body is an image.
	// This write was the buffered writeArtworkAtomic, and an allowlisted
	// host that answered with HTML had it stored as the canonical and
	// linked to the MBID path `/v1/artist-image` serves as image/jpeg.
	if err := writeArtworkAtomicStream(e.CacheDir, namePath, bytes.NewReader(data), maxDeezerImageBytes); err != nil {
		if !errors.Is(err, errNotAnImage) {
			err = fmt.Errorf("%w: %w", errPortraitLocal, err)
		}
		return false, err
	}
	if err := linkOrCopy(namePath, mbidPath); err != nil {
		return false, fmt.Errorf("link mbid path %q → %q: %w: %w", mbidPath, namePath, errPortraitLocal, err)
	}
	return true, nil
}

// ArtistImagePath returns the on-disk cache path for an artist's image,
// keyed by artist MBID. Exposed so the /v1/artist-image handler reads
// from the same location the enricher writes. Under the v1.1 dedup
// strategy this path is a hardlink into the name-hashed canonical
// file (see ArtistImagePathByName); serving behaviour is unchanged.
func ArtistImagePath(cacheDir, mbid string) string {
	return filepath.Join(cacheDir, fmt.Sprintf("artist-%s.jpg", mbid))
}

// CachedArtistImages enumerates the artist MBIDs that have a cached
// portrait, mapping each to a short CONTENT VERSION token.
//
// The version is what lets the console serve portraits `immutable`.
// Album covers already could: their id is either content-keyed
// (`local-<sha256>`) or carries an `artwork_version` cache-buster, so
// the URL changes when the bytes do. Portraits had neither — the
// enricher overwrites `artist-<mbid>.jpg` IN PLACE, so the URL is
// stable across a content change and the only safe answer was a short
// max-age plus mtime revalidation. The measured cost of that on
// bridge.ars.md: 49 conditional requests on one load of /artists,
// p50 177 ms, 14 KB transferred because every one was a 304.
//
// mtime+size is a sound key here precisely BECAUSE the writer
// overwrites in place: a replacement always moves at least the mtime,
// and the enricher's writer is an atomic rename, so a partially-written
// file is never observable. It is not a hash of the bytes and does not
// claim to be — two writes inside one filesystem timestamp tick with an
// identical length would collide, which for a portrait fetched from an
// upstream at most once per enrichment pass is not a case that arises.
//
// One os.ReadDir plus one Info() per entry. Info() lstats on Unix, so
// this is O(artists) syscalls — which is why the admin side calls it
// behind a TTL cache and never per-artist.
//
// A malformed or unreadable entry is skipped rather than failing the
// sweep: a portrait that cannot be versioned should fall back to
// revalidation, not take the whole grid down.
func CachedArtistImages(cacheDir string) (map[string]string, error) {
	if cacheDir == "" {
		// An unconfigured cache holds no portraits. os.ReadDir("") would give
		// the same answer, since it fails with ENOENT, which the branch below
		// maps to an empty map. It does not enumerate the working directory,
		// as this comment said after Gemini on PR #495. Answering here keeps
		// that from resting on ReadDir's error, and keeps a "" resolved
		// first (filepath.Clean("") is ".") from listing the working
		// directory.
		return map[string]string{}, nil
	}
	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]string{}, nil
		}
		return nil, err
	}
	out := make(map[string]string, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, "artist-") || !strings.HasSuffix(name, ".jpg") {
			continue
		}
		mbid := strings.TrimSuffix(strings.TrimPrefix(name, "artist-"), ".jpg")
		if !isValidMBID(mbid) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			// Raced with a delete, or unreadable. Record presence with an
			// empty version so the tile still renders; the handler then
			// falls back to revalidation for this one artist.
			out[strings.ToLower(mbid)] = ""
			continue
		}
		out[strings.ToLower(mbid)] = manifest.ArtworkFileVersion(info.ModTime(), info.Size())
	}
	return out, nil
}

// artistCaser is shared across the (parallel) enrichment workers.
// cases.Fold() returns a Caser explicitly documented as "stateless and
// safe to use concurrently by multiple goroutines," so one package-level
// instance replaces the per-call construction the previous code did.
var artistCaser = cases.Fold()

// ArtistImagePathByName returns the canonical on-disk cache path for
// an artist's image, keyed by a SHA-256 of the NFC-normalized,
// whitespace-trimmed, case-folded artist name. Matches iOS's
// `MetadataNormalizer.artistID` semantics so both sides key the same
// canonical bytes for the same human-readable artist name.
//
// Uses `cases.Fold()` rather than `strings.ToLower()` for locale-aware
// caseless matching. Critically, the Turkish/Azerbaijani dotted I
// (`İ` U+0130) Unicode-default-folds to `i` + combining dot above
// (`̇`), which is still distinct from plain ASCII `i` after NFC.
// To collapse `İSTANBUL` and `istanbul` to the same key (the user's
// real-world concern when tag writers across different locales emit
// either form) we strip the combining-dot-above codepoint after the
// fold. It only appears as a fold artifact in the dotted-I case;
// other accents (combining acute U+0301 on Beyoncé's é, etc.) use
// different combining marks and are preserved.
//
// `cases.Fold` is somewhat more CPU-intensive than `ToLower`, but the
// shared caser (artistCaser) is built once at package scope and runs
// only once per artist during enrichment — never in a tight parsing
// loop — so the cost is negligible.
//
// Collisions: two distinct artists with the same display name ("Nirvana"
// UK vs Nirvana US) collapse to the same file. iOS already collapses
// them in its library model via the same normalization rules, so the
// UX is consistent end-to-end.
func ArtistImagePathByName(cacheDir, artistName string) string {
	sum := sha256.Sum256([]byte(artistNameKey(artistName)))
	return filepath.Join(cacheDir, fmt.Sprintf("artist-name-%s.jpg", hex.EncodeToString(sum[:])))
}

// artistNameKey is the normalization ArtistImagePathByName hashes: the name
// trimmed, case-folded, the fold's combining dot above dropped, NFC. A
// deferred portrait lookup and its retry account are keyed by it beside the
// artist's MBID (backlog B761), so two spellings that share a portrait file
// share a lookup; "" is a blank name, which asks Deezer for nothing.
func artistNameKey(name string) string {
	folded := artistCaser.String(strings.TrimSpace(name))
	return norm.NFC.String(strings.ReplaceAll(folded, "\u0307", ""))
}

// linkOrCopy creates a hardlink from src to dst; falls back to a file
// copy if the filesystem refuses the link. The dedup goal only
// requires one Deezer fetch per artist name; the on-disk dedup is a
// bonus that collapses to "same bytes duplicated" on non-link-capable
// storage.
func linkOrCopy(src, dst string) error {
	if err := os.Link(src, dst); err == nil {
		return nil
	}
	// Fallback — copy the bytes via os.ReadFile + atomic rename.
	// Artist portraits are small (< 1 MB typical) so reading into
	// memory is fine; the atomic-write pattern via writeArtworkAtomic
	// keeps concurrent readers from seeing a torn file.
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return writeArtworkAtomic(dst, data)
}

// Skip reasons. BOUNDED SET — these are the only values that may reach
// markSkipped's `reason` argument or the skipReasons map. A formatted
// error string must never be used as a key (see the skipReasons field).
const (
	// skipReasonNoSearchTerms — the track has no artist or no album tag,
	// so there is nothing to search MusicBrainz by. Only a tag fix or
	// acoustic fingerprinting can recover these.
	skipReasonNoSearchTerms = "no_search_terms"
	// skipReasonNoMBMatch — the query ladder ran clean and MusicBrainz
	// returned nothing acceptable. This is the bucket that shrinks when
	// matching or query shapes improve.
	skipReasonNoMBMatch = "no_mb_match"
	// skipReasonMBError — a PERSISTENT MusicBrainz error (4xx, decode).
	// Transient errors return without stamping and never land here.
	skipReasonMBError = "mb_error"
	// skipReasonNoFingerprintMatch — the text ladder found nothing and the
	// acoustic fallback had NO VERDICT for this track: not fingerprinted yet,
	// unknown to AcoustID, or refused by the gate. A COVERAGE signal — it
	// shrinks as fingerprinting reaches more of the library, where
	// no_mb_match shrinks when text matching improves.
	skipReasonNoFingerprintMatch = "no_fingerprint_match"
	// skipReasonFingerprintVetoed — a verdict EXISTED and this layer refused
	// it: the local artist tag contradicted it, or an MBID failed validation.
	//
	// Separate from the above on purpose. Collapsing them would make both
	// numbers lie: a library with full coverage but many vetoes would read
	// identically to one with no fingerprints at all. The veto rate is also
	// the number worth watching in its own right — a spike means the pipeline
	// is systematically contradicting the library's own tags, which points at
	// something upstream rather than at individual tracks.
	skipReasonFingerprintVetoed = "fingerprint_vetoed"
)

// mbMinInterval / caaMinInterval resolve the pacing for the NEXT request.
//
// They ask the client when it has a LIVE base, because the interval is a
// property of the host being called and the host can now change under a
// running enricher: a captured value would keep the self-hosted 150ms
// pointed at public MusicBrainz the moment an operator cleared the mirror
// URL. Without a live base the captured field wins, which is what every
// caller that sets these directly (tests, the CLI) expects.
func (e *Enricher) mbMinInterval() time.Duration {
	if e.mb != nil && e.mb.liveBase != nil {
		return e.mb.MinInterval()
	}
	return e.MBMinInterval
}

func (e *Enricher) caaMinInterval() time.Duration {
	if e.caa != nil && e.caa.liveBase != nil {
		return e.caa.MinInterval()
	}
	return e.CAAMinInterval
}

// acousticSkipReason maps a declined fallback onto its bounded skip reason.
// fallback is used when the feature is off entirely, so a bridge without
// fingerprinting reports exactly what it always did.
func acousticSkipReason(e *Enricher, outcome acousticOutcome, fallback string) string {
	if !e.acousticActive() {
		return fallback
	}
	if outcome == acousticRefused {
		return skipReasonFingerprintVetoed
	}
	return skipReasonNoFingerprintMatch
}

// Outcome is how the enricher's pass over one track ended, as
// SetOnOutcomeForTest reports it. A pass that records nothing has none: one
// the shutdown or the switch stopped, one that left the row for the next
// batch (a transient upstream error), and a stamp over a row that changed
// since its batch read it.
type Outcome uint8

const (
	// OutcomeDone is a track stamped enriched: its row committed, and the
	// track counted done.
	OutcomeDone Outcome = iota + 1
	// OutcomeSkipped is a track stamped as skipped: its row committed, and
	// the skip counted under its reason.
	OutcomeSkipped
	// OutcomeFailed is a stamp the store refused with an error that is no
	// stop: logged, and the row left at enriched_at = 0 (a skip whose stamp
	// failed is still counted under its reason, as markSkipped says).
	OutcomeFailed
)

// SetOnOutcomeForTest makes fn hear each track's outcome, on the worker's
// goroutine, once the pass has made that outcome's writes: every artwork
// write before the stamp has returned, and the stamp has committed, or been
// refused for OutcomeFailed. A test waits on it for what the enricher has
// finished, never on the wall clock (backlog B952). Production code MUST NOT
// call it. A test sets it before Run starts, which reads it unsynchronised,
// and fn must not block: the pass waits for it.
func (e *Enricher) SetOnOutcomeForTest(fn func(path string, o Outcome)) {
	e.onOutcome = fn
}

// noteOutcome tells the seam, when a test set one, how the pass over t ended.
func (e *Enricher) noteOutcome(t *manifest.Track, o Outcome) {
	if e.onOutcome != nil {
		e.onOutcome(t.Path, o)
	}
}

// stampEnriched commits the track and counts it done.
//
// Shared by every success exit — the ordinary path, the fingerprint-recovered
// path, and the local-artwork-without-a-release path. A MarkEnriched failure is
// logged and swallowed: the row stays at enriched_at = 0 and the worker retries
// it, which is the right outcome for a transient store error.
//
// Deliberately NOT shared with markSkipped, which differs on both counts: it
// tallies a skip rather than a success, and it does not return early on a
// failed stamp because it still has a reason to record.
//
// A stamp the shutdown stopped is not reported: the row stays at enriched_at
// = 0 and the next run retries it, exactly as for a failed one. The tier-2
// fetches (artwork, portrait) absorb their own errors, so a pass whose fetch
// the shutdown cancelled reaches this on the cancelled context.
//
// Nor is a stamp over a row that changed since the batch read it
// (manifest.ErrTrackChanged: the scanner re-read the file, a reconciliation
// pass rewrote it). Nothing was written and nothing was enriched: the row
// is as the other writer left it, still unenriched, and the next batch
// reads it again, answering mostly from this enricher's caches.
func (e *Enricher) stampEnriched(ctx context.Context, t *manifest.Track) {
	if !e.stampAdmitted(ctx) {
		return
	}
	if err := e.store.MarkEnriched(ctx, t); err != nil {
		if errors.Is(err, manifest.ErrTrackChanged) {
			noteChangedWhileEnriched(t)
			return
		}
		if failure := ctxerr.WithoutCancellation(ctx, err); failure != nil {
			logger.Error("mark enriched", "path", t.Path, "err", failure)
			e.noteOutcome(t, OutcomeFailed)
		}
		return
	}
	e.done.Add(1)
	e.noteOutcome(t, OutcomeDone)
}

// noteChangedWhileEnriched says, at Debug, that a stamp found its row
// changed since the batch read it (manifest.ErrTrackChanged). Debug because
// it is no failure: nothing is lost, the next batch reads the row again, and
// a library retagged while the enricher works through it would otherwise log
// a line per track.
func noteChangedWhileEnriched(t *manifest.Track) {
	logger.Debug(msgChangedWhileEnriched, "path", t.Path)
}

// msgChangedWhileEnriched is noteChangedWhileEnriched's message.
const msgChangedWhileEnriched = "track changed while it was enriched; the next batch reads it again"

// markSkipped stamps enriched_at so the worker doesn't retry the same
// unsearchable track forever.
//
// `reason` must be one of the skipReason* constants — it keys the
// bounded skipReasons map. `detail` carries the variable part (an error
// string, the query that came back empty) and rides the log line only.
//
// A stamp the shutdown stopped records nothing at all: no failure, no count,
// no "enrichment skipped". Nothing was skipped, since the row stays at
// enriched_at = 0 and the next run tries it again, possibly to a different
// verdict. And the verdict is suspect in the first place, because what
// usually leads here on a cancelled context is a tier-2 fetch the shutdown
// cancelled: the portrait search after a release miss, whose error the pass
// absorbs. So the pass stops at the one place every such path converges
// (this and stampEnriched), rather than at each fetch that can be cancelled.
//
// A stamp over a row that changed since the batch read it
// (manifest.ErrTrackChanged) records nothing either, for stampEnriched's
// reason: the verdict is about tags the row no longer holds, and the next
// batch reads the row again.
func (e *Enricher) markSkipped(ctx context.Context, t *manifest.Track, reason, detail string) {
	if !e.stampAdmitted(ctx) {
		return
	}
	outcome := OutcomeSkipped
	if err := e.store.MarkEnriched(ctx, t); err != nil {
		if errors.Is(err, manifest.ErrTrackChanged) {
			noteChangedWhileEnriched(t)
			return
		}
		failure := ctxerr.WithoutCancellation(ctx, err)
		if failure == nil {
			return
		}
		logger.Error("mark skipped", "path", t.Path, "err", failure)
		outcome = OutcomeFailed
	}
	e.skipped.Add(1)
	e.skipReasonsMu.Lock()
	if e.skipReasons == nil {
		e.skipReasons = make(map[string]int64, 4)
	}
	e.skipReasons[reason]++
	e.skipReasonsMu.Unlock()
	// Info, not Warn: on a library with genuinely untagged files this is
	// the expected steady state, and a Warn-level line per track would
	// train operators to ignore the log.
	logger.Info("enrichment skipped", "path", t.Path, "reason", reason,
		"detail", detail, "artist", t.Artist, "album", t.Album)
	e.noteOutcome(t, outcome)
}

// SkipReasons returns a copy of the per-reason skip counts accumulated
// since process start (not persisted). Keys are the skipReason*
// constants.
func (e *Enricher) SkipReasons() map[string]int64 {
	e.skipReasonsMu.Lock()
	defer e.skipReasonsMu.Unlock()
	out := make(map[string]int64, len(e.skipReasons))
	for k, v := range e.skipReasons {
		out[k] = v
	}
	return out
}

// coverSize resolves the zero default for CoverSize so Enrichers
// constructed field-by-field (tests) behave like NewEnricher's.
func (e *Enricher) coverSize() int {
	if e.CoverSize == 0 {
		return DefaultCoverSize
	}
	return e.CoverSize
}

// ensureArtworkCached fetches (mbid, size) cover bytes from CAA and
// writes them to disk. Returns (true, nil) on hit, (false, errNotFound)
// if neither the release nor the release-group has a front cover,
// (false, err) for other errors. A file already present on disk is a
// hit without a network call.
//
// On a release-level CAA 404, falls back to the release-group front
// cover if a release-group MBID is available (passed in from the
// SearchRelease result, or lazily resolved via ReleaseGroupMBID for
// the embedded-MBID path). The fallback artwork is written to the same
// on-disk path keyed by the RELEASE MBID, so iOS's existing
// `/v1/artwork/{releaseMBID}` request flow serves it transparently —
// no protocol change required.
func (e *Enricher) ensureArtworkCached(ctx context.Context, mbid, rgMBID, artist, album string, size int) (bool, error) {
	path := ArtworkCachePath(e.CacheDir, mbid, size)
	if _, err := os.Stat(path); err == nil {
		return true, nil
	}
	// A cover cached at ANY supported tier counts as cached. This is
	// what structurally prevents a mass CAA re-crawl when the
	// configured `enrich.coverSize` changes (e.g. the 500→1200 default
	// bump): the field's existing `<mbid>-500.jpg` population keeps
	// satisfying this check forever, only genuinely-new releases fetch
	// at the new tier, and /v1/artwork's size ladder serves whichever
	// file exists. Don't "simplify" this into a single-size stat.
	for _, s := range SupportedCoverSizes {
		if s == size {
			continue
		}
		if _, err := os.Stat(ArtworkCachePath(e.CacheDir, mbid, s)); err == nil {
			return true, nil
		}
	}
	// Phase B: try the authenticated Atlas premium cover first. A hit caches
	// the cross-source premium canonical (Qobuz/Tidal-grade) under the same
	// path the CAA chain would use, so /v1/artwork serves it with zero iOS
	// change. A miss (no credential / 404 / token rejected / Atlas hiccup)
	// falls through to the public CAA chain below. No extra pacing here — the
	// per-track MB cadence already spaces these calls, and TryCache replaces
	// (not adds to) the CAA request on a hit. premiumCovers is nil unless the
	// harvest credential store was wired at startup.
	if e.premiumCovers != nil && e.premiumCovers.TryCache(ctx, path, mbid, size) {
		return true, nil
	}
	if !sleepCtx(ctx, e.caaMinInterval()) { // pace
		return false, ctx.Err()
	}
	body, err := e.caa.FetchReleaseFrontStream(ctx, mbid, size)
	if err == nil {
		// Stream straight to disk so the JPEG body never lands in RAM.
		// Memory bound is ~32 KB (io.Copy default buffer) regardless
		// of image size — was up to 20 MB per concurrent fetch under
		// the buffered Fetch path. Pi-class hosts running fresh-library
		// enrichment now stay bounded under a few MB peak even with
		// multiple in-flight fetches.
		// Scope-bound defer: body is closed when this closure returns
		// (right after the write) — panic-safe, and it never holds the
		// connection across the release-group / iTunes fallbacks below,
		// which a bare function-scoped defer would if a future edit
		// dropped one of the early returns.
		werr := func() error {
			defer body.Close()
			return writeArtworkAtomicStream(e.CacheDir, path, body, MaxCoverArtBytes)
		}()
		if werr != nil {
			return false, werr
		}
		return true, nil
	}
	// Release-level miss — try release-group fallback. Other errors
	// (network, rate-limit) bubble up unchanged.
	if !IsNotFound(err) {
		return false, err
	}
	rgMBID, rgErr := e.resolveReleaseGroupMBID(ctx, mbid, rgMBID)
	if r := enrichgate.Refused(rgErr); r != nil {
		// No answer: never the release-level miss, which the caller stamps.
		return false, r
	}
	if rgErr != nil {
		// Logging the resolve error but returning the original
		// release-level not-found so callers stamp the "no artwork"
		// state consistently with pre-fallback behaviour. A lookup the
		// shutdown stopped is not reported.
		if failure := ctxerr.WithoutCancellation(ctx, rgErr); failure != nil {
			e.logUpstream(upstreamMusicBrainz, "release-group lookup", failure, "mbid", mbid)
		}
		// Don't bail yet — iTunes may still have the album by name,
		// and a transient MB lookup error shouldn't block the iTunes
		// fallback below.
	} else if rgMBID != "" {
		if !sleepCtx(ctx, e.caaMinInterval()) { // pace the second CAA call
			return false, ctx.Err()
		}
		rgBody, rgFetchErr := e.caa.FetchReleaseGroupFrontStream(ctx, rgMBID, size)
		if rgFetchErr == nil {
			werr := func() error {
				defer rgBody.Close()
				return writeArtworkAtomicStream(e.CacheDir, path, rgBody, MaxCoverArtBytes)
			}()
			if werr != nil {
				return false, werr
			}
			e.caaFallbackHits.Add(1)
			return true, nil
		}
		if !IsNotFound(rgFetchErr) {
			// Real error from CAA — bubble up rather than masking
			// behind iTunes. Original release-level errNotFound
			// shape is gone here, but a non-404 from CAA is itself
			// signal worth surfacing.
			return false, rgFetchErr
		}
		// rgFetchErr is errNotFound — fall through to iTunes.
	}
	// iTunes last-resort fallback. Only meaningful when we have a
	// human-readable (artist, album) pair to query — the bridge falls
	// back to MB-derived names if the local tags were empty, but on
	// rare untagged-everything releases there's nothing to ask iTunes
	// for. Caches under the same MBID-keyed path so iOS's existing
	// /v1/artwork/{mbid} URL serves it transparently.
	if e.itunes != nil && artist != "" && album != "" {
		itBody, itErr := e.fetchITunesArtwork(ctx, artist, album)
		if r := enrichgate.Refused(itErr); r != nil {
			// No answer: never the release-level miss, which the caller
			// stamps.
			return false, r
		}
		if itErr == nil {
			// Stream straight to disk — same shape as the CAA branches
			// above. Body close + size cap (MaxCoverArtBytes) live
			// inside writeArtworkAtomicStream + io.LimitReader; the
			// iTunes path now inherits the ~32 KB peak-RAM profile of
			// the CAA fetches rather than buffering the whole image.
			werr := func() error {
				defer itBody.Close()
				return writeArtworkAtomicStream(e.CacheDir, path, itBody, MaxCoverArtBytes)
			}()
			if werr != nil {
				return false, werr
			}
			e.itunesFallbackHits.Add(1)
			return true, nil
		}
		if !IsNotFound(itErr) && ctx.Err() == nil {
			// Log iTunes errors but don't fail the whole call —
			// the original release-level errNotFound is the more
			// useful signal for the caller. The ctx.Err() guard
			// suppresses the spurious Error on a clean shutdown, where
			// fetchITunesArtwork returns ctx.Err() from its pacing sleepCtx.
			e.logUpstream(upstreamITunes, "iTunes fallback", itErr, "artist", artist, "album", album)
		}
	}
	return false, err
}

// fetchITunesArtwork is the rate-paced iTunes search + artwork
// download helper. Sleeps `ITunesMinInterval` between the two
// network round-trips — search returns metadata in ~300 ms; the
// 600x600 image fetch is on Apple's CDN with no public rate limit
// but the second sleep keeps us courteous.
//
// Returns errNotFound (compatible with `IsNotFound`) when iTunes had
// nothing for (artist, album). All other errors bubble up unchanged.
// Returns an io.ReadCloser the caller MUST close — the body streams
// straight to disk in `ensureArtworkCached` via `writeArtworkAtomicStream`.
func (e *Enricher) fetchITunesArtwork(ctx context.Context, artist, album string) (io.ReadCloser, error) {
	// Use the ctx-aware `sleepCtx` helper rather than `time.Sleep` so
	// shutdown / cancellation isn't blocked by up to ~2× ITunesMinInterval
	// (default 6s) per in-flight iTunes call. Matches the pacing pattern
	// used in `Run` for the empty-batch poll.
	if !sleepCtx(ctx, e.ITunesMinInterval) {
		return nil, ctx.Err()
	}
	hit, err := e.itunes.SearchAlbum(ctx, artist, album)
	if err != nil {
		return nil, err
	}
	if hit == nil {
		return nil, errNotFound
	}
	if !sleepCtx(ctx, e.ITunesMinInterval) {
		return nil, ctx.Err()
	}
	return e.itunes.FetchArtwork(ctx, hit)
}

// resolveReleaseGroupMBID returns the release-group MBID for a release,
// checking the hinted value first (from SearchRelease) and falling back
// to a targeted MB lookup only when none was provided. Caches the
// lookup result so sibling tracks on the same release share it.
// Negative results (release with no release-group) cache as "" so we
// don't re-query.
func (e *Enricher) resolveReleaseGroupMBID(ctx context.Context, releaseMBID, hint string) (string, error) {
	if hint != "" {
		return hint, nil
	}
	if cached, ok := e.releaseGroupCache.Get(releaseMBID); ok {
		metrics.RecordMBCache("release_group", true)
		return cached, nil
	}
	metrics.RecordMBCache("release_group", false)
	if !sleepCtx(ctx, e.mbMinInterval()) { // pace
		return "", ctx.Err()
	}
	rg, err := e.mb.ReleaseGroupMBID(ctx, releaseMBID)
	if err != nil {
		// Negative-cache a PERSISTENT failure as "" so sibling tracks on the
		// same release — all sharing releaseMBID via the album cache — don't
		// each re-issue the identical guaranteed-fail lookup, every one paced
		// at MBMinInterval. "Persistent" is the full non-transient set, not
		// just 404: a JSON-decode / schema-drift / persistent-4xx error will
		// fail every retry too, so caching it stops the sibling re-hammer.
		// Transient failures (network blip, 5xx, 429, timeout) are LEFT
		// uncached so the next enrichment pass retries them. The ctx.Err()
		// guard is load-bearing: IsTransient treats context.Canceled as
		// non-transient, so without it a shutdown cancel would poison the
		// cache for a release we never actually looked up. This mirrors the
		// transient-vs-persistent split SearchRelease already makes in
		// enrichOne (ctx-cancel first, then IsTransient, then cache-empty).
		// A switch's refusal is no answer either (enrichgate.Refused).
		if !IsTransient(err) && ctx.Err() == nil && enrichgate.Refused(err) == nil {
			e.releaseGroupCache.Set(releaseMBID, "")
		}
		return "", err
	}
	// Validate before caching: this value is interpolated into the CAA
	// release-group URL, so an upstream returning a path-bearing id would
	// steer the fetch. Same rationale as the release/artist search results
	// (F30); an invalid value is cached as "" (a definitive miss) so sibling
	// tracks don't re-query the same bad answer.
	if !isValidMBID(rg) {
		if rg != "" {
			logger.Warn("ignoring non-UUID release-group MBID from upstream",
				"releaseMBID", releaseMBID, "value", truncateForLog(rg))
		}
		e.releaseGroupCache.Set(releaseMBID, "")
		return "", nil
	}
	e.releaseGroupCache.Set(releaseMBID, rg)
	return rg, nil
}

// ArtworkCachePath returns the canonical on-disk path for an (mbid, size)
// cached image. Exposed so the /v1/artwork handler can read from the same
// location.
func ArtworkCachePath(cacheDir, mbid string, size int) string {
	return filepath.Join(cacheDir, fmt.Sprintf("%s-%d.jpg", mbid, size))
}

// jpegSOI and pngMagic are the two image signatures the artwork cache
// accepts. Mirrors internal/manifest's jpegSOI (that package cannot be
// imported from here — the dependency runs enrich -> manifest, and this
// is a three-byte constant, not a behaviour worth inverting an edge for).
var (
	jpegSOI  = []byte{0xFF, 0xD8, 0xFF}
	pngMagic = []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}
)

// writeArtworkAtomicStream streams bytes from src to path via tmp-file
// + rename, capping the read at max+1 bytes to detect oversized inputs
// without buffering the whole stream. Memory bound is ~32 KB
// (io.Copy's default buffer) regardless of input size, vs.
// writeArtworkAtomic's []byte which holds the entire body in RAM.
//
// On rename collision (race against a sibling enricher / scanner) the
// existing file is verified for byte-equivalence by SHA-256 hash
// compare. A SHA-256 of the streamed bytes is computed inline (via
// io.MultiWriter) so the streaming property is preserved — neither
// the streamed content nor the on-disk file is buffered in full
// memory. Pre-fix accepted on size-match alone; that contradicted
// the existing writeArtworkAtomic rationale (size-only is insufficient
// because two different images can share a byte length, and a partial
// write from a prior crash on the destination could leave correct-
// sized but corrupt content) (qodo correctness review on PR #123).
//
// Caller is responsible for closing src when it's an io.ReadCloser
// (HTTP body); the helper signature is io.Reader so a buffered byte
// slice can also be tested via bytes.NewReader without a fake closer.
//
// `maxBytes` parameter (not `max`) so it doesn't shadow Go 1.21's
// builtin `max` (CodeRabbit nit on PR #123).
func writeArtworkAtomicStream(root, path string, src io.Reader, maxBytes int64) error {
	// SECOND LAYER, under the MBID shape checks every caller runs. The
	// alphabet a valid UUID draws from makes traversal impossible, so
	// this can only fire once a shape check has been lost — which is
	// exactly when it is worth having, because the next line is an
	// os.MkdirAll that CREATES whatever parents the path names.
	//
	// fsutil.IsUnderAny, not a prefix compare and not a hand-rolled
	// filepath.Rel: it is the tree's canonical containment check, it
	// resolves symlinks on BOTH sides (so a symlinked parent cannot be
	// written through), it treats a cross-volume Rel error on Windows as
	// NOT nested, and it compares in the filesystem's own case
	// sensitivity. Failing closed on all three is the point.
	//
	// An empty root disables the check rather than refusing everything:
	// this helper predates the bound and a caller that has no root to
	// offer is a programming error worth surfacing as a test failure,
	// not a runtime refusal of every artwork write. Production callers
	// all pass one.
	if root != "" && fsutil.IsUnderAny(path, []string{root}) == "" {
		return fmt.Errorf("artwork path %q is outside the cache directory", filepath.Base(path))
	}
	// THIRD LAYER: what the bytes ARE. Every caller of this helper writes
	// into a `<mbid>-<size>.jpg` path that /v1/artwork later serves as
	// `Content-Type: image/jpeg`, from a body an UPSTREAM chose — CAA,
	// iTunes, or Atlas. Nothing between the socket and this write looked
	// at the bytes, so a hostile or broken upstream could park an
	// arbitrary payload behind an image URL the app renders.
	//
	// Refuses anything that is not a recognised image. Deliberately NOT
	// JPEG-only, though that is what this path's contract says (see
	// internal/manifest/artwork_scale.go: "a verbatim PNG write would put
	// PNG bytes behind an image/jpeg label", which is why the SCANNER
	// transcodes PNG rather than storing it): CAA can serve PNG, those
	// covers render today because browsers and iOS sniff, and dropping
	// them inside a security fix would be a user-visible regression
	// bought for nothing — the arbitrary-payload hole closes either way.
	// Transcode-or-refuse for the PNG case is a separate decision; the
	// warning below is what stops it staying invisible.
	sniffed := bufio.NewReader(src)
	head, perr := sniffed.Peek(len(pngMagic))
	switch {
	case perr != nil && perr != io.EOF:
		return perr
	case bytes.HasPrefix(head, jpegSOI):
		// The contract shape.
	case bytes.HasPrefix(head, pngMagic):
		logger.Warn("artwork upstream served PNG into a .jpg cache path; stored verbatim",
			"path", filepath.Base(path))
	default:
		return errNotAnImage
	}
	src = sniffed
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	// Belt-and-braces chmod: MkdirAll is umask-affected. 0o700 has no
	// group/other bits to mask, so on every Unix `os.MkdirAll` lands
	// at exactly 0o700 regardless of umask, but the explicit Chmod
	// future-proofs against either a refactor that loosens the
	// requested mode OR the historical behavior on non-Unix.
	// Mirror of the auth/config setup pattern (qodo on PR #123).
	if err := os.Chmod(filepath.Dir(path), 0o700); err != nil && !os.IsNotExist(err) {
		// Don't fail on a chmod error for a cache directory — the
		// directory creation itself succeeded; this is a best-effort
		// hardening pass.
		logger.Debug("artwork cache chmod hardening", "dir", filepath.Dir(path), "err", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".caa-*.jpg.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup && tmpName != "" {
			_ = os.Remove(tmpName)
		}
	}()
	defer func() { _ = tmp.Close() }()

	// io.MultiWriter tees every byte to disk AND a SHA-256 hash sink
	// in a single pass. The hash is consumed only on rename-collision
	// for byte-equivalence verification — fast path pays one hash
	// (~1 GB/s on Apple Silicon) for a multi-MB image, well below
	// network fetch latency.
	hasher := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, hasher), io.LimitReader(src, maxBytes+1))
	if err != nil {
		return err
	}
	if n > maxBytes {
		return fmt.Errorf("artwork exceeds %d-byte limit", maxBytes)
	}
	// Refuse zero-byte writes. The buffered `writeArtworkAtomic` /
	// pre-streaming iTunes path implicitly guarded this via a
	// `len(itData) > 0` check at the call site; the streaming
	// refactor (PR #143) dropped that, so a 200 OK with an empty
	// body would land a 0-byte file on disk that ensureArtworkCached
	// then treats as a permanent cache hit (the existence check is
	// `os.Stat(path) == nil` with no size validation). Refusing
	// here benefits all streaming callers (CAA release, CAA
	// release-group, iTunes) — an empty 200 from any of them is
	// equally bogus (qodo bot review on PR #143).
	//
	// UNREACHABLE since the image-signature check above, which an empty
	// body cannot clear — three magic bytes mean n >= 3 by the time
	// execution gets here. Kept rather than deleted because it guards a
	// DIFFERENT property (what landed on disk) from a different premise,
	// and the signature gate is the kind of thing a future change might
	// relax for one caller. Left with this note instead of silently: a
	// branch whose comment explains a live hazard, sitting in code that
	// can no longer reach it, is how the next reader misjudges what is
	// protecting what.
	if n == 0 {
		return fmt.Errorf("artwork body was empty")
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	streamedHash := hasher.Sum(nil)

	if err := atomicwrite.RenameWithRetry(tmpName, path); err != nil {
		// Race / locking window: existing destination present. Verify
		// byte-equivalence via streaming SHA-256 over the existing file
		// — neither side is buffered in full memory. Size mismatch
		// short-circuits before the read.
		info, statErr := os.Stat(path)
		if statErr != nil || info.Size() != n {
			return err
		}
		existingHash, hashErr := hashFile(path)
		if hashErr != nil || !bytes.Equal(existingHash, streamedHash) {
			return err
		}
		// Existing file is byte-equivalent — accept the rename failure
		// and let the deferred tmp cleanup remove our orphan. Caller
		// gets a successful result, same as a normal rename.
		return nil
	}
	cleanup = false
	return nil
}

// hashFile streams the file at path through SHA-256 and returns the
// digest. Used by writeArtworkAtomicStream's rename-collision path
// to verify an existing destination is byte-equivalent to the
// streamed write — the streaming property of the helper depends on
// neither side ever loading the full content into memory.
func hashFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return nil, err
	}
	return h.Sum(nil), nil
}

// writeArtworkAtomic is the buffered atomic-write helper for
// enricher-side artwork cache writes. Routes through the shared
// `internal/atomicwrite.WriteBytes` helper so the tmp-file +
// fsync + rename-with-retry + byte-equality fallback contract
// stays defined in exactly one place. The `.caa-*.jpg.tmp` prefix
// is preserved as the diagnostic shape: a stale tmp left on disk
// after a crash tells operators the enricher (CAA / iTunes /
// Deezer fetch) was the writer — not the scanner-side path
// (which uses `.scan-*.jpg.tmp`).
//
// concurrent reader never sees a torn file.
//
// Cache directory perms are 0o700 (owner-only) — application-owned
// caches shouldn't be world-readable on POSIX. Mirrors the
// scanner-side `writeArtworkAtomicScan` so whichever writer touches
// the dir first creates it at the same mode. Upgrades from prior
// 0o755 deployments are accepted: existing dirs keep their mode
// until a clean install / rmdir; new dirs land at 0o700.
//
// **Prefer `writeArtworkAtomicStream` for new code.** The buffered
// shape exists for the byte-equivalence collision check on the
// scanner-side path; the enricher should stream straight from HTTP.
func writeArtworkAtomic(path string, data []byte) error {
	return atomicwrite.WriteBytes(path, data, ".caa-*.jpg.tmp")
}

func cacheKey(artist, album string) string { return artist + "\x00" + album }

// albumEditionSuffixRE matches a trailing parenthesised or bracketed qualifier —
// "(Deluxe Version)", "(Expanded Edition)", "(Remastered)", "(2020 Deluxe)",
// "(Original Motion Picture Soundtrack)".
//
// Deliberately generic rather than a keyword list: the qualifiers in the wild
// are endless ("Super Deluxe", "Remastered Hi-Res Version", "Japanese edition"),
// and a list would need extending forever. Anchored to the END, so a title that
// OPENS with a parenthetical — "(I Can't Get No) Satisfaction" — is untouched.
var albumEditionSuffixRE = regexp.MustCompile(`\s*[\(\[][^\(\)\[\]]*[\)\]]\s*$`)

// stripAlbumEditionSuffix removes one trailing edition qualifier, returning ""
// when there is nothing to strip or stripping would empty the title.
func stripAlbumEditionSuffix(album string) string {
	out := strings.TrimSpace(albumEditionSuffixRE.ReplaceAllString(album, ""))
	if out == "" || out == strings.TrimSpace(album) {
		return ""
	}
	return out
}

// searchReleaseWithFallbacks resolves an album, retrying with a broader query
// when the tags as written don't match MusicBrainz.
//
// The first attempt is what the enricher has always done: the track's OWN
// artist plus the album title verbatim. Two things make that miss on
// well-formed libraries:
//
//   - COMPILATIONS. A release credited to "Various Artists" can never match a
//     track whose artist is "Bon Jovi", so every track on every compilation
//     fails — permanently, since a miss stamps enriched_at. AlbumArtist is what
//     the release is actually credited to. The same holds wherever the
//     per-track artist is narrower than the release credit, and for files whose
//     artist tag is junk: "Load" by "[ME] Load [145412591] [1996]" misses,
//     "Load" by "Metallica" resolves.
//   - EDITION SUFFIXES. "Goats Head Soup (2020 Deluxe)" is not a MusicBrainz
//     release title; "Goats Head Soup" is.
//
// Measured on 180 sampled albums the production bridge had given up on: 67
// recovered by the artist retry, 25 by the suffix retry, 7 needed both —
// 99 of 180 (55%).
//
// Only reached on a cache MISS, and the caller caches the outcome under the
// original (artist, album) key, so an album pays these at most once per process
// no matter how many tracks it has.
//
// ERROR SEMANTICS ARE UNCHANGED. A fallback runs only after a clean (nil, nil)
// "no plausible match". Any error — transient or persistent — returns
// immediately, exactly as the single-attempt version did, so the caller's
// transient-retry and negative-cache contracts still hold.
func (e *Enricher) searchReleaseWithFallbacks(ctx context.Context, t *manifest.Track) (*SearchResult, error) {
	// Shapes, order, dedup and cap all live in buildReleaseLadder — see
	// its docblock for why the order is strictly additive.
	attempts := buildReleaseLadder(t.Artist, t.AlbumArtist, t.Album)

	for i, a := range attempts {
		// Pace every attempt, not just the first — these are real upstream
		// calls and the politeness contract is per-request.
		if !sleepCtx(ctx, e.mbMinInterval()) {
			return nil, ctx.Err()
		}
		res, err := e.mb.SearchRelease(ctx, a.artist, a.album)
		if err != nil {
			return nil, err
		}
		if res != nil {
			// Gate on "we asked something other than the tags", not on the
			// rung INDEX — dropping an unanswerable rung can make a fallback
			// rung index 0, and this line is the operator's only measure of
			// what the ladder buys. Same reasoning as the artist ladder's.
			if foldName(a.artist) != foldName(t.Artist) || foldTitle(a.album) != foldTitle(t.Album) {
				logger.Info("MB search matched on a fallback query",
					"path", t.Path, "attempt", i,
					"searchedArtist", a.artist, "searchedAlbum", a.album)
			}
			return res, nil
		}
	}
	return nil, nil
}

// sleepCtx sleeps for d or until ctx is done. Returns true if the sleep
// completed normally.
//
// Uses `time.NewTimer` + `Stop` rather than `time.After` so that on
// the cancellation path the underlying timer is released immediately
// instead of remaining in the runtime's timer heap until d elapses
// (qodo bot review on PR #140). Matters more now that the helper is
// invoked from six additional rate-pacing call sites with intervals
// up to several seconds — a SIGTERM mid-pace would otherwise leave a
// pending timer per in-flight enrichOne call until the original
// duration elapsed. Fast-path d <= 0 returns true without scheduling.
func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		// Stop returns false if the timer already fired or was stopped;
		// in the "already fired" race we drain the channel so the
		// runtime can reclaim the timer cleanly.
		if !t.Stop() {
			select {
			case <-t.C:
			default:
			}
		}
		return false
	}
}

// decodeArtistCacheValue splits an artistCache value into its MBID and the
// canonical artist name the MusicBrainz search matched. Values are written
// as `<mbid>\x00<canonicalName>` by resolveArtist.
//
// NUL is the separator because it cannot occur in an MBID (hex + dashes) and
// the sibling cache-KEY builders already rely on that property. A value with
// no separator — or with an empty name half — yields the caller's fallback
// name, so the decode is total over anything the cache could hold.
func decodeArtistCacheValue(cached, fallbackName string) (mbid, imageName string) {
	sep := strings.IndexByte(cached, 0)
	if sep < 0 {
		return cached, fallbackName
	}
	if name := cached[sep+1:]; name != "" {
		return cached[:sep], name
	}
	return cached[:sep], fallbackName
}
