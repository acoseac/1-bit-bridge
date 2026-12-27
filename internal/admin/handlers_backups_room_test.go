package admin

import (
	"context"
	"fmt"
	"io/fs"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/backup"
	"github.com/acoseac/1-bit-bridge/internal/backup/backuptest"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

// TestTheConsolesCreateMakesRoomOnAFullDisk: POST /api/backups on a full disk
// (backlog B1811) makes room by the number its prune after the verification
// takes, the request's keep or else the configured 7, and captures once more.
// It answers 201 where a snapshot was then written, and otherwise says what
// ended it in a sentence with no path: the full disk and what to do, the
// permission its second capture lacked, or the request that went away. The
// log says what was removed beside that failure, and the jobs card reads the
// folder again though its modification time is the one the card was filled at.
func TestTheConsolesCreateMakesRoomOnAFullDisk(t *testing.T) {
	const diskFull = "the disk that holds the backups is full, so no snapshot was kept: free space on that disk, or keep " +
		`fewer snapshots ("Snapshots to keep" in Settings), then run the backup again`
	full := backuptest.DiskFull(t)
	denied := &os.PathError{Op: "open", Path: "bridge.db", Err: fs.ErrPermission}
	for _, tc := range []struct {
		name          string
		faults        []error // the first captures' own, one a capture
		kept          int
		body          any
		goesAway      bool   // the request's client does, as the prune begins
		message       string // the refusal's; "" for a 201
		logged        string // the failure's, in the log
		removed, left int
	}{
		{name: "recovered at the configured number", faults: []error{full}, kept: 7, removed: 1, left: 7},
		{name: "recovered at the request's", faults: []error{full}, kept: 3, body: map[string]any{"keep": 2}, removed: 2, left: 2},
		{name: "a request that keeps every snapshot", faults: []error{full}, kept: 8, body: map[string]any{"keep": 0},
			message: diskFull, logged: full.Error(), left: 8},
		{name: "a request with the smallest whole number", faults: []error{full}, kept: 8, body: map[string]any{"keep": math.MinInt},
			message: diskFull, logged: full.Error(), left: 8},
		{name: "still full", faults: []error{full, full}, kept: 7, message: diskFull, logged: full.Error(), removed: 1, left: 6},
		{name: "a permission second", faults: []error{full, denied}, kept: 7,
			message: errMsgSnapshotNotPermitted, logged: denied.Error(), removed: 1, left: 6},
		{name: "the request goes away", faults: []error{full, full}, kept: 7, goesAway: true,
			message: errMsgSnapshotStopped, logged: context.Canceled.Error(), left: 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := loggingtest.Record(t)
			s, _, _ := newTestServer(t)
			dataDir, now := t.TempDir(), time.Now().UTC()
			s.deps.BackupSources = liveStore(t, dataDir)
			for i := range tc.kept {
				writeBundle(t, dataDir, now.Add(-time.Duration(48+i)*time.Hour), &backup.Verification{Format: 1,
					DatabaseState: backup.StateVerified, FilesState: backup.StateVerified, Level: backup.CheckQuick, CheckedAt: now})
			}
			faults := tc.faults
			t.Cleanup(backup.SetCaptureFaultForTest(func(step string) error {
				if step != "database" || len(faults) == 0 {
					return nil
				}
				err := faults[0]
				faults = faults[1:]
				return err
			}))
			ctx, goAway := context.WithCancel(context.Background())
			t.Cleanup(goAway)
			if tc.goesAway {
				t.Cleanup(backup.SetOnPruneForTest(goAway))
			}
			t.Cleanup(func() { s.WaitForBackupJobs(); backuptest.AwaitIdle(t) }) // before the seams are put back
			pastStamp(t, s, dataDir)
			root := filepath.Join(dataDir, backup.BackupsDirName)
			stamp, listings := folderStamp(root), s.lastBackupListings.Load()

			var body saveRefusalBody
			code := doJSON(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				s.Handler().ServeHTTP(w, r.WithContext(ctx))
			}), http.MethodPost, "/api/backups", tc.body, &body)
			s.WaitForBackupJobs()

			wantCode, wantError, end := http.StatusCreated, "", "and the snapshot was then written"
			if tc.message != "" {
				wantCode, wantError, end = http.StatusInternalServerError, "snapshot-failed", "and no snapshot was written"
				requireTheFaultLogged(t, logs, snapshotNotTakenLine, tc.logged)
			}
			if code != wantCode || body.Error != wantError || body.Message != tc.message {
				t.Errorf("POST /api/backups = %d %q %q, want %d %q %q", code, body.Error, body.Message, wantCode, wantError, tc.message)
			}
			said := fmt.Sprintf("the disk that holds the backups was full: %d older snapshot(s) and 0 half-written folder(s) "+
				"were removed to make room, %s", tc.removed, end)
			if lines := logs.Carrying(said); len(lines) != 1 || !strings.HasPrefix(lines[0], "WARN ") {
				t.Errorf("the log does not warn once that %s: %q", said, logs.All())
			}
			if _, api := backupsBody(t, s); len(api.Backups) != tc.left {
				t.Errorf("%d snapshots are left, want %d", len(api.Backups), tc.left)
			}
			if err := os.Chtimes(root, stamp, stamp); err != nil {
				t.Fatal(err)
			}
			s.getBackupCard(t.Context())
			if tc.removed > 0 && s.lastBackupListings.Load() == listings {
				t.Error("the jobs card still shows what it read before the prune")
			}
		})
	}
}

// TestTheConsolesFirstCreateSaysThatItsDiskIsFull: an install's first POST
// /api/backups, on a disk with no room for the backups folder itself, tries
// once and answers the full disk's sentence. The log has the error, its errno
// in it, and that nothing was removed, with no word of a failed prune; the
// folder is still absent.
func TestTheConsolesFirstCreateSaysThatItsDiskIsFull(t *testing.T) {
	logs := loggingtest.Record(t)
	s, _, _ := newTestServer(t)
	dataDir := t.TempDir()
	s.deps.BackupSources = liveStore(t, dataDir)
	refused, requireAbsent := backuptest.NoRoomForBackups(t, filepath.Join(dataDir, backup.BackupsDirName), backuptest.VolumeFull())
	t.Cleanup(func() { s.WaitForBackupJobs(); backuptest.AwaitIdle(t) }) // before the seam is put back

	var body saveRefusalBody
	code := doJSON(t, s.Handler(), http.MethodPost, "/api/backups", nil, &body)
	if code != http.StatusInternalServerError || body.Error != "snapshot-failed" || body.Message != errMsgSnapshotDiskFull {
		t.Errorf("POST /api/backups = %d %q %q, want 500 snapshot-failed %q", code, body.Error, body.Message, errMsgSnapshotDiskFull)
	}
	requireTheFaultLogged(t, logs, snapshotNotTakenLine, "create backups root: "+refused.Error())
	const said = "the disk that holds the backups was full: 0 older snapshot(s) and 0 half-written folder(s) " +
		"were removed to make room, and no snapshot was written"
	if lines := logs.Carrying(said); len(lines) != 1 || !strings.HasPrefix(lines[0], "WARN ") || !strings.HasSuffix(lines[0], said) {
		t.Errorf("the log does not warn once that %s, and no more: %q", said, logs.All())
	}
	requireAbsent()
}
