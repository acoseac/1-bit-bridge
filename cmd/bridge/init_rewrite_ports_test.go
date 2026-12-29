package main

import (
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/config"
)

// TestInitRewriteKeepsTheAddressesItDoesNotName: a loopback install on its
// own ports, rewritten with --yes --force and no address flag, keeps both.
// printKept lists them. The preflight grades a kept port as the install's
// in TestInitRewriteGradesAKeptListenPortAsTheInstalls.
func TestInitRewriteKeepsTheAddressesItDoesNotName(t *testing.T) {
	cfgDir := filepath.Join(t.TempDir(), "cfg")
	lib := testLibrary(t)
	api, admin := freeLoopbackPort(t), freeLoopbackPort(t)
	writeLoopbackInstall(t, cfgDir, lib, api, admin)

	code, out := forceRewrite(t, cfgDir, "--library", lib)
	defer logRunOnFailure(t, out)
	if code != 0 {
		t.Fatalf("the rewrite exited %d", code)
	}
	saved := loadInstallConfig(t, cfgDir)
	if saved.ListenAddress != loopbackAddr(api) || saved.AdminAddress != loopbackAddr(admin) {
		t.Errorf("saved %s and %s, want the install's %s and %s",
			saved.ListenAddress, saved.AdminAddress, loopbackAddr(api), loopbackAddr(admin))
	}
	assertAddressKept(t, out, "listenAddress", loopbackAddr(api))
	assertAddressKept(t, out, "adminAddress", loopbackAddr(admin))
}

// TestInitRewriteGradesAKeptListenPortAsTheInstalls: another process holds
// the install's listen port. A rewrite that names no address flag grades
// that port as one it still writes, refuses, and leaves the config as it
// was. It does not call the port one this rewrite moves off.
func TestInitRewriteGradesAKeptListenPortAsTheInstalls(t *testing.T) {
	cfgDir, api, _ := strangerOnTheInstallsListenPort(t)
	before := readConfigFile(t, cfgDir)

	code, out := forceRewrite(t, cfgDir, "--library", testLibrary(t))
	defer logRunOnFailure(t, out)
	assertRewriteRefused(t, cfgDir, out, code, api)
	if got := readConfigFile(t, cfgDir); got != before {
		t.Error("the refused rewrite changed the config")
	}
	if strings.Contains(out, "moves off") {
		t.Error("the rewrite treats the install's listen port as one it moves off")
	}
}

// TestInitRewriteWritesTheListenAddressItNames: a rewrite that names
// --listen-address writes that address, and the admin address it does not
// name stays the loopback default. Neither is listed as kept.
func TestInitRewriteWritesTheListenAddressItNames(t *testing.T) {
	cfgDir := filepath.Join(t.TempDir(), "cfg")
	lib := testLibrary(t)
	api, admin := freeLoopbackPort(t), freeLoopbackPort(t)
	writeLoopbackInstall(t, cfgDir, lib, api, admin)
	named := freeLoopbackPort(t)

	code, out := forceRewrite(t, cfgDir, "--skip-doctor", "--library", lib, "--listen-address", loopbackAddr(named))
	defer logRunOnFailure(t, out)
	if code != 0 {
		t.Fatalf("the rewrite exited %d", code)
	}
	saved := loadInstallConfig(t, cfgDir)
	if saved.ListenAddress != loopbackAddr(named) {
		t.Errorf("listenAddress = %q, want %s", saved.ListenAddress, loopbackAddr(named))
	}
	if saved.AdminAddress != config.DefaultAdminAddress {
		t.Errorf("adminAddress = %q, want the default %s", saved.AdminAddress, config.DefaultAdminAddress)
	}
	if _, ok := keptValue(out, "listenAddress"); ok {
		t.Error("the rewrite lists the listen address it was given as one it kept")
	}
	if _, ok := keptValue(out, "adminAddress"); ok {
		t.Error("the rewrite lists the admin address, and it wrote the default")
	}
}

// TestInitRewriteOfAnotherPostureWritesThatPosturesPorts: a loopback install
// on its own ports, rewritten into public mode with no address flag, writes
// public mode's ports. The install's ports are not kept.
func TestInitRewriteOfAnotherPostureWritesThatPosturesPorts(t *testing.T) {
	cfgDir := filepath.Join(t.TempDir(), "cfg")
	lib := testLibrary(t)
	api, admin := freeLoopbackPort(t), freeLoopbackPort(t)
	writeLoopbackInstall(t, cfgDir, lib, api, admin)

	code, out := forceRewrite(t, cfgDir, "--skip-doctor", "--public", "--domain", "localhost", "--admin-tls-proxy")
	defer logRunOnFailure(t, out)
	if code != 0 {
		t.Fatalf("the rewrite exited %d", code)
	}
	saved := loadInstallConfig(t, cfgDir)
	if saved.ListenAddress != ":443" || saved.AdminAddress != config.DefaultAdminAddress {
		t.Errorf("saved %s and %s, want public mode's :443 and %s",
			saved.ListenAddress, saved.AdminAddress, config.DefaultAdminAddress)
	}
	if _, ok := keptValue(out, "listenAddress"); ok {
		t.Error("the rewrite lists a listen address it kept, and it wrote public mode's")
	}
}

// assertAddressKept requires printKept to list key as value.
func assertAddressKept(t *testing.T, out, key, value string) {
	t.Helper()
	got, ok := keptValue(out, key)
	if !ok || got != value {
		t.Errorf("kept %s = %q, present %v, want %s", key, got, ok, value)
	}
}

// Backlog B1875: the console's address of a public install follows the way
// its TLS is set up. A rewrite keeps it only while the bridge ends that TLS
// itself as before, or a proxy does as before; one that changes sides writes
// the address a first install of its new kind gets, and says so.

// consoleTLS is who ends the TLS of a public install's console. flags are a
// run's that sets it up, console the address that run gives the console where
// they name none, and settings what such an install's bridge.yaml says of it,
// the bridge's own TLS with a port 443 mapped to it from outside, so that its
// API may be on any port.
type consoleTLS struct {
	name     string
	proxy    bool
	flags    []string
	console  string
	settings string
}

var (
	tlsByBridge = consoleTLS{
		name:    "the bridge",
		flags:   []string{"--public", "--domain", "bridge.example.test", "--email", "ops@example.test"},
		console: "0.0.0.0:7789",
		settings: "deployment:\n    mode: public\n" +
			"autocert:\n    enabled: true\n    domain: bridge.example.test\n    email: ops@example.test\n    external443Mapping: true\n",
	}
	tlsByProxy = consoleTLS{
		name:    "a proxy",
		proxy:   true,
		flags:   []string{"--public", "--domain", "bridge.example.test", "--admin-tls-proxy"},
		console: "127.0.0.1:7789",
		settings: "deployment:\n    mode: public\n    adminTLSTerminatedByProxy: true\n" +
			"autocert:\n    domain: bridge.example.test\n",
	}
)

// install writes a public install of s at cfgDir, on the two addresses.
func (s consoleTLS) install(t *testing.T, cfgDir, listen, admin string) {
	t.Helper()
	writeInstallConfig(t, cfgDir, testLibrary(t), listen, admin)
	appendToConfig(t, cfgDir, s.settings)
}

// defaultAt makes addr the console address a run that sets s up writes where
// its flags name none, for the rest of the test: a port of the test's own, in
// place of 7789, which anything on the host may hold.
func (s consoleTLS) defaultAt(t *testing.T, addr string) {
	t.Helper()
	def := &publicAdminDefault
	if s.proxy {
		def = &proxiedAdminDefault
	}
	was := *def
	t.Cleanup(func() { *def = was })
	*def = addr
}

// requireSaved requires the settings at cfgDir to be a public install's of s,
// on the two addresses.
func (s consoleTLS) requireSaved(t *testing.T, cfgDir, listen, admin string) {
	t.Helper()
	cfg := loadInstallConfig(t, cfgDir)
	if cfg.ListenAddress != listen || cfg.AdminAddress != admin {
		t.Errorf("saved %s and %s, want %s and %s", cfg.ListenAddress, cfg.AdminAddress, listen, admin)
	}
	email := "ops@example.test"
	if s.proxy {
		email = ""
	}
	if !cfg.IsPublic() || cfg.Deployment.AdminTLSTerminatedByProxy != s.proxy || cfg.Autocert.Enabled == s.proxy || cfg.Autocert.Email != email {
		t.Errorf("saved deployment %+v and autocert %+v, want a public install whose console's TLS %s ends",
			cfg.Deployment, cfg.Autocert, s.name)
	}
}

// rewritesAsked are the two ways to ask for a rewrite.
var rewritesAsked = []struct {
	name string
	run  func(t *testing.T, cfgDir string, flags ...string) (int, string)
}{
	{"by --yes --force", forceRewrite},
	{"by an interactive yes", func(t *testing.T, cfgDir string, flags ...string) (int, string) {
		t.Helper()
		return interactiveInit(t, cfgDir, "y\nRewritten\n", flags...)
	}},
}

// consoleAddressLine is the line a rewrite prints once it has saved a console
// address that followed its TLS setup: the new address, and the port of the
// old one, "" where that names none.
func consoleAddressLine(now, oldPort string) string {
	line := "warning: the admin console's address changed with its TLS setup: it is " + now + " from the bridge's next start"
	if oldPort != "" {
		line += ", and the old address was on port " + oldPort
	}
	return line + ". A proxy, a firewall rule or a bookmark can still point at the old one: change it there."
}

// requireConsoleAddressLine requires a run's output to say want of the
// console's address, once, and nothing of it where want is empty.
func requireConsoleAddressLine(t *testing.T, out, want string) {
	t.Helper()
	var got []string
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "console's address changed") {
			got = append(got, l)
		}
	}
	if (want == "" && len(got) != 0) || (want != "" && !slices.Equal(got, []string{want})) {
		t.Errorf("the run says %q of the console's address, want %q", got, want)
	}
}

// TestTheConsolesAddressFollowsTheProxySetting: a public install init made,
// its console's TLS then handed from the bridge to a proxy, or from a proxy to
// the bridge, by a rewrite that names no address. The console gets the address
// a first install of its new kind gets, which is not listed as kept, the run
// says so, and the account and the certificate are the install's.
func TestTheConsolesAddressFollowsTheProxySetting(t *testing.T) {
	for _, change := range []struct{ from, to consoleTLS }{{tlsByBridge, tlsByProxy}, {tlsByProxy, tlsByBridge}} {
		for _, asked := range rewritesAsked {
			t.Run("from "+change.from.name+" to "+change.to.name+" "+asked.name, func(t *testing.T) {
				cfgDir := filepath.Join(t.TempDir(), "cfg")
				first := []string{"--yes", "--no-service", "--skip-doctor", "--dir", cfgDir, "--name", "Existing"}
				if code, out := runInit(t, append(first, change.from.flags...)...); code != 0 {
					t.Fatalf("the first init exited %d:\n%s", code, out)
				}
				change.from.requireSaved(t, cfgDir, ":443", change.from.console)
				before := readInstall(t, cfgDir)

				code, out := asked.run(t, cfgDir, append([]string{"--skip-doctor"}, change.to.flags...)...)
				defer logRunOnFailure(t, out)
				if code != 0 {
					t.Fatalf("the rewrite exited %d", code)
				}
				change.to.requireSaved(t, cfgDir, ":443", change.to.console)
				if kept, ok := keptValue(out, "adminAddress"); ok {
					t.Errorf("the rewrite lists the console's address as kept: %q", kept)
				}
				requireConsoleAddressLine(t, out, consoleAddressLine(change.to.console, "7789"))
				after := readInstall(t, cfgDir)
				for _, name := range []string{installCredentials, installCert, installKey} {
					if before[name] == absentFile || after[name] != before[name] {
						t.Errorf("the rewrite did not leave %s as the first init made it", name)
					}
				}
			})
		}
	}
}

// TestTheAPIsAddressStaysWhereTheConsolesFollowsItsTLS: over an install with
// ports of its own, a rewrite that changes who ends the console's TLS keeps
// the API's address, listed, with the endpoint built from it, and gives the
// console the default, saying so where the console was not there already. The
// bridge's own TLS needs the API on port 443, since a rewrite writes no mapping
// of that port.
func TestTheAPIsAddressStaysWhereTheConsolesFollowsItsTLS(t *testing.T) {
	for _, tc := range []struct {
		from, to                consoleTLS
		listen, admin, endpoint string
	}{
		{tlsByBridge, tlsByProxy, "0.0.0.0:8443", "0.0.0.0:9000", "https://bridge.example.test:8443"},
		{tlsByProxy, tlsByBridge, "127.0.0.1:443", "127.0.0.1:9000", "https://bridge.example.test"},
		{tlsByBridge, tlsByProxy, "0.0.0.0:8443", tlsByProxy.console, "https://bridge.example.test:8443"},
		{tlsByProxy, tlsByBridge, "127.0.0.1:443", tlsByBridge.console, "https://bridge.example.test"},
	} {
		t.Run("from "+tc.from.name+" to "+tc.to.name+", on "+tc.admin, func(t *testing.T) {
			cfgDir := filepath.Join(t.TempDir(), "cfg")
			tc.from.install(t, cfgDir, tc.listen, tc.admin)

			code, out := forceRewrite(t, cfgDir, append([]string{"--skip-doctor"}, tc.to.flags...)...)
			defer logRunOnFailure(t, out)
			if code != 0 {
				t.Fatalf("the rewrite exited %d", code)
			}
			tc.to.requireSaved(t, cfgDir, tc.listen, tc.to.console)
			assertAddressKept(t, out, "listenAddress", tc.listen)
			if kept, ok := keptValue(out, "adminAddress"); ok {
				t.Errorf("the rewrite lists the console's address as kept: %q", kept)
			}
			said := consoleAddressLine(tc.to.console, "9000")
			if tc.admin == tc.to.console {
				said = ""
			}
			requireConsoleAddressLine(t, out, said)
			if got := loadInstallConfig(t, cfgDir).CustomEndpoints; !slices.Equal(got, []string{tc.endpoint}) {
				t.Errorf("customEndpoints = %v, want %s", got, tc.endpoint)
			}
		})
	}
}

// TestTheConsolesAddressStaysWhereItsTLSDoes: a rewrite that leaves the
// console's TLS with whoever ends it keeps the install's own console address,
// listed, wherever it listens, and says nothing of it. An API and a console on
// one port of two hosts are kept as they are.
func TestTheConsolesAddressStaysWhereItsTLSDoes(t *testing.T) {
	for _, tc := range []struct {
		tls           consoleTLS
		listen, admin string
	}{
		{tlsByBridge, "127.0.0.1:443", "0.0.0.0:9000"},
		{tlsByProxy, "0.0.0.0:8443", "127.0.0.1:9000"},
		{tlsByProxy, "0.0.0.0:8443", "0.0.0.0:9000"},
		{tlsByProxy, "192.0.2.10:9000", "127.0.0.1:9000"},
	} {
		t.Run(tc.tls.name+", "+tc.listen+" and "+tc.admin, func(t *testing.T) {
			cfgDir := filepath.Join(t.TempDir(), "cfg")
			tc.tls.install(t, cfgDir, tc.listen, tc.admin)

			code, out := forceRewrite(t, cfgDir, append([]string{"--skip-doctor"}, tc.tls.flags...)...)
			defer logRunOnFailure(t, out)
			if code != 0 {
				t.Fatalf("the rewrite exited %d", code)
			}
			tc.tls.requireSaved(t, cfgDir, tc.listen, tc.admin)
			assertAddressKept(t, out, "listenAddress", tc.listen)
			assertAddressKept(t, out, "adminAddress", tc.admin)
			requireConsoleAddressLine(t, out, "")
		})
	}
}

// TestAnAddressFlagStillWinsWhereTheConsolesTLSChanges: a rewrite that changes
// who ends the console's TLS writes the address its flags name, and the
// default for the one they do not. Naming both chooses any two, one port of
// two hosts included. The run's own choice needs no line about it.
func TestAnAddressFlagStillWinsWhereTheConsolesTLSChanges(t *testing.T) {
	for _, tc := range []struct {
		name          string
		from, to      consoleTLS
		flags         []string
		listen, admin string
	}{
		{"the API's alone, to a proxy", tlsByBridge, tlsByProxy,
			[]string{"--listen-address", "127.0.0.1:8443"}, "127.0.0.1:8443", tlsByProxy.console},
		{"the console's alone, to a proxy", tlsByBridge, tlsByProxy,
			[]string{"--admin-address", "127.0.0.1:9100"}, ":443", "127.0.0.1:9100"},
		{"the API's alone, to the bridge", tlsByProxy, tlsByBridge,
			[]string{"--listen-address", "127.0.0.1:443"}, "127.0.0.1:443", tlsByBridge.console},
		{"the console's alone, to the bridge", tlsByProxy, tlsByBridge,
			[]string{"--admin-address", "127.0.0.1:9100"}, ":443", "127.0.0.1:9100"},
		{"both", tlsByBridge, tlsByProxy,
			[]string{"--listen-address", "127.0.0.1:8443", "--admin-address", "127.0.0.1:9100"}, "127.0.0.1:8443", "127.0.0.1:9100"},
		{"both, on one port of two hosts", tlsByBridge, tlsByProxy,
			[]string{"--listen-address", "192.0.2.10:7789", "--admin-address", "127.0.0.1:7789"}, "192.0.2.10:7789", "127.0.0.1:7789"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfgDir := filepath.Join(t.TempDir(), "cfg")
			tc.from.install(t, cfgDir, ":7789", "0.0.0.0:9000")

			code, out := forceRewrite(t, cfgDir, slices.Concat([]string{"--skip-doctor"}, tc.to.flags, tc.flags)...)
			defer logRunOnFailure(t, out)
			if code != 0 {
				t.Fatalf("the rewrite exited %d", code)
			}
			tc.to.requireSaved(t, cfgDir, tc.listen, tc.admin)
			requireConsoleAddressLine(t, out, "")
		})
	}
}

// TestTheConsoleKeepsItsAddressWhereTheEnvironmentKeepsItsProxy: the proxy
// setting's variable wins over the file at every start. Where it says a proxy, a
// rewrite to the bridge's own TLS leaves the console answering plain HTTP, so it
// keeps its address, listed. A variable that says no proxy, or that Load cannot
// read, changes nothing, and a rewrite to a proxy moves the console to this
// machine whatever the variable says. A file that names no console address keeps
// none, and gets the default of the kind the variable makes it.
func TestTheConsoleKeepsItsAddressWhereTheEnvironmentKeepsItsProxy(t *testing.T) {
	for _, tc := range []struct {
		from, to consoleTLS
		value    string
		admin    string
		// unnamed leaves the console's address out of the install's file.
		unnamed bool
	}{
		{tlsByProxy, tlsByBridge, "true", "127.0.0.1:9000", false},
		{tlsByProxy, tlsByBridge, "1", "127.0.0.1:9000", false},
		{tlsByProxy, tlsByBridge, "false", tlsByBridge.console, false},
		{tlsByProxy, tlsByBridge, "yes", tlsByBridge.console, false},
		{tlsByBridge, tlsByProxy, "true", tlsByProxy.console, false},
		{tlsByBridge, tlsByProxy, "false", tlsByProxy.console, false},
		{tlsByProxy, tlsByBridge, "true", tlsByProxy.console, true},
		{tlsByBridge, tlsByBridge, "true", tlsByProxy.console, true},
		{tlsByProxy, tlsByBridge, "false", tlsByBridge.console, true},
	} {
		name := "from " + tc.from.name + " to " + tc.to.name + ", " + tc.value
		if tc.unnamed {
			name += ", no console address"
		}
		t.Run(name, func(t *testing.T) {
			cfgDir := filepath.Join(t.TempDir(), "cfg")
			tc.from.install(t, cfgDir, ":443", "127.0.0.1:9000")
			if tc.unnamed {
				setConfigKey(t, cfgDir, "adminAddress", "")
			}
			t.Setenv("BRIDGE_DEPLOYMENT_ADMIN_TLS_TERMINATED_BY_PROXY", tc.value)

			code, out := forceRewrite(t, cfgDir, append([]string{"--skip-doctor"}, tc.to.flags...)...)
			defer logRunOnFailure(t, out)
			if code != 0 {
				t.Fatalf("the rewrite exited %d", code)
			}
			if err := os.Unsetenv("BRIDGE_DEPLOYMENT_ADMIN_TLS_TERMINATED_BY_PROXY"); err != nil {
				t.Fatal(err)
			}
			tc.to.requireSaved(t, cfgDir, ":443", tc.admin)
			if tc.unnamed {
				requireConsoleAddressLine(t, out, "")
				return
			}
			if tc.admin == "127.0.0.1:9000" {
				assertAddressKept(t, out, "adminAddress", tc.admin)
				requireConsoleAddressLine(t, out, "")
				return
			}
			requireConsoleAddressLine(t, out, consoleAddressLine(tc.admin, "9000"))
		})
	}
}

// TestARunThatKeepsTheConfigKeepsTheConsolesAddress: answered no, a run whose
// flags hand the console's TLS to a proxy leaves the file as it is, byte for
// byte.
func TestARunThatKeepsTheConfigKeepsTheConsolesAddress(t *testing.T) {
	cfgDir := filepath.Join(t.TempDir(), "cfg")
	tlsByBridge.install(t, cfgDir, "0.0.0.0:8443", "0.0.0.0:9000")
	before := readConfigFile(t, cfgDir)

	code, out := interactiveInit(t, cfgDir, "n\n", append([]string{"--skip-doctor"}, tlsByProxy.flags...)...)
	defer logRunOnFailure(t, out)
	if code != 0 {
		t.Fatalf("the run exited %d", code)
	}
	if readConfigFile(t, cfgDir) != before {
		t.Error("the run changed the config it keeps")
	}
	requireConsoleAddressLine(t, out, "")
}

// TestALoopbackRewriteKeepsTheConsolesAddressWhateverTheProxyFlag: a loopback
// install rewritten as one, --admin-tls-proxy given and not used without
// --public, keeps its console's port, listed.
func TestALoopbackRewriteKeepsTheConsolesAddressWhateverTheProxyFlag(t *testing.T) {
	cfgDir, lib := filepath.Join(t.TempDir(), "cfg"), testLibrary(t)
	writeInstallConfig(t, cfgDir, lib, "127.0.0.1:8443", "127.0.0.1:9000")

	code, out := forceRewrite(t, cfgDir, "--skip-doctor", "--library", lib, "--admin-tls-proxy")
	defer logRunOnFailure(t, out)
	if code != 0 {
		t.Fatalf("the rewrite exited %d", code)
	}
	if cfg := loadInstallConfig(t, cfgDir); cfg.IsPublic() || cfg.ListenAddress != "127.0.0.1:8443" || cfg.AdminAddress != "127.0.0.1:9000" {
		t.Errorf("saved %s and %s, public %v, want the loopback install's 127.0.0.1:8443 and 127.0.0.1:9000",
			cfg.ListenAddress, cfg.AdminAddress, cfg.IsPublic())
	}
	assertAddressKept(t, out, "adminAddress", "127.0.0.1:9000")
	requireConsoleAddressLine(t, out, "")
}

// TestARewriteNeverPrintsTheConsolesOldAddress: the settings a rewrite replaces
// may be ones the bridge refuses, whose adminAddress can hold any text, so the
// line about the console's address gives its old port alone, where it names
// one the bridge could listen on, and that text is nowhere in the output.
func TestARewriteNeverPrintsTheConsolesOldAddress(t *testing.T) {
	const word, digits = "kestrel", "918273645"
	for _, tc := range []struct{ name, old, port string }{
		{"text with no port", word, ""},
		{"a name with a port", word + ":9000", "9000"},
		{"a port that is no number", "127.0.0.1:" + word, ""},
		{"a number past the last port", "127.0.0.1:" + digits, ""},
	} {
		for _, checks := range []struct {
			name  string
			flags []string
		}{{"with the preflight", nil}, {"without it", []string{"--skip-doctor"}}} {
			t.Run(tc.name+", "+checks.name, func(t *testing.T) {
				cfgDir := filepath.Join(t.TempDir(), "cfg")
				api := freeLoopbackPort(t)
				console := loopbackAddr(freeLoopbackPortOtherThan(t, api))
				tlsByProxy.defaultAt(t, console)
				tlsByBridge.install(t, cfgDir, loopbackAddr(api), tc.old)

				code, out := forceRewrite(t, cfgDir, slices.Concat(checks.flags, tlsByProxy.flags)...)
				defer logRunOnFailure(t, out)
				if code != 0 {
					t.Fatalf("the rewrite exited %d", code)
				}
				tlsByProxy.requireSaved(t, cfgDir, loopbackAddr(api), console)
				requireConsoleAddressLine(t, out, consoleAddressLine(console, tc.port))
				for _, text := range []string{word, digits} {
					if strings.Contains(out, text) {
						t.Errorf("the run prints %q, the text of the old address", text)
					}
				}
			})
		}
	}
}

// TestThePreflightAsksForTheConsolesNewAddress: with the preflight on, a
// rewrite that hands the console's TLS to a proxy is refused over the port it
// gives the console, the install left as it was, and not over the port the
// console leaves. Where the host alone changes, the port is one the preflight
// grades, and not the second port pass, which grades changed ports; that one
// is asked for on the new address, which port_held_elsewhere_linux_test.go
// shows where the two answer apart.
func TestThePreflightAsksForTheConsolesNewAddress(t *testing.T) {
	held := func(t *testing.T) int { return holdLoopback(t).ln.Addr().(*net.TCPAddr).Port }
	for _, tc := range []struct {
		name string
		// ports are the port the console leaves and the one it gets.
		ports   func(t *testing.T) (old, now int)
		refused bool
	}{
		{"the new port held", func(t *testing.T) (int, int) {
			now := held(t)
			return freeLoopbackPortOtherThan(t, now), now
		}, true},
		{"the old port held", func(t *testing.T) (int, int) {
			old := held(t)
			return old, freeLoopbackPortOtherThan(t, old)
		}, false},
		{"one port, held", func(t *testing.T) (int, int) {
			port := held(t)
			return port, port
		}, true},
		{"one port, free", func(t *testing.T) (int, int) {
			port := freeLoopbackPort(t)
			return port, port
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfgDir := filepath.Join(t.TempDir(), "cfg")
			old, now := tc.ports(t)
			api := loopbackAddr(freeLoopbackPortOtherThan(t, old, now))
			tlsByProxy.defaultAt(t, loopbackAddr(now))
			tlsByBridge.install(t, cfgDir, api, "0.0.0.0:"+strconv.Itoa(old))
			before := readInstall(t, cfgDir)

			code, out := forceRewrite(t, cfgDir, tlsByProxy.flags...)
			defer logRunOnFailure(t, out)
			if !tc.refused {
				if code != 0 {
					t.Fatalf("the rewrite exited %d, and nothing holds the console's new address %s", code, loopbackAddr(now))
				}
				tlsByProxy.requireSaved(t, cfgDir, api, loopbackAddr(now))
				return
			}
			if code != 1 {
				t.Errorf("the rewrite exited %d while another program holds %s, the console's new address", code, loopbackAddr(now))
			}
			assertPortFailed(t, out, "port-admin", now)
			assertInstallUnchanged(t, before, readInstall(t, cfgDir))
			if old == now && !strings.Contains(out, portsThisInitWrites()) {
				t.Errorf("the refusal does not say the port is one this init would write: no %q", portsThisInitWrites())
			}
		})
	}
}

// TestAConsoleThatWouldGetTheAPIsPortRefusesTheRewrite: the API's address is
// kept, so the console's default can land on its port. The run ends before its
// preflight, with --skip-doctor too, and whatever the two hosts are, since the
// run chose the console's and not the operator: the port named, both address
// flags, and the install as it was. Naming both goes through
// (TestAnAddressFlagStillWinsWhereTheConsolesTLSChanges).
func TestAConsoleThatWouldGetTheAPIsPortRefusesTheRewrite(t *testing.T) {
	for _, tc := range []struct {
		name string
		// api is the install's listenAddress, on 7789, or "" for a port of the
		// test's own, which the preflight may ask for.
		api   string
		flags []string
		// unnamed leaves the console's address out of the install's file.
		unnamed bool
	}{
		{"with the preflight", "", nil, false},
		{"without it", ":7789", []string{"--skip-doctor"}, false},
		{"the API on one address", "192.0.2.10:7789", []string{"--skip-doctor"}, false},
		{"a file that names no console address", ":7789", []string{"--skip-doctor"}, true},
	} {
		for _, asked := range rewritesAsked {
			t.Run(tc.name+", "+asked.name, func(t *testing.T) {
				cfgDir, api, port := filepath.Join(t.TempDir(), "cfg"), tc.api, 7789
				if api == "" {
					port = freeLoopbackPort(t)
					api = loopbackAddr(port)
					tlsByProxy.defaultAt(t, api)
				}
				tlsByBridge.install(t, cfgDir, api, "0.0.0.0:"+strconv.Itoa(freeLoopbackPortOtherThan(t, port)))
				if tc.unnamed {
					setConfigKey(t, cfgDir, "adminAddress", "")
				}
				before := readInstall(t, cfgDir)

				code, out := asked.run(t, cfgDir, slices.Concat(tc.flags, tlsByProxy.flags)...)
				defer logRunOnFailure(t, out)
				if code != 1 {
					t.Errorf("the rewrite exited %d, want 1: its console would get port %d, the API's", code, port)
				}
				for _, want := range []string{"port " + strconv.Itoa(port), "--listen-address", "--admin-address", configNotChanged} {
					if !strings.Contains(out, want) {
						t.Errorf("the refusal does not say %q", want)
					}
				}
				if checks := reportNames(out); len(checks) != 0 {
					t.Errorf("the run printed its preflight's %v before it refused", checks)
				}
				assertInstallUnchanged(t, before, readInstall(t, cfgDir))
			})
		}
	}
}
