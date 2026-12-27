//go:build !windows

package backup

import "syscall"

// fullErrnos are what a write answers where its volume, or its user's share of
// it, is full (DiskFull).
var fullErrnos = []syscall.Errno{syscall.ENOSPC, syscall.EDQUOT}
