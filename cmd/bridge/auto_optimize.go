package main

// Serve-side auto-optimize sweeper: background pre-generation of
// CarPlay `optimized-*` variants so a device never has to wait for one.
//
// **Why pre-generate at all.** iOS mints these lazily. Its CarPlay
// routing (`PlayerService.resolveVariantID` tier 0) asks for an
// optimized variant when the car is the active output and, finding
// none, plays the hi-res SOURCE while firing a fire-and-forget generate
// request — so only the NEXT play of that track is cheap. On a shuffle
// across a large library nearly every play is a first play, and the
// bandwidth saving the feature exists for almost never lands. The
// download path handles it better but still parks the job in a
// `generatingVariant` phase for up to 90 s, falling back to the source
// on timeout. A warm cache removes both cases.
//
// **Shape** mirrors runAnalysisSweeper (analyze.go): settle delay →
// post-scan nudge → periodic tick, ctx-scoped, bgWriters-joined.
//
// **Enqueues straight to the Pool, NOT through Coordinator.SubmitOptimize.**
// Three reasons, all load-bearing:
//
//  1. The Coordinator inserts an `upscale_batches` row per call. One per
//     sweep tick would bury the operator's own batches on the Jobs page
//     under a stream of automatic, usually-empty ones.
//  2. `SubmitOptimize` re-walks with `ListTrackProjectionsUnderPrefix`,
//     which has neither the UPnP anti-join nor the dupe-suppression
//     filter nor the staleness detection this sweeper needs (see
//     manifest/auto_optimize.go for why each matters).
//  3. `Pool.processJob` is what commits `UpsertVariant`, so a direct
//     enqueue is complete on its own — the Coordinator is batch-progress
//     bookkeeping, not part of the write path.

import (
	"context"
	"errors"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/admin"
	bridgefs "github.com/acoseac/1-bit-bridge/internal/fs"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/transcode"
)

// renditionCandidates is what a sweep reads of the store: its two lists, a
// page at a time (manifest.CandidatePosition says why by position), and how
// long each of them is. *manifest.Store in production.
type renditionCandidates interface {
	ListAutoOptimizeCandidates(ctx context.Context, after manifest.CandidatePosition, limit int, opts manifest.EligibilityOpts) ([]manifest.AutoOptimizeCandidate, error)
	ListSupersededPCMRenditions(ctx context.Context, after manifest.CandidatePosition, limit int, opts manifest.EligibilityOpts) ([]manifest.AutoOptimizeCandidate, error)
	CountAutoOptimizeCandidates(ctx context.Context, opts manifest.EligibilityOpts) (int, error)
	CountSupersededPCMRenditions(ctx context.Context, opts manifest.EligibilityOpts) (int, error)
}

// autoOptimizePageRows is the fewest rows a sweep asks for in one page of a
// list. The rows it passes over do not count against its cap, so a small cap
// does not shorten a page: a library of such rows would then take a query for
// every few of them.
const autoOptimizePageRows = 500

// autoOptimizeSweeper bundles the sweeper's dependencies. The config
// readers are closures, not snapshots, for two different reasons:
//
//   - `enabled` / `maxPerSweep` / `minFreeBytes` are read LIVE so an
//     admin Settings PATCH hot-applies on the next nudge instead of
//     waiting for a restart (the `duplicates.filter` precedent).
//   - `outputDir` is live because the variants dir is operator-editable
//     at runtime (POST /api/upscale/variants-dir); a snapshot taken at
//     construction would keep writing to the old volume, which is the
//     bug PR #504 fixed for the disk pre-flight.
type autoOptimizeSweeper struct {
	store    renditionCandidates
	resolver *bridgefs.Resolver

	// enqueue is the pool's submit entry point, injected rather than
	// holding a *transcode.Pool so the sweep logic is testable without
	// spawning real sox children (the pool's own runner seam is
	// unexported and out of reach from this package). Production wires
	// upscalePool.Enqueue.
	enqueue func(transcode.JobSpec) error

	enabled      func() bool
	outputDir    func() string
	maxPerSweep  func() int
	minFreeBytes func() int64

	// diskFree is the free-space probe, injectable so the disk-floor
	// branch is testable without filling a real volume. Nil uses
	// transcode.AvailableDiskSpaceNearest with the directory's role
	// (the variants dir is created lazily, so a bare statfs would ENOENT).
	diskFree func(dir string) (int64, error)
	// sameVolume, when set, replaces transcode.SameVolume. Nil asks the
	// real one. A test that injects a different free figure per directory
	// sets this false: those directories are two volumes by the test's word.
	sameVolume func(a, b string) (bool, error)

	// lanes is the pool's worker count — the number of renders that can
	// hold Stage A scratch AT THE SAME TIME. The scratch check below is a
	// point check by design (no reservation ledger), so it has to bound
	// the concurrent peak rather than one job: two workers each passing a
	// one-job check can together drive the volume below the floor, and a
	// render that runs out of scratch fails a job that was already
	// admitted (CodeRabbit on PR #863). Nil or < 1 reads as one lane,
	// which is the pre-#863 behaviour.
	lanes func() int

	// soxInfo returns the cached ProbeSox snapshot, the sox half of what
	// this host decodes (transcode.DecodeCheck adds ffmpeg), so
	// planCandidate can refuse the other sources. Asked once a sweep.
	// Wired to the same 30s-TTL cache the per-track enqueuer, the batch
	// coordinator and the admin tile read. Nil-safe and fail-open,
	// matching every other consumer.
	soxInfo func() (transcode.SoxInfo, error)

	// dsdCaps returns the live DSD-render capability. It decides whether
	// the candidate query admits DSD sources at all (the compact
	// `optimized-dsd-` tier rides this sweep). Asked once a sweep: each
	// call looks for ffmpeg again while DSD rendering is on. Nil-safe and
	// fail-CLOSED: unwired grants nothing. The scratch volume is probed
	// on every sweep, whatever these caps say: a PCM job's gain-guard
	// file lands in the same directory.
	dsdCaps func() transcode.DSDRenderCaps
	// tempDir resolves the render scratch directory per sweep (empty =
	// the OS temp dir). Forwarded onto every JobSpec — a PCM job's
	// gain-guard file and a DSD job's Stage A scratch — and graded by
	// the sweep's second disk budget. Nil-safe.
	tempDir func() string

	// swept, when set, is called after each sweep's result is recorded on
	// the Jobs card: serveOpts.autoOptimizeSwept, which only the boot
	// tests set, to count sweeps. Nil-safe.
	swept func()
}

func (sw *autoOptimizeSweeper) caps() transcode.DSDRenderCaps {
	if sw.dsdCaps == nil {
		return transcode.DSDRenderCaps{}
	}
	return sw.dsdCaps()
}

func (sw *autoOptimizeSweeper) renderTempDir() string {
	if sw.tempDir == nil {
		return ""
	}
	return sw.tempDir()
}

// probeFree grades dir. A test's diskFree answers without a role. Production
// leaves diskFree nil and names the directory by role in the missing-directory
// warning.
func (sw *autoOptimizeSweeper) probeFree(dir, role string) (int64, error) {
	if sw.diskFree != nil {
		return sw.diskFree(dir)
	}
	return transcode.AvailableDiskSpaceNearest(dir, role)
}

// eligibilityOptsFor is the SQL form of the DSD-render caps the candidate
// queries take (manifest cannot import transcode). The zero caps fold to
// the zero opts, under which the queries select no DSD source.
func eligibilityOptsFor(caps transcode.DSDRenderCaps) manifest.EligibilityOpts {
	return manifest.EligibilityOpts{DSDRender: caps.Active(), DST: caps.Active() && caps.DecodeDST}
}

// autoOptimizeSweep is one sweep under way: what begin read for it, and what
// it still has to spend. Both lists and every page of them are judged by the
// one reading of the tools, so that no two rows that are not DSD are judged by
// two answers, and spend from the one cap and the one disk budget.
type autoOptimizeSweep struct {
	// outputDir is where the renditions go. outputFree and scratchFree are
	// its volume's free bytes and the render scratch's, as read; shared says
	// that the two are one volume.
	outputDir               string
	outputFree, scratchFree int64
	shared                  bool

	// opts is what this host renders of DSD, for the queries, and decodes
	// whether it decodes a file that is not DSD. A DSD row is judged by the
	// sweeper's live caps instead: the operator can switch DSD copies off
	// while a sweep runs, and it then queues no more of them.
	opts    manifest.EligibilityOpts
	decodes func(path string) bool

	// left is how many more jobs the cap lets the sweep hand to the queue.
	left int
	// counts is the sweep's result so far. Its ProjectedBytes is the disk
	// budget's running sum, over all pages and both lists.
	counts *admin.AutoOptimizeSweepCounts
}

// passOver counts a row the sweep queues nothing for.
func (run *autoOptimizeSweep) passOver(verdict planVerdict) {
	switch verdict {
	case planIneligible:
		run.counts.Ineligible++
	case planUnresolvable:
		run.counts.Unresolvable++
	case planChangedSinceScan:
		run.counts.ChangedSinceScan++
	}
}

// sweepOnce hands the queue up to `maxPerSweep` jobs and returns the counts
// for the admin card. Returns nil when the sweep failed or was cancelled, so
// sweepStatus keeps the previous successful breakdown.
//
// Split into preflight (begin), drain (a list, then a page of it) and
// per-candidate plan, the way Coordinator.SubmitOptimize is split: the
// pipeline reads as its stages and each stays under the repo's
// cognitive-complexity gate.
func (sw *autoOptimizeSweeper) sweepOnce(ctx context.Context) *admin.AutoOptimizeSweepCounts {
	if !sw.enabled() {
		// Report the disabled state rather than returning nil: nil means
		// "failed, keep the old numbers", and an operator who just turned
		// the feature off should see it reflected, not frozen.
		return &admin.AutoOptimizeSweepCounts{Disabled: true}
	}

	run := sw.begin(ctx)
	if run == nil {
		return nil
	}
	if !sw.drainList(ctx, run, candidateList{
		kind:   transcode.JobKindOptimize,
		read:   sw.store.ListAutoOptimizeCandidates,
		failed: "auto-optimize sweep: list candidates",
	}) {
		return nil
	}
	if !sw.drainSupersededPCMRenditions(ctx, run) {
		return nil
	}

	run.counts.Remaining = sw.remainingBacklog(ctx, run.opts)
	logAutoOptimizeSweep(run.counts)
	return run.counts
}

// begin reads what the whole sweep goes by: the free space, what this host
// decodes and renders, and the cap. Nil when the free space could not be
// read, which skips the sweep.
func (sw *autoOptimizeSweeper) begin(ctx context.Context) *autoOptimizeSweep {
	outputDir := sw.outputDir()
	freeBytes, derr := sw.probeFree(outputDir, transcode.ProbeRoleVariants)
	if derr != nil {
		// Fail CLOSED. Without a free-space reading there is no way to
		// honour minFreeBytes, and the failure mode of guessing wrong is
		// filling the operator's volume with work nobody asked for. A
		// skipped sweep costs nothing — the next tick retries.
		if ctx.Err() == nil {
			logger.Warn("auto-optimize sweep: disk probe failed; skipping sweep",
				"dir", outputDir, "err", derr)
		}
		return nil
	}

	// The temp volume holds a PCM job's gain-guard file and a DSD job's
	// Stage A scratch, so every sweep probes it. A PCM candidate with a
	// known duration has a positive TempVolumeBytes, and a free figure
	// left at 0 reads as the disk floor and submits nothing. Same
	// fail-CLOSED rule as the sidecar volume: with no reading there is
	// no honouring the floor. probeFree asks AvailableDiskSpaceNearest,
	// so a scratch directory that does not exist yet — it is created by
	// the first render — is graded by its parent volume, never a skip.
	scratchDir := transcode.RenderScratchDir(sw.renderTempDir())
	scratchFree, serr := sw.probeFree(scratchDir, transcode.ProbeRoleScratch)
	if serr != nil {
		if ctx.Err() == nil {
			logger.Warn("auto-optimize sweep: render scratch disk probe failed; skipping sweep",
				"dir", scratchDir, "err", serr)
		}
		return nil
	}

	same := sw.sameVolume
	if same == nil {
		same = transcode.SameVolume
	}
	shared, verr := same(outputDir, scratchDir)
	if verr != nil {
		if ctx.Err() == nil {
			logger.Warn("auto-optimize sweep: volume probe failed; skipping sweep",
				"dir", outputDir, "err", verr)
		}
		return nil
	}

	return &autoOptimizeSweep{
		outputDir:   outputDir,
		outputFree:  freeBytes,
		scratchFree: scratchFree,
		shared:      shared,
		opts:        eligibilityOptsFor(sw.caps()),
		decodes:     transcode.DecodeCheck(transcode.SnapshotOrOpen(sw.soxInfo)),
		left:        sw.maxPerSweep(),
		counts: &admin.AutoOptimizeSweepCounts{
			MinFreeBytes: sw.minFreeBytes(),
			FreeBytes:    freeBytes,
		},
	}
}

// remainingBacklog is the admin card's "N remaining". A second pass over
// the same predicates — deliberately, so the card's number and the
// sweeper's work cannot drift — and affordable because it runs once per
// sweep (default cadence: the scan interval), not per tick of anything hot.
// While DSD renditions are on it counts the faithful renditions still on an
// older DSD schema too, which drainSupersededPCMRenditions moves. A failed
// count is logged and adds nothing.
func (sw *autoOptimizeSweeper) remainingBacklog(ctx context.Context, opts manifest.EligibilityOpts) int {
	remaining, err := sw.store.CountAutoOptimizeCandidates(ctx, opts)
	if err != nil && ctx.Err() == nil {
		logger.Warn("auto-optimize sweep: count remaining", "err", err)
	}
	if opts.DSDRender {
		superseded, err := sw.store.CountSupersededPCMRenditions(ctx, opts)
		if err != nil && ctx.Err() == nil {
			logger.Warn("auto-optimize sweep: count superseded faithful renditions", "err", err)
		}
		remaining += superseded
	}
	return remaining
}

// planVerdict is what planCandidate decided about one candidate.
type planVerdict int

const (
	// planEnqueue: the spec is ready to submit.
	planEnqueue planVerdict = iota
	// planIneligible: the Go gate refused it (SQL-mirror drift, or a
	// source rate the target resolver can't map), or nothing on this host
	// decodes it.
	planIneligible
	// planUnresolvable: the file isn't readable right now.
	planUnresolvable
	// planChangedSinceScan: the file on disk is not the version its row
	// records, so a render would record a version the serve path or the
	// next sweep calls stale (rendition_stamp.go). The scan that reads the
	// file offers it again.
	planChangedSinceScan
)

// planCandidate turns one candidate row into a submittable JobSpec, or
// says why it can't. No side effects — the caller owns the counters, so
// the decision rules stay readable in one place.
//
// `kind` is the tier: JobKindOptimize for the compact candidates, or
// JobKindPCMRender for a faithful rendition being moved to the current DSD
// schema (drainSupersededPCMRenditions).
func (sw *autoOptimizeSweeper) planCandidate(c manifest.AutoOptimizeCandidate, kind transcode.JobKind, run *autoOptimizeSweep) (transcode.JobSpec, int64, planVerdict) {
	if kind == transcode.JobKindPCMRender {
		return sw.planPCMRender(c, run)
	}
	// Re-run the GO gate. The SQL predicate that selected this row is a
	// documented MIRROR of it (pinned by the admin package's lockstep
	// test), and on a path that spends disk and CPU the Go gate stays
	// authoritative — a mirror drift must under-generate, never
	// mis-generate.
	var caps transcode.DSDRenderCaps // read for a DSD row alone
	if c.IsDSD {
		caps = sw.caps()
	}
	if !transcode.OptimizeEligibleFor(c.Path, c.Codec, c.SampleRate, c.BitsPerSample, c.IsDSD, c.Compression, caps) {
		return transcode.JobSpec{}, 0, planIneligible
	}
	// Refuse what this host cannot decode. OptimizeEligible treats .m4a as
	// a PCM candidate (ALAC-in-M4A is the common case), which is right as a
	// FORMAT judgement — whether that container opens here is a property of
	// the sox BUILD and of an ffmpeg beside it, and only the probes know
	// it. The sox build alone was asked until B1860, and every ALAC file on
	// a stock sox passed over though ffmpeg decodes it.
	//
	// This arm is what keeps the sweeper from looping. A failed job writes
	// no variant row, so the candidate query re-selects the same source on
	// the next tick, forever — measured 2026-08-17, where a whole-library
	// batch failed every ALAC file with `sox FAIL formats: no handler for
	// file extension 'm4a'`. Counting it Ineligible (not Unresolvable) is
	// deliberate: the file is fine, the toolchain simply cannot read it.
	//
	// PCM only: a DSD source decodes through ffmpeg, and its decodability
	// is the ffmpeg half of the caps the gate above already consulted.
	if !c.IsDSD && !run.decodes(c.Path) {
		return transcode.JobSpec{}, 0, planIneligible
	}
	targetRate, terr := transcode.ResolveTargetRateForOptimize(c.SampleRate)
	if terr != nil {
		return transcode.JobSpec{}, 0, planIneligible
	}
	projected := transcode.ProjectedSize(c.Size, c.SampleRate, c.BitsPerSample,
		targetRate, optimizeTargetBits, transcode.DefaultCompressionFactor(optimizeTargetBits))

	abs, info, rerr := sw.resolver.ResolveChecked(c.Path)
	if rerr != nil || info.IsDir() {
		// Unresolvable: a deleted file the scanner's missing_count debounce
		// hasn't reaped yet, or a dropped mount. Every error is treated
		// identically on purpose — distinguishing them is the seed of a
		// "mark this permanently un-optimizable" bug during a mount outage.
		return transcode.JobSpec{}, projected, planUnresolvable
	}
	if !transcode.SourceIsAtRow(info, c.MTimeNS, c.Size) {
		return transcode.JobSpec{}, projected, planChangedSinceScan
	}

	// SourceMTimeNS / SourceSize come from the TRACK ROW, not from `info`,
	// as every writer's do (rendition_stamp.go), the on-demand path's and
	// the CLI's included. It is what keeps the staleness predicate
	// self-consistent (see the autoOptimizeCandidateSQL docblock: stamping
	// a live stat would make freshly built variants read as stale on the
	// next tick whenever the scanner hadn't caught up, regenerating them
	// forever). Here the two agree: a file that has moved past its row was
	// passed over above.
	spec := transcode.JobSpec{
		SourceAbsPath:    abs,
		SourceLibraryRel: c.Path,
		SourceMTimeNS:    c.MTimeNS,
		SourceSize:       c.Size,
		SourceSampleRate: c.SampleRate,
		SourceBits:       c.BitsPerSample,
		TargetSampleRate: targetRate,
		TargetBits:       optimizeTargetBits,
		Quality:          transcode.QualityVeryHigh,
		OutputDir:        run.outputDir,
		Kind:             transcode.JobKindOptimize,
		// Background demotes this to the Pool's LOW-priority lane. Without
		// it a library-wide sweep would head-of-line block the on-demand
		// CarPlay request the two-channel queue exists to protect. See the
		// JobSpec.Background docstring.
		Background: true,
		// The temp dir holds a PCM job's gain-guard file and a DSD job's
		// Stage A scratch. Channels and duration size that file.
		TempDir:           sw.renderTempDir(),
		SourceChannels:    c.Channels,
		SourceDurationSec: c.DurationSec,
	}
	if c.IsDSD {
		// VariantID() lands in the `optimized-dsd-` family off
		// SourceIsDSD. The nominal DSD rate is SourceSampleRate already.
		spec.SourceIsDSD = true
		spec.SourceCompression = c.Compression
	}
	return spec, projected, planEnqueue
}

// candidateList is one of the two lists a sweep looks at: how a page of it is
// read, the tier its rows are rendered in, and what the sweep logs when a page
// cannot be read.
type candidateList struct {
	kind   transcode.JobKind
	read   func(ctx context.Context, after manifest.CandidatePosition, limit int, opts manifest.EligibilityOpts) ([]manifest.AutoOptimizeCandidate, error)
	failed string
}

// drainList looks at one list a page at a time and hands the queue a job for
// each row that wants one, until the list ends or drainPage ends it.
//
// It reads on past the first page for the sake of the rows it queues nothing
// for. Until backlog B1861 a sweep read only as many rows as its cap. No sweep
// changes a row it passes over, so once the newest rows were all of that kind,
// every sweep read those same rows and no older one ever got its copy.
//
// It returns false when the sweep has no result to report: the context was
// cancelled, or not even the first page could be read. A later page that cannot
// be read ends the list alone, and what the sweep did until then is reported.
func (sw *autoOptimizeSweeper) drainList(ctx context.Context, run *autoOptimizeSweep, list candidateList) bool {
	var after manifest.CandidatePosition // the top of the list
	for run.left > 0 {
		limit := max(autoOptimizePageRows, run.left)
		page, err := list.read(ctx, after, limit, run.opts)
		// The context before the error: a cancelled context here is a normal
		// shutdown, not a fault, the suppression the analysis + fingerprint
		// sweepers apply.
		if ctx.Err() != nil {
			return false
		}
		if err != nil {
			logger.Warn(list.failed, "err", err)
			return after != (manifest.CandidatePosition{})
		}
		if !sw.drainPage(ctx, run, list.kind, page) || len(page) < limit {
			break
		}
		after = page[len(page)-1].Position()
	}
	return ctx.Err() == nil
}

// drainPage plans each row of a page and submits it, and returns whether the
// list goes on after the page. It does not once the cap is spent, the next job
// would cross the disk floor, the queue is full or the context is cancelled.
//
// The cap counts the jobs handed to the queue, whatever the queue answers. A
// sweep that runs while the last one's jobs still wait then queues no more
// beside them, and a queue that fails every job is told of in as many warnings
// as the cap, not in one for each row of the library.
func (sw *autoOptimizeSweeper) drainPage(ctx context.Context, run *autoOptimizeSweep, kind transcode.JobKind, page []manifest.AutoOptimizeCandidate) bool {
	for _, c := range page {
		if ctx.Err() != nil {
			return false
		}
		spec, projected, verdict := sw.planCandidate(c, kind, run)
		if verdict != planEnqueue {
			run.passOver(verdict)
			continue
		}
		if !sw.fitsAboveFloor(run, spec, projected) {
			// Stop rather than skip-and-continue — candidates are ordered
			// newest-indexed-first, so everything after this point is lower
			// priority anyway, and continuing would let a run of small files
			// sneak past a floor a big one just hit.
			run.counts.DiskFloorReached = true
			return false
		}
		if sw.submit(spec, c.StaleVariantID != "", run.counts) {
			run.counts.ProjectedBytes += projected
		}
		run.left--
		if run.left == 0 || run.counts.QueueSaturated {
			return false
		}
	}
	return true
}

// fitsAboveFloor reports whether the disk keeps its free-space floor with one
// more job, whose rendition is projected at that many bytes, beside the ones
// the sweep has queued already.
//
// Running budget, not a point check: the on-demand path's per-batch
// diskPreflight can't bound a loop that runs forever.
func (sw *autoOptimizeSweeper) fitsAboveFloor(run *autoOptimizeSweep, spec transcode.JobSpec, projected int64) bool {
	floor, queued := run.counts.MinFreeBytes, run.counts.ProjectedBytes
	temp := spec.TempVolumeBytes()
	if run.shared && temp > 0 {
		// One volume. The peak is the survey's scratches per lane, or
		// this rendition (plus the ones already admitted) beside one
		// scratch per lane. Checking the two apart admits a job whose
		// Stage C does not fit. Scratch is still freed per job, so
		// earlier renditions stay in the running sum and this job's
		// scratch is not added on top of theirs.
		peak := transcode.SharedVolumeHold(projected, spec.RenderScratchBytes(), spec.GuardTempBytes(), sw.laneCount())
		return min(run.outputFree, run.scratchFree)-(queued+peak) >= floor
	}
	if run.outputFree-(queued+projected) < floor {
		return false
	}
	// The temp volume, a different one from the renditions. A DSD
	// render holds two Stage A scratches while it surveys; a PCM
	// job holds one gain-guard file. A point check, not a running
	// sum — scratch is freed per job — sized for every lane,
	// because that peak is held at once.
	scratch := transcode.BytesForLanes(temp, sw.laneCount())
	return scratch <= 0 || run.scratchFree-scratch >= floor
}

// drainSupersededPCMRenditions moves the FAITHFUL renditions to the current
// DSD schema — v2 is the album-level gain. The compact tier moves through
// the candidate query itself (a DSD source is covered only by a current-
// schema row), but the faithful tier is never swept: it is rendered on
// request, and a phone that holds a `pcm-` rendition never asks again. So
// this pass re-renders exactly the tracks that already have one, on the
// background lane, under the same caps, disk budgets and per-sweep cap as
// the compact pass it follows (the rows it enqueues count as regenerations).
// A sweep that already stopped — disk floor, full queue, cap spent — adds
// nothing. The superseded row stays: a phone that downloaded it finds its
// id and gain in the manifest, which lists the new one first.
//
// It returns false only when the context was cancelled. A list that cannot be
// read ends this pass alone, and the sweep still has the compact one to report.
func (sw *autoOptimizeSweeper) drainSupersededPCMRenditions(ctx context.Context, run *autoOptimizeSweep) bool {
	if !sw.caps().Active() || run.counts.DiskFloorReached || run.counts.QueueSaturated {
		return true
	}
	before := run.counts.Enqueued
	sw.drainList(ctx, run, candidateList{
		kind:   transcode.JobKindPCMRender,
		read:   sw.store.ListSupersededPCMRenditions,
		failed: "auto-optimize sweep: list superseded faithful renditions",
	})
	if ctx.Err() != nil {
		return false
	}
	if n := run.counts.Enqueued - before; n > 0 {
		logger.Info("auto-optimize sweep: faithful renditions moved to the current DSD schema",
			"enqueued", n, "schema", transcode.DSDRenditionSchemaVersion)
	}
	return true
}

// planPCMRender is planCandidate for the faithful tier: the DSD gate,
// the family's 4× base rate at 24 bits, on the background lane, with the
// render facts from the track row exactly as the compact tier takes them.
func (sw *autoOptimizeSweeper) planPCMRender(c manifest.AutoOptimizeCandidate, run *autoOptimizeSweep) (transcode.JobSpec, int64, planVerdict) {
	if !transcode.PCMRenderEligible(c.Path, c.Codec, c.IsDSD, c.SampleRate, c.Compression, sw.caps()) {
		return transcode.JobSpec{}, 0, planIneligible
	}
	targetRate, terr := transcode.ResolveTargetRateForPCMRender(c.SampleRate)
	if terr != nil {
		return transcode.JobSpec{}, 0, planIneligible
	}
	projected := transcode.ProjectedSize(c.Size, c.SampleRate, c.BitsPerSample,
		targetRate, pcmRenderTargetBits, transcode.DefaultCompressionFactor(pcmRenderTargetBits))
	abs, info, rerr := sw.resolver.ResolveChecked(c.Path)
	if rerr != nil || info.IsDir() {
		return transcode.JobSpec{}, projected, planUnresolvable
	}
	if !transcode.SourceIsAtRow(info, c.MTimeNS, c.Size) {
		return transcode.JobSpec{}, projected, planChangedSinceScan
	}
	return transcode.JobSpec{
		SourceAbsPath:     abs,
		SourceLibraryRel:  c.Path,
		SourceMTimeNS:     c.MTimeNS,
		SourceSize:        c.Size,
		SourceSampleRate:  c.SampleRate,
		SourceBits:        c.BitsPerSample,
		SourceIsDSD:       true,
		SourceCompression: c.Compression,
		SourceChannels:    c.Channels,
		SourceDurationSec: c.DurationSec,
		TargetSampleRate:  targetRate,
		TargetBits:        pcmRenderTargetBits,
		Quality:           transcode.QualityVeryHigh,
		OutputDir:         run.outputDir,
		TempDir:           sw.renderTempDir(),
		Kind:              transcode.JobKindPCMRender,
		Background:        true,
	}, projected, planEnqueue
}

// pcmRenderTargetBits is the faithful tier's depth (`pcm-…-24`).
const pcmRenderTargetBits = 24

// laneCount is the concurrent-render bound the scratch check is sized
// for. Nil or nonsensical reads as 1 — a single lane is the pre-#863
// shape, and over-reading would refuse work a healthy volume can hold.
func (sw *autoOptimizeSweeper) laneCount() int {
	if sw.lanes == nil {
		return 1
	}
	if n := sw.lanes(); n > 1 {
		return n
	}
	return 1
}

// submit enqueues one spec and folds the outcome into counts. Returns
// true only when the job was actually accepted, so the caller charges the
// disk budget for real work and not for a dedup.
func (sw *autoOptimizeSweeper) submit(spec transcode.JobSpec, isRegeneration bool, counts *admin.AutoOptimizeSweepCounts) bool {
	switch err := sw.enqueue(spec); {
	case err == nil:
		counts.Enqueued++
		if isRegeneration {
			counts.Regenerated++
		}
		return true
	case errors.Is(err, transcode.ErrDuplicateInflight):
		// Already queued or running — an on-demand request for the same
		// track beat us to it. Not a failure.
		counts.AlreadyInflight++
	case errors.Is(err, transcode.ErrQueueFull), errors.Is(err, transcode.ErrPoolClosed):
		counts.QueueSaturated = true
	default:
		logger.Warn("auto-optimize sweep: enqueue failed",
			"path", spec.SourceLibraryRel, "err", err)
	}
	return false
}

// logAutoOptimizeSweep emits the one operator-facing line per sweep.
// A disk-floor stop is logged even with nothing enqueued: that is the
// state an operator needs in order to know why pre-generation stalled,
// and it is otherwise indistinguishable from "nothing left to do".
func logAutoOptimizeSweep(counts *admin.AutoOptimizeSweepCounts) {
	switch {
	case counts.Enqueued > 0:
		logger.Info("auto-optimize sweep enqueued variants",
			"count", counts.Enqueued,
			"regenerated", counts.Regenerated,
			"changedSinceScan", counts.ChangedSinceScan,
			"remaining", counts.Remaining,
			"projectedBytes", counts.ProjectedBytes,
			"queueSaturated", counts.QueueSaturated,
			"diskFloorReached", counts.DiskFloorReached)
	case counts.DiskFloorReached:
		logger.Warn("auto-optimize sweep stopped at the free-space floor",
			"freeBytes", counts.FreeBytes,
			"minFreeBytes", counts.MinFreeBytes,
			"remaining", counts.Remaining)
	}
}

// optimizeTargetBits is the CarPlay bit-depth floor every optimize job
// targets. Named rather than repeating the literal, matching what
// Coordinator.SubmitOptimize stamps on its batch rows.
const optimizeTargetBits = 16

// autoOptimizeSettleDelay lets any startup scan land before the first
// candidate walk. A var purely as the test seam — production never
// mutates it. Longer than the analysis sweeper's 90 s because these two
// both spawn sox and the analysis backfill is the one an operator
// notices missing first.
var autoOptimizeSettleDelay = 3 * time.Minute

// runAutoOptimizeSweeper is the sweeper loop. After a settle delay, and
// then on every `interval` tick — or immediately on a `nudge` (the
// scanner's post-scan hook and an admin Settings flip both send one) —
// it enqueues optimize jobs for tracks that want one.
//
// Idempotent: the candidate predicate excludes tracks already covered by
// a fresh variant, so a re-sweep over an unchanged library enqueues
// nothing. Honors ctx for clean shutdown; a saturated queue or an
// exhausted disk budget just defers the rest to the next sweep.
//
// nudge is buffered-1; senders use a non-blocking send so a pending
// nudge coalesces with the sweep about to run. status is nil-safe.
func runAutoOptimizeSweeper(ctx context.Context, sw *autoOptimizeSweeper, interval func() time.Duration, nudge, rearm <-chan struct{}, status *sweepStatus[admin.AutoOptimizeSweepCounts]) {
	sweep := func(bool) {
		status.sweepStarted()
		var counts *admin.AutoOptimizeSweepCounts
		defer func() {
			status.sweepFinished(counts)
			if sw.swept != nil {
				sw.swept()
			}
		}()
		counts = sw.sweepOnce(ctx)
	}

	// Cadence (settle delay, one-drain semantics, tick-or-nudge) lives in
	// the shared runSweepLoop — see its docstring for why the nudge is
	// drained exactly once.
	runSweepLoop(ctx, status, autoOptimizeSettleDelay, interval, nudge, rearm, sweep)
}
