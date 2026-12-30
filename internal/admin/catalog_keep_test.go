package admin

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/dsn"
	"github.com/acoseac/1-bit-bridge/internal/librarycat"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// countCatalogBuilds counts the catalog's builds from here on. Its cleanup
// waits for a refresh still under way before it takes the hook away, which that
// refresh reads.
func countCatalogBuilds(t *testing.T, srv *Server) *atomic.Int64 {
	t.Helper()
	builds := new(atomic.Int64)
	catalogBuiltHookForTests = func() { builds.Add(1) }
	t.Cleanup(func() {
		srv.WaitForCatalogRefresh()
		catalogBuiltHookForTests = nil
	})
	return builds
}

// readCatalog is what a reader of the player's pages gets now.
func readCatalog(t *testing.T, srv *Server) *librarycat.Catalog {
	t.Helper()
	cat, err := srv.libraryCatalog(context.Background())
	if err != nil {
		t.Fatalf("library catalog: %v", err)
	}
	return cat
}

// readBesideABuild is what a reader gets while the test holds a build. One that
// waits for that build fails the test, and does not hang it.
func readBesideABuild(t *testing.T, srv *Server) *librarycat.Catalog {
	t.Helper()
	var cat *librarycat.Catalog
	var err error
	answered := make(chan struct{})
	go func() {
		defer close(answered)
		cat, err = srv.libraryCatalog(context.Background())
	}()
	waitClosed(t, answered, "the reader's answer while a build is under way")
	if err != nil {
		t.Fatalf("library catalog: %v", err)
	}
	return cat
}

// fullScan runs one full scan and moves the epoch after it, as serve does.
func fullScan(t *testing.T, srv *Server) {
	t.Helper()
	if _, err := srv.deps.Scanner.Scan(context.Background()); err != nil {
		t.Fatalf("full scan: %v", err)
	}
	srv.InvalidateLibraryCatalog()
}

// ageCatalog puts the stored catalog's build past catalogCacheTTL.
func ageCatalog(t *testing.T, srv *Server) time.Time {
	t.Helper()
	c := srv.catalog.Load()
	if c == nil {
		t.Fatal("no catalog is stored")
	}
	old := *c
	old.builtAt = time.Now().Add(-2 * catalogCacheTTL)
	srv.catalog.Store(&old)
	return old.builtAt
}

// TestAFullScanThatChangedNothingKeepsTheCatalog: the epoch moves at the end of
// every successful full scan, and most of those found nothing new. The reader
// after one of them gets the catalog that stood, with no build before the
// answer, scan after scan, and the time it was built stays as it was, so that
// the clock's own refresh still comes.
func TestAFullScanThatChangedNothingKeepsTheCatalog(t *testing.T) {
	srv, root := newSpellingServer(t)
	seedAndScan(t, srv, root, albumA, albumB)
	first := readCatalog(t, srv)
	builtAt := srv.catalog.Load().builtAt
	builds := countCatalogBuilds(t, srv)

	for scan := range 2 {
		fullScan(t, srv)
		if readCatalog(t, srv) != first {
			t.Fatalf("idle scan %d: the reader got another catalog than the one that stood", scan+1)
		}
		kept := srv.catalog.Load()
		if kept.epoch != srv.catalogEpoch.Load() {
			t.Errorf("idle scan %d: the catalog kept stands at epoch %d, want %d",
				scan+1, kept.epoch, srv.catalogEpoch.Load())
		}
		if !kept.builtAt.Equal(builtAt) {
			t.Errorf("idle scan %d: the catalog kept says it was built at %v, want %v, when it was built",
				scan+1, kept.builtAt, builtAt)
		}
	}
	if n := builds.Load(); n != 0 {
		t.Errorf("two scans that changed nothing cost %d builds, want none", n)
	}
}

// TestAFullScanThatChangedASongMakesANewCatalog takes the three things a scan
// can find: a song that is new, one whose tags changed and one that is gone.
// Each costs one build, and the first reader after the scan has its result.
func TestAFullScanThatChangedASongMakesANewCatalog(t *testing.T) {
	song := func(album string) map[string]string {
		return map[string]string{"TITLE": "Song", "ARTIST": "Band", "ALBUM": album}
	}
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, root string)
		want   []string
	}{
		{"a new song", func(t *testing.T, root string) {
			writeTaggedFLAC(t, root, "Band/Three/01.flac", song("Three"))
		}, []string{"One", "Three", "Two"}},
		{"a song whose tags changed", func(t *testing.T, root string) {
			writeTaggedFLAC(t, root, "Band/Two/01.flac", song("Renamed"))
		}, []string{"One", "Renamed"}},
		{"a song that is gone", func(t *testing.T, root string) {
			if err := os.Remove(filepath.Join(root, "Band", "Two", "01.flac")); err != nil {
				t.Fatal(err)
			}
		}, []string{"One"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, root := newSpellingServer(t)
			srv.deps.Scanner.SetDeleteThreshold(1)
			writeTaggedFLAC(t, root, "Band/One/01.flac", song("One"))
			writeTaggedFLAC(t, root, "Band/Two/01.flac", song("Two"))
			fullScan(t, srv)
			readCatalog(t, srv)
			builds := countCatalogBuilds(t, srv)

			tc.change(t, root)
			fullScan(t, srv)
			var titles []string
			for _, a := range readCatalog(t, srv).Albums {
				titles = append(titles, a.Title)
			}
			slices.Sort(titles)
			if !slices.Equal(titles, tc.want) {
				t.Errorf("the catalog after the scan lists %q, want %q", titles, tc.want)
			}
			if n := builds.Load(); n != 1 {
				t.Errorf("the scan cost %d builds, want 1", n)
			}
		})
	}
}

// TestAWatermarkThatCannotBeReadKeepsNoCatalog: a catalog is kept on the word
// of two readings of the store's watermark, one from before its build and one
// from now. Where either could not be made there is nothing to compare, two
// failures are not two equal readings, and the epoch means a build as before.
func TestAWatermarkThatCannotBeReadKeepsNoCatalog(t *testing.T) {
	for _, tc := range []struct {
		name            string
		atBuild, atRead bool // whether the watermark can be read then
	}{
		{"not read before the build", false, true},
		{"not read after the scan", true, false},
		{"read neither time", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, root := newSpellingServer(t)
			seedAndScan(t, srv, root, albumA)
			db, err := sql.Open("sqlite", dsn.File(
				manifest.DefaultDBPath(srv.deps.CfgHolder.Load().DataDir), "_pragma=busy_timeout(5000)"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			// The watermark's query reads the deletion journal, which the
			// catalog does not: with that table away the one fails and the
			// other is built.
			readable := true
			setReadable := func(want bool) {
				t.Helper()
				if want == readable {
					return
				}
				rename := `ALTER TABLE manifest_deletions RENAME TO manifest_deletions_away`
				if want {
					rename = `ALTER TABLE manifest_deletions_away RENAME TO manifest_deletions`
				}
				if _, err := db.Exec(rename); err != nil {
					t.Fatal(err)
				}
				readable = want
				if _, _, err := srv.deps.Manifest.LibraryWatermark(context.Background()); (err == nil) != want {
					t.Fatalf("the watermark can be read: %v (%v), want %v", err == nil, err, want)
				}
			}

			setReadable(tc.atBuild)
			first := readCatalog(t, srv)
			builds := countCatalogBuilds(t, srv)
			setReadable(tc.atRead)
			srv.InvalidateLibraryCatalog()
			if readCatalog(t, srv) == first {
				t.Error("the catalog was kept with nothing to say that the library had not changed")
			}
			if n := builds.Load(); n != 1 {
				t.Errorf("the reader's answer cost %d builds, want 1", n)
			}
		})
	}
}

// TestAnOldCatalogAfterAnIdleScanIsServedAndRefreshedBehind: a scan comes every
// six hours and a catalog is old after five minutes, so at a scan's end both
// the epoch and the clock are usually past. Nothing changed, so the reader has
// the old one at once, with the build of the next still under way behind.
func TestAnOldCatalogAfterAnIdleScanIsServedAndRefreshedBehind(t *testing.T) {
	srv, root := newSpellingServer(t)
	seedAndScan(t, srv, root, albumA)
	first := readCatalog(t, srv)
	builtAt := ageCatalog(t, srv)

	builds, _, letGo := holdCatalogBuilds(t, srv)
	fullScan(t, srv)
	if readBesideABuild(t, srv) != first {
		t.Fatal("the reader got another catalog than the one that stood")
	}
	if kept := srv.catalog.Load(); !kept.builtAt.Equal(builtAt) {
		t.Errorf("the catalog kept says it was built at %v, want %v: its refresh would never come", kept.builtAt, builtAt)
	}

	letGo()
	srv.WaitForCatalogRefresh()
	if n := builds.Load(); n != 1 {
		t.Errorf("%d builds ran behind the answer, want 1", n)
	}
	if readCatalog(t, srv) == first {
		t.Error("the refresh behind the answer left the old catalog standing")
	}
}

// TestASongWrittenDuringABuildIsInTheNextCatalog: the watermark a catalog
// stands on is the one from before its build. The song here lands between the
// fold's end and the catalog's being stored, and nothing moves the epoch for
// it, so the epoch's own check stores that catalog as current. Once the epoch
// moves the song has to be there: a watermark read after the fold would hold
// the song's own stamp and find that nothing had changed.
func TestASongWrittenDuringABuildIsInTheNextCatalog(t *testing.T) {
	srv, root := newSpellingServer(t)
	seedAndScan(t, srv, root, albumA)
	builds := countCatalogBuilds(t, srv)
	count := catalogBuiltHookForTests
	var writeErr error
	catalogBuiltHookForTests = func() {
		if count(); builds.Load() == 1 {
			writeErr = srv.deps.Manifest.UpsertTrackBatch(context.Background(),
				[]*manifest.Track{{Path: albumB, Size: 1}})
		}
	}

	wantCatalog(t, srv, "whose build began before the song", albumA)
	if writeErr != nil {
		t.Fatalf("write the song: %v", writeErr)
	}
	if c := srv.catalog.Load(); c == nil || c.epoch != srv.catalogEpoch.Load() {
		t.Fatal("the build was not stored as current, so the epoch's own check hides what this asks")
	}
	srv.InvalidateLibraryCatalog()
	wantCatalog(t, srv, "after the epoch moved", albumA, albumB)
	if n := builds.Load(); n != 2 {
		t.Errorf("%d builds, want 2", n)
	}
}

// tellsWhenAsked calls tell whenever anybody asks its context for an error,
// which a reader does once it has read the watermark: between its look at the
// stored catalog and its storing that one again, or asking for a build.
type tellsWhenAsked struct {
	context.Context
	tell func()
}

func (c tellsWhenAsked) Err() error {
	c.tell()
	return c.Context.Err()
}

// TestABuildThatEndsWhileACatalogIsKeptWins: a reader keeps the catalog it
// found by storing it again under the new epoch, and a build may have stored a
// newer one since the reader looked. The newer one stands, and the reader gets
// it too.
func TestABuildThatEndsWhileACatalogIsKeptWins(t *testing.T) {
	srv, root := newSpellingServer(t)
	seedAndScan(t, srv, root, albumA)
	first := readCatalog(t, srv)
	builds := countCatalogBuilds(t, srv)
	srv.InvalidateLibraryCatalog()

	newer := &cachedCatalog{
		cat: &librarycat.Catalog{}, epoch: srv.catalogEpoch.Load(), builtAt: time.Now(),
		watermark: srv.catalog.Load().watermark,
	}
	ctx := tellsWhenAsked{context.Background(), sync.OnceFunc(func() { srv.catalog.Store(newer) })}
	got, err := srv.libraryCatalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if srv.catalog.Load() != newer {
		t.Error("the catalog kept was stored over the build that ended meanwhile")
	}
	if got == first || got != newer.cat {
		t.Error("the reader did not get the build that ended meanwhile")
	}
	if n := builds.Load(); n != 0 {
		t.Errorf("%d builds, want none", n)
	}
}

// TestACatalogOfALaterEpochStandsAsItIs: a reader reads the epoch, a scan ends,
// and another reader keeps the catalog under the scan's epoch. The first one
// finds it so, and must not store it again under the epoch it had read: the
// next warm would take it for one of before the scan. Asked before any warm,
// which would lift it again and hide the fault.
func TestACatalogOfALaterEpochStandsAsItIs(t *testing.T) {
	srv, root := newSpellingServer(t)
	seedAndScan(t, srv, root, albumA)
	srv.catalogEpoch.Store(6)
	readCatalog(t, srv)
	stored := srv.catalog.Load()
	if stored.epoch != 6 || stored.watermark == 0 {
		t.Fatalf("premise: a catalog of epoch 6 with a watermark, got %d and %d", stored.epoch, stored.watermark)
	}
	srv.catalogEpoch.Store(5) // as the first reader read it
	if got, err := srv.standingCatalog(t.Context()); got != stored || err != nil {
		t.Errorf("the reader got %+v (%v), want the catalog that is stored", got, err)
	}
	if now := srv.catalog.Load(); now != stored {
		t.Errorf("the catalog of epoch 6 was stored again under epoch %d", now.epoch)
	}
}

// TestAReaderWhoLeftStartsNoCatalogBuild: reading the watermark is on the
// reader's own context, and a reader who has gone answers nothing about the
// library: it is told so, and no build is made for nobody.
func TestAReaderWhoLeftStartsNoCatalogBuild(t *testing.T) {
	srv, root := newSpellingServer(t)
	seedAndScan(t, srv, root, albumA)
	first := readCatalog(t, srv)
	builds := countCatalogBuilds(t, srv)
	srv.InvalidateLibraryCatalog()

	gone, leave := context.WithCancel(context.Background())
	leave()
	if _, err := srv.libraryCatalog(gone); !errors.Is(err, context.Canceled) {
		t.Errorf("a reader who left got %v, want its context's error", err)
	}
	if n := builds.Load(); n != 0 {
		t.Errorf("a reader who left cost %d builds, want none", n)
	}
	if readCatalog(t, srv) != first {
		t.Error("the next reader did not get the catalog that stood")
	}
}

// TestAReaderWhoLeftIsNoFaultInTheLog: a page that is left while its request
// reads the watermark is an everyday thing, and neither of the two places that
// log a catalog they could not have says anything of it. A catalog that cannot
// be read is still logged by both.
func TestAReaderWhoLeftIsNoFaultInTheLog(t *testing.T) {
	srv, root := newSpellingServer(t)
	seedAndScan(t, srv, root, albumA)
	readCatalog(t, srv)
	srv.InvalidateLibraryCatalog()
	faults := func(ctx context.Context) []string {
		t.Helper()
		logs := loggingtest.Record(t)
		album := "an-album"
		r := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx)
		srv.playerCatalog(httptest.NewRecorder(), r)
		srv.expandTracks(httptest.NewRecorder(), r, &controlEditBody{Album: &album})
		return logs.Failures()
	}

	gone, leave := context.WithCancel(context.Background())
	leave()
	if got := faults(gone); len(got) != 0 {
		t.Errorf("a reader who left was logged as a failure: %q", got)
	}
	if err := srv.deps.Manifest.Close(); err != nil {
		t.Fatal(err)
	}
	if got := faults(context.Background()); len(got) != 2 {
		t.Errorf("a catalog that cannot be read was logged as %q, want a line from each of the two", got)
	}
}
