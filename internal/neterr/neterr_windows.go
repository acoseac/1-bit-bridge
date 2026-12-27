//go:build windows

package neterr

import (
	"syscall"

	"golang.org/x/sys/windows"
)

// platformErrnos are what a failed connection returns on Windows, where Go
// passes the system's own number on: Winsock's values for the errors of
// outageErrnos, and ERROR_NETNAME_DELETED, which an open connection returns
// when it is torn down (Go's poller names it beside WSAECONNRESET, in
// internal/poll/fd_windows.go). WSAEACCES is left out as EACCES is.
var platformErrnos = []syscall.Errno{
	windows.WSAECONNRESET,
	windows.WSAECONNABORTED,
	windows.WSAETIMEDOUT,
	windows.WSAECONNREFUSED,
	windows.WSAENETUNREACH,
	windows.WSAEHOSTUNREACH,
	windows.WSAENETDOWN,
	windows.WSAENETRESET,
	windows.WSAEHOSTDOWN,
	windows.ERROR_NETNAME_DELETED,
}
