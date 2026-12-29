package main

import (
	"context"
	"database/sql"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/dsn"
	"github.com/acoseac/1-bit-bridge/internal/enrich"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// karajanMBID is the artist id the two tests' library holds.
const karajanMBID = "aaaaaaaa-1111-4111-8111-111111111111"

// seedStoredArtistIDs fills the database at path with a library enriched before
// B1825: Karajan's own track, and one of a soprano's on an album of Karajan's,
// each with Karajan's artist id.
func seedStoredArtistIDs(t *testing.T, path string) {
	t.Helper()
	store, err := manifest.OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	tracks := []*manifest.Track{
		{Path: "K/Arias/1.flac", Size: 1, ModTime: time.Unix(1_700_000_000, 0), Artist: "Obscure Soprano", AlbumArtist: "Karajan", Album: "Arias"},
		{Path: "K/Overtures/1.flac", Size: 1, ModTime: time.Unix(1_700_000_000, 0), Artist: "Karajan", AlbumArtist: "Karajan", Album: "Overtures"},
	}
	if err := store.UpsertTrackBatch(ctx, tracks); err != nil {
		t.Fatal(err)
	}
	for _, in := range tracks {
		tr, err := store.GetTrack(ctx, in.Path)
		if err != nil || tr == nil {
			t.Fatalf("GetTrack(%s) = %v, %v", in.Path, tr, err)
		}
		tr.ArtistMBID = karajanMBID
		if err := store.MarkEnriched(ctx, tr); err != nil {
			t.Fatal(err)
		}
	}
}

// storedArtistID is the version and the artist id of the row at file in the
// database at path, "" for no id.
func storedArtistID(t *testing.T, path, file string) (version int64, id string) {
	t.Helper()
	db, err := sql.Open("sqlite", dsn.File(path, "_pragma=busy_timeout(5000)"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.QueryRow(`SELECT indexed_at, COALESCE(json_extract(tags_json, '$.artistMBID'), '') FROM tracks WHERE path = ?`, file).Scan(&version, &id); err != nil {
		t.Fatal(err)
	}
	return version, id
}

// TestWrongArtistIDsReadsTheStore: the list serve hands the enricher names the
// soprano's row, at its version and with its id, and not Karajan's own (backlog
// B1911b).
func TestWrongArtistIDsReadsTheStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bridge.db")
	seedStoredArtistIDs(t, path)
	version, _ := storedArtistID(t, path, "K/Arias/1.flac")
	store, err := manifest.OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	got, err := wrongArtistIDs(context.Background(), store)
	want := []enrich.StoredArtistID{{Path: "K/Arias/1.flac", IndexedAt: version, ArtistMBID: karajanMBID}}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("wrongArtistIDs = %v, %v, want %v", got, err, want)
	}
}

// TestServeLooksStoredArtistIDsUpAgain boots the real serve over that library, its
// files gone. While the scanner has a scan under way the enricher's turns ask
// MusicBrainz nothing; after it, the soprano is asked for once, and her track,
// which MusicBrainz does not know her by, has no artist id (backlog B1911b).
func TestServeLooksStoredArtistIDsUpAgain(t *testing.T) {
	persistentMedium(t)
	mirror := newSwitchCounter(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"artists":[]}`) })
	var path string
	seed := func(lib string) {
		dataDir := filepath.Join(filepath.Dir(lib), "data")
		if err := os.MkdirAll(dataDir, 0o755); err != nil {
			t.Fatal(err)
		}
		path = manifest.DefaultDBPath(dataDir)
		seedStoredArtistIDs(t, path)
	}
	var turns atomic.Int64
	var scanner atomic.Pointer[manifest.Scanner]
	yaml := "mdns:\n  enabled: false\ntailscale:\n  mode: disabled\nupdate:\n  checkEnabled: false\noutput:\n  mpd: off\n" +
		"enrich:\n  deezerEnabled: false\n  musicbrainzBaseURL: " + mirror.srv.URL + "/ws/2\n  coverArtBaseURL: " + mirror.srv.URL + "/caa\n"
	b := startConsoleBridge(t, yaml, seed, func(o *serveOpts) {
		o.enricherPoll = 10 * time.Millisecond
		o.enricherBoot = func(e *enrich.Enricher) { e.SetOnIdleForTest(func() { turns.Add(1) }) }
		o.scannerBoot = func(s *manifest.Scanner) {
			s.MarkScanInFlightForTests(true)
			scanner.Store(s)
		}
	})
	untilServed(t, func() bool { return turns.Load() >= 5 }, "five turns of the enricher")
	if got := mirror.requests(); len(got) != 0 {
		t.Errorf("MusicBrainz was asked %q while a scan was under way", got)
	}
	scanner.Load().MarkScanInFlightForTests(false)
	untilServed(t, func() bool { _, id := storedArtistID(t, path, "K/Arias/1.flac"); return id == "" }, "the soprano's row to lose its id")
	if _, id := storedArtistID(t, path, "K/Overtures/1.flac"); id != karajanMBID {
		t.Errorf("Karajan's own row has the artist id %q, want %q", id, karajanMBID)
	}
	if got := mirror.requests(); len(got) != 1 || !strings.Contains(got[0], "/ws/2/artist/?query=artist%3A%22Obscure+Soprano%22") {
		t.Errorf("MusicBrainz was asked %q, want one search for the soprano\n%s", got, b.stderr.String())
	}
}
