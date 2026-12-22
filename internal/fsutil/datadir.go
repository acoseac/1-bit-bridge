package fsutil

import (
	"cmp"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// ErrInDataDir is Check's answer for a path in the bridge's own data directory.
var ErrInDataDir = errors.New("the bridge's own data directory is never library content")

// DataDir is the bridge's own data directory, never served as library content.
// What names library content asks it by name (Names); what is about to read or
// write a file asks it by identity too (Check), which one built from Dir alone
// does not know. The zero DataDir holds nothing.
type DataDir struct {
	Dir      string                            // as configured
	Stat     func(string) (os.FileInfo, error) // Check's: os.Stat, or a test's
	resolved string                            // Dir, its links resolved
	info     os.FileInfo                       // its identity
	folds    bool                              // on macOS: the folder that holds it folds the case of names
}

// IdentifyDataDir is the data directory dir, its identity and folds read now, once.
func IdentifyDataDir(dir string) (DataDir, error) { return identify(dir, runtime.GOOS, FoldingIn) }

// identify is IdentifyDataDir on the system goos, foldingIn its probe of a folder.
func identify(dir, goos string, foldingIn func(string) CaseFolding) (DataDir, error) {
	info, err := DirIdentity(dir)
	resolved, unresolved := ResolveLinks(dir)
	folds := goos == "darwin" && foldingIn(filepath.Dir(filepath.Clean(dir))) != CaseSensitive
	return DataDir{Dir: dir, Stat: os.Stat, resolved: resolved, info: info, folds: folds}, cmp.Or(err, unresolved)
}

// Names reports whether path, reached through the library root root (""
// for none), is the data directory or below it by name, case folded on Windows
// and macOS (see folds). It never asks the disk. A root strictly inside the data directory
// is served by its own name. The scan excludes by this alone: a library and a
// data directory configured through two spellings are indexed, and the
// resolver's ResolveChecked refuses to serve what is there.
func (d DataDir) Names(root, path string) bool {
	return d.Dir != "" && d.below(path, d.Dir) != "" && slices.Contains([]string{"", "."}, d.below(root, d.Dir))
}

// below is path's tail below dir, "." for dir itself, "" where it lies elsewhere.
func (d DataDir) below(path, dir string) string {
	// One built from Dir alone folds on macOS. On Windows Rel folds the case itself.
	if d.folds || d.info == nil && runtime.GOOS == "darwin" {
		path, dir = strings.ToLower(path), strings.ToLower(dir)
	}
	tail, err := filepath.Rel(dir, path)
	if err != nil || tail == ".." || strings.HasPrefix(tail, ".."+string(filepath.Separator)) {
		return ""
	}
	return tail
}

// Check answers ErrInDataDir for a path that leads into the data directory
// whatever it is spelled through (a link, a junction, a short name): from where
// it resolves it walks up, comparing identities, to the data directory or to
// one of roots. A lookup that fails is returned as it is.
func (d DataDir) Check(path string, roots []string) error {
	if d.info == nil {
		return nil
	}
	path, unresolved := ResolveLinks(path)
	isRoot := func(root string) bool {
		if tail := d.below(root, d.Dir); tail != "" { // where the data directory resolves
			root = filepath.Join(d.resolved, tail)
		}
		return d.below(path, root) == "."
	}
	for ; unresolved == nil; path = filepath.Dir(path) {
		info, err := d.Stat(path)
		switch {
		case err != nil:
			return err
		case !os.SameFile(info, info): // Windows reads the identity here
			return &os.PathError{Op: "identify", Path: path, Err: os.ErrInvalid}
		case os.SameFile(info, d.info):
			return ErrInDataDir
		case path == filepath.Dir(path), slices.ContainsFunc(roots, isRoot):
			return nil
		}
	}
	return unresolved
}
