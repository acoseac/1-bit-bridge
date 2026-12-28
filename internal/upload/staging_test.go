package upload

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

// What upload.stagingDir adds (backlog B1946): a session prepared outside its
// library, and found, sized, aged and removed there. The copy its commit makes
// is staging_commit_test.go's.

// stagedRig is a Manager that stages outside its libraries. The staging folder
// and the libraries count as two disks unless a test says otherwise.
type stagedRig struct {
	*Manager
	roots   []string
	staging string
}

func newStagedRig(t *testing.T, libraries int, opts ...Option) *stagedRig {
	t.Helper()
	r := &stagedRig{staging: filepath.Join(t.TempDir(), "staging")}
	for range libraries {
		r.roots = append(r.roots, t.TempDir())
	}
	if err := PrepareStaging(r.staging); err != nil {
		t.Fatal(err)
	}
	r.restart(opts...)
	return r
}

// restart puts a new Manager over the same folders, as a bridge started again
// does.
func (r *stagedRig) restart(opts ...Option) {
	r.Manager = NewManager(Config{}, func() []string { return r.roots }, append([]Option{
		WithFreeBytes(func(string) (int64, error) { return roomyDisk, nil }),
		WithSameVolume(func(string, string) (bool, error) { return false, nil }),
		WithStagingDir(r.staging),
	}, opts...)...)
}

// inLibrary is a Manager over the same libraries that knows no setting: the
// bridge as it was before it was set.
func (r *stagedRig) inLibrary() *Manager {
	return NewManager(Config{}, func() []string { return r.roots },
		WithFreeBytes(func(string) (int64, error) { return roomyDisk, nil }))
}

// partOf is the folder the staging folder keeps the sessions of root in: named
// by the SHA-256 of the root.
func (r *stagedRig) partOf(root string) string {
	return filepath.Join(r.staging, fmt.Sprintf("%x", sha256.Sum256([]byte(root))))
}

// markOf is the mark of session sid in its library, as treeOf spells it.
func markOf(sid string) string { return StagingDirName + "/.begun-" + sid }

// sessionDir is the folder session sid of root lies in: a part of the staging
// folder where it is there, else the library's own. The tests from before the
// setting reach into a session by this and the three below; the manager itself
// goes by the folder it found the manifest in.
func (m *Manager) sessionDir(root, sid string) string {
	at := m.places(root)
	if staged := filepath.Join(at[0].dir, sid); len(at) > 1 {
		if _, err := os.Lstat(staged); err == nil {
			return staged
		}
	}
	return filepath.Join(at[len(at)-1].dir, sid)
}

func (m *Manager) manifestPath(root, sid string) string {
	return filepath.Join(m.sessionDir(root, sid), "manifest.json")
}

func (m *Manager) partPath(root, sid, fid string) string {
	return filepath.Join(m.sessionDir(root, sid), fid+PartSuffix)
}

func (m *Manager) statePath(root, sid, fid string) string {
	return filepath.Join(m.sessionDir(root, sid), fid+".meta")
}

// upFile is one file of an upload.
type upFile struct {
	path string
	body []byte
}

// staged makes a session of files and sends each of them whole.
func (r *stagedRig) staged(t *testing.T, opts CreateOptions, files ...upFile) *Session {
	t.Helper()
	var decls []FileDecl
	for _, f := range files {
		decls = append(decls, FileDecl{Path: f.path, Size: int64(len(f.body))})
	}
	s := mustCreate(t, r.Manager, decls, opts)
	for _, f := range files {
		fid := fileID(t, s, f.path)
		if len(f.body) == 0 {
			mustChunk(t, r.Manager, s.ID, fid, 0, nil)
		}
		writeAll(t, r.Manager, s.ID, fid, f.body, len(f.body)/2+1)
	}
	return s
}

func mustChunk(t *testing.T, m *Manager, sid, fid string, offset int, data []byte) {
	t.Helper()
	next, err := m.WriteChunk(sid, fid, int64(offset), bytes.NewReader(data), nil, 0)
	if err != nil || next != int64(offset+len(data)) {
		t.Fatalf("a chunk of %d bytes at %d answers %d, %v", len(data), offset, next, err)
	}
}

// pattern is n bytes that differ from one block to the next and from one seed
// to the next, so that a copy with its blocks moved, or another file's, shows.
func pattern(seed, n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = byte(i + i>>8 + i>>16 + seed)
	}
	return out
}

func putFile(t *testing.T, path string, body []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}
}

func wantFile(t *testing.T, path string, body []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Errorf("%s: %v", filepath.Base(path), err)
	} else if !bytes.Equal(got, body) {
		t.Errorf("%s holds %d bytes that are not the %d it should hold", filepath.Base(path), len(got), len(body))
	}
}

func wantLines(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s:\n got %q\nwant %q", what, got, want)
	}
}

// chmodOrSkip gives dir a mode until the test ends, and skips the test where a
// mode stops nobody.
func chmodOrSkip(t *testing.T, dir string, mode os.FileMode) {
	t.Helper()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("a folder's mode stops nobody here")
	}
	if err := os.Chmod(dir, mode); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
}

// TestAnUploadIsPreparedOutsideItsLibrary: until its commit an upload puts
// nothing under any library but its mark, in the staging folder of its own; the
// commit brings every file in, with its bytes, in its place and with the mode
// an uploaded file has always had, one line in the log for each, and leaves
// neither the staged file, nor the copy's temporary one, nor the mark, nor the
// session, nor a lock.
func TestAnUploadIsPreparedOutsideItsLibrary(t *testing.T) {
	rec := loggingtest.Record(t)
	r := newStagedRig(t, 2)
	root, part := r.roots[1], r.partOf(r.roots[1])
	song, empty := pattern(1, 3<<20+11), []byte{}
	s := r.staged(t, CreateOptions{Root: root}, upFile{"Artist/Album/01.flac", song}, upFile{"Artist/Album/02.flac", empty})

	wantLines(t, "the library before the commit", treeOf(t, root), []string{StagingDirName, markOf(s.ID)})
	wantLines(t, "the other library", treeOf(t, r.roots[0]), nil)
	want := []string{s.ID, s.ID + "/manifest.json"}
	for _, f := range s.Files {
		want = append(want, s.ID+"/"+f.ID+PartSuffix, s.ID+"/"+f.ID+".meta")
	}
	slices.Sort(want)
	wantLines(t, "the root's part of the staging folder", treeOf(t, part), want)

	res, err := r.Commit(s.ID)
	wantLines(t, "the commit", reportOf(res, err), []string{"committed Artist/Album/01.flac", "committed Artist/Album/02.flac"})
	if err == nil {
		wantLines(t, "the folders to scan", res.ScanDirs, []string{"Artist/Album"})
	}
	wantLines(t, "the library after it", treeOf(t, root),
		[]string{StagingDirName, "Artist", "Artist/Album", "Artist/Album/01.flac", "Artist/Album/02.flac"})
	wantLines(t, "the staging folder after it", treeOf(t, r.staging), []string{filepath.Base(part)})

	beside := filepath.Join(t.TempDir(), "beside")
	putFile(t, beside, nil)
	mode, err := os.Stat(beside)
	if err != nil {
		t.Fatal(err)
	}
	lines := rec.Lines("upload copied into the library")
	if len(lines) != 2 {
		t.Fatalf("the commit logs %q, want one line a file", lines)
	}
	for i, body := range [][]byte{song, empty} {
		rel := fmt.Sprintf("Artist/Album/0%d.flac", i+1)
		dest := filepath.Join(root, filepath.FromSlash(rel))
		wantFile(t, dest, body)
		if info, err := os.Stat(dest); err != nil || info.Mode() != mode.Mode() {
			t.Errorf("%s: mode %v (%v), want %v", rel, info.Mode(), err, mode.Mode())
		}
		if want := fmt.Sprintf(" path=%s bytes=%d sha256=%x", rel, len(body), sha256.Sum256(body)); !strings.HasSuffix(lines[i], want) {
			t.Errorf("the log says %q, want it to end in %q", lines[i], want)
		}
	}
	if got := rec.Carrying(root); len(got) != 0 {
		t.Errorf("the log names the library's folder on this host: %q", got)
	}
	if n := r.locks.size() + r.destLocks.size() + r.commits.size(); n != 0 {
		t.Errorf("%d locks are left after the commit", n)
	}
}

// TestAStagedSessionIsFinishedAfterARestart: a session is found again by a
// bridge started anew, with the offset it had, and is finished there.
func TestAStagedSessionIsFinishedAfterARestart(t *testing.T) {
	r := newStagedRig(t, 2)
	root, song := r.roots[1], pattern(1, 5000)
	s := mustCreate(t, r.Manager, []FileDecl{{Path: "Album/01.flac", Size: 5000}}, CreateOptions{Root: root})
	fid := s.Files[0].ID
	mustChunk(t, r.Manager, s.ID, fid, 0, song[:2000])
	wantLines(t, "the library while the file is sent", treeOf(t, root), []string{StagingDirName, markOf(s.ID)})

	r.restart()
	back, err := r.Get(s.ID)
	if err != nil {
		t.Fatalf("after a restart: %v", err)
	}
	if back.Root != root || back.Files[0].Offset != 2000 {
		t.Errorf("the session comes back in %s at %d, want %s at 2000", back.Root, back.Files[0].Offset, root)
	}
	mustChunk(t, r.Manager, s.ID, fid, 2000, song[2000:])

	r.restart()
	wantLines(t, "the commit", reportOf(r.Commit(s.ID)), []string{"committed Album/01.flac"})
	wantFile(t, filepath.Join(root, "Album", "01.flac"), song)
}

// TestAStagedSessionsRootIsToldByItsFolder: the root a manifest names is never
// believed. A session staged for one library lands in that one, whatever its
// manifest was made to say.
func TestAStagedSessionsRootIsToldByItsFolder(t *testing.T) {
	r := newStagedRig(t, 2)
	s := r.staged(t, CreateOptions{}, upFile{"01.flac", []byte("audio")})
	name := filepath.Join(r.partOf(r.roots[0]), s.ID, "manifest.json")
	var doc map[string]any
	if err := readJSONFile(name, &doc); err != nil {
		t.Fatal(err)
	}
	doc["root"] = r.roots[1]
	edited, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	putFile(t, name, edited)

	wantLines(t, "the commit", reportOf(r.Commit(s.ID)), []string{"committed 01.flac"})
	wantLines(t, "the library it was sent to", treeOf(t, r.roots[0]), []string{StagingDirName, "01.flac"})
	wantLines(t, "the one the manifest names", treeOf(t, r.roots[1]), nil)
}

// TestASessionBegunInTheLibraryIsFinishedThere: a session a bridge began before
// the setting is found, listed and finished where it lies, by a rename, and is
// abandoned and swept there.
func TestASessionBegunInTheLibraryIsFinishedThere(t *testing.T) {
	now := time.Now()
	r := newStagedRig(t, 2, WithClock(func() time.Time { return now }))
	root, old, song := r.roots[0], r.inLibrary(), pattern(1, 5000)
	decls := []FileDecl{{Path: "Album/01.flac", Size: 5000}}
	begun, dropped, left := mustCreate(t, old, decls, CreateOptions{}), mustCreate(t, old, decls, CreateOptions{}), mustCreate(t, old, decls, CreateOptions{})
	fid := begun.Files[0].ID
	mustChunk(t, old, begun.ID, fid, 0, song[:2000])

	list, err := r.List()
	if err != nil {
		t.Fatal(err)
	}
	var listed []string
	for _, s := range list {
		listed = append(listed, s.ID)
	}
	slices.Sort(listed)
	want := []string{begun.ID, dropped.ID, left.ID}
	slices.Sort(want)
	wantLines(t, "the sessions listed", listed, want)

	mustChunk(t, r.Manager, begun.ID, fid, 2000, song[2000:])
	part, err := os.Stat(filepath.Join(root, StagingDirName, begun.ID, fid+PartSuffix))
	if err != nil {
		t.Fatal(err)
	}
	_ = os.SameFile(part, part) // Windows reads a file's identity by its path, which the rename takes away
	copies := 0
	r.tap(func(int, *tappedCopy) { copies++ })
	wantLines(t, "the commit", reportOf(r.Commit(begun.ID)), []string{"committed Album/01.flac"})
	landed, err := os.Stat(filepath.Join(root, "Album", "01.flac"))
	if err != nil {
		t.Fatal(err)
	}
	if copies != 0 || !os.SameFile(part, landed) {
		t.Errorf("a file staged in its own library was copied (%d copies), want it renamed", copies)
	}
	wantFile(t, filepath.Join(root, "Album", "01.flac"), song)

	if err := r.Abandon(dropped.ID); err != nil {
		t.Errorf("abandon: %v", err)
	}
	now = now.Add(8 * 24 * time.Hour)
	if n, err := r.Sweep(); n != 1 || err != nil {
		t.Errorf("the sweep removed %d sessions (%v), want the one left", n, err)
	}
	wantLines(t, "the library after all", treeOf(t, root), []string{StagingDirName, "Album", "Album/01.flac"})
	wantLines(t, "the staging folder, which none of them used", treeOf(t, r.staging), nil)
}

// TestASessionOfARemovedRootIsLeftAsItIs: a session of a root that is no longer
// configured is neither found, listed, committed nor removed, whatever its age,
// and is there again once its root is.
func TestASessionOfARemovedRootIsLeftAsItIs(t *testing.T) {
	now := time.Now()
	r := newStagedRig(t, 2, WithClock(func() time.Time { return now }))
	both := r.roots
	s := r.staged(t, CreateOptions{Root: both[1]}, upFile{"01.flac", []byte("audio")})
	before := treeOf(t, r.staging)

	r.roots = both[:1]
	if _, err := r.Get(s.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("get: %v, want %v", err, ErrNotFound)
	}
	if list, err := r.List(); len(list) != 0 || err != nil {
		t.Errorf("list: %d sessions, %v, want none", len(list), err)
	}
	if _, err := r.WriteChunk(s.ID, s.Files[0].ID, 0, strings.NewReader("x"), nil, 0); !errors.Is(err, ErrNotFound) {
		t.Errorf("a chunk: %v, want %v", err, ErrNotFound)
	}
	if _, err := r.Commit(s.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("commit: %v, want %v", err, ErrNotFound)
	}
	if err := r.Abandon(s.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("abandon: %v, want %v", err, ErrNotFound)
	}
	now = now.Add(30 * 24 * time.Hour)
	if n, err := r.Sweep(); n != 0 || err != nil {
		t.Errorf("the sweep removed %d sessions (%v), want none", n, err)
	}
	wantLines(t, "the staging folder", treeOf(t, r.staging), before)

	r.roots = both
	wantLines(t, "the commit once the root is back", reportOf(r.Commit(s.ID)), []string{"committed 01.flac"})
}

// TestAStartSaysWhereUploadsAreStaged: a start says once which folder uploads
// are staged in, how many sessions still lie in a library's own folder, and how
// many belong to a root that is no longer configured. Without the setting it
// says nothing.
func TestAStartSaysWhereUploadsAreStaged(t *testing.T) {
	const line = "uploads are staged in the folder upload.stagingDir names"
	rec := loggingtest.Record(t)
	r := newStagedRig(t, 2)
	song := upFile{"01.flac", []byte("audio")}
	mustCreate(t, r.inLibrary(), []FileDecl{{Path: "02.flac", Size: 1}}, CreateOptions{})
	r.staged(t, CreateOptions{}, song)
	r.staged(t, CreateOptions{Root: r.roots[1]}, song)
	r.staged(t, CreateOptions{Root: r.roots[1]}, song)
	r.roots = r.roots[:1]

	ended, cancel := context.WithCancel(context.Background())
	cancel()
	r.RunSweeper(ended, time.Hour)
	got := rec.Lines(line)
	if want := fmt.Sprintf(" dir=%s sessionsInLibraries=1 sessionsOfRemovedRoots=2", r.staging); len(got) != 1 || !strings.HasSuffix(got[0], want) {
		t.Errorf("a start says %q, want one line that ends in %q", got, want)
	}

	rec = loggingtest.Record(t)
	r.inLibrary().RunSweeper(ended, time.Hour)
	if got := rec.Lines(line); len(got) != 0 {
		t.Errorf("a start without the setting says %q", got)
	}
}

// TestTheSweepTakesOnlyExpiredSessionsFromTheStagingFolder: a session staged
// outside its library is aged as one inside it is, by its last chunk and by its
// own age, and an orphan by its folder's; and nothing else in the staging
// folder goes, however old: the folder may be the operator's.
func TestTheSweepTakesOnlyExpiredSessionsFromTheStagingFolder(t *testing.T) {
	start := time.Now()
	now := start
	r := newStagedRig(t, 1, WithClock(func() time.Time { return now }))
	part := r.partOf(r.roots[0])
	two := []FileDecl{{Path: "01.flac", Size: 2}}
	begin := func(at time.Time) *Session {
		now = at
		s := mustCreate(t, r.Manager, two, CreateOptions{})
		writeByte(t, r.Manager, s.ID, s.Files[0].ID, 0)
		return s
	}
	idle, active, ancient := begin(start), begin(start), begin(start.Add(-8*24*time.Hour))
	now = start.Add(20 * time.Hour)
	for _, s := range []*Session{active, ancient} {
		writeByte(t, r.Manager, s.ID, s.Files[0].ID, 1)
	}
	now = start.Add(30 * time.Hour)

	old, orphan, young := start.Add(-20*24*time.Hour), strings.Repeat("0", 32), strings.Repeat("1", 32)
	putFile(t, filepath.Join(part, orphan, "x"+PartSuffix), nil)
	putFile(t, filepath.Join(part, young, "x"+PartSuffix), nil)
	chtimes(t, filepath.Join(part, orphan), old)
	chtimes(t, filepath.Join(part, young), now)
	others := []string{
		"notes.txt", "Backups/notes.txt", // in the staging folder
		filepath.Base(part) + "/notes.txt", filepath.Base(part) + "/Backups/notes.txt", // in the root's part of it
		filepath.Base(part) + "/" + strings.Repeat("A", 32) + "/notes.txt",
	}
	for _, rel := range others {
		name := filepath.Join(r.staging, filepath.FromSlash(rel))
		putFile(t, name, nil)
		chtimes(t, name, old)
		chtimes(t, filepath.Dir(name), old)
	}

	want := slices.DeleteFunc(treeOf(t, r.staging), func(rel string) bool {
		return strings.Contains(rel, idle.ID) || strings.Contains(rel, ancient.ID) || strings.Contains(rel, orphan)
	})
	if n, err := r.Sweep(); n != 3 || err != nil {
		t.Errorf("the sweep removed %d (%v), want the idle session, the one past its age and the orphan", n, err)
	}
	wantLines(t, "the staging folder after the sweep", treeOf(t, r.staging), want)
	if _, err := r.Get(active.ID); err != nil {
		t.Errorf("the session a chunk came to ten hours ago: %v", err)
	}
}

// TestAnUploadNeedsRoomOnBothDisks: a create asks for the declared bytes and the
// floor on the staging disk and on the library's, says which is short, and what
// the trash could free only where that is the library's; on one disk for both
// the declared bytes count twice and the floor once; and a probe that fails
// refuses. A refusal makes nothing in either.
func TestAnUploadNeedsRoomOnBothDisks(t *testing.T) {
	const floor, files, trash = int64(1000), int64(300), int64(77)
	broken := errors.New("no answer")
	for _, tc := range []struct {
		name             string
		staging, library int64 // free bytes; negative is a probe that fails
		oneDisk          bool
		compare          error // of the comparison of the two
		short            *NoSpace
		refused          bool // with no numbers: a probe failed
	}{
		{name: "both hold it", staging: floor + files, library: floor + files},
		{name: "the staging disk is a byte short", staging: floor + files - 1, library: floor + files,
			short: &NoSpace{FreeBytes: floor + files - 1, NeedBytes: floor + files, Staging: true}},
		{name: "the library is a byte short", staging: floor + files, library: floor + files - 1,
			short: &NoSpace{FreeBytes: floor + files - 1, NeedBytes: floor + files, ReclaimableBytes: trash}},
		{name: "both are short", staging: 1, library: 2,
			short: &NoSpace{FreeBytes: 1, NeedBytes: floor + files, Staging: true}},
		{name: "one disk holds both copies", staging: floor + 2*files, library: floor + 2*files, oneDisk: true},
		{name: "one disk is a byte short of both", staging: floor + 2*files - 1, library: floor + 2*files - 1, oneDisk: true,
			short: &NoSpace{FreeBytes: floor + 2*files - 1, NeedBytes: floor + 2*files, ReclaimableBytes: trash}},
		{name: "the staging disk does not answer", staging: -1, library: floor + files, refused: true},
		{name: "the library does not answer", staging: floor + files, library: -1, refused: true},
		{name: "whether it is one disk is not known", staging: roomyDisk, library: roomyDisk, compare: broken, refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStagedRig(t, 1)
			root := r.roots[0]
			m := NewManager(Config{MinFreeBytes: floor}, func() []string { return r.roots },
				WithStagingDir(r.staging),
				WithSameVolume(func(a, b string) (bool, error) {
					if a != r.staging || b != root {
						t.Errorf("the volumes of %q and %q are compared", a, b)
					}
					return tc.oneDisk, tc.compare
				}),
				WithReclaimable(func(string) int64 { return trash }),
				WithFreeBytes(func(dir string) (int64, error) {
					free := map[string]int64{r.staging: tc.staging, root: tc.library}[dir]
					if free < 0 {
						return 0, broken
					}
					return free, nil
				}))

			_, err := m.Create([]FileDecl{{Path: "01.flac", Size: files}}, CreateOptions{})
			var short *NoSpace
			switch {
			case tc.short != nil:
				if !errors.As(err, &short) || *short != *tc.short {
					t.Errorf("the create answers %#v, want %#v", err, tc.short)
				}
			case tc.refused:
				if !errors.Is(err, ErrNoSpace) || errors.As(err, &short) {
					t.Errorf("the create answers %#v, want a refusal with no numbers", err)
				}
			case err != nil:
				t.Errorf("the create answers %v, want a session", err)
			}
			if err != nil {
				wantLines(t, "the library after a refusal", treeOf(t, root), nil)
				wantLines(t, "the staging folder after a refusal", treeOf(t, r.staging), nil)
			}
		})
	}
}

// TestAPlaceThatCannotBeReadHidesNoSession: with one library's volume giving a
// read error, another library's session is found, sent and committed, and one
// that lies in a library whose part of the staging folder gives the error is
// found too. Only a session found nowhere answers with it, and a root that reads
// as not mounted answers first. A list is
// TestAListThatCannotReadAPlaceIsAnError's.
func TestAPlaceThatCannotBeReadHidesNoSession(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a file in the place of a folder reads as nothing there")
	}
	r := newStagedRig(t, 2)
	broken, root, song := r.roots[0], r.roots[1], pattern(1, 100)
	putFile(t, filepath.Join(broken, StagingDirName), nil)
	s := mustCreate(t, r.Manager, []FileDecl{{Path: "01.flac", Size: 100}}, CreateOptions{Root: root})
	mustChunk(t, r.Manager, s.ID, s.Files[0].ID, 0, song)
	if _, err := r.Get(s.ID); err != nil {
		t.Errorf("get: %v", err)
	}
	wantLines(t, "the commit", reportOf(r.Commit(s.ID)), []string{"committed 01.flac"})
	wantFile(t, filepath.Join(root, "01.flac"), song)

	if _, err := r.Get(s.ID); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("a session found nowhere: %v, want the read error", err)
	}
	away := errors.New("not mounted")
	r.restart(WithRootGuard(func([]string) error { return away }))
	if _, err := r.Get(s.ID); !errors.Is(err, away) {
		t.Errorf("a session found nowhere while a root reads as not mounted: %v, want that", err)
	}

	other := newStagedRig(t, 1)
	begun := mustCreate(t, other.inLibrary(), []FileDecl{{Path: "01.flac", Size: 1}}, CreateOptions{})
	putFile(t, other.partOf(other.roots[0]), nil)
	if _, err := other.Get(begun.ID); err != nil {
		t.Errorf("get beside a staging folder that cannot be read: %v", err)
	}
}

// TestAStagingFolderTheBridgeCannotWriteToIsNamed: a create into a staging
// folder whose disk is away, or which the bridge may not write to or enter,
// names the setting and neither the library nor a path, and puts nothing in the
// library. A folder that is gone is not made again: what is left of it is the
// bare mount point. The bridge has a data directory, as serve gives it one: its
// fence asks where a create's folders lead, and a staging folder it may not look
// into is not the fence's to answer for.
func TestAStagingFolderTheBridgeCannotWriteToIsNamed(t *testing.T) {
	for _, tc := range []struct {
		name  string
		spoil func(t *testing.T, staging string)
	}{
		{"its disk is away", func(t *testing.T, staging string) {
			if err := os.RemoveAll(staging); err != nil {
				t.Fatal(err)
			}
		}},
		{"it may not be written to", func(t *testing.T, staging string) { chmodOrSkip(t, staging, 0o500) }},
		{"it may not be entered", func(t *testing.T, staging string) { chmodOrSkip(t, staging, 0) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dataDir, err := fsutil.IdentifyDataDir(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			r := newStagedRig(t, 1, WithDataDir(dataDir))
			tc.spoil(t, r.staging)
			_, err = r.Create([]FileDecl{{Path: "01.flac", Size: 1}}, CreateOptions{})
			if !errors.Is(err, ErrStagingNotWritable) || errors.Is(err, ErrLibraryNotWritable) {
				t.Fatalf("the create answers %v, want %v", err, ErrStagingNotWritable)
			}
			if said := err.Error(); !strings.Contains(said, "upload.stagingDir") || strings.Contains(said, r.staging) || strings.Contains(said, r.roots[0]) {
				t.Errorf("the create says %q, want the setting's name and no path", said)
			}
			wantLines(t, "the library", treeOf(t, r.roots[0]), []string{StagingDirName})
			if _, err := os.Stat(r.staging); tc.name == "its disk is away" && !os.IsNotExist(err) {
				t.Errorf("the staging folder was made again (%v)", err)
			}
		})
	}
}

// TestALibraryTheBridgeCannotWriteToIsToldAtTheCreate: a library the commit
// could not write to is told before a byte is sent, as it is without the
// setting, and the staging folder stays empty.
func TestALibraryTheBridgeCannotWriteToIsToldAtTheCreate(t *testing.T) {
	r := newStagedRig(t, 1)
	chmodOrSkip(t, r.roots[0], 0o500)
	_, err := r.Create([]FileDecl{{Path: "01.flac", Size: 1}}, CreateOptions{})
	if !errors.Is(err, ErrLibraryNotWritable) || errors.Is(err, ErrStagingNotWritable) {
		t.Errorf("the create answers %v, want %v", err, ErrLibraryNotWritable)
	}
	wantLines(t, "the staging folder", treeOf(t, r.staging), nil)
}

// TestPrepareStagingMakesTheFolderAndProvesIt: at a start the staging folder is
// made, for the bridge's user alone, where its last part alone is missing; a
// file is written, renamed and deleted in it, and nothing stays of that. One
// that is there keeps what it holds and its mode. One that cannot be used is an
// error.
func TestPrepareStagingMakesTheFolderAndProvesIt(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "staging")
	if err := PrepareStaging(missing); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(missing)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
		t.Errorf("the folder is made with mode %v, want 0700", info.Mode().Perm())
	}
	wantLines(t, "a folder just made", treeOf(t, missing), nil)

	there := t.TempDir()
	putFile(t, filepath.Join(there, "notes.txt"), []byte("mine"))
	before, err := os.Stat(there)
	if err != nil {
		t.Fatal(err)
	}
	if err := PrepareStaging(there); err != nil {
		t.Errorf("a folder that is there: %v", err)
	}
	if after, err := os.Stat(there); err != nil || after.Mode() != before.Mode() {
		t.Errorf("the folder that was there has another mode: %v, %v", after, err)
	}
	wantLines(t, "a folder that was there", treeOf(t, there), []string{"notes.txt"})

	parent := filepath.Join(t.TempDir(), "gone")
	if err := PrepareStaging(filepath.Join(parent, "staging")); err == nil {
		t.Error("a folder whose parent is missing is used")
	}
	if _, err := os.Stat(parent); !os.IsNotExist(err) {
		t.Errorf("the parent was made (%v)", err)
	}
	if err := PrepareStaging(""); err != nil {
		t.Errorf("without the setting: %v", err)
	}

	refused := errors.New("no rename here")
	prev := atomicwrite.SetRenameFuncForTest(func(string, string) error { return refused })
	defer atomicwrite.SetRenameFuncForTest(prev)
	bare := t.TempDir()
	if err := PrepareStaging(bare); !errors.Is(err, refused) {
		t.Errorf("a folder that takes no rename: %v, want %v", err, refused)
	}
	wantLines(t, "a folder that takes no rename", treeOf(t, bare), nil)
}

// TestPrepareStagingRefusesAFolderItMayNotWriteTo: a start that could not stage
// a file says so.
func TestPrepareStagingRefusesAFolderItMayNotWriteTo(t *testing.T) {
	dir := t.TempDir()
	chmodOrSkip(t, dir, 0o500)
	if err := PrepareStaging(dir); !errors.Is(err, os.ErrPermission) {
		t.Errorf("a folder the bridge may not write to: %v, want a refusal", err)
	}
}

// TestAChunkOfAnAbandonedSessionWritesNothingIntoTheLibrary: a session that is
// abandoned while a chunk is on its way is no longer found in the staging
// folder, and what the chunk still writes does not go to the library instead.
func TestAChunkOfAnAbandonedSessionWritesNothingIntoTheLibrary(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("an open file keeps its folder there")
	}
	r := newStagedRig(t, 1)
	s := mustCreate(t, r.Manager, []FileDecl{{Path: "01.flac", Size: 10}}, CreateOptions{})
	sent := false
	chunk := readerFunc(func(p []byte) (int, error) {
		if sent {
			return 0, errors.New("the client left")
		}
		sent = true
		if err := r.Abandon(s.ID); err != nil {
			t.Errorf("abandon: %v", err)
		}
		return copy(p, "audio"), nil
	})
	_, _ = r.WriteChunk(s.ID, s.Files[0].ID, 0, chunk, nil, 0)
	if !sent {
		t.Fatal("the chunk was not read")
	}
	wantLines(t, "the library", treeOf(t, r.roots[0]), []string{StagingDirName})
}
