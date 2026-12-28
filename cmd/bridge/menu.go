// The launcher menu shown when `bridge` is run with no arguments on
// a TTY. Reads platform install state via internal/packaging, paints
// a context-aware option list, and dispatches each choice to an
// existing flag-driven entry point (initCmd, runServe, pairCmd, etc.)
// in-process. Non-TTY callers fall through to the existing
// `usage + exit 2` path — automation and CI see zero behavior change.
package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/backup"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/integrity"
	"github.com/acoseac/1-bit-bridge/internal/packaging"
	"github.com/acoseac/1-bit-bridge/internal/updater"
	"github.com/acoseac/1-bit-bridge/internal/version"

	"gopkg.in/yaml.v3"
)

// menuState bundles everything renderMenu and dispatch need to know.
// Resolved once per loop iteration via detectState; the loop calls
// it again after every dispatched action so the user sees an updated
// status line (e.g., after "Install as service" succeeds, the next
// repaint should show ● background service (SCM)).
type menuState struct {
	initialized bool
	cfgPath     string
	kind        packaging.ServiceKind
	kindErr     error // why the check of the installed service could not tell; kind is then KindNone
	isWindows   bool
	isAdmin     bool // Windows: UAC elevation; POSIX: always true
	isRoot      bool // POSIX: euid == 0; Windows: false
	// running reports whether something is answering on the admin
	// address RIGHT NOW, as opposed to `kind`, which only says a
	// service-manager artifact is installed. The two diverge exactly
	// when it matters: a stopped-but-installed bridge still reports its
	// launchd/SCM kind, so the menu used to claim it was up and "Open
	// admin console" opened a connection-refused tab.
	running bool
}

// detectState resolves the menu's view of the world from disk + env.
// Best-effort — a failure of IsAdmin or of the check of the installed
// service degrades to false / KindNone rather than killing the menu loop,
// and the check's error is kept beside its KindNone, so that the status
// line does not call a service it could not check "not installed".
func detectState() menuState {
	cfgPath, ok := packaging.IsInitialized()
	kind, kindErr := installedKindFunc()
	return menuState{
		initialized: ok,
		cfgPath:     cfgPath,
		kind:        kind,
		kindErr:     kindErr,
		isWindows:   runtime.GOOS == "windows",
		isAdmin:     packaging.IsAdmin(),
		isRoot:      packaging.IsRoot(),
		// Only worth asking once there is a config to read the admin
		// address out of.
		running: ok && adminRunningProbe(cfgPath),
	}
}

// menuStateNow is detectState, a seam: a test hands menuLoop a state of its
// own, where the real lookup could find a service this host runs. Production
// code MUST NOT mutate it.
var menuStateNow = detectState

// menuProbeTimeout bounds the run-state dial in detectState.
//
// The probe is SYNCHRONOUS, and deliberately so. A cached value updated
// by a background ticker would be stale exactly when this matters — in
// the moment right after the operator picks Start or Stop, which is the
// transition the run-state display exists to show. The menu is a
// prompt-driven loop rather than a render loop: detectState runs once per
// repaint, immediately after the user pressed Enter, so the worst case is
// a bounded pause before the menu paints, not a frozen UI.
//
// It is bounded tightly because it cannot be assumed to be a loopback
// dial. validateLoopbackAddress sits in the ELSE branch of the config
// validator, so a public-mode bridge may carry a routable admin address —
// and those hosts are firewalled (bridge.ars.md runs ufw), where a DROP
// rule gives a hang rather than an immediate refusal.
const menuProbeTimeout = 150 * time.Millisecond

// adminRunningProbe is the seam tests use to drive detectState's run-state
// without a network. Production code MUST NOT mutate it.
var adminRunningProbe = probeAdminRunning

// probeAdminRunning reports whether the admin port accepts a connection.
//
// Deliberately a bare TCP connect, not an HTTP request: the question is
// "is a process holding this socket", and a bridge that is up but slow to
// answer (mid-scan, cold page cache) must not read as stopped.
// Note it probes cfg.AdminAddress — where the console actually LISTENS —
// which is not always the URL actOpenAdmin displays: in public mode
// operatorAdminURL renders the autocert domain or the reverse-proxy
// origin. That divergence is fine and deliberate. The question here is
// "is the bridge up", and the local bind answers it in every posture,
// whereas dialling the public URL would fold in DNS, TLS and the proxy.
func probeAdminRunning(cfgPath string) bool {
	// adminAddrFromCfg always yields a non-empty address (it falls back to
	// config.DefaultAdminAddress on every failure path), so there is no
	// empty case to guard.
	addr := adminAddrFromCfg(cfgPath)
	ctx, cancel := context.WithTimeout(context.Background(), menuProbeTimeout)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", probeLoopbackAddr(addr))
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// menuOption is one row in the rendered menu. The action closure runs
// in-process when the user picks the row; it returns an exit code if
// the loop should terminate (-1 means "stay in the menu, repaint").
type menuOption struct {
	key    rune
	label  string
	action func(ctx context.Context, in *bufio.Reader, stdout, stderr io.Writer, s menuState) int
}

// optionsFor returns the per-state option list. Pure data — no I/O —
// so the table is unit-testable without a real config dir or service
// install. The order is the visible order; keys are user-typed.
func optionsFor(s menuState) []menuOption {
	switch {
	case !s.initialized:
		return []menuOption{
			{'1', "Setup wizard (init)", actSetup},
			{'2', "Run preflight (doctor)", actDoctor},
			{'Q', "Quit", actQuit},
		}
	case s.kind == packaging.KindNone:
		// Initialized but no service installed, or none that could be
		// checked, which the status line says (kindErr).
		opts := []menuOption{
			{'1', "Start the bridge now (this terminal)", actStartNow},
			{'2', installAsServiceLabel(s), actInstallService},
			{'3', "Pair a device", actPair},
			{'4', "Reset / re-run setup wizard", actSetup},
			{'5', "Uninstall (clean local state)", actUninstall},
			{'Q', "Quit", actQuit},
		}
		return opts
	default:
		// Initialized AND a service-manager artifact is installed.
		//
		// Start is offered UNCONDITIONALLY rather than only when the probe
		// says stopped. Two reasons: picking Stop previously left no menu
		// path back up (`bridge start` existed, but nothing in the menu
		// reached it), and gating rows on the probe would mean a probe that
		// is wrong — a bridge answering on an address we can't dial —
		// silently removes the operator's ability to act. The status line
		// carries the run state; the option list stays complete.
		return []menuOption{
			{'1', "Start service", actStart},
			{'2', "Stop service", actStop},
			{'3', "Restart service", actRestart},
			{'4', "Open admin console", actOpenAdmin},
			{'5', "Pair a device", actPair},
			{'6', "Uninstall service", actUninstall},
			{'Q', "Quit", actQuit},
		}
	}
}

// installAsServiceLabel adapts the install row's label to the
// platform's elevation context: on Windows-non-elevated the SCM path
// is gated so we hint that re-launching as Administrator is needed;
// on POSIX-running-as-root we warn that the install will resolve $HOME
// to /root and break the config dir resolution at next user-context
// launch.
func installAsServiceLabel(s menuState) string {
	base := "Install as a background service"
	if s.isWindows && !s.isAdmin {
		return base + "  (Requires Administrator)"
	}
	if !s.isWindows && s.isRoot {
		return base + "  (Warning: installing as root may break config paths)"
	}
	return base
}

// menuLoop is the top-level entry point. Called from main.go's no-args
// branch when stdin AND stdout are both TTYs. Returns when the user
// picks Quit (exit 0) or an action signals termination (e.g. "Start
// now" propagating runServe's exit code).
//
// CRITICAL: ctx here is plain context.Background() (NOT signal-wired).
// Per-invocation signal scoping happens INSIDE individual actions so
// Ctrl+C cancels just the action's serve session and returns to the
// menu — Go contexts can't be un-canceled, so a single shared
// signal ctx would lock out all subsequent invocations.
//
// SIGINT and SIGTERM at a question of the menu end the process through
// atPrompt, which registers them for that question. Go's default handling
// doesn't end it there: main has registered both for every command. Nor
// does ctx: a cooked-mode bufio read doesn't observe it, and unblocks
// only when the user presses Enter.
func menuLoop(ctx context.Context, in *bufio.Reader, stdout, stderr io.Writer) int {
	for {
		state := menuStateNow()
		fmt.Fprintln(stdout)
		fmt.Fprint(stdout, logo(version.ServerVersion, version.ProtocolVersion))
		writeStatusLine(stdout, state)
		opts := optionsFor(state)
		fmt.Fprint(stdout, renderOptions(opts))
		choice := readMenuChoice(in, stdout, opts)
		var picked menuOption
		for _, o := range opts {
			if o.key == choice {
				picked = o
				break
			}
		}
		if picked.action == nil {
			// readMenuChoice returns 0 on invalid / EOF — repaint.
			continue
		}
		code := picked.action(ctx, in, stdout, stderr, state)
		if code >= 0 {
			return code
		}
		// Action wants the loop to continue. Pause briefly so the
		// user can read whatever the action printed before the
		// menu repaints over it.
		_, _ = atPrompt(func() (string, error) {
			fmt.Fprint(stdout, "\n  ", paint(cDim, "Press Enter to return to the menu..."))
			return in.ReadString('\n')
		})
	}
}

// writeStatusLine renders the two-line status block under the logo:
// initialization + service-kind badge, then the truncated config
// path. Uses paint() colors so a NO_COLOR run still gets readable
// plain text.
func writeStatusLine(w io.Writer, s menuState) {
	initLabel := paint(cDim, "○ not initialized")
	if s.initialized {
		initLabel = paint(cBrightYellow, "● initialized")
	}
	svcLabel := paint(cDim, "○ "+s.kind.Description())
	if s.kindErr != nil {
		svcLabel = paint(cDim, "○ service could not be checked")
	} else if s.kind != packaging.KindNone {
		svcLabel = paint(cBrightYellow, "● "+s.kind.Description())
	}
	fmt.Fprintln(w)
	fmt.Fprintf(w, "  status: %s   %s%s\n", initLabel, svcLabel, runStateSuffix(s))
	if s.cfgPath != "" {
		fmt.Fprintf(w, "  config: %s\n", truncateMid(s.cfgPath, frameWidth-12))
	}
}

// runStateSuffix renders the third status badge: whether the bridge is
// actually up, as distinct from installed.
//
// Empty before init, when there is no config to resolve an admin address
// from and "not running" would be noise on a first-run screen. Shown for
// every initialized state INCLUDING KindNone, because "Start the bridge
// now (this terminal)" in another window is a real and common way for it
// to be up without any service installed.
func runStateSuffix(s menuState) string {
	if !s.initialized {
		return ""
	}
	if s.running {
		return "   " + paint(cBrightYellow, "● running")
	}
	return "   " + paint(cDim, "○ not running")
}

// renderOptions paints the `[1] Start the bridge now ...` rows
// inside a single-line frame at frameWidth. Yellow + bold for the
// `[k]` keys; default fg for the labels.
func renderOptions(opts []menuOption) string {
	var lines []string
	for _, o := range opts {
		key := paint(cBrightYellow+cBold, fmt.Sprintf("[%c]", o.key))
		// Two-space gap between key and label so the labels
		// align visually, regardless of color escape lengths.
		lines = append(lines, key+"  "+o.label)
	}
	return frame("what would you like to do?", lines)
}

// readMenuChoice prints the `>` and reads a line. Returns the first byte
// of the trimmed input upper-cased, or 0 if the input contained any
// `\x1b` byte (arrow-key swallow — discard the line and re-prompt
// silently). Validates against the option set so an unrecognised
// key falls through to a re-prompt rather than dispatching nil.
//
// Documented limitation: bufio.ReadString blocks until newline, so
// a bare ↑ press shows nothing until the user presses Enter (then
// the line containing `\x1b[A` is discarded and the menu repaints).
// Trade-off for not importing golang.org/x/term raw mode — see
// PR #64 plan notes. DO NOT file as "menu hangs on arrow key".
func readMenuChoice(in *bufio.Reader, stdout io.Writer, opts []menuOption) rune {
	line, err := atPrompt(func() (string, error) {
		fmt.Fprint(stdout, "\n  ", paint(cBoldMagenta, ">"), " ")
		return in.ReadString('\n')
	})
	if err != nil && len(line) == 0 {
		// EOF or pipe-closed — exit the loop cleanly.
		return 'Q'
	}
	// Any arrow-key (or other CSI) escape sequence in the line ⇒
	// drop the whole line and re-prompt. Returning 0 signals the
	// loop's "no valid pick, repaint" path.
	if strings.ContainsRune(line, '\x1b') {
		return 0
	}
	trimmed := strings.TrimSpace(line)
	if len(trimmed) == 0 {
		return 0
	}
	pick := rune(trimmed[0])
	if pick >= 'a' && pick <= 'z' {
		pick = pick - 'a' + 'A'
	}
	for _, o := range opts {
		if o.key == pick {
			return pick
		}
	}
	return 0
}

// --- per-action handlers ---
//
// Each returns -1 to keep the menu loop running, or a non-negative
// exit code to terminate. Dispatch wraps the handler signature; each
// function delegates to the existing flag-driven entry points so the
// menu is purely a UI shell over the same code paths as the CLI.

// actQuit terminates the loop with exit 0.
func actQuit(_ context.Context, _ *bufio.Reader, stdout, _ io.Writer, _ menuState) int {
	fmt.Fprintln(stdout)
	fmt.Fprintln(stdout, paint(cDim, "  goodbye."))
	return 0
}

// actSetup runs the existing init wizard. Args is empty so the
// wizard prompts for everything; non-interactive flags (--yes etc.)
// are not exposed via the menu — automation should keep using the
// flag-driven path.
//
// CRITICAL: pass the menu's shared *bufio.Reader through to initCmd,
// not bare os.Stdin. Two bufio.Readers wrapping the same underlying
// fd each maintain their own buffer; if the menu read partially
// buffered the next chunk before dispatching here, the inner
// initCmd reader would miss those bytes and prompt-input would
// desync. initCmd's own `bufio.NewReader(stdin)` over our existing
// bufio.Reader works correctly — the inner reader satisfies its
// reads from the outer's buffer + downstream fd transparently.
func actSetup(_ context.Context, in *bufio.Reader, stdout, stderr io.Writer, _ menuState) int {
	_ = initCmd(nil, in, stdout, stderr)
	return -1
}

// actDoctor runs the preflight against the platform-default paths.
// Useful when the user wants to debug a "doctor failed" before
// committing to a setup wizard.
//
// It names the platform path explicitly, although that is the path a
// bare `bridge doctor` falls back to. A bare run tries ./bridge.yaml
// FIRST, like every other subcommand, and the menu's view of the world
// is the platform install alone (detectState). This row is offered only
// before that install exists, beside the Setup wizard that will write
// it, so from a directory holding its own bridge.yaml (a test fixture,
// a second instance) the bare form would grade that file instead of the
// directory Setup is about to write to.
//
// And it names the path with PRE-SETUP semantics, which is why this
// calls buildDoctorDepsFor rather than passing --config. A --config that
// names a missing file FAILs, because an operator who names a file
// asserts it exists. Here the file's absence is exactly the state this
// row exists for, so it reads as "none found", ok.
func actDoctor(_ context.Context, _ *bufio.Reader, stdout, stderr io.Writer, s menuState) int {
	_ = runDoctorReport(buildDoctorDepsFor(s.cfgPath, true), false, false, stdout, stderr)
	return -1
}

// runServeForMenu is the test seam. Production points it at runServe;
// tests override to assert on the ctx without standing up a real
// HTTPS server. Required so TestServeContextNotShared can verify the
// per-invocation signal-scope contract that protects against the
// "Go contexts can't be un-canceled" footgun documented at the top
// of runServe.
var runServeForMenu = runServe

// menuNoConfigHint is the stderr line printed from every menu action
// that requires a loaded `bridge.yaml` (start now, install service,
// pair device). Three call sites; one literal so the wording stays
// consistent.
const menuNoConfigHint = "  no bridge.yaml found — run Setup wizard first."

// menuServeMu guards menuServeSeq and completedMenuServes, which track
// completed launcher-menu serve invocations that still own an active backup
// hold in this process (backlog B1406).
var (
	menuServeMu         sync.Mutex
	menuServeSeq        uint64
	completedMenuServes = map[uint64]struct{}{}
)

// beginMenuServe allocates a unique backup-hold origin for an actStartNow
// invocation and snapshots completed earlier launcher serves that still have
// an active backup hold in this process, pruning any whose holds have ended.
func beginMenuServe() (origin uint64, prior map[uint64]bool) {
	menuServeMu.Lock()
	defer menuServeMu.Unlock()
	menuServeSeq++
	origin = menuServeSeq
	for id := range completedMenuServes {
		if backup.OriginHasActiveHold(id) {
			if prior == nil {
				prior = make(map[uint64]bool)
			}
			prior[id] = true
		} else {
			delete(completedMenuServes, id)
		}
	}
	return origin, prior
}

// endMenuServe records origin as a completed launcher-menu serve if any
// backup hold it started is still active when serve returns.
func endMenuServe(origin uint64) {
	if origin == 0 || !backup.OriginHasActiveHold(origin) {
		return
	}
	menuServeMu.Lock()
	completedMenuServes[origin] = struct{}{}
	menuServeMu.Unlock()
}

// menuUpdater is the updater of the last serve this menu started that built
// one. Serve's drain is bounded, so a swap of its can land once serve has
// returned: actStartNow asks it again before it serves. The menu's goroutine
// alone reads and writes it.
var menuUpdater *updater.Updater

// menuStarted is when this process started, by the wall clock, as an install
// marker's times are. A test sets it.
var menuStarted = time.Now().Round(0)

// menuUpdateInstalled is what actStartNow says as it ends the menu.
const menuUpdateInstalled = "\n  An update was installed, and this menu still runs the old version.\n" +
	"  It closes now: run bridge again to use the new version.\n"

// menuReplaced reports whether this menu runs a program an install has
// replaced, which its next serve would put back (backlog B1869): the last
// serve's updater swapped it, or the install marker in the data dir serve
// would use says so of an install armed since this process started, as
// `bridge update` in another terminal leaves it. An earlier install is
// serve's to judge, whose housekeeping puts back a program that really
// failed. An install or a rollback of that updater's still under way is
// waited for first (updater.Updater.WaitSwap): this process is the one that
// finishes it. A marker that updater armed is then no yes: its swap did not
// land, and the old program is back. It only reads, and answers no where it
// cannot: serve says why.
func menuReplaced(cfgPath string) bool {
	menuUpdater.WaitSwap()
	if menuUpdater.SwapPending() {
		return true
	}
	cfg, path, _, _, err := loadServeConfigFile(cfgPath)
	if err != nil || dataDirAway(path, cfg.DataDir) != nil {
		return false
	}
	st, err := updater.LoadState(cfg.DataDir)
	return err == nil && !menuUpdater.Armed(st) && st.AttemptedAt.After(menuStarted) &&
		updater.DecideBootAction(st, version.ServerVersion, time.Now()) == updater.BootInstallFailed
}

// actStartNow drives a foreground serve session. CRITICAL: each
// invocation gets its own signal.NotifyContext scope so a Ctrl+C
// cancels just this serve, not the menu's outer ctx. A second
// invocation works because the previous serveCtx was scoped here.
//
// It ends the menu, before that serve or after it, where an install has
// replaced the program this process runs (menuReplaced).
func actStartNow(_ context.Context, _ *bufio.Reader, stdout, stderr io.Writer, s menuState) int {
	if s.cfgPath == "" {
		fmt.Fprintln(stderr, menuNoConfigHint)
		return -1
	}
	if menuReplaced(s.cfgPath) {
		fmt.Fprint(stdout, paint(cBrightYellow, menuUpdateInstalled))
		return 0
	}
	origin, prior := beginMenuServe()
	defer endMenuServe(origin)
	serveCtx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	fmt.Fprint(stdout, paint(cBrightCyan, "\n  Starting the bridge — Ctrl+C to stop and return to the menu.\n\n"))
	code := runServeForMenu(serveCtx, serveOpts{
		configPath:             s.cfgPath,
		menuBackupOrigin:       origin,
		priorMenuBackupOrigins: prior,
		updaterBuilt:           func(u *updater.Updater) { menuUpdater = u },
	}, stdout, stderr)
	if menuReplaced(s.cfgPath) {
		fmt.Fprint(stdout, paint(cBrightYellow, menuUpdateInstalled))
		return code
	}
	fmt.Fprint(stdout, paint(cDim, "\n  Bridge stopped. Returning to the menu.\n"))
	return -1
}

// actInstallService routes to the existing packaging.Install path, through
// initHost, where a test stands in for it.
// On Windows-non-elevated, the SCM-install option is gated by
// installAsServiceLabel; if the user picks it anyway, we surface the
// elevation error inline rather than letting it crash the menu.
func actInstallService(_ context.Context, in *bufio.Reader, stdout, stderr io.Writer, s menuState) int {
	if s.cfgPath == "" {
		fmt.Fprintln(stderr, menuNoConfigHint)
		return -1
	}
	// POSIX-running-as-root install is destructive (resolves $HOME
	// to /root). Confirm with a typed acknowledgment; bare yes/no
	// is too easy to mash.
	if !s.isWindows && s.isRoot {
		fmt.Fprintln(stdout)
		fmt.Fprintln(stdout, paint(cBrightYellow, "  Running as root will resolve $HOME to /root and"))
		fmt.Fprintln(stdout, paint(cBrightYellow, "  silently break the bridge config dir at next launch."))
		fmt.Fprintln(stdout, paint(cBrightYellow, "  Type INSTALL-AS-ROOT to proceed:"))
		line, _ := atPrompt(func() (string, error) {
			fmt.Fprint(stdout, "  > ")
			return in.ReadString('\n')
		})
		if strings.TrimSpace(line) != "INSTALL-AS-ROOT" {
			fmt.Fprintln(stdout, "  cancelled.")
			return -1
		}
	}
	if s.isWindows && !s.isAdmin {
		fmt.Fprintln(stdout, paint(cBrightYellow, "\n  SCM install requires Administrator."))
		fmt.Fprintln(stdout, paint(cDim, "  Re-launch this terminal with \"Run as Administrator\","))
		fmt.Fprintln(stdout, paint(cDim, "  then return here and pick this option again."))
		return -1
	}
	binary, err := os.Executable()
	if err != nil || binary == "" {
		binary = os.Args[0]
	}
	if resolved, lerr := filepath.EvalSymlinks(binary); lerr == nil {
		binary = resolved
	}
	// Match init.go's install pattern exactly: WorkingDir is the
	// resolved data dir (launchd / systemd templates embed it as
	// WorkingDirectory), DefaultLogPath errors are surfaced (not
	// swallowed), and the log dir is mkdir'd before Install.
	// Skipping any of these produces a service unit with empty
	// WorkingDirectory or an unwritable log path — symptoms include
	// "service installed" success followed by a daemon that never
	// listens (qodo PR #65 catch).
	//
	// Off Windows the data dir is serve's own, made as serve makes it
	// (prepareKeptDataDir, backlog B1870): systemd and launchd change into
	// it before they start the bridge. Windows reads no working directory.
	dataDir := filepath.Join(filepath.Dir(s.cfgPath), "data")
	if !s.isWindows {
		// What serve refuses of a config it loads (serveConfigRefusal) comes
		// first; a config it does not load is prepareKeptDataDir's to refuse.
		if cfg, path, _, _, err := loadServeConfigFile(s.cfgPath); err == nil {
			if refusal := serveConfigRefusal(cfg, path); refusal != nil {
				fmt.Fprintln(stderr, refusal.printed)
				fmt.Fprintln(stdout, "  service not installed.")
				return -1
			}
		}
		var ok bool
		if dataDir, ok = prepareKeptDataDir(s.cfgPath, stdout, stderr); !ok {
			fmt.Fprintln(stdout, "  service not installed.")
			return -1
		}
	}
	logPath, err := packaging.DefaultLogPath()
	if err != nil {
		fmt.Fprintf(stderr, "  resolve log path: %v\n", err)
		return -1
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		fmt.Fprintf(stderr, "  mkdir log dir: %v\n", err)
		return -1
	}
	params := packaging.Params{
		BinaryPath: binary,
		ConfigPath: s.cfgPath,
		WorkingDir: dataDir,
		LogPath:    logPath,
	}
	unitPath, err := initHost.install(params)
	if err != nil {
		fmt.Fprintf(stderr, "  install failed: %v\n", err)
		return -1
	}
	fmt.Fprintf(stdout, "  service installed: %s\n", unitPath)
	return -1
}

// actPair mints a new bearer token via the existing pair codepath.
// Prompts for the device name first; the underlying pairCmd refuses
// without --name so we have to gather it interactively.
func actPair(_ context.Context, in *bufio.Reader, stdout, stderr io.Writer, s menuState) int {
	if s.cfgPath == "" {
		fmt.Fprintln(stderr, menuNoConfigHint)
		return -1
	}
	fmt.Fprintln(stdout)
	line, _ := atPrompt(func() (string, error) {
		fmt.Fprint(stdout, "  Device name (e.g. \"iPhone 15 Pro\"): ")
		return in.ReadString('\n')
	})
	name := strings.TrimSpace(line)
	if name == "" {
		fmt.Fprintln(stdout, "  cancelled.")
		return -1
	}
	_ = pairCmd([]string{"--config", s.cfgPath, "--name", name}, stdout, stderr)
	return -1
}

// uninstallService is packaging.Uninstall behind a seam, so the wipe
// gate in actUninstall can be driven without a real system-level
// install — installedKindForOS probes absolute paths
// (/Library/LaunchDaemons, /etc/systemd/system) a test cannot create
// without root.
//
// A package var rather than a parameter because actUninstall's
// signature is the menu's dispatch contract, shared with every other
// act*; and safe as one because the menu is a single-threaded TTY
// dispatcher with no concurrent reader — unlike the seams this repo
// warns about, where a package-var write can race a live handler.
//
// Declared BEFORE actUninstall's own docblock, with a blank line
// between: glued after it, this paragraph became actUninstall's
// documentation and left the real one describing a var (#964's rule —
// a doc comment must be attached to the declaration it names).
var uninstallService = packaging.Uninstall

// Why the uninstall row withholds the wipe. Each says what is known in its
// case and no more: a removal that failed can have taken the service and left
// the Startup launcher, so its reason does not call the service installed, and
// the one over a library folder is true of a folder that overlaps the settings
// folder and of one that could not be compared with it.
const (
	wipeKeptInstalled = "  Skipping the config + data wipe while the service is still installed —\n" +
		"  it would delete the certs, tokens and database from under a service the\n" +
		"  system will restart. Remove the service first, then run this again.\n"
	wipeKeptUnfinished = "  Skipping the config + data wipe: the removal did not finish, so the\n" +
		"  settings, certs, tokens and database are kept.\n"
	wipeKeptUnchecked = "  Skipping the config + data wipe: the service could not be checked —\n" +
		"  %v\n" +
		"  If one is installed, the wipe would delete the certs, tokens and database\n" +
		"  from under it.\n"
	wipeKeptLibrary = "  Skipping the config + data wipe: the library folder\n" +
		"    %s\n" +
		"  and the settings folder\n" +
		"    %s\n" +
		"  overlap, or the bridge cannot tell whether they do, so the wipe could\n" +
		"  delete your music. Move the music somewhere else and give the bridge the\n" +
		"  new place, or delete the bridge's own files by hand.\n"
	wipeKeptUnread = "  Skipping the config + data wipe: the library's place could not be read from\n" +
		"    %s\n" +
		"  so the wipe could delete your music. Repair that file, or move the whole\n" +
		"  settings folder aside by hand.\n"
)

// serviceKeepsSettings asks anew what service is installed, keeps a kind it
// finds in s, and answers why the wipe must not run: "" where no service is
// installed, and only there. A check that could not tell counts as a service
// (backlog B1831).
//
// The hazard does not care WHY a service is there: os.RemoveAll(cfgDir)
// takes the certs, the tokens and the database, the service manager restarts
// the bridge into an empty config dir, and every paired device breaks on the
// re-minted cert. So the question is "is a service installed", not "did the
// uninstall fail" (#980), and not menuState.running: an
// installed-but-stopped service is started by launchd/SCM later and finds the
// config gone, which is the same broken state one reboot deferred. Nor is it
// whose settings that service uses: one by the bridge's name is enough.
func serviceKeepsSettings(s *menuState) string {
	kind, err := installedKindFunc()
	if err != nil {
		return fmt.Sprintf(wipeKeptUnchecked, err)
	}
	if s.kind = kind; kind == packaging.KindNone {
		return ""
	}
	return wipeKeptInstalled
}

// libraryOverlaps is integrity.LibraryLayout.Overlap, as a variable so that a
// test can change the settings while a comparison runs.
var libraryOverlaps = integrity.LibraryLayout.Overlap

// libraryKeepsSettings reads the settings file anew, and answers why the wipe
// must not run: "" where every library folder that the settings name lies apart
// from the settings folder, and only there (backlog B1948).
//
// Nothing stops an owner from keeping the music in the settings folder, and
// os.RemoveAll(cfgDir) takes it with the settings, with no trash behind it. The
// folders asked about are those in effect and those the file names itself
// (libraryLayoutIn): BRIDGE_LIBRARY_ROOTS replaces the file's list, so either
// list alone can hide the one that holds the music. They are compared as before
// the bridge's other deletions (integrity.LibraryLayout.Overlap), one at a time
// so that the reason can name the folder: Overlap's own words speak of the
// variants directory. It passes over a folder with no name, and the settings'
// decoder over an entry with no value (namelessRoot), so one of either counts
// as settings that cannot be read, and these keep everything, since they do not
// say where the music is. The reason given for them quotes neither the file nor
// the error of its read: both can hold a secret.
//
// A disk that is slow to answer can hold a comparison up while the console adds
// a folder, so the file is read once more behind them, and other settings than
// the ones compared are asked about anew.
func libraryKeepsSettings(s menuState) string {
	var roots []string
	raw, err := config.ReadConfigBytes(s.cfgPath)
	if err == nil {
		roots, err = config.LibraryRootsOf(s.cfgPath, raw)
	}
	layout, err := libraryLayoutIn(&config.Config{LibraryRoots: roots}, s.cfgPath, raw, err)
	dir, dirErr := filepath.Abs(filepath.Dir(s.cfgPath))
	if err != nil || dirErr != nil || slices.Contains(layout.Roots, "") || namelessRoot(raw) {
		return fmt.Sprintf(wipeKeptUnread, s.cfgPath)
	}
	for _, root := range layout.Roots {
		if libraryOverlaps(integrity.LibraryLayout{Roots: []string{root}}, dir) != "" {
			return fmt.Sprintf(wipeKeptLibrary, root, dir)
		}
	}
	if now, err := config.ReadConfigBytes(s.cfgPath); err != nil || !bytes.Equal(now, raw) {
		return libraryKeepsSettings(s)
	}
	return ""
}

// namelessRoot is whether raw, a settings file's text, lists a library folder
// with no value, as `- ` and `- null` do. yaml.v3 leaves such an entry out of a
// list of strings and says nothing of it, so the settings as decoded are those
// of a file that never had it; in a list of pointers it stays, as nil.
func namelessRoot(raw []byte) bool {
	var file struct {
		LibraryRoots []*string `yaml:"libraryRoots"`
	}
	return yaml.Unmarshal(raw, &file) != nil || slices.Contains(file.LibraryRoots, nil)
}

// withholdWipe says why the wipe is withheld, and answers the menu's exit
// code for it. Not merely skipping the prompt: an operator reads a missing
// step as the menu being done. Where the kind found last is the Windows
// service and this terminal is no administrator's, it adds what removing it
// takes.
func withholdWipe(stdout io.Writer, s menuState, reason string) int {
	fmt.Fprint(stdout, "\n", reason)
	if s.kind == packaging.KindWindowsSCM && !s.isAdmin {
		fmt.Fprintln(stdout, "  Removing the Windows service takes a terminal opened as administrator.")
	}
	return 1
}

// actUninstall removes the service-manager artifact AND offers to
// wipe the config dir. Two confirms: one for the service uninstall
// (no-op when no service installed), one for the destructive wipe.
//
// An uninstall that was declined or that failed withholds the wipe. So
// does a service that is there, or one that could not be checked, when
// serviceKeepsSettings asks: before the offer, whatever the menu saw as
// it was painted, and once more after WIPE was read, just before the
// deletion. "service uninstalled." is said only once the first of the two
// has found none. And so does a library folder that overlaps the settings
// folder, or can, when libraryKeepsSettings asks: just before the offer,
// and again after WIPE was read, ahead of that last look for a service.
//
// The wipe prompt requires the operator to type the literal string
// "WIPE" before any deletion happens — a plain `[y/N]` prefix-match
// on "y" was a fat-finger hazard (PR #N). Mirrors the
// `INSTALL-AS-ROOT` typed-phrase pattern from `actInstallService`.
//
// **Library files are never touched BY THIS COMMAND** — the wipe
// is `os.RemoveAll(cfgDir)` where `cfgDir` is the platform config
// dir (`~/Library/Application Support/1-bit-bridge` on macOS, etc.).
// The bridge keeps `bridge.yaml` and the `data/` subdirectory there,
// but the owner can keep the music there too, so the wipe is offered
// only once libraryKeepsSettings has found the library folders of the
// settings outside it. Of a link, in that folder or at it, RemoveAll
// takes the link and nothing it leads to. The reassurance is printed
// to the operator here because at least one user reached out asking
// exactly this, and it says what was checked and no more.
//
// The wording used to make the stronger claim: that the bridge itself
// could not delete library files at all, being read-only by design.
// That stopped being true when the web upload / delete-as-trash
// surface landed — `trash.Manager` unlinks inside a library root,
// gated live on `library.allowDelete`, and runServe calls it "the
// only thing in the bridge that removes library content". Scoping the
// promise to THIS COMMAND keeps the reassurance the operator actually
// asked for while leaving it true.
//
// TestUninstallPromptDoesNotClaimDeletionIsImpossible drives this
// function and reads what it prints, not this file, so the paragraph
// you are reading can describe the old claim without tripping its own
// guard.
func actUninstall(_ context.Context, in *bufio.Reader, stdout, stderr io.Writer, s menuState) int {
	fmt.Fprintln(stdout)
	uninstalled := false
	if s.kind != packaging.KindNone {
		line, _ := atPrompt(func() (string, error) {
			fmt.Fprintf(stdout, "  Uninstall the %s? [y/N] ", s.kind.Description())
			return in.ReadString('\n')
		})
		if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(line)), "y") {
			return withholdWipe(stdout, s, wipeKeptInstalled)
		}
		if _, err := uninstallService(); err != nil {
			fmt.Fprintf(stderr, "  service uninstall failed: %v\n", err)
			if errors.Is(err, packaging.ErrSystemInstallNeedsRoot) {
				fmt.Fprintln(stderr, "  the service is still registered and still running.")
				fmt.Fprintln(stderr, "  re-run this as root to remove it, or convert to a user-context install.")
			}
			return withholdWipe(stdout, s, wipeKeptUnfinished)
		}
		uninstalled = true
	}
	if reason := serviceKeepsSettings(&s); reason != "" {
		return withholdWipe(stdout, s, reason)
	}
	if uninstalled {
		fmt.Fprintln(stdout, "  service uninstalled.")
	}
	if s.cfgPath != "" {
		if reason := libraryKeepsSettings(s); reason != "" {
			return withholdWipe(stdout, s, reason)
		}
		// Derive the config dir from `s.cfgPath`'s parent rather
		// than `packaging.DefaultConfigDir()`. The two would diverge
		// when the bridge was initialized via a non-default
		// `--config` path (operator with `bridge serve --config
		// /custom/path/bridge.yaml`); `DefaultConfigDir()` would
		// then point at an unused platform default and the wipe
		// would either no-op or hit the wrong directory. gemini bot
		// review on PR #75 caught the inconsistency — `actSetup`
		// already uses `filepath.Dir(s.cfgPath)` for the data dir
		// (see line ~372).
		cfgDir := filepath.Dir(s.cfgPath)
		fmt.Fprintln(stdout)
		fmt.Fprintln(stdout, "  Wipe local config + data dirs?")
		fmt.Fprintln(stdout, "    Will delete:")
		fmt.Fprintf(stdout, "      • %s/ (config, data, certs, tokens)\n", cfgDir)
		fmt.Fprintln(stdout, "    Will NOT touch:")
		fmt.Fprintln(stdout, "      • your music library — this wipe removes only the settings folder")
		fmt.Fprintln(stdout, "        named above; the library folders in your settings lie outside it")
		fmt.Fprintln(stdout, "        and are not touched")
		line, _ := atPrompt(func() (string, error) {
			fmt.Fprint(stdout, "  Type WIPE to confirm: ")
			return in.ReadString('\n')
		})
		if strings.TrimSpace(line) == "WIPE" {
			if reason := libraryKeepsSettings(s); reason != "" {
				return withholdWipe(stdout, s, reason)
			}
			if reason := serviceKeepsSettings(&s); reason != "" {
				return withholdWipe(stdout, s, reason)
			}
			if err := os.RemoveAll(cfgDir); err != nil {
				fmt.Fprintf(stderr, "  wipe failed: %v\n", err)
			} else {
				fmt.Fprintln(stdout, "  config + data dirs removed.")
			}
		} else {
			fmt.Fprintln(stdout, "  cancelled (need exact typed phrase WIPE).")
		}
	}
	return -1
}

// actStart routes to packaging.Start and then confirms, rather than
// asserting, that the service came up.
//
// Mirrors actRestart's shape for the same reason it has one: on Windows
// Startup-folder installs the lifecycle call is "spawn detached", so the
// new process has not bound its admin socket by the time the call
// returns, and an unconditional "service started." is a claim the next
// screen immediately contradicts.
//
// packaging.Start is idempotent ("service should be up"), so picking this
// on an already-running bridge is harmless — which is what lets the menu
// offer it unconditionally instead of gating on the run-state probe.
func actStart(_ context.Context, _ *bufio.Reader, stdout, stderr io.Writer, s menuState) int {
	if err := packaging.Start(); err != nil {
		fmt.Fprintf(stderr, "  start failed: %v\n", err)
		return -1
	}
	// Non-empty by construction — adminAddrFromCfg falls back to
	// config.DefaultAdminAddress on every failure path.
	addr := adminAddrFromCfg(s.cfgPath)
	if waitForListen(addr, 5*time.Second) {
		fmt.Fprintln(stdout, "  service started.")
	} else {
		fmt.Fprintf(stdout, "  start issued, but admin port %s didn't respond within 5s — check the bridge log.\n", addr)
	}
	return -1
}

// actStop / actRestart route to packaging.Stop / Restart.
func actStop(_ context.Context, _ *bufio.Reader, stdout, stderr io.Writer, _ menuState) int {
	if err := packaging.Stop(); err != nil {
		fmt.Fprintf(stderr, "  stop failed: %v\n", err)
		return -1
	}
	fmt.Fprintln(stdout, "  service stopped.")
	return -1
}

func actRestart(_ context.Context, _ *bufio.Reader, stdout, stderr io.Writer, s menuState) int {
	if err := packaging.Restart(); err != nil {
		fmt.Fprintf(stderr, "  restart failed: %v\n", err)
		return -1
	}
	// Verify the restarted process actually came back up. The previous
	// shape printed "service restarted." unconditionally; on Windows
	// Startup-folder installs `Restart` is "kill + spawn detached", so
	// the new process hasn't bound its admin socket yet at this point —
	// users hit "127.0.0.1:7789 refused to connect" immediately after
	// the success message. Probe the admin port and surface the truth.
	addr := adminAddrFromCfg(s.cfgPath)
	if addr != "" && waitForListen(addr, 5*time.Second) {
		fmt.Fprintln(stdout, "  service restarted.")
	} else if addr != "" {
		fmt.Fprintf(stdout, "  service restart issued, but admin port %s didn't respond within 5s — check the bridge log.\n", addr)
	} else {
		// Couldn't resolve admin address (no config). Fall back to
		// the optimistic message since we have nothing to probe.
		fmt.Fprintln(stdout, "  service restarted.")
	}
	return -1
}

// adminAddrFromCfg returns the host:port the admin server listens on.
// Falls back to config.DefaultAdminAddress in two cases (CodeRabbit on
// PR #72): (a) cfgPath unset, (b) config.Load returns ANY error —
// because a typo in an unrelated YAML field (e.g. a missing
// libraryRoots dir) would otherwise silently disable the restart
// probe exactly when the restarted process is most likely to fail.
// The currently-running bridge already loaded the config successfully
// (otherwise we couldn't be here restarting it), so the default port
// is the safe fallback.
func adminAddrFromCfg(cfgPath string) string {
	if cfgPath == "" {
		return config.DefaultAdminAddress
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return config.DefaultAdminAddress
	}
	if cfg.AdminAddress != "" {
		return cfg.AdminAddress
	}
	return config.DefaultAdminAddress
}

// waitForListen polls a TCP address until it accepts a connection or
// the deadline expires. Used by actRestart to confirm the restarted
// bridge process bound its admin socket. 200ms per-attempt timeout
// keeps the user-visible delay tight when the service is healthy;
// 5s overall deadline covers the slow-cold-start case (Windows SCM
// service, bg-service restart).
//
// Uses Dialer.DialContext with a derived deadline so the dial honours
// cancellation cleanly (golangci-lint `noctx` compliant; CodeRabbit on
// PR #72).
func waitForListen(addr string, timeout time.Duration) bool {
	// Loopback-map so the restart health-check isn't fooled into "service
	// didn't respond" by a wildcard admin bind Windows can't dial.
	addr = probeLoopbackAddr(addr)
	overall, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	dialer := &net.Dialer{Timeout: 200 * time.Millisecond}
	for {
		conn, err := dialer.DialContext(overall, "tcp", addr)
		if err == nil {
			conn.Close()
			return true
		}
		if overall.Err() != nil {
			return false
		}
		// Sleep between attempts but bail out if the overall deadline
		// fires mid-sleep. Without this the function could overshoot
		// the deadline by up to a full poll interval.
		select {
		case <-overall.Done():
			return false
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// actOpenAdmin opens the local admin console URL in the user's
// browser. Loads cfg.AdminAddress from bridge.yaml so a customised
// admin port reaches the right URL — runServe binds and advertises
// from the same field, and a hardcoded :7789 would 404 whenever the
// operator changed it (PR #65 reviewer catch). Falls back to the
// default if cfg load fails. Best-effort — on a headless host the
// browser-open command fails silently and we just print the URL.
func actOpenAdmin(_ context.Context, _ *bufio.Reader, stdout, _ io.Writer, s menuState) int {
	// Route through operatorAdminURL (the single source of truth for
	// browser routing) so a public-posture bridge prints its real
	// https URL (autocert domain / reverse-proxy) instead of a plain
	// http://<bindAddr> that would break. "http" is the loopback
	// default; the helper forces https for public mode.
	url := operatorAdminURL(nil, "http")
	if s.cfgPath != "" {
		if cfg, err := config.Load(s.cfgPath); err == nil {
			url = operatorAdminURL(cfg, "http")
		} else {
			// Surface the load failure rather than silently opening the
			// default-address URL, which may not match the operator's
			// configured admin address (CodeRabbit on PR #478).
			fmt.Fprintf(stdout, "  (warning: could not load %s: %v; using default admin address)\n", s.cfgPath, err)
		}
	}
	fmt.Fprintf(stdout, "  Admin console: %s\n", url)
	// Don't open a tab that can only say "connection refused". The run
	// state comes from the same repaint that drew the status line, so the
	// message the operator sees here agrees with the badge above it.
	//
	// This prints the URL first and then declines, so an operator whose
	// bridge IS up on an address we couldn't dial still has the link.
	if !s.running {
		fmt.Fprintln(stdout, "  not opening a browser: nothing is answering there yet — pick \"Start service\" first.")
		return -1
	}
	// Delegate rather than re-implementing the per-OS switch. This copy had
	// drifted: it invoked `cmd /c start <url>` WITHOUT the empty
	// window-title argument, so on Windows `start` treated the quoted URL
	// as the title and opened nothing. openInBrowser has always passed it.
	// One implementation means the next platform quirk gets fixed once.
	openInBrowser(url)
	return -1
}
