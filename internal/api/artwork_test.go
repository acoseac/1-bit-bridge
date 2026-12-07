package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/enrich"
	"github.com/acoseac/1-bit-bridge/internal/enrichgate"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// faultyDeferred is the production provider whose deferred-portrait probe
// fails while fail is set.
type faultyDeferred struct {
	*manifest.Provider
	fail *atomic.Bool
}

func (f faultyDeferred) ArtistMBIDPortraitDeferred(ctx context.Context, mbid string) (bool, error) {
	if f.fail.Load() {
		return false, errors.New("database is locked")
	}
	return f.Provider.ArtistMBIDPortraitDeferred(ctx, mbid)
}

// portraitEntries put at a portrait's path an entry that is no regular file, saying whether the
// route answers it as a fault, not as the miss no file is; a Unix host adds its own (files_not_a_file_test.go).
var portraitEntries = map[string]func(t *testing.T, path string) (fault bool, err error){"a directory": func(_ *testing.T, p string) (bool, error) { return false, os.Mkdir(p, 0o700) }}

// TestArtistImageWhilePortraitDeferred: a completed artist one of whose rows
// keeps the portrait lookup the Deezer switch refused is 202 pending, with
// Retry-After 30, while both switches are on and its name has failed fewer
// than five times in a row, through four failed lookups and a reopen of the
// store, and the 404 no_image with none at the fifth or with either switch
// off; the portrait once written is the JPEG. A name Deezer answered with no
// match is no_image; an unknown artist not_found; a row still waiting for the
// enricher pending with Deezer off; a probe that faults pending; an album
// cover's miss as before; at the portrait's path, an entry that is no regular file as none, a link to itself 500 (backlog B761).
func TestArtistImageWhilePortraitDeferred(t *testing.T) {
	ctx := context.Background()
	const (
		deferred = "dddddddd-1111-4111-8111-111111111111"
		answered = "dddddddd-2222-4222-8222-222222222222"
		waiting  = "dddddddd-3333-4333-8333-333333333333"
		cover    = "dddddddd-4444-4444-8444-444444444444"
	)
	dir := t.TempDir()
	lib, artDir, dbPath := filepath.Join(dir, "Music"), filepath.Join(dir, "artwork"), filepath.Join(dir, "bridge.db")
	for _, d := range []string{lib, artDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	store, err := manifest.OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	for _, row := range []struct {
		path, artist, cover string
		claim, stamp        bool
	}{
		{"A/1.flac", deferred, "", false, true}, {"A/2.flac", deferred, "", true, true},
		{"B/1.flac", answered, "", true, true}, {"C/1.flac", waiting, "", false, false}, {"D/1.flac", "", cover, false, true},
	} {
		tr := manifest.Track{Path: row.path, Size: 1, ModTime: time.Now(), Artist: "A", Album: "Album", ArtistMBID: row.artist, ArtworkMBID: row.cover}
		if err := store.UpsertTrack(ctx, &tr); err != nil {
			t.Fatal(err)
		}
		if row.claim {
			tr.DeferPortrait(row.artist, manifest.PortraitName{Name: "A", Key: "a"})
		}
		if row.stamp {
			if err := store.MarkEnriched(ctx, &tr); err != nil {
				t.Fatal(err)
			}
		}
	}
	tokens, err := auth.OpenStore(filepath.Join(dir, "tokens.json"))
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := tokens.Mint("phone")
	if err != nil {
		t.Fatal(err)
	}
	var enrichOn, deezerOn, fault atomic.Bool
	enrichOn.Store(true)
	deezerOn.Store(true)
	var hs *httptest.Server
	serve := func() {
		provider := manifest.NewProvider(store, manifest.NewScanner([]string{lib}, store, artDir))
		srv := New(&config.Config{LibraryRoots: []string{lib}, ListenAddress: ":7788", LibraryName: "T"}, tokens, provider, "fp").
			WithArtworkDirs(fakeArtworkDirs{dir: artDir}).WithMBIDProbe(faultyDeferred{provider, &fault}).
			WithEnrichmentEnabled(enrichOn.Load).WithDeezerEnabled(deezerOn.Load)
		hs = httptest.NewServer(srv.Handler())
		t.Cleanup(hs.Close)
	}
	serve()
	ask := func(path string) (int, string, []byte) {
		t.Helper()
		resp := authedGET(t, hs.URL+path, token)
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		var e ErrorResponse
		_ = json.Unmarshal(body, &e)
		if (resp.Header.Get("Retry-After") == "30") != (resp.StatusCode == http.StatusAccepted) {
			t.Errorf("GET %s = %d with Retry-After %q", path, resp.StatusCode, resp.Header.Get("Retry-After"))
		}
		return resp.StatusCode, e.Error, body
	}
	image := "/v1/artist-image/" + deferred
	if status, code, _ := ask(image); status != http.StatusAccepted {
		t.Fatalf("artist-image returned %d %s, want 202 pending", status, code)
	}
	want := func(what, path string, status int, code string) {
		t.Helper()
		if s, c, _ := ask(path); s != status || c != code {
			t.Errorf("%s: GET %s = %d %s, want %d %s", what, path, s, c, status, code)
		}
	}
	enrichOn.Store(false)
	want("enrichment off", image, http.StatusNotFound, "no_image")
	enrichOn.Store(true)
	deezerOn.Store(false)
	want("Deezer off", image, http.StatusNotFound, "no_image")
	want("ordinary pending with Deezer off", "/v1/artist-image/"+waiting, http.StatusAccepted, "pending")
	deezerOn.Store(true)
	fault.Store(true)
	want("a probe fault", image, http.StatusAccepted, "pending")
	fault.Store(false)
	want("an unknown artist", "/v1/artist-image/dddddddd-9999-4999-8999-999999999999", http.StatusNotFound, "not_found")
	want("an album cover's miss", "/v1/artwork/"+cover, http.StatusNotFound, "no_image")
	at := time.Now()
	if err := store.RecordPortraitAnswer(ctx, answered, "a", false, at); err != nil {
		t.Fatal(err)
	}
	want("a clean miss", "/v1/artist-image/"+answered, http.StatusNotFound, "no_image")
	portrait := enrich.ArtistImagePath(artDir, deferred)
	for failure := 1; failure <= 5; failure++ {
		at = at.Add(7 * time.Hour)
		if _, err := store.RecordPortraitFailure(ctx, deferred, "a", at, false); err != nil {
			t.Fatal(err)
		}
		if failure == 3 {
			hs.Close()
			_ = store.Close()
			if store, err = manifest.OpenStore(dbPath); err != nil {
				t.Fatal(err)
			}
			serve()
		}
		if failure < 5 {
			want(fmt.Sprintf("wait %d", failure), image, http.StatusAccepted, "pending")
		}
		for entry, plant := range portraitEntries { // a fault, and only a fault, stats as ELOOP
			fault, err := plant(t, portrait)
			_, serr := os.Stat(portrait)
			s, c, _ := ask(image)
			err = errors.Join(err, os.Remove(portrait))
			if s0, c0, _ := ask(image); err != nil || fault != errors.Is(serr, syscall.ELOOP) ||
				fault != (s == http.StatusInternalServerError && c == "internal") || !fault && (s != s0 || c != c0) {
				t.Errorf("failure %d, %s at the portrait's path (%v, stat %v): %d %s; want 500 internal for a fault (%v), else %d %s as for none", failure, entry, err, serr, s, c, fault, s0, c0)
			}
		}
	}
	want("the fifth failure", image, http.StatusNotFound, "no_image")
	jpeg := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0xB7, 0x61}
	if err := os.WriteFile(enrich.ArtistImagePath(artDir, deferred), jpeg, 0o644); err != nil {
		t.Fatal(err)
	}
	enrichOn.Store(false)
	deezerOn.Store(false)
	if status, _, body := ask(image); status != http.StatusOK || !bytes.Equal(body, jpeg) {
		t.Errorf("the portrait once fetched: %d %q, want 200 and its bytes, whatever the switches", status, body)
	}
}

// TestPortraitMixedFailures: one count of failures in a row for each artist
// and name, whatever each failure is, through the enricher's lookups and the
// route: four 503s then a body that is no image end the name at the fifth;
// four such bodies then a 503 leave it five failures in and due later; five
// 503s leave it so too, and its sixth lookup, after a restart, fetches the
// portrait. An artist's miss is 202 pending with Retry-After while a name of
// its has failed fewer than five times, and no_image with no Retry-After once
// none has (backlog B761).
func TestPortraitMixedFailures(t *testing.T) {
	ctx := context.Background()
	jpeg := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0xB7, 0x61}
	const (
		ended   = "dddddddd-6666-4666-8666-666666666666"
		later   = "dddddddd-7777-4777-8777-777777777777"
		fetched = "dddddddd-8888-4888-8888-888888888888"
		paired  = "dddddddd-9999-4999-8999-999999999999"
	)
	var mu sync.Mutex
	script := map[string][]string{"ended": {"busy", "busy", "busy", "busy", "html"}, "later": {"html", "html", "html", "html", "busy", "jpeg"},
		"fetched": {"busy", "busy", "busy", "busy", "busy", "jpeg"}, "first": {"busy"}, "second": {"busy"}}
	searches, images := map[string]int{}, map[string]int{}
	dz := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		name := r.URL.Query().Get("q")
		if r.URL.Path == "/pic" {
			images[name]++
			if r.URL.Query().Get("b") == "jpeg" {
				_, _ = w.Write(jpeg)
			} else {
				_, _ = io.WriteString(w, "<html>no picture</html>")
			}
			return
		}
		searches[name]++
		how := script[name][0]
		if len(script[name]) > 1 {
			script[name] = script[name][1:]
		}
		if how == "busy" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintf(w, `{"data":[{"id":1,"name":%q,"picture_xl":"http://%s/pic?q=%s&b=%s"}]}`, name, r.Host, name, how)
	}))
	t.Cleanup(dz.Close)
	dir := t.TempDir()
	artDir, dbPath := filepath.Join(dir, "artwork"), filepath.Join(dir, "bridge.db")
	if err := os.MkdirAll(artDir, 0o755); err != nil {
		t.Fatal(err)
	}
	var now atomic.Int64
	now.Store(time.Now().UnixNano())
	clock := func() time.Time { return time.Unix(0, now.Load()) }
	tokens, err := auth.OpenStore(filepath.Join(dir, "tokens.json"))
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := tokens.Mint("phone")
	if err != nil {
		t.Fatal(err)
	}
	on := func() bool { return true }
	var store *manifest.Store
	var e *enrich.Enricher
	var hs *httptest.Server
	open := func() {
		s, err := manifest.OpenStoreWithClockForTest(dbPath, clock)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		dc := enrich.NewDeezerClient(dz.URL, "t", nil, enrichgate.Deezer(on, on))
		dc.SetAllowedImageHostsForTest([]string{"127.0.0.1"})
		e = enrich.NewEnricher(s, nil, nil, dc, artDir)
		e.DeezerMinInterval = 0
		e.SetClockForTest(clock)
		provider := manifest.NewProvider(s, manifest.NewScanner([]string{dir}, s, artDir))
		h := httptest.NewServer(New(&config.Config{LibraryRoots: []string{dir}, ListenAddress: ":7788", LibraryName: "T"}, tokens, provider, "fp").
			WithArtworkDirs(fakeArtworkDirs{dir: artDir}).WithMBIDProbe(provider).WithEnrichmentEnabled(on).WithDeezerEnabled(on).Handler())
		t.Cleanup(h.Close)
		store, hs = s, h
	}
	open()
	bind := func(path, mbid, name string) {
		tr := manifest.Track{Path: path, Size: 1, ModTime: time.Unix(1_700_000_000, 0), Artist: "A", ArtistMBID: mbid}
		if err := store.UpsertTrack(ctx, &tr); err != nil {
			t.Fatal(err)
		}
		tr.DeferPortrait(mbid, manifest.PortraitName{Name: name, Key: name})
		if err := store.MarkEnriched(ctx, &tr); err != nil {
			t.Fatal(err)
		}
	}
	want := func(what, mbid string, status int, code string) {
		t.Helper()
		resp := authedGET(t, hs.URL+"/v1/artist-image/"+mbid, token)
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		var er ErrorResponse
		_ = json.Unmarshal(body, &er)
		retry := map[bool]string{true: "30"}[status == http.StatusAccepted]
		if resp.StatusCode != status || resp.Header.Get("Retry-After") != retry || (status == http.StatusOK) != bytes.Equal(body, jpeg) ||
			status != http.StatusOK && er.Error != code {
			t.Errorf("%s: GET %s = %d %q, Retry-After %q; want %d %s, Retry-After %q", what, mbid, resp.StatusCode, body,
				resp.Header.Get("Retry-After"), status, code, retry)
		}
	}
	turn := func() {
		now.Add(int64(7 * time.Hour))
		e.TurnForTest(ctx)
	}
	for _, b := range [][2]string{{ended, "ended"}, {later, "later"}, {fetched, "fetched"}, {paired, "first"}} {
		bind(b[1]+"/1.flac", b[0], b[1])
	}
	for wait := 1; wait <= 4; wait++ {
		turn()
		for _, mbid := range []string{ended, later, fetched, paired} {
			want(fmt.Sprintf("wait %d", wait), mbid, http.StatusAccepted, "pending")
		}
	}
	turn()
	want("four 503s then no image", ended, http.StatusNotFound, "no_image")
	want("four bodies that are no image then a 503", later, http.StatusNotFound, "no_image")
	want("five 503s alone", fetched, http.StatusNotFound, "no_image")
	bind("second/1.flac", paired, "second")
	want("five 503s on one name while the other has none", paired, http.StatusAccepted, "pending")
	for _, c := range []struct {
		mbid, key string
		ends      bool
	}{{ended, "ended", true}, {later, "later", false}, {fetched, "fetched", false}} {
		if a, err := store.PortraitAttemptOf(ctx, c.mbid, c.key); err != nil || a.Failures != 5 || a.Terminal != c.ends || !c.ends && !a.NextAt.After(clock()) {
			t.Errorf("%s at its fifth failure: %+v (err %v), want ended %v, else due later", c.key, a, err, c.ends)
		}
	}
	hs.Close()
	_ = store.Close()
	open()
	turn()
	want("the sixth lookup of five 503s, after a restart", fetched, http.StatusOK, "")
	want("the sixth lookup of a name due later", later, http.StatusOK, "")
	want("an ended name", ended, http.StatusNotFound, "no_image")
	want("one name at six, the other at one", paired, http.StatusAccepted, "pending")
	mu.Lock()
	counts := fmt.Sprint(searches["ended"], images["ended"], searches["later"], images["later"], searches["fetched"], images["fetched"])
	mu.Unlock()
	if counts != "5 1 6 5 6 1" {
		t.Errorf("searches and pictures (ended, later, fetched): %s, want 5 1 6 5 6 1", counts)
	}
	for range 4 {
		turn()
	}
	want("five 503s on both names", paired, http.StatusNotFound, "no_image")
}

// decodeErrorCode reads the stable machine-readable `error` field off a
// JSON error body. The status alone doesn't discriminate the two 404s
// (`not_found` vs the terminal `no_image`), and that distinction is the
// whole contract under test.
func decodeErrorCode(t *testing.T, resp *http.Response) string {
	t.Helper()
	var e ErrorResponse
	if err := json.NewDecoder(resp.Body).Decode(&e); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	return e.Error
}

type fakeArtworkDirs struct{ dir string }

func (f fakeArtworkDirs) ArtworkCacheDir() string { return f.dir }

// artworkFixture lays down a dummy JPEG in the expected cache location
// (<artDir>/<mbid>-<size>.jpg) and returns server + token + mbid.
func artworkFixture(t *testing.T, present bool) (*httptest.Server, string, string, string) {
	t.Helper()
	dir := t.TempDir()
	artDir := filepath.Join(dir, "artwork")
	mbid := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	if present {
		os.MkdirAll(artDir, 0o755)
		os.WriteFile(filepath.Join(artDir, mbid+"-500.jpg"), []byte{0xFF, 0xD8, 0xFF, 0xE0}, 0o644)
	}
	cfg := &config.Config{LibraryRoots: []string{dir}, ListenAddress: ":7788", LibraryName: "T"}
	store, _ := auth.OpenStore(filepath.Join(dir, "tokens.json"))
	raw, _, _ := store.Mint("probe")

	srv := New(cfg, store, nil, "fp").WithArtworkDirs(fakeArtworkDirs{dir: artDir})
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)
	return hs, raw, mbid, artDir
}

func authedGET(t *testing.T, url, token string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestArtworkReturnsCachedJPEG(t *testing.T) {
	hs, tok, mbid, _ := artworkFixture(t, true)
	resp := authedGET(t, hs.URL+"/v1/artwork/"+mbid+"?size=500", tok)
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "image/jpeg" {
		t.Errorf("content-type = %q", ct)
	}
	body, _ := io.ReadAll(resp.Body)
	if len(body) == 0 || body[0] != 0xFF {
		t.Errorf("body looks wrong: %x", body[:min(len(body), 8)])
	}
}

func TestArtworkDefaultSizeIs500(t *testing.T) {
	hs, tok, mbid, _ := artworkFixture(t, true)
	resp := authedGET(t, hs.URL+"/v1/artwork/"+mbid, tok) // no size param
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("status = %d (default size should be 500)", resp.StatusCode)
	}
}

func TestArtworkReturns404IfNotCached(t *testing.T) {
	hs, tok, mbid, _ := artworkFixture(t, false)
	resp := authedGET(t, hs.URL+"/v1/artwork/"+mbid, tok)
	defer resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Errorf("status = %d, want 404", resp.StatusCode)
	}
}

func TestArtworkRejectsBadMBID(t *testing.T) {
	hs, tok, _, _ := artworkFixture(t, true)
	// 64-char lowercase hex, used as the "valid" baseline that the
	// negative variants are derived from.
	const validHex64 = "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"
	for _, bad := range []string{
		"not-a-uuid",
		"../../etc/passwd",
		"12345678-1234-1234-1234",
		// local- branch negatives: the regex's local- arm requires
		// exactly 64 lowercase hex chars, nothing more, nothing less.
		"local-",                         // empty hash
		"local-" + validHex64[:63],       // 63 chars (one short)
		"local-" + validHex64 + "0",      // 65 chars (one too many)
		"local-" + validHex64[:63] + "Z", // non-hex char in hash
		"LOCAL-" + validHex64,            // uppercase prefix is rejected
		"local-" + "ABCDEF0123456789ABCDEF0123456789ABCDEF0123456789ABCDEF0123456789AB"[:64], // uppercase hex
	} {
		resp := authedGET(t, hs.URL+"/v1/artwork/"+url.PathEscape(bad), tok)
		if resp.StatusCode != 400 && resp.StatusCode != 404 {
			// 404 is also acceptable if the router doesn't dispatch to
			// our handler for paths it considers malformed; 400 is the
			// expected path when our own validator runs.
			t.Errorf("bad mbid %q: status = %d, want 400 or 404", bad, resp.StatusCode)
		}
		resp.Body.Close()
	}
}

// TestArtworkAcceptsLocalHashMBID verifies the relaxed regex accepts
// the local-<sha256> sentinel and serves the corresponding cache file.
// Pre-stages <artDir>/local-<hash>-500.jpg exactly the way the scanner
// would have written it; asserts 200 + bytes round-trip + image/jpeg.
func TestArtworkAcceptsLocalHashMBID(t *testing.T) {
	dir := t.TempDir()
	artDir := filepath.Join(dir, "artwork")
	const hash = "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"
	mbid := "local-" + hash
	if err := os.MkdirAll(artDir, 0o755); err != nil {
		t.Fatal(err)
	}
	want := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10}
	if err := os.WriteFile(filepath.Join(artDir, mbid+"-500.jpg"), want, 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{LibraryRoots: []string{dir}, ListenAddress: ":7788", LibraryName: "T"}
	store, _ := auth.OpenStore(filepath.Join(dir, "tokens.json"))
	raw, _, _ := store.Mint("probe")
	srv := New(cfg, store, nil, "fp").WithArtworkDirs(fakeArtworkDirs{dir: artDir})
	hs := httptest.NewServer(srv.Handler())
	defer hs.Close()

	resp := authedGET(t, hs.URL+"/v1/artwork/"+mbid, raw)
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "image/jpeg" {
		t.Errorf("content-type = %q, want image/jpeg", ct)
	}
	got, _ := io.ReadAll(resp.Body)
	if string(got) != string(want) {
		t.Errorf("body bytes mismatch: got %x, want %x", got, want)
	}
}

func TestArtworkRejectsUnsupportedSize(t *testing.T) {
	hs, tok, mbid, _ := artworkFixture(t, true)
	resp := authedGET(t, hs.URL+"/v1/artwork/"+mbid+"?size=42", tok)
	defer resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Errorf("status = %d, want 400 for bad size", resp.StatusCode)
	}
}

func TestArtworkRequiresAuth(t *testing.T) {
	hs, _, mbid, _ := artworkFixture(t, true)
	resp, err := http.Get(hs.URL + "/v1/artwork/" + mbid)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Errorf("status = %d, want 401", resp.StatusCode)
	}
}

func TestArtwork503WhenNoProvider(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{LibraryRoots: []string{dir}, ListenAddress: ":7788", LibraryName: "T"}
	store, _ := auth.OpenStore(filepath.Join(dir, "tokens.json"))
	raw, _, _ := store.Mint("probe")
	// No WithArtworkDirs.
	srv := New(cfg, store, nil, "fp")
	hs := httptest.NewServer(srv.Handler())
	defer hs.Close()

	resp := authedGET(t, hs.URL+"/v1/artwork/aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", raw)
	defer resp.Body.Close()
	if resp.StatusCode != 503 {
		t.Errorf("status = %d, want 503", resp.StatusCode)
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// ---- /v1/artist-image/{mbid} ----

func artistImageFixture(t *testing.T, present bool) (*httptest.Server, string, string) {
	t.Helper()
	dir := t.TempDir()
	artDir := filepath.Join(dir, "artwork")
	mbid := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	if present {
		os.MkdirAll(artDir, 0o755)
		os.WriteFile(filepath.Join(artDir, "artist-"+mbid+".jpg"),
			[]byte{0xFF, 0xD8, 0xFF, 0xE1}, 0o644)
	}
	cfg := &config.Config{LibraryRoots: []string{dir}, ListenAddress: ":7788", LibraryName: "T"}
	store, _ := auth.OpenStore(filepath.Join(dir, "tokens.json"))
	raw, _, _ := store.Mint("probe")
	srv := New(cfg, store, nil, "fp").WithArtworkDirs(fakeArtworkDirs{dir: artDir})
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)
	return hs, raw, mbid
}

func TestArtistImageReturnsCachedJPEG(t *testing.T) {
	hs, tok, mbid := artistImageFixture(t, true)
	resp := authedGET(t, hs.URL+"/v1/artist-image/"+mbid, tok)
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "image/jpeg" {
		t.Errorf("content-type = %q", ct)
	}
	body, _ := io.ReadAll(resp.Body)
	if len(body) == 0 || body[0] != 0xFF {
		t.Errorf("body wrong: %x", body[:min(len(body), 8)])
	}
}

func TestArtistImage404IfNotCached(t *testing.T) {
	hs, tok, mbid := artistImageFixture(t, false)
	resp := authedGET(t, hs.URL+"/v1/artist-image/"+mbid, tok)
	defer resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Errorf("status = %d, want 404", resp.StatusCode)
	}
}

func TestArtistImageRejectsBadMBID(t *testing.T) {
	hs, tok, _ := artistImageFixture(t, true)
	resp := authedGET(t, hs.URL+"/v1/artist-image/not-a-uuid", tok)
	defer resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Errorf("status = %d, want 400", resp.StatusCode)
	}
}

func TestArtistImageRequiresAuth(t *testing.T) {
	hs, _, mbid := artistImageFixture(t, true)
	resp, err := http.Get(hs.URL + "/v1/artist-image/" + mbid)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Errorf("status = %d, want 401", resp.StatusCode)
	}
}

// --- 202 + Retry-After semantics (v1.1 §7) ---

// fakeMBIDProbe stubs the optional MBIDProbe interface so the handler
// can pretend a given MBID is known (or unknown) without wiring a
// real manifest store. `known` is a closed set — anything not in it
// returns false so the 404 branch stays exercised. `pending` mirrors
// the enrichment-pending split: known + pending → 202, known +
// !pending → terminal 404 `no_image`.
// `knownErr` / `pendingErr` populate the database-fault arm of the
// respective probe pair — the arm that must classify as "pending", not
// as "unknown"/"complete".
type fakeMBIDProbe struct {
	known      map[string]bool
	pending    map[string]bool
	knownErr   error
	pendingErr error
	// versionAliases maps a 16-hex artwork_version tag to the MBID it
	// resolves to (the /v1/artwork alias path); resolveErr populates
	// the database-fault arm (must classify as pending, never terminal).
	versionAliases map[string]string
	resolveErr     error
}

func (f fakeMBIDProbe) ResolveArtworkVersionMBID(ctx context.Context, version string) (string, error) {
	return f.versionAliases[version], f.resolveErr
}

func (f fakeMBIDProbe) HasTrackWithArtworkMBID(ctx context.Context, m string) (bool, error) {
	return f.known[m], f.knownErr
}
func (f fakeMBIDProbe) HasTrackWithArtistMBID(ctx context.Context, m string) (bool, error) {
	return f.known[m], f.knownErr
}
func (f fakeMBIDProbe) ArtworkMBIDEnrichmentPending(ctx context.Context, m string) (bool, error) {
	return f.pending[m], f.pendingErr
}
func (f fakeMBIDProbe) ArtistMBIDEnrichmentPending(ctx context.Context, m string) (bool, error) {
	return f.pending[m], f.pendingErr
}

// artworkProbeOpts is the general shape of the probe-backed artwork
// fixture: the caller picks the MBID (so the `local-<sha256>` sentinel
// branch is reachable) and every axis of the probe's answers.
type artworkProbeOpts struct {
	mbid       string // defaults to the UUID form when empty
	present    bool   // cache file on disk at the canonical 500 size
	probeKnown bool
	pending    bool
	knownErr   error
	pendingErr error
}

func artworkFixtureOpts(t *testing.T, o artworkProbeOpts) (*httptest.Server, string, string) {
	t.Helper()
	dir := t.TempDir()
	artDir := filepath.Join(dir, "artwork")
	mbid := o.mbid
	if mbid == "" {
		mbid = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	}
	if o.present {
		os.MkdirAll(artDir, 0o755)
		os.WriteFile(filepath.Join(artDir, mbid+"-500.jpg"), []byte{0xFF, 0xD8, 0xFF, 0xE0}, 0o644)
	}
	cfg := &config.Config{LibraryRoots: []string{dir}, ListenAddress: ":7788", LibraryName: "T"}
	store, _ := auth.OpenStore(filepath.Join(dir, "tokens.json"))
	raw, _, _ := store.Mint("probe")

	probe := fakeMBIDProbe{
		known:      map[string]bool{},
		pending:    map[string]bool{},
		knownErr:   o.knownErr,
		pendingErr: o.pendingErr,
	}
	if o.probeKnown {
		probe.known[mbid] = true
	}
	if o.pending {
		probe.pending[mbid] = true
	}

	srv := New(cfg, store, nil, "fp").
		WithArtworkDirs(fakeArtworkDirs{dir: artDir}).
		WithMBIDProbe(probe)
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)
	return hs, raw, mbid
}

// artworkFixtureWithProbe layers an MBIDProbe onto the base artwork
// fixture. `present` is still about whether the cache file exists on
// disk; `probeKnown` is about whether the MBIDProbe says the server
// has seen the MBID in a track; `enrichPending` is whether any track
// carrying it still awaits the enricher (the 202-vs-no_image axis).
func artworkFixtureWithProbe(t *testing.T, present, probeKnown, enrichPending bool) (*httptest.Server, string, string) {
	t.Helper()
	return artworkFixtureOpts(t, artworkProbeOpts{
		present:    present,
		probeKnown: probeKnown,
		pending:    enrichPending,
	})
}

// Cache miss + probe says "known + enrichment pending": 202 +
// Retry-After. iOS uses this to drive its backoff retry loop instead
// of giving up on first call.
func TestArtworkReturns202WhenProbeKnowsMBID(t *testing.T) {
	hs, tok, mbid := artworkFixtureWithProbe(t, false, true, true)
	resp := authedGET(t, hs.URL+"/v1/artwork/"+mbid, tok)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("status = %d, want 202", resp.StatusCode)
	}
	if ra := resp.Header.Get("Retry-After"); ra == "" {
		t.Errorf("Retry-After header missing")
	}
}

// Cache miss + probe says "known, enrichment COMPLETE": terminal 404
// with the `no_image` code — the enricher took its turn and nothing
// exists upstream, so a 202 would have clients ladder-retry forever
// (the 2026-08-06 bridge.ars.md field case: 78 imageless artists ×
// a 4-5 minute iOS retry ladder per sync, for bytes that can never
// arrive).
func TestArtworkReturns404NoImageWhenEnrichmentComplete(t *testing.T) {
	hs, tok, mbid := artworkFixtureWithProbe(t, false, true, false)
	resp := authedGET(t, hs.URL+"/v1/artwork/"+mbid, tok)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", resp.StatusCode)
	}
	if ra := resp.Header.Get("Retry-After"); ra != "" {
		t.Errorf("Retry-After = %q on terminal miss; must be absent so clients don't retry", ra)
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), `"no_image"`) {
		t.Errorf("body = %s, want error code no_image (distinct from not_found for diagnostics)", body)
	}
}

// Cache miss + probe says "unknown": 404. Preserves v1.0 behaviour
// for MBIDs nobody's ever referenced — iOS can stop asking.
func TestArtworkReturns404WhenProbeDoesNotKnow(t *testing.T) {
	hs, tok, mbid := artworkFixtureWithProbe(t, false, false, false)
	resp := authedGET(t, hs.URL+"/v1/artwork/"+mbid, tok)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("status = %d, want 404", resp.StatusCode)
	}
}

// No probe wired at all → legacy 404-on-miss. Keeps tests that use
// the classic fixture passing without a probe.
func TestArtworkReturns404WhenNoProbeAttached(t *testing.T) {
	hs, tok, mbid, _ := artworkFixture(t, false)
	resp := authedGET(t, hs.URL+"/v1/artwork/"+mbid, tok)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("status = %d, want 404", resp.StatusCode)
	}
}

// Cache hit wins regardless of probe state — fast path is not touched.
func TestArtworkCacheHitIgnoresProbe(t *testing.T) {
	hs, tok, mbid := artworkFixtureWithProbe(t, true, true, true)
	resp := authedGET(t, hs.URL+"/v1/artwork/"+mbid, tok)
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("status = %d, want 200 (cache hit should not be 202)", resp.StatusCode)
	}
}

// Mirror of the above for /v1/artist-image — same 202/404 contract.
func TestArtistImageReturns202WhenProbeKnows(t *testing.T) {
	dir := t.TempDir()
	artDir := filepath.Join(dir, "artwork")
	mbid := "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	cfg := &config.Config{LibraryRoots: []string{dir}, ListenAddress: ":7788", LibraryName: "T"}
	store, _ := auth.OpenStore(filepath.Join(dir, "tokens.json"))
	raw, _, _ := store.Mint("probe")
	probe := fakeMBIDProbe{
		known:   map[string]bool{mbid: true},
		pending: map[string]bool{mbid: true},
	}
	srv := New(cfg, store, nil, "fp").
		WithArtworkDirs(fakeArtworkDirs{dir: artDir}).
		WithMBIDProbe(probe)
	hs := httptest.NewServer(srv.Handler())
	defer hs.Close()

	resp := authedGET(t, hs.URL+"/v1/artist-image/"+mbid, raw)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Errorf("status = %d, want 202", resp.StatusCode)
	}
	if ra := resp.Header.Get("Retry-After"); ra == "" {
		t.Errorf("Retry-After header missing on artist-image 202")
	}
}

// Cache miss + known MBID + enrichment complete on /v1/artist-image →
// terminal 404 `no_image`. The artist twin of
// TestArtworkReturns404NoImageWhenEnrichmentComplete — this is the
// exact state the 78 portrait-less bridge.ars.md artists were stuck
// in, each answering 202 forever.
func TestArtistImageReturns404NoImageWhenEnrichmentComplete(t *testing.T) {
	dir := t.TempDir()
	artDir := filepath.Join(dir, "artwork")
	mbid := "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
	cfg := &config.Config{LibraryRoots: []string{dir}, ListenAddress: ":7788", LibraryName: "T"}
	store, _ := auth.OpenStore(filepath.Join(dir, "tokens.json"))
	raw, _, _ := store.Mint("probe")
	probe := fakeMBIDProbe{known: map[string]bool{mbid: true}} // nil pending map — enrichment done
	srv := New(cfg, store, nil, "fp").
		WithArtworkDirs(fakeArtworkDirs{dir: artDir}).
		WithMBIDProbe(probe)
	hs := httptest.NewServer(srv.Handler())
	defer hs.Close()

	resp := authedGET(t, hs.URL+"/v1/artist-image/"+mbid, raw)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", resp.StatusCode)
	}
	if ra := resp.Header.Get("Retry-After"); ra != "" {
		t.Errorf("Retry-After = %q on terminal miss; must be absent", ra)
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), `"no_image"`) {
		t.Errorf("body = %s, want error code no_image", body)
	}
}

// Cache miss + probe says "unknown" on /v1/artist-image → 404.
// Mirrors TestArtworkReturns404WhenProbeDoesNotKnow so both handlers'
// 404 branches are explicitly exercised when a probe IS attached.
func TestArtistImageReturns404WhenProbeDoesNotKnow(t *testing.T) {
	dir := t.TempDir()
	artDir := filepath.Join(dir, "artwork")
	mbid := "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	cfg := &config.Config{LibraryRoots: []string{dir}, ListenAddress: ":7788", LibraryName: "T"}
	store, _ := auth.OpenStore(filepath.Join(dir, "tokens.json"))
	raw, _, _ := store.Mint("probe")
	probe := fakeMBIDProbe{known: map[string]bool{}} // empty — nothing known
	srv := New(cfg, store, nil, "fp").
		WithArtworkDirs(fakeArtworkDirs{dir: artDir}).
		WithMBIDProbe(probe)
	hs := httptest.NewServer(srv.Handler())
	defer hs.Close()

	resp := authedGET(t, hs.URL+"/v1/artist-image/"+mbid, raw)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("status = %d, want 404", resp.StatusCode)
	}
}

// --- scanner-owned `local-` sentinels are never "no image" ---

// A `local-<sha256>` artworkMBID names bytes the SCANNER extracted from
// an embedded APIC frame or a folder-level cover.jpg. The enricher
// stamps `enriched_at` for those rows without ever fetching anything,
// so "enrichment complete" carries no information about them — yet it
// was the discriminator, so a missing cache file answered a TERMINAL
// 404 `no_image` for a cover the bridge is guaranteed to restore
// (`Scanner.needsLocalArtworkRecovery` re-extracts it on the next
// scan). Reachable through a first-class workflow: `internal/backup`
// snapshots the DB, tokens, certs and bridge.yaml but NOT
// <dataDir>/artwork/, so every `bridge restore` lands in exactly this
// state — and on a well-tagged library nearly every cover is a
// `local-` sentinel.
func TestArtworkLocalSentinelStaysPendingWhenEnrichmentComplete(t *testing.T) {
	const hash = "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"
	hs, tok, mbid := artworkFixtureOpts(t, artworkProbeOpts{
		mbid:       "local-" + hash,
		present:    false, // artwork cache wiped, e.g. post-restore
		probeKnown: true,
		pending:    false, // enricher took its (no-op) turn on this row
	})
	resp := authedGET(t, hs.URL+"/v1/artwork/"+mbid, tok)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("status = %d, want 202 (scanner re-extracts local- art; "+
			"a terminal no_image would strand a cover that IS coming back)",
			resp.StatusCode)
	}
	if resp.Header.Get("Retry-After") == "" {
		t.Errorf("Retry-After header missing on local- pending response")
	}
}

// The UUID form is unaffected — enrichment IS the right discriminator
// for MBIDs whose bytes the enricher owns. Guards against "fixing" the
// above by blanket-pending every miss, which would restore the futile-
// ladder bug the three-way split exists to kill.
func TestArtworkUUIDStillTerminalWhenEnrichmentComplete(t *testing.T) {
	hs, tok, mbid := artworkFixtureOpts(t, artworkProbeOpts{
		present: false, probeKnown: true, pending: false,
	})
	resp := authedGET(t, hs.URL+"/v1/artwork/"+mbid, tok)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", resp.StatusCode)
	}
	if code := decodeErrorCode(t, resp); code != "no_image" {
		t.Errorf("error = %q, want no_image", code)
	}
}

// --- probe faults classify as pending, never as terminal ---

// The pending probe documents itself as failing OPEN on a database
// fault ("a wrongly pending answer costs one bounded retry, a wrongly
// complete answer would terminal-404 an image that was about to
// land") — but the known-probe checked FIRST in the same chain folded
// its error into `false`, so a DB fault produced a terminal `404
// not_found` and the fail-open below it never ran. Both arms now
// answer 202.
func TestArtworkProbeFaultAnswersPending(t *testing.T) {
	dbDown := errors.New("database is locked")
	tests := []struct {
		name string
		opts artworkProbeOpts
	}{
		{
			// Pre-fix: Has* swallowed the error → not known → 404 not_found.
			name: "known-probe fault",
			opts: artworkProbeOpts{probeKnown: true, knownErr: dbDown},
		},
		{
			// Pre-existing fail-open, re-pinned at its new home in the api.
			name: "pending-probe fault",
			opts: artworkProbeOpts{probeKnown: true, pendingErr: dbDown},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			hs, tok, mbid := artworkFixtureOpts(t, tc.opts)
			resp := authedGET(t, hs.URL+"/v1/artwork/"+mbid, tok)
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusAccepted {
				t.Fatalf("status = %d, want 202 — an unanswerable probe is "+
					"not an answer, and a terminal 404 is unrecoverable",
					resp.StatusCode)
			}
		})
	}
}

// Same contract on the artist-image twin, which shares the classifier.
func TestArtistImageProbeFaultAnswersPending(t *testing.T) {
	dir := t.TempDir()
	artDir := filepath.Join(dir, "artwork")
	mbid := "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"
	cfg := &config.Config{LibraryRoots: []string{dir}, ListenAddress: ":7788", LibraryName: "T"}
	store, _ := auth.OpenStore(filepath.Join(dir, "tokens.json"))
	raw, _, _ := store.Mint("probe")
	probe := fakeMBIDProbe{
		known:    map[string]bool{mbid: true},
		pending:  map[string]bool{},
		knownErr: errors.New("database is locked"),
	}
	srv := New(cfg, store, nil, "fp").
		WithArtworkDirs(fakeArtworkDirs{dir: artDir}).
		WithMBIDProbe(probe)
	hs := httptest.NewServer(srv.Handler())
	defer hs.Close()

	resp := authedGET(t, hs.URL+"/v1/artist-image/"+mbid, raw)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Errorf("status = %d, want 202 on a probe fault", resp.StatusCode)
	}
}

// --- the size LADDER serves whatever tier exists ---

// The on-disk tier is a server implementation detail (the enricher
// writes at the configurable `enrich.coverSize`, the scanner under its
// historical `-500` suffix), so a request for ANY supported size must
// serve whichever right-sized file exists — requested size first, then
// the artworkServeSizes ladder. Pre-ladder, `?size=1200` against a
// release whose 500 px cover WAS cached answered a misleading per-size
// 404; the total-miss terminal answers are unchanged.
func TestArtworkSizeLadderServesExistingTier(t *testing.T) {
	tests := []struct {
		name     string
		size     string
		present  bool   // 500 variant on disk
		wantCode string // "" = expect 200 with the cached bytes
	}{
		{
			// Off-size request, 500 on disk → the ladder serves it.
			name: "1200 with 500 cached", size: "1200", present: true,
		},
		{
			name: "250 with 500 cached", size: "250", present: true,
		},
		{
			name: "default with 500 cached", size: "", present: true,
		},
		{
			// Nothing cached at any size + enrichment complete: the
			// terminal answer survives the ladder.
			name: "1200 with nothing cached", size: "1200", present: false,
			wantCode: "no_image",
		},
		{
			name: "500 with nothing cached", size: "500", present: false,
			wantCode: "no_image",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			hs, tok, mbid := artworkFixtureOpts(t, artworkProbeOpts{
				present: tc.present, probeKnown: true,
			})
			url := hs.URL + "/v1/artwork/" + mbid
			if tc.size != "" {
				url += "?size=" + tc.size
			}
			resp := authedGET(t, url, tok)
			defer resp.Body.Close()
			if tc.wantCode == "" {
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("status = %d, want 200 (ladder must serve the cached tier)", resp.StatusCode)
				}
				return
			}
			if resp.StatusCode != http.StatusNotFound {
				t.Fatalf("status = %d, want 404", resp.StatusCode)
			}
			if code := decodeErrorCode(t, resp); code != tc.wantCode {
				t.Errorf("error = %q, want %q", code, tc.wantCode)
			}
		})
	}
}

// The other direction of the ladder: a file cached at the 1200 tier
// (the enricher's new default) must serve a default-size request.
func TestArtworkSizeLadderServes1200TierForDefaultRequest(t *testing.T) {
	dir := t.TempDir()
	artDir := filepath.Join(dir, "artwork")
	if err := os.MkdirAll(artDir, 0o755); err != nil {
		t.Fatal(err)
	}
	mbid := "abcdabcd-abcd-4bcd-8bcd-abcdabcdabcd"
	payload := []byte{0xFF, 0xD8, 0xFF, 0xAA, 0xBB}
	if err := os.WriteFile(enrich.ArtworkCachePath(artDir, mbid, 1200), payload, 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{LibraryRoots: []string{dir}, ListenAddress: ":7788", LibraryName: "T"}
	store, _ := auth.OpenStore(filepath.Join(dir, "tokens.json"))
	raw, _, _ := store.Mint("ladder")
	srv := New(cfg, store, nil, "fp").WithArtworkDirs(fakeArtworkDirs{dir: artDir})
	hs := httptest.NewServer(srv.Handler())
	defer hs.Close()

	resp := authedGET(t, hs.URL+"/v1/artwork/"+mbid, raw)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (default request must reach the 1200 tier)", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(body, payload) {
		t.Errorf("body mismatch: got %x, want %x", body, payload)
	}
}

// ---- 16-hex artwork-version ALIAS ----

// iOS keys its cover fetches on `Album.artworkHash = artworkVersion ??
// artworkMBID` (iOS PR #944), so an Atlas premium-refetched album's
// clients request `/v1/artwork/<16hex>` — 400-rejected before the
// alias, leaving those albums permanently coverless (64 on the
// production library, measured 2026-08-19). The alias resolves the
// version tag to the servable MBID server-side, fixing every existing
// client with zero iOS change.
func TestArtworkVersionAliasResolvesAndServes(t *testing.T) {
	dir := t.TempDir()
	artDir := filepath.Join(dir, "artwork")
	if err := os.MkdirAll(artDir, 0o755); err != nil {
		t.Fatal(err)
	}
	mbid := "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	alias := "aa20c66194bcbe9e"
	payload := []byte{0xFF, 0xD8, 0xFF, 0x11, 0x22}
	if err := os.WriteFile(filepath.Join(artDir, mbid+"-500.jpg"), payload, 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{LibraryRoots: []string{dir}, ListenAddress: ":7788", LibraryName: "T"}
	store, _ := auth.OpenStore(filepath.Join(dir, "tokens.json"))
	raw, _, _ := store.Mint("alias")
	probe := fakeMBIDProbe{
		known:          map[string]bool{mbid: true},
		versionAliases: map[string]string{alias: mbid},
	}
	srv := New(cfg, store, nil, "fp").
		WithArtworkDirs(fakeArtworkDirs{dir: artDir}).
		WithMBIDProbe(probe)
	hs := httptest.NewServer(srv.Handler())
	defer hs.Close()

	resp := authedGET(t, hs.URL+"/v1/artwork/"+alias, raw)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (alias must resolve + serve)", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if !bytes.Equal(body, payload) {
		t.Errorf("alias served wrong bytes: got %x, want %x", body, payload)
	}
}

func TestArtworkVersionAliasUnknownIs404NotFound(t *testing.T) {
	dir := t.TempDir()
	artDir := filepath.Join(dir, "artwork")
	cfg := &config.Config{LibraryRoots: []string{dir}, ListenAddress: ":7788", LibraryName: "T"}
	store, _ := auth.OpenStore(filepath.Join(dir, "tokens.json"))
	raw, _, _ := store.Mint("alias")
	probe := fakeMBIDProbe{versionAliases: map[string]string{}}
	srv := New(cfg, store, nil, "fp").
		WithArtworkDirs(fakeArtworkDirs{dir: artDir}).
		WithMBIDProbe(probe)
	hs := httptest.NewServer(srv.Handler())
	defer hs.Close()

	resp := authedGET(t, hs.URL+"/v1/artwork/0123456789abcdef", raw)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", resp.StatusCode)
	}
	if code := decodeErrorCode(t, resp); code != "not_found" {
		t.Errorf("error = %q, want not_found", code)
	}
}

// A resolver database fault is not an answer: fail OPEN (202) like the
// sibling miss probes — a wrong "pending" costs one bounded retry, a
// wrong terminal 404 costs the cover for good.
func TestArtworkVersionAliasResolverFaultAnswersPending(t *testing.T) {
	dir := t.TempDir()
	artDir := filepath.Join(dir, "artwork")
	cfg := &config.Config{LibraryRoots: []string{dir}, ListenAddress: ":7788", LibraryName: "T"}
	store, _ := auth.OpenStore(filepath.Join(dir, "tokens.json"))
	raw, _, _ := store.Mint("alias")
	probe := fakeMBIDProbe{resolveErr: errors.New("database is locked")}
	srv := New(cfg, store, nil, "fp").
		WithArtworkDirs(fakeArtworkDirs{dir: artDir}).
		WithMBIDProbe(probe)
	hs := httptest.NewServer(srv.Handler())
	defer hs.Close()

	resp := authedGET(t, hs.URL+"/v1/artwork/0123456789abcdef", raw)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("status = %d, want 202 on a resolver fault", resp.StatusCode)
	}
}

func TestArtworkVersionAliasWithoutProbeIs404(t *testing.T) {
	// No probe wired (tests, legacy) — the pre-alias answer, never a 500.
	dir := t.TempDir()
	artDir := filepath.Join(dir, "artwork")
	cfg := &config.Config{LibraryRoots: []string{dir}, ListenAddress: ":7788", LibraryName: "T"}
	store, _ := auth.OpenStore(filepath.Join(dir, "tokens.json"))
	raw, _, _ := store.Mint("alias")
	srv := New(cfg, store, nil, "fp").WithArtworkDirs(fakeArtworkDirs{dir: artDir})
	hs := httptest.NewServer(srv.Handler())
	defer hs.Close()

	resp := authedGET(t, hs.URL+"/v1/artwork/0123456789abcdef", raw)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", resp.StatusCode)
	}
}

// ---- ETag / If-None-Match ----

// Without an ETag, a client whose 24 h Cache-Control window lapsed
// re-downloads every cached image in full on the next coverage sweep
// (166 MB of artist images per re-sync on the production library,
// measured 2026-08-19). With it, net/http answers If-None-Match with a
// bodyless 304.
func TestArtworkETagAnswers304OnIfNoneMatch(t *testing.T) {
	hs, tok, mbid, _ := artworkFixture(t, true)
	first := authedGET(t, hs.URL+"/v1/artwork/"+mbid, tok)
	etag := first.Header.Get("ETag")
	io.Copy(io.Discard, first.Body)
	first.Body.Close()
	if etag == "" {
		t.Fatal("200 response carries no ETag")
	}

	req, _ := http.NewRequest("GET", hs.URL+"/v1/artwork/"+mbid, nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("If-None-Match", etag)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotModified {
		t.Fatalf("status = %d, want 304 for a matching If-None-Match", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if len(body) != 0 {
		t.Errorf("304 must be bodyless, got %d bytes", len(body))
	}
}

func TestArtistImageETagAnswers304OnIfNoneMatch(t *testing.T) {
	hs, tok, mbid := artistImageFixture(t, true)
	first := authedGET(t, hs.URL+"/v1/artist-image/"+mbid, tok)
	etag := first.Header.Get("ETag")
	io.Copy(io.Discard, first.Body)
	first.Body.Close()
	if etag == "" {
		t.Fatal("200 response carries no ETag")
	}

	req, _ := http.NewRequest("GET", hs.URL+"/v1/artist-image/"+mbid, nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("If-None-Match", etag)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotModified {
		t.Fatalf("status = %d, want 304 for a matching If-None-Match", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if len(body) != 0 {
		t.Errorf("304 must be bodyless, got %d bytes", len(body))
	}
}
