//go:build windows

package main

import (
	"errors"
	"io/fs"

	"golang.org/x/sys/windows"
)

// dialDenied reports whether a dial of the metrics socket that failed with
// err was denied this user's reach of its path: fs.ErrPermission, which
// Windows' ERROR_ACCESS_DENIED is, or Winsock's WSAEACCES, which Go's
// errors.Is does not take for fs.ErrPermission.
func dialDenied(err error) bool {
	return errors.Is(err, fs.ErrPermission) || errors.Is(err, windows.WSAEACCES)
}

// dialLacked is what a dial of the metrics socket that failed with err
// lacked in this process or its host, by the errors Winsock and Windows
// answer for it: socket handles (WSAEMFILE, ERROR_TOO_MANY_OPEN_FILES) or
// memory or buffer space (WSAENOBUFS, ERROR_NOT_ENOUGH_MEMORY,
// ERROR_OUTOFMEMORY); "" for any other failure. Never syscall.EMFILE and its
// kin, which Go invents on Windows and nothing there returns.
func dialLacked(err error) string {
	switch {
	case errors.Is(err, windows.WSAEMFILE), errors.Is(err, windows.ERROR_TOO_MANY_OPEN_FILES):
		return "socket handles"
	case errors.Is(err, windows.WSAENOBUFS), errors.Is(err, windows.ERROR_NOT_ENOUGH_MEMORY),
		errors.Is(err, windows.ERROR_OUTOFMEMORY):
		return "memory or buffer space"
	}
	return ""
}
