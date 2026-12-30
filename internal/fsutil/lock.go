package fsutil

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// ErrLocked is TryLock's answer when another open of the file holds its
// lock: an open in another process, or another *os.File in this one.
var ErrLocked = errors.New("locked by another open of the file")

// TryLock takes an exclusive lock on f without waiting for it. It answers
// nil once f holds the lock, an error wrapping ErrLocked when another open
// of the file holds it, and any other error when no lock could be taken: a
// filesystem that keeps none (some NFS and SMB mounts answer ENOLCK or
// EOPNOTSUPP), a platform this package has no lock for
// (errors.ErrUnsupported), both of which KeepsNoLocks reads, or a failure
// that says nothing about locks being kept (an I/O error, a descriptor the
// call refuses).
//
// The lock belongs to the OPEN FILE, not to the process: another *os.File
// of the same file, opened in this process, is refused like one opened in
// another. That is flock on unix and LockFileEx on Windows, never fcntl's
// record locks, which every open in one process shares and closing any of
// them releases. Unlock or Close releases it, and so does the process's
// exit however it exits, a SIGKILL included: the kernel drops the lock with
// the last descriptor, so it cannot go stale the way a lock FILE does (one
// whose presence is the lock, left behind by a crash). The file itself can
// stay; only the lock on it means anything.
//
// Advisory on unix (only another TryLock is refused); on Windows the
// locked range also refuses another handle's reads and writes, which is
// why the file it is taken on should be one nothing reads.
//
// A nil f is os.ErrInvalid, as os.File's own methods answer it.
func TryLock(f *os.File) error {
	if f == nil {
		return &os.PathError{Op: "lock", Err: os.ErrInvalid}
	}
	return tryLock(f)
}

// TryLockShared takes a shared lock on f without waiting for it: what a
// question of whether another open holds the file's lock EXCLUSIVELY asks,
// since it answers ErrLocked where an exclusive hold (TryLock's) is there and
// nil beside any number of other shared holds, so two questions asked at once
// never answer each other (backlog B660's fourth round: an exclusive try
// asked as the question took another question's hold for the holder's).
// flock's LOCK_SH on unix, and on Windows LockFileEx without
// LOCKFILE_EXCLUSIVE_LOCK over the range TryLock locks, every byte, which an
// exclusive lock of that range refuses and a shared one does not. Its other
// answers, its release (Unlock) and its scope (the open file) are TryLock's.
func TryLockShared(f *os.File) error {
	if f == nil {
		return &os.PathError{Op: "lock", Err: os.ErrInvalid}
	}
	return tryLockShared(f)
}

// KeepsNoLocks reports whether err, what TryLock answered, says no lock can
// be taken on that file at all: its filesystem keeps none (ENOLCK, EOPNOTSUPP
// or ENOTSUP from flock; ERROR_NOT_SUPPORTED or ERROR_INVALID_FUNCTION from
// LockFileEx), or the platform has none (errors.ErrUnsupported). Any other
// failure is not that answer: a caller that goes on without a lock where the
// filesystem keeps none still refuses there. ENOLCK is weaker evidence than
// the rest: Linux also answers it when the kernel cannot allocate a lock
// record, on a filesystem that keeps locks and while another open holds one,
// so a caller that must never go on beside a holder asks for it apart before
// it asks this (NoLockToGive: the config file's lock, internal/config's
// noLockToGive), or asks DefinitelyKeepsNoLocks instead (the store's lifetime
// lock).
func KeepsNoLocks(err error) bool {
	return err != nil && keepsNoLocks(err)
}

// NoLockToGive reports whether err, what TryLock or TryLockShared answered,
// is flock's ENOLCK: no lock to give. An NFS mount whose lock manager is not
// running answers it, and so does a Linux kernel that cannot allocate a lock
// record, on any filesystem, while another open holds the lock. So it never
// says the filesystem keeps no locks. False on Windows, whose LockFileEx has
// no such answer. The one reading of it: the config file's lock asks it
// (internal/config's noLockToGive), and DefinitelyKeepsNoLocks leaves it out.
func NoLockToGive(err error) bool {
	return err != nil && noLockToGive(err)
}

// DefinitelyKeepsNoLocks reports whether err, what TryLock or TryLockShared
// answered, is a definitive answer that no lock can be taken on that file:
// KeepsNoLocks' answers less ENOLCK (NoLockToGive), which Linux also gives
// beside a holder. That is the filesystem's answer for the mount, the same
// for every process, so a caller that goes on without a lock on it can never
// stand beside another process's hold, where one that went on after ENOLCK
// could (backlog B653 PR 2a: the store's lifetime lock goes on only on this
// answer, and refuses on every other failure).
func DefinitelyKeepsNoLocks(err error) bool {
	return KeepsNoLocks(err) && !NoLockToGive(err)
}

// Unlock releases the lock TryLock took on f. Closing f releases it too,
// but on Windows the release on a close may lag ("depends upon available
// system resources", LockFileEx's documentation), so a holder that means to
// hand the lock on at once unlocks before it closes. A nil f is
// os.ErrInvalid.
func Unlock(f *os.File) error {
	if f == nil {
		return &os.PathError{Op: "unlock", Err: os.ErrInvalid}
	}
	return unlock(f)
}

// lockRetry is how often WaitLock asks again for a lock another open holds.
const lockRetry = 10 * time.Millisecond

// WaitLock asks try for f's lock until it answers something other than
// ErrLocked or wait has passed, and returns try's last answer as it is: nil
// with the lock held, an error wrapping ErrLocked where another open held it
// all along, and at once whatever else it answers, which the caller reads
// (KeepsNoLocks). try is TryLock, but in a test; waiting, where it is not nil,
// is called once, as the lock is first found held.
//
// The wait alone is shared, by the two credential files more than one process
// writes (internal/adminauth's store and internal/auth's upload tokens). What
// a write does without the lock is each one's own: the first goes on where the
// storage keeps none, the second writes nothing.
func WaitLock(f *os.File, wait time.Duration, try func(*os.File) error, waiting func()) error {
	deadline := time.Now().Add(wait)
	for first := true; ; first = false {
		err := try(f)
		if !errors.Is(err, ErrLocked) {
			return err
		}
		if first && waiting != nil {
			waiting()
		}
		if !time.Now().Before(deadline) {
			return err
		}
		time.Sleep(lockRetry)
	}
}

// lockFileOpenTries is how many times OpenLockFile asks for its file.
const lockFileOpenTries = 3

// OpenLockFile opens the file name in dir for TryLock, creating it when it
// is missing: the open serve's data-dir lock and the store's migration lock
// share. The caller closes the file, after Unlock.
//
// Run as root over an install another user owns, the file takes dir's
// owner (Precreate), as every other file written there does: left root's,
// the service user could not open it again. Through dir's os.Root, so a
// lock file that is a link leading out of dir is refused rather than
// followed: a process run as root would otherwise create, or lock, whatever
// file the link names. Open for writing though nothing is written: on a
// Linux NFS mount flock is carried out as a POSIX record lock, whose
// exclusive form wants a descriptor open for writing.
//
// A create that loses a race with another opener's create is asked again.
// On macOS 27 an openat(2) with O_CREAT that loses that race answers ENOENT
// rather than opening the file the winner made (measured 2026-10-14 on
// 27.0.1: 596 of 900 opens by three concurrent openers of one new name,
// with or without O_NOFOLLOW; open(2) on the whole path never did, and
// every retry opened the file). Two serves started at once on a fresh data
// dir both went on unlocked, and so did the losing openers of the
// migration lock (backlog B185). A loser loses only to the one create:
// with 3, 8 and 16 concurrent openers, 300 rounds each, every one opened
// the file by its second attempt.
func OpenLockFile(dir, name string) (*os.File, error) {
	return OpenLockFileLike(dir, name, filepath.Join(dir, name))
}

// OpenLockFileLike is OpenLockFile whose file, when this process creates it
// as root, takes the owner a file staged for like would (KeepOwner): the
// owner of the entry at like, or of like's directory while there is none. A
// lock that every writer of one file takes is opened that way, so that it
// belongs to whoever owns that file (bridge.yaml's lock, beside a config the
// service user owns in a directory root owns), and its 0600 lets that owner
// open it. A lock file already there is opened as it is.
func OpenLockFileLike(dir, name, like string) (*os.File, error) {
	path := filepath.Join(dir, name)
	if err := Precreate(path, 0o600, like); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close() // the file stays open: it does not belong to the root
	for try := 1; ; try++ {
		f, err := root.OpenFile(name, os.O_RDWR|os.O_CREATE, 0o600)
		if err == nil || !errors.Is(err, fs.ErrNotExist) || try == lockFileOpenTries {
			return f, err
		}
	}
}

// controlFD runs fn on f's descriptor and wraps what it answers in an
// *os.PathError naming op and f. Through SyscallConn rather than Fd, which
// on unix also puts the descriptor in blocking mode.
func controlFD(f *os.File, op string, fn func(fd uintptr) error) error {
	rc, err := f.SyscallConn()
	if err != nil {
		return &os.PathError{Op: op, Path: f.Name(), Err: err}
	}
	var opErr error
	if err := rc.Control(func(fd uintptr) { opErr = fn(fd) }); err != nil {
		return &os.PathError{Op: op, Path: f.Name(), Err: err}
	}
	if opErr != nil {
		return &os.PathError{Op: op, Path: f.Name(), Err: opErr}
	}
	return nil
}
