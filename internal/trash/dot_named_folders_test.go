package trash

// Album folders whose names start with dots, in the trash (2026-12-22, backlog
// B1369).
//
// Every path with a dot-named segment was refused: a delete's and an id's
// (validRel), the root record's (checkOriginRecord), and by what the listing
// and the sweep's count pass over (hiddenTrashPath). Now that the scanner
// indexes "...And Justice for All", its tracks are deleted, listed, restored
// and purged like any other's. A path's folders are judged by the scanner's
// rule (fsutil.HiddenDir), and its last segment, always a file, by its leading
// dot alone.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const (
	dotNamedAlbum = "Metallica/...And Justice for All"
	dotNamedTrack = dotNamedAlbum + "/01.flac"
)

// recordJSON is the root record of a file trashed from rel under root, as
// writeOriginRecord writes it, for a test that puts one on disk by hand.
func recordJSON(t *testing.T, root, rel string) string {
	t.Helper()
	data, err := json.Marshal(originRecord{Root: root, Rel: rel})
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// TestAnAlbumFolderWhoseNameStartsWithDotsIsTrashedAndRestored: a track of such
// an album goes to the trash, is listed there alone (its root record is no
// entry) and counted as space a purge would free, and comes back to the same
// path with the same bytes. A second one, purged, is gone.
func TestAnAlbumFolderWhoseNameStartsWithDotsIsTrashedAndRestored(t *testing.T) {
	m, root := newTestManager(t)
	library := filepath.Join(root, filepath.FromSlash(dotNamedTrack))
	e := trashOne(t, m, root, dotNamedTrack, dotNamedTrack, "audio")
	if e.OriginalPath != dotNamedTrack || e.Size != 5 {
		t.Errorf("the trash lists %q, %d bytes; want %q, 5", e.OriginalPath, e.Size, dotNamedTrack)
	}
	wantAbsent(t, library)
	if got := m.Reclaimable(root); got != 5 {
		t.Errorf("Reclaimable = %d, want the track's 5 bytes", got)
	}

	res := mustRestore(t, m, e.ID)
	if res.OK != 1 || res.Failed != 0 {
		t.Fatalf("restore = %+v", res.Outcomes)
	}
	wantFile(t, library, "audio")
	if strings.Join(res.Paths, "\n") != dotNamedTrack || strings.Join(res.Dirs, "\n") != dotNamedAlbum || res.FullScan {
		t.Errorf("the restore hands on paths %q, folders %q, full scan %v; want the track and its folder", res.Paths, res.Dirs, res.FullScan)
	}

	const second = dotNamedAlbum + "/02.flac"
	e = trashOne(t, m, root, second, second, "second")
	purged, err := m.Purge([]string{e.ID})
	if err != nil || purged.OK != 1 || purged.Bytes != 6 {
		t.Fatalf("purge = %+v, %v; want 1 file and 6 bytes", purged, err)
	}
	wantAbsent(t, trashedAudio(e))
	if got := m.Reclaimable(root); got != 0 {
		t.Errorf("Reclaimable = %d after the purge, want 0", got)
	}
}

// TestSweepCountsAnAlbumFolderWhoseNameStartsWithDots: the sweep reports the
// audio it purged, in such an album as in any other, and never the root record
// beside it. The entry is planted with its record rather than trashed, so that
// nothing but the sweep's own count is judged.
func TestSweepCountsAnAlbumFolderWhoseNameStartsWithDots(t *testing.T) {
	expired := time.Now().Add(DefaultTTL + time.Hour)
	m, root := newTestManager(t, WithClock(func() time.Time { return expired }))
	id := plantOldEntry(t, root, dotNamedTrack, "audio")
	audio := filepath.Join(root, DirName, filepath.FromSlash(id))
	overwriteRootRecord(t, audio, recordJSON(t, root, dotNamedTrack))

	purged, freed, err := m.Sweep()
	if err != nil || purged != 1 || freed != 5 {
		t.Errorf("Sweep() = %d files, %d bytes, %v; want the one track, 5 bytes", purged, freed, err)
	}
	wantAbsent(t, audio)
}

// TestTheRootRecordTakesAnAlbumFolderWhoseNameStartsWithDots: the record of the
// root a file was trashed from is written for a track of such an album and
// reads back as written. For a dot-named file, or a file in a folder the
// library hides, none is written, and one found on disk does not read.
func TestTheRootRecordTakesAnAlbumFolderWhoseNameStartsWithDots(t *testing.T) {
	for _, tc := range []struct {
		rel   string
		taken bool
	}{
		{"A/01.flac", true},
		{dotNamedTrack, true},
		{".38 Special/01.flac", true},
		{"A/.38 Special.flac", false},
		{"A/.../x.flac", false},
		{".bridge-trash/x.flac", false},
	} {
		t.Run(tc.rel, func(t *testing.T) {
			trashDir, root := t.TempDir(), t.TempDir()
			audio := seed(t, trashDir, "1/A/01.flac", "audio")

			err := writeOriginRecord(trashDir, audio, root, tc.rel)
			if tc.taken {
				rec, readErr := readOriginRecord(originSidecar(audio))
				if err != nil || readErr != nil || rec != (originRecord{Root: root, Rel: tc.rel}) {
					t.Errorf("written (%v), then read as %+v (%v); want it back as written", err, rec, readErr)
				}
				return
			}
			if err == nil {
				t.Error("a record was written")
			}
			// By hand, so that what the read says is about this path alone.
			overwriteRootRecord(t, audio, recordJSON(t, root, tc.rel))
			if rec, err := readOriginRecord(originSidecar(audio)); err == nil || err.Error() != "trash: root record" {
				t.Errorf("a record on disk read as %+v, %v; want it refused", rec, err)
			}
		})
	}
}

// TestTrashRefusesDotNamesThatAreNoAlbumFolder: a delete reaches nothing in the
// bridge's staging and trash folders, wherever one stands in the path, nothing
// in another folder the library hides, and no dot-named file, however much its
// name reads like an album's. Every file named here exists, or the stat would
// refuse it and the check would never be asked; the reason is asserted for the
// same end.
func TestTrashRefusesDotNamesThatAreNoAlbumFolder(t *testing.T) {
	const dotSegment = "trash: invalid path: dot-prefixed segment"
	for _, tc := range []struct{ rel, reason string }{
		{".bridge-upload/sid/x.part", dotSegment},
		{".bridge-trash/1/A/x.flac", dotSegment},
		{"A/.bridge-upload/x.flac", dotSegment},
		{"A/.bridge-trash/x.flac", dotSegment},
		{"A/.bridge-upload", dotSegment},
		{"A/.bridge-trash", dotSegment},
		{"A/.hidden.flac", dotSegment},
		{"A/.38 Special.flac", dotSegment},
		{"A/...And Justice for All.flac", dotSegment},
		{"A/.../x.flac", dotSegment},
		{"A/..data/x.flac", dotSegment},
		{"../x.flac", `trash: invalid path: ".." segment`},
		{"A/./x.flac", `trash: invalid path: "." segment`},
		{"A//x.flac", `trash: invalid path: "" segment`},
	} {
		t.Run(tc.rel, func(t *testing.T) {
			m, root := newTestManager(t)
			// Windows strips a name's trailing dots, so it makes no folder
			// named of dots alone: only the reason is asserted for one there.
			planted := runtime.GOOS != "windows" || !strings.Contains(tc.rel, "/.../")
			file := filepath.Join(root, filepath.FromSlash(tc.rel))
			if planted {
				seed(t, root, tc.rel, "kept")
			}

			res, err := m.Trash("", []string{tc.rel})
			if err != nil {
				t.Fatal(err)
			}
			if res.OK != 0 || res.Failed != 1 || res.Outcomes[0].Reason != tc.reason {
				t.Errorf("Trash = %+v; want one refusal, %q", res.Outcomes, tc.reason)
			}
			if !planted {
				return
			}
			if body, err := os.ReadFile(file); err != nil || string(body) != "kept" {
				t.Errorf("the refused file reads %q, %v; want it untouched", body, err)
			}
		})
	}
}
