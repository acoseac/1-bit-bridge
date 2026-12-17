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

// ErrDurableHistoryUnsupported reports a host without a proven durability barrier.
var ErrDurableHistoryUnsupported = errors.New("durable history writer is unsupported on this platform")

// Identified history admission outcomes and reasons (PROTOCOL.md, B1041).
const (
	IdentifiedOutcomeOrdinaryOnly = "ordinary_only"
	IdentifiedOutcomeIDConflict   = "id_conflict"
	IdentifiedReasonNotShared     = "not_shared"
)

// IdentifiedHistoryRow is one validated, normalized identified event (no json tags).
type IdentifiedHistoryRow struct {
	SourceIncarnation, HistoryEventID, ProducerBinding string
	PlaybackHistoryRow
}

// IdentifiedHistoryResult is one per-event admission verdict in batch order.
type IdentifiedHistoryResult struct{ Outcome, Reason string }

type durableHistoryState struct {
	mu                               sync.Mutex
	db                               *sql.DB
	pending                          int
	closed                           bool
	dbStat, walStat, provDB, provWAL os.FileInfo
	synced, walNew, walAbsentSeen    bool
	latchedErr                       error
	hooks                            *durableHistoryHooks
}
type durableHistoryHooks struct {
	platformSupported       func() bool
	vfsName                 string
	syncParentDir, onEnd    func(string) error
	beforeOpen, afterCommit func()
	afterBegin              func() error
	onConn                  func(*sql.Conn)
}

// NormalizeHistoryPath trims, normalizes backslashes, strips one leading slash, preserving case.
func NormalizeHistoryPath(raw string) string {
	return strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/"), "/")
}

func (s *Store) dHooks() durableHistoryHooks {
	if s.durable.hooks != nil {
		return *s.durable.hooks
	}
	return durableHistoryHooks{}
}

func (s *Store) checkDurableReady(ctx context.Context) error {
	supported := runtime.GOOS == "linux" && fsutil.SyncsParentDir
	if fn := s.dHooks().platformSupported; fn != nil {
		supported = fn()
	}
	if !supported {
		return ErrDurableHistoryUnsupported
	}
	return ctx.Err()
}

func openDurableHistoryDB(path, vfsOverride string) (*sql.DB, error) {
	if err := CheckRestoreJournal(path); err != nil {
		return nil, err
	}
	if name, ok := symlinkAtStore(path); ok {
		return nil, fmt.Errorf("%w at %s", errStoreSymlink, name)
	}
	vfsQuery, err := storeVFSQuery()
	if vfsOverride != "" {
		vfsQuery, err = "&vfs="+vfsOverride, nil
	}
	if err != nil {
		return nil, err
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
	if d.closed || d.db != nil {
		db, closed := d.db, d.closed
		d.mu.Unlock()
		if closed {
			return nil, sql.ErrConnDone
		}
		return db, nil
	}
	d.pending++
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		d.pending--
		d.mu.Unlock()
	}()
	h := s.dHooks()
	if h.beforeOpen != nil {
		h.beforeOpen()
	}
	db, err := openDurableHistoryDB(s.path, h.vfsName)
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		_ = db.Close()
		return nil, sql.ErrConnDone
	}
	d.db = db
	d.mu.Unlock()
	return db, nil
}

func (s *Store) checkoutDurableConn(ctx context.Context) (*sql.Conn, error) {
	d := &s.durable
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return nil, sql.ErrConnDone
	}
	curPool := d.db
	d.pending++
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		d.pending--
		d.mu.Unlock()
	}()
	if d.latchedErr != nil {
		return nil, d.latchedErr
	}
	latch := func(m string) error { d.latchedErr = errors.New(m); return d.latchedErr }
	preDB, preDBErr := os.Lstat(s.path)
	preWAL, preWALErr := os.Lstat(s.path + "-wal")
	d.walAbsentSeen = d.walAbsentSeen || os.IsNotExist(preWALErr)
	needNew := curPool == nil || curPool.Stats().OpenConnections == 0
	switch {
	case preDBErr != nil:
		return nil, errors.New("durable history database stat failed")
	case preWALErr != nil && !os.IsNotExist(preWALErr):
		return nil, errors.New("durable history recovery file stat failed")
	case d.dbStat != nil && !os.SameFile(d.dbStat, preDB):
		return nil, latch("durable history database file replaced")
	}
	db, err := s.ensureDurableDB()
	if err != nil {
		return nil, err
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	postOpenWAL, _ := os.Lstat(s.path + "-wal")
	expDB, expWAL := d.dbStat, d.provWAL
	if expDB == nil {
		expDB = d.provDB
	}
	if expDB == nil {
		expDB = preDB
	}
	if needNew && preWAL != nil {
		expWAL = preWAL
	} else if needNew {
		expWAL = postOpenWAL
	} else if expWAL == nil {
		expWAL = d.walStat
	}
	if fn := s.dHooks().onConn; fn != nil {
		fn(conn)
	}
	var mode string
	var syncMode, autoCP, marked int
	var verr error
	q := func(p string, dst any) error { return conn.QueryRowContext(ctx, p).Scan(dst) }
	switch {
	case q(`PRAGMA journal_mode`, &mode) != nil || !strings.EqualFold(mode, "wal"):
		verr = fmt.Errorf("durable history writer journal_mode=%q, want wal", mode)
	case q(`PRAGMA synchronous`, &syncMode) != nil || syncMode != 2:
		verr = fmt.Errorf("durable history writer synchronous=%d, want 2", syncMode)
	case q(`PRAGMA wal_autocheckpoint`, &autoCP) != nil || autoCP != 0:
		verr = fmt.Errorf("durable history writer wal_autocheckpoint=%d, want 0", autoCP)
	case q(`SELECT COUNT(*) FROM sqlite_temp_master WHERE type='table' AND name='_bridge_durable_writer_conn'`, &marked) != nil:
		verr = errors.New("durable history writer connection marker failed")
	case marked == 0:
		if _, err := conn.ExecContext(ctx, `CREATE TEMP TABLE _bridge_durable_writer_conn (id INTEGER)`); err != nil {
			verr = errors.New("durable history writer connection marker failed")
		} else {
			d.synced = false
		}
	}
	if verr != nil {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		_ = conn.Close()
		return nil, verr
	}
	curDB, curDBErr := os.Lstat(s.path)
	curWAL, curWALErr := os.Lstat(s.path + "-wal")
	d.walAbsentSeen = d.walAbsentSeen || os.IsNotExist(curWALErr)
	switch {
	case curDBErr != nil:
		verr = errors.New("durable history database stat failed")
	case curWALErr != nil && !os.IsNotExist(curWALErr):
		verr = errors.New("durable history recovery file stat failed")
	case expDB != nil && !os.SameFile(expDB, curDB):
		verr = latch("durable history database file replaced")
	case curWALErr == nil && expWAL != nil && !os.SameFile(expWAL, curWAL):
		verr = latch("durable history recovery file replaced")
	case curWALErr != nil && marked == 0:
		verr = latch("durable history recovery file missing")
	}
	if verr != nil {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		_ = conn.Close()
		return nil, verr
	}
	d.provDB = expDB
	if expWAL != nil {
		d.provWAL = expWAL
		if marked == 0 {
			d.walNew = true
		}
	}
	return conn, nil
}

func (s *Store) ensureDurableParentSynced(requireWAL bool) error {
	if s.durable.latchedErr != nil {
		return s.durable.latchedErr
	}
	dbInfo, err := os.Lstat(s.path)
	if err != nil {
		return errors.New("durable history database stat failed")
	}
	walInfo, walErr := os.Lstat(s.path + "-wal")
	if walErr != nil && !os.IsNotExist(walErr) {
		return errors.New("durable history recovery file stat failed")
	}
	latch := func(msg string) error { s.durable.latchedErr = errors.New(msg); return s.durable.latchedErr }
	s.durable.walAbsentSeen = s.durable.walAbsentSeen || os.IsNotExist(walErr)
	cmpDB, cmpWAL := s.durable.dbStat, s.durable.provWAL
	if cmpDB == nil {
		cmpDB = s.durable.provDB
	}
	if cmpWAL == nil {
		cmpWAL = s.durable.walStat
	}
	if cmpDB != nil && !os.SameFile(cmpDB, dbInfo) {
		return latch("durable history database file replaced")
	}
	if walErr == nil && cmpWAL != nil && !os.SameFile(cmpWAL, walInfo) {
		return latch("durable history recovery file replaced")
	}
	if walErr != nil && requireWAL {
		return latch("durable history recovery file missing")
	}
	if s.durable.dbStat == nil {
		s.durable.dbStat, s.durable.synced = dbInfo, false
	}
	if walErr == nil && (s.durable.walNew || s.durable.walStat == nil) {
		s.durable.walStat, s.durable.walNew, s.durable.synced = walInfo, false, false
	}
	if s.durable.synced && !(walErr == nil && s.durable.walAbsentSeen) {
		return nil
	}
	syncFn := fsutil.SyncParentDir
	if fn := s.dHooks().syncParentDir; fn != nil {
		syncFn = fn
	}
	if syncFn(s.path) != nil {
		return errors.New("durable history parent directory sync failed")
	}
	s.durable.synced = true
	s.durable.walAbsentSeen = s.durable.walAbsentSeen && walErr != nil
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

// InsertIdentifiedHistoryBatch atomically inserts identified events and retry
// evidence on the dedicated WAL+FULL connection with checked parent persistence.
func (s *Store) InsertIdentifiedHistoryBatch(ctx context.Context, events []IdentifiedHistoryRow) ([]IdentifiedHistoryResult, error) {
	if err := s.checkDurableReady(ctx); err != nil {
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
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.durable.latchedErr != nil {
		return nil, s.durable.latchedErr
	}
	conn, err := s.checkoutDurableConn(ctx)
	if err != nil {
		return nil, sanitizeDurableErr("durable history connect failed", err)
	}
	h := s.dHooks()
	tx, err := beginImmediateOn(ctx, conn, h.onEnd, h.afterBegin)
	if err != nil {
		return nil, sanitizeDurableErr("durable history transaction start failed", err)
	}
	defer func() { _ = tx.Rollback() }()
	now, results := s.now().UnixNano(), make([]IdentifiedHistoryResult, len(events))
	var inserted, retries, conflicts int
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
				return nil, sanitizeDurableErr("durable history insert failed", err)
			}
			histID, err := res.LastInsertId()
			if err != nil || histID <= 0 {
				return nil, errors.New("durable history row id lookup failed")
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO playback_history_identified (source_incarnation, history_event_id, history_id, payload_digest, outcome, reason) VALUES (?, ?, ?, ?, ?, ?)`,
				e.SourceIncarnation, e.HistoryEventID, histID, digest, IdentifiedOutcomeOrdinaryOnly, IdentifiedReasonNotShared); err != nil {
				return nil, sanitizeDurableErr("durable history evidence insert failed", err)
			}
			results[i], inserted = IdentifiedHistoryResult{Outcome: IdentifiedOutcomeOrdinaryOnly, Reason: IdentifiedReasonNotShared}, inserted+1
		default:
			return nil, sanitizeDurableErr("durable history lookup failed", err)
		}
	}
	if inserted > 0 || retries > 0 {
		if inserted == 0 {
			if res, err := tx.ExecContext(ctx, `UPDATE history_sync_state SET counter = counter + 1 WHERE id = 1`); err != nil {
				return nil, sanitizeDurableErr("durable history barrier update failed", err)
			} else if n, err := res.RowsAffected(); err != nil || n != 1 {
				return nil, errors.New("durable history barrier row missing")
			}
		}
		if err := tx.Commit(); err != nil {
			return nil, sanitizeDurableErr("durable history commit failed", err)
		}
		if err := s.ensureDurableParentSynced(true); err != nil {
			return nil, err
		}
		if h.afterCommit != nil {
			h.afterCommit()
		}
	}
	if conflicts > 0 {
		logger.Warn("identified history batch dropped conflicting event ids", "conflicts", conflicts)
	}
	return results, nil
}

// CheckpointDurableHistory runs an explicit checked TRUNCATE checkpoint on the durable writer.
func (s *Store) CheckpointDurableHistory(ctx context.Context) error {
	if err := s.checkDurableReady(ctx); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.durable.latchedErr != nil {
		return s.durable.latchedErr
	}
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
	return s.ensureDurableParentSynced(false)
}

func sanitizeDurableErr(class string, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, sql.ErrConnDone) ||
		errors.Is(err, errStoreSymlink) || errors.Is(err, ErrRestoreIncomplete) || errors.Is(err, errRestoreJournalUnread) ||
		errors.Is(err, ErrDurableHistoryUnsupported) || strings.HasPrefix(err.Error(), "durable history ") {
		return err
	}
	return errors.New(class)
}
