package manifest

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/dsn"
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

// TestHistoryWriterIsolation pins dedicated pool isolation, lazy open, URI
// escaping, symlink refusal, per-connection WAL+FULL+autocheckpoint=0 checks,
// connection replacement, s.mu serialization, concurrent NORMAL openers,
// landed-BEGIN cancellation cleanup, and the unsupported-platform sentinel.
func TestHistoryWriterIsolation(t *testing.T) {
	ctx := context.Background()

	t.Run("unsupported_platform_refusal", func(t *testing.T) {
		s := openTempStore(t)
		s.durable.hooks = &durableHistoryHooks{platformSupported: func() bool { return false }}
		row := sampleIdentifiedRow("4bf2a3b4-c5d6-4e7f-a608-a2b3c4d5e6f7", "A/1.flac", 1765800000000000001, 12.5)
		if _, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{row}); !errors.Is(err, ErrDurableHistoryUnsupported) {
			t.Fatalf("unsupported insert = %v, want ErrDurableHistoryUnsupported", err)
		}
		if err := s.CheckpointDurableHistory(ctx); !errors.Is(err, ErrDurableHistoryUnsupported) {
			t.Fatalf("unsupported checkpoint = %v, want ErrDurableHistoryUnsupported", err)
		}
		if s.durable.db != nil {
			t.Fatal("unsupported platform opened durableDB")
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

	if runtime.GOOS != "linux" {
		t.Run("non_linux_native_refusal", func(t *testing.T) {
			s := openTempStore(t)
			row := sampleIdentifiedRow("4bf2a3b4-c5d6-4e7f-a608-a2b3c4d5e6f7", "A/1.flac", 1765800000000000001, 12.5)
			if _, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{row}); !errors.Is(err, ErrDurableHistoryUnsupported) {
				t.Fatalf("native non-Linux = %v, want ErrDurableHistoryUnsupported", err)
			}
		})
		t.Skip("durable-success isolation tests run on Linux only")
	}

	t.Run("lazy_open_and_pragmas_and_isolation", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "sub #1?%20dir", "bridge#1.db")
		s, err := OpenStore(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		if s.durable.db != nil {
			t.Fatal("OpenStore eagerly opened durableDB")
		}
		if err := s.InsertHistoryBatch(ctx, []PlaybackHistoryRow{{DeviceToken: "deadbeef", Path: "L/1.flac", StartedAt: 100, DurationUsed: 1}}); err != nil || s.durable.db != nil {
			t.Fatalf("ordinary insert err=%v durableDB=%v", err, s.durable.db)
		}
		s2, err := OpenStore(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s2.Close() })

		var writerSync, writerAutoCP, writerFK int
		var writerMode, firstPtr, secondPtr string
		s.durable.hooks = &durableHistoryHooks{onConn: func(c *sql.Conn) {
			_ = c.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&writerMode)
			_ = c.QueryRowContext(ctx, `PRAGMA synchronous`).Scan(&writerSync)
			_ = c.QueryRowContext(ctx, `PRAGMA wal_autocheckpoint`).Scan(&writerAutoCP)
			_ = c.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&writerFK)
			_ = c.Raw(func(dc any) error { firstPtr = fmt.Sprintf("%p", dc); return nil })
		}}
		r1 := sampleIdentifiedRow("4bf2a3b4-c5d6-4e7f-a608-a2b3c4d5e6f7", "A/1.flac", 1765800000000000001, 31.25)
		if res, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r1}); err != nil || len(res) != 1 || res[0].Outcome != IdentifiedOutcomeOrdinaryOnly {
			t.Fatalf("InsertIdentifiedHistoryBatch = %+v, %v", res, err)
		}
		if !strings.EqualFold(writerMode, "wal") || writerSync != 2 || writerAutoCP != 0 || writerFK != 1 || s.durable.db.Stats().MaxOpenConnections != 1 {
			t.Fatalf("writer pragmas: mode=%q writer synchronous=%d autocheckpoint=%d fk=%d maxOpen=%d",
				writerMode, writerSync, writerAutoCP, writerFK, s.durable.db.Stats().MaxOpenConnections)
		}
		for name, db := range map[string]*sql.DB{"ordinary": s.db, "second_opener": s2.db} {
			var syncVal int
			if err := db.QueryRowContext(ctx, `PRAGMA synchronous`).Scan(&syncVal); err != nil || syncVal != 1 {
				t.Errorf("%s synchronous=%d (err %v), want NORMAL=1", name, syncVal, err)
			}
		}

		// Taint pinned conn to NORMAL -> refuse + discard; next call gets replaced conn at FULL=2.
		conn, err := s.durable.db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(ctx, `PRAGMA synchronous = NORMAL`); err != nil {
			t.Fatal(err)
		}
		_ = conn.Close()
		r2 := sampleIdentifiedRow("5ca3b4c5-d6e7-4f80-b719-b3c4d5e6f708", "A/2.flac", 1765800000000000002, 10)
		if _, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r2}); err == nil || !strings.Contains(err.Error(), "writer synchronous=1") {
			t.Fatalf("tainted conn error = %v, want writer synchronous=1", err)
		}
		s.durable.hooks.onConn = func(c *sql.Conn) {
			_ = c.QueryRowContext(ctx, `PRAGMA synchronous`).Scan(&writerSync)
			_ = c.QueryRowContext(ctx, `PRAGMA wal_autocheckpoint`).Scan(&writerAutoCP)
			_ = c.Raw(func(dc any) error { secondPtr = fmt.Sprintf("%p", dc); return nil })
		}
		if _, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r2}); err != nil || secondPtr == "" || secondPtr == firstPtr || writerSync != 2 || writerAutoCP != 0 {
			t.Fatalf("post-replacement err=%v ptr=%q->%q sync=%d autocp=%d", err, firstPtr, secondPtr, writerSync, writerAutoCP)
		}

		// Dedicated writer serializes behind s.mu alongside ordinary writers.
		s.mu.Lock()
		muDone := make(chan error, 1)
		r3 := sampleIdentifiedRow("6db4c5d6-e7f8-4091-882a-c4d5e6f70819", "A/3.flac", 1765800000000000003, 12)
		go func() { _, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r3}); muDone <- err }()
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
	})

	t.Run("symlink_refused_on_lazy_open", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "bridge.db")
		s, err := OpenStore(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		if err := os.Symlink("bridge.db", dbPath+"-journal"); err != nil {
			t.Fatal(err)
		}
		row := sampleIdentifiedRow("4bf2a3b4-c5d6-4e7f-a608-a2b3c4d5e6f7", "A/1.flac", 1765800000000000001, 5)
		if _, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{row}); !errors.Is(err, errStoreSymlink) {
			t.Fatalf("symlink lazy open = %v, want errStoreSymlink", err)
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
				h := &durableHistoryHooks{afterBegin: func() error { return context.Canceled }}
				if failRB {
					h.onEnd = func(stmt string) error {
						if stmt == "ROLLBACK" {
							return errors.New("rollback blocked")
						}
						return nil
					}
				}
				s.durable.hooks = h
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
				s.durable.hooks = nil
				if res, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{row}); err != nil || len(res) != 1 {
					t.Fatalf("next dedicated tx after cancelled BEGIN = %+v, %v", res, err)
				}
			})
		}
	})
}

// TestHistoryWriterLifetime pins lazy-open fencing against Close, draining of
// both pools on success and error, and cross-process restore exclusion until
// every dedicated connection closes.
func TestHistoryWriterLifetime(t *testing.T) {
	ctx := context.Background()
	if runtime.GOOS != "linux" {
		t.Skip("durable-success lifetime tests run on Linux only")
	}

	t.Run("fence_lazy_open_after_close", func(t *testing.T) {
		s := openTempStore(t)
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		row := sampleIdentifiedRow("4bf2a3b4-c5d6-4e7f-a608-a2b3c4d5e6f7", "A/1.flac", 1765800000000000001, 5)
		if _, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{row}); !errors.Is(err, sql.ErrConnDone) || s.durable.db != nil {
			t.Fatalf("after Close: err=%v durableDB=%v", err, s.durable.db)
		}
	})

	t.Run("closed_store_replaced_database_returns_conn_done", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "bridge.db")
		repPath := filepath.Join(dir, "replacement.db")
		openAndClose(t, repPath)

		s, err := OpenStore(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		r1 := sampleIdentifiedRow("4bf2a3b4-c5d6-4e7f-a608-a2b3c4d5e6f8", "A/closed1.flac", 1765800000000000010, 5)
		if res, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r1}); err != nil || len(res) != 1 {
			t.Fatalf("seed write = %+v, %v", res, err)
		}
		if s.durable.dbStat == nil || s.durable.walStat == nil {
			t.Fatalf("expected established identities before close: dbStat=%v walStat=%v", s.durable.dbStat, s.durable.walStat)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(repPath, dbPath); err != nil {
			t.Fatal(err)
		}
		r2 := sampleIdentifiedRow("5ca3b4c5-d6e7-4f80-b719-b3c4d5e6f709", "A/closed2.flac", 1765800000000000011, 6)
		if res, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r2}); !errors.Is(err, sql.ErrConnDone) || len(res) != 0 {
			t.Fatalf("insert after close + replace = %+v, %v; want empty, sql.ErrConnDone", res, err)
		}
		if s.durable.latchedErr != nil {
			t.Fatalf("closed store insert latched error: %v", s.durable.latchedErr)
		}
		if err := s.CheckpointDurableHistory(ctx); !errors.Is(err, sql.ErrConnDone) {
			t.Fatalf("checkpoint after close + replace = %v; want sql.ErrConnDone", err)
		}
		if s.durable.latchedErr != nil {
			t.Fatalf("closed store checkpoint latched error: %v", s.durable.latchedErr)
		}
	})

	runParked := func(t *testing.T, wantErr bool, hook func(parked, release chan struct{}) *durableHistoryHooks) {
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
		s.durable.hooks = hook(parked, release)
		done := make(chan error, 1)
		row := sampleIdentifiedRow("4bf2a3b4-c5d6-4e7f-a608-a2b3c4d5e6f7", "A/1.flac", 1765800000000000001, 5)
		go func() { _, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{row}); done <- err }()
		select {
		case <-parked:
		case <-time.After(10 * time.Second):
			t.Fatal("durable call did not park")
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
		waitForOtherProcessToHold(t, path)
	}

	t.Run("park_lazy_open_across_close", func(t *testing.T) {
		runParked(t, true, func(parked, release chan struct{}) *durableHistoryHooks {
			return &durableHistoryHooks{beforeOpen: func() { close(parked); <-release }}
		})
	})
	for _, failCommit := range []bool{false, true} {
		t.Run(fmt.Sprintf("park_tx_across_close_fail=%v", failCommit), func(t *testing.T) {
			runParked(t, failCommit, func(parked, release chan struct{}) *durableHistoryHooks {
				return &durableHistoryHooks{onEnd: func(stmt string) error {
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
