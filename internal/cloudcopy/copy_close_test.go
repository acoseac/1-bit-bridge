package cloudcopy_test

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
)

// A file is closed on its disk, which can hang in that as in anything.

// oneOfEach is a plan that is ready, of one file that the library has by a receipt and one that is to
// be sent. Every wait passes, and no press is answered but once it is done.
func oneOfEach(t *testing.T) *scene {
	t.Helper()
	c := newCloud(t)
	c.got("A/1.flac", "a song")
	h := c.home()
	s := &scene{cloud: c, home: h, had: c.files(), sent: map[string]string{"A/2.flac": music("2", aChunk+1)},
		want: cloudcopy.Fates{cloudcopy.OutcomeCopied: {"Music/A/1.flac", "Music/A/2.flac"}}}
	h.Put("Music/A/1.flac", "a song")
	h.Put("Music/A/2.flac", s.sent["A/2.flac"])
	h.Index("Music/A/1.flac", "Music/A/2.flac")
	h.Plan("Music")
	h.Ready()
	passing(h)
	h.Pressed(time.Hour)
	return s
}

// TestACloseThatHangs holds nothing up, whichever of a copy's it is: a cancel gets on the disk
// and a sign-out takes the database away, and where nobody presses the copy is paused for it
// after a while, about the library folder. Once the disk is back the copy comes to its end, with
// no byte sent twice. Nobody tries to close a file again that is being closed.
func TestACloseThatHangs(t *testing.T) {
	// closes has each told of every close of s, by its number.
	closes := func(s *scene, each func(n int)) {
		var all atomic.Int64
		s.home.Opens(func(name string, open cloudcopy.Handle) cloudcopy.Handle {
			var times atomic.Int64
			return watched{Handle: open, shut: func() {
				if times.Add(1) > 1 {
					s.t.Errorf("%s is closed more than once", name)
				}
				each(int(all.Add(1)))
			}}
		})
	}
	var all atomic.Int64
	s := oneOfEach(t)
	closes(s, func(n int) { all.Store(int64(n)) })
	s.home.Begin()
	s.ends(nil)
	if all.Load() != 8 { // a digest's and its look's, a sending's and its look's, and the last look's
		t.Fatalf("a copy closes %d files, want 3 for the one that it compares and 5 for the one that it sends", all.Load())
	}
	for n := 1; n <= int(all.Load()); n++ {
		// hangs is a copy that is in its n-th close, and what lets it go.
		hangs := func(t *testing.T, look time.Duration) (*scene, func()) {
			t.Helper()
			t.Parallel()
			s, in, out := oneOfEach(t), make(chan struct{}), make(chan struct{})
			back := sync.OnceFunc(func() { close(out) })
			t.Cleanup(back)
			closes(s, func(i int) {
				if i == n {
					close(in)
					<-out
				}
			})
			s.home.Look(look)
			s.home.Begin()
			cloudcopy.Within(t, in, "the close")
			return s, back
		}
		t.Run(fmt.Sprintf("close %d, a cancel", n), func(t *testing.T) {
			s, _ := hangs(t, time.Minute)
			h := s.home
			press(t, func() error { return h.Job.CancelCopy(t.Context()) })
			if d := disk(t, h); d.State != cloudcopy.CopyCancelled {
				t.Errorf("the disk says that the copy is %q", d.State)
			}
			h.Leaves()
			s.open(0)
		})
		t.Run(fmt.Sprintf("close %d, a sign-out", n), func(t *testing.T) {
			s, _ := hangs(t, time.Minute)
			h := s.home
			h.Script.Answer("revoke")
			press(t, func() error { _, err := h.Job.SignOut(t.Context(), false); return err })
			h.Rests()
			comes(t, "the end of the database", func() bool { return len(places(t, h)) == 0 })
		})
		t.Run(fmt.Sprintf("close %d, no press", n), func(t *testing.T) {
			s, back := hangs(t, 200*time.Millisecond)
			h := s.home
			s.judged(h.Pauses("disk-not-answering", "Music"))
			back()
			h.Look(time.Minute)
			press(t, func() error { return h.Job.ResumeCopy(t.Context(), h.Here()) })
			s.ends(nil)
		})
	}
}

// TestAFileIsClosedOnce, whatever has ended its reading: nothing, a press that comes in the
// middle of it, or a disk that does not come back from it, before a press or for too long. Then
// the file is closed while that call is out still.
func TestAFileIsClosedOnce(t *testing.T) {
	var mu sync.Mutex
	// watches has each told of every reading of a file of s, by its number, and answers
	// whether every file that was open has been closed by now.
	watches := func(s *scene, each func(n int)) (closed func() bool) {
		var reads atomic.Int64
		var shut []int
		s.home.Opens(func(name string, open cloudcopy.Handle) cloudcopy.Handle {
			mu.Lock()
			defer mu.Unlock()
			i := len(shut)
			shut = append(shut, 0)
			return watched{open, func() { each(int(reads.Add(1))) }, func() {
				mu.Lock()
				defer mu.Unlock()
				if shut[i]++; shut[i] > 1 {
					s.t.Errorf("%s is closed %d times", name, shut[i])
				}
			}}
		})
		return func() bool {
			mu.Lock()
			defer mu.Unlock()
			for _, times := range shut {
				if times == 0 {
					return false
				}
			}
			return len(shut) > 0
		}
	}
	const all = "the close of every file"
	var reads atomic.Int64
	s := oneOfEach(t)
	closed := watches(s, func(n int) { reads.Store(int64(n)) })
	s.home.Begin()
	s.ends(nil)
	comes(t, all, closed)
	for n := 1; n <= int(reads.Load()); n++ {
		t.Run(fmt.Sprintf("reading %d, a press comes in it", n), func(t *testing.T) {
			s := oneOfEach(t)
			h, over := s.home, make(chan struct{})
			closed := watches(s, func(i int) {
				if i != n {
					return
				}
				before := h.Presses()
				go func() { defer close(over); should(t, h.Job.PauseCopy(t.Context())) }()
				for by := time.Now().Add(time.Minute); h.Presses() == before && time.Now().Before(by); {
					time.Sleep(time.Millisecond)
				}
			})
			h.Begin()
			cloudcopy.Within(t, over, "the answer to the pause")
			s.judged(h.Pauses("", ""))
			comes(t, all, closed)
			press(t, func() error { return h.Job.ResumeCopy(t.Context(), h.Here()) })
			s.ends(nil)
			comes(t, all, closed)
		})
		for _, pressed := range []bool{true, false} {
			name, look := "a press", time.Minute
			if !pressed {
				name, look = "no press", 200*time.Millisecond
			}
			t.Run(fmt.Sprintf("reading %d hangs, %s", n, name), func(t *testing.T) {
				s, in, out := oneOfEach(t), make(chan struct{}), make(chan struct{})
				h, back := s.home, sync.OnceFunc(func() { close(out) })
				t.Cleanup(back)
				closed := watches(s, func(i int) {
					if i == n {
						close(in)
						<-out
					}
				})
				h.Look(look)
				h.Begin()
				cloudcopy.Within(t, in, "the reading")
				if pressed {
					press(t, func() error { return h.Job.PauseCopy(t.Context()) })
					h.Pauses("", "")
				} else {
					h.Pauses("disk-not-answering", "Music")
				}
				comes(t, all, closed)
				back()
				h.Look(time.Minute)
				press(t, func() error { return h.Job.ResumeCopy(t.Context(), h.Here()) })
				s.ends(nil)
				comes(t, all, closed)
			})
		}
	}
}
