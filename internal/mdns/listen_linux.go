//go:build linux

package mdns

import (
	"context"
	"fmt"
	"net"
	"syscall"

	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
	"golang.org/x/sys/unix"
)

// listenMDNS opens the responder's listener of family ("udp4" or "udp6") on
// group's port, joined to group on iface (nil: the interface the kernel routes
// it through), which hears, when iface is set, only the multicast questions
// arriving on iface (backlog B769). It binds the wildcard address, as
// net.ListenMulticastUDP does, and Linux then hands it the group's datagrams
// arriving on every interface where any socket on the host joined the group.
//
// IPv4's delivery (ip_mc_sf_allow) matches memberships by group and
// interface, so IP_MULTICAST_ALL = 0 confines the socket to its own, set in
// the ListenConfig's Control BEFORE the bind, as SSDP's listener does
// (internal/dlna's ssdp_listen_linux.go). IPv6's (inet6_mc_check) matches by
// group alone, and reads IPV6_MULTICAST_ALL only where no membership of the
// socket is of the datagram's group (a socket that joined another group
// included), so the listener asks for each datagram's arrival interface and
// destination instead, and listener.read drops a group's datagram from
// another interface. A unicast datagram is not touched. A kernel that refuses
// either keeps the listener as it was, with one Warn naming the family and
// the interface: one that answers too widely is what every Linux bridge did
// before, and one that does not start is worse.
func listenMDNS(iface *net.Interface, family string, group *net.UDPAddr) (listener, error) {
	return listenMDNSWith(iface, family, group, multicastAllOff, reportArrivals)
}

// multicastAllOff turns IP_MULTICAST_ALL off on fd.
func multicastAllOff(fd uintptr) error {
	return unix.SetsockoptInt(int(fd), unix.IPPROTO_IP, unix.IP_MULTICAST_ALL, 0)
}

// reportArrivals asks p's kernel for each datagram's arrival interface and
// destination.
func reportArrivals(p *ipv6.PacketConn) error {
	return p.SetControlMessage(ipv6.FlagInterface|ipv6.FlagDst, true)
}

// listenMDNSWith is listenMDNS with IPv4's confining setsockopt (confine) and
// IPv6's arrival report (arrivals) as parameters, so a test can drive a
// kernel that refuses either. An unpinned listener asks for neither.
func listenMDNSWith(iface *net.Interface, family string, group *net.UDPAddr,
	confine func(fd uintptr) error, arrivals func(*ipv6.PacketConn) error) (listener, error) {
	var refused error
	var lc net.ListenConfig
	if iface != nil && family == "udp4" {
		lc.Control = func(_, _ string, c syscall.RawConn) error {
			return c.Control(func(fd uintptr) { refused = confine(fd) })
		}
	}
	pc, err := lc.ListenPacket(context.Background(), family, group.String())
	if err != nil {
		return listener{}, err
	}
	conn, ok := pc.(*net.UDPConn)
	if !ok {
		_ = pc.Close()
		return listener{}, fmt.Errorf("mdns: the %s listener is a %T, not a UDP socket", family, pc)
	}
	l := listener{conn: conn}
	if family == "udp4" {
		err = ipv4.NewPacketConn(conn).JoinGroup(iface, &net.UDPAddr{IP: group.IP})
	} else {
		p := ipv6.NewPacketConn(conn)
		if iface != nil {
			if refused = arrivals(p); refused == nil {
				l.v6, l.index = p, iface.Index
			}
		}
		err = p.JoinGroup(iface, &net.UDPAddr{IP: group.IP})
	}
	if err != nil {
		_ = conn.Close()
		return listener{}, err
	}
	if refused != nil {
		logger.Warn("mdns: the responder cannot be limited to the multicast questions arriving on its own interface",
			"family", family, "interface", iface.Name, "err", refused)
	}
	return l, nil
}
