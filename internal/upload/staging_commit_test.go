package upload

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/transcode"
)

// The commit of a session staged outside its library (backlog B1946,
// staging_test.go has the rest): what the library shows while a file is copied
// in, what a copy that fails or a bridge that is killed leaves, and what waits
// for a commit that runs.

// copied is the size of a file whose copy takes three blocks, so that a test
// can hold it, or fail it, half way.
const copied = 2<<20 + 17

// tappedCopy is the file a commit copies into, with a test's hand on it.
type tappedCopy struct {
	copyFile
	block     int                   // blocks written so far
	write     func(block int) error // asked before each block, with its number
	sync, end error                 // what Sync and Close answer
}

func (c *tappedCopy) Write(p []byte) (int, error) {
	if c.write != nil {
		if err := c.write(c.block); err != nil {
			return 0, err
		}
	}
	c.block++
	return c.copyFile.Write(p)
}

func (c *tappedCopy) Sync() error  { return cmp.Or(c.sync, c.copyFile.Sync()) }
func (c *tappedCopy) Close() error { return cmp.Or(c.copyFile.Close(), c.end) }

// tap hands every file a commit copies into to hand, with its number, before
// anything is written.
func (r *stagedRig) tap(hand func(nth int, c *tappedCopy)) {
	open, nth := r.openCopy, 0
	var mu sync.Mutex
	r.openCopy = func(name string) (copyFile, error) {
		f, err := open(name)
		if err != nil {
			return nil, err
		}
		mu.Lock()
		defer mu.Unlock()
		c := &tappedCopy{copyFile: f}
		hand(nth, c)
		nth++
		return c, nil
	}
}

// atBlock calls do before block number block of copy number nth, whose answer
// is the disk's.
func (r *stagedRig) atBlock(nth, block int, do func() error) {
	r.tap(func(n int, c *tappedCopy) {
		if n == nth {
			c.write = func(b int) error {
				if b == block {
					return do()
				}
				return nil
			}
		}
	})
}

// onRename calls before and after around the rename onto dest, until the test
// ends. An error of before's is the rename's.
func onRename(t *testing.T, dest string, before, after func() error) {
	t.Helper()
	var prev func(src, dst string) error
	prev = atomicwrite.SetRenameFuncForTest(func(src, dst string) error {
		if dst != dest {
			return prev(src, dst)
		}
		if err := before(); err != nil {
			return err
		}
		if err := prev(src, dst); err != nil {
			return err
		}
		return after()
	})
	t.Cleanup(func() { atomicwrite.SetRenameFuncForTest(prev) })
}

// heldCommit is a commit that stands half way through its first copy until
// finish.
type heldCommit struct {
	letGo func()
	ended chan struct{}
	res   *CommitResult
	err   error
}

// finish lets the commit go and answers what it did.
func (h *heldCommit) finish(t *testing.T) (*CommitResult, error) {
	t.Helper()
	h.letGo()
	waitFor(t, "the held commit's end", h.ended)
	return h.res, h.err
}

// commitHeld starts the commit of session sid and comes back once it is held.
// A test that ends early lets it go and waits for it.
func (r *stagedRig) commitHeld(t *testing.T, sid string) *heldCommit {
	t.Helper()
	reached, let := make(chan struct{}), make(chan struct{})
	r.atBlock(0, 1, func() error {
		close(reached)
		<-let
		return nil
	})
	h := &heldCommit{letGo: sync.OnceFunc(func() { close(let) }), ended: make(chan struct{})}
	go func() {
		defer close(h.ended)
		h.res, h.err = r.Commit(sid)
	}()
	t.Cleanup(func() { _, _ = h.finish(t) })
	select {
	case <-reached:
	case <-h.ended:
		t.Fatalf("the commit ended before its copy could be held: %q", reportOf(h.res, h.err))
	case <-time.After(waitLimit):
		t.Fatal("the commit copies nothing")
	}
	return h
}

// beside runs do on a goroutine while h is held, and answers what waits for it.
// A test that ends early lets the commit go first, which do may wait for.
func (h *heldCommit) beside(t *testing.T, do func()) (join func()) {
	t.Helper()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		do()
	}()
	t.Cleanup(func() {
		h.letGo()
		waitFor(t, "what ran beside the held commit", ended)
	})
	return func() {
		t.Helper()
		waitFor(t, "what runs beside the held commit", ended)
	}
}

const waitLimit = 30 * time.Second

func waitFor(t *testing.T, what string, ended <-chan struct{}) {
	t.Helper()
	select {
	case <-ended:
	case <-time.After(waitLimit):
		t.Fatalf("%s: nothing after %v", what, waitLimit)
	}
}

// waitedFor is whether somebody has key of k and another waits for it.
func waitedFor(k *keyedLocks, key string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	e := k.m[key]
	return e != nil && e.refs == 2
}

// waitForWaiter waits until somebody has key of k and another waits for it.
func waitForWaiter(t *testing.T, k *keyedLocks, key string) {
	t.Helper()
	for end := time.Now().Add(waitLimit); !waitedFor(k, key); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("nobody waits for %q", key)
		}
	}
}

// reportOf is a commit's answer, a line a file: its outcome, its path and its
// reason.
func reportOf(res *CommitResult, err error) []string {
	if err != nil {
		return []string{"refused: " + err.Error()}
	}
	var out []string
	for _, o := range res.Outcomes {
		out = append(out, strings.TrimSuffix(o.Status+" "+o.Path+": "+o.Reason, ": "))
	}
	return out
}

// photograph copies the libraries and the staging folder as they are now, which
// is what a bridge killed now leaves, and answers what puts them back.
func (r *stagedRig) photograph(t *testing.T) (putBack func()) {
	t.Helper()
	kept, dirs := t.TempDir(), append(slices.Clone(r.roots), r.staging)
	copyTree := func(to, from string) {
		if err := os.CopyFS(to, os.DirFS(from)); err != nil {
			t.Fatal(err)
		}
	}
	for i, dir := range dirs {
		copyTree(filepath.Join(kept, strconv.Itoa(i)), dir)
	}
	return func() {
		for i, dir := range dirs {
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}
			copyTree(dir, filepath.Join(kept, strconv.Itoa(i)))
		}
	}
}

// wav is a WAV file of n bytes of 16-bit stereo at 44.1 kHz.
func wav(seed, n int) []byte {
	head := binary.LittleEndian.AppendUint32([]byte("RIFF"), uint32(36+n))
	head = append(head, "WAVEfmt "...)
	for _, v := range []uint32{16, 1 | 2<<16, 44100, 176400, 4 | 16<<16} {
		head = binary.LittleEndian.AppendUint32(head, v)
	}
	head = binary.LittleEndian.AppendUint32(append(head, "data"...), uint32(n))
	return append(head, pattern(seed, n)...)
}

// scannedSizes runs a real scan of root and answers the size of every track it
// indexed.
func scannedSizes(t *testing.T, root string) map[string]int64 {
	t.Helper()
	store, err := manifest.OpenStore(filepath.Join(t.TempDir(), "bridge.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	if _, err := manifest.NewScanner([]string{root}, store, t.TempDir()).Scan(t.Context()); err != nil {
		t.Fatal(err)
	}
	tracks, err := store.ListTracks(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]int64{}
	for _, tr := range tracks {
		out[tr.Path] = tr.Size
	}
	return out
}

// TestNobodySeesAHalfCopiedFile: while a file is copied in, whoever opens its
// place in the library gets the file that was there, or none, and a real scan
// indexes the same; the copy is one hidden file beside the upload's mark, in the
// library's own staging folder. Once the commit is over both see the whole file.
func TestNobodySeesAHalfCopiedFile(t *testing.T) {
	song := wav(1, copied)
	for _, tc := range []struct {
		name string
		old  []byte
	}{
		{"where there was none", nil},
		{"in the place of another", wav(2, 5000)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStagedRig(t, 1)
			root := r.roots[0]
			dest, library := filepath.Join(root, "Album", "01.wav"), []string{StagingDirName}
			indexed := map[string]int64{}
			if tc.old != nil {
				putFile(t, dest, tc.old)
				indexed["Album/01.wav"] = int64(len(tc.old))
				library = append(library, "Album", "Album/01.wav")
			}
			s := r.staged(t, CreateOptions{Overwrite: tc.old != nil}, upFile{"Album/01.wav", song})
			held := r.commitHeld(t, s.ID)

			if tc.old != nil {
				wantFile(t, dest, tc.old)
			} else if _, err := os.Stat(dest); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("half way through the copy the file is there (%v)", err)
			}
			if got := scannedSizes(t, root); !maps.Equal(got, indexed) {
				t.Errorf("a scan half way through the copy indexes %v, want %v", got, indexed)
			}
			var hidden []string
			rest := slices.DeleteFunc(treeOf(t, root), func(rel string) bool {
				if !strings.HasPrefix(rel, StagingDirName+"/.") {
					return false
				}
				hidden = append(hidden, rel)
				return true
			})
			wantLines(t, "the library but for the copy", rest, library)
			if len(hidden) != 2 || !slices.Contains(hidden, markOf(s.ID)) {
				t.Errorf("the hidden files are %q, want the upload's mark and one copy", hidden)
			}

			wantLines(t, "the commit", reportOf(held.finish(t)), []string{"committed Album/01.wav"})
			wantFile(t, dest, song)
			if got, want := scannedSizes(t, root), map[string]int64{"Album/01.wav": int64(len(song))}; !maps.Equal(got, want) {
				t.Errorf("a scan after the commit indexes %v, want %v", got, want)
			}
		})
	}
}

// TestACopyThatFailsLeavesTheLibraryAsItWas: whatever fails between the first
// byte of a copy and its rename, the file that was there stays, nothing of the
// copy does, the session's other file lands, and the outcome says what failed
// and names no path. The upload stays, the staged file with it
// (TestAFileThatCannotBeAddedKeepsTheUpload has its next commit).
func TestACopyThatFailsLeavesTheLibraryAsItWas(t *testing.T) {
	disk := func(op string, err error) error {
		return &fs.PathError{Op: op, Path: "/a/path/on/this/host", Err: err}
	}
	first := func(r *stagedRig, spoil func(c *tappedCopy)) {
		r.tap(func(nth int, c *tappedCopy) {
			if nth == 0 {
				spoil(c)
			}
		})
	}
	rename := func(t *testing.T, dest string, err error) {
		onRename(t, dest, func() error {
			return &os.LinkError{Op: "rename", Old: "/a/path/on/this/host", New: dest, Err: err}
		}, func() error { return nil })
	}
	for _, tc := range []struct {
		name   string
		spoil  func(t *testing.T, r *stagedRig, dest string)
		reason string
	}{
		{"a write fails half way", func(_ *testing.T, r *stagedRig, _ string) {
			r.atBlock(0, 1, func() error { return disk("write", syscall.EIO) })
		}, "write: " + syscall.EIO.Error()},
		{"the disk is full half way", func(_ *testing.T, r *stagedRig, _ string) {
			r.atBlock(0, 1, func() error { return disk("write", syscall.ENOSPC) })
		}, "write: " + syscall.ENOSPC.Error()},
		{"the sync fails", func(_ *testing.T, r *stagedRig, _ string) {
			first(r, func(c *tappedCopy) { c.sync = disk("sync", syscall.EIO) })
		}, "sync: " + syscall.EIO.Error()},
		{"the close fails", func(_ *testing.T, r *stagedRig, _ string) {
			first(r, func(c *tappedCopy) { c.end = disk("close", syscall.EIO) })
		}, "close: " + syscall.EIO.Error()},
		{"the copy cannot be made", func(_ *testing.T, r *stagedRig, _ string) {
			open, asked := r.openCopy, false
			r.openCopy = func(name string) (copyFile, error) {
				if !asked {
					asked = true
					return nil, disk("open", syscall.EACCES)
				}
				return open(name)
			}
		}, "open: " + syscall.EACCES.Error()},
		{"the rename is refused", func(t *testing.T, _ *stagedRig, dest string) {
			rename(t, dest, syscall.EACCES)
		}, "rename: " + syscall.EACCES.Error()},
		{"the destination is on another disk than its library", func(t *testing.T, _ *stagedRig, dest string) {
			rename(t, dest, syscall.EXDEV)
		}, "the destination is on another disk than its library folder"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStagedRig(t, 1)
			root := r.roots[0]
			dest, old, next := filepath.Join(root, "Album", "01.flac"), []byte("the file that was here"), pattern(2, 3000)
			putFile(t, dest, old)
			s := r.staged(t, CreateOptions{Overwrite: true}, upFile{"Album/01.flac", pattern(1, copied)}, upFile{"Album/02.flac", next})
			left := r.inStaging(t, s, "Album/02.flac")
			tc.spoil(t, r, dest)

			wantLines(t, "the commit", reportOf(r.Commit(s.ID)), []string{"failed Album/01.flac: " + tc.reason, "committed Album/02.flac"})
			wantFile(t, dest, old)
			wantFile(t, filepath.Join(root, "Album", "02.flac"), next)
			wantLines(t, "the library", treeOf(t, root), []string{StagingDirName, markOf(s.ID), "Album", "Album/01.flac", "Album/02.flac"})
			wantLines(t, "what is staged", r.inStaging(t, s), left)
			wantLines(t, "the upload", sentOf(r.kept(t, s.ID)), []string{"Album/01.flac 2097169/2097169 whole", "Album/02.flac 3000/3000 whole"})
		})
	}
}

// TestAStagedFileChangedAfterItsUploadIsNotCopiedIn: a staged file that is no
// longer what was uploaded, by a bit, by its length or because it is gone, is
// refused, and the library stays as it was before the upload. Its bytes are of no
// use to a second try, so the file starts over at its first byte, and lands once
// it was sent again.
func TestAStagedFileChangedAfterItsUploadIsNotCopiedIn(t *testing.T) {
	song := pattern(1, copied)
	flipped := bytes.Clone(song)
	flipped[len(song)/2] ^= 1
	for _, tc := range []struct {
		name   string
		now    []byte
		reason string
	}{
		{"by one bit", flipped, copyChanged},
		{"a byte longer", append(bytes.Clone(song), 0), copyChanged},
		{"a byte shorter", song[:len(song)-1], copyChanged},
		{"gone", nil, copyGone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStagedRig(t, 1)
			root := r.roots[0]
			dest, old := filepath.Join(root, "Album", "01.flac"), []byte("the file that was here")
			putFile(t, dest, old)
			s := r.staged(t, CreateOptions{Overwrite: true}, upFile{"Album/01.flac", song})
			part := r.partPath(root, s.ID, s.Files[0].ID)
			if tc.now != nil {
				putFile(t, part, tc.now)
			} else if err := os.Remove(part); err != nil {
				t.Fatal(err)
			}

			wantLines(t, "the commit", reportOf(r.Commit(s.ID)), []string{"failed Album/01.flac: " + tc.reason})
			wantFile(t, dest, old)
			wantLines(t, "the library", treeOf(t, root), []string{StagingDirName, markOf(s.ID), "Album", "Album/01.flac"})
			wantLines(t, "the upload after it", sentOf(r.kept(t, s.ID)), []string{"Album/01.flac 0/2097169"})

			writeAll(t, r.Manager, s.ID, s.Files[0].ID, song, copied)
			wantFile(t, dest, old)
			wantLines(t, "the commit once it was sent again", reportOf(r.Commit(s.ID)), []string{"committed Album/01.flac"})
			wantFile(t, dest, song)
		})
	}
}

// countedCopy counts how often a disk is made to take what was copied.
type countedCopy struct {
	copyFile
	syncs *int
}

func (c countedCopy) Sync() error {
	*c.syncs++
	return c.copyFile.Sync()
}

// TestACopyThatFailedIsNotSynced: a copy in which a write failed, or whose bytes
// are not what was uploaded, is closed and removed. The disk is not made to take
// it first, which with a large file on a slow disk holds the commit for nothing.
func TestACopyThatFailedIsNotSynced(t *testing.T) {
	for _, tc := range []struct {
		name  string
		write error  // the disk's answer to a write
		part  []byte // what is staged at the commit, nil for what was uploaded
	}{
		{"a write fails", syscall.EIO, nil},
		{"the staged file has changed", nil, pattern(3, 5000)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStagedRig(t, 1)
			s := r.staged(t, CreateOptions{}, upFile{"01.flac", pattern(1, 5000)}, upFile{"02.flac", pattern(2, 5000)})
			if tc.part != nil {
				putFile(t, r.partPath(r.roots[0], s.ID, fileID(t, s, "01.flac")), tc.part)
			}
			syncs := 0
			r.tap(func(nth int, c *tappedCopy) {
				c.copyFile = countedCopy{c.copyFile, &syncs}
				if nth == 0 {
					c.write = func(int) error { return tc.write }
				}
			})
			res, err := r.Commit(s.ID)
			if err != nil || res.Failed != 1 || res.Committed != 1 {
				t.Fatalf("the commit: %q, want the first file failed and the second in the library", reportOf(res, err))
			}
			if syncs != 1 {
				t.Errorf("%d copies were synced, want the second file's alone", syncs)
			}
		})
	}
}

// TestAKilledCommitIsFinishedByTheNext: a bridge killed anywhere in a commit
// leaves the staged file, or the file in the library, or both. The next start's
// sweep clears what is left of the copy, not the upload's mark, and a second
// commit lands what had not landed and neither damages nor removes what had,
// whether or not the upload overwrites.
func TestAKilledCommitIsFinishedByTheNext(t *testing.T) {
	const there = "skipped Album/01.flac: a file already exists at this path"
	song, next, old := pattern(1, copied), pattern(2, 3000), []byte("the file that was here")
	nothing := func() error { return nil }
	for _, tc := range []struct {
		name      string
		at        func(t *testing.T, r *stagedRig, dest string, kill func() error)
		landed    bool // the first file is in the library at the kill
		overwrite bool
		first     string // what a second commit says of it
	}{
		{"half way through a copy", func(_ *testing.T, r *stagedRig, _ string, kill func() error) {
			r.atBlock(0, 1, kill)
		}, false, false, "committed Album/01.flac"},
		{"half way through a copy, overwriting", func(_ *testing.T, r *stagedRig, _ string, kill func() error) {
			r.atBlock(0, 1, kill)
		}, false, true, "committed Album/01.flac"},
		{"just before the rename", func(t *testing.T, _ *stagedRig, dest string, kill func() error) {
			onRename(t, dest, kill, nothing)
		}, false, false, "committed Album/01.flac"},
		{"just before the rename, overwriting", func(t *testing.T, _ *stagedRig, dest string, kill func() error) {
			onRename(t, dest, kill, nothing)
		}, false, true, "committed Album/01.flac"},
		{"right after the rename", func(t *testing.T, _ *stagedRig, dest string, kill func() error) {
			onRename(t, dest, nothing, kill)
		}, true, false, there},
		{"right after the rename, overwriting", func(t *testing.T, _ *stagedRig, dest string, kill func() error) {
			onRename(t, dest, nothing, kill)
		}, true, true, "committed Album/01.flac"},
		{"between two files", func(_ *testing.T, r *stagedRig, _ string, kill func() error) {
			r.atBlock(1, 0, kill)
		}, true, false, there},
		{"between two files, overwriting", func(_ *testing.T, r *stagedRig, _ string, kill func() error) {
			r.atBlock(1, 0, kill)
		}, true, true, "skipped Album/01.flac: it is in the library already"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStagedRig(t, 1)
			root := r.roots[0]
			dest := filepath.Join(root, "Album", "01.flac")
			if tc.overwrite {
				putFile(t, dest, old)
			}
			s := r.staged(t, CreateOptions{Overwrite: tc.overwrite}, upFile{"Album/01.flac", song}, upFile{"Album/02.flac", next})
			putBack := func() { t.Fatal("the commit never came to where the bridge is killed") }
			tc.at(t, r, dest, func() error {
				putBack = r.photograph(t)
				return nil
			})
			wantLines(t, "the commit that is not killed", reportOf(r.Commit(s.ID)), []string{"committed Album/01.flac", "committed Album/02.flac"})
			putBack()

			r.restart()
			if n, err := r.Sweep(); n != 0 || err != nil {
				t.Errorf("the next start's sweep removed %d sessions (%v), want none", n, err)
			}
			wantLines(t, "the library's staging folder after it", treeOf(t, filepath.Join(root, StagingDirName)), []string{filepath.Base(markOf(s.ID))})
			switch {
			case tc.landed:
				wantFile(t, dest, song)
			case tc.overwrite:
				wantFile(t, dest, old)
			}
			wantLines(t, "the second commit", reportOf(r.Commit(s.ID)), []string{tc.first, "committed Album/02.flac"})
			wantFile(t, dest, song)
			wantFile(t, filepath.Join(root, "Album", "02.flac"), next)
			wantLines(t, "the library", treeOf(t, root), []string{StagingDirName, "Album", "Album/01.flac", "Album/02.flac"})
			wantLines(t, "the staging folder", treeOf(t, r.staging), []string{filepath.Base(r.partOf(root))})
		})
	}
}

// TestTheSweepLeavesARunningCommitAlone: a sweep that runs while a commit
// copies, past the age at which its session goes, removes neither the session
// nor the copy, and the commit lands. Another expired session goes, and a file
// a crash left in the library's staging folder goes with the next sweep.
func TestTheSweepLeavesARunningCommitAlone(t *testing.T) {
	now := time.Now()
	r := newStagedRig(t, 2, WithClock(func() time.Time { return now }))
	root, song := r.roots[0], pattern(1, copied)
	s := r.staged(t, CreateOptions{}, upFile{"Album/01.flac", song})
	idle := r.staged(t, CreateOptions{Root: r.roots[1]}, upFile{"02.flac", []byte("audio")})
	debris := filepath.Join(root, StagingDirName, ".left.tmp")
	putFile(t, debris, []byte("half a file"))
	now = now.Add(8 * 24 * time.Hour)

	held := r.commitHeld(t, s.ID)
	during := append(treeOf(t, root), treeOf(t, r.partOf(root))...)
	if n, err := r.Sweep(); n != 1 || err != nil {
		t.Errorf("the sweep removed %d sessions (%v), want the one nobody commits", n, err)
	}
	if _, err := r.Get(idle.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("the session nobody commits: %v, want %v", err, ErrNotFound)
	}
	wantLines(t, "what the commit works with, after the sweep", append(treeOf(t, root), treeOf(t, r.partOf(root))...), during)
	wantLines(t, "the commit", reportOf(held.finish(t)), []string{"committed Album/01.flac"})
	wantFile(t, filepath.Join(root, "Album", "01.flac"), song)

	if _, err := r.Sweep(); err != nil {
		t.Error(err)
	}
	wantLines(t, "the library after the next sweep", treeOf(t, root), []string{StagingDirName, "Album", "Album/01.flac"})
}

// TestAnAbandonIsRefusedWhileTheCommitRuns: an abandon of a session whose files
// are being copied in is refused with ErrCommitRunning and removes nothing; one
// of another session is not.
func TestAnAbandonIsRefusedWhileTheCommitRuns(t *testing.T) {
	r := newStagedRig(t, 1)
	song := pattern(1, copied)
	s := r.staged(t, CreateOptions{}, upFile{"01.flac", song})
	other := r.staged(t, CreateOptions{}, upFile{"02.flac", []byte("audio")})
	held := r.commitHeld(t, s.ID)
	if err := r.Abandon(s.ID); !errors.Is(err, ErrCommitRunning) {
		t.Errorf("abandon: %v, want %v", err, ErrCommitRunning)
	}
	if err := r.Abandon(other.ID); err != nil {
		t.Errorf("another session's abandon: %v", err)
	}
	wantLines(t, "the commit", reportOf(held.finish(t)), []string{"committed 01.flac"})
	wantFile(t, filepath.Join(r.roots[0], "01.flac"), song)
	if err := r.Abandon(s.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("abandon after the commit: %v, want %v", err, ErrNotFound)
	}
}

// TestASecondCommitWaitsForTheFirst: a second commit of a session waits until
// the first is over and then finds no session. The file is the first's, whole.
func TestASecondCommitWaitsForTheFirst(t *testing.T) {
	r := newStagedRig(t, 1)
	song := pattern(1, copied)
	s := r.staged(t, CreateOptions{Overwrite: true}, upFile{"01.flac", song})
	held := r.commitHeld(t, s.ID)
	var second []string
	join := held.beside(t, func() { second = reportOf(r.Commit(s.ID)) })
	waitForWaiter(t, r.commits, s.ID)
	wantLines(t, "the first commit", reportOf(held.finish(t)), []string{"committed 01.flac"})
	join()
	wantLines(t, "the second", second, []string{"refused: " + ErrNotFound.Error()})
	wantFile(t, filepath.Join(r.roots[0], "01.flac"), song)
}

// TestTwoStagedUploadsToOnePathLandOne: of two sessions that commit to one path
// at a time, the second waits for the first one's copy and is then skipped.
func TestTwoStagedUploadsToOnePathLandOne(t *testing.T) {
	r := newStagedRig(t, 1)
	dest, song := filepath.Join(r.roots[0], "Album", "01.flac"), pattern(1, copied)
	first := r.staged(t, CreateOptions{}, upFile{"Album/01.flac", song})
	second := r.staged(t, CreateOptions{}, upFile{"Album/01.flac", pattern(2, copied)})
	held := r.commitHeld(t, first.ID)
	var report []string
	join := held.beside(t, func() { report = reportOf(r.Commit(second.ID)) })
	waitForWaiter(t, r.destLocks, destLockKey(dest))
	wantLines(t, "the first", reportOf(held.finish(t)), []string{"committed Album/01.flac"})
	join()
	wantLines(t, "the second", report, []string{"skipped Album/01.flac: a file already exists at this path"})
	wantFile(t, dest, song)
}

// TestChunksGoOnBesideARunningCommit: while one file is copied in, a chunk of
// another file of the same session, and one of another session, are taken.
func TestChunksGoOnBesideARunningCommit(t *testing.T) {
	r := newStagedRig(t, 1)
	s := mustCreate(t, r.Manager, []FileDecl{{Path: "01.flac", Size: copied}, {Path: "02.flac", Size: 1}}, CreateOptions{})
	writeAll(t, r.Manager, s.ID, s.Files[0].ID, pattern(1, copied), copied)
	other := mustCreate(t, r.Manager, []FileDecl{{Path: "03.flac", Size: 1}}, CreateOptions{})
	held := r.commitHeld(t, s.ID)
	var errs [2]error
	join := held.beside(t, func() {
		_, errs[0] = r.WriteChunk(s.ID, s.Files[1].ID, 0, strings.NewReader("x"), nil, 0)
		_, errs[1] = r.WriteChunk(other.ID, other.Files[0].ID, 0, strings.NewReader("x"), nil, 0)
	})
	join()
	if errs[0] != nil || errs[1] != nil {
		t.Errorf("a chunk beside a commit: %v, %v", errs[0], errs[1])
	}
	wantLines(t, "the commit", reportOf(held.finish(t)), []string{"committed 01.flac", "committed 02.flac"})
	wantLines(t, "the other session's", reportOf(r.Commit(other.ID)), []string{"committed 03.flac"})
}

// TestAFileThatComesDuringTheCopyIsKept: a file that somebody else puts at the
// destination while the upload is copied is not replaced unless the upload
// overwrites, which is skipped as it is for a file that was there before. Where
// the destination cannot be looked at, the upload fails, replaces nothing and
// stays.
func TestAFileThatComesDuringTheCopyIsKept(t *testing.T) {
	theirs, song := []byte("somebody else's file"), pattern(1, copied)
	for _, tc := range []struct {
		name      string
		overwrite bool
		blind     bool // the second look at the destination fails
		want      string
		file      []byte
	}{
		{"skipping what is there", false, false, "skipped 01.flac: a file came to this path during the copy", theirs},
		{"overwriting", true, false, "committed 01.flac", song},
		{"unable to look", false, true, "failed 01.flac: could not check whether a file is already at this path: " + syscall.EIO.Error(), theirs},
	} {
		t.Run(tc.name, func(t *testing.T) {
			looks := 0
			r := newStagedRig(t, 1, WithDestStat(func(path string) (os.FileInfo, error) {
				if looks++; tc.blind && looks == 2 {
					return fsutil.StatIOFault(path)
				}
				return os.Stat(path)
			}))
			dest := filepath.Join(r.roots[0], "01.flac")
			s := r.staged(t, CreateOptions{Overwrite: tc.overwrite}, upFile{"01.flac", song})
			held := r.commitHeld(t, s.ID)
			putFile(t, dest, theirs)
			wantLines(t, "the commit", reportOf(held.finish(t)), []string{tc.want})
			wantFile(t, dest, tc.file)
			library := []string{StagingDirName, "01.flac"}
			if tc.blind {
				library = []string{StagingDirName, markOf(s.ID), "01.flac"}
				wantLines(t, "the upload", sentOf(r.kept(t, s.ID)), []string{"01.flac 2097169/2097169 whole"})
			}
			wantLines(t, "the library", treeOf(t, r.roots[0]), library)
		})
	}
}

// TestACommitWaitsForItsLibraryToComeBack: with the library's volume away its
// upload goes on, in the staging folder; a new session and a commit are refused
// whole, nothing is written where the volume was, and the session stays; and
// the commit lands every file once the volume is back.
func TestACommitWaitsForItsLibraryToComeBack(t *testing.T) {
	notMounted, away := errors.New("the library is not mounted"), false
	var r *stagedRig
	r = newStagedRig(t, 1, WithRootGuard(func(paths []string) error {
		for _, p := range paths {
			if away && strings.HasPrefix(p, r.roots[0]) {
				return notMounted
			}
		}
		return nil
	}))
	root, song := r.roots[0], pattern(1, 5000)
	s := mustCreate(t, r.Manager, []FileDecl{{Path: "Album/01.flac", Size: 5000}}, CreateOptions{})
	mustChunk(t, r.Manager, s.ID, s.Files[0].ID, 0, song[:2000])
	before := treeOf(t, root)

	away = true
	mustChunk(t, r.Manager, s.ID, s.Files[0].ID, 2000, song[2000:])
	if _, err := r.Create([]FileDecl{{Path: "02.flac", Size: 1}}, CreateOptions{}); !errors.Is(err, notMounted) {
		t.Errorf("a create: %v, want %v", err, notMounted)
	}
	if _, err := r.Commit(s.ID); !errors.Is(err, notMounted) {
		t.Errorf("the commit: %v, want %v", err, notMounted)
	}
	wantLines(t, "where the library was", treeOf(t, root), before)
	if back, err := r.Get(s.ID); err != nil || !back.Files[0].Complete {
		t.Errorf("the session after a refused commit: %+v, %v, want it whole", back, err)
	}

	away = false
	wantLines(t, "the commit once it is back", reportOf(r.Commit(s.ID)), []string{"committed Album/01.flac"})
	wantFile(t, filepath.Join(root, "Album", "01.flac"), song)
}

// TestAFileIsNotCopiedToWhereItsLibraryWas: a commit that copies can take long
// enough for the library's volume to go away between two of its files. Each
// file asks for its library again before its copy, so the next one fails, in
// words that name no path, and nothing is written on the bare mount point,
// where the scans would take it for what the library holds. The upload's mark
// goes away with its library, for the sweep to remove once it is old.
func TestAFileIsNotCopiedToWhereItsLibraryWas(t *testing.T) {
	away := false
	var r *stagedRig
	r = newStagedRig(t, 1, WithRootGuard(func([]string) error {
		if away {
			return errors.New(r.roots[0] + " is not mounted")
		}
		return nil
	}))
	root, volume, song := r.roots[0], filepath.Join(t.TempDir(), "volume"), pattern(1, 5000)
	s := r.staged(t, CreateOptions{}, upFile{"Album/01.flac", song}, upFile{"Album/02.flac", pattern(2, 5000)})
	onRename(t, filepath.Join(root, "Album", "01.flac"), func() error { return nil }, func() error {
		away = true
		return cmp.Or(os.Rename(root, volume), os.Mkdir(root, 0o755))
	})

	wantLines(t, "the commit", reportOf(r.Commit(s.ID)), []string{"committed Album/01.flac",
		"failed Album/02.flac: " + guardsAnswer})
	wantLines(t, "the bare mount point", treeOf(t, root), nil)
	wantLines(t, "the library", treeOf(t, volume), []string{StagingDirName, markOf(s.ID), "Album", "Album/01.flac"})
	wantFile(t, filepath.Join(volume, "Album", "01.flac"), song)
}

// TestACopyIsNeverAFileThatIsThere: the file a commit copies into is a new one.
// A name that is taken is refused and what has it stays.
func TestACopyIsNeverAFileThatIsThere(t *testing.T) {
	r := newStagedRig(t, 1)
	taken := filepath.Join(r.roots[0], "taken")
	putFile(t, taken, []byte("mine"))
	if _, err := r.openCopy(taken); !errors.Is(err, fs.ErrExist) {
		t.Errorf("a name that is taken: %v, want %v", err, fs.ErrExist)
	}
	wantFile(t, taken, []byte("mine"))
}

// TestACommitCrossesRealDisks stages on a real second filesystem, where the
// host has one: a rename of the staged file into the library fails there, and
// the commit lands it.
func TestACommitCrossesRealDisks(t *testing.T) {
	root, staging := t.TempDir(), ""
	for _, dir := range []string{"/dev/shm", os.TempDir(), "."} {
		if one, err := transcode.SameVolume(dir, root); one || err != nil {
			continue
		}
		made, err := os.MkdirTemp(dir, ".staging-test-")
		if err != nil {
			continue
		}
		t.Cleanup(func() { _ = os.RemoveAll(made) })
		if one, err := transcode.SameVolume(made, root); !one && err == nil {
			staging = made
			break
		}
	}
	if staging == "" {
		t.Skip("this host has no second filesystem to write to")
	}
	staging, err := filepath.Abs(staging)
	if err != nil {
		t.Fatal(err)
	}
	if err := PrepareStaging(staging); err != nil {
		t.Fatal(err)
	}
	m := NewManager(Config{MinFreeBytes: 1}, func() []string { return []string{root} }, WithStagingDir(staging))
	song := pattern(1, copied)
	s := mustCreate(t, m, []FileDecl{{Path: "Album/01.flac", Size: copied}}, CreateOptions{})
	writeAll(t, m, s.ID, s.Files[0].ID, song, copied)
	part := m.partPath(root, s.ID, s.Files[0].ID)
	if !strings.HasPrefix(part, staging) {
		t.Fatalf("the file is staged at %s, want it under %s", part, staging)
	}
	if err := os.Rename(part, filepath.Join(root, "renamed")); err == nil {
		t.Fatal("a rename crosses these two filesystems, so this test shows nothing")
	}

	wantLines(t, "the commit", reportOf(m.Commit(s.ID)), []string{"committed Album/01.flac"})
	wantFile(t, filepath.Join(root, "Album", "01.flac"), song)
	wantLines(t, "the library", treeOf(t, root), []string{StagingDirName, "Album", "Album/01.flac"})
}
