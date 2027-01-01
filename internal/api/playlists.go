package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// errMsgPlaylistIDRequired is the 400 body for a playlist route reached
// without an id. (SonarCloud go:S1192.)
const errMsgPlaylistIDRequired = "playlist id is required"

// PlaylistStore is the optional backing store for the /v1/playlists
// backup endpoints. Nil-safe — when unwired the routes return 404
// (feature-off). *manifest.Store satisfies it in production.
//
// Playlists are USER-WIDE: every paired device belongs to the bridge
// operator, so reads/writes/deletes are id-scoped, not device-scoped —
// restore is initiable from any device (advertised via the
// `playlistsCrossDevice` health feature flag). The deviceToken on the
// upsert records last-writer provenance only.
type PlaylistStore interface {
	UpsertPlaylist(ctx context.Context, deviceToken string, p manifest.PlaylistRow, items []manifest.PlaylistItemRow) error
	PutPlaylist(ctx context.Context, deviceToken string, p manifest.PlaylistRow, items []manifest.PlaylistItemRow, baseLastModifiedAt *int64) (manifest.PlaylistPutResult, error)
	BackupEpoch(ctx context.Context) (string, error)
	GetPlaylist(ctx context.Context, id string) (*manifest.PlaylistRow, []manifest.PlaylistItemRow, error)
	ListPlaylists(ctx context.Context) ([]manifest.PlaylistSummary, error)
	ListPlaylistTombstoneIDs(ctx context.Context) ([]string, error)
	TombstonePlaylist(ctx context.Context, id, deletedBy string) (bool, error)
	// CountRecentPlaylistTombstonesBy backs the mass-delete warning on
	// the DELETE path only. Never a gate: a failure here is logged and
	// the delete stands.
	CountRecentPlaylistTombstonesBy(ctx context.Context, deviceToken string, since time.Time) (manifest.PlaylistDeleteBurst, error)
}

// WithPlaylistStore wires the playlist-backup feature. Advertises the
// "playlistBackup" health-feature flag when set. Returns the receiver.
func (s *Server) WithPlaylistStore(ps PlaylistStore) *Server {
	s.playlistStore = ps
	return s
}

// playlistMaxBodyBytes caps PUT /v1/playlists/{id}. A ~2,000-track
// cross-bridge playlist with foreign references + title/artist fallback
// strings can reach a few MB; 16 MiB leaves comfortable headroom. This is
// a public-API write path, NOT an admin form, so the 1 MiB admin cap is
// far too tight here. The store holds the console's own adds to it as well.
const playlistMaxBodyBytes = manifest.MaxPlaylistBodyBytes

// Per-field bounds, enforced after the body-size cap. A well-formed payload
// can still be abusive (a 1-char-name playlist with 10M items), so bound the
// name length, item count, and id length explicitly. Clients send lowercase
// UUIDs (36 chars); 128 leaves headroom for any future id scheme while
// keeping a multi-KB id out of the TEXT PRIMARY KEY.
const (
	maxPlaylistNameLen = manifest.MaxPlaylistNameLen
	maxPlaylistItems   = manifest.MaxPlaylistItems
	maxPlaylistIDLen   = 128
)

// errPlaylistTooManyItems is the sentinel cappedPlaylistItems.UnmarshalJSON
// returns when the incoming array exceeds maxPlaylistItems. putPlaylist maps
// it to a clean 400 without the full oversized array ever being built.
var errPlaylistTooManyItems = errors.New("playlist has too many items")

// errPlaylistItemsNotArray is returned when the "items" field is present but
// is neither a JSON array nor null. Surfaces as a generic 400 (same status a
// stdlib type-mismatch would produce), keeping the wire contract intact.
var errPlaylistItemsNotArray = errors.New("playlist items must be a JSON array")

// cappedPlaylistItems is []playlistItemDTO with a decode-time item-count cap.
// The 16 MiB MaxBytesReader body cap bounds the raw bytes, but a crafted body
// of minimal items (`{}` is ~3 bytes with its separator) still decodes to
// ~1M structs (~100-200 MB transient) before the post-decode length guard
// fires — a ~10x amplification from a single authed PUT, painful on Pi-class
// hosts. No single body-size cap fixes this (a parseable item can be ~3 bytes
// while a legitimate cross-bridge item is hundreds), so the fix streams the
// array and aborts at maxPlaylistItems, bounding the struct expansion
// regardless of per-item wire size.
//
// Only the request-decode path invokes this — marshalling is unaffected (a
// named slice type serialises exactly like its underlying slice), so the
// response DTOs that embed playlistDTO are unchanged, and stored playlists
// (already capped on write) round-trip cleanly.
type cappedPlaylistItems []playlistItemDTO

func (c *cappedPlaylistItems) UnmarshalJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	// Tolerate JSON null (→ nil slice), matching stdlib slice-decode.
	if tok == nil {
		*c = nil
		return nil
	}
	if d, ok := tok.(json.Delim); !ok || d != '[' {
		return errPlaylistItemsNotArray
	}
	items := make([]playlistItemDTO, 0)
	for dec.More() {
		// Guard BEFORE decoding the (cap+1)th element so the whole oversized
		// array is never materialised.
		if len(items) >= maxPlaylistItems {
			return errPlaylistTooManyItems
		}
		var it playlistItemDTO
		if err := dec.Decode(&it); err != nil {
			return err
		}
		items = append(items, it)
	}
	// Consume AND verify the closing ']'. dec.More() returning false only tells
	// us the next byte is a closing delimiter (or EOF) — a malformed value whose
	// "items" isn't a cleanly-terminated array must not silently succeed, so
	// assert the token is actually ']'.
	closeTok, err := dec.Token()
	if err != nil {
		return err
	}
	if d, ok := closeTok.(json.Delim); !ok || d != ']' {
		return errPlaylistItemsNotArray
	}
	// Reject any trailing content after the array (defensive: the outer decoder
	// hands us exactly the array bytes, but keep the method self-validating for
	// direct callers). More() is false at EOF/whitespace, true on real garbage.
	if dec.More() {
		return errPlaylistItemsNotArray
	}
	*c = items
	return nil
}

// --- wire DTOs (the playlists contract; see PROTOCOL.md, "Playlist backup") ---

type playlistItemDTO struct {
	Position          int    `json:"position"`
	Path              string `json:"path,omitempty"`              // local, resolvable on this bridge
	OriginFingerprint string `json:"originFingerprint,omitempty"` // foreign: owning bridge fp / "local" / "smb" / "upnp" / "mpd"
	OriginPath        string `json:"originPath,omitempty"`
	Title             string `json:"title,omitempty"`
	Artist            string `json:"artist,omitempty"`
}

type playlistDTO struct {
	ID             string              `json:"id"`
	Name           string              `json:"name"`
	LastModifiedAt int64               `json:"lastModifiedAt"` // UnixNano UTC (LWW guard key)
	Items          cappedPlaylistItems `json:"items"`
	// ImageHash — SHA-256 hex of the operator-uploaded custom cover (scope
	// 'playlist', key = id), served at GET /v1/playlist-image/{id}. Omitted
	// when none (iOS uses the auto-mosaic). Additive (no ProtocolVersion bump).
	ImageHash string `json:"imageHash,omitempty"`
	// BaseLastModifiedAt is the stamp the client last read. Present, it
	// is the compare-and-swap key. Absent, the stamp guard stays.
	BaseLastModifiedAt *int64 `json:"baseLastModifiedAt,omitempty"`
	// Deleted is set on the server copy of a base_mismatch for a
	// tombstoned row, so the client can tell a live playlist from one
	// the bridge has already deleted.
	Deleted bool `json:"deleted,omitempty"`
}

type playlistSummaryDTO struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	TrackCount     int    `json:"trackCount"`
	LastModifiedAt int64  `json:"lastModifiedAt"`
	ImageHash      string `json:"imageHash,omitempty"`
}

type playlistsListResponse struct {
	Epoch     string               `json:"epoch"`
	Playlists []playlistSummaryDTO `json:"playlists"`
	// DeletedIds — ids of tombstoned playlists (deleted and not since
	// revived). What makes a delete propagate: a client's sweep removes its
	// local copy of a listed id it knows this bridge had, instead of ever
	// inferring deletion from a summary's absence. Additive (`omitempty`,
	// no ProtocolVersion bump); older clients ignore it.
	DeletedIds []string `json:"deletedIds,omitempty"`
}

type playlistStoredResponse struct {
	ID             string `json:"id"`
	Stored         bool   `json:"stored"`
	LastModifiedAt int64  `json:"lastModifiedAt"`
}

type playlistDeletedResponse struct {
	ID      string `json:"id"`
	Deleted bool   `json:"deleted"`
}

// playlistStaleResponse is the 409 body: the error envelope plus the full
// server copy so iOS can reconcile in one round-trip.
type playlistStaleResponse struct {
	Error   string      `json:"error"`
	Message string      `json:"message"`
	Server  playlistDTO `json:"server"`
}

func toPlaylistDTO(p *manifest.PlaylistRow, items []manifest.PlaylistItemRow) playlistDTO {
	out := playlistDTO{ID: p.ID, Name: p.Name, LastModifiedAt: p.LastModifiedAt, Deleted: p.Deleted}
	out.Items = make([]playlistItemDTO, 0, len(items))
	for _, it := range items {
		out.Items = append(out.Items, playlistItemDTO{
			Position:          it.Position,
			Path:              it.Path,
			OriginFingerprint: it.OriginFingerprint,
			OriginPath:        it.OriginPath,
			Title:             it.Title,
			Artist:            it.Artist,
		})
	}
	return out
}

// requirePlaylistFeature returns the device token, or writes the
// appropriate error and returns ("", false). Used at the top of every
// playlist handler. The header stays REQUIRED on all four routes even
// though reads are now user-wide — it identifies the writer on PUT
// (last-writer provenance) and keeps the device-registration binding
// fresh on every call; the documented contract is unchanged.
func (s *Server) requirePlaylistFeature(w http.ResponseWriter, r *http.Request) (string, bool) {
	if s.playlistStore == nil {
		writeError(w, http.StatusNotFound, "playlist_backup_not_supported",
			"this bridge does not store playlist backups")
		return "", false
	}
	dt := deviceTokenFromContext(r.Context())
	if dt == "" {
		writeError(w, http.StatusBadRequest, "device_token_required",
			"playlist backup requires the X-Device-Token header")
		return "", false
	}
	return dt, true
}

// listPlaylists handles GET /v1/playlists — summaries across ALL of the
// user's devices (user-wide backups; restore from any device).
func (s *Server) listPlaylists(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requirePlaylistFeature(w, r); !ok {
		return
	}
	rows, err := s.playlistStore.ListPlaylists(r.Context())
	if err != nil {
		writeErrorLog(w, r, http.StatusInternalServerError, "internal",
			"failed to list playlists", err)
		return
	}
	covers := s.coverHashesForScope(r.Context(), manifest.CoverScopePlaylist)
	resp := playlistsListResponse{Playlists: make([]playlistSummaryDTO, 0, len(rows))}
	for _, p := range rows {
		resp.Playlists = append(resp.Playlists, playlistSummaryDTO{
			ID: p.ID, Name: p.Name, TrackCount: p.TrackCount, LastModifiedAt: p.LastModifiedAt,
			ImageHash: covers[p.ID],
		})
	}
	// Tombstones are read AFTER the live rows (two plain reads, no shared
	// txn — the ListPlaylists sibling convention). A playlist tombstoned
	// between the two queries can therefore appear in BOTH lists; clients
	// that process tombstones first self-heal (the follow-up
	// GET /v1/playlists/{id} of a both-listed id 404s and is skipped).
	tombstones, err := s.playlistStore.ListPlaylistTombstoneIDs(r.Context())
	if err != nil {
		writeErrorLog(w, r, http.StatusInternalServerError, "internal",
			"failed to list playlist tombstones", err)
		return
	}
	resp.DeletedIds = tombstones
	epoch, err := s.playlistStore.BackupEpoch(r.Context())
	if err != nil {
		writeErrorLog(w, r, http.StatusInternalServerError, "internal",
			"failed to read the backup epoch", err)
		return
	}
	canon := playlistListCanon{
		DeletedIDs: tombstones,
		Playlists:  make([]playlistCanonItem, 0, len(resp.Playlists)),
	}
	if canon.DeletedIDs == nil {
		canon.DeletedIDs = []string{}
	}
	for _, p := range resp.Playlists {
		canon.Playlists = append(canon.Playlists, playlistCanonItem{
			ID: p.ID, ImageHash: p.ImageHash, LastModifiedAt: p.LastModifiedAt,
			Name: p.Name, TrackCount: p.TrackCount,
		})
	}
	etag, err := playlistListETag(epoch, canon)
	if err != nil {
		writeErrorLog(w, r, http.StatusInternalServerError, "internal",
			"failed to hash the playlist list", err)
		return
	}
	if ifNoneMatchHits(strings.Join(r.Header.Values("If-None-Match"), ","), etag, true) {
		writeNotModified(w, etag)
		return
	}
	resp.Epoch = epoch
	setETag(w, etag)
	writeJSON(w, http.StatusOK, resp)
}

// getPlaylist handles GET /v1/playlists/{id} — full playlist for restore,
// regardless of which device backed it up.
func (s *Server) getPlaylist(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requirePlaylistFeature(w, r); !ok {
		return
	}
	id := strings.ToLower(strings.TrimSpace(r.PathValue("id")))
	if id == "" {
		writeError(w, http.StatusBadRequest, "bad_request", errMsgPlaylistIDRequired)
		return
	}
	p, items, err := s.playlistStore.GetPlaylist(r.Context(), id)
	if err != nil {
		writeErrorLog(w, r, http.StatusInternalServerError, "internal",
			"failed to read playlist", err)
		return
	}
	if p == nil {
		writeError(w, http.StatusNotFound, "not_found", "no such playlist")
		return
	}
	dto := toPlaylistDTO(p, items)
	dto.ImageHash = s.coverHashForKey(r.Context(), manifest.CoverScopePlaylist, id)
	writeJSON(w, http.StatusOK, dto)
}

// putPlaylist handles PUT /v1/playlists/{id} — upsert with the backup-
// hygiene LWW guard.
func (s *Server) putPlaylist(w http.ResponseWriter, r *http.Request) {
	dt, ok := s.requirePlaylistFeature(w, r)
	if !ok {
		return
	}
	pathID := strings.ToLower(strings.TrimSpace(r.PathValue("id")))
	if pathID == "" {
		writeError(w, http.StatusBadRequest, "bad_request", errMsgPlaylistIDRequired)
		return
	}
	if len(pathID) > maxPlaylistIDLen {
		writeError(w, http.StatusBadRequest, "bad_request", "playlist id is too long")
		return
	}

	var body playlistDTO
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, playlistMaxBodyBytes))
	if err := dec.Decode(&body); err != nil {
		// The item-count cap is enforced DURING decode (see
		// cappedPlaylistItems) so a crafted array of minimal items can't
		// balloon into ~1M structs before a post-decode length check. Map
		// the sentinel to the same 400 the explicit check used to return.
		if errors.Is(err, errPlaylistTooManyItems) {
			writeError(w, http.StatusBadRequest, "bad_request", "playlist has too many items")
			return
		}
		writeErrorLog(w, r, http.StatusBadRequest, "bad_request",
			"request body must be a playlist JSON object", err)
		return
	}
	// The path id is authoritative; tolerate a mismatched/empty body id.
	id := pathID
	if body.Name == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "playlist name is required")
		return
	}
	// Defensive bounds against oversized / malformed payloads (Gemini on
	// PR #335). The 16 MiB body cap is the outer guard; these keep a
	// well-formed-but-abusive payload bounded too.
	if len(body.Name) > maxPlaylistNameLen {
		writeError(w, http.StatusBadRequest, "bad_request", "playlist name is too long")
		return
	}
	if body.LastModifiedAt <= 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "lastModifiedAt must be a positive UnixNano value")
		return
	}
	// NB: the maxPlaylistItems ceiling is enforced during decode by
	// cappedPlaylistItems.UnmarshalJSON (returning errPlaylistTooManyItems,
	// mapped to 400 above), so body.Items is already bounded here.

	items := make([]manifest.PlaylistItemRow, 0, len(body.Items))
	seenPositions := make(map[int]struct{}, len(body.Items))
	for _, it := range body.Items {
		// Position must be non-negative and unique — a duplicate position
		// would otherwise hit the (playlist_id, position) PK and surface as
		// a 500 instead of a clean 400 (Gemini HIGH on PR #335).
		if it.Position < 0 {
			writeError(w, http.StatusBadRequest, "bad_request", "playlist item position must be non-negative")
			return
		}
		if _, dup := seenPositions[it.Position]; dup {
			writeError(w, http.StatusBadRequest, "bad_request", "duplicate playlist item position")
			return
		}
		seenPositions[it.Position] = struct{}{}
		// Strict local-XOR-foreign: a local item has ONLY path; a foreign
		// item has BOTH originFingerprint AND originPath. Partially-filled
		// items (e.g. fingerprint without path) are rejected.
		isLocal := it.Path != "" && it.OriginFingerprint == "" && it.OriginPath == ""
		isForeign := it.Path == "" && it.OriginFingerprint != "" && it.OriginPath != ""
		if !isLocal && !isForeign {
			writeError(w, http.StatusBadRequest, "bad_request",
				"each playlist item must set either path (local) or both originFingerprint and originPath (foreign), and not mix them")
			return
		}
		items = append(items, manifest.PlaylistItemRow{
			Position:          it.Position,
			Path:              strings.ReplaceAll(it.Path, `\`, "/"),
			OriginFingerprint: it.OriginFingerprint,
			OriginPath:        strings.ReplaceAll(it.OriginPath, `\`, "/"),
			Title:             it.Title,
			Artist:            it.Artist,
		})
	}

	row := manifest.PlaylistRow{ID: id, DeviceToken: dt, Name: body.Name, LastModifiedAt: body.LastModifiedAt}
	res, err := s.playlistStore.PutPlaylist(r.Context(), dt, row, items, body.BaseLastModifiedAt)
	var mismatch *manifest.PlaylistBaseMismatch
	switch {
	case errors.As(err, &mismatch):
		writeJSON(w, http.StatusConflict, playlistStaleResponse{
			Error: "base_mismatch", Message: "baseLastModifiedAt does not match the stored playlist",
			Server: toPlaylistDTO(&mismatch.Row, mismatch.Items),
		})
		return
	case errors.Is(err, manifest.ErrPlaylistStale):
		// Re-read the server copy so iOS can reconcile in one round-trip.
		sp, sItems, gerr := s.playlistStore.GetPlaylist(r.Context(), id)
		if gerr != nil || sp == nil {
			writeError(w, http.StatusConflict, "stale", "server copy is newer")
			return
		}
		writeJSON(w, http.StatusConflict, playlistStaleResponse{
			Error: "stale", Message: "server copy is newer", Server: toPlaylistDTO(sp, sItems),
		})
		return
	case err != nil:
		writeErrorLog(w, r, http.StatusInternalServerError, "internal",
			"failed to store playlist", err)
		return
	}
	writeJSON(w, http.StatusOK, playlistStoredResponse{ID: id, Stored: true, LastModifiedAt: res.LastModifiedAt})
}

// deletePlaylist handles DELETE /v1/playlists/{id} — tombstone. User-wide:
// any paired device can delete any playlist (the delete then propagates
// to the user's other devices on their next sweep).
func (s *Server) deletePlaylist(w http.ResponseWriter, r *http.Request) {
	dt, ok := s.requirePlaylistFeature(w, r)
	if !ok {
		return
	}
	id := strings.ToLower(strings.TrimSpace(r.PathValue("id")))
	if id == "" {
		writeError(w, http.StatusBadRequest, "bad_request", errMsgPlaylistIDRequired)
		return
	}
	deleted, err := s.playlistStore.TombstonePlaylist(r.Context(), id, dt)
	if err != nil {
		writeErrorLog(w, r, http.StatusInternalServerError, "internal",
			"failed to delete playlist", err)
		return
	}
	if !deleted {
		writeError(w, http.StatusNotFound, "not_found", "no such playlist")
		return
	}
	// The playlist is deleted, and a second DELETE would be a 404, so what
	// follows does not end with a client that leaves.
	ctx := context.WithoutCancel(r.Context())
	// Orphan cleanup: drop any custom cover for this playlist so its JPEG
	// doesn't linger on disk after the playlist is gone (best-effort).
	// This is why a restore cannot bring the cover back: the bytes are
	// gone, and nothing keeps a copy.
	s.pruneCover(ctx, manifest.CoverScopePlaylist, id)
	s.warnOnPlaylistDeleteBurst(ctx, dt)
	writeJSON(w, http.StatusOK, playlistDeletedResponse{ID: id, Deleted: true})
}

// warnOnPlaylistDeleteBurst logs one WARN per tombstone once a device has
// deleted manifest.PlaylistDeleteBurstThreshold playlists inside
// manifest.PlaylistDeleteBurstWindow.
//
// Per tombstone, deliberately, and this is the one place in the tree where
// a repeated line is the right answer: the count is the payload. The
// M-SEARCH streak suppression exists because that ticker's failure mode is
// PERSISTENT and every line says the same thing; a delete burst is bounded
// by how many playlists exist, each line carries a different count, and
// the operator reading the journal afterwards wants to see where it
// stopped. The 2026-09-20 incident would have produced 13 lines.
//
// Never a gate. The tombstone has already committed and the client has
// already been told it will succeed; this is a note for whoever reads the
// journal later, and a failed count must not turn a successful delete into
// a 500. Runs inline rather than in a goroutine: it is one indexed-free
// COUNT over a table with one row per playlist, on a request that is
// human-paced by nature, and a goroutine here would outlive the request.
//
// ctx carries the request's values and does not end with it: a client that
// leaves while its playlist's cover is cleaned up is counted all the same.
func (s *Server) warnOnPlaylistDeleteBurst(ctx context.Context, deviceToken string) {
	if deviceToken == "" {
		return
	}
	since := time.Now().Add(-manifest.PlaylistDeleteBurstWindow)
	burst, err := s.playlistStore.CountRecentPlaylistTombstonesBy(ctx, deviceToken, since)
	if err != nil {
		logger.Warn("playlist delete burst check failed", "err", err)
		return
	}
	if burst.Count < manifest.PlaylistDeleteBurstThreshold {
		return
	}
	name := burst.DeviceName
	if name == "" {
		name = "(unnamed device)"
	}
	// tokenId from the CONTEXT, falling back to the registration's: the
	// context one is the token that authenticated THIS request, which is
	// what an operator matches against the Devices page, while the
	// registration's can lag by a rebind.
	tokenID := tokenIDFromContext(ctx)
	if tokenID == "" {
		tokenID = burst.TokenID
	}
	logger.Warn("playlist mass delete",
		"deviceName", name,
		"tokenId", tokenID,
		"deleted", burst.Count,
		"withinSec", int(manifest.PlaylistDeleteBurstWindow.Seconds()),
		"hint", "restore from the console: Playlists -> Recently deleted")
}
