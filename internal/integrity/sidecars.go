package integrity

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/ctxerr"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// gcChunkSize bounds how many orphans ONE tick of the background sweep
// unlinks. It no longer bounds the walk.
//
// Every tick takes the whole tree's inventory (TakeSidecarInventory,
// read-only), because the mass-orphan refusal has to see the whole tree's
// count: a 5,000-entry slice of it cannot tell a lost index from a crop.
// Measured on the dev Mac (Apple silicon, APFS, warm cache, 2026-09-28):
// 128 ms median over 100,001 files in 111 directories against a
// 100,001-row known set, 117 ms over the same tree against 200 rows (the
// lost-index shape); building that known set is another 50 ms, a cost the
// tick already paid. This docblock has long carried ~50 µs per entry for
// the pathological tier (cold cache, NTFS or exFAT on USB-attached
// spinning rust) — an estimate, not a measurement — which puts the same
// tree at ~5 s a tick. The cadence (`cfg.Integrity.
// OrphanSidecarSweepIntervalSec`, typically minutes to hours) is what
// spaces that from library scans and serving.
//
// What the chunk still bounds: how many files a tick SUCCESSFULLY unlinks,
// so a legitimate backlog drains over several ticks rather than in one
// burst. How many orphan paths the inventory retains is
// gcRetainedPerUnlink times that. `SidecarInventory.Orphans` is counted in
// full either way, and the refusal reads that count, never the retained
// list — a count capped at the chunk would read 5,000 orphans where there
// are 10,048, and against a catalog of 10,000 rows it would proceed.
//
// 5000 was chosen when the chunk bounded the WALK (Gemini on PR #282: the
// 100 it replaced made a full sweep O(N × N/chunk) in AllVariants reads).
// Pure constant, not configurable — the operator-facing knob is the SWEEP
// CADENCE, not the chunk size.
const gcChunkSize = 5000

// gcRetainedPerUnlink is how many orphan paths a tick keeps for each
// unlink the chunk allows, so a tick can walk past files this user cannot
// remove and still unlink its chunk.
//
// Until 2026-09-28 a tick kept exactly one chunk of paths and every
// attempt, failed or not, spent a slot. The retained list is the tree's
// first orphans in walk order on every tick, so a chunk's worth of files
// the service user cannot unlink at the head of the walk (root-owned
// directories a `sudo bridge upscale` left behind) blocked every orphan
// behind them, every tick, where the cursor this sweep had until #1063
// moved past them. Measured with a chunk of 5: eight orphans in a
// read-only directory ahead of ten deletable ones, and four ticks
// unlinked nothing. The cap is on SUCCESSFUL unlinks now, and a tick tries
// the retained paths in order until it has unlinked a chunk.
//
// The bound is memory, and each tick still decides alone (no failure is
// remembered across ticks: #1063's rule). At four, a tick keeps 20,000
// paths: measured at 10.8 MB of heap with paths of 205 bytes, two spellings
// each (OrphanPaths and OrphanWalkedPaths), freed when the tick ends. A
// head of up to 15,000 files this user cannot remove still leaves a full
// chunk of unlinks per tick; 20,000 or more stall the tick again, each
// tick's summary counting them as failed and its sampled WARN naming
// them.
const gcRetainedPerUnlink = 4

// OrphanGracePeriod gates every forward sweep's unlink on file
// modification time: a file modified less than this before the sweep
// started is left for a later one. Three sweeps read it, each through
// ReclaimOrphan: the background OrphanSidecarSweeper, `bridge upscale
// --gc` (optimize, render) and `bridge analyze --gc`.
//
// A sweep lists the catalog first and walks the tree after, and a writer
// puts its file on disk BEFORE its row commits: a render renames its
// rendition into place and the pool then commits the row, an analysis does
// the same with a waveform. So a file whose row committed after the
// listing reads to the walk as an orphan, and without the grace was
// unlinked behind its row. Gemini HIGH on PR #282 caught the race for the
// background sweep — SQLite WAL gives the SELECT a consistent snapshot,
// but the snapshot reflects state AT THE MOMENT the SELECT runs, while the
// filesystem walk happens AFTER. The window between the file's last write
// and the COMMIT (snapshot now includes the row) is the pool's fsync and
// the transaction — typically <100 ms even on slow SQLite hosts, but a
// contending writer could push it to seconds.
//
// The CLI sweeps had no grace at all until backlog B205 (2026-10-02). Run
// beside a live bridge, which `bridge doctor`'s variants-index hint invites
// (it names `bridge upscale --gc`), they unlinked the renditions and
// waveforms published after their listing, and the `.tmp` a render or an
// analysis was writing: they remove every file their walk did not find in
// the catalog, the `.tmp` scratch included. A `.tmp` a job is writing is
// spared by the same rule, since its mtime moves with every write. Not a
// writer that has written nothing for the whole grace: on a bridge run as
// root, a DSD render's `.tmp` precreated before Stages A and B and the
// album survey (unlinking it then costs nothing: Stage C's sox creates the
// file again, without the owner the precreate kept), and a writer stalled
// on its input for ten minutes (a hung mount), whose rename then fails.
//
// 10 minutes is chosen as the safe-by-construction overshoot:
// orders of magnitude longer than any plausible transaction
// window, short enough that an actually-orphan file lingers for
// at most one extra sweep (operator-tolerable), and uniform across
// deploys regardless of disk speed.
//
// Measured against the instant the sweep STARTED, not against the moment
// of the unlink: the walk between them makes every file look older, and
// the earlier instant is the conservative one. Every forward sweep takes it
// before its catalog listing (the background one since backlog B1658, whose
// refusal comes before the listing and needs its time), since what comes
// between the listing and the unlinks (the row classification, the walk, the
// refusals' checks) can take minutes on a large tree over a network mount,
// and a file whose row committed just after the listing must still read as
// recent at the end of it.
//
// **Test seam**: production reads the constant; the
// `gracePeriodForTest` field on OrphanSidecarSweeper overrides it
// per-instance so the regression test can use a millisecond-scale
// grace without sleeping 10 minutes. Same DI shape `Pool.runner`
// uses for the sox subprocess. The CLI sweeps have no seam: a test of
// theirs dates the files it means them to remove.
const OrphanGracePeriod = 10 * time.Minute

// orphanRefusalExamples bounds how many orphan paths the refusal line
// names — enough to recognise the files as renditions, few enough to keep
// the numbers readable.
const orphanRefusalExamples = 3

// OrphanSidecarSweeper walks the variants directory on a cadence
// (configured via `cfg.Integrity.OrphanSidecarSweepIntervalSec`) and
// unlinks renditions (ConsiderVariantSidecar) whose path is NOT present in
// the current `track_variants` snapshot — neither as a row's recorded
// `sidecar_path` nor as its canonical or previous path under the tree being
// walked (KnownSidecarSet). The forward half of the operator-triggered
// `bridge upscale --gc` sweep, which `VariantWatcher` (in variants.go)
// does NOT cover — that type handles the REVERSE direction (rows whose
// sidecar file disappeared on disk).
//
// **Disabled by default** — opt-in via a non-zero interval. The
// existing operator workflow of "run `--gc` manually when storage
// gets tight" stays correct; this knob exists for the
// hands-off-operator profile.
//
// **Snapshot-then-walk** (NOT walk-then-snapshot): the sweeper
// takes the `track_variants.sidecar_path` projection BEFORE the
// filesystem walk so a concurrent `UpsertVariant` writer cannot
// produce a false-positive orphan (under the reverse order, the
// new sidecar lands on disk BEFORE the new row is in the snapshot
// — and the sweeper would unlink the file behind a row that
// hasn't yet rolled into its view). SQLite WAL mode gives every
// SELECT a consistent snapshot natively, so `AllVariants` is
// safe to call without an explicit transaction wrapper.
//
// **Each tick decides alone, as `bridge upscale --gc` does**
// (2026-09-28). A tick lists the catalog, takes ONE read-only inventory
// of the whole tree (TakeSidecarInventory — the walker `upscale --gc`,
// `analyze --gc` and `bridge doctor`'s variants-index share), asks
// MassOrphanRefusalFor of the whole tree's counts and PartialWalkRefusal
// of the walk, and only then unlinks: gcChunkSize files at most, each
// re-checked first (reclaimOrphan), trying past any it cannot remove. Until
// then this sweep unlinked INSIDE a walk chunked at 5,000 entries with a
// cursor across ticks, and its only guard was "is the known set EMPTY?" —
// so #940's shape, a catalog of 200 rows over a stranded tree of 10,048
// files after a lost index, passed it, and the sweep unlinked the whole
// tree in three ticks (4,800, 5,000 and 248, measured on the old code)
// while `--gc` refused the same tree. A verdict tallied
// ACROSS ticks was considered and rejected: it can come from a partial
// walk (an unmount, a cancel, a pruned root) or from a catalog that
// changed mid-pass, and a budget carried between passes can be spent on
// files it never counted. So no verdict crosses a tick; the one state
// that does is the refusal's latch, which Status reports to the console's
// Jobs card.
//
// **Never while the library and the variants directory overlap** (backlog
// B1658). An original recording in the variants directory has no row, and
// this sweep weighed every `.flac` until backlog B1793, so it unlinked
// originals wherever the checks above let them by: fewer than ten, or no more
// than the catalog has rows. An original named like a rendition still reads as
// an orphan. A tick asks where the library lies (LibraryLayout.Overlap) before
// it lists the catalog, and again right before its unlinks. It refuses too where
// the bridge cannot tell which folders its settings file names: one of them may
// be named nowhere else (SetLibraryLayout, backlog B1669).
//
// **No override.** A background sweeper has nobody in the loop to express
// intent — the reason `--allow-empty`, `--allow-mass-orphans` and
// `--allow-partial-walk` exist on the CLI and not here — so a refused tick
// unlinks nothing and says why: one WARN when a streak of refused ticks
// starts, repeated at most once a day while it lasts (the M-SEARCH rule:
// an identical line every tick makes every other line unfindable), one
// Info line when a tick proceeds again, and a "refusing" badge on the Jobs
// card for as long as the streak lasts. `bridge upscale --gc` with those
// flags is the way past the refusals they name; no flag waives the overlap's
// or the settings file's. The threshold is
// `cfg.Integrity.VariantSweepMaxDeletePercent`, the reverse sweep's knob
// with the same meaning at this end (100 disables both guards, and the
// partial-walk refusal with them).
//
// **What the refusal does NOT cover.** MassOrphanRefusal refuses only when
// its floor of ten, `orphans > rows` AND the ratio all hold, so a stranded
// tree NO LARGER than the catalog is reaped here exactly as `--gc` reaps
// it. `orphans > rows` is the term that knows a lost index; a tree the
// catalog could still describe does not trip it.
//
// **Parity with `--gc` by construction**, because the walker is shared:
// the root is resolved before the walk and paths are reported under the
// configured one (#959) — so a SYMLINKED variants directory is walked
// now, where this sweep's own WalkDir used to Lstat the link, see one
// non-directory entry and sweep nothing; the directories a library walk
// skips are pruned at the walk; a link to a directory or a Windows
// junction is never a candidate ("not a REGULAR file", #969); and a walk
// error fails closed.
// The candidates are `--gc`'s too: renditions alone (ConsiderVariantSidecar),
// so the ratio is over the files this sweep would remove, as `analyze
// --gc`'s is over waveform files. Until backlog B1793 this sweep took any
// `.flac`, and unlinked other music kept on the variants' drive wherever it
// was too little for the mass-orphan check to refuse.
//
// Threading: one long-lived goroutine spun up by Start; stops on
// ctx cancellation OR the stopFn closing the done channel.
// Mirrors `VariantWatcher` exactly so cmd/bridge's wiring +
// shutdown ordering treats both watchers symmetrically.
type OrphanSidecarSweeper struct {
	lister SidecarLister
	// outputDir resolves the variant tree to walk, and is asked PER
	// TICK — see NewOrphanSidecarSweeper.
	outputDir func() string
	interval  time.Duration
	// maxOrphanPercent is the mass-orphan refusal's threshold
	// (cfg.Integrity.VariantSweepMaxDeletePercent); see MassOrphanRefusal.
	maxOrphanPercent int
	// libraryLayout answers where the library lies, live, as outputDir answers
	// for the tree, and why a root may be missing from it; see SetLibraryLayout.
	libraryLayout func() (LibraryLayout, error)

	// latch is the refusal's log latch (refusalLatch, shared with
	// VariantWatcher), the only state that crosses ticks. Its kind is the
	// kind of refusal the current streak is, "" outside a streak: a
	// refused tick sets it, and a tick whose walk read the whole tree and
	// whose verdict proceeds clears it, an empty catalog over a tree with
	// nothing to remove included. A tick refused for ANOTHER reason starts
	// a new streak and logs at once, since its advice differs. A tick that
	// stops before a verdict (a listing or a walk that failed or was
	// stopped) leaves it alone: it is evidence of nothing, so it neither
	// ends a streak nor says the catalog recovered. Owned by the run
	// goroutine; the tests drive tick directly, never beside a running
	// loop. A reader on another goroutine reads Status, which is the
	// latch's own publication (refusalLatch.status).
	latch refusalLatch[OrphanRefusalKind]

	// onTickComplete is a test-only seam — same convention as
	// VariantWatcher.SetOnTickComplete. Fires AFTER the per-tick
	// stats are computed; tests use it to drive deterministic
	// sync without polling internal state.
	onTickComplete func(unlinked int)

	// gracePeriodForTest overrides OrphanGracePeriod when positive. The
	// regression test for the race-condition contract injects a
	// millisecond-scale grace; the unrelated tests that just need
	// "no grace floor" set it to `1 * time.Nanosecond`. Same DI
	// shape as onTickComplete + the `Pool.runner` precedent.
	//
	// Zero (default) → production constant. Negative → also production
	// constant (defensive against accidental negative).
	gracePeriodForTest time.Duration

	// chunkSizeForTest overrides gcChunkSize when positive, so the tests
	// can exercise the per-tick unlink cap and the full-count refusal with
	// a chunk of ~100 instead of seeding 5,000 files. Production leaves it
	// zero.
	chunkSizeForTest int

	// beforeUnlinksForTest, when set, runs between a tick's walk and its
	// first unlink: a test repoints a symlinked variants directory there,
	// the window TestAnOrphanSweepUnlinksInTheTreeItWalked holds. Nil in
	// production.
	beforeUnlinksForTest func()

	startOnce sync.Once
	stopOnce  sync.Once
	done      chan struct{}
	// exited is closed when the run goroutine returns, so stopFn can
	// JOIN it rather than merely signalling. See Start.
	exited chan struct{}
}

// effectiveGracePeriod returns the per-instance grace override when
// the test seam is set, otherwise the production constant. Pure
// helper for the inline use inside `tick`.
func (s *OrphanSidecarSweeper) effectiveGracePeriod() time.Duration {
	if s.gracePeriodForTest > 0 {
		return s.gracePeriodForTest
	}
	return OrphanGracePeriod
}

// effectiveChunkSize returns the per-instance chunk size override
// when the test seam is set, otherwise the production constant.
// Pure helper for the inline use inside `tick`.
func (s *OrphanSidecarSweeper) effectiveChunkSize() int {
	if s.chunkSizeForTest > 0 {
		return s.chunkSizeForTest
	}
	return gcChunkSize
}

// SidecarLister is the integrity-package-local read surface for
// the `track_variants` rows the forward sweep builds its known set
// from. `manifest.Store` is wired via a thin adapter in cmd/bridge;
// the explicit interface lets tests inject fakes without spinning a
// real SQLite store.
//
// Rows, not a bare set of paths (which is what this returned until
// the 2026-09-20 report): the known set must hold each row's
// CANONICAL path under the tree being walked beside its recorded
// one, and the canonical path is computed from (source_path,
// variant_id). With the recorded paths alone, a database copied to
// a host where the variants dir has a new path knows NOTHING under
// that dir — every file of a byte-identical 259.7 GiB tree reads as
// an orphan and the walk unlinks it, chunk by chunk, older-than-
// grace first. The sweep projects the rows into a
// `map[string]struct{}` itself (O(1) lookup against thousands of
// filesystem entries; a slice would O(n²)-walk on every tick).
// The ROW COUNT matters too: it is the `rows` MassOrphanRefusal weighs
// the orphans against.
type SidecarLister interface {
	AllVariants(ctx context.Context) ([]VariantSnapshot, error)
}

// NewOrphanSidecarSweeper constructs a sweeper. interval ≤ 0
// disables the sweeper entirely — Start returns a no-op stopFn.
// Used by operators on minimal deploys who run `bridge upscale --gc`
// manually.
//
// `outputDir` resolves the absolute path of the variant tree to
// walk — typically `<cfg.DataDir>/transcoded/` via
// `cfg.Upscale.EffectiveVariantsDir`. It is asked on EVERY tick:
// the directory is a hot setting (POST /api/upscale/variants-dir),
// and a path captured at construction kept this sweeper walking
// the tree the operator had moved away from, for the rest of the
// process, while new sidecars landed somewhere it never looked. (An
// earlier docblock here recorded that a restart was required, which
// was true, and was the defect.) An empty answer is a REFUSAL (tick).
// WalkDir("") only reports ENOENT, but a root resolved first is "."
// (filepath.EvalSymlinks("") and filepath.Clean("") both answer it), the
// working directory, and this sweep unlinks — and it DOES resolve its
// root first, through TakeSidecarInventory.
//
// `maxOrphanPercent` is the mass-orphan refusal's threshold
// (cfg.Integrity.VariantSweepMaxDeletePercent, already bounded to
// 0..100 by config validation) — the same number, taken the same way, as
// NewVariantWatcher's `maxDeletePercent`; see MassOrphanRefusal.
func NewOrphanSidecarSweeper(lister SidecarLister, outputDir func() string, interval time.Duration, maxOrphanPercent int) *OrphanSidecarSweeper {
	return &OrphanSidecarSweeper{
		lister:           lister,
		outputDir:        outputDir,
		interval:         interval,
		maxOrphanPercent: maxOrphanPercent,
		libraryLayout:    func() (LibraryLayout, error) { return LibraryLayout{}, nil },
	}
}

// SetOnTickComplete is a test-only seam mirroring
// VariantWatcher.SetOnTickComplete. Production wires nil; Go's
// linker drops the call when unused.
func (s *OrphanSidecarSweeper) SetOnTickComplete(fn func(unlinked int)) {
	s.onTickComplete = fn
}

// SetLibraryLayout gives the sweep where the library lies, which decides
// whether a tick may run at all (refusesForLibrary). fn answers every library
// root there is to protect, the ones in effect and the ones the settings file
// names itself. Where it cannot tell the file's, it answers an error beside the
// roots it knows, and the tick refuses: a root only the file names would go
// unseen (backlog B1669). That error is the refusal's reason, so it says what to
// do. fn is asked up to twice a tick and its answer never kept, like
// outputDir's: the roots are a hot setting, and the file can change under a
// running bridge. Call it before Start. A sweep given none has an empty layout,
// which overlaps nothing.
func (s *OrphanSidecarSweeper) SetLibraryLayout(fn func() (LibraryLayout, error)) {
	s.libraryLayout = fn
}

// Start spins up the long-lived sweep goroutine and returns a
// stopFn the caller `defer`s on shutdown. The goroutine fires one
// immediate sweep at boot, then ticks every `interval`. A cancelled
// ctx AND the returned stopFn both cleanly stop the loop.
//
// Idempotent: a duplicate Start returns a stopFn that closes the
// SAME `s.done` channel the active run goroutine selects on.
// `startOnce` + `stopOnce` mirror the VariantWatcher fix from
// CodeRabbit Major on PR #209.
//
// Interval ≤ 0 returns a no-op stopFn — no goroutine is spawned at
// all. This is the production "disabled by default" path; explicit
// zero in the YAML config opts out.
func (s *OrphanSidecarSweeper) Start(ctx context.Context) (stopFn func()) {
	if s == nil || s.interval <= 0 {
		return func() {
			// No-op stopFn — see Start docstring.
		}
	}
	s.startOnce.Do(func() {
		s.done = make(chan struct{})
		s.exited = make(chan struct{})
		go func() {
			defer close(s.exited)
			s.run(ctx, s.done)
		}()
	})
	return func() {
		s.stopOnce.Do(func() {
			if s.done != nil {
				close(s.done)
			}
			// JOIN, grace-bounded. Signalling alone left the caller free to
			// close the manifest store while a tick was mid-DeleteVariant —
			// the "database is closed" / SQLite-corruption class runServe's
			// bgWriters wait exists to prevent. cmd/bridge defers this stop
			// ahead of Store.Close, so waiting here is what makes that
			// ordering mean anything.
			//
			// Bounded rather than unconditional: a wedged tick degrades to a
			// log line, never a hung exit, matching the shutdown discipline
			// everywhere else in this tree.
			if s.exited != nil {
				t := time.NewTimer(stopGrace)
				defer t.Stop()
				select {
				case <-s.exited:
				case <-t.C:
				}
			}
		})
	}
}

// run is the sweeper goroutine body. One tick at boot, then
// `interval`-spaced ticks until ctx cancels OR stopFn closes
// `done`. Per-tick errors log at WARN/ERROR but never abort the
// loop — transient SQLite hiccups or filesystem unmounts shouldn't
// permanently disable the sweeper.
func (s *OrphanSidecarSweeper) run(ctx context.Context, done chan struct{}) {
	unlinked := s.tick(ctx)
	if s.onTickComplete != nil {
		s.onTickComplete(unlinked)
	}
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-done:
			return
		case <-ticker.C:
			unlinked := s.tick(ctx)
			if s.onTickComplete != nil {
				s.onTickComplete(unlinked)
			}
		}
	}
}

// tick performs one sweep and returns the count of files it unlinked (NOT
// the count of orphans observed: an orphan it left, for any reason,
// counts 0). In order:
//
//  1. Resolve the tree and refuse an empty answer, before anything could
//     resolve "" to the working directory. Then refuse a tree that a library
//     root overlaps, or whose library roots cannot be told
//     (refusesForLibrary), before the listing and the walk, which can take
//     minutes where that question takes one read of the settings file and a
//     few lookups a root.
//  2. List the catalog (AllVariants) BEFORE the walk — snapshot-then-walk,
//     see the type's docblock.
//  3. Take the whole tree's inventory, with no MaxEntries: a sweep that
//     deletes on a truncated inventory would be deleting on a ratio
//     measured from part of the tree. A walk that fails or is stopped
//     unlinks nothing.
//  4. Refuse an EMPTY known set over a tree that holds a file this sweep
//     would remove (emptyCatalogRefusal). Then ask MassOrphanRefusalFor of
//     the whole-tree counts — `inv.Orphans`, the full count, never the
//     retained list, with each entry the walk could not stat weighed as
//     one more orphan — and unlink nothing on a refusal. Then refuse a
//     walk that could not list a directory (PartialWalkRefusal): its
//     counts describe part of the tree, which is the reason step 3 takes
//     no MaxEntries.
//  5. With an empty known set that passed, there is nothing to unlink:
//     return. Otherwise ask about the library again, of the tree the walk
//     visited too, and unlink at most the chunk's worth of the retained
//     orphans, trying them in walk order past any that fail, each
//     re-checked first, from an inventory whose listed and walked paths
//     pair up (reclaimOrphans).
//
// Every tick that reaches the walk, and one refused in step 1 for the
// library, logs one summary line (orphanTick.log), but for one whose empty
// catalog meets a tree with nothing to remove, which is quiet as it always
// was; a refused one logs its refusal through the latch (noteRefusal).
func (s *OrphanSidecarSweeper) tick(ctx context.Context) int {
	root := ""
	if s.outputDir != nil {
		root = s.outputDir()
	}
	if root == "" {
		// Nothing resolved: refuse, before anything could resolve "" to
		// "." (the working directory; WalkDir("") itself only errors).
		logger.Warn("orphan sidecar sweep: refusing — no variants directory resolved")
		return 0
	}
	// Taken before the first question, so that no refusal is dated from a
	// zero time.
	tickStart := time.Now()
	if s.refusesForLibrary(tickStart, orphanTick{root: root}, root) {
		return 0
	}
	rows, err := s.lister.AllVariants(ctx)
	if err != nil {
		// A listing the shutdown stopped is not a failed sweep.
		if failure := ctxerr.WithoutCancellation(ctx, err); failure != nil {
			logger.Error("orphan sidecar sweep: AllVariants failed",
				slog.Any("err", failure),
			)
		}
		return 0
	}
	// The known-set keys are KnownSidecarKey's (cleaned, each name without its
	// final dots and spaces, composed, case-folded), so a delta of one of
	// those kinds between the DB SidecarPath and the on-disk WalkDir path
	// can't misclassify a live sidecar as orphan (and unlink it): a
	// case-insensitive FS (CodeRabbit on PR #477), an HFS+ volume handing back
	// the name decomposed (backlog B206), or a FAT32 or exFAT drive that
	// stored `R.E.M.` as `R.E.M` (backlog B1829).
	//
	// Every path a row's file may have goes in: the recorded one AND, under
	// the tree being walked, the canonical one and the one before it
	// (KnownSidecarSet, which asks previousSidecarPath). A relocated catalog
	// — rows still naming the old host's directory, files at their
	// source-mirrored places under this one — is then fully known, and the
	// reverse sweep (VariantWatcher) adopts the rows at its own pace while
	// this walk leaves the files alone. `bridge upscale --gc`'s forward
	// sweep builds its set the same way.
	known := KnownSidecarSet(root, rows)

	chunk := s.effectiveChunkSize()
	inv, err := TakeSidecarInventory(ctx, root, known, SidecarInventoryOptions{
		Consider:       ConsiderVariantSidecar,
		MaxOrphanPaths: chunk * gcRetainedPerUnlink,
	})
	if err != nil {
		// The walk stops only for its context or for a tree it could not
		// read. A shutdown's cancellation is not reported; a deadline or a
		// read failure is, at WARN. Either way nothing is unlinked, and the
		// latch is untouched: a walk that did not finish is evidence of
		// nothing about the tree.
		failure := ctxerr.WithoutCancellation(ctx, err)
		if failure != nil {
			logger.Warn("orphan sidecar sweep: walk aborted",
				slog.String("outputDir", root),
				slog.Any("err", failure),
			)
		}
		orphanTick{root: root, cutShort: true, cancelled: failure == nil}.log()
		return 0
	}

	// FAIL CLOSED on an empty known set. Every file under the variants dir
	// misses an empty `known`, so the whole rendition tree would read as
	// orphaned — hours of sox/ffmpeg on a real library, and nothing
	// regenerates it until the operator asks again.
	//
	// The listing's error arm above fails closed already; a query that
	// SUCCEEDS and returns no rows did not, and the routes to it are
	// ordinary. The reset procedure this repo's own CLAUDE.md documents is
	// `rm -f bridge.db*` + restart, and `run` takes a tick at boot. A
	// single<->multi root flip runs WipeFilesystemTracks, and
	// `track_variants` CASCADEs on `tracks`, so the window between the wipe
	// and the re-transcode reads zero rows too.
	//
	// AHEAD of the mass-orphan refusal below, which refuses most of the same
	// trees (with no rows, every orphan is more than the catalog holds) but
	// not one under its floor of ten, which it would unlink whole; and this
	// one says what is actually wrong. It is decided from the inventory, as
	// the other two are, and is a latched kind of its own
	// (emptyCatalogRefusal): until 2026-09-28 it asked only whether the
	// directory held any entry at all, WARNed on every tick and was not on
	// the Jobs card, so a directory holding empty folders, a .DS_Store or
	// the filesystem's lost+found, and no rendition, refused forever.
	//
	// Deliberately no operator override here: a background sweeper has
	// nobody in the loop to express intent, which is what the two CLI GCs'
	// explicit --allow-empty is for.
	if reason := emptyCatalogRefusal(inv, len(known), len(rows)); reason != "" {
		s.noteRefusal(tickStart, root, orphanRefusal{OrphanRefusalEmptyCatalog, msgOrphanEmptyCatalog, reason, orphanEmptyCatalogHint}, inv.OrphanPaths)
		orphanTick{root: root, walked: true, inv: inv, refused: true}.log()
		return 0
	}
	// The entries the walk could not stat are weighed as what they could
	// be (MassOrphanRefusalFor): each is at most one file.
	if reason := MassOrphanRefusalFor(inv, len(rows), s.maxOrphanPercent); reason != "" {
		s.noteRefusal(tickStart, root, orphanRefusal{OrphanRefusalMassOrphans, msgOrphanRefusal, reason, orphanRefusalHint}, inv.OrphanPaths)
		orphanTick{root: root, walked: true, inv: inv, refused: true}.log()
		return 0
	}
	// A walk that could not LIST a directory refuses too (CodeRabbit on
	// #1063). What it could not list is missing from every count and may
	// hold any number of orphans, so the verdict above is about part of the
	// tree and can proceed where the whole would refuse: a stranded tree
	// whose larger half sits behind a directory the service user cannot
	// list loses the half it can. Checked after the mass-orphan verdict,
	// which keeps its own, more urgent, advice when the part the walk saw
	// already refuses: the floor and orphans > rows only grow as more of
	// the tree is seen. The cost falls on a variants directory that holds
	// a directory the bridge's user may never list: that sweep reclaims
	// nothing until it is readable, and says so once a day. The ordinary
	// case, a root-owned lost+found at the top of an ext4 volume mounted
	// as the variants directory, is the filesystem's and not counted
	// (IsFilesystemLostFound); an entry the walk could not stat is
	// bounded and was weighed above.
	if reason := PartialWalkRefusal(inv, len(rows), s.maxOrphanPercent); reason != "" {
		s.noteRefusal(tickStart, root, orphanRefusal{OrphanRefusalPartialWalk, msgOrphanPartialWalk, reason, orphanPartialWalkHint}, inv.OrphanPaths)
		orphanTick{root: root, walked: true, inv: inv, refused: true}.log()
		return 0
	}
	if len(known) == 0 {
		// An empty catalog over a tree with nothing this sweep would remove
		// is a bridge that has never rendered anything, or whose renditions
		// are all gone: nothing to protect and nothing to do, so no summary
		// line, as it always was. A streak of refusals ends here all the same.
		s.noteProceeding(root, inv, len(rows))
		return 0
	}

	if s.beforeUnlinksForTest != nil {
		s.beforeUnlinksForTest()
	}
	// Asked again, because the settings or a link can change during a long
	// walk, and of the tree the walk visited too: the unlinks go there
	// (OrphanWalkedPaths), wherever the configured path leads by now. Only a
	// tick past this has proceeded, so a refusal here goes on with the streak
	// before it. A change made while the unlinks below run, one chunk of
	// files, is met by the next tick.
	if s.refusesForLibrary(tickStart, orphanTick{root: root, walked: true, inv: inv}, root, inv.WalkedRoot) {
		return 0
	}
	s.noteProceeding(root, inv, len(rows))
	tally, stopErr := s.reclaimOrphans(ctx, inv, chunk, tickStart)
	t := orphanTick{root: root, walked: true, inv: inv, tally: tally}
	switch {
	case errors.Is(stopErr, ErrUnpairedInventory):
		// Unreachable from TakeSidecarInventory, which appends to both
		// lists together; a guard against a later change that builds or
		// trims them apart. Every tick that meets it says so, at ERROR: it
		// is a defect, not a verdict, so the latch does not quiet it.
		logger.Error("orphan sidecar sweep: refusing to unlink — the inventory does not pair its paths",
			slog.String("variants_dir", root),
			slog.Any("err", stopErr),
		)
		t.refused = true
	case stopErr != nil:
		// Otherwise only the context stops the unlinks. As for the walk: a
		// shutdown is not reported, a deadline is; the files unlinked
		// before it stay counted.
		failure := ctxerr.WithoutCancellation(ctx, stopErr)
		if failure != nil {
			logger.Warn("orphan sidecar sweep: unlinking aborted",
				slog.String("outputDir", root),
				slog.Any("err", failure),
			)
		}
		t.cutShort, t.cancelled = true, failure == nil
	}
	t.log()
	return tally.unlinked
}

// reclaimOrphans hands the inventory's orphans, in walk order, each by its
// WALKED path, to reclaimOrphan until chunk of them have been unlinked or
// the list ends, counting and logging what it did under the configured
// spelling, and stops at a cancelled context with the context's error.
// Only an unlink spends the chunk: a file that failed, was gone, was in
// its grace or is no longer a file does not, so a tick walks past files
// this user cannot remove to the ones it can (gcRetainedPerUnlink).
// OrphanWalkedPaths[i] is the file OrphanPaths[i] names, as the walk
// visited it: the unlink goes to the tree the verdict was taken over,
// whatever the configured root points at by now. An inventory whose two
// lists do not pair up is refused whole, with ErrUnpairedInventory and
// nothing unlinked (SidecarInventory.CheckPaired), before either list is
// indexed. Per-path lines are sampled at logSampleCap per message per
// tick, the rest at Debug: a legitimate backlog is a chunk of 5,000
// unlinks a tick, and the summary line carries the totals.
func (s *OrphanSidecarSweeper) reclaimOrphans(ctx context.Context, inv SidecarInventory, chunk int, tickStart time.Time) (orphanTally, error) {
	grace := s.effectiveGracePeriod()
	var (
		tally  orphanTally
		sample logSampler
	)
	if err := inv.CheckPaired(); err != nil {
		return tally, err
	}
	walked := inv.OrphanWalkedPaths
	for i, p := range inv.OrphanPaths {
		if tally.unlinked >= chunk {
			break
		}
		if err := ctx.Err(); err != nil {
			return tally, err
		}
		outcome, err := reclaimOrphan(walked[i], tickStart, grace, os.Lstat, os.Stat)
		switch outcome {
		case OrphanUnlinked:
			tally.unlinked++
			sample.log(slog.LevelInfo, "orphan sidecar sweep: unlinked orphan",
				slog.String("path", p),
			)
		case OrphanGone:
			tally.gone++
		case OrphanInGrace:
			tally.inGrace++
		case OrphanNotAFile:
			tally.notAFile++
			sample.log(slog.LevelInfo, "orphan sidecar sweep: left an orphan that is no longer a file",
				slog.String("path", p),
			)
		case OrphanUnreadable:
			tally.failed++
			sample.log(slog.LevelWarn, "orphan sidecar sweep: stat failed",
				slog.String("path", p),
				slog.Any("err", err),
			)
		case OrphanUnlinkFailed:
			tally.failed++
			sample.log(slog.LevelWarn, "orphan sidecar sweep: unlink failed",
				slog.String("path", p),
				slog.Any("err", err),
			)
		}
	}
	return tally, nil
}

// OrphanOutcome is what ReclaimOrphan did with one path a sweep's
// inventory classified as an orphan (or, for the CLI sweeps, as its own
// `.tmp` scratch).
type OrphanOutcome uint8

const (
	// OrphanUnlinked — removed.
	OrphanUnlinked OrphanOutcome = iota
	// OrphanGone — not there when it was re-checked or removed: something
	// else took it between the walk and the unlink, which is the outcome
	// the sweep wanted, so it is done rather than failed (`upscale --gc`
	// reads ENOENT the same way). The background sweep does not count it
	// as unlinked, since it did not remove it; the CLI sweeps count it
	// among the files they removed, as they always have.
	OrphanGone
	// OrphanInGrace — modified less than the grace before the sweep
	// started: a writer may have put the file down before its row
	// committed, or may still be writing it (OrphanGracePeriod). Left for
	// a later sweep.
	OrphanInGrace
	// OrphanNotAFile — no longer something this sweep may unlink: a link
	// to a directory, or a Windows junction, stands at the path now (the
	// #969 rule, asked again). Left alone.
	OrphanNotAFile
	// OrphanUnreadable — the re-check could not tell what is at the path.
	// Left alone: "could not find out" is not "junk".
	OrphanUnreadable
	// OrphanUnlinkFailed — the re-check passed and os.Remove failed.
	OrphanUnlinkFailed
)

// ReclaimOrphan re-checks one path a sweep's inventory listed for removal,
// by the path the walk VISITED (SidecarInventory.OrphanWalkedPaths or
// ScratchWalkedPaths), and removes it only if it is still a file the sweep
// may reclaim and was last modified at least grace before start, the
// instant the sweep started (OrphanGracePeriod has which instant each
// sweep takes, and why).
//
// It is the one re-check every forward sweep makes before an unlink: the
// background OrphanSidecarSweeper, `bridge upscale --gc` (optimize,
// render) and `bridge analyze --gc`. The CLI sweeps unlinked what their
// inventory listed with a bare os.Remove until backlog B205 (2026-10-02),
// so a file published or rewritten at a listed path after the walk, and
// any file a live bridge wrote after their listing, went.
func ReclaimOrphan(path string, start time.Time, grace time.Duration) (OrphanOutcome, error) {
	return reclaimOrphan(path, start, grace, os.Lstat, os.Stat)
}

// reclaimOrphan is ReclaimOrphan with the two stats as parameters.
//
// The inventory and the unlink are separate steps, as in `upscale --gc`,
// because the refusal has to see the whole tree before anything goes; so
// the path is asked again, freshly, before os.Remove. An Lstat first (and
// the sweep needs one anyway: the inventory keeps no mtimes), then the SAME
// classifyWalkEntry the inventory used, so the two cannot disagree about
// what a candidate is: an entry that is not a REGULAR file is stat'd, and
// a link to a directory or a Windows junction (ModeIrregular without
// ModeDir, since Go 1.23) is never unlinked, because it may be the only
// reference to an album parked on another volume. A dangling link still
// classifies, as in the walk: it is junk in this tree. Then the grace
// check against the sweep's start (OrphanGracePeriod), then os.Remove.
//
// lstat and stat are parameters so the Windows junction shape, which no
// other platform can construct, is drivable on every CI leg; production
// passes os.Lstat and os.Stat.
func reclaimOrphan(path string, tickStart time.Time, grace time.Duration, lstat, stat func(string) (fs.FileInfo, error)) (OrphanOutcome, error) {
	info, err := lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return OrphanGone, nil
	case err != nil:
		return OrphanUnreadable, err
	}
	var statErr error
	switch classifyWalkEntry(info.Mode(), func() (fs.FileInfo, error) {
		target, err := stat(path)
		statErr = err
		return target, err
	}) {
	case walkEntrySkip:
		return OrphanNotAFile, nil
	case walkEntryUnreadable:
		return OrphanUnreadable, statErr
	}
	if tickStart.Sub(info.ModTime()) < grace {
		return OrphanInGrace, nil
	}
	if err := os.Remove(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return OrphanGone, nil
		}
		return OrphanUnlinkFailed, err
	}
	return OrphanUnlinked, nil
}

// orphanTally counts what reclaimOrphans did with a tick's orphans, one
// field per outcome; failed covers OrphanUnreadable and OrphanUnlinkFailed.
type orphanTally struct {
	unlinked, gone, inGrace, notAFile, failed int
}

// refusesForLibrary reports whether the tick t describes must stop because a
// library root and one of trees overlap (LibraryLayout.Overlap), or because the
// bridge cannot tell which roots its settings file names (SetLibraryLayout).
// An overlap is the reason wherever there is one, and the file a clause after
// it: the folder is named then, and moving it keeps what lies in it. Either is
// said as every refusal is: through the latch, and on t's summary line.
func (s *OrphanSidecarSweeper) refusesForLibrary(tickStart time.Time, t orphanTick, trees ...string) bool {
	layout, err := s.libraryLayout()
	r := orphanRefusal{OrphanRefusalLibraryRoot, msgOrphanLibraryRoot, layout.Overlap(trees...), orphanLibraryRootHint}
	switch {
	case r.reason == "" && err == nil:
		return false
	case r.reason == "":
		r = orphanRefusal{OrphanRefusalSettingsFile, msgOrphanSettingsFile, err.Error(), orphanSettingsFileHint}
	case err != nil:
		r.reason += "; and " + err.Error()
	}
	s.noteRefusal(tickStart, t.root, r, nil)
	t.refused = true
	t.log()
	return true
}

// noteRefusal logs a refused tick through the latch (refusalLatch): one
// WARN when a streak of refused ticks starts, then at most one per
// sweepRefusalRepeat while it lasts, measured between tick starts.
//
// A streak is of one kind of refusal: a tick refused for another one
// starts a new streak and logs at once, since its advice differs. The
// reason carries the numbers; the examples, when the refusal has orphans
// to name, are relative to the variants directory, the form the doctor
// names them in. No hint names `bridge variants move`: that command needs
// the ROWS, and in the lost-index and empty-catalog shapes there are none
// to move (#940).
func (s *OrphanSidecarSweeper) noteRefusal(now time.Time, root string, r orphanRefusal, orphans []string) {
	if !s.latch.refuse(now, r.kind) {
		return
	}
	attrs := []any{slog.String("reason", r.reason), slog.String("variants_dir", root)}
	examples := make([]string, 0, orphanRefusalExamples)
	for _, p := range orphans {
		if len(examples) == orphanRefusalExamples {
			break
		}
		if rel, err := filepath.Rel(root, p); err == nil {
			p = rel
		}
		examples = append(examples, p)
	}
	if len(examples) > 0 {
		attrs = append(attrs, slog.Any("examples", examples))
	}
	logger.Warn(r.msg, append(attrs, slog.String("hint", r.hint))...)
}

// emptyCatalogRefusal decides whether a tick whose known set is empty must
// refuse, and says why; empty means the tick goes on to the other checks.
// known is the size of the tick's known set, rows of its catalog.
//
// The decision is EmptyCatalogOrphans', the one the CLI `--gc` sweeps make
// too: it refuses whenever the walk found a file this sweep would remove
// (a rendition, by its Consider), below the mass-orphan floor too, or an
// entry it could not stat, weighed as one such file. Until 2026-09-28 the
// refusal asked whether the directory held any entry at all (dirIsEmpty),
// and a variants directory holding only empty folders, a .DS_Store or the
// filesystem's lost+found refused forever, over nothing it would have
// unlinked. A directory the walk could not LIST is left to
// PartialWalkRefusal: it may hold renditions or nothing, and the walk
// reached no file to count.
func emptyCatalogRefusal(inv SidecarInventory, known, rows int) string {
	orphans, unstatted := EmptyCatalogOrphans(inv, known)
	if orphans == 0 {
		return ""
	}
	reason := fmt.Sprintf("%d variant row(s), none naming a sidecar, over %d sidecar file(s), every one of which reads as an orphan",
		rows, orphans)
	if unstatted > 0 {
		reason += fmt.Sprintf(", counting the %d entr(y/ies) the walk could not stat as such files", unstatted)
	}
	return reason
}

// orphanRefusal is one refused tick's WARN: its kind, the message of the
// kind, the numbers behind this refusal, and the kind's advice.
type orphanRefusal struct {
	kind              OrphanRefusalKind
	msg, reason, hint string
}

// OrphanRefusalKind names what a streak of refused ticks of the background
// orphan sweep refuses. The console receives it as a key and words it
// itself, the discipline the Jobs page keeps for every bounded reason.
type OrphanRefusalKind string

// The kinds of refusal the background orphan sweep's latch holds.
const (
	// OrphanRefusalMassOrphans: the catalog is far smaller than the tree it
	// describes, the lost-index shape (MassOrphanRefusalFor).
	OrphanRefusalMassOrphans OrphanRefusalKind = "massOrphans"
	// OrphanRefusalPartialWalk: the walk could not list part of the
	// variants directory (PartialWalkRefusal).
	OrphanRefusalPartialWalk OrphanRefusalKind = "partialWalk"
	// OrphanRefusalEmptyCatalog: no variant row names a sidecar while the
	// variants directory holds sidecar files, so every one of them would
	// read as an orphan (emptyCatalogRefusal).
	OrphanRefusalEmptyCatalog OrphanRefusalKind = "emptyCatalog"
	// OrphanRefusalLibraryRoot: a library root and the variants directory
	// overlap, or the bridge cannot tell whether they do, so an original
	// recording could read as an orphan (LibraryLayout.Overlap).
	OrphanRefusalLibraryRoot OrphanRefusalKind = "libraryRoot"
	// OrphanRefusalSettingsFile: the bridge cannot tell which library roots its
	// settings file names, so one in the variants directory could go unseen, and
	// no root it knows overlaps that directory (refusesForLibrary).
	OrphanRefusalSettingsFile OrphanRefusalKind = "settingsFile"
)

// OrphanRefusalKinds is every kind a refusing streak can be, for a caller
// that has to word each one (the console's Jobs card) and a test that
// holds it to that.
func OrphanRefusalKinds() []OrphanRefusalKind {
	return []OrphanRefusalKind{OrphanRefusalMassOrphans, OrphanRefusalPartialWalk, OrphanRefusalEmptyCatalog,
		OrphanRefusalLibraryRoot, OrphanRefusalSettingsFile}
}

// OrphanSweepStatus is what the background orphan sweep's refusal latch
// says, for a reader on another goroutine: until 2026-09-28 the console's
// Jobs card said "on" while every tick refused, and only the journal said
// otherwise.
type OrphanSweepStatus = RefusalStatus[OrphanRefusalKind]

// Status reports the refusal latch as the run goroutine last left it. Safe
// from any goroutine; the zero value (not refusing) before the first tick
// that decided anything, and for a nil sweeper.
func (s *OrphanSidecarSweeper) Status() OrphanSweepStatus {
	if s == nil {
		return OrphanSweepStatus{}
	}
	return s.latch.status()
}

// noteProceeding ends a refusal streak: the first tick whose walk finished
// and whose verdict proceeds says so, once, with the counts it proceeded
// on, an empty catalog's over a tree with nothing to remove included, and
// the kind of refusal that ended. Outside a streak it says nothing.
//
// The line claims only that the check passed, because the counts it passed
// on need not be a recovered catalog: a variants volume unmounted during a
// streak leaves a missing or empty directory, an inventory of nothing, and
// a verdict that proceeds (MassOrphanRefusal has no files to weigh). The
// counts say which it was, and a tree that comes back still stranded
// starts a new streak with a WARN of its own rather than waiting out a day.
func (s *OrphanSidecarSweeper) noteProceeding(root string, inv SidecarInventory, rows int) {
	ended := s.latch.lift()
	if ended == "" {
		return
	}
	logger.Info(msgOrphanRefusalLifted,
		slog.Int("files", inv.Files),
		slog.Int("orphans", inv.Orphans),
		slog.Int("rows", rows),
		slog.String("ended", string(ended)),
		slog.String("variants_dir", root),
	)
}

// orphanRefusalHint is the refusal line's advice, the CLI refusal's
// (`gcRefuseMassOrphans`) in one line.
const orphanRefusalHint = "nothing was unlinked. A catalog this much smaller than the tree it describes usually " +
	"means the INDEX was lost (a bridge.db restored from an older snapshot, or reset, or rows reaped after a host " +
	"move), not that the files are junk, and they cannot be re-derived from disk. Check `bridge doctor` " +
	"(variants-index) and restore the rows if they are recoverable. Only if the files really are junk: " +
	"`bridge upscale --gc --allow-mass-orphans`. This sweep has no override; it logs this when it starts " +
	"refusing and once a day while it keeps refusing."

// orphanPartialWalkHint is the advice of a refusal for a walk that could
// not read part of the tree.
const orphanPartialWalkHint = "nothing was unlinked. The mass-orphan check weighs the whole tree, and a " +
	"directory this walk could not list may hold any number of files it did not count, so a verdict on the " +
	"part it saw could let through a tree the whole would refuse. Make everything under the variants " +
	"directory listable by the user this bridge runs as (root-owned directories left by a CLI run with sudo " +
	"are the usual cause; the lost+found of an ext4 volume mounted AS the variants directory is the " +
	"filesystem's and does not count, while one of a volume mounted further down does). `bridge doctor` " +
	"(variants-index) reports the same directories. This sweep has no override; it logs this when it starts " +
	"refusing and once a day while it keeps refusing."

// orphanEmptyCatalogHint is the advice of a refusal for a catalog that
// names no sidecar over a variants directory that holds sidecar files. The
// CLI's way past it needs both flags from ten files up: --allow-empty gets
// past its own empty-catalog refusal, and with no rows every file is then
// more than the catalog holds, which --allow-mass-orphans waives.
const orphanEmptyCatalogHint = "nothing was unlinked. With no row naming a sidecar, every sidecar file in the " +
	"variants directory reads as an orphan, and this sweep does not remove a whole rendition tree on an empty " +
	"catalog. The catalog is empty for a while after bridge.db is reset or a library root change wipes the rows, " +
	"and fills again as tracks are rendered; if it stays empty, check that the bridge opened the database you " +
	"meant. Only if the files really are junk: `bridge upscale --gc --allow-empty --allow-mass-orphans`. This " +
	"sweep has no override; it logs this when it starts refusing and once a day while it keeps refusing."

// orphanLibraryRootHint is the advice of a refusal for a library root that
// overlaps the variants directory, beside the reason's own, which names the
// root and says what to move or set.
const orphanLibraryRootHint = "nothing was unlinked. A recording that lies in both has no variant row, and one named like a rendition would read as an orphan. " +
	"This sweep has no override; it logs this when it starts refusing and once a day while it keeps refusing."

// orphanSettingsFileHint is what a refusal for the settings file says beside
// its reason. What to do is the reason's alone: it depends on the cause, and
// a restart can lose the folder (SetLibraryLayout).
const orphanSettingsFileHint = "nothing was unlinked. A recording in a library folder this sweep does not know of has no variant row, and one named like a rendition would read as an orphan. " +
	"This sweep has no override; it logs this when it starts refusing and once a day while it keeps refusing."

// The orphan sweep's refusal lines: the latched WARN of each kind, and the
// Info line a tick logs when it proceeds after a streak of refusals.
const (
	msgOrphanRefusal       = "orphan sidecar sweep: refusing to unlink — the catalog is far smaller than the tree it describes"
	msgOrphanPartialWalk   = "orphan sidecar sweep: refusing to unlink — the walk could not read part of the variants directory"
	msgOrphanEmptyCatalog  = "orphan sidecar sweep: refusing to unlink — no variant row references any sidecar, but the variants directory holds sidecar files"
	msgOrphanLibraryRoot   = "orphan sidecar sweep: refusing to unlink — a library root and the variants directory overlap, or the bridge cannot tell"
	msgOrphanSettingsFile  = "orphan sidecar sweep: refusing to unlink — the settings file could not be read, or may not be the one this bridge started with, so a library folder that only it names could go unseen"
	msgOrphanRefusalLifted = "orphan sidecar sweep: no longer refusing — this tick read the whole tree and its counts pass the mass-orphan check"
)

// orphanTick is one tick's account, for its summary line.
type orphanTick struct {
	root string
	// walked is true once the inventory finished, so inv holds the whole
	// tree's counts. A walk that did not finish has none worth printing:
	// TakeSidecarInventory returns none, and zeros would read as an empty
	// tree.
	walked bool
	inv    SidecarInventory
	// refused is true when the tick unlinked nothing on purpose: a library
	// root overlaps the tree or the settings file's roots could not be told, the
	// catalog named no sidecar, the mass-orphan check refused, the walk could
	// not read part of the tree, or the inventory's lists did not pair up.
	refused bool
	tally   orphanTally
	// cutShort is true when a stop or a failure ended the walk or the
	// unlinks before they finished; cancelled, when that was the shutdown.
	cutShort, cancelled bool
}

// log writes the tick's one summary line, at Info: complete when its walk
// and its unlinks finished (a refused tick included: it finished
// deciding), cut short when a shutdown or a failure ended either first. It
// still carries what the tick unlinked before it ended, and says whether
// the shutdown stopped it (Gemini API review, #1004).
func (t orphanTick) log() {
	msg := msgOrphanTickComplete
	if t.cutShort {
		msg = msgOrphanTickCutShort
	}
	attrs := make([]slog.Attr, 0, 13)
	if t.walked {
		attrs = append(attrs,
			slog.Int("files", t.inv.Files),
			slog.Int("known", t.inv.Known),
			slog.Int("orphans", t.inv.Orphans),
			// How many of them the tick kept paths for and could try
			// (gcRetainedPerUnlink): failed == retained with unlinked == 0
			// is a tick stalled behind files this user cannot remove.
			slog.Int("retained", len(t.inv.OrphanPaths)),
			slog.Int("unreadable", t.inv.Unreadable),
			slog.Bool("refused", t.refused),
		)
	} else if t.refused { // before its walk, for the library
		attrs = append(attrs, slog.Bool("refused", true))
	}
	attrs = append(attrs,
		slog.Int("unlinked", t.tally.unlinked),
		slog.Int("gone", t.tally.gone),
		slog.Int("in_grace", t.tally.inGrace),
		slog.Int("not_a_file", t.tally.notAFile),
		slog.Int("failed", t.tally.failed),
		slog.Bool("cancelled", t.cancelled),
		slog.String("variants_dir", t.root),
	)
	logger.LogAttrs(context.Background(), slog.LevelInfo, msg, attrs...)
}

// The orphan sweep's summary line, one per tick that reached the walk or
// refused before it: complete when its walk and its unlinks finished, or it
// refused, cut short when a shutdown or a failure ended one of them first.
const (
	msgOrphanTickComplete = "orphan sidecar sweep: tick complete"
	msgOrphanTickCutShort = "orphan sidecar sweep: tick cut short"
)

// KnownSidecarSet is the forward sweeps' "this file has a row" set:
// every row's recorded `sidecar_path` AND its canonical path under
// `variantsDir` (CanonicalSidecarPath — empty, and skipped, for a row
// with no source identity) AND its previous one (previousSidecarPath, empty
// for most rows): the paths LocateSidecar looks at, so that no sweep unlinks
// a file before its row has been pointed at it. Each is keyed by
// KnownSidecarKey, the spelling TakeSidecarInventory looks every walked file
// up in. Shared by OrphanSidecarSweeper, `bridge upscale --gc` and `bridge
// doctor`'s variants-index, so they cannot disagree about which files a
// relocated catalog owns.
func KnownSidecarSet(variantsDir string, rows []VariantSnapshot) map[string]struct{} {
	known := make(map[string]struct{}, 2*len(rows))
	for _, r := range rows {
		for _, path := range []string{r.SidecarPath, CanonicalSidecarPath(variantsDir, r), previousSidecarPath(variantsDir, r)} {
			if path != "" {
				known[KnownSidecarKey(path)] = struct{}{}
			}
		}
	}
	return known
}

// KnownSidecarKey is the one spelling a forward sweep compares a path in:
// cleaned, each name in it without the dots and spaces at its end, composed
// (NFC) and lowercased. KnownSidecarSet keys every row by it,
// TakeSidecarInventory looks every file it walks up by it, and `bridge
// analyze --gc` keys its waveform rows by it, so none of them can read a file
// its row names as an orphan to unlink.
//
// Lowercased, because on a case-insensitive filesystem (APFS, NTFS by
// default) the walk hands back the name as the directory holds it, which
// can differ in case from the path the row recorded (CodeRabbit on #477).
//
// Composed, because an HFS+ volume stores every name decomposed (its own
// canonical decomposition: NFD but for a few ranges it leaves as they
// are, Apple's TN1150), whatever spelling created it, and a walk hands it
// back that way, while the row records the spelling the file was written
// by: the library's relative path as the scanner read it, composed (NFC)
// on most filesystems. APFS keeps the spelling a name was created with and
// looks either one up, so a tree copied there from HFS+ keeps its
// decomposed names. Every such spelling is canonically equivalent to the
// name, and NFC turns canonically equivalent strings into one, the ranges
// HFS+ leaves alone included. Keyed by the case alone, a live rendition on
// either was an
// orphan to the forward sweeps while LocateSidecar's stat of the composed
// path reached it, so `upscale --gc`, `analyze --gc` and the background
// sweep unlinked it, and it was rendered again (backlog B206, measured on
// an HFS+ disk image and on APFS). Composed BEFORE it is lowercased:
// strings.ToLower maps rune by rune, which does not commute with
// decomposition (U+0130 İ lowers to "i", its decomposition I+U+0307 to
// "i"+U+0307), so lowercasing first leaves such a name keyed two ways,
// while two spellings of one name compose to the same string, whose key
// is then one. manifest.NFCCompose is the composer `unicode_lower` calls,
// never a second copy.
//
// Without the dots and spaces at a name's end, because a drive can hold the
// name without them: on Linux FAT32 and exFAT store `R.E.M.` as `R.E.M` and
// open it under either name, so the row named the folder as the bridge had
// written it, the walk handed it back as the drive held it, and the sweeps
// unlinked every live rendition of that artist (backlog B1829). The layout
// gives no folder such an ending now (transcode.VariantSidecarPath), but a row
// keeps the path it was written with, and a waveform's folders keep the
// library's names. A name of dots and spaces only is left alone, `..` among
// them: without them it would be no name at all.
//
// All three folds only make MORE files known, never fewer, which is the safe
// direction for a sweep that unlinks what is not known: on a filesystem
// that looks a name up by its bytes (ext4, and NTFS for normalization), a
// file whose name differs from a row's only by case, by normalization or by
// such an ending is kept, though no row's path opens it.
// That costs at most a file a sweep would have removed (the reverse sweep
// reaps such a row, after which its file is an orphan again); reading a
// live file as an orphan costs the rendition. Nothing else reads the keys:
// the mass-orphan ratio and the doctor's variants-index count are the
// walk's Known and Orphans, so a fold moves a file from the second to the
// first and both read fewer orphans.
//
// An empty path keys to "": it names no file, and filepath.Clean would
// spell it ".", the working directory (Gemini on #1141). No caller passes
// one today (each skips a row with no path, and a walked path is under a
// root the walk refused to take empty), so this keeps a key that is a
// path from ever meaning the working directory.
func KnownSidecarKey(path string) string {
	if path == "" {
		return ""
	}
	names := strings.Split(filepath.Clean(path), string(filepath.Separator))
	for i, name := range names {
		if kept := strings.TrimRight(name, ". "); kept != "" {
			names[i] = kept
		}
	}
	return strings.ToLower(manifest.NFCCompose(strings.Join(names, string(filepath.Separator))))
}
