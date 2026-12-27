package backup_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
	"github.com/acoseac/1-bit-bridge/internal/backup"
	"github.com/acoseac/1-bit-bridge/internal/backup/backuptest"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	sqlite3 "modernc.org/sqlite/lib"
)

// passWatch counts the captures and the prunes a pass begins, and keeps the
// folders its second capture found.
type passWatch struct {
	root             string
	captures, prunes atomic.Int32
	found            []string
}

func watchPass(t *testing.T, root string) *passWatch {
	t.Helper()
	w := &passWatch{root: root}
	restorePrune := backup.SetOnPruneForTest(func() { w.prunes.Add(1) })
	restoreCapture := backup.SetBeforeLiveStoreHoldForTest(func(string) {
		if w.captures.Add(1) == 2 {
			w.found = folders(t, root)
		}
	})
	t.Cleanup(func() { awaitClean(t); restoreCapture(); restorePrune() })
	return w
}

// take takes one pass at keep and requires how many captures and prunes it
// began.
func (w *passWatch) take(t *testing.T, ctx context.Context, src backup.Sources, keep int, captures, prunes int32) backup.Result {
	t.Helper()
	w.captures.Store(0)
	w.prunes.Store(0)
	res := backup.SnapshotAndVerify(ctx, src, backup.SnapshotOptions{Keep: func() int { return keep }})
	awaitClean(t)
	if c, p := w.captures.Load(), w.prunes.Load(); c != captures || p != prunes {
		t.Errorf("the pass began %d capture(s) and %d prune(s), want %d and %d", c, p, captures, prunes)
	}
	return res
}

// failSteps stands each step's errors in for its first runs, one a run, and
// lets every run past them, or with a nil one, go. It counts each step's runs,
// those it let go among them.
func failSteps(t *testing.T, faults map[string][]error) (ran map[string]int) {
	t.Helper()
	ran = map[string]int{}
	t.Cleanup(backup.SetCaptureFaultForTest(func(step string) error {
		ran[step]++
		if len(faults[step]) == 0 {
			return nil
		}
		err := faults[step][0]
		faults[step] = faults[step][1:]
		return err
	}))
	return ran
}

// folders is the folders in the backups folder at root, sorted: its snapshots
// and what is half-written.
func folders(t *testing.T, root string) []string {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	return out
}

func requireFolders(t *testing.T, when string, got, want []string) {
	t.Helper()
	if want = slices.Sorted(slices.Values(want)); !slices.Equal(got, want) {
		t.Errorf("%s the backups folder holds %v, want %v", when, got, want)
	}
}

// halfWritten leaves the folder a power cut stopped two hours ago in root: a
// part of its database and no manifest.
func halfWritten(t *testing.T, root string) {
	t.Helper()
	dir, old := filepath.Join(root, "2020-01-01T00-00-00Z"), time.Now().Add(-2*time.Hour)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, backup.ManifestDBFileName), []byte("half"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(dir, old, old); err != nil {
		t.Fatal(err)
	}
}

// bundled is live with a data dir of its own, whose backups folder, answered
// with their names, holds bundles (writeBundle), newest first: the newest
// made newest ago, each other a minute before the one ahead of it.
func bundled(t *testing.T, live backup.Sources, newest time.Duration, bundles ...string) (src backup.Sources, root string, names []string) {
	t.Helper()
	src = live
	src.DataDir = resolvedTestDir(t, t.TempDir())
	root = filepath.Join(src.DataDir, backup.BackupsDirName)
	for i, kind := range bundles {
		names = append(names, writeBundle(t, root, i, newest+time.Duration(i)*time.Minute, kind))
	}
	return src, root, names
}

// TestAFullDiskMakesRoomOnceAndCapturesOnceMore is backlog B1811's red: a
// capture whose disk has no room for the database's copy (SQLite's own
// SQLITE_FULL) prunes what the pass that succeeds would have pruned after it,
// one snapshot more where retention keeps two or more, and is taken once
// more; with retention off only a half-written folder goes, and with nothing
// to remove the first error stays and no second capture runs.
func TestAFullDiskMakesRoomOnceAndCapturesOnceMore(t *testing.T) {
	live, full := storeWithTracks(t, 5), backuptest.DiskFull(t)
	for _, tc := range []struct {
		keep, kept       int
		half             bool // an old half-written folder is there too
		room, after      int  // the snapshots left once room was made, and once the pass is over
		captures, prunes int32
	}{
		{keep: 7, kept: 7, room: 6, after: 7, captures: 2, prunes: 2},
		{keep: 3, kept: 7, room: 2, after: 3, captures: 2, prunes: 2},
		{keep: 1, kept: 2, room: 1, after: 1, captures: 2, prunes: 2},
		{keep: 0, kept: 3, half: true, room: 3, after: 4, captures: 2, prunes: 2},
		{keep: -1, kept: 3, half: true, room: 3, after: 4, captures: 2, prunes: 2},
		{keep: 0, kept: 3, room: 3, after: 3, captures: 1, prunes: 1},
		{keep: -1, kept: 3, room: 3, after: 3, captures: 1, prunes: 1},
	} {
		t.Run(fmt.Sprintf("keep %d over %d, half-written %v", tc.keep, tc.kept, tc.half), func(t *testing.T) {
			src, root, _ := bundled(t, live, 0)
			old := make([]string, tc.kept) // newest first
			for i := range old {
				old[tc.kept-1-i] = filepath.Base(verifiedSnapshot(t, src))
			}
			reaped := 0
			if tc.half {
				halfWritten(t, root)
				reaped = 1
			}
			w := watchPass(t, root)
			failSteps(t, map[string][]error{"database": {full}})
			res := w.take(t, t.Context(), src, tc.keep, tc.captures, tc.prunes)
			if r := res.Room; !errors.Is(r.Full, full) || r.Prune.Skipped || r.Prune.Deleted != tc.kept-tc.room ||
				r.Prune.Reaped != reaped || r.Prune.ReapErr != nil || r.PruneErr != nil || r.Retried != (tc.captures == 2) {
				t.Errorf("the pass says it made room as %+v", r)
			}
			if tc.captures == 1 {
				if res.Kept() || !errors.Is(res.CaptureErr, full) {
					t.Errorf("the pass kept %q and answered %v, want the first capture's error", res.Dir, res.CaptureErr)
				}
				requireFolders(t, "after the pass", folders(t, root), old)
				return
			}
			requireFolders(t, "as the second capture began", w.found, old[:tc.room])
			if !res.Kept() || !res.Verify.Record.Passes() || res.PruneSkipped || res.Prune.Skipped {
				t.Fatalf("the second capture was not kept, verified and pruned after: %+v", res)
			}
			requireFolders(t, "after the pass", folders(t, root), append(old[:tc.after-1:tc.after-1], filepath.Base(res.Dir)))
		})
	}
}

// TestAPassThatKeepsFailingStopsAtItsNumber: with the disk full at every
// capture, the first pass makes room once, captures once more and reports the
// second capture's error; every pass after it finds nothing left to remove,
// so it captures once and leaves the same snapshots, the newest whose
// database is VERIFIED always among them, wherever it lies, and one its owner
// still owes its check.
func TestAPassThatKeepsFailingStopsAtItsNumber(t *testing.T) {
	live, first, second := storeWithTracks(t, 1), backuptest.DiskFull(t), backuptest.DiskFull(t)
	const v, f = bundleVerified, bundleFailed
	for _, tc := range []struct {
		name    string
		keep    int
		bundles []string // newest first
		left    []int    // by place in bundles
	}{
		{"one below keep", 3, []string{v, v, v, v, v}, []int{0, 1}},
		{"keep 1 keeps the newest, and the newest verified", 1, []string{bundleLegacy, v, v}, []int{0, 1}},
		{"the newest verified stays beside them", 3, []string{f, f, v, v, v}, []int{0, 1, 2}},
		{"the newest verified is the oldest", 2, []string{f, f, v}, []int{0, 2}},
		{"one whose check its owner owes stays", 2, []string{v, bundleOwned, v}, []int{0, 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src, root, names := bundled(t, live, time.Minute, tc.bundles...)
			var left []string
			for _, i := range tc.left {
				left = append(left, names[i])
			}
			w := watchPass(t, root)
			failSteps(t, map[string][]error{"database": {first, second, first, first}})
			if res := w.take(t, t.Context(), src, tc.keep, 2, 1); !errors.Is(res.CaptureErr, second) || res.Room.Prune.Deleted != len(names)-len(left) {
				t.Errorf("the pass answered %v having made room as %+v; want the second capture's error", res.CaptureErr, res.Room)
			}
			requireFolders(t, "after two captures that failed", folders(t, root), left)
			for range 2 {
				if res := w.take(t, t.Context(), src, tc.keep, 1, 1); !errors.Is(res.CaptureErr, first) || res.Room.Retried {
					t.Errorf("a pass with nothing left to remove answered %v, %+v", res.CaptureErr, res.Room)
				}
				requireFolders(t, "after one pass more", folders(t, root), left)
			}
		})
	}
}

// TestTheOnlyVerifiedStaysUntilItsReplacementIsVerified: the prune that makes
// room leaves the one snapshot whose database is VERIFIED, the oldest here,
// past keep; the prune after the new snapshot's verification lets it go.
func TestTheOnlyVerifiedStaysUntilItsReplacementIsVerified(t *testing.T) {
	src, root, _ := bundled(t, storeWithTracks(t, 5), time.Minute, bundleFailed, bundleFailed, bundleVerified)
	w := watchPass(t, root)
	failSteps(t, map[string][]error{"database": {backuptest.DiskFull(t)}})
	res := w.take(t, t.Context(), src, 1, 2, 2)
	requireFolders(t, "as the second capture began", w.found, []string{"bundle-00", "bundle-02"})
	requireFolders(t, "once the new snapshot was verified", folders(t, root), []string{"bundle-00", filepath.Base(res.Dir)})
}

// TestAnErrorBesideARemovalIsRoomAllTheSame: a prune that removed two
// snapshots, could not ask whether a third is owed its check and swept past a
// manifest that does not read made room, so the second capture runs, and the
// pass keeps both errors and says them after its counts.
func TestAnErrorBesideARemovalIsRoomAllTheSame(t *testing.T) {
	src, root, names := bundled(t, storeWithTracks(t, 1), time.Minute, bundleVerified, bundleVerified, bundleVerified, bundleVerified)
	for _, dir := range []string{filepath.Join(names[1], backup.OwnerLockName), "damaged"} { // a lock that is a folder
		if err := os.Mkdir(filepath.Join(root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "damaged", backup.ManifestFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	w := watchPass(t, root)
	failSteps(t, map[string][]error{"database": {backuptest.DiskFull(t)}})
	res := w.take(t, t.Context(), src, 2, 2, 2)
	requireFolders(t, "as the second capture began", w.found, []string{names[0], names[1], "damaged"})
	if r := res.Room; !res.Kept() || r.Prune.Deleted != 2 || r.PruneErr == nil || r.Prune.ReapErr == nil {
		t.Fatalf("the pass kept %q, answered %v and made room as %+v", res.Dir, res.CaptureErr, r)
	}
	want := "the disk that holds the backups was full: 2 older snapshot(s) and 0 half-written folder(s) were removed to make room, " +
		"and the snapshot was then written; " + res.Room.PruneErr.Error() + "; " + res.Room.Prune.ReapErr.Error()
	if got := res.Room.Words(true); got != want {
		t.Errorf("the pass says %q, want %q", got, want)
	}
}

// TestRoomIsMadeOneBelowKeepOnlyWhereTheNextSnapshotSortsFirst: beside a
// snapshot whose time is not before now (the clock was set back) the next one
// would not be the newest, so what the pass that succeeds removes is not
// known to be the oldest, and only what is past keep goes.
func TestRoomIsMadeOneBelowKeepOnlyWhereTheNextSnapshotSortsFirst(t *testing.T) {
	live, full := storeWithTracks(t, 1), backuptest.DiskFull(t)
	for _, tc := range []struct {
		name     string
		newest   time.Duration // how long ago the newest was made
		kept     int
		left     int
		captures int32
	}{
		{"every one is newer than now", -time.Hour, 7, 7, 1},
		{"the newest alone is", -30 * time.Second, 7, 7, 1},
		{"more of them than keep", -time.Hour, 9, 7, 2},
		{"none is", time.Minute, 7, 6, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src, root, names := bundled(t, live, tc.newest, slices.Repeat([]string{bundleVerified}, tc.kept)...)
			w := watchPass(t, root)
			failSteps(t, map[string][]error{"database": {full, full}})
			w.take(t, t.Context(), src, 7, tc.captures, 1)
			requireFolders(t, "after the pass", folders(t, root), names[:tc.left])
		})
	}
}

// TestNothingGoesButForTheSnapshotsOwnFullVolume: every failure but a full
// volume met writing the snapshot's own folder leaves every snapshot and the
// old half-written folder there and ends the pass at one capture, with that
// capture's error: a permission, a busy source, a source that is no database,
// a volume full at the store's lock or at the player's identity, which may be
// another; and so does a full one of its own where the attempt's folder
// stays, where another process holds the backups folder, and where the pass
// is stopped meanwhile.
func TestNothingGoesButForTheSnapshotsOwnFullVolume(t *testing.T) {
	live, full := storeWithTracks(t, 1), backuptest.DiskFull(t)
	denied := &os.PathError{Op: "open", Path: "bridge.db", Err: fs.ErrPermission}
	busy := fmt.Errorf("open tokens.json: %w", atomicwrite.ErrReadBusy)
	elsewhere := &os.PathError{Op: "write", Path: "elsewhere", Err: volumeFull[0]}
	stuck := errors.New("a file in it is held open")
	for _, tc := range []struct {
		name    string
		faults  map[string][]error
		arrange func(t *testing.T, src *backup.Sources, root string, stop context.CancelFunc)
		want    error  // in the pass's error; nil where SQLite makes it
		code    int    // SQLite's primary code there
		says    string // in its words, beside that
		skipped bool   // room was called for, and its prune did not run
	}{
		{name: "a permission", faults: map[string][]error{"database": {denied}}, want: denied},
		{name: "a busy source", faults: map[string][]error{"copy": {busy}}, want: busy},
		{name: "a source that is no database", code: sqlite3.SQLITE_NOTADB, arrange: func(t *testing.T, src *backup.Sources, _ string, _ context.CancelFunc) {
			src.ManifestDB = filepath.Join(src.DataDir, "bridge.db")
			if err := os.WriteFile(src.ManifestDB, []byte("not a database, whatever its name says"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "the store's lock finds its volume full", arrange: func(t *testing.T, _ *backup.Sources, _ string, _ context.CancelFunc) {
			t.Cleanup(manifest.SetStoreLockOpenForTest(func(func(dir, name, like string, write bool) (*os.File, error), string, string, string, bool) (*os.File, error) {
				return nil, elsewhere
			}))
		}, want: elsewhere},
		{name: "the player's identity finds its volume full", arrange: func(t *testing.T, src *backup.Sources, _ string, _ context.CancelFunc) {
			// A UUID with no floor beside it, whose floor the capture writes.
			reservationStorage(t)
			src.PlayerUUID = filepath.Join(t.TempDir(), config.PlayerUUIDFile)
			if err := config.WritePlayerUUIDFile(src.PlayerUUID, snapshotPlayerUUID); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(atomicwrite.SetSyncFileForTest(func(*os.File) error { return elsewhere }))
		}, want: elsewhere},
		{name: "the attempt's own folder cannot be removed",
			faults: map[string][]error{"database": {full}, "remove": {stuck}}, want: full, says: stuck.Error()},
		{name: "another process holds the backups folder", faults: map[string][]error{"database": {full}},
			arrange: func(t *testing.T, _ *backup.Sources, root string, _ context.CancelFunc) {
				f, err := fsutil.OpenLockFile(root, backup.LockFileName)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = f.Close() })
				if err := fsutil.TryLock(f); err != nil {
					t.Fatal(err)
				}
			}, want: full, skipped: true},
		{name: "the pass is stopped meanwhile", arrange: func(t *testing.T, _ *backup.Sources, _ string, stop context.CancelFunc) {
			t.Cleanup(backup.SetCaptureFaultForTest(func(step string) error {
				if step != "database" {
					return nil
				}
				stop()
				return full
			}))
		}, want: full},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src, root, _ := bundled(t, live, time.Minute, bundleVerified, bundleVerified, bundleVerified)
			halfWritten(t, root)
			before := folders(t, root)
			ctx, stop := context.WithCancel(context.Background())
			t.Cleanup(stop)
			w := watchPass(t, root)
			if tc.faults != nil {
				failSteps(t, tc.faults)
			}
			if tc.arrange != nil {
				tc.arrange(t, &src, root, stop)
			}
			res := w.take(t, ctx, src, 1, 1, 0)
			err := res.CaptureErr
			asWanted := errors.Is(err, tc.want)
			if tc.want == nil {
				asWanted = sqliteCode(err) == tc.code
			}
			if !asWanted || !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("the pass answered %v, want %v, or SQLite's %d, saying %q", err, tc.want, tc.code, tc.says)
			}
			if r := res.Room; r.Prune.Skipped != tc.skipped || errors.Is(r.Prune.SkippedFor, backup.ErrBackupsBusy) != tc.skipped || (r.Full != nil) != tc.skipped {
				t.Errorf("the pass says it made room as %+v", r)
			}
			after := folders(t, root)
			for _, name := range before {
				if !slices.Contains(after, name) {
					t.Errorf("%s was removed", name)
				}
			}
		})
	}
}

// TestEveryWriteOfTheSnapshotsOwnCallsForRoom: whichever step in the
// snapshot's own folder finds its volume full, by any of the platform's
// errors that say so, the pass makes room and captures once more, so that step
// runs twice, the pass ending with its error. Where there is no room to make
// (retention off, nothing half-written) the step runs once. No snapshot goes
// either way.
func TestEveryWriteOfTheSnapshotsOwnCallsForRoom(t *testing.T) {
	for _, step := range []string{"folder", "owner", "database", "copy", "floor", "manifest"} {
		for _, errno := range volumeFull {
			for _, half := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s: %v, half-written %v", step, errno, half), func(t *testing.T) {
					src, root, names := bundled(t, backup.Sources{}, time.Minute, bundleVerified)
					reaped, runs := 0, 1
					if half {
						halfWritten(t, root)
						reaped, runs = 1, 2
					}
					withPlayerUUID(t, &src, snapshotPlayerUUID, 0o600)
					if step == "database" { // VACUUM INTO never runs, so any file will do
						src.ManifestDB = src.PlayerUUID
					}
					full := &os.PathError{Op: "write", Path: step, Err: errno}
					ran := failSteps(t, map[string][]error{step: {full, full}})
					res := backup.SnapshotAndVerify(t.Context(), src, backup.SnapshotOptions{})
					awaitClean(t)
					if ran[step] != runs {
						t.Errorf("the step ran %d time(s), want %d", ran[step], runs)
					}
					if r := res.Room; !errors.Is(res.CaptureErr, full) || r.Prune.Reaped != reaped || r.Prune.Deleted != 0 || r.Retried != half {
						t.Errorf("the pass answered %v, having made room as %+v", res.CaptureErr, r)
					}
					requireFolders(t, "after the pass", folders(t, root), names)
				})
			}
		}
	}
}

// TestTheFirstBackupSaysThatItsDiskIsFull: where the making of the backups
// folder itself, at an install's first backup, finds its volume full, the pass
// answers that error, its errno in it, as a full disk. Nothing is there to
// remove then: no prune runs or fails, the capture is not tried again, and the
// folder is still absent.
func TestTheFirstBackupSaysThatItsDiskIsFull(t *testing.T) {
	live := storeWithTracks(t, 1)
	for _, errno := range volumeFull {
		t.Run(errno.Error(), func(t *testing.T) {
			src, root, _ := bundled(t, live, 0)
			refused, requireAbsent := backuptest.NoRoomForBackups(t, root, errno)
			res := watchPass(t, root).take(t, t.Context(), src, 7, 1, 0)
			if err := res.CaptureErr; !errors.Is(err, refused) || !errors.Is(err, errno) || !backup.DiskFull(err) {
				t.Errorf("the pass answered %v, want %v, known as a full disk", err, refused)
			}
			if res.Room != (backup.Room{Full: res.CaptureErr}) {
				t.Errorf("the pass says it made room as %+v, want the full disk alone", res.Room)
			}
			requireAbsent()
		})
	}
}

// TestAStopOnceRoomWasMadeCapturesNothingMore: a pass stopped while its prune
// makes room, or as that prune begins, takes no second capture and answers
// the stop, never the full disk; what the prune removed before it is said.
func TestAStopOnceRoomWasMadeCapturesNothingMore(t *testing.T) {
	live, full := storeWithTracks(t, 1), backuptest.DiskFull(t)
	for _, tc := range []struct {
		name    string
		deleted int
		at      func(t *testing.T, w *passWatch, stop context.CancelFunc)
	}{
		{"as it removes a snapshot", 1, func(t *testing.T, _ *passWatch, stop context.CancelFunc) {
			// The prune asks whether each snapshot is owned, which resolves
			// its path, right before it removes it.
			t.Cleanup(backup.SetMetadataForTest(func(p string) (string, error) {
				if filepath.Base(p) == "bundle-01" {
					stop()
				}
				return fsutil.ResolveLinks(p)
			}, nil))
		}},
		{"as it begins", 0, func(t *testing.T, w *passWatch, stop context.CancelFunc) {
			t.Cleanup(backup.SetOnPruneForTest(func() { w.prunes.Add(1); stop() }))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src, root, _ := bundled(t, live, time.Minute, bundleVerified, bundleVerified)
			ctx, stop := context.WithCancel(context.Background())
			t.Cleanup(stop)
			w := watchPass(t, root)
			tc.at(t, w, stop)
			failSteps(t, map[string][]error{"database": {full, full}})
			res := w.take(t, ctx, src, 2, 1, 1)
			if !errors.Is(res.CaptureErr, context.Canceled) || errors.Is(res.CaptureErr, full) {
				t.Errorf("the stopped pass answered %v, want the stop", res.CaptureErr)
			}
			if r := res.Room; r.Prune.Deleted != tc.deleted || r.Retried || r.PruneErr != nil || r.Prune.ReapErr != nil {
				t.Errorf("the stopped pass says it made room as %+v", r)
			}
			if n := len(folders(t, root)); n != 2-tc.deleted {
				t.Errorf("%d snapshots are left, want %d", n, 2-tc.deleted)
			}
		})
	}
}
