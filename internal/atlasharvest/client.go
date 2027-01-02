package atlasharvest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/authredirect"
	"github.com/acoseac/1-bit-bridge/internal/ctxerr"
)

// ArtistMeta is the harvested bio the client hands to the sink. Found=false is a
// tombstone (Atlas checked, nothing) so the overlay stops re-querying.
type ArtistMeta struct {
	MBID       string
	Found      bool
	Bio        string
	BioSummary string
	Genres     []string
	Source     string // "lastfm" | "tadb" (attribution provenance)
	SourceURL  string
}

// ReleaseMeta is the harvested album text (description / record label / genre)
// the client hands to the sink (Phase D). Unlike ArtistMeta, it is emitted ONLY
// when the harvest actually resolved something — an empty release leaves no
// overlay row, so the on-demand resolver can still fill it when the album is
// viewed, and the next harvest cycle stores it once a CC source has the text.
type ReleaseMeta struct {
	MBID        string
	Found       bool
	Description string
	RecordLabel string
	Genres      []string
	Source      string // description attribution: wikipedia|bandcamp|lastfm|qobuz
	SourceURL   string
}

// MBIDSource enumerates the library's distinct artist + release GIDs to submit.
type MBIDSource interface {
	DistinctArtistMBIDs(ctx context.Context) ([]string, error)
	DistinctReleaseMBIDs(ctx context.Context) ([]string, error)
	// DistinctReleaseTextMBIDs are release MBIDs needing TEXT only (album
	// description) — MB-matched albums that kept local artwork, so they aren't
	// in the cover (DistinctReleaseMBIDs) set but iOS still reads their "About
	// this album" by release MBID. Submitted as text-only release subs (Phase D).
	DistinctReleaseTextMBIDs(ctx context.Context) ([]string, error)
}

// CoverRefetcher re-fetches a release's premium cover from Atlas, overwriting
// the local cache ONLY when Atlas now serves a premium (non-CAA) one. Returns
// true when a premium cover was written. Satisfied by a thin adapter over the
// enricher's authenticated premium-cover fetcher. Nil disables cover harvest.
//
// Error contract: (false, nil) is a genuine "premium not ready yet" miss (it
// counts toward the attempt cap). A non-nil error is transient (the cover stays
// pending, attempt NOT burned) — the adapter MUST return ErrNoCredential when no
// usable credential is available so the sweep stops the whole tick, and
// ErrCoversPaused when it asked Atlas nothing, or took no answer, because the
// premium covers are switched off.
type CoverRefetcher interface {
	RefetchPremium(ctx context.Context, releaseMBID string) (bool, error)
}

// ErrNoCredential signals a CoverRefetcher had no usable Atlas credential — the
// refresh sweep stops the tick on it (every remaining release would fail the
// same way) rather than spamming the log.
var ErrNoCredential = errors.New("atlasharvest: refetcher has no usable credential")

// ErrCoversPaused signals a CoverRefetcher asked Atlas for no premium cover,
// or took no answer about one, because enrichment is switched off
// (enrich.enabled, backlog B617). It is no answer, so neither a miss nor a
// failure: the sweep ends its cover leg for the tick, settles what it had
// already learnt, says nothing, and leaves every other pending cover and its
// attempt count as they are, however many ticks the switch stays off. A miss
// would count toward maxCoverRefetchAttempts and drop the cover. The tick's
// other legs run.
var ErrCoversPaused = errors.New("atlasharvest: premium covers are paused while enrichment is off")

// MetaSink caches a harvested (or tombstoned) artist bio. manifest.Store
// satisfies this via a thin adapter in the wiring.
type MetaSink interface {
	UpsertArtistMeta(ctx context.Context, m ArtistMeta) error
	UpsertReleaseMeta(ctx context.Context, m ReleaseMeta) error
}

// errUnauthorized signals Atlas rejected the token (401/403) — the client wipes
// the credential so it stops hammering a dead token until the app re-provisions.
var errUnauthorized = errors.New("atlasharvest: token rejected by atlas")

// Client runs the bridge side of the bulk harvest: submit library artist GIDs,
// delta-sync the harvested bios into the overlay. One long-lived goroutine; all
// pacing is interval-based + bounded by Atlas's own per-source rate limits.
type Client struct {
	State     *StateStore
	MBIDs     MBIDSource
	Sink      MetaSink
	Refetcher CoverRefetcher // optional; nil = artist-bio harvest only (no cover harvest)
	// Booklets + BookletFiles wire the PDF-booklet check/fetch loops
	// (booklets.go). Both optional: nil Booklets disables the feature
	// entirely; nil BookletFiles disables only the download sweep (checks
	// still record availability for the wire tag).
	Booklets     BookletSink
	BookletFiles BookletFileStore
	// Lyrics wires the network lyrics tier (lyrics.go). Optional; nil disables
	// it outright, the same way a nil Booklets disables booklets.
	Lyrics LyricsSink
	// LyricsPacing overrides the gap between recording requests. Zero = the
	// lyricsPacing default, which is what production uses; the suite sets it
	// so a budget-sized sweep is not 20 seconds of sleeping.
	LyricsPacing time.Duration
	// LyricsEnabled is read LIVE, per tick, so the setting hot-applies.
	//
	// The sink above is wired unconditionally and this is the gate — "always
	// construct, never stop", the shape the job pools use. Constructing
	// conditionally instead made the nil-ness of `Lyrics` the gate, and a gate
	// that lives in a boot-time `if` cannot be turned on without a restart,
	// while every reader on the console was already reading the flag live.
	//
	// Nil means OFF. A nil predicate on a feature that makes outbound requests
	// and writes `indexed_at` is not a thing to guess about.
	LyricsEnabled func() bool
	// ScanInProgress reports whether a library (re)scan is currently running.
	// Optional (nil = never in progress). Wired to manifest.Scanner.IsScanning
	// in cmd/bridge so the booklet orphan GC (gcBooklets) is SKIPPED while a
	// wipe+rescan (admin root add/remove) leaves DistinctAlbumReleaseMBIDs
	// returning a NON-empty-but-partial universe — GC'ing against that would
	// delete every filesystem album's booklet row + cached PDF, then re-fetch
	// them next cycle (iOS booklet chips blink off/on). See gcBooklets.
	ScanInProgress func() bool
	HTTP           *http.Client
	Log            *slog.Logger
	Now            func() time.Time

	// ScanInFlight reports whether any scan is running, a scan of one folder
	// included, which ScanInProgress leaves out. Optional (nil = none). Wired
	// to manifest.Scanner.ScanInFlight in cmd/bridge; the booklet tag repair
	// stands down while it holds. See repairBookletTags.
	ScanInFlight func() bool

	// tagRepairBegan is when the last attempt at the booklet tag repair began,
	// and tagRepairWatermark the library's watermark as read just before the
	// last one that ended well, both zero until then. No lock: the run loop's
	// goroutine alone touches them.
	tagRepairBegan     time.Time
	tagRepairWatermark int64

	// bookletPriority channel plumbing (lazily built; see bookletPriority).
	bookletPriorityOnce sync.Once
	bookletPriorityCh   chan string

	// releaseCool holds a per-release "do not ask again before" stamp for the
	// lyrics sweep, so one upstream that cannot answer about one release is
	// skipped rather than re-requested on every tick. See coolRelease.
	//
	// In-process on purpose, and NOT an attempt row: only an upstream that
	// ANSWERED may write a verdict, and a transport failure has answered
	// nothing about the album. Losing this on restart is correct — a restart
	// is exactly when it is worth asking again.
	//
	// Guarded because the map is long-lived rather than per-sweep and this
	// package is growing an operator surface over the same state; the run
	// loop is its only writer today, but "today" is how the rest of this file
	// got its comments.
	releaseCoolMu sync.RWMutex
	releaseCool   map[string]time.Time

	// SubmitInterval is the re-submit cadence (re-submitting is idempotent at
	// Atlas, but cheap to skip) — catches artists added since the last submit.
	SubmitInterval time.Duration
	PollInterval   time.Duration // tick cadence
	SubmitChunk    int           // artist GIDs per submit POST
	ResultsLimit   int           // results page size

	// RequestTimeout / BulkTimeout are the PER-REQUEST deadlines, one tier
	// per payload size: RequestTimeout for the bounded JSON exchanges,
	// BulkTimeout for a results page or a booklet PDF. Zero = the
	// defaultHarvest*Timeout defaults, which is what production uses — see
	// defaultHarvestHTTPClient for why this is two context deadlines rather
	// than one http.Client.Timeout.
	RequestTimeout time.Duration
	BulkTimeout    time.Duration
}

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Client) log() *slog.Logger {
	if c.Log != nil {
		return c.Log
	}
	return slog.Default()
}

// defaultHarvestHTTPClient deliberately carries NO overall timeout, and must
// not regain one.
//
// http.Client.Timeout caps the ENTIRE exchange INCLUDING the body read, so a
// single value cannot serve both a small ack and this package's large-payload
// legs (a results page up to resultsDecodeMaxBytes, a booklet PDF up to
// maxBookletBytes). Sized for the ack it kills every large transfer
// permanently — the exact failure internal/updater hit in PR #374, where a 10s
// poll timeout killed multi-MiB downloads on any link slower than ~1.5 MB/s and
// the retry walked into the same wall forever. Here it also compounds the
// booklet queue: a fetch that can't finish inside the cap re-enters the sweep,
// and a results page approaching its 32 MiB cap stalls the cursor exactly as
// that constant's own comment warns.
//
// Each leg sets its own context.WithTimeout instead, sized to its payload —
// requestTimeout for the bounded JSON exchanges, bulkTimeout for the two large
// ones. Mirrors internal/updater's timeout-free download client.
//
// Its redirects are stayOnHTTPS's, as those of every client httpClient hands
// out are.
var defaultHarvestHTTPClient = stayOnHTTPS(&http.Client{Timeout: 0})

// errLeftHTTPS is the harvest's refusal of a redirect away from https. It
// names no address. net/http hands it back inside an error that does, so both
// places that send a request take it out of there (bareRefusal).
var errLeftHTTPS = errors.New("atlasharvest: a redirect away from https was not followed")

// redirectLimit is net/http's own bound on a redirect chain, which a client
// that sets a policy of its own loses: a chain ends with its tenth request.
const redirectLimit = 10

// stayOnHTTPS returns a copy of hc for the harvest's requests, whose redirects
// stay on https once their chain began there. hc itself is never written to.
//
// The copy is built over authredirect.Guard, which drops the token from a hop
// that leaves https, and the policy Guard asks after that refuses the hop
// (errLeftHTTPS). What counts is the chain's first request: StateStore holds
// an https base or none, so every chain of the harvest begins on https, and
// one that began on plain http, which only a test's does, is left alone. A
// redirect to another https address is followed, one of the home network's
// included, since an Atlas at home with a valid certificate is a normal setup.
//
// Then come net/http's limit on a chain and, last, the policy the caller set
// on hc, if any.
func stayOnHTTPS(hc *http.Client) *http.Client {
	c := *hc
	callers := c.CheckRedirect
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) > 0 && via[0].URL.Scheme == "https" && req.URL.Scheme != "https" {
			return errLeftHTTPS
		}
		if len(via) >= redirectLimit {
			return errors.New("stopped after 10 redirects")
		}
		if callers != nil {
			return callers(req, via)
		}
		return nil
	}
	return authredirect.Guard(&c)
}

// bareRefusal hands back errLeftHTTPS alone where err holds it, and any other
// error as it is.
func bareRefusal(err error) error {
	if errors.Is(err, errLeftHTTPS) {
		return errLeftHTTPS
	}
	return err
}

const (
	// defaultHarvestRequestTimeout bounds one small JSON exchange (a submit
	// ack, a booklet-availability verdict — the defaultDecodeMaxBytes legs).
	defaultHarvestRequestTimeout = 30 * time.Second
	// defaultHarvestBulkTimeout bounds one large-payload exchange: a harvest
	// results page (resultsDecodeMaxBytes, 32 MiB) or a booklet PDF
	// (maxBookletBytes, 64 MiB). 15 min ⇒ a ~73 KB/s floor on the largest
	// payload — matches the updater's download budget, and is a hang guard
	// rather than a throughput expectation.
	defaultHarvestBulkTimeout = 15 * time.Minute
)

// httpClient is the client every harvest request goes through: the default
// one, or the copy stayOnHTTPS makes of the caller's.
func (c *Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return stayOnHTTPS(c.HTTP)
	}
	return defaultHarvestHTTPClient
}

func (c *Client) requestTimeout() time.Duration {
	if c.RequestTimeout > 0 {
		return c.RequestTimeout
	}
	return defaultHarvestRequestTimeout
}

func (c *Client) bulkTimeout() time.Duration {
	if c.BulkTimeout > 0 {
		return c.BulkTimeout
	}
	return defaultHarvestBulkTimeout
}

func (c *Client) submitInterval() time.Duration {
	if c.SubmitInterval > 0 {
		return c.SubmitInterval
	}
	return 6 * time.Hour
}

func (c *Client) pollInterval() time.Duration {
	if c.PollInterval > 0 {
		return c.PollInterval
	}
	return 60 * time.Second
}

func (c *Client) submitChunk() int {
	if c.SubmitChunk > 0 {
		return c.SubmitChunk
	}
	return 500
}

func (c *Client) resultsLimit() int {
	if c.ResultsLimit > 0 {
		return c.ResultsLimit
	}
	return 200
}

// Run drives the harvest until ctx is cancelled. Ticks immediately, then on
// PollInterval. A tick is a no-op when no usable credential is provisioned, so
// the loop runs cheaply (one snapshot) until the app provisions one.
func (c *Client) Run(ctx context.Context) {
	t := time.NewTicker(c.pollInterval())
	defer t.Stop()
	c.tick(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.tick(ctx)
		}
	}
}

// tick runs one pass over the legs, in order. A leg starts only while ctx is
// live: a shutdown that cancels the tick part-way ends it there, rather than
// starting each later leg only for it to fail on the same cancelled context
// and report a line of its own (TestATickStoppedByShutdownReportsNothingAndStopsThere).
func (c *Client) tick(ctx context.Context) {
	st := c.State.Snapshot()
	if !credentialUsable(st, c.now()) {
		return
	}
	legs := []func(){
		func() {
			if !submitDue(st, c.now(), c.submitInterval()) {
				return
			}
			if err := c.submitAll(ctx, st); err != nil {
				c.handleErr(ctx, "submit", err)
			} else if err := c.State.SetLastSubmit(st.AtlasBaseURL, c.now()); err != nil {
				c.log().WarnContext(ctx, "atlasharvest.state.persist_failed", "phase", "submit", "error", err)
			}
		},
		func() {
			if err := c.pollResults(ctx); err != nil {
				c.handleErr(ctx, "poll", err)
			}
		},
		func() { c.refreshCovers(ctx) },
		func() {
			if c.Booklets != nil {
				c.tickBooklets(ctx, st)
			}
		},
		// Routed through handleErr like every other leg, so an Atlas token
		// rejection on this path wipes the credential rather than being
		// swallowed — the defect the booklet FETCH leg had until it was given
		// the same treatment.
		func() {
			if c.Lyrics == nil {
				return
			}
			if err := c.tickLyrics(ctx, st); err != nil {
				c.handleErr(ctx, "lyrics", err)
			}
		},
	}
	for _, leg := range legs {
		if ctx.Err() != nil {
			return
		}
		leg()
	}
}

// tickBooklets runs the booklet legs of one tick: the interval-gated
// availability check (stamped on success AND on endpoint-missing so a
// pre-booklet Atlas is probed once per interval, never per tick; transient
// errors leave the stamp alone → retried next tick, mirroring the submit
// leg), the tag repair, which keeps a pace of its own, and the budget-bounded
// fetch sweep.
func (c *Client) tickBooklets(ctx context.Context, st State) {
	if bookletsCheckDue(st, c.now(), c.submitInterval()) {
		err := c.checkBooklets(ctx, st)
		switch {
		case errors.Is(err, errBookletEndpointMissing):
			// Pre-booklet Atlas: never trips the credential-wipe path.
			c.log().InfoContext(ctx, "atlasharvest.booklets_unsupported_by_atlas")
		case err != nil:
			c.handleErr(ctx, "booklets_check", err)
		}
		if err == nil || errors.Is(err, errBookletEndpointMissing) {
			if serr := c.State.SetLastBookletCheck(c.now()); serr != nil {
				c.log().WarnContext(ctx, "atlasharvest.state.persist_failed", "phase", "booklets", "error", serr)
			}
		}
	}
	// Whatever came of the check: the repair asks Atlas nothing.
	c.repairBookletTags(ctx)
	// The fetch leg returns errUnauthorized when Atlas rejects the token on a
	// PDF fetch — route it through handleErr so the credential is wiped, the
	// same as the check leg above and the submit/poll legs. Pre-fix the fetch
	// path swallowed the rejection, leaving a dead token in place until a later
	// tick's poll happened to catch it.
	if ferr := c.fetchBooklets(ctx); ferr != nil {
		c.handleErr(ctx, "booklets_fetch", ferr)
	}
}

const (
	// maxCoverRefetchAttempts is how many CAA misses a pending release tolerates
	// before it's dropped — Tidal likely has no album for that barcode, so the
	// cover will never go premium and re-fetching it forever is waste.
	maxCoverRefetchAttempts = 6
	// coverRefreshPerTick bounds how many pending covers a single tick re-fetches
	// so a large backlog paces against Atlas's public-tier rate limit over ticks
	// rather than bursting.
	coverRefreshPerTick = 100
)

// refreshCovers re-fetches a bounded batch of pending release covers from Atlas
// (premium-gated): a premium hit settles the entry (the local cache is upgraded);
// a CAA miss increments its attempt count and drops it at the cap. No-op without
// a wired refetcher or pending entries.
func (c *Client) refreshCovers(ctx context.Context) {
	if c.Refetcher == nil {
		return
	}
	pending := c.State.PendingCoversSnapshot()
	if len(pending) == 0 {
		return
	}
	var resolved, missed []string
	processed := 0
	for mbid := range pending {
		if processed >= coverRefreshPerTick || ctx.Err() != nil {
			break
		}
		processed++
		got, err := c.Refetcher.RefetchPremium(ctx, mbid)
		if err != nil {
			// Transient: leave the cover pending WITHOUT burning an attempt. No
			// credential means every remaining release fails the same way, so
			// stop the tick rather than spam; so does a pause (enrichment off),
			// silently, since nothing failed; other errors (5xx) just skip this
			// one and try the rest.
			if errors.Is(err, ErrNoCredential) || errors.Is(err, ErrCoversPaused) {
				break
			}
			// A refetch the shutdown stopped is not reported; the loop
			// ends at its next check, and the cover stays pending.
			if failure := ctxerr.WithoutCancellation(ctx, err); failure != nil {
				c.log().WarnContext(ctx, "atlasharvest.cover_refetch_failed", "mbid", mbid, "error", failure.Error())
			}
			continue
		}
		if got {
			resolved = append(resolved, mbid)
		} else {
			missed = append(missed, mbid)
		}
	}
	if len(resolved) == 0 && len(missed) == 0 {
		return
	}
	if err := c.State.SettlePendingCovers(resolved, missed, maxCoverRefetchAttempts); err != nil {
		c.log().WarnContext(ctx, "atlasharvest.pending_covers.settle_failed", "error", err)
	}
	if len(resolved) > 0 {
		c.log().InfoContext(ctx, "atlasharvest.covers_upgraded", "count", len(resolved))
	}
}

func credentialUsable(st State, now time.Time) bool {
	if st.Token == "" || st.AtlasBaseURL == "" {
		return false
	}
	return st.ExpiresAt.IsZero() || now.Before(st.ExpiresAt)
}

func submitDue(st State, now time.Time, interval time.Duration) bool {
	return st.LastSubmitAt.IsZero() || now.Sub(st.LastSubmitAt) >= interval
}

// handleErr wipes the credential on an auth rejection (so the app re-provisions)
// and otherwise just logs — transient failures retry on the next tick.
//
// ctx is the LOOP's context, and that is what makes it the right one to ask:
// every request runs on a per-request timeout derived from it, so a request
// that ran out of time fails with a deadline while the loop is live, and is
// reported. Only the loop's own cancellation, a shutdown, is quiet.
func (c *Client) handleErr(ctx context.Context, phase string, err error) {
	if errors.Is(err, errUnauthorized) {
		// An answer to a request abandoned by shutdown cannot revoke the
		// credential. A per-request timeout leaves this context live.
		if ctx.Err() != nil {
			return
		}
		c.log().WarnContext(ctx, "atlasharvest.token_rejected", "phase", phase)
		if cerr := c.State.Clear(); cerr != nil {
			c.log().WarnContext(ctx, "atlasharvest.clear_failed", "error", cerr)
		}
		return
	}
	if failure := ctxerr.WithoutCancellation(ctx, err); failure != nil {
		c.log().WarnContext(ctx, "atlasharvest.tick_error", "phase", phase, "error", failure)
	}
}

type submitRequest struct {
	MBIDs            []string `json:"mbids"`
	ReleaseMBIDs     []string `json:"releaseMbids,omitempty"`
	TextReleaseMBIDs []string `json:"textReleaseMbids,omitempty"`
}

type submitResponse struct {
	Accepted int `json:"accepted"`
	Rejected int `json:"rejected"`
}

func (c *Client) submitAll(ctx context.Context, st State) error {
	artists, err := c.MBIDs.DistinctArtistMBIDs(ctx)
	if err != nil {
		return fmt.Errorf("enumerate artist mbids: %w", err)
	}
	// Release covers are only submitted when a refetcher is wired — otherwise
	// Atlas would resolve covers the bridge never picks up locally.
	var releases []string
	if c.Refetcher != nil {
		releases, err = c.MBIDs.DistinctReleaseMBIDs(ctx)
		if err != nil {
			return fmt.Errorf("enumerate release mbids: %w", err)
		}
	}
	// Album TEXT is submitted regardless of the refetcher — it needs no cover,
	// just the description overlay iOS reads by release MBID. These are the
	// MB-matched-but-local-artwork albums the cover set misses.
	textReleases, err := c.MBIDs.DistinctReleaseTextMBIDs(ctx)
	if err != nil {
		return fmt.Errorf("enumerate text release mbids: %w", err)
	}
	if len(artists) == 0 && len(releases) == 0 && len(textReleases) == 0 {
		return nil
	}
	chunk := c.submitChunk()
	const (
		kindArtist      = "artist"
		kindRelease     = "release"
		kindTextRelease = "textRelease"
	)
	postChunks := func(mbids []string, kind string) error {
		for i := 0; i < len(mbids); i += chunk {
			end := i + chunk
			if end > len(mbids) {
				end = len(mbids)
			}
			req := submitRequest{}
			switch kind {
			case kindRelease:
				req.ReleaseMBIDs = mbids[i:end]
			case kindTextRelease:
				req.TextReleaseMBIDs = mbids[i:end]
			default:
				req.MBIDs = mbids[i:end]
			}
			var resp submitResponse
			if err := c.postJSON(ctx, st, "/v1/atlas/harvest/submit", req, &resp); err != nil {
				return err
			}
		}
		return nil
	}
	if err := postChunks(artists, kindArtist); err != nil {
		return err
	}
	if err := postChunks(releases, kindRelease); err != nil {
		return err
	}
	if err := postChunks(textReleases, kindTextRelease); err != nil {
		return err
	}
	c.log().InfoContext(ctx, "atlasharvest.submitted", "artists", len(artists), "releases", len(releases), "textReleases", len(textReleases))
	return nil
}

type resultItem struct {
	MBID        string   `json:"mbid"`
	Kind        string   `json:"kind"` // "artist" | "release" (older atlas omits → "")
	Status      string   `json:"status"`
	Found       bool     `json:"found"`
	Bio         string   `json:"bio"`
	BioSummary  string   `json:"bioSummary"`
	Description string   `json:"description"` // release album description (Phase D)
	RecordLabel string   `json:"recordLabel"` // release record label (Phase D)
	Genres      []string `json:"genres"`
	Source      string   `json:"source"`
	SourceURL   string   `json:"sourceUrl"`
	Cursor      int64    `json:"cursor"`
}

type resultsResponse struct {
	Results    []resultItem `json:"results"`
	NextCursor int64        `json:"nextCursor"`
}

func (c *Client) pollResults(ctx context.Context) error {
	limit := c.resultsLimit()
	for {
		st := c.State.Snapshot()
		q := url.Values{}
		q.Set("since", strconv.FormatInt(st.ResultCursor, 10))
		q.Set("limit", strconv.Itoa(limit))
		var resp resultsResponse
		if err := c.getJSONCapped(ctx, st, "/v1/atlas/harvest/results?"+q.Encode(), &resp, resultsDecodeMaxBytes, c.bulkTimeout()); err != nil {
			return err
		}
		var pendingReleases []string
		for _, it := range resp.Results {
			if it.Kind == "release" || it.Kind == "release_text" {
				// "release" carries a cover reverse-resolve: "done" means Atlas
				// enqueued the resolve, so record it for the refresh sweep to
				// re-fetch the (now premium) cover. "release_text" is text-only
				// (the album's cover is served from local artwork), so it never
				// feeds the cover sweep.
				// Shape-gate before the value is PERSISTED. it.MBID is
				// chosen by the upstream — the bridge never checks that a
				// returned MBID is one it submitted — and AddPendingCovers
				// writes it to the state JSON, so an unfiltered value
				// survives restarts and is re-offered to the cover sweep
				// every tick. The sweep's sink refuses it (see cmd/bridge's
				// atlasCoverRefetcher, where it is the leading component of
				// a filepath.Join), but a store full of garbage nobody can
				// act on is its own problem: PendingCovers has no
				// age-based eviction, so anything that lands here stays.
				if it.Kind == "release" && it.Found && isValidMBID(it.MBID) {
					pendingReleases = append(pendingReleases, it.MBID)
				}
				// Album text overlay (Phase D): store only when the harvest actually
				// resolved something (description / label / genre). Empty → no row,
				// so the on-demand resolver can still fill it on view and a later
				// harvest cycle stores it once a CC source has the text.
				if it.MBID != "" && (it.Description != "" || it.RecordLabel != "" || len(it.Genres) > 0) {
					if err := c.Sink.UpsertReleaseMeta(ctx, ReleaseMeta{
						MBID:        it.MBID,
						Found:       true,
						Description: it.Description,
						RecordLabel: it.RecordLabel,
						Genres:      it.Genres,
						Source:      it.Source,
						SourceURL:   it.SourceURL,
					}); err != nil {
						return fmt.Errorf("store release meta %s: %w", it.MBID, err)
					}
				}
				continue
			}
			if err := c.Sink.UpsertArtistMeta(ctx, ArtistMeta{
				MBID:       it.MBID,
				Found:      it.Found,
				Bio:        it.Bio,
				BioSummary: it.BioSummary,
				Genres:     it.Genres,
				Source:     it.Source,
				SourceURL:  it.SourceURL,
			}); err != nil {
				return fmt.Errorf("store %s: %w", it.MBID, err)
			}
		}
		if err := c.State.AddPendingCovers(pendingReleases); err != nil {
			c.log().WarnContext(ctx, "atlasharvest.pending_covers.persist_failed", "error", err)
		}
		advanced := resp.NextCursor > st.ResultCursor
		if advanced {
			if err := c.State.SetCursor(st.AtlasBaseURL, resp.NextCursor); err != nil {
				return fmt.Errorf("advance cursor: %w", err)
			}
		}
		if len(resp.Results) < limit {
			return nil // drained
		}
		// A full page that didn't advance the cursor would re-request the same
		// page forever — stop rather than hammer Atlas in a tight loop.
		if !advanced {
			return fmt.Errorf("harvest results cursor stuck at %d on a full page", st.ResultCursor)
		}
	}
}

// --- HTTP helpers ---

const (
	// defaultDecodeMaxBytes caps most Atlas JSON responses (submit acks,
	// booklet-check verdicts) — small, bounded shapes.
	defaultDecodeMaxBytes = 4 << 20
	// resultsDecodeMaxBytes caps the harvest RESULTS page specifically. A page
	// carries up to resultsLimit (200) items, each with a full artist bio +
	// album description; the 4 MiB default could be exceeded by a page of
	// long-bio artists, and a decode failure there stalls the cursor forever
	// (pollResults returns the error, the cursor never advances, and every tick
	// re-requests the same oversized page). 32 MiB ≈ 200 × 160 KiB per item —
	// comfortably above any realistic bio/description while still bounding a
	// runaway response. Streamed via json.Decoder over a LimitReader, so the cap
	// bounds bytes read, not a preallocated buffer.
	resultsDecodeMaxBytes = 32 << 20
)

// postJSON runs one bounded JSON exchange (submit ack, booklet-availability
// verdict). The deadline covers the body read too, and must therefore outlive
// c.do — hence the cancel deferred here rather than inside the helper.
func (c *Client) postJSON(ctx context.Context, st State, path string, body, out any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	loopCtx := ctx
	ctx, cancel := context.WithTimeout(ctx, c.requestTimeout())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, joinURL(st.AtlasBaseURL, path), bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	return c.do(loopCtx, st, req, out)
}

// getJSONCapped GETs with an explicit decode cap and a matching deadline. The
// two travel TOGETHER on purpose: a bigger permitted body needs proportionally
// longer to arrive. Its one caller today is the results page, which passes
// resultsDecodeMaxBytes with c.bulkTimeout(); a future small-payload GET
// should pass defaultDecodeMaxBytes with c.requestTimeout(). (The former
// getJSON wrapper that paired those defaults had no callers and was dropped
// rather than widened.)
func (c *Client) getJSONCapped(ctx context.Context, st State, path string, out any, maxDecodeBytes int64, timeout time.Duration) error {
	loopCtx := ctx
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, joinURL(st.AtlasBaseURL, path), nil)
	if err != nil {
		return err
	}
	return c.doCapped(loopCtx, st, req, out, maxDecodeBytes)
}

func (c *Client) do(loopCtx context.Context, st State, req *http.Request, out any) error {
	return c.doCapped(loopCtx, st, req, out, defaultDecodeMaxBytes)
}

func (c *Client) doCapped(loopCtx context.Context, st State, req *http.Request, out any, maxDecodeBytes int64) error {
	req.Header.Set("Authorization", "Bearer "+st.Token)
	resp, err := c.httpClient().Do(req)
	if err != nil {
		if loopCtx.Err() != nil {
			return loopCtx.Err() // transport lost the abandoned request
		}
		return bareRefusal(err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		if loopCtx.Err() != nil {
			return loopCtx.Err() // no credential wipe for an abandoned answer
		}
		return errUnauthorized
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return &httpStatusError{Code: resp.StatusCode, Path: req.URL.Path,
			Body: strings.TrimSpace(string(snippet))}
	}
	read := &httpBodyRead{Reader: io.LimitReader(resp.Body, maxDecodeBytes)}
	err = json.NewDecoder(read).Decode(out)
	if err != nil && loopCtx.Err() != nil && (errors.Is(err, io.EOF) || abandonedBodyRead(read.err)) {
		return loopCtx.Err()
	}
	return err
}

// httpBodyRead retains the body reader's error so a decoder's unexpected EOF
// from complete, malformed JSON is not confused with a failed network read.
type httpBodyRead struct {
	io.Reader
	err error
}

func (r *httpBodyRead) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if err != nil {
		r.err = err
	}
	return n, err
}

func abandonedBodyRead(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, io.ErrClosedPipe) || errors.Is(err, net.ErrClosed)
}

// httpStatusError carries the upstream STATUS CODE structurally.
//
// Callers have to tell an upstream that ANSWERED (a 4xx about this resource)
// from one that failed to answer (a 5xx, a timeout), because the two deserve
// opposite treatment: the first is a durable fact worth caching, the second
// must never write a verdict. Classifying that on the message text is the
// substring trap this tree already records — a 4xx whose BODY happens to
// mention "http 503" would be read as transient and retried forever.
//
// The Error() string is byte-identical to the fmt.Errorf it replaced, so every
// log line and every existing assertion on the message is unchanged.
type httpStatusError struct {
	Code int
	Path string
	Body string
}

func (e *httpStatusError) Error() string {
	return fmt.Sprintf("atlas %s: http %d: %s", e.Path, e.Code, e.Body)
}

// isUpstreamAnswered reports whether the upstream gave a durable answer about
// the resource rather than failing to serve it.
//
// 4xx EXCEPT 429 and 408. Both of those are 4xx by number and transient by
// meaning — a rate limit and a request timeout say nothing about whether the
// resource exists — and treating either as an answer would park a perfectly
// real album behind a fortnight-long backoff for being asked at a busy moment.
// 401 and 403 never reach here: doCapped turns them into errUnauthorized above,
// so the credential-wipe path owns them.
func isUpstreamAnswered(err error) bool {
	var he *httpStatusError
	if !errors.As(err, &he) {
		return false
	}
	if he.Code == http.StatusTooManyRequests || he.Code == http.StatusRequestTimeout {
		return false
	}
	return he.Code >= 400 && he.Code < 500
}

func joinURL(base, path string) string {
	return strings.TrimRight(base, "/") + path
}
