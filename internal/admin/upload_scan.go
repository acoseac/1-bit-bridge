package admin

import (
	"errors"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// maxSubtreeScans caps how many discrete ScanSubtree calls one commit triggers
// before a single full Scan is cheaper.
//
// It is a guess, held at 8 for v1 rather than justified by a number nobody has
// measured. What makes it tunable later is the restamp duration the scanner now
// logs on every subtree scan: ScanSubtree's tail runs restampDuplicates, and
// that pass is WHOLE-LIBRARY, not subtree-scoped — so N subtree scans cost N
// whole-library restamps, which is the actual reason a cap exists at all.
const maxSubtreeScans = 8

// planScanDirs turns the library-relative directories a commit touched into the
// set of subtree scans to run, or reports that a full scan is cheaper.
//
// It deliberately does NOT scan the common ancestor. Files committed to
// "A/Album" and "Z/Album" have the library root as their LCA, so an
// ancestor-based trigger silently degrades to a full scan on exactly the
// sessions where a targeted one matters most.
//
// The collapse has a FLOOR at depth 1. Without it, an upload spanning nine
// top-level artist folders collapses all nine to the root in one iteration and
// escalates to a full scan — when nine discrete subtree scans were the whole
// point, and the collapse threw away the information needed to do them. The
// floor also makes the fallback meaningful: it fires on genuine breadth (more
// distinct top-level folders than the cap), not on an artefact of the loop.
func planScanDirs(dirs []string, cap int) (scan []string, fullScan bool) {
	if cap < 1 {
		cap = 1
	}
	seen := make(map[string]struct{}, len(dirs))
	for _, d := range dirs {
		// The name as the disk has it, never trimmed: a folder may end in a
		// no-break space, and without it the name can be its neighbour's.
		d = strings.TrimPrefix(path.Clean(d), "/")
		if d == "" || d == "." {
			// A file committed at the root level: its subtree IS the root,
			// so there is nothing to narrow.
			return nil, true
		}
		seen[d] = struct{}{}
	}
	if len(seen) == 0 {
		return nil, false
	}

	cur := pruneDescendants(scanDirKeys(seen))
	for len(cur) > cap {
		next := make(map[string]struct{}, len(cur))
		movedAny := false
		for _, d := range cur {
			parent := path.Dir(d)
			if parent == "." || parent == "/" {
				// Already a direct child of the root: the floor.
				next[d] = struct{}{}
				continue
			}
			movedAny = true
			next[parent] = struct{}{}
		}
		if !movedAny {
			// Everything has bottomed out at depth 1; collapsing further
			// would mean the root.
			break
		}
		// Re-prune, not merely re-dedupe: collapsing can CREATE an ancestor
		// relationship that did not exist before. "A/B/C" and "A/X" become
		// "A/B" and "A", and "A/B" is now a descendant of "A".
		cur = pruneDescendants(scanDirKeys(next))
	}
	if len(cur) > cap {
		return nil, true
	}
	return cur, false
}

// spellScanDirs maps the directories a commit is about to scan, relative to
// root, onto the spelling their parents list them under (fsutil.Speller),
// and plans them again: two spellings of one folder, or of a folder and its
// parent, are one scan once spelled.
//
// The commit renamed each file into the folder the client's spelling OPENS,
// and on a volume that opens a name under more than one spelling (APFS: case
// and Unicode composition; NTFS and SMB: case) that is the folder already on
// disk. The scanner makes each row's path from the spelling of the directory
// it is handed, so the scan of the client's spelling indexed every file of
// that folder a second time (backlog B219). Called with the planned dirs, so
// a commit spelling at most maxSubtreeScans folders lists at most that many
// paths.
//
// A directory that cannot be spelled (it names a link to a directory, which a
// walk from the root does not descend, or it is gone, or its parent cannot be
// listed) is left to a full scan, which finds whatever is on disk as the walk
// spells it.
func spellScanDirs(root string, dirs []string) (spelled []string, fullScan bool) {
	sp := fsutil.NewSpeller(root)
	out := make([]string, 0, len(dirs))
	for _, d := range dirs {
		s, err := sp.Spell(d)
		if err != nil {
			logger.Warn("post-upload scan: a folder's spelling on disk cannot be read; scanning the whole library",
				"dir", d, "err", err)
			return nil, true
		}
		out = append(out, s)
	}
	return planScanDirs(out, maxSubtreeScans)
}

func scanDirKeys(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// pruneDescendants drops any path covered by another in the set. Sorting first
// puts an ancestor before every descendant it covers ("A/B" < "A/B/C"), and the
// explicit separator in the prefix test keeps "A/B" from swallowing "A/B-x".
func pruneDescendants(in []string) []string {
	sort.Strings(in)
	out := in[:0]
	for _, d := range in {
		covered := false
		for _, kept := range out {
			if d == kept || strings.HasPrefix(d, kept+"/") {
				covered = true
				break
			}
		}
		if !covered {
			out = append(out, d)
		}
	}
	return out
}

// spawnBackgroundSubtreeScanResolved scans the given MANIFEST-FORM directories,
// routing each one to its own library root through the resolver.
//
// The sibling below takes a single root and joins onto it, which is right for
// the upload path (one commit lands in one root) and wrong for anything whose
// batch can span roots. In multi-root mode a stored path leads with the root's
// basename, so joining it onto a caller-supplied root addresses a directory
// under the wrong library — the same wrong-root join `internal/trash` had, one
// layer up, and reached by the same delete.
//
// A directory that no longer resolves is skipped with a log line rather than
// scanned somewhere else: the scan is a best-effort tidy, and there is no
// second-best root.
//
// Each scan marks the player's catalog stale before the next one begins,
// whatever it answered: a row it removed is not in its count, and a scan that
// failed or was cancelled may have changed some first (backlog B1838).
func (s *Server) spawnBackgroundSubtreeScanResolved(label string, relDirs []string) {
	if s.deps.Scanner == nil || s.deps.Resolver == nil || len(relDirs) == 0 {
		return
	}
	ctx := s.scanCtx()
	s.bgScans.Add(1)
	go func() {
		defer s.bgScans.Done()
		for _, rel := range relDirs {
			if ctx.Err() != nil {
				return
			}
			abs, err := s.deps.Resolver.Resolve(rel)
			if err != nil {
				logger.Warn("background subtree scan: unresolvable directory",
					"label", label, "dir", rel, "err", err)
				continue
			}
			if _, err := s.deps.Scanner.ScanSubtree(ctx, abs); err != nil && !errors.Is(err, ctx.Err()) {
				logger.Error("background subtree scan failed", "label", label, "dir", abs, "err", err)
			}
			s.InvalidateLibraryCatalog()
		}
	}()
}

// spawnBackgroundSubtreeScan scans the given library-relative directories under
// root.
//
// It mirrors spawnBackgroundScan's WaitGroup contract exactly: admin shutdown
// waits on s.bgScans (capped at a 5s grace), so a process exit during a
// mid-write scan cannot corrupt SQLite. Never replace this with a raw
// `go func()` — that is the regression apiScan already had once. Each scan
// marks the player's catalog stale as the sibling's above do.
func (s *Server) spawnBackgroundSubtreeScan(label, root string, relDirs []string) {
	if s.deps.Scanner == nil || len(relDirs) == 0 {
		return
	}
	ctx := s.scanCtx()
	s.bgScans.Add(1)
	go func() {
		defer s.bgScans.Done()
		for _, rel := range relDirs {
			if ctx.Err() != nil {
				return
			}
			abs := filepath.Join(root, filepath.FromSlash(rel))
			if _, err := s.deps.Scanner.ScanSubtree(ctx, abs); err != nil && !errors.Is(err, ctx.Err()) {
				logger.Error("background subtree scan failed", "label", label, "dir", abs, "err", err)
			}
			s.InvalidateLibraryCatalog()
		}
	}()
}
