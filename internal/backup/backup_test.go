package backup_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/adminauth"
	"github.com/acoseac/1-bit-bridge/internal/backup"
	"github.com/acoseac/1-bit-bridge/internal/dsn"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"golang.org/x/crypto/bcrypt"
	_ "modernc.org/sqlite"
)

// writeSnapshotManifest hand-writes a minimal valid manifest.json into
// dir (marking it a "completed" snapshot for List / ReapOrphans). Uses
// the exported Manifest shape so the schema tracks backup.SchemaVersion.
func writeSnapshotManifest(t *testing.T, dir string, files ...string) {
	t.Helper()
	data, err := json.Marshal(backup.Manifest{
		SchemaVersion: backup.SchemaVersion,
		Files:         files,
	})
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, backup.ManifestFile), data, 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
}

// Snapshot must capture every present input file, write a manifest
// describing them, and produce a directory under
// <dataDir>/backups/<timestamp>/.
func TestSnapshotCapturesAllProvidedFiles(t *testing.T) {
	dataDir := t.TempDir()
	src := primeLiveState(t, dataDir)

	dst, err := backup.Snapshot(t.Context(), src)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}

	// Dir layout
	if !pathExists(t, dst) {
		t.Fatalf("snapshot dir %q does not exist", dst)
	}
	if !pathExists(t, filepath.Join(dst, "bridge.db")) {
		t.Errorf("snapshot missing bridge.db")
	}
	if !pathExists(t, filepath.Join(dst, "tokens.json")) {
		t.Errorf("snapshot missing tokens.json")
	}
	if !pathExists(t, filepath.Join(dst, "server.crt")) {
		t.Errorf("snapshot missing server.crt")
	}
	if !pathExists(t, filepath.Join(dst, "server.key")) {
		t.Errorf("snapshot missing server.key")
	}
	if !pathExists(t, filepath.Join(dst, "bridge.yaml")) {
		t.Errorf("snapshot missing bridge.yaml")
	}
	if !pathExists(t, filepath.Join(dst, backup.ManifestFile)) {
		t.Fatalf("snapshot missing manifest.json")
	}

	// Permissions: snapshot dir 0700, files 0600.
	//
	// POSIX bits are ADVISORY on Windows — Go synthesises 0777/0666 from
	// the read-only attribute, and the real protection is the NTFS ACL on
	// the per-user %LOCALAPPDATA% profile (CLAUDE.md, PR #63). The
	// snapshot still CONTAINS the right files there, which is what the
	// rest of this test checks; only the numeric mode is unassertable.
	if runtime.GOOS != "windows" {
		if got := mode(t, dst); got&0o777 != 0o700 {
			t.Errorf("snapshot dir mode = %o, want 0700", got&0o777)
		}
		for _, name := range []string{"bridge.db", "tokens.json", "server.crt", "server.key"} {
			if got := mode(t, filepath.Join(dst, name)); got&0o777 != 0o600 {
				t.Errorf("snapshot file %s mode = %o, want 0600", name, got&0o777)
			}
		}
	}
}

// VACUUM INTO must produce a working SQLite database that round-trips
// the data we put in the live db. This is what makes a restore
// useful — a snapshot of a corrupt clone is only as good as the
// fidelity of the copy.
func TestSnapshotPreservesManifestDBContents(t *testing.T) {
	dataDir := t.TempDir()
	src := primeLiveState(t, dataDir)

	// Write a recognizable row to the live db so we can read it
	// back out of the snapshot.
	dbPath := src.ManifestDB
	live, err := sql.Open("sqlite", dsn.File(dbPath, "_pragma=journal_mode(WAL)"))
	if err != nil {
		t.Fatalf("open live db: %v", err)
	}
	if _, err := live.Exec(`CREATE TABLE bk_test (k TEXT PRIMARY KEY, v TEXT)`); err != nil {
		t.Fatalf("create test table: %v", err)
	}
	if _, err := live.Exec(`INSERT INTO bk_test VALUES ('canary','round-trip-me')`); err != nil {
		t.Fatalf("insert canary: %v", err)
	}
	live.Close()

	dst, err := backup.Snapshot(t.Context(), src)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}

	snap, err := sql.Open("sqlite", dsn.File(filepath.Join(dst, "bridge.db"), "mode=ro"))
	if err != nil {
		t.Fatalf("open snapshot db: %v", err)
	}
	defer snap.Close()
	var v string
	if err := snap.QueryRow(`SELECT v FROM bk_test WHERE k='canary'`).Scan(&v); err != nil {
		t.Fatalf("read canary from snapshot: %v", err)
	}
	if v != "round-trip-me" {
		t.Errorf("snapshot lost canary row: got %q", v)
	}
}

// A failed (here: cancelled) Snapshot must reap its partial snapshot
// dir. List skips manifest-less dirs, so a leaked partial — which
// contains a full DB copy — would be invisible to Prune forever and
// accumulate unbounded across failures.
func TestSnapshotFailureReapsPartialDir(t *testing.T) {
	dataDir := t.TempDir()
	src := primeLiveState(t, dataDir)

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // VACUUM INTO observes the cancellation and fails

	// The cancellation itself, not merely an error: the serve-side ticker
	// keys its silence on errors.Is(err, context.Canceled), so a wrap that
	// dropped it would turn every shutdown into a reported failure.
	if _, err := backup.Snapshot(ctx, src); !errors.Is(err, context.Canceled) {
		t.Fatalf("Snapshot with a cancelled ctx: err = %v, want context.Canceled", err)
	}

	backupsRoot := filepath.Join(dataDir, backup.BackupsDirName)
	entries, err := os.ReadDir(backupsRoot)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return // root never created — also fine, nothing leaked
		}
		t.Fatalf("read backups root: %v", err)
	}
	for _, e := range entries {
		t.Errorf("failed snapshot leaked %q under backups root", e.Name())
	}
}

// Restoring into fresh paths must reproduce the live state byte-for-
// byte for the simple files (tokens.json, cert, key, yaml). The
// db gets its own end-to-end test.
func TestRestoreRoundTripsSimpleFiles(t *testing.T) {
	dataDir := t.TempDir()
	src := primeLiveState(t, dataDir)
	originalTokens := readBytes(t, src.TokensJSON)
	originalCert := readBytes(t, src.ServerCert)

	dst, err := backup.Snapshot(t.Context(), src)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}

	// Wipe the live state and restore.
	for _, p := range []string{src.TokensJSON, src.ServerCert, src.ServerKey} {
		if err := os.Remove(p); err != nil {
			t.Fatalf("wipe %s: %v", p, err)
		}
	}
	if err := backup.Restore(dst, backup.Targets{
		ManifestDB: src.ManifestDB,
		TokensJSON: src.TokensJSON,
		ServerCert: src.ServerCert,
		ServerKey:  src.ServerKey,
		BridgeYAML: src.BridgeYAML,
	}); err != nil {
		t.Fatalf("Restore: %v", err)
	}

	if got := readBytes(t, src.TokensJSON); string(got) != string(originalTokens) {
		t.Errorf("restored tokens.json differs from original")
	}
	if got := readBytes(t, src.ServerCert); string(got) != string(originalCert) {
		t.Errorf("restored server.crt differs from original")
	}
}

// TestRestoreRemovesStaleWALSHM plants a WAL from the same database
// lineage as the snapshot main. A VACUUM INTO snapshot has a different
// salt, so a foreign WAL copied beside it is ignored and cannot see the
// removal that has to happen before the copy. The donor row is what the
// next open would replay; the file being gone is not, because the mint
// removes the sidecars again after it.
func TestRestoreRemovesStaleWALSHM(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "bridge.db")
	opened, err := manifest.OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := opened.Close(); err != nil {
		t.Fatal(err)
	}
	writer, err := sql.Open("sqlite", dsn.File(dbPath, "_pragma=journal_mode(WAL)"))
	if err != nil {
		t.Fatal(err)
	}
	holder, err := sql.Open("sqlite", dsn.File(dbPath, "_pragma=journal_mode(WAL)"))
	if err != nil {
		t.Fatal(err)
	}
	if err := holder.Ping(); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}
	mainBytes, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Exec(`INSERT INTO favorite_sync_devices (device_token, last_seen_at) VALUES ('DONOR-ROW', 1)`); err != nil {
		t.Fatal(err)
	}
	walBytes, err := os.ReadFile(dbPath + "-wal")
	if err != nil {
		t.Fatal(err)
	}
	writer.Close()
	holder.Close()

	snapDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(snapDir, backup.ManifestDBFileName), mainBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	writeSnapshotManifest(t, snapDir, backup.ManifestDBFileName)
	if err := os.WriteFile(dbPath+"-wal", walBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dbPath+"-shm", []byte("stale-shm"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := backup.Restore(snapDir, backup.Targets{ManifestDB: dbPath}); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if pathExists(t, dbPath+"-wal") {
		t.Errorf("stale WAL survived Restore")
	}
	if pathExists(t, dbPath+"-shm") {
		t.Errorf("stale SHM survived Restore")
	}
	if n := donorRows(t, dbPath); n != 0 {
		t.Fatalf("donor rows %d, want 0: the pre-copy WAL removal did not run", n)
	}
}

func donorRows(t *testing.T, path string) int {
	t.Helper()
	s, err := manifest.OpenStore(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer s.Close()
	db, err := sql.Open("sqlite", dsn.File(path, "_pragma=journal_mode(WAL)"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM favorite_sync_devices WHERE device_token = 'DONOR-ROW'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Restore replaces the backup epoch. A client holding the old epoch
// treats its next read as a reset. Removing the mint leaves the
// snapshot's epoch in place and this assertion fails.
func TestRestoreMintsANewBackupEpoch(t *testing.T) {
	dataDir := t.TempDir()
	src := primeLiveState(t, dataDir)
	live, err := manifest.OpenStore(src.ManifestDB)
	if err != nil {
		t.Fatalf("open live: %v", err)
	}
	before, err := live.BackupEpoch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := live.Close(); err != nil {
		t.Fatal(err)
	}

	snap, err := backup.Snapshot(t.Context(), src)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	restored := t.TempDir()
	db := filepath.Join(restored, "bridge.db")
	if err := backup.Restore(snap, backup.Targets{ManifestDB: db}); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	got, err := manifest.OpenStore(db)
	if err != nil {
		t.Fatalf("open restored: %v", err)
	}
	t.Cleanup(func() {
		if err := got.Close(); err != nil {
			t.Errorf("close restored store: %v", err)
		}
	})
	after, err := got.BackupEpoch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if after == "" || after == before {
		t.Fatalf("restored epoch %q, live %q", after, before)
	}
}

// A stat error other than not-exist on a snapshot source file (a link loop
// here, a permission flap or a transient I/O error alike) refuses the restore
// before its first write, so the live -wal and -shm stay. Mirrors Snapshot's
// handling of the same errors. The loop is made once the version's read has
// read the database, so the stat is what meets it.
func TestRestoreNonNotExistStatErrorPreservesLiveWAL(t *testing.T) {
	tmp := t.TempDir()
	snapDir := filepath.Join(tmp, "snap")
	if err := os.MkdirAll(snapDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Manifest lists bridge.db so Restore reaches the per-file loop.
	writeSnapshotManifest(t, snapDir, backup.ManifestDBFileName)

	// Make the snapshot's bridge.db a link to a database, which the version's
	// read follows, and once that read has answered a self-referential
	// symlink → os.Stat (which follows) returns ELOOP: a non-ErrNotExist
	// error, deterministic and cheap. Skip where symlinks aren't available
	// (e.g. unprivileged Windows) rather than fail.
	srcDB, realDB := filepath.Join(snapDir, backup.ManifestDBFileName), filepath.Join(tmp, "real.db")
	settleStore(t, realDB, "snap")
	if err := os.Symlink(realDB, srcDB); err != nil {
		t.Skipf("symlinks unavailable on this host: %v", err)
	}
	var looped atomic.Value
	t.Cleanup(backup.SetRestoreReadHookForTest(func(step, at string) {
		if step == "version "+backup.ManifestDBFileName && at == "answered" {
			looped.Store(fmt.Sprint(os.Remove(srcDB), os.Symlink(srcDB, srcDB)))
		}
	}))

	// Live DB + its WAL/SHM sidecars that MUST survive an aborted restore.
	target := filepath.Join(tmp, "live", "bridge.db")
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		t.Fatal(err)
	}
	wal := target + "-wal"
	shm := target + "-shm"
	for _, p := range []string{target, wal, shm} {
		if err := os.WriteFile(p, []byte("live"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	err := backup.Restore(snapDir, backup.Targets{ManifestDB: target})
	if got, ran := looped.Load().(string); !ran || got != "<nil> <nil>" {
		t.Errorf("the snapshot's bridge.db was made a link to itself after its version's read: %v, answering %q; want it made, answering <nil> <nil>", ran, got)
	}
	if err == nil || !strings.Contains(err.Error(), "stat snapshot file "+backup.ManifestDBFileName) || !strings.Contains(err.Error(), "nothing was restored") {
		t.Errorf("Restore = %v; want it refused at its stat of the snapshot's bridge.db, saying nothing was restored", err)
	}
	// The load-bearing assertion: the live WAL/SHM were NOT deleted by
	// the aborted restore.
	if !pathExists(t, wal) {
		t.Error("live -wal was deleted by an aborted Restore")
	}
	if !pathExists(t, shm) {
		t.Error("live -shm was deleted by an aborted Restore")
	}
}

// Restore must refuse a snapshot whose manifest schema doesn't match
// — otherwise a future schema change could silently overwrite live
// state with an incompatible older format. It says so of a newer one even
// where that changed the shape of another field (backlog B871).
func TestRestoreRefusesSchemaMismatch(t *testing.T) {
	for name, files := range map[string]string{"its files as now": `["tokens.json"]`, "its files in another shape": `[{"name":"tokens.json"}]`} {
		t.Run(name, func(t *testing.T) {
			snap := snapshotOf(t, storeWithTracks(t, 5))
			manifest := fmt.Sprintf(`{"schemaVersion":%d,"files":%s}`, backup.SchemaVersion+1, files)
			if err := os.WriteFile(filepath.Join(snap, backup.ManifestFile), []byte(manifest), 0o600); err != nil {
				t.Fatal(err)
			}
			for _, linked := range []bool{false, true} { // the plain path first: a link may skip the rest
				given, b := snap, newDestinationBox(t)
				if linked {
					given = throughALinkedFolder(t, snap)
				}
				err := backup.RestoreWithOptions(given, b.targets, backup.RestoreOptions{})
				if want := fmt.Sprintf("the snapshot %s was written by a newer bridge (its schema is v%d, and this bridge supports up to v%d): "+
					"update this bridge first, then restore again; nothing was restored", given, backup.SchemaVersion+1, backup.SchemaVersion); err == nil || err.Error() != want {
					t.Errorf("the restore answered %v\nwant %s", err, want)
				}
				b.requireUntouched(t, "the refused restore")
			}
		})
	}
}

// Prune must keep the N most recent snapshots and delete the rest,
// based on the manifest CreatedAt timestamps.
func TestPruneKeepsMostRecent(t *testing.T) {
	dataDir := t.TempDir()
	src := primeLiveState(t, dataDir)
	backupsRoot := filepath.Join(dataDir, backup.BackupsDirName)

	// Create five snapshots, each in a distinct second so timestamps
	// don't collide, each verified as every caller verifies one: a PENDING
	// younger than its bound is never pruned (backlog B653).
	dirs := make([]string, 0, 5)
	for i := 0; i < 5; i++ {
		dst := verifiedSnapshot(t, src)
		dirs = append(dirs, dst)
		// Force a 1-second gap so the timestamp strings are distinct.
		time.Sleep(1100 * time.Millisecond)
	}

	res, err := backup.Prune(backupsRoot, 3)
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if res.ReapErr != nil {
		t.Errorf("Prune orphan sweep: %v", res.ReapErr)
	}
	if res.Deleted != 2 {
		t.Errorf("Prune deleted %d, want 2", res.Deleted)
	}

	remaining, err := backup.List(backupsRoot)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(remaining) != 3 {
		t.Errorf("after prune, %d snapshots remain (want 3)", len(remaining))
	}

	// The two oldest dirs must be gone.
	for _, p := range dirs[:2] {
		if pathExists(t, p) {
			t.Errorf("oldest snapshot %q should have been pruned but still exists", p)
		}
	}
	// The three newest must remain.
	for _, p := range dirs[2:] {
		if !pathExists(t, p) {
			t.Errorf("recent snapshot %q should have been retained but is missing", p)
		}
	}
}

// keep <= 0 must be a no-op rather than wiping every snapshot.
// Operator opt-outs go through "no rotation" not "rotate to zero".
func TestPruneNonPositiveKeepIsNoOp(t *testing.T) {
	dataDir := t.TempDir()
	src := primeLiveState(t, dataDir)
	backupsRoot := filepath.Join(dataDir, backup.BackupsDirName)

	if _, err := backup.Snapshot(t.Context(), src); err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	for _, keep := range []int{0, -1, -100} {
		res, err := backup.Prune(backupsRoot, keep)
		if err != nil {
			t.Fatalf("Prune(keep=%d): %v", keep, err)
		}
		if res.Deleted != 0 {
			t.Errorf("Prune(keep=%d) deleted %d, want 0", keep, res.Deleted)
		}
	}
}

// TestPruneIsBestEffortPastALockedDir locks the best-effort contract:
// if one eligible snapshot dir can't be removed (a lock, a permission
// drift), Prune must still reclaim the OTHER eligible dirs and surface
// the failure via a non-nil (joined) error. A fail-fast return left every
// snapshot behind the first failure un-pruned forever → unbounded disk
// growth on a long-running bridge.
func TestPruneIsBestEffortPastALockedDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("chmod-based unremovable-dir injection is POSIX-only")
	}
	dataDir := t.TempDir()
	src := primeLiveState(t, dataDir)
	backupsRoot := filepath.Join(dataDir, backup.BackupsDirName)

	// Three verified snapshots in distinct seconds; keep=1 makes the two
	// oldest eligible for pruning.
	dirs := make([]string, 0, 3)
	for i := 0; i < 3; i++ {
		dst := verifiedSnapshot(t, src)
		dirs = append(dirs, dst)
		time.Sleep(1100 * time.Millisecond)
	}

	// Make the oldest dir unremovable by dropping write permission so its
	// contents can't be unlinked. Restore immediately via Cleanup so the
	// t.TempDir teardown can still walk it.
	locked := dirs[0]
	if err := os.Chmod(locked, 0o500); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })

	res, err := backup.Prune(backupsRoot, 1)

	// Root bypasses the perm bits — if the removal succeeded anyway the
	// failure injection didn't take; skip rather than assert falsely (same
	// posture as the atomic-persist permission test).
	if err == nil {
		t.Skip("os.RemoveAll succeeded despite 0o500 (running as root / perms-ignoring FS)")
	}

	// Best-effort: the other eligible dir was still reclaimed even though
	// the locked one failed.
	if res.Deleted != 1 {
		t.Errorf("Prune deleted %d, want 1 (the removable old dir)", res.Deleted)
	}
	if !pathExists(t, locked) {
		t.Errorf("locked dir %q should have survived the failed removal", locked)
	}
	if pathExists(t, dirs[1]) {
		t.Errorf("second-oldest dir %q should have been pruned despite the locked sibling", dirs[1])
	}
	if !pathExists(t, dirs[2]) {
		t.Errorf("newest (kept) dir %q must remain", dirs[2])
	}
}

// TestReapOrphansRefusesAnEmptyRoot pins the empty-root refusal, which had
// no test. The reason it was given, that os.ReadDir("") reads the working
// directory, is false: os.ReadDir("") fails with ENOENT on every platform
// (measured with go1.26.6 on macOS, Linux and Windows), so without the
// guard an empty root reaches the not-exist branch and reaps nothing,
// silently. The guard turns that misconfiguration into an error the caller
// reports (PruneResult.ReapErr), and it runs before anything could turn ""
// into the working directory: filepath.Clean("") is ".", and
// filepath.Join("", name) is relative to it. So the working directory here
// holds a manifest-less directory, which the reaper takes for an orphan
// wherever it lists it.
func TestReapOrphansRefusesAnEmptyRoot(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	orphan := filepath.Join(cwd, "20260101T000000Z")
	if err := os.Mkdir(orphan, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{"", "  "} {
		if n, err := backup.ReapOrphans(root, 0); err == nil || n != 0 {
			t.Errorf("ReapOrphans(%q) = %d, %v; want 0 and an error", root, n, err)
		}
	}
	if _, err := os.Stat(orphan); err != nil {
		t.Errorf("the working directory's manifest-less directory was touched: %v", err)
	}
}

// ReapOrphans reclaims crash-orphaned partial snapshots — dirs with a
// near-full bridge.db copy but NO manifest.json (writer died between
// the DB copy and the manifest write). `List` skips them, so Prune's
// keep-policy can never see them; they'd accumulate unbounded across
// hard crashes. The grace spares an in-progress snapshot (fresh mtime).
func TestReapOrphansRemovesStaleManifestlessDirsSparesFreshAndValid(t *testing.T) {
	root := t.TempDir()
	grace := time.Hour
	now := time.Now()

	mkdir := func(name string) string {
		t.Helper()
		p := filepath.Join(root, name)
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
		return p
	}
	age := func(dir string, d time.Duration) {
		t.Helper()
		ts := now.Add(-d)
		if err := os.Chtimes(dir, ts, ts); err != nil {
			t.Fatal(err)
		}
	}

	// (a) Old orphan (no manifest, mtime well past the grace) → reaped.
	oldOrphan := mkdir("2026-01-01T00-00-00Z")
	if err := os.WriteFile(filepath.Join(oldOrphan, backup.ManifestDBFileName), []byte("partial-db"), 0o600); err != nil {
		t.Fatal(err)
	}
	age(oldOrphan, 2*grace)

	// (b) Fresh orphan (no manifest, recent mtime) → spared (may be an
	// in-progress snapshot).
	freshOrphan := mkdir("2026-01-02T00-00-00Z")
	if err := os.WriteFile(filepath.Join(freshOrphan, backup.ManifestDBFileName), []byte("in-progress-db"), 0o600); err != nil {
		t.Fatal(err)
	}
	age(freshOrphan, time.Minute)

	// (c) Completed old snapshot (HAS a manifest) → spared regardless of
	// age (Prune's keep-policy owns it, not ReapOrphans).
	validOld := mkdir("2026-01-03T00-00-00Z")
	writeSnapshotManifest(t, validOld, backup.ManifestDBFileName)
	age(validOld, 3*grace)

	reaped, err := backup.ReapOrphans(root, grace)
	if err != nil {
		t.Fatalf("ReapOrphans: %v", err)
	}
	if reaped != 1 {
		t.Errorf("reaped = %d, want 1 (only the old orphan)", reaped)
	}
	if pathExists(t, oldOrphan) {
		t.Error("old manifest-less orphan should have been reaped")
	}
	if !pathExists(t, freshOrphan) {
		t.Error("fresh manifest-less dir (possible in-progress snapshot) must be spared")
	}
	if !pathExists(t, validOld) {
		t.Error("completed snapshot (has manifest.json) must be spared regardless of age")
	}
}

// TestReapOrphansSparesUnreadableManifest pins that ReapOrphans reaps only on
// a genuinely ABSENT manifest, never on one it merely failed to read.
//
// The pre-fix gate was `if _, err := readManifest(...); err == nil { continue }`
// — so ANY read error (EACCES, EIO, or a Windows ERROR_SHARING_VIOLATION while
// Defender/Search-Indexer holds the file) classified a COMPLETE snapshot as a
// crash orphan and os.RemoveAll'd it. Silently: Prune discards the count and
// this package has no logger. RemoveAll would unlink the manifest and then
// fail the rmdir, leaving a dir that now really has no manifest — so the next
// prune reaps it outright and a good backup dies over two cycles.
func TestReapOrphansSparesUnreadableManifest(t *testing.T) {
	// Windows has no POSIX mode bits: os.Chmod(…, 0o000) only flips the
	// read-only attribute, so readManifest still SUCCEEDS and the
	// present-but-unreadable state this test needs can't be staged. (The
	// test compiles fine there — os.Geteuid is defined on Windows and
	// returns -1 — it just fails on the final "error must surface"
	// assertion.) A Windows equivalent would need a DACL denying FILE_-
	// READ_DATA via an API this package doesn't import.
	if runtime.GOOS == "windows" {
		t.Skip("windows: chmod 0000 doesn't make a file unreadable, so this fixture can't be staged")
	}
	if os.Geteuid() == 0 {
		t.Skip("running as root: mode 0000 is still readable, so the unreadable-manifest case can't be staged")
	}
	root := t.TempDir()
	grace := time.Hour

	dir := filepath.Join(root, "2026-01-04T00-00-00Z")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeSnapshotManifest(t, dir, backup.ManifestDBFileName)
	manifestPath := filepath.Join(dir, backup.ManifestFile)
	// Make it present-but-unreadable, and age it well past the grace so
	// nothing but the manifest check can be sparing it.
	if err := os.Chmod(manifestPath, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(manifestPath, 0o600) })
	ts := time.Now().Add(-3 * grace)
	if err := os.Chtimes(dir, ts, ts); err != nil {
		t.Fatal(err)
	}

	reaped, err := backup.ReapOrphans(root, grace)
	if reaped != 0 {
		t.Errorf("reaped = %d, want 0 — an unreadable manifest is not a crash orphan", reaped)
	}
	if !pathExists(t, dir) {
		t.Fatal("snapshot with a present-but-unreadable manifest was deleted")
	}
	// The failure must be reported, not swallowed — silence is how the
	// pre-fix deletion went unnoticed.
	if err == nil {
		t.Error("ReapOrphans returned nil error; the unreadable manifest should surface")
	}
}

// Prune wires ReapOrphans, so a crash-orphaned dir is reclaimed on the
// next snapshot's prune even when the keep-policy would otherwise never
// see it. Runs regardless of the keep value.
func TestPruneReapsCrashOrphans(t *testing.T) {
	dataDir := t.TempDir()
	src := primeLiveState(t, dataDir)
	backupsRoot := filepath.Join(dataDir, backup.BackupsDirName)

	// One valid snapshot (has a manifest) → must survive the prune.
	valid, err := backup.Snapshot(t.Context(), src)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}

	// A crash orphan: a manifest-less dir with a well-aged mtime.
	orphan := filepath.Join(backupsRoot, "2020-01-01T00-00-00Z")
	if err := os.MkdirAll(orphan, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orphan, backup.ManifestDBFileName), []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(orphan, old, old); err != nil {
		t.Fatal(err)
	}

	// keep=5 (> the single valid snapshot) so the keep-policy deletes
	// nothing — the orphan reclamation is entirely ReapOrphans's doing.
	if _, err := backup.Prune(backupsRoot, 5); err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if pathExists(t, orphan) {
		t.Error("Prune should have reaped the crash-orphaned manifest-less dir")
	}
	if !pathExists(t, valid) {
		t.Error("Prune reaped a valid snapshot")
	}
}

// TestPruneReportsOrphanSweepFailureSeparately pins the split between
// "the prune failed" and "the orphan sweep saw something it can't act on".
//
// A directory whose manifest.json is unreadable (here: truncated, the exact
// residue a crash partway through a non-atomic manifest write used to leave)
// is one ReapOrphans deliberately keeps and reports. That condition is
// PERMANENT for as long as the directory exists, so folding it into Prune's
// error return made every subsequent `bridge backup` exit 1 and made the
// serve-side ticker skip its "pruned N" line — even though the snapshot AND
// the keep-policy prune had both succeeded, and even though nothing the
// operator does through the bridge can clear it.
//
// So: err must stay nil, the condition must still surface via
// PruneResult.ReapErr, and the directory must be kept (its bridge.db is
// hand-recoverable; deleting it is not the sweeper's call to make).
func TestPruneReportsOrphanSweepFailureSeparately(t *testing.T) {
	dataDir := t.TempDir()
	src := primeLiveState(t, dataDir)
	backupsRoot := filepath.Join(dataDir, backup.BackupsDirName)

	valid, err := backup.Snapshot(t.Context(), src)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}

	corrupt := filepath.Join(backupsRoot, "2020-01-01T00-00-00Z")
	if err := os.MkdirAll(corrupt, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corrupt, backup.ManifestDBFileName), []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Truncated mid-JSON: readable, but not decodable — neither "present"
	// nor os.ErrNotExist.
	if err := os.WriteFile(filepath.Join(corrupt, backup.ManifestFile),
		[]byte(`{"schemaVersion":1,"fil`), 0o600); err != nil {
		t.Fatal(err)
	}

	// keep=5 (> the one valid snapshot) so the keep-policy has nothing to
	// do and the only possible error source is the orphan sweep.
	res, err := backup.Prune(backupsRoot, 5)
	if err != nil {
		t.Fatalf("Prune must not fail over a directory the orphan sweep can't classify; "+
			"that error is permanent and would fail every future `bridge backup`: %v", err)
	}
	if res.ReapErr == nil {
		t.Error("the undecodable manifest must still be REPORTED, via PruneResult.ReapErr")
	}
	if !pathExists(t, corrupt) {
		t.Error("a dir with an unreadable manifest must be kept, not reaped")
	}
	if !pathExists(t, valid) {
		t.Error("Prune reaped a valid snapshot")
	}
}

// TestPruneReapsOrphansWhenRetentionDisabled pins that `keep <= 0` turns
// off the KEEP-POLICY, not the crash-orphan sweep.
//
// An orphan is never a snapshot worth retaining — it has no manifest, so
// `List` can't see it and the keep-policy could never select it anyway —
// and it carries a near-full bridge.db copy. An operator who disabled
// retention still needs those reclaimed, so callers must invoke Prune
// unconditionally rather than guarding on keep > 0.
func TestPruneReapsOrphansWhenRetentionDisabled(t *testing.T) {
	dataDir := t.TempDir()
	src := primeLiveState(t, dataDir)
	backupsRoot := filepath.Join(dataDir, backup.BackupsDirName)

	valid, err := backup.Snapshot(t.Context(), src)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}

	orphan := filepath.Join(backupsRoot, "2020-01-01T00-00-00Z")
	if err := os.MkdirAll(orphan, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orphan, backup.ManifestDBFileName), []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(orphan, old, old); err != nil {
		t.Fatal(err)
	}

	for _, keep := range []int{0, -1} {
		res, err := backup.Prune(backupsRoot, keep)
		if err != nil {
			t.Fatalf("Prune(keep=%d): %v", keep, err)
		}
		if res.Deleted != 0 {
			t.Errorf("Prune(keep=%d) deleted %d snapshots; retention is disabled", keep, res.Deleted)
		}
		if keep == 0 && res.Reaped != 1 {
			t.Errorf("Prune(keep=0) reaped %d, want 1 — retention off must not disable the orphan sweep", res.Reaped)
		}
	}
	if pathExists(t, orphan) {
		t.Error("crash orphan survived a keep<=0 prune; it can never be reclaimed by anything else")
	}
	if !pathExists(t, valid) {
		t.Error("Prune reaped a valid snapshot")
	}
}

// TestPruneContextHonoursCancellation pins the cancellation the serve-side
// ticker depends on: it calls Prune from a ctx-bound goroutine that
// shutdown joins under a bounded grace, so a prune walking a stalled mount
// must stop when asked rather than burn the whole window.
func TestPruneContextHonoursCancellation(t *testing.T) {
	dataDir := t.TempDir()
	src := primeLiveState(t, dataDir)
	backupsRoot := filepath.Join(dataDir, backup.BackupsDirName)

	if _, err := backup.Snapshot(t.Context(), src); err != nil {
		t.Fatalf("Snapshot: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	res, err := backup.PruneContext(ctx, backupsRoot, 1)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("PruneContext on a cancelled ctx: err = %v, want context.Canceled", err)
	}
	if res.Deleted != 0 {
		t.Errorf("a cancelled prune deleted %d snapshots", res.Deleted)
	}
}

// List on a missing or empty backups dir must not error — it's a
// fresh-install state, not a corruption signal.
func TestListAcceptsMissingDir(t *testing.T) {
	out, err := backup.List(filepath.Join(t.TempDir(), "no-such-dir"))
	if err != nil {
		t.Fatalf("List(missing): %v", err)
	}
	if len(out) != 0 {
		t.Errorf("List(missing) = %v, want empty", out)
	}
}

// TestWhatIsWhereTheBackupsFolderGoesListsAlikeOnEveryOS: os.ReadDir of a
// regular file answers ENOTDIR on every OS, and on Windows ENOTDIR is
// ERROR_PATH_NOT_FOUND, which matches os.ErrNotExist, so List took a file
// where the backups folder goes for a folder not made yet and listed
// nothing, where Linux and macOS fail the listing: the console answered 200
// with no backups on Windows and 500 elsewhere (B604's fourth round, CI's
// Windows leg of TestABackupThatFailsAnswersWithoutAPath). The seam lists as
// Windows does, so every OS runs Windows's shape beside its own. A folder
// not made yet lists nothing. A file there, or a link to nothing, through
// which a snapshot cannot make the folder either, fails the listing with
// one answer on every OS, never an absence and never syscall.ENOTDIR, which
// would be one on Windows; and so does the orphan sweep, which lists the
// same folder.
func TestWhatIsWhereTheBackupsFolderGoesListsAlikeOnEveryOS(t *testing.T) {
	if runtime.GOOS == "windows" && !errors.Is(syscall.ENOTDIR, fs.ErrNotExist) {
		t.Error("ENOTDIR is no longer an absence on Windows: errNotADirectory's reason is stale")
	}
	dir := t.TempDir()
	missing := filepath.Join(dir, "not made yet")
	file := filepath.Join(dir, "a file")
	if err := os.WriteFile(file, []byte("not a folder"), 0o600); err != nil {
		t.Fatal(err)
	}
	notFolders := []string{file}
	link := filepath.Join(dir, "a link to nothing")
	if err := os.Symlink(filepath.Join(dir, "nowhere"), link); err != nil {
		t.Logf("no link to nothing on this host (%v): the file stands for both", err)
	} else {
		notFolders = append(notFolders, link)
	}
	// As Windows lists a path that is not a folder: as nothing there.
	asWindows := func(name string) ([]os.DirEntry, error) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	for _, lister := range []struct {
		name string
		seam func(string) ([]os.DirEntry, error)
	}{
		{"as this OS lists", nil},
		{"as Windows lists", asWindows},
	} {
		t.Run(lister.name, func(t *testing.T) {
			if lister.seam != nil {
				t.Cleanup(backup.SetReadDirForTest(lister.seam))
			}
			if out, err := backup.List(missing); err != nil || len(out) != 0 {
				t.Errorf("List of a folder not made yet = %v, %v; want nothing and no error", out, err)
			}
			if n, err := backup.ReapOrphans(missing, 0); err != nil || n != 0 {
				t.Errorf("ReapOrphans of a folder not made yet = %d, %v; want 0 and no error", n, err)
			}
			for _, at := range notFolders {
				_, err := backup.List(at)
				requireNotAFolder(t, "List", at, err)
				_, err = backup.ReapOrphans(at, 0)
				requireNotAFolder(t, "ReapOrphans", at, err)
			}
		})
	}
}

// requireNotAFolder fails the test unless err is the listing's answer for a
// path where something that is not a folder stands: open and
// ErrNotADirectory, naming at, and neither an absence nor syscall.ENOTDIR.
func requireNotAFolder(t *testing.T, call, at string, err error) {
	t.Helper()
	var pe *fs.PathError
	if !errors.As(err, &pe) || pe.Op != "open" || pe.Path != at || !errors.Is(err, backup.ErrNotADirectory) ||
		errors.Is(err, syscall.ENOTDIR) || errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s of %q = %v; want open and ErrNotADirectory naming it, and no absence", call, filepath.Base(at), err)
	}
}

// Snapshot must skip files that don't exist on disk rather than
// blowing up — a fresh `bridge init` may not have minted any
// tokens yet.
func TestSnapshotSkipsMissingOptionalFiles(t *testing.T) {
	dataDir := t.TempDir()
	src := primeLiveState(t, dataDir)
	if err := os.Remove(src.TokensJSON); err != nil {
		t.Fatalf("remove tokens.json: %v", err)
	}

	dst, err := backup.Snapshot(t.Context(), src)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if pathExists(t, filepath.Join(dst, "tokens.json")) {
		t.Errorf("snapshot should not contain tokens.json when source is missing")
	}
	// Other files still captured.
	if !pathExists(t, filepath.Join(dst, "server.crt")) {
		t.Errorf("snapshot should still contain server.crt")
	}
}

// A backup of a public bridge restores the console account into a fresh
// data dir, and the restored account has no live session. The snapshot
// itself still holds the session that was current when it was taken.
func TestRestoreBringsTheConsoleAccountBackSignedOut(t *testing.T) {
	adminauth.SetTestHashCost(bcrypt.MinCost)
	t.Cleanup(func() { adminauth.SetTestHashCost(0) })

	live := t.TempDir()
	src := primeLiveState(t, live)
	authPath := filepath.Join(live, adminauth.FileName)
	store, err := adminauth.OpenStore(authPath)
	if err != nil {
		t.Fatal(err)
	}
	password, err := store.MintInitial("operator")
	if err != nil {
		t.Fatal(err)
	}
	checked, err := store.Verify("operator", password)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateSession(checked); err != nil {
		t.Fatal(err)
	}
	if store.SessionCount() != 1 {
		t.Fatalf("live sessions = %d, want 1", store.SessionCount())
	}
	src.AdminAuth = authPath

	snap, err := backup.Snapshot(t.Context(), src)
	if err != nil {
		t.Fatal(err)
	}
	snapAuth := filepath.Join(snap, backup.AdminAuthFileName)
	if !pathExists(t, snapAuth) {
		t.Fatalf("snapshot missing %s", backup.AdminAuthFileName)
	}
	var snapFile struct {
		Sessions map[string]json.RawMessage `json:"sessions"`
	}
	if err := json.Unmarshal(readBytes(t, snapAuth), &snapFile); err != nil {
		t.Fatal(err)
	}
	if len(snapFile.Sessions) != 1 {
		t.Fatalf("snapshot sessions = %d, want the live one kept in the bundle", len(snapFile.Sessions))
	}

	restoredPath := filepath.Join(t.TempDir(), adminauth.FileName)
	if err := backup.Restore(snap, backup.Targets{AdminAuth: restoredPath}); err != nil {
		t.Fatal(err)
	}
	if backup.AdminAuthFileName != adminauth.FileName {
		t.Fatalf("backup names %q, the store names %q", backup.AdminAuthFileName, adminauth.FileName)
	}
	restored, err := adminauth.OpenStore(restoredPath)
	if err != nil {
		t.Fatal(err)
	}
	if !restored.IsInitialised() || restored.Username() != "operator" {
		t.Fatalf("restored account %q initialised %v", restored.Username(), restored.IsInitialised())
	}
	if _, err := restored.Verify("operator", password); err != nil {
		t.Fatalf("restored password: %v", err)
	}
	if restored.SessionCount() != 0 {
		t.Fatalf("restored sessions = %d, want none", restored.SessionCount())
	}
	var got struct {
		Sessions          map[string]json.RawMessage `json:"sessions"`
		SessionsRevokedAt *time.Time                 `json:"sessionsRevokedAt"`
	}
	if err := json.Unmarshal(readBytes(t, restoredPath), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Sessions) != 0 {
		t.Fatalf("restored file still lists %d sessions", len(got.Sessions))
	}
	if got.SessionsRevokedAt == nil || got.SessionsRevokedAt.IsZero() {
		t.Fatal("restored file has no sign-out marker")
	}
	if runtime.GOOS != "windows" {
		if gotMode := mode(t, restoredPath); gotMode&0o777 != 0o600 {
			t.Errorf("restored adminauth mode = %o, want 0600", gotMode&0o777)
		}
	}
}

// A snapshot taken before the console account was part of the bundle
// restores the files it lists and leaves a live account where it was.
func TestRestoreOfASnapshotWithoutTheConsoleAccountLeavesItAlone(t *testing.T) {
	live := t.TempDir()
	src := primeLiveState(t, live)
	snap, err := backup.Snapshot(t.Context(), src)
	if err != nil {
		t.Fatal(err)
	}
	var m backup.Manifest
	if err := json.Unmarshal(readBytes(t, filepath.Join(snap, backup.ManifestFile)), &m); err != nil {
		t.Fatal(err)
	}
	for _, name := range m.Files {
		if name == backup.AdminAuthFileName {
			t.Fatalf("snapshot lists %s without a source", name)
		}
	}

	authPath := filepath.Join(live, adminauth.FileName)
	const body = `{"user":{"username":"kept","passwordHash":"h"}}` + "\n"
	if err := os.WriteFile(authPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	fresh := filepath.Join(t.TempDir(), adminauth.FileName)
	if err := backup.Restore(snap, backup.Targets{
		TokensJSON: filepath.Join(t.TempDir(), "tokens.json"),
		AdminAuth:  fresh,
	}); err != nil {
		t.Fatal(err)
	}
	if pathExists(t, fresh) {
		t.Fatal("restore invented a console account the snapshot does not hold")
	}
	if err := backup.Restore(snap, backup.Targets{AdminAuth: authPath}); err != nil {
		t.Fatal(err)
	}
	if string(readBytes(t, authPath)) != body {
		t.Fatalf("restore replaced a live account from a snapshot that has none: %s", readBytes(t, authPath))
	}
}

// The harvest credential and its cursor come back byte for byte. They
// are not re-derived from the manifest database.
func TestRestoreRoundTripsTheHarvestState(t *testing.T) {
	live := t.TempDir()
	src := primeLiveState(t, live)
	body := []byte("{\"token\":\"secret\",\"resultCursor\":\"cur-9\"}\n")
	src.AtlasHarvest = filepath.Join(live, backup.AtlasHarvestFileName)
	if err := os.WriteFile(src.AtlasHarvest, body, 0o600); err != nil {
		t.Fatal(err)
	}
	snap, err := backup.Snapshot(t.Context(), src)
	if err != nil {
		t.Fatal(err)
	}
	if string(readBytes(t, filepath.Join(snap, backup.AtlasHarvestFileName))) != string(body) {
		t.Fatal("snapshot harvest state differs from the live file")
	}
	restored := filepath.Join(t.TempDir(), backup.AtlasHarvestFileName)
	if err := backup.Restore(snap, backup.Targets{AtlasHarvest: restored}); err != nil {
		t.Fatal(err)
	}
	if string(readBytes(t, restored)) != string(body) {
		t.Fatal("restored harvest state differs from the snapshot")
	}
	if runtime.GOOS != "windows" {
		if gotMode := mode(t, restored); gotMode&0o777 != 0o600 {
			t.Errorf("restored harvest state mode = %o, want 0600", gotMode&0o777)
		}
	}
}

// A loopback install, and a public install that has not stored a harvest
// credential, snapshot without those files.
func TestSnapshotSkipsAMissingConsoleAccountAndHarvestState(t *testing.T) {
	live := t.TempDir()
	src := primeLiveState(t, live)
	src.AdminAuth = filepath.Join(live, adminauth.FileName)
	src.AtlasHarvest = filepath.Join(live, backup.AtlasHarvestFileName)
	snap, err := backup.Snapshot(t.Context(), src)
	if err != nil {
		t.Fatal(err)
	}
	if pathExists(t, filepath.Join(snap, backup.AdminAuthFileName)) || pathExists(t, filepath.Join(snap, backup.AtlasHarvestFileName)) {
		t.Fatal("snapshot captured a file that is not on disk")
	}
}

// A console account the snapshot cannot parse fails the restore before
// any target is written.
func TestRestoreRefusesAConsoleAccountThatDoesNotParse(t *testing.T) {
	snap := t.TempDir()
	if err := os.WriteFile(filepath.Join(snap, backup.AdminAuthFileName), []byte(`{`), 0o600); err != nil {
		t.Fatal(err)
	}
	writeSnapshotManifest(t, snap, backup.AdminAuthFileName)
	target := filepath.Join(t.TempDir(), adminauth.FileName)
	if err := os.WriteFile(target, []byte("{\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := backup.Restore(snap, backup.Targets{AdminAuth: target})
	if err == nil {
		t.Fatal("restore accepted a console account that does not parse")
	}
	if string(readBytes(t, target)) != "{\n}\n" {
		t.Fatalf("restore wrote over the live file: %s", readBytes(t, target))
	}
	missing := filepath.Join(t.TempDir(), adminauth.FileName)
	if err := backup.Restore(snap, backup.Targets{AdminAuth: missing}); err == nil {
		t.Fatal("restore accepted a console account that does not parse")
	}
	if pathExists(t, missing) {
		t.Fatal("restore created a console account from a file that does not parse")
	}
}

// LooksLikeSnapshotDir is the CLI's pre-flight; an arbitrary
// directory must be rejected, a real snapshot accepted.
// TestRestoreRefusesAnUnparseableConsoleAccountBeforeWritingAnyFile pins
// that a console account that does not parse fails the restore before ANY
// file is written. Snapshot lists the account after bridge.db, the token
// store, the TLS pair and bridge.yaml, so a check made when the loop
// reached it came after those four were replaced and left a half-restored
// install (CodeRabbit on PR #1200). TestRestoreRefusesAConsoleAccountThat
// DoesNotParse could not see it: its snapshot holds the account alone.
func TestRestoreRefusesAnUnparseableConsoleAccountBeforeWritingAnyFile(t *testing.T) {
	dataDir := t.TempDir()
	src := primeLiveState(t, dataDir)
	src.AdminAuth = filepath.Join(dataDir, adminauth.FileName)
	if err := os.WriteFile(src.AdminAuth, []byte(`{`), 0o600); err != nil {
		t.Fatal(err)
	}
	snap, err := backup.Snapshot(t.Context(), src)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}

	// The live install moves on after the snapshot, so a restore that
	// wrote anything shows.
	live := map[string][]byte{
		src.TokensJSON: []byte(`[{"live":true}]`),
		src.ServerCert: []byte("live cert"),
		src.ServerKey:  []byte("live key"),
		src.BridgeYAML: []byte("libraryRoots:\n  - /live\n"),
		src.AdminAuth:  []byte("{\n}\n"),
	}
	for p, b := range live {
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	db, err := sql.Open("sqlite", dsn.File(src.ManifestDB, "_pragma=journal_mode(WAL)"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE after_snapshot (id INTEGER PRIMARY KEY)`); err != nil {
		t.Fatalf("create after_snapshot: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	err = backup.Restore(snap, backup.Targets{
		ManifestDB: src.ManifestDB,
		TokensJSON: src.TokensJSON,
		ServerCert: src.ServerCert,
		ServerKey:  src.ServerKey,
		BridgeYAML: src.BridgeYAML,
		AdminAuth:  src.AdminAuth,
	})
	if err == nil {
		t.Fatal("restore accepted a console account that does not parse")
	}
	for p, want := range live {
		if got := readBytes(t, p); string(got) != string(want) {
			t.Errorf("restore replaced %s before refusing the account: %q", filepath.Base(p), got)
		}
	}
	db, err = sql.Open("sqlite", dsn.File(src.ManifestDB, ""))
	if err != nil {
		t.Fatalf("reopen db: %v", err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name = 'after_snapshot'`).Scan(&n); err != nil {
		t.Fatalf("read the live database: %v", err)
	}
	if n != 1 {
		t.Error("restore replaced bridge.db before refusing the account")
	}
}

func TestLooksLikeSnapshotDir(t *testing.T) {
	dataDir := t.TempDir()
	src := primeLiveState(t, dataDir)
	dst, err := backup.Snapshot(t.Context(), src)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if !backup.LooksLikeSnapshotDir(dst) {
		t.Errorf("LooksLikeSnapshotDir(%q) = false, want true", dst)
	}
	if backup.LooksLikeSnapshotDir(t.TempDir()) {
		t.Errorf("LooksLikeSnapshotDir(empty dir) = true, want false")
	}
}

// --- Helpers ---

// primeLiveState builds a plausible bridge state: an empty bridge store,
// a tokens.json with one stub token, dummy cert/key files, a minimal
// bridge.yaml. Returns the populated Sources for Snapshot.
func primeLiveState(t *testing.T, dataDir string) backup.Sources {
	t.Helper()
	// Manifest db — a real bridge store, so VACUUM INTO works and the
	// snapshot's verification finds the schema its version requires
	// (backlog B653).
	store, err := manifest.OpenStore(filepath.Join(dataDir, "bridge.db"))
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close the store: %v", err)
	}
	return primePreLadderLiveState(t, dataDir)
}

// primePreLadderLiveState is primeLiveState with a database that predates
// the migration ladder, a SQLite file holding one table, unless one is there
// already: what the root-owner tests restore, whose epoch reset then
// migrates it, creating the ladder's and the install marker's locks.
func primePreLadderLiveState(t *testing.T, dataDir string) backup.Sources {
	t.Helper()
	dbPath := filepath.Join(dataDir, "bridge.db")
	db, err := sql.Open("sqlite", dsn.File(dbPath, "_pragma=journal_mode(WAL)"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS sentinel (id INTEGER PRIMARY KEY)`); err != nil {
		t.Fatalf("create sentinel: %v", err)
	}
	db.Close()

	tokensPath := filepath.Join(dataDir, "tokens.json")
	if err := os.WriteFile(tokensPath, []byte(`[]`), 0o600); err != nil {
		t.Fatalf("write tokens.json: %v", err)
	}

	certPath := filepath.Join(dataDir, "server.crt")
	if err := os.WriteFile(certPath, []byte(`-----BEGIN CERTIFICATE-----stub-----END CERTIFICATE-----`), 0o600); err != nil {
		t.Fatalf("write cert: %v", err)
	}
	keyPath := filepath.Join(dataDir, "server.key")
	if err := os.WriteFile(keyPath, []byte(`-----BEGIN PRIVATE KEY-----stub-----END PRIVATE KEY-----`), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}

	yamlPath := filepath.Join(dataDir, "bridge.yaml")
	if err := os.WriteFile(yamlPath, []byte("libraryRoots:\n  - /tmp\n"), 0o644); err != nil {
		t.Fatalf("write yaml: %v", err)
	}

	return backup.Sources{
		DataDir:    dataDir,
		ManifestDB: dbPath,
		TokensJSON: tokensPath,
		ServerCert: certPath,
		ServerKey:  keyPath,
		BridgeYAML: yamlPath,
	}
}

// verifiedSnapshot takes a snapshot of src through the one path every
// caller takes, pruning nothing, and requires both its verdicts VERIFIED.
func verifiedSnapshot(t *testing.T, src backup.Sources) string {
	t.Helper()
	res := backup.SnapshotAndVerify(t.Context(), src, backup.SnapshotOptions{})
	awaitClean(t)
	if !res.Kept() || res.VerifyErr != nil {
		t.Fatalf("SnapshotAndVerify: kept %v, capture %v, verification %v", res.Kept(), res.CaptureErr, res.VerifyErr)
	}
	if v := res.Verify.Record; v.DatabaseState != backup.StateVerified || v.FilesState != backup.StateVerified {
		t.Fatalf("the snapshot reads database %s %v, files %s %v; want both VERIFIED",
			v.DatabaseState, v.DatabaseReasons, v.FilesState, v.FilesReasons)
	}
	return resolvedTestDir(t, res.Dir)
}

func pathExists(t *testing.T, p string) bool {
	t.Helper()
	_, err := os.Stat(p)
	if err == nil {
		return true
	}
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	t.Fatalf("stat %s: %v", p, err)
	return false
}

func mode(t *testing.T, p string) os.FileMode {
	t.Helper()
	info, err := os.Stat(p)
	if err != nil {
		t.Fatalf("stat %s: %v", p, err)
	}
	return info.Mode()
}

func readBytes(t *testing.T, p string) []byte {
	t.Helper()
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read %s: %v", p, err)
	}
	return data
}
