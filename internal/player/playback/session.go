package playback

import (
	"context"
	"errors"
	"fmt"
	"github.com/acoseac/1-bit-bridge/internal/player/qualification"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/alsapcm"
	"github.com/acoseac/1-bit-bridge/internal/player/binding"
	"github.com/acoseac/1-bit-bridge/internal/player/engine"
	"github.com/acoseac/1-bit-bridge/internal/player/format"
	"github.com/acoseac/1-bit-bridge/internal/player/policy"
)

// session is one playback session: the occurrences the engine handed it, in
// play order, the sinks it opened for them, and the goroutines that play
// and report them, the producer and the reporter, beside one opener a
// successor.
type session struct {
	permission *permission
	// dsdRefusal is DSD's refusal while dsdMode asks for DSD and the
	// approval did not read at the session's start (ReasonDSDApproval).
	dsdRefusal *engine.Unplayable
	b          *Backend
	id         engine.SessionID

	// ctx is the session's life: every goroutine it starts and every sink it
	// opens ends with it, at its release.
	ctx    context.Context
	cancel context.CancelFunc

	startDone chan struct{} // closed when Start returns
	down      chan struct{} // closed once the session holds nothing

	// Set by Start before anything is opened, then only read.
	ev   engine.Events
	opts engine.SessionOptions
	// released is closed once the engine has taken the session's release,
	// which may be before its Release comes (engine.StartRequest.Released);
	// nil, never closed, for a request without one.
	released <-chan struct{}

	mu            sync.Mutex
	started       bool
	releasing     bool
	nativeRelease *engine.ReleaseRequest
	finalReport   bool
	// nativeRevoked is the session's DSD stopped, and revokedFor why: the word
	// and the detail every DSD entry of the session is refused with from then
	// on (backlog B853). revokedSeq counts the causes recorded, each write of
	// revokedFor, so a revocation tells whether the cause it recorded stands
	// (round 3). All three are set by revokeDSDLocked alone.
	nativeRevoked   bool
	revokedFor      engine.Unplayable
	revokedSeq      uint64
	nativeEscalated bool
	releaseErr      error
	lateAck         bool // Release answered its context's error: the teardown acknowledges

	chain   []*occ
	writing *occ // the occurrence the producer writes, nil between occurrences
	// The reporter wakes a waiting join to recheck the measured lookahead floor.
	awaitingJudgement bool
	// Closed and renewed under mu after judgement, revocation or containment.
	judged chan struct{}
	// endAfter is the occurrence nothing follows (a Prepare with no
	// successor), 0 for none.
	endAfter engine.OccurrenceID
	ending   bool // the producer plays out the last content: Prepare answers ErrSessionEnding
	drained  bool // everything handed off has played out
	fault    *engine.Fault
	// faultErr is the typed error the site that selected faultFor, the fault
	// then, built it from (causedLocked); a refusal of that fault carries it,
	// never a later fault's (faultErrLocked, B1332).
	faultErr error
	faultFor *engine.Fault
	// decodeErr is a decode that failed after content played: the producer
	// plays out what was decoded before it, and the session faults.
	decodeErr          *engine.Fault
	faultSent, finSent bool

	// currentNative is the transport installed last native DSD or DoP
	// (installed, B782): a pause that holds no device is released after that
	// transport's 30 s, as the engine expects, whatever sink was adopted since.
	currentNative bool
	cur           *output   // the sink that plays now, nil between two transports
	outs          []*output // every sink the session opened
	// aligning is the sink the producer's call aligns, not yet current (B1227).
	aligning streamSink
	// closing counts the sinks that hold or may hold the device and are not
	// current: opening, handed over, aligned, detached or settled and not yet
	// closed (B782). A pause holding no device reports its release only once
	// none is outstanding.
	closing int
	// detached is the native sink detach took from cur while its close is
	// outstanding: a recovery or a Resume collects the cleanup its writer
	// records once cur has let it go, until detach retires it after
	// closeOutput has accounted for that cleanup (B1186).
	detached *output

	inWrite bool               // the producer is in a sink's Write, or about to be
	wctx    context.Context    // that Write's, or a converter's read's (B768)
	wcancel context.CancelFunc // which a cut that needs the producer ends
	reqs    []*cutRequest

	// dsdMonitor is the session's monitor of the effective DSD policy
	// started (startDSDMonitor), once it holds a DSD occurrence.
	dsdMonitor bool

	paused bool
	// pausedFlag is paused as a reader that may not take the session's lock
	// sees it: the probe's gate (Backend.reserveProbe), under the backend's
	// lock, which a session takes under its own and never the reverse.
	// Written with paused, under s.mu.
	pausedFlag atomic.Bool
	pauseSeq   int
	// The pause of a session that holds no device (paused between two
	// transports, or after the last frames of a sink played out): relStop
	// stops its release timer, relFired is the timer fired, relSent the
	// DeviceReleased reported.
	relStop  func() bool
	relFired bool
	relSent  bool
	between  *occ    // the producer waits, paused, to open a sink for it
	handed   *output // the sink a Resume opened for it
	// relDue is when the pause's release falls due (pausedLocked), on the
	// policy's clock (dsdNow); pauseOrigin is the engine's Pause it answers
	// (engine.PauseOrigin), which its release names (B782).
	relDue      time.Time
	pauseOrigin uint64
	// relRevoked is the current native sink a deletion revoked unwritten
	// (dropLocked) while the pause's release was unsent, relSeq and relOrigin
	// that pause: the release it holds is the pause's own (B1233).
	relRevoked *output
	relSeq     int
	relOrigin  uint64

	firstIn   chan struct{} // closed once the first frames are in the sink, or the producer gave up
	firstSent bool
	firstErr  error

	posOcc    engine.OccurrenceID
	posFrames int64
	// retired is retirement's watermark: every occurrence up to it played or
	// was dropped (IDs grow in play order), and a cut of one the chain no
	// longer holds answers that it played. One of them still opening stays
	// in the chain until its opener ends.
	retired engine.OccurrenceID

	producerDone bool
	wakeP, wakeR chan struct{}

	wg sync.WaitGroup // the producer, the reporter, the openers, and a resume's open between transports
}

// output is one sink a session opened, for one transport.
type output struct {
	occurrence     engine.OccurrenceID
	plan           *engine.NativePlan
	permission     *permission
	s              *session
	posMu          sync.Mutex
	lastPosition   alsapcm.Position
	positionFailed bool
	sink           streamSink
	native         *alsapcm.DSDSink
	adapter        *nativeStream
	nativeCancel   context.CancelFunc
	policyID       string
	transport      alsapcm.Transport
	// Under the session's lock.
	submitted   int64 // content frames handed to the sink, less those a cut dropped
	drained     bool  // a drain played everything submitted
	closed      bool  // its Close was called
	cleaned     bool  // its failed cleanup is in releaseErr (cleanedLocked)
	containDrop bool  // a containment Drop is still inside the sink
	// undecided is a native sink adopted, its decision not ended (B1233): a
	// Play waits on decided, which endUndecidedLocked closes.
	undecided bool
	decided   chan struct{}

	umu  sync.Mutex
	unit Unit // where it is open: Locate moves it at a reopen
	// admitted is the effective DSD set its DSD occurrence was admitted under
	// (B728 B7), whose identity the check after open requires of every node
	// the sink opens; nil for PCM and the harness's admission. A PCM sink a
	// converted occurrence joins takes that occurrence's set (carryDSD, B728
	// B11), so its reopens after a pause's release check the node as the
	// DAC that set was computed for: read through dsdAdmitted, under umu,
	// once the sink exists.
	admitted *dsdSet
	// opened is the identity the sink last opened (checkDSDNode), kept across
	// a pause's release: what reconciliation compares with the new set's.
	opened *policy.Identity
}

// dsdAdmitted is the set the sink's DSD was admitted under, nil for a sink
// that carries none.
func (o *output) dsdAdmitted() *dsdSet {
	o.umu.Lock()
	defer o.umu.Unlock()
	return o.admitted
}

// carryDSD records that a converted occurrence admitted under d joins the
// sink (B728 B11): a PCM sink opened for PCM checks its reopens as the DAC d
// was computed for from then on.
func (o *output) carryDSD(d *dsdSet) {
	o.umu.Lock()
	defer o.umu.Unlock()
	if o.admitted == nil {
		o.admitted = d
	}
}

// openedIdentity is the identity the sink last opened, nil before it opened
// one.
func (o *output) openedIdentity() *policy.Identity {
	o.umu.Lock()
	defer o.umu.Unlock()
	if o.opened == nil {
		return nil
	}
	id := *o.opened
	return &id
}

// setOpenedIdentity records the identity the sink opened.
func (o *output) setOpenedIdentity(id policy.Identity) {
	o.umu.Lock()
	o.opened = &id
	o.umu.Unlock()
}

// admit is the sink's check after open: the check of the unit the sink is
// opening now, at the open, at a reopen after a pause's release, and at a
// native activation, each the last step before the sink writes to the node.
// A session released since (its Release come, its life ended, or the
// engine's taking it, engine.StartRequest.Released) admits no node, which
// the sink then closes unwritten (B674 round 3). It takes no session lock:
// a sink asks it with none of its own locks held, from a goroutine that may
// be the sink's, and the fence and the life are read without one.
func (o *output) admit(n alsapcm.NodeInfo) error {
	if err := o.check(n); err != nil {
		return err
	}
	if o.s.releaseTaken() || o.s.ctx.Err() != nil {
		o.s.b.fenced("admit")
		return errReleased
	}
	return nil
}

// check is the unit's check of the node opened, and the DSD admission's: the
// effective policy's for a native, DoP or converted occurrence
// (checkDSDNode), the harness's approval's for one the approval admitted.
func (o *output) check(n alsapcm.NodeInfo) error {
	o.umu.Lock()
	u := o.unit
	o.umu.Unlock()
	if u.Admit != nil {
		if e := u.Admit(n); e != nil {
			return e
		}
	}
	if a := o.dsdAdmitted(); a != nil {
		return o.checkDSDNode(n, a)
	}
	if o.permission != nil {
		if err := o.s.b.checkPermission(o.s.ctx, o.permission, &n, edgeKey(o.transport, o.plan)); err != nil {
			return err
		}
		if a := o.s.b.cfg.Authorization; a != nil && a.ContactCheck != nil {
			for _, p := range o.permission.record.Body.Policies {
				if qualification.NativeKey(p) == edgeKey(o.transport, o.plan) {
					return a.ContactCheck(n, p, o.permission.record.Body.ManifestHash)
				}
			}
			return errors.New("approved policy missing")
		}
	}

	return nil
}

// locate is the sink's reopen locator: the binding resolved again, and the
// unit kept for the check after open that follows.
func (o *output) locate(ctx context.Context) (alsapcm.Endpoint, error) {
	u, err := o.s.b.cfg.Locator.Locate(ctx)
	if err != nil {
		return alsapcm.Endpoint{}, err
	}
	o.umu.Lock()
	o.unit = u
	o.umu.Unlock()
	return u.Endpoint, nil
}

func (o *output) unitLabel() string {
	o.umu.Lock()
	defer o.umu.Unlock()
	return o.unit.Label
}

// cutRequest is a cut the producer is to make, between two of its writes.
type cutRequest struct {
	o    *occ
	done chan cutAnswer
}

type cutAnswer struct {
	ok  bool
	err error
}

func newSession(b *Backend, id engine.SessionID) *session {
	ctx, cancel := context.WithCancel(context.Background())
	return &session{
		b: b, id: id, ctx: ctx, cancel: cancel,
		startDone: make(chan struct{}), down: make(chan struct{}), firstIn: make(chan struct{}),
		wakeP: make(chan struct{}, 1), wakeR: make(chan struct{}, 1), judged: make(chan struct{}),
	}
}

// wake pokes whoever waits on ch, once, without waiting.
func wake(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// lockHold is a goroutine's hold of the session's lock across work that can
// panic (a sink's command, the session's bookkeeping), which a deferred
// release lets go of should a panic come while it is held: the goroutine's
// recover, and the release that follows the session's fault, find the lock
// free.
type lockHold struct {
	mu   *sync.Mutex
	held bool
}

// hold is a lockHold of the session's lock, not yet taken.
func (s *session) hold() lockHold { return lockHold{mu: &s.mu} }

func (h *lockHold) lock() {
	h.mu.Lock()
	h.held = true
}

func (h *lockHold) unlock() {
	h.held = false
	h.mu.Unlock()
}

// release lets go of the lock if a panic left it held; it is deferred where
// the hold is made.
func (h *lockHold) release() {
	if h.held {
		h.unlock()
	}
}

// faulted records the session's fault after a goroutine of the session's
// panicked in where, unless a fault was recorded already, and wakes the
// producer, which writes no more, and the reporter, which reports it, so the
// engine releases the session and its device is let go as after any fault.
// It returns the error that stands for the panic, naming where and nothing
// the panic carried.
func (s *session) faulted(where string) error {
	err := fmt.Errorf("player backend: %s panicked; the bridge's log has why", where)
	s.mu.Lock()
	if s.fault == nil {
		s.fault = &engine.Fault{Reason: ReasonFailed, Detail: err.Error()}
	}
	s.endUndecidedLocked(s.cur) // a Play waiting on a decision answers the fault (B1233)
	s.mu.Unlock()
	wake(s.wakeP)
	wake(s.wakeR)
	return err
}

// revokeDSDLocked stops the session's DSD (nativeRevoked) and records why,
// the word and the detail every DSD entry of the session is refused with from
// then on (dsdRevokedLocked; backlog B853): the policy's reading that failed
// (ReasonDACUnread), a reconciliation's contained panic (ReasonFailed, the
// fault it records), an ordinary revocation (native_revoked, for its reason)
// or, on the harness's path, an authorization replaced (native_revoked). The
// first cause stands, but for the reading's failure, which stands once it
// comes, whatever came first, its detail with it, so no entry is refused with
// one cause's word and another's detail. Until B853 every cause refused an
// entry at its admission as a policy that did not read: the set did read
// after an ordinary revocation. It answers the count of the cause where it
// recorded why (revokedSeq), 0 where an earlier cause stood: who stopped the
// session's DSD is told by that, never by the cause's words, which two
// revocations may share (round 3). s.mu is held.
func (s *session) revokeDSDLocked(why engine.Unplayable) uint64 {
	s.nativeRevoked = true
	if s.revokedFor.Reason == "" || why.Reason == ReasonDACUnread {
		s.revokedFor = why
		s.revokedSeq++
		return s.revokedSeq
	}
	return 0
}

// dsdRevokedLocked is the refusal of a DSD entry of a session whose DSD was
// stopped, for the cause recorded (revokeDSDLocked), a copy of its own.
// s.mu is held.
func (s *session) dsdRevokedLocked() *engine.Unplayable {
	u := s.revokedFor
	return &u
}

// stoppedCause is the refusal o's session gives a DSD entry once its DSD was
// stopped, for the cause recorded (dsdRevokedLocked), or nil while it was not
// or for an occurrence of no session. It takes the session's lock, which its
// caller does not hold.
func (o *occ) stoppedCause() *engine.Unplayable {
	s := o.owner
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.nativeRevoked {
		return nil
	}
	return s.dsdRevokedLocked()
}

// refuseAfterSelection refuses o, whose open is under way on the harness's
// path, with u, a selector's refusal or the session's cached one, unless its
// session's DSD was stopped: then for the cause recorded (dsdRevokedLocked,
// backlog B853), asked again in the step that sets the refusal, under the
// session's lock. A revocation records its cause before it revokes the
// permission, in one step under that lock, so a selector that found the
// permission revoked, and answered no approval, finds the cause here (round 3:
// a revocation after the cause's first ask was refused as no approval, which
// refuseRevokedLocked passes over). The caller does not hold the session's
// lock.
func (o *occ) refuseAfterSelection(u *engine.Unplayable) {
	s := o.owner
	if s == nil {
		o.refused = u
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.nativeRevoked {
		o.refused = s.dsdRevokedLocked()
		return
	}
	o.refused = u
}

// recoverFault is deferred last by the producer: a panic on it is recovered,
// logged once, and is the session's fault (faulted).
func (s *session) recoverFault(where string) {
	if r := recover(); r != nil {
		s.b.logPanic(where, r)
		s.faulted(where)
	}
}

// recoverCall is deferred first by each call the engine makes into a
// session (Start, Prepare, Cut, Pause, Resume), on the engine's goroutine
// for it: a panic there is recovered, logged once, and is the session's
// fault, and the call answers with it, so the engine takes the call's
// failure and releases the session for the fault, rather than leave a
// session the panic cut short mid-change playing on.
func (s *session) recoverCall(call string, err *error) {
	if r := recover(); r != nil {
		where := "the backend's " + call
		s.b.logPanic(where, r)
		*err = s.faulted(where)
	}
}

// bound is ctx ended also by the session's release.
func (s *session) bound(ctx context.Context) (context.Context, func()) {
	c, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(s.ctx, cancel)
	return c, func() {
		stop()
		cancel()
	}
}

// call runs f, a command to a sink, on a goroutine of its own and answers
// with what it returned, or with ctx's error once ctx ends: a sink whose
// writer the kernel holds answers no command, and the engine's call must
// not wait for it. f's goroutine then outlives the call, abandoned and
// counted (Stats.Goroutines), until the kernel returns. A panic in f is
// recovered there, logged once, and is the session's fault, and the call is
// answered with it.
func (s *session) call(ctx context.Context, f func() error) (err error) {
	if sm := s.b.cfg.Seams; sm != nil && sm.SinkCall != nil {
		if after := sm.SinkCall(ctx); after != nil {
			defer func() { after(err) }()
		}
	}
	done := make(chan error, 1)
	s.b.spawn(func() {
		defer func() {
			if r := recover(); r != nil {
				s.b.logPanic("a call to a sink", r)
				done <- s.faulted("a call to a sink")
			}
		}()
		done <- f()
	})
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// newOccLocked appends an occurrence to the chain. s.mu is held.
func (s *session) newOccLocked(eo engine.Occurrence) *occ {
	o := &occ{owner: s, permission: s.permission, dsdRefusal: s.dsdRefusal, reservation: eo.Reservation, id: eo.ID, entry: eo.Entry, ref: eo.Ref, pos: len(s.chain), done: make(chan struct{})}
	s.chain = append(s.chain, o)
	return o
}

// find is the occurrence id, nil when the session never had it.
func (s *session) find(id engine.OccurrenceID) *occ {
	for _, o := range s.chain {
		if o.id == id {
			return o
		}
	}
	return nil
}

// followingLocked is the first occurrence after o that is not dropped.
func (s *session) followingLocked(o *occ) *occ {
	for _, x := range s.chain[o.pos+1:] {
		if !x.dropped {
			return x
		}
	}
	return nil
}

// predecessorLocked is the last occurrence before o that is not dropped.
func (s *session) predecessorLocked(o *occ) *occ {
	for i := o.pos - 1; i >= 0; i-- {
		if x := s.chain[i]; !x.dropped {
			return x
		}
	}
	return nil
}

// tailLocked is the last occurrence not dropped.
func (s *session) tailLocked() *occ {
	for i := len(s.chain) - 1; i >= 0; i-- {
		if x := s.chain[i]; !x.dropped {
			return x
		}
	}
	return nil
}

// start is Start.
func (s *session) start(ctx context.Context, req engine.StartRequest) (err error) {
	defer s.recoverCall("start", &err)
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return fmt.Errorf("player backend: session %d started twice", s.id)
	}
	s.started = true
	s.ev, s.opts, s.released = req.Events, req.Options, req.Released
	if s.releasedLocked() {
		req.First.Reservation.ReleaseBackend()
		came := s.releasing
		s.mu.Unlock()
		close(s.startDone)
		if came {
			// Its release came first and holds nothing: this Start acquires
			// nothing either.
			s.b.letGo(s, true)
		} else {
			// The engine took its release before this Start began, and the
			// Release is still to come, to this record: nothing is acquired,
			// not the device, the content or a decoder (B674 round 3).
			s.b.fenced("start")
		}
		return errReleased
	}
	first := s.newOccLocked(req.First)
	first.from, first.seek, first.fromSeconds = req.From, req.Seek, req.FromSeconds
	first.leading = true
	s.mu.Unlock()
	defer close(s.startDone)
	s.b.holding(s.id)
	if err := s.b.hold(ctx, s); err != nil {
		return err
	}
	cctx, stop := s.bound(ctx)
	defer stop()
	if s.b.cfg.Authorization != nil {
		p, e := s.b.readPermission(cctx)
		s.mu.Lock()
		if s.nativeRevoked && p != nil {
			p.revoked.Store(true)
		}
		if e != nil {
			p = nil
			if !errors.Is(e, errDSDOff) {
				s.dsdRefusal = &engine.Unplayable{Reason: ReasonDSDApproval, Detail: approvalDetail(e)}
			}
		}
		// Session admission never publishes capabilities. The supervisor owns epochs.
		if p != nil {
			p.generation = s.b.Policy().Generation
		}
		s.permission = p
		first.permission, first.dsdRefusal = p, s.dsdRefusal
		s.mu.Unlock()
		s.monitorPermission()
	}
	s.b.open(cctx, first)
	s.b.opened(first)
	// Admitted under a set a refresh may have replaced while its first chunk
	// was read, which no reconciliation reaches while the open is under way:
	// admitted again under the set published now, in the step that ends the
	// open, as a successor is (openSuccessor), so the activation's check finds
	// it under that set and a reconciliation after it judges it (B728 B7, round
	// 2). Once its done is closed, reconciliation repoints its set and a
	// revocation refuses it, under this lock, so what decides the DSD monitor
	// and the open's refusal is read in that step too (round 3). A revocation
	// that came while it opened, which passed over it, refuses it first, for
	// the cause recorded, the set unchanged or not (B853 round 2): until then
	// the Start reported its plan and failed at the native open.
	s.mu.Lock()
	s.refuseRevokedLocked(first)
	s.readmitDSDLocked(first)
	if first.seek.Kind != 0 && first.converts() {
		// A seek's continuation the set now converts: the player positions
		// converted DSD at no frame, its own start included (B1275).
		first.fromErr = errors.New("a seek's continuation would be DSD converted to PCM, which the player does not position in time")
	}
	if first.fromErr == nil {
		s.makeConverterLocked(first)
	}
	close(first.done)
	monitor, refused := first.admitted != nil && first.refused == nil && first.fromErr == nil, first.refused
	if refused != nil {
		first.dropped = true
	}
	s.mu.Unlock()
	if monitor {
		s.startDSDMonitor()
	}
	if refused != nil {
		u := *refused
		return &u
	}
	if first.fromErr != nil {
		// A seek's target the content does not take: the Start fails, and the
		// entry is no skip (engine.StartRequest.From).
		return fmt.Errorf("player backend: the session could not start its occurrence at frame %d: %w", first.from, first.fromErr)
	}
	if first.plan == nil {
		if first.conv == nil {
			// PCM's packing: the one the unit took last, or the table's first.
			// A converted occurrence's is its plan's (makeConverterLocked).
			first.transport = transportFor(first.pcm.RateHz, first.pcm.ValidBits, s.b.preferred(first.pcm.RateHz, first.pcm.ValidBits))
		}
		// The first occurrence's Details, before Start answers, so a seek
		// that comes while the session starts knows the content's rate and
		// length, and that DSD converted to PCM is DSD (engine.DetailsEvents,
		// B674; B728 B11); the reporter reports them no more.
		if de, ok := s.ev.(engine.DetailsEvents); ok {
			s.mu.Lock()
			first.repDetails = true
			d := first.details()
			s.mu.Unlock()
			de.Details(s.id, first.id, d)
		}
	}
	if ev, ok := s.ev.(engine.NativePlanEvents); ok && first.plan != nil {
		ev.NativePlan(s.id, first.id, *first.plan)
	}
	if de, ok := s.ev.(engine.DetailsEvents); ok && first.plan != nil {
		// A native or DoP one's Details after its plan, as PCM's (B1275).
		s.mu.Lock()
		first.repDetails = true
		d := first.details()
		s.mu.Unlock()
		de.Details(s.id, first.id, d)
	}
	out, err := s.openOutput(cctx, first)
	if err != nil {
		if errors.Is(err, errReleased) {
			// Released before the open, or at its check after open, which
			// closed the node unwritten (B674 round 3).
			return errReleased
		}
		var te *transportError
		if errors.As(err, &te) {
			return &engine.Unplayable{Reason: ReasonTransport, Detail: te.Error()}
		}
		return fmt.Errorf("player backend: the device could not be opened: %w", deviceCause(err))
	}
	s.mu.Lock()
	if s.releasedLocked() {
		// The release came while the device opened, or the engine took it
		// (a Stop) and its call has not come yet: what was opened is closed
		// at once, never written to. This is where Start decides to write:
		// past it the producer starts and gives the sink the first chunk
		// (B674 round 2).
		s.mu.Unlock()
		s.closeOutput(out)
		s.b.fenced("adopt")
		return errReleased
	}
	s.cur = out
	first.out, first.start, first.transport = out, 0, out.transport
	first.claimed = true
	s.writing = first
	s.mu.Unlock()
	err = s.activateOutput(cctx, first, out)
	s.mu.Lock()
	first.claimed = false
	f := s.fault
	s.mu.Unlock()
	if f != nil && f.Reason == "native_revoked" {
		why := fmt.Sprintf("player backend: the session's DSD was revoked as its first occurrence's sink activated (%s: %s)", f.Reason, f.Detail)
		if err != nil {
			return fmt.Errorf("%s: %w", why, err)
		}
		return errors.New(why)
	}
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.wg.Add(2)
	s.mu.Unlock()
	s.b.spawn(func() {
		defer s.wg.Done()
		defer s.recoverFault("the producer")
		s.produce()
	})
	s.b.spawn(func() {
		defer s.wg.Done()
		defer s.recoverReporter()
		s.report()
	})
	select {
	case <-s.firstIn:
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.firstErr
	case <-cctx.Done():
		return cctx.Err()
	}
}

// abandon is a Start that gave its wait for the configuration lease up
// (admitStart), for why: its release taken, or its context ended. It
// acquires nothing, and leaves its session's record as a Start whose release
// came first leaves it (start): its occurrence's reservation let go, its
// Start done, and the record let go here when its Release came first, or by
// the teardown of the Release still to come, which a Start this record shows
// as started makes run. So an abandoned Start meets its Release in either
// order and leaves no record behind, which would refuse every later choice's
// write as playback_not_stopped (B728 B9 PR 2).
func (s *session) abandon(req engine.StartRequest, why error) error {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return fmt.Errorf("player backend: session %d started twice", s.id)
	}
	s.started = true
	s.ev, s.opts, s.released = req.Events, req.Options, req.Released
	came := s.releasing
	s.mu.Unlock()
	req.First.Reservation.ReleaseBackend()
	close(s.startDone)
	switch {
	case came:
		s.b.letGo(s, true)
	case s.releaseTaken():
		s.b.fenced("start")
	}
	return why
}

// releaseTaken reports whether the engine has taken the session's release
// (engine.StartRequest.Released), whether or not its Release has come. It
// takes no lock: released is set once, by Start under s.mu, before anything
// that asks it is started.
func (s *session) releaseTaken() bool {
	select {
	case <-s.released:
		return true
	default:
		return false
	}
}

// releasedLocked reports whether the session is released: its Release came
// (releasing), or the engine took it before that (releaseTaken). Every step
// that would acquire, open, adopt, resume or write asks it, under the lock
// the step decides under, and refuses (B674 round 3). s.mu is held.
func (s *session) releasedLocked() bool { return s.releasing || s.releaseTaken() }

// isReleased is releasedLocked under the session's lock.
func (s *session) isReleased() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.releasedLocked()
}

// signalFirst tells Start its first frames are in the sink (err nil), or
// that the producer will put none there.
func (s *session) signalFirst(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.firstSent {
		return
	}
	s.firstSent, s.firstErr = true, err
	close(s.firstIn)
}

// transportError is a DAC that took none of a transport's packings.
type transportError struct {
	rate, bits int
	formats    []string
	err        error
}

func (e *transportError) Error() string {
	return fmt.Sprintf("the DAC takes %d-bit PCM at %d Hz in none of %s: %v", e.bits, e.rate, strings.Join(e.formats, ", "), e.err)
}

func (e *transportError) Unwrap() error { return e.err }

// openOutput locates the bound unit and opens a sink on it for o's rate and
// depth, offering the packings in their order (formatsFor) and keeping the
// one the DAC took. The sink's Admit is the unit's check after open, and
// its Locate finds the unit again at a reopen. A DAC that refuses every
// packing is a transportError; any other refusal (busy, the check after
// open, the unit not located) is returned as it is.
func (s *session) openOutput(ctx context.Context, o *occ) (*output, error) {
	if o.plan != nil {
		out, err := s.openNativeOutput(ctx, o)
		if errors.Is(err, alsapcm.ErrReleaseUnconfirmed) && !errors.Is(err, alsapcm.ErrPanicked) {
			// A node refused and its close unconfirmed, with no panic: the
			// device is fenced as after a panicked one (openNativeOutput),
			// before the open's claim is let go (B782).
			s.mu.Lock()
			s.releaseErr = errors.Join(s.releaseErr, engine.ErrReleaseUnconfirmed, err)
			s.mu.Unlock()
		}
		return out, err
	}
	u, err := s.b.cfg.Locator.Locate(ctx)
	if err != nil {
		return nil, err
	}
	rate, bits := o.pcm.RateHz, o.pcm.ValidBits
	te := &transportError{rate: rate, bits: bits}
	formats := s.b.formatsFor(rate, bits)
	var admitted *dsdSet
	if o.conv != nil {
		// A converted occurrence opens in its plan's packing alone (B728 B11;
		// the design's section 4.3), never one the cache offers first or
		// another of the table's, and its node is checked as the DAC the set
		// was computed for (checkDSDNode), at the open and at every reopen.
		formats = []format.ALSAFormat{o.transport.Format}
		s.mu.Lock()
		admitted = o.admitted
		s.mu.Unlock()
	}
	for _, f := range formats {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if s.isReleased() {
			// The session was released while the unit was located, or the
			// content before it opened: nothing is opened (B674 round 3). A
			// node opened past here is refused at its check after open
			// (output.admit), and one adopted, by its caller.
			s.b.fenced("open")
			return nil, errReleased
		}
		transport := transportFor(rate, bits, f)
		if err := s.b.checkEdge(transport, nil, nil); err != nil {
			return nil, err
		}
		out := &output{occurrence: o.id, s: s, transport: transport, unit: u, admitted: admitted}
		sink, err := s.b.cfg.OpenSink(s.ctx, alsapcm.SinkConfig{
			Endpoint: u.Endpoint, Transport: out.transport, Pause: alsapcm.PauseAuto,
			ReleaseAfter: s.opts.PauseRelease, Admit: out.admit, Locate: out.locate, Log: s.b.log,
		})
		if err == nil {
			out.sink = sink
			// Own it before any observer can panic. Start, the producer and
			// a resume are joined before teardown reads this list.
			s.mu.Lock()
			s.outs = append(s.outs, out)
			s.mu.Unlock()
			if o.conv == nil {
				// The packings a PCM track took are PCM's to offer first; a
				// conversion's is its plan's, never remembered for PCM.
				s.b.remember(rate, bits, f)
			}
			s.b.notify(Note{Session: s.id, Occurrence: out.occurrence, output: out, Kind: NoteOpened, Params: sink.Params(), Transport: out.transport, Unit: u.Label})
			return out, nil
		}
		switch alsapcm.ReasonOf(err) {
		case alsapcm.ReasonNotSupported, alsapcm.ReasonMismatch:
			if o.conv == nil {
				s.b.forget(rate, bits, f)
			}
			te.formats, te.err = append(te.formats, string(f)), err
			continue
		}
		return nil, err
	}
	return nil, te
}

// closeOutput closes out's sink, once, and says so. A sink whose writer the
// kernel holds in a call never returns from Close: the goroutine closing it
// is then abandoned.
func (s *session) closeOutput(out *output) {
	s.mu.Lock()
	if out.closed {
		s.mu.Unlock()
		return
	}
	out.closed = true
	s.mu.Unlock()
	err := out.sink.Close()
	if out.native != nil {
		// Its result and its cleanup's in one hold, before its life ends: a
		// Resume between the two answered the fault without the cleanup (B1186).
		res := out.native.Result()
		s.mu.Lock()
		if res != nil && s.fault == nil {
			s.causedLocked(&engine.Fault{Reason: faultReason(res), Detail: res.Error()}, res)
		}
		s.cleanedLocked(out, err)
		s.mu.Unlock()
	}
	if out.nativeCancel != nil {
		out.nativeCancel()
	}
	s.b.notify(Note{Session: s.id, Occurrence: out.occurrence, output: out, Kind: NoteClosed, Params: out.sink.Params(), Transport: out.transport, Unit: out.unitLabel()})
}

// cleanedLocked joins out's failed cleanup to releaseErr with
// engine.ErrReleaseUnconfirmed, its first alone, whoever meets it first
// (closeOutput, the teardown's recovery, the reporter, a Resume; B1186). A
// native output whose writer's result is a panic puts that panic, the
// *alsapcm.Error ReasonOf reads there, once ahead of its cleanup, unless the
// cleanup holds that same value (a close that panicked): compared by identity,
// e a pointer and *alsapcm.Error without an Is method, never by ErrPanicked;
// never the whole result, which holds the close the cleanup holds (B1233).
// s.mu is held.
func (s *session) cleanedLocked(out *output, err error) {
	if err != nil && !out.cleaned {
		out.cleaned = true
		var panicked error
		if e := (*alsapcm.Error)(nil); out.native != nil && errors.As(out.native.Result(), &e) && e.Reason == alsapcm.ReasonPanicked && !errors.Is(err, e) {
			panicked = e
		}
		s.releaseErr = errors.Join(s.releaseErr, panicked, engine.ErrReleaseUnconfirmed, err)
	}
}

// currentCleanedLocked publishes the cleanup the current native sink has
// recorded, and the detached one's whose close is outstanding, its writer
// ended or not, its close claimed or not, never waiting for Done (B1186).
// s.mu is held.
func (s *session) currentCleanedLocked() {
	for _, c := range [...]*output{s.cur, s.detached} {
		if c != nil && c.native != nil {
			s.cleanedLocked(c, c.native.CleanupResult())
		}
	}
}

// endUndecidedLocked ends out's undecided state, once, a nil out or one not
// undecided left as it is: a Play waiting on its decision goes on (B1233).
// s.mu is held.
func (s *session) endUndecidedLocked(out *output) {
	if out != nil && out.undecided {
		out.undecided = false
		close(out.decided)
	}
}

// drainOutput has out play everything submitted. A paused sink holds what
// it was given, so a drain it refuses for its pause waits for the resume,
// asking again when its state has changed since the refusal. The drain is
// a call (call): a sink whose writer the kernel holds answers no command,
// and the producer leaves at the session's release all the same.
func (s *session) drainOutput(out *output) error {
	for {
		changed := out.sink.Changed()
		err := s.call(s.ctx, func() error { return out.sink.Drain(s.ctx) })
		switch {
		case err == nil:
			return nil
		case alsapcm.ReasonOf(err) == alsapcm.ReasonBadState:
			st := out.position().State
			select {
			case <-changed:
				continue
			default:
			}
			if st != alsapcm.SinkPaused && st != alsapcm.SinkReleased {
				return err
			}
			select {
			case <-changed:
			case <-s.ctx.Done():
				return s.ctx.Err()
			}
		default:
			return err
		}
	}
}

// prepare is Prepare.
func (s *session) prepare(ctx context.Context, after engine.OccurrenceID, next *engine.Occurrence) (err error) {
	owned := false
	defer func() {
		if next != nil && !owned {
			next.Reservation.ReleaseBackend()
		}
	}()

	defer s.recoverCall("prepare", &err)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.callableLocked(); err != nil {
		return err
	}
	if s.ending || s.drained || s.fault != nil || s.decodeErr != nil {
		return engine.ErrSessionEnding
	}
	a := s.find(after)
	if a == nil || a.dropped {
		return fmt.Errorf("player backend: occurrence %d is not one session %d plays", after, s.id)
	}
	if f := s.followingLocked(a); f != nil {
		ok, err := s.cutFromLocked(ctx, f)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("player backend: occurrence %d's frames have been or will be played, so nothing replaces it", f.id)
		}
		if err := s.callableLocked(); err != nil {
			return err
		}
		if s.ending || a.dropped {
			return engine.ErrSessionEnding
		}
	}
	if next == nil {
		s.endAfter = a.id
	} else {
		s.endAfter = 0
		o := s.newOccLocked(*next)
		owned = true
		octx, cancel := context.WithCancel(s.ctx)
		o.cancel = cancel
		s.wg.Add(1)
		s.b.spawn(func() {
			defer s.wg.Done()
			defer s.recoverOpener(o)
			s.openSuccessor(octx, o)
		})
	}
	wake(s.wakeP)
	return nil
}

// callableLocked refuses a call to a session being released.
func (s *session) callableLocked() error {
	if s.releasing {
		return errReleased
	}
	return nil
}

// openSuccessor opens o, a successor, on its own goroutine, and decides
// how it follows the occurrence before it: gaplessly when its transport is
// that occurrence's sink's, the packing it would take included; otherwise
// the producer drains that sink, closes it and opens one for o, an honest
// gap. The reporter reports Prepared or Refused.
func (s *session) openSuccessor(ctx context.Context, o *occ) {
	defer o.cancel()
	s.b.open(ctx, o)
	s.b.opened(o)
	s.mu.Lock()
	monitor := false
	defer func() {
		close(o.done)
		s.mu.Unlock()
		if monitor {
			s.startDSDMonitor()
		}
		wake(s.wakeP)
		wake(s.wakeR)
	}()
	// Admitted before the session's DSD stopped: refused for the cause
	// recorded, as its admission would refuse it now (B853), before its
	// readmission, so a set a refresh published meanwhile never refuses it in
	// the cause's place (round 2). Admitted under a set a refresh has replaced
	// since, which no reconciliation reaches while the open is under way:
	// admitted again under the set published now, before its Prepared is
	// reported (B728 B7), and its converter made for the plan it is admitted
	// under (B11).
	s.refuseRevokedLocked(o)
	s.readmitDSDLocked(o)
	s.makeConverterLocked(o)
	monitor = o.admitted != nil && o.refused == nil && !o.dropped
	if o.dropped {
		// Dropped while it opened: nothing of it plays or is reported, and
		// it leaves the chain with its opener, which retirement passed over
		// while the open was under way.
		s.closeOcc(o)
		s.removeLocked(o)
		return
	}
	if o.refused != nil {
		o.dropped = true
		s.closeOcc(o)
		return
	}
	rate, bits := o.pcm.RateHz, o.pcm.ValidBits
	var before alsapcm.Transport
	if p := s.predecessorLocked(o); p != nil {
		before = p.transport
		if p.out != nil {
			before = p.out.transport
		}
	}
	if o.plan == nil && o.conv == nil {
		// PCM takes the packing of the sink before it at its rate and depth,
		// so it follows gaplessly, or the one the unit took last. A converted
		// occurrence's transport is its plan's packing, whatever the sink
		// before it holds (B728 B11).
		f := s.b.preferred(rate, bits)
		if before.RateHz == rate && before.ValidBits == bits {
			f = before.Format
		}
		o.transport = transportFor(rate, bits, f)
	}
	j := before.Join(o.transport)
	o.join = engine.Join{Gapless: j.Gapless, Differs: j.Differs}
}

// recoverOpener is deferred last by a successor's opener: a panic on it is
// recovered, logged once, and is the session's fault. An open the panic cut
// short is still the opener's to finish: the occurrence is dropped, what the
// open had opened is closed, and its open counts as done, so nothing waits
// on it.
func (s *session) recoverOpener(o *occ) {
	r := recover()
	if r == nil {
		return
	}
	const where = "a successor's opener"
	s.b.logPanic(where, r)
	s.mu.Lock()
	if !o.opened() {
		o.dropped = true
		s.closeOcc(o)
		close(o.done)
	}
	s.mu.Unlock()
	s.faulted(where)
}

// cut is Cut.
func (s *session) cut(ctx context.Context, from engine.OccurrenceID) (ok bool, err error) {
	defer s.recoverCall("cut", &err)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.callableLocked(); err != nil {
		return false, err
	}
	if s.releaseTaken() {
		// A Cut the engine asked before it took the session's release, come
		// after: the session cuts nothing (B674 round 3). It opens and writes
		// nothing either way; Prepare and Pause, which share callableLocked,
		// open no sink and write nothing, and keep it alone.
		s.b.fenced("cut")
		return false, errReleased
	}
	o := s.find(from)
	switch {
	case o == nil && from <= s.retired:
		// Retired: played, its frames long past cutting.
		return false, nil
	case o == nil:
		// Never handed to this session: nothing of it plays.
		return true, nil
	}
	return s.cutFromLocked(ctx, o)
}

// cutFromLocked drops o and everything after it, cutting their frames from
// the sink where they are, and reports whether it could: false once a frame
// of o has been or will be played. Frames in the sink are cut at o's first
// frame (alsapcm.Sink.Cut), which only the producer side may do: here when
// the producer is not in a Write, and otherwise by the producer, whose Write
// or converter's read (B768) the request ends at once. An o whose first bits went into its
// predecessor's join window (B728 B11) is cut by the producer alone, through
// that window (windowCutLocked), whether or not any frame of its own is in a
// sink: the engine replaces such a successor through Prepare while it has
// submitted nothing, and its onset is in the window all the same. s.mu is
// held, and let go while the producer answers.
func (s *session) cutFromLocked(ctx context.Context, o *occ) (bool, error) {
	switch {
	case o.dropped:
		return true, nil
	case o.crossed:
		return false, nil
	case o.inWindowLocked():
		// Its first bits are in its predecessor's join window (B728 B11),
		// whatever its own frames: the window is taken back and computed
		// again, which the producer alone can do, between two of its steps
		// (serveLocked). Not while it plays out the last content or once it
		// is done: the window can be submitted no more, and the cut is late.
		if s.producerDone || s.ending {
			return false, nil
		}
	case o.written == 0 && (s.writing != o || !s.inWrite):
		s.dropLocked(o)
		return true, nil
	case !s.inWrite || s.producerDone:
		return s.sinkCutLocked(o)
	}
	r := &cutRequest{o: o, done: make(chan cutAnswer, 1)}
	s.reqs = append(s.reqs, r)
	if s.wcancel != nil {
		s.wcancel()
	}
	window := o.inWindowLocked()
	s.mu.Unlock()
	wake(s.wakeP)
	if window {
		s.b.converting("cut", o.id)
	}
	var a cutAnswer
	select {
	case a = <-r.done:
	case <-ctx.Done():
		a = cutAnswer{err: ctx.Err()}
	}
	s.mu.Lock()
	return a.ok, a.err
}

// sinkCutLocked cuts o's frames from its sink, the producer side free: true
// and o dropped with everything after it when none of them has reached the
// kernel, false and nothing dropped otherwise. A sink played out, or
// closed, has played o: false.
func (s *session) sinkCutLocked(o *occ) (bool, error) {
	switch {
	case o.dropped:
		return true, nil
	case o.crossed:
		return false, nil
	case o.out == nil:
		s.dropLocked(o)
		return true, nil
	case o.out != s.cur || o.out.drained || o.out.closed:
		return false, nil
	}
	ok, err := o.out.sink.Cut(o.start)
	if err != nil || !ok {
		return false, err
	}
	o.out.submitted = o.start
	s.dropLocked(o)
	return true, nil
}

// dropLocked marks o and everything after it dropped: an open under way is
// cancelled and closes what it opened itself; one finished and not taken is
// closed here; the occurrence the producer writes is the producer's to
// close. An end named after a dropped occurrence goes with it: the content
// before o has no successor until the next Prepare.
func (s *session) dropLocked(o *occ) {
	for _, x := range s.chain[o.pos:] {
		if x.dropped {
			continue
		}
		x.dropped = true
		// A newly installed native output can be in activation admission while
		// deletion wins here. Revoke before that admission returns, including
		// its prefill; a later replacement must open its own inert output.
		if x.out != nil && x.out.native != nil && x.start == 0 && x.out.submitted == 0 {
			x.out.native.Revoke()
			x.out.drained = true
			s.endUndecidedLocked(x.out) // a Play waiting on its decision goes on (B1233)
			if x.out == s.cur && s.paused && !s.relSent {
				s.relRevoked, s.relSeq, s.relOrigin = x.out, s.pauseSeq, s.pauseOrigin
			}
		}
		if x.cancel != nil {
			x.cancel()
		}
		if x.opened() && x != s.writing {
			s.closeOcc(x)
		}
		if s.endAfter == x.id {
			s.endAfter = 0
		}
	}
	wake(s.wakeP)
	wake(s.wakeR)
}

// retireLocked lets go of what has played, so a session that plays for
// hours holds only what it still reports: the occurrences before heard,
// the last one the played content crossed, once every event of theirs is
// reported, and the sinks closed that nothing left refers to, each holding
// a ring of up to megabytes. Every occurrence before heard has played or
// was dropped; a cut of one answers that it played (cut). An occurrence
// whose open is under way (a successor dropped while its opener still
// reads, which a read on a mount that hangs may do for the session's life)
// is its opener's until the open ends: the fields the open sets, its
// refusal among them, are written outside the session's lock, and what it
// opened is the opener's to close. Retirement passes over it, reading none
// of them, and retires the others, so it holds back nothing else; it
// leaves the chain with its opener (openSuccessor). A retired occurrence's
// budget slot goes once its source is closed too (releaseBackend). s.mu is held.
func (s *session) retireLocked(heard *occ) {
	if heard == nil || heard.pos == 0 {
		return
	}
	n := heard.pos
	for _, o := range s.chain[:n] {
		if !o.opened() {
			continue
		}
		if o == s.writing || o == s.between || !(o.crossed || o.dropped) || (o.refused != nil && !o.repRefused) {
			return
		}
	}
	// The watermark only rises: the last occurrence before heard can be one
	// whose open is under way, passed over and kept, and a later step that
	// hears the same occurrence passes over it again.
	s.retired = max(s.retired, s.chain[n-1].id)
	kept := 0
	for i, o := range s.chain {
		if i < n && o.opened() {
			// A converted occurrence kept open past its end for its join
			// window (B728 B11) is let go of here, the successor in its window
			// heard: no cut of it can reach the window now. Every other one is
			// closed already.
			s.closeOcc(o)
			if c := o.cont; c != nil {
				c.contPred, o.cont = nil, nil
			}
			releaseBackend(o)
			continue
		}
		o.pos = kept
		s.chain[kept] = o
		kept++
	}
	clear(s.chain[kept:])
	s.chain = s.chain[:kept]
	keep := s.outs[:0]
	for _, out := range s.outs {
		if !out.closed || out == s.cur || out == s.handed || s.refersLocked(out) {
			keep = append(keep, out)
		}
	}
	clear(s.outs[len(keep):])
	s.outs = keep
}

// removeLocked takes o, which nothing plays or reports, out of the chain.
// s.mu is held.
func (s *session) removeLocked(o *occ) {
	if o.pos >= len(s.chain) || s.chain[o.pos] != o {
		return
	}
	releaseBackend(o)
	s.chain = slices.Delete(s.chain, o.pos, o.pos+1)
	for i := o.pos; i < len(s.chain); i++ {
		s.chain[i].pos = i
	}
}

// refersLocked reports whether an occurrence the session holds wrote to
// out. s.mu is held.
func (s *session) refersLocked(out *output) bool {
	for _, o := range s.chain {
		if o.out == out {
			return true
		}
	}
	return false
}

// pause is Pause. It acts on the transport current when it decides. A sink
// playing out its last frames takes no pause, and one that has played them
// out holds no device; by the time it has refused, the producer may have
// opened the next transport's sink and started it, which the next turn
// pauses. With no sink to pause, or the one that refused still current, the
// session pauses with no device, recorded in the critical section that read
// the transport, so a sink the producer opens after it takes the pause
// before a frame.
func (s *session) pause(ctx context.Context) (err error) {
	defer s.recoverCall("pause", &err)
	l := s.hold()
	defer l.release()
	var refused *output
	origin := engine.PauseOrigin(ctx)
	for {
		l.lock()
		if err := s.callableLocked(); err != nil {
			l.unlock()
			return err
		}
		out := s.cur
		if out != nil && (out.drained || out.closed) {
			out = nil
		}
		if out == nil || out == refused {
			err := s.pausedLocked(true)
			if err == nil {
				s.pauseOrigin = origin
			}
			l.unlock()
			return err
		}
		if out.undecided {
			// Adopted, its decision not ended: no command reaches it, and it holds
			// the pause through HoldAgain, under this lock (B1233).
			err := ctx.Err()
			if err == nil {
				if err = s.pausedLocked(false); err == nil {
					out.native.HoldAgain()
					s.pauseOrigin = origin
				}
			}
			l.unlock()
			return err
		}
		l.unlock()
		err := s.call(ctx, func() error { return out.pause(ctx) })
		if err == nil {
			l.lock()
			if s.cur == out && !out.drained && !out.closed {
				err := s.pausedLocked(false)
				if err == nil {
					s.pauseOrigin = origin
				}
				l.unlock()
				return err
			}
			// The sink that paused holds the session's pause no more (B782):
			// the next turn pauses the sink current now, or none.
			l.unlock()
			continue
		}
		// Anything but a sink playing out its last frames or done with them is
		// the pause's refusal.
		st := out.position().State
		if !(st == alsapcm.SinkDraining && alsapcm.ReasonOf(err) == alsapcm.ReasonBadState) && st != alsapcm.SinkStopped {
			return err
		}
		s.b.pauseRefused()
		refused = out
	}
}

// pausedLocked records a pause and the instant its release falls due, the
// pause release of the transport installed last (30 s for native DSD and
// DoP) from now (B782); one that holds no device arms the release it reports
// then, as a sink's own would.
func (s *session) pausedLocked(noDevice bool) error {
	if s.stopReleaseLocked() {
		return s.faultErrLocked()
	}
	s.paused = true
	s.pausedFlag.Store(true)
	s.pauseSeq++
	s.relSent, s.relFired, s.relRevoked = false, false, nil
	delay := s.opts.PauseRelease
	if s.currentNative {
		delay = 30 * time.Second
	}
	now := s.b.dsdNow()
	s.relDue = now.Add(delay)
	if noDevice {
		s.armReleaseLocked(now)
		if pcm, ok := s.aligning.(*alsapcm.Sink); ok {
			pcm.HoldAgain() // no command of this pause reaches it (B1227)
		}
	}
	return nil
}

// armReleaseLocked arms the release a pause that holds no device reports at
// the pause's due instant (relDue), or makes it due at once where that has
// passed: a detach arms what is left of the pause's interval, never a fresh
// one (B782). now is the policy's clock read once by the caller. s.mu is
// held.
func (s *session) armReleaseLocked(now time.Time) {
	seq := s.pauseSeq
	left := s.relDue.Sub(now)
	if left <= 0 {
		s.relFired = true
		wake(s.wakeR)
		return
	}
	s.relStop = s.b.cfg.AfterFunc(left, func() {
		s.mu.Lock()
		if s.paused && s.pauseSeq == seq {
			s.relFired = true
		}
		s.mu.Unlock()
		wake(s.wakeR)
	})
}

// stopReleaseLocked forgets the timer's stop before calling it. Its panic
// is recovered here, under the session's lock. It reports that panic so a
// command returns the recorded fault; teardown ignores it and goes on.
// No caller can try that same stop again.
func (s *session) stopReleaseLocked() (panicked bool) {
	stop := s.relStop
	s.relStop = nil
	if stop == nil {
		return false
	}
	defer func() {
		if r := recover(); r != nil {
			panicked = true
			s.b.logPanic("the pause release timer's stop", r)
			if s.fault == nil {
				s.fault = &engine.Fault{Reason: ReasonFailed, Detail: "player backend: the pause release timer's stop panicked; the bridge's log has why"}
			}
			wake(s.wakeP)
			wake(s.wakeR)
		}
	}()
	stop()
	return false
}

// unpausedLocked records a resume.
func (s *session) unpausedLocked() error {
	s.stopReleaseLocked()
	if s.fault != nil {
		return s.faultErrLocked()
	}
	s.paused = false
	s.pausedFlag.Store(false)
	s.relSent, s.relFired, s.pauseOrigin, s.relRevoked = false, false, 0, nil
	return nil
}

// ResumeError is a resume the backend refused: the session stays paused,
// and Code says why (busy, wrong_device, not_located, no_device,
// permission_denied, transport_not_supported or device_error).
type ResumeError struct {
	Code string
	Err  error
}

// resumeCodes says what each code means to a person.
var resumeCodes = map[string]string{
	"busy":                    "another process holds the device (MPD, say)",
	"wrong_device":            "the check after open refused the node opened: it is not the bound unit",
	"not_located":             "the binding names no unit now",
	"no_device":               "the device's node is not there",
	"permission_denied":       "this process may not open the device",
	"transport_not_supported": "the DAC does not take the content's transport",
	"device_error":            "the device could not be opened again",
}

func (e *ResumeError) Error() string {
	return fmt.Sprintf("player: the resume was refused, and the session stays paused: %s: %s: %v", e.Code, resumeCodes[e.Code], e.Err)
}

func (e *ResumeError) Unwrap() error { return e.Err }

// resumeError types a refused reopen.
func resumeError(err error) error {
	code := "device_error"
	var ue *UnitError
	var te *transportError
	switch {
	case errors.As(err, &ue):
		code = "not_located"
	case errors.As(err, &te):
		code = "transport_not_supported"
	default:
		switch alsapcm.ReasonOf(err) {
		case alsapcm.ReasonBusy:
			code = "busy"
		case alsapcm.ReasonWrongDevice:
			code = "wrong_device"
		case alsapcm.ReasonNotLocated:
			code = "not_located"
		case alsapcm.ReasonNoDevice, alsapcm.ReasonNotPCM:
			code = "no_device"
		case alsapcm.ReasonPermission:
			code = "permission_denied"
		}
	}
	return &ResumeError{Code: code, Err: deviceCause(err)}
}

// deviceCause is err with the engine's sentinel for its cause beside it in
// its chain when alsapcm refused an open of the node, at a session's start
// or at a resume's reopen: engine.ErrDeviceBusy when another process holds
// the node (alsapcm.ReasonBusy, B470 PR 5b), engine.ErrDeviceDenied when this
// process may not open it (alsapcm.ReasonPermission, EACCES or EPERM, B676);
// err unchanged otherwise. The engine knows either cause by its sentinel
// alone, so each is mapped from alsapcm's own error, never from this
// package's codes (a ResumeError's "busy" or "permission_denied") or from any
// error's text. Its text is err's.
func deviceCause(err error) error {
	var cause error
	switch alsapcm.ReasonOf(err) {
	case alsapcm.ReasonBusy:
		cause = engine.ErrDeviceBusy
	case alsapcm.ReasonPermission:
		cause = engine.ErrDeviceDenied
	default:
		return err
	}
	return &causeError{err: err, cause: cause}
}

// causeError is err with a cause of its own beside it in its chain, its words
// err's alone: a refused open with the engine's sentinel for its cause
// (deviceCause), a Resume's selected refusal with the failed cleanup its own
// open's close left (B1186), or a fault's words with the typed error its site
// built the fault from (faultErrLocked, B1332).
type causeError struct{ err, cause error }

func (e *causeError) Error() string { return e.err.Error() }

func (e *causeError) Unwrap() []error { return []error{e.err, e.cause} }

// causedLocked selects f as the session's fault, built from err, the typed
// error its site read (a sink's result, an open's refusal), recorded for f
// alone (B1332). s.mu is held.
func (s *session) causedLocked(f *engine.Fault, err error) {
	s.fault, s.faultErr, s.faultFor = f, err, f
}

// faultErrLocked is the fault's words, with the typed error its site built it
// from in their chain where that site recorded one for this fault: a command
// the fault refuses keeps the panic's or the device's own error, and never a
// later fault's (B1332). s.mu is held, and a fault is set.
func (s *session) faultErrLocked() error {
	if s.faultErr != nil && s.faultFor == s.fault {
		return &causeError{err: errors.New(s.fault.Detail), cause: s.faultErr}
	}
	return errors.New(s.fault.Detail)
}

// resumeRefusedLocked is why a Resume can go no further, read under the
// session's lock in the step that decides (B782): the session released, a
// cleanup never confirmed, which a live session answers before its fault,
// as an error that wraps engine.ErrReleaseUnconfirmed, or a fault, which
// must never release the sink's pause, even briefly: buffered frames may
// play, and a draining sink can refuse re-pause. Nil otherwise. The current
// native sink's cleanup is collected before the two are told apart (B1186).
// A fault answers its words with the typed error its site built it from.
func (s *session) resumeRefusedLocked() error {
	if s.releasedLocked() {
		return errReleased
	}
	s.currentCleanedLocked()
	switch {
	case s.releaseErr != nil:
		return s.releaseErr
	case s.fault != nil:
		return s.faultErrLocked()
	}
	return nil
}

// closeSelected closes a Resume's own open of the successor between
// transports, still selected, once unpausedLocked has refused the Resume
// (B1186). Its accounting finishes even where the close's note panics after
// the cleanup is published: the panic is contained and logged here, never
// reaching recoverCall, which would replace the Resume's answer; the native
// cleanup is collected once, the open's claim given back once and the
// reporter woken.
func (s *session) closeSelected(out *output) {
	defer func() {
		if r := recover(); r != nil {
			s.b.logPanic("the Resume's close of its own open", r)
		}
		s.mu.Lock()
		if out.native != nil {
			s.cleanedLocked(out, out.native.CleanupResult())
		}
		s.closing--
		s.mu.Unlock()
		wake(s.wakeR)
	}()
	s.closeOutput(out)
}

// resume is Resume.
func (s *session) resume(ctx context.Context) (how engine.ResumeResult, err error) {
	defer s.recoverCall("resume", &err)
	l := s.hold()
	defer l.release()
	// A sink that answers after another took its place (detach, a replacement)
	// resumes nothing: the pause stands, and the resume decides again from what
	// is current now (B782).
	var refused, chosen *output
sinks:
	for {
		out := chosen
		if chosen = nil; out == nil {
			l.lock()
			if err := s.resumeRefusedLocked(); err != nil {
				l.unlock()
				return 0, err
			}
			out = s.cur
			if out != nil && (out.drained || out.closed || out == refused) {
				out = nil
			}
			l.unlock()
			if out == nil {
				s.b.resumeLooked()
				l.lock()
				if err := s.resumeRefusedLocked(); err != nil {
					l.unlock()
					return 0, err
				}
				// A sink the producer made current since that read (an adoption
				// into the pause) is resumed as the current one; one that refused
				// for playing out is not asked again (B782).
				if c := s.cur; c != nil && c != refused && !c.drained && !c.closed {
					l.unlock()
					continue
				}
				break
			}
		}
		l.lock()
		if err := s.resumeRefusedLocked(); err != nil {
			l.unlock()
			return 0, err
		}
		if s.cur != out || out.drained || out.closed {
			l.unlock()
			continue
		}
		if out.undecided {
			// Adopted, its decision not ended: the decision activates first, and
			// the Resume waits for it, or for a release or its context (B1233).
			decided := out.decided
			l.unlock()
			s.b.nativeActivate(out.occurrence, "waiting")
			select {
			case <-decided:
				continue
			case <-s.released:
				return 0, errReleased
			case <-ctx.Done():
				return 0, ctx.Err()
			case <-s.ctx.Done():
				return 0, errReleased
			}
		}
		l.unlock()
		released := out.position().State == alsapcm.SinkReleased
		err := s.call(ctx, func() error {
			// Asked here, where the command runs, which can be after a Stop
			// the engine took once this Resume was called: a session released
			// resumes no sink (B674 round 3). A reopen it makes is asked again
			// at its check after open (output.admit).
			if s.isReleased() {
				s.b.fenced("resume")
				return errReleased
			}
			return out.resume(ctx)
		})
		if errors.Is(err, errReleased) {
			return 0, errReleased
		}
		if err == nil {
			l.lock()
			if s.ctx.Err() != nil || s.releasedLocked() {
				l.unlock()
				return 0, errReleased
			}
			if s.cur != out || out.drained || out.closed {
				l.unlock()
				continue
			}
			if err := s.unpausedLocked(); err != nil {
				l.unlock()
				// The sink has already resumed, but the session cannot. Put
				// its pause back before answering the fault, retaining any
				// failure alongside it. The reporter still delivers the fault
				// so the engine releases the session. Caller cancellation must
				// not abandon rollback; give it the usual call bound of its own.
				rollback, stop := context.WithTimeout(context.WithoutCancel(ctx), engine.CallTimeout)
				defer stop()
				if pauseErr := s.call(rollback, func() error { return out.pause(rollback) }); pauseErr != nil {
					// The kernel's final drain refuses Pause: only Drop can
					// stop those last frames. Keep both refusals if it fails too.
					if alsapcm.ReasonOf(pauseErr) == alsapcm.ReasonBadState && out.position().State == alsapcm.SinkDraining {
						return 0, errors.Join(err, pauseErr, s.call(rollback, out.sink.Drop))
					}
					return 0, errors.Join(err, pauseErr)
				}
				return 0, err
			}
			l.unlock()
			wake(s.wakeR)
			if released {
				s.b.notify(Note{Session: s.id, Occurrence: out.occurrence, output: out, Kind: NoteReopened, Params: out.sink.Params(), Transport: out.transport, Unit: out.unitLabel()})
				return engine.ResumeReopened, nil
			}
			return engine.ResumeContinued, nil
		}
		if alsapcm.ReasonOf(err) == alsapcm.ReasonPanicked {
			return 0, s.faulted("a sink's writer")
		}
		// A sink playing out its last frames, or done with them, held no
		// pause (pause): the session was paused with no device, and resumes
		// as one.
		st := out.position().State
		if !(st == alsapcm.SinkDraining && alsapcm.ReasonOf(err) == alsapcm.ReasonBadState) && st != alsapcm.SinkStopped {
			return 0, resumeError(err)
		}
		refused = out
	}
empty:
	between := s.between
	if between == nil {
		if err := s.unpausedLocked(); err != nil {
			return 0, err
		}
		l.unlock()
		wake(s.wakeP)
		wake(s.wakeR)
		return engine.ResumeContinued, nil
	}
	// Paused between two transports: the resume opens the next one's sink
	// itself, so a device another process took meanwhile refuses the resume
	// and leaves the session paused. The open is the session's while it
	// runs (s.wg), joined by its release, which is never acknowledged while
	// a node this open holds is open: until the check after open answers no
	// sink exists to close the node with the session's life.
	if err := s.callableLocked(); err != nil {
		l.unlock()
		return 0, err
	}
	for waited := false; ; waited = true {
		if waited {
			// What the producer did during the wait is read again in this one
			// step (B782): a sink it made current, this Resume's handed open
			// adopted, is resumed as the current one; with none, the slot is
			// decided afresh.
			if c := s.cur; c != nil && c != refused && !c.drained && !c.closed {
				chosen = c
				l.unlock()
				goto sinks
			}
			if s.between != between {
				goto empty
			}
		}
		if !s.unjudgedLocked(between) {
			break
		}
		judged := s.judged
		l.unlock()
		s.b.unjudged(between.id)
		select {
		case <-judged:
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-s.ctx.Done():
			return 0, errReleased
		}
		l.lock()
		if err := s.resumeRefusedLocked(); err != nil {
			l.unlock()
			return 0, err
		}
	}
	if h := s.handed; between.stale || between.dropped || s.between != between || h != nil && h.occurrence == between.id && !h.closed {
		// Nothing to open, or its open already handed over to the producer,
		// which takes it once (B782): the resume is served as it stands.
		if err := s.unpausedLocked(); err != nil {
			return 0, err
		}
		l.unlock()
		wake(s.wakeP)
		wake(s.wakeR)
		return engine.ResumeContinued, nil
	}
	between.claimed = true
	s.closing++ // the open's claim of the device (B782), the producer's once handed
	s.wg.Add(1)
	l.unlock()
	defer s.wg.Done()
	cctx, stop := s.bound(ctx)
	defer stop()
	next, err := s.openOutput(cctx, between)
	if err != nil {
		l.lock()
		s.closing--
		l.unlock()
		wake(s.wakeR)
		if errors.Is(err, errReleased) {
			return 0, errReleased
		}
		var te *transportError
		if !errors.As(err, &te) {
			// Refused, the session left paused: nothing opens for it until a
			// resume claims it again.
			l.lock()
			between.claimed = false
			l.unlock()
			return 0, resumeError(err)
		}
		l.lock()
		if !between.dropped {
			between.refused = &engine.Unplayable{Reason: ReasonTransport, Detail: te.Error()}
			between.dropped = true
			s.closeOcc(between)
		}
		if err := s.unpausedLocked(); err != nil {
			return 0, err
		}
		l.unlock()
		wake(s.wakeP)
		wake(s.wakeR)
		return engine.ResumeContinued, nil
	}
	l.lock()
	if s.releasedLocked() {
		// Released while the sink opened: it is closed at once, never written
		// to, and nothing is handed to the producer (B674 round 3).
		l.unlock()
		s.closeClaimed(next)
		s.b.fenced("adopt")
		return 0, errReleased
	}
	if s.between != between || between.dropped {
		between.claimed = false
		l.unlock()
		s.closeClaimed(next)
		l.lock()
		// Its close failed: refused before the pause or its arm moves (B1186).
		if err := s.resumeRefusedLocked(); err != nil {
			return 0, err
		}
		if err := s.unpausedLocked(); err != nil {
			return 0, err
		}
		l.unlock()
		wake(s.wakeP)
		return engine.ResumeContinued, nil
	}
	if err := s.unpausedLocked(); err != nil {
		// unpausedLocked stopped the arm and chose the fault; the open, still
		// selected, is closed, and the answer keeps that fault's words with the
		// failed cleanup the close left in its chain (B1186).
		between.claimed = false
		l.unlock()
		s.closeSelected(next)
		if cleanup := s.releaseResult(); cleanup != nil {
			return 0, &causeError{err: err, cause: cleanup}
		}
		return 0, err
	}
	// The claim stays with the sink handed to the producer, whose adoption and
	// activation of it give it up (transition).
	s.handed = next
	l.unlock()
	wake(s.wakeP)
	wake(s.wakeR)
	return engine.ResumeReopened, nil
}

// release is Release.
func (s *session) release(ctx context.Context) error {
	s.mu.Lock()
	first := !s.releasing
	s.releasing, s.relRevoked = true, nil
	if first {
		for _, o := range s.outs {
			if o.native != nil {
				if s.nativeRelease == nil {
					s.nativeRelease = &engine.ReleaseRequest{Token: engine.ReleaseToken{Session: s.id, Generation: 1}, Mode: engine.ReleaseImmediate}
				}
				mode := alsapcm.Immediate
				if s.nativeRelease.Mode == engine.ReleaseTrackChange {
					mode = alsapcm.TrackChange
				}
				o.native.BeginRelease(mode)
			}
		}
	}
	if first && !s.started {
		// Its Start has not begun: nothing is held, and that Start, when it
		// comes, acquires nothing.
		close(s.down)
		s.mu.Unlock()
		s.cancel()
		return nil
	}
	s.mu.Unlock()
	if first {
		s.b.releasingSeam(s.id)
	}
	// The session's life ends: its sinks drop their streams and close their
	// devices on their own, and its goroutines return.
	s.cancel()
	if first {
		s.b.spawn(s.teardown)
	}
	select {
	case <-s.down:
		return s.releaseResult()
	case <-ctx.Done():
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.down:
		return s.releaseErr
	default:
	}
	s.lateAck = true
	if s.nativeRelease != nil {
		return errors.Join(engine.ErrReleaseUnconfirmed, ctx.Err())
	}
	return ctx.Err()
}

// teardown waits for Start, joins the session's goroutines, closes every
// decoder and content and then every sink it opened, ends its hold of the
// device, and acknowledges the release: at once when Release still waits,
// through Events.Released when Release has answered its context's error. A
// sink the kernel holds in a call keeps it in Close, abandoned, its files
// already closed, and the release is never acknowledged: the session still
// holds the device. A panic on the way does not stop it: a file's close
// recovers its own (closeOcc), and a sink's is recovered and the sink left
// to end with the session's life, as it does (closeAtTeardown), so the
// device is let go and the release acknowledged all the same.
func (s *session) teardown() {
	defer func() {
		// A panic past the closes (in an owner's Events) is logged; what was
		// let go stays let go.
		if r := recover(); r != nil {
			s.b.logPanic("the teardown", r)
		}
	}()
	l := s.hold()
	defer l.release()
	l.lock()
	started := s.started
	l.unlock()
	if started {
		<-s.startDone
	}
	s.wg.Wait()
	l.lock()
	for _, o := range s.chain {
		s.closeOcc(o)
	}
	outs := slices.Clone(s.outs)
	s.handed = nil
	s.stopReleaseLocked()
	l.unlock()
	for _, out := range outs {
		if out.native != nil {
			<-out.native.Done()
		}
		s.closeAtTeardown(out)
	}
	s.finalHistory()
	s.finalNativeReport()
	for _, o := range s.chain {
		o.reservation.ReleaseBackend()
	}
	if s.releaseResult() != nil {
		s.b.mu.Lock()
		s.b.terminalUnconfirmed = true
		s.b.mu.Unlock()
	}
	s.b.letGo(s, started)
	l.lock()
	close(s.down)
	late, ev := s.lateAck && s.releaseErr == nil, s.ev
	l.unlock()
	if late && ev != nil {
		ev.Released(s.id)
	}
}

// closeAtTeardown closes out for the teardown. A panic in its close, or in
// the note of it, is recovered and logged once. The sink's life is the
// session's, which has ended, so its writer ends the sink on its own and
// closes the device: the teardown waits for that, as the Close would, before
// it goes on, so it lets go of the device only once the device is closed.
func (s *session) closeAtTeardown(out *output) {
	defer func() {
		r := recover()
		if r == nil {
			return
		}
		s.b.logPanic("the teardown", r)
		if out.native != nil {
			out.native.BeginRelease(alsapcm.Immediate)
			<-out.native.Done()
			s.mu.Lock()
			s.cleanedLocked(out, out.native.CleanupResult())
			s.mu.Unlock()
			return
		}
		for {
			changed := out.sink.Changed()
			if st := out.position().State; st == alsapcm.SinkStopped || st == alsapcm.SinkEnded {
				return
			}
			<-changed
		}
	}()
	s.closeOutput(out)
}

// faultReason is the engine's reason for a sink that stopped.
func faultReason(err error) engine.Reason {
	var ue *UnitError
	if errors.As(err, &ue) && ue.State == binding.StateDeviceMissing {
		return engine.ReasonDisconnected
	}
	switch alsapcm.ReasonOf(err) {
	case alsapcm.ReasonXrun:
		return engine.ReasonXrun
	case alsapcm.ReasonDisconnected, alsapcm.ReasonNoDevice:
		return engine.ReasonDisconnected
	case alsapcm.ReasonPanicked:
		// The sink's writer panicked: the backend's own failure, never the
		// device's.
		return ReasonFailed
	}
	return engine.ReasonDeviceError
}

// errorText is err's text, "" for nil.
func errorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func (s *session) releaseResult() error { s.mu.Lock(); defer s.mu.Unlock(); return s.releaseErr }
