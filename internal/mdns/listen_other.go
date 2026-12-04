//go:build !linux

package mdns

import "net"

// listenMDNS opens the responder's listener of family on group, joined on
// iface (nil: the interface the system picks): net.ListenMulticastUDP, as
// hashicorp/mdns's server opened its listeners. macOS and Windows deliver a
// group's datagrams only to the sockets that joined it on the interface a
// datagram arrived on (measured for SSDP's listener, backlog B71), so its
// membership confines it, which the Linux listener has to ask for
// (listen_linux.go).
func listenMDNS(iface *net.Interface, family string, group *net.UDPAddr) (listener, error) {
	conn, err := net.ListenMulticastUDP(family, iface, group)
	if err != nil {
		return listener{}, err
	}
	return listener{conn: conn}, nil
}
