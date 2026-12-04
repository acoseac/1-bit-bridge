//go:build linux

package mdns

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/dlna"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	"github.com/miekg/dns"
	"golang.org/x/net/ipv6"
	"golang.org/x/sys/unix"
)

// multicastAll reads IP_MULTICAST_ALL off c's socket.
func multicastAll(t *testing.T, c *net.UDPConn) int {
	t.Helper()
	var v int
	var gerr error
	rc, err := c.SyscallConn()
	if err == nil {
		err = rc.Control(func(fd uintptr) { v, gerr = unix.GetsockoptInt(int(fd), unix.IPPROTO_IP, unix.IP_MULTICAST_ALL) })
	}
	if err != nil || gerr != nil {
		t.Fatalf("getsockopt IP_MULTICAST_ALL: %v %v", err, gerr)
	}
	return v
}

// browse asks a QU question for the service's PTR name out of iface and
// returns the instances every reply named, in the order they came.
func browse(t *testing.T, iface *net.Interface, group *net.UDPAddr) []string {
	t.Helper()
	var got []string
	for _, r := range ask(t, iface, group, pack(t, 0xb769, nil, qu(Service+".local.", dns.TypePTR))) {
		for _, rr := range r.Answer {
			if p, ok := rr.(*dns.PTR); ok {
				got = append(got, strings.TrimSuffix(p.Ptr, "."+Service+".local."))
			}
		}
	}
	return got
}

// lanForTest returns the interface the bridge would pick for its responder
// where it holds an address of family to ask from (IPv6's link-local), or
// skips. Linux sends no IPv6 multicast out of the loopback interface (sendto
// answers ENETUNREACH, measured), so IPv6 is asked here alone.
func lanForTest(t *testing.T, family string) *net.Interface {
	t.Helper()
	lan, err := dlna.PickLANEligibleInterface(dlna.EligibilityOpts{})
	if err != nil {
		t.Skipf("no LAN-eligible interface on this host: %v", err)
	}
	addrs, _ := lan.Addrs()
	if !slices.ContainsFunc(addrs, func(a net.Addr) bool {
		n, ok := a.(*net.IPNet)
		return ok && (n.IP.To4() != nil) == (family == "udp4") && (family == "udp4" || n.IP.IsLinkLocalUnicast())
	}) {
		t.Skipf("the LAN interface %s holds no %s address to ask from", lan.Name, family)
	}
	return lan
}

// TestAListenerIsConfinedToItsInterfaceOrSaysWhyNot pins listenMDNS (backlog
// B769): a pinned IPv4 listener has IP_MULTICAST_ALL off, a pinned IPv6 one
// reads each datagram's arrival, and an unpinned one neither. A kernel that
// refuses either (the seams) leaves a listener that still answers, with one
// Warn naming the family and the interface (IPv4's loopback, IPv6's LAN). A
// pinned IPv6 listener's own socket leaves the group as the case ends, so the
// probe's membership cannot stand in for a join the responder left out.
func TestAListenerIsConfinedToItsInterfaceOrSaysWhyNot(t *testing.T) {
	refuseOption := func(uintptr) error { return unix.ENOPROTOOPT }
	refuseReport := func(*ipv6.PacketConn) error { return unix.ENOPROTOOPT }
	for _, tc := range []struct {
		name     string
		family   string
		pinned   bool
		confine  func(uintptr) error
		arrivals func(*ipv6.PacketConn) error
		warns    int
	}{
		{"IPv4, pinned", "udp4", true, multicastAllOff, reportArrivals, 0},
		{"IPv4, unpinned", "udp4", false, multicastAllOff, reportArrivals, 0},
		{"IPv4, the kernel refuses the option", "udp4", true, refuseOption, reportArrivals, 1},
		{"IPv6, pinned", "udp6", true, multicastAllOff, reportArrivals, 0},
		{"IPv6, unpinned", "udp6", false, multicastAllOff, reportArrivals, 0},
		{"IPv6, the kernel refuses the arrival report", "udp6", true, multicastAllOff, refuseReport, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var on, iface *net.Interface
			if on = loopbackInterface(t); tc.family == "udp6" {
				on = lanForTest(t, tc.family)
			}
			if tc.pinned {
				iface = on
			}
			rec, group := loggingtest.Record(t), testGroup(tc.family)
			l := startTestResponder(t, &responder{zone: testZone(t, "b769-confined"),
				listen: func(iface *net.Interface, family string, g *net.UDPAddr) (listener, error) {
					return listenMDNSWith(iface, family, g, tc.confine, tc.arrivals)
				}}, iface, group).listeners[0]
			if tc.family == "udp6" && tc.pinned {
				t.Cleanup(func() {
					if err := ipv6.NewPacketConn(l.conn).LeaveGroup(iface, group); err != nil {
						t.Errorf("the responder's own socket cannot leave %v on %s, so it never joined it: %v", group.IP, iface.Name, err)
					}
				})
			}
			confined := tc.pinned && tc.warns == 0
			if tc.family == "udp4" && (multicastAll(t, l.conn) == 0) != confined {
				t.Errorf("IP_MULTICAST_ALL is %d, want it off exactly when confined (%v)", multicastAll(t, l.conn), confined)
			}
			if tc.family == "udp6" && (l.v6 != nil) != confined {
				t.Errorf("the listener checks each datagram's arrival: %v, want %v", l.v6 != nil, confined)
			}
			warns := rec.Failures()
			if len(warns) != tc.warns || tc.warns > 0 && !strings.Contains(warns[0], "family="+tc.family+" interface="+on.Name) {
				t.Errorf("logged %q, want %d Warns naming the family %s and the interface %s", warns, tc.warns, tc.family, on.Name)
			}
			if tc.pinned && !slices.Equal(browse(t, on, group), []string{"b769-confined"}) {
				t.Errorf("a question asked on %s was not answered by the responder's instance once", on.Name)
			}
		})
	}
}

// TestAnArrivalTheKernelDidNotReportIsNotAnswered pins listener.read's drop
// of a datagram with no arrival report: a pinned IPv6 listener whose seam says
// the report was granted without asking for it reads the question asked on
// its own interface with no control message, and returns its bytes with no
// sender, which serve answers with nothing.
func TestAnArrivalTheKernelDidNotReportIsNotAnswered(t *testing.T) {
	lan, group := lanForTest(t, "udp6"), testGroup("udp6")
	joinsAt(t, lan, group)
	l, err := listenMDNSWith(lan, "udp6", group, multicastAllOff, func(*ipv6.PacketConn) error { return nil })
	if err != nil || l.v6 == nil {
		t.Fatalf("a pinned IPv6 listener did not open with its arrivals checked: %v", err)
	}
	t.Cleanup(func() { _ = l.conn.Close() })
	query := pack(t, 7, nil, qu(Service+".local.", dns.TypePTR))
	ask(t, lan, group, query)
	buf := make([]byte, 65536)
	_ = l.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if n, from, err := l.read(buf); err != nil || from != nil || !bytes.Equal(buf[:n], query) {
		t.Errorf("read %d bytes from %v (%v), want the question's %d bytes with no sender", n, from, err, len(query))
	}
}

// TestAResponderAnswersOnlyTheMulticastQuestionsArrivingOnItsInterface pins
// backlog B769, whose base answered on loopback a question asked on the LAN:
// two responders on one group, joined on the loopback interface and on the LAN
// one the bridge would pick, each with an instance of its own, are asked out
// of each interface (ask; IPv6 out of the LAN one alone, lanForTest), and each
// question is answered by its own interface's responder alone, as
// internal/dlna's TestAnSSDPListenerHearsOnlyTheInterfaceItJoined pins SSDP's.
func TestAResponderAnswersOnlyTheMulticastQuestionsArrivingOnItsInterface(t *testing.T) {
	for _, family := range []string{"udp4", "udp6"} {
		t.Run(family, func(t *testing.T) {
			lo, lan, group := loopbackInterface(t), lanForTest(t, family), testGroup(family)
			b := make([]byte, 6)
			_, _ = rand.Read(b)
			onLo, onLAN := "b769-lo-"+hex.EncodeToString(b), "b769-lan-"+hex.EncodeToString(b)
			startTestResponder(t, &responder{zone: testZone(t, onLo)}, lo, group)
			startTestResponder(t, &responder{zone: testZone(t, onLAN)}, lan, group)
			asked := map[*net.Interface]string{lan: onLAN, lo: onLo}
			if family == "udp6" {
				delete(asked, lo)
			}
			for iface, want := range asked {
				if got := browse(t, iface, group); !slices.Equal(got, []string{want}) {
					t.Errorf("a question asked on %s was answered by %q, want only %q, the responder joined there", iface.Name, got, want)
				}
			}
		})
	}
}
