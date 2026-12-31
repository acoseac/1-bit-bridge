package cloudcopy

import (
	"io/fs"
	"syscall"
)

// changeTime is the system's own time of a file's last change, in nanoseconds,
// 0 where info has none. A program can put the modification time back, not
// this one. FAT keeps the two alike, so an edit that puts the one back goes
// unseen there, as ctime_other.go says of the systems without it.
func changeTime(info fs.FileInfo) int64 {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return st.Ctim.Nano()
	}
	return 0
}
