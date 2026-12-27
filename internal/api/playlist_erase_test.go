package api

import (
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// TestAnErasedPlaylistOnTheWire: erasing what a deleted playlist held changes no
// byte of the list, its ETag included, and a PUT to what is left is answered as
// for any deleted playlist, a mismatch carrying an empty name and no items
// (backlog B749).
func TestAnErasedPlaylistOnTheWire(t *testing.T) {
	token, dt, srv := newPlaylistTestServer(t)
	var now atomic.Int64
	now.Store(time.Unix(1_700_000_000, 0).UnixNano())
	store, err := manifest.OpenStoreWithClockForTest(filepath.Join(t.TempDir(), "bridge.db"),
		func() time.Time { return time.Unix(0, now.Load()) })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	srv.WithPlaylistStore(store)

	const id = "7f1c4b6e-0a43-4e5c-9d99-2b3a4f5e6d7c"
	// ask answers a request's status, ETag and whole body as one string.
	ask := func(method, path, body string) string {
		t.Helper()
		resp := doReq(t, srv, method, path, token, dt, body)
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(fmt.Sprint(resp.StatusCode, " ", resp.Header.Get("ETag"), string(raw)))
	}
	put := func(name string, stamp int, base string) string {
		t.Helper()
		return ask(http.MethodPut, "/v1/playlists/"+id, fmt.Sprintf(
			`{"id":"%s","name":"%s","lastModifiedAt":%d%s,"items":[{"position":0,"path":"a.flac"}]}`, id, name, stamp, base))
	}
	stored := func(stamp int) string {
		return fmt.Sprintf(`200 {"id":"%s","stored":true,"lastModifiedAt":%d}`, id, stamp)
	}

	if got := put("Favs", 100, ""); got != stored(100) {
		t.Fatalf("put: %s", got)
	}
	if got := ask(http.MethodDelete, "/v1/playlists/"+id, ""); !strings.HasPrefix(got, "200 ") {
		t.Fatalf("delete: %s", got)
	}
	list := ask(http.MethodGet, "/v1/playlists", "")
	if !strings.HasPrefix(list, `200 "`) || !strings.HasSuffix(list, `"playlists":[],"deletedIds":["`+id+`"]}`) {
		t.Fatalf("list: %s", list)
	}
	now.Add(int64(manifest.DeletedPlaylistRetention))
	due := now.Load() - int64(manifest.DeletedPlaylistRetention)
	if n, err := store.EraseDeletedPlaylists(t.Context(), due); err != nil || n != 1 {
		t.Fatalf("erased %d (err %v), want 1", n, err)
	}
	unmoved := func(after string) {
		t.Helper()
		if got := ask(http.MethodGet, "/v1/playlists", ""); got != list {
			t.Errorf("after %s the list is %s, want it as before the erase, %s", after, got, list)
		}
	}
	unmoved("the erase")

	const onBase1, onBase100 = `,"baseLastModifiedAt":1`, `,"baseLastModifiedAt":100`
	for _, leg := range []struct {
		what, name string
		stamp      int
		base, want string
	}{
		{"the same body with a later stamp", "Favs", 900, "", stored(100)},
		{"the same body on another base", "Favs", 900, onBase1, stored(100)},
		{"the same body on the stored base", "Favs", 900, onBase100, stored(100)},
		{"another body on another base", "Other", 900, onBase1,
			`409 {"error":"base_mismatch","message":"baseLastModifiedAt does not match the stored playlist",` +
				`"server":{"id":"` + id + `","name":"","lastModifiedAt":100,"items":[],"deleted":true}}`},
		{"another body with an earlier stamp", "Other", 99, "", `409 {"error":"stale","message":"server copy is newer"}`},
	} {
		if got := put(leg.name, leg.stamp, leg.base); got != leg.want {
			t.Errorf("%s: %s, want %s", leg.what, got, leg.want)
		}
		unmoved(leg.what)
	}

	if got := put("Other", 900, onBase100); got != stored(900) {
		t.Errorf("another body on the stored base: %s, want %s", got, stored(900))
	}
	back := `200 {"id":"` + id + `","name":"Other","lastModifiedAt":900,"items":[{"position":0,"path":"a.flac"}]}`
	if got := ask(http.MethodGet, "/v1/playlists/"+id, ""); got != back {
		t.Errorf("once brought back it is %s, want %s", got, back)
	}
}
