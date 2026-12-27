//go:build windows

package neterr

import (
	"testing"

	"golang.org/x/sys/windows"
)

// TestIsOutageKnowsWindowsOwnNumbers: Winsock's values, which are none of
// syscall's constants.
func TestIsOutageKnowsWindowsOwnNumbers(t *testing.T) {
	checkOutages(t, []outageCase{
		{"WSAECONNRESET", windows.WSAECONNRESET, true},
		{"WSAECONNABORTED", windows.WSAECONNABORTED, true},
		{"WSAETIMEDOUT", windows.WSAETIMEDOUT, true},
		{"WSAECONNREFUSED", windows.WSAECONNREFUSED, true},
		{"WSAENETUNREACH", windows.WSAENETUNREACH, true},
		{"WSAEHOSTUNREACH", windows.WSAEHOSTUNREACH, true},
		{"WSAENETDOWN", windows.WSAENETDOWN, true},
		{"WSAENETRESET", windows.WSAENETRESET, true},
		{"WSAEHOSTDOWN", windows.WSAEHOSTDOWN, true},
		{"ERROR_NETNAME_DELETED", windows.ERROR_NETNAME_DELETED, true},
		{"WSAEACCES", windows.WSAEACCES, false},
	})
}
