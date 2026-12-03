package config

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// LockWait is how long a writer of a config file waits for the file's lock
// (LockFile) before it refuses. An ordinary turn is milliseconds: one read,
// one staged write with its fsync, a comparison and one rename. On Windows,
// where another process's handle on the file (an indexer, a virus scanner,
// an editor) refuses a read or a rename for a moment, the turn's first read
// is asked again for up to atomicwrite's 750 ms, and a save's comparisons and
// rename attempts together for up to saveWindow (2 s). The long turns are a
// CLI's own, library add and remove changing the library index under the lock
// and a restore copying a snapshot, and a writer behind one of those for
// longer than this is better told to try again than left waiting: a console
// save is a request someone is watching. SQLite's busy wait is the same 5 s,
// so a console request waiting on either is bounded alike.
const LockWait = 5 * time.Second

// saveWindow bounds a save's comparisons and renames together
// (atomicwrite.RenameWithRetryIf): the comparison before each attempt, with
// its read's own retries, every attempt, and the waits between them. On unix
// the first attempt answers. SetSaveWindowForTest shortens it.
var saveWindow = 2 * time.Second

// SetSaveWindowForTest makes every save's window d, and returns what puts the
// window before it back. Tests only, and process-global: a test that sets it
// does not call t.Parallel, and puts it back once every save it started has
// returned.
func SetSaveWindowForTest(d time.Duration) (restore func()) {
	prev := saveWindow
	saveWindow = d
	return func() { saveWindow = prev }
}

// lockRetry is how often LockFile asks again while another writer holds the
// lock.
const lockRetry = 25 * time.Millisecond

// ErrBusy is what a *BusyError matches: another writer held the lock for
// the whole of the wait.
var ErrBusy = errors.New("config: another writer holds the config file's lock")

// BusyError is LockFile's refusal once the wait is over. It names the config
// file and nothing it holds.
type BusyError struct {
	// Path is the config file.
	Path string
	// Wait is how long LockFile waited.
	Wait time.Duration
}

func (e *BusyError) Error() string {
	return fmt.Sprintf("another bridge command or the running bridge is changing %s, and held its lock for longer than %s, "+
		"so nothing was written: try again", e.Path, e.Wait)
}

// Is makes a *BusyError match ErrBusy.
func (e *BusyError) Is(target error) bool { return target == ErrBusy }

// ErrNoLockManager is what a *NoLockManagerError matches: the filesystem the
// config file is on gave no lock for the whole of the wait.
var ErrNoLockManager = errors.New("config: the config file's filesystem gave no lock")

// NoLockManagerError is LockFile's refusal once the wait is over when every
// try at the lock answered that there was no lock to give (ENOLCK): an NFS
// mount whose lock manager is not running, or that ran out of locks. That
// answer does not say the filesystem keeps no locks, so the turn is not taken
// without one. It names the config file, why, and what to do, and nothing the
// file holds.
type NoLockManagerError struct {
	// Path is the config file.
	Path string
	// Wait is how long LockFile tried.
	Wait time.Duration
	// Err is the lock's last answer.
	Err error
}

func (e *NoLockManagerError) Error() string {
	return fmt.Sprintf("the filesystem holding %s gave no lock beside it for %s (%v), so nothing was written: "+
		"it has no working lock manager; mount it with local locking, or start its lock service, and try again",
		e.Path, e.Wait, e.Err)
}

// Is makes a *NoLockManagerError match ErrNoLockManager.
func (e *NoLockManagerError) Is(target error) bool { return target == ErrNoLockManager }

// Unwrap is the lock's last answer.
func (e *NoLockManagerError) Unwrap() error { return e.Err }

// ErrLockInaccessible is what a *LockInaccessibleError matches.
var ErrLockInaccessible = errors.New("config: the lock file beside the config file is there and this user may not open it")

// LockInaccessibleError is LockFile's refusal of a lock file that is there,
// a regular file, and that this user may not open to read and write
// (backlog B537 item 2): one another user made, root's from a `sudo bridge
// init` beside a config file given to the service's user later, or one whose
// mode was taken away. A root writer gives a lock file it makes the config
// file's owner and opens one already there as it is
// (fsutil.OpenLockFileLike), and nothing here chowns or removes one, so the
// way out is the operator's. It names the config file, the lock file and the
// two ways out, and nothing the config file holds.
type LockInaccessibleError struct {
	// Path is the config file, as its writer named it; Lock is the lock
	// file, beside the file the config's name opens.
	Path, Lock string
	// Err is the open's answer.
	Err error
}

func (e *LockInaccessibleError) Error() string {
	return fmt.Sprintf("%s, the lock file beside %s, is there and this user may not open it to read and write it (%s), "+
		"so nothing was written: give the lock file the config file's owner and let that owner read and write it, "+
		"or remove it while the bridge is stopped and no bridge command runs (only the lock taken on it means "+
		"anything, and the next writer makes it again)", e.Lock, e.Path, fsutil.ErrorWithoutPath(e.Err))
}

// Is makes a *LockInaccessibleError match ErrLockInaccessible.
func (e *LockInaccessibleError) Is(target error) bool { return target == ErrLockInaccessible }

// Unwrap is the open's answer.
func (e *LockInaccessibleError) Unwrap() error { return e.Err }

// ErrChangedInTurn is what a *ChangedInTurnError matches.
var ErrChangedInTurn = errors.New("config: the config file changed during a writer's turn")

// ChangedInTurnError is a save's refusal of a config file that is no longer
// the file its turn found once it was taken, or its own last write in the
// turn left: another writer changed or removed it, or made it where there was
// none. With the lock held that is a writer that takes no turns (an edit, or
// a bridge older than the lock); where the filesystem keeps no locks it can be
// any writer. It names the file and nothing it holds.
type ChangedInTurnError struct {
	// Path is the config file, as its writer named it.
	Path string
}

func (e *ChangedInTurnError) Error() string {
	return fmt.Sprintf("%s was changed by another writer while this one had its turn at it (an edit, or a bridge "+
		"older than the config's lock), so nothing was written over it: try again, to work from the file as it is now", e.Path)
}

// Is makes a *ChangedInTurnError match ErrChangedInTurn.
func (e *ChangedInTurnError) Is(target error) bool { return target == ErrChangedInTurn }

// ErrNameMoved is what a *NameMovedError matches.
var ErrNameMoved = errors.New("config: the config file's name opens another file than its writer's turn locked")

// NameMovedError is a turn's refusal once the config's name opens another
// file than the one the turn locked, compares and replaces: a link at the
// name's last element, or one on the way to its directory, was repointed
// since the turn resolved the name (a dotfiles restow, a home-manager
// switch), so a save would write a file the name no longer opens. Nothing is
// written. It names the config's name and nothing the file holds.
type NameMovedError struct {
	// Path is the config file, as its writer named it.
	Path string
}

func (e *NameMovedError) Error() string {
	return fmt.Sprintf("%s now opens another file than the one this writer locked (a link on its way was repointed "+
		"while it waited for its turn or had it), so nothing was written: run it again, to work on the file the name opens now", e.Path)
}

// Is makes a *NameMovedError match ErrNameMoved.
func (e *NameMovedError) Is(target error) bool { return target == ErrNameMoved }

// ErrNameMoving is what a *NameMovingError matches.
var ErrNameMoving = errors.New("config: the config file's name opened another file before its read than after it")

// NameMovingError is LoadFileAt's refusal when, at none of its reads, the
// config's name resolved to one file both before the read and after it: it
// opened another file after the read than before it, or resolved on one side
// of the read alone, as a link on the name's way that kept being repointed
// makes it do, so no read could be said to be of the file the name opens. It
// names the config's name and nothing the file holds.
type NameMovingError struct {
	// Path is the config file, as its reader named it; Reads how many times
	// it was read.
	Path  string
	Reads int
}

func (e *NameMovingError) Error() string {
	return fmt.Sprintf("%s did not open one file both before and after any of its %d reads (a link on its way was being "+
		"repointed), so it was not read: start again once the link is settled", e.Path, e.Reads)
}

// Is makes a *NameMovingError match ErrNameMoving.
func (e *NameMovingError) Is(target error) bool { return target == ErrNameMoving }

// LockFileName is the name of the lock file beside the config file at path:
// `.bridge.yaml.lock` beside bridge.yaml. LockFile asks it of the file the
// config's name opens, so a config named through a link is locked under its
// target's name. Hidden, as Save's staged files beside it are, and never
// removed: only the lock on it means anything.
func LockFileName(path string) string {
	return "." + filepath.Base(path) + ".lock"
}

// FileLock is one writer's turn at the config file at its path: the lock
// LockFile took, the file as the turn found it, which Save, SaveIf and
// SaveBytes write over and only over, and what Unlock gives back.
type FileLock struct {
	// path is the config file as its writer named it, for what the turn
	// says.
	path string
	// dir is the directory a write of the file lands in, as the OS resolves
	// path (fsutil.ResolveParent), and target the file in it, a link at
	// path's last element followed: the lock is beside it, and a save stages
	// its file in dir and renames it onto target.
	dir, target string
	// f is the open lock file, nil when no lock was taken.
	f *os.File
	// unheld is why no lock is held although LockFile answered: a
	// filesystem that keeps none.
	unheld error
	// found is the file's bytes as the turn found them once it was taken, or
	// as its own last write left them; absent says there was no file.
	found  []byte
	absent bool
	// released is set once Unlock has run.
	released bool
}

// LockFile takes the lock every writer of the config file at path holds
// around its read-modify-write (backlog B506), reads the file as it is once
// it holds the lock, and returns the turn. The writer decides on what the turn
// found (Found, LoadFound; Edit loads the turn's own read), saves through
// Save, SaveIf or SaveBytes with this turn, and calls Unlock: so two writers
// take turns, and neither saves a copy read before its turn. Every writer of
// bridge.yaml in this tree takes it: library add and remove (Edit), bridge
// init's save, serve --init-if-missing's seed, bridge output dac bind, a
// restore, and serve's console saves (RuntimeConfig.Update, UpdateChecked).
//
// The lock is an exclusive kernel lock (fsutil.TryLock: flock on unix,
// LockFileEx on Windows) on the file LockFileName names for the config file
// the OS opens for path (fsutil.ResolveParent), beside it: the directory a
// `..` after a link resolves to, and a link at the last element followed to
// its target, whose own name the lock file takes (alias.yaml leading to
// actual.yaml locks .actual.yaml.lock whichever name a writer is given). So
// every name of one file takes one lock, and a save renames onto the target
// and leaves the link. A link that leads to no file is refused, writing
// nothing: a writer there would make a file where the link points or put one
// in the link's place, and neither is its to choose. A link into a directory
// this user cannot write (a read-only store or mount) is refused at the lock
// or the save's staging, saying to point the link at a writable copy or put
// the file in its place. Not on the config file itself: Save replaces that by
// a rename, which a lock on the old file would not follow, and on Windows a
// locked range refuses every other handle's reads, and the config is read by
// everything. Not in the data dir: the config names its data dir, which a
// writer can change, and init and serve's seed write a config before any data
// dir is known. Made by a process running as root, the lock file takes the
// config file's owner, the owner Save keeps for the file it replaces, and the
// directory's only while there is no config file, so that the config's owner
// can open it for its next save (fsutil.OpenLockFileLike). It is held only
// around one read-modify-write, never for a process's life, so serve's
// console saves and a CLI writer beside a running serve take turns. A process
// that holds both this lock and the data dir's (lockServeDataDir in
// cmd/bridge: bind, restore, and serve itself) takes the data dir's first and
// this one inside it.
//
// LockFile waits for another writer for up to LockWait, asking every
// lockRetry, then refuses with a *BusyError, having taken nothing. A try
// answered that there is no lock to give (ENOLCK, an NFS mount whose lock
// manager is not running, or a kernel out of lock records) is asked again in
// the same wait, since that answer does not say the filesystem keeps no
// locks, and a wait whose every try was answered so ends in a
// *NoLockManagerError, never in a turn without the lock; one in which any try
// found the lock held is a *BusyError. A lock file there that this user may
// not open to read and write is a *LockInaccessibleError, which says what to
// do (lockInaccessible, backlog B537 item 2). Any other error opening the
// lock file (a directory this user cannot write, which Save could not write
// in either), or reading the config, is returned as it is. A filesystem
// whose lock says it keeps none (fsutil.KeepsNoLocks's EOPNOTSUPP and
// ENOTSUP, a platform with none, Windows' ERROR_NOT_SUPPORTED and
// ERROR_INVALID_FUNCTION) is not a refusal: the turn is taken without the
// lock, said once per file in the log, and there nothing keeps another
// writer out of it but the comparison below.
// Any other failure to take the lock is returned, and no turn is taken. The
// turn's read, and every comparison's, is asked again within atomicwrite's
// bounded schedule while Windows answers that another process holds the file
// (ReadFile), and never for a file that is not there or not a file.
//
// The name is resolved again once the turn has made its read, after each
// comparison below, and after a writer's own comparison in SaveIf
// (stillNamed): the last thing asked before the turn is handed to its writer,
// before a rename and before the work a check authorizes (Check), each after
// the reads its decision rests on, so a link at the name, or on its way,
// repointed while a writer waited, while it held the turn or while one of
// those reads ran (a dotfiles restow, a home-manager switch) is seen. A name
// that opens another file than the one locked refuses the turn with a
// *NameMovedError, writing nothing, rather than have it decide on, compare or
// replace a file the name no longer opens. Every writer refuses it and none
// tries again on the file the name opens now: a CLI writer says to run it
// again, and serve's console says the file changed outside it
// (RuntimeConfig.UpdateChecked).
//
// Every save in the turn compares the file with the one the turn found, once
// its new file is staged and before each attempt at the rename (stillAsFound,
// atomicwrite.RenameWithRetryIf), and refuses with a *ChangedInTurnError when
// they differ, writing nothing and trying no rename after it: with the lock
// held only a writer that takes no turns (an edit, a bridge older than the
// lock) can change the file meanwhile, and without it any writer can. That
// narrows the window to the time between the turn's final check (the name
// still opens the file, and the file's bytes are as found) and the rename
// itself, and does not close it: no rename can be made conditional on the
// file it replaces.
func LockFile(path string) (*FileLock, error) {
	return lockFile(path, fsutil.TryLock, LockWait)
}

// lockFile is LockFile with the try and the wait as parameters, for its
// tests.
func lockFile(path string, try func(*os.File) error, wait time.Duration) (*FileLock, error) {
	dir, name, err := fsutil.ResolveParent(path)
	switch {
	case errors.Is(err, fsutil.ErrDanglingLink):
		return nil, &linkToNothingError{path: path, err: err}
	case err != nil:
		return nil, fmt.Errorf("find the directory %s is written in: %w", path, err)
	}
	l := &FileLock{path: path, dir: dir, target: filepath.Join(dir, name)}
	f, err := fsutil.OpenLockFileLike(dir, LockFileName(l.target), l.target)
	if err != nil {
		if refusal := lockInaccessible(path, filepath.Join(dir, LockFileName(l.target)), err); refusal != nil {
			return nil, refusal
		}
		return nil, linkIntoReadOnly(path, fmt.Errorf("open the lock beside %s: %w", path, err))
	}
	deadline := time.Now().Add(wait)
	waited, held := false, false
	var noLock error
	for {
		err := try(f)
		switch {
		case err == nil:
			l.f = f
		case errors.Is(err, fsutil.ErrLocked) || noLockToGive(err):
			if errors.Is(err, fsutil.ErrLocked) {
				held = true
				if !waited {
					waited = true
					noteLockWaited(l.target)
				}
			} else {
				noLock = err
			}
			if !time.Now().Before(deadline) {
				_ = f.Close()
				if !held {
					return nil, &NoLockManagerError{Path: path, Wait: wait, Err: noLock}
				}
				return nil, &BusyError{Path: path, Wait: wait}
			}
			time.Sleep(lockRetry)
			continue
		case fsutil.KeepsNoLocks(err):
			_ = f.Close()
			warnUnlocked(path, err)
			l.unheld = err
		default:
			_ = f.Close()
			return nil, fmt.Errorf("take the lock beside %s: %w", path, err)
		}
		if err := l.find(); err != nil {
			l.Unlock()
			return nil, err
		}
		// The name was resolved before the wait, and a link on its way can
		// have been repointed since, or while the read above ran: a turn
		// whose name now opens another file would have its writer decide on,
		// and replace, one the name no longer opens. Asked after the read,
		// so the writer's work runs only on a read the name still opens.
		if err := l.stillNamed(); err != nil {
			l.Unlock()
			return nil, err
		}
		noteTurnTaken(l.target)
		return l, nil
	}
}

// stillNamed answers nil while the config's name opens the file the turn
// locked, resolved again as LockFile resolved it, and a *NameMovedError once
// it opens another, or none (a link repointed to nothing): a save would
// replace a file the name no longer opens. A resolution that fails otherwise
// is an error too, since it cannot say the name is unmoved.
func (l *FileLock) stillNamed() error {
	dir, name, err := fsutil.ResolveParent(l.path)
	switch {
	case errors.Is(err, fsutil.ErrDanglingLink):
		return &NameMovedError{Path: l.path}
	case err != nil:
		return fmt.Errorf("resolve %s again in its turn: %w", l.path, err)
	case filepath.Join(dir, name) != l.target:
		return &NameMovedError{Path: l.path}
	}
	return nil
}

// readTurnFile is how a turn reads the config file, and ReadFile: through
// fsutil.ReadAsFile, so a named pipe there is refused rather than waited on.
// SetTurnReadForTest replaces it.
var readTurnFile = fsutil.ReadAsFile

// SetTurnReadForTest makes every read of a config file that a turn makes, and
// ReadFile, go through fn, and returns what puts the read before it back.
// Tests only, and process-global: a test that sets it does not call
// t.Parallel, and puts it back once every writer it started has returned.
func SetTurnReadForTest(fn func(path string) ([]byte, error)) (restore func()) {
	prev := readTurnFile
	readTurnFile = fn
	return func() { readTurnFile = prev }
}

// ReadFile reads the config file at path as a turn reads it: through
// fsutil.ReadAsFile, so anything there that is not a file is refused at once
// rather than waited on, and again, within atomicwrite's bounded schedule and
// ctx, while Windows answers that another process holds the file (a sharing
// violation or access denied: an indexer's or a virus scanner's handle on a
// file just renamed in), never on a file that is not there. A writer's own
// comparison in its turn (bind's SaveIf) reads through it, as the turn's
// comparison does.
func ReadFile(ctx context.Context, path string) ([]byte, error) {
	var data []byte
	err := atomicwrite.ReadWithRetryCtx(ctx, func() error {
		var err error
		data, err = readTurnFile(path)
		return err
	})
	return data, err
}

// TurnReadError is a turn's failure to read the config file it locked (find),
// told apart from its write's: the read's error, its words as they were.
type TurnReadError struct{ error }

func (e *TurnReadError) Unwrap() error { return e.error }

// find reads the config file as the turn finds it once it is taken
// (ReadFile).
func (l *FileLock) find() error {
	data, err := ReadFile(context.Background(), l.target)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		l.found, l.absent = nil, true
	case err != nil:
		return &TurnReadError{fmt.Errorf("read %s in its turn: %w", l.path, err)}
	default:
		l.found, l.absent = data, false
	}
	return nil
}

// stillAsFound answers nil while the file the turn locked is the one the
// turn found, or its own last write left, and a *ChangedInTurnError once it
// is not: other bytes, no file where there was one, or a file where there was
// none. A read that fails otherwise is an error too, since it cannot say the
// file is unchanged. It reads the file the turn locked, and says nothing of
// the config's name, which its callers resolve again once it has answered
// (stillNamed): a link repointed while it read is seen then.
func (l *FileLock) stillAsFound(ctx context.Context) error {
	now, err := ReadFile(ctx, l.target)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if l.absent {
			return nil
		}
	case err != nil:
		return fmt.Errorf("read %s again before replacing it: %w", l.path, err)
	case !l.absent && bytes.Equal(now, l.found):
		return nil
	}
	return &ChangedInTurnError{Path: l.path}
}

// Found is the config file's bytes as the turn found them once it was taken,
// or as its own last write in the turn left them, a copy, and whether there
// was a file: what a writer that saves in the turn decides on.
func (l *FileLock) Found() (data []byte, ok bool) {
	if l.absent {
		return nil, false
	}
	return append([]byte(nil), l.found...), true
}

// LoadFound is the config loaded from the bytes the turn found (Found), as
// Load loads the file at the turn's path, its relative paths against the
// directory Load takes from that name: what a writer that changes the config
// in its turn changes. A turn that found no file is an error wrapping
// fs.ErrNotExist, as Load's is.
func (l *FileLock) LoadFound() (*Config, error) {
	if l.absent {
		return nil, fmt.Errorf("read config %q: %w", l.path, &fs.PathError{Op: "open", Path: l.path, Err: fs.ErrNotExist})
	}
	return loadData(l.path, l.found)
}

// Check reads the file again, as the comparison before each rename attempt
// does (stillAsFound), then resolves the config's name again (stillNamed),
// and answers nil while that file is the one the turn found, or its own last
// write in the turn left, and the name still opens it, a *ChangedInTurnError
// once another writer has changed the file, a *NameMovedError once the name
// opens another file, and the read's error when it cannot be read: for a
// writer that is about to do something of its own a refused save would leave
// done (a console root change's library index change, a restore's first
// write), so that a change landing since the turn's read, or a link repointed
// since, during the read included, refuses it before that. Nothing it asks
// can stop a link repointed after it, during that work itself, which the save
// after it refuses.
func (l *FileLock) Check() error {
	if err := l.heldFor(); err != nil {
		return err
	}
	if err := l.stillAsFound(context.Background()); err != nil {
		return err
	}
	return l.stillNamed()
}

// write puts data in place as the config file in this turn: staged in the
// directory the file is written in, given the owner of the file it replaces,
// synced, and renamed onto the file only while it is still the one the turn
// found (stillAsFound), unchanged, when given, answers nil, and the config's
// name still opens it (stillNamed), asked in that order before every attempt
// at the rename, within saveWindow: the name last, once every read the save
// rests on has answered (unchanged's own included, as bind's reads the file
// through the name), so a link repointed while one of them ran is seen. A
// refusal of any ends the retries at once, and no rename is made once the
// window has ended, however late a comparison answered
// (atomicwrite.RenameWithRetryIf). Once it lands it is what the turn compares
// with.
func (l *FileLock) write(data []byte, unchanged func(context.Context) error) error {
	if err := l.heldFor(); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(l.dir, ".bridge-*.yaml")
	if err != nil {
		return linkIntoReadOnly(l.path, fmt.Errorf("temp file: %w", err))
	}
	tmpName := tmp.Name()
	defer func() {
		if tmpName != "" {
			_ = os.Remove(tmpName)
		}
	}()
	// Panic-safety FD close. Registered AFTER the Remove defer so it
	// runs first (LIFO) — Windows requires the FD closed before
	// Remove can unlink. See internal/auth/auth.go for the rationale
	// in detail; pattern repeats across every atomic-write helper.
	defer func() { _ = tmp.Close() }()
	// A `sudo bridge library add` beside a service install stages this
	// file as root; the service reads it at its next start.
	if err := fsutil.KeepOwner(tmp, l.target); err != nil {
		tmp.Close()
		return fmt.Errorf("keep the config's owner: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("write tmp: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("sync tmp: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close tmp: %w", err)
	}
	noteSaveStaged(l.target)
	ctx, cancel := context.WithTimeout(context.Background(), saveWindow)
	defer cancel()
	var refused error
	err = atomicwrite.RenameWithRetryIf(ctx, tmpName, l.target, func() error {
		if refused = l.stillAsFound(ctx); refused == nil && unchanged != nil {
			refused = unchanged(ctx)
		}
		if refused == nil {
			refused = l.stillNamed()
		}
		return refused
	})
	switch {
	case refused != nil:
		return refused
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("save %s: its comparisons and its rename did not finish within %s, so nothing was written: try again: %w",
			l.path, saveWindow, err)
	case err != nil:
		return fmt.Errorf("rename: %w", err)
	}
	tmpName = "" // suppress defer cleanup
	l.found, l.absent = append([]byte(nil), data...), false
	return nil
}

// linkToNothingError is the refusal of a config file whose name is a symbolic
// link to no file (fsutil.ErrDanglingLink): a writer there would make a file
// where the link points, or put one in the link's place, and neither is its
// to choose. It names the link and what to do, and nothing else.
type linkToNothingError struct {
	path string
	err  error
}

func (e *linkToNothingError) Error() string {
	return fmt.Sprintf("%s is a symbolic link to a file that is not there, so no bridge command reads or writes it: "+
		"point the link at the config file, or put the config file where the link is", e.path)
}

// Unwrap is ErrDanglingLink, and the error that found it.
func (e *linkToNothingError) Unwrap() []error { return []error{fsutil.ErrDanglingLink, e.err} }

// CheckName is the refusal LockFile gives the config file at path for its
// name alone, a symbolic link to no file, with what to do, for a writer with
// more to write than the config that must refuse before it writes any of it
// (bridge init, which makes its data dir and TLS pair before it saves); nil
// for any other name, whatever else LockFile will say of it.
func CheckName(path string) error {
	if _, _, err := fsutil.ResolveParent(path); errors.Is(err, fsutil.ErrDanglingLink) {
		return &linkToNothingError{path: path, err: err}
	}
	return nil
}

// lockInaccessible is LockFile's refusal of the lock file at lock, beside the
// config file at path, whose open answered err: a *LockInaccessibleError where
// the open was refused for a permission and a regular file stands at lock (by
// os.Lstat, which follows no link), and nil otherwise, for the open's own
// words: no lock file there (in a directory this user cannot write, with what
// to do where the config's name is a link, linkIntoReadOnly), anything else at
// its name, or an Lstat that answers an error of its own.
func lockInaccessible(path, lock string, err error) error {
	if !errors.Is(err, fs.ErrPermission) {
		return nil
	}
	if info, lerr := os.Lstat(lock); lerr != nil || !info.Mode().IsRegular() {
		return nil
	}
	return &LockInaccessibleError{Path: path, Lock: lock, Err: err}
}

// linkIntoReadOnly is err, a failure to make the lock file or a save's staged
// file, with what to do added when the config's name is a symbolic link and
// the failure is a directory this user cannot write (a home-manager's link
// into a read-only store, a read-only mount): the lock and the save go beside
// the link's target, never beside the link.
func linkIntoReadOnly(path string, err error) error {
	if !errors.Is(err, fs.ErrPermission) && !errors.Is(err, syscall.EROFS) {
		return err
	}
	if info, lerr := os.Lstat(path); lerr != nil || info.Mode()&fs.ModeSymlink == 0 {
		return err
	}
	return fmt.Errorf("%w: %s is a symbolic link into a directory this user cannot write, where its lock and its saves go: "+
		"point the link at a writable copy of the config, or put the config file where the link is", err, path)
}

// SaveBytes writes data as the config file in this turn, as Save writes a
// config, and only over the file the turn found: for a restore, which puts a
// snapshot's copy of the file back as it is.
func (l *FileLock) SaveBytes(data []byte) error {
	return l.write(data, nil)
}

// Path is the config file this turn is at, as its writer named it.
func (l *FileLock) Path() string { return l.path }

// Unheld is why no lock is held for this turn, nil when it is: a filesystem
// that keeps no locks.
func (l *FileLock) Unheld() error { return l.unheld }

// Unlock gives the lock back. It unlocks before it closes: on Windows the
// release a close makes can lag, and the next writer would find it held.
// Calling it again does nothing.
func (l *FileLock) Unlock() {
	if l == nil || l.released {
		return
	}
	l.released = true
	if l.f != nil {
		_ = fsutil.Unlock(l.f)
		_ = l.f.Close()
	}
}

// heldFor answers nil when l is a turn a save may write under: one LockFile
// gave and Unlock has not given back.
func (l *FileLock) heldFor() error {
	switch {
	case l == nil:
		return errors.New("config: a save without the config file's lock")
	case l.released:
		return fmt.Errorf("config: a save of %s after its lock was given back", l.path)
	}
	return nil
}

// unlockedWarned is the config files a no-lock warning has been written for,
// so that it is written once per file and process (warnUnlocked).
var unlockedWarned sync.Map

// warnUnlocked says, once for path, that its writers take turns without the
// lock, and why.
func warnUnlocked(path string, err error) {
	if _, seen := unlockedWarned.LoadOrStore(path, true); seen {
		return
	}
	validateLogger.Warn("config: no lock can be taken beside the config file, so its writers do not take turns there",
		"path", path, "err", err)
}

// Edit is one read-modify-write of the config file at path in a turn of its
// lock: it takes the lock (LockFile), loads the file as the turn found it,
// and hands that copy to fn, which changes it and answers whether to save it;
// a save goes through Save under the same turn, so it writes only over the
// file the turn found. An error of fn's is returned as it is, and nothing is
// saved. Loading in the turn is the point: a copy read before the turn can be
// older than what another writer saved in between, and saving it would write
// over that writer's change. The three opt-outs are saved as the file holds
// them where fn left them as they loaded (KeepFiledSwitches): the load put
// this process's BRIDGE_* variables over the file, and a variable set in the
// shell that runs the command is no setting of the file's (backlog B761's
// round 3).
func Edit(path string, fn func(cfg *Config) (save bool, err error)) error {
	l, err := LockFile(path)
	if err != nil {
		return err
	}
	defer l.Unlock()
	cfg, err := l.LoadFound()
	if err != nil {
		return err
	}
	before := Clone(cfg)
	save, err := fn(cfg)
	if err != nil || !save {
		return err
	}
	found, _ := l.Found()
	cfg.KeepFiledSwitches(before, found)
	return cfg.Save(l)
}

// lockWaitedHooks holds, by turnKey, what LockWaitedForTest asked to be
// told: nothing in production.
var lockWaitedHooks sync.Map

// lockWaitedHook is one LockWaitedForTest's channel, closed once.
type lockWaitedHook struct {
	once sync.Once
	ch   chan struct{}
}

// LockWaitedForTest returns a channel that is closed the first time a writer
// of the config file at path finds the file's lock held and starts to wait
// for it, and what stops that. Tests only: it is how a test knows that a
// writer reached a turn another writer holds, rather than guessing how long
// the writer takes to get there. One hook per config file at a time.
func LockWaitedForTest(path string) (waited <-chan struct{}, stop func()) {
	key := turnKey(path)
	h := &lockWaitedHook{ch: make(chan struct{})}
	lockWaitedHooks.Store(key, h)
	return h.ch, func() { lockWaitedHooks.CompareAndDelete(key, h) }
}

// noteLockWaited closes the channel LockWaitedForTest handed out for key, if
// any.
func noteLockWaited(key string) {
	v, ok := lockWaitedHooks.Load(key)
	if !ok {
		return
	}
	h := v.(*lockWaitedHook)
	h.once.Do(func() { close(h.ch) })
}

// saveStagedHooks holds, by turnKey, what OnSaveStagedForTest asked a save
// to run: nothing in production.
var saveStagedHooks sync.Map

// OnSaveStagedForTest makes each save of the config file at path run fn once
// it has staged the new file, just before the rename that puts it in place,
// and returns what stops that. Tests only: it is the window a test lands
// another writer in there, which no writer that takes the lock can reach (an
// edit, or a bridge older than the lock, can). One hook per config file at a
// time.
func OnSaveStagedForTest(path string, fn func()) (stop func()) {
	key := turnKey(path)
	h := &fn
	saveStagedHooks.Store(key, h)
	return func() { saveStagedHooks.CompareAndDelete(key, h) }
}

// noteSaveStaged runs what OnSaveStagedForTest asked for key, if anything.
func noteSaveStaged(key string) {
	if v, ok := saveStagedHooks.Load(key); ok {
		(*v.(*func()))()
	}
}

// turnTakenHooks holds, by turnKey, what OnTurnTakenForTest asked a turn to
// run: nothing in production.
var turnTakenHooks sync.Map

// OnTurnTakenForTest makes each turn of the config file at path run fn once
// LockFile has taken it and read the file, before the turn's writer does
// anything in it, and returns what stops that. Tests only: it is the window
// between the turn's read and its writer's work (a console root change's
// library index change, a restore's first write), where a test lands a writer
// that takes no turns (an edit, or a bridge older than the lock). One hook per
// config file at a time.
func OnTurnTakenForTest(path string, fn func()) (stop func()) {
	key := turnKey(path)
	h := &fn
	turnTakenHooks.Store(key, h)
	return func() { turnTakenHooks.CompareAndDelete(key, h) }
}

// noteTurnTaken runs what OnTurnTakenForTest asked for key, if anything.
func noteTurnTaken(key string) {
	if v, ok := turnTakenHooks.Load(key); ok {
		(*v.(*func()))()
	}
}

// turnKey is the key the test hooks and a writer's turn agree on for the
// config file at path: the file the OS writes, as LockFile resolves it, so
// that a hook set through one name of the file hears a writer given another.
func turnKey(path string) string {
	if target, err := ResolveFile(path); err == nil {
		return target
	}
	return filepath.Clean(path)
}

// ResolveFile is the file a turn of the config at path locks, compares and
// replaces, as LockFile resolves the name (fsutil.ResolveParent: the
// directory the OS writes it in, a link at its last element followed). A
// name that is a link to no file is refused as LockFile refuses it.
func ResolveFile(path string) (string, error) {
	dir, name, err := fsutil.ResolveParent(path)
	switch {
	case errors.Is(err, fsutil.ErrDanglingLink):
		return "", &linkToNothingError{path: path, err: err}
	case err != nil:
		return "", err
	}
	return filepath.Join(dir, name), nil
}
