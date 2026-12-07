package alsapcm

import (
	"cmp"
	"context"
	"errors"
	"github.com/acoseac/1-bit-bridge/internal/logging"
	"github.com/acoseac/1-bit-bridge/internal/player/format"
	"log/slog"
	"runtime"
	"runtime/debug"
	"sync"
	"time"
)

// ReleaseMode controls the native sink's outgoing hardware prefix.
type ReleaseMode int

const (
	// Immediate discards all queued content and interrupts a graceful release.
	Immediate ReleaseMode = iota
	// TrackChange retains only the accepted hardware prefix and a bounded tail.
	TrackChange
)

// ErrReleaseUnconfirmed means cleanup still owns the device, or failed. Never
// open a successor on this answer; Done is the actual cleanup completion fence.
// A refused PCM open whose own close failed carries it too (open, B601).
var ErrReleaseUnconfirmed = errors.New("native release unconfirmed")

// ErrActivationFenced identifies an activation stopped by the sink's own fence.
var ErrActivationFenced = errors.New("native activation fenced")

// ErrPanicked is in every error a panic the native sink recovered answers.
var ErrPanicked = errors.New("a panic was recovered")

const nativeReleaseBudget = 2 * time.Second

const nativeEndAfterReply = 100 * time.Millisecond
const nativeCloseMargin = 500 * time.Millisecond
const nativeLedgerMax = 1024

// MaxDSDPrefill bounds the DSD silence a hardware run starts with
// (DSDConfig.Prefill): the most a reviewed DAC profile may give
// (dacprofile.MaxTimingMs), so a profile's resync delay never fails an open
// at run time (B728 B7: the Chord Hugo 2's is 700 ms, past the 500 ms this
// bound was). The silence is written a period at a time from the writer's
// scratch, so a longer one costs time and no memory.
const MaxDSDPrefill = 5 * time.Second

// DSDConfig is an explicit provisional native transport and lifecycle policy.
// Check re-reads the harness's descriptor and control snapshot after open and
// at activation/reopen. It never writes mixer controls.
type DSDConfig struct {
	// Kind selects native DSD (also the zero default) or explicit DoP.
	Kind                      format.Kind
	Endpoint                  Endpoint
	Format                    format.ALSAFormat
	BitRate                   int
	Pause                     PauseMode
	Tail, Prefill, BufferTime time.Duration
	RingBytes, LedgerLimit    int
	Check                     func(NodeInfo) error
	// Locate resolves the binding afresh before a released pause reopens.
	Locate func(context.Context) (Endpoint, error)
	// Log is where a panic recovered on the sink's goroutines is logged;
	// nil is the player's component.
	Log *slog.Logger
}

// DSDPosition counts logical bits per channel, excluding all silence/padding.
type DSDPosition struct {
	Submitted, Written, Played int64
	Paused, Released           bool
	// Releasing is a paused sink's release begun, its node closing or closed,
	// until a reopen (B1174).
	Releasing bool
	Reopens   int // nodes opened again after a release (B1174)
}
type nativeOccurrence struct {
	id  uint64
	end int64
}
type nativeRequest struct {
	ctx        context.Context
	gen        uint64
	resume     bool
	pauseEpoch uint64
	op         string
	// reply is the writer's one answer, what it is beside its error
	// (nativeAnswer), buffered so the writer never waits on its caller.
	reply chan nativeAnswer
}

// DSDSink owns native data separately from the unchanged PCM sink. Its writer
// alone owns the device, including cleanup that outlives a caller's deadline.
type DSDSink struct {
	life              context.Context
	pauseEpoch        uint64
	waitIdle          bool
	releaseDeadline   time.Time
	releaseExpired    chan struct{}
	mu                sync.Mutex
	producer          sync.Mutex
	cfg               DSDConfig
	seams             nativeSeams
	devCfg            Config
	params            Params
	dev               *Device // writer-owned after open
	ring              ring
	run               run // writer-owned
	word              int
	carry             [2][4]byte
	carryBits         int
	inflight          int64
	submitted, played int64
	ledger            [nativeLedgerMax]nativeOccurrence
	ledgerN           int
	active            bool
	paused            bool
	pauseApplied      bool
	released          bool
	expiring          bool // Releasing
	revoked           bool
	withheld          bool // Withhold
	committed         bool
	finishing         bool
	releasing         bool
	generation        uint64
	reopens           int
	pauseAt           time.Time
	mode              ReleaseMode
	releaseCtx        context.Context
	releaseCancel     context.CancelFunc
	waitCancel        context.CancelFunc
	activation        *nativeRequest
	err               error
	cleanupErr        error
	changed           chan struct{}
	kick              chan struct{}
	done              chan struct{}
	scratch           []byte
	dopScratch        []byte
	dopPhase          byte
}
type nativeSeams struct {
	open func(Endpoint, Config) (*Device, error)
	now  func() time.Time
	at   func(time.Time) (<-chan time.Time, func())
	// unhanded is where openDSDSink reports to the opening worker's recover
	// the failed close of a node it did not hand over (openNativeBounded);
	// delivered, nil but in a test, runs on that worker once its reply has
	// handed the sink over, and openEnded once its recover has run, as it
	// ends.
	unhanded             *error
	delivered, openEnded func()
	// lifeEnded, nil but in a test, runs on the goroutine that revokes the
	// sink once its life, the open's context, has ended, just before the
	// revocation: a test parks it there, as a scheduler can leave it (B765).
	lifeEnded func()
	// meeting, nil but in a test, runs on a command's goroutine as it begins
	// to wait for a release's outcome (releaseOutcome): a test passes the
	// release's budget once the command waits, never before, or ends the life
	// while it waits.
	meeting func()
	// revoking, nil but in a test, runs on a command's goroutine as its own
	// context's end is about to revoke the sink (Activate's, a request's
	// wait), before that revocation reads whether a release had begun: a test
	// begins one there, as a scheduler can (B728 B9 PR 1 round 4).
	revoking func()
	// overBudget, nil but in a test, runs in a request's wait once the
	// release's deadline has passed and the life was read running, before the
	// answer is read from the record: a test ends the life there.
	overBudget func()
	// pauseLocking, nil but in a test, runs on a Pause's goroutine once its
	// first read of its own context found it running, just before it takes
	// the sink's lock: a test holds that lock and ends the context there, as
	// the writer or another command holding the lock can make Pause wait
	// (B728 B9 PR 1 round 6).
	pauseLocking      func()
	awaiting          func()
	arm               func() awaitArm
	recorded          func()
	ending            func()
	watching, watched func()
}

// awaitArm is an arm of a request's wait (await), for a test that fixes
// which one answers it (nativeSeams.arm).
type awaitArm int

const (
	// armAny is the wait's select over every arm, production's.
	armAny awaitArm = iota
	// armReply is the writer's reply.
	armReply
	// armContext is the end of the request's own context.
	armContext
	// armDone is the writer's end.
	armDone
	// armDeadline is the release's shared deadline passing.
	armDeadline
)

// armOnly is a request's wait's channels with every arm but a nil, so never
// ready: the arm a test fixed (nativeSeams.arm); armAny leaves them all.
func armOnly[T any](a awaitArm, reply <-chan T, cancelled, done, expired <-chan struct{}) (<-chan T, <-chan struct{}, <-chan struct{}, <-chan struct{}) {
	if a == armAny {
		return reply, cancelled, done, expired
	}
	if a != armReply {
		reply = nil
	}
	if a != armContext {
		cancelled = nil
	}
	if a != armDone {
		done = nil
	}
	if a != armDeadline {
		expired = nil
	}
	return reply, cancelled, done, expired
}

// OpenDSDSink opens an inert native sink. Activate is mandatory. A cancelled
// opener error exposes Completion() <-chan struct{} and CompletionResult() error;
// that fence covers the worker's open, admission and cleanup. Callers must not
// open a successor or inspect final controls while that worker is outstanding.
func OpenDSDSink(ctx context.Context, c DSDConfig) (*DSDSink, error) {
	return openNativeBounded(ctx, c, nativeSeams{open: openNativeDevice, now: time.Now})
}
func (c DSDConfig) validate() (DSDConfig, error) {
	if c.Kind == format.KindDoP {
		if c.Format != format.S32LE {
			return c, errors.New("DoP requires S32_LE")
		}
	} else if (c.Kind != format.KindPCM && c.Kind != format.KindNativeDSD) || format.DSDWordBytes(c.Format) == 0 {
		return c, errors.New("native format required")
	}
	if c.BitRate != 2822400 && c.BitRate != 5644800 && c.BitRate != 11289600 {
		return c, errors.New("native logical rate unsupported")
	}
	if c.Pause != PauseKernel && c.Pause != PauseZeros {
		return c, errors.New("explicit native pause policy required")
	}
	if c.Tail < 0 || c.Tail > 100*time.Millisecond || c.Prefill < 0 || c.Prefill > MaxDSDPrefill {
		return c, errors.New("native silence policy out of range")
	}
	if c.BufferTime == 0 {
		c.BufferTime = DefaultBufferTime
	}
	if c.BufferTime < 0 || c.BufferTime > 500*time.Millisecond {
		return c, errors.New("native buffer exceeds 500 ms")
	}
	if c.RingBytes == 0 {
		c.RingBytes = 4 << 20
	}
	// Reserve space for the fixed ledger, carry and the period scratch below.
	if c.RingBytes < 8 || c.RingBytes > MaxRingBytes-128*1024 {
		return c, errors.New("native ring budget")
	}
	if c.LedgerLimit == 0 {
		c.LedgerLimit = nativeLedgerMax
	}
	if c.LedgerLimit < 1 || c.LedgerLimit > nativeLedgerMax {
		return c, errors.New("native ledger budget")
	}
	return c, nil
}
func openDSDSink(ctx context.Context, c DSDConfig, h nativeSeams) (_ *DSDSink, err error) {
	c, err = c.validate()
	if err != nil {
		return nil, err
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	if h.at == nil {
		h.at = func(at time.Time) (<-chan time.Time, func()) {
			timer := time.NewTimer(at.Sub(h.now()))
			return timer.C, func() { timer.Stop() }
		}
	}
	w := format.DSDWordBytes(c.Format)
	if c.Kind == format.KindDoP {
		w = 2
	}
	carrier := c.BitRate / (8 * w)
	if c.Kind == format.KindDoP {
		carrier = c.BitRate / 16
	}
	dc := Config{RateHz: carrier, Format: c.Format, BufferTime: c.BufferTime, log: c.Log}
	d, err := h.open(c.Endpoint, dc)
	if err != nil {
		return nil, err
	}
	// Closed on every way out but its hand-off, under a recover of its own:
	// a refusal's answer, or a panic's, holds its failure (B728 B12 PR 0).
	handed := false
	defer func() {
		if !handed {
			ce := releaseRecovered(d, c.Log, "the native open's close")
			if err = nativeCleanupError(err, ce); h.unhanded != nil {
				*h.unhanded = ce
			}
		}
	}()
	p := d.Params()
	if err = dopPrecision(c, p); err != nil {
		return nil, err
	}
	if p.BufferTime() > 500*time.Millisecond || p.BufferTime()+nativeFrameDuration(nativeFrames(p.RateHz, c.Tail), p.RateHz)+nativeCloseMargin >= nativeReleaseBudget {
		return nil, errors.New("native readback exceeds release budget")
	}
	if c.Pause == PauseKernel && !p.CanPause() {
		return nil, errors.New("native kernel pause unavailable")
	}
	if err = admit(c.Check, d, c.Endpoint, "native open"); err != nil {
		return nil, err
	}
	if c.RingBytes/(2*w) <= p.BufferFrames {
		return nil, errors.New("native ring must retain hardware buffer plus lookahead")
	}
	// DoP retains four canonical bytes per stereo frame, then expands to
	// eight hardware bytes in writer-owned scratch; budget both stores.
	scratchBytes := p.PeriodFrames * 2 * w
	packedBytes := 0
	if c.Kind == format.KindDoP {
		packedBytes = p.PeriodFrames * 8
	}
	if c.RingBytes+scratchBytes+packedBytes+nativeLedgerMax*16+8+4096 > MaxRingBytes {
		return nil, errors.New("native aggregate memory budget")
	}
	s := &DSDSink{life: ctx, cfg: c, seams: h, devCfg: dc, params: p, dev: d, word: w * 8, ring: newRing(int64(c.RingBytes/(2*w)), 2*w, int64(p.BufferFrames)), changed: make(chan struct{}), kick: make(chan struct{}, 1), done: make(chan struct{}), releaseExpired: make(chan struct{}), scratch: make([]byte, scratchBytes), dopScratch: make([]byte, packedBytes), dopPhase: 0x05}
	handed = true
	go s.loopNative()
	go func() {
		if h.watched != nil {
			defer h.watched()
		}
		if h.watching != nil {
			h.watching()
		}
		select {
		case <-ctx.Done():
			if h.lifeEnded != nil {
				h.lifeEnded()
			}
			s.Revoke()
		case <-s.done:
		}
	}()
	return s, nil
}

// nativeFrames rounds silence up, never shortening an explicitly chosen time.
func nativeFrames(rate int, d time.Duration) int {
	return int((int64(rate)*int64(d) + int64(time.Second) - 1) / int64(time.Second))
}
func nativeFrameDuration(n, rate int) time.Duration {
	return time.Duration((int64(n)*int64(time.Second) + int64(rate) - 1) / int64(rate))
}
func (s *DSDSink) notify() { close(s.changed); s.changed = make(chan struct{}); poke(s.kick) }
func (s *DSDSink) interrupt() {
	if s.waitCancel != nil {
		s.waitCancel()
	}
	s.notify()
}

// Activate rechecks admission before the first write, including silence. gen
// must increase for a new activation after pause/release; a revoked sink cannot
// be reactivated. A pause racing the admission check wins before the first write.
func (s *DSDSink) Activate(ctx context.Context, gen uint64) error {
	if e := ctx.Err(); e != nil {
		return s.abandoned("native activation", e, nil, s.revokeFound())
	}
	s.mu.Lock()
	if s.err != nil || s.activation != nil || gen == 0 || gen <= s.generation {
		e := s.fenced("native activation", errors.New("native activation refused"))
		s.mu.Unlock()
		return s.settled(refusedAnswer("native activation", e))
	}
	if s.released || s.revoked || s.releasing || s.paused {
		e := s.fenced("native activation", ErrActivationFenced)
		s.mu.Unlock()
		return s.settled(refusedAnswer("native activation", e))
	}
	r := &nativeRequest{ctx: ctx, gen: gen, op: "native activation", reply: make(chan nativeAnswer, 1)}
	s.activation = r
	s.interrupt()
	s.mu.Unlock()
	return s.await(ctx, r)
}

func (s *DSDSink) await(ctx context.Context, r *nativeRequest) error {
	if h := s.seams.awaiting; h != nil {
		h()
	}
	reply, cancelled, done, expired := (<-chan nativeAnswer)(r.reply), ctx.Done(), (<-chan struct{})(s.done), (<-chan struct{})(s.releaseExpired)
	if pick := s.seams.arm; pick != nil {
		reply, cancelled, done, expired = armOnly(pick(), reply, cancelled, done, expired)
	}
	select {
	case a := <-reply:
		return s.settled(a)
	case <-done:
		return s.settled(<-r.reply)
	case <-cancelled:
		return s.abandoned(r.op, ctx.Err(), r, s.revokeFound())
	case <-expired:
		if s.life.Err() == nil {
			return s.overBudget(r)
		}
	}
	return s.requestVerdict(r, nativeAnswer{}, false)
}

// requestVerdict is r's answer once the sink's life has ended: the release
// waited for within its budget (endOfLife), the writer's answer to r where it
// sent one (a, where an arm already read it: have), and the record read with
// its after-reply grace (record), as the verdict reads them.
func (s *DSDSink) requestVerdict(r *nativeRequest, a nativeAnswer, have bool) error {
	s.endOfLife()
	if h := s.seams.recorded; h != nil {
		h()
	}
	if !have {
		a, _ = sent(r)
	}
	return verdict(a, s.record(a))
}

// sent is the writer's answer to r where it has sent one, read without
// waiting; with none sent, answerNone.
func sent(r *nativeRequest) (nativeAnswer, bool) {
	select {
	case a := <-r.reply:
		return a, true
	default:
		return nativeAnswer{kind: answerNone, op: r.op}, false
	}
}

// overBudget is the answer to r once its release's budget has passed, the
// sink's life read running, waiting for nothing more: the writer's answer,
// where it has sent one, read from the final state. The life is read again
// after the record (B728 B9 PR 1 round 4: it can end between the arm's read
// and the record, and the answer was then the writer's fence): ended, the
// answer is the cleanup's verdict of that reply (requestVerdict); running, it
// is the reply as running reads it, so a release still unconfirmed, or
// failed, answers its failure and never the request's own words alone.
func (s *DSDSink) overBudget(r *nativeRequest) error {
	if h := s.seams.overBudget; h != nil {
		h()
	}
	a, ok := sent(r)
	rec := s.snapshot()
	if !ok && rec.ended {
		// The writer answers every request it holds before it ends.
		a, ok = <-r.reply, true
	}
	if s.life.Err() != nil {
		return s.requestVerdict(r, a, ok)
	}
	return running(a, rec)
}

var errNativeActivationCancelled = errors.New("native activation cancelled")

type answerKind int

const (
	// answerNone is no answer: the release's budget passed with the request
	// unanswered, the writer still in its cleanup.
	answerNone answerKind = iota
	// answerSuccess is the request done: an activation or a resume the
	// writer ran to its end, or a resume of a sink not paused.
	answerSuccess
	// answerFault is a failure of the request's own (its device's, its
	// admission's, its reopen's), which the writer records but where a
	// release it did not cause excused it, the life running.
	answerFault
	// answerHeld is a paused sink's resume, or its first activation, refused
	// while the life runs: a refusal the writer holds for the next resume and
	// records nowhere.
	answerHeld
	// answerFenced is the sink's fence (ErrActivationFenced,
	// errNativeResumeFenced), a cancellation the life or a release caused,
	// the life's typed one among them, or a refusal at a command's entry,
	// which no writer ran.
	answerFenced
	// answerNeverRan is the writer's answer to a request it ended without
	// running, sent as it ends, after its close.
	answerNeverRan
)

// nativeAnswer is the answer to a request: its error, which its caller is
// answered while the sink's life runs unless the release failed or is
// unconfirmed (running); what it is (kind), by which the verdict reads it
// once that life has ended, or once that release failed; and the command
// that asked (op), for that life's typed cancellation.
type nativeAnswer struct {
	err  error
	kind answerKind
	op   string
}

// replied is the writer's answer to a request it ran, e its error, held
// where the writer holds the refusal for the next resume, op the command
// that asked.
func replied(op string, e error, held bool) nativeAnswer {
	a := nativeAnswer{err: e, kind: answerFenced, op: op}
	switch {
	case e == nil:
		a.kind = answerSuccess
	case held:
		a.kind = answerHeld
	case failureOf(e) != nil:
		a.kind = answerFault
	}
	return a
}

// refusedAnswer is a command's answer at its entry, e its refusal, or its
// caller's context already ended: no writer ran it, so the verdict reads it
// as the sink's fence.
func refusedAnswer(op string, e error) nativeAnswer {
	return nativeAnswer{err: e, kind: answerFenced, op: op}
}

// nativeRecord is what the cleanup recorded (record, snapshot): s.err (err),
// where every failure of the writer and of its release is joined, a failed
// close's, a TrackChange tail's or drain's its deadline cut or its device
// failed, and a refused reopen's close's with ErrReleaseUnconfirmed, final
// where the writer has ended (ended) and so far where the release's budget
// passed first (unconfirmed, the release past its budget and not ended); and
// the life's end and the endpoint, for that life's typed cancellation.
type nativeRecord struct {
	err         error
	ended       bool
	unconfirmed bool
	end         error
	endpoint    Endpoint
}

// failed says whether the record is a release that failed or is still
// unconfirmed: its cleanup's failure recorded (ErrReleaseUnconfirmed), or its
// budget passed before it ended. A caller must not take either for its own
// stop, whatever its context or the sink's fence say (B728 B9 PR 1 round 3).
func (r nativeRecord) failed() bool {
	return r.unconfirmed || errors.Is(r.err, ErrReleaseUnconfirmed)
}

func (s *DSDSink) endOfLife() {
	s.Revoke()
	s.releaseOutcome(nil)
}

// releaseOutcome waits for a release begun to end, or for its budget to
// pass: the release's own bound, within which every command that meets a
// release waits for its outcome, its life ended or running; or, while the
// life runs, until stop closes, the end of a command's own context where
// that stops the command (WriteDSD's, Pause's; nil for every other). It says
// whether the wait ended on the release's outcome; a stop that has come wins,
// whatever else was ready beside it.
func (s *DSDSink) releaseOutcome(stop <-chan struct{}) bool {
	if h := s.seams.meeting; h != nil {
		h()
	}
	select {
	case <-s.done:
	case <-s.releaseExpired:
	case <-stop:
	}
	return stop == nil || !isClosed(stop)
}

// releaseBegun says whether the sink's release has begun: it never ends but
// in the writer's end.
func (s *DSDSink) releaseBegun() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.releasing
}

// revokeFound revokes the sink, as Revoke does, and says whether its release
// had begun before that revocation, both in one hold of the sink's lock
// (B728 B9 PR 1 round 4: read apart from the revocation, a release begun
// between the two was taken for the command's own and answered at once, its
// cleanup failure unseen).
func (s *DSDSink) revokeFound() bool {
	if h := s.seams.revoking; h != nil {
		h()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	found := s.releasing
	s.beginReleaseLocked(Immediate)
	return found
}

func (s *DSDSink) record(a nativeAnswer) nativeRecord {
	if a.kind == answerNeverRan {
		select {
		case <-s.done:
		default:
			ticks, stop := s.seams.at(s.seams.now().Add(nativeEndAfterReply))
			select {
			case <-s.done:
			case <-ticks:
			}
			stop()
		}
	}
	return s.snapshot()
}

// snapshot is the record as it stands, waiting for nothing.
func (s *DSDSink) snapshot() nativeRecord {
	ended, expired := isClosed(s.done), isClosed(s.releaseExpired)
	s.mu.Lock()
	defer s.mu.Unlock()
	return nativeRecord{err: s.err, ended: ended, unconfirmed: expired && !ended, end: s.life.Err(), endpoint: s.params.Endpoint}
}

// isClosed says whether ch is closed, waiting for nothing.
func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func verdict(a nativeAnswer, rec nativeRecord) error {
	fault := failureOf(rec.err)
	var own error
	if (a.kind == answerFault || a.kind == answerHeld) && !errors.Is(rec.err, a.err) {
		own = failureOf(a.err)
	}
	switch {
	case !rec.ended && errors.Is(fault, ErrReleaseUnconfirmed):
		return errors.Join(own, fault)
	case !rec.ended:
		return errors.Join(ErrReleaseUnconfirmed, own, fault)
	case fault != nil && own != nil:
		return errors.Join(own, fault)
	case fault != nil:
		return fault
	case a.kind == answerSuccess:
		return nil
	case a.kind == answerFault:
		return a.err
	}
	return lifeCancelledAt(a.op, rec.endpoint, rec.end)
}

func failureOf(e error) error {
	if !stopsOrFences(e) {
		return e
	}
	parts := failures(e)
	if len(parts) == 0 {
		return nil
	}
	return &nativeFailure{words: e.Error(), parts: parts}
}

// stopsOrFences says whether e reaches a cancellation (context.Canceled, or
// an error of ReasonCancelled anywhere in its chain, where ReasonOf reads the
// first error's reason alone) or the sink's fence (ErrActivationFenced,
// errNativeResumeFenced).
func stopsOrFences(e error) bool {
	if e == nil {
		return false
	}
	return errors.Is(e, context.Canceled) || errors.Is(e, ErrActivationFenced) || errors.Is(e, errNativeResumeFenced) || cancelledIn(e)
}

// cancelledIn says whether an error of ReasonCancelled is in e's chain.
func cancelledIn(e error) bool {
	if x, ok := e.(*Error); ok && x != nil && x.Reason == ReasonCancelled {
		return true
	}
	switch u := e.(type) {
	case interface{ Unwrap() error }:
		if w := u.Unwrap(); w != nil {
			return cancelledIn(w)
		}
	case interface{ Unwrap() []error }:
		for _, w := range u.Unwrap() {
			if w != nil && cancelledIn(w) {
				return true
			}
		}
	}
	return false
}

// failures is what of e is no cancellation and not the sink's fence: e where
// it reaches neither; otherwise what of each error it wraps is neither; and
// nothing of a cancellation or the fence itself, an error of ReasonCancelled
// with the context's error it wraps (its chain goes whole).
func failures(e error) []error {
	if e == nil {
		return nil
	}
	if !stopsOrFences(e) {
		return []error{e}
	}
	if x, ok := e.(*Error); ok && x != nil && x.Reason == ReasonCancelled {
		return nil
	}
	switch u := e.(type) {
	case interface{ Unwrap() []error }:
		var parts []error
		for _, w := range u.Unwrap() {
			parts = append(parts, failures(w)...)
		}
		return parts
	case interface{ Unwrap() error }:
		return failures(u.Unwrap())
	}
	return nil
}

// nativeFailure is a failure failureOf re-expressed: the words of what the
// sink recorded or answered, and as its chain the failures among what that
// wrapped, so errors.Is finds each of them and none of what it dropped.
type nativeFailure struct {
	words string
	parts []error
}

func (f *nativeFailure) Error() string   { return f.words }
func (f *nativeFailure) Unwrap() []error { return f.parts }

// settled is settle for a command whose own context's end does not stop it
// here: Activate's, Resume's and ActivatePaused's refusals and a request's
// reply.
func (s *DSDSink) settled(a nativeAnswer) error { return s.settle(nil, a) }

// settle is a command's answer a once the sink can give it, ctx the command's
// own context where its end stops the command (WriteDSD's, Pause's; nil for
// every other). While the sink's life runs, a command that meets a release
// begun waits for its outcome within the release's budget (releaseOutcome),
// or until its own context ends, which answers at once as stopped does. The
// answer is then read from the final state, the life read again after any
// wait and after the record (B728 B9 PR 1 round 4: a life that ended during
// the wait, its cleanup clean, answered the answer from before it, a fence
// or a write's success beside a recorded fault). Ended, it is the cleanup's
// verdict, the release waited for within its budget (endOfLife, record with
// its after-reply grace, verdict). Running, it is a, unless the release
// failed or is unconfirmed (running): a recorded cleanup failure answers as
// the failure whatever the command's context or the sink's fence said, on
// every return of every command (round 3: a TrackChange drain its deadline
// cut records ErrReleaseUnconfirmed beside the drain's cancellation without
// ending the life, and a Pause, a WriteDSD or an Activate answered that
// cancellation, which a caller takes for its own stop).
func (s *DSDSink) settle(ctx context.Context, a nativeAnswer) error {
	if s.life.Err() == nil && s.releaseBegun() {
		var stop <-chan struct{}
		if ctx != nil {
			stop = ctx.Done()
		}
		if !s.releaseOutcome(stop) {
			return s.stopped(a.op, ctx.Err())
		}
	}
	rec := s.snapshot()
	if s.life.Err() == nil {
		return running(a, rec)
	}
	s.endOfLife()
	return verdict(a, s.record(a))
}

// running is a command's answer a while the sink's life runs, rec what the
// sink recorded: a itself, unless the release failed or is unconfirmed
// (rec.failed), whose answer is the verdict's (the failure, without a
// cancellation or the sink's fence), never the life's cancellation, which
// rec.failed rules out.
func running(a nativeAnswer, rec nativeRecord) error {
	if !rec.failed() {
		return a.err
	}
	return verdict(a, rec)
}

// abandoned is the answer of a command op whose own context ended (cause, its
// error) and which revoked the sink for it (Activate, a request's wait), r its
// request (nil for an Activate refused at its entry), found whether the
// release had begun before that revocation, decided with it (revokeFound).
// While the life runs, a release found is waited for within its budget; one
// the command began is not: its caller's own cancellation answers at once, and
// Done stays the fence. The answer is then read from the final state, the life
// read again after the wait and the record (B728 B9 PR 1 round 4): ended, the
// cleanup's verdict of r's reply, or of the command's refusal, as await and
// settle give it; running, cause beside what the record holds, unless the
// release failed or is unconfirmed, which answers as running answers.
func (s *DSDSink) abandoned(op string, cause error, r *nativeRequest, found bool) error {
	if found && s.life.Err() == nil {
		s.releaseOutcome(nil)
	}
	rec := s.snapshot()
	ended := s.life.Err() != nil
	switch {
	case ended && r != nil:
		return s.requestVerdict(r, nativeAnswer{}, false)
	case ended:
		return s.settled(refusedAnswer(op, cause))
	case rec.failed():
		return verdict(refusedAnswer(op, cause), rec)
	case rec.err != nil:
		return errors.Join(cause, rec.err)
	}
	return cause
}

// stopped is the answer of WriteDSD or Pause whose own context ended (cause,
// its error): while the sink's life runs, that cancellation, at once, the
// command revoking nothing and waiting for no release under way, unless the
// record already holds a cleanup failure or a release past its budget, which
// it answers (running); once the life has ended, the cleanup's verdict, as
// settle gives it (B728 B9 PR 1 round 4). Playback ends a write's context to
// cut a queue and its producer's once a TrackChange has begun: neither may
// close the sink, escalate that release or wait for it.
func (s *DSDSink) stopped(op string, cause error) error {
	a := refusedAnswer(op, cause)
	rec := s.snapshot()
	if s.life.Err() == nil {
		return running(a, rec)
	}
	return s.settled(a)
}

// Revoke permanently cancels activation and begins Immediate cleanup.
func (s *DSDSink) Revoke() { s.beginRelease(Immediate) }

// lifeCancelled is the answer of a command the sink's ended life (end, its
// error) fenced or cancelled: that life's cancellation, typed as the
// package's cancellations are, so a caller the life stopped takes it for the
// stop it is, whatever refusal of its own the command met (B765 round 3).
// With s.mu held.
func (s *DSDSink) lifeCancelled(op string, end error) error {
	return lifeCancelledAt(op, s.params.Endpoint, end)
}

// lifeCancelledAt is lifeCancelled's error for the endpoint ep.
func lifeCancelledAt(op string, ep Endpoint, end error) error {
	return &Error{Reason: ReasonCancelled, Op: op, Endpoint: ep, Detail: "the sink's life ended", Err: end}
}

// fenced is a command's refusal: its own while the sink's life runs, and the
// life's cancellation once that has ended, which releases the sink whatever
// the command met first. With s.mu held.
func (s *DSDSink) fenced(op string, refusal error) error {
	if s.err != nil {
		return errors.Join(refusal, s.err)
	}
	if end := s.life.Err(); end != nil {
		return s.lifeCancelled(op, end)
	}
	return refusal
}

// WriteDSD returns accepted logical bits PER CHANNEL, including bits in the
// partial-word carry. validBits is a count starting at offset in each equally
// sized plane. On partial acceptance/error, retry with offset+n, validBits-n;
// never resend the accepted prefix. Accepted input is copied before return.
// Zero bits completes an empty occurrence without allocating a ledger entry;
// Finish, not a zero-bit Write, declares final EOF.
func (s *DSDSink) WriteDSD(ctx context.Context, id uint64, left, right []byte, offset, validBits int) (int, error) {
	if len(left) != len(right) || offset < 0 || validBits < 0 || offset/8 > len(left) || int64(validBits) > int64(len(left))*8-int64(offset) {
		return 0, s.settle(ctx, refusedAnswer("native write", errors.New("invalid native bit counts")))
	}
	s.producer.Lock()
	defer s.producer.Unlock()
	if err := ctx.Err(); err != nil {
		// Its own stop, a write of no bits too (B728 B9 PR 1 round 4).
		return 0, s.stopped("native write", err)
	}
	accepted := 0
	for accepted < validBits {
		if err := ctx.Err(); err != nil {
			return accepted, s.stopped("native write", err)
		}
		s.mu.Lock()
		if s.releasing || s.revoked || s.finishing || s.err != nil {
			e := s.fenced("native write", errors.New("native admission closed"))
			s.mu.Unlock()
			return accepted, s.settle(ctx, refusedAnswer("native write", e))
		}
		if s.ledgerN == 0 || s.ledger[s.ledgerN-1].id != id {
			if s.ledgerN == s.cfg.LedgerLimit {
				s.mu.Unlock()
				return accepted, s.settle(ctx, refusedAnswer("native write", errors.New("native occurrence budget exceeded")))
			}
			s.ledger[s.ledgerN] = nativeOccurrence{id: id, end: s.submitted}
			s.ledgerN++
		}
		if s.ring.free() == 0 {
			ch := s.changed
			s.mu.Unlock()
			select {
			case <-ctx.Done():
				return accepted, s.stopped("native write", ctx.Err())
			case <-ch:
			}
			continue
		}
		n := min(validBits-accepted, s.word-s.carryBits)
		for ch, src := range [2][]byte{left, right} {
			if (offset+accepted)%8 == 0 && s.carryBits%8 == 0 && n%8 == 0 {
				copy(s.carry[ch][s.carryBits/8:], src[(offset+accepted)/8:(offset+accepted+n)/8])
				continue
			}
			for i := range n {
				at := offset + accepted + i
				dst := s.carryBits + i
				bit := (src[at/8] >> uint(7-at%8)) & 1
				s.carry[ch][dst/8] = (s.carry[ch][dst/8] &^ (1 << uint(7-dst%8))) | (bit << uint(7-dst%8))
			}
		}
		accepted += n
		s.submitted += int64(n)
		s.carryBits += n
		s.ledger[s.ledgerN-1].end = s.submitted
		if s.carryBits == s.word {
			s.flushCarry()
		}
		if s.waitIdle && s.waitCancel != nil {
			s.waitCancel()
		}
		s.notify()
		s.mu.Unlock()
	}
	return accepted, s.settle(ctx, nativeAnswer{kind: answerSuccess, op: "native write"})
}
func (s *DSDSink) flushCarry() {
	var b [8]byte
	w := s.word / 8
	if s.cfg.Kind == format.KindDoP {
		copy(b[:w], s.carry[0][:w])
		copy(b[w:2*w], s.carry[1][:w])
	} else {
		_, _ = format.PackDSD(b[:], s.carry[0][:w], s.carry[1][:w], s.cfg.Format)
	}
	s.ring.put(s.ring.sub, b[:2*w])
	s.ring.sub++
	s.carry = [2][4]byte{}
	s.carryBits = 0
}

// Finish ends admission, pads final carry with phased 0x69 and drains naturally.
func (s *DSDSink) Finish(ctx context.Context) error {
	if e := ctx.Err(); e != nil {
		s.cancelFinish()
		return errors.Join(ErrReleaseUnconfirmed, e)
	}
	s.producer.Lock()
	s.mu.Lock()
	if s.releasing {
		s.mu.Unlock()
		s.producer.Unlock()
		return s.waitRelease(ctx)
	}
	if s.carryBits > 0 {
		for i := s.carryBits; i < s.word; i++ {
			bit := (byte(0x69) >> uint(7-i%8)) & 1
			for ch := range 2 {
				s.carry[ch][i/8] |= bit << uint(7-i%8)
			}
		}
		s.flushCarry()
	}
	s.finishing = true
	if s.waitIdle && s.waitCancel != nil {
		// An idle wait alone (B1174): a write under way, an activation's
		// prefill among them, runs on, and the writer sees finishing after it.
		s.waitCancel()
	}
	s.notify()
	s.mu.Unlock()
	s.producer.Unlock()
	for {
		s.mu.Lock()
		releasing, ch := s.releasing, s.changed
		s.mu.Unlock()
		if releasing {
			return s.waitRelease(ctx)
		}
		select {
		case <-s.done:
			return s.result()
		case <-ctx.Done():
			s.cancelFinish()
			return errors.Join(ErrReleaseUnconfirmed, ctx.Err())
		case <-ch:
		}
	}
}

// cancelFinish establishes an Immediate release only if no owner has selected
// a cutoff. Cancelling the producer cannot escalate a chosen TrackChange.
func (s *DSDSink) cancelFinish() {
	s.mu.Lock()
	if !s.releasing {
		s.beginReleaseLocked(Immediate)
	}
	s.mu.Unlock()
}

// BeginRelease establishes the cutoff synchronously, without waiting for cleanup.
// Callers can cancel producers afterwards and still process Stop during the tail.
func (s *DSDSink) BeginRelease(m ReleaseMode) {
	if m != Immediate && m != TrackChange {
		return
	}
	s.beginRelease(m)
}
func (s *DSDSink) beginRelease(m ReleaseMode) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.beginReleaseLocked(m)
}
func (s *DSDSink) beginReleaseLocked(m ReleaseMode) {
	interrupt := !s.releasing || (m == Immediate && s.mode != Immediate)
	if !s.releasing {
		s.releasing = true
		s.mode = m
		s.releaseDeadline = s.seams.now().Add(nativeReleaseBudget)
		s.releaseCtx, s.releaseCancel = context.WithCancel(context.Background())
		ticks, stop := s.seams.at(s.releaseDeadline)
		go func() {
			defer stop()
			select {
			case <-ticks:
				s.releaseCancel()
				close(s.releaseExpired)
			case <-s.done:
			}
		}()
	} else if m == Immediate {
		s.mode = Immediate
	}
	if m == Immediate {
		s.revoked = true
		if s.releaseCancel != nil {
			s.releaseCancel()
		}
	}
	if interrupt {
		s.interrupt()
	}
}

// Release returns within the shared two-second release budget. A timeout never
// transfers device ownership: the writer keeps cleaning up; Done is its fence.
// An Immediate call can escalate a TrackChange even while an ioctl is parked.
func (s *DSDSink) Release(ctx context.Context, m ReleaseMode) error {
	if m != Immediate && m != TrackChange {
		return errors.New("invalid native release mode")
	}
	s.beginRelease(m)
	return s.waitRelease(ctx)
}
func (s *DSDSink) waitRelease(ctx context.Context) error {
	select {
	case <-s.done:
		return s.result()
	default:
	}
	s.mu.Lock()
	expired := s.releaseExpired
	s.mu.Unlock()
	select {
	case <-s.done:
		return s.result()
	case <-ctx.Done():
		return errors.Join(ErrReleaseUnconfirmed, ctx.Err())
	case <-expired:
		select {
		case <-s.done:
			return s.result()
		default:
		}
		return ErrReleaseUnconfirmed
	}
}
func (s *DSDSink) result() error { s.mu.Lock(); defer s.mu.Unlock(); return s.err }

// Pause freezes content progress; after thirty seconds hardware is released.
// It reads its own context again after every point it may wait at, and an
// end it finds there answers through stopped: after it takes the sink's lock,
// before it changes anything, so a Pause whose context ended before it had
// the lock changes nothing (its pause, epoch and moment); after it takes that
// lock again in its wait for the writer, so it never waits twice; and after
// settle, whose waits (a release met, the cleanup an ended life waits for,
// the sink's lock its reads take) are its last, so a context that ended
// before that read never answers success (B728 B9 PR 1 round 6: a Pause that
// waited for the lock changed the sink after its context ended, and one whose
// context ended in settle's cleanup wait answered nil; round 5 read it only
// at its entry and after its wait). A context that ends after the pause is
// registered leaves it registered.
func (s *DSDSink) Pause(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return s.stopped("native pause", err)
	}
	if h := s.seams.pauseLocking; h != nil {
		h()
	}
	s.mu.Lock()
	if ended, e := s.pauseEnded(ctx); ended {
		return e
	}
	if s.releasing {
		e := s.fenced("native pause", errors.New("native releasing"))
		s.mu.Unlock()
		return s.pauseSettled(ctx, refusedAnswer("native pause", e))
	}
	if !s.paused {
		s.pauseAt = s.seams.now()
	}
	s.pauseEpoch++
	s.paused = true
	s.interrupt()
	for s.active && !s.pauseApplied {
		ch := s.changed
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return s.stopped("native pause", ctx.Err())
		case <-s.done:
			return s.pauseSettled(ctx, refusedAnswer("native pause", s.result()))
		case <-ch:
		}
		s.mu.Lock()
		if ended, e := s.pauseEnded(ctx); ended {
			return e
		}
	}
	s.mu.Unlock()
	return s.pauseSettled(ctx, nativeAnswer{kind: answerSuccess, op: "native pause"})
}

// pauseEnded reads a Pause's own context with the sink's lock held, just
// taken, which Pause may have waited for: once that context has ended, the
// lock is let go (stopped's snapshot takes it) and the answer is stopped's,
// nothing changed in this hold (B728 B9 PR 1 round 6).
func (s *DSDSink) pauseEnded(ctx context.Context) (bool, error) {
	err := ctx.Err()
	if err == nil {
		return false, nil
	}
	s.mu.Unlock()
	return true, s.stopped("native pause", err)
}

// pauseSettled is settle's answer to a Pause read against Pause's own context
// once settle's waits are done: a context that ended during them answers
// through stopped, a recorded cleanup failure still winning there, never as
// settle answered (B728 B9 PR 1 round 6: a success, or a refusal over a
// writer's clean end, answered nil). Every settle of Pause's goes through it.
func (s *DSDSink) pauseSettled(ctx context.Context, a nativeAnswer) error {
	e := s.settle(ctx, a)
	if err := ctx.Err(); err != nil {
		return s.stopped(a.op, err)
	}
	return e
}

// PauseFor moves a paused sink's release to left from now, its pause's
// instant 30 s before that: a sink aligned again for a later pause (B1174).
// It resumes nothing, writes nothing and moves no generation, and the writer
// lets go of a release it decided on the instant before (pauseNative).
func (s *DSDSink) PauseFor(left time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.paused {
		s.pauseAt = s.seams.now().Add(left - 30*time.Second)
	}
}

// Resume revalidates a released endpoint before resuming retained content.
func (s *DSDSink) Resume(ctx context.Context) error {
	s.mu.Lock()
	if s.generation == 0 || s.releasing || s.revoked || s.err != nil || s.activation != nil {
		e := s.fenced("native resume", errors.New("native resume fenced"))
		s.mu.Unlock()
		return s.settled(refusedAnswer("native resume", e))
	}
	if !s.paused {
		s.mu.Unlock()
		return s.settled(nativeAnswer{kind: answerSuccess, op: "native resume"})
	}
	r := &nativeRequest{ctx: ctx, gen: s.generation + 1, resume: true, pauseEpoch: s.pauseEpoch, op: "native resume", reply: make(chan nativeAnswer, 1)}
	s.activation = r
	s.interrupt()
	s.mu.Unlock()
	return s.await(ctx, r)
}

// Committed is true once any hardware frame, even silence, was accepted.
func (s *DSDSink) Committed() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.committed }

// Position returns measured content accounting.
func (s *DSDSink) Position() DSDPosition {
	s.mu.Lock()
	defer s.mu.Unlock()
	return DSDPosition{Submitted: s.submitted, Written: min(s.ring.wr*int64(s.word), s.submitted), Played: s.played, Paused: s.paused, Released: s.released, Releasing: s.expiring, Reopens: s.reopens}
}

// Params returns the exact committed transport geometry.
func (s *DSDSink) Params() Params { s.mu.Lock(); defer s.mu.Unlock(); return s.params }

// Done closes only after actual cleanup, including a parked close, completes.
func (s *DSDSink) Done() <-chan struct{} { return s.done }

// Transport identifies the native source and exact opened carrier separately.
func (s *DSDSink) Transport() Transport {
	p := s.Params()
	kind := format.KindNativeDSD
	if s.cfg.Kind == format.KindDoP {
		kind = format.KindDoP
	}
	return Transport{Kind: kind, RateHz: p.RateHz, Channels: 2, Format: s.cfg.Format, ValidBits: 1, LogicalRate: s.cfg.BitRate, PackingVersion: 1}
}

// Changed closes on the next measured position or lifecycle change.
func (s *DSDSink) Changed() <-chan struct{} { s.mu.Lock(); defer s.mu.Unlock(); return s.changed }

// Result reports playback and cleanup errors after Done.
func (s *DSDSink) Result() error { return s.result() }

// Cut removes only wholly software-owned content, never a committed mixed word.
func (s *DSDSink) Cut(at int64) (bool, error) {
	s.producer.Lock()
	defer s.producer.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if at < 0 || at > s.submitted || s.releasing {
		return false, errors.New("invalid native cut")
	}
	if at < max(s.ring.wr, s.inflight)*int64(s.word) {
		return false, nil
	}
	frame := at / int64(s.word)
	bits := int(at % int64(s.word))
	if bits > 0 && frame < s.ring.sub {
		b := s.ring.span(frame, 1)
		w := s.word / 8
		for ch := range 2 {
			for i := range w {
				j := i
				if s.cfg.Kind != format.KindDoP && s.cfg.Format != format.DSDU32BE {
					j = w - 1 - i
				}
				s.carry[ch][i] = b[ch*w+j]
			}
		}
	}
	for ch := range 2 {
		for i := bits; i < s.word; i++ {
			s.carry[ch][i/8] &^= 1 << uint(7-i%8)
		}
	}
	s.carryBits = bits
	s.ring.sub = frame
	s.submitted = at
	n := 0
	for n < s.ledgerN && s.ledger[n].end <= at {
		n++
	}
	s.ledgerN = n
	s.notify()
	return true, nil
}

// ActivatePaused grants initial activation to a sink installed while paused.
// Resume alone deliberately cannot activate an inert sink.
func (s *DSDSink) ActivatePaused(ctx context.Context) error {
	s.mu.Lock()
	if s.generation != 0 {
		s.mu.Unlock()
		return s.Resume(ctx)
	}
	if !s.paused || s.releasing || s.revoked || s.withheld || s.err != nil || s.activation != nil {
		e := s.fenced("native activation", ErrActivationFenced)
		s.mu.Unlock()
		return s.settled(refusedAnswer("native activation", e))
	}
	r := &nativeRequest{ctx: ctx, gen: 1, resume: true, pauseEpoch: s.pauseEpoch, op: "native activation", reply: make(chan nativeAnswer, 1)}
	s.activation = r
	s.interrupt()
	s.mu.Unlock()
	return s.await(ctx, r)
}

// Withhold refuses, from now on, every activation of a sink never activated, one asked and not yet begun
// included, keeping its frames for a cut, and answers whether it was never activated (B1174).
func (s *DSDSink) Withhold() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.withheld = s.generation == 0
	return s.withheld
}

// CleanupResult reports only failures to relinquish the device. Done must close
// before a nil result establishes release; playback faults remain in Result.
func (s *DSDSink) CleanupResult() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cleanupErr
}

// dopPrecision is shared by initial admission and every reopened hardware run.
func dopPrecision(c DSDConfig, p Params) error {
	if c.Kind == format.KindDoP && !dopBits(p.Msbits) {
		return errors.New("DoP requires 24..32 significant bits")
	}
	return nil
}

// nativePanicMessage is the line a panic a native sink recovers is logged with.
const nativePanicMessage = "player: a panic was recovered in the native DSD sink"

// nativePanicked logs a panic a native sink's goroutine recovered once, to log
// (nil: the player's component), with where, the endpoint, its stack, and its
// value only when it is the runtime's own error; it answers it typed
// ReasonPanicked, beside the failed close a setup's panic carried (B728 B12
// PR 0).
func nativePanicked(log *slog.Logger, where string, ep Endpoint, r any) error {
	var cleanup error
	if p, ok := r.(*setupPanic); ok {
		r, cleanup = p.value, p.cleanup
	}
	attrs := []any{"where", where, "endpoint", ep.String(), "stack", string(debug.Stack())}
	if rerr, ok := r.(runtime.Error); ok {
		attrs = append(attrs, "error", rerr.Error())
	}
	cmp.Or(log, logging.Component("player")).Error(nativePanicMessage, attrs...)
	return nativeCleanupError(&Error{Reason: ReasonPanicked, Op: "native sink", Endpoint: ep, Detail: where + " panicked: the log has why", Err: ErrPanicked}, cleanup)
}

// releaseRecovered closes d, once, each of its steps under a recover of its
// own (releaseNative): a DROP, HW_FREE or close that panics answers as its
// failure, logged once, beside the others', never replacing a panic it runs
// after.
func releaseRecovered(d *Device, log *slog.Logger, where string) error {
	return d.releaseNative(func(r any) error { return nativePanicked(log, where, d.params.Endpoint, r) })
}

// setupPanic is a native setup's panic whose close then failed, which
// openNative raises again with that failure, so neither is lost.
type setupPanic struct {
	value   any
	cleanup error
}
