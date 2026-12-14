package alsapcm_test

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/player/decode"
	"github.com/acoseac/1-bit-bridge/internal/player/dsdstate"
	"github.com/acoseac/1-bit-bridge/internal/player/engine"
	"github.com/acoseac/1-bit-bridge/internal/player/format"
	"github.com/acoseac/1-bit-bridge/internal/player/playback"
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
// native DSD of 2 s, a Start built as a play at 1 s builds it, given its
// whole run from its first byte, the DSD path reading no FromSeconds.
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
		const dsdRate = playbacktest.DSD64
		d := newDSDDirect(t, playbacktest.ChoiceState(dsdstate.ModeNative), nil)
		d.k.Free()
		d.files.add("x", dsd(dsdRate, 2))
		if err := d.be.Start(bg, engine.StartRequest{Session: 1, First: occurrence(101, 1, "x"), FromSeconds: 1,
			Options: engine.SessionOptions{PauseRelease: time.Second}, Events: nativeRecEvents{&recEvents{r: d.rec, next: nopEvents{}}}}); err != nil {
			t.Fatalf("a native start at 1 s: %v", err)
		}
		d.playOut()
		runs := runsOf(t, d.k, false)
		if len(runs) != 1 {
			t.Fatalf("the device was opened %d times, want once", len(runs))
		}
		sameRun(t, "a native start at 1 s", runs[0], playedFrom(dsdCanon(dsdRate, 2, fill), int64(2*dsdRate), 0, dsdRate, 4))
		d.files.allClosed(t)
	})
}

// flacCutInItsFirstFrame is a FLAC at 44.1 kHz whose STREAMINFO declares
// 60 s and whose file ends 64 bytes into its first frame: its decoder opens
// on the header alone and refuses a read at any frame, the seek's forward
// scan and the read at frame 0 alike (B1009 round 2).
func flacCutInItsFirstFrame(t *testing.T) []byte {
	t.Helper()
	b := flacOf(t, 44100, 16, pattern(1, 4096, 16))
	// fLaC, STREAMINFO's block header and its 34 bytes, then the first
	// frame's sync code; the total is the low 36 bits of the body's bytes 10
	// to 17.
	if len(b) < 42+64 || b[42] != 0xFF || b[43]&^1 != 0xF8 {
		t.Fatal("the encoder's FLAC does not start its first frame right after STREAMINFO")
	}
	binary.BigEndian.PutUint64(b[18:26], binary.BigEndian.Uint64(b[18:26])&^(1<<36-1)|60*44100)
	return b[:42+64]
}

// TestAPlayAtAPositionFrameZeroAlsoRefusesIsSkipped pins B1009's round 2: a
// play at 30 s of content its decoder refuses at 30 s and at frame 0, queued
// before a playable b, is refused as a play from its start refuses it, and
// skipped, as a PlayID skipped it before B1009 (A4, that content played with
// no position, the preservation): a FLAC cut in its first frame, whose seek's
// forward scan fails (A1), and a WAV declaring 60 s that holds no sample,
// whose seek succeeds and whose reads at 30 s and at 0 fail (A2). b plays
// whole from its frame 0, the device opened once, and the play at 30 s
// answers seek_unavailable as b starts.
func TestAPlayAtAPositionFrameZeroAlsoRefusesIsSkipped(t *testing.T) {
	const rate = 44100
	for _, c := range []struct {
		name    string
		data    func(t *testing.T) []byte
		seconds int64
		want    engine.Reason
	}{
		{"A1 a flac cut in its first frame", flacCutInItsFirstFrame, 30, engine.ReasonSeekUnavailable},
		{"A2 a wav of 60 s holding nothing", func(*testing.T) []byte { return wavFormat(1, rate, 16, 60*rate, nil) }, 30, engine.ReasonSeekUnavailable},
		{"A4 preservation the flac with no position", flacCutInItsFirstFrame, 0, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			b := pattern(2, rate, 16)
			r.files.add("a", c.data(t))
			r.files.add("b", wav(rate, 16, b))
			ids := r.insert("a", "b")
			r.k.Free()
			if why, err := r.playAt(ids[0], c.seconds); err != nil || why != c.want {
				t.Fatalf("a play at %d s answered %v, %q; want nil, %q", c.seconds, err, why, c.want)
			}
			s := r.waitStopped(engine.ReasonEndOfQueue)
			if sk, ok := s.Skips()[ids[0]]; !ok || sk.Reason != engine.Reason(decode.ReasonTruncated) {
				t.Errorf("a's skip %+v (%v); want one for %s", sk, ok, decode.ReasonTruncated)
			}
			if v, got := r.k.View(), unpack(t, r.k.Given(), format.S16LE, 16); v.Opens != 1 || !slices.Equal(got, b) {
				t.Errorf("%d opens, the DAC given %d samples; want one, b's %d from its frame 0", v.Opens, len(got), len(b))
			}
		})
	}
}

// TestAPlayAtAPositionWhoseFrameZeroReadsStillFailsItsStart pins the limit
// B1009's round 2 keeps, the same before and after it: a WAV declaring 60 s
// that holds its first 4,096 frames alone, played at 30 s, where nothing
// follows the frame and frame 0 reads, fails its Start with the target's
// words, as at round 1: the queue stops on the entry, nothing is skipped, and
// the device never opens.
func TestAPlayAtAPositionWhoseFrameZeroReadsStillFailsItsStart(t *testing.T) {
	const rate = 44100
	r := newRig(t)
	r.files.add("a", wavFormat(1, rate, 16, 60*rate, pattern(1, 4096, 16)))
	r.files.add("b", wav(rate, 16, pattern(2, rate, 16)))
	ids := r.insert("a", "b")
	if _, err := r.playAt(ids[0], 30); engine.ReasonOf(err) != engine.ReasonBackend {
		t.Fatalf("a play at 30 s answered %v; want the backend's failure", err)
	}
	s := r.waitStopped(engine.ReasonBackend)
	if d := s.LastStop().Detail; !strings.Contains(d, fmt.Sprintf("nothing of the content follows frame %d", 30*rate)) || len(s.Skips()) != 0 || r.k.View().Opens != 0 {
		t.Errorf("the stop %q, skips %+v, %d opens; want the target's words, none and none", d, s.Skips(), r.k.View().Opens)
	}
}

// TestASeeksContinuationKeepsItsTargetsFailure pins the guard of B1009's
// round 2, the same before and after it: a seek's continuation (its From and
// its mark) over the FLAC cut in its first frame fails its Start with the
// target's words, never with the frame-zero read's refusal: no
// *engine.Unplayable, so the engine skips nothing, and the device never opens.
func TestASeeksContinuationKeepsItsTargetsFailure(t *testing.T) {
	const rate = 44100
	d := newDirect(t, nil)
	d.files.add("x", flacCutInItsFirstFrame(t))
	err := d.be.Start(bg, engine.StartRequest{Session: 1, First: occurrence(101, 1, "x"), From: 30 * rate,
		Seek: engine.SeekMark{Kind: engine.KindPCM, RateHz: rate}, Options: engine.SessionOptions{PauseRelease: time.Second, DSD: "off"},
		Events: &recEvents{r: d.rec, next: nopEvents{}}})
	d.release(1)
	var u *engine.Unplayable
	if err == nil || errors.As(err, &u) || !strings.Contains(err.Error(), fmt.Sprintf("could not be positioned at frame %d", 30*rate)) {
		t.Fatalf("a seek's continuation from 30 s: %v; want the target's words and no refusal", err)
	}
	if v := d.k.View(); v.Opens != 0 {
		t.Errorf("the device was opened %d times", v.Opens)
	}
	d.files.allClosed(t)
}

// cancelAt ends the open's context at its read from byte at, then counts byte 0's reads: decoder opens.
type cancelAt struct {
	s      string
	at     int64
	cancel context.CancelFunc
	ended  atomic.Bool
	probes atomic.Int32
}

func (c *cancelAt) Open(context.Context, engine.Reference) (playback.Content, error) {
	return playback.Content{Data: c, Size: int64(len(c.s))}, nil
}

func (c *cancelAt) ReadAt(p []byte, off int64) (int, error) {
	if off == 0 && c.ended.Load() {
		c.probes.Add(1)
	}
	if off >= c.at && c.ended.CompareAndSwap(false, true) {
		c.cancel()
	}
	return strings.NewReader(c.s).ReadAt(p, off)
}

// TestACancelledPlayAtAPositionReopensNothing pins B1009's play at 2 s whose
// context ends in its open's FLAC scan to the target or WAV read there: the
// Start is refused for the cancellation, and no decoder opens again.
func TestACancelledPlayAtAPositionReopensNothing(t *testing.T) {
	for _, c := range []struct {
		name string
		data func(t *testing.T) []byte
		at   int64
	}{
		{"during the target seek", func(t *testing.T) []byte { return flacOf(t, 44100, 16, pattern(1, 4*44100, 16)) }, 64 << 10},
		{"during the target read", func(*testing.T) []byte { return wav(44100, 16, pattern(1, 4*44100, 16)) }, 300 << 10},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(bg)
			defer cancel()
			res := &cancelAt{s: string(c.data(t)), at: c.at, cancel: cancel}
			d := newDirectWith(t, nil, func(cfg *playback.Config) { cfg.Resolver = res })
			err := d.be.Start(ctx, engine.StartRequest{Session: 1, First: occurrence(101, 1, "x"), FromSeconds: 2,
				Options: engine.SessionOptions{PauseRelease: time.Second, DSD: "off"}, Events: &recEvents{r: d.rec, next: nopEvents{}}})
			d.release(1)
			if n := res.probes.Load(); n != 0 || !res.ended.Load() {
				t.Errorf("the content's first byte was read %d times after the cancellation (cancelled %v); want none, cancelled", n, res.ended.Load())
			}
			var u *engine.Unplayable
			if !errors.As(err, &u) || u.Reason != engine.ReasonMissing || !strings.HasPrefix(u.Detail, "the open was cancelled") {
				t.Errorf("the Start: %v; want refused for the cancellation", err)
			}
		})
	}
}
