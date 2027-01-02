// Coordinator wraps an existing *Pool with the v1.3 operator-driven
// batch-tracking surface. Where Pool knows about per-job dedup and
// worker scheduling, Coordinator knows about:
//
//   - per-batch enrollment (`upscale_batches` rows)
//   - pre-flight projection + disk-space refusal
//   - live per-batch counters bumped from pool callbacks
//   - rolling throughput average for ETA rendering
//   - SSE `upscale.batch` event emission on every counter change
//
// One Coordinator per Pool. Constructed at `bridge serve` boot via
// `NewCoordinator(pool, store, dataDir, log, publish)`; the
// publish closure injects the SSE broker so internal/transcode
// stays free of internal/api as a dependency.
//
// Threading: all DB writes hold their own per-row coordinator lock
// so concurrent pool callbacks (one per worker) can't interleave
// reads with writes on the same `upscale_batches` row. The pool's
// own write contracts (UpsertVariant under s.mu) are independent.

package transcode

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/formatgate"
	"github.com/acoseac/1-bit-bridge/internal/logging"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/google/uuid"
)

// CoordinatorPublishFunc is the broker-emit closure injected at
// NewCoordinator time. cmd/bridge/main.go wires this to
// `broker.Publish("upscale.batch", evt)` so internal/transcode
// doesn't import internal/api / internal/api/event_broker.
//
// Nil-safe: a nil closure (test harness with no broker) is silently
// dropped at the call site. Production deployments always wire it.
type CoordinatorPublishFunc func(evt BatchProgressEvent)

// BatchProgressEvent is the wire shape published on the SSE
// `upscale.batch` topic. Admin Library Inspector + Jobs page render
// from these; the iOS-facing API does NOT consume them (iOS uses
// the per-track `upscale.complete` event from PR #B2 / v1.3).
//
// `BatchID` is stringified UUID for JSON-decode friendliness; the
// raw 16-byte form lives in the SQLite BLOB column.
type BatchProgressEvent struct {
	BatchID        string    `json:"batchID"`
	Path           string    `json:"path"`
	Status         string    `json:"status"`
	TargetRate     int       `json:"targetRate"`
	TargetBits     int       `json:"targetBits"`
	TotalFiles     int       `json:"totalFiles"`
	ProcessedFiles int       `json:"processedFiles"`
	FailedFiles    int       `json:"failedFiles"`
	Error          string    `json:"error,omitempty"`
	UpdatedAt      time.Time `json:"updatedAt"`
}

// ThroughputSnapshot carries the rolling-average derived values the
// admin dashboard renders. Returned by Throughput().
//
// `JobsPerHour` is the rate computed from the most recent
// `throughputWindowSize` completions; `EtaSeconds` is a forward
// projection for the currently-running batches' remaining files
// at that rate (zero when no batch is active or there's
// insufficient sample data).
type ThroughputSnapshot struct {
	JobsPerHour float64 `json:"jobsPerHour"`
	EtaSeconds  float64 `json:"etaSeconds"`
	Samples     int     `json:"samples"`
}

// throughputWindowSize is the rolling-average window. Ten jobs is
// enough to smooth out per-job variance (40 s SoX runs sit next to
// 10 s ones) without making the dashboard ETA lag for two minutes
// after a workload shift. Adjustable; not exposed via config because
// the value isn't operator-tunable in a useful sense.
const throughputWindowSize = 10

// throughputMinSamples is the minimum samples Throughput() needs
// before it produces a non-zero JobsPerHour. With < 3 completions
// the average is dominated by initial-load noise and produces a
// wildly wrong ETA. Surfaces as (0, 0, samples) until the window
// fills enough to be useful.
const throughputMinSamples = 3

// jobCompleteHook + jobFailedHook signatures match the pool's
// `onJobComplete` / `onJobFailed` exactly. The Coordinator implements
// these and `cmd/bridge/main.go` calls `pool.SetOnJobComplete(c.OnJobComplete)`
// / `pool.SetOnJobFailed(c.OnJobFailed)` at wiring time.

// Coordinator wraps a Pool with per-batch enrollment, live
// counters, throughput math, and SSE event emission.
type Coordinator struct {
	pool  *Pool
	store *manifest.Store
	// dataDir is the FALLBACK disk-check dir only — the pre-flight
	// headroom checks in Submit / SubmitOptimize grade the per-call
	// `outputDir` (the directory the variants are actually written
	// to, which may live on a different volume than the bridge data
	// dir). dataDir is used only when a caller passes outputDir=""
	// (test harnesses / legacy callers).
	dataDir  string
	publish  CoordinatorPublishFunc
	resolver ResolverFunc
	logger   *slog.Logger
	clock    func() time.Time // dependency-injected for tests

	// soxInfo returns the cached ProbeSox snapshot so the BATCH walks can
	// refuse a source this host cannot decode (DecodeCheck), exactly as the
	// per-track `EnqueueOne` path already does via its own adapter.
	//
	// Wired to the same 30s-TTL cache the admin tile reads, so all the
	// surfaces agree and a whole-library walk costs no extra fork-exec.
	// Nil-safe: an unwired closure (direct-construction tests) refuses
	// nothing, the fail-open posture documented on DecodeCheck.
	soxInfo func() (SoxInfo, error)

	// dsdRender returns the DSD-render capability (the operator flag
	// folded with the ffmpeg decoder probe) every DSD gate in the
	// candidate walks receives. Nil-safe, and — unlike soxInfo —
	// FAIL-CLOSED: an unwired closure grants nothing, so a DSD source is
	// skipped exactly as before the renditions existed. A rendition needs
	// a decoder the probe has actually SEEN; there is no honest fail-open
	// answer for it.
	dsdRender func() DSDRenderCaps
	// renderTempDir is where a DSD render's Stage A scratch lives (empty
	// = the OS temp dir), forwarded onto every DSD JobSpec and graded by
	// the scratch pre-flight.
	renderTempDir string
	// diskFree, when set, replaces AvailableDiskSpaceNearest in the
	// pre-flight so a test can name the free bytes. Nil is the real probe.
	diskFree func(dir string) (int64, error)
	// sameVolume, when set, replaces SameVolume. Nil asks the real one.
	// A test that injects a different free figure for each directory sets
	// this false: those directories are two volumes by the test's word.
	sameVolume func(a, b string) (bool, error)
	// minFree is what a batch leaves free on each volume it writes to
	// (upscale.minFreeBytes), asked anew by each pre-flight. Nil is 0.
	minFree func() int64

	mu sync.Mutex
	// liveBatches is the in-memory mirror of pending+running rows so
	// pool callbacks bump counters without re-reading SQLite on
	// every job completion. Coordinator writes through to
	// `upscale_batches` on every counter change so a restart
	// recovers the latest state via the rows directly.
	liveBatches map[uuid.UUID]*batchState

	// throughputSamples is a ring buffer of recent job durations in
	// seconds. Read by Throughput(); written by OnJobComplete /
	// OnJobFailed.
	throughputSamples [throughputWindowSize]float64
	throughputCount   int // total samples ever written (caps reads at min(count, window))
	throughputCursor  int // next write position
}

// ResolverFunc converts a library-relative path (e.g. `Music/Album/01.flac`)
// to its absolute filesystem path and stats the file there. Required at
// JobSpec construction time — `RunSox` consumes the absolute path directly
// and fails fast on empty input. Wired in cmd/bridge/main.go via a closure
// around `apiSrv.Resolver().ResolveChecked(...)` so this package stays free
// of internal/fs.
//
// The stat is what the candidate walks compare with each track's row
// (SourceIsAtRow): a file that changed after its last scan is passed over,
// not rendered, as every other enqueuer passes it over (source_version.go).
// It follows a link, as the scanner's does. A resolver answering a nil
// FileInfo without an error is treated as a resolver failure.
//
// On failure (unknown root, path traversal, a missing file, an IO error)
// the closure returns an error; Submit silently filters those tracks out of
// the batch and surfaces the rest, so a single bad path doesn't abort an
// otherwise-valid folder submission. The filtered count is reflected in the
// returned `TotalFiles` vs the input track count — operators can reconcile
// from logs if they care which tracks dropped.
type ResolverFunc func(libraryRel string) (absPath string, info os.FileInfo, err error)

// candidateSource resolves a candidate walk's track and checks the file
// against the version its row records. ok=false passes the track over:
// a resolver failure (logged under `op`, counted in *resolveErrors) or a
// file that changed after its last scan (counted in *changed, and its
// directory asked for a rescan through the pool, so a later submit finds
// the row current).
func (c *Coordinator) candidateSource(op string, t manifest.TrackProjection, resolveErrors, changed *int) (absPath string, ok bool) {
	absPath, info, err := c.resolver(t.Path)
	if err == nil && info == nil {
		err = errors.New("resolver returned no file info")
	}
	if err != nil {
		*resolveErrors++
		c.logger.Warn(op+": resolve failed; skipping track",
			"path", t.Path, "err", err)
		return "", false
	}
	if !SourceIsAtRow(info, t.MTimeNS, t.Size) {
		*changed++
		c.pool.requestSourceRescan(t.Path)
		return "", false
	}
	return absPath, true
}

// logWalkSkips reports what a candidate walk passed over for a reason the
// batch row's skipped count does not name: resolver failures, and files
// that changed on disk after their last scan.
func (c *Coordinator) logWalkSkips(op, batchPath string, resolveErrors, changed int) {
	if resolveErrors > 0 {
		c.logger.Info(op+": filtered tracks with resolver failures",
			"batchPath", batchPath, "count", resolveErrors)
	}
	if changed > 0 {
		c.logger.Info(op+": skipped files that changed on disk since their last scan; their directories are queued for a rescan",
			"batchPath", batchPath, "count", changed)
	}
}

// batchState mirrors the live row's counters. Snapshot-only — every
// mutation immediately writes through to `upscale_batches` so a
// restart recovers the latest state. Keeping the in-memory copy
// avoids a SELECT-on-every-pool-callback hot path.
type batchState struct {
	Row          manifest.UpscaleBatchRow
	RemainingIDs map[string]struct{} // source-path keys for tracks the batch still expects callbacks for
	// DroppedFiles counts the batch's jobs the pool dropped unrun because
	// the live gate of their kind closed before a worker reached them
	// (OnJobDropped, backlog B155): neither processed nor failed, and still
	// in TotalFiles. The row has no column for it; settle writes it into the
	// row's error when the batch ends.
	DroppedFiles int
}

// settle sets the terminal status of a batch whose remaining set has just
// emptied: `verdict` (completed or failed, the caller's), unless the pool
// dropped any of its jobs, when it is `cancelled` and its error names how
// many files were not rendered, ahead of any error it already carries. A
// batch whose files stopped because their kind was switched off did not
// complete, and a failure count would say its files were broken. Every
// place a batch can end reaches it: the three job callbacks, the post-loop
// drain check and the queue-full truncation. c.mu is held.
func (st *batchState) settle(verdict string) {
	if st.DroppedFiles == 0 {
		st.Row.Status = verdict
		return
	}
	st.Row.Status = "cancelled"
	st.Row.Error = droppedFilesError(st.DroppedFiles, st.Row.TotalFiles, st.Row.Error)
}

// droppedFilesError is the error of a batch the pool dropped files from:
// how many of its files were not rendered and why, then what a resubmit
// does, then the error the batch carried before (its first failure, or a
// partial enqueue), when it had one.
func droppedFilesError(dropped, total int, prior string) string {
	msg := fmt.Sprintf("%d of %d files were not rendered: their kind went off before their turn "+
		"(switched off, or its tool went missing); submit the batch again to render them", dropped, total)
	if prior != "" {
		msg += ". " + prior
	}
	return msg
}

// WithSoxInfo wires the cached sox probe used by the candidate walks to
// refuse sources this host cannot decode (DecodeCheck). Returns the receiver
// so it can be chained onto NewCoordinator at the call site.
//
// A setter rather than a NewCoordinator parameter: every existing caller
// (and a good number of tests) constructs the coordinator positionally, and
// the guard is fail-open, so leaving it unwired must stay valid.
func (c *Coordinator) WithSoxInfo(fn func() (SoxInfo, error)) *Coordinator {
	c.soxInfo = fn
	return c
}

// WithDSDRender wires the DSD-render capability the candidate walks consult
// (transcode.DSDRenderCaps folds the operator flag and the ffmpeg probe).
// Same setter shape as WithSoxInfo, for the same reason; unwired = no DSD.
func (c *Coordinator) WithDSDRender(fn func() DSDRenderCaps) *Coordinator {
	c.dsdRender = fn
	return c
}

// WithRenderTempDir sets the scratch directory forwarded onto DSD render
// JobSpecs (Upscale.TempDir); empty keeps the OS temp dir.
func (c *Coordinator) WithRenderTempDir(dir string) *Coordinator {
	c.renderTempDir = dir
	return c
}

// WithMinFree wires what a batch leaves free on each volume it writes to
// (Upscale.EffectiveMinFreeBytes), read at every pre-flight.
func (c *Coordinator) WithMinFree(fn func() int64) *Coordinator {
	c.minFree = fn
	return c
}

func (c *Coordinator) minFreeBytes() int64 {
	if c.minFree == nil {
		return 0
	}
	return c.minFree()
}

// dsdCaps is the ONE capability snapshot a candidate walk takes — hoisted
// out of the per-track loop for the same consistency reason as
// soxSnapshot, and the zero value (grants nothing) when unwired.
func (c *Coordinator) dsdCaps() DSDRenderCaps {
	if c.dsdRender == nil {
		return DSDRenderCaps{}
	}
	return c.dsdRender()
}

// soxSnapshot takes ONE probe result for a whole candidate walk. Hoisted out
// of the per-track loop for consistency, not speed: the cache TTL is 30s and a
// whole-library walk can outlive it, which would let one batch judge different
// tracks against different probe results.
func (c *Coordinator) soxSnapshot() SoxInfo {
	return SnapshotOrOpen(c.soxInfo)
}

// NewCoordinator constructs a Coordinator and runs the boot-time
// `RecoverInterruptedBatches` pass against `store`. The recovery
// pass MUST complete before the Coordinator accepts new Submit
// calls — repeated boots between which a batch was running would
// otherwise leave phantom in-flight rows.
//
// `publish` is the SSE broker emitter; nil disables event emission
// (test harness) but counter writes still land in the DB.
//
// `resolver` converts library-relative paths to absolute paths at
// JobSpec construction time. nil is permitted (test harness) but
// Submit then refuses with an explicit error rather than enqueueing
// broken JobSpecs.
func NewCoordinator(
	pool *Pool,
	store *manifest.Store,
	dataDir string,
	publish CoordinatorPublishFunc,
	resolver ResolverFunc,
) (*Coordinator, error) {
	c := &Coordinator{
		pool:        pool,
		store:       store,
		dataDir:     dataDir,
		publish:     publish,
		resolver:    resolver,
		logger:      logging.Component("transcode.coordinator"),
		clock:       func() time.Time { return time.Now().UTC() },
		liveBatches: make(map[uuid.UUID]*batchState),
	}
	// NewCoordinator runs at bridge boot — no caller ctx in scope.
	// Use Background since this is a one-shot init-time recovery.
	rows, err := store.RecoverInterruptedBatches(context.Background(), c.clock().UnixNano())
	if err != nil {
		return nil, fmt.Errorf("recover interrupted batches: %w", err)
	}
	if rows > 0 {
		c.logger.Info("boot recovery: interrupted batches",
			"rowsAffected", rows)
	}
	pool.setBatchLive(c.batchIsLive)
	return c, nil
}

// batchIsLive reports whether the batch still tracks its jobs: it has not
// ended, and was not cancelled. The pool asks it of a job that waits for
// room on its disk.
func (c *Coordinator) batchIsLive(batchID uuid.UUID) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, live := c.liveBatches[batchID]
	return live
}

// SubmitResult is returned by Submit on success. The caller (the
// HTTP handler) marshals it into the 202 Accepted body.
type SubmitResult struct {
	BatchID            uuid.UUID
	Path               string
	TargetRate         int
	TargetBits         int
	TotalFiles         int
	AlreadyCovered     int
	ProjectedSizeBytes int64
	AvailableBytes     int64
	EnqueuedCount      int
	// Truncated is nil, or the error Enqueue ended the batch's loop with
	// (ErrQueueFull, ErrPoolClosed): the tracks after it were left out, which
	// EnqueuedCount alone cannot say. A track another batch is already
	// converting is passed over and ends nothing.
	Truncated error
}

// diskPreflight grades the volume the variants will actually be
// WRITTEN to and returns its free bytes, refusing the batch where less
// than RequiredFreeBytes is free there.
//
// outputDir is the sidecar destination; it may live on a different
// volume than the bridge data dir (field case: bridge.ars.md's
// variants on a ~1 PB B2 mount while dataDir sits on a 29 GB root
// disk — grading dataDir refused batches that fit easily). c.dataDir
// is the documented fallback for callers that pass "".
//
// The typed *InsufficientDiskSpaceError surfaces UNWRAPPED (callers
// errors.As it for the 507 mapping); `op` prefixes only genuine probe
// failures, which callers must treat as "can't check, refuse" —
// silently proceeding risks a disk-full mid-batch.
func (c *Coordinator) diskPreflight(outputDir string, projected int64, op, role string) (available int64, err error) {
	checkDir := outputDir
	if checkDir == "" {
		checkDir = c.dataDir
	}
	if c.diskFree != nil {
		available, err = c.diskFree(checkDir)
		if err != nil {
			return 0, fmt.Errorf("%s: disk probe: %w", op, err)
		}
		if err := CheckRoom(available, projected, c.minFreeBytes(), checkDir, role); err != nil {
			return 0, err
		}
		return available, nil
	}
	_, available, err = DiskHasHeadroom(checkDir, projected, c.minFreeBytes(), role)
	if err != nil {
		var dskErr *InsufficientDiskSpaceError
		if errors.As(err, &dskErr) {
			return 0, err
		}
		return 0, fmt.Errorf("%s: disk probe: %w", op, err)
	}
	return available, nil
}

// preflightTempVolume grades the volume that holds one lane's temporary
// files times the lane count. hold is the per-lane peak from LaneTempBytes
// (two DSD Stage A scratches, or one PCM gain-guard file); zero skips the
// check.
func (c *Coordinator) preflightTempVolume(hold int64, op string) error {
	if hold <= 0 {
		return nil
	}
	_, err := c.diskPreflight(renderScratchDir(c.renderTempDir), BytesForLanes(hold, c.laneCount()), op+" (render scratch)", ProbeRoleScratch)
	return err
}

// preflightVolumes grades the rendition and the scratch. When the two
// directories are different volumes the checks stay separate: the scratch
// hold (two DSD files per lane, or one PCM guard) on the temp volume, and
// the renditions on the output volume. When they are one volume the hold
// is SharedVolumeHold, graded on the scratch directory (the same free
// space). A SameVolume error refuses, the same as a probe that cannot be
// read. hold of zero keeps the output check alone.
func (c *Coordinator) preflightVolumes(outputDir string, totalProjected, maxScratch, maxGuard int64, op string) (int64, error) {
	hold := LaneTempBytes(maxScratch, maxGuard)
	scratchDir := renderScratchDir(c.renderTempDir)
	checkDir := outputDir
	if checkDir == "" {
		checkDir = c.dataDir
	}
	if hold > 0 {
		same := c.sameVolume
		if same == nil {
			same = SameVolume
		}
		shared, err := same(checkDir, scratchDir)
		if err != nil {
			return 0, fmt.Errorf("%s: disk probe: %w", op, err)
		}
		if shared {
			return c.diskPreflight(scratchDir, SharedVolumeHold(totalProjected, maxScratch, maxGuard, c.laneCount()), op, ProbeRoleScratch)
		}
	}
	if err := c.preflightTempVolume(hold, op); err != nil {
		return 0, err
	}
	role := ProbeRoleVariants
	if outputDir == "" {
		role = ProbeRoleData
	}
	return c.diskPreflight(outputDir, totalProjected, op, role)
}

// Submit walks every track under `path`, filters ineligible /
// already-covered, computes the projected variant size, refuses on
// insufficient disk headroom, inserts an `upscale_batches` row,
// and enqueues filtered jobs into the pool with their `BatchID`
// stamped. Returns ErrInsufficientDiskSpace (wrapped) if pre-flight
// refuses.
//
// `targetRate` / `targetBits` come from the admin Settings (DB-
// backed via `Store.GetUpscaleTarget`); the caller is responsible
// for falling back to YAML bootstrap when scan_state is unseeded.
//
// `outputDir` is `<dataDir>/transcoded` — same path the legacy
// per-track CLI / HTTP path uses. The Pool dedups on `(source,
// variant_id)` so a track that already has a variant at the same
// target is silently skipped (counted as `AlreadyCovered`).
func (c *Coordinator) Submit(ctx context.Context, path string, targetRate, targetBits int, outputDir string) (*SubmitResult, error) {
	if err := validateUpscaleTarget(targetRate, targetBits); err != nil {
		return nil, err
	}
	if c.resolver == nil {
		return nil, fmt.Errorf("submit: no resolver wired — Coordinator can't build JobSpec absolute paths")
	}
	projections, err := c.store.ListTrackProjectionsUnderPrefix(ctx, path, manifest.VariantKindPrefixUpscaled)
	if err != nil {
		return nil, fmt.Errorf("submit: list projections: %w", err)
	}
	return c.submitUpscaleProjections(ctx, path, projections, targetRate, targetBits, outputDir)
}

// SubmitPaths is Submit over an EXPLICIT SET of tracks instead of a
// subtree. `label` is display only — it lands in `upscale_batches.path`
// and on the Jobs page row, and nothing derives scope from it.
//
// The scope forms are not interchangeable. An album's tracks are a set,
// not a subtree: `librarycat.Album.FolderPath` is the common directory
// of its tracks, and on the reference library 69 of 880 albums share
// that directory with another album (one artist folder holds 18 flat).
// Submitting such an album by prefix silently enqueues every neighbour.
// A single track has the mirror-image problem — the prefix query builds
// `<base>/%`, which matches strict descendants, so a file path projects
// nothing at all.
//
// Everything after projection is the same code Submit runs, so the
// eligibility gates cannot drift between the two scopes.
func (c *Coordinator) SubmitPaths(ctx context.Context, label string, paths []string, targetRate, targetBits int, outputDir string) (*SubmitResult, error) {
	if err := validateUpscaleTarget(targetRate, targetBits); err != nil {
		return nil, err
	}
	if c.resolver == nil {
		return nil, fmt.Errorf("submit: no resolver wired — Coordinator can't build JobSpec absolute paths")
	}
	projections, err := c.store.TrackProjectionsForPaths(ctx, paths, manifest.VariantKindPrefixUpscaled)
	if err != nil {
		return nil, fmt.Errorf("submit: track projections: %w", err)
	}
	return c.submitUpscaleProjections(ctx, label, projections, targetRate, targetBits, outputDir)
}

func validateUpscaleTarget(targetRate, targetBits int) error {
	if targetRate <= 0 {
		return fmt.Errorf("submit: target rate %d Hz: must be positive", targetRate)
	}
	switch targetBits {
	case 16, 24, 32:
	default:
		return fmt.Errorf("submit: target bits %d: must be 16/24/32", targetBits)
	}
	return nil
}

type upscaleCandidate struct {
	path        string
	absPath     string
	size        int64
	mtimeNS     int64
	sampleRate  int
	bits        int
	channels    int
	durationSec float64
}

type upscaleCandidates struct {
	cands          []upscaleCandidate
	alreadyCovered int
	totalProjected int64
	// maxGuardTemp is the largest -G file any single PCM candidate holds
	// on the temp volume (GuardTempBytes). Zero when no candidate carries
	// a duration. The largest, not the sum: one lane holds one job.
	maxGuardTemp int64
}

// buildUpscaleCandidates filters projections through the upscale
// eligibility gate, resolves absolute paths, and accumulates the
// projected-size total.
//
// The gate order is load-bearing and is a lockstep mirror of
// upscaleEligibleSQL — change one and change the other, or the
// coverage bars stop agreeing with what a submit actually enqueues.
// Pure helper: no side effects beyond logging.
func (c *Coordinator) buildUpscaleCandidates(batchPath string, projections []manifest.TrackProjection, targetRate, targetBits int) upscaleCandidates {
	// Tracks with `HasVariant` (a FRESH variant of the kind, backlog B100:
	// a stale one is work here, as it is for the CLI, the on-demand path
	// and the sweep) are already covered; tracks with zero source rate /
	// bits are unknown-format and skipped (the operator pre-flight
	// surfaces them separately).
	var (
		out            upscaleCandidates
		compressionFct = DefaultCompressionFactor(targetBits)
		resolveErrors  int
		changed        int
	)
	// One check, over one probe result, for the whole walk — see soxSnapshot:
	// the TTL is 30s and a large walk can outlive it, so re-probing per track
	// could apply two different policies within a single batch.
	decodes := DecodeCheck(c.soxSnapshot())
	for _, t := range projections {
		if t.HasVariant {
			out.alreadyCovered++
			continue
		}
		if t.SampleRate <= 0 || t.BitsPerSample <= 0 {
			continue
		}
		// Lossy sources are never upscaled: sox would just resample
		// DECODED lossy audio into a FLAC several times the size, and
		// PROTOCOL.md documents the /v1/upscale gate as "PCM". The
		// geometry gate above already excludes almost all lossy files
		// (they carry no meaningful bit depth) — this closes the
		// bogus-bits-tag hole and matches the inspector's lossy_source
		// badge. manifest.IsLossyCodec is the single source of truth
		// (SQL mirror: upscaleEligibleSQL).
		// Repeatedly-failed sources are skipped, or every submit re-enqueues
		// work that cannot succeed: a failed job writes no variant row, so
		// nothing else marks them done. Suppression needs several
		// CONSECUTIVE failures on the same (size, mtime), expires on a TTL,
		// and clears the moment the file changes — see
		// manifest.variantFailureSuppressedSQL.
		if t.Suppressed {
			continue
		}
		if manifest.IsLossyCodec(t.Codec) {
			continue
		}
		// WavPack and Monkey's Audio files are never a rendition's source
		// (backlog B489): the bridge serves them as they are and decodes
		// nothing of theirs. By the path, as the client gate reads them
		// (SQL mirror: upscaleEligibleSQL's ungatedPathSQLT).
		if formatgate.Gated(t.Path) {
			continue
		}
		// A DSD source is never upscaled, whatever its rate: what the bridge
		// renders of one is the compact and the faithful tier (SQL mirror:
		// upscaleEligibleSQL's is_dsd arm). The rate rule below refuses every
		// row that carries a DSD rate; this refuses one that does not, which
		// the decode check would let through where ffmpeg reads DSD.
		if t.IsDSD {
			continue
		}
		// Refuse what this host cannot decode, through sox or through ffmpeg,
		// for the same reason `EnqueueOne` does (cmd/bridge/main.go,
		// resolveAndLookupTrack): ALAC is lossless, so IsLossyCodec doesn't
		// exclude it, and since PR #440 populated PCM geometry for M4A it
		// clears the geometry gate too — so it reached a sox with no MP4
		// demuxer.
		//
		// That guard was only ever on the per-track path. Measured
		// 2026-08-17 against the Docker image: a whole-library batch
		// enqueued 13 ALAC files and every one failed with
		// `sox FAIL formats: no handler for file extension 'm4a'`, after
		// the operator had been shown them as eligible. Worse, a failed
		// job writes no variant row, so the auto-optimize sweeper would
		// re-select the same source on every sweep, forever.
		//
		// Checked on the RELATIVE path: the check only reads the
		// extension, so this needs no resolver call and can sit with the
		// other cheap predicates, ahead of the resolve below.
		if !decodes(t.Path) {
			continue
		}
		// Eligibility for upscaling. The full skip predicate
		// covers three cases:
		//
		//   (1) source rate strictly > target rate — sox would
		//       downsample rate (e.g., 384 → 192). Pre-fix gate
		//       used `&&` here and missed this when bits would
		//       have upsampled (384/24 → 192/32 leaked through).
		//       Per CodeRabbit major on PR #204 round 2.
		//   (2) source bits strictly > target bits — sox would
		//       downsample bit depth (e.g., 32 → 24).
		//   (3) both axes equal to target — no-op pass; sox would
		//       produce a bit-identical variant at the same
		//       (rate, bits) as the source. UpsertVariant dedup
		//       catches this AFTER the run but skipping at the
		//       gate avoids the wasted CPU.
		//
		// Strict-greater on each axis (not `>=`) is load-bearing:
		// it lets same-on-one + upsample-the-other through —
		// 44.1/24 → 192/24 (rate-only upsample) and 192/16 → 192/24
		// (bit-only upsample) are both legitimate batches.
		if t.SampleRate > targetRate || t.BitsPerSample > targetBits {
			continue
		}
		if t.SampleRate == targetRate && t.BitsPerSample == targetBits {
			continue
		}
		// Resolve abs path BEFORE projecting size, so a resolver
		// failure (unknown root, traversal, etc.) drops the track
		// from the projection too — operators don't see a number
		// for work that won't actually run. A file that changed after
		// its last scan drops out the same way: a render would read
		// bytes the row's stamp does not describe.
		absPath, ok := c.candidateSource("submit", t, &resolveErrors, &changed)
		if !ok {
			continue
		}
		out.cands = append(out.cands, upscaleCandidate{
			path:        t.Path,
			absPath:     absPath,
			size:        t.Size,
			mtimeNS:     t.MTimeNS,
			sampleRate:  t.SampleRate,
			bits:        t.BitsPerSample,
			channels:    t.Channels,
			durationSec: t.DurationSec,
		})
		if g := (JobSpec{SourceChannels: t.Channels, SourceDurationSec: t.DurationSec, TargetSampleRate: targetRate}).GuardTempBytes(); g > out.maxGuardTemp {
			out.maxGuardTemp = g
		}
		out.totalProjected = SaturatingSum(out.totalProjected, ProjectedSize(t.Size, t.SampleRate, t.BitsPerSample,
			targetRate, targetBits, compressionFct))
	}
	c.logWalkSkips("submit", batchPath, resolveErrors, changed)
	return out
}

// refuseUnencodable32 asks the cached 32-bit probe once per planning pass.
// False with a nil error enqueues nothing and reports the outage. A probe
// that did not run is not a refusal: missing sox stays on the tool path.
func (c *Coordinator) refuseUnencodable32(ctx context.Context, targetBits int, path string) error {
	if targetBits != 32 {
		return nil
	}
	can, err := PlanFLAC32(ctx)
	if err != nil || can {
		return nil
	}
	var depths *depthOutages
	if c.pool != nil {
		depths = &c.pool.depths
	}
	ReportFLAC32Refusal(depths, path)
	return ErrFLAC32Unencodable
}

// submitUpscaleProjections is everything Submit and SubmitPaths share:
// filter, project size, disk pre-flight, batch row, enqueue. `path` is
// the display label for the batch row, NOT a scope — the scope was
// already resolved into `projections` by the caller.
// upscaleCandidates is what the eligibility walk produces: the tracks
// to enqueue, the projected total, and how many were already covered.
//
// Mirrors optimizeCandidates on the CarPlay side. The upscale walk was
// the only one still inline in its submit function, which is what made
// that function the largest thing in this package.
func (c *Coordinator) submitUpscaleProjections(ctx context.Context, path string, projections []manifest.TrackProjection, targetRate, targetBits int, outputDir string) (*SubmitResult, error) {
	if err := c.refuseUnencodable32(ctx, targetBits, path); errors.Is(err, ErrFLAC32Unencodable) {
		return nil, err
	}
	picked := c.buildUpscaleCandidates(path, projections, targetRate, targetBits)
	cands, alreadyCovered, totalProjected := picked.cands, picked.alreadyCovered, picked.totalProjected

	available, err := c.preflightVolumes(outputDir, totalProjected, 0, picked.maxGuardTemp, "submit")
	if err != nil {
		return nil, err
	}

	// Insert the batch row first so any pool callback that races
	// with the enqueue finds a row to attribute to.
	//
	// Propagate the (vanishingly rare) entropy failure instead of
	// uuid.Must's panic — this runs on the API submission path and a
	// transient CSPRNG error shouldn't crash the bridge. Gemini r4.
	batchID, err := uuid.NewRandom()
	if err != nil {
		return nil, fmt.Errorf("generate batch uuid: %w", err)
	}
	now := c.clock().UnixNano()
	// Skip count = projected − enqueued − already-covered. Captures
	// every `continue` arm of the loop above (rate>target, bits>target,
	// rate==target && bits==target no-op, missing rate/bits, resolver
	// failure) without threading a per-arm counter through the
	// branches. Surfaced on the Jobs page row as "X tracks skipped"
	// so operators who see a "completed 0/0" batch understand whether
	// nothing was eligible vs nothing was found.
	skipped := len(projections) - len(cands) - alreadyCovered
	if skipped < 0 {
		skipped = 0 // defensive — should be impossible
	}
	row := manifest.UpscaleBatchRow{
		ID:             batchID,
		Path:           path,
		TargetRate:     targetRate,
		TargetBits:     targetBits,
		Kind:           string(JobKindUpscale),
		Status:         "pending",
		TotalFiles:     len(cands),
		ProcessedFiles: 0,
		FailedFiles:    0,
		SkippedFiles:   skipped,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if err := c.store.InsertUpscaleBatch(ctx, row); err != nil {
		return nil, fmt.Errorf("submit: insert batch row: %w", err)
	}

	// Build in-memory state with the per-track remaining set so
	// pool callbacks can find the right row by path even when many
	// batches run concurrently.
	state := &batchState{
		Row:          row,
		RemainingIDs: make(map[string]struct{}, len(cands)),
	}
	for _, ca := range cands {
		state.RemainingIDs[ca.path] = struct{}{}
	}
	c.mu.Lock()
	c.liveBatches[batchID] = state
	c.mu.Unlock()

	// Empty-batch short-circuit: no candidates → no worker callback
	// will ever fire to transition the row out of `pending`. Mark
	// the batch completed synchronously so the admin row doesn't
	// sit `running` indefinitely. Mirrors SubmitOptimize's branch
	// (CodeRabbit major on PR #270 + PR #278 outside-diff).
	if len(cands) == 0 {
		if err := c.transitionStatus(batchID, "completed", "", c.clock()); err != nil {
			c.logger.Warn("submit: transition empty batch to completed",
				"batchID", batchID.String(), "err", err)
		}
		c.publishProgress(batchID)
		return &SubmitResult{
			BatchID:            batchID,
			Path:               path,
			TargetRate:         targetRate,
			TargetBits:         targetBits,
			TotalFiles:         0,
			AlreadyCovered:     alreadyCovered,
			ProjectedSizeBytes: totalProjected,
			AvailableBytes:     available,
			EnqueuedCount:      0,
		}, nil
	}

	// Enqueue. Pool's bounded channel makes Enqueue non-blocking
	// per-call; we transition the batch to `running` before the
	// first job lands so a slow ListTrackProjections couldn't have
	// the row sit in `pending` while jobs already started.
	if err := c.transitionStatus(batchID, "running", "", c.clock()); err != nil {
		c.logger.Warn("submit: transition to running",
			"batchID", batchID.String(),
			"err", err)
	}
	enqueued := 0
	var truncated error
	for _, ca := range cands {
		spec := JobSpec{
			SourceAbsPath:     ca.absPath,
			SourceLibraryRel:  ca.path,
			SourceMTimeNS:     ca.mtimeNS,
			SourceSize:        ca.size,
			SourceSampleRate:  ca.sampleRate,
			SourceBits:        ca.bits,
			TargetSampleRate:  targetRate,
			TargetBits:        targetBits,
			Quality:           QualityVeryHigh,
			OutputDir:         outputDir,
			TempDir:           c.renderTempDir,
			SourceChannels:    ca.channels,
			SourceDurationSec: ca.durationSec,
			BatchID:           batchID,
		}
		err := c.pool.Enqueue(spec)
		if errors.Is(err, ErrDuplicateInflight) {
			// Already queued/running from an overlapping batch. That job carries
			// the OTHER batch's ID and won't call back into this one, so drop the
			// path from remaining + total so allDone can still fire — the
			// in-flight job produces the variant. Without this, an overlapping
			// re-submit sat `running` forever.
			c.dropDedupedPath(batchID, ca.path)
			afterEnqueueIteration(ca.path)
			continue
		}
		if err != nil {
			truncated = err
			// Queue full or pool closed — log the failure and stop
			// enqueueing further jobs, BUT keep the batch in
			// `liveBatches` so the already-enqueued jobs' callbacks
			// still attribute correctly. The remaining (never-
			// enqueued) tracks are dropped from RemainingIDs so the
			// terminal-status transition fires on the right count.
			// Per CodeRabbit security-high on PR #201: dropping the
			// batch on enqueue failure would leave in-flight workers
			// reporting back to a vanished slot — their progress
			// would never reach the row.
			c.logger.Warn("submit: enqueue failed; truncating batch",
				"batchID", batchID.String(),
				"path", ca.path,
				"err", err)
			c.mu.Lock()
			var (
				rowSnapshot    manifest.UpscaleBatchRow
				becameTerminal bool
				stateModified  bool
			)
			if st, ok := c.liveBatches[batchID]; ok {
				// Drop the never-enqueued tail from RemainingIDs.
				// (Includes the current `ca.path` since we didn't
				// successfully enqueue it.)
				dropping := false
				for _, c2 := range cands {
					if c2.path == ca.path {
						dropping = true
					}
					if dropping {
						delete(st.RemainingIDs, c2.path)
					}
				}
				// Reduce TotalFiles to the real-job count so the batch can
				// still reach terminal state via the enqueued-and-completed
				// count alone. Set directly (not `-= len(cands)-enqueued`) so
				// it stays correct after any earlier dedup drops.
				st.Row.TotalFiles = enqueued
				st.Row.Error = "partial enqueue: " + err.Error()
				st.Row.UpdatedAt = c.clock().UnixNano()
				// If nothing was enqueued, no callback will ever
				// arrive — transition to a terminal state now so
				// the row doesn't sit `running` forever. Per
				// CodeRabbit major on PR #204 round 2.
				if len(st.RemainingIDs) == 0 {
					st.settle("failed")
					becameTerminal = true
				}
				rowSnapshot = st.Row
				stateModified = true
				if becameTerminal {
					delete(c.liveBatches, batchID)
				}
			}
			c.mu.Unlock()
			// Persist the adjusted row OUTSIDE the lock — without
			// the write, the truncation lives only in
			// `liveBatches`. If the first enqueue fails (nothing
			// to drive a future callback), the DB row stays
			// `running` with the original totals forever.
			// (UpdateUpscaleBatchProgress carries total_files, so
			// the reduced count reaches the DB here too — it did
			// not before, which made "the original totals" only
			// half-fixed by this write.)
			//
			// **Detached ctx** (CodeRabbit Major on PR #216): if
			// the caller cancels the request mid-truncate, the
			// in-memory totals get adjusted but the DB row stays
			// stale forever. Use a Background-rooted 5 s deadline
			// so a wedged DB doesn't park the goroutine while
			// still making the persist robust to caller-side
			// cancellation. The 5 s is generous for a single-
			// row UPDATE; orders of magnitude shorter than the
			// jobs the row is tracking.
			if stateModified {
				persistCtx, cancelPersist := context.WithTimeout(context.Background(), 5*time.Second)
				if writeErr := c.store.UpdateUpscaleBatchProgress(persistCtx, rowSnapshot); writeErr != nil {
					c.logger.Warn("submit: persist truncated batch",
						"batchID", batchID.String(),
						"err", writeErr)
				}
				cancelPersist()
				c.publishProgressRow(rowSnapshot)
			}
			break
		}
		enqueued++
		afterEnqueueIteration(ca.path)
	}

	// The 202 response reports `enqueued` — TotalFiles converges to exactly
	// this in every path (it starts at len(cands), each dedup decrements it via
	// dropDedupedPath, and a queue-full break sets it to `enqueued`). Reading it
	// back from liveBatches would be both redundant AND wrong when a
	// first-enqueue failure already deleted the batch: the lookup misses and
	// falls back to len(cands), diverging from the row the admin Jobs page shows
	// (CodeRabbit PR #515).
	//
	// That convergence used to hold for the IN-MEMORY row only: no UPDATE
	// carried total_files, so the persisted row kept its pre-dedup count
	// forever and the DB-backed surfaces (admin Jobs page, GET
	// /v1/upscale/batches) disagreed with SSE. Both store UPDATEs now write the
	// column under a monotonic guard.
	finalTotal := enqueued

	// Nothing left to report back (every candidate deduped against in-flight
	// jobs owned by an overlapping batch, and/or the jobs this batch DID enqueue
	// already called back mid-loop) → transition now so the row doesn't sit
	// `running` forever. See completeIfDrained for why the predicate is
	// "still live AND remaining set empty" rather than `deduped == len(cands)`.
	c.completeIfDrained(batchID, "submit")

	c.publishProgress(batchID)
	return &SubmitResult{
		BatchID:            batchID,
		Path:               path,
		TargetRate:         targetRate,
		TargetBits:         targetBits,
		TotalFiles:         finalTotal,
		AlreadyCovered:     alreadyCovered,
		ProjectedSizeBytes: totalProjected,
		AvailableBytes:     available,
		EnqueuedCount:      enqueued,
		Truncated:          truncated,
	}, nil
}

// dropDedupedPath removes a path that Enqueue reported as already in-flight
// (ErrDuplicateInflight) from the batch's remaining set + total, so allDone can
// still fire — the in-flight job (owned by an overlapping batch) produces the
// variant and never calls back into this batch.
//
// NOTE: this deliberately does NOT evaluate the "batch drained" terminal
// condition itself. It runs under `c.mu`, and completing from here would mean
// calling transitionStatus (which takes `c.mu`) while holding it. The
// post-enqueue-loop `completeIfDrained` check is the single place that decision
// is made, with its own lock acquisition.
func (c *Coordinator) dropDedupedPath(batchID uuid.UUID, path string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if st, ok := c.liveBatches[batchID]; ok {
		delete(st.RemainingIDs, path)
		if st.Row.TotalFiles > 0 {
			st.Row.TotalFiles--
		}
	}
}

// completeIfDrained transitions a still-live batch to `completed` when its
// remaining set is empty. Called once by each enqueue loop after the loop ends.
//
// **Why "still live AND empty", not `deduped == len(cands)`.** `RemainingIDs`
// shrinks from two independent places: the job callbacks (OnJobComplete /
// OnJobFailed, which each evaluate `allDone` and terminate the batch
// themselves) and `dropDedupedPath` (which does not). A job callback that lands
// while the enqueue loop is still running therefore removes its path WITHOUT
// terminating — `allDone` is false at that moment because later candidates are
// still in the set — and a subsequent dedup drop can then empty the set with
// nobody left to notice. The old `deduped == len(cands)` gate only fired for a
// FULLY-deduped batch, so this partial-dedup interleave
//
//	[enqueue P1] → P1's callback lands mid-loop → [dedup P2]
//
// left the row `running` forever: the in-flight job for P2 carries the OTHER
// batch's ID, so no further callback will ever arrive for this batchID. There
// is no stale-batch reaper (only `RecoverInterruptedBatches` at next boot), so
// the row sat `running` on the admin Jobs page and the `liveBatches` entry
// leaked for the process lifetime, inflating `Throughput().EtaSeconds`.
//
// Emptiness is the correct predicate because by the time the loop ends every
// candidate has been enqueued, deduped, or dropped by the queue-full
// truncation — so an empty remaining set means nothing can still call back.
//
// This is also strictly SAFER than the old gate w.r.t. the concern its comment
// cited (a queue-full break clobbering an already-set terminal status): the
// truncation path deletes the batch from `liveBatches` when it sets a terminal
// status, so the liveness check makes this a no-op rather than an overwrite.
//
// A batch the pool dropped files from ends cancelled here too, with the same
// error settle writes: its last candidate can be deduped after its other
// files were dropped, and then no callback is left to end it.
func (c *Coordinator) completeIfDrained(batchID uuid.UUID, tag string) {
	c.mu.Lock()
	st, ok := c.liveBatches[batchID]
	drained := ok && len(st.RemainingIDs) == 0
	status, errMsg := "completed", ""
	if drained && st.DroppedFiles > 0 {
		status = "cancelled"
		errMsg = droppedFilesError(st.DroppedFiles, st.Row.TotalFiles, st.Row.Error)
	}
	c.mu.Unlock()
	if !drained {
		return
	}
	if err := c.transitionStatus(batchID, status, errMsg, c.clock()); err != nil {
		c.logger.Warn(tag+": transition drained batch",
			"batchID", batchID.String(), "err", err)
	}
}

// afterEnqueueHookForTests runs at the end of every enqueue-loop iteration
// (both the upscale and optimize paths) with the candidate path just handled.
// nil in production — file-scope test seam, same convention as
// `afterExtractHookForTests` in internal/manifest and `Pool.runner` here.
//
// It exists because the completeIfDrained bug above is an INTERLEAVING: it
// needs a job callback to land between two specific loop iterations, and a
// regression test that relies on wall-clock timing for that would be a
// flaky pin (green on broken code whenever the runner is loaded). Production
// cost is one nil check per candidate.
var afterEnqueueHookForTests func(path string)

func afterEnqueueIteration(path string) {
	if afterEnqueueHookForTests != nil {
		afterEnqueueHookForTests(path)
	}
}

// SubmitOptimize is the CarPlay-targeted batch path: enrolls every
// eligible hi-res PCM track under `path` for downsampling to 16-bit /
// 44.1 or 48 kHz (family-preserving — see TargetRateForOptimize).
//
// Differs from Submit in three places:
//  1. Eligibility — per-track via OptimizeEligible (PCM-hi-res only,
//     legacy-codec fallback). NOT the upscale gate that rejects
//     downsampling targets.
//  2. Target rate / bits — resolved per-track from the source's
//     sample-rate family. TargetBits is uniformly 16.
//  3. JobSpec.Kind is JobKindOptimize so VariantID() mints the
//     `optimized-*` prefix.
//
// The batch row records TargetRate=0 to signal "per-track varies";
// the admin UI surfaces "Mobile optimization" instead of a fixed
// rate. TargetBits is 16 (uniform).
//
// Same infrastructure as Submit: Pool, ProjectedSize, disk-headroom
// preflight, batch row, RemainingIDs, enqueue truncation handling.
// Some duplication is accepted; a future refactor can consolidate
// once both paths are battle-tested.
// optimizeCandidate is the per-track work item produced by the
// optimize-batch selection pass. Same shape as upscale's internal
// candidate but carries `targetRate` per row (family-preserving).
type optimizeCandidate struct {
	path       string
	absPath    string
	size       int64
	mtimeNS    int64
	sampleRate int
	bits       int
	targetRate int
	// The rendition facts the JobSpec carries: kind + bits pick the family
	// (`optimized-`, `optimized-dsd-`, `pcm-`); isDSD + compression select
	// the two-stage decode chain and let the pool budget a DST decode.
	isDSD       bool
	compression string
	kind        JobKind
	targetBits  int
	// channels / durationSec are the DSD render's geometry, carried from
	// the projection so the batch path budgets scratch and grades the
	// decode's completeness on the SOURCE's real shape. Zero means
	// "unknown" — the consumers fall back (stereo for scratch sizing, a
	// size-derived duration for the timeout), which is exactly what the
	// batch path did for every job before PR #863 wired them.
	channels    int
	durationSec float64
}

// optimizeCandidates is the aggregated result of `buildOptimizeCandidates`.
// Carries both the per-track candidates and the run-level counters the
// caller needs for the SubmitResult.
type optimizeCandidates struct {
	cands          []optimizeCandidate
	alreadyCovered int
	totalProjected int64
	// projectionsSeen is the pre-filter count of track projections
	// the helper walked. Lets the caller derive `skipped =
	// projectionsSeen − len(cands) − alreadyCovered` for persistence
	// on the upscale_batches.skipped_files column (v1.5 migration v9).
	// Distinct from len(cands) which is post-filter (only enqueue-
	// able tracks).
	projectionsSeen int
	// maxRenderScratch is the largest Stage A intermediate any single DSD
	// candidate will hold on the scratch volume (TempBytesForRender at the
	// target rate). Zero when the batch renders no DSD. The LARGEST, not
	// the sum: jobs run one per worker lane, so the sum over a
	// whole-library batch would refuse every batch for scratch that is
	// never held at once.
	maxRenderScratch int64
	// maxGuardTemp is the largest PCM -G file in the batch. Kept apart
	// from maxRenderScratch so a FLAC, which has no Stage A file, still
	// adds nothing to that figure. One lane holds one job: two DSD
	// scratches or this guard, whichever is larger.
	maxGuardTemp int64
}

// add appends one candidate and folds it into the run totals: the
// projected sidecar size, the DSD Stage A scratch (RenderScratchBytes:
// the row's duration, or a size-derived one at the nominal DSD rate
// when the row has none, stereo when the channel count is missing),
// and the PCM gain-guard file (GuardTempBytes, from the row's duration).
func (o *optimizeCandidates) add(t manifest.TrackProjection, absPath string, targetRate int, kind JobKind, targetBits int, compressionFct float64) {
	o.cands = append(o.cands, optimizeCandidate{
		path:        t.Path,
		absPath:     absPath,
		size:        t.Size,
		mtimeNS:     t.MTimeNS,
		sampleRate:  t.SampleRate,
		bits:        t.BitsPerSample,
		targetRate:  targetRate,
		isDSD:       t.IsDSD,
		compression: t.Compression,
		kind:        kind,
		targetBits:  targetBits,
		channels:    t.Channels,
		durationSec: t.DurationSec,
	})
	o.totalProjected = SaturatingSum(o.totalProjected, ProjectedSize(t.Size, t.SampleRate, t.BitsPerSample,
		targetRate, targetBits, compressionFct))
	scratch := (JobSpec{SourceIsDSD: t.IsDSD, SourceSize: t.Size, SourceSampleRate: t.SampleRate,
		SourceChannels: t.Channels, SourceDurationSec: t.DurationSec,
		TargetSampleRate: targetRate}).RenderScratchBytes()
	if scratch > o.maxRenderScratch {
		o.maxRenderScratch = scratch
	}
	if g := (JobSpec{SourceIsDSD: t.IsDSD, SourceChannels: t.Channels, SourceDurationSec: t.DurationSec, TargetSampleRate: targetRate}).GuardTempBytes(); g > o.maxGuardTemp {
		o.maxGuardTemp = g
	}
}

// SubmitOptimize is the CarPlay-targeted batch entry point.
// Pipeline: build candidates → disk-headroom preflight → insert batch
// row → enqueue jobs (with truncation handling). The pure-helpers
// split keeps cognitive complexity below the repo gate while
// preserving the structural pipeline upscale's `Submit` follows.
func (c *Coordinator) SubmitOptimize(ctx context.Context, path string, outputDir string) (*SubmitResult, error) {
	if c.resolver == nil {
		return nil, fmt.Errorf("submit optimize: no resolver wired — Coordinator can't build JobSpec absolute paths")
	}
	projections, err := c.store.ListTrackProjectionsUnderPrefix(ctx, path, manifest.VariantKindPrefixOptimized)
	if err != nil {
		return nil, fmt.Errorf("submit optimize: list projections: %w", err)
	}
	return c.submitOptimizeProjections(ctx, path, projections, outputDir)
}

// SubmitOptimizePaths is SubmitOptimize over an explicit set of tracks.
// See SubmitPaths for why the two scope forms are not interchangeable;
// `label` is display only.
func (c *Coordinator) SubmitOptimizePaths(ctx context.Context, label string, paths []string, outputDir string) (*SubmitResult, error) {
	if c.resolver == nil {
		return nil, fmt.Errorf("submit optimize: no resolver wired — Coordinator can't build JobSpec absolute paths")
	}
	projections, err := c.store.TrackProjectionsForPaths(ctx, paths, manifest.VariantKindPrefixOptimized)
	if err != nil {
		return nil, fmt.Errorf("submit optimize: track projections: %w", err)
	}
	return c.submitOptimizeProjections(ctx, label, projections, outputDir)
}

// submitOptimizeProjections is everything SubmitOptimize and
// SubmitOptimizePaths share. `path` is the batch row's display label,
// not a scope.
func (c *Coordinator) submitOptimizeProjections(ctx context.Context, path string, projections []manifest.TrackProjection, outputDir string) (*SubmitResult, error) {
	picked := c.buildOptimizeCandidates(path, projections)
	return c.submitRenditionProjections(ctx, path, picked, outputDir, JobKindOptimize, 16, "submit optimize")
}

// SubmitPCMRender is the faithful DSD rendition's batch entry point
// (`pcm-v2-<176400|192000>-24`): the optimize pipeline over the `pcm-`
// coverage prefix, with the DSD gate in place of the PCM one. Batch scope
// SKIPS every non-DSD / ineligible projection — a mixed FLAC+DSD album
// renders its DSD tracks and never aborts, the FLACs counted into the
// row's skipped_files like every other ineligible row. Only the
// SINGLE-FILE enqueue path (the serve adapter) refuses a non-DSD source
// with a typed error.
func (c *Coordinator) SubmitPCMRender(ctx context.Context, path string, outputDir string) (*SubmitResult, error) {
	if c.resolver == nil {
		return nil, fmt.Errorf("submit pcm: no resolver wired — Coordinator can't build JobSpec absolute paths")
	}
	projections, err := c.store.ListTrackProjectionsUnderPrefix(ctx, path, manifest.VariantKindPrefixPCM)
	if err != nil {
		return nil, fmt.Errorf("submit pcm: list projections: %w", err)
	}
	return c.submitPCMRenderProjections(ctx, path, projections, outputDir)
}

// SubmitPCMRenderPaths is SubmitPCMRender over an explicit set of tracks
// (see SubmitPaths for why the two scope forms are not interchangeable);
// `label` is display only.
func (c *Coordinator) SubmitPCMRenderPaths(ctx context.Context, label string, paths []string, outputDir string) (*SubmitResult, error) {
	if c.resolver == nil {
		return nil, fmt.Errorf("submit pcm: no resolver wired — Coordinator can't build JobSpec absolute paths")
	}
	projections, err := c.store.TrackProjectionsForPaths(ctx, paths, manifest.VariantKindPrefixPCM)
	if err != nil {
		return nil, fmt.Errorf("submit pcm: track projections: %w", err)
	}
	return c.submitPCMRenderProjections(ctx, label, projections, outputDir)
}

func (c *Coordinator) submitPCMRenderProjections(ctx context.Context, path string, projections []manifest.TrackProjection, outputDir string) (*SubmitResult, error) {
	picked := c.buildPCMRenderCandidates(path, projections)
	return c.submitRenditionProjections(ctx, path, picked, outputDir, JobKindPCMRender, 24, "submit pcm")
}

// laneCount is how many render jobs the pool can hold in flight at once.
// A DSD lane holds two Stage A scratch files while it surveys; the hold
// passed to preflightTempVolume already counts those, and this multiplies
// by the lanes. Falls back to one lane when the pool is absent
// (direct-construction tests) or reports a non-positive count — the
// fail-safe direction is to under-promise headroom, never to skip the
// multiplier.
func (c *Coordinator) laneCount() int {
	if c.pool == nil || c.pool.workers < 1 {
		return 1
	}
	return c.pool.workers
}

// submitRenditionProjections is the pipeline the optimize and pcm batch
// entry points share once their candidates are picked: disk pre-flight
// (the output volume for the sidecars and, when the batch renders DSD,
// the scratch volume for two copies of the largest Stage A intermediate),
// the batch row, the empty-batch short-circuit, the enqueue. `path` is the
// batch row's display label, not a scope; `op` prefixes diagnostics.
func (c *Coordinator) submitRenditionProjections(ctx context.Context, path string, picked optimizeCandidates, outputDir string, kind JobKind, targetBits int, op string) (*SubmitResult, error) {
	// Separate volumes stay separate: a DSD survey's two scratches (or a
	// PCM guard) on the temp volume, the renditions on the output volume.
	// One volume takes SharedVolumeHold, the survey or one scratch beside
	// every rendition, whichever is larger.
	available, err := c.preflightVolumes(outputDir, picked.totalProjected, picked.maxRenderScratch, picked.maxGuardTemp, op)
	if err != nil {
		return nil, err
	}

	// Skip count = projections seen − enqueueable − already-covered.
	// Captures every `continue` arm of the candidate walk in one
	// derivation rather than counting per-arm. Persisted on the batch
	// row for the Jobs page sub-line ("12 tracks skipped").
	skipped := picked.projectionsSeen - len(picked.cands) - picked.alreadyCovered
	if skipped < 0 {
		skipped = 0 // defensive — should be impossible
	}
	batchID, err := c.initOptimizeBatchState(ctx, path, picked.cands, skipped, kind, targetBits)
	if err != nil {
		return nil, err
	}

	// Empty-batch short-circuit: no candidates → no worker callback
	// will ever fire to transition the row out of `pending`. Mark
	// the batch completed synchronously so the admin row doesn't
	// sit `running` indefinitely. CodeRabbit bot review on PR #270.
	if len(picked.cands) == 0 {
		if err := c.transitionStatus(batchID, "completed", "", c.clock()); err != nil {
			c.logger.Warn(op+": transition empty batch to completed",
				"batchID", batchID.String(), "err", err)
		}
		c.publishProgress(batchID)
		return &SubmitResult{
			BatchID:            batchID,
			Path:               path,
			TargetRate:         0,
			TargetBits:         targetBits,
			TotalFiles:         0,
			AlreadyCovered:     picked.alreadyCovered,
			ProjectedSizeBytes: picked.totalProjected,
			AvailableBytes:     available,
			EnqueuedCount:      0,
		}, nil
	}

	if err := c.transitionStatus(batchID, "running", "", c.clock()); err != nil {
		c.logger.Warn(op+": transition to running",
			"batchID", batchID.String(), "err", err)
	}
	enqueued, truncated := c.enqueueOptimizeJobs(batchID, picked.cands, outputDir)
	c.publishProgress(batchID)
	return &SubmitResult{
		BatchID:            batchID,
		Path:               path,
		TargetRate:         0, // per-track varies; admin surfaces "Mobile optimization"
		TargetBits:         targetBits,
		TotalFiles:         enqueued,
		AlreadyCovered:     picked.alreadyCovered,
		ProjectedSizeBytes: picked.totalProjected,
		AvailableBytes:     available,
		EnqueuedCount:      enqueued,
		Truncated:          truncated,
	}, nil
}

// buildOptimizeCandidates filters projections through the optimize
// eligibility gate, resolves absolute paths, and accumulates the
// projected-size total. Resolver failures are logged-and-skipped
// (treated as "skip silently" by the caller). Pure helper — no
// side effects beyond logging.
//
// A DSD source (DSF / DSDIFF) is a compact-tier candidate
// (`optimized-dsd-…`) when transcode.DSDRenderEligible admits it under
// the wired caps. Those caps carry ffmpeg's DSD decoders, so the decode
// check below is not asked of it; every other arm — coverage, suppression,
// the family target rate, the resolver — is shared with the PCM rows. With
// no caps wired a DSD row is skipped exactly as before.
func (c *Coordinator) buildOptimizeCandidates(batchPath string, projections []manifest.TrackProjection) optimizeCandidates {
	var (
		out            optimizeCandidates
		compressionFct = DefaultCompressionFactor(16)
		resolveErrors  int
		changed        int
	)
	// Capture pre-filter total so the caller can derive `skipped =
	// total − len(cands) − alreadyCovered` and persist it on the
	// batch row. Single source of truth — keeps the per-arm skip
	// classification out of the loop body.
	out.totalProjected = 0
	out.projectionsSeen = len(projections)
	// One check, over one probe result, for the whole walk — see soxSnapshot:
	// the TTL is 30s and a large walk can outlive it, so re-probing per track
	// could apply two different policies within a single batch. Same for the
	// DSD caps.
	decodes := DecodeCheck(c.soxSnapshot())
	caps := c.dsdCaps()
	for _, t := range projections {
		if t.HasVariant {
			out.alreadyCovered++
			continue
		}
		if t.SampleRate <= 0 || t.BitsPerSample <= 0 {
			continue
		}
		// Repeatedly-failed sources are skipped, or every submit re-enqueues
		// work that cannot succeed: a failed job writes no variant row, so
		// nothing else marks them done. Suppression needs several
		// CONSECUTIVE failures on the same (size, mtime), expires on a TTL,
		// and clears the moment the file changes — see
		// manifest.variantFailureSuppressedSQL.
		if t.Suppressed {
			continue
		}
		if t.IsDSD {
			if !DSDRenderEligible(t.Path, t.Codec, t.IsDSD, t.SampleRate, t.Compression, caps) {
				continue
			}
		} else {
			if !OptimizeEligible(t.Path, t.Codec, t.SampleRate, t.BitsPerSample) {
				continue
			}
			// Same decode check as the upscale walk above. OptimizeEligible
			// deliberately treats .m4a as a PCM candidate ("ALAC-in-M4A is the
			// common case"), which is correct as a FORMAT judgement and exactly
			// why this second, host-dependent check is needed: whether sox or
			// ffmpeg can open that container here is a property of the host,
			// not of the file.
			//
			// Where neither can, a hi-res ALAC would otherwise be taken again
			// and fail again at every submit, since a failed job writes no
			// variant row to mark it covered.
			if !decodes(t.Path) {
				continue
			}
		}
		targetRate, terr := ResolveTargetRateForOptimize(t.SampleRate)
		if terr != nil {
			continue
		}
		absPath, ok := c.candidateSource("submit optimize", t, &resolveErrors, &changed)
		if !ok {
			continue
		}
		out.add(t, absPath, targetRate, JobKindOptimize, 16, compressionFct)
	}
	c.logWalkSkips("submit optimize", batchPath, resolveErrors, changed)
	return out
}

// buildPCMRenderCandidates is the faithful tier's candidate walk. Only a
// DSD source can be one (transcode.PCMRenderEligible under the wired
// caps — the same DSD gate the compact tier uses); everything else is
// SKIPPED, never an error, so a mixed FLAC+DSD album renders its DSD
// tracks and the FLACs land in skipped_files. Coverage is the `pcm-`
// prefix the caller projected with: a track holding only an
// `optimized-dsd-` variant is still a candidate here.
func (c *Coordinator) buildPCMRenderCandidates(batchPath string, projections []manifest.TrackProjection) optimizeCandidates {
	var (
		out            optimizeCandidates
		compressionFct = DefaultCompressionFactor(24)
		resolveErrors  int
		changed        int
	)
	out.projectionsSeen = len(projections)
	caps := c.dsdCaps()
	for _, t := range projections {
		if t.HasVariant {
			out.alreadyCovered++
			continue
		}
		if t.SampleRate <= 0 || t.BitsPerSample <= 0 {
			continue
		}
		if t.Suppressed {
			continue
		}
		if !t.IsDSD || !PCMRenderEligible(t.Path, t.Codec, t.IsDSD, t.SampleRate, t.Compression, caps) {
			continue
		}
		targetRate, terr := ResolveTargetRateForPCMRender(t.SampleRate)
		if terr != nil {
			continue
		}
		absPath, ok := c.candidateSource("submit pcm", t, &resolveErrors, &changed)
		if !ok {
			continue
		}
		out.add(t, absPath, targetRate, JobKindPCMRender, 24, compressionFct)
	}
	c.logWalkSkips("submit pcm", batchPath, resolveErrors, changed)
	return out
}

// initOptimizeBatchState inserts the SQLite batch row and installs the
// in-memory `liveBatches` entry for an optimize OR pcm batch (`kind` /
// `targetBits` are what distinguish the two rows: TargetRate stays 0 —
// per-track varies — for both). Returns the freshly-minted batch ID.
// Caller transitions status separately.
func (c *Coordinator) initOptimizeBatchState(ctx context.Context, batchPath string, cands []optimizeCandidate, skipped int, kind JobKind, targetBits int) (uuid.UUID, error) {
	// Propagate entropy failure instead of uuid.Must's panic (API
	// submission path; a transient CSPRNG error must not crash). Gemini r4.
	batchID, err := uuid.NewRandom()
	if err != nil {
		return uuid.Nil, fmt.Errorf("generate %s batch uuid: %w", kind, err)
	}
	now := c.clock().UnixNano()
	row := manifest.UpscaleBatchRow{
		ID:             batchID,
		Path:           batchPath,
		TargetRate:     0, // per-track varies
		TargetBits:     targetBits,
		Kind:           string(kind),
		Status:         "pending",
		TotalFiles:     len(cands),
		ProcessedFiles: 0,
		FailedFiles:    0,
		SkippedFiles:   skipped,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if err := c.store.InsertUpscaleBatch(ctx, row); err != nil {
		return uuid.Nil, fmt.Errorf("submit %s: insert batch row: %w", kind, err)
	}
	state := &batchState{
		Row:          row,
		RemainingIDs: make(map[string]struct{}, len(cands)),
	}
	for _, ca := range cands {
		state.RemainingIDs[ca.path] = struct{}{}
	}
	c.mu.Lock()
	c.liveBatches[batchID] = state
	c.mu.Unlock()
	return batchID, nil
}

// enqueueOptimizeJobs drains the candidate list (optimize or pcm — each
// candidate carries its own kind and bits) into the pool. On queue-full /
// pool-closed mid-batch, drops the never-enqueued tail from
// `RemainingIDs` and persists the truncated row so a partial enqueue
// still reaches a terminal status. Returns the count successfully
// enqueued, and the error that ended the loop, nil where every
// candidate had its turn.
func (c *Coordinator) enqueueOptimizeJobs(batchID uuid.UUID, cands []optimizeCandidate, outputDir string) (enqueued int, truncated error) {
	tag := "optimize"
	if len(cands) > 0 && cands[0].kind == JobKindPCMRender {
		tag = "pcm"
	}
	for _, ca := range cands {
		spec := JobSpec{
			SourceAbsPath:     ca.absPath,
			SourceLibraryRel:  ca.path,
			SourceMTimeNS:     ca.mtimeNS,
			SourceSize:        ca.size,
			SourceSampleRate:  ca.sampleRate,
			SourceBits:        ca.bits,
			SourceIsDSD:       ca.isDSD,
			SourceCompression: ca.compression,
			SourceChannels:    ca.channels,
			SourceDurationSec: ca.durationSec,
			TargetSampleRate:  ca.targetRate,
			TargetBits:        ca.targetBits,
			Quality:           QualityVeryHigh,
			OutputDir:         outputDir,
			TempDir:           c.renderTempDir,
			BatchID:           batchID,
			Kind:              ca.kind,
			// A batch is an operator bulk action, never latency-sensitive,
			// and a DSD render is MINUTES where a PCM optimize is seconds
			// — so a bulk DSD batch on the foreground lane would park the
			// phone's own on-demand request behind up to maxJobTimeout of
			// work the pool cannot preempt. Only DSD sources move: every
			// pre-#863 batch carries isDSD false, so PCM laning is
			// byte-identical (CodeRabbit on PR #863). The single-file
			// enqueuers in cmd/bridge stay foreground — that IS the phone
			// asking for this track now.
			Background: ca.isDSD,
		}
		err := c.pool.Enqueue(spec)
		if errors.Is(err, ErrDuplicateInflight) {
			c.dropDedupedPath(batchID, ca.path)
			afterEnqueueIteration(ca.path)
			continue
		}
		if err != nil {
			truncated = err
			c.handleOptimizeEnqueueFailure(batchID, cands, ca.path, enqueued, err)
			break
		}
		enqueued++
		afterEnqueueIteration(ca.path)
	}
	// Nothing left to report back → complete now (mirrors Submit). The liveness
	// half of the predicate is what keeps a queue-full break that already set a
	// terminal status from being clobbered — see completeIfDrained.
	c.completeIfDrained(batchID, tag)
	return enqueued, truncated
}

// handleOptimizeEnqueueFailure drops the never-enqueued tail from the
// live batch state and persists the truncated row. Mirrors the
// truncation handling in `Submit` upscale path.
func (c *Coordinator) handleOptimizeEnqueueFailure(batchID uuid.UUID, cands []optimizeCandidate, failedPath string, enqueued int, failureErr error) {
	c.logger.Warn("submit optimize: enqueue failed; truncating batch",
		"batchID", batchID.String(), "path", failedPath, "err", failureErr)
	c.mu.Lock()
	var (
		rowSnapshot    manifest.UpscaleBatchRow
		stateModified  bool
		becameTerminal bool
	)
	if st, ok := c.liveBatches[batchID]; ok {
		dropping := false
		for _, c2 := range cands {
			if c2.path == failedPath {
				dropping = true
			}
			if dropping {
				delete(st.RemainingIDs, c2.path)
			}
		}
		// Set directly to the enqueued count (NOT `-= len(cands)-enqueued`) so it
		// stays correct after any earlier dedup drops — mirrors Submit's queue-full
		// path (line ~523). The `-=` form under-counts by the dedup total when a
		// dedup and a queue-full break co-occur in the same batch (CodeRabbit PR #515).
		st.Row.TotalFiles = enqueued
		st.Row.Error = "partial enqueue: " + failureErr.Error()
		st.Row.UpdatedAt = c.clock().UnixNano()
		if len(st.RemainingIDs) == 0 {
			st.settle("failed")
			becameTerminal = true
		}
		rowSnapshot = st.Row
		stateModified = true
		if becameTerminal {
			delete(c.liveBatches, batchID)
		}
	}
	c.mu.Unlock()
	if !stateModified {
		return
	}
	persistCtx, cancelPersist := context.WithTimeout(context.Background(), 5*time.Second)
	if writeErr := c.store.UpdateUpscaleBatchProgress(persistCtx, rowSnapshot); writeErr != nil {
		c.logger.Warn("submit optimize: persist truncated batch",
			"batchID", batchID.String(), "err", writeErr)
	}
	cancelPersist()
	c.publishProgressRow(rowSnapshot)
}

// SetPublish wires (or rewires) the SSE broker emit closure.
// Construction-time callers may pass nil and call SetPublish later
// once the broker handle is in scope (the canonical wiring pattern
// in cmd/bridge/main.go — the Coordinator is built BEFORE the SSE
// broker so `RecoverInterruptedBatches` can run synchronously
// during startup). Concurrency-safe via the same coordinator mutex
// that guards the live-batch state.
func (c *Coordinator) SetPublish(publish CoordinatorPublishFunc) {
	c.mu.Lock()
	c.publish = publish
	c.mu.Unlock()
}

// Cancel transitions a batch to `cancelled` AND tries to drain the
// pool of its remaining jobs. The pool doesn't currently support
// targeted dequeue (jobs are FIFO; the next worker pulls whichever
// is at the head), so the practical effect is:
//
//   - any worker that started a job from this batch finishes it
//     (the variant lands on disk + in `track_variants`)
//   - any job still on the pool's pending channel runs when picked
//     up (variant also lands)
//   - a job a worker holds while it waits for room on its disk
//     (disk_room.go) ends there, without having started
//   - the batch row is marked `cancelled` so the admin Jobs page
//     stops surfacing it as live
//
// "Cancel" therefore means "stop tracking; stop counting" rather
// than "kill in-flight." A future enhancement can add per-batch
// dequeue if operators need a harder stop.
func (c *Coordinator) Cancel(batchID uuid.UUID) error {
	err := c.transitionStatus(batchID, "cancelled", "", c.clock())
	// Whatever the store answered, the batch tracks its jobs no more.
	c.pool.recheckRoom()
	return err
}

// transitionStatus writes the new status + (optionally) the error
// message and updated_at into `upscale_batches`, drops the in-
// memory state when the new status is terminal, and emits an SSE
// progress event.
//
// Terminal statuses: completed / failed / cancelled / interrupted.
// `pending` and `running` keep the in-memory state alive for
// further pool callbacks.
func (c *Coordinator) transitionStatus(batchID uuid.UUID, status, errMsg string, at time.Time) error {
	c.mu.Lock()
	state, ok := c.liveBatches[batchID]
	if !ok {
		// Not live: already terminal, already cancelled, OR never
		// existed. Cancel is an idempotent no-op for all three — we don't
		// distinguish "unknown batch" (there's no cheap DB existence
		// check, and the HTTP handlers map every error to 500, not 404),
		// so cancelling a bogus/finished batchID succeeds silently.
		c.mu.Unlock()
		return nil
	}
	state.Row.Status = status
	if errMsg != "" {
		state.Row.Error = errMsg
	}
	state.Row.UpdatedAt = at.UnixNano()
	rowCopy := state.Row
	terminal := isTerminalStatus(status)
	if terminal {
		delete(c.liveBatches, batchID)
	}
	c.mu.Unlock()

	// No caller ctx for the internal callback-driven path, but this runs
	// on the single long-lived publisher goroutine — an unbounded SQLite
	// stall here would wedge every subsequent SSE state/complete event.
	// persistBounded applies the shared 5 s timeout. Gemini r4.
	if err := persistBounded(func(ctx context.Context) error {
		return c.store.UpdateUpscaleBatchStatus(ctx, rowCopy)
	}); err != nil {
		return fmt.Errorf("transition %s -> %s: %w", batchID, status, err)
	}
	c.publishProgressRow(rowCopy)
	return nil
}

// OnJobComplete is the Pool-side callback invoked when a sox
// invocation succeeded AND `UpsertVariant` committed. Signature
// matches the pool's `SetOnJobComplete` parameter exactly.
//
// `durationSeconds` is the wall-clock cost of the sox run (captured
// at worker startedAt → completedAt). Feeds the rolling throughput
// ring so ETAs reflect real bridge throughput; previously this
// path passed 0, leaving the ring empty even on a busy bridge
// (CodeRabbit high on PR #201).
//
// Bumps `processed_files` on the owning batch (no-op when batchID
// is zero — legacy single-track jobs that didn't go through Submit
// don't have a batch to attribute to). Transitions the batch to
// `completed` when all expected jobs have reported back.
func (c *Coordinator) OnJobComplete(path, variantID string, sampleRate, bitsPerSample int, durationSeconds float64, batchID uuid.UUID, completedAt time.Time) {
	c.recordThroughputDuration(durationSeconds, completedAt)
	if batchID == uuid.Nil {
		return
	}
	c.mu.Lock()
	state, ok := c.liveBatches[batchID]
	if !ok {
		c.mu.Unlock()
		return
	}
	state.Row.ProcessedFiles++
	delete(state.RemainingIDs, path)
	state.Row.UpdatedAt = completedAt.UnixNano()
	allDone := len(state.RemainingIDs) == 0
	if allDone {
		// A completion event just incremented ProcessedFiles, so
		// FailedFiles < TotalFiles here — the batch is "completed" (some
		// tracks may have failed; FailedFiles carries that count and the
		// Jobs page renders it separately). A 100%-failure batch's last
		// event is a FAILURE, so it terminates in OnJobFailed, which sets
		// "failed" — this handler never observes an all-failed batch. A
		// batch the pool dropped files from ends cancelled (settle): this
		// is its last callback when a file was still rendering as its kind
		// went off.
		state.settle("completed")
	}
	rowCopy := state.Row
	if allDone {
		delete(c.liveBatches, batchID)
	}
	c.mu.Unlock()

	// Bound the persist (publisher-goroutine path) via the shared
	// 5 s-timeout helper so a stalled SQLite write can't wedge later SSE
	// events. Gemini r4.
	if err := persistBounded(func(ctx context.Context) error {
		return c.store.UpdateUpscaleBatchProgress(ctx, rowCopy)
	}); err != nil {
		c.logger.Warn("OnJobComplete: update progress",
			"batchID", batchID.String(),
			"err", err)
	}
	c.publishProgressRow(rowCopy)
}

// OnJobFailed mirrors OnJobComplete for the failure side. Bumps
// `failed_files`; if every job in the batch has reported back and
// failed_files > 0, transitions the batch to `failed`.
func (c *Coordinator) OnJobFailed(path, variantID, errMsg string, durationSeconds float64, batchID uuid.UUID, failedAt time.Time) {
	c.recordThroughputDuration(durationSeconds, failedAt)
	if batchID == uuid.Nil {
		return
	}
	c.mu.Lock()
	state, ok := c.liveBatches[batchID]
	if !ok {
		c.mu.Unlock()
		return
	}
	state.Row.FailedFiles++
	delete(state.RemainingIDs, path)
	// Surface the first failure's error verbatim. The aggregate failure
	// count is carried separately in FailedFiles (the Jobs page renders
	// it), so Error stays the single first message rather than a
	// repetitive count-suffixed string.
	if state.Row.Error == "" {
		state.Row.Error = errMsg
	}
	state.Row.UpdatedAt = failedAt.UnixNano()
	allDone := len(state.RemainingIDs) == 0
	if allDone {
		if state.Row.FailedFiles == state.Row.TotalFiles {
			state.settle("failed")
		} else {
			state.settle("completed")
		}
	}
	rowCopy := state.Row
	if allDone {
		delete(c.liveBatches, batchID)
	}
	c.mu.Unlock()

	// Bound the persist (publisher-goroutine path) — see OnJobComplete.
	if err := persistBounded(func(ctx context.Context) error {
		return c.store.UpdateUpscaleBatchProgress(ctx, rowCopy)
	}); err != nil {
		c.logger.Warn("OnJobFailed: update progress",
			"batchID", batchID.String(),
			"err", err)
	}
	c.publishProgressRow(rowCopy)
}

// OnJobDropped is the Pool-side callback for a job a worker took while the
// live gate of its kind was closed (backlog B155). Signature matches the
// pool's `SetOnJobDropped` parameter.
//
// The batch stops waiting on the file and counts it as dropped, never as
// processed or failed, and its total keeps it: the file is still one the
// batch set out to render. When it was the last file the batch waited on,
// the batch ends cancelled (settle), its error naming how many files were
// not rendered. Nothing re-offers a batch's dropped file, as the sweepers
// re-offer theirs, so that error is what tells the operator to submit it
// again; a resubmit renders only what is still missing. A drop is no sample
// for the throughput window: the job did not run. The in-flight row is
// persisted and published only at that end, since a drop moves none of its
// counters, which keeps a switch-off that drops a 5,000-file batch to one
// row write instead of 5,000.
//
// A path the batch no longer waits on is ignored, so a drop can never count
// a file twice or count one the batch never enqueued.
func (c *Coordinator) OnJobDropped(path, variantID string, batchID uuid.UUID, droppedAt time.Time) {
	if batchID == uuid.Nil {
		return
	}
	c.mu.Lock()
	state, ok := c.liveBatches[batchID]
	if !ok {
		c.mu.Unlock()
		return
	}
	if _, waiting := state.RemainingIDs[path]; !waiting {
		c.mu.Unlock()
		return
	}
	delete(state.RemainingIDs, path)
	state.DroppedFiles++
	state.Row.UpdatedAt = droppedAt.UnixNano()
	allDone := len(state.RemainingIDs) == 0
	if !allDone {
		c.mu.Unlock()
		return
	}
	state.settle("completed")
	rowCopy := state.Row
	delete(c.liveBatches, batchID)
	c.mu.Unlock()

	// Bound the persist (publisher-goroutine path) — see OnJobComplete.
	if err := persistBounded(func(ctx context.Context) error {
		return c.store.UpdateUpscaleBatchProgress(ctx, rowCopy)
	}); err != nil {
		c.logger.Warn("OnJobDropped: update progress",
			"batchID", batchID.String(),
			"err", err)
	}
	c.publishProgressRow(rowCopy)
}

// recordThroughputDuration is the primary entry; the per-job
// wall-clock seconds (from worker startedAt) is the authoritative
// per-sample value. A zero duration falls back to "fast-fail"
// semantics — the ring still advances so the window stays
// meaningful, but the sample contributes zero seconds.
func (c *Coordinator) recordThroughputDuration(durationSeconds float64, _ time.Time) {
	c.mu.Lock()
	c.throughputSamples[c.throughputCursor] = durationSeconds
	c.throughputCursor = (c.throughputCursor + 1) % throughputWindowSize
	c.throughputCount++
	c.mu.Unlock()
}

// Throughput returns the rolling average jobs-per-hour + a forward
// projection for the currently-live batches' remaining files. Both
// numbers are zero when fewer than `throughputMinSamples` samples
// have landed.
func (c *Coordinator) Throughput() ThroughputSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	samples := c.throughputCount
	if samples > throughputWindowSize {
		samples = throughputWindowSize
	}
	if samples < throughputMinSamples {
		return ThroughputSnapshot{Samples: samples}
	}
	var totalSec float64
	nonZero := 0
	for i := 0; i < samples; i++ {
		if c.throughputSamples[i] > 0 {
			totalSec += c.throughputSamples[i]
			nonZero++
		}
	}
	if nonZero == 0 {
		return ThroughputSnapshot{Samples: samples}
	}
	avgSeconds := totalSec / float64(nonZero)
	// Workers process in parallel — per-job seconds divided by worker
	// count gives the wall-clock time the operator actually waits
	// when the queue is full. JobsPerHour reflects total throughput
	// (jobs/hr across all workers), so it's already in the right
	// shape for an admin dashboard rate display.
	workers := 1
	if c.pool != nil {
		if n := c.pool.Stats().Workers; n > 0 {
			workers = n
		}
	}
	jobsPerHour := 3600.0 / avgSeconds * float64(workers)
	remaining := 0
	for _, st := range c.liveBatches {
		remaining += len(st.RemainingIDs)
	}
	etaSeconds := float64(remaining) * avgSeconds / float64(workers)
	return ThroughputSnapshot{
		JobsPerHour: jobsPerHour,
		EtaSeconds:  etaSeconds,
		Samples:     samples,
	}
}

// publishProgress emits a single SSE event for the given batchID.
// No-op when the row is no longer live in-memory (terminal status
// already published).
func (c *Coordinator) publishProgress(batchID uuid.UUID) {
	c.mu.Lock()
	state, ok := c.liveBatches[batchID]
	if !ok {
		c.mu.Unlock()
		return
	}
	row := state.Row
	c.mu.Unlock()
	c.publishProgressRow(row)
}

// publishProgressRow is the publish helper that takes a row copy
// (already snapshot under c.mu, released by the caller — every call
// site MUST drop the lock first). The publish func itself is
// re-snapshotted under c.mu here because SetPublish writes it under
// the same mutex; an unlocked read would race a post-construction
// rewire. The emit then runs outside the lock.
func (c *Coordinator) publishProgressRow(row manifest.UpscaleBatchRow) {
	c.mu.Lock()
	publish := c.publish
	c.mu.Unlock()
	if publish == nil {
		return
	}
	publish(BatchProgressEvent{
		BatchID:        row.ID.String(),
		Path:           row.Path,
		Status:         row.Status,
		TargetRate:     row.TargetRate,
		TargetBits:     row.TargetBits,
		TotalFiles:     row.TotalFiles,
		ProcessedFiles: row.ProcessedFiles,
		FailedFiles:    row.FailedFiles,
		Error:          row.Error,
		UpdatedAt:      time.Unix(0, row.UpdatedAt).UTC(),
	})
}

// persistBounded runs a callback-path DB write under a 5 s timeout.
// These writes fire on the long-lived publisher goroutine with no
// caller ctx, so an unbounded SQLite stall would wedge every later SSE
// event; the deferred cancel releases the timer the instant the write
// returns (no timer pile-up under a completion burst). Shared by
// transitionStatus / OnJobComplete / OnJobFailed so the timeout
// boilerplate isn't copy-pasted three times (Gemini r4 defer-cancel +
// Sonar new-code-duplication). The two Submit-path persists keep their
// inline form — different row snapshot + gating shape.
func persistBounded(write func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return write(ctx)
}

// isTerminalStatus reports whether the given status indicates the
// batch has reached a final resting state — no further callbacks
// should attribute to it.
func isTerminalStatus(s string) bool {
	switch s {
	case "completed", "failed", "cancelled", "interrupted":
		return true
	}
	return false
}
