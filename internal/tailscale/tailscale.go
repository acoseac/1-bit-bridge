// Package tailscale wraps the small surface area of the Tailscale CLI
// the bridge needs for HTTPS auto-pilot: detecting whether Tailscale is
// installed and what the local node's MagicDNS name is, and minting an
// HTTPS certificate via `tailscale cert`. Deliberately CLI-based (not
// LocalAPI) so the bridge keeps a small dependency footprint and runs
// fine on hosts without Tailscale installed at all.
//
// Test seam: `commandContext` defaults to `exec.CommandContext`. Tests
// inject a fake to drive specific stdout/stderr/exit-code shapes
// without spawning real processes. Production code MUST NOT mutate it.
package tailscale

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"
)

// commandContext is the test seam — production-default exec.CommandContext.
// Tests assign a fake that records args + returns canned output. Same
// convention as `renameFunc` in internal/manifest/extractors.go.
var commandContext = exec.CommandContext

// macAppStoreBinary is the canonical path for the Mac App Store install
// of Tailscale. The MAS sandbox doesn't put `tailscale` on $PATH, so a
// LookPath miss isn't the same as "not installed" on macOS.
const macAppStoreBinary = "/Applications/Tailscale.app/Contents/MacOS/Tailscale"

// windowsTailscaleEnvs are the env vars the Windows GUI installer
// drops `tailscale.exe` under. Like macOS the binary doesn't end up
// on $PATH for non-admin shells, so a LookPath miss isn't terminal
// (matches the pattern in [internal/advertise/tailscale.go]).
var windowsTailscaleEnvs = []string{"ProgramFiles", "ProgramFiles(x86)"}

// beCLI tells the program that the bridge wants its command line. On macOS
// that program may be the app itself (macAppStoreBinary, or a script that
// calls it), which decides from its surroundings whether to act as a command
// or to open as an app, and a bridge started as a LaunchAgent has neither
// TERM nor SHLVL. Both calls hand it over on every system: other builds don't
// read it.
const beCLI = "TAILSCALE_BE_CLI=1"

// maxCLIOutputBytes bounds how much stdout/stderr the bridge buffers from
// a `tailscale` subprocess before parsing. A well-behaved `status --json`
// payload (a few KB — we pass --peers=false) is orders of magnitude under
// this; the cap defends against a misbehaving / wedged / old CLI
// streaming an arbitrarily large blob into memory ahead of json.Unmarshal
// or the stderr inspection. 4 MiB is generous headroom over any real
// payload while still bounded.
const maxCLIOutputBytes = 4 << 20 // 4 MiB

// cappedBuffer is an io.Writer that accumulates up to cap bytes and
// silently discards the overflow, always reporting the full write length
// with no error so the subprocess's output pipe keeps draining (the
// process isn't blocked on a short write, nor killed with a broken pipe)
// — we simply stop growing our in-memory copy. Bounds the memory a
// runaway `tailscale` process can force the bridge to hold.
type cappedBuffer struct {
	buf bytes.Buffer
	cap int
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if room := c.cap - c.buf.Len(); room > 0 {
		if len(p) > room {
			c.buf.Write(p[:room])
		} else {
			c.buf.Write(p)
		}
	}
	return len(p), nil
}

func (c *cappedBuffer) String() string { return c.buf.String() }
func (c *cappedBuffer) Bytes() []byte  { return c.buf.Bytes() }

// NodeInfo describes the local Tailscale node, populated by Detect.
//
// The zero value (CLIAvailable=false) is the "Tailscale not installed"
// state — every getter / consumer treats that as a soft "skip" condition,
// not an error. Tailscale not being installed is a perfectly valid state
// for hosts that pair iOS clients only over LAN.
type NodeInfo struct {
	// CLIAvailable is true when a runnable `tailscale` binary was found.
	CLIAvailable bool

	// BinaryPath is the resolved absolute path to the tailscale binary.
	// Empty when CLIAvailable is false. Stored so subsequent calls
	// (MintCert, status refreshes) can use the exact same binary the
	// detection picked, avoiding a TOCTOU race against $PATH changes
	// or the App Store install moving.
	BinaryPath string

	// NodeName is the local node's short name (e.g. "home-pc").
	// Sourced from `tailscale status --json`'s `Self.HostName`.
	NodeName string

	// MagicDNSName is the fully-qualified MagicDNS hostname
	// (e.g. "home-pc.tailnet.ts.net"). Empty when MagicDNS is
	// disabled in the tailnet.
	MagicDNSName string

	// TailnetSuffix is the bare tailnet suffix (e.g. "tailnet.ts.net"),
	// used by the SNI cert switcher to decide which connections route
	// to the LE cert vs the self-signed cert.
	TailnetSuffix string

	// TailscaleIPs are the local node's tailnet-assigned addresses
	// (CGNAT 100.x IPv4 + ULA fd7a:115c:a1e0::/48 IPv6) parsed from
	// `tailscale status --json`'s `Self.TailscaleIPs` array. Surfaced
	// so the admin `TailscaleProvider` adapter can carry them into
	// `admin.TailscaleStatus.TailscaleIPs` for `/v1/health.endpoints`
	// advertising. Empty when MagicDNS is off OR the node isn't
	// joined to a tailnet.
	TailscaleIPs []string

	// LastError is the human-readable error message from the most-recent
	// failed CLI invocation, empty on success. Surfaced verbatim in the
	// admin tile.
	LastError string
}

// Detect runs `which tailscale` (with the macOS App Store fallback)
// followed by `tailscale status --json` and returns a populated NodeInfo.
//
// CLI-not-found is NOT an error — it returns NodeInfo{CLIAvailable: false}
// with nil err. A genuine error (CLI present but `status` fails, or the
// JSON can't be parsed) returns a non-nil err so the caller can log at
// .error level.
//
// An empty MagicDNS suffix is deliberately NOT an error: it's the normal
// "MagicDNS not enabled in tailnet" state. It returns (info, nil) with
// LastError set — the caller (detectAndMint) falls through to self-signed
// and logs nothing, as for !CLIAvailable, but asks again within minutes:
// Tailscale gives the same answer while it is still starting. Do NOT "fix"
// this into a non-nil err; that would spam .error for a routine off state.
func Detect(ctx context.Context) (NodeInfo, error) {
	binary, ok := resolveBinary()
	if !ok {
		return NodeInfo{}, nil
	}
	info := NodeInfo{CLIAvailable: true, BinaryPath: binary}

	// `--peers=false` is the existing CLAUDE.md invariant for every
	// `tailscale status --json` invocation in this repo (introduced
	// PR #95): we only need `Self` + `MagicDNSSuffix`, and on a
	// large tailnet the full peer set adds avoidable latency + JSON
	// volume to startup and every operator-triggered refresh.
	cmd := commandContext(ctx, binary, "status", "--json", "--peers=false")
	cmd.Env = append(cmd.Environ(), beCLI)
	stopTreeOnCancel(cmd)
	stdout := &cappedBuffer{cap: maxCLIOutputBytes}
	stderr := &cappedBuffer{cap: maxCLIOutputBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		info.LastError = trimErr(stderr.String(), err)
		return info, fmt.Errorf("tailscale status: %w", err)
	}

	var raw struct {
		Self struct {
			HostName     string   `json:"HostName"`
			DNSName      string   `json:"DNSName"`
			TailscaleIPs []string `json:"TailscaleIPs"`
		} `json:"Self"`
		MagicDNSSuffix string `json:"MagicDNSSuffix"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &raw); err != nil {
		info.LastError = "tailscale status returned malformed JSON"
		return info, fmt.Errorf("decode tailscale status JSON: %w", err)
	}

	// MagicDNSSuffix arrives without leading dot ("tailnet.ts.net").
	// DNSName arrives WITH trailing dot ("home-pc.tailnet.ts.net.").
	// Normalize both.
	info.NodeName = strings.TrimSpace(raw.Self.HostName)
	info.TailnetSuffix = strings.TrimSpace(raw.MagicDNSSuffix)
	info.MagicDNSName = strings.TrimSuffix(strings.TrimSpace(raw.Self.DNSName), ".")
	if len(raw.Self.TailscaleIPs) > 0 {
		info.TailscaleIPs = make([]string, 0, len(raw.Self.TailscaleIPs))
	}
	for _, ip := range raw.Self.TailscaleIPs {
		if ip = strings.TrimSpace(ip); ip != "" {
			info.TailscaleIPs = append(info.TailscaleIPs, ip)
		}
	}

	if info.TailnetSuffix == "" {
		info.LastError = "MagicDNS not enabled in tailnet"
		return info, nil
	}
	if info.MagicDNSName == "" {
		// Defensive — Self.DNSName should always be set when MagicDNS
		// is on, but if it's empty we can synthesise it from
		// HostName + suffix so the rest of the pipeline still works.
		if info.NodeName != "" {
			info.MagicDNSName = info.NodeName + "." + info.TailnetSuffix
		}
	}
	return info, nil
}

// resolveBinary locates the tailscale CLI binary, preferring $PATH
// but falling back to the OS-specific GUI-installer paths.
//
// **`exec.LookPath` results MUST be absolute** (existing CLAUDE.md
// invariant from PR #95, restated by CodeRabbit on PR #102). A
// relative PATH entry can resolve to a `./tailscale` that's
// cwd-dependent — caching that in `NodeInfo.BinaryPath` would let a
// process that later changes cwd execute the wrong binary, which
// undermines the TOCTOU protection of the cached path. Modern Go
// (1.19+) returns `errors.Is(err, exec.ErrDot)` in this case, but
// the explicit `filepath.IsAbs` guard is defence-in-depth in case
// the runtime ever relaxes that or the bridge runs under
// `GODEBUG=execerrdot=0`.
//
// macOS App Store + Windows GUI installers don't register the
// binary with $PATH, so a LookPath miss isn't terminal.
func resolveBinary() (string, bool) {
	if path, err := exec.LookPath("tailscale"); err == nil && filepath.IsAbs(path) {
		return path, true
	}
	switch runtime.GOOS {
	case "darwin":
		if _, err := os.Stat(macAppStoreBinary); err == nil {
			return macAppStoreBinary, true
		}
	case "windows":
		for _, env := range windowsTailscaleEnvs {
			if dir := os.Getenv(env); dir != "" {
				path := filepath.Join(dir, "Tailscale", "tailscale.exe")
				if _, err := os.Stat(path); err == nil {
					return path, true
				}
			}
		}
	}
	return "", false
}

// MintCert exec's `tailscale cert --cert-file=<certPath> --key-file=<keyPath> <magicDNS>`.
// Returns nil on success, a typed error on the well-known failure modes:
//
//   - ErrHTTPSCertsDisabled — the tailnet hasn't enabled the HTTPS
//     Certificates feature in the admin console. Operator must visit
//     login.tailscale.com/admin/dns and toggle it on.
//   - ErrPermission — the local tailscaled socket refuses connections
//     from the running user (Linux-specific; user needs to be in the
//     `tailscale` group or run with sudo).
//   - generic error — any other failure (network, rate-limit, etc.).
//     Log the message and surface in the admin tile.
//
// Idempotent: running it on a host that already has a fresh cert just
// re-mints (Tailscale serves a cached LE response if one is current).
// Caller is responsible for deciding whether to re-mint based on the
// existing cert's notAfter.
func MintCert(ctx context.Context, binary, magicDNS, certPath, keyPath string) error {
	if binary == "" {
		return ErrCLINotFound
	}
	if magicDNS == "" {
		return errors.New("tailscale: MintCert requires a MagicDNS name")
	}
	cmd := commandContext(ctx, binary,
		"cert",
		"--cert-file="+certPath,
		"--key-file="+keyPath,
		magicDNS,
	)
	cmd.Env = append(cmd.Environ(), beCLI)
	stopTreeOnCancel(cmd)
	stdout := &cappedBuffer{cap: maxCLIOutputBytes}
	stderr := &cappedBuffer{cap: maxCLIOutputBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		// Check ctx.Err() BEFORE classifyMintError. On graceful
		// shutdown the parent context cancels, cmd.Run() returns
		// with empty stderr, and classifyMintError falls through to
		// the `default:` "tailscale cert: <err>" branch — surfacing
		// a fake cert failure for what was a deliberate shutdown
		// signal. Returning ctx.Err() here lets callers
		// (errors.Is(err, context.Canceled)) distinguish the two
		// cases.
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		return classifyMintError(err, stderr.String())
	}
	return nil
}

// ErrCLINotFound surfaces "tailscale binary not on $PATH and not at the
// macOS App Store fallback path". Caller-distinguishable via errors.Is.
var ErrCLINotFound = errors.New("tailscale: CLI binary not found")

// ErrHTTPSCertsDisabled is the typed error returned when MintCert
// detects the tailnet hasn't enabled HTTPS Certificates. The admin
// console renders distinct guidance for this case.
var ErrHTTPSCertsDisabled = errors.New("tailscale: HTTPS Certificates not enabled in tailnet")

// ErrPermission is the typed error returned when the local tailscaled
// socket refuses connections from the running user (Linux gotcha).
var ErrPermission = errors.New("tailscale: permission denied talking to local daemon (Linux: add the running user to the tailscale group, or run `sudo tailscale cert <magicdns>` once manually)")

// classifyMintError pattern-matches stderr to surface known failure modes
// as typed errors. Strings come from observed `tailscale cert` output;
// any unmatched failure falls through to a wrapped generic error so the
// admin tile still surfaces the verbatim message.
//
// **Permission-denied detection MUST be daemon-socket-specific**
// (CodeRabbit on PR #102). A blanket "permission denied" match would
// also catch filesystem write failures from `--cert-file` /
// `--key-file` (e.g. dataDir is owned by a different user, or
// `<dataDir>/tls/` is missing -w bits), and the admin tile would tell
// the operator to join the `tailscale` group when the actual fix is
// to repair dataDir permissions. Narrow phrases match what the
// tailscaled daemon emits when the local socket refuses connections
// from the running user; everything else falls through to verbatim.
func classifyMintError(runErr error, stderr string) error {
	low := strings.ToLower(stderr)
	switch {
	case strings.Contains(low, "https is not enabled"),
		strings.Contains(low, "https certificates are not enabled"),
		strings.Contains(low, "enable https in the dns page"):
		return ErrHTTPSCertsDisabled
	case strings.Contains(low, "tailscaled.sock"),
		strings.Contains(low, "tailscaled: dial unix"),
		strings.Contains(low, "failed to connect to tailscaled"),
		strings.Contains(low, "tailscale daemon"):
		// Only treat the permission-denied-ish phrasing as the
		// typed group-membership error when stderr also names the
		// tailscaled daemon socket. Generic permission errors fall
		// through to the verbatim path so operators see the actual
		// stderr (which usually has the exact path that's broken).
		if strings.Contains(low, "permission denied") || strings.Contains(low, "operation not permitted") {
			return ErrPermission
		}
		return fmt.Errorf("tailscale cert: %w (%s)", runErr, trimErr(stderr, runErr))
	default:
		return fmt.Errorf("tailscale cert: %w (%s)", runErr, trimErr(stderr, runErr))
	}
}

// trimErr produces a short single-line message from stderr (or the run
// error) suitable for surfacing in the admin tile's LastError field.
// Bounded length so a runaway `tailscale` log doesn't explode the JSON
// body.
func trimErr(stderr string, runErr error) string {
	s := strings.TrimSpace(stderr)
	if s == "" {
		if runErr != nil {
			s = runErr.Error()
		}
	}
	// Single line — admin tile renders inline.
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	const maxLen = 240
	if len(s) > maxLen {
		// Trim at most a partial trailing rune after the cut — NOT
		// "until the whole string validates": localized CLI output can
		// carry interior invalid bytes, and a validate-the-world loop
		// would discard everything after the first bad byte (plus
		// rescan O(N²)). Gemini HIGH on PR #375; lockstep twin of
		// transcode's trimPartialTrailingRune.
		s = trimPartialTrailingRune(s[:maxLen])
		s += "…"
	}
	return s
}

// trimPartialTrailingRune removes at most utf8.UTFMax-1 trailing bytes
// when a byte-slice cut split a multi-byte rune, in O(1). A string
// that still ends with genuinely invalid bytes after that is returned
// as-is (same posture as interior garbage).
func trimPartialTrailingRune(s string) string {
	for i := 0; i < utf8.UTFMax-1 && len(s) > 0; i++ {
		r, size := utf8.DecodeLastRuneInString(s)
		if r != utf8.RuneError || size != 1 {
			return s
		}
		s = s[:len(s)-1]
	}
	return s
}

// LECertPaths returns the canonical on-disk paths for the LE cert + key.
// Fixed filenames (NOT magicDNS-keyed) so a tailnet/host rename or
// reinstallation doesn't leave orphan files in dataDir; matches the
// `server.crt` / `server.key` convention. The names therefore don't say
// whose pair the files hold: after a rename it is the old name's, until a
// mint overwrites it. Ask the certificate whether it is valid for the name
// Tailscale gives now before serving or reporting it (cmd/bridge's
// servesName). Lives under <dataDir>/tls/ (created 0o700 by the caller).
func LECertPaths(dataDir string) (certPath, keyPath string) {
	dir := filepath.Join(dataDir, "tls")
	return filepath.Join(dir, "tailscale.crt"), filepath.Join(dir, "tailscale.key")
}

// EnsureCertDir creates the <dataDir>/tls/ directory at 0o700.
// Idempotent. Caller invokes this once before MintCert so the
// cert/key write target directory exists. Mirrors the convention
// internal/backup uses for ensuring its <dataDir>/backups/ root.
//
// **Follow-up `os.Chmod` is load-bearing** (Qodo on PR #102):
// `MkdirAll` only sets the mode at directory-create time. If the
// directory was created earlier (manually, by a prior bridge build
// at a more permissive mode, or by a test fixture) `MkdirAll`
// returns nil without modifying the existing mode. The Chmod
// follow-up forces 0o700 regardless of pre-existing mode — these
// files include the Tailscale private key and must stay
// owner-only.
func EnsureCertDir(dataDir string) error {
	dir := filepath.Join(dataDir, "tls")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.Chmod(dir, 0o700)
}

// FreshnessThreshold is how long before notAfter the renewer treats the
// cert as "due for re-mint". Tailscale's LE certs are 90-day; 14 days
// of headroom matches Let's Encrypt's typical renewal window with safety
// margin so a single failed renew tick still leaves another 13 days to
// recover.
const FreshnessThreshold = 14 * 24 * time.Hour
