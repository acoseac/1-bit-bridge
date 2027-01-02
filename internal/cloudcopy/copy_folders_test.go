package cloudcopy_test

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
)

// The library folders of the bridge become others while a copy waits, or is between two
// files: nothing goes out of them from then on. And what ends a reading is what the copy
// stops for, never an outcome of a file.

// watched is a file that has read come before each reading of it, and shut before it is closed,
// on the goroutine that does that; nil for nothing.
type watched struct {
	cloudcopy.Handle
	read, shut func()
}

func (f watched) ReadAt(into []byte, at int64) (int, error) {
	if f.read != nil {
		f.read()
	}
	return f.Handle.ReadAt(into, at)
}

func (f watched) Close() error {
	if f.shut != nil {
		f.shut()
	}
	return f.Handle.Close()
}

// turn has the library folders of the bridge be those called names from now on, as its
// settings page does. What the copy opens of the music after that it may look at alone. It
// is for any goroutine.
func (s *scene) turn(names ...string) {
	var roots []string
	for _, name := range names {
		roots = append(roots, s.home.At(name))
	}
	s.home.Opens(func(name string, open cloudcopy.Handle) cloudcopy.Handle {
		return watched{Handle: open, read: func() { s.t.Errorf("%s is opened and read for a plan that does not hold any more", name) }}
	})
	s.home.Resolver.SetRoots(roots)
}

// TestNoMusicGoesOutOfAFolderThatWasTakenOut of the bridge while the copy waits, whatever the
// library could not do just then, or between two files of one batch. The copy stops, and gives
// its session up: the library has none of the files then, and was sent nothing of a later one. A
// file that is on its way goes on to its end, since nobody asks with each part of it.
func TestNoMusicGoesOutOfAFolderThatWasTakenOut(t *testing.T) {
	inWait := func(what string) func(*scene) {
		return func(s *scene) {
			s.answers(what, refusal(http.StatusServiceUnavailable, "storage_unavailable", "Retry-After", "60"), nil)
			s.home.Hands.Free(func(d time.Duration) {
				if d == time.Minute {
					s.turn("More")
				}
			})
		}
	}
	afterChunk := func(n int) func(*scene) { // the first file has three
		return func(s *scene) {
			chunks := 0
			s.home.On(func(step string) {
				if step == cloudcopy.StepAsked && s.last() == "chunk" {
					if chunks++; chunks == n {
						s.turn("More")
					}
				}
			})
		}
	}
	for name, c := range map[string]struct {
		do   func(*scene)
		asks string
	}{
		"in the wait for a word of the files":   {inWait("check"), "check"},
		"in the wait for the room":              {inWait("capacity"), "check capacity"},
		"in the wait for a session":             {inWait("create"), "check capacity create"},
		"in the wait in the middle of a file":   {inWait("chunk"), "check capacity create chunk delete"},
		"in the wait for the files to be there": {inWait("commit"), "check capacity create chunk chunk chunk chunk commit delete"},
		"between two files":                     {afterChunk(3), "check capacity create chunk chunk chunk delete"},
		"in the middle of a file":               {afterChunk(1), "check capacity create chunk chunk chunk delete"},
	} {
		t.Run(name, func(t *testing.T) {
			s := pair2(t)
			s.home.Put("More/9.flac", "a song of another folder")
			c.do(s)
			s.home.Begin()
			if st := s.home.Stops("other-folders"); st.Left.Count != 2 {
				t.Errorf("%d files are left", st.Left.Count)
			}
			s.home.Leaves()
			if got := strings.Join(s.was(), " "); got != c.asks {
				t.Errorf("the library was asked\n  %s\nwant\n  %s", got, c.asks)
			}
			if got := s.files(); !maps.Equal(got, s.had) {
				t.Errorf("the library holds %d files, and had %d", len(got), len(s.had))
			}
			s.open(0)
		})
	}
}

// TestNoFileIsComparedOutOfAFolderThatWasTakenOut, while the one before it is read: that one is
// read to its end, which the plan does not hold for any more either, and neither has an outcome.
func TestNoFileIsComparedOutOfAFolderThatWasTakenOut(t *testing.T) {
	c := newCloud(t)
	h := c.home()
	s := &scene{cloud: c, home: h}
	for _, name := range []string{"A/1.flac", "A/2.flac"} {
		c.got(name, "a song")
		h.Put("Music/"+name, "a song")
	}
	h.Put("More/9.flac", "a song of another folder")
	h.Index("Music/A/1.flac", "Music/A/2.flac")
	h.Plan("Music")
	h.Holds(cloudcopy.Files{cloudcopy.GroupThere: {"Music/A/1.flac", "Music/A/2.flac"}})
	passing(h)
	h.Opens(func(name string, open cloudcopy.Handle) cloudcopy.Handle {
		return watched{Handle: open, read: sync.OnceFunc(func() { s.turn("More") })}
	})
	h.Begin()
	if st := h.Stops("other-folders"); st.Left.Count != 2 {
		t.Errorf("%d files are left", st.Left.Count)
	}
}

// TestAFolderThatWasTakenOutWithItsDisk: a library folder is taken out of the bridge, and its disk
// is away by then, or hangs. The copy comes upon the disk first, whichever look at it that is, and
// stops for the folder all the same, since no resume helps any more. What was settled until then is
// written down, and nothing more goes out. Where the folder is the bridge's still, or the bridge
// cannot say, the copy is paused for its disk.
func TestAFolderThatWasTakenOutWithItsDisk(t *testing.T) {
	const taken, stays, unknown = "is taken out", "stays", "stays, and the bridge's index cannot be read"
	for when, c := range map[string]struct {
		begins func(*scene)                     // what there is before the copy begins
		comes  func(s *scene, step string) bool // whether it is time with this step; nil for the press
		atOnce bool                             // and not with the next look at the disk
		asks   string
		fates  cloudcopy.Fates
		left   int64
	}{
		"while the library is asked for its room": {atOnce: true, asks: "check capacity", fates: cloudcopy.Fates{}, left: 2,
			comes: func(s *scene, step string) bool { return step == cloudcopy.StepAsked && s.last() == "capacity" }},
		"in the look before a batch": {fates: cloudcopy.Fates{}, left: 2},
		"in the look after a batch, for a file that had changed": {
			begins: func(s *scene) { s.home.Put("Music/A/2.flac", "another song altogether") },
			comes:  func(s *scene, step string) bool { return step == cloudcopy.StepWritten && s.last() == "commit" },
			asks:   "check capacity create chunk chunk chunk commit",
			fates:  cloudcopy.Fates{cloudcopy.OutcomeCopied: {"Music/A/1.flac"}}, left: 1},
		"in the look at what the library has stored by now": {
			begins: func(s *scene) { s.late(func(string) bool { return s.last() == "commit" }) },
			comes:  func(s *scene, step string) bool { return step == cloudcopy.StepAsked && len(s.checks()) == 2 },
			asks:   "check capacity create chunk chunk chunk chunk commit check",
			fates:  cloudcopy.Fates{cloudcopy.OutcomeReceived: {"Music/A/1.flac", "Music/A/2.flac"}}},
	} {
		for reason, hangs := range map[string]bool{"source-away": false, "disk-not-answering": true} {
			for _, folder := range []string{taken, stays, unknown} {
				t.Run(fmt.Sprintf("%s, %s: the folder %s", when, reason, folder), func(t *testing.T) {
					t.Parallel()
					s := pair2(t)
					h, out := s.home, make(chan struct{})
					t.Cleanup(func() { close(out) })
					h.Put("More/9.flac", "a song of another folder")
					if c.begins != nil {
						c.begins(s)
					}
					var due, hung atomic.Bool
					goes := sync.OnceFunc(func() {
						switch folder {
						case taken:
							s.turn("More")
						case unknown:
							should(t, h.Store.Close())
						}
						if hangs {
							hung.Store(true)
						} else {
							should(t, os.Rename(h.At("Music"), h.At("elsewhere")))
						}
					})
					due.Store(c.comes == nil)
					h.On(func(step string) {
						switch {
						case c.comes == nil || !c.comes(s, step):
						case c.atOnce:
							goes()
						default:
							due.Store(true)
						}
					})
					h.Touches(func(string) {
						if due.Load() {
							goes()
						}
						if hung.Load() {
							<-out
						}
					})
					if hangs {
						h.Look(200 * time.Millisecond)
					}
					h.Begin()
					var st cloudcopy.CopyStatus
					if folder == taken {
						st = h.Stops("other-folders")
						h.Leaves()
					} else {
						st = h.Pauses(reason, "Music")
					}
					if fates, _ := h.Fates(st); !reflect.DeepEqual(fates, c.fates) || st.Left.Count != c.left {
						t.Errorf("the copy came to %v, with %d files left", fates, st.Left.Count)
					}
					if got := strings.Join(s.was(), " "); got != c.asks {
						t.Errorf("the library was asked\n  %s\nwant\n  %s", got, c.asks)
					}
					there := maps.Clone(s.had)
					for _, names := range c.fates {
						for _, name := range names {
							name = strings.TrimPrefix(name, "Music/")
							there[name] = s.sent[name]
						}
					}
					if got := s.files(); !maps.Equal(got, there) {
						t.Errorf("the library holds %d files, want %d", len(got), len(there))
					}
					s.open(0)
				})
			}
		}
	}
}

// TestFoldersThatStayHaveNothingMoreAsked: the library is asked for each thing once, and for what
// it could not do just then once more. What the copy asks itself before it opens a file, and
// after a wait, no library hears of.
func TestFoldersThatStayHaveNothingMoreAsked(t *testing.T) {
	s := pair2(t)
	var mu sync.Mutex
	refused := map[string]bool{}
	s.on(func(w http.ResponseWriter, r *http.Request, library http.Handler) {
		what := asking(r)
		mu.Lock()
		first := !refused[what]
		refused[what] = true
		mu.Unlock()
		if first {
			refusal(http.StatusServiceUnavailable, "storage_unavailable", "Retry-After", "60")(w, r)
			return
		}
		library.ServeHTTP(w, r)
	})
	s.home.Begin()
	s.home.Finishes(s.want)
	const want = "check check capacity capacity create create chunk chunk chunk chunk chunk commit commit"
	if got := strings.Join(s.was(), " "); got != want {
		t.Errorf("the library was asked\n  %s\nwant\n  %s", got, want)
	}
}

// TestADiskThatHangsInTheLastLook, of a session that has ended with its commit and of one that
// has not: the copy is paused for that, about the library folder, also where the disk is back
// before anything is written down. No file is called unreadable for it, and once the copy is
// resumed all of them are copied, with no byte sent twice.
func TestADiskThatHangsInTheLastLook(t *testing.T) {
	for _, ended := range []bool{true, false} {
		t.Run(fmt.Sprintf("its session has ended: %v", ended), func(t *testing.T) {
			s := pair2(t)
			h, last := s.home, int64(1)
			if !ended { // the first commit brings in one file, and two more bring in nothing
				last = 3
				looks := func(paths []string) error {
					if len(paths) == 1 && filepath.Base(paths[0]) == "2.flac" {
						return errors.New("no")
					}
					return nil
				}
				s.looks.Store(&looks)
			}
			out := make(chan struct{})
			release := sync.OnceFunc(func() { close(out) })
			t.Cleanup(release)
			var armed, hangs atomic.Bool
			h.Touches(func(string) {
				if armed.Swap(false) {
					hangs.Store(true)
					<-out
				}
			})
			var commits atomic.Int64 // of this run: a copy that is resumed counts from the start
			h.On(func(step string) {
				switch {
				case step == cloudcopy.StepAsked && s.last() == "commit":
					armed.Store(commits.Add(1) == last)
				case step == cloudcopy.StepWrite && hangs.Load():
					release()
				}
			})
			h.Look(20 * time.Millisecond)
			h.Begin()
			gets(t, h, hangs.Load, func() { commits.Store(0) })
			st := h.Pauses("disk-not-answering", "Music")
			if fates, _ := h.Fates(st); len(fates) != 0 || st.Left.Count != 2 || !hangs.Load() {
				t.Errorf("the copy came to %v, with %d files left; the disk hung: %v", fates, st.Left.Count, hangs.Load())
			}
			h.On(nil)
			release() // the pause may have been written down before the call hung
			h.Look(time.Minute)
			s.looks.Store(nil)
			press(t, func() error { return h.Resume(t.Context()) })
			s.ends(nil)
		})
	}
}

// TestAFolderThatIsAwayInTheLastLookOfAComparison, and is back before anything is written down:
// the copy is paused for it all the same, and the file that was read has no outcome. Once the
// copy is resumed it comes to its end.
func TestAFolderThatIsAwayInTheLastLookOfAComparison(t *testing.T) {
	s := oneOfEach(t)
	h := s.home
	moves := func(from, to string) func() {
		return sync.OnceFunc(func() { should(t, os.Rename(h.At(from), h.At(to))) })
	}
	away, back := moves("Music", "elsewhere"), moves("elsewhere", "Music")
	var closes, calls atomic.Int64
	h.Opens(func(_ string, open cloudcopy.Handle) cloudcopy.Handle {
		return watched{Handle: open, shut: func() { closes.Add(1) }}
	})
	h.Touches(func(string) {
		if closes.Load() < 2 { // the file is read for its digest, and looked at after that
			return
		}
		switch calls.Add(1) {
		case 1: // the last look at the file
			away()
		case 2: // and one at its folder, for what that found
		default:
			back()
		}
	})
	h.Begin()
	st := h.Pauses("source-away", "Music")
	if fates, _ := h.Fates(st); len(fates) != 0 || st.Left.Count != 2 {
		t.Errorf("the copy came to %v, with %d files left", fates, st.Left.Count)
	}
	h.Touches(func(string) {})
	back()
	press(t, func() error { return h.Resume(t.Context()) })
	s.ends(nil)
}
