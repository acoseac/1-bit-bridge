//go:build unix

package fsutil

import (
	"os"
	"syscall"
)

// noWait is what openNoWait adds to an open by path, for OpenAsFileIn's.
const noWait = syscall.O_NONBLOCK | syscall.O_NOCTTY

// openDir opens name with O_DIRECTORY, which the kernel checks before it
// opens anything: what is not a directory is refused with ENOTDIR, a named
// pipe included, without waiting for a writer.
func openDir(name string) (*os.File, error) {
	return os.OpenFile(name, os.O_RDONLY|syscall.O_DIRECTORY, 0)
}

// OpenRoot is os.OpenRoot(dir), but refuses what is no directory with ENOTDIR
// before it opens anything, a named pipe included, which os.OpenRoot waits on: it
// opens dir/., which the root's Name says and an error does not.
func OpenRoot(dir string) (*os.Root, error) {
	if dir == "" { // whose /. is the filesystem's root
		return os.OpenRoot(dir)
	}
	r, err := os.OpenRoot(dir + "/.")
	if pe, ok := err.(*os.PathError); ok {
		pe.Path = dir
	}
	return r, err
}
