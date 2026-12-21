package engine

import (
	"slices"
	"time"
)

// events is the Events every session is started with: each report becomes
// a message to the owner, which applies it only while its session is
// current.
type events struct{ e *Engine }

func (v *events) Prepared(s SessionID, o OccurrenceID, j Join) {
	v.e.post(evPrepared{s: s, o: o, j: Join{Gapless: j.Gapless, Differs: slices.Clone(j.Differs)}})
}

func (v *events) Refused(s SessionID, o OccurrenceID, why Unplayable) {
	v.e.post(evRefused{s: s, o: o, u: why})
}

func (v *events) Submitted(s SessionID, o OccurrenceID) { v.e.post(evSubmitted{s: s, o: o}) }
func (v *events) Audible(s SessionID, o OccurrenceID)   { v.e.post(evAudible{s: s, o: o}) }
func (v *events) Position(s SessionID, p Position)      { v.e.post(evPosition{s: s, p: p}) }
func (v *events) Fault(s SessionID, f Fault)            { v.e.post(evFault{s: s, f: f}) }
func (v *events) Finished(s SessionID)                  { v.e.post(evFinished{s: s}) }
func (v *events) DeviceReleased(s SessionID)            { v.e.post(evDeviceReleased{s: s}) }

// DeviceReleasedFrom takes a pause's release of the device with the Pause it
// answers (ReleaseOriginEvents); the owner matches it by origin, takes none
// from an occurrence installed before the one installed last, and keeps its
// source for that occurrence's installation (B1234).
func (v *events) DeviceReleasedFrom(s SessionID, origin uint64, source OccurrenceID) {
	v.e.post(evDeviceReleased{s: s, origin: origin, source: source})
}

// Details takes what the backend reports of an occurrence's content
// (DetailsEvents).
func (v *events) Details(s SessionID, o OccurrenceID, d Details) {
	v.e.post(evDetails{s: s, o: o, d: d})
}

// Heard takes a history sample (HistoryEvents), received at its reading of the
// clock its session's release deadline is on, made under the sender lock
// (sendAt, onHeard): a callback that enters before the deadline can wait for
// the lock until after it, and is then received after it.
func (v *events) Heard(s SessionID, h Heard) {
	v.e.sendAt(func(at time.Time) any { return evHeard{s: s, h: h, at: at} })
}

// Released is stamped at its reading under the sender lock (sendAt), so an
// acknowledgement past the release's deadline is late whichever reaches the
// owner first (ackAt), and behind a sample read before that deadline.
func (v *events) Released(s SessionID) {
	v.e.sendAt(func(at time.Time) any { return evReleased{s: s, at: at} })
}

// Replan takes a backend's request to hand an occurrence off again
// (ReplanEvents).
func (v *events) Replan(s SessionID, o OccurrenceID, why string) {
	v.e.post(evReplan{s: s, o: o, why: why})
}

// The messages the owner handles besides commands: backend events, call
// results, timers, the reservation writes and the writer's reports.
type (
	evPrepared struct {
		s SessionID
		o OccurrenceID
		j Join
	}
	evRefused struct {
		s SessionID
		o OccurrenceID
		u Unplayable
	}
	evSubmitted struct {
		s SessionID
		o OccurrenceID
	}
	evAudible struct {
		s SessionID
		o OccurrenceID
	}
	evPosition struct {
		s SessionID
		p Position
	}
	evFault struct {
		s SessionID
		f Fault
	}
	evDetails struct {
		s SessionID
		o OccurrenceID
		d Details
	}
	evHeard struct {
		s  SessionID
		h  Heard
		at time.Time
	}
	evReplan struct {
		s   SessionID
		o   OccurrenceID
		why string
	}
	evFinished       struct{ s SessionID }
	evDeviceReleased struct {
		s      SessionID
		origin uint64       // the Pause it answers, 0 for a release that names none
		source OccurrenceID // the occurrence whose sink released, 0 for none
	}
	evReleased struct {
		s  SessionID
		at time.Time
	}
	msgCallDone struct {
		c *call
		r callResult
	}
	msgCallExpired     struct{ c *call }
	msgReleaseDeadline struct{ s *session }
	msgPauseOverdue    struct {
		s   *session
		seq uint64
	}
	msgMaintExpiry    struct{ seq uint64 }
	msgCheckStops     struct{ m *maintHold } // the deadline of the Stops m's check parked
	msgCheckGone      struct{ c *command }   // a check's grant its caller gave back (giveBack)
	msgReserveDone    struct{ err error }
	msgReserveOverdue struct{ seq uint64 }
	msgPersisted      struct {
		written  uint64
		err      error
		failures int
	}
	msgWriterExited struct{}
	msgGraceOver    struct{}
)

// handle applies one message.
func (e *Engine) handle(m any) {
	o := &e.o
	var what string
	switch m := m.(type) {
	case evCurrentOccurrence:
		what = "current occurrence"
		// An installation is taken of an occurrence the chain holds, or of
		// one it no longer holds that this session handed off after its
		// holder, with no plan or during the session's pending Resume: b,
		// adopted paused as an edit removed its entry, owes its own deadline,
		// and a native b's marks that Resume for the release alone, with no
		// entry or plan back and the session's class kept, so a PCM a's
		// budget, retirement and release call stay as they were (B1233).
		if s := e.current(m.s); s != nil && (s.index(m.o) >= 0 || (m.p == nil || s.transportCall != nil && s.transportCall.kind == callResume) && s.base < m.o && uint64(m.o) <= o.nextOcc && m.o > s.holder) {
			s.hasCurrent, s.currentNative, s.holder = true, m.p != nil && (s.index(m.o) >= 0 || s.native()), m.o
			// An installation while a call is pending marks it (B1255).
			if c := s.transportCall; c != nil {
				c.installed = true
			}
			// The installed sink's own release, confirmed before its
			// installation reached the owner, stands, and so does one a
			// pending Pause carries; another sink's, or none's, does not
			// (B1234, B1233).
			if c := s.transportCall; c != nil && c.kind == callPause && c.relSource != m.o {
				c.released = false
			}
			if s.paused && !(s.devReleased && s.relSource == m.o) {
				if s.devReleased { // a release cleared is published (B1255)
					s.devReleased = false
					e.touched()
				}
				e.armPauseDeadline(s)
			}
			if m.p != nil {
				e.onNativePlan(evNativePlan{m.s, m.o, *m.p})
			}
		}
	case evNativePlan:
		what = "native plan"
		e.onNativePlan(m)
	case evRetiring:
		what = "retiring"
		e.onRetiring(m.token, m.event)
	case evPrepared:
		what = "prepared"
		if s := e.current(m.s); s != nil {
			if i := s.index(m.o); i >= 0 && s.chain[i].stage < stagePrepared {
				s.chain[i].stage = stagePrepared
			}
			j := m.j
			o.join = &j
			e.touched()
		}
	case evRefused:
		what = "refused"
		e.onRefused(m.s, m.o, m.u)
	case evSubmitted:
		what = "submitted"
		if s := e.current(m.s); s != nil {
			if i := s.index(m.o); i >= 0 && s.chain[i].stage < stageSubmitted {
				s.chain[i].stage = stageSubmitted
			}
			e.reconcile(s)
		}
	case evAudible:
		what = "audible"
		if !e.ordinaryRetiring(m.s, NativeEvent{Kind: "audible", Occurrence: m.o}) {
			e.onAudible(m.s, m.o)
		}
	case evDetails:
		what = "details"
		if !e.ordinaryRetiring(m.s, NativeEvent{Kind: "details", Occurrence: m.o, Details: m.d}) {
			e.onDetails(m.s, m.o, m.d)
		}
	case evHeard:
		what = "heard"
		e.onHeard(m.s, m.h, m.at)
	case evPosition:
		what = "position"
		if e.ordinaryRetiring(m.s, NativeEvent{Kind: "position", Position: m.p}) {
			break
		}
		if s := e.current(m.s); s != nil && o.audible.Occurrence != 0 && m.p.Occurrence == o.audible.Occurrence {
			o.pos = m.p
			e.touched()
		}
	case evFault:
		what = "fault"
		if !e.ordinaryRetiring(m.s, NativeEvent{Kind: "fault", Fault: m.f}) {
			e.onFault(m.s, m.f)
		}
	case evReplan:
		what = "replan"
		e.onReplan(m.s, m.o, m.why)
	case evFinished:
		what = "finished"
		e.onFinished(m.s)
	case evDeviceReleased:
		what = "device released"
		e.onDeviceReleased(m.s, m.origin, m.source)
	case evReleased:
		what = "released"
		if s := o.sessions[m.s]; s != nil {
			e.ackAt(s, m.at)
		}
	case msgCallDone:
		what = "call " + m.c.kind.String()
		e.callDone(m.c, m.r)
	case msgCallExpired:
		what = "call " + m.c.kind.String() + " expired"
		e.callExpired(m.c)
	case msgReleaseDeadline:
		what = "release deadline"
		e.releaseDeadline(m.s)
	case msgPauseOverdue:
		what = "pause overdue"
		e.pauseOverdue(m.s, m.seq)
	case msgMaintExpiry:
		what = "maintenance expiry"
		e.maintenanceExpiry(m.seq)
	case msgCheckStops:
		what = "check stops"
		e.checkStopsDue(m.m)
	case msgCheckGone:
		what = "check gone"
		e.checkGone(m.c)
	case msgReserveDone:
		what = "reservation"
		e.reserveDone(m.err)
	case msgReserveOverdue:
		what = "reservation overdue"
		e.reserveOverdue(m.seq)
	case msgPersisted:
		what = "persisted"
		o.persist.Written = max(o.persist.Written, m.written)
		o.persist.Failures = m.failures
		o.persist.Err = ""
		if m.err != nil {
			o.persist.Err = m.err.Error()
		}
		e.touched()
	case msgWriterExited:
		what = "writer exited"
		o.writerDone = true
	case msgGraceOver:
		what = "grace"
		o.graceOver = true
	}
	if e.sm.handled != nil {
		o.notes = append(o.notes, note{what: what})
	}
}

func (v *events) Retiring(t ReleaseToken, n NativeEvent) {
	n.Prefixes = slices.Clone(n.Prefixes)
	v.e.post(evRetiring{t, n})
}
func (v *events) NativePlan(s SessionID, o OccurrenceID, p NativePlan) {
	p.Edges = slices.Clone(p.Edges)
	v.e.post(evNativePlan{s, o, p})
}
