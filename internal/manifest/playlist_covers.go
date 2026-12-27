package manifest

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// Cover scopes for playlist_covers.key disambiguation.
const (
	CoverScopeSmartMix = "smartmix" // key = smart-mix family slug
	CoverScopePlaylist = "playlist" // key = user-playlist id (uuid string)
)

// coverChangesPlaylistList is true only for a cover on a playlist that is
// still live. A smart-mix cover is not a playlist-list change, and a cover
// pruned from a playlist that is already tombstoned is not one either. A
// query error fails closed: the commit has landed, and a missed note is
// recovered by the next GET.
func coverChangesPlaylistList(ctx context.Context, db *sql.DB, scope, key string) bool {
	if scope != CoverScopePlaylist {
		return false
	}
	var deleted int
	err := db.QueryRowContext(context.WithoutCancel(ctx),
		`SELECT deleted FROM playlists WHERE id = ?`, key).Scan(&deleted)
	return err == nil && deleted == 0
}

// PlaylistCoverDir is the on-disk directory (under DataDir) holding the
// resized cover JPEGs.
func PlaylistCoverDir(dataDir string) string {
	return filepath.Join(dataDir, "playlist-covers")
}

// PlaylistCoverFilename is the on-disk basename for a cover. The identity
// component is hex(sha256(scope || NUL || key)) — an INJECTIVE map, so two
// distinct (scope, key) pairs never collide on one file. The prior
// SanitizeCoverKey form was LOSSY (every byte outside [A-Za-z0-9._-] → '_'),
// so client playlist ids "a b" and "a_b" both mapped to the same file and a
// cover upload for one silently overwrote the other's (serveCover would then
// serve the wrong image while advertising the correct imageHash). The hash
// alphabet is pure hex, so scope/key can't introduce a path separator or
// traversal sequence; only the extension is still sanitized (belt-and-braces
// — the sole writer stores "jpg"). The NUL separator matches
// albumArtistGroupKey: it prevents (scope="ab",key="c") colliding with
// (scope="a",key="bc").
//
// NOTE: this changes the on-disk filename scheme. Cover files written by a
// prior bridge version are orphaned under their old names (recoverable — the
// DB row keeps the imageHash and covers are re-uploadable); upload/serve/
// delete all resolve to the new hashed name via PlaylistCoverPath.
func PlaylistCoverFilename(scope, key, ext string) string {
	if ext == "" {
		ext = "jpg"
	}
	sum := sha256.Sum256([]byte(scope + "\x00" + key))
	return hex.EncodeToString(sum[:]) + "." + SanitizeCoverKey(ext)
}

// PlaylistCoverPath is the full on-disk path for a cover image.
func PlaylistCoverPath(dataDir, scope, key, ext string) string {
	return filepath.Join(PlaylistCoverDir(dataDir), PlaylistCoverFilename(scope, key, ext))
}

// SanitizeCoverKey collapses anything outside [A-Za-z0-9._-] to '_' so a
// scope/key/ext can't introduce path separators or traversal sequences into
// the cover filename. Empty input yields "_".
func SanitizeCoverKey(s string) string {
	if s == "" {
		return "_"
	}
	// Fast path: a key that's already clean (the common case) is returned
	// verbatim, skipping the strings.Builder allocation entirely. Scanned
	// byte-wise — every allowed char is ASCII, so a non-ASCII byte is
	// never clean, and this avoids the UTF-8 decode that `range s` does.
	clean := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-') {
			clean = false
			break
		}
	}
	if clean {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return b.String()
}

// PlaylistCover maps an operator-uploaded cover (scope,key) to the stored
// image's content hash + file extension + updated-at (UnixNano). The resized
// JPEG bytes live on disk under <DataDir>/playlist-covers/; this row lets the
// wire DTO advertise `imageHash` so iOS can cache-bust on re-upload.
type PlaylistCover struct {
	Scope     string
	Key       string
	ImageHash string
	Ext       string
	UpdatedAt int64
}

// SetPlaylistCover upserts a cover mapping, the row alone: a cover's file and its
// row change together, through PutPlaylistCover and CopyPlaylistCover. A statement
// that answers an error may have written the row all the same, so the row, read
// again, decides: an error says that it does not name c's hash, or that it could not
// be read. Writer contract — s.mu.
func (s *Store) SetPlaylistCover(ctx context.Context, c PlaylistCover) error {
	if c.Scope == "" || c.Key == "" || c.ImageHash == "" {
		return errors.New("manifest: SetPlaylistCover requires scope, key, image_hash")
	}
	if c.Ext == "" {
		c.Ext = "jpg"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var prev sql.NullString
	switch err := s.db.QueryRowContext(ctx,
		`SELECT image_hash FROM playlist_covers WHERE scope = ? AND key = ?`, c.Scope, c.Key).Scan(&prev); {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		// What the row named before is not known, so a success here announces nothing.
		return s.unlessRecorded(ctx, c, err)
	}
	changed := !prev.Valid || prev.String != c.ImageHash
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO playlist_covers (scope, key, image_hash, ext, updated_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(scope, key) DO UPDATE SET
			image_hash = excluded.image_hash,
			ext        = excluded.ext,
			updated_at = excluded.updated_at
	`, c.Scope, c.Key, c.ImageHash, c.Ext, c.UpdatedAt)
	if err != nil {
		if err = s.unlessRecorded(ctx, c, err); err != nil {
			return err
		}
	}
	if changed && coverChangesPlaylistList(ctx, s.db, c.Scope, c.Key) {
		s.notePlaylists(ctx)
	}
	return nil
}

// unlessRecorded judges err, the answer of a statement of SetPlaylistCover, by c's
// row: nil where the row names c's hash all the same, else err, beside it the error
// of a row that cannot be read. Its caller holds s.mu.
func (s *Store) unlessRecorded(ctx context.Context, c PlaylistCover, err error) error {
	row, ok, rerr := s.GetPlaylistCover(context.WithoutCancel(ctx), c.Scope, c.Key)
	switch {
	case rerr != nil:
		return fmt.Errorf("%w; reading its row again: %w", err, rerr)
	case ok && row.ImageHash == c.ImageHash:
		return nil
	}
	return err
}

// GetPlaylistCover returns the cover mapping for (scope,key); ok=false when
// none exists. Read path — no s.mu.
func (s *Store) GetPlaylistCover(ctx context.Context, scope, key string) (PlaylistCover, bool, error) {
	var c PlaylistCover
	err := s.db.QueryRowContext(ctx, `
		SELECT scope, key, image_hash, ext, updated_at
		  FROM playlist_covers WHERE scope = ? AND key = ?
	`, scope, key).Scan(&c.Scope, &c.Key, &c.ImageHash, &c.Ext, &c.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return PlaylistCover{}, false, nil
	}
	if err != nil {
		return PlaylistCover{}, false, err
	}
	return c, true, nil
}

// DeletePlaylistCover removes a cover mapping, the row alone, and returns the
// removed row's (hash, ext); ok=false when there was nothing to remove. A cover
// is removed with its on-disk JPEG by RemovePlaylistCover. Writer contract — s.mu.
func (s *Store) DeletePlaylistCover(ctx context.Context, scope, key string) (hash, ext string, ok bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row := s.db.QueryRowContext(ctx,
		`SELECT image_hash, ext FROM playlist_covers WHERE scope = ? AND key = ?`, scope, key)
	switch e := row.Scan(&hash, &ext); {
	case errors.Is(e, sql.ErrNoRows):
		return "", "", false, nil
	case e != nil:
		return "", "", false, e
	}
	if _, e := s.db.ExecContext(ctx,
		`DELETE FROM playlist_covers WHERE scope = ? AND key = ?`, scope, key); e != nil {
		return "", "", false, e
	}
	if coverChangesPlaylistList(ctx, s.db, scope, key) {
		s.notePlaylists(ctx)
	}
	return hash, ext, true, nil
}

// PlaylistCoversByScope returns key→cover for a scope (bulk-resolve imageHash
// for the wire DTO in one query). Read path — no s.mu.
func (s *Store) PlaylistCoversByScope(ctx context.Context, scope string) (map[string]PlaylistCover, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT scope, key, image_hash, ext, updated_at
		  FROM playlist_covers WHERE scope = ?
	`, scope)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]PlaylistCover{}
	for rows.Next() {
		var c PlaylistCover
		if err := rows.Scan(&c.Scope, &c.Key, &c.ImageHash, &c.Ext, &c.UpdatedAt); err != nil {
			return nil, err
		}
		out[c.Key] = c
	}
	return out, rows.Err()
}

// PrunePlaylistCoversExcept removes covers in `scope` whose key is NOT in the
// keep set. Returns the removed rows so the caller can unlink the on-disk
// JPEGs. Writer contract — s.mu.
//
// **DELIBERATELY UNWIRED — do not "finish the job" by calling this from
// regeneration or from playlist deletion.** It was written for those two
// triggers (that is what this docblock used to say) and both turn out to be
// unsafe, which is why it has no production caller. Reviewed 2026-08-19; the
// reasoning, so it isn't re-derived as an oversight:
//
//   - **Smart-mix retirement is REVERSIBLE.** A family drops out of the engine
//     output whenever its source signal dips below a floor — `favorites`
//     returns `(GeneratedPlaylist{}, false)` at fewer than `MinFavorites` (5)
//     hearts, and the time-of-day families behave the same way. Un-hearting one
//     track would delete the cover; re-hearting brings the family back WITHOUT
//     it. Covers are operator-uploaded through the admin console, so that is
//     silently destroying authored content to reclaim a JPEG.
//   - **Playlist deletion doesn't hard-delete.** `TombstonePlaylist` sets
//     `deleted = 1`, and a newer-clock upsert REVIVES the same id (LWW). The
//     cover is still live data for that id, and keeping it is what makes a
//     revived playlist come back intact.
//
// The operator already has the precise tool: `DELETE /api/playlists/{id}/cover`
// → RemovePlaylistCover. This function stays as the primitive for a future
// EXPLICIT maintenance sweep (the `bridge upscale --gc` shape — operator-
// triggered, with the live key set computed at that moment), never for an
// automatic one. Any caller added here must be able to say why its keep-set is
// authoritative and its exclusions are permanent.
func (s *Store) PrunePlaylistCoversExcept(ctx context.Context, scope string, keep map[string]struct{}) ([]PlaylistCover, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.QueryContext(ctx,
		`SELECT scope, key, image_hash, ext, updated_at FROM playlist_covers WHERE scope = ?`, scope)
	if err != nil {
		return nil, err
	}
	// Panic-safety net. The explicit Close after the scan loop still runs
	// first (and releases the pooled connection before the DELETE loop
	// below); sql.Rows.Close is idempotent, so this double-close is safe.
	defer rows.Close()
	var candidates []PlaylistCover
	for rows.Next() {
		var c PlaylistCover
		if err := rows.Scan(&c.Scope, &c.Key, &c.ImageHash, &c.Ext, &c.UpdatedAt); err != nil {
			return nil, err
		}
		if _, ok := keep[c.Key]; !ok {
			candidates = append(candidates, c)
		}
	}
	// Release the SELECT's connection before the DELETE loop so we don't
	// hold a cursor open across the mutations (pool churn).
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Append to `removed` only AFTER the row is actually deleted, so a
	// mid-loop failure returns exactly the rows the caller may safely unlink —
	// never one still present in the DB (Gemini HIGH on PR #402).
	var removed []PlaylistCover
	for _, c := range candidates {
		if _, err := s.db.ExecContext(ctx,
			`DELETE FROM playlist_covers WHERE scope = ? AND key = ?`, c.Scope, c.Key); err != nil {
			return removed, err
		}
		removed = append(removed, c)
	}
	return removed, nil
}
