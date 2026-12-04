package mdns

import (
	"errors"
	"net"
	"sync"

	hcmdns "github.com/hashicorp/mdns"
	"github.com/miekg/dns"
	"golang.org/x/net/ipv6"
)

// listener is one address family's socket of a responder. A pinned IPv6
// listener on Linux whose kernel reports each datagram's arrival is read
// through v6, and answers a group's datagram only from the interface index.
type listener struct {
	conn  *net.UDPConn
	v6    *ipv6.PacketConn
	index int
}

// read reads one datagram into buf. Read through v6, one the kernel reported
// arriving for a group on another interface, or did not report, comes back
// with no sender, so it is not answered.
func (l listener) read(buf []byte) (int, net.Addr, error) {
	if l.v6 == nil {
		return l.conn.ReadFrom(buf)
	}
	n, cm, from, err := l.v6.ReadFrom(buf)
	if err == nil && (cm == nil || cm.Dst.IsMulticast() && cm.IfIndex != l.index) {
		from = nil
	}
	return n, from, err
}

// responder is the bridge's mDNS responder (backlog B769). It answers as
// hashicorp/mdns v1.0.7's server did, from a zone that package still makes
// (NewMDNSService), over listeners the bridge opens itself (listenMDNS): on
// Linux the server's also heard the multicast questions arriving on the
// host's other interfaces, and answered them with its own interface's
// records. A unicast question to its port is answered as before.
type responder struct {
	zone      hcmdns.Zone
	listeners []listener
	wg        sync.WaitGroup
	closeOnce sync.Once
	closeErr  error

	// listen opens a listener; nil is listenMDNS. loopEnded runs as each read
	// loop ends. Both are tests' seams, set before the responder starts.
	listen    func(iface *net.Interface, family string, group *net.UDPAddr) (listener, error)
	loopEnded func()
}

// newResponder starts a responder answering from zone on each of groups
// (production's are RFC 6762's, 224.0.0.251 and ff02::fb, port 5353), its
// listeners joined on iface (nil: the interface the system picks).
func newResponder(zone hcmdns.Zone, iface *net.Interface, groups ...*net.UDPAddr) (*responder, error) {
	return startResponder(&responder{zone: zone}, iface, groups)
}

// startResponder opens r's listener on each of groups, saying once, at Info,
// of one that does not open, and fails as NewServer did when none opens.
func startResponder(r *responder, iface *net.Interface, groups []*net.UDPAddr) (*responder, error) {
	if r.listen == nil {
		r.listen = listenMDNS
	}
	for _, g := range groups {
		family := "udp6"
		if g.IP.To4() != nil {
			family = "udp4"
		}
		l, err := r.listen(iface, family, g)
		if err != nil {
			logger.Info("mdns: the responder answers no question of this family", "family", family, "err", err)
			continue
		}
		r.listeners = append(r.listeners, l)
	}
	if len(r.listeners) == 0 {
		return nil, errors.New("mdns: no multicast listeners could be started")
	}
	for _, l := range r.listeners {
		r.wg.Add(1)
		go r.serve(l)
	}
	return r, nil
}

// close closes the listeners and returns once every read loop has ended.
func (r *responder) close() error {
	r.closeOnce.Do(func() {
		for _, l := range r.listeners {
			r.closeErr = errors.Join(r.closeErr, l.conn.Close())
		}
	})
	r.wg.Wait()
	return r.closeErr
}

// serve answers each query l reads until l is closed, reading again after
// any other error.
func (r *responder) serve(l listener) {
	defer r.wg.Done()
	if r.loopEnded != nil {
		defer r.loopEnded()
	}
	buf := make([]byte, 65536)
	for {
		n, from, err := l.read(buf)
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if from, ok := from.(*net.UDPAddr); ok && err == nil {
			r.answer(l.conn, buf[:n], from)
		}
	}
}

// answer answers the query in packet, read on conn from from: the records of
// its questions with the unicast-response bit (the top bit of the class) in
// one message with its ID, the others' in one with ID 0, each sent to from.
// A packet that does not unpack, or carries an opcode or a response code
// other than zero or the TC bit, is foreign traffic and gets nothing (RFC
// 6762 §18). An answer that fails to pack or send is one Warn for the query.
func (r *responder) answer(conn *net.UDPConn, packet []byte, from *net.UDPAddr) {
	var query dns.Msg
	if query.Unpack(packet) != nil || query.Opcode != dns.OpcodeQuery || query.Rcode != dns.RcodeSuccess || query.Truncated {
		return
	}
	var records [2][]dns.RR // ID 0's, the query's ID's
	for _, q := range query.Question {
		i := int(q.Qclass >> 15)
		records[i] = append(records[i], r.zone.Records(q)...)
	}
	for i, id := range [2]uint16{0, query.Id} {
		if len(records[i]) == 0 {
			continue
		}
		msg := &dns.Msg{MsgHdr: dns.MsgHdr{Id: id, Response: true, Authoritative: true}, Compress: true, Answer: records[i]}
		out, err := msg.Pack()
		if err == nil {
			_, err = conn.WriteToUDP(out, from)
		}
		if err != nil {
			logger.Warn("mdns: a query was not answered", "err", err)
			return
		}
	}
}
