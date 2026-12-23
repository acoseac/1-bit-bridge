package upload

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// The bridge's own data directory is never served as library content, and an
// upload writes nothing into it (WithDataDir): a create whose staging or one
// of whose destinations lies in it once links are resolved is refused whole,
// and so is a commit, before any file is renamed.

// dataDirRoot is a library root holding the data directory, state, which
// holds a file of its own.
type dataDirRoot struct {
	root, dataDir string
}

func newDataDirRoot(t *testing.T) dataDirRoot {
	t.Helper()
	return newDataDirRootNamed(t, "state")
}

// newDataDirRootNamed is newDataDirRoot with a data directory of that name.
func newDataDirRootNamed(t *testing.T, name string) dataDirRoot {
	t.Helper()
	root := t.TempDir()
	dataDir := filepath.Join(root, name)
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "library.bin"), []byte("DATA-DIRECTORY-CONTENT"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dataDirRoot{root: root, dataDir: dataDir}
}

// managerFencing is a Manager over roots whose own data directory is dataDir.
func managerFencing(t *testing.T, dataDir string, roots []string, opts ...Option) *Manager {
	t.Helper()
	d, err := fsutil.IdentifyDataDir(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	return managerKeeping(d, roots, opts...)
}

// managerKeeping is a Manager over roots whose own data directory is d.
func managerKeeping(d fsutil.DataDir, roots []string, opts ...Option) *Manager {
	all := append([]Option{
		WithFreeBytes(func(string) (int64, error) { return roomyDisk, nil }),
		WithDataDir(d),
	}, opts...)
	return NewManager(Config{}, func() []string { return roots }, all...)
}

// linkOrSkip makes link lead to target, and skips the test where the host
// makes no symbolic link.
func linkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("this host cannot make a symbolic link: %v", err)
	}
}

// treeOf is every entry below dir, its path relative to dir, sorted; a link
// is listed and not followed.
func treeOf(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p != dir {
			rel, err := filepath.Rel(dir, p)
			if err != nil {
				return err
			}
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

// TestAnUploadWritesNothingIntoTheDataDirectory: a create whose destination
// lies in the data directory, spelled through it, through a link to it or to
// a folder in it, or through a link up to it from a root inside it, one of
// several destinations among them, and a create into a root that is the data
// directory, are refused whole: nothing is staged, and the tree is as it was.
func TestAnUploadWritesNothingIntoTheDataDirectory(t *testing.T) {
	for _, tc := range []struct {
		name string
		// at answers the root the upload goes to and its destinations.
		at func(t *testing.T, f dataDirRoot) (string, []string)
	}{
		{"a destination in it", func(t *testing.T, f dataDirRoot) (string, []string) {
			return f.root, []string{"state/01.flac"}
		}},
		{"a destination in a folder in it", func(t *testing.T, f dataDirRoot) (string, []string) {
			if err := os.MkdirAll(filepath.Join(f.dataDir, "inner"), 0o755); err != nil {
				t.Fatal(err)
			}
			return f.root, []string{"state/inner/01.flac"}
		}},
		{"a destination through a link to it", func(t *testing.T, f dataDirRoot) (string, []string) {
			linkOrSkip(t, f.dataDir, filepath.Join(f.root, "alias"))
			return f.root, []string{"alias/01.flac"}
		}},
		{"a destination through a link to a folder in it", func(t *testing.T, f dataDirRoot) (string, []string) {
			inner := filepath.Join(f.dataDir, "inner")
			if err := os.MkdirAll(inner, 0o755); err != nil {
				t.Fatal(err)
			}
			linkOrSkip(t, inner, filepath.Join(f.root, "deep"))
			return f.root, []string{"deep/01.flac"}
		}},
		{"one destination of several", func(t *testing.T, f dataDirRoot) (string, []string) {
			return f.root, []string{"Album/01.flac", "state/02.flac", "Album/03.flac"}
		}},
		{"a root that is the data directory", func(t *testing.T, f dataDirRoot) (string, []string) {
			return f.dataDir, []string{"Album/01.flac"}
		}},
		{"a link up to it from a root inside it", func(t *testing.T, f dataDirRoot) (string, []string) {
			inside := filepath.Join(f.dataDir, "music")
			if err := os.MkdirAll(inside, 0o755); err != nil {
				t.Fatal(err)
			}
			linkOrSkip(t, "..", filepath.Join(inside, "up"))
			return inside, []string{"up/01.flac"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDataDirRoot(t)
			root, paths := tc.at(t, f)
			m := managerFencing(t, f.dataDir, []string{root})
			before := treeOf(t, f.root)
			var decls []FileDecl
			for _, p := range paths {
				decls = append(decls, FileDecl{Path: p, Size: 4})
			}
			s, err := m.Create(decls, CreateOptions{})
			if !errors.Is(err, fsutil.ErrInDataDir) {
				t.Fatalf("Create = %+v, %v; want ErrInDataDir", s, err)
			}
			if after := treeOf(t, f.root); !slices.Equal(after, before) {
				t.Errorf("the refused upload wrote: the tree holds %q, it held %q", after, before)
			}
		})
	}
}

// TestAnUploadWritesNothingIntoADataDirectoryNamedLikeAnAlbum: a data directory
// whose name starts with dots as an album's or an artist's folder may
// (fsutil.HiddenDir) takes no upload either: its name is let through, and the
// create is refused for what the folder is, with nothing staged.
func TestAnUploadWritesNothingIntoADataDirectoryNamedLikeAnAlbum(t *testing.T) {
	for _, name := range []string{"...state", ".5state"} {
		t.Run(name, func(t *testing.T) {
			f := newDataDirRootNamed(t, name)
			m := managerFencing(t, f.dataDir, []string{f.root})
			before := treeOf(t, f.root)
			s, err := m.Create([]FileDecl{{Path: name + "/01.flac", Size: 4}}, CreateOptions{})
			if !errors.Is(err, fsutil.ErrInDataDir) {
				t.Errorf("Create = %+v, %v; want ErrInDataDir", s, err)
			}
			if after := treeOf(t, f.root); !slices.Equal(after, before) {
				t.Errorf("the refused upload wrote: the tree holds %q, it held %q", after, before)
			}
		})
	}
}

// TestAnUploadIntoARootInsideTheDataDirectoryLands: a root strictly inside the
// data directory serves what lies under it, and takes an upload as any root
// does.
func TestAnUploadIntoARootInsideTheDataDirectoryLands(t *testing.T) {
	f := newDataDirRoot(t)
	inside := filepath.Join(f.dataDir, "music")
	if err := os.MkdirAll(inside, 0o755); err != nil {
		t.Fatal(err)
	}
	m := managerFencing(t, f.dataDir, []string{inside})
	body := []byte("AUDIO-BYTES")
	s := mustCreate(t, m, []FileDecl{{Path: "Album/01.flac", Size: int64(len(body))}}, CreateOptions{})
	writeAll(t, m, s.ID, s.Files[0].ID, body, 1024)
	res, err := m.Commit(s.ID)
	if err != nil || res.Committed != 1 {
		t.Fatalf("Commit = %+v, %v; want the file committed", res, err)
	}
	if got, err := os.ReadFile(filepath.Join(inside, "Album", "01.flac")); err != nil || string(got) != string(body) {
		t.Errorf("the committed file = %q, %v", got, err)
	}
}

// TestAnUploadReachesARootInsideTheDataDirectoryByItsOwnName: through the root
// around the data directory it is refused as the rest of it is, and by its own
// name it lands, its first write making a root that is not there yet.
func TestAnUploadReachesARootInsideTheDataDirectoryByItsOwnName(t *testing.T) {
	body := []byte("AUDIO-BYTES")
	declare := func(p string) []FileDecl { return []FileDecl{{Path: p, Size: int64(len(body))}} }
	t.Run("through the root around it", func(t *testing.T) {
		f := newDataDirRoot(t)
		inside := filepath.Join(f.dataDir, "music")
		if err := os.MkdirAll(inside, 0o755); err != nil {
			t.Fatal(err)
		}
		m := managerFencing(t, f.dataDir, []string{f.root, inside})
		if s, err := m.Create(declare("state/music/01.flac"), CreateOptions{Root: f.root}); !errors.Is(err, fsutil.ErrInDataDir) {
			t.Errorf("Create = %+v, %v; want ErrInDataDir", s, err)
		}
	})
	t.Run("by its own name, not there yet", func(t *testing.T) {
		f := newDataDirRoot(t)
		inside := filepath.Join(f.dataDir, "music")
		m := managerFencing(t, f.dataDir, []string{f.root, inside})
		s, err := m.Create(declare("Album/01.flac"), CreateOptions{Root: inside})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		writeAll(t, m, s.ID, s.Files[0].ID, body, 1024)
		if res, err := m.Commit(s.ID); err != nil || res.Committed != 1 {
			t.Fatalf("Commit = %+v, %v; want the file committed", res, err)
		}
		if got, err := os.ReadFile(filepath.Join(inside, "Album", "01.flac")); err != nil || string(got) != string(body) {
			t.Errorf("the committed file = %q, %v", got, err)
		}
	})
}

// TestAnUploadsFailedLookupKeepsItsOwnError: a folder on a destination's way
// that cannot be looked at refuses a create, and a commit whole, with the
// lookup's own error, and fails the file it stops just before its rename, for
// a reason that names the error and no path: nothing is staged or renamed on a
// guess.
func TestAnUploadsFailedLookupKeepsItsOwnError(t *testing.T) {
	f := newDataDirRoot(t)
	if err := os.Mkdir(filepath.Join(f.root, "Album"), 0o755); err != nil {
		t.Fatal(err)
	}
	d, err := fsutil.IdentifyDataDir(f.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	failFrom, looks := 1, 0 // the look at the folder that fails, and every one after it
	d.Stat = func(p string) (os.FileInfo, error) {
		if filepath.Base(p) == "Album" {
			if looks++; looks >= failFrom {
				return nil, &os.PathError{Op: "stat", Path: p, Err: fs.ErrPermission}
			}
		}
		return os.Stat(p)
	}
	m := managerKeeping(d, []string{f.root})
	body := []byte("AUDIO-BYTES")
	decls := []FileDecl{{Path: "Album/01.flac", Size: int64(len(body))}}
	refused := func(what string, err error, before []string) {
		t.Helper()
		if !errors.Is(err, fs.ErrPermission) || errors.Is(err, fsutil.ErrInDataDir) {
			t.Errorf("%s = %v, want the lookup's own error", what, err)
		}
		if after := treeOf(t, f.root); !slices.Equal(after, before) {
			t.Errorf("%s wrote: the tree holds %q, it held %q", what, after, before)
		}
	}
	before := treeOf(t, f.root)
	_, err = m.Create(decls, CreateOptions{})
	refused("Create", err, before)

	failFrom, looks = 2, 0
	s := mustCreate(t, m, decls, CreateOptions{})
	writeAll(t, m, s.ID, s.Files[0].ID, body, 1024)
	before = treeOf(t, f.root)
	_, err = m.Commit(s.ID)
	refused("Commit", err, before)

	failFrom, looks = 2, 0 // the commit's look passes, and the file's own fails
	res, err := m.Commit(s.ID)
	if err != nil || res.Failed != 1 || !strings.Contains(res.Outcomes[0].Reason, fs.ErrPermission.Error()) {
		t.Fatalf("Commit = %+v, %v; want its one file failed for the lookup's own error", res, err)
	}
	if reason := res.Outcomes[0].Reason; strings.ContainsRune(reason, filepath.Separator) {
		t.Errorf("the failed file's reason names a path: %q", reason)
	}
	if _, err := os.Lstat(filepath.Join(f.root, "Album", "01.flac")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the file landed: %v", err)
	}
}

// TestAnUploadItsFirstCheckRefusesAsksNothingMore: a create and a commit the
// root guard refuses, and a finished file whose destination resolves outside its
// root just before its rename, give the first check's own answer, and nothing
// looks at the disk for the data directory.
func TestAnUploadItsFirstCheckRefusesAsksNothingMore(t *testing.T) {
	refusal := errors.New("the root guard's own answer")
	body := []byte("AUDIO-BYTES")
	decls := []FileDecl{{Path: "Album/01.flac", Size: int64(len(body))}}
	type rig struct {
		root  string
		m     *Manager
		guard error // the root guard's answer
		looks int   // at the disk, for the data directory
	}
	newRig := func(t *testing.T) *rig {
		t.Helper()
		f := newDataDirRoot(t)
		d, err := fsutil.IdentifyDataDir(f.dataDir)
		if err != nil {
			t.Fatal(err)
		}
		r := &rig{root: f.root}
		d.Stat = func(p string) (os.FileInfo, error) {
			r.looks++
			return os.Stat(p)
		}
		r.m = managerKeeping(d, []string{f.root}, WithRootGuard(func([]string) error { return r.guard }))
		return r
	}
	// finished is an upload the guard let through, its file complete.
	finished := func(t *testing.T, r *rig) sessionDoc {
		t.Helper()
		s := mustCreate(t, r.m, decls, CreateOptions{})
		writeAll(t, r.m, s.ID, s.Files[0].ID, body, 1024)
		if r.looks == 0 {
			t.Fatal("premise: a create the guard lets through never looked for the data directory")
		}
		r.looks = 0
		doc, err := r.m.findSession(s.ID)
		if err != nil {
			t.Fatal(err)
		}
		return doc
	}
	t.Run("a create", func(t *testing.T) {
		r := newRig(t)
		r.guard = refusal
		if s, err := r.m.Create(decls, CreateOptions{}); !errors.Is(err, refusal) {
			t.Errorf("Create = %+v, %v; want the guard's own answer", s, err)
		}
		if r.looks != 0 {
			t.Errorf("a refused create looked for the data directory %d times", r.looks)
		}
	})
	t.Run("a commit", func(t *testing.T) {
		r := newRig(t)
		doc := finished(t, r)
		r.guard = refusal
		if res, err := r.m.Commit(doc.ID); !errors.Is(err, refusal) {
			t.Errorf("Commit = %+v, %v; want the guard's own answer", res, err)
		}
		if r.looks != 0 {
			t.Errorf("a refused commit looked for the data directory %d times", r.looks)
		}
	})
	t.Run("a file whose destination resolves outside its root", func(t *testing.T) {
		r := newRig(t)
		doc := finished(t, r)
		linkOrSkip(t, t.TempDir(), filepath.Join(r.root, "Album"))
		outside := AssertRootContains(r.root, filepath.Join(r.root, "Album", "01.flac"))
		if outside == nil {
			t.Fatal("premise: the destination resolves inside its root")
		}
		out, _ := r.m.commitOne(doc, doc.ID, doc.Files[0])
		if out.Status != "failed" || out.Reason != outside.Error() {
			t.Errorf("the file's outcome = %+v, want failed: %v", out, outside)
		}
		if r.looks != 0 {
			t.Errorf("a refused file looked for the data directory %d times", r.looks)
		}
	})
}

// TestACommitIntoTheDataDirectoryIsRefusedWholeAndRenamesNothing: a
// destination's folder that becomes a link to the data directory after the
// create refuses the commit whole, before any file is renamed, the other
// file's included, and the session stays as it was.
func TestACommitIntoTheDataDirectoryIsRefusedWholeAndRenamesNothing(t *testing.T) {
	f := newDataDirRoot(t)
	m := managerFencing(t, f.dataDir, []string{f.root})
	a, b := []byte("AUDIO-A"), []byte("AUDIO-B")
	s := mustCreate(t, m, []FileDecl{
		{Path: "Other/01.flac", Size: int64(len(a))},
		{Path: "Album/02.flac", Size: int64(len(b))},
	}, CreateOptions{})
	writeAll(t, m, s.ID, s.Files[0].ID, a, 1024)
	writeAll(t, m, s.ID, s.Files[1].ID, b, 1024)
	linkOrSkip(t, f.dataDir, filepath.Join(f.root, "Album"))
	before := treeOf(t, f.root)

	res, err := m.Commit(s.ID)
	if !errors.Is(err, fsutil.ErrInDataDir) {
		t.Fatalf("Commit = %+v, %v; want ErrInDataDir", res, err)
	}
	if after := treeOf(t, f.root); !slices.Equal(after, before) {
		t.Errorf("the refused commit renamed: the tree holds %q, it held %q", after, before)
	}
	if _, err := m.Get(s.ID); err != nil {
		t.Errorf("the refused commit took its session: %v", err)
	}
}

// TestACommitFailsAFileWhoseDestinationMovesIntoTheDataDirectoryBeforeItsRename:
// the commit's look found both destinations outside the data directory, and
// the second's folder becomes a link to it while the first is committed (at
// the first's existence check): that file fails, nothing renamed into the
// data directory, and the first lands.
func TestACommitFailsAFileWhoseDestinationMovesIntoTheDataDirectoryBeforeItsRename(t *testing.T) {
	f := newDataDirRoot(t)
	first := filepath.Join(f.root, "Other", "01.flac")
	var linkErr error
	linked := false
	m := managerFencing(t, f.dataDir, []string{f.root}, WithDestStat(func(p string) (os.FileInfo, error) {
		if p == first && !linked {
			linked = true
			linkErr = os.Symlink(f.dataDir, filepath.Join(f.root, "Album"))
		}
		return os.Stat(p)
	}))
	a, b := []byte("AUDIO-A"), []byte("AUDIO-B")
	s := mustCreate(t, m, []FileDecl{
		{Path: "Other/01.flac", Size: int64(len(a))},
		{Path: "Album/02.flac", Size: int64(len(b))},
	}, CreateOptions{})
	writeAll(t, m, s.ID, s.Files[0].ID, a, 1024)
	writeAll(t, m, s.ID, s.Files[1].ID, b, 1024)

	res, err := m.Commit(s.ID)
	if !linked {
		t.Fatal("premise: the commit never asked for the first file's existence check")
	}
	if linkErr != nil {
		t.Skipf("this host cannot make a symbolic link: %v", linkErr)
	}
	if err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if res.Committed != 1 || res.Failed != 1 || len(res.Outcomes) != 2 {
		t.Fatalf("Commit = %+v; want the first file committed and the second failed", res)
	}
	if o := res.Outcomes[1]; o.Status != "failed" || !strings.Contains(o.Reason, "data directory") {
		t.Errorf("the second file's outcome = %+v, want failed for the data directory", o)
	}
	if _, err := os.Lstat(filepath.Join(f.dataDir, "02.flac")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the second file landed in the data directory: %v", err)
	}
	if got, err := os.ReadFile(first); err != nil || string(got) != string(a) {
		t.Errorf("the first file = %q, %v; want it committed", got, err)
	}
}
