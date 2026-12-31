package upload

import "golang.org/x/sys/windows"

// fullErrnos are what a write answers where its disk is full.
var fullErrnos = []error{windows.ERROR_DISK_FULL, windows.ERROR_HANDLE_DISK_FULL}
