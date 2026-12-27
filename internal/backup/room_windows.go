package backup

import (
	"syscall"

	"golang.org/x/sys/windows"
)

// fullErrnos are what a write answers where its volume is full (DiskFull).
var fullErrnos = []syscall.Errno{windows.ERROR_DISK_FULL, windows.ERROR_HANDLE_DISK_FULL}
