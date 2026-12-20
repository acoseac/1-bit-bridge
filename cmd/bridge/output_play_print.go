package main

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/player/engine"
	"github.com/acoseac/1-bit-bridge/internal/player/playback"
)

// playOut is the run's standard output: one line at a time, each stamped
// with the time it was printed.
type playOut struct {
	mu  sync.Mutex
	w   io.Writer
	now func() time.Time
}

func (o *playOut) line(format string, args ...any) {
	o.mu.Lock()
	defer o.mu.Unlock()
	fmt.Fprintf(o.w, "%s %s\n", o.now().Format("15:04:05.000"), fmt.Sprintf(format, args...))
}

// playTee is the backend as the engine sees it in the harness: each
// session's events printed on their way to the engine, and each occurrence
// the engine hands off kept, to name it.
type playTee struct {
	playBackend
	r *playRun
}

// OwnsOccurrenceReservations preserves the backend's optional hand-off ownership.
func (t playTee) OwnsOccurrenceReservations() bool {
	b, ok := t.playBackend.(engine.ReservationBackend)
	return ok && b.OwnsOccurrenceReservations()
}

func (t playTee) Start(ctx context.Context, req engine.StartRequest) error {
	t.r.noteOcc(req.First)
	t.r.out.line("session %d: start with %s", req.Session, t.r.name(req.First.ID))
	req.Events = &playEvents{next: req.Events, r: t.r}
	err := t.playBackend.Start(ctx, req)
	if err != nil {
		t.r.out.line("session %d: the start did not play: %v", req.Session, err)
	}
	return err
}

func (t playTee) Prepare(ctx context.Context, s engine.SessionID, after engine.OccurrenceID, next *engine.Occurrence) error {
	if next != nil {
		t.r.noteOcc(*next)
		t.r.out.line("session %d: %s follows %s", s, t.r.name(next.ID), t.r.name(after))
	} else {
		t.r.out.line("session %d: nothing follows %s", s, t.r.name(after))
	}
	err := t.playBackend.Prepare(ctx, s, after, next)
	if err != nil {
		t.r.out.line("session %d: the backend took no successor: %v", s, err)
	}
	return err
}

func (t playTee) Cut(ctx context.Context, s engine.SessionID, from engine.OccurrenceID) (bool, error) {
	ok, err := t.playBackend.Cut(ctx, s, from)
	switch {
	case err != nil:
		t.r.out.line("session %d: cut at %s: %v", s, t.r.name(from), err)
	case ok:
		t.r.out.line("session %d: cut at %s in time: none of its frames reaches the DAC", s, t.r.name(from))
	default:
		t.r.out.line("session %d: cut at %s too late: its frames are the kernel's, and playback stops when it is heard", s, t.r.name(from))
	}
	return ok, err
}

func (t playTee) Release(ctx context.Context, s engine.SessionID) error {
	err := t.playBackend.Release(ctx, s)
	if err != nil {
		t.r.out.line("session %d: release not confirmed by its deadline (%v): nothing opens the device until it is", s, err)
	} else {
		t.r.out.line("session %d: released: the device and the decoders closed", s)
	}
	return err
}

// playEvents prints each event a session reports and passes it on.
type playEvents struct {
	next engine.Events
	r    *playRun

	mu      sync.Mutex
	printed time.Time // the last position line: one a second at most
}

func (v *playEvents) Prepared(s engine.SessionID, o engine.OccurrenceID, j engine.Join) {
	how := "gapless: its frames follow with nothing between"
	if !j.Gapless {
		how = "another transport (" + strings.Join(j.Differs, ", ") + "): drain, reopen and refill, an honest gap"
	}
	v.r.out.line("session %d: %s prepared, %s", s, v.r.name(o), how)
	v.next.Prepared(s, o, j)
}

func (v *playEvents) Refused(s engine.SessionID, o engine.OccurrenceID, why engine.Unplayable) {
	v.r.out.line("session %d: %s refused before any of it played: %s", s, v.r.name(o), why.Error())
	v.next.Refused(s, o, why)
}

func (v *playEvents) Submitted(s engine.SessionID, o engine.OccurrenceID) {
	v.r.out.line("session %d: %s submitted: its first frames are in the sink", s, v.r.name(o))
	v.next.Submitted(s, o)
}

func (v *playEvents) Audible(s engine.SessionID, o engine.OccurrenceID) {
	v.sayAudible(s, o)
	v.next.Audible(s, o)
}

// sayAudible prints an occurrence crossing into what the DAC plays.
func (v *playEvents) sayAudible(s engine.SessionID, o engine.OccurrenceID) {
	v.r.out.line("session %d: boundary: %s is audible", s, v.r.name(o))
}

// Details prints what the backend reported of an occurrence's content, its
// decoder's length and format, and passes it on to an engine that takes it
// (engine.DetailsEvents, B470 PR 5a3). DSD the player converts is said so,
// its rate and bits the PCM's (B728 B11).
func (v *playEvents) Details(s engine.SessionID, o engine.OccurrenceID, d engine.Details) {
	v.sayDetails(s, o, d)
	if de, ok := v.next.(engine.DetailsEvents); ok {
		de.Details(s, o, d)
	}
}

// sayDetails prints an occurrence's Details.
func (v *playEvents) sayDetails(s engine.SessionID, o engine.OccurrenceID, d engine.Details) {
	length := "no length declared"
	if d.Frames > 0 && d.RateHz > 0 {
		length = fmt.Sprintf("%.3f s (%d frames)", float64(d.Frames)/float64(d.RateHz), d.Frames)
	}
	codec := d.Codec
	if codec == "DSD" && !d.Lossless {
		codec = "DSD converted to PCM"
	}
	v.r.out.line("session %d: %s is %s, %d Hz, %d bits, %d channels, %s", s, v.r.name(o), codec, d.RateHz, d.Bits, d.Channels, length)
}

// Replan prints the backend's request to hand an occurrence off again, its
// DSD plan having left the effective set before any of it reached the
// kernel, and passes it on to the engine (engine.ReplanEvents, B728 B7).
func (v *playEvents) Replan(s engine.SessionID, o engine.OccurrenceID, why string) {
	v.r.out.line("session %d: %s is handed off again: %s", s, v.r.name(o), why)
	if re, ok := v.next.(engine.ReplanEvents); ok {
		re.Replan(s, o, why)
	}
}

func (v *playEvents) Position(s engine.SessionID, p engine.Position) {
	v.sayPosition(s, p)
	v.next.Position(s, p)
}

// sayPosition prints a position, one a second at most.
func (v *playEvents) sayPosition(s engine.SessionID, p engine.Position) {
	v.mu.Lock()
	print := p.Measured.Sub(v.printed) >= time.Second || p.Measured.Before(v.printed)
	if print {
		v.printed = p.Measured
	}
	v.mu.Unlock()
	if print {
		v.r.out.line("session %d: %s at %.3f s (%d frames)", s, v.r.name(p.Occurrence), p.Seconds(), p.Frames)
	}
}

func (v *playEvents) Fault(s engine.SessionID, f engine.Fault) {
	v.sayFault(s, f)
	v.next.Fault(s, f)
}

// sayFault prints a fault.
func (v *playEvents) sayFault(s engine.SessionID, f engine.Fault) {
	v.r.out.line("session %d: fault: %s at %s, %d frames in: %s", s, f.Reason, v.r.name(f.Occurrence), f.Frames, f.Detail)
}

func (v *playEvents) Finished(s engine.SessionID) {
	v.r.out.line("session %d: finished: everything handed off has played", s)
	v.next.Finished(s)
}

func (v *playEvents) DeviceReleased(s engine.SessionID) {
	v.r.out.line("session %d: the pause let the device go", s)
	v.next.DeviceReleased(s)
}

// DeviceReleasedFrom prints a pause's release of the device as DeviceReleased
// does, and passes it on with the Pause it answers to an engine that takes it
// (engine.ReleaseOriginEvents, B782), as DeviceReleased to one that does not.
func (v *playEvents) DeviceReleasedFrom(s engine.SessionID, origin uint64, source engine.OccurrenceID) {
	v.r.out.line("session %d: the pause let the device go", s)
	if re, ok := v.next.(engine.ReleaseOriginEvents); ok {
		re.DeviceReleasedFrom(s, origin, source)
		return
	}
	v.next.DeviceReleased(s)
}

func (v *playEvents) Released(s engine.SessionID) {
	v.r.out.line("session %d: released, late: the device and the decoders are closed now", s)
	v.next.Released(s)
}

// CurrentOccurrence prints the installation of an occurrence's sink, native
// DSD, DoP or PCM (DSD converted to PCM included), and passes it on to an
// engine that takes it (engine.CurrentOccurrenceEvents, B1245): the engine's
// pause deadline, its release ledger and the pause releases it takes follow
// the sink installed last (B782, B1234, B1255), as in serve. The line says
// nothing of the DAC: playback can report a paused sink's own release before
// that sink's installation, and the engine keeps it, so the release lines say
// whether the device is held.
func (v *playEvents) CurrentOccurrence(s engine.SessionID, o engine.OccurrenceID, p *engine.NativePlan) {
	sink := "PCM"
	switch {
	case p != nil && p.Tuple.Transport == playback.TransportDoP:
		sink = "DoP"
	case p != nil:
		sink = "native DSD"
	}
	v.r.out.line("session %d: %s installed: its %s sink", s, v.r.name(o), sink)
	if ce, ok := v.next.(engine.CurrentOccurrenceEvents); ok {
		ce.CurrentOccurrence(s, o, p)
	}
}

// NativePlan passes the native or DoP plan an occurrence was admitted under
// on to an engine that takes it (engine.NativePlanEvents, B1245), as serve's
// engine takes it, and prints nothing: the occurrence's Details say it is DSD.
func (v *playEvents) NativePlan(s engine.SessionID, o engine.OccurrenceID, p engine.NativePlan) {
	if pe, ok := v.next.(engine.NativePlanEvents); ok {
		pe.NativePlan(s, o, p)
	}
}

// Heard passes a history sample on to an engine that takes it
// (engine.HistoryEvents, B1041), and prints nothing: the position lines say
// how far an occurrence has played. The harness's files bind no library path,
// so the backend sends it none.
func (v *playEvents) Heard(s engine.SessionID, h engine.Heard) {
	if he, ok := v.next.(engine.HistoryEvents); ok {
		he.Heard(s, h)
	}
}

// Retiring prints a native release's final report as the events it stands
// for print (its Details, Audible, Position and Fault; its cutoff prints
// nothing), and passes it on to an engine that takes it
// (engine.NativeReleaseEvents, B1245), which holds the report to the prefixes
// its cutoff accepted, as serve's engine does; to one that does not, it
// passes on the events it stands for, as the backend sends them to such an
// engine.
func (v *playEvents) Retiring(t engine.ReleaseToken, n engine.NativeEvent) {
	switch n.Kind {
	case "details":
		v.sayDetails(t.Session, n.Occurrence, n.Details)
	case "audible":
		v.sayAudible(t.Session, n.Occurrence)
	case "position":
		v.sayPosition(t.Session, n.Position)
	case "fault":
		v.sayFault(t.Session, n.Fault)
	}
	if re, ok := v.next.(engine.NativeReleaseEvents); ok {
		re.Retiring(t, n)
		return
	}
	switch n.Kind {
	case "details":
		if de, ok := v.next.(engine.DetailsEvents); ok {
			de.Details(t.Session, n.Occurrence, n.Details)
		}
	case "audible":
		v.next.Audible(t.Session, n.Occurrence)
	case "position":
		v.next.Position(t.Session, n.Position)
	case "fault":
		v.next.Fault(t.Session, n.Fault)
	}
}

// playSeen is what the run has printed of the engine's snapshots.
type playSeen struct {
	gen         engine.Generation
	state       engine.State
	selected    uint32
	faults      int
	skips       map[uint32]engine.Skip
	stop        engine.StopInfo
	unconfirmed bool
	devReleased bool
	resumed     engine.ResumeResult
	resumeErr   string
	output      engine.OutputState
	maint       bool
}

// diff prints what changed in s since the last snapshot it printed.
func (r *playRun) diff(s *engine.Snapshot) {
	r.mu.Lock()
	seen := r.seen
	r.mu.Unlock()
	if seen == nil {
		seen = &playSeen{skips: map[uint32]engine.Skip{}}
	}
	if g := s.Generation(); g != seen.gen {
		seen.gen = g
		starting := ""
		if s.Starting() {
			starting = ", starting"
		}
		r.out.line("engine: %s%s, generation %s, selected entry %d", s.State(), starting, g, s.Selected())
	}
	seen.state, seen.selected = s.State(), s.Selected()
	faults := s.Faults()
	for _, f := range faults[min(seen.faults, len(faults)):] {
		r.out.line("engine: fault recorded: %s in entry %d, %d frames in: %s", f.Reason, f.Entry, f.Frames, f.Detail)
	}
	seen.faults = len(faults)
	for id, sk := range s.Skips() {
		if old, ok := seen.skips[id]; !ok || old != sk {
			seen.skips[id] = sk
			r.out.line("engine: entry %d skipped: %s: %s", id, sk.Reason, sk.Detail)
		}
	}
	if st := s.LastStop(); st != seen.stop {
		seen.stop = st
		p := s.Position()
		r.out.line("engine: playback stopped: %s (%s), on entry %d, the position at %.3f s (%d frames)", st.Reason, st.Detail, st.Entry, p.Seconds(), p.Frames)
	}
	if u, ok := s.ReleaseUnconfirmed(); ok != seen.unconfirmed {
		seen.unconfirmed = ok
		if ok {
			r.out.line("engine: session %d's release is unconfirmed: nothing opens the device until it is", u.Session)
		} else {
			r.out.line("engine: the unconfirmed release was acknowledged")
		}
	}
	if d := s.DeviceReleased(); d != seen.devReleased {
		seen.devReleased = d
		if d {
			r.out.line("engine: paused, the device released")
		}
	}
	if how, why := s.LastResume(); how != seen.resumed || why != seen.resumeErr {
		seen.resumed, seen.resumeErr = how, why
		if why != "" {
			r.out.line("engine: the resume was refused, still paused: %s", why)
		} else if how != 0 {
			r.out.line("engine: resumed: %s", how)
		}
	}
	if o := s.Output(); o != seen.output {
		seen.output = o
		if o.Available {
			r.out.line("engine: the output is available (report %d)", o.Generation)
		} else {
			r.out.line("engine: the output is unavailable (report %d): %s", o.Generation, o.Reason)
		}
	}
	if m, ok := s.Maintenance(); ok != seen.maint {
		seen.maint = ok
		if ok {
			r.out.line("engine: in maintenance (%s), the release %s", m.Reason, map[bool]string{true: "confirmed", false: "unconfirmed"}[m.ReleaseConfirmed])
		} else {
			r.out.line("engine: maintenance ended: stopped")
		}
	}
	r.mu.Lock()
	r.seen = seen
	r.mu.Unlock()
}
