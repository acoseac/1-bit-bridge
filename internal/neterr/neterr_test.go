package neterr

import (
	"context"
	"errors"
	"io"
	"net"
	"net/url"
	"os"
	"syscall"
	"testing"
)

// outageCase is one error and whether it shows an outage.
type outageCase struct {
	name string
	err  error
	want bool
}

// checkOutages asks IsOutage about each error as it is, and as http.Client
// returns it for a connection that failed with it: in a *net.OpError in a
// *url.Error, an errno in an *os.SyscallError first.
func checkOutages(t *testing.T, cases []outageCase) {
	t.Helper()
	for _, c := range cases {
		inner := c.err
		if errno, ok := c.err.(syscall.Errno); ok {
			inner = os.NewSyscallError("connect", errno)
		}
		wrapped := &url.Error{Op: "Get", URL: "https://musicbrainz.org/", Err: &net.OpError{Op: "dial", Net: "tcp", Err: inner}}
		t.Run(c.name, func(t *testing.T) {
			if got := IsOutage(c.err); got != c.want {
				t.Errorf("bare: IsOutage(%v) = %v, want %v", c.err, got, c.want)
			}
			if got := IsOutage(wrapped); got != c.want {
				t.Errorf("wrapped: IsOutage(%v) = %v, want %v", wrapped, got, c.want)
			}
		})
	}
}

func TestIsOutage(t *testing.T) {
	checkOutages(t, []outageCase{
		{"ECONNRESET", syscall.ECONNRESET, true},
		{"ECONNABORTED", syscall.ECONNABORTED, true},
		{"EPIPE", syscall.EPIPE, true},
		{"ETIMEDOUT", syscall.ETIMEDOUT, true},
		{"ECONNREFUSED", syscall.ECONNREFUSED, true},
		{"ENETUNREACH", syscall.ENETUNREACH, true},
		{"EHOSTUNREACH", syscall.EHOSTUNREACH, true},
		{"ENETDOWN", syscall.ENETDOWN, true},
		{"EHOSTDOWN", syscall.EHOSTDOWN, true},
		{"ENETRESET", syscall.ENETRESET, true},

		{"timeout", os.ErrDeadlineExceeded, true}, // a net.Error whose Timeout is true
		{"passed deadline", context.DeadlineExceeded, true},

		{"no such host", &net.DNSError{Err: "no such host", Name: "musicbrainz.org", IsNotFound: true}, true},
		{"resolver failure", &net.DNSError{Err: "server misbehaving", Name: "musicbrainz.org"}, true},
		{"resolver timeout", &net.DNSError{Err: "i/o timeout", Name: "musicbrainz.org", IsTimeout: true}, true},

		{"cancel", context.Canceled, false},
		{"cancelled lookup", &net.DNSError{Err: "operation was canceled", Name: "musicbrainz.org", UnwrapErr: context.Canceled}, false},
		{"EACCES", syscall.EACCES, false},
		{"plain error", errors.New("connection refused"), false},
		{"nil *net.DNSError", (*net.DNSError)(nil), false},
	})
	if IsOutage(nil) {
		t.Error("IsOutage(nil) = true, want false")
	}
}

// TestAConnectionResetByTheOtherEndIsAnOutage takes its error from a real
// connection, so on Windows it holds the number the system gave it.
func TestAConnectionResetByTheOtherEndIsAnOutage(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		_, _ = io.ReadFull(c, make([]byte, 1)) // the client has connected
		_ = c.(*net.TCPConn).SetLinger(0)      // so that Close resets
		_ = c.Close()
	}()
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if _, err := c.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Read(make([]byte, 1)); !IsOutage(err) {
		t.Errorf("IsOutage(%v) = false for a connection the other end reset", err)
	}
}
