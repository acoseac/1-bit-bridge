package engine

import (
	"fmt"
	"math"
)

// A seek within a track (B674) is a session of its own: the engine releases
// the session that holds the track, and once that release is acknowledged
// starts another whose first occurrence continues the one the seek took,
// under its ID, from the target's frame (StartRequest.From). So the backend's
// contract for a release and a start holds unchanged (the device closed with
// the frames the DAC had not played, the successors handed off with it, and
// opened again where the binding resolves now, checked before a frame), and
// the session is the seek's fence: every event names its session, the engine
// takes only the current one's, and a seek's session is a new one, so a
// position, a boundary or an end the released session still reports is not
// the track's. The track heard (Snapshot.Track), its count and its details
// stay as they were: the occurrence goes on, and the position reads the
// target from the seek's step until the new session measures it.

// seekTarget is where a seek takes the track: its entry, the occurrence the
// session started at the target continues, the frame, and what the backend
// reported of the content, its rate and length among it.
type seekTarget struct {
	entry   uint32
	occ     OccurrenceID
	frame   int64
	details Details
}

// seek reports whether o is a seek within a track.
func (o op) seek() bool { return o == opSeekAbsolute || o == opSeekRelative }

// seek runs a seek by its rule (policy): refused with no track to seek in;
// otherwise its target is checked (seekPoint) and the seek either releases
// the session that holds the track, to play or pause at the target as the
// transport was, or, for a target no session plays yet, moves it. A refusal
// changes nothing. The position reads the target from this step. A seek that
// plays answers as PlayID does, once the session at its target has started,
// and its playback is carried there (as carry carries a play command), so a
// command that moves the pending target first, or a Stop, supersedes it; a
// seek that leaves the transport paused answers once its release is
// acknowledged.
func (e *Engine) seek(c *command) {
	o := &e.o
	name := c.op.String()
	live := o.sess != nil && (o.sess.phase == sessStarting || o.sess.phase == sessLive)
	r := policy(c.op, o.state, live, false, o.seek != nil)
	if r.act == actRefuse {
		e.answer(c, reply{err: refuse(name, r.refuse, fmt.Sprintf("the player is %s with no track to seek in", o.state))})
		return
	}
	if r.output {
		if u := o.unconfirmed; u != nil {
			e.answer(c, reply{err: refuse(name, ReasonReleaseUnconfirmed,
				fmt.Sprintf("session %d's release is not confirmed: nothing opens the device until it is", u.Session))})
			return
		}
		if why := e.outputRefusal(name); why != nil {
			e.answer(c, reply{err: why})
			return
		}
		if why := e.configRefusal(name); why != nil {
			e.answer(c, reply{err: why})
			return
		}
	}
	at, err := e.seekPoint(c)
	if err != nil {
		e.answer(c, reply{err: err})
		return
	}
	o.seek = &at
	o.pos = Position{Occurrence: at.occ, Frames: at.frame, RateHz: at.details.RateHz}
	e.touched()
	switch r.act {
	case actRetarget:
		if o.state == Releasing && o.then == IntentPlay {
			e.waitCarried(c)
			return
		}
		e.wait(c, false)
	case actSeek:
		s := o.sess
		if r.then == IntentPlay {
			// The plays its session was started for, not heard yet, go on at
			// the target: their playback is the same occurrence's.
			e.carry(s)
		}
		e.releaseSession(s, r.then, StopInfo{})
		if r.then == IntentPlay {
			e.waitCarried(c)
			return
		}
		e.wait(c, false)
	}
}

// waitCarried answers c, a seek that plays, as a play command carried to the
// session that starts after the release under way (carry): with that
// session's playback, unless a command that moves the pending target, or a
// stop, replaces it first.
func (e *Engine) waitCarried(c *command) {
	e.o.waiters = append(e.o.waiters, waiter{c: c, play: true, carried: true})
}

// seekPoint is where c, a seek, takes the track: the target of a seek no
// session plays yet, or the session's first occurrence, the one heard or the
// one starting. It is refused, before anything else is asked, for DSD the
// player converts to PCM, and for an occurrence whose own evidence (Details,
// a native plan, the transport installed for it, never the session's,
// which a successor's installation moves before it is heard) disagrees on
// whether it plays as DSD; for a track the backend has reported nothing of;
// for content not of the kind a condition names (IfKind); and for a target
// before the start (absolute), at or past the end of the content, the exact
// end included, or beyond the arithmetic, and in content of no known length
// or rate. A relative target counts from the occurrence's measured position,
// or the target of a seek under way, or where the occurrence's hand-off
// started while nothing of it is measured, and one before the start is the
// start. A target in DSD played native or as DoP, a bit, is rounded down to
// a whole byte, what its demuxer positions (B1275).
func (e *Engine) seekPoint(c *command) (seekTarget, error) {
	o := &e.o
	name := c.op.String()
	var at seekTarget
	var pos int64
	switch s := o.sess; {
	case o.seek != nil:
		at, pos = *o.seek, o.seek.frame
	case s != nil && len(s.chain) > 0:
		oc := s.chain[0]
		if oc.details == nil {
			return at, refuse(name, ReasonSeekUnavailable, "the backend has reported nothing of the track's content yet")
		}
		k, own := KindOf(*oc.details), s.hasCurrent && s.holder == oc.id
		if native := oc.plan != nil || own && s.currentNative; !TimeSeek(k) || native && k != KindDSD || own && !s.currentNative && k == KindDSD {
			return at, refuse(name, ReasonSeekUnsupported, "the track is DSD converted to PCM, or plays as other content than the backend reported")
		}
		at = seekTarget{entry: oc.entry, occ: oc.id, details: *oc.details}
		pos = oc.from
		if o.pos.Occurrence == oc.id {
			pos = o.pos.Frames
		}
	default:
		return at, refuse(name, ReasonSeekUnavailable, "no track to seek in")
	}
	for _, cd := range c.conds {
		if cd.kind != 0 && cd.kind != KindOf(at.details) {
			return at, refuse(name, ReasonSeekUnsupported, "the track is not of the kind of content the seek takes")
		}
	}
	length, rate := at.details.Frames, at.details.RateHz
	if length <= 0 || rate <= 0 {
		return at, refuse(name, ReasonSeekOutOfRange, "the track's length is not known")
	}
	frame, ok := seekFrame(c.op == opSeekRelative, c.seconds, pos, rate)
	if !ok || frame >= length {
		return at, refuse(name, ReasonSeekOutOfRange, fmt.Sprintf("%d s takes the track to no frame before the end of its %d frames", c.seconds, length))
	}
	if KindOf(at.details) == KindDSD {
		frame &^= 7
	}
	at.frame = frame
	return at, nil
}

// seekFrame is the frame seconds take the content to at rate, every product
// and sum checked: from its start, absolute, or from pos, the position,
// relative, a relative target before the start being the start. It is false
// for an absolute target before the start, and for a target the arithmetic
// cannot hold, which is past the end of any content.
func seekFrame(relative bool, seconds, pos int64, rate int) (int64, bool) {
	if rate <= 0 || pos < 0 {
		return 0, false
	}
	r := int64(rate)
	if seconds > math.MaxInt64/r || seconds < math.MinInt64/r {
		return 0, relative && seconds < 0
	}
	d := seconds * r
	switch {
	case !relative:
		return d, seconds >= 0
	case d > 0 && pos > math.MaxInt64-d:
		return 0, false
	}
	return max(pos+d, 0), true
}

// startAt is a play's position (PlayIDAt, B1009): its entry and seconds,
// pending while no session plays it (owner.at), and then the record of the
// session that took it, with that session's first occurrence (session.at).
type startAt struct {
	entry   uint32
	seconds int64
	occ     OccurrenceID
}

// StartFrame is the frame a play at a position starts content d at (B1009),
// the engine's and the backend's one arithmetic, on the Details the backend
// reports of it: seconds times the rate from the start (seekFrame), for PCM
// of known length and rate, before its end; 0 seconds is any content's start.
// Otherwise the content plays from its start, for the reason: DSD, native or
// converted, ReasonSeekUnsupported; a length or a rate not known, a frame at
// or past the end, or one the arithmetic cannot hold, ReasonSeekOutOfRange.
func StartFrame(seconds int64, d Details) (int64, Reason) {
	if seconds == 0 {
		return 0, ""
	}
	if KindOf(d) != KindPCM {
		return 0, ReasonSeekUnsupported
	}
	frame, ok := seekFrame(false, seconds, 0, d.RateHz)
	if d.Frames <= 0 || d.RateHz <= 0 || !ok || frame >= d.Frames {
		return 0, ReasonSeekOutOfRange
	}
	return frame, ""
}

// seekPending reports whether a seek's target is still to be played by a
// session to come (pendingAt).
func (e *Engine) seekPending() bool { return e.o.seek != nil && e.pendingAt(e.o.seek.entry) }

// pendingAt reports whether a seek's target, or a play's position (B1009), at
// entry is still to be played by a session to come: the release it waits for
// is under way, to play or pause at it, or the transport is paused at it with
// no session; and its entry is still the queue's and selected, with no
// maintenance and no shutdown. Any other step (a Stop, a stopping report of
// the output, a deletion of its entry, a DeleteAll, a release past its
// deadline, maintenance, the shutdown) leaves it with nothing to play.
func (e *Engine) pendingAt(entry uint32) bool {
	o := &e.o
	if o.maint != nil || o.closing || o.selected != entry || !o.q.has(entry) {
		return false
	}
	switch o.state {
	case Releasing:
		return o.then != IntentStop
	case Paused:
		return o.sess == nil
	}
	return false
}

// settleSeek drops, after every step, the target of a seek nothing is to
// play any more (seekPending).
func (e *Engine) settleSeek() {
	if e.o.seek != nil && !e.seekPending() {
		e.dropSeek()
	}
}

// settleAt drops, after every step, a play's position nothing is to play any
// more: pendingAt, asked for its entry (B1009).
func (e *Engine) settleAt() {
	if at := e.o.at; at != nil && !e.pendingAt(at.entry) {
		e.o.at = nil
	}
}

// dropSeek forgets a seek's target, and the track it kept heard: no session
// plays it.
func (e *Engine) dropSeek() {
	o := &e.o
	sk := o.seek
	if sk == nil {
		return
	}
	o.seek = nil
	if o.track != nil && o.track.Occurrence == sk.occ {
		e.hear(nil)
	}
	e.hist.sealCarried(sk.occ)
	e.touched()
}
