package integrity

import (
	"errors"
	"fmt"
	"io/fs"
	"os"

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
//
// Links are resolved on both sides, and a path that is not there is compared
// through its nearest parent that is (fsutil.IsUnderAny). A path that does
// not resolve for any other reason is a reason of its own: the bridge cannot
// tell where that folder is, so it does not delete. A folder joined to
// another by a bind mount resolves to itself, and is not seen.
func (l LibraryLayout) Overlap(trees ...string) (reason string) {
	return l.overlap(trees, os.Stat)
}

// overlap is Overlap with a stat of the caller's own, which nothing asks yet.
func (l LibraryLayout) overlap(trees []string, _ func(string) (fs.FileInfo, error)) (reason string) {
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
			if in(root, tree) || in(tree, root) && !(in(tree, l.DataDir) && in(l.DataDir, root)) {
				return fmt.Sprintf("library root %q and the variants directory overlap: move that library folder out of the variants directory, or choose another variants directory (upscale.variantsDir)", root)
			}
		}
	}
	return ""
}
