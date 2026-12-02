//go:build windows

package main

import "golang.org/x/sys/windows"

// dialResourceFailures are the failures a dial of the metrics socket meets
// for want of a resource of this process or its host on Windows, as Winsock
// and Windows answer them, each with what the doctor's note says the dial
// lacked: never Go's syscall.EMFILE and its kin, which Go invents on Windows
// and nothing there returns.
var dialResourceFailures = []dialFailure{
	{"too many open sockets", "wsasocket", windows.WSAEMFILE, "socket handles"},
	{"too many open files", "wsasocket", windows.ERROR_TOO_MANY_OPEN_FILES, "socket handles"},
	{"no buffer space", "connect", windows.WSAENOBUFS, "memory or buffer space"},
	{"not enough memory", "wsasocket", windows.ERROR_NOT_ENOUGH_MEMORY, "memory or buffer space"},
	{"out of memory", "connect", windows.ERROR_OUTOFMEMORY, "memory or buffer space"},
}
