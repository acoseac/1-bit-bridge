package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/backup"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// installState is what a restore into the install at cfgPath, whose data dir
// is dataDir, can change: what the config's folder and the data dir hold, but
// the data dir's lock, which bridge restore takes before anything else, and
// the bytes of every regular file in the data dir and of the config.
type installState struct {
	listing map[string][]string
	bytes   map[string][]byte
}

// readInstallState reads installState for the install at cfgPath.
func readInstallState(t *testing.T, cfgPath, dataDir string) installState {
	t.Helper()
	s := installState{listing: map[string][]string{}, bytes: map[string][]byte{}}
	for _, dir := range []string{filepath.Dir(cfgPath), dataDir} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, e := range entries {
			if e.Name() == serveLockFileName {
				continue
			}
			names = append(names, e.Name())
			if dir == dataDir && e.Type().IsRegular() {
				data, err := os.ReadFile(filepath.Join(dir, e.Name()))
				if err != nil {
					t.Fatal(err)
				}
				s.bytes[filepath.Join(dir, e.Name())] = data
			}
		}
		sort.Strings(names)
		s.listing[dir] = names
	}
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	s.bytes[cfgPath] = data
	return s
}

// requireInstallUntouched fails the test for each change a refused restore
// made to the install at cfgPath since before was read.
func requireInstallUntouched(t *testing.T, cfgPath, dataDir string, before installState) {
	t.Helper()
	now := readInstallState(t, cfgPath, dataDir)
	for dir, names := range before.listing {
		if !slices.Equal(now.listing[dir], names) {
			t.Errorf("the refused restore changed what %s holds: %v, was %v", dir, now.listing[dir], names)
		}
	}
	for p, data := range before.bytes {
		if !bytes.Equal(now.bytes[p], data) {
			t.Errorf("the refused restore wrote %s", p)
		}
	}
}

// holdBackupsLockElsewhere holds the lock of the backups folder at root as
// another process's verification or prune holds it: an open of its own, which
// every other open of the file is refused beside.
func holdBackupsLockElsewhere(t *testing.T, root string) (release func()) {
	t.Helper()
	f, err := fsutil.OpenLockFile(root, backup.LockFileName)
	if err != nil {
		t.Fatal(err)
	}
	if err := fsutil.TryLock(f); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	release = sync.OnceFunc(func() { _ = fsutil.Unlock(f); _ = f.Close() })
	t.Cleanup(release)
	return release
}

// TestBridgeRestoreSaysWhyTheSnapshotsFolderRefusedIt: bridge restore of
// install A's snapshot into install B is refused, exit 1, B as it was, while
// the folder that holds the snapshot cannot be locked, each kind in the words
// bridge backup --verify gives it (backlog B826): a check that did not end in
// another process (its marker beside the lock it holds), another verification
// or prune holding the lock for all of the restore's wait, and a folder where
// no lock can be had (read-only media).
func TestBridgeRestoreSaysWhyTheSnapshotsFolderRefusedIt(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(t *testing.T, root string)
		want []string
	}{
		{"a check that did not end in another process", func(t *testing.T, root string) {
			holdBackupsLockElsewhere(t, root)
			data, err := json.Marshal(backup.StuckCheck{Snapshot: "a snapshot", Step: "its check", Since: time.Now().UTC()})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, backup.StuckMarkerName), data, 0o644); err != nil {
				t.Fatal(err)
			}
		}, []string{"did not end still holds them", "nothing was restored", "restart the bridge that keeps those snapshots"}},
		{"another verification or prune past the wait", func(t *testing.T, root string) {
			prev := verifyCmdLockWait
			verifyCmdLockWait = 200 * time.Millisecond
			t.Cleanup(func() { verifyCmdLockWait = prev })
			holdBackupsLockElsewhere(t, root)
		}, []string{"holds their lock", "nothing was restored", "run this again once it ends"}},
		{"no lock to be had", func(t *testing.T, root string) {
			t.Cleanup(backup.SetOpenBackupsLockForTest(func(dir, name string) (*os.File, error) {
				if dir == root {
					return nil, &fs.PathError{Op: "open", Path: filepath.Join(dir, name), Err: syscall.EROFS}
				}
				return fsutil.OpenLockFile(dir, name)
			}))
		}, []string{"no lock could be had", "nothing was restored", "copy the snapshot"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, snapA := seedRestorableInstall(t, closedAdminAddr(t))
			cfgB, dataB, _ := seedRestorableInstall(t, closedAdminAddr(t))
			root, err := fsutil.ResolveLinks(filepath.Dir(snapA))
			if err != nil {
				t.Fatal(err)
			}
			before := readInstallState(t, cfgB, dataB)
			tc.set(t, root)
			code, stdout, stderr := runRestoreYes(t, cfgB, snapA)
			if code != 1 || strings.Contains(stdout, "Restore complete") {
				t.Errorf("bridge restore beside %s = %d\nstdout:\n%s\nstderr:\n%s", tc.name, code, stdout, stderr)
			}
			for _, want := range tc.want {
				if !strings.Contains(stderr, want) {
					t.Errorf("bridge restore beside %s does not say %q:\n%s", tc.name, want, stderr)
				}
			}
			requireInstallUntouched(t, cfgB, dataB, before)
		})
	}
}

// TestBridgeRestoreRefusesBeforeItsPromptWhileAHoldGivenUpHoldsTheSnapshot: a
// hold given up in this process that still holds the folder of the snapshot
// (a prune whose removals stopped answering) refuses bridge restore at once,
// before anything reads the snapshot and before its prompt, exit 1, B as it
// was: the read could hang on the mount the hold's step stalled on. Its
// control drops that first check: the command then reads the snapshot and
// asks for its confirmation.
func TestBridgeRestoreRefusesBeforeItsPromptWhileAHoldGivenUpHoldsTheSnapshot(t *testing.T) {
	_, _, snapA := seedRestorableInstall(t, closedAdminAddr(t))
	cfgB, dataB, _ := seedRestorableInstall(t, closedAdminAddr(t))
	root := filepath.Dir(snapA)
	before := readInstallState(t, cfgB, dataB)
	t.Cleanup(backup.SetVerifyDeadlineForTest(300 * time.Millisecond))
	stalled := make(chan struct{})
	var letGo sync.Once
	t.Cleanup(backup.SetOnPruneForTest(func() { <-stalled }))
	callerDone := make(chan struct{})
	drainLoopOnCleanup(t, func() { letGo.Do(func() { close(stalled) }) }, callerDone, "backup prune")
	t.Cleanup(func() {
		letGo.Do(func() { close(stalled) })
		waitClosed(t, callerDone, "backup prune")
		awaitHoldsLetGo(t, root)
	})
	pruned := make(chan error, 1)
	go func() {
		defer close(callerDone)
		_, err := backup.Prune(root, 1)
		pruned <- err
	}()
	select {
	case err := <-pruned:
		if !errors.Is(err, backup.ErrPruneGivenUp) {
			t.Fatalf("premise: the prune answered %v, want it given up", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("premise: the prune whose removals hang was never given up")
	}
	awaitMarked(t, root)

	var stdout, stderr strings.Builder
	code := restoreCmd(context.Background(), []string{"--config", cfgB, snapA}, strings.NewReader(""), &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "did not end still holds them") || !strings.Contains(stderr.String(), "a prune") {
		t.Errorf("bridge restore beside a prune given up = %d\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	if strings.Contains(stderr.String(), "Type 'yes'") || strings.Contains(stdout.String(), "Restore from") {
		t.Errorf("bridge restore asked for its confirmation before it refused:\nstdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
	}
	requireInstallUntouched(t, cfgB, dataB, before)
}

// TestBridgeRestoreRefusesASnapshotPrunedWhileItAsked: bridge restore reads
// the snapshot before its prompt, and the snapshot is removed while the prompt
// waits, as a prune would. Answered, the restore finds it gone under its
// folder's lock, before it completes the player seal B left incomplete, and
// is refused, exit 1, saying so: B as it was, its seal's markers included.
// Red on main, which completed the seal (player-initialized written) before it
// read the snapshot's manifest again.
func TestBridgeRestoreRefusesASnapshotPrunedWhileItAsked(t *testing.T) {
	_, _, snapA := seedRestorableInstall(t, closedAdminAddr(t))
	cfgB, dataB, _ := seedRestorableInstall(t, closedAdminAddr(t))
	// A discard whose second record never landed: its next lifecycle
	// operation completes it, writing player-initialized.
	if err := os.WriteFile(filepath.Join(dataB, "player-floor-discarded.json"), []byte(`{"version":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	before := readInstallState(t, cfgB, dataB)

	pr, pw := io.Pipe()
	t.Cleanup(func() { pw.Close() })
	var stdout, stderr safeBuffer
	done := make(chan int, 1)
	go func() {
		done <- restoreCmd(context.Background(), []string{"--config", cfgB, snapA}, pr, &stdout, &stderr)
	}()
	waitForRestorePrompt(t, &stderr, done)
	if err := os.RemoveAll(snapA); err != nil {
		t.Fatal(err)
	}
	if _, err := pw.Write([]byte("yes\n")); err != nil {
		t.Fatal(err)
	}
	var code int
	select {
	case code = <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("the restore never answered")
	}
	if code != 1 || !strings.Contains(stderr.String(), "no longer there") || !strings.Contains(stderr.String(), "choose another snapshot") {
		t.Errorf("bridge restore of a snapshot removed while it asked = %d\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	if _, err := os.Lstat(filepath.Join(dataB, "player-initialized")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the refused restore completed B's player seal: %v", err)
	}
	requireInstallUntouched(t, cfgB, dataB, before)
}

// TestBridgeRestoreSaysASnapshotItFoundBusyIsBusy: bridge restore whose look
// before its prompt found the snapshot's manifest busy past the read's retries
// (backup.ErrSnapshotBusy) says so and to run it again in a moment, exit 1,
// never that the path holds no snapshot, and asks nothing; one whose look its
// stop ended says the stop, exit 1, asking nothing (backlog B898). The look's
// own answers are internal/backup's TestTheLookBeforeThePromptReadsABusyManifestAgain.
// It restores into an install of its own (B653 PR 2a's fourth round), whose
// config, data dir lock, store lock and journal come before the look, and
// resolves no config outside its temp dirs (isolateConfigEnv): run without
// --config, it finds none on any platform and fails, where it once loaded the
// host's own bridge.yaml and took that data dir's locks.
func TestBridgeRestoreSaysASnapshotItFoundBusyIsBusy(t *testing.T) {
	isolateConfigEnv(t)
	cfg, _, snap := seedRestorableInstall(t, closedAdminAddr(t))
	for _, tc := range []struct {
		name   string
		answer error
		want   string
	}{
		{"busy", fmt.Errorf("%w: file was busy", backup.ErrSnapshotBusy), fmt.Sprintf("restore: %q was busy (its manifest was being "+
			"written, or held by another program, most likely a virus scanner): run this again in a moment\n", snap)},
		{"stopped", fmt.Errorf("the look was stopped: %w", context.Canceled), context.Canceled.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prev := checkRestoreSource
			checkRestoreSource = func(context.Context, string, time.Duration) error { return tc.answer }
			t.Cleanup(func() { checkRestoreSource = prev })
			var stdout, stderr strings.Builder
			code := restoreCmd(context.Background(), []string{"--config", cfg, snap}, strings.NewReader("yes\n"), &stdout, &stderr)
			if code != 1 || !strings.Contains(stderr.String(), tc.want) || strings.Contains(stderr.String(), "not a recognized snapshot") ||
				strings.Contains(stderr.String(), "Type 'yes'") || stdout.Len() != 0 {
				t.Errorf("bridge restore whose look answered %v = %d\nstdout:\n%s\nstderr:\n%s", tc.answer, code, stdout.String(), stderr.String())
			}
		})
	}
}

// TestBridgeRestoreSaysWhatIsWrongBeforeItAsks (backlog B871): bridge restore,
// with --yes or without, asks nothing and begins no restore of a snapshot a
// newer bridge wrote, whatever the shape of its other fields, nor of one this
// user may not read: exit 1, naming the snapshot as given and the cause. What
// shows that no snapshot is there keeps its one line and exit 2. A disk's
// error is TestTheLookBeforeThePromptSaysAStopAndAFailedRead's, internal/backup.
func TestBridgeRestoreSaysWhatIsWrongBeforeItAsks(t *testing.T) {
	cfg, _, _ := seedRestorableInstall(t, closedAdminAddr(t))
	begun, prev := 0, restoreWithOptions
	restoreWithOptions = func(string, backup.Targets, backup.RestoreOptions) error { begun++; return nil }
	t.Cleanup(func() { restoreWithOptions = prev })
	manifestOf := func(snap string) string { return filepath.Join(snap, backup.ManifestFile) }
	holds := func(body string) func(string) error {
		return func(snap string) error {
			return errors.Join(os.Mkdir(snap, 0o700), os.WriteFile(manifestOf(snap), []byte(body), 0o600))
		}
	}
	newer, known := fmt.Sprintf(`{"schemaVersion":%d,"files":`, backup.SchemaVersion+1), holds(fmt.Sprintf(`{"schemaVersion":%d}`, backup.SchemaVersion))
	versions := []string{"a newer bridge", fmt.Sprintf("v%d,", backup.SchemaVersion+1), fmt.Sprintf("v%d)", backup.SchemaVersion), "update this bridge first"}
	denied := []string{"could not be read", syscall.EACCES.Error()}
	for _, tc := range []struct {
		name string
		make func(snap string) error
		deny func(snap string) string // what this user may then not read
		says []string                 // none for exit 2's one line
	}{
		{"a newer schema", holds(newer + `["tokens.json"]}`), nil, versions},
		{"a newer schema with its files in another shape", holds(newer + `[{"name":"tokens.json"}]}`), nil, versions},
		{"a folder above it that may not be crossed", known, filepath.Dir, denied},
		{"a manifest that may not be read", known, manifestOf, denied},
		{"a missing folder", func(string) error { return nil }, nil, nil},
		{"a plain file", func(snap string) error { return os.WriteFile(snap, nil, 0o600) }, nil, nil},
		{"a plain file above it", func(snap string) error {
			return errors.Join(os.Remove(filepath.Dir(snap)), os.WriteFile(filepath.Dir(snap), nil, 0o600))
		}, nil, nil},
		{"a folder named manifest.json", func(snap string) error { return os.MkdirAll(manifestOf(snap), 0o700) }, nil, nil},
		{"broken JSON", holds("{not json"), nil, nil},
		{"JSON that is no object", holds("[]"), nil, nil},
		{"a version of another type", holds(`{"schemaVersion":"3"}`), nil, nil},
		{"schema 0", holds(`{"schemaVersion":0}`), nil, nil},
	} {
		for _, args := range [][]string{{"--config", cfg}, {"--config", cfg, "--yes"}} {
			t.Run(tc.name+strings.Join(args[2:], ""), func(t *testing.T) {
				snap := filepath.Join(t.TempDir(), "backups", "20261225T000000Z")
				if err := errors.Join(os.Mkdir(filepath.Dir(snap), 0o700), tc.make(snap)); err != nil {
					t.Fatal(err)
				}
				if tc.deny != nil {
					if runtime.GOOS == "windows" || os.Geteuid() == 0 {
						t.Skip("needs a mode that refuses this user a read, which Windows has none of and root passes")
					}
					if err := os.Chmod(tc.deny(snap), 0); err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = os.Chmod(tc.deny(snap), 0o700) })
				}
				begun = 0
				var stdout, stderr strings.Builder
				code := restoreCmd(context.Background(), append(args, snap), strings.NewReader("yes\n"), &stdout, &stderr)
				said := stderr.String()
				ok := code == 2 && said == fmt.Sprintf("restore: %q is not a recognized snapshot directory (no readable manifest.json with a supported schema)\n", snap)
				if tc.says != nil {
					ok = code == 1 && saysPath(said, snap) && strings.HasSuffix(said, "; nothing was restored\n") && !strings.Contains(said, "not a recognized snapshot")
				}
				for _, want := range tc.says {
					ok = ok && strings.Contains(said, want)
				}
				if !ok || begun != 0 || stdout.Len() != 0 || strings.Contains(said, "Type 'yes'") {
					t.Errorf("bridge restore = %d, %d restores begun, want it to say %q\nstdout:\n%s\nstderr:\n%s", code, begun, tc.says, stdout.String(), said)
				}
			})
		}
	}
}
