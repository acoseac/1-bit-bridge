package engine

import (
	"context"
	"fmt"
	"math"
	"slices"
	"testing"
)

// A play at a position (B1009): PlayIDAt, PlayID's rule with a position bound
// to its entry, which the session started there takes as FromSeconds and
// decides on the Details reported before its Start answers.

// convertedMinute is a minute of DSD the player converts to PCM.
var convertedMinute = Details{Frames: 60 * 176400, RateHz: 176400, Bits: 24, Channels: 2, Codec: "DSD"}

// playAt sends PlayIDAt(id, seconds) on a goroutine of its own: its error
// comes on the channel, and its reason is in why once the channel answered.
func (h *harness) playAt(id uint32, seconds int64, why *Reason) <-chan error {
	return async(func() (err error) { *why, err = h.eng.PlayIDAt(bg, id, seconds); return err })
}

// startsAfter is each session started after the first n, in order: its first
// entry's index in ids (-1 for none of them) and its FromSeconds.
func (h *harness) startsAfter(n int, ids []uint32) [][2]int64 {
	h.be.mu.Lock()
	defer h.be.mu.Unlock()
	var out [][2]int64
	for _, s := range h.be.order[n:] {
		out = append(out, [2]int64{int64(slices.Index(ids, s.first.Entry)), s.fromSeconds})
	}
	return out
}

// TestStartFrameIsTheSeeksArithmetic pins StartFrame, the one arithmetic of a
// play at a position: seconds times the rate on PCM of known length, before
// its end; 0 seconds is any content's start; negative seconds, the exact end,
// past it, a length or rate not known and a product the arithmetic cannot
// hold are seek_out_of_range, and DSD, native or converted, seek_unsupported.
func TestStartFrameIsTheSeeksArithmetic(t *testing.T) {
	for _, c := range []struct {
		name    string
		seconds int64
		d       Details
		frame   int64
		why     Reason
	}{
		{"30 s of a minute", 30, pcmMinute, 30 * 44100, ""},
		{"0 s of PCM", 0, pcmMinute, 0, ""},
		{"negative seconds", -1, pcmMinute, 0, ReasonSeekOutOfRange},
		{"0 s of DSD", 0, dsd64Minute, 0, ""},
		{"the exact end", 60, pcmMinute, 0, ReasonSeekOutOfRange},
		{"past the end", 61, pcmMinute, 0, ReasonSeekOutOfRange},
		{"no length", 30, Details{RateHz: 44100, Bits: 16, Channels: 2, Codec: "FLAC", Lossless: true}, 0, ReasonSeekOutOfRange},
		{"no rate", 30, Details{Frames: 60 * 44100, Bits: 16, Channels: 2, Codec: "WAV", Lossless: true}, 0, ReasonSeekOutOfRange},
		{"past the arithmetic", math.MaxInt64, pcmMinute, 0, ReasonSeekOutOfRange},
		{"native DSD", 30, dsd64Minute, 0, ReasonSeekUnsupported},
		{"converted DSD", 30, convertedMinute, 0, ReasonSeekUnsupported},
	} {
		if frame, why := StartFrame(c.seconds, c.d); frame != c.frame || why != c.why {
			t.Errorf("%s: StartFrame(%d) = %d, %q; want %d, %q", c.name, c.seconds, frame, why, c.frame, c.why)
		}
	}
}

// TestAPlayAtAPositionStartsOneSessionThere pins a play at a position, from
// stopped and while another entry plays: one start of the entry, From 0, no
// mark and FromSeconds the position, after the release of any session; the
// answer nil and ""; heard at StartFrame's frame and rate, one track more.
func TestAPlayAtAPositionStartsOneSessionThere(t *testing.T) {
	for _, c := range []struct {
		name    string
		playing bool
		seconds int64
	}{{"from stopped", false, 30}, {"while a plays", true, 30}, {"at 0 s", false, 0}} {
		t.Run(c.name, func(t *testing.T) {
			h := startHarness(t)
			h.be.script(func() { h.be.startDetails = &pcmMinute })
			ids, _ := h.playing(0, "a", "b")
			calls := []string{"release"}
			if !c.playing {
				h.must("stop", h.eng.Stop(bg))
				calls = nil
			}
			before, mark, n := h.snap(), h.be.mark(), h.be.starts()
			if why, err := h.eng.PlayIDAt(bg, ids[1], c.seconds); err != nil || why != "" {
				t.Fatalf("PlayIDAt(b, %d) answered %v, %q; want nil, \"\"", c.seconds, err, why)
			}
			s := h.be.nth(n + 1)
			if got, want := h.transportCalls(mark), append(calls, fmt.Sprintf("start %d", ids[1])); !slices.Equal(got, want) || h.be.starts() != n+1 {
				t.Fatalf("the calls %v, want %v", got, want)
			}
			if s.first.Entry != ids[1] || s.from != 0 || s.seek != (SeekMark{}) || s.fromSeconds != c.seconds {
				t.Fatalf("started %d from %d marked %+v at %d s; want b from 0, no mark, at %d s", s.first.Entry, s.from, s.seek, s.fromSeconds, c.seconds)
			}
			want := Position{Occurrence: s.first.ID}
			if c.seconds > 0 {
				want.Frames, want.RateHz = c.seconds*44100, 44100
			}
			if sn := h.heard(s, s.first.ID); sn.Position() != want || sn.TrackCount() != before.TrackCount()+1 {
				t.Errorf("heard at %+v, %d tracks; want %+v, %d", sn.Position(), sn.TrackCount(), want, before.TrackCount()+1)
			}
		})
	}
}

// TestAPlayAtAPositionTheContentDoesNotTakeStartsFromItsStart pins a position
// the content does not take: one start, From 0 and FromSeconds the position,
// playing from the track's start, the answer nil with its reason: DSD, native
// or converted, seek_unsupported; PCM of no length, at its exact end or past
// it, seek_out_of_range; no Details before the Start answered, seek_unavailable.
func TestAPlayAtAPositionTheContentDoesNotTakeStartsFromItsStart(t *testing.T) {
	pcm := func(frames int64) *Details {
		return &Details{Frames: frames, RateHz: 44100, Bits: 16, Channels: 2, Codec: "FLAC", Lossless: true}
	}
	for _, c := range []struct {
		name string
		d    *Details // reported before the Start answers; nil: once the occurrence is heard
		why  Reason
	}{
		{"native DSD", &dsd64Minute, ReasonSeekUnsupported},
		{"converted DSD", &convertedMinute, ReasonSeekUnsupported},
		{"PCM of no length", pcm(0), ReasonSeekOutOfRange},
		{"PCM at its exact end", pcm(30 * 44100), ReasonSeekOutOfRange},
		{"PCM past its end", pcm(20 * 44100), ReasonSeekOutOfRange},
		{"no Details before the Start answers", nil, ReasonSeekUnavailable},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := startHarness(t)
			h.be.script(func() { h.be.startDetails = c.d })
			ids := h.insert("a", "b")
			h.available()
			if why, err := h.eng.PlayIDAt(bg, ids[1], 30); err != nil || why != c.why {
				t.Fatalf("PlayIDAt(b, 30) answered %v, %q; want nil, %q", err, why, c.why)
			}
			s := h.be.nth(1)
			if h.be.starts() != 1 || s.first.Entry != ids[1] || s.from != 0 || s.fromSeconds != 30 {
				t.Fatalf("%d starts, the first of %d from %d at %d s; want one of b from 0 at 30 s", h.be.starts(), s.first.Entry, s.from, s.fromSeconds)
			}
			if c.d == nil {
				s.ev.(DetailsEvents).Details(s.id, s.first.ID, pcmMinute)
			}
			if p := h.heard(s, s.first.ID).Position(); p.Occurrence != s.first.ID || p.Frames != 0 {
				t.Errorf("heard at %+v, want its start", p)
			}
		})
	}
}

// TestAPlayAtAPositionIsItsEntrysAlone pins where a play's position goes:
// PlayIDAt(b, 30) while a plays, a's release held, then a command or a script.
// What drops a seek's target drops the position: no later start carries one,
// and the play answers an error or seek_unavailable, never "". A Play or a
// Pause keeps it; another position replaces it, the first then answering
// seek_unavailable, as b refused at its start, before or after its Details.
func TestAPlayAtAPositionIsItsEntrysAlone(t *testing.T) {
	var hold Hold
	stopThenPlay := func(h *harness, _ []uint32) {
		h.waitSnap("stopped", func(sn *Snapshot) bool { return sn.State() == Stopped })
		h.must("play", h.eng.Play(bg))
	}
	at := func(i int, seconds int64) func(*harness, []uint32) <-chan error {
		return func(h *harness, ids []uint32) <-chan error {
			return async(func() error {
				if why, err := h.eng.PlayIDAt(bg, ids[i], seconds); err != nil || why != "" {
					return fmt.Errorf("the second play at a position answered %v, %q; want nil, \"\"", err, why)
				}
				return nil
			})
		}
	}
	refuseB := func(details bool) func(*harness, []uint32) <-chan error {
		return func(h *harness, ids []uint32) <-chan error {
			h.be.script(func() {
				h.be.onStart = func(_ context.Context, s *fakeSession) error {
					if s.first.Entry != ids[1] {
						return s.open()
					}
					if details {
						s.ev.(DetailsEvents).Details(s.id, s.first.ID, pcmMinute)
					}
					return &Unplayable{Reason: ReasonRefusedContent, Detail: "the test refuses b"}
				}
			})
			return nil
		}
	}
	for _, c := range []struct {
		name string
		op   string // the owner's name of do's command, applied before the release goes on
		do   func(h *harness, ids []uint32) <-chan error
		then func(h *harness, ids []uint32)
		// starts are the sessions after a's, an index in ids and FromSeconds;
		// nil for a drop, every later start at no position.
		starts [][2]int64
		first  Reason
	}{
		{"stop, then play once stopped", "stop", func(h *harness, _ []uint32) <-chan error { return async(func() error { return h.eng.Stop(bg) }) }, stopThenPlay, nil, ""},
		{"next", "next", func(h *harness, _ []uint32) <-chan error { return async(func() error { return h.eng.Next(bg) }) }, nil, nil, ""},
		{"play id b", "play id", func(h *harness, ids []uint32) <-chan error {
			return async(func() error { return h.eng.PlayID(bg, ids[1]) })
		}, nil, nil, ""},
		{"delete all, inserts, play", "", func(h *harness, _ []uint32) <-chan error {
			h.must("delete all", h.eng.DeleteAll(bg))
			h.insert("x", "y")
			return nil
		}, stopThenPlay, nil, ""},
		{"delete b", "", func(h *harness, ids []uint32) <-chan error { h.must("delete b", h.eng.Delete(bg, ids[1])); return nil }, nil, nil, ""},
		{"maintenance entered and left, then play", "enter maintenance", func(h *harness, _ []uint32) <-chan error {
			return async(func() (err error) { hold, err = h.eng.EnterMaintenance(bg, h.snap().Generation(), "t"); return })
		}, func(h *harness, ids []uint32) {
			h.must("exit", h.eng.ExitMaintenance(bg, hold.Lease))
			stopThenPlay(h, ids)
		}, nil, ""},
		{"play", "play", func(h *harness, _ []uint32) <-chan error { return async(func() error { return h.eng.Play(bg) }) }, nil, [][2]int64{{1, 30}}, ""},
		{"pause", "", func(h *harness, _ []uint32) <-chan error { h.must("pause", h.eng.Pause(bg)); return nil }, nil, [][2]int64{{1, 30}}, ""},
		{"play id b at 40 s", "play id", at(1, 40), nil, [][2]int64{{1, 40}}, ReasonSeekUnavailable},
		{"play id c at 30 s", "play id", at(2, 30), nil, [][2]int64{{2, 30}}, ReasonSeekUnavailable},
		{"b refused at its start", "", refuseB(false), nil, [][2]int64{{1, 30}, {2, 0}}, ReasonSeekUnavailable},
		{"b refused after its Details", "", refuseB(true), nil, [][2]int64{{1, 30}, {2, 0}}, ReasonSeekUnavailable},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := startHarness(t)
			h.be.script(func() { h.be.startDetails = &pcmMinute })
			ids, _ := h.playing(0, "a", "b", "c")
			g := holdReleases(h)
			var why Reason
			mark := h.appliedMark()
			first := h.playAt(ids[1], 30, &why)
			h.waitApplied("play id", mark)
			mark = h.appliedMark()
			done := c.do(h, ids)
			if c.op != "" {
				h.waitApplied(c.op, mark)
			}
			g.open()
			err := h.result("the play at 30 s", first)
			if done != nil {
				h.must(c.name, h.result(c.name, done))
			}
			if c.then != nil {
				c.then(h, ids)
			}
			later := h.startsAfter(1, ids)
			switch {
			case c.starts != nil:
				if err != nil || why != c.first || !slices.Equal(later, c.starts) {
					t.Errorf("answered %v, %q, and started %v; want nil, %q, and %v", err, why, later, c.first, c.starts)
				}
			case err == nil && why != ReasonSeekUnavailable, len(later) == 0, slices.ContainsFunc(later, func(s [2]int64) bool { return s[1] != 0 }):
				t.Errorf("answered %v, %q, and started %v; want an error or seek_unavailable, and a start at no position", err, why, later)
			}
		})
	}
}

// TestARefusedPlayAtAPositionChangesNothing pins PlayIDAt's refusals, from
// stopped: negative seconds (seek_out_of_range), an ID the queue does not hold
// and a configuration reservation held, each changing nothing and calling
// nothing; a PlayID of the entry after them starts at no position.
func TestARefusedPlayAtAPositionChangesNothing(t *testing.T) {
	for _, c := range []struct {
		name    string
		i       int // in a, b and an ID the queue does not hold
		seconds int64
		reserve bool
		why     Reason
	}{
		{"seconds -1", 1, -1, false, ReasonSeekOutOfRange},
		{"an ID the queue does not hold", 2, 30, false, ReasonIDNotFound},
		{"a configuration reservation held", 1, 30, true, ReasonConfiguring},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := startHarness(t)
			h.be.script(func() { h.be.startDetails = &pcmMinute })
			ids := append(h.insert("a", "b"), 99)
			h.available()
			l, err := ConfigLease{}, error(nil)
			if c.reserve {
				l, err = h.reserveWithin("the reservation")
			}
			h.must("the reservation", err)
			before, mark := h.snap(), h.be.mark()
			_, err = h.eng.PlayIDAt(bg, ids[c.i], c.seconds)
			h.refused(c.name, err, c.why)
			unchanged(t, c.name, before, h.snap())
			if calls := h.be.callsSince(mark); len(calls) != 0 {
				t.Errorf("a refused play at a position made the calls %v", calls)
			}
			if c.reserve {
				h.releaseWithin("the reservation's release", l)
			}
			h.must("play id b", h.eng.PlayID(bg, ids[1]))
			if s := h.be.nth(1); s.fromSeconds != 0 {
				t.Errorf("a PlayID after the refusal started at %d s, want no position", s.fromSeconds)
			}
		})
	}
}
