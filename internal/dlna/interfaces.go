package dlna

import (
	"errors"
	"net"
	"net/netip"
	"slices"
)

// EligibilityOpts customizes the per-interface LAN-eligibility check.
// TsnetIfaceName, when non-empty, opts the Tailscale tsnet interface
// in to the pickers — by default Tailscale's addresses (CGNAT 100.64/10
// and the ULA fd7a:115c:a1e0::/48) are refused so an operator who hasn't
// opted in can't accidentally expose DLNA over their tailnet.
type EligibilityOpts struct {
	// TsnetIfaceName is the OS-level interface name of the Tailscale
	// tsnet socket (e.g. "utun7" on macOS, "tailscale0" on Linux).
	// RESERVED: it is empty in production, no caller passes a name, and
	// servedAddrs, what the DLNA listener and SSDP serve, takes the set
	// with no opt-in at all, so `cfg.DLNA.AllowTsnet` has no effect
	// (backlog B48: DLNA serves the home network only).
	TsnetIfaceName string
}

// IsLANEligibleInterface reports whether the bridge's DLNA surface may use
// the given interface: whether its SSDP advertisers and discovery clients
// run there, and, through the multicast set (servedAddrs), whether the
// HTTP listener and SSDP serve its LAN addresses. This is the load-bearing
// safety invariant that keeps an unauthenticated DLNA endpoint off any
// non-LAN interface (a remote VPS public IP, for instance).
//
// Allowed:
//   - RFC1918 private ranges: 10/8, 172.16/12, 192.168/16
//   - IPv6 unique local addresses (fc00::/7), except Tailscale's
//   - Link-local IPv4 (169.254/16) and IPv6 (fe80::/10)
//   - The opted-in Tailscale tsnet interface (opts.TsnetIfaceName)
//
// Refused:
//   - Loopback (127.0.0.1, ::1) — DLNA on loopback is useless and is a
//     symptom of misconfiguration
//   - Public IPs (anything that's not in the allowed ranges)
//   - Tailscale's addresses, CGNAT 100.64/10 and the ULA
//     fd7a:115c:a1e0::/48, when NOT opted in via TsnetIfaceName. Every
//     Tailscale interface carries both; they count as public, so a
//     link-local address beside them admits nothing either.
//
// The helper signature accepts (iface, addrs) separately so tests can
// construct interface descriptors without making real OS-level calls
// (net.Interface.Addrs() is environment-dependent and expensive to mock).
func IsLANEligibleInterface(iface net.Interface, addrs []net.Addr, opts EligibilityOpts) bool {
	// Interface must be up and not loopback.
	if iface.Flags&net.FlagUp == 0 {
		return false
	}
	if iface.Flags&net.FlagLoopback != 0 {
		return false
	}

	// Tsnet opt-in — name match takes priority because the IP range
	// alone (CGNAT 100.64/10) would be ambiguous between Tailscale and
	// a generic carrier-grade NAT address.
	if opts.TsnetIfaceName != "" && iface.Name == opts.TsnetIfaceName {
		return true
	}

	// Scan ALL addresses before deciding. Returning true on the first
	// private/link-local address would wrongly ACCEPT a pure-WAN NIC — nearly
	// every interface (public gateways included) carries an fe80 link-local,
	// so an fe80 short-circuit classifies a public-only NIC as LAN. The
	// three-flag scan instead rejects a public-only NIC while keeping a
	// dual-stack home LAN eligible: modern home LAN interfaces routinely carry
	// a public IPv6 (2000::/3 via SLAAC) alongside their private IPv4, so
	// "disqualify on any public IP" would break DLNA on those networks.
	//
	// Eligible iff it has a private (LAN) address, OR it actually carries a
	// link-local address with no public unicast (mDNS-only / no-DHCP nets).
	// Requiring the link-local to be PRESENT (not merely "no public") keeps a
	// no-address / loopback-only interface ineligible. (Gemini-approved
	// predicate, refined for the empty-address edge the existing table pins.)
	hasPrivate, hasPublic, hasLinkLocal := false, false, false
	for _, addr := range addrs {
		switch lanAddrKindOf(ipFromAddr(addr)) {
		case lanAddrPrivate:
			hasPrivate = true
		case lanAddrLinkLocal:
			hasLinkLocal = true
		case lanAddrPublic:
			hasPublic = true
		}
	}
	return hasPrivate || (hasLinkLocal && !hasPublic)
}

// lanAddrKind is what IsLANEligibleInterface makes of one address. The
// addresses the DLNA listener serves (servedAddrs) are classed by the same
// function, so the two cannot disagree about what a LAN address is.
type lanAddrKind int

const (
	// lanAddrNone is an address the check passes over: loopback,
	// unspecified, multicast, or one that does not parse.
	lanAddrNone lanAddrKind = iota
	// lanAddrPrivate is an RFC 1918 IPv4 address or an RFC 4193 IPv6 ULA
	// outside Tailscale's range.
	lanAddrPrivate
	// lanAddrLinkLocal is 169.254/16 or fe80::/10.
	lanAddrLinkLocal
	// lanAddrPublic is any other unicast address, CGNAT 100.64/10 and
	// Tailscale's ULA included.
	lanAddrPublic
)

// lanAddrKindOf classes ip for IsLANEligibleInterface.
func lanAddrKindOf(ip net.IP) lanAddrKind {
	switch {
	case ip == nil || ip.IsLoopback():
		return lanAddrNone
	case isTailscaleULA(ip):
		// Tailscale's IPv6 range is inside fc00::/7, so IsPrivate below
		// would count it as a LAN address, and it admitted every Tailscale
		// interface without the opt-in until 2026-09-28. It counts as
		// public, as the tailnet's IPv4 range does below, which also keeps
		// the link-local arm from admitting a tailnet interface that has no
		// IPv4 address.
		return lanAddrPublic
	case ip.IsPrivate():
		// RFC1918 IPv4 + RFC4193 IPv6 unique-local.
		return lanAddrPrivate
	case ip.IsLinkLocalUnicast():
		// fe80::/10 + 169.254/16 — neither Private nor GlobalUnicast.
		return lanAddrLinkLocal
	case ip.IsGlobalUnicast():
		// Public v4/v6, incl. CGNAT 100.64/10, Tailscale's IPv4 range
		// (only LAN-eligible via the TsnetIfaceName opt-in).
		return lanAddrPublic
	}
	return lanAddrNone
}

// tailscaleULA is fd7a:115c:a1e0::/48, the IPv6 range Tailscale numbers
// every node from (tailscale.com/net/tsaddr's TailscaleULARange, which a
// test pins it to). Its IPv4 half, 100.64/10, needs no prefix of its own:
// net.IP.IsPrivate does not count it, so it is already a public address.
var tailscaleULA = netip.MustParsePrefix("fd7a:115c:a1e0::/48")

// sharedAddressSpace is RFC 6598's 100.64.0.0/10: carrier-grade NAT's, and
// the range Tailscale numbers every node's IPv4 address from. It is neither
// private nor public, and no address in it is ever the operator's opt-in
// (PinnedPublicAddress): a tailnet's address cannot be told from an ISP's by
// the address alone.
var sharedAddressSpace = netip.MustParsePrefix("100.64.0.0/10")

// IsLANClassAddress reports whether a is an address of a class the DLNA
// listener serves on a member of the multicast set without an opt-in
// (B687): an RFC 1918 IPv4 address, an IPv6 ULA outside Tailscale's range,
// or a link-local one, lanAddrKindOf's private and link-local kinds. It is
// what the MediaServer's wiring may announce, of an IPv4 address, and of
// what a Host literal may name besides loopback. A public address, an
// address in 100.64/10 and Tailscale's ULA are not of a LAN class, on
// whatever interface they sit.
func IsLANClassAddress(a netip.Addr) bool {
	switch lanAddrKindOf(net.IP(a.Unmap().AsSlice())) {
	case lanAddrPrivate, lanAddrLinkLocal:
		return true
	}
	return false
}

// PinnedPublicAddress is the address dlna.listenAddress (listenAddress, as
// host and port) pins when that is the operator's opt-in to serve a public
// address (B687), unmapped and without a zone, and the zero Addr when it is
// none. Only an IP literal opts in, and only one that is globally routable:
// a unicast address that is not private (RFC 1918, fc00::/7, Tailscale's
// ULA among it), not link-local, not loopback and not in 100.64/10. A
// wildcard, however it is spelled, names no address; a host name is no
// opt-in, so what it resolves to is never authorized by it; and a literal of
// any other class is served, or not, by its class.
func PinnedPublicAddress(listenAddress string) netip.Addr {
	a := listenLiteral(listenAddress)
	if !a.IsGlobalUnicast() || a.IsPrivate() || sharedAddressSpace.Contains(a) {
		return netip.Addr{}
	}
	return a
}

// ListenLiteral is listenLiteral for the MediaServer's wiring, which looks for
// the address on the host's interfaces before it starts a server on it (B1981).
func ListenLiteral(listenAddress string) netip.Addr { return listenLiteral(listenAddress) }

// listenLiteral is the address a listen address (host and port) names as an
// IP literal, unmapped and without a zone, whatever its class, and the zero
// Addr for a wildcard, however it is spelled, a name, or what does not parse.
func listenLiteral(listenAddress string) netip.Addr {
	host, _, err := net.SplitHostPort(listenAddress)
	if err != nil {
		return netip.Addr{}
	}
	a, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}
	}
	a = a.Unmap().WithZone("")
	if a.IsUnspecified() {
		return netip.Addr{}
	}
	return a
}

// isTailscaleULA reports whether ip is in tailscaleULA.
func isTailscaleULA(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	return ok && tailscaleULA.Contains(addr.Unmap())
}

// lanAddressClass is the best kind of address that makes an interface
// LAN-eligible, best first.
type lanAddressClass int

const (
	// lanPrivateIPv4 is an RFC 1918 IPv4 address: what a home LAN hands a
	// phone and a renderer, and what IPv4 multicast from this host needs.
	lanPrivateIPv4 lanAddressClass = iota
	// lanOtherUsable is no private IPv4, but an IPv6 ULA (fc00::/7), or the
	// opted-in tsnet interface.
	lanOtherUsable
	// lanLinkLocalOnly is fe80::/10 or 169.254/16 and nothing else: the
	// zero-config arm of IsLANEligibleInterface.
	lanLinkLocalOnly
)

// lanPreference is how the pickers rank an interface IsLANEligibleInterface
// accepted. Lower is better, and pointToPoint is compared before class.
//
// It orders; it never admits. Which interfaces the unauthenticated DLNA
// endpoint may bind at all is IsLANEligibleInterface's decision alone.
type lanPreference struct {
	// pointToPoint is Go's net.FlagPointToPoint: a link between two
	// endpoints, which carries no LAN multicast whatever address it has.
	// Go sets it from IFF_POINTOPOINT on macOS (every utun) and Linux (tun,
	// wg, ppp), and on Windows only for IF_TYPE_PPP and IF_TYPE_TUNNEL.
	// Wintun, the adapter Tailscale and WireGuard use there, is
	// IF_TYPE_PROP_VIRTUAL and gets no such flag, so on Windows it is the
	// address class that ranks it below the LAN.
	pointToPoint bool
	class        lanAddressClass
}

// lanPreferenceOf returns iface's lanPreference. It is meaningful only for
// an interface IsLANEligibleInterface accepted with the same addrs and opts.
func lanPreferenceOf(iface net.Interface, addrs []net.Addr, opts EligibilityOpts) lanPreference {
	p := lanPreference{pointToPoint: iface.Flags&net.FlagPointToPoint != 0, class: lanLinkLocalOnly}
	if opts.TsnetIfaceName != "" && iface.Name == opts.TsnetIfaceName {
		p.class = lanOtherUsable
	}
	for _, addr := range addrs {
		ip := ipFromAddr(addr)
		if ip == nil || !ip.IsPrivate() {
			continue
		}
		if ip.To4() != nil {
			p.class = lanPrivateIPv4
			break
		}
		p.class = min(p.class, lanOtherUsable)
	}
	return p
}

// better reports whether p ranks strictly above q.
func (p lanPreference) better(q lanPreference) bool {
	if p.pointToPoint != q.pointToPoint {
		return !p.pointToPoint
	}
	return p.class < q.class
}

// linkLocalTunnel reports whether p is a point-to-point interface with no
// address but a link-local one: a tunnel's own link, which reaches nothing
// on the LAN. The Mac this was measured on had six, each with only an fe80
// address, so an SSDP client bound to one cannot send IPv4 at all, and the
// first was enumerated ahead of en0.
func (p lanPreference) linkLocalTunnel() bool {
	return p.pointToPoint && p.class == lanLinkLocalOnly
}

// interfaceAddrs returns one interface's addresses.
type interfaceAddrs func(*net.Interface) ([]net.Addr, error)

// hostInterfaceAddrs is the interfaceAddrs the exported pickers use.
func hostInterfaceAddrs(ifi *net.Interface) ([]net.Addr, error) { return ifi.Addrs() }

// lanCandidate is one interface IsLANEligibleInterface accepted, with its
// lanPreference and whether it carries an IPv4 address (carriesIPv4).
type lanCandidate struct {
	iface *net.Interface
	pref  lanPreference
	ipv4  bool
}

// lanCandidates returns every interface in ifaces that IsLANEligibleInterface
// accepts, in the order given. An interface whose addresses cannot be read is
// left out, as it always was.
func lanCandidates(ifaces []net.Interface, addrsOf interfaceAddrs, opts EligibilityOpts) []lanCandidate {
	var out []lanCandidate
	for i := range ifaces {
		addrs, err := addrsOf(&ifaces[i])
		if err != nil {
			continue
		}
		if IsLANEligibleInterface(ifaces[i], addrs, opts) {
			// The element's address, not a loop-local copy's: no heap
			// escape per candidate, and ifaces outlives the call through
			// the pointers the multicast set returns (gemini-code-assist on
			// PR #328).
			out = append(out, lanCandidate{
				iface: &ifaces[i],
				pref:  lanPreferenceOf(ifaces[i], addrs, opts),
				ipv4:  carriesIPv4(addrs),
			})
		}
	}
	return out
}

// carriesIPv4 reports whether addrs hold an IPv4 address other than loopback
// and unspecified, a link-local 169.254/16 one included. A member whose only
// IPv4 address is public stays in the set, where the discovery clients run;
// cmd/bridge's firstLANIPv4OnInterface gives it no SSDP advertiser, whose
// address must be private or link-local (B687).
func carriesIPv4(addrs []net.Addr) bool {
	for _, addr := range addrs {
		if v4 := ipFromAddr(addr).To4(); v4 != nil && !v4.IsLoopback() && !v4.IsUnspecified() {
			return true
		}
	}
	return false
}

// pickLANInterface is PickLANEligibleInterface over a given enumeration: the
// candidate lanPreference ranks best, and the first in enumeration order
// among equals. On a host whose first eligible interface already ranks best
// that is the interface the picker always chose.
func pickLANInterface(ifaces []net.Interface, addrsOf interfaceAddrs, opts EligibilityOpts) (*net.Interface, error) {
	cands := lanCandidates(ifaces, addrsOf, opts)
	if len(cands) == 0 {
		return nil, errors.New("no LAN-eligible interface found")
	}
	best := cands[0]
	for _, c := range cands[1:] {
		if c.pref.better(best.pref) {
			best = c
		}
	}
	chosen := *best.iface
	return &chosen, nil
}

// pickAllLANInterfaces is PickAllLANEligibleInterfaces over a given
// enumeration: every candidate in enumeration order, less two kinds, each
// left out only where that leaves something, so a host with nothing else
// keeps them as it always did.
//
//   - A linkLocalTunnel, whenever anything else is eligible.
//   - Then a candidate with no IPv4 address (carriesIPv4), whenever one with
//     an IPv4 address remains. Every consumer of the set runs SSDP over IPv4
//     (udp4, 239.255.255.250:1900): the advertisers, which skip such a
//     member themselves, and the renderer and UPnP-upstream discovery
//     clients, which did not. On a Mac awdl0 and llw0 (fe80 only) each got
//     a client whose every M-SEARCH failed with `sendto: can't assign
//     requested address`; on Linux each docker veth (fe80 only) got one
//     whose sends went out into a port of a bridge (docker0) that is a
//     member with an IPv4 address of its own.
//
// The single picker ranks for the mDNS responder, which answers over IPv6
// as well, so its pick can be a member this rule leaves out: an IPv6-only
// LAN beside a tunnel holding a private IPv4, say.
func pickAllLANInterfaces(ifaces []net.Interface, addrsOf interfaceAddrs, opts EligibilityOpts) []*net.Interface {
	cands := lanCandidates(ifaces, addrsOf, opts)
	cands = withoutUnlessAll(cands, func(c lanCandidate) bool { return c.pref.linkLocalTunnel() })
	cands = withoutUnlessAll(cands, func(c lanCandidate) bool { return !c.ipv4 })
	var out []*net.Interface
	for _, c := range cands {
		out = append(out, c.iface)
	}
	return out
}

// withoutUnlessAll returns cands less those drop reports, in order, or cands
// unchanged when drop reports every one of them.
func withoutUnlessAll(cands []lanCandidate, drop func(lanCandidate) bool) []lanCandidate {
	if !slices.ContainsFunc(cands, func(c lanCandidate) bool { return !drop(c) }) {
		return cands
	}
	var kept []lanCandidate
	for _, c := range cands {
		if !drop(c) {
			kept = append(kept, c)
		}
	}
	return kept
}

func ipFromAddr(addr net.Addr) net.IP {
	switch v := addr.(type) {
	case *net.IPNet:
		return v.IP
	case *net.IPAddr:
		return v.IP
	}
	return nil
}
