package cloudcopy_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
)

// homeChange is something that happens to a file at home while it is copied.
type homeChange struct {
	name string
	want cloudcopy.Outcome
	// before is what becomes of the file where the change is over before the
	// run first opens it: want again where this is empty.
	before cloudcopy.Outcome
	// replaces says that another file takes the name, which Windows can refuse
	// while the old one is read, and links that a link does, which it lets few
	// make.
	replaces, links bool
	do              func(at string) error
}

// changeTimes says whether this system has a time of a file's last change that
// no program can put back.
const changeTimes = runtime.GOOS == "linux" || runtime.GOOS == "darwin"

// homeChanges has a named pipe too where there are any (send_pipe_unix_test.go).
var homeChanges = []homeChange{
	{name: "grown", want: cloudcopy.OutcomeChanged, do: grow},
	{name: "grown and its time put back", want: cloudcopy.OutcomeChanged, do: func(at string) error {
		was, err := os.Stat(at)
		if err != nil {
			return err
		}
		return firstOf(grow(at), os.Chtimes(at, time.Time{}, was.ModTime()))
	}},
	{name: "cut short", want: cloudcopy.OutcomeChanged, do: func(at string) error { return os.Truncate(at, aChunk/2) }},
	{name: "written again", want: cloudcopy.OutcomeChanged, do: func(at string) error { return rewrite(at, time.Second) }},
	{name: "another file of its size and time", want: cloudcopy.OutcomeChanged, replaces: true, do: func(at string) error {
		if err := twin(at, at+".new"); err != nil {
			return err
		}
		return os.Rename(at+".new", at)
	}},
	{name: "a link to its twin", want: cloudcopy.OutcomeChanged, replaces: true, links: true, do: func(at string) error {
		return firstOf(twin(at, at+".twin"), os.Remove(at), os.Symlink(at[strings.LastIndexAny(at, `/\`)+1:]+".twin", at))
	}},
	{name: "a folder", want: cloudcopy.OutcomeChanged, replaces: true, do: func(at string) error {
		return firstOf(os.Remove(at), os.Mkdir(at, 0o755))
	}},
	{name: "gone", want: cloudcopy.OutcomeUnreadable, replaces: true, do: os.Remove},
}

func init() {
	if changeTimes {
		homeChanges = append(homeChanges, homeChange{name: "rewritten and its time put back", want: cloudcopy.OutcomeChanged,
			before: cloudcopy.OutcomeCopied, do: func(at string) error { return rewrite(at, 0) }})
	}
}

func firstOf(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// grow adds a byte to the file.
func grow(at string) error {
	f, err := os.OpenFile(at, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	_, err = f.WriteString("!")
	return firstOf(err, f.Close())
}

// rewrite writes other bytes of the same length into the file, in place, and
// leaves its modification time that much later than it was. It goes on until
// the system's own time of the change, whose clock ticks in milliseconds, is
// another one than before.
func rewrite(at string, later time.Duration) error {
	was, err := os.Stat(at)
	if err != nil {
		return err
	}
	for range 1000 {
		f, err := os.OpenFile(at, os.O_WRONLY, 0)
		if err != nil {
			return err
		}
		_, err = f.WriteString(strings.Repeat("#", int(was.Size())))
		if err := firstOf(err, f.Close(), os.Chtimes(at, time.Time{}, was.ModTime().Add(later))); err != nil {
			return err
		}
		now, err := os.Stat(at)
		if err != nil || !changeTimes || cloudcopy.ChangeTime(now) != cloudcopy.ChangeTime(was) {
			return err
		}
		time.Sleep(time.Millisecond)
	}
	return os.ErrDeadlineExceeded
}

// twin lays a file with the same bytes and the same modification time beside
// the one at from.
func twin(from, to string) error {
	data, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	was, err := os.Stat(from)
	if err != nil {
		return err
	}
	return firstOf(os.WriteFile(to, data, 0o644), os.Chtimes(to, time.Time{}, was.ModTime()))
}

// TestAFileThatChangesAtHomeIsNotCopied has every change happen at every moment
// of a run, beside a file that nobody touches: the one is never called copied,
// the other always is, and the library never has a file that is part old and
// part new.
func TestAFileThatChangesAtHomeIsNotCopied(t *testing.T) {
	const early, reading, whole = "before its digest", "while it is read for its digest", "after its last chunk"
	moments := []struct {
		name string
		size int
		open bool // the engine reads the file then
		plan func(l *line, h *home, change func())
	}{
		{early, 3 * aChunk, false, func(_ *line, _ *home, change func()) { change() }},
		{reading, 1<<20 + 7, true, func(_ *line, h *home, change func()) { h.at = nth("pause", 2, change) }},
		{"between its digest and the create", 3 * aChunk, false, func(_ *line, h *home, change func()) { h.at = nth("save", 1, change) }},
		{"between two chunks", 3 * aChunk, true, func(l *line, _ *home, change func()) { l.on("chunk", meanwhile(change)) }},
		{whole, 3 * aChunk, true, func(l *line, _ *home, change func()) { l.on("chunk", pass, pass, meanwhile(change)) }},
		{"before the commit", 3 * aChunk, false, func(_ *line, h *home, change func()) { h.at = nth("save", 3, change) }},
		{"while the library commits", 3 * aChunk, false, func(l *line, _ *home, change func()) { l.on("commit", meanwhile(change)) }},
	}
	for _, m := range moments {
		t.Run(m.name, func(t *testing.T) {
			a, l, h := pair(t)
			for _, c := range homeChanges {
				t.Run(c.name, func(t *testing.T) {
					if c.replaces && m.open && runtime.GOOS == "windows" {
						t.Skip("Windows can refuse to give a file's name to another one while it is read")
					}
					if c.links {
						if err := os.Symlink("nothing", h.path(c.name)); err != nil {
							t.Skipf("no link can be made here: %v", err)
						}
						must(t, os.Remove(h.path(c.name)))
					}
					h.t, l.t, h.record = t, t, nil
					h.at = func(string) {}
					touched, other := c.name+"/touched.flac", c.name+"/other.flac"
					h.write(touched, music(touched, m.size))
					h.write(other, music(other, aChunk+1))
					batch := h.batch(touched, other)
					ran := false
					m.plan(l, h, func() {
						ran = true
						if err := c.do(h.path(touched)); err != nil {
							t.Errorf("the change was not made: %v", err)
						}
					})
					want := c.want
					if m.name == early && c.before != "" {
						want = c.before
					}
					results := h.becomes(string(want)+" copied", batch)
					if !ran {
						t.Fatal("nothing changed")
					}
					if (want == cloudcopy.OutcomeUnreadable) != (results[0].Err != nil) {
						t.Errorf("the result is %+v", results[0])
					}
					if there := a.holds(touched); there != "" && there != music(touched, m.size) && want != cloudcopy.OutcomeCopied {
						t.Errorf("the library has %d bytes that never were a file here", len(there))
					}
				})
			}
		})
	}
}

// TestAFileThatChangesWhileAnotherIsSentAgain: the first commit stored a.flac
// and failed b.flac, which is sent once more. What becomes of a.flac at home in
// that time counts, whether the run comes to its end or the library is full.
func TestAFileThatChangesWhileAnotherIsSentAgain(t *testing.T) {
	for _, full := range []bool{false, true} {
		t.Run(fmt.Sprintf("full %v", full), func(t *testing.T) {
			a, l, h := pair(t)
			h.write("a.flac", "a")
			h.write("b.flac", "b")
			answer := trick(pass)
			if full {
				answer = code(http.StatusInsufficientStorage, "insufficient_storage")
			}
			l.on("commit", before(func() { should(t, os.Remove(a.parts()["b.flac"])) }))
			l.on("chunk", pass, pass, func(l *leg) {
				h.write("a.flac", "another")
				answer(l)
			})
			batch := h.batch("a.flac", "b.flac")
			if !full {
				h.becomes("changed copied", batch)
				l.asks("create a@0 b@0 commit status b@0 commit")
				return
			}
			if _, results := h.stops(cloudcopy.KindFull, batch); outcomes(results) != "changed unknown" {
				t.Errorf("the outcomes are %s", outcomes(results))
			}
			l.asks("create a@0 b@0 commit status b@0")
		})
	}
}

// TestAFileTheLibraryHasNotStoredYet has its last look too: what the library is
// going to store is not the file at home any more.
func TestAFileTheLibraryHasNotStoredYet(t *testing.T) {
	_, l, h := pair(t)
	h.write("a.flac", "a")
	l.on("commit", func(l *leg) {
		h.write("a.flac", "another")
		altered(func(in map[string]any) { files(in)[0]["state"] = "received" })(l)
	})
	h.becomes("changed", h.batch("a.flac"))
}

// told is a file that says of itself what its stat does.
type told struct {
	cloudcopy.Handle
	stat func() (fs.FileInfo, error)
}

func (f told) Stat() (fs.FileInfo, error) { return f.stat() }

// TestAFileThatIsNotWhatItSays: what the caller saw and what the file says of
// itself are not enough. It has to be a file, somebody has to have seen it, and
// its bytes have to be as many as it says.
func TestAFileThatIsNotWhatItSays(t *testing.T) {
	reading := func(name string, err error) func(*home, *cloudcopy.BatchFile) {
		return func(h *home, f *cloudcopy.BatchFile) {
			says := f.Seen
			if err != nil {
				says = nil
			}
			f.Open = func() (cloudcopy.Handle, error) {
				other, openErr := h.opens(name)
				return told{other, func() (fs.FileInfo, error) { return says, err }}, openErr
			}
		}
	}
	for name, c := range map[string]struct {
		odd  func(*home, *cloudcopy.BatchFile)
		want string
	}{
		"nobody saw it":        {func(_ *home, f *cloudcopy.BatchFile) { f.Seen = nil }, "changed copied"},
		"it has a byte more":   {reading("more.flac", nil), "changed copied"},
		"it has a byte less":   {reading("less.flac", nil), "changed copied"},
		"nobody can say of it": {reading("a.flac", syscall.EIO), "unreadable copied"},
		"it was a folder all the time": {func(h *home, f *cloudcopy.BatchFile) {
			f.Open = func() (cloudcopy.Handle, error) { return os.Open(h.dir) }
			var err error
			f.Seen, err = os.Stat(h.dir)
			must(t, err)
		}, "changed copied"},
	} {
		t.Run(name, func(t *testing.T) {
			_, l, h := pair(t)
			for name, size := range map[string]int{"a.flac": aChunk, "more.flac": aChunk + 1, "less.flac": aChunk - 1, "b.flac": 1} {
				h.write(name, music("a", size))
			}
			batch := h.batch("a.flac", "b.flac")
			c.odd(h, &batch[0])
			results := h.becomes(c.want, batch)
			if unreadable := results[0].Outcome == cloudcopy.OutcomeUnreadable; unreadable != (results[0].Err == syscall.EIO) {
				t.Errorf("the result is %+v", results[0])
			}
			l.asks("create b@0 commit")
		})
	}
}

// worn is a file on a disk that fails once bad is true.
type worn struct {
	cloudcopy.Handle
	bad *bool
}

func (w worn) ReadAt(p []byte, at int64) (int, error) {
	if *w.bad {
		return 0, syscall.EIO
	}
	return w.Handle.ReadAt(p, at)
}

// TestAFileThatCannotBeRead: a disk that fails in the middle of a file makes it
// unreadable, with the disk's own error for the caller, and the others go on.
func TestAFileThatCannotBeRead(t *testing.T) {
	for name, c := range map[string]struct {
		pause int // the one after which the disk fails
		asks  string
	}{"for its digest": {1, "create b@0 commit"}, "for its second chunk": {4, "create a@0 b@0 commit delete"}} {
		t.Run(name, func(t *testing.T) {
			_, l, h := pair(t)
			h.write("a.flac", music("a", aChunk+1))
			h.write("b.flac", "b")
			batch, bad := h.batch("a.flac", "b.flac"), false
			batch[0].Open = func() (cloudcopy.Handle, error) {
				f, err := h.opens("a.flac")
				return worn{f, &bad}, err
			}
			h.at = nth("pause", c.pause, func() { bad = true })
			results := h.becomes("unreadable copied", batch)
			if results[0].Err != syscall.EIO || results[0].Reason != syscall.EIO.Error() {
				t.Errorf("the result is %+v", results[0])
			}
			l.asks(c.asks)
		})
	}
}

// TestNothingLeftToCommit: where every file has its outcome before the commit,
// none is asked for, and the library is not left holding what was sent.
func TestNothingLeftToCommit(t *testing.T) {
	a, l, h := pair(t)
	h.write("a.flac", music("a", 2*aChunk))
	l.on("chunk", meanwhile(func() { should(t, rewrite(h.path("a.flac"), time.Second)) }))
	h.becomes("changed", h.batch("a.flac"))
	l.asks("create a@0 a@1 delete")
	if len(h.saves) != 3 || h.saves[2].Commit {
		t.Errorf("the record was saved %d times, want 3 and no commit in them: %+v", len(h.saves), h.saves)
	}
	if left := a.sessions(); len(left) != 0 || a.holds("a.flac") != "" {
		t.Errorf("%d sessions are left, and %d bytes in the library", len(left), len(a.holds("a.flac")))
	}
}

// nth is what a home does at the n-th of its steps of that name: f, once.
func nth(step string, n int, f func()) func(string) {
	return func(at string) {
		if at == step {
			if n--; n == 0 {
				f()
			}
		}
	}
}

// TestNoFileIsOpenedPastTheCallersWord: the caller is asked before a file is opened to be read
// for its digest, and before it is opened to be sent, and where it says no the run ends with
// what it says. Nothing of that file is read then, and none has an outcome. The next run goes
// on with the session there is, and sends no byte twice.
func TestNoFileIsOpenedPastTheCallersWord(t *testing.T) {
	no := errors.New("no more of these")
	for n, asks := range []string{"", "", "create", "create a@0 a@1"} { // a's digest, b's, a, b
		t.Run(fmt.Sprintf("the word before opening %d", n+1), func(t *testing.T) {
			a, l, h := pair(t)
			h.write("a.flac", music("a", aChunk+1))
			h.write("b.flac", "b")
			batch, asked, refused := h.batch("a.flac", "b.flac"), 0, false
			for i := range batch {
				open := batch[i].Open
				batch[i].Open = func() (cloudcopy.Handle, error) {
					if refused {
						t.Errorf("%s is opened all the same", batch[i].Name)
					}
					return open()
				}
			}
			h.next = func() error {
				if asked++; asked == n+1 {
					refused = true
					return no
				}
				return nil
			}
			if results, err := h.send(t.Context(), batch); err != no || outcomes(results) != "unknown unknown" {
				t.Errorf("the run ended with %v and %+v", err, results)
			}
			if got := l.requests(); got != asks {
				t.Errorf("the bridge asked %q, want %q", got, asks)
			}
			h.next, refused = nil, false
			h.becomes("copied copied", batch)
			for chunk, times := range l.sent() {
				if times != 1 {
					t.Errorf("%s was sent %d times", chunk, times)
				}
			}
			if left := a.sessions(); len(left) != 0 || strings.Count(l.requests(), "create") != 1 {
				t.Errorf("%d sessions are left: %s", len(left), l.requests())
			}
		})
	}
}

// TestAStopWhileAFileIsSent, as it is opened for that, read, or looked at once it is sent: that
// nothing of it can be read any more is no outcome of it. The next run goes on with the session
// there is, and sends nothing twice.
func TestAStopWhileAFileIsSent(t *testing.T) {
	for _, c := range []struct {
		name  string
		open  int // the first two are for its digest and for the look after that
		reads bool
		asks  string
	}{
		{"as it is opened", 3, false, "create status a@0 commit"},
		{"as it is read", 3, true, "create status a@0 commit"},
		{"as it is looked at", 4, false, "create a@0 status commit"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, l, h := pair(t)
			h.write("a.flac", "a")
			batch := h.batch("a.flac")
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			opens, open := 0, batch[0].Open
			batch[0].Open = func() (cloudcopy.Handle, error) {
				if opens++; opens != c.open {
					return open()
				}
				if !c.reads {
					stop()
					return nil, ctx.Err()
				}
				is, err := open()
				return through{is, func([]byte, func() (int, error)) (int, error) { stop(); return 0, ctx.Err() }}, err
			}
			if results, err := h.send(ctx, batch); err != context.Canceled || outcomes(results) != "unknown" {
				t.Errorf("the stopped run ended with %v and %+v", err, results)
			}
			batch[0].Open = open
			h.becomes("copied", batch)
			l.asks(c.asks)
		})
	}
}

// TestAStopInTheLastLook is the caller's, as anywhere else: that the file could not be looked at
// any more is no outcome of it. The disk keeps what it had before the commit, and the next run
// hears of the file by asking for that again.
func TestAStopInTheLastLook(t *testing.T) {
	_, l, h := pair(t)
	h.write("a.flac", "a")
	batch := h.batch("a.flac")
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	var committed atomic.Bool
	l.on("commit", meanwhile(func() { committed.Store(true) }))
	open := batch[0].Open
	batch[0].Open = func() (cloudcopy.Handle, error) {
		if committed.Load() {
			stop()
			return nil, ctx.Err()
		}
		return open()
	}
	if _, err := h.send(ctx, batch); err != context.Canceled {
		t.Errorf("the stopped run ended with %v", err)
	}
	if f := h.record.Files[0]; !h.record.Commit || f.Outcome != "" || !f.At.IsZero() {
		t.Errorf("the disk has %+v", h.record)
	}
	batch[0].Open = open
	h.becomes("copied", batch)
	l.asks("create a@0 commit commit")
}
