package engine

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// TestResumeContinuesOrReopens pins what the engine records of a resume:
// the backend's answer, continued while it held the device and reopened
// after the pause released it.
func TestResumeContinuesOrReopens(t *testing.T) {
	h := startHarness(t)
	_, s := h.playing(0, "a")
	if got := s.opts.PauseRelease; got != DefaultPauseRelease {
		t.Fatalf("the session's pause release is %v, want the configured %v", got, DefaultPauseRelease)
	}
	h.must("pause", h.eng.Pause(bg))
	h.must("resume", h.eng.Play(bg))
	if how, why := h.snap().LastResume(); how != ResumeContinued || why != "" {
		t.Fatalf("resumed %s %q, want continued", how, why)
	}
	h.must("pause", h.eng.Pause(bg))
	s.deviceReleased()
	h.waitSnap("the device released", func(sn *Snapshot) bool { return sn.DeviceReleased() })
	h.must("resume", h.eng.Play(bg))
	sn := h.snap()
	if how, _ := sn.LastResume(); how != ResumeReopened || sn.State() != Playing || sn.DeviceReleased() {
		t.Fatalf("resumed %s into %s, device released %v; want reopened, playing, held", how, sn.State(), sn.DeviceReleased())
	}
}

// TestARefusedReopenStaysPausedWithTheReason pins a resume the backend
// refuses: the transport stays paused and says why.
func TestARefusedReopenStaysPausedWithTheReason(t *testing.T) {
	h := startHarness(t)
	h.playing(0, "a")
	h.must("pause", h.eng.Pause(bg))
	busy := errors.New("the device is busy: mpd holds it")
	h.be.script(func() {
		h.be.onResume = func(context.Context, *fakeSession) (ResumeResult, error) { return 0, busy }
	})
	err := h.eng.Play(bg)
	if !errors.Is(err, busy) || ReasonOf(err) != ReasonBackend {
		t.Fatalf("resume answered %v, want the backend's refusal", err)
	}
	sn := h.snap()
	if _, why := sn.LastResume(); sn.State() != Paused || why == "" {
		t.Fatalf("after the refusal %s, reason %q; want paused with the reason", sn.State(), why)
	}
	if h.be.count("release") != 0 {
		t.Fatal("a refused resume released the session")
	}
}

// TestAPausesReleaseThatNeverComesIsUnconfirmed pins the paused session's
// own release under the confirmed-release rule: past PauseRelease plus
// ReleaseTimeout without the report, nothing opens the device, and the
// late report clears it.
func TestAPausesReleaseThatNeverComesIsUnconfirmed(t *testing.T) {
	h := startHarness(t)
	h.playing(0, "a")
	// The session's Prepare (nothing follows a) answers at once; the clock
	// moves past its deadline only once the owner has taken that answer.
	h.waitApplied("handled call prepare", 0)
	h.must("pause", h.eng.Pause(bg))
	h.clk.Advance(DefaultPauseRelease + ReleaseTimeout)
	sn := h.waitSnap("the pause's release overdue", func(sn *Snapshot) bool { _, ok := sn.ReleaseUnconfirmed(); return ok })
	if info, _ := sn.ReleaseUnconfirmed(); !info.Paused || sn.State() != Paused {
		t.Fatalf("unconfirmed %+v in %s", info, sn.State())
	}
	h.refused("resume while the pause's release is unconfirmed", h.eng.Play(bg), ReasonReleaseUnconfirmed)
	h.be.nth(1).deviceReleased()
	h.waitSnap("the late report", func(sn *Snapshot) bool { _, ok := sn.ReleaseUnconfirmed(); return !ok })
	h.must("resume", h.eng.Play(bg))
	if how, _ := h.snap().LastResume(); how != ResumeReopened {
		t.Fatalf("resumed %s, want reopened", how)
	}
}

// TestDeviceReleasedBeforePauseReply pins a paused session's release of the
// device reported while its Pause call has yet to answer (B782): it is that
// call's, committed with its successful reply, the pause confirmed released
// and no deadline owed for it. A Pause that fails carries it to nothing, so
// the next Pause owes its own release, and another session's release
// confirms nothing of this one's. A release that names its Pause
// (ReleaseOriginEvents) is that Pause's alone: an earlier Pause's, taken
// while the next Pause's reply is held or once it has committed, confirms
// neither, the next one owing its own; a failed Resume keeps the origin of
// the pause it leaves in place; and a Pause call past its deadline releases
// its session, whose late releases, named or not, move neither that
// release's fence nor the session after it.
func TestDeviceReleasedBeforePauseReply(t *testing.T) {
	for _, c := range []struct {
		name               string
		fails, other, kept bool
	}{
		{"its own release before a successful reply", false, false, true},
		{"a failed Pause carries nothing to the next", true, false, false},
		{"another session's release", false, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := startHarness(t)
			_, s := h.playing(0, "a")
			h.waitApplied("handled call prepare", 0)
			held := newGate()
			h.be.script(func() {
				h.be.onPause = func(ctx context.Context, _ *fakeSession) error {
					if err := held.wait(ctx, h.be, false); err != nil || !c.fails {
						return err
					}
					return errors.New("the backend could not pause")
				}
			})
			pause := async(func() error { return h.eng.Pause(bg) })
			h.be.waitFor("the pause", func() bool { return h.be.countLocked("pause") == 1 })
			m := h.appliedMark()
			if c.other {
				s.ev.DeviceReleased(s.id + 1)
			} else {
				s.deviceReleased()
			}
			h.waitApplied("handled device released", m)
			held.open()
			err := h.result("pause", pause)
			if c.fails {
				if err == nil {
					t.Fatal("the failed Pause answered success")
				}
				h.be.script(func() { h.be.onPause = nil })
				h.must("the next pause", h.eng.Pause(bg))
			} else {
				h.must("pause", err)
			}
			if sn := h.snap(); sn.State() != Paused || sn.DeviceReleased() != c.kept {
				t.Errorf("at the reply: %s, device released %v; want paused, released %v", sn.State(), sn.DeviceReleased(), c.kept)
			}
			h.clk.Advance(DefaultPauseRelease + ReleaseTimeout)
			m = h.appliedMark()
			s.ev.Position(s.id, Position{})
			h.waitApplied("handled position", m)
			sn := h.snap()
			if _, overdue := sn.ReleaseUnconfirmed(); overdue == c.kept || sn.DeviceReleased() != c.kept {
				t.Errorf("past PauseRelease and ReleaseTimeout: release unconfirmed %v, device released %v; want unconfirmed %v", overdue, sn.DeviceReleased(), !c.kept)
			}
		})
	}
	for _, pending := range []bool{true, false} {
		name := "an earlier pause's release after the next pause"
		if pending {
			name = "an earlier pause's release during the next pause's reply"
		}
		t.Run(name, func(t *testing.T) {
			h := startHarness(t)
			_, s := h.playing(0, "a")
			h.waitApplied("handled call prepare", 0)
			var origins [2]atomic.Uint64
			var pauses atomic.Int32
			held, stored := newGate(), make(chan struct{})
			h.be.script(func() {
				h.be.onPause = func(ctx context.Context, _ *fakeSession) error {
					n := pauses.Add(1)
					if n <= 2 {
						origins[n-1].Store(PauseOrigin(ctx))
					}
					if n == 2 {
						close(stored)
					}
					if n == 2 && pending {
						return held.wait(ctx, h.be, false)
					}
					return nil
				}
			})
			h.must("the first pause", h.eng.Pause(bg))
			h.must("the play", h.eng.Play(bg))
			var second <-chan error
			if pending {
				second = async(func() error { return h.eng.Pause(bg) })
			} else {
				h.must("the second pause", h.eng.Pause(bg))
			}
			// The second Pause's origin is read once its hook has stored it,
			// and both are owed before any release is delivered (B1174).
			select {
			case <-stored:
			case <-time.After(*watchdog):
				t.Fatal("the second pause's hook stored no origin")
			}
			first, next := origins[0].Load(), origins[1].Load()
			if first == 0 || next == 0 || first == next {
				t.Fatalf("pause origins %d then %d; want two, distinct and nonzero, before any release", first, next)
			}
			m := h.appliedMark()
			s.ev.(ReleaseOriginEvents).DeviceReleasedFrom(s.id, first, s.first.ID)
			h.waitApplied("handled device released", m)
			if pending {
				held.open()
				h.must("the second pause", h.result("the second pause", second))
			}
			if sn := h.snap(); first == 0 || next == first || sn.State() != Paused || sn.DeviceReleased() {
				t.Fatalf("pause origins %d then %d; the second pause after the first one's release: %s, device released %v; want two origins, paused, unreleased", first, next, sn.State(), sn.DeviceReleased())
			}
			h.clk.Advance(DefaultPauseRelease + ReleaseTimeout)
			m = h.appliedMark()
			s.ev.Position(s.id, Position{})
			h.waitApplied("handled position", m)
			if _, overdue := h.snap().ReleaseUnconfirmed(); !overdue {
				t.Fatal("past the second pause's deadline, its release is not unconfirmed")
			}
			h.refused("a play while the second pause's release is unconfirmed", h.eng.Play(bg), ReasonReleaseUnconfirmed)
			m = h.appliedMark()
			s.ev.(ReleaseOriginEvents).DeviceReleasedFrom(s.id, next, s.first.ID)
			h.waitApplied("handled device released", m)
			if sn := h.snap(); !sn.DeviceReleased() {
				t.Fatalf("the second pause's own release, late: %s, device released false", sn.State())
			} else if _, overdue := sn.ReleaseUnconfirmed(); overdue {
				t.Fatal("the second pause's own release left it unconfirmed")
			}
		})
	}
	// B1174: a release confirmed before the installation of the occurrence
	// whose sink it names stands through it, its source carried through its
	// Pause's pending answer; one of no sink, or of another, does not.
	for _, c := range []struct {
		name          string
		pending, kept bool
	}{{"its sink's", false, true}, {"its sink's, during the reply", true, true}, {"no sink's", false, false}, {"another sink's", false, false}} {
		t.Run("a release of "+c.name+" before its installation", func(t *testing.T) {
			h := startHarness(t)
			_, s := h.playing(0, "a")
			h.waitApplied("handled call prepare", 0)
			src, held := map[string]OccurrenceID{"another sink's": s.first.ID + 1}[c.name], newGate()
			if c.kept {
				src = s.first.ID
			}
			h.be.script(func() {
				h.be.onPause = func(ctx context.Context, _ *fakeSession) error { return held.wait(ctx, h.be, false) }
			})
			pause := async(func() error { return h.eng.Pause(bg) })
			if !c.pending {
				held.open()
				h.must("pause", h.result("pause", pause))
			}
			h.be.waitFor("the pause", func() bool { return h.be.countLocked("pause") == 1 })
			m := h.appliedMark()
			s.ev.(ReleaseOriginEvents).DeviceReleasedFrom(s.id, 0, src)
			h.waitApplied("handled device released", m)
			if c.pending {
				held.open()
				h.must("pause", h.result("pause", pause))
			}
			m = h.appliedMark()
			s.ev.(CurrentOccurrenceEvents).CurrentOccurrence(s.id, s.first.ID, &NativePlan{})
			h.waitApplied("handled current occurrence", m)
			h.clk.Advance(DefaultPauseRelease + ReleaseTimeout)
			m = h.appliedMark()
			s.ev.Position(s.id, Position{})
			h.waitApplied("handled position", m)
			sn := h.snap()
			if _, overdue := sn.ReleaseUnconfirmed(); sn.State() != Paused || sn.DeviceReleased() != c.kept || overdue == c.kept {
				t.Fatalf("installed after the release, past its deadline: %s, device released %v, unconfirmed %v; want paused, released %v", sn.State(), sn.DeviceReleased(), overdue, c.kept)
			}
		})
	}
	// B1174: a native successor b installed while a Pause's answer is pending
	// holds the device: a release of a's sink or of none, reported before b's
	// installation or after it, during the answer or once paused, confirms
	// nothing of b's; b's own release before its installation stands.
	for _, c := range []struct {
		name          string
		src           int // the release's source: 0 none, 1 a, 2 b
		late, pending bool
	}{{"install_during_pause_reply/other_source", 1, false, true}, {"install_during_pause_reply/zero_source", 0, false, true},
		{"install_during_pause_reply/own_source", 2, false, true}, {"late_A/pending", 1, true, true}, {"late_A/paused", 1, true, false}} {
		t.Run(c.name, func(t *testing.T) {
			h := startHarness(t)
			_, s := h.playing(0, "a", "b")
			b := s.prepared(s.first.ID, 1).ID
			h.waitApplied("handled call prepare", 0)
			var origin atomic.Uint64
			held, stored := newGate(), make(chan struct{})
			h.be.script(func() {
				h.be.onPause = func(ctx context.Context, _ *fakeSession) error {
					origin.Store(PauseOrigin(ctx))
					close(stored)
					return held.wait(ctx, h.be, false)
				}
			})
			send := func(op string, f func()) { m := h.appliedMark(); f(); h.waitApplied(op, m) }
			install := func(o OccurrenceID, p *NativePlan) func() {
				return func() {
					send("handled current occurrence", func() { s.ev.(CurrentOccurrenceEvents).CurrentOccurrence(s.id, o, p) })
				}
			}
			release := func() {
				send("handled device released", func() {
					s.ev.(ReleaseOriginEvents).DeviceReleasedFrom(s.id, origin.Load(), []OccurrenceID{0, s.first.ID, b}[c.src])
				})
			}
			install(s.first.ID, nil)()
			pause := async(func() error { return h.eng.Pause(bg) })
			select {
			case <-stored:
			case <-time.After(*watchdog):
				t.Fatal("the pause's hook stored no origin")
			}
			first, second := release, install(b, &NativePlan{})
			if c.late {
				first, second = second, first
			}
			if first(); c.pending {
				second()
			}
			held.open()
			h.must("pause", h.result("pause", pause))
			if !c.pending {
				second()
			}
			h.clk.Advance(30*time.Second + ReleaseTimeout)
			send("handled position", func() { s.ev.Position(s.id, Position{}) })
			sn, kept, red := h.snap(), c.src == 2, "Pause reply credited an earlier release to the installed sink"
			if kept {
				red = "installation lost its own sink's early release"
			} else if c.late {
				red = "late A release confirmed B"
			}
			if _, overdue := sn.ReleaseUnconfirmed(); origin.Load() == 0 || sn.State() != Paused || sn.DeviceReleased() != kept || overdue == kept {
				t.Fatalf("%s: origin %d, %s, released %v, unconfirmed %v past 32 s; want paused, released %v", red, origin.Load(), sn.State(), sn.DeviceReleased(), overdue, kept)
			}
		})
	}
	t.Run("a failed resume keeps its pause's origin", func(t *testing.T) {
		h := startHarness(t)
		_, s := h.playing(0, "a")
		h.waitApplied("handled call prepare", 0)
		var origin atomic.Uint64
		h.be.script(func() {
			h.be.onPause = func(ctx context.Context, _ *fakeSession) error { origin.Store(PauseOrigin(ctx)); return nil }
			h.be.onResume = func(context.Context, *fakeSession) (ResumeResult, error) {
				return 0, errors.New("the device is busy")
			}
		})
		h.must("pause", h.eng.Pause(bg))
		if err := h.eng.Play(bg); err == nil {
			t.Fatal("the resume the backend refused answered success")
		}
		m := h.appliedMark()
		s.ev.(ReleaseOriginEvents).DeviceReleasedFrom(s.id, origin.Load(), s.first.ID)
		h.waitApplied("handled device released", m)
		if sn := h.snap(); origin.Load() == 0 || sn.State() != Paused || !sn.DeviceReleased() {
			t.Fatalf("the pause's release (origin %d) after a refused resume: %s, device released %v; want paused, released", origin.Load(), sn.State(), sn.DeviceReleased())
		}
	})
	t.Run("a release from the session an expired Pause call retired", func(t *testing.T) {
		h := startHarness(t)
		_, s := h.playing(0, "a")
		h.waitApplied("handled call prepare", 0)
		var origin atomic.Uint64
		never := newGate()
		h.be.script(func() {
			h.be.onPause = func(ctx context.Context, _ *fakeSession) error {
				origin.Store(PauseOrigin(ctx))
				<-ctx.Done()
				return ctx.Err()
			}
			h.be.onRelease = func(ctx context.Context, _ *fakeSession) error { return never.wait(ctx, h.be, true) }
		})
		paused := async(func() error { return h.eng.Pause(bg) })
		h.be.waitFor("the pause", func() bool { return h.be.countLocked("pause") == 1 })
		h.clk.Advance(CallTimeout)
		if err := h.result("the pause past its deadline", paused); ReasonOf(err) != ReasonTimeout {
			t.Fatalf("a Pause past its deadline answered %v, want a timeout", err)
		}
		h.be.waitFor("the expired pause's session released", func() bool { return h.be.countLocked("release") == 1 })
		h.clk.Advance(ReleaseTimeout)
		sn := h.waitSnap("that release unconfirmed", func(sn *Snapshot) bool { _, ok := sn.ReleaseUnconfirmed(); return ok })
		fence, _ := sn.ReleaseUnconfirmed()
		late := func() {
			t.Helper()
			m := h.appliedMark()
			s.ev.(ReleaseOriginEvents).DeviceReleasedFrom(s.id, origin.Load(), s.first.ID)
			h.waitApplied("handled device released", m)
			m = h.appliedMark()
			s.ev.DeviceReleased(s.id)
			h.waitApplied("handled device released", m)
		}
		late()
		if sn := h.snap(); origin.Load() == 0 || sn.State() == Paused || sn.DeviceReleased() {
			t.Fatalf("the retired session's late releases (origin %d): %s, device released %v; want no pause, nothing released", origin.Load(), sn.State(), sn.DeviceReleased())
		} else if f, ok := sn.ReleaseUnconfirmed(); !ok || f != fence || f.Paused {
			t.Fatalf("the retired session's late releases moved its release's fence: %+v (%v), was %+v", f, ok, fence)
		}
		h.refused("a play while the retired session's release is unconfirmed", h.eng.Play(bg), ReasonReleaseUnconfirmed)
		s.ack()
		s.ev.Released(s.id)
		h.waitSnap("the late acknowledgement", func(sn *Snapshot) bool { _, ok := sn.ReleaseUnconfirmed(); return !ok })
		h.must("the later session's play", h.eng.Play(bg))
		h.waitSnap("the later session playing", func(sn *Snapshot) bool { return sn.State() == Playing })
		late()
		if sn := h.snap(); sn.State() != Playing || sn.DeviceReleased() || h.be.starts() != 2 {
			t.Fatalf("the later session after the retired one's late releases: %s, device released %v, %d starts; want playing, held, two starts", sn.State(), sn.DeviceReleased(), h.be.starts())
		}
	})
}

// TestFinishedWithSuccessorCall pins a session finishing with a successor's Prepare or Cut under way, or one refused (B1174):
// its pause, answered or under way, leaves the next entry paused until a Play starts it once; a Resume or no pause plays it.
func TestFinishedWithSuccessorCall(t *testing.T) {
	for _, c := range []struct{ name, call, pause string }{{"prepare", "prepare", "paused"}, {"cut", "cut", "paused"},
		{"pause_pending", "prepare", "pending"}, {"refused_first", "refused", "paused"}, {"resume_pending", "prepare", "resume"},
		{"play_during_release", "cut", "play"}, {"playing/prepare", "prepare", ""}, {"playing/cut", "cut", ""}} {
		t.Run(c.name, func(t *testing.T) {
			h, reply, held, ack := startHarness(t), newGate(), newGate(), newGate()
			w := func(x context.Context, g gate) error { return g.wait(x, h.be, false) }
			h.be.script(func() {
				h.be.onPrepare = func(x context.Context, s *fakeSession, _ OccurrenceID, next *Occurrence) error {
					if s.id != 1 || next == nil || c.call == "cut" {
						return nil
					}
					return errors.Join(w(x, reply), ErrSessionEnding)
				}
				h.be.onCut = func(x context.Context, _ *fakeSession, _ OccurrenceID) (bool, error) { return true, w(x, reply) }
				h.be.onResume = func(x context.Context, _ *fakeSession) (ResumeResult, error) { return ResumeContinued, w(x, held) }
				h.be.onRelease = func(x context.Context, s *fakeSession) error { _ = w(x, ack); return s.release(x) }
				if c.pause == "pending" {
					h.be.onPause = func(x context.Context, _ *fakeSession) error { return w(x, held) }
				}
			})
			ids, s := h.playing(0, "a", "b", "c")
			send, b := func(op string, f func()) { m := h.appliedMark(); f(); h.waitApplied(op, m) }, s.prepared(s.first.ID, 1)
			if c.call == "cut" {
				send("handled submitted", func() { s.submitted(b.ID) })
				s.ev.(ReplanEvents).Replan(s.id, b.ID, "taken back")
				h.be.waitFor("the cut", func() bool { return h.be.countLocked("cut") == 1 })
			} else if c.call == "refused" {
				send("handled call prepare", reply.open)
			}
			pause, play := async(func() error { return nil }), async(func() error { return nil })
			if c.pause != "" {
				send(map[bool]string{false: "handled call pause", true: "pause"}[c.pause == "pending"], func() { pause = async(func() error { return h.eng.Pause(bg) }) })
			}
			if c.pause == "resume" {
				send("play", func() { play = async(func() error { return h.eng.Play(bg) }) })
			}
			send("handled finished", s.finished)
			want := map[bool]Intent{false: IntentPlay, true: IntentPause}[c.pause != "" && c.pause != "resume"]
			if sn := h.snap(); sn.State() != Releasing || sn.Pending() != want || sn.Selected() != ids[1] {
				t.Fatalf("Finished requested %s while %q: %s, selected %d; want %s at entry %d", sn.Pending(), c.pause, sn.State(), sn.Selected(), want, ids[1])
			}
			if c.pause == "play" {
				play = async(func() error { return h.eng.Play(bg) })
				h.waitSnap("the play during the release", func(sn *Snapshot) bool { return sn.Pending() == IntentPlay })
			}
			if ack.open(); c.call != "refused" {
				send("handled call "+c.call, reply.open)
			}
			if held.open(); want == IntentPause && c.pause != "play" {
				h.waitSnap("paused on the next entry", func(sn *Snapshot) bool { return sn.State() == Paused && sn.Selected() == ids[1] && h.be.starts() == 1 })
				h.must("play", h.eng.Play(bg))
			}
			if s2 := h.be.nth(2); s2.first.Entry != ids[1] || s2.successor(s2.first.ID).Entry != ids[2] || h.be.starts() != 2 || h.result("the Pause", pause) != nil || h.result("the Play", play) != nil {
				t.Fatalf("the next session starts entry %d of %v, %d sessions; want b once, then c, every command answered nil", s2.first.Entry, ids, h.be.starts())
			}
		})
	}
}
