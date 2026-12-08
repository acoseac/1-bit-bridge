package alsapcm

import (
	"context"
	"fmt"
	"runtime"
	"runtime/debug"
	"time"
)

// sinkPanicMessage is the line a panic the sink's writer recovers is logged
// with.
const sinkPanicMessage = "player: a panic was recovered in the sink's writer; the sink ends and closes its device"

// How a pause pauses, as SinkStats.PausedBy names it.
const (
	pausedKernel = "pause" // the kernel's PAUSE
	pausedZeros  = "zeros" // the stream runs on, on zeros
	pausedIdle   = "idle"  // the stream had not started: nothing is written
)

// doneCtx is a context that is already done. A wait the writer starts with
// a command pending runs with it, so the wait ends at once and the writer
// takes the command.
var doneCtx = func() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}()

// loop is the writer, the one goroutine that drives the device. It takes
// one command at a time, and between commands feeds the device, holds a
// pause, or waits. A panic on it ends the sink (recovered).
func (s *Sink) loop() {
	defer close(s.exited)
	defer s.recovered()
	for {
		c, done := s.next()
		if done {
			return
		}
		if c != nil {
			s.doing = c
			reply, err := s.do(c)
			s.doing = nil
			if reply {
				c.reply <- err
			}
			continue
		}
		if s.drainCmd != nil && s.drainCmd.ctx.Err() != nil {
			s.abandonDrain()
			continue
		}
		switch s.state {
		case SinkPlaying, SinkDraining:
			s.feed()
		case SinkPaused:
			s.hold()
		default:
			s.idle()
		}
	}
}

// lockW is the writer's hold of the sink's lock: every hold the writer
// takes goes through it, so its recover can let go of one a panic left held
// (wHeld is the writer's alone).
func (s *Sink) lockW() {
	s.mu.Lock()
	s.wHeld = true
}

// unlockW lets go of the writer's hold of the sink's lock.
func (s *Sink) unlockW() {
	s.wHeld = false
	s.mu.Unlock()
}

// recovered ends the sink when its writer panics: it recovers the panic,
// lets go of the sink's lock if the writer held it, logs the panic once
// (where, the endpoint, its stack, and its value only when it is the
// runtime's own error, which carries nothing the sink was handed), closes
// the device, and ends the sink typed ReasonPanicked, which answers the
// command the writer was carrying out, a Drain under way and every command
// waiting, and wakes a producer that waits for room. A writer that
// returned finds nothing to recover.
func (s *Sink) recovered() {
	r := recover()
	if r == nil {
		return
	}
	if s.wHeld {
		s.unlockW()
	}
	attrs := []any{"where", "the sink's writer", "endpoint", s.ep().String(), "stack", string(debug.Stack())}
	if rerr, ok := r.(runtime.Error); ok {
		attrs = append(attrs, "error", rerr.Error())
	}
	s.log.Error(sinkPanicMessage, attrs...)
	s.closeAfterPanic()
	err := &Error{Reason: ReasonPanicked, Op: "sink", Endpoint: s.ep(), Detail: "the sink's writer panicked: the sink ended and closed its device, and the log has why"}
	drain := s.drainCmd
	s.end(err, err)
	if c := s.doing; c != nil && c != drain {
		s.doing = nil
		c.reply <- s.doneError(c.op)
	}
}

// closeAfterPanic closes the device after the writer panicked. The panic
// may have come from the device's own calls, so a second one from its close
// is let go of, said, and the device left as it is: the sink still ends, and
// what waits on the writer is answered.
func (s *Sink) closeAfterPanic() {
	defer func() {
		if r := recover(); r != nil {
			if s.wHeld {
				s.unlockW()
			}
			s.dev = nil
			s.log.Error("player: the sink's device could not be closed after its writer panicked: the close panicked too, and the device may still be open", "endpoint", s.ep().String())
		}
	}()
	s.closeDevice()
}

// next takes the next command, and reports whether the sink is done.
func (s *Sink) next() (*sinkCmd, bool) {
	s.lockW()
	defer s.unlockW()
	if s.state == SinkStopped || s.state == SinkEnded {
		return nil, true
	}
	if len(s.cmds) == 0 {
		return nil, false
	}
	c := s.cmds[0]
	s.cmds[0] = nil
	s.cmds = s.cmds[1:]
	return c, false
}

// do carries out one command, and reports whether it is answered now: a
// Drain is answered when the drain ends.
func (s *Sink) do(c *sinkCmd) (bool, error) {
	switch c.op {
	case opPause:
		return true, s.pause()
	case opResume:
		return true, s.resume()
	case opRecover:
		return true, s.recover()
	case opDrain:
		return s.startDrain(c)
	}
	return true, s.drop()
}

// waitContext is the context a wait on the device runs with: it ends with
// the sink's life, at the next command (command cancels it), and when the
// Drain under way is cancelled (startDrain's callback cancels it). With a
// command already pending, or that Drain's context already ended, it is
// done, so the wait ends at once: the callback cancels under the lock this
// looks under, so a cancel that came after the loop last looked at the
// drain is seen here or cancels what this returns, never neither.
func (s *Sink) waitContext() context.Context {
	s.lockW()
	defer s.unlockW()
	if len(s.cmds) > 0 || (s.held && s.state == SinkPaused) || (s.drainCmd != nil && s.drainCmd.ctx.Err() != nil) {
		return doneCtx
	}
	if s.wake == nil || s.wake.Err() != nil {
		s.wake, s.wakeStop = context.WithCancel(s.life)
	}
	return s.wake
}

// feed writes the next frames of the lookahead, at most a period, and
// measures. With nothing to write it waits on the stream for frames or a
// command (watch), or, draining, has the kernel play out the buffer.
func (s *Sink) feed() {
	ctx := s.waitContext()
	s.lockW()
	chunk := s.ring.span(s.ring.wr, min(s.ring.pending(), int64(s.params.PeriodFrames)))
	if len(chunk) > 0 {
		// The chunk is the kernel's from here on, written or about to be: a
		// Cut leaves it alone until wrote has accounted for it.
		s.inflight = s.ring.wr + int64(len(chunk)/s.ring.frameBytes)
	}
	s.unlockW()
	if len(chunk) == 0 {
		if s.state == SinkDraining {
			s.finishDrain()
		} else {
			s.watch()
		}
		return
	}
	n, err := s.dev.Write(ctx, chunk)
	if !s.wrote(int64(n), false) {
		return
	}
	if err != nil {
		s.fault(err, "write")
		return
	}
	if _, err := s.measure(); err != nil {
		s.fault(err, "status")
	}
}

// watch waits, with the stream open and nothing to write, for frames, a
// command or the end of the sink's life. A stream that runs plays on
// meanwhile, and the kernel can stop it with no write to find out: an
// underrun, a suspend, a device gone each raise an error condition, which
// the wait watches for (Device.wait, settle). It measures each period, so
// the position moves while the producer is late. A Write that submits
// frames while the writer watches ends the wait.
func (s *Sink) watch() {
	ctx := s.waitContext()
	s.lockW()
	if s.ring.pending() > 0 {
		s.unlockW()
		return
	}
	s.watching = true
	s.unlockW()
	rev, err := s.dev.wait(ctx, max(s.params.PeriodTime(), time.Millisecond))
	s.lockW()
	s.watching = false
	s.unlockW()
	s.settle(ctx, rev, err, "wait")
	if err == nil && rev == 0 {
		if _, err := s.measure(); err != nil {
			s.fault(err, "status")
		}
	}
}

// idle waits for a command, or the end of the sink's life, where there is
// no stream to watch: stopped at an xrun, or released.
func (s *Sink) idle() {
	select {
	case <-s.kick:
	case <-s.life.Done():
		err := &Error{Reason: ReasonCancelled, Op: "sink", Endpoint: s.ep(), Detail: "the sink's context ended", Err: s.life.Err()}
		s.end(err, err)
	}
}

// wrote records n frames written to the kernel, content or silence. It
// reports false, having ended the sink, when the run's record has no room
// for them: a pause by zeros reserves the segments it needs, so that is a
// defect, and a position kept without the record would lie. Content ends
// the write under way (inflight) in the step that moves wr past what it
// wrote, so a Cut never finds those frames neither in flight nor written.
func (s *Sink) wrote(n int64, silence bool) bool {
	if n <= 0 {
		if !silence {
			s.lockW()
			s.inflight = 0
			s.unlockW()
		}
		return true
	}
	if !s.run.add(n, silence) {
		err := &Error{Reason: ReasonBadState, Op: "write", Endpoint: s.ep(),
			Detail: "the record of content and silence written is full: the position could not be kept"}
		s.end(err, err)
		return false
	}
	s.unexplained = 0
	c := s.dev.Counters()
	s.lockW()
	s.live = c
	if silence {
		s.silence += n
	} else {
		s.ring.written(n)
		s.inflight = 0
	}
	s.unlockW()
	if !silence {
		poke(s.room)
	}
	return true
}

// fault settles an error from the device. A cancel ends a wait for a
// command, unless the sink's life is over; an xrun stops the sink until
// Recover; anything else, a disconnect, a suspend, a stall, ends it.
func (s *Sink) fault(err error, op string) {
	switch ReasonOf(err) {
	case ReasonCancelled:
		if s.life.Err() != nil {
			s.end(err, err)
		}
	case ReasonXrun:
		s.xrun(err, op)
	default:
		s.end(err, err)
	}
}

// measure asks the kernel how much of the run it has played and
// establishes the content played from it, and returns the stream's state.
// While the stream runs or drains, what it holds is STATUS's delay, the
// driver's own included; before it starts, all of the run, though STATUS
// reports a delay of 0 there; while it is paused, where the delay is 0
// too, what lies between its pointers. A reading this cannot use leaves
// what was established.
func (s *Sink) measure() (State, error) {
	st, err := s.dev.Status()
	if err != nil {
		return 0, err
	}
	var queued int64
	switch st.State {
	case stateRunning, stateDraining:
		if st.Delay < 0 {
			return st.State, nil
		}
		queued = min(st.Delay, s.run.written)
	case statePrepared:
		queued = s.run.written
	case statePaused:
		queued = int64(st.ApplPtr - st.HWPtr)
		if queued < 0 || queued > s.run.written {
			return st.State, nil
		}
	default:
		return st.State, s.dev.stateError("status", int32(st.State))
	}
	s.establish(s.run.written-queued, st.State, queued)
	return st.State, nil
}

// establish records that the kernel has played the first p frames of the
// run, and the content among them, past what the run began with, as
// played. Neither goes back, and the position never passes what was
// written.
func (s *Sink) establish(p int64, stream State, queued int64) {
	s.runPlayed = max(s.runPlayed, p)
	s.run.fold(s.runPlayed)
	played := s.run.base + s.run.contentAmong(s.runPlayed)
	at := s.now()
	s.lockW()
	s.pos.Played = min(max(s.pos.Played, played), s.ring.wr)
	s.pos.Stream, s.pos.Queued, s.pos.Measured = stream, queued, at
	s.unlockW()
}

// xrun stops the sink at an underrun. The kernel stops a stream once its
// pointer reaches the last frame written, so every frame written was
// consumed: the content played is all of it, the gap is at its end, and
// the frames still held play after Recover. What the DAC was sent between
// the underrun and the stop is the driver's to say, not the sink's. A
// Drain under way ends with the xrun.
func (s *Sink) xrun(err error, op string) {
	s.xrunPaused = s.state == SinkPaused
	s.runPlayed = s.run.written
	s.run.fold(s.run.written)
	at := s.now()
	s.lockW()
	s.pos.Played, s.pos.Queued, s.pos.Stream, s.pos.Measured = s.ring.wr, 0, State(stateXrun), at
	s.gaps[s.ngaps%maxGaps] = Gap{At: s.ring.wr, Lookahead: s.ring.pending(), Op: op, Noticed: at}
	s.ngaps++
	s.setStateLocked(SinkXrun, err)
	s.unlockW()
	s.answerDrain(err)
}

// setStateLocked moves the sink to st, with s.mu held, and tells whoever
// waits on Changed, or for room.
func (s *Sink) setStateLocked(st SinkState, err error) {
	s.state, s.err = st, err
	close(s.changed)
	s.changed = make(chan struct{})
	poke(s.room)
}

// end closes the device and ends the sink: stopped when err is nil, ended
// with err otherwise. A Drain under way is answered with drainErr, and the
// commands still waiting with the end.
func (s *Sink) end(err, drainErr error) {
	s.closeDevice()
	st := SinkStopped
	if err != nil {
		st = SinkEnded
	}
	s.lockW()
	s.setStateLocked(st, err)
	cmds := s.cmds
	s.cmds = nil
	if s.wakeStop != nil {
		s.wakeStop()
	}
	s.unlockW()
	s.answerDrain(drainErr)
	for _, c := range cmds {
		c.reply <- s.doneError(c.op)
	}
}

// doneError is the answer to op once the sink is done: nothing for a
// Drop, and why the sink stopped for anything else.
func (s *Sink) doneError(op sinkOp) error {
	switch {
	case op == opDrop:
		return nil
	case s.state == SinkStopped:
		return s.stoppedError(sinkOpNames[op])
	}
	return &Error{Reason: ReasonOf(s.err), Op: sinkOpNames[op], Endpoint: s.ep(), Detail: "the sink has ended", Err: s.err}
}

// closeDevice closes the device, which drops the stream and frees its
// parameters first, once. close(2)'s own error changes nothing: the
// descriptor is gone either way.
func (s *Sink) closeDevice() {
	if s.dev == nil {
		return
	}
	c := s.dev.Counters()
	_ = s.dev.Close()
	s.dev = nil
	s.lockW()
	s.counters = addCounters(s.counters, c)
	s.live = Counters{}
	s.unlockW()
}

// addCounters sums two devices' counters.
func addCounters(a, b Counters) Counters {
	return Counters{Writes: a.Writes + b.Writes, Partial: a.Partial + b.Partial, Waits: a.Waits + b.Waits, Interrupted: a.Interrupted + b.Interrupted}
}

// badState refuses op in the sink's state. A sink an xrun stopped refuses
// with the xrun, as Write does, so a caller that recovers on an xrun
// recovers whichever call found it.
func (s *Sink) badState(op string) error {
	detail := "the sink is " + s.state.String()
	switch s.state {
	case SinkXrun:
		return &Error{Reason: ReasonOf(s.err), Op: op, Endpoint: s.ep(), Detail: "the sink stopped at an xrun: recover or drop it", Err: s.err}
	case SinkPaused, SinkReleased:
		detail = "the sink is " + s.state.String() + ": resume or drop it"
	case SinkPlaying, SinkDraining:
		detail = "the sink is " + s.state.String() + ": nothing stopped it"
	}
	return &Error{Reason: ReasonBadState, Op: op, Endpoint: s.ep(), Detail: detail}
}

// pause pauses: a stream that has not started by writing nothing more; one
// that runs with the kernel's PAUSE when the mode allows and the hardware
// offers it, and otherwise with zeros, which the writer then writes after
// what is queued. A pause by zeros needs two free segments in the run's
// record, its silence and the content after it. A drain under way waits
// for the resume.
func (s *Sink) pause() error {
	switch s.state {
	case SinkPaused, SinkReleased:
		return nil
	case SinkXrun:
		return s.badState("pause")
	}
	stream, err := s.measure()
	if err != nil {
		s.fault(err, "pause")
		return err
	}
	by := pausedZeros
	switch {
	case stream == statePrepared:
		by = pausedIdle
	case s.cfg.Pause != PauseZeros && s.params.CanPause():
		err := s.dev.Pause(true)
		switch {
		case err == nil:
			by = pausedKernel
			if _, err := s.measure(); err != nil {
				s.fault(err, "pause")
				return err
			}
		case ReasonOf(err) == ReasonNotSupported && s.cfg.Pause == PauseAuto:
			// The setup offered PAUSE and the kernel refused it: zeros.
		case ReasonOf(err) == ReasonNotSupported:
			return err
		default:
			s.fault(err, "pause")
			return err
		}
	}
	if by == pausedZeros && s.run.room() < 2 {
		return &Error{Reason: ReasonBadState, Op: "pause", Endpoint: s.ep(),
			Detail: "too many pauses by zeros within one hardware buffer: pause again once it has played"}
	}
	s.unexplained = 0
	s.deadline = s.now().Add(s.cfg.ReleaseAfter)
	s.lockW()
	s.pausedBy = by
	s.pauses++
	s.setStateLocked(SinkPaused, nil)
	s.unlockW()
	return nil
}

// hold keeps a pause until a command or the release. A pause by zeros
// writes a period of zeros and measures; a pause by PAUSE, or of a stream
// that had not started, waits for an error condition on the stream (a
// suspend, a device gone) until the release is due.
func (s *Sink) hold() {
	now := s.now() // first: a hold given before the take below is never missed (B1227)
	s.lockW()
	held := s.held
	s.held = false
	s.unlockW()
	if held {
		now = s.now() // the interval runs from a reading after the hold was given
		if until := now.Add(s.cfg.ReleaseAfter); until.After(s.deadline) {
			s.deadline = until
		}
	}
	left := s.deadline.Sub(now)
	if left <= 0 {
		s.release()
		return
	}
	ctx := s.waitContext()
	if s.pausedBy == pausedZeros {
		n, err := s.dev.Write(ctx, s.zeros)
		if !s.wrote(int64(n), true) {
			return
		}
		if err != nil {
			s.fault(err, "pause")
			return
		}
		if _, err := s.measure(); err != nil {
			s.fault(err, "status")
		}
		return
	}
	rev, err := s.dev.wait(ctx, left)
	s.settle(ctx, rev, err, "pause")
}

// settle settles how a wait on the stream ended (watch, hold), op naming
// the wait: a cancel ends the sink when its life is over, and is otherwise
// a command or frames for the writer; a timeout is nothing; an error
// condition is a device gone, or a state explain types. One the state
// explains away twice in a row is a kernel that keeps waking the wait for
// nothing, and ends the sink.
func (s *Sink) settle(ctx context.Context, rev int16, err error, op string) {
	switch {
	case err != nil:
		if ctx.Err() == nil {
			kerr := s.dev.kernelError("poll", err)
			s.end(kerr, kerr)
		} else if s.life.Err() != nil {
			cerr := &Error{Reason: ReasonCancelled, Op: op, Endpoint: s.ep(), Err: s.life.Err()}
			s.end(cerr, cerr)
		}
	case rev == 0:
		s.unexplained = 0
	case rev&(pollHup|pollNval) != 0:
		derr := &Error{Reason: ReasonDisconnected, Op: op, Endpoint: s.ep(), Detail: "the device went away", Err: pollEvents(rev)}
		s.end(derr, derr)
	case rev&pollErr != 0:
		if err := s.dev.explain(op); err != nil {
			s.fault(err, op)
			return
		}
		if s.unexplained++; s.unexplained > 1 {
			kerr := &Error{Reason: ReasonKernel, Op: op, Endpoint: s.ep(),
				Detail: "poll keeps reporting an error the stream's state does not explain"}
			s.end(kerr, kerr)
		}
	}
}

// release lets the device go after a pause has held it for ReleaseAfter,
// and keeps the position: the frames the DAC had not played are taken back
// from what was written, and written again first when Resume opens the
// device again. Frames the store no longer holds cannot be given again,
// and the sink ends rather than skip them.
func (s *Sink) release() {
	if _, err := s.measure(); err != nil {
		s.fault(err, "pause")
		return
	}
	unplayed := s.run.content - s.run.contentAmong(s.runPlayed)
	s.lockW()
	kept := s.ring.wr - s.ring.base
	s.unlockW()
	if unplayed > kept {
		err := &Error{Reason: ReasonBadState, Op: "release", Endpoint: s.ep(), Detail: fmt.Sprintf(
			"the %d frames the DAC had not played are not all held (%d are): a release would skip them", unplayed, kept)}
		s.end(err, err)
		return
	}
	s.closeDevice()
	s.lockW()
	s.ring.wr -= unplayed
	s.pos.Played, s.pos.Queued = s.ring.wr, 0
	s.releases++
	s.setStateLocked(SinkReleased, nil)
	s.unlockW()
}

// playing is the state a sink plays on in: draining when a Drain waits.
func (s *Sink) playing() SinkState {
	if s.drainCmd != nil {
		return SinkDraining
	}
	return SinkPlaying
}

// resume plays on: PAUSE released, zeros no longer written, or, for a
// released sink, the device opened again.
func (s *Sink) resume() error {
	switch s.state {
	case SinkPlaying, SinkDraining:
		return nil
	case SinkReleased:
		return s.reopen()
	case SinkXrun:
		return s.badState("resume")
	}
	if s.pausedBy == pausedKernel {
		if err := s.dev.Pause(false); err != nil {
			s.fault(err, "resume")
			return err
		}
		if _, err := s.measure(); err != nil {
			s.fault(err, "status")
			return err
		}
	}
	s.lockW()
	s.setStateLocked(s.playing(), nil)
	s.unlockW()
	return nil
}

// reopen opens the device again for a released sink, with the same
// parameters, which the kernel commits exactly or refuses, at the endpoint
// Locate names now, or the one the sink had open when there is no Locate:
// a card renumbered while the device was free is opened where it is, and
// Admit checks the node opened. A refusal, busy above all, leaves the sink
// released, the frames it kept untouched. A new run starts at the first
// content frame the DAC had not played.
func (s *Sink) reopen() error {
	ep := s.ep()
	if s.cfg.Locate != nil {
		at, err := s.cfg.Locate(s.life)
		if err != nil {
			return &Error{Reason: ReasonNotLocated, Op: "resume", Endpoint: ep, Detail: "no endpoint could be located for the reopen", Err: err}
		}
		ep = at
	}
	dev, err := s.open(ep, s.devCfg)
	if err != nil {
		return err
	}
	// The device opened is closed on every way out but the one that adopts
	// it: a refusal, and a panic in the check after open, which ends the sink
	// (recovered).
	adopted := false
	defer func() {
		if !adopted {
			_ = dev.Close()
		}
	}()
	p := dev.Params()
	if err := checkSetup(s.cfg, p); err != nil {
		return err
	}
	if int64(p.BufferFrames)+int64(p.PeriodFrames) > s.ring.frames {
		return &Error{Reason: ReasonBadConfig, Op: "resume", Endpoint: ep, Detail: fmt.Sprintf(
			"the device came back with a buffer of %d frames, which the store of %d cannot hold with a period more", p.BufferFrames, s.ring.frames)}
	}
	if err := admit(s.cfg.Admit, dev, ep, "resume"); err != nil {
		return err
	}
	s.endpoint.Store(&ep)
	if need := p.PeriodFrames * p.FrameBytes(); need > cap(s.zeros) {
		s.zeros = make([]byte, need)
	} else {
		s.zeros = s.zeros[:need]
	}
	s.dev, adopted = dev, true
	s.runPlayed = 0
	s.lockW()
	s.run = run{base: s.ring.wr}
	s.params = p
	s.ring.keep = int64(p.BufferFrames)
	s.pos.Stream, s.pos.Queued = State(statePrepared), 0
	s.reopens++
	s.setStateLocked(s.playing(), nil)
	s.unlockW()
	return nil
}

// recover prepares a stream an xrun stopped, and plays on from the next
// content frame: a new run starts where the content played ends. A sink
// the xrun stopped while paused (by zeros that came too late) stays paused
// on the prepared stream, writing nothing until Resume, and its release
// stays due when the pause began.
func (s *Sink) recover() error {
	if s.state != SinkXrun {
		return s.badState("recover")
	}
	if err := s.dev.Prepare(); err != nil {
		s.fault(err, "recover")
		return err
	}
	at := s.now()
	s.runPlayed = 0
	s.lockW()
	s.run = run{base: s.ring.wr}
	s.gaps[(s.ngaps-1)%maxGaps].Recovered = at
	s.pos.Stream, s.pos.Queued = State(statePrepared), 0
	if s.xrunPaused {
		s.pausedBy = pausedIdle
		s.setStateLocked(SinkPaused, nil)
	} else {
		s.setStateLocked(SinkPlaying, nil)
	}
	s.unlockW()
	return nil
}

// startDrain takes a Drain: the producer is done, and the writer goes on
// writing what the store holds, pauses included, until it is empty and
// finishDrain has the kernel play out the buffer. It is answered then, or
// when the drain ends some other way. The drain's context ending wakes the
// writer, which drops the stream (abandonDrain). The callback that wakes it
// cancels a wait only while its own Drain is under way: one that runs late,
// after the Drain was answered (an xrun), leaves the next Drain's waits
// alone.
func (s *Sink) startDrain(c *sinkCmd) (bool, error) {
	if s.state != SinkPlaying {
		return true, s.badState("drain")
	}
	s.lockW()
	s.drainCmd = c
	s.finishing = true
	s.setStateLocked(SinkDraining, nil)
	s.unlockW()
	s.drainStop = s.afterFunc(c.ctx, func() {
		// The callback runs on a goroutine of its own, never the writer's.
		s.mu.Lock()
		if s.drainCmd == c && s.wakeStop != nil {
			s.wakeStop()
		}
		s.mu.Unlock()
		poke(s.kick)
	})
	return false, nil
}

// answerDrain answers the Drain under way, if there is one, with err, once
// the sink no longer counts it as under way: its caller acts on the answer
// at once, and a Recover sent the moment a Drain reports an xrun must not
// find the drain still playing out its last frames.
func (s *Sink) answerDrain(err error) {
	c := s.drainCmd
	if c == nil {
		return
	}
	// A Drain whose start a panic cut short has no stop, and a stop is
	// called once, a panic in it included.
	if stop := s.drainStop; stop != nil {
		s.drainStop = nil
		stop()
	}
	s.lockW()
	s.drainCmd = nil
	s.finishing, s.finalDrain = false, false
	s.unlockW()
	c.reply <- err
}

// finishDrain has the kernel play out the buffer once the store is empty,
// with Device.Drain's bound, closes the device, and answers the Drain: the
// sink is stopped. A command that came first is taken first; once the
// kernel drains, the sender lets nothing but a Drop through, since an
// interrupted Device.Drain drops the stream and cuts off its end.
func (s *Sink) finishDrain() {
	s.lockW()
	if len(s.cmds) > 0 {
		s.unlockW()
		return
	}
	s.finalDrain = true
	s.unlockW()
	defer func() {
		s.lockW()
		s.finalDrain = false
		s.unlockW()
	}()
	dctx, cancel := context.WithCancel(s.waitContext())
	defer cancel()
	defer s.afterFunc(s.drainCmd.ctx, cancel)()
	if err := s.dev.Drain(dctx, s.params.BufferTime()+drainSlack); err != nil {
		s.drainFailed(err)
		return
	}
	s.runPlayed = s.run.written
	s.run.fold(s.run.written)
	at := s.now()
	s.lockW()
	s.pos.Played, s.pos.Queued, s.pos.Stream, s.pos.Measured = s.ring.wr, 0, State(stateSetup), at
	s.unlockW()
	s.end(nil, nil)
}

// drainFailed settles a kernel drain that did not reach its end: an xrun
// stops the sink as anywhere else, and the Drain says so; a cancel ends
// the sink when its life is over, and stops it when the Drain's own
// context ended; a Drop woke it, and the Drop, taken next, stops the sink
// and answers the Drain; anything else ends the sink.
func (s *Sink) drainFailed(err error) {
	switch ReasonOf(err) {
	case ReasonXrun:
		s.xrun(err, "drain")
	case ReasonCancelled:
		switch {
		case s.life.Err() != nil:
			s.end(err, err)
		case s.drainCmd.ctx.Err() != nil:
			s.end(nil, err)
		}
	default:
		s.end(err, err)
	}
}

// abandonDrain stops a sink whose Drain's context ended before the drain
// did: the stream is dropped, and the Drain is answered with the cancel.
func (s *Sink) abandonDrain() {
	err := &Error{Reason: ReasonCancelled, Op: "drain", Endpoint: s.ep(), Detail: "the drain's context ended: dropped", Err: s.drainCmd.ctx.Err()}
	if s.dev != nil && s.state != SinkXrun {
		_, _ = s.measure()
	}
	s.end(nil, err)
}

// drop stops the stream at once and closes the device: the sink is
// stopped, and a Drain under way says it was dropped. Where a stream is
// open, the position is measured first.
func (s *Sink) drop() error {
	if s.dev != nil && (s.state == SinkPlaying || s.state == SinkPaused || s.state == SinkDraining) {
		_, _ = s.measure()
	}
	s.end(nil, &Error{Reason: ReasonCancelled, Op: "drain", Endpoint: s.ep(), Detail: "dropped while draining"})
	return nil
}
