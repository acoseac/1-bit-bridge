package admin

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/transcode"
)

func playerGet(t *testing.T, srv *Server, target string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.RemoteAddr = "127.0.0.1:54321"
	req.Host = testConsoleHost
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	var body map[string]any
	if strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		_ = json.Unmarshal(w.Body.Bytes(), &body)
	}
	return w, body
}

func seedPlayerLibrary(t *testing.T, st *manifest.Store) {
	t.Helper()
	ctx := t.Context()
	mk := func(path, title, album, albumArtist, codec string, rate float64, bits int, dsd bool, year int) *manifest.Track {
		tr := &manifest.Track{Path: path, Title: title, Album: album,
			AlbumArtist: albumArtist, Artist: albumArtist, Codec: codec,
			Size: 1000, ModTime: time.Unix(1, 0)}
		if rate > 0 {
			tr.SampleRate = &rate
		}
		if bits > 0 {
			b := bits
			tr.BitsPerSample = &b
		}
		if dsd {
			d := true
			tr.IsDSD = &d
		}
		if year > 0 {
			y := year
			tr.Year = &y
		}
		return tr
	}
	for _, tr := range []*manifest.Track{
		mk("Rock/Alpha/01.flac", "One", "Alpha", "The Aardvarks", "FLAC", 44100, 16, false, 2001),
		mk("Rock/Alpha/02.flac", "Two", "Alpha", "The Aardvarks", "FLAC", 44100, 16, false, 2001),
		mk("Jazz/Beta/01.flac", "Three", "Beta", "Zebra Trio", "FLAC", 96000, 24, false, 2019),
		mk("DSD/Gamma/01.dsf", "Four", "Gamma", "Mu Ensemble", "DSF", 0, 0, true, 0),
	} {
		if err := st.UpsertTrack(ctx, tr); err != nil {
			t.Fatal(err)
		}
	}
}

// TestPlayerAlbumsSortsAndFilters exercises the sort vocabulary and the
// quality filter against a seeded library.
func TestPlayerAlbumsSortsAndFilters(t *testing.T) {
	srv, cfg, _ := newTestServer(t)
	st := srv.deps.Manifest
	_ = cfg
	seedPlayerLibrary(t, st)

	w, body := playerGet(t, srv, "/api/player/albums?sort=artist")
	if w.Code != http.StatusOK {
		t.Fatalf("albums: status %d body %s", w.Code, w.Body.String())
	}
	albums, _ := body["albums"].([]any)
	if len(albums) != 3 {
		t.Fatalf("got %d albums, want 3: %s", len(albums), w.Body.String())
	}
	// "The Aardvarks" must file under A, so it leads the artist sort —
	// the article strip reaching all the way through to the wire.
	first, _ := albums[0].(map[string]any)
	if first["albumArtist"] != "The Aardvarks" {
		t.Errorf("artist sort leads with %v, want The Aardvarks (article-stripped to A)",
			first["albumArtist"])
	}

	_, body = playerGet(t, srv, "/api/player/albums?quality=hiresPCM")
	albums, _ = body["albums"].([]any)
	if len(albums) != 1 {
		t.Fatalf("hiresPCM filter got %d albums, want 1", len(albums))
	}

	// The any-DSD value is the only way the rate-less DSD rows are
	// selectable — they classify into none of iOS's three DSD tiers.
	_, body = playerGet(t, srv, "/api/player/albums?quality=dsd")
	albums, _ = body["albums"].([]any)
	if len(albums) != 1 {
		t.Fatalf("dsd filter got %d albums, want 1", len(albums))
	}

	w, _ = playerGet(t, srv, "/api/player/albums?quality=nonsense")
	if w.Code != http.StatusBadRequest {
		t.Errorf("unknown quality: status %d, want 400", w.Code)
	}
}

// TestPlayerAlbumsAnyPCMIsEveryAlbumWithATrackOfKnownPCM: quality=anyPCM, the
// app's raw value, lists every album holding a track that names a codec and
// is not DSD, lossless 48/16 and lossy among them, and a mixed album as
// quality=dsd does; an album whose one track names no codec and carries no DSD
// flag is under neither, so the two filters are not complements (backlog B1277).
func TestPlayerAlbumsAnyPCMIsEveryAlbumWithATrackOfKnownPCM(t *testing.T) {
	srv, _, _ := newTestServer(t)
	st := srv.deps.Manifest
	seedPlayerLibrary(t, st)
	hz := func(v float64) *float64 { return &v }
	bits := func(v int) *int { return &v }
	dsd := true
	// Zeta's track names no codec, as a routed m4a's row is stored.
	for _, tr := range []*manifest.Track{
		{Path: "PCM/Delta/01.flac", Title: "Five", Album: "Delta", Codec: "FLAC", SampleRate: hz(48000), BitsPerSample: bits(16)},
		{Path: "PCM/Epsilon/01.mp3", Title: "Six", Album: "Epsilon", Codec: "MP3", SampleRate: hz(44100)},
		{Path: "Upstream/Zeta/01.m4a", Title: "Seven", Album: "Zeta", SampleRate: hz(44100), BitsPerSample: bits(16)},
		{Path: "Mixed/Eta/01.flac", Title: "Eight", Album: "Eta", Codec: "FLAC", SampleRate: hz(44100), BitsPerSample: bits(16)},
		{Path: "Mixed/Eta/02.dsf", Title: "Nine", Album: "Eta", Codec: "DSF", IsDSD: &dsd},
	} {
		tr.AlbumArtist, tr.Artist, tr.Size, tr.ModTime = "Nu Quartet", "Nu Quartet", 1000, time.Unix(1, 0)
		if err := st.UpsertTrack(t.Context(), tr); err != nil {
			t.Fatal(err)
		}
	}
	// albums answers the albums a query lists, by title.
	albums := func(query string) map[string]map[string]any {
		t.Helper()
		w, body := playerGet(t, srv, "/api/player/albums"+query)
		if w.Code != http.StatusOK {
			t.Fatalf("albums%s: status %d body %s", query, w.Code, w.Body.String())
		}
		byTitle := map[string]map[string]any{}
		list, _ := body["albums"].([]any)
		for _, a := range list {
			m, _ := a.(map[string]any)
			title, _ := m["title"].(string)
			byTitle[title] = m
		}
		return byTitle
	}
	all := albums("")
	if len(all) != 7 {
		t.Fatalf("the library holds %v, want seven albums", slices.Sorted(maps.Keys(all)))
	}
	for _, p := range []struct{ title, quality string }{
		{"Delta", "unknown"}, {"Epsilon", "lossy"}, {"Zeta", "unknown"}, {"Eta", "dsdUnknownRate"},
	} {
		if got := all[p.title]["quality"]; got != p.quality {
			t.Fatalf("%s's quality is %v, want %s: the case would test another bucket", p.title, got, p.quality)
		}
	}
	if got, _ := all["Eta"]["qualities"].([]any); !slices.Equal(got, []any{"cdQuality", "dsdUnknownRate"}) {
		t.Fatalf("Eta's qualities are %v, want [cdQuality dsdUnknownRate]", got)
	}

	pcm := slices.Sorted(maps.Keys(albums("?quality=anyPCM")))
	if want := []string{"Alpha", "Beta", "Delta", "Epsilon", "Eta"}; !slices.Equal(pcm, want) {
		t.Errorf("quality=anyPCM lists %v, want %v", pcm, want)
	}
	anyDSD := slices.Sorted(maps.Keys(albums("?quality=dsd")))
	if want := []string{"Eta", "Gamma"}; !slices.Equal(anyDSD, want) {
		t.Errorf("quality=dsd lists %v, want %v", anyDSD, want)
	}
	var both []string
	for _, title := range pcm {
		if slices.Contains(anyDSD, title) {
			both = append(both, title)
		}
	}
	if !slices.Equal(both, []string{"Eta"}) || slices.Contains(pcm, "Zeta") || slices.Contains(anyDSD, "Zeta") {
		t.Errorf("Any PCM %v and Any DSD %v share %v: want Eta alone shared and Zeta in neither", pcm, anyDSD, both)
	}
}

// TestAnUnknownQualityIsStillRefused: a quality token is matched exactly, so a
// near miss of anyPCM is refused as any token the filter does not know is
// (backlog B1277).
func TestAnUnknownQualityIsStillRefused(t *testing.T) {
	srv, _, _ := newTestServer(t)
	seedPlayerLibrary(t, srv.deps.Manifest)
	for _, q := range []string{"pcm", "anypcm", "nonsense"} {
		if w, _ := playerGet(t, srv, "/api/player/albums?quality="+q); w.Code != http.StatusBadRequest {
			t.Errorf("quality=%s: status %d, want 400", q, w.Code)
		}
	}
}

// TestPlayerAlbumsPagingIsStable — an offset past the end is an empty
// page, not an error: a client racing a rebuild that shrank the library
// should see "no more", not a fault.
func TestPlayerAlbumsPagingIsStable(t *testing.T) {
	srv, cfg, _ := newTestServer(t)
	st := srv.deps.Manifest
	_ = cfg
	seedPlayerLibrary(t, st)

	_, body := playerGet(t, srv, "/api/player/albums?limit=2&offset=0")
	page1, _ := body["albums"].([]any)
	_, body = playerGet(t, srv, "/api/player/albums?limit=2&offset=2")
	page2, _ := body["albums"].([]any)
	if len(page1) != 2 || len(page2) != 1 {
		t.Fatalf("pages: %d + %d, want 2 + 1", len(page1), len(page2))
	}
	seen := map[string]bool{}
	for _, a := range append(page1, page2...) {
		m := a.(map[string]any)
		id := m["id"].(string)
		if seen[id] {
			t.Errorf("album %s appeared on both pages — paging is not stable", id)
		}
		seen[id] = true
	}

	w, body := playerGet(t, srv, "/api/player/albums?offset=999")
	if w.Code != http.StatusOK {
		t.Errorf("offset past the end: status %d, want 200", w.Code)
	}
	if albums, _ := body["albums"].([]any); len(albums) != 0 {
		t.Errorf("offset past the end returned %d albums, want 0", len(albums))
	}
}

func TestPlayerAlbumDetail(t *testing.T) {
	srv, cfg, _ := newTestServer(t)
	st := srv.deps.Manifest
	_ = cfg
	seedPlayerLibrary(t, st)

	_, body := playerGet(t, srv, "/api/player/albums?sort=artist")
	albums, _ := body["albums"].([]any)
	id := albums[0].(map[string]any)["id"].(string)

	w, detail := playerGet(t, srv, "/api/player/albums/"+id)
	if w.Code != http.StatusOK {
		t.Fatalf("detail: status %d body %s", w.Code, w.Body.String())
	}
	tracks, _ := detail["tracks"].([]any)
	if len(tracks) != 2 {
		t.Fatalf("got %d tracks, want 2", len(tracks))
	}
	tr := tracks[0].(map[string]any)
	play, _ := tr["play"].(map[string]any)
	if play["kind"] != playUniversal {
		t.Errorf("FLAC playability kind = %v, want %q", play["kind"], playUniversal)
	}
	if play["contentType"] != "audio/flac" {
		t.Errorf("FLAC contentType = %v, want audio/flac — audio/x-flac is the DLNA "+
			"spelling and browsers do not claim it", play["contentType"])
	}

	w, _ = playerGet(t, srv, "/api/player/albums/deadbeefdeadbeef")
	if w.Code != http.StatusNotFound {
		t.Errorf("unknown album: status %d, want 404", w.Code)
	}
	w, _ = playerGet(t, srv, "/api/player/albums/not-a-valid-id")
	if w.Code != http.StatusBadRequest {
		t.Errorf("malformed album id: status %d, want 400", w.Code)
	}
}

func TestPlayerDSDReportsUnplayable(t *testing.T) {
	srv, cfg, _ := newTestServer(t)
	st := srv.deps.Manifest
	_ = cfg
	seedPlayerLibrary(t, st)
	_, body := playerGet(t, srv, "/api/player/albums?quality=dsd")
	albums, _ := body["albums"].([]any)
	id := albums[0].(map[string]any)["id"].(string)
	_, detail := playerGet(t, srv, "/api/player/albums/"+id)
	tracks, _ := detail["tracks"].([]any)
	play := tracks[0].(map[string]any)["play"].(map[string]any)
	if play["kind"] != playNone {
		t.Errorf("DSD kind = %v, want %q — no browser decodes a 1-bit stream",
			play["kind"], playNone)
	}
	if play["downloadable"] != true {
		t.Error("an unplayable track must still be downloadable; that IS the affordance")
	}
	if play["contentType"] != "application/octet-stream" {
		t.Errorf("DSD contentType = %v — announcing audio/x-dsf would only invite an "+
			"engine to try", play["contentType"])
	}
}

func TestPlayerArtistsAndAxes(t *testing.T) {
	srv, cfg, _ := newTestServer(t)
	st := srv.deps.Manifest
	_ = cfg
	seedPlayerLibrary(t, st)

	w, body := playerGet(t, srv, "/api/player/artists")
	if w.Code != http.StatusOK {
		t.Fatalf("artists: status %d", w.Code)
	}
	artists, _ := body["artists"].([]any)
	if len(artists) != 3 {
		t.Fatalf("got %d artists, want 3", len(artists))
	}
	id := artists[0].(map[string]any)["id"].(string)
	w, detail := playerGet(t, srv, "/api/player/artists/"+id)
	if w.Code != http.StatusOK {
		t.Fatalf("artist detail: status %d", w.Code)
	}
	if albums, _ := detail["albums"].([]any); len(albums) == 0 {
		t.Error("artist detail returned no albums")
	}

	for _, path := range []string{"/api/player/genres", "/api/player/composers"} {
		w, _ := playerGet(t, srv, path)
		if w.Code != http.StatusOK {
			t.Errorf("GET %s: status %d", path, w.Code)
		}
	}
}

// TestPlayerAudioRejectsTraversal — the guard is ResolveChecked, not
// the path normaliser that runs before it, but neither may let one
// through.
func TestPlayerAudioRejectsTraversal(t *testing.T) {
	srv, _, _ := newTestServer(t)
	for _, bad := range []string{
		"../../etc/passwd", "/etc/passwd", "a/../../b", "..\\..\\windows",
		"", "a/../..",
	} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet,
			"/api/player/audio?path="+strings.ReplaceAll(bad, " ", "%20"), nil)
		req.RemoteAddr = "127.0.0.1:1"
		req.Host = testConsoleHost
		srv.Handler().ServeHTTP(w, req)
		if w.Code == http.StatusOK {
			t.Errorf("path %q was served — traversal guard failed", bad)
		}
	}
}

// TestPlayerAudioServesRangeAndBrowserMIME is the end-to-end pin for
// the byte route: a real file, a real Range request, the browser MIME.
func TestPlayerAudioServesRangeAndBrowserMIME(t *testing.T) {
	srv, cfg, _ := newTestServer(t)
	st := srv.deps.Manifest
	dir := cfg.LibraryRoots[0]
	rel := "Rock/Alpha/01.flac"
	abs := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	payload := strings.Repeat("A", 4096)
	if err := os.WriteFile(abs, []byte(payload), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertTrack(t.Context(), &manifest.Track{
		Path: rel, Title: "One", Album: "Alpha", AlbumArtist: "A", Codec: "FLAC",
		Size: int64(len(payload)), ModTime: time.Unix(1, 0),
	}); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/player/audio?path="+rel, nil)
	req.RemoteAddr = "127.0.0.1:1"
	req.Host = testConsoleHost
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("full GET: status %d body %s", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); ct != "audio/flac" {
		t.Errorf("Content-Type = %q, want audio/flac", ct)
	}
	if ar := w.Header().Get("Accept-Ranges"); ar != "bytes" {
		t.Errorf("Accept-Ranges = %q, want bytes", ar)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/player/audio?path="+rel, nil)
	req.Header.Set("Range", "bytes=100-199")
	req.RemoteAddr = "127.0.0.1:1"
	req.Host = testConsoleHost
	w = httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusPartialContent {
		t.Fatalf("ranged GET: status %d, want 206 — without it the browser cannot scrub", w.Code)
	}
	if got := w.Body.Len(); got != 100 {
		t.Errorf("ranged body = %d bytes, want 100", got)
	}
	if cr := w.Header().Get("Content-Range"); cr != "bytes 100-199/4096" {
		t.Errorf("Content-Range = %q", cr)
	}

	// <audio> probes with HEAD before it streams. Go's ServeMux matches
	// HEAD against the GET pattern, so this needs no separate route —
	// but it does need the handler to accept the method, which is what
	// this asserts.
	req = httptest.NewRequest(http.MethodHead, "/api/player/audio?path="+rel, nil)
	req.RemoteAddr = "127.0.0.1:1"
	req.Host = testConsoleHost
	w = httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Errorf("HEAD: status %d, want 200", w.Code)
	}
}

func TestPlayerDownloadSetsAttachment(t *testing.T) {
	srv, cfg, _ := newTestServer(t)
	st := srv.deps.Manifest
	dir := cfg.LibraryRoots[0]
	rel := "Rock/Ünïcödé Álbum/01 — Trëck.flac"
	abs := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertTrack(t.Context(), &manifest.Track{
		Path: rel, Title: "T", Size: 4, ModTime: time.Unix(1, 0),
	}); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/player/download?path="+
		strings.ReplaceAll(rel, " ", "%20"), nil)
	req.RemoteAddr = "127.0.0.1:1"
	req.Host = testConsoleHost
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("download: status %d body %s", w.Code, w.Body.String())
	}
	cd := w.Header().Get("Content-Disposition")
	if !strings.Contains(cd, "filename*=UTF-8''") {
		t.Errorf("Content-Disposition = %q — RFC 5987 filename* is not optional in a "+
			"library full of non-ASCII names", cd)
	}
	if strings.Count(cd, `"`) != 2 {
		t.Errorf("Content-Disposition = %q — the ASCII fallback must stay a well-formed "+
			"quoted-string", cd)
	}
}

// seedPlayerTrack writes a source file under the fixture's library root
// and upserts its manifest row, returning the relative path and the
// stat the variant rows have to agree with.
//
// Shared because the two variant tests below need the same four steps
// and got them by copy — which Sonar reads as duplication and a reader
// reads as two fixtures that might differ. The `info` return is the
// point: a variant row's SourceMTimeNS/SourceSize must match what is on
// disk or `variantFresh` refuses before any of this is reached, and
// deriving both from one stat is what makes that impossible to get
// subtly wrong in one copy.
func seedPlayerTrack(t *testing.T, cfg *config.Config, st *manifest.Store, rel, title string) (string, os.FileInfo) {
	t.Helper()
	abs := filepath.Join(cfg.LibraryRoots[0], rel)
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte("source"), 0o644); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertTrack(t.Context(), &manifest.Track{
		Path: rel, Title: title, Size: info.Size(), ModTime: info.ModTime(),
	}); err != nil {
		t.Fatal(err)
	}
	return abs, info
}

// TestPlayerAudioRefusesSidecarOutsideVariantsDir pins the containment
// check on the variant path.
//
// Not reachable from user input today — the sidecar path is
// server-authored and the request only selects a row by a validated
// (path, variantID) key — but the row is data, and data can come from a
// hand edit, a DB restored from a host with a different variants dir,
// or a future writer. The check is what makes "no caller can do that"
// independent of who the callers turn out to be.
func TestPlayerAudioRefusesSidecarOutsideVariantsDir(t *testing.T) {
	srv, cfg, _ := newTestServer(t)
	st := srv.deps.Manifest
	const rel = "Rock/Alpha/01.flac"
	_, info := seedPlayerTrack(t, cfg, st, rel, "One")

	// A sidecar that exists on disk but lives OUTSIDE the variants dir.
	outside := filepath.Join(t.TempDir(), "escaped.flac")
	// Distinctive content: "sidecar" would also match the legitimate
	// 410 body ("the variant row exists but its sidecar does not"), so
	// the first version of this assertion passed for the wrong reason.
	const leakCanary = "ESCAPED-SIDECAR-CANARY"
	if err := os.WriteFile(outside, []byte(leakCanary), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertVariant(t.Context(), manifest.VariantRow{
		SourcePath: rel, VariantID: "optimized-v2-44100-16", SidecarPath: outside,
		Format: "flac", SampleRate: 44100, BitsPerSample: 16, SizeBytes: 7,
		SourceMTimeNS: info.ModTime().UnixNano(), SourceSize: info.Size(),
	}); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet,
		"/api/player/audio?path="+rel+"&variant=optimized-v2-44100-16", nil)
	req.RemoteAddr = "127.0.0.1:1"
	req.Host = testConsoleHost
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code == http.StatusOK {
		t.Fatalf("served a sidecar from outside the variants dir (status %d, %d bytes)",
			w.Code, w.Body.Len())
	}
	if w.Code != http.StatusGone {
		t.Errorf("status = %d, want 410 — the variant contract is \"was here, fall back "+
			"to the source\"", w.Code)
	}
	if strings.Contains(w.Body.String(), leakCanary) {
		t.Error("the out-of-tree file's CONTENTS reached the client")
	}
}

// TestPlayerSearchIsTwoTier pins the shape: albums and artists from the
// cached catalog (matched on the folded sort key), tracks from FTS5.
func TestPlayerSearchIsTwoTier(t *testing.T) {
	srv, cfg, _ := newTestServer(t)
	st := srv.deps.Manifest
	_ = cfg
	seedPlayerLibrary(t, st)

	// "aardvarks" must find the album via the ARTICLE-STRIPPED key —
	// the seeded artist is "The Aardvarks", so a display-name substring
	// match on "aardvarks" would work but a naive prefix match on the
	// display name would not.
	w, body := playerGet(t, srv, "/api/player/search?q=aardvarks")
	if w.Code != http.StatusOK {
		t.Fatalf("search: status %d body %s", w.Code, w.Body.String())
	}
	albums, _ := body["albums"].([]any)
	artists, _ := body["artists"].([]any)
	if len(albums) == 0 {
		t.Errorf("no album hits for 'aardvarks': %s", w.Body.String())
	}
	if len(artists) == 0 {
		t.Errorf("no artist hits for 'aardvarks': %s", w.Body.String())
	}

	// A one-character query is refused before any work happens.
	_, short := playerGet(t, srv, "/api/player/search?q=a")
	for _, k := range []string{"albums", "artists", "tracks"} {
		if v, _ := short[k].([]any); len(v) != 0 {
			t.Errorf("single-character query returned %d %s", len(v), k)
		}
	}

	// Empty arrays, never null — the client iterates them directly.
	raw := w.Body.String()
	for _, k := range []string{`"albums":`, `"artists":`, `"tracks":`} {
		if strings.Contains(raw, k+"null") {
			t.Errorf("%s serialised as null; the client iterates these", k)
		}
	}
}

// TestPlayerSearchTrackHitsCarryTheirAlbum — a track hit links to its
// album, because that is where it can actually be played.
func TestPlayerSearchTrackHitsCarryTheirAlbum(t *testing.T) {
	srv, _, _ := newTestServer(t)
	seedPlayerLibrary(t, srv.deps.Manifest)

	_, body := playerGet(t, srv, "/api/player/search?q=three")
	tracks, _ := body["tracks"].([]any)
	if len(tracks) == 0 {
		// FTS5 may be absent in this build; that is a supported state
		// and the response says so rather than implying no matches.
		if avail, _ := body["tracksAvailable"].(bool); avail {
			t.Fatalf("FTS5 is available but 'three' matched no tracks: %s", body)
		}
		t.Skip("FTS5 unavailable in this build")
	}
	first, _ := tracks[0].(map[string]any)
	if first["albumId"] == nil || first["albumId"] == "" {
		t.Errorf("track hit carries no albumId, so it cannot link anywhere playable: %v", first)
	}
}

// TestASongTheSearchFoundIsARowLikeAnyOther: a song hit carries every field the
// Favorites page's row of it does, under the same names, beside those it always
// had, which keep their values and the search's order. A song the library serves
// no row of, as the copy left out as a duplicate, has what it had and no more.
func TestASongTheSearchFoundIsARowLikeAnyOther(t *testing.T) {
	srv, _, _ := newControlTestServer(t) // the bridge's player runs, so a row says how it plays there
	ctx, st := t.Context(), srv.deps.Manifest
	seedCollectionLibrary(t, st)
	seedTracks(t, st, fixtureTrack("F/Foxtrot/01.flac", "", "Foxtrot", 96000, 24))
	const left = "C/Charlie/01.flac"
	if _, err := libraryDB(t, srv).ExecContext(ctx, `UPDATE tracks SET dupe_suppressed = 1 WHERE path = ?`, left); err != nil {
		t.Fatal(err)
	}
	hits, err := st.SearchTracks(ctx, "Artist", 12)
	if err != nil || len(hits) != 7 {
		t.Fatalf("premise: the search finds the library's seven songs, not %d (%v)", len(hits), err)
	}
	hearts := make([]manifest.FavoriteTrackRow, len(hits))
	for i, h := range hits {
		hearts[i] = manifest.FavoriteTrackRow{Path: h.Path, FavoritedAt: int64(i + 1)}
	}
	seedFavorites(t, st, hearts, nil)
	_, favorites := playerGet(t, srv, "/api/player/favorites")
	rows := map[string]map[string]any{}
	for _, row := range favorites["tracks"].([]any) {
		row := row.(map[string]any)
		rows[row["path"].(string)] = row
	}
	if len(rows) != 6 || rows[left] != nil || rows["A/Alpha/01.flac"]["bridge"] == nil {
		t.Fatalf("premise: the Favorites page lists the six songs served, each with the bridge's way: %v", rows)
	}

	w, body := playerGet(t, srv, "/api/player/search?q=Artist")
	found, _ := body["tracks"].([]any)
	if w.Code != http.StatusOK || body["tracksAvailable"] != true || len(found) != len(hits) {
		t.Fatalf("= %d %s, want the %d songs", w.Code, w.Body, len(hits))
	}
	for i, h := range hits {
		got := found[i].(map[string]any)
		want := map[string]any{}
		maps.Copy(want, rows[h.Path])
		maps.Copy(want, map[string]any{"path": h.Path, "title": h.Title, "artist": h.Artist, "album": h.Album, "favorite": true})
		if id, there := catalogFor(t, srv).AlbumIDForPath(h.Path); there != (h.Path != left) {
			t.Fatalf("premise: %s stands in an album: %v", h.Path, there)
		} else if there {
			want["albumId"] = id
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("hit %d, %s:\n got %v\nwant %v", i, h.Path, got, want)
		}
	}
}

// TestASearchWhoseRowsCannotBeReadKeepsItsHits: every song the search found is
// there, in its order, with what the index says of it, as before they were rows,
// and the log says why there is no more.
func TestASearchWhoseRowsCannotBeReadKeepsItsHits(t *testing.T) {
	srv, _, _ := newTestServer(t)
	seedCollectionLibrary(t, srv.deps.Manifest)
	search := func() (hits []map[string]any) {
		t.Helper()
		w, body := playerGet(t, srv, "/api/player/search?q=Artist")
		if w.Code != http.StatusOK || body["tracksAvailable"] != true {
			t.Fatalf("= %d %s", w.Code, w.Body)
		}
		for _, hit := range body["tracks"].([]any) {
			hits = append(hits, hit.(map[string]any))
		}
		return hits
	}
	want := search()
	for _, hit := range want {
		if hit["play"] == nil || hit["albumId"] == nil {
			t.Fatalf("premise: each hit is a row, of an album: %v", hit)
		}
		maps.DeleteFunc(hit, func(field string, _ any) bool {
			return !slices.Contains([]string{"path", "title", "artist", "album", "albumId"}, field)
		})
	}
	// The rows join this table, and neither the index nor the catalog, made by now, reads it.
	if _, err := libraryDB(t, srv).ExecContext(t.Context(), `ALTER TABLE upnp_track_routing RENAME TO gone`); err != nil {
		t.Fatal(err)
	}
	logs := loggingtest.Record(t)
	if got := search(); len(got) == 0 || !reflect.DeepEqual(got, want) {
		t.Errorf("with no rows to read:\n got %v\nwant %v", got, want)
	}
	if len(logs.Carrying("player search: the songs' rows")) == 0 {
		t.Error("the log doesn't say that the rows cannot be read")
	}
}

// TestPlayerAudioAdoptsARelocatedSidecar — the console half of the
// 2026-09-20 relocation story.
//
// A recorded `sidecar_path` is a CLAIM about where the file was, never
// proof that it is gone: move the variants directory and every row reads
// ENOENT while every rendition sits, byte-identical, at its canonical
// place under the current one. `/v1/download` resolves that through
// cmd/bridge's variantStoreAdapter, but this handler holds the raw store,
// so the probe never reached it — and the console is exactly where an
// operator goes to find out whether the move worked. The background
// VariantWatcher heals the rows on its own cadence: an hour by default,
// never if the operator set the interval to 0.
func TestPlayerAudioAdoptsARelocatedSidecar(t *testing.T) {
	srv, cfg, _ := newTestServer(t)
	st := srv.deps.Manifest
	const rel = "Rock/Alpha/01.flac"
	_, info := seedPlayerTrack(t, cfg, st, rel, "One")

	const variantID = "optimized-v2-44100-16"
	const body = "RENDITION-BYTES"
	live := cfg.Upscale.EffectiveVariantsDir(cfg.DataDir)
	canonical := transcode.VariantSidecarPath(live, rel, variantID)
	if err := os.MkdirAll(filepath.Dir(canonical), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(canonical, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	// The row records a variants dir that does not exist on this host —
	// what a moved directory, or a database carried to a new machine,
	// leaves behind.
	recorded := transcode.VariantSidecarPath(filepath.Join(t.TempDir(), "mnt", "old"), rel, variantID)
	if err := st.UpsertVariant(t.Context(), manifest.VariantRow{
		SourcePath: rel, VariantID: variantID, SidecarPath: recorded,
		Format: "flac", SampleRate: 44100, BitsPerSample: 16, SizeBytes: int64(len(body)),
		SourceMTimeNS: info.ModTime().UnixNano(), SourceSize: info.Size(),
	}); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet,
		"/api/player/audio?path="+rel+"&variant="+variantID, nil)
	req.RemoteAddr = "127.0.0.1:1"
	req.Host = testConsoleHost
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d (%s), want 200 — the rendition is on disk at %s",
			w.Code, strings.TrimSpace(w.Body.String()), canonical)
	}
	if got := w.Body.String(); got != body {
		t.Errorf("served %q, want the relocated sidecar's %q", got, body)
	}
	row, err := st.GetVariant(t.Context(), rel, variantID)
	if err != nil || row == nil || row.SidecarPath != canonical {
		t.Errorf("row after the request = %+v (err %v), want sidecar_path adopted to %s",
			row, err, canonical)
	}

	// A partial copy at the canonical place is NOT adopted and NOT
	// served: half a rendition is worse than the 410 the client already
	// falls back from.
	if err := st.UpdateVariantSidecarPath(t.Context(), rel, variantID, canonical, recorded); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(canonical, []byte("part"), 0o644); err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet,
		"/api/player/audio?path="+rel+"&variant="+variantID, nil)
	req.RemoteAddr = "127.0.0.1:1"
	req.Host = testConsoleHost
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusGone {
		t.Errorf("status over a partial copy = %d, want 410", w.Code)
	}
	if row, _ := st.GetVariant(t.Context(), rel, variantID); row == nil || row.SidecarPath != recorded {
		t.Errorf("a partial copy must leave the row as recorded, got %+v", row)
	}
}
