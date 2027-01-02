package doctor

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/acoustid"
)

// TestPlatformCheck — we only ship darwin/linux/windows × amd64/arm64.
// The host we run on should always match.
func TestPlatformCheck(t *testing.T) {
	c := checkPlatform(t.Context(), Deps{})
	if c.Status != OK {
		t.Errorf("platform %s/%s should be ok, got %v: %s",
			runtime.GOOS, runtime.GOARCH, c.Status, c.Summary)
	}
}

func TestConfigDirCheck_Writable(t *testing.T) {
	dir := t.TempDir()
	c := checkConfigDir(t.Context(), Deps{ConfigDir: dir})
	if c.Status != OK {
		t.Errorf("writable temp dir: %v %s", c.Status, c.Hint)
	}
}

func TestConfigDirCheck_ReadOnlyFails(t *testing.T) {
	// Create a dir, then chmod it so the write probe fails. Skip on
	// Windows since chmod 0o500 doesn't block writes there (ACLs, not
	// mode bits).
	if runtime.GOOS == "windows" {
		t.Skip("mode bits don't gate writes on Windows")
	}
	// Root writes into a mode-0500 directory, so the probe passes. The
	// write's FAIL is pinned without a permission bit, as root too, by
	// TestConfigDirStillProbesForAUserWhoCanReadTheConfigOrIsAboutToWriteIt.
	if os.Geteuid() == 0 {
		t.Skip("root writes into a mode-0500 directory, so config-dir's write probe passes; " +
			"this test needs a user the mode bits deny")
	}
	dir := t.TempDir()
	ro := filepath.Join(dir, "readonly")
	if err := os.MkdirAll(ro, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(ro, 0o700) })
	c := checkConfigDir(t.Context(), Deps{ConfigDir: ro})
	if want := "not writable: " + syscall.EACCES.Error(); c.Status != Fail || c.Hint != want {
		t.Errorf("read-only dir: got %v (hint %q), want fail (hint %q)", c.Status, c.Hint, want)
	}
}

func TestTLSCertCheck_Absent(t *testing.T) {
	// Fresh DataDir — no cert exists yet. That's ok (init mints).
	c := checkTLSCert(t.Context(), Deps{DataDir: t.TempDir()})
	if c.Status != OK {
		t.Errorf("absent cert should be ok (init mints), got %v %s", c.Status, c.Summary)
	}
}

func TestTLSCertCheck_PartialStateFails(t *testing.T) {
	// A cert without its key is a load-bearing error state — init
	// can't regenerate safely because doing so would rotate the cert
	// and break every pinned client.
	//
	// servertls.DefaultPaths() returns (<dataDir>/server.crt,
	// <dataDir>/server.key), so we write only the .crt and expect
	// fail.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "server.crt"), []byte("stub"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := checkTLSCert(t.Context(), Deps{DataDir: dir})
	if c.Status != Fail {
		t.Errorf("partial cert state should fail, got %v %s", c.Status, c.Summary)
	}
}

func TestPortCheck_FreePasses(t *testing.T) {
	// Find a free port, tell doctor about it, expect ok.
	port := mustFreePort(t)
	c := checkPort(t.Context(), "port-test", port, "", "")
	if c.Status != OK {
		t.Errorf("free port %d: %v %s", port, c.Status, c.Summary)
	}
}

func TestPortCheck_BusyFailsWithoutOwnPID(t *testing.T) {
	// Bind the port from the test, then ask doctor about it. With no
	// OwnPIDFile the binder is "someone else" and doctor fails, on every
	// host: nothing is forced here, so this runs with whatever owner probe
	// the host has, and nolsof_notwindows_test.go runs the same facts on a
	// unix host without one.
	//
	// It used to force a portProbeAvailable seam to true "so the verdict
	// doesn't depend on whether lsof happens to be installed", beside a
	// sibling forcing it false and pinning a Warn. Together the two pinned
	// that dependence as intended behaviour: one set of facts, two
	// verdicts, chosen by a tool this branch never runs.
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer lis.Close()
	addr := lis.Addr().(*net.TCPAddr)
	c := checkPort(t.Context(), "port-test", addr.Port, "", "")
	if c.Status != Fail {
		t.Errorf("bound port %d without own-pidfile: got %v (%s / %s), want fail",
			addr.Port, c.Status, c.Summary, c.Hint)
	}
}

// TestPortCheck_NonAddrInUseErrorWarns pins B51: a bind failure that is NOT
// EADDRINUSE — EACCES (a port <1024 without elevation), EADDRNOTAVAIL, a
// transient network error — must degrade to Warn, not the hard "another
// process owns this port" Fail that would wrongly block `bridge init`. The
// listenFunc seam injects the error deterministically (a real EACCES would
// need a privileged port, and root-vs-non-root would flip the outcome).
func TestPortCheck_NonAddrInUseErrorWarns(t *testing.T) {
	orig := listenFunc
	t.Cleanup(func() { listenFunc = orig })
	listenFunc = func(network, address string) (net.Listener, error) {
		return nil, &net.OpError{Op: "listen", Net: network, Err: os.NewSyscallError("bind", syscall.EACCES)}
	}
	c := checkPort(t.Context(), "port-test", 443, "", "")
	if c.Status != Warn {
		t.Errorf("non-EADDRINUSE bind error: got %q (%s / %s), want warn", c.Status, c.Summary, c.Hint)
	}
}

// TestPortCheck_AddrInUseStillReachesOwnerProbe pins the other side of the
// TestIsAddrInUseMatchesRealBindConflict is the platform-anchored regression
// test for the dead-gate bug: it derives the error from the OS by actually
// double-binding a port, instead of asserting against a constant.
//
// That distinction is the whole point. The sibling test below injects
// `syscall.EADDRINUSE`, which on Windows is an INVENTED value
// (APPLICATION_ERROR + iota) that a real bind conflict never carries — so it
// passes there whether or not the classifier is correct. This one cannot:
// pre-fix, `errors.Is(err, syscall.EADDRINUSE)` was always false on Windows,
// so a genuine conflict fell through to the not-bindable Warn and the native
// owner-attribution probe became unreachable. Runs on every platform with no
// skip, so CI covers unix and `GOOS=windows go test` covers the rest.
func TestIsAddrInUseMatchesRealBindConflict(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer lis.Close()

	conflict, err := net.Listen("tcp", lis.Addr().String())
	if err == nil {
		conflict.Close()
		t.Fatal("second bind on an occupied port unexpectedly succeeded")
	}
	if !IsAddrInUse(err) {
		t.Fatalf("IsAddrInUse(%#v) = false for a REAL bind conflict on %s; "+
			"a genuine port conflict must classify as in-use", err, runtime.GOOS)
	}
	// And it must not over-match: an unrelated error is not a port conflict,
	// or every EACCES on a privileged port would become a hard Fail.
	if IsAddrInUse(errors.New("some unrelated failure")) {
		t.Error("IsAddrInUse matched an unrelated error")
	}
	// Nor is a port conflict a permission (backlog B660: serve takes back a
	// start's count for either, and says which).
	if IsBindPermission(err) {
		t.Errorf("IsBindPermission(%#v) = true for a bind conflict", err)
	}
}

// TestIsBindPermissionMatchesWhatTheHostAnswersARefusedBind: a bind the host
// refuses for a permission reads as one (backlog B660): the host's own
// answer, a bind of port 1 below its unprivileged floor, where it refuses one
// (B660's second round: until then the test made the errno up), and the
// errno this platform spells it with, wrapped as net.Listen wraps it,
// everywhere; a port conflict and an unrelated error do not. Windows' arm,
// WSAEACCES, is pinned by its source on every other host
// (TestTheWindowsBindChecksNameTheWinsockErrnos) and runs here on Windows' CI
// leg.
func TestIsBindPermissionMatchesWhatTheHostAnswersARefusedBind(t *testing.T) {
	refused := &net.OpError{Op: "listen", Net: "tcp", Err: os.NewSyscallError("bind", bindPermissionErrno)}
	if !IsBindPermission(refused) {
		t.Errorf("IsBindPermission(%#v) = false for a bind the host refused", refused)
	}
	if IsAddrInUse(refused) {
		t.Errorf("IsAddrInUse(%#v) = true for a bind the host refused", refused)
	}
	if IsBindPermission(errors.New("some unrelated failure")) {
		t.Error("IsBindPermission matched an unrelated error")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:1")
	if err == nil {
		_ = ln.Close()
		t.Skip("this host lets this process bind port 1, so it refuses no bind for a permission here")
	}
	if !IsBindPermission(err) || IsAddrInUse(err) {
		t.Errorf("the host's refusal of a bind of port 1, %#v: IsBindPermission = %v, IsAddrInUse = %v; want a permission alone",
			err, IsBindPermission(err), IsAddrInUse(err))
	}
}

// TestIsAddrNotAvailMatchesWhatTheHostAnswersAnAbsentAddress: a bind of an
// address the host does not have reads as one (backlog B660's second round):
// the errno this platform spells it with, wrapped as net.Listen wraps it,
// everywhere, and the host's own answer to a bind of a TEST-NET-1 address
// (RFC 5737), which no host holds, where it refuses one; a permission and an
// unrelated error do not.
func TestIsAddrNotAvailMatchesWhatTheHostAnswersAnAbsentAddress(t *testing.T) {
	absent := &net.OpError{Op: "listen", Net: "tcp", Err: os.NewSyscallError("bind", addrNotAvailErrno)}
	if !IsAddrNotAvail(absent) || IsAddrInUse(absent) || IsBindPermission(absent) {
		t.Errorf("%#v: IsAddrNotAvail = %v, IsAddrInUse = %v, IsBindPermission = %v; want an absent address alone",
			absent, IsAddrNotAvail(absent), IsAddrInUse(absent), IsBindPermission(absent))
	}
	for _, other := range []error{
		&net.OpError{Op: "listen", Net: "tcp", Err: os.NewSyscallError("bind", bindPermissionErrno)},
		errors.New("some unrelated failure"),
	} {
		if IsAddrNotAvail(other) {
			t.Errorf("IsAddrNotAvail(%#v) = true", other)
		}
	}
	ln, err := net.Listen("tcp", "192.0.2.1:0")
	if err == nil {
		_ = ln.Close()
		t.Skip("this host binds 192.0.2.1, an address it does not hold, so it refuses no such bind here")
	}
	if !IsAddrNotAvail(err) {
		t.Errorf("the host's refusal of a bind of 192.0.2.1, %#v: IsAddrNotAvail = false", err)
	}
}

// B51 branch: an EADDRINUSE bind error is still classified as "port in use"
// and routed through the owner-probe path — with no OwnPIDFile, that stays
// the pre-existing Fail (not the new not-bindable Warn).
func TestPortCheck_AddrInUseStillReachesOwnerProbe(t *testing.T) {
	orig := listenFunc
	t.Cleanup(func() { listenFunc = orig })
	listenFunc = func(network, address string) (net.Listener, error) {
		return nil, &net.OpError{Op: "listen", Net: network, Err: os.NewSyscallError("bind", syscall.EADDRINUSE)}
	}
	c := checkPort(t.Context(), "port-test", 7788, "", "")
	if c.Status != Fail {
		t.Errorf("EADDRINUSE (no ownPID): got %q (%s), want fail", c.Status, c.Summary)
	}
}

func TestPortCheck_OwnPIDMatches(t *testing.T) {
	// Bind from this process, write our own pid to a pidfile, and
	// assert doctor treats the bind as "us" → ok. lsof needs to see
	// our PID as the listener, which works on darwin/linux.
	if runtime.GOOS == "windows" {
		t.Skip("isPIDListeningOnPort uses lsof here — Windows has its own native probe + doctor_windows_test.go")
	}
	// isPIDListeningOnPort shells out to lsof, and the pid match is the
	// subject. Without lsof, Linux reads the same tables from /proc
	// (pidListensOnPort), and anywhere else the predicate returns (false,
	// nil) and the ok comes, if at all, from the liveness arm, so the test
	// would pass without exercising the match.
	if _, err := exec.LookPath("lsof"); err != nil && runtime.GOOS != "linux" {
		t.Skip("the pid match needs lsof off Linux, and it isn't on PATH here")
	}
	realProbeUsesTheTestDeadline(t)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer lis.Close()
	addr := lis.Addr().(*net.TCPAddr)

	pidFile := filepath.Join(t.TempDir(), "server.pid")
	if err := os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		t.Fatal(err)
	}
	c := checkPort(t.Context(), "port-test", addr.Port, "", pidFile)
	// The summary, not only the status: on Linux the liveness arm also
	// answers ok for this listener (its uid is ours), so an ok alone would
	// pass with the match broken.
	if c.Status != OK || !strings.Contains(c.Summary, "bound by our own bridge") {
		t.Errorf("own-pid bind should be ok \"bound by our own bridge\", got %v %s (hint: %s)", c.Status, c.Summary, c.Hint)
	}
}

func TestLibraryRootsCheck_MissingFails(t *testing.T) {
	c := checkLibraryRoots(t.Context(), Deps{LibraryRoots: []string{"/does/not/exist"}})
	if c.Status != Fail {
		t.Errorf("missing root should fail, got %v", c.Status)
	}
}

func TestLibraryRootsCheck_EmptyWarns(t *testing.T) {
	dir := t.TempDir() // freshly-empty
	c := checkLibraryRoots(t.Context(), Deps{LibraryRoots: []string{dir}})
	if c.Status != Warn {
		t.Errorf("empty root should warn, got %v", c.Status)
	}
	if !strings.Contains(c.Hint, dir) {
		t.Errorf("hint should name the empty dir, got %q", c.Hint)
	}
}

func TestLibraryRootsCheck_PopulatedOK(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "track.flac"), []byte{0}, 0o644); err != nil {
		t.Fatal(err)
	}
	c := checkLibraryRoots(t.Context(), Deps{LibraryRoots: []string{dir}})
	if c.Status != OK {
		t.Errorf("populated root should be ok, got %v: %s", c.Status, c.Hint)
	}
}

func TestLibraryRootsCheck_SkipsWhenEmpty(t *testing.T) {
	// No roots configured → ok (init will prompt). This matters for
	// first-run: `bridge doctor` is useful even before init.
	c := checkLibraryRoots(t.Context(), Deps{})
	if c.Status != OK {
		t.Errorf("no roots should be ok, got %v", c.Status)
	}
}

// TestCheckAudioToolchain_NotEnabled pins the no-nag contract: with neither
// upscale nor analysis enabled (the default + every `bridge init` preflight),
// the check is a quiet OK and never probes for sox. This is the load-bearing
// guarantee that a minimal install isn't told to install an optional dep.
func TestCheckAudioToolchain_NotEnabled(t *testing.T) {
	c := checkAudioToolchain(t.Context(), Deps{})
	if c.Status != OK {
		t.Errorf("disabled features should be ok, got %v: %s", c.Status, c.Summary)
	}
	if c.Name != checkNameAudioToolchain {
		t.Errorf("name = %q, want %q", c.Name, checkNameAudioToolchain)
	}
	if !strings.Contains(c.Summary, "not enabled") {
		t.Errorf("summary should say not enabled, got %q", c.Summary)
	}
}

// TestCheckAudioToolchain_EnabledReflectsHostSox is tolerant of the host: it
// only asserts that enabling a feature flips the check away from the
// "not enabled" no-op into a real verdict against the host's sox. The
// parse/probe logic itself is pinned deterministically in
// internal/transcode (probe_sox_test.go).
func TestCheckAudioToolchain_EnabledReflectsHostSox(t *testing.T) {
	c := checkAudioToolchain(t.Context(), Deps{UpscaleEnabled: true})
	if strings.Contains(c.Summary, "not enabled") {
		t.Errorf("enabled feature must produce a real verdict, got no-op: %q", c.Summary)
	}
	if _, err := exec.LookPath("sox"); err != nil {
		if c.Status != Fail || !strings.Contains(c.Summary, "not found") {
			t.Errorf("no sox on PATH: want fail/'not found', got %v: %s", c.Status, c.Summary)
		}
	}
}

// TestRun_FullReportShape exercises the whole pipeline and asserts the
// report carries one entry per check with the right names.
func TestRun_FullReportShape(t *testing.T) {
	dir := t.TempDir()
	lib := filepath.Join(dir, "music")
	_ = os.MkdirAll(lib, 0o755)
	_ = os.WriteFile(filepath.Join(lib, "a.flac"), []byte{0}, 0o644)

	r := Run(t.Context(), Deps{
		ConfigDir:    filepath.Join(dir, "cfg"),
		DataDir:      filepath.Join(dir, "data"),
		LibraryRoots: []string{lib},
		APIPort:      mustFreePort(t),
		AdminPort:    mustFreePort(t),
	})

	wantNames := runCheckNames()
	if len(r.Checks) != len(wantNames) {
		t.Fatalf("check count: got %d, want %d", len(r.Checks), len(wantNames))
	}
	for i, want := range wantNames {
		if r.Checks[i].Name != want {
			t.Errorf("check[%d].Name = %q, want %q", i, r.Checks[i].Name, want)
		}
	}
}

// mustFreePort grabs, then immediately releases, an ephemeral TCP
// port — racy with the follow-up bind but close enough for a test
// (we control all the binders here).
func mustFreePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	return port
}

// TestCheckFingerprintToolchain covers the four states an operator can be in.
//
// The second one is the reason this check exists: fpcalc present but no
// AcoustID key is a quiet failure. The feature stays inactive with one
// stderr line per process that scrolls away, so without a doctor entry the
// CLI shows no symptom but fingerprinting never resolving anything.
func TestCheckFingerprintToolchain(t *testing.T) {
	t.Run("disabled is a no-op", func(t *testing.T) {
		c := checkFingerprintToolchain(t.Context(), Deps{FingerprintEnabled: false})
		if c.Status != OK {
			t.Fatalf("status = %v, want OK — a host that will never fingerprint must not be nagged", c.Status)
		}
		if !strings.Contains(c.Summary, "not enabled") {
			t.Errorf("summary = %q", c.Summary)
		}
	})

	t.Run("enabled without a key fails with a pointer to the fix", func(t *testing.T) {
		if _, err := acoustid.Probe(context.Background()); err != nil {
			t.Skip("fpcalc not installed; this case needs a working binary to reach the key check")
		}
		c := checkFingerprintToolchain(t.Context(), Deps{FingerprintEnabled: true, FingerprintHasAPIKey: false})
		if c.Status != Fail {
			t.Fatalf("status = %v, want Fail", c.Status)
		}
		if !strings.Contains(c.Hint, "acoustid.org/new-application") {
			t.Errorf("hint must say where to get a key, got %q", c.Hint)
		}
		// The report gets pasted into issues; it must never carry the key.
		if strings.Contains(c.Summary+c.Hint, "ACOUSTID_API_KEY=") {
			t.Error("the check must not echo a key value")
		}
	})

	t.Run("enabled without a user key warns, from when and where to get one", func(t *testing.T) {
		if _, err := acoustid.Probe(context.Background()); err != nil {
			t.Skip("fpcalc not installed; this case needs a working binary to reach the key check")
		}
		c := checkFingerprintToolchain(t.Context(), Deps{FingerprintEnabled: true, FingerprintHasAPIKey: true})
		if c.Status != Warn {
			t.Fatalf("status = %v, want Warn: AcoustID answers without a user key until the date", c.Status)
		}
		for _, words := range []string{"1 January 2027", "https://acoustid.org/api-key"} {
			if !strings.Contains(c.Hint, words) {
				t.Errorf("the hint must say %q, got %q", words, c.Hint)
			}
		}
	})

	t.Run("enabled with everything present passes", func(t *testing.T) {
		if _, err := acoustid.Probe(context.Background()); err != nil {
			t.Skip("fpcalc not installed")
		}
		c := checkFingerprintToolchain(t.Context(), Deps{FingerprintEnabled: true, FingerprintHasAPIKey: true, FingerprintHasUserKey: true})
		if c.Status != OK {
			t.Fatalf("status = %v, want OK: %s / %s", c.Status, c.Summary, c.Hint)
		}
	})
}

// A port held on IPv6 ONLY must not be reported free. Probing just
// 127.0.0.1 missed `[::]:port` under bindv6only and an explicit
// `[::1]:port` — and the bridge's own default listen address is a
// wildcard, so this is the ordinary case, not an exotic one. doctor said
// "free", init proceeded, and serve then failed to bind.
func TestCheckPortDetectsIPv6OnlyBinding(t *testing.T) {
	prev := listenFunc
	t.Cleanup(func() { listenFunc = prev })
	listenFunc = func(network, addr string) (net.Listener, error) {
		if strings.HasPrefix(addr, "[") { // the IPv6 probe
			return nil, &net.OpError{
				Op: "listen", Net: network,
				Err: &os.SyscallError{Syscall: "bind", Err: syscall.EADDRINUSE},
			}
		}
		return prev(network, "127.0.0.1:0") // IPv4 is free
	}

	c := checkPort(t.Context(), "api", 7788, "", "")
	if c.Status == OK {
		t.Fatalf("checkPort = %s (%q), want not-OK — the port is held on "+
			"IPv6 and binding only 127.0.0.1 cannot see it", c.Status, c.Summary)
	}
}

// The mirror case: a host with no IPv6 returns EADDRNOTAVAIL for ::1,
// which is an environment fact and must not read as a conflict.
func TestCheckPortIPv6UnavailableIsStillFree(t *testing.T) {
	prev := listenFunc
	t.Cleanup(func() { listenFunc = prev })
	listenFunc = func(network, addr string) (net.Listener, error) {
		if strings.HasPrefix(addr, "[") {
			return nil, &net.OpError{
				Op: "listen", Net: network,
				Err: &os.SyscallError{Syscall: "bind", Err: syscall.EADDRNOTAVAIL},
			}
		}
		return prev(network, "127.0.0.1:0")
	}

	c := checkPort(t.Context(), "api", 7788, "", "")
	if c.Status != OK {
		t.Errorf("checkPort = %s (%q), want OK — a v4-only host must not "+
			"report its free port as a problem", c.Status, c.Summary)
	}
}

// TestReportPortFailed pins the question `bridge init` asks of a refused
// preflight before it says the port lines graded the ports it would write:
// did a listen-port check fail? A warn is no refusal, and another check's
// failure is not about ports.
func TestReportPortFailed(t *testing.T) {
	for _, tc := range []struct {
		name   string
		checks []Check
		want   bool
	}{
		{"no checks", nil, false},
		{"port-api failed", []Check{ok("config-dir", "ok"), fail(checkNamePortAPI, ":7788 in use", "")}, true},
		{"port-admin failed", []Check{fail(checkNamePortAdmin, ":7789 in use", "")}, true},
		{"a port check warned", []Check{warn(checkNamePortAPI, ":443 not bindable", "")}, false},
		{"another check failed", []Check{fail("config-dir", "/x", "not writable"), ok(checkNamePortAdmin, "free (:7789)")}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := Report{Checks: tc.checks}
			if got := r.PortFailed(); got != tc.want {
				t.Errorf("PortFailed() = %v, want %v", got, tc.want)
			}
		})
	}
}
