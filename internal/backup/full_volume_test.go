package backup_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/backup"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// smallVolumeEnv names a directory on a small filesystem the test may fill,
// where it cannot make one itself: on Linux a tmpfs, as for
// internal/transcode/full_volume_test.go, whose variable it is.
const smallVolumeEnv = "BRIDGE_TEST_SMALL_VOLUME"

// smallVolume is a folder of the test's own on a small volume it may fill: one
// in the directory smallVolumeEnv names, or on the disk image the test makes
// on macOS. Anywhere else the test is skipped.
func smallVolume(t *testing.T) string {
	t.Helper()
	at := os.Getenv(smallVolumeEnv)
	if at == "" {
		hdiutil, err := exec.LookPath("hdiutil")
		if runtime.GOOS != "darwin" || err != nil {
			t.Skipf("no small volume to fill: set %s to a directory on a small filesystem (a tmpfs)", smallVolumeEnv)
		}
		img := filepath.Join(t.TempDir(), "small.dmg")
		at = filepath.Join(filepath.Dir(img), "mnt")
		run := func(args ...string) string {
			if out, err := exec.Command(hdiutil, args...).CombinedOutput(); err != nil {
				return "hdiutil " + args[0] + ": " + err.Error() + ": " + strings.TrimSpace(string(out))
			}
			return ""
		}
		if refused := run("create", "-quiet", "-size", "16m", "-fs", "HFS+", "-layout", "NONE", "-volname", "b1811", img); refused != "" {
			t.Skip(refused)
		}
		if refused := run("attach", "-quiet", "-nobrowse", "-noautoopen", "-mountpoint", at, img); refused != "" {
			t.Skip(refused)
		}
		t.Cleanup(func() {
			if refused := run("detach", "-force", at); refused != "" {
				t.Error(refused)
			}
		})
	}
	dir, err := os.MkdirTemp(at, "b1811-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// fillVolume writes a file into dir until its volume has no room, and cuts it
// so that about leave bytes are free.
func fillVolume(t *testing.T, dir string, leave int64) {
	t.Helper()
	f, err := os.Create(filepath.Join(dir, "filler"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var size int64
	for chunk := make([]byte, 64<<10); err == nil; {
		var n int
		n, err = f.Write(chunk)
		if size += int64(n); size > 64<<20 {
			t.Fatalf("%s is on no small volume: it took %d bytes and has room", dir, size)
		}
	}
	if !errors.Is(err, volumeFull[0]) {
		t.Fatalf("fill %s: %v", dir, err)
	}
	if err := f.Truncate(size - leave); err != nil {
		t.Fatal(err)
	}
}

// sqliteCode is the primary code of SQLite's own error in err, and SQLITE_OK
// where it holds none.
func sqliteCode(err error) int {
	var se *sqlite.Error
	if !errors.As(err, &se) {
		return sqlite3.SQLITE_OK
	}
	return se.Code() & 0xff
}

// TestAPassRecoversOnARealFullVolume: on a volume with room for a third of a
// snapshot, SQLite's own VACUUM INTO answers SQLITE_FULL, the code the pass
// tells a full disk by, and the pass makes room and keeps a verified snapshot.
func TestAPassRecoversOnARealFullVolume(t *testing.T) {
	volume := smallVolume(t)
	src := storeWithTracks(t, 100)
	src.DataDir = resolvedTestDir(t, volume)
	root := filepath.Join(src.DataDir, backup.BackupsDirName)
	oldest, older, newest := verifiedSnapshot(t, src), verifiedSnapshot(t, src), verifiedSnapshot(t, src)
	copied, err := os.Stat(filepath.Join(oldest, backup.ManifestDBFileName))
	if err != nil {
		t.Fatal(err)
	}
	fillVolume(t, volume, copied.Size()/3)
	res := watchPass(t, root).take(t, t.Context(), src, 3, 2, 2)
	if sqliteCode(res.Room.Full) != sqlite3.SQLITE_FULL {
		t.Errorf("the full volume answered %v, want SQLITE_FULL", res.Room.Full)
	}
	if !res.Kept() || !res.Verify.Record.Passes() || res.Room.Prune.Deleted != 1 {
		t.Fatalf("the pass kept %q, answered %v and made room as %+v", res.Dir, res.CaptureErr, res.Room)
	}
	requireFolders(t, "after the pass", folders(t, root), []string{filepath.Base(older), filepath.Base(newest), filepath.Base(res.Dir)})
}
