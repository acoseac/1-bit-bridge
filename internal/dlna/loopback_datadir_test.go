package dlna

import (
	"context"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// dataDirFixture is the loopback fixture with the bridge's own data
// directory inside its library root: a folder named state holding one file,
// indexed as the track "held".
type dataDirFixture struct {
	*loopbackFixture
	dataDir string
	held    []byte
}

// checkedLib is the fixture's library with the bridge's own data directory,
// which it answers as serve's library does, by the resolver's check.
type checkedLib struct {
	loopbackLib
	dataDir fsutil.DataDir
	roots   func() []string
}

func (l checkedLib) CheckDataDir(path string) error { return l.dataDir.Check(path, l.roots()) }

// checked is f's library with dataDir as the bridge's own, or none for "".
func (f *loopbackFixture) checked(t *testing.T, dataDir string) checkedLib {
	t.Helper()
	l := checkedLib{loopbackLib: f.lib, roots: f.roots}
	if dataDir != "" {
		var err error
		if l.dataDir, err = fsutil.IdentifyDataDir(dataDir); err != nil {
			t.Fatal(err)
		}
	}
	return l
}

func newDataDirFixture(t *testing.T) *dataDirFixture {
	t.Helper()
	f := &dataDirFixture{loopbackFixture: newLoopbackFixture(t), held: []byte("DATA-DIRECTORY-CONTENT")}
	f.dataDir = filepath.Join(f.root, "state")
	mustMkdir(t, f.dataDir)
	mustWrite(t, filepath.Join(f.dataDir, "library.bin"), f.held)
	f.add("held", filepath.Join(f.dataDir, "library.bin"), ".bin")
	return f
}

// keeping is the route with dataDir as the bridge's own data directory.
func (f *loopbackFixture) keeping(t *testing.T, dataDir string) *loopbackHandler {
	t.Helper()
	return &loopbackHandler{lib: f.checked(t, dataDir), roots: f.roots, enabled: serving}
}

// requireTrack asks the handler for one track and requires it served whole.
func requireTrack(t *testing.T, h http.Handler, id string, want []byte) {
	t.Helper()
	rec := loopbackGet(h, http.MethodGet, "/dlna/file/"+id, "127.0.0.1:50000", nil)
	if rec.Code != http.StatusOK || rec.Body.String() != string(want) {
		t.Fatalf("%s: status %d, %d bytes, want 200 and the file whole", id, rec.Code, rec.Body.Len())
	}
}

// requireNoTrack asks the handler for one track and requires the answer a
// track the route does not have gets, with none of the file's bytes.
func requireNoTrack(t *testing.T, h http.Handler, id string, never []byte) {
	t.Helper()
	rec := loopbackGet(h, http.MethodGet, "/dlna/file/"+id, "127.0.0.1:50000", nil)
	assertRefusal(t, rec, http.StatusNotFound, "not_found", never)
}

// TestTheLoopbackRouteServesNothingOfTheDataDirectory: a track whose file
// is in the bridge's own data directory answers as a track the route does
// not have, however the path reaches it, while the library beside it is
// served as before.
func TestTheLoopbackRouteServesNothingOfTheDataDirectory(t *testing.T) {
	t.Run("a file in it", func(t *testing.T) {
		f := newDataDirFixture(t)
		h := f.keeping(t, f.dataDir)
		requireNoTrack(t, h, "held", f.held)
		requireTrack(t, h, "inside", f.track)
		// The control: with no data directory the same file is served, so
		// the answer above is the data directory's and nothing else's.
		requireTrack(t, f.keeping(t, ""), "held", f.held)
	})
	t.Run("a link to a file in it", func(t *testing.T) {
		f := newDataDirFixture(t)
		mustSymlink(t, filepath.Join(f.dataDir, "library.bin"), filepath.Join(f.root, "linked.bin"))
		f.add("linked", filepath.Join(f.root, "linked.bin"), ".bin")
		requireNoTrack(t, f.keeping(t, f.dataDir), "linked", f.held)
		requireTrack(t, f.keeping(t, ""), "linked", f.held)
	})
	t.Run("a link to it", func(t *testing.T) {
		f := newDataDirFixture(t)
		mustSymlink(t, f.dataDir, filepath.Join(f.root, "alias"))
		f.add("aliased", filepath.Join(f.root, "alias", "library.bin"), ".bin")
		requireNoTrack(t, f.keeping(t, f.dataDir), "aliased", f.held)
		requireTrack(t, f.keeping(t, ""), "aliased", f.held)
	})
	t.Run("configured through a link", func(t *testing.T) {
		f := newDataDirFixture(t)
		link := filepath.Join(filepath.Dir(f.root), "state-link")
		mustSymlink(t, f.dataDir, link)
		requireNoTrack(t, f.keeping(t, link), "held", f.held)
		requireTrack(t, f.keeping(t, link), "inside", f.track)
	})
	t.Run("configured in another case", func(t *testing.T) {
		f := newDataDirFixture(t)
		variant := filepath.Join(f.root, "STATE")
		a, errA := os.Stat(variant)
		b, errB := os.Stat(f.dataDir)
		if errA != nil || errB != nil || !os.SameFile(a, b) {
			t.Skip("this volume tells names apart by case")
		}
		requireNoTrack(t, f.keeping(t, variant), "held", f.held)
		requireTrack(t, f.keeping(t, variant), "inside", f.track)
	})
}

// TestALoopbackRootInsideTheDataDirectoryKeepsServing: a library root
// strictly inside the data directory serves its tracks, and what it reaches
// above itself stays outside the library.
func TestALoopbackRootInsideTheDataDirectoryKeepsServing(t *testing.T) {
	f := newLoopbackFixture(t)
	h := f.keeping(t, filepath.Dir(f.root))
	requireTrack(t, h, "inside", f.track)
	mustSymlink(t, filepath.Join("..", "outside", "secret.flac"), filepath.Join(f.root, "up.flac"))
	f.add("up", filepath.Join(f.root, "up.flac"), ".flac")
	rec := loopbackGet(h, http.MethodGet, "/dlna/file/up", "127.0.0.1:50000", nil)
	assertRefusal(t, rec, http.StatusForbidden, "outside_library", f.secret)
}

// TestALoopbackRootThatIsTheDataDirectoryServesNothing: a library root that
// is the data directory itself serves none of its files.
func TestALoopbackRootThatIsTheDataDirectoryServesNothing(t *testing.T) {
	f := newLoopbackFixture(t)
	requireNoTrack(t, f.keeping(t, f.root), "inside", f.track[:256])
}

// TestAFileSwappedIntoTheDataDirectoryIsNotServed: a track's file replaced,
// before the open or after it, by a link into the data directory is
// answered as no track, by the resolution after the open.
func TestAFileSwappedIntoTheDataDirectoryIsNotServed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the swap replaces a file with a symbolic link")
	}
	for _, at := range []string{"before the open", "after the open"} {
		t.Run(at, func(t *testing.T) {
			f := newDataDirFixture(t)
			track := filepath.Join(f.root, "Artist", "Album", "01.flac")
			swap := func() {
				if err := os.Remove(track); err != nil {
					t.Error(err)
					return
				}
				if err := os.Symlink(filepath.Join(f.dataDir, "library.bin"), track); err != nil {
					t.Error(err)
				}
			}
			h := f.keeping(t, f.dataDir)
			if at == "before the open" {
				h.beforeOpen = swap
			} else {
				h.afterOpen = swap
			}
			requireNoTrack(t, h, "inside", f.held)
		})
	}
}

// TestALookupThatFailsIsTheLoopbackRoutesOwnError: a folder above the track
// that cannot be looked at, before the open or after it, is answered as a file
// that could not be opened, never as no track and never with the file.
func TestALookupThatFailsIsTheLoopbackRoutesOwnError(t *testing.T) {
	for _, tc := range []struct {
		name string
		from int // the look that fails, and every one after it
	}{{"before the open", 1}, {"after the open", 2}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDataDirFixture(t)
			lib, looks := f.checked(t, f.dataDir), 0
			lib.dataDir.Stat = func(p string) (os.FileInfo, error) {
				if filepath.Base(p) == "Album" {
					if looks++; looks >= tc.from {
						return nil, &os.PathError{Op: "stat", Path: p, Err: fs.ErrPermission}
					}
				}
				return os.Stat(p)
			}
			h := &loopbackHandler{lib: lib, roots: f.roots, enabled: serving}
			rec := loopbackGet(h, http.MethodGet, "/dlna/file/inside", "127.0.0.1:50000", nil)
			assertRefusal(t, rec, http.StatusInternalServerError, "internal", f.track[:256])
			if looks != tc.from {
				t.Errorf("the folder was looked at %d times, want %d", looks, tc.from)
			}
		})
	}
}

// TestTheLoopbackServerServesNothingOfTheDataDirectory drives the listener
// serve starts, whose library knows the data directory.
func TestTheLoopbackServerServesNothingOfTheDataDirectory(t *testing.T) {
	f := newDataDirFixture(t)
	srv := NewLoopbackServer(LoopbackConfig{Library: f.checked(t, f.dataDir), Roots: f.roots, Enabled: serving, Port: 0})
	if err := srv.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = srv.Stop(context.Background()) })
	requireServed(t, srv.BaseURL()+"/dlna/file/inside", f.track)
	status, body := serverGet(t, srv.BaseURL()+"/dlna/file/held")
	if status != http.StatusNotFound || refusalCode(body) != "not_found" || strings.Contains(string(body), string(f.held)) {
		t.Fatalf("a file in the data directory: status %d, %q", status, short(string(body)))
	}
}
