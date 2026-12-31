package upload

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// This file is what upload.libraryLimitFile adds (backlog B2004): the most
// bytes the library may hold, a number that whoever hosts it keeps in a file.
// An upload that would take the library over it is refused before anything is
// staged, and again, whole and with its session kept, before the first file of
// its commit. With the setting off nothing here reads, walks or locks.

// ErrStorageUnavailable refuses an upload that adds bytes while the limit, or
// what the library holds, cannot be read. Neither is then taken for no limit,
// for an empty library, or for what it was the last time.
var ErrStorageUnavailable = errors.New("upload: the library's limit, or what the library holds, cannot be read")

const (
	maxLibraryLimit = int64(1) << 53 // 9007199254740992
	maxLimitFile    = 64             // bytes
	countKept       = 2 * time.Minute
)

// libraryLimit is the setting's part of a Manager.
type libraryLimit struct {
	file string // holds the number; empty is off

	// read and walk are readLimit and fsutil.WalkConfigured. A test counts
	// their calls, or holds one.
	read func(name string) (int64, error)
	walk func(walkPath string, fn fs.WalkDirFunc) error

	// turn lets one commit in at a time, across sessions, from its question to
	// its last file: two uploads that each fit cannot both land where they
	// don't fit together.
	turn *keyedLocks

	// asked is the count under way for who asks how much room there is
	// (Receiver.Capacity). Nothing is refused by it, so it may answer who asks later.
	asked singleflight.Group

	mu    sync.Mutex // guards the rest
	count int64      // what the roots held, and what commits have begun to add since
	roots []string   // the list of roots it was counted for
	at    time.Time  // when; zero, before the first count, is too long ago
	moves int        // one up as a commit begins to add and one as it ends: odd while one does
}

// WithLibraryLimitFile names the file that holds the most bytes the library may
// hold (upload.libraryLimitFile). Empty is no limit.
func WithLibraryLimitFile(name string) Option { return func(m *Manager) { m.limit.file = name } }

// checkLimit refuses doc where its files, as the library is now, would take it
// over the limit: a *NoSpace, or ErrStorageUnavailable where that cannot be
// told. Files that add nothing are taken, over the limit or not and whatever
// the limit's file says.
//
// A kept count may only say yes. What does not fit by it is counted from the
// disk before it is refused, so room made since, an emptied trash above all,
// counts at once, and neither the trash nor a restore has to tell anybody.
//
// Four things are left as they are. A file moved to the trash between a
// commit's question and its rename is there twice, so the library can end over
// the limit by that commit's files, and the next upload that adds bytes is
// refused. A file that is moved as the library is counted can be missed, and
// one copied in by other means is not in a kept count: either is room that is
// not there, for as long as the count is kept. The small record beside a
// trashed file counts, and nothing foresees it. And a file the library holds at
// another path, with the same name and size, is charged at the upload's first
// create, as the disk check charges it: the page leaves it out only after that.
func (m *Manager) checkLimit(doc sessionDoc) error {
	if m.limit.file == "" {
		return nil
	}
	need := m.growth(doc)
	if need == 0 {
		return nil
	}
	limit, err := m.limit.read(m.limit.file)
	if err != nil {
		logger.Error("the library's limit cannot be read; refusing the upload",
			"file", m.limit.file, "err", fsutil.ErrorWithoutPath(err))
		return ErrStorageUnavailable
	}
	roots := slices.Clone(m.roots())
	if count, ok := m.limit.kept(roots, m.now()); ok && count <= limit-need {
		return nil
	}
	count, err := m.countLibrary(roots)
	if err != nil {
		return err
	}
	if count <= limit-need {
		return nil
	}
	e := &NoSpace{FreeBytes: max(limit-count, 0), NeedBytes: need}
	if m.reclaimable != nil {
		e.ReclaimableBytes = m.reclaimable("") // the limit is on every root together
	}
	return e
}

// growth is how many bytes doc's files add to the library as it is now. A file
// that overwrites adds what it is longer than the regular file it replaces,
// asked with Lstat, since the rename replaces a link and frees nothing of what
// the link leads to; one that cannot be read, or that a link on its way puts
// outside the root, replaces nothing. Without overwriting, a file whose
// destination is there adds nothing: the commit skips it.
func (m *Manager) growth(doc sessionDoc) (sum int64) {
	var in *os.Root
	if doc.Overwrite {
		if root, err := fsutil.OpenRoot(doc.Root); err == nil {
			in = root
			defer in.Close()
		}
	}
	for _, f := range doc.Files {
		clean, err := ValidateRelPath(f.RelPath)
		if err != nil {
			continue // the commit refuses it
		}
		size, name := f.Size, filepath.FromSlash(clean)
		if in != nil {
			if old, err := in.Lstat(name); err == nil && old.Mode().IsRegular() {
				size -= old.Size()
			}
		} else if !doc.Overwrite {
			if there, _ := fsutil.StatDestination(m.destStat, filepath.Join(doc.Root, name)); there == fsutil.DestPresent {
				size = 0
			}
		}
		sum = addCapped(sum, size)
	}
	return sum
}

// kept is the last count, where it was made for these roots and is not old.
func (l *libraryLimit) kept(roots []string, now time.Time) (count int64, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	age := now.Sub(l.at)
	return l.count, age >= 0 && age < countKept && slices.Equal(roots, l.roots)
}

// moved tells the count that a commit begins to add files or, with none, that
// it has ended. The kept count grows by their whole sizes at once, so it is
// never under for a commit; what it is over costs a count, not a refusal.
func (l *libraryLimit) moved(files []fileDoc) {
	if l.file == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.moves++
	for _, f := range files {
		l.count = addCapped(l.count, f.Size)
	}
}

// countLibrary is what the regular files under every root add up to, the trash
// and files no scan knows included. Left out are each root's own staging folder
// and the bridge's data directory. A root inside another, by its path or
// through a link, counts once. A root that is a link is followed, a link below
// one is not.
//
// Whatever cannot be read fails the whole count, with ErrStorageUnavailable:
// what is missing from it would pass for room. Three absences are none: a root
// whose folder its first upload makes, a file or a folder below a root that
// went away meanwhile, and a folder that the root's own volume keeps for itself
// (volumesOwn).
func (m *Manager) countLibrary(roots []string) (int64, error) {
	l := &m.limit
	l.mu.Lock()
	began := l.moves
	l.mu.Unlock()
	fail := func(root, path string, err error) (int64, error) {
		rel, _ := filepath.Rel(root, path)
		logger.Error("the library cannot be counted; refusing the upload",
			"root", root, "path", filepath.ToSlash(rel), "err", fsutil.ErrorWithoutPath(err))
		return 0, ErrStorageUnavailable
	}

	// Told by its identity and not, as a scan does, by its name: it and a root
	// may be configured through two spellings, one of them a link.
	dataDir, err := fsutil.DirIdentity(m.dataDir.Dir)
	if err != nil && m.dataDir.Dir != "" {
		return fail(m.dataDir.Dir, m.dataDir.Dir, err)
	}
	var found []string
	var folders []fs.FileInfo
	isRoot := func(info fs.FileInfo) bool {
		return slices.ContainsFunc(folders, func(f fs.FileInfo) bool { return os.SameFile(f, info) })
	}
	for _, root := range roots {
		info, err := fsutil.DirIdentity(root)
		_, entry := os.Lstat(root)
		// Asked after the look, or a volume that went in between would pass for a
		// root not made yet; and by a path under the root, as for a write there.
		if away := m.guard([]string{filepath.Join(root, StagingDirName)}); away != nil {
			return fail(root, root, away)
		}
		if errors.Is(entry, fs.ErrNotExist) {
			continue // its first upload makes it
		}
		if err != nil {
			return fail(root, root, err)
		}
		if !isRoot(info) {
			found, folders = append(found, root), append(folders, info)
		}
	}

	var sum int64
	for i, root := range found {
		at := root
		top, err := fsutil.WalkableRoot(root)
		if err == nil {
			err = l.walk(top, func(path string, d fs.DirEntry, err error) error {
				at = path
				var info fs.FileInfo
				if err == nil && (d.IsDir() || d.Type().IsRegular()) {
					info, err = d.Info()
				}
				switch {
				case err != nil && path != top && errors.Is(err, fs.ErrNotExist):
					return nil // gone since its folder was read
				case errors.Is(err, fs.ErrPermission) && d != nil && d.IsDir() && filepath.Dir(path) == root && volumesOwn(d.Name()):
					return fs.SkipDir
				case err != nil:
					return err
				case d.Type().IsRegular():
					sum = addCapped(sum, info.Size())
				case d.IsDir():
					if path == filepath.Join(root, StagingDirName) || os.SameFile(info, dataDir) || path != top && isRoot(info) {
						return fs.SkipDir
					}
				}
				return nil
			})
		}
		if err == nil {
			// A volume that goes away as it is walked can leave an empty folder
			// there, and no error.
			at, err = root, fsutil.DirStillIs(root, folders[i])
		}
		if err != nil {
			return fail(root, at, err)
		}
	}

	// A count a commit ran or ended beside answers this question and is not
	// kept: it may have passed a folder before that commit's file landed there.
	l.mu.Lock()
	defer l.mu.Unlock()
	if began%2 == 0 && l.moves == began {
		l.count, l.roots, l.at = sum, roots, m.now()
	}
	return sum, nil
}

// volumesOwn reports a folder that ext4, Windows or macOS makes at the top of a
// volume and lets nobody open but the system. A library that has a volume to
// itself holds one, with nothing of the library's in it. Only these: what cannot
// be read in any other folder may be the library's.
func volumesOwn(name string) bool {
	switch name {
	case "lost+found", "System Volume Information", ".Trashes", ".Spotlight-V100", ".fseventsd",
		".DocumentRevisions-V100", ".TemporaryItems":
		return true
	}
	return false
}

// readLimit reads the one number name holds, a regular file and no link. No
// error of it quotes what the file holds.
func readLimit(name string) (int64, error) {
	if info, err := os.Lstat(name); err != nil {
		return 0, err
	} else if !info.Mode().IsRegular() {
		return 0, errors.New("it is not a regular file")
	}
	f, _, err := fsutil.OpenAsFile(name)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxLimitFile+1))
	if err != nil {
		return 0, err
	}
	text := strings.TrimSuffix(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
	n, err := strconv.ParseUint(text, 10, 64)
	if err != nil || len(b) > maxLimitFile || n > uint64(maxLibraryLimit) {
		return 0, errors.New("it does not hold one whole number of bytes from 0 to 9007199254740992")
	}
	return int64(n), nil
}

// addCapped is sum and n, a negative n nothing, far below where an int64
// overflows.
func addCapped(sum, n int64) int64 { return sum + min(max(n, 0), 1<<62-sum) }
