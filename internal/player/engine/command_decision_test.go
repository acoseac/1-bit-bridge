package engine

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// seamHold holds the owner the first time it passes once armed, until the
// test lets it go; reached closes as it gets there (B1352).
type seamHold struct {
	armed   atomic.Bool
	reached chan struct{}
	free    chan struct{}
	once    sync.Once
}

func newSeamHold() *seamHold {
	return &seamHold{reached: make(chan struct{}), free: make(chan struct{})}
}

// pass holds its caller if it is the first since the arming.
func (s *seamHold) pass() {
	if s.armed.CompareAndSwap(true, false) {
		close(s.reached)
		<-s.free
	}
}

// release lets the held owner go; it is idempotent.
func (s *seamHold) release() { s.once.Do(func() { close(s.free) }) }

// decisionRig is a harness whose owner a test holds at the deciding seam,
// before or after a decision of op wrapping cause, and at the replying seam
// for op, recording what each saw.
type decisionRig struct {
	*harness
	op                   string
	cause                error
	before, after, reply *seamHold
	mu                   sync.Mutex
	witness              error       // the outcome the bracket after the decision saw
	ptr                  *Snapshot   // the snapshot as the decision came
	replies              []error     // op's replies, as replying saw them
	snaps                []*Snapshot // the snapshot published with each
}

// newDecisionRig boots the rig; its holds are let go as the test ends, before
// the harness stops the engine.
func newDecisionRig(t *testing.T, op string, cause error) *decisionRig {
	r := &decisionRig{harness: newHarness(t), op: op, cause: cause, before: newSeamHold(), after: newSeamHold(), reply: newSeamHold()}
	r.tweak = func(c *Config) { c.seams.deciding, c.seams.replying = r.deciding, r.replying }
	r.boot()
	for _, s := range []*seamHold{r.before, r.after, r.reply} {
		t.Cleanup(s.release)
	}
	return r
}

// deciding is the rig's deciding seam: a decision of op wrapping cause,
// unmarked, which a waiter's answer never is.
func (r *decisionRig) deciding(c *command, err error, after bool) {
	if c.op.String() != r.op || !errors.Is(err, r.cause) || errors.Is(err, ErrAfterChange) {
		return
	}
	hold := r.before
	r.mu.Lock()
	if after {
		hold, r.witness = r.after, err
	} else {
		r.ptr = r.eng.Snapshot()
	}
	r.mu.Unlock()
	hold.pass()
}

// replying is the rig's replying seam.
func (r *decisionRig) replying(op string, rep reply, s *Snapshot) {
	if op != r.op {
		return
	}
	r.mu.Lock()
	r.replies, r.snaps = append(r.replies, rep.err), append(r.snaps, s)
	r.mu.Unlock()
	r.reply.pass()
}

// heldAt waits for the owner at s.
func (r *decisionRig) heldAt(what string, s *seamHold) {
	r.t.Helper()
	select {
	case <-s.reached:
	case <-time.After(*watchdog):
		r.t.Fatalf("waited %v for the owner at %s", *watchdog, what)
	}
}

// last is how many replies to op replying saw, and the last with its
// snapshot.
func (r *decisionRig) last() (n int, s *Snapshot, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if n = len(r.replies); n > 0 {
		s, err = r.snaps[n-1], r.replies[n-1]
	}
	return n, s, err
}

// refusal reports whether err is the backend's refusal of op, wrapping
// cause, unmarked.
func refusal(err error, op string, cause error) bool {
	e, ok := err.(*Error)
	return ok && e.Reason == ReasonBackend && e.Op == op && errors.Is(e, cause) && !errors.Is(e, ErrAfterChange)
}

// admittedCancel requires err to be the cancellation of a command the owner
// admitted.
func admittedCancel(t *testing.T, what string, err error) {
	t.Helper()
	if ReasonOf(err) != ReasonCancelled || !errors.Is(err, context.Canceled) || errors.Is(err, ErrNotAdmitted) {
		t.Fatalf("%s returned %v, want an admitted cancellation", what, err)
	}
}

// empty requires read to hand nothing over.
func empty(t *testing.T, what string, read func() error) {
	t.Helper()
	if err := read(); err != nil {
		t.Errorf("%s: the reader handed over %v, want nothing", what, err)
	}
}

// readOnce requires read to hand over want itself, and then nothing.
func readOnce(t *testing.T, what string, read func() error, want error) {
	t.Helper()
	if got := read(); want == nil || got != want {
		t.Errorf("%s: the reader handed over %v, want %v", what, got, want)
	}
	empty(t, what+", read again", read)
}

// TestCommandDecisionCancellationOrder pins a command's decision against its
// context's end (B1352): a Resume the backend refuses, its context ended just
// before the owner decides its answer, hands its reader nothing, the refusal
// still its reply; ended just after, before the step publishes, the reader
// hands the refusal over once, before the reply is sent; and a refused Pause,
// whose step publishes nothing, hands it over before its reply all the same.
func TestCommandDecisionCancellationOrder(t *testing.T) {
	for _, after := range []bool{false, true} {
		name := map[bool]string{false: "cancelBeforeDecision", true: "cancelAfterDecision"}[after]
		t.Run(name, func(t *testing.T) {
			cause := errors.New("b1352: the resume refused, " + name)
			r := newDecisionRig(t, "play", cause)
			r.playing(0, "a")
			r.must("pause", r.eng.Pause(bg))
			r.be.script(func() {
				r.be.onResume = func(context.Context, *fakeSession) (ResumeResult, error) { return 0, cause }
			})
			ctx, cancel := context.WithCancel(bg)
			defer cancel()
			dctx, read := WithCommandDecision(ctx)
			hold := map[bool]*seamHold{false: r.before, true: r.after}[after]
			hold.armed.Store(true)
			r.reply.armed.Store(true)
			mark := r.appliedMark()
			resume := async(func() error { return r.eng.Play(dctx) })
			r.heldAt("the decision", hold)
			empty(t, "at the decision", read)
			cancel()
			admittedCancel(t, "the resume", r.result("the resume", resume))
			empty(t, "once the resume returned", read)
			hold.release()
			r.heldAt("the reply", r.reply)
			_, sn, reply := r.last()
			if !refusal(reply, "play", cause) {
				t.Errorf("the reply %v, want the backend's refusal of the resume", reply)
			}
			if after {
				if _, why := sn.LastResume(); sn.State() != Paused || why != cause.Error() {
					t.Errorf("at the reply %s, resume reason %q; want paused with %q", sn.State(), why, cause.Error())
				}
				readOnce(t, "at the reply", read, reply)
			} else {
				empty(t, "at the reply", read)
			}
			r.reply.release()
			r.waitApplied("handled call resume", mark)
			empty(t, "once the reply was sent", read)
		})
	}
	t.Run("cleanPause", func(t *testing.T) {
		cause := errors.New("b1352: the pause refused")
		r := newDecisionRig(t, "pause", cause)
		r.playing(0, "a")
		r.be.script(func() { r.be.onPause = func(context.Context, *fakeSession) error { return cause } })
		dctx, read := WithCommandDecision(bg)
		r.reply.armed.Store(true)
		pause := async(func() error { return r.eng.Pause(dctx) })
		r.heldAt("the reply", r.reply)
		_, sn, reply := r.last()
		r.mu.Lock()
		same := r.ptr != nil && sn == r.ptr
		r.mu.Unlock()
		if !same || sn.State() != Playing || !refusal(reply, "pause", cause) {
			t.Errorf("at the reply %v in %s, the snapshot the decision saw %t; want the backend's refusal of the pause, playing, that snapshot", reply, sn.State(), same)
		}
		readOnce(t, "at the reply", read, reply)
		r.reply.release()
		if err := r.result("the pause", pause); err != reply {
			t.Errorf("the pause returned %v, want its reply %v", err, reply)
		}
		empty(t, "once the reply was sent", read)
	})
}

// TestCommandDecisionStartWaiter pins a play's decision at its playback
// waiter (B1352): a Start the backend refuses records the waiter's outcome,
// which the reader hands over once its step has published, the release it
// began still held, unless the play's context had ended before the owner
// recorded it; the shutdown's answer replaces nothing; and a play left live
// is answered the refusal, marked, once the release settles.
func TestCommandDecisionStartWaiter(t *testing.T) {
	for _, leaf := range []string{"cancelBeforeDecision", "cancelAfterDecision", "cancelAfterPublication", "delivered"} {
		t.Run(leaf, func(t *testing.T) {
			cause := errors.New("b1352: the start refused, " + leaf)
			r := newDecisionRig(t, "play", cause)
			r.insert("a")
			r.available()
			r.be.script(func() { r.be.onStart = func(context.Context, *fakeSession) error { return cause } })
			g := holdReleases(r.harness)
			ctx, cancel := context.WithCancel(bg)
			defer cancel()
			dctx, read := WithCommandDecision(ctx)
			hold := r.after
			if leaf == "cancelBeforeDecision" {
				hold = r.before
			}
			hold.armed.Store(leaf != "delivered")
			mark := r.appliedMark()
			play := async(func() error { return r.eng.Play(dctx) })
			if leaf != "delivered" {
				r.heldAt("the waiter's outcome", hold)
				empty(t, "before publication", read)
				if leaf != "cancelAfterPublication" {
					cancel()
					admittedCancel(t, "the play", r.result("the play", play))
				}
				hold.release()
			}
			r.waitApplied("handled call start", mark)
			r.mu.Lock()
			witness := r.witness
			r.mu.Unlock()
			n, _, _ := r.last()
			if sn := r.snap(); !refusal(witness, "start", cause) || sn.State() != Releasing || n != 0 {
				t.Errorf("the waiter's outcome %v, %s with %d play replies; want the start's refusal, releasing, none", witness, sn.State(), n)
			}
			switch leaf {
			case "delivered":
				g.open()
				if err := r.result("the play", play); ReasonOf(err) != ReasonBackend || !errors.Is(err, cause) || !errors.Is(err, ErrAfterChange) {
					t.Errorf("the play answered %v, want the start's refusal, marked", err)
				}
				return
			case "cancelBeforeDecision":
				empty(t, "once published", read)
			default:
				readOnce(t, "once published", read, witness)
			}
			if leaf == "cancelAfterPublication" {
				cancel()
				admittedCancel(t, "the play", r.result("the play", play))
			}
			r.reply.armed.Store(true)
			r.cancel()
			r.heldAt("the shutdown's answer", r.reply)
			if _, _, reply := r.last(); ReasonOf(reply) != ReasonClosed || !errors.Is(reply, ErrAfterChange) {
				t.Errorf("the shutdown answered the play %v, want %s, marked", reply, ReasonClosed)
			}
			empty(t, "at the shutdown's answer", read)
			r.reply.release()
			g.open()
			r.shutdown()
			empty(t, "after the shutdown", read)
		})
	}
}

// closedAnswer requires err to be op's ReasonClosed refusal with detail and
// no backend answer, its text and reason the refusal's own, ErrAfterChange
// and ErrShutdownAnswer as given.
func closedAnswer(t *testing.T, what string, err error, op, detail string, after, marked bool) {
	t.Helper()
	var e *Error
	want := "player: " + op + ": closed: " + detail
	if !errors.As(err, &e) || e.Reason != ReasonClosed || e.Op != op || e.Detail != detail || e.Err != nil || ReasonOf(err) != ReasonClosed || err.Error() != want ||
		errors.Is(err, ErrAfterChange) != after || errors.Is(err, ErrShutdownAnswer) != marked {
		t.Errorf("%s answered %v; want %q, ErrAfterChange %t, ErrShutdownAnswer %t", what, err, want, after, marked)
	}
}

// TestOnlyTheShutdownsWaiterAnswersCarryItsMarker pins ErrShutdownAnswer
// (B1352 round 3): beginShutdown's answers to a playback waiter (a Play whose
// Start the backend holds) and to a backend call's waiter (a Pause the
// backend holds) carry it, their text and reason as before; a command parked
// behind the starting session (a Pause), one the owner dispatches once it
// closes (a Stop beside a held release) and one do answers once the owner
// has gone (a Play the owner's panic abandoned) are ReasonClosed without it.
func TestOnlyTheShutdownsWaiterAnswersCarryItsMarker(t *testing.T) {
	const shuttingDown = "the engine is shutting down"
	t.Run("playbackWaiterAndParked", func(t *testing.T) {
		h := startHarness(t)
		held := newGate()
		h.be.script(func() {
			h.be.onStart = func(ctx context.Context, _ *fakeSession) error { return held.wait(ctx, h.be, true) }
		})
		h.insert("a")
		h.available()
		play := async(func() error { return h.eng.Play(bg) })
		h.be.nth(1)
		mark := h.appliedMark()
		pause := async(func() error { return h.eng.Pause(bg) })
		h.waitApplied("admitted pause", mark)
		h.cancel()
		h.waitSnap("the engine closing", func(sn *Snapshot) bool { return sn.Closed() })
		closedAnswer(t, "the play waiting for its start", h.result("the play", play), "play", shuttingDown, true, true)
		closedAnswer(t, "the pause parked behind the starting session", h.result("the pause", pause), "pause", shuttingDown, false, false)
		h.shutdown()
	})
	t.Run("callWaiterAndClosingDispatch", func(t *testing.T) {
		h := startHarness(t)
		h.playing(0, "a")
		g := holdReleases(h)
		held := newGate()
		h.be.script(func() {
			h.be.onPause = func(ctx context.Context, _ *fakeSession) error { return held.wait(ctx, h.be, true) }
		})
		mark := h.appliedMark()
		pause := async(func() error { return h.eng.Pause(bg) })
		h.waitApplied("admitted pause", mark)
		h.cancel()
		h.waitSnap("the engine closing", func(sn *Snapshot) bool { return sn.Closed() })
		closedAnswer(t, "the pause the backend holds", h.result("the pause", pause), "pause", shuttingDown, false, true)
		closedAnswer(t, "a stop dispatched once the engine closes", h.eng.Stop(bg), "stop", shuttingDown, false, false)
		held.open()
		g.open()
		h.shutdown()
	})
	t.Run("abandoned", func(t *testing.T) {
		h := newHarness(t)
		var armed atomic.Bool
		h.tweak = func(cfg *Config) {
			applied := cfg.seams.applied
			cfg.seams.applied = func(op string) {
				applied(op)
				if op == "set repeat" && armed.Load() {
					panic(panicValue)
				}
			}
		}
		h.build()
		ctx, cancel := context.WithCancel(bg)
		t.Cleanup(cancel)
		ran := make(chan any, 1)
		go func() {
			defer func() { ran <- recover() }()
			_ = h.eng.Run(ctx)
		}()
		held := newGate()
		h.be.script(func() {
			h.be.onStart = func(ctx context.Context, _ *fakeSession) error { return held.wait(ctx, h.be, true) }
		})
		h.insert("a")
		h.available()
		play := async(func() error { return h.eng.Play(bg) })
		h.be.nth(1)
		armed.Store(true)
		h.must("repeat, whose step the owner panics after", h.eng.SetRepeat(bg, true))
		select {
		case r := <-ran:
			if r != panicValue {
				t.Fatalf("Run's caller recovered %v, want the owner's panic", r)
			}
		case <-time.After(*watchdog):
			t.Fatalf("the owner's panic did not reach Run's caller within %v", *watchdog)
		}
		closedAnswer(t, "the play the owner abandoned", h.result("the play", play), "play", "the engine has shut down", false, false)
	})
}
