//go:build !linux && !darwin

package cloudcopy

import "io/fs"

// changeTime is 0: here the system says nothing of its own about a file's last
// change that this bridge reads. A program that writes to a file in place,
// keeps its size and puts its modification time back, as tag editors can,
// therefore goes unseen while the file is read and sent. The library is no
// help with that: it recognises its own copy by size and modification time.
func changeTime(fs.FileInfo) int64 { return 0 }
