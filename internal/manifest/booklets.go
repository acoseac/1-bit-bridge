package manifest

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"time"
)

// PDF album booklets (v1.8): per-release availability + local fetch state,
// learned from Atlas via the harvest credential and served to iOS at
// GET /v1/booklet/{releaseMBID}. The `booklets` table (migration v24) is
// keyed by the release's MusicBrainz GID (`musicBrainzAlbumID` on tracks —
// NOT artworkMBID, since a locally-curated cover doesn't preclude a
// booklet). Provider identity never touches these rows or the wire.

// DistinctAlbumReleaseMBIDs enumerates the library's distinct
// musicBrainzAlbumID release GIDs — the booklet-check universe. Broader
// than DistinctReleaseMBIDs (which keys on artworkMBID, the cover set):
// a release with locally-curated artwork still has a booklet-eligible
// musicBrainzAlbumID. Full-table json_extract scan (backed by
// idx_tracks_release_mbid for the per-value lookups, but the DISTINCT
// enumeration walks the table) — slow-cadence callers only (the 6h
// booklet check), never a request hot path. Un-mutexed read.
func (s *Store) DistinctAlbumReleaseMBIDs(ctx context.Context) ([]string, error) {
	// The GLOB pins the 8-4-4-4-12 UUID shape at the source, so a hostile or
	// merely malformed `musicbrainz_albumid` file tag can never reach the
	// booklet cache filename (where the MBID is the LEADING path component
	// and the writer MkdirAll's its parent). SQLite GLOB is case-sensitive
	// and has no character-class negation worth relying on, so this bounds
	// the SHAPE and length; the writer re-validates with the anchored regex
	// as the authoritative check (defense in depth — this filter also keeps
	// junk out of the Atlas check payload). 2026-07-20 review, F29.
	const uuidGlob = `[0-9a-fA-F][0-9a-fA-F][0-9a-fA-F][0-9a-fA-F][0-9a-fA-F][0-9a-fA-F][0-9a-fA-F][0-9a-fA-F]-` +
		`[0-9a-fA-F][0-9a-fA-F][0-9a-fA-F][0-9a-fA-F]-[0-9a-fA-F][0-9a-fA-F][0-9a-fA-F][0-9a-fA-F]-` +
		`[0-9a-fA-F][0-9a-fA-F][0-9a-fA-F][0-9a-fA-F]-` +
		`[0-9a-fA-F][0-9a-fA-F][0-9a-fA-F][0-9a-fA-F][0-9a-fA-F][0-9a-fA-F][0-9a-fA-F][0-9a-fA-F][0-9a-fA-F][0-9a-fA-F][0-9a-fA-F][0-9a-fA-F]`
	return collectStringColumn(s.db.QueryContext(ctx, `
		SELECT DISTINCT json_extract(tags_json, '$.musicBrainzAlbumID')
		  FROM tracks
		 WHERE json_extract(tags_json, '$.musicBrainzAlbumID') IS NOT NULL
		   AND json_extract(tags_json, '$.musicBrainzAlbumID') != ''
		   AND json_extract(tags_json, '$.musicBrainzAlbumID') NOT LIKE 'local-%'
		   AND json_extract(tags_json, '$.musicBrainzAlbumID') GLOB '`+uuidGlob+`'
	`))
}

// BookletRow mirrors one `booklets` row.
type BookletRow struct {
	ReleaseMBID   string
	Available     bool
	Etag          string
	Bytes         int64
	CheckAttempts int
	CheckedAt     time.Time
	// FetchedAt is nil until the PDF has been downloaded into the local
	// booklet cache dir.
	FetchedAt *time.Time
}

// UpsertBookletAvailability records one availability-check verdict.
// Available=true resets the attempt counter and stores the content tag;
// a miss increments the counter (the check loop stops re-asking at its
// attempt cap). fetched_at survives an available→available re-check but is
// CLEARED when the etag changes (the cached PDF is stale) or availability
// drops. Holds s.mu (writer contract).
func (s *Store) UpsertBookletAvailability(ctx context.Context, mbid string, available bool, etag string, size int64) error {
	if mbid == "" {
		return errors.New("UpsertBookletAvailability: empty mbid")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now().UnixNano()
	if available {
		_, err := s.db.ExecContext(ctx, `
			INSERT INTO booklets (release_mbid, available, etag, bytes, check_attempts, checked_at, fetched_at)
			VALUES (?, 1, ?, ?, 0, ?, NULL)
			ON CONFLICT(release_mbid) DO UPDATE SET
				available      = 1,
				bytes          = excluded.bytes,
				check_attempts = 0,
				checked_at     = excluded.checked_at,
				fetched_at     = CASE WHEN booklets.etag = excluded.etag THEN booklets.fetched_at ELSE NULL END,
				etag           = excluded.etag
		`, mbid, etag, size, now)
		return err
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO booklets (release_mbid, available, etag, bytes, check_attempts, checked_at, fetched_at)
		VALUES (?, 0, '', 0, 1, ?, NULL)
		ON CONFLICT(release_mbid) DO UPDATE SET
			available      = 0,
			etag           = '',
			bytes          = 0,
			check_attempts = booklets.check_attempts + 1,
			checked_at     = excluded.checked_at,
			fetched_at     = NULL
	`, mbid, now)
	return err
}

// setBookletTagSQL binds (tag, clock, releaseMBID, tag). The indexed_at
// expression is indexedAtAdvanceSQL (store.go) verbatim — see its docblock
// for why it is not concatenated in.
const setBookletTagSQL = `
		UPDATE tracks
		   SET booklet_tag = ?,
		       indexed_at  = MAX(?, COALESCE((SELECT MAX(indexed_at) FROM tracks), 0) + 1, COALESCE((SELECT MAX(deleted_at) FROM manifest_deletions), 0) + 1, COALESCE((SELECT CAST(v AS INTEGER) FROM scan_state WHERE k = 'deletion_journal_coverage_start_ns'), 0) + 1)
		 WHERE json_extract(tags_json, '$.musicBrainzAlbumID') = ?
		   AND COALESCE(booklet_tag, '') <> COALESCE(?, '')`

// SetBookletTagAndBumpIndex stamps the wire tag on EVERY track of the
// release (whole-album UPDATE keyed on $.musicBrainzAlbumID — index-backed
// by idx_tracks_release_mbid) and strict-advances indexed_at so iOS
// delta-sync re-receives the rows. Clone of SetArtworkVersionAndBumpIndex:
// same CASE-WHEN monotonic form, same no-op guard on an unchanged tag, and
// deliberately NO enriched_at touch (this is not (re-)enrichment — touching
// it would re-trigger the MB/CAA/Deezer treadmill). Holds s.mu.
func (s *Store) SetBookletTagAndBumpIndex(ctx context.Context, releaseMBID, tag string) (int64, error) {
	if releaseMBID == "" {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now().UnixNano()
	res, err := s.db.ExecContext(ctx, setBookletTagSQL,
		nullifyEmpty(tag), now, releaseMBID, nullifyEmpty(tag))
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

// nullifyEmpty maps "" to SQL NULL so a cleared tag stores NULL (matching
// the never-set state) instead of a distinct empty-string value.
func nullifyEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// BookletsToCheck filters the given candidate release MBIDs (the library's
// distinct musicBrainzAlbumID universe, enumerated by the caller) down to
// the ones worth asking Atlas about: not yet available AND under the
// attempt cap. Unknown MBIDs (no row yet) are included. Read-only, no s.mu.
func (s *Store) BookletsToCheck(ctx context.Context, candidates []string, maxAttempts int) ([]string, error) {
	if len(candidates) == 0 {
		return nil, nil
	}
	// Server-side candidate filter (same json_each single-bind shape as
	// DeleteBookletsNotIn) — a client-side scan would buffer the whole
	// table regardless of candidate-set size (CodeRabbit on PR #496).
	blob, err := json.Marshal(candidates)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT release_mbid, available, check_attempts FROM booklets
		 WHERE release_mbid IN (SELECT value FROM json_each(?))
	`, string(blob))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type state struct {
		available bool
		attempts  int
	}
	known := make(map[string]state)
	for rows.Next() {
		var mbid string
		var avail, attempts int
		if err := rows.Scan(&mbid, &avail, &attempts); err != nil {
			return nil, err
		}
		known[mbid] = state{available: avail != 0, attempts: attempts}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(candidates))
	for _, m := range candidates {
		st, ok := known[m]
		if !ok {
			out = append(out, m)
			continue
		}
		if !st.available && st.attempts < maxAttempts {
			out = append(out, m)
		}
	}
	return out, nil
}

// BookletsToFetch returns available-but-not-yet-downloaded rows,
// oldest-checked first, bounded by limit and by the per-release download
// attempt cap (see MarkBookletFetchFailed, which burns the attempts).
// Without the cap a release whose download keeps failing — an oversized
// PDF the size guard refuses, a persistent upstream 5xx, a write error —
// would re-enter every sweep forever. A non-positive maxAttempts means
// "unbounded": fail OPEN, so a mis-wired caller keeps the pre-cap
// behaviour instead of silently fetching nothing. Read-only, no s.mu.
func (s *Store) BookletsToFetch(ctx context.Context, limit, maxAttempts int) ([]BookletRow, error) {
	if limit <= 0 {
		limit = 10
	}
	if maxAttempts <= 0 {
		maxAttempts = math.MaxInt32
	}
	return s.queryBooklets(ctx, `
		SELECT release_mbid, available, etag, bytes, check_attempts, checked_at, fetched_at
		  FROM booklets
		 WHERE available = 1 AND fetched_at IS NULL AND check_attempts < ?
		 ORDER BY checked_at ASC
		 LIMIT ?
	`, maxAttempts, limit)
}

// bookletTagsToRepairSQL finds the tracks of a release exactly as
// setBookletTagSQL does, by the release id in the track's tags, so a release
// it reads is one that write has a row to stamp for.
//
// The + before release_mbid is what lets it use the tracks' release index
// (idx_tracks_release_mbid). The column has TEXT affinity and json_extract's
// value has none, so SQLite would convert that value before it compared the
// two, which the index does not hold converted, and would read every track
// and its tags instead. The + takes the affinity away, as the writer's bound
// parameter has none. CROSS JOIN keeps the order written here: the booklets,
// and for each its tracks through the index.
const bookletTagsToRepairSQL = `
		SELECT DISTINCT b.release_mbid, b.available, b.etag, b.bytes, b.check_attempts, b.checked_at, b.fetched_at
		  FROM booklets b CROSS JOIN tracks t
		 WHERE b.available = 1 AND b.etag <> ''
		   AND json_extract(t.tags_json, '$.musicBrainzAlbumID') = +b.release_mbid
		   AND COALESCE(t.booklet_tag, '') <> b.etag`

// BookletTagsToRepair returns each release that has a booklet and at least
// one track whose tag is not the booklet's, a track with none included, once
// whatever the number of its tracks: what to hand SetBookletTagAndBumpIndex.
// The tag is a copy on the track's own row, so a row the scanner writes anew
// has none, and BookletsToCheck leaves its release out for being available
// already (backlog B1797). Read-only, no s.mu.
func (s *Store) BookletTagsToRepair(ctx context.Context) ([]BookletRow, error) {
	return s.queryBooklets(ctx, bookletTagsToRepairSQL)
}

// queryBooklets reads whole booklets rows, the columns scanBookletRow takes,
// and has closed the read when it returns.
func (s *Store) queryBooklets(ctx context.Context, query string, args ...any) ([]BookletRow, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BookletRow
	for rows.Next() {
		b, err := scanBookletRow(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// MarkBookletFetched stamps fetched_at after the PDF landed on disk.
// Holds s.mu.
func (s *Store) MarkBookletFetched(ctx context.Context, mbid string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, `
		UPDATE booklets SET fetched_at = ? WHERE release_mbid = ?
	`, s.now().UnixNano(), mbid)
	return err
}

// MarkBookletFetchFailed records one FAILED (non-404) download attempt:
// it burns an attempt AND advances checked_at. Both halves are
// load-bearing.
//
// BookletsToFetch orders by checked_at ASC, and the only other checked_at
// writers can never touch an available-but-unfetched row: the check cycle
// calls UpsertBookletAvailability only for MBIDs BookletsToCheck returned,
// and that filter skips available = 1 rows; MarkBookletUnavailable is the
// 404 path, which takes the row out of the queue anyway. So without this
// advance such a row's checked_at is frozen forever and it stays pinned at
// the head of the ordering — a handful of permanently-failing releases
// (one PDF over the size cap, a persistent upstream 5xx, a disk error)
// consume the whole per-tick budget on every tick and no other booklet in
// the library ever downloads. Burning an attempt then takes a
// persistently-failing row out of contention at the cap
// (BookletsToFetch's maxAttempts), so it also stops re-downloading the
// same failing bytes forever.
//
// Sharing check_attempts with the check leg is safe because the two
// budgets apply in DISJOINT states: BookletsToCheck gates on
// `!available && attempts < cap`, so an available row's tally is invisible
// to it, and both UpsertBookletAvailability(available=true) and
// MarkBookletUnavailable zero the counter on the state transitions — so
// neither leg can inherit the other's tally. The `available = 1 AND
// fetched_at IS NULL` guard keeps a stale failure from burning a CHECK
// attempt on a row that has meanwhile flipped. Holds s.mu.
func (s *Store) MarkBookletFetchFailed(ctx context.Context, mbid string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, `
		UPDATE booklets SET check_attempts = check_attempts + 1, checked_at = ?
		 WHERE release_mbid = ? AND available = 1 AND fetched_at IS NULL
	`, s.now().UnixNano(), mbid)
	return err
}

// MarkBookletUnavailable flips a row unavailable (Atlas 404'd the fetch —
// e.g. the asset was evicted upstream between check and fetch). The caller
// clears the wire tag separately via SetBookletTagAndBumpIndex(mbid, "").
//
// check_attempts is RESET so the row re-enters the check rotation with a
// full budget. That preserves the historical behaviour exactly — an
// available row always carried attempts = 0, since
// UpsertBookletAvailability(available=true) zeroes it — but is now load-
// bearing: MarkBookletFetchFailed can leave a non-zero tally on an
// available row, and carrying that into available = 0 would silently
// consume the CHECK cap and strand the release outside BookletsToCheck.
// Holds s.mu.
func (s *Store) MarkBookletUnavailable(ctx context.Context, mbid string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, `
		UPDATE booklets SET available = 0, etag = '', bytes = 0, fetched_at = NULL,
		       check_attempts = 0, checked_at = ?
		 WHERE release_mbid = ?
	`, s.now().UnixNano(), mbid)
	return err
}

// GetBooklet returns one row, or (nil, nil) when absent. Read-only.
func (s *Store) GetBooklet(ctx context.Context, mbid string) (*BookletRow, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT release_mbid, available, etag, bytes, check_attempts, checked_at, fetched_at
		  FROM booklets WHERE release_mbid = ?
	`, mbid)
	b, err := scanBookletRow(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &b, nil
}

// BookletCounts reports (available, cached-on-disk) for the admin card.
// Read-only.
func (s *Store) BookletCounts(ctx context.Context) (available, cached int, err error) {
	err = s.db.QueryRowContext(ctx, `
		SELECT
			(SELECT COUNT(*) FROM booklets WHERE available = 1),
			(SELECT COUNT(*) FROM booklets WHERE available = 1 AND fetched_at IS NOT NULL)
	`).Scan(&available, &cached)
	return available, cached, err
}

// DeleteBookletsNotIn is the orphan GC: removes rows whose release_mbid is
// no longer in the library's universe (the caller passes the same
// enumeration the check loop just used, so no extra scan) and returns the
// removed MBIDs so the caller can delete the cached PDFs — rows and files
// go together, mirroring the removeSidecarFiles discipline. An empty
// universe is a NO-OP, not "delete everything": a transient enumeration
// failure upstream must never wipe the cache. Holds s.mu.
func (s *Store) DeleteBookletsNotIn(ctx context.Context, universe []string) ([]string, error) {
	if len(universe) == 0 {
		return nil, nil
	}
	blob, err := json.Marshal(universe)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Collect-then-delete inside one lock hold so the returned set exactly
	// matches the deleted rows.
	orphans, err := collectStringColumn(s.db.QueryContext(ctx, `
		SELECT release_mbid FROM booklets
		 WHERE release_mbid NOT IN (SELECT value FROM json_each(?))
	`, string(blob)))
	if err != nil {
		return nil, err
	}
	if len(orphans) == 0 {
		return nil, nil
	}
	if _, err := s.db.ExecContext(ctx, `
		DELETE FROM booklets
		 WHERE release_mbid NOT IN (SELECT value FROM json_each(?))
	`, string(blob)); err != nil {
		return nil, err
	}
	return orphans, nil
}

// scanBookletRow scans the canonical 7-column booklet SELECT.
func scanBookletRow(scan func(...any) error) (BookletRow, error) {
	var b BookletRow
	var avail int
	var checkedAt int64
	var fetchedAt sql.NullInt64
	if err := scan(&b.ReleaseMBID, &avail, &b.Etag, &b.Bytes, &b.CheckAttempts, &checkedAt, &fetchedAt); err != nil {
		return BookletRow{}, err
	}
	b.Available = avail != 0
	b.CheckedAt = time.Unix(0, checkedAt)
	if fetchedAt.Valid {
		t := time.Unix(0, fetchedAt.Int64)
		b.FetchedAt = &t
	}
	return b, nil
}
