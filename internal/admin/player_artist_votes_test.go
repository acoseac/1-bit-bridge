package admin

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/dsn"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// The web player's artist pages over an index from before B1825 (backlog
// B1911): MusicBrainz did not know a soprano on Karajan's album, the lookup went
// on to the album artist, and Karajan's id was stored on the soprano's tracks.

// The two artists' ids: Karajan's, which is on both artists' tracks, and the
// soprano's own.
const (
	karajanMBID = "b1911000-0000-4000-8000-00000000000a"
	sopranoMBID = "b1911000-0000-4000-8000-00000000000b"
)

// votesTrack is one track of these tests, with the artist id stored on it.
type votesTrack struct{ path, album, albumArtist, artist, artistMBID string }

// oldIndexTracks is the library of the report: the soprano's two tracks and one
// of Karajan's own, all three with Karajan's id.
func oldIndexTracks() []votesTrack {
	return []votesTrack{
		{"Karajan/Arias/01.flac", "Arias", "Karajan", "Obscure Soprano", karajanMBID},
		{"Karajan/Arias/02.flac", "Arias", "Karajan", "Obscure Soprano", karajanMBID},
		{"Karajan/Overtures/01.flac", "Overtures", "Karajan", "Karajan", karajanMBID},
	}
}

// seedArtistVotes stores the tracks as a scan and then a lookup do, and gives
// each of the two ids a portrait and a biography of its own. It returns the
// portraits' versions by id.
func seedArtistVotes(t *testing.T, srv *Server, tracks []votesTrack) map[string]string {
	t.Helper()
	ctx, store := t.Context(), srv.deps.Manifest
	scanned := make([]*manifest.Track, 0, len(tracks))
	for _, tr := range tracks {
		scanned = append(scanned, &manifest.Track{Path: tr.path, Title: filepath.Base(tr.path), Album: tr.album,
			AlbumArtist: tr.albumArtist, Artist: tr.artist, Codec: "FLAC", Size: 1000, ModTime: time.Unix(1, 0)})
	}
	if err := store.UpsertTrackBatch(ctx, scanned); err != nil {
		t.Fatal(err)
	}
	for _, tr := range tracks {
		row, err := store.GetTrack(ctx, tr.path)
		if err != nil || row == nil {
			t.Fatalf("GetTrack(%q) = %v, %v", tr.path, row, err)
		}
		row.ArtistMBID = tr.artistMBID
		if err := store.MarkEnriched(ctx, row); err != nil {
			t.Fatal(err)
		}
	}

	enableAtlas(t, srv)
	dir, versions := t.TempDir(), map[string]string{}
	portrait := func(mbid string) string { return filepath.Join(dir, "artist-"+mbid+".jpg") }
	for i, mbid := range []string{karajanMBID, sopranoMBID} {
		// Of different sizes, so that no two versions are the same.
		if err := os.WriteFile(portrait(mbid), []byte(strings.Repeat("x", i+1)), 0o644); err != nil {
			t.Fatal(err)
		}
		fi, err := os.Stat(portrait(mbid))
		if err != nil {
			t.Fatal(err)
		}
		versions[mbid] = manifest.ArtworkFileVersion(fi.ModTime(), fi.Size())
		if err := store.UpsertArtistAtlasMeta(ctx, manifest.ArtistAtlasMeta{
			ArtistMBID: mbid, Found: true, Bio: "The biography of " + mbid, Source: "wiki", SourceURL: "https://example.org/" + mbid,
		}); err != nil {
			t.Fatal(err)
		}
	}
	srv.deps.ArtistImagePath = portrait
	srv.deps.ArtistImages = func() (map[string]string, error) { return versions, nil }
	return versions
}

// artistTile is what one artist route says of an artist beside the name.
type artistTile struct {
	Tracks, Albums int
	MBID           string
	HasPortrait    bool
	Portrait       string // the portrait's version
}

// shownArtist is an artist as the web player shows them: the tile of the list,
// and the artist's own page with its albums and its About tab.
type shownArtist struct {
	List, Page artistTile
	AlbumList  []string
	Biography  string
}

// shownAs is an artist whose list tile and page agree, showing the portrait and
// the biography of mbid, or neither where mbid is "".
func shownAs(portraits map[string]string, mbid string, tracks int, albums ...string) shownArtist {
	tile := artistTile{Tracks: tracks, Albums: len(albums), MBID: mbid, HasPortrait: mbid != "", Portrait: portraits[mbid]}
	want := shownArtist{List: tile, Page: tile, AlbumList: albums}
	if mbid != "" {
		want.Biography = "The biography of " + mbid
	}
	return want
}

// getPlayerJSON decodes the 200 answer of a player route.
func getPlayerJSON(t *testing.T, srv *Server, target string, answer any) {
	t.Helper()
	w, _ := playerGet(t, srv, target)
	if w.Code != http.StatusOK {
		t.Fatalf("GET %s: status %d, body %s", target, w.Code, w.Body)
	}
	if err := json.Unmarshal(w.Body.Bytes(), answer); err != nil {
		t.Fatalf("GET %s: %v", target, err)
	}
}

// shownArtists reads the artist list, and then each artist's own page.
func shownArtists(t *testing.T, srv *Server) map[string]shownArtist {
	t.Helper()
	var list playerArtistsResponse
	getPlayerJSON(t, srv, "/api/player/artists", &list)
	shown := make(map[string]shownArtist, len(list.Artists))
	for _, a := range list.Artists {
		var page playerArtistDetailResponse
		getPlayerJSON(t, srv, "/api/player/artists/"+a.ID, &page)
		s := shownArtist{
			List: artistTile{a.TrackCount, a.AlbumCount, a.ArtistMBID, a.HasImage, a.ImageVersion},
			Page: artistTile{page.Artist.TrackCount, page.Artist.AlbumCount, page.Artist.ArtistMBID,
				page.HasImage, page.Artist.ImageVersion},
		}
		for _, album := range page.Albums {
			s.AlbumList = append(s.AlbumList, album.Title)
		}
		if page.About != nil {
			s.Biography = page.About.Bio
		}
		shown[a.Name] = s
	}
	return shown
}

// wantShownArtists compares every artist the web player shows with want.
func wantShownArtists(t *testing.T, srv *Server, want map[string]shownArtist) {
	t.Helper()
	got := shownArtists(t, srv)
	for name, artist := range want {
		if !reflect.DeepEqual(got[name], artist) {
			t.Errorf("%s is shown as\n %+v, want\n %+v", name, got[name], artist)
		}
	}
	if len(got) != len(want) {
		t.Errorf("%d artists are listed, want %d: %+v", len(got), len(want), got)
	}
}

// TestAPerformerDoesNotShowTheAlbumArtistsPicture: Karajan's own track carries
// the same id as the soprano's tracks, so it is Karajan's. The soprano keeps the
// row, the counts and the album, with no portrait and no biography, and Karajan
// keeps both.
func TestAPerformerDoesNotShowTheAlbumArtistsPicture(t *testing.T) {
	srv, _, _ := newTestServer(t)
	portraits := seedArtistVotes(t, srv, oldIndexTracks())
	wantShownArtists(t, srv, map[string]shownArtist{
		"Karajan":         shownAs(portraits, karajanMBID, 3, "Arias", "Overtures"),
		"Obscure Soprano": shownAs(portraits, "", 2, "Arias"),
	})
}

// storedVotes is what the store holds of the tracks: the artist id and the time
// of the lookup by path, and the watermark a delta client asks from.
type storedVotes struct {
	ArtistMBID map[string]string
	EnrichedAt map[string]int64
	Watermark  int64
}

// readStoredVotes reads enriched_at with a query of its own, since GetTrack does
// not read it.
func readStoredVotes(t *testing.T, srv *Server, dataDir string, tracks []votesTrack) storedVotes {
	t.Helper()
	db, err := sql.Open("sqlite", dsn.File(manifest.DefaultDBPath(dataDir), "mode=ro&_pragma=busy_timeout(5000)"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	stored := storedVotes{ArtistMBID: map[string]string{}, EnrichedAt: map[string]int64{}}
	for _, tr := range tracks {
		row, err := srv.deps.Manifest.GetTrack(t.Context(), tr.path)
		if err != nil || row == nil {
			t.Fatalf("GetTrack(%q) = %v, %v", tr.path, row, err)
		}
		stored.ArtistMBID[tr.path] = row.ArtistMBID
		var at int64
		if err := db.QueryRow(`SELECT enriched_at FROM tracks WHERE path = ?`, tr.path).Scan(&at); err != nil {
			t.Fatal(err)
		}
		stored.EnrichedAt[tr.path] = at
	}
	watermark, ok, err := srv.deps.Manifest.LibraryWatermark(t.Context())
	if err != nil || !ok {
		t.Fatalf("LibraryWatermark = %d, %v, %v", watermark, ok, err)
	}
	stored.Watermark = watermark
	return stored
}

// TestShowingAnArtistChangesNothingStored: the id the soprano no longer shows is
// left out as the pages are built. The tracks keep it, no lookup becomes due, and
// a phone's next delta has nothing new.
func TestShowingAnArtistChangesNothingStored(t *testing.T) {
	srv, cfg, _ := newTestServer(t)
	tracks := oldIndexTracks()
	seedArtistVotes(t, srv, tracks)
	before := readStoredVotes(t, srv, cfg.DataDir, tracks)
	for _, tr := range tracks {
		if before.ArtistMBID[tr.path] != karajanMBID || before.EnrichedAt[tr.path] == 0 {
			t.Fatalf("%s is stored with id %q, looked up at %d: not the finished row of the case",
				tr.path, before.ArtistMBID[tr.path], before.EnrichedAt[tr.path])
		}
	}
	if soprano := shownArtists(t, srv)["Obscure Soprano"]; soprano.List.Tracks != 2 {
		t.Fatalf("the soprano is shown as %+v, want both tracks: the pages were not read", soprano)
	}
	if after := readStoredVotes(t, srv, cfg.DataDir, tracks); !reflect.DeepEqual(after, before) {
		t.Errorf("stored after the requests\n %+v, before them\n %+v", after, before)
	}
}

// TestAPerformerShowsTheirOwnPictureOverTheAlbumArtists: one track of an album
// of the soprano's own has the soprano's id. It is outnumbered by the two on
// Karajan's album and is the one that is the soprano's, also where the tag of
// those two names Karajan after the soprano.
func TestAPerformerShowsTheirOwnPictureOverTheAlbumArtists(t *testing.T) {
	for _, artist := range []string{"Obscure Soprano", "Obscure Soprano; Karajan"} {
		t.Run(artist, func(t *testing.T) {
			tracks := oldIndexTracks()
			tracks[0].artist, tracks[1].artist = artist, artist
			tracks = append(tracks,
				votesTrack{"Obscure Soprano/Recital/01.flac", "Recital", "Obscure Soprano", "Obscure Soprano", sopranoMBID})
			srv, _, _ := newTestServer(t)
			portraits := seedArtistVotes(t, srv, tracks)
			wantShownArtists(t, srv, map[string]shownArtist{
				"Karajan":         shownAs(portraits, karajanMBID, 3, "Arias", "Overtures"),
				"Obscure Soprano": shownAs(portraits, sopranoMBID, 3, "Arias", "Recital"),
			})
		})
	}
}
