package admin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/formatgate"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// The routes that change something for the songs' menu (backlog B2040).
const (
	newPlaylistRoute = "/api/player/playlists"
	addTracksRoute   = "/api/player/playlists/" + provPlaylistID + "/tracks"
	favoriteRoute    = "/api/player/favorites"
	namesRoute       = "/api/player/playlist-names"
)

// tracksOf is addTracksRoute for the playlist id.
func tracksOf(id string) string { return "/api/player/playlists/" + id + "/tracks" }

// menuSave sends one save as the page does, and answers its status and body.
func menuSave(t *testing.T, srv *Server, route string, body any) (int, map[string]any) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	code, answer := playerRequest(t, srv.Handler(), http.MethodPost, route, string(raw), nil)
	var got map[string]any
	if err := json.Unmarshal([]byte(answer), &got); err != nil {
		t.Fatalf("POST %s = %d with a body that is no JSON object: %q", route, code, answer)
	}
	return code, got
}

// saved is menuSave for a save that must go through.
func saved(t *testing.T, srv *Server, route string, body any) map[string]any {
	t.Helper()
	code, got := menuSave(t, srv, route, body)
	if code != http.StatusOK {
		t.Fatalf("POST %s %v = %d: %v", route, body, code, got)
	}
	return got
}

// numbers requires an answer's added, already and leftOut.
func numbers(t *testing.T, got map[string]any, added, already, leftOut float64) {
	t.Helper()
	if got["added"] != added || got["already"] != already || got["leftOut"] != leftOut {
		t.Errorf("added %v, there already %v, left out %v: want %v, %v and %v",
			got["added"], got["already"], got["leftOut"], added, already, leftOut)
	}
}

// storedItems is what the playlist id holds.
func storedItems(t *testing.T, srv *Server, id string) (*manifest.PlaylistRow, []manifest.PlaylistItemRow) {
	t.Helper()
	row, items, err := srv.deps.Manifest.GetPlaylist(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if row == nil {
		t.Fatalf("no playlist %s is stored", id)
	}
	return row, items
}

func livePlaylists(t *testing.T, srv *Server) int {
	t.Helper()
	rows, err := srv.deps.Manifest.ListAllPlaylistsForAdmin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return len(rows)
}

// TestANewPlaylistHoldsTheLibrarysOwnSongs: the page names songs by their paths
// alone, and what is stored is the library's title and artist, under an id a
// phone takes.
func TestANewPlaylistHoldsTheLibrarysOwnSongs(t *testing.T) {
	srv, _, _ := newTestServer(t)
	seedCollectionLibrary(t, srv.deps.Manifest)

	got := saved(t, srv, newPlaylistRoute, map[string]any{
		"name":   "  Late Night ",
		"tracks": []string{"C/Charlie/01.flac", "Gone/01.flac", "A/Alpha/02.flac", "C/Charlie/01.flac"},
	})
	numbers(t, got, 2, 0, 1)
	id, _ := got["id"].(string)
	if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(id) {
		t.Errorf("id = %q, want a UUID in lower case: a phone passes over any other", id)
	}
	if got["name"] != "Late Night" {
		t.Errorf("name = %v, want it without the spaces around it", got["name"])
	}
	row, items := storedItems(t, srv, id)
	if row.Name != "Late Night" || row.DeviceToken != manifest.ConsoleDeviceToken {
		t.Errorf("stored %q by %q", row.Name, row.DeviceToken)
	}
	want := []manifest.PlaylistItemRow{
		{Position: 0, Path: "C/Charlie/01.flac", Title: "C1", Artist: "Charlie Artist"},
		{Position: 1, Path: "A/Alpha/02.flac", Title: "A2", Artist: "Alpha Artist"},
	}
	if !slices.Equal(items, want) {
		t.Errorf("stored %+v\nwant %+v", items, want)
	}

	// A title of the page's own is no key this route takes.
	code, refused := menuSave(t, srv, newPlaylistRoute, map[string]any{
		"name": "Other", "tracks": []string{"C/Charlie/01.flac"}, "titles": []string{"Mine"},
	})
	if code != http.StatusBadRequest || refused["error"] != errCodeBadJSON {
		t.Errorf("a body with a key of its own = %d %v", code, refused)
	}
}

// TestAnAddKeepsWhatThePageCannotShow: a playlist a phone backed up holds a
// song of another bridge and one this library has no file for. An add leaves
// both, and says what it did in numbers.
func TestAnAddKeepsWhatThePageCannotShow(t *testing.T) {
	srv, _, _ := newTestServer(t)
	seedProvenancePlaylist(t, srv)
	_, before := storedItems(t, srv, provPlaylistID)

	got := saved(t, srv, addTracksRoute, map[string]any{
		"tracks": []string{"B/Bravo/01.flac", "A/Alpha/01.flac", "Gone/Missing/03.flac", "D/Delta/01.flac"},
	})
	// Gone/Missing/03.flac is in the playlist and not in the library: it is
	// left out like any song the library doesn't have.
	numbers(t, got, 2, 1, 1)
	if got["id"] != provPlaylistID || got["name"] != "Road Trip" {
		t.Errorf("the answer names %v %q", got["id"], got["name"])
	}
	_, after := storedItems(t, srv, provPlaylistID)
	want := append(slices.Clone(before),
		manifest.PlaylistItemRow{Position: 3, Path: "B/Bravo/01.flac", Title: "B1", Artist: "Bravo Artist"},
		manifest.PlaylistItemRow{Position: 4, Path: "D/Delta/01.flac", Title: "D1", Artist: "Delta Artist"})
	if !slices.Equal(after, want) {
		t.Errorf("stored %+v\nwant %+v", after, want)
	}

	again := saved(t, srv, addTracksRoute, map[string]any{"tracks": []string{"D/Delta/01.flac"}})
	numbers(t, again, 0, 1, 0)
}

// TestEachPlaylistSaveRefusalHasItsWord: what a save refuses, with its status
// and its code, and that nothing is written then.
func TestEachPlaylistSaveRefusalHasItsWord(t *testing.T) {
	srv, _, _ := newTestServer(t)
	seedProvenancePlaylist(t, srv)
	ctx, st := t.Context(), srv.deps.Manifest
	const deletedID = "33333333-3333-4333-8333-333333333333"
	deleted := manifest.PlaylistRow{ID: deletedID, Name: "Gone Fishing", LastModifiedAt: time.Now().UnixNano()}
	if err := st.UpsertPlaylist(ctx, testDeviceToken, deleted, []manifest.PlaylistItemRow{{Path: "x/0"}}); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.TombstonePlaylist(ctx, deletedID, testDeviceToken); err != nil || !ok {
		t.Fatalf("TombstonePlaylist = %v, %v", ok, err)
	}
	roadTrip, before := storedItems(t, srv, provPlaylistID)
	live := livePlaylists(t, srv)

	one := []string{"D/Delta/01.flac"}
	many := make([]string, maxSavedTracks+1)
	for i := range many {
		many[i] = fmt.Sprintf("x/%d.flac", i)
	}
	for _, c := range []struct {
		name, route string
		body        map[string]any
		status      int
		code        string
	}{
		{"no songs", newPlaylistRoute, map[string]any{"name": "New"}, http.StatusBadRequest, "bad_request"},
		{"an empty list of them", addTracksRoute, map[string]any{"tracks": []string{}}, http.StatusBadRequest, "bad_request"},
		{"more songs than one request takes", addTracksRoute, map[string]any{"tracks": many}, http.StatusBadRequest, errCodeTooManyTracks},
		{"a song without a path", addTracksRoute, map[string]any{"tracks": []string{""}}, http.StatusBadRequest, errCodeBadTrack},
		{"a path longer than any", addTracksRoute, map[string]any{"tracks": []string{strings.Repeat("a", maxControlPathBytes+1)}}, http.StatusBadRequest, errCodeBadTrack},
		{"no song of this library", newPlaylistRoute, map[string]any{"name": "New", "tracks": []string{"Gone/01.flac"}}, http.StatusNotFound, errCodeNotInLibrary},
		{"no name", newPlaylistRoute, map[string]any{"tracks": one}, http.StatusBadRequest, errCodeBadName},
		{"a name of spaces", newPlaylistRoute, map[string]any{"name": " \t ", "tracks": one}, http.StatusBadRequest, errCodeBadName},
		{"a name past the bound", newPlaylistRoute, map[string]any{"name": strings.Repeat("n", manifest.MaxPlaylistNameLen+1), "tracks": one}, http.StatusBadRequest, errCodeBadName},
		{"a name another has, in other capitals", newPlaylistRoute, map[string]any{"name": " ROAD trip", "tracks": one}, http.StatusConflict, errCodeNameTaken},
		{"a playlist that never was", tracksOf("55555555-5555-4555-8555-555555555555"), map[string]any{"tracks": one}, http.StatusNotFound, "not_found"},
		{"a deleted one", tracksOf(deletedID), map[string]any{"tracks": one}, http.StatusNotFound, "not_found"},
		{"an id longer than any", tracksOf(strings.Repeat("a", maxPlayerCollectionID+1)), map[string]any{"tracks": one}, http.StatusBadRequest, "bad_request"},
	} {
		t.Run(c.name, func(t *testing.T) {
			status, got := menuSave(t, srv, c.route, c.body)
			if status != c.status || got["error"] != c.code {
				t.Fatalf("= %d %v, want %d %s", status, got, c.status, c.code)
			}
			if words, _ := got["message"].(string); words == "" {
				t.Error("the refusal says nothing the page can show")
			}
			if c.code == errCodeNameTaken && (got["id"] != provPlaylistID || got["name"] != "Road Trip") {
				t.Errorf("the refusal names %v %q, want the playlist that has the name", got["id"], got["name"])
			}
		})
	}
	row, after := storedItems(t, srv, provPlaylistID)
	if *row != *roadTrip || !slices.Equal(after, before) {
		t.Errorf("a refusal changed the playlist: %+v %+v", row, after)
	}
	if n := livePlaylists(t, srv); n != live {
		t.Errorf("%d live playlists after the refusals, %d before", n, live)
	}
}

// fullSizeOnly leaves a fixture of 50,000 rows to the builds without the race
// detector, which finds nothing in a test on one goroutine and makes the rows
// cost many times as much.
func fullSizeOnly(t *testing.T) {
	t.Helper()
	if raceBuild {
		t.Skip("50,000 rows are for a build without the race detector")
	}
}

// TestAFullPlaylistTakesNoOtherSong is the refusal the table above leaves out,
// since it takes as many entries as a phone can send.
func TestAFullPlaylistTakesNoOtherSong(t *testing.T) {
	fullSizeOnly(t)
	srv, _, _ := newTestServer(t)
	seedCollectionLibrary(t, srv.deps.Manifest)
	const fullID = "44444444-4444-4444-8444-444444444444"
	items := make([]manifest.PlaylistItemRow, manifest.MaxPlaylistItems)
	for i := range items {
		items[i] = manifest.PlaylistItemRow{Position: i, Path: fmt.Sprintf("x/%d", i)}
	}
	row := manifest.PlaylistRow{ID: fullID, Name: "Everything", LastModifiedAt: time.Now().UnixNano()}
	if err := srv.deps.Manifest.UpsertPlaylist(t.Context(), testDeviceToken, row, items); err != nil {
		t.Fatal(err)
	}
	status, got := menuSave(t, srv, tracksOf(fullID), map[string]any{"tracks": []string{"D/Delta/01.flac"}})
	if status != http.StatusConflict || got["error"] != errCodePlaylistFull {
		t.Fatalf("= %d %v, want 409 %s", status, got, errCodePlaylistFull)
	}
	if words, _ := got["message"].(string); words == "" {
		t.Error("the refusal says nothing the page can show")
	}
	if _, after := storedItems(t, srv, fullID); !slices.Equal(after, items) {
		t.Errorf("the refusal left %d entries, want the %d there were, as they were", len(after), len(items))
	}
}

// A song whose file name holds a backslash, which Linux and macOS allow, and one
// in such a folder.
const (
	backslashSong   = `Odd/Side A\B.flac`
	backslashFolder = `Odd\Ends/01.flac`
)

// TestASongAPhoneWouldRenameIsNotSaved: a phone's PUT writes each backslash of a
// path as a slash, so an entry for such a song would name another song, or none,
// after the next of them. Beside others it is left out and counted apart from
// what the library doesn't have. Where nothing is left to save, the refusal says
// why.
func TestASongAPhoneWouldRenameIsNotSaved(t *testing.T) {
	srv, _, _ := newTestServer(t)
	seedProvenancePlaylist(t, srv)
	seedTracks(t, srv.deps.Manifest,
		fixtureTrack(backslashSong, "Side A", "Odd", 44100, 16), fixtureTrack(backslashFolder, "One", "Ends", 44100, 16))
	const fine, gone = "D/Delta/01.flac", "Gone/01.flac"

	made := saved(t, srv, newPlaylistRoute, map[string]any{"name": "Mixed", "tracks": []string{backslashSong, fine, gone, backslashFolder}})
	numbers(t, made, 1, 0, 3)
	if made["backslash"] != 2.0 {
		t.Errorf("%v of the 3 left out are said to be so for a backslash, want 2", made["backslash"])
	}
	if _, items := storedItems(t, srv, made["id"].(string)); len(items) != 1 || items[0].Path != fine {
		t.Errorf("the new playlist holds %+v, want %s alone", items, fine)
	}
	added := saved(t, srv, addTracksRoute, map[string]any{"tracks": []string{fine, backslashSong}})
	numbers(t, added, 1, 0, 1)
	if added["backslash"] != 1.0 {
		t.Errorf("%v left out for a backslash, want 1", added["backslash"])
	}

	const (
		one     = "This song's file name has a backslash in it, which phones can't save. Rename the file first."
		several = "None of these songs can be saved: phones can't save a file name with a backslash in it. Rename the files first."
	)
	_, before := storedItems(t, srv, provPlaylistID)
	live := livePlaylists(t, srv)
	for _, c := range []struct {
		name, route string
		body        map[string]any
		words       string
	}{
		{"a new playlist of it alone", newPlaylistRoute, map[string]any{"name": "Odd", "tracks": []string{backslashSong}}, one},
		{"it alone into a playlist", addTracksRoute, map[string]any{"tracks": []string{backslashSong}}, one},
		{"it alone, named twice", addTracksRoute, map[string]any{"tracks": []string{backslashSong, backslashSong}}, one},
		{"a song in such a folder", addTracksRoute, map[string]any{"tracks": []string{backslashFolder}}, one},
		{"its heart", favoriteRoute, map[string]any{"track": backslashSong, "favorite": true}, one},
		{"two such songs", addTracksRoute, map[string]any{"tracks": []string{backslashSong, backslashFolder}}, several},
		{"one beside a song that is gone", addTracksRoute, map[string]any{"tracks": []string{gone, backslashSong}}, several},
	} {
		t.Run(c.name, func(t *testing.T) {
			status, got := menuSave(t, srv, c.route, c.body)
			if status != http.StatusBadRequest || got["error"] != "backslash_in_name" || got["message"] != c.words {
				t.Errorf("= %d %v\nwant 400 backslash_in_name, %q", status, got, c.words)
			}
		})
	}
	if _, after := storedItems(t, srv, provPlaylistID); !slices.Equal(after, before) {
		t.Errorf("a refusal changed the playlist: %+v", after)
	}
	if n := livePlaylists(t, srv); n != live {
		t.Errorf("%d live playlists after the refusals, %d before", n, live)
	}
	if doc, err := srv.deps.Manifest.ReadFavorites(t.Context()); err != nil || doc.Stored {
		t.Errorf("the refused heart left a document: %+v, %v", doc, err)
	}
	// Such a path that the library doesn't have is a song that is gone.
	if status, got := menuSave(t, srv, addTracksRoute, map[string]any{"tracks": []string{`Gone\01.flac`}}); status != http.StatusNotFound || got["error"] != errCodeNotInLibrary {
		t.Errorf("a path the library doesn't have = %d %v", status, got)
	}
}

// TestAHeartOnASongAPhoneWouldRenameComesOff: no released build could give it
// one, and what is stored is not rewritten. A press takes it off as any other.
func TestAHeartOnASongAPhoneWouldRenameComesOff(t *testing.T) {
	srv, _, _ := newTestServer(t)
	seedTracks(t, srv.deps.Manifest, fixtureTrack(backslashSong, "Side A", "Odd", 44100, 16))
	seedFavorites(t, srv.deps.Manifest, []manifest.FavoriteTrackRow{{Path: backslashSong, FavoritedAt: 1}}, nil)
	if got := saved(t, srv, favoriteRoute, map[string]any{"track": backslashSong, "favorite": false}); got["changed"] != true || got["favorite"] != false {
		t.Errorf("taking the heart off answered %v", got)
	}
	doc, err := srv.deps.Manifest.ReadFavorites(t.Context())
	if err != nil || len(doc.Tracks) != 0 || len(doc.Tombstones) != 1 || doc.Tombstones[0].Path != backslashSong {
		t.Errorf("stored %+v, %v: want no heart, and the mark of its removal", doc, err)
	}
}

// TestFiveThousandSongsGoInAtOnce is the edge the table of refusals has the
// other side of.
func TestFiveThousandSongsGoInAtOnce(t *testing.T) {
	srv, _, _ := newTestServer(t)
	paths := make([]string, maxSavedTracks)
	rows := make([]*manifest.Track, maxSavedTracks)
	for i := range paths {
		paths[i] = fmt.Sprintf("Big/%04d.flac", i)
		rows[i] = fixtureTrack(paths[i], fmt.Sprintf("Song %d", i), "Big", 44100, 16)
	}
	if err := srv.deps.Manifest.UpsertTrackBatch(t.Context(), rows); err != nil {
		t.Fatal(err)
	}
	got := saved(t, srv, newPlaylistRoute, map[string]any{"name": "Big", "tracks": paths})
	numbers(t, got, maxSavedTracks, 0, 0)
	_, items := storedItems(t, srv, got["id"].(string))
	for i, it := range items {
		if it.Path != paths[i] || it.Position != i {
			t.Fatalf("entry %d is %q at position %d, want the order given", i, it.Path, it.Position)
		}
	}
}

// TestARoutedSongGoesWhereAPhoneFindsIt: GET /v1/manifest serves a song that
// plays from a media server or another bridge under its path here, beside the
// library's own, so it goes into a playlist and gets a heart as any song does.
// A path the manifest leaves out, a duplicate's, is not in the library.
func TestARoutedSongGoesWhereAPhoneFindsIt(t *testing.T) {
	srv, _, _ := newTestServer(t)
	seedHybridLibrary(t, srv.deps.Manifest)
	ctx := t.Context()
	const routed, second = "2go/Remote/01.flac", "Local/Home/02.flac"
	if _, err := libraryDB(t, srv).ExecContext(ctx, `UPDATE tracks SET dupe_suppressed = 1 WHERE path = ?`, second); err != nil {
		t.Fatal(err)
	}
	served, err := srv.deps.Manifest.ListServedTracks(ctx, nil, formatgate.Set{})
	if err != nil {
		t.Fatal(err)
	}
	inManifest := func(p string) bool {
		return slices.ContainsFunc(served, func(tr manifest.Track) bool { return tr.Path == p })
	}
	if !inManifest(routed) || inManifest(second) {
		t.Fatalf("premise: a phone is given the routed song (%v) and not the duplicate (%v)", inManifest(routed), inManifest(second))
	}

	got := saved(t, srv, newPlaylistRoute, map[string]any{"name": "Both", "tracks": []string{routed, second, "Local/Home/01.flac"}})
	numbers(t, got, 2, 0, 1)
	_, items := storedItems(t, srv, got["id"].(string))
	if len(items) != 2 || items[0].Path != routed || items[0].OriginFingerprint != "" || items[0].OriginPath != "" {
		t.Errorf("stored %+v, want the routed song under its path here, as a phone writes it", items)
	}

	if got := saved(t, srv, favoriteRoute, map[string]any{"track": routed, "favorite": true}); got["changed"] != true {
		t.Errorf("a heart for the routed song: %v", got)
	}
	album, _ := catalogFor(t, srv).AlbumIDForPath(routed)
	if got := saved(t, srv, favoriteRoute, map[string]any{"album": album, "favorite": true}); got["changed"] != true {
		t.Errorf("a heart for its album: %v", got)
	}
	if code, got := menuSave(t, srv, favoriteRoute, map[string]any{"track": second, "favorite": true}); code != http.StatusNotFound || got["error"] != errCodeNotInLibrary {
		t.Errorf("a heart for the duplicate = %d %v", code, got)
	}
}

// TestThePlaylistNamesAreTheLiveOnesInOrder: the menu's list, each with its id
// and its number of songs, a deleted one left out, by name as the page sorts
// names. A name is text: markup in one is stored, listed and answered as it is.
func TestThePlaylistNamesAreTheLiveOnesInOrder(t *testing.T) {
	srv, _, _ := newTestServer(t)
	w, body := playerGet(t, srv, namesRoute)
	if list, ok := body["playlists"].([]any); w.Code != http.StatusOK || !ok || len(list) != 0 {
		t.Fatalf("a bridge without a playlist = %d %s, want an empty list", w.Code, w.Body)
	}

	seedProvenancePlaylist(t, srv)
	const markup = `<img src=x onerror="alert(1)"> & 'co'`
	for _, name := range []string{"the quiet ones", markup, "Älskling", "Gone"} {
		saved(t, srv, newPlaylistRoute, map[string]any{"name": name, "tracks": []string{"D/Delta/01.flac"}})
	}
	_, all := playerGet(t, srv, namesRoute)
	for _, p := range all["playlists"].([]any) {
		if p := p.(map[string]any); p["name"] == "Gone" {
			if ok, err := srv.deps.Manifest.TombstonePlaylist(t.Context(), p["id"].(string), testDeviceToken); err != nil || !ok {
				t.Fatalf("TombstonePlaylist = %v, %v", ok, err)
			}
		}
	}

	w, body = playerGet(t, srv, namesRoute)
	if w.Code != http.StatusOK {
		t.Fatalf("= %d: %s", w.Code, w.Body)
	}
	var names []string
	for _, p := range body["playlists"].([]any) {
		p := p.(map[string]any)
		names = append(names, p["name"].(string))
		want := 1.0
		if p["id"] == provPlaylistID {
			want = 3 // the two entries no page can play among them
		}
		if p["count"] != want {
			t.Errorf("%q counts %v songs, want %v", p["name"], p["count"], want)
		}
	}
	if want := []string{"Älskling", markup, "the quiet ones", "Road Trip"}; !slices.Equal(names, want) {
		t.Errorf("the names are %q\nwant %q", names, want)
	}
	code, taken := menuSave(t, srv, newPlaylistRoute, map[string]any{"name": strings.ToUpper(markup), "tracks": []string{"D/Delta/01.flac"}})
	if code != http.StatusConflict || taken["name"] != markup {
		t.Errorf("the same name in capitals = %d %v, want it taken, named as it is stored", code, taken)
	}
}

// TestASongsHeartIsSetToWhatWasAsked: the page sends which of the two it wants,
// so a second press of an old page changes nothing. The heart comes off a song
// whose file is gone as well.
func TestASongsHeartIsSetToWhatWasAsked(t *testing.T) {
	srv, _, _ := newTestServer(t)
	seedCollectionLibrary(t, srv.deps.Manifest)
	const song = "D/Delta/01.flac"
	ask := func(favorite, changed bool) {
		t.Helper()
		got := saved(t, srv, favoriteRoute, map[string]any{"track": song, "favorite": favorite})
		if got["favorite"] != favorite || got["changed"] != changed {
			t.Errorf("favorite %v answered %v, want changed %v", favorite, got, changed)
		}
	}
	ask(false, false)
	ask(true, true)
	ask(true, false)
	doc, err := srv.deps.Manifest.ReadFavorites(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Tracks) != 1 || doc.Tracks[0].Path != song || doc.Tracks[0].Title != "D1" || doc.Tracks[0].Artist != "Delta Artist" {
		t.Fatalf("stored %+v, want the library's own title and artist", doc.Tracks)
	}
	if age := time.Since(time.Unix(0, doc.Tracks[0].FavoritedAt)); age < 0 || age > time.Hour {
		t.Errorf("favorited %v ago, want now, in nanoseconds", age)
	}
	if err := srv.deps.Manifest.DeleteTracksBatch(t.Context(), []string{song}); err != nil {
		t.Fatal(err)
	}
	if code, got := menuSave(t, srv, favoriteRoute, map[string]any{"track": song, "favorite": true}); code != http.StatusNotFound || got["error"] != errCodeNotInLibrary {
		t.Errorf("a heart for a song that is gone = %d %v", code, got)
	}
	ask(false, true)
	ask(false, false)
}

// TestAnAlbumsHeartIsSetToWhatWasAsked: by the catalog's id, with the names the
// catalog shows, and off again once no song of the album is left.
func TestAnAlbumsHeartIsSetToWhatWasAsked(t *testing.T) {
	srv, _, _ := newTestServer(t)
	seedFavoritesLibrary(t, srv.deps.Manifest)
	id := favoriteAlbumID("Diana Krall", "Wallflower", 2015)
	ask := func(favorite, changed bool) {
		t.Helper()
		got := saved(t, srv, favoriteRoute, map[string]any{"album": id, "favorite": favorite})
		if got["favorite"] != favorite || got["changed"] != changed {
			t.Errorf("favorite %v answered %v, want changed %v", favorite, got, changed)
		}
	}
	ask(false, false)
	ask(true, true)
	ask(true, false)
	doc, err := srv.deps.Manifest.ReadFavorites(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Albums) != 1 || doc.Albums[0].AlbumArtist != "Diana Krall" || doc.Albums[0].Album != "Wallflower" || doc.Albums[0].Year != 2015 {
		t.Fatalf("stored %+v", doc.Albums)
	}
	if _, body := playerGet(t, srv, "/api/player/albums/"+id); body["album"].(map[string]any)["favorite"] != true {
		t.Errorf("the album's own page says %v", body["album"])
	}
	if err := srv.deps.Manifest.DeleteTracksBatch(t.Context(), []string{"Krall/Wallflower/01.flac", "Krall/Wallflower/02.flac"}); err != nil {
		t.Fatal(err)
	}
	srv.InvalidateLibraryCatalog()
	if code, got := menuSave(t, srv, favoriteRoute, map[string]any{"album": id, "favorite": true}); code != http.StatusNotFound || got["error"] != errCodeNotInLibrary {
		t.Errorf("a heart for an album that is gone = %d %v", code, got)
	}
	ask(false, true)
	ask(false, false)
}

// TestEachFavoriteRefusalHasItsWord: what the route refuses, and the album
// whose title, as the catalog shows it, a phone reads as another album.
func TestEachFavoriteRefusalHasItsWord(t *testing.T) {
	srv, _, _ := newTestServer(t)
	seedCollectionLibrary(t, srv.deps.Manifest)
	seedTracks(t, srv.deps.Manifest, fixtureTrack("Odd/01.flac", "Odd", "[1[2]] Foo", 44100, 16))
	odd, _ := catalogFor(t, srv).AlbumIDForPath("Odd/01.flac")
	const song = "D/Delta/01.flac"
	for _, c := range []struct {
		name   string
		body   map[string]any
		status int
		code   string
	}{
		{"neither song nor album", map[string]any{"favorite": true}, http.StatusBadRequest, "bad_request"},
		{"both", map[string]any{"track": song, "album": odd, "favorite": true}, http.StatusBadRequest, "bad_request"},
		{"not which of the two", map[string]any{"track": song}, http.StatusBadRequest, "bad_request"},
		{"a word for a yes", map[string]any{"track": song, "favorite": "yes"}, http.StatusBadRequest, errCodeBadJSON},
		{"no path", map[string]any{"track": "", "favorite": true}, http.StatusBadRequest, errCodeBadTrack},
		{"no path to take it from", map[string]any{"track": "", "favorite": false}, http.StatusBadRequest, errCodeBadTrack},
		{"no album's id", map[string]any{"album": "Delta", "favorite": false}, http.StatusBadRequest, "bad_request"},
		{"an album that never was", map[string]any{"album": "0123456789abcdef", "favorite": true}, http.StatusNotFound, errCodeNotInLibrary},
		{"an album a phone would read as another", map[string]any{"album": odd, "favorite": true}, http.StatusConflict, errCodeAlbumUnnamed},
	} {
		t.Run(c.name, func(t *testing.T) {
			status, got := menuSave(t, srv, favoriteRoute, c.body)
			if status != c.status || got["error"] != c.code {
				t.Fatalf("= %d %v, want %d %s", status, got, c.status, c.code)
			}
			if words, _ := got["message"].(string); words == "" {
				t.Error("the refusal says nothing the page can show")
			}
		})
	}
	if doc, err := srv.deps.Manifest.ReadFavorites(t.Context()); err != nil || doc.Stored {
		t.Errorf("the refusals left a document: %+v, %v", doc, err)
	}
}

// TestFavoritesAtTheirBoundTakeNoOther: one more than a phone can send back is
// refused with a word of its own, and taking one away is not. It stands at the
// albums' bound, a fifth of the songs' and refused in the same place.
func TestFavoritesAtTheirBoundTakeNoOther(t *testing.T) {
	srv, _, _ := newTestServer(t)
	seedCollectionLibrary(t, srv.deps.Manifest)
	full := make([]manifest.FavoriteAlbumRow, manifest.MaxFavoriteAlbums)
	for i := range full {
		full[i] = manifest.FavoriteAlbumRow{AlbumArtist: "X", Album: fmt.Sprintf("Album %d", i), FavoritedAt: 1}
	}
	full[0] = manifest.FavoriteAlbumRow{AlbumArtist: "Delta Artist", Album: "Delta", FavoritedAt: 1}
	seedFavorites(t, srv.deps.Manifest, nil, full)
	if code, got := menuSave(t, srv, favoriteRoute, map[string]any{"album": favoriteAlbumID("Echo Artist", "Echo", 0), "favorite": true}); code != http.StatusConflict || got["error"] != errCodeFavoritesFull {
		t.Errorf("one past the bound = %d %v", code, got)
	}
	if got := saved(t, srv, favoriteRoute, map[string]any{"album": favoriteAlbumID("Delta Artist", "Delta", 0), "favorite": false}); got["changed"] != true {
		t.Errorf("taking one away at the bound: %v", got)
	}
}

// menuSaves are the three routes that change something, each with a body that
// goes through over seedProvenancePlaylist.
var menuSaves = []struct{ route, body string }{
	{newPlaylistRoute, `{"name":"New","tracks":["D/Delta/01.flac"]}`},
	{addTracksRoute, `{"tracks":["D/Delta/01.flac"]}`},
	{favoriteRoute, `{"track":"D/Delta/01.flac","favorite":true}`},
}

// nothingSaved requires what seedProvenancePlaylist left.
func nothingSaved(t *testing.T, srv *Server) {
	t.Helper()
	if n := livePlaylists(t, srv); n != 1 {
		t.Errorf("%d live playlists, want the one there was", n)
	}
	if _, items := storedItems(t, srv, provPlaylistID); len(items) != 3 {
		t.Errorf("the playlist holds %d entries, want its 3", len(items))
	}
	if doc, err := srv.deps.Manifest.ReadFavorites(t.Context()); err != nil || doc.Stored {
		t.Errorf("favorites were written: %+v, %v", doc, err)
	}
}

// TestADemoBridgeSavesNothing: its visitors share it, so the three saves are
// refused before their body is read, and the page is told not to offer them.
func TestADemoBridgeSavesNothing(t *testing.T) {
	srv, cfg, _ := newTestServer(t)
	seedProvenancePlaylist(t, srv)
	seedOf := func() map[string]any {
		t.Helper()
		page := smokeRequest(t, srv.Handler(), "/albums").Body.String()
		m := regexp.MustCompile(`(?s)<script[^>]*id="player-seed"[^>]*>(.*?)</script>`).FindStringSubmatch(page)
		if m == nil {
			t.Fatal("the player's page carries no seed")
		}
		var seed map[string]any
		if err := json.Unmarshal([]byte(m[1]), &seed); err != nil {
			t.Fatalf("the seed %q: %v", m[1], err)
		}
		return seed
	}
	if demo, there := seedOf()["demo"]; there {
		t.Errorf("a bridge that is no demo tells its page demo = %v", demo)
	}
	cfg.Demo.Enabled = true
	srv.deps.CfgHolder.Store(cfg)
	for _, c := range menuSaves {
		for _, body := range []string{c.body, `{`} {
			code, answer := playerRequest(t, srv.Handler(), http.MethodPost, c.route, body, nil)
			if code != http.StatusForbidden || errorCode(answer) != errCodeDemoReadOnly {
				t.Errorf("POST %s %s = %d %s, want 403 %s", c.route, body, code, answer, errCodeDemoReadOnly)
			}
		}
	}
	nothingSaved(t, srv)
	if seedOf()["demo"] != true {
		t.Error("a demo bridge's page is not told, so it would offer what the server refuses")
	}
}

// TestTheMenusRoutesAreGuardedLikeEveryConsoleRoute: a public bridge asks for a
// session, a page of another origin is refused, and so is a body that is no
// JSON object, or none at all.
func TestTheMenusRoutesAreGuardedLikeEveryConsoleRoute(t *testing.T) {
	public, store, _ := newPublicTestServer(t, signInPassword)
	seedProvenancePlaylist(t, public)
	local, _, _ := newTestServer(t)
	seedProvenancePlaylist(t, local)
	session := func(r *http.Request) {
		r.AddCookie(&http.Cookie{Name: sessionCookieName, Value: signIn(t, store)})
	}
	if code, body := playerRequest(t, public.Handler(), http.MethodGet, namesRoute, "", nil); code != http.StatusUnauthorized {
		t.Errorf("the names without a session = %d %s", code, body)
	}
	if code, body := playerRequest(t, public.Handler(), http.MethodGet, namesRoute, "", session); code != http.StatusOK {
		t.Errorf("the names with one = %d %s", code, body)
	}
	for _, c := range menuSaves {
		if code, body := playerRequest(t, public.Handler(), http.MethodPost, c.route, c.body, nil); code != http.StatusUnauthorized {
			t.Errorf("POST %s without a session = %d %s", c.route, code, body)
		}
		if code, body := playerRequest(t, local.Handler(), http.MethodPost, c.route, c.body, func(r *http.Request) {
			r.Header.Set("Origin", "https://elsewhere.example")
		}); code != http.StatusForbidden || errorCode(body) != "cross_origin" {
			t.Errorf("POST %s from another origin = %d %s", c.route, code, body)
		}
		if code, body := playerRequest(t, local.Handler(), http.MethodPost, c.route, c.body, func(r *http.Request) {
			r.Header.Set("Content-Type", "text/plain")
		}); code != http.StatusUnsupportedMediaType {
			t.Errorf("POST %s as text = %d %s", c.route, code, body)
		}
		for _, body := range []string{"", "[]", c.body + "{}"} {
			if code, answer := playerRequest(t, local.Handler(), http.MethodPost, c.route, body, nil); code != http.StatusBadRequest || errorCode(answer) != errCodeBadJSON {
				t.Errorf("POST %s with %q = %d %s, want 400 %s", c.route, body, code, answer, errCodeBadJSON)
			}
		}
	}
	nothingSaved(t, public)
	nothingSaved(t, local)
	for _, c := range menuSaves {
		if code, body := playerRequest(t, public.Handler(), http.MethodPost, c.route, c.body, session); code != http.StatusOK {
			t.Errorf("POST %s with a session = %d %s", c.route, code, body)
		}
	}
}

// TestAStoreThatFailsIsNamedInTheLogAlone: the answer is a status and fixed
// words. Neither has the database's own words, nor a path.
func TestAStoreThatFailsIsNamedInTheLogAlone(t *testing.T) {
	srv, _, _ := newTestServer(t)
	seedProvenancePlaylist(t, srv)
	for _, table := range []string{"playlist_items", "favorite_tracks"} {
		if _, err := libraryDB(t, srv).ExecContext(t.Context(), `ALTER TABLE `+table+` RENAME TO gone_`+table); err != nil {
			t.Fatal(err)
		}
	}
	logs := loggingtest.Record(t)
	for _, c := range append(menuSaves, struct{ route, body string }{namesRoute, ""}) {
		method := http.MethodPost
		if c.body == "" {
			method = http.MethodGet
		}
		code, body := playerRequest(t, srv.Handler(), method, c.route, c.body, nil)
		if code != http.StatusInternalServerError || errorCode(body) != "internal" || strings.Contains(body, "no such table") {
			t.Errorf("%s %s = %d %s, want 500 internal in fixed words", method, c.route, code, body)
		}
	}
	if n := len(logs.Carrying("no such table")); n < len(menuSaves)+1 {
		t.Errorf("%d log records name the cause, want one for each of the %d requests", n, len(menuSaves)+1)
	}
}
