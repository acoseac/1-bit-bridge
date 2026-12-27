//go:build !windows

package backup_test

import "syscall"

// volumeFull is what a write answers where its volume, or its user's part of
// it, has no room, spelled out here and not taken from the package's table.
var volumeFull = []syscall.Errno{syscall.ENOSPC, syscall.EDQUOT}
