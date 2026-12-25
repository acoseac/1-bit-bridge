package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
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
// release's fence nor the session after it. An installation the owner takes,
// of any class, keeps only its own sink's release confirmed before it;
// another sink's or none's confirms nothing of it, and an earlier
// occurrence's nothing of any sink (B1234, B1233).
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
	// B1234: a release confirmed before the installation of the occurrence
	// whose sink it names stands through it, its source carried through its
	// Pause's pending answer; one of no sink, or of another, does not.
	for _, c := range []struct {
		name          string
		pending, kept bool
		src, inst     int // the release's source and the occurrence installed: 0 none, 1 a, 2 b
	}{{"its sink's", false, true, 1, 1}, {"its sink's, during the reply", true, true, 1, 1}, {"no sink's", false, false, 0, 1}, {"another sink's", false, false, 1, 2}} {
		t.Run("a release of "+c.name+" before its installation", func(t *testing.T) {
			h := startHarness(t)
			_, s := h.playing(0, []string{"a", "b"}[:c.inst]...)
			ids := []OccurrenceID{0, s.first.ID, 0}
			if c.inst == 2 {
				ids[2] = s.prepared(s.first.ID, 1).ID
			}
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
			pause := async(func() error { return h.eng.Pause(bg) })
			select {
			case <-stored:
			case <-time.After(*watchdog):
				t.Fatal("the pause's hook stored no origin")
			}
			if origin.Load() == 0 {
				t.Fatal("the pause's hook stored origin 0")
			}
			if !c.pending {
				held.open()
				h.must("pause", h.result("pause", pause))
			}
			m := h.appliedMark()
			s.ev.(ReleaseOriginEvents).DeviceReleasedFrom(s.id, origin.Load(), ids[c.src])
			h.waitApplied("handled device released", m)
			if c.pending {
				held.open()
				h.must("pause", h.result("pause", pause))
			}
			m = h.appliedMark()
			s.ev.(CurrentOccurrenceEvents).CurrentOccurrence(s.id, ids[c.inst], &NativePlan{})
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
	// B1234: a native successor b installed while a Pause's answer is pending
	// holds the device: a release of a's sink, reported before b's installation
	// or after it, during the answer or once paused, or of none before it,
	// confirms nothing of b's; b's own release before its installation stands.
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
	// B1234: the installation that clears another sink's release says so in
	// its own step's snapshot, before any later step publishes one.
	t.Run("the snapshot after another sink's installation", func(t *testing.T) {
		h := startHarness(t)
		_, s := h.playing(0, "a", "b")
		b := s.prepared(s.first.ID, 1).ID
		h.waitApplied("handled call prepare", 0)
		var origin atomic.Uint64
		h.be.script(func() {
			h.be.onPause = func(ctx context.Context, _ *fakeSession) error { origin.Store(PauseOrigin(ctx)); return nil }
		})
		h.must("pause", h.eng.Pause(bg))
		m := h.appliedMark()
		s.ev.(ReleaseOriginEvents).DeviceReleasedFrom(s.id, origin.Load(), s.first.ID)
		h.waitApplied("handled device released", m)
		if sn := h.snap(); origin.Load() == 0 || !sn.DeviceReleased() {
			t.Fatalf("a's release (origin %d) once paused: %s, device released false; want released", origin.Load(), sn.State())
		}
		m = h.appliedMark()
		s.ev.(CurrentOccurrenceEvents).CurrentOccurrence(s.id, b, &NativePlan{})
		h.waitApplied("handled current occurrence", m)
		if sn := h.snap(); sn.State() != Paused || sn.DeviceReleased() {
			t.Fatalf("the snapshot at b's installation after a's release: %s, device released %v; want paused, unreleased", sn.State(), sn.DeviceReleased())
		}
	})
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

// pausedBeforeB plays a with b prepared, the Prepare's answer and the report of
// the reservation written ahead at a's insert taken before any clock advance,
// and pauses, answering the session, b and the Pause's origin.
func pausedBeforeB(t *testing.T) (*harness, *fakeSession, OccurrenceID, uint64) {
	t.Helper()
	h := startHarness(t)
	mark := h.appliedMark()
	_, s := h.playing(0, "a", "b")
	b := s.prepared(s.first.ID, 1).ID
	h.waitApplied("handled call prepare", mark)
	// a's insert left less than a block reserved ahead, so it began a
	// reservation write on a goroutine of its own, and the owner publishes a
	// snapshot as it handles that write's report, though nothing it shows has
	// changed. Handled here, the report publishes nothing into a window a
	// caller opens on Changed (B916, B1684).
	h.waitApplied("handled reservation", mark)
	var origin atomic.Uint64
	h.be.script(func() {
		h.be.onPause = func(ctx context.Context, _ *fakeSession) error { origin.Store(PauseOrigin(ctx)); return nil }
	})
	h.must("pause", h.eng.Pause(bg))
	if origin.Load() == 0 {
		t.Fatal("the pause's hook stored no origin")
	}
	return h, s, b, origin.Load()
}

// heldResume plays on from the pause, the Resume held until the test opens
// the gate it answers, then answering refusal, or continued for none; it
// returns once the backend has the Resume.
func heldResume(h *harness, refusal error) (gate, <-chan error) {
	h.t.Helper()
	held := newGate()
	h.be.script(func() {
		h.be.onResume = func(ctx context.Context, _ *fakeSession) (ResumeResult, error) {
			if err := held.wait(ctx, h.be, false); err != nil || refusal != nil {
				return 0, errors.Join(err, refusal)
			}
			return ResumeContinued, nil
		}
	})
	play := async(func() error { return h.eng.Play(bg) })
	h.be.waitFor("the resume", func() bool { return h.be.countLocked("resume") == 1 })
	return held, play
}

// handled runs f, which posts one message, and waits for the owner's note of
// its step, op.
func (h *harness) handled(op string, f func()) {
	h.t.Helper()
	m := h.appliedMark()
	f()
	h.waitApplied(op, m)
}

// TestANoSinkReleaseAfterAResumesInstallation pins a release no sink made,
// naming its Pause, that reaches the owner after an occurrence's installation
// while a Resume of that pause is unanswered (B1255): decided before the
// installation, native or PCM, it is dropped, the installed sink holding the
// device, and the Resume's answer plays on. The installed sink's own release,
// one with no installation before it and a plain release naming no Pause are
// taken as before: a Resume refused after one leaves the session paused and
// the device released, no release owed past the pause's deadline.
func TestANoSinkReleaseAfterAResumesInstallation(t *testing.T) {
	for _, c := range []struct {
		name    string
		plan    *NativePlan
		install bool
		src     int  // the release: 0 no sink's, 1 b's sink's, 2 a plain DeviceReleased
		refused bool // the Resume answers an error
	}{{"native", &NativePlan{}, true, 0, false}, {"pcm", nil, true, 0, false}, {"its_own", &NativePlan{}, true, 1, false},
		{"none_installed", nil, false, 0, true}, {"legacy", &NativePlan{}, true, 2, true}} {
		t.Run(c.name, func(t *testing.T) {
			h, s, b, origin := pausedBeforeB(t)
			var refusal error
			if c.refused {
				refusal = errors.New("the device is busy")
			}
			held, play := heldResume(h, refusal)
			inst := "no installation"
			if c.install {
				inst = "b's installation"
				h.handled("handled current occurrence", func() { s.ev.(CurrentOccurrenceEvents).CurrentOccurrence(s.id, b, c.plan) })
			}
			what := []string{"a release of no sink", "a release of b's sink", "a plain release"}[c.src] + " after " + inst
			h.handled("handled device released", func() {
				if c.src == 2 {
					s.ev.DeviceReleased(s.id)
					return
				}
				s.ev.(ReleaseOriginEvents).DeviceReleasedFrom(s.id, origin, []OccurrenceID{0, b}[c.src])
			})
			released := c.src != 0 || !c.install
			if sn := h.snap(); sn.State() != Paused || sn.DeviceReleased() != released {
				t.Fatalf("%s, the Resume unanswered: %s, device released %v; want paused, released %v", what, sn.State(), sn.DeviceReleased(), released)
			}
			held.open()
			err := h.result("play", play)
			sn := h.snap()
			if !c.refused {
				if err != nil || sn.State() != Playing || sn.DeviceReleased() {
					t.Fatalf("%s, the Resume answered %v: %s, device released %v; want playing, released false", what, err, sn.State(), sn.DeviceReleased())
				}
				return
			}
			if err == nil || sn.State() != Paused || !sn.DeviceReleased() {
				t.Fatalf("%s, the Resume refused (%v): %s, device released %v; want paused, released true", what, err, sn.State(), sn.DeviceReleased())
			}
			h.clk.Advance(DefaultPauseRelease + ReleaseTimeout)
			h.handled("handled position", func() { s.ev.Position(s.id, Position{}) })
			if _, owed := h.snap().ReleaseUnconfirmed(); owed {
				t.Fatalf("%s, past the pause's deadline: unconfirmed %v; want paused, the release confirmed", what, owed)
			}
		})
	}
}

// TestAResumeAcrossItsPausesDeadline pins a pause's fence across a Resume of
// that pause (B1255): the pause's deadline falling while the Resume is
// unanswered sets the fence (pauseOverdue), and the Resume's success ends it
// with the pause, whether the pause's release came after the deadline and
// b's installation, the fence standing through both, came after it with no
// installation, which clears the fence, or never came, so a Next after it is
// admitted; b installed before the deadline cancels it, owing its own (63 s,
// past the Resume's 33 s), and a release of no sink after that installation
// confirms nothing, the session held and unfenced at 32 s; a refused Resume
// leaves the fence, the pause's release still owed.
func TestAResumeAcrossItsPausesDeadline(t *testing.T) {
	for _, c := range []string{"the_deadline_then_the_release", "the_release_then_the_cancelled_deadline", "the_deadline_then_the_release_without_installation",
		"the_deadline_and_no_release", "the_deadline_then_a_refusal"} {
		t.Run(c, func(t *testing.T) {
			h, s, b, origin := pausedBeforeB(t)
			h.clk.Advance(DefaultPauseRelease + ReleaseTimeout - time.Second)
			var refusal error
			if c == "the_deadline_then_a_refusal" {
				refusal = errors.New("the device is busy")
			}
			held, play := heldResume(h, refusal)
			release := func() {
				h.handled("handled device released", func() { s.ev.(ReleaseOriginEvents).DeviceReleasedFrom(s.id, origin, 0) })
			}
			overdue := func() {
				h.handled("handled pause overdue", func() { h.clk.Advance(time.Second) })
				if info, ok := h.snap().ReleaseUnconfirmed(); !ok || !info.Paused || info.Session != s.id {
					t.Fatalf("%s, past the pause's deadline: unconfirmed %+v %v; want the paused session's", c, info, ok)
				}
			}
			switch c {
			case "the_deadline_then_the_release", "the_release_then_the_cancelled_deadline":
				install := func() {
					h.handled("handled current occurrence", func() { s.ev.(CurrentOccurrenceEvents).CurrentOccurrence(s.id, b, nil) })
				}
				if c == "the_deadline_then_the_release" {
					overdue()
					fence, _ := h.snap().ReleaseUnconfirmed()
					for i, step := range []func(){install, release} {
						step()
						if f, ok := h.snap().ReleaseUnconfirmed(); !ok || f != fence || h.snap().DeviceReleased() {
							t.Fatalf("%s after the deadline: unconfirmed %+v %v, device released %v; want the fence %+v standing, held", []string{"b's installation", "the release"}[i], f, ok, h.snap().DeviceReleased(), fence)
						}
					}
					break
				}
				install()
				release()
				h.clk.Advance(time.Second)
				h.handled("handled position", func() { s.ev.Position(s.id, Position{}) })
				sn := h.snap()
				if _, fenced := sn.ReleaseUnconfirmed(); sn.State() != Paused || sn.DeviceReleased() || fenced {
					t.Fatalf("at 32s, b installed and a release of no sink after it: %s, released %v, unconfirmed %v; want paused, held, unfenced", sn.State(), sn.DeviceReleased(), fenced)
				}
			case "the_deadline_then_the_release_without_installation":
				overdue()
				release()
				sn := h.snap()
				if _, fenced := sn.ReleaseUnconfirmed(); sn.State() != Paused || !sn.DeviceReleased() || fenced {
					t.Fatalf("a release of no sink after the deadline, nothing installed: %s, released %v, unconfirmed %v; want paused, released, the fence cleared", sn.State(), sn.DeviceReleased(), fenced)
				}
			default:
				overdue()
			}
			held.open()
			err := h.result("play", play)
			sn := h.snap()
			info, owed := sn.ReleaseUnconfirmed()
			if refusal != nil {
				if err == nil || sn.State() != Paused || !owed || !info.Paused || info.Session != s.id {
					t.Fatalf("a Resume refused past its pause's deadline: %s, unconfirmed %v; want paused, the pause's release still owed", sn.State(), owed)
				}
				return
			}
			next := h.eng.Next(bg)
			if err != nil || sn.State() != Playing || sn.DeviceReleased() || owed || next != nil {
				t.Fatalf("a Resume across its pause's deadline, %s: %s, unconfirmed %v, the Next: %v; want playing, no release owed, the Next admitted", c, sn.State(), owed, next)
			}
		})
	}
}

// TestAPausedInstallationPublishesOnlyAReleaseItClears pins what a paused
// session's native installation publishes (B1255): a snapshot of its own step
// when it clears a release another sink made, and none when no release stood
// to clear.
func TestAPausedInstallationPublishesOnlyAReleaseItClears(t *testing.T) {
	for _, c := range []string{"none_to_clear", "anothers_cleared"} {
		t.Run(c, func(t *testing.T) {
			h, s, b, origin := pausedBeforeB(t)
			if c == "anothers_cleared" {
				h.handled("handled device released", func() { s.ev.(ReleaseOriginEvents).DeviceReleasedFrom(s.id, origin, s.first.ID) })
			}
			// Noted, an installation of an occurrence the session does not hold
			// leaves nothing posted before it pending; the reservation's report,
			// which could still be on its way, pausedBeforeB has waited for.
			h.handled("handled current occurrence", func() { s.ev.(CurrentOccurrenceEvents).CurrentOccurrence(s.id, b+100, nil) })
			if released := h.snap().DeviceReleased(); released != (c == "anothers_cleared") {
				t.Fatalf("before the installation: device released %v; want a's release shown in anothers_cleared alone", released)
			}
			ch := h.eng.Changed()
			h.handled("handled current occurrence", func() { s.ev.(CurrentOccurrenceEvents).CurrentOccurrence(s.id, b, &NativePlan{}) })
			if published, sn := signalled(ch), h.snap(); c == "none_to_clear" && published {
				t.Fatal("a paused installation with no release to clear published a snapshot")
			} else if c == "anothers_cleared" && (!published || sn.DeviceReleased()) {
				t.Fatalf("a paused installation that cleared a's release: published %v, device released %v; want published, released false", published, sn.DeviceReleased())
			}
		})
	}
}

// TestPausedPCMInstallationDeadline pins the release a pause owes for a PCM
// sink installed into it after a PCM sink (B1233 PR 2), as for a native or a
// class-changing one: the installed sink's effective PauseRelease plus
// ReleaseTimeout from when the owner takes the installation, the deadline
// before it stopped and an expiry it already posted fenced by the sequence;
// the installed sink's own release, confirmed before it, stands with no
// deadline, and another sink's or none's is cleared in that step, which
// publishes it. The pause release is a minute. A at 0 owes 62 s and b, adopted
// into it at 5 s, 67 s (order 13); a Play and B at 10 s owe 72 s and b,
// installed at 14 s, 76 s (order 14); b installed during a Resume held from
// 61 s owes 123 s; and a pending Pause's release of a's sink is not credited to
// b installed before its answer at 1 s, which owes 63 s (the engine alone).
// b adopted at 5 s while an edit deletes its entry, its installation reaching
// the owner after the Prepare that edit made, answered or not, owes 67 s too
// (B1233): the owner takes an installation the chain no longer holds only of
// an occurrence its session handed off, with no plan and newer than the
// holder; any other leaves the holder, the deadline and a fence as they were.
func TestPausedPCMInstallationDeadline(t *testing.T) {
	for _, leaf := range []string{"adopted_play_at_62", "adopted_due_at_67", "held_play_at_72", "held_due_at_76",
		"no_sink_before_install", "a_before_install", "b_before_install", "resume_install", "pending_pause_install",
		"deleted_play_at_62", "deleted_release_at_65", "deleted_due_at_67", "deleted_answer_pending", "deleted_no_prepared",
		"deleted_repeated_edits", "deleted_seek_gap", "deleted_unowned_install", "deleted_zero_install", "deleted_foreign_install",
		"deleted_native_install", "deleted_duplicate_install", "deleted_older_install", "deleted_stale_origin",
		"deleted_earlier_source", "deleted_after_the_fence", "deleted_pending_resume"} {
		t.Run(leaf, func(t *testing.T) {
			h := newHarness(t)
			h.tweak = func(c *Config) { c.PauseRelease = time.Minute }
			h.boot()
			deleted, refs := strings.HasPrefix(leaf, "deleted_"), []string{"a", "b"}
			if leaf == "deleted_repeated_edits" || leaf == "deleted_older_install" {
				refs = append(refs, "c")
			} else if leaf == "deleted_seek_gap" {
				h.be.script(func() { h.be.startDetails = &pcmMinute })
			}
			t0, mark := h.clk.Now(), h.appliedMark()
			ids, s := h.playing(0, refs...)
			a, b := s.first.ID, s.prepared(s.first.ID, 1).ID
			h.waitApplied("handled call prepare", mark)
			// The seek gap: the session a seek starts continues a under its ID,
			// and the b it hands off follows the earlier session's, oldB.
			oldB := b
			if leaf == "deleted_seek_gap" {
				mark = h.appliedMark()
				h.must("seek", h.eng.SeekAbsolute(bg, 30))
				s = h.be.nth(2)
				h.handled("handled audible", func() { s.audible(a) })
				if b = s.prepared(a, 1).ID; s.first.ID != a || a >= oldB || oldB >= b {
					t.Fatalf("the seek's session starts at %d and hands off %d after the earlier session's %d; want a, after it", s.first.ID, b, oldB)
				}
				h.waitApplied("handled call prepare", mark)
			}
			var origins [2]atomic.Uint64
			var pauses atomic.Int32
			answer, stored := newGate(), make(chan struct{}, len(origins))
			t.Cleanup(func() {
				if n := pauses.Load(); n > int32(len(origins)) {
					t.Errorf("%d Pauses reached the backend; the leaf makes %d", n, len(origins))
				}
			})
			h.be.script(func() {
				h.be.onPause = func(ctx context.Context, _ *fakeSession) error {
					// A Pause past the leaf's is refused before anything is stored
					// or sent, and the cleanup fails the leaf with its count.
					n := pauses.Add(1)
					if n > int32(len(origins)) {
						return fmt.Errorf("pause %d reached the backend; the leaf makes %d", n, len(origins))
					}
					origins[n-1].Store(PauseOrigin(ctx))
					stored <- struct{}{}
					if leaf == "pending_pause_install" {
						return answer.wait(ctx, h.be, false)
					}
					return nil
				}
			})
			// at moves the clock to t0+d, firing what falls due, and drains the
			// owner of what that posted.
			at := func(d time.Duration) {
				h.clk.Advance(t0.Add(d).Sub(h.clk.Now()))
				h.handled("handled position", func() { s.ev.Position(s.id, Position{}) })
			}
			install := func(o OccurrenceID) {
				h.handled("handled current occurrence", func() { s.ev.(CurrentOccurrenceEvents).CurrentOccurrence(s.id, o, nil) })
			}
			release := func(origin uint64, src OccurrenceID) {
				h.handled("handled device released", func() { s.ev.(ReleaseOriginEvents).DeviceReleasedFrom(s.id, origin, src) })
			}
			// due is the timers pending for t0+d, read under the clock's lock.
			due := func(d time.Duration) (out []*fakeTimer) {
				h.clk.mu.Lock()
				defer h.clk.mu.Unlock()
				for _, tm := range h.clk.timers {
					if tm.at.Equal(t0.Add(d)) {
						out = append(out, tm)
					}
				}
				return out
			}
			look := func(when string) (*Snapshot, bool) {
				sn := h.snap()
				_, fenced := sn.ReleaseUnconfirmed()
				t.Logf("%s: %s, released %v, unconfirmed %v", when, sn.State(), sn.DeviceReleased(), fenced)
				return sn, fenced
			}
			holds := func(when string) {
				t.Helper()
				if sn, fenced := look(when); sn.State() != Paused || sn.DeviceReleased() || fenced {
					t.Fatalf("%s: %s, released %v, unconfirmed %v; want paused, held, unfenced", when, sn.State(), sn.DeviceReleased(), fenced)
				}
			}
			// owes holds the pause a millisecond before t0+d, finds this session's
			// paused release overdue at d and a Play refused, and has the release
			// of b's sink naming origin clear it.
			owes := func(d time.Duration, origin uint64) {
				t.Helper()
				at(d - time.Millisecond)
				holds(fmt.Sprintf("at %.3fs", (d - time.Millisecond).Seconds()))
				at(d)
				if info, ok := h.snap().ReleaseUnconfirmed(); !ok || !info.Paused || info.Session != s.id || !info.Since.Equal(t0.Add(d)) {
					t.Fatalf("at %ds: unconfirmed %+v (%v); want session %d's paused release, since %ds", d/time.Second, info, ok, s.id, d/time.Second)
				}
				h.refused(fmt.Sprintf("Play at %ds", d/time.Second), h.eng.Play(bg), ReasonReleaseUnconfirmed)
				release(origin, b)
				if sn, fenced := look("b's release reported"); !sn.DeviceReleased() || fenced {
					t.Fatalf("b's release reported: released %v, unconfirmed %v; want released, the fence cleared", sn.DeviceReleased(), fenced)
				}
			}
			// plays takes the snapshot at t0+d and always plays.
			plays := func(d time.Duration) {
				t.Helper()
				at(d)
				sn, fenced := look(fmt.Sprintf("at %ds", d/time.Second))
				err := h.eng.Play(bg)
				t.Logf("Play at %ds: %v", d/time.Second, err)
				if fenced || err != nil {
					t.Fatalf("at %ds, unconfirmed %v, Play %s, want held and continued", d/time.Second, fenced, ReasonOf(err))
				}
				if how, _ := h.snap().LastResume(); sn.State() != Paused || sn.DeviceReleased() || how != ResumeContinued || h.snap().State() != Playing || h.be.starts() != 1 {
					t.Fatalf("at %ds: %s, released %v, then %s into %s, %d sessions; want paused, held, continued, playing, one session", d/time.Second, sn.State(), sn.DeviceReleased(), how, h.snap().State(), h.be.starts())
				}
			}
			// alone installs b between two looks at the engine's publications, the
			// reservation written ahead at a's insert and the queue file's write
			// settled and the owner drained first: whether b's step published,
			// and its snapshot.
			alone := func() (bool, *Snapshot) {
				t.Helper()
				h.waitApplied("handled reservation", 0)
				sn := h.waitSnap("the queue file written", func(sn *Snapshot) bool { p := sn.Persist(); return p.Written == p.Revision || p.Err != "" })
				if p := sn.Persist(); p.Err != "" {
					t.Fatalf("the queue file's write failed: %s", p.Err)
				}
				h.handled("handled position", func() { s.ev.Position(s.id, Position{}) })
				ch := h.eng.Changed()
				install(b)
				published, after := signalled(ch), h.snap()
				t.Logf("b's install: published %v, released %v", published, after.DeviceReleased())
				return published, after
			}
			// kept takes r, a report the owner refuses: the holder, its class, the
			// pause's sequence and deadline, the release and any fence stay.
			kept := func(what string, r func()) {
				t.Helper()
				sess, sn := h.eng.o.sessions[s.id], h.snap()
				holder, seq, tm := sess.holder, sess.pauseSeq, sess.pauseTimer
				f, fenced := sn.ReleaseUnconfirmed()
				r()
				h.clk.mu.Lock()
				live := tm != nil && !tm.(*fakeTimer).done
				h.clk.mu.Unlock()
				if f2, fenced2 := h.snap().ReleaseUnconfirmed(); sess.holder != holder || sess.currentNative || sess.pauseSeq != seq ||
					sess.pauseTimer != tm || !live || h.snap().DeviceReleased() != sn.DeviceReleased() || f2 != f || fenced2 != fenced {
					t.Fatalf("%s changed the holder or deadline: holder %d then %d (native %v), sequence %d then %d, deadline live %v, released %v, unconfirmed %v; want each as it was",
						what, holder, sess.holder, sess.currentNative, seq, sess.pauseSeq, live, h.snap().DeviceReleased(), fenced2)
				}
			}
			// deletion deletes b's entry, b's installation withheld (and then c's,
			// for repeated edits), each once the owner has handled the answer of
			// the Prepare after a that names what follows a then; for
			// answer_pending, the answer naming the end is held until b's
			// installation is handled. a stays selected in the same session.
			deletion := func() {
				t.Helper()
				starts, held := h.be.starts(), newGate()
				if leaf == "deleted_answer_pending" {
					h.be.script(func() {
						h.be.onPrepare = func(ctx context.Context, _ *fakeSession, _ OccurrenceID, n *Occurrence) error {
							if n == nil {
								return held.wait(ctx, h.be, false)
							}
							return nil
						}
					})
				}
				dels := ids[1:2]
				if leaf == "deleted_repeated_edits" {
					dels = ids[1:]
				}
				for i, id := range dels {
					n, m := len(s.preparesAfter(a)), h.appliedMark()
					h.must("delete", h.eng.Delete(bg, id))
					next := s.prepared(a, n+1)
					if want := i+2 < len(ids); (next != nil) != want || want && next.Entry != ids[i+2] {
						t.Fatalf("the Prepare after a once entry %d is deleted names %+v", id, next)
					}
					if leaf == "deleted_answer_pending" {
						install(b)
						held.open()
					}
					h.waitApplied("handled call prepare", m)
				}
				if sn, sess := h.snap(), h.eng.o.sessions[s.id]; sn.Selected() != ids[0] || sess.index(b) >= 0 || h.be.starts() != starts {
					t.Fatalf("b deleted: selected %d, b at %d in the chain, %d sessions; want a, none, %d", sn.Selected(), sess.index(b), h.be.starts(), starts)
				}
			}
			if deleted && leaf != "deleted_no_prepared" {
				h.handled("handled prepared", func() { s.preparedEvent(b, Join{Differs: []string{"rate"}}) })
			}
			install(a)
			var A uint64
			if leaf == "pending_pause_install" {
				pause := async(func() error { return h.eng.Pause(bg) })
				select {
				case <-stored:
				case <-time.After(*watchdog):
					t.Fatal("A's hook stored no origin")
				}
				if A = origins[0].Load(); A == 0 {
					t.Fatal("A's hook stored origin 0")
				}
				release(A, a)
				install(b)
				at(time.Second)
				answer.open()
				h.must("A's answer at 1s", h.result("pause A", pause))
				if sn, _ := look("at A's answer"); sn.DeviceReleased() {
					t.Fatalf("Pause reply credited a to b, released %v, want held", sn.DeviceReleased())
				}
				holds("at A's answer")
				owes(63*time.Second, A)
				return
			}
			h.must("pause A", h.eng.Pause(bg))
			seqA := h.eng.o.sessions[s.id].pauseSeq
			if A = origins[0].Load(); A == 0 {
				t.Fatal("A's hook stored origin 0")
			}
			switch leaf {
			default: // the adopted leaves, and the deleted ones but the pending Resume's
				at(5 * time.Second)
				old := due(62 * time.Second)
				if len(old) != 1 {
					t.Fatalf("%d timers due at 62s before b's install; want A's deadline", len(old))
				}
				h.clk.mu.Lock()
				expiry := old[0].f
				h.clk.mu.Unlock()
				if deleted {
					deletion()
					switch leaf {
					case "deleted_after_the_fence":
						at(62 * time.Second)
						sess := h.eng.o.sessions[s.id]
						fence, ok := h.snap().ReleaseUnconfirmed()
						if !ok || !fence.Paused || fence.Session != s.id || sess.holder != a {
							t.Fatalf("at 62s, b withheld: unconfirmed %+v (%v), holder %d; want the pause's fence, a's", fence, ok, sess.holder)
						}
						for i, step := range []func(){func() { install(b) }, func() { release(A, a) }} {
							step()
							if f, ok := h.snap().ReleaseUnconfirmed(); !sess.hasCurrent || sess.holder != b || sess.currentNative || h.snap().DeviceReleased() || !ok || f != fence {
								t.Fatalf("%s past the fence: holder %d (current %v, native %v), released %v, unconfirmed %+v (%v); want b's, PCM, held, the fence %+v",
									[]string{"b installed", "a's release"}[i], sess.holder, sess.hasCurrent, sess.currentNative, h.snap().DeviceReleased(), f, ok, fence)
							}
						}
						release(A, b)
						if sn, fenced := look("b's release past the fence"); !sn.DeviceReleased() || fenced || sess.pauseTimer != nil {
							t.Fatalf("b's release past the fence: released %v, unconfirmed %v, a deadline armed %v; want released, the fence cleared, none armed", sn.DeviceReleased(), fenced, sess.pauseTimer != nil)
						}
						return
					case "deleted_unowned_install", "deleted_zero_install", "deleted_foreign_install", "deleted_native_install":
						r := map[string]struct {
							what string
							id   SessionID
							o    OccurrenceID
							p    *NativePlan
						}{"deleted_unowned_install": {"unknown installation", s.id, b + 100, nil}, "deleted_zero_install": {"zero installation", s.id, 0, nil},
							"deleted_foreign_install": {"another session's installation", s.id + 1, b, nil}, "deleted_native_install": {"a native plan's installation", s.id, b, &NativePlan{}}}[leaf]
						kept(r.what, func() {
							h.handled("handled current occurrence", func() { s.ev.(CurrentOccurrenceEvents).CurrentOccurrence(r.id, r.o, r.p) })
						})
						owes(62*time.Second, A)
						return
					case "deleted_older_install":
						install(s.prepared(a, 2).ID)
						kept("an older installation", func() { install(b) })
						return
					case "deleted_seek_gap":
						kept("the earlier session's b", func() { install(oldB) })
					}
					if leaf != "deleted_answer_pending" {
						install(b)
					}
					switch leaf {
					case "deleted_duplicate_install":
						kept("a duplicate installation", func() { install(b) })
						return
					case "deleted_stale_origin", "deleted_earlier_source":
						what, origin, src := "a release under a stale origin", A+1, b
						if leaf == "deleted_earlier_source" {
							what, origin, src = "a's release after b's installation", A, a
						}
						kept(what, func() { release(origin, src) })
						return
					case "deleted_release_at_65":
						at(62 * time.Second)
						_, early := look("at 62s")
						if early {
							t.Errorf("at 62s before b's release, unconfirmed %v, want held until 65s", early)
						}
						at(65*time.Second - time.Millisecond)
						if sn, fenced := look("at 64.999s"); fenced != early || sn.State() != Paused || sn.DeviceReleased() {
							t.Fatalf("at 64.999s: %s, released %v, unconfirmed %v (at 62s %v); want paused, held, as at 62s", sn.State(), sn.DeviceReleased(), fenced, early)
						}
						at(65 * time.Second)
						release(A, b)
						at(68 * time.Second)
						if sn, fenced := look("at 68s"); sn.State() != Paused || !sn.DeviceReleased() || fenced || h.eng.o.sessions[s.id].pauseTimer != nil {
							t.Fatalf("at 68s, b's release reported at 65s: %s, released %v, unconfirmed %v, a deadline armed %v; want paused, released, neither", sn.State(), sn.DeviceReleased(), fenced, h.eng.o.sessions[s.id].pauseTimer != nil)
						}
						return
					}
				} else if published, sn := alone(); published || sn.State() != Paused || sn.DeviceReleased() {
					t.Fatalf("b's install with no release before it: published %v, %s, released %v; want nothing published, paused, held", published, sn.State(), sn.DeviceReleased())
				}
				if leaf == "adopted_play_at_62" || leaf == "deleted_play_at_62" {
					plays(62 * time.Second)
					return
				}
				// A's expiry, taken live before b's install, posts once at its due
				// whether that install stopped its timer or not.
				h.clk.Skip(57 * time.Second)
				h.handled("handled pause overdue", expiry)
				h.handled("handled position", func() { s.ev.Position(s.id, Position{}) })
				if _, fenced := look("at 62s"); fenced {
					t.Fatal("at 62s, release unconfirmed, want b due at 67s")
				}
				h.clk.mu.Lock()
				stopped := old[0].done && !old[0].fired
				h.clk.mu.Unlock()
				if sess, next := h.eng.o.sessions[s.id], due(67*time.Second); !stopped || sess.pauseSeq <= seqA || len(next) != 1 || sess.holder != b || sess.currentNative {
					t.Fatalf("after b's install: A's timer stopped %v, sequence %d then %d, %d timers due at 67s, holder %d (native %v); want stopped, advanced, b's, b, PCM",
						stopped, seqA, sess.pauseSeq, len(next), sess.holder, sess.currentNative)
				}
				holds("at 62s")
				owes(67*time.Second, A)
			case "held_play_at_72", "held_due_at_76":
				at(10 * time.Second)
				h.must("Play at 10s", h.eng.Play(bg))
				h.must("pause B at 10s", h.eng.Pause(bg))
				B := origins[1].Load()
				if B == 0 || B == A {
					t.Fatalf("pause origins %d then %d; want two, distinct and nonzero", A, B)
				}
				// The writer's second reading, at 13 s, puts the device's due at 73 s,
				// before b's install or after it: the engine hears of neither.
				at(14 * time.Second)
				install(b)
				at(62 * time.Second)
				holds("at 62s")
				if leaf == "held_play_at_72" {
					plays(72 * time.Second)
					return
				}
				at(72 * time.Second)
				if _, fenced := look("at 72s"); fenced {
					t.Fatal("at 72s, release unconfirmed, want b due at 76s")
				}
				holds("at 72s")
				owes(76*time.Second, B)
			case "no_sink_before_install", "a_before_install", "b_before_install":
				src := map[string]OccurrenceID{"no_sink_before_install": 0, "a_before_install": a, "b_before_install": b}[leaf]
				name := map[OccurrenceID]string{0: "0", a: "a", b: "b"}[src]
				at(4 * time.Second)
				release(A, src)
				sess := h.eng.o.sessions[s.id]
				seq, armed := sess.pauseSeq, sess.pauseTimer != nil
				if sn, _ := look("source " + name + " at 4s"); !sn.DeviceReleased() || armed {
					t.Fatalf("source %s at 4s: released %v, a deadline armed %v; want released, none armed", name, sn.DeviceReleased(), armed)
				}
				at(5 * time.Second)
				published, sn := alone()
				if src == b {
					if published || !sn.DeviceReleased() || sess.pauseTimer != nil || sess.pauseSeq != seq {
						t.Fatalf("source b at b's install: published %v, released %v, a deadline armed %v, sequence %d then %d; want b's release standing, nothing published or armed", published, sn.DeviceReleased(), sess.pauseTimer != nil, seq, sess.pauseSeq)
					}
					at(68 * time.Second)
					if sn, fenced := look("at 68s"); !sn.DeviceReleased() || fenced {
						t.Fatalf("source b past 67s: released %v, unconfirmed %v; want released, unfenced", sn.DeviceReleased(), fenced)
					}
					return
				}
				if sn.DeviceReleased() {
					t.Fatalf("source %s survived b's install, want held", name)
				}
				if !published {
					t.Fatalf("b's install cleared source %s's release unpublished", name)
				}
				owes(67*time.Second, A)
			case "resume_install", "deleted_pending_resume":
				if deleted {
					at(5 * time.Second)
					deletion()
				}
				at(61 * time.Second)
				resume, play := heldResume(h, nil)
				install(b)
				if sess := h.eng.o.sessions[s.id]; sess.holder != b || sess.currentNative || sess.transportCall == nil || !sess.transportCall.installed {
					t.Fatalf("b installed during the Resume: holder %d (native %v), the Resume marked installed %v; want b, PCM, marked", sess.holder, sess.currentNative, sess.transportCall != nil && sess.transportCall.installed)
				}
				release(A, 0)
				at(62 * time.Second)
				sn, fenced := look("at 62s during Resume")
				if fenced || len(due(123*time.Second)) != 1 {
					t.Fatalf("at 62s during Resume, unconfirmed %v, want held until 123s", fenced)
				}
				if sn.State() != Paused || sn.DeviceReleased() {
					t.Fatalf("at 62s during Resume: %s, released %v; want paused, held", sn.State(), sn.DeviceReleased())
				}
				resume.open()
				h.must("Resume at 62s", h.result("Resume", play))
				if sn, fenced := look("after Resume"); sn.State() != Playing || fenced {
					t.Fatalf("after Resume: %s, unconfirmed %v; want playing, unfenced", sn.State(), fenced)
				}
				h.must("Next after Resume", h.eng.Next(bg))
			}
		})
	}
}
