package upload

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// The mark an upload staged outside its library leaves in it (backlog B1946,
// staging_test.go has the rest). It tells the folder the upload was begun for
// from the bare mount point that is left where the library's volume was, which
// the root guard takes for the library while the index holds no track, or once
// something was written there. The guard here is the one serve passes, over a
// real index.

const (
	notTheLibrary = "the library folder is not the one the upload was begun in: the library root reads as a volume that is not mounted, or its .bridge-upload folder was cleared; "
	refusedWhole  = notTheLibrary + "mount it and finish the upload, or discard the upload and start it again"
	failedAlone   = notTheLibrary + "upload the file again once it is mounted"
	guardsAnswer  = "the library folder reads as a volume that is not mounted; upload the file again once it is"
)

// guarded has r ask the scanner's own guard, over an index a real scan has just
// made of its libraries, and answers how many tracks that holds.
func (r *stagedRig) guarded(t *testing.T) (tracks int) {
	t.Helper()
	store, err := manifest.OpenStore(filepath.Join(t.TempDir(), "bridge.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	scanner := manifest.NewScanner(r.roots, store, t.TempDir())
	if _, err := scanner.Scan(t.Context()); err != nil {
		t.Fatal(err)
	}
	paths, err := store.TrackPaths(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	r.rootGuard = scanner.WriteGuard(context.Background())
	return len(paths)
}

// volume is a library root that is a mount point. Taken away, as an unmount
// takes it, it leaves the bare folder it was mounted on.
type volume struct{ root, aside string }

func (r *stagedRig) volume(t *testing.T) volume {
	t.Helper()
	return volume{r.roots[0], filepath.Join(t.TempDir(), "volume")}
}

func (v volume) away() error { return cmp.Or(os.Rename(v.root, v.aside), os.Mkdir(v.root, 0o755)) }

// back is an error where something was written on the bare folder.
func (v volume) back() error { return cmp.Or(os.Remove(v.root), os.Rename(v.aside, v.root)) }

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// marksOf is what root's own staging folder holds in the name of session sid.
func marksOf(t *testing.T, root, sid string) []string {
	t.Helper()
	own := filepath.Join(root, StagingDirName)
	entries, err := os.ReadDir(own)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if strings.Contains(e.Name(), sid) {
			out = append(out, filepath.Join(own, e.Name()))
		}
	}
	return out
}

// marked is the one mark of session sid in root. A test that finds none ends.
func marked(t *testing.T, when, root, sid string) string {
	t.Helper()
	marks := marksOf(t, root, sid)
	if len(marks) != 1 {
		t.Fatalf("%s the library's staging folder holds %q of the upload, want its one mark", when, marks)
	}
	return marks[0]
}

// TestNoCopyIsMadeOnABareMountPoint: the volume of a library nothing is indexed
// of goes away after the first file. The guard takes the empty folder left there
// for the library. No second copy is even begun: each further file fails with its
// staged file whole, and the bare folder stays empty.
func TestNoCopyIsMadeOnABareMountPoint(t *testing.T) {
	var second string
	kept := false
	r := newStagedRig(t, 1, WithDestStat(func(path string) (os.FileInfo, error) {
		if filepath.Base(path) == "03.flac" { // the commit is done with the second file
			_, err := os.Stat(second)
			kept = err == nil
		}
		return os.Stat(path)
	}))
	if n := r.guarded(t); n != 0 {
		t.Fatalf("the index holds %d tracks, want none", n)
	}
	root, library, song := r.roots[0], r.volume(t), pattern(1, 5000)
	begun, open := 0, r.openCopy
	r.openCopy = func(name string) (copyFile, error) {
		begun++
		return open(name)
	}
	s := r.staged(t, CreateOptions{}, upFile{"Album/01.flac", song}, upFile{"Album/02.flac", pattern(2, 5000)}, upFile{"Album/03.flac", pattern(3, 5000)})
	second = filepath.Join(r.partOf(root), s.ID, fileID(t, s, "Album/02.flac")+PartSuffix)
	onRename(t, filepath.Join(root, "Album", "01.flac"), func() error { return nil }, library.away)

	wantLines(t, "the commit", reportOf(r.Commit(s.ID)),
		[]string{"committed Album/01.flac", "failed Album/02.flac: " + failedAlone, "failed Album/03.flac: " + failedAlone})
	if begun != 1 {
		t.Errorf("%d copies were begun, want the first file's alone", begun)
	}
	if !kept {
		t.Error("the second file's staged file was gone before the commit was over")
	}
	wantLines(t, "the bare mount point", treeOf(t, root), nil)
	wantFile(t, filepath.Join(library.aside, "Album", "01.flac"), song)
}

// TestACopyThatOutlivesItsVolumeMakesNoFolder: an open file outlives the
// unmount of its disk, so a copy can end well after its library is gone. Its
// file then fails and makes nothing. An album's folder on the bare mount point
// would have the guard take that for the library, and the next file land there.
func TestACopyThatOutlivesItsVolumeMakesNoFolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a folder with an open file in it cannot be moved away there")
	}
	r := newStagedRig(t, 1)
	root, song := r.roots[0], wav(1, 5000)
	putFile(t, filepath.Join(root, "Other", "01.wav"), wav(4, 5000))
	if n := r.guarded(t); n != 1 {
		t.Fatalf("the index holds %d tracks, want the one there is", n)
	}
	library := r.volume(t)
	s := r.staged(t, CreateOptions{}, upFile{"Album/01.wav", song}, upFile{"Album/02.wav", wav(2, 5000)}, upFile{"Album/03.wav", wav(3, 5000)})
	r.atBlock(1, 0, library.away) // the second copy is open, and nothing is in it

	wantLines(t, "the commit", reportOf(r.Commit(s.ID)),
		[]string{"committed Album/01.wav", "failed Album/02.wav: " + failedAlone, "failed Album/03.wav: " + guardsAnswer})
	wantLines(t, "the bare mount point", treeOf(t, root), nil)
	wantFile(t, filepath.Join(library.aside, "Album", "01.wav"), song)
}

// TestACommitWithoutItsLibraryIsRefusedWhole: with the volume away before the
// commit nothing is copied, the commit is refused as the guard refuses, in words
// that name no path, and the session stays; once the volume is back the same
// session lands every file. So it is whether or not the index holds a track.
func TestACommitWithoutItsLibraryIsRefusedWhole(t *testing.T) {
	for _, tc := range []struct {
		name    string
		indexed int
	}{{"nothing is indexed", 0}, {"a track is", 1}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStagedRig(t, 1)
			root, first, next := r.roots[0], wav(1, 5000), wav(2, 5000)
			if tc.indexed > 0 {
				putFile(t, filepath.Join(root, "Other", "01.wav"), wav(3, 5000))
			}
			if n := r.guarded(t); n != tc.indexed {
				t.Fatalf("the index holds %d tracks, want %d", n, tc.indexed)
			}
			library := r.volume(t)
			s := r.staged(t, CreateOptions{}, upFile{"Album/01.wav", first}, upFile{"Album/02.wav", next})

			must(t, library.away())
			res, err := r.Commit(s.ID)
			if !errors.Is(err, manifest.ErrRootNotMounted) {
				t.Errorf("the commit: %q, want it refused as the guard refuses", reportOf(res, err))
			} else if tc.indexed == 0 && err.Error() != refusedWhole {
				t.Errorf("the refusal is %q, want %q", err, refusedWhole)
			}
			wantLines(t, "the bare mount point", treeOf(t, root), nil)
			must(t, library.back())

			back, err := r.Get(s.ID)
			if err != nil {
				t.Fatalf("the session after a refused commit: %v", err)
			}
			for _, f := range back.Files {
				if !f.Complete {
					t.Errorf("%s is no longer whole after a refused commit", f.Path)
				}
			}
			wantLines(t, "the commit once the volume is back", reportOf(r.Commit(s.ID)), []string{"committed Album/01.wav", "committed Album/02.wav"})
			wantFile(t, filepath.Join(root, "Album", "01.wav"), first)
			wantFile(t, filepath.Join(root, "Album", "02.wav"), next)
		})
	}
}

// TestACommitIsRefusedOnceTheLibrarysStagingFolderIsCleared: somebody who tidies
// the hidden folder away takes the mark with it. The library cannot be told
// from another then, so the commit is refused, the folder is not made again, and
// the session stays for its owner to discard. The log says what kept the mark
// from being read, which the refusal can only guess at.
func TestACommitIsRefusedOnceTheLibrarysStagingFolderIsCleared(t *testing.T) {
	r := newStagedRig(t, 1)
	r.guarded(t)
	s := r.staged(t, CreateOptions{}, upFile{"01.flac", []byte("audio")})
	must(t, os.RemoveAll(filepath.Join(r.roots[0], StagingDirName)))
	_, cause := os.ReadFile(filepath.Join(r.roots[0], markOf(s.ID)))
	rec, line := loggingtest.Record(t), "the library folder is without the upload's mark"
	wantLines(t, "the commit", reportOf(r.Commit(s.ID)), []string{"refused: " + refusedWhole})
	wantLines(t, "the log", rec.Lines(line), []string{fmt.Sprintf("INFO %s component=upload root=%s session=%s err=%v", line, r.roots[0], s.ID, cause)})
	wantLines(t, "the library", treeOf(t, r.roots[0]), nil)
	must(t, r.Abandon(s.ID))
	wantLines(t, "the staging folder after the discard", treeOf(t, r.staging), []string{filepath.Base(r.partOf(r.roots[0]))})
}

// TestTheMarkGoesWithItsSession: a create leaves one mark, and a commit, a
// discard and the sweep of an expired session take it with them.
func TestTheMarkGoesWithItsSession(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name string
		end  func(r *stagedRig, sid string) error
	}{
		{"a commit", func(r *stagedRig, sid string) error { _, err := r.Commit(sid); return err }},
		{"a discard", func(r *stagedRig, sid string) error { return r.Abandon(sid) }},
		{"the sweep of an expired session", func(r *stagedRig, _ string) error {
			r.now = func() time.Time { return now.Add(7*24*time.Hour + time.Minute) }
			n, err := r.Sweep()
			if err == nil && n != 1 {
				err = errors.New("it was not swept")
			}
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStagedRig(t, 1, WithClock(func() time.Time { return now }))
			s := r.staged(t, CreateOptions{}, upFile{"01.flac", []byte("audio")})
			marked(t, "after the create", r.roots[0], s.ID)
			must(t, tc.end(r, s.ID))
			if left := marksOf(t, r.roots[0], s.ID); len(left) != 0 {
				t.Errorf("the mark outlives its session: %q", left)
			}
		})
	}
}

// TestASweepKeepsTheMarkOfASessionItDoesNotFind: a sweep never takes a mark for
// debris because it finds no session for it. The session may lie in the
// staging folder of a disk that is away, which looks empty, or in the part of a
// second root that is a link to the same folder, or in a staging folder this
// bridge was started without. The mark stays, and the upload lands.
func TestASweepKeepsTheMarkOfASessionItDoesNotFind(t *testing.T) {
	song := []byte("audio")
	sweep := func(t *testing.T, m *Manager) {
		t.Helper()
		if n, err := m.Sweep(); n != 0 || err != nil {
			t.Errorf("the sweep removed %d sessions (%v), want none", n, err)
		}
	}
	for _, tc := range []struct {
		name  string
		roots func(t *testing.T, r *stagedRig)
		while func(t *testing.T, r *stagedRig)
	}{
		{"it is there", nil, func(t *testing.T, r *stagedRig) { sweep(t, r.Manager) }},
		{"the staging disk is away", nil, func(t *testing.T, r *stagedRig) {
			aside := r.staging + "-away"
			must(t, cmp.Or(os.Rename(r.staging, aside), os.Mkdir(r.staging, 0o700)))
			sweep(t, r.Manager)
			must(t, cmp.Or(os.Remove(r.staging), os.Rename(aside, r.staging)))
		}},
		{"a second root is a link to the library", func(t *testing.T, r *stagedRig) {
			link := filepath.Join(t.TempDir(), "link")
			linkOrSkip(t, r.roots[0], link)
			r.roots = append(r.roots, link)
		}, func(t *testing.T, r *stagedRig) { sweep(t, r.Manager) }},
		{"a start without the setting", nil, func(t *testing.T, r *stagedRig) { sweep(t, r.inLibrary()) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStagedRig(t, 1)
			if tc.roots != nil {
				tc.roots(t, r)
			}
			root := r.roots[0]
			s := r.staged(t, CreateOptions{}, upFile{"01.flac", song})
			mark := marked(t, "after the create", root, s.ID)
			tc.while(t, r)
			if got := marked(t, "after the sweep", root, s.ID); got != mark {
				t.Errorf("the mark is %s after the sweep, want %s", got, mark)
			}
			wantLines(t, "the commit", reportOf(r.Commit(s.ID)), []string{"committed 01.flac"})
			wantFile(t, filepath.Join(root, "01.flac"), song)
		})
	}
}

// TestAFolderLeftInTheLibraryTakesNoMarkWithIt: a create tries the library with
// a folder of the session's name and takes it back. Where that failed, the sweep
// removes the folder once it is old, and nothing else of that name: the mark
// beside it is a live session's.
func TestAFolderLeftInTheLibraryTakesNoMarkWithIt(t *testing.T) {
	r := newStagedRig(t, 1)
	root := r.roots[0]
	s := r.staged(t, CreateOptions{}, upFile{"01.flac", []byte("audio")})
	marked(t, "after the create", root, s.ID)
	left := filepath.Join(root, StagingDirName, s.ID)
	must(t, os.Mkdir(left, 0o700))
	chtimes(t, left, time.Now().Add(-48*time.Hour))
	if n, err := r.Sweep(); n != 1 || err != nil {
		t.Errorf("the sweep removed %d (%v), want the folder left in the library", n, err)
	}
	marked(t, "after the sweep", root, s.ID)
	wantLines(t, "the commit", reportOf(r.Commit(s.ID)), []string{"committed 01.flac"})
}

// TestAMarkGoesByItsAgeAlone: a mark whose session is nowhere is debris a day
// after the longest life a session has, which is seven days or a longer
// SessionTTL. The time in it counts and not the file's, which a copy of the
// library or a restore changes; one whose text is no time goes by the file's.
func TestAMarkGoesByItsAgeAlone(t *testing.T) {
	const day = 24 * time.Hour
	begun := time.Date(2026, 3, 1, 12, 0, 0, 5, time.UTC)
	for _, tc := range []struct {
		name string
		ttl  time.Duration // SessionTTL, zero for the one a bridge has
		text string        // written into the mark, empty for what the create wrote
		file time.Duration // the file's own time, after the create
		at   time.Duration // the sweep's, after the create
		kept bool
	}{
		{"on its last day, the file far older", 0, "", -400 * day, 8 * day, true},
		{"past it, the file new", 0, "", 8 * day, 8*day + time.Nanosecond, false},
		{"on its last day, sessions living longer", 20 * day, "", -400 * day, 21 * day, true},
		{"past it, sessions living longer", 20 * day, "", 21 * day, 21*day + time.Nanosecond, false},
		{"no time in it, the file on its last day", 0, "not a time", 0, 8*day - time.Second, true},
		{"no time in it, the file past it", 0, "not a time", 0, 8*day + time.Second, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := begun
			r := newStagedRig(t, 1, WithClock(func() time.Time { return now }))
			if tc.ttl > 0 {
				r.cfg.SessionTTL = tc.ttl
			}
			root := r.roots[0]
			s := mustCreate(t, r.Manager, []FileDecl{{Path: "01.flac", Size: 1}}, CreateOptions{})
			mark := marked(t, "after the create", root, s.ID)
			must(t, os.RemoveAll(filepath.Join(r.partOf(root), s.ID)))
			if tc.text != "" {
				putFile(t, mark, []byte(tc.text))
			}
			chtimes(t, mark, begun.Add(tc.file))

			now = begun.Add(tc.at)
			if _, err := r.Sweep(); err != nil {
				t.Fatal(err)
			}
			if got := len(marksOf(t, root, s.ID)) == 1; got != tc.kept {
				t.Errorf("after the sweep the mark is there: %t, want %t", got, tc.kept)
			}
		})
	}
}

// TestAMarkThatCannotBeLookedAtStays: a share can fail to read a mark and to look
// at its file in the same moment, which a mark that goes once its name was read
// stands in for. An age that cannot be told is no old age: it is no debris, and
// the next sweep asks again.
func TestAMarkThatCannotBeLookedAtStays(t *testing.T) {
	r := newStagedRig(t, 1)
	s := r.staged(t, CreateOptions{}, upFile{"01.flac", []byte("audio")})
	mark := marked(t, "after the create", r.roots[0], s.ID)
	entries, err := os.ReadDir(filepath.Dir(mark))
	must(t, cmp.Or(err, os.Remove(mark)))
	if len(entries) != 1 || !r.markLives(mark, entries[0], time.Now()) {
		t.Errorf("the mark, one of %d entries, is taken for debris", len(entries))
	}
}

// TestAFileInACopysWayStays: a commit copies to a name nobody has. Where a file
// has it all the same, its upload fails and that file stays as it is: it is no
// copy of the commit's to remove.
func TestAFileInACopysWayStays(t *testing.T) {
	r := newStagedRig(t, 1)
	s := r.staged(t, CreateOptions{}, upFile{"01.flac", []byte("audio")})
	var taken string
	var refusal error
	open := r.openCopy
	r.openCopy = func(name string) (copyFile, error) {
		taken = name
		putFile(t, name, []byte("mine"))
		f, err := open(name)
		refusal = err
		return f, err
	}
	res, err := r.Commit(s.ID)
	if !errors.Is(refusal, fs.ErrExist) {
		t.Fatalf("the copy was begun over a file that was there: %v", refusal)
	}
	wantLines(t, "the commit", reportOf(res, err), []string{"failed 01.flac: " + fsutil.ErrorWithoutPath(refusal)})
	wantFile(t, taken, []byte("mine"))
}
