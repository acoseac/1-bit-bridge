package admin

import (
	"errors"
	"html"
	"net"
	"net/http"
	"net/netip"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/consolelan"
)

// The switch's save and what the page says around it (backlog B1106): the
// answer is the file the save committed, read beside what the variable sets
// at every start; another writer's line is the holder's conflict; the save
// takes only an address the switch offers, judged with the admin address's
// port and, on Windows, its interface table; and the page's controls and
// words follow each save.

// lanSwitchC is a third address of the test network's prefix.
const lanSwitchC = "192.168.77.22"

// TestTheSwitchSaysWhatBridgeYAMLAndTheVariableEachDo: under
// BRIDGE_ADMIN_LAN_ADDRESS at A over a file at B, the switch says both: the
// file's B, the A the next start tries, and that unsetting the variable
// opens B. A save of A, the variable's own value, writes nothing (B761 keeps
// the file's B) and is answered unchanged with no restart; once the bridge
// starts without the variable it serves the file's B, a save of A writes A,
// restart, and the same save again is unchanged. An off under the variable
// takes the line out and says the variable still sets A.
func TestTheSwitchSaysWhatBridgeYAMLAndTheVariableEachDo(t *testing.T) {
	srv, cfgPath := newLANSwitchServer(t, lanSwitchA, "adminLANAddress: \""+lanSwitchB+"\"\n", lanSwitchBox(lanSwitchA+"/24", lanSwitchB+"/24"))
	shown := lanSwitchGet(t, srv, nil, testConsoleHost)
	if shown == nil || !strings.Contains(shown.Environment, "BRIDGE_ADMIN_LAN_ADDRESS sets "+lanSwitchA+" at every start") ||
		!strings.Contains(shown.Environment, "unsetting the variable alone opens the console at bridge.yaml's address, "+lanSwitchB) ||
		!strings.Contains(shown.Status, "bridge.yaml's adminLANAddress is "+lanSwitchB+".") ||
		!strings.Contains(shown.Status, "At its next start the bridge tries to open the console at http://"+lanSwitchA+":7789.") {
		t.Fatalf("the switch under the variable: %+v", shown)
	}
	if got := lanSwitchPatch(t, srv, nil, testConsoleHost, "", map[string]any{"adminLANAddress": lanSwitchA}); got.code != http.StatusOK ||
		got.field.Status != applyUnchanged || got.restart {
		t.Errorf("the variable's own address: %+v", got)
	}
	if k := lanSwitchKey(t, cfgPath); k != (config.LANKey{State: config.LANKeyAddress, Address: lanSwitchB}) {
		t.Fatalf("the variable's own address changed the file: %+v", k)
	}
	// A start without the variable serves the file's address.
	t.Setenv("BRIDGE_ADMIN_LAN_ADDRESS", "")
	writePlayerConfig(t, srv, cfgPath, "")
	if shown := lanSwitchGet(t, srv, nil, testConsoleHost); shown == nil || shown.Address != lanSwitchB || shown.Environment != "" {
		t.Fatalf("without the variable: %+v", shown)
	}
	if got := lanSwitchPatch(t, srv, nil, testConsoleHost, "", map[string]any{"adminLANAddress": lanSwitchA}); got.code != http.StatusOK ||
		got.field.Status != applyRestart || !got.restart {
		t.Errorf("A over the file's B: %+v", got)
	}
	if k := lanSwitchKey(t, cfgPath); k != (config.LANKey{State: config.LANKeyAddress, Address: lanSwitchA}) {
		t.Errorf("the file after A: %+v", k)
	}
	if got := lanSwitchPatch(t, srv, nil, testConsoleHost, "", map[string]any{"adminLANAddress": lanSwitchA}); got.code != http.StatusOK ||
		got.field.Status != applyUnchanged || got.restart {
		t.Errorf("A again: %+v", got)
	}

	t.Run("off under the variable", func(t *testing.T) {
		srv, cfgPath := newLANSwitchServer(t, lanSwitchA, "adminLANAddress: \""+lanSwitchB+"\"\n", lanSwitchBox(lanSwitchA+"/24", lanSwitchB+"/24"))
		got := lanSwitchPatch(t, srv, nil, testConsoleHost, "", map[string]any{"adminLANAddress": ""})
		if got.code != http.StatusOK || got.field.Status != applyRestart ||
			!strings.Contains(got.field.Reason, "BRIDGE_ADMIN_LAN_ADDRESS sets "+lanSwitchA+" at every start") {
			t.Fatalf("off: %+v", got)
		}
		if k := lanSwitchKey(t, cfgPath); k.InFile() {
			t.Errorf("off left the line: %+v", k)
		}
		shown := lanSwitchGet(t, srv, nil, testConsoleHost)
		if shown == nil || !strings.Contains(shown.Status, "bridge.yaml has no adminLANAddress line.") ||
			!strings.Contains(shown.Status, "At its next start the bridge tries to open the console at http://"+lanSwitchA+":7789.") {
			t.Errorf("after off: %+v", shown)
		}
	})
}

// TestAnInvalidLineTheVariableMasksIsSaidWithoutItsValue: a bridge.yaml line
// the field's check refuses, which BRIDGE_ADMIN_LAN_ADDRESS masks at the
// load, is said as one the next start refuses once the variable is unset,
// and its value is named nowhere on the page or in the switch.
func TestAnInvalidLineTheVariableMasksIsSaidWithoutItsValue(t *testing.T) {
	const secret = "hunter2-pasted-here"
	srv, _ := newLANSwitchServer(t, lanSwitchA, "adminLANAddress: \""+secret+"\"\n", lanSwitchBox(lanSwitchA+"/24"))
	shown := lanSwitchGet(t, srv, nil, testConsoleHost)
	if shown == nil || !strings.Contains(shown.Environment, "unsetting the variable alone makes the next start refuse bridge.yaml") ||
		!strings.Contains(shown.Status, "bridge.yaml's adminLANAddress does not read as an address.") {
		t.Fatalf("the switch: %+v", shown)
	}
	if page := html.UnescapeString(pageOn(t, srv, "/settings", false)); strings.Contains(page, secret) ||
		strings.Contains(shown.Status+shown.Environment, secret) {
		t.Error("the page or the switch names the line's value")
	}
}

// TestAnExplicitWriteOverAnotherWritersLineIsRefusedAndLeavesIt: where
// another writer put an address in the file after the bridge read it (the
// file edited, the holder not reloaded), an explicit off, or on at another
// address, is the holder's conflict: 500 save-config, naming the setting and
// not the value, the file keeping that writer's address.
func TestAnExplicitWriteOverAnotherWritersLineIsRefusedAndLeavesIt(t *testing.T) {
	for _, v := range []string{"", lanSwitchA} {
		srv, cfgPath := newLANSwitchServer(t, "", "", lanSwitchBox(lanSwitchA+"/24", lanSwitchB+"/24"))
		f, err := os.OpenFile(cfgPath, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString("adminLANAddress: \"" + lanSwitchB + "\"\n"); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		got := lanSwitchPatch(t, srv, nil, testConsoleHost, "", map[string]any{"adminLANAddress": v})
		if got.code != http.StatusInternalServerError || got.err != errCodeSaveConfig || !strings.Contains(got.message, "adminLANAddress") ||
			strings.Contains(got.message, lanSwitchB) {
			t.Errorf("%q over another writer's line: %+v", v, got)
		}
		if k := lanSwitchKey(t, cfgPath); k != (config.LANKey{State: config.LANKeyAddress, Address: lanSwitchB}) {
			t.Errorf("%q over another writer's line left the file's key %+v", v, k)
		}
	}
}

// TestASaveTakesOnlyAnAddressTheSwitchOffers: a save of an address the
// switch would not offer now, one the box does not hold, one on a tunnel, or
// any while the box cannot be read, is refused, 400 validate, naming no
// value, the file and the live config untouched; off is taken whatever the
// box says.
func TestASaveTakesOnlyAnAddressTheSwitchOffers(t *testing.T) {
	tunnel := func() ([]consolelan.Interface, error) {
		return []consolelan.Interface{lanSwitchIface("en-test", 7, net.FlagBroadcast, lanSwitchA+"/24"),
			lanSwitchIface("tun0", 9, net.FlagPointToPoint, lanSwitchC+"/24")}, nil
	}
	unreadable := func() ([]consolelan.Interface, error) { return nil, errors.New("netlink refused") }
	for _, c := range []struct {
		name string
		read func() ([]consolelan.Interface, error)
		v    string
	}{
		{"an address the box does not hold", lanSwitchBox(lanSwitchA + "/24"), lanSwitchB},
		{"an address on a tunnel", tunnel, lanSwitchC},
		{"the box unreadable", unreadable, lanSwitchA},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, cfgPath := newLANSwitchServer(t, "", "", c.read)
			before, err := os.ReadFile(cfgPath)
			if err != nil {
				t.Fatal(err)
			}
			got := lanSwitchPatch(t, srv, nil, testConsoleHost, "", map[string]any{"adminLANAddress": c.v})
			if got.code != http.StatusBadRequest || got.err != "validate" || !strings.Contains(got.message, "adminLANAddress") ||
				strings.Contains(got.message, c.v) {
				t.Errorf("%+v", got)
			}
			if after, _ := os.ReadFile(cfgPath); string(after) != string(before) || srv.deps.CfgHolder.Load().AdminLANAddress != "" {
				t.Errorf("the refused save changed the file or the live config:\n%s", after)
			}
			if got := lanSwitchPatch(t, srv, nil, testConsoleHost, "", map[string]any{"adminLANAddress": ""}); got.code != http.StatusOK {
				t.Errorf("off: %+v", got)
			}
		})
	}
}

// TestAPortZeroInstallIsOfferedNothingAndToldWhy: with adminAddress on port
// 0, written 0 or 00, which the field's check reads as one number, the
// switch offers no address and says the console needs a fixed port.
func TestAPortZeroInstallIsOfferedNothingAndToldWhy(t *testing.T) {
	for _, admin := range []string{"127.0.0.1:0", "127.0.0.1:00"} {
		if config.ValidateConsoleLANAddress(config.ConsoleLANField, lanSwitchA, admin) == nil {
			t.Errorf("the field's check takes an address beside %s", admin)
		}
		srv, cfgPath := newLANSwitchServer(t, "", "", lanSwitchBox(lanSwitchA+"/24"))
		lanSwitchEdit(t, srv, cfgPath, "adminAddress: 127.0.0.1:7789", "adminAddress: "+admin)
		shown := lanSwitchGet(t, srv, nil, testConsoleHost)
		if shown == nil || len(shown.Choices) != 0 || !strings.Contains(shown.Status, "adminAddress names port 0") {
			t.Errorf("beside %s: %+v", admin, shown)
		}
		if st := lanSwitchPageState(t, pageOn(t, srv, "/settings", false), true); st["disabled"] != true {
			t.Errorf("beside %s the switch can be turned on: %v", admin, st)
		}
	}
}

// TestWindowsChoicesAreJudgedWithItsTable: on Windows an address is offered
// only where the strong host table the socket's reading judges takes it
// (consoleLAN.read through JudgeStrongHost); where the table cannot be read,
// the addresses consolelan.Decide admits are offered and the page says the
// bridge checks the table at its restart.
func TestWindowsChoicesAreJudgedWithItsTable(t *testing.T) {
	ifs := []consolelan.Interface{lanSwitchIface("eth0", 2, net.FlagBroadcast, lanSwitchA+"/24"),
		lanSwitchIface("wlan0", 3, net.FlagBroadcast, "192.168.50.7/24")}
	strong := consolelan.Table{{Index: 2}, {Index: 3}}
	weak := consolelan.Table{{Index: 2}, {Index: 3, WeakHostSend: true}}
	tableOf := func(t consolelan.Table, err error) func(bool) (consolelan.Table, error) {
		return func(bool) (consolelan.Table, error) { return t, err }
	}
	for _, c := range []struct {
		name   string
		table  func(bool) (consolelan.Table, error)
		want   []string
		unread bool
	}{
		{"every interface strong", tableOf(strong, nil), []string{lanSwitchA, "192.168.50.7"}, false},
		{"one interface weak", tableOf(weak, nil), nil, false},
		{"the table unreadable", tableOf(nil, errors.New("access denied")), []string{lanSwitchA, "192.168.50.7"}, true},
	} {
		if got, unread := consoleLANChoices(ifs, "windows", "", c.table); !reflect.DeepEqual(got, c.want) || unread != c.unread {
			t.Errorf("%s: %v (unread %v), want %v (unread %v)", c.name, got, unread, c.want, c.unread)
		}
	}
	srv, _ := newLANSwitchServer(t, "", "", func() ([]consolelan.Interface, error) { return ifs, nil })
	srv.deps.ConsoleLANGOOS = "windows"
	srv.deps.ConsoleLANHostTable = tableOf(nil, errors.New("access denied"))
	if shown := lanSwitchGet(t, srv, nil, testConsoleHost); shown == nil || len(shown.Choices) != 2 ||
		!strings.Contains(shown.Status, "the bridge checks at its restart that every interface keeps the strong host model") {
		t.Errorf("Windows, its table unreadable: %+v", shown)
	}
	srv.deps.ConsoleLANHostTable = tableOf(weak, nil)
	if shown := lanSwitchGet(t, srv, nil, testConsoleHost); shown == nil || len(shown.Choices) != 0 {
		t.Errorf("Windows, one interface weak: %+v", shown)
	}
}

// TestAnEquivalentSpellingIsTheSameAddress: an IPv6 address the file spells
// at length is the address the box holds in its short form: offered,
// selected, never gone.
func TestAnEquivalentSpellingIsTheSameAddress(t *testing.T) {
	if !consoleLANHoldsIPv6Here() {
		t.Skip("this platform holds no IPv6 home-network socket")
	}
	srv, _ := newLANSwitchServer(t, "", "adminLANAddress: \"fd12:0:0:0:0:0:0:20\"\n", lanSwitchBox("fd12::20/64"))
	if shown := lanSwitchGet(t, srv, nil, testConsoleHost); shown == nil || shown.Address != "fd12::20" || shown.Gone ||
		strings.Contains(shown.Status, "not one this box offers") {
		t.Errorf("the long spelling: %+v", shown)
	}
	if page := pageOn(t, srv, "/settings", false); !strings.Contains(page, "<option selected>fd12::20</option>") {
		t.Error("the long spelling's address is not selected")
	}
	if a := netip.MustParseAddr("fd12:0:0:0:0:0:0:20"); a.String() != "fd12::20" {
		t.Fatalf("the spellings are not one address: %s", a)
	}
}

// TestTheSettingsPageWiresTheSwitch pins the Settings page's own wiring of
// the switch, which the node runs call directly: initSettings wires it, and
// Save's submit sends buildSettingsPayload's body, which carries no switch.
func TestTheSettingsPageWiresTheSwitch(t *testing.T) {
	body := stripJSComments(extractJSFunction(t, readConsoleJS(t, "static/app.js"), "initSettings"))
	for _, want := range []string{"wireConsoleLANSwitch();", "const body = buildSettingsPayload(form, fd, enrichBases);",
		`await API.patch("/api/settings", body);`} {
		if !strings.Contains(body, want) {
			t.Errorf("initSettings has no %s", want)
		}
	}
}

// TestTheSwitchSavesOneRequestAtATime runs the switch under node, where node
// is installed: while a save is out both the switch and the select are
// disabled, and a save that lands keeps the address it sent, so one that
// fails after it puts back that address, whatever the select showed.
func TestTheSwitchSavesOneRequestAtATime(t *testing.T) {
	srv, cfgPath := newLANSwitchServer(t, "", "adminLANAddress: \""+lanSwitchA+"\"\n",
		lanSwitchBox(lanSwitchA+"/24", lanSwitchB+"/24", lanSwitchC+"/24"))
	got := runLANSwitch(t, srv, cfgPath, true, nil, []lanSwitchStep{
		{Kind: "pick", Address: lanSwitchB, Confirm: true, Hold: true, SetDuring: lanSwitchC},
		{Kind: "pick", Address: lanSwitchC, Confirm: true, Fail: true},
	})
	if s := got[0]; s.During == nil || !s.During.On || !s.During.Pick || s.During.Sent != 1 ||
		s.key(t) != (config.LANKey{State: config.LANKeyAddress, Address: lanSwitchB}) || s.OnDisabled {
		t.Errorf("a save out: %+v, while it waited %+v", s, s.During)
	}
	if s := got[1]; s.Address != lanSwitchB || !s.On || !strings.Contains(s.Message, "Save failed") ||
		s.key(t) != (config.LANKey{State: config.LANKeyAddress, Address: lanSwitchB}) {
		t.Errorf("a failed save after it: %+v", s)
	}
}

// TestAGoneAddressMovesToTheOneOfferedAndAnEmptyBoxStaysOff runs the switch
// under node, where node is installed: with the file's address gone and one
// other offered, the select shows its placeholder, so picking that address
// is a change, which saves it, and the switch checked with the placeholder
// still chosen sends nothing and says to choose an address; with none
// offered, off saves and the switch stays disabled, saying the stop and the
// start an unsupervised bridge needs; and under BRIDGE_ADMIN_LAN_ADDRESS the
// confirmation and the save's words name the variable, an off promising no
// closure, the confirmation's read again after the off, so it names no
// address of bridge.yaml's.
func TestAGoneAddressMovesToTheOneOfferedAndAnEmptyBoxStaysOff(t *testing.T) {
	t.Run("one other offered", func(t *testing.T) {
		srv, cfgPath := newLANSwitchServer(t, "", "adminLANAddress: \""+lanSwitchA+"\"\n", lanSwitchBox(lanSwitchB+"/24"))
		if st := lanSwitchPageState(t, pageOn(t, srv, "/settings", false), true); st["address"] != "" || st["select"] != true || st["on"] != true {
			t.Fatalf("the page: %v", st)
		}
		got := runLANSwitch(t, srv, cfgPath, true, nil, []lanSwitchStep{{Kind: "pick", Address: lanSwitchB, Confirm: true}})
		if s := got[0]; !reflect.DeepEqual(s.Sent, []string{`{"adminLANAddress":"` + lanSwitchB + `"}`}) ||
			s.key(t) != (config.LANKey{State: config.LANKeyAddress, Address: lanSwitchB}) {
			t.Errorf("moving to the one offered: %+v", s)
		}
	})
	t.Run("on with no address picked", func(t *testing.T) {
		srv, cfgPath := newLANSwitchServer(t, "", "adminLANAddress: \""+lanSwitchA+"\"\n", lanSwitchBox(lanSwitchB+"/24"))
		got := runLANSwitch(t, srv, cfgPath, true, nil, []lanSwitchStep{{Kind: "check", On: false, Confirm: true}, {Kind: "check", On: true, Confirm: true}})
		if s := got[1]; len(s.Sent) != 0 || s.On || !strings.Contains(s.Message, "Choose an address first.") || s.key(t).InFile() {
			t.Errorf("on with the placeholder chosen: %+v", s)
		}
	})
	t.Run("none offered, unsupervised", func(t *testing.T) {
		srv, cfgPath := newLANSwitchServer(t, "", "adminLANAddress: \""+lanSwitchA+"\"\n", lanSwitchBox())
		got := runLANSwitch(t, srv, cfgPath, false, nil, []lanSwitchStep{{Kind: "check", On: false, Confirm: true}})
		if s := got[0]; s.key(t).InFile() || s.On || !s.OnDisabled ||
			!strings.Contains(s.Message, "Stop now is at the foot of this page; then start the bridge again") {
			t.Errorf("off with none offered: %+v", s)
		}
	})
	t.Run("under the variable", func(t *testing.T) {
		srv, cfgPath := newLANSwitchServer(t, lanSwitchA, "adminLANAddress: \""+lanSwitchB+"\"\n", lanSwitchBox(lanSwitchA+"/24", lanSwitchB+"/24"))
		got := runLANSwitch(t, srv, cfgPath, true, nil, []lanSwitchStep{
			{Kind: "check", On: false, Confirm: true},
			{Kind: "pick", Address: lanSwitchB, Confirm: true},
			{Kind: "check", On: true, Confirm: true},
		})
		if s := got[0]; !strings.Contains(s.Message, "BRIDGE_ADMIN_LAN_ADDRESS sets "+lanSwitchA+" at every start") || s.key(t).InFile() ||
			strings.Contains(s.Message, "keeps working until the bridge restarts") {
			t.Errorf("off under the variable: %+v", s)
		}
		if c := strings.Join(got[2].Confirms, ""); len(got[2].Confirms) != 1 || !strings.Contains(c, "BRIDGE_ADMIN_LAN_ADDRESS sets "+lanSwitchA) ||
			strings.Contains(c, "bridge.yaml's address") {
			t.Errorf("on's confirmation under the variable: %q", c)
		}
	})
}
