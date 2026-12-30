package upload

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// What upload.libraryLimitFile does to an upload (backlog B2004): what counts
// towards the limit, what is refused at a create and at a commit, and what a
// refusal leaves. The barriers are staging_commit_test.go's.

// limitedRig is a stagedRig with a limit on its libraries, a clock the test
// moves, and no staging folder, as a bridge has none by default.
type limitedRig struct {
	*stagedRig
	file         string // the limit's
	start        time.Time
	age          atomic.Int64 // how far the clock has moved since start
	reads, walks atomic.Int64 // of the limit's file, and of library roots
}

func newLimitedRig(t *testing.T, libraries int, limit int64) *limitedRig {
	t.Helper()
	r := &limitedRig{stagedRig: newStagedRig(t, libraries), file: filepath.Join(t.TempDir(), "limit"), start: time.Now()}
	r.limitTo(t, limit)
	r.startAgain()
	return r
}

// startAgain puts a new Manager over the same folders and the same limit, as a
// bridge started again does. It has counted nothing yet.
func (r *limitedRig) startAgain() {
	r.restart(WithStagingDir(""), WithLibraryLimitFile(r.file),
		WithClock(func() time.Time { return r.start.Add(time.Duration(r.age.Load())) }))
	read, walk := r.limit.read, r.limit.walk
	r.limit.read = func(name string) (int64, error) {
		r.reads.Add(1)
		return read(name)
	}
	r.limit.walk = func(at string, fn fs.WalkDirFunc) error {
		r.walks.Add(1)
		return walk(at, fn)
	}
}

// limitTo sets the limit as its host does: a new file, renamed over the last.
func (r *limitedRig) limitTo(t *testing.T, limit int64) {
	t.Helper()
	putFile(t, r.file+".new", []byte(strconv.FormatInt(limit, 10)+"\n"))
	must(t, os.Rename(r.file+".new", r.file))
}

// later moves the clock.
func (r *limitedRig) later(by time.Duration) { r.age.Add(int64(by)) }

// create declares one file, for the first library unless opts says otherwise.
func (r *limitedRig) create(path string, size int64, opts ...CreateOptions) error {
	into := CreateOptions{Root: r.roots[0]}
	if len(opts) > 0 {
		into = opts[0]
	}
	_, err := r.Create([]FileDecl{{Path: path, Size: size}}, into)
	return err
}

// commitBeside starts the commit of session sid on a goroutine. free lets go of
// what holds it, which a test that ends early does too.
func (r *limitedRig) commitBeside(t *testing.T, sid string, free func()) *heldCommit {
	t.Helper()
	h := &heldCommit{letGo: free, ended: make(chan struct{})}
	go func() {
		defer close(h.ended)
		h.res, h.err = r.Commit(sid)
	}()
	t.Cleanup(func() { _, _ = h.finish(t) })
	return h
}

// wantCommit wants the commit of session sid to do what lines say.
func (r *limitedRig) wantCommit(t *testing.T, what, sid string, lines ...string) {
	t.Helper()
	wantLines(t, what, reportOf(r.Commit(sid)), lines)
}

// heldAtRename holds the rename onto dest until free.
func heldAtRename(t *testing.T, dest string) (reached <-chan struct{}, free func()) {
	t.Helper()
	came, let := make(chan struct{}), make(chan struct{})
	comes := sync.OnceFunc(func() { close(came) })
	onRename(t, dest, func() error {
		comes()
		<-let
		return nil
	}, func() error { return nil })
	return came, sync.OnceFunc(func() { close(let) })
}

// comesFirst waits for reached and ends the test where ended came without it.
func comesFirst(t *testing.T, what string, reached, ended <-chan struct{}) {
	t.Helper()
	select {
	case <-reached:
	case <-ended:
		select {
		case <-reached:
		default:
			t.Fatalf("it ended without %s", what)
		}
	case <-time.After(waitLimit):
		t.Fatalf("%s: nothing after %v", what, waitLimit)
	}
}

// waitsOrEnds waits until somebody has key of k and another waits for it, or
// until ended.
func waitsOrEnds(t *testing.T, k *keyedLocks, key string, ended <-chan struct{}) {
	t.Helper()
	for end := time.Now().Add(waitLimit); time.Now().Before(end); time.Sleep(time.Millisecond) {
		k.mu.Lock()
		e := k.m[key]
		waits := e != nil && e.refs == 2
		k.mu.Unlock()
		select {
		case <-ended:
			return
		default:
			if waits {
				return
			}
		}
	}
	t.Fatal("it neither waits nor ends")
}

// wantFull wants err to be the full library's: free bytes left under the limit
// for an upload that adds need.
func wantFull(t *testing.T, what string, err error, free, need int64) {
	t.Helper()
	var full *NoSpace
	if !errors.As(err, &full) {
		t.Errorf("%s answers %v, want a full library", what, err)
	} else if full.FreeBytes != free || full.NeedBytes != need || full.Staging {
		t.Errorf("%s answers %+v, want %d bytes free and %d needed in the library", what, *full, free, need)
	}
}

func wantTaken(t *testing.T, what string, err error) {
	t.Helper()
	if err != nil {
		t.Errorf("%s is refused: %v", what, err)
	}
}

func wantUnavailable(t *testing.T, what string, err error) {
	t.Helper()
	if !errors.Is(err, ErrStorageUnavailable) {
		t.Errorf("%s answers %v, want %v", what, err, ErrStorageUnavailable)
	}
}

// TestWithNoLimitFileNothingIsReadCountedOrHeld: without the setting an upload
// is what it was before it. No limit is read, no library walked, no turn taken
// and no session held.
func TestWithNoLimitFileNothingIsReadCountedOrHeld(t *testing.T) {
	r := newStagedRig(t, 1, WithStagingDir(""))
	r.limit.read = func(string) (int64, error) {
		t.Error("a limit is read")
		return 0, nil
	}
	r.limit.walk = func(string, fs.WalkDirFunc) error {
		t.Error("the library is walked")
		return nil
	}
	r.limit.turn = nil // a commit that takes one ends the test
	dest, song := filepath.Join(r.roots[0], "Album", "01.flac"), pattern(1, 5000)
	onRename(t, dest, func() error {
		r.commits.mu.Lock()
		defer r.commits.mu.Unlock()
		if len(r.commits.m) != 0 {
			t.Error("the commit holds its session")
		}
		return nil
	}, func() error { return nil })
	s := r.staged(t, CreateOptions{}, upFile{"Album/01.flac", song})
	wantLines(t, "the commit", reportOf(r.Commit(s.ID)), []string{"committed Album/01.flac"})
	wantFile(t, dest, song)
}

// TestALimitFileThatHoldsNoNumberTakesNoUpload: whatever is wrong with the file,
// nothing that adds bytes is taken, neither a new upload nor one sent whole
// before. That one keeps its session, and lands once the file is right.
func TestALimitFileThatHoldsNoNumberTakesNoUpload(t *testing.T) {
	text := func(s string) func(*testing.T, string) {
		return func(t *testing.T, name string) { putFile(t, name, []byte(s)) }
	}
	for _, c := range []struct {
		name string
		put  func(t *testing.T, name string)
	}{
		{"missing", func(*testing.T, string) {}},
		{"empty", text("")},
		{"a newline alone", text("\n")},
		{"a word", text("unlimited\n")},
		{"a negative number", text("-1\n")},
		{"a sign", text("+5000000\n")},
		{"a space", text(" 5000000\n")},
		{"two newlines", text("5000000\n\n")},
		{"a fraction", text("5000000.0\n")},
		{"65 bytes", text(strings.Repeat("0", 57) + "5000000\n")},
		{"one over the largest number", text("9007199254740993\n")},
		{"more than an integer holds", text("99999999999999999999\n")},
		{"a folder", func(t *testing.T, name string) { must(t, os.Mkdir(name, 0o755)) }},
		{"a link to a good file", func(t *testing.T, name string) {
			putFile(t, name+".good", []byte("5000000\n"))
			linkOrSkip(t, name+".good", name)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newLimitedRig(t, 1, 5_000_000)
			song := pattern(1, 5000)
			s := r.staged(t, CreateOptions{}, upFile{"Album/01.flac", song})
			must(t, os.Remove(r.file))
			c.put(t, r.file)
			before := treeOf(t, r.roots[0])
			wantUnavailable(t, "a create", r.create("Album/02.flac", 1))
			_, err := r.Commit(s.ID)
			wantUnavailable(t, "the commit", err)
			wantLines(t, "the library after both", treeOf(t, r.roots[0]), before)

			must(t, os.RemoveAll(r.file))
			r.limitTo(t, 5_000_000)
			r.wantCommit(t, "the commit once the file is right", s.ID, "committed Album/01.flac")
			wantFile(t, filepath.Join(r.roots[0], "Album", "01.flac"), song)
		})
	}
}

// TestALimitIsReadAsItsHostWritesIt: a final newline is optional, a Windows
// host's is one too, and 64 bytes and the largest number are taken.
func TestALimitIsReadAsItsHostWritesIt(t *testing.T) {
	name := filepath.Join(t.TempDir(), "limit")
	for text, want := range map[string]int64{
		"0\n":                              0,
		"5000":                             5000,
		"5000\n":                           5000,
		"5000\r\n":                         5000,
		strings.Repeat("0", 59) + "5000\n": 5000,
		"9007199254740992\n":               9007199254740992,
	} {
		putFile(t, name, []byte(text))
		if got, err := readLimit(name); got != want || err != nil {
			t.Errorf("%q is read as %d, %v, want %d", text, got, err, want)
		}
	}
}

// TestALibraryIsFilledToItsLimitAndNotPastIt: the last byte that fits is taken
// and the one after it is not. What adds nothing is taken in a full library.
func TestALibraryIsFilledToItsLimitAndNotPastIt(t *testing.T) {
	r := newLimitedRig(t, 1, 10_000)
	putFile(t, filepath.Join(r.roots[0], "Here", "01.flac"), pattern(1, 4000))
	before := treeOf(t, r.roots[0])
	wantFull(t, "one byte too many", r.create("Album/01.flac", 6001), 6000, 6001)
	wantLines(t, "the library after the refusal", treeOf(t, r.roots[0]), before)

	s := r.staged(t, CreateOptions{}, upFile{"Album/01.flac", pattern(2, 6000)})
	r.wantCommit(t, "an upload that fits exactly", s.ID, "committed Album/01.flac")
	wantFull(t, "one byte into a full library", r.create("Album/02.flac", 1), 0, 1)
	s = r.staged(t, CreateOptions{}, upFile{"Album/03.flac", nil})
	r.wantCommit(t, "an empty file into a full library", s.ID, "committed Album/03.flac")
}

// TestWhatCountsTowardsTheLimit: every regular file under the root does, in the
// trash, hidden, or one no scan takes. What is still being sent does not, and
// neither does the bridge's own data directory, inside a root or as one.
func TestWhatCountsTowardsTheLimit(t *testing.T) {
	r := newLimitedRig(t, 1, 2000)
	for path, size := range map[string]int{
		"Album/01.flac":                     1000,
		"notes.pdf":                         200,
		".hidden":                           30,
		".bridge-trash/1/Album/02.flac":     4,
		StagingDirName + "/session/01.part": 5000,
		"bridge-data/bridge.db":             7000,
	} {
		putFile(t, filepath.Join(r.roots[0], filepath.FromSlash(path)), pattern(1, size))
	}
	library, data := r.roots[0], filepath.Join(r.roots[0], "bridge-data")
	own, err := fsutil.IdentifyDataDir(data)
	must(t, err)
	r.dataDir = own
	into := CreateOptions{Root: library}
	for _, roots := range [][]string{{library}, {library, data}, {data, library}} {
		r.roots = roots
		wantFull(t, "one byte too many", r.create("Album/03.flac", 767, into), 2000-1234, 767)
		wantTaken(t, "what fits exactly", r.create("Album/03.flac", 766, into))
	}
}

// TestTheDataDirectoryIsLeftOutHoweverItIsReached: a library and the data
// directory may be configured through two spellings, one of them a link, and the
// bridge's own files are not the library's either way. One that cannot be looked
// at would be taken for the library's.
func TestTheDataDirectoryIsLeftOutHoweverItIsReached(t *testing.T) {
	r := newLimitedRig(t, 1, 2000)
	library, link := r.roots[0], filepath.Join(t.TempDir(), "music")
	putFile(t, filepath.Join(library, "Album", "01.flac"), pattern(1, 1000))
	putFile(t, filepath.Join(library, "bridge-data", "bridge.db"), pattern(2, 7000))
	linkOrSkip(t, library, link)
	for _, c := range []struct{ what, root, dataIn string }{
		{"a library through a link", link, library},
		{"a data directory through a link", library, link},
	} {
		own, err := fsutil.IdentifyDataDir(filepath.Join(c.dataIn, "bridge-data"))
		must(t, err)
		r.dataDir, r.roots = own, []string{c.root}
		wantFull(t, c.what+", one byte too many", r.create("Album/02.flac", 1001), 1000, 1001)
		wantTaken(t, c.what+", what fits exactly", r.create("Album/02.flac", 1000))
	}

	r.later(countKept)
	must(t, os.Rename(filepath.Join(library, "bridge-data"), filepath.Join(library, "moved")))
	wantUnavailable(t, "a create while the data directory is not where it was", r.create("Album/02.flac", 1))
}

// TestALinkIsFollowedAtARootAndNotBelowOne: a library reached through a link is
// counted, what a link below it leads to is not. A root whose link leads nowhere
// is no empty library.
func TestALinkIsFollowedAtARootAndNotBelowOne(t *testing.T) {
	r := newLimitedRig(t, 1, 2000)
	library, elsewhere := r.roots[0], t.TempDir()
	putFile(t, filepath.Join(library, "Album", "01.flac"), pattern(1, 1000))
	putFile(t, filepath.Join(elsewhere, "02.flac"), pattern(2, 5000))
	root := filepath.Join(t.TempDir(), "music")
	linkOrSkip(t, library, root)
	linkOrSkip(t, elsewhere, filepath.Join(library, "folder"))
	linkOrSkip(t, filepath.Join(elsewhere, "02.flac"), filepath.Join(library, "02.flac"))
	r.roots = []string{root}
	wantFull(t, "one byte too many", r.create("Album/03.flac", 1001), 1000, 1001)
	wantTaken(t, "what fits exactly", r.create("Album/03.flac", 1000))

	r.later(countKept)
	must(t, os.Rename(library, library+" moved"))
	wantUnavailable(t, "a create in a root whose link leads nowhere", r.create("Album/03.flac", 1))
}

// TestARootInsideAnotherCountsOnce: whichever is listed first, and by whatever
// path. Each root's own staging folder is left out, the inner one's too; a
// folder of that name in no root is a folder like any other.
func TestARootInsideAnotherCountsOnce(t *testing.T) {
	for _, c := range []struct {
		name  string
		count int64
		roots func(t *testing.T, outer, inner string) []string
	}{
		{"the outer first", 1200, func(_ *testing.T, outer, inner string) []string { return []string{outer, inner} }},
		{"the inner first", 1200, func(_ *testing.T, outer, inner string) []string { return []string{inner, outer} }},
		{"the inner through a link", 1200, func(t *testing.T, outer, inner string) []string {
			link := filepath.Join(t.TempDir(), "link")
			linkOrSkip(t, inner, link)
			return []string{outer, link}
		}},
		{"one folder listed twice", 6200, func(t *testing.T, outer, _ string) []string {
			link := filepath.Join(t.TempDir(), "link")
			linkOrSkip(t, outer, link)
			return []string{outer, link}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newLimitedRig(t, 1, 7000)
			outer := r.roots[0]
			inner := filepath.Join(outer, "Inner")
			putFile(t, filepath.Join(outer, "01.flac"), pattern(1, 1000))
			putFile(t, filepath.Join(inner, "02.flac"), pattern(2, 200))
			putFile(t, filepath.Join(inner, StagingDirName, "session", "03.part"), pattern(3, 5000))
			r.roots = c.roots(t, outer, inner)
			wantFull(t, "one byte too many", r.create("04.flac", 7001-c.count), 7000-c.count, 7001-c.count)
			wantTaken(t, "what fits exactly", r.create("04.flac", 7000-c.count))
		})
	}
}

// TestALibraryThatCannotBeReadWholeTakesNoUpload: a folder nobody may open is no
// empty folder. The upload sent before it was shut lands once it is open again.
func TestALibraryThatCannotBeReadWholeTakesNoUpload(t *testing.T) {
	r := newLimitedRig(t, 1, 10_000)
	s := r.staged(t, CreateOptions{}, upFile{"Album/01.flac", pattern(1, 3000)})
	shut := filepath.Join(r.roots[0], "Shut")
	putFile(t, filepath.Join(shut, "02.flac"), pattern(2, 4000))
	r.later(countKept)
	chmodOrSkip(t, shut, 0)
	wantUnavailable(t, "a create", r.create("Album/03.flac", 1))
	_, err := r.Commit(s.ID)
	wantUnavailable(t, "the commit", err)

	must(t, os.Chmod(shut, 0o755))
	wantFull(t, "a create once the folder is open", r.create("Album/03.flac", 6001), 6000, 6001)
	r.wantCommit(t, "the commit once the folder is open", s.ID, "committed Album/01.flac")
}

// TestTheVolumesOwnFoldersAreNotTheLibrarys: a library at the root of a volume of
// its own holds the folder its filesystem keeps for itself, which only root may
// open. It holds nothing of the library's, so uploads go on; nobody else's
// folder, and none deeper down, is passed over for its name.
func TestTheVolumesOwnFoldersAreNotTheLibrarys(t *testing.T) {
	for _, own := range []string{"lost+found", "System Volume Information", ".Trashes", ".Spotlight-V100"} {
		t.Run(own, func(t *testing.T) {
			r := newLimitedRig(t, 1, 10_000)
			putFile(t, filepath.Join(r.roots[0], "Album", "01.flac"), pattern(1, 3000))
			putFile(t, filepath.Join(r.roots[0], own, "#12"), pattern(2, 10))
			chmodOrSkip(t, filepath.Join(r.roots[0], own), 0)
			wantFull(t, "one byte too many", r.create("02.flac", 7001), 7000, 7001)
			wantTaken(t, "what fits exactly", r.create("02.flac", 7000))

			link := filepath.Join(t.TempDir(), "library")
			linkOrSkip(t, r.roots[0], link)
			r.roots = []string{link}
			wantFull(t, "one byte too many for a root that is a link", r.create("02.flac", 7001), 7000, 7001)
		})
	}
	for _, shut := range []string{"Album/lost+found", ".bridge-trash", "#recycle"} {
		t.Run(shut, func(t *testing.T) {
			r := newLimitedRig(t, 1, 10_000)
			at := filepath.Join(r.roots[0], filepath.FromSlash(shut))
			putFile(t, filepath.Join(at, "01.flac"), pattern(1, 3000))
			chmodOrSkip(t, at, 0)
			wantUnavailable(t, "a create", r.create("02.flac", 1))
		})
	}
}

// TestAVolumeThatGoesAsTheLibraryIsCountedKeepsTheUpload: the count can take
// minutes, so the commit asks again after it whether the library is there. A
// commit that went on would fail each file, and end the session with them.
func TestAVolumeThatGoesAsTheLibraryIsCountedKeepsTheUpload(t *testing.T) {
	r := newLimitedRig(t, 2, 100_000)
	r.stagingDir = r.staging
	putFile(t, filepath.Join(r.roots[0], "Album", "01.wav"), wav(1, 8000))
	if n := r.guarded(t); n != 1 {
		t.Fatalf("the index holds %d tracks, want 1", n)
	}
	v, song := r.volume(t), pattern(2, 3000)
	s := r.staged(t, CreateOptions{Root: r.roots[0]}, upFile{"Album/02.flac", song})
	r.later(countKept)
	walk, left := r.limit.walk, false
	r.limit.walk = func(at string, fn fs.WalkDirFunc) error {
		err := walk(at, fn)
		if at == r.roots[1] && !left { // the first library is counted by then
			left = true
			must(t, v.away())
		}
		return err
	}
	res, err := r.Commit(s.ID)
	if err == nil {
		t.Errorf("the commit goes on without its library: %q", reportOf(res, err))
	}
	if !left {
		t.Fatal("the volume never went")
	}
	must(t, v.back())
	r.wantCommit(t, "the commit once the volume is back", s.ID, "committed Album/02.flac")
	wantFile(t, filepath.Join(r.roots[0], "Album", "02.flac"), song)
}

// TestALibraryWhoseVolumeIsAwayIsNoRoomForAnother: two libraries share the
// limit, and the first is on a volume that goes away, before it is counted or
// while it is. What is left of it never passes for an empty library.
func TestALibraryWhoseVolumeIsAwayIsNoRoomForAnother(t *testing.T) {
	for _, c := range []struct {
		name  string
		leave func(t *testing.T, r *limitedRig, v volume)
	}{
		{"before it is counted", func(t *testing.T, _ *limitedRig, v volume) { must(t, v.away()) }},
		{"once it is asked about, its folder too", func(t *testing.T, r *limitedRig, v volume) {
			guard, asked := r.rootGuard, 0
			r.rootGuard = func(paths []string) error {
				err := guard(paths)
				if asked++; asked == 2 { // the first question is the create's own
					must(t, os.Rename(v.root, v.aside))
				}
				return err
			}
		}},
		{"as it is walked", func(t *testing.T, r *limitedRig, v volume) {
			walk, left := r.limit.walk, false
			r.limit.walk = func(at string, fn fs.WalkDirFunc) error {
				return walk(at, func(path string, d fs.DirEntry, err error) error {
					err = fn(path, d, err)
					if path == v.root && !left {
						left = true
						must(t, v.away())
					}
					return err
				})
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newLimitedRig(t, 2, 10_000)
			song := wav(1, 8000)
			putFile(t, filepath.Join(r.roots[0], "Album", "01.wav"), song)
			if n := r.guarded(t); n != 1 {
				t.Fatalf("the index holds %d tracks, want 1", n)
			}
			v, other, left := r.volume(t), CreateOptions{Root: r.roots[1]}, 10_000-int64(len(song))
			c.leave(t, r, v)
			wantUnavailable(t, "a create while the volume goes", r.create("02.flac", left+1, other))
			if _, err := os.Lstat(v.aside); err != nil {
				t.Fatalf("the volume never went: %v", err)
			}
			must(t, os.MkdirAll(v.root, 0o755))
			must(t, v.back())
			wantFull(t, "a create once the volume is back", r.create("02.flac", left+1, other), left, left+1)
		})
	}
}

// TestWhatIsRemovedAsTheLibraryIsCountedIsNoFault: a file and a folder that go
// between their listing and their reading are not there, and that is all.
func TestWhatIsRemovedAsTheLibraryIsCountedIsNoFault(t *testing.T) {
	r := newLimitedRig(t, 1, 10_000)
	file, folder := filepath.Join(r.roots[0], "A", "01.flac"), filepath.Join(r.roots[0], "B")
	putFile(t, file, pattern(1, 10)) // Windows counts it all the same: its size came with the listing
	putFile(t, filepath.Join(folder, "02.flac"), pattern(2, 9000))
	putFile(t, filepath.Join(r.roots[0], "C", "03.flac"), pattern(3, 1000))
	walk, gone := r.limit.walk, 0
	r.limit.walk = func(at string, fn fs.WalkDirFunc) error {
		return walk(at, func(path string, d fs.DirEntry, err error) error {
			if path == file {
				gone++
				must(t, os.Remove(file))
			}
			err = fn(path, d, err)
			if path == folder && gone == 1 {
				gone++
				must(t, os.RemoveAll(folder))
			}
			return err
		})
	}
	wantTaken(t, "a create beside both removals", r.create("D/04.flac", 8990))
	if gone != 2 {
		t.Fatalf("%d of the two were removed as the library was counted", gone)
	}
	wantFull(t, "one byte too many for what is left", r.create("D/04.flac", 9001), 9000, 9001)
}

// TestARootNotMadeYetHoldsNothing: a library's first upload makes its folder,
// and the limit does not stand in its way. The other library still counts.
func TestARootNotMadeYetHoldsNothing(t *testing.T) {
	r := newLimitedRig(t, 2, 10_000)
	song := wav(1, 4000)
	putFile(t, filepath.Join(r.roots[1], "Album", "01.wav"), song)
	if n := r.guarded(t); n != 1 {
		t.Fatalf("the index holds %d tracks, want 1", n)
	}
	must(t, os.Remove(r.roots[0]))
	left := 10_000 - len(song)
	wantFull(t, "one byte too many", r.create("A/01.flac", int64(left)+1), int64(left), int64(left)+1)
	s := r.staged(t, CreateOptions{Root: r.roots[0]}, upFile{"A/01.flac", pattern(1, left)})
	r.wantCommit(t, "the first upload", s.ID, "committed A/01.flac")
}

// TestAKeptCountSavesACountOfTheLibrary: a question that fits by it walks
// nothing, for two minutes. It grows by what a commit adds, and is no answer for
// another list of roots.
func TestAKeptCountSavesACountOfTheLibrary(t *testing.T) {
	r := newLimitedRig(t, 1, 10_000)
	wantWalks := func(what string, want int64) {
		t.Helper()
		if got := r.walks.Swap(0); got != want {
			t.Errorf("%s walks the library %d times, want %d", what, got, want)
		}
	}
	wantTaken(t, "a first create", r.create("A/01.flac", 1000))
	wantWalks("a first create", 1)
	r.later(countKept - 1)
	wantTaken(t, "a create within two minutes", r.create("A/02.flac", 1000))
	wantWalks("a create within two minutes", 0)
	r.later(1)
	wantTaken(t, "a create after two minutes", r.create("A/03.flac", 1000))
	wantWalks("a create after two minutes", 1)

	s := r.staged(t, CreateOptions{}, upFile{"B/01.flac", pattern(1, 6000)})
	r.wantCommit(t, "the commit", s.ID, "committed B/01.flac")
	wantTaken(t, "what fits exactly beside what the commit added", r.create("B/02.flac", 4000))
	wantWalks("an upload that fits by the kept count", 0)
	wantFull(t, "one byte too many", r.create("B/02.flac", 4001), 4000, 4001)
	wantWalks("a refusal", 1)

	added := t.TempDir()
	putFile(t, filepath.Join(added, "01.flac"), pattern(1, 3000))
	r.roots = append(slices.Clip(r.roots), added)
	wantFull(t, "a create once a root was added", r.create("B/02.flac", 2000), 1000, 2000)
}

// TestALimitLoweredBeforeTheCommitKeepsTheUpload: an hour of sending ends at a
// library that has no room any more. Nothing of it lands and nothing of it is
// lost: with room again the same session lands, and no byte is sent twice.
func TestALimitLoweredBeforeTheCommitKeepsTheUpload(t *testing.T) {
	for name, elsewhere := range map[string]bool{"staged in the library": false, "staged in a folder of its own": true} {
		t.Run(name, func(t *testing.T) {
			r := newLimitedRig(t, 1, 10_000)
			if elsewhere {
				r.stagingDir = r.staging
			}
			r.reclaimable = func(root string) int64 {
				if root != "" { // the limit is on every library together, so is their trash
					t.Errorf("the refusal asks what the trash of %s alone holds", root)
				}
				return 77
			}
			one, two := pattern(1, 3000), pattern(2, 2000)
			s := r.staged(t, CreateOptions{}, upFile{"Album/01.flac", one}, upFile{"Album/02.flac", two})
			library, staging := treeOf(t, r.roots[0]), treeOf(t, r.staging)

			r.limitTo(t, 4999)
			_, err := r.Commit(s.ID)
			wantFull(t, "the commit", err, 4999, 5000)
			if full := (*NoSpace)(nil); errors.As(err, &full) && full.ReclaimableBytes != 77 {
				t.Errorf("the refusal says %d bytes can be reclaimed, want 77", full.ReclaimableBytes)
			}
			wantLines(t, "the library after the refusal", treeOf(t, r.roots[0]), library)
			wantLines(t, "the staging folder after the refusal", treeOf(t, r.staging), staging)

			r.limitTo(t, 5000)
			r.wantCommit(t, "the commit with room again", s.ID, "committed Album/01.flac", "committed Album/02.flac")
			wantFile(t, filepath.Join(r.roots[0], "Album", "01.flac"), one)
			wantFile(t, filepath.Join(r.roots[0], "Album", "02.flac"), two)
		})
	}
}

// TestTwoUploadsThatFitOnlyOneAtATime: each was taken while the other had not
// landed. The commits run at once, the first held at its rename, and the second
// waits for it: one lands whole and the other is refused whole.
func TestTwoUploadsThatFitOnlyOneAtATime(t *testing.T) {
	r := newLimitedRig(t, 1, 10_000)
	one, two := pattern(1, 6000), pattern(2, 6000)
	first := r.staged(t, CreateOptions{}, upFile{"A/01.flac", one})
	second := r.staged(t, CreateOptions{}, upFile{"B/02.flac", two})
	reached, free := heldAtRename(t, filepath.Join(r.roots[0], "A", "01.flac"))
	a := r.commitBeside(t, first.ID, free)
	comesFirst(t, "the first commit's rename", reached, a.ended)
	b := r.commitBeside(t, second.ID, free)
	waitsOrEnds(t, r.limit.turn, "", b.ended)
	free()
	wantLines(t, "the first commit", reportOf(a.finish(t)), []string{"committed A/01.flac"})
	_, err := b.finish(t)
	wantFull(t, "the second commit", err, 4000, 6000)
	if _, err := os.Lstat(filepath.Join(r.roots[0], "B")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the refused upload left something in the library: %v", err)
	}

	r.limitTo(t, 12_000)
	r.wantCommit(t, "the second commit with room for it", second.ID, "committed B/02.flac")
	wantFile(t, filepath.Join(r.roots[0], "B", "02.flac"), two)
}

// TestACountACommitRanBesideIsNotKept: it may have passed the folder before the
// commit's file landed there. It answers the question it was made for, and the
// next question finds what the commit added.
func TestACountACommitRanBesideIsNotKept(t *testing.T) {
	t.Run("a commit that ends as the library is counted", func(t *testing.T) {
		r := newLimitedRig(t, 1, 10_000)
		s := r.staged(t, CreateOptions{}, upFile{"A/01.flac", pattern(1, 6000)})
		r.later(countKept)
		walk, counted, let := r.limit.walk, make(chan struct{}), make(chan struct{})
		var parked atomic.Bool
		r.limit.walk = func(at string, fn fs.WalkDirFunc) error {
			err := walk(at, fn)
			if parked.CompareAndSwap(false, true) {
				close(counted)
				<-let
			}
			return err
		}
		var err error
		ended, free := make(chan struct{}), sync.OnceFunc(func() { close(let) })
		go func() {
			defer close(ended)
			err = r.create("B/02.flac", 5000)
		}()
		t.Cleanup(func() {
			free()
			waitFor(t, "the create", ended)
		})
		comesFirst(t, "a count of the library", counted, ended)
		r.wantCommit(t, "the commit", s.ID, "committed A/01.flac")
		free()
		waitFor(t, "the create", ended)
		wantTaken(t, "the create that was counting", err)
		wantFull(t, "the next create", r.create("C/03.flac", 5000), 4000, 5000)
	})
	t.Run("a commit that runs as the library is counted", func(t *testing.T) {
		r := newLimitedRig(t, 1, 10_000)
		s := r.staged(t, CreateOptions{}, upFile{"A/01.flac", pattern(1, 6000)})
		reached, free := heldAtRename(t, filepath.Join(r.roots[0], "A", "01.flac"))
		h := r.commitBeside(t, s.ID, free)
		comesFirst(t, "the commit's rename", reached, h.ended)
		wantTaken(t, "a create beside the commit", r.create("B/02.flac", 5000))
		wantLines(t, "the commit", reportOf(h.finish(t)), []string{"committed A/01.flac"})
		wantFull(t, "the next create", r.create("C/03.flac", 5000), 4000, 5000)
	})
}

// TestACommitThatWaitsItsTurnKeepsItsSession: with no staging folder too. An
// abandon is refused, and the sweep passes over it, however old it is.
func TestACommitThatWaitsItsTurnKeepsItsSession(t *testing.T) {
	r := newLimitedRig(t, 1, 10_000)
	song := pattern(1, 1000)
	waits := r.staged(t, CreateOptions{}, upFile{"A/01.flac", song})
	r.staged(t, CreateOptions{}, upFile{"B/02.flac", song})
	free := sync.OnceFunc(r.limit.turn.lock(""))
	h := r.commitBeside(t, waits.ID, free)
	waitsOrEnds(t, r.limit.turn, "", h.ended)
	if err := r.Abandon(waits.ID); !errors.Is(err, ErrCommitRunning) {
		t.Errorf("an abandon beside the commit answers %v, want %v", err, ErrCommitRunning)
	}
	r.later(30 * 24 * time.Hour)
	if n, err := r.Sweep(); n != 1 || err != nil {
		t.Errorf("the sweep takes %d sessions, %v, want the other one alone", n, err)
	}
	free()
	wantLines(t, "the commit", reportOf(h.finish(t)), []string{"committed A/01.flac"})
	wantFile(t, filepath.Join(r.roots[0], "A", "01.flac"), song)
}

// TestAnOverwriteIsChargedForWhatItAdds: a shorter file is taken over the limit,
// whatever its file says; of a longer one the difference counts. A link is
// replaced itself, and frees nothing of what it leads to.
func TestAnOverwriteIsChargedForWhatItAdds(t *testing.T) {
	r := newLimitedRig(t, 1, 5000)
	over := CreateOptions{Overwrite: true}
	dest, shorter, longer := filepath.Join(r.roots[0], "Album", "01.flac"), pattern(2, 5400), pattern(3, 5500)
	putFile(t, dest, pattern(1, 6000))
	must(t, os.Remove(r.file))
	s := r.staged(t, over, upFile{"Album/01.flac", shorter})
	r.wantCommit(t, "a shorter file", s.ID, "committed Album/01.flac")
	wantFile(t, dest, shorter)
	if n := r.reads.Load() + r.walks.Load(); n != 0 {
		t.Errorf("a file that adds nothing has the limit read or the library walked, %d times", n)
	}

	r.limitTo(t, 5500)
	wantFull(t, "a longer file, one byte too long", r.create("Album/01.flac", 5501, over), 100, 101)
	s = r.staged(t, over, upFile{"Album/01.flac", longer})
	r.wantCommit(t, "a longer file that fits exactly", s.ID, "committed Album/01.flac")
	wantFile(t, dest, longer)

	elsewhere := filepath.Join(t.TempDir(), "02.flac")
	putFile(t, elsewhere, pattern(4, 3000))
	linkOrSkip(t, elsewhere, filepath.Join(r.roots[0], "Album", "02.flac"))
	wantFull(t, "a file in place of a link", r.create("Album/02.flac", 2000, over), 0, 2000)
	linkOrSkip(t, filepath.Dir(elsewhere), filepath.Join(r.roots[0], "Out"))
	wantFull(t, "a file behind a link that leads out of the library", r.create("Out/02.flac", 2000, over), 0, 2000)
}

// TestAFileThatIsThereAlreadyCostsNothing: the commit skips it. So a commit that
// was killed after its first file is finished in a library that then has room
// for the second file alone.
func TestAFileThatIsThereAlreadyCostsNothing(t *testing.T) {
	r := newLimitedRig(t, 1, 5000)
	one, two := pattern(1, 3000), pattern(2, 2000)
	s := r.staged(t, CreateOptions{}, upFile{"Album/01.flac", one}, upFile{"Album/02.flac", two})
	putBack := func() { t.Fatal("the first file never landed") }
	onRename(t, filepath.Join(r.roots[0], "Album", "01.flac"), func() error { return nil }, func() error {
		putBack = r.photograph(t)
		return nil
	})
	r.wantCommit(t, "the commit", s.ID, "committed Album/01.flac", "committed Album/02.flac")

	putBack()
	r.startAgain()
	r.wantCommit(t, "the commit that finishes the killed one", s.ID,
		"skipped Album/01.flac: a file already exists at this path", "committed Album/02.flac")
	wantFile(t, filepath.Join(r.roots[0], "Album", "02.flac"), two)
	wantTaken(t, "the same files again, in a full library", r.create("Album/02.flac", 2000))
}

// TestAnEmptiedTrashIsRoomAtOnce: the refusal's own count is kept, and says no;
// the next try counts again, and nobody had to tell it. At a create, and for an
// upload that was sent whole.
func TestAnEmptiedTrashIsRoomAtOnce(t *testing.T) {
	r := newLimitedRig(t, 1, 10_000)
	trash := filepath.Join(r.roots[0], ".bridge-trash")
	fill := func() { putFile(t, filepath.Join(trash, "1", "Album", "01.flac"), pattern(1, 8000)) }
	wantKept := func() {
		t.Helper()
		if n, ok := r.limit.kept(r.roots, r.now()); n != 8000 || !ok {
			t.Fatalf("the refusal leaves a kept count of %d (%v), want 8000", n, ok)
		}
	}
	fill()
	wantFull(t, "a create", r.create("A/01.flac", 3000), 2000, 3000)
	wantKept()
	must(t, os.RemoveAll(trash))
	wantTaken(t, "a create once the trash is empty", r.create("A/01.flac", 3000))

	s := r.staged(t, CreateOptions{}, upFile{"A/01.flac", pattern(2, 3000)})
	fill()
	r.later(countKept)
	_, err := r.Commit(s.ID)
	wantFull(t, "the commit", err, 2000, 3000)
	wantKept()
	must(t, os.RemoveAll(trash))
	r.wantCommit(t, "the commit once the trash is empty", s.ID, "committed A/01.flac")
}
