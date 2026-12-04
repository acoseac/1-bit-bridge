package lantest

import (
	"io"
	"net"
	"net/netip"
	"testing"
	"time"
)

// TestEachAcceptReadsItsOwnDialsSource: a source travels in its own connection (B1135).
func TestEachAcceptReadsItsOwnDialsSource(t *testing.T) {
	phone, other := netip.MustParseAddr("192.168.1.50"), netip.MustParseAddr("10.0.0.9")
	read := func(t *testing.T, a net.Conn, wait time.Duration, want netip.Addr, found bool) {
		t.Helper()
		if src, ok := ReadSource(a, wait); src != want || ok != found {
			t.Errorf("read %v, %v, want %v, %v", src, ok, want, found)
		}
	}
	t.Run("an IPv4 and an IPv6 source on two connections with the same ends", func(t *testing.T) {
		cl, sv := net.TCPAddrFromAddrPort(netip.MustParseAddrPort("127.0.0.1:46884")), net.TCPAddrFromAddrPort(netip.MustParseAddrPort("127.0.0.1:35152"))
		froms, accepted := []netip.Addr{phone, netip.MustParseAddr("fd00::50")}, []net.Conn{}
		for _, from := range froms {
			d, a := net.Pipe()
			go WriteSource(&conn{Conn: d, local: cl, remote: sv}, from)
			accepted = append(accepted, &conn{Conn: a, local: sv, remote: cl})
		}
		read(t, accepted[1], sourceWait, froms[1], true)
		read(t, accepted[0], sourceWait, froms[0], true)
	})
	t.Run("no header is no source", func(t *testing.T) {
		_, a := net.Pipe()
		read(t, a, time.Millisecond, netip.Addr{}, false)
	})
	t.Run("a header with another marker is no source", func(t *testing.T) {
		d, a := net.Pipe()
		go d.Write(append([]byte("X"+marker[1:]), 4, 192, 168, 1, 50))
		read(t, a, sourceWait, netip.Addr{}, false)
		_ = a.Close()
	})
	t.Run("the bytes after the header are the reader's", func(t *testing.T) {
		d, a := net.Pipe()
		go func() { _, _ = WriteSource(d, other); _, _ = d.Write([]byte("GET /")); _ = d.Close() }()
		read(t, a, sourceWait, other, true)
		if rest, err := io.ReadAll(a); string(rest) != "GET /" || err != nil {
			t.Errorf("after the header the reader read %q, %v", rest, err)
		}
	})
	t.Run("two listeners of a box, the second accepted first", func(t *testing.T) {
		b, froms, ls := New(t), []netip.Addr{phone, other}, make([]net.Listener, 2)
		for i := range froms {
			l, _, err := b.Listen(t.Context(), netip.AddrPortFrom(netip.AddrFrom4([4]byte{192, 168, 1, byte(20 + i)}), 0), Address("192.168.1.20/24", "eth0", 2))
			if err != nil {
				t.Fatal(err)
			}
			c, err := b.Dial(l.Addr().(*net.TCPAddr).AddrPort(), froms[i])
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = c.Close() })
			ls[i] = l
		}
		for _, i := range []int{1, 0} {
			c, err := ls[i].Accept()
			if err != nil {
				t.Fatal(err)
			}
			_ = c.Close()
			if got := c.RemoteAddr().(*net.TCPAddr).AddrPort().Addr(); got != froms[i] {
				t.Errorf("listener %d's accept reports %v, want %v", i, got, froms[i])
			}
		}
	})
}
