package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

func TestServeCover_presentAndMissing(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{LibraryRoots: []string{dir}, DataDir: dir, ListenAddress: ":7788", LibraryName: "T"}
	store, _ := auth.OpenStore(filepath.Join(dir, "tokens.json"))
	raw, _, _ := store.Mint("probe")

	if err := os.MkdirAll(manifest.PlaylistCoverDir(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	jpegMagic := []byte{0xFF, 0xD8, 0xFF, 0xE0}
	if err := os.WriteFile(manifest.PlaylistCoverPath(dir, manifest.CoverScopeSmartMix, "heavy-rotation", "jpg"), jpegMagic, 0o644); err != nil {
		t.Fatal(err)
	}

	srv := New(cfg, store, nil, "fp")
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)

	// Present → 200 image/jpeg; the ?h= cache-buster is ignored.
	resp := authedGET(t, hs.URL+"/v1/smart-playlist-image/heavy-rotation?h=abc123", raw)
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("present cover status = %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "image/jpeg" {
		t.Errorf("content-type = %q", ct)
	}
	body, _ := io.ReadAll(resp.Body)
	if len(body) != 4 || body[0] != 0xFF {
		t.Errorf("served body wrong: %x", body)
	}

	// Missing → 404 (iOS falls back to the auto-mosaic).
	resp2 := authedGET(t, hs.URL+"/v1/playlist-image/no-such-id", raw)
	defer resp2.Body.Close()
	if resp2.StatusCode != 404 {
		t.Errorf("missing cover should 404; got %d", resp2.StatusCode)
	}
}

func TestSmartPlaylistsDTO_advertisesImageHash(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{LibraryRoots: []string{dir}, DataDir: dir, ListenAddress: ":7788", LibraryName: "T"}
	store, _ := auth.OpenStore(filepath.Join(dir, "tokens.json"))
	raw, _, _ := store.Mint("probe")

	mstore, err := manifest.OpenStore(filepath.Join(dir, "bridge.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mstore.Close() })
	ctx := context.Background()
	if err := mstore.ReplaceSmartPlaylists(ctx, []manifest.StoredSmartPlaylist{
		{Slug: "heavy-rotation", Kind: "heavyRotation", Title: "Heavy Rotation", Position: 0, RefreshedAt: 100, ItemsJSON: []byte(`[{"position":0,"path":"/a.flac"}]`)},
		{Slug: "auto-mix", Kind: "autoMix", Title: "Auto Mix", Position: 1, RefreshedAt: 100, ItemsJSON: []byte(`[{"position":0,"path":"/b.flac"}]`)},
	}); err != nil {
		t.Fatal(err)
	}
	// A cover only for heavy-rotation.
	if err := mstore.SetPlaylistCover(ctx, manifest.PlaylistCover{
		Scope: manifest.CoverScopeSmartMix, Key: "heavy-rotation", ImageHash: "deadbeef", UpdatedAt: 1,
	}); err != nil {
		t.Fatal(err)
	}

	srv := New(cfg, store, nil, "fp").
		WithSmartPlaylistStore(mstore).
		WithPlaylistCoverStore(mstore)
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)

	resp := authedGET(t, hs.URL+"/v1/smart-playlists", raw)
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("smart-playlists status = %d", resp.StatusCode)
	}
	var out struct {
		Playlists []struct {
			Slug      string `json:"slug"`
			ImageHash string `json:"imageHash"`
		} `json:"playlists"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	hashes := map[string]string{}
	for _, p := range out.Playlists {
		hashes[p.Slug] = p.ImageHash
	}
	if hashes["heavy-rotation"] != "deadbeef" {
		t.Errorf("heavy-rotation imageHash = %q; want deadbeef", hashes["heavy-rotation"])
	}
	if hashes["auto-mix"] != "" {
		t.Errorf("auto-mix should have no imageHash; got %q", hashes["auto-mix"])
	}
}

// serveCover must normalise the key the same way getPlaylist /
// putPlaylist / deletePlaylist do.
//
// The on-disk name is sha256(scope + "\x00" + key) — byte-exact — and
// GetPlaylistCover has no COLLATE NOCASE, so case reaches the
// filesystem. Swift's UUID().uuidString is UPPERCASE, so a client that
// built the image URL from its locally-generated id rather than the
// round-tripped DTO id got 200 from /v1/playlists/{ID} and 404 from
// /v1/playlist-image/{ID} — a confusing split with no diagnostic.
//
// The admin write paths (uploadCover / deleteCover) normalise in
// lockstep; doing only one side would orphan existing files.
func TestServeCover_normalisesKeyCase(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{LibraryRoots: []string{dir}, DataDir: dir, ListenAddress: ":7788", LibraryName: "T"}
	store, _ := auth.OpenStore(filepath.Join(dir, "tokens.json"))
	raw, _, _ := store.Mint("probe")

	if err := os.MkdirAll(manifest.PlaylistCoverDir(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	// Stored under the canonical lowercase id, as putPlaylist writes it.
	const id = "b3c1f2a4-5d6e-7f80-9a1b-2c3d4e5f6071"
	jpegMagic := []byte{0xFF, 0xD8, 0xFF, 0xE0}
	if err := os.WriteFile(
		manifest.PlaylistCoverPath(dir, manifest.CoverScopePlaylist, id, "jpg"),
		jpegMagic, 0o644); err != nil {
		t.Fatal(err)
	}

	srv := New(cfg, store, nil, "fp")
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)

	// Uppercase — the shape Swift's UUID().uuidString produces.
	resp := authedGET(t, hs.URL+"/v1/playlist-image/B3C1F2A4-5D6E-7F80-9A1B-2C3D4E5F6071", raw)
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("uppercase id status = %d, want 200 — the cover exists under the "+
			"canonical lowercase key and every sibling playlist endpoint normalises",
			resp.StatusCode)
	}
}

// coveredPlaylist is the id of the playlist a coverRig is over.
const coveredPlaylist = "5d9a2f4c-8e21-4c3a-9b77-0f1e2d3c4b5a"

// coverRig is a server over one live playlist whose cover is "old". A picture is a
// text, its own hash.
type coverRig struct {
	srv                    *Server
	store                  *manifest.Store
	token, device, dataDir string
}

func newCoverRig(t *testing.T) coverRig {
	t.Helper()
	token, device, srv := newPlaylistTestServer(t)
	r := coverRig{srv, srv.playlistStore.(*manifest.Store), token, device, t.TempDir()}
	srv.WithPlaylistCoverStore(r.store)
	cfg := srv.cfgHolder.Clone()
	cfg.DataDir = r.dataDir
	srv.cfgHolder.Store(cfg)
	live := manifest.PlaylistRow{ID: coveredPlaylist, Name: "Favs", LastModifiedAt: 1}
	if err := errors.Join(r.put("old"), r.store.UpsertPlaylist(t.Context(), device, live, nil)); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r coverRig) put(picture string) error {
	return r.store.PutPlaylistCover(context.Background(), r.dataDir, manifest.CoverScopePlaylist, coveredPlaylist, []byte(picture), picture)
}

func (r coverRig) file() ([]byte, error) {
	return os.ReadFile(manifest.PlaylistCoverPath(r.dataDir, manifest.CoverScopePlaylist, coveredPlaylist, "jpg"))
}

// advertised is the imageHash a GET of the playlist answers, as JSON writes it, and
// "" only where the answer has no such key.
func (r coverRig) advertised(t *testing.T) string {
	t.Helper()
	resp := doReq(t, r.srv, http.MethodGet, "/v1/playlists/"+coveredPlaylist, r.token, r.device, "")
	defer resp.Body.Close()
	var playlist map[string]json.RawMessage
	if err := json.NewDecoder(resp.Body).Decode(&playlist); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET of the playlist: %d, %v", resp.StatusCode, err)
	}
	return string(playlist["imageHash"])
}

// deleteBesideAnUpload deletes the playlist while an upload of "new" is parked
// between its file and its row. It sees the delete wait for the upload and touch
// neither, ends the delete's request there where over says so, and lets the upload go.
func (r coverRig) deleteBesideAnUpload(t *testing.T, over bool) {
	t.Helper()
	await := func(ch <-chan struct{}, late string) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(10 * time.Second):
			t.Fatal(late)
		}
	}
	parked, waits, held := make(chan struct{}), make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	r.store.SetAfterCoverWriteForTest(func() error { close(parked); <-held; return nil })
	r.store.SetCoverLockWaitsForTest(sync.OnceFunc(func() { close(waits) }))
	start := func(change func()) <-chan struct{} {
		ended := make(chan struct{})
		go func() { defer close(ended); change() }()
		t.Cleanup(func() { release(); await(ended, "a change of the cover did not end") })
		return ended
	}
	var putErr error
	uploaded := start(func() { putErr = r.put("new") })
	await(parked, "the upload did not write its file")
	ctx, end := context.WithCancel(t.Context())
	defer end()
	rec := httptest.NewRecorder()
	deleted := start(func() {
		req := httptest.NewRequestWithContext(ctx, http.MethodDelete, "/v1/playlists/"+coveredPlaylist, nil)
		req.Header.Set("Authorization", "Bearer "+r.token)
		req.Header.Set("X-Device-Token", r.device)
		r.srv.Handler().ServeHTTP(rec, req)
	})
	select {
	case <-waits:
	case <-deleted:
		t.Error("the delete did not wait for the upload under way")
	case <-time.After(10 * time.Second):
		t.Fatal("the delete neither waited nor ended")
	}
	file, fileErr := r.file()
	row, _, rowErr := r.store.GetPlaylistCover(t.Context(), manifest.CoverScopePlaylist, coveredPlaylist)
	if err := errors.Join(fileErr, rowErr); err != nil || string(file) != "new" || row.ImageHash != "old" {
		t.Errorf("while the delete waits the cover's file holds %q and its row names %q (%v), want new and old", file, row.ImageHash, err)
	}

	if over {
		end()
	}
	release()
	await(uploaded, "the upload let go did not end")
	await(deleted, "the delete did not end")
	if putErr != nil || rec.Code != http.StatusOK {
		t.Errorf("the upload answered %v and the delete %d, want no error and 200", putErr, rec.Code)
	}
}

// TestAPrunedCoverWaitsForAnUploadUnderWay parks an upload between a cover's file
// and its row and deletes the playlist: the delete's prune waits, and once the upload
// is let go it takes file and row away, its own request over by then or not. The
// playlist restored has no cover.
func TestAPrunedCoverWaitsForAnUploadUnderWay(t *testing.T) {
	for name, over := range map[string]bool{"its request live": false, "its request over by then": true} {
		t.Run(name, func(t *testing.T) {
			r := newCoverRig(t)
			if hash := r.advertised(t); hash != `"old"` {
				t.Fatalf("the playlist's imageHash is %s, want \"old\"", hash)
			}
			r.deleteBesideAnUpload(t, over)

			if file, err := r.file(); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the deleted playlist's cover holds %q, %v, want no file", file, err)
			}
			if row, there, err := r.store.GetPlaylistCover(t.Context(), manifest.CoverScopePlaylist, coveredPlaylist); there || err != nil {
				t.Errorf("the deleted playlist's cover has the row %+v, %v, want none", row, err)
			}
			if restored, err := r.store.RestorePlaylist(t.Context(), coveredPlaylist); !restored || err != nil {
				t.Fatalf("restore: %v, %v", restored, err)
			}
			if hash := r.advertised(t); hash != "" {
				t.Errorf("the restored playlist's imageHash is %s, want none", hash)
			}
		})
	}
}
