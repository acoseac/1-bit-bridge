package alsapcm

import (
	"bytes"
	"context"
	"testing"
	"time"
)

// TestNativeHoldAgain pins HoldAgain on a staged sink (B1228): an inert sink,
// paused or not, takes the clock's reading as its pause's instant and its
// writer is woken, its epoch as it was; one that plays, is being activated,
// is releasing or has let its device go is left as it was, never woken.
func TestNativeHoldAgain(t *testing.T) {
	t0 := time.Unix(1_000_000, 0)
	t1 := t0.Add(10 * time.Second)
	for _, c := range []struct {
		name  string
		stage func(s *DSDSink)
		takes bool
	}{
		{"inert", func(*DSDSink) {}, true},
		{"paused", func(s *DSDSink) { s.paused, s.pauseAt, s.pauseEpoch = true, t0, 1 }, true},
		{"playing", func(s *DSDSink) { s.active = true }, false},
		{"activating", func(s *DSDSink) { s.activation = &nativeRequest{} }, false},
		{"releasing", func(s *DSDSink) { s.releasing, s.mode = true, Immediate }, false},
		{"released", func(s *DSDSink) { s.paused, s.pauseAt, s.released = true, t0, true }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := stagedPauseSink(context.Background(), false, false, nativeSeams{})
			s.seams.now = func() time.Time { return t1 }
			c.stage(s)
			interrupted := false
			s.waitCancel = func() { interrupted = true }
			before, ch := marksOf(s), s.Changed()
			s.HoldAgain()
			after := marksOf(s)
			if c.takes {
				if want := (pauseMarks{paused: true, epoch: before.epoch, at: t1}); !after.same(want) || !isClosed(ch) || !interrupted {
					t.Errorf("HoldAgain left %+v (woken %v, its wait cancelled %v); want %+v, the writer woken", after, isClosed(ch), interrupted, want)
				}
				return
			}
			if !after.same(before) || isClosed(ch) || len(s.kick) != 0 || interrupted {
				t.Errorf("HoldAgain changed %+v to %+v, or woke the writer (changed %v, kicked %v, its wait cancelled %v)", before, after, isClosed(ch), len(s.kick) != 0, interrupted)
			}
		})
	}
}

// TestNativeHoldAgainUnderPauseZeros: a native DSD or DoP sink paused by
// zeros while its stream runs, handed HoldAgain 10 s into its pause, feeds
// the DAC canonical silence, DoP's markers continuing, and holds its device
// until 30 s after HoldAgain, where it let it go 30 s after its own Pause
// (B1228). Its writer waits for room in the silence's write, which HoldAgain
// ends, and reads its clock at each period of silence, 10 ms here. Still open
// a period before that due, it lets its device go at the due, marking its
// release while paused, and a Resume opens the node again (B1255).
func TestNativeHoldAgainUnderPauseZeros(t *testing.T) {
	for _, transport := range []string{"native", "dop"} {
		t.Run(transport, func(t *testing.T) {
			ctx := context.Background()
			k, c := nativeKernel(t), nativeConfig()
			if transport == "dop" {
				k, c = dopKernel(t), dopConfig()
			}
			c.Pause = PauseZeros
			s := nativeSink(t, k, c)
			p := s.Params()
			bits := p.BufferFrames * s.word
			l, r := dopPattern(bits / 8)
			if got, e := s.WriteDSD(ctx, 1, l, r, 0, bits); e != nil || got != bits {
				t.Fatalf("accepted %d of %d bits: %v", got, bits, e)
			}
			if e := s.Activate(ctx, 1); e != nil {
				t.Fatal(e)
			}
			await(t, k.when(func(k *fakeKernel) bool {
				return k.appl == uint64(p.BufferFrames) && k.state == stateRunning && starved(k)
			}), "a full running buffer")
			if e := s.Pause(ctx); e != nil {
				t.Fatal(e)
			}
			paused := len(given(k))
			if paused != p.BufferFrames*8 {
				t.Fatalf("%d bytes given at the pause; want the content's %d, no silence yet", paused, p.BufferFrames*8)
			}
			held := func(d time.Duration) bool {
				k.grant(d)
				await(t, k.when(func(k *fakeKernel) bool { return !k.isOpen || starved(k) }), "the writer feeding the pause's silence, or the node closed")
				var open bool
				k.inspect(func(k *fakeKernel) { open = k.isOpen })
				return open
			}
			if !held(10 * time.Second) {
				t.Fatal("the node closed 10 s into the pause")
			}
			s.HoldAgain() // t1: the sink's own pause at t0, plus 10 s
			if !held(20*time.Second + p.PeriodTime()) {
				t.Fatal("the node closed by t0+30 s and a period: the due of the sink's own Pause, not of HoldAgain")
			}
			if !held(10*time.Second - 2*p.PeriodTime()) {
				t.Fatal("the node closed a period before t1+30 s")
			}
			if held(p.PeriodTime()) {
				t.Fatal("the node held past t1+30 s")
			}
			for ch := s.Changed(); !s.Position().Released; ch = s.Changed() {
				receive(t, ch, "the sink's release after the node closed")
			}
			if pos, err := s.Position(), s.result(); !pos.Paused || !pos.Released || err != nil || isClosed(s.Done()) {
				t.Fatalf("the node closed without a release: %+v, result %v", pos, err)
			}
			after := given(k)[paused:]
			if len(after) == 0 {
				t.Fatal("no silence given after the pause")
			}
			if transport == "native" {
				if n := bytes.Count(after, []byte{0x69}); n != len(after) {
					t.Errorf("%d of the %d bytes given after the pause are not 0x69", len(after)-n, len(after))
				}
			} else {
				want := newDoPStream()
				want.marker = [2]byte{0x05, 0xfa}[paused/8%2]
				sameDoP(t, "the bytes given after the pause", after, want.silence(len(after)/8).out)
			}
			k.checkClosedEach(t)
			var before, opens int
			var open bool
			k.inspect(func(k *fakeKernel) { before = k.opens })
			resumed := make(chan error, 1)
			go func() { resumed <- s.Resume(ctx) }()
			err := receive(t, resumed, "the released sink's resume")
			k.inspect(func(k *fakeKernel) { open, opens = k.isOpen, k.opens })
			if err != nil || !open || opens != before+1 {
				t.Fatalf("the released sink did not resume: %v, the node open %v, %d opens", err, open, opens)
			}
		})
	}
}
