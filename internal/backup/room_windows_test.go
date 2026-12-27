//go:build windows

package backup_test

import (
	"syscall"

	"golang.org/x/sys/windows"
)

// volumeFull is what a write answers where its volume has no room, spelled
// out here and not taken from the package's table.
var volumeFull = []syscall.Errno{windows.ERROR_DISK_FULL, windows.ERROR_HANDLE_DISK_FULL}
