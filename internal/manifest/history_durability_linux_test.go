//go:build linux

package manifest

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"unsafe"

	"modernc.org/libc"
	sqlite3 "modernc.org/sqlite/lib"
)

const traceVFSName = "bridgenf_trace"

var (
	traceVFSNameBytes = [...]byte{'b', 'r', 'i', 'd', 'g', 'e', 'n', 'f', '_', 't', 'r', 'a', 'c', 'e', 0}
	traceVFSOnce      sync.Once
	traceVFSErr       error
	traceVFS          sqlite3.Tsqlite3_vfs
	traceMu           sync.Mutex
	traceActive       *traceController
	traceFiles        = map[uintptr]*traceFileMeta{}
	traceMethods      = map[uintptr]uintptr{}
)

type traceEvent struct {
	kind, op     string
	offset, size int64
	flags, errRC int32
	data         []byte
}

type traceController struct {
	mu      sync.Mutex
	target  string
	events  []traceEvent
	onSync  func(kind string, before []traceEvent) int32
	afterSy func(kind string, events []traceEvent)
}

func (tc *traceController) record(ev traceEvent) {
	tc.mu.Lock()
	tc.events = append(tc.events, ev)
	tc.mu.Unlock()
}

func (tc *traceController) snapshot() []traceEvent {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	return append([]traceEvent(nil), tc.events...)
}

func (tc *traceController) reset() {
	tc.mu.Lock()
	tc.events = nil
	tc.mu.Unlock()
}

type traceFileMeta struct {
	path, kind  string
	realMethods *sqlite3.Tsqlite3_io_methods
}

func registerTraceVFS(t *testing.T, dbPath string) *traceController {
	t.Helper()
	traceVFSOnce.Do(func() {
		if err := registerStoreVFS(); err != nil {
			traceVFSErr = err
			return
		}
		traceVFS = storeVFS
		traceVFS.FpNext = 0
		traceVFS.FzName = uintptr(unsafe.Pointer(&traceVFSNameBytes[0]))
		traceVFS.FxOpen = ccgoFuncPtr(traceVFSOpen)
		tls := libc.NewTLS()
		defer tls.Close()
		if rc := sqlite3.Xsqlite3_vfs_register(tls, uintptr(unsafe.Pointer(&traceVFS)), 0); rc != sqlite3.SQLITE_OK {
			traceVFSErr = fmt.Errorf("register trace vfs: %d", rc)
		}
	})
	if traceVFSErr != nil {
		t.Fatal(traceVFSErr)
	}
	tc := &traceController{target: filepath.Clean(dbPath)}
	traceMu.Lock()
	prev := traceActive
	traceActive = tc
	traceMu.Unlock()
	t.Cleanup(func() {
		traceMu.Lock()
		traceActive = prev
		traceMu.Unlock()
	})
	return tc
}

func readCWord(ptr uintptr) uintptr {
	b := libc.GoBytes(ptr, int(unsafe.Sizeof(uintptr(0))))
	var v uintptr
	copy(unsafe.Slice((*byte)(unsafe.Pointer(&v)), len(b)), b)
	return v
}

func writeCWord(ptr, val uintptr) {
	b := libc.GoBytes(ptr, int(unsafe.Sizeof(uintptr(0))))
	copy(b, unsafe.Slice((*byte)(unsafe.Pointer(&val)), len(b)))
}

func traceVFSOpen(tls *libc.TLS, _ uintptr, zName, pFile uintptr, flags int32, pOutFlags uintptr) int32 {
	openFn := *(*func(*libc.TLS, uintptr, uintptr, uintptr, int32, uintptr) int32)(unsafe.Pointer(&struct{ uintptr }{storeVFS.FxOpen}))
	rc := openFn(tls, uintptr(unsafe.Pointer(&storeVFS)), zName, pFile, flags, pOutFlags)
	if rc != sqlite3.SQLITE_OK {
		return rc
	}
	realPtr := readCWord(pFile)
	if realPtr == 0 {
		return rc
	}
	name, kind := "", "db"
	if zName != 0 {
		name = filepath.Clean(libc.GoString(zName))
		if strings.HasSuffix(name, "-wal") {
			kind = "wal"
		} else if strings.HasSuffix(name, "-shm") || strings.HasSuffix(name, "-journal") {
			kind = "other"
		}
	}
	var realCopy sqlite3.Tsqlite3_io_methods
	sz := int(unsafe.Sizeof(realCopy))
	copy(unsafe.Slice((*byte)(unsafe.Pointer(&realCopy)), sz), libc.GoBytes(realPtr, sz))
	traceMu.Lock()
	wrapped, ok := traceMethods[realPtr]
	if !ok {
		cp := realCopy
		cp.FxClose = ccgoFuncPtr(traceFileClose)
		cp.FxWrite = ccgoFuncPtr(traceFileWrite)
		cp.FxSync = ccgoFuncPtr(traceFileSync)
		cp.FxTruncate = ccgoFuncPtr(traceFileTruncate)
		wrapped = sqlite3.Xsqlite3_malloc(tls, int32(sz))
		if wrapped == 0 {
			traceMu.Unlock()
			return sqlite3.SQLITE_NOMEM
		}
		copy(libc.GoBytes(wrapped, sz), unsafe.Slice((*byte)(unsafe.Pointer(&cp)), sz))
		traceMethods[realPtr] = wrapped
	}
	traceFiles[pFile] = &traceFileMeta{path: name, kind: kind, realMethods: &realCopy}
	traceMu.Unlock()
	writeCWord(pFile, wrapped)
	return rc
}

func traceLookup(id uintptr) (*traceFileMeta, *traceController) {
	traceMu.Lock()
	defer traceMu.Unlock()
	m, tc := traceFiles[id], traceActive
	if m == nil || tc == nil || (m.path != tc.target && m.path != tc.target+"-wal") {
		return m, nil
	}
	return m, tc
}

func traceFileClose(tls *libc.TLS, id uintptr) int32 {
	traceMu.Lock()
	m := traceFiles[id]
	delete(traceFiles, id)
	traceMu.Unlock()
	if m == nil {
		return sqlite3.SQLITE_OK
	}
	fn := *(*func(*libc.TLS, uintptr) int32)(unsafe.Pointer(&struct{ uintptr }{m.realMethods.FxClose}))
	return fn(tls, id)
}

func traceFileWrite(tls *libc.TLS, id, pBuf uintptr, amt int32, offset sqlite3.Tsqlite3_int64) int32 {
	m, tc := traceLookup(id)
	if m == nil {
		return sqlite3.SQLITE_IOERR
	}
	var copied []byte
	if tc != nil && amt > 0 {
		copied = append([]byte(nil), libc.GoBytes(pBuf, int(amt))...)
	}
	fn := *(*func(*libc.TLS, uintptr, uintptr, int32, sqlite3.Tsqlite3_int64) int32)(unsafe.Pointer(&struct{ uintptr }{m.realMethods.FxWrite}))
	rc := fn(tls, id, pBuf, amt, offset)
	if tc != nil {
		tc.record(traceEvent{kind: m.kind, op: "write", offset: int64(offset), size: int64(amt), data: copied, errRC: rc})
	}
	return rc
}

func traceFileSync(tls *libc.TLS, id uintptr, flags int32) int32 {
	m, tc := traceLookup(id)
	if m == nil {
		return sqlite3.SQLITE_IOERR
	}
	if tc != nil {
		tc.mu.Lock()
		fn, snap := tc.onSync, append([]traceEvent(nil), tc.events...)
		tc.mu.Unlock()
		if fn != nil {
			if rc := fn(m.kind, snap); rc != sqlite3.SQLITE_OK {
				tc.record(traceEvent{kind: m.kind, op: "sync", flags: flags, errRC: rc})
				return rc
			}
		}
	}
	fn := *(*func(*libc.TLS, uintptr, int32) int32)(unsafe.Pointer(&struct{ uintptr }{m.realMethods.FxSync}))
	rc := fn(tls, id, flags)
	if tc != nil {
		tc.record(traceEvent{kind: m.kind, op: "sync", flags: flags, errRC: rc})
		if rc == sqlite3.SQLITE_OK {
			tc.mu.Lock()
			after, snap := tc.afterSy, append([]traceEvent(nil), tc.events...)
			tc.mu.Unlock()
			if after != nil {
				after(m.kind, snap)
			}
		}
	}
	return rc
}

func traceFileTruncate(tls *libc.TLS, id uintptr, nByte sqlite3.Tsqlite3_int64) int32 {
	m, tc := traceLookup(id)
	if m == nil {
		return sqlite3.SQLITE_IOERR
	}
	fn := *(*func(*libc.TLS, uintptr, sqlite3.Tsqlite3_int64) int32)(unsafe.Pointer(&struct{ uintptr }{m.realMethods.FxTruncate}))
	rc := fn(tls, id, nByte)
	if tc != nil {
		tc.record(traceEvent{kind: m.kind, op: "truncate", size: int64(nByte), errRC: rc})
	}
	return rc
}

func hasWALCommitFrameWrite(events []traceEvent) bool {
	for _, e := range events {
		if e.errRC == sqlite3.SQLITE_OK && e.kind == "wal" && e.op == "write" && e.offset >= 32 && len(e.data) >= 24 &&
			binary.BigEndian.Uint32(e.data[4:8]) > 0 {
			return true
		}
	}
	return false
}

func hasSyncedWALCommitFrame(events []traceEvent) bool {
	seen := false
	for _, e := range events {
		if e.errRC != sqlite3.SQLITE_OK {
			continue
		}
		if e.kind == "wal" && e.op == "write" && e.offset >= 32 && len(e.data) >= 24 && binary.BigEndian.Uint32(e.data[4:8]) > 0 {
			seen = true
		}
		if e.kind == "wal" && e.op == "sync" && seen {
			return true
		}
	}
	return false
}

// TestHistoryCommitBarrier pins WAL commit-frame sync, header/db-sync refusal,
// parent-dir barrier at creation and WAL recreation, retry-only FULL counter
// barrier, unchecked auto-checkpoint avoidance past 1,000 frames, explicit
// checked checkpoint ordering, lock preservation, and post-replacement checks.
func TestHistoryCommitBarrier(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "bridge.db")
	tc := registerTraceVFS(t, dbPath)
	s, err := OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	var parentSyncs int
	var failParentSync error
	s.durable.hooks = &durableHistoryHooks{
		vfsName: traceVFSName,
		syncParentDir: func(string) error {
			parentSyncs++
			return failParentSync
		},
	}

	// 1. Parent-dir barrier failure fails without payload leak; identities are recorded but parent stays unsynced.
	failParentSync = errors.New("dir sync EIO")
	r1 := sampleIdentifiedRow("4bf2a3b4-c5d6-4e7f-a608-a2b3c4d5e6f7", "Barrier/01.flac", 1765800000000000001, 20.5)
	if _, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r1}); err == nil {
		t.Fatal("parent sync failure succeeded")
	} else if strings.Contains(err.Error(), r1.Path) || strings.Contains(err.Error(), r1.HistoryEventID) {
		t.Errorf("error leaked payload: %v", err)
	}
	if parentSyncs != 1 {
		t.Fatalf("parentSyncs=%d, want 1", parentSyncs)
	}

	// 2. Retry after parent failure: fresh WAL commit-frame sync + retried parent sync.
	failParentSync = nil
	tc.reset()
	if res, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r1}); err != nil || len(res) != 1 || res[0].Outcome != IdentifiedOutcomeOrdinaryOnly {
		t.Fatalf("retry after parent sync failure = %+v, %v", res, err)
	}
	if !hasSyncedWALCommitFrame(tc.snapshot()) || parentSyncs != 2 {
		t.Fatalf("retry barrier: syncedCommit=%v parentSyncs=%d", hasSyncedWALCommitFrame(tc.snapshot()), parentSyncs)
	}

	// 3. Steady-state insert on same WAL file: commit-frame sync, no extra parent sync.
	tc.reset()
	r2 := sampleIdentifiedRow("5ca3b4c5-d6e7-4f80-b719-b3c4d5e6f708", "Barrier/02.flac", 1765800000000000002, 15.25)
	if _, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r2}); err != nil {
		t.Fatalf("steady insert: %v", err)
	}
	if !hasSyncedWALCommitFrame(tc.snapshot()) || parentSyncs != 2 {
		t.Fatalf("steady barrier: syncedCommit=%v parentSyncs=%d", hasSyncedWALCommitFrame(tc.snapshot()), parentSyncs)
	}

	// 4. WAL commit sync failure fails both new and retry-only writes; header/db sync alone fails check.
	setOnSync := func(fn func(string, []traceEvent) int32) { tc.mu.Lock(); tc.onSync = fn; tc.mu.Unlock() }
	setOnSync(func(kind string, _ []traceEvent) int32 {
		if kind == "wal" {
			return sqlite3.SQLITE_IOERR_FSYNC
		}
		return sqlite3.SQLITE_OK
	})
	r3 := sampleIdentifiedRow("6db4c5d6-e7f8-4091-882a-c4d5e6f70819", "Barrier/03.flac", 1765800000000000003, 9.5)
	if _, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r3}); err == nil {
		t.Fatal("WAL sync failure succeeded")
	} else if strings.Contains(err.Error(), r3.Path) || strings.Contains(err.Error(), r3.HistoryEventID) {
		t.Errorf("WAL sync error leaked payload: %v", err)
	}
	if _, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r1}); err == nil {
		t.Fatal("retry-only batch with WAL sync failure succeeded")
	}
	if hasSyncedWALCommitFrame([]traceEvent{{kind: "wal", op: "write", offset: 0, size: 32}, {kind: "db", op: "sync"}}) {
		t.Fatal("header+db sync falsely passed commit-frame check")
	}

	// 5. Cross >1,000 WAL frames with DB sync failure armed: no unchecked auto-checkpoint,
	// explicit checkpoint surfaces DB sync failure, clearing it orders DB write -> DB sync -> WAL truncate.
	setOnSync(func(kind string, _ []traceEvent) int32 {
		if kind == "db" {
			return sqlite3.SQLITE_IOERR_FSYNC
		}
		return sqlite3.SQLITE_OK
	})
	tc.reset()
	pad := strings.Repeat("x", 16000)
	for i := range 32 {
		batch := make([]IdentifiedHistoryRow, 10)
		for j := range 10 {
			id := fmt.Sprintf("10000000-0000-4000-8000-%012d", i*10+j+1)
			batch[j] = sampleIdentifiedRow(id, fmt.Sprintf("Big/%04d/%s.flac", i*10+j, pad), 1765800001000000000+int64(i*10+j), 10)
		}
		if _, err := s.InsertIdentifiedHistoryBatch(ctx, batch); err != nil {
			t.Fatalf("threshold batch %d failed: %v", i, err)
		}
	}
	if fi, err := os.Stat(dbPath + "-wal"); err != nil || fi.Size() < 1000*4096 {
		t.Fatalf("WAL size = %v (err %v), want > 1000 frames", fi, err)
	}
	for _, ev := range tc.snapshot() {
		if ev.kind == "db" && (ev.op == "write" || ev.op == "sync") {
			t.Fatalf("unexpected main-DB %s during commits (auto-checkpoint ran)", ev.op)
		}
	}
	if err := s.CheckpointDurableHistory(ctx); err == nil {
		t.Fatal("explicit checkpoint with DB sync failure succeeded")
	}
	setOnSync(nil)
	tc.reset()
	if err := s.CheckpointDurableHistory(ctx); err != nil {
		t.Fatalf("explicit CheckpointDurableHistory: %v", err)
	}
	dbW, dbS, walT := -1, -1, -1
	for i, ev := range tc.snapshot() {
		if ev.errRC != sqlite3.SQLITE_OK {
			continue
		}
		if ev.kind == "db" && ev.op == "write" && dbW < 0 {
			dbW = i
		}
		if ev.kind == "db" && ev.op == "sync" && dbS < 0 {
			dbS = i
		}
		if ev.kind == "wal" && ev.op == "truncate" && ev.size == 0 && walT < 0 {
			walT = i
		}
	}
	if dbW < 0 || dbS <= dbW || walT <= dbS {
		t.Fatalf("checkpoint order violated: dbWrite=%d dbSync=%d walTrunc=%d", dbW, dbS, walT)
	}

	// 6. Connection replacement rechecks autocheckpoint=0; WAL recreation triggers parent sync; lock stays held.
	conn, err := s.durable.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Raw(func(any) error { return driver.ErrBadConn })
	_ = conn.Close()
	var autoCP int
	s.durable.hooks.onConn = func(c *sql.Conn) { _ = c.QueryRowContext(ctx, `PRAGMA wal_autocheckpoint`).Scan(&autoCP) }
	if _, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r3}); err != nil || autoCP != 0 {
		t.Fatalf("post-replacement insert err=%v autocheckpoint=%d", err, autoCP)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dbPath + "-wal"); !os.IsNotExist(err) {
		t.Fatalf("expected -wal removed on clean close, got %v", err)
	}
	s2, err := OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	recreateSyncs := 0
	s2.durable.hooks = &durableHistoryHooks{
		vfsName:       traceVFSName,
		syncParentDir: func(string) error { recreateSyncs++; return nil },
	}
	r4 := sampleIdentifiedRow("7ec5d6e7-f809-41a2-993b-d5e6f708192a", "Barrier/04.flac", 1765800000000000004, 11)
	if _, err := s2.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r4}); err != nil || recreateSyncs != 1 {
		t.Fatalf("WAL recreation err=%v syncs=%d, want nil/1", err, recreateSyncs)
	}
	if got := otherProcessTries(t, dbPath); !strings.HasPrefix(got, "refused") {
		t.Fatalf("store lock after durable writes+parent sync = %q, want refused", got)
	}
}

// TestHistoryMissingRecoveryFileRefused pins that post-commit durability checks
// refuse a missing database recovery file (-wal) on both cached and uncached
// paths without syncing, caching, or acknowledging, and stay fail-closed on resend.
func TestHistoryMissingRecoveryFileRefused(t *testing.T) {
	const wantErr = "durable history recovery file missing"
	ctx := context.Background()

	t.Run("cached", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "bridge.db")
		s, err := OpenStore(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })

		var parentSyncs, afterCommits int
		s.durable.hooks = &durableHistoryHooks{
			syncParentDir: func(string) error { parentSyncs++; return nil },
			afterCommit:   func() { afterCommits++ },
		}

		r1 := sampleIdentifiedRow("8fd6e7f8-091a-42b3-aa4c-e6f708192a3b", "Missing/01.flac", 1765800000000000011, 12)
		if res, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r1}); err != nil || len(res) != 1 {
			t.Fatalf("first write = %+v, %v; want 1 result, nil", res, err)
		}
		if parentSyncs != 1 || afterCommits != 1 {
			t.Fatalf("after first write: parentSyncs=%d afterCommits=%d, want 1/1", parentSyncs, afterCommits)
		}
		if s.durable.dbStat == nil || s.durable.walStat == nil {
			t.Fatalf("expected cached stat identities after first write: dbStat=%v walStat=%v", s.durable.dbStat, s.durable.walStat)
		}
		dbSnap, walSnap := s.durable.dbStat, s.durable.walStat

		var removed bool
		var removeErr error
		s.durable.hooks.afterBegin = func() error {
			if removed {
				return nil
			}
			removed = true
			removeErr = os.Remove(dbPath + "-wal")
			return removeErr
		}

		r2 := sampleIdentifiedRow("9ae7f809-1a2b-43c4-bb5d-f708192a3b4c", "Missing/02.flac", 1765800000000000012, 13)
		res2, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r2})
		if !removed || removeErr != nil {
			t.Fatalf("afterBegin remove -wal: removed=%v err=%v", removed, removeErr)
		}
		if err == nil || err.Error() != wantErr || len(res2) != 0 {
			t.Fatalf("second write with unlinked recovery file = %+v, %v; want empty, %q", res2, err, wantErr)
		}
		if s.durable.dbStat != dbSnap || !os.SameFile(s.durable.dbStat, dbSnap) {
			t.Fatalf("dbStat changed after missing recovery file failure: got %v, want %v", s.durable.dbStat, dbSnap)
		}
		if s.durable.walStat != walSnap || !os.SameFile(s.durable.walStat, walSnap) {
			t.Fatalf("walStat changed after missing recovery file failure: got %v, want %v", s.durable.walStat, walSnap)
		}
		if parentSyncs != 1 || afterCommits != 1 {
			t.Fatalf("after failed second write: parentSyncs=%d afterCommits=%d, want 1/1", parentSyncs, afterCommits)
		}

		res3, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r2})
		if err == nil || err.Error() != wantErr || len(res3) != 0 {
			t.Fatalf("resend of second write with unlinked recovery file = %+v, %v; want empty, %q", res3, err, wantErr)
		}
		if parentSyncs != 1 || afterCommits != 1 {
			t.Fatalf("after failed resend: parentSyncs=%d afterCommits=%d, want 1/1", parentSyncs, afterCommits)
		}
	})

	t.Run("uncached", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "bridge.db")
		s, err := OpenStore(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })

		var parentSyncs, afterCommits int
		var removed bool
		var removeErr error
		s.durable.hooks = &durableHistoryHooks{
			syncParentDir: func(string) error { parentSyncs++; return nil },
			afterCommit:   func() { afterCommits++ },
			afterBegin: func() error {
				if removed {
					return nil
				}
				removed = true
				removeErr = os.Remove(dbPath + "-wal")
				return removeErr
			},
		}

		r1 := sampleIdentifiedRow("ab08091a-2b3c-44d5-8c6e-08192a3b4c5d", "Missing/03.flac", 1765800000000000013, 14)
		res, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r1})
		if !removed || removeErr != nil {
			t.Fatalf("afterBegin remove -wal: removed=%v err=%v", removed, removeErr)
		}
		if err == nil || err.Error() != wantErr || len(res) != 0 {
			t.Fatalf("first write with unlinked recovery file = %+v, %v; want empty, %q", res, err, wantErr)
		}
		if parentSyncs != 0 {
			t.Fatalf("parentSyncs = %d, want 0", parentSyncs)
		}
		if s.durable.dbStat != nil || s.durable.walStat != nil {
			t.Fatalf("cache populated after missing recovery file: dbStat=%v walStat=%v", s.durable.dbStat, s.durable.walStat)
		}
		if afterCommits != 0 {
			t.Fatalf("afterCommits = %d, want 0", afterCommits)
		}
	})
}

// TestHistoryCheckpointAllowsMissingRecoveryFile pins that CheckpointDurableHistory
// keeps accepting a missing recovery file after a checked TRUNCATE checkpoint.
func TestHistoryCheckpointAllowsMissingRecoveryFile(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "bridge.db")
	s, err := OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	r1 := sampleIdentifiedRow("bc191a2b-3c4d-45e6-9d7f-192a3b4c5d6e", "Missing/04.flac", 1765800000000000014, 15)
	if res, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r1}); err != nil || len(res) != 1 {
		t.Fatalf("first write = %+v, %v; want 1 result, nil", res, err)
	}
	if err := os.Remove(dbPath + "-wal"); err != nil {
		t.Fatalf("remove -wal: %v", err)
	}
	if err := s.CheckpointDurableHistory(ctx); err != nil {
		t.Fatalf("CheckpointDurableHistory with missing recovery file: %v", err)
	}
}

func openDurableIdentityFixture(t *testing.T) (s *Store, dbPath string, parentSyncs, afterCommits *int) {
	t.Helper()
	dbPath = filepath.Join(t.TempDir(), "bridge.db")
	var err error
	s, err = OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	var syncs, commits int
	parentSyncs, afterCommits = &syncs, &commits
	s.durable.hooks = &durableHistoryHooks{
		syncParentDir: func(string) error { syncs++; return nil },
		afterCommit:   func() { commits++ },
	}
	return s, dbPath, parentSyncs, afterCommits
}

func seedCachedDurableWrite(t *testing.T, s *Store, parentSyncs, afterCommits *int, id, path string, ts int64) (os.FileInfo, os.FileInfo) {
	t.Helper()
	row := sampleIdentifiedRow(id, path, ts, 12)
	if res, err := s.InsertIdentifiedHistoryBatch(context.Background(), []IdentifiedHistoryRow{row}); err != nil || len(res) != 1 {
		t.Fatalf("seed write = %+v, %v; want 1 result, nil", res, err)
	}
	if *parentSyncs != 1 || *afterCommits != 1 {
		t.Fatalf("after seed write: parentSyncs=%d afterCommits=%d, want 1/1", *parentSyncs, *afterCommits)
	}
	if s.durable.dbStat == nil || s.durable.walStat == nil {
		t.Fatalf("expected non-nil cached identities: dbStat=%v walStat=%v", s.durable.dbStat, s.durable.walStat)
	}
	return s.durable.dbStat, s.durable.walStat
}

func discardDurableConn(t *testing.T, s *Store) {
	t.Helper()
	conn, err := s.durable.db.Conn(context.Background())
	if err != nil {
		t.Fatalf("checkout conn to discard: %v", err)
	}
	_ = conn.Raw(func(any) error { return driver.ErrBadConn })
	_ = conn.Close()
}

func replaceFileBytes(dst string, data []byte) error {
	tmp := dst + ".replacement"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

func replaceFileWithCopy(dst string) error {
	data, err := os.ReadFile(dst)
	if err != nil {
		return err
	}
	return replaceFileBytes(dst, data)
}

func createEmptyExclusive(path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	return f.Close()
}

func assertCachedStatsUnchanged(t *testing.T, label string, s *Store, dbSnap, walSnap os.FileInfo) {
	t.Helper()
	if s.durable.dbStat != dbSnap || !os.SameFile(s.durable.dbStat, dbSnap) {
		t.Fatalf("%s: dbStat changed: got %v, want %v", label, s.durable.dbStat, dbSnap)
	}
	if s.durable.walStat != walSnap || !os.SameFile(s.durable.walStat, walSnap) {
		t.Fatalf("%s: walStat changed: got %v, want %v", label, s.durable.walStat, walSnap)
	}
}

// TestHistoryFileIdentityRefused pins that replaced or recreated recovery files
// and replaced database files refuse durable writes and checkpoints without
// syncing, updating cached identities, or acknowledging, and latch the refusal
// across subsequent calls and writer-connection replacement until reopen.
func TestHistoryFileIdentityRefused(t *testing.T) {
	const (
		wantWalReplaced = "durable history recovery file replaced"
		wantDBReplaced  = "durable history database file replaced"
		wantSyncFailed  = "durable history parent directory sync failed"
	)
	ctx := context.Background()

	t.Run("replaced", func(t *testing.T) {
		s, dbPath, parentSyncs, afterCommits := openDurableIdentityFixture(t)
		dbSnap, walSnap := seedCachedDurableWrite(t, s, parentSyncs, afterCommits,
			"c1010101-1111-4111-8111-000000000001", "Ident/a1.flac", 1765800000000000101)

		var replaced bool
		var repErr error
		s.durable.hooks.afterBegin = func() error {
			if replaced {
				return nil
			}
			replaced = true
			repErr = replaceFileBytes(dbPath+"-wal", []byte("replacement-wal"))
			return repErr
		}
		r2 := sampleIdentifiedRow("c1010101-1111-4111-8111-000000000002", "Ident/a2.flac", 1765800000000000102, 13)
		res2, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r2})
		if !replaced || repErr != nil {
			t.Fatalf("afterBegin replace -wal: replaced=%v err=%v", replaced, repErr)
		}
		if err == nil || err.Error() != wantWalReplaced || len(res2) != 0 {
			t.Fatalf("write with replaced recovery file = %+v, %v; want empty, %q", res2, err, wantWalReplaced)
		}
		if *parentSyncs != 1 || *afterCommits != 1 {
			t.Fatalf("after refused write: parentSyncs=%d afterCommits=%d, want 1/1", *parentSyncs, *afterCommits)
		}
		assertCachedStatsUnchanged(t, "replaced", s, dbSnap, walSnap)

		res3, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r2})
		if err == nil || err.Error() != wantWalReplaced || len(res3) != 0 {
			t.Fatalf("resend after replaced recovery file = %+v, %v; want empty, %q", res3, err, wantWalReplaced)
		}
		if *parentSyncs != 1 || *afterCommits != 1 {
			t.Fatalf("after refused resend: parentSyncs=%d afterCommits=%d, want 1/1", *parentSyncs, *afterCommits)
		}
		assertCachedStatsUnchanged(t, "replaced resend", s, dbSnap, walSnap)
	})

	t.Run("recreated_after_checkout", func(t *testing.T) {
		s, dbPath, parentSyncs, afterCommits := openDurableIdentityFixture(t)
		dbSnap, walSnap := seedCachedDurableWrite(t, s, parentSyncs, afterCommits,
			"c1010101-1111-4111-8111-000000000011", "Ident/b1.flac", 1765800000000000111)
		if err := os.Remove(dbPath + "-wal"); err != nil {
			t.Fatalf("remove -wal: %v", err)
		}
		var created bool
		var createErr error
		s.durable.hooks.afterBegin = func() error {
			if created {
				return nil
			}
			created = true
			createErr = createEmptyExclusive(dbPath + "-wal")
			return createErr
		}
		r2 := sampleIdentifiedRow("c1010101-1111-4111-8111-000000000012", "Ident/b2.flac", 1765800000000000112, 13)
		res2, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r2})
		if !created || createErr != nil {
			t.Fatalf("afterBegin create -wal: created=%v err=%v", created, createErr)
		}
		if err == nil || err.Error() != wantWalReplaced || len(res2) != 0 {
			t.Fatalf("write with recovery file recreated after checkout = %+v, %v; want empty, %q", res2, err, wantWalReplaced)
		}
		if *parentSyncs != 1 || *afterCommits != 1 {
			t.Fatalf("after refused write: parentSyncs=%d afterCommits=%d, want 1/1", *parentSyncs, *afterCommits)
		}
		assertCachedStatsUnchanged(t, "recreated_after_checkout", s, dbSnap, walSnap)
	})

	t.Run("recreated_after_checkpoint", func(t *testing.T) {
		s, dbPath, parentSyncs, afterCommits := openDurableIdentityFixture(t)
		dbSnap, walSnap := seedCachedDurableWrite(t, s, parentSyncs, afterCommits,
			"c1010101-1111-4111-8111-000000000021", "Ident/c1.flac", 1765800000000000121)
		if err := os.Remove(dbPath + "-wal"); err != nil {
			t.Fatalf("remove -wal: %v", err)
		}
		if err := s.CheckpointDurableHistory(ctx); err != nil {
			t.Fatalf("CheckpointDurableHistory with missing recovery file: %v", err)
		}
		if s.durable.dbStat != dbSnap || !os.SameFile(s.durable.dbStat, dbSnap) {
			t.Errorf("after checkpoint: dbStat changed: got %v, want %v", s.durable.dbStat, dbSnap)
		}
		if s.durable.walStat != walSnap || !os.SameFile(s.durable.walStat, walSnap) {
			t.Errorf("after checkpoint: walStat changed: got %v, want %v", s.durable.walStat, walSnap)
		}
		if err := createEmptyExclusive(dbPath + "-wal"); err != nil {
			t.Fatalf("create empty -wal: %v", err)
		}
		r2 := sampleIdentifiedRow("c1010101-1111-4111-8111-000000000022", "Ident/c2.flac", 1765800000000000122, 13)
		res2, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r2})
		if err == nil || err.Error() != wantWalReplaced || len(res2) != 0 {
			t.Fatalf("write with recovery file recreated after checkpoint = %+v, %v; want empty, %q", res2, err, wantWalReplaced)
		}
		if *parentSyncs != 1 || *afterCommits != 1 {
			t.Fatalf("after refused write: parentSyncs=%d afterCommits=%d, want 1/1", *parentSyncs, *afterCommits)
		}
		assertCachedStatsUnchanged(t, "recreated_after_checkpoint", s, dbSnap, walSnap)
	})

	t.Run("database_replaced", func(t *testing.T) {
		s, dbPath, parentSyncs, afterCommits := openDurableIdentityFixture(t)
		dbSnap, walSnap := seedCachedDurableWrite(t, s, parentSyncs, afterCommits,
			"c1010101-1111-4111-8111-000000000031", "Ident/d1.flac", 1765800000000000131)
		var replaced bool
		var repErr error
		s.durable.hooks.afterBegin = func() error {
			if replaced {
				return nil
			}
			replaced = true
			repErr = replaceFileWithCopy(dbPath)
			return repErr
		}
		r2 := sampleIdentifiedRow("c1010101-1111-4111-8111-000000000032", "Ident/d2.flac", 1765800000000000132, 13)
		res2, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r2})
		if !replaced || repErr != nil {
			t.Fatalf("afterBegin replace db: replaced=%v err=%v", replaced, repErr)
		}
		if err == nil || err.Error() != wantDBReplaced || len(res2) != 0 {
			t.Fatalf("write with replaced database file = %+v, %v; want empty, %q", res2, err, wantDBReplaced)
		}
		if *parentSyncs != 1 || *afterCommits != 1 {
			t.Fatalf("after refused write: parentSyncs=%d afterCommits=%d, want 1/1", *parentSyncs, *afterCommits)
		}
		assertCachedStatsUnchanged(t, "database_replaced", s, dbSnap, walSnap)
	})

	t.Run("checkpoint_recovery_file_replaced", func(t *testing.T) {
		s, dbPath, parentSyncs, afterCommits := openDurableIdentityFixture(t)
		dbSnap, walSnap := seedCachedDurableWrite(t, s, parentSyncs, afterCommits,
			"c1010101-1111-4111-8111-000000000041", "Ident/e1.flac", 1765800000000000141)
		if err := replaceFileBytes(dbPath+"-wal", []byte("replacement-wal")); err != nil {
			t.Fatalf("replace -wal: %v", err)
		}
		if err := s.CheckpointDurableHistory(ctx); err == nil || err.Error() != wantWalReplaced {
			t.Fatalf("checkpoint with replaced recovery file = %v; want %q", err, wantWalReplaced)
		}
		if *parentSyncs != 1 || *afterCommits != 1 {
			t.Fatalf("after refused checkpoint: parentSyncs=%d afterCommits=%d, want 1/1", *parentSyncs, *afterCommits)
		}
		assertCachedStatsUnchanged(t, "checkpoint_recovery_file_replaced", s, dbSnap, walSnap)
	})

	t.Run("checkpoint_database_replaced", func(t *testing.T) {
		s, dbPath, parentSyncs, afterCommits := openDurableIdentityFixture(t)
		dbSnap, walSnap := seedCachedDurableWrite(t, s, parentSyncs, afterCommits,
			"c1010101-1111-4111-8111-000000000051", "Ident/f1.flac", 1765800000000000151)
		if err := replaceFileWithCopy(dbPath); err != nil {
			t.Fatalf("replace db: %v", err)
		}
		if err := s.CheckpointDurableHistory(ctx); err == nil || err.Error() != wantDBReplaced {
			t.Fatalf("checkpoint with replaced database file = %v; want %q", err, wantDBReplaced)
		}
		if *parentSyncs != 1 || *afterCommits != 1 {
			t.Fatalf("after refused checkpoint: parentSyncs=%d afterCommits=%d, want 1/1", *parentSyncs, *afterCommits)
		}
		assertCachedStatsUnchanged(t, "checkpoint_database_replaced", s, dbSnap, walSnap)
	})

	t.Run("latched_after_refusal", func(t *testing.T) {
		s, dbPath, parentSyncs, afterCommits := openDurableIdentityFixture(t)
		r1ID := "c1010101-1111-4111-8111-000000000061"
		dbSnap, walSnap := seedCachedDurableWrite(t, s, parentSyncs, afterCommits, r1ID, "Ident/g1.flac", 1765800000000000161)
		origLink := dbPath + "-wal.orig"
		if err := os.Link(dbPath+"-wal", origLink); err != nil {
			t.Fatalf("hard link -wal: %v", err)
		}
		var replaced bool
		var repErr error
		s.durable.hooks.afterBegin = func() error {
			if replaced {
				return nil
			}
			replaced = true
			repErr = replaceFileBytes(dbPath+"-wal", []byte("replacement-wal"))
			return repErr
		}
		r2 := sampleIdentifiedRow("c1010101-1111-4111-8111-000000000062", "Ident/g2.flac", 1765800000000000162, 13)
		res2, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r2})
		if !replaced || repErr != nil {
			t.Fatalf("afterBegin replace -wal: replaced=%v err=%v", replaced, repErr)
		}
		if err == nil || err.Error() != wantWalReplaced || len(res2) != 0 {
			t.Fatalf("first replaced write = %+v, %v; want empty, %q", res2, err, wantWalReplaced)
		}
		if *parentSyncs != 1 || *afterCommits != 1 {
			t.Fatalf("after first refusal: parentSyncs=%d afterCommits=%d, want 1/1", *parentSyncs, *afterCommits)
		}
		assertCachedStatsUnchanged(t, "latched first", s, dbSnap, walSnap)

		if err := os.Rename(origLink, dbPath+"-wal"); err != nil {
			t.Fatalf("restore original -wal link: %v", err)
		}
		if cur, err := os.Lstat(dbPath + "-wal"); err != nil || !os.SameFile(walSnap, cur) {
			t.Fatalf("restored -wal mismatch: err=%v same=%v", err, err == nil && os.SameFile(walSnap, cur))
		}
		r3 := sampleIdentifiedRow("c1010101-1111-4111-8111-000000000063", "Ident/g3.flac", 1765800000000000163, 14)
		res3, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r3})
		if err == nil || err.Error() != wantWalReplaced || len(res3) != 0 {
			t.Fatalf("write after restoring original recovery file = %+v, %v; want empty, %q", res3, err, wantWalReplaced)
		}
		if *parentSyncs != 1 || *afterCommits != 1 {
			t.Fatalf("after latched write on restored file: parentSyncs=%d afterCommits=%d, want 1/1", *parentSyncs, *afterCommits)
		}
		assertCachedStatsUnchanged(t, "latched restored", s, dbSnap, walSnap)

		discardDurableConn(t, s)
		r4 := sampleIdentifiedRow("c1010101-1111-4111-8111-000000000064", "Ident/g4.flac", 1765800000000000164, 15)
		res4, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r4})
		if err == nil || err.Error() != wantWalReplaced || len(res4) != 0 {
			t.Fatalf("write after writer connection discard = %+v, %v; want empty, %q", res4, err, wantWalReplaced)
		}
		if *parentSyncs != 1 || *afterCommits != 1 {
			t.Fatalf("after latched write post-discard: parentSyncs=%d afterCommits=%d, want 1/1", *parentSyncs, *afterCommits)
		}
		assertCachedStatsUnchanged(t, "latched post-discard", s, dbSnap, walSnap)

		if err := s.CheckpointDurableHistory(ctx); err == nil || err.Error() != wantWalReplaced {
			t.Fatalf("checkpoint on latched store = %v; want %q", err, wantWalReplaced)
		}
		if *parentSyncs != 1 || *afterCommits != 1 {
			t.Fatalf("after latched checkpoint: parentSyncs=%d afterCommits=%d, want 1/1", *parentSyncs, *afterCommits)
		}
		conflict := sampleIdentifiedRow(r1ID, "Ident/g1.flac", 1765800000000000161, 99)
		if res5, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{conflict}); err == nil || err.Error() != wantWalReplaced || len(res5) != 0 {
			t.Fatalf("conflict-only batch on latched store = %+v, %v; want empty, %q", res5, err, wantWalReplaced)
		}
		assertCachedStatsUnchanged(t, "latched final", s, dbSnap, walSnap)
	})

	t.Run("new_connection_database_replaced", func(t *testing.T) {
		s, dbPath, parentSyncs, afterCommits := openDurableIdentityFixture(t)
		dbSnap, walSnap := seedCachedDurableWrite(t, s, parentSyncs, afterCommits,
			"c1010101-1111-4111-8111-000000000071", "Ident/j1.flac", 1765800000000000171)
		discardDurableConn(t, s)
		var replaced bool
		var repErr error
		s.durable.hooks.afterBegin = func() error {
			if replaced {
				return nil
			}
			replaced = true
			repErr = replaceFileWithCopy(dbPath)
			return repErr
		}
		r2 := sampleIdentifiedRow("c1010101-1111-4111-8111-000000000072", "Ident/j2.flac", 1765800000000000172, 13)
		res2, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r2})
		if !replaced || repErr != nil {
			t.Fatalf("afterBegin replace db: replaced=%v err=%v", replaced, repErr)
		}
		if err == nil || err.Error() != wantDBReplaced || len(res2) != 0 {
			t.Fatalf("new-conn write with replaced database file = %+v, %v; want empty, %q", res2, err, wantDBReplaced)
		}
		if *parentSyncs != 1 || *afterCommits != 1 {
			t.Fatalf("after refused new-conn write: parentSyncs=%d afterCommits=%d, want 1/1", *parentSyncs, *afterCommits)
		}
		assertCachedStatsUnchanged(t, "new_connection_database_replaced", s, dbSnap, walSnap)
	})

	t.Run("first_sync_failed_then_replaced", func(t *testing.T) {
		s, dbPath, parentSyncs, afterCommits := openDurableIdentityFixture(t)
		failSync := errors.New("dir sync EIO")
		s.durable.hooks.syncParentDir = func(string) error {
			*parentSyncs++
			return failSync
		}
		r1 := sampleIdentifiedRow("c1010101-1111-4111-8111-000000000081", "Ident/k1.flac", 1765800000000000181, 12)
		res1, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r1})
		if err == nil || err.Error() != wantSyncFailed || len(res1) != 0 {
			t.Fatalf("first write with failed sync = %+v, %v; want empty, %q", res1, err, wantSyncFailed)
		}
		if *parentSyncs != 1 || *afterCommits != 0 {
			t.Fatalf("after failed first write: parentSyncs=%d afterCommits=%d, want 1/0", *parentSyncs, *afterCommits)
		}
		dbSnap, walSnap := s.durable.dbStat, s.durable.walStat
		if err := replaceFileBytes(dbPath+"-wal", []byte("replacement-wal")); err != nil {
			t.Fatalf("replace -wal: %v", err)
		}
		failSync = nil
		r2 := sampleIdentifiedRow("c1010101-1111-4111-8111-000000000082", "Ident/k2.flac", 1765800000000000182, 13)
		res2, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r2})
		if err == nil || err.Error() != wantWalReplaced || len(res2) != 0 {
			t.Fatalf("second write after failed sync and replaced recovery file = %+v, %v; want empty, %q", res2, err, wantWalReplaced)
		}
		if dbSnap == nil || walSnap == nil {
			t.Fatalf("expected identities recorded on failed first sync: dbSnap=%v walSnap=%v", dbSnap, walSnap)
		}
		if *parentSyncs != 1 || *afterCommits != 0 {
			t.Fatalf("after refused second write: parentSyncs=%d afterCommits=%d, want 1/0", *parentSyncs, *afterCommits)
		}
		assertCachedStatsUnchanged(t, "first_sync_failed_then_replaced", s, dbSnap, walSnap)
	})
}

// TestHistoryNewWriterConnectionResync pins that a new durable writer
// connection re-syncs the parent directory and re-records the recovery file's
// identity while retaining the database file's cached identity.
func TestHistoryNewWriterConnectionResync(t *testing.T) {
	ctx := context.Background()

	t.Run("same_recovery_file", func(t *testing.T) {
		s, dbPath, parentSyncs, afterCommits := openDurableIdentityFixture(t)
		dbSnap, walSnap := seedCachedDurableWrite(t, s, parentSyncs, afterCommits,
			"c1010101-1111-4111-8111-000000000091", "Ident/h1.flac", 1765800000000000191)
		discardDurableConn(t, s)
		curWal, err := os.Lstat(dbPath + "-wal")
		if err != nil || !os.SameFile(walSnap, curWal) {
			t.Fatalf("recovery file after discard: err=%v same=%v", err, err == nil && os.SameFile(walSnap, curWal))
		}
		r2 := sampleIdentifiedRow("c1010101-1111-4111-8111-000000000092", "Ident/h2.flac", 1765800000000000192, 13)
		if res2, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r2}); err != nil || len(res2) != 1 {
			t.Fatalf("write on new connection with same recovery file = %+v, %v; want 1 result, nil", res2, err)
		}
		if *parentSyncs != 2 || *afterCommits != 2 {
			t.Fatalf("after new-connection write: parentSyncs=%d afterCommits=%d, want 2/2", *parentSyncs, *afterCommits)
		}
		if !os.SameFile(s.durable.dbStat, dbSnap) || !os.SameFile(s.durable.walStat, curWal) {
			t.Fatalf("unexpected cached identities after new-connection write")
		}
	})

	t.Run("recreated_recovery_file", func(t *testing.T) {
		s, dbPath, parentSyncs, afterCommits := openDurableIdentityFixture(t)
		dbSnap, walSnap := seedCachedDurableWrite(t, s, parentSyncs, afterCommits,
			"c1010101-1111-4111-8111-0000000000a1", "Ident/i1.flac", 1765800000000000201)
		if err := os.Link(dbPath+"-wal", dbPath+"-wal.keep"); err != nil {
			t.Fatalf("hard link -wal: %v", err)
		}
		s.db.SetMaxIdleConns(0)
		s.durable.db.SetMaxIdleConns(0)
		s.db.SetMaxIdleConns(2)
		s.durable.db.SetMaxIdleConns(1)
		if cur, err := os.Lstat(dbPath + "-wal"); err == nil && os.SameFile(walSnap, cur) {
			t.Fatalf("recovery file still same inode after draining idle conns (open: db=%d durable=%d)",
				s.db.Stats().OpenConnections, s.durable.db.Stats().OpenConnections)
		} else if err != nil && !os.IsNotExist(err) {
			t.Fatalf("stat -wal after draining idle conns: %v", err)
		}
		r2 := sampleIdentifiedRow("c1010101-1111-4111-8111-0000000000a2", "Ident/i2.flac", 1765800000000000202, 13)
		if res2, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r2}); err != nil || len(res2) != 1 {
			t.Fatalf("write on new connection with recreated recovery file = %+v, %v; want 1 result, nil", res2, err)
		}
		if *parentSyncs != 2 || *afterCommits != 2 {
			t.Fatalf("after recreated-wal write: parentSyncs=%d afterCommits=%d, want 2/2", *parentSyncs, *afterCommits)
		}
		newWal, err := os.Lstat(dbPath + "-wal")
		if err != nil || os.SameFile(walSnap, newWal) {
			t.Fatalf("expected recreated -wal with new identity: err=%v sameOld=%v", err, err == nil && os.SameFile(walSnap, newWal))
		}
		if s.durable.walStat == nil || !os.SameFile(s.durable.walStat, newWal) || !os.SameFile(s.durable.dbStat, dbSnap) {
			t.Fatalf("cached identities after recreated recovery file: dbSame=%v walSame=%v",
				s.durable.dbStat != nil && os.SameFile(s.durable.dbStat, dbSnap),
				s.durable.walStat != nil && os.SameFile(s.durable.walStat, newWal))
		}
	})
}

const historyCrashHelperRole = "history-crash-helper"

func TestHistoryCrashHelperProcess(t *testing.T) {
	args := flag.Args()
	if len(args) == 0 || args[0] != historyCrashHelperRole {
		t.Skip("history crash helper: run by TestHistoryCrashCuts alone")
	}
	if len(args) != 3 || !slices.Contains([]string{"before-commit", "before-sync", "after-sync", "after-commit"}, args[1]) || !filepath.IsAbs(args[2]) {
		t.Fatalf("usage: %s <cut> <abs-db-path>, got %q", historyCrashHelperRole, args)
	}
	cut, dbPath := args[1], args[2]
	tc := registerTraceVFS(t, dbPath)
	s, err := OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	killSelf := func() { _ = syscall.Kill(os.Getpid(), syscall.SIGKILL) }
	h := &durableHistoryHooks{vfsName: traceVFSName}
	switch cut {
	case "before-commit":
		h.onEnd = func(stmt string) error {
			if stmt == "COMMIT" {
				killSelf()
			}
			return nil
		}
	case "before-sync":
		tc.onSync = func(kind string, before []traceEvent) int32 {
			if kind == "wal" && hasWALCommitFrameWrite(before) {
				killSelf()
			}
			return sqlite3.SQLITE_OK
		}
	case "after-sync":
		tc.afterSy = func(kind string, evs []traceEvent) {
			if kind == "wal" && hasSyncedWALCommitFrame(evs) {
				killSelf()
			}
		}
	case "after-commit":
		h.afterCommit = killSelf
	}
	s.durable.hooks = h
	row := sampleIdentifiedRow("4bf2a3b4-c5d6-4e7f-a608-a2b3c4d5e6f7", "Crash/01.flac", 1765800000000000099, 25.5)
	_, _ = s.InsertIdentifiedHistoryBatch(context.Background(), []IdentifiedHistoryRow{row})
	t.Fatalf("helper did not die at cut %s", cut)
}

// TestHistoryCrashCuts kills a child at four explicit commit/sync boundaries
// and rebuilds DB+WAL from synced VFS writes alone across commit and checkpoint
// cuts, proving crash safety and exact convergence on resend.
func TestHistoryCrashCuts(t *testing.T) {
	ctx := context.Background()
	row := sampleIdentifiedRow("4bf2a3b4-c5d6-4e7f-a608-a2b3c4d5e6f7", "Crash/01.flac", 1765800000000000099, 25.5)

	for _, cut := range []string{"before-commit", "before-sync", "after-sync", "after-commit"} {
		t.Run("kill_"+cut, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "bridge.db")
			openAndClose(t, dbPath)
			cmd := exec.Command(os.Args[0], "-test.run=^TestHistoryCrashHelperProcess$", "-test.count=1", "--", historyCrashHelperRole, cut, dbPath)
			if out, err := cmd.CombinedOutput(); err == nil {
				t.Fatalf("child exited 0 at cut %s:\n%s", cut, out)
			}
			s, err := OpenStore(dbPath)
			if err != nil {
				t.Fatalf("reopen after %s: %v", cut, err)
			}
			defer s.Close()
			rows, err := s.HistoryEventCount(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var evs int64
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM playback_history_identified`).Scan(&evs); err != nil {
				t.Fatal(err)
			}
			if rows != evs {
				t.Fatalf("cut %s torn: rows=%d evidence=%d", cut, rows, evs)
			}
			if (cut == "before-commit" && rows != 0) ||
				(cut == "before-sync" && rows != 0 && rows != 1) ||
				((cut == "after-sync" || cut == "after-commit") && rows != 1) {
				t.Fatalf("cut %s left rows=%d", cut, rows)
			}
			if res, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{row}); err != nil || len(res) != 1 || res[0].Outcome != IdentifiedOutcomeOrdinaryOnly {
				t.Fatalf("resend after %s = %+v, %v", cut, res, err)
			}
			if rows, _ = s.HistoryEventCount(ctx); rows != 1 {
				t.Fatalf("rows after resend (%s) = %d, want 1", cut, rows)
			}
		})
	}

	t.Run("synced_writes_replay_with_checkpoint_cuts", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "bridge.db")
		openAndClose(t, dbPath)
		baseDB, err := os.ReadFile(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		tc := registerTraceVFS(t, dbPath)
		s, err := OpenStore(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		s.durable.hooks = &durableHistoryHooks{vfsName: traceVFSName}
		e1 := sampleIdentifiedRow("4bf2a3b4-c5d6-4e7f-a608-a2b3c4d5e6f7", "Replay/1.flac", 1765800000000000101, 10)
		e2 := sampleIdentifiedRow("5ca3b4c5-d6e7-4f80-b719-b3c4d5e6f708", "Replay/2.flac", 1765800000000000102, 20)
		e3 := sampleIdentifiedRow("6db4c5d6-e7f8-4091-882a-c4d5e6f70819", "Replay/3.flac", 1765800000000000103, 30)
		if _, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{e1}); err != nil {
			t.Fatal(err)
		}
		afterE1 := len(tc.snapshot())
		if _, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{e2}); err != nil {
			t.Fatal(err)
		}
		afterE2 := len(tc.snapshot())
		if err := s.CheckpointDurableHistory(ctx); err != nil {
			t.Fatal(err)
		}
		afterCP := len(tc.snapshot())
		if _, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{e3}); err != nil {
			t.Fatal(err)
		}
		all := tc.snapshot()
		_ = s.Close()

		cuts := []struct {
			name string
			idx  int
			want int64
		}{
			{"before_e1_sync", 0, 0},
			{"after_e1_sync", afterE1, 1},
			{"mid_cp_before_db_sync", 0, 2},
			{"mid_cp_after_db_sync", 0, 2},
			{"after_cp", afterCP, 2},
			{"after_e3_sync", len(all), 3},
		}
		for i := 0; i < afterE1; i++ {
			if all[i].kind == "wal" && all[i].op == "sync" && hasWALCommitFrameWrite(all[:i]) {
				cuts[0].idx = i
				break
			}
		}
		for i := afterE2; i < afterCP; i++ {
			if all[i].kind == "db" && all[i].op == "sync" {
				cuts[2].idx, cuts[3].idx = i, i+1
				break
			}
		}
		if cuts[0].idx == 0 || cuts[2].idx == 0 {
			t.Fatalf("missing sync cut indices: e1=%d cp=%d", cuts[0].idx, cuts[2].idx)
		}

		for _, c := range cuts {
			t.Run(c.name, func(t *testing.T) {
				dbBytes, walBytes := replaySyncedOnly(baseDB, all[:c.idx])
				rp := filepath.Join(t.TempDir(), "bridge.db")
				if err := os.WriteFile(rp, dbBytes, 0o644); err != nil {
					t.Fatal(err)
				}
				if len(walBytes) > 0 {
					if err := os.WriteFile(rp+"-wal", walBytes, 0o644); err != nil {
						t.Fatal(err)
					}
				}
				rs, err := OpenStore(rp)
				if err != nil {
					t.Fatalf("open replayed (%s): %v", c.name, err)
				}
				defer rs.Close()
				rows, err := rs.HistoryEventCount(ctx)
				if err != nil {
					t.Fatal(err)
				}
				var evs int64
				if err := rs.db.QueryRow(`SELECT COUNT(*) FROM playback_history_identified`).Scan(&evs); err != nil {
					t.Fatal(err)
				}
				if rows != evs || rows != c.want {
					t.Fatalf("replayed %s: rows=%d evs=%d, want %d", c.name, rows, evs, c.want)
				}
				if res, err := rs.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{e1, e2, e3}); err != nil || len(res) != 3 {
					t.Fatalf("resend after %s: %+v, %v", c.name, res, err)
				}
				if n, _ := rs.HistoryEventCount(ctx); n != 3 {
					t.Fatalf("converged rows after %s = %d, want 3", c.name, n)
				}
			})
		}
	})
}

func replaySyncedOnly(baseDB []byte, events []traceEvent) (dbOut, walOut []byte) {
	lastSync := map[string]int{"db": -1, "wal": -1}
	for i, ev := range events {
		if ev.errRC == sqlite3.SQLITE_OK && ev.op == "sync" {
			lastSync[ev.kind] = i
		}
	}
	dbOut = append([]byte(nil), baseDB...)
	apply := func(buf *[]byte, ev traceEvent) {
		if ev.op == "write" {
			if end := int(ev.offset) + len(ev.data); end > len(*buf) {
				grown := make([]byte, end)
				copy(grown, *buf)
				*buf = grown
			}
			copy((*buf)[ev.offset:], ev.data)
		} else if ev.op == "truncate" && int(ev.size) < len(*buf) {
			*buf = (*buf)[:ev.size]
		}
	}
	for i, ev := range events {
		if ev.errRC != sqlite3.SQLITE_OK || i > lastSync[ev.kind] {
			continue
		}
		if ev.kind == "db" {
			apply(&dbOut, ev)
		} else if ev.kind == "wal" {
			apply(&walOut, ev)
		}
	}
	return dbOut, walOut
}
