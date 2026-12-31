package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/admin"
	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/config"
	bridgefs "github.com/acoseac/1-bit-bridge/internal/fs"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// What the console adds to a playlist or to the favorites (manifest's
// AddToPlaylist and SetFavorite) comes back to this package in the next PUT of
// a phone, which sends the whole of it. These tests send it.

// appJSON is v as the app sends it: its encoder writes a slash as \/.
func appJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(raw), "/", `\/`)
}

// titleOf is a title that takes n bytes in the app's JSON, most of them in
// slashes, which it writes as two.
func titleOf(n int) string {
	return strings.Repeat("/", n/2) + strings.Repeat("x", n%2)
}

// answerOf sends a request, requires its status and decodes its body into v.
func answerOf(t *testing.T, srv *Server, method, path, token, dt, body string, status int, v any) {
	t.Helper()
	resp := doReq(t, srv, method, path, token, dt, body)
	defer resp.Body.Close()
	if resp.StatusCode != status {
		t.Fatalf("%s %s = %d, want %d", method, path, resp.StatusCode, status)
	}
	if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
}

func TestAPhoneCanSendBackAPlaylistTheConsoleFilled(t *testing.T) {
	token, dt, srv := newPlaylistTestServer(t)
	store := srv.playlistStore.(*manifest.Store)
	const id = "5d9a2f4c-8e21-4c3a-9b77-0f1e2d3c4b5a"
	const route = "/v1/playlists/" + id
	first := []manifest.PlaylistSong{{Path: "Artist/Album/01.flac", Title: "One", Artist: "Artist"}}
	if _, err := store.CreatePlaylist(t.Context(), manifest.ConsoleDeviceToken, id, "Late Night", first); err != nil {
		t.Fatal(err)
	}
	// phones is what a phone sends after it read the playlist: the whole of it,
	// over the stamp it read.
	phones := func(more ...playlistItemDTO) string {
		var doc playlistDTO
		answerOf(t, srv, http.MethodGet, route, token, dt, "", http.StatusOK, &doc)
		base := doc.LastModifiedAt
		doc.Items = append(doc.Items, more...)
		doc.BaseLastModifiedAt, doc.LastModifiedAt = &base, base+1
		return appJSON(t, doc)
	}
	const path = "Artist/Album/02.flac"
	held := len(phones(playlistItemDTO{Position: 1, Path: path, Title: "x"})) - 1
	add := func(body int) error {
		_, err := store.AddToPlaylist(t.Context(), manifest.ConsoleDeviceToken, id,
			[]manifest.PlaylistSong{{Path: path, Title: titleOf(body - held)}})
		return err
	}

	if err := add(playlistMaxBodyBytes + 1); !errors.Is(err, manifest.ErrPlaylistTooLarge) {
		t.Fatalf("a song that makes a phone's body one byte too large: %v, want ErrPlaylistTooLarge", err)
	}
	if err := add(playlistMaxBodyBytes - 1024); err != nil {
		t.Fatalf("a song that leaves a phone's body 1024 bytes to spare: %v", err)
	}
	body := phones()
	if spare := playlistMaxBodyBytes - len(body); spare < 0 || spare > 1024 {
		t.Fatalf("the phone's body has %d bytes to spare: the case does not reach the bound", spare)
	}
	var stored playlistStoredResponse
	answerOf(t, srv, http.MethodPut, route, token, dt, body, http.StatusOK, &stored)
	if !stored.Stored {
		t.Fatal("the bridge did not store the playlist the phone sent back")
	}
}

func TestAPhoneCanSendBackFavoritesTheConsoleFilled(t *testing.T) {
	token, dt, srv, store, _ := newFavoritesHarness(t)
	const route = "/v1/favorites"
	phones := func(more ...favoriteTrackDTO) string {
		var doc favoritesDTO
		answerOf(t, srv, http.MethodGet, route, token, dt, "", http.StatusOK, &doc)
		base := doc.Revision
		doc.Tracks = append(doc.Tracks, more...)
		doc.BaseRevision, doc.LastModifiedAt = &base, 1767139200000000000
		return appJSON(t, doc)
	}
	const path = "Artist/Album/01.flac"
	held := len(phones(favoriteTrackDTO{Path: path, Title: "x", FavoritedAt: 1767139200000000000})) - 1
	love := func(body int) error {
		_, err := store.SetFavorite(t.Context(), manifest.ConsoleDeviceToken, manifest.FavoriteChange{
			Track: &manifest.FavoriteTrackRow{Path: path, Title: titleOf(body - held)}, Favorite: true,
		})
		return err
	}

	if err := love(favoritesMaxBodyBytes + 1); !errors.Is(err, manifest.ErrFavoritesFull) {
		t.Fatalf("a favorite that makes a phone's body one byte too large: %v, want ErrFavoritesFull", err)
	}
	if err := love(favoritesMaxBodyBytes - 1024); err != nil {
		t.Fatalf("a favorite that leaves a phone's body 1024 bytes to spare: %v", err)
	}
	body := phones()
	if spare := favoritesMaxBodyBytes - len(body); spare < 0 || spare > 1024 {
		t.Fatalf("the phone's body has %d bytes to spare: the case does not reach the bound", spare)
	}
	var stored favoritesStoredResponse
	answerOf(t, srv, http.MethodPut, route, token, dt, body, http.StatusOK, &stored)
	if !stored.Stored {
		t.Fatal("the bridge did not store the favorites the phone sent back")
	}
}

// TestAPhonesPutOverAnOldReadMeetsTheConsolesSong is the case that loses songs
// where a save starts from an old copy: the phone read the playlist, the
// console added to it, and the phone's PUT is refused with the song in hand.
func TestAPhonesPutOverAnOldReadMeetsTheConsolesSong(t *testing.T) {
	token, dt, srv := newPlaylistTestServer(t)
	store := srv.playlistStore.(*manifest.Store)
	const id = "5d9a2f4c-8e21-4c3a-9b77-0f1e2d3c4b5a"
	const route = "/v1/playlists/" + id
	var stored playlistStoredResponse
	answerOf(t, srv, http.MethodPut, route, token, dt, `{"name":"Late Night","lastModifiedAt":200,"items":[`+
		`{"position":0,"path":"a.flac"},{"position":5,"originFingerprint":"smb","originPath":"share/b.flac"}]}`,
		http.StatusOK, &stored)

	if _, err := store.AddToPlaylist(t.Context(), manifest.ConsoleDeviceToken, id, []manifest.PlaylistSong{{Path: "c.flac"}}); err != nil {
		t.Fatal(err)
	}
	var conflict playlistStaleResponse
	answerOf(t, srv, http.MethodPut, route, token, dt,
		`{"name":"Late Night","lastModifiedAt":300,"baseLastModifiedAt":200,"items":[{"position":0,"path":"a.flac"}]}`,
		http.StatusConflict, &conflict)
	if conflict.Error != "base_mismatch" {
		t.Fatalf("the refusal is %q, want base_mismatch", conflict.Error)
	}
	want := []playlistItemDTO{
		{Position: 0, Path: "a.flac"},
		{Position: 5, OriginFingerprint: "smb", OriginPath: "share/b.flac"},
		{Position: 6, Path: "c.flac"},
	}
	requireItems(t, "the refusal", conflict.Server.Items, want)
	var now playlistDTO
	answerOf(t, srv, http.MethodGet, route, token, dt, "", http.StatusOK, &now)
	requireItems(t, "the playlist", now.Items, want)
}

// consoleOver is the console over store: it sends one save as the console's page
// does, and answers its status and body.
func consoleOver(t *testing.T, store *manifest.Store) func(route string, body any) (int, map[string]any) {
	t.Helper()
	dir := t.TempDir()
	cfg := &config.Config{
		LibraryRoots: []string{t.TempDir()}, DataDir: dir,
		ListenAddress: "127.0.0.1:7788", AdminAddress: "127.0.0.1:7789",
	}
	tokens, err := auth.OpenStore(filepath.Join(dir, "tokens.json"))
	if err != nil {
		t.Fatal(err)
	}
	console, err := admin.New(admin.Deps{
		CfgHolder: config.NewRuntimeConfig(cfg), CfgPath: filepath.Join(dir, "bridge.yaml"),
		Auth: tokens, UploadTokens: auth.NewUploadStore(filepath.Join(dir, "upload-tokens.json")), Manifest: store,
		Scanner: manifest.NewScanner(cfg.LibraryRoots, store, ""), Resolver: bridgefs.New(cfg.LibraryRoots),
	})
	if err != nil {
		t.Fatal(err)
	}
	return func(route string, body any) (int, map[string]any) {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, route, bytes.NewReader(raw))
		req.RemoteAddr, req.Host = "127.0.0.1:51000", cfg.AdminAddress
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		console.Handler().ServeHTTP(rec, req)
		var answer map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
			t.Fatalf("POST %s = %d %q", route, rec.Code, rec.Body)
		}
		return rec.Code, answer
	}
}

// TestWhatTheConsoleSavedIsTheSameAfterAPhonesPut: a PUT writes each backslash
// of a path as a slash, so an entry for a song whose file name holds one would
// name another song after it: here the one beside it. The console saves no such
// song, and a phone that sends back what it read changes nothing.
func TestWhatTheConsoleSavedIsTheSameAfterAPhonesPut(t *testing.T) {
	token, dt, srv := newPlaylistTestServer(t)
	store := srv.playlistStore.(*manifest.Store)
	srv.WithFavoritesStore(store)
	const odd, other, fine = `Mix/Side A\B.flac`, "Mix/Side A/B.flac", "Mix/02.flac"
	for _, path := range []string{odd, other, fine} {
		if err := store.UpsertTrack(t.Context(), &manifest.Track{
			Path: path, Title: path, Artist: "Artist", Codec: "FLAC", Size: 1000, ModTime: time.Unix(1, 0),
		}); err != nil {
			t.Fatal(err)
		}
	}
	save := consoleOver(t, store)
	code, made := save("/api/player/playlists", map[string]any{"name": "Late Night", "tracks": []string{odd, fine}})
	id, _ := made["id"].(string)
	if code != http.StatusOK || id == "" {
		t.Fatalf("a new playlist = %d %v", code, made)
	}
	for _, path := range []string{odd, fine} {
		save("/api/player/favorites", map[string]any{"track": path, "favorite": true})
	}

	route := "/v1/playlists/" + id
	var list, listAfter playlistDTO
	answerOf(t, srv, http.MethodGet, route, token, dt, "", http.StatusOK, &list)
	sent := list
	sent.BaseLastModifiedAt, sent.LastModifiedAt = &list.LastModifiedAt, list.LastModifiedAt+1
	var stored playlistStoredResponse
	answerOf(t, srv, http.MethodPut, route, token, dt, appJSON(t, sent), http.StatusOK, &stored)
	answerOf(t, srv, http.MethodGet, route, token, dt, "", http.StatusOK, &listAfter)
	requireItems(t, "the playlist after the phone's PUT", listAfter.Items, list.Items)

	var hearts, heartsAfter favoritesDTO
	answerOf(t, srv, http.MethodGet, "/v1/favorites", token, dt, "", http.StatusOK, &hearts)
	back := hearts
	back.BaseRevision, back.LastModifiedAt = &hearts.Revision, 1767139200000000000
	var kept favoritesStoredResponse
	answerOf(t, srv, http.MethodPut, "/v1/favorites", token, dt, appJSON(t, back), http.StatusOK, &kept)
	answerOf(t, srv, http.MethodGet, "/v1/favorites", token, dt, "", http.StatusOK, &heartsAfter)
	if !slices.Equal(heartsAfter.Tracks, hearts.Tracks) {
		t.Errorf("the favorites after the phone's PUT are %+v\nand were %+v", heartsAfter.Tracks, hearts.Tracks)
	}

	saved := make([]string, 0, 4)
	for _, it := range list.Items {
		saved = append(saved, it.Path)
	}
	for _, f := range hearts.Tracks {
		saved = append(saved, f.Path)
	}
	if want := []string{fine, fine}; !slices.Equal(saved, want) {
		t.Errorf("the console saved %q, want %q: in the playlist, and as a favorite", saved, want)
	}
}

func requireItems(t *testing.T, what string, got, want []playlistItemDTO) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s holds %d songs, want %d: %+v", what, len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%s, song %d = %+v, want %+v", what, i, got[i], want[i])
		}
	}
}
