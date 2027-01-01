package cloudcopy_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
	"github.com/acoseac/1-bit-bridge/internal/upload"
)

// TestAnAnswerThatDoesNotCome loses each kind of request once, or its answer.
// The bridge asks what the library has and goes on from there: no byte that
// arrived is sent again, and a session that was made is taken up.
func TestAnAnswerThatDoesNotCome(t *testing.T) {
	arrived := map[string]string{
		"create": "create list a@0 a@1 commit delete",
		"chunk":  "create a@0 status a@1 commit delete",
		"commit": "create a@0 a@1 commit commit delete",
		"delete": "create a@0 a@1 commit delete delete",
	}
	for name, lost := range map[string]struct {
		by   trick
		asks map[string]string // everything the bridge asks, by the request that is lost
	}{
		"the answer is lost":      {unanswered, arrived},
		"half the answer is lost": {halved, arrived},
		"the request is lost": {swallowed, map[string]string{
			"create": "create list create a@0 a@1 commit delete",
			"chunk":  "create a@0 status a@0 a@1 commit delete",
			"commit": arrived["commit"],
			"delete": arrived["delete"],
		}},
		"the request comes twice": {twice, map[string]string{
			"create": "create a@0 a@1 commit delete",
			"chunk":  "create a@0 status a@1 commit delete",
			"commit": "create a@0 a@1 commit delete",
			"delete": "create a@0 a@1 commit delete",
		}},
	} {
		for what, want := range lost.asks {
			for _, http2 := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s, %s, HTTP/2 %v", what, name, http2), func(t *testing.T) {
					_, l, h := pairOver(t, http2)
					h.write("a.flac", music("a", aChunk+1))
					h.write("b.flac", "b")
					batch := h.batch("a.flac", "b.flac")
					// b is never sent, so its session does not end with the
					// commit, and there is a DELETE to lose.
					h.at = nth("save", 1, func() { h.write("b.flac", "another") })
					l.on(what, lost.by)
					results, err := h.send(t.Context(), batch)
					if what == "delete" && err != nil {
						if outcomes(results) != "copied changed" {
							t.Errorf("before the DELETE the outcomes are %s", outcomes(results))
						}
						results, err = h.send(t.Context(), batch)
					}
					if err != nil || outcomes(results) != "copied changed" {
						t.Errorf("the run ended with %v and %+v", err, results)
					}
					l.asks(want)
				})
			}
		}
	}
}

// TestAChunkThatArrivedWithoutItsAnswer is a step forward all the same, and one: the library
// says that it has the bytes. One that did not arrive is none, and neither is what the library
// had before the run.
func TestAChunkThatArrivedWithoutItsAnswer(t *testing.T) {
	for name, c := range map[string]struct {
		chunk trick
		dies  bool // the bridge, before it hears how much of the file the library has
		moved int
	}{
		"it has its answer":                    {pass, false, 3}, // two chunks, and the commit
		"it arrived":                           {unanswered, false, 3},
		"it arrived twice":                     {twice, false, 3}, // the second answer is that the offset is another
		"it did not arrive":                    {swallowed, false, 3},
		"it arrived, and then the bridge died": {unanswered, true, 2},
	} {
		t.Run(name, func(t *testing.T) {
			_, l, h := pair(t)
			h.write("a.flac", music("a", aChunk+1))
			batch := h.batch("a.flac")
			l.on("chunk", c.chunk)
			if c.dies {
				h.at = nth("ask", 4, func() { panic(died{}) }) // the run's start, the create, the chunk
				if _, err := h.send(t.Context(), batch); err != errDied {
					t.Fatal(err)
				}
				h.at = func(string) {}
				l.asks("create a@0")
			}
			h.becomes("copied", batch)
			if h.moved != c.moved {
				t.Errorf("the caller was told %d times that something moved, want %d; the bridge asked %s", h.moved, c.moved, l.requests())
			}
		})
	}
}

// TestACreateThatNeverArrives: the run tries three times and then leaves the
// rest to its caller, whose next run looks first whether one came through.
func TestACreateThatNeverArrives(t *testing.T) {
	_, l, h := pair(t)
	h.write("a.flac", "a")
	batch := h.batch("a.flac")
	l.on("create", swallowed, swallowed, swallowed)
	h.stops(cloudcopy.KindNotReached, batch)
	l.asks("create list create list create")
	h.becomes("copied", batch)
	l.asks("list create a@0 commit")
}

// TestACreateThatEndsAfterTheListing: the first create lies on its way until the
// library has said that there is no such session. The second one's session is
// the one that is used. The late one takes no chunk, is not touched, and goes
// after a day.
func TestACreateThatEndsAfterTheListing(t *testing.T) {
	a, l, h := pair(t)
	h.write("a.flac", music("a", aChunk+1))
	late := make(chan *leg, 1)
	l.on("create", func(l *leg) { l.whole(); late <- l; broken() })
	l.on("list", meanwhile(func() { (<-late).ask() }))
	h.becomes("copied", h.batch("a.flac"))
	l.asks("create list create a@0 a@1 commit")
	left := a.sessions()
	if len(left) != 1 || left[0].Files[0].Fingerprint != h.saves[0].Mark || left[0].Files[0].Offset != 0 {
		t.Fatalf("%d sessions are left, want the late one alone and empty", len(left))
	}
	if h.saves[0].Mark == h.saves[1].Mark {
		t.Error("two creates went under one mark")
	}
	a.ahead.Store(int64(25 * time.Hour))
	if n, err := a.mgr.Sweep(); n != 1 || err != nil {
		t.Errorf("the library removed %d sessions a day later: %v", n, err)
	}
}

// TestAListThatBreaksOff: what came of it says nothing of what was to follow, so
// no new session is made for it, and none is taken up.
func TestAListThatBreaksOff(t *testing.T) {
	const other, last = `[{"id":"other","files":[]}`, `,{"id":"last","files":[]}]`
	for name, until := range map[string]func(ours string) int{
		"before its first byte":        func(string) int { return 0 },
		"before this bridge's session": func(string) int { return len(other) },
		"after this bridge's session":  func(ours string) int { return len(other + "," + ours) },
	} {
		t.Run(name, func(t *testing.T) {
			_, l, h := pair(t)
			h.write("a.flac", "a")
			batch := h.batch("a.flac")
			l.reach("list")
			l.on("list", func(l *leg) {
				got := l.ask()
				ours := strings.Trim(string(got.body), "[]\n")
				got.body = []byte(other + "," + ours + last)
				l.give(got, until(ours))
				broken()
			})
			h.stops(cloudcopy.KindNotReached, batch)
			l.asks("create list")
			h.becomes("copied", batch)
			l.asks("list a@0 commit")
		})
	}
}

// TestTwoSendersWithOneToken: a copy of this bridge's data directory sends the
// same file with the same token. Each lists the sessions while the other's is
// open, beside one that has no mark at all, and each uses its own alone.
func TestTwoSendersWithOneToken(t *testing.T) {
	a, l, one := pair(t)
	two := newHome(t, l)
	const size = 2*aChunk + 1
	unmarked, err := a.mgr.Receiver(a.owner).Create([]upload.FileDecl{{Path: "a.flac", Size: size}})
	must(t, err)
	one.write("a.flac", music("a", size))
	two.write("a.flac", music("a", size))
	first, second := one.batch("a.flac"), two.batch("a.flac")

	// The first dies after its first chunk, and its session stays open.
	l.on("create", unanswered)
	one.at = nth("pause", 3, func() { panic(died{}) })
	if _, err := one.send(t.Context(), first); err != errDied {
		t.Fatal(err)
	}
	l.asks("create list a@0")
	// The second one's first create never arrives, so all that is listed is
	// somebody else's. Of the next one only the answer is lost.
	l.on("create", swallowed, unanswered)
	two.becomes("copied", second)
	l.asks("create list create list a@0 a@1 a@2 commit")
	// By now the library has the file from the second one, of which this one's
	// commit says no more than that something is there.
	one.at = func(string) {}
	one.becomes("other", first)
	l.asks("status a@1 a@2 commit")
	if left := a.sessions(); len(left) != 1 || left[0].ID != unmarked.ID {
		t.Errorf("%d sessions are left, want the one without a mark", len(left))
	}
}

// spelled is waits as a line, for a comparison.
func spelled(waits []time.Duration) string {
	out := make([]string, len(waits))
	for i, w := range waits {
		out[i] = w.String()
	}
	return strings.Join(out, " ")
}

// TestACommitIsAskedForUntilItAnswers: a commit goes on without its sender, so
// whatever comes in the place of its answer, the same one is asked for again,
// after waits that grow, and nothing is sent anew.
func TestACommitIsAskedForUntilItAnswers(t *testing.T) {
	for name, c := range map[string]struct {
		instead []trick
		waits   string
	}{
		"nothing": {[]trick{swallowed, unanswered, halved}, "5s 7.5s 11.25s"},
		"the library's word to come again": {[]trick{
			code(409, "commit_in_flight"), code(503, "commit_unfinished"), code(503, "shutting_down"),
			code(503, "shutting_down", "Retry-After", "60"), code(409, "commit_in_flight", "Retry-After", "86400"),
		}, "5s 7.5s 11.25s 1m0s 5m0s"},
		"somebody else's answer": {[]trick{
			said(502, "<html>"), said(404, "<html>"), said(401, "<html>"), said(401, `{"error":"login_required"}`),
		}, "5s 7.5s 11.25s 16.875s"},
		"nothing, for a long time": {slices.Repeat([]trick{swallowed}, 13),
			"5s 7.5s 11.25s 16.875s 25.3125s 37.96875s 56.953125s 1m25.4296875s 2m8.14453125s 3m12.216796875s 4m48.325195312s 5m0s 5m0s"},
	} {
		t.Run(name, func(t *testing.T) {
			_, l, h := pair(t)
			h.write("a.flac", "a")
			l.on("commit", c.instead...)
			h.becomes("copied", h.batch("a.flac"))
			l.asks("create a@0" + strings.Repeat(" commit", len(c.instead)+1))
			if got := spelled(h.waits); got != c.waits {
				t.Errorf("the waits were\n  %s\nwant\n  %s", got, c.waits)
			}
			if len(h.saves) != 4 {
				t.Errorf("the record was saved %d times, want 4", len(h.saves))
			}
		})
	}
}

// TestACommitThatTakesLong holds the library in the middle of its commit, whose
// sender goes away or gives up waiting. The library says that it is still at
// it, and in the end what became of the files.
func TestACommitThatTakesLong(t *testing.T) {
	for name, tooLong := range map[string]bool{"and its answer is lost": false, "longer than the bridge waits": true} {
		t.Run(name, func(t *testing.T) {
			a, l, h := pair(t)
			h.write("a.flac", music("a", aChunk+1))
			held, goOn, ended := make(chan struct{}), make(chan struct{}), make(chan struct{})
			hold := func([]string) error { held <- struct{}{}; <-goOn; return nil }
			release := sync.OnceFunc(func() { close(goOn) })
			t.Cleanup(release)
			l.on("commit", func(l *leg) {
				l.whole()
				a.looks.Store(&hold)
				go func() { defer close(ended); l.ask() }()
				select {
				case <-held:
				case <-ended:
					t.Error("the library committed without a look at its folder")
				}
				a.looks.Store(nil)
				if tooLong {
					l.tooLong()
				}
				broken()
			})
			h.at = nth("sleep", 3, func() { release(); <-ended })
			h.becomes("copied", h.batch("a.flac"))
			l.asks("create a@0 a@1 commit commit commit commit")
			if got := spelled(h.waits); got != "5s 7.5s 11.25s" {
				t.Errorf("the waits were %s", got)
			}
		})
	}
}

// TestASessionThatIsNoLongerThere: a 404 for a session can mean that it ended
// with an answer nobody heard, which its commit knows for seven days. Only
// where that is 404 too is it gone, and then nobody can say what became of the
// files.
func TestASessionThatIsNoLongerThere(t *testing.T) {
	for name, c := range map[string]struct {
		dies string // where the first run ends
		nth  int
		then func(*attic)
		want string
		asks string
	}{
		"it ended": {"sleep", 1, func(*attic) {}, "copied copied", "commit"},
		"it ended more than seven days ago": {"sleep", 1, func(a *attic) {
			a.ahead.Store(int64(7*24*time.Hour + time.Minute))
		}, "unknown unknown", "commit"},
		"the library removed it": {"saved", 2, func(a *attic) {
			a.ahead.Store(int64(25 * time.Hour))
			if n, err := a.mgr.Sweep(); n != 1 || err != nil {
				a.t.Errorf("the library removed %d sessions: %v", n, err)
			}
		}, "unknown unknown", "status commit"},
	} {
		t.Run(name, func(t *testing.T) {
			a, l, h := pair(t)
			h.write("a.flac", music("a", aChunk+1))
			h.write("b.flac", "b")
			batch := h.batch("a.flac", "b.flac")
			if c.dies == "sleep" {
				l.on("commit", unanswered)
			}
			h.at = nth(c.dies, c.nth, func() { panic(died{}) })
			if _, err := h.send(t.Context(), batch); err != errDied {
				t.Fatal(err)
			}
			l.forget()
			h.at = func(string) {}
			c.then(a)
			h.becomes(c.want, batch)
			l.asks(c.asks)
		})
	}
}

// TestASessionThatGoesInTheMiddle: the library gives the session up between two
// chunks, and the rest of the batch is not sent to nobody.
func TestASessionThatGoesInTheMiddle(t *testing.T) {
	for name, c := range map[string]struct {
		loses      bool // the library, what it has of a, before the first commit
		chunks     int  // that still arrive
		want, asks string
	}{
		"while it sends":                       {false, 1, "unknown unknown", "create a@0 a@1 commit"},
		"while it sends what failed once more": {true, 5, "unknown copied", "create a@0 a@1 b@0 b@1 commit status a@0 a@1 commit"},
	} {
		t.Run(name, func(t *testing.T) {
			a, l, h := pair(t)
			h.write("a.flac", music("a", aChunk+1))
			h.write("b.flac", music("b", aChunk+1))
			if c.loses {
				l.on("commit", before(func() { should(t, os.Remove(a.parts()["a.flac"])) }))
			}
			l.on("chunk", slices.Repeat([]trick{pass}, c.chunks)...)
			l.on("chunk", before(func() { should(t, a.mgr.Receiver(a.owner).Abandon(a.sessions()[0].ID)) }))
			h.becomes(c.want, h.batch("a.flac", "b.flac"))
			l.asks(c.asks)
		})
	}
}

// TestACommitThatFailsAFile: what the library failed is tried again, and sent
// again where the library has lost it, until two commits in a row have settled
// nothing. What it has whole is not sent again, and neither is a file with any
// other answer.
func TestACommitThatFailsAFile(t *testing.T) {
	// failing has the library fail a.flac so often as it is about to place it.
	failing := func(times int) func(*testing.T, *attic) {
		return func(_ *testing.T, a *attic) {
			looks := func(paths []string) error {
				if len(paths) == 1 && filepath.Base(paths[0]) == "a.flac" {
					if times--; times >= 0 {
						return errors.New("away")
					}
				}
				return nil
			}
			a.looks.Store(&looks)
		}
	}
	for name, c := range map[string]struct {
		before func(*testing.T, *attic) // the first commit
		want   string
		asks   string
	}{
		"once":                {failing(1), "copied copied", "status commit"},
		"and again":           {failing(2), "copied copied", "status commit status commit"},
		"and once more after": {failing(3), "failed copied", "status commit status commit status delete"},
		"since its staged bytes are others now": {func(t *testing.T, a *attic) {
			should(t, os.WriteFile(a.parts()["a.flac"], []byte(music("x", aChunk+1)), 0o600))
		}, "copied copied", "status a@0 a@1 commit"},
		"since its staged bytes are gone": {func(t *testing.T, a *attic) {
			should(t, os.Remove(a.parts()["a.flac"]))
		}, "copied copied", "status a@0 a@1 commit"},
	} {
		t.Run(name, func(t *testing.T) {
			a, l, h := pair(t)
			h.write("a.flac", music("a", aChunk+1))
			h.write("b.flac", "b")
			l.on("commit", before(func() { c.before(t, a) }))
			results := h.becomes(c.want, h.batch("a.flac", "b.flac"))
			l.asks("create a@0 a@1 b@0 commit " + c.asks)
			if len(h.saves) != 4 {
				t.Errorf("the record was saved %d times, want 4 however many commits there were", len(h.saves))
			}
			if failed := strings.HasPrefix(c.want, "failed"); failed != strings.Contains(results[0].Reason, "not mounted") {
				t.Errorf("the reason is %q", results[0].Reason)
			}
		})
	}
}

// TestTwoCommitsThatSettleNothing end a session, whichever they are.
func TestTwoCommitsThatSettleNothing(t *testing.T) {
	a, l, h := pair(t)
	h.write("a.flac", music("a", aChunk+1))
	looks := func(paths []string) error {
		if len(paths) == 1 && filepath.Base(paths[0]) == "a.flac" {
			return errors.New("away")
		}
		return nil
	}
	a.looks.Store(&looks)
	h.becomes("failed", h.batch("a.flac"))
	l.asks("create a@0 a@1 commit status commit status delete")
}

// TestALibraryThatTakesOneFileACommit fails the others each time, as one does that
// has no more room for files on their way to its storage: every commit has brought
// one in, so the next one follows, with no byte sent again and no file given up. So it
// goes also where every other commit brings none in, since no two in a row do.
func TestALibraryThatTakesOneFileACommit(t *testing.T) {
	for _, rooms := range [][]int32{{1}, {0, 1}} {
		t.Run(fmt.Sprint(rooms), func(t *testing.T) {
			a, l, h := pair(t)
			var names []string
			for i := range 6 {
				names = append(names, fmt.Sprintf("%d.flac", i))
				h.write(names[i], music(names[i], aChunk+1))
			}
			room := atomic.Int32{}
			looks := func(paths []string) error {
				if len(paths) == 1 && strings.HasSuffix(paths[0], ".flac") && room.Add(-1) < 0 {
					return errors.New("away")
				}
				return nil
			}
			a.looks.Store(&looks)
			var commits []trick
			for range names {
				for _, n := range rooms {
					commits = append(commits, before(func() { room.Store(n) }))
				}
			}
			l.on("commit", commits...)
			h.becomes("copied copied copied copied copied copied", h.batch(names...))
			l.asks("create 0@0 0@1 1@0 1@1 2@0 2@1 3@0 3@1 4@0 4@1 5@0 5@1" + strings.Repeat(" commit status", len(commits)-1) + " commit")
			if h.moved != 12+6 {
				t.Errorf("the caller was told %d times that something moved, want once a chunk and once a commit that brought one in", h.moved)
			}
		})
	}
}

// TestAnOffsetAfterAFailedCommit may be less than the one before, since the
// library can have lost what it held. One that cannot be is none then either.
func TestAnOffsetAfterAFailedCommit(t *testing.T) {
	for _, offset := range []int{-1, aChunk + 2} {
		t.Run(fmt.Sprint(offset), func(t *testing.T) {
			a, l, h := pair(t)
			h.write("a.flac", music("a", aChunk+1))
			batch := h.batch("a.flac")
			l.on("commit", before(func() { should(t, os.Remove(a.parts()["a.flac"])) }))
			l.on("status", altered(func(in map[string]any) { files(in)[0]["offset"] = offset }))
			h.stops(cloudcopy.KindNotUnderstood, batch)
			h.becomes("copied", batch)
			l.asks("create a@0 a@1 commit status commit status a@0 a@1 commit")
		})
	}
}

// TestAWordNobodyKnows: a newer library's word for a file is not "copied".
// Whether its session has ended is open too, so it is told to end.
func TestAWordNobodyKnows(t *testing.T) {
	_, l, h := pair(t)
	h.write("a.flac", "a")
	l.on("commit", altered(func(in map[string]any) { files(in)[0]["state"] = "stored-elsewhere" }))
	h.becomes("unknown", h.batch("a.flac"))
	l.asks("create a@0 commit delete")
}

// TestTheLastCommitHasTheLastWord: between two commits of one session somebody
// takes two files away that the first one had stored, and puts another in the place
// of one. That one is not called copied any more, and the other is once it was sent
// again.
func TestTheLastCommitHasTheLastWord(t *testing.T) {
	a, l, h := pair(t)
	h.write("a.flac", "a")
	h.write("b.flac", "b")
	h.write("c.flac", "c")
	failed := false
	looks := func(paths []string) error {
		if len(paths) == 1 && filepath.Base(paths[0]) == "a.flac" && !failed {
			failed = true
			return errors.New("away")
		}
		return nil
	}
	a.looks.Store(&looks)
	l.on("commit", pass, before(func() {
		a.loses("b.flac")
		a.loses("c.flac")
		a.put("c.flac", "another program's")
	}))
	h.becomes("copied copied other", h.batch("a.flac", "b.flac", "c.flac"))
	l.asks("create a@0 b@0 c@0 commit status commit status b@0 commit")
}

// TestAFileThatIsGoneFromAnEndedSession: the commit's answer is lost, and
// before it is asked for again somebody takes a file out of the library. That
// session takes nothing any more, so nobody can say more of that file.
func TestAFileThatIsGoneFromAnEndedSession(t *testing.T) {
	a, l, h := pair(t)
	h.write("a.flac", "a")
	h.write("b.flac", "b")
	l.on("commit", unanswered)
	h.at = nth("sleep", 1, func() { a.loses("a.flac") })
	h.becomes("unknown copied", h.batch("a.flac", "b.flac"))
	l.asks("create a@0 b@0 commit commit status")
}

// TestALibraryThatFillsUp has no room at the create and none in the middle of a
// file. The next run goes on where the library is.
func TestALibraryThatFillsUp(t *testing.T) {
	a, l, h := pair(t)
	h.write("a.flac", music("a", 2*aChunk+1))
	h.write("b.flac", "b")
	batch := h.batch("a.flac", "b.flac")
	a.free.Store(0)
	h.stops(cloudcopy.KindFull, batch)
	a.free.Store(1 << 40)
	l.on("chunk", pass, before(func() { a.free.Store(0) }))
	h.stops(cloudcopy.KindFull, batch)
	a.free.Store(1 << 40)
	h.becomes("copied copied", batch)
	l.asks("create list create a@0 a@1 status a@1 a@2 b@0 commit")
}

// TestALibraryThatFillsUpAfterItsCommit has lost what it held of a file, and
// has no room for it when it is sent again. The next run asks for the commit
// that is under way, as its record says, and goes on from there.
func TestALibraryThatFillsUpAfterItsCommit(t *testing.T) {
	a, l, h := pair(t)
	h.write("a.flac", music("a", aChunk+1))
	batch := h.batch("a.flac")
	l.on("commit", before(func() { should(t, os.Remove(a.parts()["a.flac"])) }))
	l.on("chunk", pass, pass, code(http.StatusInsufficientStorage, "insufficient_storage"))
	h.stops(cloudcopy.KindFull, batch)
	l.asks("create a@0 a@1 commit status a@0")
	h.becomes("copied", batch)
	l.asks("commit status a@0 a@1 commit")
}

// TestARefusalBeforeTheChunkIsRead: a library without room says so while the
// chunk is still on its way. That answer counts, not the line that ends with it.
func TestARefusalBeforeTheChunkIsRead(t *testing.T) {
	for _, http2 := range []bool{true, false} {
		t.Run(fmt.Sprintf("HTTP/2 %v", http2), func(t *testing.T) {
			_, l, h := pairOver(t, http2)
			h.write("a.flac", music("a", 4<<20))
			batch := h.batch("a.flac")
			l.on("create", altered(func(in map[string]any) { in["chunkBytes"] = 4 << 20 }))
			l.on("chunk", func(l *leg) {
				l.give(reply{http.StatusInsufficientStorage, http.Header{versionHeader: {"1"}}, []byte(`{"error":"insufficient_storage"}`)}, -1)
			})
			h.stops(cloudcopy.KindFull, batch)
			l.asks("create a@0")
			h.becomes("copied", batch)
		})
	}
}

// TestAnAnswerThatStops: one byte of each answer comes and then nothing. The
// time a request has counts for its answer to the last byte, so it ends the
// waiting, and the run goes on.
func TestAnAnswerThatStops(t *testing.T) {
	_, l, h := pair(t)
	h.write("a.flac", music("a", aChunk+1))
	for _, what := range []string{"create", "chunk", "commit"} {
		l.on(what, stalled)
	}
	h.becomes("copied", h.batch("a.flac"))
	l.asks("create list a@0 status a@1 commit commit")
}

// TestASlowChunk: one that keeps moving goes through however slowly it does, and
// one whose time is up is sent again from where the library is.
func TestASlowChunk(t *testing.T) {
	const size = 100
	for name, c := range map[string]struct {
		arrives int
		asks    string
	}{"keeps moving": {size, "create a@0 commit"}, "takes too long": {size / 2, "create a@0 status a@0 commit"}} {
		t.Run(name, func(t *testing.T) {
			_, l, h := pair(t)
			h.write("a.flac", music("a", size))
			l.on("chunk", func(l *leg) {
				l.body = make([]byte, c.arrives)
				for i := range l.body {
					_, err := io.ReadFull(l.r.Body, l.body[i:i+1])
					should(t, err)
					time.Sleep(5 * time.Millisecond)
				}
				if c.arrives < size {
					l.tooLong()
				}
				pass(l)
			})
			h.becomes("copied", h.batch("a.flac"))
			l.asks(c.asks)
		})
	}
}

// TestAStopEndsEveryWait: the caller's context ends the run whatever it waits
// for, nothing is asked after that, and the next run finishes.
func TestAStopEndsEveryWait(t *testing.T) {
	for name, c := range map[string]struct {
		plan func(l *line, h *home, stop func())
		then string // the steps the engine still takes
	}{
		// It means to ask how far that chunk came.
		"for an answer": {func(l *line, _ *home, stop func()) {
			l.on("chunk", func(l *leg) { l.whole(); stop(); <-l.r.Context().Done(); broken() })
		}, "ask"},
		"for the next commit": {func(l *line, h *home, stop func()) {
			l.on("commit", swallowed)
			h.at = nth("sleep", 1, stop)
		}, ""},
		"while somebody listens":               {func(_ *line, h *home, stop func()) { h.at = nth("pause", 3, stop) }, ""},
		"while it reads a file for its digest": {func(_ *line, h *home, stop func()) { h.at = nth("pause", 1, stop) }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			_, l, h := pair(t)
			h.write("a.flac", music("a", 1<<20+1)) // a digest in two parts
			batch := h.batch("a.flac")
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			var once sync.Once
			asked, then := "", []string{}
			c.plan(l, h, func() { once.Do(func() { asked = l.requests(); stop() }) })
			at := h.at
			h.at = func(step string) {
				if ctx.Err() != nil {
					then = append(then, step)
				}
				at(step)
			}
			if results, err := h.send(ctx, batch); err != context.Canceled || outcomes(results) != "unknown" {
				t.Fatalf("the run ended with %v and %+v", err, results)
			}
			if got := l.requests(); got != asked {
				t.Errorf("after the stop the bridge asked %s, before it %s", got, asked)
			}
			if got := strings.Join(then, " "); got != c.then {
				t.Errorf("after the stop the run took the steps %q, want %q", got, c.then)
			}
			h.at = func(string) {}
			h.becomes("copied", batch)
		})
	}
}
