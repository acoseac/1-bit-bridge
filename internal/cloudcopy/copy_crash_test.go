package cloudcopy_test

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
)

// scene is a plan that is ready, of files of which a copy makes everything that can
// become of one without a fault of the library's, in batches of three.
type scene struct {
	*cloud
	home *cloudcopy.Home
	want cloudcopy.Fates
	sent map[string]string // what the library gets, by its names there
	had  map[string]string // and what it had before

	slow   []string // what it says it has received, and stores no earlier than at stored
	stored time.Time
}

// comesBack is a file of a scene that is away until its later try.
const comesBack = "D/back.flac"

// back puts comesBack in its place again, where it is not there and its folder is.
func (s *scene) back() {
	err := os.Link(s.home.At("back.flac"), s.home.At("Music/"+comesBack))
	if err != nil && !errors.Is(err, fs.ErrExist) && !errors.Is(err, fs.ErrNotExist) {
		s.t.Error(err)
	}
}

// scenes is a scene with its files in the library folder Music. The library has received
// two of them, one from the copy and one before it, and stores them only four minutes after
// the plan. Two are gone from the disk, and one of these is back once the library is asked
// about the files that get their later try.
func scenes(t *testing.T) *scene {
	t.Helper()
	c := newCloud(t)
	for _, name := range []string{"B/other.flac", "B/same.flac", "C/gone.flac"} {
		c.got(name, "sent by a bridge")
	}
	h := c.home()
	s := &scene{cloud: c, home: h, sent: map[string]string{
		"A/1 long.flac": music("long", 2*aChunk+7), "A/2.flac": "a short song", "A/3 late.flac": "a late song", "C/4.flac": music("4", aChunk), "D/5.flac": "the last one",
		comesBack: "a song that was away",
	}}
	for name, body := range map[string]string{"B/changed.flac": "a song", "B/other.flac": "of an equal size", "B/same.flac": "sent by a bridge",
		"C/gone.flac": "sent by a bridge", "C/size.flac": "of an equal size", "C/taken.flac": "a song", "D/away.flac": "a song"} {
		h.Put("Music/"+name, body)
	}
	for name, body := range s.sent {
		h.Put("Music/"+name, body)
	}
	h.Index("Music/A/2.flac")
	h.Plan("Music")
	h.Holds(cloudcopy.Files{
		cloudcopy.GroupToSend: {"Music/A/1 long.flac", "Music/A/2.flac", "Music/A/3 late.flac", "Music/B/changed.flac", "Music/C/4.flac",
			"Music/C/size.flac", "Music/C/taken.flac", "Music/D/5.flac", "Music/D/away.flac", "Music/" + comesBack},
		cloudcopy.GroupThere: {"Music/B/other.flac", "Music/B/same.flac", "Music/C/gone.flac"},
	})
	h.Put("Music/B/changed.flac", "another song")
	h.Remove("Music/D/away.flac")
	h.Move("Music/"+comesBack, "back.flac")
	c.loses("C/gone.flac")
	c.has("C/size.flac", "there meanwhile!")
	c.has("C/taken.flac", "another song that came meanwhile")
	s.want = cloudcopy.Fates{
		cloudcopy.OutcomeCopied:     {"Music/A/1 long.flac", "Music/A/2.flac", "Music/A/3 late.flac", "Music/B/same.flac", "Music/C/4.flac", "Music/D/5.flac", "Music/" + comesBack},
		cloudcopy.OutcomeOther:      {"Music/B/other.flac", "Music/C/taken.flac"},
		cloudcopy.OutcomeChanged:    {"Music/B/changed.flac"},
		cloudcopy.OutcomeGone:       {"Music/C/gone.flac"},
		cloudcopy.OutcomeSameSize:   {"Music/C/size.flac"},
		cloudcopy.OutcomeUnreadable: {"Music/D/away.flac"},
	}
	s.had = c.files()
	s.slow, s.stored = []string{"A/3 late.flac", "B/same.flac"}, h.Hands.Now().Add(4*time.Minute)
	c.late(func(name string) bool { return slices.Contains(s.slow, name) && h.Hands.Now().Before(s.stored) })
	stores := c.wire
	c.on(func(w http.ResponseWriter, r *http.Request, library http.Handler) {
		if all := c.checks(); asking(r) == "check" && len(all) > 0 &&
			!slices.ContainsFunc(all[len(all)-1], func(f asked) bool { return f.Path != comesBack && f.Path != "D/away.flac" }) {
			s.back()
		}
		stores(w, r, library)
	})
	c.was()
	h.Batches(3, 1<<20)
	h.Pressed(time.Hour) // no press is answered but once it is done
	passing(h)
	return s
}

// ends is arrives for a copy whose every byte went over the wire once.
func (s *scene) ends(lost map[string]time.Time) {
	s.t.Helper()
	s.arrives(lost)
	want := map[string]int64{}
	for name, body := range s.sent {
		want[name] = int64(len(body))
	}
	if got := s.cloud.sent(); !maps.Equal(got, want) {
		s.t.Errorf("the bytes sent are %v, want %v", got, want)
	}
}

// arrives requires that the copy comes to its end as it does undisturbed: every file has
// its outcome, none is called copied from before it was stored, the library has what was to
// be sent and no more, and no session is left. Of these the files called lost are gone from
// the library since.
func (s *scene) arrives(lost map[string]time.Time) {
	s.t.Helper()
	_, files := s.home.Finishes(s.want)
	for _, name := range s.slow {
		if at := files["Music/"+name].At; at.Before(s.stored) {
			s.t.Errorf("%s was stored at %v, and is called copied at %v", name, s.stored, at)
		}
	}
	for name, at := range lost {
		if f := files["Music/"+name]; !f.At.Equal(at) {
			s.t.Errorf("%s was copied at %v by what the disk had, and now at %v", name, at, f.At)
		}
	}
	want := maps.Clone(s.had)
	maps.Copy(want, s.sent)
	for name := range lost {
		delete(want, name)
	}
	if got := s.files(); !maps.Equal(got, want) {
		s.t.Errorf("the library holds %q, want %q", slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)))
	}
	if left := s.sessions(); len(left) != 0 {
		s.t.Errorf("%d sessions are left at the library", len(left))
	}
}

// begins presses for the copy, unless one is there.
func (s *scene) begins() {
	s.t.Helper()
	if s.home.Copy().State == cloudcopy.CopyNone {
		s.home.Begin()
	}
}

// some are the numbers below n at which a test does something that it could do at each:
// all of them, or every third where a file or a row costs many times as much.
func some(n int) (out []int) {
	every := everyNth
	if runtime.GOOS == "windows" {
		every = 3
	}
	for i := 0; i < n; i += every {
		out = append(out, i)
	}
	return out
}

// steps is how many steps a copy of a scene takes that nothing disturbs.
func steps(t *testing.T) int {
	t.Helper()
	s, all := scenes(t), atomic.Int64{}
	s.home.On(func(string) { all.Add(1) })
	s.begins()
	s.ends(nil)
	return int(all.Load())
}

// stepOf is the step at which the library has just given its first answer to what, in a
// copy of a scene that nothing disturbs.
func stepOf(t *testing.T, what string) int {
	t.Helper()
	s, n, at := scenes(t), 0, 0
	s.home.On(func(step string) {
		if n++; at == 0 && step == cloudcopy.StepAsked && s.last() == what {
			at = n
		}
	})
	s.begins()
	s.ends(nil)
	if at == 0 {
		t.Fatalf("the library is never asked for %s", what)
	}
	return at
}

// TestTheDiskKeepsEachWord: what it calls copied it goes on calling so from one step of the
// copy to the next, by the same time. And it has what became of a file in one place, the
// record of the batch under way or the file's own row: the step from the one to the other
// is one, before which the batch is done again and after which it is over.
func TestTheDiskKeepsEachWord(t *testing.T) {
	s := scenes(t)
	var before cloudcopy.Disk
	all := 0
	s.home.On(func(step string) {
		now, err := s.home.Kept()
		if err != nil {
			t.Errorf("at step %d the disk cannot be read: %v", all+1, err)
		}
		for name, at := range before.Copied {
			if !now.Copied[name].Equal(at) {
				t.Errorf("at step %d (%s) the disk said that %s was copied at %v, and says %v", all+1, step, name, at, now.Copied[name])
			}
		}
		if len(now.Twice) != 0 {
			t.Errorf("at step %d (%s) the disk has the outcome of %q in the record of their batch and beside them", all+1, step, now.Twice)
		}
		before, all = now, all+1
		s.home.Hands.Move(time.Millisecond) // so that a later try is dated after the first
	})
	s.begins()
	s.ends(nil)
	closed(t, s.home)
	if s.home.Stop(); all < 80 || len(before.Copied) < 6 {
		t.Errorf("after %d steps the disk calls %d files copied", all, len(before.Copied))
	}
}

// TestTheBridgeCanDieAnywhereInACopy: before and after each write of the copy and each
// request, and then once more a few steps after the next start. The copy comes to the
// same end: no byte is sent twice, no session is left, and no file is called copied by
// what was not said, or at another time than the disk had. What the disk calls copied
// goes missing in the library while the bridge is down, which changes none of that.
func TestTheBridgeCanDieAnywhereInACopy(t *testing.T) {
	all := steps(t)
	if all < 80 {
		t.Fatalf("a copy takes %d steps", all)
	}
	for _, n := range some(all) {
		for _, again := range []int{0, 1 + n%13} {
			t.Run(fmt.Sprintf("at step %d and %d", n+1, again), func(t *testing.T) {
				t.Parallel()
				s := scenes(t)
				h, lost := s.home, map[string]time.Time{}
				died := h.DiesAt(n + 1)
				s.begins()
				for h.Dies(died) {
					disk, err := h.Kept()
					if err != nil || disk.State != "" && disk.State != cloudcopy.CopyRunning && disk.State != cloudcopy.CopyFinished {
						t.Fatalf("the disk says that the copy is %q (%v)", disk.State, err)
					}
					for name, at := range disk.Copied {
						if before, known := lost[name]; known && !before.Equal(at) {
							t.Errorf("the disk says that %s was copied at %v, and said %v", name, at, before)
						} else if !known && s.files()[name] != "" && strings.HasPrefix(name, "A/") {
							s.loses(name)
							lost[name] = at
						}
					}
					h.Hands.Move(time.Second + time.Duration(n%5)*time.Minute)
					h.Again()
					if died = nil; again > 0 {
						died, again = h.DiesAt(again), 0
					}
					s.begins()
				}
				s.ends(lost)
			})
		}
	}
}
