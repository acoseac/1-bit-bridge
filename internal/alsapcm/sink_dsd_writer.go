package alsapcm

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/player/format"
)

func (s *DSDSink) loopNative() {
	var running *nativeRequest // the activation under way, which a panic can cut short
	defer func() {
		var fault error
		if r := recover(); r != nil {
			if p, ok := r.(*setupPanic); ok { // a reopen's setup panicked, its close failed
				s.mu.Lock()
				s.cleanupErr = errors.Join(s.cleanupErr, ErrReleaseUnconfirmed, p.cleanup)
				s.mu.Unlock()
			}
			fault = nativePanicked(s.cfg.Log, "the native sink's writer", s.params.Endpoint, r)
			s.setNativeError(fault)
		}
		if s.dev != nil {
			if e := s.closeNative(); e != nil {
				s.setNativeError(errors.Join(ErrReleaseUnconfirmed, e))
			}
		}
		s.mu.Lock()
		s.released = true
		s.active = false
		if s.activation != nil {
			e := ErrActivationFenced
			if s.err != nil {
				e = errNativeActivationCancelled
			}
			a := nativeAnswer{err: s.fenced(s.activation.op, e), kind: answerNeverRan, op: s.activation.op}
			if s.activation == running && fault != nil {
				// It ran: the record answers it, the panic and its cleanup's (B728 B12 PR 0).
				a = nativeAnswer{err: s.err, kind: answerFault, op: running.op}
			}
			s.activation.reply <- a
			s.activation = nil
		}
		if s.releaseCancel != nil {
			s.releaseCancel()
		}
		s.notify()
		s.mu.Unlock()
		if h := s.seams.ending; h != nil {
			h()
		}
		close(s.done)
	}()
	for {
		s.mu.Lock()
		release, mode, paused, active, finish := s.releasing, s.mode, s.paused, s.active, s.finishing
		r := s.activation
		s.mu.Unlock()
		if release {
			// The previous Write has returned and its prefix is accounted before this
			// cutoff. No producer or writer can submit the unaccepted suffix now.
			s.mu.Lock()
			s.ring.sub = s.ring.wr
			s.carryBits = 0
			s.carry = [2][4]byte{}
			s.mu.Unlock()
			if mode == TrackChange && active && !paused && s.dev != nil {
				if e := s.nativeSilence(nativeFrames(s.params.RateHz, s.cfg.Tail), true, false); e != nil && !s.expectedReleaseCancellation(e) {
					s.setNativeError(errors.Join(ErrReleaseUnconfirmed, e))
					return
				}
				if !s.immediate() {
					remaining := s.releaseDeadline.Sub(s.seams.now()) - nativeCloseMargin
					if remaining <= 0 {
						s.setNativeError(errors.Join(ErrReleaseUnconfirmed, context.DeadlineExceeded))
						return
					}
					if e := s.dev.Drain(s.releaseCtx, remaining); e != nil && !s.expectedReleaseCancellation(e) {
						s.setNativeError(errors.Join(ErrReleaseUnconfirmed, e))
					} else if e == nil {
						if e := s.measureNative(); e != nil {
							s.setNativeError(e)
						}
					}
				}
			}
			return
		}
		if r != nil {
			running = r
			e := s.activateNative(r)
			running = nil
			s.mu.Lock()
			if s.activation == r {
				s.activation = nil
			}
			terminal := errors.Is(e, ErrReleaseUnconfirmed)
			if terminal {
				s.err = errors.Join(s.err, e)
				s.revoked = true
			}
			held := false
			if e != nil {
				// The life's end is the sink's revocation, which its watcher
				// can make after this: begun here, on one read of the life,
				// before the error is classified and answered (B765 rounds 2
				// and 3). What that end caused, a fence it tripped or a wait
				// it ended, is no fault, and the caller's answer is the life's
				// cancellation, whichever arm of its select takes the reply: a
				// harness the life stopped took "native activation fenced" for
				// a failure. Anything else, a device's or an admission's
				// failure, stays the sink's fault, though the release has
				// begun. While the life runs a release in progress excuses
				// what it met, as ever, and a refused reopen while paused is
				// held for the next resume; a terminal error is recorded above.
				end := s.life.Err()
				if end != nil {
					s.beginReleaseLocked(Immediate)
				}
				caused := end != nil && lifeCaused(e, end)
				held = s.paused && !s.releasing && !terminal
				if !terminal && !held && !caused && (end != nil || !s.releasing) {
					s.err = errors.Join(s.err, e)
				}
				if held && !r.resume {
					s.active = false
				}
				if caused && !terminal {
					e = s.lifeCancelled(r.op, end)
				}
			}
			r.reply <- replied(r.op, e, held)
			s.notify()
			s.mu.Unlock()
			if e != nil && !held {
				s.beginRelease(Immediate)
			}
			continue
		}
		if paused {
			if e := s.pauseNative(); e != nil {
				if errors.Is(e, context.Canceled) || ReasonOf(e) == ReasonCancelled {
					continue
				}
				s.setNativeError(e)
				return
			}
			continue
		}
		if !active {
			select {
			case <-s.kick:
			case <-s.done:
				return
			}
			continue
		}
		s.mu.Lock()
		n := min(s.ring.pending(), int64(s.params.PeriodFrames))
		b := s.ring.span(s.ring.wr, n)
		s.inflight = s.ring.wr + int64(len(b)/s.ring.frameBytes)
		s.mu.Unlock()
		if len(b) > 0 {
			if e := s.writeNative(b, false, false, false); e != nil {
				if ReasonOf(e) == ReasonCancelled || errors.Is(e, context.Canceled) {
					continue
				}
				s.setNativeError(e)
				return
			}
			continue
		}
		if finish {
			s.beginRelease(TrackChange)
			continue
		}
		if e := s.watchNative(s.params.PeriodTime()); e != nil && ReasonOf(e) != ReasonCancelled && !errors.Is(e, context.Canceled) {
			s.setNativeError(e)
			return
		}
	}
}

// isWithheld reads Withhold's mark under the sink's lock (B1174).
func (s *DSDSink) isWithheld() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.withheld }

func (s *DSDSink) setNativeError(e error) {
	s.mu.Lock()
	s.err = errors.Join(s.err, e)
	s.beginReleaseLocked(Immediate)
	s.notify()
	s.mu.Unlock()
}
func (s *DSDSink) immediate() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.releasing && s.mode == Immediate
}
func (s *DSDSink) activateNative(r *nativeRequest) error {
	ctx := r.ctx
	reopened := false
	if s.dev == nil {
		if s.isWithheld() {
			return ErrActivationFenced // withheld before its reopen: nothing is located or opened (B1174)
		}
		// Only a reopen needs the combined lifetime while locating. Initial
		// activation's caller already owns the cancellation fence.
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(r.ctx)
		stop := context.AfterFunc(s.life, cancel)
		defer stop()
		defer cancel()
		ep := s.cfg.Endpoint
		if s.cfg.Locate != nil {
			var e error
			ep, e = s.cfg.Locate(ctx)
			if e != nil {
				return e
			}
		}
		d, e := s.seams.open(ep, s.devCfg)
		if e != nil {
			if errors.Is(e, ErrReleaseUnconfirmed) {
				// The refused node's close failed or panicked: a cleanup's
				// failure, which Close answers (B728 B12 PR 0).
				s.mu.Lock()
				s.cleanupErr = errors.Join(s.cleanupErr, e)
				s.mu.Unlock()
			} else if s.isWithheld() {
				return ErrActivationFenced // withheld while it opened: its refusal, busy or not, is no longer asked (B1174)
			}
			return e
		}
		s.dev = d
		reopened = true
		p := d.Params()
		if e := dopPrecision(s.cfg, p); e != nil {
			return nativeCleanupError(e, s.closeNative())
		}
		if p.BufferTime() > 500*time.Millisecond || p.BufferTime()+nativeFrameDuration(nativeFrames(p.RateHz, s.cfg.Tail), p.RateHz)+nativeCloseMargin >= nativeReleaseBudget || p.BufferFrames != s.params.BufferFrames || p.PeriodFrames != s.params.PeriodFrames || (s.cfg.Pause == PauseKernel && !p.CanPause()) {
			e := errors.New("native reopen geometry/pause policy changed")
			if ce := s.closeNative(); ce != nil {
				return errors.Join(ErrReleaseUnconfirmed, e, ce)
			}
			return e
		}
		s.mu.Lock()
		s.params = p
		s.reopens++
		s.mu.Unlock()
	}
	if e := admit(s.cfg.Check, s.dev, s.dev.Params().Endpoint, r.op); e != nil {
		if reopened {
			if ce := s.closeNative(); ce != nil {
				return errors.Join(ErrReleaseUnconfirmed, e, ce)
			}
		}
		return e
	}
	s.mu.Lock()
	if ctx.Err() != nil || s.life.Err() != nil || s.revoked || s.withheld || s.releasing || (s.paused && (!r.resume || r.pauseEpoch != s.pauseEpoch)) {
		s.mu.Unlock()
		if reopened {
			if ce := s.closeNative(); ce != nil {
				return errors.Join(errReopenFenced, ErrReleaseUnconfirmed, ce)
			}
		}
		return ErrActivationFenced
	}
	wasActive := s.active
	s.active = true
	s.paused = false
	s.pauseApplied = false
	s.generation = r.gen
	s.released, s.expiring = false, false
	s.mu.Unlock()
	if wasActive && !reopened && s.cfg.Pause == PauseKernel {
		st, e := s.dev.status()
		if e != nil {
			return e
		}
		s.mu.Lock()
		fenced := s.life.Err() != nil || s.revoked || s.releasing || r.pauseEpoch != s.pauseEpoch
		s.mu.Unlock()
		if fenced {
			return errNativeResumeFenced
		}
		if st.state == statePaused {
			if e = s.dev.Pause(false); e != nil {
				return e
			}
		}
	}
	if !wasActive || reopened {
		// A new hardware run: its DoP markers start at 05, before its prefill,
		// and the retained canonical content is packed from there.
		s.dopPhase = 0x05
		e := s.nativeSilence(nativeFrames(s.params.RateHz, s.cfg.Prefill), false, false)
		if e != nil && s.expectedReleaseCancellation(e) {
			return fmt.Errorf("%w: the prefill was cut short: %w", ErrActivationFenced, e)
		}
		return e
	}
	return nil
}

// nativeContext installs cancellation under the same lock as the command's
// fence. A Pause/Stop that won before this point gives a cancelled context.
// A life that has ended is the sink's revocation, which its watcher makes
// (openDSDSink) on a goroutine a scheduler can run after this one: the
// Immediate release is established here, under that lock, before a write
// sees the context the life cancels, so the cancellation is the
// revocation's, expected, and never a release failure (B765). One read of
// the life decides both: a second could see an end the first did not, and
// cancel the write with the release still TrackChange (round 2). A tail
// write's context descends from releaseCtx, which the life does not end.
func (s *DSDSink) nativeContext(tail, allowPaused bool) (context.Context, context.CancelFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ended := s.life.Err() != nil
	if ended {
		s.beginReleaseLocked(Immediate)
	}
	parent := s.life
	if tail && s.releaseCtx != nil {
		parent = s.releaseCtx
	}
	ctx, cancel := context.WithCancel(parent)
	s.waitIdle = false
	s.waitCancel = cancel
	if ended || (s.releasing && (!tail || s.mode == Immediate)) || s.revoked || (s.paused && !allowPaused) {
		cancel()
	}
	return ctx, cancel
}
func (s *DSDSink) writeNative(b []byte, silence, tail, allowPaused bool) error {
	ctx, cancel := s.nativeContext(tail, allowPaused)
	defer cancel()
	// Only this writer owns phase. Ring/carry bytes have no markers, so an
	// unaccepted suffix can be repacked after interruption or a new run.
	wire := b
	if s.cfg.Kind == format.KindDoP {
		wire = s.dopScratch[:len(b)*2]
		marker := s.dopPhase
		for i := 0; i < len(b); i += 4 {
			_, next, err := format.PackDoP(wire[i*2:i*2+8], b[i:i+2], b[i+2:i+4], marker)
			if err != nil {
				return err
			}
			marker = next
		}
	}
	n, e := s.dev.Write(ctx, wire)
	if s.cfg.Kind == format.KindDoP {
		// Write returns accepted stereo frames, including an errored prefix.
		s.dopPhase ^= byte((n & 1) * 0xff)
	}
	s.mu.Lock()
	s.inflight = 0
	if n > 0 {
		s.committed = true
		if !silence {
			s.ring.written(int64(n))
		}
		s.notify()
	}
	s.mu.Unlock()
	if !s.run.add(int64(n), silence) {
		return errors.New("native run ledger exhausted")
	}
	if e != nil {
		return e
	}
	return s.measureNative()
}
func (s *DSDSink) nativeSilence(frames int, tail, allowPaused bool) error {
	// Canonical DSD silence is 0x69 for either transport: writeNative packs
	// it for DoP through the content's packer, its markers continuing.
	for i := range s.scratch {
		s.scratch[i] = 0x69
	}
	for frames > 0 {
		n := min(frames, s.params.PeriodFrames)
		if e := s.writeNative(s.scratch[:n*s.ring.frameBytes], true, tail, allowPaused); e != nil {
			return e
		}
		frames -= n
	}
	return nil
}
func (s *DSDSink) measureNative() error {
	st, e := s.dev.status()
	if e != nil {
		return e
	}
	if st.state == stateXrun || st.state == stateSuspended || st.state == stateDisconnected {
		return s.dev.stateError("native status", st.state)
	}
	var frames int64
	switch st.state {
	case stateRunning, stateDraining:
		if st.delay < 0 {
			return nil
		}
		frames = max(int64(0), s.run.written-st.delay)
	case statePaused:
		frames = int64(st.hwPtr)
	case stateSetup:
		frames = s.run.written
	default:
		return nil
	}
	frames = min(frames, s.run.written)
	played := s.run.base + s.run.contentAmong(frames)
	s.run.fold(frames)
	s.mu.Lock()
	s.played = max(s.played, min(played*int64(s.word), s.submitted))
	i := 0
	for i < s.ledgerN && s.ledger[i].end <= s.played {
		i++
	}
	if i > 0 {
		copy(s.ledger[:], s.ledger[i:s.ledgerN])
		s.ledgerN -= i
	}
	s.notify()
	s.mu.Unlock()
	return nil
}
func (s *DSDSink) watchNative(d time.Duration) error {
	s.mu.Lock()
	if s.releasing || s.activation != nil || (s.paused && !s.pauseApplied) || (!s.paused && (s.finishing || s.ring.pending() > 0)) {
		s.mu.Unlock()
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.waitCancel = cancel
	s.waitIdle = true
	s.mu.Unlock()
	defer cancel()
	_, e := s.dev.wait(ctx, d)
	if e != nil {
		return e
	}
	return s.measureNative()
}
func (s *DSDSink) pauseNative() error {
	s.mu.Lock()
	applied, at, released := s.pauseApplied, s.pauseAt, s.released
	s.mu.Unlock()
	if released {
		<-s.kick
		return nil
	}
	if !applied {
		if e := s.measureNative(); e != nil {
			return e
		}
		st, e := s.dev.status()
		if e != nil {
			return e
		}
		if s.cfg.Pause == PauseKernel && st.state == stateRunning {
			if e := s.dev.Pause(true); e != nil {
				return e
			}
		}
		s.mu.Lock()
		s.pauseApplied = true
		s.notify()
		s.mu.Unlock()
	}
	left := 30*time.Second - s.seams.now().Sub(at)
	if left <= 0 {
		if e := s.measureNative(); e != nil {
			return e
		}
		s.mu.Lock()
		if !s.pauseAt.Equal(at) {
			// Moved since it was read (PauseFor, B1174): not due.
			s.mu.Unlock()
			return nil
		}
		s.expiring = true
		playedFrames := s.played / int64(s.word)
		if playedFrames < s.ring.base {
			s.mu.Unlock()
			return errors.New("native retained prefix lost")
		}
		s.ring.wr = playedFrames
		s.mu.Unlock()
		if e := s.closeNative(); e != nil {
			return errors.Join(ErrReleaseUnconfirmed, e)
		}
		s.run = run{base: playedFrames}
		s.mu.Lock()
		s.released = true
		s.active = false
		s.notify()
		s.mu.Unlock()
		return nil
	}
	if s.cfg.Pause == PauseZeros {
		st, e := s.dev.status()
		if e != nil {
			return e
		}
		if st.state == stateRunning {
			return s.nativeSilence(s.params.PeriodFrames, false, true)
		}
	}
	e := s.watchNative(min(left, s.params.PeriodTime()))
	if errors.Is(e, context.Canceled) || ReasonOf(e) == ReasonCancelled {
		return nil
	}
	return e
}

// closeNative preserves teardown errors (the PCM release semantics are left
// untouched). The writer retains exclusive ownership through every ioctl and
// close, even when the caller has already received ErrReleaseUnconfirmed.
// Its close's own recover makes one that panics a failed close (B728 B12 PR 0).
func (s *DSDSink) closeNative() error {
	d := s.dev
	if d == nil {
		return nil
	}
	s.dev = nil
	err := releaseRecovered(d, s.cfg.Log, "the native sink's close")
	if err != nil {
		s.mu.Lock()
		s.cleanupErr = errors.Join(s.cleanupErr, ErrReleaseUnconfirmed, err)
		s.mu.Unlock()
	}
	return err
}

// expectedReleaseCancellation suppresses only the cancellation caused by an
// Immediate escalation. A device error established before that fence survives.
func (s *DSDSink) expectedReleaseCancellation(e error) bool {
	return s.immediate() && (errors.Is(e, context.Canceled) || ReasonOf(e) == ReasonCancelled)
}

var errNativeResumeFenced = errors.New("native resume fenced after status")

var errReopenFenced = errors.New("native reopen fenced")

// lifeCaused says whether e is what the sink's ended life (end, its error)
// made of an activation or a resume: a fence it tripped, or a wait it ended,
// by its own error or a device call it cancelled. Never a device's or an
// admission's failure, which is the sink's fault whenever it comes (B765
// round 3).
func lifeCaused(e, end error) bool {
	return errors.Is(e, ErrActivationFenced) || errors.Is(e, errNativeResumeFenced) || errors.Is(e, end) || errors.Is(e, context.Canceled) || ReasonOf(e) == ReasonCancelled
}
