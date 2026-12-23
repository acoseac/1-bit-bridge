package integrity

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// LibraryLayout is where the library lies: its configured roots, and the
// bridge's data directory, which a root may hold.
type LibraryLayout struct {
	Roots   []string
	DataDir string
}

// Overlap says why no forward sweep may unlink in trees, the variants
// directory as configured and as a walk resolved it, or "" where one may: a
// library root lies in or at one of them, or one of them in a root. An
// original recording there has no rendition row, so a sweep reads it as an
// orphan (backlog B1658). The config's check (validateVariantsDir) refuses a
// variants directory set inside a root, accepts the reverse, and does not
// look at the default one, which can be a link into a root.
//
// One layout is no overlap: a data directory inside a root, which the scan
// passes over (backlog B1464), with the variants directory in it. That holds
// for a root around the data directory alone, never for a root in the
// variants directory or for a root that itself lies in the data directory.
// It goes by the paths' text and never by identity: the scan passes over a
// data directory by its name, and indexes one it reaches through another
// spelling (fsutil.DataDir.Names). It indexes the one below a root that is a
// link too, and that root is excepted all the same, its link resolved first.
//
// Links are resolved on both sides, and a path that is not there is compared
// through its nearest parent that is (fsutil.IsUnderAny). Where the text
// joins nothing, the folders' identities can (liesIn): a disk may take two
// spellings of a name for one folder. A path that does not resolve for any
// other reason than being absent is a reason of its own: the bridge cannot
// tell where that folder is, so it does not delete. A bind mount of a folder
// below the other one is not seen, since no folder above it is that one.
func (l LibraryLayout) Overlap(trees ...string) (reason string) {
	return l.overlap(trees, os.Stat)
}

// overlap is Overlap reading each identity through stat, os.Stat but in a test
// that gives a folder a second spelling no filesystem it makes gives.
func (l LibraryLayout) overlap(trees []string, stat func(string) (fs.FileInfo, error)) (reason string) {
	in := func(p, dir string) bool { return fsutil.IsUnderAny(p, []string{dir}) != "" }
	for _, root := range l.Roots {
		for _, tree := range trees {
			if root == "" || tree == "" {
				continue
			}
			for _, p := range []string{root, tree} {
				if _, err := fsutil.ResolveLinks(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
					return fmt.Sprintf("cannot tell whether library root %q and the variants directory overlap, because %q does not resolve (%v): make it reachable, or take it out of the settings", root, p, err)
				}
			}
			excepted := in(tree, l.DataDir) && in(l.DataDir, root)
			if in(root, tree) || !excepted && (in(tree, root) || liesIn(root, tree, stat) || liesIn(tree, root, stat)) {
				return fmt.Sprintf("library root %q and the variants directory overlap: move that library folder out of the variants directory, or choose another variants directory (upscale.variantsDir)", root)
			}
		}
	}
	return ""
}

// liesIn reports whether p, its links resolved, or a folder above it up to its
// volume's root is the folder dir by identity (os.SameFile), however the two
// are spelled. A folder that is not there has no identity and is passed over,
// and so is one stat cannot look at.
func liesIn(p, dir string, stat func(string) (fs.FileInfo, error)) bool {
	want, err := stat(dir)
	if err != nil {
		return false
	}
	for p = fsutil.EvalSymlinksOrClean(p); ; p = filepath.Dir(p) {
		if info, err := stat(p); err == nil && os.SameFile(info, want) {
			return true
		}
		if p == filepath.Dir(p) {
			return false
		}
	}
}
