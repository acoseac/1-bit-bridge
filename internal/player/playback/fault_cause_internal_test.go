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

// TestAFaultSelectedAtAnOpenIsToldWithNoLockHeld pins the Faulted seam
// (B1352): openFailed tells it once of a fault it selected, with the
// session's lock let go, and tells it nothing of a transport's refusal or of
// a refusal beside a standing fault.
func TestAFaultSelectedAtAnOpenIsToldWithNoLockHeld(t *testing.T) {
	type told struct {
		o    engine.OccurrenceID
		free bool
	}
	open := func(t *testing.T, standing bool, err error) []told {
		var s *session
		var got []told
		b := handMadeBackend(Config{Seams: &Seams{Faulted: func(_ engine.SessionID, o engine.OccurrenceID) {
			free := s.mu.TryLock()
			if free {
				s.mu.Unlock()
			}
			got = append(got, told{o, free})
		}}})
		s = newSession(b, 1)
		t.Cleanup(func() { endSession(t, b, s) })
		if standing {
			s.mu.Lock()
			s.causedLocked(&engine.Fault{Reason: engine.ReasonDeviceError, Detail: "b1352: the standing fault"}, errors.New("b1352: its cause"))
			s.mu.Unlock()
		}
		s.openFailed(&occ{id: 7}, err)
		return got
	}
	t.Run("a refused open on a live session", func(t *testing.T) {
		got := open(t, false, fmt.Errorf("b1352: the unit's reading: %w", context.DeadlineExceeded))
		if len(got) != 1 || got[0].o != 7 || !got[0].free {
			t.Fatalf("the seam was told %+v, want occurrence 7 once, with the session's lock free", got)
		}
	})
	t.Run("a transport's refusal", func(t *testing.T) {
		te := &transportError{rate: 44100, bits: 16, formats: []string{"S16_LE"}, err: errors.New("b1352: refused")}
		if got := open(t, false, te); len(got) != 0 {
			t.Fatalf("the seam was told %+v of a transport's refusal", got)
		}
	})
	t.Run("a refusal beside a standing fault", func(t *testing.T) {
		if got := open(t, true, errors.New("b1352: a later refusal")); len(got) != 0 {
			t.Fatalf("the seam was told %+v of a refusal beside a standing fault", got)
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
