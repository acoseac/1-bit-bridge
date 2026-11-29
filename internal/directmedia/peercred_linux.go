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
	cred, err := peerCred(c)
	if err != nil {
		return 0, err
	}
	return int(cred.Uid), nil
}

// PeerPID is the process ID PeerUID's credentials name: bridge doctor asks
// it of the metrics socket, to tell its own bridge's listener from another.
func PeerPID(c *net.UnixConn) (int, error) {
	cred, err := peerCred(c)
	if err != nil {
		return 0, err
	}
	return int(cred.Pid), nil
}

func peerCred(c *net.UnixConn) (*syscall.Ucred, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return nil, err
	}
	var cred *syscall.Ucred
	var cerr error
	if err := raw.Control(func(fd uintptr) {
		cred, cerr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return nil, err
	}
	return cred, cerr
}
