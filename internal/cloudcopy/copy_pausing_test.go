package cloudcopy_test

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

// A copy is paused once the disk has that, whoever or whatever paused it. Until then it is being
// paused, and a restart can have it go on.

var errFull = errors.New("no space left on device")

// unasked requires that the library was asked for nothing since the last look at that.
func (s *scene) unasked() {
	s.t.Helper()
	if was := s.was(); len(was) != 0 {
		s.t.Errorf("the library is asked %q", was)
	}
}

// TestAPauseThatTheDiskDoesNotHave, since its write fails or hangs: whoever pressed is told so
// after a moment, and nothing more goes to the library. A restart goes on with the copy then.
// Once the disk has the pause the copy is paused, and a restart leaves it so.
func TestAPauseThatTheDiskDoesNotHave(t *testing.T) {
	for _, hangs := range []bool{false, true} {
		for _, restart := range []bool{true, false} {
			t.Run(fmt.Sprintf("its write hangs: %v, and then a restart: %v", hangs, restart), func(t *testing.T) {
				t.Parallel()
				s, h := sending(t)
				h.Hands.Free(nil)
				h.Pressed(0)
				out, died := make(chan struct{}), (<-chan struct{})(nil)
				back := sync.OnceFunc(func() { close(out) })
				t.Cleanup(back)
				switch {
				case !hangs:
					h.Fails(func() error { return errFull })
				case restart: // the bridge dies in that write
					died = h.DiesOnce(func(step string) bool {
						if step == cloudcopy.StepWrite {
							<-out
						}
						return step == cloudcopy.StepWrite
					})
				default:
					h.On(func(step string) {
						if step == cloudcopy.StepWrite {
							<-out
						}
					})
				}
				press(t, func() error { return h.Job.PauseCopy(t.Context()) })
				h.Pausing("", "")
				if !hangs {
					h.Waits(5 * time.Second) // before it tries again
				}
				h.Pausing("", "")
				s.unasked()
				back()
				if restart {
					if died != nil {
						cloudcopy.Within(t, died, "the end of the bridge")
					}
					h.Stop()
					if d := disk(t, h); d.State != cloudcopy.CopyRunning {
						t.Errorf("the disk has the copy as %q", d.State)
					}
					h.Fails(nil)
					passing(h)
					h.Again()
					s.ends(nil)
					return
				}
				if !hangs {
					h.Fails(nil)
					h.Pass(5 * time.Second)
				}
				h.Pauses("", "")
				h.Stop()
				h.Again()
				h.Pauses("", "")
				s.unasked()
				passing(h)
				press(t, func() error { return h.Job.ResumeCopy(t.Context(), h.Here()) })
				s.ends(nil)
			})
		}
	}
}

// TestPressesOnACopyThatIsBeingPaused are taken as on one that is paused: a resume has it go on,
// a cancel ends it, and a sign-out takes it away. A second pause has the disk asked again at
// once.
func TestPressesOnACopyThatIsBeingPaused(t *testing.T) {
	// begins is a copy whose pause the disk does not take, and which waits to try that again.
	begins := func(t *testing.T) (*scene, *cloudcopy.Home) {
		t.Helper()
		t.Parallel()
		s, h := sending(t)
		h.Hands.Free(nil)
		h.Pressed(0)
		h.Fails(func() error { return errFull })
		press(t, func() error { return h.Job.PauseCopy(t.Context()) })
		h.Pausing("", "")
		h.Waits(5 * time.Second)
		return s, h
	}
	t.Run("a second pause", func(t *testing.T) {
		s, h := begins(t)
		press(t, func() error { return h.Job.PauseCopy(t.Context()) })
		h.Waits(5 * time.Second) // it was tried once more, and waits as after the first time
		h.Pausing("", "")
		h.Fails(nil)
		h.Pressed(time.Hour)
		press(t, func() error { return h.Job.PauseCopy(t.Context()) })
		if st := h.Copy(); st.State != cloudcopy.CopyPaused {
			t.Errorf("once the second pause is answered the copy is %s", brief(st))
		}
		h.Pauses("", "")
		s.unasked()
	})
	t.Run("a resume", func(t *testing.T) {
		s, h := begins(t)
		h.Fails(nil)
		passing(h)
		press(t, func() error { return h.Job.ResumeCopy(t.Context(), h.Here()) })
		s.ends(nil)
	})
	t.Run("a resume that the disk does not take either", func(t *testing.T) {
		s, h := begins(t)
		h.Pressed(time.Hour)
		press(t, func() error { return h.Job.ResumeCopy(t.Context(), h.Here()) })
		h.Pausing("own-files", "")
		h.Waits(5 * time.Second)
		press(t, func() error { h.Pressed(0); return h.Job.PauseCopy(t.Context()) })
		h.Waits(5 * time.Second)
		h.Pausing("own-files", "") // for the same reason
		h.Fails(nil)
		h.Pass(5 * time.Second)
		h.Pauses("own-files", "")
		s.unasked()
		passing(h)
		press(t, func() error { return h.Job.ResumeCopy(t.Context(), h.Here()) })
		s.ends(nil)
	})
	t.Run("a cancel", func(t *testing.T) {
		s, h := begins(t)
		h.Fails(nil)
		h.Pressed(time.Hour)
		press(t, func() error { return h.Job.CancelCopy(t.Context()) })
		if d := disk(t, h); d.State != cloudcopy.CopyCancelled {
			t.Errorf("the disk has the copy as %q", d.State)
		}
		h.Leaves()
		if was := s.was(); !slices.Equal(was, []string{"delete"}) {
			t.Errorf("after the cancel the library is asked %q", was)
		}
		s.open(0)
	})
	t.Run("a sign-out", func(t *testing.T) {
		s, h := begins(t)
		signOut(t, h)
		s.unasked()
	})
}

// TestACopyThatPausesByItself, since the library is full, is being paused for that while the disk
// does not have it, and then paused for the same, also after a restart. Nothing goes to the
// library in between.
func TestACopyThatPausesByItself(t *testing.T) {
	for _, hangs := range []bool{false, true} {
		t.Run(fmt.Sprintf("its write hangs: %v", hangs), func(t *testing.T) {
			t.Parallel()
			s := pair2(t)
			h, writes, out := s.home, 0, make(chan struct{})
			back := sync.OnceFunc(func() { close(out) })
			t.Cleanup(back)
			s.free.Store(1000)
			h.Hands.Free(nil)
			h.Fails(func() error {
				if writes++; writes != 2 { // the first is that the copy is under way
					return nil
				}
				if hangs {
					<-out
					return nil
				}
				return errFull
			})
			h.Begin()
			st := h.Pausing("library-full", "")
			if !strings.Contains(st.Message, "no room") || st.ShortBytes == 0 {
				t.Errorf("the copy is %s", brief(st))
			}
			if was := strings.Join(s.was(), " "); was != "check capacity" {
				t.Errorf("the library was asked %q", was)
			}
			if !hangs {
				h.Waits(5 * time.Second)
				h.Pass(5 * time.Second)
			}
			back()
			for range 2 {
				if now := h.Pauses("library-full", ""); now.Kind != st.Kind || now.Cause != st.Cause || now.ShortBytes != st.ShortBytes {
					t.Errorf("the copy is %s, and was being paused as %s", brief(now), brief(st))
				}
				h.Stop()
				h.Again()
			}
			s.unasked()
			s.free.Store(1 << 40)
			passing(h)
			press(t, func() error { return h.Job.ResumeCopy(t.Context(), h.Here()) })
			s.ends(nil)
		})
	}
}

// TestACopyThatTheDiskDoesNotTake is being paused from its first write on, and sends nothing.
// Once the disk has it, it is paused until somebody resumes it.
func TestACopyThatTheDiskDoesNotTake(t *testing.T) {
	s := pair2(t)
	h := s.home
	h.Hands.Free(nil)
	h.Pressed(time.Hour)
	h.Fails(func() error { return errFull })
	h.Begin()
	h.Pausing("own-files", "")
	h.Waits(5 * time.Second)
	h.Fails(nil)
	h.Pass(5 * time.Second)
	h.Pauses("own-files", "")
	s.unasked()
	passing(h)
	press(t, func() error { return h.Job.ResumeCopy(t.Context(), h.Here()) })
	s.ends(nil)
}

// TestAResumeThatTheDiskDoesNotTake leaves the copy paused for the reason that it had, as the disk
// has it, and a restart finds it so and leaves it so at such a resume. The log says why it did
// not go on, and a resume that the disk takes has it go on.
func TestAResumeThatTheDiskDoesNotTake(t *testing.T) {
	log := loggingtest.Record(t)
	s := pair2(t)
	h := s.home
	h.Pressed(time.Hour)
	s.free.Store(1000)
	h.Begin()
	paused := h.Pauses("library-full", "")
	s.free.Store(1 << 40)
	s.was()
	h.Fails(func() error { return errFull })
	for n := range 2 {
		press(t, func() error { return h.Job.ResumeCopy(t.Context(), h.Here()) })
		if now := h.Pauses("library-full", ""); !reflect.DeepEqual(now, paused) {
			t.Errorf("after the resume the copy is %+v, and was %+v", now, paused)
		}
		if lines := log.Lines("cloud copy: a resume is not on the disk, and the copy stays paused"); len(lines) != n+1 || !strings.Contains(lines[n], errFull.Error()) {
			t.Errorf("the log says of it %q", lines)
		}
		h.Stop()
		h.Again()
		if now := h.Pauses("library-full", ""); !reflect.DeepEqual(now, paused) {
			t.Errorf("after a restart the copy is %+v, and was %+v", now, paused)
		}
	}
	s.unasked()
	h.Fails(nil)
	press(t, func() error { return h.Job.ResumeCopy(t.Context(), h.Here()) })
	s.ends(nil)
}
