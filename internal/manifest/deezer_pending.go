package manifest

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"
)

// The Deezer portrait lookups a stamp could not make (backlog B761, migration
// v63). A row keeps them in tracks.deezer_pending_query, bound to the artist
// they were taken for and to the size and mtime of the file the stamp read:
// a claim whose artist is no longer the row's, or whose file changed, is read
// by nothing, whichever binary wrote the row, and every open clears it. One
// retry account per artist and name key, deezer_portrait_attempts, is shared
// by every caller, every row and every restart. None of it is in tags_json
// or on the wire.

// PortraitName is one name a portrait lookup searches Deezer by: the trimmed
// spelling it searches, and its key, the normalization the enricher's
// ArtistImagePathByName hashes, which a retry account is kept by.
type PortraitName struct {
	Name string `json:"name"`
	Key  string `json:"key"`
}

// DeferredPortrait is a row's kept lookups as read: its artist and names,
// and the version and the claim's bytes a settle compares.
type DeferredPortrait struct {
	Path, MBID string
	Names      []PortraitName
	version    int64
	raw        string
}

// PortraitAttempt is an artist and name's retry account: the failed lookups
// in a row, when the next one is due, and whether the name is done for good
// (Deezer answered no portrait, or PortraitPendingAttempts lookups failed in
// a way no wait changes).
type PortraitAttempt struct {
	Failures int
	NextAt   time.Time
	Terminal bool
}

// PortraitPendingAttempts is the failures in a row past which a name no
// longer makes its artist's image pending, and past which a failure no wait
// changes ends it.
const PortraitPendingAttempts = 5

// portraitBackoff is how long after its nth failure in a row a name waits: a
// minute, doubling, at most six hours.
func portraitBackoff(n int) time.Duration {
	if n > 9 {
		return 6 * time.Hour
	}
	return min(time.Minute<<max(n-1, 0), 6*time.Hour)
}

// portraitClaim is what a pass learnt of its track's portrait lookups, which
// MarkEnriched merges into the row's claim (Track.DeferPortrait, and the two
// beside it).
type portraitClaim struct {
	mbid    string
	keep    []PortraitName
	settled []string
	held    bool
}

func (t *Track) portraitFor(mbid string) *portraitClaim {
	if t.portrait == nil || t.portrait.mbid != mbid {
		t.portrait = &portraitClaim{mbid: mbid}
	}
	return t.portrait
}

// DeferPortrait records that the lookup of mbid's portrait by n waits: the
// Deezer switch refused it, its backoff holds it, or it failed. The stamp
// keeps it on the row; a blank name is never kept.
func (t *Track) DeferPortrait(mbid string, n PortraitName) {
	if n.Key != "" {
		c := t.portraitFor(mbid)
		c.keep = append(c.keep, n)
	}
}

// SettlePortrait records that the name key is done for mbid: the stamp drops
// it from the row's claim and keeps the artist's other names.
func (t *Track) SettlePortrait(mbid, key string) {
	c := t.portraitFor(mbid)
	c.settled = append(c.settled, key)
}

// HoldPortrait records that mbid's portrait is cached: the stamp drops every
// name the row waits by.
func (t *Track) HoldPortrait(mbid string) { t.portraitFor(mbid).held = true }

// merged is the claim a stamp writes over the row's, read at its version
// (prev, bound to prevMBID and valid while bound): nil for none.
func (c *portraitClaim) merged(prev []PortraitName, prevMBID string, bound bool) []PortraitName {
	if c.held {
		return nil
	}
	var out []PortraitName
	if bound && prevMBID == c.mbid {
		out = slices.DeleteFunc(slices.Clone(prev), func(n PortraitName) bool { return slices.Contains(c.settled, n.Key) })
	}
	for _, n := range c.keep {
		if !slices.ContainsFunc(out, func(o PortraitName) bool { return o.Key == n.Key }) {
			out = append(out, n)
		}
	}
	return out
}

// claimBlob is names as the column stores them, NULL for none.
func claimBlob(names []PortraitName) any {
	if len(names) == 0 {
		return nil
	}
	b, _ := json.Marshal(names)
	return string(b)
}

// storedClaimAt is the claim of the row at path while it is at version, its
// artist, and whether it is bound to the row as it stands. The caller holds
// s.mu.
func (s *Store) storedClaimAt(ctx context.Context, path string, version int64) (names []PortraitName, mbid string, bound bool, err error) {
	var raw, m sql.NullString
	err = s.db.QueryRowContext(ctx, `
		SELECT deezer_pending_query, deezer_pending_mbid,
		       deezer_pending_mbid IS json_extract(tags_json, '$.artistMBID') AND deezer_pending_size IS size AND deezer_pending_mtime_ns IS mtime_ns
		  FROM tracks WHERE path = ? AND indexed_at = ?`, path, version).Scan(&raw, &m, &bound)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !raw.Valid {
		return nil, "", false, nil
	}
	if err == nil {
		err = json.Unmarshal([]byte(raw.String), &names)
	}
	return names, m.String, bound, err
}

// DeferredPortraitOf is the claim of the row at path, while it is bound to
// the row; ok false for none.
func (s *Store) DeferredPortraitOf(ctx context.Context, path string) (DeferredPortrait, bool, error) {
	d := DeferredPortrait{Path: path}
	err := s.db.QueryRowContext(ctx, `
		SELECT indexed_at, deezer_pending_mbid, deezer_pending_query FROM tracks
		 WHERE path = ? AND deezer_pending_query IS NOT NULL
		   AND deezer_pending_mbid = json_extract(tags_json, '$.artistMBID')
		   AND deezer_pending_size = size AND deezer_pending_mtime_ns = mtime_ns`, path).Scan(&d.version, &d.MBID, &d.raw)
	if errors.Is(err, sql.ErrNoRows) {
		return d, false, nil
	}
	if err == nil {
		err = json.Unmarshal([]byte(d.raw), &d.Names)
	}
	return d, err == nil, err
}

// DeferredPortraitPage reads up to limit enriched rows whose bound claim
// names a lookup due at now: one whose name has no account, is done for good
// (its row is settled without a request), or whose wait has ended. Rows
// whose every name waits out its backoff are left out, so they never hold a
// page from the rows behind them. Ordered by artist, then path.
func (s *Store) DeferredPortraitPage(ctx context.Context, now time.Time, limit int) ([]DeferredPortrait, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT path, indexed_at, deezer_pending_mbid, deezer_pending_query FROM tracks t
		 WHERE deezer_pending_query IS NOT NULL AND enriched_at > 0
		   AND deezer_pending_mbid = json_extract(tags_json, '$.artistMBID')
		   AND deezer_pending_size = size AND deezer_pending_mtime_ns = mtime_ns
		   AND EXISTS (SELECT 1 FROM json_each(t.deezer_pending_query) j
		                WHERE NOT EXISTS (SELECT 1 FROM deezer_portrait_attempts a
		                                   WHERE a.artist_mbid = t.deezer_pending_mbid
		                                     AND a.name_key = json_extract(j.value, '$.key')
		                                     AND a.terminal = 0 AND a.next_at > ?))
		 ORDER BY deezer_pending_mbid, path LIMIT ?`, now.UnixNano(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DeferredPortrait
	for rows.Next() {
		var d DeferredPortrait
		if err := rows.Scan(&d.Path, &d.version, &d.MBID, &d.raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(d.raw), &d.Names); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// SettleDeferredPortrait leaves d's row waiting by keep alone, none for nil,
// only while the row is at the version, the artist and the claim d was read
// at: a row another writer changed since keeps what that writer left. It
// moves neither enriched_at nor indexed_at.
func (s *Store) SettleDeferredPortrait(ctx context.Context, d DeferredPortrait, keep []PortraitName) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	blob := claimBlob(keep)
	_, err := s.db.ExecContext(ctx, `
		UPDATE tracks SET deezer_pending_query = ?1,
		       deezer_pending_mbid = CASE WHEN ?1 IS NULL THEN NULL ELSE deezer_pending_mbid END,
		       deezer_pending_size = CASE WHEN ?1 IS NULL THEN NULL ELSE deezer_pending_size END,
		       deezer_pending_mtime_ns = CASE WHEN ?1 IS NULL THEN NULL ELSE deezer_pending_mtime_ns END
		 WHERE path = ?2 AND indexed_at = ?3 AND deezer_pending_mbid = ?4 AND deezer_pending_query = ?5`,
		blob, d.Path, d.version, d.MBID, d.raw)
	return err
}

// PortraitAttemptOf is mbid's account for the name key, the zero account for
// none.
func (s *Store) PortraitAttemptOf(ctx context.Context, mbid, key string) (PortraitAttempt, error) {
	var a PortraitAttempt
	var next int64
	err := s.db.QueryRowContext(ctx, `SELECT failures, next_at, terminal FROM deezer_portrait_attempts WHERE artist_mbid = ? AND name_key = ?`,
		mbid, key).Scan(&a.Failures, &next, &a.Terminal)
	if errors.Is(err, sql.ErrNoRows) {
		return PortraitAttempt{}, nil
	}
	if next != 0 {
		a.NextAt = time.Unix(0, next)
	}
	return a, err
}

// RecordPortraitFailure counts a failed lookup of mbid's portrait by key at
// at, which waits portraitBackoff from then; one no wait changes (eligible)
// that brings the count to PortraitPendingAttempts ends the name.
func (s *Store) RecordPortraitFailure(ctx context.Context, mbid, key string, at time.Time, eligible bool) (PortraitAttempt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := s.PortraitAttemptOf(ctx, mbid, key)
	if err != nil {
		return a, err
	}
	a.Failures++
	a.NextAt = at.Add(portraitBackoff(a.Failures))
	a.Terminal = a.Terminal || eligible && a.Failures >= PortraitPendingAttempts
	return a, s.writeAttempt(ctx, mbid, key, a, at)
}

// RecordPortraitAnswer records Deezer's answer for mbid's portrait by key: a
// portrait held forgets every account of the artist, and no portrait ends
// the name.
func (s *Store) RecordPortraitAnswer(ctx context.Context, mbid, key string, held bool, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if held {
		_, err := s.db.ExecContext(ctx, `DELETE FROM deezer_portrait_attempts WHERE artist_mbid = ?`, mbid)
		return err
	}
	a, err := s.PortraitAttemptOf(ctx, mbid, key)
	if err != nil {
		return err
	}
	a.Terminal = true
	return s.writeAttempt(ctx, mbid, key, a, at)
}

func (s *Store) writeAttempt(ctx context.Context, mbid, key string, a PortraitAttempt, at time.Time) error {
	var next int64
	if !a.NextAt.IsZero() {
		next = a.NextAt.UnixNano()
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO deezer_portrait_attempts(artist_mbid, name_key, failures, next_at, terminal, updated_at) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(artist_mbid, name_key) DO UPDATE SET failures = excluded.failures, next_at = excluded.next_at,
		       terminal = excluded.terminal, updated_at = excluded.updated_at`,
		mbid, key, a.Failures, next, boolToInt(a.Terminal), at.UnixNano())
	return err
}

// ArtistMBIDPortraitDeferred reports whether a row of mbid keeps a bound
// lookup by a name not done for good that has failed fewer than
// PortraitPendingAttempts times in a row: a portrait that may still land.
// Whether the switches let it is the caller's.
func (s *Store) ArtistMBIDPortraitDeferred(ctx context.Context, mbid string) (bool, error) {
	var pending bool
	err := s.db.QueryRowContext(ctx, `
		SELECT EXISTS(SELECT 1 FROM tracks t, json_each(t.deezer_pending_query) j
		 WHERE t.deezer_pending_query IS NOT NULL AND t.deezer_pending_mbid = ?1
		   AND t.deezer_pending_mbid = json_extract(t.tags_json, '$.artistMBID')
		   AND t.deezer_pending_size = t.size AND t.deezer_pending_mtime_ns = t.mtime_ns
		   AND NOT EXISTS (SELECT 1 FROM deezer_portrait_attempts a
		                    WHERE a.artist_mbid = ?1 AND a.name_key = json_extract(j.value, '$.key')
		                      AND (a.terminal != 0 OR a.failures >= ?2)))`, mbid, PortraitPendingAttempts).Scan(&pending)
	return pending, err
}

// ArtistMBIDPortraitDeferred satisfies api's probe of a deferred portrait.
func (p *Provider) ArtistMBIDPortraitDeferred(ctx context.Context, mbid string) (bool, error) {
	return p.store.ArtistMBIDPortraitDeferred(ctx, mbid)
}

// portraitAttemptsRetention is how long an account no row's claim names is
// kept past its last outcome, before an open drops it.
const portraitAttemptsRetention = 30 * 24 * time.Hour

// clearStalePortraitClaims drops, at every open, a claim no longer bound to
// its row (an older binary's stamp gave the row another artist, or its upsert
// another file) and the accounts no claim names that are past
// portraitAttemptsRetention.
func (s *Store) clearStalePortraitClaims(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `
		UPDATE tracks SET deezer_pending_query = NULL, deezer_pending_mbid = NULL,
		       deezer_pending_size = NULL, deezer_pending_mtime_ns = NULL
		 WHERE deezer_pending_query IS NOT NULL
		   AND NOT (deezer_pending_mbid IS json_extract(tags_json, '$.artistMBID')
		        AND deezer_pending_size IS size AND deezer_pending_mtime_ns IS mtime_ns)`); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `
		DELETE FROM deezer_portrait_attempts
		 WHERE updated_at < ?
		   AND NOT EXISTS (SELECT 1 FROM tracks t, json_each(t.deezer_pending_query) j
		                    WHERE t.deezer_pending_query IS NOT NULL
		                      AND t.deezer_pending_mbid = deezer_portrait_attempts.artist_mbid
		                      AND json_extract(j.value, '$.key') = deezer_portrait_attempts.name_key)`,
		s.now().Add(-portraitAttemptsRetention).UnixNano())
	return err
}
