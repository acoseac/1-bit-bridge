package cloudcopy_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
)

// A copy beside disks that go away, hang or change under it, at whatever it is at. Each
// call to a disk is counted, and the test comes before one of them.

// calls is how many calls to a disk a copy of a scene makes that nothing disturbs.
func calls(t *testing.T) int {
	t.Helper()
	s, all := scenes(t), atomic.Int64{}
	s.home.Touches(func(string) { all.Add(1) })
	s.begins()
	s.ends(nil)
	return int(all.Load())
}

// atCall has h do what once, before the n-th call to a disk from now on, on the goroutine
// that makes it.
func atCall(h *cloudcopy.Home, n int, what func()) {
	var calls atomic.Int64
	h.Touches(func(string) {
		if calls.Add(1) == int64(n) {
			what()
		}
	})
}

// judged requires that the copy has said nothing of a file but what it says of it when
// nothing disturbs it, though it is not at its end: one can be received still, and the one
// that comes back be away.
func (s *scene) judged(st cloudcopy.CopyStatus) {
	s.t.Helper()
	fates, _ := s.home.Fates(st)
	for outcome, names := range fates {
		for _, name := range names {
			if !slices.Contains(s.want[outcome], name) && outcome != cloudcopy.OutcomeReceived && (outcome != cloudcopy.OutcomeUnreadable || name != "Music/"+comesBack) {
				s.t.Errorf("%s is called %s", name, outcome)
			}
		}
	}
	s.wholly(st)
}

// aside moves what is in the library folder Music into the folder elsewhere, or back.
func aside(h *cloudcopy.Home, from, to string) error {
	all := []error{os.MkdirAll(h.At(to), 0o755)}
	for _, album := range []string{"A", "B", "C", "D"} {
		all = append(all, os.Rename(h.At(from+"/"+album), h.At(to+"/"+album)))
	}
	return errors.Join(all...)
}

// TestALibraryFolderThatGoesInTheMiddleOfACopy, before any call to its disk: away, empty,
// or another one with other files by the same names. The copy is paused for that, and no
// file is judged by it. Once the folder is back, and the copy resumed, it comes to the
// same end, with no byte sent twice. Another one that is there before the first look of a
// copy is not seen to be another, but by its files.
func TestALibraryFolderThatGoesInTheMiddleOfACopy(t *testing.T) {
	all := calls(t)
	for _, kind := range []struct {
		reason   string
		first    int
		do, undo func(h *cloudcopy.Home) error
	}{
		{"source-away", 0, func(h *cloudcopy.Home) error { return os.Rename(h.At("Music"), h.At("elsewhere")) },
			func(h *cloudcopy.Home) error { return os.Rename(h.At("elsewhere"), h.At("Music")) }},
		{"source-empty", 0, func(h *cloudcopy.Home) error { return aside(h, "Music", "elsewhere") },
			func(h *cloudcopy.Home) error { return aside(h, "elsewhere", "Music") }},
		{"source-changed", 1, func(h *cloudcopy.Home) error {
			return errors.Join(os.Rename(h.At("Music"), h.At("elsewhere")), os.Rename(h.At("other"), h.At("Music")))
		}, func(h *cloudcopy.Home) error {
			return errors.Join(os.Rename(h.At("Music"), h.At("other")), os.Rename(h.At("elsewhere"), h.At("Music")))
		}},
	} {
		for _, n := range some(all) {
			if n < kind.first {
				continue
			}
			t.Run(fmt.Sprintf("%s before call %d", kind.reason, n+1), func(t *testing.T) {
				t.Parallel()
				s := scenes(t)
				h := s.home
				for name, body := range s.sent {
					h.Put("other/"+name, strings.Repeat("x", len(body)))
				}
				h.Index("Music/C/4.flac")
				atCall(h, n+1, func() {
					if err := kind.do(h); err != nil {
						t.Error(err)
					}
				})
				s.begins()
				st := h.Comes(cloudcopy.CopyPaused, cloudcopy.CopyFinished, cloudcopy.CopyStopped)
				if st.State == cloudcopy.CopyFinished { // it went after the last look at a file
					s.ends(nil)
					return
				}
				if st = h.Pauses(kind.reason, "Music"); st.MovedAt == nil {
					t.Errorf("the copy says %+v", st)
				}
				s.judged(st)
				if err := kind.undo(h); err != nil {
					t.Fatal(err)
				}
				if err := h.Job.ResumeCopy(t.Context(), h.Here()); err != nil {
					t.Fatal(err)
				}
				s.ends(nil)
			})
		}
	}
}

// TestADiskThatHangsInTheMiddleOfACopy, in any call to it: the copy is paused for that
// after a while, with nothing judged, and no second call is made to the disk while the
// first is out. A press is answered at once all the same, and once the disk is back the
// copy comes to the same end.
func TestADiskThatHangsInTheMiddleOfACopy(t *testing.T) {
	for _, n := range some(calls(t)) {
		t.Run(fmt.Sprintf("in call %d", n+1), func(t *testing.T) {
			t.Parallel()
			s := scenes(t)
			h, in, out := s.home, make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(out) })
			t.Cleanup(release)
			atCall(h, n+1, func() { close(in); <-out })
			if n%2 == 0 {
				h.Look(20 * time.Millisecond)
			}
			s.begins()
			cloudcopy.Within(t, in, "the call to the disk")
			if n%2 == 0 {
				s.judged(h.Pauses("disk-not-answering", "Music"))
				if err := h.Job.ResumeCopy(t.Context(), h.Here()); err != nil {
					t.Fatal(err)
				}
				s.judged(h.Pauses("disk-not-answering", "Music"))
			} else {
				if err := h.Job.PauseCopy(t.Context()); err != nil {
					t.Fatal(err)
				}
				s.judged(h.Pauses("", ""))
			}
			release()
			h.Look(time.Minute)
			if err := h.Job.ResumeCopy(t.Context(), h.Here()); err != nil {
				t.Fatal(err)
			}
			s.ends(nil)
		})
	}
}

// swaps are the ways in which the file song.flac, of 40 bytes in the folder Music/A, is
// another one from one moment to the next. Its size never shows that. From the first look
// at it on, some are seen only by which file it is, or by the system's change time.
var swaps = map[string]func(h *cloudcopy.Home) error{
	"written over": func(h *cloudcopy.Home) error {
		return os.WriteFile(h.At("Music/A/song.flac"), []byte(music("another", 40)), 0o644)
	},
	"written over, its time put back": func(h *cloudcopy.Home) error {
		at := h.At("Music/A/song.flac")
		info, err := os.Stat(at)
		if err != nil {
			return err
		}
		return errors.Join(os.WriteFile(at, []byte(music("another", 40)), 0o644), os.Chtimes(at, info.ModTime(), info.ModTime()))
	},
	"another file of its size and time": func(h *cloudcopy.Home) error {
		return os.Rename(h.At("Music/twins/song.flac"), h.At("Music/A/song.flac"))
	},
	"a link to another file of its size and time": func(h *cloudcopy.Home) error {
		return errors.Join(os.Remove(h.At("Music/A/song.flac")), os.Symlink(h.At("Music/twins/song.flac"), h.At("Music/A/song.flac")))
	},
	"its folder a link to another": func(h *cloudcopy.Home) error {
		return errors.Join(os.Rename(h.At("Music/A"), h.At("elsewhere")), os.Symlink(h.At("Music/twins"), h.At("Music/A")))
	},
}

// TestAFileThatChangesInACopyIsNotCalledCopied: it becomes another one before any call to
// its disk but the very last, on each of the three ways to the word copied: sent and
// stored, there by a receipt and compared, received for a while and stored only then. One
// that is another before the copy opens it, of the plan's size and time, is copied or
// compared as it is then.
func TestAFileThatChangesInACopyIsNotCalledCopied(t *testing.T) {
	const opened = 4 // the look at the library folder, the look at the file, its opening and what this shows
	song := music("song", 40)
	for way, begin := range map[string]func(*cloud, *cloudcopy.Home){
		"sent":     func(*cloud, *cloudcopy.Home) {},
		"compared": func(c *cloud, _ *cloudcopy.Home) { c.got("A/song.flac", song) },
		"received": func(c *cloud, h *cloudcopy.Home) {
			stored := h.Hands.Now().Add(3 * time.Minute)
			c.late(func(string) bool { return h.Hands.Now().Before(stored) })
		},
	} {
		begins := func(t *testing.T) (*cloud, *cloudcopy.Home) {
			c := newCloud(t)
			h := c.home()
			for _, name := range []string{"Music/A/song.flac", "Music/twins/song.flac"} {
				body := song
				if name != "Music/A/song.flac" {
					body = music("twin", 40)
				}
				h.Put(name, body)
				if err := os.Chtimes(h.At(name), time.Unix(1_700_000_000, 5), time.Unix(1_700_000_000, 5)); err != nil {
					t.Fatal(err)
				}
			}
			h.Index("Music/A/song.flac")
			begin(c, h)
			h.Choose(cloudcopy.Choice{Kind: cloudcopy.ChoicePlaylists, IDs: []string{"p"}, Names: []string{"A list"}, Songs: []string{"A/song.flac"}})
			h.Ready()
			passing(h)
			return c, h
		}
		var all atomic.Int64
		_, h := begins(t)
		h.Touches(func(string) { all.Add(1) })
		h.Begin()
		h.Finishes(cloudcopy.Fates{cloudcopy.OutcomeCopied: {"Music/A/song.flac"}})
		for how, swap := range swaps {
			for _, n := range some(int(all.Load()) - 1) {
				t.Run(fmt.Sprintf("%s, %s before call %d", way, how, n+1), func(t *testing.T) {
					t.Parallel()
					c, h := begins(t)
					info, err := os.Stat(h.At("Music/A/song.flac"))
					if err != nil {
						t.Fatal(err)
					}
					if cloudcopy.ChangeTime(info) == 0 && how == "written over, its time put back" {
						t.Skip("this system does not say when a file was changed")
					}
					probe := filepath.Join(t.TempDir(), "link")
					if err := os.Symlink(h.Music, probe); err != nil && strings.Contains(how, "link") {
						t.Skipf("no links here: %v", err)
					}
					atCall(h, n+1, func() {
						if err := swap(h); err != nil {
							t.Error(err)
						}
					})
					h.Begin()
					if n >= opened || how != "written over, its time put back" && how != "another file of its size and time" {
						h.Finishes(cloudcopy.Fates{cloudcopy.OutcomeChanged: {"Music/A/song.flac"}})
						return
					}
					fates, _ := h.Fates(h.Comes(cloudcopy.CopyFinished))
					here, err := os.ReadFile(h.At("Music/A/song.flac"))
					if err != nil {
						t.Fatal(err)
					}
					if same := c.files()["A/song.flac"] == string(here); len(fates) != 1 || same != (fates[cloudcopy.OutcomeCopied] != nil) {
						t.Errorf("the copy came to %v, and that the library has the file of here is %v", fates, same)
					}
				})
			}
		}
	}
}
