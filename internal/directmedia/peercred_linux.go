//go:build linux

package directmedia

import (
	"errors"
	"net"
	"syscall"
)

// peerCheck says this host reads a Unix socket's peer credentials.
const peerCheck = true

var errNoPeerCheck = errors.New("no socket configured")

// PeerUID is the UID of the process at the other end of c, as the kernel
// recorded it at the connection (SO_PEERCRED): on a connection the bridge
// made, the listener's; on one it accepted, the caller's. The signer's
// transport asks it before it sends a byte, and the metrics socket before
// it reads one (PR 3b).
func PeerUID(c *net.UnixConn) (int, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return 0, err
	}
	var cred *syscall.Ucred
	var cerr error
	if err := raw.Control(func(fd uintptr) {
		cred, cerr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return 0, err
	}
	if cerr != nil {
		return 0, cerr
	}
	return int(cred.Uid), nil
}
