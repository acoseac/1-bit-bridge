package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/api"
	"github.com/acoseac/1-bit-bridge/internal/doctor"
)

// Backlog B1835: the port check of `bridge init` and `bridge doctor` bound a
// port on 127.0.0.1 and ::1 and called it free, and the bridge binds the
// address its settings name, :7788 as init writes them. Another program that
// holds the port on another of this computer's addresses (on macOS and
// Windows, on every address too) lets both of those binds through, so init
// saved the settings, installed the service and said it was done, and the
// bridge stopped at its own bind.
//
// Each case here holds the port for real, on 127.0.0.2, which a Linux host has
// with nothing set up. The two loopback addresses the check binds take the
// port beside it, which holdPortElsewhere shows before a case relies on it; a
// listener on every address does not.

// holdPortElsewhere holds a port on 127.0.0.2 alone, for the rest of the test
// or until the listener it returns is closed, and returns the port. 127.0.0.1
// and ::1 both bind it meanwhile: a draw whose port something else holds on
// one of them is let go, and another made.
func holdPortElsewhere(t *testing.T) (net.Listener, int) {
	t.Helper()
	for range 20 {
		lis, err := net.Listen("tcp", "127.0.0.2:0")
		if err != nil {
			t.Fatal(err)
		}
		port := lis.Addr().(*net.TCPAddr).Port
		if err := bindBothLoopbacks(port); err != nil {
			t.Logf("holding another port: %v", err)
			_ = lis.Close()
			continue
		}
		t.Cleanup(func() { _ = lis.Close() })
		return lis, port
	}
	t.Fatal("each of 20 ports held on 127.0.0.2 was held on 127.0.0.1 or ::1 as well")
	return nil, 0
}

// bindBothLoopbacks binds port on 127.0.0.1 and on ::1, one after the other,
// and lets both go. A host with no IPv6 loopback has the first alone.
func bindBothLoopbacks(port int) error {
	hosts := []string{"127.0.0.1"}
	if lis, err := net.Listen("tcp", "[::1]:0"); err == nil {
		_ = lis.Close()
		hosts = append(hosts, "::1")
	}
	for _, host := range hosts {
		lis, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
		if err != nil {
			return err
		}
		if err := lis.Close(); err != nil {
			return err
		}
	}
	return nil
}

// portRun is a run of `bridge init` whose bridge would bind HELD, the port
// held on 127.0.0.2. FREE and SPARE, in its addresses, are two loopback ports
// nothing holds.
type portRun struct {
	name string
	// listen and admin are the addresses in the settings the run finds, empty
	// where it finds none: a first install.
	listen, admin string
	// public marks the settings found as a public install's, and broken ones
	// that do not load (brokenInstall), which name no address.
	public, broken bool
	// flags are the run's, after --yes, --dir and --library.
	flags string
	// check is the report's line for the listener that binds HELD, and binds
	// the address it binds in the settings the run ends on.
	check, binds string
}

// publicRun are the flags of a public run behind a proxy, which alone may take
// the console off loopback.
const publicRun = "--public --domain example.test --admin-tls-proxy "

// ranInit is a run of `bridge init` that has ended.
type ranInit struct {
	portRun
	cfgDir string
	// before is the install's files as the run found them (readInstall).
	before map[string]string
	code   int
	out    string
	// calls are what the run asked of its host, which a stand-in played.
	calls *initHostCalls
}

// start lays what r finds and runs it over that, with extra after its own
// flags. bridge is the pid of the bridge the data dir records, 0 for none. The
// run it returns has its port numbers in place of the words.
func (r portRun) start(t *testing.T, port, bridge int, extra ...string) ranInit {
	t.Helper()
	isolateConfigEnv(t)
	calls := standInForInitHost(t)
	free := freeLoopbackPortOtherThan(t, port)
	at := strings.NewReplacer("HELD", strconv.Itoa(port), "FREE", strconv.Itoa(free),
		"SPARE", strconv.Itoa(freeLoopbackPortOtherThan(t, port, free))).Replace
	r.listen, r.admin, r.flags, r.binds = at(r.listen), at(r.admin), at(r.flags), at(r.binds)

	cfgDir, lib := filepath.Join(t.TempDir(), "cfg"), testLibrary(t)
	switch {
	case r.broken:
		cfgDir, lib = brokenInstall(t)
	case r.listen != "":
		writeInstallConfig(t, cfgDir, lib, r.listen, r.admin)
	}
	if r.public {
		appendToConfig(t, cfgDir, "deployment:\n    mode: public\n    adminTLSTerminatedByProxy: true\n"+
			"autocert:\n    domain: example.test\n")
	}
	if bridge != 0 {
		recordBridgePID(t, cfgDir, bridge)
	}
	ran := ranInit{portRun: r, cfgDir: cfgDir, before: readInstall(t, cfgDir), calls: calls}
	args := append([]string{"--yes", "--dir", cfgDir, "--library", lib}, strings.Fields(r.flags)...)
	ran.code, ran.out = runInit(t, append(args, extra...)...)
	return ran
}

// requireSaved requires the run to have gone through, and its settings to name
// the address its bridge binds HELD at.
func (ran ranInit) requireSaved(t *testing.T) {
	t.Helper()
	if ran.code != 0 {
		t.Fatalf("init exited %d, and its bridge would bind %s", ran.code, ran.binds)
	}
	cfg := loadInstallConfig(t, ran.cfgDir)
	saved := cfg.ListenAddress
	if ran.check == "port-admin" {
		saved = cfg.AdminAddress
	}
	if saved != ran.binds {
		t.Errorf("the settings name %q for %s, want %q", saved, ran.check, ran.binds)
	}
}

// runsOntoTheHeldPort are the ways a run of init ends on settings that bind
// the held port on every address, the API's or the console's.
var runsOntoTheHeldPort = []portRun{
	{name: "a first install",
		flags: "--listen-address :HELD --admin-address 127.0.0.1:FREE",
		check: "port-api", binds: ":HELD"},
	{name: "a first install with a public console",
		flags: publicRun + "--listen-address 127.0.0.1:FREE --admin-address 0.0.0.0:HELD",
		check: "port-admin", binds: "0.0.0.0:HELD"},
	{name: "a run that keeps the settings",
		listen: ":HELD", admin: "127.0.0.1:FREE",
		check: "port-api", binds: ":HELD"},
	{name: "a rewrite that widens the API on its port",
		listen: "127.0.0.1:HELD", admin: "127.0.0.1:FREE",
		flags: "--force --listen-address :HELD --admin-address 127.0.0.1:FREE",
		check: "port-api", binds: ":HELD"},
	{name: "a rewrite that widens the console on its port",
		listen: "127.0.0.1:FREE", admin: "127.0.0.1:HELD",
		flags: "--force " + publicRun + "--listen-address 127.0.0.1:FREE --admin-address 0.0.0.0:HELD",
		check: "port-admin", binds: "0.0.0.0:HELD"},
	{name: "a rewrite that moves the API to another port",
		listen: "127.0.0.1:SPARE", admin: "127.0.0.1:FREE",
		flags: "--force --listen-address :HELD --admin-address 127.0.0.1:FREE",
		check: "port-api", binds: ":HELD"},
	{name: "a rewrite that moves the console to another port",
		listen: "127.0.0.1:FREE", admin: "127.0.0.1:SPARE",
		flags: "--force " + publicRun + "--listen-address 127.0.0.1:FREE --admin-address 0.0.0.0:HELD",
		check: "port-admin", binds: "0.0.0.0:HELD"},
	{name: "a replacement of settings that do not load",
		broken: true,
		flags:  "--force --listen-address :HELD --admin-address 127.0.0.1:FREE",
		check:  "port-api", binds: ":HELD"},
}

// TestInitRefusesAPortHeldOnAnotherAddress: with another program on the port
// at 127.0.0.2, a run whose bridge would bind it on every address is refused,
// exit 1 on that listener's line, and leaves everything as it found it: the
// settings' bytes, no certificate and no admin account made, no service
// installed or started.
func TestInitRefusesAPortHeldOnAnotherAddress(t *testing.T) {
	for _, r := range runsOntoTheHeldPort {
		t.Run(r.name, func(t *testing.T) {
			_, port := holdPortElsewhere(t)
			ran := r.start(t, port, 0)
			defer logRunOnFailure(t, ran.out)
			if ran.code != 1 {
				t.Errorf("init exited %d with another program on 127.0.0.2:%d, want 1: its bridge would bind %s",
					ran.code, port, ran.binds)
			}
			assertPortFailed(t, ran.out, ran.check, port)
			assertInstallUnchanged(t, ran.before, readInstall(t, ran.cfgDir))
			requireNoServiceWork(t, ran.calls)
		})
	}
}

// TestInitSkippingTheDoctorTakesAPortHeldOnAnotherAddress: --skip-doctor still
// skips the port check, so each of those runs goes through with it.
func TestInitSkippingTheDoctorTakesAPortHeldOnAnotherAddress(t *testing.T) {
	for _, r := range runsOntoTheHeldPort {
		t.Run(r.name, func(t *testing.T) {
			_, port := holdPortElsewhere(t)
			ran := r.start(t, port, 0, "--no-service", "--skip-doctor")
			defer logRunOnFailure(t, ran.out)
			ran.requireSaved(t)
		})
	}
}

// TestInitTakesAPortItsOwnBridgeHoldsOnAnotherAddress is the control for the
// refusals: what holds the port at 127.0.0.2 is the bridge the data dir
// records, which this process plays, and no run is refused its own bridge's
// port, or warned of it.
func TestInitTakesAPortItsOwnBridgeHoldsOnAnotherAddress(t *testing.T) {
	for _, r := range []portRun{
		{name: "a run that keeps the settings",
			listen: "127.0.0.2:HELD", admin: "127.0.0.1:FREE",
			check: "port-api", binds: "127.0.0.2:HELD"},
		{name: "a rewrite that widens the API on its port",
			listen: "127.0.0.2:HELD", admin: "127.0.0.1:FREE",
			flags: "--force --listen-address :HELD --admin-address 127.0.0.1:FREE",
			check: "port-api", binds: ":HELD"},
		{name: "a replacement of settings that do not load",
			broken: true,
			flags:  "--force --listen-address :HELD --admin-address 127.0.0.1:FREE",
			check:  "port-api", binds: ":HELD"},
	} {
		t.Run(r.name, func(t *testing.T) {
			_, port := holdPortElsewhere(t)
			ran := r.start(t, port, os.Getpid(), "--no-service")
			defer logRunOnFailure(t, ran.out)
			ran.requireSaved(t)
			if l := reportLine(ran.out, ran.check); l != "" {
				t.Errorf("init says %q of the port its own bridge holds, want no word of it", l)
			}
		})
	}
}

// TestInitRewriteOntoLoopbackIsNotRefusedOverAnotherAddress is the other
// control: a rewrite that leaves every address for 127.0.0.1 on the same port
// ends on settings whose bridge binds beside the program at 127.0.0.2, so the
// run does not ask for the address it leaves. In the last row the console
// takes over the port the API leaves.
func TestInitRewriteOntoLoopbackIsNotRefusedOverAnotherAddress(t *testing.T) {
	for _, r := range []portRun{
		{name: "the API",
			listen: ":HELD", admin: "127.0.0.1:FREE",
			flags: "--force --listen-address 127.0.0.1:HELD --admin-address 127.0.0.1:FREE",
			check: "port-api", binds: "127.0.0.1:HELD"},
		{name: "a public console",
			listen: "127.0.0.1:FREE", admin: "0.0.0.0:HELD", public: true,
			flags: "--force " + publicRun + "--listen-address 127.0.0.1:FREE --admin-address 127.0.0.1:HELD",
			check: "port-admin", binds: "127.0.0.1:HELD"},
		{name: "the console on the API's port",
			listen: ":HELD", admin: "127.0.0.1:FREE",
			flags: "--force --listen-address 127.0.0.1:SPARE --admin-address 127.0.0.1:HELD",
			check: "port-admin", binds: "127.0.0.1:HELD"},
	} {
		t.Run(r.name, func(t *testing.T) {
			_, port := holdPortElsewhere(t)
			ran := r.start(t, port, 0, "--no-service")
			defer logRunOnFailure(t, ran.out)
			ran.requireSaved(t)
		})
	}
}

// TestInitAsksForTheConsoleWhereItsNewTLSPutsIt: a rewrite that hands the
// console's TLS to a proxy, naming no address, moves the console from every
// address to 127.0.0.1 on the port it has, beside the program at 127.0.0.2
// (backlog B1875). The preflight asks for the address the run writes, so the
// run goes through.
func TestInitAsksForTheConsoleWhereItsNewTLSPutsIt(t *testing.T) {
	_, port := holdPortElsewhere(t)
	cfgDir := filepath.Join(t.TempDir(), "cfg")
	api, console := loopbackAddr(freeLoopbackPortOtherThan(t, port)), loopbackAddr(port)
	tlsByProxy.defaultAt(t, console)
	tlsByBridge.install(t, cfgDir, api, "0.0.0.0:"+strconv.Itoa(port))

	code, out := forceRewrite(t, cfgDir, tlsByProxy.flags...)
	defer logRunOnFailure(t, out)
	if code != 0 {
		t.Fatalf("the rewrite exited %d, and its console binds %s beside the program at 127.0.0.2", code, console)
	}
	tlsByProxy.requireSaved(t, cfgDir, api, console)
}

// TestDoctorReadsAPortHeldOnAnotherAddress: `bridge doctor` over settings
// whose bridge cannot bind its port beside the program at 127.0.0.2 fails that
// listener's line and no other, exit 1, printed and as JSON. With the bridge
// the data dir records there instead, or with nothing there, it exits 0.
func TestDoctorReadsAPortHeldOnAnotherAddress(t *testing.T) {
	for _, tc := range []struct {
		name string
		// listen and admin are the hosts the settings name, and held says
		// which of the two listeners takes the held port.
		listen, admin, held string
	}{
		{"the API on every address", "", "127.0.0.1", "port-api"},
		{"the console on the address held", "127.0.0.1", "127.0.0.2", "port-admin"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateConfigEnv(t)
			lis, port := holdPortElsewhere(t)
			api, admin := port, freeLoopbackPortOtherThan(t, port)
			if tc.held == "port-admin" {
				api, admin = admin, api
			}
			cfgDir := filepath.Join(t.TempDir(), "cfg")
			writeInstallConfig(t, cfgDir, testLibrary(t),
				net.JoinHostPort(tc.listen, strconv.Itoa(api)), net.JoinHostPort(tc.admin, strconv.Itoa(admin)))

			t.Run("another program", func(t *testing.T) {
				said := askDoctorTwice(t, cfgDir)
				said.require(t, 1, tc.held)
				assertPortFailed(t, said.printed, tc.held, port)
				want := ":" + strconv.Itoa(port) + " in use"
				if c := said.checks[tc.held]; c.Status != string(doctor.Fail) || c.Summary != want {
					t.Errorf("as JSON %s is %s %q, want fail %q", tc.held, c.Status, c.Summary, want)
				}
			})
			t.Run("its own bridge", func(t *testing.T) {
				recordBridgePID(t, cfgDir, os.Getpid())
				said := askDoctorTwice(t, cfgDir)
				said.require(t, 0)
				said.requireOK(t, tc.held, fmt.Sprintf("bound by our own bridge (pid %d)", os.Getpid()))
			})
			t.Run("nothing", func(t *testing.T) {
				err := os.Remove(filepath.Join(cfgDir, "data", serverPIDFileName))
				if err != nil && !errors.Is(err, fs.ErrNotExist) { // absent when this case runs alone
					t.Fatal(err)
				}
				if err := lis.Close(); err != nil {
					t.Fatal(err)
				}
				said := askDoctorTwice(t, cfgDir)
				said.require(t, 0)
				said.requireOK(t, tc.held, fmt.Sprintf("free (:%d)", port))
			})
		})
	}
}

// doctorTwice is what `bridge doctor` said of one install, printed and as
// JSON: each run's exit code, the printed report, and the JSON one's checks by
// name.
type doctorTwice struct {
	code, jsonCode int
	printed        string
	checks         map[string]jsonDoctorCheck
}

// askDoctorTwice runs `bridge doctor` over the install at cfgDir, once printed
// and once as JSON. The player checklist is left out, as off Linux: on a
// machine that runs MPD its lines are about that machine's DAC and MPD, and
// require counts every check that failed.
func askDoctorTwice(t *testing.T, cfgDir string) doctorTwice {
	t.Helper()
	prev := doctorOutputsSeam
	doctorOutputsSeam = func(c *api.LocalOutputsConfig) { c.GOOS = "darwin" }
	defer func() { doctorOutputsSeam = prev }()
	path := filepath.Join(cfgDir, "bridge.yaml")
	var out, asJSON, errOut strings.Builder
	said := doctorTwice{checks: map[string]jsonDoctorCheck{}}
	said.code = doctorCmd([]string{"--config", path}, &out, &errOut)
	said.jsonCode = doctorCmd([]string{"--json", "--config", path}, &asJSON, &errOut)
	said.printed = stripANSI(out.String() + errOut.String())
	var rep jsonDoctorReport
	if err := json.Unmarshal([]byte(asJSON.String()), &rep); err != nil {
		t.Fatalf("decode the JSON report: %v\n%s", err, asJSON.String())
	}
	for _, c := range rep.Checks {
		said.checks[c.Name] = c
	}
	return said
}

// require requires both runs to have exited with code, and the checks named,
// and no others, to have failed in both reports.
func (s doctorTwice) require(t *testing.T, code int, failed ...string) {
	t.Helper()
	if s.code != code || s.jsonCode != code {
		t.Errorf("bridge doctor exited %d printed and %d as JSON, want %d", s.code, s.jsonCode, code)
	}
	var asJSON, printed []string
	for name, c := range s.checks {
		if c.Status == string(doctor.Fail) {
			asJSON = append(asJSON, name)
		}
	}
	slices.Sort(asJSON)
	for _, name := range reportNames(s.printed) {
		if strings.HasPrefix(reportLine(s.printed, name), "[FAIL]") {
			printed = append(printed, name)
		}
	}
	slices.Sort(printed)
	if !slices.Equal(printed, failed) || !slices.Equal(asJSON, failed) {
		t.Errorf("the checks that failed are %v printed and %v as JSON, want %v", printed, asJSON, failed)
	}
}

// requireOK requires both reports to answer ok for the check named, the JSON
// one with this summary.
func (s doctorTwice) requireOK(t *testing.T, name, summary string) {
	t.Helper()
	if line := reportLine(s.printed, name); !strings.Contains(line, summary) || strings.HasPrefix(line, "[WARN]") {
		t.Errorf("%s is printed as %q, want ok and %q", name, line, summary)
	}
	if c := s.checks[name]; c.Status != string(doctor.OK) || c.Summary != summary {
		t.Errorf("as JSON %s is %s %q, want ok %q", name, c.Status, c.Summary, summary)
	}
}
