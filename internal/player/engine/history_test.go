package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
)

// histSource is the source every play of these tests names.
const histSource = "local-source"

// histT0 is when these tests' samples are measured from.
var histT0 = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

// playSink is a HistorySink that records every attempt and every play it
// wrote. verdict, when set, answers attempt n (from 1), and a play is written
// only on nil; while hold is set, a Write waits until it is closed, or its
// context ends where honour is set; entered, when set, hears each attempt.
type playSink struct {
	mu       sync.Mutex
	attempts []Play
	written  []Play
	verdict  func(n int) error
	hold     chan struct{}
	honour   bool
	entered  chan Play
}

func (k *playSink) Write(ctx context.Context, p Play) error {
	k.mu.Lock()
	k.attempts = append(k.attempts, p)
	n, verdict, hold, honour, entered := len(k.attempts), k.verdict, k.hold, k.honour, k.entered
	k.mu.Unlock()
	if entered != nil {
		entered <- p
	}
	if hold != nil && honour {
		select {
		case <-hold:
		case <-ctx.Done():
			return ctx.Err()
		}
	} else if hold != nil {
		<-hold
	}
	var err error
	if verdict != nil {
		err = verdict(n)
	}
	if err == nil {
		k.mu.Lock()
		k.written = append(k.written, p)
		k.mu.Unlock()
	}
	return err
}

// plays is what k wrote, in order; tries, every attempt.
func (k *playSink) plays() []Play { k.mu.Lock(); defer k.mu.Unlock(); return slices.Clone(k.written) }
func (k *playSink) tries() []Play { k.mu.Lock(); defer k.mu.Unlock(); return slices.Clone(k.attempts) }

// histHarness boots an engine whose history goes to k, its plays bounded by
// capacity where that is not 0, done hearing each final its worker is done
// with where it is set, and returns it with the history's own clock, which
// moves only when the test moves it.
func histHarness(t *testing.T, k *playSink, capacity int, done func()) (*harness, *fakeClock) {
	hc := newFakeClock()
	h := newHarness(t)
	h.tweak = func(c *Config) {
		c.History, c.HistorySource = k, histSource
		c.seams.historyCap, c.seams.historyDone, c.seams.historyClock = capacity, done, hc
	}
	return h.boot(), hc
}

// histFile writes the library's file rel under dir, a new file each time, and
// returns its binding, its identity read through an open handle as the
// library's open reads it, never by path: on Windows a stat by path names the
// file by that path alone, so it would compare as the file that replaced it.
func histFile(t *testing.T, dir, rel, body string) Binding {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p+".new", []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(p+".new", p); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	return Binding{Path: rel, File: fi}
}

// sample reports s's history sample of o, secs of its own content heard at
// 44.1 kHz in b, measured secs after histT0, and waits until the owner has
// handled it: the position report posted after it, handled after it.
func (h *harness) sample(s *fakeSession, o OccurrenceID, secs float64, b Binding) {
	h.t.Helper()
	he, ok := s.ev.(HistoryEvents)
	if !ok {
		h.t.Fatal("the engine's Events take no history samples")
	}
	mark := h.appliedMark()
	d := time.Duration(secs * float64(time.Second))
	he.Heard(s.id, Heard{Occurrence: o, Frames: int64(secs * 44100), RateHz: 44100, Measured: histT0.Add(d), Binding: b})
	h.waitApplied("handled heard", mark) // an earlier position's note may still be due
	s.position(o, 0)
	h.waitApplied("handled position", mark)
}

// secsOf is p's time heard.
func secsOf(p Play) float64 { return float64(p.Frames) / float64(p.RateHz) }

// onePlay requires that k wrote exactly one play, and returns it.
func onePlay(t *testing.T, k *playSink, what string) Play {
	t.Helper()
	ps := k.plays()
	if len(ps) != 1 {
		t.Fatalf("one play became two: %s wrote %d plays, want exactly 1: %+v", what, len(ps), ps)
	}
	return ps[0]
}

// TestHistoryOwnership pins the engine's history of its own plays (B1041):
// one play per occurrence heard, whatever its samples, a pause, its release of
// the device and the resume, and across seeks either way on the same file,
// sealed once with an event ID that is a random lowercase UUID, the first
// sample's time, the player, the source and the file its open bound; each
// segment adds what rose since its last sample, a stale session's sample
// nothing, and a seek whose session bound another file seals the play and
// starts another; nothing heard, no binding, an occurrence no session holds
// or one an edit removed before its session accepted its crossing make none,
// while one whose crossing it accepted keeps its play past a Delete, and a
// successor's crossing seals the play before it.
func TestHistoryOwnership(t *testing.T) {
	t.Run("one play across samples, a pause, its release and the resume", func(t *testing.T) {
		k := &playSink{}
		h, _ := histHarness(t, k, 0, nil)
		a := histFile(t, t.TempDir(), "Album/a.flac", "a")
		_, s := h.playing(0, "a")
		x := s.first.ID
		h.sample(s, x, 0, a)
		h.sample(s, x, 1, a)
		h.sample(s, x, 2.5, a)
		h.must("pause", h.eng.Pause(bg))
		s.deviceReleased()
		h.waitSnap("the device released", func(sn *Snapshot) bool { return sn.DeviceReleased() })
		h.must("resume", h.eng.Play(bg))
		h.sample(s, x, 2.5, a)
		h.sample(s, x, 2, a)
		h.sample(s, x, 4, a)
		h.must("stop", h.eng.Stop(bg))
		h.shutdown()
		p := onePlay(t, k, "a play paused, released and resumed")
		if u, err := uuid.Parse(p.EventID); err != nil || u.String() != p.EventID || u.Version() != 4 {
			t.Errorf("the event ID %q is not a random lowercase UUID (%v)", p.EventID, err)
		}
		want := Play{EventID: p.EventID, HeardAt: histT0.Add(time.Second).UnixNano(), Producer: h.config().PlayerUUID,
			Source: histSource, Binding: a, Frames: 4 * 44100, RateHz: 44100}
		if !reflect.DeepEqual(p, want) {
			t.Errorf("the play is %+v, want %+v", p, want)
		}
	})
	t.Run("a seek continues the play, either way", func(t *testing.T) {
		k := &playSink{}
		h, _ := histHarness(t, k, 0, nil)
		a := histFile(t, t.TempDir(), "Album/a.flac", "a")
		_, s1 := h.heardAt(0, pcmMinute, 0, "a")
		x := s1.first.ID
		h.sample(s1, x, 4, a)
		h.sample(s1, x, 10, a)
		h.must("seek forward", h.eng.SeekAbsolute(bg, 30))
		s2 := h.be.nth(2)
		h.sample(s2, x, 0.5, a)
		h.sample(s2, x, 1, a)
		h.must("seek back", h.eng.SeekAbsolute(bg, 5))
		s3 := h.be.nth(3)
		h.sample(s3, x, 2, a)
		h.must("stop", h.eng.Stop(bg))
		h.shutdown()
		p := onePlay(t, k, "a play sought forward and back")
		switch got := secsOf(p); {
		case got > 13:
			t.Errorf("seek counted twice: the play heard %g s, want 13 s", got)
		case got < 13:
			t.Errorf("a seek lost time: the play heard %g s, want 13 s", got)
		}
	})
	t.Run("a stale sample of the session a seek left adds nothing", func(t *testing.T) {
		k := &playSink{}
		h, _ := histHarness(t, k, 0, nil)
		a := histFile(t, t.TempDir(), "Album/a.flac", "a")
		_, s1 := h.heardAt(0, pcmMinute, 0, "a")
		x := s1.first.ID
		h.sample(s1, x, 10, a)
		h.must("seek", h.eng.SeekAbsolute(bg, 30))
		s2 := h.be.nth(2)
		h.sample(s2, x, 0.5, a)
		h.sample(s1, x, 12, a)
		h.must("stop", h.eng.Stop(bg))
		h.shutdown()
		if got := secsOf(onePlay(t, k, "a play beside a stale sample")); got != 10.5 {
			t.Errorf("stale token added time: the play heard %g s, want 10.5 s", got)
		}
	})
	t.Run("a seek whose session bound another file starts another play", func(t *testing.T) {
		k := &playSink{}
		h, _ := histHarness(t, k, 0, nil)
		dir := t.TempDir()
		a := histFile(t, dir, "Album/a.flac", "a")
		_, s1 := h.heardAt(0, pcmMinute, 0, "a")
		x := s1.first.ID
		h.sample(s1, x, 10, a)
		h.must("seek", h.eng.SeekAbsolute(bg, 30))
		s2 := h.be.nth(2)
		b := histFile(t, dir, "Album/a.flac", "b")
		h.sample(s2, x, 0, b)
		h.sample(s2, x, 0.5, b)
		h.sample(s2, x, 1.5, b)
		h.must("stop", h.eng.Stop(bg))
		h.shutdown()
		ps := k.plays()
		if len(ps) != 2 || secsOf(ps[0]) != 10 || secsOf(ps[1]) != 1.5 || ps[0].EventID == ps[1].EventID ||
			!reflect.DeepEqual(ps[0].Binding, a) || !reflect.DeepEqual(ps[1].Binding, b) {
			t.Fatalf("seek merged replacement: %+v; want 10 s of the first file, then 1.5 s of its replacement under another ID", ps)
		}
		if ps[1].HeardAt != histT0.Add(500*time.Millisecond).UnixNano() {
			t.Errorf("the replacement's play was first heard at %d, want its first positive sample's time", ps[1].HeardAt)
		}
	})
	t.Run("what makes no play", func(t *testing.T) {
		k := &playSink{}
		h, _ := histHarness(t, k, 0, nil)
		dir := t.TempDir()
		a := histFile(t, dir, "Album/a.flac", "a")
		bf := histFile(t, dir, "Album/b.flac", "b")
		ids, s := h.playing(0, "a", "b", "c")
		x := s.first.ID
		h.sample(s, x, 0, a)
		h.sample(s, x, 1, Binding{File: a.File})
		b := s.successor(x)
		g := holdReleases(h)
		h.must("delete b", h.eng.Delete(bg, ids[1]))
		h.sample(s, b.ID, 1, bf)
		h.sample(s, x+100, 1, a)
		g.open()
		h.must("stop", h.eng.Stop(bg))
		h.sample(s, x, 3, a)
		h.shutdown()
		if ps := k.plays(); len(ps) != 0 {
			t.Errorf("nothing heard, no binding, a removed successor, an unknown occurrence and a late sample made plays: %+v", ps)
		}
	})
	t.Run("an Audible its session accepted keeps its play past a Delete", func(t *testing.T) {
		k := &playSink{}
		h, _ := histHarness(t, k, 0, nil)
		a := histFile(t, t.TempDir(), "Album/a.flac", "a")
		ids, s := h.playing(0, "a")
		g := holdReleases(h)
		h.must("delete a", h.eng.Delete(bg, ids[0]))
		h.sample(s, s.first.ID, 1, a)
		g.open()
		h.shutdown()
		if ps := k.plays(); len(ps) != 1 || secsOf(ps[0]) != 1 {
			t.Fatalf("a Delete after the Audible lost its play: the sink has %+v, want one play of 1 s", ps)
		}
	})
	t.Run("a successor deleted too late to cut, its Audible refused, makes no play", func(t *testing.T) {
		k := &playSink{}
		h, _ := histHarness(t, k, 0, nil)
		bf := histFile(t, t.TempDir(), "Album/b.flac", "b")
		ids, s := h.playing(0, "a", "b", "c")
		h.be.script(func() {
			h.be.onCut = func(context.Context, *fakeSession, OccurrenceID) (bool, error) { return false, nil }
		})
		b := s.successor(s.first.ID)
		mark := h.appliedMark()
		s.submitted(b.ID)
		h.waitApplied("handled submitted", mark)
		g := holdReleases(h)
		mark = h.appliedMark()
		h.must("delete b", h.eng.Delete(bg, ids[1]))
		h.waitApplied("handled call cut", mark)
		mark = h.appliedMark()
		s.audible(b.ID)
		h.waitApplied("handled audible", mark)
		if sn := h.snap(); sn.LastStop().Reason != ReasonRemovedAudible {
			t.Fatalf("the engine took b's Audible: last stop %+v, want %s", sn.LastStop(), ReasonRemovedAudible)
		}
		h.sample(s, b.ID, 1, bf)
		g.open()
		h.shutdown()
		if ps := k.plays(); len(ps) != 0 {
			t.Errorf("a successor whose Audible the engine refused made plays: %+v", ps)
		}
	})
	t.Run("a successor's crossing seals the play before it", func(t *testing.T) {
		k := &playSink{}
		h, _ := histHarness(t, k, 0, nil)
		dir := t.TempDir()
		a := histFile(t, dir, "Album/a.flac", "a")
		bf := histFile(t, dir, "Album/b.flac", "b")
		_, s := h.playing(0, "a", "b")
		x := s.first.ID
		h.sample(s, x, 5, a)
		b := s.successor(x)
		s.submitted(b.ID)
		h.sample(s, b.ID, 0.25, bf)
		mark := h.appliedMark()
		s.audible(b.ID)
		h.waitApplied("handled audible", mark)
		h.sample(s, x, 6, a)
		h.sample(s, b.ID, 1, bf)
		h.must("stop", h.eng.Stop(bg))
		h.shutdown()
		ps := k.plays()
		if len(ps) != 2 || ps[0].Binding.Path != a.Path || ps[1].Binding.Path != bf.Path || ps[0].EventID == ps[1].EventID {
			t.Fatalf("the plays are %+v; want a's, then b's under another ID", ps)
		}
		if secsOf(ps[0]) != 5 || secsOf(ps[1]) != 1 {
			t.Errorf("the predecessor gained time after its successor's crossing: a heard %g s and b %g s, want 5 and 1", secsOf(ps[0]), secsOf(ps[1]))
		}
	})
}

// TestHistoryReleaseDeadline pins when a sample is taken (B1041): at its
// reading of the clock the release's deadline is on, under the sender lock,
// so a sample received at or after its session's release deadline opens and
// extends no play, and one received before it counts however late the owner
// takes it, ahead of whatever closes the history on that deadline.
func TestHistoryReleaseDeadline(t *testing.T) {
	// stopping plays a, sampled for secs first where secs is positive, and
	// asks a Stop whose release is held until the returned gate opens, once
	// the owner has dispatched it, the release's deadline timers armed.
	stopping := func(t *testing.T, secs float64) (*harness, *playSink, *fakeSession, Binding, gate, <-chan error) {
		k := &playSink{}
		h, _ := histHarness(t, k, 0, nil)
		a := histFile(t, t.TempDir(), "Album/a.flac", "a")
		_, s := h.playing(0, "a")
		if secs > 0 {
			h.sample(s, s.first.ID, secs, a)
		}
		g := holdReleases(h)
		mark := h.appliedMark()
		stop := async(func() error { return h.eng.Stop(bg) })
		h.be.waitFor("the release", func() bool { return h.be.countLocked("release") == 1 })
		h.waitApplied("stop", mark)
		return h, k, s, a, g, stop
	}
	// stopped lets the release go and shuts the engine down, and requires the
	// plays written to have heard want seconds each, in order.
	stopped := func(t *testing.T, h *harness, k *playSink, g gate, stop <-chan error, what string, want ...float64) {
		t.Helper()
		g.open()
		_ = h.result("stop", stop)
		h.shutdown()
		var got []float64
		for _, p := range k.plays() {
			got = append(got, secsOf(p))
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: the plays heard %v s, want %v s", what, got, want)
		}
	}
	for _, c := range []struct {
		name   string
		before float64       // what a sample counted before the release
		skip   time.Duration // from the release to the sample's receipt
		want   []float64
	}{
		{"after the deadline, it opens no play", 0, ReleaseTimeout + time.Second, nil},
		{"after the deadline, it extends no play", 1, ReleaseTimeout + time.Second, []float64{1}},
		{"at the deadline, it extends no play", 1, ReleaseTimeout, []float64{1}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, k, s, a, g, stop := stopping(t, c.before)
			h.clk.Skip(c.skip)
			h.sample(s, s.first.ID, 3, a)
			stopped(t, h, k, g, stop, "a sample received at or after the release's deadline", c.want...)
		})
	}
	t.Run("received before the deadline and taken after it, it counts", func(t *testing.T) {
		h, k, s, a, g, stop := stopping(t, 1)
		h.holdNote("handled position")
		s.position(s.first.ID, 0) // the owner is held at its note, before the sample
		h.clk.Skip(ReleaseTimeout - time.Millisecond)
		mark := h.appliedMark()
		s.ev.(HistoryEvents).Heard(s.id, Heard{Occurrence: s.first.ID, Frames: 3 * 44100, RateHz: 44100,
			Measured: histT0.Add(3 * time.Second), Binding: a})
		h.clk.Skip(time.Second)
		h.waitApplied("handled heard", mark)
		stopped(t, h, k, g, stop, "a sample received before the deadline and taken after it", 3)
	})
	// A sample read before the deadline, its send held right after the reading
	// (catchNow, armed once every other goroutine of the bubble is blocked, so
	// the reading it catches is the sample's), keeps what closes the history on
	// the deadline behind it: once every other goroutine is blocked again, that
	// message has been handled, or its sender waits for the sender lock.
	for _, c := range []struct {
		name, note  string
		unconfirmed bool // its Release answers ErrReleaseUnconfirmed as its context ends
		compete     func(h *harness, s *fakeSession)
	}{
		{"the deadline's timer", "handled release deadline", false, func(h *harness, _ *fakeSession) { h.clk.Advance(ReleaseTimeout) }},
		{"a Release unconfirmed at its context's end", "handled call release", true, func(h *harness, _ *fakeSession) { h.clk.Advance(ReleaseTimeout) }},
		{"a late Events.Released", "handled released", false, func(h *harness, s *fakeSession) {
			h.clk.Skip(ReleaseTimeout) // the deadline's timer is late
			s.ev.Released(s.id)
		}},
	} {
		t.Run("read before the deadline and held, it counts ahead of "+c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				k := &playSink{}
				h, _ := histHarness(t, k, 0, nil)
				a := histFile(t, t.TempDir(), "Album/a.flac", "a")
				_, s := h.playing(0, "a")
				h.sample(s, s.first.ID, 1, a)
				g := holdReleases(h)
				if c.unconfirmed {
					h.be.script(func() {
						h.be.onRelease = func(ctx context.Context, _ *fakeSession) error {
							<-ctx.Done()
							return errors.Join(ErrReleaseUnconfirmed, ctx.Err())
						}
					})
				}
				mark := h.appliedMark()
				stop := async(func() error { return h.eng.Stop(bg) })
				h.waitApplied("stop", mark) // the release asked, both its timers armed
				synctest.Wait()
				caught, resume := make(chan struct{}), newGate()
				letGoAtEnd(t, resume)
				h.clk.catchNow(func(time.Time) { close(caught); <-resume })
				go s.ev.(HistoryEvents).Heard(s.id, Heard{Occurrence: s.first.ID, Frames: 3 * 44100, RateHz: 44100,
					Measured: histT0.Add(3 * time.Second), Binding: a})
				<-caught
				mark = h.appliedMark()
				competed := make(chan struct{})
				go func() { defer close(competed); c.compete(h, s) }()
				synctest.Wait()
				h.appliedMu.Lock()
				handled := slices.Contains(h.appliedOps[mark:], c.note)
				h.appliedMu.Unlock()
				select {
				case <-competed:
					if !handled {
						t.Fatalf("%s returned with its message neither handled nor waiting", c.name)
					}
				default: // its sender waits for the sender lock
				}
				resume.open()
				h.waitApplied(c.note, mark)
				waitClosed(t, c.name+" to return", competed)
				stopped(t, h, k, g, stop, "a sample read before the deadline and held behind "+c.name, 3)
			})
		})
	}
}

// TestHistoryOrder pins the order the sink receives plays in (B1041): a play
// sealed while an earlier play a seek carries is open is held behind it,
// within the plays' bound, and follows it to the worker as it seals, by
// whichever path: its session's release, heard again or not, a binding that
// differs, a successor's crossing, the seek dropped or the shutdown, however
// long a pause and its resume put that off. A play capture refused writes
// nothing, so nothing waits for it (B1553).
func TestHistoryOrder(t *testing.T) {
	type rig struct {
		h    *harness
		k    *playSink
		hc   *fakeClock
		done chan struct{}
		dir  string
		a    Binding
		x    OccurrenceID // a's occurrence, the seek's target
	}
	// seeking plays a then b with room for capacity plays, a heard 10 s, and
	// seeks in a, paused or playing, the release held until b is first
	// measured, 0.5 s, at its teardown; it returns once the seek answers. With
	// room for one, an earlier play, z, holds that place in the sink until a
	// has been heard, so capture refuses a's and has the place for b's.
	seeking := func(t *testing.T, capacity int, paused bool) rig {
		done := make(chan struct{}, 8)
		r := rig{k: &playSink{}, done: done, dir: t.TempDir()}
		r.h, r.hc = histHarness(t, r.k, capacity, func() { done <- struct{}{} })
		h, free := r.h, func() {}
		if capacity == 1 {
			full := newGate()
			letGoAtEnd(t, full)
			r.k.hold, r.k.honour, r.k.entered = full, true, make(chan Play, 8)
			h.gapless(1, "z")
			entered(t, r.k)
			free = func() { full.open(); h.histWait(r.hc, done, 1) }
		}
		r.a = histFile(t, r.dir, "Album/a.flac", "a")
		_, s1 := h.heardAt(0, pcmMinute, 0, "a", "b")
		r.x = s1.first.ID
		h.sample(s1, r.x, 10, r.a)
		free()
		b := s1.successor(r.x)
		if paused {
			h.must("pause", h.eng.Pause(bg))
		}
		g, n := holdReleases(h), h.be.count("release")
		seek := async(func() error { return h.eng.SeekAbsolute(bg, 30) })
		h.be.waitFor("the seek's release", func() bool { return h.be.countLocked("release") == n+1 })
		h.sample(s1, b.ID, 0.5, histFile(t, r.dir, "Album/b.flac", "b"))
		g.open()
		h.must("seek", h.result("seek", seek))
		return r
	}
	// wrote waits until the worker is done with n more plays, then requires
	// the sink to have received want, each play's path and time, in order.
	wrote := func(t *testing.T, r rig, n int, what string, want ...string) {
		t.Helper()
		r.h.histWait(r.hc, r.done, n)
		var got []string
		for _, p := range r.k.plays() {
			got = append(got, fmt.Sprintf("%s %gs", p.Binding.Path, secsOf(p)))
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%s: the sink received %v, want %v", what, got, want)
		}
	}
	for _, again := range []float64{2, 0} {
		t.Run(fmt.Sprintf("its session's release, a heard %g s more", again), func(t *testing.T) {
			r := seeking(t, 2, false)
			if s2 := r.h.be.nth(2); again > 0 {
				r.h.sample(s2, r.x, again, r.a)
			}
			r.h.must("stop", r.h.eng.Stop(bg))
			r.h.shutdown()
			wrote(t, r, 2, "b first measured at the teardown of a's seek", fmt.Sprintf("Album/a.flac %gs", 10+again), "Album/b.flac 0.5s")
		})
	}
	t.Run("a binding that differs", func(t *testing.T) {
		r := seeking(t, 3, false) // a and b hold two places as the replacement's play opens
		r.h.sample(r.h.be.nth(2), r.x, 1, histFile(t, r.dir, "Album/a.flac", "a, replaced"))
		wrote(t, r, 2, "a sealed as its replacement was heard", "Album/a.flac 10s", "Album/b.flac 0.5s")
		r.h.must("stop", r.h.eng.Stop(bg))
		r.h.shutdown()
		wrote(t, r, 1, "the replacement's own play after", "Album/a.flac 10s", "Album/b.flac 0.5s", "Album/a.flac 1s")
	})
	t.Run("a successor's crossing", func(t *testing.T) {
		r := seeking(t, 2, false)
		s2 := r.h.be.nth(2)
		mark := r.h.appliedMark()
		s2.audible(r.x)
		r.h.waitApplied("handled audible", mark)
		r.h.sample(s2, r.x, 2, r.a)
		r.h.cross(s2, r.x)
		wrote(t, r, 2, "a sealed at its successor's crossing", "Album/a.flac 12s", "Album/b.flac 0.5s")
	})
	t.Run("the seek dropped", func(t *testing.T) {
		r := seeking(t, 2, true)
		r.h.must("stop", r.h.eng.Stop(bg))
		wrote(t, r, 2, "a sealed as the stop dropped its seek", "Album/a.flac 10s", "Album/b.flac 0.5s")
	})
	// waits requires, once every other goroutine of the bubble is blocked, that
	// the sink has seen no attempt: b, sealed, waits for a's play.
	waits := func(t *testing.T, r rig, when string) {
		t.Helper()
		synctest.Wait()
		if tries := r.k.tries(); len(tries) != 0 {
			t.Fatalf("%s: the sink has seen %+v, want no attempt while b waits for a", when, tries)
		}
	}
	for _, c := range []struct {
		name, a string // a's play as it is written
		end     func(t *testing.T, r rig)
	}{
		{"the shutdown", "Album/a.flac 10s", func(*testing.T, rig) {}},
		{"a resume and the end of a's play", "Album/a.flac 12s", func(t *testing.T, r rig) {
			r.h.must("resume", r.h.eng.Play(bg))
			r.h.sample(r.h.be.nth(2), r.x, 2, r.a)
			waits(t, r, "a's play resumed")
			r.h.must("stop", r.h.eng.Stop(bg))
		}},
	} {
		t.Run("a pause after the seek, then "+c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := seeking(t, 2, true)
				waits(t, r, "paused after the seek")
				c.end(t, r)
				r.h.shutdown()
				wrote(t, r, 2, "a's play carried through a pause to "+c.name, c.a, "Album/b.flac 0.5s")
			})
		})
	}
	t.Run("a refused play, for which nothing waits", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := seeking(t, 1, true)
			synctest.Wait()
			if n, at := r.h.eng.hist.refused.Load(), r.h.snap().State(); n != 1 || at != Paused {
				t.Fatalf("%d plays refused and the engine %s; want a's alone refused and the seek paused", n, at)
			}
			wrote(t, r, 0, "b sealed while the paused seek carries a's refused play", "Album/z.flac 1s", "Album/b.flac 0.5s")
			r.h.shutdown()
			wrote(t, r, 0, "a's refused play sealed at the shutdown", "Album/z.flac 1s", "Album/b.flac 0.5s")
		})
	})
}

// TestHistorySignal pins what tells the backend to sample (B1041): a session
// is started with SessionOptions' History set while the engine has a
// HistorySink, and unset otherwise.
func TestHistorySignal(t *testing.T) {
	for _, on := range []bool{false, true} {
		h := newHarness(t)
		if on {
			h.tweak = func(c *Config) { c.History = &playSink{} }
		}
		if _, s := h.boot().playing(0, "a"); s.opts.History != on {
			t.Errorf("with a sink %v, the session's History is %v", on, s.opts.History)
		}
	}
}

// histWait waits until the history's worker has been done with n finals
// since the count began, firing the history clock's timers (a retry's
// backoff) while it waits.
func (h *harness) histWait(hc *fakeClock, done <-chan struct{}, n int) {
	h.t.Helper()
	timer := time.NewTimer(*watchdog)
	defer timer.Stop()
	for n > 0 {
		armed := hc.Armed()
		if hc.Pending() > 0 {
			hc.advanceToNext()
		}
		select {
		case <-done:
			n--
		case <-armed:
		case <-timer.C:
			h.t.Fatalf("waited %v for the history's worker: %d finals still to come", *watchdog, n)
		}
	}
}

// cross reports s's successor after o submitted and crossed, waits until the
// owner has handled its Audible, and returns it.
func (h *harness) cross(s *fakeSession, o OccurrenceID) OccurrenceID {
	h.t.Helper()
	next := s.successor(o)
	s.submitted(next.ID)
	mark := h.appliedMark()
	s.audible(next.ID)
	h.waitApplied("handled audible", mark)
	return next.ID
}

// gapless plays refs as one session, each sampled secs before the next
// crosses, the last sampled and stopped.
func (h *harness) gapless(secs float64, refs ...string) {
	h.t.Helper()
	dir := h.t.TempDir()
	_, s := h.playing(0, refs...)
	o := s.first.ID
	for i, r := range refs {
		h.sample(s, o, secs, histFile(h.t, dir, "Album/"+r+".flac", r))
		if i < len(refs)-1 {
			o = h.cross(s, o)
		}
	}
	h.must("stop", h.eng.Stop(bg))
}

// entered waits for k's next attempt.
func entered(t *testing.T, k *playSink) {
	t.Helper()
	select {
	case <-k.entered:
	case <-time.After(*watchdog):
		t.Fatalf("waited %v for an attempt to reach the sink", *watchdog)
	}
}

// TestHistoryDrain pins the history's delivery (B1041): one bounded queue of
// finals and one worker; a play reserves its place at its first evidence and
// holds it until its final is done; a full queue refuses a new play, visibly
// and for good; a transient error or a panic tries the identical play again,
// a refusal retires it and stops capture while what was admitted is still
// written; the shutdown seals what is left and drains within HistoryDrain,
// abandoning a write that outlasts it with no attempt after; and a panic on
// the owner stops the worker.
func TestHistoryDrain(t *testing.T) {
	t.Run("a final at shutdown", func(t *testing.T) {
		k := &playSink{}
		h, _ := histHarness(t, k, 0, nil)
		a := histFile(t, t.TempDir(), "Album/a.flac", "a")
		_, s := h.playing(0, "a")
		h.sample(s, s.first.ID, 3, a)
		h.shutdown()
		if ps := k.plays(); len(ps) != 1 || secsOf(ps[0]) != 3 {
			t.Fatalf("final missing at shutdown: the sink has %+v, want one play of 3 s", ps)
		}
	})
	t.Run("a full queue refuses a new play, and admits none of it later", func(t *testing.T) {
		done := make(chan struct{}, 8)
		k := &playSink{hold: make(chan struct{}), honour: true, entered: make(chan Play, 8)}
		h, hc := histHarness(t, k, 2, func() { done <- struct{}{} })
		dir := t.TempDir()
		var fs []Binding
		for _, r := range []string{"a", "b", "c", "d"} {
			fs = append(fs, histFile(t, dir, r+".flac", r))
		}
		_, s := h.playing(0, "a", "b", "c", "d")
		o := s.first.ID
		h.sample(s, o, 1, fs[0])
		o = h.cross(s, o)
		entered(t, k)
		h.sample(s, o, 1, fs[1])
		o = h.cross(s, o)
		h.sample(s, o, 1, fs[2])
		close(k.hold)
		h.histWait(hc, done, 2)
		h.sample(s, o, 1.5, fs[2])
		o = h.cross(s, o)
		h.sample(s, o, 1, fs[3])
		h.must("stop", h.eng.Stop(bg))
		h.shutdown()
		var got []string
		for _, p := range k.plays() {
			got = append(got, p.Binding.Path)
		}
		if !slices.Equal(got, []string{"a.flac", "b.flac", "d.flac"}) {
			t.Errorf("the plays written are %v, want a, b and d: c, refused while the queue was full, is never admitted", got)
		}
		if n := h.logs.count("notCaptured=1"); n != 1 {
			t.Errorf("%d lines say one play was not captured, want 1: %v", n, h.logs.all())
		}
	})
	t.Run("every verdict", func(t *testing.T) {
		done := make(chan struct{}, 8)
		k := &playSink{verdict: func(n int) error {
			switch n {
			case 1:
				return errors.New("a reply lost on its way")
			case 3:
				return ErrHistoryRefused
			}
			return nil
		}}
		h, hc := histHarness(t, k, 0, func() { done <- struct{}{} })
		h.gapless(1, "a", "b", "c")
		h.histWait(hc, done, 3)
		_, s := h.playing(0, "d")
		h.sample(s, s.first.ID, 2, histFile(t, t.TempDir(), "d.flac", "d"))
		h.must("stop", h.eng.Stop(bg))
		h.shutdown()
		tries, ps := k.tries(), k.plays()
		if len(tries) != 4 || !reflect.DeepEqual(tries[0], tries[1]) || tries[2].Binding.Path != "Album/b.flac" {
			t.Fatalf("the attempts are %+v; want a twice, identical, then b and c", tries)
		}
		if len(ps) != 2 || ps[0].Binding.Path != "Album/a.flac" || ps[1].Binding.Path != "Album/c.flac" {
			t.Errorf("the plays written are %+v; want a and c: b refused, and d heard after the refusal stopped capture", ps)
		}
		if n := h.logs.count("class=refused"); n != 1 {
			t.Errorf("%d lines report the refusal, want 1", n)
		}
	})
	t.Run("a write that panics is tried again", func(t *testing.T) {
		done := make(chan struct{}, 8)
		k := &playSink{verdict: func(n int) error {
			if n == 1 {
				panic(panicValue)
			}
			return nil
		}}
		h, hc := histHarness(t, k, 0, func() { done <- struct{}{} })
		h.gapless(2, "a")
		h.histWait(hc, done, 1)
		h.shutdown()
		if tries, ps := k.tries(), k.plays(); len(tries) != 2 || !reflect.DeepEqual(tries[0], tries[1]) || len(ps) != 1 {
			t.Fatalf("after a write that panicked the attempts are %+v and the plays %+v; want the identical play again, written", tries, ps)
		}
		if n := h.logs.count(panicMessage); n != 1 {
			t.Errorf("%d lines report the panic, want 1", n)
		}
		for _, l := range h.logs.all() {
			if strings.Contains(l, panicValue) || strings.Contains(l, "Album/") {
				t.Errorf("a line carries a value it may not: %s", l)
			}
		}
	})
	t.Run("a write held past the drain is abandoned, and Run returns", func(t *testing.T) {
		k := &playSink{hold: make(chan struct{}), entered: make(chan Play, 8)}
		h, hc := histHarness(t, k, 0, nil)
		var once sync.Once
		release := func() { once.Do(func() { close(k.hold) }) }
		t.Cleanup(release)
		h.gapless(1, "a", "b")
		entered(t, k)
		stop := make(chan struct{})
		t.Cleanup(func() { close(stop) })
		go func() { // the drain's bound passes once the shutdown arms it
			for {
				armed := hc.Armed()
				if hc.Pending() > 0 {
					hc.advanceToNext()
					return
				}
				select {
				case <-armed:
				case <-stop:
					return
				}
			}
		}()
		h.shutdown()
		release()
		h.joined(h.eng) // the held write has returned, and the worker has ended
		if n := len(k.tries()); n != 1 {
			t.Errorf("the worker made %d attempts with one held, want 1", n)
		}
		if n := len(h.eng.hist.ids); n != historyCap-2 {
			t.Errorf("%d event IDs made ahead after both plays ended past the drain, want %d: none refilled", n, historyCap-2)
		}
		if n := h.logs.count("did not drain"); n != 1 {
			t.Errorf("%d lines report the drain's timeout, want 1: %v", n, h.logs.all())
		}
	})
	t.Run("a panic on the owner stops the worker", func(t *testing.T) {
		k := &playSink{hold: make(chan struct{}), honour: true, entered: make(chan Play, 8)}
		h := newHarness(t)
		var armed atomic.Bool
		h.tweak = func(c *Config) {
			c.History, c.HistorySource = k, histSource
			applied := c.seams.applied
			c.seams.applied = func(op string) {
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
		h.gapless(1, "a", "b")
		entered(t, k)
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
		h.joined(h.eng)
		if tries, ps := k.tries(), k.plays(); len(tries) != 1 || len(ps) != 0 {
			t.Errorf("after the owner's panic the attempts are %+v and the plays %+v; want the held one alone, unwritten", tries, ps)
		}
	})
}
