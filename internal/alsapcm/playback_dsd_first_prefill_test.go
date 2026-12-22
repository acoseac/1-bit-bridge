package alsapcm_test

import (
	"bytes"
	"context"
	"slices"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/alsapcm"
	"github.com/acoseac/1-bit-bridge/internal/player/dacprofile"
	"github.com/acoseac/1-bit-bridge/internal/player/dsdstate"
	"github.com/acoseac/1-bit-bridge/internal/player/engine"
	"github.com/acoseac/1-bit-bridge/internal/player/format"
	"github.com/acoseac/1-bit-bridge/internal/player/playback"
	"github.com/acoseac/1-bit-bridge/internal/player/playback/playbacktest"
)

// cutPrefill is prefillOn's rig for a Pause during b's first prefill (B1265):
// b is DSD128, native or DoP, its prefill a second, five of its node's
// buffers, paused by the kernel's PAUSE or by silence.
type cutPrefill struct {
	*dsdRig
	dop       bool
	rate      int // b's frames a second
	ob        engine.OccurrenceID
	w         *lifecycleSeams // its mu guards installed and holds
	installed map[engine.OccurrenceID]int
	holds     map[string]*gate
}

func newCutPrefill(t *testing.T, dop, kernel bool, refs ...string) *cutPrefill {
	t.Helper()
	p := &cutPrefill{dop: dop, rate: playbacktest.DSD128 / 32, w: newLifecycleSeams(), installed: map[engine.OccurrenceID]int{}, holds: map[string]*gate{}}
	mode, f := dsdstate.ModeNative, format.DSDU32BE
	if dop {
		mode, f, p.rate = dsdstate.ModeDoP, format.S32LE, playbacktest.DSD128/16
	}
	p.dsdRig = newDSDRigWith(t, initialPolicy(mode), func(pol *playback.DSDPolicy) {
		pol.Profiles = playbacktest.KnownProfiles(&dacprofile.Timing{DSDPrefillMs: 1000})
		if kernel {
			u := alsapcm.ProbeUnit{Model: playbacktest.DACKey().Canonical(), Stamp: string(playbacktest.DACStamp()), Firmware: playbacktest.DACBCD, Kernel: playbacktest.Kernel, Enumeration: "test/2"}
			pol.Probes.Record(pol.Probes.Begin(u), alsapcm.ProbeReport{Opened: true, Results: []alsapcm.ProbeResult{{
				Candidate: alsapcm.ProbeCandidate{Format: f, RateHz: p.rate}, Answer: alsapcm.ProbeAccepted, Msbits: 32, Pause: true}}})
		}
	}, func(o *rigOptions) {
		o.installed = func(n playback.Note) { p.w.note(func() { p.installed[n.Occurrence]++ }) }
		o.seams = p.w.seams(&playback.Seams{
			NativeActivate: func(_ engine.OccurrenceID, step string) { p.pass(step) },
			ProducerStep:   func(_ engine.SessionID, step string, _ engine.OccurrenceID) { p.pass(step) },
		})
	})
	_, p.ob, _ = prefillOn(t, p.dsdRig, p.w, false, refs...)
	return p
}

// holdAt holds the next step of that name, the activation's or the producer's.
func (p *cutPrefill) holdAt(step string) *gate {
	g := newGate(p.t)
	p.w.mu.Lock()
	defer p.w.mu.Unlock()
	p.holds[step] = g
	return g
}

func (p *cutPrefill) pass(step string) {
	p.w.mu.Lock()
	g := p.holds[step]
	delete(p.holds, step)
	p.w.mu.Unlock()
	if g != nil {
		g.pass()
	}
}

func (p *cutPrefill) installs() int {
	p.w.mu.Lock()
	defer p.w.mu.Unlock()
	return p.installed[p.ob]
}

// goesOn waits for b's installation, and fails where playback stops instead.
func (p *cutPrefill) goesOn(what string) {
	p.t.Helper()
	stopped := func() bool { return p.eng.Snapshot().State() == engine.Stopped }
	waitOnEither(p.t, "b installed, or playback stopped", p.w.ch, p.eng.Changed, func() bool { return p.installs() > 0 || stopped() })
	if stopped() {
		p.t.Fatalf("%s stopped playback, b installed %d times; faults %+v", what, p.installs(), p.eng.Snapshot().Faults())
	}
}

// asked is a command of the engine's under way, bounded by the watchdog.
func asked(command func(context.Context, ...engine.Cond) error) <-chan error {
	done := make(chan error, 1)
	go func() { ctx, cancel := within(); defer cancel(); done <- command(ctx) }()
	return done
}

func (p *cutPrefill) cut() {
	p.t.Helper()
	paused := asked(p.eng.Pause)
	p.goesOn("a Pause during b's first prefill")
	if err := <-paused; err != nil {
		p.t.Fatalf("the Pause: %v", err)
	}
}

// ended waits for the queue's end, and requires b heard and installed once,
// opens nodes each drained, and b's given exactly its whole prefill, its
// content and its tail, DoP's markers alternating from 05 throughout.
func (p *cutPrefill) ended(opens int) {
	p.t.Helper()
	p.waitStopped(engine.ReasonEndOfQueue)
	p.rig.stop()
	v, evs := p.k.View(), p.rec.events()
	if n, heard := p.installs(), count(evs, "audible", p.ob); n != 1 || heard != 1 || count(evs, "fault", 0) != 0 || v.Opens != opens || v.Drains != opens {
		p.t.Fatalf("b installed %d times and heard %d, %d opens and %d drains; want one, one, and %d of each; events %s", n, heard, v.Opens, v.Drains, opens, kinds(evs))
	}
	planes, markers := dsdWire(p.t, p.k.Given()[v.OpenAt[1]:append(v.OpenAt, v.GivenBytes)[2]], p.dop)
	for i, m := range markers {
		if m != [2]byte{0x05, 0xFA}[i%2] {
			p.t.Errorf("b's frame %d has DoP marker %02x: the markers alternate from 05", i, m)
			break
		}
	}
	second, canon := bytes.Repeat([]byte{0x69}, playbacktest.DSD128/8), dsdCanon(playbacktest.DSD128, 0.25, fill)
	tail := second[:len(second)/10]
	sameRun(p.t, "b's run", planes, [2][]byte{slices.Concat(second, canon[0], tail), slices.Concat(second, canon[1], tail)})
}

func TestAPauseDuringASuccessorsFirstPrefillHoldsIt(t *testing.T) {
	for name, held := range map[string]string{"silence": "RUNNING", "kernel": "PAUSED"} {
		t.Run(name, func(t *testing.T) {
			alsapcm.EachTransport(t, func(t *testing.T, dop bool) {
				p := newCutPrefill(t, dop, name == "kernel", "a", "b")
				p.cut()
				if v := p.k.View(); v.State != held || v.Opens != 2 || !v.Open {
					t.Fatalf("paused, b's node is %s, open %v, of %d opens; want it held, %s", v.State, v.Open, v.Opens, held)
				}
				p.play()
				p.k.Free()
				p.ended(2)
			})
		})
	}
}

// The Play is answered, by a whole prefill again on base, before the cut
// activation's answer is read; the last drain waits for b's content (B1265).
func TestAPlayAheadOfTheCutPrefillsAnswerGoesOn(t *testing.T) {
	alsapcm.EachTransport(t, func(t *testing.T, dop bool) {
		p := newCutPrefill(t, dop, false, "a", "b")
		answered, last := p.holdAt("answered"), p.holdAt("finish")
		if err := <-asked(p.eng.Pause); err != nil {
			t.Fatalf("the Pause: %v", err)
		}
		awaitHeld(t, "the cut activation's answer, held unread", answered.in)
		p.k.Await(t, "the paused writer waiting for room for its silence", runningAndWaiting)
		check, letCheck := p.unit.holdNextAdmit()
		t.Cleanup(letCheck)
		played := asked(p.eng.Play)
		select {
		case <-check:
		case err := <-played:
			t.Fatalf("the Play was answered %v before the check of its own activation; faults %+v", err, p.eng.Snapshot().Faults())
		}
		p.k.Free()
		letCheck()
		if err := <-played; err != nil {
			t.Fatalf("the Play: %v", err)
		}
		answered.letGo()
		p.goesOn("the answer of a prefill a Pause cut, read after a Play,")
		p.k.Await(t, "b's prefill and content given", func(v alsapcm.KernelView) bool { return v.GivenBytes-v.OpenAt[1] >= 10*p.rate })
		last.letGo()
		p.ended(2)
	})
}

func TestADrainDuringTheRestOfAPrefillKeepsIt(t *testing.T) {
	for name, refs := range map[string][]string{"the queue's end": {"a", "b"}, "a change of transport": {"a", "b", "c"}} {
		t.Run(name, func(t *testing.T) {
			alsapcm.EachTransport(t, func(t *testing.T, dop bool) {
				p := newCutPrefill(t, dop, true, refs...)
				p.k.Play(t, time.Millisecond) // room for less than a period, the cut write's taking none
				write := p.holdAt("write")
				p.cut()
				awaitHeld(t, "the producer at b's first write", write.in)
				paused := p.k.View()
				p.play()
				p.k.Await(t, "the resumed write to take the room there is and wait for the rest of its own", func(v alsapcm.KernelView) bool {
					return v.Appl == paused.Appl+uint64(p.rate/1000) && runningAndWaiting(v)
				})
				writes := p.k.View().Writes
				write.letGo()
				p.k.Await(t, "the drain to interrupt that write, and the writer to wait again", func(v alsapcm.KernelView) bool { return v.Writes > writes && runningAndWaiting(v) })
				p.k.Free()
				p.ended(len(refs))
			})
		})
	}
}
