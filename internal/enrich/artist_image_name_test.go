package enrich

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

func TestArtistImageQueryName(t *testing.T) {
	for _, tc := range []struct {
		name     string
		res      *SearchResult
		matched  string
		tagged   string
		want     string
		whyIfBad string
	}{
		{
			name:    "canonical name wins",
			res:     &SearchResult{MBID: "m", Title: "Rachel Podger"},
			matched: "Rachel Podger",
			tagged:  "Rachel Podger, Conductor, Brecon Baroque, Ensemble",
			want:    "Rachel Podger",
		},
		{
			name:    "canonical wins even over the rung",
			res:     &SearchResult{MBID: "m", Title: "Zdob și Zdub"},
			matched: "Zdob si Zdub",
			tagged:  "Zdob si Zdub",
			want:    "Zdob și Zdub",
		},
		{
			name:    "falls back to the matched rung when MB sends no name",
			res:     &SearchResult{MBID: "m", Title: ""},
			matched: "Rachel Podger",
			tagged:  "Rachel Podger, Conductor, Brecon Baroque, Ensemble",
			want:    "Rachel Podger",
		},
		{
			name:    "blank-only title is not a name",
			res:     &SearchResult{MBID: "m", Title: "   "},
			matched: "Ennio Morricone",
			tagged:  "Ennio Morricone; Solisti e Orchestre del Cinema Italiano",
			want:    "Ennio Morricone",
		},
		{
			name:    "falls back to the tag when nothing else is known",
			res:     nil,
			matched: "",
			tagged:  "Some Artist",
			want:    "Some Artist",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := artistImageQueryName(tc.res, tc.matched, tc.tagged); got != tc.want {
				t.Errorf("artistImageQueryName = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestResolveArtistFetchesPortraitByCanonicalName is the F4 regression gate.
//
// The artist ladder NARROWS a multi-credit tag before querying: "Rachel
// Podger, Conductor, Brecon Baroque, Ensemble" (34 tracks on the production
// library) resolves through its role-truncated rung, so the MBID names
// Rachel Podger while the tag names four entities. resolveArtist then read
// only res.MBID and handed Deezer the ORIGINAL tag.
//
// That is not merely a worse query. pickDeezerArtist tries exact name, then
// either-direction substring — under which a candidate literally named
// "Brecon Baroque" IS contained in the tag and wins — and failing both
// returns list[0] unconditionally. Whatever comes back is hardlinked to
// Rachel Podger's MBID and served by /v1/artist-image from then on. Before
// the ladder existed this could not happen: MusicBrainz got the same string,
// so a multi-credit tag got no MBID and Deezer was never reached.
func TestResolveArtistFetchesPortraitByCanonicalName(t *testing.T) {
	const (
		tag       = "Rachel Podger, Conductor, Brecon Baroque, Ensemble"
		canonical = "Rachel Podger"
		mbid      = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	)

	// MB answers only the role-truncated rung, exactly as production does.
	mbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q, _ := url.QueryUnescape(r.URL.Query().Get("query"))
		if strings.Contains(q, "Conductor") {
			io.WriteString(w, `{"artists":[]}`)
			return
		}
		io.WriteString(w, `{"artists":[{"id":"`+mbid+`","score":100,"name":"`+canonical+`"}]}`)
	}))
	defer mbSrv.Close()

	// Each result's picture loads, and its bytes say whose it is.
	jpeg := func(path string) []byte { return append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, path...) }
	var mu sync.Mutex
	var deezerQueries, pictures []string
	deezerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if strings.Contains(r.URL.Path, "search") {
			deezerQueries = append(deezerQueries, r.URL.Query().Get("q"))
			// The hazard in miniature: beside the artist the MBID belongs
			// to, an ensemble the tag names and an artist of the tag's
			// whole name, whom a search by the tag would find.
			io.WriteString(w, `{"data":[
				{"id":1,"name":"Brecon Baroque","picture_xl":"http://`+r.Host+`/ensemble.jpg","picture_big":""},
				{"id":2,"name":"`+canonical+`","picture_xl":"http://`+r.Host+`/artist.jpg","picture_big":""},
				{"id":3,"name":"`+tag+`","picture_xl":"http://`+r.Host+`/tag.jpg","picture_big":""}
			]}`)
			return
		}
		pictures = append(pictures, r.URL.Path)
		w.Write(jpeg(r.URL.Path))
	}))
	defer deezerSrv.Close()

	dir := t.TempDir()
	store, err := manifest.OpenStore(filepath.Join(dir, "bridge.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer func() { _ = store.Close() }()

	deezer := NewDeezerClient(deezerSrv.URL, "t", nil, onDeezerSwitches)
	deezer.SetAllowedImageHostsForTest([]string{"127.0.0.1"})
	art := filepath.Join(dir, "artwork")
	e := NewEnricher(store, NewMusicBrainzClient(mbSrv.URL, "t", nil, onSwitches), nil, deezer, art)
	e.MBMinInterval = 0
	e.DeezerMinInterval = 0

	tr := &manifest.Track{Path: "x.flac", Size: 1, ModTime: time.Now(), Artist: tag}
	if err := e.resolveArtist(context.Background(), tr); err != nil {
		t.Fatalf("resolveArtist: %v", err)
	}
	if tr.ArtistMBID != mbid {
		t.Fatalf("ArtistMBID = %q, want the ladder-resolved %q", tr.ArtistMBID, mbid)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(deezerQueries) != 1 {
		t.Fatalf("Deezer search queries = %q, want exactly one", deezerQueries)
	}
	if deezerQueries[0] != canonical {
		t.Errorf("Deezer searched %q; the portrait is cached under the MBID for %q, "+
			"so the name handed to Deezer must describe the SAME entity — the raw "+
			"tag names four", deezerQueries[0], canonical)
	}
	if want := []string{"/artist.jpg"}; !slices.Equal(pictures, want) {
		t.Errorf("Deezer was asked for the pictures %q, want %q, the artist's own alone", pictures, want)
	}
	for _, p := range []string{ArtistImagePath(art, mbid), ArtistImagePathByName(art, canonical)} {
		if got, err := os.ReadFile(p); err != nil || !bytes.Equal(got, jpeg("/artist.jpg")) {
			t.Errorf("%s holds %q (err %v), want the artist's own picture", filepath.Base(p), got, err)
		}
	}
	if p := ArtistImagePathByName(art, tag); fileExists(p) {
		t.Errorf("a portrait is stored under the raw tag's name, at %s", filepath.Base(p))
	}
}

// TestFetchRecoveredArtistImageSkipsWhenTheMBIDIsNotTheFingerprints is the
// acoustic-side twin. applyAcousticFallback deliberately does NOT overwrite
// an artist the text path already resolved, so this function could be
// reached pairing a TEXT-resolved MBID with the fingerprint's name — the
// same mismatch, inverted.
func TestFetchRecoveredArtistImageSkipsWhenTheMBIDIsNotTheFingerprints(t *testing.T) {
	// Deezer knows the fingerprint's artist by the name asked for, with a
	// picture that loads.
	deezerSrv := newCountingUpstream(t, func(u *countingUpstream, w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "search") {
			io.WriteString(w, `{"data":[{"id":1,"name":"Somebody Else","picture_xl":"`+u.srv.URL+`/x.jpg","picture_big":""}]}`)
			return
		}
		w.Write(switchJPEG)
	})

	dir := t.TempDir()
	store, err := manifest.OpenStore(filepath.Join(dir, "bridge.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer func() { _ = store.Close() }()

	deezer := NewDeezerClient(deezerSrv.srv.URL, "t", nil, onDeezerSwitches)
	deezer.SetAllowedImageHostsForTest([]string{"127.0.0.1"})
	art := filepath.Join(dir, "artwork")
	e := NewEnricher(store, nil, nil, deezer, art)
	e.DeezerMinInterval = 0

	textMBID := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	fpMBID := "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"

	// The text path owns the MBID; the fingerprint names a different entity.
	tr := &manifest.Track{Path: "x.flac", ArtistMBID: textMBID}
	e.fetchRecoveredArtistImage(context.Background(), tr,
		AcousticMatch{ArtistMBID: fpMBID, ArtistName: "Somebody Else"})
	if got := deezerSrv.requests(); len(got) != 0 {
		t.Fatalf("Deezer was asked %q; a name that does not describe the MBID it "+
			"will be hardlinked under must not be searched", got)
	}

	// The genuine recovery path — MBID and name from the same match — still
	// fetches: one search, one picture, the portrait stored under that MBID.
	tr2 := &manifest.Track{Path: "y.flac", ArtistMBID: fpMBID}
	e.fetchRecoveredArtistImage(context.Background(), tr2,
		AcousticMatch{ArtistMBID: fpMBID, ArtistName: "Somebody Else"})
	want := []string{"GET /search/artist?q=Somebody+Else&limit=5", "GET /x.jpg"}
	if got := deezerSrv.requests(); !slices.Equal(got, want) {
		t.Errorf("the recovered artist's portrait was asked for by %q, want %q", got, want)
	}
	if got, err := os.ReadFile(ArtistImagePath(art, fpMBID)); err != nil || !bytes.Equal(got, switchJPEG) {
		t.Errorf("the recovered artist's portrait is %q (err %v), want the picture Deezer gave", got, err)
	}
	if fileExists(ArtistImagePath(art, textMBID)) {
		t.Error("a portrait is stored under the MBID the fingerprint did not name")
	}
}
