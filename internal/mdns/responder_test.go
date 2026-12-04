package mdns

import (
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"net"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	hcmdns "github.com/hashicorp/mdns"
	"github.com/miekg/dns"
	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

// replyWait is how long a querier collects the replies to one question.
const replyWait = time.Second

// testGroup returns a random group of family and port, as internal/dlna's testMulticastGroup draws
// them: IPv4 in 239.255.71.0/24, IPv6 in ff02::b769:0/120, a port in 20000 to 32767.
func testGroup(family string) *net.UDPAddr {
	n := rand.IntN(254 * 12768)
	host, port := byte(n%254+1), 20000+n/254
	if family == "udp4" {
		return &net.UDPAddr{IP: net.IPv4(239, 255, 71, host), Port: port}
	}
	return &net.UDPAddr{IP: net.ParseIP(fmt.Sprintf("ff02::b769:%x", host)), Port: port}
}

// testZone is a zone of the bridge's service for instance, at b769-host.local.
func testZone(t *testing.T, instance string) *hcmdns.MDNSService {
	t.Helper()
	z, err := hcmdns.NewMDNSService(instance, Service, "", "b769-host.local.", 7788, []net.IP{net.IPv4(127, 0, 0, 1)}, nil)
	if err != nil {
		t.Fatalf("zone: %v", err)
	}
	return z
}

// joinsAt skips the case unless a plain socket joins each of groups on iface
// (net.ListenMulticastUDP, closed when the test ends), apart from the responder.
func joinsAt(t *testing.T, iface *net.Interface, groups ...*net.UDPAddr) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Windows hands a listener nothing this host sends to the group (internal/dlna's B71 tests)")
	}
	for _, g := range groups {
		family := "udp6"
		if g.IP.To4() != nil {
			family = "udp4"
		}
		c, err := net.ListenMulticastUDP(family, iface, g)
		if err != nil {
			t.Skipf("no plain socket joins %v on %q here: %v", g, ifaceForLog(iface), err)
		}
		t.Cleanup(func() { _ = c.Close() })
	}
}

// startTestResponder starts r on groups joined on iface where joinsAt finds the
// host can, closed when the test ends; one opening fewer listeners fails.
func startTestResponder(t *testing.T, r *responder, iface *net.Interface, groups ...*net.UDPAddr) *responder {
	t.Helper()
	joinsAt(t, iface, groups...)
	r, err := startResponder(r, iface, groups)
	if err != nil {
		t.Fatalf("%s: the responder did not start where plain sockets join each group: %v", t.Name(), err)
	}
	t.Cleanup(func() { _ = r.close() })
	if len(r.listeners) != len(groups) {
		t.Fatalf("%s: the responder opened %d listeners for %d groups that plain sockets join", t.Name(), len(r.listeners), len(groups))
	}
	return r
}

// pack packs a query with id and questions qs, edited by edit where it is set.
func pack(t *testing.T, id uint16, edit func(*dns.Msg), qs ...dns.Question) []byte {
	t.Helper()
	m := &dns.Msg{MsgHdr: dns.MsgHdr{Id: id}, Question: qs}
	if edit != nil {
		edit(m)
	}
	out, err := m.Pack()
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// qu is a question for name of qtype with the unicast-response bit set.
func qu(name string, qtype uint16) dns.Question {
	return dns.Question{Name: name, Qtype: qtype, Qclass: dns.ClassINET | 1<<15}
}

// ask sends query to group out of iface at TTL (hop limit) 0 with loopback on,
// so the kernel loops it back as arriving on iface and transmits nothing, and
// returns every reply within replyWait, so a foreign one cannot hide behind a
// first. A host that will not send it skips.
func ask(t *testing.T, iface *net.Interface, group *net.UDPAddr, query []byte) []*dns.Msg {
	t.Helper()
	family, to, local := "udp4", *group, &net.UDPAddr{IP: net.IPv4zero}
	if group.IP.To4() == nil {
		family, to.Zone, local = "udp6", iface.Name, &net.UDPAddr{IP: net.IPv6unspecified}
	}
	c, err := net.ListenUDP(family, local)
	if err != nil {
		t.Fatalf("open a querier: %v", err)
	}
	defer c.Close()
	var pinned error
	if family == "udp4" {
		p := ipv4.NewPacketConn(c)
		pinned = errors.Join(p.SetMulticastInterface(iface), p.SetMulticastTTL(0), p.SetMulticastLoopback(true))
	} else {
		p := ipv6.NewPacketConn(c)
		pinned = errors.Join(p.SetMulticastInterface(iface), p.SetMulticastHopLimit(0), p.SetMulticastLoopback(true))
	}
	if pinned != nil {
		t.Fatalf("pin the querier to %s: %v", iface.Name, pinned)
	}
	if _, err := c.WriteToUDP(query, &to); err != nil {
		t.Skipf("this host will not send a multicast datagram out of %s to loop it back: %v", iface.Name, err)
	}
	var replies []*dns.Msg
	buf := make([]byte, 65536)
	_ = c.SetReadDeadline(time.Now().Add(replyWait))
	for {
		n, _, err := c.ReadFromUDP(buf)
		if err != nil {
			return replies
		}
		if m := new(dns.Msg); m.Unpack(buf[:n]) == nil {
			replies = append(replies, m)
		}
	}
}

// TestEachQuestionIsAnsweredOnItsOwnPath pins hashicorp/mdns v1.0.7's answer,
// which the bridge's responder keeps (backlog B769): a query with a question
// carrying the unicast-response bit and one without, for names with records of
// their own, gets two authoritative responses, the first's records under the
// query's ID and the second's under ID 0.
func TestEachQuestionIsAnsweredOnItsOwnPath(t *testing.T) {
	lo, group := loopbackInterface(t), testGroup("udp4")
	startTestResponder(t, &responder{zone: testZone(t, "b769-paths")}, lo, group)
	instance := "b769-paths." + Service + ".local."
	got, replies := map[uint16][]string{}, ask(t, lo, group, pack(t, 0xb769, nil, qu(instance, dns.TypeTXT),
		dns.Question{Name: "b769-host.local.", Qtype: dns.TypeA, Qclass: dns.ClassINET}))
	for _, r := range replies {
		if !r.Response || !r.Authoritative || r.Opcode != dns.OpcodeQuery {
			t.Errorf("a reply is not an authoritative response: %v", r.MsgHdr)
		}
		for _, rr := range r.Answer {
			got[r.Id] = append(got[r.Id], dns.TypeToString[rr.Header().Rrtype]+" "+rr.Header().Name)
		}
	}
	want := map[uint16][]string{0xb769: {"TXT " + instance}, 0: {"A b769-host.local."}}
	if len(replies) != 2 || !maps.EqualFunc(got, want, slices.Equal) {
		t.Errorf("%d replies carried %v by ID, want two carrying %v", len(replies), got, want)
	}
}

// TestAQueryTheResponderMustIgnoreGetsNoAnswer pins what RFC 6762 §18 has a
// responder ignore, as v1.0.7's server did: a packet that does not unpack, and
// a query with a nonzero opcode or response code or the TC bit. A well-formed
// query is answered, so the silence is the responder's. The cut query fails to
// unpack only once its answerable first question is decoded, so only
// Unpack's error keeps that question unanswered.
func TestAQueryTheResponderMustIgnoreGetsNoAnswer(t *testing.T) {
	lo, group := loopbackInterface(t), testGroup("udp4")
	startTestResponder(t, &responder{zone: testZone(t, "b769-ignored")}, lo, group)
	question := qu(Service+".local.", dns.TypePTR)
	cut := pack(t, 7, nil, question, qu("b769-host.local.", dns.TypeA))
	cut = cut[:len(cut)-1] // the second question's class, a byte short
	if m := new(dns.Msg); m.Unpack(cut) == nil || len(m.Question) != 1 || m.Question[0] != question {
		t.Fatalf("the cut query must fail to unpack after its first question; it unpacks to %v", m.Question)
	}
	for _, tc := range []struct {
		name  string
		query []byte
		want  int
	}{
		{"a well-formed query", pack(t, 7, nil, question), 1},
		{"a nonzero opcode", pack(t, 7, func(m *dns.Msg) { m.Opcode = dns.OpcodeNotify }, question), 0},
		{"a nonzero response code", pack(t, 7, func(m *dns.Msg) { m.Rcode = dns.RcodeNameError }, question), 0},
		{"the TC bit", pack(t, 7, func(m *dns.Msg) { m.Truncated = true }, question), 0},
		{"bytes that do not unpack", []byte{0xb7, 0x69, 0x00}, 0},
		{"an answerable question before one cut short", cut, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ask(t, lo, group, tc.query); len(got) != tc.want {
				t.Errorf("got %d replies, want %d", len(got), tc.want)
			}
		})
	}
}

// TestAnAnswerThatCannotPackIsAWarnForEachQuery pins the answer's one trace: a
// browse of a zone whose records cannot pack (an instance of 64 bytes, one past
// a DNS label, #1046's case, which NewMDNSService takes) gets nothing, and each
// query logs one Warn carrying the error.
func TestAnAnswerThatCannotPackIsAWarnForEachQuery(t *testing.T) {
	lo, group := loopbackInterface(t), testGroup("udp4")
	rec := loggingtest.Record(t)
	startTestResponder(t, &responder{zone: testZone(t, strings.Repeat("b", 64))}, lo, group)
	for range 2 {
		if got := ask(t, lo, group, pack(t, 9, nil, qu(Service+".local.", dns.TypePTR))); len(got) != 0 {
			t.Errorf("a query whose answer cannot pack got %d replies", len(got))
		}
	}
	warns := rec.Lines("mdns: a query was not answered")
	if len(warns) != 2 || !strings.Contains(warns[0], "WARN") || !strings.Contains(warns[0], "bad rdata") {
		t.Errorf("two queries logged %q, want two Warns carrying the pack's error", warns)
	}
}

// TestCloseReturnsOnceEveryReadLoopHasEnded pins the responder's shutdown:
// close returns only once both read loops have ended. Each is held at its end
// (loopEnded) on a gate of its own: with one let go and back from its gate,
// close still waits half a second on, and returns once the other is let go.
// The gates hold nothing until their releases are registered, so a start that
// fails is closed by its cleanup and fails by name.
func TestCloseReturnsOnceEveryReadLoopHasEnded(t *testing.T) {
	var arrived atomic.Int32
	var armed atomic.Bool
	var at, back, gate [2]chan struct{}
	for i := range 2 {
		at[i], back[i], gate[i] = make(chan struct{}), make(chan struct{}), make(chan struct{})
	}
	r := startTestResponder(t, &responder{zone: testZone(t, "b769-close"), loopEnded: func() {
		if !armed.Load() {
			return
		}
		i := arrived.Add(1) - 1
		close(at[i])
		<-gate[i]
		close(back[i])
	}}, loopbackInterface(t), testGroup("udp4"), testGroup("udp6"))
	release := [2]func(){sync.OnceFunc(func() { close(gate[0]) }), sync.OnceFunc(func() { close(gate[1]) })}
	t.Cleanup(release[0])
	t.Cleanup(release[1])
	armed.Store(true)
	closed := make(chan error, 1)
	go func() { closed <- r.close() }()
	waitFor := func(c chan struct{}, what string) {
		select {
		case <-c:
		case <-time.After(10 * time.Second):
			t.Fatalf("%s within 10 s", what)
		}
	}
	waitFor(at[0], "the first read loop did not reach its gate")
	waitFor(at[1], "the second read loop did not reach its gate")
	release[0]()
	waitFor(back[0], "the read loop let go did not come back from its gate")
	select {
	case <-closed:
		t.Fatal("close returned while a read loop was still held at its end")
	case <-time.After(500 * time.Millisecond):
	}
	release[1]()
	select {
	case err := <-closed:
		if err != nil {
			t.Errorf("close: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("close did not return within 10 s of both read loops ending")
	}
}
