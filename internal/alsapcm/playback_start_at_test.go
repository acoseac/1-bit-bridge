package alsapcm_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/player/dsdstate"
	"github.com/acoseac/1-bit-bridge/internal/player/engine"
	"github.com/acoseac/1-bit-bridge/internal/player/format"
	"github.com/acoseac/1-bit-bridge/internal/player/playback/playbacktest"
)

// A play at a position (B1009) through the engine's Run, the player's backend
// and the sink: PlayIDAt starts one session, From 0 and no mark, whose open
// positions PCM of known length at the frame engine.StartFrame gives on the
// Details it reports, the device opened once, and starts anything else from
// its start.

// playAt is PlayIDAt(id, seconds) within the watchdog.
func (r *rig) playAt(id uint32, seconds int64) (engine.Reason, error) {
	ctx, cancel := within()
	defer cancel()
	return r.eng.PlayIDAt(ctx, id, seconds)
}

// TestPlaybackStartsAtItsPositionInOneOpen pins a play at 2 s of a 4 s track
// at 44.1 kHz, in each container the engine seeks in by the second: it
// answers that the position was taken, its start's From is 0, the device is
// opened once, every frame the DAC is given is the track's from frame 88,200,
// and the position is 88,200 plus what the DAC has played.
func TestPlaybackStartsAtItsPositionInOneOpen(t *testing.T) {
	const rate = 44100
	for _, c := range seekContainers {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			a := pattern(1, 4*rate, 16)
			tail := a[2*2*rate:]
			r.files.add("a", c.of(t, rate, a))
			ids := r.insert("a")
			if why, err := r.playAt(ids[0], 2); err != nil || why != "" {
				t.Fatalf("a play at 2 s answered %v, %q; want nil, \"\"", err, why)
			}
			if s := r.waitCall("the start", func(k call) bool { return k.kind == "start" }); s.at != 0 || s.seek != (engine.SeekMark{}) {
				t.Fatalf("the start was from frame %d marked %+v; want 0, no mark", s.at, s.seek)
			}
			r.k.Await(t, "the writer to fill the hardware buffer and wait on the DAC", runningAndWaiting)
			if got := unpack(t, r.k.Given(), format.S16LE, 16); len(got) == 0 || !slices.Equal(got, tail[:min(len(got), len(tail))]) {
				t.Fatalf("the DAC was first given %d samples, not the track's from 2 s", len(got))
			}
			r.k.Play(t, 100*time.Millisecond)
			r.tick()
			played := int64(r.k.View().Consumed)
			r.waitSnap("the position past 2 s", func(s *engine.Snapshot) bool { return s.Position().Frames == 2*rate+played })
			r.k.Free()
			r.waitStopped(engine.ReasonEndOfQueue)
			if v := r.k.View(); v.Opens != 1 {
				t.Fatalf("%d opens; want one", v.Opens)
			}
			if got := unpack(t, r.k.Given(), format.S16LE, 16); !slices.Equal(got, tail) {
				t.Errorf("the DAC was given %d samples, not exactly the %d of the track from 2 s", len(got), len(tail))
			}
		})
	}
}

// TestPlaybackStartsAPositionItCannotTakeFromItsStart pins a position the
// content does not take: PCM of 4 s at 4 s, its exact end, and at 5 s,
// answered seek_out_of_range, opened once and played whole from frame 0; and
// native DSD, a Start built as a play at 2 s builds it, given its run from
// its first byte, the DSD path reading no FromSeconds.
func TestPlaybackStartsAPositionItCannotTakeFromItsStart(t *testing.T) {
	const rate = 44100
	for _, seconds := range []int64{4, 5} {
		t.Run(fmt.Sprintf("pcm at %d s", seconds), func(t *testing.T) {
			r := newRig(t)
			a := pattern(1, 4*rate, 16)
			r.files.add("a", wav(rate, 16, a))
			ids := r.insert("a")
			r.k.Free()
			if why, err := r.playAt(ids[0], seconds); err != nil || why != engine.ReasonSeekOutOfRange {
				t.Errorf("a play at %d s of 4 s answered %v, %q; want nil, %q", seconds, err, why, engine.ReasonSeekOutOfRange)
			}
			r.waitStopped(engine.ReasonEndOfQueue)
			if v, got := r.k.View(), unpack(t, r.k.Given(), format.S16LE, 16); v.Opens != 1 || !slices.Equal(got, a) {
				t.Errorf("%d opens, the DAC given %d samples; want one, the whole track's %d", v.Opens, len(got), len(a))
			}
		})
	}
	t.Run("native", func(t *testing.T) {
		g := dsdGoldensThatPlay(t)[0]
		d := newDSDDirect(t, playbacktest.ChoiceState(dsdstate.ModeNative), nil)
		d.k.Free()
		d.files.add("x", g.data)
		if err := d.be.Start(bg, engine.StartRequest{Session: 1, First: occurrence(101, 1, "x"), FromSeconds: 2,
			Options: engine.SessionOptions{PauseRelease: time.Second}, Events: nativeRecEvents{&recEvents{r: d.rec, next: nopEvents{}}}}); err != nil {
			t.Fatalf("a native start at 2 s: %v", err)
		}
		d.playOut()
		runs := runsOf(t, d.k, false)
		if len(runs) != 1 {
			t.Fatalf("the device was opened %d times, want once", len(runs))
		}
		sameRun(t, "a native start at 2 s", runs[0], playedFrom(g.canon, g.bits, 0, g.rate, 4))
		d.files.allClosed(t)
	})
}
