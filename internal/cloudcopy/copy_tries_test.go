package cloudcopy_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
	"github.com/acoseac/1-bit-bridge/internal/upload"
)

// What a copy goes over again, what it does not, and how long it waits for somebody who
// listens.

// about is how often the library was asked in a check for the file called name, since the
// last look.
func (c *cloud) about(name string) (n int) {
	for _, files := range c.checks() {
		if slices.ContainsFunc(files, func(f asked) bool { return f.Path == name }) {
			n++
		}
	}
	return n
}

// TestTheOneLaterTry: a file that could not be read, or that nobody could speak for, is gone
// over once more after the last batch, and what it is then, it stays. The library is asked
// first, and only one that is not there is sent anew. No other outcome is tried again.
func TestTheOneLaterTry(t *testing.T) {
	const one, two = "Music/A/1.flac", "Music/A/2.flac"
	// Each case is of the file one, which goes with two in the first batch.
	// away takes it from the disk, and puts it back once the library is asked for it a
	// second time, or another in its place.
	away := func(back string) func(t *testing.T, s *scene) {
		return func(t *testing.T, s *scene) {
			h := s.home
			h.Put("another.flac", "a song of another length")
			should(t, os.Rename(h.At(one), h.At("aside.flac")))
			s.on(func(w http.ResponseWriter, r *http.Request, library http.Handler) {
				if asking(r) == "check" && back != "" && s.about("A/1.flac") == 2 {
					should(t, os.Rename(h.At(back), h.At(one)))
				}
				library.ServeHTTP(w, r)
			})
		}
	}
	// unheard has the library say a word for it that this release does not know, the first
	// times times that it is asked.
	unheard := func(times int) func(t *testing.T, s *scene) {
		return func(_ *testing.T, s *scene) {
			s.changes(func(files []answered) []answered {
				for i := range files {
					if files[i].Path == "A/1.flac" && s.about("A/1.flac") <= times {
						files[i].State = "a_new_word"
					}
				}
				return files
			})
		}
	}
	// gone has the library know nothing any more of the first session at its commit, or of
	// each one: after it has brought the files in, or before.
	gone := func(each, done bool) func(t *testing.T, s *scene) {
		return func(_ *testing.T, s *scene) {
			var mu sync.Mutex
			first := ""
			s.on(func(w http.ResponseWriter, r *http.Request, library http.Handler) {
				if what := asking(r); what != "commit" && what != "status" {
					library.ServeHTTP(w, r)
					return
				}
				id := strings.Split(r.URL.Path, "/")[4]
				mu.Lock()
				if first == "" {
					first = id
				}
				ours := first == id
				mu.Unlock()
				if !ours && !each {
					library.ServeHTTP(w, r)
					return
				}
				if done {
					library.ServeHTTP(httptest.NewRecorder(), r)
				}
				refusal(http.StatusNotFound, "not_found")(w, r)
			})
		}
	}
	// received has the library receive it, and what becomes of its file there before it is
	// asked again.
	received := func(then func(at string) error) func(t *testing.T, s *scene) {
		return func(t *testing.T, s *scene) {
			var done atomic.Bool
			s.late(func(name string) bool { return name == "A/1.flac" && !done.Load() })
			late := s.wire
			s.on(func(w http.ResponseWriter, r *http.Request, library http.Handler) {
				if asking(r) == "check" && s.about("A/1.flac") == 2 && !done.Swap(true) {
					should(t, then(filepath.Join(s.root, "A", "1.flac")))
				}
				late(w, r, library)
			})
		}
	}
	const ours, theirs = "this bridge's words", "the library's"
	for _, c := range []struct {
		name     string
		do       func(t *testing.T, s *scene)
		want     cloudcopy.Fates
		says     string // who says why it came to that, "" for nobody
		asked    int    // how often the library is asked for it
		sessions int    // and in how many it is
	}{
		{"it is there again", away("aside.flac"), cloudcopy.Fates{cloudcopy.OutcomeCopied: {one, two}}, "", 2, 1},
		{"another is there", away("another.flac"), cloudcopy.Fates{cloudcopy.OutcomeChanged: {one}, cloudcopy.OutcomeCopied: {two}}, "", 2, 0},
		{"it is not there", away(""), cloudcopy.Fates{cloudcopy.OutcomeUnreadable: {one}, cloudcopy.OutcomeCopied: {two}}, ours, 2, 0},
		{"a word nobody knows, once", unheard(1), cloudcopy.Fates{cloudcopy.OutcomeCopied: {one, two}}, "", 2, 1},
		{"a word nobody knows", unheard(9), cloudcopy.Fates{cloudcopy.OutcomeUnknown: {one}, cloudcopy.OutcomeCopied: {two}}, "", 2, 0},
		{"its session went", gone(false, false), cloudcopy.Fates{cloudcopy.OutcomeCopied: {one, two}}, "", 2, 2},
		{"its session went once it was stored", gone(false, true), cloudcopy.Fates{cloudcopy.OutcomeCopied: {one, two}}, "", 2, 1},
		{"each session goes", gone(true, false), cloudcopy.Fates{cloudcopy.OutcomeUnknown: {one, two}}, "", 2, 2},
		{"it was received, and goes before it is stored", received(os.Remove), cloudcopy.Fates{cloudcopy.OutcomeCopied: {one, two}}, "", 3, 2},
		{"it was received, and another has its place before it is stored", received(func(at string) error { return os.WriteFile(at, []byte("another program's"), 0o644) }),
			cloudcopy.Fates{cloudcopy.OutcomeOther: {one}, cloudcopy.OutcomeCopied: {two}}, theirs, 2, 1},
		{"none of it goes through", func(_ *testing.T, s *scene) {
			fails := refusal(http.StatusInternalServerError, "internal")
			s.answers("chunk", fails, fails, fails, nil)
		}, cloudcopy.Fates{cloudcopy.OutcomeFailed: {one}, cloudcopy.OutcomeCopied: {two}}, ours, 1, 1},
		{"two commits fail", func(_ *testing.T, s *scene) {
			looks := func(paths []string) error {
				if len(paths) == 1 && filepath.Base(paths[0]) == "1.flac" {
					return errors.New("no")
				}
				return nil
			}
			s.looks.Store(&looks)
		}, cloudcopy.Fates{cloudcopy.OutcomeFailed: {one}, cloudcopy.OutcomeCopied: {two}}, theirs, 1, 1},
		{"it arrives as other bytes twice", func(_ *testing.T, s *scene) {
			var chunks atomic.Int32
			s.on(func(w http.ResponseWriter, r *http.Request, library http.Handler) {
				if asking(r) == "chunk" && chunks.Add(1) <= 2 {
					data, _ := io.ReadAll(r.Body)
					data[0] ^= 1
					r.Body = io.NopCloser(bytes.NewReader(data))
				}
				library.ServeHTTP(w, r)
			})
		}, cloudcopy.Fates{cloudcopy.OutcomeDamaged: {one}, cloudcopy.OutcomeCopied: {two}}, "", 1, 1},
		{"it is another one since the plan", func(_ *testing.T, s *scene) { s.home.Put(one, "another song") },
			cloudcopy.Fates{cloudcopy.OutcomeChanged: {one}, cloudcopy.OutcomeCopied: {two}}, "", 1, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := pair2(t)
			c.do(t, s)
			s.home.Begin()
			_, files := s.home.Finishes(c.want)
			for name, f := range files {
				if (f.Reason != "") != (name == one && c.says == ours) || (f.LibraryReason != "") != (name == one && c.says == theirs) {
					t.Errorf("of %s this bridge says %q and the library %q", name, f.Reason, f.LibraryReason)
				}
			}
			sessions := 0
			for _, names := range s.creates() {
				if slices.Contains(names, "A/1.flac") {
					sessions++
				}
			}
			if asked := s.about("A/1.flac"); asked != c.asked || sessions != c.sessions {
				t.Errorf("the library is asked for the file %d times and it is in %d sessions, want %d and %d", asked, sessions, c.asked, c.sessions)
			}
			s.was()
			s.home.Stop()
			s.home.Again()
			s.home.Finishes(c.want)
			if was := s.was(); len(was) != 0 {
				t.Errorf("once the copy has ended, a restart asks the library %q", was)
			}
		})
	}
}

// TestALibraryThatBringsInOneFileACommit, and cannot just now each time before that, as one
// does that has no more room for files on their way to its storage. The copy waits for as
// long as it asks for, stays on its one session, sends no byte twice and gives no file up.
func TestALibraryThatBringsInOneFileACommit(t *testing.T) {
	c := newCloud(t)
	h := c.home()
	s := &scene{cloud: c, home: h, sent: map[string]string{}, want: cloudcopy.Fates{}}
	var names []string
	for n := range 6 {
		name := fmt.Sprintf("A/%d.flac", n)
		s.sent[name] = music(name, aChunk+1)
		h.Put("Music/"+name, s.sent[name])
		names = append(names, "Music/"+name)
	}
	s.want[cloudcopy.OutcomeCopied] = names
	h.Index(names...)
	h.Plan("Music")
	h.Ready()
	s.had = c.files()
	c.was()

	var room, creates, commits atomic.Int32
	looks := func(paths []string) error {
		if len(paths) == 1 && strings.HasSuffix(paths[0], ".flac") && room.Add(-1) < 0 {
			return errors.New("no room")
		}
		return nil
	}
	c.looks.Store(&looks)
	c.on(func(w http.ResponseWriter, r *http.Request, library http.Handler) {
		what := asking(r)
		if what == "create" && creates.Add(1) == 1 || what == "commit" && commits.Add(1)%2 == 1 {
			refusal(http.StatusServiceUnavailable, "storage_unavailable", "Retry-After", "40")(w, r)
			return
		}
		if what == "commit" {
			room.Store(1)
		}
		library.ServeHTTP(w, r)
	})
	all := s.waits()
	h.Begin()
	s.ends(nil)
	got := all()
	if len(got) != 1+len(names) || creates.Load() != 2 || commits.Load() != int32(2*len(names)) {
		t.Errorf("the copy waits %d times over %d creates and %d commits", len(got), creates.Load(), commits.Load())
	}
	for _, w := range got {
		if w.of != 40*time.Second || w.st.State != cloudcopy.CopyWaiting || w.st.Reason != "library-cannot-now" ||
			w.st.Kind != cloudcopy.KindNotAvailable || w.st.Cause != "storage_unavailable" {
			t.Errorf("a wait of %v, in which the copy is %s", w.of, brief(w.st))
		}
	}
}

// TestACopyGivesWayToWhoeverListens for half a minute before it asks the library something,
// and for five seconds before each part of a file that it reads, to send it or to compare
// it, or sends; and not at all where nobody listens.
func TestACopyGivesWayToWhoeverListens(t *testing.T) {
	for _, listens := range []bool{true, false} {
		t.Run(fmt.Sprint(listens), func(t *testing.T) {
			c := newCloud(t)
			c.got("A/0.flac", "sent by a bridge")
			h := c.home()
			s := &scene{cloud: c, home: h, sent: map[string]string{"A/1.flac": music("1", 2*aChunk+7), "A/2.flac": "a short song"},
				want: cloudcopy.Fates{cloudcopy.OutcomeCopied: {"Music/A/0.flac", "Music/A/1.flac", "Music/A/2.flac"}}, had: c.files()}
			h.Put("Music/A/0.flac", "sent by a bridge")
			for name, body := range s.sent {
				h.Put("Music/"+name, body)
			}
			h.Index("Music/A/2.flac")
			h.Plan("Music")
			h.Ready()
			c.was()
			if listens {
				h.Playing.Store(1)
			}
			var mu sync.Mutex
			var since, before time.Duration
			waited := map[string][]time.Duration{}
			h.Hands.Free(func(d time.Duration) {
				mu.Lock()
				defer mu.Unlock()
				since += d
			})
			h.On(func(step string) {
				mu.Lock()
				defer mu.Unlock()
				switch step {
				case cloudcopy.StepAsk:
					before, since = since, 0
				case cloudcopy.StepAsked:
					what := s.last()
					waited[what] = append(waited[what], before)
				}
			})
			h.Begin()
			s.ends(nil)
			mu.Lock()
			defer mu.Unlock()
			const long, short = 30 * time.Second, 5 * time.Second
			want := map[string][]time.Duration{"check": {long}, "capacity": {short + long}, "create": {2 * short}, "chunk": {short, short, short, short}, "commit": {0}}
			if !listens {
				want = map[string][]time.Duration{"check": {0}, "capacity": {0}, "create": {0}, "chunk": {0, 0, 0, 0}, "commit": {0}}
			}
			if !reflect.DeepEqual(waited, want) {
				t.Errorf("the copy waits %v before what it asks, want %v", waited, want)
			}
		})
	}
}

// TestALargeCopy is in the middle of a library of two hundred thousand files, of which the
// library has received a tenth and not stored it yet. It asks and writes in parts, however
// many files there are, and the memory holds one part at a time beside the two buffers of
// a chunk: the bound says so at the full size alone, whose files would take more than that
// all together. A sign-out takes all of it with it.
func TestALargeCopy(t *testing.T) {
	const bound = 2*4<<20 + 3<<20
	const files, received, left, rounds = largeCopy, largeCopy / 10, largeCopy / 20, 3
	c := newCloud(t)
	h := c.home()
	h.Songs("Music/A real one.flac")
	h.Plan("Music")
	h.Ready()
	h.Grows(files, received, left)
	c.was()
	live := func() int64 {
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return int64(m.HeapAlloc)
	}
	var (
		mu     sync.Mutex
		writes []time.Duration
		seen   = make([]byte, files) // how often the library was asked about each
		before = live()
		most   int64
	)
	c.on(func(w http.ResponseWriter, r *http.Request, library http.Handler) {
		mu.Lock()
		defer mu.Unlock()
		most = max(most, live())
		if asking(r) != "check" {
			library.ServeHTTP(w, r)
			return
		}
		question := c.checks()[0]
		c.was() // else the questions would fill the memory
		out := struct {
			Files []answered `json:"files"`
		}{}
		for _, f := range question {
			n, state := 0, upload.StatePresent
			if _, err := fmt.Sscanf(filepath.Base(f.Path), "%d", &n); err != nil {
				state = upload.StateAbsent // the real one
			} else if seen[n]++; n < received && seen[n] < rounds {
				state = upload.StateReceived
			}
			out.Files = append(out.Files, answered{Path: f.Path, State: state})
		}
		if len(question) > 1000 || len(question) > 100 && out.Files[0].State != upload.StateReceived && seen[0] < rounds {
			t.Errorf("the library is asked about %d files at once", len(question))
		}
		w.Header().Set(versionHeader, "1")
		_ = json.NewEncoder(w).Encode(out)
	})
	var write time.Time
	h.On(func(step string) {
		switch step {
		case cloudcopy.StepWrite:
			write = time.Now()
		case cloudcopy.StepWritten:
			writes = append(writes, time.Since(write))
		}
	})
	passing(h)
	began := time.Now()
	press(t, func() error { return h.Job.ResumeCopy(t.Context(), h.Here()) })
	st := h.Comes(cloudcopy.CopyFinished, cloudcopy.CopyPaused, cloudcopy.CopyStopped)
	took := time.Since(began)
	mu.Lock()
	defer mu.Unlock()
	counts := map[cloudcopy.Outcome]int64{}
	for _, o := range st.Outcomes {
		if o.Count > 0 {
			counts[o.Outcome] = o.Count
		}
	}
	if want := map[cloudcopy.Outcome]int64{cloudcopy.OutcomeCopied: 1, cloudcopy.OutcomeSameSize: files}; st.State != cloudcopy.CopyFinished ||
		!reflect.DeepEqual(counts, want) || st.Left.Count != 0 {
		t.Fatalf("the copy is %s, and came to %v with %d files left, want %v", brief(st), counts, st.Left.Count, want)
	}
	for n, times := range seen {
		if want := map[bool]byte{true: 1, false: 0}[n < received+left]; n < received && times != rounds || n >= received && times != want {
			t.Fatalf("the library is asked %d times about file %d", times, n)
		}
	}
	if least := left/100 + rounds*received/1000; len(writes) < least {
		t.Errorf("the copy is written down %d times, want no less than %d: one part at a time", len(writes), least)
	}
	if files == 200_000 && most-before > bound {
		t.Errorf("%d bytes more are in the memory during the copy, want no more than %d", most-before, bound)
	}
	page, err := h.CopyPage(st.PlanID, cloudcopy.OutcomeSameSize, "")
	for range 3 {
		if err != nil || len(page.Files) != 200 || page.Next == "" {
			t.Fatalf("a page has %d files, next %q (%v)", len(page.Files), page.Next, err)
		}
		page, err = h.CopyPage(st.PlanID, cloudcopy.OutcomeSameSize, page.Next)
	}
	t.Logf("%d files, of which %d were left and %d received, in %v: %d writes, the longest %v; %d KiB in the memory at the most, past what was there",
		files, left, received, took, len(writes), slices.Max(writes), (most-before)>>10)
	h.Hands.Free(nil)
	signOut(t, h)
	comes(t, "the end of the database", func() bool { return len(places(t, h)) == 0 })
}
