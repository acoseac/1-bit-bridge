package cloudcopy

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// digestPart is how much of a file is read for its digest between two pauses.
const digestPart = 1 << 20

// errChanged: the file is not the one the caller saw, or not any more.
var errChanged = errors.New("cloudcopy: the file has changed")

// Handle is a file open for reading, as an *os.File is.
type Handle interface {
	io.ReaderAt
	io.Closer
	Stat() (fs.FileInfo, error)
}

// OpenFunc opens one file at home by its name, anew each time it is asked. It
// has to open through fsutil.OpenAsFileIn, which waits at no named pipe: a
// plain open waits there until somebody writes to it, and the session with it.
// What it answers instead of a file comes back in the file's Result as it is,
// so the caller can tell a file that is gone from a whole disk that is.
type OpenFunc func() (Handle, error)

// BatchFile is one file to send.
type BatchFile struct {
	Name string // what the library is to call it: its path there
	// Seen is the file as the caller saw it: its size, its modification time
	// and which file it is (os.SameFile). It comes from an open file's Stat,
	// since on Windows an Lstat's is whichever file has the name when the two
	// are compared.
	Seen fs.FileInfo
	Open OpenFunc
}

// source is a file of the batch and what this run knows of it.
type source struct {
	BatchFile
	changed int64  // the system's change time at this run's first opening
	read    bool   // this run read the whole file, and its digest is the record's
	at      int64  // how much of it the library has
	failed  string // what the library's last commit failed it with
	told    bool   // its outcome is the word of the last commit, not found at home
	stands  bool   // its record has an outcome for it, and no commit of this run has failed it
	settled bool   // it has been counted in session.settled
	err     error  // why it could not be read
}

// open opens the file and holds it to what the caller saw, and to the change
// time (changeTime) of this run's first opening.
func (f *source) open(first bool) (Handle, error) {
	h, err := f.Open()
	if errors.Is(err, fsutil.ErrLockFileNotAFile) {
		return nil, errChanged // a folder, a pipe or a device has its name
	}
	if err != nil {
		return nil, err
	}
	now, err := h.Stat()
	if err == nil && first {
		f.changed = changeTime(now)
	}
	if err == nil && (f.Seen == nil || !now.Mode().IsRegular() || now.Size() != f.Seen.Size() ||
		!now.ModTime().Equal(f.Seen.ModTime()) || !os.SameFile(now, f.Seen) || changeTime(now) != f.changed) {
		err = errChanged
	}
	if err != nil {
		_ = h.Close()
		return nil, err
	}
	return h, nil
}

// look answers nil while the name still leads to the file the caller saw, and
// nobody has changed it. A handle opened earlier is of that same file, so the
// answer holds for it too.
func (f *source) look() error {
	h, err := f.open(false)
	if err != nil {
		return err
	}
	return h.Close()
}

// digest is the SHA-256 of the file in hex, from one reading of exactly its
// size and one byte more, which finds a file that has grown. It holds for the
// file the caller saw, unchanged before the reading and after it; what
// changeTime cannot tell apart, it cannot either.
func (f *source) digest(buf []byte, pace func() error) (string, error) {
	h, err := f.open(true)
	if err != nil {
		return "", err
	}
	defer h.Close()
	whole, size := sha256.New(), int64(0)
	for body := io.NewSectionReader(h, 0, f.Seen.Size()+1); ; {
		if err := pace(); err != nil {
			return "", err
		}
		n, err := io.ReadFull(body, buf)
		whole.Write(buf[:n])
		size += int64(n)
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			break
		}
		if err != nil {
			return "", err
		}
	}
	if size != f.Seen.Size() {
		return "", errChanged
	}
	return hex.EncodeToString(whole.Sum(nil)), f.look()
}
