//go:build !linux

package directmedia

import (
	"errors"
	"net"
)

// peerCheck says this host reads no Unix socket's peer credentials: the
// signer's transport and the metrics socket cannot run here (the plan's
// §4.9).
const peerCheck = false

var errNoPeerCheck = errors.New("this host reads no peer credentials")

// PeerUID answers errNoPeerCheck: only Linux reads a peer's credentials.
func PeerUID(*net.UnixConn) (int, error) { return 0, errNoPeerCheck }

// PeerPID answers errNoPeerCheck: only Linux reads a peer's credentials.
func PeerPID(*net.UnixConn) (int, error) { return 0, errNoPeerCheck }
