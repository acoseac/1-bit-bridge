package cloudcopy_test

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"runtime"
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
func atCall(t *testing.T, h *cloudcopy.Home, n int, what func() error) {
	var calls atomic.Int64
	h.Touches(func(string) {
		if calls.Add(1) == int64(n) {
			should(t, what())
		}
	})
}

// gets waits until a copy whose disk is waited for only a moment has come to the call that
// hangs, which there tells. A busy machine can answer an ordinary call before that one later
// than that moment: the copy is paused for it, as it should be, and is resumed, after again.
func gets(t *testing.T, h *cloudcopy.Home, there func() bool, again func()) {
	t.Helper()
	comes(t, "the call to the disk that hangs", func() bool {
		if there() {
			return true
		}
		if st := h.Copy(); st.State == cloudcopy.CopyPaused && st.Reason == "disk-not-answering" && !there() {
			again()
			press(t, func() error { return h.Job.ResumeCopy(t.Context(), h.Here()) })
		}
		return false
	})
}

// hasCome is whether c has been closed.
func hasCome(c <-chan struct{}) func() bool {
	return func() bool {
		select {
		case <-c:
			return true
		default:
			return false
		}
	}
}

// closed requires that nothing below the path at is open any more, where the system says what
// is. The collector closes a file that was left open, so one case may miss it, and not all.
func closed(t *testing.T, at string) {
	t.Helper()
	open, _ := filepath.Glob("/proc/self/fd/*")
	for _, fd := range open {
		if is, err := os.Readlink(fd); err == nil && strings.HasPrefix(is, at) {
			t.Errorf("%q of %s is left open", strings.TrimPrefix(is, at), filepath.Base(at))
		}
	}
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
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not move a folder in which a file is read; one that goes away in the middle of a copy is seen on the other systems alone (B2023)")
	}
	kinds := []struct {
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
	}
	for _, i := range some(calls(t) * len(kinds)) {
		kind, n := kinds[i%len(kinds)], i/len(kinds)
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
			atCall(t, h, n+1, func() error { return kind.do(h) })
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
			atCall(t, h, n+1, func() error { close(in); <-out; return nil })
			if n%2 == 0 {
				h.Look(20 * time.Millisecond)
			}
			s.begins()
			gets(t, h, hasCome(in), func() {})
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

// through is a file each reading of which, whose bytes go into into, goes through do.
type through struct {
	cloudcopy.Handle
	do func(into []byte, read func() (int, error)) (int, error)
}

func (f through) ReadAt(into []byte, at int64) (int, error) {
	return f.do(into, func() (int, error) { return f.Handle.ReadAt(into, at) })
}

// TestAReadingThatComesBackLate, after its disk was given up, by itself or by a press. The copy
// goes on meanwhile with a file of another library folder, and has just read a part of that, for
// its digest or to send it, and not taken it yet: what the late one brings goes nowhere that
// anybody reads. The library gets the bytes of both files, and each goes out once.
func TestAReadingThatComesBackLate(t *testing.T) {
	const first, other = "A/1.flac", "B/2.flac"
	for n, part := range []string{"all of it, for its digest", "its first chunk", "its second"} {
		for _, pressed := range []bool{false, true} {
			t.Run(fmt.Sprintf("the other file's part is %s, a press gave the disk up: %v", part, pressed), func(t *testing.T) {
				t.Parallel()
				c := newCloud(t)
				h := c.home("Music", "More")
				s := &scene{cloud: c, home: h, had: c.files(), sent: map[string]string{first: music("first", aChunk), other: music("other", aChunk+1)},
					want: cloudcopy.Fates{cloudcopy.OutcomeCopied: {"Music/" + first, "More/" + other}}}
				h.Put("Music/"+first, s.sent[first])
				h.Put("More/"+other, s.sent[other])
				h.Index("Music/"+first, "More/"+other)
				h.Plan("Music", "More")
				h.Ready()
				passing(h)
				h.Batches(1, 1<<30)
				resumes := func() { press(t, func() error { return h.Job.ResumeCopy(t.Context(), h.Here()) }) }

				// The library has received the first file, and has no room for the other.
				var stored atomic.Bool
				c.late(func(string) bool { return !stored.Load() })
				c.free.Store(aChunk)
				h.Begin()
				h.Pauses("library-full", "")
				c.free.Store(1 << 40)

				in, out, back := make(chan struct{}), make(chan struct{}), make(chan struct{})
				release := sync.OnceFunc(func() { close(out) })
				t.Cleanup(release)
				var hung atomic.Bool
				var reads atomic.Int64
				h.Opens(func(name string, open cloudcopy.Handle) cloudcopy.Handle {
					return through{open, func(into []byte, read func() (int, error)) (int, error) {
						if name == first && !hung.Swap(true) { // the system writes what it reads, whether or not the file is closed by then
							close(in)
							<-out
							defer close(back)
							return copy(into, s.sent[first]), io.EOF
						}
						got, err := read()
						if name == other && reads.Add(1) == int64(n+1) {
							release()
							<-back
							stored.Store(true)
						}
						return got, err
					}}
				})
				// It has stored that one, which is read at home once more, and the disk hangs in it.
				stored.Store(true)
				if !pressed {
					h.Look(200 * time.Millisecond)
				}
				resumes()
				cloudcopy.Within(t, in, "the reading of the first file")
				if pressed {
					press(t, func() error { return h.Job.PauseCopy(t.Context()) })
					h.Pauses("", "")
				} else {
					h.Pauses("disk-not-answering", "Music")
				}
				// The library does not say so of it any more, so the copy goes on with the other.
				stored.Store(false)
				h.Look(time.Minute)
				resumes()
				s.ends(nil)
				cloudcopy.Within(t, back, "the late end of the reading that was given up")
			})
		}
	}
}

// folderless is the swap after which there is no file of that name.
const folderless = "its folder gone"

// swaps are the ways in which the file song.flac, of 40 bytes in the folder Music/A, is
// another one from one moment to the next. Its size never shows that. From the first look
// at it on, some are seen only by which file it is, or by the system's change time. A link
// that names its target from where it lies is followed by an opening inside the library
// folder, and one that names it by its whole path is not.
var swaps = map[string]struct {
	moves bool // a file that is read loses its name, or its folder does
	do    func(h *cloudcopy.Home) error
}{
	folderless: {true, func(h *cloudcopy.Home) error { return os.Rename(h.At("Music/A"), h.At("elsewhere")) }},
	"written over": {false, func(h *cloudcopy.Home) error {
		return os.WriteFile(h.At("Music/A/song.flac"), []byte(music("another", 40)), 0o644)
	}},
	"written over, its time put back": {false, func(h *cloudcopy.Home) error {
		at := h.At("Music/A/song.flac")
		info, err := os.Stat(at)
		if err != nil {
			return err
		}
		return errors.Join(os.WriteFile(at, []byte(music("another", 40)), 0o644), os.Chtimes(at, info.ModTime(), info.ModTime()))
	}},
	"another file of its size and time": {true, func(h *cloudcopy.Home) error {
		return os.Rename(h.At("Music/twins/song.flac"), h.At("Music/A/song.flac"))
	}},
	"a link to another file of its size and time": {true, func(h *cloudcopy.Home) error {
		return errors.Join(os.Remove(h.At("Music/A/song.flac")), os.Symlink(filepath.Join("..", "twins", "song.flac"), h.At("Music/A/song.flac")))
	}},
	"a link to that one by its whole path": {true, func(h *cloudcopy.Home) error {
		return errors.Join(os.Remove(h.At("Music/A/song.flac")), os.Symlink(h.At("Music/twins/song.flac"), h.At("Music/A/song.flac")))
	}},
	"its folder a link to another": {true, func(h *cloudcopy.Home) error {
		return errors.Join(os.Rename(h.At("Music/A"), h.At("elsewhere")), os.Symlink("twins", h.At("Music/A")))
	}},
	"its folder a link to that one by its whole path": {true, func(h *cloudcopy.Home) error {
		return errors.Join(os.Rename(h.At("Music/A"), h.At("elsewhere")), os.Symlink(h.At("Music/twins"), h.At("Music/A")))
	}},
}

// TestAFileThatChangesInACopyIsNotCalledCopied: it becomes another one before any call to
// its disk but the last look's own, on each of the three ways to the word copied: sent and
// stored, there by a receipt and compared, received for a while and stored only then. One
// that is another before the copy opens it, of the plan's size and time, is copied or
// compared as it is then. One that is gone cannot be read, and this bridge says why. Of a
// file that a link leads to no byte goes out, whenever the link came.
func TestAFileThatChangesInACopyIsNotCalledCopied(t *testing.T) {
	const opened = 4 // the look at the library folder, the look at the file, its opening and what this shows
	song, hows := music("song", 40), slices.Sorted(maps.Keys(swaps))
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
		for _, i := range some((int(all.Load()) - 2) * len(hows)) { // what the last look's file is then, and its close
			how, n := hows[i%len(hows)], i/len(hows)
			t.Run(fmt.Sprintf("%s, %s before call %d", way, how, n+1), func(t *testing.T) {
				if runtime.GOOS == "windows" && swaps[how].moves {
					t.Skip("Windows does not give up the name of a file that is read, or of its folder; that a copy sees another in its place is held on the other systems alone (B2023)")
				}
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
				atCall(t, h, n+1, func() error { return swaps[how].do(h) })
				h.Begin()
				want := cloudcopy.OutcomeChanged
				if how == folderless {
					want = cloudcopy.OutcomeUnreadable
				}
				if n >= opened || how != "written over, its time put back" && how != "another file of its size and time" {
					_, files := h.Finishes(cloudcopy.Fates{want: {"Music/A/song.flac"}})
					if says := files["Music/A/song.flac"].Reason; (says != "") != (how == folderless) {
						t.Errorf("this bridge says of it %q", says)
					}
					for name, chunks := range c.chunks() {
						if strings.Contains(how, "link") && slices.ContainsFunc(chunks, func(chunk string) bool { return chunk != song }) {
							t.Errorf("for %s %q went out, and the file of the plan is %q", name, chunks, song)
						}
					}
					closed(t, h.Music)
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

// TestAFileThatChangesWhileAnotherIsCompared is not called copied: the last look at each file
// comes once all of them are read. It is dated when it was found so, and has no word of the
// library's any more; the other one has that, and its time.
func TestAFileThatChangesWhileAnotherIsCompared(t *testing.T) {
	c := newCloud(t)
	h := c.home()
	for _, name := range []string{"A/1.flac", "A/2.flac"} {
		c.got(name, "a song")
		h.Put("Music/"+name, "a song")
	}
	h.Index("Music/A/1.flac", "Music/A/2.flac")
	h.Plan("Music")
	h.Ready()
	c.changes(func(files []answered) []answered {
		for i := range files {
			files[i].Reason = "words of the library's"
		}
		return files
	})
	// Somebody listens: the copy waits for half a minute before it asks the library about
	// the two, and for five seconds before it reads each.
	const second = 35 * time.Second
	waited := time.Duration(0)
	h.Playing.Store(1)
	h.Hands.Free(func(d time.Duration) {
		if waited <= second && waited+d > second {
			should(t, os.WriteFile(h.At("Music/A/1.flac"), []byte("a tune"), 0o644))
		}
		waited += d
	})
	begun := h.Hands.Now()
	h.Begin()
	_, files := h.Finishes(cloudcopy.Fates{cloudcopy.OutcomeChanged: {"Music/A/1.flac"}, cloudcopy.OutcomeCopied: {"Music/A/2.flac"}})
	for name, want := range map[string]struct {
		after time.Duration
		says  string
	}{"Music/A/1.flac": {40 * time.Second, ""}, "Music/A/2.flac": {30 * time.Second, "words of the library's"}} {
		if f := files[name]; f.At.Sub(begun) != want.after || f.LibraryReason != want.says || f.Reason != "" {
			t.Errorf("%s is dated %v after the press, this bridge says %q and the library %q; want %v and %q", name, f.At.Sub(begun), f.Reason, f.LibraryReason, want.after, want.says)
		}
	}
}
