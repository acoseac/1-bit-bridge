//go:build !windows

package fsutil

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// ownedInfo is a FileInfo whose Sys carries only an owner, which is all
// targetOwnerFrom reads.
type ownedInfo struct {
	name     string
	uid, gid uint32
}

func (i ownedInfo) Name() string       { return i.name }
func (i ownedInfo) Size() int64        { return 0 }
func (i ownedInfo) Mode() fs.FileMode  { return 0o600 }
func (i ownedInfo) ModTime() time.Time { return time.Time{} }
func (i ownedInfo) IsDir() bool        { return false }
func (i ownedInfo) Sys() any           { return &syscall.Stat_t{Uid: i.uid, Gid: i.gid} }

// TestTargetOwnerIsTheReplacedEntryThenItsDirectory pins the precedence:
// the entry at dst decides when it exists (asked with lstat, so a symlink's
// own owner), the directory only when there is no entry, and any other
// lookup error is an error rather than a guess.
func TestTargetOwnerIsTheReplacedEntryThenItsDirectory(t *testing.T) {
	dst := filepath.Join("data", "tokens.json")
	entry := ownedInfo{name: "tokens.json", uid: 4242, gid: 4243}
	dir := ownedInfo{name: "data", uid: 5252, gid: 5253}
	failing := errors.New("i/o error")

	for _, tc := range []struct {
		name     string
		lstatErr error
		want     fileOwner
		wantErr  error
		wantDir  bool
	}{
		{name: "an existing entry keeps its own owner", want: fileOwner{4242, 4243}},
		{name: "a new file takes its directory's owner", lstatErr: fs.ErrNotExist, want: fileOwner{5252, 5253}, wantDir: true},
		{name: "a failed lookup is an error, not a guess", lstatErr: failing, wantErr: failing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var askedDir string
			lstat := func(p string) (fs.FileInfo, error) {
				if p != dst {
					t.Fatalf("lstat(%q), want lstat(%q)", p, dst)
				}
				if tc.lstatErr != nil {
					return nil, &fs.PathError{Op: "lstat", Path: p, Err: tc.lstatErr}
				}
				return entry, nil
			}
			stat := func(p string) (fs.FileInfo, error) {
				askedDir = p
				return dir, nil
			}
			got, err := targetOwnerFrom(dst, lstat, stat)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if got != tc.want {
				t.Fatalf("owner = %+v, want %+v", got, tc.want)
			}
			if tc.wantDir && askedDir != filepath.Dir(dst) {
				t.Fatalf("stat(%q), want the directory %q", askedDir, filepath.Dir(dst))
			}
			if !tc.wantDir && askedDir != "" {
				t.Fatalf("stat(%q) asked, but the entry at dst decides", askedDir)
			}
		})
	}
}

// withOwnerSeams installs s for the length of the test.
func withOwnerSeams(t *testing.T, s *ownerSeams) {
	t.Helper()
	prev := activeOwnerSeams.Swap(s)
	t.Cleanup(func() { activeOwnerSeams.Store(prev) })
}

func stageFile(t *testing.T) *os.File {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), ".staged-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func ownerOfStaged(t *testing.T, f *os.File) fileOwner {
	t.Helper()
	o, err := stagedOwner(f)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

// TestKeepOwnerDecision drives keepOwner's decisions through its seams, so
// the root path runs on every host: not root changes nothing, root gives
// the staged file the target's owner, an owner that already matches is
// left alone, and a refused chown or an owner that cannot be found is an
// error, which makes the caller abandon its write.
func TestKeepOwnerDecision(t *testing.T) {
	const dst = "/data/tokens.json"
	refused := errors.New("operation not permitted")

	t.Run("a process that is not root changes nothing", func(t *testing.T) {
		f := stageFile(t)
		called := false
		withOwnerSeams(t, &ownerSeams{
			euid:   func() int { return 501 },
			target: func(string) (fileOwner, error) { t.Fatal("target asked"); return fileOwner{}, nil },
			chown:  func(*os.File, string, fileOwner) error { called = true; return nil },
		})
		if err := KeepOwner(f, dst); err != nil {
			t.Fatal(err)
		}
		if called {
			t.Fatal("chown called for a process that is not root")
		}
	})

	t.Run("root gives the staged file the replaced file's owner", func(t *testing.T) {
		f := stageFile(t)
		var got []fileOwner
		var gotDst string
		withOwnerSeams(t, &ownerSeams{
			euid:   func() int { return 0 },
			target: func(string) (fileOwner, error) { return fileOwner{4242, 4243}, nil },
			chown: func(_ *os.File, d string, o fileOwner) error {
				gotDst = d
				got = append(got, o)
				return nil
			},
		})
		if err := KeepOwner(f, dst); err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[0] != (fileOwner{4242, 4243}) || gotDst != dst {
			t.Fatalf("chown calls = %+v for %q, want one to 4242:4243 for %q", got, gotDst, dst)
		}
	})

	t.Run("an owner that already matches is left alone", func(t *testing.T) {
		f := stageFile(t)
		mine := ownerOfStaged(t, f)
		withOwnerSeams(t, &ownerSeams{
			euid:   func() int { return 0 },
			target: func(string) (fileOwner, error) { return mine, nil },
			chown:  func(*os.File, string, fileOwner) error { t.Fatal("chown called"); return nil },
		})
		if err := KeepOwner(f, dst); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("a refused chown is an error", func(t *testing.T) {
		f := stageFile(t)
		mine := ownerOfStaged(t, f)
		other := fileOwner{uid: mine.uid + 1, gid: mine.gid + 1}
		withOwnerSeams(t, &ownerSeams{
			euid:   func() int { return 0 },
			target: func(string) (fileOwner, error) { return other, nil },
			chown:  func(*os.File, string, fileOwner) error { return refused },
		})
		if err := KeepOwner(f, dst); !errors.Is(err, refused) {
			t.Fatalf("err = %v, want the refusal", err)
		}
	})

	t.Run("an owner that cannot be found is an error", func(t *testing.T) {
		f := stageFile(t)
		lost := errors.New("i/o error")
		withOwnerSeams(t, &ownerSeams{
			euid:   func() int { return 0 },
			target: func(string) (fileOwner, error) { return fileOwner{}, lost },
			chown:  func(*os.File, string, fileOwner) error { t.Fatal("chown called"); return nil },
		})
		if err := KeepOwner(f, dst); !errors.Is(err, lost) {
			t.Fatalf("err = %v, want the lookup's error", err)
		}
	})
}

// stagedBeside is a program at dst and the closed file staged to replace it,
// in one folder.
func stagedBeside(t *testing.T) (staged, dst string) {
	t.Helper()
	dir := t.TempDir()
	staged, dst = filepath.Join(dir, ".bridge-check-1"), filepath.Join(dir, "bridge")
	for _, p := range []string{staged, dst} {
		if err := os.WriteFile(p, []byte(filepath.Base(p)), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return staged, dst
}

// TestKeepOwnerOfOpensNothingForAnOrdinaryUser: a process that is not root
// has no file to give away, so KeepOwnerOf opens nothing for it and looks
// nothing up: an update by the bridge's own user needs what it needed before
// (backlog B1834).
func TestKeepOwnerOfOpensNothingForAnOrdinaryUser(t *testing.T) {
	withOwnerSeams(t, &ownerSeams{
		euid:   func() int { return 501 },
		target: func(string) (fileOwner, error) { t.Error("an owner was looked up"); return fileOwner{}, nil },
		chown:  func(*os.File, string, fileOwner) error { t.Error("an owner was changed"); return nil },
	})
	dir := t.TempDir()
	if err := KeepOwnerOf(filepath.Join(dir, "not-there"), filepath.Join(dir, "bridge")); err != nil {
		t.Errorf("KeepOwnerOf over a staged file that is not there = %v, want nil: it was opened", err)
	}
}

// TestKeepOwnerOfGivesAwayTheStagedFile: run as root, KeepOwnerOf changes the
// owner through a descriptor of the staged file, never of the file it
// replaces, and gives it that file's user and group, whether both differ or
// the group alone. A simulated root records only the name it is given, so the
// descriptor is asked which file it is.
func TestKeepOwnerOfGivesAwayTheStagedFile(t *testing.T) {
	for _, tc := range []struct {
		name string
		uid  int // added to the staged file's own user
	}{
		{"another user and group", 1},
		{"another group alone", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			staged, dst := stagedBeside(t)
			stagedInfo, err := os.Stat(staged)
			if err != nil {
				t.Fatal(err)
			}
			want, err := ownerFromInfo(stagedInfo)
			if err != nil {
				t.Fatal(err)
			}
			want.uid += tc.uid
			want.gid++
			changed := 0
			withOwnerSeams(t, &ownerSeams{
				euid: func() int { return 0 },
				target: func(p string) (fileOwner, error) {
					if p != dst {
						t.Errorf("the owner of %s was looked up, want that of %s", p, dst)
					}
					return want, nil
				},
				chown: func(f *os.File, p string, o fileOwner) error {
					changed++
					if info, err := f.Stat(); err != nil || !os.SameFile(info, stagedInfo) {
						t.Errorf("the owner of another file than the staged one was changed: %v (%v)", info, err)
					}
					if p != dst || o != want {
						t.Errorf("the staged file was given to %+v for %s, want %+v for %s", o, p, want, dst)
					}
					return nil
				},
			})
			if err := KeepOwnerOf(staged, dst); err != nil {
				t.Fatal(err)
			}
			if changed != 1 {
				t.Errorf("the owner was changed %d times, want once", changed)
			}
		})
	}
}

// TestOnlyARefusedChangeIsErrOwnerChangeRefused: KeepOwnerOf's error matches
// ErrOwnerChangeRefused, which the updater's swap may go on past, where the
// change of owner itself was refused and nothing else went wrong: not where
// the owner cannot be found, where the staged name holds no regular file or a
// link to one, or where the staged file does not close, its change refused as
// well or not. Each error keeps its cause.
func TestOnlyARefusedChangeIsErrOwnerChangeRefused(t *testing.T) {
	lost := errors.New("i/o error")
	replace := func(with func(staged string) error) func(*testing.T, string) {
		return func(t *testing.T, staged string) {
			t.Helper()
			if err := errors.Join(os.Rename(staged, staged+".real"), with(staged)); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, tc := range []struct {
		name    string
		lay     func(t *testing.T, staged string) // what the staged name holds; nil: the staged file
		lookup  error
		chown   func(f *os.File) error // nil: no change may be tried
		want    error
		refused bool
	}{
		{name: "a refused change", chown: func(*os.File) error { return syscall.EPERM }, want: syscall.EPERM, refused: true},
		{name: "an owner that cannot be found", lookup: lost, want: lost},
		{name: "a link to the staged file", want: ErrLockFileNotAFile,
			lay: replace(func(staged string) error { return os.Symlink(staged+".real", staged) })},
		{name: "a folder at the staged name", want: ErrLockFileNotAFile,
			lay: replace(func(staged string) error { return os.Mkdir(staged, 0o700) })},
		{name: "nothing at the staged name", want: fs.ErrNotExist,
			lay: replace(func(string) error { return nil })},
		{name: "a close that fails", chown: func(f *os.File) error { return f.Close() }, want: os.ErrClosed},
		{name: "a close that fails after a refused change", want: os.ErrClosed,
			chown: func(f *os.File) error { return errors.Join(syscall.EPERM, f.Close()) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			staged, dst := stagedBeside(t)
			if tc.lay != nil {
				tc.lay(t, staged)
			}
			withOwnerSeams(t, &ownerSeams{
				euid:   func() int { return 0 },
				target: func(string) (fileOwner, error) { return fileOwner{4242, 4243}, tc.lookup },
				chown: func(f *os.File, _ string, _ fileOwner) error {
					if tc.chown == nil {
						t.Error("an owner was changed")
						return nil
					}
					return tc.chown(f)
				},
			})
			err := KeepOwnerOf(staged, dst)
			if !errors.Is(err, tc.want) || errors.Is(err, ErrOwnerChangeRefused) != tc.refused {
				t.Errorf("KeepOwnerOf = %v, want %v, and ErrOwnerChangeRefused: %t", err, tc.want, tc.refused)
			}
		})
	}
}

// TestKeepOwnerAsRoot gives real files to other owners, so it needs root:
// run it in a container (CLAUDE.md, dido) with
// `go test ./internal/fsutil/ -run TestKeepOwnerAsRoot -count=1` as root.
func TestKeepOwnerAsRoot(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root: it hands files to other uids")
	}
	dir := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.Chown(dir, 4242, 4242))
	existing := filepath.Join(dir, "tokens.json")
	must(os.WriteFile(existing, []byte("[]\n"), 0o600))
	must(os.Chown(existing, 4243, 4244))
	link := filepath.Join(dir, "linked.json")
	must(os.Symlink(existing, link))
	must(os.Lchown(link, 4245, 4246))

	for _, tc := range []struct {
		name string
		dst  string
		want fileOwner
	}{
		{name: "an existing file keeps its owner", dst: existing, want: fileOwner{4243, 4244}},
		{name: "a new file takes the directory's owner", dst: filepath.Join(dir, "new.json"), want: fileOwner{4242, 4242}},
		{name: "a symlink's own owner, never its target's", dst: link, want: fileOwner{4245, 4246}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, err := os.CreateTemp(dir, ".staged-*")
			must(err)
			defer f.Close()
			defer os.Remove(f.Name())
			if got := ownerOfStaged(t, f); got != (fileOwner{0, 0}) {
				t.Fatalf("staged as root owned by %+v, want 0:0", got)
			}
			must(KeepOwner(f, tc.dst))
			if got := ownerOfStaged(t, f); got != tc.want {
				t.Fatalf("owner = %+v, want %+v", got, tc.want)
			}
		})
	}
}
