package manifest

// Album and artist folders whose names start with dots (2026-12-22, backlog
// B1369).
//
// The walk skips every dot-named directory: what operating systems, NAS
// firmware, sync tools and the bridge itself keep in a library has no end of
// names, and the dot is what they share. So an album such as "...And Justice
// for All" or an artist such as ".38 Special" was passed over, with nothing
// said, unless a rescan was aimed at the folder itself. fsutil.HiddenDir lets those two shapes of name through and no other;
// the tests here drive them through a scan, a subtree scan and a link.

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

// dotNamedAlbum is an album folder the walk used to skip, library-relative.
const dotNamedAlbum = "Metallica/...And Justice for All"

// requireLibraryIs asserts the store holds exactly these track and folder
// rows. One path a line, since the paths hold spaces.
func requireLibraryIs(t *testing.T, store *Store, label string, tracks, folders []string) {
	t.Helper()
	gotTracks, err := store.TrackPaths(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	gotFolders, err := store.FolderPaths(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		kind      string
		got, want []string
	}{{"track", gotTracks, tracks}, {"folder", gotFolders, folders}} {
		sort.Strings(c.got)
		if strings.Join(c.got, "\n") != strings.Join(c.want, "\n") {
			t.Errorf("%s: the %s rows are\n\t%s\nwant\n\t%s", label, c.kind,
				strings.Join(c.got, "\n\t"), strings.Join(c.want, "\n\t"))
		}
	}
}

// TestScanner_AnAlbumFolderWhoseNameStartsWithDotsIsIndexed: a scan takes the
// two shapes of album name and nothing else dot-named: not macOS's trash, not
// a Kubernetes volume's own folder, and no dot-named FILE, whatever follows
// the dot, since the two shapes are a directory's alone.
//
// The second half scans the album's PARENT. ScanSubtree exempts the folder it
// is given from the name rule, so a scan of the album folder itself would
// pass with the rule unchanged.
func TestScanner_AnAlbumFolderWhoseNameStartsWithDotsIsIndexed(t *testing.T) {
	root := t.TempDir()
	stubTracks(t, root,
		dotNamedAlbum+"/01.flac",
		".38 Special/01.flac",
		".Trashes/x.flac",
		"..data/y.flac",
		dotNamedAlbum+"/.hidden.flac",
		dotNamedAlbum+"/.38 Special.flac",
		dotNamedAlbum+"/...x.flac",
	)
	folders := []string{".", ".38 Special", "Metallica", dotNamedAlbum}
	store, sc := newScanFixture(t, root)

	scanOnce(t, sc, "the first scan")
	requireLibraryIs(t, store, "after the first scan",
		[]string{".38 Special/01.flac", dotNamedAlbum + "/01.flac"}, folders)

	stubTracks(t, root, dotNamedAlbum+"/02.flac")
	if _, err := sc.ScanSubtree(context.Background(), filepath.Join(root, "Metallica")); err != nil {
		t.Fatalf("subtree scan of the album's parent: %v", err)
	}
	requireLibraryIs(t, store, "after a subtree scan of the album's parent",
		[]string{".38 Special/01.flac", dotNamedAlbum + "/01.flac", dotNamedAlbum + "/02.flac"}, folders)
}

// TestScanner_ALinkNamedLikeAnAlbumWhoseNameStartsWithADotIsReported: a link
// to a directory below a root is not followed, and the scanner says so. One
// named ".38 Special" was passed over by its name before the stat that tells
// a link to a directory, so a root holding nothing else read as a suspected
// unmounted volume. It is now reported like any other linked folder: nothing
// under it is indexed, and the rows already there are kept, scan after scan,
// with no tombstone to a paired device.
func TestScanner_ALinkNamedLikeAnAlbumWhoseNameStartsWithADotIsReported(t *testing.T) {
	base := t.TempDir()
	root, elsewhere := filepath.Join(base, "music"), filepath.Join(base, "elsewhere")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	stubTracks(t, elsewhere, "01.flac", "02.flac", "03.flac")
	linkDirOrSkip(t, elsewhere, filepath.Join(root, ".38 Special"))

	store, sc := newScanFixture(t, root)
	sc.SetDeleteThreshold(3)
	since := time.Now().Add(-time.Minute)
	// 03.flac has no row: a scan that followed the link would give it one.
	rows := []string{".38 Special/01.flac", ".38 Special/02.flac"}
	for _, rel := range rows {
		if err := store.UpsertTrack(context.Background(), &Track{Path: rel, Size: 1, ModTime: time.Unix(1, 0).UTC()}); err != nil {
			t.Fatal(err)
		}
	}
	rec := loggingtest.Record(t)
	for i := 0; i < 3; i++ {
		scanOnce(t, sc, "a scan over the link")
	}

	got, err := store.TrackPaths(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(got)
	if strings.Join(got, "\n") != strings.Join(rows, "\n") {
		t.Errorf("rows after three scans over the link:\n%s\nwant the two that were there:\n%s",
			strings.Join(got, "\n"), strings.Join(rows, "\n"))
	}
	requireNoTombstones(t, store, since, "after three scans over the link")
	requireOnlyDirLinksLines(t, rec, 3, ".38 Special", len(rows), len(rows), elsewhere)
}
