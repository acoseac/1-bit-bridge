package tsnet

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"tailscale.com/client/local"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tsnet"
)

// ListenPacket wraps the underlying tsnet.Server.ListenPacket.
func (s *Server) ListenPacket(network, addr string) (net.PacketConn, error) {
	s.lifecycleMu.Lock()
	server, started := s.server, s.started
	s.lifecycleMu.Unlock()

	if !started || server == nil {
		return nil, errors.New("tsnet: ListenPacket called before Start")
	}
	return server.ListenPacket(network, addr)
}

// HTTP3TLSConfig returns a tls.Config suitable for use with http3.Server.
// It uses GetCertificate to dynamically fetch certificates from the
// tailnet engine, ensuring QUIC handshakes work over tsnet without
// on-disk cert files.
func (s *Server) HTTP3TLSConfig() *tls.Config {
	return &tls.Config{
		NextProtos: []string{"h3"}, // Required for HTTP/3 ALPN
		MinVersion: tls.VersionTLS13,
		GetCertificate: func(chi *tls.ClientHelloInfo) (*tls.Certificate, error) {
			s.lifecycleMu.Lock()
			srv := s.server
			started := s.started
			s.lifecycleMu.Unlock()

			if !started || srv == nil {
				return nil, errors.New("tsnet server not ready for TLS handshake")
			}
			lc, err := srv.LocalClient()
			if err != nil {
				return nil, err
			}
			return lc.GetCertificate(chi)
		},
	}
}

// Server wraps tailscale.com/tsnet.Server with the bridge-specific
// lifecycle (interactive auth, slog-routed logging, secure state-dir
// guard, idempotent Start/Close). Construct with NewServer; call
// Start once to bring the node up; call Close on shutdown.
//
// Concurrency model: read paths (Status, ListenTLS, CertDomains,
// AuthURL) AND the userLogf callback (invoked from tsnet's internal
// goroutines during the Up() phase) need cheap, non-blocking access
// — so the lock surface is split:
//
//   - lifecycleMu protects the start/close state and server. Start
//     releases this lock during the long Up() I/O so userLogf can
//     take authMu without deadlocking. Close releases it before the
//     upstream Close() call, which can take seconds; Start closes a
//     node it will not publish under it, so a retry cannot build a
//     second node on the same state dir while the first is closing.
//   - authMu protects authURL only. userLogf takes it for ~µs
//     per write; AuthURL() takes it for one read. Doesn't block
//     on Up() I/O.
//
// Close may land while Start is still bringing the node up:
// runServe's teardown does when a start outlives the grace it waits
// for it, and `bridge tsnet auth` does on Ctrl-C. Upstream's Close
// "must not be called before or concurrently with Start", so Close
// never touches a node a Start is still building. It marks the
// server closed and cancels that start, and the start, once
// upstream's start has returned, closes the node it built instead of
// publishing it. Close does not wait for that: upstream's own start
// takes no context and cannot be interrupted, and a shutdown must
// not hang on it. A caller that must know the node is gone waits for
// its own Start to return, as runServe does. After Close, Start
// builds nothing. A second Start while one is in flight still
// returns an error rather than racing (a programmer-error guard).
type Server struct {
	cfg Config
	log *slog.Logger

	// newNode turns the upstream server startUnlocked configures into the
	// node Start drives. It returns its argument everywhere but this
	// package's tests, which substitute a node whose start they can hold
	// open.
	newNode func(*tsnet.Server) node

	// uploads is the diagnostic-log policy NewServer applied, which the
	// refusal of a tailnet that requires the logs words its advice from.
	uploads Uploads

	links logLimiter // the sign-in links userLogf has written
	lines logLimiter // the backend's error lines noisyLogfFromSlog has written

	// lifecycleMu protects everything from here to authMu.
	lifecycleMu sync.Mutex
	server      node
	started     bool
	starting    bool // detect double-Start
	closed      bool // Close has run; no Start publishes, or builds, after it
	// cancelStart cancels the in-flight Start's context, so a Close
	// stops the start instead of waiting it out. Nil when no Start is
	// in flight.
	cancelStart context.CancelFunc
	// lastStartErr is the error the last Start that ended returned, nil
	// once one has succeeded: what the console's tile says after a start
	// the tailnet refused, when Status has no node to ask.
	lastStartErr error
	// upstreamReturned is whether the Start in flight has had its call to
	// the node's Start, the part of upstream's start that takes no context,
	// return (startUpstream). Until then that start may yet build the
	// node's log transport, or has built it, which AbandonStart reads.
	upstreamReturned bool

	// authMu protects authURL ONLY. Held briefly by userLogf
	// (background goroutine, write) and AuthURL() (caller, read).
	// Separate mutex so AuthURL reads don't block on Start's
	// long-running tsnet.Up() call.
	authMu  sync.Mutex
	authURL string
}

// node is the upstream tailscale.com/tsnet.Server as this wrapper drives
// it. *tsnet.Server is the only one in production (Server.newNode).
type node interface {
	Start() error
	Up(context.Context) (*ipnstate.Status, error)
	Close() error
	ListenTLS(network, addr string) (net.Listener, error)
	ListenPacket(network, addr string) (net.PacketConn, error)
	LocalClient() (*local.Client, error)
	CertDomains() []string
}

// Config carries everything NewServer needs. Mode is unused here —
// the dispatcher in cmd/bridge/main.go branches on it before
// constructing a *Server. Logger MUST be non-nil.
type Config struct {
	// AuthKey, if non-empty, is used on first run. Empty triggers
	// interactive OAuth (Server.Start prints the AuthURL via the
	// logger and blocks until the operator authorizes in a browser).
	// Once tsnet has persisted state, this field is ignored.
	//
	// Precedence at startup (Tailscale-standard idiom):
	//   1. TS_AUTHKEY environment variable (preferred — keeps
	//      secrets out of yaml-on-disk)
	//   2. This field (fallback for ops who can't set env vars)
	//   3. Empty → triggers interactive OAuth on first run
	//
	// See startUnlocked for the resolution code.
	AuthKey string
	// Hostname, when set, is the name the node registers with and keeps
	// (tailscale.hostname), whatever its state holds, but for a state file
	// that holds nothing, which refuses the start whatever Hostname says
	// (EmptyStateError). Empty, the state decides at each Start
	// (startUnlocked, nodeName): a node registered in StateDir keeps the name
	// its current profile carries, so neither an upgrade nor a library
	// rename renames it (a rename can change its MagicDNS name and its
	// certificate's, which paired apps hold); a node not registered yet is
	// DefaultHostname; and a state that is there and cannot be read is
	// UnreadableStateHostname, with one line saying why.
	Hostname string
	// UnreadableStateHostname is the name a Start gives the node when
	// Hostname is empty and its state is there and cannot be read: the
	// name the bridge gave every node before (the library's), which such a
	// node most likely has. Empty: DefaultHostname.
	UnreadableStateHostname string
	// StateDir is the on-disk location of tsnet's state store.
	// MUST be set explicitly — empty causes tsnet to fall into
	// ephemeral mode (re-registers as a new device on every restart,
	// surprises the operator's admin console). Typically
	// <dataDir>/tailscale/, mode 0700 on POSIX.
	StateDir string
	// Logger receives both UserLogf (operator-facing AuthURL +
	// status) and Logf (verbose backend). The two channels are
	// adapted into different slog levels, and what a node that waits
	// repeats is held back — see userLogf and noisyLogfFromSlog.
	Logger *slog.Logger
	// UploadDiagnosticLogs is tailscale.uploadDiagnosticLogs: whether the
	// node may upload Tailscale's diagnostic logs. NewServer applies it to
	// the process before the node is built (applyUploadPolicy): false sets
	// NoLogsEnv true, which keeps the uploads, and the flow logs, off, and
	// every later NewServer sets it again until the process exits; true
	// leaves the environment as it is until then, so a node built after one
	// without the key starts with the uploads off all the same, and says why
	// (Server.Uploads), as does one built after a stop that gave up on a
	// start which allowed them (Server.AbandonStart). Upstream reads the
	// variable as the node starts and the logtail transport is chosen then,
	// so a change takes a new launch of the bridge's process: the menu's
	// "Start now" runs serve again in its own.
	UploadDiagnosticLogs bool
	// BeforeStart, when set, runs on the upstream server startUnlocked
	// built, just before its Start, and an error from it ends the start
	// there, the server closed unstarted. Nil in production: a test reads
	// with it what the upstream start would see (the environment, the name)
	// and stops the start before anything reaches the network.
	BeforeStart StartHook
}

// StartHook is Config.BeforeStart's type.
type StartHook func(*tsnet.Server) error

// NewServer validates the configuration, applies the diagnostic-log policy
// to the process (Config.UploadDiagnosticLogs, applyUploadPolicy), and
// constructs an unstarted Server. The actual tailnet-up dance happens in
// Start. Every path that builds a node builds it here, after its mode gate,
// on the caller's goroutine and before anything starts the node; an inherited
// NoLogsEnv that does not read as a boolean is ErrNoLogsEnvUnreadable, and,
// where the config allows the uploads and nothing has set the variable, one
// written in the process since is ErrNoLogsEnvWrittenUnreadable, each with
// nothing built and the environment as it was.
func NewServer(cfg Config) (*Server, error) {
	if cfg.Logger == nil {
		return nil, errors.New("tsnet: Config.Logger is required")
	}
	if cfg.StateDir == "" {
		// An empty state dir would put tsnet into "fall back to
		// os.UserConfigDir-derived ephemeral mode" territory. That
		// re-registers the bridge as a brand-new tailnet node on
		// every restart, eating IPs from the operator's pool and
		// surprising them with a fresh device entry each boot.
		// Refuse loudly here.
		return nil, errors.New("tsnet: Config.StateDir is required (empty triggers ephemeral mode)")
	}
	uploads, err := applyUploadPolicy(cfg.UploadDiagnosticLogs)
	if err != nil {
		return nil, err
	}
	return &Server{
		cfg:     cfg,
		log:     cfg.Logger,
		newNode: func(ts *tsnet.Server) node { return ts },
		uploads: uploads,
		links:   logLimiter{now: time.Now},
		lines:   logLimiter{now: time.Now},
	}, nil
}

// Start brings the tailnet node up. Idempotent: a second Start on
// an already-started server is a no-op (returns nil). A concurrent
// Start while another is in flight returns an error rather than
// racing — cmd/bridge/main.go calls Start serially, so this is a
// programmer-error guard, not a performance path.
//
// First-run behaviour: if no AuthKey is configured AND no persisted
// state exists, tsnet emits an AuthURL via UserLogf — Start blocks
// until the operator opens the URL and authorizes the device.
//
// Subsequent runs (state persisted) re-authenticate from the state
// store and return as soon as the tailnet is reachable.
//
// A state file that holds nothing (empty, or white space alone) ends the
// start before anything is built, with *EmptyStateError: Tailscale's start
// refuses that file, and the bridge says so in its own words (nodeName).
//
// Start builds nothing on a context that is already done (it returns
// the context's error) or after Close, and a Close that lands while
// it runs stops it: see Server. It has no limit of its own: upstream
// tries again by itself until the node is up, is refused, or ctx ends,
// and serve's ctx ends with serve alone (backlog B1982).
func (s *Server) Start(ctx context.Context) error {
	// Phase 1: short critical section to claim the start slot.
	s.lifecycleMu.Lock()
	switch {
	case s.started:
		s.lifecycleMu.Unlock()
		return nil
	case s.starting:
		s.lifecycleMu.Unlock()
		return errors.New("tsnet: Start already in progress")
	case ctx.Err() != nil:
		// The caller has given up (a shutdown landed first): a node
		// built now would only be closed again, and it writes the
		// state dir while it is up.
		s.lifecycleMu.Unlock()
		return ctx.Err()
	case s.closed:
		s.lifecycleMu.Unlock()
		return errors.New("tsnet: Start called after Close")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.starting = true
	s.cancelStart = cancel
	s.upstreamReturned = false
	s.lifecycleMu.Unlock()

	// Phase 2: do the actual work without holding the mutex —
	// tsnet.Server.Up() can block on interactive auth for days,
	// and userLogf (which writes authURL) runs from tsnet's own
	// goroutines during this window. Holding lifecycleMu through
	// Up would deadlock against any concurrent AuthURL() read.
	server, err := s.startUnlocked(ctx)

	// Phase 3: short critical section to publish the result, unless
	// the start failed or Close ran while the node was being built.
	// Close found nothing published then, so it closed nothing, and
	// this start is the only holder of the node: publishing it would
	// leave a live node on the tailnet, writing the state dir, with
	// nothing left to close it.
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()
	s.starting = false
	s.cancelStart = nil
	if err == nil && s.closed {
		err = errors.New("tsnet: Close was called while the node was starting")
	}
	if err != nil {
		// Close any half-built tsnet.Server BEFORE returning so
		// retries don't leak goroutines. Pre-fix, only the Up()
		// error path closed; the Start() error path leaked. Qodo
		// bug #4 + CodeRabbit on PR #138. Upstream's start has
		// returned by now, so this is never concurrent with it.
		if server != nil {
			_ = server.Close()
		}
		// A tailnet that requires the logs this node does not upload
		// refuses it here: in the bridge's words, which say what to
		// change, never upstream's advice for tailscaled's command line.
		if isLogsRequired(err.Error()) {
			err = &LogsRequiredError{Uploads: s.Uploads(), err: err}
		}
		s.lastStartErr = err
		return err
	}
	s.server = server
	s.started = true
	s.lastStartErr = nil
	return nil
}

// LastStartError is the error the last Start that ended returned (a
// *LogsRequiredError for a start the tailnet refused, an *EmptyStateError
// for one refused over a state file that holds nothing), or nil before any
// has ended and once one has succeeded. A Start the caller's context or Close
// stopped is kept too.
func (s *Server) LastStartError() error {
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()
	return s.lastStartErr
}

// startUnlocked does the I/O-heavy parts of Start without holding
// lifecycleMu. Returns the constructed node (or nil on
// pre-construction error) so Start can clean up under the lock.
func (s *Server) startUnlocked(ctx context.Context) (node, error) {
	// MkdirAll doesn't tighten perms on an existing dir (Qodo bug #1).
	// Always Chmod after to ensure 0700 even if the dir pre-existed
	// with looser perms — assertSecureDir would otherwise refuse
	// to start AND the operator wouldn't know we tried to fix it
	// for them.
	if err := os.MkdirAll(s.cfg.StateDir, 0o700); err != nil {
		return nil, fmt.Errorf("tsnet: create state dir %s: %w", s.cfg.StateDir, err)
	}
	if err := chmodStateDir(s.cfg.StateDir, 0o700); err != nil {
		return nil, fmt.Errorf("tsnet: chmod state dir: %w", err)
	}
	if err := assertSecureDir(s.cfg.StateDir); err != nil {
		return nil, fmt.Errorf("tsnet: state dir security check failed: %w", err)
	}

	// AuthKey precedence (Tailscale standard idiom): TS_AUTHKEY env
	// var FIRST so secrets stay out of yaml; Config.AuthKey is the
	// fallback for ops who can't set env vars; empty triggers
	// interactive OAuth on first run.
	authKey := os.Getenv("TS_AUTHKEY")
	if authKey == "" {
		authKey = s.cfg.AuthKey
	}

	// The state names the node, and a state file that holds nothing ends the
	// start here, before the node is built, whatever the name or the key:
	// Tailscale's start refuses that file in its own words, and the bridge
	// never moves or replaces it (nodeName, EmptyStateError).
	hostname, registered, err := s.nodeName()
	if err != nil {
		return nil, err
	}
	if registered == stateNotRegistered && authKey == "" {
		s.log.Warn("tsnet: no registered node in the state dir and no AuthKey — interactive auth required",
			slog.String("stateDir", s.cfg.StateDir))
	}

	upstream := &tsnet.Server{
		Dir:       s.cfg.StateDir,
		Hostname:  hostname,
		AuthKey:   authKey,
		Ephemeral: false,
		UserLogf:  s.userLogf(),
		Logf:      noisyLogfFromSlog(s.log, &s.lines),
	}
	server := s.newNode(upstream)
	if s.cfg.BeforeStart != nil {
		if err := s.cfg.BeforeStart(upstream); err != nil {
			return server, fmt.Errorf("tsnet: before start: %w", err)
		}
	}

	if err := s.startUpstream(server); err != nil {
		return server, fmt.Errorf("tsnet: server start: %w", err)
	}
	if err := waitUntilUp(ctx, server); err != nil {
		return server, fmt.Errorf("tsnet: bring node up: %w", err)
	}
	return server, nil
}

// rateLimitedText is the part the bridge matches of the error upstream's Up
// returns where Tailscale's server holds sign-ins back for a while (HTTP 429,
// or 503 with a Retry-After). TestTheHeldBackSignInIsUpstreamsWords pins it to
// the tailscale.com source the build resolves.
const rateLimitedText = "node registration rate limited"

// waitUntilUp waits for a started node to be up, and returns the error that
// ends the wait: a refusal, or ctx's end. A sign-in held back for a while is
// neither. Upstream's Up returns there, although the node itself waits as long
// as the server asks and tries again, so the same node is waited for again
// (backlog B1982). Up says each such answer once, so this doesn't spin.
func waitUntilUp(ctx context.Context, server node) error {
	for {
		_, err := server.Up(ctx)
		if err == nil || !strings.Contains(err.Error(), rateLimitedText) {
			return err
		}
		if ended := ctx.Err(); ended != nil {
			return ended
		}
	}
}

// startUpstream runs the node's Start, the part of upstream's start that
// takes no context (it builds the node, its log transport first), and records
// that it has returned, which AbandonStart reads.
func (s *Server) startUpstream(server node) error {
	err := server.Start()
	s.lifecycleMu.Lock()
	s.upstreamReturned = true
	s.lifecycleMu.Unlock()
	return err
}

// AbandonStart is what a caller that has given up waiting for this server's
// Start calls: serve's stop of its tailnet side, once its wait for the
// goroutine that starts the node has run out (backlog B830). A Start still in
// flight whose call to upstream's start has not returned may have built the
// node's log transport, or may yet build it, and Close does not wait for that
// start, so its uploads could outlive the stop, and run while a later node
// whose config withdrew the consent runs. Where the config allows the uploads
// and such a Start is in flight, AbandonStart turns them off for the rest of
// the process, as upstream's own setter does (abandonUploads): logtail's
// process-wide switch, which the uploader asks before each upload, and
// NoLogsEnv set true, which every later NewServer sets again; every node's
// status says so from then on (Uploads.AbandonedOff). No new upload starts
// after it, and one already under way may finish within the 45 seconds
// logtail gives an upload. A Start whose call to upstream's start has
// returned (its node built, or failed and closed), a server not starting, and
// a node whose config does not allow the uploads change nothing.
func (s *Server) AbandonStart() {
	s.lifecycleMu.Lock()
	stalled := s.starting && !s.upstreamReturned
	s.lifecycleMu.Unlock()
	if !stalled || !s.uploads.Allowed {
		return
	}
	abandonUploads()
	s.log.Warn("tsnet: the node's start had not returned when the bridge stopped, so this process turned " +
		"Tailscale's diagnostic log uploads off for the rest of its life: " + abandonedUploads)
}

// ListenTLS returns an HTTPS listener with auto-renewing Let's
// Encrypt certs. Backed by tsnet's in-process ACME — there's no
// on-disk cert material. addr should be ":443" or ":7798"; the
// network is always "tcp".
func (s *Server) ListenTLS(addr string) (net.Listener, error) {
	s.lifecycleMu.Lock()
	server, started := s.server, s.started
	s.lifecycleMu.Unlock()
	if !started || server == nil {
		return nil, errors.New("tsnet: ListenTLS called before Start")
	}
	return server.ListenTLS("tcp", addr)
}

// ErrNotUp is what Status answers for a node that isn't up: one that hasn't
// started, is starting, failed to start (LastStartError says why) or is closed.
var ErrNotUp = errors.New("tsnet: the node isn't up")

// Status returns the live tailnet view (peer reachability, magic-DNS
// hostname, assigned IPs). Returned shape is the upstream
// ipnstate.Status so admin templates that already parse `tailscale
// status --json` output don't need a translation layer. For a node
// that isn't up it is ErrNotUp.
func (s *Server) Status(ctx context.Context) (*ipnstate.Status, error) {
	s.lifecycleMu.Lock()
	server, started := s.server, s.started
	s.lifecycleMu.Unlock()
	if !started || server == nil {
		return nil, ErrNotUp
	}
	lc, err := server.LocalClient()
	if err != nil {
		return nil, fmt.Errorf("tsnet: local client: %w", err)
	}
	return lc.Status(ctx)
}

// CertDomains returns the magic-DNS names tsnet will serve LE certs
// for. Empty slice before Start.
func (s *Server) CertDomains() []string {
	s.lifecycleMu.Lock()
	server, started := s.server, s.started
	s.lifecycleMu.Unlock()
	if !started || server == nil {
		return nil
	}
	return server.CertDomains()
}

// MetricsState returns the abstract state value the /metrics +
// /v1/diagnostics surfaces consume:
//   - 0: down (Start() not yet called, or Close() torn it down)
//   - 1: starting (Start() in flight, before Up() returns)
//   - 2: running (Start() succeeded; node is live on the tailnet)
//
// **Disabled** mode (tailscale.mode=disabled in bridge.yaml) never
// constructs a Server, so the metrics collector's "no provider
// registered" branch handles that case; this method is only ever
// called on a real Server instance.
//
// Lock-light: reads `started` / `starting` under the same lifecycle
// mutex Start/Close already use. No control-plane I/O.
func (s *Server) MetricsState() int {
	s.lifecycleMu.Lock()
	started, starting := s.started, s.starting
	s.lifecycleMu.Unlock()
	switch {
	case started:
		return 2
	case starting:
		return 1
	default:
		return 0
	}
}

// MetricsPeersOnline counts peers reported online by the tailnet's
// most recent Status() snapshot. A 1-second context cap defends
// against a hung control-plane stalling a Prometheus scrape.
//
// Returns zero before Start completes OR if the Status() call fails
// — both indistinguishable on the wire but documented in the
// metric's Help string ("Count of peers reported online via tsnet
// Status()"; absence is honest).
func (s *Server) MetricsPeersOnline() int {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	status, err := s.Status(ctx)
	if err != nil || status == nil {
		return 0
	}
	var online int
	for _, p := range status.Peer {
		if p != nil && p.Online {
			online++
		}
	}
	return online
}

// MetricsDERPLatencies returns the current per-region DERP latency
// table from the tailnet, in seconds. v1 returns an empty map —
// `ipnstate.Status` doesn't surface DERP latencies directly (those
// live in the `netcheck` subsystem), and wiring an independent
// netcheck client into the bridge would balloon the dependency
// surface for marginal observability value. Follow-up: import
// `tailscale.com/net/netcheck` and run one probe per scrape if real
// operators ask for it.
func (s *Server) MetricsDERPLatencies() map[string]float64 {
	return map[string]float64{}
}

// AuthURL returns the most recent interactive-auth URL captured from
// UserLogf, or empty if none was emitted. Used by `bridge tsnet
// auth` to echo the URL explicitly to the operator's terminal in
// case the slog output was filtered or piped elsewhere.
//
// Read path is on a separate mutex from the lifecycle state so
// AuthURL() polls during a long Up() don't block on Start.
func (s *Server) AuthURL() string {
	s.authMu.Lock()
	defer s.authMu.Unlock()
	return s.authURL
}

// Close tears down the embedded tsnet.Server. MUST be called on
// bridge shutdown to drain magicsock / netcheck / control-plane
// goroutines — without it, every Start/Close cycle (e.g. integration
// tests) leaks goroutines until process exit.
//
// A Start still in flight is stopped, not raced: Close cancels it
// and returns without waiting, and that start closes the node it was
// building (see Server). After Close, Start builds nothing.
func (s *Server) Close() error {
	s.lifecycleMu.Lock()
	s.closed = true
	if s.cancelStart != nil {
		s.cancelStart()
	}
	server := s.server
	s.server = nil
	s.started = false
	s.lifecycleMu.Unlock()
	if server == nil {
		return nil
	}
	return server.Close()
}

// userLogf returns a logger.Logf-shaped adapter that:
//   - captures any line that looks like an interactive-auth URL into
//     s.authURL (so AuthURL() can echo it later), always the latest
//   - forwards the line to slog at INFO level, one with such a URL only
//     when the URL is new or was last written an hour ago: a node that
//     waits prints it every five seconds (logLimiter)
//
// String-matching the AuthURL is fragile against tsnet upstream
// wording changes; the failure mode is "AuthURL() returns empty
// even though tsnet emitted a URL", which surfaces in QA when a
// fresh-state bridge can't be authed via the CLI helper. Acceptable
// trade — the operator can always read the URL from the slog output
// directly.
func (s *Server) userLogf() func(string, ...any) {
	return func(format string, args ...any) {
		msg := fmt.Sprintf(format, args...)
		if u := extractTailscaleAuthURL(msg); u != "" {
			// Hold authMu only for the write — keep the slog call
			// outside the critical section so a slow log handler
			// can't stall tsnet's internal goroutine.
			s.authMu.Lock()
			s.authURL = u
			s.authMu.Unlock()
			if !s.links.allow(u) {
				return
			}
		}
		s.log.Info(msg, slog.String("source", "tsnet.user"))
	}
}

// noisyLogfFromSlog adapts tsnet's verbose backend Logf channel
// (magicsock, netcheck, control-plane keepalives) into slog. tsnet's
// Logf doesn't carry log levels, so we string-match for
// error-flavoured lines and drop the rest. On a quiet steady-state
// connection this discards essentially everything; on a pathological
// connection it surfaces the real failure. A node that can't reach
// Tailscale says so at each attempt, for days if need be: lines holds
// back an error line it wrote within the hour, two that differ in a
// port alone being the same (portLike). A panic or a fatal one is
// always written.
func noisyLogfFromSlog(log *slog.Logger, lines *logLimiter) func(string, ...any) {
	return func(format string, args ...any) {
		msg := fmt.Sprintf(format, args...)
		// Match case-insensitively WITHOUT allocating a lowercased copy
		// of every line — >90% of these are dropped, so the prior
		// unconditional strings.ToLower(msg) was pure waste on the common
		// path. containsFold folds only the haystack's ASCII A-Z against
		// our all-lowercase sentinels; matching semantics are identical
		// to the prior ToLower+Contains form. Gemini r4.
		switch {
		case containsFold(msg, "panic"), containsFold(msg, "fatal"):
			log.Error(msg, slog.String("source", "tsnet.backend"))
		case containsFold(msg, "error"), containsFold(msg, "failed"):
			if lines.allow(portLike.ReplaceAllString(msg, "0000")) {
				log.Warn(msg, slog.String("source", "tsnet.backend"))
			}
		default:
			// Drop on floor. 90%+ of tsnet's backend logs land here.
		}
	}
}

// containsFold reports whether s contains substr case-insensitively,
// WITHOUT allocating. substr MUST be lowercase ASCII (the sentinels in
// noisyLogfFromSlog are); only s's A-Z bytes are folded down. This is
// the 0-alloc replacement for `strings.Contains(strings.ToLower(s), substr)`
// on the tsnet log firehose. Gemini r4.
func containsFold(s, substr string) bool {
	if len(substr) == 0 {
		return true
	}
	for i := 0; i+len(substr) <= len(s); i++ {
		ok := true
		for j := 0; j < len(substr); j++ {
			c := s[i+j]
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			if c != substr[j] {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// extractTailscaleAuthURL returns the AuthURL embedded in a tsnet
// UserLogf message, or empty if none. tsnet emits messages of the
// form:
//
//	"To authenticate, visit: https://login.tailscale.com/a/<token>"
//	"https://login.tailscale.com/a/<token>"
//
// We match either prefix and pull the URL through the next
// whitespace boundary.
func extractTailscaleAuthURL(msg string) string {
	const marker = "https://login.tailscale.com/"
	idx := strings.Index(msg, marker)
	if idx < 0 {
		return ""
	}
	tail := msg[idx:]
	// URL ends at the first whitespace / control char. Gemini r4.
	if end := strings.IndexAny(tail, " \t\n\r"); end >= 0 {
		return tail[:end]
	}
	return tail
}

// registration is what a start knows of whether the state dir holds a
// registered node.
type registration int

const (
	stateNotRegistered registration = iota // no file, "{}", an authentication that never finished
	stateRegistered                        // the current profile carries a node identity
	stateUnreadable                        // the state is there and could not be read for either answer
)

// nodeName is the name startUnlocked registers the node with, and what the
// state dir says of its registration. A state file that holds nothing names
// no node at all: nodeName returns its refusal (*EmptyStateError), whatever
// Config.Hostname says, and the start builds nothing. Otherwise
// Config.Hostname wins whatever the state holds; a registered node keeps the
// name its persisted current profile carries, a node not registered yet is
// DefaultHostname, and a state that is there and cannot be read is taken for
// neither: the start gives the node Config.UnreadableStateHostname, the name
// earlier versions gave every node, and says so in one line naming no path.
//
// The state is not the file's existence: upstream writes "{}" before any
// authentication, so a first start that failed, or an authentication that was
// abandoned, leaves a file and no registered node (readNodeState).
func (s *Server) nodeName() (string, registration, error) {
	st, err := readNodeState(s.cfg.StateDir)
	var empty *EmptyStateError
	if errors.As(err, &empty) {
		return "", stateNotRegistered, empty
	}
	reg := stateNotRegistered
	switch {
	case err != nil:
		reg = stateUnreadable
	case st.registered:
		reg = stateRegistered
	}
	if s.cfg.Hostname != "" {
		return s.cfg.Hostname, reg, nil
	}
	switch reg {
	case stateRegistered:
		return st.hostname, reg, nil
	case stateUnreadable:
		name := s.cfg.UnreadableStateHostname
		if name == "" {
			name = DefaultHostname
		}
		s.log.Warn("tsnet: "+err.Error()+", so this start cannot tell which name the node has, and registers it as "+
			"earlier versions did; set tailscale.hostname to choose the node's name",
			slog.String("name", name))
		return name, reg, nil
	}
	return DefaultHostname, reg, nil
}
