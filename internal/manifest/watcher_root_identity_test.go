package manifest

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

// Backlog B777: a watched root that stays blind until a restart. fsnotify says
// nothing when the folder at a watched root's path becomes another folder
// while the watch stays where it was: a volume mounted over the bare mount
// point the root was watched on, a volume unmounted and mounted again (kqueue
// keeps its watches on the old mount's revoked folders), a linked root's link
// repointed. Nor did the start look again at a root whose own watch it could
// not add. The check of the roots' own watches (checkRootWatches) compares the
// identity the root's folder had when its watch was added with the folder at
// its path now, and the start confirms each root's own watch.
//
// The tests that mount a volume are darwin's (watcher_mount_test.go: a disk
// image, hdiutil attach -mountpoint, which needs no privileges there); on
// Linux a mount needs rights the test hosts lack. Here a stand-in answers the
// identity read (identityForTests), so the check's own logic runs on every
// host, and a linked root's link repointed leaves a real stale watch: inotify,
// kqueue and ReadDirectoryChangesW all keep watching the folder the link led
// to, and nothing tells the watcher.

// identityAs stands in for the read of a root folder's identity: it answers
// os.Stat of the folder a root is pointed at, the root itself until a test
// points it elsewhere, as a volume mounted over the root's folder makes the
// root's path another folder; or, while fail is set, that error. It counts
// its reads.
type identityAs struct {
	mu    sync.Mutex
	at    map[string]string
	fail  error
	reads atomic.Int64
}

func (s *identityAs) read(root string) (os.FileInfo, error) {
	s.reads.Add(1)
	s.mu.Lock()
	p, ok := s.at[root]
	fail := s.fail
	s.mu.Unlock()
	if fail != nil {
		return nil, fail
	}
	if !ok {
		p = root
	}
	return os.Stat(p)
}

// point has the identity of root read from folder from now on.
func (s *identityAs) point(root, folder string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.at == nil {
		s.at = make(map[string]string)
	}
	s.at[root] = folder
}

// failWith has every read answer err from now on, or the folder's identity
// again once err is nil.
func (s *identityAs) failWith(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail = err
}

// noteRootWatchesForTests records each root's own watch after a test added
// its tree itself, with the identity its folder has now, as the start records
// one read before its walk, so the check compares it and finds it unchanged.
// Recorded with none, a root's watch would be added again at the next check,
// its identity taken then (takeRootIdentity).
func noteRootWatchesForTests(w *Watcher, roots ...string) {
	for _, root := range roots {
		id, _ := w.rootIdentity(root)
		w.noteRootWatch(root, id, w.watchSet())
	}
}

// rootChecks counts the checks of the roots' own watches
// (afterRootCheckForTests), so a test can let several pass.
type rootChecks struct{ n atomic.Int64 }

func (c *rootChecks) hook() { c.n.Add(1) }

// pass waits until n more checks have run.
func (c *rootChecks) pass(t *testing.T, n int64) {
	t.Helper()
	from := c.n.Load()
	watchWaitUntil(t, func() bool { return c.n.Load() >= from+n }, nil,
		fmt.Sprintf("the check of the roots' own watches did not run %d more times", n))
}

// countScans counts the debounced scans w dispatches.
func countScans(w *Watcher) *atomic.Int64 {
	var n atomic.Int64
	w.afterDispatchHookForTests = func() { n.Add(1) }
	return &n
}

// waitForRow waits until the store holds rel's row, and fails with msg when the
// wait gives up.
func waitForRow(t *testing.T, store *Store, rel, msg string) {
	t.Helper()
	watchWaitUntil(t, func() bool {
		got, _ := store.GetTrack(context.Background(), rel)
		return got != nil
	}, nil, msg)
}

// repoint points the link at to in one step, a new link renamed over it, as
// a remount or a link repointed puts another folder at a root's path.
func repoint(t *testing.T, link, to string) {
	t.Helper()
	next := link + ".next"
	if err := os.Symlink(to, next); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, link); err != nil {
		t.Fatal(err)
	}
}

// linkedRootFixture is a library root that is a link to the folder a volume is
// mounted at (first), indexed while it led there, with another copy of the
// volume's tree (again) for a remount to put at the root's path and an empty
// folder (bare) for an unmount to leave there, and a watcher over it that has
// not started.
type linkedRootFixture struct {
	root, first, again, bare string
	store                    *Store
	w                        *Watcher
}

func newLinkedRootFixture(t *testing.T, debounce time.Duration) *linkedRootFixture {
	t.Helper()
	if runtime.GOOS == "windows" {
		// repoint renames a new link over the root's, which Windows refuses
		// for a directory symlink (B777's round 2): a host that can make
		// symbolic links would stop every test of this fixture there.
		t.Skip("Windows refuses to rename a directory symlink over another, which repoint does")
	}
	dir := t.TempDir()
	f := &linkedRootFixture{
		root:  filepath.Join(dir, "music"),
		first: filepath.Join(dir, "first"),
		again: filepath.Join(dir, "again"),
		bare:  filepath.Join(dir, "bare"),
	}
	writeTracks(t, filepath.Join(f.first, filepath.FromSlash(lateMountTrack)), filepath.Join(f.again, filepath.FromSlash(lateMountTrack)))
	if err := os.Mkdir(f.bare, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(f.first, f.root); err != nil {
		t.Skipf("this host cannot make a symbolic link: %v", err)
	}
	f.store = openStoreIn(t, dir)
	scanner := NewScanner([]string{f.root}, f.store, "")
	if _, err := scanner.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	mustHoldRows(t, f.store, lateMountTrack)
	w, err := NewWatcher(scanner, debounce)
	if err != nil {
		t.Fatal(err)
	}
	w.recheckFirst, w.recheckMax, w.rootCheckEvery = 20*time.Millisecond, 100*time.Millisecond, 20*time.Millisecond
	f.w = w
	return f
}

// hooks returns the roots the watcher holds and the ones it watches again.
func (f *linkedRootFixture) hooks() (held, resumed <-chan string) {
	h, r := make(chan string, 8), make(chan string, 8)
	f.w.afterHoldForTests = func(root string) { h <- root }
	f.w.afterResumeForTests = func(root string) { r <- root }
	return h, r
}

// TestARootsIdentityIsTheFolderAtItsPathWhenItIsRead: the identity the
// watcher records is of the folder at the root's path when it is read, never
// of whatever folder the path names when it is first compared. Windows'
// os.Stat of a plain folder keeps its path and reads the folder's file ID only
// when os.SameFile first asks, so an identity taken before a walk would be of
// the folder there after it, the order B777 depends on lost; elsewhere the
// stat's device and inode are the identity already. Red on Windows alone
// without the read's own comparison (rootIdentity).
func TestARootsIdentityIsTheFolderAtItsPathWhenItIsRead(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "music")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	w, err := NewWatcher(NewScanner([]string{root}, openStoreIn(t, dir), ""), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.w.Close() })
	was, err := w.rootIdentity(root)
	if err != nil {
		t.Fatal(err)
	}
	// Another folder put at the path, as a mount or a repointed link puts one.
	if err := os.Rename(root, filepath.Join(dir, "was")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	now, err := os.Stat(root)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(was, now) {
		t.Error("the identity read before another folder was put at the root's path is that folder's")
	}
}

// TestTheWatcherWatchesAgainARootWhoseFolderIsNoLongerTheOneItWatches pins the
// check's comparison (B777 item 1): a root watched while its path was one
// folder, whose path is another folder now (a volume mounted over the bare
// mount point it was watched on), is looked at again and watched where it is
// now, with a scan; once, for one change; and again for a later one, since
// watching it again recorded the folder it watched then. The identity read is
// a stand-in, so the comparison runs on every host.
func TestTheWatcherWatchesAgainARootWhoseFolderIsNoLongerTheOneItWatches(t *testing.T) {
	f := newLateMountFixture(t)
	ids := &identityAs{}
	checks := &rootChecks{}
	f.w.identityForTests = ids.read
	f.w.afterRootCheckForTests = checks.hook
	scans := countScans(f.w)
	rec := loggingtest.Record(t)
	startWatcher(t, f.w)
	checks.pass(t, 3)
	if got := rec.Lines(msgWatchRootReplaced); len(got) != 0 {
		t.Fatalf("premise: the watcher watched a root again before its folder changed:\n%v", got)
	}

	// As a volume mounted over the folder the root's watch was added on.
	ids.point(f.root, f.volume)
	watchWaitUntil(t, func() bool { return len(rec.Lines(msgWatchRootReplaced)) > 0 }, nil,
		"the watcher never looked again at a root whose path is another folder than the one its watch was added on")
	watchWaitUntil(t, func() bool { return scans.Load() > 0 }, nil, "the watcher asked for no scan of the root it watched again")
	checks.pass(t, 5)
	if got := rec.Lines(msgWatchRootReplaced); len(got) != 1 {
		t.Errorf("the watcher watched the root again %d times for one change of its folder, want once:\n%v", len(got), got)
	}

	// A later change is seen too.
	ids.point(f.root, t.TempDir())
	watchWaitUntil(t, func() bool { return len(rec.Lines(msgWatchRootReplaced)) > 1 }, nil,
		"the watcher never looked again at the root's second change of folder: watching it again kept the first folder's identity")
	f.mustHold(t, lateMountTrack)
}

// TestTheWatcherAddsARootsWatchAgainWhenItsFolderChangedWhileTheWatchWasAdded
// pins the order (B777 item 1): the identity is taken before the root's watch
// is added and read again after, and where they differ the watch is added
// again. Taken once the walks are done, it would be the folder at the path
// then, which a volume mounted as the watch was added makes the mounted one,
// recorded against a watch on the folder it covers: the two compare equal from
// then on, and the root stays blind. Here the stand-in's folder changes as the
// root's own Add is made.
func TestTheWatcherAddsARootsWatchAgainWhenItsFolderChangedWhileTheWatchWasAdded(t *testing.T) {
	f := newLateMountFixture(t)
	ids := &identityAs{}
	checks := &rootChecks{}
	f.w.identityForTests = ids.read
	f.w.afterRootCheckForTests = checks.hook
	var rootAdds atomic.Int64
	f.w.addForTests = func(path string) error {
		if filepath.Clean(path) == filepath.Clean(f.root) && rootAdds.Add(1) == 1 {
			ids.point(f.root, f.volume)
		}
		return nil
	}
	rec := loggingtest.Record(t)
	startWatcher(t, f.w)
	if n := rootAdds.Load(); n != 2 {
		t.Fatalf("the root's own watch was added %d time(s) at the start, want twice: the folder at its path "+
			"changed while its watch was added, so that watch may be on the folder that was there", n)
	}
	checks.pass(t, 5)
	if n := rootAdds.Load(); n != 2 {
		t.Errorf("the root's own watch was added %d times, want twice: the second watch is on the folder at its path, and nothing changed since", n)
	}
	if got := rec.Lines(msgWatchRootReplaced); len(got) != 1 {
		t.Errorf("the watcher said %d times that it watched the root again, want once:\n%v", len(got), got)
	}
}

// TestTheWatcherWatchesALinkedRootAgainWhereItsLinkLeadsNow: a linked root's
// link repointed leaves every watch on the folder it led to, and nothing tells
// the watcher (B777 item 1, with no stand-in: the watch is stale on every
// platform). The root is watched again where it leads now, and a file written
// there reaches the manifest.
func TestTheWatcherWatchesALinkedRootAgainWhereItsLinkLeadsNow(t *testing.T) {
	f := newLinkedRootFixture(t, 50*time.Millisecond)
	rec := loggingtest.Record(t)
	startWatcher(t, f.w)
	repoint(t, f.root, f.again)
	writeTracks(t, filepath.Join(f.again, "Artist", "Album", "02.flac"))
	waitForRow(t, f.store, "Artist/Album/02.flac", "a file written where the root's link leads now never reached the manifest")
	if got := rec.Lines(msgWatchRootReplaced); len(got) != 1 {
		t.Errorf("the watcher said %d times that it watched the root again, want once:\n%v", len(got), got)
	}
	mustHoldRows(t, f.store, lateMountTrack)
}

// TestTheWatcherWatchesARootRemountedInsideTheDebounceOfItsResume (B777 item
// 3): a root held while its volume was away is watched again once it is
// mounted (resumeRoot), with a scan; the volume is unmounted and mounted again
// before that scan's debounce runs out, so no look ever finds the root away,
// and the scan reads the volume as it is mounted now. The watches the resume
// added are on the first mount. A file written after the scan is picked up,
// because the check finds the root's path another folder than the one its
// watch was added on. The volume's mounts are folders a link leads to, here,
// for every host; watcher_mount_test.go remounts a disk image.
func TestTheWatcherWatchesARootRemountedInsideTheDebounceOfItsResume(t *testing.T) {
	f := newLinkedRootFixture(t, 300*time.Millisecond)
	repoint(t, f.root, f.bare)
	mustReadAsNotMounted(t, f.w.scanner, f.root)
	held, resumed := f.hooks()
	scans := countScans(f.w)
	startWatcher(t, f.w)
	waitForRoot(t, held, "the watcher never held a root whose volume is away")
	repoint(t, f.root, f.first)
	waitForRoot(t, resumed, "the watcher never watched the root again once its volume was mounted")
	repoint(t, f.root, f.bare)
	repoint(t, f.root, f.again)
	watchWaitUntil(t, func() bool { return scans.Load() > 0 }, nil, "the scan the resume asked for never ran")
	writeTracks(t, filepath.Join(f.again, "Artist", "Album", "02.flac"))
	waitForRow(t, f.store, "Artist/Album/02.flac",
		"a file written on the volume mounted again inside the debounce of the resume's scan never reached the manifest")
	mustHoldRows(t, f.store, lateMountTrack)
}

// TestAVolumeAwayForSeveralChecksIsHeldWithNoScanPerCheck (B777 item 1): a
// root whose path is found another folder by the check, and that reads as a
// volume not mounted, goes to the hold, as holdAbsentRoots holds one, never
// looked at again and watched again at every check for as long as the volume
// is away: ten checks pass with no scan, no watch added again and one hold.
// Once the volume is back, the hold's retry watches it again.
func TestAVolumeAwayForSeveralChecksIsHeldWithNoScanPerCheck(t *testing.T) {
	f := newLinkedRootFixture(t, 50*time.Millisecond)
	checks := &rootChecks{}
	f.w.afterRootCheckForTests = checks.hook
	scans := countScans(f.w)
	held, resumed := f.hooks()
	rec := loggingtest.Record(t)
	startWatcher(t, f.w)
	// Unmounted: the root's path the bare mount point, its watch still on the
	// volume's folder, and nothing said.
	repoint(t, f.root, f.bare)
	waitForRoot(t, held, "the watcher never held a root whose path is now the bare mount point")
	base := scans.Load()
	checks.pass(t, 10)
	if n := scans.Load() - base; n != 0 {
		t.Errorf("the watcher dispatched %d scan(s) over ten checks while it held the root", n)
	}
	if got := rec.Lines(msgWatchRootReplaced); len(got) != 0 {
		t.Errorf("the watcher watched a root that reads as a volume not mounted again:\n%v", got)
	}
	if got := rec.Failures(msgWatchRootHeld); len(got) != 1 {
		t.Errorf("the watcher said %d times that it held the root, want once:\n%v", len(got), got)
	}
	repoint(t, f.root, f.first)
	waitForRoot(t, resumed, "the watcher never watched the root again once its volume was back")
	writeTracks(t, filepath.Join(f.first, "Artist", "Album", "02.flac"))
	waitForRow(t, f.store, "Artist/Album/02.flac", "a file written once the volume was back never reached the manifest")
}

// TestAFolderWhoseIdentityCannotBeReadIsNeitherWatchedAgainNorScanned (B777
// item 1): a read of the root's identity that fails is no mismatch. The root
// is held where it reads as a volume not mounted, and is otherwise left as it
// is: ten checks pass with no watch added again, no scan and no hold, and the
// root's watch still sees a file dropped once the read answers again.
func TestAFolderWhoseIdentityCannotBeReadIsNeitherWatchedAgainNorScanned(t *testing.T) {
	f := newLateMountFixture(t)
	ids := &identityAs{}
	checks := &rootChecks{}
	f.w.identityForTests = ids.read
	f.w.afterRootCheckForTests = checks.hook
	scans := countScans(f.w)
	held, _ := f.hooks()
	rec := loggingtest.Record(t)
	startWatcher(t, f.w)
	ids.failWith(&fs.PathError{Op: "stat", Path: f.root, Err: syscall.EIO})
	base := scans.Load()
	checks.pass(t, 10)
	if n := scans.Load() - base; n != 0 {
		t.Errorf("the watcher dispatched %d scan(s) over ten checks whose identity read failed", n)
	}
	for _, msg := range []string{msgWatchRootReplaced, msgWatchRootRewatched} {
		if got := rec.Lines(msg); len(got) != 0 {
			t.Errorf("an identity read that failed was taken for a change:\n%v", got)
		}
	}
	select {
	case r := <-held:
		t.Errorf("the watcher held %s, which reads as it is, for an identity read that failed", r)
	default:
	}
	ids.failWith(nil)
	f.drop(t, "02.flac", "a file dropped into the root once its identity read again never reached the manifest")
}

// TestAnOrdinaryRenameDoesNotLoopTheWatcher (B777 item 1): a folder renamed
// inside a watched root leaves the root's folder as it was, and a root put back
// by a rename is watched again once and compared with the folder it is now,
// not the one it was: ten checks after each, nothing is watched again.
func TestAnOrdinaryRenameDoesNotLoopTheWatcher(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows refuses to rename a folder while the watcher's ReadDirectoryChangesW handles are open under it (Access is denied)")
	}
	t.Run("a folder renamed inside the root", func(t *testing.T) {
		f := newLateMountFixture(t)
		checks := &rootChecks{}
		f.w.afterRootCheckForTests = checks.hook
		rec := loggingtest.Record(t)
		startWatcher(t, f.w)
		if err := os.Rename(filepath.Join(f.root, "Artist", "Album"), filepath.Join(f.root, "Artist", "Album Renamed")); err != nil {
			t.Fatal(err)
		}
		waitForRow(t, f.store, "Artist/Album Renamed/01.flac", "the renamed folder's track never reached the manifest")
		checks.pass(t, 10)
		for _, msg := range []string{msgWatchRootReplaced, msgWatchRootRewatched} {
			if got := rec.Lines(msg); len(got) != 0 {
				t.Errorf("a folder renamed inside the root had the root watched again:\n%v", got)
			}
		}
	})
	t.Run("the root put back by a rename", func(t *testing.T) {
		f := newLateMountFixture(t)
		checks := &rootChecks{}
		f.w.afterRootCheckForTests = checks.hook
		held, resumed := f.hooks()
		rec := loggingtest.Record(t)
		startWatcher(t, f.w)
		f.unmount(t, false)
		waitForRoot(t, held, "the watcher never held a root that went")
		f.mount(t)
		waitForRoot(t, resumed, "the watcher never watched the root again once it was back")
		checks.pass(t, 10)
		for _, msg := range []string{msgWatchRootReplaced, msgWatchRootRewatched} {
			if got := rec.Lines(msg); len(got) != 0 {
				t.Errorf("the root put back by a rename was watched again at its checks:\n%v", got)
			}
		}
		f.drop(t, "02.flac", "a file dropped into the root put back never reached the manifest")
	})
}

// renameFixture is a library with a folder to rename, Artist, and one beside
// it, Band, that holds a track of its own, and a watcher over it that has not
// started. With Artist alone, moving it away leaves the root holding nothing,
// and the watcher holds such a root and lets all its watches go, whatever the
// rename did (TestTheWatcherDispatchesNoScanForARootWhoseContentWent). dir is
// the library's folder as the watches and the events name it: where a linked
// root leads.
type renameFixture struct {
	dir   string
	store *Store
	w     *Watcher

	mu      sync.Mutex
	handled []fsnotify.Event // what the watcher's loop has handled
	marks   int
}

// newRenameFixture is newLateMountFixture's library with Band and the other
// tracks named.
func newRenameFixture(t *testing.T, others ...string) *renameFixture {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Windows refuses to rename a folder while the watcher's ReadDirectoryChangesW handles are open under it (Access is denied)")
	}
	f := newLateMountFixture(t)
	r := &renameFixture{dir: f.root, store: f.store, w: f.w}
	r.index(t, others...)
	return r
}

// index writes Band's track and the others, indexes them, and has the watcher
// note each event it has handled.
func (r *renameFixture) index(t *testing.T, others ...string) {
	t.Helper()
	tracks := append([]string{"Band/Record/01.flac"}, others...)
	for _, rel := range tracks {
		writeTracks(t, r.at(rel))
	}
	if _, err := r.w.scanner.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	mustHoldRows(t, r.store, tracks...)
	r.w.afterEventForTests = func(ev fsnotify.Event) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.handled = append(r.handled, ev)
	}
}

// at is the path of rel, a path in the library, as the watcher names it.
func (r *renameFixture) at(rel string) string {
	return filepath.Join(r.dir, filepath.FromSlash(rel))
}

// hasHandled reports whether the watcher has handled an event of op at path.
func (r *renameFixture) hasHandled(path string, op fsnotify.Op) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.ContainsFunc(r.handled, func(ev fsnotify.Event) bool { return ev.Name == path && ev.Has(op) })
}

// waitHandled waits until the watcher has handled an event of op at path.
func (r *renameFixture) waitHandled(t *testing.T, path string, op fsnotify.Op) {
	t.Helper()
	watchWaitUntil(t, func() bool { return r.hasHandled(path, op) }, nil,
		fmt.Sprintf("the watcher never handled a %s of %s", op, path))
}

// settle waits until the watcher has handled everything that has happened and
// every scan that asked for has ended, so nothing but its own event brings in a
// track written next. A file made in Band is the sign of the first: inotify
// sends events in the order they happened. The scans have ended once none is
// armed and none is under way: a dispatch goes from pending to scanWG in one
// turn of mu (scheduleScan), which is held here over both looks. No dispatch
// waits for mu to end, since Band's track keeps the root from reading as absent
// (askHold).
func (r *renameFixture) settle(t *testing.T) {
	t.Helper()
	r.marks++
	mark := r.at(fmt.Sprintf("Band/Record/mark-%d.txt", r.marks))
	if err := os.WriteFile(mark, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	r.waitHandled(t, mark, fsnotify.Create)
	watchWaitUntil(t, func() bool {
		r.w.mu.Lock()
		defer r.w.mu.Unlock()
		if len(r.w.pending) > 0 {
			return false
		}
		r.w.scanWG.Wait()
		return true
	}, nil, "the scans the events asked for never ended")
}

// rename renames a folder of the library and waits until the watcher has dealt
// with it. The new name's Create is waited for by itself: kqueue keeps no order
// between two folders' events, so there settle's file says nothing of it.
func (r *renameFixture) rename(t *testing.T, from, to string) {
	t.Helper()
	if err := os.Rename(r.at(from), r.at(to)); err != nil {
		t.Fatal(err)
	}
	r.waitHandled(t, r.at(to), fsnotify.Create)
	r.settle(t)
}

// drop writes a track once the watcher watches the folder it goes into under
// the path the folder has now, and waits until the track is indexed. On kqueue
// a new folder's watch waits for a flush, which can come after the scans.
// Elsewhere the watch was to be added as the Create was handled, so after settle
// one that is not there is not coming.
func (r *renameFixture) drop(t *testing.T, rel string) {
	t.Helper()
	folder := filepath.Dir(r.at(rel))
	watchWaitUntil(t, func() bool { return slices.Contains(r.w.w.WatchList(), folder) }, func() string {
		if kqueueBackend {
			return ""
		}
		return fmt.Sprintf("the rename's events have been handled and their scans have ended, and the watches are %q", watchesUnder(r.w, r.dir))
	}, "the watcher does not watch "+folder)
	writeTracks(t, r.at(rel))
	waitForRow(t, r.store, rel, "a track dropped into "+folder+" never reached the manifest")
}

// watchesUnder is the paths w watches at or under dir, sorted.
func watchesUnder(w *Watcher, dir string) []string {
	list := slices.DeleteFunc(w.w.WatchList(), func(p string) bool { return !pathAtOrUnder(p, dir) })
	slices.Sort(list)
	return list
}

// TestTracksDroppedIntoARenamedFolderAreIndexed (backlog B1806): once a folder
// of the library has been renamed while the bridge runs, a track dropped into
// it, or into a folder below it, is indexed under the name the folder has now.
// inotify's watches follow the folders a rename moves, and fsnotify goes on
// naming their events after the path each watch was added on, even once it is
// asked for the same folder under its new path: a track dropped into a renamed
// artist's album asked for a scan of a folder that was no longer there, until a
// restart. The rename asks for a scan of its own, which would index a track
// dropped at once, so each drop here waits for that scan's end and for the watch
// it needs.
func TestTracksDroppedIntoARenamedFolderAreIndexed(t *testing.T) {
	t.Run("into an album of the renamed folder", func(t *testing.T) {
		r := newRenameFixture(t)
		startWatcher(t, r.w)
		r.rename(t, "Artist", "Artist Renamed")
		r.drop(t, "Artist Renamed/Album/02.flac")
	})
	// Before B1806 this depended on which came first, the watcher's Add of the
	// new name or fsnotify's own removal of the moved folder's watch
	// (IN_MOVE_SELF): an Add that came first was answered with the old watch,
	// which then went.
	t.Run("into the renamed folder itself", func(t *testing.T) {
		r := newRenameFixture(t)
		startWatcher(t, r.w)
		r.rename(t, "Artist", "Artist Renamed")
		r.drop(t, "Artist Renamed/02.flac")
	})
	// A watch that kept its old path names the folder rightly again once the
	// folder has its old name back, so the drop under the new name counts too.
	t.Run("two folders down, under the new name and under the old one again", func(t *testing.T) {
		r := newRenameFixture(t, "Artist/Album/CD1/01.flac")
		startWatcher(t, r.w)
		r.rename(t, "Artist", "Artist Renamed")
		r.drop(t, "Artist Renamed/Album/CD1/02.flac")
		r.rename(t, "Artist Renamed", "Artist")
		r.drop(t, "Artist/Album/CD1/03.flac")
	})
	t.Run("under a linked root", func(t *testing.T) {
		f := newLinkedRootFixture(t, 50*time.Millisecond)
		dir, err := filepath.EvalSymlinks(f.root)
		if err != nil {
			t.Fatal(err)
		}
		r := &renameFixture{dir: dir, store: f.store, w: f.w}
		r.index(t)
		startWatcher(t, r.w)
		r.rename(t, "Artist", "Artist Renamed")
		r.drop(t, "Artist Renamed/Album/02.flac")
	})
}

// TestARenameReleasesTheWatchesUnderTheOldName (backlog B1806): on Linux the
// watches at and under a folder's old name are gone once its Rename has been
// handled, before the Create of its new name is: an Add of a folder that is
// still watched is answered with the watch it has, old path included.
func TestARenameReleasesTheWatchesUnderTheOldName(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("inotify's watches alone stay under the old path: on kqueue the watcher's own account releases them (accountEvent), and Windows refuses such a rename")
	}
	t.Run("as the folder above says it went", func(t *testing.T) {
		r := newRenameFixture(t)
		old := r.at("Artist")
		left := make(chan []string, 1)
		note := r.w.afterEventForTests
		r.w.afterEventForTests = func(ev fsnotify.Event) {
			if ev.Name == old && ev.Has(fsnotify.Rename) {
				select {
				case left <- watchesUnder(r.w, old):
				default: // the folder's own Rename (IN_MOVE_SELF), which comes second
				}
			}
			note(ev)
		}
		startWatcher(t, r.w)
		if got := watchesUnder(r.w, old); len(got) != 2 {
			t.Fatalf("premise: the watcher watches %q at and under %s, want the folder and its album", got, old)
		}
		r.rename(t, "Artist", "Artist Renamed")
		select {
		case got := <-left:
			if len(got) != 0 {
				t.Errorf("the folder's Rename has been handled, and the watcher still watches %q", got)
			}
		default:
			t.Fatal("premise: the watcher handled no Rename of the folder before the Create of its new name")
		}
	})
	// fsnotify joins the path it watches and the name of what changed there with
	// a separator of its own, so a library root of / names its folders //Artist,
	// while it keeps the paths it watches cleaned.
	t.Run("named with a doubled separator", func(t *testing.T) {
		r := newRenameFixture(t)
		r.w.debounce = time.Hour
		t.Cleanup(func() {
			r.w.cancelAllPending()
			_ = r.w.w.Close()
		})
		if err := r.w.addTree(r.dir, true); err != nil {
			t.Fatal(err)
		}
		old := r.at("Artist")
		if got := watchesUnder(r.w, old); len(got) != 2 {
			t.Fatalf("premise: the watcher watches %q at and under %s, want the folder and its album", got, old)
		}
		r.w.handleEvent(context.Background(), fsnotify.Event{Name: r.dir + "//Artist", Op: fsnotify.Rename})
		if got := watchesUnder(r.w, old); len(got) != 0 {
			t.Errorf("the folder's Rename has been handled, and the watcher still watches %q", got)
		}
	})
}

// TestAFolderMovedOutOfTheLibraryIsNotWatched (backlog B1806): a folder moved
// out of the library leaves no watch at or under the name it had, and a change
// in it where it is now asks for no scan. The change is made in its album:
// fsnotify removes the moved folder's own watch by itself (IN_MOVE_SELF), and
// left the album's. The track dropped into Band afterwards is the sign that the
// change would have been heard of by then.
func TestAFolderMovedOutOfTheLibraryIsNotWatched(t *testing.T) {
	r := newRenameFixture(t)
	held := make(chan string, 8)
	r.w.afterHoldForTests = func(root string) { held <- root }
	rec := loggingtest.Record(t)
	startWatcher(t, r.w)
	old, out := r.at("Artist"), filepath.Join(t.TempDir(), "out")
	if err := os.Rename(old, out); err != nil {
		t.Fatal(err)
	}
	r.waitHandled(t, old, fsnotify.Rename)
	r.settle(t)
	if got := watchesUnder(r.w, old); len(got) != 0 {
		t.Errorf("the watcher still watches %q, which left the library", got)
	}
	writeTracks(t, filepath.Join(out, "Album", "02.flac"))
	r.drop(t, "Band/Record/02.flac")
	r.settle(t)
	for _, line := range rec.Lines("subtree scan") {
		if strings.Contains(line, old) {
			t.Errorf("a change outside the library asked for a scan: %s", line)
		}
	}
	select {
	case root := <-held:
		t.Errorf("the watcher held %s, which still holds Band", root)
	default:
	}
}

// TestARenameLeavesTheOtherWatches (backlog B1806): the release of what is
// watched under a name that went takes nothing else.
func TestARenameLeavesTheOtherWatches(t *testing.T) {
	t.Run("a folder whose name begins with the same letters", func(t *testing.T) {
		r := newRenameFixture(t, "Artist B/Album/01.flac")
		startWatcher(t, r.w)
		r.rename(t, "Artist", "Artist Renamed")
		r.drop(t, "Artist B/02.flac")
		r.drop(t, "Artist B/Album/02.flac")
	})
	// As a tag editor saves one: a file of its own, renamed over the song.
	t.Run("a file renamed over a song", func(t *testing.T) {
		r := newRenameFixture(t)
		startWatcher(t, r.w)
		before := watchesUnder(r.w, r.dir)
		song, saved := r.at("Artist/Album/01.flac"), r.at("Artist/Album/01.flac.tmp")
		if err := os.WriteFile(saved, []byte("not a real flac either"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(saved, song); err != nil {
			t.Fatal(err)
		}
		r.settle(t)
		if runtime.GOOS == "linux" && !r.hasHandled(saved, fsnotify.Rename) {
			t.Fatal("premise: the watcher handled no Rename of the saved file")
		}
		if got := watchesUnder(r.w, r.dir); !slices.Equal(got, before) {
			t.Errorf("a file renamed over a song left the watches as %q, want %q", got, before)
		}
	})
}

// TestTheReleaseOfARenamedFolderEnds (backlog B1806): the watcher's loop waits
// for the release of a renamed folder's watches, which takes fsnotify's lock
// (releaseRenamed), so nothing may keep that release from ending.
func TestTheReleaseOfARenamedFolderEnds(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the release is Linux's alone")
	}
	// fsnotify's reader holds its lock while it handles the note that a folder
	// moved (IN_MOVE_SELF). Where the folder has been deleted since, the removal of
	// its watch fails, and the reader sends that error with the lock held, to the
	// watcher's loop, the only receiver. A loop that waited for the lock itself
	// would wait for ever. The loop is held here at an earlier event until the
	// folder is gone, and at the folder's Rename until the reader has the lock.
	t.Run("while fsnotify has an error to send under its lock", func(t *testing.T) {
		r := newRenameFixture(t)
		r.w.rootCheckEvery = time.Hour // the release alone is under test
		mark, old := r.at("Band/Record/mark.txt"), r.at("Artist")
		holds := []string{mark, old}
		held, goOn := make(chan struct{}, len(holds)), make(chan struct{})
		r.w.dropEventForTests = func(ev fsnotify.Event) bool {
			if len(holds) > 0 && ev.Name == holds[0] {
				holds = holds[1:]
				held <- struct{}{}
				<-goOn
			}
			return false
		}
		waitHeld := func(msg string) {
			t.Helper()
			select {
			case <-held:
			case <-watchGiveUp(t, watchWaitReserve):
				t.Fatal(msg)
			}
		}
		rec := loggingtest.Record(t)
		startWatcher(t, r.w)
		t.Cleanup(func() {
			close(goOn)
			if t.Failed() { // a loop that hangs is let go, so that the watcher stops
				go func() {
					for range r.w.w.Errors {
					}
				}()
			}
		})
		if err := os.WriteFile(mark, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		waitHeld("the watcher never received the event of a file made in Band")
		out := filepath.Join(t.TempDir(), "out")
		if err := os.Rename(old, out); err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(out); err != nil {
			t.Fatal(err)
		}
		goOn <- struct{}{}
		waitHeld("the watcher never received the Rename of the folder")
		watchWaitUntil(t, func() bool {
			got := make(chan struct{})
			go func() { r.w.w.WatchList(); close(got) }()
			select {
			case <-got:
				return false
			case <-time.After(500 * time.Millisecond):
				return true
			}
		}, nil, "premise: fsnotify's reader never held its lock over an error nobody receives")
		goOn <- struct{}{}
		began := time.Now()
		watchWaitUntil(t, func() bool { return r.hasHandled(old, fsnotify.Rename) }, func() string {
			if time.Since(began) < 20*time.Second {
				return ""
			}
			return "the loop waits for the lock fsnotify's reader holds until the loop receives its error"
		}, "the release of the folder's watches never ended")
		if got := rec.Failures("fsnotify error"); len(got) != 1 {
			t.Errorf("fsnotify's error was logged %d times, want once: %q", len(got), got)
		}
		r.drop(t, "Band/Record/02.flac")
	})
	// A closed channel is always ready: read as an error it would be logged over
	// and over until the release is done.
	t.Run("once fsnotify has closed", func(t *testing.T) {
		r := newRenameFixture(t)
		r.w.debounce = time.Hour
		t.Cleanup(r.w.cancelAllPending)
		if err := r.w.w.Close(); err != nil {
			t.Fatal(err)
		}
		rec := loggingtest.Record(t)
		r.w.handleEvent(context.Background(), fsnotify.Event{Name: r.at("Artist"), Op: fsnotify.Rename})
		if got := rec.Failures("fsnotify error"); len(got) != 0 {
			t.Errorf("the close of fsnotify's errors was logged as %d errors", len(got))
		}
	})
}

// TestTheWatcherHoldsARootNestedInARenamedFolder (backlog B1806): the watches of
// a library root inside a folder that is renamed go with the folder's, and the
// next check of the roots' own watches (checkRootWatches) finds the root's gone,
// looks at the root again and holds it, its path being gone too. Without the
// release the same check holds it by the folder's identity.
func TestTheWatcherHoldsARootNestedInARenamedFolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows refuses to rename a folder while the watcher's ReadDirectoryChangesW handles are open under it (Access is denied)")
	}
	dir := t.TempDir()
	outer := filepath.Join(dir, "music")
	drive := filepath.Join(outer, "Drive")
	inner := filepath.Join(drive, "usb")
	writeTracks(t, filepath.Join(outer, "Artist", "Album", "01.flac"), filepath.Join(inner, "Band", "Record", "01.flac"))
	scanner := NewScanner([]string{outer, inner}, openStoreIn(t, dir), "")
	if _, err := scanner.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	w, err := NewWatcher(scanner, 50*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	w.recheckFirst, w.recheckMax, w.rootCheckEvery = 20*time.Millisecond, 100*time.Millisecond, 20*time.Millisecond
	checks, held, handled := &rootChecks{}, make(chan string, 8), make(chan struct{}, 1)
	w.afterRootCheckForTests = checks.hook
	w.afterHoldForTests = func(root string) { held <- root }
	w.afterEventForTests = func(ev fsnotify.Event) {
		if ev.Name == drive+" Renamed" {
			select {
			case handled <- struct{}{}:
			default:
			}
		}
	}
	startWatcher(t, w)
	if err := os.Rename(drive, drive+" Renamed"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-handled:
	case <-watchGiveUp(t, watchWaitReserve):
		t.Fatal("the watcher never handled the renamed folder's Create")
	}
	checks.pass(t, 1)
	select {
	case got := <-held:
		if got != inner {
			t.Errorf("the watcher held %q, want %q", got, inner)
		}
	default:
		t.Fatal("a check of the roots' own watches has run since the rename, and the watcher holds no root")
	}
	if got := watchesUnder(w, inner); len(got) != 0 {
		t.Errorf("the watcher watches %q, at or under a root it holds", got)
	}
}

// TestTheWatcherHoldsARootThatWentBetweenItsLookAndItsWalk (B777 item 2): a
// root that reads as it is when the start looks at it (holdAbsentRoots) and is
// gone when its walk adds its own watch was logged as a walk that failed,
// neither held nor recorded, so nothing looked at it again until a restart. The
// walk is parked at the root's own Add, the actual boundary, while the root
// goes; no mount is needed, since a path that is not there involves none. The
// root is held, and watched again once it is back.
func TestTheWatcherHoldsARootThatWentBetweenItsLookAndItsWalk(t *testing.T) {
	f := newLateMountFixture(t)
	parked, released := make(chan struct{}), make(chan struct{})
	var once sync.Once
	f.w.addForTests = func(path string) error {
		if filepath.Clean(path) == filepath.Clean(f.root) {
			once.Do(func() {
				close(parked)
				<-released
			})
		}
		return nil
	}
	moved := make(chan error, 1)
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	go func() {
		select {
		case <-parked:
		case <-done:
			return
		}
		moved <- os.Rename(f.root, f.gone)
		close(released)
	}()
	held, resumed := f.hooks()
	startWatcher(t, f.w)
	// The walk waited at the root's own Add for the move, so its answer is in.
	select {
	case err := <-moved:
		if err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatal("premise: the start's walk never reached the root's own Add")
	}
	if got := waitForRoot(t, held, "the watcher never held a root that went between its look and its walk"); got != f.root {
		t.Errorf("the watcher held %q, want %q", got, f.root)
	}
	if err := os.Rename(f.gone, f.root); err != nil {
		t.Fatal(err)
	}
	waitForRoot(t, resumed, "the watcher never watched the root again once it was back")
	f.drop(t, "02.flac", "a file dropped into the root once it was back never reached the manifest")
	f.mustHold(t, lateMountTrack)
}

// TestARootWithAFolderItCannotReadIsWatchedAndScanned (B777 item 2): an Add
// that fails below a root that is there (a folder at mode 000, which inotify
// refuses to watch and the walk cannot list) leaves the root's own watch, and
// the root is watched and scanned as before: neither held nor said to have
// failed. The folder sorts ahead of the album, so a walk that stopped at it
// would leave the album unwatched.
func TestARootWithAFolderItCannotReadIsWatchedAndScanned(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a folder's mode bits refuse no read on Windows")
	}
	if os.Geteuid() == 0 {
		t.Skip("root reads a folder at mode 000")
	}
	f := newLateMountFixture(t)
	locked := filepath.Join(f.root, "A-Locked")
	writeTracks(t, filepath.Join(locked, "Album", "01.flac"))
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	held, _ := f.hooks()
	rec := loggingtest.Record(t)
	startWatcher(t, f.w)
	f.drop(t, "02.flac", "a file dropped into a root holding a folder it cannot read never reached the manifest")
	select {
	case r := <-held:
		t.Errorf("the watcher held %s, a root that is there", r)
	default:
	}
	if got := rec.Failures(msgInitialWatchFailed); len(got) != 0 {
		t.Errorf("a folder the walk cannot read was said to fail the root's watch:\n%v", got)
	}
	f.mustHold(t, lateMountTrack)
}
