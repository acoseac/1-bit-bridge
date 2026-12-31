package cloudcopy_test

import (
	"fmt"
	"net/http"
	"path"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
)

// When a copy asks the library again, by the clock.

// TestWhenTheLibraryIsAskedForWhatItHasReceived: a minute after it had received the first
// such file, whatever else goes on, and then after waits that grow to five minutes. A file
// that it has stored makes the next wait a minute again. Where it cannot say, it is not
// asked again before the time that it names, or, in the wait for something else, not
// before the next turn; and that wait is no longer for it.
func TestWhenTheLibraryIsAskedForWhatItHasReceived(t *testing.T) {
	beside := []string{"0s check 0", "0s commit 0", "0s check 1", "0s commit 1", "1m0s check 0", "2m30s check 0", "3m20s commit 1", "4m45s check 0"}
	for _, c := range []struct {
		name    string
		batch   int               // files in one
		commits time.Duration     // how long each commit of the library's takes
		stored  []time.Duration   // when it has stored each file, since the press
		refuses map[string]string // what it cannot do just now, and the seconds after which it wants to be asked again
		want    []string
	}{
		{"after the last batch", 9, 0, []time.Duration{10 * time.Minute, 20 * time.Minute}, nil, []string{
			"0s check 0 1", "0s commit 0 1", "1m0s check 0 1", "2m30s check 0 1", "4m45s check 0 1", "8m7.5s check 0 1", "13m7.5s check 0 1",
			"14m7.5s check 1", "15m37.5s check 1", "17m52.5s check 1", "21m15s check 1"}},
		{"between the batches", 1, 40 * time.Second, []time.Duration{3 * time.Minute, 3 * time.Minute, 0, 0, 0}, nil, []string{
			"0s check 0", "0s commit 0", "40s check 1", "40s commit 1", "1m20s check 2", "1m20s commit 2", "2m0s check 0 1", "2m0s check 3", "2m0s commit 3",
			"2m40s check 4", "2m40s commit 4", "3m30s check 0 1"}},
		{"in the wait for something else", 1, 0, []time.Duration{4 * time.Minute, 0}, map[string]string{"0s commit 1": "200"}, beside},
		{"in the wait for something else, where it cannot say", 1, 0, []time.Duration{4 * time.Minute, 0},
			map[string]string{"0s commit 1": "200", "1m0s check 0": "20", "2m30s check 0": "20"}, beside},
		{"where it cannot say", 1, 0, []time.Duration{200 * time.Second}, map[string]string{"1m0s check 0": "100", "2m40s check 0": "100"}, []string{
			"0s check 0", "0s commit 0", "1m0s check 0", "2m40s check 0", "4m20s check 0"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			lib := newCloud(t)
			h := lib.home()
			var names []string
			for n := range c.stored {
				names = append(names, fmt.Sprintf("Music/A/%d.flac", n))
			}
			h.Songs(names...)
			h.Plan("Music")
			h.Ready()
			lib.was()
			h.Batches(c.batch, 1<<20)
			passing(h)
			start := h.Hands.Now()
			since := func() time.Duration { return h.Hands.Now().Sub(start) }
			lib.late(func(name string) bool { return since() < c.stored[name[len("A/")]-'0'] })
			answers := lib.wire
			var mu sync.Mutex
			var asked []string
			lib.on(func(w http.ResponseWriter, r *http.Request, library http.Handler) {
				var about []string
				what := asking(r)
				switch what {
				case "check":
					all := lib.checks()
					for _, f := range all[len(all)-1] {
						about = append(about, f.Path)
					}
				case "commit":
					all := lib.creates()
					about = all[len(all)-1]
				default:
					answers(w, r, library)
					return
				}
				line := fmt.Sprintf("%v %s", since(), what)
				for _, name := range about {
					line += " " + strings.TrimSuffix(path.Base(name), ".flac")
				}
				mu.Lock()
				asked = append(asked, line)
				mu.Unlock()
				if after, no := c.refuses[line]; no {
					refusal(http.StatusServiceUnavailable, "storage_unavailable", "Retry-After", after)(w, r)
					return
				}
				if what == "commit" {
					h.Hands.Move(c.commits)
				}
				answers(w, r, library)
			})
			h.Begin()
			st, _ := h.Finishes(cloudcopy.Fates{cloudcopy.OutcomeCopied: names})
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(asked, c.want) {
				t.Errorf("the library is asked\n%s\nwant\n%s", strings.Join(asked, "\n"), strings.Join(c.want, "\n"))
			}
			if last := asked[len(asked)-1]; !strings.HasPrefix(last, st.MovedAt.Sub(start).String()+" ") || !st.EndedAt.Equal(*st.MovedAt) {
				t.Errorf("after %q the last step forward is at %v, and the end at %v", last, st.MovedAt.Sub(start), st.EndedAt.Sub(start))
			}
		})
	}
}

// TestAWaitIsShortAgainAfterAStepForward, where the library names no time for one: here it
// takes a part of a file, after two waits for an answer.
func TestAWaitIsShortAgainAfterAStepForward(t *testing.T) {
	s := pair2(t)
	all := s.waits()
	var creates, chunks, looks atomic.Int32
	s.on(func(w http.ResponseWriter, r *http.Request, library http.Handler) {
		switch what := asking(r); {
		case what == "create" && creates.Add(1) <= 6, what == "chunk" && chunks.Add(1) == 2, what == "status" && looks.Add(1) == 1:
			cloudcopy.Lost(w, r)
		default:
			library.ServeHTTP(w, r)
		}
	})
	s.home.Begin()
	s.home.Finishes(s.want)
	var waits []time.Duration
	for _, w := range all() {
		waits = append(waits, w.of)
	}
	if want := []time.Duration{5 * time.Second, 7500 * time.Millisecond, 5 * time.Second}; !slices.Equal(waits, want) {
		t.Errorf("the copy waits %v, want %v", waits, want)
	}
}

// TestFoldersThatTheLibraryCannotRead make a copy wait for none of the others: each time
// that it asks about files, it has as many requests anew to find those of such a folder.
func TestFoldersThatTheLibraryCannotRead(t *testing.T) {
	const batches, files = 19, 8 // six requests more for each batch, and a hundred are what one asking has
	c := newCloud(t)
	h := c.home()
	want := cloudcopy.Fates{}
	for b := range batches {
		for n := range files {
			as := cloudcopy.OutcomeSameSize
			if n == 3 {
				as = cloudcopy.OutcomeUnknown
			}
			want[as] = append(want[as], fmt.Sprintf("Music/%02d/%d.flac", b, n))
		}
	}
	h.Songs(slices.Concat(want[cloudcopy.OutcomeSameSize], want[cloudcopy.OutcomeUnknown])...)
	h.Plan("Music")
	h.Ready()
	for _, name := range want[cloudcopy.OutcomeSameSize] {
		c.has(strings.TrimPrefix(name, "Music/"), "the song "+name)
	}
	c.unreadable(func(name string) bool { return path.Base(name) == "3.flac" })
	h.Batches(files, 1<<20)
	waited := passing(h)
	h.Begin()
	h.Finishes(want)
	if waited() != 0 {
		t.Errorf("the copy waits %v", waited())
	}
}

// TestNoMoreThanTheLibraryTakesAtOnce goes into one session, however many files a batch
// may have here, and room for exactly these is enough.
func TestNoMoreThanTheLibraryTakesAtOnce(t *testing.T) {
	s := pair2(t)
	s.answers("capacity", wrote(http.StatusOK, fmt.Sprintf(`{"availableBytes":%d,"maxFileBytes":1048576,"maxSessionFiles":1}`, len(s.sent["A/1.flac"]))))
	s.home.Begin()
	s.ends(nil)
	if got := s.creates(); !slices.EqualFunc(got, [][]string{{"A/1.flac"}, {"A/2.flac"}}, slices.Equal) {
		t.Errorf("the sessions are %q", got)
	}
}

// TestACopyThatWaitedIsAtWorkAgain as soon as it sends something, and says when the library
// last took some of it.
func TestACopyThatWaitedIsAtWorkAgain(t *testing.T) {
	s := pair2(t)
	h := s.home
	first, second := cloudcopy.NewHeld(s.real), cloudcopy.NewHeld(s.real)
	var creates, chunks atomic.Int32
	s.on(func(w http.ResponseWriter, r *http.Request, library http.Handler) {
		n := int32(0)
		if asking(r) == "chunk" {
			n = chunks.Add(1)
		}
		switch {
		case asking(r) == "create" && creates.Add(1) == 1:
			refusal(http.StatusServiceUnavailable, "storage_unavailable", "Retry-After", "40")(w, r)
		case n == 1:
			first.ServeHTTP(w, r)
		case n == 2:
			second.ServeHTTP(w, r)
		default:
			library.ServeHTTP(w, r)
		}
	})
	begun := h.Hands.Now()
	h.Begin()
	is := func(when string, moved time.Duration) {
		t.Helper()
		if st := h.Copy(); st.State != cloudcopy.CopyRunning || st.Reason != "" || st.MovedAt.Sub(begun) != moved {
			t.Errorf("%s the copy is %s, and moved on after %v; want %v", when, brief(st), st.MovedAt.Sub(begun), moved)
		}
	}
	cloudcopy.Within(t, first.Here, "the first part of the first file")
	is("while the first part is sent", 0)
	h.Hands.Move(time.Minute)
	close(first.Go)
	cloudcopy.Within(t, second.Here, "the second part")
	is("while the second part is sent", time.Minute+40*time.Second)
	close(second.Go)
	s.ends(nil)
}
