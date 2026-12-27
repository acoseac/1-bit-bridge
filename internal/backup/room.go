package backup

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/acoseac/1-bit-bridge/internal/ctxerr"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// Room is what a pass did to make room for its snapshot once the capture had
// found the disk that holds the backups full (CaptureMakingRoom), apart from
// the prune after a kept snapshot; the zero Room where none was called for.
type Room struct {
	// Full is the first capture's error, which called for room.
	Full error
	// Prune is what the prune that made room did, its sweep's error included,
	// and PruneErr its keep-policy's error, as PruneContext answers them.
	Prune    PruneResult
	PruneErr error
	// Retried says that the capture was then tried once more.
	Retried bool
}

// CaptureMakingRoom is CaptureSnapshot on a disk that may have no room left
// for one more snapshot, each of which holds a full copy of the database. A
// pass prunes once its snapshot is kept, so a capture that failed for want of
// space freed none, and neither did any pass after it (backlog B1811). Here
// such a failure (DiskFull), its own folder gone and ctx live, runs one prune
// and, where that is known to have removed something, the capture once more;
// never a third, nor a second prune of this kind. A first backup whose volume
// has no room for the backups folder itself finds nothing to remove, and is
// not tried again. Every snapshot the bridge takes is taken here
// (SnapshotAndVerify, the console's create).
//
// The prune is PruneContext's own, with its lock, its sweep and all that
// recovery needs, by keep as it answers when the prune starts, and one lower
// where that is two or more (pruneKeepPolicy): what the prune after a kept
// snapshot removes goes a moment earlier. So a pass that fails every time
// stops at that number, however often it runs.
//
// The error is what ended the pass: the second capture's where one ran, ctx's
// where a stop came before it, else the first capture's. Room says what was
// done beside each.
func CaptureMakingRoom(ctx context.Context, src Sources, keep func() int) (*Capture, Room, error) {
	c, err := CaptureSnapshot(ctx, src)
	var left *leftBehindError
	if !DiskFull(err) || errors.As(err, &left) || ctx.Err() != nil {
		return c, Room{}, err
	}
	room := Room{Full: err}
	room.Prune, room.PruneErr = pruneContext(ctx, filepath.Join(src.DataDir, BackupsDirName), keepNow(keep), true)
	if stop := ctx.Err(); stop != nil {
		// The stop is the pass's error, and no failure of the prune's.
		room.PruneErr = ctxerr.WithoutCancellation(ctx, room.PruneErr)
		room.Prune.ReapErr = ctxerr.WithoutCancellation(ctx, room.Prune.ReapErr)
		return nil, room, stop
	}
	if room.Prune.Deleted == 0 && room.Prune.Reaped == 0 {
		return nil, room, err
	}
	room.Retried = true
	c, err = CaptureSnapshot(ctx, src)
	return c, room, err
}

// keepNow is the retention keep answers now, as a prune starts; nil is 0,
// retain everything.
func keepNow(keep func() int) int {
	if keep == nil {
		return 0
	}
	return keep()
}

// DiskFull reports whether err is a capture's, met making the backups folder,
// its snapshot's own in it or a file in that one (snapshotWriteError) because
// the volume that holds them is full, told by SQLite's code or the platform's
// errno, never by their words. One case is left alone: a user's quota that
// SQLite's own write meets, which SQLite answers as a plain write error
// (SQLITE_IOERR_WRITE), as it does a broken disk's, for which no backup may go.
func DiskFull(err error) bool {
	var w *snapshotWriteError
	if !errors.As(err, &w) {
		return false
	}
	var se *sqlite.Error
	if errors.As(w.err, &se) && se.Code()&0xff == sqlite3.SQLITE_FULL {
		return true
	}
	return slices.ContainsFunc(fullErrnos, func(full syscall.Errno) bool { return errors.Is(w.err, full) })
}

// snapshotWriteError marks a failure a capture met making the backups folder,
// its snapshot's own in it or a file in that one (snapshotStep), and reads as
// that failure. Only these can say that the disk that holds the backups is
// full: the live files, the store's lock and the player's identity may lie on
// another, where a prune frees nothing.
type snapshotWriteError struct{ err error }

func (e *snapshotWriteError) Error() string { return e.err.Error() }
func (e *snapshotWriteError) Unwrap() error { return e.err }

// leftBehindError says, beside the failure that ended a capture, that its own
// folder could not be removed. It unwraps to nothing, so that what the pass
// failed for is read from that failure alone.
type leftBehindError struct{ err error }

func (e *leftBehindError) Error() string {
	return "its own folder could not be removed: " + e.err.Error()
}

// sourceReads is a live file as a capture copies it into its snapshot, keeping
// the error a read of it answers: that one is the live file's volume's, never
// the snapshot's.
type sourceReads struct {
	r   io.Reader
	err error
}

func (s *sourceReads) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if err != nil && err != io.EOF {
		s.err = err
	}
	return n, err
}
