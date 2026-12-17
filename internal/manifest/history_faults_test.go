package manifest

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// TestStoreURICheckpointFullFSync pins storeURI's PRAGMA set including
// checkpoint_fullfsync(1) and verifies live connections open with
// synchronous=NORMAL(1) and checkpoint_fullfsync=1.
func TestStoreURICheckpointFullFSync(t *testing.T) {
	uri := storeURI(filepath.Join(t.TempDir(), "bridge.db"), "", "")
	for _, want := range []string{
		"_pragma=journal_mode(WAL)",
		"_pragma=busy_timeout(5000)",
		"_pragma=foreign_keys(1)",
		"_pragma=synchronous(NORMAL)",
		"_pragma=checkpoint_fullfsync(1)",
	} {
		if !strings.Contains(uri, want) {
			t.Errorf("storeURI missing %q: %s", want, uri)
		}
	}
	s := openTempStore(t)
	var syncMode, cpFF int
	if err := s.db.QueryRow(`PRAGMA synchronous`).Scan(&syncMode); err != nil || syncMode != 1 {
		t.Fatalf("PRAGMA synchronous = %d (err %v), want 1 (NORMAL)", syncMode, err)
	}
	if err := s.db.QueryRow(`PRAGMA checkpoint_fullfsync`).Scan(&cpFF); err != nil || cpFF != 1 {
		t.Fatalf("PRAGMA checkpoint_fullfsync = %d (err %v), want 1", cpFF, err)
	}
}

func assertConnPoolPragmas(t *testing.T, ctx context.Context, c *sql.Conn, label string) {
	t.Helper()
	var syncMode, ff, cpFF int
	if err := c.QueryRowContext(ctx, `PRAGMA synchronous`).Scan(&syncMode); err != nil || syncMode != 1 {
		t.Errorf("%s synchronous=%d (err %v), want NORMAL=1", label, syncMode, err)
	}
	if err := c.QueryRowContext(ctx, `PRAGMA fullfsync`).Scan(&ff); err != nil || ff != 0 {
		t.Errorf("%s fullfsync=%d (err %v), want 0", label, ff, err)
	}
	if err := c.QueryRowContext(ctx, `PRAGMA checkpoint_fullfsync`).Scan(&cpFF); err != nil || cpFF != 1 {
		t.Errorf("%s checkpoint_fullfsync=%d (err %v), want 1", label, cpFF, err)
	}
}

func markSinglePoolConn(t *testing.T, ctx context.Context, s *Store) {
	t.Helper()
	s.db.SetMaxOpenConns(1)
	s.db.SetMaxIdleConns(1)
	c, err := s.db.Conn(ctx)
	if err != nil {
		t.Fatalf("checkout single conn to mark: %v", err)
	}
	defer c.Close()
	if _, err := c.ExecContext(ctx, `CREATE TEMP TABLE _fault_conn_mark (id INTEGER)`); err != nil {
		t.Fatalf("create conn marker: %v", err)
	}
	var n int
	if err := c.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_temp_master WHERE type='table' AND name='_fault_conn_mark'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("verify conn marker = %d (err %v), want 1", n, err)
	}
}

func requireMarkedConnDiscarded(t *testing.T, ctx context.Context, s *Store, label string) {
	t.Helper()
	c, err := s.db.Conn(ctx)
	if err != nil {
		t.Fatalf("checkout replacement conn (%s): %v", label, err)
	}
	defer c.Close()
	var marked int
	if err := c.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_temp_master WHERE type='table' AND name='_fault_conn_mark'`).Scan(&marked); err != nil {
		t.Fatalf("query conn marker (%s): %v", label, err)
	}
	if marked != 0 {
		t.Errorf("%s kept original physical connection in pool", label)
	}
	assertConnPoolPragmas(t, ctx, c, label)
}

func requirePoolNormal(t *testing.T, s *Store, slots int) {
	t.Helper()
	ctx := context.Background()
	conns := make([]*sql.Conn, 0, slots)
	defer func() {
		for _, c := range conns {
			_ = c.Close()
		}
	}()
	for i := range slots {
		c, err := s.db.Conn(ctx)
		if err != nil {
			t.Fatalf("checkout slot %d: %v", i, err)
		}
		conns = append(conns, c)
		assertConnPoolPragmas(t, ctx, c, fmt.Sprintf("slot %d", i))
	}
}

// TestHistoryFaults pins every injected fault and refusal of the pinned
// identified history writer: directory sync failure, missing/non-regular -wal
// via stat hook, simulated failed COMMIT + reopen recovery, restore failure
// discarding the connection, wrong synchronous/fullfsync/journal_mode readback,
// context cancellation at every boundary, one-connection-pool cleanup on landed
// BEGIN+cancel / failed row / conflicts-only, simulated darwin fullfsync
// round-trip, no-locks refusal across first opener / concurrent second opener /
// hard-linked lock file under HoldLiveStore, and SyncsParentDir==false refusal.
func TestHistoryFaults(t *testing.T) {
	ctx := context.Background()

	t.Run("no_directory_barrier_refusal", func(t *testing.T) {
		s := openTempStore(t)
		s.identifiedHooks = &identifiedHistoryHooks{hasDirBarrier: func() bool { return false }}
		row := sampleIdentifiedRow("4bf2a3b4-c5d6-4e7f-a608-a2b3c4d5e601", "Fault/nobarrier.flac", 1765800000000000001, 10)
		if _, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{row}); !errors.Is(err, ErrDurableHistoryUnsupported) {
			t.Fatalf("hasDirBarrier=false = %v, want ErrDurableHistoryUnsupported", err)
		}
		if n, _ := s.HistoryEventCount(ctx); n != 0 {
			t.Fatalf("rows=%d, want 0", n)
		}
	})

	t.Run("no_locks_refusal", func(t *testing.T) {
		row := sampleIdentifiedRow("4bf2a3b4-c5d6-4e7f-a608-a2b3c4d5e602", "Fault/nolocks.flac", 1765800000000000002, 10)
		assertNoLocksRefusal := func(t *testing.T, s *Store) {
			t.Helper()
			defer func() { s.identifiedHooks = nil }()
			if !s.holdNoLocks {
				t.Fatalf("store.holdNoLocks = false, want true")
			}
			// Combined-condition precedence: without a directory barrier on a lockless
			// store, ErrDurableHistoryUnsupported precedes ErrDurableHistoryNoLocks.
			s.identifiedHooks = &identifiedHistoryHooks{hasDirBarrier: func() bool { return false }}
			if _, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{row}); !errors.Is(err, ErrDurableHistoryUnsupported) {
				t.Fatalf("no-locks + no-barrier insert = %v, want ErrDurableHistoryUnsupported", err)
			}
			if n, err := s.HistoryEventCount(ctx); err != nil || n != 0 {
				t.Fatalf("rows after combined refusal = %d (err %v), want 0", n, err)
			}
			// With a directory barrier present, the lockless store refuses with
			// ErrDurableHistoryNoLocks on every platform (including Windows where
			// fsutil.SyncsParentDir is false).
			s.identifiedHooks = &identifiedHistoryHooks{hasDirBarrier: func() bool { return true }}
			if _, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{row}); !errors.Is(err, ErrDurableHistoryNoLocks) {
				t.Fatalf("no-locks insert = %v, want ErrDurableHistoryNoLocks", err)
			}
			if n, err := s.HistoryEventCount(ctx); err != nil || n != 0 {
				t.Fatalf("rows after no-locks refusal = %d (err %v), want 0", n, err)
			}
			s.identifiedHooks = nil
			if err := s.InsertHistoryBatch(ctx, []PlaybackHistoryRow{row.PlaybackHistoryRow}); err != nil {
				t.Fatalf("ordinary insert on no-locks store failed: %v", err)
			}
		}

		t.Run("first_opener", func(t *testing.T) {
			setStoreLockTry(t, answering(noLocksErrno))
			s, err := OpenStore(filepath.Join(t.TempDir(), "bridge.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			assertNoLocksRefusal(t, s)
		})

		t.Run("second_concurrent_opener", func(t *testing.T) {
			setStoreLockTry(t, answering(noLocksErrno))
			dbPath := filepath.Join(t.TempDir(), "bridge.db")
			s1, err := OpenStore(dbPath)
			if err != nil {
				t.Fatal(err)
			}
			defer s1.Close()
			// Second store opens while s1 holds the lockless registry entry (existing-entry arm).
			s2, err := OpenStore(dbPath)
			if err != nil {
				t.Fatal(err)
			}
			defer s2.Close()
			assertNoLocksRefusal(t, s2)
		})

		t.Run("hard_link_under_HoldLiveStore", func(t *testing.T) {
			root := t.TempDir()
			dirA, dirB := filepath.Join(root, "a"), filepath.Join(root, "b")
			for _, d := range []string{dirA, dirB} {
				if err := os.MkdirAll(d, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			dbA, dbB := filepath.Join(dirA, "bridge.db"), filepath.Join(dirB, "bridge.db")
			openAndClose(t, dbA)
			if err := os.Link(StoreOpenLockPath(dbA), StoreOpenLockPath(dbB)); err != nil {
				t.Skipf("hard links unsupported here: %v", err)
			}
			// Take HoldLiveStore on dbA while filesystem answers no locks, creating the lockless entry.
			storeLockSeamMu.Lock()
			prevTry := storeLockTry
			storeLockTry = answering(noLocksErrno)
			storeLockSeamMu.Unlock()
			releaseLive, err := HoldLiveStore(dbA)
			storeLockSeamMu.Lock()
			storeLockTry = prevTry
			storeLockSeamMu.Unlock()
			if err != nil {
				t.Fatalf("HoldLiveStore(dbA): %v", err)
			}
			defer releaseLive()

			// OpenStore(dbB) resolves the hard-linked lock file to dbA's lockless entry via os.SameFile.
			sB, err := OpenStore(dbB)
			if err != nil {
				t.Fatalf("OpenStore(dbB): %v", err)
			}
			defer sB.Close()
			assertNoLocksRefusal(t, sB)
		})
	})

	if !fsutil.SyncsParentDir {
		t.Skip("remaining fault tests require fsutil.SyncsParentDir")
	}

	t.Run("dir_sync_fails_then_resend_passes", func(t *testing.T) {
		s := openTempStore(t)
		row := sampleIdentifiedRow("4bf2a3b4-c5d6-4e7f-a608-a2b3c4d5e603", "Fault/dirsync.flac", 1765800000000000003, 12.5)
		syncCalls := 0
		s.identifiedHooks = &identifiedHistoryHooks{
			syncParentDir: func(string) error {
				syncCalls++
				return errors.New("injected dir sync error")
			},
		}
		if _, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{row}); err == nil {
			t.Fatal("dir sync failure returned nil")
		}
		if syncCalls != 1 {
			t.Fatalf("syncParentDir calls = %d, want 1", syncCalls)
		}
		if n, _ := s.HistoryEventCount(ctx); n != 1 {
			t.Fatalf("rows after dir sync failure = %d, want 1 (commit stands)", n)
		}
		requirePoolNormal(t, s, 1)

		var cBefore, cAfter int64
		_ = s.db.QueryRow(`SELECT counter FROM history_sync_state WHERE id = 1`).Scan(&cBefore)
		resendSyncs := 0
		s.identifiedHooks = &identifiedHistoryHooks{
			syncParentDir: func(p string) error {
				resendSyncs++
				return fsutil.SyncParentDir(p)
			},
		}
		res, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{row})
		s.identifiedHooks = nil
		if err != nil || len(res) != 1 || res[0].Outcome != IdentifiedOutcomeOrdinaryOnly || res[0].Reason != IdentifiedReasonNotShared {
			t.Fatalf("resend after dir sync failure = %+v, %v", res, err)
		}
		if resendSyncs != 1 {
			t.Fatalf("resend sync calls = %d, want 1", resendSyncs)
		}
		_ = s.db.QueryRow(`SELECT counter FROM history_sync_state WHERE id = 1`).Scan(&cAfter)
		if n, _ := s.HistoryEventCount(ctx); n != 1 || cAfter <= cBefore {
			t.Fatalf("post-resend rows=%d counter=%d->%d", n, cBefore, cAfter)
		}
	})

	t.Run("wal_missing_or_nonregular_via_stat_hook", func(t *testing.T) {
		dirInfo, err := os.Lstat(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			name string
			fn   func(string) (os.FileInfo, error)
		}{
			{"missing", func(string) (os.FileInfo, error) { return nil, fs.ErrNotExist }},
			{"non_regular_dir", func(string) (os.FileInfo, error) { return dirInfo, nil }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s := openTempStore(t)
				row := sampleIdentifiedRow("4bf2a3b4-c5d6-4e7f-a608-a2b3c4d5e604", "Fault/wal.flac", 1765800000000000004, 15)
				syncCalled := false
				s.identifiedHooks = &identifiedHistoryHooks{
					statWAL:       tc.fn,
					syncParentDir: func(string) error { syncCalled = true; return nil },
				}
				if _, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{row}); err == nil {
					t.Fatalf("%s WAL stat returned nil", tc.name)
				}
				if syncCalled {
					t.Errorf("syncParentDir ran despite failed -wal stat")
				}
				if n, _ := s.HistoryEventCount(ctx); n != 1 {
					t.Fatalf("rows after -wal stat error = %d, want 1", n)
				}
				requirePoolNormal(t, s, 1)

				s.identifiedHooks = nil
				res, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{row})
				if err != nil || len(res) != 1 || res[0].Outcome != IdentifiedOutcomeOrdinaryOnly || res[0].Reason != IdentifiedReasonNotShared {
					t.Fatalf("resend after -wal stat error = %+v, %v", res, err)
				}
				if n, _ := s.HistoryEventCount(ctx); n != 1 {
					t.Fatalf("rows after resend = %d, want 1", n)
				}
			})
		}
	})

	t.Run("simulated_failed_commit_then_reopen", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "bridge.db")
		s, err := OpenStore(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		seedOrdPath := "Ordinary/sim_commit.flac"
		if err := s.InsertHistoryBatch(ctx, []PlaybackHistoryRow{{
			DeviceToken: "deadbeef", Path: seedOrdPath, StartedAt: 1765800000000000001, DurationUsed: 11,
		}}); err != nil {
			_ = s.Close()
			t.Fatal(err)
		}
		batch := killBatchFixture()
		s.identifiedHooks = &identifiedHistoryHooks{
			afterRealCommitErr: func() error { return errors.New("simulated failed COMMIT") },
		}
		if _, err := s.InsertIdentifiedHistoryBatch(ctx, batch); err == nil {
			_ = s.Close()
			t.Fatal("simulated failed COMMIT returned nil")
		}
		s.identifiedHooks = nil
		requirePoolNormal(t, s, 1)
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		verifyReopenedFromCommitOn(t, dbPath, batch, seedOrdPath)
	})

	t.Run("restore_fails_discards_connection", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			wantErr string
			setup   func() (*identifiedHistoryHooks, func(*testing.T))
		}{
			{
				name:    "exec_error",
				wantErr: "durable history restore failed",
				setup: func() (*identifiedHistoryHooks, func(*testing.T)) {
					return &identifiedHistoryHooks{
						restoreSafety: func(context.Context, *sql.Conn, bool) error { return errors.New("restore pragma failed") },
					}, nil
				},
			},
			{
				name:    "sync_readback_still_full",
				wantErr: "durable history restore synchronous=2, want 1",
				setup: func() (*identifiedHistoryHooks, func(*testing.T)) {
					var restoreSyncReads int
					return &identifiedHistoryHooks{
						readSynchronous: func(ctx context.Context, conn *sql.Conn, restoring bool) (int, error) {
							if restoring {
								restoreSyncReads++
								return 2, nil
							}
							var v int
							return v, conn.QueryRowContext(ctx, `PRAGMA synchronous`).Scan(&v)
						},
					}, func(t *testing.T) {
						t.Helper()
						if restoreSyncReads != 1 {
							t.Errorf("restoring synchronous readback calls = %d, want 1", restoreSyncReads)
						}
					}
				},
			},
			{
				name:    "darwin_fullfsync_readback_still_on",
				wantErr: "durable history restore fullfsync=1, want 0",
				setup: func() (*identifiedHistoryHooks, func(*testing.T)) {
					var restoreFFReads int
					return &identifiedHistoryHooks{
						useFullFSync: func() bool { return true },
						readFullFSync: func(ctx context.Context, conn *sql.Conn, restoring bool) (int, error) {
							if restoring {
								restoreFFReads++
								return 1, nil
							}
							var v int
							return v, conn.QueryRowContext(ctx, `PRAGMA fullfsync`).Scan(&v)
						},
					}, func(t *testing.T) {
						t.Helper()
						if restoreFFReads != 1 {
							t.Errorf("restoring fullfsync readback calls = %d, want 1", restoreFFReads)
						}
					}
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s := openTempStore(t)
				markSinglePoolConn(t, ctx, s)

				row := sampleIdentifiedRow("4bf2a3b4-c5d6-4e7f-a608-a2b3c4d5e605", "Fault/restore.flac", 1765800000000000005, 18)
				hook, checkHook := tc.setup()
				s.identifiedHooks = hook
				_, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{row})
				s.identifiedHooks = nil
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("restore failure (%s) err = %v, want %q", tc.name, err, tc.wantErr)
				}
				if checkHook != nil {
					checkHook(t)
				}

				// Connection must be discarded (marker gone) and replacement reads NORMAL=1, fullfsync=0, checkpoint_fullfsync=1.
				requireMarkedConnDiscarded(t, ctx, s, "replacement conn")

				// Rows stand and resend resolves cleanly.
				if n, err := s.HistoryEventCount(ctx); err != nil || n != 1 {
					t.Fatalf("rows after restore failure = %d (err %v), want 1", n, err)
				}
				res, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{row})
				if err != nil || len(res) != 1 || res[0].Outcome != IdentifiedOutcomeOrdinaryOnly {
					t.Fatalf("resend after restore failure = %+v, %v", res, err)
				}
				if n, err := s.HistoryEventCount(ctx); err != nil || n != 1 {
					t.Fatalf("rows after resend = %d (err %v), want 1", n, err)
				}
			})
		}
	})

	t.Run("readback_mismatch_refuses_with_nothing_written", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			wantErr string
			hook    *identifiedHistoryHooks
		}{
			{"wrong_synchronous", "durable history synchronous=1, want 2", &identifiedHistoryHooks{
				readSynchronous: func(ctx context.Context, conn *sql.Conn, restoring bool) (int, error) {
					if !restoring {
						return 1, nil
					}
					var v int
					return v, conn.QueryRowContext(ctx, `PRAGMA synchronous`).Scan(&v)
				},
			}},
			{"wrong_journal_mode", `durable history journal_mode="delete", want wal`, &identifiedHistoryHooks{
				readJournalMode: func(context.Context, *sql.Conn) (string, error) { return "delete", nil },
			}},
			{"wrong_darwin_fullfsync", "durable history fullfsync=0, want 1", &identifiedHistoryHooks{
				useFullFSync: func() bool { return true },
				readFullFSync: func(ctx context.Context, conn *sql.Conn, restoring bool) (int, error) {
					if !restoring {
						return 0, nil
					}
					var v int
					return v, conn.QueryRowContext(ctx, `PRAGMA fullfsync`).Scan(&v)
				},
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s := openTempStore(t)
				markSinglePoolConn(t, ctx, s)
				row := sampleIdentifiedRow("4bf2a3b4-c5d6-4e7f-a608-a2b3c4d5e606", "Fault/readback.flac", 1765800000000000006, 20)
				s.identifiedHooks = tc.hook
				_, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{row})
				s.identifiedHooks = nil
				if err == nil {
					t.Fatalf("readback mismatch %s returned nil", tc.name)
				}
				if err.Error() != tc.wantErr {
					t.Fatalf("readback mismatch %s err = %q, want %q", tc.name, err.Error(), tc.wantErr)
				}
				requireMarkedConnDiscarded(t, ctx, s, "readback mismatch replacement conn")
				if n, err := s.HistoryEventCount(ctx); err != nil || n != 0 {
					t.Fatalf("rows after readback mismatch = %d (err %v), want 0", n, err)
				}
				requirePoolNormal(t, s, 1)
				res, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{row})
				if err != nil || len(res) != 1 || res[0].Outcome != IdentifiedOutcomeOrdinaryOnly {
					t.Fatalf("resend after readback mismatch = %+v, %v", res, err)
				}
			})
		}
	})

	t.Run("simulated_darwin_fullfsync_roundtrip", func(t *testing.T) {
		s := openTempStore(t)
		s.db.SetMaxOpenConns(1)
		s.db.SetMaxIdleConns(1)
		var ffDuring int
		s.identifiedHooks = &identifiedHistoryHooks{
			useFullFSync: func() bool { return true },
			readFullFSync: func(ctx context.Context, conn *sql.Conn, restoring bool) (int, error) {
				var v int
				err := conn.QueryRowContext(ctx, `PRAGMA fullfsync`).Scan(&v)
				if !restoring {
					ffDuring = v
				}
				return v, err
			},
		}
		row := sampleIdentifiedRow("4bf2a3b4-c5d6-4e7f-a608-a2b3c4d5e607", "Fault/darwin.flac", 1765800000000000007, 22)
		if res, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{row}); err != nil || len(res) != 1 {
			t.Fatalf("simulated darwin insert = %+v, %v", res, err)
		}
		if ffDuring != 1 {
			t.Errorf("fullfsync during write = %d, want 1", ffDuring)
		}
		requirePoolNormal(t, s, 1)
	})

	t.Run("context_cancelled_at_each_boundary", func(t *testing.T) {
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
				s := openTempStore(t)
				s.db.SetMaxOpenConns(1)
				s.db.SetMaxIdleConns(1)
				cctx, cancel := context.WithCancel(ctx)
				defer cancel()
				s.identifiedHooks = &identifiedHistoryHooks{
					onBoundary: func(name string) error {
						if name == tc.boundary {
							cancel()
						}
						return nil
					},
				}
				row := sampleIdentifiedRow("4bf2a3b4-c5d6-4e7f-a608-a2b3c4d5e608", "Fault/cancel.flac", 1765800000000000008, 25)
				if _, err := s.InsertIdentifiedHistoryBatch(cctx, []IdentifiedHistoryRow{row}); !errors.Is(err, context.Canceled) {
					t.Fatalf("cancel at %s = %v, want context.Canceled", tc.boundary, err)
				}
				s.identifiedHooks = nil
				requirePoolNormal(t, s, 1)

				wantStored := int64(0)
				if tc.fromCommit {
					wantStored = 1
				}
				if n, _ := s.HistoryEventCount(ctx); n != wantStored {
					t.Fatalf("rows after cancel at %s = %d, want %d", tc.boundary, n, wantStored)
				}
				var cBefore, cAfter int64
				_ = s.db.QueryRow(`SELECT counter FROM history_sync_state WHERE id = 1`).Scan(&cBefore)
				res, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{row})
				if err != nil || len(res) != 1 || res[0].Outcome != IdentifiedOutcomeOrdinaryOnly || res[0].Reason != IdentifiedReasonNotShared {
					t.Fatalf("resend after cancel at %s = %+v, %v", tc.boundary, res, err)
				}
				_ = s.db.QueryRow(`SELECT counter FROM history_sync_state WHERE id = 1`).Scan(&cAfter)
				if n, _ := s.HistoryEventCount(ctx); n != 1 {
					t.Fatalf("rows after resend = %d, want 1", n)
				}
				if tc.fromCommit && cAfter <= cBefore {
					t.Errorf("counter did not move on resend after %s cancel: %d -> %d", tc.boundary, cBefore, cAfter)
				}
			})
		}
	})

	t.Run("one_conn_pool_cleanup", func(t *testing.T) {
		markSingleConn := func(t *testing.T, s *Store) {
			t.Helper()
			markSinglePoolConn(t, ctx, s)
		}
		assertNormalOrGone := func(t *testing.T, s *Store) {
			t.Helper()
			c, err := s.db.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			assertConnPoolPragmas(t, ctx, c, "one-conn pool")
		}

		t.Run("landed_begin_then_cancel", func(t *testing.T) {
			s := openTempStore(t)
			markSingleConn(t, s)
			cctx, cancel := context.WithCancel(ctx)
			s.identifiedHooks = &identifiedHistoryHooks{
				onBoundary: func(name string) error {
					if name == historyBoundaryAfterBegin {
						cancel()
					}
					return nil
				},
			}
			row := sampleIdentifiedRow("4bf2a3b4-c5d6-4e7f-a608-a2b3c4d5e611", "Pool/cancel.flac", 1765800000000000011, 10)
			if _, err := s.InsertIdentifiedHistoryBatch(cctx, []IdentifiedHistoryRow{row}); !errors.Is(err, context.Canceled) {
				t.Fatalf("err = %v, want context.Canceled", err)
			}
			s.identifiedHooks = nil
			assertNormalOrGone(t, s)
			if n, _ := s.HistoryEventCount(ctx); n != 0 {
				t.Fatalf("rows=%d, want 0", n)
			}
		})

		t.Run("failed_row", func(t *testing.T) {
			s := openTempStore(t)
			if _, err := s.db.Exec(`CREATE TRIGGER abort_one_conn BEFORE INSERT ON playback_history_identified
				WHEN NEW.history_event_id = '4bf2a3b4-c5d6-4e7f-a608-a2b3c4d5e612'
				BEGIN SELECT RAISE(ABORT, 'row failed'); END`); err != nil {
				t.Fatal(err)
			}
			markSingleConn(t, s)
			row := sampleIdentifiedRow("4bf2a3b4-c5d6-4e7f-a608-a2b3c4d5e612", "Pool/failrow.flac", 1765800000000000012, 10)
			if _, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{row}); err == nil {
				t.Fatal("trigger-aborted row returned nil")
			}
			assertNormalOrGone(t, s)
			if n, _ := s.HistoryEventCount(ctx); n != 0 {
				t.Fatalf("rows=%d, want 0", n)
			}
		})

		t.Run("conflicts_only", func(t *testing.T) {
			s := openTempStore(t)
			seed := sampleIdentifiedRow("4bf2a3b4-c5d6-4e7f-a608-a2b3c4d5e613", "Pool/conflict.flac", 1765800000000000013, 10)
			if _, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{seed}); err != nil {
				t.Fatal(err)
			}
			markSingleConn(t, s)
			conflict := seed
			conflict.DurationUsed = 99
			res, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{conflict})
			if err != nil || len(res) != 1 || res[0].Outcome != IdentifiedOutcomeIDConflict {
				t.Fatalf("conflicts-only = %+v, %v", res, err)
			}
			assertNormalOrGone(t, s)
			if n, _ := s.HistoryEventCount(ctx); n != 1 {
				t.Fatalf("rows=%d, want 1", n)
			}
		})
	})
}
