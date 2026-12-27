// Package neterr says whether an error from a network call shows an outage:
// nothing answered, so the error says nothing about what was asked. The lookup
// clients ask it before they take a failure for an answer (backlog B1826). It
// knows nothing of HTTP: a response is an answer whatever its status, and each
// client judges its own.
package neterr

import (
	"context"
	"errors"
	"net"
	"slices"
	"syscall"
)

// outageErrnos are the connection errors that show an outage: the other end
// dropped, reset or refused the connection (a restart), or this machine has no
// way to it (no network yet, a route or an interface that went away). A refused
// permission, EACCES, is a rule of this machine's, a firewall's, and is none.
//
// On Windows these constants are numbers Go made up, and no failed connection
// returns one of them: platformErrnos has what Windows returns.
var outageErrnos = []syscall.Errno{
	syscall.ECONNRESET,
	syscall.ECONNABORTED,
	syscall.EPIPE,
	syscall.ETIMEDOUT,
	syscall.ECONNREFUSED,
	syscall.ENETUNREACH,
	syscall.EHOSTUNREACH,
	syscall.ENETDOWN,
	syscall.EHOSTDOWN,
	syscall.ENETRESET,
}

// IsOutage reports whether err shows an outage: a timeout, a passed deadline
// included, a name that did not resolve, or a connection error of the two
// lists.
//
// "No such host" is one too. It is the answer for a name that is gone, but the
// resolver of a machine with no network can give it as well: Go sets
// net.DNSError's IsNotFound for EAI_NONAME and for WSAHOST_NOT_FOUND, whatever
// the resolver's reason was, so a caller cannot tell the two apart. Taken for
// an answer, an outage would be remembered as one.
//
// A cancel is never an outage. It is looked for before the name lookup is,
// since Go wraps a cancelled lookup in a *net.DNSError.
func IsOutage(err error) bool {
	if HasNilDNSError(err) || errors.Is(err, context.Canceled) {
		return false
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return true
	}
	is := func(errno syscall.Errno) bool { return errors.Is(err, errno) }
	return slices.ContainsFunc(outageErrnos, is) || slices.ContainsFunc(platformErrnos, is)
}

// HasNilDNSError reports whether the first *net.DNSError in err's chain is a
// nil one, which says nothing about the network and is no outage. A caller asks
// it before its own first errors.Is, which would call Unwrap on it and panic,
// as Timeout does; errors.As stops there and calls neither.
func HasNilDNSError(err error) bool {
	var dnsErr *net.DNSError
	return errors.As(err, &dnsErr) && dnsErr == nil
}
