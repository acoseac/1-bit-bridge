package main

import (
	"bytes"
	"image"
	"image/jpeg"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// TestServeHasAlbumCoversReadyWithNobodyAsking boots the real serve and asks
// its console for no album and no cover (backlog B1997). The Albums page's
// copy of the cover that was there at the start is made all the same, and so
// is the copy for an album put there since, once a scan has found it: the
// scan's end reached the catalog, and the new catalog the covers' worker. The
// clean-up keeps both. The package tests pin the warm and the pass over a
// store; only a boot sees serve start them and hand them the scan's end.
func TestServeHasAlbumCoversReadyWithNobodyAsking(t *testing.T) {
	// No network, and no wait on a disk with less room than the bridge
	// leaves free by default.
	const tail = "enrich:\n  enabled: false\nupscale:\n  autoOptimize:\n    minFreeBytes: 1\n"
	b := startConsoleBridge(t, tail, func(lib string) { putCoveredAlbum(t, lib, "First", 40) })
	waitForAlbumCovers(t, b, 1)
	waitForTracksIndexed(t, b.console, b.adminBase, 1, b.stderr) // the start's scan has ended

	putCoveredAlbum(t, b.lib, "Second", 200)
	resp, err := b.console.Post(b.adminBase+"/api/scan", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST /api/scan = %d, want %d", resp.StatusCode, http.StatusAccepted)
	}
	made := waitForAlbumCovers(t, b, 2)

	stopServed(t, b.servedBridge)
	if errs := b.stderr.String(); strings.Contains(errs, "did not drain within grace") {
		t.Errorf("serve's stop gave up waiting for its background work:\n%s", errs)
	}
	config := filepath.Join(filepath.Dir(b.lib), "bridge.yaml")
	stdout, stderr, code := runCapture(t, "artwork", "--gc", "--confirm", artworkGCConfirmPhrase, "--config", config)
	if code != 0 || !strings.Contains(stdout, "GC: removed 0 orphan(s)") {
		t.Errorf("the clean-up exited %d and said %q, want it to remove nothing; stderr=%s", code, stdout, stderr)
	}
	for _, path := range made {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("the clean-up took a copy made ahead: %v", err)
		}
	}
}

// TestServeJoinsItsWorkersAhead reads runServe's wiring: the catalog's warm, the
// covers and the first page of Folders all read the store, so each runs on
// scanCtx, which the teardown cancels, and is joined through bgWriters, which it
// waits for before the store closes.
func TestServeJoinsItsWorkersAhead(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	const loop = "\n\tfor _, ahead := range []func(context.Context){\n\t\tadminSrv.KeepCatalogWarm,\n\t\tadminSrv.RunCoversAhead,\n" +
		"\t\tfunc(ctx context.Context) { keepFolderRootReady("
	_, body, found := strings.Cut(strings.ReplaceAll(string(src), "\r\n", "\n"), loop)
	if !found {
		t.Fatalf("main.go does not hold the loop that starts them:%s", loop)
	}
	body, _, _ = strings.Cut(body, "\n\t}\n")
	for _, want := range []string{"bgWriters.Add(1)", "defer bgWriters.Done()", "ahead(scanCtx)"} {
		if !strings.Contains(body, want) {
			t.Errorf("serve starts them without %q:\n%s", want, body)
		}
	}
}

// putCoveredAlbum puts an album of one song in lib, its cover first, so that
// no scan finds the song without it. The cover is large enough to need a copy
// for the Albums page, and each shade is another cover.
func putCoveredAlbum(t *testing.T, lib, album string, shade byte) {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, 1000, 1000))
	for i := range img.Pix {
		img.Pix[i] = shade
	}
	var cover bytes.Buffer
	if err := jpeg.Encode(&cover, img, nil); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(lib, "Artist", album)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cover.jpg"), cover.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	copySampleFormatFixture(t, "wav/float.wav", filepath.Join(dir, "01 Song.wav"))
}

// waitForAlbumCovers waits until serve has made n covers in the Albums page's
// size, or until serve's waits give up, and returns where they are.
func waitForAlbumCovers(t *testing.T, b *consoleBridge, n int) []string {
	t.Helper()
	deadline := serveGiveUpTime(t)
	for {
		made, err := filepath.Glob(filepath.Join(b.dataDir, "artwork", manifest.ThumbsDirName, "*-500.jpg"))
		if err != nil {
			t.Fatal(err)
		}
		if len(made) >= n {
			return made
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			t.Fatalf("serve made %d album covers with nobody asking, want %d; stderr=%s\nserve's goroutines:\n%s",
				len(made), n, b.stderr.String(), serveStacks())
		}
		time.Sleep(20 * time.Millisecond)
	}
}
