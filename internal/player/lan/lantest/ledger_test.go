package lantest

import (
	"net"
	"net/netip"
	"testing"
)

// views is a connection from client to server as its dialler sees it and as
// its accept does, which sees the client end as accepted spells it.
func views(client, server, accepted string) (*conn, *conn) {
	end := func(s string) net.Addr { return net.TCPAddrFromAddrPort(netip.MustParseAddrPort(s)) }
	return &conn{local: end(client), remote: end(server)}, &conn{local: end(server), remote: end(accepted)}
}

// TestALedgerGivesEachAcceptItsOwnConnectionsSource: a source is kept under
// both ends of its connection and read by that connection's accept alone
// (backlog B1135).
func TestALedgerGivesEachAcceptItsOwnConnectionsSource(t *testing.T) {
	phone, other := netip.MustParseAddr("192.168.1.50"), netip.MustParseAddr("10.0.0.9")
	take := func(t *testing.T, l *Ledger, c net.Conn, want netip.Addr, found bool) {
		t.Helper()
		if src, ok := l.Take(c, 0); src != want || ok != found {
			t.Errorf("take = %v, %v, want %v, %v", src, ok, want, found)
		}
	}
	t.Run("one client port to two listeners", func(t *testing.T) {
		l := NewLedger()
		d1, a1 := views("127.0.0.1:46884", "127.0.0.1:35152", "127.0.0.1:46884")
		d2, a2 := views("127.0.0.1:46884", "127.0.0.1:35158", "127.0.0.1:46884")
		l.Record(d1, phone)
		l.Record(d2, other)
		take(t, l, a2, other, true)
		take(t, l, a1, phone, true)
	})
	t.Run("a taken source is gone", func(t *testing.T) {
		l := NewLedger()
		d, a := views("127.0.0.1:46884", "127.0.0.1:35152", "127.0.0.1:46884")
		l.Record(d, phone)
		take(t, l, a, phone, true)
		take(t, l, a, netip.Addr{}, false)
	})
	t.Run("an IPv4 end its peer reports mapped", func(t *testing.T) {
		l := NewLedger()
		d, a := views("127.0.0.1:46884", "127.0.0.1:35152", "[::ffff:127.0.0.1]:46884")
		l.Record(d, phone)
		take(t, l, a, phone, true)
	})
	t.Run("a closed listener's sources go with it", func(t *testing.T) {
		l := NewLedger()
		d, a := views("127.0.0.1:46884", "127.0.0.1:35152", "127.0.0.1:46884")
		l.Record(d, phone)
		l.Drop(a.LocalAddr())
		take(t, l, a, netip.Addr{}, false)
	})
	t.Run("an accept before its dial's record waits for it", func(t *testing.T) {
		l, missed, got := NewLedger(), make(chan struct{}, 64), make(chan netip.Addr)
		l.missed = func() { missed <- struct{}{} }
		d, a := views("127.0.0.1:46884", "127.0.0.1:35152", "127.0.0.1:46884")
		go func() { src, _ := l.Take(a, sourceWait); got <- src }()
		select {
		case <-missed:
			l.Record(d, phone)
		case src := <-got:
			t.Fatalf("the take answered %v before any dial recorded a source", src)
		}
		if src := <-got; src != phone {
			t.Errorf("the take that waited got %v, want %v", src, phone)
		}
	})
}
