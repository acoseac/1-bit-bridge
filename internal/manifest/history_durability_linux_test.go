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

	"github.com/acoseac/1-bit-bridge/internal/dsn"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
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
	traceOpenCounts   = map[string]int{}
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

func traceOpenCount(path string) int {
	clean := filepath.Clean(path)
	traceMu.Lock()
	defer traceMu.Unlock()
	return traceOpenCounts[clean]
}

func traceVFSOpen(tls *libc.TLS, _ uintptr, zName, pFile uintptr, flags int32, pOutFlags uintptr) int32 {
	if zName != 0 {
		clean := filepath.Clean(libc.GoString(zName))
		traceMu.Lock()
		traceOpenCounts[clean]++
		traceMu.Unlock()
	}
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

func drainStorePools(s *Store) {
	s.db.SetMaxIdleConns(0)
	s.db.SetMaxIdleConns(2)
	if s.durable.db != nil {
		s.durable.db.SetMaxIdleConns(0)
		s.durable.db.SetMaxIdleConns(1)
	}
}

// TestHistoryCheckoutIdentityBinding pins provisional first-connection and
// recycled-connection file identity binding, retention across failed first
// transactions on a reused marked connection, and retention across
// conflict-only batches and missing-recovery-file checkpoints.
func TestHistoryCheckoutIdentityBinding(t *testing.T) {
	const (
		wantWalReplaced = "durable history recovery file replaced"
		wantDBReplaced  = "durable history database file replaced"
	)
	ctx := context.Background()

	t.Run("first_write_recovery_file_replaced", func(t *testing.T) {
		s, dbPath, parentSyncs, afterCommits := openDurableIdentityFixture(t)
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
		r1 := sampleIdentifiedRow("c2010101-1111-4111-8111-000000000001", "Bind/first-wal.flac", 1765800000000000301, 11)
		res, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r1})
		if !replaced || repErr != nil {
			t.Fatalf("afterBegin replace -wal: replaced=%v err=%v", replaced, repErr)
		}
		if err == nil || err.Error() != wantWalReplaced || len(res) != 0 {
			t.Fatalf("first write with replaced recovery file = %+v, %v; want empty, %q", res, err, wantWalReplaced)
		}
		if *parentSyncs != 0 || *afterCommits != 0 || s.durable.dbStat != nil || s.durable.walStat != nil {
			t.Fatalf("state after refusal: syncs=%d commits=%d dbStat=%v walStat=%v", *parentSyncs, *afterCommits, s.durable.dbStat, s.durable.walStat)
		}
		if s.durable.latchedErr == nil || s.durable.latchedErr.Error() != wantWalReplaced {
			t.Fatalf("latchedErr = %v, want %q", s.durable.latchedErr, wantWalReplaced)
		}
	})

	t.Run("recycled_writer_discard_only", func(t *testing.T) {
		s, dbPath, parentSyncs, afterCommits := openDurableIdentityFixture(t)
		dbSnap, walSnap := seedCachedDurableWrite(t, s, parentSyncs, afterCommits,
			"c2010101-1111-4111-8111-000000000011", "Bind/rec-d1.flac", 1765800000000000311)
		discardDurableConn(t, s)
		if cur, err := os.Lstat(dbPath + "-wal"); err != nil || !os.SameFile(walSnap, cur) {
			t.Fatalf("original WAL missing after discard: err=%v same=%v", err, err == nil && os.SameFile(walSnap, cur))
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
		r2 := sampleIdentifiedRow("c2010101-1111-4111-8111-000000000012", "Bind/rec-d2.flac", 1765800000000000312, 12)
		res, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r2})
		if !replaced || repErr != nil {
			t.Fatalf("afterBegin replace -wal: replaced=%v err=%v", replaced, repErr)
		}
		if err == nil || err.Error() != wantWalReplaced || len(res) != 0 {
			t.Fatalf("recycled write = %+v, %v; want empty, %q", res, err, wantWalReplaced)
		}
		if *parentSyncs != 1 || *afterCommits != 1 {
			t.Fatalf("counters after refusal: syncs=%d commits=%d, want 1/1", *parentSyncs, *afterCommits)
		}
		assertCachedStatsUnchanged(t, "recycled_writer_discard_only", s, dbSnap, walSnap)
	})

	t.Run("recycled_writer_clean_recreation", func(t *testing.T) {
		s, dbPath, parentSyncs, afterCommits := openDurableIdentityFixture(t)
		dbSnap, walSnap := seedCachedDurableWrite(t, s, parentSyncs, afterCommits,
			"c2010101-1111-4111-8111-000000000021", "Bind/rec-c1.flac", 1765800000000000321)
		if err := os.Link(dbPath+"-wal", dbPath+"-wal.keep"); err != nil {
			t.Fatal(err)
		}
		drainStorePools(s)
		if _, err := os.Lstat(dbPath + "-wal"); !os.IsNotExist(err) {
			t.Fatalf("expected -wal absent after draining pools, got %v", err)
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
		r2 := sampleIdentifiedRow("c2010101-1111-4111-8111-000000000022", "Bind/rec-c2.flac", 1765800000000000322, 12)
		res, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r2})
		if !replaced || repErr != nil {
			t.Fatalf("afterBegin replace -wal: replaced=%v err=%v", replaced, repErr)
		}
		if err == nil || err.Error() != wantWalReplaced || len(res) != 0 {
			t.Fatalf("clean-recreation write = %+v, %v; want empty, %q", res, err, wantWalReplaced)
		}
		if *parentSyncs != 1 || *afterCommits != 1 {
			t.Fatalf("counters after refusal: syncs=%d commits=%d, want 1/1", *parentSyncs, *afterCommits)
		}
		assertCachedStatsUnchanged(t, "recycled_writer_clean_recreation", s, dbSnap, walSnap)
	})

	t.Run("first_write_database_replaced", func(t *testing.T) {
		s, dbPath, parentSyncs, afterCommits := openDurableIdentityFixture(t)
		repPath := filepath.Join(filepath.Dir(dbPath), "replacement.db")
		openAndClose(t, repPath)
		var replaced bool
		var repErr error
		s.durable.hooks.afterBegin = func() error {
			if replaced {
				return nil
			}
			replaced = true
			repErr = os.Rename(repPath, dbPath)
			return repErr
		}
		r1 := sampleIdentifiedRow("c2010101-1111-4111-8111-000000000031", "Bind/first-db.flac", 1765800000000000331, 13)
		res, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r1})
		if !replaced || repErr != nil {
			t.Fatalf("afterBegin replace db: replaced=%v err=%v", replaced, repErr)
		}
		if err == nil || err.Error() != wantDBReplaced || len(res) != 0 {
			t.Fatalf("first write with replaced db = %+v, %v; want empty, %q", res, err, wantDBReplaced)
		}
		if *parentSyncs != 0 || *afterCommits != 0 || s.durable.dbStat != nil || s.durable.walStat != nil {
			t.Fatalf("state after refusal: syncs=%d commits=%d dbStat=%v walStat=%v", *parentSyncs, *afterCommits, s.durable.dbStat, s.durable.walStat)
		}
		if cpErr := s.CheckpointDurableHistory(ctx); cpErr == nil || cpErr.Error() != wantDBReplaced {
			t.Fatalf("subsequent checkpoint = %v; want %q", cpErr, wantDBReplaced)
		}
	})

	t.Run("conflict_then_missing_recovery_checkpoint", func(t *testing.T) {
		s, dbPath, parentSyncs, afterCommits := openDurableIdentityFixture(t)
		r1ID := "c2010101-1111-4111-8111-000000000041"
		dbSnap, walSnap := seedCachedDurableWrite(t, s, parentSyncs, afterCommits, r1ID, "Bind/conf1.flac", 1765800000000000341)
		discardDurableConn(t, s)

		conflict := sampleIdentifiedRow(r1ID, "Bind/conf1.flac", 1765800000000000341, 99)
		if resC, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{conflict}); err != nil || len(resC) != 1 || resC[0].Outcome != IdentifiedOutcomeIDConflict {
			t.Fatalf("conflict-only batch = %+v, %v; want id_conflict", resC, err)
		}
		if err := os.Remove(dbPath + "-wal"); err != nil {
			t.Fatal(err)
		}
		if err := s.CheckpointDurableHistory(ctx); err != nil {
			t.Fatalf("checkpoint with missing WAL: %v", err)
		}
		if err := createEmptyExclusive(dbPath + "-wal"); err != nil {
			t.Fatal(err)
		}
		var afterBeginCalls int
		s.durable.hooks.afterBegin = func() error { afterBeginCalls++; return nil }
		r2 := sampleIdentifiedRow("c2010101-1111-4111-8111-000000000042", "Bind/conf2.flac", 1765800000000000342, 14)
		res2, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r2})
		if err == nil || err.Error() != wantWalReplaced || len(res2) != 0 {
			t.Fatalf("insert after conflict + missing checkpoint + substitute = %+v, %v; want empty, %q", res2, err, wantWalReplaced)
		}
		if afterBeginCalls != 0 {
			t.Fatalf("afterBeginCalls=%d, want 0", afterBeginCalls)
		}
		assertCachedStatsUnchanged(t, "conflict_then_missing_recovery_checkpoint", s, dbSnap, walSnap)
	})

	for _, failKind := range []string{"landed_begin_cancel", "trigger_abort"} {
		for _, mode := range []string{"unchanged", "wal_insert", "wal_checkpoint", "db_insert", "db_checkpoint"} {
			t.Run("failed_first_tx/"+failKind+"/"+mode, func(t *testing.T) {
				s, dbPath, _, _ := openDurableIdentityFixture(t)
				repPath := filepath.Join(filepath.Dir(dbPath), "replacement.db")
				if strings.HasPrefix(mode, "db_") {
					openAndClose(t, repPath)
				}
				txCtx, cancel := context.WithCancel(ctx)
				defer cancel()
				if failKind == "trigger_abort" {
					if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER test_abort_first BEFORE INSERT ON playback_history BEGIN SELECT RAISE(ABORT,'abort'); END`); err != nil {
						t.Fatal(err)
					}
				} else {
					s.durable.hooks.afterBegin = func() error { cancel(); return nil }
				}
				r1 := sampleIdentifiedRow("c2010101-1111-4111-8111-000000000051", "Bind/fail1.flac", 1765800000000000351, 10)
				if res, err := s.InsertIdentifiedHistoryBatch(txCtx, []IdentifiedHistoryRow{r1}); err == nil || len(res) != 0 {
					t.Fatalf("first tx succeeded unexpectedly: %+v, %v", res, err)
				}
				if s.durable.dbStat != nil || s.durable.walStat != nil || s.durable.db.Stats().OpenConnections != 1 {
					t.Fatalf("post-failed-first-tx state: dbStat=%v walStat=%v open=%d", s.durable.dbStat, s.durable.walStat, s.durable.db.Stats().OpenConnections)
				}
				if failKind == "trigger_abort" {
					if _, err := s.db.ExecContext(ctx, `DROP TRIGGER test_abort_first`); err != nil {
						t.Fatal(err)
					}
				}
				var marked, begins int
				s.durable.hooks.onConn = func(c *sql.Conn) {
					_ = c.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_temp_master WHERE type='table' AND name='_bridge_durable_writer_conn'`).Scan(&marked)
				}
				s.durable.hooks.afterBegin = func() error { begins++; return nil }

				wantErr := ""
				switch {
				case strings.HasPrefix(mode, "wal_"):
					wantErr = wantWalReplaced
					if err := replaceFileBytes(dbPath+"-wal", []byte("replacement-wal")); err != nil {
						t.Fatal(err)
					}
				case strings.HasPrefix(mode, "db_"):
					wantErr = wantDBReplaced
					if err := os.Rename(repPath, dbPath); err != nil {
						t.Fatal(err)
					}
				}

				var res []IdentifiedHistoryResult
				var err error
				if strings.HasSuffix(mode, "_checkpoint") {
					err = s.CheckpointDurableHistory(ctx)
				} else {
					r2 := sampleIdentifiedRow("c2010101-1111-4111-8111-000000000052", "Bind/fail2.flac", 1765800000000000352, 11)
					res, err = s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r2})
				}
				if marked != 1 {
					t.Fatalf("expected reused marked connection, marked=%d", marked)
				}
				if wantErr == "" {
					if err != nil || len(res) != 1 {
						t.Fatalf("unchanged second call = %+v, %v; want 1 result, nil", res, err)
					}
				} else if err == nil || err.Error() != wantErr || len(res) != 0 || begins != 0 {
					t.Fatalf("substituted second call = %+v, %v (begins=%d); want empty, %q, begins=0", res, err, begins, wantErr)
				}
			})
		}
	}
}

// TestHistoryDirectoryBarrierAfterAbsence pins that observed absence of the
// recovery file at checkout, at missing-file checkpoint, or at checkpoint final
// inspection requires a fresh checked parent-directory sync once the original
// file returns, retaining the obligation across sync failures and clearing it
// only after a successful sync with the recovery file present.
func TestHistoryDirectoryBarrierAfterAbsence(t *testing.T) {
	const wantSyncFailed = "durable history parent directory sync failed"
	ctx := context.Background()

	verifyRetryAndSteady := func(t *testing.T, s *Store, parentSyncs, afterCommits *int, failSync *error, wantSyncsBeforeRetry, wantCommitsBeforeRetry int, retryRow, steadyRow IdentifiedHistoryRow) {
		t.Helper()
		*failSync = nil
		resRetry, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{retryRow})
		if err != nil || len(resRetry) != 1 || resRetry[0].Outcome != IdentifiedOutcomeOrdinaryOnly {
			t.Fatalf("identical retry = %+v, %v; want 1 ordinary_only result", resRetry, err)
		}
		if *parentSyncs != wantSyncsBeforeRetry+1 || *afterCommits != wantCommitsBeforeRetry+1 {
			t.Fatalf("after retry: syncs=%d (want %d) commits=%d (want %d)",
				*parentSyncs, wantSyncsBeforeRetry+1, *afterCommits, wantCommitsBeforeRetry+1)
		}
		resSteady, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{steadyRow})
		if err != nil || len(resSteady) != 1 || resSteady[0].Outcome != IdentifiedOutcomeOrdinaryOnly {
			t.Fatalf("steady write = %+v, %v; want 1 ordinary_only result", resSteady, err)
		}
		if *parentSyncs != wantSyncsBeforeRetry+1 || *afterCommits != wantCommitsBeforeRetry+2 {
			t.Fatalf("after steady write: syncs=%d (want %d) commits=%d (want %d)",
				*parentSyncs, wantSyncsBeforeRetry+1, *afterCommits, wantCommitsBeforeRetry+2)
		}
	}

	t.Run("restored_after_failed_first_sync", func(t *testing.T) {
		s, dbPath, parentSyncs, afterCommits := openDurableIdentityFixture(t)
		failSync := errors.New("dir sync EIO")
		s.durable.hooks.syncParentDir = func(p string) error {
			*parentSyncs++
			if failSync != nil {
				return failSync
			}
			return fsutil.SyncParentDir(p)
		}

		r1 := sampleIdentifiedRow("c2020202-1111-4111-8111-000000000001", "Abs/f1.flac", 1765800000000000401, 11)
		if res, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r1}); err == nil || err.Error() != wantSyncFailed || len(res) != 0 {
			t.Fatalf("first write with failed sync = %+v, %v; want %q", res, err, wantSyncFailed)
		}
		origWal := s.durable.walStat
		aside := dbPath + "-wal.aside"
		if err := os.Rename(dbPath+"-wal", aside); err != nil {
			t.Fatal(err)
		}
		failSync = nil
		if err := s.CheckpointDurableHistory(ctx); err != nil {
			t.Fatalf("missing-WAL checkpoint: %v", err)
		}
		syncsAfterCP := *parentSyncs
		if err := os.Rename(aside, dbPath+"-wal"); err != nil {
			t.Fatal(err)
		}
		if cur, err := os.Lstat(dbPath + "-wal"); err != nil || !os.SameFile(origWal, cur) {
			t.Fatalf("restored WAL not SameFile: err=%v same=%v", err, err == nil && os.SameFile(origWal, cur))
		}
		failSync = errors.New("dir sync EIO 2")
		r2 := sampleIdentifiedRow("c2020202-1111-4111-8111-000000000002", "Abs/f2.flac", 1765800000000000402, 12)
		if res2, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r2}); err == nil || err.Error() != wantSyncFailed || len(res2) != 0 {
			t.Fatalf("write after restoring original inode = %+v, %v; want empty, %q", res2, err, wantSyncFailed)
		}
		if *parentSyncs != syncsAfterCP+1 || *afterCommits != 0 {
			t.Fatalf("syncs=%d (want %d) commits=%d (want 0)", *parentSyncs, syncsAfterCP+1, *afterCommits)
		}
		r3 := sampleIdentifiedRow("c2020202-1111-4111-8111-000000000003", "Abs/f3.flac", 1765800000000000403, 13)
		verifyRetryAndSteady(t, s, parentSyncs, afterCommits, &failSync, *parentSyncs, *afterCommits, r2, r3)
	})

	t.Run("restored_after_successful_seed", func(t *testing.T) {
		s, dbPath, parentSyncs, afterCommits := openDurableIdentityFixture(t)
		var failSync error
		s.durable.hooks.syncParentDir = func(p string) error {
			*parentSyncs++
			if failSync != nil {
				return failSync
			}
			return fsutil.SyncParentDir(p)
		}
		_, origWal := seedCachedDurableWrite(t, s, parentSyncs, afterCommits,
			"c2020202-1111-4111-8111-000000000011", "Abs/s1.flac", 1765800000000000411)
		aside := dbPath + "-wal.aside"
		if err := os.Rename(dbPath+"-wal", aside); err != nil {
			t.Fatal(err)
		}
		if err := s.CheckpointDurableHistory(ctx); err != nil {
			t.Fatalf("missing-WAL checkpoint: %v", err)
		}
		syncsAfterCP := *parentSyncs
		if err := os.Rename(aside, dbPath+"-wal"); err != nil {
			t.Fatal(err)
		}
		if cur, err := os.Lstat(dbPath + "-wal"); err != nil || !os.SameFile(origWal, cur) {
			t.Fatalf("restored WAL not SameFile: err=%v same=%v", err, err == nil && os.SameFile(origWal, cur))
		}
		failSync = errors.New("dir sync EIO")
		r2 := sampleIdentifiedRow("c2020202-1111-4111-8111-000000000012", "Abs/s2.flac", 1765800000000000412, 12)
		if res2, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r2}); err == nil || err.Error() != wantSyncFailed || len(res2) != 0 {
			t.Fatalf("write after restoring original inode = %+v, %v; want empty, %q", res2, err, wantSyncFailed)
		}
		if *parentSyncs != syncsAfterCP+1 || *afterCommits != 1 {
			t.Fatalf("syncs=%d (want %d) commits=%d (want 1)", *parentSyncs, syncsAfterCP+1, *afterCommits)
		}
		r3 := sampleIdentifiedRow("c2020202-1111-4111-8111-000000000013", "Abs/s3.flac", 1765800000000000413, 13)
		verifyRetryAndSteady(t, s, parentSyncs, afterCommits, &failSync, *parentSyncs, *afterCommits, r2, r3)
	})

	t.Run("absence_at_checkout_only", func(t *testing.T) {
		s, dbPath, parentSyncs, afterCommits := openDurableIdentityFixture(t)
		var failSync error
		s.durable.hooks.syncParentDir = func(p string) error {
			*parentSyncs++
			if failSync != nil {
				return failSync
			}
			return fsutil.SyncParentDir(p)
		}
		_, origWal := seedCachedDurableWrite(t, s, parentSyncs, afterCommits,
			"c2020202-1111-4111-8111-000000000021", "Abs/g1.flac", 1765800000000000421)
		aside := dbPath + "-wal.aside"
		if err := os.Rename(dbPath+"-wal", aside); err != nil {
			t.Fatal(err)
		}
		var restored bool
		s.durable.hooks.afterBegin = func() error {
			if restored {
				return nil
			}
			restored = true
			return os.Rename(aside, dbPath+"-wal")
		}
		failSync = errors.New("dir sync EIO")
		r2 := sampleIdentifiedRow("c2020202-1111-4111-8111-000000000022", "Abs/g2.flac", 1765800000000000422, 12)
		if res2, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r2}); err == nil || err.Error() != wantSyncFailed || len(res2) != 0 {
			t.Fatalf("write after checkout-only absence = %+v, %v; want empty, %q", res2, err, wantSyncFailed)
		}
		if !restored || *parentSyncs != 2 || *afterCommits != 1 {
			t.Fatalf("after failed write: restored=%v syncs=%d commits=%d", restored, *parentSyncs, *afterCommits)
		}
		if cur, err := os.Lstat(dbPath + "-wal"); err != nil || !os.SameFile(origWal, cur) {
			t.Fatalf("restored WAL not SameFile: err=%v same=%v", err, err == nil && os.SameFile(origWal, cur))
		}
		s.durable.hooks.afterBegin = nil
		r3 := sampleIdentifiedRow("c2020202-1111-4111-8111-000000000023", "Abs/g3.flac", 1765800000000000423, 13)
		verifyRetryAndSteady(t, s, parentSyncs, afterCommits, &failSync, *parentSyncs, *afterCommits, r2, r3)
	})

	t.Run("absence_at_checkpoint_final_check", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "bridge.db")
		tc := registerTraceVFS(t, dbPath)
		s, err := OpenStore(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		var parentSyncs, afterCommits int
		var failSync error
		s.durable.hooks = &durableHistoryHooks{
			vfsName: traceVFSName,
			syncParentDir: func(p string) error {
				parentSyncs++
				if failSync != nil {
					return failSync
				}
				return fsutil.SyncParentDir(p)
			},
			afterCommit: func() { afterCommits++ },
		}
		_, origWal := seedCachedDurableWrite(t, s, &parentSyncs, &afterCommits,
			"c2020202-1111-4111-8111-000000000031", "Abs/g2a.flac", 1765800000000000431)
		aside := dbPath + "-wal.aside"
		var checkoutSawOrig, renamedInAfterSy bool
		s.durable.hooks.onConn = func(*sql.Conn) {
			cur, lerr := os.Lstat(dbPath + "-wal")
			checkoutSawOrig = lerr == nil && os.SameFile(origWal, cur)
		}
		tc.mu.Lock()
		tc.afterSy = func(kind string, _ []traceEvent) {
			if kind == "db" && !renamedInAfterSy {
				renamedInAfterSy = true
				_ = os.Rename(dbPath+"-wal", aside)
			}
		}
		tc.mu.Unlock()
		if err := s.CheckpointDurableHistory(ctx); err != nil {
			t.Fatalf("CheckpointDurableHistory: %v", err)
		}
		tc.mu.Lock()
		tc.afterSy = nil
		tc.mu.Unlock()
		s.durable.hooks.onConn = nil
		if !checkoutSawOrig || !renamedInAfterSy {
			t.Fatalf("preconditions: checkoutSawOrig=%v renamedInAfterSy=%v", checkoutSawOrig, renamedInAfterSy)
		}
		if err := os.Rename(aside, dbPath+"-wal"); err != nil {
			t.Fatal(err)
		}
		if cur, err := os.Lstat(dbPath + "-wal"); err != nil || !os.SameFile(origWal, cur) {
			t.Fatalf("restored WAL not SameFile: err=%v same=%v", err, err == nil && os.SameFile(origWal, cur))
		}
		syncsBefore := parentSyncs
		failSync = errors.New("dir sync EIO")
		r2 := sampleIdentifiedRow("c2020202-1111-4111-8111-000000000032", "Abs/g2b.flac", 1765800000000000432, 12)
		if res2, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r2}); err == nil || err.Error() != wantSyncFailed || len(res2) != 0 {
			t.Fatalf("write after final-checkpoint-only absence = %+v, %v; want empty, %q", res2, err, wantSyncFailed)
		}
		if parentSyncs != syncsBefore+1 || afterCommits != 1 {
			t.Fatalf("syncs=%d (want %d) commits=%d (want 1)", parentSyncs, syncsBefore+1, afterCommits)
		}
		r3 := sampleIdentifiedRow("c2020202-1111-4111-8111-000000000033", "Abs/g2c.flac", 1765800000000000433, 13)
		verifyRetryAndSteady(t, s, &parentSyncs, &afterCommits, &failSync, parentSyncs, afterCommits, r2, r3)
	})
}

// TestHistoryPreAcquisitionDatabaseCheck pins that an established database
// identity mismatch refuses both InsertIdentifiedHistoryBatch and
// CheckpointDurableHistory before opening the durable pool or acquiring a
// connection, with zero cumulative trace xOpen attempts.
func TestHistoryPreAcquisitionDatabaseCheck(t *testing.T) {
	const wantDBReplaced = "durable history database file replaced"
	ctx := context.Background()

	t.Run("positive_control_open_attempts", func(t *testing.T) {
		dir := t.TempDir()
		probePath := filepath.Join(dir, "probe.db")
		openAndClose(t, probePath)
		_ = registerTraceVFS(t, probePath)
		preDB, preWAL := traceOpenCount(probePath), traceOpenCount(probePath+"-wal")
		db, err := sql.Open("sqlite", dsn.File(probePath, "mode=rw&_pragma=journal_mode(WAL)&vfs="+traceVFSName))
		if err != nil {
			t.Fatal(err)
		}
		if err := db.PingContext(ctx); err != nil {
			_ = db.Close()
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		if traceOpenCount(probePath)-preDB < 1 || traceOpenCount(probePath+"-wal")-preWAL < 1 {
			t.Fatalf("positive control open deltas: db=%d wal=%d, want >=1 each",
				traceOpenCount(probePath)-preDB, traceOpenCount(probePath+"-wal")-preWAL)
		}
	})

	for _, isCheckpoint := range []bool{false, true} {
		name := "insert_refused_before_open"
		if isCheckpoint {
			name = "checkpoint_refused_before_open"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			dbPath := filepath.Join(dir, "bridge.db")
			repPath := filepath.Join(dir, "replacement.db")
			openAndClose(t, repPath)

			_ = registerTraceVFS(t, dbPath)
			s, err := OpenStore(dbPath)
			if err != nil {
				t.Fatal(err)
			}
			var closed bool
			t.Cleanup(func() {
				if !closed {
					_ = s.Close()
				}
			})
			var parentSyncs, afterCommits int
			s.durable.hooks = &durableHistoryHooks{
				vfsName:       traceVFSName,
				syncParentDir: func(p string) error { parentSyncs++; return fsutil.SyncParentDir(p) },
				afterCommit:   func() { afterCommits++ },
			}
			dbSnap, _ := seedCachedDurableWrite(t, s, &parentSyncs, &afterCommits,
				"c2030303-1111-4111-8111-000000000001", "PreAcq/1.flac", 1765800000000000501)
			if err := s.CheckpointDurableHistory(ctx); err != nil {
				t.Fatal(err)
			}
			discardDurableConn(t, s)
			drainStorePools(s)
			if _, err := os.Lstat(dbPath + "-wal"); !os.IsNotExist(err) {
				t.Fatalf("expected -wal absent after drain, got %v", err)
			}
			if err := os.Rename(repPath, dbPath); err != nil {
				t.Fatal(err)
			}
			if cur, err := os.Lstat(dbPath); err != nil || os.SameFile(dbSnap, cur) {
				t.Fatalf("replacement DB must have different inode: err=%v same=%v", err, err == nil && os.SameFile(dbSnap, cur))
			}

			var onConnCalls, afterBeginCalls int
			s.durable.hooks.onConn = func(*sql.Conn) { onConnCalls++ }
			s.durable.hooks.afterBegin = func() error { afterBeginCalls++; return nil }
			preDBOpens, preWALOpens := traceOpenCount(dbPath), traceOpenCount(dbPath+"-wal")

			r2 := sampleIdentifiedRow("c2030303-1111-4111-8111-000000000002", "PreAcq/2-never-written.flac", 1765800000000000502, 15)
			var res []IdentifiedHistoryResult
			if isCheckpoint {
				err = s.CheckpointDurableHistory(ctx)
			} else {
				res, err = s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r2})
			}
			if err == nil || err.Error() != wantDBReplaced || len(res) != 0 {
				t.Fatalf("pre-acquisition check = %+v, %v; want empty, %q", res, err, wantDBReplaced)
			}
			if onConnCalls != 0 || afterBeginCalls != 0 || traceOpenCount(dbPath) != preDBOpens || traceOpenCount(dbPath+"-wal") != preWALOpens {
				t.Fatalf("unexpected open attempts: onConn=%d afterBegin=%d dbOpens=%d walOpens=%d",
					onConnCalls, afterBeginCalls, traceOpenCount(dbPath)-preDBOpens, traceOpenCount(dbPath+"-wal")-preWALOpens)
			}
			if s.durable.latchedErr == nil || s.durable.latchedErr.Error() != wantDBReplaced {
				t.Fatalf("latchedErr = %v, want %q", s.durable.latchedErr, wantDBReplaced)
			}
			_ = s.Close()
			closed = true

			rs, err := OpenStore(dbPath)
			if err != nil {
				t.Fatalf("reopen replacement DB: %v", err)
			}
			defer rs.Close()
			var histCount, evCount int
			if err := rs.db.QueryRow(`SELECT COUNT(*) FROM playback_history WHERE path = ?`, r2.Path).Scan(&histCount); err != nil {
				t.Fatal(err)
			}
			if err := rs.db.QueryRow(`SELECT COUNT(*) FROM playback_history_identified WHERE source_incarnation = ? AND history_event_id = ?`,
				r2.SourceIncarnation, r2.HistoryEventID).Scan(&evCount); err != nil {
				t.Fatal(err)
			}
			if histCount != 0 || evCount != 0 {
				t.Fatalf("replacement DB mutated: hist=%d ev=%d", histCount, evCount)
			}
		})
	}
}

// TestHistoryPreMutationCheckoutCheck pins post-marker pre-mutation identity
// verification on checkpoints, warm writes, recycled writes, first checkouts
// (database, pre-existing recovery file, newly created recovery file), and
// unbound new-connection missing recovery files.
func TestHistoryPreMutationCheckoutCheck(t *testing.T) {
	const (
		wantWalReplaced = "durable history recovery file replaced"
		wantDBReplaced  = "durable history database file replaced"
		wantWalMissing  = "durable history recovery file missing"
	)
	ctx := context.Background()

	countCheckpointMutations := func(evs []traceEvent) (dbWrites, walTruncs int) {
		for _, ev := range evs {
			if ev.errRC == sqlite3.SQLITE_OK && ev.kind == "db" && ev.op == "write" {
				dbWrites++
			}
			if ev.errRC == sqlite3.SQLITE_OK && ev.kind == "wal" && ev.op == "truncate" {
				walTruncs++
			}
		}
		return dbWrites, walTruncs
	}

	t.Run("checkpoint_database_replaced_on_conn", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "bridge.db")
		repPath := filepath.Join(dir, "replacement.db")
		openAndClose(t, repPath)
		tc := registerTraceVFS(t, dbPath)
		s, err := OpenStore(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		var parentSyncs, afterCommits int
		s.durable.hooks = &durableHistoryHooks{
			vfsName:       traceVFSName,
			syncParentDir: func(p string) error { parentSyncs++; return fsutil.SyncParentDir(p) },
			afterCommit:   func() { afterCommits++ },
		}
		seedCachedDurableWrite(t, s, &parentSyncs, &afterCommits,
			"c2040404-1111-4111-8111-000000000001", "PreMut/cpdb.flac", 1765800000000000601)
		tc.reset()
		var replaced bool
		s.durable.hooks.onConn = func(*sql.Conn) {
			if !replaced {
				replaced = true
				_ = os.Rename(repPath, dbPath)
			}
		}
		err = s.CheckpointDurableHistory(ctx)
		dbWrites, walTruncs := countCheckpointMutations(tc.snapshot())
		if err == nil || err.Error() != wantDBReplaced {
			t.Fatalf("checkpoint err=%v, want %q", err, wantDBReplaced)
		}
		if dbWrites != 0 || walTruncs != 0 {
			t.Fatalf("checkpoint mutated before refusal: dbWrites=%d walTruncs=%d", dbWrites, walTruncs)
		}
	})

	t.Run("checkpoint_recovery_file_replaced_on_conn", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "bridge.db")
		tc := registerTraceVFS(t, dbPath)
		s, err := OpenStore(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		var parentSyncs, afterCommits int
		s.durable.hooks = &durableHistoryHooks{
			vfsName:       traceVFSName,
			syncParentDir: func(p string) error { parentSyncs++; return fsutil.SyncParentDir(p) },
			afterCommit:   func() { afterCommits++ },
		}
		seedCachedDurableWrite(t, s, &parentSyncs, &afterCommits,
			"c2040404-1111-4111-8111-000000000011", "PreMut/cpwal.flac", 1765800000000000611)
		tc.reset()
		var replaced bool
		s.durable.hooks.onConn = func(*sql.Conn) {
			if !replaced {
				replaced = true
				_ = replaceFileBytes(dbPath+"-wal", []byte("replacement-wal"))
			}
		}
		err = s.CheckpointDurableHistory(ctx)
		dbWrites, walTruncs := countCheckpointMutations(tc.snapshot())
		if err == nil || err.Error() != wantWalReplaced {
			t.Fatalf("checkpoint err=%v, want %q", err, wantWalReplaced)
		}
		if dbWrites != 0 || walTruncs != 0 {
			t.Fatalf("checkpoint mutated before refusal: dbWrites=%d walTruncs=%d", dbWrites, walTruncs)
		}
	})

	for _, recycled := range []bool{false, true} {
		name := "warm_write_recovery_file_replaced_on_conn"
		if recycled {
			name = "recycled_write_recovery_file_replaced_on_conn"
		}
		t.Run(name, func(t *testing.T) {
			s, dbPath, parentSyncs, afterCommits := openDurableIdentityFixture(t)
			seedCachedDurableWrite(t, s, parentSyncs, afterCommits,
				"c2040404-1111-4111-8111-000000000021", "PreMut/w1.flac", 1765800000000000621)
			if recycled {
				discardDurableConn(t, s)
			}
			var replaced bool
			var afterBeginCalls int
			s.durable.hooks.onConn = func(*sql.Conn) {
				if !replaced {
					replaced = true
					_ = replaceFileBytes(dbPath+"-wal", []byte("replacement-wal"))
				}
			}
			s.durable.hooks.afterBegin = func() error { afterBeginCalls++; return nil }
			r2 := sampleIdentifiedRow("c2040404-1111-4111-8111-000000000022", "PreMut/w2.flac", 1765800000000000622, 12)
			res, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r2})
			if err == nil || err.Error() != wantWalReplaced || len(res) != 0 {
				t.Fatalf("write = %+v, %v; want empty, %q", res, err, wantWalReplaced)
			}
			if afterBeginCalls != 0 {
				t.Fatalf("reached BEGIN before refusal: afterBeginCalls=%d", afterBeginCalls)
			}
		})
	}

	t.Run("first_checkout_database_replaced_on_conn", func(t *testing.T) {
		s, dbPath, _, _ := openDurableIdentityFixture(t)
		repPath := filepath.Join(filepath.Dir(dbPath), "replacement.db")
		openAndClose(t, repPath)
		var replaced bool
		var afterBeginCalls int
		s.durable.hooks.onConn = func(*sql.Conn) {
			if !replaced {
				replaced = true
				_ = os.Rename(repPath, dbPath)
			}
		}
		s.durable.hooks.afterBegin = func() error { afterBeginCalls++; return nil }
		r1 := sampleIdentifiedRow("c2040404-1111-4111-8111-000000000031", "PreMut/fc-db.flac", 1765800000000000631, 12)
		res, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r1})
		if err == nil || err.Error() != wantDBReplaced || len(res) != 0 {
			t.Fatalf("first checkout DB replace = %+v, %v; want empty, %q", res, err, wantDBReplaced)
		}
		if afterBeginCalls != 0 {
			t.Fatalf("reached BEGIN before refusal: afterBeginCalls=%d", afterBeginCalls)
		}
	})

	t.Run("first_checkout_existing_recovery_file_replaced_before_open", func(t *testing.T) {
		s, dbPath, _, _ := openDurableIdentityFixture(t)
		if err := s.InsertHistoryBatch(ctx, []PlaybackHistoryRow{{
			DeviceToken: "deadbeef", Path: "PreMut/ord.flac", StartedAt: 1765800000000000640, DurationUsed: 10,
		}}); err != nil {
			t.Fatal(err)
		}
		origWal, err := os.Lstat(dbPath + "-wal")
		if err != nil {
			t.Fatalf("expected existing -wal before first checkout: %v", err)
		}
		var replaced bool
		var repErr error
		var afterBeginCalls int
		s.durable.hooks.beforeOpen = func() {
			if !replaced {
				replaced = true
				repErr = replaceFileWithCopy(dbPath + "-wal")
			}
		}
		s.durable.hooks.afterBegin = func() error { afterBeginCalls++; return nil }
		r1 := sampleIdentifiedRow("c2040404-1111-4111-8111-000000000041", "PreMut/fc-prewal.flac", 1765800000000000641, 12)
		res, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r1})
		if !replaced || repErr != nil {
			t.Fatalf("beforeOpen replace -wal: replaced=%v err=%v", replaced, repErr)
		}
		if curWal, lerr := os.Lstat(dbPath + "-wal"); lerr != nil || os.SameFile(origWal, curWal) {
			t.Fatalf("expected replaced -wal inode: err=%v same=%v", lerr, lerr == nil && os.SameFile(origWal, curWal))
		}
		if err == nil || err.Error() != wantWalReplaced || len(res) != 0 {
			t.Fatalf("first checkout beforeOpen WAL replace = %+v, %v; want empty, %q", res, err, wantWalReplaced)
		}
		if afterBeginCalls != 0 {
			t.Fatalf("reached BEGIN before refusal: afterBeginCalls=%d", afterBeginCalls)
		}
	})

	t.Run("first_checkout_created_recovery_file_replaced_on_conn", func(t *testing.T) {
		s, dbPath, _, _ := openDurableIdentityFixture(t)
		drainStorePools(s)
		if _, err := os.Lstat(dbPath + "-wal"); !os.IsNotExist(err) {
			t.Fatalf("expected -wal absent before first checkout, got %v", err)
		}
		var replaced bool
		var repErr error
		var afterBeginCalls int
		s.durable.hooks.onConn = func(*sql.Conn) {
			if !replaced {
				replaced = true
				repErr = replaceFileBytes(dbPath+"-wal", []byte("replacement-wal"))
			}
		}
		s.durable.hooks.afterBegin = func() error { afterBeginCalls++; return nil }
		r1 := sampleIdentifiedRow("c2040404-1111-4111-8111-000000000051", "PreMut/fc-postwal.flac", 1765800000000000651, 12)
		res, err := s.InsertIdentifiedHistoryBatch(ctx, []IdentifiedHistoryRow{r1})
		if !replaced || repErr != nil {
			t.Fatalf("onConn replace -wal: replaced=%v err=%v", replaced, repErr)
		}
		if err == nil || err.Error() != wantWalReplaced || len(res) != 0 {
			t.Fatalf("first checkout onConn WAL replace = %+v, %v; want empty, %q", res, err, wantWalReplaced)
		}
		if afterBeginCalls != 0 {
			t.Fatalf("reached BEGIN before refusal: afterBeginCalls=%d", afterBeginCalls)
		}
	})

	t.Run("new_connection_recovery_file_missing_on_conn", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "bridge.db")
		tc := registerTraceVFS(t, dbPath)
		s, err := OpenStore(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		var removed bool
		var rmErr error
		s.durable.hooks = &durableHistoryHooks{
			vfsName: traceVFSName,
			onConn: func(*sql.Conn) {
				if !removed {
					removed = true
					rmErr = os.Remove(dbPath + "-wal")
				}
			},
		}
		tc.reset()
		err = s.CheckpointDurableHistory(ctx)
		if !removed || rmErr != nil {
			t.Fatalf("onConn remove -wal: removed=%v err=%v", removed, rmErr)
		}
		if err == nil || err.Error() != wantWalMissing {
			t.Fatalf("new-connection checkpoint with missing recovery file = %v; want %q", err, wantWalMissing)
		}
		dbWrites, walTruncs := countCheckpointMutations(tc.snapshot())
		if dbWrites != 0 || walTruncs != 0 {
			t.Fatalf("new-connection checkpoint mutated before refusal: dbWrites=%d walTruncs=%d", dbWrites, walTruncs)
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
