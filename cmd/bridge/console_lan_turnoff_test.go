package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/admin"
	"github.com/acoseac/1-bit-bridge/internal/consolelan"
	"github.com/acoseac/1-bit-bridge/internal/packaging"
)

// The one way to close the console's home-network socket
// (consolelan.TurnOff): the bridge.yaml files it names for a service started
// without --config, held to configSearchPaths, and both doctors' console-lan
// line, which carries it on every run whatever was asked or answered.

// turnOffPlace is a bridge.yaml the turn-off text names for a service started
// without --config: its spelling as the text writes it, the variable whose
// value it starts with ("" where it starts with the working directory or the
// home), and the variable the text says it applies only where unset or empty
// ("" for none).
type turnOffPlace struct {
	spelling, needs, unless string
}

// turnOffPlaceRe finds a place the text spells as a path, from the working
// directory, the home or a variable to the file's name, and the condition the
// text gives it.
var turnOffPlaceRe = regexp.MustCompile(`(?:\./|~/|\$[A-Z_]+/|%[A-Z_]+%\\)[^,;:"]*?bridge\.yaml(?: where its ([A-Z_]+) is unset or empty)?`)

// turnOffVariableRe is the variable a place's spelling starts with.
var turnOffVariableRe = regexp.MustCompile(`^(?:\$([A-Z_]+)/|%([A-Z_]+)%\\)`)

// turnOffPlaces are the places text names, in its order.
func turnOffPlaces(text string) []turnOffPlace {
	var out []turnOffPlace
	for _, m := range turnOffPlaceRe.FindAllStringSubmatch(text, -1) {
		p := turnOffPlace{spelling: strings.TrimSuffix(m[0], " where its "+m[1]+" is unset or empty"), unless: m[1]}
		if v := turnOffVariableRe.FindStringSubmatch(p.spelling); v != nil {
			p.needs = v[1] + v[2]
		}
		out = append(out, p)
	}
	return out
}

// applies reports whether the text says p applies in this environment.
func (p turnOffPlace) applies() bool {
	return (p.needs == "" || os.Getenv(p.needs) != "") && (p.unless == "" || os.Getenv(p.unless) == "")
}

// expand is p's file in this environment, with ./ the working directory cwd.
func (p turnOffPlace) expand(t *testing.T, cwd string) string {
	t.Helper()
	base, rest := "", p.spelling
	switch {
	case strings.HasPrefix(rest, "./"):
		base, rest = cwd, rest[2:]
	case strings.HasPrefix(rest, "~/"):
		home, err := os.UserHomeDir()
		if err != nil {
			t.Fatal(err)
		}
		base, rest = home, rest[2:]
	default:
		base, rest = os.Getenv(p.needs), rest[strings.IndexAny(rest, `/\`)+1:]
	}
	return filepath.Join(base, filepath.FromSlash(strings.ReplaceAll(rest, `\`, "/")))
}

// turnOffFilesHere is each place text names that applies in this
// environment, expanded with ./ the working directory, in the text's order.
func turnOffFilesHere(t *testing.T, text string) []string {
	t.Helper()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, p := range turnOffPlaces(text) {
		if p.applies() {
			out = append(out, p.expand(t, cwd))
		}
	}
	return out
}

// setOrUnset sets name to a directory of the test's own, or unsets it, for the
// rest of the test.
func setOrUnset(t *testing.T, name string, set bool) {
	t.Helper()
	t.Setenv(name, t.TempDir())
	if !set {
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
}

// TestTheTurnOffTextNamesTheConfigSearchPaths: the places TurnOff names for a
// service started without --config, each taken where the text says it
// applies and expanded in that environment, are the files
// configSearchPaths("") lists there, in its order, over
// packaging.DefaultConfigDir's own branches: in a working directory of the
// case's own, with a home of its own (USERPROFILE too), and XDG_CONFIG_HOME
// and LOCALAPPDATA each set and unset. Every place the text names applies in
// one environment at least.
func TestTheTurnOffTextNamesTheConfigSearchPaths(t *testing.T) {
	prev := defaultConfigDirFn
	defaultConfigDirFn = packaging.DefaultConfigDir
	t.Cleanup(func() { defaultConfigDirFn = prev })
	places := turnOffPlaces(consolelan.TurnOff())
	if len(places) < 2 {
		t.Fatalf("TurnOff names %d places: %q", len(places), consolelan.TurnOff())
	}
	taken := map[string]bool{}
	for _, xdg := range []bool{true, false} {
		for _, local := range []bool{true, false} {
			t.Run(fmt.Sprintf("XDG_CONFIG_HOME set %v, LOCALAPPDATA set %v", xdg, local), func(t *testing.T) {
				home := t.TempDir()
				t.Setenv("HOME", home)
				t.Setenv("USERPROFILE", home)
				setOrUnset(t, "XDG_CONFIG_HOME", xdg)
				setOrUnset(t, "LOCALAPPDATA", local)
				t.Chdir(t.TempDir())
				got := turnOffFilesHere(t, consolelan.TurnOff())
				var want []string
				for _, p := range configSearchPaths("") {
					abs, err := filepath.Abs(p)
					if err != nil {
						t.Fatal(err)
					}
					want = append(want, abs)
				}
				if !slices.Equal(got, want) {
					t.Errorf("TurnOff's places here are %q, configSearchPaths(\"\") lists %q", got, want)
				}
				for _, p := range places {
					if p.applies() {
						taken[p.spelling] = true
					}
				}
			})
		}
	}
	for _, p := range places {
		if !taken[p.spelling] {
			t.Errorf("no environment takes the place %q TurnOff names", p.spelling)
		}
	}
}

// TestResolveConfigPathPicksEachSearchPathInItsOrder: with only one of the
// files configSearchPaths("") lists there, resolveConfigPath("") picks it,
// each in turn; with every one there, the first; with none, none.
func TestResolveConfigPathPicksEachSearchPathInItsOrder(t *testing.T) {
	isolateConfigEnv(t)
	paths := configSearchPaths("")
	if len(paths) < 2 {
		t.Fatalf("configSearchPaths(\"\") lists %q", paths)
	}
	put := func(p string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("libraryName: here\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for i, p := range paths {
		put(p)
		if got, ok := resolveConfigPath(""); !ok || got != p {
			t.Errorf("with search path %d, %s, alone there, resolveConfigPath picked %q (found %v)", i, p, got, ok)
		}
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	if got, ok := resolveConfigPath(""); ok {
		t.Errorf("with no search path there, resolveConfigPath found %q", got)
	}
	for _, p := range paths {
		put(p)
	}
	if got, ok := resolveConfigPath(""); !ok || got != paths[0] {
		t.Errorf("with every search path there, resolveConfigPath picked %q (found %v), want %q", got, ok, paths[0])
	}
}

// lanWay is what every console-lan line carries.
func lanWay() string { return consolelan.TurnOff() + " " + consolelan.RollbackWords }

// lanUnreported is console-lan's facts where nothing on the admin port
// bridge doctor's config names said where the console answers.
func lanUnreported(port string) string {
	return "nothing on port " + port + ", the admin port this doctor's config names, said where the console answers"
}

// lanOffFact is console-lan's facts for a running bridge that reports its
// home-network socket off.
const lanOffFact = "the console's home-network socket is off; the running bridge keeps what it took at its start until it restarts"

// lanDoctorReports runs bridge doctor over cfg, printed and as JSON, and
// answers the printed report and the JSON checks by name.
func lanDoctorReports(t *testing.T, cfg string) (string, map[string]jsonDoctorCheck) {
	t.Helper()
	var printed, out, errOut strings.Builder
	run(context.Background(), []string{"doctor", "--config", cfg}, &printed, &errOut)
	run(context.Background(), []string{"doctor", "--json", "--config", cfg}, &out, &errOut)
	var rep struct {
		Checks []jsonDoctorCheck `json:"checks"`
	}
	if err := json.Unmarshal([]byte(out.String()), &rep); err != nil {
		t.Fatalf("doctor --json: %v\n%s\n%s", err, out.String(), errOut.String())
	}
	checks := map[string]jsonDoctorCheck{}
	for _, c := range rep.Checks {
		checks[c.Name] = c
	}
	return printed.String(), checks
}

// consoleDoctorChecks is the console's own doctor's report through s's
// loopback socket, its checks by name, its request on lanWaitContext as
// lanServe.console's is.
func consoleDoctorChecks(t *testing.T, s *lanServe) map[string]jsonDoctorCheck {
	t.Helper()
	ctx, cancel := lanWaitContext(s, serveGiveUpTime(t))
	defer cancel()
	var resp struct {
		Report struct {
			Checks []jsonDoctorCheck `json:"checks"`
		} `json:"report"`
	}
	if err := fetchAdminJSON(ctx, s.admin, "/api/doctor", &resp); err != nil {
		t.Fatal(err)
	}
	checks := map[string]jsonDoctorCheck{}
	for _, c := range resp.Report.Checks {
		checks[c.Name] = c
	}
	return checks
}

// requireLANLine fails the test unless checks carry console-lan with status,
// its summary first saying says; an ok line saying the way in its summary, and
// a warn line in its hint. Where printed is not "", the printed report's own
// console-lan row says it too: an ok row ends with the summary, and under a
// warn row its hint carries the way.
func requireLANLine(t *testing.T, printed string, checks map[string]jsonDoctorCheck, status, says string) {
	t.Helper()
	c, ok := checks["console-lan"]
	if !ok {
		t.Fatalf("the report has no console-lan line: %+v", checks)
	}
	switch {
	case c.Status != status || !strings.HasPrefix(c.Summary, says):
		t.Errorf("console-lan is %s %q, want %s saying %q first", c.Status, c.Summary, status, says)
	case status == "ok" && c.Summary != says+". "+lanWay():
		t.Errorf("console-lan's summary is %q, want %q and then the way", c.Summary, says)
	case status == "warn" && !strings.Contains(c.Hint, lanWay()):
		t.Errorf("console-lan's hint is %q, want the way in it", c.Hint)
	}
	if printed == "" {
		return
	}
	lines := strings.Split(printed, "\n")
	row := reportRow(lines, "console-lan")
	if row < 0 {
		t.Fatalf("the printed report has no console-lan row:\n%s", printed)
	}
	if status == "ok" && !strings.HasSuffix(strings.TrimSpace(stripANSI(lines[row])), says+". "+lanWay()) {
		t.Errorf("the printed console-lan row is %q, want it to end with %q and the way", lines[row], says)
	}
	if status == "warn" && !strings.Contains(reportHint(printed, "console-lan"), lanWay()) {
		t.Errorf("under the printed console-lan row the hint is %q, want the way in it", reportHint(printed, "console-lan"))
	}
}

// closedLoopbackAddr is a loopback address with a port nothing listens on.
func closedLoopbackAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

// unloadable is a line that makes a config's load fail, holding nothing of
// the console's posture: a whole-number setting given a fraction.
const unloadable = "scanIntervalSec: 2.5\n"

// TestBridgeDoctorGivesTheWayOverAConfigThatDoesNotLoad: beside a serving
// bridge whose home-network socket listens from its environment, bridge
// doctor over a bridge.yaml that holds no key and does not load fails
// config-file, and prints console-lan all the same, the running bridge not
// asked, with the way in its summary, printed and in its JSON.
func TestBridgeDoctorGivesTheWayOverAConfigThatDoesNotLoad(t *testing.T) {
	t.Setenv("BRIDGE_ADMIN_LAN_ADDRESS", serveLANAddr)
	adminLn := holdAdmin(t)
	cfg := writeConsoleLANConfig(t, t.TempDir(), adminLn.Addr().String(), "")
	s := startLANServe(t, cfg, adminLn, newServeBox(serveLANAddr+"/24"))
	defer s.stop(t)
	waitLANState(t, s, "listening", lanListening)
	appendToConfig(t, filepath.Dir(cfg), unloadable)
	printed, checks := lanDoctorReports(t, cfg)
	if c := checks["config-file"]; c.Status != "fail" {
		t.Fatalf("precondition: config-file is %+v, want the load's failure", c)
	}
	requireLANLine(t, printed, checks, "ok", "the running bridge was not asked where its console answers")
}

// TestBothDoctorsGiveTheWayBesideACandidateThatHoldsTheKey: a serve started
// without --config from a ./bridge.yaml that holds no key, while the
// platform's bridge.yaml holds one, has no home-network socket, and its
// console's doctor prints console-lan with the way; and bridge doctor over a
// bridge.yaml that holds no key, beside a ./bridge.yaml that holds one in its
// working directory and no bridge answering, prints it too.
func TestBothDoctorsGiveTheWayBesideACandidateThatHoldsTheKey(t *testing.T) {
	t.Setenv("BRIDGE_ADMIN_LAN_ADDRESS", "")
	key := "adminLANAddress: \"" + serveLANAddr + "\"\n"
	t.Run("the console's doctor", func(t *testing.T) {
		cwd, platform := isolateConfigEnv(t)
		adminLn := holdAdmin(t)
		writeConsoleLANConfig(t, cwd, adminLn.Addr().String(), "")
		writeConsoleLANConfig(t, platform, adminLn.Addr().String(), key)
		s := startLANServe(t, "", adminLn, newServeBox(serveLANAddr+"/24"))
		defer s.stop(t)
		if st := firstLANState(t, s); st.State != consolelan.StateOff {
			t.Fatalf("precondition: the start's socket is %+v, want off", st)
		}
		requireLANLine(t, "", consoleDoctorChecks(t, s), "ok", lanOffFact)
	})
	t.Run("bridge doctor", func(t *testing.T) {
		cwd, _ := isolateConfigEnv(t)
		writeConsoleLANConfig(t, cwd, "127.0.0.1:7789", key)
		admin := closedLoopbackAddr(t)
		named := writeConsoleLANConfig(t, t.TempDir(), admin, "")
		_, port, _ := net.SplitHostPort(admin)
		printed, checks := lanDoctorReports(t, named)
		requireLANLine(t, printed, checks, "ok", lanUnreported(port))
	})
}

// TestTheConsolesDoctorGivesTheWayWhateverItsOwnLoadSets: for a serve whose
// home-network socket listens, and one whose socket waits with its port taken,
// each over a bridge.yaml that does not load, the console's doctor fails
// config-file and gives console-lan as a warn: its summary begins with that
// socket's state at the serve's own admin port and names the default port
// 7789 only where that is the admin port, and its hint carries the way.
func TestTheConsolesDoctorGivesTheWayWhateverItsOwnLoadSets(t *testing.T) {
	t.Setenv("BRIDGE_ADMIN_LAN_ADDRESS", "")
	for _, row := range []struct {
		name  string
		taken bool
	}{{"listening", false}, {"waiting, its port taken", true}} {
		t.Run(row.name, func(t *testing.T) {
			adminLn := holdAdmin(t)
			port := lanPortOf(t, adminLn)
			cfg := writeConsoleLANConfig(t, t.TempDir(), adminLn.Addr().String(), "adminLANAddress: \""+serveLANAddr+"\"\n")
			box := newServeBox(serveLANAddr + "/24")
			says := "the console answers on the home network at http://" + serveLANAddr + ":" + port
			if row.taken {
				box.bindErr = syscall.EADDRINUSE
				says = "the console answers on this machine only: port " + port + " is taken on " + serveLANAddr
			}
			s := startLANServe(t, cfg, adminLn, box)
			defer s.stop(t)
			if row.taken {
				waitLANState(t, s, "waiting, its port taken", lanWaitingFor(consolelan.ReasonPortInUse))
			} else {
				waitLANState(t, s, "listening", lanListening)
			}
			appendToConfig(t, filepath.Dir(cfg), unloadable)
			checks := consoleDoctorChecks(t, s)
			if c := checks["config-file"]; c.Status != "fail" {
				t.Fatalf("precondition: config-file is %+v, want the load's failure", c)
			}
			requireLANLine(t, "", checks, "warn", says)
			if port != "7789" && strings.Contains(checks["console-lan"].Summary, "7789") {
				t.Errorf("console-lan names the default port: %q", checks["console-lan"].Summary)
			}
		})
	}
}

// TestTheBannerGivesTheWayForASocketThatListensOrWaits: for a first attempt
// that left the socket listening or waiting, whatever its source and the
// file's key at the start, the banner's lines after the state are TurnOff and
// RollbackWords; for one that left it off, the key at the start or not, it
// writes nothing.
func TestTheBannerGivesTheWayForASocketThatListensOrWaits(t *testing.T) {
	tail := "Home network: " + consolelan.TurnOff() + "\nHome network: " + consolelan.RollbackWords + "\n"
	for _, c := range []struct {
		name string
		st   admin.ConsoleLANState
		want string
	}{
		{"listening from the variable, no key", admin.ConsoleLANState{State: admin.ConsoleLANListening, URL: "http://" + serveLANAddr + ":7789",
			Source: consolelan.SourceEnvironment, FileKeyAtBoot: consolelan.FileKeyAbsent},
			"Home network: http://" + serveLANAddr + ":7789/ (no password: anyone on your network can use it), " +
				"set by BRIDGE_ADMIN_LAN_ADDRESS in the bridge's environment\n" + tail},
		{"waiting over a key in the file", admin.ConsoleLANState{State: admin.ConsoleLANWaiting, Reason: consolelan.ReasonAddressNotOnBox,
			Address: serveLANAddr, Source: consolelan.SourceFile, FileKeyAtBoot: consolelan.FileKeyAddress},
			"Home network: not open yet: " + serveLANAddr + " is not on this box; tried again every 5 s\n" + tail},
		{"off with an empty key", admin.ConsoleLANState{State: admin.ConsoleLANOff, FileKeyAtBoot: consolelan.FileKeyEmpty}, ""},
		{"off with no key", admin.ConsoleLANState{State: admin.ConsoleLANOff, FileKeyAtBoot: consolelan.FileKeyAbsent}, ""},
	} {
		var out strings.Builder
		consoleLANBanner(&out, c.st, 7789)
		if out.String() != c.want {
			t.Errorf("%s: the banner wrote\n%q\nwant\n%q", c.name, out.String(), c.want)
		}
	}
}

// TestThePrintedReportCarriesTheWayForEveryAnswer: bridge doctor's printed
// report and its JSON carry console-lan with the way in its summary over a
// config that does not load, the running bridge not asked; with nothing on
// its admin port; with a 404 there; with an answer that holds no lan report;
// and with a report of a state and a source this doctor does not know.
func TestThePrintedReportCarriesTheWayForEveryAnswer(t *testing.T) {
	t.Setenv("BRIDGE_ADMIN_LAN_ADDRESS", "")
	for _, row := range []struct {
		name   string
		answer http.HandlerFunc
		says   func(port string) string
		broken bool
	}{
		{name: "a config that does not load", broken: true,
			says: func(string) string { return "the running bridge was not asked where its console answers" }},
		{name: "nothing on the admin port", says: lanUnreported},
		{name: "a 404", answer: http.NotFound, says: lanUnreported},
		{name: "an answer with no lan report", answer: func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("{}")) },
			says: lanUnreported},
		{name: "an answer that is no report", answer: func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "not a bridge", http.StatusInternalServerError)
		}, says: lanUnreported},
		{name: "a state and a source this doctor does not know",
			answer: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"lan":{"state":"sideways","source":"elsewhere","reason":"","fileKeyAtBoot":"absent"}}`))
			},
			says: func(string) string {
				return "the console's home-network socket is in a state this doctor does not know"
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			admin := closedLoopbackAddr(t)
			if row.answer != nil {
				srv := httptest.NewServer(row.answer)
				t.Cleanup(srv.Close)
				admin = srv.Listener.Addr().String()
			}
			cfg := writeConsoleLANConfig(t, t.TempDir(), admin, "")
			if row.broken {
				appendToConfig(t, filepath.Dir(cfg), unloadable)
			}
			_, port, _ := net.SplitHostPort(admin)
			printed, checks := lanDoctorReports(t, cfg)
			requireLANLine(t, printed, checks, "ok", row.says(port))
		})
	}
}
