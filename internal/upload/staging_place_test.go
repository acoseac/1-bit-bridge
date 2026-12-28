package upload

import (
	"cmp"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
)

// A session has one place (backlog B1946, staging_test.go has the rest): the
// folder its manifest was found in, or was made in, is the one every later step
// goes by, and one that is gone comes back neither there nor anywhere else.

// TestASessionInTheLibraryGoesOnBesideAnUnreadableStagingFolder: a session begun
// in the library before the setting is looked for once, so a staging folder that
// cannot be read changes nothing for it. What was sent counts, the next chunk
// goes on from there, and the commit lands the file.
func TestASessionInTheLibraryGoesOnBesideAnUnreadableStagingFolder(t *testing.T) {
	for _, tc := range []struct {
		name  string
		spoil func(t *testing.T, staging string)
	}{
		{"a file is in its place", func(t *testing.T, staging string) {
			must(t, os.Remove(staging))
			putFile(t, staging, nil)
		}},
		{"it may not be entered", func(t *testing.T, staging string) { chmodOrSkip(t, staging, 0) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStagedRig(t, 1)
			root, song := r.roots[0], pattern(1, 5000)
			s := mustCreate(t, r.inLibrary(), []FileDecl{{Path: "01.flac", Size: 5000}}, CreateOptions{})
			fid := s.Files[0].ID
			mustChunk(t, r.inLibrary(), s.ID, fid, 0, song[:2000])
			tc.spoil(t, r.staging)

			back, err := r.Get(s.ID)
			if err != nil {
				t.Fatalf("the session: %v", err)
			}
			if got := back.Files[0].Offset; got != 2000 {
				t.Errorf("the session stands at %d, want 2000", got)
			}
			mustChunk(t, r.Manager, s.ID, fid, 2000, song[2000:])
			wantLines(t, "the commit", reportOf(r.Commit(s.ID)), []string{"committed 01.flac"})
			wantFile(t, filepath.Join(root, "01.flac"), song)
			wantLines(t, "the library after it", treeOf(t, root), []string{StagingDirName, "01.flac"})
		})
	}
}

// TestACreateWhoseFolderGoesMakesNoOther: the folder a create has just made for
// its session goes before the manifest is in it. The create fails and takes back
// what it left in the library; a manifest there would be a session of the
// library's, which nobody asked for.
func TestACreateWhoseFolderGoesMakesNoOther(t *testing.T) {
	r := newStagedRig(t, 1)
	root, part, gone := r.roots[0], r.partOf(r.roots[0]), false
	var prev func(src, dst string) error
	prev = atomicwrite.SetRenameFuncForTest(func(src, dst string) error {
		err := prev(src, dst)
		if filepath.Dir(dst) == filepath.Join(root, StagingDirName) { // the mark's: the folder is made, the manifest is not
			gone = true
			err = cmp.Or(err, os.RemoveAll(part), os.Mkdir(part, 0o700))
		}
		return err
	})
	t.Cleanup(func() { atomicwrite.SetRenameFuncForTest(prev) })

	s, err := r.Create([]FileDecl{{Path: "01.flac", Size: 1}}, CreateOptions{})
	if !gone {
		t.Error("the create puts no mark into the library before its manifest")
	}
	if err == nil {
		t.Errorf("the create answers a session (%s), want an error", s.ID)
	}
	wantLines(t, "the library", treeOf(t, root), []string{StagingDirName})
	wantLines(t, "the root's part of the staging folder", treeOf(t, part), nil)
}

// TestAChunkOfADiscardedUploadIsNotTaken: an upload is discarded while a chunk
// of it is on its way. The chunk is an error, since nothing keeps it any more,
// and no folder of the upload comes back, in the staging folder or the library.
func TestAChunkOfADiscardedUploadIsNotTaken(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("an open file keeps its folder there")
	}
	for _, setting := range []bool{true, false} {
		t.Run(fmt.Sprintf("with the setting %t", setting), func(t *testing.T) {
			r := newStagedRig(t, 1)
			m, left := r.Manager, []string{filepath.Base(r.partOf(r.roots[0]))}
			if !setting {
				m, left = r.inLibrary(), nil
			}
			s := mustCreate(t, m, []FileDecl{{Path: "01.flac", Size: 10}}, CreateOptions{})
			sent := false
			chunk := readerFunc(func(p []byte) (int, error) {
				if sent {
					return 0, io.EOF
				}
				sent = true
				if err := m.Abandon(s.ID); err != nil {
					t.Errorf("the discard: %v", err)
				}
				return copy(p, "audio"), nil
			})
			next, err := m.WriteChunk(s.ID, s.Files[0].ID, 0, chunk, nil, 0)
			if !sent {
				t.Fatal("the chunk was not read")
			}
			if err == nil {
				t.Errorf("the chunk of a discarded upload is taken, up to %d", next)
			}
			wantLines(t, "the library", treeOf(t, r.roots[0]), []string{StagingDirName})
			wantLines(t, "the staging folder", treeOf(t, r.staging), left)
		})
	}
}

// TestAListThatCannotReadAPlaceIsAnError: the console takes a list for all there
// is, so an upload one leaves out can no longer be resumed there. With a place
// that cannot be read the list is an error that names it, and once it can be
// read again every session is on the list. So it is without the setting.
func TestAListThatCannotReadAPlaceIsAnError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a file in the place of a folder reads as nothing there")
	}
	for _, setting := range []bool{true, false} {
		t.Run(fmt.Sprintf("with the setting %t", setting), func(t *testing.T) {
			r := newStagedRig(t, 2)
			m, broken := r.Manager, r.partOf(r.roots[0])
			if !setting {
				m, broken = r.inLibrary(), filepath.Join(r.roots[0], StagingDirName)
			}
			var want []string
			for _, root := range r.roots {
				want = append(want, mustCreate(t, m, []FileDecl{{Path: "01.flac", Size: 1}}, CreateOptions{Root: root}).ID)
			}
			slices.Sort(want)
			aside := filepath.Join(t.TempDir(), "aside")
			must(t, os.Rename(broken, aside))
			putFile(t, broken, nil)

			if list, err := m.List(); err == nil || !strings.Contains(err.Error(), broken) {
				t.Errorf("a list with a place that cannot be read answers %d sessions, %v, want an error that names it", len(list), err)
			}

			must(t, cmp.Or(os.Remove(broken), os.Rename(aside, broken)))
			list, err := m.List()
			if err != nil {
				t.Fatalf("a list once the place can be read again: %v", err)
			}
			var got []string
			for _, s := range list {
				got = append(got, s.ID)
			}
			slices.Sort(got)
			wantLines(t, "the sessions once the place can be read again", got, want)
		})
	}
}
