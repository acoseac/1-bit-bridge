package engine

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"
)

// The seek within DSD played native or as DoP (B1275): a session of its own
// that continues the occurrence heard, as a PCM seek's (B674), released as a
// Stop releases a native session, playing or paused (a track change would play
// what the kernel holds, a successor's head included, before the target), its
// target a whole byte; what the released session still reports is none of the
// track's.

// dsd64Minute is a minute of DSD64 played native or as DoP, as the backend
// reports it: its frames are bits, at the one-bit rate.
var dsd64Minute = Details{Frames: 60 * 2822400, RateHz: 2822400, Bits: 1, Channels: 2, Codec: "DSD", Lossless: true}

// dopPlan is a plan of DoP at DSD64.
var dopPlan = NativePlan{Tuple: NativeTuple{Transport: "dop", Format: "S32_LE", BitRate: 2822400}, PolicyID: "dop-64"}

// releases is the fake backend taking native releases (NativeLifecycle), each
// request recorded and handed to the fake's Release.
type releases struct {
	Backend
	mu   sync.Mutex
	reqs []ReleaseRequest
}

func (b *releases) ReleaseNative(ctx context.Context, r ReleaseRequest) error {
	b.mu.Lock()
	b.reqs = append(b.reqs, r)
	b.mu.Unlock()
	return b.Backend.Release(ctx, r.Token.Session)
}

func (b *releases) EscalateNative(ReleaseRequest) {}

// modes is the mode of each native release asked for, in order.
func (b *releases) modes() []ReleaseMode {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []ReleaseMode
	for _, r := range b.reqs {
		out = append(out, r.Mode)
	}
	return out
}

// modesAfter waits until the fake has had n releases, and is modes then: a
// native release is recorded before the fake's.
func (b *releases) modesAfter(h *harness, n int) []ReleaseMode {
	h.t.Helper()
	h.be.waitFor("the releases", func() bool { return h.be.countLocked("release") >= n })
	return b.modes()
}

// nativeHarness is a harness whose backend takes native releases.
func nativeHarness(t *testing.T) (*harness, *releases) {
	h := newHarness(t)
	rel := &releases{}
	h.tweak = func(c *Config) { rel.Backend, c.Backend = c.Backend, rel }
	return h.boot(), rel
}

// nativeHeardAt plays the entry at index i of refs, its content reported as d
// as every session starts, with plan beside it when one is given, heard, its
// hand-off named and frames of it measured, and returns the IDs and the
// session.
func (h *harness) nativeHeardAt(i int, d Details, plan *NativePlan, frames int64, refs ...string) ([]uint32, *fakeSession) {
	h.t.Helper()
	h.be.script(func() { h.be.startDetails = &d })
	ids, s := h.playing(i, refs...)
	if plan != nil {
		m := h.appliedMark()
		s.ev.(NativePlanEvents).NativePlan(s.id, s.first.ID, *plan)
		h.waitApplied("handled native plan", m)
	}
	s.prepared(s.first.ID, 1)
	h.positionAt(s, Position{Occurrence: s.first.ID, Frames: frames, RateHz: d.RateHz})
	return ids, s
}

// positionAt reports p through s and waits until the engine holds it.
func (h *harness) positionAt(s *fakeSession, p Position) {
	h.t.Helper()
	s.ev.Position(s.id, p)
	h.waitSnap("the position measured", func(sn *Snapshot) bool { return sn.Position() == p })
}

// beforeAnswer waits until cond holds for the engine's snapshot and returns
// it, failing the test at once if ch answers first.
func (h *harness) beforeAnswer(what string, ch <-chan error, cond func(*Snapshot) bool) *Snapshot {
	h.t.Helper()
	timer := time.NewTimer(*watchdog)
	defer timer.Stop()
	for {
		changed := h.eng.Changed()
		if sn := h.snap(); cond(sn) {
			return sn
		}
		select {
		case err := <-ch:
			h.t.Fatalf("answered %v before %s", err, what)
		case <-changed:
		case <-timer.C:
			h.t.Fatalf("waited %v for %s", *watchdog, what)
		}
	}
}

// seekUnderWay waits until the seek's release is under way, and fails the test
// at once if the seek answered first.
func (h *harness) seekUnderWay(seek <-chan error) {
	h.t.Helper()
	h.beforeAnswer("the seek's release", seek, func(sn *Snapshot) bool { return sn.State() == Releasing })
}

// keeps fails the test unless sn holds occurrence x as the track heard, with
// before's count of tracks and of details, at the position want.
func keeps(t *testing.T, what string, sn, before *Snapshot, x OccurrenceID, want Position) {
	t.Helper()
	tr, ok := sn.Track()
	if !ok || tr.Occurrence != x || sn.TrackCount() != before.TrackCount() || sn.DetailsCount() != before.DetailsCount() || sn.Position() != want {
		t.Errorf("%s: track %d (heard %v), %d tracks, %d changes of the details, position %+v; want %d, %d, %d, %+v",
			what, tr.Occurrence, ok, sn.TrackCount(), sn.DetailsCount(), sn.Position(), x, before.TrackCount(), before.DetailsCount(), want)
	}
}

// heldRelease holds each release of a session after the first until open.
func heldRelease(h *harness) gate {
	g := newGate()
	h.be.script(func() {
		h.be.onRelease = func(ctx context.Context, s *fakeSession) error {
			if s.id > 1 {
				if err := g.wait(ctx, h.be, false); err != nil {
					return err
				}
			}
			<-s.startDone
			s.ack()
			return nil
		}
	})
	return g
}

// TestANativeSeekPlaysTheTrackHeardFromItsTarget pins a seek in native DSD
// (its Details) and in DoP (its plan beside one-bit Details) while it plays:
// released as a Stop releases it (ReleaseImmediate), then a session started
// from the target, a bit of the one-bit rate, with the mark of what From
// counts, the track, its count and its details kept across the release's
// acknowledgement and the new session's Audible. A seek before the first
// Audible has no track to keep: acknowledged in time, the track counts once
// at the continuation's Audible; acknowledged at the deadline, the play
// answers release_unconfirmed and nothing starts.
func TestANativeSeekPlaysTheTrackHeardFromItsTarget(t *testing.T) {
	const rate = 2822400
	for _, c := range []struct {
		name string
		plan *NativePlan
	}{{"native by its details", nil}, {"DoP by its plan beside one-bit details", &dopPlan}} {
		t.Run(c.name, func(t *testing.T) {
			h, rel := nativeHarness(t)
			_, s := h.nativeHeardAt(0, dsd64Minute, c.plan, 5*rate, "a", "b")
			x, before := s.first.ID, h.snap()
			g := holdReleases(h)
			seek := async(func() error { return h.eng.SeekAbsolute(bg, 30) })
			h.seekUnderWay(seek)
			target := Position{Occurrence: x, Frames: 30 * rate, RateHz: rate}
			keeps(t, "during the seek's release", h.snap(), before, x, target)
			if m := rel.modesAfter(h, 1); !slices.Equal(m, []ReleaseMode{ReleaseImmediate}) {
				t.Errorf("the seek's release asked %v, want a stop's (ReleaseImmediate)", m)
			}
			g.open()
			h.must("seek", h.result("the seek", seek))
			s2 := h.be.nth(2)
			if s2.first.ID != x || s2.from != 30*rate || s2.seek != (SeekMark{Kind: KindDSD, RateHz: rate}) {
				t.Fatalf("the seek started occurrence %d from %d marked %+v; want %d from %d marked DSD at %d", s2.first.ID, s2.from, s2.seek, x, 30*rate, rate)
			}
			keeps(t, "once the release is acknowledged", h.snap(), before, x, target)
			keeps(t, "heard from the target", h.heard(s2, x), before, x, target)
		})
	}
	for _, late := range []bool{false, true} {
		t.Run(map[bool]string{false: "before the first audible, acknowledged in time", true: "before the first audible, acknowledged at the deadline"}[late], func(t *testing.T) {
			h, _ := nativeHarness(t)
			h.be.script(func() { h.be.startDetails = &dsd64Minute })
			ids := h.insert("a")
			h.available()
			h.must("play", h.eng.PlayID(bg, ids[0]))
			x := h.be.nth(1).first.ID
			g := holdReleases(h)
			seek := async(func() error { return h.eng.SeekAbsolute(bg, 30) })
			h.seekUnderWay(seek)
			if late {
				h.clk.Skip(ReleaseTimeout)
			}
			g.open()
			err := h.result("the seek", seek)
			if late {
				h.refused("a seek whose release was acknowledged at its deadline", err, ReasonReleaseUnconfirmed)
				sn := h.waitSnap("stopped", func(sn *Snapshot) bool { return sn.State() == Stopped })
				if _, ok := sn.Track(); ok || sn.TrackCount() != 0 || h.be.starts() != 1 {
					t.Errorf("after a release acknowledged at its deadline: %d tracks, %d sessions; want none heard, none started", sn.TrackCount(), h.be.starts())
				}
				return
			}
			h.must("the seek", err)
			s2 := h.be.nth(2)
			if s2.first.ID != x || s2.from != 30*2822400 {
				t.Fatalf("the seek started %d from %d, want %d from %d", s2.first.ID, s2.from, x, 30*2822400)
			}
			if sn := h.heard(s2, x); sn.TrackCount() != 1 {
				t.Errorf("the continuation heard counts %d tracks, want 1", sn.TrackCount())
			}
		})
	}
}

// TestANativeSeekWhilePausedStaysPausedAtItsTarget pins a seek in native DSD
// while paused: released as a Stop releases it (ReleaseImmediate), the
// transport paused at the target with no session and nothing started, the
// track kept; Play starts the session there, the track still the one.
func TestANativeSeekWhilePausedStaysPausedAtItsTarget(t *testing.T) {
	const rate = 2822400
	h, rel := nativeHarness(t)
	_, s := h.nativeHeardAt(0, dsd64Minute, nil, 5*rate, "a")
	x, before := s.first.ID, h.snap()
	h.must("pause", h.eng.Pause(bg))
	h.must("a seek while paused", h.eng.SeekAbsolute(bg, 20))
	sn := h.snap()
	if sn.State() != Paused || h.be.starts() != 1 || !s.isAcked() || !slices.Equal(rel.modes(), []ReleaseMode{ReleaseImmediate}) {
		t.Fatalf("after a seek while paused: %s, %d sessions (released %v), releases %v; want paused with none, an immediate release", sn.State(), h.be.starts(), s.isAcked(), rel.modes())
	}
	keeps(t, "paused at the target", sn, before, x, Position{Occurrence: x, Frames: 20 * rate, RateHz: rate})
	h.must("play", h.eng.Play(bg))
	s2 := h.be.nth(2)
	if s2.first.ID != x || s2.from != 20*rate || s2.seek != (SeekMark{Kind: KindDSD, RateHz: rate}) {
		t.Fatalf("Play at the target started %d from %d marked %+v", s2.first.ID, s2.from, s2.seek)
	}
	keeps(t, "heard from the target", h.heard(s2, x), before, x, Position{Occurrence: x, Frames: 20 * rate, RateHz: rate})
}

// TestARetiringSessionsReportsAreNotTheSeeksTrack pins the native release a
// seek began as no source of the track's: after a backward seek, what the
// retiring session reports before its acknowledgement (a position of the
// occurrence sought above the target, its cutoff, an audible of it, and a
// buffered successor's details, audible and position) leaves the track, its
// count and the target as they were, through the new session's Audible; the
// same reports after the release's deadline, and after a Stop, make no track
// and no count before the late acknowledgement. A retiring fault is recorded:
// a seek that plays answers fault, one while paused nil, and nothing starts.
func TestARetiringSessionsReportsAreNotTheSeeksTrack(t *testing.T) {
	const rate = 2822400
	setup := func(t *testing.T) (*harness, *fakeSession, Occurrence, gate) {
		h, _ := nativeHarness(t)
		_, s := h.nativeHeardAt(0, dsd64Minute, nil, 40*rate, "a", "b")
		next := s.successor(s.first.ID)
		s.submitted(next.ID)
		return h, s, *next, holdReleases(h)
	}
	// report sends the reports, each to the engine's note of it, and checks
	// the snapshot after it.
	report := func(t *testing.T, h *harness, s *fakeSession, y OccurrenceID, check func(what string)) {
		x := s.first.ID
		m := h.appliedMark()
		s.ev.Position(s.id, Position{Occurrence: x, Frames: 45 * rate, RateHz: rate})
		h.waitApplied("handled position", m)
		check("a position above the target before the cutoff")
		token := ReleaseToken{Session: s.id, Generation: 1, Cutoff: 4096}
		ev := s.ev.(NativeReleaseEvents)
		for _, n := range []NativeEvent{
			{Kind: "cutoff", Prefixes: []NativePrefix{{Occurrence: x, End: 2048}, {Occurrence: y, Start: 2048, End: 4096}}},
			{Kind: "audible", Occurrence: x},
			{Kind: "position", Position: Position{Occurrence: x, Frames: 41 * rate, RateHz: rate}},
			{Kind: "details", Occurrence: y, Details: dsd64Minute},
			{Kind: "audible", Occurrence: y},
			{Kind: "position", Position: Position{Occurrence: y, Frames: 1024, RateHz: rate}},
		} {
			m := h.appliedMark()
			ev.Retiring(token, n)
			h.waitApplied("handled retiring", m)
			check("a retiring " + n.Kind)
		}
	}
	t.Run("before the acknowledgement", func(t *testing.T) {
		h, s, next, g := setup(t)
		x, before := s.first.ID, h.snap()
		seek := async(func() error { return h.eng.SeekAbsolute(bg, 10) })
		h.seekUnderWay(seek)
		target := Position{Occurrence: x, Frames: 10 * rate, RateHz: rate}
		report(t, h, s, next.ID, func(what string) { keeps(t, what, h.snap(), before, x, target) })
		g.open()
		h.must("the seek", h.result("the seek", seek))
		keeps(t, "the new session heard", h.heard(h.be.nth(2), x), before, x, target)
	})
	for _, how := range []string{"after the deadline", "after a stop"} {
		t.Run(how, func(t *testing.T) {
			h, s, next, g := setup(t)
			count := h.snap().TrackCount()
			seek := async(func() error { return h.eng.SeekAbsolute(bg, 10) })
			h.seekUnderWay(seek)
			stop, want := (<-chan error)(nil), ReasonReleaseUnconfirmed
			if how == "after the deadline" {
				h.clk.Advance(ReleaseTimeout)
			} else {
				stop, want = async(func() error { return h.eng.Stop(bg) }), ReasonSuperseded
			}
			h.waitSnap("the track no longer heard", func(sn *Snapshot) bool { _, ok := sn.Track(); return !ok })
			report(t, h, s, next.ID, func(what string) {
				if sn := h.snap(); func() bool { _, ok := sn.Track(); return ok }() || sn.TrackCount() != count {
					t.Errorf("%s %s made a track or counted one: %d tracks, want %d and none heard", what, how, sn.TrackCount(), count)
				}
			})
			g.open()
			h.refused("the seek", h.result("the seek", seek), want)
			if stop != nil {
				h.must("the stop", h.result("the stop", stop))
			}
			if sn := h.waitSnap("stopped", func(sn *Snapshot) bool { return sn.State() == Stopped }); sn.TrackCount() != count || h.be.starts() != 1 {
				t.Errorf("after the late acknowledgement: %d tracks, %d sessions; want %d, 1", sn.TrackCount(), h.be.starts(), count)
			}
		})
	}
	for _, paused := range []bool{false, true} {
		t.Run(map[bool]string{false: "a retiring fault while the seek plays", true: "a retiring fault while the seek is paused"}[paused], func(t *testing.T) {
			h, s, _, g := setup(t)
			if paused {
				h.must("pause", h.eng.Pause(bg))
			}
			seek := async(func() error { return h.eng.SeekAbsolute(bg, 10) })
			h.seekUnderWay(seek)
			m := h.appliedMark()
			s.fault(Fault{Reason: ReasonXrun, Occurrence: s.first.ID})
			h.waitApplied("handled fault", m)
			g.open()
			err := h.result("the seek", seek)
			sn := h.waitSnap("stopped", func(sn *Snapshot) bool { return sn.State() == Stopped })
			if paused {
				h.must("a paused seek's answer to a retiring fault", err)
			} else {
				h.refused("a playing seek's answer to a retiring fault", err, ReasonFault)
			}
			if f := sn.Faults(); len(f) != 1 || f[0].Reason != ReasonXrun || h.be.starts() != 1 {
				t.Errorf("a retiring fault: faults %+v, %d sessions; want it recorded and nothing started", f, h.be.starts())
			}
		})
	}
}

// TestASeekBetweenASuccessorsTransportAndItsAudible pins the seek's evidence
// as the occurrence's own, never the session's transport: once a native
// successor's transport is installed (CurrentOccurrence) and before it is
// heard, a seek in a converted track heard is seek_unsupported, making no
// call, and one in a PCM track heard seeks, released at once (ReleaseImmediate),
// the PCM continued from the target; and a PCM track whose own transport was
// installed seeks too.
func TestASeekBetweenASuccessorsTransportAndItsAudible(t *testing.T) {
	converted := Details{Frames: 60 * 176400, RateHz: 176400, Bits: 24, Channels: 2, Codec: "DSD"}
	for _, c := range []struct {
		name      string
		d         Details
		successor bool // the transport installed is the successor's native one, else the track's own PCM one
		refused   bool
	}{{"a converted track heard", converted, true, true}, {"a PCM track heard", pcmMinute, true, false}, {"a PCM track on its own transport", pcmMinute, false, false}} {
		t.Run(c.name, func(t *testing.T) {
			h, rel := nativeHarness(t)
			_, s := h.nativeHeardAt(0, c.d, nil, 5*int64(c.d.RateHz), "a", "b")
			x, before := s.first.ID, h.snap()
			holder, plan := x, (*NativePlan)(nil)
			if c.successor {
				holder, plan = s.successor(x).ID, &dopPlan
			}
			m := h.appliedMark()
			s.ev.(CurrentOccurrenceEvents).CurrentOccurrence(s.id, holder, plan)
			h.waitApplied("handled current occurrence", m)
			mark := h.be.mark()
			err := h.eng.SeekAbsolute(bg, 30)
			if c.refused {
				h.refused("a seek in converted DSD", err, ReasonSeekUnsupported)
				unchanged(t, "a seek in converted DSD", before, h.snap())
				if calls := h.transportCalls(mark); len(calls) != 0 {
					t.Errorf("a refused seek made the calls %v", calls)
				}
				return
			}
			h.must("a seek in PCM", err)
			s2 := h.be.nth(2)
			if s2.first.ID != x || s2.from != 30*44100 || s2.seek != (SeekMark{Kind: KindPCM, RateHz: 44100}) {
				t.Fatalf("the seek started %d from %d marked %+v; want %d from %d, PCM at 44100", s2.first.ID, s2.from, s2.seek, x, 30*44100)
			}
			want := []ReleaseMode(nil)
			if c.successor {
				want = []ReleaseMode{ReleaseImmediate}
			}
			if m := rel.modes(); !slices.Equal(m, want) {
				t.Errorf("the seek's release asked %v, want %v", m, want)
			}
			keeps(t, "the PCM heard from the target", h.heard(s2, x), before, x, Position{Occurrence: x, Frames: 30 * 44100, RateHz: 44100})
		})
	}
}

// TestARelativeNativeSeekLandsOnAWholeByte pins a native target as a whole
// byte, what the demuxer positions, on 797 bits at one bit a second: a
// relative seek from a measured position that is no multiple of 8, a
// retarget during its release and one while paused at the target each round
// down; a target of 797, the exact end, is refused before any rounding, and
// 796 lands on 792. The case runs as the scheduler leaves the owner, and held
// (holdNote, as B1209's): the owner waits at the refused seek's note, which
// follows its reply, and at the 796 seek's admission, the latest a scheduler
// could leave either.
func TestARelativeNativeSeekLandsOnAWholeByte(t *testing.T) {
	t.Run("ordinary", func(t *testing.T) { wholeByteSeek(t, false) })
	t.Run("held", func(t *testing.T) { wholeByteSeek(t, true) })
}

// wholeByteSeek is TestARelativeNativeSeekLandsOnAWholeByte's case, the owner
// held at the refused seek's note and the 796 seek's admission when held is set.
func wholeByteSeek(t *testing.T, held bool) {
	d797 := Details{Frames: 797, RateHz: 1, Bits: 1, Channels: 2, Codec: "DSD", Lossless: true}
	h, _ := nativeHarness(t)
	_, s := h.nativeHeardAt(0, d797, nil, 13, "a")
	x := s.first.ID
	at := func(what string, want int64) {
		t.Helper()
		if p := h.snap().Position(); p != (Position{Occurrence: x, Frames: want, RateHz: 1}) {
			t.Errorf("%s: the position reads %+v, want %d", what, p, want)
		}
	}
	g := holdReleases(h)
	applied := h.appliedMark()
	first := async(func() error { return h.eng.SeekRelative(bg, 5) })
	h.seekUnderWay(first)
	at("13 bits measured, +5", 16)
	second := async(func() error { return h.eng.SeekRelative(bg, 7) })
	h.waitAppliedTimes("seek relative", applied, 2)
	at("a retarget during the release, +7", 16)
	// One mark before the refused seek, both absolute seeks' notes counted
	// from it: the refused seek's note follows its reply, so a mark taken
	// after the reply could come before that note (B709, B834).
	early := h.appliedMark()
	var hd *noteHold
	if held {
		h.holdNote("seek absolute")
	}
	before := h.snap()
	h.refused("a seek to the exact end", h.eng.SeekAbsolute(bg, 797), ReasonSeekOutOfRange)
	unchanged(t, "a seek to the exact end", before, h.snap())
	if held {
		h.waitAppliedTimes("seek absolute", early, 1)
		hd = h.holdNote("admitted seek absolute")
	}
	third := async(func() error { return h.eng.SeekAbsolute(bg, 796) })
	h.waitAppliedTimes("seek absolute", early, 2)
	at("796, a whole byte down", 792)
	if held {
		h.letGo(hd)
		h.waitAppliedTimes("seek absolute", early, 2)
	}
	g.open()
	for _, ch := range []<-chan error{first, second, third} {
		h.must("a seek", h.result("a seek", ch))
	}
	if s2 := h.be.nth(2); s2.first.ID != x || s2.from != 792 {
		t.Fatalf("the seeks started %d from %d, want %d from 792", s2.first.ID, s2.from, x)
	}
	h.must("pause", h.eng.Pause(bg))
	h.must("a seek back while paused", h.eng.SeekAbsolute(bg, 790))
	h.must("a seek +3 while paused at the target", h.eng.SeekRelative(bg, 3))
	at("paused at 784, +3", 784)
	h.must("play", h.eng.Play(bg))
	if s3 := h.be.nth(3); s3.first.ID != x || s3.from != 784 {
		t.Fatalf("Play at the target started %d from %d, want %d from 784", s3.first.ID, s3.from, x)
	}
}

// TestASoughtNativeSessionsRetiringPositionCountsFromItsTarget pins a native
// session started for a seek and released by a Next, no seek pending: its
// retiring audible reads the occurrence's start, the target, and a retiring
// position counts from it, within the target plus the prefix its cutoff
// accepted, past which it is not taken.
func TestASoughtNativeSessionsRetiringPositionCountsFromItsTarget(t *testing.T) {
	const rate = 2822400
	h, rel := nativeHarness(t)
	_, s := h.nativeHeardAt(0, dsd64Minute, nil, 5*rate, "a", "b")
	x := s.first.ID
	h.must("seek", h.eng.SeekAbsolute(bg, 30))
	s2 := h.be.nth(2)
	h.heard(s2, x)
	g := heldRelease(h)
	next := async(func() error { return h.eng.Next(bg) })
	h.waitSnap("the next's release", func(sn *Snapshot) bool { return sn.State() == Releasing })
	if m := rel.modesAfter(h, 2); !slices.Equal(m, []ReleaseMode{ReleaseImmediate, ReleaseTrackChange}) {
		t.Fatalf("the releases asked %v, want the seek's immediate release, then the next's track change", m)
	}
	from := int64(30 * rate)
	token := ReleaseToken{Session: s2.id, Generation: 1, Cutoff: 1000}
	ev := s2.ev.(NativeReleaseEvents)
	for _, c := range []struct {
		n    NativeEvent
		want int64
	}{
		{NativeEvent{Kind: "cutoff", Prefixes: []NativePrefix{{Occurrence: x, End: 1000}}}, from},
		{NativeEvent{Kind: "audible", Occurrence: x}, from},
		{NativeEvent{Kind: "position", Position: Position{Occurrence: x, Frames: from + 500, RateHz: rate}}, from + 500},
		{NativeEvent{Kind: "position", Position: Position{Occurrence: x, Frames: from + 1500, RateHz: rate}}, from + 500},
	} {
		m := h.appliedMark()
		ev.Retiring(token, c.n)
		h.waitApplied("handled retiring", m)
		if p := h.snap().Position(); p.Occurrence != x || p.Frames != c.want {
			t.Errorf("after a retiring %s: the position reads %+v, want %d of %d", c.n.Kind, p, c.want, x)
		}
	}
	g.open()
	h.must("next", h.result("next", next))
}

// TestANativeSeeksUnconfirmedReleaseSaysSo pins what a seek in native DSD
// answers when its release is not confirmed, beside a Next's answer to the
// same failure (each pinned first, unchanged): by the deadline, and by an
// ErrReleaseUnconfirmed no fault came before, a Next answers fault and the
// seek release_unconfirmed, as a PCM seek does, the track no longer heard;
// after a failed cleanup's fault, both answer fault. Nothing starts.
func TestANativeSeeksUnconfirmedReleaseSaysSo(t *testing.T) {
	for _, failure := range []string{"the deadline", "an unconfirmed release", "a failed cleanup's fault first"} {
		for _, cmd := range []string{"next", "seek"} {
			t.Run(failure+"/"+cmd, func(t *testing.T) {
				h, _ := nativeHarness(t)
				h.nativeHeardAt(0, dsd64Minute, nil, 5*2822400, "a", "b")
				g := newGate()
				h.be.script(func() {
					h.be.onRelease = func(ctx context.Context, fs *fakeSession) error {
						switch failure {
						case "the deadline":
							_ = g.wait(ctx, h.be, false)
							return ctx.Err()
						case "a failed cleanup's fault first":
							fs.ev.Fault(fs.id, Fault{Reason: ReasonReleaseUnconfirmed, Occurrence: fs.first.ID})
						}
						return ErrReleaseUnconfirmed
					}
				})
				t.Cleanup(g.open)
				answer := async(func() error {
					if cmd == "next" {
						return h.eng.Next(bg)
					}
					return h.eng.SeekAbsolute(bg, 30)
				})
				if failure == "the deadline" {
					h.be.waitFor("the release", func() bool { return h.be.countLocked("release") == 1 })
					h.clk.Advance(ReleaseTimeout)
				}
				want := ReasonFault
				if cmd == "seek" && failure != "a failed cleanup's fault first" {
					want = ReasonReleaseUnconfirmed
				}
				h.refused(cmd+" whose release is not confirmed", h.result(cmd, answer), want)
				sn := h.waitSnap("stopped", func(sn *Snapshot) bool { return sn.State() == Stopped })
				if _, heard := sn.Track(); heard || h.be.starts() != 1 {
					t.Errorf("after %s's failed release: heard %v, %d sessions; want nothing heard or started", cmd, heard, h.be.starts())
				}
			})
		}
	}
}

// TestANativeSeeksFailedStartIsABackendFaultWithNoSkip pins a seek in native
// DSD whose session at the target fails to start, with an error or an
// *Unplayable: the session is native by the Details the seek gave it, so the
// failure is a fault of ReasonBackend on the occurrence sought, never a skip,
// nothing else starts, and the track is no longer heard once that session's
// own release is acknowledged, not before.
func TestANativeSeeksFailedStartIsABackendFaultWithNoSkip(t *testing.T) {
	for _, fail := range []error{errors.New("the device is held"), &Unplayable{Reason: ReasonMissing, Detail: "the file is gone"}} {
		t.Run(fail.Error(), func(t *testing.T) {
			h, _ := nativeHarness(t)
			_, s := h.nativeHeardAt(0, dsd64Minute, nil, 5*2822400, "a", "b")
			x := s.first.ID
			h.be.script(func() { h.be.onStart = func(context.Context, *fakeSession) error { return fail } })
			g := heldRelease(h)
			seek := async(func() error { return h.eng.SeekAbsolute(bg, 30) })
			sn := h.beforeAnswer("the fault", seek, func(sn *Snapshot) bool { return len(sn.Faults()) == 1 })
			if f := sn.Faults()[0]; f.Reason != ReasonBackend || f.Occurrence != x || len(sn.Skips()) != 0 {
				t.Errorf("a failed start at the target: fault %+v, skips %+v; want ReasonBackend on %d and no skip", f, sn.Skips(), x)
			}
			if tr, ok := sn.Track(); !ok || tr.Occurrence != x {
				t.Errorf("before its session's release is acknowledged the track is %+v (%v), want %d", tr, ok, x)
			}
			g.open()
			h.refused("the seek", h.result("the seek", seek), ReasonFault)
			sn = h.waitSnap("stopped", func(sn *Snapshot) bool { return sn.State() == Stopped })
			if _, ok := sn.Track(); ok || h.be.starts() != 2 || len(sn.Skips()) != 0 {
				t.Errorf("after the release: heard %v, %d sessions, skips %+v; want none heard, 2, none", ok, h.be.starts(), sn.Skips())
			}
		})
	}
}

// TestASeeksKindConditionIsNoGeneration pins IfKind (B1275): a condition on
// the kind of content a seek takes, which condsHold does not take for a
// generation: a seek in PCM under IfKind(KindPCM) seeks, beside a current
// generation too, one under a generation of another step is a conflict, and
// one in native DSD is seek_unsupported, making no call. KindOf names each
// kind by its Details, and TimeSeek takes all but DSD converted to PCM.
func TestASeeksKindConditionIsNoGeneration(t *testing.T) {
	for d, k := range map[Details]ContentKind{pcmMinute: KindPCM, dsd64Minute: KindDSD, {Codec: "DSD", Bits: 24}: KindConvertedDSD, {Codec: "FLAC", Bits: 1}: KindPCM} {
		if KindOf(d) != k || TimeSeek(k) != (k != KindConvertedDSD) {
			t.Errorf("%+v: kind %d (TimeSeek %v), want %d", d, KindOf(d), TimeSeek(KindOf(d)), k)
		}
	}
	h := startHarness(t)
	h.heardAt(0, pcmMinute, 5*44100, "a")
	h.must("a seek under the PCM kind", h.eng.SeekAbsolute(bg, 10, IfKind(KindPCM)))
	h.must("a seek under the PCM kind and the generation", h.eng.SeekAbsolute(bg, 20, IfGeneration(h.snap().Generation()), IfKind(KindPCM)))
	h.refused("a seek under a past generation", h.eng.SeekAbsolute(bg, 30, IfGeneration(Generation{}), IfKind(KindPCM)), ReasonConflict)
	n, _ := nativeHarness(t)
	n.nativeHeardAt(0, dsd64Minute, nil, 5*2822400, "a")
	before, mark := n.snap(), n.be.mark()
	n.refused("a native seek under the PCM kind", n.eng.SeekAbsolute(bg, 10, IfKind(KindPCM)), ReasonSeekUnsupported)
	unchanged(t, "a native seek under the PCM kind", before, n.snap())
	if calls := n.be.callsSince(mark); len(calls) != 0 {
		t.Errorf("a refused seek made the calls %v", calls)
	}
}
