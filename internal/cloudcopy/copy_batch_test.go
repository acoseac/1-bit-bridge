package cloudcopy

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	bridgefs "github.com/acoseac/1-bit-bridge/internal/fs"
)

// TestWhatOneBatchTakes: the next files in their order, as many as go into it. A folder
// that does not go in whole is left for the next batch, unless it begins this one. A
// correction file goes with its song, whatever lies between the two, and what is larger
// than a batch goes alone.
func TestWhatOneBatchTakes(t *testing.T) {
	const most, bytes = 3, 100
	// Each file is its name, its size and, for a correction file, its song.
	for _, c := range []struct{ name, files, want string }{
		{"nothing", "", ""},
		{"all that there is", "A/1 40; A/2 60", "A/1 A/2"},
		{"a byte too many", "A/1 40; B/1 61", "A/1"},
		{"a file too many", "A/1 1; B/1 1; C/1 1; D/1 1", "A/1 B/1 C/1"},
		{"a folder with a file too many", "A/1 1; B/1 1; B/2 1; B/3 1", "A/1"},
		{"a folder with a byte too many", "A/1 41; B/1 30; B/2 30", "A/1"},
		{"a folder larger than a batch", "A/1 1; A/2 1; A/3 1; A/4 1", "A/1 A/2 A/3"},
		{"a whole folder before another", "A/1 1; B/1 1; B/2 1; C/1 1", "A/1 B/1 B/2"},
		{"a folder around another", "A/1 1; A/B/1 1; A/C 1; A/D 1", "A/1 A/B/1"},
		{"a file larger than a batch", "A/1 500; A/2 1", "A/1"},
		{"a file larger than a batch, after another", "A/1 1; B/1 500", "A/1"},
		{"sizes that no number holds together", "A/1 9223372036854775807; A/2 9223372036854775807", "A/1"},
		{"a song far from its correction file", "A/1 1; A/2 1; A/3 1; A/1c 1 A/1", "A/1 A/1c A/2"},
		{"a correction file before its song", "A/1c 1 A/2; A/1d 1; A/2 1; A/3 1", "A/1c A/2 A/1d"},
		{"a song that goes in without its correction file", "A/1 1; A/2 1; B/1 1; B/1c 1 B/1", "A/1 A/2"},
		{"a song of more files than a batch", "A/1 1; A/1a 1 A/1; A/1b 1 A/1; A/1c 1 A/1", "A/1 A/1a A/1b"},
	} {
		var files []file
		for _, one := range strings.Split(c.files, "; ") {
			var f file
			if n, _ := fmt.Sscan(one, &f.name, &f.size, &f.song); n >= 2 {
				files = append(files, f)
			}
		}
		var names []string
		for _, f := range pick(files, most, bytes) {
			names = append(names, f.name)
		}
		if got := strings.Join(names, " "); got != c.want {
			t.Errorf("%s: of %q a batch takes %q, want %q", c.name, c.files, got, c.want)
		}
	}
}

// shutting is a file that counts how often it is closed.
type shutting struct {
	Handle
	times atomic.Int64
}

func (f *shutting) Close() error { f.times.Add(1); return nil }

// TestAFileIsClosedBesideACallThatHangs: where another call to its library folder is out and does
// not come back, the close is waited for as long as any call, and ends the reading. The file is
// closed all the same, once, also when that call is back.
func TestAFileIsClosedBesideACallThatHangs(t *testing.T) {
	root, store := filepath.Clean("/the library folder"), OpenIndex(t, t.TempDir())
	epoch, err := store.BackupEpoch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	p := &planner{j: &Job{}, busy: map[string]chan struct{}{root: make(chan struct{}, 1)}, seams: seams{touch: func(string) {}, look: 20 * time.Millisecond}}
	c := &copying{task: p.task(Here{Store: store, Resolver: bridgefs.New([]string{root})}, // whose plan holds
		planHead{Roots: []planRoot{{"Music", root}}, Epoch: epoch})}
	c.busy[root] <- struct{}{}
	r, f := c.reading(t.Context()), &shutting{}
	if err := (&opened{f, r, 0}).Close(); !errors.Is(err, errNoAnswer) {
		t.Errorf("the close is answered %v", err)
	}
	if why := because(context.Cause(r.ctx)); why.reason != reasonNoAnswer || why.folder != "Music" {
		t.Errorf("the reading ends for %q about %q", why.reason, why.folder)
	}
	for by := time.Now().Add(giveUp); f.times.Load() == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(by) {
			t.Fatal("the file is not closed")
		}
	}
	<-c.busy[root]
	if _, err := touch(t.Context(), &c.task, 0, func() (struct{}, error) { return struct{}{}, nil }); err != nil || f.times.Load() != 1 {
		t.Errorf("once the disk is back (%v) the file was closed %d times", err, f.times.Load())
	}
}

// TestASongAndItsCorrectionFileComeTogether, also where only one of the two is among the next
// few files by name, and whichever comes first: where the copy sees to them for the first time
// and in their later try. What has its outcome is not among them, and no file comes twice.
func TestASongAndItsCorrectionFileComeTogether(t *testing.T) {
	s := planDB(t)
	puts(t, s, 1, 8, file{disk: "0", name: "a.WVC", group: GroupToSend, song: "a.wv"}, file{disk: "1", name: "a.jpg", group: GroupThere},
		file{disk: "2", name: "a.wv", group: GroupToSend}, file{disk: "3", name: "b.wv", group: GroupToSend}, file{disk: "4", name: "b.wv 1.jpg", group: GroupToSend},
		file{disk: "5", name: "b.wvc", group: GroupThere, song: "b.wv"}, file{disk: "6", name: "c.wv", group: GroupSameSize},
		file{disk: "7", name: "c.wvc", group: GroupToSend, song: "c.wv"})
	puts(t, s, 2, 1, file{disk: "0", name: "a.wv", group: GroupToSend}) // another plan's
	next := func(n int) string {
		t.Helper()
		files, err := s.next(t.Context(), 1, n)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, f := range files {
			names = append(names, f.name)
		}
		return strings.Join(names, ", ")
	}
	settle := func(outcome Outcome, tries int, names ...string) {
		t.Helper()
		for _, name := range names {
			if _, err := s.db.ExecContext(t.Context(), `UPDATE files SET outcome = ?, tries = ? WHERE plan = 1 AND name = ?`, outcome, tries, name); err != nil {
				t.Fatal(err)
			}
		}
	}
	want := func(when string, wants ...string) {
		t.Helper()
		for i, want := range wants {
			if got := next(i + 1); got != want {
				t.Errorf("%s the next %d are %q, want %q", when, i+1, got, want)
			}
		}
	}
	want("at first", "a.WVC, a.wv", "a.WVC, a.jpg, a.wv", "a.WVC, a.jpg, a.wv", "a.WVC, a.jpg, a.wv, b.wv, b.wvc", "a.WVC, a.jpg, a.wv, b.wv, b.wv 1.jpg, b.wvc",
		"a.WVC, a.jpg, a.wv, b.wv, b.wv 1.jpg, b.wvc", "a.WVC, a.jpg, a.wv, b.wv, b.wv 1.jpg, b.wvc, c.wvc")
	settle(OutcomeUnknown, 1, "a.WVC", "a.jpg", "a.wv", "b.wv", "b.wv 1.jpg")
	want("once the first have an outcome", "b.wvc", "b.wvc, c.wvc", "b.wvc, c.wvc")
	settle(OutcomeUnreadable, 1, "b.wvc")
	settle(OutcomeCopied, 1, "c.wvc", "a.jpg")
	want("in the later try", "a.WVC, a.wv", "a.WVC, a.wv", "a.WVC, a.wv, b.wv, b.wvc", "a.WVC, a.wv, b.wv, b.wv 1.jpg, b.wvc")
	settle(OutcomeUnknown, 2, "a.wv", "b.wv", "b.wvc")
	want("once some have had that", "a.WVC", "a.WVC, b.wv 1.jpg")
	settle(OutcomeUnknown, 2, "a.WVC", "b.wv 1.jpg")
	want("at the end", "")
	ids, err := read(t.Context(), s, scanFile, filesOf+`name IN ('b.wv', 'a.wv')`+inOrder, 1, 9)
	if err != nil || len(ids) != 2 {
		t.Fatalf("%d files (%v)", len(ids), err)
	}
	batch := []int64{ids[1].id, ids[0].id}
	files, err := s.these(t.Context(), 1, batch)
	if err != nil || len(files) != 2 || files[0].name != "b.wv" || files[1].name != "a.wv" {
		t.Errorf("a batch under way is %+v (%v), want its files in its order", files, err)
	}
	if _, err := s.these(t.Context(), 1, slices.Concat(batch, []int64{99})); err == nil {
		t.Error("a file of the batch under way is not in the database, and that is no error")
	}
}
