// Tsnet integration glue for `bridge serve` (mode dispatch) AND
// the `bridge tsnet auth|status|logout` operator subcommands.
//
// Lives alongside cmd/bridge/tailscale.go so the two integration
// paths share a directory but have clearly-distinct files. The
// internal/tsnet module owns the wrapper; this file owns the
// process-level wiring (config → Server, admin adapter, CLI
// subcommands).
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/admin"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/tsnet"
	"tailscale.com/ipn/ipnstate"
)

// loadConfigForCmd parses a `--config` flag from args and loads the
// resulting bridge.yaml for bridge cmd. Shared by `bridge tsnet auth` and
// `status` — they need the same config + the same flag shape, and a helper
// avoids near-identical flag.Parse blocks (logout parses a flag of its own,
// --force). The tsnet server
// they build keeps its state in the data dir, so a data dir its record
// names while its volume is not mounted is refused first, in cmd's name
// (backlog B727).
func loadConfigForCmd(cmd string, args []string, stderr io.Writer) (*config.Config, error) {
	fs := flag.NewFlagSet("tsnet", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", configFlagUsage)
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	cfg, cfgPath, err := loadCLIConfig(*configPath)
	if err != nil {
		fmt.Fprintf(stderr, configLoadFailedFormat, err)
		return nil, err
	}
	if refuseDataDirAway(cmd, cfgPath, cfg.DataDir, stderr) {
		return nil, errDataDirAway
	}
	return cfg, nil
}

// errDataDirAway is loadConfigForCmd's error once refuseDataDirAway has said
// why on stderr.
var errDataDirAway = errors.New("the data directory's volume is not mounted")

// loadConfigAndRequireTsnetMode is the shared gate for all `bridge
// tsnet` subcommands. Loads the config AND verifies tailscale.mode
// is exactly "tsnet". Surfaces EffectiveMode's typo-detection
// error explicitly — pre-fix, the subcommands collapsed
// `EffectiveMode()` errors into the generic "set mode to tsnet"
// path, which hid config typos and reported the wrong current
// mode. CodeRabbit round-2 on PR #139.
func loadConfigAndRequireTsnetMode(cmd string, args []string, stderr io.Writer) (*config.Config, error) {
	cfg, err := loadConfigForCmd(cmd, args, stderr)
	if err != nil {
		return nil, err
	}
	mode, err := cfg.Tailscale.EffectiveMode()
	if err != nil {
		fmt.Fprintf(stderr, "tailscale.mode: %v\n", err)
		return nil, err
	}
	if mode != config.TailscaleModeTsnet {
		fmt.Fprintf(stderr, "tailscale.mode is %q; set to \"tsnet\" in bridge.yaml to use this command\n", mode)
		return nil, fmt.Errorf("mode mismatch: %s", mode)
	}
	return cfg, nil
}

// tsnetCommandServer builds the tsnet server that bridge tsnet auth and
// status bring up (newTsnetServer), its state dir in the data dir: a test
// stands in for it, so that a gate that let either command past a data dir
// whose volume is away brings no node up on the tailnet and makes nothing
// there.
var tsnetCommandServer = newTsnetServer

// tsnetBeforeStart is the hook every node newTsnetServer builds runs just
// before its upstream start (tsnet.Config.BeforeStart), on all three paths
// that build one: serve, bridge tsnet auth and bridge tsnet status. Nil in
// production; a test sets it to read what the upstream start would see (the
// environment, the node's name) and to stop the start there.
var tsnetBeforeStart tsnet.StartHook

// newTsnetServer builds a configured *tsnet.Server from cfg, which applies
// the diagnostic-log policy to the process (tailscale.uploadDiagnosticLogs:
// TS_NO_LOGS_NO_SUPPORT set true unless it is, before anything starts the
// node) and refuses an inherited TS_NO_LOGS_NO_SUPPORT that does not read as
// a boolean, naming it. Each of its callers runs it once, after the mode gate
// (serve's switch on the mode, and loadConfigAndRequireTsnetMode for auth and
// status), on the caller's goroutine and before anything starts the node. The
// actual tailnet-Up dance happens in Server.Start, called from runServe's
// listener-spawn goroutine.
//
// The node's name is tailscale.hostname, else what the state dir says at the
// start: a registered node keeps its name, a new one is
// tsnet.DefaultHostname, and a state that cannot be read keeps the library
// name earlier versions gave every node (backlog B749). A state file that
// holds nothing refuses the start, whatever tailscale.hostname says, in the
// bridge's words (tsnet.EmptyStateError, backlog B828).
//
// Logger writes to stderr at debug level — production routes this
// through the bridge's existing slog setup (cfg.LogLevel) once the
// app-wide handler is wired. For now stderr is a deliberate
// debugging-friendly default: `bridge tsnet auth` operators want
// to see status updates, and the noise filter already drops the
// firehose.
func newTsnetServer(cfg *config.Config, stderr io.Writer) (*tsnet.Server, error) {
	stateDir := filepath.Join(cfg.DataDir, "tailscale")
	logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))
	return tsnet.NewServer(tsnet.Config{
		AuthKey:                 cfg.Tailscale.AuthKey,
		Hostname:                cfg.Tailscale.Hostname,
		UnreadableStateHostname: cfg.LibraryName,
		StateDir:                stateDir,
		Logger:                  logger,
		UploadDiagnosticLogs:    cfg.Tailscale.UploadDiagnosticLogs,
		BeforeStart:             tsnetBeforeStart,
	})
}

// tailscaleAdminSource is admin.TailscaleStatusProvider-compatible
// AND backed by either the CLI auto-pilot (mode=cli) or the tsnet
// Server (mode=tsnet). The admin tile is a single rendering surface;
// branching on mode happens here, not in the handlers.
//
// When BOTH paths are nil (mode=disabled), Status() returns a
// sentinel "tailscale disabled" tile so the admin UI renders an
// explanatory message instead of an empty card. Real tile design
// for the disabled case is deferred — for now we ship a clear
// short string the operator can read.
type tailscaleAdminSource struct {
	cli   *tailscaleAutoPilot   // nil unless mode=cli
	tsnet tsnetStatusSource     // nil unless mode=tsnet
	cfg   *config.RuntimeConfig // live config — source of Mode + PublicMode
	// stamped onto every snapshot so the admin tile can distinguish
	// "operator set mode=disabled" from "mode=cli but tailscale CLI
	// missing" and hide itself in public mode (where the auto-pilot
	// doesn't apply), and say when an off waits for a restart. Nil-safe
	// in stamp().
	configPath string // absolute path of the runtime config
	// file (post-filepath.Abs); surfaced in the disabled-mode recovery
	// message so operators running with --config <other> see the actual
	// file to edit instead of the hardcoded default. Callers MUST pass
	// the absolute form — passing the raw --config flag value would
	// surface a relative path that's ambiguous once the operator is no
	// longer in the bridge's startup CWD (Qodo + Gemini on PR #152).
	// Empty string falls back to "bridge.yaml" via displayConfigPath so
	// the message stays usable if any future caller ever constructs the
	// struct without one.
}

// newTailscaleAdminSource picks the right source based on which
// of the two backends was constructed. Mode=disabled → both nil,
// Status() returns the "disabled" sentinel; configPath is the
// absolute path of the runtime config file, surfaced in that
// sentinel — the canonical form admin.Cfg already uses, so the
// message points operators at the same file the bridge is
// operating on regardless of CWD changes post-boot.
func newTailscaleAdminSource(cli *tailscaleAutoPilot, ts tsnetStatusSource, configPath string, cfg *config.RuntimeConfig) tailscaleAdminSource {
	return tailscaleAdminSource{cli: cli, tsnet: ts, configPath: configPath, cfg: cfg}
}

// running says which of the two backends this process still runs: the CLI
// auto-pilot until it is disabled, the built-in node from its construction to
// the restart (one that is starting, or whose start failed, is wired too), or
// neither, which is disabled. It reads memory alone, and never the configured
// mode: the owner may have saved another since serve built one of the two.
func (s tailscaleAdminSource) running() config.TailscaleMode {
	switch {
	case s.cli != nil && !s.cli.disabled.Load():
		return config.TailscaleModeCLI
	case s.tsnet != nil:
		return config.TailscaleModeTsnet
	default:
		return config.TailscaleModeDisabled
	}
}

// stamp annotates a computed snapshot with the configured Tailscale mode
// and the public-mode posture, both read live from cfg, and with whether an
// off is still to come: the mode reads disabled while this process has its
// built-in node, whatever that node's own status says (backlog B1839). This
// is the single source of truth that lets the admin tile tell apart
// "operator-disabled" from "cli-mode-but-no-CLI" and hide itself in
// public mode. Nil-safe so test wiring without a cfgHolder still works.
func (s tailscaleAdminSource) stamp(out admin.TailscaleStatus) admin.TailscaleStatus {
	if s.cfg == nil {
		return out
	}
	cfg := s.cfg.Load()
	if cfg == nil {
		return out
	}
	if mode, err := cfg.Tailscale.EffectiveMode(); err == nil {
		out.Mode = string(mode)
		out.DisablePending = mode == config.TailscaleModeDisabled && s.running() == config.TailscaleModeTsnet
	}
	out.PublicMode = cfg.IsPublic()
	return out
}

// displayConfigPath returns the operator-facing config-file reference.
// Surfaces the actual --config value when set; falls back to the
// default file name when empty. Defensive — keeps the recovery hint
// usable if a future caller ever constructs the source without
// threading a path through.
func (s tailscaleAdminSource) displayConfigPath() string {
	if s.configPath == "" {
		return defaultConfigPath
	}
	return s.configPath
}

// adminStatusTimeout caps how long admin handlers will wait on the
// tsnet LocalClient before degrading to a "stalled" tile. Without
// this, a hung control-plane connection makes the admin UI
// unresponsive instead of surfacing the failure. CodeRabbit Major
// + Gemini medium on PR #139.
const adminStatusTimeout = 5 * time.Second

func (s tailscaleAdminSource) Status() admin.TailscaleStatus {
	return s.StatusContext(context.Background())
}

// StatusContext is Status on its caller's context, which the console's
// reads hand it (an event stream's ends at its home-network socket's
// retirement and at the shutdown, backlog B989): the embedded node's
// status waits on ctx, bounded by adminStatusTimeout as before; the CLI
// auto-pilot's is its snapshot, which waits on nothing.
func (s tailscaleAdminSource) StatusContext(ctx context.Context) admin.TailscaleStatus {
	if s.cli != nil {
		return s.stamp(toAdminStatus(s.cli.Snapshot()))
	}
	if s.tsnet != nil {
		ctx, cancel := context.WithTimeout(ctx, adminStatusTimeout)
		defer cancel()
		return s.stamp(tsnetAdminStatus(ctx, s.tsnet))
	}
	// Both backends nil. This is the genuine mode=disabled case OR the
	// "operator changed mode to cli/tsnet in Settings but hasn't
	// restarted yet" case (the auto-pilot is wired once at startup, so
	// the running process is still disabled while cfg already reads the
	// new mode). Make the message honest about which it is — the prior
	// fixed "set tailscale.mode to cli or tsnet" text was actively
	// misleading when cfg already said cli (the operator's screenshot:
	// dropdown shows cli, tile says "set mode to cli").
	out := admin.TailscaleStatus{}
	mode := ""
	if s.cfg != nil {
		if c := s.cfg.Load(); c != nil {
			if m, err := c.Tailscale.EffectiveMode(); err == nil {
				mode = string(m)
			}
		}
	}
	switch mode {
	case "cli", "tsnet":
		out.LastError = fmt.Sprintf(
			"Tailscale mode is %q but the auto-pilot isn't running — restart the bridge to apply (or, for cli mode, install the tailscale CLI on this host). Config: %q.",
			mode, s.displayConfigPath(),
		)
	default:
		// %q (not %s) for the config path: paths can contain spaces,
		// and matching the visual treatment of "cli" / "tsnet" keeps
		// the rendered sentence unambiguous.
		out.LastError = fmt.Sprintf(
			"Tailscale integration disabled. To enable, set tailscale.mode to %q or %q in %q and restart the bridge.",
			"cli", "tsnet", s.displayConfigPath(),
		)
	}
	return s.stamp(out)
}

func (s tailscaleAdminSource) RefreshNow(ctx context.Context) admin.TailscaleStatus {
	if s.cli != nil {
		return s.stamp(toAdminStatus(s.cli.RefreshNow(ctx)))
	}
	if s.tsnet != nil {
		// Honour the caller's context (Gemini medium on PR #139:
		// the prior implementation ignored ctx and used
		// context.Background, defeating any caller-side timeout).
		// Cap with adminStatusTimeout so a hung tsnet doesn't sit
		// past the admin handler's expectations even when the
		// caller passed a longer ctx.
		bounded, cancel := context.WithTimeout(ctx, adminStatusTimeout)
		defer cancel()
		return s.stamp(tsnetAdminStatus(bounded, s.tsnet))
	}
	// Disabled mode: no live state to refresh. Return the same
	// (already-stamped) sentinel Status() returns.
	return s.Status()
}

// tsnetStatusSource is what the admin tile reads from the embedded node:
// a tsnetNode, narrowed to its reads. LastStartError and LogsRequired are
// how a tailnet that requires the logs this node does not upload reaches
// the tile, after a start it refused and while the node runs, and
// LastStartError how the bridge's own refusal of a state file that holds
// nothing does; Uploads is the upload policy's status, which the tile shows
// whatever the tailnet says.
type tsnetStatusSource interface {
	Status(context.Context) (*ipnstate.Status, error)
	CertDomains() []string
	LastStartError() error
	LogsRequired(*ipnstate.Status) error
	Uploads() tsnet.Uploads
}

// tsnetAdminStatus translates the tsnet Server's live tailnet view
// into admin.TailscaleStatus. Maps the upstream ipnstate.Status
// fields onto the admin tile shape — keeping the tile rendering
// code path-agnostic. Honours `ctx` so admin handlers can bound
// the live LocalClient call.
//
// A tailnet that requires Tailscale's logs, which this node does not
// upload, is said in the bridge's words (tsnet.LogsRequiredError) in
// LastError: after a start it refused, when there is no node to ask for a
// status, and while the node runs, from its status's health, beside the
// backend state (Stopped) the status reports. A start the bridge refused
// over a state file that holds nothing (tsnet.EmptyStateError, whose words
// name no path) is said there too.
//
// A node that isn't up (tsnet.ErrNotUp) is Starting while no start of it has
// failed, for as long as serve keeps trying, with no error and no backend
// state; and any other start that failed is one fixed sentence in LastError
// (backlog B1982). Upstream's own error stays in the log: it can hold a path, a
// key or a sign-in link, and the tile is served to every signed-in console.
//
// What holds the node's diagnostic-log uploads off where the config allows
// them (tsnet.Uploads.HeldOff: the launch environment, this process
// earlier, a stop that gave up on a start which allowed them, or something
// else in it) is said in UploadsHeldOff, a line of its own, for a node the
// tailnet accepted as for one it refused, so a running node's badge,
// backend state and endpoints stay as they are.
func tsnetAdminStatus(ctx context.Context, s tsnetStatusSource) admin.TailscaleStatus {
	out := admin.TailscaleStatus{
		// CLIAvailable lights the "I can talk to tailscale" indicator
		// in the admin UI. Under tsnet mode it's effectively always
		// true once Start has succeeded — we don't shell out so
		// there's no CLI to "find".
		CLIAvailable: true,
	}
	if held := s.Uploads().HeldOff(); held != "" {
		out.UploadsHeldOff = "Tailscale's diagnostic log uploads are off, although tailscale.uploadDiagnosticLogs " +
			"is true: " + held
	}
	var refused *tsnet.LogsRequiredError
	var empty *tsnet.EmptyStateError
	switch last := s.LastStartError(); {
	case errors.As(last, &refused):
		out.LastError = refused.Error()
		return out
	case errors.As(last, &empty):
		out.LastError = empty.Error()
		return out
	case last != nil:
		out.LastError = "Tailscale didn't start. The reason is in the bridge's log. To read it, open Diagnostics, " +
			"Export logs, choose Everything and a period that goes back to the bridge's start, and download the log. " +
			"Restart the bridge once it is fixed."
		return out
	}
	st, err := s.Status(ctx)
	if errors.Is(err, tsnet.ErrNotUp) {
		out.Starting = true
		return out
	}
	if err != nil {
		out.LastError = fmt.Sprintf("tsnet status: %v", err)
		return out
	}
	if err := s.LogsRequired(st); err != nil {
		out.LastError = err.Error()
	}
	// Surface BackendState unconditionally so consumers (api layer's
	// `/v1/health.endpoints` advertising in particular) can gate on
	// "Running" vs the pre-auth states (NeedsLogin / NeedsMachineAuth /
	// NoState). The pre-fix path only inferred up-ness from the
	// presence of a MagicDNSName, which is a weaker signal — Self can
	// carry a populated DNSName across an explicit logout for a brief
	// window before the local state is fully torn down.
	out.BackendState = st.BackendState
	if st.Self != nil {
		out.NodeName = st.Self.HostName
		if len(st.Self.TailscaleIPs) > 0 {
			out.MagicDNSName = st.Self.DNSName
		}
		// Always copy the tailnet IPs even if MagicDNSName is empty —
		// the api-layer advertising gate is independent and may have
		// its own MagicDNSName-required rule (it does, per the plan,
		// since the LE cert covers the hostname only — but the
		// representation here should be honest about what tsnet has).
		for _, ip := range st.Self.TailscaleIPs {
			out.TailscaleIPs = append(out.TailscaleIPs, ip.String())
		}
	}
	domains := s.CertDomains()
	out.HTTPSCertsEnabled = len(domains) > 0
	// Cert presence + expiry — tsnet manages LE certs in-process so
	// we don't have a "file on disk" notion. Mark CertPresent true
	// when we have at least one cert domain; CertNotAfter is left
	// zero (the upstream LocalClient doesn't expose the parsed
	// cert expiry; surfacing this would require a separate ACME
	// API call).
	out.CertPresent = out.HTTPSCertsEnabled
	return out
}

// tsnetCmd is the dispatcher for `bridge tsnet [auth|status|logout]`.
// Wired into run()'s subcommand switch.
func tsnetCmd(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) < 1 {
		fmt.Fprintln(stderr, "usage: bridge tsnet <auth|status|logout> [flags]")
		return 2
	}
	switch args[0] {
	case "auth":
		return tsnetAuthCmd(ctx, args[1:], stdout, stderr)
	case "status":
		return tsnetStatusCmd(ctx, args[1:], stdout, stderr)
	case "logout":
		return tsnetLogoutCmd(args[1:], stdin, stdout, stderr)
	case "-h", "--help", "help":
		fmt.Fprintln(stdout, `bridge tsnet — embedded tailnet node management

Subcommands:
  auth    Authenticate this bridge to the tailnet (interactive on first run)
  status  Print the current tailnet status as JSON
  logout  Wipe the tsnet state dir (operator-confirmed; requires re-auth on next start)`)
		return 0
	}
	fmt.Fprintf(stderr, "unknown tsnet subcommand: %s\n", args[0])
	return 2
}

// tsnetAuthCmd runs the interactive-auth flow. Loads the bridge
// config, constructs a Server with no AuthKey override, calls
// Start in a goroutine, polls AuthURL() until non-empty, prints
// it, and waits for Start to return (signalling the operator
// completed the browser auth).
//
// On a host that already has persisted state, Start returns
// immediately without printing anything — operator sees "already
// authenticated" and exits clean.
func tsnetAuthCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	cfg, err := loadConfigAndRequireTsnetMode("tsnet auth", args, stderr)
	if err != nil {
		return 1
	}
	server, err := tsnetCommandServer(cfg, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "construct tsnet server: %v\n", err)
		return 1
	}
	defer server.Close()

	// Up to 5 minutes of human time for the browser auth. On a
	// fresh tailnet account that's plenty; on already-authed state
	// Start returns near-instantly so the timeout doesn't bite.
	authCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	startErr := make(chan error, 1)
	go func() { startErr <- server.Start(authCtx) }()

	// Poll for AuthURL surfacing. Print it the moment it lands so
	// the operator can click immediately. If no URL ever surfaces
	// (already-authed path), Start returns and we exit clean.
	urlPrinted := false
	pollT := time.NewTicker(200 * time.Millisecond)
	defer pollT.Stop()

	for {
		select {
		case err := <-startErr:
			if err != nil {
				fmt.Fprintf(stderr, "tsnet auth: %v\n", err)
				return 1
			}
			if !urlPrinted {
				fmt.Fprintln(stdout, "tsnet: already authenticated (state present from prior run)")
			} else {
				fmt.Fprintln(stdout, "tsnet: authentication complete")
			}
			return 0
		case <-pollT.C:
			if !urlPrinted {
				if u := server.AuthURL(); u != "" {
					fmt.Fprintf(stdout, "Open this URL in a browser to authenticate the bridge:\n  %s\n", u)
					urlPrinted = true
				}
			}
		case <-ctx.Done():
			fmt.Fprintln(stderr, "tsnet auth: cancelled")
			return 1
		}
	}
}

// tsnetStatusCmd prints the tsnet Server's live status as JSON.
// Caller-friendly for scripts (parseable) and operators (pretty-
// printed). Doesn't require interactive auth — works on any
// previously-auth'd state.
func tsnetStatusCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	cfg, err := loadConfigAndRequireTsnetMode("tsnet status", args, stderr)
	if err != nil {
		return 1
	}
	server, err := tsnetCommandServer(cfg, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "construct tsnet server: %v\n", err)
		return 1
	}
	defer server.Close()

	startCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := server.Start(startCtx); err != nil {
		fmt.Fprintf(stderr, "tsnet start: %v\n", err)
		return 1
	}
	// Bound the live LocalClient call (CodeRabbit Major round-2
	// on PR #139). A stalled control plane shouldn't hang
	// `bridge tsnet status` on the operator's terminal — fail
	// fast at adminStatusTimeout so the caller can see the
	// failure mode and try again.
	statusCtx, statusCancel := context.WithTimeout(ctx, adminStatusTimeout)
	defer statusCancel()
	st, err := server.Status(statusCtx)
	if err != nil {
		fmt.Fprintf(stderr, "tsnet status: %v\n", err)
		return 1
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(st); err != nil {
		fmt.Fprintf(stderr, "encode status: %v\n", err)
		return 1
	}
	return 0
}

// logoutConfirmPhrase is the operator-typed string `tsnetLogoutCmd`
// requires before wiping state. A single "y" / "yes" was too easy
// to fat-finger (CodeRabbit Major on PR #139); requiring a
// destructive-action-flavoured phrase makes accidental wipe
// vanishingly unlikely.
const logoutConfirmPhrase = "WIPE"

// tsnetLogoutCmd wipes the tsnet state dir AFTER an operator
// confirmation prompt. Wiping kicks the bridge off the tailnet —
// next start will require re-auth (interactive OAuth or AuthKey).
//
// Detects a running `bridge serve` by probing the admin port; if
// the bridge is live, refuses unless `--force` is set. Wiping
// state under a live server can leave runtime/disk state
// inconsistent.
func tsnetLogoutCmd(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("tsnet logout", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", configFlagUsage)
	force := fs.Bool("force", false, "skip running-instance check")
	if err := fs.Parse(args); err != nil {
		return 1
	}
	if refuseStrayArgument(fs, "tsnet logout", stderr) {
		return 2
	}
	cfg, cfgPath, err := loadCLIConfig(*configPath)
	if err != nil {
		fmt.Fprintf(stderr, configLoadFailedFormat, err)
		return 1
	}
	// A state dir missing with its volume is not one already logged out.
	if refuseDataDirAway("tsnet logout", cfgPath, cfg.DataDir, stderr) {
		return 1
	}
	mode, modeErr := cfg.Tailscale.EffectiveMode()
	if modeErr != nil {
		fmt.Fprintf(stderr, "tailscale config: %v\n", modeErr)
		return 1
	}
	if mode != config.TailscaleModeTsnet {
		fmt.Fprintf(stderr, "tailscale.mode is %q, not %q — nothing to wipe\n", mode, config.TailscaleModeTsnet)
		return 1
	}

	stateDir := filepath.Join(cfg.DataDir, "tailscale")
	if _, err := os.Stat(stateDir); os.IsNotExist(err) {
		fmt.Fprintln(stdout, "tsnet: no state to wipe (already logged out)")
		return 0
	}

	// Detect a running bridge by probing the admin port. Same
	// pattern as tryLibraryViaAdmin (cmd/bridge/library.go).
	if !*force {
		if running := isAdminAlive(cfg); running {
			fmt.Fprintln(stderr, "tsnet logout: a bridge instance appears to be running (admin port responded).")
			fmt.Fprintln(stderr, "  stop the bridge first (`bridge stop` or the platform service manager),")
			fmt.Fprintln(stderr, "  or pass --force to override.")
			return 1
		}
	}

	fmt.Fprintf(stdout, `About to wipe tsnet state at %s.

This logs the bridge off the tailnet; next start will require re-auth.

Type %q to confirm, anything else to cancel: `, stateDir, logoutConfirmPhrase)

	// Use a bufio.Scanner instead of fmt.Fscanln. Fscanln stops at
	// the first whitespace AND surfaces a brittle "unexpected
	// newline" string we previously matched against — Gemini medium
	// on PR #139. Scanner reads whole lines and gives us a clean
	// no-error path on a bare newline.
	scanner := bufio.NewScanner(stdin)
	if !scanner.Scan() {
		// Stdin closed without a line of input (e.g. piped from
		// /dev/null). Treat as cancel — destructive action shouldn't
		// run on empty input.
		if err := scanner.Err(); err != nil {
			fmt.Fprintf(stderr, "read response: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, "cancelled")
		return 0
	}
	resp := strings.TrimSpace(scanner.Text())
	if resp != logoutConfirmPhrase {
		fmt.Fprintln(stdout, "cancelled")
		return 0
	}
	// Re-check liveness right before the destructive op — a bridge may have
	// started while the operator was sitting at the confirmation prompt.
	if !*force && isAdminAlive(cfg) {
		fmt.Fprintln(stderr, "error: bridge came online while waiting for confirmation; aborting. Use --force to override.")
		return 1
	}
	if err := os.RemoveAll(stateDir); err != nil {
		fmt.Fprintf(stderr, "wipe state: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, "tsnet: state wiped. Next `bridge serve` will require re-auth.")
	return 0
}

// isAdminAlive probes the configured admin address with a short
// timeout. Returns true if the admin API responds, indicating a
// running bridge instance. Connection refused / timeout = not
// running.
func isAdminAlive(cfg *config.Config) bool {
	addr := cfg.AdminAddress
	if addr == "" {
		addr = config.DefaultAdminAddress
	}
	// Loopback-map so a Windows false-negative on a wildcard bind can't
	// convince tsnet logout the bridge is stopped and wipe live state.
	addr = probeLoopbackAddr(addr)
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/api/stats", nil)
	if err != nil {
		return false
	}
	client := &http.Client{Timeout: 500 * time.Millisecond}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	// ANY HTTP response means something is listening and serving on the
	// admin port — which is the only question this guard asks. Requiring
	// 200 specifically broke public mode, where an unauthenticated
	// /api/stats correctly answers 401 (or 302 to the login page): the
	// probe read that as "not running" and `bridge tsnet logout` then
	// wiped tsnet state out from under a LIVE server. Failing safe here
	// means treating a reachable port as alive; `--force` remains the
	// operator's override.
	return true
}
