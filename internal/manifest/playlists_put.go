package manifest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"errors"
	"sort"
)

// PlaylistPutResult is the stamp a PUT left in place. Unchanged means the
// statement wrote nothing because the body already matched.
type PlaylistPutResult struct {
	LastModifiedAt int64
	Unchanged      bool
}

// PlaylistBaseMismatch is a revisioned PUT whose baseLastModifiedAt is not
// the stored stamp and whose body differs. Row is the stored playlist,
// including a deleted one (GetPlaylist hides those), which has no name and
// no items left once it has been erased.
type PlaylistBaseMismatch struct {
	Row   PlaylistRow
	Items []PlaylistItemRow
}

func (e *PlaylistBaseMismatch) Error() string {
	return "manifest: playlist base does not match the stored stamp"
}

// PutPlaylist is UpsertPlaylist with an optional baseLastModifiedAt.
// A nil base keeps the stamp guard. A base equal to the stored stamp
// skips that guard: a behind-clock client is accepted, and a stamp that
// is not strictly greater becomes the stored stamp plus one nanosecond.
// An identical body writes nothing when a base is present, or when the
// row is deleted, and that is decided before the base is compared, so a
// stale base on the same body does not answer 409 and a repeat does not
// revive. A live playlist with no base stays on the stamp guard even
// when the body already matches: an older stamp is stale and a newer
// one is stored. A matching base with a different body is stored, which
// revives a deleted row: DELETE does not move last_modified_at, so that
// base is the pre-deletion version, and dropping the edit would leave
// the client believing the old playlist was accepted. A deleted playlist
// whose content has been erased is judged the same way, its digest telling
// whether a body is identical, or an unchanged copy on another device would
// bring it back.
func (s *Store) PutPlaylist(ctx context.Context, deviceToken string, p PlaylistRow, items []PlaylistItemRow, base *int64) (PlaylistPutResult, error) {
	if deviceToken == "" {
		return PlaylistPutResult{}, errors.New("manifest: UpsertPlaylist requires a device token")
	}
	if p.ID == "" {
		return PlaylistPutResult{}, errors.New("manifest: UpsertPlaylist requires a playlist id")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PlaylistPutResult{}, err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit; unwind guard otherwise

	var name string
	var existingLMA, updatedAt int64
	var deleted int
	var purgedAt sql.NullInt64
	var digest []byte
	err = tx.QueryRowContext(ctx, `
		SELECT name, last_modified_at, updated_at, deleted, purged_at, body_digest
		  FROM playlists WHERE id = ?
	`, p.ID).Scan(&name, &existingLMA, &updatedAt, &deleted, &purgedAt, &digest)
	if errors.Is(err, sql.ErrNoRows) {
		if err := writePlaylist(ctx, tx, s, deviceToken, p, items, p.LastModifiedAt); err != nil {
			return PlaylistPutResult{}, err
		}
		if err := tx.Commit(); err != nil {
			return PlaylistPutResult{}, err
		}
		s.notePlaylists(ctx)
		return PlaylistPutResult{LastModifiedAt: p.LastModifiedAt}, nil
	}
	if err != nil {
		return PlaylistPutResult{}, err
	}
	stored, err := loadPlaylistItems(ctx, tx, p.ID)
	if err != nil {
		return PlaylistPutResult{}, err
	}
	same := playlistBodyEqual(name, stored, p.Name, items)
	if deleted != 0 && purgedAt.Valid && name == "" && len(stored) == 0 {
		// Erased (EraseDeletedPlaylists): what it held is known by its
		// digest alone.
		same = playlistMatchesDigest(digest, p.Name, items)
	}

	// An identical body writes nothing when a base is present or the row
	// is deleted. A live playlist with no base keeps the stamp guard,
	// including when the body already matches.
	if same && (base != nil || deleted != 0) {
		return PlaylistPutResult{LastModifiedAt: existingLMA, Unchanged: true}, nil
	}

	if base != nil {
		if *base != existingLMA {
			return PlaylistPutResult{}, &PlaylistBaseMismatch{
				Row: PlaylistRow{
					ID:             p.ID,
					Name:           name,
					LastModifiedAt: existingLMA,
					UpdatedAt:      updatedAt,
					Deleted:        deleted != 0,
				},
				Items: stored,
			}
		}
		stamp := p.LastModifiedAt
		if stamp <= existingLMA {
			stamp = existingLMA + 1
		}
		p.LastModifiedAt = stamp
		if err := writePlaylist(ctx, tx, s, deviceToken, p, items, stamp); err != nil {
			return PlaylistPutResult{}, err
		}
		if err := tx.Commit(); err != nil {
			return PlaylistPutResult{}, err
		}
		s.notePlaylists(ctx)
		return PlaylistPutResult{LastModifiedAt: stamp}, nil
	}

	if existingLMA > p.LastModifiedAt {
		return PlaylistPutResult{}, ErrPlaylistStale
	}
	if err := writePlaylist(ctx, tx, s, deviceToken, p, items, p.LastModifiedAt); err != nil {
		return PlaylistPutResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return PlaylistPutResult{}, err
	}
	s.notePlaylists(ctx)
	return PlaylistPutResult{LastModifiedAt: p.LastModifiedAt}, nil
}

func loadPlaylistItems(ctx context.Context, q rowQueryer, id string) ([]PlaylistItemRow, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT position,
		       COALESCE(path, ''), COALESCE(origin_fingerprint, ''),
		       COALESCE(origin_path, ''), COALESCE(title, ''), COALESCE(artist, '')
		  FROM playlist_items
		 WHERE playlist_id = ?
		 ORDER BY position ASC
	`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []PlaylistItemRow
	for rows.Next() {
		var it PlaylistItemRow
		if err := rows.Scan(&it.Position, &it.Path, &it.OriginFingerprint,
			&it.OriginPath, &it.Title, &it.Artist); err != nil {
			return nil, err
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

func playlistBodyEqual(storedName string, stored []PlaylistItemRow, name string, items []PlaylistItemRow) bool {
	if storedName != name {
		return false
	}
	if len(stored) != len(items) {
		return false
	}
	a := append([]PlaylistItemRow(nil), stored...)
	b := append([]PlaylistItemRow(nil), items...)
	sort.Slice(a, func(i, j int) bool { return a[i].Position < a[j].Position })
	sort.Slice(b, func(i, j int) bool { return b[i].Position < b[j].Position })
	for i := range a {
		if !playlistItemWireEqual(a[i], b[i]) {
			return false
		}
	}
	return true
}

// playlistItemWireEqual is body equality for one item. The fields are
// the ones PUT and the row scan write: Position, Path, OriginFingerprint,
// OriginPath, Title and Artist. A field added to PlaylistItemRow later
// is not part of this comparison until it is named here, so it cannot
// turn a repeat PUT into a write. A field named here is hashed too, which
// takes a new format version of playlistBodyDigest: the digests already
// stored were made without it, and what they were made from is gone.
func playlistItemWireEqual(a, b PlaylistItemRow) bool {
	return a.Position == b.Position &&
		a.Path == b.Path &&
		a.OriginFingerprint == b.OriginFingerprint &&
		a.OriginPath == b.OriginPath &&
		a.Title == b.Title &&
		a.Artist == b.Artist
}

// playlistDigestV1 is the format of every body_digest written so far.
const playlistDigestV1 byte = 1

// playlistBodyDigest is what an erased playlist keeps of its body, for
// playlistMatchesDigest to answer as playlistBodyEqual would: the format
// version, then the SHA-256 of that byte, the name and, in position order,
// the fields playlistItemWireEqual compares. A position, and the byte length
// before each text, is eight big-endian bytes. A format this code does not
// know has no digest (nil).
func playlistBodyDigest(version byte, name string, items []PlaylistItemRow) []byte {
	if version != playlistDigestV1 {
		return nil
	}
	h := sha256.New()
	_, _ = h.Write([]byte{version})
	var b [8]byte
	number := func(v int) { binary.BigEndian.PutUint64(b[:], uint64(v)); _, _ = h.Write(b[:]) }
	text := func(s string) { number(len(s)); _, _ = h.Write([]byte(s)) }
	text(name)
	ordered := append([]PlaylistItemRow(nil), items...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].Position < ordered[j].Position })
	for _, it := range ordered {
		number(it.Position)
		for _, s := range []string{it.Path, it.OriginFingerprint, it.OriginPath, it.Title, it.Artist} {
			text(s)
		}
	}
	return h.Sum([]byte{version})
}

// playlistMatchesDigest reports whether a body is the one an erased playlist's
// digest was made of, hashed in the format the digest's first byte names. No
// digest, and one in a format this code does not know, matches nothing.
func playlistMatchesDigest(digest []byte, name string, items []PlaylistItemRow) bool {
	return len(digest) > 0 && bytes.Equal(digest, playlistBodyDigest(digest[0], name, items))
}

func writePlaylist(ctx context.Context, tx *sql.Tx, s *Store, deviceToken string, p PlaylistRow, items []PlaylistItemRow, stamp int64) error {
	now := s.now().UnixNano()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO playlists (id, device_token, name, last_modified_at, updated_at, deleted)
		VALUES (?, ?, ?, ?, ?, 0)
		ON CONFLICT(id) DO UPDATE SET
			device_token     = excluded.device_token,
			name             = excluded.name,
			last_modified_at = excluded.last_modified_at,
			updated_at       = excluded.updated_at,
			deleted          = 0,
			-- Cleared WITH the flag, exactly as RestorePlaylist does it.
			-- deleted_by is provenance for a tombstone, and this arm is
			-- the client's own revive-by-PUT: leaving it behind means a
			-- LIVE row carrying the token of a device whose delete has
			-- already been undone. Nothing reads it on a live row today
			-- (every reader filters deleted = 1) and the next tombstone
			-- overwrites it, so this is latent rather than live — but
			-- the burst warning and the Recently-deleted panel both
			-- attribute FROM this column, and a stale value on a revived
			-- row is the kind that names the wrong device once something
			-- does read it. The 2026-09-20 incident is on record
			-- precisely because attribution was the half that was
			-- missing.
			deleted_by       = '',
			-- The marks of an erase go with the flag too: this row has
			-- its content back.
			purged_at        = NULL,
			body_digest      = NULL
	`, p.ID, deviceToken, p.Name, stamp, now); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM playlist_items WHERE playlist_id = ?`, p.ID); err != nil {
		return err
	}
	return insertPlaylistItems(ctx, tx, p.ID, items)
}

// insertPlaylistItems adds rows to a playlist, each at its own position, and
// touches none that is there: the one way an entry is written, by a PUT once
// it has deleted the old ones and by AddToPlaylist, which deletes none.
func insertPlaylistItems(ctx context.Context, tx *sql.Tx, id string, items []PlaylistItemRow) error {
	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO playlist_items
			(playlist_id, position, path, origin_fingerprint, origin_path, title, artist)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, it := range items {
		if _, err := stmt.ExecContext(ctx, id, it.Position, nullable(it.Path),
			nullable(it.OriginFingerprint), nullable(it.OriginPath),
			nullable(it.Title), nullable(it.Artist)); err != nil {
			return err
		}
	}
	return nil
}
