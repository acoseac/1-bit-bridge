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

// TestPlaybackHoldsAnAligningNativeSinkForALaterPause pins a pause the
// session takes with no device while the producer aligns the next
// transport's native DSD or DoP sink with the session's pause (B1228). A,
// the pause b's sink opened into, is the producer's Pause to b; a Play and a
// pause B meanwhile find no device, and the sink holds its device until 30 s
// after B, the last pause the session took, wherever B meets A: before A's
// Pause stamps its instant (main let the device go 30 s after that Pause
// ran), after it (main: 30 s after A), or with b's writer at its clock read
// at A's due (main: at A's due). The producer's call is held (SinkCall)
// before its command or at its answer until B is taken; the pause release
// is 30 s on both sides of the session, and its timer never fires: before
// A's stamp every arm the session makes through Config.AfterFunc is checked
// (B1262), each a 30 s release arm: one armed at A and stopped by the Play,
// one armed at B and stopped as b is installed into B's pause, and no other
// once b's release is reported. In the
// Resume window (B1255), B comes once the producer's Resume of b for the
// Play is held before its command: an activation 25 s after B finds b's node
// open (main closed it at A's due and the activation reopened it), and one
// 35 s after B reopens it, closed at B's due; the producer's Pause after the
// activation and a later pause C each hold it 30 s.
func TestPlaybackHoldsAnAligningNativeSinkForALaterPause(t *testing.T) {
	const (
		before = iota + 1 // the call held before its command runs
		answer            // the call held at its answer, the command run
	)
	for _, tr := range []struct{ name, mode string }{{"native", dsdstate.ModeNative}, {"dop", dsdstate.ModeDoP}} {
		t.Run(tr.name, func(t *testing.T) {
			for _, row := range []string{"before A's stamp", "after A's stamp", "at A's due reading", "in the Resume window"} {
				run := func(t *testing.T, name string, after time.Duration) {
					rel := &releaseArms{}
					var armed atomic.Int32
					opening, opened, installed := make(chan struct{}), make(chan struct{}), make(chan struct{})
					callHeld, callGo := make(chan func(), 3), make(chan struct{}) // each held call's own gate; callGo every one's
					var openOnce, openGo, goOnce, installOnce sync.Once
					hold := func() {
						g := make(chan struct{})
						callHeld <- func() { close(g) }
						select {
						case <-g:
						case <-callGo:
						}
					}
					d := newDSDRig(t, playbacktest.ChoiceState(tr.mode), func(o *rigOptions) {
						o.pauseRelease, o.afterFunc = 30*time.Second, rel.afterFunc
						o.seams = &playback.Seams{SinkCall: func(context.Context) func(error) {
							switch armed.Swap(0) {
							case before:
								hold()
							case answer:
								return func(error) { hold() }
							}
							return nil
						}}
						o.installed = func(n playback.Note) {
							if k := n.Transport.Kind; k == format.KindNativeDSD || k == format.KindDoP {
								installOnce.Do(func() { close(installed) })
							}
						}
					})
					var b *alsapcm.DSDSink
					d.mu.Lock()
					d.openNative = func(ctx context.Context, c alsapcm.DSDConfig) (*alsapcm.DSDSink, error) {
						s, err := d.k.OpenNativeSink(ctx, c)
						if err == nil {
							openOnce.Do(func() { b = s; close(opening); <-opened })
						}
						return s, err
					}
					d.mu.Unlock()
					letOpen := func() { openGo.Do(func() { close(opened) }) }
					letCall := func() { goOnce.Do(func() { close(callGo) }) }
					var unparks []func()
					t.Cleanup(func() {
						for _, u := range unparks {
							u()
						}
						letOpen()
						letCall()
					})
					pause := func(which string) {
						t.Helper()
						if err := d.eng.Pause(bg); err != nil {
							t.Fatalf("pause %s: %v", which, err)
						}
						d.waitSnap("paused", func(s *engine.Snapshot) bool { return s.State() == engine.Paused })
					}
					// arms checks, in the row before A's stamp alone (B1262), every
					// arm the session has made through Config.AfterFunc so far: each
					// must be a 30 s release arm, in order, its stop called the times
					// stops gives (0 for a live arm). It reads one snapshot right after
					// the event that orders it, never waiting.
					arms := func(check string, stops ...int) {
						t.Helper()
						if row != "before A's stamp" {
							return
						}
						want := make([]releaseArm, len(stops))
						for i, n := range stops {
							want[i] = releaseArm{Duration: 30 * time.Second, Stops: n}
						}
						if all := rel.snapshot(); !slices.Equal(all, want) {
							t.Fatalf("%s, check %s: the session's arms through Config.AfterFunc are %+v, want %+v", name, check, all, want)
						}
					}
					d.files.add("a", wav(44100, 16, pattern(1, 1000, 16)))
					d.files.add("b", dsd(playbacktest.DSD64, 0.5))
					d.insert("a", "b")
					d.play()
					d.k.Await(t, "a's sink to play out its last frames", func(v alsapcm.KernelView) bool { return v.Drains == 1 && v.Starved })
					d.k.Free()
					receiveIn(t, opening, "b's sink to open, a's drained and closed")
					pause("A") // b's open under way: no device
					arms("(i), at A", 0)
					d.k.Hold()
					mode, due := int32(answer), 30*time.Second
					if row == "before A's stamp" {
						mode, due = before, 25*time.Second
					}
					armed.Store(mode)
					letOpen()
					let := receiveIn(t, callHeld, "the producer's call aligning b's sink with A, held")
					if got := b.Position().Paused; got != (mode == answer) {
						t.Fatalf("b's sink paused %v at the held call; want the call's command run %v", got, mode == answer)
					}
					starved := func(v alsapcm.KernelView) bool { return v.Starved }
					closedOrStarved := func(v alsapcm.KernelView) bool { return !v.Open || v.Starved }
					reopens := map[bool]int{true: 1}[after > 30*time.Second] // B's due before the activation
					playThenPauseB := func() {
						t.Helper()
						if err := d.eng.Play(bg); err != nil {
							t.Fatalf("Play before B: %v", err)
						}
						d.waitSnap("playing", func(s *engine.Snapshot) bool { return s.State() == engine.Playing })
						pause("B")
					}
					switch row {
					case "before A's stamp":
						d.k.AdvanceUnwatched(10 * time.Second)
						if err := d.eng.Play(bg); err != nil {
							t.Fatalf("Play before B: %v", err)
						}
						d.waitSnap("playing", func(s *engine.Snapshot) bool { return s.State() == engine.Playing })
						arms("(ii), at the Play", 1)
						pause("B") // at T+10: due T+40
						arms("(iii), at B", 1, 0)
						d.k.AdvanceUnwatched(5 * time.Second)
					case "after A's stamp":
						d.k.Await(t, "b's writer holding A", starved)
						d.k.AdvanceUnwatched(10 * time.Second)
						playThenPauseB() // at T+10: due T+40
					case "at A's due reading":
						d.k.Await(t, "b's writer holding A", starved)
						parked, release := d.k.ParkClockReadAfter(30 * time.Second)
						unparks = append(unparks, release)
						d.k.Grant(30 * time.Second)
						receiveIn(t, parked, "b's writer at its first clock read at A's due")
						playThenPauseB() // at T+30: due T+60
						release()
					case "in the Resume window": // T: A's stamp, b's Pause run
						d.k.Await(t, "b's writer holding A", starved)
						d.k.AdvanceUnwatched(5 * time.Second)
						if err := d.eng.Play(bg); err != nil {
							t.Fatalf("%s: the Play: %v", name, err)
						}
						d.waitSnap("playing", func(s *engine.Snapshot) bool { return s.State() == engine.Playing })
						armed.Store(before)
						let()
						resume := receiveIn(t, callHeld, "the producer's Resume aligning b with the Play, held before its command")
						if !b.Position().Paused {
							t.Fatalf("%s: b's sink not paused at the held Resume", name)
						}
						d.k.AdvanceUnwatched(5 * time.Second)
						pause("B") // at T+10, no device: due T+40
						d.k.Await(t, "b's writer holding B", starved)
						view := func(at string, open bool, closes int) {
							t.Helper()
							d.k.Await(t, "b's writer holding B, or b's node closed", closedOrStarved)
							if v := d.k.View(); v.Open != open || v.Closes != closes {
								t.Fatalf("%s, %s: node open %v, %d opens and %d closes; want open %v, %d closes", name, at, v.Open, v.Opens, v.Closes, open, closes)
							}
						}
						if reopens == 0 {
							d.k.Grant(after)
							view("at T+35, past A's due", true, 1)
							d.k.Revoke()
						} else {
							d.k.Grant(30*time.Second - time.Millisecond)
							view("at T+40 less 1 ms", true, 1)
							d.k.Grant(time.Millisecond)
							view("at T+40, B's due", false, 2)
							waitOn(t, "b's sink to let its device go at B's due", b.Changed, func() bool { return b.Position().Released })
							d.k.Revoke()
							d.k.AdvanceUnwatched(5 * time.Second) // to T+45
						}
						armed.Store(before)
						resume()
						receiveIn(t, callHeld, "the producer's Pause after the activation, held before its command")
						if p, v := b.Position(), d.k.View(); p.Paused || p.Released || !v.Open || v.Opens != 2+reopens {
							t.Fatalf("%s, at the Pause after the activation: b paused %v, released %v, node open %v, %d opens and %d closes; want it open, %d opens", name, p.Paused, p.Released, v.Open, v.Opens, v.Closes, 2+reopens)
						}
					}
					letCall()
					receiveIn(t, installed, "b's sink installed in the session's pause")
					arms("(iv), at b's install", 1, 1)
					for i, grant := range []time.Duration{0, due - time.Millisecond, time.Millisecond} {
						if grant > 0 {
							d.k.Grant(grant)
						}
						d.k.Await(t, "b's writer holding its pause, or b's node closed", func(v alsapcm.KernelView) bool { return !v.Open || v.Starved })
						switch v := d.k.View(); {
						case i < 2 && !v.Open:
							t.Fatalf("%s, check %d: b's node was closed (%d opens, %d closes) before the due of the last pause the session took", name, i+1, v.Opens, v.Closes)
						case i == 2 && v.Open:
							t.Fatalf("%s, check 3: b's node held past its due (%d opens, %d closes)", name, v.Opens, v.Closes)
						case i < 2 && count(d.rec.events(), "device released", 0) != 0:
							t.Fatalf("%s, check %d: a release was reported while b's sink held the device (%d opens, %d closes)", name, i+1, v.Opens, v.Closes)
						}
					}
					waitOn(t, "b's sink to let its device go", b.Changed, func() bool { return b.Position().Released })
					d.tick()
					waitOn(t, "the session to report b's release", d.rec.ch, func() bool { return count(d.rec.events(), "device released", 0) > 0 })
					if n := count(d.rec.events(), "device released", 0); n != 1 {
						t.Errorf("DeviceReleased %d times, want once", n)
					}
					arms("(v), at b's release", 1, 1)
					if after > 0 { // a later Play and pause C, with b current
						if err := d.eng.Play(bg); err != nil {
							t.Fatalf("%s: the later Play: %v", name, err)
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
								t.Fatalf("%s, C check %d: node open %v, %d opens and %d closes; want open %v", name, i+1, v.Open, v.Opens, v.Closes, i == 0)
							}
						}
						waitOn(t, "b's sink to let its device go after C", b.Changed, func() bool { return b.Position().Released })
						d.tick()
						waitOn(t, "the session to report the release after C", d.rec.ch, func() bool { return count(d.rec.events(), "device released", 0) > 1 })
						if v, n := d.k.View(), count(d.rec.events(), "device released", 0); v.Opens != 3+reopens || v.Closes != 3+reopens || n != 2 {
							t.Fatalf("%s, in all: %d opens and %d closes, %d releases reported; want %d of each, two releases", name, v.Opens, v.Closes, n, 3+reopens)
						}
						return
					}
					if v := d.k.View(); v.Opens != 2 || v.Closes != 2 {
						t.Fatalf("%d opens and %d closes, want a's and b's, each closed once", v.Opens, v.Closes)
					}
				}
				if row != "in the Resume window" {
					t.Run(row, func(t *testing.T) { run(t, row, 0) })
					continue
				}
				t.Run(row, func(t *testing.T) {
					for _, c := range []struct {
						name  string
						after time.Duration
					}{{"the activation 25 s after B", 25 * time.Second}, {"the activation 35 s after B", 35 * time.Second}} {
						t.Run(c.name, func(t *testing.T) { run(t, row+", "+c.name, c.after) })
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
