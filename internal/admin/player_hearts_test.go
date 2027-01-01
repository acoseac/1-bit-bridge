package admin

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// heartedRows is what each list of the player says of its songs, by the path:
// every song row of the answer to target, wherever it stands in it, and whether
// it is marked as a favorite.
func heartedRows(t *testing.T, srv *Server, target string) map[string]bool {
	t.Helper()
	w, body := playerGet(t, srv, target)
	if w.Code != http.StatusOK {
		t.Fatalf("GET %s = %d: %s", target, w.Code, w.Body)
	}
	rows := map[string]bool{}
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case []any:
			for _, e := range v {
				walk(e)
			}
		case map[string]any:
			if p, ok := v["path"].(string); ok && strings.HasSuffix(p, ".flac") {
				mark, there := v["favorite"]
				if there && mark != true {
					t.Errorf("GET %s: %s carries favorite = %v, want the key left out where it is none", target, p, mark)
				}
				rows[p] = there
			}
			for _, e := range v {
				walk(e)
			}
		}
	}
	walk(body)
	return rows
}

// heartLists seeds a library whose songs stand on every list of the player, and
// answers those lists.
func heartLists(t *testing.T) (*Server, []string) {
	t.Helper()
	srv, fake, _ := newControlTestServer(t)
	ctx, st := t.Context(), srv.deps.Manifest
	seedProvenancePlaylist(t, srv)
	aMinor := 9
	for _, p := range []string{"A/Alpha/01.flac", "A/Alpha/02.flac"} {
		if err := st.UpsertAnalysis(ctx, manifest.AnalysisRow{SourcePath: p, KeyRoot: &aMinor, KeyMode: "minor"}); err != nil {
			t.Fatal(err)
		}
	}
	saved(t, srv, addTracksRoute, map[string]any{"tracks": []string{"A/Alpha/02.flac"}})
	if err := st.ReplaceSmartPlaylists(ctx, []manifest.StoredSmartPlaylist{{
		Slug: "heavy-rotation", Title: "Heavy Rotation", Kind: "heavyRotation",
		ItemsJSON: []byte(`[{"path":"A/Alpha/01.flac"},{"path":"A/Alpha/02.flac"}]`),
	}}); err != nil {
		t.Fatal(err)
	}
	fake.queue = []PlayerQueueEntry{{ID: 11, Path: "A/Alpha/01.flac"}, {ID: 12, Path: "A/Alpha/02.flac"}}
	album, ok := catalogFor(t, srv).AlbumIDForPath("A/Alpha/01.flac")
	if !ok {
		t.Fatal("the catalog files the song under no album")
	}
	return srv, []string{
		"/api/player/albums/" + album,
		"/api/player/playlists/" + provPlaylistID,
		"/api/player/mixes/heavy-rotation",
		"/api/player/search?q=Alpha",
		"/api/library/browse?path=A%2FAlpha",
		"/api/library/browse?camelot=8A",
		"/api/output/player/queue",
	}
}

// TestAHeartShowsOnEveryListOfThePlayer: a song that is a favorite says so
// wherever it stands, in the answer right after the change, and the song beside
// it says nothing. The stored entry is a phone's, in a spelling of its own.
func TestAHeartShowsOnEveryListOfThePlayer(t *testing.T) {
	srv, lists := heartLists(t)
	const hearted, plain = "A/Alpha/01.flac", "A/Alpha/02.flac"
	want := func(when string, on bool) {
		t.Helper()
		for _, target := range lists {
			rows := heartedRows(t, srv, target)
			mark, there := rows[hearted]
			other, beside := rows[plain]
			if !there || !beside {
				t.Fatalf("GET %s lists %v, want both songs of the album", target, rows)
			}
			if mark != on || other {
				t.Errorf("%s, GET %s: %s marked %v, want %v; %s marked %v", when, target, hearted, mark, on, plain, other)
			}
		}
	}
	want("before", false)
	seedFavorites(t, srv.deps.Manifest, []manifest.FavoriteTrackRow{{Path: "/a/ALPHA/01.FLAC", FavoritedAt: 1}}, nil)
	want("with a phone's heart", true)
	// The Favorites page looks an entry up by its path as it is written, so it
	// has no row for this one: it counts it.
	if _, page := playerGet(t, srv, "/api/player/favorites"); page["unresolvedTracks"] != 1.0 || len(page["tracks"].([]any)) != 0 {
		t.Errorf("the Favorites page counts %v songs it can't show, beside %v: want the one", page["unresolvedTracks"], page["tracks"])
	}
	saved(t, srv, favoriteRoute, map[string]any{"track": hearted, "favorite": false})
	want("with the heart taken away", false)
	saved(t, srv, favoriteRoute, map[string]any{"track": hearted, "favorite": true})
	want("with the console's own", true)
	if rows := heartedRows(t, srv, "/api/player/favorites"); len(rows) != 1 || !rows[hearted] {
		t.Errorf("the Favorites page lists %v, want the one song, marked", rows)
	}
}

// TestAHeartBesideItsRemovalIsNone: a phone reads a song or an album that is
// live and marked as removed at once as removed, whatever the two spellings. So
// does every page here, the Favorites page among them, until it is made a
// favorite again.
func TestAHeartBesideItsRemovalIsNone(t *testing.T) {
	srv, _, _ := newTestServer(t)
	seedFavoritesLibrary(t, srv.deps.Manifest)
	const song = "Krall/Wallflower/01.flac"
	upper := strings.ToUpper(song)
	// Two saves, as devices make them: the favorites under one spelling, then
	// those removed and the same ones added under another.
	for base, save := range []manifest.FavoritesSave{{
		Tracks: []manifest.FavoriteTrackRow{{Path: upper, FavoritedAt: 1}},
		Albums: []manifest.FavoriteAlbumRow{{AlbumArtist: "DIANA KRALL", Album: "wallflower", Year: 2015, FavoritedAt: 1}},
	}, {
		Tracks:          []manifest.FavoriteTrackRow{{Path: song, FavoritedAt: 1}, {Path: "Krall/Wallflower/02.flac", FavoritedAt: 2}},
		Tombstones:      []manifest.FavoriteTombstone{{Path: upper}},
		Albums:          []manifest.FavoriteAlbumRow{{AlbumArtist: "Diana Krall", Album: "Wallflower", Year: 2015, FavoritedAt: 1}},
		AlbumTombstones: []manifest.FavoriteAlbumTombstone{{AlbumArtist: "DIANA KRALL", Album: "wallflower", Year: 2015}},
	}} {
		revision := int64(base)
		save.BaseRevision = &revision
		if _, err := srv.deps.Manifest.SaveFavorites(t.Context(), testDeviceToken, save); err != nil {
			t.Fatal(err)
		}
	}
	album := favoriteAlbumID("Diana Krall", "Wallflower", 2015)
	read := func() (songs map[string]bool, albums []any, unresolved any, onItsPage bool) {
		t.Helper()
		_, page := playerGet(t, srv, "/api/player/favorites")
		_, detail := playerGet(t, srv, "/api/player/albums/"+album)
		return heartedRows(t, srv, "/api/player/albums/"+album), page["albums"].([]any), page["unresolvedTracks"], detail["album"].(map[string]any)["favorite"] == true
	}
	songs, albums, unresolved, onItsPage := read()
	if songs[song] || !songs["Krall/Wallflower/02.flac"] || onItsPage {
		t.Errorf("the album's page marks %v, the album %v: want the song with no removal beside it alone", songs, onItsPage)
	}
	if len(albums) != 0 || unresolved != nil {
		t.Errorf("the Favorites page lists the album (%v), or counts what is no favorite (%v)", albums, unresolved)
	}
	if rows := heartedRows(t, srv, "/api/player/favorites"); len(rows) != 1 || !rows["Krall/Wallflower/02.flac"] {
		t.Errorf("the Favorites page lists %v, want the other song alone", rows)
	}

	saved(t, srv, favoriteRoute, map[string]any{"track": song, "favorite": true})
	saved(t, srv, favoriteRoute, map[string]any{"album": album, "favorite": true})
	songs, albums, _, onItsPage = read()
	if !songs[song] || len(albums) != 1 || !onItsPage {
		t.Errorf("made favorites again: the songs %v, the albums %v, the album's page %v", songs, albums, onItsPage)
	}
}

// TestTheMarksReadStandUntilTheFavoritesChange: the marks made for the first
// list after a change are the very ones every later list uses, and a change
// brings new ones.
func TestTheMarksReadStandUntilTheFavoritesChange(t *testing.T) {
	srv, lists := heartLists(t)
	askAll := func() *heartMarks {
		t.Helper()
		var first *heartMarks
		for _, target := range append(slices.Clone(lists), lists...) {
			heartedRows(t, srv, target)
			now := srv.heartsRead.Load()
			if first == nil {
				first = now
			}
			if now == nil || now != first {
				t.Fatalf("GET %s made the marks anew, with nothing changed", target)
			}
		}
		return first
	}
	none := askAll()
	saved(t, srv, favoriteRoute, map[string]any{"track": "A/Alpha/02.flac", "favorite": true})
	one := askAll()
	if one == none || !one.song("a/alpha/02.flac") {
		t.Errorf("after a change: the same marks %v, the song marked %v", one == none, one.song("A/Alpha/02.flac"))
	}
}

// TestFavoritesThatCannotBeReadMarkNothing: a list without its hearts is still
// a list. Each page answers as ever, the log says why there are none, and the
// hearts are back with the favorites.
func TestFavoritesThatCannotBeReadMarkNothing(t *testing.T) {
	srv, lists := heartLists(t)
	seedFavorites(t, srv.deps.Manifest, []manifest.FavoriteTrackRow{{Path: "A/Alpha/01.flac", FavoritedAt: 1}}, nil)
	rename := func(from, to string) {
		t.Helper()
		if _, err := libraryDB(t, srv).ExecContext(t.Context(), `ALTER TABLE `+from+` RENAME TO `+to); err != nil {
			t.Fatal(err)
		}
	}
	rename("favorite_tracks", "favorite_tracks_gone")
	logs := loggingtest.Record(t)
	for _, target := range lists {
		if rows := heartedRows(t, srv, target); len(rows) == 0 || rows["A/Alpha/01.flac"] {
			t.Errorf("GET %s: %v, want its songs, none of them marked", target, rows)
		}
	}
	if len(logs.Carrying("the favorites cannot be read")) == 0 {
		t.Error("no line says why no song is marked")
	}
	rename("favorite_tracks_gone", "favorite_tracks")
	for _, target := range lists {
		if rows := heartedRows(t, srv, target); !rows["A/Alpha/01.flac"] {
			t.Errorf("GET %s, once they can be read again: %v", target, rows)
		}
	}
}

// TestTheConsoleIsNamedWhereItWroteLast: its token is neither a device's nor a
// secret, so the pages say "this console" where they would show the start of a
// token that means nothing to anybody.
func TestTheConsoleIsNamedWhereItWroteLast(t *testing.T) {
	srv, _, _ := newTestServer(t)
	seedProvenancePlaylist(t, srv)
	saved(t, srv, addTracksRoute, map[string]any{"tracks": []string{"D/Delta/01.flac"}})
	saved(t, srv, favoriteRoute, map[string]any{"track": "D/Delta/01.flac", "favorite": true})

	_, list := playerGet(t, srv, "/api/player/playlists")
	_, detail := playerGet(t, srv, "/api/player/playlists/"+provPlaylistID)
	_, favorites := playerGet(t, srv, "/api/player/favorites")
	for where, writer := range map[string]map[string]any{
		"the playlists":      list["collections"].([]any)[0].(map[string]any),
		"the playlist":       detail["collection"].(map[string]any),
		"the Favorites page": favorites,
	} {
		if writer["deviceName"] != thisConsole {
			t.Errorf("%s: written last by %v, want %q", where, writer["deviceName"], thisConsole)
		}
		if token, there := writer["deviceTokenPrefix"]; there {
			t.Errorf("%s: carries %v, the start of a token no device has", where, token)
		}
		if writer["updatedAt"] == nil {
			t.Errorf("%s: says no time", where)
		}
	}
}
