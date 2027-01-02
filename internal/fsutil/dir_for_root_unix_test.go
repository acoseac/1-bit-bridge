//go:build !windows

package fsutil

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestDirForRootIsOneThatRootAloneCanChange: root works by name only in a
// directory of its own that neither its group nor everybody may write to, asked
// of the directory a link leads to, whose path is the answer.
func TestDirForRootIsOneThatRootAloneCanChange(t *testing.T) {
	const somebody = 4242
	for _, tc := range []struct {
		name  string
		owner int
		mode  os.FileMode
		want  bool
	}{
		{"root's own", 0, 0o700, true},
		{"root's own, which everybody may read", 0, 0o755, true},
		{"another user's", somebody, 0o700, false},
		{"root's, which its group may write to", 0, 0o770, false},
		{"root's, which everybody may write to", 0, 0o757, false},
		{"root's, where everybody may make a file and remove none but their own", 0, 0o777 | os.ModeSticky, false},
	} {
		for _, linked := range []bool{false, true} {
			name := tc.name
			if linked {
				name = "a link to " + name
			}
			t.Run(name, func(t *testing.T) {
				home, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				dir := filepath.Join(home, "data")
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(dir, tc.mode); err != nil {
					t.Fatal(err)
				}
				asked := dir
				if linked {
					asked = filepath.Join(home, "link")
					if err := os.Symlink(dir, asked); err != nil {
						t.Fatal(err)
					}
				}
				_, restore := SimulateRootOwnersForTest(func(p string) (int, int) {
					if p != dir {
						t.Errorf("the owner of %s was asked for, want that of %s alone", p, dir)
					}
					return tc.owner, tc.owner
				})
				defer restore()
				if path, ok := DirForRoot(asked); path != dir || ok != tc.want {
					t.Errorf("DirForRoot = %s, %t; want %s, %t", path, ok, dir, tc.want)
				}
			})
		}
	}
}

// TestDirForRootTakesNothingItCannotLookAt: a directory that is not there, and
// a file, are no directory for root to work in.
func TestDirForRootTakesNothingItCannotLookAt(t *testing.T) {
	_, restore := SimulateRootForTest(0, 0)
	defer restore()
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(dir, "gone"), file} {
		if _, ok := DirForRoot(p); ok {
			t.Errorf("DirForRoot took %s", p)
		}
	}
}

// TestDirForRootTakesNothingWhoseOwnerItCannotRead: the number beside the error
// is no owner's, and it is root's.
func TestDirForRootTakesNothingWhoseOwnerItCannotRead(t *testing.T) {
	var unread error
	withOwnerSeams(t, &ownerSeams{
		euid:   func() int { return 0 },
		target: func(string) (fileOwner, error) { return fileOwner{}, unread },
	})
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, ok := DirForRoot(dir); !ok {
		t.Fatal("fixture broken: the directory is root's alone")
	}
	unread = errors.New("no answer")
	if _, ok := DirForRoot(dir); ok {
		t.Error("DirForRoot took a directory whose owner it could not read")
	}
}

// TestDirForRootAsksNothingOfAnybodyElse: a process that is not root gets its
// directory back as it gave it, whoever may write there, and nothing is asked.
func TestDirForRootAsksNothingOfAnybodyElse(t *testing.T) {
	withOwnerSeams(t, &ownerSeams{
		euid: func() int { return 1000 },
		target: func(dst string) (fileOwner, error) {
			t.Errorf("the owner of %s was asked for", dst)
			return fileOwner{}, nil
		},
	})
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{dir, filepath.Join(dir, "gone")} {
		if path, ok := DirForRoot(p); path != p || !ok {
			t.Errorf("DirForRoot = %s, %t; want %s as it was given, and yes", path, ok, p)
		}
	}
}
