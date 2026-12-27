package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/librarycat"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/trash"
)

// The player's catalog after a change the console makes itself (backlog
// B1838): an upload, a delete and a restore scan single folders, and no such
// scan moved the catalog's epoch, so the web player listed the old library
// until the snapshot was five minutes old.

const (
	albumA = "Artist/Album A/01.flac"
	albumB = "Artist/Album B/01.flac"
	albumC = "Artist/Album C/01.flac"
)

// catalogTracks is every track path a catalog lists, sorted.
func catalogTracks(cat *librarycat.Catalog) []string {
	var paths []string
	for _, a := range cat.Albums {
		paths = append(paths, a.TrackPaths...)
	}
	slices.Sort(paths)
	return paths
}

// wantCatalog reads the catalog as a page does and fails unless it lists
// exactly want (sorted).
func wantCatalog(t *testing.T, srv *Server, when string, want ...string) {
	t.Helper()
	cat, err := srv.libraryCatalog(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := catalogTracks(cat); !slices.Equal(got, want) {
		t.Errorf("the catalog %s lists %q, want %q", when, got, want)
	}
}

// waitClosed waits for ch, within the bound every background scan here has.
func waitClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(bgScansWaitBound):
		t.Fatalf("%s did not come within %v", what, bgScansWaitBound)
	}
}

// TestTheNextCatalogReadHoldsAnUploadADeleteAndARestore: each through its own
// route, over a catalog already read, the clock not moved.
func TestTheNextCatalogReadHoldsAnUploadADeleteAndARestore(t *testing.T) {
	upload := func(t *testing.T, srv *Server) { uploadAll(t, srv, map[string][]byte{albumC: []byte("a new album")}) }
	remove := func(t *testing.T, srv *Server) { trashPaths(t, srv, albumB) }
	restore := func(t *testing.T, srv *Server) { restoreTheOneEntry(t, srv) }
	for _, tc := range []struct {
		name          string
		first, change func(*testing.T, *Server)
		before, after []string
	}{
		{"an upload of a new album", nil, upload, []string{albumA, albumB}, []string{albumA, albumB, albumC}},
		{"a delete of an album", nil, remove, []string{albumA, albumB}, []string{albumA}},
		{"a restore of a deleted album", remove, restore, []string{albumA}, []string{albumA, albumB}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, root := newSpellingServer(t)
			seedAndScan(t, srv, root, albumA, albumB)
			if tc.first != nil {
				tc.first(t, srv)
			}
			wantCatalog(t, srv, "before the change", tc.before...)

			tc.change(t, srv)

			wantCatalog(t, srv, "once the change's scans have ended", tc.after...)
		})
	}
}

// TestADeletedAlbumLeavesTheCatalogBeforeItsFoldersScan: the delete retires
// the rows before it answers, and a page read then lists the album no more,
// however long the folder's scan waits for its turn.
func TestADeletedAlbumLeavesTheCatalogBeforeItsFoldersScan(t *testing.T) {
	srv, root := newSpellingServer(t)
	seedAndScan(t, srv, root, albumA, albumB)
	wantCatalog(t, srv, "before the delete", albumA, albumB)

	atScan, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { close(release) })
	srv.deps.Scanner.SetBeforeScanLockForTests(func() {
		once.Do(func() { close(atScan) })
		<-release
	})
	var res map[string]any
	if code := doJSON(t, srv.Handler(), "POST", "/api/library/trash",
		map[string]any{"paths": []string{albumB}}, &res); code != http.StatusOK {
		t.Fatalf("trash = %d (%v)", code, res)
	}
	waitClosed(t, atScan, "the scan of the deleted album's folder")

	wantCatalog(t, srv, "with the folder's scan not run yet", albumA)
}

// TestEachFolderScanMovesTheCatalogBeforeTheNextBegins: one move for each
// folder, made before the next one's scan begins, in both of the console's
// folder loops and whatever a scan answers. The epoch is read where a scan is
// about to take the scanner's lock, so one move at the end of the batch reads
// 0 and 0 there.
func TestEachFolderScanMovesTheCatalogBeforeTheNextBegins(t *testing.T) {
	loops := []struct {
		name  string
		spawn func(srv *Server, parent string, dirs []string)
	}{
		{"an upload's", func(srv *Server, parent string, dirs []string) {
			srv.spawnBackgroundSubtreeScan("test", parent, dirs)
		}},
		{"a delete's or a restore's", func(srv *Server, _ string, dirs []string) {
			srv.spawnBackgroundSubtreeScanResolved("test", dirs)
		}},
	}
	for _, tc := range []struct {
		name string
		// atFirst runs as the first folder's scan begins.
		atFirst func(sc *manifest.Scanner, second string, stop func())
		moves   []uint64 // the epoch's moves so far as each scan begins
		end     uint64   // and once they have ended
		rows    []string // what the scans indexed: the case took its path
	}{
		{
			name:  "both are read",
			moves: []uint64{0, 1}, end: 2, rows: []string{"Music/A/01.flac", "Second/B/01.flac"},
		},
		{
			name:    "the first fails, its root no longer the scanner's",
			atFirst: func(sc *manifest.Scanner, second string, _ func()) { sc.SetRoots([]string{second}) },
			moves:   []uint64{0, 1}, end: 2, rows: []string{"B/01.flac"},
		},
		{
			name:    "a change of the roots cancels the first",
			atFirst: func(sc *manifest.Scanner, _ string, _ func()) { sc.CommitRootChange(func() {}) },
			moves:   []uint64{0, 1}, end: 2, rows: []string{"Second/B/01.flac"},
		},
		{
			name:    "the bridge's stop cancels the first, and no second begins",
			atFirst: func(_ *manifest.Scanner, _ string, stop func()) { stop() },
			moves:   []uint64{0}, end: 1,
		},
	} {
		for _, loop := range loops {
			t.Run(tc.name+"/"+loop.name, func(t *testing.T) {
				srv, cfg, _ := newTestServer(t)
				music := cfg.LibraryRoots[0]
				parent := filepath.Dir(music)
				second := filepath.Join(parent, "Second")
				seedLibraryFile(t, music, "A/01.flac", "one")
				seedLibraryFile(t, second, "B/01.flac", "two")
				srv.deps.Resolver.SetRoots([]string{music, second})
				srv.deps.Scanner.SetRoots([]string{music, second})
				ctx, stop := context.WithCancel(srv.deps.ScanCtx)
				defer stop()
				srv.deps.ScanCtx = ctx

				start := srv.catalogEpoch.Load()
				var moves []uint64
				srv.deps.Scanner.SetBeforeScanLockForTests(func() {
					moves = append(moves, srv.catalogEpoch.Load()-start)
					if len(moves) == 1 && tc.atFirst != nil {
						tc.atFirst(srv.deps.Scanner, second, stop)
					}
				})
				loop.spawn(srv, parent, []string{"Music/A", "Second/B"})
				srvBgScansWait(t, srv)

				if !slices.Equal(moves, tc.moves) {
					t.Errorf("the epoch had moved %v times as each scan began, want %v", moves, tc.moves)
				}
				if end := srv.catalogEpoch.Load() - start; end != tc.end {
					t.Errorf("the epoch had moved %d times once the scans had ended, want %d", end, tc.end)
				}
				wantRows(t, srv, "after the scans", tc.rows...)
			})
		}
	}
}

// TestAFolderThatDoesNotResolveMovesNoCatalog: it is passed over, not scanned,
// so nothing changed. The folder beside it is scanned and moves the epoch once.
func TestAFolderThatDoesNotResolveMovesNoCatalog(t *testing.T) {
	srv, root := newSpellingServer(t)
	seedLibraryFile(t, root, albumA, "audio")
	for _, tc := range []struct {
		dirs []string
		want uint64
	}{
		{[]string{"../Elsewhere"}, 0},
		{[]string{"../Elsewhere", "Artist/Album A"}, 1},
	} {
		start := srv.catalogEpoch.Load()
		srv.spawnBackgroundSubtreeScanResolved("test", tc.dirs)
		srvBgScansWait(t, srv)
		if moved := srv.catalogEpoch.Load() - start; moved != tc.want {
			t.Errorf("scans of %q moved the epoch %d times, want %d", tc.dirs, moved, tc.want)
		}
	}
}

// TestARetirementThatFailsStillMovesTheCatalog: a delete whose retirement
// answers an error may have removed rows all the same, and no scan follows to
// say so here. The store retires in one transaction and cannot do a part of it
// today, so its two halves are made apart: the row goes first, and the
// retirement then fails on a request that has ended.
func TestARetirementThatFailsStillMovesTheCatalog(t *testing.T) {
	srv, root := newSpellingServer(t)
	seedAndScan(t, srv, root, albumA, albumB)
	wantCatalog(t, srv, "before the delete", albumA, albumB)
	if err := srv.deps.Manifest.DeleteTracksBatch(context.Background(), []string{albumB}); err != nil {
		t.Fatal(err)
	}
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := srv.deps.Manifest.IncrementMissingTracksAndDeleteAtThreshold(ended, []string{albumB}, 1); err == nil {
		t.Fatal("the retirement took a request that had ended, so this case shows no failure")
	}

	srv.retireAndRescan(httptest.NewRequestWithContext(ended, "POST", "/api/library/trash", nil),
		"test", []string{albumB}, &trash.Result{})

	wantCatalog(t, srv, "after a retirement that failed", albumA)
}

// TestACatalogBuildOvertakenByADeleteIsNotKept: a build that folded the
// library before a delete, and ends after it, answers its own reader with the
// older list and is not stored, so the next read folds again.
func TestACatalogBuildOvertakenByADeleteIsNotKept(t *testing.T) {
	srv, root := newSpellingServer(t)
	seedAndScan(t, srv, root, albumA, albumB)

	folded, release, answered := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var foldOnce, releaseOnce sync.Once
	letGo := func() { releaseOnce.Do(func() { close(release) }) }
	catalogBuiltHookForTests = func() {
		foldOnce.Do(func() { close(folded) })
		<-release
	}
	t.Cleanup(func() { catalogBuiltHookForTests = nil })
	var held *librarycat.Catalog
	var heldErr error
	go func() {
		defer close(answered)
		held, heldErr = srv.libraryCatalog(context.Background())
	}()
	t.Cleanup(func() { letGo(); waitClosed(t, answered, "the held read's answer") })
	waitClosed(t, folded, "the held read's fold")

	trashPaths(t, srv, albumB)
	letGo()
	waitClosed(t, answered, "the held read's answer")

	if heldErr != nil {
		t.Fatal(heldErr)
	}
	if got := catalogTracks(held); !slices.Equal(got, []string{albumA, albumB}) {
		t.Errorf("the held read lists %q: its fold was not over before the delete", got)
	}
	wantCatalog(t, srv, "after the build the delete overtook", albumA)
}
