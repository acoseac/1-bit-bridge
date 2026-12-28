package enrich

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// TestArtistCacheHitUsesCanonicalNameForDeezer pins the artistCache VALUE
// contract: it stores `<mbid>\x00<canonicalName>`, so a sibling track that
// hits the cache queries Deezer under the name MusicBrainz actually matched
// — not the raw multi-credit tag.
//
// Why this needs its own test rather than riding the existing F4 coverage:
// the F4 fix only touched the cache-MISS path, where `resolveArtist` has
// `res.Title` in hand. On a HIT the function used to fall back to `t.Artist`,
// which is exactly the multi-credit tag F4 exists to keep away from Deezer.
//
// The window is real but narrow, which is why the fixture has to construct
// it deliberately: a cache hit normally means a sibling already cached the
// portrait on disk (so `ensureArtistImageCached` returns before the name is
// read) or Deezer had none (so `deezerNegCache` short-circuits). Neither
// holds when the sibling's IMAGE fetch failed transiently — no file, no
// negative entry — so the retry goes out under whatever name this path
// supplies. `pickDeezerArtist` takes a result by that name, so the tag finds
// nobody, or an artist of that other name, and SOME OTHER artist's portrait
// is then filed under this MBID, which `/v1/artist-image/{mbid}` serves until
// the cache is cleared.
func TestArtistCacheHitUsesCanonicalNameForDeezer(t *testing.T) {
	const (
		taggedArtist   = "Rachel Podger, Conductor"
		canonicalName  = "Rachel Podger"
		artistMBID     = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
		releaseMBIDVal = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	)

	mbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/release/"):
			fmt.Fprintf(w, `{"releases":[{"id":%q,"score":100,"title":"Album","artist-credit":[{"name":%q}]}]}`,
				releaseMBIDVal, canonicalName)
		case strings.Contains(r.URL.Path, "/artist/"):
			// The ladder queries the role-truncated name; MB answers with
			// its canonical form, which is what must reach Deezer.
			fmt.Fprintf(w, `{"artists":[{"id":%q,"score":100,"name":%q}]}`, artistMBID, canonicalName)
		}
	}))
	defer mbSrv.Close()

	caaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte{0xFF, 0xD8, 0xFF})
	}))
	defer caaSrv.Close()

	// Every Deezer artist search is recorded; the IMAGE fetch always fails
	// so no portrait is ever cached and no negative entry is recorded —
	// that is what keeps the name-dependent path live for the second track.
	var mu sync.Mutex
	var searchQueries []string
	var deezerBase string
	deezerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/search/artist") {
			mu.Lock()
			searchQueries = append(searchQueries, r.URL.Query().Get("q"))
			mu.Unlock()
			fmt.Fprintf(w, `{"data":[{"id":1,"name":%q,"picture_xl":%q}]}`,
				canonicalName, deezerBase+"/pic.jpg")
			return
		}
		// Transient image failure: nothing lands on disk.
		w.WriteHeader(http.StatusInternalServerError)
		io.WriteString(w, "boom")
	}))
	deezerBase = deezerSrv.URL
	defer deezerSrv.Close()

	dir := t.TempDir()
	store, err := manifest.OpenStore(filepath.Join(dir, "bridge.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	// Two tracks sharing the artist tag: the first populates artistCache,
	// the second must take the hit path.
	for _, p := range []string{"a.flac", "b.flac"} {
		if err := store.UpsertTrack(context.Background(), &manifest.Track{
			Path: p, Size: 1, ModTime: time.Now(),
			Artist: taggedArtist, Album: "Album",
		}); err != nil {
			t.Fatal(err)
		}
	}

	deezerClient := NewDeezerClient(deezerSrv.URL, "t", nil, onDeezerSwitches)
	deezerClient.http.Transport = rewritingTransport{base: deezerSrv.URL, tr: http.DefaultTransport}
	deezerClient.SetAllowedImageHostsForTest([]string{"127.0.0.1"})

	e := NewEnricher(store,
		NewMusicBrainzClient(mbSrv.URL, "t", nil, onSwitches),
		NewCoverArtClient(caaSrv.URL, "t", nil, onSwitches),
		deezerClient,
		filepath.Join(dir, "artwork"))
	tuneForTest(e)
	// The failed fetch holds the name back for a minute (backlog B761), on a
	// clock the test moves: the sibling that hits the cache inside that minute
	// asks nothing, and one that hits it once it is due asks by the canonical
	// name.
	var now atomic.Int64
	now.Store(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).UnixNano())
	e.SetClockForTest(func() time.Time { return time.Unix(0, now.Load()) })
	queries := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), searchQueries...)
	}
	ctx := context.Background()
	e.turn(ctx)
	if got := queries(); len(got) != 1 || got[0] != canonicalName {
		t.Fatalf("Deezer searched %q before the failed fetch's backoff ended, want the canonical %q once", got, canonicalName)
	}
	now.Add(int64(2 * time.Minute))
	if err := store.UpsertTrack(ctx, &manifest.Track{Path: "c.flac", Size: 1, ModTime: time.Now(), Artist: taggedArtist, Album: "Album"}); err != nil {
		t.Fatal(err)
	}
	e.turn(ctx)
	if got := queries(); len(got) != 2 || got[1] != canonicalName {
		t.Errorf("Deezer searched %q; once due, the cache-hit sibling must ask by the canonical %q, not the tag %q",
			got, canonicalName, taggedArtist)
	}
}

// TestArtistCacheValueDecodesLegacyBareMBID pins the decode's tolerance for a
// value carrying no NUL separator. Nothing writes that shape today, but the
// decode is the only reader of the cache and a bare MBID must not be
// misparsed into an empty MBID plus a garbage name.
func TestArtistCacheValueDecodesLegacyBareMBID(t *testing.T) {
	const mbid = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"

	gotMBID, gotName := decodeArtistCacheValue(mbid, "fallback")
	if gotMBID != mbid {
		t.Errorf("mbid = %q, want %q", gotMBID, mbid)
	}
	if gotName != "fallback" {
		t.Errorf("name = %q, want the caller's fallback %q", gotName, "fallback")
	}

	gotMBID, gotName = decodeArtistCacheValue(mbid+"\x00Canonical", "fallback")
	if gotMBID != mbid {
		t.Errorf("encoded mbid = %q, want %q", gotMBID, mbid)
	}
	if gotName != "Canonical" {
		t.Errorf("encoded name = %q, want %q", gotName, "Canonical")
	}

	// An empty name half must not blank the caller's fallback.
	gotMBID, gotName = decodeArtistCacheValue(mbid+"\x00", "fallback")
	if gotMBID != mbid || gotName != "fallback" {
		t.Errorf("empty-name half = (%q, %q), want (%q, %q)", gotMBID, gotName, mbid, "fallback")
	}
}
