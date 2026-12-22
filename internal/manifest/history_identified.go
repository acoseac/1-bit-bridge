package manifest

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"os"
	"runtime"
	"strings"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// ErrDurableHistoryUnsupported reports a platform without a checked directory barrier.
var ErrDurableHistoryUnsupported = errors.New("durable history writer is unsupported on this platform")

// ErrDurableHistoryNoLocks reports a store opened without kernel locks.
var ErrDurableHistoryNoLocks = errors.New("durable history writer refused: store filesystem keeps no locks")

// Identified history admission outcomes and reasons (PROTOCOL.md, B1041).
const (
	IdentifiedOutcomeOrdinaryOnly = "ordinary_only"
	IdentifiedOutcomeIDConflict   = "id_conflict"
	IdentifiedReasonNotShared     = "not_shared"
)

const (
	historyBoundaryAfterPragma  = "after_pragma"
	historyBoundaryAfterBegin   = "after_begin"
	historyBoundaryAfterRows    = "after_rows"
	historyBoundaryAfterCommit  = "after_commit"
	historyBoundaryAfterDirSync = "after_dir_sync"
	historyBoundaryAfterRestore = "after_restore"
)

// IdentifiedHistoryRow is one validated, normalized identified event (no json tags).
type IdentifiedHistoryRow struct {
	SourceIncarnation, HistoryEventID, ProducerBinding string
	PlaybackHistoryRow
}

// IdentifiedHistoryResult is one per-event admission verdict in batch order.
type IdentifiedHistoryResult struct{ Outcome, Reason string }

type identifiedHistoryHooks struct {
	hasDirBarrier      func() bool
	useFullFSync       func() bool
	onBoundary         func(name string) error
	readJournalMode    func(context.Context, *sql.Conn) (string, error)
	readSynchronous    func(context.Context, *sql.Conn, bool) (int, error)
	readFullFSync      func(context.Context, *sql.Conn, bool) (int, error)
	onEnd              func(stmt string) error
	afterRealCommitErr func() error
	statWAL            func(string) (os.FileInfo, error)
	syncParentDir      func(string) error
	restoreSafety      func(context.Context, *sql.Conn, bool) error
}

// NormalizeHistoryPath trims, normalizes backslashes, strips one leading slash, preserving case.
func NormalizeHistoryPath(raw string) string {
	return strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/"), "/")
}

func (s *Store) idHooks() identifiedHistoryHooks {
	if s.identifiedHooks != nil {
		return *s.identifiedHooks
	}
	return identifiedHistoryHooks{}
}

func (s *Store) checkIdentifiedReady(ctx context.Context, h identifiedHistoryHooks) error {
	hasBarrier := fsutil.SyncsParentDir
	if h.hasDirBarrier != nil {
		hasBarrier = h.hasDirBarrier()
	}
	if !hasBarrier {
		return ErrDurableHistoryUnsupported
	}
	if s.holdNoLocks {
		return ErrDurableHistoryNoLocks
	}
	return ctx.Err()
}

func readPragmaInt(ctx context.Context, conn *sql.Conn, query string, restoring bool, fn func(context.Context, *sql.Conn, bool) (int, error)) (int, error) {
	if fn != nil {
		return fn(ctx, conn, restoring)
	}
	var v int
	return v, conn.QueryRowContext(ctx, query).Scan(&v)
}

func raiseIdentifiedSafety(ctx context.Context, conn *sql.Conn, fullFSync bool, h identifiedHistoryHooks) error {
	if _, err := conn.ExecContext(ctx, `PRAGMA synchronous = FULL`); err != nil {
		return sanitizeIdentifiedErr("durable history safety raise failed", err)
	}
	if fullFSync {
		if _, err := conn.ExecContext(ctx, `PRAGMA fullfsync = ON`); err != nil {
			return sanitizeIdentifiedErr("durable history safety raise failed", err)
		}
	}
	var mode string
	var err error
	if h.readJournalMode != nil {
		mode, err = h.readJournalMode(ctx, conn)
	} else {
		err = conn.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&mode)
	}
	if err != nil {
		return sanitizeIdentifiedErr("durable history journal_mode readback failed", err)
	}
	if !strings.EqualFold(mode, "wal") {
		return fmt.Errorf("durable history journal_mode=%q, want wal", mode)
	}
	if syncMode, err := readPragmaInt(ctx, conn, `PRAGMA synchronous`, false, h.readSynchronous); err != nil {
		return sanitizeIdentifiedErr("durable history synchronous readback failed", err)
	} else if syncMode != 2 {
		return fmt.Errorf("durable history synchronous=%d, want 2", syncMode)
	}
	if fullFSync {
		if ff, err := readPragmaInt(ctx, conn, `PRAGMA fullfsync`, false, h.readFullFSync); err != nil {
			return sanitizeIdentifiedErr("durable history fullfsync readback failed", err)
		} else if ff != 1 {
			return fmt.Errorf("durable history fullfsync=%d, want 1", ff)
		}
	}
	return nil
}

func restoreIdentifiedSafety(ctx context.Context, conn *sql.Conn, fullFSync bool, h identifiedHistoryHooks) error {
	var err error
	if h.restoreSafety != nil {
		err = h.restoreSafety(ctx, conn, fullFSync)
	} else if _, err = conn.ExecContext(ctx, `PRAGMA synchronous = NORMAL`); err == nil && fullFSync {
		_, err = conn.ExecContext(ctx, `PRAGMA fullfsync = OFF`)
	}
	if err != nil {
		return sanitizeIdentifiedErr("durable history restore failed", err)
	}
	if syncMode, err := readPragmaInt(ctx, conn, `PRAGMA synchronous`, true, h.readSynchronous); err != nil || syncMode != 1 {
		return fmt.Errorf("durable history restore synchronous=%d, want 1", syncMode)
	}
	if fullFSync {
		if ff, err := readPragmaInt(ctx, conn, `PRAGMA fullfsync`, true, h.readFullFSync); err != nil || ff != 0 {
			return fmt.Errorf("durable history restore fullfsync=%d, want 0", ff)
		}
	}
	return nil
}

func identifiedHistoryDigest(r IdentifiedHistoryRow) string {
	h := sha256.New()
	_, _ = h.Write([]byte("b1041-history-v1\x00"))
	var b [8]byte
	put := func(v uint64) { binary.BigEndian.PutUint64(b[:], v); _, _ = h.Write(b[:]) }
	for _, s := range []string{r.SourceIncarnation, r.HistoryEventID, r.ProducerBinding, r.DeviceToken, r.Path, r.Codec, r.VariantID, r.IfaceType, r.DeviceName} {
		put(uint64(len(s)))
		_, _ = h.Write([]byte(s))
	}
	put(uint64(r.StartedAt))
	put(math.Float64bits(r.DurationUsed))
	put(uint64(int64(r.OutputRate)))
	if r.IsDoP {
		put(1)
	} else {
		put(0)
	}
	return "v1:" + hex.EncodeToString(h.Sum(nil))
}

func (s *Store) runIdentifiedTx(ctx context.Context, conn *sql.Conn, events []IdentifiedHistoryRow, h identifiedHistoryHooks) (results []IdentifiedHistoryResult, committed bool, conflicts int, discarded bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, txDiscarded, err := beginImmediatePinned(ctx, conn, h.onEnd, func() error {
		if h.onBoundary != nil {
			if err := h.onBoundary(historyBoundaryAfterBegin); err != nil {
				return err
			}
		}
		return ctx.Err()
	})
	if err != nil {
		return nil, false, 0, txDiscarded, sanitizeIdentifiedErr("durable history transaction start failed", err)
	}
	defer func() {
		_ = tx.Rollback()
		discarded = discarded || tx.discarded
	}()
	now, results := s.now().UnixNano(), make([]IdentifiedHistoryResult, len(events))
	var inserted, retries int
	for i, e := range events {
		digest := identifiedHistoryDigest(e)
		var exDigest, exOutcome, exReason string
		err := tx.QueryRowContext(ctx, `SELECT payload_digest, outcome, reason FROM playback_history_identified WHERE source_incarnation = ? AND history_event_id = ?`,
			e.SourceIncarnation, e.HistoryEventID).Scan(&exDigest, &exOutcome, &exReason)
		switch {
		case err == nil && exDigest == digest:
			results[i], retries = IdentifiedHistoryResult{Outcome: exOutcome, Reason: exReason}, retries+1
		case err == nil:
			results[i], conflicts = IdentifiedHistoryResult{Outcome: IdentifiedOutcomeIDConflict}, conflicts+1
		case errors.Is(err, sql.ErrNoRows):
			dop := 0
			if e.IsDoP {
				dop = 1
			}
			res, err := tx.ExecContext(ctx, insertPlaybackHistorySQL, e.DeviceToken, e.Path, e.StartedAt, e.DurationUsed,
				nullable(e.Codec), nullable(e.VariantID), nullable(e.IfaceType), nullable(e.DeviceName), e.OutputRate, dop, now)
			if err != nil {
				return nil, false, 0, false, sanitizeIdentifiedErr("durable history insert failed", err)
			}
			histID, err := res.LastInsertId()
			if err != nil || histID <= 0 {
				return nil, false, 0, false, errors.New("durable history row id lookup failed")
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO playback_history_identified (source_incarnation, history_event_id, history_id, payload_digest, outcome, reason) VALUES (?, ?, ?, ?, ?, ?)`,
				e.SourceIncarnation, e.HistoryEventID, histID, digest, IdentifiedOutcomeOrdinaryOnly, IdentifiedReasonNotShared); err != nil {
				return nil, false, 0, false, sanitizeIdentifiedErr("durable history evidence insert failed", err)
			}
			results[i], inserted = IdentifiedHistoryResult{Outcome: IdentifiedOutcomeOrdinaryOnly, Reason: IdentifiedReasonNotShared}, inserted+1
		default:
			return nil, false, 0, false, sanitizeIdentifiedErr("durable history lookup failed", err)
		}
	}
	if inserted == 0 && retries == 0 {
		return results, false, conflicts, false, nil
	}
	if inserted == 0 {
		if res, err := tx.ExecContext(ctx, `UPDATE history_sync_state SET counter = counter + 1 WHERE id = 1`); err != nil {
			return nil, false, 0, false, sanitizeIdentifiedErr("durable history barrier update failed", err)
		} else if n, err := res.RowsAffected(); err != nil || n != 1 {
			return nil, false, 0, false, errors.New("durable history barrier row missing")
		}
	}
	if h.onBoundary != nil {
		if err := h.onBoundary(historyBoundaryAfterRows); err != nil {
			return nil, false, 0, false, sanitizeIdentifiedErr("durable history write interrupted", err)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, false, 0, false, err
	}
	if err := tx.Commit(); err != nil {
		return nil, false, 0, false, sanitizeIdentifiedErr("durable history commit failed", err)
	}
	return results, true, conflicts, false, nil
}

// InsertIdentifiedHistoryBatch atomically inserts identified events and retry
// evidence on one pinned connection from the ordinary pool, raising safety to
// FULL (plus fullfsync on darwin), checking the WAL file and syncing the parent
// directory before answering, and restoring NORMAL or discarding the connection.
func (s *Store) InsertIdentifiedHistoryBatch(ctx context.Context, events []IdentifiedHistoryRow) ([]IdentifiedHistoryResult, error) {
	h := s.idHooks()
	if err := s.checkIdentifiedReady(ctx, h); err != nil {
		return nil, err
	}
	for _, e := range events {
		if e.SourceIncarnation == "" || e.HistoryEventID == "" || e.ProducerBinding == "" || e.DeviceToken == "" ||
			e.Path == "" || e.StartedAt <= 0 || math.IsNaN(e.DurationUsed) || math.IsInf(e.DurationUsed, 0) || e.DurationUsed <= 0 {
			return nil, errors.New("manifest: InsertIdentifiedHistoryBatch received an unvalidated event")
		}
	}
	if len(events) == 0 {
		return nil, nil
	}
	s.identifiedMu.Lock()
	defer s.identifiedMu.Unlock()

	conn, err := s.db.Conn(ctx)
	if err != nil {
		return nil, sanitizeIdentifiedErr("durable history connect failed", err)
	}
	fullFSync := runtime.GOOS == "darwin"
	if h.useFullFSync != nil {
		fullFSync = h.useFullFSync()
	}
	connReleased := false
	discardConn := func() {
		if !connReleased {
			connReleased = true
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			_ = conn.Close()
		}
	}
	restoreAndRelease := func() error {
		if connReleased {
			return nil
		}
		if rerr := restoreIdentifiedSafety(context.WithoutCancel(ctx), conn, fullFSync, h); rerr != nil {
			discardConn()
			return rerr
		}
		connReleased = true
		if cerr := conn.Close(); cerr != nil {
			return sanitizeIdentifiedErr("durable history release failed", cerr)
		}
		return nil
	}
	defer func() { _ = restoreAndRelease() }()

	boundary := func(name, cls string) error {
		if h.onBoundary != nil {
			if err := h.onBoundary(name); err != nil {
				return sanitizeIdentifiedErr(cls, err)
			}
		}
		return ctx.Err()
	}
	if err := raiseIdentifiedSafety(ctx, conn, fullFSync, h); err != nil {
		discardConn()
		return nil, err
	}
	if err := boundary(historyBoundaryAfterPragma, "durable history post-pragma interrupted"); err != nil {
		return nil, err
	}
	results, committed, conflicts, txDiscarded, err := s.runIdentifiedTx(ctx, conn, events, h)
	if txDiscarded {
		connReleased = true
	}
	if err != nil {
		return nil, err
	}
	if committed {
		if h.afterRealCommitErr != nil {
			if err := h.afterRealCommitErr(); err != nil {
				return nil, sanitizeIdentifiedErr("durable history commit failed", err)
			}
		}
		if err := boundary(historyBoundaryAfterCommit, "durable history post-commit interrupted"); err != nil {
			return nil, err
		}
		statFn, syncFn := os.Lstat, fsutil.SyncParentDir
		if h.statWAL != nil {
			statFn = h.statWAL
		}
		if h.syncParentDir != nil {
			syncFn = h.syncParentDir
		}
		if walInfo, err := statFn(s.path + "-wal"); err != nil || walInfo == nil || !walInfo.Mode().IsRegular() {
			return nil, errors.New("durable history recovery file missing")
		}
		if syncFn(s.path) != nil {
			return nil, errors.New("durable history parent directory sync failed")
		}
		if err := boundary(historyBoundaryAfterDirSync, "durable history post-sync interrupted"); err != nil {
			return nil, err
		}
	}
	if err := restoreAndRelease(); err != nil {
		return nil, err
	}
	if err := boundary(historyBoundaryAfterRestore, "durable history post-restore interrupted"); err != nil {
		return nil, err
	}
	if conflicts > 0 {
		logger.Warn("identified history batch dropped conflicting event ids", "conflicts", conflicts)
	}
	return results, nil
}

func sanitizeIdentifiedErr(class string, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, sql.ErrConnDone) ||
		errors.Is(err, ErrDurableHistoryUnsupported) || errors.Is(err, ErrDurableHistoryNoLocks) ||
		strings.HasPrefix(err.Error(), "durable history ") {
		return err
	}
	if strings.Contains(err.Error(), "database is closed") {
		return sql.ErrConnDone
	}
	return errors.New(class)
}
