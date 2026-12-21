package engine

import (
	"context"
	"errors"
	"testing"
	"time"
)

// budgetRecorder is a nativeRecorder that opts into the occurrence budget
// (ReservationBackend), so a test reads what each hand-off charged and the
// release each session's end asks for, and through which call.
type budgetRecorder struct{ *nativeRecorder }

func (budgetRecorder) OwnsOccurrenceReservations() bool { return true }

// TestPausedNativeInstallationDeleted pins a native installation of b, whose
// entry an edit deleted before b was submitted, during a Resume of the pause
// (B1233): a holds the transport natively, paused at 0 and due at 32 s, the
// pause release a minute; at 5 s, the Resume unanswered, b's entry is deleted,
// its replacement Prepare held until each look; b's installation reaches the
// owner, and after it a release of no sink naming a's Pause, decided before
// it. The Release is held, so a session opened before its acknowledgement
// counts. The owner takes the installation for the release alone: b holds,
// the Resume is marked installed, so that release confirms nothing, and b owes
// its own native deadline, 37 s; no entry and no plan comes back. A Resume
// that answers plays on; one that expires releases the session; one refused
// leaves b's deadline to fence at 37 s, a's stopped expiry changing nothing
// after it. A Next or a PlayID past a's deadline, the Resume begun at 31 s, is
// refused until b's own release confirms the pause. A pending Pause takes no
// such installation, before its answer or after it. Behind a PCM a, b changes
// neither the budget's charge nor the release asked for, nor its call. Two
// PCM pins: the seek gap's base is refused and base+1 taken, and b's expiry
// behind the fence moves no generation.
func TestPausedNativeInstallationDeleted(t *testing.T) {
	for _, leaf := range []string{"resume_answers_late", "resume_times_out", "resume_refused_deadline", "next_between",
		"playid_between", "pending_pause_refused", "pcm_predecessor", "base_plus_one", "redundant_expiry_after_fence"} {
		t.Run(leaf, func(t *testing.T) {
			h, rec := newHarness(t), (*nativeRecorder)(nil)
			h.tweak = func(c *Config) {
				c.PauseRelease = time.Minute
				if leaf == "pcm_predecessor" {
					rec = &nativeRecorder{Backend: c.Backend, requests: make(chan ReleaseRequest, 8), escalations: make(chan ReleaseRequest, 8)}
					c.Backend = budgetRecorder{rec}
				}
			}
			h.boot()
			fold, refs, planA := leaf == "base_plus_one" || leaf == "redundant_expiry_after_fence", []string{"a", "b", "c", "d"}, (*NativePlan)(nil)
			if fold {
				refs = refs[:2]
			} else if leaf != "pcm_predecessor" {
				refs, planA = refs[:3], &NativePlan{}
			}
			if leaf == "base_plus_one" {
				h.be.script(func() { h.be.startDetails = &pcmMinute })
			}
			mark := h.appliedMark()
			ids, s := h.playing(0, refs...)
			a, b := s.first.ID, s.prepared(s.first.ID, 1).ID
			h.waitApplied("handled call prepare", mark)
			oldB := b
			if leaf == "base_plus_one" {
				// The seek's session continues a under its ID and hands b off
				// anew: the earlier session's b is its base, and its own base+1.
				mark = h.appliedMark()
				h.must("seek", h.eng.SeekAbsolute(bg, 30))
				s = h.be.nth(2)
				h.handled("handled audible", func() { s.audible(a) })
				if b = s.prepared(a, 1).ID; s.first.ID != a || a >= oldB || b != oldB+1 {
					t.Fatalf("the seek's session starts at %d and hands off %d after the earlier session's %d; want a, then the next ID", s.first.ID, b, oldB)
				}
				h.waitApplied("handled call prepare", mark)
			}
			sess, t0, origins, prep, rel, pz := h.eng.o.sessions[s.id], h.clk.Now(), make(chan uint64, 1), newGate(), newGate(), newGate()
			h.be.script(func() {
				h.be.onPause = func(ctx context.Context, _ *fakeSession) error {
					origins <- PauseOrigin(ctx)
					if leaf == "pending_pause_refused" {
						return pz.wait(ctx, h.be, false)
					}
					return nil
				}
				h.be.onRelease = func(ctx context.Context, fs *fakeSession) error {
					if err := rel.wait(ctx, h.be, false); err != nil {
						return err
					}
					return fs.release(ctx)
				}
				if !fold {
					h.be.onPrepare = func(ctx context.Context, _ *fakeSession, _ OccurrenceID, _ *Occurrence) error {
						return prep.wait(ctx, h.be, false)
					}
				}
			})
			var A uint64
			at := func(d time.Duration) {
				h.clk.Advance(t0.Add(d).Sub(h.clk.Now()))
				h.handled("handled position", func() { s.ev.Position(s.id, Position{}) })
			}
			install := func(o OccurrenceID, p *NativePlan) {
				h.handled("handled current occurrence", func() { s.ev.(CurrentOccurrenceEvents).CurrentOccurrence(s.id, o, p) })
			}
			release := func(src OccurrenceID) {
				h.handled("handled device released", func() { s.ev.(ReleaseOriginEvents).DeviceReleasedFrom(s.id, A, src) })
			}
			// pauseDue is when the pause's deadline falls, from 0, or -1 with none armed.
			pauseDue := func() time.Duration {
				h.clk.mu.Lock()
				defer h.clk.mu.Unlock()
				if pt, ok := sess.pauseTimer.(*fakeTimer); ok && !pt.done {
					return pt.at.Sub(t0)
				}
				return -1
			}
			look := func(when string) (*Snapshot, ReleaseInfo) {
				sn := h.snap()
				f, _ := sn.ReleaseUnconfirmed()
				t.Logf("%s: %s, released %v (devReleased %v), unconfirmed %+v, holder %d (native %v, call installed %v), due %v, %d sessions",
					when, sn.State(), sn.DeviceReleased(), sess.devReleased, f, sess.holder, sess.currentNative, sess.transportCall != nil && sess.transportCall.installed, pauseDue(), h.be.starts())
				return sn, f
			}
			// held is the pause standing behind the fence given, b's sink holding
			// the device and its native deadline due at d, the chain a then c with
			// no plan restored, and no session opened but the first.
			held := func(when string, fence ReleaseInfo, d time.Duration) {
				t.Helper()
				if sn, f := look(when); sn.State() != Paused || sn.DeviceReleased() || f != fence || sess.holder != b || !sess.currentNative || pauseDue() != d ||
					len(sess.chain) != 2 || sess.chain[1].entry != ids[2] || sess.chain[1].plan != nil || h.be.starts() != 1 {
					t.Fatalf("%s: %s, released %v, unconfirmed %+v, holder %d (native %v), due %v, %d in the chain, %d sessions; want paused, held, %+v, b native, due %v, a then c with no plan, one session",
						when, sn.State(), sn.DeviceReleased(), f, sess.holder, sess.currentNative, pauseDue(), len(sess.chain), h.be.starts(), fence, d)
				}
			}
			// kept installs b natively, which the owner refuses: the holder, its
			// class, the pause's sequence and deadline, the release and any fence
			// stay, and no call is marked installed.
			kept := func(what string) {
				t.Helper()
				holder, native, seq, due, sn := sess.holder, sess.currentNative, sess.pauseSeq, pauseDue(), h.snap()
				f, _ := sn.ReleaseUnconfirmed()
				install(b, &NativePlan{})
				if f2, _ := h.snap().ReleaseUnconfirmed(); sess.holder != holder || sess.currentNative != native || sess.pauseSeq != seq || pauseDue() != due ||
					h.snap().DeviceReleased() != sn.DeviceReleased() || f2 != f || sess.transportCall != nil && sess.transportCall.installed {
					t.Fatalf("%s: holder %d then %d (native %v), sequence %d then %d, due %v then %v, released %v, unconfirmed %+v; want each as it was, no call marked",
						what, holder, sess.holder, sess.currentNative, seq, sess.pauseSeq, due, pauseDue(), h.snap().DeviceReleased(), f2)
				}
			}
			// del deletes b's entry: the replacement Prepare after a names c, held.
			del := func() OccurrenceID {
				t.Helper()
				n := len(s.preparesAfter(a))
				h.must("delete b's entry", h.eng.Delete(bg, ids[1]))
				next := s.prepared(a, n+1)
				if next == nil || next.Entry != ids[2] || sess.index(b) >= 0 || h.be.starts() != 1 {
					t.Fatalf("b's entry deleted: the Prepare after a names %+v, b at %d in the chain, %d sessions; want c, none, one", next, sess.index(b), h.be.starts())
				}
				return next.ID
			}
			install(a, planA)
			var pause <-chan error
			if leaf == "pending_pause_refused" {
				pause = async(func() error { return h.eng.Pause(bg) })
			} else {
				h.must("pause A", h.eng.Pause(bg))
			}
			select {
			case A = <-origins:
			case <-time.After(*watchdog):
				t.Fatal("the Pause reached no hook")
			}
			switch leaf {
			case "base_plus_one":
				mark = h.appliedMark()
				h.must("delete b's entry", h.eng.Delete(bg, ids[1]))
				h.waitApplied("handled call prepare", mark)
				for i, o := range []OccurrenceID{oldB, b} {
					seq := sess.pauseSeq
					install(o, nil)
					if want := []OccurrenceID{a, b}[i]; sess.holder != want || sess.currentNative || (sess.pauseSeq > seq) != (i == 1) {
						t.Fatalf("the installation of %d, base+%d: holder %d (native %v), sequence %d then %d; want %d, a deadline armed for base+1 alone",
							o, i, sess.holder, sess.currentNative, seq, sess.pauseSeq, want)
					}
				}
			case "redundant_expiry_after_fence":
				mark = h.appliedMark()
				h.must("delete b's entry", h.eng.Delete(bg, ids[1]))
				h.waitApplied("handled call prepare", mark)
				at(62 * time.Second)
				install(b, nil)
				fence, _ := h.snap().ReleaseUnconfirmed()
				gen, pt := h.snap().Generation(), sess.pauseTimer
				if !fence.Since.Equal(t0.Add(62*time.Second)) || pauseDue() != 124*time.Second {
					t.Fatalf("b installed past a's deadline: unconfirmed %+v, due %v; want the fence at 62s, b due at 124s", fence, pauseDue())
				}
				h.handled("handled pause overdue", func() { h.clk.Advance(62 * time.Second) })
				h.clk.mu.Lock()
				fired := pt.(*fakeTimer).fired
				h.clk.mu.Unlock()
				if f, _ := h.snap().ReleaseUnconfirmed(); !fired || f != fence || h.snap().Generation() != gen {
					t.Fatalf("b's expiry at 124s behind the fence: fired %v, unconfirmed %+v, generation %v then %v; want fired, %+v, the generation as it was",
						fired, f, gen, h.snap().Generation(), fence)
				}
			case "pending_pause_refused":
				del()
				kept("b's native installation during the Pause")
				release(0)
				pz.open()
				h.must("pause A", h.result("pause", pause))
				look("the Pause answered after a release of no sink")
				kept("b's native installation once the Pause answered")
				prep.open()
			default:
				between, from := leaf == "next_between" || leaf == "playid_between", 5*time.Second
				if between {
					from = 31 * time.Second
				}
				at(from)
				var refusal error
				if leaf == "resume_refused_deadline" {
					refusal = errors.New("the device is busy")
				}
				tmA, _ := sess.pauseTimer.(*fakeTimer)
				resume, play := heldResume(h, refusal)
				var fence ReleaseInfo
				if between {
					h.handled("handled pause overdue", func() { h.clk.Advance(time.Second) })
					if fence, _ = h.snap().ReleaseUnconfirmed(); !fence.Paused || fence.Session != s.id {
						t.Fatalf("at 32s, past a's deadline: unconfirmed %+v; want the pause's fence", fence)
					}
				}
				c := del()
				install(b, &NativePlan{})
				release(0)
				look("b installed natively, then a release of no sink")
				switch leaf {
				case "resume_answers_late":
					held("during the Resume", ReleaseInfo{}, 37*time.Second)
					resume.open()
					h.must("the Resume", h.result("play", play))
					if sn, f := look("the Resume answered"); sn.State() != Playing || sn.DeviceReleased() || f != (ReleaseInfo{}) || pauseDue() != -1 || h.be.starts() != 1 {
						t.Fatalf("the Resume answered: %s, released %v, unconfirmed %+v, due %v, %d sessions; want playing, held, unfenced, none due, one", sn.State(), sn.DeviceReleased(), f, pauseDue(), h.be.starts())
					}
					prep.open()
				case "resume_times_out":
					m := h.appliedMark()
					h.clk.Advance(2 * time.Second)
					h.waitApplied("handled call prepare expired", m)
					h.refused("the Resume past its deadline", h.result("play", play), ReasonTimeout)
					if sn, f := look("the Resume expired"); sn.State() != Releasing || f != (ReleaseInfo{}) || pauseDue() != -1 || h.be.starts() != 1 {
						t.Fatalf("the Resume expired: %s, unconfirmed %+v, due %v, %d sessions; want releasing, unfenced, none due, one", sn.State(), f, pauseDue(), h.be.starts())
					}
					rel.open()
					h.waitSnap("the release acknowledged", func(sn *Snapshot) bool { return sn.State() == Stopped })
					if n := h.be.starts(); n != 1 {
						t.Fatalf("%d sessions after the release; want one", n)
					}
				case "resume_refused_deadline":
					resume.open()
					if err := h.result("play", play); ReasonOf(err) != ReasonBackend || h.snap().State() != Paused {
						t.Fatalf("the refused Resume answered %v in %s; want the backend's refusal, paused", err, h.snap().State())
					}
					m := h.appliedMark()
					prep.open()
					h.waitApplied("handled call prepare", m)
					at(37*time.Second - time.Millisecond)
					held("at 36.999s, the Resume refused", ReleaseInfo{}, 37*time.Second)
					at(37 * time.Second)
					if fence, _ = h.snap().ReleaseUnconfirmed(); !fence.Paused || fence.Session != s.id || !fence.Since.Equal(t0.Add(37*time.Second)) {
						t.Fatalf("at 37s: unconfirmed %+v; want the pause's fence since 37s", fence)
					}
					gen := h.snap().Generation()
					h.handled("handled pause overdue", tmA.f)
					if f, _ := h.snap().ReleaseUnconfirmed(); f != fence || h.snap().Generation() != gen {
						t.Fatalf("a's stopped expiry behind b's fence: unconfirmed %+v, generation %v then %v; want %+v, as it was", f, gen, h.snap().Generation(), fence)
					}
					// The playback stack now sends this release for b's revoked sink
					// once its teardown ends clean (TestNativeIntegrationPausedRevoked).
					release(b)
					if sn, f := look("b's release past its deadline"); !sn.DeviceReleased() || f != (ReleaseInfo{}) {
						t.Fatalf("b's release past its deadline: released %v, unconfirmed %+v; want released, unfenced", sn.DeviceReleased(), f)
					}
				case "next_between", "playid_between":
					op, cmd := "next", func() error { return h.eng.Next(bg) }
					if leaf == "playid_between" {
						op, cmd = "play id", func() error { return h.eng.PlayID(bg, ids[2]) }
					}
					for _, confirmed := range []bool{false, true} {
						m := h.appliedMark()
						answer := async(cmd)
						h.waitApplied(op, m)
						if !confirmed {
							held(op+" past a's deadline", fence, 64*time.Second)
							h.refused(op+" behind the fence", h.result(op, answer), ReasonReleaseUnconfirmed)
							release(b)
							continue
						}
						if sn := h.snap(); sn.State() != Releasing || h.be.starts() != 1 {
							t.Fatalf("%s once b's release is confirmed: %s, %d sessions; want releasing, one until the release is acknowledged", op, sn.State(), h.be.starts())
						}
						rel.open()
						h.must(op+" once b's release is confirmed", h.result(op, answer))
					}
				case "pcm_predecessor":
					m := h.appliedMark()
					prep.open()
					h.waitApplied("handled call prepare", m)
					resume.open()
					h.must("the Resume", h.result("play", play))
					h.handled("handled submitted", func() { s.submitted(c) })
					if d := s.prepared(c, 1); d == nil || d.Entry != ids[3] || h.eng.occurrenceBudget.Used() != 0 {
						t.Fatalf("after c, the Prepare names %+v with %d charged; want d, none", d, h.eng.occurrenceBudget.Used())
					}
					next := async(func() error { return h.eng.Next(bg) })
					var r ReleaseRequest
					select {
					case r = <-rec.requests:
					case <-time.After(*watchdog):
						t.Fatal("the Next asked for no release")
					}
					if r != (ReleaseRequest{Token: ReleaseToken{Session: s.id}, Mode: ReleaseImmediate}) || sess.retiring != nil || h.be.starts() != 1 {
						t.Fatalf("the Next's release: %+v (retiring %v), %d sessions; want the plain Release, nothing retiring, one", r, sess.retiring != nil, h.be.starts())
					}
					rel.open()
					h.must("the Next", h.result("next", next))
				}
			}
		})
	}
}
