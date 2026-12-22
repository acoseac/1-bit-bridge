package manifest

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

const historyKillHelperRole = "history-kill-helper"

var allHistoryKillBoundaries = []string{
	historyBoundaryAfterPragma,
	historyBoundaryAfterBegin,
	historyBoundaryAfterRows,
	historyBoundaryAfterCommit,
	historyBoundaryAfterDirSync,
	historyBoundaryAfterRestore,
}

func killBatchFixture() []IdentifiedHistoryRow {
	return []IdentifiedHistoryRow{
		sampleIdentifiedRow("4bf2a3b4-c5d6-4e7f-a608-a2b3c4d5e601", "Kill/01.flac", 1765800000000000101, 41.25),
		sampleIdentifiedRow("5ca3b4c5-d6e7-4f80-b719-b3c4d5e6f702", "Kill/02.dsf", 1765800000000000102, 52.50),
	}
}

// TestHistoryKillHelperProcess is the child process re-executed by
// TestHistoryKillBoundaries. It skips standalone, takes its role, boundary,
// and absolute DB path via flag.Args() (never environment variables), writes a
// boundary marker line to stdout, and blocks until killed by its parent.
func TestHistoryKillHelperProcess(t *testing.T) {
	args := flag.Args()
	if len(args) == 0 || args[0] != historyKillHelperRole {
		t.Skip("history kill boundary helper: run by TestHistoryKillBoundaries alone")
	}
	if len(args) != 3 || !slices.Contains(allHistoryKillBoundaries, args[1]) || !filepath.IsAbs(args[2]) {
		t.Fatalf("history kill helper takes <role> <boundary> <abs-db-path>, got %q", args)
	}
	boundary, dbPath := args[1], args[2]
	s, err := OpenStore(dbPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "helper open: %v\n", err)
		os.Exit(2)
	}
	s.identifiedHooks = &identifiedHistoryHooks{
		onBoundary: func(name string) error {
			if name == boundary {
				fmt.Printf("BOUNDARY:%s\n", name)
				_ = os.Stdout.Sync()
				select {}
			}
			return nil
		},
	}
	if _, err := s.InsertIdentifiedHistoryBatch(context.Background(), killBatchFixture()); err != nil {
		fmt.Fprintf(os.Stderr, "helper insert: %v\n", err)
		os.Exit(3)
	}
	fmt.Println("UNEXPECTED_FINISH")
	os.Exit(4)
}

func verifyReopenedFromCommitOn(t *testing.T, dbPath string, batch []IdentifiedHistoryRow, seedOrdPath string) {
	t.Helper()
	ctx := context.Background()
	s, err := OpenStore(dbPath)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	defer s.Close()

	// Rows exist once already, alongside the pre-existing ordinary row.
	wantRows := int64(1 + len(batch))
	if n, err := s.HistoryEventCount(ctx); err != nil || n != wantRows {
		t.Fatalf("HistoryEventCount after reopen = %d (err %v), want %d", n, err, wantRows)
	}
	var evCount int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM playback_history_identified`).Scan(&evCount); err != nil || evCount != len(batch) {
		t.Fatalf("evidence count after reopen = %d (err %v), want %d", evCount, err, len(batch))
	}
	list, err := s.ListHistory(ctx, "", 20, 0)
	if err != nil || len(list) != 1+len(batch) {
		t.Fatalf("ListHistory after reopen = %d (err %v), want %d", len(list), err, 1+len(batch))
	}
	gotIDs := map[string]bool{}
	foundSeed := false
	for _, ev := range list {
		if ev.Path == seedOrdPath && ev.HistoryEventID == "" {
			foundSeed = true
		}
		if ev.HistoryEventID != "" {
			gotIDs[ev.HistoryEventID] = true
		}
	}
	if !foundSeed {
		t.Fatalf("pre-existing ordinary row %q missing from ListHistory", seedOrdPath)
	}
	for _, row := range batch {
		if !gotIDs[row.HistoryEventID] {
			t.Fatalf("identified event %q missing from ListHistory", row.HistoryEventID)
		}
	}

	// Identical resend passes the barrier, answers stored outcome, moves counter, adds no duplicate.
	var cBefore, cAfter int64
	if err := s.db.QueryRowContext(ctx, `SELECT counter FROM history_sync_state WHERE id = 1`).Scan(&cBefore); err != nil {
		t.Fatalf("read counter before resend: %v", err)
	}
	var syncCalls int
	s.identifiedHooks = &identifiedHistoryHooks{
		syncParentDir: func(p string) error {
			syncCalls++
			return fsutil.SyncParentDir(p)
		},
	}
	res, err := s.InsertIdentifiedHistoryBatch(ctx, batch)
	s.identifiedHooks = nil
	if err != nil || len(res) != len(batch) {
		t.Fatalf("identical resend = %+v, %v", res, err)
	}
	for i, r := range res {
		if r.Outcome != IdentifiedOutcomeOrdinaryOnly || r.Reason != IdentifiedReasonNotShared {
			t.Errorf("identical resend[%d] = %+v, want ordinary_only/not_shared", i, r)
		}
	}
	if syncCalls != 1 {
		t.Errorf("identical resend dir sync calls = %d, want 1", syncCalls)
	}
	if err := s.db.QueryRowContext(ctx, `SELECT counter FROM history_sync_state WHERE id = 1`).Scan(&cAfter); err != nil {
		t.Fatalf("read counter after resend: %v", err)
	}
	if cAfter <= cBefore {
		t.Errorf("counter did not advance on identical resend: %d -> %d", cBefore, cAfter)
	}
	if n, err := s.HistoryEventCount(ctx); err != nil || n != wantRows {
		t.Fatalf("HistoryEventCount after identical resend = %d (err %v), want %d", n, err, wantRows)
	}

	// Changed resend answers id_conflict and inserts nothing.
	changed := batch[0]
	changed.DurationUsed += 1.0
	cres, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{changed})
	if err != nil || len(cres) != 1 || cres[0].Outcome != IdentifiedOutcomeIDConflict || cres[0].Reason != "" {
		t.Fatalf("changed resend = %+v, %v; want id_conflict", cres, err)
	}
	if n, err := s.HistoryEventCount(ctx); err != nil || n != wantRows {
		t.Fatalf("HistoryEventCount after changed resend = %d (err %v), want %d", n, err, wantRows)
	}

	// Ordinary history writes and ListHistory remain intact.
	if err := s.InsertHistoryBatch(ctx, []PlaybackHistoryRow{{
		DeviceToken: "deadbeef", Path: "Ordinary/post_kill.flac", StartedAt: 1765800000000000999, DurationUsed: 9.0,
	}}); err != nil {
		t.Fatalf("ordinary insert after reopen: %v", err)
	}
	if list, err := s.ListHistory(ctx, "", 20, 0); err != nil || len(list) != 2+len(batch) {
		t.Fatalf("ListHistory after ordinary insert = %d (err %v), want %d", len(list), err, 2+len(batch))
	}
}

// TestHistoryKillBoundaries sends real SIGKILL to a re-executed child at every
// writer boundary (after_pragma, after_begin, after_rows, after_commit,
// after_dir_sync, after_restore), confirming exact boundary marker and SIGKILL
// wait status, then reopens and verifies pre-COMMIT rollback, from-COMMIT-on
// durability + barrier resend + id_conflict, and ordinary history integrity.
func TestHistoryKillBoundaries(t *testing.T) {
	requireSIGKILLSupport(t)
	if !fsutil.SyncsParentDir {
		t.Skip("kill boundary tests require fsutil.SyncsParentDir")
	}

	ctx := context.Background()
	batch := killBatchFixture()
	seedOrdPath := "Ordinary/pre_kill.flac"

	for _, tc := range []struct {
		boundary   string
		fromCommit bool
	}{
		{historyBoundaryAfterPragma, false},
		{historyBoundaryAfterBegin, false},
		{historyBoundaryAfterRows, false},
		{historyBoundaryAfterCommit, true},
		{historyBoundaryAfterDirSync, true},
		{historyBoundaryAfterRestore, true},
	} {
		t.Run(tc.boundary, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "bridge.db")
			seed, err := OpenStore(dbPath)
			if err != nil {
				t.Fatal(err)
			}
			if err := seed.InsertHistoryBatch(ctx, []PlaybackHistoryRow{{
				DeviceToken: "deadbeef", Path: seedOrdPath, StartedAt: 1765800000000000001, DurationUsed: 15.0,
			}}); err != nil {
				_ = seed.Close()
				t.Fatal(err)
			}
			if err := seed.Close(); err != nil {
				t.Fatal(err)
			}

			cmd := exec.Command(os.Args[0], "-test.run=^TestHistoryKillHelperProcess$", "-test.timeout=2m", "--", historyKillHelperRole, tc.boundary, dbPath)
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			var stderrBuf strings.Builder
			cmd.Stderr = &stderrBuf
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}

			markerCh := make(chan string, 1)
			go func() {
				sc := bufio.NewScanner(stdout)
				for sc.Scan() {
					line := sc.Text()
					if strings.HasPrefix(line, "BOUNDARY:") {
						markerCh <- line
						return
					}
				}
				close(markerCh)
			}()

			var marker string
			select {
			case m, ok := <-markerCh:
				if !ok {
					_ = cmd.Wait()
					t.Fatalf("child exited before marker (stderr=%q)", stderrBuf.String())
				}
				marker = m
			case <-time.After(30 * time.Second):
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
				t.Fatalf("timed out waiting for boundary marker %q (stderr=%q)", tc.boundary, stderrBuf.String())
			}

			wantMarker := "BOUNDARY:" + tc.boundary
			if marker != wantMarker {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
				t.Fatalf("marker = %q, want %q (inconclusive)", marker, wantMarker)
			}

			waitDesc := killChildSIGKILL(t, cmd)
			t.Logf("confirmed kill: boundary=%s marker=%s %s", tc.boundary, marker, waitDesc)

			if tc.fromCommit {
				verifyReopenedFromCommitOn(t, dbPath, batch, seedOrdPath)
				return
			}

			// Before COMMIT: nothing stored, resend inserts once, ordinary history intact.
			s, err := OpenStore(dbPath)
			if err != nil {
				t.Fatalf("reopen store: %v", err)
			}
			defer s.Close()
			if n, err := s.HistoryEventCount(ctx); err != nil || n != 1 {
				t.Fatalf("HistoryEventCount before COMMIT = %d (err %v), want 1 (seed only)", n, err)
			}
			var evCount int
			if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM playback_history_identified`).Scan(&evCount); err != nil || evCount != 0 {
				t.Fatalf("evidence count before COMMIT = %d (err %v), want 0", evCount, err)
			}
			var counter int64
			if err := s.db.QueryRowContext(ctx, `SELECT counter FROM history_sync_state WHERE id = 1`).Scan(&counter); err != nil || counter != 0 {
				t.Fatalf("counter before COMMIT = %d (err %v), want 0", counter, err)
			}
			list, err := s.ListHistory(ctx, "", 20, 0)
			if err != nil || len(list) != 1 || list[0].Path != seedOrdPath || list[0].HistoryEventID != "" {
				t.Fatalf("ListHistory before COMMIT = %+v (err %v)", list, err)
			}

			// Resend inserts once.
			res, err := s.InsertIdentifiedHistoryBatch(ctx, batch)
			if err != nil || len(res) != len(batch) {
				t.Fatalf("resend after pre-COMMIT kill = %+v, %v", res, err)
			}
			for i, r := range res {
				if r.Outcome != IdentifiedOutcomeOrdinaryOnly || r.Reason != IdentifiedReasonNotShared {
					t.Errorf("resend[%d] = %+v, want ordinary_only/not_shared", i, r)
				}
			}
			if n, err := s.HistoryEventCount(ctx); err != nil || n != int64(1+len(batch)) {
				t.Fatalf("HistoryEventCount after resend = %d (err %v), want %d", n, err, 1+len(batch))
			}
			if err := s.InsertHistoryBatch(ctx, []PlaybackHistoryRow{{
				DeviceToken: "deadbeef", Path: "Ordinary/post_kill.flac", StartedAt: 1765800000000000999, DurationUsed: 9.0,
			}}); err != nil {
				t.Fatalf("ordinary insert after pre-COMMIT kill: %v", err)
			}
			if list, err := s.ListHistory(ctx, "", 20, 0); err != nil || len(list) != 2+len(batch) {
				t.Fatalf("ListHistory after ordinary insert = %d (err %v), want %d", len(list), err, 2+len(batch))
			}
		})
	}
}
