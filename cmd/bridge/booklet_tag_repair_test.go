package main

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/atlasharvest"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

const (
	repairedRelease = "17971797-1797-4797-8797-179717971797"
	repairedEtag    = "the-booklet"
	repairedSong    = "Band/Album/01 One.flac"
)

// seedAnUntaggedSong leaves in store what an earlier run leaves of a renamed
// album: a known booklet, downloaded, and a song of its release whose row,
// new since then, does not have its tag.
func seedAnUntaggedSong(t *testing.T, store *manifest.Store, size int64, modTime time.Time) {
	t.Helper()
	ctx := context.Background()
	song := &manifest.Track{Path: repairedSong, Size: size, ModTime: modTime,
		Artist: "Band", Album: "Album", MusicBrainzAlbumID: repairedRelease}
	if err := store.UpsertTrack(ctx, song); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertBookletAvailability(ctx, repairedRelease, true, repairedEtag, 1024); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkBookletFetched(ctx, repairedRelease); err != nil {
		t.Fatal(err)
	}
}

// TestTheBookletTagRepairReachesTheStoreAndItsScanner: the adapter hands the
// repair's two reads to the store, their failures included, and the client's
// guard for it is the scanner's ScanInFlight, which covers a scan of one
// folder. The orphan clean-up beside it keeps IsScanning, a whole scan alone
// (backlog B1797).
func TestTheBookletTagRepairReachesTheStoreAndItsScanner(t *testing.T) {
	store, err := manifest.OpenStore(filepath.Join(t.TempDir(), "bridge.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	seedAnUntaggedSong(t, store, 1, time.Unix(0, 0))
	ctx := context.Background()
	var sink atlasharvest.BookletSink = bookletSinkAdapter{store: store}

	want := []atlasharvest.BookletFetchItem{{ReleaseMBID: repairedRelease, Etag: repairedEtag}}
	if got, err := sink.BookletTagsToRepair(ctx); err != nil || !slices.Equal(got, want) {
		t.Errorf("the adapter names %+v to repair (%v), want %+v", got, err, want)
	}
	wantMark, _, err := store.LibraryWatermark(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok, err := sink.LibraryWatermark(ctx); err != nil || !ok || got != wantMark {
		t.Errorf("the adapter's watermark is %d (found: %t, %v), want the store's %d", got, ok, err, wantMark)
	}
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := sink.BookletTagsToRepair(stopped); !errors.Is(err, context.Canceled) {
		t.Errorf("a read that was stopped answered %v, want the store's error", err)
	}
	if _, _, err := sink.LibraryWatermark(stopped); !errors.Is(err, context.Canceled) {
		t.Errorf("a watermark that was stopped answered %v, want the store's error", err)
	}

	fields := harvestClientFields(t)
	for field, want := range map[string]string{
		"ScanInFlight":   "scanner.ScanInFlight",
		"ScanInProgress": "scanner.IsScanning",
	} {
		if got := fields[field]; got != want {
			t.Errorf("runServe gives the harvest client %q as %s, want %s", got, field, want)
		}
	}
}

// harvestClientFields is the source of each field main.go's one
// atlasharvest.Client literal sets, by its name.
func harvestClientFields(t *testing.T) map[string]string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	literals, fields := 0, map[string]string{}
	ast.Inspect(f, func(n ast.Node) bool {
		lit, ok := n.(*ast.CompositeLit)
		if !ok || lit.Type == nil || types.ExprString(lit.Type) != "atlasharvest.Client" {
			return true
		}
		literals++
		for _, el := range lit.Elts {
			if kv, ok := el.(*ast.KeyValueExpr); ok {
				fields[types.ExprString(kv.Key)] = types.ExprString(kv.Value)
			}
		}
		return true
	})
	if literals != 1 {
		t.Fatalf("main.go has %d atlasharvest.Client literals, want the one this test reads", literals)
	}
	return fields
}

// untilServe waits until serve has come to what cond asks for, or the test's
// deadline.
func untilServe(t *testing.T, b *consoleBridge, what string, cond func() bool) {
	t.Helper()
	for deadline := serveGiveUpTime(t); !cond(); time.Sleep(5 * time.Millisecond) {
		if !deadline.IsZero() && time.Now().After(deadline) {
			t.Fatalf("serve has not come to %s; stderr=%s\nserve's goroutines:\n%s", what, b.stderr.String(), serveStacks())
		}
	}
}

// TestServeGivesAKnownBookletBackToItsSong: serve starts over a library whose
// booklet an earlier run found and whose song does not have its tag. The song
// advertises the booklet again on /v1/manifest, with Atlas asked about no
// booklet.
//
// Atlas holds the worker at its first request until serve's first scan has
// ended. A scan that began during the repair would end it, and the next one
// comes five minutes later.
func TestServeGivesAKnownBookletBackToItsSong(t *testing.T) {
	persistentMedium(t)
	logs := loggingtest.Record(t)
	scanned := make(chan struct{})
	atlas := &switchCounter{hold: func(r *http.Request) {
		select {
		case <-scanned:
		case <-r.Context().Done():
		}
	}}
	atlas.srv = httptest.NewTLSServer(atlas.handler(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/atlas/harvest/submit":
			_, _ = io.WriteString(w, `{"accepted":1,"rejected":0}`)
		case "/v1/atlas/harvest/results":
			_, _ = io.WriteString(w, `{"results":[],"nextCursor":0}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(atlas.srv.Close)

	b := startConsoleBridge(t, "atlas:\n  enabled: true\n  harvestEnabled: true\nenrich:\n  enabled: false\n", func(lib string) {
		path := filepath.Join(lib, filepath.FromSlash(repairedSong))
		writeFLACFixture(t, path, "ARTIST=Band", "ALBUM=Album", "TITLE=One", "MUSICBRAINZ_ALBUMID="+repairedRelease)
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		dataDir := filepath.Join(filepath.Dir(lib), "data")
		if err := os.MkdirAll(dataDir, 0o700); err != nil {
			t.Fatal(err)
		}
		state, err := atlasharvest.OpenStateStore(harvestStatePath(dataDir))
		if err != nil {
			t.Fatal(err)
		}
		if err := state.SetCredential("bh-token", atlas.srv.URL, time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		store, err := manifest.OpenStore(manifest.DefaultDBPath(dataDir))
		if err != nil {
			t.Fatal(err)
		}
		seedAnUntaggedSong(t, store, info.Size(), info.ModTime())
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
	}, func(o *serveOpts) {
		o.harvestHTTP = atlas.srv.Client()
		o.harvestPoll = 20 * time.Millisecond
	})

	untilServe(t, b, "the worker's first request and the end of its first scan", func() bool {
		var stats struct {
			IsScanning   bool       `json:"isScanning"`
			LastFullScan *time.Time `json:"lastFullScan"`
		}
		getJSON(t, b.console, b.adminBase+"/api/stats", "", &stats)
		return stats.LastFullScan != nil && !stats.IsScanning && atlas.count() > 0
	})
	const repaired = "atlasharvest.booklet_tags_repaired"
	if early := logs.Lines(repaired); len(early) != 0 {
		t.Fatalf("the worker, held at its first request, wrote %q", early)
	}
	close(scanned)
	untilServe(t, b, "the repair", func() bool { return len(logs.Lines(repaired)) > 0 })

	var library struct {
		Tracks []struct {
			Path       string `json:"path"`
			BookletTag string `json:"bookletTag"`
		} `json:"tracks"`
	}
	getJSON(t, b.phone, b.apiBase+"/v1/manifest", mintedToken(t, b), &library)
	if len(library.Tracks) != 1 || library.Tracks[0].Path != repairedSong || library.Tracks[0].BookletTag != repairedEtag {
		t.Errorf("the phone is given %+v, want the one song with its booklet's tag %q", library.Tracks, repairedEtag)
	}
	if n := atlas.asked("POST /v1/atlas/harvest/booklets/check"); n != 0 {
		t.Errorf("Atlas was asked about booklets %d time(s), and it was known already", n)
	}
}
