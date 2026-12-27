// Package backuptest parks a SQLite VACUUM in the middle of its copy, so a
// test can cancel a snapshot while the copy is running rather than before it
// starts. Like net/http/httptest it is imported only by tests, so none of it
// reaches the binary.
//
// The park is internal/sqlitetest's collation. VACUUM copies an index with an
// append fast path that compares no keys, EXCEPT an index with a column whose
// collation is not BINARY: SQLite rebuilds that one with ordinary seeks,
// because a collation may have been redefined since the keys were written
// (insert.c, xferOptimization). Every seek calls the collation, and that
// collation is a Go function. So a VACUUM of a database WriteSource wrote
// calls back into sqlitetest mid-copy, with its destination file already
// created, and a test can stop it there with no hook in production code.
package backuptest

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/backup"
	"github.com/acoseac/1-bit-bridge/internal/dsn"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/sqlitetest"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// sourceRows is how many rows WriteSource writes. A VACUUM compares keys only
// from the second row on, and ReleaseUntil needs enough comparisons to give
// the driver's interrupt several chances to land (see its docblock).
const sourceRows = 32

// WriteSource makes the SQLite database at path a bridge store, as the
// bridge's own open makes it (manifest.OpenStore: the whole migration
// ladder), so a snapshot of it passes a verification's schema check (backlog
// B653), and adds to it a table whose index is ordered under the park's
// collation, so a VACUUM of that database compares keys through sqlitetest.
// It opens the database in WAL mode, as the bridge opens its own manifest
// database.
//
// path is a data dir's database, manifest.DefaultDBPath of the folder it is
// in, which is where every store the bridge opens lives (cmd/bridge's
// TestEveryStoreTheBridgeOpensIsItsDataDirsDatabase), and it is opened as
// that.
//
// Call it before ParkVacuum: writing the rows compares keys too.
func WriteSource(t testing.TB, path string) {
	t.Helper()
	if sqlitetest.Armed() {
		t.Fatal("backuptest: WriteSource with a Park armed would park its own inserts")
	}
	dataDir := filepath.Dir(path)
	if manifest.DefaultDBPath(dataDir) != filepath.Clean(path) {
		t.Fatalf("backuptest: %s is not a data dir's database (%s)", path, manifest.DefaultDBPath(dataDir))
	}
	st, err := manifest.OpenStore(manifest.DefaultDBPath(dataDir))
	if err != nil {
		t.Fatalf("backuptest: open the store %s: %v", path, err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("backuptest: close the store %s: %v", path, err)
	}
	db, err := sql.Open("sqlite", dsn.File(path, "_pragma=journal_mode(WAL)"))
	if err != nil {
		t.Fatalf("backuptest: open %s: %v", path, err)
	}
	defer db.Close()
	for _, stmt := range []string{
		`CREATE TABLE parked (k TEXT)`,
		`CREATE INDEX parked_k ON parked (k COLLATE ` + sqlitetest.Collation + `)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("backuptest: %s: %v", stmt, err)
		}
	}
	for i := 0; i < sourceRows; i++ {
		if _, err := db.Exec(`INSERT INTO parked (k) VALUES (?)`, fmt.Sprintf("key-%02d", i)); err != nil {
			t.Fatalf("backuptest: insert row %d: %v", i, err)
		}
	}
}

// ParkVacuum arms a sqlitetest Park, and disarms it when the test ends. Wait
// then returns once a VACUUM is in the middle of copying WriteSource's index,
// with its destination file on disk.
func ParkVacuum(t testing.TB) *sqlitetest.Park {
	t.Helper()
	return sqlitetest.Arm(t)
}

// DiskFull answers the driver's own error of a statement that found no room,
// SQLite's SQLITE_FULL, got from a database of the test's own held to four
// pages, for a test to stand in for a step of a capture
// (backup.SetCaptureFaultForTest).
func DiskFull(t testing.TB) error {
	t.Helper()
	db, err := sql.Open("sqlite", dsn.File(filepath.Join(t.TempDir(), "full.db"), "_pragma=max_page_count(4)"))
	if err != nil {
		t.Fatalf("backuptest: open a database to fill: %v", err)
	}
	defer db.Close()
	_, err = db.Exec(`CREATE TABLE filled AS SELECT zeroblob(1 << 20) AS b`)
	var se *sqlite.Error
	if !errors.As(err, &se) || se.Code()&0xff != sqlite3.SQLITE_FULL {
		t.Fatalf("backuptest: a database held to four pages answered %v, want SQLITE_FULL", err)
	}
	return err
}

// VolumeFull is the platform's own error of a volume with no room left.
func VolumeFull() syscall.Errno {
	if runtime.GOOS == "windows" {
		return syscall.Errno(112) // ERROR_DISK_FULL: the ENOSPC Go names there is its own
	}
	return syscall.ENOSPC
}

// NoRoomForBackups refuses with errno every making of the backups folder root,
// which is not there yet, until the test ends (backup.SetMkdirBackupsForTest),
// as a volume with no room for it does. It answers that refusal, and a check
// that the making was tried once and left root absent. Call it before
// registering what drains the test's captures, so that the seam is put back
// after them.
func NoRoomForBackups(t testing.TB, root string, errno syscall.Errno) (refused error, requireAbsent func()) {
	t.Helper()
	var makings atomic.Int32
	refused = &os.PathError{Op: "mkdir", Path: backup.BackupsDirName, Err: errno}
	t.Cleanup(backup.SetMkdirBackupsForTest(func(string, os.FileMode) error {
		makings.Add(1)
		return refused
	}))
	return refused, func() {
		t.Helper()
		if _, err := os.Lstat(root); makings.Load() != 1 || !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the backups folder's making was tried %d time(s), and the folder answers %v; want once, and none there", makings.Load(), err)
		}
	}
}

// AwaitIdle waits for retained backup workers after their callers have been
// joined. Call it before restoring process-wide seams or closing fixtures.
func AwaitIdle(t testing.TB) {
	t.Helper()
	by := time.Now().Add(30 * time.Second)
	for backup.ActiveHoldsForTest() != 0 {
		if time.Now().After(by) {
			t.Fatal("backup workers did not release their holds")
		}
		time.Sleep(time.Millisecond)
	}
}
