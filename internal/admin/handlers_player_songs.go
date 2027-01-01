package admin

import (
	"cmp"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/acoseac/1-bit-bridge/internal/ctxerr"
	"github.com/acoseac/1-bit-bridge/internal/librarycat"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// What the web player's pages save (backlog B2040): songs into a playlist, a
// new playlist with songs in it, and the heart of one song or album.
//
// These are a person's real playlists and favorites, and every phone takes this
// bridge's copy of them. A list that a page sent back would lose whatever the
// page could not show and whatever a phone changed since, on every device. So a
// page says what to add or to change, and the store works on what it holds, with
// no other writer between its read and its write. Songs are named by their
// paths, and their titles and artists are the library's own.

// maxSavedTracks is how many songs one request may name.
const maxSavedTracks = 5000

// The words these routes refuse with, beside the console's own.
const (
	errCodeDemoReadOnly  = "demo_read_only"
	errCodeNotInLibrary  = "not_in_library"
	errCodeBackslash     = "backslash_in_name"
	errCodeBadName       = "bad_name"
	errCodeNameTaken     = "playlist_name_taken"
	errCodePlaylistFull  = "playlist_full"
	errCodeFavoritesFull = "favorites_full"
	errCodeAlbumUnnamed  = "album_unnamed"
)

// notInDemo refuses a save on a demo bridge before anything of it is read. Its
// visitors share one bridge, and no phone keeps favorites on it.
func (s *Server) notInDemo(save http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.deps.CfgHolder.Load().Demo.Enabled {
			writeError(w, http.StatusForbidden, errCodeDemoReadOnly,
				"This is a demo bridge: its playlists and favorites can't be changed.")
			return
		}
		save(w, r)
	}
}

// saveFailed answers what the store could not do in fixed words. The error is
// in the log, unless it is only that the reader left.
func saveFailed(w http.ResponseWriter, r *http.Request, what string, err error) {
	if failure := ctxerr.WithoutCancellation(r.Context(), err); failure != nil {
		logger.Error("player: "+what, "err", failure)
	}
	writeError(w, http.StatusInternalServerError, "internal", errMsgInternal)
}

// playerPlaylistNameDTO is a playlist as the songs' menu lists it.
type playerPlaylistNameDTO struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Count int    `json:"count"`
}

type playerPlaylistNamesResponse struct {
	Playlists []playerPlaylistNameDTO `json:"playlists"`
}

// apiPlayerPlaylistNames handles GET /api/player/playlist-names: every live
// playlist, by name. The Playlists page's own list works out covers for each
// one, which is too dear for a menu.
func (s *Server) apiPlayerPlaylistNames(w http.ResponseWriter, r *http.Request) {
	rows, err := s.deps.Manifest.ListAllPlaylistsForAdmin(r.Context())
	if err != nil {
		saveFailed(w, r, "the playlists' names cannot be read", err)
		return
	}
	out := make([]playerPlaylistNameDTO, 0, len(rows))
	for _, p := range rows {
		out = append(out, playerPlaylistNameDTO{ID: p.ID, Name: p.Name, Count: p.TrackCount})
	}
	slices.SortFunc(out, func(a, b playerPlaylistNameDTO) int {
		return cmp.Or(
			cmp.Compare(librarycat.SortKey(a.Name), librarycat.SortKey(b.Name)),
			cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
	})
	writeJSON(w, http.StatusOK, playerPlaylistNamesResponse{Playlists: out})
}

// playerPlaylistSavedDTO is what became of the songs a request named, in
// numbers: put in, in the playlist before, and left out. Of those left out,
// Backslash are in this library, under a name phones can't save, and the others
// are not in it.
type playerPlaylistSavedDTO struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Added     int    `json:"added"`
	Already   int    `json:"already"`
	LeftOut   int    `json:"leftOut"`
	Backslash int    `json:"backslash"`
}

// playerNameTakenDTO is the refusal of a name that a playlist has, with that
// playlist, so the page can offer to add to it instead.
type playerNameTakenDTO struct {
	Error   string `json:"error"`
	Message string `json:"message"`
	ID      string `json:"id"`
	Name    string `json:"name"`
}

// apiPlayerPlaylistCreate handles POST /api/player/playlists: a new playlist,
// with the songs in it.
func (s *Server) apiPlayerPlaylistCreate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name   string   `json:"name"`
		Tracks []string `json:"tracks"`
	}
	if !decodePlayerBodyWithin(w, r, playerRoutePlaylist, controlMaxBodyBytes, &body) {
		return
	}
	songs, left, ok := s.librarySongs(w, r, body.Tracks)
	if !ok {
		return
	}
	id, err := newPlaylistUUID()
	if err != nil {
		saveFailed(w, r, "no id for a new playlist", err)
		return
	}
	done, err := s.deps.Manifest.CreatePlaylist(r.Context(), manifest.ConsoleDeviceToken, id, body.Name, songs)
	answerPlaylistSave(w, r, id, done, left, err)
}

// apiPlayerPlaylistAdd handles POST /api/player/playlists/{id}/tracks: the
// songs go to the end of the playlist, but for those that are in it.
func (s *Server) apiPlayerPlaylistAdd(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" || len(id) > maxPlayerCollectionID {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid playlist id")
		return
	}
	var body struct {
		Tracks []string `json:"tracks"`
	}
	if !decodePlayerBodyWithin(w, r, playerRoutePlaylist, controlMaxBodyBytes, &body) {
		return
	}
	songs, left, ok := s.librarySongs(w, r, body.Tracks)
	if !ok {
		return
	}
	done, err := s.deps.Manifest.AddToPlaylist(r.Context(), manifest.ConsoleDeviceToken, id, songs)
	answerPlaylistSave(w, r, id, done, left, err)
}

// answerPlaylistSave says what became of a save into the playlist id.
func answerPlaylistSave(w http.ResponseWriter, r *http.Request, id string, done manifest.PlaylistAdded, left songsLeftOut, err error) {
	var taken *manifest.PlaylistNameTaken
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, playerPlaylistSavedDTO{
			ID: id, Name: done.Name, Added: done.Added, Already: done.Already, LeftOut: left.all, Backslash: left.backslash,
		})
	case errors.As(err, &taken):
		writeJSON(w, http.StatusConflict, playerNameTakenDTO{
			Error: errCodeNameTaken, Message: "A playlist has that name already.", ID: taken.ID, Name: taken.Name,
		})
	case errors.Is(err, manifest.ErrPlaylistName):
		writeError(w, http.StatusBadRequest, errCodeBadName, "A playlist needs a name, at most 1,024 bytes long.")
	case errors.Is(err, manifest.ErrPlaylistNotThere):
		writeError(w, http.StatusNotFound, "not_found", "That playlist isn't there any more.")
	case errors.Is(err, manifest.ErrPlaylistTooLarge):
		writeError(w, http.StatusConflict, errCodePlaylistFull,
			"Nothing was added: the playlist would be larger than a phone can send back.")
	default:
		saveFailed(w, r, "a playlist cannot be saved", err)
	}
}

// songsLeftOut is how many songs of a request are not saved, and how many of
// those the library has, under a path with a backslash in it.
type songsLeftOut struct{ all, backslash int }

// librarySongs is the songs a request names, each once and in its order, as the
// library has them, and how many it leaves out. ok is false once it has refused:
// a request that names none, too many or no path at all, and one none of whose
// songs can be saved.
//
// A song that plays from another bridge or a media server is one like any
// other: GET /v1/manifest gives it to phones under this path
// (TestARoutedSongGoesWhereAPhoneFindsIt).
//
// A song with a backslash in its path, which Linux and macOS allow, is left out.
// The PUT of a playlist or of the favorites writes each one as a slash, so after
// a phone's next save the entry would name another song or none
// (TestWhatTheConsoleSavedIsTheSameAfterAPhonesPut).
func (s *Server) librarySongs(w http.ResponseWriter, r *http.Request, paths []string) (songs []manifest.PlaylistSong, left songsLeftOut, ok bool) {
	switch {
	case len(paths) == 0:
		writeError(w, http.StatusBadRequest, "bad_request", "No song was named.")
		return nil, left, false
	case len(paths) > maxSavedTracks:
		writeError(w, http.StatusBadRequest, errCodeTooManyTracks, "At most 5,000 songs can be added at a time.")
		return nil, left, false
	case slices.ContainsFunc(paths, func(p string) bool { return p == "" || len(p) > maxControlPathBytes }):
		writeError(w, http.StatusBadRequest, errCodeBadTrack, "A song is named by its path in the library.")
		return nil, left, false
	}
	rows, err := s.deps.Manifest.CatalogTrackRowsForPaths(r.Context(), paths)
	if err != nil {
		saveFailed(w, r, "the songs to save cannot be read", err)
		return nil, left, false
	}
	served := make(map[string]manifest.CatalogTrackRow, len(rows))
	for _, row := range rows {
		served[row.Path] = row
	}
	named := make(map[string]bool, len(paths))
	for _, p := range paths {
		if named[p] {
			continue
		}
		named[p] = true
		row, there := served[p]
		if there && !strings.Contains(p, `\`) {
			songs = append(songs, manifest.PlaylistSong{Path: row.Path, Title: row.Title, Artist: row.Artist})
			continue
		}
		left.all++
		if there {
			left.backslash++
		}
	}
	switch {
	case len(songs) > 0:
		return songs, left, true
	case left.backslash == 0:
		writeError(w, http.StatusNotFound, errCodeNotInLibrary, "This bridge's library doesn't have that any more.")
	case left.all == 1:
		writeError(w, http.StatusBadRequest, errCodeBackslash,
			"This song's file name has a backslash in it, which phones can't save. Rename the file first.")
	default:
		writeError(w, http.StatusBadRequest, errCodeBackslash,
			"None of these songs can be saved: phones can't save a file name with a backslash in it. Rename the files first.")
	}
	return nil, left, false
}

// playerFavoriteSavedDTO is a heart as it is now, and whether this request is
// what made it so.
type playerFavoriteSavedDTO struct {
	Favorite bool `json:"favorite"`
	Changed  bool `json:"changed"`
}

// apiPlayerFavoriteSet handles POST /api/player/favorites: one song or one
// album is a favorite from now on, or isn't one any more. The page says which of
// the two it wants, so an old page never turns round what a phone just did.
func (s *Server) apiPlayerFavoriteSet(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Track    *string `json:"track"`
		Album    *string `json:"album"`
		Favorite *bool   `json:"favorite"`
	}
	if !decodePlayerBody(w, r, playerRouteFavorite, &body) {
		return
	}
	if (body.Track == nil) == (body.Album == nil) || body.Favorite == nil {
		writeError(w, http.StatusBadRequest, "bad_request", "One track or one album, and whether it is a favorite.")
		return
	}
	change := manifest.FavoriteChange{Favorite: *body.Favorite}
	ok := false
	if body.Track != nil {
		change.Track, ok = s.songToHeart(w, r, *body.Track, change.Favorite)
	} else {
		change.Album, ok = s.albumToHeart(w, r, *body.Album, change.Favorite)
	}
	if !ok {
		return
	}
	changed := false
	if change.Track != nil || change.Album != nil {
		var err error
		if changed, err = s.deps.Manifest.SetFavorite(r.Context(), manifest.ConsoleDeviceToken, change); err != nil {
			if errors.Is(err, manifest.ErrFavoritesFull) {
				writeError(w, http.StatusConflict, errCodeFavoritesFull, "The favorites are full: a phone couldn't send one more back.")
				return
			}
			saveFailed(w, r, "a favorite cannot be saved", err)
			return
		}
	}
	writeJSON(w, http.StatusOK, playerFavoriteSavedDTO{Favorite: change.Favorite, Changed: changed})
}

// songToHeart is the entry of the song at path. One to make a favorite is the
// library's own; one to take the heart from need not be there any more.
func (s *Server) songToHeart(w http.ResponseWriter, r *http.Request, path string, favorite bool) (*manifest.FavoriteTrackRow, bool) {
	if favorite {
		songs, _, ok := s.librarySongs(w, r, []string{path})
		if !ok {
			return nil, false
		}
		return &manifest.FavoriteTrackRow{Path: songs[0].Path, Title: songs[0].Title, Artist: songs[0].Artist}, true
	}
	if path == "" || len(path) > maxControlPathBytes {
		writeError(w, http.StatusBadRequest, errCodeBadTrack, "A song is named by its path in the library.")
		return nil, false
	}
	return &manifest.FavoriteTrackRow{Path: path}, true
}

// albumToHeart is the entry of the album of that id. One to make a favorite is
// written with the catalog's album artist, title and year, and only where a
// phone reads the same album from them: the id is of the songs' tags, and the
// title shown is a cleaned one. One to take the heart from is the entry stored,
// nil where none is, since its songs may have left the library.
func (s *Server) albumToHeart(w http.ResponseWriter, r *http.Request, id string, favorite bool) (*manifest.FavoriteAlbumRow, bool) {
	if !playerIDPattern.MatchString(id) {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid album id")
		return nil, false
	}
	if !favorite {
		doc, err := s.deps.Manifest.ReadFavorites(r.Context())
		if err != nil {
			saveFailed(w, r, "the favorites cannot be read", err)
			return nil, false
		}
		for _, a := range doc.Albums {
			if favoriteAlbumID(a.AlbumArtist, a.Album, a.Year) == id {
				return &a, true
			}
		}
		return nil, true
	}
	cat, ok := s.playerCatalog(w, r)
	if !ok {
		return nil, false
	}
	a, found := cat.AlbumByID(id)
	if !found {
		writeError(w, http.StatusNotFound, errCodeNotInLibrary, "This bridge's library doesn't have that album any more.")
		return nil, false
	}
	if strings.TrimSpace(a.Title) == "" || favoriteAlbumID(a.AlbumArtist, a.Title, a.Year) != id {
		writeError(w, http.StatusConflict, errCodeAlbumUnnamed,
			"This album can't be a favorite: a phone wouldn't know it by its name here.")
		return nil, false
	}
	return &manifest.FavoriteAlbumRow{AlbumArtist: a.AlbumArtist, Album: a.Title, Year: a.Year}, true
}
