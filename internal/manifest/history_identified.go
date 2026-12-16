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
	"sync"

	"github.com/acoseac/1-bit-bridge/internal/dsn"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// ErrDurableHistoryUnsupported is returned before writing anything when the
// host platform lacks a proven durability barrier (only Linux is proven).
var ErrDurableHistoryUnsupported = errors.New("durable history writer is unsupported on this platform")

// Identified history admission outcomes and reasons (PROTOCOL.md, B1041).
const (
	IdentifiedOutcomeOrdinaryOnly = "ordinary_only"
	IdentifiedOutcomeIDConflict   = "id_conflict"
	IdentifiedReasonNotShared     = "not_shared"
)

// IdentifiedHistoryRow is one validated, normalized identified playback event
// handed to InsertIdentifiedHistoryBatch. No json tags (wire-type discipline).
type IdentifiedHistoryRow struct {
	SourceIncarnation, HistoryEventID, ProducerBinding string
	PlaybackHistoryRow
}

// IdentifiedHistoryResult is the per-event admission verdict returned in
// batch order by InsertIdentifiedHistoryBatch.
type IdentifiedHistoryResult struct{ Outcome, Reason string }

type durableHistoryState struct {
	mu              sync.Mutex
	db              *sql.DB
	pending         int
	closed          bool
	dbStat, walStat os.FileInfo
	hooks           *durableHistoryHooks
}

type durableHistoryHooks struct {
	platformSupported func() bool
	vfsName           string
	syncParentDir     func(path string) error
	beforeOpen        func()
	afterBegin        func() error
	onEnd             func(stmt string) error
	afterCommit       func()
	onConn            func(conn *sql.Conn)
}

// NormalizeHistoryPath trims whitespace, converts backslashes to forward
// slashes, strips one leading slash, and preserves case.
func NormalizeHistoryPath(raw string) string {
	return strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/"), "/")
}

func (s *Store) durablePlatformSupported() bool {
	if s.durable.hooks != nil && s.durable.hooks.platformSupported != nil {
		return s.durable.hooks.platformSupported()
	}
	return runtime.GOOS == "linux" && fsutil.SyncsParentDir
}

func openDurableHistoryDB(path, vfsOverride string) (*sql.DB, error) {
	if err := CheckRestoreJournal(path); err != nil {
		return nil, err
	}
	if name, ok := symlinkAtStore(path); ok {
		return nil, fmt.Errorf("%w at %s", errStoreSymlink, name)
	}
	vfsQuery := "&vfs=" + vfsOverride
	if vfsOverride == "" {
		var err error
		if vfsQuery, err = storeVFSQuery(); err != nil {
			return nil, err
		}
	}
	uri := dsn.File(path, "mode=rw&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=synchronous(FULL)&_pragma=wal_autocheckpoint(0)"+vfsQuery)
	db, err := openStoreDB(path, uri)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	return db, nil
}

func (s *Store) ensureDurableDB() (*sql.DB, error) {
	d := &s.durable
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return nil, sql.ErrConnDone
	}
	if d.db != nil {
		db := d.db
		d.mu.Unlock()
		return db, nil
	}
	d.pending++
	d.mu.Unlock()
	dropPending := func() { d.mu.Lock(); d.pending--; d.mu.Unlock() }

	var vfsOverride string
	if d.hooks != nil {
		if d.hooks.beforeOpen != nil {
			d.hooks.beforeOpen()
		}
		vfsOverride = d.hooks.vfsName
	}
	d.mu.Lock()
	closed := d.closed
	d.mu.Unlock()
	if closed {
		dropPending()
		return nil, sql.ErrConnDone
	}
	db, err := openDurableHistoryDB(s.path, vfsOverride)
	if err != nil {
		dropPending()
		return nil, err
	}
	d.mu.Lock()
	if d.closed || d.db != nil {
		existing, wasClosed := d.db, d.closed
		d.mu.Unlock()
		_ = db.Close()
		dropPending()
		if wasClosed {
			return nil, sql.ErrConnDone
		}
		return existing, nil
	}
	d.db = db
	d.pending--
	d.mu.Unlock()
	return db, nil
}

func (s *Store) checkoutDurableConn(ctx context.Context) (*sql.Conn, error) {
	db, err := s.ensureDurableDB()
	if err != nil {
		return nil, err
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	if s.durable.hooks != nil && s.durable.hooks.onConn != nil {
		s.durable.hooks.onConn(conn)
	}
	var mode string
	var syncMode, autoCP int
	var verr error
	switch {
	case conn.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&mode) != nil:
		verr = errors.New("durable history journal_mode check failed")
	case !strings.EqualFold(mode, "wal"):
		verr = fmt.Errorf("durable history writer journal_mode=%q, want wal", mode)
	case conn.QueryRowContext(ctx, `PRAGMA synchronous`).Scan(&syncMode) != nil:
		verr = errors.New("durable history synchronous check failed")
	case syncMode != 2:
		verr = fmt.Errorf("durable history writer synchronous=%d, want 2", syncMode)
	case conn.QueryRowContext(ctx, `PRAGMA wal_autocheckpoint`).Scan(&autoCP) != nil:
		verr = errors.New("durable history wal_autocheckpoint check failed")
	case autoCP != 0:
		verr = fmt.Errorf("durable history writer wal_autocheckpoint=%d, want 0", autoCP)
	}
	if verr != nil {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		_ = conn.Close()
		return nil, verr
	}
	return conn, nil
}

func (s *Store) beginDurableImmediate(ctx context.Context) (*immediateTx, error) {
	conn, err := s.checkoutDurableConn(ctx)
	if err != nil {
		return nil, err
	}
	var onEnd func(string) error
	var afterBegin func() error
	if s.durable.hooks != nil {
		onEnd, afterBegin = s.durable.hooks.onEnd, s.durable.hooks.afterBegin
	}
	return beginImmediateOn(ctx, conn, onEnd, afterBegin)
}

func (s *Store) ensureDurableParentSynced() error {
	dbInfo, err := os.Lstat(s.path)
	if err != nil {
		return errors.New("durable history database stat failed")
	}
	walInfo, walErr := os.Lstat(s.path + "-wal")
	if walErr != nil && !os.IsNotExist(walErr) {
		return errors.New("durable history recovery file stat failed")
	}
	if s.durable.dbStat != nil && os.SameFile(s.durable.dbStat, dbInfo) &&
		(walErr != nil || (s.durable.walStat != nil && os.SameFile(s.durable.walStat, walInfo))) {
		return nil
	}
	syncFn := fsutil.SyncParentDir
	if s.durable.hooks != nil && s.durable.hooks.syncParentDir != nil {
		syncFn = s.durable.hooks.syncParentDir
	}
	if syncFn(s.path) != nil {
		return errors.New("durable history parent directory sync failed")
	}
	s.durable.dbStat, s.durable.walStat = dbInfo, nil
	if walErr == nil {
		s.durable.walStat = walInfo
	}
	return nil
}

func identifiedHistoryDigest(r IdentifiedHistoryRow) string {
	h := sha256.New()
	_, _ = h.Write([]byte("b1041-history-v1\x00"))
	var b [8]byte
	putU64 := func(v uint64) { binary.BigEndian.PutUint64(b[:], v); _, _ = h.Write(b[:]) }
	for _, s := range []string{r.SourceIncarnation, r.HistoryEventID, r.ProducerBinding, r.DeviceToken, r.Path, r.Codec, r.VariantID, r.IfaceType, r.DeviceName} {
		putU64(uint64(len(s)))
		_, _ = h.Write([]byte(s))
	}
	putU64(uint64(r.StartedAt))
	putU64(math.Float64bits(r.DurationUsed))
	putU64(uint64(int64(r.OutputRate)))
	var dop byte
	if r.IsDoP {
		dop = 1
	}
	_, _ = h.Write([]byte{dop})
	return "v1:" + hex.EncodeToString(h.Sum(nil))
}

// InsertIdentifiedHistoryBatch atomically inserts new identified events and
// their retry evidence on the dedicated WAL+FULL connection with unchecked
// automatic checkpoints disabled and a checked parent-directory barrier.
func (s *Store) InsertIdentifiedHistoryBatch(ctx context.Context, events []IdentifiedHistoryRow) ([]IdentifiedHistoryResult, error) {
	if !s.durablePlatformSupported() {
		return nil, ErrDurableHistoryUnsupported
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for _, e := range events {
		if e.SourceIncarnation == "" || e.HistoryEventID == "" || e.ProducerBinding == "" ||
			e.DeviceToken == "" || e.Path == "" || e.StartedAt <= 0 ||
			math.IsNaN(e.DurationUsed) || math.IsInf(e.DurationUsed, 0) || e.DurationUsed <= 0 {
			return nil, errors.New("manifest: InsertIdentifiedHistoryBatch received an unvalidated event")
		}
	}
	if len(events) == 0 {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := os.Lstat(s.path + "-wal"); os.IsNotExist(err) {
		s.durable.walStat = nil
	}
	tx, err := s.beginDurableImmediate(ctx)
	if err != nil {
		return nil, sanitizeDurableErr("durable history transaction start failed", err)
	}
	defer func() { _ = tx.Rollback() }()

	now := s.now().UnixNano()
	results := make([]IdentifiedHistoryResult, len(events))
	var inserted, retries, conflicts int
	for i, e := range events {
		digest := identifiedHistoryDigest(e)
		var existingDigest, existingOutcome, existingReason string
		err := tx.QueryRowContext(ctx,
			`SELECT payload_digest, outcome, reason FROM playback_history_identified WHERE source_incarnation = ? AND history_event_id = ?`,
			e.SourceIncarnation, e.HistoryEventID).Scan(&existingDigest, &existingOutcome, &existingReason)
		switch {
		case err == nil:
			if existingDigest == digest {
				results[i] = IdentifiedHistoryResult{Outcome: existingOutcome, Reason: existingReason}
				retries++
			} else {
				results[i] = IdentifiedHistoryResult{Outcome: IdentifiedOutcomeIDConflict}
				conflicts++
			}
		case errors.Is(err, sql.ErrNoRows):
			dop := 0
			if e.IsDoP {
				dop = 1
			}
			res, err := tx.ExecContext(ctx, insertPlaybackHistorySQL,
				e.DeviceToken, e.Path, e.StartedAt, e.DurationUsed,
				nullable(e.Codec), nullable(e.VariantID), nullable(e.IfaceType),
				nullable(e.DeviceName), e.OutputRate, dop, now)
			if err != nil {
				return nil, sanitizeDurableErr("durable history insert failed", err)
			}
			histID, err := res.LastInsertId()
			if err != nil || histID <= 0 {
				return nil, errors.New("durable history row id lookup failed")
			}
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO playback_history_identified (source_incarnation, history_event_id, history_id, payload_digest, outcome, reason) VALUES (?, ?, ?, ?, ?, ?)`,
				e.SourceIncarnation, e.HistoryEventID, histID, digest, IdentifiedOutcomeOrdinaryOnly, IdentifiedReasonNotShared); err != nil {
				return nil, sanitizeDurableErr("durable history evidence insert failed", err)
			}
			results[i] = IdentifiedHistoryResult{Outcome: IdentifiedOutcomeOrdinaryOnly, Reason: IdentifiedReasonNotShared}
			inserted++
		default:
			return nil, sanitizeDurableErr("durable history lookup failed", err)
		}
	}
	if inserted > 0 || retries > 0 {
		if inserted == 0 {
			res, err := tx.ExecContext(ctx, `UPDATE history_sync_state SET counter = counter + 1 WHERE id = 1`)
			if err != nil {
				return nil, sanitizeDurableErr("durable history barrier update failed", err)
			}
			if n, err := res.RowsAffected(); err != nil || n != 1 {
				return nil, errors.New("durable history barrier row missing")
			}
		}
		if err := tx.Commit(); err != nil {
			return nil, sanitizeDurableErr("durable history commit failed", err)
		}
		if err := s.ensureDurableParentSynced(); err != nil {
			return nil, err
		}
		if s.durable.hooks != nil && s.durable.hooks.afterCommit != nil {
			s.durable.hooks.afterCommit()
		}
	}
	if conflicts > 0 {
		logger.Warn("identified history batch dropped conflicting event ids", "conflicts", conflicts)
	}
	return results, nil
}

// CheckpointDurableHistory runs an explicit checked TRUNCATE checkpoint on
// the dedicated WAL+FULL writer connection.
func (s *Store) CheckpointDurableHistory(ctx context.Context) error {
	if !s.durablePlatformSupported() {
		return ErrDurableHistoryUnsupported
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	conn, err := s.checkoutDurableConn(ctx)
	if err != nil {
		return sanitizeDurableErr("durable history checkpoint connect failed", err)
	}
	defer conn.Close()
	var busy, logFrames, checkpointed int
	if err := conn.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &logFrames, &checkpointed); err != nil {
		return sanitizeDurableErr("durable history checkpoint failed", err)
	}
	if busy != 0 || logFrames < 0 || checkpointed != logFrames {
		return errors.New("durable history checkpoint incomplete")
	}
	return s.ensureDurableParentSynced()
}

func sanitizeDurableErr(class string, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, sql.ErrConnDone) || errors.Is(err, errStoreSymlink) ||
		errors.Is(err, ErrRestoreIncomplete) || errors.Is(err, errRestoreJournalUnread) ||
		errors.Is(err, ErrDurableHistoryUnsupported) || strings.Contains(err.Error(), "durable history writer ") {
		return err
	}
	return errors.New(class)
}
