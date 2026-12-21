package playback

import (
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/alsapcm"
	"github.com/acoseac/1-bit-bridge/internal/player/engine"
)

// histEvents records what a session reports, as the local history reads it.
type histEvents struct {
	engine.Events
	got   []string
	heard []engine.Heard
	panic bool
}

func (e *histEvents) Prepared(engine.SessionID, engine.OccurrenceID, engine.Join)   {}
func (e *histEvents) Submitted(engine.SessionID, engine.OccurrenceID)               {}
func (e *histEvents) Details(engine.SessionID, engine.OccurrenceID, engine.Details) {}
func (e *histEvents) Audible(_ engine.SessionID, o engine.OccurrenceID) {
	e.got = append(e.got, fmt.Sprintf("audible %d", o))
}
func (e *histEvents) Position(_ engine.SessionID, p engine.Position) {
	e.got = append(e.got, fmt.Sprintf("position %d %d", p.Occurrence, p.Frames))
}
func (e *histEvents) Fault(_ engine.SessionID, f engine.Fault) {
	e.got = append(e.got, "fault "+string(f.Reason))
}
func (e *histEvents) Finished(engine.SessionID) { e.got = append(e.got, "finished") }
func (e *histEvents) Heard(_ engine.SessionID, h engine.Heard) {
	if e.panic {
		panic("history observer")
	}
	e.heard = append(e.heard, h)
	e.got = append(e.got, fmt.Sprintf("heard %d %g", h.Occurrence, float64(h.Frames)/float64(h.RateHz)))
}

// only is what e recorded of these kinds, in order.
func (e *histEvents) only(kinds ...string) []string {
	var out []string
	for _, g := range e.got {
		if slices.Contains(kinds, strings.Fields(g)[0]) {
			out = append(out, g)
		}
	}
	e.got = nil
	return out
}

// countingSink is fixtureSink with the test's position and its measurements
// counted.
type countingSink struct {
	fixtureSink
	reads int
}

func (c *countingSink) Position() alsapcm.Position { c.reads++; return c.pos }

// histRig is a session built by hand, driven a reporter step at a time.
type histRig struct {
	t  *testing.T
	s  *session
	ev *histEvents
}

func newHistRig(t *testing.T) *histRig {
	b := &Backend{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	s := newSession(b, 1)
	t.Cleanup(s.cancel)
	ev := &histEvents{}
	s.ev, s.opts.History = ev, true
	return &histRig{t: t, s: s, ev: ev}
}

// sink is a new current sink at hz.
func (r *histRig) sink(hz int) (*output, *countingSink) {
	c := &countingSink{fixtureSink: fixtureSink{pos: alsapcm.Position{State: alsapcm.SinkPlaying, RateHz: hz}}}
	out := &output{s: r.s, sink: c, transport: alsapcm.Transport{RateHz: hz}}
	r.s.outs = append(r.s.outs, out)
	r.s.cur = out
	return out, c
}

var histBinding = engine.Binding{Path: "Artist/Album/01 Track.flac"}

// occ adds an occurrence whose written frames start at start in out.
func (r *histRig) occ(id engine.OccurrenceID, out *output, start, written int64) *occ {
	done := make(chan struct{})
	close(done)
	o := &occ{id: id, done: done, out: out, start: start, written: written, binding: histBinding, pos: len(r.s.chain),
		repPrepared: true, repSubmitted: true, repDetails: true}
	r.s.chain = append(r.s.chain, o)
	return o
}

// step is one reporter step with out's sink played to played, and what it
// reported of these kinds.
func (r *histRig) step(c *countingSink, played int64, kinds ...string) []string {
	r.t.Helper()
	c.pos.Played = played
	r.s.reportStep()
	return r.ev.only(kinds...)
}

// exceeded fails when a sample counts more than its occurrence gave its sink,
// but the occurrence whose Write is under way, which Played alone bounds.
func (r *histRig) exceeded(written map[engine.OccurrenceID]int64) {
	r.t.Helper()
	for _, h := range r.ev.heard {
		if w, ok := written[h.Occurrence]; ok && h.Frames > w {
			r.t.Fatalf("predecessor exceeded accepted frames: occurrence %d heard %d frames of the %d it gave its sink", h.Occurrence, h.Frames, w)
		}
	}
}

func same(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("%s: got %q, want %q", what, got, want)
	}
}

const histHz = 48000

// TestHistoryCrossings pins the backend's history samples (B1041): what each
// occurrence's own content was heard for, a high-water from zero on its sink,
// sent in play order after its Audible and before the next's, the fault's,
// Finished's and the release's acknowledgement, read from the one
// measurement of each sink a step takes, never from the producer's counts,
// the lookahead, silence or a seek's from.
func TestHistoryCrossings(t *testing.T) {
	t.Run("the outgoing tail", func(t *testing.T) {
		r := newHistRig(t)
		out, c := r.sink(histHz)
		a := r.occ(1, out, 0, 30.25*histHz)
		b := r.occ(2, out, a.written, 12000)
		r.occ(3, out, a.written+12000, 9000)
		first := r.step(c, 29.75*histHz, "audible", "heard")
		// One tick plays A's last half second, all of B and 6,000 frames of C:
		// A and B retire in the step, their history sent first.
		got := r.step(c, a.written+b.written+6000, "audible", "heard")
		r.exceeded(map[engine.OccurrenceID]int64{1: a.written, 2: b.written, 3: 9000})
		same(t, "lost outgoing tail", got, []string{"heard 1 30.25", "audible 2", "heard 2 0.25", "audible 3", "heard 3 0.125"})
		same(t, "A heard", first, []string{"audible 1", "heard 1 29.75"})
		if len(r.s.chain) != 1 || r.s.chain[0].id != 3 {
			t.Fatalf("A and B were not retired in the step that heard C: %d left", len(r.s.chain))
		}
		if c.reads != 2 {
			t.Fatalf("two steps measured the sink %d times; want one a step", c.reads)
		}
		same(t, "an identical sample", r.step(c, a.written+b.written+6000, "heard"), nil)
		same(t, "a decreasing sample", r.step(c, a.written+b.written+3000, "heard"), nil)
		same(t, "a sample after both", r.step(c, a.written+b.written+7200, "heard"), []string{"heard 3 0.15"})
	})

	t.Run("two outputs", func(t *testing.T) {
		r := newHistRig(t)
		out1, c1 := r.sink(44100)
		a := r.occ(1, out1, 0, 44100)
		r.step(c1, 22050)
		out2, c2 := r.sink(histHz)
		r.occ(2, out2, 0, 96000)
		c1.pos.Played = a.written
		got := r.step(c2, 4800, "audible", "heard")
		r.exceeded(map[engine.OccurrenceID]int64{1: a.written})
		same(t, "two sinks", got, []string{"heard 1 1", "audible 2", "heard 2 0.1"})
	})

	t.Run("a drain with no next crossing", func(t *testing.T) {
		r := newHistRig(t)
		out, c := r.sink(histHz)
		r.occ(1, out, 0, histHz)
		r.step(c, histHz/2)
		r.s.drained = true
		same(t, "the tail before Finished", r.step(c, histHz, "heard", "finished"), []string{"heard 1 1", "finished"})
	})

	t.Run("only what played counts", func(t *testing.T) {
		r := newHistRig(t)
		out, c := r.sink(histHz)
		r.occ(1, out, 0, 10*histHz)
		same(t, "heard", r.step(c, histHz, "heard"), []string{"heard 1 1"})
		// The lookahead, the producer's counts and the kernel's queue, silence
		// among it, move; Played does not: paused, stalled or buffering.
		c.pos.Written, c.pos.Submitted, c.pos.Queued = 5*histHz, 9*histHz, 4*histHz
		same(t, "buffering", r.step(c, histHz, "heard"), nil)
		c.pos.State = alsapcm.SinkPaused
		same(t, "paused", r.step(c, histHz, "heard"), nil)
		c.pos.State = alsapcm.SinkPlaying
		same(t, "stalled", r.step(c, histHz, "heard"), nil)
		same(t, "playing again", r.step(c, 2*histHz, "heard"), []string{"heard 1 2"})
	})

	t.Run("a cut, a refusal and nothing heard", func(t *testing.T) {
		r := newHistRig(t)
		out, c := r.sink(histHz)
		r.occ(1, out, 0, histHz)
		b := r.occ(2, out, histHz, 0)
		b.dropped = true
		refused := r.occ(3, nil, 0, 0)
		refused.refused, refused.repRefused = &engine.Unplayable{Reason: engine.ReasonRefusedContent}, true
		d := r.occ(4, out, histHz, histHz)
		d.eof = true
		same(t, "only the occurrence heard", r.step(c, histHz, "audible", "heard"), []string{"audible 1", "heard 1 1"})
		same(t, "the successor after the cut", r.step(c, histHz+2400, "audible", "heard"), []string{"audible 4", "heard 4 0.05"})
	})

	t.Run("a refused start", func(t *testing.T) {
		r := newHistRig(t)
		o := r.occ(1, nil, 0, 0)
		o.refused = &engine.Unplayable{Reason: engine.ReasonMissing}
		r.s.reportStep()
		same(t, "nothing", r.ev.only("audible", "heard"), nil)
	})

	t.Run("a nonzero seek", func(t *testing.T) {
		r := newHistRig(t)
		out, c := r.sink(histHz)
		o := r.occ(1, out, 0, 4*histHz)
		o.from = 60 * histHz
		same(t, "its from left out", r.step(c, histHz, "heard", "position"), []string{"heard 1 1", fmt.Sprintf("position 1 %d", 61*histHz)})
	})

	t.Run("no binding, no sample", func(t *testing.T) {
		r := newHistRig(t)
		out, c := r.sink(histHz)
		r.occ(1, out, 0, histHz).binding = engine.Binding{}
		same(t, "public events alone", r.step(c, histHz/2, "audible", "heard"), []string{"audible 1"})
	})

	t.Run("held, booked, xrun and panic", func(t *testing.T) {
		r := newHistRig(t)
		out, c := r.sink(histHz)
		a := r.occ(1, out, 0, 9600)
		b := r.occ(2, out, 9600, 0)
		r.step(c, 4800)
		// B's first Write is held: the sink took and played 1,440 of its
		// frames, none booked. Its history is sampled before its public gate.
		r.s.inWrite, r.s.writing = true, b
		got := r.step(c, 9600+1440, "audible", "heard")
		r.exceeded(map[engine.OccurrenceID]int64{1: a.written})
		same(t, "held", got, []string{"heard 1 0.2", "heard 2 0.03"})
		// Booked: the Write returns, B crosses publicly, nothing counted twice.
		r.s.inWrite, r.s.writing, b.written = false, nil, 4800
		same(t, "booked", r.step(c, 9600+1440, "audible", "heard"), []string{"audible 2"})
		// An xrun: its tail before the fault.
		c.pos.State = alsapcm.SinkXrun
		same(t, "xrun", r.step(c, 9600+2400, "heard", "fault"), []string{"heard 2 0.05", "fault xrun"})
	})

	t.Run("a panic in the Write keeps its bound to the release", func(t *testing.T) {
		r := newHistRig(t)
		out, c := r.sink(histHz)
		a := r.occ(1, out, 0, 9600)
		b := r.occ(2, out, 9600, 0)
		r.step(c, 4800)
		// A panic in B's Write leaves it under way, unbooked; the release's
		// measurement after cleanup is the last, and still Played's.
		r.s.inWrite, r.s.writing = true, b
		r.s.releasing = true
		same(t, "no tick during the release", r.step(c, 9600+3000, "heard"), nil)
		r.teardown()
		r.exceeded(map[engine.OccurrenceID]int64{1: a.written})
		same(t, "the release's sample", r.ev.only("heard"), []string{"heard 1 0.2", "heard 2 0.0625"})
	})

	t.Run("the release's sample", func(t *testing.T) {
		r := newHistRig(t)
		out, c := r.sink(histHz)
		a := r.occ(1, out, 0, 2*histHz)
		r.occ(2, out, a.written, histHz)
		same(t, "a tick", r.step(c, histHz, "heard"), []string{"heard 1 1"})
		// The release holds the reporter off; the sink plays on to its cleanup,
		// whose measurement is the last: the exact tail once, and a short play
		// of B measured there first.
		r.s.releasing = true
		c.pos.Played = a.written + 2400
		reads := c.reads
		r.teardown()
		same(t, "the tail once", r.ev.only("heard"), []string{"heard 1 2", "heard 2 0.05"})
		if c.reads-reads != 1 {
			t.Fatalf("the release measured the sink %d times; want once", c.reads-reads)
		}
	})

	t.Run("a native occurrence's last is not sent at the release", func(t *testing.T) {
		r := newHistRig(t)
		out, c := r.sink(histHz)
		o := r.occ(1, out, 0, histHz)
		o.plan = &engine.NativePlan{}
		r.s.releasing = true
		c.pos.Played = histHz / 2
		r.teardown()
		same(t, "none at the release", r.ev.only("heard"), nil)
	})

	t.Run("an observer that panics at the release", func(t *testing.T) {
		r := newHistRig(t)
		out, c := r.sink(histHz)
		r.occ(1, out, 0, histHz)
		r.s.releasing = true
		c.pos.Played = histHz / 4
		r.ev.panic = true
		r.teardown()
		if r.s.fault == nil || r.s.fault.Reason != ReasonFailed {
			t.Fatalf("an observer's panic at the release is the session's fault, got %+v", r.s.fault)
		}
	})

	t.Run("off, it samples and measures nothing", func(t *testing.T) {
		// The bindings are production's whichever way: only the engine's
		// signal turns sampling off, from the first step through teardown.
		for _, on := range []bool{false, true} {
			r := newHistRig(t)
			r.s.opts.History = on
			out1, c1 := r.sink(histHz)
			r.occ(1, out1, 0, histHz)
			r.step(c1, histHz/2)
			out2, c2 := r.sink(histHz)
			r.occ(2, out2, 0, histHz)
			c1.pos.Played = histHz
			r.step(c2, histHz/4)
			r.s.releasing = true
			r.teardown()
			want := map[bool][3]int{false: {0, 1, 1}, true: {3, 2, 2}}[on]
			if got := [3]int{len(r.ev.heard), c1.reads, c2.reads}; got != want {
				t.Fatalf("history %v: %d samples, and the sinks measured %d and %d times; want %v", on, got[0], got[1], got[2], want)
			}
		}
	})
}

// teardown runs the session's teardown, which acknowledges by closing down.
func (r *histRig) teardown() {
	r.t.Helper()
	r.s.teardown()
	select {
	case <-r.s.down:
	default:
		r.t.Fatal("the teardown did not end")
	}
}
