package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/acoseac/1-bit-bridge/internal/alsapcm"
	"github.com/acoseac/1-bit-bridge/internal/player/engine"
	"io"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestNativeProbeRequiresAcknowledgement pins every default-less input gate.
func TestNativeProbeRequiresAcknowledgement(t *testing.T) {
	t.Run("valid", func(t *testing.T) {
		h := harnessRig(t)
		calls := 0
		h.env.open = func(context.Context, alsapcm.DSDConfig) (nativeTestSink, error) {
			calls++
			return nil, errors.New("test opener")
		}
		runOutputDSDTest(context.Background(), h.args, h.env, io.Discard, io.Discard)
		if calls != 1 {
			t.Fatalf("valid opener-count=%d", calls)
		}
	})
	cases := []struct {
		flag   string
		values []string
	}{{"ack-level", []string{"MISSING", "", "invalid"}}, {"format", []string{"MISSING", "unknown"}}, {"bit-rate", []string{"MISSING", "123"}}, {"seconds", []string{"MISSING", "0", "601"}}, {"pause-method", []string{"MISSING", "auto"}}, {"tail-ms", []string{"MISSING", "-1", "101"}}, {"prefill-ms", []string{"MISSING", "-1", "501"}}}
	for _, tc := range cases {
		for _, v := range tc.values {
			label := v
			if label == "" {
				label = "empty"
			}
			t.Run(tc.flag+"/"+label, func(t *testing.T) {
				h := harnessRig(t)
				base := h.args[:len(h.args)-4]
				args := []string{}
				for _, a := range base {
					if !strings.HasPrefix(a, "--"+tc.flag+"=") {
						args = append(args, a)
					}
				}
				if v != "MISSING" {
					args = append(args, "--"+tc.flag+"="+v)
				}
				args = append(args, "dsd")
				calls := 0
				env := h.env
				env.at = func(time.Time) (<-chan time.Time, func()) { return make(chan time.Time), func() {} }
				env.open = func(context.Context, alsapcm.DSDConfig) (nativeTestSink, error) {
					calls++
					return nil, errors.New("fake refusal")
				}
				var out bytes.Buffer
				code := runOutputDSDTest(context.Background(), args, env, &out, &out)
				if calls != 0 {
					t.Fatalf("opener-count: missing/invalid %s reached opener %d times", tc.flag, calls)
				}
				if code == 0 || !strings.Contains(out.String(), "--"+tc.flag) {
					t.Fatalf("exit=%d opens=%d output=%q", code, calls, out.String())
				}
			})
		}
	}
}

// TestDoPOptions: explicit DoP parses, the backend-lifecycle scenario on its
// CLI candidate included; a transport other than native or dop, DoP without
// its noise acknowledgement, and DoP in a native format are each refused,
// naming the flag to fix.
func TestDoPOptions(t *testing.T) {
	for _, tc := range []struct {
		name, transport, format, ack, names string
		extra                               []string
	}{
		{"dop", "dop", "S32_LE", "--ack-dop-noise", "", nil},
		{"transport", "pcm", "S32_LE", "--ack-dop-noise", "--transport must be", nil},
		{"noise", "dop", "S32_LE", "", "--ack-dop-noise required", nil},
		{"format", "dop", "DSD_U32_BE", "--ack-dop-noise", "--format must be", nil},
		{"backend_lifecycle", "dop", "S32_LE", "--ack-dop-noise", "", []string{"--scenario=backend-lifecycle", "--provisional-record=candidate.json"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := harnessRig(t)
			args := append([]string{"--transport=" + tc.transport}, h.args[:len(h.args)-3]...)
			if tc.ack != "" {
				args = append([]string{tc.ack}, args...)
			}
			args = setNativeArg(args, "format", tc.format)
			for _, x := range tc.extra {
				name, value, _ := strings.Cut(strings.TrimPrefix(x, "--"), "=")
				if set := setNativeArg(args, name, value); !slices.Equal(set, args) {
					args = set
				} else {
					args = append([]string{x}, args...)
				}
			}
			_, e := parseNativeOptions(args, io.Discard)
			if tc.names == "" {
				if e != nil {
					t.Fatal("explicit DoP refused:", e)
				}
				return
			}
			if e == nil || !strings.Contains(e.Error(), tc.names) {
				t.Fatalf("refusal %v, want one naming %s", e, tc.names)
			}
		})
	}
}

// stopFilterParts is a []error wrapper that is not a join.
type stopFilterParts struct{ errs []error }

func (p *stopFilterParts) Error() string   { return "parts" }
func (p *stopFilterParts) Unwrap() []error { return p.errs }

// TestAStopKeepsABackendRefusal pins withoutNativeCancellation (B1352), row
// by row: what a handled key's cancellation drops, and the release not
// confirmed and the backend refusal it keeps, unless that refusal's admission
// refused because the run had ended.
func TestAStopKeepsABackendRefusal(t *testing.T) {
	cancelled := &alsapcm.Error{Reason: alsapcm.ReasonCancelled, Err: context.Canceled}
	held := errors.Join(alsapcm.ErrReleaseUnconfirmed, context.Canceled)
	resumeRefusal := func(err error) *engine.Error {
		return &engine.Error{Reason: engine.ReasonBackend, Op: "play", Detail: "the backend could not resume", Err: err}
	}
	refusal := resumeRefusal(errors.Join(errors.New("the device could not be opened for the next transport"), cancelled))
	ended := resumeRefusal(&alsapcm.Error{Reason: alsapcm.ReasonWrongDevice, Err: fmt.Errorf("%w: %w", errNativeRunEnded, context.Canceled)})
	for _, tc := range []struct {
		name string
		in   error
		// want is "nil", "input" (the input itself) or "join" (a new join
		// whose one child is child).
		want  string
		child error
	}{
		{"R1 nil", nil, "nil", nil},
		{"R2 a cancellation", context.Canceled, "nil", nil},
		{"R3 alsapcm's cancellation", cancelled, "nil", nil},
		{"R4 a release not confirmed beside a cancellation", held, "join", alsapcm.ErrReleaseUnconfirmed},
		{"R5 that join wrapped", fmt.Errorf("held: %w", held), "input", nil},
		{"R6 a backend refusal", refusal, "input", nil},
		{"R7 a backend refusal beside a cancellation", errors.Join(refusal, context.Canceled), "join", refusal},
		{"R8 a refusal whose admission found the run ended", ended, "nil", nil},
		{"R9 that refusal beside a cancellation", errors.Join(ended, context.Canceled), "nil", nil},
		{"R10 its cause beside a release not confirmed", resumeRefusal(errors.Join(alsapcm.ErrReleaseUnconfirmed, ended.Err, errors.New("close"))), "input", nil},
		{"R11 a backend refusal in a wrapper that is not a join", &stopFilterParts{[]error{refusal}}, "join", refusal},
		{"R12 a plain error", errors.New("plain"), "input", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := withoutNativeCancellation(tc.in)
			switch tc.want {
			case "nil":
				if got != nil {
					t.Fatalf("kept %v, want it dropped", got)
				}
			case "input":
				if got != tc.in {
					t.Fatalf("got %v, want the input itself", got)
				}
			case "join":
				parts, ok := got.(interface{ Unwrap() []error })
				if got == tc.in || !ok || len(parts.Unwrap()) != 1 || parts.Unwrap()[0] != tc.child {
					t.Fatalf("got %v, want a new join of %v alone", got, tc.child)
				}
				if errors.Is(got, context.Canceled) != errors.Is(tc.child, context.Canceled) {
					t.Fatalf("got %v, which still matches the cancellation it dropped", got)
				}
			}
		})
	}
}

// TestAnAdmissionOnceTheRunEndedSaysSo pins nativeRunEnded (B1352): nil
// while the run's context runs, and once it has ended errNativeRunEnded
// beside the context's error, which the stop filter drops wrapped as the sink
// and the engine wrap an admission's refusal; a live run's refusal, wrapped
// the same way, is kept.
func TestAnAdmissionOnceTheRunEndedSaysSo(t *testing.T) {
	wrapped := func(err error) error {
		return &engine.Error{Reason: engine.ReasonBackend, Op: "play", Detail: "the backend could not resume",
			Err: &alsapcm.Error{Reason: alsapcm.ReasonWrongDevice, Op: "resume", Detail: "the check after open refused the node", Err: err}}
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	if e := nativeRunEnded(ctx); e != nil {
		t.Fatalf("an admission while the run runs: %v, want nil", e)
	}
	live := wrapped(errors.New("opened endpoint differs from contacted endpoint"))
	if got := withoutNativeCancellation(live); got != live {
		t.Fatalf("a live run's refusal: %v, want it kept", got)
	}
	cancel(&nativeStop{'s'})
	e := nativeRunEnded(ctx)
	if !errors.Is(e, errNativeRunEnded) || !errors.Is(e, context.Canceled) {
		t.Fatalf("an admission once the run ended: %v, want errNativeRunEnded beside context.Canceled", e)
	}
	if got := withoutNativeCancellation(wrapped(e)); got != nil {
		t.Fatalf("the refusal of an admission once the run ended: %v, want it dropped", got)
	}
}

// stopAnswerLike carries engine.ErrShutdownAnswer around a refusal as the
// engine's marker does: one Unwrap, and Is true for the sentinel alone.
type stopAnswerLike struct{ error }

func (s stopAnswerLike) Unwrap() error        { return s.error }
func (s stopAnswerLike) Is(target error) bool { return target == engine.ErrShutdownAnswer }

// TestOnlyAHandledStopsShutdownAnswerKeepsTheDecision pins answeredByStop
// (B1352 round 3), on which a lifecycle command keeps its decision for the
// teardown and the teardown sets the run's answer aside: an answer carrying
// the engine's shutdown marker, a waiter's or a call's waiter's, once a
// handled key has stopped the run, and no other. The ReasonClosed answers
// that carry none are not taken: a parked command's and one dispatched as the
// engine closes (closing's words), and do's once the owner has gone; nor is a
// marked answer once a signal or the --seconds deadline ended the run, or
// while it runs. The engine's own cases prove which answers carry the marker.
func TestOnlyAHandledStopsShutdownAnswerKeepsTheDecision(t *testing.T) {
	closing := func(op string) *engine.Error {
		return &engine.Error{Reason: engine.ReasonClosed, Op: op, Detail: "the engine is shutting down"}
	}
	ended := func(cause error) context.Context {
		ctx, cancel := context.WithCancelCause(context.Background())
		cancel(cause)
		return ctx
	}
	stopped, quit := ended(&nativeStop{'s'}), ended(&nativeStop{'q'})
	waiter := errors.Join(stopAnswerLike{closing("next")}, engine.ErrAfterChange)
	for _, tc := range []struct {
		name string
		ctx  context.Context
		err  error
		want bool
	}{
		{"P1 a waiter's shutdown answer after s", stopped, waiter, true},
		{"P2 a call's waiter's shutdown answer after q", quit, stopAnswerLike{closing("pause")}, true},
		{"P3 a parked command's answer", stopped, closing("pause"), false},
		{"P4 an answer dispatched as the engine closes", stopped, closing("stop"), false},
		{"P5 do's answer once the owner has gone", stopped, &engine.Error{Reason: engine.ReasonClosed, Op: "play", Detail: "the engine has shut down"}, false},
		{"P6 a waiter's shutdown answer after a signal", ended(context.Canceled), waiter, false},
		{"P7 a waiter's shutdown answer at the seconds deadline", ended(context.DeadlineExceeded), waiter, false},
		{"P8 a waiter's shutdown answer while the run runs", context.Background(), waiter, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := answeredByStop(tc.ctx, tc.err); got != tc.want {
				t.Fatalf("answeredByStop(%v) = %t, want %t", tc.err, got, tc.want)
			}
		})
	}
}
