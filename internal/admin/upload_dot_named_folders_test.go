package admin

// Album folders whose names start with dots, in an upload (2026-12-23, backlog
// B1651).
//
// A scan walks two kinds of folder whose names start with a dot, since they
// are albums' and artists' (fsutil.HiddenDir): "...And Justice for All" and
// ".38 Special". An upload into one was refused for its dot, so such an album
// could be indexed, played and moved to the trash, but not uploaded. A path's
// folders are now judged by the scanner's rule, and its file by its leading
// dot alone.

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/trash"
	"github.com/acoseac/1-bit-bridge/internal/upload"
)

// pathsInDotNamedFolders are a file in each such folder an upload takes. The
// last two are one album spelled twice, its accent composed and decomposed,
// written by their code points.
var pathsInDotNamedFolders = []string{
	"Metallica/...And Justice for All/01.flac",
	".38 Special/01.flac",
	".5/....Baby/01.flac",
	".38.flac/01.flac",
	"Metallica/...And Justic\u00e9 for All/01.flac",
	"Metallica/...And Justice\u0301 for All/01.flac",
}

// newServerKeepingItsDataDir is newSpellingServer with the gate serve keeps
// over the bridge's own data directory, which the shared helper leaves out:
// the scanner, the resolver (the trash holds the same one) and the upload
// manager each hold that directory's identity. The manager has serve's other
// options too, and a restore takes the commit's destination lock.
func newServerKeepingItsDataDir(t *testing.T) (*Server, string) {
	t.Helper()
	srv, root := newSpellingServer(t)
	d, err := fsutil.IdentifyDataDir(srv.deps.CfgHolder.Load().DataDir)
	if err != nil {
		t.Fatal(err)
	}
	srv.deps.Scanner.SetDataDir(d)
	srv.deps.Resolver.WithDataDir(d)
	srv.deps.Upload = upload.NewManager(upload.Config{}, srv.deps.Scanner.Roots,
		upload.WithFreeBytes(func(string) (int64, error) { return 1 << 40, nil }),
		upload.WithReclaimable(srv.deps.TrashManager.Reclaimable),
		upload.WithDataDir(d),
		upload.WithRootGuard(srv.deps.Scanner.WriteGuard(srv.deps.ScanCtx)))
	trash.WithDestinationLock(srv.deps.Upload.LockDestination)(srv.deps.TrashManager)
	return srv, root
}

// TestAnUploadIntoAlbumFoldersWhoseNamesStartWithDotsIsIndexedAndRestored: the
// files land under the folders' own names with the bytes that were sent, the
// scan the commit runs reads those two folders and indexes them, a full scan
// keeps the rows, and one of the tracks goes to the trash and comes back.
func TestAnUploadIntoAlbumFoldersWhoseNamesStartWithDotsIsIndexedAndRestored(t *testing.T) {
	const (
		justice = "Metallica/...And Justice for All/01.flac"
		special = ".38 Special/01.flac"
	)
	srv, root := newServerKeepingItsDataDir(t)
	sent := map[string][]byte{justice: []byte("Blackened"), special: []byte("Hold On Loosely")}
	wantSentBytes := func(when, rel string) {
		t.Helper()
		got, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil || !bytes.Equal(got, sent[rel]) {
			t.Errorf("%s %s holds %q (%v), want the bytes sent, %q", rel, when, got, err, sent[rel])
		}
	}

	commit := uploadAll(t, srv, sent)

	wantSentBytes("after the upload", justice)
	wantSentBytes("after the upload", special)
	dirs, _ := commit["scanDirs"].([]any)
	if want := []any{".38 Special", "Metallica/...And Justice for All"}; !slices.Equal(dirs, want) || commit["fullScan"] != false {
		t.Errorf("the commit scans %q, full scan %v; want the two folders alone, %q", dirs, commit["fullScan"], want)
	}
	wantRows(t, srv, "after the upload's own scan", special, justice)

	if _, err := srv.deps.Scanner.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	wantRows(t, srv, "after a full scan", special, justice)

	trashPaths(t, srv, justice)
	wantRows(t, srv, "after the delete", special)

	if got := restoreTheOneEntry(t, srv)["originalPath"]; got != justice {
		t.Errorf("the trash listed %q, want %q", got, justice)
	}
	wantRows(t, srv, "after the restore", special, justice)
	wantSentBytes("after the restore", justice)
}

// TestAnUploadsScanReadsItsOwnFolderNotItsNeighbourWithoutTheSpace: two folders
// whose names differ only by a no-break space at the end. The scan after an
// upload into the one with the space reads that folder, and leaves the other,
// which holds a file no scan has seen, alone.
func TestAnUploadsScanReadsItsOwnFolderNotItsNeighbourWithoutTheSpace(t *testing.T) {
	const (
		neighbour = ".38 Special"
		folder    = ".38 Special\u00a0"
		uploaded  = folder + "/01.flac"
	)
	srv, root := newServerKeepingItsDataDir(t)
	if err := os.Mkdir(filepath.Join(root, neighbour), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, neighbour, "02.flac"), []byte("Caught Up in You"), 0o644); err != nil {
		t.Fatal(err)
	}

	commit := uploadAll(t, srv, map[string][]byte{uploaded: []byte("Hold On Loosely")})

	dirs, _ := commit["scanDirs"].([]any)
	if want := []any{folder}; !slices.Equal(dirs, want) || commit["fullScan"] != false {
		t.Errorf("the commit scans %+q, full scan %v; want its own folder alone, %+q", dirs, commit["fullScan"], want)
	}
	wantRows(t, srv, "after the upload's own scan", uploaded)
}

// TestASessionTakesAlbumFoldersWhoseNamesStartWithDotsAndNoDotNamedFile: the
// session a folder drop creates keeps every file in such a folder, its path as
// it was sent, and reports the one file whose own name starts with a dot. That
// file alone leaves nothing to upload, and no session is made.
func TestASessionTakesAlbumFoldersWhoseNamesStartWithDotsAndNoDotNamedFile(t *testing.T) {
	const dotNamedFile, reason = "Artist/Album/.38.flac", "segment starts with a dot"

	t.Run("beside the albums", func(t *testing.T) {
		srv, _ := newSpellingServer(t)
		declared := []map[string]any{{"path": dotNamedFile, "size": 5}}
		for _, rel := range pathsInDotNamedFolders {
			declared = append(declared, map[string]any{"path": rel, "size": 5})
		}

		sess := createSession(t, srv, declared, nil)

		var taken []string
		files, _ := sess["files"].([]any)
		for _, f := range files {
			f, _ := f.(map[string]any)
			rel, _ := f["path"].(string)
			taken = append(taken, rel)
		}
		if !slices.Equal(taken, pathsInDotNamedFolders) {
			t.Errorf("the session took %+q, want %+q", taken, pathsInDotNamedFolders)
		}
		rejected, _ := sess["rejected"].([]any)
		if len(rejected) != 1 {
			t.Fatalf("rejected = %q, want %q alone", rejected, dotNamedFile)
		}
		if r, _ := rejected[0].(map[string]any); r["path"] != dotNamedFile || r["reason"] != reason {
			t.Errorf("rejected %q for %q, want %q for %q", r["path"], r["reason"], dotNamedFile, reason)
		}
	})

	t.Run("alone", func(t *testing.T) {
		srv, _ := newSpellingServer(t)
		var out map[string]any
		code := doJSON(t, srv.Handler(), "POST", "/api/upload/sessions",
			map[string]any{"files": []any{map[string]any{"path": dotNamedFile, "size": 5}}}, &out)
		message, _ := out["message"].(string)
		if code != http.StatusBadRequest || out["error"] != "invalid_request" || !strings.Contains(message, reason) {
			t.Errorf("a session of that file alone = %d %v, want 400 invalid_request saying %q", code, out, reason)
		}
	})
}
