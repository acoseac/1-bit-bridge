package fsutil

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

// dataDirFixture is a temp dir holding a data directory, state, with a file
// in it, and a library root, music, beside it.
type dataDirFixture struct {
	tmp, state, file, music string
}

func newDataDirFixture(t *testing.T) dataDirFixture {
	t.Helper()
	tmp := t.TempDir()
	f := dataDirFixture{
		tmp:   tmp,
		state: filepath.Join(tmp, "state"),
		music: filepath.Join(tmp, "music"),
	}
	f.file = filepath.Join(f.state, "library.bin")
	for _, d := range []string{f.state, f.music} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{f.file, filepath.Join(f.music, "a.flac")} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

// identified is the data directory at dir with its identity.
func identified(t *testing.T, dir string) DataDir {
	t.Helper()
	d, err := IdentifyDataDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// requireCheck requires Check to answer want, nil for a path outside, for
// each of paths.
func requireCheck(t *testing.T, d DataDir, roots []string, want error, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if err := d.Check(p, roots); !errors.Is(err, want) {
			t.Errorf("Check(%s) = %v, want %v", p, err, want)
		}
	}
}

// TestNamesComparesSpellingsAlone: by name, the data directory and what lies
// below it are in it, whichever root around it they are reached through, and
// what is reached through a root inside it is not. None of these paths is on
// the disk.
func TestNamesComparesSpellingsAlone(t *testing.T) {
	abs := func(p string) string {
		if runtime.GOOS == "windows" {
			return `C:` + filepath.FromSlash(p)
		}
		return p
	}
	folds := runtime.GOOS == "windows" || runtime.GOOS == "darwin"
	d := DataDir{Dir: abs("/nowhere/lib/state/")}
	for _, c := range []struct {
		root, path string
		want       bool
	}{
		{"/nowhere/lib", "/nowhere/lib/state", true},
		{"/nowhere/lib", "/nowhere/lib/state/x/y.bin", true},
		{"/nowhere/lib", "/nowhere/lib/STATE/x", folds},
		{"/nowhere/LIB", "/nowhere/LIB/state", folds},
		{"/nowhere/lib", "/nowhere/lib", false},
		{"/nowhere/lib", "/nowhere/lib/states/x", false},
		{"/nowhere/lib", "/nowhere/lib/a/state", false},
		{"/nowhere/lib", "/nowhere/lib/state/..x", true},
		{"/", "/nowhere/lib/state", true},
		{"/nowhere/lib/state", "/nowhere/lib/state", true},
		{"/nowhere/lib/state", "/nowhere/lib/state/x", true},
		{"/nowhere/lib/state/inner", "/nowhere/lib/state/inner", false},
		{"/nowhere/lib/state/inner", "/nowhere/lib/state/inner/a.flac", false},
		{"/nowhere/lib", "/nowhere/lib/state/inner/a.flac", true},
	} {
		if got := d.Names(abs(c.root), abs(c.path)); got != c.want {
			t.Errorf("Names(%s, %s) = %v, want %v", c.root, c.path, got, c.want)
		}
	}
}

// TestTheDataDirectorysNamesFoldAsItsFolderDoes: on macOS the constructor asks
// the folder that holds the data directory, once, whether it folds the case of
// names. A name that differs from the data directory's in case alone is another
// one only where that folder says so, for Names and for Check's roots alike.
// No other system asks.
func TestTheDataDirectorysNamesFoldAsItsFolderDoes(t *testing.T) {
	f := newDataDirFixture(t)
	inner := filepath.Join(f.state, "inner")
	if err := os.Mkdir(inner, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, folding := range []CaseFolding{CaseSensitive, CaseInsensitive, CaseUnknown} {
		t.Run(folding.String(), func(t *testing.T) {
			var asked []string
			d, err := identify(f.state+string(filepath.Separator), "darwin", func(dir string) CaseFolding {
				asked = append(asked, dir)
				return folding
			})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(asked, []string{f.tmp}) {
				t.Errorf("the folders asked are %q, want %q", asked, f.tmp)
			}
			folds := folding != CaseSensitive || runtime.GOOS == "windows" // whose filepath.Rel folds
			if got := d.Names(f.tmp, filepath.Join(f.tmp, "State", "a.flac")); got != folds {
				t.Errorf("a file in State is in the data directory state: %v, want %v", got, folds)
			}
			if !d.Names(f.tmp, f.state) || !d.Names(f.tmp, f.file) {
				t.Error("the data directory is not in itself by its own spelling")
			}
			root, want := filepath.Join(f.tmp, "State", "inner"), ErrInDataDir
			if folds {
				want = nil
			}
			requireCheck(t, d, []string{root}, want, inner)
			requireCheck(t, d, []string{inner}, nil, inner)
		})
	}
	for _, goos := range []string{"linux", "windows"} {
		_, err := identify(f.state, goos, func(dir string) CaseFolding {
			t.Errorf("on %s the folder %s is asked", goos, dir)
			return CaseUnknown
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// TestTheZeroDataDirHoldsNothing: no data directory names and holds nothing,
// a relative root and the working directory among them, and one built from its
// name alone is asked by that alone.
func TestTheZeroDataDirHoldsNothing(t *testing.T) {
	f := newDataDirFixture(t)
	t.Chdir(f.state)
	var none DataDir
	for _, p := range []string{".", "library.bin", f.state, f.file} {
		if none.Names(".", p) || none.Names(f.tmp, p) {
			t.Errorf("no data directory names %s", p)
		}
	}
	requireCheck(t, none, nil, nil, f.state, f.file)
	requireCheck(t, DataDir{Dir: f.state}, nil, nil, f.state, f.file, filepath.Join(f.state, "missing"))
}

// TestIdentifyRefusesWhatIsNoDirectory: a data directory that is not there,
// one that is a file, and none are errors.
func TestIdentifyRefusesWhatIsNoDirectory(t *testing.T) {
	f := newDataDirFixture(t)
	for name, dir := range map[string]string{"none": "", "not there": filepath.Join(f.tmp, "missing"), "a file": f.file} {
		if d, err := IdentifyDataDir(dir); err == nil {
			t.Errorf("%s: IdentifyDataDir = %+v, want an error", name, d)
		}
	}
}

// TestCheckKnowsTheDataDirectoryThroughALink: what leads into the data
// directory through a link is in it, whether the link is a path's or the
// configured data directory's own, and what leads elsewhere is not.
func TestCheckKnowsTheDataDirectoryThroughALink(t *testing.T) {
	f := newDataDirFixture(t)
	sub := filepath.Join(f.music, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(f.tmp, "state-link")
	symlinkOrSkip(t, f.state, link)
	symlinkOrSkip(t, f.state, filepath.Join(f.music, "to-state"))
	symlinkOrSkip(t, f.file, filepath.Join(f.music, "to-file"))
	symlinkOrSkip(t, sub, filepath.Join(f.music, "to-sub"))
	for _, dir := range []string{f.state, link} {
		d := identified(t, dir)
		requireCheck(t, d, []string{f.music}, ErrInDataDir, f.state, f.file, link,
			filepath.Join(f.music, "to-state"),
			filepath.Join(f.music, "to-state", "library.bin"),
			filepath.Join(f.music, "to-file"))
		requireCheck(t, d, []string{f.music}, nil, f.tmp, f.music, filepath.Join(f.music, "a.flac"), filepath.Join(f.music, "to-sub"))
	}
}

// TestCheckKnowsAnotherCaseWhereTheVolumeFoldsIt: on a volume that folds
// case, the data directory spelled in another case is the data directory.
func TestCheckKnowsAnotherCaseWhereTheVolumeFoldsIt(t *testing.T) {
	f := newDataDirFixture(t)
	other := filepath.Join(f.tmp, "STATE")
	a, errA := os.Stat(f.state)
	b, errB := os.Stat(other)
	if errA != nil || errB != nil || !os.SameFile(a, b) {
		t.Skip("this volume does not fold case")
	}
	requireCheck(t, identified(t, f.state), nil, ErrInDataDir, other, filepath.Join(other, "LIBRARY.BIN"))
	requireCheck(t, identified(t, other), nil, ErrInDataDir, f.file)
}

// TestCheckEndsAtARoot: a root inside the data directory is served, however
// the data directory is spelled, and so is what a link leads to in another
// one; the rest of the data directory is not, and neither is a root that is
// the data directory.
func TestCheckEndsAtARoot(t *testing.T) {
	f := newDataDirFixture(t)
	for _, p := range []string{"one/album", "two"} {
		if err := os.MkdirAll(filepath.Join(f.state, filepath.FromSlash(p)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(f.tmp, "state-link")
	symlinkOrSkip(t, f.state, link)
	for _, dir := range []string{f.state, link} {
		d := identified(t, dir)
		one, two := filepath.Join(dir, "one"), filepath.Join(dir, "two")
		symlinkOrSkip(t, two, filepath.Join(one, filepath.Base(dir)+"-to-two"))
		symlinkOrSkip(t, f.state, filepath.Join(one, filepath.Base(dir)+"-up"))
		roots := []string{one, two}
		requireCheck(t, d, roots, nil, one, filepath.Join(one, "album"), filepath.Join(one, filepath.Base(dir)+"-to-two"))
		requireCheck(t, d, roots, ErrInDataDir, f.state, f.file, filepath.Join(one, filepath.Base(dir)+"-up", "library.bin"))
		requireCheck(t, d, []string{one}, ErrInDataDir, two, filepath.Join(one, filepath.Base(dir)+"-to-two"))
		requireCheck(t, d, []string{dir}, ErrInDataDir, dir, f.file)
	}
}

// TestCheckReturnsALookupThatFails: a path that is not there, a folder above
// a path that cannot be looked at, and one whose identity cannot be read are
// errors of their own, never an answer.
func TestCheckReturnsALookupThatFails(t *testing.T) {
	f := newDataDirFixture(t)
	d := identified(t, f.state)
	requireCheck(t, d, nil, fs.ErrNotExist, filepath.Join(f.music, "missing"), filepath.Join(f.state, "missing"))
	song := filepath.Join(f.music, "a.flac")
	d.Stat = func(p string) (os.FileInfo, error) {
		if filepath.Base(p) == "music" {
			return nil, &os.PathError{Op: "stat", Path: p, Err: fs.ErrPermission}
		}
		return os.Stat(p)
	}
	requireCheck(t, d, nil, fs.ErrPermission, song)
	d.Stat = func(p string) (os.FileInfo, error) {
		info, err := os.Stat(p)
		return noIdentity{info}, err
	}
	requireCheck(t, d, nil, os.ErrInvalid, song)
}

// noIdentity is a file's information whose identity cannot be read.
type noIdentity struct{ os.FileInfo }
