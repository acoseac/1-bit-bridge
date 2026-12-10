package alsapcm_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/bits"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/alsapcm"
	"github.com/acoseac/1-bit-bridge/internal/player/dacprofile"
	"github.com/acoseac/1-bit-bridge/internal/player/decode"
	"github.com/acoseac/1-bit-bridge/internal/player/dsdstate"
	"github.com/acoseac/1-bit-bridge/internal/player/engine"
	"github.com/acoseac/1-bit-bridge/internal/player/playback"
	"github.com/acoseac/1-bit-bridge/internal/player/playback/playbacktest"
)

// The seek within native DSD and DoP (B1275), through the backend alone and
// through the engine: a session started at a whole byte under a seek's mark
// (engine.StartRequest.Seek) gives the DAC the plan's prefill of 0x69, the
// content from that byte, bit for bit, and the plan's tail, and counts its
// position from there; the run a seek releases ends as a Stop's does, playing
// or paused: dropped with no tail, the DAC having played of it only what it
// had played when the release began (B1275 round 4).

// dsdGolden is a DSD golden that plays: its file's bytes, its one-bit rate,
// its bits a channel and its canonical content, pattern.bin's first bytes of
// each channel, bit 7 earliest (the goldens' README).
type dsdGolden struct {
	file  string
	data  []byte
	rate  int
	bits  int64
	canon [2][]byte
}

// dsdGoldensThatPlay are the DSD goldens' manifest's fixtures but its
// refusals.
func dsdGoldensThatPlay(t *testing.T) []dsdGolden {
	t.Helper()
	dir := filepath.Join("..", "player", "decode", "testdata", "dsd-goldens")
	var m struct {
		Pattern  string `json:"pattern_file"`
		Per      int    `json:"pattern_bytes_per_channel"`
		Fixtures []struct {
			File    string `json:"file"`
			Rate    int    `json:"bit_rate_hz"`
			Frames  int64  `json:"frames"`
			Bytes   int    `json:"bytes_per_channel"`
			Refusal string `json:"refusal"`
		} `json:"fixtures"`
	}
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	pattern, err := os.ReadFile(filepath.Join(dir, m.Pattern))
	if err != nil {
		t.Fatal(err)
	}
	var out []dsdGolden
	for _, f := range m.Fixtures {
		if f.Refusal != "" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, f.File))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, dsdGolden{file: f.File, data: data, rate: f.Rate, bits: f.Frames, canon: [2][]byte{pattern[:f.Bytes], pattern[m.Per : m.Per+f.Bytes]}})
	}
	if len(out) != 6 {
		t.Fatalf("%d DSD goldens play, want the manifest's six", len(out))
	}
	return out
}

// dsdWire reads what an open of the DAC was given back as each channel's
// canonical bytes: DSD_U32_BE frames, a left then a right big-endian word; or
// DoP's S32_LE frames, each channel's word 00, the later byte, the earlier
// byte and the frame's marker (the layout TestDoPBlockBoundary reads), whose
// markers it returns, one a frame, both channels' alike.
func dsdWire(t *testing.T, b []byte, dop bool) (planes [2][]byte, markers []byte) {
	t.Helper()
	if len(b)%8 != 0 {
		t.Fatalf("%d bytes given: no whole frames", len(b))
	}
	for f := 0; f < len(b); f += 8 {
		l, r := b[f:f+4], b[f+4:f+8]
		if !dop {
			planes[0], planes[1] = append(planes[0], l...), append(planes[1], r...)
			continue
		}
		if l[0] != 0 || r[0] != 0 || l[3] != r[3] {
			t.Fatalf("DoP frame %d is % x: want each channel's low byte 00 and one marker", f/8, b[f:f+8])
		}
		planes[0], planes[1] = append(planes[0], l[2], l[1]), append(planes[1], r[2], r[1])
		markers = append(markers, l[3])
	}
	return planes, markers
}

// dsdFrames is the plan's prefill and tail at rate in frames of w bytes a
// channel (4 for DSD_U32_BE, 2 for DoP): the profile's 1 ms and the
// policy's 100 ms, each rounded up to a whole frame.
func dsdFrames(rate, w int) (prefill, tail int) {
	fps := rate / (8 * w)
	return (fps + 999) / 1000, (fps + 9) / 10
}

// dsdRun is a run's channel as the DAC is given it: the prefill of 0x69,
// body, and the tail of 0x69 when tail.
func dsdRun(rate, w int, body []byte, tail bool) []byte {
	pre, tl := dsdFrames(rate, w)
	if !tail {
		tl = 0
	}
	return slices.Concat(bytes.Repeat([]byte{0x69}, pre*w), body, bytes.Repeat([]byte{0x69}, tl*w))
}

// fromByte is channel content c of n bits from bit at, a whole byte, to its
// end, as a sink given those bits pads them (DSDSink.Finish): a last
// partial byte's bits past the end 0x69's, then 0x69 to a whole frame of w
// bytes.
func fromByte(c []byte, n, at int64, w int) []byte {
	out := slices.Clone(c[at/8 : (n+7)/8])
	if k := n % 8; k != 0 {
		keep := byte(0xFF) << (8 - k)
		out[len(out)-1] = out[len(out)-1]&keep | 0x69&^keep
	}
	for len(out)%w != 0 {
		out = append(out, 0x69)
	}
	return out
}

// playedFrom is what a run that plays content c of n bits from bit at to its
// end carries: the prefill, the content padded, and the tail.
func playedFrom(c [2][]byte, n, at int64, rate, w int) [2][]byte {
	return [2][]byte{dsdRun(rate, w, fromByte(c[0], n, at, w), true), dsdRun(rate, w, fromByte(c[1], n, at, w), true)}
}

// cutFrom is what a run a release cut carries of content c from byte at: the
// prefill, the content's frames the kernel was given before the release (cut,
// the bytes markCut took, eight a stereo frame), and the tail when tail;
// nothing of the content past the cut.
func cutFrom(c [2][]byte, at int64, cut, rate, w int, tail bool) [2][]byte {
	pre, _ := dsdFrames(rate, w)
	k := (cut/8 - pre) * w
	return [2][]byte{dsdRun(rate, w, c[0][at:int(at)+k], tail), dsdRun(rate, w, c[1][at:int(at)+k], tail)}
}

// sameRun fails t unless each channel of got is want's.
func sameRun(t *testing.T, what string, got, want [2][]byte) {
	t.Helper()
	for ch := range 2 {
		if bytes.Equal(got[ch], want[ch]) {
			continue
		}
		at := 0
		for at < len(got[ch]) && at < len(want[ch]) && got[ch][at] == want[ch][at] {
			at++
		}
		t.Errorf("%s, channel %d: %d bytes, want %d; they first differ at byte %d: % x, want % x", what, ch, len(got[ch]), len(want[ch]), at,
			got[ch][at:min(at+8, len(got[ch]))], want[ch][at:min(at+8, len(want[ch]))])
	}
}

// runsOf is each open's run of k as each channel's canonical bytes
// (dsdWire), DoP's markers checked to run 05, FA from each open's first
// frame through its prefill, its content and its tail.
func runsOf(t *testing.T, k *alsapcm.FakeKernel, dop bool) [][2][]byte {
	t.Helper()
	v, given := k.View(), k.Given()
	var out [][2][]byte
	for i, at := range v.OpenAt {
		end := len(given)
		if i+1 < len(v.OpenAt) {
			end = v.OpenAt[i+1]
		}
		planes, markers := dsdWire(t, given[at:end], dop)
		for f, m := range markers {
			if want := [2]byte{0x05, 0xFA}[f%2]; m != want {
				t.Fatalf("open %d's frame %d has DoP marker %02x, want %02x: the markers alternate from 05", i+1, f, m, want)
			}
		}
		out = append(out, planes)
	}
	return out
}

// lastPosition is the last position reported for occurrence o.
func lastPosition(evs []event, o engine.OccurrenceID) engine.Position {
	var p engine.Position
	for _, e := range evs {
		if e.kind == "position" && e.pos.Occurrence == o {
			p = e.pos
		}
	}
	return p
}

// dsdMark is a seek's mark of DSD played native or as DoP at rate.
func dsdMark(rate int) engine.SeekMark { return engine.SeekMark{Kind: engine.KindDSD, RateHz: rate} }

// dsdDirect is direct with dsdRig's effective DSD policy: the test DAC known
// to the profile database with a prefill of 1 ms, every native or DoP open on
// the fake kernel, and the state a test gives.
type dsdDirect struct {
	*direct
	store *playbacktest.MemStore
}

func newDSDDirect(t *testing.T, st dsdstate.State, seams *playback.Seams) *dsdDirect {
	t.Helper()
	d := &dsdDirect{store: playbacktest.NewMemStore(st)}
	pol := playbacktest.Policy(card, playbacktest.NewBox(card), d.store)
	pol.Profiles = playbacktest.KnownProfiles(&dacprofile.Timing{DSDPrefillMs: 1})
	monitor := make(chan time.Time)
	pol.Tick = func() (<-chan time.Time, func()) { return monitor, func() {} }
	var k *alsapcm.FakeKernel
	d.direct = newDirectWith(t, nil, func(cfg *playback.Config) {
		cfg.DSD, cfg.Seams = pol, seams
		cfg.OpenNative = func(ctx context.Context, c alsapcm.DSDConfig) (*alsapcm.DSDSink, error) {
			return k.OpenNativeSink(ctx, c)
		}
	})
	k = d.k
	d.k.HardwareFormats(2, 10, 32, 49, 50, 52)
	return d
}

// startAt starts session 1 with ref as its first occurrence, 101, from
// content frame from under mark, its events the native ones.
func (d *dsdDirect) startAt(ref string, from int64, mark engine.SeekMark) error {
	return d.be.Start(bg, engine.StartRequest{Session: 1, First: occurrence(101, 1, ref), From: from, Seek: mark,
		Options: engine.SessionOptions{PauseRelease: time.Second}, Events: nativeRecEvents{&recEvents{r: d.rec, next: nopEvents{}}}})
}

// playOut names the end after the occurrence, waits for the session to play
// out, and releases it.
func (d *dsdDirect) playOut() {
	d.t.Helper()
	if err := d.be.Prepare(bg, 1, 101, nil); err != nil {
		d.t.Fatalf("the end named after the occurrence: %v", err)
	}
	waitOn(d.t, "the session to play out", d.rec.ch, func() bool { return count(d.rec.events(), "finished", 0) == 1 })
	d.release(1)
}

// TestNativePlaybackStartsAtItsFromBitExactly pins the backend's half of a
// seek in DSD (B1275) on every DSD golden that plays, DSF least and most
// significant bit first and DFF, native and as DoP (at DSD64 and DSD128, the
// rates the test DAC's profile heard it at): a session started at a whole
// byte under a seek's mark gives the DAC the plan's prefill of 0x69, the
// content's canonical bytes from that byte to its end, its last partial byte
// padded as the sink pads it at any start, then the plan's tail and nothing
// else; DoP's markers run 05, FA from the open's first frame through the
// prefill into the content; and the last position is the content's length.
// From byte 1, the middle, a DSF block's edge (4095 and 4096) and the last
// byte; the 797-bit golden from 0 and from bit 792, its last five bits.
func TestNativePlaybackStartsAtItsFromBitExactly(t *testing.T) {
	for _, g := range dsdGoldensThatPlay(t) {
		for _, dop := range []bool{false, true} {
			if dop && g.rate > playbacktest.DSD128 {
				continue
			}
			mode, w := dsdstate.ModeNative, 4
			if dop {
				mode, w = dsdstate.ModeDoP, 2
			}
			t.Run(g.file+" "+mode, func(t *testing.T) {
				n := (g.bits + 7) / 8
				at := []int64{1, n / 2, 4095, 4096, n - 1}
				if n < 4096 {
					at = []int64{0, n - 1}
				}
				for _, b := range at {
					d := newDSDDirect(t, playbacktest.ChoiceState(mode), nil)
					d.k.Free()
					d.files.add("x", g.data)
					if err := d.startAt("x", 8*b, dsdMark(g.rate)); err != nil {
						t.Fatalf("a start from byte %d: %v", b, err)
					}
					d.playOut()
					runs := runsOf(t, d.k, dop)
					if len(runs) != 1 {
						t.Fatalf("from byte %d the device was opened %d times, want once", b, len(runs))
					}
					sameRun(t, fmt.Sprintf("from byte %d", b), runs[0], playedFrom(g.canon, g.bits, 8*b, g.rate, w))
					if p := lastPosition(d.rec.events(), 101); p.Frames != g.bits {
						t.Errorf("from byte %d the last position was %d bits, want the content's length, %d", b, p.Frames, g.bits)
					}
					d.files.allClosed(t)
				}
			})
		}
	}
}

// TestANativeStartReportsItsDetailsBeforeItAnswers pins step 7's second half
// (B1275): a session whose first occurrence plays native or as DoP has
// reported that occurrence's Details, the decoder's whole length in bits at
// the one-bit rate, before its Start answers and before any event, as a PCM
// one's are (B674), so a seek that comes while the session starts knows the
// track; a seek's continuation's are the whole content's too, and the
// reporter reports none again.
func TestANativeStartReportsItsDetailsBeforeItAnswers(t *testing.T) {
	g := dsdGoldensThatPlay(t)[0]
	want := engine.Details{Frames: g.bits, RateHz: g.rate, Bits: 1, Channels: 2, Codec: "DSD", Lossless: true}
	for _, c := range []struct {
		name, mode string
		from       int64
	}{{"native", dsdstate.ModeNative, 0}, {"DoP", dsdstate.ModeDoP, 0}, {"native at a seek's target", dsdstate.ModeNative, 8 * 4096}} {
		t.Run(c.name, func(t *testing.T) {
			d := newDSDDirect(t, playbacktest.ChoiceState(c.mode), nil)
			d.files.add("x", g.data)
			if err := d.startAt("x", c.from, dsdMark(g.rate)); err != nil {
				t.Fatalf("the start: %v", err)
			}
			if got := d.rec.detailsList(); len(got) != 1 || got[0].o != 101 || got[0].d != want || got[0].at != 0 {
				// Not fatal: the session plays out and is released all the same.
				t.Errorf("as its Start answered, the occurrence's Details reported %+v; want %+v, once, before any event", got, want)
			}
			d.k.Free()
			d.playOut()
			if got := d.rec.detailsList(); len(got) != 1 {
				t.Errorf("the occurrence's Details were reported %d times, want once", len(got))
			}
		})
	}
}

// TestANativeFromTheContentCannotTakeFailsTheStart pins the refusals of a
// From in DSD (B1275): DSD is positioned at a bit only under a seek's mark of
// DSD at its own rate, at a whole byte before its end; a seek's continuation
// the set converts, at the open or at its readmission, at 0 too, an unmarked
// From in DSD the set converts, and content that is not what the mark counts
// at any From, 0 included, in kind or in rate (a path whose PCM was replaced
// by DSD, its DSD by PCM, or either by its kind at another rate, between the
// engine's mark and the Start, PCM's mark judged before its rate is) each
// fail the Start with an error that is no refusal, so the engine skips no
// entry: nothing opens the device, no converter is made, and the content is
// closed. A start of converted DSD at 0 with no mark still plays, and so does
// PCM at 0 under its own mark. Under a seek's mark, whatever else refuses
// the content fails the Start the same way, its reason and detail in the
// error (B1275 round 4): a decoder's refusal, no bytes, at 0 a header with
// no frames or without the one frame it declares, DSD the policy does not
// play, the file gone, and a transport the DAC does not take, whose offered
// opens are each closed unwritten.
func TestANativeFromTheContentCannotTakeFailsTheStart(t *testing.T) {
	const rate = playbacktest.DSD64
	native, convert := playbacktest.ChoiceState(dsdstate.ModeNative), playbacktest.ChoiceState(dsdstate.ModeConvert)
	a, n := dsd(rate, 0.5), int64(rate/2)
	pcm := wav(44100, 16, pattern(1, 44100, 16))
	// The reason and detail each new row's error keeps (B1275 round 4).
	words := map[string]string{
		"a continuation the decoder refuses":                         "unsupported_layout: sample rate 1411200 Hz is not supported",
		"a continuation of no bytes":                                 "no_audio_frames: the content is 0 bytes",
		"a continuation with no frames, at 0":                        "no_audio_frames: the decoder found no audio frames",
		"a continuation without the frame its header declares, at 0": "truncated_or_corrupt: WAVE data ends before declared frame count",
		"a continuation the policy does not play":                    "dsd_off_by_choice: DSD is off by the DAC's choice or the bridge's default",
	}
	for _, c := range []struct {
		name string
		st   dsdstate.State
		data []byte
		from int64
		mark engine.SeekMark
		late bool // the set converts from after the open's admission, at its readmission
	}{
		{"no whole byte", native, a, 803, dsdMark(rate), false},
		{"a negative bit", native, a, -8, dsdMark(rate), false},
		{"the content's length", native, a, n, dsdMark(rate), false},
		{"a mark of another rate", native, a, 800, dsdMark(playbacktest.DSD128), false},
		{"a mark of another rate, at 0", native, a, 0, dsdMark(playbacktest.DSD128), false},
		{"PCM replaced by DSD", native, a, 800, engine.SeekMark{Kind: engine.KindPCM, RateHz: 44100}, false},
		{"PCM replaced by DSD, at 0", native, a, 0, engine.SeekMark{Kind: engine.KindPCM, RateHz: 44100}, false},
		{"DSD replaced by PCM", native, pcm, 800, dsdMark(rate), false},
		{"DSD replaced by PCM, at 0", native, pcm, 0, dsdMark(rate), false},
		{"a PCM mark of another rate", native, pcm, 800, engine.SeekMark{Kind: engine.KindPCM, RateHz: 48000}, false},
		{"a PCM mark of another rate, at 0", native, pcm, 0, engine.SeekMark{Kind: engine.KindPCM, RateHz: 48000}, false},
		{"PCM replaced by PCM at a rate the backend does not open", native, wav(4000, 16, pattern(1, 4000, 16)), 800, engine.SeekMark{Kind: engine.KindPCM, RateHz: 44100}, false},
		{"a continuation the decoder refuses", native, wav(1411200, 16, pattern(1, 1000, 16)), 800, engine.SeekMark{Kind: engine.KindPCM, RateHz: 44100}, false},
		{"a continuation of no bytes", native, nil, 800, engine.SeekMark{Kind: engine.KindPCM, RateHz: 44100}, false},
		{"a continuation with no frames, at 0", native, wav(44100, 16, nil), 0, engine.SeekMark{Kind: engine.KindPCM, RateHz: 44100}, false},
		{"a continuation without the frame its header declares, at 0", native, wavFormat(1, 44100, 16, 1, nil), 0, engine.SeekMark{Kind: engine.KindPCM, RateHz: 44100}, false},
		{"a continuation the policy does not play", playbacktest.ChoiceState(dsdstate.ModeOff), a, 800, dsdMark(rate), false},
		{"an unmarked From the set converts", convert, a, 800, engine.SeekMark{}, false},
		{"a continuation the set converts at the open", convert, a, 800, dsdMark(rate), false},
		{"a continuation the set converts at the open, at 0", convert, a, 0, dsdMark(rate), false},
		{"a continuation the set converts at its readmission", native, a, 800, dsdMark(rate), true},
		{"a continuation the set converts at its readmission, at 0", native, a, 0, dsdMark(rate), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			var converters atomic.Int32
			opened, letGo := make(chan struct{}), make(chan struct{})
			var once, free sync.Once
			release := func() { free.Do(func() { close(letGo) }) }
			t.Cleanup(release)
			seams := &playback.Seams{DSDSource: func(_ engine.Reference, src decode.DSDDecoder) decode.DSDDecoder {
				converters.Add(1)
				return src
			}}
			if c.late {
				seams.Opened = func(engine.OccurrenceID, engine.Reference) { once.Do(func() { close(opened); <-letGo }) }
			}
			d := newDSDDirect(t, c.st, seams)
			d.files.add("x", c.data)
			done := make(chan error, 1)
			go func() { done <- d.startAt("x", c.from, c.mark) }()
			if c.late {
				receiveIn(t, opened, "the open admitted, before its readmission")
				d.store.Set(convert)
				d.be.RefreshDSD(true)
				if p := d.be.Policy(); len(p.Converted) == 0 {
					t.Fatalf("the refresh published no conversion: %+v", p)
				}
				release()
			}
			err := receiveIn(t, done, "the start")
			d.release(1)
			var u *engine.Unplayable
			if err == nil || errors.As(err, &u) {
				t.Fatalf("a start from %d under %+v: %v, want a failure that is no refusal", c.from, c.mark, err)
			}
			t.Logf("a start from %d under %+v: %v", c.from, c.mark, err)
			if w := words[c.name]; w != "" && !bytes.Contains([]byte(err.Error()), []byte(w)) {
				t.Errorf("a start from %d under %+v: %v, want its words %q", c.from, c.mark, err, w)
			}
			if v := d.k.View(); v.Opens != 0 {
				t.Errorf("the start opened the device %d times", v.Opens)
			}
			if k := converters.Load(); k != 0 {
				t.Errorf("the start made %d converters", k)
			}
			d.files.allClosed(t)
		})
	}
	t.Run("a continuation whose file is gone", func(t *testing.T) {
		d := newDSDDirect(t, native, nil)
		d.files.fail["x"] = errors.New("the file is gone")
		err := d.startAt("x", 800, dsdMark(rate))
		d.release(1)
		var u *engine.Unplayable
		if err == nil || errors.As(err, &u) {
			t.Fatalf("a start from 800 under %+v with its file gone: %v, want a failure that is no refusal", dsdMark(rate), err)
		}
		t.Logf("a start from 800 with its file gone: %v", err)
		if w := "missing_file: the file is gone"; !bytes.Contains([]byte(err.Error()), []byte(w)) {
			t.Errorf("a start from 800 with its file gone: %v, want its words %q", err, w)
		}
		if v := d.k.View(); v.Opens != 0 {
			t.Errorf("the start opened the device %d times", v.Opens)
		}
		d.files.allClosed(t)
	})
	t.Run("a continuation the DAC takes in no packing", func(t *testing.T) {
		n := 0
		for _, c := range refusals(t) {
			if c.want != playback.ReasonTransport {
				continue
			}
			n++
			d := newDSDDirect(t, native, nil)
			d.k.Formats(c.formats...)
			d.files.add("x", c.data)
			err := d.startAt("x", 800, engine.SeekMark{Kind: engine.KindPCM, RateHz: 48000})
			d.release(1)
			var u *engine.Unplayable
			if err == nil || errors.As(err, &u) {
				t.Fatalf("%s, from 800 under a mark of PCM at 48000 Hz: %v, want a failure that is no refusal", c.name, err)
			}
			t.Logf("%s, from 800 under a mark of PCM at 48000 Hz: %v", c.name, err)
			if w := "transport_not_supported: the DAC takes 24-bit PCM at 48000 Hz in none of "; !bytes.Contains([]byte(err.Error()), []byte(w)) {
				t.Errorf("%s: %v, want its words %q", c.name, err, w)
			}
			if v := d.k.View(); v.Writes != 0 || v.GivenBytes != 0 {
				t.Errorf("%s: %d writes, %d bytes given; want nothing written", c.name, v.Writes, v.GivenBytes)
			}
			d.files.allClosed(t)
			d.k.CheckClosedEach(t)
		}
		if n != 1 {
			t.Fatalf("refusals holds %d transports the DAC does not take, want 1", n)
		}
	})
	t.Run("an ordinary converted start at 0", func(t *testing.T) {
		var converters atomic.Int32
		d := newDSDDirect(t, convert, &playback.Seams{DSDSource: func(_ engine.Reference, src decode.DSDDecoder) decode.DSDDecoder {
			converters.Add(1)
			return src
		}})
		d.k.Free()
		d.files.add("x", a)
		if err := d.startAt("x", 0, engine.SeekMark{}); err != nil {
			t.Fatalf("a converted start at 0: %v", err)
		}
		d.playOut()
		if v := d.k.View(); v.Opens != 1 || v.GivenBytes == 0 || converters.Load() != 1 {
			t.Errorf("a converted start at 0 opened the device %d times, gave it %d bytes, made %d converters; want one of each, played", v.Opens, v.GivenBytes, converters.Load())
		}
		d.files.allClosed(t)
	})
	t.Run("PCM at 0 under its own mark", func(t *testing.T) {
		d := newDSDDirect(t, native, nil)
		d.k.Free()
		d.files.add("x", pcm)
		if err := d.startAt("x", 0, engine.SeekMark{Kind: engine.KindPCM, RateHz: 44100}); err != nil {
			t.Fatalf("PCM at 0 under its own mark: %v", err)
		}
		d.playOut()
		if v := d.k.View(); v.Opens != 1 || v.GivenBytes == 0 {
			t.Errorf("PCM at 0 under its own mark opened the device %d times and gave it %d bytes; want one open, played", v.Opens, v.GivenBytes)
		}
		d.files.allClosed(t)
	})
}

// dsdCanon is the canonical bytes of each channel of playbacktest.DSF(rate,
// seconds, f): f's bytes with their bits reversed, the DSF file holding them
// least significant bit first; worked out apart from the demuxer.
func dsdCanon(rate int, seconds float64, f func(ch, i int) byte) [2][]byte {
	n := int(seconds * float64(rate) / 8)
	var c [2][]byte
	for ch := range 2 {
		c[ch] = make([]byte, n)
		for i := range n {
			c[ch][i] = bits.Reverse8(f(ch, i))
		}
	}
	return c
}

// seekRig is a dsdRig in a mode whose backend says when a session's release
// has fenced its native outputs (playback.Seams.Releasing): past that the
// run playing takes no more content, so a test lets the DAC play from there.
type seekRig struct {
	*dsdRig
	rel    chan engine.SessionID
	gate   chan struct{}
	dop    bool
	w      int
	cut    int // the bytes the kernel was given of the run playing, as markCut took them
	played int // the bytes the DAC had played of the run playing, as markCut took them
}

func newSeekRig(t *testing.T, mode string) *seekRig {
	t.Helper()
	r := &seekRig{rel: make(chan engine.SessionID, 8), gate: make(chan struct{}), dop: mode == dsdstate.ModeDoP, w: 4}
	close(r.gate) // a release goes on past its fence unless a row sets a gate of its own
	if r.dop {
		r.w = 2
	}
	r.dsdRig = newDSDRig(t, playbacktest.ChoiceState(mode), func(o *rigOptions) {
		o.seams = &playback.Seams{Releasing: func(s engine.SessionID) { r.rel <- s; <-r.gate }}
	})
	return r
}

// heard plays the queue of DSD64, lets the DAC play d of a, once a is in the
// sink whole (a grant plays at once, so one past the hardware buffer needs it
// there, and the hardware buffer is full at its end), and has it measured:
// the track heard and its position, the content's bits the DAC has played,
// the frames it consumed past the prefill.
func (r *seekRig) heard(d time.Duration) (engine.Track, int64) {
	r.t.Helper()
	r.play()
	r.files.fed(r.t, "a")
	r.heardFor(d)
	pre, _ := dsdFrames(playbacktest.DSD64, r.w)
	pos := (int64(r.k.View().Consumed) - int64(pre)) * int64(8*r.w)
	s := r.waitSnap("the track heard, its position measured", func(s *engine.Snapshot) bool {
		_, ok := s.Track()
		return ok && s.Position().Frames == pos
	})
	tr, _ := s.Track()
	r.markCut()
	return tr, pos
}

// markCut takes the run playing's cut: the bytes the kernel was given of it,
// eight a stereo frame, and the bytes the DAC has played of it (played),
// while its writer waits on the DAC with no time granted, so nothing more
// is given or played before during frees the DAC past the release's fence.
func (r *seekRig) markCut() {
	r.t.Helper()
	r.k.Await(r.t, "the writer waiting on the DAC with its hardware buffer full", runningAndWaiting)
	v := r.k.View()
	r.cut, r.played = v.GivenBytes, 8*int(v.Consumed)
	pre, _ := dsdFrames(playbacktest.DSD64, r.w)
	if r.cut%8 != 0 {
		r.t.Fatalf("the cut, %d bytes given, is no whole number of 8-byte frames", r.cut)
	}
	if r.cut/8 <= pre {
		r.t.Fatalf("the cut, %d frames given, holds no content past the prefill's %d", r.cut/8, pre)
	}
}

// fenced waits until the playing session's release has fenced its output,
// and fails the test if ch, a command's answer, comes first: a command
// refused before any release.
func (r *seekRig) fenced(what string, ch <-chan error) {
	r.t.Helper()
	select {
	case <-r.rel: // a release already fenced is taken before an answer ready beside it
		return
	default:
	}
	timer := time.NewTimer(alsapcm.Watchdog())
	defer timer.Stop()
	select {
	case <-r.rel:
	case err := <-ch:
		r.t.Fatalf("%s answered %v before any release", what, err)
	case <-timer.C:
		alsapcm.LogGoroutines(r.t)
		r.t.Fatalf("waited %v for %s's release", alsapcm.Watchdog(), what)
	}
}

// during calls f, a command that releases the session playing, on a
// goroutine of its own, and holds that release past its fence (r.gate)
// until fenced has taken it, so f's answer, which waits for the release,
// follows it unless the engine's release deadline answers first. It then
// lets the release go on and the DAC play freely, and returns f's answer.
func (r *seekRig) during(what string, f func() error) error {
	r.t.Helper()
	r.gate = make(chan struct{}) // the release held past its fence until fenced returns
	let := sync.OnceFunc(func() { close(r.gate) })
	r.t.Cleanup(let)
	ch := make(chan error, 1)
	go func() { ch <- f() }()
	r.fenced(what, ch)
	let()
	r.k.Free()
	return receiveIn(r.t, ch, what)
}

// starts is the engine's Start calls.
func (r *seekRig) starts() []call {
	var out []call
	for _, c := range r.rec.callList() {
		if c.kind == "start" {
			out = append(out, c)
		}
	}
	return out
}

// TestNativePlaybackSeeksThroughTheEngine pins a seek within native DSD and
// DoP through the engine's Run, the backend and the real native sinks over
// the fake kernel (B1275), each row by the bytes each open of the DAC was
// given, read back as each channel's canonical bytes: the session playing is
// released as a Stop's is, playing or paused (B1275 round 4): its run the
// prefill, then the content the kernel was given when the release began
// (markCut's cut), with no tail and nothing of the content after it, the DAC
// having played of it only what it had played then (markCut's played); the
// session at the target, the track's
// own occurrence marked DSD at its rate, is given the plan's prefill, the
// track from the target's byte to its end and the tail, its position counted
// to the track's length and the track counted once. No device is given a
// byte past its release. Forward, back and relative; native and DoP; two
// seeks in a row, the second retargeting the first during its release; a
// successor buffered behind the track, dropped and played after the target;
// the next track's head in the kernel as the seek comes, dropped, never heard
// before the target; a Next, still a track change that plays every byte;
// while paused; a Stop while the session at the target opens; and a release
// whose cleanup fails, which a Next answers as the seek does.
func TestNativePlaybackSeeksThroughTheEngine(t *testing.T) {
	const rate = playbacktest.DSD64
	a, ca, n := dsd(rate, 3), dsdCanon(rate, 3, fill), int64(3*rate)
	for _, c := range []struct {
		name  string
		mode  string
		heard time.Duration
		seek  func(r *seekRig, pos int64) (target int64, err error)
	}{
		{"forward", dsdstate.ModeNative, 100 * time.Millisecond, func(r *seekRig, _ int64) (int64, error) {
			return 2 * rate, r.during("a seek to 2 s", func() error { return r.eng.SeekAbsolute(bg, 2) })
		}},
		{"forward as DoP", dsdstate.ModeDoP, 100 * time.Millisecond, func(r *seekRig, _ int64) (int64, error) {
			return 2 * rate, r.during("a seek to 2 s", func() error { return r.eng.SeekAbsolute(bg, 2) })
		}},
		{"back", dsdstate.ModeNative, 1500 * time.Millisecond, func(r *seekRig, _ int64) (int64, error) {
			return rate, r.during("a seek to 1 s", func() error { return r.eng.SeekAbsolute(bg, 1) })
		}},
		{"relative", dsdstate.ModeNative, 1500 * time.Millisecond, func(r *seekRig, pos int64) (int64, error) {
			return (pos - rate) &^ 7, r.during("a seek of -1 s", func() error { return r.eng.SeekRelative(bg, -1) })
		}},
		{"twice in a row", dsdstate.ModeNative, 100 * time.Millisecond, func(r *seekRig, _ int64) (int64, error) {
			first, second := make(chan error, 1), make(chan error, 1)
			r.gate = make(chan struct{}) // the first seek's release held past its fence
			let := sync.OnceFunc(func() { close(r.gate) })
			r.t.Cleanup(let)
			go func() { first <- r.eng.SeekAbsolute(bg, 1) }()
			r.fenced("the seek to 1 s", first)
			go func() { second <- r.eng.SeekAbsolute(bg, 2) }()
			r.waitSnap("the seek to 2 s retargeting the first during its release", func(s *engine.Snapshot) bool { return s.State() == engine.Releasing && s.Position().Frames == 2*rate })
			let()
			r.k.Free()
			return 2 * rate, errors.Join(receiveIn(r.t, first, "the seek to 1 s"), receiveIn(r.t, second, "the seek to 2 s"))
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newSeekRig(t, c.mode)
			r.files.add("a", a)
			r.insert("a")
			tr, pos := r.heard(c.heard)
			target, err := c.seek(r, pos)
			if err != nil {
				t.Fatalf("the seek: %v", err)
			}
			r.waitStopped(engine.ReasonEndOfQueue)
			s := r.eng.Snapshot()
			if st := r.starts(); len(st) != 2 || st[1].first != tr.Occurrence || st[1].at != target || st[1].seek != dsdMark(rate) {
				t.Fatalf("the starts %+v; want the first and one at the target, occurrence %d from %d marked DSD at its rate", st, tr.Occurrence, target)
			}
			runs := runsOf(t, r.k, r.dop)
			if len(runs) != 2 {
				t.Fatalf("%d opens; want the first session's and the target's", len(runs))
			}
			sameRun(t, "the run the seek released, with no tail", runs[0], cutFrom(ca, 0, r.cut, rate, r.w, false))
			sameRun(t, "the run at the target", runs[1], playedFrom(ca, n, target, rate, r.w))
			v, given := r.k.View(), r.k.Given()
			if want := slices.Concat(given[:r.played], given[v.OpenAt[1]:]); !bytes.Equal(r.k.Heard(), want) {
				t.Errorf("the DAC heard %d bytes; want the %d of the first run it had played when the seek came, then all %d of the target's", len(r.k.Heard()), r.played, len(given)-v.OpenAt[1])
			}
			if p := lastPosition(r.rec.events(), tr.Occurrence); p.Frames != n || s.TrackCount() != 1 {
				t.Errorf("the last position %d bits and %d tracks counted; want the track's length, %d, and the one track", p.Frames, s.TrackCount(), n)
			}
		})
	}
	t.Run("a Next, released as a track change", func(t *testing.T) {
		r := newSeekRig(t, dsdstate.ModeNative)
		fb := func(ch, i int) byte { return byte(i*11 + ch*37 + 5) }
		r.files.add("a", a)
		r.files.add("b", playbacktest.DSF(rate, 0.5, fb))
		r.insert("a", "b")
		r.heard(100 * time.Millisecond)
		if err := r.during("a Next", func() error { return r.eng.Next(bg) }); err != nil {
			t.Fatalf("a Next: %v", err)
		}
		r.waitStopped(engine.ReasonEndOfQueue)
		runs := runsOf(t, r.k, false)
		if len(runs) != 2 {
			t.Fatalf("%d opens; want a's and b's", len(runs))
		}
		sameRun(t, "the run a Next released", runs[0], cutFrom(ca, 0, r.cut, rate, 4, true))
		sameRun(t, "b's run", runs[1], playedFrom(dsdCanon(rate, 0.5, fb), rate/2, 0, rate, 4))
		if !bytes.Equal(r.k.Heard(), r.k.Given()) {
			t.Errorf("the DAC played %d of the %d bytes it was given; a track change plays every one", len(r.k.Heard()), len(r.k.Given()))
		}
	})
	t.Run("with a successor buffered behind the track", func(t *testing.T) {
		r := newSeekRig(t, dsdstate.ModeNative)
		fb := func(ch, i int) byte { return byte(i*11 + ch*37 + 5) }
		r.files.add("a", dsd(rate, 1.5))
		r.files.add("b", playbacktest.DSF(rate, 1, fb))
		ids := r.insert("a", "b")
		r.play()
		ob := r.submittedOcc(ids[1])
		r.heardFor(100 * time.Millisecond)
		r.waitSnap("a heard", func(s *engine.Snapshot) bool { _, ok := s.Track(); return ok })
		r.markCut()
		if err := r.during("a seek to 1 s", func() error { return r.eng.SeekAbsolute(bg, 1) }); err != nil {
			t.Fatalf("a seek to 1 s: %v", err)
		}
		named := r.waitCall("b named after a again", func(c call) bool {
			return c.kind == "prepare" && c.s == 2 && c.next != nil && c.next.Entry == ids[1]
		})
		if named.next.ID == ob {
			t.Errorf("the session at the target named b as the occurrence the released one held")
		}
		r.waitStopped(engine.ReasonEndOfQueue)
		ca, cb := dsdCanon(rate, 1.5, fill), dsdCanon(rate, 1, fb)
		runs := runsOf(t, r.k, false)
		if len(runs) != 2 {
			t.Fatalf("%d opens; want the first session's and the target's", len(runs))
		}
		sameRun(t, "the run the seek released, a's alone, with no tail", runs[0], cutFrom(ca, 0, r.cut, rate, 4, false))
		body := [2][]byte{slices.Concat(ca[0][rate/8:], cb[0]), slices.Concat(ca[1][rate/8:], cb[1])}
		sameRun(t, "the run at the target, a from 1 s then b", runs[1], playedFrom(body, int64(8*len(body[0])), 0, rate, 4))
		if k := count(r.rec.events(), "audible", named.next.ID); k != 1 {
			t.Errorf("b was heard %d times in the session at the target, want once", k)
		}
	})
	t.Run("with the next track's head in the kernel", func(t *testing.T) {
		// Round 3's limit F: a seek while the kernel holds the next track's
		// head. a (1.5 s) and b (1 s) are in the sink whole before the DAC
		// plays 1.4 s of a, so the hardware buffer (200 ms) then holds a's
		// last 100 ms or so and b's first.
		r := newSeekRig(t, dsdstate.ModeNative)
		fb := func(ch, i int) byte { return byte(i*11 + ch*37 + 5) }
		r.files.add("a", dsd(rate, 1.5))
		r.files.add("b", playbacktest.DSF(rate, 1, fb))
		ids := r.insert("a", "b")
		r.play()
		ob := r.submittedOcc(ids[1])
		r.files.fed(t, "a")
		r.files.fed(t, "b")
		r.heardFor(1400 * time.Millisecond)
		r.waitSnap("a heard", func(s *engine.Snapshot) bool { _, ok := s.Track(); return ok })
		r.markCut()
		pre, _ := dsdFrames(rate, 4)
		bAt := 8 * (pre + 3*rate/64) // b's first byte in the run: the prefill, then a's 132,300 frames
		t.Logf("given %d bytes, played %d, b from byte %d", r.cut, r.played, bAt)
		if r.cut <= bAt || r.played >= bAt {
			t.Fatalf("given %d bytes and played %d, b from byte %d: want b's head given and none of it played as the seek comes", r.cut, r.played, bAt)
		}
		if err := r.during("a seek to 1 s", func() error { return r.eng.SeekAbsolute(bg, 1) }); err != nil {
			t.Fatalf("a seek to 1 s: %v", err)
		}
		named := r.waitCall("b named after a again", func(c call) bool {
			return c.kind == "prepare" && c.s == 2 && c.next != nil && c.next.Entry == ids[1]
		})
		if named.next.ID == ob {
			t.Errorf("the session at the target named b as the occurrence the released one held")
		}
		r.waitStopped(engine.ReasonEndOfQueue)
		ca, cb := dsdCanon(rate, 1.5, fill), dsdCanon(rate, 1, fb)
		runs := runsOf(t, r.k, false)
		if len(runs) != 2 {
			t.Fatalf("%d opens; want the first session's and the target's", len(runs))
		}
		ab := [2][]byte{slices.Concat(ca[0], cb[0]), slices.Concat(ca[1], cb[1])}
		sameRun(t, "the run the seek released, a's end and b's head as the kernel was given them, with no tail", runs[0], cutFrom(ab, 0, r.cut, rate, 4, false))
		v, given := r.k.View(), r.k.Given()
		if want := slices.Concat(given[:r.played], given[v.OpenAt[1]:]); !bytes.Equal(r.k.Heard(), want) {
			t.Errorf("the DAC heard %d bytes; want the %d of the first run it had played when the seek came, nothing from b's head at byte %d, then all %d of the target's", len(r.k.Heard()), r.played, bAt, len(given)-v.OpenAt[1])
		}
		body := [2][]byte{slices.Concat(ca[0][rate/8:], cb[0]), slices.Concat(ca[1][rate/8:], cb[1])}
		sameRun(t, "the run at the target, a from 1 s then b", runs[1], playedFrom(body, int64(8*len(body[0])), 0, rate, 4))
		if k := count(r.rec.events(), "audible", named.next.ID); k != 1 {
			t.Errorf("b was heard %d times in the session at the target, want once", k)
		}
	})
	t.Run("while paused", func(t *testing.T) {
		r := newSeekRig(t, dsdstate.ModeNative)
		r.files.add("a", a)
		r.insert("a")
		tr, _ := r.heard(100 * time.Millisecond)
		if err := r.eng.Pause(bg); err != nil {
			t.Fatal(err)
		}
		if err := r.eng.SeekAbsolute(bg, 2); err != nil {
			t.Fatalf("a seek while paused: %v", err)
		}
		if v := r.k.View(); v.Open || v.Opens != 1 || r.eng.Snapshot().State() != engine.Paused {
			t.Fatalf("after a seek while paused the device is open %v after %d opens, the player %s; want closed, paused", v.Open, v.Opens, r.eng.Snapshot().State())
		}
		r.k.Free()
		if err := r.eng.Play(bg); err != nil {
			t.Fatalf("play at the target: %v", err)
		}
		r.waitStopped(engine.ReasonEndOfQueue)
		if st := r.starts(); len(st) != 2 || st[1].first != tr.Occurrence || st[1].at != 2*rate || st[1].seek != dsdMark(rate) {
			t.Fatalf("the starts %+v; want one at the target", st)
		}
		runs := runsOf(t, r.k, false)
		if len(runs) != 2 {
			t.Fatalf("%d opens; want the first session's and Play's", len(runs))
		}
		sameRun(t, "the run released while paused, with no tail", runs[0], cutFrom(ca, 0, r.cut, rate, 4, false))
		sameRun(t, "the run at the target", runs[1], playedFrom(ca, n, 2*rate, rate, 4))
		v, given, heard := r.k.View(), r.k.Given(), r.k.Heard()
		second := given[v.OpenAt[1]:]
		if !bytes.HasSuffix(heard, second) || !bytes.HasPrefix(given[:v.OpenAt[1]], heard[:len(heard)-len(second)]) {
			t.Errorf("the DAC heard %d bytes; want the start of the first run, then all of the target's", len(heard))
		}
	})
	t.Run("a Stop while the session at the target opens", func(t *testing.T) {
		r := newSeekRig(t, dsdstate.ModeNative)
		r.files.add("a", a)
		r.insert("a")
		r.heard(100 * time.Millisecond)
		held, admit := r.unit.holdNextAdmit()
		t.Cleanup(admit)
		seek := make(chan error, 1)
		go func() { seek <- r.eng.SeekAbsolute(bg, 2) }()
		r.fenced("the seek to 2 s", seek)
		r.k.Free()
		receiveIn(t, held, "the open at the target held in its check after open")
		if v := r.k.View(); !v.Open || v.Opens != 2 || len(v.OpenAt) != 2 || v.OpenAt[1] != v.GivenBytes {
			t.Fatalf("the open at the target held: open %v after %d opens, given %d bytes from %v; want the node open and nothing written", v.Open, v.Opens, v.GivenBytes, v.OpenAt)
		}
		stop := make(chan error, 1)
		go func() { stop <- r.eng.Stop(bg) }()
		r.waitSnap("the stop applied", func(s *engine.Snapshot) bool {
			return s.State() == engine.Releasing && s.Pending() == engine.IntentStop
		})
		admit()
		if err := receiveIn(t, stop, "the stop"); err != nil {
			t.Fatalf("stop: %v", err)
		}
		if err := receiveIn(t, seek, "the seek"); engine.ReasonOf(err) != engine.ReasonSuperseded {
			t.Errorf("the seek a stop replaced: %v, want superseded", err)
		}
		r.waitStopped(engine.ReasonStopped)
		v := r.k.View()
		if v.Open || v.Opens != 2 || v.Closes != 2 || len(v.OpenAt) != 2 || v.OpenAt[1] != v.GivenBytes {
			t.Errorf("the open at the target: open %v after %d opens and %d closes, given %d bytes from %v; want closed unwritten", v.Open, v.Opens, v.Closes, v.GivenBytes, v.OpenAt)
		}
		runs := runsOf(t, r.k, false)
		sameRun(t, "the run the seek released, with no tail", runs[0], cutFrom(ca, 0, r.cut, rate, 4, false))
	})
	for _, c := range []struct {
		name string
		cmd  func(r *seekRig) error
		tail bool // the release's run ends with the plan's tail: a Next's, never a seek's
	}{
		{"a seek whose release's cleanup fails", func(r *seekRig) error { return r.eng.SeekAbsolute(bg, 2) }, false},
		{"a Next whose release's cleanup fails", func(r *seekRig) error { return r.eng.Next(bg) }, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newSeekRig(t, dsdstate.ModeNative)
			r.mu.Lock()
			r.cleanup = "close"
			r.mu.Unlock()
			r.files.add("a", a)
			r.files.add("b", a)
			r.insert("a", "b")
			r.heard(100 * time.Millisecond)
			if err := r.during(c.name, func() error { return c.cmd(r) }); engine.ReasonOf(err) != engine.ReasonFault {
				t.Fatalf("%s answered %v, want %s", c.name, err, engine.ReasonFault)
			}
			r.waitSnap("stopped", func(s *engine.Snapshot) bool { return s.State() == engine.Stopped })
			if v := r.k.View(); v.Opens != 1 || len(r.starts()) != 1 {
				t.Errorf("%d opens and %d starts; want the first alone", v.Opens, len(r.starts()))
			}
			runs := runsOf(t, r.k, false)
			sameRun(t, "the run released", runs[0], cutFrom(ca, 0, r.cut, rate, 4, c.tail))
		})
	}
}
