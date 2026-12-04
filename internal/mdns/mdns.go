// Package mdns advertises the bridge on the local network as
// _onebit-bridge._tcp.local. so iOS clients can auto-discover on LAN.
//
// mDNS only works on the same broadcast domain (no routing across the
// internet, unlikely to traverse Tailscale reliably). It's a LAN
// convenience — once paired, the iOS app stores the Tailscale IP or
// public hostname for remote access. The TXT records include the
// advertised protocolVersion so the iOS client can refuse incompatible
// versions before even attempting a TLS handshake.
package mdns

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/hostname"
	"github.com/acoseac/1-bit-bridge/internal/logging"
	hcmdns "github.com/hashicorp/mdns"
)

var logger = logging.Component("mdns")

// Service is the Bonjour service type the bridge registers under.
// Underscore prefix is mandatory for DNS-SD service types.
const Service = "_onebit-bridge._tcp"

// defaultRebindInterval bounds how long a stale IP set can keep
// silencing the advertisement before the re-advertise loop
// notices and rebuilds. 60 s is the sweet spot — short enough
// that an operator switching networks (Wi-Fi roam, Ethernet plug,
// docking station) sees discovery work again within a minute,
// long enough that the rebuild cost (tear down + restart of the
// responder) doesn't fire on every spurious interface
// flap.
//
// The hazard this defends against is real: a responder's records
// snapshot the IP set when it is built, and it never re-binds.
// After 5 days uptime on a typical macOS dev machine the bridge
// was logging "advertising" while `dns-sd -B _onebit-bridge._tcp`
// found nothing — the cached sockets were tied to a now-gone IP.
const defaultRebindInterval = 60 * time.Second

// Advertiser wraps a running mDNS server. Close to stop advertising;
// safe for concurrent callers.
//
// Internally manages a re-advertise goroutine that watches for
// network-interface changes and rebuilds the underlying mDNS
// server when what it advertises would change (maybeRebind). The
// goroutine's lifetime is tied to Close().
type Advertiser struct {
	cfg      Config
	rebindMu sync.Mutex // guards server + running + closed against the rebind goroutine
	server   *responder
	running  advertisement // what server advertises; compared against a fresh one in maybeRebind
	closed   bool

	// ipSource returns the current advertise-eligible interface
	// IPs. Pluggable so tests can drive the rebind loop
	// deterministically without touching the host's network
	// state. Defaults to ipsForAdvertise() at Advertise() time.
	ipSource func() []net.IP

	// rebindInterval is how often the loop polls the IP source
	// for changes. Tests override to a small value; production
	// uses defaultRebindInterval.
	rebindInterval time.Duration

	done      chan struct{}
	closeOnce sync.Once
	closeErr  error
}

// Config controls what's advertised. InstanceName and Port are the only
// required fields; the rest are derived if empty.
type Config struct {
	// InstanceName is the human-friendly name shown in the iOS picker
	// (e.g. "Arsenie's 1-bit Bridge"). Spaces are allowed; control chars
	// and dots are stripped.
	InstanceName string

	// Port the bridge's HTTPS listener is bound to.
	Port int

	// Hostname advertised in the SRV record. If empty, os.Hostname is
	// used. Trailing dots stripped; ".local." appended for Bonjour
	// compliance. Either is published in the form hostname.ASCII gives
	// it, the form the certificate carries (advertisedHost). A host with
	// no name (none valid, or none read) publishes no host= and an SRV
	// target made of its address (srvTarget).
	Hostname string

	// HostnameSource yields the host's name where Hostname is empty, read at
	// each rebuild; nil is os.Hostname. cmd/bridge hands it the probe every
	// name the bridge certifies and advertises is read through
	// (advertise.ReportedHostname, backlog B744), so the responder publishes
	// the `.local` name /v1/health lists from the same read.
	HostnameSource func() (string, error)

	// ProtocolVersion is advertised in the TXT record as "pv=<N>" so
	// clients can version-gate at discovery time.
	ProtocolVersion int

	// LibraryName is advertised in the TXT record as "library=<name>"
	// so the iOS picker can display it alongside the instance name.
	LibraryName string

	// InterfaceSource yields the LAN-eligible network interface to
	// bind the mDNS multicast listener to. Called at the initial
	// advertise and on EVERY tick of the rebind loop, which rebuilds
	// when the interface it answers differs from the one the running
	// responder is pinned to, so a hotswap of the underlying LAN
	// adapter (Wi-Fi → Ethernet handoff, dock plug-in, etc.) reaches
	// the next tick without restarting the bridge. Per CodeRabbit on
	// PR #307 round-1 — the prior shape captured a static
	// `*net.Interface` at startup and let it go stale across rebinds.
	// Being called every minute, it must not log every failure it
	// answers with nil (cmd/bridge's `lanInterfaceSource` logs one per
	// streak).
	//
	// When the source returns nil, the responder's listeners join the
	// group with no interface (listenMDNS) and the OS picks
	// the multicast interface by default-route / metric. On
	// multi-homed Windows hosts with Tailscale (tunnel adapter
	// metric 5 < LAN adapter metric 30), the OS picks the Tailscale
	// tunnel — which doesn't carry multicast — so the bridge's
	// mDNS announcement never reaches the LAN and the iPhone's
	// Bonjour browser never finds the bridge.
	//
	// Production callers should pass a closure that wraps
	// `internal/dlna.PickLANEligibleInterface` (same picker used by
	// the SSDP advertiser and discovery client). On picker error
	// the closure returns nil — degrades to OS-default selection
	// (works fine on single-NIC hosts).
	//
	// `nil` source is also a valid input (preserves the OS-default
	// behavior end-to-end — useful for tests that don't care about
	// the interface bind).
	InterfaceSource func() *net.Interface
}

// Advertise starts advertising Service with the given config. Returns
// an error if the underlying UDP sockets can't be opened (typically a
// permissions issue on Linux without cap_net_bind).
//
// On success, spawns a background goroutine that polls the host's
// interfaces and the InterfaceSource every defaultRebindInterval (60 s)
// and rebuilds the underlying mDNS server when the interface picked or
// the addresses on it change, or any address when none is picked
// (maybeRebind) — a responder's records snapshot IPs at
// construction time and it never re-binds, so without this loop a Wi-Fi
// roam / Ethernet plug / docking-station handoff silently kills
// discovery until process restart.
// Goroutine stops on Close().
func Advertise(cfg Config) (*Advertiser, error) {
	return advertiseInternal(cfg, ipsForAdvertise, defaultRebindInterval, true /* spawn loop */)
}

// advertiseInternal is the shared core for Advertise() (production)
// and the package-internal test constructor. Splitting the seams out
// here lets tests inject a custom ipSource and a small
// rebindInterval without ever writing to Advertiser.ipSource after
// the rebind goroutine has started — the race detector caught that
// pattern, and a lock-on-every-read fix would have introduced
// contention against the (production) 60 s tick.
//
// `spawnLoop=false` is the test escape hatch: returns an Advertiser
// whose maybeRebind() the test drives manually, with no background
// goroutine. Production always passes true.
func advertiseInternal(cfg Config, ipSource func() []net.IP, interval time.Duration, spawnLoop bool) (*Advertiser, error) {
	if cfg.Port <= 0 || cfg.Port > 65535 {
		// Reject out-of-TCP-range ports up-front. The TXT record now
		// publishes `port=<int>` to clients, so an invalid value would
		// land in the Bonjour announcement and have iOS construct
		// unusable URLs from it.
		return nil, errors.New("mdns: Port must be in 1-65535")
	}
	if cfg.ProtocolVersion <= 0 {
		cfg.ProtocolVersion = 1
	}

	a := &Advertiser{
		cfg:            cfg,
		ipSource:       ipSource,
		rebindInterval: interval,
		done:           make(chan struct{}),
	}
	// Hold rebindMu for the initial rebuild too. `a` isn't published
	// yet so there's no real contention (rebindLoop isn't spawned
	// until below; Close can't reach a pre-publication Advertiser),
	// but taking the lock honors rebuildLocked's "caller MUST hold
	// a.rebindMu" contract unconditionally — a future refactor that
	// moves the goroutine spawn earlier can't silently turn this into
	// a race (the `*Locked` naming stays truthful).
	adv := a.advertisementNow()
	a.rebindMu.Lock()
	err := a.rebuildLocked(adv)
	a.rebindMu.Unlock()
	if err != nil {
		return nil, err
	}
	if spawnLoop {
		go a.rebindLoop()
	}
	return a, nil
}

// advertisement is what a running responder depends on: the interface
// its sockets are pinned to (nil: the OS picks) and the addresses its A,
// AAAA and TXT `ips=` records carry. rebuildLocked stands up exactly
// one, and maybeRebind rebuilds only when a fresh one is not the same.
type advertisement struct {
	iface *net.Interface
	ips   []net.IP
}

// advertisementOf returns the advertisement of a responder pinned to
// iface on a host whose advertisable addresses are ips, ifaceAddrs being
// iface's own: ips narrowed to ifaceAddrs, or all of ips when iface is
// nil or carries none of them (its addresses unread, or gone in a race
// with an adapter's teardown), so the responder still publishes
// something the next tick can correct.
//
// The narrowing is what keeps the records to addresses the listener can
// answer on: without it they announced every interface's, a Tailscale
// address on another adapter included, and a client resolved to one the
// bridge could not reply on (Gemini on PR #307 round-1).
func advertisementOf(ips []net.IP, iface *net.Interface, ifaceAddrs []net.Addr) advertisement {
	adv := advertisement{iface: iface, ips: ips}
	if iface != nil {
		if narrowed := filterIPsToAddrs(ips, ifaceAddrs); len(narrowed) > 0 {
			adv.ips = narrowed
		}
	}
	return adv
}

// same reports whether a and b make the same responder: one pinned to
// the same interface, by name and index (an adapter re-created under a
// new index has none of the old sockets' group memberships), carrying
// the same addresses in any order.
func (a advertisement) same(b advertisement) bool {
	if (a.iface == nil) != (b.iface == nil) {
		return false
	}
	if a.iface != nil && (a.iface.Index != b.iface.Index || a.iface.Name != b.iface.Name) {
		return false
	}
	return ipSetEqual(a.ips, b.ips)
}

// advertisementNow returns the advertisement a rebuild would make now:
// the ipSource's addresses, the InterfaceSource's pick, and that pick's
// own addresses. It takes no lock (both sources walk the host's
// interfaces), so the caller takes rebindMu after it.
func (a *Advertiser) advertisementNow() advertisement {
	ips := a.ipSource()
	var iface *net.Interface
	if a.cfg.InterfaceSource != nil {
		iface = a.cfg.InterfaceSource()
	}
	var ifaceAddrs []net.Addr
	if iface != nil {
		// Unreadable addresses leave nothing to narrow to, so the
		// advertisement carries all of ips, as it always did.
		ifaceAddrs, _ = iface.Addrs()
	}
	return advertisementOf(ips, iface, ifaceAddrs)
}

// rebuildLocked tears down the existing responder (if
// any) and stands a fresh one up making adv. The caller MUST hold
// a.rebindMu so concurrent rebinds and Close calls don't race the
// server pointer. Returns the error from newResponder when the new
// responder fails to start; in that case the previous one (none, at
// the first advertise) keeps running and the next tick retries.
func (a *Advertiser) rebuildLocked(adv advertisement) error {
	instance := sanitizeInstance(a.cfg.InstanceName)
	if instance == "" {
		instance = "1-bit Bridge"
	}
	// The SRV target and the TXT record are RecordsFor's, from the same
	// interface-narrowed set the A/AAAA records use, so the `ips=` hint
	// matches what the client would resolve anyway. The target carries the
	// trailing dot; host= the same name without it, as iOS reads it.
	rec := RecordsFor(a.cfg, adv.ips)

	svc, err := hcmdns.NewMDNSService(instance, Service, "", rec.Target, a.cfg.Port, adv.ips, rec.TXT)
	if err != nil {
		return fmt.Errorf("mdns: NewMDNSService: %w", err)
	}
	// Pin the multicast listeners to the operator-chosen interface
	// when available, the bridge's own responder in place of
	// hashicorp/mdns's server (backlog B769: on Linux it also answered
	// the questions arriving on the host's other interfaces). With no
	// interface the OS picks a default multicast interface — broken on
	// multi-homed Windows hosts with Tailscale (see
	// Config.InterfaceSource docblock), and still a valid input.
	srv, err := newResponder(svc, adv.iface, &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353},
		&net.UDPAddr{IP: net.ParseIP("ff02::fb"), Port: 5353})
	if err != nil {
		return fmt.Errorf("mdns: newResponder: %w", err)
	}
	if a.server != nil {
		// Best-effort shutdown of the previous responder; we already
		// have the replacement built so a close error here is
		// logged but not fatal — the new responder is the source of
		// truth for the next tick.
		if shutdownErr := a.server.close(); shutdownErr != nil {
			logger.Warn("mdns: shutdown previous server", "err", shutdownErr)
		}
	}
	a.server = srv
	a.running = advertisement{iface: adv.iface, ips: append([]net.IP(nil), adv.ips...)}
	return nil
}

// rebindLoop runs in a background goroutine for the lifetime of
// the Advertiser. Each tick it compares the advertisement a rebuild
// would make now with the running one and rebuilds the underlying
// mDNS server when they differ. Logs the rebuild so operators can
// correlate "discovery stopped working" reports against actual
// server-side action.
//
// Cheap when nothing changes: two walks of the host's interfaces (the
// ipSource's and the picker's) and an address-set compare. Expensive
// only on the (rare) tick that changes the advertisement: tears down
// and rebuilds the responder's listener pair, which costs a couple
// of UDP sockets.
func (a *Advertiser) rebindLoop() {
	t := time.NewTicker(a.rebindInterval)
	defer t.Stop()
	for {
		select {
		case <-a.done:
			return
		case <-t.C:
			a.maybeRebind()
		}
	}
}

// maybeRebind rebuilds the responder when the advertisement a rebuild
// would make now differs from the running one: another interface, or
// other addresses ON it. Until 2026-09-28 it compared the ipSource's
// full set, every up interface's addresses, so an address coming or
// going on an interface the responder is not pinned to (a tunnel, a
// docker veth per container start or stop) rebuilt it with the same
// records on the same interface.
func (a *Advertiser) maybeRebind() {
	fresh := a.advertisementNow()
	a.rebindMu.Lock()
	defer a.rebindMu.Unlock()
	if a.closed {
		return
	}
	if fresh.same(a.running) {
		return
	}
	if err := a.rebuildLocked(fresh); err != nil {
		// Don't touch running — the previous server is still
		// running (we only swap in rebuildLocked on success), so
		// a transient NewMDNSService failure leaves us no worse
		// off than before. Next tick retries.
		//
		// Same `ips` key + `ipsForLog` shaping the success log
		// uses so log-greppers can correlate rebind-attempt
		// sequences across success/failure ticks without learning
		// a per-callsite vocabulary (Qodo on PR #112).
		logger.Error("mdns: rebind failed; keeping previous advertisement",
			"err", err, "iface", ifaceForLog(fresh.iface), "ips", ipsForLog(fresh.ips))
		return
	}
	logger.Info("mdns: re-advertising on new interface set",
		"iface", ifaceForLog(a.running.iface), "ips", ipsForLog(a.running.ips))
}

// ifaceForLog names the interface for the `iface` log attribute:
// "" for none, where the responder lets the OS pick.
func ifaceForLog(iface *net.Interface) string {
	if iface == nil {
		return ""
	}
	return iface.Name
}

// ipSetEqual returns true when a and b cover the same IPs, ignoring
// order. Both inputs are typically small (<10 entries on a dev
// machine), so an O(N²) matched-tracking compare beats sorting and
// drops the per-IP String() + slice churn on the 60s rebind tick.
//
// A []bool matched-tracker, NOT a uint64 bitmask: Go masks 1<<j to
// j%64, so on a host with >64 advertise IPs (IPv6 privacy extensions
// / Docker bridge spam) a bitmask would alias index 64+ onto 0+ and
// report two different sets as equal — a *missed* network change, the
// dangerous direction. A false negative only costs a harmless extra
// rebuild. The []bool has no ceiling; one small slice per minute is
// negligible.
func ipSetEqual(a, b []net.IP) bool {
	if len(a) != len(b) {
		return false
	}
	matched := make([]bool, len(b))
	for _, ipA := range a {
		found := false
		for j, ipB := range b {
			if !matched[j] && ipA.Equal(ipB) {
				matched[j] = true
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// ipsForLog formats an IP slice for the `ips` log attribute —
// keeps the slog output readable without dumping the raw []net.IP.
func ipsForLog(ips []net.IP) []string {
	out := make([]string, 0, len(ips))
	for _, ip := range ips {
		out = append(out, ip.String())
	}
	return out
}

// filterIPsToAddrs returns the subset of `ips` among `addrs`, an
// interface's own addresses (advertisementOf's narrowing). Returning
// empty is a valid result, and advertisementOf answers it with the
// unfiltered set.
func filterIPsToAddrs(ips []net.IP, addrs []net.Addr) []net.IP {
	ifaceIPs := make(map[string]struct{}, len(addrs))
	for _, addr := range addrs {
		switch v := addr.(type) {
		case *net.IPNet:
			ifaceIPs[v.IP.String()] = struct{}{}
		case *net.IPAddr:
			ifaceIPs[v.IP.String()] = struct{}{}
		}
	}
	filtered := make([]net.IP, 0, len(ips))
	for _, ip := range ips {
		if _, ok := ifaceIPs[ip.String()]; ok {
			filtered = append(filtered, ip)
		}
	}
	return filtered
}

// Close stops the advertisement and the rebind loop. Safe to call
// multiple times and from concurrent goroutines. The responder's
// close tears down the UDP listeners but does NOT send TTL-0
// "goodbye" packets, so clients may see a stale entry until the
// record's TTL expires.
func (a *Advertiser) Close() error {
	if a == nil {
		return nil
	}
	a.closeOnce.Do(func() {
		// Stop the rebind goroutine first so it can't race the
		// server pointer below.
		close(a.done)
		a.rebindMu.Lock()
		defer a.rebindMu.Unlock()
		a.closed = true
		if a.server != nil {
			a.closeErr = a.server.close()
			a.server = nil
		}
	})
	return a.closeErr
}

// buildTXTRecords assembles the TXT records that Bonjour clients see.
// Each entry is "key=value". iOS parses pv (protocol version) first —
// if it doesn't match a supported range, the picker greys the service
// out before any TLS handshake.
//
// `host` and `port` are advertised explicitly so iOS can build the
// `https://<host>:<port>` URL directly from the TXT record without
// having to NWConnection-resolve the Bonjour service to its hostport
// form. iOS 26.4's `currentPath?.remoteEndpoint` doesn't reliably
// surface the resolved IP for Bonjour-bound connections (it stays in
// `.service(...)` form even at state `.ready` time on some
// configurations), which left the Add Bridge sheet's URL field
// blank. Putting `host` and `port` directly in TXT sidesteps the
// problem — DNS-SD has already resolved the SRV record to host+port
// by the time the browser hands us a result, so we're just exposing
// what's already known.
//
// `ips` lists the routable IP literals (the same interface-filtered
// set the A/AAAA records carry, minus link-local) so the client can
// race direct `https://<ip>:<port>` connections at discovery time and
// skip slow/flaky `.local` resolution, falling back to `host` when
// absent. See txtIPsValue for the filter + size cap.
//
// A host with no name (advertisedHost) publishes no `host`: its SRV
// target is a name made of its address, which no certificate names, so
// the client takes `ips`, or resolves the service itself (backlog B739's
// second round; it was localhost.local, which no certificate names either).
func buildTXTRecords(cfg Config, ips []net.IP) []string {
	out := []string{fmt.Sprintf("pv=%d", cfg.ProtocolVersion)}
	// host= and library= are free-text (operator-controlled for the
	// library name; hostname-derived for host) and were previously
	// appended UNCAPPED. hashicorp/mdns's NewMDNSService does NOT validate
	// TXT length, so an over-long value passes construction + Advertise
	// (reporting success) and then fails SILENTLY inside per-query
	// response encoding — killing LAN discovery with no startup signal.
	// Cap + log both here, matching the ips= field's pattern.
	if host, named := cfg.advertisedHost(); named {
		hostVal, hostDropped := cappedTXTValue(host, maxTXTValueLen)
		if hostDropped > 0 {
			logger.Info("mdns: host= TXT truncated to fit", "dropped", hostDropped)
		}
		out = append(out, "host="+hostVal)
	}
	out = append(out, fmt.Sprintf("port=%d", cfg.Port))
	if cfg.LibraryName != "" {
		libVal, libDropped := cappedTXTValue(cfg.LibraryName, maxTXTValueLen)
		if libDropped > 0 {
			logger.Info("mdns: library= TXT truncated to fit", "dropped", libDropped)
		}
		out = append(out, "library="+libVal)
	}
	if v, dropped := txtIPsValue(ips, maxTXTIPsValueLen); v != "" {
		out = append(out, "ips="+v)
		if dropped > 0 {
			logger.Info("mdns: ips= TXT truncated to fit", "dropped", dropped)
		}
	}
	// Each string is DNS presentation format to miekg/dns, which packs it:
	// a backslash escapes what follows it (`\X` is X, `\DDD` a byte) and a
	// lone one at the end is dropped. So a backslash is written `\\`, after
	// the caps above, which count the bytes the record carries. Unescaped, a
	// library named "AC\DC Live" was browsed as library="ACDC Live"
	// (measured 2026-09-27); sanitizeInstance does the same for the instance.
	for i := range out {
		out[i] = strings.ReplaceAll(out[i], `\`, `\\`)
	}
	return out
}

// maxTXTValueLen caps the byte length of a single free-text TXT VALUE
// (library name, hostname). A DNS-SD TXT string maxes at 255 bytes; the
// longest key here ("library=") eats 9, so 240 leaves comfortable
// headroom for the whole "key=value" entry. Mirrors maxTXTIPsValueLen's
// budget for the ips= list.
const maxTXTValueLen = 240

// cappedTXTValue truncates value to at most maxLen BYTES, cut back to a
// UTF-8 rune boundary so the emitted TXT string stays well-formed (a
// mid-rune cut would leave a partial multi-byte sequence a client's
// String decode would mangle). Returns the (possibly truncated) value +
// the number of bytes dropped (0 = untouched) so the caller can log
// truncation with the same cap-and-log pattern the ips= field uses.
// sanitizeInstance cuts the instance label with it too.
func cappedTXTValue(value string, maxLen int) (string, int) {
	if len(value) <= maxLen {
		return value, 0
	}
	cut := maxLen
	for cut > 0 && !utf8.RuneStart(value[cut]) {
		cut--
	}
	return value[:cut], len(value) - cut
}

// maxTXTIPsValueLen caps the comma-joined value of the `ips=` TXT key.
// A single DNS-SD TXT string is limited to 255 bytes; the "ips=" key
// prefix eats 4, so 240 leaves comfortable headroom. On the rare host
// with many addresses the list is truncated (clients tolerate a short
// or absent list and fall back to `.local`).
const maxTXTIPsValueLen = 240

// txtIPsValue builds the `ips=` value from the advertised IP set:
// global-unicast IPv4/IPv6 only, via net.IP.IsGlobalUnicast — which in a
// single idiom excludes link-local, loopback, unspecified, and multicast
// while keeping private IPv4 (10/8, 192.168/16, …) and IPv6 ULA
// (fc00::/7). This matches the global-unicast-only filtering of the
// /v1/health `endpoints` list and guarantees the documented contract at
// the emission boundary even if the input set ever broadens. Link-local
// matters most to exclude: IPv6 fe80::/10 needs a zone index the client
// can't map (an unscoped dial fails instantly with EINVAL); the A/AAAA
// records still carry link-local for standard mDNS resolution. The value
// is capped at maxLen bytes; `dropped` counts addresses skipped for the
// budget so the caller can log truncation. Returns "" when nothing
// qualifies.
func txtIPsValue(ips []net.IP, maxLen int) (value string, dropped int) {
	var b strings.Builder
	for _, ip := range ips {
		if ip == nil || !ip.IsGlobalUnicast() {
			continue
		}
		s := ip.String()
		need := len(s)
		if b.Len() > 0 {
			need++ // separating comma
		}
		if b.Len()+need > maxLen {
			dropped++
			continue
		}
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		b.WriteString(s)
	}
	return b.String(), dropped
}

// Records is what a responder publishes for its Config on a host whose
// advertised addresses are the ones given (RecordsFor): the SRV target,
// fully qualified, which is the name its A and AAAA answers carry, and
// the TXT record's strings, in DNS presentation format.
type Records struct {
	Target string
	TXT    []string
}

// RecordsFor returns the records a responder publishes for cfg over ips.
// rebuildLocked publishes exactly these.
func RecordsFor(cfg Config, ips []net.IP) Records {
	return Records{Target: srvTarget(cfg, ips), TXT: buildTXTRecords(cfg, ips)}
}

// srvTarget is the SRV target, fully qualified: the host's name the
// certificate carries (advertisedHost), or, for a host with no name, a
// name made of the first address its records carry (addressName). Never
// localhost.local (backlog B739's second round): the responder answers an
// address question for exactly its target, so it answered one for
// localhost.local, a name every machine takes for itself, with the
// bridge's address, to any device on the LAN that asked.
func srvTarget(cfg Config, ips []net.IP) string {
	if host, named := cfg.advertisedHost(); named {
		return host + "."
	}
	return addressName(ips) + ".local."
}

// addressName is the SRV target's label for a host with no name:
// onebit-bridge and the first IPv4 address of ips, its dots as hyphens
// (onebit-bridge-192-168-1-20); else the first IPv6 address in its
// expanded form, its colons as hyphens; else onebit-bridge alone. No other
// host on the link holds the address, so no other responder answers the
// name.
func addressName(ips []net.IP) string {
	const label = "onebit-bridge"
	for _, ip := range ips {
		if ip4 := ip.To4(); ip4 != nil {
			return label + "-" + strings.ReplaceAll(ip4.String(), ".", "-")
		}
	}
	for _, ip := range ips {
		if a, ok := netip.AddrFromSlice(ip); ok && a.Is6() {
			return label + "-" + strings.ReplaceAll(a.StringExpanded(), ":", "-")
		}
	}
	return label
}

// advertisedHost returns the hostname that the SRV record and host= will
// use, re-deriving it from `cfg.Hostname` (or cfg.HostnameSource, else
// os.Hostname, when blank) and
// applying the same first-label + ".local." normalization Advertise
// uses internally. Kept as a method on Config so the TXT-record
// builder doesn't have to duplicate the logic.
//
// The name is the one the certificate carries and /v1/health's `.local`
// endpoint names (hostname.ASCII, backlog B739): the app builds
// `https://<host>:<port>` from host= and checks the certificate against
// it. A name with non-ASCII characters is published in its IDNA ASCII
// form, and the responder answers an address question for exactly the
// name it publishes, so a client dialling that form resolves it here.
//
// named is false when the host has no name: one with no valid form, or one
// that cannot be read (`os.Hostname()` returning ("", nil) is rare but
// documented as possible on minimally-configured Linux containers). Such a
// host publishes no host= and an SRV target of its own (srvTarget), never
// a bare ".local", which would have made clients build URLs like
// `https://.local:7788` which are invalid, and no longer localhost.local,
// which no certificate names (B739's second round).
func (cfg Config) advertisedHost() (host string, named bool) {
	host = strings.TrimSuffix(cfg.Hostname, ".")
	if host == "" {
		read := os.Hostname
		if cfg.HostnameSource != nil {
			read = cfg.HostnameSource
		}
		if h, err := read(); err == nil {
			host = strings.TrimSuffix(h, ".")
		}
	}
	name, ok := hostname.ASCII(host)
	if !ok {
		return "", false
	}
	if i := strings.IndexByte(name, '.'); i > 0 {
		name = name[:i]
	}
	return name + ".local", true
}

// maxInstanceLen caps the Bonjour instance name, in BYTES: it is one DNS
// label, and a label holds 63 (RFC 1035 2.3.4, and RFC 6763 4.1.1 says so of
// the instance). hashicorp/mdns does not check it: NewMDNSService takes a
// longer one, Advertise succeeds and serve prints "mDNS: advertising as",
// and every answer to a browse then fails to pack with "dns: bad rdata", so
// the bridge is never discovered. The one trace was an INFO line per query,
// the library's own "[ERR] mdns: Failed to handle query: ... dns: bad
// rdata"; since the bridge's own responder (backlog B769), a Warn per query,
// "mdns: a query was not answered", with that error.
// Measured 2026-09-27 on a Linux LAN with hashicorp/mdns's client:
// 63 bytes packed, and a bridge named with 64 ASCII characters, or 22 CJK
// ones (66 bytes), was not found until this cut. The library name it comes
// from can be 256 runes; the TXT record's library= carries up to
// maxTXTValueLen bytes of it.
const maxInstanceLen = 63

// sanitizeInstance makes the library name a Bonjour instance name. It strips
// the characters Bonjour can't handle (dots confuse the label-splitting,
// control chars cause encoding errors), then cuts what is left to the
// maxInstanceLen bytes a DNS label holds, on a rune boundary, with no space
// left at its end, and logs the cut. The controls are every one the library
// name's entries strip, C0, DEL and C1, read as runes
// (config.WithoutControlCharacters, backlog B744: it kept the C1 ones).
//
// What it returns is DNS presentation format, not the label itself:
// hashicorp/mdns joins it into "<instance>._onebit-bridge._tcp.local." and
// miekg/dns packs that string, reading a backslash as an escape (`\X` is X,
// `\DDD` a byte). So each backslash is written `\\`, AFTER the cut, which
// counts the label's bytes. Unescaped, "AC\DC" went out as "ACDC", `\065`
// as "A", and a trailing backslash (a name's own, or one the cut left)
// escaped the dot after it and merged the instance into the service label:
// a different name, or one too long to pack (CodeRabbit on #1046).
func sanitizeInstance(s string) string {
	stripped := strings.ReplaceAll(config.WithoutControlCharacters(s), ".", "")
	instance, dropped := cappedTXTValue(strings.TrimSpace(stripped), maxInstanceLen)
	if dropped > 0 {
		instance = strings.TrimRightFunc(instance, unicode.IsSpace)
		logger.Info("mdns: instance name cut to fit a DNS label", "instance", instance, "dropped", dropped)
	}
	return strings.ReplaceAll(instance, `\`, `\\`)
}

// ipsForAdvertise returns the non-loopback IPv4/IPv6 addresses of every
// up interface, which advertisementOf narrows to the pinned interface's
// for the A/AAAA records (all of them are advertised only when nothing
// is pinned). Link-local addresses are included —
// mDNS/Bonjour is explicitly designed to work over link-local
// (fe80::/10 and 169.254.0.0/16) and excluding them would break
// discovery on IPv6-only or zero-config LANs. Returns nil if no usable
// interface is present; hashicorp/mdns will then advertise without A/AAAA
// records, which clients typically resolve via SRV+DNS instead.
func ipsForAdvertise() []net.IP {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []net.IP
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			var ip net.IP
			switch v := addr.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip == nil || ip.IsLoopback() {
				continue
			}
			out = append(out, ip)
		}
	}
	return out
}
