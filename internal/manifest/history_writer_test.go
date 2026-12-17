package manifest

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/dsn"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

func sampleIdentifiedRow(id, path string, startedAt int64, dur float64) IdentifiedHistoryRow {
	return IdentifiedHistoryRow{
		SourceIncarnation: "90e7f809-1a2b-43c4-bb5d-f708192a3b4c",
		HistoryEventID:    id,
		ProducerBinding:   "a1f8091a-2b3c-44d5-8c6e-08192a3b4c5d",
		PlaybackHistoryRow: PlaybackHistoryRow{
			DeviceToken: "aabbccdd", Path: NormalizeHistoryPath(path),
			StartedAt: startedAt, DurationUsed: dur,
			Codec: "FLAC", VariantID: "v24", IfaceType: "USB-DAC",
			DeviceName: "Desk DAC", OutputRate: 176400, IsDoP: true,
		},
	}
}

// TestHistoryWriterIsolation pins ordinary-pool connection isolation after
// identified writes, s.mu serialization scoped to BEGIN..COMMIT (not directory
// sync), landed-BEGIN cancellation cleanup, and platform refusal.
func TestHistoryWriterIsolation(t *testing.T) {
	ctx := context.Background()

	t.Run("unsupported_platform_refusal", func(t *testing.T) {
		s := openTempStore(t)
		s.identifiedHooks = &identifiedHistoryHooks{hasDirBarrier: func() bool { return false }}
		row := sampleIdentifiedRow("4bf2a3b4-c5d6-4e7f-a608-a2b3c4d5e6f7", "A/1.flac", 1765800000000000001, 12.5)
		if _, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{row}); !errors.Is(err, ErrDurableHistoryUnsupported) {
			t.Fatalf("unsupported insert = %v, want ErrDurableHistoryUnsupported", err)
		}
		if n, err := s.HistoryEventCount(ctx); err != nil || n != 0 {
			t.Fatalf("rows=%d (err %v), want 0", n, err)
		}
		if err := s.InsertHistoryBatch(ctx, []PlaybackHistoryRow{row.PlaybackHistoryRow}); err != nil {
			t.Fatalf("legacy insert failed: %v", err)
		}
		if list, err := s.ListHistory(ctx, "", 10, 0); err != nil || len(list) != 1 {
			t.Fatalf("legacy ListHistory = %d (err %v), want 1", len(list), err)
		}
	})

	if !fsutil.SyncsParentDir {
		t.Run("platform_without_dir_barrier_refuses", func(t *testing.T) {
			s := openTempStore(t)
			row := sampleIdentifiedRow("4bf2a3b4-c5d6-4e7f-a608-a2b3c4d5e6f7", "A/1.flac", 1765800000000000001, 12.5)
			if _, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{row}); !errors.Is(err, ErrDurableHistoryUnsupported) {
				t.Fatalf("native refusal = %v, want ErrDurableHistoryUnsupported", err)
			}
		})
		t.Skip("durable-success isolation tests require fsutil.SyncsParentDir")
	}

	t.Run("pool_isolation_under_concurrent_ordinary_traffic", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "sub #1?%20dir", "bridge#1.db")
		s, err := OpenStore(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		s.db.SetMaxOpenConns(4)
		s.db.SetMaxIdleConns(4)

		// Cycle the pool with concurrent ordinary reads/writes alongside identified batches.
		var wg sync.WaitGroup
		errCh := make(chan error, 8)
		for g := range 4 {
			wg.Add(1)
			go func(worker int) {
				defer wg.Done()
				for i := range 20 {
					if err := s.InsertHistoryBatch(ctx, []PlaybackHistoryRow{{
						DeviceToken:  "deadbeef",
						Path:         fmt.Sprintf("Ord/%d/%d.flac", worker, i),
						StartedAt:    int64(1765800000000000000) + int64(worker*100+i),
						DurationUsed: 10.0,
					}}); err != nil {
						errCh <- err
						return
					}
					if _, err := s.ListHistory(ctx, "", 5, 0); err != nil {
						errCh <- err
						return
					}
				}
			}(g)
		}
		for i := range 8 {
			row := sampleIdentifiedRow(fmt.Sprintf("4bf2a3b4-c5d6-4e7f-a608-%012d", i+1), fmt.Sprintf("Id/%d.flac", i), int64(1765800000001000000)+int64(i), 25.5)
			if res, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{row}); err != nil || len(res) != 1 || res[0].Outcome != IdentifiedOutcomeOrdinaryOnly {
				t.Fatalf("identified batch %d = %+v, %v", i, res, err)
			}
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Fatalf("concurrent ordinary work failed: %v", err)
		}

		// Hold every pool slot open at once and confirm every connection reads NORMAL=1 and checkpoint_fullfsync=1.
		conns := make([]*sql.Conn, 4)
		for i := range conns {
			c, err := s.db.Conn(ctx)
			if err != nil {
				t.Fatalf("checkout slot %d: %v", i, err)
			}
			conns[i] = c
			defer c.Close()
			var syncVal, cpFF int
			if err := c.QueryRowContext(ctx, `PRAGMA synchronous`).Scan(&syncVal); err != nil || syncVal != 1 {
				t.Errorf("pool slot %d synchronous=%d (err %v), want NORMAL=1", i, syncVal, err)
			}
			if err := c.QueryRowContext(ctx, `PRAGMA checkpoint_fullfsync`).Scan(&cpFF); err != nil || cpFF != 1 {
				t.Errorf("pool slot %d checkpoint_fullfsync=%d (err %v), want 1", i, cpFF, err)
			}
		}
	})

	t.Run("s_mu_held_for_tx_not_dir_sync", func(t *testing.T) {
		s := openTempStore(t)
		// Hold s.mu: identified write must wait before entering its transaction.
		s.mu.Lock()
		muDone := make(chan error, 1)
		r1 := sampleIdentifiedRow("6db4c5d6-e7f8-4091-882a-c4d5e6f70819", "A/mu1.flac", 1765800000000000003, 12)
		go func() { _, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r1}); muDone <- err }()
		select {
		case err := <-muDone:
			s.mu.Unlock()
			t.Fatalf("InsertIdentifiedHistoryBatch bypassed s.mu (err=%v)", err)
		case <-time.After(40 * time.Millisecond):
		}
		s.mu.Unlock()
		if err := <-muDone; err != nil {
			t.Fatalf("InsertIdentifiedHistoryBatch after s.mu unlock: %v", err)
		}

		// Park inside directory sync: an ordinary writer must acquire s.mu and complete immediately.
		inSync, releaseSync := make(chan struct{}), make(chan struct{})
		s.identifiedHooks = &identifiedHistoryHooks{
			syncParentDir: func(p string) error {
				close(inSync)
				<-releaseSync
				return fsutil.SyncParentDir(p)
			},
		}
		idDone := make(chan error, 1)
		r2 := sampleIdentifiedRow("7ec5d6e7-f809-41a2-993b-d5e6f708192a", "A/mu2.flac", 1765800000000000004, 15)
		go func() { _, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r2}); idDone <- err }()
		<-inSync
		ordDone := make(chan error, 1)
		go func() {
			ordDone <- s.InsertHistoryBatch(ctx, []PlaybackHistoryRow{{DeviceToken: "deadbeef", Path: "Ord/during_sync.flac", StartedAt: 100, DurationUsed: 1}})
		}()
		select {
		case err := <-ordDone:
			if err != nil {
				close(releaseSync)
				t.Fatalf("ordinary insert during dir sync failed: %v", err)
			}
		case <-time.After(5 * time.Second):
			close(releaseSync)
			t.Fatal("ordinary writer blocked on s.mu while identified writer was in directory sync")
		}
		close(releaseSync)
		if err := <-idDone; err != nil {
			t.Fatalf("identified writer after sync release: %v", err)
		}
	})

	t.Run("landed_begin_then_cancel", func(t *testing.T) {
		for _, failRB := range []bool{false, true} {
			t.Run(fmt.Sprintf("failRollback=%v", failRB), func(t *testing.T) {
				dbPath := filepath.Join(t.TempDir(), "bridge.db")
				s, err := OpenStore(dbPath)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = s.Close() })
				h := &identifiedHistoryHooks{
					onBoundary: func(name string) error {
						if name == historyBoundaryAfterBegin {
							return context.Canceled
						}
						return nil
					},
				}
				if failRB {
					h.onEnd = func(stmt string) error {
						if stmt == "ROLLBACK" {
							return errors.New("rollback blocked")
						}
						return nil
					}
				}
				s.identifiedHooks = h
				row := sampleIdentifiedRow("4bf2a3b4-c5d6-4e7f-a608-a2b3c4d5e6f7", "A/1.flac", 1765800000000000001, 5)
				if _, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{row}); !errors.Is(err, context.Canceled) {
					t.Fatalf("after landed BEGIN cancel = %v, want context.Canceled", err)
				}
				other, err := sql.Open("sqlite", dsn.File(dbPath, "mode=rw&_pragma=busy_timeout(200)"))
				if err != nil {
					t.Fatal(err)
				}
				defer other.Close()
				if _, err := other.ExecContext(ctx, `UPDATE history_sync_state SET counter = counter + 1 WHERE id = 1`); err != nil {
					t.Fatalf("other opener blocked after cancelled BEGIN: %v", err)
				}
				s.identifiedHooks = nil
				if res, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{row}); err != nil || len(res) != 1 {
					t.Fatalf("next write after cancelled BEGIN = %+v, %v", res, err)
				}
			})
		}
	})
}

// TestHistoryWriterLifetime pins Close during and before identified writes:
// no deadlock or leaked connection, lifetime lock held until the pinned
// connection closes, and resend resolves an interrupted write cleanly.
func TestHistoryWriterLifetime(t *testing.T) {
	ctx := context.Background()
	if !fsutil.SyncsParentDir {
		t.Skip("durable-success lifetime tests require fsutil.SyncsParentDir")
	}

	t.Run("after_close_returns_conn_done", func(t *testing.T) {
		s := openTempStore(t)
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		row := sampleIdentifiedRow("4bf2a3b4-c5d6-4e7f-a608-a2b3c4d5e6f7", "A/1.flac", 1765800000000000001, 5)
		if _, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{row}); !errors.Is(err, sql.ErrConnDone) {
			t.Fatalf("after Close: err=%v, want sql.ErrConnDone", err)
		}
	})

	runParked := func(t *testing.T, wantErr bool, hook func(parked, release chan struct{}) *identifiedHistoryHooks) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "bridge.db")
		s, err := OpenStore(path)
		if err != nil {
			t.Fatal(err)
		}
		parked, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		unlock := func() { once.Do(func() { close(release) }) }
		t.Cleanup(unlock)
		s.identifiedHooks = hook(parked, release)
		done := make(chan error, 1)
		row := sampleIdentifiedRow("4bf2a3b4-c5d6-4e7f-a608-a2b3c4d5e6f7", "A/1.flac", 1765800000000000001, 5)
		go func() { _, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{row}); done <- err }()
		select {
		case <-parked:
		case <-time.After(10 * time.Second):
			t.Fatal("identified call did not park")
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		if got := otherProcessTries(t, path); !strings.HasPrefix(got, "refused") {
			t.Fatalf("restore during parked call = %q, want refused", got)
		}
		unlock()
		select {
		case err := <-done:
			if (err != nil) != wantErr {
				t.Fatalf("parked call err=%v, wantErr=%v", err, wantErr)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("parked call never finished")
		}
		if st := s.db.Stats(); st.OpenConnections != 0 {
			t.Fatalf("leaked connection after close: open=%d", st.OpenConnections)
		}
		waitForOtherProcessToHold(t, path)

		// Reopen and verify an identical resend resolves cleanly to ordinary_only with 1 row.
		s2, err := OpenStore(path)
		if err != nil {
			t.Fatal(err)
		}
		defer s2.Close()
		res, err := s2.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{row})
		if err != nil || len(res) != 1 || res[0].Outcome != IdentifiedOutcomeOrdinaryOnly || res[0].Reason != IdentifiedReasonNotShared {
			t.Fatalf("resend after close = %+v, %v", res, err)
		}
		if n, err := s2.HistoryEventCount(ctx); err != nil || n != 1 {
			t.Fatalf("rows after resend = %d (err %v), want 1", n, err)
		}
	}

	t.Run("park_after_pragma_across_close", func(t *testing.T) {
		runParked(t, false, func(parked, release chan struct{}) *identifiedHistoryHooks {
			return &identifiedHistoryHooks{onBoundary: func(name string) error {
				if name == historyBoundaryAfterPragma {
					close(parked)
					<-release
				}
				return nil
			}}
		})
	})
	for _, failCommit := range []bool{false, true} {
		t.Run(fmt.Sprintf("park_tx_across_close_fail=%v", failCommit), func(t *testing.T) {
			runParked(t, failCommit, func(parked, release chan struct{}) *identifiedHistoryHooks {
				return &identifiedHistoryHooks{onEnd: func(stmt string) error {
					if stmt == "COMMIT" {
						close(parked)
						<-release
						if failCommit {
							return errors.New("forced commit failure")
						}
					}
					if failCommit && stmt == "ROLLBACK" {
						return driver.ErrBadConn
					}
					return nil
				}}
			})
		})
	}
}
