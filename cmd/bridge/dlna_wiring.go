package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/dlna"
	"github.com/acoseac/1-bit-bridge/internal/formatgate"
	bridgefs "github.com/acoseac/1-bit-bridge/internal/fs"
	"github.com/acoseac/1-bit-bridge/internal/integrity"
	"github.com/acoseac/1-bit-bridge/internal/logging"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/upnpproxy"
	"github.com/acoseac/1-bit-bridge/internal/version"
)

// dlnaLifecycle wraps DLNA MediaServer construction, start, and stop so
// `runServe` in main.go can hand off all DLNA orchestration with a
// single call. nil-safe: every method short-circuits when the
// underlying server isn't running (loopback-but-disabled / public-mode
// refusal / setup-failed) — call sites don't need explicit nil checks.
type dlnaLifecycle struct {
	server *dlna.Server
	log    *slog.Logger
}

// dlnaWiring is what the listener needs from the rest of the process,
// as one value rather than a parameter list.
//
// A struct for the reason analysisSweeper and autoOptimizeSweeper are
// one: the list had grown to eight and the next reader could no longer
// tell an argument from its neighbour at a call site. It is also what
// `Store` is doing here — three different jobs (the catalog adapter, the
// UPnP routing lookup, the relocation probe) behind one name.
type dlnaWiring struct {
	Cfg      *config.Config
	Store    *manifest.Store
	Resolver *bridgefs.Resolver
	// Artwork is the cover read path — see the note above.
	Artwork dlna.ArtworkSource
	UPnP    *upnpUpstreamLifecycle
	// VariantsDir is the LIVE effective variants directory (the same
	// closure every other consumer reads — `POST
	// /api/upscale/variants-dir` is hot, and a boot snapshot probes the
	// tree the operator moved away from). It feeds the request-time
	// relocation lookup the file handler falls back to; nil disables it,
	// leaving a moved sidecar as the 410 it was before.
	VariantsDir func() string
	Logger      *slog.Logger
	// SSDP is serve's one SSDP subsystem (B470 PR 5a1), which the
	// MediaServer MUST register with: every SSDP device of the process
	// shares its listeners on port 1900, where a second set would take
	// unicast M-SEARCHes meant for the first.
	// TestServeGivesTheMediaServerItsOneSSDPSubsystem reads the wiring.
	SSDP    *dlna.SSDPSubsystem
	Network *dlnaBootNetwork
	// Run is what the attempts of one serve share, never nil.
	Run *dlnaRun
}

// dlnaBootNetwork supplies a boot test's host: the interfaces and the
// addresses the MediaServer's own selection (the pick, the advertise set,
// the ServerURL) and its served addresses read, and the HTTP listener it
// holds. There is no seam for the selection itself, so a test runs the one
// production runs. A nil field retains the host's (net.Interfaces, each
// interface's Addrs, a bind of dlna.listenAddress).
type dlnaBootNetwork struct {
	Interfaces func() ([]net.Interface, error)
	Addrs      func(*net.Interface) ([]net.Addr, error)
	Listener   net.Listener
	// Listen hands out, in Listener's place, a listener for each attempt at
	// a start that binds one: an attempt that fails closes its own.
	Listen func() net.Listener
	// EndpointPasses is dlna.ServerConfig's: the passes a test asks for,
	// in place of the clock's. nil retains the clock.
	EndpointPasses <-chan func()
	// Waiting is told, before serve listens, that serve goes on trying to
	// start the MediaServer; ended is closed once it has stopped.
	Waiting func(ended <-chan struct{})
	// Search is the search for players, behind its own two switches, in
	// place of clients on the host's interfaces.
	Search dlnaSearchStarter
}

const (
	// dlnaRetryInterval is how often serve tries again to start a MediaServer
	// that found no network or did not start (B1981): as often as one that
	// runs reads its host (dlna's endpointPollInterval), since one listing of
	// the interfaces is cheap and nobody waits long for a network's first
	// half a minute.
	dlnaRetryInterval = 30 * time.Second
	// dlnaStartAttempts is how many starts may fail in a run of the bridge,
	// the first one included. An address that has just appeared can refuse a
	// bind for a moment (Windows shows one before it can be used), and a port
	// another program holds must not be tried for ever.
	dlnaStartAttempts = 10
)

// dlnaOutcome is how one attempt to start the MediaServer ended.
type dlnaOutcome int

const (
	dlnaOff         dlnaOutcome = iota // not asked for, refused, or out of attempts: final
	dlnaRunning                        // the lifecycle holds the server
	dlnaNoNetwork                      // nothing to serve on yet
	dlnaDidNotStart                    // the server was refused or did not start
)

// again reports whether serve makes another attempt after this one.
func (o dlnaOutcome) again() bool { return o == dlnaNoNetwork || o == dlnaDidNotStart }

// dlnaRun is what the attempts of one serve share.
type dlnaRun struct {
	leftOut *publicLeftOutNote // the first attempt's, said once for all of them
	missed  string             // why the last attempt without a network had none
	failed  int                // how many starts have failed
}

// noNetwork answers an attempt that found nothing to serve on yet. It says why
// unless the last such attempt ended the same way: a line every half a minute
// would fill the log.
func (r *dlnaRun) noNetwork(log *slog.Logger, why string, attrs ...any) (*dlnaLifecycle, dlnaOutcome) {
	if why != r.missed {
		r.missed = why
		log.Warn("DLNA has not started — "+why+"; the bridge keeps looking", attrs...)
	}
	return &dlnaLifecycle{log: log}, dlnaNoNetwork
}

// didNotStart answers an attempt whose step failed with err, the last of a run
// once dlnaStartAttempts have. A start that serve's own stop cut short, whose
// ctx has ended, did not fail.
func (r *dlnaRun) didNotStart(ctx context.Context, log *slog.Logger, step string, err error) (*dlnaLifecycle, dlnaOutcome) {
	lc := &dlnaLifecycle{log: log}
	if ctx.Err() != nil {
		return lc, dlnaDidNotStart
	}
	r.missed = "" // there was a network: the next miss is news again
	if r.failed++; r.failed < dlnaStartAttempts {
		log.Warn("DLNA did not start — "+step+" failed; the bridge tries again", slog.String("err", err.Error()))
		return lc, dlnaDidNotStart
	}
	log.Warn("DLNA disabled — "+step+" failed", slog.String("err", err.Error()))
	return lc, dlnaOff
}

// keepTryingDLNA makes one attempt after another, dlnaRetryInterval apart,
// until one answers not to try again, for a serve whose first attempt asked for
// it (B1981). An attempt runs on the context it was given, serve's: stop ends
// the wait between two attempts, lets one under way finish, and returns once no
// other can begin.
func keepTryingDLNA(ctx context.Context, network *dlnaBootNetwork, attempt func() (again bool)) (stop func()) {
	waiting, cancel := context.WithCancel(ctx)
	ended := make(chan struct{})
	clock := time.Tick(dlnaRetryInterval)
	var passes <-chan func()
	if network != nil && network.EndpointPasses != nil {
		clock, passes = nil, network.EndpointPasses
	}
	if network != nil && network.Waiting != nil {
		network.Waiting(ended)
	}
	go func() {
		defer close(ended)
		for again := true; again; {
			done := func() {}
			select {
			case <-waiting.Done():
				return
			case <-clock:
			case done = <-passes:
			}
			again = waiting.Err() == nil && attempt()
			done()
		}
	}()
	return func() {
		cancel()
		<-ended
	}
}

// startDLNAIfEnabled is the single chokepoint for DLNA wiring. Routes
// the operator's `cfg.DLNA.Enabled` + deployment-mode posture through
// `dlna.ShouldEnableDLNA` (the load-bearing safety gate that refuses
// in public mode), then constructs + starts the server.
//
// It is one attempt, which serve makes again while the answer asks for it
// (dlnaOutcome.again, B1981). Whether the MediaServer may run, and on which
// interface and address, is decided here, at every attempt, and nowhere else.
//
// Returns a nil-safe *dlnaLifecycle in all paths — caller defers
// `.Stop(ctx)` without a nil check. Failure to start (port in use,
// SSDP bind error) is logged at WARN level and the bridge continues
// without DLNA; this matches the project's "additive features fail
// open" convention (lossy fallback, never crash the bridge over an
// optional capability).
//
// Only dlnaRunning has the api.Server wiring advertise `dlnaServer` in
// /v1/health.features.
//
// `artwork` is the cover read path the listener mounts as
// `/dlna/artwork/{key}` and the CDS advertises as `<upnp:albumArtURI>` —
// the api server, whose ServeArtwork IS `/v1/artwork/{key}`. Passed in
// rather than looked up so the api package stays un-imported here and the
// two listeners provably serve one function. nil leaves both off.
func startDLNAIfEnabled(ctx context.Context, w dlnaWiring) (*dlnaLifecycle, dlnaOutcome) {
	cfg, store, resolver := w.Cfg, w.Store, w.Resolver
	artwork, upnpLC, logger := w.Artwork, w.UPnP, w.Logger
	variantsDir := w.VariantsDir
	// Deployment posture → typed mode.
	var mode dlna.DeploymentMode
	if cfg.IsPublic() {
		mode = dlna.DeploymentPublic
	} else {
		mode = dlna.DeploymentLoopback
	}
	dlnaCfg := dlna.DLNAConfig{Enabled: cfg.DLNA.Enabled}
	ok, reason := dlna.ShouldEnableDLNA(dlnaCfg, mode)
	if ok && cfg.DirectMedia.HostedTenant {
		// The file route serves the library outside the byte routes'
		// guard, which holds a hosted tenant's whole library (B1004 PR 3h).
		ok, reason = false, "the hosted-tenant library hold is on (directMedia.hostedTenant)"
	}
	if !ok {
		// Only log at .info level when the operator explicitly
		// asked for DLNA — silently skipping the unconfigured
		// default is the right default behaviour.
		if cfg.DLNA.Enabled {
			logger.Warn("DLNA refused", slog.String("reason", reason))
		}
		return &dlnaLifecycle{log: logger.With(slog.String("component", "dlna"))}, dlnaOff
	}

	dlnaLog := logger.With(slog.String("component", "dlna"))
	run := w.Run
	later := run.leftOut != nil
	if !later {
		run.leftOut = &publicLeftOutNote{log: dlnaLog}
	}

	// Pick a LAN-eligible interface for SSDP multicast. DLNA serves the
	// home network only (backlog B48): the listener and SSDP serve only
	// the LAN-eligible interfaces' private and link-local addresses (dlna's
	// servedAddrs), so a tailnet peer is refused whatever listenAddress
	// binds, and so is a connection on a LAN interface's public address
	// (B687). The one public address DLNA serves is an IP literal
	// listenAddress pins (dlna.PinnedPublicAddress), the operator's
	// opt-in, whose one advertiser runs on the interface that holds it,
	// eligible or not, with no pick: a host whose only network is public
	// is served only that way.
	// `cfg.DLNA.AllowTsnet` is reserved and read by nothing: a real
	// opt-in would need the live tsnet interface name, passed here and
	// to what the listener serves, and none exists. Phase 0 confirmed
	// SSDP doesn't traverse the Tailscale tunnel, so the cross-network
	// path is PR 5+6's bridge-mediated discovery rather than
	// tsnet-bound SSDP. `TsnetIfaceName` stays empty, which keeps the
	// picker on LAN-only interfaces (since 2026-09-28: until then
	// Tailscale's fd7a:115c:a1e0::/48 address admitted its interface
	// anyway).
	//
	// The host is listed once, and the pick, the advertise set and the
	// fallback ServerURL all read that listing: the host's own, or a boot
	// test's (dlnaBootNetwork), which runs this same selection.
	list, addrs := net.Interfaces, (*net.Interface).Addrs
	if w.Network != nil && w.Network.Interfaces != nil {
		list = w.Network.Interfaces
	}
	if w.Network != nil && w.Network.Addrs != nil {
		addrs = w.Network.Addrs
	}
	ifaces, listErr := list()
	if listErr != nil {
		return run.noNetwork(dlnaLog, "the interfaces could not be listed", slog.String("err", listErr.Error()))
	}

	listenAddr := cfg.DLNA.EffectiveDLNAListenAddress()
	port := portFromListenAddr(listenAddr)
	rawHost, _, splitErr := net.SplitHostPort(listenAddr)
	bindWildcard := splitErr != nil || isWildcardHost(rawHost)
	pin := dlna.PinnedPublicAddress(listenAddr)

	// An address dlna.listenAddress names, a private one like the pin, is
	// waited for: with another interface up, a bind to one this host does not
	// hold yet would only fail, and use up an attempt (B1981).
	var iface *net.Interface
	if named := dlna.ListenLiteral(listenAddr); named.IsValid() && !named.IsLoopback() {
		if iface = interfaceHolding(ifaces, addrs, named); iface == nil {
			return run.noNetwork(dlnaLog, "no interface of this host holds the address dlna.listenAddress names")
		}
	}
	if !pin.IsValid() {
		var ifaceErr error
		if iface, ifaceErr = dlna.PickLANEligibleInterfaceOf(ifaces, addrs, dlna.EligibilityOpts{}); ifaceErr != nil {
			return run.noNetwork(dlnaLog, "no LAN-eligible interface", slog.String("err", ifaceErr.Error()))
		}
	}

	// Multi-interface SSDP advertise set (wildcard bind only; extracted
	// to keep this function's cognitive complexity in check — Sonar S3776
	// on PR #328). Gathered BEFORE the fallback ServerURL so an IPv6-only
	// FIRST interface can't false-bail startup when a LATER interface has
	// a usable IPv4 (CodeRabbit on PR #328). Both announce a private or
	// link-local IPv4 address alone, and say once if they leave out
	// another (leftOut, B687). A later attempt gathers without a line and
	// says what it leaves out, and skips, only where it goes on to start a
	// server: a miss every half a minute is silent (B1981).
	leftOut, lines := run.leftOut, dlnaLog
	if later {
		lines = slog.New(slog.DiscardHandler)
		leftOut = &publicLeftOutNote{log: lines}
	}
	endpoints := gatherAdvertiseEndpoints(bindWildcard, ifaces, addrs, port, leftOut, lines)

	// Resolve the fallback ServerURL renderers dial for /dlna/file/ + SOAP
	// control. Prefer a gathered endpoint's IP (any interface with a LAN
	// IPv4), then a pinned bind host, then the picked interface's LAN IPv4
	// as a last resort. There is no network for DLNA yet only when NONE yield
	// a dialable host: a public IPv4 address is never the fallback.
	serverURL, urlErr := deriveServerURL(rawHost, bindWildcard, port, endpoints, iface, addrs, leftOut)
	if urlErr != nil {
		return run.noNetwork(dlnaLog, "couldn't resolve a dialable server URL",
			slog.String("iface", iface.Name),
			slog.String("err", urlErr.Error()))
	}
	if later {
		gatherAdvertiseEndpoints(bindWildcard, ifaces, addrs, port, run.leftOut, dlnaLog)
	}

	// UDN derived from a hash of (DataDir, FriendlyName) — stable
	// across restarts so renderers don't re-add us, distinct between
	// two bridges on the same LAN (different DataDir).
	udn := deriveDLNAUDN(cfg.DataDir, cfg.DLNA.EffectiveDLNAFriendlyName())

	// Telemetry ring buffer (1000 entries ≈ 200 KB) unless operator
	// opted out. Optional in production; load-bearing for vendor-
	// profile refinement during early field rollout.
	var telemetry *dlna.TelemetryStore
	if cfg.DLNA.EffectiveDLNATelemetryEnabled() {
		telemetry = dlna.NewTelemetryStore(0) // 0 → DefaultTelemetryCapacity
	}

	// The view that declares no gated format: a renderer is offered no
	// WavPack or Monkey's Audio file (backlog B489).
	library := newManifestLibraryAdapter(store, resolver, cfg.LibraryRoots, formatgate.Set{}, dlnaLog)

	// UPnP-routed file-handler fast-path: when the upnpUpstream feature is
	// wired AND its SSDP discovery has a host resolver to hand out, the
	// dlna file handler proxies upstream bytes (e.g. from a Chord 2Go)
	// instead of 404'ing on a non-existent local file. The `manifestStore`
	// implements `upnpproxy.RoutingLookup` via its `GetUPnPRouting`; we
	// pair that with a `*upnpproxy.Proxy` constructed from the upstream
	// lifecycle's host resolver. Both nil → legacy filesystem-only
	// behaviour. Per the post-pair-A operator verification of PR #732.
	var dlnaUPnPRouting upnpproxy.RoutingLookup
	var dlnaUPnPProxy *upnpproxy.Proxy
	if upnpLC != nil {
		if hr := upnpLC.HostResolver(); hr != nil {
			dlnaUPnPRouting = store
			dlnaUPnPProxy = upnpproxy.New(hr, dlnaLog)
		}
	}
	library.noProxy = dlnaUPnPProxy == nil

	// What the start read once, read again (B1820): the same listing, pick
	// and URLs over the addresses each interface has now. A read that fails
	// says nothing of the address it hides, so it fails the whole reading. A
	// pinned bind keeps the one it was given.
	var current func() ([]dlna.AdvertiseEndpoint, error)
	if bindWildcard {
		current = func() ([]dlna.AdvertiseEndpoint, error) {
			ifaces, err := list()
			held := make(map[int][]net.Addr, len(ifaces))
			for i := 0; i < len(ifaces) && err == nil; i++ {
				held[ifaces[i].Index], err = addrs(&ifaces[i])
			}
			if err != nil {
				return nil, err
			}
			// The line for a skipped interface is the start's: a reading
			// every half a minute would repeat it as often.
			addrs := func(i *net.Interface) ([]net.Addr, error) { return held[i.Index], nil }
			return gatherAdvertiseEndpoints(true, ifaces, addrs, port, run.leftOut, slog.New(slog.DiscardHandler)), nil
		}
	}

	var listener net.Listener
	var interfaces func() ([]net.Interface, error)
	var passes <-chan func()
	if w.Network != nil {
		listener = w.Network.Listener
		if w.Network.Listen != nil {
			listener = w.Network.Listen()
		}
		interfaces = w.Network.Interfaces
		passes = w.Network.EndpointPasses
	}
	srv, err := dlna.NewServer(dlna.ServerConfig{
		Listener:           listener,
		Interfaces:         interfaces,
		InterfaceAddresses: addrs,
		Library:            library,
		UPnPRouting:        dlnaUPnPRouting,
		UPnPProxy:          dlnaUPnPProxy,
		Artwork:            artwork,
		VariantLocator:     newDLNAVariantLocator(store, variantsDir, dlnaLog),
		UDN:                udn,
		FriendlyName:       cfg.DLNA.EffectiveDLNAFriendlyName(),
		Manufacturer:       "1-bit",
		ManufacturerURL:    "https://1-bit.app",
		ModelDescription:   "1-bit Bridge DLNA MediaServer",
		ModelName:          "1-bit-bridge",
		ModelNumber:        version.ServerVersion,
		ListenAddress:      listenAddr,
		ServerURL:          serverURL,
		Interface:          iface,
		AdvertiseEndpoints: endpoints,
		CurrentEndpoints:   current,
		EndpointPasses:     passes,
		TelemetryStore:     telemetry,
		Logger:             dlnaLog,
		SSDP:               w.SSDP,
	})
	if err != nil {
		return run.didNotStart(ctx, dlnaLog, "NewServer", err)
	}

	if err := srv.Start(ctx); err != nil {
		// Defensive teardown — `dlna.Server.Start` cleans up its own
		// partial bind on failure (HTTP listener torn down if SSDP
		// fails mid-init), but a future implementation might miss
		// a step. Calling Stop on a partially-initialized server is
		// a guaranteed no-op (Stop is idempotent + nil-safe), so
		// the cost is zero and the safety net is real. Per
		// CodeRabbit Major on PR #303.
		stopCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
		_ = srv.Stop(stopCtx)
		cancel()
		return run.didNotStart(ctx, dlnaLog, "Start", err)
	}

	dlnaLog.Info("DLNA MediaServer started",
		slog.String("listenAddress", listenAddr),
		slog.String("serverURL", serverURL),
		slog.String("interface", iface.Name),
		slog.String("udn", udn),
		slog.String("friendlyName", cfg.DLNA.EffectiveDLNAFriendlyName()))

	return &dlnaLifecycle{server: srv, log: dlnaLog}, dlnaRunning
}

// newServeSSDP returns serve's one SSDP subsystem (B470 PR 5a1), with no
// registration and no socket: the MediaServer registers with it
// (dlnaWiring.SSDP), and so will every other SSDP device serve advertises.
// ctx is serve's: its cancellation stops the subsystem's readers and every
// device's announcements and answers; the subsystem's Close, which runServe
// defers, withdraws them. It is the only place cmd/bridge builds one.
func newServeSSDP(ctx context.Context, logger *slog.Logger, network *dlna.SSDPNetwork) *dlna.SSDPSubsystem {
	return dlna.NewSSDPSubsystem(ctx, dlna.SSDPSubsystemOptions{
		Logger:  logger.With(slog.String("component", "dlna")),
		Network: network,
	})
}

// Stop tears down the DLNA server with the given context deadline.
// Safe to call on a nil-server lifecycle (the disabled / failed-to-
// start paths return a zero-value lifecycle).
func (d *dlnaLifecycle) Stop(ctx context.Context) {
	if d == nil || d.server == nil {
		return
	}
	if err := d.server.Stop(ctx); err != nil {
		d.log.Warn("DLNA shutdown error", slog.String("err", err.Error()))
	}
}

// gatherAdvertiseEndpoints builds the per-interface SSDP advertise set.
// When the HTTP listener binds wildcard (the common ":7790" /
// "0.0.0.0:7790" case) it announces on EVERY LAN-eligible interface with
// a per-interface LOCATION URL so a renderer on a secondary subnet
// (Ethernet + Wi-Fi, bridged hosts) can both discover us AND reach the
// description / file URLs from its own subnet. A pinned bind host targets
// a single interface by definition, so it returns nil and the server
// falls back to its single-advertiser path (Interface + ServerURL).
//
// One endpoint per member of the multicast set, in the set's order, on the
// member's FIRST IPv4 address that is private or link-local
// (firstLANIPv4OnInterface): a member with aliases is advertised once, on
// the first, and a self-assigned 169.254 address counts like any other. A
// member's public IPv4 address is never its LOCATION, wherever the member
// lists it (B687: a public address it listed first was, and the listener
// served it), and a member with no private or link-local IPv4 address (an
// IPv6-only one, or one whose only IPv4 address is public) is skipped
// rather than advertised on an address the listener refuses. leftOut says
// once that a member's IPv4 address was left out.
//
// ifaces is the one listing of the host the wiring reads, and addrsOf reads
// each interface's addresses: the host's, or a boot test's.
func gatherAdvertiseEndpoints(bindWildcard bool, ifaces []net.Interface, addrsOf func(*net.Interface) ([]net.Addr, error),
	port int, leftOut *publicLeftOutNote, log *slog.Logger) []dlna.AdvertiseEndpoint {
	if !bindWildcard {
		return nil
	}
	return advertiseEndpointsOf(dlna.PickAllLANEligibleInterfacesOf(ifaces, addrsOf, dlna.EligibilityOpts{}), addrsOf, port, leftOut, log)
}

// advertiseEndpointsOf is gatherAdvertiseEndpoints over a given multicast set,
// whose members' addresses addrsOf reads, so a test can hand it interfaces of
// its own instead of the host's.
func advertiseEndpointsOf(members []*net.Interface, addrsOf func(*net.Interface) ([]net.Addr, error),
	port int, leftOut *publicLeftOutNote, log *slog.Logger) []dlna.AdvertiseEndpoint {
	var endpoints []dlna.AdvertiseEndpoint
	for _, ai := range members {
		ip, left, ipErr := firstLANIPv4OnInterface(ai, addrsOf)
		if left {
			leftOut.note()
		}
		if ipErr != nil {
			log.Debug("DLNA SSDP: skipping interface with no private or link-local IPv4",
				slog.String("iface", ai.Name),
				slog.String("err", ipErr.Error()))
			continue
		}
		endpoints = append(endpoints, dlna.AdvertiseEndpoint{
			Interface: ai,
			ServerURL: fmt.Sprintf("http://%s:%d", ip.String(), port),
		})
	}
	return endpoints
}

// deriveServerURL resolves the fallback ServerURL the bridge advertises
// (LOCATION's host on the single-advertiser path, and the serverURLFunc
// fallback when a renderer's Host header is empty). Priority:
//
//  1. Pinned bind host ("192.168.1.42:7790") → advertise exactly that,
//     a public address among them only as the operator's opt-in
//     (dlna.PinnedPublicAddress).
//  2. Wildcard bind with ≥1 gathered endpoint → the first endpoint's URL
//     (its IP is already a private or link-local IPv4; this is what lets an
//     IPv6-only FIRST interface not block startup — CodeRabbit on PR #328).
//  3. Wildcard bind, no endpoints → the picked interface's private or
//     link-local IPv4 as a last resort (firstLANIPv4OnInterface, every
//     address read, one it leaves out said once through leftOut); errors
//     when even that has none, never falling back to a public address
//     (B687).
//
// addrsOf reads an interface's addresses: (*net.Interface).Addrs, or a
// test's own.
func deriveServerURL(rawHost string, bindWildcard bool, port int, endpoints []dlna.AdvertiseEndpoint, iface *net.Interface,
	addrsOf func(*net.Interface) ([]net.Addr, error), leftOut *publicLeftOutNote) (string, error) {
	if !bindWildcard {
		// JoinHostPort brackets IPv6; URL.String escapes a link-local
		// zone's percent sign so the advertised URL parses back to it.
		u := url.URL{Scheme: "http", Host: net.JoinHostPort(rawHost, strconv.Itoa(port))}
		return u.String(), nil
	}
	if len(endpoints) > 0 {
		return endpoints[0].ServerURL, nil
	}
	ip, left, err := firstLANIPv4OnInterface(iface, addrsOf)
	if left {
		leftOut.note()
	}
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("http://%s:%d", ip.String(), port), nil
}

// firstLANIPv4OnInterface returns the first IPv4 address bound to iface, as
// addrsOf lists them, of a class the DLNA listener serves
// (dlna.IsLANClassAddress: RFC 1918, or a self-assigned 169.254 one), and
// whether iface also carries a global unicast address of another class,
// left out: public IPv4 or IPv6, or a tailnet address (B687). Every
// address is read, so one left out after the address returned is reported
// too. Returns an error when iface carries no private or link-local IPv4
// address — caller treats that as "DLNA can't advertise a usable URL", and
// skips the interface or the startup.
func firstLANIPv4OnInterface(iface *net.Interface, addrsOf func(*net.Interface) ([]net.Addr, error)) (ip net.IP, leftOut bool, err error) {
	if iface == nil {
		return nil, false, errors.New("nil interface")
	}
	addrs, err := addrsOf(iface)
	if err != nil {
		return nil, false, err
	}
	for _, a := range addrs {
		addr, ok := netip.AddrFromSlice(ipOfAddr(a))
		if !ok {
			continue
		}
		addr = addr.Unmap()
		switch {
		case dlna.IsLANClassAddress(addr):
			if ip == nil && addr.Is4() {
				ip = net.IP(addr.AsSlice())
			}
		case addr.IsGlobalUnicast():
			leftOut = true
		}
	}
	if ip == nil {
		return nil, leftOut, fmt.Errorf("no private or link-local IPv4 address on interface %s", iface.Name)
	}
	return ip, leftOut, nil
}

// ipOfAddr is the IP address of an interface address, nil for one that is
// not an IP.
func ipOfAddr(a net.Addr) net.IP {
	switch v := a.(type) {
	case *net.IPNet:
		return v.IP
	case *net.IPAddr:
		return v.IP
	}
	return nil
}

// isWildcardHost reports whether a dlna.listenAddress host binds every
// address: none (":7790"), or the unspecified address however it is spelled
// ("0.0.0.0", "::", "::0", "0:0:0:0:0:0:0:0", "::ffff:0.0.0.0"). Writing the
// wildcard out names no address, a public one least of all (B687): until
// then a spelling other than "0.0.0.0" and "::" read as a pin, advertised as
// "http://[::0]:7790", which no renderer can dial.
func isWildcardHost(host string) bool {
	if host == "" {
		return true
	}
	a, err := netip.ParseAddr(host)
	return err == nil && a.WithZone("").Unmap().IsUnspecified()
}

// interfaceHolding is the first interface of ifaces, in the order listed,
// that holds the address a (unmapped and without a zone, as
// dlna.PinnedPublicAddress gives it), or nil: where the advertiser of a
// listener pinned to a runs, whatever its eligibility.
func interfaceHolding(ifaces []net.Interface, addrsOf func(*net.Interface) ([]net.Addr, error), a netip.Addr) *net.Interface {
	for i := range ifaces {
		addrs, err := addrsOf(&ifaces[i])
		if err != nil {
			continue
		}
		for _, ia := range addrs {
			if b, ok := netip.AddrFromSlice(ipOfAddr(ia)); ok && b.Unmap().WithZone("") == a {
				return &ifaces[i]
			}
		}
	}
	return nil
}

// publicLeftOutNote says, once per run of the bridge and without the address, that
// the MediaServer's selection left out an address of an interface it
// looked at because the address is neither private nor link-local: a public
// IPv4 or IPv6 one, or a tailnet address (B687). The advertise set and the fallback
// ServerURL read every address of the interfaces they look at, and
// whichever finds one first says it. Nothing says it again: the served
// addresses leave such an address out whenever they are read, with no line
// of their own, and a connection or an M-SEARCH refused on one is the
// listener's line (it names the address, which is this host's own).
type publicLeftOutNote struct {
	log  *slog.Logger
	said bool
}

// note writes the line the first time it is called.
func (n *publicLeftOutNote) note() {
	if n.said {
		return
	}
	n.said = true
	n.log.Info("DLNA leaves out an address of a LAN interface that is neither private nor link-local: "+
		"it announces and serves only this host's private, link-local and loopback addresses",
		slog.String("hint", "to serve a public address, name it in dlna.listenAddress: "+
			"anyone who can reach that address can then browse and stream the library without signing in"))
}

// portFromListenAddr extracts the port number from a ":7790" or
// "0.0.0.0:7790"-shaped listen address. Returns 7790 on parse failure
// (matches the default and produces a usable ServerURL even if the
// operator's value is malformed; the listener itself will surface the
// real error).
func portFromListenAddr(addr string) int {
	_, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return 7790
	}
	var port int
	if _, err := fmt.Sscanf(portStr, "%d", &port); err != nil || port <= 0 {
		return 7790
	}
	return port
}

// deriveDLNAUDN produces a stable UPnP unique device name (UDN) for
// this bridge by hashing the data directory + friendly name. Format:
// "uuid:<8>-<4>-<4>-<4>-<12>". The hash content choice is deliberate:
// DataDir uniquely identifies a bridge install (operators don't run
// two bridges out of the same dir); FriendlyName provides a stable
// secondary tag so renaming a bridge re-registers it as a new device
// on the renderer side (intuitive behaviour for the operator —
// "renamed it, looks like a new device, that's expected").
func deriveDLNAUDN(dataDir, friendlyName string) string {
	h := sha256.Sum256([]byte(dataDir + "\x00" + friendlyName))
	hexStr := hex.EncodeToString(h[:16]) // 32 hex chars = 128 bits, matches UUID width
	return fmt.Sprintf("uuid:%s-%s-%s-%s-%s",
		hexStr[0:8], hexStr[8:12], hexStr[12:16], hexStr[16:20], hexStr[20:32])
}

// -----------------------------------------------------------------------------
// manifest.Store → dlna.LibrarySource adapter
// -----------------------------------------------------------------------------

// manifestLibraryAdapter implements dlna.LibrarySource on top of the
// bridge's existing manifest.Store + bridgefs.Resolver. Caches the
// per-library TrackInfo slice for `cacheTTL` so a back-to-back Browse
// burst from a single renderer doesn't re-walk the entire library on
// every SOAP call.
//
// Cache invalidation: time-based only (TTL). Mid-cache scans that add
// or remove tracks become visible to renderers within TTL — a 30 s
// window is below most renderers' patience for "where's that new
// track" complaints and well above the SOAP burst frequency.
type manifestLibraryAdapter struct {
	store        *manifest.Store
	resolver     *bridgefs.Resolver
	libraryRoots []string
	// view is the client format gate's view the adapter lists (backlog
	// B489): the ContentDirectory's declares no gated format, since a
	// renderer cannot say it plays WavPack or Monkey's Audio and most play
	// neither; the loopback track route's declares every format, since
	// the MPD beside the bridge is handed a file as it is and decodes it
	// with its own plugins, and the app that casts a track there is one
	// that was served it.
	view formatgate.Set
	// Resolver-miss tracks backed by an upstream UPnP MediaServer (e.g.
	// a Chord 2Go's microSD card) are kept in the cache with an empty
	// `AbsolutePath` sentinel — the dlna file handler's upnp fast-path
	// proxies the bytes BEFORE the file handler opens `servePath`. Membership
	// resolved per rebuild from a single `AllUPnPRoutingPaths` bulk
	// read (previously a per-track `GetUPnPRouting` point query that
	// N+1'd under the 10 s rebuild context deadline — Gemini HIGH on
	// PR #356).
	//
	// noProxy leaves out each of those tracks that has no file here: the
	// MediaServer runs without the proxy that would play it, as one does
	// whose network came after the import from other media servers looked
	// for one (B1981).
	noProxy bool
	log     *slog.Logger

	// `mu` guards the cached* slots for reads (Snapshot path) and the
	// cachedAt timestamp. Brief — held only for the slot copy / read.
	mu           sync.Mutex
	cachedList   []dlna.TrackInfo
	cachedByID   map[string]dlna.TrackInfo
	cachedByPath map[string]dlna.TrackInfo // keyed on RelativePath (manifest Track.Path) for Search hit resolution
	cachedAt     time.Time
	// generation bumps on every cache rebuild. The DLNA folder-index
	// cache keys on it (via Generation()) so it rebuilds the folder tree
	// at most once per cache refresh rather than per Browse request.
	generation uint64

	// `rebuildMu` serializes the rebuild path. Without it, a SOAP
	// burst (Chord 2go opens 5+ concurrent SOAP connections on its
	// initial Browse cycle) would have every caller race into
	// `rebuild()` simultaneously and walk the full manifest in
	// parallel — defeating the cache on exactly the workload the
	// cache exists for. With it, exactly ONE goroutine does the
	// walk; the others wait briefly on the mutex then short-circuit
	// via the double-check at the top of rebuild(). Per Gemini
	// Medium + CodeRabbit Nitpick on PR #303.
	rebuildMu sync.Mutex
}

// cacheTTL is the freshness window for the TrackInfo cache. 30 s
// balances renderer freshness expectations vs the cost of re-walking
// `manifest.ListTracks` on every SOAP burst.
const cacheTTL = 30 * time.Second

func newManifestLibraryAdapter(
	store *manifest.Store,
	resolver *bridgefs.Resolver,
	libraryRoots []string,
	view formatgate.Set,
	log *slog.Logger,
) *manifestLibraryAdapter {
	return &manifestLibraryAdapter{
		store:        store,
		resolver:     resolver,
		libraryRoots: libraryRoots,
		view:         view,
		log:          log,
	}
}

// ListTrackInfos returns the tracks the ContentDirectory lists, as
// `dlna.TrackInfo` values: the manifest's served set, less what rebuild
// leaves out (a resolver miss nothing routes, an SACD virtual track, a routed
// track with neither a proxy nor a file).
// Returns nil on transient store error (logged); renderers handle empty
// Browse responses gracefully.
func (a *manifestLibraryAdapter) ListTrackInfos() []dlna.TrackInfo {
	a.refreshIfStale()
	a.mu.Lock()
	defer a.mu.Unlock()
	// Defensive copy — DLNA handlers run concurrently, mutating the
	// returned slice would race the cache slot.
	out := make([]dlna.TrackInfo, len(a.cachedList))
	copy(out, a.cachedList)
	return out
}

// TrackCount returns the number of tracks in the cached manifest view
// without copying the slice (cf. ListTrackInfos). Refreshes the cache on
// the same TTL as the other readers, then returns the cached slice length
// under the lock — never a DB COUNT(*) per call, never a ListTrackInfos
// round-trip.
func (a *manifestLibraryAdapter) TrackCount() int {
	a.refreshIfStale()
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.cachedList)
}

// GetTrackInfo resolves a TrackID back to its TrackInfo for the file
// handler. Returns (zero-value, false) when the ID isn't known.
func (a *manifestLibraryAdapter) GetTrackInfo(trackID string) (dlna.TrackInfo, bool) {
	a.refreshIfStale()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cachedByID == nil {
		return dlna.TrackInfo{}, false
	}
	ti, ok := a.cachedByID[trackID]
	return ti, ok
}

// CheckDataDir is the resolver's.
func (a *manifestLibraryAdapter) CheckDataDir(p string) error { return a.resolver.CheckDataDir(p) }

// refreshIfStale rebuilds the cache when the TTL has expired.
func (a *manifestLibraryAdapter) refreshIfStale() {
	a.mu.Lock()
	stale := time.Since(a.cachedAt) >= cacheTTL || a.cachedList == nil
	a.mu.Unlock()
	if !stale {
		return
	}
	a.rebuild()
}

func (a *manifestLibraryAdapter) rebuild() {
	// Stampede defence: only one goroutine walks the manifest at a
	// time. Concurrent callers serialize on rebuildMu; the
	// double-check after acquiring the mutex detects the case where
	// the previous rebuilder satisfied the freshness check before
	// we got the lock, in which case we skip the redundant walk
	// entirely. Per Gemini Medium + CodeRabbit Nitpick on PR #303.
	a.rebuildMu.Lock()
	defer a.rebuildMu.Unlock()

	// Double-check: another rebuilder may have completed while we
	// were parked on rebuildMu. Cheap read under the cache mutex —
	// the slot is fresh enough, we just return.
	a.mu.Lock()
	fresh := a.cachedList != nil && time.Since(a.cachedAt) < cacheTTL
	a.mu.Unlock()
	if fresh {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// Served set only: the whole CDS surface (All Tracks list + count,
	// folder tree, FTS search resolution) derives from this one call, so
	// duplicate suppression reaches DLNA renderers for free — and DLNA
	// agrees with what /v1/manifest serves, less the SACD virtual tracks
	// the loop below leaves out (no renderer can play one). In the
	// adapter's view (a.view, backlog B489): the ContentDirectory's
	// declares no gated format, so it offers no WavPack or Monkey's Audio
	// file, in this one list every view of it derives from.
	tracks, err := a.store.ListServedTracks(ctx, nil, a.view)
	if err != nil {
		a.log.Warn("manifest list failed", slog.String("err", err.Error()))
		return
	}

	// **Empty libraryRoot for DLNA TrackID hashing** — load-bearing
	// agreement with iOS PR 4 follow-up's `DLNATrackIDHasher`.
	// iOS doesn't know the operator's `cfg.LibraryRoots[0]` value
	// and we don't want to plumb it through `/v1/health` just for
	// trackID hashing. Both sides standardise on empty libraryRoot
	// so they agree on the hash without iOS having to query bridge
	// config. The trackID hash becomes `SHA256("\x00" + relativePath)`
	// regardless of how many library roots the operator configures
	// on the bridge side.
	//
	// **Trade-off**: trackID is no longer scoped by libraryRoot.
	// Single-root bridges (the canonical case) are unaffected —
	// every track has a unique relative path within the root.
	// Multi-root bridges would have collision risk for tracks
	// with identical relative paths under different roots — that
	// configuration is rejected from the DLNA path entirely via
	// the resolver: `a.resolver.Resolve(t.Path)` would surface
	// ambiguous paths as resolution errors and those tracks would
	// be skipped from the DLNA cache (existing `continue` on
	// `resolveErr` above).
	libraryRoot := ""

	variantsBySource := a.loadVariantsBySource(ctx)
	routedPaths := a.loadRoutedPathSet(ctx)

	list := make([]dlna.TrackInfo, 0, len(tracks))
	byID := make(map[string]dlna.TrackInfo, len(tracks))
	byPath := make(map[string]dlna.TrackInfo, len(tracks))
	for _, t := range tracks {
		_, routed := routedPaths[t.Path]
		// An SACD image's virtual track (`<image>.iso/st/NN.dff`) is not
		// listed (backlog B415): the bridge never demuxes, so nothing is
		// at its path and a renderer told to play it could only fail,
		// which is why the app vetoes casting one. Every view the
		// ContentDirectory builds comes from this list (All Tracks and its
		// count, the folder tree, Search, BrowseMetadata, the file route's
		// lookup), so this one check keeps them agreeing. It asks the
		// classifier the scanner mints and keeps these rows by, never a
		// copy of the grammar. A routed track stays listed whatever its
		// path's shape, as before: the proxy serves it.
		if !routed && manifest.IsSACDVirtualPath(t.Path) {
			continue
		}
		// With no proxy a routed track plays only from a file of its own,
		// which the file route falls back to. Resolve says nothing of the
		// file: with one library root it resolves every path.
		if routed && a.noProxy {
			if _, _, err := a.resolver.ResolveChecked(t.Path); err != nil {
				continue
			}
		}
		absPath, resolveErr := a.resolver.Resolve(t.Path)
		if resolveErr != nil {
			// Filesystem resolver miss. If this track is backed by
			// an upstream UPnP MediaServer (upnp_track_routing has a
			// row, looked up via the pre-built routedPaths map),
			// include it with an empty `AbsolutePath` so the dlna
			// file handler's upnp fast-path can take over. An open of `""`
			// would never be reached for these tracks because the
			// fast-path returns before the filesystem-serve branch.
			// Without this, casting a 2Go-routed track to any DLNA
			// renderer silently 404'd (bug surfaced by the post-pair-A
			// operator verification of PR #732 — see internal/upnpproxy
			// package docblock).
			if !routed {
				continue
			}
			absPath = ""
		}
		ti := manifestTrackToDLNATrackInfo(t, absPath, libraryRoot)
		ti.Variants = dlnaVariantsFromRows(variantsBySource[t.Path])
		list = append(list, ti)
		byID[ti.TrackID] = ti
		// Key on RelativePath (== manifest Track.Path) so Search hits —
		// which the FTS index returns as paths — resolve to full TrackInfo.
		byPath[ti.RelativePath] = ti
	}

	a.mu.Lock()
	a.cachedList = list
	a.cachedByID = byID
	a.cachedByPath = byPath
	a.cachedAt = time.Now()
	a.generation++ // signal the DLNA folder-index cache to rebuild
	a.mu.Unlock()
}

// SearchTrackInfos runs the FTS5-backed library search and resolves each
// ranked path hit to its full cached TrackInfo (so DIDL <res> elements
// carry size / duration / sample-rate). Ranked order from the FTS query
// is preserved. Unresolved hits (a path the cache doesn't carry — e.g. a
// track whose resolver.Resolve failed during the last rebuild) are
// skipped. Returns nil on FTS unavailability / store error (logged) so
// the Search action degrades to "no matches" rather than faulting.
func (a *manifestLibraryAdapter) SearchTrackInfos(ctx context.Context, query string) []dlna.TrackInfo {
	a.refreshIfStale()
	// Honour the caller's deadline / cancellation, but bound the query so
	// a missing request deadline can't hang the rebuild lock indirectly.
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// 500 = the store's hard cap; gives Browse-style pagination room to
	// page deep into a large result set rather than the 50-row default
	// (gemini-code-assist on PR #329).
	hits, err := a.store.SearchTracks(ctx, query, 500)
	if err != nil {
		a.log.Warn("DLNA search failed", slog.String("err", err.Error()))
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]dlna.TrackInfo, 0, len(hits))
	for _, h := range hits {
		if ti, ok := a.cachedByPath[h.Path]; ok {
			out = append(out, ti)
		}
	}
	return out
}

// Generation returns a counter that advances on every cache rebuild, so
// the DLNA folder-index cache can detect when the track list has moved.
// Triggers a stale-refresh first so the returned value reflects the
// freshest state (a stale value would let the folder cache serve a
// pre-rescan tree).
func (a *manifestLibraryAdapter) Generation() uint64 {
	a.refreshIfStale()
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.generation
}

// loadVariantsBySource bulk-reads the FRESH offline variant rows (sidecar
// paths + metadata) and groups by source path. A stale one was made from an
// earlier version of the file and can hold another recording than the
// track's title names, so no view has it: the CDS does not list it, and the
// file route answers its URL 404 (backlog B1862). The index's stamps decide,
// never the file on the disk: a change no scan has seen yet stops nobody
// midway through a queue.
//
// Cheaper than an N+1 LookupVariant per track during the rebuild loop, runs
// at most once per cache TTL. Failure is non-fatal: we log and return an
// empty map (DIDL renders source-only for this rebuild; CDS still serves
// originals). Extracted from `rebuild()` to keep its cognitive
// complexity below the SonarCloud S3776 threshold (Sonar CRITICAL on
// PR #356 round-2).
func (a *manifestLibraryAdapter) loadVariantsBySource(ctx context.Context) map[string][]manifest.VariantRow {
	out := map[string][]manifest.VariantRow{}
	rows, err := a.store.FreshVariants(ctx)
	if err != nil {
		a.log.Warn("manifest variant list failed — DLNA serves source-only", slog.String("err", err.Error()))
		return out
	}
	for _, vr := range rows {
		out[vr.SourcePath] = append(out[vr.SourcePath], vr)
	}
	return out
}

// loadRoutedPathSet bulk-reads every `upnp_track_routing.source_path`
// into a set keyed for O(1) lookup in the rebuild loop.
//
// Pre-fix this was a per-track `GetUPnPRouting` point query INSIDE the
// rebuild loop (one round-trip per filesystem-miss track) — an N+1
// under the 10 s context deadline that reliably tripped the timeout
// on a 15k+ routed library, after which every subsequent lookup
// returned `ctx.DeadlineExceeded` and silently dropped the remainder
// of the routed tracks from the cache. Now: one SELECT, one map.
//
// Failure is non-fatal: we log and return an empty map. The rebuild
// then skips every routed track at the resolver-miss branch — same
// fallback the pre-fix `isUPnPRouted` returning false produced on
// store error.
//
// Per Gemini HIGH on PR #356; extracted from `rebuild()` for cognitive
// complexity on PR #356 round-2.
func (a *manifestLibraryAdapter) loadRoutedPathSet(ctx context.Context) map[string]struct{} {
	out := map[string]struct{}{}
	paths, err := a.store.AllUPnPRoutingPaths(ctx)
	if err != nil {
		a.log.Warn("manifest UPnP routing list failed — routed tracks skipped this rebuild",
			slog.String("err", err.Error()))
		return out
	}
	for _, p := range paths {
		out[p] = struct{}{}
	}
	return out
}

// manifestTrackToDLNATrackInfo flattens the pointer-typed manifest.Track
// optionals into the value-typed dlna.TrackInfo fields, computes the
// stable TrackID, and derives the file extension.
//
// Pure-helper-style — extracted so the adapter's rebuild path is
// short + easy to unit-test in isolation.
//
// **FileExtension derivation falls back to `t.Path` when `absPath` is
// empty.** UPnP-routed tracks reach this function with `absPath = ""`
// (the resolver-miss sentinel from rebuild's routing fast-path); pre-
// fix `filepath.Ext("")` returned `""`, dropping the extension on
// every routed track and leaving DIDL `<res protocolInfo>` MIME
// resolution + the file handler's variant-segment regex unable to key
// off the codec. The bridge manifest's `Path` always carries the real
// extension (e.g. `2go/.../01 - Hells Bells.flac`), so the fallback is
// always correct — and a no-op for filesystem-backed tracks where
// `absPath` already carries the same extension. Per CodeRabbit minor
// on PR #356.
func manifestTrackToDLNATrackInfo(t manifest.Track, absPath, libraryRoot string) dlna.TrackInfo {
	extSource := absPath
	if extSource == "" {
		extSource = t.Path
	}
	ti := dlna.TrackInfo{
		TrackID:      dlna.TrackID(libraryRoot, t.Path),
		AbsolutePath: absPath,
		// `t.Path` IS the library-root-relative path the bridge
		// manifest stores (e.g. "Artist/Album/track.flac"). Surfaced
		// to the DLNA layer for folder-hierarchy derivation in
		// `BuildFolderIndex`. Distinct from `absPath` (which the
		// resolver computed against the configured library root)
		// because the DLNA layer doesn't know the library-root
		// prefix and shouldn't have to compute LCP to recover it.
		// Per PR #316.
		RelativePath:  t.Path,
		Title:         t.Title,
		Artist:        t.Artist,
		AlbumArtist:   t.AlbumArtist,
		Album:         t.Album,
		Composer:      t.Composer,
		Genre:         t.Genre,
		Codec:         t.Codec,
		FileExtension: strings.ToLower(filepath.Ext(extSource)),
		Size:          t.Size,
		// The cover key is what the iOS client stores as the album's
		// `artworkHash` — `artworkVersion ?? artworkMBID`, the stable
		// `/v1/artwork/{key}` segment — so the bridge's own CDS and an app
		// emitting `albumArtURI` for a renderer compose the SAME URL and
		// land on the same cache file. The 16-hex version alias is
		// preferred over the MBID for the same reason iOS prefers it: a
		// premium re-fetch changes the alias, so a renderer that caches
		// covers by URL sees the new cover rather than its stale copy.
		ArtworkKey: dlnaArtworkKey(t),
	}
	if t.Duration != nil {
		ti.DurationSeconds = *t.Duration
	}
	if t.SampleRate != nil {
		ti.SampleRateHz = int(*t.SampleRate)
	}
	if t.BitsPerSample != nil {
		ti.BitsPerSample = *t.BitsPerSample
	}
	if t.IsDSD != nil {
		ti.IsDSD = *t.IsDSD
	}
	if t.Year != nil {
		ti.Year = *t.Year
	}
	if t.TrackNumber != nil {
		ti.TrackNumber = *t.TrackNumber
	}
	// Channels: surfaced by the DFF extractor (DSDIFF CHNL) since the
	// DST-typing pass; other formats leave it nil and DIDLForTrack's
	// default-to-2 behaviour is unchanged.
	if t.Channels != nil {
		ti.Channels = *t.Channels
	}
	return ti
}

// dlnaArtworkKey is `artworkVersion ?? artworkMBID` — the `/v1/artwork/{key}`
// segment, and the value iOS persists as `Album.artworkHash`. Empty when the
// track has no cover identity at all.
func dlnaArtworkKey(t manifest.Track) string {
	if t.ArtworkVersion != "" {
		return t.ArtworkVersion
	}
	return t.ArtworkMBID
}

// dlnaVariantsFromRows converts manifest variant rows into the DLNA-local
// VariantInfo shape, pre-resolving the on-disk sidecar path (SidecarPath
// is authoritative — never reconstructed from a filename pattern) so the
// file handler serves the variant without a manifest DB query. The
// extension is derived from the recorded Format (variants are FLAC today),
// falling back to the sidecar path's extension.
func dlnaVariantsFromRows(rows []manifest.VariantRow) []dlna.VariantInfo {
	if len(rows) == 0 {
		return nil
	}
	out := make([]dlna.VariantInfo, 0, len(rows))
	for _, r := range rows {
		ext := ""
		if r.Format != "" {
			ext = "." + strings.ToLower(r.Format)
		} else {
			ext = strings.ToLower(filepath.Ext(r.SidecarPath))
		}
		out = append(out, dlna.VariantInfo{
			VariantID:     r.VariantID,
			AbsolutePath:  r.SidecarPath,
			FileExtension: ext,
			Size:          r.SizeBytes,
			BitDepth:      r.BitsPerSample,
			SampleRate:    r.SampleRate,
		})
	}
	return out
}

// Compile-time interface assertion.
var _ dlna.LibrarySource = (*manifestLibraryAdapter)(nil)

// dlnaVariantLocator is the dlna.VariantLocator the file handler falls
// back to when a variant sidecar is not where the 30-second index says
// it is.
//
// It is the DLNA half of the rule the API adapter and the admin player
// already follow: a recorded `sidecar_path` is a CLAIM about where the
// file was, never proof that it is gone. Moving the variants directory
// leaves every row's absolute path reading ENOENT while every file sits
// at its canonical place under the CURRENT one — and a renderer that
// gets a 410 does not fall back, it just stops.
//
// `VariantWatcher` heals the rows on its own cadence (an hour by
// default, never with the interval at 0), and even once a row IS
// adopted the DLNA index carries the stale path for up to its TTL. This
// closes both gaps from the serving side, and adopts on the way so
// every other consumer is healed with it.
type dlnaVariantLocator struct {
	store       *manifest.Store
	variantsDir func() string
	log         *slog.Logger
}

// newDLNAVariantLocator returns nil — a nil dlna.VariantLocator, so the
// handler's `locate != nil` gate stays off — when either dependency is
// missing, rather than a live locator that would nil-deref on the one
// request it exists for.
//
// A missing LOGGER is different in kind and is defaulted instead: it is
// not a dependency the feature needs to work, and refusing over it would
// disable a relocation lookup because nowhere to write one warn line was
// supplied. Without the default the deref would land on exactly the path
// that already went wrong — an adoption UPDATE failing — which is the
// worst place to find a second fault. `logging.Component` rather than
// `slog.Default()` directly, because it resolves the handler at LOG time
// and so still picks up a Windows service redirect installed after this
// constructor ran. (Gemini on #954.)
func newDLNAVariantLocator(store *manifest.Store, variantsDir func() string, log *slog.Logger) dlna.VariantLocator {
	if store == nil || variantsDir == nil {
		return nil
	}
	if log == nil {
		log = logging.Component("dlna")
	}
	return &dlnaVariantLocator{store: store, variantsDir: variantsDir, log: log}
}

// LocateVariantSidecar returns where the sidecar is NOW, or "" for
// nowhere. `recorded` is the path the index baked in, which is what the
// open already failed on.
//
// Mismatched — a file at the canonical place that is not the one the
// row records, i.e. a copy in flight — answers "" like a true miss:
// streaming a partial rendition to a renderer is worse than the 410 it
// already handles, and it is the same call the API adapter makes.
func (l *dlnaVariantLocator) LocateVariantSidecar(ctx context.Context, sourcePath, variantID, recorded string) string {
	if sourcePath == "" || variantID == "" {
		return ""
	}
	row, err := l.store.LookupVariant(ctx, sourcePath, variantID)
	if err != nil || row == nil {
		return ""
	}
	loc := integrity.LocateSidecar(l.variantsDir(), integrity.VariantSnapshot{
		SourcePath:  row.SourcePath,
		VariantID:   row.VariantID,
		SidecarPath: row.SidecarPath,
		SizeBytes:   row.SizeBytes,
	})
	switch loc.Verdict {
	case integrity.SidecarPresent:
		// The row already names a file that exists. Either the index is
		// simply stale — what an adoption between rebuilds looks like
		// from here — or the row names the very path the caller just
		// failed to open, in which case the failure was permissions or
		// I/O and there is nothing to offer. Compare against what the
		// caller tried rather than handing back a path it has already
		// proved it cannot read.
		if row.SidecarPath == recorded {
			return ""
		}
		return row.SidecarPath
	case integrity.SidecarRelocated:
	default:
		return ""
	}
	if err := l.store.UpdateVariantSidecarPath(ctx, row.SourcePath, row.VariantID, row.SidecarPath, loc.Canonical); err != nil {
		// Serve it anyway: the bytes are there, the watcher tries
		// again, and refusing a file that exists because a bookkeeping
		// write failed is the wrong direction. No `indexed_at` bump on
		// success either — nothing a client can see has changed.
		l.log.Warn("dlna: adopting relocated sidecar failed; serving it anyway",
			slog.String("source_path", row.SourcePath),
			slog.String("variant_id", row.VariantID),
			slog.String("canonical", loc.Canonical),
			slog.String("err", err.Error()))
	}
	return loc.Canonical
}
