package manifest

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// firstIndexedBackfillChunk bounds one autocommit UPDATE so a library
// whose dates are still null does not grow the WAL by the whole table.
const firstIndexedBackfillChunk = 2000

// firstIndexedNullRowidsSQL is the fill's inner select. It is unordered:
// ORDER BY rowid makes SQLite skip idx_tracks_first_indexed_at_null.
// Rows that were filled leave the WHERE, so the loop still drains.
const firstIndexedNullRowidsSQL = `SELECT rowid FROM tracks WHERE first_indexed_at IS NULL LIMIT ?`

// firstIndexedBackfillSQL fills one chunk of rows whose date is still
// null. Its inner select is firstIndexedNullRowidsSQL.
const firstIndexedBackfillSQL = `UPDATE tracks SET first_indexed_at = CASE
		WHEN mtime_ns > 0 AND mtime_ns <= ? THEN mtime_ns
		ELSE ?
	END
	WHERE rowid IN (
		SELECT rowid FROM tracks
		WHERE first_indexed_at IS NULL
		LIMIT ?
	)`

// firstIndexedInsertNS is the INSERT arm's date. A caller that copied a
// previous date passes it; every other insert uses the store clock.
func firstIndexedInsertNS(carry, now int64) int64 {
	if carry > 0 {
		return carry
	}
	return now
}

// spliceFirstIndexedAt copies the column onto the wire field. A missing
// or non-positive value omits the field, which is how a row the backfill
// has not reached stays absent.
func spliceFirstIndexedAt(t *Track, ns sql.NullInt64) {
	if t == nil {
		return
	}
	if !ns.Valid || ns.Int64 <= 0 {
		t.FirstIndexedAt = nil
		return
	}
	at := time.Unix(0, ns.Int64).UTC()
	t.FirstIndexedAt = &at
}

// backfillFirstIndexedAt fills rows the column has not reached. A zero
// or future mtime becomes this store's clock. It does not assign
// indexed_at. Each statement covers one rowid chunk. The same fill runs
// at the end of every open, so a row a rolled-back binary inserted as
// NULL is filled when this binary opens the database again.
func (s *Store) backfillFirstIndexedAt(ctx context.Context) error {
	now := s.now().UnixNano()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		res, err := s.db.ExecContext(ctx, firstIndexedBackfillSQL, now, now, firstIndexedBackfillChunk)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return nil
		}
	}
}

// FirstIndexedAtReady reports whether every track row has a date. A
// failed count is not ready. The predicate matches the partial index.
func (s *Store) FirstIndexedAtReady(ctx context.Context) (bool, error) {
	if s == nil || s.db == nil {
		return false, sql.ErrConnDone
	}
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tracks WHERE first_indexed_at IS NULL`).Scan(&n)
	if err != nil {
		return false, err
	}
	return n == 0, nil
}

// carryKey is the root's folder name plus the path within that root.
// Both storage forms save and look that key up. A collapse keeps a row
// only when the stored path already begins with the surviving root's
// folder name, and leaves that path as the key. A name that is empty or
// contains a slash is refused.
func carryKey(path string, fromMultiRoot bool, rootBase string) (string, bool) {
	if rootBase == "" || strings.Contains(rootBase, "/") || path == "" {
		return "", false
	}
	if !fromMultiRoot {
		return rootBase + "/" + path, true
	}
	prefix := rootBase + "/"
	if !strings.HasPrefix(path, prefix) || len(path) == len(prefix) {
		return "", false
	}
	return path, true
}

// carrySnapshotSQL is the filesystem rows a root flip saves. Routed
// rows are not in it: no walk sees them, and a flip does not rewrite
// their paths.
const carrySnapshotSQL = `SELECT path, first_indexed_at FROM tracks
		WHERE first_indexed_at IS NOT NULL
		  AND NOT EXISTS (
		      SELECT 1 FROM upnp_track_routing WHERE source_path = tracks.path
		  )`

// carryUpsertSQL keeps the earlier date for a key and moves that key
// onto the generation this flip is writing.
const carryUpsertSQL = `INSERT INTO first_indexed_carry (path_key, first_indexed_at, generation, target_multi)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(path_key) DO UPDATE SET
			first_indexed_at = MIN(first_indexed_carry.first_indexed_at, excluded.first_indexed_at),
			generation = excluded.generation,
			target_multi = excluded.target_multi`

// carryQueryer is *sql.DB or *sql.Tx. The combined flip reads the
// snapshot on the same transaction as the wipe.
type carryQueryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func checkCarryRootBase(rootBase string) error {
	if rootBase == "" || strings.Contains(rootBase, "/") {
		return fmt.Errorf("first-indexed carry: root name %q", rootBase)
	}
	return nil
}

func collectCarryBest(ctx context.Context, q carryQueryer, fromMultiRoot bool, rootBase string) (map[string]int64, error) {
	rows, err := q.QueryContext(ctx, carrySnapshotSQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	best := map[string]int64{}
	for rows.Next() {
		var path string
		var ns int64
		if err := rows.Scan(&path, &ns); err != nil {
			return nil, err
		}
		key, ok := carryKey(path, fromMultiRoot, rootBase)
		if !ok || ns <= 0 {
			continue
		}
		if prev, seen := best[key]; !seen || ns < prev {
			best[key] = ns
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return best, nil
}

func carryTargetMulti(fromMultiRoot bool) int {
	if fromMultiRoot {
		return 0
	}
	return 1
}

// savedCarryCount is how many dates are already saved. A snapshot
// with no rows still moves those onto the new generation.
func savedCarryCount(ctx context.Context, q carryQueryer) (int, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM first_indexed_carry`).Scan(&n)
	return n, err
}

// writeCarryGeneration moves every saved row onto a new generation
// and upserts best. It does not commit. next is 0 when there is
// nothing to write.
func writeCarryGeneration(ctx context.Context, tx *sql.Tx, fromMultiRoot bool, best map[string]int64) (int64, error) {
	if len(best) == 0 {
		n, err := savedCarryCount(ctx, tx)
		if err != nil || n == 0 {
			return 0, err
		}
	}
	var maxGen sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT MAX(generation) FROM first_indexed_carry`).Scan(&maxGen); err != nil {
		return 0, err
	}
	next := int64(1)
	if maxGen.Valid {
		next = maxGen.Int64 + 1
	}
	targetMulti := carryTargetMulti(fromMultiRoot)
	if _, err := tx.ExecContext(ctx, `UPDATE first_indexed_carry SET generation = ?, target_multi = ?`, next, targetMulti); err != nil {
		return 0, err
	}
	stmt, err := tx.PrepareContext(ctx, carryUpsertSQL)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()
	for key, ns := range best {
		if _, err := stmt.ExecContext(ctx, key, ns, next, targetMulti); err != nil {
			return 0, err
		}
	}
	return next, nil
}

// recordFirstIndexedCarry snapshots filesystem rows before a root flip
// that changes the stored path form. fromMultiRoot is the form the rows
// have now. rootBase is the existing root's folder name when a second
// root is added, and the surviving root's folder name when several roots
// collapse to one. The saved key is that folder name plus the path
// within the root, in either form. A snapshot with no rows writes
// nothing when no dates are saved yet, and the returned generation is 0.
// When dates are already saved it moves them onto the new generation and
// the form this flip is heading toward, and does not delete the keys. A
// later record merges: it keeps the earlier date for a key. A production
// flip uses RecordFirstIndexedCarryAndWipe, which commits this snapshot
// and the wipe together. This stays unexported so a caller cannot record
// and wipe apart. A test that writes a row between the snapshot and the
// wipe, and the snapshot's own checks, call it.
func (s *Store) recordFirstIndexedCarry(ctx context.Context, fromMultiRoot bool, rootBase string) (int64, error) {
	if err := checkCarryRootBase(rootBase); err != nil {
		return 0, err
	}
	best, err := collectCarryBest(ctx, s.db, fromMultiRoot, rootBase)
	if err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(best) == 0 {
		n, err := savedCarryCount(ctx, s.db)
		if err != nil || n == 0 {
			return 0, err
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	next, err := writeCarryGeneration(ctx, tx, fromMultiRoot, best)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	noteRootFlipStage("record")
	return next, nil
}

// RecordFirstIndexedCarryAndWipe snapshots and wipes filesystem rows in
// one transaction. A failed or cancelled wipe rolls the snapshot back,
// including dates an earlier flip had already saved and this snapshot
// had moved onto its generation. The generation is returned only after
// the commit. Sidecar files are removed after that commit. fromMultiRoot
// and rootBase are recordFirstIndexedCarry's.
func (s *Store) RecordFirstIndexedCarryAndWipe(ctx context.Context, fromMultiRoot bool, rootBase string) (int64, error) {
	if err := checkCarryRootBase(rootBase); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	doomed, err := s.doomedFilesystemSidecars(ctx)
	if err != nil {
		return 0, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	best, err := collectCarryBest(ctx, tx, fromMultiRoot, rootBase)
	if err != nil {
		return 0, err
	}
	next, err := writeCarryGeneration(ctx, tx, fromMultiRoot, best)
	if err != nil {
		return 0, err
	}
	if next > 0 {
		noteRootFlipStage("record")
		if err := ctx.Err(); err != nil {
			return 0, err
		}
	}
	if err := deleteFilesystemRowsTx(ctx, tx, s.now().UnixNano()); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	noteRootFlipStage("wipe")
	removeSidecarFiles(doomed)
	return next, nil
}

// rootFlipStage is a test hook. Production leaves it unset. A test
// sets it to cancel the request at a named stage. See
// SetRootFlipStageHookForTest.
var rootFlipStage atomic.Value // func(string)

// SetRootFlipStageHookForTest installs fn. "record" runs after
// recordFirstIndexedCarry commits, and after
// RecordFirstIndexedCarryAndWipe has staged its snapshot and before
// that transaction commits, so a cancel there rolls the snapshot back
// with the wipe. "wipe" runs after the wipe commits. The hook runs
// under the store lock and must not touch the database.
func SetRootFlipStageHookForTest(fn func(string)) {
	if fn == nil {
		rootFlipStage.Store((func(string))(nil))
		return
	}
	rootFlipStage.Store(fn)
}

func noteRootFlipStage(stage string) {
	fn, _ := rootFlipStage.Load().(func(string))
	if fn != nil {
		fn(stage)
	}
}

// abandonCarryTimeout bounds the retarget of a flip the request did not
// finish. The request context may already be cancelled.
const abandonCarryTimeout = 5 * time.Second

// RetargetFirstIndexedCarry points a generation at the form the library
// still has, after the wipe succeeded and the config save did not. The
// compensating scan, or the next scan, then copies the dates and clears
// those it is done with (settleFirstIndexedCarry). toMulti is false when
// the library is still a single root. A cleanup error is logged and does
// not replace the save error.
func (s *Store) RetargetFirstIndexedCarry(ctx context.Context, generation int64, toMulti bool) {
	if s == nil || generation <= 0 {
		return
	}
	target := 0
	if toMulti {
		target = 1
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), abandonCarryTimeout)
	defer cancel()
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.ExecContext(cctx,
		`UPDATE first_indexed_carry SET target_multi = ? WHERE generation = ?`,
		target, generation); err != nil {
		logger.Warn("first-indexed carry: could not retarget an abandoned flip", "generation", generation, "err", err)
	}
}

// savedDates is what one full scan found that says which saved dates it is
// done with. A date goes once its track has a filesystem row, or once the
// scan can say that the file is gone or its folder no longer in the library.
// It never goes because a scan ended: the dates of a folder that is away
// wait for a scan that sees it.
type savedDates struct {
	generation int64
	// base is the folder name of the one library root, which its stored
	// paths leave out. It is empty with several, where the stored path is
	// the key.
	base string
	// roots is every library root of the scan by its folder name, true for
	// one the walk found no library content in and that holds no
	// .bridge-allow-empty.
	roots         map[string]bool
	seen          map[string]struct{}
	errorSubtrees map[string]struct{}
	sacdRead      map[string]map[string]struct{}
}

// waits reports whether the date saved under key stays for a later scan. It
// is asked of a date whose track has no row.
//
// The key's folder name comes before everything else. A change of folders
// moves every date still waiting onto its generation, those of a folder
// that has left the library among them, and without that name such a key
// can match a path of the folder that stayed.
//
// The date then stays while the scan cannot say that the file is gone: the
// walk could not read the folder it is in, or found nothing in the whole
// library folder; the walk saw the file, but its read failed or its batch
// was not written; or the walk saw the SACD image the track is in, and no
// completed read of the image left the track out.
func (d *savedDates) waits(key string) bool {
	folder, path, _ := strings.Cut(key, "/")
	empty, inLibrary := d.roots[folder]
	if !inLibrary {
		return false
	}
	if d.base == "" {
		path = key
	}
	if empty || isUnderErroredSubtree(path, d.errorSubtrees) {
		return true
	}
	if _, ok := d.seen[path]; ok {
		return true
	}
	if container, ok := SACDVirtualContainer(path); ok {
		if _, ok := d.seen[container]; ok {
			tracks, read := d.sacdRead[container]
			_, gave := tracks[path]
			return !read || gave
		}
	}
	return false
}

// spentCarrySQL deletes a generation's dates whose track has a filesystem
// row, in a library of several folders, where the stored path is the key. A
// media server's row at that path is not the file's (carrySnapshotSQL).
const spentCarrySQL = `DELETE FROM first_indexed_carry
	WHERE generation = ?
	  AND EXISTS (
	      SELECT 1 FROM tracks
	      WHERE tracks.path = first_indexed_carry.path_key
	        AND NOT EXISTS (
	            SELECT 1 FROM upnp_track_routing WHERE source_path = tracks.path
	        )
	  )`

// spentCarryOneRootSQL is spentCarrySQL for a library of one folder, whose
// stored path is the key without the folder's name and the slash. It binds
// that name three times, after the generation. The key is cut rather than
// the path extended, so that the lookup uses the index on tracks.path.
const spentCarryOneRootSQL = `DELETE FROM first_indexed_carry
	WHERE generation = ?
	  AND path_key COLLATE BINARY >= ? || '/'
	  AND path_key COLLATE BINARY < ? || '0'
	  AND EXISTS (
	      SELECT 1 FROM tracks
	      WHERE tracks.path = substr(first_indexed_carry.path_key, length(?) + 2)
	        AND NOT EXISTS (
	            SELECT 1 FROM upnp_track_routing WHERE source_path = tracks.path
	        )
	  )`

// settleFirstIndexedCarry deletes the saved dates the scan d describes is
// done with: those whose track has a row, which are nearly all of them after
// a healthy scan, and then those d does not let wait. One transaction does
// both, so a failure leaves every date for the next full scan.
func (s *Store) settleFirstIndexedCarry(ctx context.Context, d *savedDates) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if d.base == "" {
		_, err = tx.ExecContext(ctx, spentCarrySQL, d.generation)
	} else {
		_, err = tx.ExecContext(ctx, spentCarryOneRootSQL, d.generation, d.base, d.base, d.base)
	}
	if err != nil {
		return err
	}
	left, err := collectStringColumn(tx.QueryContext(ctx,
		`SELECT path_key FROM first_indexed_carry WHERE generation = ?`, d.generation))
	if err != nil {
		return err
	}
	stmt, err := tx.PrepareContext(ctx, `DELETE FROM first_indexed_carry WHERE path_key = ?`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, key := range left {
		if d.waits(key) {
			continue
		}
		if _, err := stmt.ExecContext(ctx, key); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// foldedFirstIndexedSQL is the subtree insert's fold. Both sides go
// through unicode_lower so the lookup is the expression
// idx_tracks_path_unicode_lower indexes. MIN of no rows is NULL.
const foldedFirstIndexedSQL = `SELECT MIN(first_indexed_at) FROM tracks
	WHERE unicode_lower(path) = unicode_lower(?)
	  AND first_indexed_at IS NOT NULL
	  AND NOT EXISTS (
	      SELECT 1 FROM upnp_track_routing WHERE source_path = tracks.path
	  )`

// earliestFoldedFirstIndexed is the earliest date among filesystem rows
// whose path folds to path. A subtree insert asks this once, for that
// path, through the path index.
func (s *Store) earliestFoldedFirstIndexed(ctx context.Context, path string) (int64, bool) {
	var ns sql.NullInt64
	err := s.db.QueryRowContext(ctx, foldedFirstIndexedSQL, path).Scan(&ns)
	if err != nil || !ns.Valid || ns.Int64 <= 0 {
		return 0, false
	}
	return ns.Int64, true
}

// firstIndexedSnap is the dates a scan's inserts may copy. A full scan
// publishes it before the workers start and releases it after they join.
// loaded is set only when both reads completed. generation and
// targetMulti describe the newest saved-date generation.
type firstIndexedSnap struct {
	multi       bool
	loaded      bool
	hasCarry    bool
	generation  int64
	targetMulti bool
	exact       map[string]struct{}
	folded      map[string]int64
	root        map[string]int64

	// sacdRead is the SACD images this scan read whole, by stored path, each
	// with the tracks it gave (noteSACDRead). The workers write it.
	sacdMu   sync.Mutex
	sacdRead map[string]map[string]struct{}
}

func (s *Store) loadFirstIndexedSnap(ctx context.Context, multiRoot bool) (*firstIndexedSnap, error) {
	snap := &firstIndexedSnap{
		multi:    multiRoot,
		exact:    map[string]struct{}{},
		folded:   map[string]int64{},
		root:     map[string]int64{},
		sacdRead: map[string]map[string]struct{}{},
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT path, first_indexed_at FROM tracks
		WHERE first_indexed_at IS NOT NULL
		  AND NOT EXISTS (
		      SELECT 1 FROM upnp_track_routing WHERE source_path = tracks.path
		  )`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var path string
		var ns int64
		if err := rows.Scan(&path, &ns); err != nil {
			_ = rows.Close()
			return nil, err
		}
		snap.exact[path] = struct{}{}
		if ns <= 0 {
			continue
		}
		key := pathFold(path)
		if prev, ok := snap.folded[key]; !ok || ns < prev {
			snap.folded[key] = ns
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	carried, err := s.db.QueryContext(ctx, `SELECT path_key, first_indexed_at, generation, target_multi FROM first_indexed_carry`)
	if err != nil {
		return nil, err
	}
	defer carried.Close()
	seenGen := false
	for carried.Next() {
		var key string
		var ns, gen, multi int64
		if err := carried.Scan(&key, &ns, &gen, &multi); err != nil {
			return nil, err
		}
		if ns > 0 && key != "" {
			snap.root[key] = ns
			snap.hasCarry = true
		}
		if !seenGen || gen > snap.generation {
			seenGen = true
			snap.generation = gen
			snap.targetMulti = multi != 0
		}
	}
	if err := carried.Err(); err != nil {
		return nil, err
	}
	snap.loaded = true
	return snap, nil
}

func (s *Scanner) publishFirstIndexed(ctx context.Context, multiRoot bool) {
	snap, err := s.store.loadFirstIndexedSnap(ctx, multiRoot)
	if err != nil {
		scanLogger.Warn("first-indexed snapshot", "err", err)
		s.firstIndexed = nil
		return
	}
	s.firstIndexed = snap
}

// releaseFirstIndexed drops the snapshot after the workers have joined, and
// returns what the saved dates it loaded are judged by. That is nil when
// this scan loaded none, or when the library is not yet in the form they
// were saved for. emptyRoots is the folder name of each root the walk found
// no library content in and that holds no .bridge-allow-empty.
func (s *Scanner) releaseFirstIndexed(roots []string, emptyRoots, seen, errorSubtrees map[string]struct{}) *savedDates {
	snap, base := s.firstIndexed, s.scanSingleRootBase
	s.firstIndexed, s.scanSingleRootBase = nil, ""
	if snap == nil || !snap.loaded || !snap.hasCarry || snap.multi != snap.targetMulti {
		return nil
	}
	names := make(map[string]bool, len(roots))
	for _, root := range roots {
		name := filepath.Base(root)
		_, empty := emptyRoots[name]
		names[name] = empty
	}
	return &savedDates{
		generation:    snap.generation,
		base:          base,
		roots:         names,
		seen:          seen,
		errorSubtrees: errorSubtrees,
		sacdRead:      snap.sacdRead,
	}
}

// noteSACDRead records that this scan has a complete answer about the SACD
// image at rel, and the tracks that gave: none for a file that is no SACD.
// A track of the image that is not among them was retired on purpose. A
// scan with no saved dates to judge keeps no note.
func (s *Scanner) noteSACDRead(rel string, tracks map[string]struct{}) {
	snap := s.firstIndexed
	if snap == nil || !snap.hasCarry {
		return
	}
	snap.sacdMu.Lock()
	defer snap.sacdMu.Unlock()
	snap.sacdRead[rel] = tracks
}

// savedDateKey is the carry key for a path this scan is about to insert.
// A multi-root scan already stores the root's folder name. A single-root
// scan prefixes the folder name of the root the walk started with.
func (s *Scanner) savedDateKey(path string, multiRoot bool) string {
	if multiRoot || s.scanSingleRootBase == "" || path == "" {
		return path
	}
	return s.scanSingleRootBase + "/" + path
}

// noteFirstIndexed copies a previous row's date onto an insert whose
// exact path is not already stored. A saved date is looked up by the
// root's folder name plus the path within it, which is the same key in
// both storage forms. A case-only fold of the stored path is the
// fallback. An existing path is an update and records nothing. A full
// scan reads the snapshot it published. A subtree scan, and a full scan
// whose snapshot failed, looks the one path up in the store.
func (s *Scanner) noteFirstIndexed(ctx context.Context, t *Track, multiRoot bool) {
	if t == nil || t.carryFirstIndexedNS > 0 || t.Path == "" {
		return
	}
	key := s.savedDateKey(t.Path, multiRoot)
	if snap := s.firstIndexed; snap != nil {
		if _, exists := snap.exact[t.Path]; exists {
			return
		}
		if ns, ok := snap.root[key]; ok && ns > 0 {
			t.carryFirstIndexedNS = ns
			return
		}
		if ns, ok := snap.folded[pathFold(t.Path)]; ok && ns > 0 {
			t.carryFirstIndexedNS = ns
		}
		return
	}
	s.noteFirstIndexedFromStore(ctx, t, key)
}

func (s *Scanner) noteFirstIndexedFromStore(ctx context.Context, t *Track, key string) {
	var one int
	err := s.store.db.QueryRowContext(ctx, `SELECT 1 FROM tracks WHERE path = ?`, t.Path).Scan(&one)
	if err == nil {
		return
	}
	if err != sql.ErrNoRows {
		return
	}
	var ns sql.NullInt64
	err = s.store.db.QueryRowContext(ctx, `SELECT first_indexed_at FROM first_indexed_carry WHERE path_key = ?`, key).Scan(&ns)
	if err == nil && ns.Valid && ns.Int64 > 0 {
		t.carryFirstIndexedNS = ns.Int64
		return
	}
	if err != nil && err != sql.ErrNoRows {
		return
	}
	if got, ok := s.store.earliestFoldedFirstIndexed(ctx, t.Path); ok && got > 0 {
		t.carryFirstIndexedNS = got
	}
}
