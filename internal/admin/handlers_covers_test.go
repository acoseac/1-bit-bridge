package admin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/dsn"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

func tinyPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 128, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestProcessCoverImage(t *testing.T) {
	// A 1000×800 PNG is resized so the longest side == coverMaxDim, re-encoded
	// as JPEG, and hashed.
	out, hash, err := processCoverImage(tinyPNG(t, 1000, 800))
	if err != nil {
		t.Fatalf("process: %v", err)
	}
	if hash == "" {
		t.Error("empty hash")
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(out))
	if err != nil || format != "jpeg" {
		t.Fatalf("output not jpeg: format=%q err=%v", format, err)
	}
	if cfg.Width != coverMaxDim {
		t.Errorf("longest side not resized to %d: got %dx%d", coverMaxDim, cfg.Width, cfg.Height)
	}
	if cfg.Height >= cfg.Width {
		t.Errorf("aspect not preserved (want landscape): %dx%d", cfg.Width, cfg.Height)
	}

	// A small image is NOT upscaled.
	out2, _, err := processCoverImage(tinyPNG(t, 120, 120))
	if err != nil {
		t.Fatalf("process small: %v", err)
	}
	c2, _, _ := image.DecodeConfig(bytes.NewReader(out2))
	if c2.Width != 120 || c2.Height != 120 {
		t.Errorf("small image was rescaled: %dx%d", c2.Width, c2.Height)
	}

	// Non-image bytes rejected.
	if _, _, err := processCoverImage([]byte("not an image at all, just text")); err == nil {
		t.Error("expected error for non-image input")
	}
}

func TestUploadAndDeleteCover(t *testing.T) {
	srv, _, _ := newTestServer(t)
	h := srv.Handler()
	dataDir := srv.deps.CfgHolder.Load().DataDir
	slug := "heavy-rotation"

	// Upload a PNG → normalized JPEG on disk + mapping recorded.
	b64 := base64.StdEncoding.EncodeToString(tinyPNG(t, 400, 400))
	var up struct {
		ImageHash string `json:"imageHash"`
	}
	code := doJSON(t, h, "POST", "/api/smart-playlists/"+slug+"/cover",
		map[string]any{"image": b64}, &up)
	if code != 200 {
		t.Fatalf("upload: %d", code)
	}
	if up.ImageHash == "" {
		t.Error("upload response missing imageHash")
	}

	coverPath := manifest.PlaylistCoverPath(dataDir, manifest.CoverScopeSmartMix, slug, "jpg")
	fileBytes, err := os.ReadFile(coverPath)
	if err != nil {
		t.Fatalf("cover file not written: %v", err)
	}
	if _, format, _ := image.DecodeConfig(bytes.NewReader(fileBytes)); format != "jpeg" {
		t.Errorf("stored cover not jpeg: %q", format)
	}
	got, ok, _ := srv.deps.Manifest.GetPlaylistCover(context.Background(), manifest.CoverScopeSmartMix, slug)
	if !ok || got.ImageHash != up.ImageHash {
		t.Errorf("mapping not recorded / hash mismatch: ok=%v got=%q want=%q", ok, got.ImageHash, up.ImageHash)
	}

	// Reject a non-image upload.
	bad := base64.StdEncoding.EncodeToString([]byte("definitely not an image payload"))
	code = doJSON(t, h, "POST", "/api/smart-playlists/"+slug+"/cover", map[string]any{"image": bad}, &struct{}{})
	if code != 400 {
		t.Errorf("non-image upload should 400; got %d", code)
	}

	// Delete → mapping gone + file removed.
	code = doJSON(t, h, "DELETE", "/api/smart-playlists/"+slug+"/cover", nil, &struct{}{})
	if code != 204 {
		t.Fatalf("delete: %d", code)
	}
	if _, ok, _ := srv.deps.Manifest.GetPlaylistCover(context.Background(), manifest.CoverScopeSmartMix, slug); ok {
		t.Error("mapping still present after delete")
	}
	if _, err := os.Stat(coverPath); !os.IsNotExist(err) {
		t.Errorf("cover file still on disk after delete: %v", err)
	}
}

// coverPlaylist is the id of the playlist whose cover the cases below change.
const coverPlaylist = "5d9a2f4c-8e21-4c3a-9b77-0f1e2d3c4b5a"

// coverUpload is the body of an upload of a picture side pixels wide, and the
// hash of the JPEG the console stores for it, which tells the pictures apart.
func coverUpload(t *testing.T, side int) (body []byte, hash string) {
	t.Helper()
	raw := tinyPNG(t, side, side)
	_, hash, err := processCoverImage(raw)
	if err != nil {
		t.Fatal(err)
	}
	body, err = json.Marshal(coverUploadRequest{Image: base64.StdEncoding.EncodeToString(raw)})
	if err != nil {
		t.Fatal(err)
	}
	return body, hash
}

// sendCover sends the console a change of a cover on ctx and returns its answer, the
// status and a refusal's own words: "200", "500 could not record cover".
func sendCover(ctx context.Context, srv *Server, method, scope, key string, body io.Reader) string {
	route := "/api/playlists/"
	if scope == manifest.CoverScopeSmartMix {
		route = "/api/smart-playlists/"
	}
	req := httptest.NewRequest(method, route+key+"/cover", body).WithContext(ctx)
	req.RemoteAddr, req.Host = "127.0.0.1:54321", testConsoleHost
	req.Header.Set("content-type", "application/json")
	rw := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rw, req)
	var refusal struct{ Message string }
	if rw.Code >= 400 {
		_ = json.Unmarshal(rw.Body.Bytes(), &refusal) // no words where it is no refusal
	}
	return strings.TrimSpace(fmt.Sprint(rw.Code, " ", refusal.Message))
}

// requireCover requires the hash of a cover's bytes on disk and the hash its row
// names, "" for a file or a row that is not there.
func requireCover(t *testing.T, srv *Server, scope, key, wantFile, wantRow string) {
	t.Helper()
	file := ""
	data, err := os.ReadFile(manifest.PlaylistCoverPath(srv.deps.CfgHolder.Load().DataDir, scope, key, "jpg"))
	if err == nil {
		file = fmt.Sprintf("%x", sha256.Sum256(data))
	} else if !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	row, _, err := srv.deps.Manifest.GetPlaylistCover(context.Background(), scope, key)
	if err != nil {
		t.Fatal(err)
	}
	if file != wantFile || row.ImageHash != wantRow {
		t.Errorf("the cover's file is %.8q and its row names %.8q, want %.8q and %.8q", file, row.ImageHash, wantFile, wantRow)
	}
}

// storeCover uploads a picture side pixels wide as a cover, which must land, and
// returns its hash.
func storeCover(t *testing.T, srv *Server, scope, key string, side int) string {
	t.Helper()
	body, hash := coverUpload(t, side)
	if got := sendCover(t.Context(), srv, "POST", scope, key, bytes.NewReader(body)); got != "200" {
		t.Fatalf("upload: %s, want 200", got)
	}
	requireCover(t, srv, scope, key, hash, hash)
	return hash
}

// refuseCoverRows makes the database refuse every row a cover is recorded in from
// here on, through a connection of its own.
func refuseCoverRows(t *testing.T, srv *Server) {
	t.Helper()
	db, err := sql.Open("sqlite", dsn.File(manifest.DefaultDBPath(srv.deps.CfgHolder.Load().DataDir), "_pragma=busy_timeout(5000)"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TRIGGER cover_rows_refused BEFORE INSERT ON playlist_covers
		BEGIN SELECT RAISE(ABORT, 'refused by the test'); END`); err != nil {
		t.Fatal(err)
	}
}

// TestACoverThatCannotBeRecordedLeavesTheOneBeforeIt: the database refuses the
// row of a new cover once its file is written, which the hook counts, the request
// still live, and what was there before is there again: its bytes and its hash, or
// neither.
func TestACoverThatCannotBeRecordedLeavesTheOneBeforeIt(t *testing.T) {
	upload := func(t *testing.T, srv *Server, scope, key string) {
		body, _ := coverUpload(t, 50)
		if got := sendCover(t.Context(), srv, "POST", scope, key, bytes.NewReader(body)); got != "500 could not record cover" {
			t.Errorf("upload: %s, want 500 could not record cover", got)
		}
	}
	for _, c := range []struct {
		name, scope, key string
		before           int // the side of the cover before it, 0 for none
		change           func(t *testing.T, srv *Server, scope, key string)
	}{
		{"an upload over a smart mix's", manifest.CoverScopeSmartMix, "drive-mix", 40, upload},
		{"an upload over a playlist's", manifest.CoverScopePlaylist, coverPlaylist, 40, upload},
		{"an upload where there was none", manifest.CoverScopePlaylist, coverPlaylist, 0, upload},
		{"a smart mix's copied over a playlist's", manifest.CoverScopePlaylist, coverPlaylist, 40,
			func(t *testing.T, srv *Server, _, id string) {
				srv.copySmartMixCoverToPlaylist(t.Context(), "christmas", id)
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, _, _ := newTestServer(t)
			storeCover(t, srv, manifest.CoverScopeSmartMix, "christmas", 60)
			old := ""
			if c.before > 0 {
				old = storeCover(t, srv, c.scope, c.key, c.before)
			}
			refuseCoverRows(t, srv)
			written := 0
			srv.deps.Manifest.SetAfterCoverWriteForTest(func() error { written++; return nil })
			c.change(t, srv, c.scope, c.key)
			if written != 1 {
				t.Fatalf("the change wrote %d files, want the one whose row is refused", written)
			}
			requireCover(t, srv, c.scope, c.key, old, old)
		})
	}
}

// cancelAtEnd is a request's body that cancels the request as its last byte is
// read.
type cancelAtEnd struct {
	r      *bytes.Reader
	cancel context.CancelFunc
}

func (b cancelAtEnd) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if b.r.Len() == 0 {
		b.cancel()
	}
	return n, err
}

// TestACoverIsLeftAloneOnceItsRequestIsOver: a request that has ended before its
// change begins, an upload's once its body has been read, changes neither the
// file nor the row, and is answered as a change that could not be made.
func TestACoverIsLeftAloneOnceItsRequestIsOver(t *testing.T) {
	for method, c := range map[string]struct{ scope, answer string }{
		"POST":   {manifest.CoverScopePlaylist, "500 could not write cover"},
		"DELETE": {manifest.CoverScopeSmartMix, "500 could not delete cover"},
	} {
		t.Run(method, func(t *testing.T) {
			srv, _, _ := newTestServer(t)
			old := storeCover(t, srv, c.scope, coverPlaylist, 40)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var body io.Reader
			if raw, _ := coverUpload(t, 50); method == "POST" {
				body = cancelAtEnd{bytes.NewReader(raw), cancel}
			} else {
				cancel()
			}
			if got := sendCover(ctx, srv, method, c.scope, coverPlaylist, body); got != c.answer || ctx.Err() == nil {
				t.Errorf("answered %s with the request's context %v, want %s and a request cancelled", got, ctx.Err(), c.answer)
			}
			requireCover(t, srv, c.scope, coverPlaylist, old, old)
		})
	}
}

// TestACoverWrittenAsItsRequestEndsIsRecorded: a request that ends once its
// cover's file is written has that cover, its file and its row.
func TestACoverWrittenAsItsRequestEndsIsRecorded(t *testing.T) {
	const scope, key = manifest.CoverScopePlaylist, coverPlaylist
	srv, _, _ := newTestServer(t)
	storeCover(t, srv, scope, key, 40)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	srv.deps.Manifest.SetAfterCoverWriteForTest(func() error { cancel(); return nil })
	body, hash := coverUpload(t, 50)
	if got := sendCover(ctx, srv, "POST", scope, key, bytes.NewReader(body)); got != "200" || ctx.Err() == nil {
		t.Errorf("answered %s with the request's context %v, want 200 and a request cancelled", got, ctx.Err())
	}
	requireCover(t, srv, scope, key, hash, hash)
}

// TestAChangeOfACoverWaitsForTheOneUnderWay parks an upload between its cover's
// file and its row and starts a second change that needs that cover, which waits
// and touches nothing. Once the upload is let go the second is made too, unless it
// is an upload or a delete whose request ended while it waited.
func TestAChangeOfACoverWaitsForTheOneUnderWay(t *testing.T) {
	const mix, list = manifest.CoverScopeSmartMix, manifest.CoverScopePlaylist
	keys := map[string]string{mix: "christmas", list: coverPlaylist}
	type change func(ctx context.Context, srv *Server, body []byte) string
	var upload change = func(ctx context.Context, srv *Server, body []byte) string {
		return sendCover(ctx, srv, "POST", list, keys[list], bytes.NewReader(body))
	}
	var remove change = func(ctx context.Context, srv *Server, _ []byte) string {
		return sendCover(ctx, srv, "DELETE", list, keys[list], nil)
	}
	var copyMix change = func(ctx context.Context, srv *Server, _ []byte) string {
		srv.copySmartMixCoverToPlaylist(ctx, keys[mix], keys[list])
		return "" // a copy that fails is a warning in the log
	}
	for _, c := range []struct {
		name, scope string // of the cover whose upload is parked
		second      change
		ends        bool   // the second's request, while it waits
		answer      string // the second's
		side        int    // of the playlist's picture in the end, 0 for none
	}{
		{"another upload", list, upload, false, "200", 60},
		{"another upload whose request ends", list, upload, true, "500 could not write cover", 50},
		{"a delete", list, remove, false, "204", 0},
		{"a delete whose request ends", list, remove, true, "500 could not delete cover", 50},
		{"a smart mix's copied over it as its request ends", list, copyMix, true, "", 60},
		{"a copy of it", mix, copyMix, false, "", 50},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, _, _ := newTestServer(t)
			before := map[string]string{mix: storeCover(t, srv, mix, keys[mix], 60), list: storeCover(t, srv, list, keys[list], 40)}
			first, hash := coverUpload(t, 50)
			second, _ := coverUpload(t, 60)
			want := ""
			if c.side > 0 {
				_, want = coverUpload(t, c.side)
			}

			parked, waits, held := make(chan struct{}), make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(held) })
			var writes atomic.Int32
			srv.deps.Manifest.SetAfterCoverWriteForTest(func() error {
				if writes.Add(1) == 1 {
					close(parked)
					<-held
				}
				return nil
			})
			srv.deps.Manifest.SetCoverLockWaitsForTest(sync.OnceFunc(func() { close(waits) }))
			start := func(change func()) <-chan struct{} {
				ended := make(chan struct{})
				go func() { defer close(ended); change() }()
				t.Cleanup(func() { release(); await(t, ended, "a change of the cover did not end") })
				return ended
			}

			ctx := t.Context()
			var firstGot, secondGot string
			uploaded := start(func() { firstGot = sendCover(ctx, srv, "POST", c.scope, keys[c.scope], bytes.NewReader(first)) })
			await(t, parked, "the upload did not write its file")
			secondCtx, end := context.WithCancel(ctx)
			defer end()
			changed := start(func() { secondGot = c.second(secondCtx, srv, second) })
			select {
			case <-waits:
			case <-changed:
				t.Error("the second change did not wait for the upload under way")
			case <-time.After(endpointsWaitBound):
				t.Fatalf("the second change neither waited nor ended within %v", endpointsWaitBound)
			}
			for scope, key := range keys {
				file := before[scope]
				if scope == c.scope {
					file = hash
				}
				requireCover(t, srv, scope, key, file, before[scope])
			}

			if c.ends {
				end()
			}
			release()
			await(t, uploaded, "the upload let go did not end")
			await(t, changed, "the second change did not end")
			if firstGot != "200" || secondGot != c.answer {
				t.Errorf("the upload let go was answered %q and the second change %q, want 200 and %q", firstGot, secondGot, c.answer)
			}
			requireCover(t, srv, list, keys[list], want, want)
		})
	}
}

// TestACoverThatCannotBeReadIsNotReplaced: a cover whose bytes could not be put
// back after a failure is not written over, though a rename would take its place;
// it can still be deleted, and a new one uploaded then. Its picture is answered 500.
func TestACoverThatCannotBeReadIsNotReplaced(t *testing.T) {
	const scope, key = manifest.CoverScopePlaylist, coverPlaylist
	const noAccess = "one this user may not read"
	for name, c := range map[string]struct {
		spoil, mend func(path string, size int64) error
	}{
		noAccess: {
			spoil: func(path string, _ int64) error { return os.Chmod(path, 0) },
			mend:  func(path string, _ int64) error { return os.Chmod(path, 0o600) },
		},
		"one of more than 16 MiB": {
			spoil: func(path string, _ int64) error { return os.Truncate(path, 16<<20+1) },
			mend:  os.Truncate,
		},
	} {
		t.Run(name, func(t *testing.T) {
			if name == noAccess && (runtime.GOOS == "windows" || os.Geteuid() == 0) {
				t.Skip("a file's mode keeps this user from reading nothing here")
			}
			srv, _, _ := newTestServer(t)
			old := storeCover(t, srv, scope, key, 40)
			path := manifest.PlaylistCoverPath(srv.deps.CfgHolder.Load().DataDir, scope, key, "jpg")
			fi, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := c.spoil(path, fi.Size()); err != nil {
				t.Fatal(err)
			}
			if w, _ := playerGet(t, srv, "/api/library/collection-cover/"+scope+"/"+key+"?v="+old); w.Code != http.StatusInternalServerError {
				t.Errorf("its picture was answered %d, want 500", w.Code)
			}
			body, _ := coverUpload(t, 50)
			if got := sendCover(t.Context(), srv, "POST", scope, key, bytes.NewReader(body)); got != "500 could not write cover" {
				t.Errorf("upload: %s, want 500 could not write cover", got)
			}
			if err := c.mend(path, fi.Size()); err != nil {
				t.Fatal(err)
			}
			requireCover(t, srv, scope, key, old, old)

			if err := c.spoil(path, fi.Size()); err != nil {
				t.Fatal(err)
			}
			if got := sendCover(t.Context(), srv, "DELETE", scope, key, nil); got != "204" {
				t.Errorf("delete: %s, want 204", got)
			}
			requireCover(t, srv, scope, key, "", "")
			storeCover(t, srv, scope, key, 50)
		})
	}
}

// TestACollectionSaysWhichPictureItsCoverIs (backlog B1844): a playlist and a smart
// mix, in their list and on their own page, give the hash of the picture that is
// their cover, which its address carries: another for another picture, the same for
// the same one again, and no such field where there is no cover.
func TestACollectionSaysWhichPictureItsCoverIs(t *testing.T) {
	const mix = "heavy-rotation"
	srv, _, _ := newTestServer(t)
	seedCollectionLibrary(t, srv.deps.Manifest)
	if err := srv.deps.Manifest.UpsertPlaylist(t.Context(), "dev-token",
		manifest.PlaylistRow{ID: coverPlaylist, Name: "Mixed", LastModifiedAt: 1},
		[]manifest.PlaylistItemRow{{Path: "A/Alpha/01.flac"}}); err != nil {
		t.Fatal(err)
	}
	if err := srv.deps.Manifest.ReplaceSmartPlaylists(t.Context(), []manifest.StoredSmartPlaylist{{
		Slug: mix, Kind: "heavyRotation", Title: "Heavy Rotation", ItemsJSON: []byte(`[{"path":"A/Alpha/01.flac"}]`),
	}}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ scope, route, key string }{
		{manifest.CoverScopePlaylist, "/api/player/playlists", coverPlaylist},
		{manifest.CoverScopeSmartMix, "/api/player/mixes", mix},
	} {
		for step, side := range []int{0, 40, 50, 50, 0} { // of the picture uploaded, 0 for its cover removed
			var want any // nil for no field
			if side > 0 {
				want = storeCover(t, srv, c.scope, c.key, side)
			} else if got := sendCover(t.Context(), srv, "DELETE", c.scope, c.key, nil); got != "204" {
				t.Fatalf("delete: %s, want 204", got)
			}
			_, list := playerGet(t, srv, c.route)
			_, page := playerGet(t, srv, c.route+"/"+c.key)
			rows, _ := list["collections"].([]any)
			for where, said := range map[string]any{"list": append(rows, nil)[0], "page": page["collection"]} {
				row, _ := said.(map[string]any)
				if got, there := row["coverVersion"]; row["id"] != c.key || got != want || there != (want != nil) {
					t.Errorf("step %d, the %s of %s %v: coverVersion %v (there: %v), want %v", step, where, c.scope, row["id"], got, there, want)
				}
			}
		}
	}
}

// TestACoverIsKeptForAYearOnlyAsThePictureItsAddressNames (backlog B1844): an answer
// may be kept for a year only where the address's v is the hash of the bytes it
// serves, the file's. A picture's that was replaced, an invented one and, while a new
// picture has its file and not yet its record, the record's are not kept at all: a
// day under another picture's address could bring the wrong one back once the old one
// is chosen again. An address with no v is kept a day. Without its file there is no
// cover.
func TestACoverIsKeptForAYearOnlyAsThePictureItsAddressNames(t *testing.T) {
	const scope, key = manifest.CoverScopeSmartMix, "drive-mix"
	const year, never, day = "private, max-age=31536000, immutable", "private, no-store", "private, max-age=86400"
	srv, _, _ := newTestServer(t)
	path := manifest.PlaylistCoverPath(srv.deps.CfgHolder.Load().DataDir, scope, key, "jpg")
	written := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)
	requireAnswers := func(when, picture string, kept map[string]string) {
		t.Helper()
		if err := os.Chtimes(path, written, written); err != nil {
			t.Fatal(err)
		}
		for v, cache := range kept {
			w, _ := playerGet(t, srv, "/api/library/collection-cover/"+scope+"/"+key+v)
			got := fmt.Sprintf("%d %x %s, %s, %s", w.Code, sha256.Sum256(w.Body.Bytes()), w.Header().Get("Content-Type"),
				w.Header().Get("Last-Modified"), w.Header().Get("Cache-Control"))
			if want := "200 " + picture + " image/jpeg, Fri, 02 Jan 2026 03:04:05 GMT, " + cache; got != want {
				t.Errorf("%s, asked with %.12q:\n got %s\nwant %s", when, v, got, want)
			}
		}
	}
	first := storeCover(t, srv, scope, key, 40)
	requireAnswers("one picture", first, map[string]string{"?v=" + first: year, "?v=invented": never, "": day})
	body, second := coverUpload(t, 50)
	srv.deps.Manifest.SetAfterCoverWriteForTest(func() error {
		requireCover(t, srv, scope, key, second, first)
		requireAnswers("its file replaced and its record not yet", second, map[string]string{"?v=" + first: never, "?v=" + second: year})
		return nil
	})
	if got := sendCover(t.Context(), srv, "POST", scope, key, bytes.NewReader(body)); got != "200" {
		t.Fatalf("upload: %s, want 200", got)
	}
	requireAnswers("another picture", second, map[string]string{"?v=" + first: never, "?v=" + second: year, "": day})
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if w, _ := playerGet(t, srv, "/api/library/collection-cover/"+scope+"/"+key+"?v="+second); w.Code != http.StatusNotFound {
		t.Errorf("its file gone: answered %d, want 404", w.Code)
	}
}
