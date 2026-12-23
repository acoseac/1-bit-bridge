// Package trash implements the console's delete surface.
//
// It moves a file to <root>/.bridge-trash/<unixNano>/<relPath> rather than
// unlinking it. Three things follow from that, and all three are the reason
// for the shape:
//
//   - It is a same-filesystem rename, so it is instant even when the library
//     is a network mount.
//   - The dot-directory is invisible to the scanner (ShouldSkipDir returns
//     true for DirName), so trashed content leaves the manifest and never
//     comes back on the next walk.
//   - It is recoverable for a TTL window.
//
// THE BRIDGE HAS NEVER REMOVED A FILE FROM A LIBRARY ROOT. Every os.Remove in
// the tree is a temp file, a sidecar, a backup, the updater's own binary, the
// config dir on uninstall, tsnet state, or a pidfile — and `bridge uninstall`
// promises the operator in as many words that the library path is read-only by
// design. This package is the first exception, which is why it is gated
// separately from uploads and why deletion goes through a recoverable step.
//
// The reason to be careful is specific rather than abstract: this codebase has
// already shipped a prefix-scoping bug that deleted the wrong things —
// DeleteTracksByPrefix under case-folding LIKE removed /srv/music's rows when
// the operator removed /srv/Music, and the pre-confirm COUNT understated the
// damage because it was case-exact while the delete folded. That was survivable
// only because it destroyed rows and sidecars, both of which regenerate. The
// same bug against library files does not.
package trash

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/logging"
)

var logger = logging.Component("trash")

// writeOrigin and moveBack are the two calls after a file has moved into
// the trash. Tests replace them for the window in which the root record
// fails. Production leaves them as the functions named.
var (
	writeOrigin = writeOriginRecord
	moveBack    = atomicwrite.RenameWithRetry
)

// SetTrashWriteSeamsForTest replaces the root-record writer and the move
// back, and returns the function that restores both. A nil argument leaves
// that seam as it is. The seams are process-global, so a test that calls
// this must not run in parallel.
func SetTrashWriteSeamsForTest(
	origin func(trashDir, audio, root, rel string) error,
	back func(from, to string) error,
) (restore func()) {
	prevOrigin, prevBack := writeOrigin, moveBack
	if origin != nil {
		writeOrigin = origin
	}
	if back != nil {
		moveBack = back
	}
	return func() {
		writeOrigin, moveBack = prevOrigin, prevBack
	}
}

// DirName is the per-root trash directory. The leading dot is load-bearing.
const DirName = ".bridge-trash"

// DefaultTTL is how long a trashed file stays recoverable.
const DefaultTTL = 7 * 24 * time.Hour

var (
	ErrDisabled    = errors.New("trash: deleting is turned off")
	ErrNotFound    = errors.New("trash: no such entry")
	ErrInvalidPath = errors.New("trash: invalid path")
	// errPaddedPath is the whitespace half of ErrInvalidPath. Trash returns
	// it for the whole request; every other validRel error stays per file.
	errPaddedPath = errors.New("leading or trailing whitespace")
	// ErrRootUnavailable is returned when a path names a library root this
	// bridge no longer has — a root removed from the config, or renamed on
	// disk, between the delete and the restore. It is a REFUSAL, never a
	// fallback: picking some other root is precisely the bug this package
	// shipped (see RootSplitter).
	ErrRootUnavailable = errors.New("trash: the library root this path belongs to is not configured")
)

// RootSplitter maps a manifest-form library path onto the root that owns it
// and the remainder below that root. Implemented by *fs.Resolver.
//
// This exists because the package used to hand-roll the mapping, and got it
// wrong in the direction that deletes: in multi-root mode the scanner prefixes
// every stored path with the root's basename (`relPath`), and joining that
// whole string onto roots[0] addresses a path under the WRONG root. Ordinarily
// it does not exist and every delete fails; where the names overlap it moves a
// real, unrelated file to the trash, and the caller then retires the manifest
// row of the file still sitting on disk. The player never sends a root, so the
// implicit pick was the only pick.
//
// The rule that falls out of that, and the reason this is an interface rather
// than a helper here: there is ONE mapping in this tree, `fs.Resolver`, the
// same one every byte route already goes through. A second copy of it is the
// defect, not the fix.
type RootSplitter interface {
	SplitRoot(clientPath string) (root, suffix string, err error)
	// Resolve returns the absolute path SplitRoot's root and suffix name.
	// A restore builds the manifest path for the root count in force now
	// and resolves it through this, the same computation SplitRoot uses.
	Resolve(clientPath string) (string, error)
}

// Entry is one trashed file.
type Entry struct {
	// ID is "<stamp>/<relPath>" — enough to locate the file and to restore
	// it. It travels in a JSON body, never a URL, so it needs no encoding
	// and cannot meet the "+ decodes to a space" class.
	ID           string
	OriginalPath string
	Size         int64
	TrashedAt    time.Time
	Root         string
}

// Outcome is one path's result.
type Outcome struct {
	Path   string
	Status string // "trashed" | "restored" | "purged" | "failed"
	Reason string
	Bytes  int64
}

// Result aggregates a batch.
//
// It carries no single root on purpose. A batch can legitimately span library
// roots, so one root field could only ever describe whichever entry happened
// to be last — and its consumer joined `Dirs` onto it to pick a subtree to
// rescan, which is the same wrong-root join this package had internally.
// `Paths` and `Dirs` are manifest-form, which already names the root.
type Result struct {
	Outcomes []Outcome
	Bytes    int64
	OK       int
	Failed   int
	// Paths that changed state, for the caller to retire or re-scan, spelled
	// as their folders list them (spellRel).
	Paths []string
	// Dirs are the library-relative parents touched, for a subtree scan,
	// spelled the same way.
	Dirs []string
	// FullScan reports a path whose on-disk spelling could not be read: the
	// caller rescans the library rather than a folder under a spelling the
	// walk may not use.
	FullScan bool
}

// Manager owns the trash for every configured root.
type Manager struct {
	roots   func() []string
	split   RootSplitter
	enabled func() bool
	ttl     time.Duration
	now     func() time.Time

	reclaimMu sync.Mutex
	reclaim   map[string]reclaimEntry

	// destLock serialises a restore onto a path with an upload commit of the
	// same path. Nil in tests that do not wire it; production binds the
	// upload manager's destination lock, which is the one key both writers
	// must share.
	destLock func(abs string) func()
	// destStat is the existence check at the restore destination. Nil is
	// os.Stat. A test injects a fault so a failed check can be told from
	// "nothing there".
	destStat func(path string) (os.FileInfo, error)
	// rootGuard answers for the absolute paths a restore would write whether
	// any lies under a library root that reads as a volume not mounted
	// (WithRootGuard); nil asks nothing.
	rootGuard func(paths []string) error
}

type reclaimEntry struct {
	bytes int64
	until time.Time
}

// Option configures a Manager.
type Option func(*Manager)

// WithClock overrides time.Now.
func WithClock(fn func() time.Time) Option { return func(m *Manager) { m.now = fn } }

// WithDestinationLock binds the lock an upload commit takes on a destination,
// so a restore and a commit of one path cannot both pass the existence check
// and then rename. The function returns the unlock.
func WithDestinationLock(fn func(abs string) func()) Option {
	return func(m *Manager) { m.destLock = fn }
}

// WithDestStat overrides the stat of a restore destination. Production leaves
// it nil, which is os.Stat.
func WithDestStat(fn func(path string) (os.FileInfo, error)) Option {
	return func(m *Manager) { m.destStat = fn }
}

// WithRootGuard refuses a restore into a library root that reads as a volume
// not mounted (backlog B776): fn is asked, before anything is renamed, for
// every path the restore would write, and an answer that is not nil refuses
// the whole request with it. cmd/bridge passes the scanner's
// (manifest.Scanner.WriteGuard).
func WithRootGuard(fn func(paths []string) error) Option {
	return func(m *Manager) { m.rootGuard = fn }
}

// New builds a Manager. `enabled` is read LIVE on every mutating call so the
// setting hot-applies; a nil enabled means disabled, which is the safe
// direction for a destructive feature. A nil `split` fails the same way, for
// the same reason: without the mapping there is no safe guess about which
// root a path belongs to.
func New(roots func() []string, split RootSplitter, enabled func() bool, ttl time.Duration, opts ...Option) *Manager {
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	m := &Manager{roots: roots, split: split, enabled: enabled, ttl: ttl, now: time.Now}
	for _, o := range opts {
		o(m)
	}
	return m
}

func (m *Manager) on() bool { return m.enabled != nil && m.enabled() }

// TTL exposes the configured window.
func (m *Manager) TTL() time.Duration { return m.ttl }

func (m *Manager) trashRoot(root string) string { return filepath.Join(root, DirName) }

// validRel checks a library-relative path in the DELETE direction.
//
// A path with a segment its leading dot hides is refused (hiddenTrashPath), so
// the staging and trash directories can never themselves be targets — a delete
// of the trash via the delete endpoint would be a loop, and a delete of
// staging would race a live upload.
func validRel(rel string) (string, error) {
	// A padded path is a different name. Trimming it addressed the unpadded
	// file, which on a volume that folds spaces is a different folder's
	// track, and on one that does not is a file the request never named.
	// The one leading slash comes off first. "/ Various/..." equals
	// TrimSpace of itself, and the slash then left " Various/...", which
	// Trash moved and splitID could not name again. A space after a later
	// slash is that segment's own name ("Various/ Album/...") and stays:
	// upload can create it, and Windows does not strip a leading space.
	rel = strings.TrimPrefix(rel, "/")
	if rel != strings.TrimSpace(rel) {
		return "", fmt.Errorf("%w: %w", ErrInvalidPath, errPaddedPath)
	}
	if rel == "" {
		return "", fmt.Errorf("%w: empty", ErrInvalidPath)
	}
	if strings.ContainsRune(rel, 0) || strings.ContainsRune(rel, '\\') {
		return "", fmt.Errorf("%w: illegal character", ErrInvalidPath)
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("%w: %q segment", ErrInvalidPath, seg)
		}
	}
	if hiddenTrashPath(rel) {
		return "", fmt.Errorf("%w: dot-prefixed segment", ErrInvalidPath)
	}
	if c := path.Clean(rel); c != rel {
		return "", fmt.Errorf("%w: not in clean form", ErrInvalidPath)
	}
	return rel, nil
}

// rootMatches reports whether `root` is the one the caller named.
//
// Only ever a CONSTRAINT on the root the path itself resolved to — never a way
// to choose one. The old form of this function answered "which root?" and
// returned roots[0] for the empty request, which is how a path belonging to the
// second root came to be addressed under the first. A caller that names a root
// is now saying "refuse if it is not this one".
func rootMatches(root, want string) bool {
	if want == "" {
		return true
	}
	return fsutil.EvalSymlinksOrClean(root) == fsutil.EvalSymlinksOrClean(want) ||
		filepath.Base(root) == want
}

// spellRel returns rel, a manifest-form path whose part below root is
// suffix, with that part spelled as the folders below root list it
// (fsutil.Speller, one per root for the batch, in spellers). The leading root
// segment of a multi-root path stays as rel names it: the resolver matched it
// to the root's basename exactly. On a refusal it returns rel as it came, with
// the error.
func spellRel(spellers map[string]*fsutil.Speller, root, rel, suffix string) (string, error) {
	if !strings.HasSuffix(rel, suffix) {
		return rel, fmt.Errorf("%w: %q does not end with its part below the root", ErrInvalidPath, rel)
	}
	sp := spellers[root]
	if sp == nil {
		sp = fsutil.NewSpeller(root)
		spellers[root] = sp
	}
	spelled, err := sp.Spell(suffix)
	if err != nil {
		return rel, err
	}
	return rel[:len(rel)-len(suffix)] + spelled, nil
}

// noteLeftLibrary records a file that is no longer at its library path.
// Paths is what the handler retires; the directory is the folder it
// rescans. A spelling that could not be read is a full scan, and the path
// kept is the one the client named.
func noteLeftLibrary(res *Result, dirs map[string]struct{}, spelled string, spellErr error, rel string) {
	if spellErr != nil {
		res.FullScan = true
		logger.Warn("trash: the path's spelling on disk cannot be read; the library will be rescanned",
			"path", rel, "err", spellErr)
	}
	res.Paths = append(res.Paths, spelled)
	if d := path.Dir(spelled); d != "." {
		dirs[d] = struct{}{}
	}
}

// Trash moves the given library-relative paths into the trash.
//
// `rootWant` constrains rather than selects: each path names its own root (see
// RootSplitter), and a non-empty rootWant refuses anything that resolves
// elsewhere. Passing "" — which every current caller does, the player included
// — is therefore not "use the first root", it is "wherever each path lives".
func (m *Manager) Trash(rootWant string, rels []string) (*Result, error) {
	if !m.on() {
		return nil, ErrDisabled
	}
	if m.split == nil {
		return nil, ErrRootUnavailable
	}
	stamp := strconv.FormatInt(m.now().UTC().UnixNano(), 10)
	res := &Result{}
	dirs := map[string]struct{}{}
	spellers := map[string]*fsutil.Speller{}

	// A padded path is refused for the whole request, before anything moves.
	// A per-file failure would still trash the other names in the batch, and
	// the one the padding names is the one that must stay. The padding is
	// validRel's, after the leading slash is removed, so a slash that was
	// hiding the space is the same refusal. Any other validRel error stays
	// a per-file outcome.
	for _, raw := range rels {
		_, err := validRel(raw)
		if errors.Is(err, errPaddedPath) {
			return nil, err
		}
	}

	for _, raw := range rels {
		out := Outcome{Path: raw}
		rel, verr := validRel(raw)
		if verr != nil {
			out.Status, out.Reason = "failed", verr.Error()
			res.Failed++
			res.Outcomes = append(res.Outcomes, out)
			continue
		}
		out.Path = rel
		// The root comes from the PATH, through the one mapping this tree
		// has. `suffix` is what remains below it — in single-root mode the
		// whole of `rel`, in multi-root mode `rel` minus the leading root
		// basename. Joining `rel` itself here is the bug this replaced.
		root, suffix, serr := m.split.SplitRoot(rel)
		if serr != nil {
			out.Status, out.Reason = "failed", ErrRootUnavailable.Error()
			res.Failed++
			res.Outcomes = append(res.Outcomes, out)
			continue
		}
		if !rootMatches(root, rootWant) {
			out.Status, out.Reason = "failed", "path belongs to a different library root"
			res.Failed++
			res.Outcomes = append(res.Outcomes, out)
			continue
		}
		src := filepath.Join(root, filepath.FromSlash(suffix))
		// Final containment check. On Windows this is the primary defense:
		// the raw segment scan and path.Clean are both slash-based, so it is
		// filepath.Join that would collapse a backslash traversal — which is
		// why validRel refuses backslashes outright, and why this check makes
		// that refusal not need to be perfect.
		if fsutil.IsUnderAny(src, []string{root}) == "" {
			out.Status, out.Reason = "failed", "resolves outside the library root"
			res.Failed++
			res.Outcomes = append(res.Outcomes, out)
			continue
		}
		info, serr := os.Stat(src)
		if serr != nil || info.IsDir() {
			out.Status = "failed"
			if serr != nil {
				out.Reason = serr.Error()
			} else {
				out.Reason = "is a directory"
			}
			res.Failed++
			res.Outcomes = append(res.Outcomes, out)
			continue
		}
		// The track as its folder lists it, which is how its row and the
		// walk spell it. The delete names it as the client spelled it, and a
		// volume that opens that spelling (APFS: case and Unicode
		// composition; NTFS: case) moves the track all the same, so the
		// trash recorded, retired and rescanned it under the client's
		// spelling: the retire named no row and the rescan indexed the
		// folder's other files a second time (backlog B219). A path that
		// cannot be spelled keeps the client's spelling, and once it is
		// trashed the library is rescanned instead of its folder.
		spelled, spellErr := spellRel(spellers, root, rel, suffix)
		dst := filepath.Join(m.trashRoot(root), stamp, filepath.FromSlash(spelled))
		if mkErr := os.MkdirAll(filepath.Dir(dst), 0o700); mkErr != nil {
			out.Status, out.Reason = "failed", mkErr.Error()
			res.Failed++
			res.Outcomes = append(res.Outcomes, out)
			continue
		}
		if rnErr := atomicwrite.RenameWithRetry(src, dst); rnErr != nil {
			out.Status, out.Reason = "failed", rnErr.Error()
			res.Failed++
			res.Outcomes = append(res.Outcomes, out)
			continue
		}
		// The root and the path below it, as the resolver read them. A later
		// restore resolves that pair under the layout the library has then.
		// A trash without the record is an old entry, which restore can read
		// only when the stored path has one reading, so a failed write
		// attempts to move the file back. When that move succeeds, the empty
		// stamp is removed. When it does not, the file stays in the trash.
		if writeOrigin(m.trashRoot(root), dst, root, suffix) != nil {
			if moveBack(dst, src) != nil {
				logger.Warn("trash: the file could not be moved back after its root record failed", "path", rel)
				out.Status, out.Reason = "failed", originLeftInTrash
				// The file has already left the library path. The handler
				// retires and rescans from the same fields a completed trash
				// sets. A file that came back does not: its row still names
				// a file that is there.
				noteLeftLibrary(res, dirs, spelled, spellErr, rel)
			} else {
				if root != "" {
					m.pruneEmptyStamp(root, stamp)
				}
				out.Status, out.Reason = "failed", originWriteFailed
			}
			res.Failed++
			res.Outcomes = append(res.Outcomes, out)
			continue
		}
		noteLeftLibrary(res, dirs, spelled, spellErr, rel)
		out.Status, out.Bytes = "trashed", info.Size()
		res.OK++
		res.Bytes += info.Size()
		res.Outcomes = append(res.Outcomes, out)
	}
	for d := range dirs {
		res.Dirs = append(res.Dirs, d)
	}
	sort.Strings(res.Dirs)
	m.invalidateReclaim()
	return res, nil
}

// List enumerates every trashed entry across every root, newest first.
func (m *Manager) List() ([]Entry, error) {
	var out []Entry
	for _, root := range m.roots() {
		base := m.trashRoot(root)
		stamps, err := os.ReadDir(base)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		for _, sd := range stamps {
			if !sd.IsDir() {
				continue
			}
			ts, ok := parseStamp(sd.Name())
			if !ok {
				continue
			}
			stampDir := filepath.Join(base, sd.Name())
			err := filepath.WalkDir(stampDir, func(p string, d os.DirEntry, werr error) error {
				if werr != nil || d.IsDir() {
					return nil //nolint:nilerr // a partial listing beats none
				}
				rel, rerr := filepath.Rel(stampDir, p)
				if rerr != nil {
					return nil
				}
				info, ierr := d.Info()
				if ierr != nil {
					return nil
				}
				relSlash := filepath.ToSlash(rel)
				if hiddenTrashPath(relSlash) {
					return nil
				}
				out = append(out, Entry{
					ID:           sd.Name() + "/" + relSlash,
					OriginalPath: relSlash,
					Size:         info.Size(),
					TrashedAt:    ts,
					Root:         root,
				})
				return nil
			})
			if err != nil {
				logger.Warn("walk trash stamp dir", "dir", stampDir, "err", err)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].TrashedAt.After(out[j].TrashedAt) })
	return out, nil
}

// reclaimTTL bounds how often Reclaimable walks the trash tree.
//
// The sidebar space widget asks for this on EVERY page load, and the walk is a
// stat per trashed file — fine for a handful, not for an operator who just
// deleted a few thousand tracks. A few seconds of staleness is invisible in a
// number that only changes when the operator themselves deletes or purges, and
// both of those paths invalidate it explicitly.
const reclaimTTL = 5 * time.Second

// Reclaimable is what purging everything would free for a root.
func (m *Manager) Reclaimable(root string) int64 {
	m.reclaimMu.Lock()
	if cached, ok := m.reclaim[root]; ok && m.now().Before(cached.until) {
		m.reclaimMu.Unlock()
		return cached.bytes
	}
	m.reclaimMu.Unlock()

	entries, err := m.List()
	if err != nil {
		// Not cached: a transient read failure must not pin a zero for the
		// whole TTL, which would tell the operator there is nothing to
		// reclaim at the moment they most need to know there is.
		return 0
	}
	var total int64
	for _, e := range entries {
		if root == "" || e.Root == root {
			total += e.Size
		}
	}
	m.reclaimMu.Lock()
	if m.reclaim == nil {
		m.reclaim = map[string]reclaimEntry{}
	}
	m.reclaim[root] = reclaimEntry{bytes: total, until: m.now().Add(reclaimTTL)}
	m.reclaimMu.Unlock()
	return total
}

// invalidateReclaim drops the cache after anything that changes the trash.
func (m *Manager) invalidateReclaim() {
	m.reclaimMu.Lock()
	m.reclaim = nil
	m.reclaimMu.Unlock()
}

// splitID splits "<stamp>/<relPath>" and validates both halves.
func splitID(id string) (stamp string, rel string, err error) {
	// An id is matched as given. Trimming it would restore or purge the
	// unpadded path, which is the same class as trimming a delete path.
	// The path half is validRel's, which judges padding after its one
	// leading slash is removed. The check on the whole id cannot see a
	// space the stamp's slash was hiding.
	if id != strings.TrimSpace(id) {
		return "", "", fmt.Errorf("%w: %w", ErrInvalidPath, errPaddedPath)
	}
	stamp, rel, ok := strings.Cut(id, "/")
	if !ok {
		return "", "", fmt.Errorf("%w: malformed id", ErrInvalidPath)
	}
	if _, valid := parseStamp(stamp); !valid {
		return "", "", fmt.Errorf("%w: malformed stamp", ErrInvalidPath)
	}
	rel, err = validRel(rel)
	if err != nil {
		return "", "", err
	}
	return stamp, rel, nil
}

func parseStamp(name string) (time.Time, bool) {
	n, err := strconv.ParseInt(name, 10, 64)
	if err != nil || n <= 0 {
		return time.Time{}, false
	}
	return time.Unix(0, n).UTC(), true
}
