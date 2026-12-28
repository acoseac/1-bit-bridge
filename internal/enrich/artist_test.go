package enrich

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// --- Deezer client ---

func TestDeezerSearchArtistPrefersExactName(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"data":[
			{"id":1,"name":"John Coltrane Quartet","picture_xl":"http://x/fuzzy.jpg","picture_big":"http://x/fuzzy-big.jpg"},
			{"id":2,"name":"John Coltrane","picture_xl":"http://x/exact.jpg","picture_big":"http://x/exact-big.jpg"}
		]}`)
	}))
	defer srv.Close()
	c := NewDeezerClient(srv.URL, "test", nil, onDeezerSwitches)
	url, err := c.SearchArtist(context.Background(), "John Coltrane")
	if err != nil {
		t.Fatal(err)
	}
	if url != "http://x/exact.jpg" {
		t.Errorf("picked %q, want exact.jpg", url)
	}
}

// deezerAnswer is what SearchArtist answers for query when Deezer's search
// finds list, a JSON array of artists.
func deezerAnswer(t *testing.T, query, list string) (string, error) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"data":`+list+`}`)
	}))
	defer srv.Close()
	return NewDeezerClient(srv.URL, "test", nil, onDeezerSwitches).SearchArtist(context.Background(), query)
}

// deezerArtists is a search's list: an artist for each of names, in order, the
// first one's picture at http://x/1.jpg, the second one's at http://x/2.jpg.
func deezerArtists(t *testing.T, names ...string) string {
	t.Helper()
	list := make([]DeezerArtist, len(names))
	for i, name := range names {
		list[i] = DeezerArtist{ID: int64(i + 1), Name: name, PictureXL: fmt.Sprintf("http://x/%d.jpg", i+1)}
	}
	b, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestDeezerSearchArtistRefusesAnotherName: a result is not taken for its place
// in the list, nor for a name that holds the artist's or is held by it (backlog
// B1930). Every result has a picture of its own, so an answer says which one
// was taken.
func TestDeezerSearchArtistRefusesAnotherName(t *testing.T) {
	for _, c := range []struct{ name, query, list string }{
		{"a chorus for its orchestra", "London Symphony Chorus", deezerArtists(t, "London Symphony Orchestra")},
		{"letters inside a word", "Air", deezerArtists(t, "Chairlift")},
		{"a word around the letters", "Chairlift", deezerArtists(t, "Air")},
		{"an artist for their quartet", "John Coltrane", deezerArtists(t, "John Coltrane Quartet")},
		{"a quartet for its leader", "John Coltrane Quartet", deezerArtists(t, "John Coltrane")},
		{"an orchestra for its brass", "Berliner Philharmoniker", deezerArtists(t, "Berliner Philharmoniker Brass Ensemble")},
		{"a band for its guest", "Band", deezerArtists(t, "Band feat. Guest")},
		{"another alphabet", "Кино", deezerArtists(t, "Kino")},
		{"an article alone", "The The", deezerArtists(t, "The")},
		{"an article twice", "The", deezerArtists(t, "The The")},
		{"other symbols", "!!!", deezerArtists(t, "???")},
		{"a name for symbols", "!!!", deezerArtists(t, "Nobody Else")},
		{"no name", "Air", `[{"id":1,"picture_xl":"http://x/1.jpg"}]`},
		{"an empty name", "Air", deezerArtists(t, "")},
		{"a name of blanks", "Air", deezerArtists(t, "  ")},
		{"five other artists", "Nirvana", deezerArtists(t, "Foo Fighters", "Pearl Jam", "Soundgarden", "Mudhoney", "Hole")},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got, err := deezerAnswer(t, c.query, c.list); got != "" || err != nil {
				t.Errorf("searching %q took %q (err %v) from %s, want no portrait", c.query, got, err, c.list)
			}
		})
	}
}

// TestDeezerSearchArtistTakesTheArtistsName: a result whose name is the
// artist's is taken wherever it stands, here behind an unrelated one: an equal
// name in any case, symbols and digits alone among them, one that differs in
// accents, punctuation or "&" alone, and one that differs in a leading article
// (backlog B1930).
func TestDeezerSearchArtistTakesTheArtistsName(t *testing.T) {
	for _, c := range []struct{ name, query, result string }{
		{"symbols alone", "!!!", "!!!"},
		{"digits alone", "311", "311"},
		{"another case", "BJÖRK", "björk"},
		{"no accent", "Björk", "Bjork"},
		{"and for &", "Simon & Garfunkel", "Simon and Garfunkel"},
		{"a curly apostrophe for a straight one", "Destiny's Child", "Destiny’s Child"},
		{"a straight apostrophe for a curly one", "Destiny’s Child", "Destiny's Child"},
		{"no article", "The Carpenters", "Carpenters"},
		{"an article", "Oscar Peterson Trio", "The Oscar Peterson Trio"},
	} {
		t.Run(c.name, func(t *testing.T) {
			list := deezerArtists(t, "Nobody Else", c.result)
			if got, err := deezerAnswer(t, c.query, list); got != "http://x/2.jpg" || err != nil {
				t.Errorf("searching %q took %q (err %v) from %s, want the second one's", c.query, got, err, list)
			}
		})
	}
}

// TestDeezerSearchArtistTriesTheStricterNameFirst: each pass reads the whole
// list before the next begins, so a looser match never beats a stricter one
// that stands behind it, and within a pass the first wins. The result taken is
// the answer even where it has no picture and a later one has (backlog B1930).
func TestDeezerSearchArtistTriesTheStricterNameFirst(t *testing.T) {
	for _, c := range []struct{ name, query, list, want string }{
		{"an equal name behind a folded one", "Björk", deezerArtists(t, "Bjork", "Björk"), "http://x/2.jpg"},
		{"a folded name behind one without its article", "The Björk", deezerArtists(t, "Björk", "The Bjork"), "http://x/2.jpg"},
		{"a name without its article behind an unrelated one", "The Carpenters", deezerArtists(t, "Nobody Else", "Carpenters"), "http://x/2.jpg"},
		{"two equal names", "Air", deezerArtists(t, "AIR", "Air"), "http://x/1.jpg"},
		{"two folded names", "Björk", deezerArtists(t, "Bjork", "BJORK"), "http://x/1.jpg"},
		{"two names without the article", "The Carpenters", deezerArtists(t, "Carpenters", "A Carpenters"), "http://x/1.jpg"},
		{"an equal name with no picture before one with", "Air",
			`[{"id":1,"name":"Air","picture_xl":"","picture_big":""},{"id":2,"name":"Air","picture_xl":"http://x/2.jpg"}]`, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got, err := deezerAnswer(t, c.query, c.list); got != c.want || err != nil {
				t.Errorf("searching %q took %q (err %v) from %s, want %q", c.query, got, err, c.list, c.want)
			}
		})
	}
}

// TestPickDeezerArtistTakesNothingForABlankName: a blank name is nobody's, so
// nothing is taken for one, a result with no name or one of blanks included.
// The picker is asked itself, since SearchArtist sends no request for a blank
// name and returns before it, which the last check holds (backlog B1930).
func TestPickDeezerArtistTakesNothingForABlankName(t *testing.T) {
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		io.WriteString(w, `{"data":[]}`)
	}))
	defer srv.Close()
	c := NewDeezerClient(srv.URL, "test", nil, onDeezerSwitches)
	for _, query := range []string{"", "  ", "\t"} {
		for _, name := range []string{"", "  ", "\t", "Air"} {
			if got := pickDeezerArtist([]DeezerArtist{{ID: 1, Name: name, PictureXL: "http://x/1.jpg"}}, query); got != nil {
				t.Errorf("the result named %q was taken for the name %q", name, query)
			}
		}
		if got, err := c.SearchArtist(context.Background(), query); got != "" || err != nil || asked.Load() != 0 {
			t.Errorf("searching the name %q answered %q (err %v) with %d request(s), want no portrait and none", query, got, err, asked.Load())
		}
	}
}

func TestDeezerSearchArtistFallsBackToBigWhenNoXL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"data":[{"id":1,"name":"Artist","picture_xl":"","picture_big":"http://x/big.jpg"}]}`)
	}))
	defer srv.Close()
	c := NewDeezerClient(srv.URL, "test", nil, onDeezerSwitches)
	url, _ := c.SearchArtist(context.Background(), "Artist")
	if url != "http://x/big.jpg" {
		t.Errorf("fallback failed, got %q", url)
	}
}

func TestDeezerSearchArtistNoResult(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"data":[]}`)
	}))
	defer srv.Close()
	c := NewDeezerClient(srv.URL, "test", nil, onDeezerSwitches)
	url, err := c.SearchArtist(context.Background(), "Unknown")
	if err != nil {
		t.Fatal(err)
	}
	if url != "" {
		t.Errorf("got %q, want empty", url)
	}
}

func TestDeezerFetchImageReturnsBytes(t *testing.T) {
	want := []byte{0xFF, 0xD8, 0xFF, 0xE0}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write(want)
	}))
	defer srv.Close()
	c := NewDeezerClient(srv.URL, "test", nil, onDeezerSwitches)
	c.SetAllowedImageHostsForTest([]string{"127.0.0.1"})
	got, err := c.FetchImage(context.Background(), srv.URL+"/picture.jpg")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Errorf("bytes mismatch")
	}
}

func TestDeezerSendsUserAgent(t *testing.T) {
	var gotUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		io.WriteString(w, `{"data":[]}`)
	}))
	defer srv.Close()
	c := NewDeezerClient(srv.URL, "1-bit-bridge/test", nil, onDeezerSwitches)
	c.SearchArtist(context.Background(), "X")
	if !strings.Contains(gotUA, "1-bit-bridge") {
		t.Errorf("UA = %q", gotUA)
	}
}

// --- Enricher with Deezer ---

// artistFixture spins up mock MB, CAA, and Deezer servers. MB returns
// one release and one artist; Deezer returns one artist with a picture.
// CAA serves a small JPEG. The Deezer picture URL points at CAA's
// server (reusing the handler) so FetchImage has somewhere to go.
func artistFixture(t *testing.T) (*httptest.Server, *httptest.Server, *httptest.Server, *int32) {
	t.Helper()
	mbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/release/"):
			io.WriteString(w, `{"releases":[{"id":"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb","score":100,"title":"Album","artist-credit":[{"name":"Artist"}]}]}`)
		case strings.Contains(r.URL.Path, "/artist/"):
			io.WriteString(w, `{"artists":[{"id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","score":100,"name":"Artist"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	caaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write([]byte{0xFF, 0xD8, 0xFF, 0xE0})
	}))

	var deezerCalls int32
	var deezerBase string
	deezerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&deezerCalls, 1)
		switch {
		case strings.Contains(r.URL.Path, "/search/artist"):
			fmt.Fprintf(w, `{"data":[{"id":1,"name":"Artist","picture_xl":%q,"picture_big":""}]}`,
				deezerBase+"/picture.jpg")
		default:
			// Picture fetch — serve a JPEG.
			w.Header().Set("Content-Type", "image/jpeg")
			w.Write([]byte{0xFF, 0xD8, 0xFF, 0xE1, 0xDE, 0xAD})
		}
	}))
	deezerBase = deezerSrv.URL

	return mbSrv, caaSrv, deezerSrv, &deezerCalls
}

func TestEnricherFetchesAndCachesArtistImage(t *testing.T) {
	mbSrv, caaSrv, deezerSrv, _ := artistFixture(t)
	defer mbSrv.Close()
	defer caaSrv.Close()
	defer deezerSrv.Close()

	dir := t.TempDir()
	store, _ := manifest.OpenStore(filepath.Join(dir, "bridge.db"))
	defer store.Close()
	store.UpsertTrack(context.Background(), &manifest.Track{
		Path: "Artist/Album/01.flac", Size: 1, ModTime: time.Now(),
		Artist: "Artist", Album: "Album",
	})

	// Use a custom transport that rewrites the "__IMAGE__" placeholder
	// in Deezer's response URLs to the test server's URL. This lets the
	// mock response reference its own host without knowing it at
	// fixture-build time.
	httpClient := &http.Client{Transport: rewritingTransport{base: deezerSrv.URL, tr: http.DefaultTransport}}
	deezerClient := NewDeezerClient(deezerSrv.URL, "t", httpClient, onDeezerSwitches)
	deezerClient.SetAllowedImageHostsForTest([]string{"127.0.0.1"})

	e := NewEnricher(store,
		NewMusicBrainzClient(mbSrv.URL, "t", nil, onSwitches),
		NewCoverArtClient(caaSrv.URL, "t", nil, onSwitches),
		deezerClient,
		filepath.Join(dir, "artwork"))
	run := startEnricherForTest(e)
	defer run.join()
	run.wait(t, OutcomeDone, 1, "track never enriched")

	// Verify Track has ArtistMBID set.
	got, _ := store.GetTrack(context.Background(), "Artist/Album/01.flac")
	if got == nil || got.ArtistMBID != "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa" {
		t.Errorf("ArtistMBID not set: %+v", got)
	}

	// Artist image cached on disk.
	imgPath := ArtistImagePath(filepath.Join(dir, "artwork"),
		"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa")
	if _, err := os.Stat(imgPath); err != nil {
		t.Errorf("artist image not cached at %q: %v", imgPath, err)
	}
}

func TestFetchImageRejectsNonDeezerHost(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("should not reach"))
	}))
	defer srv.Close()
	c := NewDeezerClient(DefaultDeezerBase, "test", nil, onDeezerSwitches)
	// Default production allowlist (no SetAllowedImageHostsForTest): the
	// httptest host is NOT deezer/dzcdn, so the call must refuse before
	// sending any bytes.
	_, err := c.FetchImage(context.Background(), srv.URL+"/picture.jpg")
	if err == nil {
		t.Fatal("expected SSRF rejection, got nil")
	}
	if !strings.Contains(err.Error(), "refusing non-Deezer") {
		t.Errorf("wrong error: %v", err)
	}
}

func TestFetchImageRejectsOversizeBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		// Write maxDeezerImageBytes + 1 bytes.
		buf := make([]byte, 4096)
		written := 0
		for written <= maxDeezerImageBytes {
			n, _ := w.Write(buf)
			if n == 0 {
				return
			}
			written += n
		}
	}))
	defer srv.Close()
	c := NewDeezerClient(DefaultDeezerBase, "test", nil, onDeezerSwitches)
	c.SetAllowedImageHostsForTest([]string{"127.0.0.1"})
	_, err := c.FetchImage(context.Background(), srv.URL+"/huge.jpg")
	if err == nil {
		t.Fatal("expected oversize rejection, got nil")
	}
	if !strings.Contains(err.Error(), "exceeds") {
		t.Errorf("wrong error: %v", err)
	}
}

func TestEnricherDeduplicatesArtistLookups(t *testing.T) {
	var mbArtistCalls int32
	mbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/release/"):
			io.WriteString(w, `{"releases":[{"id":"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb","score":100,"title":"Album","artist-credit":[{"name":"Artist"}]}]}`)
		case strings.Contains(r.URL.Path, "/artist/"):
			atomic.AddInt32(&mbArtistCalls, 1)
			io.WriteString(w, `{"artists":[{"id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","score":100,"name":"Artist"}]}`)
		}
	}))
	defer mbSrv.Close()
	caaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte{0xFF, 0xD8, 0xFF})
	}))
	defer caaSrv.Close()
	var deezerSearchCalls int32
	var deezerBase string
	deezerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/search/artist") {
			atomic.AddInt32(&deezerSearchCalls, 1)
			fmt.Fprintf(w, `{"data":[{"id":1,"name":"Artist","picture_xl":%q}]}`, deezerBase+"/pic.jpg")
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write([]byte{0xFF, 0xD8, 0xFF})
	}))
	deezerBase = deezerSrv.URL
	defer deezerSrv.Close()

	dir := t.TempDir()
	store, _ := manifest.OpenStore(filepath.Join(dir, "bridge.db"))
	defer store.Close()
	for _, p := range []string{"a.flac", "b.flac", "c.flac"} {
		store.UpsertTrack(context.Background(), &manifest.Track{
			Path: p, Size: 1, ModTime: time.Now(),
			Artist: "Artist", Album: "Album",
		})
	}

	deezerClient := NewDeezerClient(deezerSrv.URL, "t", nil, onDeezerSwitches)
	deezerClient.http.Transport = rewritingTransport{base: deezerSrv.URL, tr: http.DefaultTransport}
	deezerClient.SetAllowedImageHostsForTest([]string{"127.0.0.1"})
	e := NewEnricher(store,
		NewMusicBrainzClient(mbSrv.URL, "t", nil, onSwitches),
		NewCoverArtClient(caaSrv.URL, "t", nil, onSwitches),
		deezerClient,
		filepath.Join(dir, "artwork"))
	run := startEnricherForTest(e)
	defer run.join()
	run.wait(t, OutcomeDone, 3, "the three tracks were not all enriched")
	if mbArtistCalls != 1 {
		t.Errorf("MB artist called %d times, want 1 (sibling dedup broken)", mbArtistCalls)
	}
	if deezerSearchCalls != 1 {
		t.Errorf("Deezer searched %d times, want 1 (pre-cache hit should skip siblings)", deezerSearchCalls)
	}
}

// rewritingTransport replaces the "__IMAGE__" placeholder in URLs with
// the test server's actual URL. Lets the mock response reference its
// own host without knowing it at fixture-build time.
type rewritingTransport struct {
	base string
	tr   http.RoundTripper
}

func (r rewritingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if strings.Contains(req.URL.String(), "__IMAGE__") {
		newURL := strings.ReplaceAll(req.URL.String(), "__IMAGE__", r.base)
		req2, _ := http.NewRequestWithContext(req.Context(), req.Method, newURL, req.Body)
		req2.Header = req.Header
		return r.tr.RoundTrip(req2)
	}
	return r.tr.RoundTrip(req)
}

// TestArtistImageDedupSkipsSecondDeezerFetch verifies the v1.1 dedup
// behaviour at the ensureArtistImageCached boundary: a SECOND call
// with a different MBID but the SAME artist name must NOT hit Deezer
// a second time. This matters across enricher session restarts when
// MB's release-search returns a different canonical MBID for the
// same artist name (non-deterministic for alternate-name entities).
// Within a single session, artistCache already dedupes by name; the
// name-hashed canonical file is what lets the dedup survive restarts
// without orphaning the prior artist image.
//
// We drive the dedup helper directly (not through Run) so the
// single-session artistCache is not the thing under test — this
// exercises the on-disk canonical + hardlink path.
func TestArtistImageDedupSkipsSecondDeezerFetch(t *testing.T) {
	mbSrv, caaSrv, deezerSrv, deezerCalls := artistFixture(t)
	defer mbSrv.Close()
	defer caaSrv.Close()
	defer deezerSrv.Close()

	dir := t.TempDir()
	artworkDir := filepath.Join(dir, "artwork")
	if err := os.MkdirAll(artworkDir, 0o755); err != nil {
		t.Fatal(err)
	}

	httpClient := &http.Client{Transport: rewritingTransport{base: deezerSrv.URL, tr: http.DefaultTransport}}
	deezerClient := NewDeezerClient(deezerSrv.URL, "t", httpClient, onDeezerSwitches)
	deezerClient.SetAllowedImageHostsForTest([]string{"127.0.0.1"})

	e := NewEnricher(nil,
		NewMusicBrainzClient(mbSrv.URL, "t", nil, onSwitches),
		NewCoverArtClient(caaSrv.URL, "t", nil, onSwitches),
		deezerClient,
		artworkDir)
	e.DeezerMinInterval = 0

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	// First call — cold cache, should hit Deezer (search + image).
	ok, err := e.ensureArtistImageCached(ctx, "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "Artist")
	if err != nil || !ok {
		t.Fatalf("first call failed: ok=%v err=%v", ok, err)
	}
	firstCallCount := atomic.LoadInt32(deezerCalls)
	if firstCallCount == 0 {
		t.Fatal("first call never reached Deezer — fixture misconfigured")
	}

	// Second call with a DIFFERENT MBID for the SAME artist name.
	// Must NOT make any new Deezer request — the name-hashed canonical
	// already exists; just hardlink the new MBID-keyed path.
	ok, err = e.ensureArtistImageCached(ctx, "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", "Artist")
	if err != nil || !ok {
		t.Fatalf("second call failed: ok=%v err=%v", ok, err)
	}
	if got := atomic.LoadInt32(deezerCalls); got != firstCallCount {
		t.Errorf("deezer called %d times on dedup path; expected 0 new calls (was %d before)", got-firstCallCount, firstCallCount)
	}

	// Both MBID-keyed paths must exist so the /v1/artist-image handler
	// can serve either MBID without a cache miss.
	for _, mbid := range []string{
		"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
		"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb",
	} {
		p := ArtistImagePath(artworkDir, mbid)
		if _, err := os.Stat(p); err != nil {
			t.Errorf("MBID-keyed path missing: %s", p)
		}
	}

	// Canonical name-hashed file must exist as the source of the hardlinks.
	namePath := ArtistImagePathByName(artworkDir, "Artist")
	if _, err := os.Stat(namePath); err != nil {
		t.Errorf("canonical name-hashed path missing: %s", namePath)
	}
}

// TestCAAReleaseGroupFallbackSalvagesArtwork verifies that when the
// release-level CAA lookup 404s but the release-group has a front
// cover, the enricher writes the release-group bytes to the RELEASE-
// keyed cache path (so iOS's existing `/v1/artwork/{releaseMBID}`
// request serves it transparently).
func TestCAAReleaseGroupFallbackSalvagesArtwork(t *testing.T) {
	wantBytes := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x52, 0x47} // JPEG-like with RG marker

	mbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"releases":[{"id":"11111111-1111-4111-8111-111111111111","score":100,"title":"Album","artist-credit":[{"name":"Artist"}],"release-group":{"id":"22222222-2222-4222-8222-222222222222","title":"Album","primary-type":"Album"}}]}`)
	}))
	defer mbSrv.Close()

	caaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/release-group/22222222-2222-4222-8222-222222222222/"):
			w.Header().Set("Content-Type", "image/jpeg")
			w.Write(wantBytes)
		case strings.HasPrefix(r.URL.Path, "/release/11111111-1111-4111-8111-111111111111/"):
			http.NotFound(w, r) // release has no CAA cover
		default:
			http.NotFound(w, r)
		}
	}))
	defer caaSrv.Close()

	dir := t.TempDir()
	store, _ := manifest.OpenStore(filepath.Join(dir, "bridge.db"))
	defer store.Close()
	store.UpsertTrack(context.Background(), &manifest.Track{
		Path: "Artist/Album/01.flac", Size: 1, ModTime: time.Now(),
		Artist: "Artist", Album: "Album",
	})

	e := NewEnricher(store,
		NewMusicBrainzClient(mbSrv.URL, "t", nil, onSwitches),
		NewCoverArtClient(caaSrv.URL, "t", nil, onSwitches),
		nil, // no Deezer — artist-image path not exercised here
		filepath.Join(dir, "artwork"))
	run := startEnricherForTest(e)
	defer run.join()
	run.wait(t, OutcomeDone, 1, "track never enriched")

	// The release-MBID-keyed path must contain the bytes the
	// release-group endpoint served (transparent to iOS).
	got, err := os.ReadFile(ArtworkCachePath(filepath.Join(dir, "artwork"), "11111111-1111-4111-8111-111111111111", DefaultCoverSize))
	if err != nil {
		t.Fatalf("release-keyed artwork missing: %v", err)
	}
	if string(got) != string(wantBytes) {
		t.Errorf("artwork bytes mismatch; got %x, want %x", got, wantBytes)
	}
}
