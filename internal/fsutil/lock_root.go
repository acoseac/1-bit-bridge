package fsutil

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
)

// OpenLockFileIn is OpenLockFile through r, a root its caller keeps open, so
// the file is made and opened in the directory r holds whatever its path
// names meanwhile (backlog B1167); run as root, a missing file is prepared as
// precreateIn says. A file there is opened as it is, one made is 0600, and a
// create that loses OpenLockFile's race is asked again.
func OpenLockFileIn(r *os.Root, name string) (*os.File, error) {
	if err := precreateIn(r, name); err != nil {
		return nil, err
	}
	for try := 1; ; try++ {
		f, err := rootOpenFile(r, name, os.O_RDWR|os.O_CREATE, 0o600)
		if err == nil || !errors.Is(err, fs.ErrNotExist) || try == lockFileOpenTries {
			return f, err
		}
	}
}

// rootOpenFile is OpenLockFileIn's open (SetRootOpenFileForTest).
var rootOpenFile = func(r *os.Root, name string, flag int, perm os.FileMode) (*os.File, error) {
	return r.OpenFile(name, flag, perm)
}

// SetRootOpenFileForTest replaces OpenLockFileIn's open, returning what puts
// it back. Tests only, never beside another OpenLockFileIn.
func SetRootOpenFileForTest(fn func(r *os.Root, name string, flag int, perm os.FileMode) (*os.File, error)) (restore func()) {
	prev := rootOpenFile
	rootOpenFile = fn
	return func() { rootOpenFile = prev }
}

// ReadRegularIn reads at most max bytes of name in r only where it is a
// regular file there, by Lstat and by the opened file's Stat: a link is
// refused, never followed, and a named pipe is opened without waiting for a
// writer (openNoWaitFlag) and refused.
func ReadRegularIn(r *os.Root, name string, max int64) ([]byte, error) {
	if fi, err := r.Lstat(name); err != nil {
		return nil, err
	} else if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", name)
	}
	f, err := r.OpenFile(name, os.O_RDONLY|openNoWaitFlag, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", name)
	}
	return io.ReadAll(io.LimitReader(f, max))
}
