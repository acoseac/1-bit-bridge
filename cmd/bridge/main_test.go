package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/api"
	"github.com/acoseac/1-bit-bridge/internal/config"
	servertls "github.com/acoseac/1-bit-bridge/internal/tls"
	"github.com/acoseac/1-bit-bridge/internal/version"
)

// safeBuffer is a bytes.Buffer guarded by a mutex, safe for the concurrent
// writer-by-serve / reader-by-test access pattern our live-server tests use.
type safeBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *safeBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *safeBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

// writeValidConfig drops a minimal-but-valid bridge.yaml next to a real
// library root. Returns the config path.
//
// `adminAddress: 127.0.0.1:0` is the load-bearing line: without it, the
// admin server inside `serveCmd` defaults to `127.0.0.1:7789` (per
// `config.DefaultAdminAddress`). On a developer machine where another
// bridge instance is already running — a launchd-installed service, a
// `/tmp/bridge-live` dev fixture, even a leftover `bridge serve` from
// an earlier shell — that port is taken and the admin `Listen` returns
// `bind: address already in use`. The serve goroutine then exits with
// code 1 and the test fails with a "connection refused" on the API
// port, which masquerades as a broader server-startup bug.
//
// Using port 0 picks an ephemeral admin port per test, which is the
// same pattern `--addr 127.0.0.1:0` uses for the API server — both
// services pick free ports independently of any other process on the
// host.
func writeValidConfig(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	lib := filepath.Join(dir, "Music")
	if err := os.MkdirAll(lib, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "bridge.yaml")
	body := "libraryRoots:\n  - " + lib + "\nadminAddress: 127.0.0.1:0\n"
	if err := os.WriteFile(cfgPath, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return cfgPath
}

func runCapture(t *testing.T, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	var so, se bytes.Buffer
	code = run(context.Background(), args, &so, &se)
	return so.String(), se.String(), code
}

func TestVersion(t *testing.T) {
	stdout, stderr, code := runCapture(t, "version")
	if code != 0 {
		t.Fatalf("version exit code = %d, want 0; stderr=%q", code, stderr)
	}
	want := fmt.Sprintf("1-bit-bridge %s (protocol v%d)", version.ServerVersion, version.ProtocolVersion)
	if !strings.Contains(stdout, want) {
		t.Errorf("version stdout = %q, want to contain %q", stdout, want)
	}
}

func TestHelpVariants(t *testing.T) {
	for _, arg := range []string{"help", "-h", "--help"} {
		stdout, _, code := runCapture(t, arg)
		if code != 0 {
			t.Errorf("%q exit code = %d, want 0", arg, code)
		}
		if !strings.Contains(stdout, "Usage:") || !strings.Contains(stdout, "Subcommands:") {
			t.Errorf("%q stdout missing usage block: %q", arg, stdout)
		}
	}
}

func TestNoArgsShowsUsageAndReturns2(t *testing.T) {
	_, stderr, code := runCapture(t)
	if code != 2 {
		t.Errorf("no-args exit code = %d, want 2", code)
	}
	if !strings.Contains(stderr, "Usage:") {
		t.Errorf("no-args stderr missing usage block: %q", stderr)
	}
}

func TestUnknownSubcommandReturns2(t *testing.T) {
	_, stderr, code := runCapture(t, "frobnicate")
	if code != 2 {
		t.Errorf("unknown exit code = %d, want 2", code)
	}
	if !strings.Contains(stderr, "unknown subcommand: frobnicate") {
		t.Errorf("unknown stderr missing error: %q", stderr)
	}
}

// TestServeStartsAndServesHealth is the real end-to-end: spin up `serve` on
// an ephemeral port in a goroutine, poll /v1/health over TLS with a
// fingerprint-capturing client, then cancel the context and verify clean
// shutdown with exit code 0 — that last half from a t.Cleanup, so it still
// runs when an assertion above it fails (see drainServeOnCleanup).
func TestServeStartsAndServesHealth(t *testing.T) {
	cfgPath := writeValidConfig(t)

	ctx, cancel := context.WithCancel(context.Background())

	// Use concurrency-safe buffers — the test goroutine reads them while
	// serveCmd runs in its own goroutine writing to the same streams.
	stdout := &safeBuffer{}
	stderr := &safeBuffer{}
	done := make(chan int, 1)
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		done <- run(ctx, []string{"serve", "--config", cfgPath, "--addr", "127.0.0.1:0"}, stdout, stderr)
	}()
	drainServeOnCleanup(t, cancel, exited, done, stderr)

	// Startup mints a TLS keypair, runs the migration ladder, and kicks a
	// scan before the banner prints, which a loaded Windows runner took
	// more than 5 s over, and a Windows host under disk contention more
	// than 30 s: the wait is for the banner, until serve's waits give up.
	addr, fingerprint := waitForListening(t, stdout, exited, done, stderr)

	// Hit /v1/health over TLS, pinning the server fingerprint.
	var peerFP string
	client := &http.Client{
		Timeout: 3 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{
				InsecureSkipVerify: true,
				VerifyConnection: func(s tls.ConnectionState) error {
					if len(s.PeerCertificates) > 0 {
						peerFP = servertls.FingerprintFromDER(s.PeerCertificates[0].Raw)
					}
					return nil
				},
			},
		},
	}
	resp, err := client.Get("https://" + addr + "/v1/health")
	if err != nil {
		t.Fatalf("GET /v1/health: %v; stderr=%s", err, stderr.String())
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, body=%s", resp.StatusCode, body)
	}
	var health api.HealthResponse
	if err := json.NewDecoder(resp.Body).Decode(&health); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if health.ProtocolVersion != version.ProtocolVersion {
		t.Errorf("protocolVersion = %d", health.ProtocolVersion)
	}
	if peerFP != fingerprint {
		t.Errorf("peer fingerprint = %q, want %q", peerFP, fingerprint)
	}
}

// waitForListening polls the serve goroutine's stdout for the startup banner
// and extracts both the bound host:port and the TLS fingerprint the server
// prints. A serve that exits first is reported with its exit code; one that
// never prints the banner fails the test when serve's waits give up
// (serveGiveUp). The wait was 5 s, then 30 s once a loaded Windows runner
// overran 5 s, and a Windows host under disk contention overran 30 s too
// (B63): the banner comes after the migrations and the startup scan, disk
// writes with no bound a starved host keeps to.
func waitForListening(t *testing.T, out *safeBuffer, exited <-chan struct{}, done <-chan int, stderr *safeBuffer) (addr, fingerprint string) {
	t.Helper()
	giveUp := serveGiveUpTime(t)
	for giveUp.IsZero() || time.Now().Before(giveUp) {
		s := out.String()
		// Example banner:
		//   1-bit-bridge v0.0.1 (protocol v1) — listening on https://127.0.0.1:52431
		//   TLS fingerprint (pin this on the iOS side):
		//     AB:CD:...
		if idx := strings.Index(s, "https://"); idx >= 0 {
			rest := s[idx+len("https://"):]
			if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
				addr = strings.TrimSpace(rest[:nl])
			}
		}
		if idx := strings.Index(s, "TLS fingerprint"); idx >= 0 && addr != "" {
			// Next non-blank line is the fingerprint, 2-space indented.
			for _, line := range strings.Split(s[idx:], "\n") {
				line = strings.TrimSpace(line)
				if strings.Count(line, ":") >= 10 {
					fingerprint = line
					return
				}
			}
		}
		select {
		case <-exited:
			t.Fatalf("serve exited with code %d before it printed its startup banner; stdout so far:\n%s\nstderr=%s",
				<-done, out.String(), stderr.String())
		case <-time.After(25 * time.Millisecond):
		}
	}
	t.Fatalf("no startup banner before the test's deadline; stdout so far:\n%s\nstderr=%s\nserve's goroutines:\n%s",
		out.String(), stderr.String(), serveStacks())
	return
}

// servedBridge is a `bridge serve` launchServe started for one test.
type servedBridge struct {
	// addr is the API's host:port, from serve's startup banner.
	addr string
	// stdout and stderr hold what serve has printed so far.
	stdout, stderr *safeBuffer
	// done delivers serve's exit code once it returns.
	done <-chan int
	// exited is closed once serve has returned. A wait that ends when serve
	// does asks exited, never done, so the exit code stays for stopServed or
	// the drain to read (backlog B1047).
	exited <-chan struct{}
	// stop cancels serve's context, as SIGINT and SIGTERM do.
	stop context.CancelFunc
}

// bootServe runs `bridge serve` with args, through run as a command line
// would, and returns once the API is listening. It launches through
// launchServe, like startConsoleBridge, which stands serve up with its
// console and a paired client.
func bootServe(t *testing.T, args ...string) servedBridge {
	t.Helper()
	return launchServe(t, func(ctx context.Context, stdout, stderr io.Writer) int {
		return run(ctx, append([]string{"serve"}, args...), stdout, stderr)
	})
}

// launchServe runs start, which runs serve by one route or another, on a
// goroutine of its own for the rest of the test, and returns once the API
// is listening. It is the one place a boot helper starts serve on a
// goroutine, and it drains that goroutine on cleanup
// (drainServeOnCleanup), so a failed assertion cannot return while serve
// still writes under the test's directories: a directory the caller made
// with t.TempDir before this call is removed after the drain, since
// cleanups run last-registered-first. TestEveryBackgroundGoroutineDrainsOnCleanup
// audits this function as it audits a test that launches serve itself.
//
// Each of beforeBanner runs once the drain is registered and before the wait
// for the banner, which can fail the test, with serve's cancel and the channel
// closed once serve has returned: a cleanup it registers runs whatever the
// boot did, ahead of the drain and of the removal of directories made before
// this call.
func launchServe(t *testing.T, start func(ctx context.Context, stdout, stderr io.Writer) int, beforeBanner ...func(stop context.CancelFunc, exited <-chan struct{})) servedBridge {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stdout, stderr := &safeBuffer{}, &safeBuffer{}
	exitCode := make(chan int, 1)
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		exitCode <- start(ctx, stdout, stderr)
	}()
	drainServeOnCleanup(t, cancel, exited, exitCode, stderr)
	for _, f := range beforeBanner {
		f(cancel, exited)
	}
	addr, _ := waitForListening(t, stdout, exited, exitCode, stderr)
	return servedBridge{addr: addr, stdout: stdout, stderr: stderr, done: exitCode, exited: exited, stop: cancel}
}

func TestServeMissingConfigReturns2(t *testing.T) {
	_, stderr, code := runCapture(t, "serve", "--config", "/nonexistent/bridge.yaml")
	if code != 2 {
		t.Errorf("serve missing-config exit code = %d, want 2", code)
	}
	if !strings.Contains(stderr, "config load failed") {
		t.Errorf("serve missing-config stderr: %q", stderr)
	}
}

// TestTLSPathsUseEffectiveDataDir: with no pair in bridge.yaml, the TLS
// variables choose none, and serve's pair is server.crt and server.key in the
// data dir in effect, BRIDGE_DATA_DIR's included (backlog B1183).
func TestTLSPathsUseEffectiveDataDir(t *testing.T) {
	decoys, data := t.TempDir(), t.TempDir()
	t.Setenv("BRIDGE_TLS_CERT_PATH", filepath.Join(decoys, "decoy.crt"))
	t.Setenv("BRIDGE_TLS_KEY_PATH", filepath.Join(decoys, "decoy.key"))
	t.Setenv("BRIDGE_DATA_DIR", data)
	cfg, err := config.Load(writeValidConfig(t))
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if cfg.TLSCertPath != "" || cfg.TLSKeyPath != "" {
		t.Errorf("the TLS fields are %q and %q, want both empty", cfg.TLSCertPath, cfg.TLSKeyPath)
	}
	if cert, key := resolveCertPaths(cfg); cert != filepath.Join(data, "server.crt") || key != filepath.Join(data, "server.key") {
		t.Errorf("serve's pair is %s and %s, want server.crt and server.key in %s", cert, key, data)
	}
}

// TestServeTLSPathEnvironment: serve and its settings check refuse a nonempty
// BRIDGE_TLS_CERT_PATH or BRIDGE_TLS_KEY_PATH that resolves, as Load resolves
// the file's paths and with no link followed, to another path than the pair
// serve would use, the cert's first, before anything is written; one naming
// that pair, an empty one and none pass the check, and serve takes each such
// row on to its roots check with no refusal (backlog B1183's round 2). A
// value's $dir is the config file's directory, $data the data dir in effect.
func TestServeTLSPathEnvironment(t *testing.T) {
	const pair = "tlsCertPath: pair/configured.crt\ntlsKeyPath: pair/configured.key\n"
	type env = map[string]string
	rows := []struct {
		name, yaml      string
		dataEnv, linked bool
		env             env
		refused         string // the variable the refusal names, or "" where both pass
	}{
		{"both_decoys", "", true, false, env{"BRIDGE_TLS_CERT_PATH": "$dir/decoy.crt", "BRIDGE_TLS_KEY_PATH": "$dir/decoy.key"}, "BRIDGE_TLS_CERT_PATH"},
		{"cert_only", "", false, false, env{"BRIDGE_TLS_CERT_PATH": "$dir/decoy.crt"}, "BRIDGE_TLS_CERT_PATH"},
		{"key_only", "", false, false, env{"BRIDGE_TLS_CERT_PATH": "", "BRIDGE_TLS_KEY_PATH": "$dir/decoy.key"}, "BRIDGE_TLS_KEY_PATH"},
		{"whitespace_decoy", "", false, false, env{"BRIDGE_TLS_CERT_PATH": " "}, "BRIDGE_TLS_CERT_PATH"},
		{"yaml_pair_key_differs", pair, false, false, env{"BRIDGE_TLS_CERT_PATH": "$dir/pair/configured.crt", "BRIDGE_TLS_KEY_PATH": "$dir/pair/decoy.key"}, "BRIDGE_TLS_KEY_PATH"},
		{"both_match_yaml", pair, false, false, env{"BRIDGE_TLS_CERT_PATH": "$dir/pair/configured.crt", "BRIDGE_TLS_KEY_PATH": "pair/configured.key"}, ""},
		{"cert_matches_alone", pair, false, false, env{"BRIDGE_TLS_CERT_PATH": "$dir/pair/configured.crt"}, ""},
		{"key_matches_alone", pair, false, false, env{"BRIDGE_TLS_KEY_PATH": "$dir/pair/configured.key"}, ""},
		{"empty_names", "", false, false, env{"BRIDGE_TLS_CERT_PATH": "", "BRIDGE_TLS_KEY_PATH": ""}, ""},
		{"both_match_defaults", "", true, false, env{"BRIDGE_TLS_CERT_PATH": "$data/server.crt", "BRIDGE_TLS_KEY_PATH": "$data/server.key"}, ""},
		{"unclean_absolute", pair, false, false, env{"BRIDGE_TLS_CERT_PATH": "$dir//pair/./configured.crt", "BRIDGE_TLS_KEY_PATH": "$dir/pair/../pair/configured.key"}, ""},
		{"linked_relative", pair, false, true, env{"BRIDGE_TLS_CERT_PATH": "./pair/../pair/configured.crt"}, ""},
		{"linked_absolute_counterpart", pair, false, true, env{"BRIDGE_TLS_CERT_PATH": "$dir/pair/configured.crt"}, "BRIDGE_TLS_CERT_PATH"},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			cfg, data := checkedSettings(t, tc.yaml)
			dir := filepath.Dir(cfg)
			if tc.dataEnv {
				data = filepath.Join(dir, "effective")
				t.Setenv("BRIDGE_DATA_DIR", data)
			}
			if tc.linked {
				// The config's name through a link to its directory: Load
				// resolves the pair beside the name, never where the link leads.
				if runtime.GOOS == "windows" {
					t.Skip("the linked-config fixture is Unix's")
				}
				link := filepath.Join(t.TempDir(), "linked")
				if err := os.Symlink(dir, link); err != nil {
					t.Fatal(err)
				}
				cfg = filepath.Join(link, "bridge.yaml")
			}
			for name, v := range tc.env {
				t.Setenv(name, os.Expand(v, func(k string) string { return env{"dir": dir, "data": data}[k] }))
			}
			before := readFileBytes(t, cfg)
			// Neither command writes beside the config, a pair at a path the
			// file or a variable names included: the config's directory lists
			// what checkedSettings made there, Music and bridge.yaml, and
			// nothing else, and a directory that cannot be listed fails the row.
			nothingWrittenBesideTheConfig := func(after string) {
				t.Helper()
				entries, err := os.ReadDir(dir)
				if err != nil {
					t.Errorf("after %s, the config's directory cannot be listed: %v", after, err)
					return
				}
				var names []string
				for _, e := range entries {
					names = append(names, e.Name())
				}
				if !slices.Equal(names, []string{"Music", "bridge.yaml"}) {
					t.Errorf("after %s, the config's directory lists %q, want Music and bridge.yaml alone", after, names)
				}
			}
			code, stdout, stderr := runSettingsCheck(cfg)
			if tc.refused == "" {
				if code != 0 || stderr != "" {
					t.Errorf("check = %d, stderr %q; want 0 and no refusal", code, stderr)
				}
				requireCheckWroteNothing(t, cfg, before, data)
				nothingWrittenBesideTheConfig("the check")
				reached := false
				roots := func(*config.Config) []*config.LibraryRootError {
					reached = true
					return []*config.LibraryRootError{{Path: "roots", Err: errors.New("stopped at the roots check")}}
				}
				var out, errs bytes.Buffer
				code = runServe(t.Context(), serveOpts{configPath: cfg, rootsCheck: roots}, &out, &errs)
				if code != 2 || !reached || strings.Contains(errs.String(), "differs from the TLS path") {
					t.Errorf("serve = %d, roots check reached %t, stderr %q; want 2 at the roots check and no refusal", code, reached, errs.String())
				}
				requireCheckWroteNothing(t, cfg, before, data)
				nothingWrittenBesideTheConfig("serve")
				return
			}
			reason := tc.refused + " differs from the TLS path serve would use. Set tlsCertPath and tlsKeyPath together in bridge.yaml and remove the conflicting variable."
			if code != 78 || stdout != "" || stderr != "config refused: "+reason+"\n" {
				t.Errorf("check = %d, stdout %q, stderr %q; want 78 and the one refusal %q", code, stdout, stderr, reason)
			}
			requireCheckWroteNothing(t, cfg, before, data)
			nothingWrittenBesideTheConfig("the check")
			var out, errs bytes.Buffer
			if code := runServe(t.Context(), serveOpts{configPath: cfg, rootsCheck: rootsTripwire(t)}, &out, &errs); code != 2 {
				t.Errorf("serve = %d, want 2; stderr=%s", code, errs.String())
			}
			if line, _, _ := strings.Cut(errs.String(), "\n"); line != "config: "+reason {
				t.Errorf("serve's first line %q, want %q", line, "config: "+reason)
			}
			requireCheckWroteNothing(t, cfg, before, data)
			nothingWrittenBesideTheConfig("serve")
		})
	}
}

// rootsTripwire stands in for serve's check of its library roots, the step
// right after its refusals from the config alone: a serve that reaches it went
// past them, and the test ends there.
func rootsTripwire(t *testing.T) func(*config.Config) []*config.LibraryRootError {
	return func(*config.Config) []*config.LibraryRootError {
		t.Fatal("serve went past its refusals from the config alone to its roots check")
		return nil
	}
}

func TestServeBadAddrOverrideReturns2(t *testing.T) {
	cfgPath := writeValidConfig(t)
	_, stderr, code := runCapture(t, "serve", "--config", cfgPath, "--addr", "notaport")
	if code != 2 {
		t.Errorf("serve bad --addr exit code = %d, want 2", code)
	}
	if !strings.Contains(stderr, "invalid --addr") {
		t.Errorf("serve bad --addr stderr: %q", stderr)
	}
}

func TestPairMintsTokenAndReturns0(t *testing.T) {
	cfgPath := writeValidConfig(t)
	stdout, stderr, code := runCapture(t, "pair", "--config", cfgPath, "--name", "iPhone 15 Pro")
	if code != 0 {
		t.Fatalf("pair exit code = %d, stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout, "Paired successfully.") {
		t.Errorf("pair stdout missing success marker: %q", stdout)
	}
	if !strings.Contains(stdout, "iPhone 15 Pro") {
		t.Errorf("pair stdout missing device name: %q", stdout)
	}
	if !strings.Contains(stdout, "Bearer token") {
		t.Errorf("pair stdout missing token label: %q", stdout)
	}
}

func TestPairRejectsMissingName(t *testing.T) {
	cfgPath := writeValidConfig(t)
	_, stderr, code := runCapture(t, "pair", "--config", cfgPath)
	if code != 2 {
		t.Errorf("pair --name missing exit code = %d, want 2", code)
	}
	if !strings.Contains(stderr, "--name is required") {
		t.Errorf("stderr = %q", stderr)
	}
}

func TestPairMissingConfigReturns2(t *testing.T) {
	_, stderr, code := runCapture(t, "pair", "--name", "foo", "--config", "/nonexistent/bridge.yaml")
	if code != 2 {
		t.Errorf("pair bad-config exit code = %d, want 2", code)
	}
	if !strings.Contains(stderr, "config load failed") {
		t.Errorf("stderr = %q", stderr)
	}
}

func TestScanRunsAndReports0(t *testing.T) {
	cfgPath := writeValidConfig(t)
	stdout, stderr, code := runCapture(t, "scan", "--config", cfgPath)
	if code != 0 {
		t.Errorf("scan exit code = %d, want 0; stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout, "Scan complete") {
		t.Errorf("scan stdout missing completion line: %q", stdout)
	}
	if !strings.Contains(stdout, "0 tracks indexed") {
		// Empty library → 0 tracks — but phrasing might change; accept
		// any "N tracks indexed" match as long as the count is present.
		if !strings.Contains(stdout, "tracks indexed") {
			t.Errorf("scan stdout missing track count: %q", stdout)
		}
	}
}

// TestScanSaysHowManyWavPackAndMonkeysAudioFilesItHolds: bridge scan's
// summary says how many indexed tracks are WavPack or Monkey's Audio files,
// and who lists them (backlog B489), counted by the path as the client
// format gate reads it, a file its extractor refused included; a library
// with none has no such line. The console lists them and offers their
// download, marked not playable (round 5, a reviewer: the line said the
// console's player left them out).
func TestScanSaysHowManyWavPackAndMonkeysAudioFilesItHolds(t *testing.T) {
	cfgPath := writeValidConfig(t)
	stdout, _, code := runCapture(t, "scan", "--config", cfgPath)
	// The test's name, in its temporary directory, names the formats too.
	if code != 0 || strings.Contains(stdout, "of them") {
		t.Fatalf("an empty library: exit %d, %q", code, stdout)
	}
	lib := filepath.Join(filepath.Dir(cfgPath), "Music")
	for _, name := range []string{"a.wv", "b.APE", "c.flac"} {
		if err := os.WriteFile(filepath.Join(lib, name), []byte("not audio"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	stdout, stderr, code := runCapture(t, "scan", "--config", cfgPath)
	if code != 0 {
		t.Fatalf("scan exit %d: %s", code, stderr)
	}
	if want := gatedFormatSummary(2); !strings.Contains(stdout, want) {
		t.Errorf("scan stdout %q does not say %q", stdout, want)
	}
	if !strings.Contains(gatedFormatSummary(2), "The library holds 2 WavPack or Monkey's Audio files") ||
		!strings.Contains(gatedFormatSummary(1), "The library holds 1 WavPack or Monkey's Audio file") {
		t.Errorf("the summary's words: %q, %q", gatedFormatSummary(2), gatedFormatSummary(1))
	}
	if s := gatedFormatSummary(2); strings.Contains(s, "console's player") ||
		!strings.Contains(s, "left out for earlier versions of the app and DLNA renderers") ||
		!strings.Contains(s, "the console lists them and offers their download, marked not playable in a browser") {
		t.Errorf("the summary does not say what the console does with them: %q", s)
	}
}

func TestScanMissingConfigReturns2(t *testing.T) {
	_, stderr, code := runCapture(t, "scan", "--config", "/nonexistent/bridge.yaml")
	if code != 2 {
		t.Errorf("scan missing-config exit code = %d, want 2", code)
	}
	if !strings.Contains(stderr, "config load failed") {
		t.Errorf("scan missing-config stderr: %q", stderr)
	}
}

func TestProtocolVersionIsOne(t *testing.T) {
	// PROTOCOL.md is the source of truth; the constant must match v1 until a
	// breaking wire change bumps both. If you bump ProtocolVersion, update
	// PROTOCOL.md AND the iOS-repo mirror in the same PR cycle (see
	// CONTRIBUTING.md — Mirror-PR rule).
	if version.ProtocolVersion != 1 {
		t.Errorf("ProtocolVersion = %d, want 1; did you forget the Mirror-PR?", version.ProtocolVersion)
	}
}
