package admin

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"os"
	"reflect"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/consolelan"
)

// The switch's offer and its save (backlog B1106): one judgment of what the
// next start reads (the environment, bridge.yaml read as a file and loaded as
// that start loads it, the console's port and the box) decides whether the
// page offers the switch and, again in the save's own turn, whether the save
// is taken, one fixed sentence where it is not; the answer is the line the
// turn found against the one it writes; another writer's line is the
// holder's conflict; and the page draws itself again from the bridge after
// every answer.

// lanSwitchC is a third address of the test network's prefix.
const lanSwitchC = "192.168.77.22"

// lanSwitchUnavailable holds for a save refused for why: 409
// console-lan-unavailable, why its message whole.
func lanSwitchUnavailable(got lanSwitchAnswer, why string) bool {
	return got.code == http.StatusConflict && got.err == "console-lan-unavailable" && got.message == why
}

// lanSwitchLiveBox is a box whose one interface's addresses a test changes
// while the console reads it, under a lock of its own.
type lanSwitchLiveBox struct {
	mu    sync.Mutex
	addrs []string
}

func (b *lanSwitchLiveBox) set(addrs ...string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.addrs = addrs
}

func (b *lanSwitchLiveBox) read() ([]consolelan.Interface, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return lanSwitchBox(b.addrs...)()
}

// TestAFileTheNextStartRefusesLeavesNoSwitch: where bridge.yaml, changed
// after the bridge read it, is no regular file, cannot be read, does not
// parse, or parses into a config the next start refuses (no library root, an
// adminLANAddress the field's check refuses), the switch cannot be moved and
// says why in the one fixed sentence, naming no value, and a save of it, on
// or off, is refused with that sentence, nothing written: the turn's own
// refusal of such a file before its callback is answered so too.
func TestAFileTheNextStartRefusesLeavesNoSwitch(t *testing.T) {
	appendLine := func(line string) func(t *testing.T, cfgPath string) {
		return func(t *testing.T, cfgPath string) {
			f, err := os.OpenFile(cfgPath, os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.WriteString(line); err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
	cases := []struct {
		name string
		make func(t *testing.T, cfgPath string)
	}{
		{"it does not parse", appendLine("adminLANAddress: [\n")},
		{"no library root", func(t *testing.T, cfgPath string) {
			raw, err := os.ReadFile(cfgPath)
			if err != nil {
				t.Fatal(err)
			}
			roots := regexp.MustCompile(`(?m)^libraryRoots:\n(?:[ \t]+- .*\n)+`)
			if !roots.Match(raw) {
				t.Fatalf("no library roots to take out of:\n%s", raw)
			}
			if err := os.WriteFile(cfgPath, roots.ReplaceAll(raw, []byte("libraryRoots: []\n")), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"an address the field's check refuses", appendLine("adminLANAddress: \"8.8.8.8\"\n")},
		{"a directory", func(t *testing.T, cfgPath string) {
			if err := os.Remove(cfgPath); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(cfgPath, 0o755); err != nil {
				t.Fatal(err)
			}
		}},
	}
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		cases = append(cases, struct {
			name string
			make func(t *testing.T, cfgPath string)
		}{"unreadable", func(t *testing.T, cfgPath string) {
			if err := os.Chmod(cfgPath, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(cfgPath, 0o600) })
		}})
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv, cfgPath := newLANSwitchServer(t, "", "", lanSwitchBox(lanSwitchA+"/24"))
			c.make(t, cfgPath)
			shown := lanSwitchGet(t, srv, nil, testConsoleHost)
			if shown == nil || shown.Usable || shown.Status != lanWhyFile || strings.Contains(shown.Status, "8.8.8.8") {
				t.Errorf("the switch: %+v", shown)
			}
			for _, v := range []string{lanSwitchA, ""} {
				if got := lanSwitchPatch(t, srv, nil, testConsoleHost, "", map[string]any{"adminLANAddress": v}); !lanSwitchUnavailable(got, lanWhyFile) {
					t.Errorf("a save of %q: %+v", v, got)
				}
			}
		})
	}
}

// TestEachLackOfAnAddressIsSaidApart: where the box offers no address, the
// switch says why, each cause in its own sentence: the interfaces unread, a
// platform that holds no family of the box's addresses (a ULA on macOS, a
// platform with no hold), Windows' table unread or weak, or no home-network
// address on an interface that is up. A save of an address is refused with
// that sentence, while an off over the file's line is taken, the line gone,
// and the switch, with nothing left to turn off, can then no longer be moved.
func TestEachLackOfAnAddressIsSaidApart(t *testing.T) {
	unread := func() ([]consolelan.Interface, error) { return nil, errors.New("netlink refused") }
	table := func(rows consolelan.Table, err error) func(bool) (consolelan.Table, error) {
		return func(bool) (consolelan.Table, error) { return rows, err }
	}
	for _, c := range []struct {
		name, goos string
		read       func() ([]consolelan.Interface, error)
		table      func(bool) (consolelan.Table, error)
		why        string
	}{
		{"the interfaces unread", "", unread, nil, lanWhyUnread},
		{"a ULA on macOS", "darwin", lanSwitchBox("fd12::20/64"), nil, lanWhyPlatform},
		{"a platform with no hold", "freebsd", lanSwitchBox(lanSwitchA + "/24"), nil, lanWhyPlatform},
		{"Windows' table unread", "windows", lanSwitchBox(lanSwitchA + "/24"), table(nil, errors.New("access denied")), lanWhyTable},
		{"Windows' table weak", "windows", lanSwitchBox(lanSwitchA + "/24"), table(consolelan.Table{{Index: 7, WeakHostSend: true}}, nil), lanWhyHost},
		{"none on the box", "", lanSwitchBox("100.64.3.4/10", "8.8.4.4/24"), nil, lanWhyNone},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, cfgPath := newLANSwitchServer(t, "", "adminLANAddress: \""+lanSwitchB+"\"\n", c.read)
			srv.deps.ConsoleLANGOOS, srv.deps.ConsoleLANHostTable = c.goos, c.table
			shown := lanSwitchGet(t, srv, nil, testConsoleHost)
			if shown == nil || !reflect.DeepEqual(shown.Choices, []string{}) || !shown.Usable || !strings.Contains(shown.Status, c.why) {
				t.Fatalf("the switch: %+v", shown)
			}
			if got := lanSwitchPatch(t, srv, nil, testConsoleHost, "", map[string]any{"adminLANAddress": lanSwitchA}); !lanSwitchUnavailable(got, c.why) {
				t.Errorf("on: %+v", got)
			}
			if got := lanSwitchPatch(t, srv, nil, testConsoleHost, "", map[string]any{"adminLANAddress": ""}); got.code != http.StatusOK ||
				got.field.Status != applyRestart {
				t.Errorf("off over the file's line: %+v", got)
			}
			if k := lanSwitchKey(t, cfgPath); k.InFile() {
				t.Errorf("off left the line: %+v", k)
			}
			if shown := lanSwitchGet(t, srv, nil, testConsoleHost); shown == nil || shown.Usable {
				t.Errorf("with nothing to turn off, the switch can still be moved: %+v", shown)
			}
		})
	}
}

// TestTheAnswerIsTheTurnsAndNotAWritersAfterIt: a save's answer is the line
// its turn found against the one it writes, never a read of bridge.yaml once
// the turn has let go of the file: an off of the address, with another writer
// putting the address back the moment the save returns, is answered restart.
func TestTheAnswerIsTheTurnsAndNotAWritersAfterIt(t *testing.T) {
	srv, cfgPath := newLANSwitchServer(t, "", "adminLANAddress: \""+lanSwitchA+"\"\n", lanSwitchBox(lanSwitchA+"/24"))
	srv.testAfterSettingsSave = func() {
		f, err := os.OpenFile(cfgPath, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Error(err)
			return
		}
		if _, err := f.WriteString("adminLANAddress: \"" + lanSwitchA + "\"\n"); err != nil {
			t.Error(err)
		}
		if err := f.Close(); err != nil {
			t.Error(err)
		}
	}
	if got := lanSwitchPatch(t, srv, nil, testConsoleHost, "", map[string]any{"adminLANAddress": ""}); got.code != http.StatusOK ||
		got.field.Status != applyRestart || !got.restart {
		t.Errorf("an off whose line another writer put back after the save: %+v", got)
	}
}

// TestAnEmptyLineIsNoLine: an off over bridge.yaml's empty adminLANAddress
// line is answered as over no line, unchanged, asking for no restart, and
// says that the line goes, which it does.
func TestAnEmptyLineIsNoLine(t *testing.T) {
	srv, cfgPath := newLANSwitchServer(t, "", "adminLANAddress: \"\"\n", lanSwitchBox(lanSwitchA+"/24"))
	got := lanSwitchPatch(t, srv, nil, testConsoleHost, "", map[string]any{"adminLANAddress": ""})
	if got.code != http.StatusOK || got.field.Status != applyUnchanged || got.restart || !strings.Contains(got.field.Reason, "empty adminLANAddress line") {
		t.Errorf("an off over an empty line: %+v", got)
	}
	if k := lanSwitchKey(t, cfgPath); k.InFile() {
		t.Errorf("the empty line stayed: %+v", k)
	}
}

// TestTheChoicesAreAListNeverNull: the switch's choices go out as a list,
// empty where the box offers none, never null and never left out.
func TestTheChoicesAreAListNeverNull(t *testing.T) {
	srv, _ := newLANSwitchServer(t, "", "", lanSwitchBox())
	rr := serveTo(srv, loopbackRequest(http.MethodGet, "/api/settings", testConsoleHost, nil))
	var got struct {
		ConsoleLAN map[string]json.RawMessage `json:"consoleLAN"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil || string(got.ConsoleLAN["choices"]) != "[]" {
		t.Errorf("the choices: %q (%v)", got.ConsoleLAN["choices"], err)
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
// switch would not offer in the save's turn, one the box does not hold or one
// on a tunnel, is refused, 400 validate, naming no value, and any while the
// box cannot be read is refused in the switch's sentence for it; the file and
// the live config are untouched, and off is taken whatever the box says.
func TestASaveTakesOnlyAnAddressTheSwitchOffers(t *testing.T) {
	tunnel := func() ([]consolelan.Interface, error) {
		return []consolelan.Interface{lanSwitchIface("en-test", 7, net.FlagBroadcast, lanSwitchA+"/24"),
			lanSwitchIface("tun0", 9, net.FlagPointToPoint, lanSwitchC+"/24")}, nil
	}
	unreadable := func() ([]consolelan.Interface, error) { return nil, errors.New("netlink refused") }
	for _, c := range []struct {
		name, v, why string
		read         func() ([]consolelan.Interface, error)
	}{
		{"an address the box does not hold", lanSwitchB, "", lanSwitchBox(lanSwitchA + "/24")},
		{"an address on a tunnel", lanSwitchC, "", tunnel},
		{"the box unreadable", lanSwitchA, lanWhyUnread, unreadable},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, cfgPath := newLANSwitchServer(t, "", "", c.read)
			before, err := os.ReadFile(cfgPath)
			if err != nil {
				t.Fatal(err)
			}
			got := lanSwitchPatch(t, srv, nil, testConsoleHost, "", map[string]any{"adminLANAddress": c.v})
			refused := got.code == http.StatusBadRequest && got.err == "validate" && strings.Contains(got.message, "adminLANAddress")
			if c.why != "" {
				refused = lanSwitchUnavailable(got, c.why)
			}
			if !refused || strings.Contains(got.message, c.v) {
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
// 0, written 0 or 00, which the field's check reads as one number, the switch
// offers no address, cannot be moved and says the console needs a fixed
// port, and a save of an address is refused in that sentence.
func TestAPortZeroInstallIsOfferedNothingAndToldWhy(t *testing.T) {
	for _, admin := range []string{"127.0.0.1:0", "127.0.0.1:00"} {
		if config.ValidateConsoleLANAddress(config.ConsoleLANField, lanSwitchA, admin) == nil {
			t.Errorf("the field's check takes an address beside %s", admin)
		}
		srv, cfgPath := newLANSwitchServer(t, "", "", lanSwitchBox(lanSwitchA+"/24"))
		lanSwitchEdit(t, srv, cfgPath, "adminAddress: 127.0.0.1:7789", "adminAddress: "+admin)
		shown := lanSwitchGet(t, srv, nil, testConsoleHost)
		if shown == nil || len(shown.Choices) != 0 || shown.Usable || shown.Status != lanWhyPortZero {
			t.Errorf("beside %s: %+v", admin, shown)
		}
		if st := lanSwitchPageState(t, pageOn(t, srv, "/settings", false), true); st["disabled"] != true {
			t.Errorf("beside %s the switch can be turned on: %v", admin, st)
		}
		if got := lanSwitchPatch(t, srv, nil, testConsoleHost, "", map[string]any{"adminLANAddress": lanSwitchA}); !lanSwitchUnavailable(got, lanWhyPortZero) {
			t.Errorf("beside %s, a save: %+v", admin, got)
		}
	}
}

// TestWindowsChoicesAreJudgedWithItsTable: on Windows an address is offered
// only where the strong host table the socket's reading judges takes it
// (consoleLAN.read through JudgeStrongHost); where the table is weak, or
// cannot be read, none is offered, and the page says which.
func TestWindowsChoicesAreJudgedWithItsTable(t *testing.T) {
	ifs := []consolelan.Interface{lanSwitchIface("eth0", 2, net.FlagBroadcast, lanSwitchA+"/24"),
		lanSwitchIface("wlan0", 3, net.FlagBroadcast, "192.168.50.7/24")}
	strong := consolelan.Table{{Index: 2}, {Index: 3}}
	weak := consolelan.Table{{Index: 2}, {Index: 3, WeakHostSend: true}}
	tableOf := func(t consolelan.Table, err error) func(bool) (consolelan.Table, error) {
		return func(bool) (consolelan.Table, error) { return t, err }
	}
	for _, c := range []struct {
		name  string
		table func(bool) (consolelan.Table, error)
		want  []string
		why   string
	}{
		{"every interface strong", tableOf(strong, nil), []string{lanSwitchA, "192.168.50.7"}, ""},
		{"one interface weak", tableOf(weak, nil), []string{}, lanWhyHost},
		{"the table unreadable", tableOf(nil, errors.New("access denied")), []string{}, lanWhyTable},
	} {
		if got, why := consoleLANChoices(ifs, "windows", "", c.table); !reflect.DeepEqual(got, c.want) || why != c.why {
			t.Errorf("%s: %v (%q), want %v (%q)", c.name, got, why, c.want, c.why)
		}
		srv, _ := newLANSwitchServer(t, "", "", func() ([]consolelan.Interface, error) { return ifs, nil })
		srv.deps.ConsoleLANGOOS, srv.deps.ConsoleLANHostTable = "windows", c.table
		if shown := lanSwitchGet(t, srv, nil, testConsoleHost); shown == nil || !reflect.DeepEqual(shown.Choices, c.want) ||
			!strings.Contains(shown.Status, c.why) {
			t.Errorf("Windows, %s: %+v", c.name, shown)
		}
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
	if shown := lanSwitchGet(t, srv, nil, testConsoleHost); shown == nil || shown.Address != "fd12::20" ||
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
// the switch, which the node runs call directly: initSettings wires it, Save's
// submit sends buildSettingsPayload's body, which carries no switch, and once
// the bridge has taken that save, Save draws the switch again with the redraw
// the wiring hands it (F5).
func TestTheSettingsPageWiresTheSwitch(t *testing.T) {
	body := stripJSComments(extractJSFunction(t, readConsoleJS(t, "static/app.js"), "initSettings"))
	for _, want := range []string{"const lanDraw = wireConsoleLANSwitch();", "const body = buildSettingsPayload(form, fd, enrichBases);",
		`await API.patch("/api/settings", body);`, "void lanDraw?.();"} {
		if !strings.Contains(body, want) {
			t.Errorf("initSettings has no %s", want)
		}
	}
	if save, draw := strings.Index(body, `await API.patch("/api/settings", body);`), strings.Index(body, "void lanDraw?.();"); draw < save {
		t.Error("Save draws the switch again before its save is taken")
	}
}

// TestTheSwitchSavesOneRequestAtATime runs the switch under node: while a
// save is out both the switch and the select are disabled, and a save that
// lands keeps the address it sent, so one that fails after it puts back that
// address, whatever the select showed.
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
// under node: with the file's address gone and one other offered, the select
// shows its placeholder, so picking that address is a change, which saves
// it, the select drawn again with that address alone behind the placeholder,
// and the switch checked with the placeholder still chosen sends nothing
// and says to choose an address; with none offered, off saves and the switch
// can then no longer be moved, saying the stop and the start an unsupervised
// bridge needs; and the switch draws itself again from the bridge after every
// answer, a refusal's included: the last address gone before an off reaches
// the save's turn or after the save, or before an on, leaves the switch off,
// unmovable and with no address to choose, its select drawn again with the
// placeholder alone, and a pick while the switch is off
// sends nothing.
func TestAGoneAddressMovesToTheOneOfferedAndAnEmptyBoxStaysOff(t *testing.T) {
	t.Run("one other offered", func(t *testing.T) {
		srv, cfgPath := newLANSwitchServer(t, "", "adminLANAddress: \""+lanSwitchA+"\"\n", lanSwitchBox(lanSwitchB+"/24"))
		if st := lanSwitchPageState(t, pageOn(t, srv, "/settings", false), true); st["address"] != "" || st["select"] != true || st["on"] != true {
			t.Fatalf("the page: %v", st)
		}
		got := runLANSwitch(t, srv, cfgPath, true, nil, []lanSwitchStep{{Kind: "pick", Address: lanSwitchB, Confirm: true}})
		if s := got[0]; !reflect.DeepEqual(s.Sent, []string{`{"adminLANAddress":"` + lanSwitchB + `"}`}) ||
			s.key(t) != (config.LANKey{State: config.LANKeyAddress, Address: lanSwitchB}) ||
			!reflect.DeepEqual(s.Options, []string{"", lanSwitchB}) || s.Address != lanSwitchB {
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
		if s := got[0]; s.key(t).InFile() || s.On || !s.OnDisabled || !s.ControlsHidden ||
			!strings.Contains(s.Message, "Stop now is at the foot of this page; then start the bridge again") {
			t.Errorf("off with none offered: %+v", s)
		}
	})
	for _, c := range []struct {
		name, line string
		after      bool
		steps      []lanSwitchStep
	}{
		{"the last address gone before off reaches the save", "adminLANAddress: \"" + lanSwitchA + "\"\n", false,
			[]lanSwitchStep{{Kind: "check", On: false, Confirm: true}}},
		{"the last address gone once off is saved", "adminLANAddress: \"" + lanSwitchA + "\"\n", true,
			[]lanSwitchStep{{Kind: "check", On: false, Confirm: true}}},
		{"the last address gone before on reaches the save", "", false,
			[]lanSwitchStep{{Kind: "pick", Address: lanSwitchA}, {Kind: "check", On: true, Confirm: true}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			box := &lanSwitchLiveBox{addrs: []string{lanSwitchA + "/24"}}
			srv, cfgPath := newLANSwitchServer(t, "", c.line, box.read)
			state := lanSwitchPageState(t, pageOn(t, srv, "/settings", false), true)
			if c.after {
				srv.testAfterSettingsSave = func() { box.set() }
			} else {
				box.set()
			}
			got := runLANSwitchOn(t, srv, cfgPath, state, nil, c.steps)
			last := got[len(got)-1]
			if last.On || !last.OnDisabled || !last.ControlsHidden || !last.PickHidden || !reflect.DeepEqual(last.Options, []string{""}) ||
				last.key(t).InFile() {
				t.Errorf("the switch after the last address went: %+v", last)
			}
			if len(got) > 1 && (len(got[0].Sent) != 0 || !strings.Contains(last.Message, "Save failed: "+lanWhyNone)) {
				t.Errorf("a pick while off, then an on with no address offered: %+v, then %+v", got[0], last)
			}
		})
	}
}

// TestTheSwitchSavesThePortItConfirmed runs the switch under node: a page
// drawn at the console's port 7789, whose port another tab then saved as
// 7790, asks to have the bridge try the address at 7789, and that save is
// refused, nothing written, and the switch, drawn again from the bridge, is
// withdrawn in the one fixed sentence: until the bridge restarts, the next
// start's console is not the one running. Before the switch was offered only
// where the next start's console is the one running (F5), the redrawn switch
// asked again at 7790 and took that save: a save the running console's
// listener does not yet answer at. And a save confirming a port the next start
// does not use, a page another start of the bridge drew, is refused in its own
// sentence.
func TestTheSwitchSavesThePortItConfirmed(t *testing.T) {
	srv, cfgPath := newLANSwitchServer(t, "", "", lanSwitchBox(lanSwitchA+"/24"))
	state := lanSwitchPageState(t, pageOn(t, srv, "/settings", false), true)
	if got := lanSwitchPatch(t, srv, nil, testConsoleHost, "", map[string]any{"adminAddress": "127.0.0.1:7790"}); got.code != http.StatusOK {
		t.Fatalf("the other tab's port: %+v", got)
	}
	got := runLANSwitchOn(t, srv, cfgPath, state, nil, []lanSwitchStep{
		{Kind: "pick", Address: lanSwitchA},
		{Kind: "check", On: true, Confirm: true},
	})
	if s := got[1]; !strings.Contains(strings.Join(s.Confirms, ""), "http://"+lanSwitchA+":7789") ||
		!strings.Contains(s.Message, lanWhyStaged) || s.key(t).InFile() || !s.ControlsHidden || !s.OnDisabled {
		t.Errorf("the save the other tab's port left unconfirmed: %+v", s)
	}
	other, otherPath := newLANSwitchServer(t, "", "", lanSwitchBox(lanSwitchA+"/24"))
	if got := lanSwitchPatchTo(t, other, nil, testConsoleHost, "", "/api/settings?consoleLANPort=7790",
		map[string]any{"adminLANAddress": lanSwitchA}); !lanSwitchUnavailable(got, lanWhyPort) || lanSwitchKey(t, otherPath).InFile() {
		t.Errorf("a save confirming a port the next start does not use: %+v", got)
	}
}
