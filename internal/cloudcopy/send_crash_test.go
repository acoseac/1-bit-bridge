package cloudcopy_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
)

// mixed is a batch under dir with a file for each way a create and a commit
// can take one, and what becomes of them.
func mixed(a *attic, h *home, dir string) (batch []cloudcopy.BatchFile, want string) {
	h.t.Helper()
	names := []string{dir + "/long.flac", dir + "/even.flac", dir + "/empty.txt", dir + "/no.exe", dir + "/there.flac"}
	for i, size := range []int{2*aChunk + 7, aChunk, 0, 5, 40} {
		h.write(names[i], music(names[i], size))
	}
	a.put(names[4], "another program's")
	return h.batch(names...), "copied copied copied refused other"
}

// dying throws at the n-th step a run takes, of whatever kind.
func dying(n int) func(string) {
	return func(string) {
		if n--; n == 0 {
			panic(died{})
		}
	}
}

// TestTheBridgeCanDieAnywhere ends a run at every step it takes, which are the
// moments before and after each save, before each request and with that after
// the one before it, and between any two readings. The next run goes on from
// what the disk has: with the same outcomes, no byte sent twice, one session
// made in all and none left.
func TestTheBridgeCanDieAnywhere(t *testing.T) {
	a, l, h := pair(t)
	steps := 0
	for n := 1; ; n++ {
		batch, want := mixed(a, h, fmt.Sprintf("%02d", n))
		h.record, h.at = nil, dying(n)
		results, err := h.send(context.Background(), batch)
		if err == nil {
			steps = n - 1
			break
		}
		if err != errDied {
			t.Fatalf("step %d: %v, %+v", n, err, results)
		}
		h.at = func(string) {}
		h.becomes(want, batch)
		if left := a.sessions(); len(left) != 0 {
			t.Fatalf("a bridge that died at step %d left %d sessions: %s", n, len(left), l.requests())
		}
		asked := l.requests()
		if strings.Count(asked, "create") != 1 {
			t.Errorf("a bridge that died at step %d made more than one session: %s", n, asked)
		}
		for chunk, times := range l.sent() {
			if times != 1 {
				t.Errorf("a bridge that died at step %d sent %s %d times: %s", n, chunk, times, asked)
			}
		}
		if got := len(l.sent()); got != 5 {
			t.Errorf("a bridge that died at step %d sent %d chunks, want 5: %s", n, got, asked)
		}
		l.forget()
	}
	if steps < 25 {
		t.Errorf("a run took %d steps, too few to be all of them", steps)
	}
}

// TestASaveThatFailsEndsTheRun: nothing is asked of the library that the disk
// does not know of, at any of the four saves; and the next run finishes.
func TestASaveThatFailsEndsTheRun(t *testing.T) {
	a, l, h := pair(t)
	full := errors.New("the disk is full")
	for n := 1; n <= 4; n++ {
		t.Run(fmt.Sprintf("save %d", n), func(t *testing.T) {
			h.t, l.t, h.record, h.saves = t, t, nil, nil
			batch, want := mixed(a, h, fmt.Sprintf("%02d", n))
			asked, left := "", n
			h.refuses = func(cloudcopy.SessionRecord) error {
				if left--; left == 0 {
					asked = l.requests()
					return full
				}
				return nil
			}
			why, results := h.stops(cloudcopy.KindNotSaved, batch)
			if !errors.Is(why, full) || asked != l.requests() {
				t.Errorf("the run ended with %v; the bridge had asked %q and then asked %q", why, asked, l.requests())
			}
			if n == 4 && outcomes(results) != want {
				t.Errorf("the outcomes are %s, want %s: the commit had been answered", outcomes(results), want)
			}
			if n != len(h.saves)+1 {
				t.Errorf("%d saves went through before the one that failed", len(h.saves))
			}
			h.refuses = nil
			h.becomes(want, batch)
			for chunk, times := range l.sent() {
				if times != 1 {
					t.Errorf("%s was sent %d times: %s", chunk, times, l.requests())
				}
			}
			if left := a.sessions(); len(left) != 0 {
				t.Errorf("%d sessions are left", len(left))
			}
			l.forget()
		})
	}
}

// TestTheRecordSaysWhatTheNextRunNeeds reads the four saves of one run.
func TestTheRecordSaysWhatTheNextRunNeeds(t *testing.T) {
	a, l, h := pair(t)
	batch, want := mixed(a, h, "Album")
	l.on("chunk", pass, pass, pass, meanwhile(func() { should(t, rewrite(h.path("Album/even.flac"), time.Second)) }))
	h.becomes(strings.Replace(want, "copied copied", "copied changed", 1), batch)
	if len(h.saves) != 4 {
		t.Fatalf("%d saves, want 4", len(h.saves))
	}
	for i, s := range h.saves {
		if s.Library != cloudcopy.Named(l.srv.URL) || s.SignIn != "sign-in 1" || len(s.Mark) != 128 || len(s.Files) != len(batch) {
			t.Fatalf("save %d is of %q as %q under a mark of %d digits, with %d files", i+1, s.Library, s.SignIn, len(s.Mark), len(s.Files))
		}
		if (s.Session != "") != (i > 0) || s.Commit != (i > 1) {
			t.Errorf("save %d has the session %q and says %v of a commit", i+1, s.Session, s.Commit)
		}
		for n, f := range s.Files {
			seen := batch[n].Seen
			if f.Name != batch[n].Name || f.Size != seen.Size() || f.Modified != seen.ModTime().UnixNano() ||
				(f.Changed != 0) != changeTimes || len(f.Digest) != 64 {
				t.Errorf("save %d has %+v for %s", i+1, f, batch[n].Name)
			}
			if (f.ID != "") != (i > 0 && f.Name != "Album/no.exe") {
				t.Errorf("save %d has the id %q for %s", i+1, f.ID, f.Name)
			}
		}
		got := make([]string, len(s.Files))
		for n, f := range s.Files {
			got[n] = string(f.Outcome)
		}
		if want := [][]string{
			{"", "", "", "", ""}, {"", "", "", "refused", ""}, {"", "changed", "", "refused", ""},
			{"copied", "changed", "copied", "refused", "other"},
		}[i]; !slices.Equal(got, want) {
			t.Errorf("save %d has the outcomes %q, want %q", i+1, got, want)
		}
		if i > 0 && s.Files[3].Reason == "" {
			t.Errorf("save %d has no reason for the refusal, which no later answer repeats", i+1)
		}
	}
}

// TestARecordOfSomethingElseIsNotActedOn: one of another library, another
// sign-in or other files is no reason to ask anybody anything.
func TestARecordOfSomethingElseIsNotActedOn(t *testing.T) {
	a, l, h := pair(t)
	batch, want := mixed(a, h, "Album")
	h.at = dying(20)
	if _, err := h.send(context.Background(), batch); err != errDied {
		t.Fatal(err)
	}
	h.at = func(string) {}
	l.forget()
	was := *h.record
	for name, change := range map[string]func(*cloudcopy.SessionRecord){
		"another library": func(r *cloudcopy.SessionRecord) { r.Library = "https://library.example" },
		"another sign-in": func(r *cloudcopy.SessionRecord) { r.SignIn = "sign-in 0" },
		"another file":    func(r *cloudcopy.SessionRecord) { r.Files = slices.Clone(r.Files); r.Files[1].Name = "Album/odd.flac" },
		"a file too few":  func(r *cloudcopy.SessionRecord) { r.Files = r.Files[:4] },
	} {
		t.Run(name, func(t *testing.T) {
			h.t, l.t = t, t
			of := was
			change(&of)
			h.record = &of
			_, results := h.stops(cloudcopy.KindOtherRecord, batch)
			if outcomes(results) != "unknown unknown unknown unknown unknown" {
				t.Errorf("the outcomes are %s", outcomes(results))
			}
			l.asks("")
		})
	}
	h.t, l.t, h.record = t, t, &was
	h.becomes(want, batch)
}

// TestWhatIsCopiedIsReadAgainAfterARestart: the record of an earlier run says
// what the file was. Only a reading says what it is, whether the commit was
// under way or every file had its outcome. A file whose name another one has in
// the library needs none.
func TestWhatIsCopiedIsReadAgainAfterARestart(t *testing.T) {
	for name, at := range map[string]func(*home) func(string){
		"during the commit":     func(*home) func(string) { return nth("saved", 3, func() { panic(died{}) }) },
		"after every outcome":   func(*home) func(string) { return nth("saved", 4, func() { panic(died{}) }) },
		"before the first byte": func(*home) func(string) { return nth("saved", 2, func() { panic(died{}) }) },
	} {
		t.Run(name, func(t *testing.T) {
			a, l, h := pair(t)
			for _, name := range []string{"same.flac", "changed.flac", "gone.flac"} {
				h.write(name, music(name, aChunk+1))
			}
			// Something that is not copied keeps the session until its DELETE.
			h.write("damaged.flac", "d")
			h.write("no.exe", "refused")
			h.write("there.flac", "another one is there")
			a.put("there.flac", "another program's")
			if name != "before the first byte" {
				l.on("chunk", pass, pass, pass, pass, pass, pass, spoiled, spoiled)
			}
			h.at = at(h)
			names := []string{"same.flac", "changed.flac", "gone.flac", "damaged.flac", "no.exe", "there.flac"}
			if _, err := h.send(context.Background(), h.batch(names...)); err != errDied {
				t.Fatal(err)
			}
			h.at = func(string) {}
			// The next start sees the files as they are then: another one of
			// the same size, and three that are not there. What the library says
			// of the last two stands.
			h.write("changed.flac", music("another", aChunk+1))
			must(t, firstOf(h.root.Remove("gone.flac"), h.root.Remove("no.exe"), h.root.Remove("there.flac")))
			want := "copied changed unreadable damaged refused other"
			if name == "before the first byte" {
				want = "copied changed unreadable copied refused unreadable"
			}
			h.becomes(want, h.batch(names...))
			if left := a.sessions(); len(left) != 0 {
				t.Errorf("%d sessions are left: %s", len(left), l.requests())
			}
		})
	}
}

// TestARunThatHasOnlyItsEndLeft starts from a record in which every file has its
// outcome. It asks for the DELETE alone, again where that went well before, and
// saves nothing. What the record calls copied is read once more, and nothing else
// is even looked at.
func TestARunThatHasOnlyItsEndLeft(t *testing.T) {
	a, l, h := pair(t)
	batch, _ := mixed(a, h, "Album")
	l.on("chunk", pass, pass, pass, spoiled, spoiled)
	l.on("commit", altered(func(in map[string]any) { files(in)[2]["state"] = "received" }))
	h.at = nth("saved", 4, func() { panic(died{}) })
	if _, err := h.send(t.Context(), batch); err != errDied {
		t.Fatal(err)
	}
	h.at = func(string) {}
	l.forget()
	for _, want := range []int{1, 0} {
		if left := len(a.sessions()); left != want {
			t.Errorf("%d sessions are there, want %d", left, want)
		}
		h.becomes("copied damaged received refused other", batch)
		l.asks("delete")
	}
	if len(h.saves) != 4 {
		t.Errorf("the record was saved %d times, want 4", len(h.saves))
	}
}

// TestTheEndComesBeforeTheReading: a record in which every file has its outcome
// may have a session to give up, and a library out of reach may be asked for that
// for hours. No file is read again for a try that fails.
func TestTheEndComesBeforeTheReading(t *testing.T) {
	a, l, h := pair(t)
	batch, want := mixed(a, h, "Album")
	l.on("chunk", pass, pass, pass, spoiled, spoiled)
	h.at = nth("saved", 4, func() { panic(died{}) })
	if _, err := h.send(t.Context(), batch); err != errDied {
		t.Fatal(err)
	}
	reads := 0
	h.at = func(step string) {
		if step == "pause" {
			reads++
		}
	}
	l.on("delete", swallowed, code(http.StatusConflict, "a_new_word"))
	h.stops(cloudcopy.KindNotReached, batch)
	h.stops(cloudcopy.KindNotUnderstood, batch)
	if reads != 0 {
		t.Errorf("the run stopped %d times to read, before the session was given up", reads)
	}
	h.becomes(strings.Replace(want, "copied copied", "copied damaged", 1), batch)
}

// TestAnOutcomeKeepsItsTime: what the library said is of the moment it said it,
// however long the run then reads or waits, and a run after a restart hands that
// time on. What it finds out itself has a time of its own.
func TestAnOutcomeKeepsItsTime(t *testing.T) {
	a, l, h := pair(t)
	batch, want := mixed(a, h, "Album")
	clock := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	h.now = func() time.Time { return clock }
	hour := func(n int) time.Time { return time.Date(2026, 12, 31, 10+n, 0, 0, 0, time.UTC) }
	is := func(results []cloudcopy.Result, hours ...int) {
		t.Helper()
		for i, n := range hours {
			if !results[i].At.Equal(hour(n)) {
				t.Errorf("%s is %s at %s, want %s", batch[i].Name, results[i].Outcome, results[i].At, hour(n))
			}
		}
	}
	l.on("create", meanwhile(func() { clock = hour(1) }))
	l.on("commit", func(l *leg) { clock = hour(2); pass(l) })
	later := func(step string) {
		if step == "save" && clock.Equal(hour(2)) {
			clock = hour(3) // the run is not over yet, and the answer is an hour old
		}
	}
	h.at = later
	is(h.becomes(want, batch), 2, 2, 2, 1, 2)

	// The disk has every outcome, and a day later the bridge starts again.
	clock = hour(24)
	a.loses("Album/long.flac")
	h.write("Album/even.flac", music("another", aChunk))
	h.t = quietly{t} // it says that long.flac is copied, of a time at which it was
	results, err := h.send(t.Context(), batch)
	h.t = t
	if want := strings.Replace(want, "copied copied", "copied changed", 1); err != nil || outcomes(results) != want {
		t.Fatalf("the run ended with %v and %+v, want %s", err, results, want)
	}
	is(results, 2, 24, 2, 1, 2)
}

// TestARestartWithAFileStillToSettle: a run died between its last save and its caller's own
// word. Its record calls a.flac copied, and the caller has b.flac, which had changed at home,
// judged again (Anew). So the next run has something to settle, and asks for the commit once
// more, of a session that is still there or of one that the first commit had ended. a.flac is
// read at home again all the same, and keeps its time where the library says the same of it as
// then. What else the library says of it now counts; where it says nothing, a.flac stays what
// it was.
func TestARestartWithAFileStillToSettle(t *testing.T) {
	again := func(change func(f map[string]any)) trick {
		return altered(func(in map[string]any) { change(files(in)[0]) })
	}
	gone := func(t *testing.T, a *attic) { // and nobody knows the session any more
		a.ahead.Store(int64(8 * 24 * time.Hour))
		if _, err := a.mgr.Sweep(); err != nil {
			t.Error(err)
		}
	}
	for name, c := range map[string]struct {
		down   func(*testing.T, *attic, *home) // what happens while the bridge is down
		commit trick                           // what becomes of the commit that is asked for again
		keeps  bool                            // a.flac its time
		there  [2]string                       // the outcomes and the requests, with a session that is there
		ended  [2]string                       // and with one that has ended
	}{
		"nothing happened": {keeps: true, there: [2]string{"copied changed", "commit status delete"}, ended: [2]string{"copied changed", "commit"}},
		"it changed at home": {down: func(_ *testing.T, _ *attic, h *home) { h.write("a.flac", music("one more", aChunk+1)) },
			there: [2]string{"changed changed", "commit status delete"}, ended: [2]string{"changed changed", "commit"}},
		"it is gone from the library": {down: func(_ *testing.T, a *attic, _ *home) { a.loses("a.flac") },
			there: [2]string{"copied changed", "commit status a@0 a@1 commit delete"}, ended: [2]string{"unknown changed", "commit status"}},
		"another file is in its place": {down: func(_ *testing.T, a *attic, _ *home) { a.loses("a.flac"); a.put("a.flac", "another program's") },
			there: [2]string{"other changed", "commit status delete"}, ended: [2]string{"other changed", "commit"}},
		"the library has not stored it after all": {commit: again(func(f map[string]any) { f["state"] = "received" }),
			there: [2]string{"received changed", "commit status delete"}, ended: [2]string{"received changed", "commit"}},
		"the library has other bytes": {commit: again(func(f map[string]any) { f["sha256"] = strings.Repeat("0", 64) }),
			there: [2]string{"other changed", "commit status delete"}, ended: [2]string{"other changed", "commit"}},
		"the library knows no such session": {down: func(t *testing.T, a *attic, _ *home) { gone(t, a) }, keeps: true,
			there: [2]string{"copied unknown", "commit"}, ended: [2]string{"copied unknown", "commit"}},
		"nor is the file the same at home": {down: func(t *testing.T, a *attic, h *home) { gone(t, a); h.write("a.flac", music("one more", aChunk+1)) },
			there: [2]string{"changed unknown", "commit"}, ended: [2]string{"changed unknown", "commit"}},
	} {
		for _, ended := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, with a session that has ended: %v", name, ended), func(t *testing.T) {
				a, l, h := pair(t)
				first := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
				clock := first
				h.now = func() time.Time { return clock }
				h.write("a.flac", music("a", aChunk+1))
				h.write("b.flac", music("b", aChunk+1))
				change := meanwhile(func() { should(t, rewrite(h.path("b.flac"), time.Second)) })
				if ended {
					l.on("commit", change)
				} else {
					l.on("chunk", pass, pass, change)
				}
				h.at = nth("saved", 4, func() { panic(died{}) })
				if _, err := h.send(t.Context(), h.batch("a.flac", "b.flac")); err != errDied {
					t.Fatal(err)
				}
				if got := string(h.record.Files[0].Outcome + " " + h.record.Files[1].Outcome); got != "copied changed" {
					t.Fatalf("the record says %s", got)
				}
				l.forget()
				h.at, h.record, h.moved, clock = func(string) {}, cloudcopy.Anew(h.record), 0, first.Add(24*time.Hour)
				if c.down != nil {
					c.down(t, a, h)
				}
				if c.commit != nil {
					l.on("commit", c.commit)
				}
				want := c.there
				if ended {
					want = c.ended
				}
				results := h.becomes(want[0], h.batch("a.flac", "b.flac"))
				l.asks(want[1])
				if at := map[bool]time.Time{true: first, false: clock}[c.keeps]; !results[0].At.Equal(at) {
					t.Errorf("a.flac is %s at %v, want %v", results[0].Outcome, results[0].At, at)
				}
				if h.moved != 0 && name == "nothing happened" && !ended {
					t.Errorf("what was known already is called a step forward, %d times", h.moved)
				}
				if left := a.sessions(); len(left) != 0 {
					t.Errorf("%d sessions are left", len(left))
				}
			})
		}
	}
}

// TestARestartWithAFileThatWasReceived, beside one that is still to settle: what the library says
// of it now counts, as with one that was copied. It is copied where it is stored by now, and of
// that time; received still, and since the first time; or whatever became of it there.
func TestARestartWithAFileThatWasReceived(t *testing.T) {
	says := func(state string) trick {
		return altered(func(in map[string]any) { files(in)[0]["state"] = state })
	}
	for _, c := range []struct {
		now, want string
		keeps     bool // its time
	}{{"stored", "copied changed", false}, {"received", "received changed", true}, {"exists", "other changed", false}} {
		t.Run(c.now, func(t *testing.T) {
			_, l, h := pair(t)
			first := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
			clock := first
			h.now = func() time.Time { return clock }
			h.write("a.flac", "a")
			h.write("b.flac", "b")
			l.on("chunk", pass, meanwhile(func() { h.write("b.flac", "another") }))
			l.on("commit", says("received"), says(c.now))
			h.at = nth("saved", 4, func() { panic(died{}) })
			if _, err := h.send(t.Context(), h.batch("a.flac", "b.flac")); err != errDied {
				t.Fatal(err)
			}
			if got := string(h.record.Files[0].Outcome + " " + h.record.Files[1].Outcome); got != "received changed" {
				t.Fatalf("the record says %s", got)
			}
			h.at, h.record, clock = func(string) {}, cloudcopy.Anew(h.record), first.Add(24*time.Hour)
			results := h.becomes(c.want, h.batch("a.flac", "b.flac"))
			if at := map[bool]time.Time{true: first, false: clock}[c.keeps]; !results[0].At.Equal(at) {
				t.Errorf("a.flac is %s at %v, want %v", results[0].Outcome, results[0].At, at)
			}
		})
	}
}

// brokenOff is a library and a home whose bridge died between the last save of a run and its
// caller's own word, a day ago. The record calls each file copied but the last one, which had
// changed at home while it was sent, and is judged again (Anew).
func brokenOff(t *testing.T, names ...string) (*attic, *line, *home) {
	t.Helper()
	a, l, h := pair(t)
	clock := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	h.now = func() time.Time { return clock }
	for _, name := range names {
		h.write(name, music(name, aChunk+1))
	}
	last := len(names) - 1
	l.on("chunk", slices.Repeat([]trick{pass}, 2*last)...)
	l.on("chunk", meanwhile(func() { should(t, rewrite(h.path(names[last]), time.Second)) }))
	h.at = nth("saved", 4, func() { panic(died{}) })
	if _, err := h.send(t.Context(), h.batch(names...)); err != errDied {
		t.Fatal(err)
	}
	for i, f := range h.record.Files {
		if copied := f.Outcome == cloudcopy.OutcomeCopied; copied != (i < last) || !copied && f.Outcome != cloudcopy.OutcomeChanged {
			t.Fatalf("the record says %q of %s", f.Outcome, f.Name)
		}
	}
	l.forget()
	h.at, h.record, h.moved, clock = func(string) {}, cloudcopy.Anew(h.record), 0, clock.Add(24*time.Hour)
	return a, l, h
}

// refusing has the library fail the file of that name whenever it is about to place it.
func (a *attic) refusing(name string) {
	looks := func(paths []string) error {
		if len(paths) == 1 && filepath.Base(paths[0]) == name {
			return errors.New("away")
		}
		return nil
	}
	a.looks.Store(&looks)
}

// TestAFileThatTheLibraryLostAndHasAgain is a step forward, also where the record of an earlier
// run calls it copied. The first commit after the restart fails two such files, and the next one
// brings in one of them. So a third one follows, which brings in the other. Both are copied as of
// this run.
func TestAFileThatTheLibraryLostAndHasAgain(t *testing.T) {
	a, l, h := brokenOff(t, "a.flac", "b.flac", "c.flac")
	a.loses("a.flac")
	a.loses("b.flac")
	l.on("commit", pass, before(func() { a.refusing("b.flac") }), before(func() { a.looks.Store(nil) }))
	results := h.becomes("copied copied changed", h.batch("a.flac", "b.flac", "c.flac"))
	l.asks("commit status a@0 a@1 b@0 b@1 commit status commit delete")
	for _, r := range results {
		if !r.At.Equal(h.now()) {
			t.Errorf("a file is %s at %v, want %v", r.Outcome, r.At, h.now())
		}
	}
	if h.moved != 4+2 {
		t.Errorf("the caller was told %d times that something moved, want once a chunk and once a file", h.moved)
	}
}

// TestALibraryThatLosesAndStoresByTurns keeps no run going: a file that it has again is a step
// forward the first time alone, whichever run had brought it in before. One that it has had all
// along is none. Two commits after the last step the run is over, and the other file, which the
// library never takes, is failed.
func TestALibraryThatLosesAndStoresByTurns(t *testing.T) {
	for name, c := range map[string]struct {
		before bool  // an earlier run had brought a.flac in, and its record says so
		loses  []int // the commits before which the library loses it
		asks   string
		steps  []int // at each commit, and at the end: what the caller was told of beside the chunks
	}{
		"a file of an earlier run": {true, []int{1, 3},
			"commit status a@0 a@1 b@1 commit status commit status a@0 a@1 commit status delete", []int{0, 0, 1, 1, 1}},
		"a file of this run alone": {false, []int{1, 3},
			"create a@0 a@1 b@0 b@1 commit status a@0 a@1 commit status commit status a@0 a@1 commit status delete", []int{0, 0, 1, 1, 1}},
		"a file that it has had all along": {true, nil, "commit status b@1 commit status delete", []int{0, 0, 0}},
	} {
		t.Run(name, func(t *testing.T) {
			a, l, h := (*attic)(nil), (*line)(nil), (*home)(nil)
			if c.before {
				a, l, h = brokenOff(t, "a.flac", "b.flac")
			} else {
				a, l, h = pair(t)
				h.write("a.flac", music("a.flac", aChunk+1))
			}
			h.write("b.flac", music("b.flac", aChunk+1)) // as the record has it, too
			a.refusing("b.flac")
			var steps []int
			told := func() { steps = append(steps, h.moved-strings.Count(l.requests(), "@")) }
			for n := 1; n < len(c.steps); n++ {
				l.on("commit", before(func() {
					told()
					switch {
					case !slices.Contains(c.loses, n):
					case a.holds("a.flac") != "":
						a.loses("a.flac")
					default: // it has not placed it yet
						should(t, os.Remove(a.parts()["a.flac"]))
					}
				}))
			}
			l.on("commit", func(l *leg) {
				t.Error("one commit too many")
				code(http.StatusConflict, "a_new_word")(l) // which ends the run
			})
			h.becomes("copied failed", h.batch("a.flac", "b.flac"))
			told()
			l.asks(c.asks)
			if !slices.Equal(steps, c.steps) {
				t.Errorf("beside the chunks the caller was told %v times that something moved, want %v", steps, c.steps)
			}
		})
	}
}

// quietly is a test that a helper's complaint about one thing does not fail.
type quietly struct{ testing.TB }

func (q quietly) Errorf(format string, args ...any) { q.Logf(format, args...) }

// TestARecordWithoutADigestProvesNothing: the digest is what ties the library's
// word to a file at home. Where the caller's disk has lost it, the file is not
// called copied, on the record's word as little as on an answer that names no
// digest either.
func TestARecordWithoutADigestProvesNothing(t *testing.T) {
	for name, save := range map[string]int{"before the create": 1, "during the commit": 3, "after every outcome": 4} {
		t.Run(name, func(t *testing.T) {
			_, l, h := pair(t)
			h.write("a.flac", "a")
			h.at = nth("saved", save, func() { panic(died{}) })
			if _, err := h.send(t.Context(), h.batch("a.flac")); err != errDied {
				t.Fatal(err)
			}
			h.at = func(string) {}
			h.record.Files[0].Digest = ""
			l.on("commit", bare)
			h.becomes("changed", h.batch("a.flac"))
		})
	}
}

// TestAFileThatChangedWhileTheBridgeWasDown: the next start finds another file
// at home, before there was a session or once every byte was sent. The library
// does not get the old one, nor the new one on the old one's record.
func TestAFileThatChangedWhileTheBridgeWasDown(t *testing.T) {
	for _, c := range []struct {
		name, step string
		n          int
		asks       string
	}{
		{"before the create", "saved", 1, "list"},
		{"before the commit", "save", 3, "status delete"},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, l, h := pair(t)
			h.write("a.flac", music("a", aChunk+1))
			h.at = nth(c.step, c.n, func() { panic(died{}) })
			if _, err := h.send(t.Context(), h.batch("a.flac")); err != errDied {
				t.Fatal(err)
			}
			h.at = func(string) {}
			l.forget()
			h.write("a.flac", music("another", aChunk+1))
			h.becomes("changed", h.batch("a.flac"))
			l.asks(c.asks)
			if there := a.holds("a.flac"); there != "" {
				t.Errorf("the library has a file of %d bytes", len(there))
			}
		})
	}
}

// TestAStopWhileItReadsAgain: that reading can be stopped as any other, nothing
// is called copied for it, and the next run begins it anew.
func TestAStopWhileItReadsAgain(t *testing.T) {
	for name, save := range map[string]int{"during the commit": 3, "after every outcome": 4} {
		t.Run(name, func(t *testing.T) {
			_, _, h := pair(t)
			h.write("a.flac", "a")
			batch := h.batch("a.flac")
			h.at = nth("saved", save, func() { panic(died{}) })
			if _, err := h.send(t.Context(), batch); err != errDied {
				t.Fatal(err)
			}
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			h.at = nth("pause", 1, stop)
			if results, err := h.send(ctx, batch); err != context.Canceled || outcomes(results) != "unknown" {
				t.Errorf("the stopped run ended with %v and %+v", err, results)
			}
			h.at = func(string) {}
			h.becomes("copied", batch)
		})
	}
}

// TestTheLastLookComesAfterTheLastReading: a restarted run reads one file after
// the other, for hours where somebody is listening. What was found of the first
// is old by then, so a file that changes meanwhile is not called copied, whether
// the run comes to its end or is stopped there. Of one that it has not come to
// yet it says nothing.
func TestTheLastLookComesAfterTheLastReading(t *testing.T) {
	for name, save := range map[string]int{"during the commit": 3, "after every outcome": 4} {
		for _, stopped := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, stopped %v", name, stopped), func(t *testing.T) {
				_, _, h := pair(t)
				for _, name := range []string{"a.flac", "b.flac", "c.flac"} {
					h.write(name, name)
				}
				h.at = nth("saved", save, func() { panic(died{}) })
				batch := h.batch("a.flac", "b.flac", "c.flac")
				if _, err := h.send(t.Context(), batch); err != errDied {
					t.Fatal(err)
				}
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				h.at = nth("pause", 2, func() { // b's reading; a's is over
					h.write("a.flac", "another")
					if stopped {
						stop()
					}
				})
				want := "changed copied copied"
				if stopped {
					want = "changed unknown unknown"
				}
				if results, err := h.send(ctx, batch); err != ctx.Err() || outcomes(results) != want {
					t.Errorf("the run ended with %v and %+v, want %s", err, results, want)
				}
			})
		}
	}
}

// TestManyThingsGoWrongAtOnce breaks requests and ends the bridge at random,
// again and again, until a run is done, and in every other turn the files at home
// change meanwhile. Whatever came together: a file that is called copied is
// (home.holds), and what is left in the library holds no byte of anybody's.
func TestManyThingsGoWrongAtOnce(t *testing.T) {
	a, l, h := pair(t)
	turns := 60
	if testing.Short() {
		turns = 10
	}
	copied, changed := 0, 0
	for turn := range turns {
		by, restless := rand.New(rand.NewPCG(uint64(turn), 2023)), turn%2 == 1
		batch, _ := mixed(a, h, fmt.Sprintf("%02d", turn))
		names := make([]string, len(batch))
		for i, f := range batch {
			names[i] = f.Name
		}
		// change picks one of the files and what is to happen to it. Nothing more
		// does once its name leads to something else: whoever opens a pipe waits.
		change := func() func() {
			c, at := homeChanges[by.IntN(len(homeChanges))], h.path(names[by.IntN(len(names))])
			if c.replaces && runtime.GOOS == "windows" {
				c = homeChanges[0]
			}
			return func() {
				if now, err := os.Lstat(at); err == nil && now.Mode().IsRegular() {
					should(t, c.do(at))
				}
			}
		}
		tricks := []trick{
			pass, pass, pass, pass, swallowed, unanswered, halved, twice, spoiled,
			code(http.StatusServiceUnavailable, "space_unknown"), said(http.StatusBadGateway, "<html>"),
		}
		for _, what := range []string{"create", "list", "status", "chunk", "chunk", "commit", "delete"} {
			for range by.IntN(4) {
				do := tricks[by.IntN(len(tricks))]
				if what != "chunk" && what != "create" && len(tricks) > 8 {
					do = tricks[by.IntN(8)] // no body to spoil
				}
				if restless && what != "delete" && by.IntN(6) == 0 { // a DELETE comes after the last look
					do = meanwhile(change())
				}
				l.on(what, do)
			}
		}
		h.record = nil
		runs, err := 0, error(nil)
		var results []cloudcopy.Result
		for ; runs < 60; runs++ {
			die := func(string) {}
			if by.IntN(2) == 0 {
				die = dying(1 + by.IntN(40))
			}
			h.at = func(step string) {
				if restless && step == "pause" && by.IntN(4) == 0 {
					change()()
				}
				die(step)
			}
			if results, err = h.send(context.Background(), batch); err == nil {
				break
			}
			if err == errDied {
				batch = h.batch(names...) // the next start sees them as they are then
			}
		}
		if err != nil {
			t.Fatalf("turn %d is not done after %d runs: %v, %+v; %s", turn, runs, err, results, l.requests())
		}
		for i, r := range results {
			allowed := []cloudcopy.Outcome{cloudcopy.OutcomeCopied, cloudcopy.OutcomeUnknown, cloudcopy.OutcomeFailed, cloudcopy.OutcomeDamaged}
			switch i {
			case 3:
				allowed = []cloudcopy.Outcome{cloudcopy.OutcomeRefused}
			case 4:
				allowed[0] = cloudcopy.OutcomeOther
			}
			if restless {
				allowed = append(allowed, cloudcopy.OutcomeChanged, cloudcopy.OutcomeUnreadable)
			}
			if !slices.Contains(allowed, r.Outcome) {
				t.Errorf("turn %d: %s is %+v; %s", turn, batch[i].Name, r, l.requests())
			}
			switch r.Outcome {
			case cloudcopy.OutcomeCopied:
				copied++
			case cloudcopy.OutcomeChanged, cloudcopy.OutcomeUnreadable:
				changed++
			}
		}
		for _, s := range a.sessions() {
			for _, f := range s.Files {
				if f.Offset != 0 {
					t.Errorf("turn %d left %d bytes of %s in the library; %s", turn, f.Offset, f.Path, l.requests())
				}
			}
		}
		l.forget()
		l.mu.Lock()
		clear(l.plan)
		l.mu.Unlock()
	}
	t.Logf("%d files were copied and %d changed in %d turns", copied, changed, turns)
	if copied < turns || changed < turns/10 {
		t.Error("too few to show anything")
	}
}
