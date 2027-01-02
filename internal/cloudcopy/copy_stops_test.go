package cloudcopy_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
	"github.com/acoseac/1-bit-bridge/internal/dsn"
	"github.com/acoseac/1-bit-bridge/internal/upload"
)

// What a copy waits for, what pauses it until somebody presses, and what ends it.

// pair2 is a plan that is ready, of two files that are to be sent, the first of them in
// three chunks.
func pair2(t *testing.T) *scene { t.Helper(); return pairOf(t, "") }

// pairOf is pair2 with a sign-in that a phone called phone made.
func pairOf(t *testing.T, phone string) *scene {
	t.Helper()
	c := newCloud(t)
	h := c.homeOf(phone)
	s := &scene{cloud: c, home: h, sent: map[string]string{"A/1.flac": music("1", 2*aChunk+7), "A/2.flac": "a short song"},
		want: cloudcopy.Fates{cloudcopy.OutcomeCopied: {"Music/A/1.flac", "Music/A/2.flac"}}}
	for name, body := range s.sent {
		h.Put("Music/"+name, body)
	}
	h.Index("Music/A/1.flac", "Music/A/2.flac")
	h.Plan("Music")
	h.Holds(cloudcopy.Files{cloudcopy.GroupToSend: {"Music/A/1.flac", "Music/A/2.flac"}})
	s.had = c.files()
	c.was()
	passing(h)
	return s
}

// brief is what st says, without its lists.
func brief(st cloudcopy.CopyStatus) string {
	return fmt.Sprintf("%s for %q about %q (%s: %s, %d bytes short): %s %s", st.State, st.Reason, st.Folder, st.Kind, st.Cause, st.ShortBytes, st.Message, st.Next)
}

// waited is one wait of a copy and what it said of itself then.
type waited struct {
	of time.Duration
	st cloudcopy.CopyStatus
}

// waits has every wait of s pass at once, and answers those that there were.
func (s *scene) waits() func() []waited {
	var mu sync.Mutex
	var all []waited
	s.home.Hands.Free(func(d time.Duration) {
		st := cloudcopy.Heard(s.home.Job.CopyStatus(cloudcopy.Console()))
		mu.Lock()
		defer mu.Unlock()
		all = append(all, waited{d, st})
	})
	return func() []waited {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(all)
	}
}

// copyAsks is what a copy asks the library for (asking).
var copyAsks = []string{"check", "capacity", "create", "chunk", "commit"}

// troubles are a library's that pass by themselves, with the reason that a copy gives for
// its wait then.
//
// Of a chunk that brings no answer the library is asked at once how much of it came, and
// after three that brought nothing the file is failed (TestAFileThatDoesNotMove): there a
// copy has nothing to wait for.
var troubles = []struct {
	name, reason string
	kind         cloudcopy.Kind
	cause        string
	wait         time.Duration // what the library asks for, 0 for nothing
	answer       http.HandlerFunc
}{
	{"no answer", "unreachable", cloudcopy.KindNotReached, "connection", 0, cloudcopy.Lost},
	{"another's answer", "unreachable", cloudcopy.KindNotReached, "not the library's answer", 0, cloudcopy.Raw(http.StatusBadGateway, nil, "<html>")},
	{"no storage", "library-cannot-now", cloudcopy.KindNotAvailable, "storage_unavailable", 40 * time.Second,
		refusal(http.StatusServiceUnavailable, "storage_unavailable", "Retry-After", "40")},
	{"too often", "library-cannot-now", cloudcopy.KindNotAvailable, "rate_limited", time.Minute, refusal(http.StatusTooManyRequests, "rate_limited", "Retry-After", "60")},
	{"no disk", "library-away", cloudcopy.KindNotAvailable, "root_not_mounted", 0, refusal(http.StatusConflict, "root_not_mounted")},
	{"a stop", "library-cannot-now", cloudcopy.KindNotAvailable, "shutting_down", 5 * time.Second, refusal(http.StatusServiceUnavailable, "shutting_down", "Retry-After", "1")},
	{"a later release's code", "library-cannot-now", cloudcopy.KindNotAvailable, "an unknown code", 0, refusal(http.StatusServiceUnavailable, "a_new_word")},
}

// TestALibraryThatCannotJustNowIsWaitedFor, whatever it is asked and however often it
// refuses: the copy says why it waits, for as long as the library asks for or else longer
// each time, goes on by itself on the session that it has, and sends no byte twice.
func TestALibraryThatCannotJustNowIsWaitedFor(t *testing.T) {
	for _, i := range some(len(copyAsks) * len(troubles)) {
		what, trouble := copyAsks[i%len(copyAsks)], troubles[i/len(copyAsks)]
		if what == "chunk" && trouble.kind == cloudcopy.KindNotReached {
			continue
		}
		t.Run(what+", "+trouble.name, func(t *testing.T) {
			t.Parallel()
			s := pair2(t)
			h, all := s.home, s.waits()
			s.answers(what, trouble.answer, trouble.answer, trouble.answer, nil)
			h.Begin()
			h.Finishes(s.want)
			got := all()
			if len(got) == 0 || len(got) > 4 {
				t.Fatalf("the copy waits %d times", len(got))
			}
			for n, w := range got {
				if w.st.State != cloudcopy.CopyWaiting || w.st.Reason != trouble.reason || w.st.Kind != trouble.kind || w.st.Cause != trouble.cause || w.st.Next == "" {
					t.Errorf("in its wait the copy is %s", brief(w.st))
				}
				if w.of < 5*time.Second || w.of > 5*time.Minute || trouble.wait > 0 && w.of != trouble.wait || trouble.wait == 0 && n > 0 && w.of < got[n-1].of {
					t.Errorf("wait %d is of %v, after one of %v; the library asks for %v", n+1, w.of, got[max(0, n-1)].of, trouble.wait)
				}
			}
			if made := len(s.creates()); made != 1 && what != "create" {
				t.Errorf("%d sessions are asked for", made)
			}
			if left := s.sessions(); len(left) != 0 {
				t.Errorf("%d sessions are left", len(left))
			}
			maps.Copy(s.had, s.sent)
			if got := s.files(); !maps.Equal(got, s.had) {
				t.Errorf("the library holds %q", slices.Sorted(maps.Keys(got)))
			}
		})
	}
}

// longest has an answer that asks for a wait ask for the longest one: with waits of five
// seconds a day would be seventeen thousand requests.
func longest(answer http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		seen := httptest.NewRecorder()
		answer(seen, r)
		maps.Copy(w.Header(), seen.Header())
		if w.Header().Get("Retry-After") != "" {
			w.Header().Set("Retry-After", "300")
		}
		w.WriteHeader(seen.Code)
		_, _ = w.Write(seen.Body.Bytes())
	}
}

// TestADayWithoutAStepForwardPausesTheCopy, not earlier and not later, whatever the
// library is asked, and it is not called finished. A resume gives it another day, and one
// after the library has come back brings the copy to its end.
func TestADayWithoutAStepForwardPausesTheCopy(t *testing.T) {
	for _, i := range some(len(copyAsks) * len(troubles)) {
		what, trouble := copyAsks[i%len(copyAsks)], troubles[i/len(copyAsks)]
		if what == "chunk" && trouble.kind == cloudcopy.KindNotReached {
			continue
		}
		t.Run(what+", "+trouble.name, func(t *testing.T) {
			t.Parallel()
			s := pair2(t)
			h := s.home
			s.answers(what, longest(trouble.answer))
			h.Begin()
			days := 1
			if trouble.name == "no storage" {
				days = 2
			}
			for range days {
				from := h.Hands.Now()
				st := h.Pauses(trouble.reason, "")
				if waited := h.Hands.Now().Sub(from); waited > 24*time.Hour || st.Kind != trouble.kind || st.Cause != trouble.cause || !strings.Contains(st.Message, "24 hours") {
					t.Errorf("after %v the copy is %s", waited, brief(st))
				}
				if since := h.Hands.Now().Sub(*st.StartedAt); since < 24*time.Hour {
					t.Errorf("the copy is paused after %v", since)
				}
				if st.Left.Count != 2 {
					t.Errorf("%d files are left", st.Left.Count)
				}
				if err := h.Resume(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			s.on(nil)
			if st := h.Comes(cloudcopy.CopyPaused, cloudcopy.CopyFinished); st.State == cloudcopy.CopyPaused {
				if err := h.Resume(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			h.Finishes(s.want)
		})
	}
}

// TestAStepForwardWhoseAnswerIsLost: for twenty-three hours the library has no session to give.
// Then a first chunk arrives, and nobody hears its answer, and after that the library cannot for
// as long again. The copy has its full day from that chunk on: it goes on where the library comes
// back in time, and is paused a day after the chunk where it does not.
func TestAStepForwardWhoseAnswerIsLost(t *testing.T) {
	const almost = 23 * time.Hour
	for name, comesBack := range map[string]bool{"and the library comes back": true, "and the library does not come back": false} {
		t.Run(name, func(t *testing.T) {
			s := pair2(t)
			h := s.home
			var mu sync.Mutex
			away, arrived := h.Hands.Now().Add(almost), time.Time{}
			cannot := refusal(http.StatusServiceUnavailable, "storage_unavailable", "Retry-After", "300")
			s.on(func(w http.ResponseWriter, r *http.Request, library http.Handler) {
				mu.Lock()
				defer mu.Unlock()
				what, now := asking(r), h.Hands.Now()
				if (what == "create" || what == "chunk") && now.Before(away) {
					cannot(w, r)
					return
				}
				if what != "chunk" || !arrived.IsZero() {
					library.ServeHTTP(w, r)
					return
				}
				library.ServeHTTP(httptest.NewRecorder(), r)
				arrived, away = now, now.Add(almost)
				if !comesBack {
					away = now.Add(365 * 24 * time.Hour)
				}
				cloudcopy.Lost(w, r)
			})
			h.Begin()
			if comesBack {
				h.Finishes(s.want)
				return
			}
			st := h.Pauses("library-cannot-now", "")
			mu.Lock()
			defer mu.Unlock()
			if since := h.Hands.Now().Sub(arrived); arrived.IsZero() || since < 24*time.Hour || since > 24*time.Hour+5*time.Minute || !st.MovedAt.Equal(arrived) {
				t.Errorf("the copy is paused %v after the chunk of %v, and says that it last moved on at %v", since, arrived, st.MovedAt)
			}
		})
	}
}

// TestFilesThatTurnStoredAreProgress: a library that stores a file every thirteen hours is
// waited for beyond a day, and one that stores nothing for a day pauses the copy. Nothing
// is called copied before it is stored.
func TestFilesThatTurnStoredAreProgress(t *testing.T) {
	const all, hours = 2, 13
	c := newCloud(t)
	h := c.home()
	var names []string
	for n := range all {
		names = append(names, fmt.Sprintf("Music/A/%d.flac", n))
	}
	h.Songs(names...)
	h.Plan("Music")
	h.Ready()
	start, every := h.Hands.Now(), hours*time.Hour
	c.late(func(name string) bool {
		return h.Hands.Now().Before(start.Add(every * time.Duration(name[len("A/")]-'0'+1)))
	})
	var asked, early atomic.Int64
	h.Hands.Free(func(d time.Duration) {
		st := cloudcopy.Heard(h.Job.CopyStatus(cloudcopy.Console()))
		if d < time.Minute || d > 5*time.Minute || st.State != cloudcopy.CopyWaiting || st.Reason != "library-storing" {
			t.Errorf("a wait of %v while the copy is %s", d, brief(st))
		}
		asked.Add(1)
		for _, o := range st.Outcomes {
			if o.Outcome == cloudcopy.OutcomeCopied && o.Count > int64(h.Hands.Now().Sub(start)/every) {
				early.Add(1)
			}
		}
	})
	h.Begin()
	st, files := h.Finishes(cloudcopy.Fates{cloudcopy.OutcomeCopied: names})
	if took := st.EndedAt.Sub(start); took < all*every || took > all*every+5*time.Minute || early.Load() != 0 {
		t.Errorf("after %v the copy is at its end; a file was called copied too early %d times", took, early.Load())
	}
	for n, name := range names {
		if stored := start.Add(every * time.Duration(n+1)); files[name].At.Before(stored) || files[name].At.After(stored.Add(5*time.Minute)) {
			t.Errorf("%s was stored at %v and is dated %v", name, stored, files[name].At)
		}
	}
	if n := asked.Load(); n < all*hours*12 || n > all*hours*14 {
		t.Errorf("the copy waited %d times in %d hours", n, all*hours)
	}
	if got := c.sent(); len(got) != all || len(c.creates()) != 1 {
		t.Errorf("the library was sent %v in %d sessions", got, len(c.creates()))
	}
}

// TestALibraryThatStoresNothingPausesTheCopy after a day, and once it has stored the files
// a resume finds that, sending nothing. So does a new start of the copy, where it was
// cancelled while only such files were left.
func TestALibraryThatStoresNothingPausesTheCopy(t *testing.T) {
	for _, cancelled := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancelled: %v", cancelled), func(t *testing.T) {
			t.Parallel()
			s := pair2(t)
			h := s.home
			var stored atomic.Bool
			s.late(func(string) bool { return !stored.Load() })
			goes := func() error { return h.Resume(t.Context()) }
			var st cloudcopy.CopyStatus
			if h.Begin(); cancelled {
				h.Comes(cloudcopy.CopyWaiting, cloudcopy.CopyPaused)
				press(t, func() error { return h.Cancel(t.Context()) })
				st = h.Comes(cloudcopy.CopyCancelled)
				goes = func() error { return h.Job.StartCopy(t.Context(), cloudcopy.Console(), h.Here(), st.PlanID) }
			} else if st = h.Pauses("library-storing", ""); h.Hands.Now().Sub(*st.StartedAt) < 24*time.Hour {
				t.Errorf("after %v the copy is %s", h.Hands.Now().Sub(*st.StartedAt), brief(st))
			}
			if fates, _ := h.Fates(st); len(fates[cloudcopy.OutcomeReceived]) != 2 || len(fates) != 1 || st.Left.Count != 0 {
				t.Errorf("the copy came to %v, with %d files left", fates, st.Left.Count)
			}
			stored.Store(true)
			if err := goes(); err != nil {
				t.Fatal(err)
			}
			s.ends(nil)
		})
	}
}

// TestWhatPausesACopyUntilSomebodyResumesIt, with the words for it, and how it goes on once
// that is mended: on the same session where there is one, with no byte sent twice.
func TestWhatPausesACopyUntilSomebodyResumesIt(t *testing.T) {
	nonsense := wrote(http.StatusOK, `{"files":"none"}`)
	for _, row := range []struct {
		name, reason string
		kind         cloudcopy.Kind
		cause        string
		short        int64
		do, undo     func(s *scene)
		again        bool // the library refuses a chunk that it was sent, which goes over the wire once more
	}{
		{"no room for the next batch", "library-full", cloudcopy.KindFull, "", 2*aChunk + 7 + 12 - 1000, func(s *scene) { s.free.Store(1000) }, func(s *scene) { s.free.Store(1 << 40) }, false},
		{"no room at the create", "library-full", cloudcopy.KindFull, "insufficient_storage", 0, func(s *scene) { s.answers("create", refusal(http.StatusInsufficientStorage, "insufficient_storage")) }, nil, false},
		{"no room at the create, and no word of how much", "library-full", cloudcopy.KindFull, "insufficient_storage", 0, func(s *scene) {
			s.on(func(w http.ResponseWriter, r *http.Request, library http.Handler) {
				switch what := asking(r); {
				case what == "create":
					refusal(http.StatusInsufficientStorage, "insufficient_storage")(w, r)
				case what == "capacity" && len(s.creates()) > 0:
					refusal(http.StatusServiceUnavailable, "space_unknown")(w, r)
				default:
					library.ServeHTTP(w, r)
				}
			})
		}, nil, false},
		{"no room for a chunk", "library-full", cloudcopy.KindFull, "insufficient_storage", 0, func(s *scene) {
			s.answers("chunk", nil, refusal(http.StatusInsufficientStorage, "insufficient_storage"))
		}, nil, true},
		{"no room at the commit", "library-full", cloudcopy.KindFull, "insufficient_storage", 0, func(s *scene) { s.answers("commit", refusal(http.StatusInsufficientStorage, "insufficient_storage")) }, nil, false},
		{"no copies, by the check", "library-takes-none", "", "", 0, func(s *scene) { s.answers("check", refusal(http.StatusNotFound, "not_found")) }, nil, false},
		{"no copies, by the create", "library-takes-none", cloudcopy.KindNotSupported, "no_replace_unsupported", 0, func(s *scene) { s.answers("create", refusal(http.StatusConflict, "no_replace_unsupported")) }, nil, false},
		{"no copies, by the commit", "library-takes-none", cloudcopy.KindNotSupported, "storage_not_durable", 0, func(s *scene) { s.answers("commit", refusal(http.StatusConflict, "storage_not_durable")) }, nil, false},
		{"no copies, once it has received the files", "library-takes-none", "", "", 0, func(s *scene) {
			s.late(func(string) bool { return true })
			late := s.wire
			s.on(func(w http.ResponseWriter, r *http.Request, library http.Handler) {
				if asking(r) == "check" && len(s.checks()) > 1 {
					refusal(http.StatusNotFound, "not_found")(w, r)
					return
				}
				late(w, r, library)
			})
		}, nil, false},
		{"no answer to the check", "library-bad-answer", "", "", 0, func(s *scene) { s.answers("check", nonsense) }, nil, false},
		{"an answer for other files", "library-bad-answer", "", "", 0, func(s *scene) { s.answers("check", wrote(http.StatusOK, `{"files":[]}`)) }, nil, false},
		{"no word of a session's files", "library-bad-answer", "", "", 0, func(s *scene) {
			s.answers("capacity", wrote(http.StatusOK, `{"availableBytes":null,"maxFileBytes":1048576}`))
		}, nil, false},
		{"no answer to the create", "library-bad-answer", cloudcopy.KindNotUnderstood, "not the form of an answer", 0, func(s *scene) { s.answers("create", wrote(http.StatusCreated, `[]`)) }, nil, false},
		{"no answer to the commit", "library-bad-answer", cloudcopy.KindNotUnderstood, "a file is missing", 0, func(s *scene) { s.answers("commit", wrote(http.StatusOK, `{"files":[]}`)) }, nil, false},
		{"a refusal of a later release's", "library-bad-answer", cloudcopy.KindNotUnderstood, "an unknown code", 0, func(s *scene) { s.answers("create", refusal(http.StatusConflict, "a_new_word")) }, nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := pair2(t)
			h := s.home
			row.do(s)
			waited := passing(h)
			h.Begin()
			st := h.Pauses(row.reason, "")
			if waited() > time.Minute { // the first look at what it has received
				t.Errorf("the copy is paused after %v", waited())
			}
			if st.Kind != row.kind || st.Cause != row.cause && row.kind != "" || st.ShortBytes != row.short {
				t.Errorf("the copy is %s; want %s: %s and %d bytes short", brief(st), row.kind, row.cause, row.short)
			}
			if !strings.Contains(strings.ToLower(st.Next), "resume the copy") {
				t.Errorf("what to do next is %q", st.Next)
			}
			h.Stop()
			h.Again()
			if again := h.Pauses(row.reason, ""); again.Message != st.Message || again.Next != st.Next || again.Kind != st.Kind || again.Cause != st.Cause || again.ShortBytes != st.ShortBytes {
				t.Errorf("after a restart the copy is %s, and was %s", brief(again), brief(st))
			}
			if row.undo != nil {
				row.undo(s)
			}
			s.on(nil)
			if err := h.Resume(t.Context()); err != nil {
				t.Fatal(err)
			}
			if row.again {
				s.arrives(nil)
				return
			}
			s.ends(nil)
		})
	}
}

// TestALibraryThatDoesNotSayItsRoomIsSentTo: the copy finds out by the create, as it does
// where another bridge has taken the room meanwhile. Nobody counts who listens here either.
func TestALibraryThatDoesNotSayItsRoomIsSentTo(t *testing.T) {
	s := pair2(t)
	s.answers("capacity", wrote(http.StatusOK, `{"availableBytes":null,"maxFileBytes":1048576,"maxSessionFiles":100}`))
	here := s.home.Here()
	here.Playing = nil
	if err := s.home.Job.StartCopy(t.Context(), cloudcopy.Console(), here, s.home.Status().ID); err != nil {
		t.Fatal(err)
	}
	s.ends(nil)
}

// TestAWriteThatFailsPausesTheCopy, whichever it is, and nothing goes to the library that
// rests on it. That is a write too: until the disk takes it the copy is being paused, and then
// it is, until somebody resumes it. Then it comes to the same end.
func TestAWriteThatFailsPausesTheCopy(t *testing.T) {
	writes := 0
	s := scenes(t)
	s.home.Fails(func() error { writes++; return nil })
	s.begins()
	s.ends(nil)
	s.home.Stop()
	if writes < 20 {
		t.Fatalf("a copy writes %d times", writes)
	}
	for _, n := range some(writes) {
		t.Run(fmt.Sprintf("write %d", n+1), func(t *testing.T) {
			t.Parallel()
			s := scenes(t)
			h := s.home
			full, left := atomic.Bool{}, n
			full.Store(true)
			h.Fails(func() error {
				if left--; left < 0 && full.Load() {
					return &fs.PathError{Op: "write", Path: h.Dir, Err: errors.New("no space left on device")}
				}
				return nil
			})
			s.begins()
			st := h.Pausing("own-files", "")
			if strings.Contains(st.Message+st.Next+st.Cause, h.Dir) || strings.Contains(st.Message, "no space") {
				t.Errorf("the copy is %s", brief(st))
			}
			asked := s.count()
			s.judged(st)
			if n%2 == 0 {
				if err := h.Resume(t.Context()); err != nil {
					t.Fatal(err)
				}
				h.Pausing("own-files", "")
			}
			full.Store(false)
			h.Pauses("own-files", "")
			h.Idles()
			h.Pauses("own-files", "") // whatever the disk takes by now
			if now := s.count(); now != asked {
				t.Errorf("the library was asked %d times until the write failed, and %d times after it", asked, now)
			}
			if err := h.Resume(t.Context()); err != nil {
				t.Fatal(err)
			}
			s.ends(nil)
		})
	}
}

// rewrites changes the database of h's plan and copy by a connection of its own, for any
// goroutine.
func rewrites(h *cloudcopy.Home, change string) error {
	return alters(filepath.Join(h.Dir, cloudcopy.PlanFileName), change)
}

// alters is rewrites for the database at path.
func alters(path, change string) error {
	db, err := sql.Open("sqlite", dsn.File(path, "_pragma=busy_timeout(5000)"))
	if err != nil {
		return err
	}
	_, err = db.Exec(change)
	return errors.Join(err, db.Close())
}

// TestADatabaseThatFailsPausesTheCopy, whatever of it does: that nothing is left in it to be
// read is not the end of the copy. Nothing is judged by it, and once it is whole again the
// copy comes to the same end, with no byte sent twice.
func TestADatabaseThatFailsPausesTheCopy(t *testing.T) {
	changes := []struct{ what, do, undo string }{
		{"the files cannot be read", `ALTER TABLE files RENAME TO elsewhere`, `ALTER TABLE elsewhere RENAME TO files`},
		{"no outcome can be written", `CREATE TRIGGER no BEFORE UPDATE ON files BEGIN SELECT RAISE(ABORT, 'no'); END`, `DROP TRIGGER no`},
		{"the copy itself cannot be", `CREATE TRIGGER no BEFORE INSERT ON copy BEGIN SELECT RAISE(ABORT, 'no'); END`, `DROP TRIGGER no`},
		{"it has no table that a copy has", `DROP TABLE copy`, `CREATE TABLE copy (id INTEGER PRIMARY KEY, plan INTEGER, head TEXT, batch TEXT, record TEXT)`},
	}
	cases, paused := some(len(steps(t))/7*len(changes)), atomic.Int64{}
	for _, i := range cases {
		change, n := changes[i%len(changes)], 2+7*(i/len(changes))
		t.Run(fmt.Sprintf("%s, from step %d", change.what, n), func(t *testing.T) {
			t.Parallel()
			s := scenes(t)
			h, left := s.home, n
			h.On(func(string) {
				if left--; left == 0 {
					should(t, rewrites(h, change.do))
				}
			})
			s.begins()
			st := h.Comes(cloudcopy.CopyPausing, cloudcopy.CopyPaused, cloudcopy.CopyFinished, cloudcopy.CopyStopped)
			h.On(nil) // the bridge tries to write down that the copy is paused, until the database takes it
			if err := rewrites(h, change.undo); err != nil {
				t.Fatal(err)
			}
			if st.State != cloudcopy.CopyFinished { // it came after the last use of that
				paused.Add(1)
				s.judged(h.Pauses("own-files", ""))
				if err := h.Resume(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			s.ends(nil)
		})
	}
	t.Cleanup(func() {
		if n := int(paused.Load()); n < len(cases)/2 {
			t.Errorf("only %d of %d copies were paused", n, len(cases))
		}
	})
}

// TestAPlanThatDoesNotHoldStopsTheCopy, whatever it is at: the library folders are others
// in the settings, or the index was restored from a backup while the bridge was down. What
// became of the files until then can be read still, no resume goes on, and a new plan can
// be made.
func TestAPlanThatDoesNotHoldStopsTheCopy(t *testing.T) {
	reasons := []string{"other-folders", "restored"}
	for _, i := range some((len(steps(t)) + 4) / 5 * len(reasons)) {
		reason, n := reasons[i%len(reasons)], 5*(i/len(reasons))
		t.Run(fmt.Sprintf("%s at step %d", reason, n+1), func(t *testing.T) {
			t.Parallel()
			s := scenes(t)
			h := s.home
			h.Put("More/9.flac", "a song of another folder")
			unknown := 0 // the sessions that this bridge has no id of, which the library ends
			if reason == "restored" {
				died := h.DiesAt(n + 1)
				s.begins()
				cloudcopy.Within(t, died, "the end of the bridge")
				h.On(nil)
				h.Stop()
				if disk(t, h).Session == "" {
					unknown = len(s.sessions())
				}
				h.Restored()
				h.Job.Ready(h.Here())
				if h.Copy().State == cloudcopy.CopyNone { // the press was not on the disk
					if err := h.Job.StartCopy(t.Context(), cloudcopy.Console(), h.Here(), h.Status().ID); !errors.Is(err, cloudcopy.ErrNoPlan) {
						t.Errorf("a plan from before the restore is answered %v", err)
					}
					return
				}
			} else {
				left := n + 1
				h.On(func(string) {
					if left--; left == 0 {
						s.turn("Music", "More")
					}
				})
				s.begins()
			}
			st := h.Comes(cloudcopy.CopyStopped, cloudcopy.CopyFinished)
			if st.State == cloudcopy.CopyFinished { // the last file was open already: no other is read after that (turn)
				s.ends(nil)
				return
			}
			h.Stops(reason)
			h.Leaves()
			s.judged(h.Copy())
			if left := s.sessions(); len(left) != unknown || unknown > 1 {
				t.Errorf("%d sessions are left at the library, of which this bridge knew no id of %d", len(left), unknown)
			}
			if err := h.Resume(t.Context()); !errors.Is(err, cloudcopy.ErrNotPaused) {
				t.Errorf("a resume is answered %v", err)
			}
			if err := h.Job.StartCopy(t.Context(), cloudcopy.Console(), h.Here(), st.PlanID); !errors.Is(err, cloudcopy.ErrNoPlan) {
				t.Errorf("the same copy is answered %v", err)
			}
			if err := h.Job.MayPlan(cloudcopy.Console()); err != nil {
				t.Errorf("a new plan is answered %v", err)
			}
		})
	}
}

// TestALibraryThatRefusesTheTokenEndsTheCopy, with the sign-in, whatever it is asked: the
// copy says so until the next sign-in, the database goes, and the library is asked no more.
func TestALibraryThatRefusesTheTokenEndsTheCopy(t *testing.T) {
	for _, what := range copyAsks {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			s := pair2(t)
			h := s.home
			h.Script.Answer("revoke")
			s.answers(what, refusal(http.StatusUnauthorized, "unauthorized"))
			h.Begin()
			st := h.Stops("over")
			if st.StartedAt == nil || st.Left.Count != 2 {
				t.Errorf("the copy is %s", brief(st))
			}
			h.Rests()
			h.Is(cloudcopy.StateSignedOut, "over")
			comes(t, "the end of the database", func() bool { return len(places(t, h)) == 0 })
			if was := s.was(); was[len(was)-1] != what || slices.Contains(was[:len(was)-1], what) && what != "chunk" {
				t.Errorf("the library was asked %q", was)
			}
			if _, err := h.Job.CopyFiles(t.Context(), cloudcopy.Console(), st.PlanID, cloudcopy.OutcomeCopied, ""); !errors.Is(err, cloudcopy.ErrNoCopy) {
				t.Errorf("its files are answered %v", err)
			}
			if err := h.Resume(t.Context()); !errors.Is(err, cloudcopy.ErrNotPaused) {
				t.Errorf("a resume is answered %v", err)
			}
		})
	}
}

// TestWhatAPressOnACopyIsRefusedFor, each by an error of its own, and nothing is begun by
// it, asked or changed.
func TestWhatAPressOnACopyIsRefusedFor(t *testing.T) {
	s := pair2(t)
	h := s.home
	id := h.Status().ID
	start := func(id string) error { return h.Job.StartCopy(t.Context(), cloudcopy.Console(), h.Here(), id) }
	resume := func() error { return h.Resume(t.Context()) }
	want := func(what string, got, want error) {
		t.Helper()
		if !errors.Is(got, want) || want == nil && got != nil {
			t.Errorf("%s is answered %v, want %v", what, got, want)
		}
	}
	none := func() {
		t.Helper()
		if st := h.Copy(); st.State != cloudcopy.CopyNone {
			t.Errorf("the copy is %s", brief(st))
		}
	}
	for _, other := range []string{"", "another", strings.ToLower(id), id + " "} {
		want(fmt.Sprintf("a copy of the plan %q", other), start(other), cloudcopy.ErrNoPlan)
	}
	want("a resume without a copy", resume(), cloudcopy.ErrNoCopy)
	want("a pause without a copy", h.Pause(t.Context()), cloudcopy.ErrNoCopy)
	want("a cancel without a copy", h.Cancel(t.Context()), cloudcopy.ErrNoCopy)
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	want("a copy where the index cannot be read", h.Job.StartCopy(gone, cloudcopy.Console(), h.Here(), id), context.Canceled)
	none()

	h.Resolver.SetRoots([]string{h.At("Music"), h.At("More")})
	want("a copy of a plan of other folders", start(id), cloudcopy.ErrNoPlan)
	h.Resolver.SetRoots([]string{h.At("Music")})

	held := s.holds("capacity")
	h.Plan("Music")
	cloudcopy.Within(t, held.Here, "the question for the room")
	want("a copy while a plan is made", start(id), cloudcopy.ErrPlanning)
	close(held.Go)
	h.Ready()
	want("a copy of the plan before the newest", start(id), cloudcopy.ErrNoPlan)

	s.free.Store(1000)
	h.Plan("Music")
	h.Ready()
	want("a copy of a plan that does not fit", start(h.Status().ID), cloudcopy.ErrNoRoom)
	s.free.Store(-1)
	h.Choose(cloudcopy.Choice{Kind: cloudcopy.ChoicePlaylists, IDs: []string{"p"}, Names: []string{"A list"}, Songs: []string{"A/9.flac"}})
	h.Ready()
	want("a copy of a plan of nothing", start(h.Status().ID), cloudcopy.ErrNothingToCopy)
	none()
	if len(s.creates()) != 0 {
		t.Errorf("the library was asked for the sessions %q", s.creates())
	}

	h.Plan("Music") // of a library that does not say how much room it has
	h.Ready()
	id = h.Status().ID
	s.free.Store(1 << 40)
	held = s.holds("chunk")
	want("a copy", start(id), nil)
	cloudcopy.Within(t, held.Here, "the first chunk")
	want("a second copy", start(id), cloudcopy.ErrCopying)
	want("a resume of a copy that is not paused", resume(), cloudcopy.ErrNotPaused)
	want("a plan while a copy is made", h.Job.MayPlan(cloudcopy.Console()), cloudcopy.ErrCopying)
	want("the same, by its press", h.Job.Plan(cloudcopy.Console(), h.Here(), cloudcopy.Choice{Kind: cloudcopy.ChoiceSources, From: h.Resolver.Snapshot()}), cloudcopy.ErrCopying)
	want("a pause", h.Pause(t.Context()), nil)
	want("a plan while a copy is paused", h.Job.MayPlan(cloudcopy.Console()), cloudcopy.ErrCopying)
	want("a copy while one is paused", start(id), cloudcopy.ErrCopying)
	want("a second pause", h.Pause(t.Context()), nil)
	h.Pauses("", "")
	want("a resume", resume(), nil)
	h.Finishes(s.want)
	want("a resume of a copy at its end", resume(), cloudcopy.ErrNotPaused)
	want("a pause of it", h.Pause(t.Context()), nil)
	want("a cancel of it", h.Cancel(t.Context()), nil)
	h.Finishes(s.want)
	want("a copy of a plan that is copied", start(id), cloudcopy.ErrNothingToCopy)
	want("a plan after a copy", h.Job.MayPlan(cloudcopy.Console()), nil)

	h.Hands.Free(nil)
	signOut(t, h)
	want("a copy without a sign-in", start(id), cloudcopy.ErrNotSignedIn)
	want("a resume without a sign-in", resume(), cloudcopy.ErrNoCopy)
	none()
	if st := h.Copy(); st.Next != "Sign in to 1-bit Cloud first." {
		t.Errorf("without a sign-in the next step is %q", st.Next)
	}
	off := cloudcopy.WithoutLock()
	for what, err := range map[string]error{"copy": off.StartCopy(t.Context(), cloudcopy.Console(), h.Here(), id), "pause": off.PauseCopy(t.Context(), cloudcopy.Console(), cloudcopy.CopyName{}),
		"resume": off.ResumeCopy(t.Context(), cloudcopy.Console(), h.Here(), cloudcopy.CopyName{}), "cancel": off.CancelCopy(t.Context(), cloudcopy.Console(), cloudcopy.CopyName{})} {
		want("without the lock a "+what, err, cloudcopy.ErrUnavailable)
	}
	if st := cloudcopy.Heard(off.CopyStatus(cloudcopy.Console())); st.State != cloudcopy.StateUnavailable || st.Reason == "" || st.Message == "" {
		t.Errorf("without the lock the copy is %s", brief(st))
	}
	if _, err := off.CopyFiles(t.Context(), cloudcopy.Console(), id, cloudcopy.OutcomeCopied, ""); !errors.Is(err, cloudcopy.ErrUnavailable) {
		t.Errorf("without the lock its files are answered %v", err)
	}
	off.Ready(h.Here())
	(*cloudcopy.Job)(nil).Ready(h.Here())
}

// TestWhatAWordOfTheLibraryComesTo in a copy, for a file that is to be sent and for one
// that the plan found there by a receipt. Only the word absent has one sent, and only of
// the first kind.
func TestWhatAWordOfTheLibraryComesTo(t *testing.T) {
	const own = "the library's own words"
	for word, want := range map[string][2]cloudcopy.Outcome{
		upload.StateAbsent:   {cloudcopy.OutcomeCopied, cloudcopy.OutcomeGone},
		upload.StatePresent:  {cloudcopy.OutcomeSameSize, cloudcopy.OutcomeSameSize},
		upload.StateConflict: {cloudcopy.OutcomeOther, cloudcopy.OutcomeOther},
		upload.StateRefused:  {cloudcopy.OutcomeRefused, cloudcopy.OutcomeRefused},
		upload.StateStored:   {cloudcopy.OutcomeOther, cloudcopy.OutcomeOther}, // of these files, which it has not got, with no digest
		"a_new_word":         {cloudcopy.OutcomeUnknown, cloudcopy.OutcomeUnknown},
		"":                   {cloudcopy.OutcomeUnknown, cloudcopy.OutcomeUnknown},
	} {
		t.Run(word, func(t *testing.T) {
			t.Parallel()
			c := newCloud(t)
			c.got("A/there.flac", "a song of the library's")
			h := c.home()
			h.Songs("Music/A/new.flac")
			h.Put("Music/A/there.flac", "a song, and of its size")
			h.Plan("Music")
			h.Holds(cloudcopy.Files{cloudcopy.GroupToSend: {"Music/A/new.flac"}, cloudcopy.GroupThere: {"Music/A/there.flac"}})
			c.was()
			c.changes(func(files []answered) []answered {
				for i := range files {
					files[i] = answered{Path: files[i].Path, State: word, Reason: own}
				}
				return files
			})
			passing(h)
			h.Begin()
			fates := cloudcopy.Fates{}
			for i, name := range []string{"Music/A/new.flac", "Music/A/there.flac"} {
				fates[want[i]] = append(fates[want[i]], name)
			}
			_, files := h.Finishes(fates)
			for name, f := range files {
				if says := f.LibraryReason; f.Reason != "" || (says == own) != (word != upload.StateAbsent || name == "Music/A/there.flac") {
					t.Errorf("%s: this bridge says %q and the library %q", name, f.Reason, says)
				}
			}
			if made := c.creates(); (len(made) == 1) != (word == upload.StateAbsent) || len(made) > 0 && !slices.Equal(made[0], []string{"A/new.flac"}) {
				t.Errorf("the sessions are %q", made)
			}
			checks := len(c.checks())
			if once := word != "a_new_word" && word != ""; once != (checks == 1) || checks > 2 {
				t.Errorf("the library is asked %d times", checks)
			}
		})
	}
}

// TestACopyOfNoPlan, which no release writes, cannot be read, and the start says that it
// cannot use its own file. A new plan can be made in it, whose copy takes that one's place.
func TestACopyOfNoPlan(t *testing.T) {
	s := pair2(t)
	h := s.home
	h.Stop()
	h.CopyOfNoPlan()
	h.Again()
	h.Stopped("own-files", "")
	closed(t, filepath.Join(h.Dir, cloudcopy.PlanFileName))
	if st := h.Copy(); st.State != cloudcopy.CopyNone {
		t.Errorf("the copy is %s", brief(st))
	}
	h.Plan("Music")
	h.Ready()
	h.Begin()
	s.ends(nil)
	h.Stop()
	h.Again()
	h.Finishes(s.want)
}
