package playback

import (
	"github.com/acoseac/1-bit-bridge/internal/alsapcm"
	"github.com/acoseac/1-bit-bridge/internal/player/engine"
)

// report is the session's reporter, the one goroutine that sends its
// events, so they reach the engine in order. It wakes on its tick, on a
// change of the sink's state and when another goroutine has news, and each
// time sends what has become true: each successor's Prepared or Refused,
// its Submitted once its first frames are in the sink, each boundary the
// played content crossed (Audible), the position of what is heard, a fault,
// a pause's release of the device, and Finished. It ends after a fault or
// Finished, and at the session's release.
func (s *session) report() {
	ticks, stop := s.b.cfg.Tick()
	defer stop()
	for {
		// The channel is taken before the state is read, so a change after
		// the read wakes the next wait.
		var changed <-chan struct{}
		s.mu.Lock()
		if s.cur != nil {
			changed = s.cur.sink.Changed()
		}
		s.mu.Unlock()
		s.b.reporting(s.id)
		if s.reportStep() {
			return
		}
		select {
		case <-ticks:
		case <-changed:
		case <-s.wakeR:
		case <-s.ctx.Done():
			return
		}
	}
}

// reportStep sends what has become true since the last step, and reports
// whether the session has nothing more to report.
//
// A boundary is the played content crossing an occurrence's first frame:
// the sink's Position.Played, the content frames the kernel establishes the
// DAC played, never silence, past the frame the occurrence started at in
// that sink. Played crossing several in one measurement reports each, in
// order; the decoder's end of an occurrence reports nothing.
func (s *session) reportStep() bool {
	var evs []func()
	l := s.hold()
	defer l.release()
	// A panic while the lock is held (a sample of a sink's position among
	// them) publishes the cleanup a native sink recorded before the release
	// above lets the lock go: the recovery that follows may find that sink
	// detached (B1186). Every return lets the lock go itself.
	defer func() {
		if l.held {
			s.currentCleanedLocked()
		}
	}()
	l.lock()
	if (s.releasing && !s.finalReport) || len(s.chain) == 0 {
		l.unlock()
		return true
	}
	id := s.id
	// The successors' stages. The first occurrence's Prepared and Submitted
	// are its Start's answer.
	for _, o := range s.chain[1:] {
		if s.releasing {
			break
		}
		if !o.opened() {
			continue
		}
		oid := o.id
		if o.refused != nil {
			if !o.repRefused {
				o.repRefused = true
				u := *o.refused
				evs = append(evs, func() { s.ev.Refused(id, oid, u) })
			}
			continue
		}
		if o.dropped {
			continue
		}
		if !o.repPrepared {
			if o.plan != nil {
				if pe, ok := s.ev.(engine.NativePlanEvents); ok {
					plan := *o.plan
					evs = append(evs, func() { pe.NativePlan(id, oid, plan) })
				}
			}
			o.repPrepared = true
			j := o.join
			evs = append(evs, func() { s.ev.Prepared(id, oid, j) })
		}
		if o.written > 0 && !o.repSubmitted {
			o.repSubmitted = true
			evs = append(evs, func() { s.ev.Submitted(id, oid) })
		}
	}
	positions := map[*output]alsapcm.Position{}
	posOf := func(out *output) alsapcm.Position {
		p, ok := positions[out]
		if !ok {
			p = out.position()
			positions[out] = p
		}
		return p
	}
	// The boundaries crossed, in play order.
	var heard *occ
	for _, o := range s.chain {
		if o.dropped || o.out == nil {
			continue
		}
		if o.crossed {
			heard = o
			evs = s.heardLocked(evs, o, posOf)
			continue
		}
		if o.written == 0 || posOf(o.out).Played <= o.start {
			evs = s.heardLocked(evs, o, posOf) // its history before the gate (B1041)
			break
		}
		o.crossed, heard = true, o
		oid := o.id
		// What the decoder gave of its content goes first, to an Events that
		// takes it (B470 PR 5a3), so the engine holds it as the occurrence
		// is heard: once, a session's first occurrence's at its Start.
		if de, ok := s.ev.(engine.DetailsEvents); ok && !o.repDetails {
			o.repDetails = true
			d := o.details()
			evs = append(evs, func() { de.Details(id, oid, d) })
		}
		evs = append(evs, func() { s.ev.Audible(id, oid) })
		evs = s.heardLocked(evs, o, posOf)
		if o.out.native != nil {
			p := posOf(o.out)
			frames := o.from + min(max(p.Played-o.start, 0), o.written)
			s.posOcc, s.posFrames = oid, frames
			pos := engine.Position{Occurrence: oid, Frames: frames, RateHz: o.out.logicalRate(), Measured: p.Measured}
			evs = append(evs, func() { s.ev.Position(id, pos) })
		}
	}
	// What is heard: its content played, counted from the frame it started at
	// (its from, a seek's target), at most what it gave the sink, which is
	// what the producer counted (written) but while its Write is under way
	// (B903). The producer counts a Write's frames once the Write has
	// returned, and the sink takes them, and may play them, before that, so
	// there the bound is Played alone: a sink never counts played more than
	// it took (alsapcm.Sink's Played is at most its Written, a native sink's
	// at most its Submitted), and every frame it took past the occurrence's
	// start is the occurrence's own, since the producer writes no other
	// before that Write returns. A fault during the Write freezes what the
	// sink played, never the count from before the Write; once the Write is
	// counted, written covers Played, and the cap gives the same frames. A
	// panic in the Write leaves it under way, and nothing is written after.
	if heard != nil {
		p := posOf(heard.out)
		played := max(p.Played-heard.start, 0)
		if !s.inWrite || s.writing != heard {
			played = min(played, heard.written)
		}
		frames := heard.from + played
		if heard.id != s.posOcc || frames != s.posFrames {
			s.posOcc, s.posFrames = heard.id, frames
			pos := engine.Position{Occurrence: heard.id, Frames: frames, RateHz: heard.out.logicalRate(), Measured: p.Measured}
			evs = append(evs, func() { s.ev.Position(id, pos) })
		}
	}
	// A sink that stopped: an xrun, or an end that is not the release's.
	if c := s.cur; s.fault == nil && c != nil && !c.closed {
		p := posOf(c)
		switch p.State {
		case alsapcm.SinkXrun:
			s.causedLocked(&engine.Fault{Reason: engine.ReasonXrun, Detail: errorText(p.Err)}, p.Err)
		case alsapcm.SinkEnded:
			if alsapcm.ReasonOf(p.Err) != alsapcm.ReasonCancelled {
				s.causedLocked(&engine.Fault{Reason: faultReason(p.Err), Detail: errorText(p.Err)}, p.Err)
			}
		}
	}
	// A native sink's failed cleanup, whatever stands, read after that sample:
	// a close that failed while it was taken goes with its fault (B1186).
	s.currentCleanedLocked()
	// streaming_observed (B728 B7; the design's sections 1.1 and 6.2): a
	// native or DoP occurrence the effective policy admitted, heard, whose
	// own content the kernel established played for streamingObserved, with
	// no fault in the session, an xrun's included, which the step above
	// reads first: recorded once, off the audio path, with its transport's
	// first use observed.
	if s.fault == nil && s.decodeErr == nil && !s.releasing {
		for _, o := range s.chain {
			if o.dropped || o.out == nil || !o.crossed || o.observed || o.admitted == nil || o.plan == nil {
				continue
			}
			p := posOf(o.out)
			if p.State == alsapcm.SinkXrun || p.State == alsapcm.SinkEnded {
				continue
			}
			if played := min(max(p.Played-o.start, 0), o.written); played < observedFrames(o.plan) {
				continue
			}
			o.observed = true
			set, pp := o.admitted, o.policyPlan
			evs = append(evs, func() { s.b.noteStreamingObserved(set, pp) })
		}
	}
	if s.fault != nil && !s.faultSent {
		f := *s.fault
		switch {
		case f.Occurrence != 0:
		case heard != nil:
			f.Occurrence, f.Frames = heard.id, s.posFrames
		default:
			f.Occurrence = s.chain[0].id
		}
		evs = append(evs, func() {
			// Queuing is not delivery: an earlier callback may panic. Mark
			// the attempt here so recovery sends an unreached fault once,
			// but never retries a Fault callback that itself panicked.
			s.mu.Lock()
			s.faultSent = true
			s.mu.Unlock()
			s.ev.Fault(id, f)
		})
	}
	// A pause's release of the device: the sink's own, or, holding no device,
	// the pause release passed, once no sink is current. A sink that played
	// out its last frames and is still current is the producer's, on its way
	// to the next transport (transition) and yet to record the occurrence it
	// opens a sink for, so a resume told of the release then would find none
	// to open; at the end of the session one is followed by Finished. A sink
	// a deletion revoked holds its pause's release while that pause stands,
	// its release unsent, with no fault and no failed cleanup (B1233).
	if s.relRevoked != nil && (s.relSent || s.relSeq != s.pauseSeq || s.fault != nil || s.releaseErr != nil) {
		s.relRevoked = nil
	}
	if s.paused && !s.relSent && s.fault == nil && s.releaseErr == nil {
		c := s.cur
		switch {
		case c != nil && !c.closed && !c.drained && posOf(c).State == alsapcm.SinkReleased:
			s.relSent = true
			n := Note{Session: id, Occurrence: c.occurrence, output: c, Kind: NoteReleased, Params: c.sink.Params(), Transport: c.transport, Unit: c.unitLabel()}
			origin := s.pauseOrigin
			evs = append(evs, func() {
				s.b.notify(n)
				s.releasedFrom(id, origin, n.Occurrence)
			})
		case s.relRevoked != nil:
			// Its own, ahead of the no-device one, once the producer has let it
			// go and its cleanup ended clean, no open or close claimed, and an
			// occurrence waits between transports for a Resume to open.
			if r, w := s.relRevoked, s.between; c == nil && s.closing == 0 && w != nil && !w.dropped && !w.stale && !s.releasedLocked() &&
				r.closed && signalled(r.native.Done()) && r.native.Result() == nil && r.native.CleanupResult() == nil {
				s.relSent, s.relRevoked = true, nil
				origin, source := s.relOrigin, r.occurrence
				evs = append(evs, func() { s.releasedFrom(id, origin, source) })
			}
		case s.relFired && c == nil && s.closing == 0:
			// No sink detached is still closing (B782): a nil current sink
			// or a close begun certifies no release.
			s.relSent = true
			origin := s.pauseOrigin
			evs = append(evs, func() { s.releasedFrom(id, origin, 0) })
		}
	}
	done := s.fault != nil
	if s.drained && !s.finSent && s.fault == nil && !s.releasing {
		s.finSent, done = true, true
		evs = append(evs, func() { s.ev.Finished(id) })
	}
	// What this step reported of the occurrences before the one heard was
	// the last of them.
	s.retireLocked(heard)
	holding := s.holdingLocked() || s.awaitingJudgement
	l.unlock()
	if holding {
		wake(s.wakeP)
	}
	for _, e := range evs {
		e()
	}
	return done
}

// releasedFrom reports a pause's release of the device with the Pause it
// answers, as selected under the session's lock (origin), and the occurrence
// whose sink released it (0: none held the device), to an Events that takes
// them (engine.ReleaseOriginEvents, B782); as DeviceReleased otherwise.
func (s *session) releasedFrom(id engine.SessionID, origin uint64, source engine.OccurrenceID) {
	if re, ok := s.ev.(engine.ReleaseOriginEvents); ok && origin != 0 {
		re.DeviceReleasedFrom(id, origin, source)
		return
	}
	s.ev.DeviceReleased(id)
}

// recoverReporter is deferred last by the reporter: a panic on it is
// recovered, logged once, and is the session's fault, which the reporter,
// the one goroutine that sends the session's events, sends itself, since it
// sends nothing after, unless a fault was sent already or the session is
// being released. The fault names the occurrence last heard, with its
// frames, or else the first.
func (s *session) recoverReporter() {
	r := recover()
	if r == nil {
		return
	}
	const where = "the reporter"
	s.b.logPanic(where, r)
	s.faulted(where)
	s.mu.Lock()
	s.currentCleanedLocked() // a native sink's failed cleanup goes with it (B1186)
	send := !s.faultSent && !s.releasing
	var f engine.Fault
	if send {
		s.faultSent = true
		f = *s.fault
		if f.Occurrence == 0 {
			f.Occurrence, f.Frames = s.posOcc, s.posFrames
			if f.Occurrence == 0 && len(s.chain) > 0 {
				f.Occurrence = s.chain[0].id
			}
		}
	}
	ev, id := s.ev, s.id
	s.mu.Unlock()
	if !send {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			s.b.logPanic("the reporter's report of its fault", r)
		}
	}()
	ev.Fault(id, f)
}
