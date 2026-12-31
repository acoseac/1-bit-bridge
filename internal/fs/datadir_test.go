package fs

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// The bridge's own data directory is never served as library content: a path
// in it answers ErrNotFound, as a missing one does, by its name from Resolve,
// SplitRoot and ResolveChecked alike, and by any other name from
// ResolveChecked, which every route that reads a file asks.

// withDataDir is a Resolver that knows the data directory dir by its name and
// by its identity, as serve's does.
func withDataDir(t *testing.T, roots []string, dir string) *Resolver {
	t.Helper()
	d, err := fsutil.IdentifyDataDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	return New(roots).WithDataDir(d)
}

// linkDirOrSkip makes link lead to the folder target: a directory junction
// on Windows, a symbolic link elsewhere.
func linkDirOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		cmd, err := exec.LookPath("cmd")
		if err != nil {
			t.Skipf("no cmd to make a directory junction with: %v", err)
		}
		if out, err := exec.Command(cmd, "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
			t.Fatalf("mklink /J %s %s: %v: %s", link, target, err, out)
		}
		return
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("this host cannot make a symbolic link: %v", err)
	}
}

// linkFileOrSkip makes link a symbolic link to the file target, skipping
// where the host cannot make one.
func linkFileOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("this host cannot make a symbolic link: %v", err)
	}
}

// stateLayout is a temp dir holding a library root, music, with a.flac in
// it, and a data directory, state, with library.bin in it, inside music or
// beside it.
type stateLayout struct {
	tmp, music, state, file string
}

func newStateLayout(t *testing.T, stateInsideMusic bool) stateLayout {
	t.Helper()
	tmp := t.TempDir()
	l := stateLayout{tmp: tmp, music: filepath.Join(tmp, "music")}
	l.state = filepath.Join(tmp, "state")
	if stateInsideMusic {
		l.state = filepath.Join(l.music, "state")
	}
	l.file = filepath.Join(l.state, "library.bin")
	for _, d := range []string{l.music, l.state} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{l.file, filepath.Join(l.music, "a.flac")} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return l
}

// requireMissing asks Resolve, SplitRoot and ResolveChecked for each path
// and requires ErrNotFound from all three.
func requireMissing(t *testing.T, r *Resolver, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if _, err := r.Resolve(p); !errors.Is(err, ErrNotFound) {
			t.Errorf("Resolve(%q): err = %v, want ErrNotFound", p, err)
		}
		if _, _, err := r.SplitRoot(p); !errors.Is(err, ErrNotFound) {
			t.Errorf("SplitRoot(%q): err = %v, want ErrNotFound", p, err)
		}
		if _, _, err := r.ResolveChecked(p); !errors.Is(err, ErrNotFound) {
			t.Errorf("ResolveChecked(%q): err = %v, want ErrNotFound", p, err)
		}
	}
}

// requireRefused requires ResolveChecked to answer ErrNotFound for each path.
func requireRefused(t *testing.T, r *Resolver, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if abs, _, err := r.ResolveChecked(p); !errors.Is(err, ErrNotFound) {
			t.Errorf("ResolveChecked(%q) = %q, %v, want ErrNotFound", p, abs, err)
		}
	}
}

// requireServed requires Resolve and SplitRoot to answer each path.
func requireServed(t *testing.T, r *Resolver, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if _, err := r.Resolve(p); err != nil {
			t.Errorf("Resolve(%q): %v", p, err)
		}
		if _, _, err := r.SplitRoot(p); err != nil {
			t.Errorf("SplitRoot(%q): %v", p, err)
		}
	}
}

// TestADataDirectoryInARootAnswersAsMissing: the data directory inside a
// root, a file in it and a path in it not made yet answer as missing; the
// rest of the root is served.
func TestADataDirectoryInARootAnswersAsMissing(t *testing.T) {
	l := newStateLayout(t, true)
	r := New([]string{l.music}).WithDataDir(fsutil.DataDir{Dir: l.state})
	requireMissing(t, r, "state", "state/library.bin", "state/new/x.bin")
	requireServed(t, r, "", "a.flac", "new.flac")
	if _, _, err := r.ResolveChecked("a.flac"); err != nil {
		t.Errorf("ResolveChecked(a.flac): %v", err)
	}
}

// TestADataDirectoryThatIsNotThereIsStillNamed: the name alone decides, so a
// data directory the disk does not answer for, here one that is gone, is
// refused as one that is there.
func TestADataDirectoryThatIsNotThereIsStillNamed(t *testing.T) {
	l := newStateLayout(t, true)
	if err := os.RemoveAll(l.state); err != nil {
		t.Fatal(err)
	}
	r := New([]string{l.music}).WithDataDir(fsutil.DataDir{Dir: l.state})
	requireMissing(t, r, "state", "state/library.bin")
	requireServed(t, r, "", "a.flac", "states", "state.flac")
}

// TestAResolverGivenNoDataDirectoryFencesNothing: a Resolver with no data
// directory, an empty one and a relative one serve what lies in a data
// directory as they did.
func TestAResolverGivenNoDataDirectoryFencesNothing(t *testing.T) {
	l := newStateLayout(t, true)
	t.Chdir(l.music)
	for name, r := range map[string]*Resolver{
		"none":     New([]string{l.music}),
		"empty":    New([]string{l.music}).WithDataDir(fsutil.DataDir{}),
		"relative": New([]string{l.music}).WithDataDir(fsutil.DataDir{Dir: "state"}),
	} {
		if _, _, err := r.ResolveChecked("state/library.bin"); err != nil {
			t.Errorf("%s: ResolveChecked(state/library.bin): %v", name, err)
		}
	}
}

// TestALinkInARootIntoTheDataDirectoryAnswersAsMissing: a link in a root to
// the data directory, or to a file in it, answers as missing, and so does
// every path through it.
func TestALinkInARootIntoTheDataDirectoryAnswersAsMissing(t *testing.T) {
	l := newStateLayout(t, false)
	linkDirOrSkip(t, l.state, filepath.Join(l.music, "to-state"))
	r := withDataDir(t, []string{l.music}, l.state)
	requireRefused(t, r, "to-state", "to-state/library.bin", "to-state/new.bin")
	requireServed(t, r, "a.flac")

	linkFileOrSkip(t, l.file, filepath.Join(l.music, "to-file.flac"))
	requireRefused(t, r, "to-file.flac")
}

// TestADataDirectoryConfiguredThroughALinkIsTheFolderItLeadsTo: the data
// directory named through a link is refused under the spelling a root holds
// it by.
func TestADataDirectoryConfiguredThroughALinkIsTheFolderItLeadsTo(t *testing.T) {
	l := newStateLayout(t, true)
	link := filepath.Join(l.tmp, "state-link")
	linkDirOrSkip(t, l.state, link)
	r := withDataDir(t, []string{l.music}, link)
	requireRefused(t, r, "state", "state/library.bin")
	requireServed(t, r, "a.flac")
}

// TestADataDirectorySpelledInAnotherCaseIsTheSameFolder: where the volume
// folds case, a request in another case, and a data directory configured in
// another case, are the data directory.
func TestADataDirectorySpelledInAnotherCaseIsTheSameFolder(t *testing.T) {
	l := newStateLayout(t, true)
	other := filepath.Join(l.music, "STATE")
	a, errA := os.Stat(l.state)
	b, errB := os.Stat(other)
	if errA != nil || errB != nil || !os.SameFile(a, b) {
		t.Skip("this volume does not fold case")
	}
	requireRefused(t, withDataDir(t, []string{l.music}, l.state), "STATE", "STATE/library.bin", "State/LIBRARY.BIN")
	requireRefused(t, withDataDir(t, []string{l.music}, other), "state/library.bin")
}

// TestARootInsideTheDataDirectoryIsServedAndItsLinksIntoTheRestAreNot: a
// root strictly inside the data directory serves what lies under it, and a
// link in it to the rest of the data directory answers as missing.
func TestARootInsideTheDataDirectoryIsServedAndItsLinksIntoTheRestAreNot(t *testing.T) {
	l := newStateLayout(t, false)
	inner := filepath.Join(l.state, "inner")
	if err := os.MkdirAll(filepath.Join(inner, "album"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inner, "album", "a.flac"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := withDataDir(t, []string{inner}, l.state)
	requireServed(t, r, "", "album", "album/a.flac", "album/new.flac")
	if _, _, err := r.ResolveChecked("album/a.flac"); err != nil {
		t.Errorf("ResolveChecked(album/a.flac): %v", err)
	}
	linkDirOrSkip(t, l.state, filepath.Join(inner, "up"))
	requireRefused(t, r, "up", "up/library.bin")
	linkFileOrSkip(t, l.file, filepath.Join(inner, "up.flac"))
	requireRefused(t, r, "up.flac")
}

// TestARootThatIsTheDataDirectoryServesNothing: a root that is the data
// directory stays a root and serves nothing, alone or beside another root,
// which is served as before.
func TestARootThatIsTheDataDirectoryServesNothing(t *testing.T) {
	l := newStateLayout(t, false)
	single := New([]string{l.state}).WithDataDir(fsutil.DataDir{Dir: l.state})
	requireMissing(t, single, "", "library.bin", "new.bin")

	multi := New([]string{l.state, l.music}).WithDataDir(fsutil.DataDir{Dir: l.state})
	requireMissing(t, multi, "state", "state/library.bin")
	requireServed(t, multi, "music", "music/a.flac")
	if got := multi.Roots(); len(got) != 2 || got[0] != l.state {
		t.Errorf("Roots() = %v, want the data directory kept as a root", got)
	}
}

// TestTheFenceFollowsTheRootsSetRootsSets: whether a folder inside the data
// directory is served follows the roots configured now, and a root there is
// served by its own name alone, never through the root around it.
func TestTheFenceFollowsTheRootsSetRootsSets(t *testing.T) {
	tmp := t.TempDir()
	lib := filepath.Join(tmp, "lib")
	state := filepath.Join(lib, "state")
	inner := filepath.Join(state, "inner")
	if err := os.MkdirAll(inner, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inner, "a.flac"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := withDataDir(t, []string{lib}, state)
	requireMissing(t, r, "state/inner/a.flac")

	r.SetRoots([]string{lib, inner})
	requireServed(t, r, "inner/a.flac")
	if _, _, err := r.ResolveChecked("inner/a.flac"); err != nil {
		t.Errorf("ResolveChecked(inner/a.flac): %v", err)
	}
	requireMissing(t, r, "lib/state", "lib/state/inner", "lib/state/inner/a.flac")

	r.SetRoots([]string{lib})
	requireMissing(t, r, "state/inner/a.flac")
}

// TestASnapshotKeepsItsRootsAndItsDataDirectory, whatever roots the Resolver that
// it is of gets afterwards.
func TestASnapshotKeepsItsRootsAndItsDataDirectory(t *testing.T) {
	l := newStateLayout(t, true)
	r := withDataDir(t, []string{l.music}, l.state)
	kept := r.Snapshot()
	r.SetRoots([]string{t.TempDir()})
	if got := kept.Roots(); len(got) != 1 || got[0] != l.music {
		t.Errorf("the snapshot's roots are %v, want %s alone", got, l.music)
	}
	requireServed(t, kept, "a.flac")
	requireMissing(t, kept, "state/library.bin")
	if err := kept.CheckDataDir(l.state); !errors.Is(err, fsutil.ErrInDataDir) {
		t.Errorf("the snapshot's look at the data directory answers %v, want that it is one", err)
	}
}
