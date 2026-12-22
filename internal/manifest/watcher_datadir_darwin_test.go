package manifest

import (
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

// The bridge's own data directory is never library content, and the watcher
// holds no file in it open.

// heldOpen is how many of this process's open files are the files at paths,
// matched by device and inode as libraryFiles matches them.
func heldOpen(t *testing.T, paths ...string) int {
	t.Helper()
	type id struct{ dev, ino uint64 }
	on := make(map[id]bool, len(paths))
	for _, p := range paths {
		var st syscall.Stat_t
		if err := syscall.Stat(p, &st); err != nil {
			t.Fatal(err)
		}
		on[id{uint64(st.Dev), st.Ino}] = true
	}
	d, err := os.Open("/dev/fd")
	if err != nil {
		t.Fatal(err)
	}
	names, err := d.Readdirnames(-1)
	_ = d.Close()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, name := range names {
		fd, err := strconv.Atoi(name)
		if err != nil {
			continue
		}
		var st syscall.Stat_t
		if syscall.Fstat(fd, &st) != nil {
			continue
		}
		if on[id{uint64(st.Dev), st.Ino}] {
			n++
		}
	}
	return n
}

// stateFiles makes the files of a data directory at state and returns them.
func stateFiles(t *testing.T, state string) []string {
	t.Helper()
	files := []string{filepath.Join(state, "library.bin"), filepath.Join(state, "sub", "c.bin")}
	for _, f := range files {
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("state"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return files
}

func TestTheWatcherWatchesNothingInTheDataDirectoryInARoot(t *testing.T) {
	libDir, _, w := newWatcherFixture(t, "Music", time.Hour)
	makeAlbums(t, libDir, 1, 2)
	state := filepath.Join(libDir, "state")
	files := stateFiles(t, state)
	nameDataDir(w.scanner, state)
	startWatcher(t, w)
	requireDataDirUnwatched(t, w, files)
}

// requireDataDirUnwatched asserts that w watches the album beside the data
// directory, state, and nothing in it.
func requireDataDirUnwatched(t *testing.T, w *Watcher, files []string) {
	t.Helper()
	if !watched(w, "Album00") {
		t.Fatal("the album beside the data directory is not watched")
	}
	if watched(w, "state") || watched(w, "sub") {
		t.Errorf("the data directory is watched: %q", w.w.WatchList())
	}
	if n := heldOpen(t, files...); n != 0 {
		t.Errorf("the watcher holds %d files of the data directory open, want 0", n)
	}
}

// A linked root is watched where it leads, and the data directory in it is
// named through the root as configured.
func TestTheWatcherWatchesNothingInTheDataDirectoryInALinkedRoot(t *testing.T) {
	libDir, _, w := newWatcherFixture(t, "Music", time.Hour)
	makeAlbums(t, libDir, 1, 2)
	files := stateFiles(t, filepath.Join(libDir, "state"))
	link := filepath.Join(t.TempDir(), "library")
	linkOrSkip(t, libDir, link)
	w.scanner.SetRoots([]string{link})
	nameDataDir(w.scanner, filepath.Join(link, "state"))
	startWatcher(t, w)
	requireDataDirUnwatched(t, w, files)
}

// A root that is the data directory serves nothing: it is left out of the
// watch, and is not said to have failed.
func TestTheWatcherLeavesOutARootThatIsTheDataDirectory(t *testing.T) {
	libDir, _, w := newWatcherFixture(t, "Music", time.Hour)
	makeAlbums(t, libDir, 1, 2)
	state := filepath.Join(t.TempDir(), "state")
	files := stateFiles(t, state)
	w.scanner.SetRoots([]string{state, libDir})
	nameDataDir(w.scanner, state)
	rec := loggingtest.Record(t)
	startWatcher(t, w)
	requireDataDirUnwatched(t, w, files)
	if lines := rec.Lines(msgInitialWatchFailed); len(lines) != 0 {
		t.Errorf("the start says a watch failed: %q", lines)
	}
}

// A budget that fits the library without the data directory's folders, and
// not with them, keeps the watch on: the library's folder, the album and its
// two tracks, and the data directory as an entry of the folder that holds it.
func TestTheWatchBudgetLeavesTheDataDirectoryOut(t *testing.T) {
	libDir, _, w := newWatcherFixture(t, "Music", time.Hour)
	makeAlbums(t, libDir, 1, 2)
	state := filepath.Join(libDir, "state")
	files := stateFiles(t, state)
	nameDataDir(w.scanner, state)
	w.fds.budget = 5
	startWatcher(t, w)
	requireDataDirUnwatched(t, w, files)
}
