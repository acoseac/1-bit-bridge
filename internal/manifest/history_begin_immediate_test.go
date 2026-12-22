package manifest

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
)

// TestBeginImmediateFailureConnectionHandling pins the ordinary connection
// pool's cleanup boundary across beginImmediateOn (store.go):
//   - when BEGIN IMMEDIATE itself fails (real write-lock contention under a
//     shortened connection-local busy_timeout, or pre-BEGIN cancellation on an
//     already-acquired *sql.Conn), beginImmediateOn returns the original error
//     and unwinds through immediateTx.Rollback; because no transaction is
//     active, SQLite rejects ROLLBACK and discardConn drops the physical
//     connection via driver.ErrBadConn without leaking a checkout;
//   - when BEGIN IMMEDIATE lands and cancellation arrives in afterBegin,
//     immediateTx.Rollback rolls back cleanly on context.Background() and
//     returns the same physical connection to the pool for reuse.
//
// In every branch, subsequent ordinary transactions and InsertHistoryBatch
// succeed cleanly.
func TestBeginImmediateFailureConnectionHandling(t *testing.T) {
	ctx := context.Background()

	markConn := func(t *testing.T, conn *sql.Conn) {
		t.Helper()
		if _, err := conn.ExecContext(ctx, `CREATE TEMP TABLE _r6_conn_marker (id INTEGER)`); err != nil {
			t.Fatalf("create conn marker: %v", err)
		}
		var n int
		if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_temp_master WHERE type='table' AND name='_r6_conn_marker'`).Scan(&n); err != nil || n != 1 {
			t.Fatalf("verify conn marker = %d (err %v), want 1", n, err)
		}
	}

	hasConnMarker := func(t *testing.T, db *sql.DB) bool {
		t.Helper()
		c, err := db.Conn(ctx)
		if err != nil {
			t.Fatalf("checkout for marker check: %v", err)
		}
		defer c.Close()
		var n int
		if err := c.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_temp_master WHERE type='table' AND name='_r6_conn_marker'`).Scan(&n); err != nil {
			t.Fatalf("query conn marker: %v", err)
		}
		return n > 0
	}

	verifyOrdinaryInsert := func(t *testing.T, s *Store, path string) {
		t.Helper()
		if err := s.InsertHistoryBatch(ctx, []PlaybackHistoryRow{{
			DeviceToken:  "deadbeef",
			Path:         path,
			StartedAt:    1765800000123456001,
			DurationUsed: 15.5,
			Codec:        "FLAC",
		}}); err != nil {
			t.Fatalf("InsertHistoryBatch(%s): %v", path, err)
		}
		list, err := s.ListHistory(ctx, "", 10, 0)
		if err != nil || len(list) != 1 || list[0].Path != path {
			t.Fatalf("ListHistory after %s = %+v (err %v)", path, list, err)
		}
	}

	t.Run("begin_contention_discards_physical_connection", func(t *testing.T) {
		s := openTempStore(t)
		s.db.SetMaxOpenConns(2)
		s.db.SetMaxIdleConns(2)

		// Hold SQLite's write lock on blocker so target's BEGIN IMMEDIATE
		// fails with SQLITE_BUSY under a shortened connection-local timeout.
		blocker, err := s.db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := blocker.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
			_ = blocker.Close()
			t.Fatal(err)
		}
		blockerClosed := false
		t.Cleanup(func() {
			if !blockerClosed {
				_, _ = blocker.ExecContext(context.Background(), `ROLLBACK`)
				_ = blocker.Close()
			}
		})

		target, err := s.db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		markConn(t, target)
		if _, err := target.ExecContext(ctx, `PRAGMA busy_timeout = 10`); err != nil {
			_ = target.Close()
			t.Fatalf("set local busy_timeout: %v", err)
		}

		var endCalls []string
		afterBeginCalled := false
		tx, err := beginImmediateOn(ctx, target, func(stmt string) error {
			endCalls = append(endCalls, stmt)
			return nil
		}, func() error {
			afterBeginCalled = true
			return nil
		})

		// Release and discard blocker so only target's pool fate remains observable.
		if _, rerr := blocker.ExecContext(ctx, `ROLLBACK`); rerr != nil {
			t.Fatalf("blocker rollback: %v", rerr)
		}
		_ = blocker.Raw(func(any) error { return driver.ErrBadConn })
		_ = blocker.Close()
		blockerClosed = true

		if tx != nil || err == nil {
			t.Fatalf("contended beginImmediateOn = (%v, %v), want (nil, busy error)", tx, err)
		}
		lower := strings.ToLower(err.Error())
		if !strings.Contains(lower, "locked") && !strings.Contains(lower, "busy") {
			t.Errorf("contended error = %q, want SQLite busy/locked error", err.Error())
		}
		if afterBeginCalled {
			t.Error("afterBegin ran despite failed BEGIN IMMEDIATE")
		}
		if len(endCalls) != 1 || endCalls[0] != "ROLLBACK" {
			t.Errorf("onEnd calls = %v, want [ROLLBACK]", endCalls)
		}
		st := s.db.Stats()
		if st.OpenConnections != 0 || st.InUse != 0 || st.Idle != 0 {
			t.Errorf("pool stats after failed-BEGIN discard = open:%d inUse:%d idle:%d, want 0/0/0", st.OpenConnections, st.InUse, st.Idle)
		}
		if hasConnMarker(t, s.db) {
			t.Error("failed BEGIN IMMEDIATE reused the original physical connection instead of discarding it")
		}
		if err := beginOnNextConn(t, s.db); err != nil {
			t.Fatalf("next checkout not in autocommit: %v", err)
		}
		verifyOrdinaryInsert(t, s, "BeginFail/contention.flac")
	})

	t.Run("pre_begin_cancel_discards_physical_connection", func(t *testing.T) {
		s := openTempStore(t)
		s.db.SetMaxOpenConns(1)
		s.db.SetMaxIdleConns(1)

		conn, err := s.db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		markConn(t, conn)

		cctx, cancel := context.WithCancel(ctx)
		cancel()

		var endCalls []string
		afterBeginCalled := false
		tx, err := beginImmediateOn(cctx, conn, func(stmt string) error {
			endCalls = append(endCalls, stmt)
			return nil
		}, func() error {
			afterBeginCalled = true
			return nil
		})
		if tx != nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("pre-begin cancel = (%v, %v), want (nil, context.Canceled)", tx, err)
		}
		if afterBeginCalled {
			t.Error("afterBegin ran despite pre-cancelled context")
		}
		if len(endCalls) != 1 || endCalls[0] != "ROLLBACK" {
			t.Errorf("onEnd calls = %v, want [ROLLBACK]", endCalls)
		}
		st := s.db.Stats()
		if st.OpenConnections != 0 || st.InUse != 0 || st.Idle != 0 {
			t.Errorf("pool stats after pre-begin cancel discard = open:%d inUse:%d idle:%d, want 0/0/0", st.OpenConnections, st.InUse, st.Idle)
		}
		if hasConnMarker(t, s.db) {
			t.Error("pre-begin cancel reused the original physical connection instead of discarding it")
		}
		if err := beginOnNextConn(t, s.db); err != nil {
			t.Fatalf("next checkout not in autocommit: %v", err)
		}
		verifyOrdinaryInsert(t, s, "BeginFail/pre_cancel.flac")
	})

	t.Run("landed_begin_cancel_rolls_back_and_reuses_connection", func(t *testing.T) {
		s := openTempStore(t)
		s.db.SetMaxOpenConns(1)
		s.db.SetMaxIdleConns(1)

		conn, err := s.db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		markConn(t, conn)

		cctx, cancel := context.WithCancel(ctx)
		var endCalls []string
		afterBeginCalled := false
		tx, err := beginImmediateOn(cctx, conn, func(stmt string) error {
			endCalls = append(endCalls, stmt)
			return nil
		}, func() error {
			afterBeginCalled = true
			cancel()
			return cctx.Err()
		})
		if tx != nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("landed-begin cancel = (%v, %v), want (nil, context.Canceled)", tx, err)
		}
		if !afterBeginCalled {
			t.Fatal("afterBegin did not run; BEGIN IMMEDIATE did not land")
		}
		if len(endCalls) != 1 || endCalls[0] != "ROLLBACK" {
			t.Errorf("onEnd calls = %v, want [ROLLBACK]", endCalls)
		}
		st := s.db.Stats()
		if st.OpenConnections != 1 || st.InUse != 0 || st.Idle != 1 {
			t.Errorf("pool stats after landed-begin rollback = open:%d inUse:%d idle:%d, want 1/0/1", st.OpenConnections, st.InUse, st.Idle)
		}
		if !hasConnMarker(t, s.db) {
			t.Error("landed-begin rollback discarded the physical connection instead of reusing it")
		}
		if err := beginOnNextConn(t, s.db); err != nil {
			t.Fatalf("reused checkout not in autocommit: %v", err)
		}
		verifyOrdinaryInsert(t, s, "BeginFail/landed_reuse.flac")
		if !hasConnMarker(t, s.db) {
			t.Error("subsequent InsertHistoryBatch replaced the reused physical connection")
		}
	})
}
