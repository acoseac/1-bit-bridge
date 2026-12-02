//go:build windows

package main

import (
	"errors"

	"golang.org/x/sys/windows"
)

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
