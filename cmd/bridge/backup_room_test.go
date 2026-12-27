package main

import (
	"context"
	"io/fs"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/backup"
	"github.com/acoseac/1-bit-bridge/internal/backup/backuptest"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// What the command and the ticker say of the room a pass made (backlog B1811).
const (
	roomOneGone  = "the disk that holds the backups was full: 1 older snapshot(s) and 0 half-written folder(s) were removed to make room, "
	roomNoneGone = "the disk that holds the backups was full: 0 older snapshot(s) and 0 half-written folder(s) were removed to make room, "
	roomWritten  = "and the snapshot was then written\n"
	roomNothing  = "and no snapshot was written"
	roomDiskFull = "the disk that holds the backups is full: free space there, or keep fewer snapshots (vacuum manifest db: "
	roomDenied   = "vacuum manifest db: open bridge.db: permission denied\n"
)

// roomInstall is backupInstall with kept VERIFIED snapshots in its backups
// folder, the newest two days old, and faults for the first captures, one a
// capture, in place of their database's copy.
func roomInstall(t *testing.T, kept int, faults ...error) (cfgPath, dataDir, root string) {
	t.Helper()
	cfgPath, dataDir, root = backupInstall(t)
	for i := range kept {
		writeVerifiedSnapshotDir(t, root, time.Now().UTC().Add(-time.Duration(48+i)*time.Hour))
	}
	t.Cleanup(backup.SetCaptureFaultForTest(func(step string) error {
		if step != "database" || len(faults) == 0 {
			return nil
		}
		err := faults[0]
		faults = faults[1:]
		return err
	}))
	return cfgPath, dataDir, root
}

// requireSaid requires stderr to hold each of says, and not unsaid.
func requireSaid(t *testing.T, stderr string, says []string, unsaid string) {
	t.Helper()
	for _, want := range says {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr lacks %q:\n%s", want, stderr)
		}
	}
	if unsaid != "" && strings.Contains(stderr, unsaid) {
		t.Errorf("stderr says %q:\n%s", unsaid, stderr)
	}
}

// TestBridgeBackupSaysTheRoomItMade: bridge backup on a full disk says in one
// line what it removed to make room and whether the snapshot was then
// written. It exits 0 once one was, and otherwise names what ended the pass:
// the full disk and what to do, or the permission its second capture lacked.
// A prune given up is told as one whose removals are not known, and one that
// could not run with its reason; no second capture follows either.
func TestBridgeBackupSaysTheRoomItMade(t *testing.T) {
	full := backuptest.DiskFull(t)
	denied := &os.PathError{Op: "open", Path: "bridge.db", Err: fs.ErrPermission}
	for _, tc := range []struct {
		name       string
		faults     []error
		arrange    func(t *testing.T, root string, stalled <-chan struct{})
		code, left int
		says       []string
		unsaid     string
	}{
		{name: "recovered", faults: []error{full}, code: 0, left: 2,
			says: []string{"snapshot: " + roomOneGone + roomWritten}, unsaid: "is full"},
		{name: "still full", faults: []error{full, full}, code: 1, left: 1,
			says: []string{"snapshot: " + roomOneGone + roomNothing + "\n", "snapshot: " + roomDiskFull}},
		{name: "a permission second", faults: []error{full, denied}, code: 1, left: 1,
			says: []string{"snapshot: " + roomOneGone + roomNothing + "\n", "snapshot: " + roomDenied}, unsaid: "is full"},
		{name: "its prune is given up", faults: []error{full}, code: 1, left: 2, unsaid: "0 older",
			arrange: func(t *testing.T, _ string, stalled <-chan struct{}) {
				t.Cleanup(backup.SetVerifyDeadlineForTest(300 * time.Millisecond))
				t.Cleanup(backup.SetOnPruneForTest(func() { <-stalled }))
			},
			says: []string{"what it removed is not known, " + roomNothing + "; " + backup.ErrPruneGivenUp.Error(), "snapshot: " + roomDiskFull}},
		{name: "another process holds the backups folder", faults: []error{full}, code: 1, left: 2, unsaid: "0 older",
			arrange: func(t *testing.T, root string, _ <-chan struct{}) {
				f, err := fsutil.OpenLockFile(root, backup.LockFileName)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = f.Close() })
				if err := fsutil.TryLock(f); err != nil {
					t.Fatal(err)
				}
			},
			says: []string{"the prune to make room did not run, so nothing was removed, " + roomNothing + "; " + backup.ErrBackupsBusy.Error() + "\n",
				"snapshot: " + roomDiskFull}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfgPath, _, root := roomInstall(t, 2, tc.faults...)
			stalled, done := make(chan struct{}), make(chan struct{})
			if tc.arrange != nil {
				tc.arrange(t, root, stalled)
			}
			t.Cleanup(func() { awaitHoldsLetGo(t, root) }) // before the seams are put back
			drainLoopOnCleanup(t, func() { close(stalled) }, done, "bridge backup")
			var stdout, stderr safeBuffer
			var code int // written before done closes
			go func() {
				defer close(done)
				code = backupCmd([]string{"--config", cfgPath, "--keep", "2"}, &stdout, &stderr)
			}()
			select {
			case <-done:
			case <-time.After(startupPassBound):
				t.Fatalf("bridge backup did not answer; stderr %s", stderr.String())
			}
			written := strings.Contains(stdout.String(), "Snapshot written: ")
			if left := len(snapshotDirs(t, root)); code != tc.code || left != tc.left || written != (tc.code == 0) {
				t.Errorf("bridge backup = %d and left %d snapshots, want %d and %d\nstdout %s\nstderr %s",
					code, left, tc.code, tc.left, stdout.String(), stderr.String())
			}
			requireSaid(t, stderr.String(), tc.says, tc.unsaid)
		})
	}
}

// TestTheFirstBridgeBackupSaysThatItsDiskIsFull: an install's first bridge
// backup, on a disk with no room for the backups folder itself, tries once,
// says that the disk is full, that nothing was removed and what to do, with
// the error's errno and no word of a failed prune, and exits 1; the folder is
// still absent.
func TestTheFirstBridgeBackupSaysThatItsDiskIsFull(t *testing.T) {
	cfgPath, _, root := backupInstall(t)
	refused, requireAbsent := backuptest.NoRoomForBackups(t, root, backuptest.VolumeFull())
	t.Cleanup(func() { awaitNoHolds(t, "the backup's holds were not let go") }) // before the seam is put back
	var stdout, stderr safeBuffer
	code := backupCmd([]string{"--config", cfgPath, "--keep", "2"}, &stdout, &stderr)
	want := "snapshot: " + roomNoneGone + roomNothing + "\n" +
		"snapshot: the disk that holds the backups is full: free space there, or keep fewer snapshots (create backups root: " + refused.Error() + ")\n"
	if code != 1 || stdout.String() != "" || stderr.String() != want {
		t.Errorf("bridge backup = %d\nstdout %s\nstderr %s\nwant 1, no snapshot, and stderr\n%s", code, stdout.String(), stderr.String(), want)
	}
	requireAbsent()
}

// TestTheTickerSaysTheRoomItMade: serve's ticker says the same line, and asks
// its provider for the retention again at each of the pass's two prunes. A
// pass that kept nothing names what ended it and leaves the run state no
// counts, and one the shutdown stopped as it made room says no failure.
func TestTheTickerSaysTheRoomItMade(t *testing.T) {
	full := backuptest.DiskFull(t)
	denied := &os.PathError{Op: "open", Path: "bridge.db", Err: fs.ErrPermission}
	const failed = "backup (startup): snapshot failed: "
	for _, tc := range []struct {
		name   string
		faults []error
		kept   int
		keeps  []int // what the provider answers, one an ask
		stop   bool  // the shutdown comes as the prune begins
		left   int
		says   []string
		unsaid string
	}{
		{name: "recovered", faults: []error{full}, kept: 2, keeps: []int{2, 2}, left: 2,
			says: []string{"backup (startup): " + roomOneGone + roomWritten}, unsaid: failed},
		{name: "its number changes between the two prunes", faults: []error{full}, kept: 3, keeps: []int{3, 1}, left: 1,
			says: []string{"backup (startup): " + roomOneGone + roomWritten}, unsaid: failed},
		{name: "still full", faults: []error{full, full}, kept: 2, keeps: []int{2}, left: 1,
			says: []string{"backup (startup): " + roomOneGone + roomNothing + "\n", failed + roomDiskFull}},
		{name: "a permission second", faults: []error{full, denied}, kept: 2, keeps: []int{2}, left: 1,
			says: []string{"backup (startup): " + roomOneGone + roomNothing + "\n", failed + roomDenied}, unsaid: "is full"},
		{name: "stopped as it makes room", faults: []error{full, full}, kept: 2, keeps: []int{2}, stop: true, left: 2,
			says: []string{"backup (startup): " + roomNoneGone + roomNothing + "\n"}, unsaid: failed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, dataDir, root := roomInstall(t, tc.kept, tc.faults...)
			ctx, cancel := context.WithCancel(context.Background())
			if tc.stop {
				t.Cleanup(backup.SetOnPruneForTest(cancel))
			}
			t.Cleanup(func() { awaitHoldsLetGo(t, root) }) // before the seams are put back
			done := make(chan struct{})
			drainLoopOnCleanup(t, cancel, done, "the backup ticker")
			var stdout, stderr safeBuffer
			var asked atomic.Int32
			keep := func() int { return tc.keeps[min(int(asked.Add(1)), len(tc.keeps))-1] }
			status := &sweepStatus[struct{}]{}
			go func() {
				defer close(done)
				runBackupTicker(ctx, backup.Sources{DataDir: dataDir, ManifestDB: manifest.DefaultDBPath(dataDir)}, keep,
					staticInterval(24*time.Hour), nil, &stdout, &stderr, status)
			}()
			ended := func() bool { _, _, end, _, _ := status.snapshot(); return !end.IsZero() }
			for deadline := time.Now().Add(startupPassBound); !ended(); time.Sleep(5 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatalf("the startup pass did not finish; stderr %s", stderr.String())
				}
			}
			cancel()
			waitClosed(t, done, "the backup ticker")
			if left, n := len(snapshotDirs(t, root)), int(asked.Load()); left != tc.left || n != len(tc.keeps) {
				t.Errorf("the pass left %d snapshots and asked for its retention %d times, want %d and %d\nstdout %s\nstderr %s",
					left, n, tc.left, len(tc.keeps), stdout.String(), stderr.String())
			}
			if _, _, _, _, counts := status.snapshot(); (counts != nil) != (len(tc.keeps) == 2) {
				t.Errorf("the run state's counts are %v", counts)
			}
			requireSaid(t, stderr.String(), tc.says, tc.unsaid)
		})
	}
}
