package manifest

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// ErrSettleDamaged is SettleForPromotion's answer for a database SQLite
// calls damaged (a primary code of SQLITE_CORRUPT or SQLITE_NOTADB): its
// sidecars were not settled, and the restore removes them unsettled.
var ErrSettleDamaged = errors.New("the database in place is damaged, so its journal and WAL were not settled")

// ErrSidecarNotRemoved begins the error of a sidecar's removal that failed.
var ErrSidecarNotRemoved = errors.New("could not remove")

// ErrUnfinishedWrite is in the check after the settle's refusal of a -journal that still holds an unfinished write.
var ErrUnfinishedWrite = errors.New("still holds an unfinished write after the settle (its first byte is not 0)")

// ErrWALNotEmpty is in the check after the settle's refusal of a -wal that still holds bytes.
var ErrWALNotEmpty = errors.New("still holds bytes after the settle")

// ErrAnotherLink is in a settle's refusal of the database, or a sidecar of it, that has another link to the same file.
var ErrAnotherLink = errors.New("has another link to the same file")

// SettleForPromotion settles the regular file at path, the live database a
// full restore is about to replace, under the restore's exclusive hold of the
// store, so that its -journal and its -wal hold nothing it needs once they are
// removed. First, of -wal, -shm and -journal, one that is not a regular file is
// removed, but for a link at -journal, which refuses as the sweep finds it and
// is left as it is, and a look that fails otherwise than for a sidecar not
// there refuses. Then a second look at each of the store's paths, in order
// (storeOpenPaths), refuses a link and a look that fails otherwise than for a
// name not there, that error kept, as does the database, or a sidecar of it,
// that has another link to the same file (ErrAnotherLink), nothing removed
// after the sweep. Then its own connection
// (settleConnection) reads the schema's version, at which SQLite undoes an
// unfinished write its -journal holds and recovers its WAL, and checkpoints the
// WAL; a database SQLite calls damaged answers ErrSettleDamaged, any other
// failure refusing, and so does the check after it (settledSidecars). Nothing
// but its own errors stops it. A test stands in at its hooks (SettleHooks).
func SettleForPromotion(path string) error {
	var h SettleHooks
	if p := settleHooks.Load(); p != nil {
		h = *p
	}
	if h.Lstat == nil {
		h.Lstat = os.Lstat
	}
	if h.Remove == nil {
		h.Remove = os.Remove
	}
	if h.LinkCount == nil {
		h.LinkCount = linkCount
	}
	if h.Inspect == nil {
		h.Inspect = os.Lstat
	}
	for _, p := range []string{path + "-wal", path + "-shm", path + "-journal"} {
		fi, err := h.Lstat(p)
		if fsutil.NotThere(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("look at %s before the settle: %w", filepath.Base(p), err)
		}
		if fi.Mode()&fs.ModeSymlink != 0 && p == path+"-journal" {
			return fmt.Errorf("%w at %s", errStoreSymlink, filepath.Base(p))
		}
		if fi.Mode().IsRegular() {
			continue
		}
		if err := h.Remove(p); err != nil && !fsutil.NotThere(err) {
			return fmt.Errorf("%w %s: %w", ErrSidecarNotRemoved, filepath.Base(p), err)
		}
	}
	for _, p := range storeOpenPaths(path) {
		if fi, err := h.Inspect(p); err != nil && !fsutil.NotThere(err) {
			return fmt.Errorf("look at %s before the settle: %w", filepath.Base(p), err)
		} else if err == nil && fi.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%w at %s", errStoreSymlink, filepath.Base(p))
		}
	}
	for _, p := range []string{path, path + "-wal", path + "-shm", path + "-journal"} {
		if n, err := h.LinkCount(p); err != nil && !fsutil.NotThere(err) {
			return fmt.Errorf("look at %s before the settle: %w", filepath.Base(p), err)
		} else if n > 1 {
			return fmt.Errorf("%s %w, and the restore would change that copy", filepath.Base(p), ErrAnotherLink)
		}
	}
	if h.Skip == nil || !h.Skip() {
		if err := settleConnection(path, h); err != nil {
			return err
		}
	}
	if h.BeforeCheck != nil {
		h.BeforeCheck(path)
	}
	return settledSidecars(path, h)
}

// settleConnection opens the settle's connection with the store's DSN
// (storeURI) in mode=rw, never OpenStore, reads the schema's version,
// checkpoints the WAL with TRUNCATE (walCheckpoint, complete only when nothing
// was busy and every frame was checkpointed), closes it and sorts its error.
func settleConnection(path string, h SettleHooks) error {
	vfsQuery, err := storeVFSQuery()
	if err != nil {
		return fmt.Errorf("register store vfs: %w", err)
	}
	if h.BeforeOpen != nil {
		if err := h.BeforeOpen(path); err != nil {
			return fmt.Errorf("settle the database: %w", err)
		}
	}
	db, err := sql.Open("sqlite", storeURI(path, "mode=rw&", vfsQuery))
	if err != nil {
		return fmt.Errorf("open the database to settle it: %w", err)
	}
	err = db.QueryRow(`PRAGMA schema_version`).Scan(new(int))
	if err == nil {
		busy, log, done, complete, cerr := walCheckpoint(db, h.Checkpoint)
		if err = cerr; err == nil && !complete {
			err = fmt.Errorf("its checkpoint did not complete (busy %d, %d frames in the WAL, %d checkpointed)", busy, log, done)
		}
	}
	if cerr := db.Close(); err == nil {
		err = cerr
	}
	var se *sqlite.Error
	if errors.As(err, &se) && (se.Code()&0xff == sqlite3.SQLITE_CORRUPT || se.Code()&0xff == sqlite3.SQLITE_NOTADB) {
		return fmt.Errorf("%w: %w", ErrSettleDamaged, err)
	}
	if err != nil {
		return fmt.Errorf("settle the database: %w", err)
	}
	return nil
}

// settledSidecars is the check after the settle: the -journal, opened without
// following a link at its name or waiting on a named pipe, is judged by
// journalVerdict, and a -wal that holds bytes refuses (ErrWALNotEmpty); a -wal
// not there passes, and any other answer of its look refuses.
func settledSidecars(path string, h SettleHooks) error {
	journal, wal := path+"-journal", path+"-wal"
	b := make([]byte, 1)
	f, openErr := fsutil.OpenLockFileNoFollow(filepath.Dir(journal), filepath.Base(journal), "", 0, false)
	var readErr error
	if openErr == nil {
		_, readErr = io.ReadFull(f, b)
		f.Close()
	}
	if err := journalVerdict(filepath.Base(journal), openErr, readErr, b[0]); err != nil {
		return err
	}
	if h.Stat == nil {
		h.Stat = os.Lstat
	}
	switch fi, err := h.Stat(wal); {
	case fsutil.NotThere(err):
		return nil
	case err != nil:
		return fmt.Errorf("look at %s after the settle: %w", filepath.Base(wal), err)
	case fi.Size() > 0:
		return fmt.Errorf("%s %w (%d bytes)", filepath.Base(wal), ErrWALNotEmpty, fi.Size())
	}
	return nil
}

// SettledIn asks settledSidecars' questions of the directory r holds, through r:
// the -journal of the database named db there is not there, or a regular file
// journalVerdict passes, and its -wal is not there or is empty; the refusals are
// the same (ErrUnfinishedWrite, ErrWALNotEmpty). Each name is looked at first,
// and one that is no regular file refuses (fsutil.ErrLockFileNotAFile). The
// -journal's open waits on no named pipe (fsutil.OpenAsFileIn) but follows a link
// that stays inside r, so a file opened that is not the one looked at refuses, and
// so does a name where one more look does not find that file itself; what changes
// after that look is not seen. A -journal gone before its open refuses too. A
// restore asks this once a settle has answered nil: the settle goes by path, which
// may have led to another directory while it ran (backlog B1178).
func SettledIn(r *os.Root, db string) error { return settledIn(r, db, nil) }

// settledIn is SettledIn; a test has opening run just before the -journal's open.
func settledIn(r *os.Root, db string, opening func()) error {
	for _, name := range []string{db + "-journal", db + "-wal"} {
		switch fi, err := r.Lstat(name); {
		case fsutil.NotThere(err):
		case err != nil:
			return fmt.Errorf("look at %s after the settle: %w", name, err)
		case !fi.Mode().IsRegular():
			return fmt.Errorf("%s is not a regular file after the settle: %w", name, fsutil.ErrLockFileNotAFile)
		case name == db+"-wal" && fi.Size() > 0:
			return fmt.Errorf("%s %w (%d bytes)", name, ErrWALNotEmpty, fi.Size())
		case name == db+"-journal":
			if opening != nil {
				opening()
			}
			b := make([]byte, 1)
			f, opened, openErr := fsutil.OpenAsFileIn(r, name)
			if openErr == nil {
				defer f.Close()
				switch now, err := r.Lstat(name); {
				case !os.SameFile(fi, opened), err == nil && (!now.Mode().IsRegular() || !os.SameFile(now, opened)):
					return fmt.Errorf("%s changed while it was checked after the settle", name)
				case err != nil:
					return fmt.Errorf("look at %s after the settle: %w", name, err)
				}
				_, err = io.ReadFull(f, b)
				if pe := (*fs.PathError)(nil); errors.As(err, &pe) {
					pe.Path = filepath.Clean(pe.Path) // fsutil.OpenRoot names its root dir/.
				}
			}
			if err := journalVerdict(name, openErr, err, b[0]); err != nil {
				return err
			}
		}
	}
	return nil
}

// journalVerdict is the check after the settle on the -journal named name,
// from what its open answered, what the read of its first byte answered and
// that byte: a -journal not there at its open (an *fs.PathError whose Op is
// open, which fsutil.NotThere calls not there), an empty one and one whose first byte is 0
// pass; one that is not a regular file, one whose first byte is not 0
// (ErrUnfinishedWrite) and any other answer of the open or the read, a file
// not there by any other answer and the file gone at the read included,
// refuse, each keeping its cause.
func journalVerdict(name string, openErr, readErr error, first byte) error {
	switch pe, _ := openErr.(*fs.PathError); {
	case pe != nil && pe.Op == "open" && fsutil.NotThere(pe):
		return nil
	case errors.Is(openErr, fsutil.ErrLockFileNotAFile):
		return fmt.Errorf("%s is not a regular file after the settle: %w", name, openErr)
	case openErr != nil:
		return fmt.Errorf("open %s after the settle: %w", name, openErr)
	case readErr == nil && first != 0:
		return fmt.Errorf("%s %w", name, ErrUnfinishedWrite)
	case readErr != nil && !errors.Is(readErr, io.EOF):
		return fmt.Errorf("read the first byte of %s after the settle: %w", name, readErr)
	}
	return nil
}
