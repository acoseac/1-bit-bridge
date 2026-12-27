//go:build !windows

package neterr

import "syscall"

// platformErrnos is empty here: outageErrnos has this platform's own values.
var platformErrnos []syscall.Errno
