package cloudcopy_test

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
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
func scenes(t *testing.T) *scene { t.Helper(); return scenesOf(t, "") }

// scenesOf is scenes with a sign-in that a phone called phone made.
func scenesOf(t *testing.T, phone string) *scene {
	t.Helper()
	c := newCloud(t)
	for _, name := range []string{"B/other.flac", "B/same.flac", "C/gone.flac"} {
		c.got(name, "sent by a bridge")
	}
	h := c.homeOf(phone)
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

// some are the numbers below n of the cases that a test has a run of: all of them, or one in
// a few where a file or a row costs many times as much. A test of what can happen at each of
// a copy's steps counts both by one number, so that the few come to everything that can.
func some(n int) (out []int) {
	every := everyNth
	if runtime.GOOS == "windows" {
		every = max(every, 7)
	}
	for i := 0; i < n; i += every {
		out = append(out, i)
	}
	return out
}

// someOf are some of the cases, one for each of kinds: the kind of step at which something
// happens in it, "" where nobody can say. The first case of every kind that some passes over
// is there too.
func someOf(kinds []string) []int {
	out := some(len(kinds))
	for i, kind := range kinds {
		if kind != "" && !slices.ContainsFunc(out, func(n int) bool { return kinds[n] == kind }) {
			out = append(out, i)
		}
	}
	return out
}

// reach counts the cases of a test in which what, a death or a press, really came to the copy,
// by the kind of step at which it did.
type reach struct {
	what   string
	chosen int
	mu     sync.Mutex
	ran    int // less than chosen where -run left some out
	at     map[string]int
}

// reaches is a reach that fails t where what never came at one kind of step, unless -run left
// some of the cases out.
func reaches(t *testing.T, what string) *reach {
	t.Helper()
	r := &reach{what: what, at: map[string]int{}}
	t.Cleanup(func() {
		t.Logf("%s: of %d cases it came at %v", r.what, r.chosen, r.at)
		for _, kind := range cloudcopy.Steps {
			if r.at[kind] == 0 && r.ran == r.chosen && !t.Failed() {
				t.Errorf("%s: in none of %d cases did it come at a step %q, but at %v", r.what, r.chosen, kind, r.at)
			}
		}
	})
	return r
}

// run runs one of the cases, beside the others.
func (r *reach) run(t *testing.T, name string, do func(t *testing.T)) {
	r.chosen++
	t.Run(name, func(t *testing.T) {
		r.mu.Lock()
		r.ran++
		r.mu.Unlock()
		t.Parallel()
		do(t)
	})
}

// came notes that it has come to the copy of h.
func (r *reach) came(h *cloudcopy.Home) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.at[h.Came()]++
}

// steps are the steps of a copy of a scene that nothing disturbs.
func steps(t *testing.T) (all []string) {
	t.Helper()
	s := scenes(t)
	s.home.On(func(step string) { all = append(all, step) })
	s.begins()
	s.ends(nil)
	s.home.Stop()
	return all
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
	closed(t, s.home.Music)
	if s.home.Stop(); all < 80 || len(before.Copied) < 6 {
		t.Errorf("after %d steps the disk calls %d files copied", all, len(before.Copied))
	}
}

// TestTheBridgeCanDieAnywhereInACopy: before and after each write of the copy and each
// request, and then once more at one of the first few such steps of the next start. The copy
// comes to the same end: no byte is sent twice, no session is left, and no file is called
// copied by what was not said, or at another time than the disk had. What the disk calls
// copied goes missing in the library while the bridge is down, which changes none of that: no
// commit speaks of these files again (TestTheBridgeDiesBeforeABatchIsWrittenDown).
func TestTheBridgeCanDieAnywhereInACopy(t *testing.T) {
	all := steps(t)
	if len(all) < 80 {
		t.Fatalf("a copy takes %d steps", len(all))
	}
	firsts := make([]string, 2*len(all)) // each step of the first death twice: without a second one, and with it
	for n, kind := range all {
		firsts[2*n] = kind
	}
	once, twice := reaches(t, "the one death"), reaches(t, "the second death")
	for _, i := range someOf(firsts) {
		n, deaths, second, left := i/2, once, "", 0
		name := fmt.Sprintf("at step %d", n+1)
		if i%2 == 1 {
			deaths, second, left = twice, cloudcopy.Steps[n%len(cloudcopy.Steps)], 1+n/len(cloudcopy.Steps)%4
			name += fmt.Sprintf(" and then at %s %d", second, left)
		}
		deaths.run(t, name, func(t *testing.T) {
			s := scenes(t)
			h, lost := s.home, map[string]time.Time{}
			died := h.DiesAt(n + 1)
			s.begins()
			for h.Dies(died) {
				if second == "" {
					deaths.came(h)
				}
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
				h.Reopens()
				if died = nil; second != "" { // and it is in store for the copy before that goes on
					kind := second
					died, second = h.DiesOnce(func(step string) bool {
						if step == kind {
							left--
						}
						return step == kind && left == 0
					}), ""
				}
				h.Job.Ready(h.Here())
				s.begins()
			}
			s.ends(lost)
		})
	}
}

// TestTheBridgeDiesBeforeABatchIsWrittenDown: the record of its session calls the first file
// copied, and the second changed, which it did at home while the library took the two in; the
// rows of the files have neither yet. The next start asks for the commit once more. What the
// library says of the first file now is what counts; where that is what it said then, the file
// keeps its time, and nothing else is asked or sent.
func TestTheBridgeDiesBeforeABatchIsWrittenDown(t *testing.T) {
	const first, second = "Music/A/1.flac", "Music/A/2.flac"
	for name, c := range map[string]struct {
		down  func(t *testing.T, s *scene)
		want  cloudcopy.Fates
		keeps bool // the first file its time
		asks  string
	}{
		"nothing happened": {func(*testing.T, *scene) {}, cloudcopy.Fates{cloudcopy.OutcomeCopied: {first}, cloudcopy.OutcomeChanged: {second}}, true, "commit"},
		"the first changed too": {func(_ *testing.T, s *scene) { s.home.Put(first, "another song") },
			cloudcopy.Fates{cloudcopy.OutcomeChanged: {first, second}}, false, "commit"},
		"the library lost the first": {func(_ *testing.T, s *scene) { s.loses("A/1.flac") },
			cloudcopy.Fates{cloudcopy.OutcomeCopied: {first}, cloudcopy.OutcomeChanged: {second}}, false, "commit status check capacity create chunk chunk chunk commit"},
		"the library has another in its place": {func(_ *testing.T, s *scene) { s.loses("A/1.flac"); s.has("A/1.flac", "somebody else's") },
			cloudcopy.Fates{cloudcopy.OutcomeOther: {first}, cloudcopy.OutcomeChanged: {second}}, false, "commit"},
	} {
		t.Run(name, func(t *testing.T) {
			s := pair2(t)
			h, taken := s.home, false
			died := h.DiesOnce(func(step string) bool {
				if step == cloudcopy.StepAsked && s.last() == "commit" && !taken {
					taken = true
					should(t, os.WriteFile(h.At(second), []byte("a song that changed"), 0o644))
				}
				return taken && step == cloudcopy.StepWritten
			})
			s.begins()
			if !h.Dies(died) {
				t.Fatal("the copy came to its end first")
			}
			disk, err := h.Kept()
			at := disk.Copied["A/1.flac"]
			if err != nil || disk.State != cloudcopy.CopyRunning || disk.Session == "" || at.IsZero() {
				t.Fatalf("the disk has %+v (%v)", disk, err)
			}
			h.Hands.Move(time.Hour)
			c.down(t, s)
			s.was()
			h.Again()
			_, files := h.Finishes(c.want)
			if got := strings.Join(s.was(), " "); got != c.asks {
				t.Errorf("the next start asked\n  %s\nwant\n  %s", got, c.asks)
			}
			if f := files[first]; f.At.Equal(at) != c.keeps || f.At.Before(at) {
				t.Errorf("the first file was copied at %v by what the disk had, and is now said to be of %v", at, f.At)
			}
			if left := s.sessions(); len(left) != 0 {
				t.Errorf("%d sessions are left", len(left))
			}
		})
	}
}

// TestTheBridgeCanDieWhereTheCopyWaits, or has just waited: for the library to make a session,
// and to store a file, which the library loses instead. The disk never says that the copy
// waits: no start goes on with one that does.
func TestTheBridgeCanDieWhereTheCopyWaits(t *testing.T) {
	begins := func(t *testing.T) *scene {
		t.Helper()
		s := pair2(t)
		var refused, lost atomic.Bool
		s.late(func(name string) bool { return name == "A/2.flac" && !lost.Load() })
		late, there := s.wire, filepath.Join(s.root, "A", "2.flac")
		s.on(func(w http.ResponseWriter, r *http.Request, library http.Handler) {
			switch asking(r) {
			case "create":
				if !refused.Swap(true) {
					refusal(http.StatusServiceUnavailable, "storage_unavailable", "Retry-After", "40")(w, r)
					return
				}
			case "check":
				if _, err := os.Stat(there); err == nil && !lost.Swap(true) {
					should(t, os.Remove(there))
				}
			}
			late(w, r, library)
		})
		return s
	}
	s, all := begins(t), 0
	s.home.On(func(string) { all++ })
	s.begins()
	s.arrives(nil)
	if s.home.Stop(); all < 30 {
		t.Fatalf("such a copy takes %d steps", all)
	}
	for _, n := range some(all) {
		t.Run(fmt.Sprintf("at step %d", n+1), func(t *testing.T) {
			t.Parallel()
			s := begins(t)
			h := s.home
			died := h.DiesAt(n + 1)
			s.begins()
			for h.Dies(died) {
				if d, err := h.Kept(); err != nil || d.State != "" && d.State != cloudcopy.CopyRunning && d.State != cloudcopy.CopyFinished {
					t.Errorf("the disk says that the copy is %q (%v)", d.State, err)
				}
				h.Again()
				died = nil
				s.begins()
			}
			s.arrives(nil)
		})
	}
}

// TestWhatTheNextStartGoesOnWith is a copy that was under way, and one that has ended whose
// last word to the library is still to be said. Every other one stays as it is.
func TestWhatTheNextStartGoesOnWith(t *testing.T) {
	h := pair2(t).home
	h.Hands.Free(nil)
	for _, c := range []struct {
		state string
		batch bool
		want  bool
	}{
		{cloudcopy.CopyRunning, false, true}, {cloudcopy.CopyRunning, true, true},
		{cloudcopy.CopyPaused, false, false}, {cloudcopy.CopyPaused, true, false},
		{cloudcopy.CopyPausing, false, false}, {cloudcopy.CopyPausing, true, false}, // which the disk has as paused, where it has it
		{cloudcopy.CopyFinished, false, false}, {cloudcopy.CopyFinished, true, true},
		{cloudcopy.CopyCancelled, false, false}, {cloudcopy.CopyCancelled, true, true},
		{cloudcopy.CopyStopped, false, false}, {cloudcopy.CopyStopped, true, true},
	} {
		if got := h.GoesOn(c.state, c.batch); got != c.want {
			t.Errorf("with a copy that is %s, and files under way: %v, the next start goes on: %v", c.state, c.batch, got)
		}
		if st := h.Copy(); c.state == cloudcopy.CopyPausing && st.State != cloudcopy.CopyPaused {
			t.Errorf("a copy that was being paused is %s after the next start", brief(st))
		}
	}
}
