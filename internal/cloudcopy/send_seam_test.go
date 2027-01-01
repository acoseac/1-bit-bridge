package cloudcopy

import (
	"context"
	"crypto/tls"
	"io/fs"
	"net"
	"strings"
	"time"
)

// Tested is the batch with the tests' own limits: the certificates to trust,
// and what gives a request its time, nil for production's. A library has a name
// (libraryAddress), and the tests' own is found on this machine (Named).
func (b Batch) Tested(trust *tls.Config, within func(context.Context, time.Duration) (context.Context, context.CancelFunc)) Batch {
	b.limits = limits{trust: trust, within: within, dial: func(ctx context.Context, network, address string) (net.Conn, error) {
		if _, port, err := net.SplitHostPort(address); err == nil && address == net.JoinHostPort(testHost, port) {
			address = net.JoinHostPort("127.0.0.1", port)
		}
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}}
	return b
}

// testHost is the one name in the certificate of httptest's servers.
const testHost = "example.com"

// Named is the address of one of httptest's servers with a name for its number.
func Named(address string) string {
	return strings.Replace(address, "https://127.0.0.1:", "https://"+testHost+":", 1)
}

// ChangeTime is changeTime.
func ChangeTime(info fs.FileInfo) int64 { return changeTime(info) }

// Anew is anew.
func Anew(rec *SessionRecord) *SessionRecord { return anew(rec) }
