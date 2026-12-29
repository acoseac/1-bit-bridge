// Package integrity contains the bridge's proactive consistency
// watchers — long-lived goroutines that walk durable state on a
// schedule and reconcile drift between what the bridge thinks
// exists (SQLite manifest, track_variants table) and what
// actually exists on disk.
//
// The library-source-file watcher lives in internal/manifest's
// Scanner.RunPeriodic (6 h default, plus optional fsnotify). The
// upscale-variant watcher lives here. Both pair with the
// equivalent reactive paths in internal/api (download serving
// stat-on-open; the manifest scanner's per-walk diff) — the
// schedulers handle the "operator did something while the
// bridge wasn't looking" cases.
package integrity

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/ctxerr"
	"github.com/acoseac/1-bit-bridge/internal/logging"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

var logger = logging.Component("integrity")

// stopGrace bounds how long a stopFn waits for its run goroutine to return.
//
// A var, not a const, so the tests can shorten it — and shared by both
// long-lived loops in this package so there is one answer to "how long does
// shutdown wait for integrity work". Bounded rather than unconditional for the
// reason every other wait in this tree is: a wedged tick must degrade to a log
// line, never a hung process exit.
var stopGrace = 5 * time.Second

// VariantWatcher walks the track_variants table on a cadence
// configurable via cfg.Integrity.VariantSweepInterval (default
// 1 h) and reconciles rows whose sidecar file no longer exists
// on disk. Reasons a sidecar might disappear outside the
// bridge: operator `rm -rf <DataDir>/transcoded/`, backup
// software with eager retention, disk-image rebuild that
// preserved the SQLite DB but not the sidecar tree.
//
// A miss at the RECORDED path is not yet a disappearance. The
// sweep first asks LocateSidecar (locate.go) whether the file
// sits at its canonical place under the CURRENT variants dir,
// or at the one the layout before gave it there (backlog B1829),
// with the recorded size — the state every row is in after the
// database and the tree move hosts together — and if so ADOPTS
// the row (rewrites `sidecar_path`; no `indexed_at` bump, nothing
// on the wire, because nothing changed for a client). Only a row
// whose file is at none of them is removed via the supplied
// reconciler (bumps `tracks.indexed_at` so iOS delta-sync sees
// the disappearance), and only while the row is still the one the
// tick listed (VariantReconciler.DeleteVariantIfUnchanged: a row
// `bridge variants move` relocated during the tick, or a render
// rewrote, is left for the next tick; backlog B204), and a single
// batched `upscale.deleted` SSE event is published per tick — iOS
// reconciles immediately without waiting for a manifest re-sync.
//
// Two guards sit between "missing" and "deleted", and each is a kind of
// refusal (VariantRefusalKind). The mount-loss guard
// (VariantsDirSweepBlockReason) skips the whole tick when the
// directory is gone, holds no rendition (empty, or only what is not a
// rendition; backlog B223) or is unreadable while the catalog has rows.
// The relocation guard (MassDeleteRefusal) skips the DELETIONS of a
// tick that would reap more than
// cfg.Integrity.VariantSweepMaxDeletePercent of the catalog while
// the directory still holds sidecar files — the 2026-09-20 shape,
// where the directory was healthy and full and every row still
// pointed at the old host's path. Adoptions are applied either way;
// they are never the dangerous half.
//
// Every tick that saw rows logs ONE summary line (rows / present
// / adopted / deleted / mismatched / failed / refused / skipped) at
// Info, at Warn when it deleted anything — the field report's
// first finding was that 10,248 deletions produced no line at all.
// A REFUSAL, of either kind, is logged through the refusal latch it
// shares with OrphanSidecarSweeper (refusalLatch): one WARN when a
// streak of refused ticks starts or turns into the other kind, again
// at most once a day while it lasts, and one Info line when a tick
// passes both guards again. The relocation refusal WARNed on every
// tick until 2026-09-29, twice (the refusal and a Warn summary), and a
// relocation lasts until someone acts on it: fourteen WARN lines in
// thirteen seconds on a real serve at a 2 s interval, 48 a day at the
// default hour (backlog B65). The mount-loss skip WARNed on every tick
// until 2026-09-29 and logged no summary: nine WARN lines in sixteen
// seconds at a 2 s interval, 24 a day at the default hour, for as long
// as the volume stays unmounted (backlog B131). The latch publishes
// itself for the console (Status), whose Jobs card said "on"
// throughout both.
//
// Threading: one long-lived goroutine spun up by Start; stops
// on the supplied ctx's cancellation. Time.NewTicker is reset
// on every tick (we use a manual select loop) so the first
// sweep fires immediately at boot — closes the "operator
// deleted variant files while the bridge was down" case
// without waiting for the first interval to elapse.
type VariantWatcher struct {
	lister     VariantLister
	reconciler VariantReconciler
	publish    PublishFunc
	// variantsDir resolves the effective variants directory for the
	// mount-loss guard AND the relocation probe, and is asked PER
	// TICK — see NewVariantWatcher.
	variantsDir func() string
	interval    time.Duration
	// maxDeletePercent is the relocation guard's threshold
	// (cfg.Integrity.VariantSweepMaxDeletePercent); see MassDeleteRefusal.
	maxDeletePercent int

	// refusal is the log latch of both refusals (refusalLatch), the only
	// state that crosses ticks. A refused tick sets it to its kind: the
	// mount-loss guard's (VariantRefusalVariantsDir) or the relocation
	// guard's (VariantRefusalRelocation). A tick that passes both clears
	// it, a tick over an empty catalog included (it has nothing to refuse).
	// A tick that decided nothing leaves it alone: a listing that failed,
	// a tick the shutdown stopped in its first pass. Owned by the run
	// goroutine; the tests drive tick directly, never beside a running
	// loop. Status reads its publication from any goroutine.
	refusal refusalLatch[VariantRefusalKind]

	// onTickComplete fires after every full sweep completes;
	// the test harness wires this to drive deterministic sync
	// without polling the watcher's internal state. nil in
	// production — Go's linker drops the call when unused.
	onTickComplete func(SweepReport)

	// startOnce + stopOnce + done live on the struct (NOT as
	// locals inside Start) so a hypothetical second Start
	// returns a stopFn that closes the SAME channel the
	// original run goroutine selects on. Pre-fix `done` was
	// `Start`-local: a second Start's stopFn closed a fresh
	// channel and couldn't reach the active loop. CodeRabbit
	// Major on PR #209.
	startOnce sync.Once
	stopOnce  sync.Once
	done      chan struct{}
	// exited is closed when the run goroutine returns, so stopFn can
	// JOIN it rather than merely signalling. See Start.
	exited chan struct{}
}

// VariantLister enumerates every row in the track_variants
// table. The watcher consumes the snapshot per tick and
// stats each sidecar path. Mirrors the manifest.Store
// method shape; cmd/bridge wires the adapter.
type VariantLister interface {
	AllVariants() ([]VariantSnapshot, error)
}

// VariantReconciler is the write half the sweep needs, both arms
// keyed by (source_path, variant_id).
//
// DeleteVariantIfUnchanged removes the row r was listed from, only while
// the row still records r.SidecarPath, r.SizeBytes and r.CreatedAt, and
// otherwise writes nothing and returns an error wrapping
// manifest.ErrVariantChanged. The Store's DeleteVariantIfUnchanged makes
// that comparison in the DELETE itself and transactionally bumps
// `tracks.indexed_at` so iOS delta-sync observes the removal on the next
// manifest fetch. Conditional because the tick judges the rows as it
// LISTED them, and another writer can change one in between: a `bridge
// variants move` run while the bridge serves (what the console and
// `bridge doctor` tell an operator to do) relocates rows to a directory
// that is not the variants directory yet, so a row it moved after the
// listing reads as gone at both places the tick looks, and an
// unconditional delete removed it with its file intact at the move's
// destination (backlog B204). Per-row error tolerance: a tick logs and
// continues on per-row failure, but still publishes the events for the
// rows that DID delete.
//
// AdoptVariantSidecar rewrites the `sidecar_path` of the row r was listed from
// to the location LocateSidecar found the file at, only while the row still
// records r.SidecarPath, and otherwise writes nothing and returns an error
// wrapping manifest.ErrVariantChanged: a render that finished since the
// listing has recorded its own copy, which is not always where the tick found
// one (backlog B1829). The Store's UpdateVariantSidecarPath deliberately does
// NOT bump `indexed_at` — a path-only change is invisible to a client — which
// is what makes adopting a whole relocated catalog free on the wire.
//
// One interface rather than an optional upgrade on the deleter: a
// `.(VariantAdopter)` type assertion that the production adapter
// forgot to satisfy would silently turn every relocation back into
// a deletion while a test fake that did satisfy it stayed green.
// The compiler enforces the wiring instead.
type VariantReconciler interface {
	DeleteVariantIfUnchanged(r VariantSnapshot) error
	AdoptVariantSidecar(r VariantSnapshot, newSidecarPath string) error
}

// PublishFunc is the domain-specific publish callback fired
// once per sweep that observed at least one missing sidecar.
// The integrity package keeps the wire-shape construction at
// the cmd/bridge wiring layer so it can build the typed
// api.UpscaleDeletedEvent without an upward import cycle —
// the integrity package only knows "I observed these
// disappearances", not the broker's serialization concerns.
//
// `paths` and `variantIDs` are positional but NOT zipped 1:1:
// callers treat them as the set of paths affected AND the
// set of variantIDs that disappeared somewhere in those
// paths. Same semantic the api.UpscaleDeletedEvent struct
// already documents.
type PublishFunc func(paths []string, variantIDs []string)

// VariantSnapshot is the integrity-package-local projection of
// one track_variants row. Mirrors `api.VariantSummary` but
// stays internal to integrity so the package doesn't import
// internal/api (which would create an upward dependency cycle
// — api consumes integrity events via the broker, not the
// other way round).
type VariantSnapshot struct {
	SourcePath  string
	VariantID   string
	SidecarPath string
	// SizeBytes is the row's recorded sidecar size, which the
	// relocation probe compares against a file found at the canonical
	// location so a partial copy is never adopted (LocateSidecar).
	SizeBytes int64
	// CreatedAt is the row's created_at, the time its render completed.
	// The watcher's delete compares it with SidecarPath and SizeBytes, so
	// a row re-rendered during a tick, which a render can leave at the
	// same path with the same size, is not deleted on the strength of the
	// row the tick listed (DeleteVariantIfUnchanged).
	CreatedAt int64
}

// SweepReport is what one tick did, in rows. Rows is the catalog
// size the tick saw; the rest partition it (Refused counts the
// missing rows the relocation guard declined to delete). Handed to
// the test seam and folded into the per-tick summary log line.
type SweepReport struct {
	Rows       int
	Present    int
	Adopted    int
	Deleted    int
	Mismatched int
	// Failed counts rows a stat, an adoption UPDATE or a DELETE failed
	// on — each kept as it was, each logged, none a deletion.
	Failed  int
	Refused int
	// Changed counts rows whose adoption, or whose delete in pass two, found
	// the row no longer the one the tick listed (manifest.ErrVariantChanged):
	// another writer moved, re-rendered or removed it during the tick. Kept,
	// for the next tick to judge as it is then (backlog B204).
	Changed int
	// Skipped is true when the tick did not sweep at all — the
	// mount-loss guard fired, or the catalog query failed.
	Skipped bool
	// Cancelled is true when the context ended mid-tick, so the counts
	// describe a PARTIAL pass. Distinct from Skipped, which means
	// nothing was swept: a cancelled tick has real adoptions and real
	// deletions behind it, and a seam that could not tell the two apart
	// would read a shutdown as a no-op.
	Cancelled bool
}

// NewVariantWatcher constructs a watcher. interval ≤ 0 disables
// the watcher entirely — Start returns a no-op stopFn. Used by
// operators on minimal deploys who only run `--gc` manually.
//
// `variantsDir` resolves the effective variants output directory
// (`cfg.Upscale.EffectiveVariantsDir`) the sidecar paths live
// under. Before every sweep the watcher probes it via
// VariantsDirSweepBlock and skips the whole tick when the
// directory is missing or holds no rendition while rows exist — the
// signature of a cleanly-unmounted variants volume, where every per-row
// stat would report ENOENT and an unguarded sweep would
// mass-delete the catalog (2026-07-21 review H4). It asks again,
// by identity, as rows read as missing and before it deletes, so a
// volume unmounted during the tick is refused too (backlog B203).
// A nil provider, or one answering "", disables the guard (legacy
// unconditional sweep).
//
// A PROVIDER rather than a path, asked on every tick: the
// directory is a hot setting (POST /api/upscale/variants-dir), and
// a value captured at construction kept probing the volume the
// operator had moved AWAY from — so the guard that exists to
// notice an unmounted variants volume was watching the wrong one
// for the rest of the process. Every consumer of the field reads
// it live now, which is the rule for hot config: either every
// consumer reads a field live or every consumer takes it at boot,
// never a split. The same provider answers the relocation probe:
// "where should this row's file be NOW" has to be asked of the
// directory that is current on this tick.
//
// `maxDeletePercent` is the relocation guard's threshold
// (cfg.Integrity.VariantSweepMaxDeletePercent, already bounded to
// 0..100 by config validation); see MassDeleteRefusal.
func NewVariantWatcher(lister VariantLister, reconciler VariantReconciler, publish PublishFunc, variantsDir func() string, interval time.Duration, maxDeletePercent int) *VariantWatcher {
	return &VariantWatcher{
		lister:           lister,
		reconciler:       reconciler,
		publish:          publish,
		variantsDir:      variantsDir,
		interval:         interval,
		maxDeletePercent: maxDeletePercent,
	}
}

// SetOnTickComplete is a test-only seam. Production wires nil.
// Same convention as transcode.Pool's SetOnStateChange — the
// test harness can register a callback once at construction
// without exposing internal channels.
func (w *VariantWatcher) SetOnTickComplete(fn func(SweepReport)) {
	w.onTickComplete = fn
}

// Start spins up the long-lived sweep goroutine and returns a
// stopFn the caller `defer`s on shutdown. The goroutine fires
// one immediate sweep at boot, then ticks every `interval`. A
// cancelled context AND the returned stopFn both cleanly stop
// the loop; either is sufficient (they're equivalent paths).
//
// Idempotent: a duplicate Start returns a stopFn that closes
// the SAME `w.done` channel the active run goroutine is
// selecting on. Both `startOnce` and `stopOnce` live on the
// struct so a second Start's stopFn doesn't pointlessly close
// a fresh per-call channel the run loop never sees. Calling
// Start with interval ≤ 0 returns a no-op stopFn — no
// goroutine is spawned at all (avoids the per-process resource
// cost on minimal deploys).
func (w *VariantWatcher) Start(ctx context.Context) (stopFn func()) {
	if w == nil || w.interval <= 0 {
		return func() {
			// No-op stopFn — Start was a no-op (interval ≤ 0
			// disables the watcher entirely; see docstring above),
			// so there's nothing to stop.
		}
	}
	w.startOnce.Do(func() {
		w.done = make(chan struct{})
		w.exited = make(chan struct{})
		go func() {
			defer close(w.exited)
			w.run(ctx, w.done)
		}()
	})
	return func() {
		w.stopOnce.Do(func() {
			// Cancel via the done channel — the run loop
			// selects on both ctx.Done() AND `done`, so the
			// caller can short-circuit even when the ctx
			// is the long-lived process-root context.
			if w.done != nil {
				close(w.done)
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
			if w.exited != nil {
				t := time.NewTimer(stopGrace)
				defer t.Stop()
				select {
				case <-w.exited:
				case <-t.C:
				}
			}
		})
	}
}

// run is the watcher goroutine body. One tick at boot, then
// `interval`-spaced ticks until ctx cancels OR stopFn closes
// `done`. Per-tick errors log but never abort the loop —
// transient SQLite hiccups shouldn't permanently disable the
// watcher.
func (w *VariantWatcher) run(ctx context.Context, done chan struct{}) {
	// Immediate sweep at boot covers the "operator deleted
	// variants while the bridge was down" case without
	// waiting `interval` for the first sweep — and, since the
	// 2026-09-20 report, the "database and tree moved hosts
	// together" case, which the same boot sweep used to turn
	// into a whole-catalog deletion.
	report := w.tick(ctx)
	if w.onTickComplete != nil {
		w.onTickComplete(report)
	}
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-done:
			return
		case <-ticker.C:
			report := w.tick(ctx)
			if w.onTickComplete != nil {
				w.onTickComplete(report)
			}
		}
	}
}

// currentVariantsDir asks the provider, treating a nil provider as
// "no guard" — the same answer an empty path gives.
func (w *VariantWatcher) currentVariantsDir() string {
	if w.variantsDir == nil {
		return ""
	}
	return w.variantsDir()
}

// tick performs one full sweep and reports what it did. Logs ERROR
// only on the outer AllVariants query failure (the only path where
// we can't even start); WARN (sampled per tick, see logSample) on
// per-row stat / adopt / delete failures; ONE summary line per
// tick that saw rows; and a refusal through the latch (noteRefusal,
// noteProceeding). Skips wholesale (nothing touched, a refusal of
// the mount-loss kind) when the variants dir probe reports missing,
// holding no rendition or unreadable with rows in the catalog — see
// NewVariantWatcher and VariantsDirSweepBlockReason. Refuses as the
// same kind, deleting nothing, when the path stops naming the
// directory that probe saw before the tick deletes: a volume
// unmounted during the tick (classify, VariantsDirChanged).
//
// Two passes over the snapshot. The first classifies every row with
// LocateSidecar and applies the ADOPTIONS as it goes (a relocated
// row's file is right there; nothing about adopting it depends on
// the rest of the catalog). The second applies the DELETIONS — but
// only after MassDeleteRefusal has looked at how many there are
// against how many rows the tick saw, which is a question that can
// only be asked once the whole snapshot is classified. That ordering
// is the point: the guard needs the count, and the count is not known
// until every row has been asked.
func (w *VariantWatcher) tick(ctx context.Context) SweepReport {
	// The tick's start, for the refusal latch: its repeat is measured
	// between tick starts, on the monotonic clock.
	tickStart := time.Now()
	rows, err := w.lister.AllVariants()
	if err != nil {
		return listingFailed(ctx, err)
	}
	dir := w.currentVariantsDir()
	if len(rows) == 0 {
		// Nothing to delete, so nothing to refuse: a streak ends here,
		// since the rows it withheld are gone (reaped by `bridge upscale
		// --gc --allow-mass-delete`, say, or a reset database), and a
		// relocation after it is a new streak that WARNs at once. Still no
		// summary line: an empty catalog has nothing to summarise.
		w.noteProceeding(dir, 0, 0)
		return SweepReport{}
	}
	// Mount-loss guard: rows exist but the whole variants dir is
	// missing or holds no rendition → the volume is almost certainly
	// unmounted (a clean unmount reverts the mountpoint to a local
	// dir, holding nothing or what was written there while the volume
	// was away, a .DS_Store or the folders a failed render left:
	// backlog B223), NOT a library whose every sidecar was individually
	// deleted. Skip the sweep rather than mass-deleting the
	// catalog on per-row ENOENTs. Probed per tick so a later
	// unmount is caught even after healthy ticks. Shares the
	// helper with `bridge upscale --gc`'s reverse-sweep guard.
	// The directory is RESOLVED per tick too, so a hot move of
	// the variants dir moves the probe with it.
	//
	// A refusal of its own kind, through the latch: one WARN when the
	// streak starts and at most one a day while it lasts, and the tick's
	// summary at Info, as a refused relocation's is. It WARNed on every
	// tick until 2026-09-29 (backlog B131), for a state that lasts until
	// someone mounts the volume; a rendition download meanwhile answers
	// 410 and logs a WARN of its own, so the requests that fail still say
	// so as they fail.
	//
	// The probe proves the volume was there when the tick began and
	// says nothing about the rows classified after it, so the tick
	// keeps what the probe saw (start) and asks again that the path
	// still names that directory: as each row reads as missing, and
	// once more before it deletes anything (backlog B203; see
	// VariantsDirChanged).
	var start os.FileInfo
	if dir != "" {
		block := VariantsDirSweepBlock(dir)
		if block.Reason != "" {
			report := SweepReport{Rows: len(rows), Skipped: true}
			w.noteRefusal(tickStart, dir, VariantRefusalVariantsDir, block.Reason, len(rows))
			w.logSummary(dir, report)
			return report
		}
		start = block.Info
	}

	report := SweepReport{Rows: len(rows)}
	var sample logSampler
	missing, changed, stopped := w.classify(ctx, dir, start, rows, &report, &sample)
	if stopped {
		// Still one summary line. The docblock's promise is "every tick
		// that saw rows logs ONE summary line", and a cancelled pass one
		// has already applied its adoptions — returning bare left a
		// shutdown mid-sweep with per-row lines (sampled at ten) and no
		// totals, which is a smaller copy of the silence the field
		// report's first finding was about.
		report.Cancelled = true
		w.logSummary(dir, report)
		return report
	}
	if changed != "" {
		return w.refuseChangedDir(tickStart, dir, changed, len(missing), report)
	}

	// Relocation guard, asked of the whole tick. A refusal leaves the
	// rows in place for the operator to look at; the reason says exactly
	// what was seen, through the latch, and the summary line counts the
	// rows it kept.
	if reason := MassDeleteRefusal(dir, len(missing), len(rows), w.maxDeletePercent); reason != "" {
		report.Refused = len(missing)
		w.noteRefusal(tickStart, dir, VariantRefusalRelocation, reason, len(rows))
		w.logSummary(dir, report)
		return report
	}
	// Once more before anything is deleted: the relocation check walked
	// the tree AFTER the last row was classified, and a volume that went
	// in between leaves it walking an empty local directory, which holds
	// no sidecars and lets a relocation's deletions through.
	//
	// Pass two deletes catalog ROWS, never files, and every row it deletes
	// was found missing while the path named the directory the tick began
	// on, as far as the checks saw (the check as each row read missing,
	// this one after the last). They see a change they observe and nothing
	// between them: a volume that went and came back between one row's
	// read and its check leaves that row here with its sidecar on the
	// volume again. So pass two asks LocateSidecar once more, just before
	// each delete, and deletes only a row still at neither location; any
	// other answer is counted as pass one would have counted it
	// (CodeRabbit on #1127).
	//
	// That recheck, like pass one, judges the row as the tick LISTED it,
	// and the delete removes the row only while it is still that row
	// (deleteMissing, DeleteVariantIfUnchanged): a row another writer
	// changed since the listing, `bridge variants move` above all, is a row
	// this tick never judged, whatever its listed verdict (backlog B204).
	if changed := VariantsDirChanged(dir, start); changed != "" {
		return w.refuseChangedDir(tickStart, dir, changed, len(missing), report)
	}
	w.noteProceeding(dir, len(rows), len(missing))

	// Pass two: delete, gathering what went for the one upscale.deleted
	// event the tick publishes.
	var gone deletions
	for _, r := range missing {
		select {
		case <-ctx.Done():
			// Same as pass one: the rows deleted before the
			// cancellation are real and the count is what says so.
			report.Cancelled = true
			w.publishDeleted(gone.paths, gone.variantIDs)
			w.logSummary(dir, report)
			return report
		default:
		}
		stillGone, stopped := w.classifyRow(ctx, dir, r, &report, &sample)
		if !stopped && !stillGone {
			continue
		}
		if stopped || w.deleteMissing(ctx, r, &report, &sample, &gone) {
			// A delete the shutdown stopped, or an adoption at the
			// recheck, ends the tick, as above.
			report.Cancelled = true
			w.publishDeleted(gone.paths, gone.variantIDs)
			w.logSummary(dir, report)
			return report
		}
	}
	w.publishDeleted(gone.paths, gone.variantIDs)
	w.logSummary(dir, report)
	return report
}

// classify is the tick's pass one: it asks LocateSidecar about every row,
// counting each verdict in report, applying the adoptions as it goes, and
// returning the rows whose sidecar is at neither location.
//
// It stops early in two cases. The shutdown (stopped): between rows, and
// when it stops an adoption. And the variants directory no longer being
// the one the tick began on (changed, the reason): asked as each row reads
// as missing, the only verdict that leads to a deletion, so a volume that
// goes and comes back inside the pass is seen too, if it is still gone
// when a missing read's check runs, which a check at the end of the pass
// is not; asked of that verdict alone, so a tick whose rows are all where
// they belong pays nothing for it. A remount between a row's read and its
// check (two system calls apart) is not seen, and that row goes to pass
// two, whose recheck before the delete keeps it if its sidecar is back.
// The row that saw the change is not returned: its verdict is about
// whatever the path named then.
func (w *VariantWatcher) classify(ctx context.Context, dir string, start os.FileInfo, rows []VariantSnapshot, report *SweepReport, sample *logSampler) (missing []VariantSnapshot, changed string, stopped bool) {
	for _, r := range rows {
		// Honour cancellation between rows so a shutdown during a long
		// sweep on a large library doesn't hold the process up for
		// minutes.
		if ctx.Err() != nil {
			return missing, "", true
		}
		gone, stopped := w.classifyRow(ctx, dir, r, report, sample)
		if stopped {
			// An adoption the shutdown stopped ends the tick, as the
			// check at the top of this loop would.
			return missing, "", true
		}
		if !gone {
			continue
		}
		if changed := VariantsDirChanged(dir, start); changed != "" {
			return missing, changed, false
		}
		missing = append(missing, r)
	}
	return missing, "", false
}

// classifyRow asks LocateSidecar where r's sidecar is and acts on the
// answer: it counts a present, mismatched or unreadable sidecar in report,
// and adopts a relocated one. A sidecar at neither location (gone) is
// counted by nothing here: pass one asks whether the directory is still
// the tick's before it keeps the row for pass two, and pass two asks again
// just before it deletes. stopped is true when the shutdown stopped an
// adoption.
func (w *VariantWatcher) classifyRow(ctx context.Context, dir string, r VariantSnapshot, report *SweepReport, sample *logSampler) (gone, stopped bool) {
	loc := LocateSidecar(dir, r)
	switch loc.Verdict {
	case SidecarPresent:
		report.Present++
	case SidecarRelocated:
		return false, w.adoptRelocated(ctx, r, loc, report, sample)
	case SidecarMismatched:
		report.Mismatched++
		sample.log(slog.LevelWarn, "integrity variant sweep: sidecar at canonical path has a different size; keeping the row",
			slog.String("source_path", r.SourcePath),
			slog.String("variant_id", r.VariantID),
			slog.String("canonical", loc.Canonical),
			slog.Int64("recorded_size", r.SizeBytes),
		)
	case SidecarUnknown:
		// Permission errors, I/O faults, etc. — log and skip rather
		// than treating as "missing". `--gc`'s reverse pass behaves
		// the same way.
		report.Failed++
		sample.log(slog.LevelWarn, "integrity variant sweep: stat failed",
			slog.String("sidecar", r.SidecarPath),
			slog.String("variant_id", r.VariantID),
			slog.Any("err", loc.Err),
		)
	case SidecarMissing:
		return true, false
	}
	return false, false
}

// refuseChangedDir ends a tick whose variants directory stopped being the
// one it began on, deleting nothing: the refusal of the mount-loss kind,
// through the latch, since an unmount is what it looks like, and the
// tick's summary with the rows it had found missing counted as refused.
// The adoptions it made stand: each pointed a row at its canonical path
// under the variants directory, or at its previous one, where a file of the
// recorded size was, and a row's file belongs at either whichever directory
// answered it. If the file is not there once the volume is, the next tick
// finds the row missing, as it would have without the adoption.
func (w *VariantWatcher) refuseChangedDir(tickStart time.Time, dir, reason string, missing int, report SweepReport) SweepReport {
	report.Refused = missing
	w.noteRefusal(tickStart, dir, VariantRefusalVariantsDir, reason, report.Rows)
	w.logSummary(dir, report)
	return report
}

// deletions is what a sweep's pass two deleted. `paths` is the deduplicated
// set of affected source paths; `variantIDs` is the (potentially repeating)
// set of deleted variantIDs. Per the upscale.deleted contract documented in
// internal/api/upscale_deleted_event.go: `Paths` and `VariantIDs` are NOT
// zipped 1:1, just the union of what disappeared. Dedup paths so a track
// with multiple missing variants (rare but legitimate — e.g. 96k + 192k
// variants for the same source both wiped by an external rm) doesn't emit
// the same path twice in the SSE payload. CodeRabbit Minor on PR #209.
type deletions struct {
	paths      []string
	variantIDs []string
	seen       map[string]struct{}
}

// add records r's row as deleted.
func (d *deletions) add(r VariantSnapshot) {
	d.variantIDs = append(d.variantIDs, r.VariantID)
	if _, dup := d.seen[r.SourcePath]; dup {
		return
	}
	if d.seen == nil {
		d.seen = make(map[string]struct{})
	}
	d.seen[r.SourcePath] = struct{}{}
	d.paths = append(d.paths, r.SourcePath)
}

// adoptRelocated points r's row at the sidecar LocateSidecar found, counting
// and logging the outcome in report. It reports whether the shutdown stopped
// the adoption, which ends the tick rather than counting as a failure. A row
// that is no longer the one the tick listed is kept and counted as changed, as
// deleteMissing does.
func (w *VariantWatcher) adoptRelocated(ctx context.Context, r VariantSnapshot, loc SidecarLocation, report *SweepReport, sample *logSampler) (stopped bool) {
	err := w.reconciler.AdoptVariantSidecar(r, loc.Canonical)
	switch {
	case err == nil:
		report.Adopted++
		sample.log(slog.LevelInfo, "integrity variant sweep: adopted relocated sidecar",
			slog.String("source_path", r.SourcePath),
			slog.String("variant_id", r.VariantID),
			slog.String("from", r.SidecarPath),
			slog.String("to", loc.Canonical),
		)
	case errors.Is(err, manifest.ErrVariantChanged):
		report.Changed++
		sample.log(slog.LevelInfo, msgVariantRowChanged,
			slog.String("source_path", r.SourcePath),
			slog.String("variant_id", r.VariantID),
			slog.String("listed", r.SidecarPath),
		)
	case ctxerr.WithoutCancellation(ctx, err) == nil:
		return true
	default:
		// The file is there and the row still points at the old path;
		// nothing is lost and the next tick asks again. Not a deletion
		// candidate under any reading.
		report.Failed++
		sample.log(slog.LevelWarn, "integrity variant sweep: adopt failed",
			slog.String("source_path", r.SourcePath),
			slog.String("variant_id", r.VariantID),
			slog.String("canonical", loc.Canonical),
			slog.Any("err", err),
		)
	}
	return false
}

// deleteMissing deletes r's row, whose sidecar is at neither location,
// counting and logging the outcome in report and recording a deletion in
// gone. It reports whether the shutdown stopped the delete, which ends the
// tick rather than counting as a failure.
//
// The delete is conditional (DeleteVariantIfUnchanged): a row that is no
// longer the one the tick listed is kept and counted as changed, with no
// event, since the tick's verdict was about the row as listed. The next
// tick lists it again and judges it as it is then. Logged at Info and
// sampled: another writer at work is no fault.
func (w *VariantWatcher) deleteMissing(ctx context.Context, r VariantSnapshot, report *SweepReport, sample *logSampler, gone *deletions) (stopped bool) {
	err := w.reconciler.DeleteVariantIfUnchanged(r)
	switch {
	case err == nil:
		report.Deleted++
		sample.log(slog.LevelInfo, "integrity variant sweep: deleted row whose sidecar is missing at both locations",
			slog.String("source_path", r.SourcePath),
			slog.String("variant_id", r.VariantID),
			slog.String("recorded", r.SidecarPath),
		)
		gone.add(r)
	case errors.Is(err, manifest.ErrVariantChanged):
		report.Changed++
		sample.log(slog.LevelInfo, msgVariantRowChanged,
			slog.String("source_path", r.SourcePath),
			slog.String("variant_id", r.VariantID),
			slog.String("listed", r.SidecarPath),
		)
	case ctxerr.WithoutCancellation(ctx, err) == nil:
		return true
	default:
		report.Failed++
		sample.log(slog.LevelWarn, "integrity variant sweep: DB delete failed",
			slog.String("source_path", r.SourcePath),
			slog.String("variant_id", r.VariantID),
			slog.Any("err", err),
		)
	}
	return false
}

// listingFailed reports a catalog listing that failed, and returns the
// report of a tick that could not sweep. A listing the shutdown stopped is
// not a failed sweep: the lister's adapter runs on the same scanCtx the tick
// does, and the report says the tick was cancelled, as every other stop in
// it does (Gemini API review, #1004).
func listingFailed(ctx context.Context, err error) SweepReport {
	failure := ctxerr.WithoutCancellation(ctx, err)
	if failure != nil {
		logger.Error("integrity variant sweep: AllVariants failed",
			slog.Any("err", failure),
		)
	}
	return SweepReport{Skipped: true, Cancelled: failure == nil}
}

// publishDeleted fires the single batched callback per sweep that
// observed at least one deletion — iOS reconciles all affected
// tracks in one pass rather than fielding N separate event hops.
func (w *VariantWatcher) publishDeleted(paths, variantIDs []string) {
	if len(paths) > 0 && w.publish != nil {
		w.publish(paths, variantIDs)
	}
}

// VariantRefusalKind names what a streak of the watcher's refused ticks
// refuses, the kind its refusalLatch keys a streak on. The console
// receives it as a key and words it itself, as it does the orphan sweep's
// (OrphanRefusalKind).
type VariantRefusalKind string

// The kinds of refusal the variant watcher's latch holds.
const (
	// VariantRefusalRelocation: more of the catalog's rows have no sidecar
	// at either location than the threshold allows, while the variants
	// directory still holds sidecar files (MassDeleteRefusal). The tick
	// adopts what it found and deletes nothing.
	VariantRefusalRelocation VariantRefusalKind = "relocation"
	// VariantRefusalVariantsDir: the variants directory is missing, holds
	// no rendition, is not a directory or is unreadable while the catalog
	// has rows, which is
	// what an unmounted volume looks like (VariantsDirSweepBlockReason).
	// The tick sweeps nothing.
	VariantRefusalVariantsDir VariantRefusalKind = "variantsDirUnavailable"
)

// VariantRefusalKinds is every kind a refusing streak of the variant
// watcher can be, for a caller that has to word each one (the console's
// Jobs card) and a test that holds it to that.
func VariantRefusalKinds() []VariantRefusalKind {
	return []VariantRefusalKind{VariantRefusalRelocation, VariantRefusalVariantsDir}
}

// VariantSweepStatus is what the variant watcher's refusal latch says, for
// a reader on another goroutine: until 2026-09-29 the console's Jobs card
// said "on" while every tick refused a relocation or skipped a variants
// directory that read as unmounted (backlog B131).
type VariantSweepStatus = RefusalStatus[VariantRefusalKind]

// Status reports the refusal latch as the run goroutine last left it. Safe
// from any goroutine; the zero value (not refusing) before the first tick
// that decided anything, and for a nil watcher.
func (w *VariantWatcher) Status() VariantSweepStatus {
	if w == nil {
		return VariantSweepStatus{}
	}
	return w.refusal.status()
}

// noteRefusal logs a tick refused as kind through the latch: one WARN when
// a streak of refused ticks starts or turns into the other kind, then at
// most one per sweepRefusalRepeat while it lasts, measured between tick
// starts (refusalLatch). The reason carries the numbers, and each kind its
// own message and advice.
func (w *VariantWatcher) noteRefusal(now time.Time, dir string, kind VariantRefusalKind, reason string, rows int) {
	if !w.refusal.refuse(now, kind) {
		return
	}
	msg, hint := msgVariantRefusal, variantRefusalHint
	if kind == VariantRefusalVariantsDir {
		msg, hint = msgVariantsDirUnavailable, variantsDirUnavailableHint
	}
	logger.Warn(msg,
		slog.String("reason", reason),
		slog.Int("rows", rows),
		slog.String("variants_dir", dir),
		slog.String("hint", hint),
	)
}

// noteProceeding ends a refusal streak: the first tick that passes both
// guards after one says so, once, with the counts it proceeded on and the
// kind of refusal that ended. Outside a streak it says nothing.
//
// The line claims only that the checks passed, because the counts it
// passed on need not be a catalog put right: a tree whose sidecars were
// removed after all passes them too, and the tick then deletes the rows
// (its summary says so, at Warn); an empty catalog passes them with
// nothing to delete, whatever the directory holds, since the mount-loss
// guard protects rows and there are none. A refusal that comes back
// starts a new streak with a WARN of its own rather than waiting out a day.
func (w *VariantWatcher) noteProceeding(dir string, rows, missing int) {
	ended := w.refusal.lift()
	if ended == "" {
		return
	}
	logger.Info(msgVariantRefusalLifted,
		slog.Int("rows", rows),
		slog.Int("missing", missing),
		slog.String("ended", string(ended)),
		slog.String("variants_dir", dir),
	)
}

// variantRefusalHint is the relocation refusal's advice.
const variantRefusalHint = "if the sidecars really are gone: `bridge upscale --gc --allow-mass-delete`; " +
	"if they were moved: put them at their source-mirrored paths under the variants directory, or " +
	"`bridge variants move --to <dir> --confirm MOVE`. This sweep has no override; it logs this when it " +
	"starts refusing and once a day while it keeps refusing."

// variantsDirUnavailableHint is the mount-loss refusal's advice.
const variantsDirUnavailableHint = "no row was deleted. A variants directory that is missing, holds no " +
	"rendition (nothing at all, or only files and folders that are not renditions) or is unreadable while the " +
	"catalog lists renditions, or that stops being the same directory during a sweep, is what an unmounted " +
	"volume looks like, and every row would read as a rendition that is gone. Mount the volume, or point the " +
	"variants directory at where the renditions are; until then a download of a rendition stored there answers " +
	"410. If every rendition was deleted on purpose: `bridge upscale --gc --allow-mass-delete`. This sweep has " +
	"no override; it logs this when it starts skipping and once a day while it keeps skipping."

// The watcher's lines: the latched WARN of each refusal, the Info line a
// tick logs when it passes both guards after a streak of either, and the
// one summary line of every tick that saw rows.
const (
	msgVariantRefusal         = "integrity variant sweep: refusing to delete rows — this looks like a relocation, not a deletion"
	msgVariantsDirUnavailable = "integrity variant sweep: skipping sweep, variants dir unhealthy with rows in catalog"
	msgVariantRefusalLifted   = "integrity variant sweep: no longer refusing — this tick's rows pass the mount-loss and relocation checks"
	msgVariantSweepSummary    = "integrity variant sweep: summary"
	// msgVariantRowChanged is deleteMissing's line for a row another writer
	// changed between the tick's listing and its delete.
	msgVariantRowChanged = "integrity variant sweep: row changed since this sweep listed it; kept for the next sweep"
)

// logSummary writes the one line per tick that the 2026-09-20 sweep
// never wrote. Warn when the tick deleted anything — the ticks an
// operator scrolling a journal is looking for — Info otherwise, so a
// healthy hourly tick is one findable line rather than silence.
//
// A REFUSED tick summarises at Info, with the rows it refused counted:
// its WARN is the refusal's, through the latch (noteRefusal), which says
// it when a streak starts and once a day while it lasts. Until
// 2026-09-29 this line was Warn for a refused tick too, so every tick of
// a streak WARNed twice. A tick the mount-loss guard skipped summarises
// the same way, with `skipped` and the rows it saw: it logged no summary
// until 2026-09-29, and a WARN on every tick instead.
//
// Reached from every exit that saw rows, INCLUDING the two
// cancellation arms. They used to return bare, so a shutdown partway
// through left ten sampled per-row lines and no totals — the same
// silence at a smaller scale, and the counts carry `cancelled` so the
// line is not read as a complete tick.
func (w *VariantWatcher) logSummary(dir string, r SweepReport) {
	level := slog.LevelInfo
	if r.Deleted > 0 {
		level = slog.LevelWarn
	}
	logger.Log(context.Background(), level, msgVariantSweepSummary,
		slog.Int("rows", r.Rows),
		slog.Int("present", r.Present),
		slog.Int("adopted", r.Adopted),
		slog.Int("deleted", r.Deleted),
		slog.Int("mismatched", r.Mismatched),
		slog.Int("failed", r.Failed),
		slog.Int("refused", r.Refused),
		slog.Int("changed", r.Changed),
		slog.Bool("skipped", r.Skipped),
		slog.Bool("cancelled", r.Cancelled),
		slog.String("variants_dir", dir),
	)
}

// logSampleCap is how many per-row lines of each message a tick emits
// at the message's own level before the rest drop to Debug. A relocated
// catalog adopts thousands of rows in one tick and a copy in flight
// mismatches thousands more every hour until it lands; the summary line
// carries the totals, and the M-SEARCH lesson (199,078 of 200,000 log
// lines) is that an unbounded per-row log makes every other line
// unfindable.
const logSampleCap = 10

// logSampler counts per-message emissions within one tick.
type logSampler struct {
	seen map[string]int
}

func (s *logSampler) log(level slog.Level, msg string, attrs ...slog.Attr) {
	if s.seen == nil {
		s.seen = make(map[string]int)
	}
	s.seen[msg]++
	if s.seen[msg] > logSampleCap {
		level = slog.LevelDebug
	}
	logger.LogAttrs(context.Background(), level, msg, attrs...)
}
