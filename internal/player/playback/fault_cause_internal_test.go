package playback

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/alsapcm"
	"github.com/acoseac/1-bit-bridge/internal/player/engine"
)

// TestAFaultsCauseIsTheWholeErrorItsSiteRead pins what a fault's answer
// carries (B1332): the fault's words, with the whole error its site recorded
// the fault from in their chain, a context's end in it included. Each case
// records a fault as one site does, on a session made by hand whose
// goroutines never start, and reads one answer: it shows what that answer
// carries, never which callers reach it.
func TestAFaultsCauseIsTheWholeErrorItsSiteRead(t *testing.T) {
	t.Run("a native release past its budget", func(t *testing.T) {
		b := handMadeBackend(Config{})
		s := newSession(b, 1)
		t.Cleanup(func() { endSession(t, b, s) })
		res := errors.Join(alsapcm.ErrReleaseUnconfirmed, context.DeadlineExceeded)
		f := &engine.Fault{Reason: faultReason(res), Detail: res.Error()}
		s.mu.Lock()
		s.causedLocked(f, res) // as closeOutput records a native sink's result
		err := s.unpausedLocked()
		s.mu.Unlock()
		if err == nil || err.Error() != f.Detail {
			t.Fatalf("unpausedLocked answered %v, want the fault's words %q", err, f.Detail)
		}
		if !errors.Is(err, alsapcm.ErrReleaseUnconfirmed) {
			t.Errorf("the answer %q does not match alsapcm.ErrReleaseUnconfirmed", err)
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("the answer %q does not match context.DeadlineExceeded", err)
		}
	})
	t.Run("a refused open on a live session", func(t *testing.T) {
		b := handMadeBackend(Config{})
		s := newSession(b, 1)
		t.Cleanup(func() { endSession(t, b, s) })
		if s.openFailed(&occ{}, fmt.Errorf("b1233-fu: the unit's reading: %w", context.DeadlineExceeded)) {
			t.Fatal("openFailed took the refusal for a transport's")
		}
		s.mu.Lock()
		f := s.fault
		err := s.resumeRefusedLocked()
		s.mu.Unlock()
		if f == nil {
			t.Fatal("openFailed recorded no fault")
		}
		if err == nil || err.Error() != f.Detail {
			t.Fatalf("resumeRefusedLocked answered %v, want the fault's words %q", err, f.Detail)
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("the answer %q does not match context.DeadlineExceeded", err)
		}
	})
}

// TestAFaultSelectedLaterAnswersNoEarlierCause: a fault that replaces the
// standing one (finish's, a decode that failed after content played) answers
// its own words, with nothing of the cause recorded for the fault it
// replaced.
func TestAFaultSelectedLaterAnswersNoEarlierCause(t *testing.T) {
	b := handMadeBackend(Config{})
	s := newSession(b, 1)
	t.Cleanup(func() { endSession(t, b, s) })
	cause := errors.New("b1233-fu: the first fault's cause")
	second := &engine.Fault{Reason: engine.ReasonDecodeFailed, Detail: "b1233-fu: the second fault"}
	s.mu.Lock()
	s.causedLocked(&engine.Fault{Reason: engine.ReasonDeviceError, Detail: "b1233-fu: the first fault"}, cause)
	first := s.faultErrLocked()
	s.decodeErr = second
	s.mu.Unlock()
	if !errors.Is(first, cause) {
		t.Fatalf("the first fault's answer %q does not match its cause", first)
	}
	s.finish() // no current output: it replaces the standing fault
	s.mu.Lock()
	replaced, err := s.fault == second, s.faultErrLocked()
	s.mu.Unlock()
	if !replaced {
		t.Fatal("finish did not select the second fault")
	}
	if err.Error() != second.Detail {
		t.Errorf("the answer is %q, want the second fault's words %q", err, second.Detail)
	}
	if errors.Is(err, cause) {
		t.Errorf("the second fault's answer %q matches the first fault's cause", err)
	}
}
