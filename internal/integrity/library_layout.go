package integrity

import (
	"cmp"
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
// original recording there has no rendition row, so a sweep reads one named
// like a rendition as an orphan (backlog B1658). The config's check
// (validateVariantsDir) refuses a variants directory set inside a root,
// accepts the reverse, and does not look at the default one, which can be a
// link into a root.
//
// One layout is no overlap: a data directory inside a root, with the variants
// directory in it, where the scan of that root passes over the data directory
// (backlog B1464, scanPassesOver). That holds for a root around the data
// directory alone, never for a root in the variants directory or for a root
// that itself lies in the data directory. It goes by the name the disk lists
// that folder by, as the scan does.
//
// Links are resolved on both sides, and a path that is not there is compared
// through its nearest parent that is (fsutil.IsUnderAny). Where the text
// joins nothing, the folders' identities can (liesIn): a disk may take two
// spellings of a name for one folder. A path that does not resolve for any
// other reason than being absent, the data directory's too, is a reason of
// its own, and so is a folder whose identity cannot be read: the bridge
// cannot tell where that folder is, so it does not delete. A bind mount of a
// folder below the other one is not seen, since no folder above it is that
// one.
func (l LibraryLayout) Overlap(trees ...string) (reason string) {
	return l.overlap(trees, os.Stat)
}

// overlap is Overlap reading each identity through stat, os.Stat but in a test
// that gives a folder a second spelling, or an identity that cannot be read,
// as no filesystem it makes does.
func (l LibraryLayout) overlap(trees []string, stat func(string) (fs.FileInfo, error)) (reason string) {
	in := func(p, dir string) bool { return fsutil.IsUnderAny(p, []string{dir}) != "" }
	missing := func(p string) bool { _, err := stat(p); return errors.Is(err, fs.ErrNotExist) }
	for _, root := range l.Roots {
		for _, tree := range trees {
			if root == "" || tree == "" {
				continue
			}
			for _, p := range []string{root, tree, l.DataDir} {
				if _, err := fsutil.ResolveLinks(p); p != "" && err != nil && !errors.Is(err, fs.ErrNotExist) {
					return fmt.Sprintf("cannot tell whether library root %q and the variants directory overlap, because %q does not resolve (%v): make it reachable, or take it out of the settings", root, p, err)
				}
			}
			excepted, err, advice := false, error(nil), "make it reachable, or take it out of the settings"
			if in(tree, l.DataDir) && in(l.DataDir, root) {
				if excepted, err = l.scanPassesOver(root, stat); err != nil {
					advice = "let the bridge list every folder from that library root down to the data directory"
				} else if excepted && !(missing(l.DataDir) && missing(tree)) {
					// in folds case where the disk seems to, and a link can make it
					// seem so: only what lies in that very folder is excepted, and
					// nothing that is there lies in one that is missing.
					excepted, err = liesIn(tree, l.DataDir, stat)
				}
			}
			overlaps := in(root, tree) || !excepted && in(tree, root)
			for _, way := range [][2]string{{root, tree}, {tree, root}} {
				if !overlaps && !excepted && err == nil {
					overlaps, err = liesIn(way[0], way[1], stat)
				}
			}
			if err != nil {
				return fmt.Sprintf("cannot tell whether library root %q and the variants directory overlap, because %v: %s", root, err, advice)
			}
			if overlaps {
				return fmt.Sprintf("library root %q and the variants directory overlap: move that library folder out of the variants directory, or choose another variants directory (upscale.variantsDir)", root)
			}
		}
	}
	return ""
}

// scanPassesOver reports whether the scan of root passes over the folder the
// data directory really is. The scan knows that folder by its configured name
// alone (fsutil.DataDir.Names), and its walk spells the root as configured and
// follows no link below it. So this asks for the folder by the name the walk
// meets it by: its path below the root, both resolved, each part spelled as
// the disk lists it (fsutil.Speller), joined to the root as configured. A
// folder that is not there keeps its configured spelling, since it holds
// nothing to index or to unlink. One the disk does not list for any other
// reason, or one that is there when asked again (a folder above it went
// missing for a moment), has no answer: err names it and says why.
//
// Links alone would except five layouts that this refuses:
//   - the root is a link, and the data directory is named by where it leads;
//   - the data directory is named through a link, and the root is not;
//   - the data directory is itself a link to another folder of the root;
//   - the disk lists a part of its path in another spelling that the scan does
//     not read as the same one: an accent composed in one and decomposed in the
//     other on macOS (backlog B1669), another case on a Linux disk that folds it;
//   - the data directory's path spells the root's own part in another case, on
//     macOS and Linux (Windows compares both without regard to case).
//
// The scan indexes the data directory in each of them, but in the last one on
// macOS: it folds case there and passes over that folder, so that refusal is
// more than it takes.
func (l LibraryLayout) scanPassesOver(root string, stat func(string) (fs.FileInfo, error)) (bool, error) {
	resolved := fsutil.EvalSymlinksOrClean(root)
	rel, err := filepath.Rel(resolved, fsutil.EvalSymlinksOrClean(l.DataDir))
	if err != nil || !filepath.IsLocal(rel) {
		return false, nil
	}
	if listed, err := fsutil.NewSpeller(resolved).Spell(filepath.ToSlash(rel)); err == nil {
		rel = filepath.FromSlash(listed)
	} else if _, gone := stat(l.DataDir); !errors.Is(err, fs.ErrNotExist) || !errors.Is(gone, fs.ErrNotExist) {
		return false, fmt.Errorf("the name the disk lists %q by cannot be read (%w)", l.DataDir, err)
	}
	dataDir, _ := fsutil.IdentifyDataDir(l.DataDir) // it has its name whether or not it is there
	return dataDir.Names(root, filepath.Join(root, rel)), nil
}

// liesIn reports whether p, its links resolved, or a folder above it up to its
// volume's root is the folder dir by identity (os.SameFile), however the two
// are spelled. A folder that is not there has no identity and is passed over.
// One whose identity cannot be read may be dir, so the answer is neither: err
// names that folder and says why. The search ends at a folder that is dir,
// whatever lies above it.
func liesIn(p, dir string, stat func(string) (fs.FileInfo, error)) (inside bool, err error) {
	identity := func(p string) (info fs.FileInfo, err error) { // nil and no error where no folder is there
		if info, err = stat(p); errors.Is(err, fs.ErrNotExist) || err == nil && os.SameFile(info, info) { // Windows reads it here
			return info, nil
		}
		return nil, fmt.Errorf("%q does not resolve (%w)", p, cmp.Or(err, errors.New("its identity cannot be read")))
	}
	want, err := identity(dir)
	if want == nil {
		return false, err
	}
	for p = fsutil.EvalSymlinksOrClean(p); ; p = filepath.Dir(p) {
		info, err := identity(p)
		if err != nil || os.SameFile(info, want) {
			return err == nil, err
		}
		if p == filepath.Dir(p) {
			return false, nil
		}
	}
}
