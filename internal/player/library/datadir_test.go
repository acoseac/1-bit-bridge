package library

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	bridgefs "github.com/acoseac/1-bit-bridge/internal/fs"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/player/engine"
)

// dataDirLibrary is the fixture's library with the bridge's own data
// directory, state, inside its root, holding x.flac, and the root's own a.flac.
// stat, when it is not nil, is how its identity is looked up.
func dataDirLibrary(t *testing.T, stat func(string) (os.FileInfo, error)) (f *libraryFixture, held, track engine.Reference) {
	t.Helper()
	f = newLibraryFixture(t)
	held, track = f.add("state/x.flac", []byte("the bridge's own")), f.add("a.flac", []byte("the library's"))
	d, err := fsutil.IdentifyDataDir(filepath.Join(f.root, "state"))
	if err != nil {
		t.Fatal(err)
	}
	if stat != nil {
		d.Stat = stat
	}
	f.paths = bridgefs.New([]string{f.root}).WithDataDir(d)
	if f.r, err = New(Config{Store: f.store, Paths: f.paths}); err != nil {
		t.Fatal(err)
	}
	return f, held, track
}

// TestTheResolverOpensNothingOfTheDataDirectory: a track in the bridge's own
// data directory, by its name or through a link, and one whose file becomes a
// link into it between the check and the open, are outside the library.
func TestTheResolverOpensNothingOfTheDataDirectory(t *testing.T) {
	f, held, track := dataDirLibrary(t, nil)
	c, err := f.open(held)
	f.refusedWith("a file of the data directory", c, err, ReasonOutsideLibrary)
	if c, err = f.open(track); err != nil {
		t.Fatalf("the library's own track: %v", err)
	}
	if got := read(t, c); string(got) != "the library's" {
		t.Errorf("the library's own track read %q", got)
	}
	if runtime.GOOS == "windows" {
		t.Skip("the rest needs a symbolic link, which this host may refuse")
	}
	into := filepath.Join(f.root, "state", "x.flac")
	if err := os.Symlink(into, filepath.Join(f.root, "linked.flac")); err != nil {
		t.Fatal(err)
	}
	c, err = f.open(f.index("linked.flac"))
	f.refusedWith("a link into the data directory", c, err, ReasonOutsideLibrary)

	file := filepath.Join(f.root, "a.flac")
	f.r.cfg.Seams = &Seams{BeforeOpen: func() {
		if err := os.Remove(file); err != nil {
			t.Error(err)
		}
		if err := os.Symlink(into, file); err != nil {
			t.Error(err)
		}
	}}
	c, err = f.open(track)
	f.refusedWith("a link into it swapped in after the check", c, err, ReasonOutsideLibrary)
}

// TestAFailedLookupKeepsItsOwnReason: a folder above a track that cannot be
// looked at is refused as a file the bridge may not read, never as one that
// lies outside the library, and is not opened.
func TestAFailedLookupKeepsItsOwnReason(t *testing.T) {
	f, _, track := dataDirLibrary(t, func(p string) (os.FileInfo, error) {
		if filepath.Base(p) == "Music" {
			return nil, &os.PathError{Op: "stat", Path: p, Err: fs.ErrPermission}
		}
		return os.Stat(p)
	})
	c, err := f.open(track)
	f.refusedWith("a track below a folder that cannot be looked at", c, err, engine.ReasonMissing)
}
