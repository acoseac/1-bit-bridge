package cloudcopy

import (
	"io/fs"
	"syscall"
)

// changeTime is the system's own time of a file's last change, in nanoseconds,
// 0 where info has none. A program can put the modification time back, not
// this one; ctime_other.go says what goes unseen without it.
func changeTime(info fs.FileInfo) int64 {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return st.Ctimespec.Nano()
	}
	return 0
}
