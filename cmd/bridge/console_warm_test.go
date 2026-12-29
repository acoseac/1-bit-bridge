package main

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/admin"
	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/dsn"
	bridgefs "github.com/acoseac/1-bit-bridge/internal/fs"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// foldersConsole returns a console of its own over f's library.
func foldersConsole(t *testing.T, f *adapterFixture) *admin.Server {
	t.Helper()
	dir := t.TempDir()
	cfg := &config.Config{
		LibraryRoots: []string{f.libDir}, LibraryName: "Folders", DataDir: dir,
		ListenAddress: "127.0.0.1:7788", AdminAddress: "127.0.0.1:7789",
	}
	tokens, err := auth.OpenStore(filepath.Join(dir, "tokens.json"))
	if err != nil {
		t.Fatalf("auth.OpenStore: %v", err)
	}
	srv, err := admin.New(admin.Deps{
		CfgHolder: config.NewRuntimeConfig(cfg), CfgPath: filepath.Join(dir, "bridge.yaml"),
		Auth: tokens, Manifest: f.store, Resolver: bridgefs.New(cfg.LibraryRoots),
		Scanner: manifest.NewScanner(cfg.LibraryRoots, f.store, ""),
	})
	if err != nil {
		t.Fatalf("admin.New: %v", err)
	}
	t.Cleanup(srv.WaitForFolderAnswers)
	return srv
}

// foldersPage is srv's answer to the Folders page's first question.
func foldersPage(t *testing.T, srv *admin.Server) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7789/api/library/browse?path=", nil)
	req.RemoteAddr = "127.0.0.1:50000"
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/library/browse?path= = %d: %s", rec.Code, rec.Body)
	}
	return rec.Body.String()
}

// TestTheFirstPageOfFoldersIsReadyAfterAStart: serve's first scan runs beside
// the catalog's warm-up and ends before it or after it. In both orders the page
// is computed once the scan has ended and before anybody asks for it. A write
// that leaves no mark tells the two apart: a page computed for its reader shows
// it, the prepared one does not.
func TestTheFirstPageOfFoldersIsReadyAfterAStart(t *testing.T) {
	for _, order := range []struct {
		name      string
		scanFirst bool
	}{
		{"the scan ends before the catalog is warm", true},
		{"the scan ends after the catalog is warm", false},
	} {
		t.Run(order.name, func(t *testing.T) {
			f := newAdapterFixture(t)
			f.seed(t, "Early/Album/01.flac", "FLAC", 96000, 24, false, "", 1, 2)
			srv := foldersConsole(t, f)

			ctx, stop := context.WithCancel(t.Context())
			nudge, again := make(chan struct{}, 1), make(chan struct{}, 1)
			warm, prepared, done := make(chan struct{}), make(chan struct{}, 8), make(chan struct{})
			startCatalogInvalidator(ctx, nudge, srv, again)
			go func() {
				defer close(done)
				warmConsole(ctx, func(ctx context.Context) {
					select {
					case <-warm:
						srv.WarmLibraryCatalog(ctx)
					case <-ctx.Done():
					}
				}, func(ctx context.Context) {
					srv.PrepareFolderRoot(ctx)
					prepared <- struct{}{}
				}, again)
			}()
			drainLoopOnCleanup(t, stop, done, "the console's warm-up")
			giveUp := serveGiveUp(t)
			wait := func(event <-chan struct{}, what string) {
				t.Helper()
				select {
				case <-event:
				case <-giveUp:
					t.Fatalf("still waiting: %s", what)
				}
			}
			scanEnds := func() {
				f.seed(t, "Scanned/Album/01.flac", "FLAC", 96000, 24, false, "", 1, 2)
				nudge <- struct{}{}
			}

			if order.scanFirst {
				scanEnds()
				wait(again, "the scan's end is passed on")
				again <- struct{}{} // put back: the warm-up has not looked yet
				close(warm)
				wait(prepared, "the page is prepared once the catalog is warm")
			} else {
				close(warm)
				wait(prepared, "the page is prepared once the catalog is warm")
				scanEnds()
			}
			wait(prepared, "the page is prepared again after the scan")

			want := foldersPage(t, foldersConsole(t, f))
			if !strings.Contains(want, "Scanned") {
				t.Fatalf("premise: the page lists what the scan found: %s", want)
			}
			growSongsSilently(t, f)
			if got := foldersPage(t, srv); got != want {
				t.Errorf("the first reader's page was computed as they asked:\n%s\nwant the prepared one:\n%s", got, want)
			}
			srv.InvalidateLibraryCatalog()
			if foldersPage(t, srv) == want {
				t.Fatal("premise: a page computed after the write shows it")
			}

			stop()
			wait(done, "the warm-up ends with serve")
			if n := len(prepared); n != 0 {
				t.Errorf("%d more pages were prepared, with no scan to ask for them", n)
			}
		})
	}
}

// growSongsSilently changes the size of f's songs through a connection of its
// own, as another process can, and leaves no mark of it.
func growSongsSilently(t *testing.T, f *adapterFixture) {
	t.Helper()
	db, err := sql.Open("sqlite", dsn.File(filepath.Join(filepath.Dir(f.libDir), "bridge.db"), "_pragma=busy_timeout(5000)"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE tracks SET size = size + 1`); err != nil {
		t.Fatalf("grow the songs: %v", err)
	}
}

// TestNothingIsPreparedOnceServeStops: a stop during the warm-up ends it there,
// and one that comes together with a scan's end is not followed by another walk
// of the library. The loop's select takes either of those two at random, so
// they come together many times here.
func TestNothingIsPreparedOnceServeStops(t *testing.T) {
	for range 40 {
		ctx, stop := context.WithCancel(t.Context())
		again, prepared := make(chan struct{}, 1), 0
		warmConsole(ctx, func(context.Context) {}, func(context.Context) {
			prepared++
			again <- struct{}{}
			stop()
		}, again)
		if prepared != 1 {
			t.Fatalf("the page was prepared %d times, want the one the stop found under way", prepared)
		}
	}
	ctx, stop := context.WithCancel(t.Context())
	warmConsole(ctx, func(context.Context) { stop() }, func(context.Context) {
		t.Error("the page was prepared although serve stopped during the warm-up")
	}, nil)
}

// TestServePreparesTheFirstPageOfFoldersAfterEveryFullScan reads runServe's
// wiring: the nudge every full scan gives reaches the invalidator, what that
// passes on reaches the warm-up through the same channel, and the warm-up is
// joined through bgWriters before the store closes.
func TestServePreparesTheFirstPageOfFoldersAfterEveryFullScan(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	body := strings.ReplaceAll(string(src), "\r\n", "\n")
	for _, want := range []string{
		"postScanNudges = append(postScanNudges, catalogNudge)",
		"\tfolderRootAgain := make(chan struct{}, 1)\n\tstartCatalogInvalidator(scanCtx, catalogNudge, adminSrv, folderRootAgain)\n",
		"\tbgWriters.Add(1)\n\tgo func() {\n\t\tdefer bgWriters.Done()\n" +
			"\t\twarmConsole(scanCtx, adminSrv.WarmLibraryCatalog, adminSrv.PrepareFolderRoot, folderRootAgain)\n\t}()\n",
	} {
		if n := strings.Count(body, want); n != 1 {
			t.Errorf("main.go holds %q %d times, want once", want, n)
		}
	}
}
