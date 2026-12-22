package playback

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/acoseac/1-bit-bridge/internal/alsapcm"
	"github.com/acoseac/1-bit-bridge/internal/player/dsdconv"
	"github.com/acoseac/1-bit-bridge/internal/player/engine"
	"github.com/acoseac/1-bit-bridge/internal/player/format"
)

// stepKind is what the producer does next.
type stepKind int

const (
	stepStop       stepKind = iota // the session faulted, or ends
	stepWrite                      // the next chunk of the occurrence it writes
	stepWait                       // nothing to do until woken: a successor named or opened, the end, a resume
	stepTransition                 // drain the sink, close it, and open one for the next occurrence's transport
	stepFinish                     // play out the last content: finished, or the decode failure's fault
)

// gaplessRevoked is the reason of the revocation the producer makes when a
// gapless DSD successor's permission fails its check (the harness's path).
const gaplessRevoked = "gapless DSD authorization changed"

// String names k as the ProducerStep seam says it.
func (k stepKind) String() string {
	switch k {
	case stepStop:
		return "stop"
	case stepWrite:
		return "write"
	case stepWait:
		return "wait"
	case stepTransition:
		return "transition"
	case stepFinish:
		return "finish"
	}
	return "unknown"
}

type step struct {
	install bool
	// decided is a converted occurrence's join window decided (holdLocked):
	// what follows was settled, or the window ends, and the producer reads the
	// window next.
	decided bool
	kind    stepKind
	o       *occ
	wait    <-chan struct{}
	verdict *occ
}

// produce is the session's producer, the one goroutine that decodes, packs
// and writes, and the only one in the sink's producer side while it runs
// (Write, Drain, Cut, a transport's open). It writes each occurrence's
// frames straight after the last one's when their transports are one, with
// nothing between; for another transport it drains the sink, closes it and
// opens one for it, an honest gap; and once nothing follows it plays out
// what it gave the sink. It writes no frame twice and skips none, and never
// calls Recover: a sink that stops at an xrun or ends stops it, and the
// reporter reports the fault.
func (s *session) produce() {
	defer s.producerExit()
	samples := make([]int32, chunkFrames*alsapcm.Channels)
	packed := make([]byte, chunkFrames*alsapcm.Channels*4)
	for {
		st := s.next()
		s.b.producerStep(s.id, st)
		switch st.kind {
		case stepWrite:
			if st.install {
				s.installed(st.o, st.o.out, false)
			}
			if st.decided {
				s.b.converting("decided", st.o.id)
			}
			if !s.writeChunk(st.o, samples, packed) {
				return
			}
		case stepWait:
			if st.verdict != nil {
				s.b.unjudged(st.verdict.id)
			}
			if !s.waitWake(st.wait) {
				return
			}
		case stepTransition:
			if !s.transition(st.o) {
				return
			}
		case stepFinish:
			s.finish()
			return
		default:
			return
		}
	}
}

// producerExit answers the cuts still asked of the producer, which the
// callers make themselves from now on, and tells Start, when its first
// frames never reached the sink.
func (s *session) producerExit() {
	l := s.hold()
	defer l.release()
	l.lock()
	s.producerDone = true
	s.serveLocked()
	l.unlock()
	s.signalFirst(errors.New("player backend: the session stopped before its first frames reached the sink"))
	wake(s.wakeR)
}

// next decides the producer's next step.
func (s *session) next() step {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.serveLocked()
	s.awaitingJudgement = false
	if s.ctx.Err() != nil || s.fault != nil {
		return step{kind: stepStop}
	}
	if w := s.writing; w != nil {
		if !w.dropped {
			if w.stale {
				// Being handed off again (B728 B7): the engine's replacement
				// drops it, and wakes the producer.
				return step{kind: stepWait}
			}
			if w.holding {
				// A converted occurrence at its window point (B728 B11): its
				// last frames wait for what follows.
				return s.holdLocked(w)
			}
			return step{kind: stepWrite, o: w}
		}
		s.writing = nil
		s.closeOcc(w)
	}
	if s.decodeErr != nil {
		return step{kind: stepFinish}
	}
	o := s.toWriteLocked()
	if o == nil {
		if t := s.tailLocked(); t != nil && t.eof && s.endAfter == t.id {
			s.ending = true
			return step{kind: stepFinish}
		}
		return step{kind: stepWait}
	}
	if !o.opened() {
		return step{kind: stepWait, wait: o.done}
	}
	if o.stale {
		return step{kind: stepWait}
	}
	// One answer decides a join, Prepared's and this: Transport.Join, which
	// tells same-carrier PCM from DoP by kind, valid bits, logical rate and
	// packing version, never by format and rate alone; a DSD successor
	// joins only under its sink's policy too.
	c := s.cur
	gapless := c != nil && !c.drained && !c.closed && c.transport.Join(o.transport).Gapless && (o.plan == nil || c.policyID == o.plan.PolicyID)
	if gapless {
		if err := s.b.checkEdge(o.transport, o.plan, o.permission); err != nil {
			o.refused = &engine.Unplayable{Reason: "transition_unapproved", Detail: err.Error()}
			o.dropped = true
			wake(s.wakeR)
			return step{kind: stepFinish}
		}
		if s.unjudgedLocked(o) {
			if outFloorLocked(c) {
				return step{kind: stepTransition, o: o}
			}
			s.awaitingJudgement = true
			return step{kind: stepWait, wait: s.judged, verdict: o}
		}
		if o.plan != nil && o.permission != nil {
			s.mu.Unlock()
			err := s.b.checkPermission(s.ctx, o.permission, nil, edgeKey(o.transport, o.plan))
			var mine uint64
			if err != nil {
				mine = s.b.revoke(engine.RevokeInput{Session: s.id, Reason: gaplessRevoked})
			}
			s.mu.Lock()
			if err != nil {
				// The check's error where this revocation recorded the
				// session's cause and it stands; otherwise the cause recorded:
				// an earlier one (a revocation that came while the permission
				// was checked dropped o for it), which stands as it does in the
				// record, or a failed reading's, which replaced this one. Told by
				// what this revocation recorded (revoke), never by the cause's
				// words, which another revocation may share (backlog B853,
				// rounds 2 and 3).
				u := engine.Unplayable{Reason: "native_revoked", Detail: err.Error()}
				if s.nativeRevoked && s.revokedSeq != mine {
					u = *s.dsdRevokedLocked()
				}
				o.refused = &u
				o.dropped = true
				wake(s.wakeR)
				return step{kind: stepStop}
			}
			if s.ctx.Err() != nil || s.fault != nil {
				return step{kind: stepStop}
			}
			if o.dropped || s.cur != c {
				return step{kind: stepWait}
			}
		}
		s.b.rememberEdge(o.transport, o.plan, o.permission)
		if o.conv != nil {
			// A converted occurrence in a sink opened for PCM (B728 B11): the
			// sink's reopens check the node as the DAC its set was computed for.
			c.carryDSD(o.admitted)
		}
		// Gapless: its frames follow the last ones in the same sink.
		o.out, o.start = c, c.submitted
		s.writing = o
		return step{kind: stepWrite, o: o, install: true}
	}
	return step{kind: stepTransition, o: o}
}

// toWriteLocked is the first occurrence still to be written: not dropped
// and not all in its sink.
func (s *session) toWriteLocked() *occ {
	for _, o := range s.chain {
		if !o.dropped && !o.eof {
			return o
		}
	}
	return nil
}

// serveLocked makes the cuts asked of the producer, which is in no Write and
// no converter's read: a cut through a converted occurrence's join window
// (windowCutLocked) is made here alone, the producer's goroutine being the
// one that calls a converter, unless the producer is done, when the window
// can be submitted no more; a cut's request ends a converter's read too (B768).
func (s *session) serveLocked() {
	for len(s.reqs) > 0 {
		r := s.reqs[0]
		s.reqs[0] = nil
		s.reqs = s.reqs[1:]
		var ok bool
		var err error
		switch {
		case r.o.dropped:
			ok = true
		case r.o.crossed:
		case r.o.inWindowLocked() && s.producerDone:
		case r.o.inWindowLocked():
			ok, err = s.windowCutLocked(r.o.contPred, r.o)
		default:
			ok, err = s.sinkCutLocked(r.o)
		}
		r.done <- cutAnswer{ok: ok, err: err}
	}
}

// waitWake waits to be woken, or for also, until the session ends.
func (s *session) waitWake(also <-chan struct{}) bool {
	select {
	case <-s.wakeP:
	case <-also:
	case <-s.ctx.Done():
		return false
	}
	return true
}

// writeChunk decodes o's next chunk (the one its open decoded first, to
// begin with), packs it in o's sink's format and writes it. The end of o is
// eof; a decode that fails after content played is the session's fault,
// once what was decoded before it has played (finish). It reports false
// when the sink stopped taking frames or the session ends.
func (s *session) writeChunk(o *occ, samples []int32, packed []byte) bool {
	if o.plan != nil {
		return s.writeNativeChunk(o)
	}
	if o.conv != nil {
		return s.writeConvertedChunk(o, samples, packed)
	}
	buf, err := o.first, o.firstErr
	o.first, o.firstErr = nil, nil
	if buf == nil {
		var n int
		n, err = o.dec.ReadFrames(s.ctx, samples)
		buf = samples[:n]
	}
	if len(buf) > 0 {
		n, perr := format.Pack(packed, buf, o.pcm.ValidBits, o.out.transport.Format)
		if perr != nil {
			s.failDecode(o, perr)
			return true
		}
		if !s.writeAll(o, packed[:n], o.epoch) {
			return false
		}
	}
	switch {
	case err == nil:
		return true
	case errors.Is(err, io.EOF):
		s.mu.Lock()
		if s.writing == o && !o.dropped {
			o.eof = true
			s.writing = nil
			s.closeOcc(o)
		}
		s.mu.Unlock()
		wake(s.wakeR)
		return true
	case s.ctx.Err() != nil:
		return false
	}
	s.failDecode(o, err)
	return true
}

// failDecode records a decode of o that failed after content played: the
// producer plays out what it wrote, and the session faults then.
func (s *session) failDecode(o *occ, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if o.dropped || s.writing != o {
		return
	}
	s.decodeErr = &engine.Fault{Reason: engine.ReasonDecodeFailed, Occurrence: o.id, Frames: o.from + o.written,
		Detail: fmt.Sprintf("decoding occurrence %d failed after %d frames: %v", o.id, o.from+o.written, err)}
	s.writing = nil
	s.closeOcc(o)
}

// writeConvertedChunk is writeChunk for a converted occurrence (B728 B11):
// its converter's next frames, packed in its transport's format and written.
// The converter stops at its window point (dsdconv.ErrWindow), its frames
// before the window in the sink: the occurrence holds, and the producer's
// next step decides its window (holdLocked). At its end, its window's frames
// in the sink, it is closed, unless a successor's first bits are in its
// window (cont), which a cut of that successor needs its converter's snapshot
// for: it is then let go of once that successor is heard (retireLocked), cut
// or the session ends. What it read under an earlier epoch, before it went
// back to its window point (windowCutLocked), is not written, and neither is
// the rest of a chunk of an occurrence cut meanwhile.
func (s *session) writeConvertedChunk(o *occ, samples []int32, packed []byte) bool {
	l := s.hold()
	defer l.release()
	l.lock()
	s.serveLocked()
	if o.dropped || s.writing != o || o.holding {
		l.unlock()
		return true
	}
	if s.wctx == nil || s.wctx.Err() != nil {
		s.wctx, s.wcancel = context.WithCancel(s.ctx)
	}
	epoch, rctx := o.epoch, s.wctx
	l.unlock()
	n, err := o.conv.ReadFrames(rctx, samples)
	o.clipped.Store(o.conv.Clipped())
	if n > 0 {
		m, perr := format.Pack(packed, samples[:n], o.pcm.ValidBits, o.out.transport.Format)
		if perr != nil {
			s.failDecode(o, perr)
			return true
		}
		if !s.writeAll(o, packed[:m], epoch) {
			return false
		}
	}
	l.lock()
	if o.epoch != epoch || o.dropped || s.writing != o {
		l.unlock()
		return true
	}
	switch {
	case err == nil:
		l.unlock()
		return true
	case errors.Is(err, dsdconv.ErrWindow):
		o.holding, o.window = true, o.written
		l.unlock()
		s.b.converting("holding", o.id)
		return true
	case errors.Is(err, io.EOF):
		o.eof = true
		s.writing = nil
		if o.cont == nil {
			s.closeOcc(o)
		}
		l.unlock()
		s.saidClipping(o)
		wake(s.wakeR)
		s.b.converting("ended", o.id)
		return true
	case errors.Is(err, context.Canceled) && rctx.Err() != nil && s.ctx.Err() == nil:
		// A cut ended the read: the producer's next step serves it.
		l.unlock()
		return true
	case s.ctx.Err() != nil:
		l.unlock()
		return false
	}
	l.unlock()
	s.failDecode(o, err)
	return true
}

// writeAll hands b, o's packed frames read under its epoch, to o's sink. A
// cut that needs the producer ends the Write under way, and is served before
// the next one; a cut that drops o drops the rest of b with it, and so does
// o's return to its window point (a converted occurrence's, windowCutLocked),
// which moves its epoch. It reports false when the sink stops taking frames
// (an xrun, an end) or the session ends.
func (s *session) writeAll(o *occ, b []byte, epoch uint64) bool {
	fb := int64(format.PackedBytes(alsapcm.Channels, o.out.transport.Format))
	l := s.hold()
	defer l.release()
	for len(b) > 0 {
		l.lock()
		s.serveLocked()
		if o.dropped || s.writing != o || o.epoch != epoch {
			l.unlock()
			return true
		}
		if s.ctx.Err() != nil {
			l.unlock()
			return false
		}
		if s.releasedLocked() {
			// The session is released, by the engine's taking it before its
			// Release came or by that Release: the producer hands the sink
			// nothing more, at this write or any after it (B674 round 3).
			l.unlock()
			s.b.fenced("write")
			return false
		}
		if s.wctx == nil || s.wctx.Err() != nil {
			s.wctx, s.wcancel = context.WithCancel(s.ctx)
		}
		wctx, out := s.wctx, o.out
		s.inWrite = true
		l.unlock()
		n, err := out.sink.Write(wctx, b)
		l.lock()
		s.inWrite = false
		o.written += int64(n)
		out.submitted += int64(n)
		l.unlock()
		if n > 0 {
			s.signalFirst(nil)
			wake(s.wakeR)
		}
		b = b[int64(n)*fb:]
		switch {
		case err == nil:
		case alsapcm.ReasonOf(err) == alsapcm.ReasonCancelled && s.ctx.Err() == nil:
			// A cut asked the producer: served at the loop's top.
		default:
			s.signalFirst(err)
			wake(s.wakeR)
			return false
		}
	}
	return true
}

// transition moves the session to o's transport: the sink now playing
// drains, everything given to it played, and is closed; then a sink for o
// is opened, by the producer, or, while the session is paused, by the
// Resume, so a device another process took meanwhile refuses the resume.
// It reports false when the session cannot go on.
func (s *session) transition(o *occ) bool {
	l := s.hold()
	defer l.release()
	l.lock()
	old := s.cur
	l.unlock()
	if old != nil {
		if !old.drained {
			if err := s.drainOutput(old); err != nil {
				// The sink stopped (the reporter reads why from its state), or
				// the session ends.
				return false
			}
			l.lock()
			old.drained = true
			l.unlock()
			wake(s.wakeR)
			s.b.transportDrained()
		}
		s.closeOutput(old)
	}
	var out *output
	for out == nil {
		l.lock()
		s.serveLocked()
		if s.cur == old {
			s.cur = nil
		}
		// With no sink current, the reporter looks again: a pause that holds
		// no device reports its release only then (reportStep).
		switch {
		case s.ctx.Err() != nil:
			l.unlock()
			return false
		case o.dropped:
			stale := s.handed
			s.between, s.handed = nil, nil
			l.unlock()
			wake(s.wakeR)
			if stale != nil {
				s.closeClaimed(stale)
			}
			return true
		case s.handed != nil:
			out, s.handed, s.between = s.handed, nil, nil
			l.unlock()
		case s.paused:
			s.between = o
			l.unlock()
			s.b.waiting(o.id)
			wake(s.wakeR)
			if !s.waitWake(nil) {
				return false
			}
		case o.stale:
			// Being handed off again (B728 B7): the engine's replacement drops
			// it, and the producer's next step waits for that.
			l.unlock()
			return true
		case s.unjudgedLocked(o):
			judged := s.judged
			l.unlock()
			s.b.unjudged(o.id)
			if !s.waitWake(judged) {
				return false
			}
		case s.releaseErr != nil || s.fault != nil:
			// A cleanup never confirmed, or a fault, ends the session before
			// anything more is claimed or opened (B782): its first fault, else
			// the cleanup's.
			if s.fault == nil {
				s.fault = &engine.Fault{Reason: faultReason(s.releaseErr), Detail: s.releaseErr.Error()}
			}
			l.unlock()
			wake(s.wakeR)
			return false
		default:
			// The open claims the device from here: a pause holding no device
			// reports its release only once the claim is current or closed (B782).
			s.between, o.claimed = nil, true
			s.closing++
			l.unlock()
			var err error
			if out, err = s.openOutput(s.ctx, o); err != nil {
				if errors.Is(err, alsapcm.ErrPanicked) && !errors.Is(err, alsapcm.ErrReleaseUnconfirmed) {
					// A clean opener panic is the session's fault, recorded
					// before the open's claim goes, so no release is certified
					// between them (B782).
					released := s.ctx.Err() != nil || errors.Is(err, errReleased)
					l.lock()
					if !released && s.fault == nil {
						s.causedLocked(&engine.Fault{Reason: faultReason(err), Detail: "the device could not be opened for the next transport: " + err.Error()}, err)
					}
					o.claimed = false
					s.closing--
					l.unlock()
					wake(s.wakeR)
					return false
				}
				l.lock()
				o.claimed = false
				s.closing--
				l.unlock()
				wake(s.wakeR)
				return s.openFailed(o, err)
			}
		}
	}
	// The sink is already the session's (s.outs: the teardown closes it,
	// after every file), and it becomes the current one once it is in the
	// session's pause state. A pause that came while it opened found no
	// device to pause: the sink takes it before a frame is written to it, and
	// holds its device paused from then on, letting it go after the pause
	// release as any paused sink does. The command goes through call, never
	// under the session's lock: a sink whose writer the kernel holds answers
	// no command, and a Release must not wait on it. Until the sink is
	// current, a pause or a resume meanwhile is one with no device, which the
	// next turn follows. A native sink takes no command: it is current at once,
	// undecided until its decision ends (activateOutput), a pause it is adopted
	// into or one taken meanwhile reaching it as HoldAgain (B1233).
	l.lock()
	sinkPaused := false
	for {
		switch {
		case s.ctx.Err() != nil:
			l.unlock()
			return false
		case o.dropped:
			l.unlock()
			s.closeClaimed(out)
			return true
		case s.releasedLocked():
			// Released since the sink opened, by the producer or by a Resume
			// (handed): it is closed at once, never written to, and is never
			// the current one (B674 round 3).
			l.unlock()
			s.closeClaimed(out)
			s.b.fenced("adopt")
			return false
		case o.stale:
			o.claimed = false
			l.unlock()
			s.closeClaimed(out)
			return true
		case s.paused == sinkPaused || out.native != nil:
			if j, re := s.settleCheckedLocked(o, out); j.stale || j.revoke != "" {
				// Kept by a judgment that saw no check, on another identity than
				// its node's (B782): handed off again, never installed.
				o.claimed = false
				l.unlock()
				s.closeClaimed(out)
				if j.revoke != "" {
					s.b.Revoke(engine.RevokeInput{Session: s.id, Reason: j.revoke})
				} else {
					re.Replan(s.id, o.id, "its DSD plan left the effective set")
				}
				wake(s.wakeR)
				return true
			}
			if out.native != nil && s.paused {
				out.native.HoldAgain() // the pause it is adopted into, with no command (B1233)
			}
			s.currentLocked(o, out, s.paused)
			if out.native != nil {
				out.undecided, out.decided = true, make(chan struct{})
			}
			l.unlock()
			err := s.activateOutput(s.ctx, o, out)
			l.lock()
			o.claimed = false
			released, revoked := s.releasedLocked(), s.nativeRevoked
			taken := (o.dropped || o.stale) && !o.leading && (errors.Is(err, errReplanned) || errors.Is(err, alsapcm.ErrActivationFenced))
			l.unlock()
			ok := func() bool {
				switch {
				case err == nil:
					return true
				case released:
					s.b.fenced("activate")
					return false
				case revoked:
					return s.openFailed(o, err)
				case errors.Is(err, errUnjudged):
					return s.awaitReplan(o, out, err)
				case taken:
					return s.unadopt(o, out)
				}
				return s.openFailed(o, err)
			}()
			// Whatever the decision answered, its undecided state ends (B1233).
			l.lock()
			s.endUndecidedLocked(out)
			l.unlock()
			return ok
		}
		cmd := out.sink.Pause
		if sinkPaused {
			cmd = out.sink.Resume
		}
		s.aligning = out.sink
		l.unlock()
		err := s.call(s.ctx, cmd)
		l.lock()
		s.aligning = nil
		switch {
		case s.ctx.Err() != nil:
			l.unlock()
			return false
		case err != nil:
			// The sink took neither (it ended: the reporter reads why from its
			// state). It is current as it is.
			s.currentLocked(o, out, false)
			o.claimed = false
			l.unlock()
			return true
		}
		sinkPaused = !sinkPaused
	}
}

// unadopt closes an output fenced before content reached it and resumes
// the queue. Its close still determines whether the device was released.
func (s *session) unadopt(o *occ, out *output) bool {
	s.detach(o, out)
	wake(s.wakeP)
	wake(s.wakeR)
	return true
}

// closeClaimed closes out, a sink opened for an occurrence and never made
// current, and lets the claim its open took go once that close has returned
// (B782).
func (s *session) closeClaimed(out *output) {
	s.closeOutput(out)
	s.mu.Lock()
	s.closing--
	s.mu.Unlock()
	wake(s.wakeR)
}

// detach takes out, adopted for o and fenced before content reached it, back
// from the session under its lock (no current output, no occurrence written,
// the identity its node passed kept for o, its close outstanding) and closes
// it outside the lock (B782). A pause stays the pause it was: a release sent
// stays sent, a release armed stays armed, and one the sink held is armed to
// be reported once no device is held. The lock is held through a lockHold, so
// an arm that panics lets it go.
func (s *session) detach(o *occ, out *output) {
	l := s.hold()
	defer l.release()
	l.lock()
	if s.cur == out {
		s.cur = nil
	}
	s.endUndecidedLocked(out)
	if s.writing == o {
		s.writing = nil
		if o.dropped {
			s.closeOcc(o)
		}
	}
	o.checked = out.openedIdentity()
	o.out, o.claimed = nil, false
	s.closing++
	if out.native != nil {
		s.detached = out // its cleanup still collected (currentCleanedLocked, B1186)
	}
	if s.relRevoked == out {
		s.relRevoked = nil // the pause's release is armed below (B1233)
	}
	if s.paused && !s.relSent && s.relStop == nil {
		s.armReleaseLocked(s.b.dsdNow())
	}
	l.unlock()
	s.closeOutput(out)
	l.lock()
	if s.detached == out {
		s.detached = nil
	}
	s.closing--
	l.unlock()
	wake(s.wakeR)
}

// awaitReplan is an activation refused errUnjudged (B782): a set published
// since its read of the policy plays o's rate under another plan and has not
// judged o yet. The output is detached and closed, nothing written to it,
// before anything waits, so no Pause, Resume or write finds it; then the
// producer waits on its own goroutine for the reconciliation, which marks o
// stale and hands it off again, and for the replacement or an edit that drops
// it, then goes on to what follows. One bound, armed once here, covers both
// waits. A release ends the wait at the activation's fence, a fault or a drop
// goes on to the producer's next step, and the session's DSD stopped, the
// bound's end or a judgment that hands nothing off answer the activation's
// refusal (openFailed): the old plan is never opened again. A stale o stays
// held back whatever a later judgment keeps.
func (s *session) awaitReplan(o *occ, out *output, err error) bool {
	expired := make(chan struct{})
	defer s.b.cfg.AfterFunc(engine.CallTimeout, func() { close(expired) })()
	s.detach(o, out)
	wake(s.wakeR)
	l := s.hold()
	defer l.release()
	for {
		l.lock()
		s.serveLocked()
		switch {
		case s.ctx.Err() != nil:
			l.unlock()
			return false
		case s.releasedLocked():
			l.unlock()
			s.b.fenced("activate")
			return false
		case o.dropped || s.fault != nil:
			l.unlock()
			return true
		case s.nativeRevoked || signalled(expired) || !o.stale && !s.unjudgedLocked(o):
			l.unlock()
			return s.openFailed(o, err)
		}
		judged, stale := s.judged, o.stale
		l.unlock()
		if stale {
			s.b.producerStep(s.id, step{kind: stepWait, o: o})
		} else {
			s.b.unjudged(o.id)
		}
		select {
		case <-judged:
		case <-s.wakeP:
		case <-s.released:
		case <-s.ctx.Done():
		case <-expired:
		}
	}
}

// currentLocked makes out, the sink just opened for o, the current one,
// and o the occurrence the producer writes; paused says the sink holds the
// session's pause. s.mu is held.
func (s *session) currentLocked(o *occ, out *output, paused bool) {
	s.cur = out
	s.closing-- // the claim its open took is the current sink's now (B782)
	o.out, o.start, o.transport = out, 0, out.transport
	s.writing = o
	if paused {
		// The sink takes the pause it is adopted into, the same pause: its
		// sequence, due instant and release sent stand, and the sink reports
		// its own release from now on, no arm of no device beside it (B782).
		_ = s.stopReleaseLocked()
		s.relFired = false
	}
}

// openFailed settles a transport's sink that did not open: a DAC that takes
// none of its packings refuses o before any of it played, and the session
// waits for what follows; any other refusal (busy, the check after open, the
// unit gone) ends the session with a fault, after content played.
func (s *session) openFailed(o *occ, err error) bool {
	if s.ctx.Err() != nil || errors.Is(err, errReleased) {
		// The session ends, released before or at the open (B674 round 3):
		// no fault.
		return false
	}
	var te *transportError
	var selected bool
	s.mu.Lock()
	ok := errors.As(err, &te)
	if ok {
		if !o.dropped {
			o.refused = &engine.Unplayable{Reason: ReasonTransport, Detail: te.Error()}
			o.dropped = true
			s.closeOcc(o)
		}
	} else if s.fault == nil {
		s.causedLocked(&engine.Fault{Reason: faultReason(err), Detail: "the device could not be opened for the next transport: " + err.Error()}, err)
		selected = true
	}
	s.mu.Unlock()
	if selected {
		s.b.faulted(s.id, o.id)
	}
	wake(s.wakeR)
	return ok
}

// finish plays out the last content: the sink drains, and the session is
// finished, everything handed off played, or faults with the decode failure
// it played out to.
func (s *session) finish() {
	s.mu.Lock()
	out := s.cur
	if out != nil && (out.drained || out.closed) {
		out = nil
	}
	s.mu.Unlock()
	if out != nil {
		if err := s.drainOutput(out); err != nil {
			return
		}
		s.mu.Lock()
		out.drained = true
		s.mu.Unlock()
		s.closeOutput(out)
	}
	s.mu.Lock()
	if s.decodeErr != nil {
		s.fault = s.decodeErr
	} else {
		s.drained = true
	}
	s.mu.Unlock()
	wake(s.wakeR)
}
