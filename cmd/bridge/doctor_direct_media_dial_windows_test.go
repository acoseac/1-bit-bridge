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

// dialDeniedFailures are the denials a dial of the metrics socket is read
// by on Windows, each wrapped as the dial wraps it: Winsock's WSAEACCES,
// which Go's errors.Is does not take for fs.ErrPermission, and Windows'
// ERROR_ACCESS_DENIED, which it does. They show how a wrapped errno is read,
// not which one a real denial of an AF_UNIX path gives: no source at hand
// names that.
var dialDeniedFailures = []dialFailure{
	{"a path this user may not reach (WSAEACCES)", "connect", windows.WSAEACCES, ""},
	{"a path this user may not reach (ERROR_ACCESS_DENIED)", "connect", windows.ERROR_ACCESS_DENIED, ""},
}

// dialAbsentFailures are the failures a dial of the metrics socket is read
// by on Windows as finding nothing that serves it: Winsock's
// WSAECONNREFUSED. No row stands for a path with no socket: no source at
// hand names the error Winsock gives an AF_UNIX connect there.
var dialAbsentFailures = []dialFailure{
	{"nothing listening", "connect", windows.WSAECONNREFUSED, ""},
}
