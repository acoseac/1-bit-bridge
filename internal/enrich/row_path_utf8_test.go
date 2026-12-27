package enrich

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// illFormedPath is a file's name from an old Latin-1 disk: 0xE9 is its 'é',
// and not UTF-8. It is written into the database only.
const illFormedPath = "Caf\xe9/01.flac"

// lookedUpAlbum is one album the fake services know, and the row of its track.
type lookedUpAlbum struct {
	path, artist, title string
	release, artistID   string
}

// albumServices are MusicBrainz and the Cover Art Archive for albums, counting
// each lookup by its kind and the album's title.
type albumServices struct {
	albums []lookedUpAlbum
	mu     sync.Mutex
	asked  map[string]int
}

func (a *albumServices) note(kind string, album lookedUpAlbum) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.asked[kind+" of "+album.title]++
}

func (a *albumServices) times(kind string, album lookedUpAlbum) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.asked[kind+" of "+album.title]
}

func (a *albumServices) musicBrainz(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query().Get("query")
	for _, album := range a.albums {
		if !strings.Contains(query, album.artist) {
			continue
		}
		if strings.Contains(r.URL.Path, "artist") {
			a.note("artist search", album)
			fmt.Fprintf(w, `{"artists":[{"id":%q,"score":100,"name":%q}]}`, album.artistID, album.artist)
			return
		}
		a.note("release search", album)
		fmt.Fprintf(w, `{"releases":[{"id":%q,"score":100,"title":%q,"artist-credit":[{"name":%q}]}]}`,
			album.release, album.title, album.artist)
		return
	}
	http.NotFound(w, r)
}

func (a *albumServices) coverArt(w http.ResponseWriter, r *http.Request) {
	for _, album := range a.albums {
		if strings.Contains(r.URL.Path, album.release) {
			a.note("cover", album)
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write([]byte{0xFF, 0xD8, 0xFF, 0xE0})
			return
		}
	}
	http.NotFound(w, r)
}

// TestATrackWhoseNameIsNotUTF8IsFinishedOnce drives the real enricher over two
// tracks, one row a batch, the newer one named in Latin-1. Each batch finishes
// its track, and nothing is looked up twice. Until backlog B1804 the stamp of
// the newer one matched no row, so every batch took that track again and the
// other's turn never came.
func TestATrackWhoseNameIsNotUTF8IsFinishedOnce(t *testing.T) {
	ordinary := lookedUpAlbum{"Plain/01.flac", "Plain Band", "Plain Title",
		"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"}
	illFormed := lookedUpAlbum{illFormedPath, "Latin Band", "Latin Title",
		"cccccccc-cccc-4ccc-8ccc-cccccccccccc", "dddddddd-dddd-4ddd-8ddd-dddddddddddd"}
	services := &albumServices{albums: []lookedUpAlbum{ordinary, illFormed}, asked: map[string]int{}}
	mb := httptest.NewServer(http.HandlerFunc(services.musicBrainz))
	t.Cleanup(mb.Close)
	caa := httptest.NewServer(http.HandlerFunc(services.coverArt))
	t.Cleanup(caa.Close)

	rec := loggingtest.Record(t)
	ctx := context.Background()
	dir := t.TempDir()
	store, err := manifest.OpenStore(filepath.Join(dir, "bridge.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	for _, album := range services.albums {
		if err := store.UpsertTrack(ctx, &manifest.Track{Path: album.path, Size: 1, ModTime: time.Now(),
			Title: "Track", Artist: album.artist, Album: album.title}); err != nil {
			t.Fatal(err)
		}
	}
	e := NewEnricher(store, NewMusicBrainzClient(mb.URL, "t", nil, onSwitches),
		NewCoverArtClient(caa.URL, "t", nil, onSwitches), nil, filepath.Join(dir, "artwork"))
	tuneForTest(e)
	e.BatchLimit = 1
	var ended []string
	e.SetOnOutcomeForTest(func(path string, o Outcome) { ended = append(ended, outcomeName(o)+" "+path) })

	e.turn(ctx)
	e.turn(ctx)

	if want := []string{"done " + illFormed.path, "done " + ordinary.path}; !slices.Equal(ended, want) {
		t.Errorf("two batches of one track ended %q, want %q", ended, want)
	}
	left, err := store.UnenrichedTracks(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Errorf("%d tracks are still to be looked up, want none", len(left))
	}
	for _, album := range services.albums {
		got, err := store.GetTrack(ctx, album.path)
		if err != nil || got == nil {
			t.Fatalf("GetTrack(%q): %v, %v", album.path, got, err)
		}
		if got.MusicBrainzAlbumID != album.release || got.ArtistMBID != album.artistID {
			t.Errorf("the row at %q holds release %q and artist %q, want %q and %q",
				album.path, got.MusicBrainzAlbumID, got.ArtistMBID, album.release, album.artistID)
		}
		if got.ArtworkMBID != album.release {
			t.Errorf("the row at %q holds cover %q, want %q", album.path, got.ArtworkMBID, album.release)
		}
		for _, kind := range []string{"release search", "artist search", "cover"} {
			if n := services.times(kind, album); n != 1 {
				t.Errorf("the %s of %s was made %d times, want once", kind, album.title, n)
			}
		}
	}
	if got := rec.Lines(msgChangedWhileEnriched); len(got) != 0 {
		t.Errorf("a stamp was refused: %q", got)
	}
	if got := rec.Failures(); len(got) != 0 {
		t.Errorf("the run logged %q", got)
	}
}
