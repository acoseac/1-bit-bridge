package alsapcm

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"
)

// Where a cutRig's first prefill waits, beside a count of frames taken first: for
// room in a running stream's full buffer, or inside a first WRITEI that takes 3.
const fullBuffer, heldWrite = -1, -2

// cutRig is a sink of either transport with 128 bits a channel queued, whose
// first activation, on a goroutine of its own, waits in its prefill (B1265).
type cutRig struct {
	*DSDSink
	k           *fakeKernel
	dop         bool
	left, right []byte
	whole, tail int             // the prefill's frames and the tail's
	resumes     uint64          // the Resumes asked and not refused
	refusal     error           // the check's answer
	answer      chan error      // the first activation's
	entered     <-chan struct{} // the scripted write's wait, until it is cut
	letGo, end  func()          // the held write's release; the end of the sink's life
}

func newCutRig(t *testing.T, dop bool, prefill time.Duration, at int, pause PauseMode) *cutRig {
	t.Helper()
	r := &cutRig{k: nativeKernel(t), dop: dop, answer: make(chan error, 1)}
	c := nativeConfig()
	if dop {
		r.k, c = dopKernel(t), dopConfig()
	}
	c.Prefill, c.Tail, c.Pause, c.Check = prefill, time.Millisecond, pause, func(NodeInfo) error { return r.refusal }
	life, end := context.WithCancel(context.Background())
	s, _, watch := lifeSink(t, r.k, c, life)
	watch()
	r.DSDSink, r.end = s, end
	r.whole, r.tail = nativeFrames(s.Params().RateHz, prefill), nativeFrames(s.Params().RateHz, c.Tail)
	t.Cleanup(func() { end(); await(t, s.Done(), "the sink's end") })
	r.left, r.right = dopPattern(16)
	if n, e := r.WriteDSD(life, 1, r.left, r.right, 0, 128); n != 128 || e != nil {
		t.Fatalf("queued %d of 128 bits: %v", n, e)
	}
	var wait <-chan struct{}
	switch at {
	case fullBuffer:
		wait = r.k.when(func(k *fakeKernel) bool { return k.state == stateRunning && starved(k) })
	case heldWrite:
		r.script(3)
		wait, r.letGo = r.k.parkNextWrite()
		t.Cleanup(r.letGo)
	default:
		wait = r.script(at)
	}
	go func() { r.answer <- r.Activate(context.Background(), 1) }()
	await(t, wait, "the first prefill's wait")
	return r
}

// EachTransport runs f for native DSD and for DoP.
func EachTransport(t *testing.T, f func(t *testing.T, dop bool)) {
	t.Run("native", func(t *testing.T) { f(t, false) })
	t.Run("dop", func(t *testing.T) { f(t, true) })
}

// run is what one hardware run must give the kernel: silence frames of 0x69, then,
// with music, the bits queued and the tail, by dopStream or as DSD_U32_BE has them.
func (r *cutRig) run(silence int, music bool) []byte {
	b, d := bytes.Repeat([]byte{0x69}, silence*8), newDoPStream().silence(silence)
	if music {
		for i := 0; i < len(r.left); i += 4 {
			b = append(append(b, r.left[i:i+4]...), r.right[i:i+4]...)
		}
		b = append(b, bytes.Repeat([]byte{0x69}, r.tail*8)...)
		d.bits(r.left, r.right, 0, 128).silence(r.tail)
	}
	if r.dop {
		return d.out
	}
	return b
}

func (r *cutRig) frames() int { return len(given(r.k)) / 8 }

// script has the next write take frames, then wait for room until it is cut,
// and answers that wait's start.
func (r *cutRig) script(frames int) <-chan struct{} {
	entered := make(chan struct{})
	r.entered = entered
	r.k.inspect(func(k *fakeKernel) {
		k.entered, k.polls, k.writes = entered, []fakePoll{{block: true}}, []fakeWrite{{take: frames}, {err: errnoEAGAIN}}
		if frames == 0 {
			k.writes = k.writes[1:]
		}
	})
	return entered
}

// plays has the DAC play a period once the writer waits for that room, its
// write going on as writes say.
func (r *cutRig) plays(t *testing.T, writes ...fakeWrite) {
	t.Helper()
	await(t, r.k.when(starved), "the writer's wait for room")
	var period time.Duration
	r.k.inspect(func(k *fakeKernel) { period, k.writes = k.timeFor(k.sw.availMin), writes })
	r.k.grant(period)
}

// takes has the DAC play a period and the kernel take n frames of the write
// that waited for it, which then waits again.
func (r *cutRig) takes(t *testing.T, n int) {
	t.Helper()
	want := uint64(r.frames() + n)
	r.plays(t, fakeWrite{take: n}, fakeWrite{err: errnoEAGAIN})
	await(t, r.k.when(func(k *fakeKernel) bool { return k.total == want && starved(k) }), "the write to take its frames and wait again")
}

// cut pauses the prefill under way and wants the sink held: paused, its node
// open, no content written, no failure recorded.
func (r *cutRig) cut(t *testing.T) {
	t.Helper()
	if e := r.Pause(context.Background()); e != nil {
		t.Fatalf("the Pause: %v", e)
	}
	if r.entered = nil; r.resumes == 0 {
		if e := receive(t, r.answer, "the first activation's answer"); !errors.Is(e, ErrPrefillPaused) || !errors.Is(e, context.Canceled) || ReasonOf(e) != ReasonCancelled || errors.Is(e, ErrActivationFenced) {
			t.Fatalf("the activation a Pause cut answered %v; want ErrPrefillPaused over its write's cancellation, unfenced", e)
		}
	}
	nativeWait(t, r.DSDSink, "the pause applied, or the sink's end", func() bool { return r.pauseApplied || r.released })
	if p := r.Position(); !p.Paused || p.Released || p.Written != 0 || r.Result() != nil || isClosed(r.Done()) {
		t.Fatalf("a prefill a Pause cut: %+v, result %v; want the sink held, no content written, no failure", p, r.Result())
	}
}

// resume asks for a Resume, runs registered once it stands, and says whether it is
// unanswered at the writer's next wait on the DAC, its interrupt having ended the last.
func (r *cutRig) resume(t *testing.T, registered func()) (answer <-chan error, waits bool) {
	t.Helper()
	ch, gen := make(chan error, 1), 1+r.resumes
	r.resumes++
	go func() { ch <- r.Resume(context.Background()) }()
	nativeWait(t, r.DSDSink, "the Resume registered", func() bool { return r.activation != nil || r.generation > gen })
	if registered != nil {
		registered()
	}
	wait := r.entered
	if wait == nil {
		wait = r.k.when(starved)
	}
	await(t, wait, "the writer's next wait on the DAC")
	r.mu.Lock()
	defer r.mu.Unlock()
	return ch, r.activation != nil
}

// finish lets the DAC play, wants the Resume answered, ends the stream, and compares
// every byte given: the runs before, then one of silence frames and the music.
func (r *cutRig) finish(t *testing.T, resumed <-chan error, silence int, before ...[]byte) {
	t.Helper()
	r.k.free()
	if e := receive(t, resumed, "the Resume's answer"); e != nil || r.generation != 1+r.resumes || r.paused {
		t.Fatalf("the Resume answered %v: generation %d, paused %v; want nil, %d, playing", e, r.generation, r.paused, 1+r.resumes)
	}
	if e := r.Finish(context.Background()); e != nil {
		t.Fatalf("the Finish: %v", e)
	}
	sameDoP(t, "the node's bytes", given(r.k), append(bytes.Join(before, nil), r.run(silence, true)...))
	if p := r.Position(); p.Submitted != 128 || p.Written != 128 || p.Played != 128 || r.k.opens != 1+len(before) {
		t.Fatalf("%+v over %d opens; want the 128 bits queued written and played, over %d", p, r.k.opens, 1+len(before))
	}
	r.k.checkClosedEach(t)
}

func TestAPausedFirstPrefillIsPaidOnce(t *testing.T) {
	EachTransport(t, func(t *testing.T, dop bool) {
		for _, take := range []int{0, 3, 4} {
			t.Run(fmt.Sprint(take, "_accepted"), func(t *testing.T) {
				r := newCutRig(t, dop, time.Millisecond, take, PauseKernel)
				r.cut(t)
				resumed, _ := r.resume(t, nil)
				r.finish(t, resumed, r.whole)
			})
		}
		t.Run("cut_again", func(t *testing.T) {
			r, sum := newCutRig(t, dop, time.Millisecond, 3, PauseKernel), 3
			r.cut(t)
			r.refusal = errors.New("the node is another unit's")
			if e := r.Resume(context.Background()); e == nil || !r.Position().Paused || r.frames() != sum {
				t.Fatalf("a Resume its check refuses: %v, %+v, %d frames; want the refusal, the sink held, nothing written", e, r.Position(), r.frames())
			}
			r.refusal = nil
			for _, take := range []int{5, 4} {
				await(t, r.k.when(starved), "the paused writer's watch")
				r.script(take)
				if resumed, waits := r.resume(t, nil); waits || <-resumed != nil {
					t.Fatal("the Resume is unanswered while its prefill waits for the DAC")
				}
				r.cut(t)
				if sum += take; r.frames() != sum {
					t.Fatalf("cut again: %d frames of the prefill taken in all, want %d", r.frames(), sum)
				}
			}
			resumed, _ := r.resume(t, nil)
			r.finish(t, resumed, r.whole)
		})
	})
}

func TestAPausedFirstPrefillIsUnpausedBeforeItsNextWrite(t *testing.T) {
	EachTransport(t, func(t *testing.T, dop bool) {
		r := newCutRig(t, dop, 200*time.Millisecond, fullBuffer, PauseKernel)
		r.cut(t)
		n, held := 0, int32(0)
		r.k.inspect(func(k *fakeKernel) { n, held = len(k.calls), k.state })
		resumed, waits := r.resume(t, nil)
		r.k.inspect(func(k *fakeKernel) {
			write, unpause := slices.Index(k.calls[n:], ioctlWriteIFrames), slices.Index(k.calls[n:], ioctlPause)
			if held != statePaused || write < 0 || unpause < 0 || write < unpause || k.state != stateRunning || waits {
				t.Fatalf("past the Resume of a stream in state %d: the first WRITEI is call %d and PAUSE(0) call %d, the state %d, the Resume unanswered while its writer waits for room %v; want a PAUSED stream unpaused before a write, and running", held, write, unpause, k.state, waits)
			}
		})
		r.finish(t, resumed, r.whole)
	})
}

func TestPauseSilencePaysNoPrefill(t *testing.T) {
	EachTransport(t, func(t *testing.T, dop bool) {
		r := newCutRig(t, dop, 200*time.Millisecond, fullBuffer, PauseZeros)
		r.cut(t)
		before := r.frames()
		r.takes(t, 3)
		silent := r.frames() - before
		if silent%2 != 1 || r.Position().Written != 0 {
			t.Fatalf("%d frames of pause silence, %+v; want an odd count, none of it content", silent, r.Position())
		}
		resumed, _ := r.resume(t, nil)
		r.finish(t, resumed, r.whole+silent)
	})
}

// The paused writer is held past its decision to write silence and before that write's
// wait can be cancelled, while a Resume registers and its interrupt finds no wait.
func TestAResumeAheadOfThePauseSilencesWaitIsAnswered(t *testing.T) {
	EachTransport(t, func(t *testing.T, dop bool) {
		r := newCutRig(t, dop, 200*time.Millisecond, fullBuffer, PauseZeros)
		r.cut(t)
		await(t, r.k.when(starved), "the pause silence's wait for room")
		before := r.frames()
		measured, letMeasure := r.k.parkNextStatus()
		t.Cleanup(letMeasure)
		r.plays(t)
		await(t, measured, "a period of pause silence taken, its measurement held")
		decided, letDecide := r.k.parkNextStatus()
		t.Cleanup(letDecide)
		letMeasure()
		await(t, decided, "the writer at its next period of pause silence, before its write")
		silent := r.frames() - before
		resumed, waits := r.resume(t, letDecide)
		if waits {
			t.Fatal("the paused writer waits for room for its silence, in a wait begun past the Resume's interrupt: the Resume is unanswered until the DAC plays")
		}
		r.finish(t, resumed, r.whole+silent)
	})
}

func TestAPausedFirstPrefillIsReleasedWithItsBalance(t *testing.T) {
	EachTransport(t, func(t *testing.T, dop bool) {
		for name, cut := range map[string]int{"expiry": 0, "a_cut_reopen": 5} {
			t.Run(name, func(t *testing.T) {
				r := newCutRig(t, dop, time.Millisecond, 3, PauseKernel)
				r.cut(t)
				r.k.play(t, 30*time.Second-time.Millisecond)
				if p := r.Position(); !p.Paused || p.Released || r.k.callsOf(ioctlDrop) != 0 {
					t.Fatalf("a millisecond before 30 s: %+v; want the sink held", p)
				}
				r.k.grant(time.Millisecond)
				nativeWait(t, r.DSDSink, "the release at 30 s", func() bool { return r.released })
				if r.prefill != 0 {
					t.Fatalf("the node released with %d frames of its prefill still owed", r.prefill)
				}
				fresh := r.whole
				if cut > 0 { // a Resume's own prefill, cut in its turn, is not taken up again
					fresh = cut
					r.script(cut)
					reopened, _ := r.resume(t, nil)
					r.cut(t)
					if e := receive(t, reopened, "the reopened Resume's answer"); ReasonOf(e) != ReasonCancelled || errors.Is(e, ErrPrefillPaused) {
						t.Fatalf("the reopened Resume a Pause cut answered %v; want its write's cancellation, no first prefill's cut", e)
					}
				}
				resumed, _ := r.resume(t, nil)
				r.finish(t, resumed, fresh, r.run(3, false))
			})
		}
		for name, mode := range map[string]ReleaseMode{"track_change": TrackChange, "immediate": Immediate} {
			t.Run("paused_"+name, func(t *testing.T) {
				r := newCutRig(t, dop, time.Millisecond, 3, PauseKernel)
				r.cut(t)
				r.k.free()
				if e := r.Release(context.Background(), mode); e != nil || r.prefill != 0 {
					t.Fatalf("the release: %v, %d frames of the prefill still owed", e, r.prefill)
				}
				sameDoP(t, "the released node's bytes", given(r.k), r.run(3, false))
				r.k.checkClosedEach(t)
			})
		}
	})
}

func TestATrackChangeDuringALongPrefillsRest(t *testing.T) {
	EachTransport(t, func(t *testing.T, dop bool) {
		r := newCutRig(t, dop, MaxDSDPrefill, fullBuffer, PauseKernel)
		r.cut(t)
		resumed, waits := r.resume(t, nil)
		if unpaid := nativeFrameDuration(r.whole-r.frames(), r.Params().RateHz); waits || unpaid <= 2*time.Second || <-resumed != nil {
			t.Fatalf("a Resume with %v of its prefill unpaid is unanswered while the DAC plays nothing: %v; want over 2 s unpaid, and nil", unpaid, waits)
		}
		r.takes(t, 5)
		held := r.frames()
		drained, letDrain := r.k.parkNextDrain()
		t.Cleanup(letDrain)
		cutoff, released := r.k.now(), make(chan error, 2)
		go func() { released <- r.Release(context.Background(), TrackChange) }()
		await(t, drained, "the tail's drain, held in the kernel")
		sameDoP(t, "the bytes at the tail's drain", given(r.k), r.run(held+r.tail, false))
		go func() { released <- r.Release(context.Background(), Immediate) }()
		nativeWait(t, r.DSDSink, "the escalation", func() bool { return r.mode == Immediate })
		r.k.advanceNow(2*time.Second - time.Nanosecond)
		if w := r.Position().Written; w != 0 || held%2 != 1 || r.prefill != r.whole-held || !r.releaseDeadline.Equal(cutoff.Add(2*time.Second)) || len(released) != 0 {
			t.Fatalf("a track change %d frames into a prefill of %d: %d still owed, %d bits of content written, its deadline %v past the cutoff, %d answers before it; want an odd prefix, the rest owed, 0, 2 s, 0", held, r.whole, r.prefill, w, r.releaseDeadline.Sub(cutoff), len(released))
		}
		r.k.advanceNow(time.Nanosecond)
		for range 2 {
			if e := receive(t, released, "a release's answer at its deadline"); !errors.Is(e, ErrReleaseUnconfirmed) {
				t.Fatalf("a release at its deadline, the drain held: %v, want ErrReleaseUnconfirmed", e)
			}
		}
		if isClosed(r.Done()) {
			t.Fatal("the node was given up with its drain held")
		}
		letDrain()
		await(t, r.Done(), "the cleanup, once the drain returned")
		r.k.checkClosedEach(t)
	})
}

func TestAnXrunInTheRestOfAPrefillEndsItsSink(t *testing.T) {
	r := newCutRig(t, false, 200*time.Millisecond, fullBuffer, PauseKernel)
	r.cut(t)
	r.resume(t, nil)
	before := uint64(r.frames())
	r.plays(t, fakeWrite{take: 3}, fakeWrite{err: errnoEPIPE})
	await(t, r.k.when(func(k *fakeKernel) bool { return k.closes > 0 || k.total > before && starved(k) }), "the node's close, or its writer's next wait")
	if e := r.Result(); ReasonOf(e) != ReasonXrun {
		t.Fatalf("past an xrun in the rest of its prefill, the sink's result is %v; want that xrun", e)
	}
}

func TestWhatElseEndsAFirstPrefillIsNoPausesCut(t *testing.T) {
	pause := func(t *testing.T, r *cutRig) {
		go func() { _ = r.Pause(context.Background()) }()
		nativeWait(t, r.DSDSink, "the Pause registered", func() bool { return r.paused })
	}
	for _, tc := range []struct {
		name  string
		meets func(*testing.T, *cutRig) // the held write, before it goes on
		want  error                     // what the answer is, beside its reason
		why   Reason
		held  bool // the sink stands
	}{
		{"revoked", func(t *testing.T, r *cutRig) { pause(t, r); r.Revoke() }, ErrActivationFenced, ReasonCancelled, false},
		{"its_life_ended", func(t *testing.T, r *cutRig) { pause(t, r); r.end() }, context.Canceled, ReasonCancelled, false},
		{"a_track_change_alone", func(_ *testing.T, r *cutRig) { r.BeginRelease(TrackChange) }, context.Canceled, ReasonCancelled, false},
		{"an_xrun_beside_the_pause", func(t *testing.T, r *cutRig) {
			pause(t, r)
			r.k.inspect(func(k *fakeKernel) { k.writes, k.state = nil, stateXrun })
		}, errnoEPIPE, ReasonXrun, false},
		{"an_xrun_past_a_prefix", func(_ *testing.T, r *cutRig) {
			r.k.inspect(func(k *fakeKernel) { k.writes[1].err = errnoEPIPE })
		}, errnoEPIPE, ReasonXrun, false},
		{"a_finish_beside_the_pause", func(t *testing.T, r *cutRig) {
			go func() { _ = r.Finish(context.Background()) }()
			nativeWait(t, r.DSDSink, "the Finish registered", func() bool { return r.finishing })
			pause(t, r)
		}, context.Canceled, ReasonCancelled, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCutRig(t, false, time.Millisecond, heldWrite, PauseKernel)
			tc.meets(t, r)
			r.letGo()
			e := receive(t, r.answer, "the activation's answer")
			if !tc.held {
				await(t, r.Done(), "the sink's end")
			}
			if !errors.Is(e, tc.want) || ReasonOf(e) != tc.why || errors.Is(e, ErrPrefillPaused) || r.active || r.frames() > 3 || r.Position().Written != 0 {
				t.Fatalf("the activation answered %v, the run kept %v, %d frames given; want what ended it, no Pause's cut, no run kept, the prefix alone", e, r.active, r.frames())
			}
		})
	}
}
