package alsapcm_test

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/alsapcm"
	"github.com/acoseac/1-bit-bridge/internal/player/dsdstate"
	"github.com/acoseac/1-bit-bridge/internal/player/engine"
	"github.com/acoseac/1-bit-bridge/internal/player/format"
	"github.com/acoseac/1-bit-bridge/internal/player/playback"
	"github.com/acoseac/1-bit-bridge/internal/player/playback/playbacktest"
)

// TestPlaybackHoldsAnAligningNativeSinkForALaterPause pins the pause the next
// transport's native DSD or DoP sink b holds when the session pauses around
// its adoption (B1228, B1233): no command aligns b, and its adoption into a
// pause, or a pause while its decision is held, reaches it as HoldAgain, its
// 30 s on the sink's clock from then. "B before b's adoption": pause A while b
// opens, 10 s, a Play and pause B with no device, then the open let go,
// nothing moving the clock between: the adoption's stamp is B's instant, and
// b's node closes 30 s after B, never at A's due. "B on b undecided": b
// adopted with the session playing, its decision held, 10 s, then pause B:
// b is installed paused with no activation and no byte, its node closed 30 s
// after B; a later Play reopens it and pause C holds it 30 s more. The pause
// release is 30 s on both sides of the session, and its timer never fires.
// In "B before b's adoption" every arm the session makes through
// Config.AfterFunc is checked (B1262), each a 30 s release arm: one armed at
// A and stopped by the Play, one armed at B and stopped as b is installed
// into B's pause, and no other once b's release is reported.
func TestPlaybackHoldsAnAligningNativeSinkForALaterPause(t *testing.T) {
	for _, tr := range []struct{ name, mode string }{{"native", dsdstate.ModeNative}, {"dop", dsdstate.ModeDoP}} {
		t.Run(tr.name, func(t *testing.T) {
			for _, row := range []string{"B before b's adoption", "B on b undecided"} {
				t.Run(row, func(t *testing.T) {
					undecided, rel := row == "B on b undecided", &releaseArms{}
					var steps atomic.Int32
					opening, opened, installed, deciding, decided := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
					var openOnce, installOnce, decideOnce sync.Once
					letOpen, letDecide := sync.OnceFunc(func() { close(opened) }), sync.OnceFunc(func() { close(decided) })
					d := newDSDRig(t, playbacktest.ChoiceState(tr.mode), func(o *rigOptions) {
						o.pauseRelease, o.afterFunc = 30*time.Second, rel.afterFunc
						o.seams = &playback.Seams{
							Activating: func() {
								if undecided {
									decideOnce.Do(func() { close(deciding); <-decided })
								}
							},
							NativeActivate: func(_ engine.OccurrenceID, step string) {
								if step == "activate" || step == "resume" {
									steps.Add(1)
								}
							},
						}
						o.installed = func(n playback.Note) {
							if k := n.Transport.Kind; k == format.KindNativeDSD || k == format.KindDoP {
								installOnce.Do(func() { close(installed) })
							}
						}
					})
					t.Cleanup(func() { letOpen(); letDecide() })
					var b *alsapcm.DSDSink
					d.mu.Lock()
					d.openNative = func(ctx context.Context, c alsapcm.DSDConfig) (*alsapcm.DSDSink, error) {
						s, err := d.k.OpenNativeSink(ctx, c)
						if err == nil {
							openOnce.Do(func() {
								b = s
								close(opening)
								if !undecided {
									<-opened
								}
							})
						}
						return s, err
					}
					d.mu.Unlock()
					pause := func(which string) {
						t.Helper()
						if err := d.eng.Pause(bg); err != nil {
							t.Fatalf("pause %s: %v", which, err)
						}
						d.waitSnap("paused", func(s *engine.Snapshot) bool { return s.State() == engine.Paused })
					}
					// arms checks, in the row "B before b's adoption" alone (B1262), every
					// arm the session has made through Config.AfterFunc so far: each
					// must be a 30 s release arm, in order, its stop called the times
					// stops gives (0 for a live arm). It reads one snapshot right after
					// the event that orders it, never waiting.
					arms := func(check string, stops ...int) {
						t.Helper()
						if row != "B before b's adoption" {
							return
						}
						want := make([]releaseArm, len(stops))
						for i, n := range stops {
							want[i] = releaseArm{Duration: 30 * time.Second, Stops: n}
						}
						if all := rel.snapshot(); !slices.Equal(all, want) {
							t.Fatalf("%s, check %s: the session's arms through Config.AfterFunc are %+v, want %+v", row, check, all, want)
						}
					}
					d.files.add("a", wav(44100, 16, pattern(1, 1000, 16)))
					d.files.add("b", dsd(playbacktest.DSD64, 0.5))
					d.insert("a", "b")
					d.play()
					d.k.Await(t, "a's sink to play out its last frames", func(v alsapcm.KernelView) bool { return v.Drains == 1 && v.Starved })
					d.k.Free()
					receiveIn(t, opening, "b's sink to open, a's drained and closed")
					if undecided {
						receiveIn(t, deciding, "b's decision, held, the session playing")
						d.k.Hold()
						d.k.AdvanceUnwatched(10 * time.Second)
						pause("B") // at T+10, on b undecided: due T+40
						letDecide()
					} else {
						pause("A") // b's open under way: no device
						arms("(i), at A", 0)
						d.k.Hold()
						d.k.AdvanceUnwatched(10 * time.Second)
						if err := d.eng.Play(bg); err != nil {
							t.Fatalf("Play before B: %v", err)
						}
						d.waitSnap("playing", func(s *engine.Snapshot) bool { return s.State() == engine.Playing })
						arms("(ii), at the Play", 1)
						pause("B") // at T+10, no device: due T+40, nothing moving the clock before the adoption
						arms("(iii), at B", 1, 0)
						letOpen()
					}
					receiveIn(t, installed, "b's sink installed in the session's pause")
					arms("(iv), at b's install", 1, 1)
					if v := d.k.View(); undecided && !b.Position().Paused || v.GivenBytes != v.OpenAt[len(v.OpenAt)-1] || steps.Load() != 0 {
						t.Fatalf("%s: b installed paused %v, given %d bytes, %d activations; want it given nothing, none, and paused where undecided", row, b.Position().Paused, v.GivenBytes-v.OpenAt[len(v.OpenAt)-1], steps.Load())
					}
					starved := func(v alsapcm.KernelView) bool { return v.Starved }
					closedOrStarved := func(v alsapcm.KernelView) bool { return !v.Open || v.Starved }
					for i, grant := range []time.Duration{0, 30*time.Second - time.Millisecond, time.Millisecond} {
						if grant > 0 {
							d.k.Grant(grant)
						}
						d.k.Await(t, "b's writer holding its pause, or b's node closed", closedOrStarved)
						switch v := d.k.View(); {
						case i < 2 && !v.Open:
							t.Fatalf("%s, check %d: b's node was closed (%d opens, %d closes) before 30 s past B", row, i+1, v.Opens, v.Closes)
						case i == 2 && v.Open:
							t.Fatalf("%s, check 3: b's node held past B's due (%d opens, %d closes)", row, v.Opens, v.Closes)
						case i < 2 && count(d.rec.events(), "device released", 0) != 0:
							t.Fatalf("%s, check %d: a release was reported while b's sink held the device (%d opens, %d closes)", row, i+1, v.Opens, v.Closes)
						}
					}
					waitOn(t, "b's sink to let its device go", b.Changed, func() bool { return b.Position().Released })
					d.tick()
					waitOn(t, "the session to report b's release", d.rec.ch, func() bool { return count(d.rec.events(), "device released", 0) > 0 })
					if n := count(d.rec.events(), "device released", 0); n != 1 {
						t.Errorf("DeviceReleased %d times, want once", n)
					}
					arms("(v), at b's release", 1, 1)
					if undecided { // a later Play and pause C, with b current
						if err := d.eng.Play(bg); err != nil {
							t.Fatalf("%s: the later Play: %v", row, err)
						}
						d.waitSnap("playing", func(s *engine.Snapshot) bool { return s.State() == engine.Playing })
						d.files.fed(t, "b")
						d.k.Play(t, 50*time.Millisecond)
						pause("C")
						d.k.Await(t, "b's writer holding C", starved)
						for i, grant := range []time.Duration{30*time.Second - time.Millisecond, time.Millisecond} {
							d.k.Grant(grant)
							d.k.Await(t, "b's writer holding C, or b's node closed", closedOrStarved)
							if v := d.k.View(); v.Open != (i == 0) {
								t.Fatalf("%s, C check %d: node open %v, %d opens and %d closes; want open %v", row, i+1, v.Open, v.Opens, v.Closes, i == 0)
							}
						}
						waitOn(t, "b's sink to let its device go after C", b.Changed, func() bool { return b.Position().Released })
						d.tick()
						waitOn(t, "the session to report the release after C", d.rec.ch, func() bool { return count(d.rec.events(), "device released", 0) > 1 })
						if v, n := d.k.View(), count(d.rec.events(), "device released", 0); v.Opens != 3 || v.Closes != 3 || n != 2 {
							t.Fatalf("%s, in all: %d opens and %d closes, %d releases reported; want a's, b's and b's reopen, each closed once, two releases", row, v.Opens, v.Closes, n)
						}
						return
					}
					if v := d.k.View(); v.Opens != 2 || v.Closes != 2 {
						t.Fatalf("%d opens and %d closes, want a's and b's, each closed once", v.Opens, v.Closes)
					}
				})
			}
		})
	}
}

// releaseArms is the Config.AfterFunc of
// TestPlaybackHoldsAnAligningNativeSinkForALaterPause, the session's pause
// release timer (B1262): it keeps each arm's duration and the calls of its
// stop, under its lock, and never fires one.
type releaseArms struct {
	mu   sync.Mutex
	arms []releaseArm
}

// releaseArm is one arm: its duration and the times its stop was called.
type releaseArm struct {
	Duration time.Duration
	Stops    int
}

func (r *releaseArms) afterFunc(d time.Duration, _ func()) func() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	i := len(r.arms)
	r.arms = append(r.arms, releaseArm{Duration: d})
	return func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.arms[i].Stops++
		return true
	}
}

// snapshot is every arm so far, read in one hold of the lock.
func (r *releaseArms) snapshot() []releaseArm {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.arms)
}
