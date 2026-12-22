//go:build nativeintegration

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/alsactl"
	"github.com/acoseac/1-bit-bridge/internal/alsapcm"
	"github.com/acoseac/1-bit-bridge/internal/player/engine"
	"github.com/acoseac/1-bit-bridge/internal/player/playback"
	"github.com/acoseac/1-bit-bridge/internal/player/playback/playbacktest"
	"github.com/acoseac/1-bit-bridge/internal/player/qualification"
)

type nativeIntegrationSink struct {
	*alsapcm.DSDSink
	events chan string
}

func (s *nativeIntegrationSink) Finish(ctx context.Context) error {
	s.events <- "finish"
	e := s.DSDSink.Finish(ctx)
	s.events <- "finish-return"
	return e
}
func (s *nativeIntegrationSink) BeginRelease(m alsapcm.ReleaseMode) {
	s.DSDSink.BeginRelease(m)
	s.events <- "cutoff"
}

type nativePromptOutput struct {
	h    *nativeHarnessRig
	hook func(string)
}

func (o nativePromptOutput) Write(b []byte) (int, error) {
	text := string(b)
	if o.hook != nil {
		o.hook(text)
	}
	for _, phrase := range []string{qualification.CalibrationPhrase, qualification.PCMConfirmation, "recorded knob position", qualification.DSDConfirmation, "DAC DSD indicator confirmed", "L/R pitch and duration correct"} {
		if strings.Contains(text, phrase) {
			o.h.events <- phrase
		}
	}
	return len(b), nil
}
func realNativeRig(t *testing.T) (*nativeHarnessRig, *alsapcm.FakeKernel, *io.PipeWriter) {
	t.Helper()
	h := harnessRig(t)
	k := alsapcm.NewFakeKernel(t)
	k.Renumber(0)
	k.HardwareFormats(2, 10, 32, 49, 50, 52)
	h.args = h.args[:len(h.args)-3] // one 3-second occurrence; all input fits in the native ring
	r, w := io.Pipe()
	t.Cleanup(func() { r.Close(); w.Close() })
	h.env.stdin = nativePipeInput{r}
	h.env.tty = true
	h.env.openPCM = func(ctx context.Context, c alsapcm.SinkConfig) (nativePCMSink, error) { return k.OpenSink(ctx, c) }
	h.env.open = func(ctx context.Context, c alsapcm.DSDConfig) (nativeTestSink, error) {
		s, e := k.OpenNativeSink(ctx, c)
		if e != nil {
			return nil, e
		}
		return &nativeIntegrationSink{s, h.events}, nil
	}
	return h, k, w
}

// nativeReportResult waits for the run's exit code and reads its report. An
// exit that is not want says why: the report's End and Error, and what the
// run printed to diagnostics, its errout, since an exit 1 with the End
// expected says nothing more (B765).
func nativeReportResult(t *testing.T, h *nativeHarnessRig, answer <-chan int, diagnostics *lockedBuffer, want int, end string) nativeReport {
	t.Helper()
	var code int
	select {
	case code = <-answer:
	case <-time.After(3 * time.Second):
		t.Fatal("key did not stop within release budget")
	}
	b, e := os.ReadFile(filepath.Join(h.dir, "report.json"))
	if e != nil {
		t.Fatalf("exit=%d want=%d, and the report does not read: %v; diagnostics %q", code, want, e, diagnostics.String())
	}
	var r nativeReport
	if e = json.Unmarshal(b, &r); e != nil {
		t.Fatal(e)
	}
	if code != want {
		t.Errorf("exit=%d want=%d: End=%s Error=%q diagnostics %q", code, want, r.End, r.Error, diagnostics.String())
	}
	if r.End != end {
		t.Errorf("serialized End=%s want=%s Error=%s", r.End, end, r.Error)
	}
	if end != "complete" && r.Contact != nil {
		t.Fatal("stopped run issued contact receipt")
	}
	return r
}
func nativeKey(w *io.PipeWriter, key byte) { _, _ = w.Write([]byte{key}) }

func TestNativeIntegrationStopEveryLeg(t *testing.T) {
	for _, scenario := range []string{"matrix", "level-check"} {
		legs := []string{"leading", "native", "trailing"}
		if scenario == "level-check" {
			legs = []string{"calibration", "leading", "native"}
		}
		for _, leg := range legs {
			for _, key := range []byte{'s', 'q'} {
				t.Run(scenario+"/"+leg+"/"+string(key), func(t *testing.T) {
					h, k, w := realNativeRig(t)
					h.args = setNativeArg(h.args, "scenario", scenario)
					if scenario == "level-check" {
						h.args = setNativeArg(h.args, "ack-level", "off-ear")
					}
					pcmOpen := h.env.openPCM
					var pcm atomic.Int32
					h.env.openPCM = func(ctx context.Context, c alsapcm.SinkConfig) (nativePCMSink, error) {
						n := pcm.Add(1)
						if (leg == "leading" && n == 1) || (leg == "trailing" && n == 2) {
							k.Hold()
						} else {
							k.Free()
						}
						return pcmOpen(ctx, c)
					}
					nativeOpen := h.env.open
					h.env.open = func(ctx context.Context, c alsapcm.DSDConfig) (nativeTestSink, error) {
						if leg == "native" {
							k.Hold()
						} else {
							k.Free()
						}
						return nativeOpen(ctx, c)
					}
					answer := make(chan int, 1)
					diagnostics := &lockedBuffer{}
					go func() {
						answer <- runOutputDSDTest(context.Background(), h.args, h.env, nativePromptOutput{h: h}, diagnostics)
					}()
					if scenario == "level-check" {
						harnessEvent(t, h, qualification.CalibrationPhrase)
						if leg == "calibration" {
							_, _ = w.Write([]byte{key, '\n'})
						} else {
							_, _ = io.WriteString(w, qualification.CalibrationPhrase+"\n")
						}
					}
					expected := 1
					if leg == "native" {
						expected = 2
						if scenario == "level-check" {
							harnessEvent(t, h, qualification.PCMConfirmation)
							_, _ = io.WriteString(w, qualification.PCMConfirmation+"\n")
							harnessEvent(t, h, "recorded knob position")
							_, _ = io.WriteString(w, "1\n")
						}
					} else if leg == "trailing" {
						expected = 3
					} else if leg == "calibration" {
						expected = 0
					}
					if leg != "calibration" {
						k.Await(t, "target leg running", func(v alsapcm.KernelView) bool { return v.Opens == expected && v.Appl > 0 && v.Starved })
						nativeKey(w, key)
					}
					end := "stopped"
					if key == 'q' {
						end = "quit"
					}
					nativeReportResult(t, h, answer, diagnostics, 0, end)
					v := k.View()
					if v.Opens != expected || v.Open {
						t.Errorf("later open or incomplete Immediate: %+v", v)
					}
					before := len(k.Given())
					k.Free()
					if len(k.Given()) != before {
						t.Fatal("write after handled key")
					}
					k.CheckClosedEach(t)
				})
			}
		}
	}
}

// nativeReleaseHold is the sink the harness's releases go through in
// TestNativeIntegrationNextInsideFinish: each TrackChange release's context
// goes to contexts as the harness asks for it, and its answer to answers;
// escalate, when set, runs as the harness asks for an Immediate release,
// before the sink has it: a test's hold on a Stop's escalation, where a
// scheduler can leave it (B765).
type nativeReleaseHold struct {
	nativeTestSink
	contexts chan context.Context
	answers  chan error
	escalate func()
}

func (s *nativeReleaseHold) Release(ctx context.Context, m alsapcm.ReleaseMode) error {
	if m == alsapcm.Immediate && s.escalate != nil {
		s.escalate()
	}
	if m == alsapcm.TrackChange {
		s.contexts <- ctx
	}
	e := s.nativeTestSink.Release(ctx, m)
	if m == alsapcm.TrackChange {
		s.answers <- e
	}
	return e
}

// nativeHold is a gate: hold blocks its callers until release, and parked
// is closed once the first is held.
func nativeHold() (hold func(), parked <-chan struct{}, release func()) {
	entered, gate := make(chan struct{}), make(chan struct{})
	var in, out sync.Once
	return func() { in.Do(func() { close(entered) }); <-gate }, entered, func() { out.Do(func() { close(gate) }) }
}

// nativeAwait waits for parked under the fake kernel's watchdog, failing at
// once, with what the run said, when the run ends first.
func nativeAwait(t *testing.T, parked <-chan struct{}, answer chan int, diagnostics *lockedBuffer, what string) {
	t.Helper()
	nativeTake(t, parked, answer, diagnostics, what)
}

// nativeTake receives one value from ch as nativeAwait waits.
func nativeTake[T any](t *testing.T, ch <-chan T, answer chan int, diagnostics *lockedBuffer, what string) T {
	t.Helper()
	timer := time.NewTimer(alsapcm.Watchdog())
	defer timer.Stop()
	select {
	case v := <-ch:
		return v
	case code := <-answer:
		answer <- code
		t.Fatalf("the run ended (exit %d: %q) before %s", code, diagnostics.String(), what)
	case <-timer.C:
		alsapcm.LogGoroutines(t)
		t.Fatalf("waited %v for %s", alsapcm.Watchdog(), what)
	}
	var zero T
	return zero
}

// TestNativeIntegrationNextInsideFinish: a next while the native sink's
// Finish waits, its TrackChange release then played out (natural), or a Stop
// landing in each window of that release, each forced: cutoff, after the
// cutoff and before the tail write, the sink's writer held in the write the
// cutoff interrupted until the Stop has ended the sink's life and both the
// life's revocation and the harness's Immediate release wait, so the writer
// reaches the tail write first, as a scheduler can run it (B765: the tail
// write took the cancellation the ended life made for a release failure,
// ErrReleaseUnconfirmed, an exit 1); tail, while the tail write waits for
// room; drain, while the drain waits. A Stop's run exits 0 as stopped, its
// cleanup confirmed, the node's close held until the Stop has reached it;
// and the TrackChange release the harness waits on outlives the Stop (its
// context, taken as the harness asked for it, is live with the close still
// held) and answers with the sink's own outcome, never the Stop's
// cancellation (B765: select could take that answer for the release's when
// both were ready; round 2: whether its answer showed it was the scheduler's,
// since a release that ran only once the sink was Done answered nil).
func TestNativeIntegrationNextInsideFinish(t *testing.T) {
	for _, stopAt := range []string{"natural", "cutoff", "tail", "drain"} {
		t.Run(stopAt, func(t *testing.T) {
			h, k, w := realNativeRig(t)
			h.args = setNativeArg(h.args, "tail-ms", "1")
			h.contact.Tuple.TailMS = 1
			b, _ := json.Marshal(h.contact)
			_ = os.WriteFile(filepath.Join(h.dir, "contact.json"), b, 0600)
			sink := &nativeReleaseHold{contexts: make(chan context.Context, 1), answers: make(chan error, 1)}
			open := h.env.open
			h.env.open = func(ctx context.Context, c alsapcm.DSDConfig) (nativeTestSink, error) {
				s, e := open(ctx, c)
				if e != nil {
					return nil, e
				}
				sink.nativeTestSink = s
				return sink, nil
			}
			var written, revoking, escalating <-chan struct{}
			var write, revoke, escalate func()
			if stopAt == "cutoff" {
				written, write = k.ParkNextWrite()
				revoking, revoke = k.ParkNextLifeEnd()
				sink.escalate, escalating, escalate = nativeHold()
				t.Cleanup(func() { write(); revoke(); escalate() })
			}
			answer := make(chan int, 1)
			diagnostics := &lockedBuffer{}
			go func() { answer <- runOutputDSDTest(context.Background(), h.args, h.env, io.Discard, diagnostics) }()
			harnessEvent(t, h, "finish")
			if stopAt == "cutoff" {
				nativeAwait(t, written, answer, diagnostics, "the writer held in its first write")
			} else {
				k.Await(t, "native buffer held", func(v alsapcm.KernelView) bool { return v.State == "RUNNING" && v.Starved })
			}
			prefix := len(k.Given())
			nativeKey(w, 'n')
			harnessEvent(t, h, "cutoff")
			harnessEvent(t, h, "finish-return")
			trackChange := nativeTake(t, sink.contexts, answer, diagnostics, "the harness asking for the TrackChange release")
			// outlived says whether the release the harness waits on kept its
			// context through the Stop: asked once the Stop's release has
			// reached the node's close, which stays held.
			outlived := func() {
				if e := trackChange.Err(); e != nil {
					t.Errorf("the TrackChange release the harness waits on ended with the Stop (%v): its answer can be the Stop's cancellation", e)
				}
			}
			end := "stopped"
			switch stopAt {
			case "natural":
				end = "complete"
				k.Free()
			case "cutoff":
				closing, closed := k.ParkNextClose()
				t.Cleanup(closed)
				nativeKey(w, 's')
				nativeAwait(t, revoking, answer, diagnostics, "the Stop ending the sink's life, its revocation held")
				nativeAwait(t, escalating, answer, diagnostics, "the Stop's Immediate release, held")
				write()
				nativeAwait(t, closing, answer, diagnostics, "the writer's release reaching the node's close")
				outlived()
				escalate()
				revoke()
				closed()
			default:
				if stopAt == "drain" {
					k.Grant(100 * time.Millisecond)
					k.Await(t, "drain waiting", func(v alsapcm.KernelView) bool { return v.Drains > 0 && v.Starved })
				} else {
					// No content write waits once the cutoff has cancelled it,
					// and a wait whose context ended is not starved: a writer
					// waiting for time waits in the tail write.
					k.Await(t, "the tail write waiting for room", func(v alsapcm.KernelView) bool { return v.Starved })
				}
				closing, closed := k.ParkNextClose()
				t.Cleanup(closed)
				nativeKey(w, 's')
				nativeAwait(t, closing, answer, diagnostics, "the Stop's release reaching the node's close")
				outlived()
				closed()
			}
			nativeReportResult(t, h, answer, diagnostics, 0, end)
			if k.View().Opens != 1 {
				t.Fatal("successor opened after last track/stop")
			}
			if stopAt == "natural" {
				want := append(append([]byte(nil), k.Given()[:prefix]...), bytes.Repeat([]byte{0x69}, 89*8)...)
				if !bytes.Equal(k.Given(), want) {
					t.Fatalf("Finish cancellation lost qualified tail: got %d bytes want %d", len(k.Given()), len(want))
				}
			}
			select {
			case e := <-sink.answers:
				if e != nil {
					t.Errorf("the TrackChange release the harness waited on answered %q; want the sink's release, confirmed", e)
				}
			case <-time.After(alsapcm.Watchdog()):
				t.Error("the TrackChange release the harness waited on never answered")
			}
			k.CheckClosedEach(t)
		})
	}
}

// nativeEscalationHold is the sink the harness activates, resumes and
// finishes through in TestNativeIntegrationStopInsideActivation: each call
// waits on the sink's answer alone, and on the harness's context's end runs
// escalate before it revokes the sink, as the sink's own cancellation arm
// does (Activate's and Resume's Revoke, Finish's Immediate release) once a
// scheduler runs it: a test's hold on that escalation (B765 round 2).
// Answered, a call returns the sink's own answer, never its context's end:
// a caller whose select took the sink's reply, ready beside its
// cancellation (round 3).
type nativeEscalationHold struct {
	nativeTestSink
	escalate func()
	answered bool
}

func (s *nativeEscalationHold) call(ctx context.Context, f func(context.Context) error) error {
	answer := make(chan error, 1)
	go func() { answer <- f(context.WithoutCancel(ctx)) }()
	if s.answered {
		return <-answer
	}
	select {
	case e := <-answer:
		return e
	case <-ctx.Done():
		s.escalate()
		s.BeginRelease(alsapcm.Immediate)
		return ctx.Err()
	}
}

func (s *nativeEscalationHold) Activate(ctx context.Context, gen uint64) error {
	return s.call(ctx, func(ctx context.Context) error { return s.nativeTestSink.Activate(ctx, gen) })
}

func (s *nativeEscalationHold) Resume(ctx context.Context) error {
	return s.call(ctx, s.nativeTestSink.Resume)
}

func (s *nativeEscalationHold) Finish(ctx context.Context) error {
	return s.call(ctx, s.nativeTestSink.Finish)
}

// TestNativeIntegrationStopInsideActivation: a Stop while the native sink
// activates or resumes, each window forced. The sink's writer is where the
// Stop lands (activation: in the admission, reading the controls; prefill:
// in the first prefill, waiting for room; resume: at the resume's STATUS
// after a kernel pause), and every escalation of the Stop is held, the
// life's revocation (ParkNextLifeEnd) and the harness's own
// (nativeEscalationHold), as a scheduler can leave them, so the writer meets
// the ended life first. The run exits 0 as stopped, the node's close reached
// while those are held (B765 round 2: the writer recorded "native activation
// fenced" or "native resume fenced after status" as the sink's fault, and
// the Stop's run exited 1; the prefill's cancellation it recorded too, a
// plain one, which the harness strips, so that case exited 0 before as well).
// The answered cases take the sink's reply for the harness's Activate or
// Resume, as a select that found it ready beside the Stop's cancellation
// can: it is the life's cancellation, and the run exits 0 (round 3: the
// reply was that plain fence, which the run reported, an exit 1).
func TestNativeIntegrationStopInsideActivation(t *testing.T) {
	for _, at := range []string{"activation", "prefill", "resume", "activation-answered", "resume-answered"} {
		t.Run(at, func(t *testing.T) {
			window, answered := strings.CutSuffix(at, "-answered")
			h, k, w := realNativeRig(t)
			sink := &nativeEscalationHold{answered: answered}
			var escalating <-chan struct{}
			var escalate func()
			sink.escalate, escalating, escalate = nativeHold()
			revoking, revoke := k.ParkNextLifeEnd()
			t.Cleanup(func() { escalate(); revoke() })
			open := h.env.open
			h.env.open = func(ctx context.Context, c alsapcm.DSDConfig) (nativeTestSink, error) {
				s, e := open(ctx, c)
				if e != nil {
					return nil, e
				}
				sink.nativeTestSink = s
				return sink, nil
			}
			letGo := func() {}
			held := make(chan struct{})
			switch window {
			case "activation":
				// The third read of the controls: the run's, the open's
				// admission's, then the activation's.
				gate := make(chan struct{})
				var once sync.Once
				letGo = func() { once.Do(func() { close(gate) }) }
				t.Cleanup(letGo)
				var reads atomic.Int32
				controls := h.env.controls
				h.env.controls = func(card int) (alsactl.Snapshot, error) {
					if reads.Add(1) == 3 {
						close(held)
						<-gate
					}
					return controls(card)
				}
			case "prefill":
				// Past the 200 ms buffer, so the first prefill waits for room.
				h.args = setNativeArg(h.args, "prefill-ms", "300")
				h.contact.Tuple.PrefillMS = 300
				b, _ := json.Marshal(h.contact)
				_ = os.WriteFile(filepath.Join(h.dir, "contact.json"), b, 0600)
			}
			answer := make(chan int, 1)
			diagnostics := &lockedBuffer{}
			go func() { answer <- runOutputDSDTest(context.Background(), h.args, h.env, io.Discard, diagnostics) }()
			switch window {
			case "activation":
				nativeAwait(t, held, answer, diagnostics, "the activation's admission reading the controls")
			case "prefill":
				// No content reaches the sink before its activation answers.
				k.Await(t, "the first prefill waiting for room", func(v alsapcm.KernelView) bool { return v.State == "RUNNING" && v.Starved })
			case "resume":
				k.Await(t, "native playback", func(v alsapcm.KernelView) bool { return v.State == "RUNNING" && v.Starved })
				nativeKey(w, ' ')
				k.Await(t, "the kernel's pause", func(v alsapcm.KernelView) bool { return v.State == "PAUSED" })
				// The pause's STATUS calls came before its PAUSE: the next is
				// the resume's, after its admission.
				var statusing <-chan struct{}
				statusing, letGo = k.ParkNextStatus()
				t.Cleanup(letGo)
				nativeKey(w, ' ')
				nativeAwait(t, statusing, answer, diagnostics, "the resume's STATUS")
			}
			closing, closed := k.ParkNextClose()
			t.Cleanup(closed)
			nativeKey(w, 's')
			nativeAwait(t, revoking, answer, diagnostics, "the Stop ending the sink's life, its revocation held")
			if !answered {
				nativeAwait(t, escalating, answer, diagnostics, "the harness's escalation of its Stop, held")
			}
			letGo()
			nativeAwait(t, closing, answer, diagnostics, "the writer's release reaching the node's close, every escalation held")
			escalate()
			revoke()
			closed()
			nativeReportResult(t, h, answer, diagnostics, 0, "stopped")
			if v := k.View(); v.Opens != 1 || v.Open {
				t.Errorf("the node after the Stop: %+v; want its one open closed", v)
			}
			k.CheckClosedEach(t)
		})
	}
}

// nativeCommandHold is the sink the harness pauses and resumes through in
// TestNativeIntegrationStopBesideAPauseOrResume: armed, it holds the next
// Pause or Resume before it reaches the sink, as a scheduler can leave the
// command loop that took a space while the Stop typed right after it ends
// the sink's life and the life's watcher revokes the sink (B765 round 3).
type nativeCommandHold struct {
	nativeTestSink
	armed atomic.Bool
	hold  func()
}

func (s *nativeCommandHold) Pause(ctx context.Context) error {
	if s.armed.CompareAndSwap(true, false) {
		s.hold()
	}
	return s.nativeTestSink.Pause(ctx)
}

func (s *nativeCommandHold) Resume(ctx context.Context) error {
	if s.armed.CompareAndSwap(true, false) {
		s.hold()
	}
	return s.nativeTestSink.Resume(ctx)
}

// TestNativeIntegrationStopBesideAPauseOrResume: a space and an s typed
// together. The console cancels the run on the s at once, and the command
// loop has taken the space: held here before its Pause or Resume reaches the
// sink until the Stop's revocation has reached the node's close. The command
// then meets the sink its life's end released and answers that life's
// cancellation, and the run exits 0 as stopped (B765 round 3: Pause answered
// "native releasing" and Resume "native resume fenced", which the run
// reported, an exit 1).
func TestNativeIntegrationStopBesideAPauseOrResume(t *testing.T) {
	for _, command := range []string{"pause", "resume"} {
		t.Run(command, func(t *testing.T) {
			h, k, w := realNativeRig(t)
			sink := &nativeCommandHold{}
			var holding <-chan struct{}
			var letGo func()
			sink.hold, holding, letGo = nativeHold()
			t.Cleanup(letGo)
			open := h.env.open
			h.env.open = func(ctx context.Context, c alsapcm.DSDConfig) (nativeTestSink, error) {
				s, e := open(ctx, c)
				if e != nil {
					return nil, e
				}
				sink.nativeTestSink = s
				return sink, nil
			}
			answer := make(chan int, 1)
			diagnostics := &lockedBuffer{}
			go func() { answer <- runOutputDSDTest(context.Background(), h.args, h.env, io.Discard, diagnostics) }()
			k.Await(t, "native playback", func(v alsapcm.KernelView) bool { return v.State == "RUNNING" && v.Starved })
			if command == "resume" {
				nativeKey(w, ' ')
				k.Await(t, "the kernel's pause", func(v alsapcm.KernelView) bool { return v.State == "PAUSED" })
			}
			sink.armed.Store(true)
			nativeKey(w, ' ')
			nativeAwait(t, holding, answer, diagnostics, "the harness's "+command+", held before the sink")
			closing, closed := k.ParkNextClose()
			t.Cleanup(closed)
			nativeKey(w, 's')
			nativeAwait(t, closing, answer, diagnostics, "the Stop's revocation reaching the node's close")
			letGo()
			closed()
			nativeReportResult(t, h, answer, diagnostics, 0, "stopped")
			if v := k.View(); v.Opens != 1 || v.Open {
				t.Errorf("the node after the Stop: %+v; want its one open closed", v)
			}
			k.CheckClosedEach(t)
		})
	}
}

func TestNativeIntegrationPCMAdmission(t *testing.T) {
	h, k, w := realNativeRig(t)
	h.args = setNativeArg(h.args, "scenario", "matrix")
	base := h.env.openPCM
	var replaced atomic.Bool
	attachment := h.env.attachment
	h.env.attachment = func(card int) (qualification.Attachment, error) {
		a, e := attachment(card)
		if replaced.Load() {
			a.DevNum++
		}
		return a, e
	}
	h.env.openPCM = func(ctx context.Context, c alsapcm.SinkConfig) (nativePCMSink, error) {
		replaced.Store(true)
		k.Free()
		return base(ctx, c)
	}
	answer := make(chan int, 1)
	diagnostics := &lockedBuffer{}
	go func() { answer <- runOutputDSDTest(context.Background(), h.args, h.env, io.Discard, diagnostics) }()
	_ = w
	r := nativeReportResult(t, h, answer, diagnostics, 1, "incomplete")
	if len(k.Given()) != 0 || k.View().Opens != 1 || !strings.Contains(r.Error, "binding/mixer reference changed") {
		t.Fatalf("reference bypassed admission: %+v %s", k.View(), r.Error)
	}
	k.CheckClosedEach(t)
}

func TestNativeIntegrationPCMDescriptor(t *testing.T) {
	for _, mode := range []string{"hash", "geometry", "same_descriptor"} {
		t.Run(mode, func(t *testing.T) {
			h, k, w := realNativeRig(t)
			h.args = setNativeArg(setNativeArg(h.args, "scenario", "level-check"), "ack-level", "off-ear")
			var opened atomic.Int32
			base := h.env.openPCM
			h.env.openPCM = func(ctx context.Context, c alsapcm.SinkConfig) (nativePCMSink, error) {
				opened.Add(1)
				if mode == "hash" {
					return nil, errors.New("unexpected replacement opener")
				}
				// Replacement after verification must not change the descriptor decoded.
				if mode == "same_descriptor" {
					path := filepath.Join(h.dir, "pcm.wav")
					if e := os.Rename(path, path+".verified"); e != nil {
						t.Error(e)
					}
					if e := os.WriteFile(path, []byte("unverified replacement"), 0600); e != nil {
						t.Error(e)
					}
				}
				k.Free()
				return base(ctx, c)
			}
			hook := func(text string) {
				if strings.Contains(text, qualification.CalibrationPhrase) && mode == "hash" {
					path := filepath.Join(h.dir, "pcm.wav")
					data, e := os.ReadFile(path)
					if e != nil {
						t.Error(e)
					}
					data[len(data)-1] ^= 0xff
					_ = os.WriteFile(path, data, 0600)
				}
			}
			// Geometry is checked again by the playback helper on its opened descriptor.
			if mode == "geometry" {
				f := h.manifest.Fixtures[0]
				f.Frames++
				e := playNativeReference(context.Background(), h.dir, f, alsapcm.Endpoint{}, nil, h.env.openPCM)
				if e == nil || opened.Load() != 0 {
					t.Fatalf("geometry reached opener: %v opens=%d", e, opened.Load())
				}
				return
			}
			answer := make(chan int, 1)
			diagnostics := &lockedBuffer{}
			go func() {
				answer <- runOutputDSDTest(context.Background(), h.args, h.env, nativePromptOutput{h: h, hook: hook}, diagnostics)
			}()
			harnessEvent(t, h, qualification.CalibrationPhrase)
			_, _ = io.WriteString(w, qualification.CalibrationPhrase+"\n")
			if mode == "hash" {
				r := nativeReportResult(t, h, answer, diagnostics, 1, "incomplete")
				if opened.Load() != 0 || !strings.Contains(r.Error, "opened fixture hash mismatch") {
					t.Fatalf("unverified replacement opened: %d %s", opened.Load(), r.Error)
				}
			} else {
				harnessEvent(t, h, qualification.PCMConfirmation)
				_, _ = io.WriteString(w, "s\n")
				nativeReportResult(t, h, answer, diagnostics, 0, "stopped")
				if len(k.Given()) != 44100*3*4 {
					t.Fatalf("did not decode verified descriptor: %d bytes", len(k.Given()))
				}
			}
		})
	}
}

func TestNativeIntegrationFingerprint(t *testing.T) {
	for _, mode := range []string{"volatile_pcm", "receipt_reuse", "volatile_mixer", "stable_value", "metadata", "membership"} {
		t.Run(mode, func(t *testing.T) {
			h, k, _ := realNativeRig(t)
			k.Free()
			before := alsactl.Snapshot{Controls: []alsactl.Control{{Interface: 3, Access: 5, Name: "Playback Channel Map", Values: []byte{0, 0}}}}
			if mode == "volatile_mixer" {
				before.Controls[0].Interface = 2
			}
			if mode == "stable_value" || mode == "metadata" || mode == "membership" {
				before.Controls[0].Interface = 2
				before.Controls[0].Access = 1
			}
			after := before
			after.Controls = append([]alsactl.Control(nil), before.Controls...)
			after.Controls[0].Values = []byte{3, 4}
			if mode == "metadata" {
				after.Controls[0].Values = before.Controls[0].Values
				after.Controls[0].Info = []byte{9}
			}
			if mode == "membership" {
				after.Controls[0].Values = before.Controls[0].Values
				after.Controls = append(after.Controls, alsactl.Control{Interface: 2, Name: "new"})
			}
			h.contact.MixerHash = before.Hash()
			b, _ := json.Marshal(h.contact)
			_ = os.WriteFile(filepath.Join(h.dir, "contact.json"), b, 0600)
			var changed atomic.Bool
			if mode == "receipt_reuse" {
				changed.Store(true)
			}
			h.env.controls = func(int) (alsactl.Snapshot, error) {
				if changed.Load() {
					return after, nil
				}
				return before, nil
			}
			base := h.env.open
			h.env.open = func(ctx context.Context, c alsapcm.DSDConfig) (nativeTestSink, error) {
				changed.Store(true)
				return base(ctx, c)
			}
			answer := make(chan int, 1)
			diagnostics := &lockedBuffer{}
			go func() { answer <- runOutputDSDTest(context.Background(), h.args, h.env, io.Discard, diagnostics) }()
			code, end := 1, "incomplete"
			if mode == "volatile_pcm" || mode == "receipt_reuse" {
				code, end = 0, "complete"
			}
			r := nativeReportResult(t, h, answer, diagnostics, code, end)
			if code == 1 && len(k.Given()) != 0 {
				t.Fatal("changed constrained controls wrote")
			}
			if mode == "volatile_pcm" {
				if len(r.ExcludedBefore) != 1 || len(r.ExcludedAfter) != 1 || len(r.ControlObservations) == 0 || !bytes.Equal(r.ExcludedAfter[0].Values, []byte{3, 4}) {
					t.Fatal("excluded values missing from report")
				}
			}
		})
	}
}

func TestNativeIntegrationStopCleanupFailure(t *testing.T) {
	for _, key := range []byte{'s', 'q'} {
		t.Run(string(key), func(t *testing.T) {
			h, k, w := realNativeRig(t)
			base := h.env.open
			h.env.open = func(ctx context.Context, c alsapcm.DSDConfig) (nativeTestSink, error) {
				s, e := base(ctx, c)
				if e != nil {
					return nil, e
				}
				return &nativeCleanupFailureSink{nativeTestSink: s}, nil
			}
			answer := make(chan int, 1)
			diagnostics := &lockedBuffer{}
			go func() { answer <- runOutputDSDTest(context.Background(), h.args, h.env, io.Discard, diagnostics) }()
			harnessEvent(t, h, "finish")
			k.Await(t, "native playback", func(v alsapcm.KernelView) bool { return v.State == "RUNNING" && v.Starved })
			nativeKey(w, key)
			end := "stopped"
			if key == 'q' {
				end = "quit"
			}
			r := nativeReportResult(t, h, answer, diagnostics, 1, end)
			if !strings.Contains(r.Error, "cleanup failure") {
				t.Fatalf("cleanup error lost: %s", r.Error)
			}
		})
	}
}

type nativeCleanupFailureSink struct{ nativeTestSink }

func (s *nativeCleanupFailureSink) Release(ctx context.Context, m alsapcm.ReleaseMode) error {
	return errors.Join(s.nativeTestSink.Release(ctx, m), alsapcm.ErrReleaseUnconfirmed, errors.New("cleanup failure"))
}

// These park beneath the real sinks, not at a replacement playback function.
func TestNativeIntegrationPendingWorkers(t *testing.T) {
	for _, name := range []string{"native_open", "pcm_open", "admission", "admission_deadline", "attachment_deadline", "teardown"} {
		t.Run(name, func(t *testing.T) {
			h, k, _ := realNativeRig(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var entered <-chan struct{}
			var release func()
			switch name {
			case "native_open", "pcm_open":
				entered, release = k.ParkNextOpen()
			case "teardown":
				entered, release = k.ParkNextClose()
				k.Free()
			case "admission", "admission_deadline", "attachment_deadline":
				in, gate := make(chan struct{}), make(chan struct{})
				entered = in
				var once sync.Once
				release = func() { once.Do(func() { close(gate) }) }
				if name == "attachment_deadline" {
					attachment := h.env.attachment
					var calls atomic.Int32
					h.env.attachment = func(card int) (qualification.Attachment, error) {
						if calls.Add(1) == 2 {
							close(in)
							<-gate
						}
						return attachment(card)
					}
				} else {
					h.env.resolve = func(context.Context, string) (nativeEndpoint, func(alsapcm.NodeInfo) error, error) {
						return nativeEndpoint{}, func(alsapcm.NodeInfo) error { close(in); <-gate; return nil }, nil
					}
				}
			}
			defer release()
			if name == "pcm_open" {
				for i, a := range h.args {
					if a == "--scenario=interactive" {
						h.args[i] = "--scenario=matrix"
					}
				}
			}
			var stopped atomic.Bool
			var reads atomic.Int32
			controls := h.env.controls
			h.env.controls = func(card int) (alsactl.Snapshot, error) {
				if stopped.Load() {
					reads.Add(1)
				}
				return controls(card)
			}
			completionObserved := make(chan struct{})
			baseOpen := h.env.open
			h.env.open = func(ctx context.Context, c alsapcm.DSDConfig) (nativeTestSink, error) {
				sink, e := baseOpen(ctx, c)
				var pending interface{ Completion() <-chan struct{} }
				if errors.As(e, &pending) {
					e = &nativeObservedPending{error: e, pending: pending, entered: completionObserved}
				}
				return sink, e
			}
			armed := make(chan time.Time, 1)
			cleanupTicks := make(chan time.Time)
			baseAt := h.env.at
			h.env.at = func(at time.Time) (<-chan time.Time, func()) {
				if at.Equal(time.Unix(5, 0)) {
					return baseAt(at)
				}
				armed <- at
				return cleanupTicks, func() {}
			}
			answer := make(chan int, 1)
			diagnostics := &lockedBuffer{}
			go func() { answer <- runOutputDSDTest(ctx, h.args, h.env, io.Discard, diagnostics) }()
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("real worker never parked")
			}
			stopped.Store(true)
			if name == "admission_deadline" || name == "attachment_deadline" {
				h.ticks <- h.env.now()
			} else if name != "teardown" {
				cancel()
				select {
				case at := <-armed:
					if !at.Equal(time.Unix(2, 0)) {
						t.Errorf("cleanup deadline=%v", at)
					}
				case <-time.After(time.Second):
					t.Fatal("cleanup clock not armed")
				}
				if name == "native_open" || name == "admission" {
					select {
					case <-completionObserved:
					case code := <-answer:
						t.Fatalf("returned without joining inner completion: %d", code)
					case <-time.After(time.Second):
						t.Fatal("inner completion fence never observed")
					}
				}
				select {
				case code := <-answer:
					t.Fatalf("returned before expiry: %d", code)
				default:
				}
				close(cleanupTicks)
			}
			if name == "teardown" {
				k.AdvanceUnwatched(2 * time.Second)
			}
			end := "incomplete"
			if name == "admission_deadline" || name == "attachment_deadline" {
				end = "deadline"
			}
			r := nativeReportResult(t, h, answer, diagnostics, 1, end)
			if !strings.Contains(r.Error, "unconfirmed") {
				t.Error("missing unconfirmed evidence", r.Error)
			}
			if reads.Load() != 0 {
				t.Error("final controls read before worker completion")
			}
			release()
			// The real node eventually closes; no successor has been opened in the meantime.
			k.Await(t, "eventual cleanup", func(v alsapcm.KernelView) bool { return v.Opens > 0 && v.Opens == v.Closes })
			k.CheckClosedEach(t)
			if reads.Load() != 0 {
				t.Error("cancelled opener read controls after returning to the caller")
			}
			if v := k.View(); v.Opens != 1 {
				t.Errorf("successor opens=%d", v.Opens)
			}
		})
	}
}

// Observe the real opener's completion fence without a wall-clock sleep.
type nativeObservedPending struct {
	error
	pending interface{ Completion() <-chan struct{} }
	entered chan struct{}
	once    sync.Once
}

func (e *nativeObservedPending) Unwrap() error { return e.error }
func (e *nativeObservedPending) Completion() <-chan struct{} {
	e.once.Do(func() { close(e.entered) })
	return e.pending.Completion()
}
func (e *nativeObservedPending) CompletionResult() error {
	if r, ok := e.pending.(interface{ CompletionResult() error }); ok {
		return r.CompletionResult()
	}
	return e.error
}

func realDoPRig(t *testing.T) (*nativeHarnessRig, *alsapcm.FakeKernel, *io.PipeWriter) {
	h, k, w := realNativeRig(t)
	k.Free()
	h.args = append([]string{"--transport=dop", "--ack-dop-noise=true"}, h.args...)
	h.args = setNativeArg(h.args, "format", "S32_LE")
	h.args = setNativeArg(setNativeArg(h.args, "scenario", "level-check"), "ack-level", "off-ear")
	h.env.gain = func(int) (bool, error) { return false, nil }
	h.env.kernel = func() (string, error) { return "fake-kernel", nil }
	pcm := make([]byte, 44+176400*3*6)
	copy(pcm, "RIFF")
	binary.LittleEndian.PutUint32(pcm[4:], uint32(len(pcm)-8))
	copy(pcm[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(pcm[16:], 16)
	binary.LittleEndian.PutUint16(pcm[20:], 1)
	binary.LittleEndian.PutUint16(pcm[22:], 2)
	binary.LittleEndian.PutUint32(pcm[24:], 176400)
	binary.LittleEndian.PutUint32(pcm[28:], 176400*6)
	binary.LittleEndian.PutUint16(pcm[32:], 6)
	binary.LittleEndian.PutUint16(pcm[34:], 24)
	copy(pcm[36:], "data")
	binary.LittleEndian.PutUint32(pcm[40:], uint32(len(pcm)-44))
	if e := os.WriteFile(filepath.Join(h.dir, "pcm.wav"), pcm, 0600); e != nil {
		t.Fatal(e)
	}
	h.manifest.Fixtures[0].Rate = 176400
	h.manifest.Fixtures[0].Frames = 176400 * 3
	h.manifest.Fixtures[0].SHA256 = fmt.Sprintf("%x", sha256.Sum256(pcm))
	h.contact.SchemaVersion = 3
	h.contact.Tuple.Transport = "dop"
	h.contact.Tuple.Format = "S32_LE"
	yes := true
	h.contact.DoP = &qualification.DoPObservations{Indicator: &yes, Channels: &yes, PitchDuration: &yes}
	writeDoPEvidence(t, h)
	return h, k, w
}
func writeDoPEvidence(t *testing.T, h *nativeHarnessRig) {
	t.Helper()
	b, e := json.Marshal(h.manifest)
	if e != nil {
		t.Fatal(e)
	}
	h.contact.ManifestHash = fmt.Sprintf("%x", sha256.Sum256(b))
	if e := os.WriteFile(filepath.Join(h.dir, "manifest.json"), b, 0600); e != nil {
		t.Fatal(e)
	}
	if b, e = json.Marshal(h.contact); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join(h.dir, "contact.json"), b, 0600); e != nil {
		t.Fatal(e)
	}
}
func TestNativeIntegrationDoPProbeRequiresAcknowledgement(t *testing.T) {
	for _, name := range []string{"level", "noise"} {
		t.Run(name, func(t *testing.T) {
			h, k, _ := realDoPRig(t)
			h.args = setNativeArg(h.args, "scenario", "matrix")
			h.env.stdin = strings.NewReader("")
			if name == "level" {
				h.args = setNativeArg(h.args, "ack-level", "")
			} else {
				h.args = setNativeArg(h.args, "ack-dop-noise", "false")
			}
			if code := runOutputDSDTest(context.Background(), h.args, h.env, io.Discard, io.Discard); code == 0 {
				t.Fatal("missing acknowledgement accepted")
			}
			if k.View().Opens != 0 || len(k.Given()) != 0 {
				t.Fatal("acknowledgement opened hardware")
			}
		})
	}
}
func TestNativeIntegrationDoPProbeEvidence(t *testing.T) {
	for _, name := range []string{"pcm_lock_only", "wrong_rate", "replug", "mixer", "missing_snapshot", "overlong", "two_fixtures", "repeated_fixture", "stable_recapture", "no_controls", "feature_unit"} {
		t.Run(name, func(t *testing.T) {
			h, k, w := realDoPRig(t)
			preflight := true
			switch name {
			case "wrong_rate":
				h.manifest.Fixtures[0].Rate = 44100
				h.manifest.Fixtures[0].Frames = 44100 * 3
			case "replug":
				h.args = setNativeArg(h.args, "scenario", "matrix")
				h.contact.Attachment.DevNum++
			case "mixer":
				h.args = setNativeArg(h.args, "scenario", "matrix")
				preflight = false
				calls := 0
				h.env.controls = func(int) (alsactl.Snapshot, error) {
					calls++
					snap := alsactl.Snapshot{}
					if calls > 1 {
						snap.Controls = []alsactl.Control{{Interface: 2, Name: "Playback Volume", Values: []byte{3}, Access: 1}}
					}
					return snap, nil
				}
			case "missing_snapshot":
				h.args = setNativeArg(h.args, "mixer-snapshot", filepath.Join(h.dir, "absent"))
			case "overlong":
				h.args = setNativeArg(h.args, "prefill-ms", "1")
				h.manifest.Fixtures[1].Frames = 2822400 * 10
				h.manifest.Fixtures[0].Frames = 176400 * 10
			case "two_fixtures":
				f := h.manifest.Fixtures[1]
				f.ID = "second"
				h.manifest.Fixtures = append(h.manifest.Fixtures, f)
				h.args = append(h.args, "second")
			case "repeated_fixture":
				h.args = append(h.args, "dsd")
			default:
				preflight = false
			}
			if name == "feature_unit" {
				h.env.gain = func(int) (bool, error) { return true, nil }
			}
			if name == "stable_recapture" {
				snap := alsactl.Snapshot{Controls: []alsactl.Control{{Interface: 2, Name: "Playback Volume", Values: []byte{7}, Access: 1}}}
				h.env.controls = func(int) (alsactl.Snapshot, error) { return snap, nil }
				h.contact.MixerHash = snap.Hash()
			}
			writeDoPEvidence(t, h)
			if name == "mixer" {
				h.env.stdin = strings.NewReader("")
				var diagnostics bytes.Buffer
				code := runOutputDSDTest(context.Background(), h.args, h.env, io.Discard, &diagnostics)
				if code == 0 || !strings.Contains(diagnostics.String(), "binding/mixer reference changed") || len(k.Given()) != 0 {
					t.Fatalf("drift admitted: code=%d writes=%d error=%s", code, len(k.Given()), diagnostics.String())
				}
				k.CheckClosedEach(t)
				return
			}
			if preflight {
				h.env.stdin = strings.NewReader("")
				var diagnostics bytes.Buffer
				code := runOutputDSDTest(context.Background(), h.args, h.env, io.Discard, &diagnostics)
				wantError := map[string]string{"two_fixtures": "exactly one fixture", "repeated_fixture": "exactly one fixture", "wrong_rate": "same-carrier", "overlong": "ten seconds", "replug": "attachment mismatch", "mixer": "evidence mismatch", "missing_snapshot": "mixer-snapshot"}[name]
				if code == 0 || k.View().Opens != 0 || !strings.Contains(diagnostics.String(), wantError) {
					t.Fatalf("preflight=%d opens=%d error=%s", code, k.View().Opens, diagnostics.String())
				}
				return
			}
			answer := make(chan int, 1)
			var diagnostics bytes.Buffer
			go func() {
				answer <- runOutputDSDTest(context.Background(), h.args, h.env, nativePromptOutput{h: h}, &diagnostics)
			}()
			for _, phrase := range []string{qualification.CalibrationPhrase, qualification.PCMConfirmation, "recorded knob position", qualification.DSDConfirmation, "DAC DSD indicator confirmed", "L/R pitch and duration correct"} {
				harnessEvent(t, h, phrase)
				response := phrase
				if phrase == "recorded knob position" {
					response = "stable position 7"
				}
				if name == "pcm_lock_only" && phrase == "DAC DSD indicator confirmed" {
					response = "PCM lock only"
				}
				_, _ = io.WriteString(w, response+"\n")
				if response == "PCM lock only" {
					break
				}
			}
			want := 0
			if name == "pcm_lock_only" {
				want = 1
			}
			code := 0
			if name == "pcm_lock_only" {
				select {
				case code = <-answer:
				case <-h.events:
					_, _ = io.WriteString(w, "L/R pitch and duration correct\n")
					code = <-answer
				}
			} else {
				code = <-answer
			}
			if code != want {
				t.Fatalf("code=%d want=%d: %s", code, want, diagnostics.String())
			}
			b, e := os.ReadFile(filepath.Join(h.dir, "report.json"))
			if e != nil {
				t.Fatal(e)
			}
			var report nativeReport
			json.Unmarshal(b, &report)
			if want == 0 {
				if report.Contact == nil || report.DoP.Validate() != nil || report.End != "complete" {
					t.Fatalf("missing receipt: %s", b)
				}
			} else if report.Contact != nil || report.Error == "" {
				t.Fatal("PCM lock issued contact")
			}
			if k.View().Opens != 2 {
				t.Fatal("expected PCM and DoP opens", k.View())
			}
			k.CheckClosedEach(t)
		})
	}
}

// TestNativeIntegrationDoPProductionRefusals: serve's and output play's
// backends, on the real engine over the fake kernel, refuse DSD with the
// effective set's named reason where it takes no DoP (B470 2d.2, decisions
// 1 and 2), and go on to play the PCM after it under the PCM-only epoch:
// under dsdMode native a DoP-only record's DSD is dsd_tuple_not_approved,
// under dop or auto with allowDoP false dop_not_allowed. No DSD sink is
// opened and no tuple published, and the PCM entry opens a PCM sink and
// plays to its end. GET /v1/outputs' view of such a player advertises no
// DSD codec and no tuple, the epoch's reason beside it, and opens nothing.
func TestNativeIntegrationDoPProductionRefusals(t *testing.T) {
	persistentMedium(t)
	dsd, e := os.ReadFile(filepath.Join("..", "..", "internal", "player", "decode", "testdata", "dsd-goldens", "dsd64.dff"))
	if e != nil {
		t.Fatal(e)
	}
	content := dopContents{"dsd": dsd, "pcm": qualifyWAV(44100)}
	for _, tc := range []struct {
		mode   string
		reason engine.Reason
		epoch  string
	}{
		{"native", playback.ReasonDSDNotApproved, "no_eligible_tuple"},
		{"dop", playback.ReasonDoPNotAllowed, "dop_not_allowed"},
		{"auto", playback.ReasonDoPNotAllowed, "dop_not_allowed"},
	} {
		for _, surface := range []string{"serve", "output_play", "api"} {
			t.Run(tc.mode+"/"+surface, func(t *testing.T) {
				k := alsapcm.NewFakeKernel(t)
				build := newServePlayerBackend
				if surface == "output_play" {
					build = newOutputPlayBackend
				}
				var natives atomic.Int32
				b := playbacktest.ApprovedWith(t, "dop_only", playbacktest.Options{Mode: tc.mode}, func(cfg playback.Config) (*playback.Backend, error) {
					cfg.Resolver = content
					cfg.OpenSink = k.OpenSink
					cfg.OpenNative = func(ctx context.Context, c alsapcm.DSDConfig) (*alsapcm.DSDSink, error) {
						natives.Add(1)
						return k.OpenNativeSink(ctx, c)
					}
					x, e := build(cfg)
					if e != nil {
						return nil, e
					}
					return x.(*playback.Backend), nil
				})
				if pol := b.Policy(); len(pol.Tuples) != 0 || pol.Reason != tc.epoch {
					t.Fatalf("published %+v (reason %q), want the PCM-only epoch for %s", pol.Tuples, pol.Reason, tc.epoch)
				}
				if surface == "api" {
					ready := make(chan struct{})
					close(ready)
					cfg := playerOutputConfig(t.TempDir(), nil)
					seedPlayerUUID(t, cfg.DataDir, thePlayerUUID)
					f := newBridgeOutput(servePlayerPlan{lists: true}, &bridgePlayer{be: b, ready: ready}, cfg).Facts(context.Background())
					for _, c := range f.Codecs {
						if c == "dsf" || c == "dff" {
							t.Fatalf("codecs %v advertise DSD from a DoP-only record", f.Codecs)
						}
					}
					if f.DSDPlayback == nil || len(f.DSDPlayback.Tuples) != 0 || f.DSDPlayback.Reason != tc.epoch || k.View().Opens != 0 {
						t.Fatalf("dsdPlayback %+v with %d opens, want no tuple, the reason %s and nothing opened", f.DSDPlayback, k.View().Opens, tc.epoch)
					}
					return
				}
				k.Free()
				eng, e := playOnEngine(t, b, "DoP production refusal engine", "dsd", "pcm")
				if e != nil {
					t.Fatalf("the PCM after the refused DSD did not play: %v", e)
				}
				skips := eng.Snapshot().Skips()
				if len(skips) != 1 {
					t.Fatalf("skips %+v, want the DSD entry's alone", skips)
				}
				for _, skip := range skips {
					if skip.Reason != tc.reason {
						t.Fatalf("the DSD entry was refused as %+v, want %s", skip, tc.reason)
					}
				}
				timer := time.NewTimer(30 * time.Second)
				defer timer.Stop()
				for {
					changed, s := eng.Changed(), eng.Snapshot()
					if len(s.Faults()) > 0 {
						t.Fatalf("the PCM faulted: %+v", s.Faults())
					}
					if s.State() == engine.Stopped && s.TrackCount() == 1 {
						break
					}
					select {
					case <-changed:
					case <-timer.C:
						t.Fatalf("the PCM never played to its end: %v, %d heard", s.State(), s.TrackCount())
					}
				}
				if v := k.View(); natives.Load() != 0 || v.Opens != 1 || v.Committed != "S32_LE" {
					t.Fatalf("%d DSD opens and the DAC %+v, want the PCM's one S32_LE open alone", natives.Load(), v)
				}
				k.CheckClosedEach(t)
			})
		}
	}
}

// TestNativeIntegrationDoPEnvelope reads a DoP contact report in both of its
// forms: the harness's report envelope, and the bare contact receipt that
// output_dsdtest.go decodes as a Contact when no envelope holds one. A
// contact the check takes reaches the hardware; each defect is refused by
// the contact check itself, with its own line and nothing else, before
// anything opens, so a run refused for any other reason (a flag, a file, a
// fixture's hash) fails here rather than passing for the wrong refusal.
func TestNativeIntegrationDoPEnvelope(t *testing.T) {
	refusals := map[string]string{
		"version":              "DoP contact report version mismatch",
		"indicator":            "DoP contact report observations incomplete",
		"listening":            "DoP contact report observations incomplete",
		"standalone_indicator": "DoP DSD indicator unconfirmed",
	}
	for _, name := range []string{"valid", "version", "indicator", "listening", "standalone_valid", "standalone_indicator"} {
		t.Run(name, func(t *testing.T) {
			h, k, _ := realDoPRig(t)
			h.args = setNativeArg(h.args, "scenario", "matrix")
			h.env.stdin = strings.NewReader("")
			if name == "standalone_indicator" {
				h.contact.DoP.Indicator = nil
			}
			// writeDoPEvidence leaves the bare contact in contact.json: the
			// standalone cases read it as it is.
			writeDoPEvidence(t, h)
			if !strings.HasPrefix(name, "standalone_") {
				yes := true
				r := nativeReport{SchemaVersion: 2, QualificationVersion: qualification.Version, End: "complete", Contact: &h.contact, DoP: &qualification.DoPObservations{Indicator: &yes, Channels: &yes, PitchDuration: &yes}}
				switch name {
				case "version":
					r.SchemaVersion = 1
				case "indicator":
					r.DoP.Indicator = nil
				case "listening":
					r.DoP.PitchDuration = nil
				}
				data, e := json.Marshal(r)
				if e != nil {
					t.Fatal(e)
				}
				if e := os.WriteFile(filepath.Join(h.dir, "contact.json"), data, 0600); e != nil {
					t.Fatal(e)
				}
			}
			var errout strings.Builder
			code := runOutputDSDTest(context.Background(), h.args, h.env, io.Discard, &errout)
			if refusal, refused := refusals[name]; refused {
				if want := "--contact-report: " + refusal + "\n"; code != 1 || errout.String() != want || k.View().Opens != 0 {
					t.Fatalf("contact %s: code=%d opens=%d errout=%q; want 1, 0 and %q", name, code, k.View().Opens, errout.String(), want)
				}
			} else if code != 1 || errout.String() != "EOF\n" || k.View().Opens == 0 {
				// The check takes the contact, and the matrix plays through to
				// confirmDoP, whose first prompt reads this rig's empty stdin:
				// the console hands it io.EOF, which runOutputDSDTest prints
				// and answers with 1, after the hardware opened.
				t.Fatalf("contact %s: code=%d opens=%d errout=%q; want 1, opens and %q", name, code, k.View().Opens, errout.String(), "EOF\n")
			}
			k.CheckClosedEach(t)
		})
	}
}

// backendScenario is a dsd-test run of a scenario that drives the real
// engine and backend (backend-lifecycle, approved-native-dop-native) on a
// qualifyBox whose DAC is the fake kernel, held until the test grants it
// time: the keys the test sends, the prompts the run prints, the scenario's
// loop as its observer sees it, and the run's end.
type backendScenario struct {
	k       *alsapcm.FakeKernel
	keys    *io.PipeWriter
	prompts chan string
	mu      sync.Mutex
	view    lifecycleView
	changed chan struct{}
	done    chan int
	errout  *lockedBuffer
	// finished closes once the run has returned and sent its code.
	finished chan struct{}
}

// lockedBuffer is a buffer the run writes while the test reads it.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// scenarioPrompts forwards each confirmation phrase the run prints.
type scenarioPrompts chan string

func (p scenarioPrompts) Write(b []byte) (int, error) {
	for _, phrase := range []string{"DAC DSD indicator confirmed", "L/R pitch and duration correct"} {
		if strings.Contains(string(b), "Type exactly: "+phrase) {
			p <- phrase
		}
	}
	return len(b), nil
}

// startBackendScenario starts dsd-test with args on q, each override applied
// after the fake openers, on a parent its cleanup cancels; a hold an override
// registers a cleanup for is let go before that cleanup cancels the run and
// closes both pipe ends, and the run is joined after them within 10 s.
func startBackendScenario(t *testing.T, q *qualifyBox, args []string, overrides ...func(*backendScenario)) *backendScenario {
	t.Helper()
	k := alsapcm.NewFakeKernel(t)
	k.HardwareFormats(2, 10, 32, 49, 50, 52)
	r, w := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	s := &backendScenario{k: k, keys: w, prompts: make(chan string, 4), changed: make(chan struct{}), done: make(chan int, 1), errout: &lockedBuffer{}, finished: make(chan struct{})}
	q.env.stdin = nativePipeInput{r}
	q.env.player.openSink = k.OpenSink
	q.env.player.openNative = k.OpenNativeSink
	q.env.player.observe = func(v lifecycleView) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.view = v
		close(s.changed)
		s.changed = make(chan struct{})
	}
	drainLoopOnCleanupWithin(t, cancel, s.finished, "the backend scenario's run", 10*time.Second, t.Errorf)
	t.Cleanup(func() {
		cancel()
		r.Close()
		w.Close()
	})
	for _, override := range overrides {
		override(s)
	}
	env := q.env
	go func() {
		defer close(s.finished)
		s.done <- runOutputDSDTest(ctx, args, env, scenarioPrompts(s.prompts), s.errout)
	}()
	return s
}

// TestNativeIntegrationBoundedDrainReportsAHeldRunAtItsBound pins
// drainLoopOnCleanupWithin, startBackendScenario's join (B1352 round 3): a run
// its cancel does not end is reported once as the bound passes and the cleanup
// returns then; one its cancel ends is joined, not reported. A watchdog frees
// the held run 5 s on, so a drain past its bound fails, never hangs. In CI only
// the integration step builds this file, and its -run is this name's prefix.
func TestNativeIntegrationBoundedDrainReportsAHeldRunAtItsBound(t *testing.T) {
	const bound, heldFor = 100 * time.Millisecond, 5 * time.Second
	for _, held := range []bool{true, false} {
		t.Run(map[bool]string{true: "held", false: "ended"}[held], func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			release, done := make(chan struct{}), make(chan struct{})
			var once sync.Once
			let := func() { once.Do(func() { close(release) }) }
			var mu sync.Mutex
			var reports []string
			start := time.Now()
			dog := time.AfterFunc(heldFor, let)
			defer dog.Stop()
			t.Run("drain", func(t *testing.T) {
				go func() {
					defer close(done)
					if held {
						<-release
					} else {
						<-ctx.Done()
					}
				}()
				drainLoopOnCleanupWithin(t, cancel, done, "the held run", bound, func(format string, args ...any) {
					mu.Lock()
					defer mu.Unlock()
					reports = append(reports, fmt.Sprintf(format, args...))
				})
			})
			took := time.Since(start)
			let()
			<-done
			mu.Lock()
			defer mu.Unlock()
			want := map[bool][]string{true: {"the held run did not exit on ctx cancel within 100ms"}}[held]
			if ctx.Err() == nil || !slices.Equal(reports, want) || took >= heldFor {
				t.Fatalf("the drain cancelled %t, reported %q and returned after %v; want cancelled, %q, within %v", ctx.Err() != nil, reports, took, want, heldFor)
			}
		})
	}
}

// await waits until the scenario's loop has seen cond hold, failing at once
// when the run ends first.
func (s *backendScenario) await(t *testing.T, what string, cond func(lifecycleView) bool) {
	t.Helper()
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	for {
		s.mu.Lock()
		v, ch := s.view, s.changed
		s.mu.Unlock()
		if v.Snapshot != nil && cond(v) {
			return
		}
		select {
		case <-ch:
		case code := <-s.done:
			s.done <- code
			t.Fatalf("the run ended (exit %d: %q) before %s", code, s.errout.String(), what)
		case <-timer.C:
			t.Fatalf("the scenario never reached %s; it last saw %v", what, v.Actions)
		}
	}
}

// key sends one key.
func (s *backendScenario) key(b byte) { nativeKey(s.keys, b) }

// grantable is a DAC the scenario may let play 20 ms more: its writer waits
// on it for time, and the stream fills, drains or holds a buffer of 8,820
// frames or more, 50 ms at DoP64's carrier. The fake plays a grant at once,
// whatever the producer has handed the writer: a writer that waits idle on
// a running stream plays the grant out of what the stream holds, and
// more than it holds would run it dry, an underrun no producer caused. A
// grant to a sink still filling is spent by its writer's idle waits.
func grantable(v alsapcm.KernelView) bool {
	return v.Starved && (v.State != "RUNNING" || v.Appl-v.Consumed >= 8820)
}

// playUntil lets the DAC play, 20 ms at a time and each once it is
// grantable, until the scenario's loop has seen cond hold; it fails at once
// when the run ends first.
func (s *backendScenario) playUntil(t *testing.T, what string, cond func(lifecycleView) bool) {
	t.Helper()
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	for {
		s.mu.Lock()
		v, ch := s.view, s.changed
		s.mu.Unlock()
		if v.Snapshot != nil && cond(v) {
			return
		}
		select {
		case <-ch:
		case <-s.k.When(grantable):
			s.k.Grant(20 * time.Millisecond)
		case code := <-s.done:
			s.done <- code
			t.Fatalf("the run ended (exit %d: %q) before %s", code, s.errout.String(), what)
		case <-timer.C:
			t.Fatalf("the scenario never reached %s; it last saw %v, the DAC %+v", what, v.Actions, s.k.View())
		}
	}
}

// answer waits for the prompt for phrase and types it.
func (s *backendScenario) answer(t *testing.T, phrase string) {
	t.Helper()
	select {
	case got := <-s.prompts:
		if got != phrase {
			t.Fatalf("the run asked for %q, want %q", got, phrase)
		}
		_, _ = io.WriteString(s.keys, phrase+"\n")
	case code := <-s.done:
		s.done <- code
		t.Fatalf("the run ended (exit %d: %q) before asking for %q", code, s.errout.String(), phrase)
	case <-time.After(30 * time.Second):
		t.Fatalf("the run never asked for %q", phrase)
	}
}

// result waits for the run's exit code.
func (s *backendScenario) result(t *testing.T) int {
	t.Helper()
	select {
	case code := <-s.done:
		return code
	case <-time.After(30 * time.Second):
		t.Fatal("the run did not end")
	}
	return 0
}

// heardAs holds while the occurrence heard is ref's and the engine is in
// state; hasActions while the evidence has counted every action named.
func heardAs(ref string, state engine.State) func(lifecycleView) bool {
	return func(v lifecycleView) bool {
		tr, ok := v.Snapshot.Track()
		return ok && tr.Ref.String() == ref && v.Snapshot.State() == state
	}
}

func hasActions(names ...string) func(lifecycleView) bool {
	return func(v lifecycleView) bool {
		for _, n := range names {
			if !slices.Contains(v.Actions, n) {
				return false
			}
		}
		return true
	}
}

// readScenarioReport is the report a run wrote, and its bytes' SHA-256.
func readScenarioReport(t *testing.T, q *qualifyBox) (nativeReport, qualification.Evidence) {
	t.Helper()
	b, e := os.ReadFile(filepath.Join(q.dir, "report.json"))
	if e != nil {
		t.Fatal(e)
	}
	var r nativeReport
	if e = json.Unmarshal(b, &r); e != nil {
		t.Fatal(e)
	}
	return r, qualification.Evidence{Path: "report.json", SHA256: fmt.Sprintf("%x", sha256.Sum256(b))}
}

// send writes one key; past 10 s it closes the pipe, joins the write and fails.
func (s *backendScenario) send(t *testing.T, b byte) {
	t.Helper()
	wrote := make(chan struct{})
	go func() { nativeKey(s.keys, b); close(wrote) }()
	select {
	case <-wrote:
		return
	case <-time.After(10 * time.Second):
		s.keys.Close()
	}
	select {
	case <-wrote:
	case <-time.After(10 * time.Second):
	}
	t.Fatalf("the run did not take the key %q within 10 s", b)
}

// within waits up to 30 s for ch, failing at once if the run ends first.
func (s *backendScenario) within(t *testing.T, what string, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case code := <-s.done:
		s.done <- code
		t.Fatalf("the run ended (exit %d: %q) before %s", code, s.errout.String(), what)
	case <-time.After(30 * time.Second):
		t.Fatalf("never saw %s; the DAC %+v", what, s.k.View())
	}
}

// parkGate holds, once armed, the first goroutine to pass it, until release.
type parkGate struct {
	armed        atomic.Bool
	parked, free chan struct{}
	once         sync.Once
}

func newParkGate() *parkGate {
	return &parkGate{parked: make(chan struct{}), free: make(chan struct{})}
}

// pass runs note and holds its caller if it is the first since the arming.
func (g *parkGate) pass(note func()) {
	if g.armed.CompareAndSwap(true, false) {
		note()
		close(g.parked)
		<-g.free
	}
}

// release lets the held goroutine go; it is idempotent.
func (g *parkGate) release() { g.once.Do(func() { close(g.free) }) }

// firstGate orders a shutdown's answer to op before op's caller looks for it
// (B1352 round 3): reply holds the owner as it sends op's reply, err; caller
// holds op's caller once its context has ended; sent closes once the owner
// has sent the reply it held.
type firstGate struct {
	op            string
	reply, caller *parkGate
	sent          chan struct{}
	err           error
	held          bool // the owner's alone
}

func newFirstGate() *firstGate {
	return &firstGate{reply: newParkGate(), caller: newParkGate(), sent: make(chan struct{})}
}

// before, after and cancelled are the gate's engine.Seams BeforeReply,
// AfterReply and CallerCancelled.
func (f *firstGate) before(op string, err error) {
	if op == f.op {
		f.reply.pass(func() { f.err, f.held = err, true })
	}
}

func (f *firstGate) after(string, error) {
	if f.held {
		f.held = false
		close(f.sent)
	}
}

func (f *firstGate) cancelled(op string) {
	if op == f.op {
		f.caller.pass(func() {})
	}
}

// dopLifecycle records q's DoP candidate for tuple (DoP to DoP too where self)
// and contact, and is the backend-lifecycle's arguments for fixtures.
func dopLifecycle(q *qualifyBox, tuple qualification.Tuple, self bool, fixtures ...string) []string {
	dop := qualification.ApprovedPolicy{ID: "dop64", Tuple: tuple, Channels: 2, Ordering: "msb", PauseReleaseSeconds: 30, Matrix: q.report("dop64-matrix.json", "matrix", tuple, nil)}
	edges := []qualification.Edge{{From: "pcm/S32_LE/176400/2/32/zero", To: qualification.NativeKey(dop)}}
	if self {
		edges = append(edges, qualification.Edge{From: qualification.NativeKey(dop), To: qualification.NativeKey(dop)})
	}
	q.record("candidate.json", "CLI candidate; not approved", 1, []qualification.ApprovedPolicy{dop}, edges, nil)
	q.write("contact.json", q.contact(tuple))
	return append([]string{"--transport=" + tuple.Transport, "--ack-dop-noise", "--format=" + tuple.Format, fmt.Sprintf("--bit-rate=%d", tuple.BitRate), "--pause-method=" + tuple.Pause,
		fmt.Sprintf("--tail-ms=%d", tuple.TailMS), fmt.Sprintf("--prefill-ms=%d", tuple.PrefillMS), "--seconds=600", "--ack-level=contact-position",
		"--manifest=" + filepath.Join(q.dir, "manifest.json"), "--fixtures=" + q.dir, "--contact-report=" + filepath.Join(q.dir, "contact.json"), "--mixer-snapshot=" + filepath.Join(q.dir, "mixer.txt"),
		"--report=" + filepath.Join(q.dir, "report.json"), "--scenario=backend-lifecycle", "--provisional-record=" + filepath.Join(q.dir, "candidate.json"), "--config=fake"}, fixtures...)
}

// stopWitness hears a scenario's stop through the harness's seams (B1352);
// its gates hold a play's reply and the first release.
type stopWitness struct {
	mu                          sync.Mutex
	stop                        *nativeStop
	starts                      []engine.SessionID
	steps                       []string
	released                    engine.SessionID
	releasedAt                  time.Time
	plays, lifecycle            []error
	cmdArmed                    bool
	cmdGot, replyErr            error
	stopped, cmdDone, releasing chan struct{}
	releaseOnce                 sync.Once
	reply, release              *parkGate
	sinks                       []*alsapcm.DSDSink

	// B1352 round 3: first orders a shutdown's answer before its caller's
	// look; cmdOp is the op armed, "" for play; heldAt and heldID are when
	// and whose release the release gate held.
	first  *firstGate
	cmdOp  string
	heldAt time.Time
	heldID engine.SessionID
}

func newStopWitness() *stopWitness {
	return &stopWitness{stopped: make(chan struct{}), cmdDone: make(chan struct{}), releasing: make(chan struct{}), reply: newParkGate(), release: newParkGate(), first: newFirstGate()}
}

// locked runs f under the witness's lock.
func (w *stopWitness) locked(f func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	f()
}

// install is the override that wires the witness into q's seams, forwarding
// the native opener unchanged, and lets its gates go at the test's end.
func (w *stopWitness) install(t *testing.T, q *qualifyBox) func(*backendScenario) {
	return func(*backendScenario) {
		t.Cleanup(w.reply.release)
		t.Cleanup(w.release.release)
		t.Cleanup(w.first.reply.release)
		t.Cleanup(w.first.caller.release)
		if q.env.player.backend == nil {
			q.env.player.backend = &playback.Seams{}
		}
		q.env.player.backend.Holding = func(id engine.SessionID) { w.locked(func() { w.starts = append(w.starts, id) }) }
		q.env.player.backend.NativeActivate = func(_ engine.OccurrenceID, step string) { w.locked(func() { w.steps = append(w.steps, step) }) }
		q.env.player.backend.Releasing = func(id engine.SessionID) {
			w.releaseOnce.Do(func() { w.released, w.releasedAt = id, time.Now(); close(w.releasing) })
			w.release.pass(func() { w.heldAt, w.heldID = time.Now(), id })
		}
		q.env.player.engine = &engine.Seams{BeforeReply: func(op string, err error) {
			if op == "play" {
				w.reply.pass(func() { w.replyErr = err })
			}
			w.first.before(op, err)
		}, AfterReply: w.first.after, CallerCancelled: w.first.cancelled}
		q.env.player.commandReturned = func(op string, err error) {
			w.locked(func() {
				if op == "play" {
					w.plays = append(w.plays, err)
					if w.cmdArmed && w.cmdOp == "" {
						w.cmdArmed, w.cmdGot = false, err
						close(w.cmdDone)
					}
				} else if w.cmdArmed && op == w.cmdOp {
					w.cmdArmed, w.cmdGot = false, err
					close(w.cmdDone)
				}
			})
		}
		q.env.player.lifecycleReturned = func(err error) { w.locked(func() { w.lifecycle = append(w.lifecycle, err) }) }
		q.env.player.stopped = func(cause error) {
			var stop *nativeStop
			w.locked(func() {
				if errors.As(cause, &stop) && w.stop == nil {
					w.stop = stop
					close(w.stopped)
				}
			})
		}
		open := q.env.player.openNative
		q.env.player.openNative = func(ctx context.Context, c alsapcm.DSDConfig) (*alsapcm.DSDSink, error) {
			sink, err := open(ctx, c)
			if sink != nil {
				w.locked(func() { w.sinks = append(w.sinks, sink) })
			}
			return sink, err
		}
	}
}

// armPlay arms the next play's return, a Resume's once the Play returned nil.
func (w *stopWitness) armPlay(t *testing.T, resume bool) {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	if resume && (len(w.plays) != 1 || w.plays[0] != nil) {
		t.Fatalf("the plays before the Resume returned %v, want the initial Play's nil alone", w.plays)
	}
	w.cmdArmed = true
}

// armCommand arms the next return of op, a lifecycle command other than play.
func (w *stopWitness) armCommand(op string) { w.locked(func() { w.cmdArmed, w.cmdOp = true, op }) }

// stopFirst sends s with the first gate's reply and caller held, then lets
// the owner send the shutdown's answer and only then the caller look for it
// (B1352 round 3). It requires the stopped hook's s and both holds within
// 1 s of s, the send before the caller's return, and that return the reply
// sent: the op's ReasonClosed with no answer, carrying ErrShutdownAnswer,
// ErrAfterChange as given. It answers when s was sent.
func (w *stopWitness) stopFirst(t *testing.T, s *backendScenario, afterChange bool) time.Time {
	t.Helper()
	f := w.first
	f.reply.armed.Store(true)
	f.caller.armed.Store(true)
	sent := time.Now()
	s.send(t, 's')
	timer := time.NewTimer(time.Until(sent.Add(time.Second)))
	defer timer.Stop()
	for _, ack := range []chan struct{}{w.stopped, f.reply.parked, f.caller.parked} {
		select {
		case <-ack:
		case <-timer.C:
			t.Fatalf("the stopped hook's stop, the owner's held %s reply and its caller's held look did not all come within 1 s of s", f.op)
		}
	}
	f.reply.release()
	awaitStep(t, "the owner's send of the held reply", f.sent)
	f.caller.release()
	awaitStep(t, "the held caller's return", w.cmdDone)
	w.mu.Lock()
	defer w.mu.Unlock()
	var e *engine.Error
	if w.stop.key != 's' || !errors.As(w.cmdGot, &e) || e.Reason != engine.ReasonClosed || e.Op != f.op || e.Err != nil || errors.Is(w.cmdGot, engine.ErrAfterChange) != afterChange || w.cmdGot != f.err || !errors.Is(w.cmdGot, engine.ErrShutdownAnswer) {
		t.Fatalf("the stop %v and the %s's return %v, the reply sent %v; want s and the reply sent, %s with no answer, ErrShutdownAnswer, ErrAfterChange %t", w.stop, f.op, w.cmdGot, f.err, engine.ReasonClosed, afterChange)
	}
	return sent
}

// awaitStep waits up to 10 s for ch alone: the run may end meanwhile.
func awaitStep(t *testing.T, what string, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("never saw %s within 10 s", what)
	}
}

// letRelease lets the release gate's held release go, failing first if it
// was held 1 s, half its bound.
func (w *stopWitness) letRelease(t *testing.T) {
	t.Helper()
	if d := time.Since(w.heldAt); d >= time.Second {
		t.Fatalf("the release was held %v, past 1 s of its 2 s bound", d)
	}
	w.release.release()
}

// stopNow sends s, requires the stopped hook's s and the armed play's admitted
// cancellation within 1 s of it, and answers when it was sent.
func (w *stopWitness) stopNow(t *testing.T, s *backendScenario) time.Time {
	t.Helper()
	sent := time.Now()
	s.send(t, 's')
	timer := time.NewTimer(time.Until(sent.Add(time.Second)))
	defer timer.Stop()
	for _, ack := range []chan struct{}{w.stopped, w.cmdDone} {
		select {
		case <-ack:
		case <-timer.C:
			t.Fatal("the stopped hook's stop and the armed play's return did not both come within 1 s of s")
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	e, ok := w.cmdGot.(*engine.Error)
	if w.stop.key != 's' || !ok || e.Reason != engine.ReasonCancelled || e.Op != "play" || !errors.Is(e, context.Canceled) || errors.Is(e, engine.ErrNotAdmitted) {
		t.Fatalf("the stop %v and the armed play's return %v; want s and an admitted cancellation", w.stop, w.cmdGot)
	}
	return sent
}

// requireClosed requires the play reply the owner holds by 1 s after sent to
// be the shutdown's: ReasonClosed, no backend answer, marked as given.
func (w *stopWitness) requireClosed(t *testing.T, sent time.Time, marked bool) {
	t.Helper()
	select {
	case <-w.reply.parked:
	case <-time.After(time.Until(sent.Add(time.Second))):
		t.Fatal("the owner held no play reply within 1 s of s")
	}
	var e *engine.Error
	if !errors.As(w.replyErr, &e) || e.Reason != engine.ReasonClosed || e.Op != "play" || e.Err != nil || errors.Is(w.replyErr, engine.ErrAfterChange) != marked {
		t.Fatalf("the held play reply %v; want play %s with no answer, ErrAfterChange %t", w.replyErr, engine.ReasonClosed, marked)
	}
}

// requireSinkCleanup requires the one native sink done within 10 s, its cleanup
// as injected says, and the DAC's opens and closes as counted, closed.
func (w *stopWitness) requireSinkCleanup(t *testing.T, k *alsapcm.FakeKernel, injected error, opens, closes int) {
	t.Helper()
	var sinks []*alsapcm.DSDSink
	w.locked(func() { sinks = slices.Clone(w.sinks) })
	if len(sinks) != 1 {
		t.Errorf("the run opened %d native sinks, want 1", len(sinks))
		return
	}
	select {
	case <-sinks[0].Done():
	case <-time.After(10 * time.Second):
		t.Errorf("the native sink was not done within 10 s")
		return
	}
	got := sinks[0].CleanupResult()
	if injected == nil && got != nil || injected != nil && (!errors.Is(got, injected) || !errors.Is(got, alsapcm.ErrReleaseUnconfirmed)) {
		t.Errorf("the native sink's cleanup %v; want %v with ErrReleaseUnconfirmed, nil for none", got, injected)
	}
	if v := k.View(); v.Opens != opens || v.Closes != closes || v.Open {
		t.Errorf("the DAC after the run: %d opens, %d closes, open %t; want %d, %d and closed", v.Opens, v.Closes, v.Open, opens, closes)
	}
}

// requirePCMCleanup requires no native sink opened and the DAC's opens and
// closes as counted, closed.
func (w *stopWitness) requirePCMCleanup(t *testing.T, k *alsapcm.FakeKernel, opens, closes int) {
	t.Helper()
	w.locked(func() {
		if len(w.sinks) != 0 {
			t.Errorf("the run opened %d native sinks, want none", len(w.sinks))
		}
	})
	if v := k.View(); v.Opens != opens || v.Closes != closes || v.Open {
		t.Errorf("the DAC after the run: %d opens, %d closes, open %t; want %d, %d and closed", v.Opens, v.Closes, v.Open, opens, closes)
	}
}

// stopOutcome is what a lifecycle keeps beside the play's cancellation: the
// Resume's refusal, the Start's by its text and cause, the release's words.
type stopOutcome struct {
	resume         *engine.Error
	start, release string
	cause          error

	// B1352 round 3: first is a shutdown-first case's, which keeps no
	// cancellation; closed is the shutdown's answer kept, as printed;
	// sessions, the sessions started (1 for 0), the first the one released.
	first    bool
	closed   string
	sessions int
}

// requireOutcome requires the one session started released, the lifecycle's
// result the cancellation and want's errors alone, and the run to say them.
func (w *stopWitness) requireOutcome(t *testing.T, s *backendScenario, q *qualifyBox, code int, want stopOutcome) {
	t.Helper()
	var results []error
	var cancelled error
	w.locked(func() {
		results, cancelled = slices.Clone(w.lifecycle), w.cmdGot
		if n := max(want.sessions, 1); len(w.starts) != n || w.starts[0] != w.released {
			t.Errorf("the sessions started %v, the release of %d; want %d, the first the one released", w.starts, w.released, n)
		}
	})
	if len(results) != 1 {
		t.Errorf("the lifecycle returned %d times, want once", len(results))
		results = append(results, nil)
	}
	var kept []string
	for _, leaf := range flattenJoined(results[0]) {
		e, _ := leaf.(*engine.Error)
		var u *engine.Unplayable
		switch {
		case !want.first && cancelled != nil && leaf == cancelled:
			kept = append(kept, "cancellation")
		case e != nil && e == want.resume:
			kept = append(kept, "resume")
		case e != nil && want.start != "" && e.Error() == want.start && errors.Is(e, want.cause) && !errors.Is(e, engine.ErrAfterChange) && !errors.Is(e, alsapcm.ErrReleaseUnconfirmed) && !errors.As(e, &u):
			kept = append(kept, "start")
		case e == nil && want.release != "" && leaf.Error() == want.release && errors.Is(leaf, alsapcm.ErrReleaseUnconfirmed):
			kept = append(kept, "release")
		case engine.ReasonOf(leaf) == engine.ReasonClosed:
			kept = append(kept, "closed")
		case leaf == engine.ErrAfterChange:
			kept = append(kept, "after change")
		default:
			kept = append(kept, fmt.Sprintf("%q (%T)", leaf, leaf))
		}
	}
	wantKept, texts := []string{"cancellation"}, []string(nil)
	if want.first {
		wantKept = nil
	}
	if want.closed != "" {
		wantKept, texts = append(wantKept, "closed", "after change"), append(texts, want.closed)
	}
	if want.resume != nil {
		wantKept, texts = append(wantKept, "resume"), append(texts, want.resume.Error())
	}
	if want.start != "" {
		wantKept, texts = append(wantKept, "start"), append(texts, want.start)
	}
	if want.release != "" {
		wantKept, texts = append(wantKept, "release"), append(texts, want.release)
	}
	if !slices.Equal(kept, wantKept) {
		t.Errorf("the lifecycle keeps %v, want %v", kept, wantKept)
	}
	text, wantCode, wantErrout := strings.Join(texts, "\n"), 0, ""
	if text != "" {
		wantCode, wantErrout = 1, text+"\n"
	}
	r, _ := readScenarioReport(t, q)
	if code != wantCode || r.Error != text || s.errout.String() != wantErrout || r.End != "stopped" || r.Contact != nil {
		t.Errorf("the run exited %d, its report's error %q, stderr %q, End %q, contact %+v; want %d, %q, %q, stopped and none", code, r.Error, s.errout.String(), r.End, r.Contact, wantCode, text, wantErrout)
	}
	s.k.CheckClosedEach(t)
}

// flattenJoined is err's leaves through every join, an *engine.Error a leaf.
func flattenJoined(err error) (leaves []error) {
	if err == nil {
		return nil
	}
	j, ok := err.(interface{ Unwrap() []error })
	if !ok {
		return []error{err}
	}
	for _, e := range j.Unwrap() {
		leaves = append(leaves, flattenJoined(e)...)
	}
	return leaves
}

// releaseDiagnostic is the diagnostic for session id's unconfirmed release.
func releaseDiagnostic(id engine.SessionID) string {
	return fmt.Sprintf("native release unconfirmed: the release of session %d was never confirmed: the device may still be held", uint64(id))
}

// refusedStartWant is a PCM Start's refusal, its sink's open refused with
// injected, as the engine decides it.
func refusedStartWant(injected error) string {
	return "player: start: backend_error: the backend could not start the session (player backend: the device could not be opened: " + injected.Error() + ")"
}

// shutdownAnswerWant is a play waiter's shutdown answer as the run prints it
// (B1352 round 3, frozen from the output before the fix).
const shutdownAnswerWant = "player: play: closed: the engine is shutting down\nrefused after the command's rule ran"

// TestNativeIntegrationDoPBackendLifecycle: dsd-test runs the DoP
// backend-lifecycle on the real engine and backend under its CLI candidate,
// through PCM edges at DoP64's own carrier and at 44.1 kHz: natural advance,
// pause past the 30 s release and its reopen, next, previous and Stop on
// DoP occurrences, every fixture heard to its end, then the DoP indicator
// and listening confirmations; and its report, promoted as the DoP policy's
// backend-lifecycle evidence with the edges it executed, passes ReadApproval.
func TestNativeIntegrationDoPBackendLifecycle(t *testing.T) {
	q := newQualifyBox(t)
	dop := qualification.ApprovedPolicy{ID: "dop64", Tuple: q.dopTuple(), Channels: 2, Ordering: "msb", PauseReleaseSeconds: 30, Matrix: q.report("dop64-matrix.json", "matrix", q.dopTuple(), nil)}
	dopKey := qualification.NativeKey(dop)
	q.record("candidate.json", "CLI candidate; not approved", 1, []qualification.ApprovedPolicy{dop}, []qualification.Edge{{From: "pcm/S32_LE/176400/2/32/zero", To: dopKey}, {From: dopKey, To: dopKey}}, nil)
	q.write("contact.json", q.contact(q.dopTuple()))
	args := []string{"--transport=dop", "--ack-dop-noise", "--format=S32_LE", "--bit-rate=2822400", "--pause-method=kernel", "--tail-ms=1", "--prefill-ms=0", "--seconds=600", "--ack-level=contact-position",
		"--manifest=" + filepath.Join(q.dir, "manifest.json"), "--fixtures=" + q.dir, "--contact-report=" + filepath.Join(q.dir, "contact.json"), "--mixer-snapshot=" + filepath.Join(q.dir, "mixer.txt"),
		"--report=" + filepath.Join(q.dir, "report.json"), "--scenario=backend-lifecycle", "--provisional-record=" + filepath.Join(q.dir, "candidate.json"), "--config=fake", "pcm176", "dsda", "dsdb", "pcm44"}
	s := startBackendScenario(t, q, args)
	s.playUntil(t, "the first DoP fixture heard after the same-carrier PCM edge", heardAs("file:2", engine.Playing))
	s.key(' ')
	s.await(t, "the DoP pause", hasActions("pause"))
	s.k.Grant(31 * time.Second)
	s.await(t, "the DoP pause's release at 30 s", hasActions("released"))
	s.k.Revoke()
	s.key(' ')
	s.playUntil(t, "the resume's reopen", hasActions("resume", "reopened"))
	s.key('n')
	s.playUntil(t, "next onto the second DoP fixture", hasActions("next"))
	s.key('p')
	s.playUntil(t, "previous back onto the first", hasActions("previous"))
	s.key('x')
	s.playUntil(t, "Stop on a DoP fixture", hasActions("stop"))
	s.key(' ')
	s.k.Free()
	s.answer(t, "DAC DSD indicator confirmed")
	s.answer(t, "L/R pitch and duration correct")
	if code := s.result(t); code != 0 {
		t.Fatalf("the DoP backend-lifecycle exited %d: %s", code, s.errout.String())
	}
	r, lifecycle := readScenarioReport(t, q)
	if r.End != "complete" || r.NativeTuple != q.dopTuple() || r.NativeCompleted < 1 || len(r.Opened) == 0 {
		t.Fatalf("the DoP backend-lifecycle report: End %s, tuple %+v, %d completed, %d DoP opens", r.End, r.NativeTuple, r.NativeCompleted, len(r.Opened))
	}
	dop.Lifecycle = lifecycle
	q.record("approved.json", qualification.ApprovalPhrase, 2, []qualification.ApprovedPolicy{dop}, r.PassedEdges, nil)
	if _, e := qualification.ReadApproval(q.dir, "approved.json", q.identity); e != nil {
		t.Fatalf("the promoted DoP backend-lifecycle report does not read: %v", e)
	}
	s.k.CheckClosedEach(t)
}

// errActivationCheck is what refuseActivation's check answers, a cancellation.
var errActivationCheck = fmt.Errorf("b1352: the activation's check after open was cut short: %w", context.Canceled)

// refuseActivation is the override that holds a DoP sink's second check after
// open, its activation's, at gate before a frame is given; let go, that check
// asks the run's own and, where it passes, answers errActivationCheck (B1352
// round 5). It wraps the opener it finds, and lets gate go at the test's end.
func refuseActivation(t *testing.T, q *qualifyBox, gate *parkGate) func(*backendScenario) {
	return func(*backendScenario) {
		t.Cleanup(gate.release)
		gate.armed.Store(true)
		open := q.env.player.openNative
		q.env.player.openNative = func(ctx context.Context, c alsapcm.DSDConfig) (*alsapcm.DSDSink, error) {
			check, opened := c.Check, false
			c.Check = func(n alsapcm.NodeInfo) error {
				activation := opened
				opened = true
				if activation {
					gate.pass(func() {})
				}
				if err := check(n); err != nil || !activation {
					return err
				}
				return errActivationCheck
			}
			return open(ctx, c)
		}
	}
}

// requireHeldActivation requires, with refuseActivation's check held, the DoP
// node open, prepared and given nothing, and its activation unanswered.
func requireHeldActivation(t *testing.T, k *alsapcm.FakeKernel, steps []string) {
	t.Helper()
	if v := k.View(); !v.Open || v.Opens != 2 || v.Closes != 1 || v.State != "PREPARED" || v.GivenBytes != v.OpenAt[1] || !slices.Contains(steps, "activate") || slices.Contains(steps, "answered") {
		t.Fatalf("the DoP activation held at its check: steps %v, the DAC %+v; want activate, unanswered, the node open, prepared and given nothing", steps, v)
	}
}

// TestNativeIntegrationRefusedResumeSurvivesStop: a backend refusal the DoP
// backend-lifecycle's loop returns survives a later s (B1352). The DoP sink's
// activation is held at its check after open; with the reporter held too, the
// engine shows a Pause and no fault. Let go, the check answers a cancellation,
// which the producer selects as the open's fault; the Resume is refused with
// ReasonBackend, which the loop returns; s comes while the teardown waits on
// the held reporter. The run exits 1, its end "stopped", its stderr the
// refusal.
func TestNativeIntegrationRefusedResumeSurvivesStop(t *testing.T) {
	q := newQualifyBox(t)
	tuple := q.dopTuple()
	dop := qualification.ApprovedPolicy{ID: "dop64", Tuple: tuple, Channels: 2, Ordering: "msb", PauseReleaseSeconds: 30, Matrix: q.report("dop64-matrix.json", "matrix", tuple, nil)}
	q.record("candidate.json", "CLI candidate; not approved", 1, []qualification.ApprovedPolicy{dop}, []qualification.Edge{{From: "pcm/S32_LE/176400/2/32/zero", To: qualification.NativeKey(dop)}}, nil)
	q.write("contact.json", q.contact(tuple))
	args := []string{"--transport=" + tuple.Transport, "--ack-dop-noise", "--format=" + tuple.Format, fmt.Sprintf("--bit-rate=%d", tuple.BitRate), "--pause-method=" + tuple.Pause,
		fmt.Sprintf("--tail-ms=%d", tuple.TailMS), fmt.Sprintf("--prefill-ms=%d", tuple.PrefillMS), "--seconds=600", "--ack-level=contact-position",
		"--manifest=" + filepath.Join(q.dir, "manifest.json"), "--fixtures=" + q.dir, "--contact-report=" + filepath.Join(q.dir, "contact.json"), "--mixer-snapshot=" + filepath.Join(q.dir, "mixer.txt"),
		"--report=" + filepath.Join(q.dir, "report.json"), "--scenario=backend-lifecycle", "--provisional-record=" + filepath.Join(q.dir, "candidate.json"), "--config=fake", "pcm176", "dsda"}
	// The reporter parks at its next step once armed, until letGo; Releasing,
	// Faulted and the native activation's steps are recorded, and so is the
	// first handled s the run is cancelled with.
	var armed atomic.Bool
	var parkOnce, letGoOnce, releasingOnce, faultedOnce sync.Once
	parked, letGo, releasing, faulted := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	release := func() { letGoOnce.Do(func() { close(letGo) }) }
	var stepsMu sync.Mutex
	var steps []string
	stops := make(chan *nativeStop, 1)
	q.env.player.backend = &playback.Seams{
		Reporting: func(engine.SessionID) {
			if armed.Load() {
				parkOnce.Do(func() { close(parked) })
				<-letGo
			}
		},
		Releasing: func(engine.SessionID) { releasingOnce.Do(func() { close(releasing) }) },
		Faulted:   func(engine.SessionID, engine.OccurrenceID) { faultedOnce.Do(func() { close(faulted) }) },
		NativeActivate: func(_ engine.OccurrenceID, step string) {
			stepsMu.Lock()
			defer stepsMu.Unlock()
			steps = append(steps, step)
		},
	}
	q.env.player.stopped = func(cause error) {
		var stop *nativeStop
		if errors.As(cause, &stop) {
			select {
			case stops <- stop:
			default:
			}
		}
	}
	check := newParkGate()
	s := startBackendScenario(t, q, args, refuseActivation(t, q, check))
	t.Cleanup(release)
	// Every wait is bounded, and lets the reporter go before it fails.
	fail := func(format string, a ...any) {
		t.Helper()
		release()
		t.Fatalf(format, a...)
	}
	within := func(what string, ch <-chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case code := <-s.done:
			s.done <- code
			fail("the run ended (exit %d: %q) before %s", code, s.errout.String(), what)
		case <-time.After(30 * time.Second):
			fail("never saw %s; the DAC %+v", what, s.k.View())
		}
	}
	viewed := func(what string, cond func(lifecycleView) bool) {
		t.Helper()
		timer := time.NewTimer(30 * time.Second)
		defer timer.Stop()
		for {
			s.mu.Lock()
			v, ch := s.view, s.changed
			s.mu.Unlock()
			if v.Snapshot != nil && cond(v) {
				return
			}
			select {
			case <-ch:
			case code := <-s.done:
				s.done <- code
				fail("the run ended (exit %d: %q) before %s", code, s.errout.String(), what)
			case <-timer.C:
				fail("the scenario never reached %s; it last saw %v", what, v.Actions)
			}
		}
	}
	// The run plays at once (executeBackendLifecycle's Play before its loop).
	// The PCM fixture plays out, 20 ms at a time once the DAC is grantable,
	// until the DoP sink opens, whose activation then holds at its check.
	for s.k.View().Opens < 2 {
		within("the DoP sink's open or a grantable DAC", s.k.When(func(v alsapcm.KernelView) bool { return v.Opens >= 2 || grantable(v) }))
		if v := s.k.View(); v.Opens < 2 && grantable(v) {
			s.k.Grant(20 * time.Millisecond)
		}
	}
	within("the DoP activation held at its check", check.parked)
	stepsMu.Lock()
	seen := slices.Clone(steps)
	stepsMu.Unlock()
	requireHeldActivation(t, s.k, seen)
	// With the reporter parked, the engine shows the pause and no fault; the
	// check let go, the producer selects its refusal as the open's fault.
	armed.Store(true)
	within("the reporter parked", parked)
	s.key(' ')
	viewed("the pause with no fault", func(v lifecycleView) bool {
		return v.Snapshot.State() == engine.Paused && len(v.Snapshot.Faults()) == 0
	})
	check.release()
	within("the open's fault selected", faulted)
	// The Resume is refused and the loop returns it: only the teardown's
	// cancel releases the session, whose release waits on the reporter.
	s.key(' ')
	within("the session's release", releasing)
	s.key('s')
	select {
	case <-stops:
	case <-time.After(time.Second):
		fail("the stopped hook heard no s within 1 s")
	}
	release()
	code := s.result(t)
	r, _ := readScenarioReport(t, q)
	if code != 1 {
		t.Errorf("the run exited %d over the refused resume, want 1; stderr %q", code, s.errout.String())
	}
	if r.End != "stopped" || r.Contact != nil {
		t.Errorf("the report: End %q, contact %+v; want stopped and none", r.End, r.Contact)
	}
	if r.Error != refusedResumeWant || s.errout.String() != refusedResumeWant+"\n" {
		t.Errorf("the report's error %q, stderr %q; want the refusal %q alone", r.Error, s.errout.String(), refusedResumeWant)
	}
	s.k.CheckClosedEach(t)
}

// TestNativeIntegrationApprovedNativeDoPNative: dsd-test's
// approved-native-dop-native plays the owner-approved native policy, then
// the approved DoP policy, then the native one again, through the real
// engine and backend: natural transitions both ways, next and previous
// across the two transports, Stop, every fixture heard to its end, then the
// DoP confirmations; and its report, promoted as the record's Transitions
// with the two native↔DoP edges it executed (schema 2), passes ReadApproval.
func TestNativeIntegrationApprovedNativeDoPNative(t *testing.T) {
	q := newQualifyBox(t)
	native, dop := q.approvedEndpoints()
	q.bundle("contacts.json", q.nativeTuple(), q.dopTuple())
	s := startBackendScenario(t, q, q.transitionArgs())
	s.playUntil(t, "the DoP fixture heard after the native one", heardAs("file:2", engine.Playing))
	s.key('n')
	s.playUntil(t, "next from DoP onto native", hasActions("next"))
	s.key('p')
	s.playUntil(t, "previous from native onto DoP", hasActions("previous"))
	s.key('x')
	s.playUntil(t, "Stop", hasActions("stop"))
	s.key(' ')
	s.k.Free()
	s.answer(t, "DAC DSD indicator confirmed")
	s.answer(t, "L/R pitch and duration correct")
	if code := s.result(t); code != 0 {
		t.Fatalf("approved-native-dop-native exited %d: %s", code, s.errout.String())
	}
	r, transition := readScenarioReport(t, q)
	cross := []qualification.Edge{{From: qualification.NativeKey(native), To: qualification.NativeKey(dop)}, {From: qualification.NativeKey(dop), To: qualification.NativeKey(native)}}
	for _, e := range cross {
		if !slices.Contains(r.PassedEdges, e) {
			t.Fatalf("the transition report did not execute %+v: %+v", e, r.PassedEdges)
		}
	}
	wantEnds := []qualification.PolicyRef{{ID: native.ID, SHA256: qualification.Digest(native)}, {ID: dop.ID, SHA256: qualification.Digest(dop)}}
	if r.End != "complete" || r.Scenario != qualification.TransitionScenario || !slices.Equal(r.Endpoints, wantEnds) {
		t.Fatalf("the transition report: End %s, scenario %s, endpoints %+v", r.End, r.Scenario, r.Endpoints)
	}
	self := []qualification.Edge{{From: qualification.NativeKey(native), To: qualification.NativeKey(native)}, {From: qualification.NativeKey(dop), To: qualification.NativeKey(dop)}}
	q.record("approved.json", qualification.ApprovalPhrase, 2, []qualification.ApprovedPolicy{native, dop}, append(self, cross...), []qualification.Evidence{transition})
	if _, e := qualification.ReadApproval(q.dir, "approved.json", q.identity); e != nil {
		t.Fatalf("the record promoted with the transition report does not read: %v", e)
	}
	s.k.CheckClosedEach(t)
}

// refusedResumeWant is C1's refusal as its run printed it (B1352, frozen in
// round 5).
const refusedResumeWant = "player: play: backend_error: the backend could not resume (the device could not be opened for the next transport: alsapcm: card 5 device 0: native activation: wrong_device: the check after open refused the node (b1352: the activation's check after open was cut short: context canceled))"

// TestNativeIntegrationQueuedRefusalSurvivesStop: C1's refused Resume,
// decided while the run is live, survives an s while the owner holds its
// reply (B1352), the release diagnostic after it where the close fails.
func TestNativeIntegrationQueuedRefusalSurvivesStop(t *testing.T) {
	t.Run("successfulClose", func(t *testing.T) { queuedRefusalSurvivesStop(t, nil) })
	t.Run("failedClose", func(t *testing.T) { queuedRefusalSurvivesStop(t, errors.New("b1352: the DoP node's close failed")) })
}

// queuedRefusalSurvivesStop is C2, the DoP node's close failing with closeErr.
func queuedRefusalSurvivesStop(t *testing.T, closeErr error) {
	q := newQualifyBox(t)
	args := dopLifecycle(q, q.dopTuple(), false, "pcm176", "dsda")
	// The reporter parks at its next step once armed.
	rep, check, w, faulted := newParkGate(), newParkGate(), newStopWitness(), make(chan struct{})
	var once sync.Once
	var faultedID engine.SessionID
	q.env.player.backend = &playback.Seams{
		Reporting: func(engine.SessionID) { rep.pass(func() {}) },
		Faulted:   func(id engine.SessionID, _ engine.OccurrenceID) { once.Do(func() { faultedID = id; close(faulted) }) },
	}
	s := startBackendScenario(t, q, args, func(*backendScenario) { t.Cleanup(rep.release) }, refuseActivation(t, q, check), w.install(t, q))
	// 20 ms at a time once grantable, under one deadline, until the DoP open.
	deadline := time.NewTimer(30 * time.Second)
	defer deadline.Stop()
	for s.k.View().Opens < 2 {
		select {
		case <-s.k.When(func(v alsapcm.KernelView) bool { return v.Opens >= 2 || grantable(v) }):
		case code := <-s.done:
			s.done <- code
			t.Fatalf("the run ended (exit %d: %q) before the DoP sink's open", code, s.errout.String())
		case <-deadline.C:
			t.Fatalf("never saw the DoP sink's open; the DAC %+v", s.k.View())
		}
		if v := s.k.View(); v.Opens < 2 && grantable(v) {
			s.k.Grant(20 * time.Millisecond)
		}
	}
	s.within(t, "the DoP activation held at its check", check.parked)
	var seen []string
	w.locked(func() { seen = slices.Clone(w.steps) })
	requireHeldActivation(t, s.k, seen)
	rep.armed.Store(true)
	s.within(t, "the reporter parked", rep.parked)
	s.send(t, ' ')
	s.await(t, "the pause with no fault", func(v lifecycleView) bool {
		return v.Snapshot.State() == engine.Paused && len(v.Snapshot.Faults()) == 0
	})
	check.release()
	s.within(t, "the open's fault selected", faulted)
	// The Resume is refused, its reply held before its delivery.
	w.armPlay(t, true)
	w.reply.armed.Store(true)
	s.send(t, ' ')
	s.within(t, "the Resume's reply held", w.reply.parked)
	b, ok := w.replyErr.(*engine.Error)
	if !ok || b.Op != "play" || b.Reason != engine.ReasonBackend || b.Detail != "the backend could not resume" || !errors.Is(b, context.Canceled) || errors.Is(b, errNativeRunEnded) || errors.Is(b, alsapcm.ErrReleaseUnconfirmed) || b.Error() != refusedResumeWant {
		t.Fatalf("the held Resume reply %v; want its backend refusal %q", w.replyErr, refusedResumeWant)
	}
	if v := s.k.View(); !v.Open || v.Opens != 2 || v.Closes != 1 {
		t.Fatalf("the DoP node with the Resume refused: %d opens, %d closes, open %t; want 2, 1 and open", v.Opens, v.Closes, v.Open)
	}
	if closeErr != nil {
		s.k.FailNextClose(closeErr)
	}
	w.stopNow(t, s)
	w.reply.release()
	s.within(t, "the session's release", w.releasing)
	rep.release()
	code := s.result(t)
	if w.released != faultedID {
		t.Errorf("the release of session %d, want the faulted session %d", w.released, faultedID)
	}
	w.requireSinkCleanup(t, s.k, closeErr, 2, 2)
	want := stopOutcome{resume: b}
	if closeErr != nil {
		want.release = releaseDiagnostic(w.released)
	}
	w.requireOutcome(t, s, q, code, want)
}

// TestNativeIntegrationStartRefusalSurvivesStop: a Start's backend refusal,
// decided while the run is live, survives an s while its session's release
// and the shutdown's marked answer to the Play are held (B1352).
func TestNativeIntegrationStartRefusalSurvivesStop(t *testing.T) {
	q := newQualifyBox(t)
	args := dopLifecycle(q, q.dopTuple(), true, "pcm176", "dsda", "dsdb", "pcm44")
	injected, w := errors.New("b1352: the PCM sink's open refused"), newStopWitness()
	w.armPlay(t, false)
	w.release.armed.Store(true)
	var opens atomic.Int32
	s := startBackendScenario(t, q, args, w.install(t, q), func(*backendScenario) {
		q.env.player.openSink = func(context.Context, alsapcm.SinkConfig) (*alsapcm.Sink, error) {
			opens.Add(1)
			return nil, injected
		}
	})
	s.within(t, "the failed Start's release held", w.release.parked)
	w.reply.armed.Store(true)
	w.requireClosed(t, w.stopNow(t, s), true)
	w.reply.release()
	if d := time.Since(w.releasedAt); d >= time.Second {
		t.Fatalf("the release was held %v, past 1 s of its 2 s bound", d)
	}
	w.release.release()
	code := s.result(t)
	if v := s.k.View(); opens.Load() != 1 || v.Opens != 0 {
		t.Errorf("the run asked for %d PCM sinks and opened %d nodes; want 1 and none", opens.Load(), v.Opens)
	}
	w.requireOutcome(t, s, q, code, stopOutcome{start: "player: start: backend_error: the backend could not start the session (player backend: the device could not be opened: " + injected.Error() + ")", cause: injected})
}

// TestNativeIntegrationCancelledReopenCloseFailure: a reopened DoP node whose
// admission s ends and whose close then fails leaves an unconfirmed release
// (B1352); the shutdown's unmarked answer to the Resume is held meanwhile.
func TestNativeIntegrationCancelledReopenCloseFailure(t *testing.T) {
	t.Run("failedClose", func(t *testing.T) { cancelledReopenCloseFailure(t, errors.New("b1352: the reopen's close failed")) })
	t.Run("successfulClose", func(t *testing.T) { cancelledReopenCloseFailure(t, nil) })
}

// cancelledReopenCloseFailure is C3, the reopened node's close failing with
// closeErr.
func cancelledReopenCloseFailure(t *testing.T, closeErr error) {
	q := newQualifyBox(t)
	args := dopLifecycle(q, q.dopTuple(), true, "pcm176", "dsda", "dsdb", "pcm44")
	attach, attachment, w := newParkGate(), q.env.attachment, newStopWitness()
	q.env.attachment = func(card int) (qualification.Attachment, error) {
		attach.pass(func() {})
		return attachment(card)
	}
	s := startBackendScenario(t, q, args, func(*backendScenario) { t.Cleanup(attach.release) }, w.install(t, q))
	s.playUntil(t, "the first DoP fixture heard after the same-carrier PCM edge", heardAs("file:2", engine.Playing))
	s.send(t, ' ')
	s.await(t, "the DoP pause", hasActions("pause"))
	s.k.Grant(31 * time.Second)
	s.await(t, "the DoP pause's release at 30 s", hasActions("released"))
	s.k.Revoke()
	before := s.k.View()
	if before.Open {
		t.Fatalf("the DoP node after its pause's release: %d opens, %d closes, open; want it closed", before.Opens, before.Closes)
	}
	w.armPlay(t, true)
	attach.armed.Store(true)
	s.send(t, ' ')
	s.within(t, "the reopen's admission held at its attachment", attach.parked)
	if v := s.k.View(); v.Opens != before.Opens+1 || !v.Open || v.Closes != before.Closes {
		t.Fatalf("the DAC with the reopen's admission held: %d opens, %d closes, open %t; want %d, %d and open", v.Opens, v.Closes, v.Open, before.Opens+1, before.Closes)
	}
	w.reply.armed.Store(true)
	sent := w.stopNow(t, s)
	w.requireClosed(t, sent, false)
	w.reply.release()
	s.within(t, "the session's release with the admission held", w.releasing)
	if closeErr != nil {
		s.k.FailNextClose(closeErr)
	}
	if d := time.Since(sent); d >= time.Second {
		t.Fatalf("the reopen's admission was still held %v after s, past 1 s", d)
	}
	attach.release()
	code := s.result(t)
	w.requireSinkCleanup(t, s.k, closeErr, before.Opens+1, before.Closes+1)
	want := stopOutcome{}
	if closeErr != nil {
		want.release = releaseDiagnostic(w.released)
	}
	w.requireOutcome(t, s, q, code, want)
}

// TestNativeIntegrationStartRefusalSurvivesShutdownAnswerFirst: C4's Start
// refusal, its session's release held, survives an s whose shutdown answer
// reaches the Play before its cancellation does (B1352 round 3).
func TestNativeIntegrationStartRefusalSurvivesShutdownAnswerFirst(t *testing.T) {
	q := newQualifyBox(t)
	args := dopLifecycle(q, q.dopTuple(), true, "pcm176", "dsda", "dsdb", "pcm44")
	injected, w := errors.New("b1352: the PCM sink's open refused"), newStopWitness()
	w.first.op = "play"
	w.armPlay(t, false)
	w.release.armed.Store(true)
	var opens atomic.Int32
	s := startBackendScenario(t, q, args, w.install(t, q), func(*backendScenario) {
		q.env.player.openSink = func(context.Context, alsapcm.SinkConfig) (*alsapcm.Sink, error) {
			opens.Add(1)
			return nil, injected
		}
	})
	s.within(t, "the failed Start's release held", w.release.parked)
	w.stopFirst(t, s, true)
	w.letRelease(t)
	code := s.result(t)
	if opens.Load() != 1 {
		t.Errorf("the run asked for %d PCM sinks, want 1", opens.Load())
	}
	w.requirePCMCleanup(t, s.k, 0, 0)
	w.requireOutcome(t, s, q, code, stopOutcome{first: true, start: refusedStartWant(injected), cause: injected})
}

// TestNativeIntegrationCancelledReopenShutdownAnswerFirst: C3's cancelled
// reopen, the shutdown's answer reaching the Resume before its cancellation
// does (B1352 round 3).
func TestNativeIntegrationCancelledReopenShutdownAnswerFirst(t *testing.T) {
	t.Run("failedClose", func(t *testing.T) {
		cancelledReopenShutdownAnswerFirst(t, errors.New("b1352: the reopen's close failed"))
	})
	t.Run("successfulClose", func(t *testing.T) { cancelledReopenShutdownAnswerFirst(t, nil) })
}

// cancelledReopenShutdownAnswerFirst is C3s, the reopened node's close
// failing with closeErr.
func cancelledReopenShutdownAnswerFirst(t *testing.T, closeErr error) {
	q := newQualifyBox(t)
	args := dopLifecycle(q, q.dopTuple(), true, "pcm176", "dsda", "dsdb", "pcm44")
	attach, attachment, w := newParkGate(), q.env.attachment, newStopWitness()
	w.first.op = "play"
	q.env.attachment = func(card int) (qualification.Attachment, error) {
		attach.pass(func() {})
		return attachment(card)
	}
	s := startBackendScenario(t, q, args, func(*backendScenario) { t.Cleanup(attach.release) }, w.install(t, q))
	s.playUntil(t, "the first DoP fixture heard after the same-carrier PCM edge", heardAs("file:2", engine.Playing))
	s.send(t, ' ')
	s.await(t, "the DoP pause", hasActions("pause"))
	s.k.Grant(31 * time.Second)
	s.await(t, "the DoP pause's release at 30 s", hasActions("released"))
	s.k.Revoke()
	before := s.k.View()
	if before.Open {
		t.Fatalf("the DoP node after its pause's release: %d opens, %d closes, open; want it closed", before.Opens, before.Closes)
	}
	w.armPlay(t, true)
	attach.armed.Store(true)
	s.send(t, ' ')
	s.within(t, "the reopen's admission held at its attachment", attach.parked)
	if v := s.k.View(); v.Opens != before.Opens+1 || !v.Open || v.Closes != before.Closes {
		t.Fatalf("the DAC with the reopen's admission held: %d opens, %d closes, open %t; want %d, %d and open", v.Opens, v.Closes, v.Open, before.Opens+1, before.Closes)
	}
	sent := w.stopFirst(t, s, false)
	s.within(t, "the session's release with the admission held", w.releasing)
	if closeErr != nil {
		s.k.FailNextClose(closeErr)
	}
	if d := time.Since(sent); d >= time.Second {
		t.Fatalf("the reopen's admission was still held %v after s, past 1 s", d)
	}
	attach.release()
	code := s.result(t)
	w.requireSinkCleanup(t, s.k, closeErr, before.Opens+1, before.Closes+1)
	want := stopOutcome{first: true}
	if closeErr != nil {
		want.release = releaseDiagnostic(w.released)
	}
	w.requireOutcome(t, s, q, code, want)
}

// TestNativeIntegrationNextStartRefusalShutdownAnswerFirst: a Next whose
// Start the backend refused, that session's release held, survives an s
// whose shutdown answer reaches the Next before its cancellation does
// (B1352 round 3).
func TestNativeIntegrationNextStartRefusalShutdownAnswerFirst(t *testing.T) {
	q := newQualifyBox(t)
	args := dopLifecycle(q, q.dopTuple(), false, "pcm176", "pcm44", "dsda")
	injected, w := errors.New("b1352: the 44.1 kHz sink's open refused"), newStopWitness()
	w.first.op = "next"
	s := startBackendScenario(t, q, args, w.install(t, q), func(*backendScenario) {
		open := q.env.player.openSink
		q.env.player.openSink = func(ctx context.Context, c alsapcm.SinkConfig) (*alsapcm.Sink, error) {
			if c.Transport.RateHz == 44100 {
				w.release.armed.Store(true)
				return nil, injected
			}
			return open(ctx, c)
		}
	})
	s.playUntil(t, "the first fixture heard", heardAs("file:1", engine.Playing))
	w.armCommand("next")
	s.send(t, 'n')
	s.within(t, "the refused Start's release held", w.release.parked)
	w.stopFirst(t, s, true)
	w.letRelease(t)
	code := s.result(t)
	w.locked(func() {
		if len(w.starts) != 2 || w.heldID != w.starts[1] {
			t.Errorf("the sessions started %v, the release held %d; want two, the second's held", w.starts, w.heldID)
		}
	})
	w.requirePCMCleanup(t, s.k, 1, 1)
	w.requireOutcome(t, s, q, code, stopOutcome{first: true, sessions: 2, start: refusedStartWant(injected), cause: injected})
}

// TestNativeIntegrationCleanPauseShutdownAnswerFirst: a Pause held in its
// sink call, the shutdown's answer reaching it before its cancellation does,
// leaves a clean stop (B1352 round 3).
func TestNativeIntegrationCleanPauseShutdownAnswerFirst(t *testing.T) {
	q := newQualifyBox(t)
	args := dopLifecycle(q, q.dopTuple(), false, "pcm176", "pcm44", "dsda")
	pause, w := newParkGate(), newStopWitness()
	w.first.op = "pause"
	q.env.player.backend = &playback.Seams{SinkCall: func(ctx context.Context) func(error) {
		if engine.PauseOrigin(ctx) != 0 {
			pause.pass(func() {})
		}
		return nil
	}}
	s := startBackendScenario(t, q, args, func(*backendScenario) { t.Cleanup(pause.release) }, w.install(t, q))
	s.playUntil(t, "the first fixture heard", heardAs("file:1", engine.Playing))
	w.armCommand("pause")
	pause.armed.Store(true)
	s.send(t, ' ')
	s.within(t, "the Pause held in its sink call", pause.parked)
	sent := w.stopFirst(t, s, false)
	if d := time.Since(sent); d >= time.Second {
		t.Fatalf("the Pause was still held %v after s, past 1 s", d)
	}
	pause.release()
	code := s.result(t)
	w.requirePCMCleanup(t, s.k, 1, 1)
	w.requireOutcome(t, s, q, code, stopOutcome{first: true})
}

// TestNativeIntegrationCleanStopShutdownAnswerFirst: an x Stop whose release
// is held, the shutdown's answer reaching it before its cancellation does,
// leaves a clean stop (B1352 round 3).
func TestNativeIntegrationCleanStopShutdownAnswerFirst(t *testing.T) {
	q := newQualifyBox(t)
	args := dopLifecycle(q, q.dopTuple(), false, "pcm176", "pcm44", "dsda")
	w := newStopWitness()
	w.first.op = "stop"
	s := startBackendScenario(t, q, args, w.install(t, q))
	s.playUntil(t, "the first fixture heard", heardAs("file:1", engine.Playing))
	w.armCommand("stop")
	w.release.armed.Store(true)
	s.send(t, 'x')
	s.within(t, "the Stop's release held", w.release.parked)
	w.stopFirst(t, s, true)
	w.letRelease(t)
	code := s.result(t)
	w.requirePCMCleanup(t, s.k, 1, 1)
	w.requireOutcome(t, s, q, code, stopOutcome{first: true})
}

// TestNativeIntegrationStartTimeoutShutdownAnswerFirst: a Start the engine
// timed out, its release held and then confirmed, keeps the shutdown's
// answer, which reached the Play before its cancellation did (B1352 round
// 3): a decision other than a backend refusal is no clean stop.
func TestNativeIntegrationStartTimeoutShutdownAnswerFirst(t *testing.T) {
	q := newQualifyBox(t)
	args := dopLifecycle(q, q.dopTuple(), false, "pcm176", "pcm44", "dsda")
	w := newStopWitness()
	w.first.op = "play"
	w.armPlay(t, false)
	w.release.armed.Store(true)
	s := startBackendScenario(t, q, args, w.install(t, q), func(*backendScenario) {
		q.env.player.openSink = func(ctx context.Context, _ alsapcm.SinkConfig) (*alsapcm.Sink, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}
	})
	s.within(t, "the timed-out Start's release held", w.release.parked)
	w.stopFirst(t, s, true)
	w.letRelease(t)
	code := s.result(t)
	w.requirePCMCleanup(t, s.k, 0, 0)
	w.requireOutcome(t, s, q, code, stopOutcome{first: true, closed: shutdownAnswerWant})
}

// TestNativeIntegrationRefusedEntryShutdownAnswerFirst: a first entry
// refused at its Start, its successor waiting on that session's held
// release, keeps the shutdown's answer, which reached the Play before its
// cancellation did (B1352 round 3): a skip is no clean stop.
func TestNativeIntegrationRefusedEntryShutdownAnswerFirst(t *testing.T) {
	q := newQualifyBox(t)
	args := dopLifecycle(q, q.dopTuple(), false, "pcm176", "pcm44", "dsda")
	w := newStopWitness()
	w.first.op = "play"
	w.armPlay(t, false)
	w.release.armed.Store(true)
	var moved error
	s := startBackendScenario(t, q, args, w.install(t, q), func(*backendScenario) {
		returned := q.env.player.commandReturned
		q.env.player.commandReturned = func(op string, err error) {
			if op == "report output" {
				e := os.Rename(filepath.Join(q.dir, "pcm176.wav"), filepath.Join(q.dir, "pcm176.away"))
				w.locked(func() { moved = e })
			}
			returned(op, err)
		}
	})
	s.within(t, "the refused entry's release held", w.release.parked)
	w.stopFirst(t, s, true)
	w.letRelease(t)
	code := s.result(t)
	w.locked(func() {
		if moved != nil || len(w.starts) != 1 || w.heldID != w.starts[0] {
			t.Errorf("the first fixture's move %v, the sessions started %v, the release held %d; want moved, one, its release held", moved, w.starts, w.heldID)
		}
	})
	w.requirePCMCleanup(t, s.k, 0, 0)
	w.requireOutcome(t, s, q, code, stopOutcome{first: true, closed: shutdownAnswerWant})
}

// lifecycleFaultWords is what the lifecycle's loop returns once a snapshot it
// reads holds a fault or a skip.
const lifecycleFaultWords = "backend lifecycle fault or refusal"

// heldPause is Cp's lifecycle played until file:1 is heard, a pause then held
// before its handoff with the engine's done kept (BeforeHandoff), the pause's
// replies and Pause sink calls counted, and the lifecycle engine kept (built)
// for a bounded read (B1352 round 4).
type heldPause struct {
	q              *qualifyBox
	w              *stopWitness
	s              *backendScenario
	handoff        *parkGate
	done           <-chan struct{}
	eng            *engine.Engine
	replies, calls atomic.Int32
}

func startHeldPause(t *testing.T) *heldPause {
	t.Helper()
	h := &heldPause{q: newQualifyBox(t), w: newStopWitness(), handoff: newParkGate()}
	args := dopLifecycle(h.q, h.q.dopTuple(), false, "pcm176", "pcm44", "dsda")
	h.q.env.player.backend = &playback.Seams{SinkCall: func(ctx context.Context) func(error) {
		if engine.PauseOrigin(ctx) != 0 {
			h.calls.Add(1)
		}
		return nil
	}}
	built := make(chan *engine.Engine, 1)
	h.s = startBackendScenario(t, h.q, args, h.w.install(t, h.q), func(*backendScenario) {
		t.Cleanup(h.handoff.release)
		sm := h.q.env.player.engine
		before := sm.BeforeReply
		sm.BeforeHandoff = func(op string, done <-chan struct{}) {
			if op == "pause" {
				h.handoff.pass(func() { h.done = done })
			}
		}
		sm.BeforeReply = func(op string, err error) {
			if op == "pause" {
				h.replies.Add(1)
			}
			before(op, err)
		}
		h.q.env.player.built = func(e *engine.Engine) { built <- e }
	})
	select {
	case h.eng = <-built:
	case <-time.After(30 * time.Second):
		t.Fatalf("the lifecycle engine was not built within 30 s: %q", h.s.errout.String())
	}
	h.s.playUntil(t, "the first fixture heard", heardAs("file:1", engine.Playing))
	h.w.armCommand("pause")
	h.handoff.armed.Store(true)
	h.s.send(t, ' ')
	h.s.within(t, "the pause held before its handoff", h.handoff.parked)
	return h
}

// stop sends s, awaits the stopped hook's stop and the engine's end, lets the
// held pause go and answers the run's exit code, requiring that the owner
// never replied to the pause nor asked a sink to pause.
func (h *heldPause) stop(t *testing.T) int {
	t.Helper()
	h.s.send(t, 's')
	awaitStep(t, "the stopped hook's stop", h.w.stopped)
	awaitStep(t, "the engine's end", h.done)
	h.handoff.release()
	code := h.s.result(t)
	if r, c := h.replies.Load(), h.calls.Load(); r != 0 || c != 0 {
		t.Errorf("the held pause had %d replies and %d Pause sink calls, want none", r, c)
	}
	return code
}

// TestNativeIntegrationCommandHeldPastTheShutdownIsNotAdmitted: a pause held
// before its handoff while s ends its context and the engine (B1352 round 4)
// never reached the owner, and the stop it returns past is clean.
func TestNativeIntegrationCommandHeldPastTheShutdownIsNotAdmitted(t *testing.T) {
	h := startHeldPause(t)
	code := h.stop(t)
	h.w.locked(func() {
		var e *engine.Error
		if !errors.As(h.w.cmdGot, &e) || e.Reason != engine.ReasonCancelled || e.Op != "pause" || !errors.Is(h.w.cmdGot, engine.ErrNotAdmitted) || !errors.Is(h.w.cmdGot, context.Canceled) || errors.Is(h.w.cmdGot, engine.ErrShutdownAnswer) {
			t.Fatalf("the held pause returned %v; want pause %s, not admitted, context.Canceled, unmarked", h.w.cmdGot, engine.ReasonCancelled)
		}
	})
	h.w.requirePCMCleanup(t, h.s.k, 1, 1)
	h.w.requireOutcome(t, h.s, h.q, code, stopOutcome{})
}

// TestNativeIntegrationFaultBesideAHeldCommandIsReported: Ch's held pause,
// file:1's sink underrun meanwhile and the engine stopped on that fault
// before s (B1352 round 4). The fault is the run's, beside the pause's raw
// return: exit 1 with the loop's words alone.
func TestNativeIntegrationFaultBesideAHeldCommandIsReported(t *testing.T) {
	h := startHeldPause(t)
	s, w := h.s, h.w
	s.k.XrunAt(s.k.View().Total + 1)
	deadline := time.NewTimer(30 * time.Second)
	defer deadline.Stop()
	for {
		changed, sn := h.eng.Changed(), h.eng.Snapshot()
		if len(sn.Faults()) == 1 && len(sn.Skips()) == 0 && sn.State() == engine.Stopped {
			break
		}
		select {
		case <-changed:
		case <-s.k.When(grantable):
			s.k.Grant(20 * time.Millisecond)
		case <-deadline.C:
			t.Fatalf("the engine never stopped on one fault: %d faults, %d skips, %s; the DAC %+v", len(sn.Faults()), len(sn.Skips()), sn.State(), s.k.View())
		}
	}
	code := h.stop(t)
	var results, got []error
	var cmd error
	w.locked(func() { results, cmd = slices.Clone(w.lifecycle), w.cmdGot })
	if len(results) == 1 {
		got = flattenJoined(results[0])
	}
	e, ok := cmd.(*engine.Error)
	if len(got) != 2 || got[0] != cmd || got[1].Error() != lifecycleFaultWords || !ok || e.Reason != engine.ReasonCancelled || e.Op != "pause" || !errors.Is(cmd, engine.ErrNotAdmitted) || !errors.Is(cmd, context.Canceled) || errors.Is(results[0], alsapcm.ErrReleaseUnconfirmed) {
		t.Fatalf("the lifecycle returned %v, the held pause %v; want that return, not admitted, and %q, no release unconfirmed", results, cmd, lifecycleFaultWords)
	}
	r, _ := readScenarioReport(t, h.q)
	if code != 1 || r.Error != lifecycleFaultWords || s.errout.String() != lifecycleFaultWords+"\n" || r.End != "stopped" || r.Contact != nil {
		t.Errorf("the run exited %d, its report's error %q, stderr %q, End %q, contact %+v; want 1, %q and a newline, stopped and none", code, r.Error, s.errout.String(), r.End, r.Contact, lifecycleFaultWords)
	}
	w.requirePCMCleanup(t, s.k, 1, 1)
	s.k.CheckClosedEach(t)
}
