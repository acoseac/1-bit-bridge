//go:build !windows

package manifest

import (
	"os"
	"syscall"
)

// linkCount is the number of links to the regular file at path, read by an
// Lstat, which follows no link there; 0 for any other entry.
func linkCount(path string) (uint64, error) {
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return 0, err
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Nlink), nil
	}
	return 1, nil
}
