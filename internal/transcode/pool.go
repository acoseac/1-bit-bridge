package transcode

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/dropburst"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/metrics"
	"github.com/google/uuid"
)

// defaultJobTimeout caps a single transcode invocation. A typical
// 4-min FLAC upscale to 192/24 finishes in 10–30 s on commodity
// hardware; long classical movements top out around 3–4 min. 10
// minutes leaves generous headroom for legitimate long files while
// structurally bounding the slot leak from a corrupt header that
// puts sox into an indefinite spin. Files that genuinely need
// longer surface as failed jobs — operator-actionable, vs the
// prior silent deadlock.
//
// Per-pool override lives on `Pool.jobTimeout` so tests can shrink
// the deadline without mutating package-level global state (which
// would race with `t.Parallel()`). Matches the project's existing
// per-instance DI shape — see `Pool.runner` and `manifest.Store.now`.
const defaultJobTimeout = 10 * time.Minute

// Pool is the long-lived worker pool that hosts SoX conversions: the
// upscale, optimize and PCM-render variants. One consumer in production:
// `bridge serve` constructs one Pool at startup, unconditionally (always
// construct, never stop), attaches it to the api.Server, and feeds it from
// `POST /v1/upscale`, the batch Coordinator and the auto-optimize sweeper.
// The `bridge upscale` / `optimize` / `render` CLI commands run their own
// worker loop (cmd/bridge/upscale.go) and never construct one.
//
// The Pool's pending-job channel is bounded (`QueueCap`); enqueues
// are non-blocking via `select` + default → return ErrQueueFull
// instead of waiting. The HTTP handler maps that to a `503
// queue_full` response so a user spamming "Generate" on a 50k-
// track library bounces against a clean rejection rather than
// exhausting memory.
//
// **Dedup keyed on (source_path, variant_id)**: a duplicate
// enqueue while a job is already queued or running is refused with
// ErrDuplicateInflight and takes no slot. A job stops being "queued or
// running" at the same instant it is counted done, failed or dropped, never
// later: see finishJob. The hash set is mutex-guarded; reads happen on the
// HTTP handler goroutine, writes on the worker goroutines and the
// enqueue site. Same lock covers both — contention is bounded by
// the worker count.
//
// **A worker asks the live gate when it takes a job** (SetLiveGate), and a
// job taken while its gate is closed is DROPPED: it does not run, its claim
// is given back, it is counted as neither done nor failed, and it is
// announced as dropped (SetOnJobDropped), which is how its batch learns
// (backlog B155). serve never stops this pool (#781), so the gate is the
// only thing a switch-off reaches here; before the take-time check the
// queue ran to its end, up to 5,000 jobs a lane, each a sox render, a
// sidecar on disk and an `indexed_at` bump. serve's gate is the one of the
// rendition FAMILY a job renders (cmd/bridge renditionGates.admits), never
// its enqueuer's: one job serves every enqueuer of its (source, variant), a
// phone's request riding a sweep's job. A job already running when its gate
// closes finishes.
type Pool struct {
	store   *manifest.Store
	workers int
	// Two-channel priority queue (PR-pending). `optimizeJobs` carries
	// foreground/latency-sensitive `JobKindOptimize` jobs (CarPlay
	// downsample variants generated on-demand from the iOS handheld
	// plug-in path); `upscaleJobs` carries background `JobKindUpscale`
	// + empty-Kind (legacy default) jobs. Worker drain biases toward
	// optimize via a select-default phase + fair fallback select so
	// neither channel can starve the other.
	//
	// Pre-fix this was a single `jobs chan poolJob` FIFO; a 100-job
	// batch upscale could head-of-line block a CarPlay request that
	// landed mid-batch. Channel-level priority eliminates that HOL
	// blocking; it does NOT preempt an in-flight `exec.CommandContext`
	// sox subprocess once spawned — that mitigation belongs in a
	// future PR layering OS-level `nice` / `ionice` / `SetPriorityClass`
	// on the subprocess.
	//
	// `queueCap` is applied per-channel: each holds up to `queueCap`
	// jobs before the non-blocking enqueue path returns ErrQueueFull.
	// The 503 HTTP semantics carry over independently for each kind.
	optimizeJobs chan poolJob
	upscaleJobs  chan poolJob
	queueCap     int

	mu sync.Mutex
	// inflight maps the dedup key (source_path + "|" + variant_id) to
	// the CLAIM GENERATION currently occupying it — not to a bare
	// presence marker. See poolJob.claim and releaseDedupLocked: a job may
	// outlive its own entry (DropInflight), so "is this key taken" and
	// "is this key taken BY ME" are different questions, and only the
	// second one may authorise a release.
	inflight map[string]uint64
	// askedAgain holds the claims of jobs that somebody else asked for too
	// while they were in flight: Enqueue told them ErrDuplicateInflight, so
	// they count on the one job. Guarded by p.mu; stillWanted reads it, and
	// finishJob takes the claim out.
	askedAgain map[uint64]struct{}
	// claimSeq issues those generations. Guarded by p.mu; pre-incremented
	// so the first claim is 1 and a map miss (0) never matches.
	claimSeq uint64
	// The counters are guarded by p.mu together with inflight, as ONE
	// state. Enqueue claims a key and counts the job in one critical section,
	// finishJob gives the key back and counts the outcome in another, and
	// Stats reads all of them under the same lock. So no snapshot shows a job
	// both in flight and counted, and a job leaves the in-flight set only as
	// it is counted (DropInflight aside, which takes a still-running job out
	// of it on purpose). Plain integers rather than atomics on purpose: an
	// increment written outside the lock is then a data race the race
	// detector reports, not an atomic that compiles and quietly reopens the
	// window finishJob closes.
	enqueuedCnt uint64
	doneCnt     uint64
	failedCnt   uint64
	// droppedCnt counts the jobs a worker took while the live gate of their
	// kind was closed (SetLiveGate): neither done nor failed.
	droppedCnt uint64
	// drops is the run-of-drops bookkeeping (undecided jobs, the current
	// run), guarded by p.mu as well: one line per run of dropped jobs,
	// written before the drop that ends the run is counted
	// (dropburst.Tracker).
	drops *dropburst.Tracker

	wg         sync.WaitGroup
	stopCtx    context.Context
	stopCancel context.CancelFunc
	closed     atomic.Bool

	// activeJobs[workerID] holds the job worker `workerID` is currently
	// processing (nil = idle). One atomic.Pointer slot per worker, sized
	// once at NewPool. Single-writer-per-slot (the owning worker) +
	// lock-free reads via ActiveWorkers() for the live SSE worker grid.
	// The stored *ActiveJob is IMMUTABLE after Store — a reader never sees
	// a torn struct, and the JSON stays byte-stable while a job runs (it
	// carries StartedAtUnixMs, NOT a ticking elapsed) so the upscale SSE
	// frame diff-suppresses between real job transitions.
	activeJobs []atomic.Pointer[ActiveJob]

	// onStateChange fires after every observable state transition
	// (job enqueued, completed, sox-failed, store-failed). Nil when
	// not wired — silently dropped, same back-compat shape as every
	// other optional Pool integration. cmd/bridge wires this to
	// publish a fresh `/v1/upscale/stats` snapshot to the SSE
	// broker so iOS clients see push-delivered updates instead of
	// polling.
	//
	// **Threading model**: invoked synchronously, serially, on the
	// SINGLE long-lived publisher goroutine (`runPublisher`) when
	// it drains `stateChangeChan`. Workers send signals via the
	// non-blocking `fireStateChange()` helper (capacity-1 buffer +
	// select-default = signals coalesce); the publisher then calls
	// this callback at most once per drained signal. Implications
	// for the wired callback: (a) keep it bounded — a slow callback
	// stalls subsequent state-change AND job-complete deliveries
	// because the same publisher serves both channels; (b) MUST
	// NOT re-acquire `p.mu` (publisher already holds no Pool locks
	// but `Stats() / UpscaleStatsSnapshot` reads p.mu, and a
	// callback that takes another mutex layered above p.mu could
	// reintroduce the cross-mutex coupling the publisher pattern
	// was designed to eliminate); (c) MUST tolerate Stop() ordering
	// — see Stop()'s docstring.
	stateChangeMu sync.RWMutex
	onStateChange func()

	// onJobComplete fires exactly once per successful job, AFTER
	// `manifest.Store.UpsertVariant` returns nil — i.e. AFTER the
	// SQLite transaction commits, so any consumer-triggered manifest
	// re-sync will observe the new `track_variants` row and the
	// bumped `tracks.indexed_at` — and after finishJob has given the
	// job's path back and counted it, so a consumer reacting to the
	// event never meets ErrDuplicateInflight from the job it is
	// reacting to. Nil when not wired. cmd/bridge
	// builds an `api.UpscaleCompleteEvent` from these primitives and
	// publishes it to the SSE broker on topic `"upscale.complete"`.
	//
	// **Threading model**: invoked synchronously, one-at-a-time, on
	// the SINGLE long-lived publisher goroutine (`runPublisher`) as
	// it drains `jobCompleteChan`. Workers send via the BLOCKING
	// `fireJobComplete()` helper (buffered cap=2×workers, no drops)
	// so every `upscale.complete` event reaches this callback —
	// load-bearing for the iOS reverse-index path-promotion
	// machinery that keys on per-event `path`/`variantID`. A full
	// buffer briefly stalls the next worker send (correct
	// backpressure: delaying the next sox job is better than losing
	// an event). Same callback-side rules as `onStateChange` —
	// don't block forever, don't re-acquire `p.mu`, respect Stop()
	// ordering. `publisherWG` ensures every buffered event is
	// drained before Stop returns.
	jobCompleteMu sync.RWMutex
	onJobComplete func(path, variantID string, sampleRate, bitsPerSample int, durationSeconds float64, batchID uuid.UUID, completedAt time.Time)

	// onJobFailed fires once per job that errored (sox failure, fsync
	// failure, store write failure, per-job timeout, panic-recovery),
	// after finishJob has given its path back and counted it — the
	// same ordering as onJobComplete, for the same reason. The
	// Coordinator (v1.3 batch.go) consumes this to bump `failed_files`
	// on the `upscale_batches` row keyed by batchID. Pre-existing
	// `onStateChange` carries only counter snapshots — without
	// per-job attribution the Coordinator cannot tell which batch
	// owned a failure.
	//
	// Threading model mirrors `onJobComplete`: invoked on the SINGLE
	// long-lived publisher goroutine (`runPublisher`) as it drains
	// `jobFailedChan`. Workers send via the BLOCKING `fireJobFailed`
	// helper (buffered cap=2×workers, no drops) — failure events
	// are NOT coalesce-able (each carries a unique path / errMsg the
	// admin Jobs page needs). A full buffer briefly stalls the next
	// worker send (correct backpressure: delaying the next sox job
	// is better than losing a failure event). Same callback-side
	// rules as onJobComplete — don't block forever, don't re-acquire
	// p.mu, respect Stop() ordering.
	jobFailedMu sync.RWMutex
	onJobFailed func(path, variantID, errMsg string, durationSeconds float64, batchID uuid.UUID, failedAt time.Time)

	// onJobDropped fires once per job a worker took while the live gate of
	// its rendition kind was closed (SetOnJobDropped), after finishJob has
	// given its path back and counted it as dropped, the ordering the two
	// callbacks above keep. The Coordinator consumes it: a batch counts on
	// every job it enqueued calling back, and a dropped job has neither a
	// completion nor a failure to send, so without this event its batch sat
	// `running` forever. Threading mirrors onJobFailed: invoked on the single
	// publisher goroutine as it drains jobDroppedChan, fed by a blocking send
	// with the same 2×workers fidelity buffer. Guarded by its own mutex.
	jobDroppedMu sync.RWMutex
	onJobDropped func(path, variantID string, batchID uuid.UUID, droppedAt time.Time)

	// liveGate answers whether a job may still run when a worker takes it
	// (SetLiveGate). Nil reads as open. Guarded by its own mutex, like the
	// callbacks above: wired once after construction.
	liveGateMu sync.RWMutex
	liveGate   func(spec JobSpec) bool

	// runner executes one transcode job under the supplied context.
	// Defaults to Run in NewPool; tests inject a hang-until-ctx-
	// cancelled stub to drive the per-job timeout branch without a
	// real sox process. Same DI shape `manifest.Store.now` uses for
	// the clock. RunResult rather than (size, settings) so a DSD
	// rendition's measured gain reaches the variant row.
	runner func(ctx context.Context, spec JobSpec) (RunResult, error)

	// albumGainer decides the album-level boost of every DSD render this
	// pool runs (album_gain.go). processJob injects it into the spec when
	// the job STARTS, not at any enqueue site, so no path that builds a DSD
	// spec can leave it out, and widens the job's deadline by the album
	// survey it reports. Nil keeps the per-track guard. Guarded by its own
	// mutex, like the callbacks above: wired once after construction.
	albumGainerMu sync.RWMutex
	albumGainer   AlbumGainer

	// outputGuard is asked by every job this pool runs before it writes into
	// its variants directory (output_guard.go): processJob injects it into
	// the spec when the job STARTS, as it does albumGainer. Nil asks
	// nothing. Guarded by its own mutex: wired once after construction.
	outputGuardMu sync.RWMutex
	outputGuard   OutputGuard

	// diskRoom grants each job its room on the disks it writes to as a
	// worker starts it (disk_room.go). Nil asks nothing. batchLive answers
	// whether a job's batch still tracks it, the Coordinator's answer, and
	// is asked while the job waits there. Both guarded by one mutex of
	// their own: wired once after construction.
	diskRoomMu sync.RWMutex
	diskRoom   *DiskRoom
	batchLive  func(uuid.UUID) bool

	// sourceRescan asks for the directory of a source that changed after
	// its row was written to be read again (SetSourceRescan): a job whose
	// run refused its source (ErrSourceChanged) asks for it, and so does a
	// batch walk that passes over such a file. Nil when unwired: the file
	// then waits for the periodic scan. Guarded by its own mutex, like the
	// callbacks above: wired once after construction.
	sourceRescanMu sync.RWMutex
	sourceRescan   func(libraryRel string)

	// jobTimeout is the BASE per-job deadline; processJob widens it per
	// spec through jobTimeoutFor (a long DSD source needs more than the
	// fixed default) and applies the result via context.WithTimeout.
	// Defaults to defaultJobTimeout in NewPool; tests override
	// per-instance to drive the timeout branch in milliseconds without
	// racing other tests on a package-level var.
	jobTimeout time.Duration

	// fsyncFn flushes a freshly-written variant's file (and on POSIX
	// systems its parent directory) to stable storage before the
	// `UpsertVariant` DB row commits. Defaults to
	// `fsyncFileAndParent`; tests inject a stub to drive the
	// fsync-failure branch without touching the real filesystem.
	// Same DI shape `runner` uses for the sox subprocess.
	fsyncFn func(path string) error

	// outages reports the tools this pool's jobs could not run: once when a
	// tool's outage starts, once when a job proves it back
	// (tool_unavailable.go). The zero value is ready.
	outages toolOutages

	// outputs reports the output directories this pool's jobs could not
	// write, the same way (output_fault.go). The zero value is ready.
	outputs outputOutages

	// depths reports a sox that wrote a shallower FLAC than the job asked
	// for, once per asked depth (depth_mismatch.go). The zero value is ready.
	depths depthOutages

	// Coalescing publisher (CLAUDE.md: "Bounded SSE publisher
	// goroutine for transcode events"). Replaces the prior pattern
	// of spawning a fresh `go fire()` goroutine per state transition,
	// which was unbounded under burst (a 500-clip enqueue storm
	// fanned ≥3000 ephemeral goroutines if the broker briefly
	// stalled). One long-lived publisher consumes both channels and
	// invokes the wired callbacks synchronously, one at a time.
	//
	// `stateChangeChan` cap=1: state-change events are coalesce-able
	// (the wired callback always reads a fresh snapshot, so any
	// missed signal is equivalent to one that arrived). Workers
	// non-blocking-send via select+default — drops are correct.
	//
	// `jobCompleteChan` cap=2×workers: `upscale.complete` events
	// are NOT coalesce-able (each carries a unique path/variantID
	// the iOS reverse index needs). Workers blocking-send for
	// fidelity; a full buffer briefly stalls the next send, which
	// is the correct backpressure (delaying the next sox job is
	// better than losing an event the iOS path-promotion depends
	// on).
	//
	// Deadlock-avoidance reasoning (preserves the invariant the
	// pre-fix `go fire()` was protecting): the publisher is a
	// SEPARATE goroutine; workers never hold p.mu while sending;
	// the publisher invokes the broker callback synchronously but
	// the broker takes its OWN mutex, not p.mu — so the prior
	// re-entrancy hazard (callback → UpscaleStatsSnapshot → Stats →
	// p.mu) cannot deadlock the worker. Stop() ordering is load-
	// bearing — see Stop's docstring.
	stateChangeChan chan struct{}
	jobCompleteChan chan jobCompleteEvent
	// jobFailedChan carries per-job failure events to the publisher.
	// Same cap=2×workers fidelity buffer as jobCompleteChan; same
	// blocking-send semantics. Pre-PR-3 the failure path only fired
	// `stateChange` (counter snapshot, no per-job attribution); the
	// v1.3 Coordinator needs the path + errMsg + batchID to mark
	// the right `upscale_batches.failed_files` slot.
	jobFailedChan chan jobFailedEvent
	// jobDroppedChan carries per-job drop events to the publisher, with the
	// same cap=2×workers fidelity buffer and blocking send: each names the
	// batch the Coordinator must tell, and a lost one leaves that batch
	// `running` forever.
	jobDroppedChan chan jobDroppedEvent
	publisherWG    sync.WaitGroup
}

// poolJob is one transcode unit on the Pool's queue. Carries the
// JobSpec the worker will execute plus the dedup key so the
// completion path can drop the slot.
type poolJob struct {
	spec  JobSpec
	dedup string
	// claim identifies WHICH occupancy of `dedup` this job is. The
	// dedup key alone cannot: DropInflight can free the key while
	// this job still runs, a resubmission then claims the same key,
	// and this job's completion would otherwise release the NEWER
	// job's slot. Generations are monotonic and never reused, so a
	// release only fires when the claim is still the one it took.
	// Always >= 1, so the zero value of a missing map entry can
	// never be mistaken for a live claim.
	claim uint64
}

// jobCompleteEvent is the payload pushed onto Pool.jobCompleteChan
// by a worker that just successfully wrote a new variant row. The
// publisher consumes these and invokes the wired onJobComplete
// callback (which builds an api.UpscaleCompleteEvent and publishes
// it to the SSE broker on topic `"upscale.complete"`).
//
// Fields mirror the onJobComplete signature exactly so the publisher
// is a straight unwrap-and-call. `path` is byte-identical to the
// manifest's Track.path (what iOS keys on for its reverse index);
// don't reformat or normalise.
type jobCompleteEvent struct {
	path          string
	variantID     string
	sampleRate    int
	bitsPerSample int
	completedAt   time.Time
	// durationSeconds is the wall-clock cost of the successful sox
	// run (captured at processJob entry vs completion). Feeds the
	// Coordinator's rolling-throughput average; 0 on a graceful-
	// shutdown / closed-pool short-circuit where the job didn't
	// actually run. Per CodeRabbit high on PR #201: previously this
	// path passed 0 to `Coordinator.recordThroughput` and the
	// throughput window stayed empty even on a busy bridge.
	durationSeconds float64
	// batchID attributes this completion to one operator-initiated
	// batch (v1.3). Zero-value uuid.UUID for jobs submitted outside
	// the batch path — the Coordinator filters those out before
	// updating counters.
	batchID uuid.UUID
}

// jobFailedEvent is the per-batch failure-attribution payload. Fires
// once per job that failed sox / store-write / per-job timeout /
// panic-recovery. Mirrors jobCompleteEvent's batch-aware shape so
// the Coordinator can bump `failed_files` on the right row.
//
// `errMsg` is the redacted operator-facing reason (sox stderr, the
// store-write error string, or `"sox timed out after Ns"`). Multi-
// line tolerated; the Coordinator caps at ~4 KiB before writing to
// `upscale_batches.error`. `durationSeconds` feeds the rolling
// throughput average; non-zero for legitimate runs, ~0 for fast-
// fail paths (panic-recovery, closed-pool short-circuit).
type jobFailedEvent struct {
	path            string
	variantID       string
	errMsg          string
	durationSeconds float64
	failedAt        time.Time
	batchID         uuid.UUID
}

// jobDroppedEvent is the per-batch attribution of a job a worker took while
// the live gate of its kind was closed. It carries no duration: the job did
// not run, so it is no sample for the Coordinator's throughput window.
type jobDroppedEvent struct {
	path      string
	variantID string
	droppedAt time.Time
	batchID   uuid.UUID
}

// ErrQueueFull is returned by Enqueue when the pending-job channel
// is at capacity. HTTP callers map this to a 503 `queue_full`
// response so the iOS toast can say "Queue full — wait for current
// conversions to finish, then try again."
var ErrQueueFull = errors.New("transcode pool queue is full")

// dropBurstMsg is the one line a run of dropped jobs logs, with its count
// (internal/dropburst says when a run ends). A master switch-off is one line
// however many workers drop the queue; a kind switched off beside a kind
// left on can split into several lines, one per run between two jobs that
// ran.
const dropBurstMsg = "pool: dropped the jobs queued before their kind went off"

// ErrPoolClosed is returned when Enqueue is called after Stop.
// Production consumers shouldn't see this — `bridge serve` only
// stops the pool during graceful shutdown, when no new requests
// are accepted. Tests use it.
var ErrPoolClosed = errors.New("transcode pool is closed")

// ErrDuplicateInflight is returned by Enqueue when a job for the same
// (source, variantID) is already queued or running. The caller should treat
// it as "accepted, no new work" — the in-flight job produces the variant. It
// is distinct from nil so a batch Coordinator can drop the deduped path from
// its remaining/total counts (an in-flight job carries only the FIRST
// enqueuer's BatchID and never calls back into a later overlapping batch).
var ErrDuplicateInflight = errors.New("transcode pool: job already queued or running")

// NewPool constructs a Pool sized at `workers` parallel sox
// processes with a `queueCap`-bounded pending-job channel. Starts
// `workers` goroutines immediately; they live until Stop is
// called. `store` is the SQLite-backed manifest store the
// completion path writes the row into.
//
// The worker doesn't probe for sox per job. `bridge serve` builds the
// pool whether or not sox is there (#781) and keeps work away from it with
// the live upscale gate at every enqueue site, and again at take time
// (SetLiveGate): that gate reads the shared sox probe, so a job queued
// before its tool went is dropped once the probe sees it gone. One taken
// inside the probe's 30 s window reaches the runner without its tool and
// fails without a strike against its source (tool_unavailable.go). This
// said the caller had verified sox with PrecheckSox until 2026-09-28.
func NewPool(store *manifest.Store, workers, queueCap int) *Pool {
	if workers < 1 {
		workers = 1
	}
	if queueCap < 1 {
		queueCap = 1
	}
	stopCtx, stopCancel := context.WithCancel(context.Background())
	p := &Pool{
		store:        store,
		workers:      workers,
		optimizeJobs: make(chan poolJob, queueCap),
		upscaleJobs:  make(chan poolJob, queueCap),
		queueCap:     queueCap,
		inflight:     make(map[string]uint64),
		askedAgain:   make(map[uint64]struct{}),
		activeJobs:   make([]atomic.Pointer[ActiveJob], workers),
		stopCtx:      stopCtx,
		stopCancel:   stopCancel,
		runner:       Run,
		jobTimeout:   defaultJobTimeout,
		fsyncFn:      fsyncFileAndParent,
		// stateChange capacity 1 — coalesce. jobComplete capacity
		// 2×workers — fidelity buffer per the docstring on the
		// channel fields.
		stateChangeChan: make(chan struct{}, 1),
		jobCompleteChan: make(chan jobCompleteEvent, 2*workers),
		jobFailedChan:   make(chan jobFailedEvent, 2*workers),
		jobDroppedChan:  make(chan jobDroppedEvent, 2*workers),
	}
	p.drops = dropburst.New(&p.mu, logger, dropBurstMsg)
	for i := 0; i < workers; i++ {
		p.wg.Add(1)
		go p.workerLoop(i) // stable worker ID for the activeJobs slot
	}
	p.publisherWG.Add(1)
	go p.runPublisher()
	return p
}

// Enqueue submits a JobSpec to the worker pool. Non-blocking: if
// the queue is full, returns ErrQueueFull immediately. A duplicate
// (same source_path + variant_id) returns ErrDuplicateInflight
// without taking a slot; a job stops being one the moment it is
// counted (see finishJob). After Stop, returns ErrPoolClosed.
//
// **Race-safe vs Stop**: pre-fix, Stop() did `close(p.optimizeJobs)
// / close(p.upscaleJobs)` concurrently with an Enqueue holding
// `inflight[dedup]` but not yet at the channel send — sending on a
// closed channel panics
// (Gemini high + Qodo bug 1 + CodeRabbit echo on PR #109). Fix:
// the channel-send branch runs INSIDE `p.mu` and Stop() takes
// the same mutex before close. The mutex serialises the two
// operations cheaply (the send is non-blocking via the select +
// default, so the lock window stays in microseconds), and the
// re-checked `closed` flag inside the lock catches a Stop that
// won the race for the mutex but hadn't yet closed the channel.
func (p *Pool) Enqueue(spec JobSpec) error {
	if p.closed.Load() {
		return ErrPoolClosed
	}
	dedup := spec.SourceLibraryRel + "|" + spec.VariantID()
	// `defer` is intentionally NOT used here for unlock — pre-fix
	// (PR #136 first revision) the success path used
	// `defer p.mu.Unlock()` AND `defer fire()`. Go's LIFO defer
	// order made `fire()` run BEFORE the unlock, deadlocking when
	// the wired callback called UpscaleStatsSnapshot which takes
	// p.mu.Lock() inside Stats(). CodeRabbit + Gemini caught this
	// at critical severity. Since then fire() became fireStateChange()
	// — a non-blocking send to the async publisher goroutine, NOT a
	// synchronous callback — so the success branch below now sends the
	// signal UNDER the lock (before Unlock) to close the Enqueue-vs-Stop
	// shutdown race (see the inline note there). The publisher invokes
	// the wired broker callback on its own goroutine, so it still can't
	// cross-mutex couple with p.mu via the publish path.
	p.mu.Lock()
	if p.closed.Load() {
		p.mu.Unlock()
		return ErrPoolClosed
	}
	if claim, ok := p.inflight[dedup]; ok {
		p.askedAgain[claim] = struct{}{}
		p.mu.Unlock()
		return ErrDuplicateInflight // already queued or running
	}
	// Optimistic insert: claim the slot before trying the channel
	// send so two concurrent enqueues for the same job can't both
	// pass the dedup check. If the channel send fails, we roll
	// back below.
	p.claimSeq++
	claim := p.claimSeq
	p.inflight[dedup] = claim
	// Route per JobKind, demoted by JobSpec.Background. `JobKindOptimize`
	// and `JobKindPCMRender` → optimizeJobs (foreground); every other kind
	// (`JobKindUpscale` AND empty-Kind legacy default) → upscaleJobs
	// (background), as does ANY job flagged Background. Routing is pinned
	// by a pure helper so the test suite can assert the routing contract
	// without spinning a Pool.
	jobsChan := p.upscaleJobs
	if routesToForegroundLane(spec.Kind, spec.Background) {
		jobsChan = p.optimizeJobs
	}
	select {
	case jobsChan <- poolJob{spec: spec, dedup: dedup, claim: claim}:
		p.enqueuedCnt++
		p.drops.AcceptedLocked()
		// fireStateChange BEFORE the unlock. Stop() must hold p.mu to
		// close the jobs channels and only closes stateChangeChan
		// afterward (post wg.Wait), so this non-blocking send strictly
		// happens-before that close. Sending AFTER the unlock let a
		// preempted goroutine race Stop's close(stateChangeChan) and
		// panic on the closed channel (send-on-closed panics even inside
		// a select/default). Enqueue is the only fireStateChange caller
		// not bounded by wg.Wait — workers are. Safe under the lock: the
		// cap-1 select/default send can't park, and the async publisher
		// never re-enters p.mu (unlike the PR #136 synchronous callback).
		p.fireStateChange()
		p.mu.Unlock()
		return nil
	default:
		// Roll back the optimistic claim — couldn't fit the job after
		// all. Ownership-compared like releaseDedupLocked, even though p.mu
		// has been held continuously since the claim was taken so
		// nothing can have replaced it: the invariant that makes a bare
		// delete safe here is non-local, and comparing keeps the
		// rollback correct if the lock window is ever narrowed.
		if p.inflight[dedup] == claim {
			delete(p.inflight, dedup)
		}
		p.mu.Unlock()
		return ErrQueueFull
	}
}

// routesToForegroundLane is the pure routing decision used by Enqueue
// to pick the destination channel for a given JobKind. Pulled out as a
// static helper so the test suite can pin the routing contract without
// the rest of the Pool machinery, mirroring the friendlyErrorMessage /
// isRenderGap test-affordance convention used elsewhere in the project.
//
// **Contract**: `JobKindOptimize` and `JobKindPCMRender` route to the
// optimize/foreground channel, AND only when the job is not flagged
// background — both are what a phone is WAITING on (a CarPlay plug-in,
// a DAC that cannot take this DSD rate). Every other kind
// (`JobKindUpscale` AND the empty-Kind zero value) routes to
// upscale/background. The empty default exists because many legacy test
// fixtures + the pre-batch-feature `bridge upscale` CLI invoke
// `JobSpec{...}` without setting Kind explicitly.
//
// The `background` demotion exists for the auto-optimize sweeper: its
// jobs are `JobKindOptimize` (they must mint `optimized-*` variant
// IDs) but nobody is waiting on them, so putting them on the
// foreground lane would starve the on-demand CarPlay path they exist
// to serve. See the `JobSpec.Background` docstring.
func routesToForegroundLane(kind JobKind, background bool) bool {
	return (kind == JobKindOptimize || kind == JobKindPCMRender) && !background
}

// maxJobTimeout caps what jobTimeoutFor can widen a job to. Four hours
// covers an hour of DSD512 on the slowest host this ships to with margin;
// past it a job is a hung mount, not a long file.
const maxJobTimeout = 4 * time.Hour

// dstDecodeTimeoutFactor is the extra budget a DST-compressed DSDIFF gets:
// ffmpeg's dst decoder is arithmetic-coded and materially slower than the
// plain DSD unpackers.
const dstDecodeTimeoutFactor = 2

// jobTimeoutFor widens the pool's base deadline for a job whose source
// duration is known: max(base, min(maxJobTimeout, 2 × duration)), with the
// DST factor on top. The fixed default was sized for a PCM upscale; a
// long DSD512 on a 2-vCPU host runs for minutes (measured ~26× realtime
// on a fast Mac, so an hour is ~2–10 min there), and killing it at the
// default would fail every long DSD source forever.
//
// When the manifest carries no duration for a DSD source the duration is
// derived from its size: bytes × 8 / (nominal DSD rate × channels) — the
// NOMINAL rate (2 822 400 for DSD64), never the decoder's fs/8 figure,
// which would inflate the estimate 8× and every timeout with it. An
// unknown channel count assumes stereo. A non-DSD source with no duration
// keeps the base deadline exactly as before.
func jobTimeoutFor(base time.Duration, spec JobSpec) time.Duration {
	d := spec.SourceDurationSec
	if d <= 0 && spec.SourceIsDSD {
		d = dsdSizeDerivedDurationSec(spec.SourceSize, spec.SourceSampleRate, spec.SourceChannels)
	}
	if d <= 0 || math.IsNaN(d) || math.IsInf(d, 0) {
		return base
	}
	factor := 2.0
	if strings.EqualFold(strings.TrimSpace(spec.SourceCompression), "DST") {
		factor *= dstDecodeTimeoutFactor
	}
	want := time.Duration(math.Min(float64(maxJobTimeout), factor*d*float64(time.Second)))
	if want < base {
		return base
	}
	return want
}

// SetAlbumGainer wires (or, with nil, removes) the decider of the
// album-level boost for the DSD renders this pool runs. Race-safe; in
// practice set once during cmd/bridge wiring.
func (p *Pool) SetAlbumGainer(g AlbumGainer) {
	p.albumGainerMu.Lock()
	p.albumGainer = g
	p.albumGainerMu.Unlock()
}

// SetSourceRescan wires the request for a rescan of the directory holding a
// source that changed after its row was written, named by the path its row
// records: cmd/bridge passes its sourceRescanner's request, which queues
// without blocking. A job whose run refused its source (ErrSourceChanged)
// makes the request, and so does a batch walk that passes over such a file,
// so the next request for it finds the row current. Race-safe; nil removes
// it.
func (p *Pool) SetSourceRescan(fn func(libraryRel string)) {
	p.sourceRescanMu.Lock()
	p.sourceRescan = fn
	p.sourceRescanMu.Unlock()
}

// requestSourceRescan asks for a rescan of the directory holding the source
// its row records at libraryRel, when one is wired. It must not block: a
// worker calls it inside its job's claim, and a batch walk on the request
// that submitted the batch. Nil-safe on the pool too, for the Coordinator of
// a test that has none.
func (p *Pool) requestSourceRescan(libraryRel string) {
	if p == nil {
		return
	}
	p.sourceRescanMu.RLock()
	fn := p.sourceRescan
	p.sourceRescanMu.RUnlock()
	if fn != nil {
		fn(libraryRel)
	}
}

func (p *Pool) currentAlbumGainer() AlbumGainer {
	p.albumGainerMu.RLock()
	defer p.albumGainerMu.RUnlock()
	return p.albumGainer
}

// SetOutputGuard wires (or, with nil, removes) the guard every job this pool
// runs asks before it writes into its variants directory (output_guard.go).
// Race-safe; in practice set once during cmd/bridge wiring.
func (p *Pool) SetOutputGuard(g OutputGuard) {
	p.outputGuardMu.Lock()
	p.outputGuard = g
	p.outputGuardMu.Unlock()
}

func (p *Pool) currentOutputGuard() OutputGuard {
	p.outputGuardMu.RLock()
	defer p.outputGuardMu.RUnlock()
	return p.outputGuard
}

// SetDiskRoom wires (or, with nil, removes) what grants each job its room on
// the disks it writes to as a worker starts it (disk_room.go). Race-safe; in
// practice set once during cmd/bridge wiring.
func (p *Pool) SetDiskRoom(r *DiskRoom) {
	p.diskRoomMu.Lock()
	p.diskRoom = r
	p.diskRoomMu.Unlock()
}

// setBatchLive is how a Coordinator answers for its batches. Nil-safe on the
// pool, as the Coordinator's other uses of its pool are.
func (p *Pool) setBatchLive(live func(uuid.UUID) bool) {
	if p == nil {
		return
	}
	p.diskRoomMu.Lock()
	p.batchLive = live
	p.diskRoomMu.Unlock()
}

// recheckRoom has the jobs that wait for room ask again, for a batch that
// was cancelled while one of its own waited. Nil-safe on the pool too.
func (p *Pool) recheckRoom() {
	if p == nil {
		return
	}
	p.diskRoomMu.RLock()
	room := p.diskRoom
	p.diskRoomMu.RUnlock()
	room.Recheck()
}

// takeRoom asks for job's room. Where the jobs beside it hold it, it waits
// here until one of them ends; the pool's stop ends the wait, and so does
// the cancel of job's batch, unless somebody else asked for the job too.
// waited is whether it had to.
func (p *Pool) takeRoom(job poolJob) (release func(), waited bool, err error) {
	p.diskRoomMu.RLock()
	room, live := p.diskRoom, p.batchLive
	p.diskRoomMu.RUnlock()
	release, err = room.Take(p.stopCtx, job.spec, func() bool {
		waited = true // Take asks this of a job that has no room yet, and of no other
		return job.spec.BatchID == uuid.Nil || live == nil || live(job.spec.BatchID) || p.stillWanted(job)
	})
	return release, waited, err
}

// stillWanted reports whether somebody beside job's own batch counts on it.
// A no gives the claim back in the same section, so a request that comes
// after it is a job of its own and not a duplicate of one that never runs.
func (p *Pool) stillWanted(job poolJob) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.askedAgain[job.claim]; ok {
		return true
	}
	p.releaseDedupLocked(job.dedup, job.claim)
	return false
}

// refusedRoomEnd is the end of a job takeRoom answered with err: uncounted
// while the pool stops, nothing to tell where its batch was cancelled, and
// otherwise a failure in err's own words, which the host's outage report
// says once (output_fault.go) and which strikes no source.
func (p *Pool) refusedRoomEnd(spec JobSpec, err error) jobEnd {
	if p.closed.Load() {
		return jobEnd{}
	}
	if errors.Is(err, errNoLongerWanted) {
		return jobEnd{outcome: outcomeUnwanted}
	}
	msg := redactSoxErr(err.Error(), spec)
	if fault, ok := unwritableOutput(err); ok {
		p.outputs.fail(fault, spec.SourceLibraryRel, msg)
	}
	return failedEnd(msg)
}

// albumSurveyTimeout widens a job's deadline by the album survey its render
// will run, capped at twice maxJobTimeout: the survey decodes album-mates on
// top of the job's own file, and each of those decodes is still bounded by
// the budget it adds, so a hung mount is still caught.
func albumSurveyTimeout(timeout, survey time.Duration) time.Duration {
	if survey <= 0 {
		return timeout
	}
	return min(timeout+survey, 2*maxJobTimeout)
}

// notifyStateChangeFn returns the current onStateChange callback
// under the stateChangeMu read lock so a concurrent
// SetOnStateChange can swap it without racing. Returns nil when
// not wired — caller checks before invoking.
func (p *Pool) notifyStateChangeFn() func() {
	p.stateChangeMu.RLock()
	defer p.stateChangeMu.RUnlock()
	return p.onStateChange
}

// SetOnStateChange wires (or rewires) the callback fired after every
// observable state transition. nil disables notification (back-compat
// for tests / non-broker deployments). Called once during cmd/bridge
// wiring after the broker is up; subsequent calls are race-safe but
// in practice this is set-once.
func (p *Pool) SetOnStateChange(fn func()) {
	p.stateChangeMu.Lock()
	p.onStateChange = fn
	p.stateChangeMu.Unlock()
}

// notifyJobCompleteFn returns the current onJobComplete callback
// under the jobCompleteMu read lock so a concurrent SetOnJobComplete
// can swap it without racing. Returns nil when not wired — caller
// checks before invoking. Mirrors notifyStateChangeFn.
//
// PR 3 (v1.3) extended the signature with `batchID` so the publisher
// can attribute the completion to the right `upscale_batches` row.
// Pre-batch callers (legacy `POST /v1/upscale`, `bridge upscale`
// CLI) leave the field at zero-value uuid.UUID; the Coordinator
// filters those out before updating counters.
func (p *Pool) notifyJobCompleteFn() func(string, string, int, int, float64, uuid.UUID, time.Time) {
	p.jobCompleteMu.RLock()
	defer p.jobCompleteMu.RUnlock()
	return p.onJobComplete
}

// SetOnJobComplete wires (or rewires) the per-job completion callback
// (see Pool.onJobComplete docstring for ordering invariants). nil
// disables notification. Set-once at cmd/bridge wiring time; race-
// safe vs concurrent calls.
//
// PR 3 (v1.3) extended the signature with `batchID`. Existing
// consumers in cmd/bridge/main.go pass it through to the
// Coordinator's job-complete handler; pre-v1.3 callers that don't
// care about batch attribution can ignore the new parameter.
func (p *Pool) SetOnJobComplete(fn func(path, variantID string, sampleRate, bitsPerSample int, durationSeconds float64, batchID uuid.UUID, completedAt time.Time)) {
	p.jobCompleteMu.Lock()
	p.onJobComplete = fn
	p.jobCompleteMu.Unlock()
}

// notifyJobFailedFn mirrors notifyJobCompleteFn for the failure side.
// Returns nil when no callback is wired.
func (p *Pool) notifyJobFailedFn() func(string, string, string, float64, uuid.UUID, time.Time) {
	p.jobFailedMu.RLock()
	defer p.jobFailedMu.RUnlock()
	return p.onJobFailed
}

// SetOnJobFailed wires the per-job failure callback. nil disables.
// See Pool.onJobFailed docstring for threading invariants. Set-once
// at cmd/bridge wiring time alongside SetOnJobComplete.
func (p *Pool) SetOnJobFailed(fn func(path, variantID, errMsg string, durationSeconds float64, batchID uuid.UUID, failedAt time.Time)) {
	p.jobFailedMu.Lock()
	p.onJobFailed = fn
	p.jobFailedMu.Unlock()
}

// SetOnJobDropped wires the callback for a job a worker took while the live
// gate of its kind was closed (see Pool.onJobDropped for ordering and
// threading). nil disables. Set-once at cmd/bridge wiring time alongside
// SetOnJobFailed.
func (p *Pool) SetOnJobDropped(fn func(path, variantID string, batchID uuid.UUID, droppedAt time.Time)) {
	p.jobDroppedMu.Lock()
	p.onJobDropped = fn
	p.jobDroppedMu.Unlock()
}

// notifyJobDroppedFn mirrors notifyJobFailedFn. Returns nil when no callback
// is wired.
func (p *Pool) notifyJobDroppedFn() func(string, string, uuid.UUID, time.Time) {
	p.jobDroppedMu.RLock()
	defer p.jobDroppedMu.RUnlock()
	return p.onJobDropped
}

// SetLiveGate wires the predicate a worker asks when it takes a job: may
// this job still run. serve passes renditionGates.admits, the live gate of
// the rendition family the job renders, read from the same closures
// POST /v1/upscale reads per kind. nil reads as open. The predicate is
// called on a worker, never under p.mu, once per job, and must not call back
// into the pool. Race-safe; in practice set once during cmd/bridge wiring.
func (p *Pool) SetLiveGate(gate func(spec JobSpec) bool) {
	p.liveGateMu.Lock()
	p.liveGate = gate
	p.liveGateMu.Unlock()
}

// gateOpen asks the live gate whether a job taken now may run. No gate reads
// as open.
func (p *Pool) gateOpen(spec JobSpec) bool {
	p.liveGateMu.RLock()
	gate := p.liveGate
	p.liveGateMu.RUnlock()
	return gate == nil || gate(spec)
}

// Stop signals the workers to drain the queue and exit. Blocks
// until every in-flight conversion completes (either through
// success, failure, or sox-process kill on the cancelled
// context) AND the publisher has drained its remaining buffered
// events. The Pool can't be reused after Stop.
//
// Idempotent: calling Stop twice is safe (the underlying CancelFunc
// is itself idempotent).
//
// **Shutdown ordering is load-bearing** — the sequence below
// prevents BOTH "send on closed channel" panics AND publisher
// deadlocks:
//
//  1. close(p.optimizeJobs) + close(p.upscaleJobs) under p.mu so any
//     in-flight Enqueue completes its channel send (or its dedup-
//     rollback) before either close() lands. See Enqueue's docstring
//     for the full race trace. Both channels share the same p.mu so
//     ordering between them inside the lock is irrelevant.
//  2. stopCancel() so any sox subprocess waiting on the per-job
//     context dies promptly.
//  3. p.wg.Wait() — block until every worker goroutine has
//     returned. After this point, no worker can send to
//     stateChangeChan or any of the three event channels.
//  4. close() the publisher's four channels — safe ONLY because step 3
//     guaranteed no more sends are possible.
//  5. p.publisherWG.Wait() — let the publisher drain its remaining
//     buffered events (especially `upscale.complete` events the
//     iOS path-promotion path depends on), observe every channel
//     closed, and return.
//
// The publisher does NOT exit on stopCtx.Done() — workers blocking-
// send to jobCompleteChan, and an early publisher exit would
// deadlock the worker on a buffer-full send.
func (p *Pool) Stop() {
	if p.closed.Swap(true) {
		return
	}
	p.mu.Lock()
	close(p.optimizeJobs)
	close(p.upscaleJobs)
	p.mu.Unlock()
	p.stopCancel()
	p.wg.Wait()
	// Workers are guaranteed exited; safe to close publisher inputs.
	close(p.stateChangeChan)
	close(p.jobCompleteChan)
	close(p.jobFailedChan)
	close(p.jobDroppedChan)
	p.publisherWG.Wait()
}

// fireStateChange enqueues a state-change signal for the publisher.
// Non-blocking: the channel is capacity 1, and a full buffer means a
// signal is already pending — dropping the new one is correct because
// the wired callback always reads a fresh snapshot.
//
// Safe to call from any goroutine including under p.mu (the send is
// non-blocking, so it can't park while holding the lock — preserves
// the "no callbacks under p.mu" invariant the prior `go fire()`
// pattern was protecting).
//
// Returns false only when the buffer was full and the signal was
// dropped. Useful for tests that want to assert coalescing
// behaviour; production callers ignore the return.
func (p *Pool) fireStateChange() bool {
	select {
	case p.stateChangeChan <- struct{}{}:
		return true
	default:
		return false
	}
}

// fireJobComplete enqueues a per-job completion event for the
// publisher. Blocking send — `upscale.complete` events are NOT
// coalesce-able (each carries a unique path/variantID the iOS
// reverse index needs); a full buffer briefly stalls the next
// send, which is the correct backpressure (delaying the next
// sox job is better than losing an event).
//
// MUST NOT be called under p.mu — a buffer-full stall while
// holding p.mu would block any Stats() / Enqueue() that needs
// the lock, which in turn could deadlock the broker callback if
// it fans out via UpscaleStatsSnapshot. The one caller is
// announce, which processJob's tail runs after finishJob has
// released p.mu.
func (p *Pool) fireJobComplete(evt jobCompleteEvent) {
	p.jobCompleteChan <- evt
}

// fireJobFailed mirrors fireJobComplete for the failure side. Same
// blocking-send fidelity contract — failure events carry unique
// path / errMsg / batchID that the Coordinator needs to mark the
// right `upscale_batches.failed_files` slot AND surface the error
// reason to the admin Jobs page.
//
// MUST NOT be called under p.mu (same reasoning as fireJobComplete).
// Reached only through announce, after finishJob has given the job's
// path back and counted it. Until that tail existed, the fsync and
// store exits sent this before the release while this docblock said
// "after releaseDedup".
func (p *Pool) fireJobFailed(evt jobFailedEvent) {
	p.jobFailedChan <- evt
}

// fireJobDropped mirrors fireJobFailed for a dropped job: the same blocking
// send, for the same fidelity (each event names the batch to tell). MUST NOT
// be called under p.mu; reached only through announce, after finishJob has
// given the job's path back and counted it.
func (p *Pool) fireJobDropped(evt jobDroppedEvent) {
	p.jobDroppedChan <- evt
}

// fireJobFailedFor builds + emits a jobFailedEvent for job with errMsg,
// stamping failedAt ONCE and deriving the duration from that single
// clock read (timestamp/duration parity — Gemini r4 F28). The sox /
// fsync / store / panic-recovery exits each decide only the errMsg;
// announce builds and sends the event once for all of them.
func (p *Pool) fireJobFailedFor(job poolJob, errMsg string, startedAt time.Time) {
	failedAt := time.Now().UTC()
	p.fireJobFailed(jobFailedEvent{
		path:            job.spec.SourceLibraryRel,
		variantID:       job.spec.VariantID(),
		errMsg:          errMsg,
		durationSeconds: failedAt.Sub(startedAt).Seconds(),
		failedAt:        failedAt,
		batchID:         job.spec.BatchID,
	})
}

// runPublisher is the single long-lived goroutine that consumes
// stateChangeChan and the three per-job event channels (complete,
// failed, dropped) and invokes the wired callbacks synchronously.
// Replaces the prior pattern of one ephemeral goroutine per state
// transition (unbounded under burst).
//
// Exits ONLY when every input channel is closed AND drained — NOT
// on stopCtx.Done(). Workers blocking-send to jobCompleteChan; if
// the publisher exited on stopCtx cancellation while a worker was
// mid-send, the worker would hang forever and p.wg.Wait() in Stop
// would deadlock. Stop() closes the channels AFTER waiting for
// workers, which is the correct synchronization point.
//
// Per-iteration channel-nil pattern: when one channel is observed
// closed (`ok == false`), it's nil'd out in the local copy so
// subsequent select iterations can't hot-spin on the always-ready
// closed-channel case. Once every channel is nil, the for-loop
// guard exits.
func (p *Pool) runPublisher() {
	defer p.publisherWG.Done()
	stateCh := (<-chan struct{})(p.stateChangeChan)
	jobCh := (<-chan jobCompleteEvent)(p.jobCompleteChan)
	failCh := (<-chan jobFailedEvent)(p.jobFailedChan)
	dropCh := (<-chan jobDroppedEvent)(p.jobDroppedChan)
	for stateCh != nil || jobCh != nil || failCh != nil || dropCh != nil {
		select {
		case _, ok := <-stateCh:
			if !ok {
				stateCh = nil
				continue
			}
			if fn := p.notifyStateChangeFn(); fn != nil {
				fn()
			}
		case evt, ok := <-jobCh:
			if !ok {
				jobCh = nil
				continue
			}
			if fn := p.notifyJobCompleteFn(); fn != nil {
				fn(evt.path, evt.variantID, evt.sampleRate, evt.bitsPerSample, evt.durationSeconds, evt.batchID, evt.completedAt)
			}
		case evt, ok := <-failCh:
			if !ok {
				failCh = nil
				continue
			}
			if fn := p.notifyJobFailedFn(); fn != nil {
				fn(evt.path, evt.variantID, evt.errMsg, evt.durationSeconds, evt.batchID, evt.failedAt)
			}
		case evt, ok := <-dropCh:
			if !ok {
				dropCh = nil
				continue
			}
			if fn := p.notifyJobDroppedFn(); fn != nil {
				fn(evt.path, evt.variantID, evt.batchID, evt.droppedAt)
			}
		}
	}
}

// Stats returns a snapshot of pool counters for /v1/health
// observability or tests. Numbers are monotonic per process
// lifetime; restarting bridge serve resets them.
type PoolStats struct {
	Workers  int
	QueueCap int
	QueueLen int
	Inflight int
	Enqueued uint64
	Done     uint64
	Failed   uint64
	Dropped  uint64
}

// ActiveJob is the immutable snapshot of the job a worker is currently
// running, stored in Pool.activeJobs[workerID]. Built once at job start
// and never mutated (a future phase field would allocate + Store a fresh
// one), so concurrent ActiveWorkers() reads are torn-state-free without a
// lock. Carries StartedAtUnixMs (not a ticking elapsed) so the worker
// grid's wire shape stays stable while a job runs — the client ticks the
// elapsed display locally.
type ActiveJob struct {
	SourceRel        string  // SourceLibraryRel — the display path
	SourceSampleRate int     // Hz, 0 if unknown
	SourceBits       int     // bit depth, 0 if unknown
	SourceIsDSD      bool    // a DSF / DSDIFF source: the grid says "DSD64 → 176.4/24"
	TargetSampleRate int     // Hz
	TargetBits       int     // 16/24/32
	Quality          Quality // resampler quality (very-high / high / medium)
	Kind             JobKind // upscale / optimize / pcm
	StartedAtUnixMs  int64
}

// ActiveJobView is the per-worker value snapshot ActiveWorkers returns —
// one entry per worker slot, Busy=false for idle workers. Plain value
// type safe to hand to the admin / SSE layer.
type ActiveJobView struct {
	WorkerID         int    `json:"workerId"`
	Busy             bool   `json:"busy"`
	SourceRel        string `json:"sourceRel,omitempty"`
	SourceSampleRate int    `json:"sourceSampleRate,omitempty"`
	SourceBits       int    `json:"sourceBits,omitempty"`
	SourceIsDSD      bool   `json:"sourceIsDSD,omitempty"`
	TargetSampleRate int    `json:"targetSampleRate,omitempty"`
	TargetBits       int    `json:"targetBits,omitempty"`
	Quality          string `json:"quality,omitempty"`
	Kind             string `json:"kind,omitempty"`
	StartedAtUnixMs  int64  `json:"startedAtUnixMs,omitempty"`
}

// ActiveWorkers returns one snapshot per worker slot (WorkerID 0..N-1),
// Busy=false for idle workers. Lock-free: each slot is an atomic.Pointer
// read; the *ActiveJob behind it is immutable. Order is stable (slot
// index), so the SSE worker grid renders deterministically.
func (p *Pool) ActiveWorkers() []ActiveJobView {
	out := make([]ActiveJobView, len(p.activeJobs))
	for i := range p.activeJobs {
		v := ActiveJobView{WorkerID: i}
		if aj := p.activeJobs[i].Load(); aj != nil {
			v.Busy = true
			v.SourceRel = aj.SourceRel
			v.SourceSampleRate = aj.SourceSampleRate
			v.SourceBits = aj.SourceBits
			v.SourceIsDSD = aj.SourceIsDSD
			v.TargetSampleRate = aj.TargetSampleRate
			v.TargetBits = aj.TargetBits
			v.Quality = string(aj.Quality)
			v.Kind = string(aj.Kind)
			v.StartedAtUnixMs = aj.StartedAtUnixMs
		}
		out[i] = v
	}
	return out
}

// DropInflight removes entries from the dedup `inflight` map whose
// source_path satisfies the supplied predicate. Returns the count
// dropped.
//
// Used by the variant-delete handler (DELETE /v1/upscale/variants)
// and the integrity watcher to make sure a re-submission of an
// upscale request for a deleted path doesn't no-op against the
// stale dedup slot — without dropping the entry, a follow-up
// Enqueue would silently coalesce against an in-flight worker
// that's about to write a sidecar the caller intends to delete.
//
// Does NOT cancel in-flight workers — there is no per-job
// cancellation primitive (workers run under the pool's stopCtx
// only). The unlink race is the caller's problem; the caller
// removes the sidecar file BEFORE the worker can write it, and if
// a worker beats the unlink the next `--gc` reverse pass / the
// integrity watcher reaps the orphan within ≤1 h. Document the
// race shape at the call site, not here.
//
// Because it frees keys belonging to jobs that are still RUNNING,
// this is precisely why releaseDedupLocked is ownership-checked. A dropped
// job later completes and asks to release a key that a resubmission
// may already have re-claimed; the generation comparison turns that
// into a no-op. Without it the dropped job released the NEW job's
// claim and a third enqueue passed the dedup check — see releaseDedupLocked
// for the full sequence.
//
// Note the concurrency this method deliberately CREATES (job B running
// while job A holds the same spec) is safe on the filesystem: each job's
// sox temp path carries a per-job token (see sidecarTmpTokenHexLen), so
// two workers on one (source, variant) cannot unlink or publish each
// other's in-progress output.
//
// Lock discipline: `p.mu` held only for the iteration window.
// Predicate is called synchronously under the lock; predicate
// authors keep predicates allocation-light (no DB calls, no map
// lookups on shared state). Caller proceeds to any I/O / SSE
// publishes AFTER this method returns, not under p.mu.
//
// Map key parsing: keys are `source_path + "|" + variant_id` per
// the Enqueue contract. Splits on the FIRST `|` via
// strings.IndexByte (no SplitN allocation per iteration) and
// passes only the source_path segment to the predicate. The
// `|` byte is reserved (paths never contain it in practice, and
// the manifest scanner rejects upserts with malformed paths at
// the boundary); a defensive missing-pipe entry is left untouched
// rather than logged — it's never legitimately present.
func (p *Pool) DropInflight(matches func(sourcePath string) bool) int {
	if matches == nil {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	dropped := 0
	for key := range p.inflight {
		pipe := strings.IndexByte(key, '|')
		if pipe < 0 {
			continue
		}
		if matches(key[:pipe]) {
			delete(p.inflight, key)
			dropped++
		}
	}
	return dropped
}

// Stats returns the current snapshot. Safe to call concurrently
// with Enqueue / worker activity.
//
// **QueueLen AND QueueCap are both COMBINED across the two priority
// channels** so the ratio `QueueLen / QueueCap` stays bounded by 1.0
// for monitoring tools that compute a fill-percentage. Pre-fix the
// snapshot reported a per-channel QueueCap alongside a combined
// QueueLen, which produced ratios >100% whenever both channels were
// partially full — caught by Gemini medium on PR #281.
//
// **Per-channel back-pressure is still enforced** at Enqueue time:
// each channel independently has `p.queueCap` slots, and each
// independently triggers `ErrQueueFull` when full. The doubling
// here is presentational — it gives consumers a single combined
// capacity number to divide against the combined depth.
//
// If a future surface needs per-channel split (e.g. an admin
// "optimize queue depth" indicator), extend PoolStats with sibling
// fields rather than retargeting either of the existing combined
// values — back-compat consumers depend on QueueLen + QueueCap
// staying ratio-coherent.
//
// The in-flight count and the counters are read in one critical section,
// the lock finishJob moves a job from one to the other under. So an
// observer can act on what it reads: Done, Failed or Dropped having moved
// means that job has also left Inflight, and a re-enqueue of its path is
// accepted. The console relies on exactly that (notifyUpscaleProgress in
// app.js): it refreshes when Done+Failed advances, and bypasses its
// refresh throttle only when that same frame shows nothing in flight or
// queued, so a frame counting a job that still read as in flight could
// throttle away the batch's final refresh. A drop moves neither, and makes
// no rendition to refresh for. No wire or console DTO carries Dropped; the
// drop-burst line and a batch's own row are how an operator learns of one.
func (p *Pool) Stats() PoolStats {
	p.mu.Lock()
	defer p.mu.Unlock()
	return PoolStats{
		Workers:  p.workers,
		QueueCap: 2 * p.queueCap,
		QueueLen: len(p.optimizeJobs) + len(p.upscaleJobs),
		Inflight: len(p.inflight),
		Enqueued: p.enqueuedCnt,
		Done:     p.doneCnt,
		Failed:   p.failedCnt,
		Dropped:  p.droppedCnt,
	}
}

// workerLoop is the body of each pool worker goroutine. Pulls
// jobs off the two-channel priority queue and dispatches each
// through processJob.
//
// **Bias-select pattern** (PR-pending): Phase 1 polls the optimize
// channel with `select { ... default: }` to drain any pending
// foreground/CarPlay backlog FIRST and `continue` back to the top
// of the loop if anything was there. Phase 2 fires only when
// optimize was empty at the moment of the Phase 1 poll, and fairly
// selects across whichever channels are still active.
//
// **Anti-starvation is partial, NOT strict** — caught by Gemini
// medium on PR #281. Under a SUSTAINED stream of optimize jobs
// (one always pending at the moment of each Phase 1 poll), the
// worker will continuously hit the `continue` after the Phase 1
// case and never reach Phase 2 — upscale CAN starve in that regime.
// Phase 2's fair select only buys progress for the upscale channel
// during the BRIEF windows when the optimize channel happens to
// drain to empty between worker iterations.
//
// For the CarPlay-Optimize use case this is acceptable: optimize
// jobs are user-driven (one iOS tap per request, single-track at
// a time), so a sustained-stream regime that fully starves upscale
// is not a real scenario. If a future workload (e.g. an automated
// CarPlay-prep batch from an iOS device) does produce sustained
// optimize streams, the next iteration is a weighted scheduler
// (e.g. "every Nth iteration, force a Phase 2 path") rather than
// trying to fix this within the current bias-select shape.
//
// **Channel-nil pattern** for clean shutdown: when Stop() closes a
// channel, the local copy (optCh or upsCh) is set to nil. A nil
// channel's `select` case blocks forever — Go-idiomatic — so the
// surviving channel's case stays live and the loop exits cleanly
// once both are nil. Mirrors the same pattern `runPublisher` uses
// for stateChangeChan / jobCompleteChan / jobFailedChan.
//
// The pool's stopCtx is plumbed into RunSox via
// exec.CommandContext, so a Stop() while a sox is in flight
// SIGKILLs the process and the worker exits the loop cleanly.
func (p *Pool) workerLoop(workerID int) {
	defer p.wg.Done()
	optCh := (<-chan poolJob)(p.optimizeJobs)
	upsCh := (<-chan poolJob)(p.upscaleJobs)
	for optCh != nil || upsCh != nil {
		// Phase 1: bias toward optimize if its channel is active.
		// `select` with a `default` arm is non-blocking — if no
		// optimize job is pending, fall through to Phase 2.
		if optCh != nil {
			select {
			case job, ok := <-optCh:
				if !ok {
					optCh = nil
					continue
				}
				p.processJob(workerID, job)
				continue
			default:
			}
		}
		// Phase 2: fair select across active channels. Reaches here
		// only when Phase 1's non-blocking poll found the optimize
		// channel empty (or already nil'd after close). If both
		// channels are active and both have jobs at this point,
		// Go's runtime picks pseudo-randomly — that gives upscale
		// a chance to make progress during the windows when
		// optimize happens to drain. See the docstring for the
		// honest sustained-stream caveat.
		select {
		case job, ok := <-optCh:
			if !ok {
				optCh = nil
				continue
			}
			p.processJob(workerID, job)
		case job, ok := <-upsCh:
			if !ok {
				upsCh = nil
				continue
			}
			p.processJob(workerID, job)
		}
	}
}

// variantFailureWriteTimeout bounds the debounce bookkeeping writes.
//
// Long enough to clear SQLite's own busy_timeout(5000) plus the wait for
// manifest.Store.mu, short enough that a wedged writer can't hold a worker
// past shutdown.
const variantFailureWriteTimeout = 8 * time.Second

// variantFailureWriteCtx derives the context for a debounce bookkeeping write.
//
// WithoutCancel is deliberate: the write must survive the job context that was
// JUST cancelled (a per-job timeout, or Stop() during shutdown) — recording
// "this failed" is precisely what those cases produce, and inheriting their
// cancellation would drop the fact on the floor.
//
// But WithoutCancel ALONE is unbounded, and both store methods take
// `Store.mu` before touching SQLite, which `busy_timeout` does not govern.
// `Pool.Stop` waits on every worker, so a worker parked on that mutex behind a
// long batch write would hold shutdown open with no ceiling. The timeout is
// that ceiling: worst case the bookkeeping is lost and the source earns its
// strike on the next attempt — the failure mode this whole mechanism already
// tolerates.
func variantFailureWriteCtx(jobCtx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(jobCtx), variantFailureWriteTimeout)
}

// jobOutcome is the counter finishJob adds a job to. outcomeUncounted is a
// job the pool was shutting down under, or never started: its path must
// still be given back, but it is neither a success nor a failure of the
// source, so it moves no counter and announces nothing. outcomeDropped is a
// job a worker took while the live gate of its kind was closed: it did not
// run either, so it is neither done nor failed, but it is counted on its own
// and announced as dropped, because its batch is still waiting on it.
// outcomeUnwanted is a job whose batch was cancelled while it waited for
// room on its disk: it did not run, no counter has a place for it, and its
// batch counts no more.
type jobOutcome int

const (
	outcomeUncounted jobOutcome = iota
	outcomeDone
	outcomeFailed
	outcomeDropped
	outcomeUnwanted
)

// jobEnd is what one exit of processJob decided, applied by its deferred
// tail once that exit's own bookkeeping has landed: the counter the job
// joins, and what announce sends for it. The zero value is uncounted.
type jobEnd struct {
	outcome jobOutcome
	// errMsg is the jobFailed event's operator-facing reason
	// (outcomeFailed only).
	errMsg string
	// complete is the upscale.complete event (outcomeDone only).
	complete jobCompleteEvent
}

// failedEnd is a counted failure carrying its operator-facing reason.
func failedEnd(errMsg string) jobEnd {
	return jobEnd{outcome: outcomeFailed, errMsg: errMsg}
}

// processJob runs one job to completion (or per-job timeout). Lives
// in its own method so `defer cancel()` on the per-job timeout
// context releases at the end of THIS job rather than accumulating
// until workerLoop exits — running for the lifetime of the worker
// would leak a pending timer per processed job.
//
// Every way out ends in the ONE deferred tail, a panic included:
// finishJob gives the job's path back and counts it in a single p.mu
// critical section, then announce sends its event and the state
// change. Each exit records its outcome in `end` where it learns it,
// does its own bookkeeping (the strike and its WARN, the orphan
// sidecar's removal, the variant row) and returns; the tail applies
// the outcome once that bookkeeping has landed. So a count, or an
// event, means the job is over: its path is free and its bookkeeping
// is done. The exits used to carry their own tails, every one of them
// counted before it released, and the fsync and store exits announced
// before it too; the analysis pool had the same order until #987. One
// exit point is what stops the next path added here from choosing its
// own order again.
//
// Shutdown gating uses `p.closed.Load()`, NOT `p.stopCtx.Err()`.
// Stop() flips `p.closed` BEFORE it cancels `p.stopCtx`, so during
// the gap between those two operations a worker that pulled a
// buffered job sees `stopCtx.Err() == nil` even though Stop has
// been called — the suppression check would falsely classify the
// graceful-shutdown error as a real failure (CodeRabbit on PR #162).
// Reading the atomic flag instead closes the window. The flag is
// monotonic (false→true, never reverses). It is read where each exit
// decides its outcome and never after the release: a failure the pool
// was stopping under is neither counted nor announced (graceful-
// shutdown noise), and a job that was counted is always announced.
// The success exit reads it not at all — its row has committed, so it
// counts and announces even during shutdown, and Stop drains the event.
//
// The live gate is asked right after the stop check, with the job's own
// spec, before anything runs or shows on the worker grid, and once more of a
// job that had to wait for its room: a job whose gate is closed at either is
// dropped (outcomeDropped). The tail gives its
// claim back and announces it as dropped, so a batch can drain and the
// next request or sweep for the pair is accepted. A drop is decided while
// the pool is not stopping, so it counts and announces even if Stop lands
// before the tail, as the success exit does.
//
// The room on its disks is asked for next, and held until the job has ended,
// a panic included; the tail runs after it was given back. A wait there
// shows on no worker and is no part of the job's time or of its deadline.
func (p *Pool) processJob(workerID int, job poolJob) {
	// `startedAt` feeds durationSeconds on every failure / completion
	// path so the Coordinator's rolling-throughput average sees the
	// wall-clock cost of each job regardless of which exit path is
	// taken. Captured once before any I/O so panic-recovery has a
	// meaningful value too.
	startedAt := time.Now().UTC()

	var end jobEnd
	decided := false
	defer func() {
		// Panic safety: a panic in p.runner (sox subprocess plumbing) or
		// p.store.UpsertVariant (SQLite write) would otherwise (a) leak
		// the (source, variant) dedup slot for the lifetime of the
		// process — effectively blacklisting that variant from re-
		// scheduling until restart — AND (b) crash the worker goroutine,
		// reducing pool capacity until restart. The recover contains the
		// panic to this single job, which is counted and announced as a
		// failure like any other terminal path (CodeRabbit + Gemini +
		// Greptile concurring on PR #183), with the recovered value in
		// errMsg so the admin Jobs page shows the root cause instead of a
		// generic string (Gemini r4). The worker stays alive to handle the
		// next job. A panic after an exit has already decided still counts
		// the job once: `end` holds one outcome, where the old per-exit
		// tails had counted before the panic and the recover counted again.
		if r := recover(); r != nil {
			// Redacted like sox's stderr: a panic value can quote any path
			// the job had in hand, and this message reaches the batch row
			// the app reads (GET /v1/upscale/batches) as well as the log.
			panicMsg := redactSoxErr(fmt.Sprint(r), job.spec)
			logger.Error("pool: recovered panic in job",
				"path", job.spec.SourceLibraryRel,
				"variantID", job.spec.VariantID(),
				"panic", panicMsg)
			if !p.closed.Load() {
				end = failedEnd("panic recovered in worker: " + panicMsg)
			}
		}
		p.finishJob(workerID, job, end.outcome, decided)
		p.announce(job, end, startedAt)
	}()

	// Cooperative stop check before spending CPU on a sox
	// invocation we'll just kill.
	if p.closed.Load() {
		return
	}
	if !p.gateOpen(job.spec) {
		end = jobEnd{outcome: outcomeDropped}
		return
	}

	release, waited, err := p.takeRoom(job)
	startedAt = time.Now().UTC()
	if err != nil {
		end = p.refusedRoomEnd(job.spec, err)
		return
	}
	defer release()
	// The wait for room can be long, and the gate may have closed in it.
	if waited && !p.gateOpen(job.spec) {
		end = jobEnd{outcome: outcomeDropped}
		return
	}
	p.drops.Ran()
	decided = true

	// Publish this worker's active job for the live grid — AFTER the
	// stop check so an immediately-abandoned job never flashes as active.
	// Immutable after Store; finishJob clears it BEFORE announce fires the
	// state change, so the published snapshot shows the worker idle, not
	// stale-active.
	p.activeJobs[workerID].Store(&ActiveJob{
		SourceRel:        job.spec.SourceLibraryRel,
		SourceSampleRate: job.spec.SourceSampleRate,
		SourceBits:       job.spec.SourceBits,
		SourceIsDSD:      job.spec.SourceIsDSD,
		TargetSampleRate: job.spec.TargetSampleRate,
		TargetBits:       job.spec.TargetBits,
		Quality:          job.spec.Quality,
		Kind:             job.spec.Kind,
		StartedAtUnixMs:  startedAt.UnixMilli(),
	})

	// The album-level gain rides the RUN, not the enqueue: whichever path
	// built this DSD spec, the render decides its boost with the album.
	spec := job.spec
	if spec.SourceIsDSD && spec.AlbumGain == nil {
		spec.AlbumGain = p.currentAlbumGainer()
	}
	// So does the guard on the variants directory, whichever path built the
	// spec (output_guard.go).
	if spec.OutputGuard == nil {
		spec.OutputGuard = p.currentOutputGuard()
	}
	timeout := jobTimeoutFor(p.jobTimeout, spec)
	if spec.SourceIsDSD && spec.AlbumGain != nil {
		timeout = albumSurveyTimeout(timeout, spec.AlbumGain.SurveyBudget(p.stopCtx, spec))
	}
	jobCtx, cancel := context.WithTimeout(p.stopCtx, timeout)
	defer cancel()

	// `settings` comes back FROM the run rather than being rebuilt here: it
	// records the decoder the run actually used (sox direct vs the ffmpeg
	// pipe), which a second `SoxArgs()` call cannot know. Same reason
	// SoxArgs hands back its temp path instead of letting callers re-derive
	// one that can drift.
	res, err := p.runner(jobCtx, spec)
	size, settings := res.SizeBytes, res.Settings
	// A published file is labelled from the depth its STREAMINFO names
	// (RunResult.BitsPerSample). A runner that did not read a file reports
	// 0, and the row keeps the job's target.
	bits := job.spec.TargetBits
	if res.BitsPerSample > 0 {
		bits = res.BitsPerSample
	}
	if err != nil {
		// Drop cancellation noise — Stop() during graceful shutdown
		// shouldn't count a failure or announce one.
		if p.closed.Load() {
			return
		}
		if errors.Is(jobCtx.Err(), context.DeadlineExceeded) {
			// Logged distinctly so operators can tell a hung-sox kill from
			// an internal sox failure.
			end = failedEnd("sox timed out after " + timeout.String())
			// Redacted: on the ffmpeg routes the error carries ffmpeg's
			// stderr, which names the input by its absolute path.
			logger.Warn("pool: sox timed out",
				"path", job.spec.SourceLibraryRel,
				"timeout", timeout,
				"err", redactSoxErr(err.Error(), job.spec))
			return
		}
		// The REDACTED message, for the log line as for the row and the
		// SSE frame. sox's stderr quotes the absolute source path and,
		// for a DSD render, the scratch directory — the raw err carried
		// both into the journal while `path` beside it already names the
		// file in the library-relative form the privacy page promises.
		// Redacted once: the (up to 4 KiB) passes are paid only here, the
		// timeout exit above never needs them.
		msg := redactSoxErr(err.Error(), job.spec)
		end = failedEnd(msg)
		// A tool this host lacks is a fact about the HOST: the job failed,
		// and is counted and announced like any other failure, but it
		// reached no verdict on its file, so it strikes nothing. Striking
		// here suppressed every file queued behind a missing sox for 30
		// days, past the install that fixed it (tool_unavailable.go). The
		// outage is reported once, not per job.
		if tool, ok := unavailableTool(err); ok {
			p.outages.fail(tool, job.spec.SourceLibraryRel, msg)
			return
		}
		// A directory this host will not let the job write (the sidecar's
		// under the variants directory, or the render scratch) is a fact
		// about the HOST too: counted and announced, no strike, one report
		// per outage. Striking here suppressed every file rendered into a
		// root-owned album folder, or onto a read-only variants volume, for
		// 30 days past the fix (output_fault.go).
		if fault, ok := unwritableOutput(err); ok {
			p.outputs.fail(fault, job.spec.SourceLibraryRel, msg)
			return
		}
		// A finished FLAC shallower than the job asked for is the host's
		// sox, not the file: sox 14.4.2 refuses 32-bit FLAC on every input,
		// exits 0, and writes a shallower stream. Counted and announced, no
		// strike, one report per asked depth (depth_mismatch.go). A wrong
		// rate stays on the strike path below: sox writes ordinary rates,
		// so that mismatch is the pipeline, not a host-wide encode refusal.
		if mismatch, ok := depthMismatch(err); ok {
			p.depths.fail(mismatch.wrote, mismatch.asked, job.spec.SourceLibraryRel, msg)
			return
		}
		// A source that changed after its row was written, found by Run
		// before it rendered or before it published (source_version.go), is
		// a fact about the file's VERSION: the job failed, and is counted and
		// announced like any other failure (a batch must hear it to drain),
		// but it reached no verdict on the file, so it strikes nothing.
		// Three strikes would suppress a good file for 30 days, keyed on a
		// version its row does not even record yet. It asks for a rescan of
		// the directory instead, inside the claim like every exit's
		// bookkeeping, so the next request finds the row current.
		if errors.Is(err, ErrSourceChanged) {
			p.requestSourceRescan(job.spec.SourceLibraryRel)
			logger.Info("pool: source changed on disk since its scan",
				"path", job.spec.SourceLibraryRel, "err", msg)
			return
		}
		// An album-mate this render's boost needs could not be measured, for
		// a reason that is not a fact about its file (albumgain, backlog
		// B215). The render publishes no album figure without it, and it is
		// no verdict on THIS file, so it strikes nothing: three strikes would
		// suppress a good file for 30 days over its album-mate's full scratch
		// volume. It is counted and announced like any other failure, and the
		// next sweep or request renders it again. A mate's host fault (a tool
		// this host lacks, an output it refuses) took the exits above, as
		// the render's own would.
		if errors.Is(err, ErrAlbumMateUnmeasured) {
			logger.Info("pool: the render waits for an album-mate's peak",
				"path", job.spec.SourceLibraryRel, "err", msg)
			return
		}
		logger.Warn("pool: sox failed",
			"path", job.spec.SourceLibraryRel,
			"err", msg)
		// One strike against this file version. Only HERE: shutdown is
		// excluded by the closed check above, the timeout exit is
		// excluded because a deadline says as much about a hung mount as
		// about the source, and a missing tool, an output directory this
		// host refuses, a FLAC bit depth its sox cannot encode and a
		// changed source by the exits just above.
		// A failed job writes no variant row, so without
		// this the candidate queries re-select the same doomed source on
		// every sweep, forever. Suppression needs `variantFailureThreshold`
		// CONSECUTIVE strikes on the same (size, mtime), so a transient
		// fault costs a bounded retry rather than sidelining a good file.
		//
		// Best-effort: a bookkeeping write must never turn into a second
		// failure. Uses context.WithoutCancel so a job ctx already
		// cancelled underneath us still records the fact. Written before
		// the tail gives the path back, so a retry can never succeed, clear
		// the strikes, and then have this stale strike land after it.
		bookCtx, bookCancel := variantFailureWriteCtx(jobCtx)
		rerr := p.store.RecordVariantFailure(bookCtx,
			job.spec.SourceLibraryRel, job.spec.SourceSize, job.spec.SourceMTimeNS)
		bookCancel()
		if rerr != nil {
			logger.Warn("pool: record variant failure",
				"path", job.spec.SourceLibraryRel, "err", rerr)
		}
		return
	}
	// The run's chain started every tool it needed and saw them through, so
	// any outage of those tools is over. Here rather than after the commit:
	// a fsync or store failure below says nothing about the tools. A
	// published depth ends only the outage of that depth: a 16-bit file
	// does not prove this host can encode 32-bit FLAC.
	p.outages.proven(settings)
	p.depths.proven(bits)

	sidecarPath := job.spec.SidecarPath()

	// Durability: flush the freshly-renamed sidecar (and its parent
	// directory entry on POSIX) BEFORE committing the
	// `track_variants` row that points at it. Without this barrier,
	// a power-loss between the DB commit and the kernel's flush of
	// the rename would leave iOS clients pointed at a non-durable
	// file. Recovery from the inverse ordering (fsync-then-commit)
	// is clean: a crash post-fsync but pre-commit means the next
	// manifest scan re-transcodes — wasted work, but no torn state.
	//
	// On fsync failure the orphan sidecar is removed, best-effort, so a
	// retry hits a clean slate — and removed BEFORE the tail gives the
	// path back: a retry admitted any earlier could rename its fresh
	// output into place first and have this remove delete it. Same
	// shutdown gate as the UpsertVariant exit.
	if err := p.fsyncFn(sidecarPath); err != nil {
		if p.closed.Load() {
			return
		}
		// The error names the sidecar by its absolute path, under the
		// variants directory. Redacted before it reaches the batch row the
		// app reads (GET /v1/upscale/batches), the SSE frame and the log.
		fsyncMsg := redactSoxErr(err.Error(), job.spec)
		end = failedEnd("fsync sidecar: " + fsyncMsg)
		logger.Error("pool: fsync sidecar", "path", job.spec.SourceLibraryRel, "err", fsyncMsg)
		_ = os.Remove(sidecarPath)
		return
	}
	// The sidecar is in place and durable, so the places this job wrote
	// (its sidecar's directory, and a DSD render's scratch) are writable
	// again: any output outage they end is over. After the fsync, since a
	// volume failing its writes can still take a rename; before the
	// store, whose failure says nothing about them.
	p.outputs.proven(func() []outputWrite { return writtenBy(job.spec, sidecarPath, settings) })

	// Capture the completion instant ONCE so the DB row's CreatedAt
	// and the SSE event's CompletedAt point to the same wall-clock
	// moment. Without this, the row uses CreatedAtNow() (a separate
	// time.Now().UnixNano() call) and the event used a third call —
	// for a fast SQLite commit those values agree to the millisecond,
	// but iOS-side log correlation expects equality (Gemini MEDIUM
	// on PR #187).
	//
	// Captured AFTER fsync (not before) so `completedAt` and the
	// resulting `durationSeconds` include the fsync wall-clock time.
	// Pre-fix the timestamp captured before fsync excluded that
	// window — misleading on slow disks where fsync is a meaningful
	// share of per-job latency. Gemini MEDIUM on PR #251.
	completedAt := time.Now().UTC()
	row := manifest.VariantRow{
		SourcePath:    job.spec.SourceLibraryRel,
		VariantID:     job.spec.VariantID(),
		SidecarPath:   sidecarPath,
		Format:        "flac",
		SampleRate:    job.spec.TargetSampleRate,
		BitsPerSample: bits,
		SizeBytes:     size,
		SourceMTimeNS: job.spec.SourceMTimeNS,
		SourceSize:    job.spec.SourceSize,
		SoxSettings:   settings,
		// The DSD-rendition gain facts (nil for every PCM job): what
		// the manifest serves as `appliedGainDB`, and the column the
		// admin reads back. Written here, beside the settings blob that
		// carries the same numbers, so the two can never disagree.
		AppliedGainDB: res.AppliedGainDB,
		TruePeakDBTP:  res.TruePeakDBTP,
		// ...and the peak's profile, which records it for the album-level
		// gain in the same transaction (manifest dsd_peaks).
		PeakProfile: res.PeakProfile,
		CreatedAt:   completedAt.UnixNano(),
	}
	// Use jobCtx, NOT p.stopCtx — the per-job timeout
	// (defaultJobTimeout = 10 min) bounds the DB write the
	// same way it bounds the sox process. p.stopCtx only
	// fires at shutdown, so a SQLite write that hangs
	// (extremely rare but possible under deep contention)
	// would otherwise pin a worker indefinitely. CodeRabbit
	// Major on PR #216.
	// A success means the previous strikes (if any) described a transient
	// condition, so the counter resets — it measures CONSECUTIVE failures.
	// Before the upsert deliberately: the variant is on disk either way, and
	// a stale strike record is the thing that could wrongly suppress later.
	clearCtx, clearCancel := variantFailureWriteCtx(jobCtx)
	cerr := p.store.ClearVariantFailure(clearCtx, job.spec.SourceLibraryRel)
	clearCancel()
	if cerr != nil {
		logger.Warn("pool: clear variant failure",
			"path", job.spec.SourceLibraryRel, "err", cerr)
	}
	if err := p.store.UpsertVariant(jobCtx, row); err != nil {
		// Suppress the failure count + logging + event during graceful
		// shutdown — `jobCtx` is derived from `p.stopCtx`, so `Stop()`
		// cancels in-flight DB writes mid-flight. Without the gate, every
		// worker that was holding a write at shutdown emits a noisy
		// "store variant: context canceled" line + fires a failure event
		// to the Coordinator, which then marks the owning batch as having
		// a failed file even though the bridge is just shutting down.
		// Mirror of the `p.closed.Load()` gate around the runner failure
		// earlier in this function. Gemini Medium on PR #217.
		if p.closed.Load() {
			return
		}
		// Surface store-side failures to the Coordinator too — the admin
		// Jobs page distinguishes them from sox failures via the errMsg
		// prefix.
		storeMsg := redactSoxErr(err.Error(), job.spec)
		end = failedEnd("store variant: " + storeMsg)
		logger.Error("pool: store variant", "path", job.spec.SourceLibraryRel, "err", storeMsg)
		// Best-effort: remove the orphan sidecar so a retry from a clean
		// slate succeeds — before the release, for the fsync exit's reason.
		_ = os.Remove(row.SidecarPath)
		return
	}
	dur := time.Since(startedAt).Seconds()
	metrics.UpscaleDurationHist.Observe(dur)
	metrics.UpscaleDurationWindow.Observe(dur)
	// The completion event goes out from the tail: AFTER UpsertVariant
	// commits, and after finishJob has given the path back and counted
	// the job. Path field is the raw `job.spec.SourceLibraryRel` —
	// byte-identical to the manifest's `Track.path`, which is what iOS
	// keys on for its reverse index. Reformatting / normalising here
	// would break the iOS-side constant-time path lookup.
	end = jobEnd{outcome: outcomeDone, complete: jobCompleteEvent{
		path:            job.spec.SourceLibraryRel,
		variantID:       job.spec.VariantID(),
		sampleRate:      job.spec.TargetSampleRate,
		bitsPerSample:   bits,
		completedAt:     completedAt,
		durationSeconds: completedAt.Sub(startedAt).Seconds(),
		batchID:         job.spec.BatchID,
	}}
}

// announce sends what a finished job has to say: its upscale.complete or
// jobFailed event, then the state change. processJob's tail calls it after
// finishJob, outside p.mu — both event sends BLOCK on a full buffer, which
// is correct backpressure and must never happen under the lock — so every
// event describes a job whose path is already free and whose count has
// already moved, and the state change publishes a snapshot showing both.
// An uncounted job announces nothing: that is what keeps a graceful
// shutdown quiet. A dropped job announces that it was dropped, so the batch
// that enqueued it stops waiting on it.
func (p *Pool) announce(job poolJob, end jobEnd, startedAt time.Time) {
	switch end.outcome {
	case outcomeDone:
		p.fireJobComplete(end.complete)
	case outcomeFailed:
		p.fireJobFailedFor(job, end.errMsg, startedAt)
	case outcomeDropped:
		p.fireJobDropped(jobDroppedEvent{
			path:      job.spec.SourceLibraryRel,
			variantID: job.spec.VariantID(),
			droppedAt: time.Now().UTC(),
			batchID:   job.spec.BatchID,
		})
	case outcomeUnwanted:
		// Its batch has ended: the state change below says all there is.
	default:
		return
	}
	// Non-blocking: the publisher invokes the broker callback on its own
	// goroutine, so a slow snapshot query never stalls this worker
	// (Gemini high-severity review on PR #136).
	p.fireStateChange()
}

// redactSoxErr strips absolute filesystem paths and tempfile names
// from sox stderr before the error string lands in
// `upscale_batches.error` (read by the admin Jobs page) and the
// SSE event payload. The bridge privacy contract bans surfacing
// absolute library paths; the library-relative path is already
// carried on the event's `path` field, so the error message only
// needs the sox-internal reason (codec mismatch, header
// corruption, etc.).
//
// Two redaction passes:
//
//  1. If `spec.SourceAbsPath` is set AND it contains
//     `spec.SourceLibraryRel` as a suffix (the normal case in
//     production: absolute path = `<root>/<libraryRel>`), every
//     occurrence of the absolute path in sox stderr is replaced
//     by the library-relative form. This covers the most common
//     sox failure shape: `sox FAIL formats: can't open input file
//     '/Users/alice/Music/…': Not a directory`.
//
//  2. Output sidecar path scrubbing — sox stderr can carry the
//     `<sidecar>.tmp` output path too. Strip everything up to
//     and including the OutputDir prefix so only the sidecar
//     basename remains.
//
// `exit status N: ` / `sox FAIL ` / `sox WARN ` / `sox: ` leading
// prefixes are also trimmed so the admin Jobs page surfaces the
// actual reason.
//
// Cap at 4 KiB — runaway sox stderr (e.g. corrupt MP4 dumping
// hex into stderr) shouldn't bloat the upscale_batches row.
func redactSoxErr(s string, spec JobSpec) string {
	// Pass 1: scrub absolute source path → library-relative form.
	if spec.SourceAbsPath != "" {
		s = strings.ReplaceAll(s, spec.SourceAbsPath, spec.SourceLibraryRel)
	}
	// Pass 2: scrub OutputDir prefix from sidecar paths. We strip
	// the directory prefix only. What is left mirrors the source's
	// library-relative path (the sidecar layout has mirrored the library
	// since #241; this comment called the name an opaque hash until
	// 2026-09-27), which is the form the privacy page allows in an error
	// line.
	//
	// TrimRight first: sox's real path comes from SidecarPath(), which
	// builds with filepath.Join and therefore Cleans, so an OutputDir
	// configured WITH a trailing separator (`/mnt/ssd/variants/`) built
	// the search string `/mnt/ssd/variants//` and matched nothing —
	// leaking the absolute host path into upscale_batches.error (which
	// the admin Jobs page renders) and the SSE payload. Reachable
	// through both config routes: resolvePaths doesn't Clean
	// Upscale.VariantsDir, and the admin hot-patch only checks
	// TrimSpace + IsAbs, which a trailing slash passes.
	//
	// BOTH separator forms stay. Do not "simplify" this by running the
	// stderr string through filepath.ToSlash: sox stderr is arbitrary
	// subprocess output, so rewriting every backslash would corrupt
	// legitimate content AND break Pass 1's SourceAbsPath match on
	// Windows, where that path is backslashed.
	if outDir := strings.TrimRight(spec.OutputDir, `/\`); outDir != "" {
		s = strings.ReplaceAll(s, outDir+"/", "")
		s = strings.ReplaceAll(s, outDir+`\`, "")
	}
	// Pass 2b: the DSD render's Stage A scratch — the third absolute-path
	// family, added with the renditions (PR #863) and missed by the two
	// passes above. `upscale.tempDir` (or the OS temp dir when it is empty)
	// is an absolute HOST path that lands in sox's argv as Stage A's output
	// and Stage B/C's input, so a failing stage names it in stderr and a
	// mkdir failure names it in the PathError. The scratch basename is an
	// opaque token, so the prefix goes and the name stays. A PCM job names
	// the same directory as sox --temp.
	scratch := strings.TrimRight(renderScratchDir(spec.TempDir), `/\`)
	s = strings.ReplaceAll(s, scratch+"/", "")
	s = strings.ReplaceAll(s, scratch+`\`, "")
	// Pass 2c: the bare directories, each a placeholder rather than a hole
	// in the sentence. A mkdir failure names the scratch directory or the
	// configured tempDir bare, and a root-level source's sidecar sits
	// directly in the variants directory, so a failed parent-directory
	// fsync names that directory with no separator after it for Pass 2 to
	// match (CodeRabbit on #1055). Longest first, so a directory is consumed
	// before a shorter one can match inside it: the scratch sits below
	// tempDir, and the variants directory and tempDir can nest either way
	// or share a string prefix (`/srv/v` and `/srv/v-tmp`).
	type bareDir struct{ dir, placeholder string }
	bare := []bareDir{
		{scratch, "<render-scratch>"},
		{strings.TrimRight(spec.TempDir, `/\`), "<tempDir>"},
		{strings.TrimRight(spec.OutputDir, `/\`), "<variantsDir>"},
	}
	slices.SortStableFunc(bare, func(a, b bareDir) int { return len(b.dir) - len(a.dir) })
	for _, b := range bare {
		if b.dir != "" {
			s = strings.ReplaceAll(s, b.dir, b.placeholder)
		}
	}
	// Pass 3: drop leading prefixes the sox runner / exec wrapper
	// adds.
	for _, prefix := range []string{"sox FAIL ", "sox WARN ", "sox: ", "exit status "} {
		if strings.HasPrefix(s, prefix) {
			s = strings.TrimPrefix(s, prefix)
			break
		}
	}
	const maxErrBytes = 4096
	if len(s) > maxErrBytes {
		// Trim at most a partial trailing rune after the cut — NOT
		// "until the whole string validates": sox stderr can carry
		// interior binary garbage, and a validate-the-world loop would
		// discard everything after the first bad byte (plus rescan
		// O(N²)). Interior invalid bytes are left as-is (JSON encodes
		// them as U+FFFD). Gemini HIGH on PR #375; keep in lockstep
		// with tailscale.trimErr's twin.
		s = fsutil.TrimPartialTrailingRune(s[:maxErrBytes])
		s += "…(truncated)"
	}
	return s
}

// finishJob is the last thing that happens to every job, however it went:
// it clears worker `workerID`'s active-job slot, then gives back the job's
// (source, variant) claim and adds the job to its outcome counter in ONE
// critical section, under the p.mu that Enqueue's dedup check and Stats
// both take.
//
// One step, because each half answers a question somebody acts on, and
// splitting them opens a window whichever order they run in. Counting
// first is what this pool used to do: a snapshot showed the job both in
// flight and finished, so the console's final frame for a batch could
// read "not settled" and throttle away the refresh it exists to force, and
// a retry sent on the count met ErrDuplicateInflight, which the batch
// Coordinator answers by dropping the path from the batch it is building.
// Releasing first leaves a snapshot between the two steps that shows the
// job nowhere. The analysis pool closes the same window the same way
// (#987).
//
// The release is ownership-checked (releaseDedupLocked) and the count is
// not: a job DropInflight took out of the in-flight set still finished,
// and still counts.
//
// Clearing the slot before announce fires the state change is
// load-bearing: a bare `defer Store(nil)` registered ahead of processJob's
// tail would (LIFO) run AFTER it and publish a snapshot still showing the
// just-finished worker as active until the next tick. Store(nil) on an
// already-nil slot (the cooperative-stop path runs before the slot is set)
// is a harmless no-op.
//
// A drop's own bookkeeping comes first, in a section of its own
// (p.drops.Drop), so the drop that ends a run of drops has written the
// run's line before it is counted (dropburst.Tracker says why the two
// sections stay apart). A job that never reached a decision (shutdown, a
// panic before the gate, no room on its disk) leaves the undecided count
// here, in the counting section, and so ends a run it was the last undecided
// job of.
func (p *Pool) finishJob(workerID int, job poolJob, outcome jobOutcome, decided bool) {
	p.activeJobs[workerID].Store(nil)
	if outcome == outcomeDropped {
		p.drops.Drop()
		decided = true
	}
	var endedRun uint64
	p.mu.Lock()
	p.releaseDedupLocked(job.dedup, job.claim)
	delete(p.askedAgain, job.claim)
	if !decided {
		endedRun = p.drops.PassedOverLocked()
	}
	switch outcome {
	case outcomeDone:
		p.doneCnt++
	case outcomeFailed:
		p.failedCnt++
	case outcomeDropped:
		p.droppedCnt++
	}
	p.mu.Unlock()
	p.drops.Write(endedRun)
	// The Prometheus mirror of the same count, decided by the same outcome.
	// Outside the lock: a scrape reads it on its own schedule and has no
	// in-flight figure to agree with.
	switch outcome {
	case outcomeDone:
		metrics.UpscaleJobsCompletedTotal.WithLabelValues("success").Inc()
	case outcomeFailed:
		metrics.UpscaleJobsCompletedTotal.WithLabelValues("failure").Inc()
	}
}

// releaseDedupLocked drops the (source, variant) slot from the inflight
// set so a future Enqueue for the same pair can land. The caller holds
// p.mu: finishJob calls it on every job's way out, in the critical
// section that also counts the job.
//
// OWNERSHIP-CHECKED, and that check is the whole point. A job does not
// necessarily still own the key it was enqueued under: DropInflight
// (the variant-delete handler and the integrity watcher) frees keys for
// jobs that are still RUNNING, by design, so that a resubmission is not
// silently coalesced against a worker about to write a sidecar the
// caller means to delete.
//
// With an unconditional delete that produced a real corruption path:
//
//	A enqueued, worker starts A       inflight{k}
//	DropInflight(k)                   inflight{}
//	B enqueued, worker starts B       inflight{k}
//	A finishes -> delete(k)           inflight{}   <- released B's claim
//	C enqueued: dedup check passes    two workers on the same (source, variant)
//
// Comparing the generation makes a stale release a no-op: a missing key
// reads 0, a re-claimed key reads a higher number, and neither equals
// the caller's claim.
//
// **What this check does and does not buy.** It used to be the only thing
// standing between that sequence and a corrupted variant, because B and C
// would then share one deterministic `SidecarPath() + ".tmp"` — RunSox
// opens every job by `os.Remove`-ing its temp to clear crash debris, so
// the later starter unlinked the earlier's in-progress output and the
// earlier renamed the later's partial file into place. That is no longer
// true: the temp path carries a per-job token (see sidecarTmpTokenHexLen),
// so concurrent workers on one (source, variant) write to distinct files
// and the loser's rename simply overwrites the winner's finished sidecar
// with an equally complete one. The ownership check still earns its keep —
// it keeps the dedup map honest, so `C` is refused rather than admitted and
// the pool doesn't burn a worker slot re-rendering work already in flight.
// **Don't drop it on the grounds that the corruption it named is fixed.**
func (p *Pool) releaseDedupLocked(key string, claim uint64) {
	if p.inflight[key] == claim {
		delete(p.inflight, key)
	}
}
