package admin

import (
	"encoding/json"
	"errors"
	"html"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"reflect"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/consolelan"
)

// The Settings switch for the console on the home network (backlog B1106):
// offered to, and taken from, a loopback install's request on its own socket
// alone, an SSH tunnel to its port included; it writes adminLANAddress
// through the settings save, which a restart applies, and never rides Save's
// payload.

// The box's addresses these tests offer, both in the test network's prefix.
const (
	lanSwitchA = "192.168.77.20"
	lanSwitchB = "192.168.77.21"
)

// lanSwitchIface is an interface up and running, named and indexed as
// given, holding addrs (prefixes), with flags beside its own.
func lanSwitchIface(name string, index int, flags net.Flags, addrs ...string) consolelan.Interface {
	in := consolelan.Interface{Name: name, Index: index, Flags: net.FlagUp | net.FlagRunning | flags}
	for _, a := range addrs {
		in.Addrs = append(in.Addrs, netip.MustParsePrefix(a))
	}
	return in
}

// lanSwitchBox is a reading of a box whose one interface holds addrs.
func lanSwitchBox(addrs ...string) func() ([]consolelan.Interface, error) {
	in := lanSwitchIface("en-test", 7, net.FlagBroadcast|net.FlagMulticast, addrs...)
	return func() ([]consolelan.Interface, error) { return []consolelan.Interface{in}, nil }
}

// newLANSwitchServer is a loopback console whose file holds extra (an
// adminLANAddress line, or nothing) beside newTestServer's settings, loaded
// as serve's boot read loads it with BRIDGE_ADMIN_LAN_ADDRESS set to env ("",
// which sets nothing, for none), over the box read reads and, on Windows, a
// table that keeps the strong host model on each of its interfaces, as serve
// hands the console its own (F7).
func newLANSwitchServer(t *testing.T, env, extra string, read func() ([]consolelan.Interface, error)) (*Server, string) {
	t.Helper()
	t.Setenv("BRIDGE_ADMIN_LAN_ADDRESS", env)
	srv, _, cfgPath := newTestServer(t)
	srv.deps.ConsoleLANInterfaces, srv.deps.ConsoleLANHostTable = read, lanSwitchStrongTable(read)
	writePlayerConfig(t, srv, cfgPath, extra)
	return srv, cfgPath
}

// lanSwitchStrongTable is a Windows interface table of a row for each
// interface read lists, each keeping the strong host model.
func lanSwitchStrongTable(read func() ([]consolelan.Interface, error)) func(bool) (consolelan.Table, error) {
	return func(bool) (consolelan.Table, error) {
		ifs, err := read()
		var table consolelan.Table
		for _, in := range ifs {
			table = append(table, consolelan.Row{Index: in.Index})
		}
		return table, err
	}
}

// lanSwitchKey is the file's adminLANAddress key as its bytes hold it now.
func lanSwitchKey(t *testing.T, cfgPath string) config.LANKey {
	t.Helper()
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	k, err := config.LANKeyOf(raw)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// lanSwitchAnswer is what a settings PATCH answered: its status, the error
// code and message of a refusal, the switch's field in the report, and
// whether the answer asks for a restart.
type lanSwitchAnswer struct {
	code    int
	err     string
	message string
	field   fieldApply
	fields  applyReport
	restart bool
}

// lanSwitchPatch sends body as PATCH /api/settings on r's socket: through the
// loopback socket from 127.0.0.1 under host, where lan is nil, else through
// lan's home-network socket from a neighbour; origin, where not "", is the
// Origin a browser's fetch sends. It confirms the console's port the page
// shows now, as the page's switch does (lanSwitchPatchTo sends any other).
func lanSwitchPatch(t *testing.T, srv *Server, lan *lanPolicy, host, origin string, body any) lanSwitchAnswer {
	t.Helper()
	_, port, _ := net.SplitHostPort(srv.deps.CfgHolder.Load().AdminAddress)
	return lanSwitchPatchTo(t, srv, lan, host, origin, "/api/settings?consoleLANPort="+port, body)
}

// lanSwitchPatchTo is lanSwitchPatch to target, the path and its query.
func lanSwitchPatchTo(t *testing.T, srv *Server, lan *lanPolicy, host, origin, target string, body any) lanSwitchAnswer {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	var r *http.Request
	if lan != nil {
		r = lanRequest(lan, http.MethodPatch, target, testLANPeer, host, strings.NewReader(string(raw)))
	} else {
		r = loopbackRequest(http.MethodPatch, target, host, strings.NewReader(string(raw)))
	}
	r.Header.Set("Content-Type", "application/json")
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	rr := serveTo(srv, r)
	return lanSwitchRead(t, rr.Code, rr.Body.Bytes())
}

// lanSwitchRead reads a settings PATCH's answer, its status code and body.
func lanSwitchRead(t *testing.T, code int, body []byte) lanSwitchAnswer {
	t.Helper()
	got := lanSwitchAnswer{code: code}
	if code == http.StatusOK {
		var resp settingsPatchResponse
		if err := json.Unmarshal(body, &resp); err != nil {
			t.Fatalf("decode %q: %v", body, err)
		}
		got.fields, got.field, got.restart = resp.Fields, resp.Fields["adminLANAddress"], resp.RestartRequired
		return got
	}
	var refusal struct{ Error, Message string }
	_ = json.Unmarshal(body, &refusal)
	got.err, got.message = refusal.Error, refusal.Message
	if got.message == "" {
		got.message = string(body)
	}
	return got
}

// lanSwitchEdit replaces old with new in the config file, once, and loads it
// into the console's holder as serve's boot read would.
func lanSwitchEdit(t *testing.T, srv *Server, cfgPath, old, new string) {
	t.Helper()
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(raw), old); n != 1 {
		t.Fatalf("%q is in the config %d times:\n%s", old, n, raw)
	}
	if err := os.WriteFile(cfgPath, []byte(strings.Replace(string(raw), old, new, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	writePlayerConfig(t, srv, cfgPath, "")
}

// lanSwitchShown is the switch as GET /api/settings carries it, nil where
// the answer carries none.
type lanSwitchShown struct {
	Address string   `json:"address"`
	Choices []string `json:"choices"`
	Usable  bool     `json:"usable"`
	Port    string   `json:"port"`
	Status  string   `json:"status"`
}

// lanSwitchGet reads the switch from GET /api/settings on r's socket, as
// lanSwitchPatch sends.
func lanSwitchGet(t *testing.T, srv *Server, lan *lanPolicy, host string) *lanSwitchShown {
	t.Helper()
	var r *http.Request
	if lan != nil {
		r = lanRequest(lan, http.MethodGet, "/api/settings", testLANPeer, host, nil)
	} else {
		r = loopbackRequest(http.MethodGet, "/api/settings", host, nil)
	}
	rr := serveTo(srv, r)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/settings: %d %s", rr.Code, rr.Body)
	}
	var got struct {
		ConsoleLAN *lanSwitchShown `json:"consoleLAN"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	return got.ConsoleLAN
}

// TestTheSwitchIsOfferedOnlyOnALoopbackInstallsOwnSocket: the Settings page
// and GET /api/settings carry the switch for a request on a loopback
// install's own socket, an SSH tunnel's to the same port included, and for
// none on its home-network socket, in public mode (whose session is signed
// in), or where a control plane owns the setting.
func TestTheSwitchIsOfferedOnlyOnALoopbackInstallsOwnSocket(t *testing.T) {
	srv, _ := newLANSwitchServer(t, "", "", lanSwitchBox(lanSwitchA+"/24"))
	if got := lanSwitchGet(t, srv, nil, testConsoleHost); got == nil || !reflect.DeepEqual(got.Choices, []string{lanSwitchA}) || got.Port != "7789" {
		t.Errorf("GET /api/settings on the loopback socket: %+v", got)
	}
	if got := lanSwitchGet(t, srv, nil, "localhost:7789"); got == nil {
		t.Error("GET /api/settings through an SSH tunnel to the same port carries no switch")
	}
	if !strings.Contains(pageOn(t, srv, "/settings", false), `id="console-lan-on"`) {
		t.Error("the Settings page on the loopback socket offers no switch")
	}
	lan := testLANPolicy(t, testLANAddr, testLANNet, 7789, "")
	if got := lanSwitchGet(t, srv, lan, testLANHost); got != nil {
		t.Errorf("GET /api/settings on the home-network socket carries the switch: %+v", got)
	}
	if strings.Contains(pageOn(t, srv, "/settings", true), "console-lan-on") {
		t.Error("the Settings page on the home-network socket offers the switch")
	}

	pub, store, _ := newPublicTestServer(t, signInPassword)
	pub.deps.ConsoleLANInterfaces = lanSwitchBox(lanSwitchA + "/24")
	ts := httptest.NewServer(pub.Handler())
	defer ts.Close()
	session := signIn(t, store)
	for _, path := range []string{"/api/settings", "/settings"} {
		status, body := consoleRequest(t, ts, publicOrigin, http.MethodGet, path, session)
		if status != http.StatusOK || strings.Contains(body, "consoleLAN") || strings.Contains(body, "console-lan-on") {
			t.Errorf("public mode, %s: %d, the switch carried: %v", path, status, strings.Contains(body, "console-lan"))
		}
	}

	managed, _ := newLANSwitchServer(t, "", "deployment:\n  managedSettings: [adminLANAddress]\n", lanSwitchBox(lanSwitchA+"/24"))
	if got := lanSwitchGet(t, managed, nil, testConsoleHost); got != nil {
		t.Errorf("a managed setting's switch is offered: %+v", got)
	}
	if got := lanSwitchPatch(t, managed, nil, testConsoleHost, "", map[string]any{"adminLANAddress": lanSwitchA}); got.code != http.StatusForbidden || got.err != "managed-setting" {
		t.Errorf("a managed setting's save: %+v", got)
	}
}

// TestALoopbackWriteWithNoSessionOpensAndClosesTheConsoleInTheFile: the
// switch's save from the loopback socket, which carries no session, and
// through an SSH tunnel to the same port, writes the address into the file
// and the live config, reported restart; turned off, the key itself leaves
// the file; each save leaves every other setting as it was; and the save of
// a value already held is unchanged.
func TestALoopbackWriteWithNoSessionOpensAndClosesTheConsoleInTheFile(t *testing.T) {
	srv, cfgPath := newLANSwitchServer(t, "", "", lanSwitchBox(lanSwitchA+"/24", lanSwitchB+"/24"))
	before, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	got := lanSwitchPatch(t, srv, nil, testConsoleHost, "", map[string]any{"adminLANAddress": lanSwitchA})
	if got.code != http.StatusOK || got.field.Status != applyRestart || got.field.Reason != "" {
		t.Fatalf("on: %+v", got)
	}
	if k := lanSwitchKey(t, cfgPath); k.State != config.LANKeyAddress || k.Address != lanSwitchA {
		t.Fatalf("the file after on: %+v", k)
	}
	if live := srv.deps.CfgHolder.Load().AdminLANAddress; live != lanSwitchA {
		t.Errorf("the live config after on: %q", live)
	}
	if shown := lanSwitchGet(t, srv, nil, testConsoleHost); shown == nil || shown.Address != lanSwitchA {
		t.Errorf("the switch after on: %+v", shown)
	}
	got = lanSwitchPatch(t, srv, nil, "localhost:7789", "http://localhost:7789", map[string]any{"adminLANAddress": lanSwitchB})
	if got.code != http.StatusOK || got.field.Status != applyRestart {
		t.Fatalf("another address, through an SSH tunnel: %+v", got)
	}
	if k := lanSwitchKey(t, cfgPath); k.State != config.LANKeyAddress || k.Address != lanSwitchB {
		t.Fatalf("the file after another address: %+v", k)
	}
	if got := lanSwitchPatch(t, srv, nil, testConsoleHost, "", map[string]any{"adminLANAddress": lanSwitchB}); got.code != http.StatusOK || got.field.Status != applyUnchanged {
		t.Errorf("the address already held: %+v", got)
	}
	got = lanSwitchPatch(t, srv, nil, testConsoleHost, "http://127.0.0.1:7789", map[string]any{"adminLANAddress": ""})
	if got.code != http.StatusOK || got.field.Status != applyRestart {
		t.Fatalf("off: %+v", got)
	}
	if k := lanSwitchKey(t, cfgPath); k.InFile() {
		t.Fatalf("off left the key in the file: %+v", k)
	}
	after, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	before.AdminLANAddress, after.AdminLANAddress = "", ""
	if !reflect.DeepEqual(before, after) {
		t.Errorf("the round trip changed other settings:\nbefore %+v\nafter  %+v", before, after)
	}
}

// TestTheHomeNetworkSocketAndAPublicSessionCannotSwitchIt: the switch's save
// arriving on the home-network socket, a browser there sending the socket's
// own Origin, and a public console's signed-in session's are refused, 403,
// and leave the file's bytes as they were.
func TestTheHomeNetworkSocketAndAPublicSessionCannotSwitchIt(t *testing.T) {
	srv, cfgPath := newLANSwitchServer(t, "", "adminLANAddress: \""+lanSwitchA+"\"\n", lanSwitchBox(lanSwitchA+"/24"))
	before, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	lan := testLANPolicy(t, testLANAddr, testLANNet, 7789, "")
	for _, v := range []string{"", lanSwitchB} {
		got := lanSwitchPatch(t, srv, lan, testLANHost, "http://"+testLANHost, map[string]any{"adminLANAddress": v})
		if got.code != http.StatusForbidden || got.err != "console-lan-loopback-only" {
			t.Errorf("from the home-network socket, %q: %+v", v, got)
		}
	}
	if after, _ := os.ReadFile(cfgPath); string(after) != string(before) {
		t.Errorf("a save from the home-network socket changed the file:\n%s", after)
	}

	pub, store, _, _ := newPublicTestServerAt(t, signInPassword)
	pubPath := pub.deps.CfgPath
	pubBefore, err := os.ReadFile(pubPath)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(pub.Handler())
	defer ts.Close()
	req, err := http.NewRequest(http.MethodPatch, ts.URL+"/api/settings", strings.NewReader(`{"adminLANAddress":"`+lanSwitchA+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", publicOrigin)
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: signIn(t, store)})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if got := lanSwitchRead(t, resp.StatusCode, body); got.code != http.StatusForbidden || got.err != "console-lan-loopback-only" {
		t.Errorf("a public console's signed-in session: %+v", got)
	}
	if after, _ := os.ReadFile(pubPath); string(after) != string(pubBefore) {
		t.Errorf("a public session's save changed the file:\n%s", after)
	}
}

// TestTheSwitchRefusesWhatInitRefusesAndNamesNoValue: the switch's save
// takes only an address the switch offers, each of which init's check
// (config.ValidateConsoleLANAddress) takes: a public, loopback, unspecified,
// link-local, Tailscale, mapped or zoned address, a name, an address with a
// port or white space are refused, 400, the refusal naming the field and
// neither the value nor the address in it in any spelling, the file and the
// live config untouched; and beside an admin port of 0, written 0 or 00,
// every address is refused in the switch's sentence for it.
func TestTheSwitchRefusesWhatInitRefusesAndNamesNoValue(t *testing.T) {
	srv, cfgPath := newLANSwitchServer(t, "", "", lanSwitchBox(lanSwitchA+"/24"))
	before, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"8.8.8.8", "127.0.0.1", "0.0.0.0", "::", "169.254.10.20", "fe80::1%eth0",
		"100.64.0.7", "::ffff:192.168.77.20", "bridge.local", lanSwitchA + ":7789", "[fd12::20]", " " + lanSwitchA} {
		got := lanSwitchPatch(t, srv, nil, testConsoleHost, "", map[string]any{"adminLANAddress": v})
		named := ""
		for _, form := range lanSwitchValueForms(v) {
			if strings.Contains(got.message, form) {
				named = form
			}
		}
		if got.code != http.StatusBadRequest || got.err != "validate" || !strings.Contains(got.message, "adminLANAddress") || named != "" {
			t.Errorf("%q: %+v (names %q)", v, got, named)
		}
		if live := srv.deps.CfgHolder.Load().AdminLANAddress; live != "" {
			t.Errorf("%q: the refused save published %q", v, live)
		}
	}
	if after, _ := os.ReadFile(cfgPath); string(after) != string(before) {
		t.Errorf("a refused save changed the file:\n%s", after)
	}

	for _, admin := range []string{"127.0.0.1:0", "127.0.0.1:00"} {
		zero, zeroPath := newLANSwitchServer(t, "", "", lanSwitchBox(lanSwitchA+"/24"))
		lanSwitchEdit(t, zero, zeroPath, "adminAddress: 127.0.0.1:7789", "adminAddress: "+admin)
		if got := lanSwitchPatch(t, zero, nil, testConsoleHost, "", map[string]any{"adminLANAddress": lanSwitchA}); !lanSwitchUnavailable(got, lanWhyPortZero) {
			t.Errorf("beside the admin address %s: %+v", admin, got)
		}
		if live := zero.deps.CfgHolder.Load().AdminLANAddress; live != "" {
			t.Errorf("beside the admin address %s: the refused save published %q", admin, live)
		}
	}
}

// lanSwitchValueForms is each spelling of v a refusal must not name: v as
// sent, the host it names, and that host as an address, canonical and
// unmapped; the two unspecified addresses aside, which the refusal's own
// words name.
func lanSwitchValueForms(v string) []string {
	v = strings.TrimSpace(v)
	host := strings.Trim(v, "[]")
	if h, _, err := net.SplitHostPort(v); err == nil {
		host = h
	}
	forms := []string{v, host}
	if a, err := netip.ParseAddr(strings.Split(host, "%")[0]); err == nil {
		forms = append(forms, a.String(), a.Unmap().String())
	}
	var out []string
	for _, f := range forms {
		if f != "" && f != "0.0.0.0" && f != "::" {
			out = append(out, f)
		}
	}
	return out
}

// TestTheSwitchSaysWhenTheEnvironmentHoldsTheAddress: where
// BRIDGE_ADMIN_LAN_ADDRESS or BRIDGE_ADMIN_ADDRESS holds a value, which the
// next start reads over bridge.yaml, the switch is withdrawn, the page saying
// the one fixed sentence alone whatever the file holds (F4), and a save of it,
// on or off, is refused with that sentence, nothing written; a save of another
// setting still writes the file's own line back; and a variable set to the
// empty string sets nothing, as the loader reads it, so the switch is
// offered.
func TestTheSwitchSaysWhenTheEnvironmentHoldsTheAddress(t *testing.T) {
	for _, c := range []struct {
		name, variable, line string
		file                 config.LANKey
	}{
		{"the address alone", "BRIDGE_ADMIN_LAN_ADDRESS", "", config.LANKey{State: config.LANKeyAbsent}},
		{"the address over the file's", "BRIDGE_ADMIN_LAN_ADDRESS", "adminLANAddress: \"" + lanSwitchB + "\"\n",
			config.LANKey{State: config.LANKeyAddress, Address: lanSwitchB}},
		// Any console save writes no key for an empty value (B989's plan,
		// §2.5 item 6): the file keeps no address.
		{"the address over an empty line", "BRIDGE_ADMIN_LAN_ADDRESS", "adminLANAddress: \"\"\n", config.LANKey{State: config.LANKeyAbsent}},
		{"the admin address", "BRIDGE_ADMIN_ADDRESS", "adminLANAddress: \"" + lanSwitchB + "\"\n",
			config.LANKey{State: config.LANKeyAddress, Address: lanSwitchB}},
	} {
		t.Run(c.name, func(t *testing.T) {
			lan := ""
			if c.variable == "BRIDGE_ADMIN_LAN_ADDRESS" {
				lan = lanSwitchA
			} else {
				t.Setenv(c.variable, "127.0.0.1:7789")
			}
			srv, cfgPath := newLANSwitchServer(t, lan, c.line, lanSwitchBox(lanSwitchA+"/24", lanSwitchB+"/24"))
			if shown := lanSwitchGet(t, srv, nil, testConsoleHost); shown == nil || shown.Usable || shown.Status != lanWhyEnv {
				t.Errorf("the switch: %+v", shown)
			}
			lanSwitchPageHasNoSwitch(t, srv, lanWhyEnv)
			if got := lanSwitchPatch(t, srv, nil, testConsoleHost, "", map[string]any{"libraryName": "Renamed"}); got.code != http.StatusOK {
				t.Fatalf("another setting's save: %+v", got)
			}
			if k := lanSwitchKey(t, cfgPath); k != c.file {
				t.Errorf("another setting's save left the file's key %+v, want %+v", k, c.file)
			}
			before, err := os.ReadFile(cfgPath)
			if err != nil {
				t.Fatal(err)
			}
			for _, v := range []string{lanSwitchA, lanSwitchB, ""} {
				if got := lanSwitchPatch(t, srv, nil, testConsoleHost, "", map[string]any{"adminLANAddress": v}); !lanSwitchUnavailable(got, lanWhyEnv) {
					t.Errorf("a save of %q: %+v", v, got)
				}
			}
			if after, _ := os.ReadFile(cfgPath); string(after) != string(before) {
				t.Errorf("a refused save changed the file:\n%s", after)
			}
		})
	}
	t.Run("a variable set to the empty string", func(t *testing.T) {
		t.Setenv("BRIDGE_ADMIN_ADDRESS", "")
		srv, _ := newLANSwitchServer(t, "", "", lanSwitchBox(lanSwitchA+"/24"))
		if shown := lanSwitchGet(t, srv, nil, testConsoleHost); shown == nil || !shown.Usable || shown.Status == lanWhyEnv {
			t.Errorf("the switch: %+v", shown)
		}
		if got := lanSwitchPatch(t, srv, nil, testConsoleHost, "", map[string]any{"adminLANAddress": lanSwitchA}); got.code != http.StatusOK ||
			got.field.Status != applyRestart {
			t.Errorf("on: %+v", got)
		}
	})
}

// TestTheSwitchOffersTheBoxsOwnAddresses: the switch offers the addresses of
// the box the home-network socket could hold, as a list never null; none
// where the box holds none or cannot be read, the switch withdrawn there and
// its reason said alone, with no word of where the next start answers (F4);
// and an address the file holds that the box no
// longer offers is said as status and never offered as a choice, the switch
// still movable so it can be turned off, the choices behind a placeholder so
// that picking the only one there is a change.
func TestTheSwitchOffersTheBoxsOwnAddresses(t *testing.T) {
	unreadable := func() ([]consolelan.Interface, error) { return nil, errors.New("netlink refused") }
	for _, c := range []struct {
		name, line string
		read       func() ([]consolelan.Interface, error)
		want       lanSwitchShown
		page       []string
	}{
		{"none", "", lanSwitchBox("100.64.3.4/10", "169.254.3.4/16", "10.1.2.3/32"),
			lanSwitchShown{Choices: []string{}, Port: "7789"}, []string{lanWhyNone}},
		{"one", "", lanSwitchBox(lanSwitchA + "/24"),
			lanSwitchShown{Choices: []string{lanSwitchA}, Usable: true, Port: "7789"}, []string{"<option>" + lanSwitchA + "</option>"}},
		{"several", "", lanSwitchBox(lanSwitchA+"/24", "fd12::20/64", lanSwitchB+"/24"),
			lanSwitchShown{Choices: []string{lanSwitchA, "fd12::20", lanSwitchB}, Usable: true, Port: "7789"},
			[]string{"<option>" + lanSwitchB + "</option>"}},
		{"unreadable", "", unreadable,
			lanSwitchShown{Choices: []string{}, Port: "7789"}, []string{lanWhyUnread}},
		{"gone", "adminLANAddress: \"" + lanSwitchA + "\"\n", lanSwitchBox(lanSwitchB + "/24"),
			lanSwitchShown{Address: lanSwitchA, Choices: []string{lanSwitchB}, Usable: true, Port: "7789"},
			[]string{lanSwitchA + " is not one this box offers now", `data-port="7789" checked>`, `<option value="">Choose an address</option>`}},
		// The box unread says nothing of whether it holds the address, and
		// the switch can still be turned off.
		{"held, the box unreadable", "adminLANAddress: \"" + lanSwitchA + "\"\n", unreadable,
			lanSwitchShown{Address: lanSwitchA, Choices: []string{}, Usable: true, Port: "7789"},
			[]string{lanWhyUnread, `data-port="7789" checked>`}},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, _ := newLANSwitchServer(t, "", c.line, c.read)
			if c.name == "several" && !consoleLANHoldsIPv6Here() {
				c.want.Choices = []string{lanSwitchA, lanSwitchB}
			}
			got := lanSwitchGet(t, srv, nil, testConsoleHost)
			if got == nil {
				t.Fatal("no switch")
			}
			if !c.want.Usable && strings.Contains(got.Status, "on this machine only") {
				t.Errorf("the withdrawn switch says where the next start answers: %q", got.Status)
			}
			got.Status = ""
			if !reflect.DeepEqual(*got, c.want) {
				t.Errorf("the switch: %+v, want %+v", *got, c.want)
			}
			page := pageOn(t, srv, "/settings", false)
			text := html.UnescapeString(page)
			for _, want := range c.page {
				if !strings.Contains(page, want) && !strings.Contains(text, want) {
					t.Errorf("the page does not say %q", want)
				}
			}
			if offered := strings.Contains(page, `id="console-lan-on"`); offered != c.want.Usable {
				t.Errorf("the page offers the switch: %v, want %v (withdrawn where it cannot move)", offered, c.want.Usable)
			}
			if gone := strings.Contains(text, "is not one this box offers now"); gone != (c.name == "gone") {
				t.Errorf("the page says the address is not one the box offers: %v", gone)
			}
			if c.want.Address != "" && strings.Contains(page, ">"+lanSwitchA+"</option>") {
				t.Error("an address the box no longer offers is a choice")
			}
		})
	}
}

// consoleLANHoldsIPv6Here reports whether this platform holds an IPv6 home-
// network socket (consolelan.Decide): macOS does not.
func consoleLANHoldsIPv6Here() bool {
	_, err := consolelan.Decide(runtime.GOOS, true)
	return err == nil
}

// TestTheChoicesAreWhatTheSocketsReadingAdmits: an address the switch offers
// is one a reading of the box admits as the socket's (consoleLAN.read), on a
// platform that holds its family, and one the field's check takes: never an
// address held twice (on two interfaces, or twice on one), one on a tunnel
// or a loopback interface, one on an interface down, one with no network, a
// link-local, Tailscale or public one, nor an IPv6 unique local address on
// macOS; Windows with no table to judge by offers none. The list is never
// null, and where it is empty the reason says what dropped the addresses.
func TestTheChoicesAreWhatTheSocketsReadingAdmits(t *testing.T) {
	const bcast = net.FlagBroadcast | net.FlagMulticast
	eth := lanSwitchIface("eth0", 2, bcast, lanSwitchA+"/24", "fd12::20/64", "169.254.3.4/16", "100.80.1.2/10", "8.8.4.4/24")
	wlan := lanSwitchIface("wlan0", 3, bcast, "192.168.50.7/24", "10.0.0.9/8")
	twice := lanSwitchIface("eth1", 4, bcast, "10.0.0.9/8", "172.16.5.5/16", "172.16.5.5/16")
	tun := lanSwitchIface("tun0", 5, net.FlagPointToPoint, "10.8.0.2/24")
	lo := lanSwitchIface("lo", 1, net.FlagLoopback, "127.0.0.1/8", "10.9.9.9/24")
	down := consolelan.Interface{Name: "eth2", Index: 6, Flags: net.FlagUp | bcast, Addrs: []netip.Prefix{netip.MustParsePrefix("192.168.60.2/24")}}
	host := lanSwitchIface("eth3", 7, bcast, "192.168.70.2/32")
	ifs := []consolelan.Interface{eth, wlan, twice, tun, lo, down, host}
	for _, c := range []struct {
		goos string
		want []string
		why  string
	}{
		{"linux", []string{lanSwitchA, "fd12::20", "192.168.50.7"}, ""},
		{"windows", []string{}, lanWhyTable},
		{"darwin", []string{lanSwitchA, "192.168.50.7"}, ""},
		{"freebsd", []string{}, lanWhyPlatform},
	} {
		if got, why := consoleLANChoices(ifs, c.goos, "", nil); !reflect.DeepEqual(got, c.want) || why != c.why {
			t.Errorf("%s: %v (%q), want %v (%q)", c.goos, got, why, c.want, c.why)
		}
	}
	if got, why := consoleLANChoices(nil, "linux", "", nil); !reflect.DeepEqual(got, []string{}) || why != lanWhyNone {
		t.Errorf("no interfaces: %v (%q)", got, why)
	}
	ula := []consolelan.Interface{lanSwitchIface("en0", 2, bcast, "fd12::20/64")}
	if got, why := consoleLANChoices(ula, "darwin", "", nil); !reflect.DeepEqual(got, []string{}) || why != lanWhyPlatform {
		t.Errorf("a ULA alone on macOS: %v (%q)", got, why)
	}
}

// TestTheSwitchSaysWhatItOpensBeforeItOpens: the page says, before the
// switch is turned on, what it costs: that the next start tries to open the
// console on the home network, with no password and over plain HTTP, never
// that it answers there, since that start's bind can fail; the rollback the
// key costs; that a restart applies the switch and what an open page on the
// home network keeps until then; and, once saved, what runs until the
// restart.
func TestTheSwitchSaysWhatItOpensBeforeItOpens(t *testing.T) {
	srv, _ := newLANSwitchServer(t, "", "", lanSwitchBox(lanSwitchA+"/24"))
	page := html.UnescapeString(pageOn(t, srv, "/settings", false))
	for _, want := range []string{"the next start tries to open the console on the home network", "with no password and over plain HTTP",
		consolelan.RollbackWarning, `Open this console on the home network <span class="badge warn">restart</span>`,
		"when the bridge restarts", "a page open there keeps working until then"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page does not say %q", want)
		}
	}
	if strings.Contains(page, "then also answers") {
		t.Error("the page says the console answers on the home network at the next start, whose bind can fail")
	}
	if shown := lanSwitchGet(t, srv, nil, testConsoleHost); shown == nil || strings.Contains(shown.Status, "Until the bridge restarts") {
		t.Errorf("a switch in step with the running bridge says something runs until a restart: %+v", shown)
	}
	listeningState(t, srv, consolelan.SourceFile, config.LANKey{State: config.LANKeyAddress, Address: testLANAddr})
	shown := lanSwitchGet(t, srv, nil, testConsoleHost)
	if shown == nil || !strings.Contains(shown.Status, "Until the bridge restarts it also answers at http://"+testLANHost+".") ||
		!strings.Contains(shown.Status, "At its next start the console answers on this machine only.") {
		t.Fatalf("the running socket's address, the file's none: %+v", shown)
	}
	if !strings.Contains(html.UnescapeString(pageOn(t, srv, "/settings", false)), shown.Status) {
		t.Error("the page does not say what runs until the restart")
	}
}

// lanSwitchRun drives the switch as the Settings page ships it, under node:
// the switch's own elements as the page rendered them (lanSwitchPageState),
// wired by the shipped wireConsoleLANSwitch, each step a change a reader
// makes (a check of the switch, a pick of an address) or a Save from a tab
// rendered before (its payload the shipped buildSettingsPayload's over that
// tab's form, its switch as that tab drew it), each request sent through the
// console's API to the test's server. A step's PATCH can be held until the
// step has read the switch while it waits (and has shown another address in
// the select, as a stale DOM would), or answered 500 without reaching the
// bridge. After each step it prints the bodies sent and their URLs, the
// confirmations' text, the switch, whether its select is hidden and the values
// of the options it was last drawn with, the port it would confirm, its status line, whether the restart button shows, what it
// read while the PATCH waited, and the config file's text.
const lanSwitchRun = `
function lanSwitchEl(id, props) {
  const el = { id, hidden: false, disabled: false, checked: false, value: "", textContent: "", className: "",
    dataset: {}, isConnected: true, listeners: {}, options: [], focus() {}, closest() { return null; } };
  el.addEventListener = (type, fn) => { (el.listeners[type] ||= []).push(fn); };
  el.replaceChildren = (...kids) => { el.options = kids; };
  return Object.assign(el, props);
}
function Option(text, value = text) {
  return { text, value };
}
const input = JSON.parse(await (await import("node:fs/promises")).readFile(process.argv[2], "utf8"));
const lanSwitchEls = new Map();
const lanSwitchPage = [
  lanSwitchEl("console-lan-controls", {}),
  lanSwitchEl("console-lan-on", { checked: input.page.on, disabled: input.page.disabled, dataset: { port: input.page.port } }),
  lanSwitchEl("console-lan-warning", { textContent: input.page.warning }),
  lanSwitchEl("console-lan-status", { className: "status", textContent: input.page.status }),
  lanSwitchEl("restart-btn", { hidden: true, dataset: { supervised: input.page.supervised } }),
];
if (input.page.select) lanSwitchPage.push(lanSwitchEl("console-lan-address", { value: input.page.address, hidden: input.page.selectHidden }));
if (input.page.env) lanSwitchPage.push(lanSwitchEl("console-lan-env", { textContent: input.page.env }));
for (const el of lanSwitchPage) lanSwitchEls.set(el.id, el);
globalThis.document = { getElementById: (id) => lanSwitchEls.get(id) ?? null, activeElement: null, body: {} };
globalThis.CSS = { escape: (s) => s };
globalThis.sessionStorage = { setItem() {}, removeItem() {}, getItem() { return null; } };
const RESTART_PENDING_KEY = "restartPending";
let lanSwitchAnswer = true;
const lanSwitchConfirms = [];
globalThis.confirm = (text) => { lanSwitchConfirms.push(text); return lanSwitchAnswer; };
const lanSwitchSent = [];
const lanSwitchURLs = [];
let lanSwitchHold = null;
let lanSwitchFail = false;
let lanSwitchDrop = false;
let lanSwitchGetFail = false;
const lanSwitchFetch = globalThis.fetch;
globalThis.fetch = async (url, init) => {
  if (init?.body) {
    lanSwitchSent.push(JSON.parse(init.body));
    lanSwitchURLs.push(url);
    if (lanSwitchFail) {
      return { ok: false, status: 500, statusText: "Internal Server Error",
        json: async () => ({ error: "save-config", message: "the save failed" }) };
    }
    if (lanSwitchHold) await lanSwitchHold;
    if (lanSwitchDrop) {
      await (await lanSwitchFetch(input.base + url, init)).text();
      throw new TypeError("the answer was lost");
    }
  } else if (lanSwitchGetFail) {
    throw new TypeError("the settings could not be read");
  }
  return lanSwitchFetch(input.base + url, init);
};
function lanSwitchChange(el) {
  return Promise.all((el.listeners.change || []).map((fn) => fn()));
}
const lanDraw = wireConsoleLANSwitch();
const on = lanSwitchEls.get("console-lan-on");
const pick = lanSwitchEls.get("console-lan-address");
const out = [];
for (const step of input.steps) {
  lanSwitchSent.length = 0;
  lanSwitchURLs.length = 0;
  lanSwitchConfirms.length = 0;
  lanSwitchAnswer = step.confirm;
  lanSwitchFail = step.fail;
  lanSwitchDrop = step.drop;
  lanSwitchGetFail = step.getFail;
  let release = null;
  lanSwitchHold = step.hold ? new Promise((r) => { release = r; }) : null;
  let done;
  if (step.kind === "check") {
    on.checked = step.on;
    done = lanSwitchChange(on);
  } else if (step.kind === "pick") {
    pick.value = step.address;
    done = lanSwitchChange(pick);
  } else if (step.kind === "form") {
    done = API.patch("/api/settings", step.body).then(() => lanDraw?.());
  } else {
    on.checked = input.stale.on;
    if (pick) pick.value = input.stale.address;
    const fd = { get: (name) => input.stale.values[name] ?? null };
    const form = { querySelector: (sel) => {
      const name = (sel.split('name="')[1] || "").split('"')[0];
      return input.stale.offered.includes(name) ? lanSwitchEl(name, {}) : null;
    } };
    done = API.patch("/api/settings", buildSettingsPayload(form, fd, mapEnrichSourceToBases(fd)));
  }
  let during = null;
  if (release) {
    await new Promise((r) => setTimeout(r, 30));
    during = { on: on.disabled, pick: pick ? pick.disabled : false, sent: lanSwitchSent.length };
    if (step.setDuring) pick.value = step.setDuring;
    release();
  }
  await done;
  const status = lanSwitchEls.get("console-lan-status");
  out.push({ sent: lanSwitchSent.map((b) => JSON.stringify(b)), urls: lanSwitchURLs.slice(), confirms: lanSwitchConfirms.slice(),
    on: on.checked, onDisabled: on.disabled, address: pick ? pick.value : "", pickHidden: pick ? pick.hidden : false,
    options: pick ? pick.options.map((o) => o.value) : [], port: on.dataset.port,
    controlsHidden: lanSwitchEls.get("console-lan-controls").hidden, message: status.textContent, statusClass: status.className,
    restartShown: !lanSwitchEls.get("restart-btn").hidden, during,
    file: await (await import("node:fs/promises")).readFile(input.cfgPath, "utf8") });
}
console.log(JSON.stringify(out));
`

// lanSwitchStep is one step of lanSwitchRun: a check of the switch (on or
// off), a pick of an address, a stale tab's Save ("save"), or a Save on the
// switch's own page ("form": body sent as the settings form's Save sends it,
// then the redraw wireConsoleLANSwitch hands that Save); confirm is the answer
// its confirmation gets; hold holds its PATCH until the step has read the
// switch while it waits, setDuring what the select then shows; fail answers
// its PATCH 500 without reaching the bridge, drop lets the PATCH reach the
// bridge and loses its answer, and getFail fails every reading of the
// settings the step makes.
type lanSwitchStep struct {
	Kind      string         `json:"kind"`
	On        bool           `json:"on"`
	Address   string         `json:"address"`
	Confirm   bool           `json:"confirm"`
	Hold      bool           `json:"hold"`
	SetDuring string         `json:"setDuring"`
	Fail      bool           `json:"fail"`
	Drop      bool           `json:"drop"`
	GetFail   bool           `json:"getFail"`
	Body      map[string]any `json:"body,omitempty"`
}

// lanSwitchStepShown is what a step of lanSwitchRun printed.
type lanSwitchStepShown struct {
	Sent       []string `json:"sent"`
	URLs       []string `json:"urls"`
	Confirms   []string `json:"confirms"`
	On         bool     `json:"on"`
	OnDisabled bool     `json:"onDisabled"`
	Address    string   `json:"address"`
	PickHidden bool     `json:"pickHidden"`
	Options    []string `json:"options"`
	Port       string   `json:"port"`
	// ControlsHidden is whether the switch's controls are withdrawn.
	ControlsHidden bool   `json:"controlsHidden"`
	Message        string `json:"message"`
	StatusClass    string `json:"statusClass"`
	RestartShown   bool   `json:"restartShown"`
	During         *struct {
		On   bool `json:"on"`
		Pick bool `json:"pick"`
		Sent int  `json:"sent"`
	} `json:"during"`
	File string `json:"file"`
}

// key is the step's config file's adminLANAddress key.
func (s lanSwitchStepShown) key(t *testing.T) config.LANKey {
	t.Helper()
	k, err := config.LANKeyOf([]byte(s.File))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// lanSwitchPageState is the switch as a rendered page holds it, the state
// lanSwitchRun starts from: on or off and disabled or not, its port, whether
// it offers a select, hidden or not, and the address selected there ("" the
// placeholder),
// the warning, the variable's words, the status line, and the restart
// button's supervision.
func lanSwitchPageState(t *testing.T, page string, supervised bool) map[string]any {
	t.Helper()
	at := strings.Index(page, `id="console-lan-on"`)
	if at < 0 {
		t.Fatal("the Settings page offers no switch")
	}
	on := page[strings.LastIndex(page[:at], "<input"):]
	on = on[:strings.Index(on, ">")+1]
	text := func(re string) string {
		if m := regexp.MustCompile(re).FindStringSubmatch(page); m != nil {
			return strings.TrimSpace(html.UnescapeString(m[1]))
		}
		return ""
	}
	sel := regexp.MustCompile(`(?s)<select id="console-lan-address">(.*?)</select>`).FindStringSubmatch(page)
	address := ""
	if sel != nil {
		if m := regexp.MustCompile(`<option selected>([^<]*)</option>`).FindStringSubmatch(sel[1]); m != nil {
			address = html.UnescapeString(m[1])
		}
	}
	return map[string]any{"on": strings.Contains(on, " checked"), "disabled": strings.Contains(on, " disabled"),
		"port": lanSwitchAttrs(on)["data-port"], "select": sel != nil, "address": address,
		"selectHidden": regexp.MustCompile(`<label hidden>Its address on the home network`).MatchString(page),
		"warning":      text(`(?s)id="console-lan-warning">(.*?)</small>`), "env": text(`(?s)id="console-lan-env">(.*?)</p>`),
		"status": text(`(?s)id="console-lan-status">(.*?)</p>`), "supervised": strconv.FormatBool(supervised)}
}

// runLANSwitch runs lanSwitchRun under node, where node is installed, from
// the switch the Settings page renders on srv now (runLANSwitchOn).
func runLANSwitch(t *testing.T, srv *Server, cfgPath string, supervised bool, stale map[string]any, steps []lanSwitchStep) []lanSwitchStepShown {
	t.Helper()
	return runLANSwitchOn(t, srv, cfgPath, lanSwitchPageState(t, pageOn(t, srv, "/settings", false), supervised), stale, steps)
}

// runLANSwitchOn runs lanSwitchRun under node, where node is installed, from
// state, a page lanSwitchPageState read, drawn before what the test changed
// since, each request answered by srv's real handler, and returns what each
// step printed; stale is what a stale tab's Save sends from (lanSwitchForm's
// form, and its switch's on and address), nil where no step saves.
func runLANSwitchOn(t *testing.T, srv *Server, cfgPath string, state, stale map[string]any, steps []lanSwitchStep) []lanSwitchStepShown {
	t.Helper()
	src := readConsoleJS(t, "static/app.js")
	harness := extractJSConst(t, src, "API") + jsStatement(t, src, "const PATCH_INPUT_NAMES = ") + lanSwitchRun
	script := withReachedFunctions(t, harness, src, "wireConsoleLANSwitch", "buildSettingsPayload",
		"mapEnrichSourceToBases", "errorFromResponse")
	requireCarried(t, harness, script[len(harness):], src)
	// No case passes by skipping: without node it fails, unless the run
	// names its skip (make test sets BRIDGE_SKIP_NODE_TESTS only where node
	// is missing; CI's runners carry node, so there the cases run).
	node, err := exec.LookPath("node")
	if err != nil {
		if os.Getenv("BRIDGE_SKIP_NODE_TESTS") == "" {
			t.Fatal("node is not on PATH, so the switch's page case cannot run: install node, or set BRIDGE_SKIP_NODE_TESTS=1 " +
				"to skip it by name, as make test does where node is missing")
		}
		t.Skip("BRIDGE_SKIP_NODE_TESTS is set and node is not on PATH: the switch's page case is skipped")
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	raw := runScriptUnderNode(t, node, script, map[string]any{"base": ts.URL, "cfgPath": cfgPath, "steps": steps,
		"page": state, "stale": stale})
	var got []lanSwitchStepShown
	if err := json.Unmarshal(raw, &got); err != nil || len(got) != len(steps) {
		t.Fatalf("node answered %s: %v", raw, err)
	}
	return got
}

// The settings form's named controls in a rendered page, as a browser's
// FormData reads them.
var (
	lanSwitchFormRe     = regexp.MustCompile(`(?s)<form id="settings-form".*?</form>`)
	lanSwitchInputRe    = regexp.MustCompile(`<input\b[^>]*>`)
	lanSwitchSelectRe   = regexp.MustCompile(`(?s)<select\b([^>]*)>(.*?)</select>`)
	lanSwitchTextareaRe = regexp.MustCompile(`(?s)<textarea\b([^>]*)>(.*?)</textarea>`)
	lanSwitchOptionRe   = regexp.MustCompile(`<option\b([^>]*)>([^<]*)</option>`)
	lanSwitchAttrRe     = regexp.MustCompile(`\b(name|type|value|id|data-port)="([^"]*)"`)
)

// lanSwitchAttrs is a tag's attributes that lanSwitchAttrRe reads.
func lanSwitchAttrs(tag string) map[string]string {
	out := map[string]string{}
	for _, m := range lanSwitchAttrRe.FindAllStringSubmatch(tag, -1) {
		out[m[1]] = html.UnescapeString(m[2])
	}
	return out
}

// lanSwitchForm is the settings form of page as FormData holds it: each
// named control's value (a checked checkbox "on", an unchecked one none, a
// select its selected option), and every name the form offers.
func lanSwitchForm(t *testing.T, page string) (values map[string]string, offered []string) {
	t.Helper()
	form := lanSwitchFormRe.FindString(page)
	if form == "" {
		t.Fatal("no settings form in the page")
	}
	values = map[string]string{}
	for _, tag := range lanSwitchInputRe.FindAllString(form, -1) {
		a := lanSwitchAttrs(tag)
		if a["name"] == "" {
			continue
		}
		offered = append(offered, a["name"])
		switch {
		case a["type"] == "checkbox" && regexp.MustCompile(`\schecked\b`).MatchString(tag):
			values[a["name"]] = "on"
		case a["type"] != "checkbox":
			values[a["name"]] = a["value"]
		}
	}
	for _, m := range lanSwitchSelectRe.FindAllStringSubmatch(form, -1) {
		name := lanSwitchAttrs(m[1])["name"]
		if name == "" {
			continue
		}
		offered = append(offered, name)
		for i, o := range lanSwitchOptionRe.FindAllStringSubmatch(m[2], -1) {
			v, ok := lanSwitchAttrs(o[1])["value"]
			if !ok {
				v = html.UnescapeString(o[2])
			}
			if i == 0 || strings.Contains(o[1], "selected") {
				values[name] = v
			}
		}
	}
	for _, m := range lanSwitchTextareaRe.FindAllStringSubmatch(form, -1) {
		if name := lanSwitchAttrs(m[1])["name"]; name != "" {
			offered = append(offered, name)
			values[name] = html.UnescapeString(m[2])
		}
	}
	if len(offered) < 20 {
		t.Fatalf("only %d named controls read from the form: the scan has stopped matching", len(offered))
	}
	return values, offered
}

// TestTheSwitchSavesOnItsOwnAndAStaleTabsSaveCannotReopenIt runs the switch
// as the Settings page ships it, under node, against the console's real
// handler and file: turning it off sends the clear alone and takes the key
// out of the file, saying what an open page on the home network keeps;
// turning it on asks first, in the words the page shows (to have the bridge
// try the console's URL from its next start, no password over plain HTTP,
// the rollback the key costs), sends nothing when declined and the address
// when accepted, with the console's port it confirmed, and then says, read
// again from the bridge, the address the next start tries; another address
// is sent as itself; each save that changes the file shows the restart
// button and names it; and a Save from a tab rendered while the switch was
// on, its switch still on at the address, sends no adminLANAddress, so the
// console stays off the home network.
func TestTheSwitchSavesOnItsOwnAndAStaleTabsSaveCannotReopenIt(t *testing.T) {
	srv, cfgPath := newLANSwitchServer(t, "", "adminLANAddress: \""+lanSwitchA+"\"\n", lanSwitchBox(lanSwitchA+"/24", lanSwitchB+"/24"))
	page := pageOn(t, srv, "/settings", false)
	values, offered := lanSwitchForm(t, page)
	if !strings.Contains(page, "<option selected>"+lanSwitchA+"</option>") {
		t.Fatalf("the page's switch is not on at %s", lanSwitchA)
	}
	stale := map[string]any{"values": values, "offered": offered, "on": true, "address": lanSwitchA}
	got := runLANSwitch(t, srv, cfgPath, true, stale, []lanSwitchStep{
		{Kind: "check", On: false, Confirm: true},
		{Kind: "check", On: true, Confirm: false},
		{Kind: "check", On: true, Confirm: true},
		{Kind: "pick", Address: lanSwitchB, Confirm: true},
		{Kind: "check", On: false, Confirm: true},
		{Kind: "save"},
	})
	url := "http://" + lanSwitchA + ":7789"
	if s := got[0]; !reflect.DeepEqual(s.Sent, []string{`{"adminLANAddress":""}`}) || len(s.Confirms) != 0 || s.On || s.key(t).InFile() ||
		!s.RestartShown || !strings.Contains(s.Message, "a page open on the home network keeps working until the bridge restarts") ||
		!strings.Contains(s.Message, "Restart now is at the foot of this page") {
		t.Errorf("off: %+v", s)
	}
	if s := got[1]; len(s.Sent) != 0 || len(s.Confirms) != 1 || s.On || s.key(t).InFile() {
		t.Errorf("on, declined: %+v", s)
	}
	if s := got[2]; !reflect.DeepEqual(s.Sent, []string{`{"adminLANAddress":"` + lanSwitchA + `"}`}) || !s.On ||
		s.key(t) != (config.LANKey{State: config.LANKeyAddress, Address: lanSwitchA}) ||
		!strings.Contains(s.Message, "At its next start the bridge tries to open the console at "+url+".") ||
		!strings.Contains(strings.Join(s.URLs, " "), "consoleLANPort=7789") {
		t.Errorf("on: %+v", s)
	}
	if c := strings.Join(got[2].Confirms, ""); !strings.Contains(c, "Have the bridge try this console at "+url+" from its next start?") ||
		!strings.Contains(c, "with no password and over plain HTTP") || !strings.Contains(c, consolelan.RollbackWarning) ||
		strings.Contains(c, "then also answers") {
		t.Errorf("on's confirmation: %q", c)
	}
	if s := got[3]; !reflect.DeepEqual(s.Sent, []string{`{"adminLANAddress":"` + lanSwitchB + `"}`}) || len(s.Confirms) != 1 ||
		s.key(t) != (config.LANKey{State: config.LANKeyAddress, Address: lanSwitchB}) {
		t.Errorf("another address: %+v", s)
	}
	if s := got[4]; !reflect.DeepEqual(s.Sent, []string{`{"adminLANAddress":""}`}) || s.key(t).InFile() {
		t.Errorf("off again: %+v", s)
	}
	s := got[5]
	if len(s.Sent) != 1 || strings.Contains(s.Sent[0], "adminLANAddress") || !strings.Contains(s.Sent[0], `"libraryName"`) {
		t.Errorf("the stale tab's Save sent %v", s.Sent)
	}
	if s.key(t).InFile() || srv.deps.CfgHolder.Load().AdminLANAddress != "" {
		t.Errorf("the stale tab's Save opened the console again: %+v, live %q", s.key(t), srv.deps.CfgHolder.Load().AdminLANAddress)
	}
}
