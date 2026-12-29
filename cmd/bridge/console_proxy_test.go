package main

import (
	"context"
	"net"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/doctor"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

// The notice for a public bridge whose console is there for a proxy to put
// HTTPS in front of, at an address other machines may reach (backlog B1875):
// bridge init, bridge serve, bridge doctor and the console's doctor each say
// it once, in one set of words, from the settings alone. It is a warning
// everywhere, and holds nothing back.

// consoleProxyWords is the notice, word for word.
const consoleProxyWords = "the console is set to answer plain HTTP at an address other machines may reach, " +
	"for a proxy to put HTTPS in front. If the proxy can reach 127.0.0.1 on this machine, use that as the host of " +
	"adminAddress (or of BRIDGE_ADMIN_ADDRESS, where it is set); otherwise let only the proxy reach the port"

// consoleProxyRow is the name of the doctors' line.
const consoleProxyRow = "console-proxy"

// consoleSettings are the settings of a console, each with whether the notice
// is said of it. Every port is 0, which no check binds.
var consoleSettings = []struct {
	name, admin, tls string
	said             bool
}{
	{"every interface", "0.0.0.0:0", tlsByProxy.settings, true},
	{"an empty host", ":0", tlsByProxy.settings, true},
	{"a private IPv4 address", "192.168.1.20:0", tlsByProxy.settings, true},
	{"an IPv6 address", "[fd00::20]:0", tlsByProxy.settings, true},
	{"a name", "console.internal:0", tlsByProxy.settings, true},
	{"localhost", "localhost:0", tlsByProxy.settings, false},
	{"another loopback IPv4 address", "127.0.0.2:0", tlsByProxy.settings, false},
	{"the loopback IPv6 address", "[::1]:0", tlsByProxy.settings, false},
	{"the bridge's own TLS", "0.0.0.0:0", tlsByBridge.settings, false},
	{"loopback mode", "127.0.0.1:0", "deployment:\n    adminTLSTerminatedByProxy: true\n", false},
}

// writeConsoleSettings writes an install in a folder of its own, its console
// on admin and tls among its settings, and returns the folder and the library.
func writeConsoleSettings(t *testing.T, admin, tls string) (dir, lib string) {
	t.Helper()
	dir = t.TempDir()
	lib = filepath.Join(dir, "Music")
	writeLayoutConfig(t, filepath.Join(dir, "bridge.yaml"), filepath.Join(dir, "data"), []string{lib}, tls)
	setConfigKey(t, dir, "adminAddress", "adminAddress: \""+admin+"\"")
	return dir, lib
}

// requireInitNotice runs bridge init with args, its preflight on and then
// skipped, and requires each run to go through and to say the notice once, as
// one line of stderr, or not at all; and the preflight to carry no line of it.
func requireInitNotice(t *testing.T, said bool, args ...string) {
	t.Helper()
	want := 0
	if said {
		want = 1
	}
	for _, skipped := range []bool{false, true} {
		if skipped {
			args = append(args, "--skip-doctor")
		}
		code, stdout, stderr := initLayoutRun(t, args...)
		if code != 0 {
			t.Fatalf("init, its preflight skipped %v, exited %d:\n%s\n%s", skipped, code, stdout, stderr)
		}
		if exact, any := strings.Count(stderr, "warning: "+consoleProxyWords+".\n"), strings.Count(stdout+stderr, "plain HTTP"); exact != want || any != want {
			t.Errorf("init, its preflight skipped %v, says the notice %d times and speaks of plain HTTP %d times, want %d; stdout:\n%s\nstderr:\n%s",
				skipped, exact, any, want, stdout, stderr)
		}
		report := strings.Split(stdout, "\n")
		if graded := reportRow(report, "port-admin") >= 0; graded == skipped || reportRow(report, consoleProxyRow) >= 0 {
			t.Errorf("init, its preflight skipped %v, printed its preflight: %v, want no %s line in it:\n%s", skipped, graded, consoleProxyRow, stdout)
		}
	}
}

// TestInitSaysOnceThatItsConsoleIsForAProxy: a run that keeps a config says
// the notice of the console the config has, and a run that saves one, a first
// install or a rewrite, of the console it saved.
func TestInitSaysOnceThatItsConsoleIsForAProxy(t *testing.T) {
	for _, tc := range consoleSettings {
		t.Run("kept, "+tc.name, func(t *testing.T) {
			dir, lib := writeConsoleSettings(t, tc.admin, tc.tls)
			requireInitNotice(t, tc.said, "--dir", dir, "--library", lib)
		})
	}
	for _, tc := range []struct {
		admin string
		said  bool
	}{{"0.0.0.0:0", true}, {"127.0.0.1:0", false}} {
		t.Run("saved, "+tc.admin, func(t *testing.T) {
			// --force makes the second of the two runs a rewrite of the first's.
			requireInitNotice(t, tc.said, append([]string{"--force", "--dir", filepath.Join(t.TempDir(), "cfg"),
				"--listen-address", loopbackAddr(freeLoopbackPort(t)), "--admin-address", tc.admin}, tlsByProxy.flags...)...)
		})
	}
}

// requireServeNotice requires what serve logged to hold the notice once, at
// Warn, or not at all.
func requireServeNotice(t *testing.T, rec *loggingtest.Recorder, said bool) {
	t.Helper()
	var got, want []string
	for _, l := range rec.All() {
		if strings.Contains(l, "plain HTTP") {
			got = append(got, l)
		}
	}
	if said {
		want = []string{"WARN " + consoleProxyWords + " component=bridge"}
	}
	if !slices.Equal(got, want) {
		t.Errorf("serve logged %q of its console, want %q", got, want)
	}
}

// TestServeSaysOnceThatItsConsoleIsForAProxy: at its start, of the settings as
// they load, an adminAddress the environment sets in place of the file's
// included. Each serve here goes no further than an --addr it refuses, which
// comes after the notice.
func TestServeSaysOnceThatItsConsoleIsForAProxy(t *testing.T) {
	start := func(t *testing.T, admin, tls string, said bool) {
		t.Helper()
		dir, _ := writeConsoleSettings(t, admin, tls)
		rec := loggingtest.Record(t)
		_, stderr, code := runCapture(t, "serve", "--config", filepath.Join(dir, "bridge.yaml"), "--addr", "notaport")
		if code != 2 || !strings.Contains(stderr, "invalid --addr") {
			t.Fatalf("serve exited %d, not at its --addr refusal: %s", code, stderr)
		}
		requireServeNotice(t, rec, said)
	}
	for _, tc := range consoleSettings {
		t.Run(tc.name, func(t *testing.T) { start(t, tc.admin, tc.tls, tc.said) })
	}
	t.Run("every interface, by the environment", func(t *testing.T) {
		t.Setenv("BRIDGE_ADMIN_ADDRESS", "0.0.0.0:0")
		start(t, "127.0.0.1:0", tlsByProxy.settings, true)
	})
	t.Run("this machine, by the environment", func(t *testing.T) {
		t.Setenv("BRIDGE_ADMIN_ADDRESS", "127.0.0.1:0")
		start(t, "0.0.0.0:0", tlsByProxy.settings, false)
	})
}

// TestAServeThatRunsSaysOnceThatItsConsoleIsForAProxy: a serve that starts
// whole, its console answering plain HTTP on every interface, has said the
// notice once.
func TestAServeThatRunsSaysOnceThatItsConsoleIsForAProxy(t *testing.T) {
	lan := holdLoopback(t)
	console, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = console.Close() })
	cfgDir := filepath.Join(t.TempDir(), "cfg")
	args := []string{"--yes", "--no-service", "--skip-doctor", "--dir", cfgDir,
		"--listen-address", lan.addr, "--admin-address", console.Addr().String()}
	if code, out := runInit(t, append(args, tlsByProxy.flags...)...); code != 0 {
		t.Fatalf("the init exited %d:\n%s", code, out)
	}
	appendToConfig(t, cfgDir, "disableHttp3: true\noutput:\n  mpd: off\nenrich:\n  enabled: false\nupdate:\n  checkEnabled: false\n")

	rec := loggingtest.Record(t)
	// A public bridge prints no TLS fingerprint, which launchServe waits for.
	ctx, cancel := context.WithCancel(context.Background())
	stderr, done, exited := &safeBuffer{}, make(chan int, 1), make(chan struct{})
	go func() {
		defer close(exited)
		done <- runServe(ctx, serveOpts{configPath: filepath.Join(cfgDir, "bridge.yaml"), lanListener: lan.ln, adminListener: console,
			tailscaleCLI: noTailscaleCLI()}, &safeBuffer{}, stderr)
	}()
	drainServeOnCleanup(t, cancel, exited, done, stderr)
	waitForAdminReady(t, "127.0.0.1:"+strconv.Itoa(console.Addr().(*net.TCPAddr).Port), done, stderr)
	requireServeNotice(t, rec, true)
}

// bothReports are the lines of bridge doctor's report on the settings in dir,
// and of the console's doctor's, each as its own slice, which shows a line
// said twice where a map by name would not.
func bothReports(dir string) map[string][]doctor.Check {
	path := filepath.Join(dir, "bridge.yaml")
	var console []doctor.Check
	for _, c := range adminDoctorRunner(path, nil, nil)(context.Background()).Checks {
		console = append(console, doctor.Check{Name: c.Name, Status: doctor.Status(c.Status), Summary: c.Summary, Hint: c.Hint})
	}
	return map[string][]doctor.Check{
		"bridge doctor":        doctor.Run(context.Background(), buildDoctorDeps(path)).Checks,
		"the console's doctor": console,
	}
}

// TestBothDoctorsSayOnceThatTheConsoleIsForAProxy: one console-proxy line, a
// warn whose summary and hint are the notice's two sentences, in each report,
// and none where there is nothing to say, or for a managed bridge, whose
// reader has no shell to change the settings with.
func TestBothDoctorsSayOnceThatTheConsoleIsForAProxy(t *testing.T) {
	ask := func(t *testing.T, admin, tls string, said bool) {
		t.Helper()
		dir, _ := writeConsoleSettings(t, admin, tls)
		var want []doctor.Check
		if said {
			summary, hint, _ := strings.Cut(consoleProxyWords, ". ")
			want = []doctor.Check{{Name: consoleProxyRow, Status: doctor.Warn, Summary: summary, Hint: hint}}
		}
		for who, checks := range bothReports(dir) {
			var got []doctor.Check
			loaded := false
			for _, c := range checks {
				loaded = loaded || c.Name == "config-file" && c.Status == doctor.OK
				if c.Name == consoleProxyRow {
					got = append(got, c)
				}
			}
			if !loaded {
				t.Errorf("premise: %s did not load the settings: %+v", who, checks)
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s says %+v, want %+v", who, got, want)
			}
		}
	}
	for _, tc := range consoleSettings {
		t.Run(tc.name, func(t *testing.T) { ask(t, tc.admin, tc.tls, tc.said) })
	}
	t.Run("a managed bridge", func(t *testing.T) {
		managed := strings.Replace(tlsByProxy.settings, "autocert:", "    managedControls:\n        - restart\nautocert:", 1)
		ask(t, "0.0.0.0:0", managed, false)
	})
}

// TestTheConsoleProxyLineChangesNoAnswer: bridge doctor prints the line, its
// next step under it, and exits as it does with the console on 127.0.0.1, and
// the settings check an update runs before its swap passes.
func TestTheConsoleProxyLineChangesNoAnswer(t *testing.T) {
	report := func(admin string) (int, string, string) {
		dir, _ := writeConsoleSettings(t, admin, tlsByProxy.settings)
		path := filepath.Join(dir, "bridge.yaml")
		var out, errOut strings.Builder
		return doctorCmd([]string{"--config", path}, &out, &errOut), stripANSI(out.String()), path
	}
	usual, without, _ := report("127.0.0.1:0")
	code, printed, path := report("0.0.0.0:0")
	if code != usual {
		t.Errorf("bridge doctor exited %d, and %d with the console on 127.0.0.1", code, usual)
	}
	summary, hint, _ := strings.Cut(consoleProxyWords, ". ")
	if got := reportLine(printed, consoleProxyRow); got != printedLine(doctor.Warn, consoleProxyRow, summary) {
		t.Errorf("bridge doctor printed %q, want the %s line with %q", got, consoleProxyRow, summary)
	}
	if got := reportHint(printed, consoleProxyRow); got != hint {
		t.Errorf("bridge doctor printed %q under the line, want %q", got, hint)
	}
	if got := reportLine(without, consoleProxyRow); got != "" {
		t.Errorf("bridge doctor printed %q with the console on 127.0.0.1", got)
	}
	if code, stdout, stderr := runSettingsCheck(path); code != 0 || !strings.Contains(stdout, "config ok") {
		t.Errorf("the settings check exited %d, want 0 and config ok; stdout %q, stderr %q", code, stdout, stderr)
	}
}

// TestTheConsoleProxyNoticeIsAPublicBridgesAlone: no settings in loopback mode
// load with a console address other machines may reach, so settings made by
// hand show that the question asks for the mode too. Settings that did not
// load, which init can hand it, get no notice.
func TestTheConsoleProxyNoticeIsAPublicBridgesAlone(t *testing.T) {
	cfg := &config.Config{AdminAddress: "0.0.0.0:7789"}
	cfg.Deployment.AdminTLSTerminatedByProxy = true
	if plainConsoleBeyondLoopback(cfg) {
		t.Error("the notice is said of a bridge in loopback mode")
	}
	cfg.Deployment.Mode = string(config.DeploymentModePublic)
	if !plainConsoleBeyondLoopback(cfg) {
		t.Error("premise: the notice is not said of the same settings in public mode")
	}
	if plainConsoleBeyondLoopback(nil) {
		t.Error("the notice is said of settings that did not load")
	}
}
