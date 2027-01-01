package manifest

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/acoseac/1-bit-bridge/internal/ctxerr"
	"github.com/acoseac/1-bit-bridge/internal/dsn"
	"github.com/acoseac/1-bit-bridge/internal/formatgate"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/logging"
	"github.com/acoseac/1-bit-bridge/internal/lyrics"
	"github.com/acoseac/1-bit-bridge/internal/metrics"
	"github.com/acoseac/1-bit-bridge/internal/updater"
	"github.com/google/uuid"
	_ "modernc.org/sqlite" // register "sqlite" driver (pure-Go, no cgo)
)

// sqliteErrDuplicateColumn is the driver's message for an ALTER TABLE ADD
// COLUMN against a column that already exists. Migrations are append-only and
// must be idempotent, so four of them re-run their ADD COLUMN and swallow
// exactly this error; matched as a substring because modernc.org/sqlite
// wraps it. One spelling, because a typo in any one of the four turns an
// idempotent migration into a startup failure on every host that already ran
// it. (SonarCloud go:S1192.)
const sqliteErrDuplicateColumn = "duplicate column name"

// observeLockWait records SQLite transaction lock-wait timing into
// both the Prometheus histogram (for /metrics scrapers) AND the
// sliding-window backbone (for /v1/diagnostics's p50/p99 read).
// Centralized helper so the dual-publish contract can't drift between
// the BeginTx and ExecContext call sites.
func observeLockWait(op string, start time.Time) {
	dur := time.Since(start).Seconds()
	metrics.SQLiteLockWaitHist.WithLabelValues(op).Observe(dur)
	metrics.SQLiteLockWaitWindow.Observe(dur)
}

var logger = logging.Component("manifest")

// Store persists Tracks and Folders in a single SQLite file.
// The store is safe for concurrent Open/Close/Read/Write within one
// process. WAL mode lets readers proceed concurrently with at most one
// active writer; the Go-side `mu` serializes writers in this process.
// Another process can still write the same file: the data-dir lock
// covers a second `bridge serve`, and `bridge scan` opens the store
// without it. `busy_timeout` retries SQLITE_BUSY. It does not retry
// SQLITE_BUSY_SNAPSHOT, which is why the track upserts begin immediate.
//
// **Writer contract**: every method that issues `INSERT` / `UPDATE` /
// `DELETE` SQL MUST hold `s.mu` (UpsertTrack, UpsertTrackBatch,
// DeleteTrack, DeleteTracksByPrefix, MarkEnriched, WipeAllTracks,
// PutScanState, etc.). Readers DO NOT hold `s.mu` so concurrent
// `/v1/manifest` streaming and `ListTracks` queries can fan out
// during a long scan or enrichment pass — this is the whole point
// of running WAL.
type Store struct {
	db *sql.DB
	mu sync.Mutex // serializes ALL writers (see contract above)
	// path is the database file this Store was opened against, retained
	// so Compact can stat it and probe the volume's free space. Empty for
	// any future non-file-backed Store; Compact refuses in that case.
	path string
	// now returns the timestamp used by every Store write path that
	// writes a timestamp into a row (indexed_at on variants, enriched_at
	// on tracks, etc.). Defaults to time.Now in production; tests
	// override with a deterministic monotonically-incrementing fake
	// so delta-sync regression assertions don't depend on wall-clock
	// sleeps.
	//
	// Senior-audit follow-up: previously only the variant write paths
	// routed through `s.now()`; UpsertTrack / MarkEnriched and
	// DeleteVariant's `now := time.Now().UnixNano()` line used direct
	// `time.Now()`. The sweep through `time.Now() → s.now()` lands
	// every timestamped write inside Store on the injectable clock
	// surface, so a future test that wants to pin a strictly-advancing
	// indexed_at across UpsertTrack / UpsertVariant in one transaction
	// can do so without racing the wall clock.
	now func() time.Time

	// syncHooks publishes user-data change events after commit. Nil
	// publishes nothing. See sync_notify.go.
	syncHooks *SyncHooks

	// unmarkedWrites is UnmarkedWrites' number.
	unmarkedWrites atomic.Uint64

	// migrationPermit is serve's admission's permission its own store's open
	// carries into the ladder (OpenStoreAdmitted; backlog B660's second
	// round); the zero value, every other open's, has none.
	migrationPermit updater.MigrationPermit

	// releaseHold lets the store's shared hold of the lifetime lock go
	// (holdStoreShared; backlog B653 PR 2a), which Close does once every
	// connection has closed (letGoOfTheHold), once (holdOnce). Nil for a
	// Store no OpenStoreAdmitted made.
	releaseHold func()
	holdOnce    sync.Once

	// ftsAvailable caches whether the `tracks_fts` virtual table exists,
	// probed once in OpenStore after migrate(). The FTS5 module is either
	// compiled into the driver or not for the process lifetime, and the
	// schema is fixed after migrate, so the answer can't change — yet
	// SearchAvailable was re-querying sqlite_master on every SearchTracks
	// call (once per admin-search keystroke). Set once before the Store
	// is published to any caller, so it's safe to read without s.mu.
	ftsAvailable bool

	// afterDeltaStampRead, when set, runs after a track upsert has read
	// its stamp and before that upsert writes a row. Tests commit from a
	// second connection in that window. Production leaves it nil.
	afterDeltaStampRead func()

	// immediateOnEnd, when set, runs before COMMIT and ROLLBACK on an
	// immediateTx. A non-nil error skips that statement and leaves the
	// transaction open. Tests use it to force an end the driver cannot
	// finish. Production leaves it nil.
	immediateOnEnd func(stmt string) error

	// secureDeleteRestore, when set, runs in withSecureDelete before the
	// statement that puts a connection's own setting back, and a non-nil
	// error is that statement's. Tests fail it there. Production leaves it
	// nil.
	secureDeleteRestore func() error

	// upscaleTargetBeforeCommit, when set, runs in SetUpscaleTarget once
	// both keys are written and before the transaction commits, with the
	// transaction. A non-nil error is SetUpscaleTarget's, and the
	// transaction rolls back. Tests hold the write there, between its last
	// statement and its commit (SetUpscaleTargetBeforeCommitForTest).
	// Production leaves it nil.
	upscaleTargetBeforeCommit func(*sql.Tx) error

	// resetEnrichedBeforeCommit, when set, runs in ResetEnrichedByPaths once
	// its statements are written and before its transaction commits, with
	// the reset's context. A non-nil error is the reset's, and the
	// transaction rolls back. Tests hold the re-queue there
	// (SetResetEnrichedBeforeCommitForTest). Production leaves it nil.
	resetEnrichedBeforeCommit func(context.Context) error

	// coverMu is held across a playlist cover's file and its row by every change
	// of one (playlist_covers_files.go), so the two always belong together. It
	// is taken before mu, never by a caller that holds mu.
	coverMu sync.Mutex

	// afterCoverWrite, when set, runs in every change of a cover that writes its
	// file, once the file is written and before its row is, under coverMu. A
	// non-nil error is the write's own. Tests hold the change there
	// (SetAfterCoverWriteForTest). Production leaves it nil.
	afterCoverWrite func() error

	// coverLockWaits, when set, runs in a change of a cover that finds coverMu
	// held, before it waits for it (SetCoverLockWaitsForTest). Production leaves
	// it nil.
	coverLockWaits func()

	// holdNoLocks records that openStore's lifetime-lock hold went on without a
	// kernel lock because the filesystem definitively answered it keeps none.
	holdNoLocks bool

	// identifiedMu serializes InsertIdentifiedHistoryBatch end to end on one
	// pinned connection from s.db without holding s.mu across PRAGMAs or syncs.
	identifiedMu sync.Mutex

	// identifiedHooks holds test-only fault/boundary hooks for identified
	// history writes. Production leaves it nil.
	identifiedHooks *identifiedHistoryHooks
}

// indexedAtAdvanceSQL is the `SET indexed_at = …` expression EVERY
// delta-visibility bump uses. It takes exactly ONE bind: the clock value
// (`s.now().UnixNano()`).
//
// Every term is load-bearing, and none can be dropped:
//
//   - `?` (the clock) anchors the value to wall-clock time, because the
//     delta cursor is wall-clock. iOS sends its OWN `Date.now` captured at
//     sync start (`LibraryScanner.syncStartedAt` → `share.lastScanFinishedAt`),
//     and `indexed_at` is never on the wire, so no client can derive a
//     cursor from stored values. A purely counter-based value would drift
//     arbitrarily far behind that cursor and break delta sync outright.
//   - One past each arm of the library watermark raises the result past
//     every other row, every tombstone and the deletion-journal coverage
//     start. A cursor is the later of those three, and a bump that clears
//     only `MAX(indexed_at)` lands on a `deleted_at` or a coverage start
//     the client already holds. The older `CASE WHEN indexed_at >= ? THEN
//     indexed_at + 1 ELSE ? END` form advanced strictly relative to the
//     row's OWN prior value; its ELSE arm assigns the raw clock, so when
//     the clock equals a value another row already holds the bumped row
//     lands EXACTLY ON a cursor equal to that value and `indexed_at >
//     since` excludes it. Windows' ~15.6 ms clock granularity makes that
//     collision routine (it is why TestRestampDuplicates_PolicyFlipUnsuppressesViaDelta
//     failed only on the windows-latest CI leg); nanosecond clocks hide it.
//
// Cost is three index seeks: `idx_tracks_indexed` and
// `idx_manifest_deletions_deleted_at` make the two MAX subqueries
// `SEARCH … USING COVERING INDEX` (SQLite's max-optimization), and the
// coverage arm is the scan_state primary key. COALESCE guards each
// empty-table read — SQLite's scalar `MAX` is NULL when any argument is
// NULL, which would write a NULL into a NOT NULL column. The coverage
// key is a literal so this fragment has exactly one placeholder.
//
// The track upserts bind it too. readNextDeltaStamp evaluates it once per
// transaction, before any row of that transaction is written, and the
// INSERT stores that integer (the conflict arm assigns excluded.indexed_at).
// A 500-row batch pays one read. Every row of the commit carries that one
// stamp, so indexed_at > since takes the batch whole or not at all: a
// reader sees the commit atomically, and two rows at one value cannot
// arrive as a prefix. first_indexed_at stays the scan clock.
//
// Deliberately NOT applied at healTransitionBandBandwidths, migration v34's
// post(). Migrations are append-only and MUST NOT be rewritten once shipped
// (both live bridges ran it at v34/v35), so changing its SQL would alter
// only fresh installs while diverging from what deployed DBs actually did.
// StampExtractorVersionBatch's own UPDATE writes no indexed_at; the lyrics
// and sample-format writes it makes bump through bumpIndexedAtByPathSQL.
//
// Written out VERBATIM at each statement below rather than concatenated
// in (`"… " + indexedAtAdvanceSQL + " …"`), following the
// enrichmentMissPredicateSQL convention: a concatenated form is
// compile-time-folded and equally safe, but it trips SonarCloud `go:S2077`
// ("dynamically formatted SQL") and reads as an assembled query. Nothing at
// the language level then stops the copies drifting —
// TestIndexedAtAdvanceIsShared does.
const indexedAtAdvanceSQL = nextDeltaStampSQL

// bumpIndexedAtByPathSQL is the whole statement for the nine writers whose
// ONLY job is the bump (UpsertVariant / deleteVariantRow, the body of
// DeleteVariant and DeleteVariantIfUnchanged / UpsertAnalysis /
// deleteAnalysisTx, the body of DeleteAnalysis and of RecordAnalysisFailure's
// drop / writeLyricsRowTx / settleAtlasDocTx / writeSampleFormatTx /
// advanceGainedSampleFormatsTx / CommitWaveformRepair) — one const, nine
// callers, so those nine cannot drift from each other at all. Binds:
// (clock, path).
//
// Said FIVE until 2026-09-23, having missed the Atlas tier's writer
// (atlas_lyrics.go), which uses the const correctly. The rule held; the
// count did not — an enumeration in a docblock is a claim like any other.
// The two sample-format writers (sample_format.go, backlog B513) made it
// eight; the second is the backfill's, which the open-time fill and the
// header pass share. The waveform repair's (waveform_regen.go, backlog B652)
// is the ninth.
const bumpIndexedAtByPathSQL = `
		UPDATE tracks
		   SET indexed_at = MAX(?, COALESCE((SELECT MAX(indexed_at) FROM tracks), 0) + 1, COALESCE((SELECT MAX(deleted_at) FROM manifest_deletions), 0) + 1, COALESCE((SELECT CAST(v AS INTEGER) FROM scan_state WHERE k = 'deletion_journal_coverage_start_ns'), 0) + 1)
		 WHERE path = ?`

// OpenStore opens (or creates) a SQLite DB at path and applies the schema.
// The file and its parent directory are created if missing.
//
// Run as root over an install another user owns (a `sudo bridge scan`
// before the service's first start), the directory and the database it
// creates take the install's owner: fsutil.MkdirAll for the directory,
// and fsutil.Precreate for the database, created empty (a valid empty
// database) before SQLite opens it, since SQLite gives the main file no
// owner of its own. The -wal and -shm need nothing here: SQLite's unix VFS
// gives both the database file's owner whenever it opens them as root
// (robustFchown, measured through modernc), so a store the service owns
// never gets root's.
//
// errStoreSymlink is returned (wrapped) when OpenStore finds a symlink at
// the database file or a sidecar; tests match it with errors.Is. The
// message names the base name only, never the link's target.
var errStoreSymlink = errors.New("refusing to open the store through a symlink")

// openStoreBeforeSQLite runs after the symlink check and before SQLite
// opens the files. Nil in production.
var (
	openStoreHookMu       sync.Mutex
	openStoreBeforeSQLite func(path string)
)

func setOpenStoreBeforeSQLite(fn func(string)) func() {
	openStoreHookMu.Lock()
	prev := openStoreBeforeSQLite
	openStoreBeforeSQLite = fn
	openStoreHookMu.Unlock()
	return func() {
		openStoreHookMu.Lock()
		openStoreBeforeSQLite = prev
		openStoreHookMu.Unlock()
	}
}

func callOpenStoreBeforeSQLite(path string) {
	openStoreHookMu.Lock()
	fn := openStoreBeforeSQLite
	openStoreHookMu.Unlock()
	if fn != nil {
		fn(path)
	}
}

// storeURI is the store's DSN, which OpenStore and a full restore's settle
// (settleConnection) open the database with, query before its pragmas.
//
// synchronous(NORMAL) pairs with WAL: ordinary commits skip WAL fsync (only
// checkpoints sync), and most tables self-heal (rescan, re-enrich, LWW
// playlist re-sync, variant GC); tokens/pairings live outside SQLite.
// Identified history evidence (playback_history_identified) does not self-heal,
// so its writer raises synchronous to FULL (plus fullfsync on darwin) on one
// pinned connection and syncs the parent directory before answering;
// checkpoint_fullfsync(1) ensures every pool connection's checkpoints sync
// fully on darwin. Keeping NORMAL as default avoids paying FULL on ordinary
// writes (on Windows, ~30 single-row writes/s under FlushFileBuffers).
func storeURI(path, query, vfsQuery string) string {
	return dsn.File(path, query+"_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)&_pragma=checkpoint_fullfsync(1)"+vfsQuery)
}

func storeOpenPaths(path string) []string {
	return []string{path, path + "-wal", path + "-shm", path + "-journal", path + ladderLockSuffix, path + storeOpenLockSuffix}
}

// storeOpenErr returns the symlink refusal when one of the store files is
// a symlink. Otherwise it returns err, prefixed with what when what is set.
func storeOpenErr(path, what string, err error) error {
	if name, ok := symlinkAtStore(path); ok {
		return fmt.Errorf("%w at %s", errStoreSymlink, name)
	}
	if what == "" {
		return err
	}
	return fmt.Errorf("%s: %w", what, err)
}

// symlinkAtStore reports the base name of a symlink at the database or a
// sidecar, when one is there.
func symlinkAtStore(path string) (string, bool) {
	for _, p := range storeOpenPaths(path) {
		fi, err := os.Lstat(p)
		if err == nil && fi.Mode()&os.ModeSymlink != 0 {
			return filepath.Base(p), true
		}
	}
	return "", false
}

// A symlink at the database or a sidecar (-wal, -shm, -journal, the ladder
// lock's -migrate.lock and the lifetime lock's -open.lock) is refused. The
// check below catches one present when OpenStore starts, and the lifetime
// lock's own open refuses one at its file before it (OpenStoreAdmitted). The open uses
// storeVFSName, so on unix a final-component symlink at the database, -wal
// or -shm is also refused by SQLite's own open (O_NOFOLLOW). -journal is
// not opened in WAL mode. None of the four is a symlink in any supported
// layout (backlog B262, B346).
//
// path's directory is taken for the data dir: an open with a migration step
// pending records it in the install marker there (disarmBeforeMigrating), so
// the bridge opens its store at DefaultDBPath(dataDir) and nowhere else
// (backlog B613's round 3). Such an open refuses, migrating nothing, while
// the install awaits its confirmation after a start that did not end cleanly
// (updater.MigrationHeld; B660's second round), but for serve's own start's
// (OpenStoreAdmitted).
func OpenStore(path string) (*Store, error) {
	return OpenStoreAdmitted(path, updater.MigrationPermit{})
}

// OpenStoreWithClockForTest is OpenStore with now as the store's clock from
// before its ladder and its open-time cleanup run. Production code never
// calls it.
func OpenStoreWithClockForTest(path string, now func() time.Time) (*Store, error) {
	return openStore(path, updater.MigrationPermit{}, now)
}

// OpenStoreAdmitted is OpenStore for serve's own start, carrying the
// permission its admission gave it (updater.AdmitBoot, DisarmResult.Permit):
// it migrates the store whatever the install's count, since the start the
// count is for is this one.
//
// Every open, OpenStore's too, holds the store's lifetime lock shared for as
// long as the Store is open (holdStoreShared; backlog B653 PR 2a), taken
// right after the directory is made and before anything of the database is
// touched, in this order: the directory, the hold, the restore's
// journal (CheckRestoreJournal: an unfinished restore refuses the open with
// ErrRestoreIncomplete before Precreate could make an empty store where the
// restore moved the database out), the link check, Precreate, the ladder.
// The journal is asked under the hold, so a restore, which needs the lock
// exclusively first, cannot write its journal between this check and the
// Precreate. A hold another process's restore keeps refuses the open
// (ErrStoreRestoring), and so does a lock that cannot be taken
// (ErrStoreLockUnavailable), ENOLCK included; only the filesystem's
// definitive answer that it keeps no locks lets the open go on without it.
// Every error return lets the hold go, and Close lets it go once every
// connection has closed.
func OpenStoreAdmitted(path string, permit updater.MigrationPermit) (*Store, error) {
	return openStore(path, permit, time.Now)
}

func openStore(path string, permit updater.MigrationPermit, now func() time.Time) (*Store, error) {
	if err := fsutil.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("mkdir store dir: %w", err)
	}
	release, noLock, err := holdStoreShared(path)
	if err != nil {
		return nil, err
	}
	kept := false
	defer func() {
		if !kept {
			release()
		}
	}()
	callStoreHoldTaken(path)
	if err := CheckRestoreJournal(path); err != nil {
		return nil, err
	}
	if name, ok := symlinkAtStore(path); ok {
		return nil, fmt.Errorf("%w at %s", errStoreSymlink, name)
	}
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		if err := fsutil.Precreate(path, 0o644, path); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, fmt.Errorf("create the store's file: %w", err)
		}
	}
	callOpenStoreBeforeSQLite(path)
	// One opener at a time runs the ladder, from before SQLite opens the
	// database, so a new database's switch to WAL is one opener's too
	// (backlog B185). Held until OpenStore returns.
	releaseLadder, err := lockLadder(path)
	if err != nil {
		return nil, err
	}
	defer releaseLadder()
	vfsQuery, err := storeVFSQuery()
	if err != nil {
		return nil, fmt.Errorf("register store vfs: %w", err)
	}
	uri := storeURI(path, "", vfsQuery)
	// SQLITE_BUSY at the open and ping is tried again for a few seconds;
	// any other error fails here (openStoreDB).
	db, err := openStoreDB(path, uri)
	if err != nil {
		return nil, err
	}
	s := &Store{db: db, now: now, path: path, migrationPermit: permit, releaseHold: release, holdNoLocks: noLock}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, storeOpenErr(path, "", err)
	}
	// Probe FTS5 availability once. migrate() has created tracks_fts iff
	// FTS5 is compiled in; the result is fixed for the process lifetime,
	// so SearchAvailable reads this cached bool instead of hitting
	// sqlite_master on every search. A probe failure degrades to
	// "search unavailable" (503 at the handler) rather than failing
	// startup over an optional feature.
	if err := s.probeFTSAvailable(); err != nil {
		logger.Warn("fts availability probe failed; library search disabled", "err", err)
		s.ftsAvailable = false
	}
	kept = true
	return s, nil
}

// probeFTSAvailable resolves whether the tracks_fts virtual table exists
// and caches it on the Store. Called once from OpenStore after migrate.
func (s *Store) probeFTSAvailable() error {
	var n int
	if err := s.db.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='tracks_fts'`,
	).Scan(&n); err != nil {
		return fmt.Errorf("probe tracks_fts existence: %w", err)
	}
	s.ftsAvailable = n > 0
	return nil
}

// Close releases the underlying DB handle, and the store's hold of its
// lifetime lock once every connection SQLite holds for it has closed
// (letGoOfTheHold): a transaction under way at Close keeps a restore out
// until it has ended.
func (s *Store) Close() error {
	err := s.db.Close()
	s.letGoOfTheHold()
	return err
}

// migration is one step in the schema ladder. `sql` is executed as a
// single multi-statement Exec; `post` runs afterwards for cases where
// a later refactor needs a Go-side fixup (e.g. the swallowed
// ALTER-TABLE for back-compat with pre-v1.1 DBs that lack a column
// the baseline `CREATE TABLE` now declares).
//
// Always make `sql` idempotent (`IF NOT EXISTS`, `OR REPLACE`, etc.).
// A crash mid-migration and restart should re-run cleanly.
type migration struct {
	version int
	name    string
	sql     string
	post    func(*sql.DB) error
}

// migrations defines the schema ladder. New entries append to this
// slice; never reorder or rewrite existing entries (they may have
// already run on deployed DBs at the bumped `user_version`).
var migrations = []migration{
	{
		version: 1,
		name:    "baseline (v1.0 → v1.1 schema)",
		sql: `
		CREATE TABLE IF NOT EXISTS tracks (
			path        TEXT PRIMARY KEY,
			size        INTEGER NOT NULL,
			mtime_ns    INTEGER NOT NULL,
			tags_json   BLOB    NOT NULL,
			indexed_at  INTEGER NOT NULL,
			enriched_at INTEGER NOT NULL DEFAULT 0
		);
		CREATE INDEX IF NOT EXISTS idx_tracks_mtime ON tracks(mtime_ns);
		CREATE INDEX IF NOT EXISTS idx_tracks_indexed ON tracks(indexed_at);
		CREATE INDEX IF NOT EXISTS idx_tracks_enriched ON tracks(enriched_at);
		-- Functional indexes on the JSON-extracted MBID fields drive the
		-- 202-vs-404 probe on /v1/artwork + /v1/artist-image. Without
		-- these, every cache miss triggers a full tags_json scan -- O(n)
		-- on a 50k-track library. The expression here must match the
		-- hasTrackWithJSONField query exactly (same json_extract path,
		-- same BLOB column) for SQLite to use the index.
		CREATE INDEX IF NOT EXISTS idx_tracks_artwork_mbid
			ON tracks(json_extract(tags_json, '$.artworkMBID'));
		CREATE INDEX IF NOT EXISTS idx_tracks_artist_mbid
			ON tracks(json_extract(tags_json, '$.artistMBID'));

		CREATE TABLE IF NOT EXISTS folders (
			path     TEXT PRIMARY KEY,
			mtime_ns INTEGER NOT NULL
		);

		CREATE TABLE IF NOT EXISTS scan_state (
			k TEXT PRIMARY KEY,
			v TEXT NOT NULL
		);
		`,
		post: func(db *sql.DB) error {
			// Idempotent fallback for DBs created before enriched_at
			// existed. "duplicate column" is expected and ignored —
			// CREATE TABLE above already declares the column for fresh
			// DBs; this path covers v1.0 → v1.1 in-place upgrades that
			// were running before the column was introduced.
			_, _ = db.Exec(`ALTER TABLE tracks ADD COLUMN enriched_at INTEGER NOT NULL DEFAULT 0`)
			return nil
		},
	},
	{
		version: 2,
		name:    "track_variants (v1.2 — PCM upscaling)",
		// Why this table is created unconditionally even when
		// upscale.enabled = false: predictable round-trip. An operator
		// can enable → run `bridge upscale` → variants populate →
		// disable (manifest stops advertising them) → re-enable
		// (variants reappear without re-conversion). The runtime
		// feature gate lives in `provider.go`'s manifest splice, not
		// here.
		//
		// Schema notes:
		//   - PRIMARY KEY (source_path, variant_id) lets multiple
		//     variants of the same source coexist (different target
		//     rates, future DSD synthesis). The `variant_id` is opaque
		//     to the table; only the `bridge upscale` producer knows
		//     the naming convention.
		//   - sidecar_path stores the absolute on-disk path. We do
		//     NOT recompute it from a hash + variant_id at read time
		//     — operators may relocate `<dataDir>/transcoded/` and we
		//     want the DB to be authoritative for "where this file
		//     lives right now".
		//   - source_mtime_ns + source_size belt-and-braces freshness
		//     check. A sidecar whose source has drifted is considered
		//     stale; the variant-resolve path returns 410 Gone so iOS
		//     falls back to the original until `bridge upscale` re-
		//     converts.
		//   - sox_settings is opaque JSON — forensic record of the
		//     resampler args used. Only consumed by ad-hoc operator
		//     debugging.
		//   - ON DELETE CASCADE removes the row when the parent
		//     `tracks` row is deleted, but DOES NOT remove the
		//     on-disk sidecar file. Store.DeleteTrack handles the
		//     filesystem cleanup explicitly before issuing the
		//     parent DELETE — see the function for the rationale.
		sql: `
		CREATE TABLE IF NOT EXISTS track_variants (
			source_path     TEXT    NOT NULL,
			variant_id      TEXT    NOT NULL,
			sidecar_path    TEXT    NOT NULL,
			format          TEXT    NOT NULL,
			sample_rate     INTEGER NOT NULL,
			bits_per_sample INTEGER NOT NULL,
			size_bytes      INTEGER NOT NULL,
			source_mtime_ns INTEGER NOT NULL,
			source_size     INTEGER NOT NULL,
			sox_settings    TEXT    NOT NULL,
			created_at      INTEGER NOT NULL,
			PRIMARY KEY (source_path, variant_id),
			FOREIGN KEY (source_path) REFERENCES tracks(path) ON DELETE CASCADE
		);
		CREATE INDEX IF NOT EXISTS idx_track_variants_source_path
			ON track_variants(source_path);
		`,
	},
	{
		version: 3,
		name:    "case-insensitive path lookup indexes",
		// iOS normalises a track's path via `share.normalize(path:)`
		// before storing it in SwiftData (NFC + lowercase) and sends
		// THAT shape on every endpoint that accepts a path —
		// including POST /v1/upscale, which then hands the value
		// to `Store.GetTrack` for the eligibility gate. The manifest
		// stores paths in their original case (the FS scan emits
		// "Abdullah Ibrahim/..." while iOS sends "/abdullah
		// ibrahim/..."), so the equality compare missed and every
		// lookup returned nil → ErrUpscaleIneligible. Operator
		// reproducer: long-press a FLAC, "Generate upscaled
		// version", bridge log shows `enqueued=0 queueFull=false`,
		// no work happens.
		//
		// Two functional indexes mirror the lookups:
		//   - tracks(LOWER(path)) for GetTrack
		//   - track_variants(LOWER(source_path), variant_id) for
		//     GetVariant
		// Functional indexes capture the LOWER expression at
		// definition time; SQLite uses them when the query's WHERE
		// clause matches the index expression byte-for-byte.
		// Indexes are populated lazily on first query; for an
		// existing 50k-track DB the first lookup pays the index
		// build (a few hundred ms typical) once.
		//
		// SQLite's built-in LOWER() is ASCII-only — for libraries
		// with accented characters (most non-English) iOS's full
		// Unicode lowercase via `String.lowercased()` will land on
		// a different byte sequence.
		//
		// **Resolved in v4**: a Go-registered `unicode_lower()`
		// scalar function (see internal/manifest/sqlfunc.go)
		// replaces both these indexes with Unicode-aware variants
		// keyed on `unicode_lower(path)` / `unicode_lower(source_path)`.
		// The v3 indexes are dropped in v4. Don't rewrite v3 itself
		// — the migration ladder convention forbids touching shipped
		// entries; v3 ran on operator DBs in v1.2 and the v4 step
		// must be the one that drops + recreates.
		sql: `
		CREATE INDEX IF NOT EXISTS idx_tracks_path_lower
			ON tracks(LOWER(path));
		CREATE INDEX IF NOT EXISTS idx_track_variants_source_path_lower
			ON track_variants(LOWER(source_path), variant_id);
		`,
	},
	{
		version: 4,
		name:    "unicode-aware path lookup indexes",
		// The Go-registered `unicode_lower(text)` scalar (see
		// internal/manifest/sqlfunc.go) folds the input via
		// `cases.Lower(language.Und).String(...)`, matching iOS's
		// `String.lowercased()` semantics byte-for-byte. The
		// determinism flag at registration is required for use in
		// functional indexes — without it SQLite would refuse to use
		// the index and fall back to a full table scan.
		//
		// DROP-then-CREATE because functional indexes encode the
		// expression at definition time; SQLite has no `ALTER INDEX`
		// for the expression. The DROPs are `IF EXISTS` so a fresh
		// DB without the v3 indexes still applies the migration
		// cleanly.
		//
		// **Index-build cost**: rebuilding two functional indexes on
		// a 50k-track DB takes a few hundred ms on a Pi-class host
		// (the underlying scan is the dominant cost; the per-row
		// `unicode_lower` call is sub-microsecond). First launch
		// after upgrade pays this once.
		//
		// **Operator note**: a plain `sqlite3` CLI session that
		// opens this DB outside of a Go process can't query
		// `unicode_lower(...)` — the function is registered at the
		// driver level and only exists inside processes that import
		// internal/manifest. The TEXT data is preserved case in the
		// column either way; ad-hoc inspection via the CLI should
		// fall back to `lower(path)` (ASCII-only, same semantics
		// the v3 indexes had).
		sql: `
		DROP INDEX IF EXISTS idx_tracks_path_lower;
		DROP INDEX IF EXISTS idx_track_variants_source_path_lower;
		CREATE INDEX IF NOT EXISTS idx_tracks_path_unicode_lower
			ON tracks(unicode_lower(path));
		CREATE INDEX IF NOT EXISTS idx_track_variants_source_path_unicode_lower
			ON track_variants(unicode_lower(source_path), variant_id);
		`,
	},
	{
		version: 5,
		name:    "missing_count columns on tracks and folders",
		// Adds `missing_count INTEGER` to both `tracks` and `folders`.
		// The scanner increments it on each pass where a row is NOT
		// in the seen-set AND its subtree did NOT hit an errorSubtree
		// guard; it resets to 0 on each confirm via UpsertTrack /
		// UpsertTrackBatch / UpsertFolder. Rows reach `>= threshold`
		// only after N consecutive scans that successfully completed
		// without seeing the row — defending against silent partial
		// enumeration on flaky network mounts (SMB re-auth flap, NFS
		// brownout, libsmb2 timeout returning an empty Readdir).
		//
		// **Idempotency: BOTH ALTERs live in post(), not in `sql`.**
		// `migrate()` short-circuits on the first error from
		// `s.db.ExecContext(ctx, m.sql)`, so a partial-apply scenario (first
		// ALTER committed, second failed mid-migration, restart)
		// would otherwise hit "duplicate column" on the first ALTER
		// of the retry and never reach the post() that's meant to
		// swallow it — leaving the DB stuck. Doing both ALTERs in
		// post() (which the migrate caller invokes with error-tolerant
		// `_, _ = db.Exec(...)` semantics by convention) makes each
		// step independently idempotent and re-runnable after any
		// partial failure. The `sql` payload is a harmless SQL
		// comment so `s.db.ExecContext(ctx, m.sql)` always succeeds cleanly
		// before post() does the real work. Caught by Gemini HIGH
		// bot review on PR #193.
		sql: `-- columns added in post() for idempotency; see migration v5 docblock`,
		post: func(db *sql.DB) error {
			// Idempotent ALTERs — "duplicate column" is the expected
			// no-op when the prior run committed the column already.
			// Errors are swallowed deliberately: the next migrate()
			// call retries, and any persistent failure (disk full,
			// permissions) will manifest at the next real write the
			// scanner attempts, with a clearer error context.
			_, _ = db.Exec(`ALTER TABLE tracks ADD COLUMN missing_count INTEGER NOT NULL DEFAULT 0`)
			_, _ = db.Exec(`ALTER TABLE folders ADD COLUMN missing_count INTEGER NOT NULL DEFAULT 0`)
			return nil
		},
	},
	{
		version: 6,
		name:    "upscale_batches (v1.3 — operator-driven upscaling)",
		// Tracks operator-initiated upscale runs at folder / root /
		// library granularity. Replaces the per-track-tap model in
		// v1.2 — the iOS wand UI submitted one job at a time with no
		// queue position or ETA visibility; this table is the bridge-
		// side ledger that admin Library Inspector + Jobs page render.
		//
		// Schema notes:
		//   - `id BLOB PRIMARY KEY` carries a UUID v4 emitted by the
		//     coordinator at Submit time. BLOB chosen over TEXT to
		//     store the raw 16-byte form; saves ~36 bytes per row vs
		//     hex-encoded TEXT at the cost of needing
		//     `uuid.FromBytes(...)` on read. Negligible at expected
		//     scale (hundreds of rows over a library's lifetime).
		//   - `path` is the operator-selected scope: library-relative
		//     folder, library-relative root, or empty string for
		//     "whole library." Same normalization rules as
		//     `normalizePathForLookup` (NFC, slash-collapsed, no
		//     leading slash).
		//   - `target_rate INTEGER` in Hz (e.g. 192000), `target_bits
		//     INTEGER` (16 / 24). Each batch carries the resolved
		//     target at Submit time so a mid-run change to the global
		//     setting doesn't retroactively shift in-flight work.
		//   - `status` lifecycle: `pending` → `running` → `completed`
		//     | `failed` | `cancelled` | `interrupted`. `interrupted`
		//     is the bridge-restart recovery state — set by
		//     `RecoverInterruptedBatches` at boot, distinct from
		//     `cancelled` (operator action) and `failed` (every job
		//     errored). Pre-CHECK constraint enforces the enum at the
		//     DB layer; future statuses require a CHECK rewrite +
		//     migration bump.
		//   - `total_files` / `processed_files` / `failed_files`
		//     counters are bumped by the coordinator on each pool
		//     callback (PR 3 wires this).
		//   - `error TEXT` accommodates redacted sox stderr which can
		//     run multi-line for codec-mismatch / corrupt-header
		//     failures. SQLite TEXT is unbounded — DON'T add a
		//     `CHECK (length(error) < N)` constraint; truncation
		//     belongs in the coordinator's writer if needed (~4 KiB
		//     cap is a reasonable upper bound but not enforced here).
		//   - `created_at` / `updated_at` are nanosecond Unix epochs,
		//     matching the existing `indexed_at` / `enriched_at`
		//     convention.
		//
		// Index `idx_upscale_batches_status_created` powers the Jobs
		// page's filter chips (All / Running / Completed / Failed)
		// without a full table scan.
		sql: `
		CREATE TABLE IF NOT EXISTS upscale_batches (
			id              BLOB    PRIMARY KEY,
			path            TEXT    NOT NULL,
			target_rate     INTEGER NOT NULL,
			target_bits     INTEGER NOT NULL,
			status          TEXT    NOT NULL
				CHECK (status IN ('pending','running','completed','failed','cancelled','interrupted')),
			total_files     INTEGER NOT NULL DEFAULT 0,
			processed_files INTEGER NOT NULL DEFAULT 0,
			failed_files    INTEGER NOT NULL DEFAULT 0,
			error           TEXT,
			created_at      INTEGER NOT NULL,
			updated_at      INTEGER NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_upscale_batches_status_created
			ON upscale_batches(status, created_at DESC);
		`,
	},
	{
		version: 7,
		name:    "tracks_fts (v1.4 — FTS5 library search)",
		// Standalone FTS5 virtual table indexing path / title / artist /
		// album so the admin Library Inspector can search across a 50k
		// track library in O(log N) rather than the O(N) LIKE scan that
		// a 2026-vintage Pi 4 would visibly stall on. Standalone
		// (not external-content) because title/artist/album live inside
		// the tags_json BLOB on `tracks` — FTS5 cannot index JSON content
		// directly, so triggers + backfill use json_extract to materialise
		// the indexed columns. ~10–15% storage overhead vs an
		// external-content shape; in exchange we avoid rowid coupling and
		// a tags_json deserialize per hit on read.
		//
		// `unicode61 remove_diacritics 2` lets "dvorak" match "Dvořák" —
		// audiophile-collection friendly. Don't pre-lowercase user input
		// before passing to MATCH; the tokenizer normalises both index
		// and query.
		//
		// Probe-and-skip-on-failure: the migration tries an FTS5 TEMP
		// table first. On environments where modernc.org/sqlite was
		// compiled without FTS5 (highly unusual but possible on minimal
		// builds), the probe errors, the migration logs a warning, and
		// bumps the version stamp without creating the real table. The
		// search API checks `tracks_fts` existence at request time and
		// returns 503 if absent, so library search degrades gracefully
		// rather than the whole bridge failing to start.
		sql: `-- table + triggers + backfill run in post() so we can probe FTS5 availability`,
		post: func(db *sql.DB) error {
			// FTS5 capability probe via a TEMP table on a DEDICATED
			// connection — TEMP tables are connection-scoped, so the
			// CREATE and its DROP MUST hit the SAME session. Issuing both
			// via the pooled db.Exec could draw different connections,
			// leaving the (empty) probe table lingering on the first for
			// the process lifetime. No schema side effects if the probe
			// fails; cheap if it succeeds; failure swallows and returns
			// nil (graceful degradation — the search API 503s if
			// tracks_fts is absent).
			// Bound the whole probe (conn checkout + CREATE/DROP) so a
			// pathologically locked/unresponsive DB fails gracefully
			// (FTS5 disabled) instead of wedging startup. The probe is an
			// in-memory temp-table op — microseconds normally — so 5s only
			// fires on a genuine hang.
			probeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			conn, connErr := db.Conn(probeCtx)
			if connErr != nil {
				logger.Warn("FTS5 probe: checkout connection", "err", connErr.Error())
				return nil
			}
			// `defer conn.Close()` inside a scoped func: panic-safe (a
			// future ExecContext that panics still releases the connection)
			// AND returns it to the pool BEFORE the O(N) tracks_fts backfill
			// below runs on the pool, rather than holding it idle.
			probeErr := func() error {
				defer conn.Close()
				if _, err := conn.ExecContext(probeCtx, `CREATE VIRTUAL TABLE temp.__fts5_probe USING fts5(x)`); err != nil {
					return err
				}
				_, _ = conn.ExecContext(probeCtx, `DROP TABLE temp.__fts5_probe`)
				return nil
			}()
			if probeErr != nil {
				logger.Warn("FTS5 unavailable; library search will be disabled",
					"err", probeErr.Error())
				return nil
			}

			// FTS5 confirmed. Create the real table + triggers.
			// IF NOT EXISTS on all DDL — defends against partial-apply
			// resumes (migration aborted mid-step, version stamp not
			// bumped, retry sees existing artefacts).
			ddl := `
			CREATE VIRTUAL TABLE IF NOT EXISTS tracks_fts USING fts5(
				path, title, artist, album,
				tokenize='unicode61 remove_diacritics 2'
			);
			CREATE TRIGGER IF NOT EXISTS tracks_fts_ai AFTER INSERT ON tracks BEGIN
				INSERT INTO tracks_fts(path, title, artist, album) VALUES (
					new.path,
					COALESCE(json_extract(new.tags_json, '$.title'), ''),
					COALESCE(json_extract(new.tags_json, '$.artist'), ''),
					COALESCE(json_extract(new.tags_json, '$.album'), '')
				);
			END;
			CREATE TRIGGER IF NOT EXISTS tracks_fts_au AFTER UPDATE ON tracks BEGIN
				DELETE FROM tracks_fts WHERE path = old.path;
				INSERT INTO tracks_fts(path, title, artist, album) VALUES (
					new.path,
					COALESCE(json_extract(new.tags_json, '$.title'), ''),
					COALESCE(json_extract(new.tags_json, '$.artist'), ''),
					COALESCE(json_extract(new.tags_json, '$.album'), '')
				);
			END;
			CREATE TRIGGER IF NOT EXISTS tracks_fts_ad AFTER DELETE ON tracks BEGIN
				DELETE FROM tracks_fts WHERE path = old.path;
			END;
			`
			if _, err := db.Exec(ddl); err != nil {
				return fmt.Errorf("create tracks_fts table+triggers: %w", err)
			}

			// Backfill — only if FTS table is empty. The version stamp
			// only bumps after this post() succeeds, so a retry after
			// partial-success would see a non-empty FTS table here and
			// skip; that's correct (every prior INSERT was atomic at
			// the SQL level).
			var ftsCount int
			if err := db.QueryRow(`SELECT COUNT(*) FROM tracks_fts`).Scan(&ftsCount); err != nil {
				return fmt.Errorf("probe tracks_fts count: %w", err)
			}
			if ftsCount == 0 {
				if _, err := db.Exec(`
					INSERT INTO tracks_fts(path, title, artist, album)
					SELECT path,
					       COALESCE(json_extract(tags_json, '$.title'), ''),
					       COALESCE(json_extract(tags_json, '$.artist'), ''),
					       COALESCE(json_extract(tags_json, '$.album'), '')
					FROM tracks
				`); err != nil {
					return fmt.Errorf("backfill tracks_fts: %w", err)
				}
			}
			return nil
		},
	},
	{
		version: 8,
		name:    "scope tracks_fts_au trigger to indexed columns (v1.4 followup)",
		// The v7 tracks_fts_au trigger fired on EVERY UPDATE to
		// `tracks` — including hot-path counter writes
		// (`missing_count`, `indexed_at`) that don't change any
		// FTS-indexed column. Each write triggered a redundant
		// DELETE-then-INSERT pair on `tracks_fts`, which on a 50k-row
		// library compounds during scan / enrich loops. CodeRabbit
		// caught it post-merge on PR #243.
		//
		// Fix: drop the broad trigger + recreate with `AFTER UPDATE
		// OF path, tags_json` so only column changes that actually
		// affect FTS content fire the trigger.
		//
		// Probe-gated like v7: if FTS5 isn't available, this is a
		// no-op (the trigger doesn't exist to drop, the table
		// doesn't exist to scope; the search API stays disabled).
		sql: `-- probe-gated; runs in post()`,
		post: func(db *sql.DB) error {
			// If tracks_fts wasn't created in v7 (FTS5 unavailable),
			// the trigger doesn't exist either. The DROP is harmless
			// (IF EXISTS), and the CREATE is skipped via the
			// existence probe below.
			var ftsTableCount int
			if err := db.QueryRow(`
				SELECT COUNT(*) FROM sqlite_master
				 WHERE type='table' AND name='tracks_fts'
			`).Scan(&ftsTableCount); err != nil {
				return fmt.Errorf("probe tracks_fts existence: %w", err)
			}
			if ftsTableCount == 0 {
				return nil // FTS5 unavailable, nothing to scope.
			}
			ddl := `
			DROP TRIGGER IF EXISTS tracks_fts_au;
			CREATE TRIGGER IF NOT EXISTS tracks_fts_au
			  AFTER UPDATE OF path, tags_json ON tracks BEGIN
				DELETE FROM tracks_fts WHERE path = old.path;
				INSERT INTO tracks_fts(path, title, artist, album) VALUES (
					new.path,
					COALESCE(json_extract(new.tags_json, '$.title'), ''),
					COALESCE(json_extract(new.tags_json, '$.artist'), ''),
					COALESCE(json_extract(new.tags_json, '$.album'), '')
				);
			END;
			`
			if _, err := db.Exec(ddl); err != nil {
				return fmt.Errorf("re-scope tracks_fts_au trigger: %w", err)
			}
			return nil
		},
	},
	{
		version: 9,
		name:    "upscale_batches.skipped_files (v1.5 inspector skip-reason)",
		// Additive column: persists the number of tracks that
		// `Coordinator.Submit` / `SubmitOptimize` saw in the
		// projection but did NOT enqueue (failed `OptimizeEligible`,
		// were DSD, had zero / missing rate-or-bits, source format
		// already at target, etc.). Distinct from `total_files`
		// (which equals the EnqueuedCount on the live row) and
		// from `failed_files` (per-job SoX failures during the run).
		//
		// Operators looking at the Jobs page row for a batch that
		// "completed 0/0" previously had no way to distinguish
		// "empty folder" from "every track ineligible" from "every
		// track already had a variant". The skip-count closes that
		// gap — the admin Jobs page surfaces "X tracks skipped" as
		// a sub-line on the row whenever this column is non-zero.
		//
		// SQLite `ALTER TABLE ADD COLUMN ... DEFAULT 0` is constant-
		// time (doesn't rewrite existing rows). Backfill is implicit:
		// pre-migration rows get 0, which is harmless — the UI only
		// renders the sub-line when `SkippedFiles > 0`, so legacy
		// rows look identical to the pre-feature shape.
		//
		// **Idempotency: ALTER lives in post(), not in `sql`.** Same
		// rationale as the v5 docblock: if a partial-apply scenario
		// commits the column but crashes before `user_version` is
		// bumped, the next boot retries — and `ALTER TABLE ADD COLUMN`
		// errors "duplicate column name" on a column that already
		// exists. Doing it in post() with error-tolerant
		// `_, _ = db.Exec(...)` makes the step re-runnable.
		sql: `-- column added in post() for idempotency; see migration v9 docblock`,
		post: func(db *sql.DB) error {
			// Idempotent ALTER — "duplicate column" is the expected
			// no-op when the prior run committed the column already.
			_, _ = db.Exec(`ALTER TABLE upscale_batches ADD COLUMN skipped_files INTEGER NOT NULL DEFAULT 0`)
			return nil
		},
	},
	{
		version: 10,
		name:    "device_registrations (cross-bridge backup/telemetry foundation)",
		// Per-device identity table backing playlist backup + playback
		// telemetry (both keyed on the client's durable, device-local
		// recovery token — NOT the ephemeral auth.Token.ID, which is
		// re-minted on every re-pairing). `device_token` is the iOS
		// Keychain recovery token (high-entropy hex, kSecAttrSynchronizable
		// =false). `token_id` is the auth token currently presenting that
		// device_token — updated on every authed request (self-healing
		// rebind) so a re-pair re-attaches prior backups without operator
		// intervention. `device_name` is best-effort: empty on the
		// header-path upsert (regular requests carry no name), populated
		// at pairing-approval time from the join request's deviceName.
		//
		// Append-only / idempotent per the ladder contract.
		sql: `
		CREATE TABLE IF NOT EXISTS device_registrations (
			device_token  TEXT PRIMARY KEY,
			token_id      TEXT NOT NULL,
			device_name   TEXT NOT NULL DEFAULT '',
			first_seen_at INTEGER NOT NULL,
			last_seen_at  INTEGER NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_device_reg_token_id ON device_registrations(token_id);
		`,
	},
	{
		version: 11,
		name:    "playlists + playlist_items (cross-bridge backup safe)",
		// Per-device playlist backups. The bridge is a safe, NOT a player:
		// a playlist may mix tracks from several bridges + local/SMB, and
		// foreign items are stored as OPAQUE references the bridge never
		// resolves or serves — iOS re-resolves them locally on restore.
		//
		// `playlists.id` is the client's own stable UUID (lowercased),
		// scoped per device_token. `last_modified_at` is the client's
		// wall-clock UnixNano, used only as a backup-hygiene LWW guard (a
		// strictly-older PUT is bounced 409 with the server copy).
		// `deleted` is a tombstone so a delete propagates instead of a
		// silent reappear on the next backup sweep.
		//
		// playlist_items: each row is EITHER local (`path` set, resolvable
		// on this bridge) OR foreign (`origin_fingerprint`+`origin_path`,
		// where origin_fingerprint is the owning bridge's cert fp or a
		// 'local'/'smb' sentinel). `title`/`artist` are render fallback for
		// the admin surface. `position` is the authoritative 0-based order.
		//
		// Append-only / idempotent per the ladder contract.
		sql: `
		CREATE TABLE IF NOT EXISTS playlists (
			id               TEXT PRIMARY KEY,
			device_token     TEXT NOT NULL,
			name             TEXT NOT NULL,
			last_modified_at INTEGER NOT NULL,
			updated_at       INTEGER NOT NULL,
			deleted          INTEGER NOT NULL DEFAULT 0
		);
		CREATE INDEX IF NOT EXISTS idx_playlists_device ON playlists(device_token);

		CREATE TABLE IF NOT EXISTS playlist_items (
			playlist_id        TEXT NOT NULL,
			position           INTEGER NOT NULL,
			path               TEXT,
			origin_fingerprint TEXT,
			origin_path        TEXT,
			title              TEXT,
			artist             TEXT,
			PRIMARY KEY (playlist_id, position),
			FOREIGN KEY (playlist_id) REFERENCES playlists(id) ON DELETE CASCADE
		);
		`,
	},
	{
		version: 12,
		name:    "playback_history (opt-in, owner-visible telemetry)",
		// Per-device playback telemetry, scoped to the device_token. Owner-
		// visible only (loopback admin) — never exposed off-host. Opt-in on
		// the iOS side; events queue offline-first there and drain in
		// batches to POST /v1/history/batch.
		//
		// `duration_used` is REAL (seconds actually listened) — scanned into
		// a Go float64, never an int, so fractional skip seconds survive.
		// `started_at` / `received_at` are UnixNano. `is_dop` is 0/1.
		// AUTOINCREMENT id keeps a stable cursor for paginated admin reads.
		//
		// Append-only / idempotent per the ladder contract.
		sql: `
		CREATE TABLE IF NOT EXISTS playback_history (
			id             INTEGER PRIMARY KEY AUTOINCREMENT,
			device_token   TEXT NOT NULL,
			path           TEXT NOT NULL,
			started_at     INTEGER NOT NULL,
			duration_used  REAL    NOT NULL,
			codec          TEXT,
			variant_id     TEXT,
			iface_type     TEXT,
			device_name    TEXT,
			output_rate    INTEGER,
			is_dop         INTEGER NOT NULL DEFAULT 0,
			received_at    INTEGER NOT NULL
		);
		-- Index matches ListHistory's WHERE device_token = ? ORDER BY id DESC
		-- cursor paging (id is monotonic with insert order); a started_at
		-- index would force a filesort there (Gemini on PR #336).
		CREATE INDEX IF NOT EXISTS idx_history_device_id ON playback_history(device_token, id DESC);
		CREATE INDEX IF NOT EXISTS idx_history_path ON playback_history(path);
		`,
	},
	{
		version: 13,
		name:    "upnp_track_routing (upstream MediaServer ingestion sidecar)",
		// Routing sidecar for tracks ingested from an upstream UPnP
		// MediaServer (e.g. the Chord 2Go's MiniDLNA). The wire `Track`
		// row in `tracks` is unchanged — its `path` is the LOAD-BEARING
		// STABLE identity derived from the upstream's filesystem-tree
		// view (Browse Folders), and trackID hashes on that. This
		// sidecar carries the VOLATILE locators the file proxy uses to
		// re-resolve bytes at fetch time: the server UDN, the
		// ContentDirectory ObjectID, and the last-known <res> URL.
		//
		// `source_path` PRIMARY KEY matches `tracks.path` exactly. The
		// FK ON DELETE CASCADE lets DeleteTrack / DeleteTracksByPrefix
		// reap the routing row alongside the track without an explicit
		// orphan-sweep. (SQLite enforces FKs only when
		// `PRAGMA foreign_keys = ON` — the bridge already runs with
		// foreign_keys enabled in store.go's OpenStore.)
		//
		// Index on (server_udn, last_seen_at) powers the per-server
		// reconcile sweep (tracks no longer seen in the current walk
		// generation drop from the manifest).
		//
		// Append-only / idempotent per the ladder contract.
		sql: `
		CREATE TABLE IF NOT EXISTS upnp_track_routing (
			source_path       TEXT PRIMARY KEY,
			server_udn        TEXT NOT NULL,
			object_id         TEXT NOT NULL,
			parent_object_id  TEXT NOT NULL DEFAULT '',
			res_url           TEXT NOT NULL,
			protocol_info     TEXT NOT NULL DEFAULT '',
			last_seen_at      INTEGER NOT NULL,
			FOREIGN KEY (source_path) REFERENCES tracks(path) ON DELETE CASCADE
		);
		CREATE INDEX IF NOT EXISTS idx_upnp_routing_server_seen
			ON upnp_track_routing(server_udn, last_seen_at);
		`,
	},
	{
		version: 14,
		name:    "track_analysis (offline audio analysis sidecars)",
		// Per-track offline audio-analysis results produced by
		// `bridge analyze`. Phase 1 carries only the waveform sidecar
		// pointer + content tag; a later phase ALTERs this table to add
		// signal-derived scalars (integrated LUFS / ReplayGain / key /
		// tempo) — keep new columns additive with DEFAULTs so the ladder
		// stays append-only and idempotent.
		//
		// `source_path` PRIMARY KEY matches `tracks.path` exactly. FK ON
		// DELETE CASCADE reaps the row when the parent track is deleted;
		// the on-disk waveform FILE is unlinked explicitly by DeleteTrack
		// / DeleteTracksByPrefix / WipeAllTracks (CASCADE drops the row
		// but not the sidecar — same contract as track_variants).
		//
		// `waveform_path` is the absolute on-disk path (authoritative;
		// never recomputed at read time, so operators can relocate
		// <dataDir>/waveforms/). `waveform_tag` is 8 hex of the sidecar
		// bytes' SHA-256 — spliced onto Track.WaveformTag and used by iOS
		// as an immutable-cache key. `source_mtime_ns` + `source_size`
		// drive the scan-skip gate and the serving-time freshness check.
		// `schema_version` lets a future waveform-format change
		// invalidate prior sidecars without a migration.
		//
		// Append-only / idempotent per the ladder contract.
		sql: `
		CREATE TABLE IF NOT EXISTS track_analysis (
			source_path      TEXT PRIMARY KEY,
			waveform_path    TEXT NOT NULL DEFAULT '',
			waveform_tag     TEXT NOT NULL DEFAULT '',
			waveform_size    INTEGER NOT NULL DEFAULT 0,
			source_mtime_ns  INTEGER NOT NULL,
			source_size      INTEGER NOT NULL,
			schema_version   TEXT NOT NULL DEFAULT '',
			created_at       INTEGER NOT NULL,
			FOREIGN KEY (source_path) REFERENCES tracks(path) ON DELETE CASCADE
		);
		`,
	},
	{
		version: 15,
		name:    "track_analysis unicode-lower lookup index",
		// LookupAnalysis falls back to
		// `unicode_lower(source_path) = unicode_lower(?)` for iOS-shaped
		// lowercase paths; v14 only has the PRIMARY KEY on source_path, so
		// that fold degrades to a table scan as analysis rows grow (25k+
		// on a large library). This functional index mirrors the v4
		// `idx_track_variants_source_path_unicode_lower` exactly — same
		// Go-registered deterministic `unicode_lower` scalar, same
		// build-once-on-first-query cost. Appended per the ladder
		// convention (v14 already shipped). (CodeRabbit on #395.)
		sql: `
		CREATE INDEX IF NOT EXISTS idx_track_analysis_source_path_unicode_lower
			ON track_analysis(unicode_lower(source_path));
		`,
	},
	{
		version: 16,
		name:    "track_analysis.replaygain_track_db (signal-derived loudness)",
		// First of the v14-anticipated signal-derived scalars: the EBU
		// R128 / ReplayGain 2.0 track gain (dB to the -18 LUFS reference)
		// computed by `bridge analyze` from a channel-aware decode.
		//
		// **NULLABLE on purpose** — NULL means "loudness not yet computed
		// for this row", DISTINCT from a real 0.0 dB gain. That sentinel
		// is load-bearing: the scan-skip gate re-analyzes a waveform-fresh
		// row whose loudness IS NULL (rows that predate this column), so
		// the existing 25k+ analyzed library backfills loudness on the
		// next pass without invalidating its waveforms. A NOT NULL DEFAULT
		// would erase that distinction and the backfill would never fire.
		//
		// Spliced onto Track.ReplayGainTrackDB at read time ONLY when the
		// source carries no ReplayGain tag (curated tags always win).
		//
		// **Idempotency: ALTER lives in post(), not in `sql`.** Same
		// rationale as the v9 docblock — a crash after the column commits
		// but before the user_version bump retries on next boot, and a
		// bare `ALTER ... ADD COLUMN` errors "duplicate column name".
		//
		// Swallow ONLY that specific error (the idempotent re-run) and
		// surface everything else: a lock / I/O / disk-full during the
		// ALTER must NOT be masked behind a bumped user_version + a
		// missing column (which would break every later query referencing
		// the column). This is the precise form of the bare
		// `_, _ = db.Exec(...)` used by v5/v9 — prefer it for new
		// migrations. (Gemini on #396.)
		sql: `-- column added in post() for idempotency; see migration v9 docblock`,
		post: func(db *sql.DB) error {
			if _, err := db.Exec(`ALTER TABLE track_analysis ADD COLUMN replaygain_track_db REAL`); err != nil &&
				!strings.Contains(err.Error(), sqliteErrDuplicateColumn) {
				return err
			}
			return nil
		},
	},
	{
		version: 17,
		name:    "track_analysis.key_root/key_mode/bpm (signal-derived key + tempo)",
		// Estimated musical key (Krumhansl-Schmuckler) + tempo (onset
		// autocorrelation), the second batch of v14-anticipated signal-
		// derived scalars. All three NULLABLE — NULL = "not estimated"
		// (too little signal / pre-column row), the same backfill sentinel
		// as replaygain_track_db. key_root is 0..11 (C=0), key_mode is
		// "major"/"minor", bpm is integer. Spliced onto Track at read
		// time: key always (no tag source today), bpm only when the source
		// has no BPM tag.
		//
		// **Idempotency: ALTERs live in post()** with the same precise
		// "duplicate column name"-only swallow as v16 — each column is
		// independent, so a crash partway re-applies cleanly and a real
		// lock / I/O error surfaces instead of being masked.
		sql: `-- columns added in post() for idempotency; see migration v9/v16 docblock`,
		post: func(db *sql.DB) error {
			for _, stmt := range []string{
				`ALTER TABLE track_analysis ADD COLUMN key_root INTEGER`,
				`ALTER TABLE track_analysis ADD COLUMN key_mode TEXT`,
				`ALTER TABLE track_analysis ADD COLUMN bpm INTEGER`,
			} {
				if _, err := db.Exec(stmt); err != nil &&
					!strings.Contains(err.Error(), sqliteErrDuplicateColumn) {
					return err
				}
			}
			return nil
		},
	},
	{
		version: 18,
		name:    "smart_playlists (generated dynamic-feed cache)",
		// Precomputed cache of server-generated smart/dynamic playlists
		// (Heavy Rotation, Auto Mix, Forgotten Favorites, …), rebuilt by
		// the daily runSmartPlaylistRegenerator and served verbatim by
		// GET /v1/smart-playlists. **DISTINCT from the `playlists` table**:
		// that one is the LWW user-backup store (device-authored,
		// restore-on-reinstall, last-write-wins guard); this one is
		// ephemeral, derived, and REPLACED WHOLESALE each regeneration —
		// never device-authored, no LWW. Keeping them separate avoids
		// polluting the backup store with generated feeds.
		//
		// `slug` is the stable per-family id the homepage binds rows to.
		// `items_json` is the ordered item list — or, for the time-of-day
		// family, the per-UTC-hour pools the handler shifts to the
		// device's local hour — as a JSON blob: read whole, replaced
		// whole, never queried by item, so a blob (not a child table) is
		// the right shape (same rationale as tags_json). The table holds
		// only a handful of families so no index is needed.
		//
		// Append-only / idempotent per the ladder contract.
		sql: `
		CREATE TABLE IF NOT EXISTS smart_playlists (
			slug         TEXT    PRIMARY KEY,
			kind         TEXT    NOT NULL,
			title        TEXT    NOT NULL,
			subtitle     TEXT    NOT NULL DEFAULT '',
			position     INTEGER NOT NULL DEFAULT 0,
			refreshed_at INTEGER NOT NULL,
			items_json   BLOB    NOT NULL
		);
		`,
	},
	{
		version: 19,
		name:    "playlist_covers (operator-uploaded custom cover art)",
		// Operator-uploaded cover images for smart-mix families
		// (scope 'smartmix', key = family slug) and backed-up user
		// playlists (scope 'playlist', key = playlist id). The resized
		// JPEG bytes live on disk under <DataDir>/playlist-covers/; this
		// table maps a (scope,key) to the stored image's content hash +
		// extension so the wire DTO can advertise `imageHash` and iOS can
		// cache-bust on re-upload. Pruned per-row on playlist delete /
		// family retirement (no orphaned mappings — the on-disk JPEG is
		// removed alongside). Append-only / idempotent per the ladder.
		sql: `
		CREATE TABLE IF NOT EXISTS playlist_covers (
			scope      TEXT    NOT NULL,
			key        TEXT    NOT NULL,
			image_hash TEXT    NOT NULL,
			ext        TEXT    NOT NULL DEFAULT 'jpg',
			updated_at INTEGER NOT NULL,
			PRIMARY KEY (scope, key)
		);
		`,
	},
	{
		version: 20,
		name:    "smart_playlists.energy_json/modal_rate_hz (waveform-signed-cover halo data)",
		// Per-family energy envelope (a normalized 0..1 loudness contour
		// across member tracks) + the mix's modal sample rate, derived by the
		// regenerator and served on GET /v1/smart-playlists so iOS renders the
		// "waveform-signed cover" halo — a spline drawn from the mix's own
		// audio energy, glowing in its modal-rate Hugo-2 LED color — without a
		// second round-trip. energy_json is the JSON-encoded []float64 (read
		// whole, replaced whole, like items_json); an absent/empty value tells
		// the wire handler to fall back to the iOS seeded waveform.
		// modal_rate_hz 0 = "unknown rate" (fixed family color).
		//
		// **Idempotency: ALTERs live in post()** with the same precise
		// "duplicate column name"-only swallow as v16/v17.
		sql: `-- columns added in post() for idempotency; see migration v9/v16 docblock`,
		post: func(db *sql.DB) error {
			for _, stmt := range []string{
				`ALTER TABLE smart_playlists ADD COLUMN energy_json BLOB`,
				`ALTER TABLE smart_playlists ADD COLUMN modal_rate_hz INTEGER NOT NULL DEFAULT 0`,
			} {
				if _, err := db.Exec(stmt); err != nil &&
					!strings.Contains(err.Error(), sqliteErrDuplicateColumn) {
					return err
				}
			}
			return nil
		},
	},
	{
		version: 21,
		name:    "release_atlas + artist_atlas (Phase 2 rich-tier metadata cache)",
		// MBID-keyed caches for Atlas-sourced rich metadata pushed by the
		// closed-source iOS app via POST /v1/atlas-ingest and served back via
		// GET /v1/atlas-meta/{release,artist}/{mbid}. Standalone (NOT spliced
		// into tracks/tags_json) so a re-scan never wipes them and the streamed
		// manifest stays lean. found=0 is a TOMBSTONE (the app checked Atlas and
		// it had nothing) so obscure releases aren't re-queried every view.
		// genres_json is a JSON []string. ingested_at is UnixNano, bridge-
		// stamped on every upsert.
		sql: `
		CREATE TABLE IF NOT EXISTS release_atlas (
			release_mbid TEXT PRIMARY KEY,
			description  TEXT NOT NULL DEFAULT '',
			record_label TEXT NOT NULL DEFAULT '',
			genres_json  TEXT NOT NULL DEFAULT '[]',
			found        INTEGER NOT NULL DEFAULT 0,
			atlas_etag   TEXT NOT NULL DEFAULT '',
			ingested_at  INTEGER NOT NULL
		);
		CREATE TABLE IF NOT EXISTS artist_atlas (
			artist_mbid TEXT PRIMARY KEY,
			bio         TEXT NOT NULL DEFAULT '',
			bio_summary TEXT NOT NULL DEFAULT '',
			genres_json TEXT NOT NULL DEFAULT '[]',
			found       INTEGER NOT NULL DEFAULT 0,
			atlas_etag  TEXT NOT NULL DEFAULT '',
			ingested_at INTEGER NOT NULL
		);
		`,
	},
	{
		version: 22,
		name:    "attribution columns on release_atlas + artist_atlas (Phase A4)",
		// Per-field attribution for the multi-source Atlas convergence: the
		// winning album description / artist bio carries the SOURCE it came from
		// (wiki / bandcamp / lastfm / tadb / qobuz) + that source's canonical URL,
		// so iOS can render "Read more on <source>" for CC-BY-SA / ToS compliance.
		// release: description_source(_url); artist: bio_source(_url). Both the
		// harvest sink (atlasHarvestSink → UpsertArtistAtlasMeta) and the ferry
		// ingest (POST /v1/atlas-ingest) populate them.
		//
		// **Idempotency: ALL ALTERs live in post(), not `sql`** — same contract as
		// migration v5: migrate() short-circuits on the first `sql` ExecContext
		// error, so a partial-apply (some columns committed, restart) must not
		// hit a non-swallowed "duplicate column". `sql` is a harmless comment;
		// post() does the real ALTERs with error-tolerant `_, _ = db.Exec(...)`.
		sql: `-- columns added in post() for idempotency; see migration v22 docblock`,
		post: func(db *sql.DB) error {
			// Idempotent AND error-surfacing — unlike the older swallow-all v5
			// form, add each column only when PRAGMA table_info shows it absent,
			// and propagate a real ALTER failure so migrate() does NOT advance
			// user_version over a partial schema (Gemini HIGH + CodeRabbit on PR
			// #410). The column-check form matters MORE here than for v5: the v5
			// scanner columns are written every pass (a missing one surfaces at
			// once), but these atlas columns are written only on a (possibly rare)
			// Atlas ingest, so a partial migration could sit silent for a long
			// time then break the first ingest with "no such column".
			for _, a := range []struct{ table, col string }{
				{"release_atlas", "description_source"},
				{"release_atlas", "description_source_url"},
				{"artist_atlas", "bio_source"},
				{"artist_atlas", "bio_source_url"},
			} {
				exists, err := atlasColumnExists(db, a.table, a.col)
				if err != nil {
					return fmt.Errorf("inspect %s.%s: %w", a.table, a.col, err)
				}
				if exists {
					continue
				}
				// Table/column names are compile-time constants — PRAGMA / ALTER
				// don't accept a bound identifier, so they're formatted in; no
				// user input reaches this path.
				if _, err := db.Exec("ALTER TABLE " + a.table + " ADD COLUMN " + a.col + " TEXT NOT NULL DEFAULT ''"); err != nil {
					return fmt.Errorf("add %s.%s: %w", a.table, a.col, err)
				}
			}
			return nil
		},
	},
	{
		version: 23,
		name:    "artwork_version column on tracks (cover cache-bust)",
		// A content marker for the cover served at /v1/artwork/{artworkMBID},
		// set when a premium cover is (re)fetched for a UUID MBID — whose URL
		// is stable while its bytes change (CAA → premium). The manifest
		// surfaces it (Track.ArtworkVersion) so iOS can invalidate its
		// albumID-keyed artwork cache when a cover upgrades; local-<sha256>
		// MBIDs already encode content so they leave it NULL. Column-only
		// (spliced at read, never in tags_json). Idempotent via post() + the
		// table_info check — same no-swallowed-ALTER contract as v22.
		sql: `-- column added in post() for idempotency; see migration v23 docblock`,
		post: func(db *sql.DB) error {
			exists, err := atlasColumnExists(db, "tracks", "artwork_version")
			if err != nil {
				return fmt.Errorf("inspect tracks.artwork_version: %w", err)
			}
			if exists {
				return nil
			}
			if _, err := db.Exec("ALTER TABLE tracks ADD COLUMN artwork_version TEXT"); err != nil {
				return fmt.Errorf("add tracks.artwork_version: %w", err)
			}
			return nil
		},
	},
	{
		version: 24,
		name:    "booklets table + release-mbid functional index + tracks.booklet_tag",
		// PDF album booklets (v1.8): per-release availability + fetch state
		// learned from Atlas via the harvest credential (booklets table), a
		// functional index on $.musicBrainzAlbumID so the whole-album
		// booklet_tag bump (SetBookletTagAndBumpIndex) is index-backed
		// instead of a table scan, and the column-only tracks.booklet_tag
		// wire marker (spliced at read like artwork_version, never in
		// tags_json). Index FIRST, all DDL idempotent (IF NOT EXISTS) per
		// the migration-ladder contract; the ADD COLUMN rides post() with
		// the same no-swallowed-ALTER shape as v22/v23.
		sql: `
			CREATE INDEX IF NOT EXISTS idx_tracks_release_mbid
				ON tracks(json_extract(tags_json, '$.musicBrainzAlbumID'));
			CREATE TABLE IF NOT EXISTS booklets (
				release_mbid   TEXT PRIMARY KEY,
				available      INTEGER NOT NULL DEFAULT 0,
				etag           TEXT NOT NULL DEFAULT '',
				bytes          INTEGER NOT NULL DEFAULT 0,
				check_attempts INTEGER NOT NULL DEFAULT 0,
				checked_at     INTEGER NOT NULL,
				fetched_at     INTEGER
			);
		`,
		post: func(db *sql.DB) error {
			exists, err := atlasColumnExists(db, "tracks", "booklet_tag")
			if err != nil {
				return fmt.Errorf("inspect tracks.booklet_tag: %w", err)
			}
			if exists {
				return nil
			}
			if _, err := db.Exec("ALTER TABLE tracks ADD COLUMN booklet_tag TEXT"); err != nil {
				return fmt.Errorf("add tracks.booklet_tag: %w", err)
			}
			return nil
		},
	},
	{
		// v25: format-fact columns on tracks (sample_rate /
		// bits_per_sample / is_dsd / codec), stamped at every upsert
		// and backfilled once from tags_json here.
		//
		// COLUMN-TRUTH CONTRACT: these are query ACCELERATORS only —
		// they let the admin inspector's coverage rollups evaluate
		// transcode-eligibility predicates with plain-column SQL
		// instead of json_extract on the browse hot path. Go readers
		// (GetTrack / ListTracks / every wire path) keep reading
		// tags_json; the columns are never spliced onto wire output
		// and MUST NOT gain json tags anywhere (same class as the
		// mtime_ns column gotcha — tags_json remains read-truth).
		//
		// The backfill touches ONLY the four new columns — never
		// enriched_at (the enricher's queue driver) or indexed_at
		// (the iOS delta-sync clock). One full-table UPDATE, one-time
		// at boot (seconds on a 50k-row library; transient WAL growth
		// of ~rowcount × tens of bytes).
		version: 25,
		name:    "tracks format-fact columns + backfill",
		sql:     `-- columns added idempotently in post(); see v25 docblock`,
		post: func(db *sql.DB) error {
			for _, a := range []struct{ col, typ string }{
				{"sample_rate", "INTEGER"},
				{"bits_per_sample", "INTEGER"},
				{"is_dsd", "INTEGER"},
				{"codec", "TEXT"},
			} {
				exists, err := atlasColumnExists(db, "tracks", a.col)
				if err != nil {
					return fmt.Errorf("inspect tracks.%s: %w", a.col, err)
				}
				if exists {
					continue
				}
				if _, err := db.Exec("ALTER TABLE tracks ADD COLUMN " + a.col + " " + a.typ); err != nil {
					return fmt.Errorf("add tracks.%s: %w", a.col, err)
				}
			}
			return backfillFormatColumns(db)
		},
	},
	{
		// v26: rebuild every functional index embedding unicode_lower.
		// unicode_lower() now NFC-composes its output (see
		// internal/manifest/sqlfunc.go; 2026-07-21 review, M9) so iOS's
		// NFC-normalised lookup shape matches paths the scanner stored
		// in NFD (files migrated from HFS+ or synced from Linux/NAS
		// onto a Mac). Functional indexes persist the function's output
		// at build time, so an index built by the pre-NFC function
		// keeps NFD-keyed entries for those rows and the new function
		// alone can't fix the lookup — the indexes must be rebuilt.
		//
		// All THREE indexes that embed unicode_lower are rebuilt: the
		// two v4 ones the review called out (tracks.path,
		// track_variants.source_path) plus the v15
		// track_analysis.source_path index, which shares the miss
		// class (LookupAnalysis on an accented NFD path).
		//
		// DROP-then-CREATE (same shape as v4) rather than REINDEX:
		// both rebuild from current data, but the ladder's established
		// idiom re-applies cleanly if a crash lands between statements.
		// **Index-build cost**: same order as v4/v15 — a few hundred ms
		// on a 50k-track library, paid once at first launch after
		// upgrade.
		version: 26,
		name:    "rebuild unicode_lower indexes for NFC composition",
		sql: `
		DROP INDEX IF EXISTS idx_tracks_path_unicode_lower;
		DROP INDEX IF EXISTS idx_track_variants_source_path_unicode_lower;
		DROP INDEX IF EXISTS idx_track_analysis_source_path_unicode_lower;
		CREATE INDEX IF NOT EXISTS idx_tracks_path_unicode_lower
			ON tracks(unicode_lower(path));
		CREATE INDEX IF NOT EXISTS idx_track_variants_source_path_unicode_lower
			ON track_variants(unicode_lower(source_path), variant_id);
		CREATE INDEX IF NOT EXISTS idx_track_analysis_source_path_unicode_lower
			ON track_analysis(unicode_lower(source_path));
		`,
	},
	{
		// v27: per-track extractor-version stamp for self-healing tag
		// re-extraction. `extractor_version` records the
		// manifest.ExtractorVersion that produced the row's tags; the
		// scan-skip gate (scanner.go) re-extracts any row whose stamp is
		// < the current constant, so a tag-extraction fix (e.g. the MP4 ©
		// atom canonicalization that recovers M4A year / composer /
		// multi-value artist) self-applies on the next scan with no
		// explicit backfill. NOT NULL DEFAULT 0 is a constant-time ADD
		// COLUMN; every existing row reads 0, which is < ExtractorVersion
		// (>= 1), so the first post-upgrade scan re-extracts the whole
		// library once, then size+mtime skips resume. Mirrors the
		// analyze.WaveformSchemaVersion stamp idiom.
		version: 27,
		name:    "tracks extractor_version stamp",
		sql:     `-- column added idempotently in post(); see v27 docblock`,
		post: func(db *sql.DB) error {
			exists, err := atlasColumnExists(db, "tracks", "extractor_version")
			if err != nil {
				return fmt.Errorf("inspect tracks.extractor_version: %w", err)
			}
			if exists {
				return nil
			}
			if _, err := db.Exec("ALTER TABLE tracks ADD COLUMN extractor_version INTEGER NOT NULL DEFAULT 0"); err != nil {
				return fmt.Errorf("add tracks.extractor_version: %w", err)
			}
			return nil
		},
	},
	{
		// v28: provenance for MBIDs written by the acoustic-fingerprinting
		// fallback. Holds the AcoustID cluster ID that produced the write.
		//
		// COLUMN ONLY. It must never gain a `json:` tag and must never be
		// spliced onto wire output — same rule as the v25 format-fact
		// columns. That keeps it off the protocol entirely: no
		// ProtocolVersion bump, no PROTOCOL.md change, no iOS mirror.
		//
		// It exists because a fingerprint match has a residual error rate
		// that text matching does not. Without provenance, an MBID written
		// from audio is indistinguishable from one written from tags,
		// forever — so there is no way to audit the feature's output or undo
		// it selectively. Presence alone gives a one-statement undo; the
		// value lets a later pass re-check a link against AcoustID once
		// upstream corrections land.
		version: 28,
		name:    "tracks acoustid_match provenance",
		sql:     `-- column added idempotently in post(); see v28 docblock`,
		post: func(db *sql.DB) error {
			exists, err := atlasColumnExists(db, "tracks", "acoustid_match")
			if err != nil {
				return fmt.Errorf("inspect tracks.acoustid_match: %w", err)
			}
			if exists {
				return nil
			}
			if _, err := db.Exec("ALTER TABLE tracks ADD COLUMN acoustid_match TEXT NOT NULL DEFAULT ''"); err != nil {
				return fmt.Errorf("add tracks.acoustid_match: %w", err)
			}
			return nil
		},
	},
	{
		// v29: the wf4 track-quality scalars — true peak (dB, of the
		// 48 kHz analysis rendering, BS.1770-style 4x oversampled), the
		// community DR score, and the FLAC audio-MD5 verification state
		// ("verified"/"mismatch", NULL = not verifiable / not FLAC).
		// Additive with NULL defaults per the v14 docblock's contract;
		// backfill is driven by the WaveformSchemaVersion wf3→wf4 bump
		// (the scan-skip gate re-enqueues every stale-stamped row), not
		// by a NULL sentinel. Uses the v28 atlasColumnExists pre-check
		// form rather than the older duplicate-column error swallow.
		version: 29,
		name:    "track_analysis quality scalars (true peak, DR, audio MD5)",
		sql:     `-- columns added idempotently in post(); see v29 docblock`,
		post: func(db *sql.DB) error {
			for _, col := range []struct{ name, ddl string }{
				{"true_peak_db", "ALTER TABLE track_analysis ADD COLUMN true_peak_db REAL"},
				{"dr_score", "ALTER TABLE track_analysis ADD COLUMN dr_score INTEGER"},
				{"audio_md5_state", "ALTER TABLE track_analysis ADD COLUMN audio_md5_state TEXT"},
			} {
				exists, err := atlasColumnExists(db, "track_analysis", col.name)
				if err != nil {
					return fmt.Errorf("inspect track_analysis.%s: %w", col.name, err)
				}
				if exists {
					continue
				}
				if _, err := db.Exec(col.ddl); err != nil {
					return fmt.Errorf("add track_analysis.%s: %w", col.name, err)
				}
			}
			return nil
		},
	},
	{
		version: 30,
		name:    "track_analysis audio_md5_attempts (bounded transient retry)",
		sql:     `-- column added idempotently in post(); see the comment below`,
		// v30 records how many times the FLAC audio-MD5 pass has failed
		// for a reason that says nothing about the file — a pipe or
		// spawn failure under load, a faulted read on a network mount,
		// a killed child.
		//
		// It exists because a "" verdict is committed WITH the schema
		// stamp, so the scan-skip gate never revisits the row: pre-v30
		// a one-second I/O blip permanently recorded a healthy file as
		// unverifiable, indistinguishable from one that genuinely
		// carries no checksum.
		//
		// A counter rather than a plain retry flag so the retry is
		// BOUNDED. Each retry costs a full re-analysis (the pipeline is
		// one decode, not a resumable stage), and an unbounded one
		// would re-decode every FLAC in the library on every sweep for
		// as long as the condition lasted — trading a wrong scalar for
		// an hourly treadmill.
		//
		// The one-time backfill is the load-bearing part, and DEFAULT 0
		// alone is WRONG for it. The verification pass is FLAC-only, so
		// every MP3 / M4A / WAV / AIFF row also carries an empty
		// verdict — at 0 they all read as "worth another attempt", and
		// since each attempt is a full re-analysis the migration would
		// quietly re-decode most of the library. That is a schema-
		// version bump wearing a different hat.
		//
		// So non-FLAC rows are written straight to the cap: the pass
		// cannot run on them, and asking again would never change that.
		// FLAC rows keep 0 and get their one bounded round, which is
		// the population this feature is actually for. It self-limits —
		// a row that verifies clears to 0, one that cannot be verified
		// is written straight to the cap — so the cost is one extra
		// decode per FLAC currently carrying an empty verdict, once.
		//
		// `lower(...) LIKE` rather than a bare LIKE for the extension
		// match: SQLite's LIKE already folds ASCII case here, but the
		// explicit lower() matches AnalysisCoverage's neighbouring
		// predicates and does not rely on `case_sensitive_like` staying
		// at its default. Getting this backwards is safe in the
		// expensive direction only — a missed row retries once more
		// than needed; a wrongly-capped row silently loses its heal.
		//
		// The backfill runs on EVERY attempt at this migration, NOT only
		// on the one that adds the column — the column-exists guard
		// covers the ALTER alone.
		//
		// migrate() runs `sql`, then `post`, then bumps user_version, all
		// OUTSIDE a transaction, and the ALTER autocommits on its own. So
		// a backfill that fails (SQLITE_BUSY from a second process in
		// OpenStore — a `bridge duplicates` / `bridge status` run against
		// a live DB — disk full, or the process being killed between the
		// two statements) leaves the column present at user_version 29.
		// With the backfill inside the guard, the next start found the
		// column, returned nil without touching a row, and stamped 30
		// over unbackfilled data: every non-FLAC row parked at 0 with a
		// NULL audio_md5_state, which is exactly what
		// AnalysisRow.WantsAudioMD5Retry reads as "worth another
		// attempt" — the whole non-FLAC library re-enqueued for a full
		// decode, the outcome the docblock above says this backfill
		// exists to prevent.
		//
		// Re-running it is safe: it assigns a constant, the bridge
		// refuses to start while migrate fails so no other code touches
		// these rows between attempts, and once user_version reaches 30
		// the ladder never revisits this migration at all. Same shape as
		// v25, whose backfillFormatColumns is likewise unconditional
		// after its per-column ALTER loop.
		post: func(db *sql.DB) error {
			exists, err := atlasColumnExists(db, "track_analysis", "audio_md5_attempts")
			if err != nil {
				return fmt.Errorf("inspect track_analysis.audio_md5_attempts: %w", err)
			}
			if !exists {
				if _, err := db.Exec(
					`ALTER TABLE track_analysis ADD COLUMN audio_md5_attempts INTEGER NOT NULL DEFAULT 0`,
				); err != nil {
					return fmt.Errorf("add track_analysis.audio_md5_attempts: %w", err)
				}
			}
			if _, err := db.Exec(
				`UPDATE track_analysis SET audio_md5_attempts = ?
				  WHERE lower(source_path) NOT LIKE '%.flac'`,
				AudioMD5MaxAttempts,
			); err != nil {
				return fmt.Errorf("backfill track_analysis.audio_md5_attempts: %w", err)
			}
			return nil
		},
	},
	{
		version: 31,
		name:    "tracks duplicate-group stamps (dupe_group_id / dupe_tier / dupe_suppressed)",
		sql:     `-- columns added idempotently in post(); see the comment below`,
		// v31 backs serve-time duplicate suppression. The post-scan
		// stamping pass (scanner runDuplicateStamping) writes:
		//
		//   dupe_group_id   hex SHA-256 of the iOS client-key (internal/
		//                   dupes Key.ID); '' = not in any duplicate group
		//   dupe_tier       the group's evidence tier (self-nested /
		//                   same-format / different-format / inconclusive)
		//   dupe_suppressed 1 = excluded from the SERVED set (the Served*
		//                   readers, DLNA, smart-mix pools); the row, its
		//                   variants, analysis and enrichment are otherwise
		//                   untouched, and /v1/download by path still works
		//
		// COLUMN-ONLY, the v25/v28 rule: these must never gain a `json:`
		// tag or be spliced onto wire output — that is what keeps the
		// whole feature off the protocol (no ProtocolVersion bump, no iOS
		// change). Both upserts deliberately DO NOT touch them (a changed
		// file keeps its stamps until the next stamping pass re-evaluates;
		// fail-open: fresh rows default to served). No backfill: '' / 0
		// means "not yet stamped", which serves everything — the first
		// full scan after deploy stamps the library once.
		//
		// The partial index serves the admin group-listing endpoint's
		// ORDER BY dupe_group_id walk without taxing the (vastly more
		// common) unstamped rows.
		post: func(db *sql.DB) error {
			for _, col := range []struct{ name, ddl string }{
				{"dupe_group_id", `ALTER TABLE tracks ADD COLUMN dupe_group_id TEXT NOT NULL DEFAULT ''`},
				{"dupe_tier", `ALTER TABLE tracks ADD COLUMN dupe_tier TEXT NOT NULL DEFAULT ''`},
				{"dupe_suppressed", `ALTER TABLE tracks ADD COLUMN dupe_suppressed INTEGER NOT NULL DEFAULT 0`},
			} {
				exists, err := atlasColumnExists(db, "tracks", col.name)
				if err != nil {
					return fmt.Errorf("inspect tracks.%s: %w", col.name, err)
				}
				if exists {
					continue
				}
				if _, err := db.Exec(col.ddl); err != nil {
					return fmt.Errorf("add tracks.%s: %w", col.name, err)
				}
			}
			if _, err := db.Exec(
				`CREATE INDEX IF NOT EXISTS idx_tracks_dupe_group
				   ON tracks(dupe_group_id) WHERE dupe_group_id != ''`,
			); err != nil {
				return fmt.Errorf("create idx_tracks_dupe_group: %w", err)
			}
			return nil
		},
	},
	{
		version: 32,
		name:    "tracks audio_md5 (FLAC STREAMINFO checksum for duplicate evidence)",
		sql:     `-- column added idempotently in post(); see the comment below`,
		// v32 stores the FLAC STREAMINFO audio checksum captured by the
		// extractor (ExtractorVersion 3) — the evidence that splits the
		// same-format duplicate tier into identical-audio (a FACT) and
		// different-audio (proven remasters, never suppressed). '' means
		// unknown: non-FLAC, the spec's all-zero sentinel, or a row the
		// v3 re-extract hasn't reached yet.
		//
		// COLUMN-ONLY (the v25/v28/v31 rule): must never gain a json tag
		// or reach tags_json / the wire — Track carries it as the
		// UNEXPORTED audioMD5 field. Deliberately NO backfill in post():
		// unlike v25 the value is not derivable from tags_json — it
		// needs the file, and the ExtractorVersion bump's one-shot
		// re-extract is exactly that backfill.
		post: func(db *sql.DB) error {
			exists, err := atlasColumnExists(db, "tracks", "audio_md5")
			if err != nil {
				return fmt.Errorf("inspect tracks.audio_md5: %w", err)
			}
			if exists {
				return nil
			}
			if _, err := db.Exec(
				`ALTER TABLE tracks ADD COLUMN audio_md5 TEXT NOT NULL DEFAULT ''`,
			); err != nil {
				return fmt.Errorf("add tracks.audio_md5: %w", err)
			}
			return nil
		},
	},
	{
		version: 33,
		name:    "track_analysis.bandwidth_hz/spectrum (file provenance)",
		// The whole-track frequency spectrum measured by internal/analyze
		// (see spectrum.go): `bandwidth_hz` is the highest frequency the
		// file actually carries, `spectrum` is the 84-byte `1BSP` curve
		// served by GET /v1/spectrum.
		//
		// BOTH NULLABLE, and the NULLs mean different things — neither is
		// "zero":
		//
		//   - spectrum NULL: this row predates the measurement, or the
		//     track was too short to average. The scan-skip gate's schema
		//     stamp is what backfills it, not this migration.
		//   - bandwidth_hz NULL: no answer, INCLUDING the common case
		//     where the file's content reaches the analyser's own 24 kHz
		//     ceiling. A row can legitimately have a spectrum and no
		//     bandwidth, and that is not a partial write — reporting
		//     24 kHz there would read as 48 kHz's Nyquist and accuse a
		//     hi-res master of being an upsample. See the spectrum.go
		//     docblock.
		//
		// Deliberately NO backfill in post(): neither value is derivable
		// from anything already stored — they need the audio — and the
		// WaveformSchemaVersion bump's re-analysis is exactly that
		// backfill.
		//
		// Idempotency: ALTERs in post() with the precise "duplicate column
		// name"-only swallow, per the v16 docblock.
		sql: `-- columns added in post() for idempotency; see migration v16`,
		post: func(db *sql.DB) error {
			for _, stmt := range []string{
				`ALTER TABLE track_analysis ADD COLUMN bandwidth_hz INTEGER`,
				`ALTER TABLE track_analysis ADD COLUMN spectrum BLOB`,
			} {
				if _, err := db.Exec(stmt); err != nil &&
					!strings.Contains(err.Error(), sqliteErrDuplicateColumn) {
					return err
				}
			}
			return nil
		},
	},
	{
		version: 34,
		name:    "null out transition-band bandwidths (decode-filter artifacts)",
		// The wf7 analyzer's ceiling guard (500 Hz) did not cover the
		// decode resampler's TRANSITION BAND: sox's `rate` effect passes
		// only 95% of Nyquist, so any file genuinely carrying content past
		// 24 kHz had its measured "wall" placed at 22.8–23.5 kHz by the
		// bridge's own filter — 469 of 3,220 hi-res files on the reference
		// library, a dozen of them staged as false "consistent with a
		// 48 kHz source" verdicts. internal/analyze now suppresses the
		// whole band (bandwidthCeilingGuardHz = 1200); this heals the rows
		// the old code already wrote.
		//
		// A DATA FIX, NOT A RE-ANALYSIS — and that only works because the
		// corrected output is deterministic from the stored one: the new
		// guard maps every bandwidth ≥ 22800 to "absent", touching nothing
		// else (the display bands are unaffected; measureCeiling's
		// guard path returns no cliff either). So this rewrites exactly
		// what a full WaveformSchemaVersion bump would have produced for
		// these rows, for ~38 fewer hours of CPU. The healing is done here
		// rather than at serve time so the DB, the manifest splice and the
		// verbatim-served 1BSP blob can never disagree.
		//
		// 22800 is FROZEN — it is the passband edge of the code that WROTE
		// these rows (0.95 × 24 kHz, sox `rate` default), not a reference
		// to the live analyze constant. A later change to the analyzer
		// must not retroactively change what this migration did.
		sql:  `-- data fix in post(); see healTransitionBandBandwidths`,
		post: healTransitionBandBandwidths,
	},
	{
		version: 35,
		name:    "restore blob typing on v34-healed spectrum values",
		// v34's blob surgery produced byte-perfect values with the WRONG
		// TYPE AFFINITY: the substr/concat expression yields a TEXT-typed
		// value in this SQLite build (observed on the live deploy and
		// reproduced in the heal tests), so the healed rows stored `text`
		// where every other row stores `blob`. The BYTES are correct and
		// Go's Scan returns them in full — the wire was never affected —
		// but SQLite's string functions NUL-truncate on text (a 1BSP
		// header has a NUL at byte 6), so any future SQL-side
		// length()/substr() over a text-typed spectrum silently reads 5
		// bytes. CAST(text AS BLOB) is a lossless retype (asserted
		// byte-for-byte in TestHealTransitionBandBandwidths).
		//
		// v34 itself stays frozen per the append-only rule — on a DB that
		// has not run it yet, 34 produces the text rows and 35 retypes
		// them in the same ladder walk. No indexed_at bump: nothing
		// client-visible changes. Idempotent: after the retype no row is
		// typeof text.
		sql: `UPDATE track_analysis SET spectrum = CAST(spectrum AS BLOB)
			WHERE spectrum IS NOT NULL AND typeof(spectrum) = 'text'`,
	},
	{
		version: 36,
		name:    "favorites (user-wide track + album favorites backup)",
		// The iOS Favorites feature's backup safe — a SINGLETON document
		// (one favorites set per bridge, user-wide like playlists /
		// history: every paired device belongs to the operator), replaced
		// wholesale on each PUT /v1/favorites under the same client
		// wall-clock LWW guard the playlists table uses.
		//
		// `favorites_meta` is a one-row table (CHECK (id = 1)) carrying
		// the document's `last_modified_at` (client UnixNano, the LWW
		// key) + last-writer provenance (`device_token`, admin display
		// only — reads are user-wide). No meta row ≡ never stored (GET
		// serves an empty doc with lastModifiedAt 0).
		//
		// `favorite_tracks` rows are EITHER local (`path` set, slashless
		// — joins the `tracks` PK for the admin display + the smart-mix
		// family) OR foreign (`origin_fingerprint`+`origin_path`, opaque
		// references iOS re-resolves on restore; fingerprint is the
		// owning bridge's cert fp or a 'local'/'smb'/'upnp' sentinel).
		// Local-XOR-foreign means no always-non-NULL column, so the
		// table is a bare rowid table with PARTIAL UNIQUE indexes as the
		// DB-level integrity backstop — the handler's last-wins dedup
		// keeps duplicate payloads from ever reaching them, so a
		// constraint failure indicates a handler regression, not bad
		// client data.
		//
		// `favorite_albums` keys on the iOS album identity triple
		// (album_artist, album, year); `year` 0 ≡ absent so it can sit
		// in the composite PK (the dhowden/tag year-0 sentinel iOS's
		// MetadataNormalizer.albumID already canonicalizes).
		//
		// Append-only / idempotent per the ladder contract.
		sql: `
		CREATE TABLE IF NOT EXISTS favorites_meta (
			id               INTEGER PRIMARY KEY CHECK (id = 1),
			last_modified_at INTEGER NOT NULL,
			device_token     TEXT NOT NULL,
			updated_at       INTEGER NOT NULL
		);

		CREATE TABLE IF NOT EXISTS favorite_tracks (
			path               TEXT,
			origin_fingerprint TEXT,
			origin_path        TEXT,
			title              TEXT,
			artist             TEXT,
			favorited_at       INTEGER NOT NULL,
			-- Strict local-XOR-foreign identity (the wire contract): a local
			-- row carries ONLY a non-empty path; a foreign row carries BOTH a
			-- non-empty fingerprint AND origin_path. Edited INTO v36 rather
			-- than a follow-up migration because v36 has never shipped in a
			-- release — no deployed database has run it (CodeRabbit on
			-- PR #695 asked for a v37 rebuild; unnecessary pre-release).
			CHECK (
				(path IS NOT NULL AND path <> ''
					AND origin_fingerprint IS NULL AND origin_path IS NULL)
				OR
				(path IS NULL
					AND origin_fingerprint IS NOT NULL AND origin_fingerprint <> ''
					AND origin_path IS NOT NULL AND origin_path <> '')
			)
		);
		CREATE UNIQUE INDEX IF NOT EXISTS idx_fav_tracks_local
			ON favorite_tracks(path) WHERE path IS NOT NULL;
		CREATE UNIQUE INDEX IF NOT EXISTS idx_fav_tracks_foreign
			ON favorite_tracks(origin_fingerprint, origin_path)
			WHERE origin_fingerprint IS NOT NULL;

		CREATE TABLE IF NOT EXISTS favorite_albums (
			album_artist TEXT NOT NULL DEFAULT '',
			album        TEXT NOT NULL,
			year         INTEGER NOT NULL DEFAULT 0,
			favorited_at INTEGER NOT NULL,
			PRIMARY KEY (album_artist, album, year)
		);
		`,
	},
	{
		// v37: the persisted no-match verdict — AcoustID answered cleanly
		// and knew nothing about this file version.
		//
		// Column-only, like acoustid_match (v28) and the v25 format facts:
		// never a `json:` tag, never spliced onto wire output, so the
		// feature stays off the protocol entirely.
		//
		// THREE columns because the verdict is only valid for the exact
		// bytes it was computed from AND only for a while. `_at` is the
		// UnixNano stamp the TTL is measured against; `_size` / `_mtime_ns`
		// pin the file version, mirroring acoustid.Key. A row whose current
		// size+mtime disagree with the recorded pair is re-fingerprinted
		// even inside the TTL, which is what makes a re-encode or a tag
		// edit self-healing WITHOUT any change to the upsert path — the
		// scanner rewrites tags_json, the pair stops matching, and the row
		// re-enters the pool on its own.
		//
		// All-zero (the default) means "no verdict recorded", so existing
		// rows need no backfill: they simply look un-answered, which they
		// are.
		version: 37,
		name:    "tracks acoustid no-match verdict (versioned + TTL-stamped)",
		sql:     `-- columns added idempotently in post(); see v37 docblock`,
		post: func(db *sql.DB) error {
			for _, col := range []struct{ name, ddl string }{
				{"acoustid_nomatch_at", "ALTER TABLE tracks ADD COLUMN acoustid_nomatch_at INTEGER NOT NULL DEFAULT 0"},
				{"acoustid_nomatch_size", "ALTER TABLE tracks ADD COLUMN acoustid_nomatch_size INTEGER NOT NULL DEFAULT 0"},
				{"acoustid_nomatch_mtime_ns", "ALTER TABLE tracks ADD COLUMN acoustid_nomatch_mtime_ns INTEGER NOT NULL DEFAULT 0"},
			} {
				exists, err := atlasColumnExists(db, "tracks", col.name)
				if err != nil {
					return fmt.Errorf("inspect tracks.%s: %w", col.name, err)
				}
				if exists {
					continue
				}
				if _, err := db.Exec(col.ddl); err != nil {
					return fmt.Errorf("add tracks.%s: %w", col.name, err)
				}
			}
			return nil
		},
	},
	{
		// v38: the persisted apply-time TAG VETO — a fingerprint verdict
		// the enricher accepted at the gate and then refused because the
		// row's own artist tag contradicted it.
		//
		// Column-only, exactly like the v37 no-match verdict and
		// acoustid_match (v28): never a `json:` tag, never spliced onto
		// wire output, so the whole feature stays off the protocol.
		//
		// WHY IT IS SEPARATE FROM v37. A no-match is a fact about the
		// AUDIO alone; this is a fact about the audio AND one tag, so the
		// two invalidate on different events. Folding them into one marker
		// would mean either re-checking no-matches when a tag changed
		// (waste) or keeping vetoes when it did (wrong).
		//
		// FOUR columns because the veto is a pure function of two inputs
		// and both are pinned. `_at` is the UnixNano stamp the TTL is
		// measured against; `_size` / `_mtime_ns` pin the file version, so
		// a re-encode re-opens the row (different bytes may fingerprint to
		// something the tag does not contradict); `_artist` pins the tag
		// the answer was weighed against, so any rewrite of it re-opens
		// the row too.
		//
		// The artist column is what makes this self-invalidating rather
		// than merely probably-right. Track.Artist is written only by the
		// extractors and fillFromPath — both scan-time, so a tag edit or a
		// move already moves size+mtime or lands a fresh row. But
		// reExtractUnchanged re-extracts version-stale rows whose bytes
		// have NOT changed (the ExtractorVersion self-heal), so an
		// extractor change to artist parsing would rewrite the tag under a
		// matching size+mtime pair. Storing the tag closes that without
		// anyone having to remember it: the check compares both inputs, so
		// it cannot silently disagree with the veto it describes.
		//
		// All-zero / empty (the defaults) means "no veto recorded", so
		// existing rows need no backfill. A recorded veto always carries a
		// non-empty artist — acousticMatchContradictsTag cannot fire on a
		// blank or junk tag — so `_at > 0` remains the sole presence test.
		version: 38,
		name:    "tracks acoustid apply-time tag veto (versioned + TTL-stamped)",
		sql:     `-- columns added idempotently in post(); see v38 docblock`,
		post: func(db *sql.DB) error {
			return addColumnsIfMissing(db, "tracks",
				tableColumn{"acoustid_veto_at", "ALTER TABLE tracks ADD COLUMN acoustid_veto_at INTEGER NOT NULL DEFAULT 0"},
				tableColumn{"acoustid_veto_size", "ALTER TABLE tracks ADD COLUMN acoustid_veto_size INTEGER NOT NULL DEFAULT 0"},
				tableColumn{"acoustid_veto_mtime_ns", "ALTER TABLE tracks ADD COLUMN acoustid_veto_mtime_ns INTEGER NOT NULL DEFAULT 0"},
				tableColumn{"acoustid_veto_artist", "ALTER TABLE tracks ADD COLUMN acoustid_veto_artist TEXT NOT NULL DEFAULT ''"},
			)
		},
	},
	{
		version: 39,
		name:    "tracks transcode-failure debounce (versioned + TTL-stamped)",
		sql:     `-- columns added idempotently in post(); see the docblock on variantFailureSuppressedSQL`,
		post: func(db *sql.DB) error {
			return addColumnsIfMissing(db, "tracks",
				tableColumn{"variant_fail_count", "ALTER TABLE tracks ADD COLUMN variant_fail_count INTEGER NOT NULL DEFAULT 0"},
				tableColumn{"variant_fail_at", "ALTER TABLE tracks ADD COLUMN variant_fail_at INTEGER NOT NULL DEFAULT 0"},
				tableColumn{"variant_fail_size", "ALTER TABLE tracks ADD COLUMN variant_fail_size INTEGER NOT NULL DEFAULT 0"},
				tableColumn{"variant_fail_mtime_ns", "ALTER TABLE tracks ADD COLUMN variant_fail_mtime_ns INTEGER NOT NULL DEFAULT 0"},
			)
		},
	},
	{
		// v40 backs the /v1/artwork 16-hex alias
		// (Store.ResolveArtworkVersionMBID): iOS reuses
		// `artworkVersion ?? artworkMBID` as its fetch key, so the
		// handler must resolve a bare version tag to the servable
		// MBID with an index seek, not a table scan. Partial — the
		// column is NULL for every row except the Atlas
		// premium-refetched minority (349 of 20,384 on the production
		// VPS), so the index stays tiny.
		version: 40,
		name:    "index tracks.artwork_version for the 16-hex artwork-key alias",
		sql: `CREATE INDEX IF NOT EXISTS idx_tracks_artwork_version
			ON tracks(artwork_version) WHERE artwork_version IS NOT NULL;`,
	},
	{
		// v41: the deletion journal — per-path tombstones every track-
		// DELETE writer records inside its own transaction, so iOS
		// delta syncs can apply removals (see deletion_journal.go for
		// the coverage/retention/mass-op contract). post() seeds the
		// coverage-start marker: the journal is complete from the
		// instant the table exists, so it stamps ONLY when absent
		// (INSERT OR IGNORE — a re-run after a mid-migration crash
		// must not advance an already-seeded start).
		version: 41,
		name:    "manifest_deletions journal for delta-sync tombstones",
		sql: `CREATE TABLE IF NOT EXISTS manifest_deletions (
			path TEXT PRIMARY KEY,
			deleted_at INTEGER NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_manifest_deletions_deleted_at
			ON manifest_deletions(deleted_at);`,
		post: func(db *sql.DB) error {
			_, err := db.Exec(`INSERT OR IGNORE INTO scan_state(k, v) VALUES(?, ?)`,
				deletionJournalCoverageKey,
				strconv.FormatInt(time.Now().UnixNano(), 10))
			return err
		},
	},
	{
		version: 42,
		name:    "track_lyrics (one normalized lyrics document per track, served by /v1/lyrics)",
		// One row per track — the extractor's precedence pick (sidecar .lrc
		// > SYLT > Vorbis SYNCEDLYRICS > LRC-shaped text > .ttml > plain
		// text > .txt). `tag` is the normalized body's content tag;
		// source_mtime_ns / source_size describe the LYRICS SOURCE (the
		// sidecar when the row came from one, else the audio file) so
		// /v1/lyrics can answer 410 when THAT file drifted. CASCADE rides
		// the tracks PK — a rename inserts a new path and drops the old row
		// with it (the next scan re-extracts under the new path).
		sql: `CREATE TABLE IF NOT EXISTS track_lyrics (
			source_path     TEXT PRIMARY KEY REFERENCES tracks(path) ON DELETE CASCADE,
			format          TEXT NOT NULL,
			synced          INTEGER NOT NULL,
			body            TEXT NOT NULL,
			language        TEXT NOT NULL DEFAULT '',
			source          TEXT NOT NULL,
			sidecar_name    TEXT NOT NULL DEFAULT '',
			tag             TEXT NOT NULL,
			source_mtime_ns INTEGER NOT NULL,
			source_size     INTEGER NOT NULL,
			indexed_at      INTEGER NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_track_lyrics_lower
			ON track_lyrics(unicode_lower(source_path));`,
	},
	{
		version: 43,
		name:    "DSD renditions: variant gain columns, batch kind, tracks.compression accelerator",
		sql:     `-- columns added idempotently in post(); see addDSDRenditionColumns`,
		post:    addDSDRenditionColumns,
	},
	{
		version: 44,
		name:    "atlas_lyrics_attempt (the network lyrics tier's resolution + verdict + backoff)",
		// The ATTEMPT, never the document — a successful fetch writes a
		// track_lyrics row like any other source, and this table only ever
		// says what Atlas was asked and what it answered.
		//
		// `album_mbid` and `recording_mbid_at_attempt` record the identity the
		// attempt was made AGAINST; `recording_mbid` is the answer that came
		// back. Keeping the question separate from the answer is the point: the
		// candidate query compares them to the track's CURRENT ids, and an
		// attempt that is not about the track counts as none, a terminal
		// `instrumental` included, with no scanner hook and nothing to remember
		// to call. `recording_mbid` also says whose words a network document
		// holds, so one whose attempt is not about the track is asked about
		// again (B1796).
		//
		// `next_attempt_at` is a DUE TIME, never a tombstone: 0 means "due
		// now". Nothing here is allowed to mean "never look again", because
		// the sweeper offers a track that has no track_lyrics row — which is
		// what lets a track whose local lyric was later deleted come back and
		// be re-fetched from its cached recording_mbid. `instrumental` is the
		// one exception (see AtlasLyricsCandidates): it is a success that
		// legitimately leaves no row, so status alone must exclude it.
		//
		// CASCADE rides the tracks PK, matching track_lyrics: a rename inserts
		// a new path and takes the attempt with the old one.
		sql: `CREATE TABLE IF NOT EXISTS atlas_lyrics_attempt (
			source_path     TEXT PRIMARY KEY REFERENCES tracks(path) ON DELETE CASCADE,
			album_mbid      TEXT NOT NULL DEFAULT '',
			recording_mbid_at_attempt TEXT NOT NULL DEFAULT '',
			recording_mbid  TEXT NOT NULL DEFAULT '',
			status          TEXT NOT NULL,
			attempts        INTEGER NOT NULL DEFAULT 0,
			attempted_at    INTEGER NOT NULL,
			next_attempt_at INTEGER NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_atlas_lyrics_attempt_due
			ON atlas_lyrics_attempt(next_attempt_at);`,
	},
	{
		version: 45,
		name:    "playlists.deleted_by (which device asked for the tombstone)",
		// A tombstoned playlist recorded WHO WROTE IT LAST and never who
		// DELETED IT, and the two are routinely different devices — the
		// 2026-09-20 incident was a freshly-paired phone deleting 17
		// playlists it had never written, so every row it tombstoned went
		// on naming the device that made them. Restoring, and warning about
		// a mass delete, both need the deleter.
		//
		// There is deliberately NO `deleted_at` column beside it. On a
		// `deleted = 1` row `updated_at` ALREADY IS the tombstone time:
		// TombstonePlaylist is the only writer of `deleted = 1` in the tree
		// and it stamps updated_at in the same statement, and the only way
		// back out (an UpsertPlaylist revive, or RestorePlaylist) clears
		// the flag in the same statement that moves updated_at again. A
		// second column carrying the same instant is a second thing to keep
		// in step, and the pair can only ever disagree by being wrong.
		// TestUpdatedAtOnATombstonedRowIsTheDeleteTime pins the equality so
		// a future writer cannot quietly separate them.
		//
		// Append-only / idempotent per the ladder contract: the ALTER rides
		// post(), not `sql`, because a failure after a non-idempotent ALTER
		// leaves the next boot unable to re-run it (see the v9 docblock).
		sql: `-- column added in post() for idempotency; see migration v9 docblock`,
		post: func(db *sql.DB) error {
			return addColumnsIfMissing(db, "playlists",
				tableColumn{"deleted_by", "ALTER TABLE playlists ADD COLUMN deleted_by TEXT NOT NULL DEFAULT ''"},
			)
		},
	},
	{
		version: 46,
		name:    "tracks analysis-failure debounce (versioned + TTL-stamped)",
		// The transcode debounce (v39) one subsystem over: a source the
		// decoders refuse writes no `track_analysis` row, so every candidate
		// query re-selects it forever. See the docblock on
		// analysisFailureRecordedSQL for why each column is here and what
		// must never be recorded in them.
		//
		// Six columns, not v39's four. `analysis_fail_reason` and
		// `analysis_fail_first_at` exist because this feature's job is not
		// only to stop retrying — it is to tell the operator WHICH files to
		// replace, which needs the decoder's own words and when they were
		// first heard.
		//
		// Append-only / idempotent per the ladder contract: the ALTERs ride
		// post(), not `sql`, because a failure after a non-idempotent ALTER
		// leaves the next boot unable to re-run it (see the v9 docblock).
		sql: `-- columns added idempotently in post(); see the docblock on analysisFailureRecordedSQL`,
		post: func(db *sql.DB) error {
			if err := addColumnsIfMissing(db, "tracks",
				tableColumn{"analysis_fail_count", "ALTER TABLE tracks ADD COLUMN analysis_fail_count INTEGER NOT NULL DEFAULT 0"},
				tableColumn{"analysis_fail_at", "ALTER TABLE tracks ADD COLUMN analysis_fail_at INTEGER NOT NULL DEFAULT 0"},
				tableColumn{"analysis_fail_first_at", "ALTER TABLE tracks ADD COLUMN analysis_fail_first_at INTEGER NOT NULL DEFAULT 0"},
				tableColumn{"analysis_fail_size", "ALTER TABLE tracks ADD COLUMN analysis_fail_size INTEGER NOT NULL DEFAULT 0"},
				tableColumn{"analysis_fail_mtime_ns", "ALTER TABLE tracks ADD COLUMN analysis_fail_mtime_ns INTEGER NOT NULL DEFAULT 0"},
				tableColumn{"analysis_fail_reason", "ALTER TABLE tracks ADD COLUMN analysis_fail_reason TEXT NOT NULL DEFAULT ''"},
			); err != nil {
				return err
			}
			// Partial, for the v40 artwork_version reason: the column is 0 for
			// every row except the broken minority, so the index stays tiny —
			// 30 entries on the library this was written for. Without it the
			// unreadable COUNT on /api/stats is a full scan of `tracks` on a
			// 5-second SSE tick, which is the shape /api/diagnostics was
			// pulled up for.
			//
			// Every predicate must lead with `analysis_fail_count != 0` for
			// the planner to use it, and one of them did not: the suppressed
			// twin opened on `analysis_fail_count >= 3` instead, which SQLite
			// does not accept as implying the index's WHERE. This comment
			// asserted the invariant while a predicate broke it — see
			// analysisFailureSuppressedSQL for the measured plans.
			_, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_tracks_analysis_fail
				ON tracks(analysis_fail_count) WHERE analysis_fail_count != 0`)
			return err
		},
	},
	{
		version: 47,
		name:    "dsd_peaks (a DSD track's true peak per render profile, for the album-level gain)",
		// See dsd_peaks.go. Keyed (path, profile) because a peak is a fact
		// about one Stage A intermediate, and the two tiers decode to
		// different ones. CASCADE rides the tracks PK like track_variants:
		// a rename inserts a new path and the old peak goes with the old row.
		// The post() seed is INSERT OR IGNORE, so re-running it after a
		// failed boot is harmless.
		sql: `CREATE TABLE IF NOT EXISTS dsd_peaks (
			source_path     TEXT    NOT NULL REFERENCES tracks(path) ON DELETE CASCADE,
			profile         TEXT    NOT NULL,
			true_peak_dbtp  REAL,
			source_mtime_ns INTEGER NOT NULL,
			source_size     INTEGER NOT NULL,
			measured_at     INTEGER NOT NULL,
			PRIMARY KEY (source_path, profile)
		);`,
		post: seedDSDPeaksFromVariants,
	},
	{
		// v48 expires every transcode-failure suppression once. Until the
		// transcode pool told a missing tool from a bad file
		// (internal/transcode/tool_unavailable.go), a job that could not run
		// sox struck its source as one sox refused did, so a host that ran
		// without sox can hold suppressions of files nothing is wrong with,
		// and installing sox does not lift them: they are keyed on the file's
		// size and mtime. v39's strike records carry no reason, so those
		// cannot be told from the rest. Every suppression is expired instead,
		// as its 30-day TTL would expire it (variant_fail_at = 0 is older than
		// any cutoff), and the count, size and mtime are kept: a file that is
		// still broken fails once more and is suppressed again
		// (RecordVariantFailure counts on from the same version), and one
		// whose tool is back converts. No indexed_at: nothing a client sees
		// changes. Idempotent.
		version: 48,
		name:    "expire every transcode-failure suppression once (a missing tool used to strike the file)",
		sql:     `UPDATE tracks SET variant_fail_at = 0 WHERE variant_fail_count != 0;`,
	},
	{
		// v49 records, per track, the identity of the folder art its row
		// was extracted against (Track.folderArtKey: each cover
		// candidate's name, size and mtime), which the skip gate compares
		// with the folder's now (folderArtDrifted), so a cover added,
		// replaced or removed beside an unchanged audio file reaches its
		// row (backlog B141). Column-only: never in tags_json, never on
		// the wire.
		//
		// '' for every existing row, which is also the key of a folder
		// with no cover: the first scan after the upgrade re-reads, once,
		// only the tracks in a folder that holds one (through the
		// version-stale diff-guard, so only rows whose art changes reach
		// the delta), and leaves every other row alone.
		//
		// Append-only / idempotent per the ladder contract: the ALTER rides
		// post(), not `sql` (see the v9 docblock).
		version: 49,
		name:    "tracks.folder_art_key (the folder art a row was extracted against)",
		sql:     `-- column added idempotently in post(); see Track.folderArtKey`,
		post: func(db *sql.DB) error {
			return addColumnsIfMissing(db, "tracks",
				tableColumn{"folder_art_key", "ALTER TABLE tracks ADD COLUMN folder_art_key TEXT NOT NULL DEFAULT ''"},
			)
		},
	},
	{
		// v50 records, per track, whether the extraction its row was
		// written or stamped from REFUSED the file (Track.extractRefused:
		// read whole, and not its format, so the scan indexes it by its
		// name). The skip gate asks such a row nothing but its stat and its
		// extractor version (backlog B145): the extraction of a refused
		// file never reaches its lyrics sidecar or its artwork, so a gate
		// question about those said yes, and re-read the file, on every
		// scan, and the version-stale leg stamped nothing for a refusal, so
		// after an ExtractorVersion bump it did the same. Column-only:
		// never in tags_json, never on the wire.
		//
		// 0 for every existing row, which the gate reads as it read every
		// row before: a refused row it goes back to (after a version bump,
		// or for one of those questions) records the refusal then, so each
		// such file is read at most once more.
		//
		// Append-only / idempotent per the ladder contract: the ALTER rides
		// post(), not `sql` (see the v9 docblock).
		version: 50,
		name:    "tracks.extract_refused (the extraction a row was last written from refused the file)",
		sql:     `-- column added idempotently in post(); see Track.extractRefused`,
		post: func(db *sql.DB) error {
			return addColumnsIfMissing(db, "tracks",
				tableColumn{"extract_refused", "ALTER TABLE tracks ADD COLUMN extract_refused INTEGER NOT NULL DEFAULT 0"},
			)
		},
	},
	{
		// v51 counts the deletions of rows that carried a duplicate stamp
		// (v31), so a stamping pass can tell whether the stamps still
		// describe the table (backlog B218). A group's stamps are derived
		// from all its members, and a row deleted where no stamping pass
		// followed left them as they were: the console's delete retires its
		// rows before the subtree scan it runs, which then wrote and reaped
		// nothing and skipped its restamp, so the copy of a duplicate the
		// delete left behind stayed suppressed, on every device, until the
		// next full scan.
		//
		// The trigger counts where every deletion passes, in the deleting
		// statement's own transaction, so no deleter in any process (the
		// console's delete, a root removal, `bridge manifest clear-missing`,
		// an SACD container retired inside a subtree scan, one added later) can
		// forget to; and only a row that carried a stamp counts, so a delete
		// of a track that is no copy of anything, or of a UPnP-routed row
		// (never stamped), costs no pass. `covered` is the count the last
		// applied stamping pass read before its snapshot
		// (Store.noteRestampCovered): deleted > covered is a deletion the
		// stamps have not seen (Scanner.stampsBehindDeletions).
		version: 51,
		name:    "dupe_stamp_deletions (deleted rows that carried a duplicate stamp, against the last stamping pass)",
		sql: `
		CREATE TABLE IF NOT EXISTS dupe_stamp_deletions (
			id        INTEGER PRIMARY KEY CHECK (id = 1),
			deleted   INTEGER NOT NULL DEFAULT 0,
			covered   INTEGER NOT NULL DEFAULT 0
		);
		INSERT OR IGNORE INTO dupe_stamp_deletions(id) VALUES (1);
		CREATE TRIGGER IF NOT EXISTS tracks_stamped_row_deleted AFTER DELETE ON tracks
		WHEN old.dupe_group_id != '' OR old.dupe_tier != '' OR old.dupe_suppressed != 0
		BEGIN
			UPDATE dupe_stamp_deletions SET deleted = deleted + 1 WHERE id = 1;
		END;
		`,
	},
	{
		// v52 — cross-device sync phase 1. backup_epoch is one random
		// 16-byte hex, minted once per install and again by bridge restore
		// (a restored file is a new history). favorites_meta.revision is
		// the compare-and-swap key. Tombstones and the per-device table
		// are new; existing live rows stay, and a stored document moves
		// from revision 0 to 1. Nothing here writes tracks.indexed_at or
		// enriched_at.
		version: 52,
		name:    "sync_phase1 (backup epoch, favorites revision, tombstones, per-device)",
		sql: `
		CREATE TABLE IF NOT EXISTS backup_epoch (
			id    INTEGER PRIMARY KEY CHECK (id = 1),
			epoch TEXT NOT NULL
		);

		CREATE TABLE IF NOT EXISTS favorite_tombstones (
			path               TEXT,
			origin_fingerprint TEXT,
			origin_path        TEXT,
			removed_at         INTEGER NOT NULL,
			revision           INTEGER NOT NULL,
			CHECK (
				(path IS NOT NULL AND path <> ''
					AND origin_fingerprint IS NULL AND origin_path IS NULL)
				OR
				(path IS NULL
					AND origin_fingerprint IS NOT NULL AND origin_fingerprint <> ''
					AND origin_path IS NOT NULL AND origin_path <> '')
			)
		);
		CREATE UNIQUE INDEX IF NOT EXISTS idx_fav_tomb_local
			ON favorite_tombstones(path) WHERE path IS NOT NULL;
		CREATE UNIQUE INDEX IF NOT EXISTS idx_fav_tomb_foreign
			ON favorite_tombstones(origin_fingerprint, origin_path)
			WHERE origin_fingerprint IS NOT NULL;

		CREATE TABLE IF NOT EXISTS favorite_album_tombstones (
			album_artist TEXT NOT NULL DEFAULT '',
			album        TEXT NOT NULL,
			year         INTEGER NOT NULL DEFAULT 0,
			removed_at   INTEGER NOT NULL,
			revision     INTEGER NOT NULL,
			PRIMARY KEY (album_artist, album, year)
		);

		CREATE TABLE IF NOT EXISTS favorite_sync_devices (
			device_token  TEXT PRIMARY KEY,
			last_seen_at  INTEGER NOT NULL,
			legacy_put_at INTEGER
		);
		`,
		post: func(db *sql.DB) error {
			if err := addColumnsIfMissing(db, "favorites_meta", tableColumn{
				name: "revision",
				ddl:  `ALTER TABLE favorites_meta ADD COLUMN revision INTEGER NOT NULL DEFAULT 0`,
			}); err != nil {
				return err
			}
			// A document that already existed becomes revision 1. A re-run
			// must not pull a later revision back (the WHERE is the guard).
			if _, err := db.Exec(`UPDATE favorites_meta SET revision = 1 WHERE id = 1 AND revision = 0`); err != nil {
				return err
			}
			var n int
			if err := db.QueryRow(`SELECT COUNT(*) FROM backup_epoch WHERE id = 1`).Scan(&n); err != nil {
				return err
			}
			if n > 0 {
				return nil
			}
			epoch, err := newEpoch()
			if err != nil {
				return err
			}
			_, err = db.Exec(`INSERT INTO backup_epoch (id, epoch) VALUES (1, ?)`, epoch)
			return err
		},
	},
	{
		// v53 records the instant a path was first indexed. The column
		// stays nullable until Store.migrate fills every row from the
		// stored mtime; that fill is not in post, which has no store
		// clock. Neither step assigns the row's change cursor.
		version: 53,
		name:    "tracks.first_indexed_at (set-once added date)",
		sql:     `CREATE TABLE IF NOT EXISTS first_indexed_carry (path_key TEXT PRIMARY KEY, first_indexed_at INTEGER NOT NULL)`,
		post: func(db *sql.DB) error {
			return addColumnsIfMissing(db, "tracks", tableColumn{
				name: "first_indexed_at",
				ddl:  `ALTER TABLE tracks ADD COLUMN first_indexed_at INTEGER`,
			})
		},
	},
	{
		// v54 lets a scan clear only the saved dates it loaded, and lets
		// the null-date fill use an index. The columns default so a table
		// v53 created stays readable. The fill itself runs at the end of
		// every open, not inside this step.
		version: 54,
		name:    "first_indexed_carry generation and null-date index",
		sql: `CREATE INDEX IF NOT EXISTS idx_tracks_first_indexed_at_null
			ON tracks(path) WHERE first_indexed_at IS NULL`,
		post: func(db *sql.DB) error {
			return addColumnsIfMissing(db, "first_indexed_carry",
				tableColumn{name: "generation", ddl: `ALTER TABLE first_indexed_carry ADD COLUMN generation INTEGER NOT NULL DEFAULT 0`},
				tableColumn{name: "target_multi", ddl: `ALTER TABLE first_indexed_carry ADD COLUMN target_multi INTEGER NOT NULL DEFAULT 0`},
			)
		},
	},
	{
		// v55 deletes an FTS row by the rowid tracks_fts_row recorded.
		// The work is one immediate transaction in post, which also
		// stamps user_version, so a crash rolls the triggers back with it.
		version: ftsRowMapVersion,
		name:    "tracks_fts_row (fts delete by rowid)",
		sql:     `-- probe-gated; runs in post()`,
		post: func(db *sql.DB) error {
			return migrateFTSRowMap(db)
		},
	},
	{
		// v56 is the playlist-file index (backlog B431): one row per
		// .m3u / .m3u8 file a scan read, keyed by its manifest path, with
		// the size and mtime the walk saw when it was read and the entry
		// lines it parsed (LF-joined, playlist_files_store.go). No row is a track and nothing
		// joins tracks: GET /v1/playlist-files resolves the lines when it
		// is asked. missing_count is the tracks' grace, for the same
		// passes. folder_whole is whether the last scan that saw the file
		// saw its folder whole (playlistFolderEvidence), the album-folder
		// rule's gate; 0 until a scan says so.
		version: 56,
		name:    "playlist_files (the playlist-file index)",
		sql: `CREATE TABLE IF NOT EXISTS playlist_files (
			path           TEXT PRIMARY KEY,
			size           INTEGER NOT NULL,
			mtime_ns       INTEGER NOT NULL,
			parser_version INTEGER NOT NULL,
			too_large      INTEGER NOT NULL DEFAULT 0,
			lines          BLOB    NOT NULL,
			missing_count  INTEGER NOT NULL DEFAULT 0,
			folder_whole   INTEGER NOT NULL DEFAULT 0
		)`,
	},
	{
		// v57 is the playlist-file feed's generation (backlog B442): one
		// counter that moves whenever a page of GET /v1/playlist-files could
		// read differently, so the feed's version, and with it every
		// cursor, changes with it (playlistFeedVersion). Triggers keep it,
		// in the writing statement's own transaction, so no writer (a scan,
		// a trash, a root removal, a stamping pass, clear-missing, one added
		// later) can forget to: a track added or removed, or one whose path
		// or duplicate stamp changed (what the feed's lookups and the
		// album-folder rule read), and a playlist row added, removed, or
		// changed in what the feed serves (lines, mtime, too_large,
		// folder_whole). An enrichment write moves none of those, so it does
		// not restart a client's paging. The v51 counter's shape.
		version: 57,
		name:    "playlist_feed_generation (the playlist-file feed's version)",
		sql: `
		CREATE TABLE IF NOT EXISTS playlist_feed_generation (
			id  INTEGER PRIMARY KEY CHECK (id = 1),
			gen INTEGER NOT NULL DEFAULT 0
		);
		INSERT OR IGNORE INTO playlist_feed_generation(id) VALUES (1);
		CREATE TRIGGER IF NOT EXISTS playlist_feed_track_added AFTER INSERT ON tracks
		BEGIN
			UPDATE playlist_feed_generation SET gen = gen + 1 WHERE id = 1;
		END;
		CREATE TRIGGER IF NOT EXISTS playlist_feed_track_removed AFTER DELETE ON tracks
		BEGIN
			UPDATE playlist_feed_generation SET gen = gen + 1 WHERE id = 1;
		END;
		CREATE TRIGGER IF NOT EXISTS playlist_feed_track_changed
		AFTER UPDATE OF path, dupe_suppressed, dupe_group_id ON tracks
		WHEN old.path IS NOT new.path OR old.dupe_suppressed IS NOT new.dupe_suppressed
			OR old.dupe_group_id IS NOT new.dupe_group_id
		BEGIN
			UPDATE playlist_feed_generation SET gen = gen + 1 WHERE id = 1;
		END;
		CREATE TRIGGER IF NOT EXISTS playlist_feed_file_added AFTER INSERT ON playlist_files
		BEGIN
			UPDATE playlist_feed_generation SET gen = gen + 1 WHERE id = 1;
		END;
		CREATE TRIGGER IF NOT EXISTS playlist_feed_file_removed AFTER DELETE ON playlist_files
		BEGIN
			UPDATE playlist_feed_generation SET gen = gen + 1 WHERE id = 1;
		END;
		CREATE TRIGGER IF NOT EXISTS playlist_feed_file_changed AFTER UPDATE ON playlist_files
		WHEN old.path IS NOT new.path OR old.mtime_ns IS NOT new.mtime_ns
			OR old.too_large IS NOT new.too_large OR old.lines IS NOT new.lines
			OR old.folder_whole IS NOT new.folder_whole
		BEGIN
			UPDATE playlist_feed_generation SET gen = gen + 1 WHERE id = 1;
		END;
		`,
	},
	{
		// v58 records what a discovery shelf served, so the builds of the
		// next 7 UTC days can skip it (backlog B451). served_at is UnixNano.
		// The regenerator replaces the run's own day's rows for each shelf
		// it wrote and deletes rows older than the window in the same
		// transaction (ReplaceSmartPlaylistServedToday). The table is not
		// on the wire: /v1/smart-playlists still serves the cache.
		version: 58,
		name:    "smart_playlist_served (discovery shelves already shown)",
		sql: `CREATE TABLE IF NOT EXISTS smart_playlist_served (
			served_at INTEGER NOT NULL,
			slug      TEXT    NOT NULL,
			path      TEXT    NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_smart_playlist_served_at
			ON smart_playlist_served(served_at);`,
	},
	{
		// v59 is the sample kind a PCM track's header states
		// (Track.SampleFormat, backlog B513): "integer", "float", or ''
		// for a row whose header states none. NULL is a row nothing has
		// decided yet: every row this column finds, and any a rolled-back
		// binary inserts. Store.migrate decides on every open what a row's
		// codec decides (backfillSampleFormatByCodec), without reading a
		// file, and BackfillSampleFormats reads the header of each WAV and
		// AIFF row left; idx_tracks_sample_format_null serves the fill, the
		// header pass and the completion mark. Its post() is the one its
		// first build shipped, and a store such a build opened is at this
		// version, so what came after it is v60, never this step's.
		version: 59,
		name:    "tracks.sample_format (the sample kind a PCM header states)",
		sql:     `-- the column and its index are added in post()`,
		post: func(db *sql.DB) error {
			if err := addColumnsIfMissing(db, "tracks", tableColumn{
				name: "sample_format",
				ddl:  `ALTER TABLE tracks ADD COLUMN sample_format TEXT`,
			}); err != nil {
				return err
			}
			_, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_tracks_sample_format_null
				ON tracks(path) WHERE sample_format IS NULL`)
			return err
		},
	},
	{
		// v60 is the stat each sample kind was decided at (backlog B513):
		// sample_format_size and sample_format_mtime_ns, written with
		// every kind, so a kind a rolled-back binary left on a row it
		// rewrote for a changed file reads as stale, its stat not the
		// row's. Store.migrate clears those on every open
		// (clearStaleSampleFormats, through idx_tracks_sample_format_stale)
		// before the fill. A store at v59 that holds kinds and no stat
		// (one a build of v59's first form opened) reads every kind as
		// stale, and the open decides each again. Idempotent, like every
		// step: a store that has the columns and the index already keeps
		// them.
		version: 60,
		name:    "tracks.sample_format_size and sample_format_mtime_ns (the stat a sample kind was read at)",
		sql:     `-- the columns and their index are added in post()`,
		post: func(db *sql.DB) error {
			if err := addColumnsIfMissing(db, "tracks",
				tableColumn{name: "sample_format_size", ddl: `ALTER TABLE tracks ADD COLUMN sample_format_size INTEGER`},
				tableColumn{name: "sample_format_mtime_ns", ddl: `ALTER TABLE tracks ADD COLUMN sample_format_mtime_ns INTEGER`},
			); err != nil {
				return err
			}
			_, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_tracks_sample_format_stale
				ON tracks(path) WHERE sample_format IS NOT NULL
				  AND (sample_format_size IS NOT size OR sample_format_mtime_ns IS NOT mtime_ns)`)
			return err
		},
	},
	{
		// v61 records, per track, what its extraction saw of a hybrid
		// WavPack file's correction file (Track.correctionKey, backlog
		// B489: confirmed absence, or a file's state, size, mtime and
		// name), which the skip gate compares with the folder's now
		// (correctionDrifted), so a correction file added, replaced or
		// removed beside an unchanged .wv reaches its row, and one that
		// did not change is read no more. Column-only: never in tags_json;
		// a matching file's path and stat reach the wire through
		// Track.Correction, inside tags_json.
		//
		// '' for every existing row, which is also the key of a row that
		// depends on no correction file: the walk indexed no .wv before this
		// version, and a routed row (an upstream server's item, which its
		// URL may name .wv) is never extracted, so nothing is re-read for
		// it.
		//
		// This version brings the client format gate too, so a store that
		// holds a routed row or a tombstone the gate now holds back from an
		// app that declares no format restarts the deletion journal's
		// coverage, and every delta cursor from before the upgrade takes a
		// full sync (restartCoverageOverGatedPaths, round 2 of B489: such a
		// row was served to every app, and would stay on those apps with no
		// tombstone for good).
		//
		// Append-only / idempotent per the ladder contract: the ALTER rides
		// post(), not `sql` (see the v9 docblock).
		version: 61,
		name:    "tracks.correction_key (the WavPack correction file a row was extracted against)",
		sql:     `-- column added idempotently in post(); see Track.correctionKey`,
		post: func(db *sql.DB) error {
			if err := addColumnsIfMissing(db, "tracks",
				tableColumn{"correction_key", "ALTER TABLE tracks ADD COLUMN correction_key TEXT NOT NULL DEFAULT ''"},
			); err != nil {
				return err
			}
			return restartCoverageOverGatedPaths(db)
		},
	},
	{
		// v62 records, per analysed track, the regenerations of its waveform
		// curve that failed on their own account (backlog B652): a curve
		// proven missing is rendered again on access, waveform only, and two
		// failures of it against one build and one version of the source
		// stop it until either changes (WaveformRegenStopAfter). Kept beside
		// the analysis row, never on it: an ordinary analysis rewrites that
		// row whole, and the record must survive a restart for the stop to
		// mean anything, and be read by `bridge doctor`.
		//
		// `source_path` references `track_analysis(source_path)` ON DELETE
		// CASCADE, so the record goes with its analysis row, and with its
		// track through that row's own cascade. `build` is the bridge build
		// the failures were counted under, `source_mtime_ns` and
		// `source_size` the source's version; a failure against another of
		// either starts the count again at one. Column-only: nothing here
		// reaches the wire.
		//
		// Append-only / idempotent per the ladder contract.
		version: 62,
		name:    "waveform_regen_failures (a curve's failed regenerations, per build and source version)",
		sql: `
		CREATE TABLE IF NOT EXISTS waveform_regen_failures (
			source_path      TEXT PRIMARY KEY,
			build            TEXT NOT NULL,
			source_mtime_ns  INTEGER NOT NULL,
			source_size      INTEGER NOT NULL,
			failures         INTEGER NOT NULL,
			first_at         INTEGER NOT NULL,
			last_at          INTEGER NOT NULL,
			reason           TEXT NOT NULL DEFAULT '',
			FOREIGN KEY (source_path) REFERENCES track_analysis(source_path) ON DELETE CASCADE
		);
		`,
	},
	{
		// v63 keeps, per track, the Deezer portrait lookups a stamp could not
		// make (backlog B761, deezer_pending.go): deezer_pending_query, a JSON
		// array of the names searched by and their keys, bound to the artist
		// it was taken for and to the size and mtime of the file the stamp
		// read, so an older binary's stamp or upsert that changes either
		// leaves a claim nothing reads, which every open drops; and
		// deezer_portrait_attempts, one retry account per artist and name key
		// that every caller and every restart shares. NULL is no claim, every
		// existing row's: nothing is inferred for a row enriched before v63.
		// Column-only: never in tags_json, never on the wire.
		//
		// Append-only / idempotent per the ladder contract: the columns ride
		// post(), and the partial index that names them follows them there.
		version: 63,
		name:    "tracks.deezer_pending_* and deezer_portrait_attempts (portrait lookups the Deezer switch refused)",
		sql: `
		CREATE TABLE IF NOT EXISTS deezer_portrait_attempts (
			artist_mbid TEXT    NOT NULL,
			name_key    TEXT    NOT NULL,
			failures    INTEGER NOT NULL DEFAULT 0,
			next_at     INTEGER NOT NULL DEFAULT 0,
			terminal    INTEGER NOT NULL DEFAULT 0,
			updated_at  INTEGER NOT NULL,
			PRIMARY KEY (artist_mbid, name_key)
		) WITHOUT ROWID;
		`,
		post: func(db *sql.DB) error {
			if err := addColumnsIfMissing(db, "tracks",
				tableColumn{"deezer_pending_query", "ALTER TABLE tracks ADD COLUMN deezer_pending_query TEXT"},
				tableColumn{"deezer_pending_mbid", "ALTER TABLE tracks ADD COLUMN deezer_pending_mbid TEXT"},
				tableColumn{"deezer_pending_size", "ALTER TABLE tracks ADD COLUMN deezer_pending_size INTEGER"},
				tableColumn{"deezer_pending_mtime_ns", "ALTER TABLE tracks ADD COLUMN deezer_pending_mtime_ns INTEGER"},
			); err != nil {
				return err
			}
			_, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_tracks_deezer_pending
				ON tracks(deezer_pending_mbid, path) WHERE deezer_pending_query IS NOT NULL`)
			return err
		},
	},
	{
		version: 64,
		name:    "playback_history_identified and history_sync_state (durable identified history)",
		sql:     `-- runs atomically in post()`,
		post:    migrateIdentifiedHistoryV64,
	},
	{
		// v65 is what a deleted playlist keeps once its content has been erased,
		// 30 days after the delete (backlog B749): purged_at, when it was erased
		// on the bridge's clock, and body_digest, a digest of the name and items
		// that went, which still tells a client's identical body from an edited
		// one. Both are NULL while the content is there, every existing row's.
		//
		// A binary from before v65 skips this step and leaves both as they are
		// when it brings such a playlist back, so purged_at alone does not say
		// that a row is erased: it must have no name and no items either.
		//
		// Append-only / idempotent per the ladder contract: the ALTERs ride
		// post(), as v45's does.
		version: 65,
		name:    "playlists.purged_at and body_digest (a deleted playlist whose content was erased)",
		sql:     `-- columns added in post() for idempotency; see migration v9 docblock`,
		post: func(db *sql.DB) error {
			return addColumnsIfMissing(db, "playlists",
				tableColumn{"purged_at", "ALTER TABLE playlists ADD COLUMN purged_at INTEGER"},
				tableColumn{"body_digest", "ALTER TABLE playlists ADD COLUMN body_digest BLOB"},
			)
		},
	},
	{
		// v66 keeps what this bridge says of the files another bridge sent it
		// (backlog B2023, upload_receipts.go): one row per library root and
		// path, with the size, modification time and SHA-256 of the bytes this
		// bridge read. stored_at is when they were known to lie on the disk
		// with every folder on their way, NULL until then. Not tied to tracks:
		// a cover or a booklet is sent too, and a scan knows neither. The
		// partial index is what the pass that settles the rows with no
		// stored_at asks, which are few or none.
		//
		// Append-only / idempotent per the ladder contract.
		version: 66,
		name:    "upload_receipts (what arrived from another bridge, and what of it is stored)",
		sql: `
		CREATE TABLE IF NOT EXISTS upload_receipts (
			root        TEXT    NOT NULL,
			path        TEXT    NOT NULL,
			size        INTEGER NOT NULL,
			mtime_ns    INTEGER NOT NULL,
			sha256      TEXT    NOT NULL,
			owner       TEXT    NOT NULL,
			session     TEXT    NOT NULL,
			received_at INTEGER NOT NULL,
			stored_at   INTEGER,
			PRIMARY KEY (root, path)
		) WITHOUT ROWID;
		CREATE INDEX IF NOT EXISTS idx_upload_receipts_unstored
			ON upload_receipts(root, path) WHERE stored_at IS NULL;
		`,
	},
	{
		// v67 keeps with each receipt what proves its file stored (backlog
		// B2023): 0, this bridge's own sync, as for every row there is, or 1,
		// the proof document of a library on mounted remote storage
		// (upload.receiverProofFile). The step changes no receipt. The partial
		// index holds the rows that wait for that document alone, the one that
		// waits longest first, with the sizes that are added up each time and the
		// two columns its WHERE names, without which that sum reads every row too.
		//
		// Append-only / idempotent per the ladder contract.
		version: 67,
		name:    "upload_receipts.proof (what proves a received file stored)",
		sql:     `-- the column is added in post() for idempotency, and its index after it; see migration v9 docblock`,
		post: func(db *sql.DB) error {
			if err := addColumnsIfMissing(db, "upload_receipts",
				tableColumn{"proof", "ALTER TABLE upload_receipts ADD COLUMN proof INTEGER NOT NULL DEFAULT 0"}); err != nil {
				return err
			}
			_, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_upload_receipts_unproven
				ON upload_receipts(root, received_at, path, size, stored_at, proof) WHERE stored_at IS NULL AND proof = 1`)
			return err
		},
	},
}

func migrateIdentifiedHistoryV64(db *sql.DB) error {
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	tx, err := beginImmediateOn(ctx, conn, nil, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var version int
	if err := tx.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	if version < 64 {
		if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS playback_history_identified (source_incarnation TEXT NOT NULL, history_event_id TEXT NOT NULL, history_id INTEGER NOT NULL, payload_digest TEXT NOT NULL, outcome TEXT NOT NULL, reason TEXT NOT NULL DEFAULT '', PRIMARY KEY (source_incarnation, history_event_id)); CREATE UNIQUE INDEX IF NOT EXISTS idx_history_identified_row ON playback_history_identified(history_id); CREATE TABLE IF NOT EXISTS history_sync_state (id INTEGER PRIMARY KEY CHECK (id = 1), counter INTEGER NOT NULL DEFAULT 0); INSERT OR IGNORE INTO history_sync_state (id, counter) VALUES (1, 0); PRAGMA user_version = 64;`); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// healTransitionBandBandwidths is migration v34's post(): every wf7
// analysis row whose stored bandwidth sits in the decode filter's
// transition band becomes "no measurement", in BOTH places the value
// lives — the queryable column AND the verbatim-served `1BSP` blob —
// plus the parent track's strict-advance `indexed_at` bump so paired
// clients' delta-syncs pick up the cleared value (the same bump
// UpsertAnalysis performs for any visible change; without it the wrong
// readout survives on every synced device until an unrelated change
// happens to touch the row).
//
// The blob patch writes what analyze.EncodeSpectrum emits for an absent
// measurement: bandwidth u32 = 0 (bytes 19–22, 1-based) and cliff
// u16 = 0xFFFF (bytes 23–24), leaving the 24-byte header's other fields
// and the 60 display bands untouched. Bump BEFORE null-out — the
// affected set is identified by the very values being cleared.
// Idempotent: after the first run no row matches the predicate.
func healTransitionBandBandwidths(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	// The `schema_version = 'wf7' AND bandwidth_hz >= 22800` predicate is
	// written VERBATIM in both statements rather than assembled from a
	// shared const — a compile-time-folded concat is equally safe but
	// trips go:S2077 and reads as an assembled query (the PR #495
	// enrichmentMissPredicateSQL convention). Both copies live in this
	// one frozen function; the byte-fixture test pins their agreement.
	now := time.Now().UnixNano()
	if _, err := tx.Exec(`UPDATE tracks SET indexed_at = CASE
			WHEN indexed_at >= ?1 THEN indexed_at + 1 ELSE ?1 END
		WHERE path IN (SELECT source_path FROM track_analysis
			WHERE schema_version = 'wf7' AND bandwidth_hz >= 22800)`, now); err != nil {
		return fmt.Errorf("bump indexed_at: %w", err)
	}
	res, err := tx.Exec(`UPDATE track_analysis SET
			bandwidth_hz = NULL,
			spectrum = CASE
				WHEN spectrum IS NOT NULL AND length(spectrum) >= 24
				THEN substr(spectrum, 1, 18) || x'00000000' || x'ffff' || substr(spectrum, 25)
				ELSE spectrum END
		WHERE schema_version = 'wf7' AND bandwidth_hz >= 22800`)
	if err != nil {
		return fmt.Errorf("null transition-band bandwidths: %w", err)
	}
	if n, err := res.RowsAffected(); err == nil && n > 0 {
		logger.Info("migration v34 healed transition-band bandwidths", "rows", n)
	}
	return tx.Commit()
}

// backfillFormatColumns derives the v25 format-fact columns from
// tags_json for every existing row. Idempotent (re-running recomputes
// the same values); runs inside the bridge's own connection so the
// v4 expression-index function (unicode_lower) is registered. CAST
// keeps SQLite's dynamic typing honest for the numeric columns —
// tags_json carries sampleRate as a JSON number (Go *float64); a
// missing key extracts as NULL and CAST(NULL) stays NULL, preserving
// "unknown". JSON booleans extract as integer 1/0. Keys are
// camelCase and case-sensitive (matches the existing $.artworkMBID
// json_extract usage across the store).
func backfillFormatColumns(db *sql.DB) error {
	_, err := db.Exec(`
		UPDATE tracks SET
			sample_rate     = CAST(json_extract(tags_json, '$.sampleRate')    AS INTEGER),
			bits_per_sample = CAST(json_extract(tags_json, '$.bitsPerSample') AS INTEGER),
			is_dsd          = json_extract(tags_json, '$.isDSD'),
			codec           = json_extract(tags_json, '$.codec')`)
	if err != nil {
		return fmt.Errorf("backfill format columns: %w", err)
	}
	return nil
}

// addDSDRenditionColumns is migration v43's post(): the DSD-rendition
// columns, each added idempotently (the v25 shape — a duplicate ALTER is
// skipped, any OTHER ALTER failure aborts so migrate() never stamps 43
// over a partial schema), then the `tracks.compression` backfill.
//
//   - track_variants.applied_gain_db / true_peak_dbtp (REAL, NULL for
//     every PCM variant): the clip-guarded gain a DSD rendition carries
//     and the true peak it was measured against. NULL is "not a DSD
//     rendition" — a clamped 0 dB gain is a stored 0, never NULL.
//   - upscale_batches.kind ("upscale" / "optimize" / "pcm"): pre-v43
//     optimize batches are recognised by their (target_rate=0,
//     target_bits=16) sentinel; pcm batches need a real discriminator.
//   - tracks.compression: the DSDIFF `CMPR` name (`DST` for DST-compressed
//     DSDIFF) as a plain column, so the DSD-render eligibility SQL can
//     exclude DST rows without json_extract on the browse path — the
//     same reason the v25 format-fact columns exist.
//
// The backfill runs on EVERY attempt, outside the column-exists guard
// (the v30 lesson: an ALTER that committed with a backfill that did not
// must not be stamped over on the next start). Idempotent by
// construction — it only fills NULLs from tags_json.
func addDSDRenditionColumns(db *sql.DB) error {
	for _, a := range []struct{ table, col, typ string }{
		{"track_variants", "applied_gain_db", "REAL"},
		{"track_variants", "true_peak_dbtp", "REAL"},
		{"upscale_batches", "kind", "TEXT NOT NULL DEFAULT ''"},
		{"tracks", "compression", "TEXT"},
	} {
		exists, err := atlasColumnExists(db, a.table, a.col)
		if err != nil {
			return fmt.Errorf("inspect %s.%s: %w", a.table, a.col, err)
		}
		if exists {
			continue
		}
		if _, err := db.Exec("ALTER TABLE " + a.table + " ADD COLUMN " + a.col + " " + a.typ); err != nil {
			return fmt.Errorf("add %s.%s: %w", a.table, a.col, err)
		}
	}
	return backfillCompressionColumn(db)
}

// backfillCompressionColumn derives `tracks.compression` from tags_json
// for every row that has none yet. Rows without the key stay NULL
// (uncompressed / not DSDIFF), which every reader treats as "not DST".
func backfillCompressionColumn(db *sql.DB) error {
	if _, err := db.Exec(`
		UPDATE tracks
		   SET compression = json_extract(tags_json, '$.compression')
		 WHERE compression IS NULL
		   AND json_extract(tags_json, '$.compression') IS NOT NULL`); err != nil {
		return fmt.Errorf("backfill tracks.compression: %w", err)
	}
	return nil
}

// atlasColumnExists reports whether `table` already has a column named `col`,
// via PRAGMA table_info. The v22 migration uses it to make its ADD COLUMNs
// idempotent WITHOUT swallowing non-duplicate ALTER errors (a real failure must
// not let migrate() advance user_version over a partial schema). `table` is a
// compile-time constant — PRAGMA doesn't accept a bound identifier.
func atlasColumnExists(db *sql.DB, table, col string) (bool, error) {
	rows, err := db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid, notnull, pk int
		var name, ctype string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return false, err
		}
		if name == col {
			return true, nil
		}
	}
	return false, rows.Err()
}

// tableColumn is one column a migration may need to add: the name to probe for,
// and the DDL that adds it.
type tableColumn struct{ name, ddl string }

// addColumnsIfMissing adds each column that `table` does not already have.
//
// SQLite has no ADD COLUMN IF NOT EXISTS, and a migration must be re-runnable
// (the ladder's own crash-recovery contract), so every site that adds a column
// has to probe first — and must NOT simply swallow the ALTER error, or a real
// failure would let migrate() advance user_version over a partial schema. This
// names that loop once so a new migration does not restate it.
//
// SHIPPED MIGRATIONS DEPEND ON THIS, so treat it like a migration body: the
// behaviour is frozen. Changing what it does retroactively changes what an
// already-authored migration does on a database that has not run it yet.
//
// Earlier migrations deliberately keep their inline copies rather than being
// converted. The append-only rule forbids rewriting a shipped migration, and a
// behaviour-preserving edit is still an edit somebody has to re-verify against
// every database that has already run it. New ones should call this.
//
// Every `ddl` is a compile-time constant at the call site — ALTER does not
// accept a bound identifier, so no user input reaches it.
func addColumnsIfMissing(db *sql.DB, table string, cols ...tableColumn) error {
	for _, col := range cols {
		exists, err := atlasColumnExists(db, table, col.name)
		if err != nil {
			return fmt.Errorf("inspect %s.%s: %w", table, col.name, err)
		}
		if exists {
			continue
		}
		if _, err := db.Exec(col.ddl); err != nil {
			return fmt.Errorf("add %s.%s: %w", table, col.name, err)
		}
	}
	return nil
}

// NOTE (r1 review #49, dropped): a covering index on
// track_variants(variant_id, source_path, size_bytes) was considered to
// speed up RollupByPrefix("")'s full-table aggregate. It was dropped
// because SQLite's planner then prefers it for the variant-LOOKUP hot
// path (/v1/download?variant=, which filters variant_id=?) over the
// more-selective unicode_lower(source_path) index — a net regression on
// the media-serving path for a marginal gain on a loopback-admin
// dashboard query. Pinned by TestUnicodeLowerVariantIndexIsSelected.

// normalizePathForLookup folds an iOS-shaped track path back toward
// the form Store.GetTrack / GetVariant can compare with manifest's
// canonical (case-preserved) PRIMARY KEY. Three transformations:
//   - collapse `//`, `.`, and `..` segments via path.Clean. Without
//     this, a request shaped `Artist//Album/01.flac` would resolve
//     correctly on disk (filesystem treats `//` as a single
//     separator) but miss the manifest row keyed at the canonical
//     `Artist/Album/01.flac` form, surfacing as
//     ErrUpscaleIneligible / variant_not_found / track_not_found
//     across the API surface (Gemini on PR #147).
//   - strip a single leading "/" (iOS's `share.normalize` adds one
//     to bridge-source paths so SMB and bridge paths share the
//     same anchor; the manifest stores the bridge form without).
//   - the rest of the case fold happens at the SQL layer via
//     `LOWER(path) = LOWER(?)` against the v3 functional index.
//
// Pure / nil-safe / cheap; called from the two lookup helpers
// only, not from write paths (the manifest stays authoritative
// for the original case). Centralizing the cleaning here means
// /v1/download, /v1/download?variant=, and /v1/upscale all benefit
// from the same fix — none of those endpoints have to repeat the
// normalization logic.
func normalizePathForLookup(p string) string {
	if p == "" {
		return ""
	}
	// Root the input before path.Clean to keep the result well-defined
	// (path.Clean("") returns ".", path.Clean("/") returns "/"); strip
	// the leading slash afterwards so the form matches the PRIMARY KEY
	// shape the scanner stores (manifest paths are slash-free).
	cleaned := path.Clean("/" + p)
	cleaned = strings.TrimPrefix(cleaned, "/")
	return cleaned
}

// migrate walks the migration ladder, applying any whose `version`
// exceeds the database's current `PRAGMA user_version`. After each
// step succeeds the version is bumped so a partial-batch rerun
// continues where it left off.
//
// **Pre-ladder DBs** (created before this PR) carry `user_version = 0`
// AND have the v1.1 schema applied via the legacy implicit path.
// Migration 1 is idempotent (`IF NOT EXISTS` everywhere + swallowed
// ALTER), so re-running it on those DBs is a no-op that just bumps
// the version stamp.
func (s *Store) migrate() error {
	ctx := context.Background() // migrations run during OpenStore — no caller ctx.
	var current int
	if err := s.db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&current); err != nil {
		return fmt.Errorf("read user_version: %w", err)
	}
	if current < migrations[len(migrations)-1].version {
		if err := disarmBeforeMigrating(s.path, current, s.migrationPermit); err != nil {
			return err
		}
	}
	for _, m := range migrations {
		if m.version <= current {
			continue
		}
		if _, err := s.db.ExecContext(ctx, m.sql); err != nil {
			return fmt.Errorf("migration %d (%s): %w", m.version, m.name, err)
		}
		if m.post != nil {
			if err := m.post(s.db); err != nil {
				return fmt.Errorf("migration %d (%s) post-DDL: %w", m.version, m.name, err)
			}
		}
		// PRAGMA user_version doesn't accept parameter binding (it's a
		// directive, not DML), so format the int into the literal SQL.
		// The version comes from a hardcoded slice — never user input —
		// so SQL-injection risk is zero.
		if _, err := s.db.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version = %d`, m.version)); err != nil {
			return fmt.Errorf("set user_version to %d: %w", m.version, err)
		}
	}
	// Every open fills rows a rolled-back binary left null. The fill
	// touches only those rows and does not assign indexed_at.
	if err := s.backfillFirstIndexedAt(ctx); err != nil {
		return fmt.Errorf("first_indexed_at backfill: %w", err)
	}
	// And clears every sample kind a rolled-back binary left on a row it
	// rewrote for a changed file (v59), then decides the kind of every
	// undecided row its codec decides: a row from before the column, one a
	// rolled-back binary inserted, or one just cleared. It reads no file;
	// the WAV and AIFF rows are BackfillSampleFormats'. Before the
	// backfill's completion mark it assigns no indexed_at.
	if err := s.clearStaleSampleFormats(ctx); err != nil {
		return fmt.Errorf("sample_format stale kinds: %w", err)
	}
	if err := s.backfillSampleFormatByCodec(ctx); err != nil {
		return fmt.Errorf("sample_format backfill: %w", err)
	}
	// And drops a portrait claim an older binary's write left unbound, and
	// an old retry account no claim names (backlog B761).
	if err := s.clearStalePortraitClaims(ctx); err != nil {
		return fmt.Errorf("deezer portrait claims: %w", err)
	}
	return nil
}

// UnenrichedTracks returns up to limit tracks that haven't been through the
// MusicBrainz/CoverArt pass. Used by internal/enrich.
//
// Ordering is newest-`indexed_at`-first (LIFO), so an album dropped into a
// steady-state library enriches ahead of the older backlog instead of waiting
// behind it alphabetically — the single-goroutine worker's real ceiling is the
// upstream rate limits, not CPU, so which rows drain first is the only lever on
// perceived responsiveness. `path ASC` is the deterministic tie-break: an
// UpsertTrackBatch flush stamps one `indexed_at` for the whole batch, so ties
// are common and would otherwise permute nondeterministically. On a *fresh*
// full scan every row shares ~one `indexed_at`, so the order is a near-no-op
// there (you're waiting for everything anyway) — the win is precisely the
// add-one-album-to-a-big-library case.
//
// The sort+LIMIT is isolated into a subquery that selects only `path`, so
// SQLite's sorter materializes the lightweight (path, indexed_at) keys of the
// unenriched pool — NOT the heavy `tags_json` BLOB living in each row's B-tree
// leaf — and the outer query then reads `tags_json` for just the ~limit winning
// paths via primary-key lookups. On a heavy fresh backlog (every row
// `enriched_at = 0`) that's a 50k-lightweight-key sort + ~100 blob reads instead
// of pulling 50k blobs through the sorter, which matters on slow flash
// (Pi/SD-card) during the 15s poll. The sort itself is unavoidable (finding the
// newest-N needs it); a composite `(enriched_at, indexed_at)` index would make
// it a bounded index-range scan, but it costs write-amplification on every track
// write for a gain the path-only subquery already largely captures, so it's left
// off. (Gemini review on PR #490.)
//
// Each Track carries the version of the row it was read from
// (Track.rowVersion), which MarkEnriched requires the row to still have: the
// enricher stamps a row seconds or minutes after this read, and a row the
// scanner or a reconciliation pass rewrote in between is not the row it
// enriched. Its Path is the row's own, which the stamp finds the row by, not
// tags_json's copy (decodeStoredTrack): a track whose name is not UTF-8 was
// never stamped by that copy, and was offered again in every batch.
func (s *Store) UnenrichedTracks(ctx context.Context, limit int) ([]Track, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT path, tags_json, indexed_at FROM tracks
		WHERE path IN (
			SELECT path FROM tracks
			WHERE enriched_at = 0
			ORDER BY indexed_at DESC, path ASC
			LIMIT ?
		)
		ORDER BY indexed_at DESC, path ASC
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	// Pre-size to the LIMIT (normalized above): the loop appends at most
	// `limit` rows, so this avoids the append-growth reallocations. Cap the
	// hint so a caller passing a huge limit can't pre-allocate a giant
	// backing array when few rows are actually unenriched (BatchLimit is
	// caller-controlled, only floored at <=0); append still grows past the
	// cap in the rare large-batch case.
	capHint := limit
	if capHint > 1000 {
		capHint = 1000
	}
	out := make([]Track, 0, capHint)
	for rows.Next() {
		var path string
		var raw []byte
		var version int64
		if err := rows.Scan(&path, &raw, &version); err != nil {
			return nil, err
		}
		var t Track
		if err := decodeStoredTrack(raw, &t); err != nil {
			return nil, err
		}
		t.Path = path
		t.rowVersion, t.hasRowVersion = version, true
		out = append(out, t)
	}
	return out, rows.Err()
}

// HasTracksWithCodec reports whether any indexed track carries the given
// codec, matched case-insensitively against the v25 `codec` column.
//
// Existence-only (`LIMIT 1`), so it costs a scan that stops at the first hit
// rather than a full COUNT — this backs a `bridge doctor` line, not a metric.
// Suppressed duplicates and UPnP-routed rows are deliberately INCLUDED: the
// question is "does this operator have files of this kind", which is about the
// library, not about what `/v1` serves.
func (s *Store) HasTracksWithCodec(ctx context.Context, codec string) (bool, error) {
	var one int
	err := s.db.QueryRowContext(ctx,
		`SELECT 1 FROM tracks WHERE codec IS NOT NULL AND lower(codec) = lower(?) LIMIT 1`,
		codec).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("has tracks with codec: %w", err)
	}
	return true, nil
}

// formatColumnBinds returns SQL-nullable binds for the v25 format-fact
// columns (sample_rate / bits_per_sample / is_dsd / codec) and the v43
// `compression` column, derived from the Track's own fields. Untouched values stay nil → SQL NULL,
// preserving "unknown" for rows whose extractor couldn't determine
// geometry. Pointer fields are nil-checked BEFORE dereference —
// Track.SampleRate is *float64 and a blind deref would panic on
// geometry-less rows (dhowden fallback paths leave them populated,
// but the WAV/AIFF walkers and hand-built test fixtures may not).
// Shared by UpsertTrack and UpsertTrackBatch so the two write paths
// can't drift.
func formatColumnBinds(t *Track) (rate, bits, isDSD, codec, compression any) {
	if t.SampleRate != nil {
		rate = int64(*t.SampleRate)
	}
	if t.BitsPerSample != nil {
		bits = int64(*t.BitsPerSample)
	}
	if t.IsDSD != nil {
		isDSD = boolToInt(*t.IsDSD)
	}
	if t.Codec != "" {
		codec = t.Codec
	}
	// v43: the DSDIFF compression name ("DST" when DST-compressed) as a
	// plain column; NULL when the extractor stamped none.
	if t.Compression != "" {
		compression = t.Compression
	}
	return rate, bits, isDSD, codec, compression
}

// coerceStoredUTF8 replaces each run of bytes that are not UTF-8, in the text
// tags_json stores, with one U+FFFD. json.Marshal on go1.26.6 writes such a
// byte as the \ufffd escape, and the value read back marshals the replacement
// character itself, so the version-stale diff never matches (backlog B181).
// go1.27's default encoder writes the replacement raw, which hides that, and
// its GOEXPERIMENT=nojsonv2 build still writes the escape: coerced, the stored
// text marshals the same under either. A string that is already UTF-8 is
// unchanged. Path is the row key and is not touched here; marshalForStorage
// coerces its own copy.
func coerceStoredUTF8(t *Track) {
	const repl = "\uFFFD"
	t.Title = strings.ToValidUTF8(t.Title, repl)
	t.Artist = strings.ToValidUTF8(t.Artist, repl)
	t.AlbumArtist = strings.ToValidUTF8(t.AlbumArtist, repl)
	t.Album = strings.ToValidUTF8(t.Album, repl)
	t.Genre = strings.ToValidUTF8(t.Genre, repl)
	t.MusicBrainzTrackID = strings.ToValidUTF8(t.MusicBrainzTrackID, repl)
	t.MusicBrainzAlbumID = strings.ToValidUTF8(t.MusicBrainzAlbumID, repl)
	t.ArtworkMBID = strings.ToValidUTF8(t.ArtworkMBID, repl)
	t.ArtistMBID = strings.ToValidUTF8(t.ArtistMBID, repl)
	t.ArtistMBIDWithdrawn = strings.ToValidUTF8(t.ArtistMBIDWithdrawn, repl)
	t.Codec = strings.ToValidUTF8(t.Codec, repl)
	t.Compression = strings.ToValidUTF8(t.Compression, repl)
	t.Composer = strings.ToValidUTF8(t.Composer, repl)
	t.Conductor = strings.ToValidUTF8(t.Conductor, repl)
	t.Work = strings.ToValidUTF8(t.Work, repl)
}

// marshalForStorage encodes a Track into the JSON blob written to
// `tags_json`. **Strips `Enriched` before marshalling** so the field
// is never persisted in the blob — the column-truth invariant is that
// `Track.Enriched` is column-derived (`enriched_at != 0`) at read
// time and must not exist in `tags_json`.
//
// Without this, a caller that takes a `Track` from `ListTracks` /
// `ListTracksPage` (which DO splice `Enriched` from the column) and
// passes it back into `UpsertTrack` or `MarkEnriched` would persist
// the spliced value into `tags_json`. Then `GetTrack` /
// `UnenrichedTracks` (which read only the JSON, not the column)
// would deserialize a stale `Enriched` flag — and an `UpsertTrack`
// that resets `enriched_at = 0` would leave the column saying "not
// enriched" while the JSON says "enriched: true". CodeRabbit caught
// the latent risk on PR #68 even though no caller exercises it
// today; this defensive shim makes the invariant structural rather
// than relying on every future caller to remember.
func marshalForStorage(t *Track) ([]byte, error) {
	clone := *t
	// The clone's path is coerced too. The row key stays the path on disk;
	// only the JSON copy is made into UTF-8, which is what a later read
	// compares against. An ASCII path is unchanged.
	coerceStoredUTF8(&clone)
	clone.Path = strings.ToValidUTF8(clone.Path, "\uFFFD")
	// A correction file's path likewise (backlog B489), on a copy of its
	// own: the pointer is the caller's.
	if clone.Correction != nil {
		c := *clone.Correction
		c.Path = strings.ToValidUTF8(c.Path, "\uFFFD")
		clone.Correction = &c
	}
	clone.Enriched = nil
	// Variants are column-derived (spliced from the variants table at
	// read time via scanTrackVariants, same as Enriched). Zero them so a
	// caller that round-trips a ListTracks Track back through a write
	// path — e.g. ApplyAlbumArtistReconciliation — can't freeze stale
	// variants into tags_json, where the JSON-only readers (GetTrack /
	// UnenrichedTracks) would then return them.
	clone.Variants = nil
	// WaveformTag is column-derived (spliced from track_analysis at
	// read time, same as Enriched / Variants). Zero it before the
	// blob marshal so a caller that round-trips a read Track back
	// through a write path can't leak the spliced value into
	// tags_json, where the JSON-only readers (GetTrack /
	// UnenrichedTracks) would then return a stale tag contradicting
	// the track_analysis column.
	clone.WaveformTag = ""
	clone.LyricsTag = ""
	// ArtworkVersion is column-derived (spliced from the artwork_version column
	// at read time, same as Enriched / WaveformTag) and set ONLY by the
	// premium-cover refetch path. Zero it before the blob marshal so a caller
	// that round-trips a read Track back through a write path can't freeze the
	// spliced value into tags_json (where the JSON-only readers would surface a
	// stale version) AND can't have UpsertTrack's tags_json clobber the column.
	clone.ArtworkVersion = ""
	// BookletTag is column-derived exactly like ArtworkVersion (spliced from
	// the booklet_tag column at read time, set only by the harvest worker's
	// availability check and tag repair) — same zero-before-marshal contract.
	clone.BookletTag = ""
	// FirstIndexedAt is spliced from tracks.first_indexed_at. A round trip
	// through tags_json would freeze a column the next read overwrites.
	clone.FirstIndexedAt = nil
	// SampleFormat is spliced from tracks.sample_format, the column the
	// track writes store it in (sampleFormatColumn), like FirstIndexedAt:
	// in tags_json it would be a second copy, and the version-stale diff
	// compares tags_json, which must not see a kind the stamp leg records.
	clone.SampleFormat = ""
	// ReplayGainTrackDB is DUAL-source: a curated tag (the scanner
	// extracted it — must persist) OR an analysis splice (must NOT
	// persist, else a round-tripped read Track freezes the analysis value
	// into tags_json as a faux curated tag that wins over future analysis
	// recomputes/deletes). Scrub ONLY the analysis-derived case, flagged
	// by spliceAnalysisReplayGain. Unlike Enriched / WaveformTag (always
	// column-derived, zeroed unconditionally), this one is conditional.
	if clone.replayGainFromAnalysis {
		clone.ReplayGainTrackDB = nil
	}
	// KeyRoot/KeyMode are analysis-only (no curated tag source today), so
	// — like WaveformTag — zero them unconditionally so a round-tripped
	// read Track never freezes them into tags_json. BPM is dual-source
	// like ReplayGain: scrub ONLY the analysis-derived case.
	clone.KeyRoot = nil
	clone.KeyMode = ""
	if clone.bpmFromAnalysis {
		clone.BPM = nil
	}
	// BPMEstimated is read-derived ONLY (set at the same splice as
	// bpmFromAnalysis) — zero unconditionally so a round-tripped read
	// Track can never freeze the marker into tags_json, where it would
	// label a later curated tag as an estimate.
	clone.BPMEstimated = false
	// The wf4 quality scalars are analysis-only like KeyRoot/KeyMode —
	// zero unconditionally so a round-tripped read Track never freezes
	// them into tags_json.
	clone.TruePeakDB = nil
	clone.DRScore = nil
	clone.BandwidthHz = nil
	clone.AudioMD5State = ""
	if t.taggedYear == nil {
		return json.Marshal(&clone)
	}
	return json.Marshal(storedTrackWithRecord{Track: &clone, TaggedYear: &taggedYearJSON{Year: t.taggedYear.year}})
}

// taggedYearKey is the tags_json key of the year pass's record
// (Track.taggedYear). No exported Track field marshals under it.
const taggedYearKey = "taggedYear"

// taggedYearJSON is a yearRecord as tags_json stores it: an object, so a
// tag that gave no year (`{}`) is told apart from no record (no key).
type taggedYearJSON struct {
	Year *int `json:"year,omitempty"`
}

// storedTrackWithRecord is a Track as tags_json stores it with the year
// pass's record: encoding/json writes the embedded Track's fields, in their
// order, and then the record, last, under taggedYearKey. The record was
// spliced into the marshalled bytes by hand until round 3 of backlog B756,
// which a size computed from their length did (CodeQL's
// go/allocation-size-overflow); the bytes are the same.
type storedTrackWithRecord struct {
	*Track
	TaggedYear *taggedYearJSON `json:"taggedYear"`
}

// decodeStoredTrack decodes a row's tags_json into t, the year pass's record
// (Track.taggedYear) included, which json.Unmarshal of a Track cannot see.
// Every reader of a stored Track decodes through it, so a writer that writes
// back a Track it read (the enricher's stamp, the reconciliation writer)
// keeps the record.
//
// The Path it gives is the stored copy, one U+FFFD for each run of bytes that
// are not UTF-8 (marshalForStorage). For such a name that is no row's path, or
// the path of another file really named so. UnenrichedTracks, GetTrack,
// FinishedTrack and streamTracksToReconcile, whose Tracks are written back by
// their Path, put their row's in its place. The list, the streams and the pages
// (scanListedTrack) keep the copy, which is what a client is sent and a page's
// cursor is made of.
func decodeStoredTrack(raw []byte, t *Track) error {
	if err := json.Unmarshal(raw, t); err != nil {
		return err
	}
	rec, err := decodeStoredRecord(raw)
	if err != nil {
		return err
	}
	t.taggedYear = rec
	return nil
}

// decodeStoredRecord is the year pass's record a row's tags_json holds, nil
// for none. It is looked for only in a row that holds its key, so a row
// without one costs a byte search.
func decodeStoredRecord(raw []byte) (*yearRecord, error) {
	if !bytes.Contains(raw, []byte(`"`+taggedYearKey+`"`)) {
		return nil, nil
	}
	var rec struct {
		TaggedYear *taggedYearJSON `json:"taggedYear"`
	}
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, err
	}
	if rec.TaggedYear == nil {
		return nil, nil
	}
	return &yearRecord{year: rec.TaggedYear.Year}, nil
}

// ErrTrackChanged answers a write back of a row that is no longer the row
// the Track was read from (Track.rowVersion): another writer rewrote it in
// between, it was deleted, or, for a Track FinishedTrack gave, it was queued
// for enrichment again. Nothing was written. MarkEnriched returns it, and the
// enricher then leaves the row as it is: an unenriched one is in its next
// batch, read again.
var ErrTrackChanged = errors.New("manifest: track changed since it was read")

// errTrackNotRead refuses a write back of a Track the store did not hand
// out (Track.hasRowVersion false): with no version to compare, the write
// could replace anything written since whatever the Track was built from.
var errTrackNotRead = errors.New("manifest: track was not read from the store, so there is no version to check the write against")

// markEnrichedSQL binds (tags_json, enriched_at, clock, decided, claim,
// claim's artist, stamp's artist, path, version). The indexed_at expression
// is indexedAtAdvanceSQL verbatim — see its docblock for why it is not
// concatenated in. The version is the row's indexed_at when the Track was
// read: a row another writer changed since has another, and the statement
// then updates nothing and returns no row. The portrait claim (backlog B761)
// is the pass's where it decided one (?4), bound to the file as the row
// holds it, and otherwise the row's own while the stamp keeps its artist,
// none when the stamp gives the row another.
const markEnrichedSQL = `
		UPDATE tracks
		   SET tags_json   = ?,
		       enriched_at = ?,
		       indexed_at  = MAX(?, COALESCE((SELECT MAX(indexed_at) FROM tracks), 0) + 1, COALESCE((SELECT MAX(deleted_at) FROM manifest_deletions), 0) + 1, COALESCE((SELECT CAST(v AS INTEGER) FROM scan_state WHERE k = 'deletion_journal_coverage_start_ns'), 0) + 1),
		       deezer_pending_query = CASE WHEN ?4 THEN ?5 WHEN deezer_pending_mbid IS ?7 THEN deezer_pending_query END,
		       deezer_pending_mbid = CASE WHEN ?4 THEN ?6 WHEN deezer_pending_mbid IS ?7 THEN deezer_pending_mbid END,
		       deezer_pending_size = CASE WHEN ?4 THEN CASE WHEN ?5 IS NOT NULL THEN size END WHEN deezer_pending_mbid IS ?7 THEN deezer_pending_size END,
		       deezer_pending_mtime_ns = CASE WHEN ?4 THEN CASE WHEN ?5 IS NOT NULL THEN mtime_ns END WHEN deezer_pending_mbid IS ?7 THEN deezer_pending_mtime_ns END
		 WHERE path = ? AND indexed_at = ?
		RETURNING indexed_at`

// MarkEnriched updates a Track's stored tags (with enricher additions) and
// stamps enriched_at so the worker won't re-process it.
//
// It writes only while the row is still the one t was read from
// (t.rowVersion, recorded by the store's read), and otherwise
// writes nothing and returns ErrTrackChanged. It writes back the WHOLE
// tags_json it read, and until backlog B187 it did so whatever had happened
// to the row since: a file retagged while the enricher worked on it kept its
// old title and its old size inside tags_json, and a cover added beside it
// lost the scanner's local- art, with enriched_at set, so the enricher never
// came back to it; and the skip gate compares the size and mtime COLUMNS,
// which this never writes, so no scan did either. Left unenriched, the row is
// in the enricher's next batch, read again. A Track the store did not hand
// out has no version to compare, and is refused (errTrackNotRead). On
// success t records the version it wrote.
//
// A Track FinishedTrack gave is written only while its row is still finished,
// too, and otherwise answers ErrTrackChanged as well (Track.readFinished).
//
// A row never holds an artist id and says it was withdrawn: a stamp that gives the
// row the withdrawn id as its own again, letter case aside, clears that mention
// (Track.ArtistMBIDWithdrawn).
//
// Holds `s.mu` for the SQL exec so an in-flight enrichment update never
// races a `UpsertTrackBatch` from the scanner — both are writers and
// the contract documented on the Store type forbids them from
// overlapping in SQLite. JSON marshalling stays outside the lock, but for
// the rare row whose year record was written since t was read, so the
// critical section is the reads of what the row holds by now and the one
// statement.
func (s *Store) MarkEnriched(ctx context.Context, t *Track) error {
	if !t.hasRowVersion {
		return fmt.Errorf("MarkEnriched %s: %w", t.Path, errTrackNotRead)
	}
	if strings.EqualFold(t.ArtistMBIDWithdrawn, t.ArtistMBID) {
		t.ArtistMBIDWithdrawn = ""
	}
	raw, err := marshalForStorage(t)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if t.readFinished {
		// A row queued for enrichment again keeps its indexed_at, so the
		// compare-and-set below cannot see that it waits for its lookup.
		var finished int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tracks WHERE path = ? AND enriched_at != 0`, t.Path).Scan(&finished); err != nil {
			return err
		}
		if finished == 0 {
			return ErrTrackChanged
		}
	}
	// The year pass's record is the row's, never t's: a record written alone
	// since t was read (the stamp leg's yearRecordOnly write, backlog B756
	// round 3) moved no indexed_at, so the compare-and-set below cannot see
	// it, and t's copy would put the old record back. A row no longer at t's
	// version has none to carry; the statement then writes nothing.
	if carried, ok, err := s.storedYearRecordAt(ctx, t.Path, t.rowVersion); err != nil {
		return err
	} else if ok && !sameYearRecord(carried, t.taggedYear) {
		withRow := *t
		withRow.taggedYear = carried
		if raw, err = marshalForStorage(&withRow); err != nil {
			return err
		}
		t.taggedYear = carried
	}
	// `indexed_at` MUST bump on every enrichment write — without it,
	// iOS delta-sync (`WHERE indexed_at > since`) silently drops
	// enriched rows from incremental manifest fetches. The track was
	// already in the manifest at its UpsertTrack-time indexed_at, so
	// iOS's last sync `since` is later than that, and the freshly-
	// enriched tags_json would otherwise never surface until a full
	// manifest re-pull. Gemini Medium on PR #215 caught this.
	//
	// The bump is indexedAtAdvanceSQL's (markEnrichedSQL), which clears the
	// library-wide max, so a same-nanosecond clock (test-injected fakes,
	// low-res wall clocks, rapid back-to-back enrichment writes) still
	// produces a strictly-greater indexed_at. That is also what makes
	// indexed_at a version: every tags_json writer moves it, but the stamp
	// leg's write of a year record alone, which is carried above.
	//
	// The v25 format-fact columns are deliberately NOT re-stamped here:
	// enrichment only adds MBIDs / artwork refs to tags_json — it never
	// changes sampleRate / bitsPerSample / isDSD / codec — and the tags_json
	// it writes was read at the version it compares, beside those columns.
	// The pass's portrait lookups merge into the row's claim as it stands at
	// t's version, for the artist the stamp writes alone (backlog B761).
	var decided bool
	var claim, claimMBID any
	if c := t.portrait; c != nil && c.mbid != "" && c.mbid == t.ArtistMBID {
		prev, prevMBID, bound, err := s.storedClaimAt(ctx, t.Path, t.rowVersion)
		if err != nil {
			return err
		}
		decided, claim = true, claimBlob(c.merged(prev, prevMBID, bound))
		if claim != nil {
			claimMBID = c.mbid
		}
	}
	now := s.now().UnixNano()
	var wrote int64
	err = s.db.QueryRowContext(ctx, markEnrichedSQL, raw, now, now, decided, claim, claimMBID, t.ArtistMBID, t.Path, t.rowVersion).Scan(&wrote)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrTrackChanged
	}
	if err != nil {
		return err
	}
	t.rowVersion = wrote
	s.noteLibrary(ctx)
	return nil
}

// storedYearRecordAt is the year pass's record of the row at path while it
// is at version (Track.rowVersion), and ok false when no row is there at that
// version. The caller holds s.mu.
func (s *Store) storedYearRecordAt(ctx context.Context, path string, version int64) (rec *yearRecord, ok bool, err error) {
	var raw []byte
	err = s.db.QueryRowContext(ctx, `SELECT tags_json FROM tracks WHERE path = ? AND indexed_at = ?`, path, version).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	rec, err = decodeStoredRecord(raw)
	return rec, err == nil, err
}

// enrichmentMissPredicateSQL is the "this row is missing something the enricher
// was supposed to fill" test, shared by ResetEnrichedMisses and its
// folder-scoped twin ResetEnrichedMissesUnderPrefix so the two cannot drift.
//
// COALESCE-to-” folds JSON-null/absent and explicit-empty into one predicate —
// Track MBID fields are omitempty so absent is the normal shape, but the
// Distinct*MBIDs enumerators guard != ” for the same defensive reason
// (CodeRabbit + Gemini on PR #495).
//
// The musicBrainzAlbumID arm is NOT redundant with artworkMBID. artworkMBID
// also carries the scanner's `local-<sha256>` sentinel for embedded APIC /
// folder.jpg art, so a track whose album never resolved on MusicBrainz but
// which HAS local cover art reads as "not missing" on the artwork arm while
// still having no release MBID at all — and therefore no Atlas description,
// label, genres, booklet or premium cover, all of which key on it.
//
// Measured on the production bridge when the arm was added (2026-07-29): 8,945
// of 19,482 tracks had no album MBID, and 6,801 of those — every one via a
// local- sentinel — were invisible to the two-arm predicate. The operator
// pressed "Retry missing" and 76% of the affected rows silently stayed put.
//
// Still scoped to rows that actually miss data, so a full-library MB/CAA
// re-crawl is never triggered: on that same library this selects 46% of rows,
// and the enricher's album/artist LRU caches collapse them to a few hundred
// distinct upstream queries.
// It is spelled out VERBATIM inside each statement below rather than
// concatenated into them. A `const stmt = "…" + predicate` form is folded at
// compile time and is exactly as safe, but it still reads as an assembled query
// — to a reviewer and to SonarCloud's go:S2077 alike — and the whole statement
// is easier to read in one piece anyway. TestEnrichmentMissPredicateIsShared
// asserts both statements embed this text byte-for-byte, so the copies cannot
// drift; that test is the thing keeping them honest, not the concatenation.
const enrichmentMissPredicateSQL = `(COALESCE(json_extract(tags_json, '$.artworkMBID'), '') = ''
		     OR COALESCE(json_extract(tags_json, '$.artistMBID'), '') = ''
		     OR COALESCE(json_extract(tags_json, '$.musicBrainzAlbumID'), '') = '')`

// resetEnrichedMissesSQL is the library-wide "Retry missing" statement.
const resetEnrichedMissesSQL = `
		UPDATE tracks SET enriched_at = 0
		 WHERE enriched_at > 0
		   AND (COALESCE(json_extract(tags_json, '$.artworkMBID'), '') = ''
		     OR COALESCE(json_extract(tags_json, '$.artistMBID'), '') = ''
		     OR COALESCE(json_extract(tags_json, '$.musicBrainzAlbumID'), '') = '')`

// resetEnrichedMissesUnderPrefixSQL is its folder-scoped twin. Takes the
// subtree base (slash-free) as both bind parameters.
//
// Byte-range, not LIKE: SQLite's default LIKE folds ASCII case, so the
// folder-scoped "Retry metadata" button also re-queued a case-twin
// sibling folder's tracks. This is one of the few sanctioned
// `enriched_at` writers and its whole justification is that it is
// tightly scoped — a predicate that silently covers a folder the
// operator did not select sends real MB/CAA/Deezer traffic for it.
const resetEnrichedMissesUnderPrefixSQL = `
		UPDATE tracks SET enriched_at = 0
		 WHERE enriched_at > 0
		   AND path COLLATE BINARY >= ? || '/'
		   AND path COLLATE BINARY < ? || '0'
		   AND (COALESCE(json_extract(tags_json, '$.artworkMBID'), '') = ''
		     OR COALESCE(json_extract(tags_json, '$.artistMBID'), '') = ''
		     OR COALESCE(json_extract(tags_json, '$.musicBrainzAlbumID'), '') = '')`

// enrichmentBreakdownSQL backs the dashboard's enrichment card. `matched` is
// the NEGATION of the same miss-predicate the two statements above use, so the
// card's "missing" count is exactly what the "Retry missing" button re-queues —
// see EnrichmentBreakdown for why that equality is load-bearing.
const enrichmentBreakdownSQL = `
		SELECT
			(SELECT COUNT(*) FROM tracks WHERE enriched_at = 0),
			(SELECT COUNT(*) FROM tracks WHERE enriched_at > 0
				AND NOT (COALESCE(json_extract(tags_json, '$.artworkMBID'), '') = ''
				      OR COALESCE(json_extract(tags_json, '$.artistMBID'), '') = ''
				      OR COALESCE(json_extract(tags_json, '$.musicBrainzAlbumID'), '') = '')),
			(SELECT COUNT(*) FROM tracks),
			(SELECT MAX(enriched_at) FROM tracks)`

// ResetEnrichedMisses re-queues every track the enricher finished WITHOUT a
// full result — enriched (enriched_at > 0) but still missing its release
// artwork MBID, its artist MBID, or its release MBID — by resetting
// enriched_at to 0 so the worker's `WHERE enriched_at = 0` query picks it up
// again. This is the operator-triggered "Retry missing" reset behind
// POST /api/enrichment/retry: the third sanctioned enriched_at writer alongside
// the upsert reset and MarkEnriched (see CLAUDE.md "enriched_at monotonicity").
// It is semantically the documented manual `UPDATE tracks SET enriched_at = 0`
// recipe, scoped to the rows that actually miss data (see
// enrichmentMissPredicateSQL).
//
// indexed_at is deliberately NOT bumped — nothing about the row's content
// changed yet; MarkEnriched bumps it when the retry actually lands new data.
// UPnP-routed rows flow through the enricher like filesystem rows (the worker
// query has no routing anti-join), so no exclusion is needed here either.
// Holds s.mu (writer contract). Returns the number of rows re-queued.
func (s *Store) ResetEnrichedMisses(ctx context.Context) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.ExecContext(ctx, resetEnrichedMissesSQL)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ResetEnrichedByArtistMBIDs re-queues every enriched track whose artistMBID
// is in the given set. The admin "Retry missing" handler uses it for the
// facet ResetEnrichedMisses can't express in SQL: artistMBID resolved but the
// cached artist image file is missing on disk (the have/missing set is
// computed in Go from the artwork cache dir). Re-running the enricher on
// those rows re-fetches the Deezer artist image; the album-level caches make
// the MB half of the re-run cheap. Same enriched_at-writer sanction and
// no-indexed_at-bump contract as ResetEnrichedMisses.
//
// The set is passed as ONE bound JSON-array parameter consumed via
// json_each — static statements with no placeholder construction (no S2077
// surface) and no bind-variable-ceiling chunking. Holds s.mu.
//
// In the same transaction it is Retry missing's override of the portrait
// lookups these artists' answers or failures ended (backlog B761): their
// accounts go, so each such name a row keeps is due again, whatever
// enriched_at says (an earlier facet may have queued the row already); a
// name's live backoff stays. The count is the rows it queued, as before.
func (s *Store) ResetEnrichedByArtistMBIDs(ctx context.Context, mbids []string) (int64, error) {
	if len(mbids) == 0 {
		return 0, nil
	}
	blob, err := json.Marshal(mbids)
	if err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM deezer_portrait_attempts
		 WHERE terminal != 0 AND artist_mbid IN (SELECT value FROM json_each(?))`, string(blob)); err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `
		UPDATE tracks SET enriched_at = 0
		 WHERE enriched_at > 0
		   AND json_extract(tags_json, '$.artistMBID') IN (SELECT value FROM json_each(?))
	`, string(blob))
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// ApplyAlbumArtistReconciliation rewrites tags_json for each supplied
// track (its AlbumArtist already set to the reconciled value) and bumps
// indexed_at so iOS delta-sync surfaces the change. enriched_at is
// deliberately LEFT UNTOUCHED — reconciliation is a metadata-consistency
// pass, NOT (re-)enrichment, so it must neither reset the enricher's
// progress (which would re-trigger MusicBrainz lookups) nor mark
// unenriched rows done. DB-only; no network.
//
// One transaction + one reused prepared statement, mirroring
// UpsertTrackBatch. Holds s.mu for the writer contract. indexed_at
// advances through indexedAtAdvanceSQL, as MarkEnriched's does, so a
// same-nanosecond clock still produces a strictly-greater value, keeping
// delta-sync's `> since` boundary correct. A row another writer changed
// since the pass read it is not written (applyReconciledTracks). Returns
// the number of rows actually updated.
func (s *Store) ApplyAlbumArtistReconciliation(ctx context.Context, changed []Track) (int, error) {
	return s.applyReconciledTracks(ctx, changed)
}

// ApplyYearReconciliation persists year-reconciled tracks: the tracks
// reconcileYears gives their album's one year (a missing year, a
// composition date, or another recording year rewritten to the album's
// dominant one), and the strays reconcileYearsByMBID fills. Identical
// contract to ApplyAlbumArtistReconciliation: rewrites tags_json,
// strict-advances indexed_at so iOS delta-sync surfaces the change, and
// leaves enriched_at untouched (reconciliation is a metadata-consistency
// pass, not re-enrichment).
func (s *Store) ApplyYearReconciliation(ctx context.Context, changed []Track) (int, error) {
	return s.applyReconciledTracks(ctx, changed)
}

// ApplyTrackNumberReconciliation persists track-number-backfilled tracks (the
// per-file fill in backfillTrackNumbersFromPath). Identical contract to
// ApplyYearReconciliation: rewrites tags_json, strict-advances indexed_at so
// iOS delta-sync surfaces the new track number, and leaves enriched_at
// untouched (a metadata-consistency pass, not re-enrichment).
func (s *Store) ApplyTrackNumberReconciliation(ctx context.Context, changed []Track) (int, error) {
	return s.applyReconciledTracks(ctx, changed)
}

// ApplyAlbumTitleReconciliation persists album-title-reconciled tracks (the
// folder-name-garbage rewrite in reconcileAlbumTitles). Identical contract to
// ApplyAlbumArtistReconciliation: rewrites tags_json in one transaction,
// strict-advances indexed_at so iOS delta-sync surfaces the change, and leaves
// enriched_at untouched (a metadata-consistency pass, not re-enrichment).
func (s *Store) ApplyAlbumTitleReconciliation(ctx context.Context, changed []Track) (int, error) {
	return s.applyReconciledTracks(ctx, changed)
}

// applyReconciledTrackSQL binds (tags_json, clock, path, version). The
// indexed_at expression is indexedAtAdvanceSQL verbatim — see its docblock.
// The version is the row's indexed_at when the pass read it (GetTrack): a
// row another writer changed since has another, and the statement updates
// nothing.
const applyReconciledTrackSQL = `
		UPDATE tracks
		   SET tags_json  = ?,
		       indexed_at = MAX(?, COALESCE((SELECT MAX(indexed_at) FROM tracks), 0) + 1, COALESCE((SELECT MAX(deleted_at) FROM manifest_deletions), 0) + 1, COALESCE((SELECT CAST(v AS INTEGER) FROM scan_state WHERE k = 'deletion_journal_coverage_start_ns'), 0) + 1)
		 WHERE path = ? AND indexed_at = ?`

// applyReconciledTracks is the shared writer behind the post-scan
// metadata-reconciliation passes (AlbumArtist, Year, TrackNumber). See
// ApplyAlbumArtistReconciliation's docblock above for the full invariants.
//
// Each row is written only while it is still the one the pass read
// (Track.rowVersion, from GetTrack), since the write carries the whole
// tags_json that read returned. The enricher stamps rows while the scan's
// tail runs, and until backlog B187 a pass that read a row before the stamp
// and wrote it after put back the pre-stamp tags_json: every MBID gone, with
// enriched_at set, so the enricher never came back to it. A row changed since
// its read is skipped (not counted), and the next scan reconciles it from
// what it holds then. A Track the store did not hand out has no version to
// compare, and fails the whole batch before anything is written
// (errTrackNotRead).
func (s *Store) applyReconciledTracks(ctx context.Context, changed []Track) (int, error) {
	if len(changed) == 0 {
		return 0, nil
	}
	// Pre-marshal every row OUTSIDE s.mu so the writer mutex only covers the
	// actual SQLite writes — mirrors UpsertTrackBatch (Gemini on PR #71). On a
	// split-album-heavy first reconcile `changed` can be thousands of rows;
	// marshaling under the lock would block the enricher/scanner writers for
	// the whole batch. A marshal error returns before any lock/tx is taken
	// (fails safe — strictly cleaner than the prior rollback-on-marshal path).
	// `changed` is freshly built by loadAndApplyReconciled from per-row
	// GetTrack results and isn't shared with the enricher/scanner goroutines,
	// so reading it unlocked here is safe.
	type reconciledRow struct {
		path    string
		raw     []byte
		version int64
	}
	rows := make([]reconciledRow, len(changed))
	for i := range changed {
		if !changed[i].hasRowVersion {
			return 0, fmt.Errorf("reconcile %s: %w", changed[i].Path, errTrackNotRead)
		}
		raw, err := marshalForStorage(&changed[i])
		if err != nil {
			return 0, err
		}
		rows[i] = reconciledRow{path: changed[i].Path, raw: raw, version: changed[i].rowVersion}
	}
	// A scan cancelled mid-reconcile shouldn't acquire the writer mutex and
	// open a write transaction after the (now-unlocked) marshal loop.
	if err := ctx.Err(); err != nil {
		return 0, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	// The v25 format-fact columns are deliberately NOT re-stamped here:
	// reconciliation edits AlbumArtist / Year only — never the format
	// fields — so the columns stamped at Upsert time can't drift.
	stmt, err := tx.PrepareContext(ctx, applyReconciledTrackSQL)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()
	now := s.now().UnixNano()
	n := 0
	for _, r := range rows {
		res, err := stmt.ExecContext(ctx, r.raw, now, r.path, r.version)
		if err != nil {
			return 0, err
		}
		if affected, _ := res.RowsAffected(); affected > 0 {
			n++
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err // rollback on failed commit → nothing persisted.
	}
	if n > 0 {
		s.noteLibrary(ctx)
	}
	return n, nil
}

// StampExtractorVersionBatch advances `extractor_version` to the current
// build's constant for the given paths WITHOUT touching `indexed_at`,
// `enriched_at`, or `tags_json` — the store half of the version-stale
// diff-guard (scanner.go `reExtractUnchanged`): a re-extraction whose
// merged result is byte-identical to the stored row must not surface in
// the iOS delta (`indexed_at` is the delta watermark), must not re-queue
// enrichment (`enriched_at`), and must not rewrite the blob. Deliberately
// NOT an `enriched_at` writer, so it stays outside that column's
// sanctioned-writers set. `missing_count = 0` preserves the "seen this
// scan" resilience contract the fast-skip path maintains via
// ResetTrackMissingCount.
//
// Since v32 the stamp ALSO carries the freshly-captured audio_md5, with
// the OPPOSITE update semantics from the upserts, keeping a stored value
// when the fresh one is empty:
//
//	audio_md5 = COALESCE(NULLIF(?, ''), audio_md5)
//
// (an indented block, because gofmt rewrites two single quotes in doc
// text as a closing double quote, which this line read as for a while). The
// asymmetry is load-bearing and reversing it fails silently — this leg
// runs only when the row was PROVED byte-identical, so a fresh empty
// (non-FLAC, the all-zero sentinel, or a truncated capture) must not
// erase a known-good hash; the upserts run because the bytes CHANGED,
// so there a stale hash must always be replaced, empty included.
//
// Takes []*Track (not paths) so this same-package writer can read the
// unexported Track.audioMD5 directly — the field must never be exported
// or gain a json tag (types.go docblock).
//
// A file its extractor REFUSED (Track.extractRefused: read whole, not its
// format) is stamped here too, with the refusal recorded (extract_refused,
// v50), which is what lets the skip gate stop re-reading it (backlog
// B145). Its row is the one it had: the refusal's own Track is the path's
// guess, never written, and its lyrics row is left as it is, since a
// refusal never reaches the lyrics (writeLyricsRowTx would read that as a
// file that holds none and delete a row an older extractor wrote). Every
// other row is stamped as not refused, so a file that reads again clears
// the mark.
//
// Every row read whole also records its sample kind, with the stat it was
// read at (writeSampleFormatTx, v59): it lives in its own column, which the
// byte-identical tags_json cannot carry, and indexed_at advances only when a
// client would see the kind change, like the lyrics tag's bump. The two
// bumps are the only indexed_at writes the stamp leg makes, each through
// bumpIndexedAtByPathSQL.
//
// A row marked yearRecordOnly differs from its stored row in the year pass's
// record alone (markStampIfUnchanged), and its tags_json is written first,
// with that record, and nothing else: no indexed_at advance, no enriched_at
// reset, since nothing a client reads changed (backlog B756 round 3). It is
// written only while the row is still the one its re-read was merged with
// (t.rowVersion), as a write-back is (B187); a row another writer changed
// since is left as it is, unstamped, and the next scan reads it again.
// MarkEnriched carries the record forward, so the enricher's write-back of a
// read made before this one does not put the old record back.
//
// Holds `s.mu` per the writer contract on Store; one transaction with a
// prepared statement (the applyReconciledTracks template).
func (s *Store) StampExtractorVersionBatch(ctx context.Context, ts []*Track) error {
	if len(ts) == 0 {
		return nil
	}
	// The record-only rows' tags_json, marshalled before the lock.
	recordRaw := make(map[*Track][]byte)
	for _, t := range ts {
		if !t.yearRecordOnly {
			continue
		}
		raw, err := marshalForStorage(t)
		if err != nil {
			return err
		}
		recordRaw[t] = raw
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	// folder_art_key is the fresh extraction's, unconditionally: a cover
	// changed beside a track whose art did not (its embedded picture wins,
	// or the new cover is the old one's bytes) lands here, and a stamp that
	// kept the old key would send the skip gate back to it on every scan.
	// correction_key likewise (v61): a correction file that changed and is
	// still not the stream's lands here, and its new stat must be recorded.
	stmt, err := tx.PrepareContext(ctx, `
		UPDATE tracks
		SET extractor_version = ?,
		    missing_count = 0,
		    audio_md5 = COALESCE(NULLIF(?, ''), audio_md5),
		    folder_art_key = ?,
		    correction_key = ?,
		    extract_refused = ?
		WHERE path = ?
	`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	var recordStmt *sql.Stmt
	if len(recordRaw) > 0 {
		recordStmt, err = tx.PrepareContext(ctx, `UPDATE tracks SET tags_json = ? WHERE path = ? AND indexed_at = ?`)
		if err != nil {
			return err
		}
		defer recordStmt.Close()
	}
	now := s.now().UnixNano()
	var lyricsBumped bool
	for _, t := range ts {
		if raw, ok := recordRaw[t]; ok {
			res, err := recordStmt.ExecContext(ctx, raw, t.Path, t.rowVersion)
			if err != nil {
				return err
			}
			if n, raErr := res.RowsAffected(); raErr != nil || n == 0 {
				// The row is not the one the re-read was merged with (or
				// the driver cannot say): leave it unstamped for the next
				// scan to read again.
				continue
			}
		}
		if _, err := stmt.ExecContext(ctx, ExtractorVersion, t.audioMD5, t.folderArtKey,
			t.correctionKey, boolToInt(t.extractRefused), t.Path); err != nil {
			return err
		}
		if t.extractRefused {
			// A refusal says nothing about the lyrics, nor about the sample
			// kind: both stay as they were.
			continue
		}
		// The stamp leg carries the lyrics row too (the v7 backfill lands
		// here for every byte-identical tag row); indexed_at bumps ONLY
		// when the lyrics tag changed, so an unchanged library stays out of
		// the iOS delta.
		bumped, err := writeLyricsRowTx(ctx, tx, t, now)
		if err != nil {
			return err
		}
		// And the sample kind this read found (v59, backlog B513), which
		// tags_json, and so the diff that sent the row here, does not hold:
		// a row from before the column gains it, a kind an older extractor
		// got wrong is replaced, and indexed_at bumps only when a client
		// would see the change. It is certified at the stat this read was
		// made at (t's, the walk's) and written only while the row still
		// has it: another scan may have rewritten the row since.
		kindBumped, err := writeSampleFormatTx(ctx, tx, t.Path, sampleFormatColumn(t), t.Size, t.ModTime.UnixNano(), now)
		if err != nil {
			return err
		}
		lyricsBumped = lyricsBumped || bumped || kindBumped
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if lyricsBumped {
		s.noteLibrary(ctx)
	}
	return nil
}

// stampFolderArtKeys records each track's folder-art key and clears its
// missing count. It leaves tags, lyrics, indexed_at and enriched_at alone,
// so a cover whose bytes did not change does not republish the row or drop
// a lyrics document the expansion does not carry.
func (s *Store) stampFolderArtKeys(ctx context.Context, tracks []*Track) error {
	if len(tracks) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.PrepareContext(ctx, `UPDATE tracks SET folder_art_key = ?, missing_count = 0 WHERE path = ?`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, t := range tracks {
		if t == nil || t.Path == "" {
			continue
		}
		if _, err := stmt.ExecContext(ctx, t.folderArtKey, t.Path); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ----- tracks -----

// dbTx is the statement surface of a transaction. *sql.Tx implements it.
// The track upserts pass an immediateTx so the write lock is reserved
// before the stamp read.
type dbTx interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
	PrepareContext(context.Context, string) (*sql.Stmt, error)
}

// immediateTx holds one pooled connection from BEGIN IMMEDIATE through
// the caller's Commit. database/sql BeginTx starts a deferred transaction,
// and the driver ignores TxOptions.Isolation, so a DSN `_txlock` is the
// only other way to begin immediate — and that mode would cover every
// non-readonly Begin in the store. These upserts are the transactions
// whose first statement is a read, so they begin the statement themselves.
type immediateTx struct {
	ctx   context.Context
	conn  *sql.Conn
	done  bool
	onEnd func(stmt string) error
	// discard is set when COMMIT and the follow-up ROLLBACK both failed.
	// Rollback drops the connection after the caller has closed statements.
	// Dropping it sooner panics: sqlite3_finalize on a connection already
	// closed.
	discard bool
	// keepConn keeps conn pinned on Rollback (unless discarded) so a caller
	// managing session PRAGMAs can restore them before releasing conn.
	keepConn  bool
	discarded bool
}

func (s *Store) beginImmediate(ctx context.Context) (*immediateTx, error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	return beginImmediateOn(ctx, conn, s.immediateOnEnd, nil)
}

func beginImmediateOn(ctx context.Context, conn *sql.Conn, onEnd func(string) error, afterBegin func() error) (*immediateTx, error) {
	tx, _, err := beginImmediateWithOpts(ctx, conn, onEnd, afterBegin, false)
	return tx, err
}

func beginImmediatePinned(ctx context.Context, conn *sql.Conn, onEnd func(string) error, afterBegin func() error) (*immediateTx, bool, error) {
	return beginImmediateWithOpts(ctx, conn, onEnd, afterBegin, true)
}

func beginImmediateWithOpts(ctx context.Context, conn *sql.Conn, onEnd func(string) error, afterBegin func() error, keepConn bool) (*immediateTx, bool, error) {
	tx := &immediateTx{ctx: ctx, conn: conn, onEnd: onEnd, keepConn: keepConn}
	_, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE")
	if err == nil && afterBegin != nil {
		err = afterBegin()
	}
	if err != nil {
		_ = tx.Rollback()
		return nil, tx.discarded, err
	}
	return tx, false, nil
}

func (t *immediateTx) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return t.conn.ExecContext(ctx, query, args...)
}

func (t *immediateTx) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return t.conn.QueryRowContext(ctx, query, args...)
}

func (t *immediateTx) PrepareContext(ctx context.Context, query string) (*sql.Stmt, error) {
	return t.conn.PrepareContext(ctx, query)
}

func (t *immediateTx) Commit() error {
	if t.done || t.conn == nil {
		return sql.ErrTxDone
	}
	if err := t.execEnd(t.ctx, "COMMIT"); err != nil {
		// The transaction is still open. Roll it back. A rollback that
		// also fails leaves BEGIN IMMEDIATE on the connection. Rollback
		// discards it, after the caller closes prepared statements:
		// discarding here would close the driver under a live statement,
		// and sqlite3_finalize panics. A rollback that lands leaves the
		// connection checked out for that same close.
		if rerr := t.execEnd(context.Background(), "ROLLBACK"); rerr != nil {
			t.discard = true
		}
		t.done = true
		return err
	}
	t.done = true
	return nil
}

// Rollback ends the transaction and returns the connection to the pool.
// A Commit that already landed only closes the connection: the statements
// prepared on it are closed by the caller first. A ROLLBACK that fails
// discards the connection. Close would return it while the transaction
// is still open, and the next checkout would run inside that BEGIN
// IMMEDIATE.
func (t *immediateTx) Rollback() error {
	if t.conn == nil {
		return nil
	}
	if !t.done {
		err := t.execEnd(context.Background(), "ROLLBACK")
		t.done = true
		if err != nil {
			t.discardConn()
			return err
		}
	}
	if t.discard {
		t.discardConn()
		return nil
	}
	if t.keepConn {
		t.conn = nil
		return nil
	}
	cerr := t.conn.Close()
	t.conn = nil
	return cerr
}

// discardConn marks the pooled connection bad so database/sql closes it
// instead of returning it. This driver's IsValid stays true for a
// connection left inside BEGIN IMMEDIATE, so a failed rollback is not
// enough on its own. Conn.Raw returns the error to the pool, and
// driver.ErrBadConn is what makes the pool drop the connection.
func (t *immediateTx) discardConn() {
	if t.conn == nil {
		return
	}
	_ = t.conn.Raw(func(any) error { return driver.ErrBadConn })
	t.conn = nil
	t.discarded = true
}

// execEnd runs COMMIT or ROLLBACK. A test hook that returns an error
// skips the statement, so the BEGIN IMMEDIATE stays open.
func (t *immediateTx) execEnd(ctx context.Context, stmt string) error {
	if t.onEnd != nil {
		if err := t.onEnd(stmt); err != nil {
			return err
		}
	}
	_, err := t.conn.ExecContext(ctx, stmt)
	return err
}

// prepareTrackUpsert prepares the one INSERT both track upserts run.
// first_indexed_at is written only on insert; the conflict arm leaves it.
//
// The two binds after the row's values are its condition: whether the path
// must still have a row, 0 or 1, and the path again. With 1 a path that has
// none is not inserted, and the statement changes no row
// (upsertTrackBatch's hadRow). Asked here, inside the write, no deletion can
// come between the question and the answer.
func prepareTrackUpsert(ctx context.Context, tx dbTx) (*sql.Stmt, error) {
	return tx.PrepareContext(ctx, `
		INSERT INTO tracks(path, size, mtime_ns, tags_json, indexed_at,
		                   sample_rate, bits_per_sample, is_dsd, codec,
		                   extractor_version, audio_md5, compression,
		                   folder_art_key, extract_refused, first_indexed_at,
		                   sample_format, sample_format_size, sample_format_mtime_ns,
		                   correction_key)
		SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?
		 WHERE ? = 0 OR EXISTS (SELECT 1 FROM tracks WHERE path = ?)
		ON CONFLICT(path) DO UPDATE SET
			size          = excluded.size,
			mtime_ns      = excluded.mtime_ns,
			tags_json     = excluded.tags_json,
			-- The bound indexed_at is the stamp readNextDeltaStamp computed
			-- before this statement. One value for every row of the
			-- transaction, already past the watermark, so the conflict
			-- arm stores it as it stands.
			indexed_at    = excluded.indexed_at,
			enriched_at   = 0,
			-- missing_count reset is UNCONDITIONAL on confirm: the row
			-- being upserted is by definition "seen this scan", which
			-- is exactly the signal the counter measures. A pure
			-- mtime-equal path that skipped the reset would leak
			-- counter increments across scans and cause spurious
			-- deletes on long-stable libraries. See migration v5 doc.
			missing_count = 0,
			-- A re-scan whose artworkMBID CHANGED can't keep the old premium
			-- cover version (it belonged to the previous MBID) — clear it so the
			-- manifest falls back to the new MBID and the refetch re-establishes
			-- a version. An UNCHANGED MBID keeps it so a tag-only re-tag doesn't
			-- needlessly re-fetch. SET RHS reads the pre-update row (tracks.* is
			-- the OLD value); IS is NULL-safe.
			artwork_version = CASE
				WHEN json_extract(excluded.tags_json, '$.artworkMBID')
				     IS json_extract(tracks.tags_json, '$.artworkMBID')
				THEN tracks.artwork_version ELSE NULL
			END,
			-- v25 format-fact columns: stamped on every upsert so the
			-- coverage rollups' eligibility SQL never needs json_extract
			-- on the browse hot path. tags_json stays the read-truth for
			-- Go readers (see the v25 migration docblock).
			sample_rate     = excluded.sample_rate,
			bits_per_sample = excluded.bits_per_sample,
			is_dsd          = excluded.is_dsd,
			codec           = excluded.codec,
			-- v43 compression accelerator — same discipline as the four above.
			compression     = excluded.compression,
			-- extractor_version stamped on every upsert (constant per build).
			-- The excluded.extractor_version assignment is MANDATORY: without
			-- it a re-extracted (conflict) row keeps its stale stamp and would
			-- re-extract on every subsequent scan.
			-- The v31 dupe stamps (dupe_group_id / dupe_tier /
			-- dupe_suppressed) are deliberately NOT touched here: a
			-- changed file keeps its stamps until the next stamping pass
			-- re-evaluates, and a fresh INSERT defaults to served. That
			-- rests on every writer of these rows running a stamping pass
			-- in its own tail — true of Scan, and true of ScanSubtree only
			-- since the tail was added there; a future upsert caller
			-- without one leaves a retagged row suppressed with no served
			-- twin, which is NOT fail-open.
			extractor_version = excluded.extractor_version,
			-- audio_md5 is UNCONDITIONAL (excluded, empty included): this
			-- row runs because size or mtime CHANGED, so a stale hash
			-- would assert old audio for new bytes. The opposite
			-- semantics — keep-if-fresh-empty — belong to the
			-- version-stale stamp leg (StampExtractorVersionBatch), which
			-- only runs when the row was proved byte-identical.
			audio_md5 = excluded.audio_md5,
			-- v49: the folder art this extraction was given, by identity
			-- (Track.folderArtKey), which the skip gate compares.
			folder_art_key = excluded.folder_art_key,
			-- v50: whether this extraction refused the file
			-- (Track.extractRefused), unconditional like the version it
			-- rides with: a file that reads now clears it.
			extract_refused = excluded.extract_refused,
			-- v59: the sample kind this extraction read (Track.SampleFormat
			-- through sampleFormatColumn, '' for none), unconditional like
			-- the format facts: this row runs because the file changed, so
			-- a kept kind could describe the old bytes. With it, the stat it
			-- was read at, which is the row's own (size and mtime_ns, bound
			-- again): a kind is never written apart from it.
			sample_format = excluded.sample_format,
			sample_format_size = excluded.sample_format_size,
			sample_format_mtime_ns = excluded.sample_format_mtime_ns,
			-- v61: what this extraction saw of a hybrid WavPack file's
			-- correction file (Track.correctionKey), which the skip gate
			-- compares, unconditional like folder_art_key.
			correction_key = excluded.correction_key
			-- v53 first_indexed_at is insert-only. The conflict arm leaves it.
	`)
}

// UpsertTrack writes or replaces the row for t.Path. The tags are encoded
// as JSON so the schema can evolve without column migrations during v0.
//
// Holds `s.mu` per the writer contract on Store.
//
// indexed_at is the stamp readNextDeltaStamp computed in this transaction
// before the write: the later of the clock and one past each watermark
// arm. The transaction is BEGIN IMMEDIATE, so the write lock is reserved
// before that read: a deferred transaction that reads and then writes
// fails SQLITE_BUSY_SNAPSHOT when another connection commits in between,
// and busy_timeout does not retry that code. Binding that integer (the
// fifth placeholder) keeps a same-nanosecond rewrite strictly past
// a cursor the client already holds, including a tombstone or a coverage
// start above this row. The conflict arm stores it with
// indexed_at = excluded.indexed_at. first_indexed_at stays the scan clock.
//
// On success t records the version of the row it wrote (Track.rowVersion),
// as a read would: this is the single-row writer whose Track a caller keeps,
// and one that stamps it next (MarkEnriched) needs that version. The batch
// writer records none; its Tracks are the scanner's, dropped once written.
func (s *Store) UpsertTrack(ctx context.Context, t *Track) error {
	raw, err := marshalForStorage(t)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rate, bits, isDSD, codec, compression := formatColumnBinds(t)
	tx, err := s.beginImmediate(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	now := s.now().UnixNano()
	stamp, err := readNextDeltaStamp(ctx, tx, now)
	if err != nil {
		return err
	}
	if s.afterDeltaStampRead != nil {
		s.afterDeltaStampRead()
	}
	stmt, err := prepareTrackUpsert(ctx, tx)
	if err != nil {
		return err
	}
	defer stmt.Close()
	_, err = stmt.ExecContext(ctx, t.Path, t.Size, t.ModTime.UnixNano(), raw, stamp,
		rate, bits, isDSD, codec, ExtractorVersion, t.audioMD5, compression, t.folderArtKey,
		boolToInt(t.extractRefused), firstIndexedInsertNS(t.carryFirstIndexedNS, now),
		sampleFormatColumn(t), t.Size, t.ModTime.UnixNano(), t.correctionKey,
		0, t.Path)
	if err != nil {
		return err
	}
	// Tombstone clear (deletion_journal.go): a re-added path must stop
	// reading as deleted. Guarded on a SERVED row existing — a
	// content-changed-but-still-suppressed upsert keeps its tombstone
	// (the row is still absent from the served set). Runs AFTER the
	// row write so a fresh INSERT satisfies the EXISTS.
	if _, err := writeLyricsRowTx(ctx, tx, t, now); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, clearTombstoneIfServedSQL, t.Path); err != nil {
		return err
	}
	// The version the row has once this commits (the lyrics write above can
	// advance it again), so a caller that upserts a row and then stamps it
	// with MarkEnriched checks the stamp against the row it wrote.
	var version int64
	if err := tx.QueryRowContext(ctx, `SELECT indexed_at FROM tracks WHERE path = ?`, t.Path).Scan(&version); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	t.rowVersion, t.hasRowVersion = version, true
	s.noteLibrary(ctx)
	return nil
}

// UpsertTrackBatch writes (or replaces) many tracks inside a single
// transaction, whether or not their paths have rows: upsertTrackBatch with
// no condition. The scanner's writer asks for one.
func (s *Store) UpsertTrackBatch(ctx context.Context, ts []*Track) error {
	_, err := s.upsertTrackBatch(ctx, ts, nil)
	return err
}

// upsertTrackBatch writes (or replaces) many tracks inside a single
// transaction with one prepared statement reused across rows. The
// scanner's writer goroutine calls this with up-to-`scanBatchSize`
// rows per flush — collapsing the N×fsync of per-row autocommit (50k
// transactions on a 50k-track library) into ~N/500 transactions.
//
// hadRow answers whether a path had a row when the caller took what it
// writes. Such a path is written only while it still has one, so a track
// deleted since (the console's trash) is not put back by what was read of
// its file before (backlog B1801). A nil hadRow asks that of no path. It
// is called before the lock is taken.
//
// It returns the tracks it wrote, once they are committed. One whose row
// was gone is left out, and its lyrics are not written; a batch of nothing
// else commits nothing and announces no change of the library.
//
// Empty input is a no-op. On any per-row error the transaction rolls
// back via the deferred Rollback (Commit-after-Rollback is harmless),
// so partial-batch writes never leak. The returned error is the first
// failure; callers should log and continue (the scanner's writer does).
//
// Holds `s.mu` for the duration of the transaction so concurrent
// `MarkEnriched` / `WipeAllTracks` / `DeleteTracksByPrefix` don't
// interleave their multi-statement sections with our writes — matches
// the existing convention from those callers.
func (s *Store) upsertTrackBatch(ctx context.Context, ts []*Track, hadRow func(path string) bool) ([]*Track, error) {
	if len(ts) == 0 {
		return nil, nil
	}
	// Pre-marshal every row OUTSIDE the lock so the critical section
	// only covers the actual SQLite writes. JSON marshalling 500 rows
	// can dwarf the BEGIN/COMMIT cost; keeping it out of the locked
	// region lets concurrent enrichment / wipe paths progress (Gemini
	// on PR #71). marshalForStorage failures abort the whole batch
	// before any SQL touches the DB.
	type row struct {
		path        string
		size        int64
		mtime       int64
		tagsRaw     []byte
		rate        any
		bits        any
		isDSD       any
		codec       any
		compression any
		audioMD5    string
		artKey      string
		refused     int
		firstNS     int64
		sampleFmt   string
		corrKey     string
		needsRow    int
	}
	rows := make([]row, len(ts))
	for i, t := range ts {
		raw, err := marshalForStorage(t)
		if err != nil {
			return nil, err
		}
		rate, bits, isDSD, codec, compression := formatColumnBinds(t)
		rows[i] = row{
			path:        t.Path,
			size:        t.Size,
			mtime:       t.ModTime.UnixNano(),
			tagsRaw:     raw,
			rate:        rate,
			bits:        bits,
			isDSD:       isDSD,
			codec:       codec,
			compression: compression,
			audioMD5:    t.audioMD5,
			artKey:      t.folderArtKey,
			refused:     boolToInt(t.extractRefused),
			firstNS:     t.carryFirstIndexedNS,
			sampleFmt:   sampleFormatColumn(t),
			corrKey:     t.correctionKey,
			needsRow:    boolToInt(hadRow != nil && hadRow(t.Path)),
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	beginAt := time.Now()
	tx, err := s.beginImmediate(ctx)
	if err != nil {
		return nil, err
	}
	observeLockWait("upsert_batch", beginAt)
	defer func() { _ = tx.Rollback() }()
	// One stamp for the transaction, read before any row is written.
	// Re-evaluating nextDeltaStampSQL per row would see the rows this
	// transaction already wrote and stamp each one higher, in statement
	// order. A shared stamp needs no order among the rows: indexed_at >
	// since takes every row of the commit or none of them, and a reader
	// sees the commit atomically. first_indexed_at stays `now`, the scan
	// clock, not this stamp.
	stmt, err := prepareTrackUpsert(ctx, tx)
	if err != nil {
		return nil, err
	}
	defer stmt.Close()
	now := s.now().UnixNano()
	stamp, err := readNextDeltaStamp(ctx, tx, now)
	if err != nil {
		return nil, err
	}
	if s.afterDeltaStampRead != nil {
		s.afterDeltaStampRead()
	}
	written := make([]*Track, 0, len(ts))
	for i, r := range rows {
		res, err := stmt.ExecContext(ctx, r.path, r.size, r.mtime, r.tagsRaw, stamp,
			r.rate, r.bits, r.isDSD, r.codec, ExtractorVersion, r.audioMD5, r.compression, r.artKey,
			r.refused, firstIndexedInsertNS(r.firstNS, now), r.sampleFmt, r.size, r.mtime, r.corrKey,
			r.needsRow, r.path)
		if err != nil {
			return nil, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return nil, err
		}
		if n > 0 {
			written = append(written, ts[i])
		}
	}
	if len(written) == 0 {
		return nil, nil
	}
	for _, t := range written {
		if _, err := writeLyricsRowTx(ctx, tx, t, now); err != nil {
			return nil, err
		}
	}
	// Tombstone clear (deletion_journal.go): one served-tombstone sweep
	// at the end of the transaction — a re-added path must stop reading
	// as deleted. The batch form replaces a per-row point delete
	// (O(1) statements instead of O(batch), Gemini on PR #727); the
	// shared `clearTombstoneServedGuardSQL` keeps its
	// `dupe_suppressed = 0` guard in lockstep with the single-row path,
	// so a content-changed-but-still-suppressed row's tombstone stays.
	if _, err := tx.ExecContext(ctx, clearAllServedTombstonesSQL); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	s.noteLibrary(ctx)
	return written, nil
}

// DeleteTrack removes a track by path. Missing rows are not an error.
//
// Holds `s.mu` per the writer contract on Store. Called from the
// scanner's deletion-pass at end of scan; could otherwise race
// concurrent enricher MarkEnriched and surface as
// `database is locked` after the SQLite busy_timeout.
//
// Sidecar-cleanup contract (PR feat/upscale-phase1): the table
// `track_variants` cascades on the parent track delete, but SQLite
// CASCADE only removes the row — it does NOT remove the on-disk
// `.flac` sidecar file. Without intervention a `--gc` would later
// have no DB record to find the orphan by, so 100MB+ files would
// leak per deleted source. Sequence here is:
//  1. SELECT every sidecar_path for the track.
//  2. os.Remove each one (log-and-continue on error — a missing or
//     already-deleted sidecar shouldn't block the DB delete).
//  3. DELETE FROM tracks (cascade fires after files are gone).
//
// `bridge upscale --gc` is the recovery path for sidecars that
// escape this — interrupted DeleteTrack, manual SQL tampering,
// restored-from-backup mismatch.
func (s *Store) DeleteTrack(ctx context.Context, path string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Step 1: enumerate sidecars BEFORE the DB delete. Shared
	// helper keeps the per-policy details (rows.Err handling,
	// log-and-continue per-row) aligned with the bulk-delete
	// paths.
	rows, err := s.db.QueryContext(ctx, `SELECT sidecar_path FROM track_variants WHERE source_path = ?`, path)
	var sidecars []string
	if err == nil {
		for rows.Next() {
			var sp string
			if scanErr := rows.Scan(&sp); scanErr != nil {
				logger.Warn("delete-track: scan sidecar_path", "track", path, "err", scanErr)
				continue
			}
			sidecars = append(sidecars, sp)
		}
		if iterErr := rows.Err(); iterErr != nil {
			logger.Warn("delete-track: iter sidecars", "track", path, "err", iterErr)
		}
		rows.Close()
	} else {
		// Couldn't enumerate sidecars — log and proceed with
		// the parent delete anyway. The orphan file becomes
		// `--gc`'s problem on the next pass, NOT a reason to
		// leave a stale row in the manifest.
		logger.Warn("delete-track: list sidecars", "track", path, "err", err)
	}
	// Also enumerate this track's waveform sidecar (track_analysis).
	sidecars = append(sidecars, s.listWaveformSidecars(ctx, "source_path = ?", path)...)
	// Journal before the delete (deletion_journal.go). Non-transactional
	// like the rest of this method; a journal-then-failed-delete leaves a
	// tombstone for a live row, which the next upsert's tombstone-clear
	// heals — and the delta emission's NOT EXISTS served-row guard keeps
	// it off the wire meanwhile.
	if _, err := s.db.ExecContext(ctx, journalSinglePathSQL, s.now().UnixNano(), path); err != nil {
		logger.Warn("delete-track: journal tombstone", "track", path, "err", err)
	}
	// Step 2: parent delete. CASCADE clears `track_variants`
	// rows; sidecar files we just enumerated will be unlinked
	// next.
	res, err := s.db.ExecContext(ctx, `DELETE FROM tracks WHERE path = ?`, path)
	s.noteUnmarked(res, err)
	if err != nil {
		return err
	}
	// Step 3: best-effort filesystem cleanup, shared with the
	// bulk-delete paths.
	removeSidecarFiles(sidecars)
	s.noteLibrary(ctx)
	return nil
}

// decideDeletionJournalMode applies the mass-op guard (deletion_journal.go):
// a call reaping >10k paths or >25% of the library is a reorganization, not a
// deletion list — reset journal coverage (delta clients answer
// deltaIncomplete and full-sync) instead of writing a five-digit tombstone
// set. Returns whether each chunk should be journalled, having ALREADY reset
// coverage when it decides not to, so the two halves of that decision cannot
// be separated by a caller.
//
// Runs on the caller's tx, inside the batch's single transaction: the count
// it reads and the coverage reset it may write must both be part of the same
// commit as the DELETEs they describe. Extracted from DeleteTracksBatch, whose
// cognitive complexity this was most of (SonarCloud go:S3776, 16 against a
// ceiling of 15 — a finding that predates #949 and surfaced on it only because
// the file changed).
func (s *Store) decideDeletionJournalMode(ctx context.Context, tx *sql.Tx, n int) (bool, error) {
	perChunk := true
	if n > deletionJournalMassOpAbsolute {
		perChunk = false
	} else {
		var total int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM tracks`).Scan(&total); err != nil {
			return false, fmt.Errorf("count tracks: %w", err)
		}
		if total > 0 && n*deletionJournalMassOpLibraryDivisor > total {
			perChunk = false
		}
	}
	if !perChunk {
		if err := resetDeletionJournalCoverageTx(ctx, tx, s.now().UnixNano()); err != nil {
			return false, fmt.Errorf("reset journal coverage: %w", err)
		}
	}
	return perChunk, nil
}

// DeleteTracksBatch removes many tracks in a SINGLE transaction +
// single lock acquisition. Designed for the reconcile sweeps that may
// reap thousands of rows after a configuration change (e.g. a UPnP
// upstream's library reorganisation) — calling DeleteTrack N times
// would acquire s.mu, BEGIN, write, COMMIT, fsync N times and starve
// concurrent readers/writers for the duration.
//
// The whole batch commits ONCE: a concurrent WAL reader never observes a
// partially-wiped library mid-reap, and the reap costs one fsync instead
// of one per chunk. Chunking below bounds only the SQL parameter list —
// it is orthogonal to the transaction boundary, so every chunk's DELETE
// runs inside the one hoisted tx.
//
// Sidecar-file unlinking is preserved: variant + waveform sidecars for
// every doomed track are enumerated (on the tx's connection, before the
// DELETE drops them under FK CASCADE) and accumulated across chunks, then
// unlinked once after commit — still UNDER s.mu, per the writer-contract
// invariant (the SELECT-sidecars -> DELETE-rows -> os.Remove sequence is
// deliberately atomic; matches DeleteTracksByPrefix / WipeAllTracks).
// Empty input is a no-op. Variant enumeration is STRICT (a QueryContext
// failure or truncated iterator aborts + rolls the batch back, so the
// DELETE can never orphan sidecar files); per-row scan errors and
// waveform enumeration stay best-effort.
func (s *Store) DeleteTracksBatch(ctx context.Context, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	// One transaction wraps the ENTIRE batch (the atomicity contract
	// above). All reads AND writes go through tx so the batch stays on
	// tx's single pinned connection — enumerating sidecars on the bare
	// s.db pool handle while the tx holds a write would check out a
	// SECOND connection inside the s.mu critical section (pool-starvation
	// / lock-ordering anti-pattern).
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("manifest: DeleteTracksBatch begin tx: %w", err)
	}
	defer tx.Rollback() // no-op after Commit; structural rollback guarantee.

	journalPerChunk, err := s.decideDeletionJournalMode(ctx, tx, len(paths))
	if err != nil {
		return fmt.Errorf("manifest: DeleteTracksBatch %w", err)
	}

	// Chunk to keep the SQL parameter list (and the `IN (?, ?, ...)`
	// expression) well under SQLite's defaults (999 params on most
	// builds, modernc.org/sqlite raises this but staying conservative
	// keeps the function portable + readable). 200 matches the existing
	// UpsertTrackBatch's batch shape.
	var allSidecars []string
	const chunkSize = 200
	for start := 0; start < len(paths); start += chunkSize {
		end := start + chunkSize
		if end > len(paths) {
			end = len(paths)
		}
		chunk := paths[start:end]

		// Enumerate variant sidecars for THIS chunk before the DELETE so
		// the FK CASCADE doesn't yank rows out from under us.
		// buildPathInQuery emits placeholders only — no caller string
		// reaches the query body, so the dynamic '?,?,?' list is
		// injection-safe by construction. A *sql.Tx pins one connection,
		// so the variant Rows MUST be closed (explicitly — no defer inside
		// the loop) before the waveform read and the DELETE run on tx.
		//
		// STRICT enumeration (Iterator-error refusal — mirrors
		// DeleteTracksByPrefix's listSidecarsByPathPrefix, CodeRabbit
		// Major + Gemini High on PR #210): a QueryContext failure or a
		// truncated iterator would let the DELETE below orphan sidecar
		// files on disk, so abort and roll the whole batch back via the
		// deferred tx.Rollback (the cascade hasn't run). Per-row scan
		// errors stay best-effort (log + continue).
		selectSQL, selArgs := buildPathInQuery("SELECT sidecar_path FROM track_variants WHERE source_path", chunk)
		rows, err := tx.QueryContext(ctx, selectSQL, selArgs...)
		if err != nil {
			return fmt.Errorf("manifest: DeleteTracksBatch list sidecars: %w", err)
		}
		for rows.Next() {
			var sp string
			if scanErr := rows.Scan(&sp); scanErr != nil {
				logger.Warn("delete-tracks-batch: scan sidecar", "err", scanErr)
				continue
			}
			allSidecars = append(allSidecars, sp)
		}
		if iterErr := rows.Err(); iterErr != nil {
			rows.Close()
			return fmt.Errorf("manifest: DeleteTracksBatch iter sidecars: %w", iterErr)
		}
		rows.Close()
		// Waveform sidecars for the same chunk (track_analysis), on tx.
		wfIn, wfArgs := buildPathInQuery("source_path", chunk)
		allSidecars = append(allSidecars, s.listWaveformSidecarsTx(ctx, tx, wfIn, wfArgs...)...)

		// Journal the chunk BEFORE its DELETE — same `path IN (…)`
		// predicate via the same buildPathInQuery construction, same
		// transaction (deletion_journal.go). Skipped when the mass-op
		// guard above chose a coverage reset instead.
		if journalPerChunk {
			jSQL, jArgs := buildPathInQuery(journalInsertPrefixSQL+"path", chunk)
			jSQL += journalInsertSuffixSQL
			if _, err := tx.ExecContext(ctx, jSQL, append([]any{s.now().UnixNano()}, jArgs...)...); err != nil {
				return fmt.Errorf("manifest: DeleteTracksBatch journal: %w", err)
			}
		}

		// One DELETE for the whole chunk. FK CASCADE handles
		// upnp_track_routing + track_variants + track_analysis in one
		// shot.
		deleteSQL, delArgs := buildPathInQuery("DELETE FROM tracks WHERE path", chunk)
		if _, err := tx.ExecContext(ctx, deleteSQL, delArgs...); err != nil {
			return fmt.Errorf("manifest: DeleteTracksBatch exec: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("manifest: DeleteTracksBatch commit: %w", err)
	}
	s.noteLibrary(ctx)

	// Sidecar files unlinked once, after the single commit — still UNDER
	// s.mu (matches DeleteTracksByPrefix / WipeAllTracks). The
	// SELECT-sidecars -> DELETE-rows -> os.Remove-files sequence is
	// deliberately atomic per the writer-contract invariant: releasing the
	// lock before the unlink would let a concurrent UpsertVariant resurrect
	// a row pointing at a content-hashed sidecar we're about to remove.
	removeSidecarFiles(allSidecars)
	return nil
}

// buildPathInQuery returns a complete SQL string of the form
// `<prefix> IN (?,?,...)` plus the matching []any args, suitable for
// passing straight to QueryContext / ExecContext. `prefix` is a
// caller-side compile-time literal (e.g. "DELETE FROM tracks WHERE
// path"); the dynamic suffix is ONLY placeholders + a deterministic
// length derived from len(paths). No caller-supplied string ever
// reaches the SQL body — both inputs are either a literal or a count.
// Injection-safe by construction.
func buildPathInQuery(prefix string, paths []string) (string, []any) {
	if len(paths) == 0 {
		return prefix + " IN ()", nil
	}
	args := make([]any, len(paths))
	var b strings.Builder
	b.Grow(len(prefix) + 5 + 2*len(paths))
	b.WriteString(prefix)
	b.WriteString(" IN (")
	for i, p := range paths {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteByte('?')
		args[i] = p
	}
	b.WriteByte(')')
	return b.String(), args
}

// TrackStat is the narrow projection the scanner's unchanged-file
// skip gate needs: the two scalars it compares against the walked
// `os.FileInfo`, plus the one tag it inspects for local-artwork cache
// recovery. Deliberately NOT a wire type — it never leaves the
// manifest package, and it carries no `json:` tags (see CLAUDE.md →
// "Wire-type discipline": the SQLite row structs must not gain them).
type TrackStat struct {
	Size        int64
	MTimeNS     int64
	ArtworkMBID string
	// The lyrics row's provenance (empty when the track has none): what
	// the skip gate compares a sidecar's live stat against so an edited
	// or newly-added <stem>.lrc re-extracts a file whose audio is unchanged.
	LyricsSource        string
	LyricsSidecarName   string
	LyricsSourceMTimeNS int64
	LyricsSourceSize    int64
	// ExtractorVersion is the `extractor_version` column — the
	// manifest.ExtractorVersion that produced the row's tags. The
	// scan-skip gate re-extracts any row whose stamp is < the current
	// constant. NOT NULL DEFAULT 0, so it scans into a plain int (a
	// pre-stamp row reads 0).
	ExtractorVersion int
	// FolderArtKey is the `folder_art_key` column (v49): the identity of
	// the folder art the row was extracted against, which the skip gate
	// compares with the folder's now (folderArtDrifted).
	FolderArtKey string
	// ExtractRefused is the `extract_refused` column (v50): the extraction
	// the row was written or stamped from, at its size, mtime and
	// extractor version, refused the file (Track.extractRefused). The skip
	// gate asks such a row nothing else while those three hold.
	ExtractRefused bool
	// CorrectionKey is the `correction_key` column (v61): what the row's
	// extraction saw of a hybrid WavPack file's correction file, which the
	// skip gate compares with the folder's now (correctionDrifted). ''
	// for a row that depends on none.
	CorrectionKey string
}

// GetTrackStat is the skip-gate twin of GetTrack: same exact-key
// PRIMARY KEY lookup and the same (nil, nil) miss contract, but it
// projects three scalars instead of hauling the whole `tags_json`
// BLOB into Go and unmarshalling a ~40-field Track out of it.
//
// The gate runs once per file per scan (default every 6 h, and on
// every watcher-triggered subtree scan), so at 100k tracks the old
// shape read hundreds of MB of BLOB and ran 100k full JSON parses
// purely to compare a size and an mtime.
//
// **`size` and `mtime_ns` are safe to read as columns here even
// though `Track.ModTime` also lives inside `tags_json`.** Both
// UpsertTrack and UpsertTrackBatch bind them from the same `*Track`
// they marshal (`t.Size`, `t.ModTime.UnixNano()`), so the column and
// the JSON are written atomically from one source. The other two
// `tags_json` writers (MarkEnriched, applyReconciledTracks) write back a
// Track they read, with the size and mtime of that read, and only while
// the row is still that one (Track.rowVersion), so they cannot drift
// either. Until backlog B187 they wrote whatever had happened since, and
// a file retagged in between kept its old size inside tags_json beside
// the new columns, for good. (The artwork-version and booklet-tag
// stampers, which this named among them, write columns, not tags_json.)
// Verified empirically against a live 15,373-row hybrid library
// (filesystem + UPnP-routed): zero disagreement on size, and zero on
// mtime to nanosecond precision.
//
// Comparing `MTimeNS` against `info.ModTime().UnixNano()` is exactly
// the instant-equality `time.Time.Equal` gave us — which matters
// because UPnP-routed rows serialise their mtime with a `+HH:MM`
// offset while scanner rows use `Z`, and both forms must compare
// equal on the same instant.
func (s *Store) GetTrackStat(ctx context.Context, path string) (*TrackStat, error) {
	var st TrackStat
	err := s.db.QueryRowContext(ctx, `
		SELECT t.size, t.mtime_ns, COALESCE(json_extract(t.tags_json, '$.artworkMBID'), ''),
		       t.extractor_version, t.folder_art_key, t.extract_refused != 0,
		       COALESCE(l.source, ''), COALESCE(l.sidecar_name, ''),
		       COALESCE(l.source_mtime_ns, 0), COALESCE(l.source_size, 0),
		       t.correction_key
		FROM tracks t LEFT JOIN track_lyrics l ON l.source_path = t.path
		WHERE t.path = ?`, path).
		Scan(&st.Size, &st.MTimeNS, &st.ArtworkMBID, &st.ExtractorVersion, &st.FolderArtKey, &st.ExtractRefused,
			&st.LyricsSource, &st.LyricsSidecarName, &st.LyricsSourceMTimeNS, &st.LyricsSourceSize,
			&st.CorrectionKey)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &st, nil
}

// GetTrackWithStat is GetTrack and the `size` and `mtime_ns` columns
// GetTrackStat reads, from one statement, so all three describe one version
// of the row: two reads let a scan commit between them and pair the old
// row's tags with the new file's size and time. (nil, 0, 0, nil) when
// absent.
func (s *Store) GetTrackWithStat(ctx context.Context, path string) (*Track, int64, int64, error) {
	var raw []byte
	var version, size, mtimeNS int64
	var firstNS sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT tags_json, indexed_at, first_indexed_at, size, mtime_ns FROM tracks WHERE path = ?`, path).
		Scan(&raw, &version, &firstNS, &size, &mtimeNS)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, 0, nil
	}
	if err != nil {
		return nil, 0, 0, err
	}
	var t Track
	if err := decodeStoredTrack(raw, &t); err != nil {
		return nil, 0, 0, err
	}
	t.rowVersion, t.hasRowVersion = version, true
	spliceFirstIndexedAt(&t, firstNS)
	return &t, size, mtimeNS, nil
}

// GetTrack fetches a single track by EXACT path match. Returns
// (nil, nil) if absent.
//
// Case-sensitive by design: `tracks.path` is the SQL PRIMARY KEY
// and on case-sensitive filesystems (most Linux deployments) two
// files can legitimately coexist whose paths differ only by case.
// `Scanner.runScanWorker`'s unchanged-file fast-path calls this
// with the exact path it just walked; any case-folding here would
// risk returning an arbitrary sibling and silently skipping the
// real file from indexing.
//
// External callers that hand in iOS-shaped paths (lowercase +
// leading slash from `share.normalize(path:)`) should call
// `LookupTrack` instead — that path tolerates the iOS normalisation
// at the cost of a slower index scan, which is fine for the
// once-per-request /v1/upscale eligibility gate but wrong for the
// scanner's hot inner loop. (Qodo on PR #126.)
//
// The Track carries the version of the row it was read from
// (Track.rowVersion): what the reconciliation writer and MarkEnriched
// require the row to still have when they write it back. Its Path is the
// row's, path itself, not tags_json's copy (decodeStoredTrack).
func (s *Store) GetTrack(ctx context.Context, path string) (*Track, error) {
	return trackOfRow(path, s.db.QueryRowContext(ctx,
		`SELECT tags_json, indexed_at, first_indexed_at, sample_format FROM tracks WHERE path = ?`, path))
}

// FinishedTrack is GetTrack for a row that is finished (enriched_at is not 0)
// and still at version, the indexed_at it was listed at. It returns (nil, nil)
// where the row is no longer both, or is gone.
//
// MarkEnriched writes a Track read here only while its row is still finished
// (Track.readFinished): a row whose lookup was asked for again in between keeps
// that lookup.
func (s *Store) FinishedTrack(ctx context.Context, path string, version int64) (*Track, error) {
	t, err := trackOfRow(path, s.db.QueryRowContext(ctx,
		`SELECT tags_json, indexed_at, first_indexed_at, sample_format FROM tracks WHERE path = ? AND indexed_at = ? AND enriched_at != 0`, path, version))
	if t != nil {
		t.readFinished = true
	}
	return t, err
}

// trackOfRow is the Track the row at path holds, for GetTrack and FinishedTrack,
// and (nil, nil) where their query found none.
func trackOfRow(path string, row *sql.Row) (*Track, error) {
	var raw []byte
	var version int64
	var firstNS sql.NullInt64
	var sampleFmt sql.NullString
	err := row.Scan(&raw, &version, &firstNS, &sampleFmt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var t Track
	if err := decodeStoredTrack(raw, &t); err != nil {
		return nil, err
	}
	t.Path = path
	t.rowVersion, t.hasRowVersion = version, true
	spliceFirstIndexedAt(&t, firstNS)
	spliceSampleFormat(&t, sampleFmt)
	return &t, nil
}

// LookupTrack fetches a single track by an iOS-shaped path —
// lowercase + leading slash from `share.normalize(path:)` — and
// resolves it against the manifest's case-preserved canonical
// PRIMARY KEY. Returns (nil, nil) if absent.
//
// Two-stage lookup:
//
//  1. Exact match (back-compat fast path; covers the case where
//     iOS sends a path that already matches the canonical case,
//     e.g. on case-sensitive filesystems where paths weren't
//     normalised to lowercase).
//  2. Case-insensitive fallback via `LOWER(path) = LOWER(?)`. The
//     v3 migration's `idx_tracks_path_lower` functional index
//     makes this O(1).
//
// Use this for any caller that takes a path from iOS — the upscale
// eligibility gate is the canonical example. The two-stage shape
// preserves correctness on case-sensitive filesystems where two
// distinct files may legitimately differ only by case: the exact
// match wins first, and only when no exact match exists does the
// fallback reach. Multiple distinct case-colliding rows can still
// be sources of ambiguity in the fallback (`LIMIT 1` returns one
// arbitrarily) — that's a manifest-data anomaly, not a lookup
// concern, and the SAME-CASE upsert path keeps it impossible
// under normal scanner operation. (Qodo on PR #126: scanner
// hot-loop callers must NOT use this — they need GetTrack's
// exact-match contract for correctness.)
//
// Limitation: SQLite's built-in LOWER is ASCII-only. Libraries
// with accented characters will see iOS's full-Unicode
// `String.lowercased()` produce a different byte sequence than
// SQLite's LOWER, and lookups will still miss. Documented in the
// v3 migration; future fix is a Go-side-precomputed
// `path_lower` column populated from `golang.org/x/text/cases`.
func (s *Store) LookupTrack(ctx context.Context, path string) (*Track, error) {
	if t, err := s.GetTrack(ctx, path); err != nil || t != nil {
		return t, err
	}
	cleaned := normalizePathForLookup(path)
	if cleaned == path {
		// Exact already missed and the cleaned form is identical
		// — no further fallback to attempt that wouldn't repeat
		// the same query.
		return s.lookupTrackByLowerCase(ctx, cleaned)
	}
	// Try the leading-slash-stripped form as a back-compat
	// exact match before falling through to the case-folded
	// scan; some iOS code paths only strip the slash without
	// lowercasing, and that exact form should land cheaply.
	if t, err := s.GetTrack(ctx, cleaned); err != nil || t != nil {
		return t, err
	}
	return s.lookupTrackByLowerCase(ctx, cleaned)
}

func (s *Store) lookupTrackByLowerCase(ctx context.Context, cleaned string) (*Track, error) {
	// Fail closed on ambiguity: fetch LIMIT 2, and if a second row
	// exists, refuse to pick one. On case-sensitive filesystems
	// (most Linux deployments) two distinct files can legitimately
	// coexist whose paths differ only by case — the case-folded
	// fallback would otherwise return whichever row SQLite happens
	// to visit first, silently re-introducing the aliasing problem
	// `GetTrack` was kept exact to avoid. (CodeRabbit on PR #126.)
	//
	// Conservative: nil is a slightly worse answer than "guess at
	// random" for the rare both-rows-distinct case, but the caller
	// already treats nil as "track not found" → the upscale
	// eligibility gate returns ErrUpscaleIneligible. The exact-
	// match fast paths in `LookupTrack` cover the common case where
	// iOS sends a path that already matches one row's case, so
	// this only reaches the fallback when the iOS-shape genuinely
	// can't be distinguished.
	rows, err := s.db.QueryContext(ctx,
		`SELECT tags_json, indexed_at FROM tracks WHERE unicode_lower(path) = unicode_lower(?) LIMIT 2`,
		cleaned,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		// rows.Err() distinguishes a genuine empty result from an
		// iteration error (transient SQLite I/O / malformed index); a
		// missing check silently misreads a real error as "track not
		// found". (DeepSeek review.)
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return nil, nil
	}
	var raw []byte
	var version int64
	if err := rows.Scan(&raw, &version); err != nil {
		return nil, err
	}
	if rows.Next() {
		logger.Warn("LookupTrack: case-folded fallback is ambiguous, refusing to pick a row", "path", cleaned)
		return nil, nil
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var t Track
	if err := decodeStoredTrack(raw, &t); err != nil {
		return nil, err
	}
	t.rowVersion, t.hasRowVersion = version, true
	return &t, nil
}

// boolPtr returns a heap-allocated *bool for the given value. Used by
// the read paths (ListTracks / StreamTracks / ListTracksPage) to fill
// `Track.Enriched`, which is *bool for wire-shape reasons (nil
// distinguishes "pre-v1.1 server, field absent" from explicit false).
//
// Per-row allocation is deliberate (replaces a prior pair of shared
// package-level singletons). The earlier singleton optimisation was
// premature: 50k tracks × 8-byte pointer + 1-byte bool ≈ 450 KB total
// — noise next to the Track struct itself (~200 B + heap strings per
// row) and SQLite query / JSON marshalling that already dominate the
// read path. The singletons created an external-mutation footgun
// because Track is exported: a downstream consumer writing
// `*track.Enriched = ...` would have clobbered every subsequent read
// for the process lifetime.
func boolPtr(b bool) *bool { return &b }

// variantsAggSQL is the correlated subquery suffix appended to every
// `SELECT ... FROM tracks` that wants the variants column. Returns
// a JSON array string per row — `[]` (literal two chars) for tracks
// with no variants, otherwise `[{...}, {...}]`. Single SQL round
// trip per page regardless of variant cardinality (load-bearing
// against N+1 on a 50k-track library).
//
// Constant string concatenation in the caller (not parameter
// binding) is safe here: the subquery has no user input. Track
// path lookups use the existing prepared-statement parameter on
// the outer SELECT.
//
// `appliedGainDB` is NULL for every PCM variant; json_object turns that
// into a JSON null, which decodes to a nil *float64 and is dropped from
// the wire by `omitempty` — so a PCM variant carries NO key, while a DSD
// rendition clamped to 0 dB carries `0` (see Variant.AppliedGainDB).
//
// **NEWEST FIRST, and that is a wire guarantee (PROTOCOL.md).** iOS resolves
// a family by id prefix and takes the FIRST match, and a track can hold two
// rows of one family: a superseded schema version (the DSD v1 → v2 move keeps
// v1 for the phones that downloaded it) or a pre-re-rip target rate. Before
// this ORDER BY the array came out in primary-key order, which listed
// `…-v1-…` ahead of `…-v2-…`, so every shipped app version would have
// streamed and downloaded the superseded file. Newest first is version-
// agnostic: the current schema is always the one written last. The id is
// the tie-break so the order is deterministic.
const variantsAggSQL = `
	(SELECT json_group_array(json_object(
	            'id',            v.variant_id,
	            'format',        v.format,
	            'sampleRate',    v.sample_rate,
	            'bitsPerSample', v.bits_per_sample,
	            'sizeBytes',     v.size_bytes,
	            'appliedGainDB', v.applied_gain_db,
	            'label',         v.variant_id)
	        ORDER BY v.created_at DESC, v.variant_id DESC)
	 FROM track_variants v
	 WHERE v.source_path = tracks.path) AS variants_json`

// waveformTagSQL is the correlated-subquery suffix that splices the
// offline-analysis waveform content tag onto each row. Returns the
// `track_analysis.waveform_tag` for the track, or NULL when no
// analysis row exists (or the tag is empty). Spliced onto
// Track.WaveformTag at read time — column-derived, never persisted in
// tags_json (same discipline as Enriched / Variants). One indexed
// point-lookup on the track_analysis PRIMARY KEY per row; the
// NULLIF keeps a defensively-empty tag from surfacing as a present
// field on the wire. Appended after variantsAggSQL in the manifest
// read paths.
const waveformTagSQL = `(SELECT NULLIF(waveform_tag, '')
	 FROM track_analysis WHERE source_path = tracks.path) AS waveform_tag`

// lyricsTagSQL splices the track_lyrics content tag onto each manifest
// row (Track.LyricsTag) — same discipline as waveformTagSQL: column-
// derived at read time, one indexed PK point-lookup per row, NULL when
// the track carries no lyrics.
const lyricsTagSQL = `(SELECT NULLIF(tag, '')
	 FROM track_lyrics WHERE source_path = tracks.path) AS lyrics_tag`

// replayGainSQL is the correlated-subquery suffix that splices the
// offline-analysis ReplayGain track gain (dB) onto each row, or NULL when
// no analysis row exists / loudness wasn't computed. The splice is
// tag-absent-ONLY: each read site fills Track.ReplayGainTrackDB from this
// column only when the value decoded from tags_json is nil, so a curated
// ReplayGain tag always wins. One more indexed PK point-lookup on
// track_analysis per row, alongside waveformTagSQL.
const replayGainSQL = `(SELECT replaygain_track_db
	 FROM track_analysis WHERE source_path = tracks.path) AS analysis_replaygain_track_db`

// spliceAnalysisReplayGain fills Track.ReplayGainTrackDB from the
// offline-analysis value (scanned via replayGainSQL) ONLY when the track
// carries no ReplayGain from its own tags — curated tags always win.
// A no-op when the analysis value is NULL or a tag value is already
// present. The three manifest read paths share it so the tag-absent-only
// contract lives in one place.
func spliceAnalysisReplayGain(t *Track, rg sql.NullFloat64) {
	if t.ReplayGainTrackDB == nil && rg.Valid {
		v := rg.Float64
		// track_analysis is reachable by an external sqlite3 CLI, so
		// the REAL column is not trusted input: a hand-written NaN/±Inf
		// would crash /v1/manifest mid-stream at enc.Encode
		// (json.Marshal rejects non-finite floats). Skip it — the track
		// simply surfaces with no loudness.
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return
		}
		t.ReplayGainTrackDB = &v
		// Mark provenance so marshalForStorage scrubs this (analysis-
		// derived) value on any write-back, never freezing it into
		// tags_json as a faux curated tag. (CodeRabbit on #396.)
		t.replayGainFromAnalysis = true
	}
}

// analysisScalarsSQL splices the estimated key + tempo AND the wf4
// quality scalars (true peak / DR / audio-MD5 state) onto each row as
// ONE json_object (vs six scalar subqueries — same single indexed PK
// lookup on track_analysis the waveform/replaygain splices use). NULL
// when no analysis row exists; `{"root":null,...}` when the row exists
// but a value is absent. Decoded + spliced by spliceAnalysisScalars.
// (Renamed from the old keyTempo splice when the quality scalars joined the bundle.)
const analysisScalarsSQL = `(SELECT json_object('root', key_root, 'mode', key_mode, 'bpm', bpm,
	 'tp', true_peak_db, 'dr', dr_score, 'md5', audio_md5_state,
	 'bw', bandwidth_hz)
	 FROM track_analysis WHERE source_path = tracks.path) AS analysis_scalars`

// analysisScalars is the decode target for analysisScalarsSQL's json_object.
type analysisScalars struct {
	Root     *int     `json:"root"`
	Mode     *string  `json:"mode"`
	BPM      *int     `json:"bpm"`
	TruePeak *float64 `json:"tp"`
	DR       *int     `json:"dr"`
	MD5      *string  `json:"md5"`
	BW       *int     `json:"bw"`
}

// spliceAnalysisScalars fills Track.KeyRoot/KeyMode (always — no tag
// source today), Track.BPM (tag-absent-only — a curated TBPM/BPM tag
// always wins), and the analysis-only quality scalars TruePeakDB /
// DRScore / AudioMD5State from the analysis json_object. Malformed JSON
// is ignored (the track stays playable without the estimates). Like
// ReplayGain, the BPM splice marks provenance so marshalForStorage
// scrubs only the analysis-derived value on write-back; the analysis-only
// fields are zeroed unconditionally there. TruePeak carries the same
// non-finite guard as spliceAnalysisReplayGain — `track_analysis` is
// reachable by an external sqlite3 CLI, and json.Marshal rejects
// non-finite floats, which would crash /v1/manifest mid-stream.
func spliceAnalysisScalars(t *Track, raw sql.NullString) {
	if !raw.Valid || raw.String == "" {
		return
	}
	var kt analysisScalars
	if err := json.Unmarshal([]byte(raw.String), &kt); err != nil {
		return
	}
	if kt.Root != nil {
		r := *kt.Root
		t.KeyRoot = &r
	}
	if kt.Mode != nil {
		t.KeyMode = *kt.Mode
	}
	if t.BPM == nil && kt.BPM != nil {
		b := *kt.BPM
		t.BPM = &b
		t.bpmFromAnalysis = true
		// The wire form of the same provenance: only a POSITIVELY-marked
		// estimate may be labelled "estimated" by a client — a curated tag
		// (the t.BPM != nil case above) never reaches this branch and so
		// never carries the marker.
		t.BPMEstimated = true
	}
	if kt.TruePeak != nil && !math.IsNaN(*kt.TruePeak) && !math.IsInf(*kt.TruePeak, 0) {
		v := *kt.TruePeak
		t.TruePeakDB = &v
	}
	if kt.DR != nil {
		d := *kt.DR
		t.DRScore = &d
	}
	if kt.MD5 != nil {
		t.AudioMD5State = *kt.MD5
	}
	if kt.BW != nil && *kt.BW > 0 {
		b := *kt.BW
		t.BandwidthHz = &b
	}
}

// scanTrackVariants decodes the JSON aggregation column produced
// by variantsAggSQL into Track.Variants. Empty / `null` / `[]`
// payloads land as nil so `omitempty` drops the field on the
// wire. Defensive against partially-corrupt JSON: malformed input
// is logged and the variants slice stays nil — a track is still
// playable from its source.
func scanTrackVariants(t *Track, raw []byte) {
	if len(raw) == 0 {
		return
	}
	// Cheap fast-path: SQLite's json_group_array returns the
	// literal two-byte string `[]` for tracks with no variants.
	// Skip the unmarshal in the common case.
	if len(raw) == 2 && raw[0] == '[' && raw[1] == ']' {
		return
	}
	var vs []Variant
	if err := json.Unmarshal(raw, &vs); err != nil {
		logger.Warn("scan-track-variants: unmarshal", "err", err)
		return
	}
	if len(vs) > 0 {
		// Server-side label finalisation: the SQL aggregation
		// emits `label = variant_id` as a placeholder so the
		// label is non-null on the wire even if the producer
		// didn't compute one. Replace with a human-friendly
		// rendering here so iOS clients don't have to. The sample
		// kind is the rendition's format's (variantSampleFormat,
		// backlog B513): no row stores it.
		for i := range vs {
			vs[i].Label = humanLabelForVariant(vs[i])
			vs[i].SampleFormat = variantSampleFormat(vs[i].Format)
		}
		t.Variants = vs
	}
}

// humanLabelForVariant renders an iOS-friendly description for
// the picker UI / operator-facing diagnostics. Two producer prefixes:
//
//   - `upscaled-` → "Upscaled FLAC 24/96" (operator-driven hi-res
//     render for home-DAC playback).
//   - `optimized-` → "Optimized FLAC 16/44.1" (CarPlay-targeted
//     downsample, runtime-routed on iOS — invisible in the wand
//     long-press menu for v1, but surfaces in admin web UI and
//     server logs). The DSD compact tier `optimized-dsd-…` starts with
//     the same prefix and reads the same way, deliberately.
//   - `pcm-` → "PCM FLAC 24/176.4" (the faithful DSD rendition — a
//     decimation, never "Upscaled": that prefix is a taken family with
//     its own client-side semantics).
//
// **Don't reintroduce the hardcoded "Upscaled" literal** at any
// new variant-label site — branch on the prefix. An UNKNOWN prefix
// still labels itself "Upscaled" (back-compat with pre-discriminator
// producers), which is exactly why a new family needs its own arm here.
func humanLabelForVariant(v Variant) string {
	rateLabel := formatSampleRateLabel(v.SampleRate)
	kind := "Upscaled"
	switch {
	case strings.HasPrefix(v.ID, VariantKindPrefixOptimized+"-"):
		kind = "Optimized"
	case strings.HasPrefix(v.ID, VariantKindPrefixPCM+"-"):
		kind = "PCM"
	}
	switch {
	case v.Format == "flac":
		return fmt.Sprintf("%s FLAC %d/%s", kind, v.BitsPerSample, rateLabel)
	default:
		// Non-FLAC variants (none today — sox forces -t flac) still carry
		// the operator-facing kind prefix + an upper-cased format token.
		// Don't drop `kind` here (see the docblock's "branch on the prefix").
		return fmt.Sprintf("%s %s %d/%s", kind, strings.ToUpper(v.Format), v.BitsPerSample, rateLabel)
	}
}

// formatSampleRateLabel mirrors iOS's TrackQualityChip rendering:
// 44.1 family → "44.1", "88.2", "176.4", "352.8"; 48 family →
// "48", "96", "192", "384". The integer-Hz wire form gets a more
// compact display in either family.
func formatSampleRateLabel(hz float64) string {
	switch int(hz) {
	case 44100:
		return "44.1"
	case 88200:
		return "88.2"
	case 176400:
		return "176.4"
	case 352800:
		return "352.8"
	case 48000, 96000, 192000, 384000:
		return strconv.Itoa(int(hz / 1000))
	default:
		// Fallback: kHz with up to one decimal.
		return strconv.FormatFloat(hz/1000, 'f', -1, 64)
	}
}

// ListTracks returns all tracks, or (if since != nil) only tracks that
// were written/updated in the index after since. Filtered by
// indexed_at (when we last wrote the row OR when a variant write/delete
// touched the row's variant set, see UpsertVariant / DeleteVariant)
// rather than mtime_ns (the on-disk file time) so that files copied
// into the library with an old mtime still surface in incremental
// deltas — otherwise the iOS client has to do a full sync to see
// ripped-years-ago albums that were just added.
//
// Variant writes bump `indexed_at` for the parent row so iOS clients
// running an incremental sync after submitting an upscale request see
// the new variant land within the next delta window — without that
// bump, the wand on iOS sat at `.inFlight` then `.stalled` because
// the delta-filtered manifest never returned the parent row at all.
//
// `Track.Enriched` is spliced in from the row's `enriched_at` column
// (true iff != 0). The JSON-encoded `tags_json` blob doesn't carry
// the enriched bit because enrichment status is column-tracked
// separately from tag content — embedding it in `tags_json` would
// require re-marshalling every track on each `MarkEnriched` write
// just to flip a bool, which is what the column is for.
func (s *Store) ListTracks(ctx context.Context, since *time.Time) ([]Track, error) {
	return s.listTracks(ctx, since, nil)
}

// ListServedTracks is ListTracks restricted to the SERVED set
// (dupe_suppressed = 0) in a client's view (format_view.go: a row of a
// format view does not declare is left out). It exists for the
// client-facing consumers — the manifest builders and the DLNA adapter —
// while ListTracks keeps full-store semantics for the internal machinery
// (reconciliation passes, sweepers, CLI batches). Do NOT "simplify" the two
// into one filtered reader: the scan tail and the enricher must keep seeing
// suppressed rows or suppression would freeze their metadata forever.
func (s *Store) ListServedTracks(ctx context.Context, since *time.Time, view formatgate.Set) ([]Track, error) {
	return s.listTracks(ctx, since, &view)
}

// trackReadPredicates builds the WHERE clause shared by the track
// readers: the served set in a view (served non-nil: dupe_suppressed = 0
// and the format gate, formatViewSQL) and/or the since-delta filter,
// AND-composed (the conditional-WHERE composition is exactly why this
// helper exists — a naive `+= " WHERE …"` at two sites is how the two
// filters would eventually collide). A nil served reads every row, the
// full-store readers' semantics.
func trackReadPredicates(served *formatgate.Set, since *time.Time) (string, []any) {
	var conds []string
	var args []any
	if served != nil {
		conds = append(conds, `dupe_suppressed = 0`, formatViewSQL)
		args = append(args, formatViewArgs(*served)...)
	}
	if since != nil {
		conds = append(conds, `indexed_at > ?`)
		args = append(args, since.UnixNano())
	}
	if len(conds) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(conds, " AND "), args
}

// scanListedTrack reads one row of the list, stream and page SELECT
// (tags_json through sample_format) into t, replacing whatever t held.
func scanListedTrack(rows *sql.Rows, t *Track) error {
	var raw []byte
	var version int64
	var enrichedAt int64
	var variantsRaw []byte
	var wfTag sql.NullString
	var rg sql.NullFloat64
	var ktRaw sql.NullString
	var artVer sql.NullString
	var bkTag sql.NullString
	var lyTag sql.NullString
	var firstNS sql.NullInt64
	var sampleFmt sql.NullString
	if err := rows.Scan(&raw, &version, &enrichedAt, &variantsRaw, &wfTag, &rg, &ktRaw, &artVer, &bkTag, &lyTag, &firstNS, &sampleFmt); err != nil {
		return err
	}
	*t = Track{}
	if err := decodeStoredTrack(raw, t); err != nil {
		return err
	}
	t.rowVersion, t.hasRowVersion = version, true
	scanTrackVariants(t, variantsRaw)
	t.Enriched = boolPtr(enrichedAt != 0)
	t.WaveformTag = wfTag.String
	t.ArtworkVersion = artVer.String
	t.BookletTag = bkTag.String
	t.LyricsTag = lyTag.String
	spliceAnalysisReplayGain(t, rg)
	spliceAnalysisScalars(t, ktRaw)
	spliceFirstIndexedAt(t, firstNS)
	spliceSampleFormat(t, sampleFmt)
	return nil
}

func collectListedTracks(rows *sql.Rows, out []Track) ([]Track, error) {
	for rows.Next() {
		var t Track
		if err := scanListedTrack(rows, &t); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) listTracks(ctx context.Context, since *time.Time, served *formatgate.Set) ([]Track, error) {
	q := `SELECT tags_json, indexed_at, enriched_at, ` + variantsAggSQL + `, ` + waveformTagSQL + `, ` + replayGainSQL + `, ` + analysisScalarsSQL + `, artwork_version, booklet_tag, ` + lyricsTagSQL + `, first_indexed_at, sample_format FROM tracks`
	where, args := trackReadPredicates(served, since)
	q += where + ` ORDER BY path ASC`
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return collectListedTracks(rows, []Track{})
}

// StreamTracks calls fn for every row matching the same predicate as
// ListTracks (since-filtered when sp != nil). Used by the legacy
// /v1/manifest endpoint to stream JSON to the response writer without
// materialising a 50k-row []Track in memory — a Pi-class host with a
// large library would OOM otherwise (review item).
//
// fn receives a *Track that is REUSED across iterations — the same
// allocation is reset and re-populated each row. fn MUST NOT retain
// the pointer past return; callers that need to hold on must copy
// the Track value. The reuse cuts ~50k struct allocs out of a
// large-library scan compared to a per-row var.
//
// Iteration stops on the first non-nil error fn returns; that error
// is propagated. rows.Err() (post-iteration) is also returned if fn
// finished cleanly.
func (s *Store) StreamTracks(ctx context.Context, sp *time.Time, fn func(*Track) error) error {
	return s.streamTracks(ctx, sp, nil, fn)
}

// StreamServedTracks is StreamTracks restricted to the SERVED set
// (dupe_suppressed = 0) in a client's view — the legacy /v1/manifest
// streaming leg's reader. Same callback-reuse contract. See
// ListServedTracks for why the full-store StreamTracks must stay
// unfiltered for internal callers.
func (s *Store) StreamServedTracks(ctx context.Context, sp *time.Time, view formatgate.Set, fn func(*Track) error) error {
	return s.streamTracks(ctx, sp, &view, fn)
}

func (s *Store) streamTracks(ctx context.Context, sp *time.Time, served *formatgate.Set, fn func(*Track) error) error {
	if fn == nil {
		// Defensive guard: invoking the callback later would panic with
		// a nil-deref. CodeRabbit on PR #70 — surface a clear error
		// before doing any DB work so misuse is obvious instead of a
		// production crash deep in the streaming-manifest path.
		return errors.New("StreamTracks: nil callback")
	}
	q := `SELECT tags_json, indexed_at, enriched_at, ` + variantsAggSQL + `, ` + waveformTagSQL + `, ` + replayGainSQL + `, ` + analysisScalarsSQL + `, artwork_version, booklet_tag, ` + lyricsTagSQL + `, first_indexed_at, sample_format FROM tracks`
	where, args := trackReadPredicates(served, sp)
	q += where + ` ORDER BY path ASC`
	// **QueryContext (not Query)** so a client disconnect mid-stream
	// terminates the SQLite scan instead of holding the read lock +
	// CPU until SQLite exhausts the result set. Senior-audit
	// follow-up. The per-row `ctx.Err()` check in the caller
	// (writeManifestGated) catches the disconnect within one row of
	// the next pulse; this widens the cancellation surface to the
	// query itself so a slow SELECT (5k-folder library with
	// dependent CTEs in variantsAggSQL) cancels mid-execution
	// rather than running to completion.
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	// Hoisted outside the loop: the same Track is reused each
	// iteration to honour the contract documented above.
	// scanListedTrack replaces it before each callback, so stale
	// fields from row N never leak into row N+1.
	var t Track
	for rows.Next() {
		if err := scanListedTrack(rows, &t); err != nil {
			return err
		}
		if err := fn(&t); err != nil {
			return err
		}
	}
	return rows.Err()
}

// streamTracksToReconcile is the reconciliation passes' own read of the
// library: every row in StreamTracks' order, its Track reused from row to row
// as StreamTracks reuses its own, with the row's path and version and what
// tags_json holds. A pass looks its row up by that path, among the routed rows
// and the held re-reads, and writes it back by it, so it cannot read through
// StreamTracks, whose Path is tags_json's copy (decodeStoredTrack). It reads no
// other column: the passes use none.
func (s *Store) streamTracksToReconcile(ctx context.Context, fn func(*Track) error) error {
	rows, err := s.db.QueryContext(ctx, `SELECT path, tags_json, indexed_at FROM tracks ORDER BY path ASC`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var t Track
	for rows.Next() {
		var path string
		var raw []byte
		var version int64
		if err := rows.Scan(&path, &raw, &version); err != nil {
			return err
		}
		t = Track{}
		if err := decodeStoredTrack(raw, &t); err != nil {
			return err
		}
		t.Path = path
		t.rowVersion, t.hasRowVersion = version, true
		if err := fn(&t); err != nil {
			return err
		}
	}
	return rows.Err()
}

// ListTracksPage returns up to `limit` tracks with `path > afterPath`,
// ordered by path ASC. The path ordering is stable (it's the primary
// key) so a paginated iteration — start with `afterPath=""` and keep
// passing the last returned path back in — walks every track exactly
// once without duplication or gaps, even across arbitrary reorders
// of the underlying data.
//
// `limit <= 0` falls back to a sensible default (1000) so an errant
// caller can't wedge the server on a 0-row response forever.
//
// Intentionally does NOT accept a `since` parameter — since-delta
// responses are small by construction and the iOS side pulls them
// in a single request. Mixing pagination + since would require a
// composite cursor (timestamp + path) for consistent ordering,
// which isn't worth the complexity for a code path that already
// returns bounded output.
func (s *Store) ListTracksPage(ctx context.Context, afterPath string, limit int) ([]Track, error) {
	return s.listTracksPage(ctx, afterPath, limit, nil)
}

// ListServedTracksPage is ListTracksPage restricted to the SERVED set
// (dupe_suppressed = 0) in a client's view — the paginated /v1/manifest
// reader. The path cursor walks the same total order; suppressed rows and
// rows of a format the view does not declare are simply skipped, so pages
// stay dense and NextCursor semantics are unchanged.
func (s *Store) ListServedTracksPage(ctx context.Context, afterPath string, limit int, view formatgate.Set) ([]Track, error) {
	return s.listTracksPage(ctx, afterPath, limit, &view)
}

func (s *Store) listTracksPage(ctx context.Context, afterPath string, limit int, served *formatgate.Set) ([]Track, error) {
	if limit <= 0 {
		limit = 1000
	}
	q := `
		SELECT tags_json, indexed_at, enriched_at, ` + variantsAggSQL + `, ` + waveformTagSQL + `, ` + replayGainSQL + `, ` + analysisScalarsSQL + `, artwork_version, booklet_tag, ` + lyricsTagSQL + `, first_indexed_at, sample_format FROM tracks
		WHERE path > ?`
	args := []any{afterPath}
	if served != nil {
		q += ` AND dupe_suppressed = 0 AND ` + formatViewSQL
		args = append(args, formatViewArgs(*served)...)
	}
	q += `
		ORDER BY path ASC
		LIMIT ?`
	rows, err := s.db.QueryContext(ctx, q, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	// Pre-size to the page bound. `limit` is already defaulted to 1000 above
	// and the sole caller clamps it to <=5001; min(...,8192) caps a
	// hypothetical future caller passing an unbounded limit straight to the
	// store, so the prealloc can't blow up memory on a near-empty table.
	return collectListedTracks(rows, make([]Track, 0, min(limit, 8192)))
}

// HasTrackWithArtworkMBID reports whether at least one indexed track
// carries the given value in its `artworkMBID` tag. Used by the
// `/v1/artwork/{mbid}` handler to tell a genuinely-unknown MBID
// (return 404) apart from one the server's seen but hasn't cached yet
// (return 202 + Retry-After so iOS retries with backoff instead of
// treating the miss as terminal).
//
// Backed by a functional index on `json_extract(tags_json,
// '$.artworkMBID')` (added in `migrate`) so the lookup is O(log n)
// instead of a full table scan on a 50k-track library. The `LIMIT 1`
// lets SQLite stop at first match.
//
// Returns `(false, err)` on a database fault — the caller decides what
// an unanswerable probe means (the artwork handler treats it as
// "pending", never as "unknown").
func (s *Store) HasTrackWithArtworkMBID(ctx context.Context, mbid string) (bool, error) {
	if mbid == "" {
		return false, nil
	}
	return s.hasTrackWithJSONField(ctx, artworkMBIDField, mbid)
}

// HasTrackWithArtistMBID mirrors HasTrackWithArtworkMBID for the
// `/v1/artist-image/{mbid}` handler. Same 202-vs-404 distinction.
// Also indexed (see `migrate`).
func (s *Store) HasTrackWithArtistMBID(ctx context.Context, mbid string) (bool, error) {
	if mbid == "" {
		return false, nil
	}
	return s.hasTrackWithJSONField(ctx, artistMBIDField, mbid)
}

// ResolveArtworkVersionMBID resolves a 16-hex `artwork_version` content
// tag (hashFileShort output, stamped by the Atlas premium-cover
// refetcher) back to the servable `artworkMBID` of a track carrying it.
//
// Exists for the /v1/artwork 16-hex ALIAS: iOS reuses
// `Album.artworkHash = artworkVersion ?? artworkMBID` as its FETCH key
// (iOS PR #944), so every client whose album carried an
// `artworkVersion` requested `/v1/artwork/<16hex>` and got a 400 —
// ~64 albums permanently coverless on the production library
// (measured 2026-08-19). Resolving server-side fixes every EXISTING
// client with zero iOS change.
//
// Returns ("", nil) when no track carries the version tag — the
// handler answers `not_found`. Seeks on the v40 partial index
// `idx_tracks_artwork_version`; LIMIT 1 because two tracks sharing a
// version tag by construction share the cover file (the tag is a
// content hash of those bytes).
func (s *Store) ResolveArtworkVersionMBID(ctx context.Context, version string) (string, error) {
	if version == "" {
		return "", nil
	}
	var mbid sql.NullString
	err := s.db.QueryRowContext(ctx, `
		SELECT json_extract(tags_json, '$.artworkMBID')
		  FROM tracks
		 WHERE artwork_version = ?
		 LIMIT 1`, version).Scan(&mbid)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !mbid.Valid {
		return "", nil
	}
	return mbid.String, nil
}

// ArtworkMBIDEnrichmentPending reports whether at least one track
// carrying the MBID in `artworkMBID` still has `enriched_at = 0` —
// i.e. the enricher hasn't taken its turn yet, so a missing cache
// file may still appear. The `/v1/artwork` handler uses this to split
// its cache-miss 202 ("pending, retry") from the terminal 404
// (`no_image`: enrichment complete, nothing exists upstream). Only
// called after HasTrackWithArtworkMBID returned true, so the answer
// distinguishes states rather than existence.
//
// Same functional index as the Has* probes: SQLite seeks on the
// json_extract expression, then filters `enriched_at` over the
// handful of rows sharing the MBID — the miss path stays O(log n).
//
// Returns `(false, err)` on a database fault; the handler's fail-open
// policy turns that into a 202.
func (s *Store) ArtworkMBIDEnrichmentPending(ctx context.Context, mbid string) (bool, error) {
	if mbid == "" {
		return false, nil
	}
	return s.pendingEnrichmentWithJSONField(ctx, artworkMBIDField, mbid)
}

// ArtistMBIDEnrichmentPending mirrors ArtworkMBIDEnrichmentPending
// for `/v1/artist-image`.
func (s *Store) ArtistMBIDEnrichmentPending(ctx context.Context, mbid string) (bool, error) {
	if mbid == "" {
		return false, nil
	}
	return s.pendingEnrichmentWithJSONField(ctx, artistMBIDField, mbid)
}

// DistinctArtistMBIDs returns every distinct, non-empty MusicBrainz artist GID
// present in the library — the set the Atlas bulk-harvest client submits for
// enrichment. Reads are un-mutexed (WAL handles concurrent readers). The artist
// GID lives in the per-track tags_json blob under `$.artistMBID`, so this is a
// full-table json_extract scan; it runs on a slow cadence (harvest submit), not
// a request hot path.
func (s *Store) DistinctArtistMBIDs(ctx context.Context) ([]string, error) {
	return collectStringColumn(s.db.QueryContext(ctx, `
		SELECT DISTINCT json_extract(tags_json, '$.artistMBID')
		  FROM tracks
		 WHERE json_extract(tags_json, '$.artistMBID') IS NOT NULL
		   AND json_extract(tags_json, '$.artistMBID') != ''
	`))
}

// DistinctReleaseMBIDs returns every distinct MusicBrainz release GID the
// library has a cached cover for — the UUID-form `$.artworkMBID` values
// (excluding the `local-<hash>` curated-art sentinels). This is the set the
// Atlas cover bulk-harvest submits (kind=release) and re-fetches premium covers
// for. The enricher sets ArtworkMBID to the release MBID after a CoverArt fetch,
// so a UUID artworkMBID IS the release GID; `/v1/artwork/{mbid}` and Atlas's
// `/release/{mbid}` both key on it. Un-mutexed read; slow cadence (harvest), not
// a hot path.
func (s *Store) DistinctReleaseMBIDs(ctx context.Context) ([]string, error) {
	return collectStringColumn(s.db.QueryContext(ctx, `
		SELECT DISTINCT json_extract(tags_json, '$.artworkMBID')
		  FROM tracks
		 WHERE json_extract(tags_json, '$.artworkMBID') IS NOT NULL
		   AND json_extract(tags_json, '$.artworkMBID') != ''
		   AND json_extract(tags_json, '$.artworkMBID') NOT LIKE 'local-%'
	`))
}

// DistinctReleaseTextMBIDs enumerates the library's distinct musicBrainzAlbumID
// release UUIDs that DistinctReleaseMBIDs does NOT already cover (i.e. not in the
// artworkMBID set). These are MB-matched albums that kept LOCAL artwork
// (artworkMBID=local-…): iOS reads their "About this album" by the release MBID,
// but the cover harvest never submitted them, so their descriptions never got
// resolved. They're submitted as TEXT-ONLY release subscriptions (Phase D) so
// the album text is harvested without a wasted cover reverse-resolve.
func (s *Store) DistinctReleaseTextMBIDs(ctx context.Context) ([]string, error) {
	// NOT EXISTS (correlated) over NOT IN — NULL-safe + index-friendlier, and the
	// codebase convention for anti-joins (cf. the UPnP-routing anti-joins). The
	// equality naturally excludes empty / local- artworkMBID values (they can't
	// equal a non-empty UUID), so the subquery needs no extra filters.
	return collectStringColumn(s.db.QueryContext(ctx, `
		SELECT DISTINCT json_extract(t.tags_json, '$.musicBrainzAlbumID')
		  FROM tracks t
		 WHERE json_extract(t.tags_json, '$.musicBrainzAlbumID') IS NOT NULL
		   AND json_extract(t.tags_json, '$.musicBrainzAlbumID') != ''
		   AND json_extract(t.tags_json, '$.musicBrainzAlbumID') NOT LIKE 'local-%'
		   AND NOT EXISTS (
		       SELECT 1 FROM tracks a
		        WHERE json_extract(a.tags_json, '$.artworkMBID')
		              = json_extract(t.tags_json, '$.musicBrainzAlbumID')
		   )
	`))
}

// collectStringColumn drains a single-text-column query into a []string,
// closing the rows. Shared by the Distinct*MBIDs enumerators. Takes the
// (rows, err) pair directly so callers stay one-liners.
func collectStringColumn(rows *sql.Rows, err error) ([]string, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// Field names for the JSON-extract lookup. Declared as constants
// (not parameters passed by callers) so `hasTrackWithJSONField` can
// enforce a whitelist — the function used to take an arbitrary
// string and splice it into the SQL, which is fine today (both call
// sites are in-package) but a fragile pattern to leave for future
// extensions. The whitelist switch inside keeps each supported
// field's query as a pre-built string literal, eliminating any
// path where user input could influence the SQL.
type jsonField string

const (
	artworkMBIDField jsonField = "artworkMBID"
	artistMBIDField  jsonField = "artistMBID"
)

func (s *Store) hasTrackWithJSONField(ctx context.Context, field jsonField, value string) (bool, error) {
	var q string
	switch field {
	case artworkMBIDField:
		q = `SELECT EXISTS(SELECT 1 FROM tracks WHERE json_extract(tags_json, '$.artworkMBID') = ?)`
	case artistMBIDField:
		q = `SELECT EXISTS(SELECT 1 FROM tracks WHERE json_extract(tags_json, '$.artistMBID') = ?)`
	default:
		// Unknown field — by construction unreachable, but refusing
		// quietly is safer than compiling a bogus query.
		return false, nil
	}
	// SELECT EXISTS(...) always yields exactly one row (0 or 1), so there's
	// no sql.ErrNoRows outcome to special-case — any error here is a genuine
	// database fault (disk I/O, connection closed, migration mid-flight).
	// The error is RETURNED, not folded into the bool: a DB fault is not
	// "this MBID is unknown", and the caller (the /v1/artwork handler)
	// answers a bounded 202 rather than a terminal 404 for it. Folding it
	// here is what made the gate in front of the deliberately fail-open
	// pending probe fail CLOSED.
	var found bool
	if err := s.db.QueryRowContext(ctx, q, value).Scan(&found); err != nil {
		// The ctx check gates the LOG ONLY — a cancelled context during
		// shutdown or a client hang-up would otherwise emit a burst of
		// misleading Errors (repo convention; see scanner.go, enricher's
		// negative-cache guard). The error still RETURNS unchanged, so
		// the handler's fail-open-to-202 classification is untouched.
		if ctx.Err() == nil {
			logger.Error("hasTrackWithJSONField", "field", field, "err", err)
		}
		return false, err
	}
	return found, nil
}

// pendingEnrichmentWithJSONField is hasTrackWithJSONField narrowed to
// rows the enricher hasn't stamped yet. Same whitelist discipline —
// each supported field's query is a pre-built literal, and a database
// fault is returned rather than folded into the bool.
//
// The fail-open-to-pending policy the handlers apply on that error
// lives in `internal/api` (`classifyArtworkMiss`), so BOTH probes'
// fault directions are decided in one place. The direction itself is
// unchanged and load-bearing: a wrongly "pending" answer costs the
// client one more bounded 202 retry, while a wrongly "complete" answer
// would terminal-404 an image that was about to land.
func (s *Store) pendingEnrichmentWithJSONField(ctx context.Context, field jsonField, value string) (bool, error) {
	var q string
	switch field {
	case artworkMBIDField:
		q = `SELECT EXISTS(SELECT 1 FROM tracks WHERE json_extract(tags_json, '$.artworkMBID') = ? AND enriched_at = 0)`
	case artistMBIDField:
		q = `SELECT EXISTS(SELECT 1 FROM tracks WHERE json_extract(tags_json, '$.artistMBID') = ? AND enriched_at = 0)`
	default:
		return false, nil
	}
	var pending bool
	if err := s.db.QueryRowContext(ctx, q, value).Scan(&pending); err != nil {
		// Log-only ctx gate — see hasTrackWithJSONField. The returned
		// error is what drives the handler's fail-open, so suppressing
		// the log must never short-circuit the return.
		if ctx.Err() == nil {
			logger.Error("pendingEnrichmentWithJSONField", "field", field, "err", err)
		}
		return false, err
	}
	return pending, nil
}

// CountTracks returns the total number of track rows. /v1/health polls
// this frequently, so it's backed by a SELECT COUNT(*) instead of a
// full path-materialization + len().
func (s *Store) CountTracks(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tracks`).Scan(&n)
	return n, err
}

// CountServedTracks counts the SERVED set (dupe_suppressed = 0) — the
// population every client-facing number must describe: manifest `total`,
// `enrichmentProgress.tracksTotal` and /v1/health `tracksIndexed` all
// read THIS, so they agree with what a client can actually fetch.
// Admin/operator surfaces deliberately keep the full-store CountTracks /
// RollupByPrefix truth instead — that split re-divides two numbers a
// prior PR unified, and it is intentional: the operator sees everything,
// the wire describes what is served. The count is of a client's view
// (format_view.go), so it agrees with the rows that client is sent; an
// operator surface passes formatgate.All.
func (s *Store) CountServedTracks(ctx context.Context, view formatgate.Set) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tracks WHERE dupe_suppressed = 0 AND `+formatViewSQL,
		formatViewArgs(view)...).Scan(&n)
	return n, err
}

// ArtworkMBIDsInUse returns the distinct artworkMBID values currently
// referenced by at least one track row. Used by `bridge artwork --gc`
// to identify cached files in <dataDir>/artwork/ that are no longer
// referenced and can be removed (orphan recovery, see Gemini A10 /
// iOS bug review #10 — pre-fix the artwork directory grew unbounded
// over months/years of curation since there was no cleanup path).
//
// Backed by the same functional index used by `HasTrackWithArtworkMBID`
// (`idx_tracks_artwork_mbid`); the DISTINCT + WHERE-NOT-NULL filter
// runs as an index scan. Scales to any library size.
//
// Returns NULL-filtered values: tracks without artworkMBID set
// (`json_extract` returns NULL) are skipped at the SQL layer so the
// caller's set logic doesn't have to handle empty strings explicitly.
func (s *Store) ArtworkMBIDsInUse(ctx context.Context) ([]string, error) {
	// The WHERE clause already guarantees non-null, non-empty values, so
	// the shared enumerator's plain-string scan is safe — no NullString
	// re-filter needed. Mirrors DistinctReleaseMBIDs / DistinctArtistMBIDs.
	return collectStringColumn(s.db.QueryContext(ctx, `
		SELECT DISTINCT json_extract(tags_json, '$.artworkMBID')
		FROM tracks
		WHERE json_extract(tags_json, '$.artworkMBID') IS NOT NULL
		  AND json_extract(tags_json, '$.artworkMBID') != ''
	`))
}

// EnrichmentCounts returns the library-wide enrichment counters used
// by the manifest's `enrichmentProgress` block: number of tracks past
// the enrich pass (`enriched_at != 0`) and the wall-clock of the most
// recent successful enrichment. Two scalar subqueries so the SQLite
// query planner can use `idx_tracks_enriched` for BOTH:
//   - `COUNT(*) WHERE enriched_at != 0` — index range scan over the
//     non-zero partition, often optimised to an index-only count.
//   - `MAX(enriched_at)` — O(log n) B-tree tail lookup.
//
// **Pre-fix**: the query was a single `SELECT SUM(CASE WHEN
// enriched_at != 0 THEN 1 ELSE 0 END), MAX(enriched_at) FROM tracks`.
// The doc-comment claimed both clauses were index-friendly — that was
// only true for the MAX clause; SQLite's planner cannot use an index
// for `SUM(CASE WHEN ...)` because the CASE expression is opaque,
// forcing a full table scan over `tracks` on every `/v1/health` poll.
// On a 100k-track library on a low-power host (Pi 4/5, low-IOPS SD
// cards), that's a measurable CPU spike every ~15 s. Per Gemini A9 /
// iOS bug review #9.
//
// **Deliberately does NOT return total** — Qodo flagged the original
// signature: combining `total` here with the `CountTracks()` call in
// `BuildManifestPage`'s first-page branch produced two separate
// COUNT(*) queries against `tracks`, and a concurrent
// `UpsertTrack`/`DeleteTrack` between the two could let
// `manifest.total` and `enrichmentProgress.tracksTotal` disagree
// inside the same response — directly contradicting the protocol's
// guarantee that they match. Callers now compute total once via
// `CountTracks()` and reuse it for both fields, eliminating both the
// divergence window and the redundant query.
//
// **Pointer return on `lastEnrichedAt`** so the JSON serialization
// path can drop the field cleanly when no track has ever been
// enriched. A zero `time.Time` value would slip past `omitempty` (Go's
// `encoding/json` doesn't treat the time-struct's IsZero as "empty"),
// emit `"0001-01-01T00:00:00Z"` on the wire, and the iOS decoder would
// parse that as a real date — breaking the 24 h freshness gate.
//
// The enriched count is of a client's view (format_view.go), the same view
// as the total beside it, so the footer's numerator cannot pass its
// denominator; the freshness stamp stays unscoped, below.
func (s *Store) EnrichmentCounts(ctx context.Context, view formatgate.Set) (enriched int, lastEnrichedAt *time.Time, err error) {
	var lastNs sql.NullInt64
	// `enriched_at > 0` is sargeable; `enriched_at != 0` is not. Even
	// though both predicates describe the same row set (the column is
	// only ever 0 or a positive Unix timestamp set by `MarkEnriched`),
	// SQLite's planner converts `> 0` into a bounded index range scan
	// against `idx_tracks_enriched`, while `!= 0` falls back to a
	// covering-index full walk. Verified via EXPLAIN QUERY PLAN — the
	// `> 0` form emits `SEARCH tracks USING COVERING INDEX
	// idx_tracks_enriched (enriched_at>?)` while `!= 0` emits a bare
	// `SCAN tracks` (CodeRabbit Major round-1 on PR #164).
	// The enriched COUNT is scoped to the SERVED set (dupe_suppressed = 0)
	// because its consumer is the wire's enrichmentProgress, whose
	// tracksTotal is CountServedTracks — an unscoped numerator could
	// exceed the total and permanently pin the iOS "Bridge enriching X/Y"
	// footer. MAX(enriched_at) stays unscoped on purpose: it is a
	// freshness stamp ("when did the enricher last land anything"), not a
	// population count.
	err = s.db.QueryRowContext(ctx, `
		SELECT
			(SELECT COUNT(*) FROM tracks WHERE enriched_at > 0 AND dupe_suppressed = 0 AND `+formatViewSQL+`),
			(SELECT MAX(enriched_at) FROM tracks)
	`, formatViewArgs(view)...).Scan(&enriched, &lastNs)
	if err != nil {
		return 0, nil, err
	}
	if lastNs.Valid && lastNs.Int64 != 0 {
		t := time.Unix(0, lastNs.Int64).UTC()
		lastEnrichedAt = &t
	}
	return enriched, lastEnrichedAt, nil
}

// EnrichmentBreakdown returns the derived per-state track counts the admin
// dashboard renders so the operator can watch the enrichment trickle drain and
// spot coverage gaps:
//
//   - pending: never been through the enricher (`enriched_at = 0`).
//   - matched: enriched AND nothing left to fill — artwork, artist and release
//     MBIDs all landed.
//   - missing: enriched but still short at least one of those. This is the
//     coverage-gap signal, and it is EXACTLY the set the "Retry missing" button
//     re-queues.
//
// That last equality is the point of sharing enrichmentMissPredicateSQL here.
// `matched` used to be "non-NULL `$.artworkMBID`" alone, which made the card
// disagree with its own button in both directions: a `local-<sha256>` sentinel
// (embedded APIC / folder.jpg art) counted as matched even with no release MBID
// at all, and a row with a cover but no artist MBID counted as matched too.
// Measured on the production bridge when this was corrected (2026-07-29): the
// card read 553 missing while the retry re-queued 10,194 — an operator watching
// the number had no way to predict what the button would do. Same class of bug
// as the predicate gap the button itself had (PR #595), one layer up in the
// display.
//
// No new column: the split still derives from `enriched_at` + the tags, so it
// stays exactly consistent with what `enrichOne` writes — a track is
// MarkEnriched even when a facet misses. COALESCE-to-” is what makes the test
// exact: `Track`'s MBID fields are `omitempty`, so absent is the normal shape
// for a gap, but an explicitly-empty value must read the same way.
//
// Four subqueries in one statement (one consistent read, no divergence window
// between separate COUNTs): `pending` and `total` are COUNTs against
// `idx_tracks_enriched` / the table, and `missing` is DERIVED as
// `total - pending - matched` (every track is pending XOR enriched, and enriched
// splits matched/missing) so it costs no second json_extract pass.
//
// `matched` no longer rides the `idx_tracks_artwork_mbid` functional index —
// a three-field predicate can't — so it parses `tags_json` per row. Measured on
// the 19,482-track production library: 34ms -> 64ms for the whole statement.
// That is affordable because the admin caller TTL-caches (enrichmentCacheTTL)
// and single-flights it; if this ever needs to run un-cached, count `missing`
// against a purpose-built index rather than reverting to a predicate that
// disagrees with the retry. Read-only, no `s.mu` (WAL concurrent-reader), so a
// slow read can't stall a writer. (Gemini review on PR #490.)
//
// `lastEnrichedAt` mirrors EnrichmentCounts exactly: MAX(enriched_at) is a valid
// `0` (NOT SQL NULL) on a fresh all-unenriched library, so the `!= 0` guard maps
// it to nil ("never"); the stored unit is UnixNano, hence time.Unix(0, ns).
func (s *Store) EnrichmentBreakdown(ctx context.Context) (pending, matched, missing int, lastEnrichedAt *time.Time, err error) {
	var lastNs sql.NullInt64
	var total int
	err = s.db.QueryRowContext(ctx, enrichmentBreakdownSQL).Scan(&pending, &matched, &total, &lastNs)
	if err != nil {
		return 0, 0, 0, nil, err
	}
	// Derive missing rather than counting it: every track is pending XOR
	// enriched, and enriched splits into matched/missing — so this avoids a
	// second json_extract pass. total >= pending+matched always holds.
	missing = total - pending - matched
	if lastNs.Valid && lastNs.Int64 != 0 {
		t := time.Unix(0, lastNs.Int64).UTC()
		lastEnrichedAt = &t
	}
	return pending, matched, missing, lastEnrichedAt, nil
}

// CountTracksUnderRoot returns the number of track rows the given library
// root's walk owns. Used by the scanner's FUSE drop-mode guards to
// distinguish "operator legitimately wiped the root" from "the FUSE mount
// has dropped and the WalkDir came back empty for a root the DB carries
// history for."
//
// Track paths in the DB use two distinct layouts depending on whether
// the bridge is in single-root or multi-root mode (see CLAUDE.md
// "Single ↔ multi-root storage form flips"):
//   - Single-root mode: paths have no root prefix
//     (e.g. "Artist/Album/Track.flac"). Count is the whole table.
//   - Multi-root mode: paths are prefixed with the root's base
//     directory name (e.g. "music/Artist/Album/Track.flac"). Count
//     is the prefix-scoped subset.
//
// A multi-root miss in single-root mode (or vice-versa) returns 0
// and silently bypasses the protective gate, so the bind value MUST
// match the storage form. Callers pass `multiRoot = len(roots) > 1`
// — the same boolean the scanner threads through walkRoot and
// fillFromPath.
//
// UPnP-routed rows are left out, in both modes: no walk of a root ever
// sees one and neither deletion pass reaps one (routedPathSet), so a
// routed row is no evidence that a root which came back empty used to
// hold something. Counted (as they were until 2026-09-29), a single-root
// bridge whose root is empty and which relays an upstream logged the
// guard line on every scan and refused every subtree scan below the
// root, and a routed path prefix spelled like a root's basename inflated
// that root's count in multi-root mode. The byte range and the
// empty-base fail-safe are CountTracksByPrefix's, through
// CountOwnTracksUnderPrefix.
func (s *Store) CountTracksUnderRoot(ctx context.Context, rootBase string, multiRoot bool) (int, error) {
	if !multiRoot {
		return s.CountOwnTracksUnderPrefix(ctx, "")
	}
	return s.CountOwnTracksUnderPrefix(ctx, filepath.Base(rootBase))
}

// CountOwnTracksUnderPrefix returns the number of track rows under the
// library-relative folder prefix that no UPnP upstream routes: the rows a
// walk of the library owns there. The clean-empty guard asks it of a root
// (CountTracksUnderRoot) and of each link to a directory the walk found in
// a root it saw nothing else in, whose rows are the ones the operator is
// told the sentinel would delete (the scanner's links line).
//
// The byte range and the decide-after-the-trim rule are CountTracksByPrefix's:
// a prefix that is empty once its trailing slashes are trimmed counts the
// whole table, the fail-safe answer for a guard that a 0 would bypass.
func (s *Store) CountOwnTracksUnderPrefix(ctx context.Context, prefix string) (int, error) {
	base, scoped := subtreeRangeBase(prefix)
	var n int
	if !scoped {
		err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tracks t
			WHERE NOT EXISTS (SELECT 1 FROM upnp_track_routing r WHERE r.source_path = t.path)`).Scan(&n)
		return n, err
	}
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tracks t
		WHERE t.path >= ? || '/' AND t.path < ? || '0'
		  AND NOT EXISTS (SELECT 1 FROM upnp_track_routing r WHERE r.source_path = t.path)`,
		base, base,
	).Scan(&n)
	return n, err
}

// TracksNotYetCountedMissing returns the paths among paths whose rows no
// deletion pass has counted missing (missing_count = 0), in the order given.
// A path with no row is left out. Asked before a pass increments the count,
// it names the rows whose miss this pass is the first of a streak: the
// scanner says once, at that start, that rows under a link to a directory
// are going (the M-SEARCH rule, applied per row, so a restart mid-streak
// does not say it again, and a row that came back and went again does).
//
// One statement per path, not an IN list: the paths are the few under such
// links, and a literal statement is what keeps SonarCloud's S2077 quiet.
// Reads are not serialised (WAL), like every read here.
func (s *Store) TracksNotYetCountedMissing(ctx context.Context, paths []string) ([]string, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	stmt, err := s.db.PrepareContext(ctx, `SELECT missing_count FROM tracks WHERE path = ?`)
	if err != nil {
		return nil, err
	}
	defer stmt.Close()
	var out []string
	for _, p := range paths {
		var count int
		if err := stmt.QueryRowContext(ctx, p).Scan(&count); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			return nil, err
		}
		if count == 0 {
			out = append(out, p)
		}
	}
	return out, nil
}

// CountTracksByPrefix returns the number of track rows under the folder
// prefix. In multi-root mode the admin console passes "<rootBasename>/"
// to get a per-root count.
//
// Scoped with the byte-range form `path >= base||'/' AND path < base||'0'`
// (base = prefix with any trailing '/' stripped; '0' is the ASCII
// successor of '/') — the established sibling idiom (RollupByPrefix /
// EligibleRollupByPrefix). Numerically identical to the prior
// `LIKE 'base/%'` form for folder prefixes, but the range predicate rides
// the BINARY-collated `path` PRIMARY KEY instead of a case-insensitive
// LIKE that forfeits the index and full-scans. A pure byte comparison
// needs no LIKE-wildcard escaping, so a root named "foo_bar" is matched
// literally without an ESCAPE clause.
func (s *Store) CountTracksByPrefix(ctx context.Context, prefix string) (int, error) {
	// TrimRight, not TrimSuffix: a caller passing "Album//" would keep one
	// slash and rebuild the same broken pattern.
	//
	// DECIDE AFTER THE TRIM. All four prefix helpers (here,
	// RollupByPrefix, EligibleRollupByPrefix,
	// ListTrackProjectionsUnderPrefix) treat a prefix that is EMPTY
	// ONCE TRIMMED as whole-library — keep them in step. Deciding
	// before the trim splits the family: "//" then means "everything"
	// to two of them and "nothing" to the other two, and the admin
	// Inspector renders a rollup and a projection from the same input
	// side by side.
	//
	// Without the branch, base "" builds `path >= '/' AND path < '0'`,
	// which matches nothing (library-relative paths never start with
	// '/'). No caller passes "" today; the reachable degenerate is a
	// multi-root `/` root, where filepath.Base gives "/" — and there
	// the whole-table count is the FAIL-SAFE answer, because this
	// feeds the scanner's FUSE drop-mode guard and a 0 silently
	// bypasses it (see CountTracksUnderRoot's docblock).
	base := strings.TrimRight(prefix, "/")
	if base == "" {
		return s.CountTracks(ctx)
	}
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM tracks WHERE path >= ? || '/' AND path < ? || '0'`,
		base, base,
	).Scan(&n)
	return n, err
}

// DeleteTracksByPrefix removes all track rows whose path begins with
// prefix, and the playlist-file rows under it (backlog B431). Returns the
// number of track rows deleted. Used by the admin console
// after removing a library root so /v1/manifest stops returning tracks
// that will never resolve. See CountTracksByPrefix for the escaping note.
//
// Wrapped in a transaction for consistency with WipeAllTracks — a single
// DELETE is already atomic in SQLite, but this keeps the store's mutation
// surface uniformly transactional and lets a follow-up add a companion
// folders-cleanup without churn in the commit boundary.
//
// Holds `s.mu` per the writer contract on Store so an admin "remove
// library root" never interleaves with a concurrent scanner
// `UpsertTrackBatch` — pre-fix the two writers could collide in
// SQLite and surface as `database is locked` after `busy_timeout`.
// Now they queue in Go.
//
// Sidecar-cleanup: same orphan-prevention contract as
// `DeleteTrack`. CASCADE drops the `track_variants` rows but
// leaves on-disk `.flac` sidecars; without explicit cleanup
// here, a "remove library root" admin action would leak every
// sidecar belonging to that root with no DB row left for `--gc`
// to find by source-path lookup. CodeRabbit second-pass on PR
// #108. Single-track DeleteTrack and the wipe-all paths share
// the same `removeSidecarsForPaths` helper so all three deletion
// entry points stay aligned.
func (s *Store) DeleteTracksByPrefix(ctx context.Context, prefix string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Byte-range, NOT `LIKE prefix||'%'`. SQLite's default LIKE folds
	// ASCII case (nothing sets case_sensitive_like — see the store's
	// DSN, storeURI), and this prefix is a library-root BASENAME, not the
	// folder-derived prefix the PR #532 conversion could assume never
	// differs only by case: ValidateRoots compares basenames
	// case-sensitively, so /srv/Music and /srv/music are both accepted
	// as roots. Removing one then matched BOTH — deleting the
	// survivor's rows and, via the two sidecar enumerations below,
	// UNLINKING ITS VARIANT AND WAVEFORM FILES FROM DISK. Worse, the
	// count the operator confirmed against came from
	// CountTracksByPrefix, which is already case-sensitive, so it
	// understated the damage.
	//
	// The range rides the BINARY-collated `path` PRIMARY KEY (verified:
	// SEARCH ... USING COVERING INDEX (path>? AND path<?), where the
	// LIKE form was a full SCAN). '0' is the ASCII successor of '/'.
	// Non-ASCII prefixes need no special handling: UTF-8 continuation
	// bytes are all >= 0x80, so they sort after both '/' (0x2F) and
	// '0' (0x30) and the range still bounds exactly the prefix+"/" set.
	base := strings.TrimRight(prefix, "/")
	if base == "" {
		// Deliberately an ERROR, not a whole-table delete. The LIKE
		// form matched nothing here (`likeEscape("//")+"%"` is `//%`,
		// and library-relative paths never start with '/'), so a
		// silent no-op was the old behaviour — but the range form's
		// natural reading of an empty base is "everything", and this
		// is the one method in the family where guessing wrong wipes
		// the library. CountTracksByPrefix can fail safe to a whole-
		// table COUNT because a count is harmless; a DELETE cannot.
		// Whole-library removal is WipeAllTracks / WipeFilesystemTracks.
		return 0, fmt.Errorf("delete tracks by prefix: empty prefix %q — use WipeAllTracks/WipeFilesystemTracks for a whole-library delete", prefix)
	}
	// Step 1: enumerate doomed sidecars BEFORE the cascade drops
	// the rows. Reuses the proactive-cleanup contract documented
	// on DeleteTrack.
	//
	// **Iterator-error refusal** (CodeRabbit Major + Gemini High on
	// PR #210): if the enumeration was truncated mid-scan, the
	// downstream `removeSidecarFiles` would leak orphan sidecar
	// files on disk — the row-cascade hasn't run yet so we can
	// abort cleanly and surface the error to the caller. Refusing
	// upfront is better than committing a partial delete.
	doomedSidecars, err := s.listSidecarsByPathPrefix(ctx, base)
	if err != nil {
		return 0, err
	}
	// Waveform sidecars under the same prefix (track_analysis). Best-
	// effort like the rest of the analysis cleanup; an orphan is a
	// `bridge analyze --gc` problem, not a reason to fail the delete.
	// Same byte-range bounds as the DELETE — these two MUST agree, or
	// the unlink set and the row set diverge.
	doomedSidecars = append(doomedSidecars,
		s.listWaveformSidecars(ctx,
			`source_path COLLATE BINARY >= ? || '/' AND source_path COLLATE BINARY < ? || '0'`,
			base, base)...)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	// Journal before the DELETE — same byte-range predicate via
	// deleteByPrefixWhereSQL (const + const), same tx, same binds.
	if _, err := tx.ExecContext(ctx, journalDeleteByPrefixSQL,
		s.now().UnixNano(), base, base); err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx,
		deleteTracksByPrefixSQL,
		base, base,
	)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	// The removed root's playlist files go with its tracks (backlog B431),
	// in the same byte range: no walk sees them again, and until the
	// missing-count threshold the feed would list them, every entry
	// unresolved.
	pfRes, err := tx.ExecContext(ctx,
		`DELETE FROM playlist_files
		  WHERE path COLLATE BINARY >= ? || '/' AND path COLLATE BINARY < ? || '0'`,
		base, base)
	if err != nil {
		return 0, err
	}
	pf, err := pfRes.RowsAffected()
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	if n > 0 || pf > 0 {
		s.noteLibrary(ctx)
	}
	// Step 2: filesystem cleanup AFTER the commit. Best-effort —
	// per-file errors logged but never propagated; the row delete
	// already committed and the operator's intent ("get rid of
	// this prefix") has been honored at the DB layer.
	removeSidecarFiles(doomedSidecars)
	return n, nil
}

// listSidecarsByPathPrefix returns every sidecar_path whose source_path
// lies under base (a slash-free prefix — the caller has already trimmed).
// Used by DeleteTracksByPrefix's pre-cascade enumeration. Caller MUST
// hold s.mu (writer-serialization contract).
//
// Byte-range rather than LIKE, and the bounds MUST stay identical to
// the DELETE in DeleteTracksByPrefix: this list is what gets UNLINKED
// FROM DISK, so a predicate that matches more than the row delete does
// destroys files belonging to rows that survive. That is exactly what
// the case-folding LIKE did for two roots differing only in case.
//
// **Iterator-error returns propagate** (PR-C, audit follow-up):
// the previous shape logged `rows.Err()` and returned `nil`,
// masking partial-result truncation. Callers (the cascading
// delete path) need to know when the enumeration was truncated
// so they don't silently leave orphan sidecar files on disk.
func (s *Store) listSidecarsByPathPrefix(ctx context.Context, base string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT sidecar_path FROM track_variants
		  WHERE source_path COLLATE BINARY >= ? || '/'
		    AND source_path COLLATE BINARY < ? || '0'`,
		base, base,
	)
	if err != nil {
		logger.Warn("list sidecars by prefix", "prefix", base, "err", err)
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var sp string
		if scanErr := rows.Scan(&sp); scanErr != nil {
			logger.Warn("scan sidecar by prefix", "err", scanErr)
			continue
		}
		out = append(out, sp)
	}
	if iterErr := rows.Err(); iterErr != nil {
		logger.Warn("iter sidecars by prefix", "err", iterErr)
		return out, iterErr
	}
	return out, nil
}

// listAllSidecars returns every sidecar_path in the table. Used
// by WipeAllTracks. Same writer-lock contract.
//
// **Iterator-error returns propagate** — same rationale as
// listSidecarsByPathPrefix above. WipeAllTracks treats a
// truncated enumeration as a fatal error because the on-disk
// cleanup must be complete to fulfil the wipe contract.
func (s *Store) listAllSidecars(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT sidecar_path FROM track_variants`)
	if err != nil {
		logger.Warn("list all sidecars", "err", err)
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var sp string
		if scanErr := rows.Scan(&sp); scanErr != nil {
			logger.Warn("scan sidecar (wipe)", "err", scanErr)
			continue
		}
		out = append(out, sp)
	}
	if iterErr := rows.Err(); iterErr != nil {
		logger.Warn("iter all sidecars", "err", iterErr)
		return out, iterErr
	}
	return out, nil
}

// removeSidecarFiles unlinks every path in the slice, logging
// (but not propagating) per-file errors. Missing files are
// silent — they're already in the desired state. Shared by the
// deletion entry points so the "log but don't block on
// per-file failure" policy lives in one place.
func removeSidecarFiles(paths []string) {
	for _, sp := range paths {
		if rmErr := os.Remove(sp); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			logger.Warn("remove sidecar", "path", sp, "err", rmErr)
		}
	}
}

// rowQueryer is the read surface shared by *sql.DB, *sql.Tx and *sql.Conn,
// so a helper can enumerate rows either on the pool (default) or pinned to
// an in-flight transaction's single connection. Lets listWaveformSidecars
// serve both the pooled callers and DeleteTracksBatch's tx-pinned batch
// from one implementation.
type rowQueryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// listWaveformSidecars enumerates waveform sidecars via the pooled db
// handle. Callers that hold an open transaction and need the read on the
// SAME connection (so their tx's write doesn't tie up a second pooled
// connection while it runs) must use listWaveformSidecarsTx instead.
func (s *Store) listWaveformSidecars(ctx context.Context, where string, args ...any) []string {
	return listWaveformSidecarsQ(ctx, s.db, where, args...)
}

// listWaveformSidecarsTx is the transaction-pinned variant: the read runs
// on tx's connection so DeleteTracksBatch keeps its entire enumerate+delete
// batch on the one connection its single transaction pins.
func (s *Store) listWaveformSidecarsTx(ctx context.Context, tx *sql.Tx, where string, args ...any) []string {
	return listWaveformSidecarsQ(ctx, tx, where, args...)
}

// listWaveformSidecarsQ returns the non-empty `track_analysis.waveform_path`
// values matching the given WHERE clause, for the delete paths to unlink
// alongside variant sidecars (CASCADE drops the row but not the on-disk
// file — same contract as track_variants). Best-effort: enumeration
// failure logs and returns what it has, so a waveform orphan becomes
// `bridge analyze --gc`'s problem and never blocks the parent delete.
// The `where` argument is a caller-side compile-time literal (e.g.
// "source_path = ?") — never caller text — so the concatenation is
// injection-safe; all values flow through `args` placeholders. Caller
// holds s.mu (writer-serialization contract).
func listWaveformSidecarsQ(ctx context.Context, q rowQueryer, where string, args ...any) []string {
	rows, err := q.QueryContext(ctx,
		`SELECT waveform_path FROM track_analysis WHERE waveform_path != '' AND (`+where+`)`, args...)
	if err != nil {
		// A listing the shutdown stopped is not reported: the delete it
		// serves fails on the same cancelled context.
		if failure := ctxerr.WithoutCancellation(ctx, err); failure != nil {
			logger.Warn("list waveform sidecars", "err", failure)
		}
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var wp string
		if scanErr := rows.Scan(&wp); scanErr != nil {
			logger.Warn("scan waveform sidecar", "err", scanErr)
			continue
		}
		out = append(out, wp)
	}
	if iterErr := rows.Err(); iterErr != nil {
		if failure := ctxerr.WithoutCancellation(ctx, iterErr); failure != nil {
			logger.Warn("iter waveform sidecars", "err", failure)
		}
	}
	return out
}

// WipeAllTracks drops every track and folder row. Used by the admin
// console on a single-root ↔ multi-root transition, where stored paths
// change form (bare "Artist/…" vs "RootBasename/Artist/…") and the cheap
// fix is to let the next scan re-populate from zero.
//
// Wrapped in a transaction so a failure between the two DELETEs can't
// leave the DB with folders that outlive their tracks (or the reverse)
// — next startup would see half-cleared state that the scanner has no
// logic to reconcile cleanly.
//
// Sidecar-cleanup: same orphan-prevention contract as
// `DeleteTrack`/`DeleteTracksByPrefix`. CodeRabbit second-pass on
// PR #108. CASCADE alone would leak every cached `.flac` sidecar.
func (s *Store) WipeAllTracks(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	// **Iterator-error refusal** (CodeRabbit Major + Gemini High on
	// PR #210): a truncated enumeration would skip orphan-cleanup
	// for an unknown number of sidecars while still committing
	// the rows-wipe. Surface the error and let the caller retry
	// rather than commit a partial wipe whose on-disk leaks `--gc`
	// would have to clean up later.
	doomedSidecars, err := s.listAllSidecars(ctx)
	if err != nil {
		return err
	}
	// All waveform sidecars too (track_analysis). CASCADE clears the
	// rows on the tracks-wipe; the files are unlinked alongside the
	// variant sidecars below.
	doomedSidecars = append(doomedSidecars, s.listWaveformSidecars(ctx, "1=1")...)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Coverage reset, NOT per-path tombstones (deletion_journal.go): a
	// whole-library wipe precedes a storage-form flip where every path
	// changes shape — a full resync is the only correct client answer.
	if err := resetDeletionJournalCoverageTx(ctx, tx, s.now().UnixNano()); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM tracks`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM folders`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM playlist_files`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM scan_state WHERE k = ?`, playlistFilesCompleteKey); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	removeSidecarFiles(doomedSidecars)
	return nil
}

// WipeFilesystemTracks drops every FILESYSTEM-sourced track plus all
// folder rows, but SPARES UPnP-routed tracks (rows whose path is
// registered in `upnp_track_routing`). This is the correct primitive for
// the library-root add/remove storage-form flip: changing the FS root
// count rewrites every filesystem track's stored path form (bare
// "Artist/…" ↔ "<basename>/Artist/…"), so those rows must be wiped and
// re-scanned — but a UPnP-routed row carries the "<server>/…" form
// independent of the FS root count, and its lifecycle belongs solely to
// the upstream-ingest reconcile (the PR #370 "scanner spares routed rows"
// invariant). `WipeAllTracks` here would CASCADE-delete the entire
// upstream library + its cached enrichment (`tags_json` MBIDs), forcing a
// full re-ingest + re-enrich of every routed track — a severe,
// user-surprising side effect when a hybrid library (local roots + a
// Chord/MinimServer/… upstream) merely toggles its FS root count.
//
// Folder rows are filesystem-only (UPnP ingest never writes the `folders`
// table) AND their paths flip form with the root count, so ALL folder
// rows are wiped — the rescan rebuilds them. Spared UPnP tracks never
// carry variant or waveform sidecars (they're remote — there is no local
// file for the sox upscale/analysis pipelines to read), so listing every
// sidecar for removal can't orphan a spared row's cache. Same writer-lock
// + transaction + sidecar-cleanup contract as `WipeAllTracks`.
func (s *Store) WipeFilesystemTracks(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.wipeFilesystemTracksLocked(ctx)
}

// doomedFilesystemSidecars lists every sidecar a filesystem wipe will
// remove. The caller holds s.mu. Routed tracks have none.
func (s *Store) doomedFilesystemSidecars(ctx context.Context) ([]string, error) {
	doomed, err := s.listAllSidecars(ctx)
	if err != nil {
		return nil, err
	}
	return append(doomed, s.listWaveformSidecars(ctx, "1=1")...), nil
}

// wipeFilesystemTracksLocked is WipeFilesystemTracks under s.mu.
func (s *Store) wipeFilesystemTracksLocked(ctx context.Context) error {
	doomed, err := s.doomedFilesystemSidecars(ctx)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := deleteFilesystemRowsTx(ctx, tx, s.now().UnixNano()); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	noteRootFlipStage("wipe")
	removeSidecarFiles(doomed)
	return nil
}

// deleteFilesystemRowsTx deletes filesystem tracks and every folder
// row. Routed tracks stay. The caller holds s.mu and owns tx.
// NOT EXISTS anti-join, keyed on the upnp_track_routing primary key
// (source_path) so it stays index-backed even on a 15k-row upstream.
// NOT EXISTS over NOT IN: idiomatic and NULL-safe should a future
// schema change ever make source_path nullable (Gemini on PR #404).
// The coverage reset is WipeAllTracks's: the surviving routed rows
// keep serving, and everything filesystem-shaped is about to change
// form.
func deleteFilesystemRowsTx(ctx context.Context, tx *sql.Tx, nowNs int64) error {
	if err := resetDeletionJournalCoverageTx(ctx, tx, nowNs); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM tracks
		 WHERE NOT EXISTS (
			SELECT 1 FROM upnp_track_routing r WHERE r.source_path = tracks.path
		 )
	`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM folders`); err != nil {
		return err
	}
	// Playlist files are filesystem rows and their paths flip form with the
	// folders' (backlog B431); left, the rescan would serve each under both
	// forms until the old ones reached the missing-count threshold. The
	// index is incomplete until the rescan's pass has read them again.
	if _, err := tx.ExecContext(ctx, `DELETE FROM playlist_files`); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM scan_state WHERE k = ?`, playlistFilesCompleteKey)
	return err
}

// likeEscape prepares a literal string for LIKE pattern matching. Escapes
// "%", "_", and "\" with a leading backslash. Caller must use
// `ESCAPE '\'` in the SQL.
func likeEscape(s string) string {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '%', '_', '\\':
			out = append(out, '\\')
		}
		out = append(out, s[i])
	}
	return string(out)
}

// subtreeRangeBase reduces `prefix` to the slash-free base that the
// subtree byte-range bounds are built from, and reports whether the
// query should be scoped at all.
//
// Callers pair it with the clause
//
//	<col> COLLATE BINARY >= ? || '/' AND <col> COLLATE BINARY < ? || '0'
//
// binding the returned base TWICE. The clause is written out at each
// call site rather than assembled here: concatenating SQL reads as an
// injection risk to a reviewer and to SonarCloud's go:S2077 alike, even
// when every fragment is a compile-time literal.
//
// **This replaced a LIKE-pattern builder, and that is the point.**
// SQLite's default LIKE folds ASCII case (nothing sets
// case_sensitive_like — see the store's DSN, storeURI), so every one of these
// helpers silently covered case-twin sibling directories. On the write
// in this family — ResetEnrichedMissesUnderPrefix, one of the few
// sanctioned `enriched_at` writers — that meant re-queueing tracks in a
// folder the operator never selected, sending real MB/CAA/Deezer
// traffic for it. The range form also rides the BINARY-collated `path`
// PRIMARY KEY, where `LIKE 'prefix/%'` forced a full table scan.
//
// It exists so the decide-after-trim rule is applied structurally
// rather than restated at each call site. Two failure modes it closes,
// both of which have shipped here before:
//
//   - The bounds append their own '/', so a caller's trailing slash
//     builds `>= 'Album//'` and matches NOTHING — a silently-empty
//     result, not an error. TrimRight (not TrimSuffix) so "Album//"
//     doesn't keep one slash and rebuild the same broken bound.
//   - A prefix that is empty ONCE TRIMMED means whole-library. Deciding
//     before the trim makes "//" mean "everything" to some helpers and
//     "nothing" to others.
//
// scoped=false means "no WHERE clause" — the caller must NOT bind the
// returned base in that case.
func subtreeRangeBase(prefix string) (base string, scoped bool) {
	base = strings.TrimRight(prefix, "/")
	if base == "" {
		return "", false
	}
	return base, true
}

// subtreeLikePattern is the case-FOLDING sibling of subtreeRangeBase,
// applying the identical trim and decide-after-trim rules.
//
// **Pick deliberately, and default to subtreeRangeBase.** Case-folding
// is the wrong answer for anything that writes, deletes, or decides a
// scope the walk will be compared against — a case-twin sibling
// directory is a DIFFERENT directory on a case-sensitive filesystem,
// and treating it as the same one is how rows and their on-disk
// sidecars got destroyed. This form remains only where matching
// case-insensitively is the deliberate intent:
//
//   - ListVariantsByPathPrefix, whose query is explicitly
//     `unicode_lower(source_path) LIKE unicode_lower(?)` so the variant
//     GC finds sidecars written under a differently-cased source path
//     (PR #477).
//   - ListTrackProjectionsUnderPrefix, a display-only projection that
//     also needs a match-everything fallback the range form can't
//     express in one static statement.
//
// **The ListVariantsByPathPrefix entry was justified by a caller that
// does not exist.** No GC calls it — `bridge upscale --gc` drives off
// AllVariants — and `grep` gives exactly one production caller for it and
// for its sibling ListVariantsForPath: the DELETE handler, which unlinks
// every row it is handed. `ops/engineering-log.md` repeats the same claim
// under a third name (ListVariantsUnderPrefix) that no longer exists
// either. The folding there is now the CANDIDATE GENERATOR only, with a
// case-exact acceptance in Go (acceptCaseExactVariants) — the fold is
// kept because unicode_lower also NFC-composes, which the delete needs
// and byte-exact SQL would lose.
//
// If you are adding a caller and cannot point at a reason case-folding
// is *wanted*, you want subtreeRangeBase.
func subtreeLikePattern(prefix string) (pattern string, scoped bool) {
	base, scoped := subtreeRangeBase(prefix)
	if !scoped {
		return "", false
	}
	return likeEscape(base) + `/%`, true
}

// TrackPaths returns every known track path (sorted), INCLUDING rows
// routed from a UPnP upstream. Used by the scanner's "remove tracks
// deleted from disk" pass.
//
// Including routed rows is load-bearing there and must stay: the
// deletion pass spares them by looking them up in the routed set, and
// it can only spare a row it was told to consider. Excluding them here
// would put every routed row outside the snapshot entirely — which is
// not "spared", it is invisible, and any future branch that reasons
// about the snapshot would silently do the wrong thing for 15k rows.
//
// Anything that wants "tracks that exist as files on this host" wants
// TrackPathsLocal instead.
func (s *Store) TrackPaths(ctx context.Context) ([]string, error) {
	return s.trackPaths(ctx, `SELECT path FROM tracks ORDER BY path ASC`)
}

// trackPathsIndexedAfterSQL is TrackPathsIndexedAfter's read: idx_tracks_indexed
// answers it, in its order (TestTrackPathsIndexedAfterReadsTheStampsIndex).
const trackPathsIndexedAfterSQL = `SELECT path, indexed_at FROM tracks WHERE indexed_at > ? ORDER BY indexed_at`

// TrackPathsIndexedAfter calls fn with the path and the indexed_at of every
// track row whose indexed_at is past after, in indexed_at order, INCLUDING
// suppressed duplicates and rows routed from a UPnP upstream, as TrackPaths
// lists them. The player's library resolver keeps its index of the tracks by
// their DLNA track id current with it (B470 PR 5a4) as a delta client of
// /v1/manifest keeps its library: every row a writer inserts or rewrites is
// stamped past every row stamped before its transaction (readNextDeltaStamp,
// in the writer's BEGIN IMMEDIATE), so a reader that has every row up to a
// stamp has every later one by asking past it. The rows of one commit share
// one stamp. It stops at fn's first error or at ctx's end, and returns it.
// Reads are un-mutexed (WAL).
func (s *Store) TrackPathsIndexedAfter(ctx context.Context, after int64, fn func(path string, indexedAt int64) error) error {
	rows, err := s.db.QueryContext(ctx, trackPathsIndexedAfterSQL, after)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var p string
		var at int64
		if err := rows.Scan(&p, &at); err != nil {
			return err
		}
		if err := fn(p, at); err != nil {
			return err
		}
	}
	return rows.Err()
}

// TrackPathsLocal returns every known FILESYSTEM track path (sorted) —
// TrackPaths minus anything routed from a UPnP upstream.
//
// Routed rows describe media on another device. They are real library
// entries and belong in the manifest, but they have no local file, so
// any caller that is going to resolve a path to something on disk gets
// a guaranteed miss for every one of them.
//
// The analysis sweep was that caller. On a hybrid library (89 local
// tracks, 15,283 routed from a Chord 2Go) each hourly sweep ran 15,283
// futile `ResolveChecked` calls and then reported the misses to the
// operator, so the Jobs page read `total 15372, missing 13553` beside a
// coverage block that correctly said `totalLocal 89`. The two numbers
// came from different queries with different ideas of what the library
// is; this is that anti-join, so they now agree by construction.
//
// The `NOT EXISTS` form (rather than `NOT IN`) matches
// AnalysisCoverage and the rest of the routed-exclusion sites: today
// `source_path` is the routing PK and non-null so the two are
// equivalent, but NOT EXISTS stays correct if that ever changes.
func (s *Store) TrackPathsLocal(ctx context.Context) ([]string, error) {
	return s.trackPaths(ctx, `
		SELECT t.path FROM tracks t
		WHERE NOT EXISTS (
			SELECT 1 FROM upnp_track_routing r WHERE r.source_path = t.path
		)
		ORDER BY t.path ASC`)
}

// trackPaths is the shared scan body for the two path enumerations
// above. Reads are un-mutexed (WAL handles concurrent readers).
func (s *Store) trackPaths(ctx context.Context, query string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// trackScopeBase reduces a scope directory to the slash-free prefix the
// byte-range bounds are built from, shared by TrackPathsUnder and
// FolderPathsUnder so the two can't drift on what "under relDir" means.
//
// The "/." test is deliberately on the two-character suffix, not on "."
// alone: relPath's multi-root whole-root sentinel is "<base>/.", but a
// real directory may legitimately END in a dot ("Artist/Album."), and
// trimming that would silently widen the scope to its parent.
//
// The trailing-slash trim mirrors CountTracksByPrefix's: the range
// appends its own '/', so a caller passing "Album/" would otherwise
// build `path >= 'Album//'` and match NOTHING — a silently-empty scope
// rather than an error. TrimRight, not TrimSuffix, so "Album//" can't
// keep one slash and rebuild the same broken bound.
func trackScopeBase(relDir string) string {
	if strings.HasSuffix(relDir, "/.") {
		relDir = strings.TrimSuffix(relDir, "/.")
	}
	return strings.TrimRight(relDir, "/")
}

// TrackPathsUnder returns every track path at or under relDir (sorted).
// relDir is in the library-relative forward-slash form used in storage.
//
// Three normalizations on relDir:
//   - "" or "." (single-root whole-library scope) returns every track,
//     matching TrackPaths.
//   - "<base>/." (multi-root whole-root sentinel; relPath form for an
//     fsnotify event on the root itself) returns every track under
//     "<base>/".
//   - otherwise the scope is everything under "<relDir>/".
//
// Tracks are files, never directories, so a track path can never equal
// relDir itself — only the descendant range is needed. (Contrast
// FolderPathsUnder, which must also match the directory's own row.)
//
// Byte-range, NOT `LIKE`. This is the SCOPE SNAPSHOT for ScanSubtree's
// bounded deletion pass, and SQLite's default LIKE folds ASCII case
// (nothing sets case_sensitive_like). On a case-sensitive filesystem
// `Artist/Album` and `Artist/album` are two distinct real directories,
// so scanning one pulled the OTHER's rows into the snapshot. They are
// then absent from `seen` — and `caseOnlyRenames` fold-matches them to
// a path that WAS seen, so the pass reaped them outright, bypassing the
// missing_count debounce entirely.
//
// A fold match is a candidate the deletion pass reaps only when this
// pass backs the seen spelling. That reap is sound when
// the snapshot holds a file the walk enumerated: true for a full Scan,
// false here the moment the snapshot is broader than the walk. Keeping
// this query case-exact is what keeps a case-twin out of the snapshot —
// the deletion pass cannot spare a row it was never told to consider.
//
// Used by ScanSubtree's bounded deletion pass.
func (s *Store) TrackPathsUnder(ctx context.Context, relDir string) ([]string, error) {
	if relDir == "" || relDir == "." {
		return s.TrackPaths(ctx)
	}
	base := trackScopeBase(relDir)
	if base == "" {
		// Only reachable from a malformed sentinel ("/."), which relPath
		// never produces. Whole-library scope matches the ""/"." branch.
		return s.TrackPaths(ctx)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT path FROM tracks
		  WHERE path COLLATE BINARY >= ? || '/'
		    AND path COLLATE BINARY < ? || '0'
		  ORDER BY path ASC`,
		base, base,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ----- folders -----

// UpsertFolder records a folder's mtime so the scanner can skip unchanged
// subtrees.
//
// A folder that has a row is updated by a statement of its own, so that the
// INSERT is reached, and UnmarkedWrites moved, by a new folder alone.
//
// Holds `s.mu` per the writer contract on Store.
func (s *Store) UpsertFolder(ctx context.Context, f *Folder) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.ExecContext(ctx, `UPDATE folders SET mtime_ns = ?, missing_count = 0 WHERE path = ?`,
		f.ModTime.UnixNano(), f.Path)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n > 0 {
		return nil
	}
	res, err = s.db.ExecContext(ctx, `
		INSERT INTO folders(path, mtime_ns) VALUES (?, ?)
		ON CONFLICT(path) DO UPDATE SET
			mtime_ns      = excluded.mtime_ns,
			-- Same unconditional reset on confirm as UpsertTrack —
			-- see migration v5 + UpsertTrack docblock for the
			-- rationale (silent-empty-enumeration grace period).
			missing_count = 0
	`, f.Path, f.ModTime.UnixNano())
	s.noteUnmarked(res, err)
	return err
}

// FolderMTime returns the stored mtime for a folder path, or the zero time
// if absent.
func (s *Store) FolderMTime(ctx context.Context, path string) (time.Time, error) {
	var ns int64
	err := s.db.QueryRowContext(ctx, `SELECT mtime_ns FROM folders WHERE path = ?`, path).Scan(&ns)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(0, ns), nil
}

// ListFolders returns every folder record (sorted).
func (s *Store) ListFolders(ctx context.Context) ([]Folder, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT path, mtime_ns FROM folders ORDER BY path ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Folder{}
	for rows.Next() {
		var p string
		var ns int64
		if err := rows.Scan(&p, &ns); err != nil {
			return nil, err
		}
		out = append(out, Folder{Path: p, ModTime: time.Unix(0, ns).UTC()})
	}
	return out, rows.Err()
}

// FolderPaths returns every known folder path (sorted). Folder
// analogue of TrackPaths — used by the scanner's orphan-folder
// deletion pass to enumerate the "before" snapshot. Distinct from
// ListFolders, which projects (path, mtime) tuples and is the right
// shape for callers that need both fields.
func (s *Store) FolderPaths(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT path FROM folders ORDER BY path ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// FolderPathsUnder returns every folder path at or under relDir
// (sorted), INCLUDING relDir itself when a row for it exists.
// relDir is in the library-relative forward-slash form used in storage.
//
// Same normalizations as TrackPathsUnder, via the shared
// trackScopeBase. Unlike tracks (which are always files), the row for
// relDir itself is a real folder row the scanner upserted on its
// previous walk, so the match must include it — otherwise a "directory
// was renamed in place" event would leave the original folder row
// behind.
//
// **The `path = ?` term is load-bearing and must survive any future
// rewrite of this query.** It is the only thing that matches the
// directory's own row (and, in multi-root mode, the "<base>/."
// whole-root sentinel the walker upserts); the range covers strictly
// descendants. Drop it and folder rows stop being reaped on rename.
//
// Byte-range for the descendant half, for the same reason as
// TrackPathsUnder: SQLite's default LIKE folds ASCII case, so a
// case-twin sibling directory's rows were being pulled into a scope
// the walk never visits. See that function's docblock for what the
// deletion pass then does with them.
//
// Used by ScanSubtree's bounded deletion pass.
func (s *Store) FolderPathsUnder(ctx context.Context, relDir string) ([]string, error) {
	if relDir == "" || relDir == "." {
		return s.FolderPaths(ctx)
	}
	base := trackScopeBase(relDir)
	if base == "" {
		return s.FolderPaths(ctx)
	}
	// relDir (not base) on the exact-match arm: for the multi-root
	// sentinel the stored row IS "<base>/.", so matching `base` would
	// miss it.
	rows, err := s.db.QueryContext(ctx,
		`SELECT path FROM folders
		  WHERE path = ?
		     OR (path COLLATE BINARY >= ? || '/' AND path COLLATE BINARY < ? || '0')
		  ORDER BY path ASC`,
		relDir, base, base,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// DeleteFolder removes a single folder row by exact path. Missing
// rows are not an error — same idempotent contract as DeleteTrack
// for the scanner's deletion pass, which iterates over a snapshot
// that may have raced with an out-of-process delete (admin "remove
// library root" path).
//
// Folders carry no children in the schema (track_variants references
// tracks, not folders), so this is a single DELETE with no cascade.
//
// Holds `s.mu` per the writer contract on Store.
func (s *Store) DeleteFolder(ctx context.Context, path string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.ExecContext(ctx, `DELETE FROM folders WHERE path = ?`, path)
	s.noteUnmarked(res, err)
	return err
}

// thresholdReapBatchWhereSQL and thresholdReapOneWhereSQL are the row
// predicates the two arms of IncrementMissingTracksAndDeleteAtThreshold
// reap by.
//
// They are consts because the DELETE is not their only consumer: the
// sidecar enumeration immediately above each DELETE must select EXACTLY
// the same rows, or the unlink set and the row set diverge — the failure
// DeleteTracksByPrefix states as "these two MUST agree". Written out at
// both consumers rather than assembled per call site;
// TestThresholdReapPredicatesAreShared pins that neither drifts.
//
// Bind ORDER is part of the contract and differs between them:
// batch takes (threshold, missingBlob); one takes (path, threshold).
const thresholdReapBatchWhereSQL = `missing_count >= ?
			   AND path IN (SELECT value FROM json_each(?))
			   AND path NOT IN (SELECT source_path FROM upnp_track_routing)`

const thresholdReapOneWhereSQL = `path = ?
			   AND missing_count >= ?
			   AND path NOT IN (SELECT source_path FROM upnp_track_routing)`

// The four statements below are derived from those predicates at COMPILE
// time (const + const is a const), so the reap's DELETE and its sidecar
// enumeration are the same rows by construction. Building them as consts
// rather than concatenating a `where` parameter at call time is also what
// keeps SonarCloud go:S2077 quiet — the `trackFeatureSelect` convention;
// a runtime `+where+` reads as an assembled query even though every value
// still flows through placeholders.
const (
	deleteTracksAtThresholdBatchSQL = `DELETE FROM tracks WHERE ` + thresholdReapBatchWhereSQL
	deleteTracksAtThresholdOneSQL   = `DELETE FROM tracks WHERE ` + thresholdReapOneWhereSQL

	reapVariantSidecarsBatchSQL = `SELECT sidecar_path FROM track_variants
		  WHERE source_path IN (SELECT path FROM tracks WHERE ` + thresholdReapBatchWhereSQL + `)`
	reapVariantSidecarsOneSQL = `SELECT sidecar_path FROM track_variants
		  WHERE source_path IN (SELECT path FROM tracks WHERE ` + thresholdReapOneWhereSQL + `)`

	reapWaveformWhereBatchSQL = `source_path IN (SELECT path FROM tracks WHERE ` + thresholdReapBatchWhereSQL + `)`
	reapWaveformWhereOneSQL   = `source_path IN (SELECT path FROM tracks WHERE ` + thresholdReapOneWhereSQL + `)`
)

// deleteByPrefixWhereSQL is DeleteTracksByPrefix's byte-range predicate,
// shared (const + const) with its journal INSERT in deletion_journal.go —
// the enumeration, the tombstones and the DELETE must agree on the row
// set (the thresholdReap convention). Binds: (base, base).
const deleteByPrefixWhereSQL = `path COLLATE BINARY >= ? || '/' AND path COLLATE BINARY < ? || '0'`

const deleteTracksByPrefixSQL = `DELETE FROM tracks WHERE ` + deleteByPrefixWhereSQL

// clearMissingTracksWhereSQL is ClearMissingCounts' track predicate,
// shared with its journal INSERT the same way.
const clearMissingTracksWhereSQL = `missing_count > 0
		   AND NOT EXISTS (
			SELECT 1 FROM upnp_track_routing r WHERE r.source_path = tracks.path
		   )`

const clearMissingTracksDeleteSQL = `DELETE FROM tracks
		 WHERE ` + clearMissingTracksWhereSQL

// The two statements below list the rendition and waveform files of the
// rows clearMissingTracksDeleteSQL deletes. Both embed
// clearMissingTracksWhereSQL, so the unlink set and the row set are one
// predicate: a routed row is spared by both, and a filesystem row with
// missing_count > 0 loses its files with its row. dsd_peaks has no file;
// its rows leave by ON DELETE CASCADE.
const clearMissingVariantSidecarsSQL = `SELECT sidecar_path FROM track_variants
		 WHERE source_path IN (SELECT path FROM tracks WHERE ` + clearMissingTracksWhereSQL + `)`

const clearMissingWaveformWhereSQL = `source_path IN (SELECT path FROM tracks WHERE ` + clearMissingTracksWhereSQL + `)`

// doomedReapSidecarsTx enumerates the sidecar files owned by the rows
// `where` is about to delete, so the caller can unlink them after the
// commit. Reads run on `tx` so the whole enumerate-then-delete sequence
// stays on the transaction's single pinned connection (DeleteTracksBatch's
// contract — a pooled read here would check out a second connection inside
// the s.mu critical section).
//
// Variant enumeration is STRICT: a query failure or a truncated iterator
// aborts, and the caller's deferred Rollback un-does the increment before
// the CASCADE has run. Silently proceeding would delete rows whose files we
// failed to list — the exact orphan this exists to prevent. Waveform
// enumeration stays best-effort via listWaveformSidecarsTx (an orphan
// waveform is `bridge analyze --gc`'s problem and must never block a reap),
// matching DeleteTracksByPrefix.
//
// `variantQuery` / `waveformWhere` are the derived consts above — never
// caller text — and every value flows through `args` placeholders. They are
// passed in rather than concatenated here so both statements stay compile-time
// constants.
func (s *Store) doomedReapSidecarsTx(ctx context.Context, tx *sql.Tx, variantQuery, waveformWhere string, args ...any) ([]string, error) {
	rows, err := tx.QueryContext(ctx, variantQuery, args...)
	if err != nil {
		return nil, fmt.Errorf("manifest: threshold reap list variant sidecars: %w", err)
	}
	// Panic-safety net (the PrunePlaylistCoversExcept idiom). The explicit
	// Close below still runs FIRST and is load-bearing: a *sql.Tx pins ONE
	// connection, so these Rows must be closed before the waveform read runs
	// on the same tx — DeleteTracksBatch documents that contract. sql.Rows.Close
	// is idempotent, so the double-close is safe. Do NOT drop the explicit
	// Close in favour of this defer alone.
	defer rows.Close()
	var out []string
	for rows.Next() {
		var sp string
		if scanErr := rows.Scan(&sp); scanErr != nil {
			logger.Warn("threshold-reap: scan variant sidecar", "err", scanErr)
			continue
		}
		out = append(out, sp)
	}
	if iterErr := rows.Err(); iterErr != nil {
		return nil, fmt.Errorf("manifest: threshold reap iter variant sidecars: %w", iterErr)
	}
	rows.Close()
	out = append(out, s.listWaveformSidecarsTx(ctx, tx, waveformWhere, args...)...)
	return out, nil
}

// MissingTracksPass is what one pass of IncrementMissingTracks did.
type MissingTracksPass struct {
	// Deleted is the number of rows it deleted at the threshold.
	Deleted int64
	// NewlyMissing is the number of rows it counted missing for the first
	// time (missing_count 0 to 1). It is the duplicate election's input
	// (dupes.Row.Missing: a row the last scan did not find never wins its
	// group), so a scan that writes and deletes nothing still has to elect
	// again when it is not 0 (backlog B756 round 3).
	NewlyMissing int64
}

// IncrementMissingTracksAndDeleteAtThreshold is IncrementMissingTracks for a
// caller that needs only the number of rows it deleted.
func (s *Store) IncrementMissingTracksAndDeleteAtThreshold(ctx context.Context, missingPaths []string, threshold int) (int64, error) {
	pass, err := s.IncrementMissingTracks(ctx, missingPaths, threshold)
	return pass.Deleted, err
}

// IncrementMissingTracks bumps missing_count on every row whose path is in
// `missingPaths` AND atomically deletes any row whose new missing_count >=
// threshold. It returns the number of rows that were deleted, and the number
// it counted missing for the first time (MissingTracksPass).
//
// This is the operational core of the silent-empty-enumeration defence
// (see migration v5 doc). The scanner identifies tracks that were in
// the before-snapshot but NOT in the seen-set this pass AND whose
// subtree is NOT under an errorSubtree guard, and passes that list
// here at end-of-scan. Rows survive (threshold - 1) consecutive
// missing scans before being reaped; that grace period absorbs the
// transient-but-undetected failure modes (SMB re-auth flap, NFS
// brownout, libsmb2 timeout returning an empty Readdir) that
// errorSubtrees can't catch because no error surfaced to fire it.
//
// **Sidecar cleanup: this path DOES proactively remove on-disk sidecar
// files**, via doomedReapSidecarsTx before each DELETE plus one
// removeSidecarFiles after the commit — the same two-step every sibling
// deletion path uses. CASCADE takes the `track_variants` /
// `track_analysis` rows with the parent, so an unenumerated file is
// unreachable by path from that moment on.
//
// PR #193 originally skipped it as a deliberate trade-off: "an N-row
// SELECT + Stat-cluster per scan … measured to be the dominant scanner
// cost on a 50k-track library". That was reversed in the 2026-08-19
// review after each premise turned out not to hold for the SET-SCOPED
// form the siblings use (the reasoning fit `DeleteTrack`-in-a-loop, one
// SELECT per row):
//
//   - It is not "per scan". The `len(missingPaths) == 0` early return
//     means a stable library never reaches the enumeration at all.
//   - When it does run it is cheaper than the per-path
//     `UPDATE … WHERE path = ?` loop that immediately precedes it, and
//     index-backed via `PRIMARY KEY (source_path, variant_id)` /
//     `idx_track_variants_source_path`.
//   - Nothing stats: `removeSidecarFiles` calls `os.Remove` directly.
//
// The magnitude also changed: auto-optimize (2026-08-17) pre-generates
// variants library-wide, so the accepted leak grew from a
// manually-upscaled subset to potentially every track — while the
// forward orphan sweeper that was the stated mitigation remains
// opt-in and off by default.
//
// `bridge upscale --gc` / `bridge analyze --gc` remain the recovery
// path for orphans stranded on disk BEFORE this shipped; they are no
// longer the routine reclamation mechanism.
//
// Both the increment and the delete happen in a single SQLite
// transaction so a crash between them can't leave the counter
// half-bumped — re-run on next scan would re-increment from the
// same starting value, accelerating the eventual delete by one
// scan. (The opposite ordering — delete-then-bump — would risk
// deleting a row whose counter increment had committed but whose
// matching upsert reset was still pending in a parallel writer.)
//
// `threshold` MUST be >= 1. Callers using the YAML default of 3
// preserve the legacy immediate-delete behaviour when set to 1.
//
// Holds `s.mu` per the writer contract on Store.
func (s *Store) IncrementMissingTracks(ctx context.Context, missingPaths []string, threshold int) (MissingTracksPass, error) {
	if len(missingPaths) == 0 || threshold < 1 {
		return MissingTracksPass{}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return MissingTracksPass{}, err
	}
	defer tx.Rollback()
	// RETURNING the new count tells a row counted missing for the first time
	// (1) from one already missing.
	stmt, err := tx.PrepareContext(ctx, `UPDATE tracks SET missing_count = missing_count + 1 WHERE path = ? RETURNING missing_count`)
	if err != nil {
		return MissingTracksPass{}, err
	}
	defer stmt.Close()
	var newlyMissing int64
	for _, p := range missingPaths {
		// QueryRowContext (not QueryRow) so a cancelled / timed-out scan
		// stops the per-row loop instead of running to completion ctx-blind.
		var count int64
		err := stmt.QueryRowContext(ctx, p).Scan(&count)
		// Diagnostic: a missingPaths entry that doesn't match any
		// row is a scanner / store-state desync. Pre-fix the
		// silent `_` discard would mask a path-shape drift
		// (e.g. trailing slash mismatch, case-fold drift after
		// schema migration) — every miss-increment would no-op
		// and `IncrementMissingFoldersAndDelete` would never
		// fire its deletion path. Log at warn (the bridge is
		// still functional; this is operator-actionable
		// detection of a real bug upstream).
		if errors.Is(err, sql.ErrNoRows) {
			logger.Warn("IncrementMissingTracks: missing path did not match any row",
				"path", p,
			)
			continue
		}
		if err != nil {
			return MissingTracksPass{}, err
		}
		if count == 1 {
			newlyMissing++
		}
	}
	// The delete is SCOPED to the paths this pass actually observed
	// missing, not to every row that happens to sit at the threshold.
	//
	// The scanner has already withheld anything under an errored
	// subtree from `missingPaths` (isUnderErroredSubtree), so scoping
	// makes that guard cover the SQL too. Unscoped it did not: a row
	// already at or above the threshold is reaped by a bare
	// `missing_count >= ?` even on a pass that never looked at it —
	// which is exactly a pass where its subtree errored. The route in
	// is lowering DeleteAfterMissingScans, since rows parked below the
	// old threshold are instantly at-or-above the new one and the very
	// next scan sweeps them whether or not it could see them.
	//
	// This generalises the rule the deletion pass already follows and
	// that has regressed twice (#549, #568): "we could not see this
	// path" must dominate every "…but it looks reapable"
	// classification. A bare threshold predicate is that same mistake
	// expressed in SQL instead of Go.
	//
	// Nothing is stranded by scoping. A genuinely-absent row is in the
	// next scan's `missingPaths`, gets incremented, and is reaped in
	// that pass — at most one scan later than before, and only ever
	// after a pass that actually observed it.
	//
	// The set travels as ONE bound JSON array consumed by json_each
	// (the ResetEnrichedByArtistMBIDs idiom): a single static statement
	// with no placeholder construction and no bind-ceiling chunking,
	// which matters here because a whole-root outage can put tens of
	// thousands of paths in this list.
	//
	// The routed exclusion stays as defense-in-depth behind the
	// scanner-side one (see UPnPRoutedSourcePaths): rows that pre-date
	// that exclusion may carry stale increments, and no caller may ever
	// threshold-delete a routed row — its lifecycle is the ingest's
	// last_seen_at reap, which has its own offline / truncated-walk
	// protections.
	// A path that isn't valid UTF-8 can't travel through the JSON array
	// at all, so it takes a per-path fallback below. See
	// splitIllFormedUTF8Paths: encoding/json substitutes U+FFFD and
	// reports no error, so such a path re-emerges from json_each as a
	// DIFFERENT string and `path IN (…)` never matches the row. The
	// per-row increment above binds each path directly, so it DOES
	// match — missing_count climbs, the "did not match any row"
	// diagnostic stays quiet, and the row is simply never reaped:
	// a phantom track in /v1/manifest forever, permanently inflating
	// PendingDeletions, with no log line.
	//
	// The fallback is a loop over just those paths rather than moving
	// the whole DELETE per-path, because the JSON array is a deliberate
	// choice (one static statement, no placeholder construction, no
	// bind-ceiling chunking) for the whole-root-outage case that puts
	// tens of thousands of paths in this list, and ill-formed names are
	// rare. It carries BOTH of the batch form's guards — the threshold
	// AND the routed anti-join, which no caller may ever bypass.
	valid, illFormed := splitIllFormedUTF8Paths(missingPaths)
	var deleted int64
	var doomedSidecars []string
	if len(valid) > 0 {
		missingBlob, err := json.Marshal(valid)
		if err != nil {
			return MissingTracksPass{}, err
		}
		// Enumerate the doomed rows' sidecars BEFORE the DELETE — the
		// CASCADE takes the track_variants / track_analysis rows with the
		// parent, and the on-disk files are then unreachable by path.
		// Same predicate, same binds; see thresholdReapBatchWhereSQL.
		sc, err := s.doomedReapSidecarsTx(ctx, tx, reapVariantSidecarsBatchSQL, reapWaveformWhereBatchSQL, threshold, string(missingBlob))
		if err != nil {
			return MissingTracksPass{}, err
		}
		doomedSidecars = append(doomedSidecars, sc...)
		// Journal the doomed paths BEFORE the DELETE, same predicate +
		// binds, same transaction (deletion_journal.go) — delta clients
		// learn about the reap on their next sync.
		if _, err := tx.ExecContext(ctx, journalThresholdReapBatchSQL,
			s.now().UnixNano(), threshold, string(missingBlob)); err != nil {
			return MissingTracksPass{}, err
		}
		res, err := tx.ExecContext(ctx, deleteTracksAtThresholdBatchSQL, threshold, string(missingBlob))
		if err != nil {
			return MissingTracksPass{}, err
		}
		n, raErr := res.RowsAffected()
		if raErr != nil {
			// The DELETE ran; only the count read failed (modernc/sqlite
			// permits it though it shouldn't in practice). Surface it rather
			// than silently returning a 0 the scanner logs as an undercount,
			// and still commit the reap. Matches RecoverInterruptedBatches.
			logger.Warn("IncrementMissingTracks: RowsAffected after threshold delete failed", "err", raErr)
		}
		deleted += n
	}
	if len(illFormed) > 0 {
		delStmt, err := tx.PrepareContext(ctx, deleteTracksAtThresholdOneSQL)
		if err != nil {
			return MissingTracksPass{}, err
		}
		defer delStmt.Close()
		for _, p := range illFormed {
			// Per-path enumeration, mirroring the batch arm above. These
			// paths can't ride the JSON array (see splitIllFormedUTF8Paths),
			// so they can't ride its sidecar query either — without this
			// they would be the one reaped population whose sidecars leak.
			sc, err := s.doomedReapSidecarsTx(ctx, tx, reapVariantSidecarsOneSQL, reapWaveformWhereOneSQL, p, threshold)
			if err != nil {
				return MissingTracksPass{}, err
			}
			doomedSidecars = append(doomedSidecars, sc...)
			// Journal (same predicate + binds as the DELETE below). The
			// ill-formed path binds raw — the journal SELECT pulls it
			// from `tracks` directly, no JSON array involved.
			if _, err := tx.ExecContext(ctx, journalThresholdReapOneSQL,
				s.now().UnixNano(), p, threshold); err != nil {
				return MissingTracksPass{}, err
			}
			res, err := delStmt.ExecContext(ctx, p, threshold)
			if err != nil {
				return MissingTracksPass{}, err
			}
			// n is 0 when raErr is non-nil, so the accumulation is
			// the same undercount-and-commit policy as the batch arm.
			n, raErr := res.RowsAffected()
			if raErr != nil {
				logger.Warn("IncrementMissingTracks: RowsAffected after ill-formed-path delete failed",
					"err", raErr)
			}
			deleted += n
		}
	}
	if err := tx.Commit(); err != nil {
		return MissingTracksPass{}, err
	}
	// Files unlinked once, after the single commit and still UNDER s.mu —
	// the SELECT-sidecars → DELETE-rows → os.Remove-files sequence is
	// atomic per the writer contract (DeleteTracksBatch's rationale:
	// releasing the lock first would let a concurrent UpsertVariant
	// resurrect a row pointing at a content-hashed file we're removing).
	removeSidecarFiles(doomedSidecars)
	if deleted > 0 {
		s.noteLibrary(ctx)
	}
	return MissingTracksPass{Deleted: deleted, NewlyMissing: newlyMissing}, nil
}

// IncrementMissingFoldersAndDeleteAtThreshold is the folders-table sibling
// of IncrementMissingTracksAndDeleteAtThreshold. Same contract, same
// rationale — phantom directories from transient mount failures must
// NOT linger in the folder listing surface across N consecutive scans
// that didn't see them either.
//
// Holds `s.mu` per the writer contract on Store.
func (s *Store) IncrementMissingFoldersAndDeleteAtThreshold(ctx context.Context, missingPaths []string, threshold int) (int64, error) {
	if len(missingPaths) == 0 || threshold < 1 {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, `UPDATE folders SET missing_count = missing_count + 1 WHERE path = ?`)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()
	for _, p := range missingPaths {
		// ExecContext (not Exec) so a cancelled / timed-out scan stops
		// the per-row loop instead of running to completion ctx-blind.
		res, err := stmt.ExecContext(ctx, p)
		if err != nil {
			return 0, err
		}
		// Mirror IncrementMissingTracks: a zero-rows-affected
		// here points at the same path-shape drift bug. Same
		// warn-and-continue policy.
		if affected, raErr := res.RowsAffected(); raErr == nil && affected == 0 {
			logger.Warn("IncrementMissingFolders: missing path did not match any row",
				"path", p,
			)
		}
	}
	// Scoped to this pass's observed-missing set for the reason spelled
	// out on the tracks twin: unscoped, a bare `missing_count >= ?`
	// reaps rows on a pass that never looked at them, which is exactly
	// the pass where their subtree errored. Folders had NO exclusion of
	// any kind here — not even the routed anti-join its sibling
	// carries — so it was the weaker of the two.
	//
	// Folders are filesystem-only (UPnP ingest never writes this
	// table), so there is deliberately no routing anti-join to mirror.
	//
	// Same ill-formed-UTF-8 split as the tracks twin, and for the same
	// reason: json.Marshal substitutes U+FFFD without erroring, so such
	// a path can never match `json_each`'s value and the folder row
	// lingers in the listing surface forever. A directory name is an
	// arbitrary byte string on Linux exactly as a filename is; the
	// fallback carries the threshold guard, which is the only guard
	// this twin has.
	valid, illFormed := splitIllFormedUTF8Paths(missingPaths)
	var deleted int64
	gone := false
	if len(valid) > 0 {
		missingBlob, err := json.Marshal(valid)
		if err != nil {
			return 0, err
		}
		res, err := tx.ExecContext(ctx, `
			DELETE FROM folders
			 WHERE missing_count >= ?
			   AND path IN (SELECT value FROM json_each(?))
		`, threshold, string(missingBlob))
		if err != nil {
			return 0, err
		}
		n, raErr := res.RowsAffected()
		if raErr != nil {
			// See IncrementMissingTracks: surface the count-read failure
			// rather than logging a silent 0-row undercount, still commit.
			logger.Warn("IncrementMissingFolders: RowsAffected after threshold delete failed", "err", raErr)
		}
		gone = rowsChanged(res)
		deleted += n
	}
	if len(illFormed) > 0 {
		delStmt, err := tx.PrepareContext(ctx, `
			DELETE FROM folders
			 WHERE path = ?
			   AND missing_count >= ?
		`)
		if err != nil {
			return 0, err
		}
		defer delStmt.Close()
		for _, p := range illFormed {
			res, err := delStmt.ExecContext(ctx, p, threshold)
			if err != nil {
				return 0, err
			}
			n, raErr := res.RowsAffected()
			if raErr != nil {
				logger.Warn("IncrementMissingFolders: RowsAffected after ill-formed-path delete failed",
					"err", raErr)
			}
			gone = gone || rowsChanged(res)
			deleted += n
		}
	}
	err = tx.Commit()
	if gone {
		s.unmarkedWrites.Add(1)
	}
	if err != nil {
		return 0, err
	}
	return deleted, nil
}

// splitIllFormedUTF8Paths partitions paths into those that survive a
// json.Marshal round-trip and those that do not. Shared by both
// threshold-delete twins above.
//
// encoding/json replaces every ill-formed UTF-8 byte with U+FFFD and
// returns no error, so such a path comes back out of json_each as a
// different string than the one stored in the `path` PRIMARY KEY. These
// rows genuinely exist: on Linux a filename is an arbitrary byte
// string, nothing between filepath.WalkDir and UpsertTrackBatch
// validates it, and SQLite does not validate TEXT either — the
// utf8.ValidString fallback in sqlfunc.go's NFCCompose is in the
// codebase for the same reason.
//
// Callers must route `illFormed` through a per-path bound predicate
// (`path = ?`), which matches because the driver binds the raw bytes.
//
// The common case allocates nothing: when every path is well-formed the
// input slice is returned as-is and illFormed is nil. The caller's
// slice is never mutated — an in-place `paths[:0]` filter would clobber
// the scanner's own slice, which it still holds and logs from.
func splitIllFormedUTF8Paths(paths []string) (valid, illFormed []string) {
	first := -1
	for i, p := range paths {
		if !utf8.ValidString(p) {
			first = i
			break
		}
	}
	if first < 0 {
		return paths, nil
	}
	valid = make([]string, 0, len(paths)-1)
	valid = append(valid, paths[:first]...)
	illFormed = append(illFormed, paths[first])
	for _, p := range paths[first+1:] {
		if utf8.ValidString(p) {
			valid = append(valid, p)
		} else {
			illFormed = append(illFormed, p)
		}
	}
	return valid, illFormed
}

// PendingDeletions returns the total count of rows across `tracks` and
// `folders` that have a non-zero missing_count but haven't yet hit the
// delete threshold: of the tracks, view's (format_view.go), as the rows
// its manifest lists (round 2 of backlog B489, Claude's review: a count of
// the rows a view is never served reached it), and every folder, as its
// folders block lists every folder. Exposed for the /v1/health ScanState
// surface. Two filtered COUNT(*) scans — there is NO dedicated
// missing_count index, so the `missing_count > 0` predicate is a table
// scan; the /v1/health caller TTL-caches the result per view
// (healthCountsCache) so an unauthenticated flood can't run these per
// request. Nil-safe under closed Store (returns 0, nil).
func (s *Store) PendingDeletions(ctx context.Context, view formatgate.Set) (int64, error) {
	if s == nil || s.db == nil {
		return 0, nil
	}
	var tracks, folders int64
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tracks WHERE missing_count > 0 AND `+formatViewSQL,
		formatViewArgs(view)...).Scan(&tracks); err != nil {
		return 0, err
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM folders WHERE missing_count > 0`).Scan(&folders); err != nil {
		return 0, err
	}
	return tracks + folders, nil
}

// ResetTrackMissingCount sets `missing_count = 0` on the row keyed by
// path. Used by the scanner's early-skip path (mtime+size unchanged →
// no extract → no upsert) so a track that was previously marked missing
// still has its counter reset when it reappears unchanged. Without this,
// the unconditional reset in UpsertTrack only fires on the slow path,
// and a flap-then-restore on a long-stable library leaves the counter
// stuck — eventually crossing the threshold and reaping the still-on-
// disk row. Caught by Gemini bot review on PR #193.
//
// Cheap single-row UPDATE on the PRIMARY KEY index. Missing rows
// silently no-op (RowsAffected == 0). Holds `s.mu` per the writer
// contract on Store.
//
// cleared reports that the row was counted missing and is not now: the
// duplicate election's input changed (dupes.Row.Missing), so a scan that
// writes nothing else still has to elect again (backlog B756 round 3). A
// count the driver could not read reports cleared, since one election too
// many costs a pass and one too few leaves a copy hidden.
func (s *Store) ResetTrackMissingCount(ctx context.Context, path string) (cleared bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.ExecContext(ctx, `UPDATE tracks SET missing_count = 0 WHERE path = ? AND missing_count != 0`, path)
	if err != nil {
		return false, err
	}
	return rowsChanged(res), nil
}

// rowsChanged reports whether a statement changed a row, answering yes when
// the driver cannot say.
func rowsChanged(res sql.Result) bool {
	n, err := res.RowsAffected()
	return err != nil || n > 0
}

// ResetTrackMissingCountsUnder sets `missing_count = 0` on every row under
// the directory-shaped prefix base, by byte range (never LIKE, which would
// also match a case-twin sibling), after trimming its trailing slash. The
// scanner calls it for an SACD container the walk saw, whose virtual rows
// (`<container>/st/NN.dff`) no walk reaches: the container-seen branch of
// the deletion pass keeps them from being counted missing, and this is the
// reset ResetTrackMissingCount gives a plain file the skip gate sees
// (backlog B217). A missed reset made "missing on `threshold` consecutive
// scans" into "missing on `threshold` scans, ever", and deleted a
// container's rows while it was on disk.
//
// An empty base is an error, never the whole table. A no-op on rows
// already at 0. Holds `s.mu` per the writer contract on Store. cleared is
// ResetTrackMissingCount's.
func (s *Store) ResetTrackMissingCountsUnder(ctx context.Context, base string) (cleared bool, err error) {
	b, scoped := subtreeRangeBase(base)
	if !scoped {
		return false, errors.New("manifest: ResetTrackMissingCountsUnder needs a prefix")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.ExecContext(ctx, `UPDATE tracks SET missing_count = 0
		WHERE path COLLATE BINARY >= ? || '/' AND path COLLATE BINARY < ? || '0' AND missing_count != 0`, b, b)
	if err != nil {
		return false, err
	}
	return rowsChanged(res), nil
}

// ClearMissingCounts wipes all rows where missing_count > 0 in tracks,
// folders and playlist_files. Used by the `bridge manifest clear-missing`
// operator escape hatch — an operator who KNOWS a mount has been
// permanently removed and doesn't want to wait N scans for cleanup.
// Returns the total number of rows deleted across the three tables.
//
// UPnP-routed tracks are SPARED regardless of their missing_count — the
// tracks delete carries a NOT EXISTS anti-join against upnp_track_routing
// (the codebase-preferred anti-join form since PR #404 — idiomatic +
// NULL-safe; equivalent to the guard on IncrementMissingTracksAndDelete-
// AtThreshold, PR #370). Routed rows can hold stale increments from before
// the scanner-side missing-pass exclusion landed, and their lifecycle
// belongs solely to the ingest's last_seen_at reap — NO caller may
// threshold-delete a routed row. Without the guard this escape hatch
// would silently wipe a live UPnP upstream (and its cached tags_json
// enrichment) on an operator who ran clear-missing to purge an unrelated
// decommissioned filesystem mount. The folders delete needs no guard —
// folders are filesystem-only, never routed.
//
// Both deletes happen in one transaction so a crash mid-clear can't
// leave the operator with a partially-purged state — re-running the
// command picks up exactly the rows the prior attempt missed.
//
// The rendition and waveform files of those tracks are listed in the
// same transaction, from the same predicate, and removed after the
// commit. A file the remove cannot unlink is logged and left for the
// orphan sweep; that does not fail the command. dsd_peaks rows leave
// with the track and have no file of their own.
//
// Holds `s.mu` per the writer contract on Store.
func (s *Store) ClearMissingCounts(ctx context.Context) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	// List before the journal and the DELETE, on this transaction, so a
	// variant listing that fails aborts before the cascade and the files
	// stay with the rows. Waveforms are best-effort, as in the threshold
	// reap: a failed listing still deletes, and the orphan sweep sees
	// whatever file was left.
	doomed, err := s.doomedReapSidecarsTx(ctx, tx, clearMissingVariantSidecarsSQL, clearMissingWaveformWhereSQL)
	if err != nil {
		return 0, err
	}
	// Journal before the DELETE — same predicate via
	// clearMissingTracksWhereSQL, same tx.
	if _, err := tx.ExecContext(ctx, journalClearMissingSQL, s.now().UnixNano()); err != nil {
		return 0, err
	}
	tRes, err := tx.ExecContext(ctx, clearMissingTracksDeleteSQL)
	if err != nil {
		return 0, err
	}
	fRes, err := tx.ExecContext(ctx, `DELETE FROM folders WHERE missing_count > 0`)
	if err != nil {
		return 0, err
	}
	// Playlist files the scanner counts missing (backlog B431), with the
	// tracks and folders: the operator's "drop what is already gone".
	pRes, err := tx.ExecContext(ctx, `DELETE FROM playlist_files WHERE missing_count > 0`)
	if err != nil {
		return 0, err
	}
	// The DELETEs already ran in the tx; a count-read failure
	// (modernc/sqlite permits it, though it shouldn't in practice) must
	// not silently undercount the operator's cleared total — surface it
	// and still commit. Matches RecoverInterruptedBatches.
	tCount, tErr := tRes.RowsAffected()
	if tErr != nil {
		logger.Warn("ClearMissingCounts: RowsAffected for tracks delete failed", "err", tErr)
	}
	fCount, fErr := fRes.RowsAffected()
	if fErr != nil {
		logger.Warn("ClearMissingCounts: RowsAffected for folders delete failed", "err", fErr)
	}
	pCount, pErr := pRes.RowsAffected()
	if pErr != nil {
		logger.Warn("ClearMissingCounts: RowsAffected for playlist files delete failed", "err", pErr)
	}
	err = tx.Commit()
	s.noteUnmarked(fRes, err)
	if err != nil {
		return 0, err
	}
	// After the commit, as the threshold reap does. A remove that fails
	// is logged inside removeSidecarFiles and left for the orphan sweep;
	// it does not change this return.
	removeSidecarFiles(doomed)
	if tCount > 0 || pCount > 0 {
		s.noteLibrary(ctx)
	}
	return tCount + fCount + pCount, nil
}

// ----- scan_state -----

// SetScanState writes a key/value pair to the scan_state table.
//
// Holds `s.mu` per the writer contract on Store.
func (s *Store) SetScanState(ctx context.Context, key, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO scan_state(k, v) VALUES(?, ?)
		ON CONFLICT(k) DO UPDATE SET v = excluded.v
	`, key, value)
	return err
}

// GetScanState returns the value for key, or "" if missing.
func (s *Store) GetScanState(ctx context.Context, key string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT v FROM scan_state WHERE k = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// ----- upscale target settings (v1.3) -----

// scan_state keys carrying the operator-controlled upscale target.
// Stored as decimal strings; parsing happens at the boundary. Centralised
// constants so the seeder (cmd/bridge/main.go) and the reader can't
// drift on key naming.
const (
	UpscaleTargetRateKey = "upscale_target_hz"
	UpscaleTargetBitsKey = "upscale_target_bits"
)

// ErrUpscaleTargetUnset is returned by GetUpscaleTarget when neither
// scan_state row has been seeded. Callers (typically the coordinator
// at job-Submit time) should fall back to their config-derived default.
var ErrUpscaleTargetUnset = errors.New("upscale target not configured")

// GetUpscaleTarget returns the operator-chosen target rate (Hz) and
// bit depth (16 / 24 / 32) from scan_state. Returns ErrUpscaleTargetUnset
// if either key is missing — the coordinator should seed both with the
// `bridge.yaml` bootstrap defaults via SetUpscaleTarget at startup.
//
// Parse failures (non-numeric stored value) are surfaced as wrapped
// errors rather than silently falling back: a malformed value means
// either a buggy writer or DB corruption, and silently substituting a
// default would mask the bug.
func (s *Store) GetUpscaleTarget(ctx context.Context) (rateHz int, bits int, err error) {
	// Single query reads both keys in one round-trip — atomic vs a
	// concurrent SetUpscaleTarget that could otherwise commit
	// between two separate GetScanState calls and leave callers
	// with a mismatched (rate, bits) pair. Per CodeRabbit medium
	// on PR #199.
	rows, qerr := s.db.QueryContext(ctx,
		`SELECT k, v FROM scan_state WHERE k IN (?, ?)`,
		UpscaleTargetRateKey, UpscaleTargetBitsKey,
	)
	if qerr != nil {
		return 0, 0, fmt.Errorf("read upscale target: %w", qerr)
	}
	defer rows.Close()
	var rateStr, bitsStr string
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return 0, 0, fmt.Errorf("scan upscale target: %w", err)
		}
		switch k {
		case UpscaleTargetRateKey:
			rateStr = v
		case UpscaleTargetBitsKey:
			bitsStr = v
		}
	}
	if err := rows.Err(); err != nil {
		return 0, 0, fmt.Errorf("iter upscale target: %w", err)
	}
	if rateStr == "" || bitsStr == "" {
		return 0, 0, ErrUpscaleTargetUnset
	}
	r, err := strconv.Atoi(rateStr)
	if err != nil {
		return 0, 0, fmt.Errorf("parse %s=%q: %w", UpscaleTargetRateKey, rateStr, err)
	}
	b, err := strconv.Atoi(bitsStr)
	if err != nil {
		return 0, 0, fmt.Errorf("parse %s=%q: %w", UpscaleTargetBitsKey, bitsStr, err)
	}
	// Validate parsed values — a manually-edited scan_state row
	// (sqlite3 CLI session, leaked bug, etc.) could leak garbage
	// into callers. Defense-in-depth alongside the validate-on-
	// write contract in SetUpscaleTarget. Per CodeRabbit medium
	// on PR #199.
	if r <= 0 {
		return 0, 0, fmt.Errorf("invalid upscale target rate %d Hz in scan_state", r)
	}
	switch b {
	case 16, 24, 32:
	default:
		return 0, 0, fmt.Errorf("invalid upscale target bits %d in scan_state (want 16/24/32)", b)
	}
	return r, b, nil
}

// SetUpscaleTarget writes both keys atomically (single transaction so
// a reader after a partial-failure write never sees a mismatched
// rate/bits pair). Rate must be > 0, bits ∈ {16, 24, 32}; out-of-range
// values are rejected with a typed error before the write commits.
func (s *Store) SetUpscaleTarget(ctx context.Context, rateHz, bits int) error {
	if rateHz <= 0 {
		return fmt.Errorf("upscale target rate %d Hz: must be positive", rateHz)
	}
	switch bits {
	case 16, 24, 32:
	default:
		return fmt.Errorf("upscale target bits %d: must be 16, 24, or 32", bits)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // no-op after Commit
	const upsert = `
		INSERT INTO scan_state(k, v) VALUES(?, ?)
		ON CONFLICT(k) DO UPDATE SET v = excluded.v
	`
	if _, err := tx.ExecContext(ctx, upsert, UpscaleTargetRateKey, strconv.Itoa(rateHz)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, upsert, UpscaleTargetBitsKey, strconv.Itoa(bits)); err != nil {
		return err
	}
	if s.upscaleTargetBeforeCommit != nil {
		if err := s.upscaleTargetBeforeCommit(tx); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ----- upscale_batches CRUD (v1.3) -----

// UpscaleBatchRow is the on-disk record for one operator-initiated
// batch. Constructed by the coordinator at Submit time; updated as
// the pool drains the contained jobs. PR 3 introduces the full CRUD
// surface; PR 1 ships InsertUpscaleBatch + RecoverInterruptedBatches
// so the migration v6 schema is exercised end-to-end and bridge
// startup can clean up after a crash.
type UpscaleBatchRow struct {
	// ID is a UUID minted by the coordinator at Submit time. Stored
	// as the raw 16-byte BLOB; uuid.UUID's `[16]byte` underlying
	// type makes the conversion trivial at the SQL boundary.
	ID uuid.UUID
	// Path is the library-relative scope (folder, root, or empty for
	// whole-library). Normalisation is the caller's responsibility.
	Path string
	// TargetRate is the resolved output rate in Hz (e.g. 192000),
	// captured at Submit time. A mid-run change to the global setting
	// does not retroactively shift this batch.
	TargetRate int
	// TargetBits is the resolved output bit depth (16/24/32).
	TargetBits int
	// Kind is the batch's job family — "upscale" / "optimize" / "pcm"
	// (the transcode.JobKind wire values), migration v43. Pre-v43 rows
	// carry "" and are recognised by the (TargetRate=0, TargetBits=16)
	// sentinel the optimize submit used; readers keep that derivation
	// for them rather than rewriting history.
	Kind string
	// Status is one of 'pending','running','completed','failed',
	// 'cancelled','interrupted'. The CHECK constraint at the SQL
	// layer enforces the enum; an invalid value rejects the insert.
	Status string
	// Counters are bumped by the coordinator on each pool callback
	// (PR 3). PR 1 inserts them at zero or seed values.
	TotalFiles     int
	ProcessedFiles int
	FailedFiles    int
	// SkippedFiles counts tracks the projection saw but Submit /
	// SubmitOptimize did NOT enqueue (rate>target, bits>target,
	// rate==target && bits==target no-op, failed OptimizeEligible,
	// DSD, zero/missing rate-or-bits). Distinct from
	// `AlreadyCovered` (returned in SubmitResult but not persisted)
	// and from FailedFiles (per-job SoX failures during the run).
	// Writeable at insert time only — the Coordinator computes it
	// from the projection loop alongside the candidate list and
	// never updates it post-insert. v1.5 migration v9 added the
	// column; pre-migration rows carry 0.
	SkippedFiles int
	// Error holds redacted sox stderr / coordinator-side failure
	// reason. Empty on the happy path. Multi-line tolerated.
	Error string
	// CreatedAt / UpdatedAt are nanosecond Unix epochs.
	CreatedAt int64
	UpdatedAt int64
}

// InsertUpscaleBatch writes one row. Used by the coordinator at
// Submit time; also called directly from tests covering migration v6.
// The status value is validated against the SQL CHECK constraint by
// SQLite; an invalid string surfaces as a constraint failure.
//
// Holds s.mu per the writer contract.
func (s *Store) InsertUpscaleBatch(ctx context.Context, row UpscaleBatchRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO upscale_batches
			(id, path, target_rate, target_bits, status,
			 total_files, processed_files, failed_files,
			 error, created_at, updated_at, skipped_files, kind)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)
	`,
		row.ID[:], row.Path, row.TargetRate, row.TargetBits, row.Status,
		row.TotalFiles, row.ProcessedFiles, row.FailedFiles,
		row.Error, row.CreatedAt, row.UpdatedAt, row.SkippedFiles, row.Kind,
	)
	return err
}

// UpdateUpscaleBatchProgress writes the counter columns + status
// + error + updated_at on an existing row. Called from the
// coordinator's pool-callback path; the row is identified by
// row.ID. Idempotent on `id NOT FOUND` (returns nil with zero
// rows affected — the coordinator deliberately calls this against
// rows whose terminal status may have been written by a sibling
// path).
//
// Holds s.mu per the writer contract.
func (s *Store) UpdateUpscaleBatchProgress(ctx context.Context, row UpscaleBatchRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Guard: a non-terminal progress write must not resurrect a batch that has
	// already reached a terminal status (the cancel-vs-late-completion LWW race,
	// B3) — the persist runs outside c.mu, so a stale `running` snapshot could
	// otherwise land after a terminal write. The full terminal set is
	// completed/failed/cancelled/interrupted (see isTerminalStatus in batch.go);
	// 'interrupted' is stamped by boot recovery, so a straggler callback after a
	// crash/restart must not revive it either (Gemini PR #515 round 2).
	// `total_files` is written here as well as at INSERT, because the
	// coordinator SHRINKS it after the row exists: dropDedupedPath
	// decrements per candidate deduped against an in-flight job, and a
	// queue-full break sets it to the real enqueued count. Pre-fix no
	// UPDATE in the codebase touched the column at all, so every one of
	// those adjustments lived only in `liveBatches` and the persisted
	// row kept its pre-dedup total FOREVER — it never self-heals,
	// because the job-completion callbacks persist through this same
	// statement and the batch is dropped from liveBatches once
	// terminal. SSE (in-memory) rendered 7/7 while the admin Jobs page
	// and GET /v1/upscale/batches (both DB-backed) rendered 7/10.
	//
	// CASE WHEN, not a bare assignment: TotalFiles is monotonically
	// NON-INCREASING after INSERT (the only writers are the decrement
	// and the truncation set), so this makes a stale snapshot landing
	// out of order unable to regress the column. Same strict-monotonic
	// shape as the indexed_at writes in UpsertTrack / UpsertVariant.
	_, err := s.db.ExecContext(ctx, `
		UPDATE upscale_batches
		   SET status         = ?,
		       total_files    = CASE WHEN total_files > ? THEN ? ELSE total_files END,
		       processed_files = ?,
		       failed_files    = ?,
		       error          = ?,
		       updated_at     = ?
		 WHERE id = ?
		   AND status NOT IN ('completed', 'failed', 'cancelled', 'interrupted')
	`, row.Status, row.TotalFiles, row.TotalFiles,
		row.ProcessedFiles, row.FailedFiles, row.Error, row.UpdatedAt, row.ID[:])
	return err
}

// UpdateUpscaleBatchStatus is the narrow flavour of
// UpdateUpscaleBatchProgress for the cases that flip status + error +
// updated_at without touching the processed/failed counters. Used by
// `Coordinator.Cancel`, `transitionStatus`, and pending→running
// promotion at Submit.
//
// It DOES carry total_files, under the same monotonic guard as the
// progress form. The fully-deduped batch reaches its terminal status
// through here and nowhere else, so without this a re-submit that
// overlaps an in-flight batch entirely would persist `0/N` — the
// coordinator correctly shrinks the live row to 0, and the DB kept the
// original candidate count. Every caller routes through
// `transitionStatus`, which always builds its row copy from the live
// `liveBatches` entry, so the value is authoritative at each site.
func (s *Store) UpdateUpscaleBatchStatus(ctx context.Context, row UpscaleBatchRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Same terminal guard the progress form carries. transitionStatus
	// builds its row copy under Coordinator.mu but persists OUTSIDE it,
	// so two concurrent transitions (Submit's pending→running promotion
	// racing a Cancel) can land in the opposite order and let the
	// non-terminal write clobber the terminal one. Nothing corrects it
	// afterwards: the terminal transition removed the batch from
	// liveBatches, so no later callback revisits the row and it sits
	// `running` forever.
	//
	// Boot recovery's 'interrupted' stamp is a separate statement
	// (RecoverInterruptedBatches) and is unaffected. Blocking a
	// terminal→terminal write costs nothing either: transitionStatus
	// early-returns once the batch has left liveBatches, so the only
	// writes this rejects are the stale racing ones.
	_, err := s.db.ExecContext(ctx, `
		UPDATE upscale_batches
		   SET status      = ?,
		       total_files = CASE WHEN total_files > ? THEN ? ELSE total_files END,
		       error       = ?,
		       updated_at  = ?
		 WHERE id = ?
		   AND status NOT IN ('completed', 'failed', 'cancelled', 'interrupted')
	`, row.Status, row.TotalFiles, row.TotalFiles,
		row.Error, row.UpdatedAt, row.ID[:])
	return err
}

// ListUpscaleBatches returns up to `limit` rows ordered by
// created_at DESC. limit ≤ 0 falls back to a sensible default
// (100, matching the admin Jobs page's pagination). Used by the
// `/v1/upscale/batches` endpoint and the admin Jobs page.
func (s *Store) ListUpscaleBatches(ctx context.Context, limit int) ([]UpscaleBatchRow, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, path, target_rate, target_bits, status,
		       total_files, processed_files, failed_files,
		       COALESCE(error, ''), created_at, updated_at,
		       skipped_files, kind
		  FROM upscale_batches
		 ORDER BY created_at DESC
		 LIMIT ?
	`, limit)
	if err != nil {
		return nil, fmt.Errorf("list upscale batches: %w", err)
	}
	defer rows.Close()
	out := []UpscaleBatchRow{}
	for rows.Next() {
		var (
			row    UpscaleBatchRow
			idBlob []byte
		)
		if err := rows.Scan(
			&idBlob, &row.Path, &row.TargetRate, &row.TargetBits, &row.Status,
			&row.TotalFiles, &row.ProcessedFiles, &row.FailedFiles,
			&row.Error, &row.CreatedAt, &row.UpdatedAt,
			&row.SkippedFiles, &row.Kind,
		); err != nil {
			return nil, err
		}
		if len(idBlob) != 16 {
			return nil, fmt.Errorf("list upscale batches: id blob length %d, want 16", len(idBlob))
		}
		copy(row.ID[:], idBlob)
		out = append(out, row)
	}
	return out, rows.Err()
}

// RecoverInterruptedBatches transitions any `pending` or `running`
// batches to `interrupted` and is intended to run exactly once at
// bridge boot, BEFORE the coordinator accepts new submissions.
//
// Why this matters: a crash, `kill -9`, or scheduler-shutdown signal
// mid-batch leaves rows stuck in `running` forever. The admin Jobs
// page would render them as phantom in-flight batches and the
// coordinator's in-memory state (which is rebuilt empty at boot)
// could never resync. The transition gives the operator a
// deterministic "interrupted" status they can Retry from the Jobs
// page — `Coordinator.Submit` already filters tracks that have
// variants at the target, so retry picks up only the still-unfinished
// work.
//
// Returns the number of rows updated for observability (admin can log
// it). Idempotent — repeated calls are no-ops once all rows have
// terminal status.
//
// Holds s.mu per the writer contract.
func (s *Store) RecoverInterruptedBatches(ctx context.Context, nowUnixNS int64) (rowsAffected int64, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.ExecContext(ctx, `
		UPDATE upscale_batches
		   SET status = 'interrupted', updated_at = ?
		 WHERE status IN ('pending','running')
	`, nowUnixNS)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		// RowsAffected on modernc/sqlite shouldn't error in practice,
		// but the contract permits it. Treat as success-without-count
		// rather than fail the boot path.
		return 0, nil
	}
	return n, nil
}

// ----- Library Browse (v1.3 admin Library Inspector) -----

// Variant-kind prefix discriminators for `variant_id` LIKE filters.
// These MIRROR `transcode.VariantPrefixUpscaled` /
// `transcode.VariantPrefixOptimized` (transcode/transcode.go:87–88)
// and are duplicated here because the `manifest` package can't import
// `transcode` (would be circular — transcode imports manifest). The
// trailing `-` byte appended at LIKE-pattern construction time is
// defensive against any hypothetical `optimizedX-...` collision;
// current variant IDs always have `<prefix>-<schemaVersion>-…`
// shape so this is belt-and-braces, not load-bearing.
//
// **Version-agnostic** — match `upscaled-%` / `optimized-%`, NOT
// `upscaled-v2-%`. The transcode docblock at transcode.go:55–63
// explicitly preserves pre-v2 sidecars until `bridge upscale --gc`
// runs; filtering by `v2` would silently hide legacy v1 coverage
// from the inspector counters.
//
// Exported so admin / transcode callers pass these into
// `ListTrackProjectionsUnderPrefix(ctx, prefix, kind)` rather than
// repeating the literal "upscaled" / "optimized" string at every
// call site.
const (
	VariantKindPrefixUpscaled  = "upscaled"
	VariantKindPrefixOptimized = "optimized"
	// VariantKindPrefixOptimizedDSD is the DSD compact tier
	// (`optimized-dsd-v2-<44100|48000>-16`). It STARTS WITH
	// VariantKindPrefixOptimized on purpose: `LIKE 'optimized-%'` and
	// every `optimized-` prefix check — the coverage counters, the
	// sweeper's already-covered test, iOS routing — admit it unchanged.
	// It exists as its own constant for the sidecar-name regex, which
	// matches the whole `<prefix>-v<n>-<rate>-<bits>` segment.
	VariantKindPrefixOptimizedDSD = VariantKindPrefixOptimized + "-dsd"
	// VariantKindPrefixPCM is the DSD faithful tier
	// (`pcm-v2-<176400|192000>-24`): a NEW family, never "upscaled".
	VariantKindPrefixPCM = "pcm"
)

// DSDRenditionSchemaVersion mirrors transcode.DSDRenditionSchemaVersion for
// the SQL that must tell the CURRENT DSD renditions from superseded ones:
// the sweeper's coverage and the faithful tier's migration pass. This
// package cannot import transcode; transcode's
// TestManifestMirrorsTheDSDRenditionSchema keeps the two equal.
const DSDRenditionSchemaVersion = "v2"

// childFolderRollupSelect is the shared SELECT-projection block used
// by ListChildFolders + ListChildFoldersPage's `parent == ""` AND
// `parent != ""` branches. Extracted as a string constant so the
// 40-line correlated-subquery body isn't duplicated four times
// (was a SonarCloud duplication trip on PR #276 round 3).
//
// Caller appends the `FROM folders f WHERE …` clause + bind params.
// Result column order MUST stay in lockstep with the per-row
// `rows.Scan(&row.Path, &row.TrackCount, &row.UpscaledTrackCount,
// &row.OptimizedTrackCount, &row.TotalSizeBytes,
// &row.UpscaledSizeBytes, &row.OptimizedSizeBytes)` shape.
//
// **Variant counters / sizes split by `variant_id` prefix** — see
// VariantKindPrefix* docblock above for why the LIKE pattern is
// version-agnostic (`upscaled-%` matches both v1 legacy AND v2
// sidecars). **Range comparisons (not LIKE) on `f.path`** prevent
// LIKE-metacharacter collisions on folder names containing `_` or
// `%`; `0` (0x30) is the ASCII byte after `/` (0x2F) so the
// exclusive upper bound captures everything starting with
// "f.path/" and nothing past — index-friendly range scan against
// the existing PRIMARY KEY on tracks(path) / track_variants(source_path).
// Per Gemini medium on PR #200.
//
// **The two counts are tracks with a FRESH rendition of the kind**
// (backlog B100), the numerators of the bars whose denominators
// EligibleCountsForFolders draws beside them: the renditions of the kind
// under the folder whose stamp is the row's (renditionFreshSQL, through a
// JOIN to the row), counted once per track. The two sizes still sum every
// rendition, stale ones included, since their disk is real. Until B100
// the counts were the same `COUNT(DISTINCT tv.source_path)` with no JOIN
// and no freshness term.
//
// A JOIN over the folder's renditions rather than the per-track EXISTS
// the denominators compose (freshOptimizedSQL), on measurement: over
// 50,000 tracks and 45,000 renditions the root listing took 73 ms before
// B100, 111 ms this way and 138 ms through the EXISTS, which visits every
// track row in the folder instead of only its renditions.
const childFolderRollupSelect = `
	SELECT f.path,
	       (SELECT COUNT(*) FROM tracks t
	          WHERE t.path >= f.path || '/' AND t.path < f.path || '0') AS track_count,
	       (SELECT COUNT(DISTINCT tv.source_path) FROM track_variants tv
	          JOIN tracks t ON t.path = tv.source_path
	          WHERE tv.source_path >= f.path || '/' AND tv.source_path < f.path || '0'
	            AND tv.variant_id LIKE 'upscaled-%'
	            AND ` + renditionFreshSQL + `) AS upscaled_count,
	       (SELECT COUNT(DISTINCT tv.source_path) FROM track_variants tv
	          JOIN tracks t ON t.path = tv.source_path
	          WHERE tv.source_path >= f.path || '/' AND tv.source_path < f.path || '0'
	            AND tv.variant_id LIKE 'optimized-%'
	            AND ` + renditionFreshSQL + `) AS optimized_count,
	       (SELECT COALESCE(SUM(t.size), 0) FROM tracks t
	          WHERE t.path >= f.path || '/' AND t.path < f.path || '0') AS total_size,
	       (SELECT COALESCE(SUM(tv.size_bytes), 0) FROM track_variants tv
	          WHERE tv.source_path >= f.path || '/' AND tv.source_path < f.path || '0'
	            AND tv.variant_id LIKE 'upscaled-%') AS upscaled_size,
	       (SELECT COALESCE(SUM(tv.size_bytes), 0) FROM track_variants tv
	          WHERE tv.source_path >= f.path || '/' AND tv.source_path < f.path || '0'
	            AND tv.variant_id LIKE 'optimized-%') AS optimized_size`

// childTrackRowSelect mirrors childFolderRollupSelect for the
// per-track browse rows (ListChildTracks + ListChildTracksPage's
// two branches). Same dedup motivation. Result column order
// matches the `rows.Scan(&ct.Path, &ct.Size, &rate, &bits, &codec,
// &isDSDRaw, &upscaled, &optimized)` call site. The two flags are a
// FRESH rendition of the kind (backlog B100), the per-track twin of
// childFolderRollupSelect's counts.
const childTrackRowSelect = `
	SELECT t.path, t.size,
	       json_extract(t.tags_json, '$.sampleRate')    AS sample_rate,
	       json_extract(t.tags_json, '$.bitsPerSample') AS bits_per_sample,
	       json_extract(t.tags_json, '$.codec')         AS codec,
	       json_extract(t.tags_json, '$.isDSD')         AS is_dsd,
	       ` + freshUpscaledSQL + `  AS is_upscaled,
	       ` + freshOptimizedSQL + ` AS is_optimized`

// FolderRollup is the recursive aggregation under one path prefix:
// total tracks, tracks with a fresh variant (split by kind), sum of
// source sizes, sum of variant sizes (split by kind, every variant
// fresh or stale). Used by `RollupByPrefix` and embedded in
// `ChildFolderRollup` for browse rows.
//
// Sizes are int64 bytes; counts are int (a library plausibly past
// MaxInt32 tracks is implausible for the bridge's target deployment).
//
// **Per-kind split** (PR feat/library-inspector-tiles): variant
// counters and size totals were previously kind-agnostic (any
// `track_variants` row counted). Splitting by `variant_id` prefix
// (`upscaled-%` vs `optimized-%`) lets the Library Inspector render
// dual coverage bars per folder tile without an extra round-trip.
// The legacy field names `UpscaledTrackCount` / `UpscaledSizeBytes`
// are preserved (now scoped to upscale variants only); the new
// `Optimized*` fields surface the CarPlay-optimize variant counts.
type FolderRollup struct {
	TrackCount          int
	UpscaledTrackCount  int
	OptimizedTrackCount int
	TotalSizeBytes      int64
	UpscaledSizeBytes   int64
	OptimizedSizeBytes  int64
	// UpscaledStaleCount / OptimizedStaleCount are the tracks that hold a
	// variant of the kind and no FRESH one (backlog B100): out of the
	// *TrackCount numerators, work for a batch, still in the *SizeBytes
	// sums. They are what lets a panel say so and keep its Delete for
	// them. Only RollupByPrefix fills them; the per-folder browse rows
	// (childFolderRollupSelect) carry no stale count and leave both 0.
	UpscaledStaleCount  int
	OptimizedStaleCount int
}

// ChildFolderRollup represents one folder row in the admin Library
// Inspector's tree view. Each carries the recursive rollup for its
// subtree so the UI can render the per-folder status ring + size
// summary without a follow-up call per row.
type ChildFolderRollup struct {
	Path string
	FolderRollup
}

// ChildTrack is the projection a track exposes to the browse API.
// Reads json_extract for sample rate / bit depth / codec / isDSD so
// the admin endpoint doesn't deserialise the full tags_json blob for
// every row. `IsUpscaled` / `IsOptimized` are determined by EXISTS
// subqueries against `track_variants`, filtered by `variant_id`
// prefix so the two flags discriminate kind, and true only for a
// FRESH variant (freshUpscaledSQL / freshOptimizedSQL, backlog B100).
type ChildTrack struct {
	Path          string
	Size          int64
	SampleRate    *float64
	BitsPerSample *int
	Codec         string
	IsDSD         *bool
	IsUpscaled    bool
	IsOptimized   bool
}

// topLevelFSFolderSource is the row-source for the empty-parent ("library
// root") browse: the DISTINCT first path segment of every FILESYSTEM
// track, exposed as column `path` so it drops into childFolderRollupSelect's
// `f.path` correlated rollups unchanged (and into `SELECT COUNT(*) FROM …`
// for the count path).
//
// Derived from `tracks` rather than the `folders` table because that table
// has two blind spots at the root level: (1) in MULTI-ROOT mode the scanner
// records each root's contents under "<basename>/…" but never inserts a
// bare "<basename>" folder row, so the old `WHERE instr(path,'/')=0` match
// found nothing and the inspector root rendered empty; (2) UPnP-upstream
// ingest never writes the folders table at all. Deriving from track paths
// fixes (1) — single-root album folders and multi-root basenames both fall
// out as the first segment. The `NOT IN (upnp_track_routing)` anti-join
// (keyed on that table's PRIMARY KEY, so it's index-backed) deliberately
// keeps (2) hidden: UPnP-routed tracks are remote and can't be
// upscaled/optimized, so the inspector — a variant-generation surface —
// intentionally lists only filesystem roots. `instr(path,'/')>0` skips
// loose root-level files, which surface via the empty-parent
// ListChildTracks* path instead.
const topLevelFSFolderSource = `(
		SELECT DISTINCT substr(t.path, 1, instr(t.path, '/') - 1) AS path
		  FROM tracks t
		 WHERE instr(t.path, '/') > 0
		   AND NOT EXISTS (
			SELECT 1 FROM upnp_track_routing r WHERE r.source_path = t.path
		   )
	) f`

// ListChildFolders returns the immediate-child folders of `parent`,
// each carrying rollup counters for its subtree (tracks + upscaled
// variants). `parent` is the library-relative folder path — no
// leading slash, no trailing slash. Empty string means "the library
// root" and returns the filesystem roots (multi-root basenames or
// single-root album folders), derived from track paths via
// topLevelFSFolderSource so multi-root + UPnP-hybrid libraries render
// correctly.
//
// The rollup is computed via correlated subqueries against `tracks`
// and `track_variants`. Loopback admin-only callers; no rate limit
// needed. SQLite plans the subqueries against the existing PRIMARY
// KEY indexes (tracks.path, track_variants.source_path).
func (s *Store) ListChildFolders(ctx context.Context, parent string) ([]ChildFolderRollup, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if parent == "" {
		// Top-level: folders whose path has no slash. Matches
		// multi-root basenames (e.g. "MusicRootA") AND single-root
		// album folders (e.g. "AlbumA"). SELECT projection shared
		// via childFolderRollupSelect — see its docblock for the
		// per-kind variant_id LIKE split + the range-comparison
		// rationale.
		rows, err = s.db.QueryContext(ctx, childFolderRollupSelect+`
			  FROM `+topLevelFSFolderSource+`
			 ORDER BY f.path ASC
		`)
	} else {
		likePat := likeEscape(parent) + `/%`
		// `length(?)` in SQL (NOT Go's len()) so UTF-8 parents with
		// multi-byte characters compute the substring offset on
		// the same character-counted basis as substr(). Go's
		// len() returns byte count for a UTF-8 string and would
		// over-shoot by `bytes - chars` on a parent like "Müller".
		rows, err = s.db.QueryContext(ctx, childFolderRollupSelect+`
			  FROM folders f
			 WHERE f.path LIKE ? ESCAPE '\'
			   AND instr(substr(f.path, length(?) + 2), '/') = 0
			   AND f.path NOT LIKE '%/.'
			 ORDER BY f.path ASC
		`, likePat, parent)
	}
	if err != nil {
		return nil, fmt.Errorf("list child folders %q: %w", parent, err)
	}
	defer rows.Close()
	out := []ChildFolderRollup{}
	for rows.Next() {
		var row ChildFolderRollup
		if err := rows.Scan(
			&row.Path,
			&row.TrackCount,
			&row.UpscaledTrackCount,
			&row.OptimizedTrackCount,
			&row.TotalSizeBytes,
			&row.UpscaledSizeBytes,
			&row.OptimizedSizeBytes,
		); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// ListChildTracks returns the immediate-child tracks of `parent`
// (one level deep, NOT recursive). `parent == ""` returns tracks
// whose path contains no slash (single-root libraries with audio
// files at the FS root, rare but possible).
//
// Sample rate / bits / codec / isDSD are read via `json_extract`
// against `tags_json` — typed via NULL-safe Scan into pointer fields
// so an extractor that left a field empty returns `nil` rather than
// a zero-valued non-pointer that pretends to be set.
//
// `IsUpscaled` / `IsOptimized` are determined by EXISTS against
// `track_variants` filtered by `variant_id` prefix — kind-specific
// "at least one FRESH variant exists" signals (backlog B100: a variant
// whose source the scanner has since read as changed is stale, and
// marks nothing). The admin Library Inspector uses these to render
// dual per-row "variant ready" dots without joining the full variant
// rows. Version-agnostic prefix match (`upscaled-%` / `optimized-%`)
// covers BOTH v1 (legacy) and v2 sidecars.
func (s *Store) ListChildTracks(ctx context.Context, parent string) ([]ChildTrack, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if parent == "" {
		rows, err = s.db.QueryContext(ctx, childTrackRowSelect+`
			  FROM tracks t
			 WHERE instr(t.path, '/') = 0
			 ORDER BY t.path ASC
		`)
	} else {
		likePat := likeEscape(parent) + `/%`
		// `length(?)` (SQLite character count) — see ListChildFolders
		// for the UTF-8 byte-vs-char rationale.
		rows, err = s.db.QueryContext(ctx, childTrackRowSelect+`
			  FROM tracks t
			 WHERE t.path LIKE ? ESCAPE '\'
			   AND instr(substr(t.path, length(?) + 2), '/') = 0
			 ORDER BY t.path ASC
		`, likePat, parent)
	}
	if err != nil {
		return nil, fmt.Errorf("list child tracks %q: %w", parent, err)
	}
	defer rows.Close()
	out := []ChildTrack{}
	for rows.Next() {
		var (
			ct        ChildTrack
			rate      sql.NullFloat64
			bits      sql.NullInt64
			codec     sql.NullString
			isDSDRaw  sql.NullInt64 // SQLite returns 0/1 for booleans; isDSD is stored as bool JSON, json_extract gives 0/1
			upscaled  int           // EXISTS returns 0/1
			optimized int           // EXISTS returns 0/1
		)
		if err := rows.Scan(&ct.Path, &ct.Size, &rate, &bits, &codec, &isDSDRaw, &upscaled, &optimized); err != nil {
			return nil, err
		}
		if rate.Valid {
			v := rate.Float64
			ct.SampleRate = &v
		}
		if bits.Valid {
			v := int(bits.Int64)
			ct.BitsPerSample = &v
		}
		if codec.Valid {
			ct.Codec = codec.String
		}
		if isDSDRaw.Valid {
			b := isDSDRaw.Int64 != 0
			ct.IsDSD = &b
		}
		ct.IsUpscaled = upscaled != 0
		ct.IsOptimized = optimized != 0
		out = append(out, ct)
	}
	return out, rows.Err()
}

// ListChildFoldersPage is the cursor-paginated variant of
// ListChildFolders (v1.4 PR C). `after` is the last folder path
// the caller received in the previous page (empty means "first
// page"); `limit` caps the result count.
//
// Cursor semantics: SQL `WHERE f.path > ? ORDER BY f.path ASC LIMIT ?`.
// O(log N) B-tree seek on the existing PRIMARY KEY index — beats
// the O(N) scan that `OFFSET` does at deep ranges. The caller's
// next-page cursor is the last path of the current page; an empty
// cursor on a fresh response signals "no more rows."
//
// Rollup subqueries are unchanged — each folder row still carries
// its full recursive aggregation. The count-only path skips the
// rollups (see `CountChildFolders`).
func (s *Store) ListChildFoldersPage(ctx context.Context, parent, after string, limit int) ([]ChildFolderRollup, error) {
	if limit <= 0 {
		// Conservative default; admin browse uses 500 explicitly.
		limit = 500
	}
	var (
		rows *sql.Rows
		err  error
	)
	if parent == "" {
		rows, err = s.db.QueryContext(ctx, childFolderRollupSelect+`
			  FROM `+topLevelFSFolderSource+`
			 WHERE f.path > ?
			 ORDER BY f.path ASC
			 LIMIT ?
		`, after, limit)
	} else {
		likePat := likeEscape(parent) + `/%`
		rows, err = s.db.QueryContext(ctx, childFolderRollupSelect+`
			  FROM folders f
			 WHERE f.path LIKE ? ESCAPE '\'
			   AND instr(substr(f.path, length(?) + 2), '/') = 0
			   AND f.path NOT LIKE '%/.'
			   AND f.path > ?
			 ORDER BY f.path ASC
			 LIMIT ?
		`, likePat, parent, after, limit)
	}
	if err != nil {
		return nil, fmt.Errorf("list child folders page %q: %w", parent, err)
	}
	defer rows.Close()
	out := []ChildFolderRollup{}
	for rows.Next() {
		var row ChildFolderRollup
		if err := rows.Scan(
			&row.Path,
			&row.TrackCount,
			&row.UpscaledTrackCount,
			&row.OptimizedTrackCount,
			&row.TotalSizeBytes,
			&row.UpscaledSizeBytes,
			&row.OptimizedSizeBytes,
		); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// ListChildTracksPage is the cursor-paginated variant of
// ListChildTracks. Mirrors ListChildFoldersPage's contract.
func (s *Store) ListChildTracksPage(ctx context.Context, parent, after string, limit int) ([]ChildTrack, error) {
	if limit <= 0 {
		limit = 500
	}
	var (
		rows *sql.Rows
		err  error
	)
	if parent == "" {
		rows, err = s.db.QueryContext(ctx, childTrackRowSelect+`
			  FROM tracks t
			 WHERE instr(t.path, '/') = 0
			   AND t.path > ?
			 ORDER BY t.path ASC
			 LIMIT ?
		`, after, limit)
	} else {
		likePat := likeEscape(parent) + `/%`
		rows, err = s.db.QueryContext(ctx, childTrackRowSelect+`
			  FROM tracks t
			 WHERE t.path LIKE ? ESCAPE '\'
			   AND instr(substr(t.path, length(?) + 2), '/') = 0
			   AND t.path > ?
			 ORDER BY t.path ASC
			 LIMIT ?
		`, likePat, parent, after, limit)
	}
	if err != nil {
		return nil, fmt.Errorf("list child tracks page %q: %w", parent, err)
	}
	return scanChildTrackRows(rows)
}

// scanChildTrackRows materialises ChildTrack rows from any query built on
// childTrackRowSelect (identical column order). Shared by the path-prefix
// browse (ListChildTracksPage) and the harmonic-key filter
// (ListTracksByKeyPage) so the json_extract → typed-pointer mapping lives in
// one place. Takes ownership of rows (closes them).
func scanChildTrackRows(rows *sql.Rows) ([]ChildTrack, error) {
	defer rows.Close()
	out := []ChildTrack{}
	for rows.Next() {
		var (
			ct        ChildTrack
			rate      sql.NullFloat64
			bits      sql.NullInt64
			codec     sql.NullString
			isDSDRaw  sql.NullInt64
			upscaled  int
			optimized int
		)
		if err := rows.Scan(&ct.Path, &ct.Size, &rate, &bits, &codec, &isDSDRaw, &upscaled, &optimized); err != nil {
			return nil, err
		}
		if rate.Valid {
			v := rate.Float64
			ct.SampleRate = &v
		}
		if bits.Valid {
			v := int(bits.Int64)
			ct.BitsPerSample = &v
		}
		if codec.Valid {
			ct.Codec = codec.String
		}
		if isDSDRaw.Valid {
			b := isDSDRaw.Int64 != 0
			ct.IsDSD = &b
		}
		ct.IsUpscaled = upscaled != 0
		ct.IsOptimized = optimized != 0
		out = append(out, ct)
	}
	return out, rows.Err()
}

// tracksByKeyQuery is childTrackRowSelect + the harmonic-key FROM/WHERE, a
// compile-time CONSTANT.
//
// KNOWN SonarCloud FALSE POSITIVE — go:S2077 "dynamically formatted SQL":
// the rule fires on the `+` syntactically, even though both operands are
// constants. It is safe — every dynamic value (keyRoot, keyMode, the path
// cursor, the limit) is a bound ? parameter in ListTracksByKeyPage, so no
// user-controlled text ever reaches the SQL string. It's the same shape as
// the 4 pre-existing childTrackRowSelect+ query sites (ListChildTracksPage
// etc.), which are unflagged only because they predate this PR. Resolve it
// as a false positive in SonarCloud: the Go analyzer does NOT honor in-code
// // NOSONAR, and inlining the literal to drop the `+` would duplicate
// childTrackRowSelect's ~12 SELECT columns and risk a column-order desync
// with scanChildTrackRows.
const tracksByKeyQuery = childTrackRowSelect + `
	  FROM tracks t
	  JOIN track_analysis ta ON ta.source_path = t.path
	 WHERE ta.key_root = ? AND ta.key_mode = ?
	   AND t.path > ?
	 ORDER BY t.path ASC
	 LIMIT ?`

// ListTracksByKeyPage returns tracks whose analysis key matches
// (keyRoot, keyMode), library-wide, cursor-paginated by path ASC. Backs the
// admin Library Inspector's harmonic-key filter (the coverage wheel's
// click-to-scope deep-link). The INNER JOIN on track_analysis means only
// analyzed tracks appear — UPnP-routed/remote rows have no analysis row and
// are excluded for free, matching the inspector's local-only,
// variant-generation scope. keyMode is "minor"/"major" (see ToCamelot).
func (s *Store) ListTracksByKeyPage(ctx context.Context, keyRoot int, keyMode, after string, limit int) ([]ChildTrack, error) {
	if limit <= 0 {
		limit = 500
	}
	rows, err := s.db.QueryContext(ctx, tracksByKeyQuery, keyRoot, keyMode, after, limit)
	if err != nil {
		return nil, fmt.Errorf("list tracks by key (%d,%s): %w", keyRoot, keyMode, err)
	}
	return scanChildTrackRows(rows)
}

// CountTracksByKey returns the total analyzed tracks matching
// (keyRoot, keyMode) — pairs with ListTracksByKeyPage for the "X of Y" hint.
// Queries track_analysis directly: its source_path FK references
// tracks(path) ON DELETE CASCADE, so every analyzed row has a live track
// and this count equals the tracks⋈track_analysis join without the join
// overhead (Gemini on PR #444). ListTracksByKeyPage still needs the join —
// it reads track columns.
func (s *Store) CountTracksByKey(ctx context.Context, keyRoot int, keyMode string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM track_analysis
		 WHERE key_root = ? AND key_mode = ?
	`, keyRoot, keyMode).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count tracks by key (%d,%s): %w", keyRoot, keyMode, err)
	}
	return n, nil
}

// CountChildFolders returns the total count of immediate-child
// folders under `parent`, WITHOUT running the expensive rollup
// subqueries that `ListChildFolders` does per row. The admin
// Library Inspector uses this to render the "X of Y" page hint
// alongside cursor-based pagination at zero rollup cost.
func (s *Store) CountChildFolders(ctx context.Context, parent string) (int, error) {
	var n int
	var err error
	if parent == "" {
		// Top-level FS roots, derived from track paths (see
		// topLevelFSFolderSource) so multi-root + UPnP-hybrid libraries
		// count correctly. COUNT(*) over the DISTINCT-segment subquery.
		err = s.db.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM `+topLevelFSFolderSource+`
		`).Scan(&n)
	} else {
		likePat := likeEscape(parent) + `/%`
		err = s.db.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM folders
			 WHERE path LIKE ? ESCAPE '\'
			   AND instr(substr(path, length(?) + 2), '/') = 0
			   AND path NOT LIKE '%/.'
		`, likePat, parent).Scan(&n)
	}
	if err != nil {
		return 0, fmt.Errorf("count child folders %q: %w", parent, err)
	}
	return n, nil
}

// CountChildTracks returns the total count of immediate-child
// tracks under `parent`. Pairs with CountChildFolders for the
// cursor-paginated admin browse — both avoid the rollup overhead.
func (s *Store) CountChildTracks(ctx context.Context, parent string) (int, error) {
	var n int
	var err error
	if parent == "" {
		err = s.db.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM tracks
			 WHERE instr(path, '/') = 0
		`).Scan(&n)
	} else {
		likePat := likeEscape(parent) + `/%`
		err = s.db.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM tracks
			 WHERE path LIKE ? ESCAPE '\'
			   AND instr(substr(path, length(?) + 2), '/') = 0
		`, likePat, parent).Scan(&n)
	}
	if err != nil {
		return 0, fmt.Errorf("count child tracks %q: %w", parent, err)
	}
	return n, nil
}

// RollupByPrefix returns the recursive aggregation under `prefix`:
// total track count, tracks with a FRESH variant of each kind, tracks
// holding only stale ones, sum of source sizes, sum of variant sizes.
// Empty prefix means "the whole library."
//
// The per-kind track counts are the tracks holding a variant of the kind
// whose stamp is the row's (renditionFreshSQL, backlog B100), so they agree
// with the covered-or-eligible denominators EligibleRollupByPrefix renders
// beside them; the sizes sum every variant, fresh or stale, as the disk
// does. The stale counts are the tracks that hold a variant of the kind
// (`COUNT(DISTINCT source_path)`, the count this returned until B100)
// minus those with a fresh one. One pass over the scope's variants,
// LEFT JOINed to their rows, answers all six (rollupVariantsPerPathSQL;
// childFolderRollupSelect's counts JOIN the same way, for its measured
// reason).
//
// Used by the admin Library Inspector to render per-root summaries
// on the empty-parent browse, and by the projection endpoint
// (apiLibraryBrowseProjection) to back out the source-size sum the
// operator's pre-flight needs before a batch submit.
//
// The counters come from two scalar queries (tracks + variants)
// so the round-trip cost is two SQLite calls regardless of subtree
// size. Indexes on `tracks(path)` and `track_variants(source_path)`
// make these O(matched rows) lookups.
func (s *Store) RollupByPrefix(ctx context.Context, prefix string) (FolderRollup, error) {
	// Global fast path: the empty prefix means "the whole library".
	// The general path below builds a `%`-pattern and runs
	// `WHERE path LIKE '%'`, which forces SQLite to evaluate the LIKE
	// against every row and forfeits index-only counting. The
	// dashboard's "Library composition" tile calls this per page load,
	// so on a 50k+ track library the unconstrained-LIKE form is a
	// needless O(N) scan. Run the aggregates with no WHERE clause
	// instead — SQLite can satisfy the COUNT/SUM directly.
	//
	// Gated on the TRIMMED prefix, not the raw one: "/" and "//" are
	// whole-library here exactly as they are in
	// ListTrackProjectionsUnderPrefix / EligibleRollupByPrefix. Testing
	// the raw string sent them down the range branch with base "",
	// building `path >= '/' AND path < '0'` — a match on nothing, while
	// the projection helper called the same input the whole library.
	// The Inspector renders both from one submit, so the two disagreed
	// on screen.
	if strings.TrimRight(prefix, "/") == "" {
		// One round-trip: two scalar subqueries cover `tracks`, and the
		// conditional aggregation scans `track_variants` exactly once
		// instead of twice (Gemini on PR #340). See rollupGlobalSQL.
		var (
			out                         FolderRollup
			upscaledHeld, optimizedHeld int
		)
		if err := s.db.QueryRowContext(ctx, rollupGlobalSQL).Scan(
			&out.TrackCount, &out.TotalSizeBytes,
			&out.UpscaledTrackCount, &upscaledHeld, &out.UpscaledSizeBytes,
			&out.OptimizedTrackCount, &optimizedHeld, &out.OptimizedSizeBytes,
		); err != nil {
			return FolderRollup{}, fmt.Errorf("rollup global stats: %w", err)
		}
		out.setStale(upscaledHeld, optimizedHeld)
		return out, nil
	}
	// Non-empty prefix: scope to the subtree with the byte-range form
	// `path >= prefix||'/' AND path < prefix||'0'` ('0' is the ASCII
	// successor of '/'), the established sibling idiom in
	// EligibleRollupByPrefix / childFolderRollupSelect. SQLite's default
	// LIKE is case-insensitive, so `path LIKE 'prefix/%'` can't be
	// answered from the BINARY-collated `path` PRIMARY KEY and forces a
	// full-table scan; the range predicate rides the index. The two
	// track_variants counters collapse into ONE conditional-aggregation
	// scan over the same source_path range (mirrors the empty-prefix
	// branch above; Gemini on PR #340) instead of scanning the table
	// twice. Numerically identical to the prior `LIKE 'prefix/%'` form
	// for folder-derived prefixes (which never differ only by case).
	// Strip a trailing slash before binding, mirroring CountTracksByPrefix: the
	// range appends its own '/', so a caller passing "Album/" would otherwise
	// build `path >= 'Album//'` and match NOTHING — a silently-empty rollup
	// rather than an error (Gemini HIGH, post-merge review of #532).
	// TrimRight, not TrimSuffix: a caller passing "Album//" would keep one
	// slash and rebuild the same broken pattern.
	//
	// All four prefix helpers (here, CountTracksByPrefix,
	// EligibleRollupByPrefix, ListTrackProjectionsUnderPrefix) share the
	// trim AND the decide-after-trim empty-base rule — keep them in
	// step. They do NOT all share a query form: this one, its two
	// byte-range siblings, and ListTrackProjectionsUnderPrefix (which
	// uses an escaped LIKE) differ deliberately.
	base := strings.TrimRight(prefix, "/")
	var (
		out                         FolderRollup
		upscaledHeld, optimizedHeld int
	)
	if err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*), COALESCE(SUM(size), 0)
		  FROM tracks
		 WHERE path >= ? || '/' AND path < ? || '0'
	`, base, base).Scan(&out.TrackCount, &out.TotalSizeBytes); err != nil {
		return FolderRollup{}, fmt.Errorf("rollup tracks %q: %w", prefix, err)
	}
	if err := s.db.QueryRowContext(ctx, rollupPrefixVariantsSQL, base, base).Scan(
		&out.UpscaledTrackCount, &upscaledHeld, &out.UpscaledSizeBytes,
		&out.OptimizedTrackCount, &optimizedHeld, &out.OptimizedSizeBytes,
	); err != nil {
		return FolderRollup{}, fmt.Errorf("rollup variants %q: %w", prefix, err)
	}
	out.setStale(upscaledHeld, optimizedHeld)
	return out, nil
}

// rollupVariantsPerPathSQL is RollupByPrefix's one pass over a scope's
// variants, LEFT JOINed to their rows (`tv`, `t`) and grouped per track:
// per kind, whether the track holds a fresh variant (renditionFreshSQL; a
// variant whose row is gone is never fresh), whether it holds any, and the
// bytes of every one. rollupVariantSums adds them up. The LEFT JOIN keeps
// the held counts and the bytes what they were before backlog B100, a
// row-less variant included.
//
// Grouped rather than `COUNT(DISTINCT …)` per counter, on measurement: the
// group follows the primary key's (source_path, variant_id) order, where
// each DISTINCT builds a temporary b-tree of its own. Over 50,000 tracks
// and 45,000 variants the whole-library rollup took 130 ms with four
// DISTINCT counts and 90 ms grouped (54 ms before B100, with two).
const rollupVariantsPerPathSQL = `
	SELECT MAX(CASE WHEN tv.variant_id LIKE 'upscaled-%' AND ` + renditionFreshSQL + ` THEN 1 ELSE 0 END) AS up_fresh,
	       MAX(CASE WHEN tv.variant_id LIKE 'upscaled-%'  THEN 1 ELSE 0 END)            AS up_held,
	       SUM(CASE WHEN tv.variant_id LIKE 'upscaled-%'  THEN tv.size_bytes ELSE 0 END) AS up_bytes,
	       MAX(CASE WHEN tv.variant_id LIKE 'optimized-%' AND ` + renditionFreshSQL + ` THEN 1 ELSE 0 END) AS opt_fresh,
	       MAX(CASE WHEN tv.variant_id LIKE 'optimized-%' THEN 1 ELSE 0 END)            AS opt_held,
	       SUM(CASE WHEN tv.variant_id LIKE 'optimized-%' THEN tv.size_bytes ELSE 0 END) AS opt_bytes
	  FROM track_variants tv
	  LEFT JOIN tracks t ON t.path = tv.source_path`

// rollupVariantSums is the column list both statements below read, in the
// order RollupByPrefix scans it.
const rollupVariantSums = `
	  COALESCE(SUM(up_fresh), 0), COALESCE(SUM(up_held), 0), COALESCE(SUM(up_bytes), 0),
	  COALESCE(SUM(opt_fresh), 0), COALESCE(SUM(opt_held), 0), COALESCE(SUM(opt_bytes), 0)`

// rollupGlobalSQL is RollupByPrefix's whole-library statement: the two
// `tracks` scalars, then ONE pass over `track_variants` (Gemini on PR
// #340). Both statements are named, so they stay compile-time constants
// (the go:S2077 shape).
const (
	rollupGlobalSQL = `
	SELECT
	  (SELECT COUNT(*) FROM tracks),
	  (SELECT COALESCE(SUM(size), 0) FROM tracks),` + rollupVariantSums + `
	  FROM (` + rollupVariantsPerPathSQL + `
	        GROUP BY tv.source_path)`

	// rollupPrefixVariantsSQL scopes the same pass to a subtree. Binds:
	// the trimmed base, twice.
	rollupPrefixVariantsSQL = `
	SELECT` + rollupVariantSums + `
	  FROM (` + rollupVariantsPerPathSQL + `
	         WHERE tv.source_path >= ? || '/' AND tv.source_path < ? || '0'
	         GROUP BY tv.source_path)`
)

// setStale records, per kind, the tracks that hold a variant and no fresh
// one: `held` (a variant of the kind) less the fresh count already in the
// rollup. Never negative: a fresh variant is a held one, so a negative
// difference could only come from a variant row whose track row is gone,
// which the foreign key's cascade rules out.
func (r *FolderRollup) setStale(upscaledHeld, optimizedHeld int) {
	r.UpscaledStaleCount = max(upscaledHeld-r.UpscaledTrackCount, 0)
	r.OptimizedStaleCount = max(optimizedHeld-r.OptimizedTrackCount, 0)
}

// CountVariantsByKind returns the total `track_variants.size_bytes`
// summed per variant kind ("upscale" / "optimize"). Used by the admin
// Library Inspector's storage bar to render a per-kind usage
// breakdown alongside the existing total Used / Free counters.
//
// The CASE expression buckets by `variant_id` LIKE prefix so the
// classification is version-agnostic — both v1 (legacy) and v2
// sidecars roll into their respective kind. Rows whose variant_id
// matches neither prefix land in the "unknown" bucket (defensive,
// should be empty in practice — callers can choose to log if
// non-zero so operators see drift).
//
// Returned map always carries both "upscale" and "optimize" keys
// (zero-valued when no matching rows) so call sites can read
// `m["upscale"]` without a nil-map check. The "unknown" key only
// appears if the bucket is non-empty.
//
// Single SQL round-trip; SQLite plans the GROUP BY against
// `track_variants`'s primary key on (source_path, variant_id) — no
// extra index needed.
//
// **Architectural note**: this method exists on `*Store` (rather
// than as raw SQL inline in the admin handler) to preserve the
// existing boundary where `s.db` references stay private to the
// `manifest` package. Admin / API layers talk to typed Store
// methods only.
func (s *Store) CountVariantsByKind(ctx context.Context) (map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT
		  CASE
		    WHEN variant_id LIKE 'upscaled-%'  THEN 'upscale'
		    WHEN variant_id LIKE 'optimized-%' THEN 'optimize'
		    WHEN variant_id LIKE 'pcm-%'       THEN 'pcm'
		    ELSE 'unknown'
		  END AS kind,
		  COALESCE(SUM(size_bytes), 0) AS total
		FROM track_variants
		GROUP BY kind
	`)
	if err != nil {
		return nil, fmt.Errorf("count variants by kind: %w", err)
	}
	defer rows.Close()
	out := map[string]int64{
		"upscale":  0,
		"optimize": 0,
		"pcm":      0,
	}
	for rows.Next() {
		var kind string
		var total int64
		if err := rows.Scan(&kind, &total); err != nil {
			return nil, err
		}
		out[kind] = total
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// VariantKindStat is the per-kind file count + combined byte size for
// one `track_variants` prefix grouping ("upscale" / "optimize"). Used
// by the admin dashboard's "Library composition" tile and the Settings
// → Audio quality stats card, which need the *file* count (a single
// source track may carry several upscaled targets, so file count ≠ the
// DISTINCT-source counts `RollupByPrefix` returns).
//
// No `json:` tags. It is a rows.Scan target in this file, and CLAUDE.md's
// stricter rule for the row structs here is that they must not gain any — the
// only reason to add them would be handler convenience, which is exactly the
// leak vector the rule guards. All three consumers copy the fields into admin
// DTOs, so nothing changes but the loaded gun. (Contrast analysisScalars in
// this file, which is tagged and is NOT a violation: it decodes a SQL
// json_object, so the tags are structurally required.)
type VariantKindStat struct {
	Files int
	Bytes int64
}

// VariantStatsByKind returns per-kind file counts and combined byte
// sizes, keyed "upscale" / "optimize" / "pcm" (and "unknown" only when that
// bucket is non-empty — defensive, should stay empty in practice).
//
// Sibling of `CountVariantsByKind` (which returns bytes only): this one
// also carries `COUNT(*)` so the admin surfaces can render
// "Upscaled: N files (X)" / "Optimized: M files (Y)" honestly instead
// of the conflated all-variants total the Settings tile showed before.
//
// The result map is **pre-seeded** with zero-valued "upscale" /
// "optimize" / "pcm" entries, because a `GROUP BY` over an empty
// `track_variants` returns zero rows — pre-seeding keeps the JSON
// payload shape stable so the frontend never reads `undefined`.
//
// Single SQL round-trip; the GROUP BY is planned against the
// `(source_path, variant_id)` primary key — no extra index needed.
func (s *Store) VariantStatsByKind(ctx context.Context) (map[string]VariantKindStat, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT
		  CASE
		    WHEN variant_id LIKE 'upscaled-%'  THEN 'upscale'
		    WHEN variant_id LIKE 'optimized-%' THEN 'optimize'
		    WHEN variant_id LIKE 'pcm-%'       THEN 'pcm'
		    ELSE 'unknown'
		  END AS kind,
		  COUNT(*) AS files,
		  COALESCE(SUM(size_bytes), 0) AS total_bytes
		FROM track_variants
		GROUP BY kind
	`)
	if err != nil {
		return nil, fmt.Errorf("variant stats by kind: %w", err)
	}
	defer rows.Close()
	out := map[string]VariantKindStat{
		"upscale":  {},
		"optimize": {},
		"pcm":      {},
	}
	for rows.Next() {
		var kind string
		var stat VariantKindStat
		if err := rows.Scan(&kind, &stat.Files, &stat.Bytes); err != nil {
			return nil, err
		}
		out[kind] = stat
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// FormatGroup is one (codec, sampleRate, bitsPerSample, isDSD) bucket
// with its track count, as returned by FormatDistribution. The format
// fields live in the `tags_json` BLOB (the `tracks` table has no
// dedicated format columns), so the GROUP BY pays a full-table
// json_extract scan — callers MUST cache the result rather than calling
// it on a hot path (the admin console wraps it in a TTL + single-flight
// cache). SampleRate is Hz, BitsPerSample is 16/24/32 (1 for DSD).
type FormatGroup struct {
	Codec         string
	SampleRate    int
	BitsPerSample int
	IsDSD         bool
	Count         int
}

// FormatDistribution returns the library's master-quality breakdown as
// raw (codec, sampleRate, bitsPerSample, isDSD) groups with per-group
// track counts. Includes EVERY row in `tracks` (UPnP-routed rows too)
// so the caller's buckets sum to the same total as CountTracks /
// RollupByPrefix("").TrackCount; a row with no extractable format
// (sampleRate 0, not DSD) lands in its own group the caller surfaces as
// "Unknown".
//
// The `is_dsd` extraction mirrors the proven production form in
// ListTrackProjectionsUnderPrefix: SQLite's json_extract returns SQL
// INTEGER 1/0 for a JSON boolean, so the `CAST(... AS INTEGER) != 0`
// round-trip is correct (it already drives the live DSD-skip gate).
//
// Full-table json_extract scan — NOT for hot paths; see FormatGroup.
// Read-only, so no `s.mu` (WAL handles concurrent readers).
func (s *Store) FormatDistribution(ctx context.Context) ([]FormatGroup, error) {
	// ORDINAL GROUP BY (1..4) is load-bearing since migration v25:
	// `tracks` now has real `codec` / `is_dsd` columns, and SQLite
	// resolves bare GROUP BY names to TABLE COLUMNS before SELECT
	// aliases — `GROUP BY codec, ..., is_dsd` silently switched from
	// the tags_json aliases to the (possibly NULL) columns and
	// misgrouped rows. tags_json stays this query's read-truth (the
	// v25 column contract); the ordinals pin the aliases.
	rows, err := s.db.QueryContext(ctx, `
		SELECT COALESCE(json_extract(tags_json, '$.codec'), '')                         AS codec,
		       CAST(COALESCE(json_extract(tags_json, '$.sampleRate'), 0) AS INTEGER)    AS rate,
		       CAST(COALESCE(json_extract(tags_json, '$.bitsPerSample'), 0) AS INTEGER) AS bits,
		       CAST(COALESCE(json_extract(tags_json, '$.isDSD'), 0) AS INTEGER)         AS is_dsd,
		       COUNT(*)                                                                  AS n
		  FROM tracks
		 GROUP BY 1, 2, 3, 4
	`)
	if err != nil {
		return nil, fmt.Errorf("format distribution: %w", err)
	}
	defer rows.Close()
	out := []FormatGroup{}
	for rows.Next() {
		var g FormatGroup
		var isDSD int
		if err := rows.Scan(&g.Codec, &g.SampleRate, &g.BitsPerSample, &isDSD, &g.Count); err != nil {
			return nil, err
		}
		g.IsDSD = isDSD != 0
		out = append(out, g)
	}
	return out, rows.Err()
}

// KeyCount is one (key_root, key_mode) group from KeyDistribution: the
// number of analyzed tracks in that musical key. key_root is 0..11 (C=0);
// key_mode is "major" / "minor".
type KeyCount struct {
	KeyRoot int
	KeyMode string
	Count   int
}

// KeyDistribution returns the count of analyzed tracks per musical key,
// grouped by (key_root, key_mode). Only rows WITH an estimated key are
// counted (key_root / key_mode NOT NULL) — tracks the analyzer couldn't
// key are excluded. Naturally local-only: track_analysis holds only
// locally analyzed files (UPnP-routed remote tracks are never analyzed).
// Cheap GROUP BY on real columns (no json_extract); the admin Camelot
// wheel maps each (root, mode) to a wheel code. Read-only, no s.mu.
func (s *Store) KeyDistribution(ctx context.Context) ([]KeyCount, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT key_root, key_mode, COUNT(*) AS n
		  FROM track_analysis
		 WHERE key_root IS NOT NULL AND key_mode IS NOT NULL AND key_mode <> ''
		 GROUP BY key_root, key_mode
	`)
	if err != nil {
		return nil, fmt.Errorf("key distribution: %w", err)
	}
	defer rows.Close()
	out := []KeyCount{}
	for rows.Next() {
		var k KeyCount
		if err := rows.Scan(&k.KeyRoot, &k.KeyMode, &k.Count); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// TrackProjection carries the per-track fields the operator pre-
// flight (apiLibraryBrowseProjection) needs to call ProjectedSize.
// Slim shape so listing every track under a path doesn't pay the
// per-row JSON allocation for unused tag fields.
type TrackProjection struct {
	Path          string
	Size          int64
	MTimeNS       int64 // for VariantRow.SourceMTimeNS at JobSpec construction
	SampleRate    int
	BitsPerSample int
	// Codec is the upper-case canonical codec string (FLAC / ALAC /
	// WAV / AIFF / AAC / MP3 / DSF / DFF) the scanner stamped into
	// `tags_json`. Empty for legacy pre-codec-column rows; consumers
	// that need codec discrimination on legacy DBs fall back to the
	// on-disk extension (see transcode.OptimizeEligible).
	Codec string
	// IsDSD distinguishes DSF / DFF tracks (which the upscale
	// pipeline rejects — DSD is 1-bit modulated and not a SoX-
	// resampleable source; the DSD-render tiers are the one exception,
	// decoding through ffmpeg — transcode.OptimizeEligibleFor /
	// PCMRenderEligible, gated on caps) from PCM. The admin projection loop
	// folds DSD into the `unknownFormat` bucket so the surfaced
	// "X tracks here can't be upscaled" count reflects reality;
	// without this gate DSF folders showed a projectable size +
	// active Upscale button, but the submit returned
	// `enqueuedCount: 0`. User-reported on the v1.4 followup
	// inspector polish.
	IsDSD bool
	// Compression is the DSDIFF `CMPR` compression name — "DST" for
	// DST-compressed DSDIFF, empty for DSF, uncompressed DFF and every
	// PCM row — read from the v43 `tracks.compression` column. The
	// DSD-render gates (transcode.DSDRenderEligible) refuse DST without
	// ffmpeg's `dst` decoder, and this is what lets them do it from
	// projected columns alone.
	Compression string
	// DurationSec / Channels are the render's geometry — the same pair
	// AutoOptimizeCandidate carries. SourceDurationSec feeds the
	// per-spec timeout and the PCM gain-guard budget; SourceChannels
	// sizes that file and the DSD scratch, which otherwise assume stereo.
	// Read from tags_json for every row. A missing tag is 0 — "unknown",
	// which every consumer treats as "fall back", never as a real value.
	DurationSec float64
	Channels    int
	// HasVariant is a FRESH variant of the projected kind (backlog B100):
	// one whose recorded source version is the row's. A stale one is not
	// coverage, so the batch walks render it again.
	HasVariant bool
	// Suppressed marks a source that has failed conversion
	// `variantFailureThreshold` consecutive times on THIS version of the
	// file, recently enough to still count (migration v39). The batch walks
	// skip it: a failed job writes no variant row, so nothing else would
	// stop it being re-selected on every submit.
	Suppressed bool
}

// ListTrackProjectionsUnderPrefix iterates every track under `prefix`
// (recursive — NOT one-level) and returns the slim projection fields
// the admin pre-flight needs to compute the batch's projected
// variant size. `HasVariant` is true when at least one FRESH variant
// matching `variantPrefix` exists at the source path (its recorded
// source version is the row's, backlog B100), so the caller can
// subtract tracks already covered from the projected total.
//
// `variantPrefix` is one of `VariantKindPrefixUpscaled` /
// `VariantKindPrefixOptimized` (e.g. "upscaled" or "optimized").
// The internal LIKE pattern appends `-%` so the match is scoped
// to "<prefix>-<schemaVersion>-…" variant IDs. Version-agnostic
// to cover both v1 (legacy) and v2 sidecars in the same kind.
//
// **Why kind-specific HasVariant matters**: the upscale projection
// must not see optimize variants as "already covered" — running
// the optimize projection against a track that has only an upscale
// variant would otherwise mis-count it and skip generation entirely
// (silently zero out the projected file count). Senior-review fix
// to PR feat/library-inspector-tiles.
//
// Tracks with no `sampleRate` or `bitsPerSample` in `tags_json`
// (extractor couldn't read the format) return zero in those fields;
// `ProjectedSize` returns 0 for zero rates / bits, so they
// naturally contribute nothing to the projection. The admin can
// surface a separate "X unknown-format tracks" counter if needed.
func (s *Store) ListTrackProjectionsUnderPrefix(ctx context.Context, prefix, variantPrefix string) ([]TrackProjection, error) {
	// See subtreeRangeBase for why the trim and the decide-after-trim
	// rule are load-bearing. Whole-library is a legal scope here, so an
	// unscoped call falls back to the match-everything pattern rather
	// than dropping the WHERE clause.
	//
	// Still on the case-FOLDING form: the range shape can't express
	// "everything" in one static statement, and this is a display-only
	// projection, so the folding is a cosmetic over-count on a case-twin
	// folder rather than a write. Tracked as follow-up alongside the
	// other browse-side LIKE readers (ListChildFolders / ListChildTracks
	// and their Count/Page twins).
	pattern, scoped := subtreeLikePattern(prefix)
	if !scoped {
		pattern = `%`
	}
	// **Parameter binding order is load-bearing**: the new `?` for
	// `variantPrefix` lives inside the SELECT-block EXISTS subquery,
	// so it appears POSITIONALLY BEFORE the `WHERE t.path LIKE ?`
	// placeholder. Bind `variantPrefix` first, `pattern` second.
	// Swapping them silently returns zero rows because SQLite would
	// search track paths for the variant-prefix string. Locked by
	// TestListTrackProjectionsUnderPrefix_BindingOrder.
	variantLike := variantPrefix + `-%`
	rows, err := s.db.QueryContext(ctx,
		trackProjectionSelect+`
		 WHERE t.path LIKE ? ESCAPE '\'
		 ORDER BY t.path ASC`,
		variantLike, s.VariantFailureCutoff(), pattern)
	if err != nil {
		return nil, fmt.Errorf("list track projections %q: %w", prefix, err)
	}
	defer rows.Close()
	return scanTrackProjections(rows)
}

// trackProjectionSelect is the SELECT block shared by
// ListTrackProjectionsUnderPrefix and TrackProjectionsForPaths. Only
// the WHERE clause differs between them, and the two must agree on
// every column or the two scopes would disagree about eligibility for
// the same track — the class of drift childTrackRowSelect and
// childFolderRollupSelect were extracted to prevent.
//
// It is a true `const` (const + const folds at compile time), which is
// also what keeps SonarCloud go:S2077 quiet: a runtime `+where+`
// reads as an assembled query even when every fragment is a literal.
//
// Result column order matches scanTrackProjections' Scan call. The two
// leading placeholders are the EXISTS subquery's variant LIKE and the
// suppression cutoff, in that order — see the binding-order note on
// ListTrackProjectionsUnderPrefix; any caller appending a WHERE binds
// its own parameters AFTER those two.
//
// `has_variant` is freshOfBoundKindSQL, the shared "a FRESH rendition of
// the kind" predicate (backlog B100): the batch walks read it as
// "already covered", so a rendition a retag made stale is work for a
// batch as it is for the CLI, the on-demand path and the sweep, and the
// coverage bars (which compose the same predicate) agree with what a
// batch enqueues. Until B100 it was any rendition of the kind.
const trackProjectionSelect = `
		SELECT t.path, t.size, t.mtime_ns,
		       CAST(COALESCE(json_extract(t.tags_json, '$.sampleRate'),    0) AS INTEGER) AS rate,
		       CAST(COALESCE(json_extract(t.tags_json, '$.bitsPerSample'), 0) AS INTEGER) AS bits,
		       COALESCE(json_extract(t.tags_json, '$.codec'),              '') AS codec,
		       CAST(COALESCE(json_extract(t.tags_json, '$.isDSD'),         0) AS INTEGER) AS is_dsd,
		       COALESCE(t.compression, '') AS compression,
		       COALESCE(json_extract(t.tags_json, '$.duration'), 0) AS duration_sec,
		       CAST(COALESCE(json_extract(t.tags_json, '$.channels'), 0) AS INTEGER) AS channels,
		       ` + freshOfBoundKindSQL + ` AS has_variant,
		       ` + variantFailureSuppressedSQL + ` AS suppressed
		  FROM tracks t`

func scanTrackProjections(rows *sql.Rows) ([]TrackProjection, error) {
	out := []TrackProjection{}
	for rows.Next() {
		var tp TrackProjection
		var isDSD, has, suppressed int
		if err := rows.Scan(&tp.Path, &tp.Size, &tp.MTimeNS, &tp.SampleRate, &tp.BitsPerSample, &tp.Codec, &isDSD, &tp.Compression, &tp.DurationSec, &tp.Channels, &has, &suppressed); err != nil {
			return nil, err
		}
		tp.IsDSD = isDSD != 0
		tp.HasVariant = has != 0
		tp.Suppressed = suppressed != 0
		out = append(out, tp)
	}
	return out, rows.Err()
}

// TrackProjectionsForPaths is the explicit-path-set twin of
// ListTrackProjectionsUnderPrefix, for scopes that are a SET of tracks
// rather than a subtree.
//
// It exists because an album is not a folder. `librarycat.Album`'s
// FolderPath is the common directory of its tracks, and on the
// reference library 69 of 880 albums share that directory with another
// album — one artist folder holds 18 albums flat. Submitting such an
// album by prefix would enqueue every neighbour, and deleting by prefix
// would reclaim their sidecars. Only an explicit path set can express
// "this album and nothing else".
//
// It is also the only form that works for a SINGLE track:
// subtreeLikePattern builds `<base>/%`, which matches strict
// descendants, so a file path projects zero rows through the prefix
// query.
//
// Cheaper than the prefix form as a bonus — `path IN (json_each(?))`
// rides the BINARY tracks(path) PRIMARY KEY, where the case-folding
// LIKE cannot, so this scope also has none of that query's documented
// case-twin over-count.
//
// Paths are chunked so a large artist stays inside SQLite's expression
// depth and parameter budget; ordering is by path within the whole
// result, matching the prefix form's ORDER BY.
func (s *Store) TrackProjectionsForPaths(ctx context.Context, paths []string, variantPrefix string) ([]TrackProjection, error) {
	if len(paths) == 0 {
		return []TrackProjection{}, nil
	}
	// Sort a COPY, never the caller's slice: the usual caller passes
	// librarycat.Album.TrackPaths straight out of the immutable catalog
	// snapshot, which readers holding an older pointer must keep seeing
	// unchanged. Sorting up front rather than sorting the results means
	// each chunk's ORDER BY already yields the global order.
	sorted := append([]string(nil), paths...)
	sort.Strings(sorted)

	variantLike := variantPrefix + `-%`
	out := make([]TrackProjection, 0, len(sorted))
	for start := 0; start < len(sorted); start += trackProjectionChunk {
		end := start + trackProjectionChunk
		if end > len(sorted) {
			end = len(sorted)
		}
		blob, err := json.Marshal(sorted[start:end])
		if err != nil {
			return nil, fmt.Errorf("track projections for paths: %w", err)
		}
		chunk, err := s.trackProjectionChunkForPaths(ctx, variantLike, string(blob))
		if err != nil {
			return nil, err
		}
		out = append(out, chunk...)
	}
	return out, nil
}

// trackProjectionChunk matches VariantsForPaths' chunk size; both bind
// their path set as one JSON array consumed by json_each, so neither is
// near SQLite's parameter ceiling — the bound is on the marshalled blob
// and on keeping a single statement's work predictable.
const trackProjectionChunk = 400

// trackProjectionsForPathsSQL is spelled as a named const rather than
// concatenated at the call site, because a name reads better than a
// multi-line expression wedged into an argument list.
//
// It does NOT silence SonarCloud's go:S2077, and it was written
// believing it would: that rule fires on any query argument that is not
// a string LITERAL, so a const identifier is flagged exactly as the
// concatenation was. Every S2077 in this package is the same false
// positive — the statement is built entirely from constants and every
// value is a bound parameter — and the established remedy here is to
// resolve them as such in SonarCloud, not to reshape the code.
const trackProjectionsForPathsSQL = trackProjectionSelect + `
	 WHERE t.path IN (SELECT value FROM json_each(?))
	 ORDER BY t.path ASC`

func (s *Store) trackProjectionChunkForPaths(ctx context.Context, variantLike, blob string) ([]TrackProjection, error) {
	// Binding order mirrors the prefix form: the SELECT block's two
	// placeholders (variant LIKE, then the suppression cutoff) come
	// first because they sit inside the SELECT list, and this query's
	// own `?` — the JSON path array — is appended after them.
	rows, err := s.db.QueryContext(ctx, trackProjectionsForPathsSQL,
		variantLike, s.VariantFailureCutoff(), blob)
	if err != nil {
		return nil, fmt.Errorf("track projections for paths: %w", err)
	}
	defer rows.Close()
	return scanTrackProjections(rows)
}

// VariantRow is the on-disk record for one cached transcoded
// rendering of a track. Mirrors `track_variants` schema column-for-
// column. Constructed by the transcode package when a sox run
// completes, queried by the variant-resolve path on
// `/v1/download?variant=`, and by `bridge upscale --gc`.
type VariantRow struct {
	SourcePath    string
	VariantID     string
	SidecarPath   string
	Format        string
	SampleRate    int
	BitsPerSample int
	SizeBytes     int64
	SourceMTimeNS int64
	SourceSize    int64
	SoxSettings   string
	// AppliedGainDB / TruePeakDBTP are the DSD-rendition gain facts
	// (migration v43): the clip-guarded gain baked into the sidecar and
	// the intermediate's true peak at unity decode. Nil on every PCM
	// variant — NULL in the column, absent on the wire — so "not a DSD
	// rendition" is a nil check, never a zero test (a clamped 0 dB gain
	// is a real, stored 0).
	AppliedGainDB *float64
	TruePeakDBTP  *float64
	// PeakProfile is the transcode.DSDPeakProfile TruePeakDBTP was measured
	// on. Set on a DSD rendition, it makes UpsertVariant record the peak in
	// dsd_peaks in the same transaction, which is how every render feeds
	// the album-level gain without a second write path. Empty on PCM rows.
	PeakProfile string
	CreatedAt   int64
}

// nullFloat maps an optional gain fact onto its SQL bind: nil → NULL.
func nullFloat(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

// UpsertVariant writes (or replaces) one row in `track_variants` AND
// bumps the parent track row's `indexed_at` so iOS delta-sync (which
// filters tracks via `WHERE indexed_at > ?`, see ListTracks) surfaces
// the new variant on the next manifest fetch. Both writes happen in
// a single transaction; if the INSERT succeeds but the parent UPDATE
// fails (e.g. driver error), `defer tx.Rollback()` unwinds cleanly so
// the variant doesn't appear without its parent row's freshness signal.
//
// Without the bump, an iOS client that submitted an upscale request,
// got `enqueued=0` (variant cached) plus a successful `scanShare`, would
// still NOT see the variant — the parent row's `indexed_at` predates
// `share.lastScanFinishedAt`, so it falls outside the delta window.
// The wand stays at `.inFlight` for 10 min, then flips to `.stalled`.
//
// Holds `s.mu` per the writer contract. Replacement semantics
// mirror UpsertTrack — re-running `bridge upscale --force` re-
// converts and overwrites the prior row's metadata cleanly.
func (s *Store) UpsertVariant(ctx context.Context, v VariantRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // no-op after Commit; structural rollback guarantee.
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO track_variants
			(source_path, variant_id, sidecar_path, format,
			 sample_rate, bits_per_sample, size_bytes,
			 source_mtime_ns, source_size, sox_settings, created_at,
			 applied_gain_db, true_peak_dbtp)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT (source_path, variant_id) DO UPDATE SET
			sidecar_path    = excluded.sidecar_path,
			format          = excluded.format,
			sample_rate     = excluded.sample_rate,
			bits_per_sample = excluded.bits_per_sample,
			size_bytes      = excluded.size_bytes,
			source_mtime_ns = excluded.source_mtime_ns,
			source_size     = excluded.source_size,
			sox_settings    = excluded.sox_settings,
			created_at      = excluded.created_at,
			applied_gain_db = excluded.applied_gain_db,
			true_peak_dbtp  = excluded.true_peak_dbtp
	`, v.SourcePath, v.VariantID, v.SidecarPath, v.Format,
		v.SampleRate, v.BitsPerSample, v.SizeBytes,
		v.SourceMTimeNS, v.SourceSize, v.SoxSettings, v.CreatedAt,
		nullFloat(v.AppliedGainDB), nullFloat(v.TruePeakDBTP)); err != nil {
		return err
	}
	// The render's Stage B peak, for the album-level gain (dsd_peaks.go).
	// Only a DSD rendition carries both facts; its measured TruePeakDBTP is
	// nil exactly when the source is silent, which the row records as such.
	if v.PeakProfile != "" && v.AppliedGainDB != nil {
		if _, err := tx.ExecContext(ctx, upsertDSDPeakSQL, v.SourcePath, v.PeakProfile,
			nullFloat(v.TruePeakDBTP), v.SourceMTimeNS, v.SourceSize, v.CreatedAt); err != nil {
			return err
		}
	}
	// Parent indexed_at bump. UPDATE on a missing parent is a no-op
	// (RowsAffected=0) but the FK on track_variants.source_path with
	// ON DELETE CASCADE means a variant insert with no parent FK-fails
	// at the INSERT above before we ever reach here — so a no-op UPDATE
	// implies an out-of-band parent delete in another transaction
	// (impossible under our `s.mu` contract). Safe to ignore.
	//
	// Strictly-advancing indexed_at update via indexedAtAdvanceSQL. Three
	// guarantees in one expression:
	//   1. Monotonic — indexed_at can only advance, never regress
	//      (defense against past-clock injection / NTP rewind).
	//      (Qodo on PR #156, round 1.)
	//   2. STRICTLY advancing past EVERY row, not just this one — when
	//      the clock value equals any stored indexed_at (rapid
	//      back-to-back variant writes, injected-clock tests, the ~15.6 ms
	//      Windows clock), the result clears the library-wide max instead
	//      of landing on it. The original CASE WHEN form only cleared this
	//      row's own prior value, so a bump could land exactly ON a cursor
	//      equal to a SIBLING row's value and be filtered out by
	//      `indexed_at > since`. (CodeRabbit on PR #156, round 2, for the
	//      own-value half; the cross-row half came from the windows-latest
	//      CI leg — see indexedAtAdvanceSQL.)
	//   3. Single-statement / single round-trip — no read-then-write
	//      pattern that would race with a concurrent variant write
	//      under our `s.mu` writer-serialization contract anyway, but
	//      keeping it atomic is also marginally faster.
	now := s.now().UnixNano()
	if _, err := tx.ExecContext(ctx, bumpIndexedAtByPathSQL, now, v.SourcePath); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.noteLibrary(ctx)
	return nil
}

// setArtworkVersionSQL binds (version, clock, artworkMBID, version). The
// indexed_at expression is indexedAtAdvanceSQL verbatim — see its docblock.
const setArtworkVersionSQL = `
		UPDATE tracks
		   SET artwork_version = ?,
		       indexed_at      = MAX(?, COALESCE((SELECT MAX(indexed_at) FROM tracks), 0) + 1, COALESCE((SELECT MAX(deleted_at) FROM manifest_deletions), 0) + 1, COALESCE((SELECT CAST(v AS INTEGER) FROM scan_state WHERE k = 'deletion_journal_coverage_start_ns'), 0) + 1)
		 WHERE json_extract(tags_json, '$.artworkMBID') = ?
		   AND COALESCE(artwork_version, '') <> ?`

// SetArtworkVersionAndBumpIndex records the content version of a freshly
// (re)fetched premium cover for every track whose artworkMBID matches, and
// STRICTLY advances those tracks' indexed_at so the iOS delta-sync re-receives
// them and picks up the new ArtworkVersion — the cover cache-bust signal. The
// /v1/artwork/{mbid} URL is stable while the bytes change on a CAA→premium
// upgrade, so without this iOS keeps its cached cover (albumID-keyed, not
// URL-keyed) until a manual cache clear.
//
// Idempotent: the `artwork_version <> ?` guard means re-fetching the SAME
// premium bytes (same hash) is a no-op — no version write, no index bump, no
// manifest churn. The indexed_at form mirrors UpsertVariant (PR #156):
// monotonic + strictly-advancing even under a rewound clock; it does NOT touch
// enriched_at (a cover upgrade is not re-enrichment — touching it would re-arm
// the MB/CAA/Deezer treadmill). The WHERE is backed by the functional index on
// json_extract(tags_json,'$.artworkMBID'). Returns the number of track rows
// updated (0 when unchanged or no track carries the MBID). Holds s.mu (SQLite
// single-writer contract).
func (s *Store) SetArtworkVersionAndBumpIndex(ctx context.Context, artworkMBID, version string) (int64, error) {
	if artworkMBID == "" || version == "" {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now().UnixNano()
	res, err := s.db.ExecContext(ctx, setArtworkVersionSQL, version, now, artworkMBID, version)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	if n > 0 {
		s.noteLibrary(ctx)
	}
	return n, nil
}

// variantRowSelect is the column list the six VariantRow readers below
// select and scanVariantRow the one scanner for it — one definition, so
// the v43 gain columns (and any column added later) reach all six or
// none of them, rather than the four that were remembered. The catalog's
// own reader (variantChunkForPaths, catalog_refs.go) is not one of them:
// it names nine columns and leaves the gain columns out. The six
// query constants below are named rather than built at the call site so
// they stay compile-time constants (the go:S2077 shape).
const variantRowSelect = `
		SELECT source_path, variant_id, sidecar_path, format,
		       sample_rate, bits_per_sample, size_bytes,
		       source_mtime_ns, source_size, sox_settings, created_at,
		       applied_gain_db, true_peak_dbtp
		FROM track_variants`

const (
	getVariantSQL = variantRowSelect + `
		WHERE source_path = ? AND variant_id = ?`
	lookupVariantByLowerCaseSQL = variantRowSelect + `
		WHERE unicode_lower(source_path) = unicode_lower(?) AND variant_id = ?
		LIMIT 2`
	allVariantsSQL = variantRowSelect + `
		ORDER BY source_path ASC, variant_id ASC`
	freshVariantsSQL = variantRowSelect + ` tv
		WHERE EXISTS (SELECT 1 FROM tracks t
		               WHERE t.path = tv.source_path
		                 AND ` + renditionFreshSQL + `)
		ORDER BY source_path ASC, variant_id ASC`
	listVariantsByPathPrefixSQL = variantRowSelect + `
		WHERE unicode_lower(source_path) LIKE unicode_lower(?) ESCAPE '\'
		ORDER BY source_path ASC, variant_id ASC`
	listVariantsForPathSQL = variantRowSelect + `
		WHERE unicode_lower(source_path) = unicode_lower(?)
		ORDER BY variant_id ASC`
)

// variantRowScanner is what *sql.Row and *sql.Rows have in common.
type variantRowScanner interface{ Scan(dest ...any) error }

// scanVariantRow reads one variantRowSelect row. The two gain columns
// come back as sql.NullFloat64 and land as nil pointers when NULL —
// which is every PCM variant.
func scanVariantRow(sc variantRowScanner) (VariantRow, error) {
	var (
		v          VariantRow
		gain, peak sql.NullFloat64
	)
	if err := sc.Scan(
		&v.SourcePath, &v.VariantID, &v.SidecarPath, &v.Format,
		&v.SampleRate, &v.BitsPerSample, &v.SizeBytes,
		&v.SourceMTimeNS, &v.SourceSize, &v.SoxSettings, &v.CreatedAt,
		&gain, &peak,
	); err != nil {
		return VariantRow{}, err
	}
	if gain.Valid {
		g := gain.Float64
		v.AppliedGainDB = &g
	}
	if peak.Valid {
		p := peak.Float64
		v.TruePeakDBTP = &p
	}
	return v, nil
}

// GetVariant fetches one row by (source_path, variant_id). Returns
// (nil, nil) if absent — same convention as GetTrack.
func (s *Store) GetVariant(ctx context.Context, sourcePath, variantID string) (*VariantRow, error) {
	// Exact match by design — `track_variants.source_path` is part
	// of the SQL PRIMARY KEY and case-insensitive lookups would risk
	// returning an arbitrary case-colliding row's sidecar path on
	// case-sensitive filesystems. Use `LookupVariant` for callers
	// that hand in iOS-shaped paths from `share.normalize`. (Qodo
	// on PR #126: variant lookup non-determinism could stream the
	// wrong sidecar from /v1/download.)
	v, err := scanVariantRow(s.db.QueryRowContext(ctx, getVariantSQL, sourcePath, variantID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &v, nil
}

// LookupVariant fetches a variant by an iOS-shaped sourcePath
// (lowercase + leading slash from `share.normalize(path:)`) and
// resolves it against the manifest's case-preserved
// `track_variants.source_path`. Returns (nil, nil) if absent.
//
// Same two-stage lookup as `LookupTrack`: exact first
// (cheap + correct on case-sensitive filesystems where two
// case-colliding distinct rows could otherwise alias), then
// `LOWER(source_path) = LOWER(?)` falling back via the v3
// migration's `idx_track_variants_source_path_lower` functional
// index. Use this when the caller hands in iOS-shaped paths;
// internal callers that walk the canonical PRIMARY KEY should
// stay on `GetVariant`. (Qodo on PR #126: the upscale freshness
// check is the canonical caller — it follows a `LookupTrack` and
// must agree with it on which row is being inspected.)
func (s *Store) LookupVariant(ctx context.Context, sourcePath, variantID string) (*VariantRow, error) {
	if v, err := s.GetVariant(ctx, sourcePath, variantID); err != nil || v != nil {
		return v, err
	}
	cleaned := normalizePathForLookup(sourcePath)
	if cleaned == sourcePath {
		return s.lookupVariantByLowerCase(ctx, cleaned, variantID)
	}
	if v, err := s.GetVariant(ctx, cleaned, variantID); err != nil || v != nil {
		return v, err
	}
	return s.lookupVariantByLowerCase(ctx, cleaned, variantID)
}

func (s *Store) lookupVariantByLowerCase(ctx context.Context, cleanedSourcePath, variantID string) (*VariantRow, error) {
	// Same fail-closed-on-ambiguity contract as
	// `lookupTrackByLowerCase` — see that function's comment for
	// the case-collision rationale. Two distinct case-colliding
	// `track_variants.source_path` rows under the same
	// `variant_id` would otherwise let LIMIT 1 stream the wrong
	// sidecar from /v1/download. (CodeRabbit on PR #126.)
	rows, err := s.db.QueryContext(ctx, lookupVariantByLowerCaseSQL, cleanedSourcePath, variantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		// rows.Err() distinguishes a genuine empty result from an
		// iteration error (transient SQLite I/O / malformed index); a
		// missing check silently misreads a real error as "no variant",
		// failing the download or re-creating the sidecar. (DeepSeek review.)
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return nil, nil
	}
	v, err := scanVariantRow(rows)
	if err != nil {
		return nil, err
	}
	if rows.Next() {
		logger.Warn("LookupVariant: case-folded fallback is ambiguous, refusing to pick a row",
			"sourcePath", cleanedSourcePath, "variantID", variantID)
		return nil, nil
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return &v, nil
}

// AllVariants returns every row in track_variants, fresh or stale. Used
// by `bridge upscale --gc` to drive the mark-and-sweep against the on-disk
// variants directory, by the integrity watchers (both sweeps read the
// full row now — the forward one used to take a bare `sidecar_path`
// projection, AllSidecarPaths, which could not carry the source identity
// its known set needs to name each row's canonical path), by the deletion
// of every variant, by `bridge variants move` and by `bridge doctor`. What
// a DLNA player is offered is FreshVariants'.
//
// **Why a single SELECT, no explicit transaction**: SQLite in WAL
// mode (the project default — see `internal/manifest/migrations`) gives
// every SELECT a consistent snapshot via its built-in MVCC; the bare
// query produces a point-in-time view without blocking writers, which
// is exactly the guarantee the sweepers need to safely diff against
// the filesystem. An explicit `BEGIN DEFERRED` would only matter for
// multi-statement consistency, which this single projection doesn't
// need.
func (s *Store) AllVariants(ctx context.Context) ([]VariantRow, error) {
	return s.listVariantRows(ctx, allVariantsSQL)
}

// FreshVariants returns AllVariants' rows, in its order, less the stale
// ones: a rendition is fresh while its track row records the version of the
// source it was made from (renditionFreshSQL). A file that was replaced or
// retagged and then scanned leaves its renditions stale until they are
// rendered again, and a stale one can hold another recording than the title
// it stands under, so this is what the DLNA adapter reads (backlog B1862).
//
// The track is asked for in an EXISTS, not joined: `tracks` has columns of
// the same names, which would make variantRowSelect's ambiguous.
func (s *Store) FreshVariants(ctx context.Context) ([]VariantRow, error) {
	return s.listVariantRows(ctx, freshVariantsSQL)
}

// listVariantRows reads every row query selects, one of the two statements
// above.
func (s *Store) listVariantRows(ctx context.Context, query string) ([]VariantRow, error) {
	rows, err := s.db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []VariantRow{}
	for rows.Next() {
		v, err := scanVariantRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// acceptCaseExactVariants filters a folded candidate set down to the
// rows whose source_path matches `want` EXACTLY, once both sides are
// NFC-composed.
//
// The two queries behind the variant-delete endpoint select with
// `unicode_lower(source_path)`, which does two jobs: Unicode case
// folding AND NFC composition. The composition is wanted and load-
// bearing — the scanner stores the on-disk form, which is NFD for
// anything from HFS+ or synced from a Linux/NAS, while iOS sends NFC,
// and without composing "every accented NFD path missed the LookupTrack
// / LookupVariant / LookupAnalysis fallback" (2026-07-21 review, M9).
// Going byte-exact in SQL would silently answer `deletedCount: 0` for
// every album with an accent in its path.
//
// The CASE FOLD is the half that must not reach a deletion.
// `subtreeLikePattern`'s own docblock says so: "Case-folding is the
// wrong answer for anything that writes, deletes, or decides a scope …
// a case-twin sibling directory is a DIFFERENT directory on a
// case-sensitive filesystem, and treating it as the same one is how rows
// and their on-disk sidecars got destroyed."
//
// So the query stays the relaxed CANDIDATE GENERATOR and the strictness
// moves here — the rule this repo already states for the enricher:
// relaxations belong in the query, strictness in the acceptance. Both
// sides go through the same `NFCCompose` that `unicodeLowerScalar`
// itself calls, so the generator and the acceptance cannot disagree
// about composition; the only thing acceptance adds is case.
//
// `match` receives the row's composed path and decides. Exact-equality
// and prefix callers differ only in that predicate.
//
// `rows[:0:0]` — a fresh backing array — and NOT the in-place `rows[:0]`
// filter that avoids the allocation (Gemini on #979). The in-place form
// is correct for both callers TODAY, because each builds `rows` locally
// and discards it. But this is a SHARED helper whose whole job is to
// decide what a destructive path may touch, and in-place filtering
// silently overwrites its input: a third caller that keeps the unfiltered
// slice — to log what was excluded, say — would read rewritten rows with
// no compile error and no test failure. The saving is one allocation of
// a handful of rows per request, against a function that is about to
// unlink files.
func acceptCaseExactVariants(rows []VariantRow, match func(composedPath string) bool) []VariantRow {
	out := rows[:0:0]
	for _, v := range rows {
		if match(NFCCompose(v.SourcePath)) {
			out = append(out, v)
		}
	}
	return out
}

// ListVariantsByPathPrefix returns every variant row whose
// source_path starts with `prefix` — CASE-EXACTLY, and NFC-insensitively.
// The SQL selects case-folded candidates via the project's
// `unicode_lower` scalar (which also NFC-composes, the half this lookup
// needs) and acceptCaseExactVariants then narrows to the rows whose
// composed path really is under `prefix`. A case-twin sibling directory
// is a DIFFERENT directory on a case-sensitive filesystem, and this
// result set is unlinked from disk. Used by the
// admin DELETE /v1/upscale/variants?prefix=<rel-path> route to
// resolve the deletion target set BEFORE unlinking sidecars from
// disk.
//
// `prefix` is escaped via `likeEscape` so a literal `%` or `_` in
// an album folder name (`Albums/20%_Hits/...`) does not match
// every album starting with `Albums/20`. The `ESCAPE '\'` clause
// pairs with the `likeEscape` helper.
//
// Empty `prefix` matches every row — caller is responsible for
// rejecting accidental deletes (the handler refuses an unscoped
// delete-all without an explicit `?confirm=true` query parameter).
//
// Returns `(out, rows.Err())` rather than `(out, nil)` — the
// caller-side cleanup loop hands real iterator errors back to the
// handler so a partial result never silently leaks. Hits the v4
// `idx_track_variants_source_path_unicode_lower` index.
func (s *Store) ListVariantsByPathPrefix(ctx context.Context, prefix string) ([]VariantRow, error) {
	// The helper appends its OWN separator, so a caller supplies the
	// folder name alone. Pre-fix this built a bare `prefix%`, which
	// over-matched every sibling sharing the name as a prefix:
	// `?prefix=Album` also reaped variants under `Album 2/`,
	// `Albums/`, `Album Live/`. Silent, and the files are gone.
	//
	// The API layer could not work around it either — validateRelativePath
	// rejects any prefix carrying a trailing slash (`cleaned != p`), so
	// there was no input that produced a correctly-scoped delete. Fixing
	// the query rather than loosening the validator keeps the primitive
	// safe for every future caller and leaves the 400 correct as-is.
	//
	// Same decide-after-trim rule as the four tracks-side prefix
	// helpers; empty stays "every row" for the delete-all path (the
	// handler gates that behind ?confirm=true).
	pattern, scoped := subtreeLikePattern(prefix)
	if !scoped {
		pattern = `%`
	}
	rows, err := s.db.QueryContext(ctx, listVariantsByPathPrefixSQL, pattern)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []VariantRow{}
	for rows.Next() {
		v, err := scanVariantRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if !scoped {
		// The delete-all shape, which the handler gates behind an
		// explicit ?confirm=true. Nothing to narrow.
		return out, nil
	}
	// Case-EXACT acceptance over the folded candidates. `?prefix=Jazz`
	// must not reap `jazz/` and `JAZZ/`, which are different real
	// directories on a case-sensitive filesystem — Linux, so the VPS,
	// the tenants and the Docker image.
	base := NFCCompose(strings.TrimRight(prefix, "/")) + "/"
	return acceptCaseExactVariants(out, func(p string) bool {
		return strings.HasPrefix(p, base)
	}), nil
}

// ListVariantsForPath returns every variant row whose source_path
// equals `sourcePath` — CASE-EXACTLY, and NFC-insensitively; see
// acceptCaseExactVariants for why those two differ and why the SQL still
// folds. PROTOCOL.md documents this endpoint's `?path=<rel>` as "the
// variants of one exact source track", which is now what it means.
//
// Deliberately NOT LookupVariant's semantics: that one is a READ and
// fails closed on ambiguity (exact first, folded fallback, LIMIT 2,
// "refusing to pick a row"). This feeds a DELETE, so it narrows rather
// than picks. Used by DELETE /v1/upscale/variants?path=<rel>
// — a single source file typically has 0 or 1 variants, but the
// schema doesn't enforce that (different `variant_id` values for
// the same source path coexist via the composite primary key) so
// this returns a slice rather than `*VariantRow`.
//
// Returns `(out, rows.Err())` — same iterator-error discipline as
// ListVariantsByPathPrefix.
func (s *Store) ListVariantsForPath(ctx context.Context, sourcePath string) ([]VariantRow, error) {
	rows, err := s.db.QueryContext(ctx, listVariantsForPathSQL, sourcePath)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []VariantRow{}
	for rows.Next() {
		v, err := scanVariantRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Case-EXACT acceptance. PROTOCOL.md documents this endpoint's
	// `?path=<rel>` as "the variants of ONE EXACT SOURCE TRACK"; the
	// folded query answered for `album/t.flac` as well as
	// `Album/T.flac`, and the handler unlinks every row it is handed.
	want := NFCCompose(sourcePath)
	return acceptCaseExactVariants(out, func(p string) bool { return p == want }), nil
}

// DeleteVariant removes one row by (source_path, variant_id) AND bumps
// the parent track row's `indexed_at` so iOS delta-sync sees the
// removal on the next manifest fetch. Both writes happen in a single
// transaction; `defer tx.Rollback()` is the structural unwind guarantee.
//
// **Skips the bump on a no-op delete** (RowsAffected==0): when the
// requested (source_path, variant_id) didn't exist, the variant set
// is unchanged and a manifest-churn-inducing indexed_at bump would be
// false signal to iOS clients (CodeRabbit + Gemini on PR #156).
//
// It deletes whatever the row records NOW. DELETE /v1/upscale/variants
// is the caller that names the row it means to remove. The serve reap
// of a rendition whose file a download found missing (api's files.go,
// backlog B251), the VariantWatcher and `bridge upscale --gc`'s reverse
// sweep (deleteMissingGCRows, backlog B250) delete through
// DeleteVariantIfUnchanged instead, which keeps a row another writer
// changed since it was looked up. This docblock said there were no
// production callers until backlog B204 (2026-10-02), and said the serve
// reap used this unconditional delete until B251.
//
// Holds `s.mu`. Caller is responsible for removing the on-disk sidecar
// file — same separation-of-concerns as DeleteTrack pre-cleanup.
func (s *Store) DeleteVariant(ctx context.Context, sourcePath, variantID string) error {
	_, err := s.deleteVariantRow(ctx, sourcePath,
		`DELETE FROM track_variants WHERE source_path = ? AND variant_id = ?`,
		sourcePath, variantID)
	return err
}

// ErrVariantChanged answers a delete of a variant row that is no longer the
// row the caller listed, or an update of its path: another writer changed it
// since (a `bridge variants move` gave it its new path, a render rewrote it, a
// sweep adopted it), or removed it. Nothing was written.
// UpdateVariantSidecarPath returns it, and an adoption then leaves the row to
// that writer (backlog B1829). DeleteVariantIfUnchanged returns it, and the
// VariantWatcher then leaves the row for its next tick, which lists it again
// and judges it as it is then; `bridge upscale --gc` keeps it the same way,
// for its next run (backlog B250). The serve reap answers the download 410 and
// publishes nothing (backlog B251).
var ErrVariantChanged = errors.New("manifest: variant changed since it was listed")

// DeleteVariantIfUnchanged is DeleteVariant for a row the caller judged from
// a listing: it deletes v's row (by v.SourcePath and v.VariantID) only while
// the row still records v.SidecarPath, v.SizeBytes and v.CreatedAt, and
// otherwise writes nothing and returns ErrVariantChanged. Every other field
// of v is ignored.
//
// Those three are what a writer moves. A move and an adoption rewrite
// sidecar_path (UpdateVariantSidecarPath), and a render rewrites the whole
// row (UpsertVariant), created_at with it: the time the render completed, in
// nanoseconds, so a render that wrote the same path and the same size (an
// unchanged source renders the same bytes) still reads as another row. The
// first two are also what the caller's verdict was taken from
// (integrity.LocateSidecar reads the recorded path and size), so a row that
// still records them is a row the verdict is about.
//
// The comparison is in the DELETE itself, one statement in the
// transaction that bumps the parent, so nothing a writer commits between
// the caller's last look and this delete can be deleted on the strength of
// that look, a writer in another process included (`bridge variants move`
// opens a store of its own, which s.mu does not reach). Until backlog B204
// (2026-10-02) the VariantWatcher deleted through DeleteVariant: a row the
// move relocated after the tick listed it read as gone at both places the
// tick looks, its old path and its canonical place under the variants
// directory (which is not the move's destination), and the tick deleted it
// with its file intact at the destination.
//
// Holds `s.mu`.
func (s *Store) DeleteVariantIfUnchanged(ctx context.Context, v VariantRow) error {
	n, err := s.deleteVariantRow(ctx, v.SourcePath, `
		DELETE FROM track_variants
		 WHERE source_path = ? AND variant_id = ?
		   AND sidecar_path = ? AND size_bytes = ? AND created_at = ?`,
		v.SourcePath, v.VariantID, v.SidecarPath, v.SizeBytes, v.CreatedAt)
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrVariantChanged
	}
	return nil
}

// deleteVariantRow runs one DELETE of a track_variants row (query, bound to
// args) and, when it removed the row, bumps sourcePath's indexed_at in the
// same transaction, returning how many rows it removed. The one body behind
// DeleteVariant and DeleteVariantIfUnchanged, which differ only in the
// statement's WHERE: two copies of the bump are the copy that drifts.
// Holds `s.mu`.
func (s *Store) deleteVariantRow(ctx context.Context, sourcePath, query string, args ...any) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	if rows > 0 {
		// Strictly-advancing indexed_at update, bumpIndexedAtByPathSQL —
		// see UpsertVariant for the full rationale. It clears the
		// library-wide max, so a clock equality (test injection,
		// low-resolution wall clock, rapid back-to-back variant writes)
		// still produces a strictly-greater indexed_at, keeping
		// `delta-sync WHERE indexed_at > since` reliable. (This comment
		// called it "the same CASE WHEN form" until 2026-10-02, the form
		// indexedAtAdvanceSQL's docblock records as dead.)
		now := s.now().UnixNano()
		if _, err := tx.ExecContext(ctx, bumpIndexedAtByPathSQL, now, sourcePath); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	if rows > 0 {
		s.noteLibrary(ctx)
	}
	return rows, nil
}

// UpdateVariantSidecarPath rewrites the `sidecar_path` of a single
// `track_variants` row keyed by `(source_path, variant_id)`, only while
// the row still names `recorded`, the path the caller read. Used by
// `bridge variants move` to update DB rows after a successful
// filesystem move/copy, and by every adoption of a file found at another
// path than its row's (integrity.LocateSidecar).
//
// The condition is an adoption's (backlog B1829). A sweep judges every row
// first and adopts at the end, and a render in between records the copy it has
// just published. Both used to write one path; since a copy can be found under
// the layout before the present one they differ, and an unconditional update
// pointed the row back at the older file. Compared in the UPDATE itself, as
// DeleteVariantIfUnchanged compares.
//
// **Does NOT bump the parent track's `indexed_at`** (unlike
// `UpsertVariant`). A path-only update doesn't change the variant's
// content from iOS's perspective; bumping indexed_at across 5000
// variants in one bulk operation would trigger a wasteful full
// delta-sync. Mirrors the same intent as `UpsertVariant`'s
// indexed_at bump, but in reverse — we explicitly skip it here.
//
// Returns ErrVariantChanged (wrapped), and writes nothing, when the keyed row
// names another path or doesn't exist.
func (s *Store) UpdateVariantSidecarPath(ctx context.Context, sourcePath, variantID, recorded, newSidecarPath string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.ExecContext(ctx, `
		UPDATE track_variants
		   SET sidecar_path = ?
		 WHERE source_path = ? AND variant_id = ? AND sidecar_path = ?
	`, newSidecarPath, sourcePath, variantID, recorded)
	if err != nil {
		return fmt.Errorf("update variant sidecar_path: %w", err)
	}
	// Check RowsAffected error explicitly (Gemini medium on PR D2):
	// an unchecked `res.RowsAffected()` that errors would silently
	// surface as ErrVariantChanged via the n == 0 fall-through,
	// masking the real driver-level failure.
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("rows affected: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("variant row for source=%q variant=%q: %w",
			sourcePath, variantID, ErrVariantChanged)
	}
	return nil
}

// UpdateAnalysisWaveformPath rewrites the `waveform_path` of a single
// `track_analysis` row keyed by `source_path`. The waveform twin of
// UpdateVariantSidecarPath, and it exists for exactly the same reason:
// a recorded sidecar path is a CLAIM about where the file was, never
// proof that it is gone.
//
// `waveform_path` is absolute under `<dataDir>/waveforms`, so moving the
// data directory leaves every row reading ENOENT while every curve sits,
// byte-identical, at its source-mirrored place under the CURRENT one.
// The variants half of that has three reapers and an adoption; waveforms
// had neither, and the analysis skip gate keys on the SOURCE's mtime and
// size rather than on the sidecar, so a moved tree never regenerates
// either: the whole cache becomes 410s that stay 410s. (The follow-up
// #937 named, tracked as #938.)
//
// **Does NOT bump the parent track's `indexed_at`**, for UpdateVariant-
// SidecarPath's reason: a path correction changes nothing iOS can see,
// and bumping it across a whole relocated library would push a delta row
// to every paired device to say so.
//
// Returns `sql.ErrNoRows` (wrapped) when the keyed row doesn't exist.
func (s *Store) UpdateAnalysisWaveformPath(ctx context.Context, sourcePath, newWaveformPath string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.ExecContext(ctx, `
		UPDATE track_analysis
		   SET waveform_path = ?
		 WHERE source_path = ?
	`, newWaveformPath, sourcePath)
	if err != nil {
		return fmt.Errorf("update analysis waveform_path: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("rows affected: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("analysis row not found for source=%q: %w", sourcePath, sql.ErrNoRows)
	}
	return nil
}

// CountVariantsNotUnderPrefix returns (count, totalSizeBytes) of
// variants whose sidecar_path is NOT a descendant of `prefix`. Used
// by the admin variants-dir endpoint to surface a "Migrate legacy
// variants (N)" affordance without dragging every row into memory.
//
// `prefix` MUST end with the platform path separator so the LIKE
// pattern matches only true descendants (`/data/transcoded/` matches
// `/data/transcoded/foo.flac` but not `/data/transcoded2/...`). Empty
// `prefix` returns the total count + size (every variant is "not
// under empty").
//
// Implemented as a single COALESCE-aggregate query — O(rows scanned)
// inside SQLite vs the prior in-Go AllVariants + loop approach which
// allocated every VariantRow into the admin handler's working set
// while holding `s.mu`. Gemini medium on PR D2.
func (s *Store) CountVariantsNotUnderPrefix(ctx context.Context, prefix string) (int, int64, error) {
	var (
		count int
		bytes sql.NullInt64
	)
	// Empty prefix → every variant is "not under empty" (documented
	// contract above). The NOT LIKE path below would build pattern `%`,
	// match every row, and return 0 — contradicting the doc. The sole
	// production caller (countLegacyVariants) guards "" today; this
	// honours the contract for any future caller. (DeepSeek review.)
	if prefix == "" {
		row := s.db.QueryRowContext(ctx,
			`SELECT COUNT(*), COALESCE(SUM(size_bytes), 0) FROM track_variants`)
		if err := row.Scan(&count, &bytes); err != nil {
			return 0, 0, fmt.Errorf("count variants (empty prefix): %w", err)
		}
		return count, bytes.Int64, nil
	}
	// Escape LIKE metacharacters (% and _) in the prefix so a literal
	// underscore in the operator's path doesn't false-match. The
	// existing `likeEscape` helper handles the prefix sanitisation
	// the rest of the manifest already uses.
	pattern := likeEscape(prefix) + `%`
	row := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*), COALESCE(SUM(size_bytes), 0)
		  FROM track_variants
		 WHERE sidecar_path NOT LIKE ? ESCAPE '\'
	`, pattern)
	if err := row.Scan(&count, &bytes); err != nil {
		return 0, 0, fmt.Errorf("count variants not under prefix: %w", err)
	}
	return count, bytes.Int64, nil
}

// CountVariants returns (rowCount, totalSizeBytes) across the
// whole `track_variants` table. Used by the admin console's
// upscale stats card. Single SQL aggregate — cheap even on
// large tables.
//
// Returns (0, 0, nil) when the table is empty (or the upscale
// feature has never been used). Errors propagate; the admin
// handler degrades to "stats unavailable" on failure.
func (s *Store) CountVariants(ctx context.Context) (int, int64, error) {
	var (
		count int
		bytes sql.NullInt64
	)
	row := s.db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(size_bytes), 0) FROM track_variants`)
	if err := row.Scan(&count, &bytes); err != nil {
		return 0, 0, err
	}
	return count, bytes.Int64, nil
}

// AnyVariantExists reports whether the library holds a single generated
// sidecar, of any kind.
//
// EXISTS rather than CountVariants, and the difference is the whole
// point: this answers a yes/no that SQLite settles with one index probe
// and an early exit, where a COUNT walks every row of a table that has
// one per generated file. The caller asks it on a page load to decide
// whether a much more expensive question is worth asking at all, so it
// must not itself scale with the thing it is trying to avoid.
//
// Read-only; no s.mu.
func (s *Store) AnyVariantExists(ctx context.Context) (bool, error) {
	var any bool
	row := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM track_variants)`)
	if err := row.Scan(&any); err != nil {
		return false, err
	}
	return any, nil
}

// VariantRecordedUnder reports whether the catalog records a rendition whose
// sidecar path is below dir, an absolute directory: the evidence that dir held
// renditions, which a render asks for before it writes into a variants
// directory that reads as a volume not mounted (backlog B727). A row recorded
// under another directory (a variants directory set to a new one, its
// renditions not moved yet) is no evidence for dir. The bounds are a range on
// the recorded path, never LIKE: dir's own spelling and the platform's
// separator, below the character after the separator ('0' after '/', ']'
// after '\'), a trailing separator trimmed before the bounds append their
// own, compared as this platform's volumes compare names (volumesFoldCase):
// byte for byte on Linux, and folded on Windows and macOS (unicode_lower on
// both sides), where a variants directory spelled in another case since its
// renditions were recorded is the same directory (backlog B727's second
// round). EXISTS, so a match ends the read; no index serves sidecar_path, or
// its fold, and the one caller asks only once the directory has read as away.
// Read-only; no s.mu.
func (s *Store) VariantRecordedUnder(ctx context.Context, dir string) (bool, error) {
	return s.variantRecordedUnder(ctx, dir, filepath.Separator, volumesFoldCase)
}

// volumesFoldCase is whether this platform's volumes compare names without
// regard to case by default: NTFS on Windows, APFS and HFS+ on macOS. Its
// limits are backlog B784.
var volumesFoldCase = runtime.GOOS == "windows" || runtime.GOOS == "darwin"

// variantRecordedUnder is VariantRecordedUnder on a platform whose separator
// is sep, and whose volumes compare names without regard to case where fold
// is set, so a test asks either shape on every platform. Folded, both bounds
// go through pathFold, which unicode_lower applies to each recorded path, and
// which changes neither separator nor the character after it.
func (s *Store) variantRecordedUnder(ctx context.Context, dir string, sep rune, fold bool) (bool, error) {
	if dir == "" {
		return false, nil
	}
	base := strings.TrimRight(dir, string(sep))
	lo, hi := base+string(sep), base+string(sep+1)
	query := `
		SELECT EXISTS(SELECT 1 FROM track_variants
		 WHERE sidecar_path COLLATE BINARY >= ? AND sidecar_path COLLATE BINARY < ?)`
	if fold {
		lo, hi = pathFold(lo), pathFold(hi)
		query = `
		SELECT EXISTS(SELECT 1 FROM track_variants
		 WHERE unicode_lower(sidecar_path) >= ? AND unicode_lower(sidecar_path) < ?)`
	}
	var held bool
	row := s.db.QueryRowContext(ctx, query, lo, hi)
	if err := row.Scan(&held); err != nil {
		return false, fmt.Errorf("variants recorded under the variants directory: %w", err)
	}
	return held, nil
}

// AnalysisRow is the on-disk record for one track's offline audio
// analysis (the `track_analysis` table). Phase 1 carries the waveform
// sidecar pointer + content tag + freshness fields; a later phase adds
// the signal-derived scalar columns. Constructed by the analyze
// package when a `bridge analyze` job completes; read by the
// `/v1/waveform` handler, the manifest read-splice (waveform_tag only),
// and `bridge analyze --gc`.
type AnalysisRow struct {
	SourcePath    string
	WaveformPath  string // absolute on-disk sidecar path (authoritative)
	WaveformTag   string // 8 hex of sidecar bytes' SHA-256 (iOS cache key)
	WaveformSize  int64
	SourceMTimeNS int64
	SourceSize    int64
	SchemaVersion string
	CreatedAt     int64

	// ReplayGainTrackDB is the EBU R128 / ReplayGain 2.0 track gain in dB
	// (gain to the -18 LUFS reference), or nil when loudness hasn't been
	// computed for this row. nil is load-bearing: the scan-skip gate
	// re-analyzes a waveform-fresh row whose loudness is nil, so a library
	// analyzed before the loudness column existed backfills on the next
	// pass. Spliced onto Track.ReplayGainTrackDB at read time only when
	// the source carries no ReplayGain tag.
	ReplayGainTrackDB *float64

	// KeyRoot (tonic 0..11, C=0) + KeyMode ("major"/"minor") are the
	// estimated musical key; BPM is the estimated tempo. All nil/"" when
	// not estimated. Spliced at read time: KeyRoot/KeyMode always (no tag
	// source today), BPM only when the source has no BPM tag.
	KeyRoot *int
	KeyMode string
	BPM     *int

	// The wf4 quality scalars (all analysis-only, no tag source):
	// TruePeakDB — BS.1770-style 4x-oversampled true peak in dB of the
	// 48 kHz analysis rendering; DRScore — the community DR value;
	// AudioMD5State — "" / "verified" / "mismatch" (FLAC STREAMINFO
	// audio-checksum verification; see internal/analyze/flacmd5.go for
	// the failure direction).
	TruePeakDB    *float64
	DRScore       *int
	AudioMD5State string

	// BandwidthHz is the highest frequency the file actually carries, or
	// nil for NO ANSWER — which includes the routine case where the
	// content reaches the analyser's own 24 kHz ceiling. A row with a
	// Spectrum and a nil BandwidthHz is complete, not partial. Spliced
	// onto Track.BandwidthHz at read time.
	BandwidthHz *int

	// Spectrum is the 84-byte `1BSP` curve (60 log-spaced bands + the
	// measured scalars), served verbatim by GET /v1/spectrum. nil when the
	// row predates the measurement or the track was too short to average.
	Spectrum []byte

	// AudioMD5Attempts counts MD5 passes that failed for a reason that
	// says nothing about the file. READ-ONLY on the row: producers
	// leave it zero and UpsertAnalysis computes the stored value from
	// AudioMD5Retryable, inside the same lock as the existing-row read,
	// so two analyses of one path can't both increment from the same
	// starting value.
	//
	// At AudioMD5MaxAttempts the row stops asking and the "" verdict is
	// final. A permanent verdict jumps straight to the cap rather than
	// counting up — same gate, no extra column, and WantsAudioMD5Retry
	// is the only thing that reads either.
	AudioMD5Attempts int

	// AudioMD5Retryable is WRITE-INTENT, not state: set by the producer
	// to say this run's empty verdict was "could not ask" rather than
	// "cannot be verified". Never populated on read — reading it back
	// would invite treating it as the stored value, which it is not.
	AudioMD5Retryable bool
}

// AudioMD5MaxAttempts bounds how many times a FLAC whose audio-MD5 pass
// keeps failing transiently is re-analysed before its "" verdict is
// taken as final.
//
// 3, matching the pairing store's revoke retries; the booklet checker's
// 8 is the other precedent but suits a cheap HTTP HEAD, and each retry
// here is a full decode of the file. Three covers the realistic
// transient — a saturated pool, a mount blinking, one OOM kill — without
// letting a genuinely undecodable file cost more than a few passes
// before it settles on the same permanent answer it has today.
const AudioMD5MaxAttempts = 3

// WantsAudioMD5Retry reports whether this row's audio-MD5 verdict is
// still worth another attempt: empty (nothing learned) and under the
// cap.
//
// The analysis scan-skip gate consults this, which is the whole point —
// mtime, size and schema version are all unchanged for these rows, so
// without it the row is skipped forever and a transient failure becomes
// permanent. Nil-safe so the gate can call it on a lookup that missed.
func (r *AnalysisRow) WantsAudioMD5Retry() bool {
	return r != nil && r.AudioMD5State == "" && r.AudioMD5Attempts < AudioMD5MaxAttempts
}

// intPtrEqual compares two optional ints by value (both nil equal, one nil
// not, else value compare) — the *int twin of float64PtrEqual.
func intPtrEqual(a, b *int) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// nullIntPtr lifts a scanned nullable INTEGER into the *int an AnalysisRow
// carries: NULL → nil, present → a fresh pointer.
func nullIntPtr(n sql.NullInt64) *int {
	if !n.Valid {
		return nil
	}
	v := int(n.Int64)
	return &v
}

// analysisScalarScan holds the nullable signal-derived columns for the
// three AnalysisRow read sites, so the NULL→pointer lifting lives in
// one place. Its fields are passed to Scan in analysisRowSelectSQL's
// column order (replaygain_track_db onward), then applyTo lifts them
// onto the row.
type analysisScalarScan struct {
	rg       sql.NullFloat64
	keyRoot  sql.NullInt64
	keyMode  sql.NullString
	bpm      sql.NullInt64
	truePeak sql.NullFloat64
	drScore  sql.NullInt64
	md5State sql.NullString
	// md5Attempts is NOT NULL DEFAULT 0 in the schema, but stays a
	// NullInt64 so the three read sites survive a hand-repaired DB (or
	// a future LEFT JOIN) that yields NULL — Valid==false lifts to 0,
	// which reads as "eligible for a retry" rather than erroring the
	// whole analysis lookup.
	md5Attempts sql.NullInt64
	bandwidthHz sql.NullInt64
	// spectrum is a []byte rather than sql.RawBytes: RawBytes aliases the
	// driver's own buffer and is only valid until the next Scan, and this
	// value outlives the row on AnalysisRow (the /v1/spectrum handler
	// serves it after the read returns).
	spectrum []byte
}

func (n *analysisScalarScan) applyTo(a *AnalysisRow) {
	a.ReplayGainTrackDB = nullFloatPtr(n.rg)
	a.KeyRoot = nullIntPtr(n.keyRoot)
	a.KeyMode = n.keyMode.String
	a.BPM = nullIntPtr(n.bpm)
	a.TruePeakDB = nullFloatPtr(n.truePeak)
	a.DRScore = nullIntPtr(n.drScore)
	a.AudioMD5State = n.md5State.String
	a.AudioMD5Attempts = int(n.md5Attempts.Int64)
	a.BandwidthHz = nullIntPtr(n.bandwidthHz)
	a.Spectrum = n.spectrum
}

// float64PtrEqual compares two optional float64s by value: both nil is
// equal, one nil is not, otherwise an exact value compare. Exact (no
// tolerance) is correct here because the same source file decodes
// deterministically to the same loudness, so an identical recompute
// yields the identical float.
func float64PtrEqual(a, b *float64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// nullFloatPtr lifts a scanned nullable REAL into the *float64 the
// AnalysisRow carries: NULL → nil, present → a fresh pointer.
func nullFloatPtr(n sql.NullFloat64) *float64 {
	if !n.Valid {
		return nil
	}
	v := n.Float64
	return &v
}

// analysisRowsEqual reports whether the analysis already on disk is
// identical to a freshly-computed one — same source freshness, same
// waveform sidecar, same schema, same loudness. Used by UpsertAnalysis to
// skip the `tracks.indexed_at` bump (and the write entirely) on an
// identical recompute, so a `bridge analyze --gc` / forced re-run can't
// trigger a 50k-track iOS delta-sync storm for no actual change (the PR
// #369 walkFieldsEqual lesson, applied to analysis). Loudness is part of
// the comparison so a loudness backfill (nil → value) on a waveform-fresh
// row still bumps indexed_at exactly once.
func analysisRowsEqual(a, b *AnalysisRow) bool {
	return a.WaveformPath == b.WaveformPath &&
		a.WaveformTag == b.WaveformTag &&
		a.WaveformSize == b.WaveformSize &&
		a.SourceMTimeNS == b.SourceMTimeNS &&
		a.SourceSize == b.SourceSize &&
		a.SchemaVersion == b.SchemaVersion &&
		float64PtrEqual(a.ReplayGainTrackDB, b.ReplayGainTrackDB) &&
		intPtrEqual(a.KeyRoot, b.KeyRoot) &&
		a.KeyMode == b.KeyMode &&
		intPtrEqual(a.BPM, b.BPM) &&
		float64PtrEqual(a.TruePeakDB, b.TruePeakDB) &&
		intPtrEqual(a.DRScore, b.DRScore) &&
		a.AudioMD5State == b.AudioMD5State &&
		intPtrEqual(a.BandwidthHz, b.BandwidthHz) &&
		bytes.Equal(a.Spectrum, b.Spectrum)
}

// audioMD5AttemptsEqual is deliberately NOT folded into
// analysisRowsEqual. The counter is internal retry bookkeeping with no
// wire presence, so the two questions it and analysisRowsEqual answer
// are different: "must we write the row" needs both, "must we bump
// indexed_at" needs only the visible half. Merging them would push a
// delta-sync to every paired client each time the counter moved — up to
// AudioMD5MaxAttempts times per affected FLAC, for a change no client
// can observe (Gemini on PR #632).
func audioMD5AttemptsEqual(a, b *AnalysisRow) bool {
	return a.AudioMD5Attempts == b.AudioMD5Attempts
}

// nextAudioMD5Attempts resolves the stored attempt counter for a fresh
// analysis result, given whatever is already on disk.
//
//   - A real verdict (verified / mismatch) clears the counter. The
//     question is answered, and clearing means a later source edit that
//     re-opens it starts from a full budget rather than an exhausted one.
//   - "Could not ask" (retryable) advances by one, saturating at the cap
//     so a long outage can't run the number away.
//   - "Cannot be verified" jumps straight to the cap. There is nothing
//     to retry — no stored checksum, an odd bit depth, an unknown sample
//     count, a length-mismatched decode — and counting up to it would
//     spend two more full decodes to reach the answer already in hand.
//
// `fresh` is the producer's row, whose AudioMD5Attempts is always zero;
// only AudioMD5Retryable is read from it. nil `existing` is a first
// analysis, which starts from zero.
func nextAudioMD5Attempts(existing, fresh *AnalysisRow) int {
	if fresh.AudioMD5State != "" {
		return 0
	}
	if !fresh.AudioMD5Retryable {
		return AudioMD5MaxAttempts
	}
	prior := 0
	if existing != nil {
		prior = existing.AudioMD5Attempts
	}
	if prior+1 > AudioMD5MaxAttempts {
		return AudioMD5MaxAttempts
	}
	return prior + 1
}

// UpsertAnalysis writes (or replaces) one `track_analysis` row AND
// bumps the parent track's `indexed_at` so iOS delta-sync surfaces the
// new `waveformTag` — BUT only when the computed values actually differ
// from what's stored. An identical recompute is a complete no-op (no
// write, no bump), so re-running analysis over an unchanged library
// doesn't churn the manifest. Both the row write and the bump run in
// one transaction under `s.mu` per the writer contract; the bump uses
// the same strictly-advancing CASE-WHEN form as UpsertVariant.
func (s *Store) UpsertAnalysis(ctx context.Context, a AnalysisRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Read the existing row inside the lock so the equality check and
	// the write are atomic vs. any concurrent writer (all serialised by
	// s.mu anyway, but the read-then-write stays consistent).
	existing, err := s.getAnalysisLocked(ctx, a.SourcePath)
	if err != nil {
		return err
	}

	// Resolve the audio-MD5 attempt counter from the producer's intent
	// plus what is already stored. Inside the lock, and BEFORE the
	// equality check, for two reasons: two analyses of one path can't
	// both increment from the same starting value, and a run whose only
	// change is the counter must still be recognised as a change (an
	// exhausted retry looks identical to its predecessor in every other
	// column, and skipping that write would leave the row asking
	// forever).
	a.AudioMD5Attempts = nextAudioMD5Attempts(existing, &a)

	// Two decisions, deliberately separate.
	//
	// `visibleSame` covers everything a client can observe. It gates the
	// indexed_at bump, so a change to the retry counter alone does NOT
	// re-send the track on every paired device's next delta-sync — that
	// counter is internal bookkeeping, and bumping for it would push up
	// to AudioMD5MaxAttempts spurious deltas per affected FLAC (the
	// PR #369 churn class, arriving by a new route).
	//
	// `counterSame` is why the row may still need writing when
	// `visibleSame` holds: on the tick that exhausts the retry budget
	// the counter is the ONLY column that changes, and skipping that
	// write would leave the row asking forever.
	visibleSame := existing != nil && analysisRowsEqual(existing, &a)
	counterSame := existing != nil && audioMD5AttemptsEqual(existing, &a)
	if visibleSame && counterSame {
		return nil // identical — no write, no indexed_at bump.
	}

	// Bind the optional scalars as NULL when absent. database/sql's
	// pointer handling is driver-dependent, so convert explicitly.
	var rgArg, keyRootArg, keyModeArg, bpmArg interface{}
	if a.ReplayGainTrackDB != nil {
		rgArg = *a.ReplayGainTrackDB
	}
	if a.KeyRoot != nil {
		keyRootArg = *a.KeyRoot
	}
	if a.KeyMode != "" {
		keyModeArg = a.KeyMode
	}
	if a.BPM != nil {
		bpmArg = *a.BPM
	}
	var truePeakArg, drScoreArg, md5StateArg interface{}
	if a.TruePeakDB != nil {
		truePeakArg = *a.TruePeakDB
	}
	if a.DRScore != nil {
		drScoreArg = *a.DRScore
	}
	if a.AudioMD5State != "" {
		md5StateArg = a.AudioMD5State
	}
	// Both stay NULL when absent, and their absence is meaningful — see
	// the AnalysisRow docblocks. A zero bandwidth would read as a real
	// measurement of 0 Hz.
	var bandwidthArg, spectrumArg interface{}
	if a.BandwidthHz != nil {
		bandwidthArg = *a.BandwidthHz
	}
	if len(a.Spectrum) > 0 {
		spectrumArg = a.Spectrum
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // no-op after Commit; structural rollback guarantee.
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO track_analysis
			(source_path, waveform_path, waveform_tag, waveform_size,
			 source_mtime_ns, source_size, schema_version, created_at,
			 replaygain_track_db, key_root, key_mode, bpm,
			 true_peak_db, dr_score, audio_md5_state, audio_md5_attempts,
			 bandwidth_hz, spectrum)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT (source_path) DO UPDATE SET
			waveform_path       = excluded.waveform_path,
			waveform_tag        = excluded.waveform_tag,
			waveform_size       = excluded.waveform_size,
			source_mtime_ns     = excluded.source_mtime_ns,
			source_size         = excluded.source_size,
			schema_version      = excluded.schema_version,
			created_at          = excluded.created_at,
			replaygain_track_db = excluded.replaygain_track_db,
			key_root            = excluded.key_root,
			key_mode            = excluded.key_mode,
			bpm                 = excluded.bpm,
			true_peak_db        = excluded.true_peak_db,
			dr_score            = excluded.dr_score,
			audio_md5_state     = excluded.audio_md5_state,
			audio_md5_attempts  = excluded.audio_md5_attempts,
			bandwidth_hz        = excluded.bandwidth_hz,
			spectrum            = excluded.spectrum
	`, a.SourcePath, a.WaveformPath, a.WaveformTag, a.WaveformSize,
		a.SourceMTimeNS, a.SourceSize, a.SchemaVersion, a.CreatedAt,
		rgArg, keyRootArg, keyModeArg, bpmArg,
		truePeakArg, drScoreArg, md5StateArg, a.AudioMD5Attempts,
		bandwidthArg, spectrumArg); err != nil {
		return err
	}
	// Bump only when something a client can see changed — see the
	// visibleSame / counterSame split above.
	if !visibleSame {
		now := s.now().UnixNano()
		if _, err := tx.ExecContext(ctx, bumpIndexedAtByPathSQL, now, a.SourcePath); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if !visibleSame {
		s.noteLibrary(ctx)
	}
	return nil
}

// GetAnalysis fetches one analysis row by exact source_path. Returns
// (nil, nil) when absent — same convention as GetVariant. Does NOT
// hold s.mu (reads are un-mutexed per the Store contract; WAL handles
// concurrent readers).
func (s *Store) GetAnalysis(ctx context.Context, sourcePath string) (*AnalysisRow, error) {
	return s.getAnalysisLocked(ctx, sourcePath)
}

// analysisRowSelectSQL is the one SELECT shared by the three AnalysisRow
// read sites (getAnalysisLocked, LookupAnalysis's case-folded fallback,
// AllAnalysisRows) — same shape as childTrackRowSelect. A single column
// list so the sites can't drift: the pre-#690 fallback omitted
// bandwidth_hz/spectrum precisely because the list was triplicated, and
// /v1/spectrum 404'd for case-fold-resolved tracks. Scan targets stay
// per-site; a column added here without its scan target fails loudly at
// query time (Scan arg-count mismatch), never as a silently-nil field.
const analysisRowSelectSQL = `
	SELECT source_path, waveform_path, waveform_tag, waveform_size,
	       source_mtime_ns, source_size, schema_version, created_at,
	       replaygain_track_db, key_root, key_mode, bpm,
	       true_peak_db, dr_score, audio_md5_state, audio_md5_attempts,
	       bandwidth_hz, spectrum
	FROM track_analysis`

// getAnalysisLocked is the shared row-fetch used by both the public
// GetAnalysis and the under-lock read inside UpsertAnalysis. It issues
// only a SELECT, so it's safe to call whether or not s.mu is held.
func (s *Store) getAnalysisLocked(ctx context.Context, sourcePath string) (*AnalysisRow, error) {
	var a AnalysisRow
	var sc analysisScalarScan
	err := s.db.QueryRowContext(ctx,
		analysisRowSelectSQL+` WHERE source_path = ?`, sourcePath).Scan(
		&a.SourcePath, &a.WaveformPath, &a.WaveformTag, &a.WaveformSize,
		&a.SourceMTimeNS, &a.SourceSize, &a.SchemaVersion, &a.CreatedAt,
		&sc.rg, &sc.keyRoot, &sc.keyMode, &sc.bpm,
		&sc.truePeak, &sc.drScore, &sc.md5State, &sc.md5Attempts,
		&sc.bandwidthHz, &sc.spectrum)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	sc.applyTo(&a)
	return &a, nil
}

// LookupAnalysis resolves an iOS-shaped source path (lowercase +
// leading slash from `share.normalize`) against the manifest's
// case-preserved `track_analysis.source_path`. Same two-stage shape as
// LookupVariant: exact first, then path-cleaned exact, then a
// fail-closed `unicode_lower` fold. The `/v1/waveform` handler is the
// canonical caller — it must agree with LookupTrack on which row it's
// inspecting.
func (s *Store) LookupAnalysis(ctx context.Context, sourcePath string) (*AnalysisRow, error) {
	if a, err := s.GetAnalysis(ctx, sourcePath); err != nil || a != nil {
		return a, err
	}
	cleaned := normalizePathForLookup(sourcePath)
	if cleaned != sourcePath {
		if a, err := s.GetAnalysis(ctx, cleaned); err != nil || a != nil {
			return a, err
		}
	}
	rows, err := s.db.QueryContext(ctx,
		analysisRowSelectSQL+`
		WHERE unicode_lower(source_path) = unicode_lower(?)
		LIMIT 2`, cleaned)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return nil, nil
	}
	var a AnalysisRow
	var sc analysisScalarScan
	if err := rows.Scan(
		&a.SourcePath, &a.WaveformPath, &a.WaveformTag, &a.WaveformSize,
		&a.SourceMTimeNS, &a.SourceSize, &a.SchemaVersion, &a.CreatedAt,
		&sc.rg, &sc.keyRoot, &sc.keyMode, &sc.bpm,
		&sc.truePeak, &sc.drScore, &sc.md5State, &sc.md5Attempts,
		&sc.bandwidthHz, &sc.spectrum); err != nil {
		return nil, err
	}
	sc.applyTo(&a)
	if rows.Next() {
		// Ambiguous case-fold — refuse to pick a row rather than serve
		// the wrong sidecar. Mirrors lookupVariantByLowerCase.
		logger.Warn("LookupAnalysis: case-folded fallback is ambiguous, refusing to pick a row",
			"path", sourcePath)
		return nil, nil
	}
	// A driver/I-O error during the ambiguity rows.Next() surfaces here,
	// not as a scan error — propagate it so a transient fault can't be
	// misread as "unambiguous row found". (CodeRabbit on #395.)
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return &a, nil
}

// CountWaveformsNotUnderPrefix returns how many `track_analysis` rows
// record a waveform sidecar whose path is NOT a descendant of `prefix`
// — the waveform twin of CountVariantsNotUnderPrefix, for `bridge
// doctor`'s sidecar-paths check. `waveform_path` is absolute under the
// dataDir that wrote it, so after a dataDir move every row names the old
// host's directory: the API answers 410 for each and the analysis skip
// gate (which reads the row, not the file) never regenerates them.
//
// Rows with an empty waveform_path are not counted: they
// record a failed or pending analysis, not a file somewhere else.
// `prefix` MUST end with the platform path separator, as its sibling
// requires; an empty prefix counts every row that has a waveform.
//
// Same `NOT LIKE` shape as the sibling, deliberately: this is a
// read-only diagnostic count, not a predicate that writes, deletes or
// bounds a scope (the rule that sends those to a byte range), and the
// two checks should agree with the console's "N legacy variants" number
// rather than fold differently from it.
func (s *Store) CountWaveformsNotUnderPrefix(ctx context.Context, prefix string) (int, error) {
	var count int
	if prefix == "" {
		if err := s.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM track_analysis WHERE waveform_path != ''`).Scan(&count); err != nil {
			return 0, fmt.Errorf("count waveforms (empty prefix): %w", err)
		}
		return count, nil
	}
	pattern := likeEscape(prefix) + `%`
	if err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		  FROM track_analysis
		 WHERE waveform_path != '' AND waveform_path NOT LIKE ? ESCAPE '\'
	`, pattern).Scan(&count); err != nil {
		return 0, fmt.Errorf("count waveforms not under prefix: %w", err)
	}
	return count, nil
}

// AllAnalysisRows returns every analysis row. Used by `bridge analyze
// --gc` to reconcile the on-disk waveform tree against the DB
// (mark-and-sweep of orphan sidecars). Reads are un-mutexed.
func (s *Store) AllAnalysisRows(ctx context.Context) ([]AnalysisRow, error) {
	rows, err := s.db.QueryContext(ctx, analysisRowSelectSQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AnalysisRow{}
	for rows.Next() {
		var a AnalysisRow
		var sc analysisScalarScan
		if err := rows.Scan(
			&a.SourcePath, &a.WaveformPath, &a.WaveformTag, &a.WaveformSize,
			&a.SourceMTimeNS, &a.SourceSize, &a.SchemaVersion, &a.CreatedAt,
			&sc.rg, &sc.keyRoot, &sc.keyMode, &sc.bpm,
			&sc.truePeak, &sc.drScore, &sc.md5State, &sc.md5Attempts,
			&sc.bandwidthHz, &sc.spectrum); err != nil {
			return nil, err
		}
		sc.applyTo(&a)
		out = append(out, a)
	}
	return out, rows.Err()
}

// DeleteAnalysis removes one analysis row and bumps the parent track's
// `indexed_at` so iOS drops the now-absent `waveformTag` on its next
// delta sync. Best-effort sidecar-file unlink is the caller's job (the
// row only stores the path). No-op (no bump) when the row is absent, so
// a `--gc` pass that finds nothing to delete doesn't churn the
// manifest. Holds `s.mu` per the writer contract.
func (s *Store) DeleteAnalysis(ctx context.Context, sourcePath string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	deleted, err := s.deleteAnalysisTx(ctx, tx, sourcePath)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if deleted {
		s.noteLibrary(ctx)
	}
	return nil
}

// deleteAnalysisTx is the body DeleteAnalysis shares with
// RecordAnalysisFailure: the row and the bump, on the caller's transaction. It
// goes by the path alone, whatever version the row is of, so a caller that
// means one version asks for it first. It reports whether there was a row; the
// caller holds s.mu, and notes the change once its commit has landed.
//
// It reads the clock itself, once the row is gone and right before the bump,
// and takes no stamp from a caller. A sync can begin, and read the row, while a
// caller waits for s.mu or while the DELETE runs, since a read waits for no
// writer. Its client's next cursor is the client's clock at that beginning
// (indexedAtAdvanceSQL), so a stamp from before it never tells that client that
// the row has gone.
func (s *Store) deleteAnalysisTx(ctx context.Context, tx dbTx, sourcePath string) (bool, error) {
	res, err := tx.ExecContext(ctx, `DELETE FROM track_analysis WHERE source_path = ?`, sourcePath)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err // don't silently treat a driver fault as "nothing deleted"
	}
	if n == 0 {
		return false, nil // nothing deleted → no bump.
	}
	now := s.now().UnixNano()
	if _, err := tx.ExecContext(ctx, bumpIndexedAtByPathSQL, now, sourcePath); err != nil {
		return false, err
	}
	return true, nil
}

// AnalysisCoverage is the whole-library analysed-vs-eligible breakdown
// backing the admin Jobs page's coverage bar. Eligible = TotalLocal -
// DSDExcluded - WavPackAPEExcluded - ZeroByteExcluded; the buckets are
// DISJOINT in the analysis sweeper's own precedence order (DSD, then
// WavPack and Monkey's Audio, before zero-byte, matching
// collectAnalysisCandidates' control flow in cmd/bridge/analyze.go —
// pinned by the lockstep test there).
type AnalysisCoverage struct {
	// TotalLocal counts filesystem-backed tracks only — UPnP-routed
	// rows never resolve on disk and are never analysed.
	//
	// The sweeper agrees: it enumerates via Store.TrackPathsLocal,
	// which carries the same anti-join. It did NOT until that method
	// existed — it walked every row, so all 15,283 routed tracks on the
	// hybrid fixture landed in its `missing` bucket on every hourly
	// tick, and the Jobs page showed `total 15372, missing 13553`
	// directly beside this field reading 89. Keep the two enumerations
	// on the same predicate: they are rendered side by side, so a
	// divergence here is not a subtle inconsistency, it is one panel
	// contradicting the other.
	TotalLocal int
	// DSDExcluded: .dsf/.dff sources — sox can't decode 1-bit DSD, so
	// these are permanently out of scope, not a backlog.
	DSDExcluded int
	// WavPackAPEExcluded: WavPack and Monkey's Audio sources, by the path
	// as the client format gate reads it (formatgate.Gated; backlog B489).
	// The bridge serves them as they are and decodes nothing of theirs:
	// no decoder of the analysis pipeline is proven on them, and one that
	// decodes a hybrid WavPack file without its correction file reads
	// lossy audio as the file's. Out of scope, not a backlog.
	WavPackAPEExcluded int
	// ZeroByteExcluded: zero-byte sources (failed/incomplete uploads)
	// skipped at collection time. Size is the SCAN-TIME size.
	ZeroByteExcluded int
	// AnalysedFresh / AnalysedStale split eligible tracks' analysis
	// rows by schema version. APPROXIMATION, documented for the UI:
	// per-row disk mtime/size freshness (the sweeper's real skip gate)
	// is not SQL-computable, so a row whose source changed on disk
	// still counts as analysed here — the sweeper's last-run counts
	// are the exact truth.
	AnalysedFresh int
	AnalysedStale int
	// UnreadableExcluded: sources the decoders have refused
	// analysisFailureThreshold times running, against the version the
	// manifest currently holds, and which are not already counted as
	// analysed-fresh.
	//
	// SUBTRACTED from eligible, unlike the merely-recorded strikes
	// /api/stats reports. The difference is what the bridge is still
	// doing: a track on its first or second verdict is being retried and
	// belongs in the backlog; one past the threshold is not, and leaving
	// it there is what makes a coverage bar that can never reach 100% —
	// the "a shrinking backlog that never reaches zero has a visible
	// explanation" case SuppressedVariantFailureCount exists for.
	//
	// The not-already-analysed term keeps the arithmetic sound. A track can
	// be BOTH analysed-fresh here and suppressed: the third refusal keeps a
	// row of the version the track has, or of the file refused, and every row
	// where the host may have caused it (RecordAnalysisFailure). A row of the
	// file this one replaced reads as analysed-fresh too (this query is
	// schema-versioned, not mtime-aware, by documented approximation), until
	// the first refusal, from the third on, that can be about the file.
	// Counting a track in both would drive Eligible below Analysed and
	// render a negative remainder.
	UnreadableExcluded int
}

// AnalysisCoverage computes the coverage snapshot in ONE pass over
// tracks LEFT JOINed to track_analysis (PK source_path, ON DELETE
// CASCADE — deleted-track orphans can't exist; the join conditions
// additionally exclude analysis rows for tracks that have since become
// DSD/zero-byte, so analysed <= eligible holds by construction).
// Plain-column SQL (~ms at 20k rows) but call sites cache it behind a
// TTL + singleflight — the admin polls this.
func (s *Store) AnalysisCoverage(ctx context.Context, schemaVersion string) (AnalysisCoverage, error) {
	var c AnalysisCoverage
	// NUMBERED binds throughout. The cutoff arrived as a second parameter
	// beside an existing ?1, and mixing `?1` with bare `?` makes the bare
	// one index 2 by position — correct here today and silently wrong the
	// moment a term is inserted above it.
	//
	// The unreadable term COALESCEs its analysis-row columns and the four
	// above it do not, which looks inconsistent and is not. Those test
	// `ta.waveform_tag != ''` POSITIVELY, so a LEFT JOIN miss yields NULL,
	// the CASE takes ELSE, and the row scores 0 — exactly right for "is it
	// analysed". This one NEGATES that condition, and `NOT NULL` is still
	// NULL, so without the COALESCE every UNANALYSED track scored 0 for
	// suppression too: the term read 0 on the very population it exists to
	// count, with no error and a plausible-looking answer.
	// TestCoverageSubtractsTheGivenUpOnSet is what found it.
	row := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*),
		       COALESCE(SUM(CASE WHEN lower(t.path) LIKE '%.dsf' OR lower(t.path) LIKE '%.dff' THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN `+analysisGatedSQL+` THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN t.size = 0 AND NOT (lower(t.path) LIKE '%.dsf' OR lower(t.path) LIKE '%.dff' OR `+analysisGatedSQL+`) THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN ta.waveform_tag != '' AND ta.schema_version = ?1
		                          AND NOT (lower(t.path) LIKE '%.dsf' OR lower(t.path) LIKE '%.dff' OR `+analysisGatedSQL+` OR t.size = 0)
		                         THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN ta.waveform_tag != '' AND ta.schema_version != ?1
		                          AND NOT (lower(t.path) LIKE '%.dsf' OR lower(t.path) LIKE '%.dff' OR `+analysisGatedSQL+` OR t.size = 0)
		                          AND NOT `+analysisFailureSuppressedSQL2+`
		                         THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN `+analysisFailureSuppressedSQL2+`
		                          AND NOT (lower(t.path) LIKE '%.dsf' OR lower(t.path) LIKE '%.dff' OR `+analysisGatedSQL+` OR t.size = 0)
		                          AND NOT (COALESCE(ta.waveform_tag, '') != '' AND COALESCE(ta.schema_version, '') = ?1)
		                         THEN 1 ELSE 0 END), 0)
		FROM tracks t
		LEFT JOIN track_analysis ta ON ta.source_path = t.path
		WHERE NOT EXISTS (SELECT 1 FROM upnp_track_routing r WHERE r.source_path = t.path)`,
		schemaVersion, s.AnalysisFailureCutoff())
	if err := row.Scan(&c.TotalLocal, &c.DSDExcluded, &c.WavPackAPEExcluded, &c.ZeroByteExcluded,
		&c.AnalysedFresh, &c.AnalysedStale, &c.UnreadableExcluded); err != nil {
		return AnalysisCoverage{}, err
	}
	return c, nil
}

// analysisGatedSQL is true for a row of tracks as t that is a WavPack or
// Monkey's Audio file (ungatedPathSQLT's negation, formatgate.Gated), which
// the analysis sweep never decodes (AnalysisCoverage.WavPackAPEExcluded).
const analysisGatedSQL = `NOT ` + ungatedPathSQLT

// CountAnalysis returns (rows-with-a-waveform, total waveform bytes)
// for the analysis stats tile. Mirrors CountVariants' shape; degrades
// to "stats unavailable" on error at the handler. Reads un-mutexed.
func (s *Store) CountAnalysis(ctx context.Context) (int, int64, error) {
	var (
		count int
		bytes sql.NullInt64
	)
	row := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*), COALESCE(SUM(waveform_size), 0)
		FROM track_analysis WHERE waveform_tag != ''`)
	if err := row.Scan(&count, &bytes); err != nil {
		return 0, 0, err
	}
	return count, bytes.Int64, nil
}

// LyricsRow is one track_lyrics row.
type LyricsRow struct {
	SourcePath    string
	Format        string
	Synced        bool
	Body          string
	Language      string
	Source        string
	SidecarName   string
	Tag           string
	SourceMTimeNS int64
	SourceSize    int64
}

// localOutranksStored reports whether a freshly-extracted local document
// should displace the network document already in the row.
//
// STRICTLY better, never merely different: an equal rank leaves the stored row
// alone. The two never collide in practice — no local source shares a rank with
// a network one — but "not worse" would let an unknown future source with the
// fallback rank 99 sit equal to another and take the row on alternating scans,
// which is precisely the indexed_at flap this table has been bitten by before.
func localOutranksStored(local, stored string) bool {
	return lyrics.Source(local).Rank() < lyrics.Source(stored).Rank()
}

// writeLyricsRowTx persists t.lyrics inside the caller's transaction:
// upsert when present, DELETE when the extraction found none, and a
// strict-advance bump of the parent's indexed_at ONLY when the content
// tag changed (appeared, changed, or vanished) — a sidecar touch that left
// the body identical refreshes the staleness columns and nothing else, so
// the iOS delta carries exactly the rows whose lyricsTag moved.
func writeLyricsRowTx(ctx context.Context, tx dbTx, t *Track, now int64) (bool, error) {
	var oldTag, oldSource string
	hadRow := true
	err := tx.QueryRowContext(ctx, `SELECT tag, source FROM track_lyrics WHERE source_path = ?`,
		t.Path).Scan(&oldTag, &oldSource)
	if errors.Is(err, sql.ErrNoRows) {
		hadRow = false
	} else if err != nil {
		return false, err
	}
	// A NETWORK row is not this function's to reap or to overwrite on sight.
	//
	// Every branch below reasons from a local extraction: a document found in
	// the file or beside it, or the absence of one. That absence is evidence
	// about the FILE, and for a row Atlas supplied it is evidence about
	// nothing at all — so the unconditional DELETE that is right for a
	// vanished sidecar would, against a network row, reap the document on the
	// very next scan and every scan after it.
	//
	// Rank decides the rest. The local candidate takes the row only when it
	// OUTRANKS what is stored, which is the ladder's "timing outranks source"
	// rule doing the arbitration rather than a second copy of it here: an
	// unsynced embedded tag does not displace a synced Atlas document, and any
	// local document displaces plain `atlas`.
	networkHeld := hadRow && lyrics.Source(oldSource).IsNetwork()
	if networkHeld && (t.lyrics == nil || !localOutranksStored(t.lyrics.Source, oldSource)) {
		// Nothing client-visible changed, so indexed_at is untouched — the
		// row is byte-identical to what every paired device already holds.
		return false, nil
	}
	// Nor is a row from a file beside the track, where the folder was not
	// listed whole: the file may still be there. Its time moves back by a
	// nanosecond, so the next whole listing sends a scan back to a track that
	// was read meanwhile: sidecarLyricsDrifted compares the time exactly, and
	// GET /v1/lyrics, which allows two seconds, still serves the document.
	if t.folderNotListed && strings.HasPrefix(oldSource, "sidecar") {
		_, err := tx.ExecContext(ctx, `UPDATE track_lyrics SET source_mtime_ns = source_mtime_ns - 1 WHERE source_path = ?`, t.Path)
		return false, err
	}
	// The bump goes through the SHARED statement, never a hand-rolled CASE:
	// this writer's ONLY job is the bump, which is exactly what
	// bumpIndexedAtByPathSQL is for. The older
	// `CASE WHEN indexed_at >= ? THEN indexed_at + 1 ELSE ?` form advances
	// only past the row's OWN prior value and assigns the raw clock
	// otherwise, so a caller whose `now` sits at or below the library-wide
	// max lands every bumped row ON a cursor a client already holds and
	// `indexed_at > since` drops it — see indexedAtAdvanceSQL.
	// StampExtractorVersionBatch is precisely that shape: one `now` for the
	// whole batch, every lyrics-changed row bumped against it.
	bump := func() (bool, error) {
		if _, err := tx.ExecContext(ctx, bumpIndexedAtByPathSQL, now, t.Path); err != nil {
			return false, err
		}
		return true, nil
	}
	if t.lyrics == nil {
		if !hadRow {
			return false, nil
		}
		// A row exists and this extraction found nothing — drop it, INCLUDING
		// a `sidecar-rejected` row, whose tag is '' by construction. Gating
		// the early return on `oldTag == ""` instead of `!hadRow` conflated
		// "no row" with "an invisible row" and left the rejected row in place
		// forever; sidecarLyricsDrifted then saw a stored `sidecar-` source
		// with no sidecar on disk, reported drift, and re-extracted the audio
		// file on every scan for the rest of the library's life.
		if _, err := tx.ExecContext(ctx, `DELETE FROM track_lyrics WHERE source_path = ?`, t.Path); err != nil {
			return false, err
		}
		if oldTag == "" {
			return false, nil // never client-visible: nothing to sync
		}
		return bump()
	}
	l := t.lyrics
	synced := 0
	if l.Synced {
		synced = 1
	}
	if hadRow && oldTag == l.Tag {
		// Same client-visible document: refresh the provenance (and every
		// column the tag does not cover) without touching indexed_at.
		_, err := tx.ExecContext(ctx, `UPDATE track_lyrics SET format = ?, synced = ?, body = ?, language = ?,
			source = ?, sidecar_name = ?, source_mtime_ns = ?, source_size = ?
			WHERE source_path = ?`, l.Format, synced, l.Body, l.Language,
			l.Source, l.SidecarName, l.SourceMTimeNS, l.SourceSize, t.Path)
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO track_lyrics(source_path, format, synced, body, language, source, sidecar_name, tag,
		                         source_mtime_ns, source_size, indexed_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(source_path) DO UPDATE SET
			format = excluded.format, synced = excluded.synced, body = excluded.body,
			language = excluded.language, source = excluded.source, sidecar_name = excluded.sidecar_name,
			tag = excluded.tag, source_mtime_ns = excluded.source_mtime_ns,
			source_size = excluded.source_size, indexed_at = excluded.indexed_at`,
		t.Path, l.Format, synced, l.Body, l.Language, l.Source, l.SidecarName, l.Tag,
		l.SourceMTimeNS, l.SourceSize, now); err != nil {
		return false, err
	}
	// A `sidecar-rejected` row (empty tag) on a track that had none is not
	// a client-visible change — nothing to sync.
	if oldTag == l.Tag {
		return false, nil
	}
	return bump()
}

// Two FULL literals rather than a shared prefix + suffix: a concatenated
// query — even of two constants — trips SonarCloud's S2077 (the same class
// the deletion-journal SQL was hand-marked for); spelling both out costs
// one duplicated column list and nothing else.
const lyricsRowByPathSQL = `SELECT source_path, format, synced, body, language, source, sidecar_name, tag,
	source_mtime_ns, source_size FROM track_lyrics WHERE source_path = ?`

const lyricsRowByFoldedPathSQL = `SELECT source_path, format, synced, body, language, source, sidecar_name, tag,
	source_mtime_ns, source_size FROM track_lyrics
	WHERE unicode_lower(source_path) = unicode_lower(?) LIMIT 2`

func scanLyricsRow(sc interface{ Scan(dest ...any) error }) (*LyricsRow, error) {
	var l LyricsRow
	var synced int
	if err := sc.Scan(&l.SourcePath, &l.Format, &synced, &l.Body, &l.Language, &l.Source,
		&l.SidecarName, &l.Tag, &l.SourceMTimeNS, &l.SourceSize); err != nil {
		return nil, err
	}
	l.Synced = synced != 0
	return &l, nil
}

// GetLyrics is the exact-path read (nil, nil when the track has none).
func (s *Store) GetLyrics(ctx context.Context, sourcePath string) (*LyricsRow, error) {
	l, err := scanLyricsRow(s.db.QueryRowContext(ctx, lyricsRowByPathSQL, sourcePath))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return l, err
}

// LookupLyrics resolves an iOS-shaped path the way LookupAnalysis does:
// exact, then the normalized form, then a case-insensitive match that
// must be unambiguous.
func (s *Store) LookupLyrics(ctx context.Context, sourcePath string) (*LyricsRow, error) {
	if l, err := s.GetLyrics(ctx, sourcePath); err != nil || l != nil {
		return l, err
	}
	cleaned := normalizePathForLookup(sourcePath)
	if cleaned != sourcePath {
		if l, err := s.GetLyrics(ctx, cleaned); err != nil || l != nil {
			return l, err
		}
	}
	rows, err := s.db.QueryContext(ctx, lyricsRowByFoldedPathSQL, cleaned)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	l, err := scanLyricsRow(rows)
	if err != nil {
		return nil, err
	}
	if rows.Next() {
		return nil, nil // ambiguous under case folding — refuse to guess
	}
	return l, rows.Err()
}
