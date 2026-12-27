package manifest

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

// coverFixture changes the covers of a store's playlists. A picture is a text,
// its own hash.
type coverFixture struct {
	*Store
	dir string
}

func newCoverFixture(t *testing.T) coverFixture { return coverFixture{newSPStore(t), t.TempDir()} }

func (f coverFixture) path(key string) string {
	return PlaylistCoverPath(f.dir, CoverScopePlaylist, key, "jpg")
}

func (f coverFixture) put(key, picture string) error {
	return f.PutPlaylistCover(context.Background(), f.dir, CoverScopePlaylist, key, []byte(picture), picture)
}

// require requires the picture of a cover's file and the one its row names, ""
// for a file or a row that is not there.
func (f coverFixture) require(t *testing.T, key, wantFile, wantRow string) {
	t.Helper()
	file, err := os.ReadFile(f.path(key))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	row, _, err := f.GetPlaylistCover(context.Background(), CoverScopePlaylist, key)
	if err != nil {
		t.Fatal(err)
	}
	if string(file) != wantFile || row.ImageHash != wantRow {
		t.Errorf("the cover's file holds %q and its row names %q, want %q and %q", file, row.ImageHash, wantFile, wantRow)
	}
}

// TestACoverWriteThatFailsOnceItLandedIsPutBack: a write can answer an error with
// the new file in place, and what was there before is there again.
func TestACoverWriteThatFailsOnceItLandedIsPutBack(t *testing.T) {
	failed := errors.New("failed by the test")
	for name, old := range map[string]string{"over a cover": "old", "where there was none": ""} {
		t.Run(name, func(t *testing.T) {
			f := newCoverFixture(t)
			if old != "" {
				if err := f.put("a", old); err != nil {
					t.Fatal(err)
				}
			}
			f.SetAfterCoverWriteForTest(func() error { return failed })
			if err := f.put("a", "new"); !errors.Is(err, failed) || errors.Is(err, ErrCoverNotRecorded) {
				t.Errorf("put: %v, want the write's own error", err)
			}
			f.require(t, "a", old, old)
		})
	}
}

// TestACoverRecordedByAWriteThatAnswersAnErrorIsKept: the row says whether a
// cover was recorded, not the error of the statement that wrote it.
func TestACoverRecordedByAWriteThatAnswersAnErrorIsKept(t *testing.T) {
	f := newCoverFixture(t)
	if err := f.put("a", "old"); err != nil {
		t.Fatal(err)
	}
	// FAIL, unlike ABORT, keeps what the statement had written by then.
	if _, err := f.db.Exec(`CREATE TRIGGER recorded_and_failed AFTER UPDATE ON playlist_covers
		BEGIN SELECT RAISE(FAIL, 'failed by the test'); END`); err != nil {
		t.Fatal(err)
	}
	if err := f.SetPlaylistCover(t.Context(), PlaylistCover{Scope: CoverScopePlaylist, Key: "a", ImageHash: "other"}); err == nil {
		t.Fatal("the row's write answered no error, so this shows nothing")
	}
	f.require(t, "a", "old", "other")
	if err := f.put("a", "new"); err != nil {
		t.Errorf("put: %v, want a change that landed to be a success", err)
	}
	f.require(t, "a", "new", "new")
}

// TestACopyWithNoPictureToCopyLeavesTheTargetsCover: a source with no cover is
// nothing to do, one whose file is gone an error, and neither changes the target.
func TestACopyWithNoPictureToCopyLeavesTheTargetsCover(t *testing.T) {
	f := newCoverFixture(t)
	copyCover := func() error {
		return f.CopyPlaylistCover(t.Context(), f.dir, CoverScopePlaylist, "from", CoverScopePlaylist, "to")
	}
	if err := errors.Join(f.put("to", "old"), copyCover()); err != nil {
		t.Errorf("a copy of no cover: %v", err)
	}
	f.require(t, "to", "old", "old")
	if err := errors.Join(f.put("from", "new"), os.Remove(f.path("from"))); err != nil {
		t.Fatal(err)
	}
	if err := copyCover(); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a copy of a cover whose file is gone: %v, want its absence", err)
	}
	f.require(t, "to", "old", "old")
}

// TestACoversFileThatCannotBeChangedIsSaid: a cover that cannot be put back is an
// error in the log, and one whose file stays once it was removed a warning.
func TestACoversFileThatCannotBeChangedIsSaid(t *testing.T) {
	f, log := newCoverFixture(t), loggingtest.Record(t)
	if err := f.put("a", "old"); err != nil {
		t.Fatal(err)
	}
	failed := errors.New("failed by the test")
	f.SetAfterCoverWriteForTest(func() error {
		// A folder that is not empty: no rename replaces it, no removal takes it.
		return errors.Join(failed, os.Remove(f.path("a")), os.MkdirAll(filepath.Join(f.path("a"), "held"), 0o700))
	})
	if err := f.put("a", "new"); !errors.Is(err, failed) {
		t.Errorf("put: %v, want the write's own error", err)
	}
	if err := f.RemovePlaylistCover(t.Context(), f.dir, CoverScopePlaylist, "a"); err != nil {
		t.Errorf("remove: %v, want the file that stays to be no error", err)
	}
	if _, there, err := f.GetPlaylistCover(t.Context(), CoverScopePlaylist, "a"); there || err != nil {
		t.Errorf("the removed cover's row is there: %v, %v", there, err)
	}
	if said := log.Failures(); len(said) != 2 ||
		!strings.HasPrefix(said[0], "ERROR a cover could not be put back after a change that failed: the cover on disk and its record may differ ") ||
		!strings.HasPrefix(said[1], "WARN the file of a cover that was removed is still there ") {
		t.Errorf("logged %q, want the cover that could not be put back and the file that stayed", said)
	}
}
