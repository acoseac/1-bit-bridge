package admin

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/acoseac/1-bit-bridge/internal/librarycat"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// The player's playlist and smart-mix surface.
//
// Both existed as inventory listings only: flat, unclickable rows with a
// count, no artwork, and no way to hear anything. The operator-facing
// endpoints they read are summaries-only by design — /api/playlists
// backs the Data page's table, and /api/smart-playlists deliberately
// carries no items because the operator page server-renders its own.
//
// So the player gets its own read surface rather than widening theirs:
// tiles that carry cover refs, and detail responses hydrated through the
// SAME hydrateTracks the album page uses, so Play and Shuffle behave
// identically to an album and playability is resolved the same way.

// mosaicCovers is how many covers a tile mosaic uses. Four is the 2x2
// most players show; fewer collapses to a single full-bleed cover.
const mosaicCovers = 4

// mosaicScanDepth is how far into a collection to look for those four
// DISTINCT covers. A playlist often opens with several tracks from one
// album, so scanning only the first four would routinely yield one
// cover for a varied playlist. Bounded because this runs per tile.
const mosaicScanDepth = 40

type playerCollectionDTO struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Count    int    `json:"count"`
	Kind     string `json:"kind,omitempty"`
	Subtitle string `json:"subtitle,omitempty"`
	HasCover bool   `json:"hasCover,omitempty"`
	// CoverVersion is the hash of the uploaded cover's picture as its record
	// holds it, which the console puts into the cover's address, so another
	// picture has another address. Left out where there is no uploaded cover.
	CoverVersion string `json:"coverVersion,omitempty"`
	// Provenance, playlists only: which device last wrote this backup, or
	// that this console did (lastWriter), and when the bridge received it.
	// A smart mix has neither — it is
	// generated here — so both stay empty and omitempty drops them.
	//
	// These came off the operator page when playlists consolidated into
	// the player. They are the two facts a backup listing has that a
	// library listing does not, and dropping them would have made the
	// move a net loss of information rather than a consolidation.
	DeviceName        string `json:"deviceName,omitempty"`
	DeviceTokenPrefix string `json:"deviceTokenPrefix,omitempty"`
	UpdatedAt         string `json:"updatedAt,omitempty"`
	// Covers are up to mosaicCovers artwork refs, most-representative
	// first, for the tile mosaic. Empty when nothing in the collection
	// resolves to a local album with artwork.
	Covers []playerCoverRefDTO `json:"covers,omitempty"`
	// OutOfSeason, smart mixes only, marks a family the 1-bit app is not
	// shown now: the Christmas family outside 1 December to 5 January, UTC,
	// which GET /v1/smart-playlists leaves out (smartMixOutOfSeason). The
	// console still lists it, marked, so an operator can see it, regenerate
	// it or give it a cover before its season.
	OutOfSeason bool `json:"outOfSeason,omitempty"`
}

// playerCoverRefDTO is the pair coverURL() needs, named to match
// playerAlbumDTO so the client helper works on it unchanged.
type playerCoverRefDTO struct {
	ArtworkMBID    string `json:"artworkMBID"`
	ArtworkVersion string `json:"artworkVersion,omitempty"`
}

type playerCollectionsResponse struct {
	Collections []playerCollectionDTO `json:"collections"`
	SnapshotAt  string                `json:"snapshotAt"`
}

type playerCollectionDetailResponse struct {
	Collection playerCollectionDTO `json:"collection"`
	Tracks     []playerTrackDTO    `json:"tracks"`
	// Unresolved counts members that could not be turned into playable
	// rows — foreign refs from another bridge, or tracks deleted since
	// the backup. Reported rather than hidden: silently dropping them
	// makes the detail page disagree with the count on the tile, and the
	// operator's own Data page.
	Unresolved int `json:"unresolved,omitempty"`
	// UnresolvedItems names them, up to maxUnresolvedListed.
	//
	// The count alone was all the player ever had, and it is the one
	// thing the retired operator table could say that this could not:
	// WHICH members are missing, and whether each is another bridge's
	// or simply gone. That is what an operator repairing a backup
	// needs, so the list travels with the count rather than staying
	// behind on a page that no longer exists.
	UnresolvedItems []playerUnresolvedItemDTO `json:"unresolvedItems,omitempty"`
	SnapshotAt      string                    `json:"snapshotAt"`
}

// playerUnresolvedItemDTO is one collection member that could not be
// turned into a playable row: a foreign reference this bridge never
// resolves, or a local path whose file has gone since the backup.
//
// Origin is a DISPLAY string, not the raw pair — the fingerprint of
// another bridge is an identifier the reader can do nothing with, and
// the path is the part that identifies the track.
type playerUnresolvedItemDTO struct {
	Position int    `json:"position"`
	Title    string `json:"title,omitempty"`
	Artist   string `json:"artist,omitempty"`
	Origin   string `json:"origin,omitempty"`
	Foreign  bool   `json:"foreign,omitempty"`
}

// maxUnresolvedListed bounds the named half of the unresolved report.
// The COUNT is always exact; only the list is capped, because a
// playlist backed up from a device whose library this bridge does not
// hold could otherwise name every one of its 5,000 members in a
// response nobody reads past the first screen of.
const maxUnresolvedListed = 200

// apiPlayerPlaylists handles GET /api/player/playlists.
func (s *Server) apiPlayerPlaylists(w http.ResponseWriter, r *http.Request) {
	name, err := nameFilter(r.URL.Query().Get("q"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	cat, ok := s.playerCatalog(w, r)
	if !ok {
		return
	}
	rows, err := s.deps.Manifest.ListAllPlaylistsForAdmin(r.Context())
	if err != nil {
		logger.Error("player playlists", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", errMsgInternal)
		return
	}
	// A playlist matches on its name, folded as the catalog's names are.
	rows = namedOnly(rows, name, func(p manifest.AdminPlaylistSummary) string { return librarycat.SortKey(p.Name) })
	// One query for every tile's leading paths, not one per playlist.
	heads, err := s.deps.Manifest.PlaylistHeadPaths(r.Context(), mosaicScanDepth)
	if err != nil {
		// Mosaics are decoration; a failure here costs artwork, not the
		// listing.
		logger.Warn("player playlists: head paths", "err", err)
		heads = nil
	}
	covers := s.coverSet(r, manifest.CoverScopePlaylist)
	devices := s.deviceNamesByToken(r)

	out := make([]playerCollectionDTO, 0, len(rows))
	for _, p := range rows {
		cover, hasCover := covers[strings.ToLower(p.ID)]
		writer, writerToken := lastWriter(devices, p.DeviceToken)
		out = append(out, playerCollectionDTO{
			ID: p.ID, Name: p.Name, Count: p.TrackCount,
			HasCover:          hasCover,
			CoverVersion:      cover.ImageHash,
			Covers:            mosaicFor(cat, heads[p.ID]),
			DeviceName:        writer,
			DeviceTokenPrefix: writerToken,
			UpdatedAt:         nsToRFC3339(p.UpdatedAt),
		})
	}
	writeJSON(w, http.StatusOK, playerCollectionsResponse{
		Collections: out, SnapshotAt: snapshotStamp(cat.BuiltAt),
	})
}

// apiPlayerPlaylistDetail handles GET /api/player/playlists/{id}.
func (s *Server) apiPlayerPlaylistDetail(w http.ResponseWriter, r *http.Request) {
	cat, ok := s.playerCatalog(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if id == "" || len(id) > maxPlayerCollectionID {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid playlist id")
		return
	}
	// Id-scoped, no device token: playlists stopped being per-device in
	// v1.7, so the player needs none — unlike the older
	// /api/playlists/detail?device=&id=.
	row, items, err := s.deps.Manifest.GetPlaylist(r.Context(), id)
	if err != nil {
		logger.Error("player playlist detail", "id", id, "err", err)
		writeError(w, http.StatusInternalServerError, "internal", errMsgInternal)
		return
	}
	if row == nil {
		writeError(w, http.StatusNotFound, "not_found", "no such playlist")
		return
	}
	paths := make([]string, 0, len(items))
	for _, it := range items {
		if it.Path != "" {
			paths = append(paths, it.Path)
		}
	}
	tracks, err := s.hydrateTracks(r, cat, paths)
	if err != nil {
		logger.Error("player playlist tracks", "id", id, "err", err)
		writeError(w, http.StatusInternalServerError, "internal", errMsgInternal)
		return
	}
	covers := s.coverSet(r, manifest.CoverScopePlaylist)
	cover, hasCover := covers[strings.ToLower(row.ID)]
	writer, writerToken := lastWriter(s.deviceNamesByToken(r), row.DeviceToken)
	writeJSON(w, http.StatusOK, playerCollectionDetailResponse{
		Collection: playerCollectionDTO{
			ID: row.ID, Name: row.Name, Count: len(items), HasCover: hasCover,
			CoverVersion:      cover.ImageHash,
			Covers:            mosaicFor(cat, paths),
			DeviceName:        writer,
			DeviceTokenPrefix: writerToken,
			UpdatedAt:         nsToRFC3339(row.UpdatedAt),
		},
		Tracks:          tracks,
		Unresolved:      len(items) - len(tracks),
		UnresolvedItems: unresolvedPlaylistItems(items, tracks),
		SnapshotAt:      snapshotStamp(cat.BuiltAt),
	})
}

// playerMixesResponse is GET /api/player/mixes: the stored mixes, and the
// smart-mix switch they depend on.
//
// Enabled is the switch, read per request (SmartPlaylists.EffectiveEnabled,
// the regenerator's own reading), with no mixes while it is off. The Smart
// mixes page draws its off state from it and redraws from it after its own
// gear saves the switch; it read the page seed until 2026-09-28, once per
// page load, so that save left "Smart mixes are off" beside "Saved." until a
// reload (backlog B35). Managed says the control plane owns the switch, so
// the page must not tell the reader to turn it on: its gear leaves that
// switch out.
type playerMixesResponse struct {
	playerCollectionsResponse
	Enabled bool `json:"enabled"`
	Managed bool `json:"managed,omitempty"`
}

// apiPlayerMixes handles GET /api/player/mixes.
func (s *Server) apiPlayerMixes(w http.ResponseWriter, r *http.Request) {
	cfg := s.deps.CfgHolder.Load()
	managed := cfg.Deployment.IsManagedSettingOrImplied("smartPlaylistsEnabled")
	if !cfg.SmartPlaylists.EffectiveEnabled() {
		// Off answers before the catalog: nothing here needs it, and a
		// catalog too large to build must not hide the switch's state.
		writeJSON(w, http.StatusOK, playerMixesResponse{
			playerCollectionsResponse: playerCollectionsResponse{Collections: []playerCollectionDTO{}},
			Managed:                   managed,
		})
		return
	}
	cat, ok := s.playerCatalog(w, r)
	if !ok {
		return
	}
	rows, err := s.deps.Manifest.LoadSmartPlaylists(r.Context())
	if err != nil {
		logger.Error("player mixes", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", errMsgInternal)
		return
	}
	covers := s.coverSet(r, manifest.CoverScopeSmartMix)
	now := s.now()
	out := make([]playerCollectionDTO, 0, len(rows))
	for _, m := range rows {
		cover, hasCover := covers[strings.ToLower(m.Slug)]
		out = append(out, playerCollectionDTO{
			ID: m.Slug, Name: m.Title, Kind: m.Kind, Subtitle: m.Subtitle,
			Count:        smartPlaylistItemCount(m),
			HasCover:     hasCover,
			CoverVersion: cover.ImageHash,
			Covers:       mosaicFor(cat, smartMixHeadPaths(m, mosaicScanDepth)),
			OutOfSeason:  smartMixOutOfSeason(m.Kind, now),
		})
	}
	writeJSON(w, http.StatusOK, playerMixesResponse{
		playerCollectionsResponse: playerCollectionsResponse{
			Collections: out, SnapshotAt: snapshotStamp(cat.BuiltAt),
		},
		Enabled: true,
		Managed: managed,
	})
}

// apiPlayerMixDetail handles GET /api/player/mixes/{slug}.
func (s *Server) apiPlayerMixDetail(w http.ResponseWriter, r *http.Request) {
	cat, ok := s.playerCatalog(w, r)
	if !ok {
		return
	}
	slug := r.PathValue("slug")
	if !smartMixSlugPattern.MatchString(slug) {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid mix slug")
		return
	}
	rows, err := s.deps.Manifest.LoadSmartPlaylists(r.Context())
	if err != nil {
		logger.Error("player mix detail", "slug", slug, "err", err)
		writeError(w, http.StatusInternalServerError, "internal", errMsgInternal)
		return
	}
	// Linear scan, not a binary search: LoadSmartPlaylists orders by
	// POSITION (the homepage order), not by slug, and the family count
	// is in the low tens.
	var row *manifest.StoredSmartPlaylist
	for j := range rows {
		if rows[j].Slug == slug {
			row = &rows[j]
			break
		}
	}
	if row == nil {
		writeError(w, http.StatusNotFound, "not_found", "no such mix")
		return
	}
	// smartMixTracksForView already flattens the time-of-day family's 24
	// hourly pools into one deduped list — reused rather than re-derived
	// so the player and the operator page agree on what a mix contains.
	views := smartMixTracksForView(*row)
	paths := make([]string, 0, len(views))
	for _, v := range views {
		if v.Path != "" {
			paths = append(paths, v.Path)
		}
	}
	tracks, err := s.hydrateTracks(r, cat, paths)
	if err != nil {
		logger.Error("player mix tracks", "slug", slug, "err", err)
		writeError(w, http.StatusInternalServerError, "internal", errMsgInternal)
		return
	}
	covers := s.coverSet(r, manifest.CoverScopeSmartMix)
	cover, hasCover := covers[strings.ToLower(row.Slug)]
	writeJSON(w, http.StatusOK, playerCollectionDetailResponse{
		Collection: playerCollectionDTO{
			ID: row.Slug, Name: row.Title, Kind: row.Kind, Subtitle: row.Subtitle,
			Count: len(views), HasCover: hasCover, CoverVersion: cover.ImageHash, Covers: mosaicFor(cat, paths),
			OutOfSeason: smartMixOutOfSeason(row.Kind, s.now()),
		},
		Tracks:     tracks,
		Unresolved: len(views) - len(tracks),
		SnapshotAt: snapshotStamp(cat.BuiltAt),
	})
}

// mosaicFor picks up to mosaicCovers DISTINCT album covers from a
// collection's leading paths.
//
// Albums with no artwork are skipped BEFORE the count is reached, not
// after: an empty ArtworkMBID would otherwise consume a quadrant and
// render as a hole in the mosaic. Fewer than four survivors is a normal
// outcome, and the client collapses to a single cover rather than
// drawing a partial grid.
func mosaicFor(cat *librarycat.Catalog, paths []string) []playerCoverRefDTO {
	if len(paths) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, mosaicCovers)
	out := make([]playerCoverRefDTO, 0, mosaicCovers)
	for _, p := range paths {
		albumID, ok := cat.AlbumIDForPath(p)
		if !ok {
			continue
		}
		if _, dup := seen[albumID]; dup {
			continue
		}
		album, ok := cat.AlbumByID(albumID)
		if !ok || album.ArtworkMBID == "" {
			continue
		}
		seen[albumID] = struct{}{}
		out = append(out, playerCoverRefDTO{
			ArtworkMBID: album.ArtworkMBID, ArtworkVersion: album.ArtworkVersion,
		})
		if len(out) == mosaicCovers {
			break
		}
	}
	return out
}

// smartMixHeadPaths returns a mix's leading member paths, bounded.
func smartMixHeadPaths(row manifest.StoredSmartPlaylist, limit int) []string {
	views := smartMixTracksForView(row)
	if len(views) > limit {
		views = views[:limit]
	}
	out := make([]string, 0, len(views))
	for _, v := range views {
		if v.Path != "" {
			out = append(out, v.Path)
		}
	}
	return out
}

// coverSet returns the keys in a cover scope that have an uploaded
// image, lowercased to match the serve route's normalization.
//
// A failure degrades to "no covers": the mosaic is the fallback, so the
// tile still renders.
func (s *Server) coverSet(r *http.Request, scope string) map[string]manifest.PlaylistCover {
	got, err := s.deps.Manifest.PlaylistCoversByScope(r.Context(), scope)
	if err != nil {
		logger.Warn("player collection covers", "scope", scope, "err", err)
		return nil
	}
	out := make(map[string]manifest.PlaylistCover, len(got))
	for k, v := range got {
		out[strings.ToLower(k)] = v
	}
	return out
}

// maxPlayerCollectionID bounds a playlist id before it reaches the
// store. Mirrors the wire's own maxPlaylistIDLen.
const maxPlayerCollectionID = 128

// smartMixSlugPattern bounds a family slug. Slugs are generated by the
// engine from a closed set of family names, so a strict lowercase-and-
// dash alphabet is the whole space.
var smartMixSlugPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,63}$`)

// collectionCoverScopes is the closed set of scopes the cover route
// serves. Validated against the manifest constants rather than passed
// through, because the value becomes part of a filename.
var collectionCoverScopes = map[string]bool{
	manifest.CoverScopePlaylist: true,
	manifest.CoverScopeSmartMix: true,
}

// apiPlayerCollectionCover handles
// GET /api/library/collection-cover/{scope}/{key}.
//
// The loopback twin of /v1/{playlist,smart-playlist}-image, which are
// BEARER-authed and therefore unreachable from the cookie-authed
// console. Same files, same normalization; no new auth layer, matching
// the admin posture.
func (s *Server) apiPlayerCollectionCover(w http.ResponseWriter, r *http.Request) {
	if s.deps.Manifest == nil {
		writeError(w, http.StatusNotFound, "not_found", "covers not wired")
		return
	}
	cfg := s.deps.CfgHolder.Load()
	if cfg == nil {
		writeError(w, http.StatusInternalServerError, "internal", "config unavailable")
		return
	}
	scope := r.PathValue("scope")
	if !collectionCoverScopes[scope] {
		writeError(w, http.StatusBadRequest, "bad_request", "unknown cover scope")
		return
	}
	// Lowercased + trimmed to match how the covers were stored, then
	// bounded BEFORE any path join — the value ends up in a filename.
	key := strings.ToLower(strings.TrimSpace(r.PathValue("key")))
	if key == "" || len(key) > maxPlayerCollectionID || !collectionKeyPattern.MatchString(key) {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid cover key")
		return
	}
	cover, ok, err := s.deps.Manifest.GetPlaylistCover(r.Context(), scope, key)
	if err != nil {
		logger.Error("collection cover lookup", "scope", scope, "err", err)
		writeError(w, http.StatusInternalServerError, "internal", errMsgInternal)
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "no cover")
		return
	}
	// Read once and served from memory: an upload can replace the file right after,
	// and the bytes hashed below must be the ones the answer carries.
	name := manifest.PlaylistCoverFilename(scope, key, cover.Ext)
	picture, modTime, err := manifest.ReadPlaylistCoverFile(filepath.Join(manifest.PlaylistCoverDir(cfg.DataDir), name))
	if os.IsNotExist(err) {
		writeError(w, http.StatusNotFound, "not_found", "no cover")
		return
	}
	if err != nil {
		logger.Error("collection cover read", "scope", scope, "err", err)
		writeError(w, http.StatusInternalServerError, "internal", errMsgInternal)
		return
	}
	w.Header().Set("Content-Type", coverContentType(cover.Ext))
	w.Header().Set("Cache-Control", collectionCoverCacheControl(picture, r.URL.Query().Get("v")))
	http.ServeContent(w, r, name, modTime, bytes.NewReader(picture))
}

// collectionCoverCacheControl says how long a browser may keep picture under an
// address whose v is version: a day where it has none, a year where version is the
// hash of these very bytes, and not at all where it is another picture's.
//
// The version is held to the bytes served, never to the record: a cover's file is
// replaced before its record, under no lock a reader takes, so no order of reading
// the two tells which picture is served. And a day under another picture's address is
// too long: once that picture is chosen again its address is back, and the browser
// would show what it kept there.
func collectionCoverCacheControl(picture []byte, version string) string {
	if version == "" {
		return cacheControlPrivateDay
	}
	if sum := sha256.Sum256(picture); hex.EncodeToString(sum[:]) != version {
		return "private, no-store"
	}
	return "private, max-age=31536000, immutable"
}

// collectionKeyPattern bounds a cover key: a playlist UUID or a family
// slug, both of which live in this alphabet.
var collectionKeyPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,127}$`)

func coverContentType(ext string) string {
	switch strings.ToLower(strings.TrimPrefix(ext, ".")) {
	case "png":
		return "image/png"
	case "webp":
		return "image/webp"
	default:
		return "image/jpeg"
	}
}

// deviceNamesByToken maps a device's FULL recovery token to its display
// name, from the registration roster.
//
// Keyed on the full token rather than the redacted prefix because both
// sides of the lookup are server-side here — the retired operator table
// had to match on the prefix only because its rows had already been
// redacted for the wire.
//
// A roster read failure degrades to an empty map, never an error: a
// missing name costs the reader a "backed up by" line, and taking the
// playlist grid down over it would be the worse trade. (The same rule
// the retired loadDeviceNames followed on the client.)
func (s *Server) deviceNamesByToken(r *http.Request) map[string]string {
	if s.deps.Manifest == nil {
		return nil
	}
	regs, err := s.deps.Manifest.ListDeviceRegistrations(r.Context())
	if err != nil {
		logger.Warn("player collections: device roster", "err", err)
		return nil
	}
	out := make(map[string]string, len(regs))
	for _, d := range regs {
		if d.DeviceToken != "" && d.DeviceName != "" {
			out[d.DeviceToken] = d.DeviceName
		}
	}
	return out
}

// unresolvedPlaylistItems names the members hydrateTracks dropped.
//
// Derived by SUBTRACTING the hydrated paths from the stored items
// rather than by re-deriving the drop rule: hydrateTracks skips a path
// for reasons this function has no business knowing (deleted since the
// snapshot, newly duplicate-suppressed), and a second copy of that
// judgement would disagree with the count sitting next to it the first
// time either side changed.
func unresolvedPlaylistItems(items []manifest.PlaylistItemRow, tracks []playerTrackDTO) []playerUnresolvedItemDTO {
	if len(items) == len(tracks) {
		return nil
	}
	// COUNTS, not a set. A playlist may hold the same path at two
	// positions (`playlist_items` is keyed on position, not path), and a
	// set would let one hydrated row account for both — the count above
	// would then report an unresolved member this list never names.
	//
	// Not reachable today: hydrateTracks iterates its INPUT paths, so a
	// doubled path yields two rows and the two agree. The counts make the
	// function correct without depending on that, which is the same
	// reason it subtracts rather than re-deriving the drop rule.
	kept := make(map[string]int, len(tracks))
	for _, t := range tracks {
		kept[t.Path]++
	}
	out := make([]playerUnresolvedItemDTO, 0, min(len(items)-len(tracks), maxUnresolvedListed))
	for _, it := range items {
		if it.Path != "" {
			if kept[it.Path] > 0 {
				kept[it.Path]--
				continue
			}
		}
		if len(out) == maxUnresolvedListed {
			break
		}
		foreign := it.OriginFingerprint != "" || it.OriginPath != ""
		origin := it.Path
		if foreign {
			origin = it.OriginPath
		}
		out = append(out, playerUnresolvedItemDTO{
			Position: it.Position, Title: it.Title, Artist: it.Artist,
			Origin: origin, Foreign: foreign,
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
