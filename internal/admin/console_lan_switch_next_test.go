package admin

import (
	"encoding/base64"
	"errors"
	"html"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/consolelan"
)

// The switch offered only where its state is the next start's (backlog
// B1106): the address that start decodes, a console it runs in the posture,
// for the owner and at the address this bridge started with, a save of the
// switch's field alone with the port its page confirmed, a save the bridge
// took drawn as taken whatever the reading after it, and the failure the
// save's own turn met the one it answers.

// lanSwitchStatusRe is the switch's status line in a rendered page.
var lanSwitchStatusRe = regexp.MustCompile(`(?s)id="console-lan-status">(.*?)</p>`)

// lanSwitchPageHasNoSwitch fails t unless the Settings page srv renders now,
// and GET /api/settings, say why alone of the switch: no switch, no select, no
// word of where the next start answers, the status line the one fixed
// sentence.
func lanSwitchPageHasNoSwitch(t *testing.T, srv *Server, why string) {
	t.Helper()
	page := pageOn(t, srv, "/settings", false)
	for _, absent := range []string{`id="console-lan-on"`, `id="console-lan-address"`, `id="console-lan-controls"`, "on this machine only"} {
		if strings.Contains(page, absent) {
			t.Errorf("the page offers %s where the switch is withdrawn", absent)
		}
	}
	if m := lanSwitchStatusRe.FindStringSubmatch(page); m == nil || strings.TrimSpace(html.UnescapeString(m[1])) != why {
		t.Errorf("the page's status line is %q, want %q", m, why)
	}
	if shown := lanSwitchGet(t, srv, nil, testConsoleHost); shown == nil || shown.Usable || shown.Status != why {
		t.Errorf("the switch: %+v", shown)
	}
}

// lanSwitchDecodes fails t unless the next start decodes want as the
// console's home-network address from the config file at cfgPath.
func lanSwitchDecodes(t *testing.T, cfgPath, want string) {
	t.Helper()
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	next, err := config.LoadsAtNextStart(cfgPath, raw)
	if err != nil {
		t.Fatalf("the next start refuses the file: %v", err)
	}
	if next.AdminLANAddress != want {
		t.Fatalf("the next start decodes %q, want %q", next.AdminLANAddress, want)
	}
}

// lanSwitchFileUnchanged fails t unless the config file at cfgPath holds
// before's bytes.
func lanSwitchFileUnchanged(t *testing.T, cfgPath string, before []byte, what string) {
	t.Helper()
	if after, err := os.ReadFile(cfgPath); err != nil || string(after) != string(before) {
		t.Errorf("%s changed the file (%v):\n%s", what, err, after)
	}
}

// TestTheSwitchReadsTheAddressTheNextStartDecodes: bridge.yaml's
// adminLANAddress as a !!binary scalar, which the next start decodes to an
// address of the box, draws the switch on at that address, and a save of it
// answers unchanged; and, from another such file, an off as its first write
// takes the key out and asks for the restart (F3).
func TestTheSwitchReadsTheAddressTheNextStartDecodes(t *testing.T) {
	line := "adminLANAddress: !!binary " + base64.StdEncoding.EncodeToString([]byte(lanSwitchA)) + "\n"
	t.Run("on at the address it decodes", func(t *testing.T) {
		srv, cfgPath := newLANSwitchServer(t, "", line, lanSwitchBox(lanSwitchA+"/24"))
		lanSwitchDecodes(t, cfgPath, lanSwitchA)
		if shown := lanSwitchGet(t, srv, nil, testConsoleHost); shown == nil || shown.Address != lanSwitchA || !shown.Usable ||
			!strings.Contains(shown.Status, "tries to open the console at http://"+lanSwitchA+":7789.") {
			t.Errorf("the switch: %+v", shown)
		}
		if st := lanSwitchPageState(t, pageOn(t, srv, "/settings", false), true); st["on"] != true || st["address"] != lanSwitchA {
			t.Errorf("the page: %v", st)
		}
		if got := lanSwitchPatch(t, srv, nil, testConsoleHost, "", map[string]any{"adminLANAddress": lanSwitchA}); got.code != http.StatusOK ||
			got.field.Status != applyUnchanged || got.restart {
			t.Errorf("a save of the address it decodes: %+v", got)
		}
	})
	t.Run("off as the first write", func(t *testing.T) {
		srv, cfgPath := newLANSwitchServer(t, "", line, lanSwitchBox(lanSwitchA+"/24"))
		lanSwitchDecodes(t, cfgPath, lanSwitchA)
		if got := lanSwitchPatch(t, srv, nil, testConsoleHost, "", map[string]any{"adminLANAddress": ""}); got.code != http.StatusOK ||
			got.field.Status != applyRestart || !got.restart {
			t.Errorf("off: %+v", got)
		}
		if k := lanSwitchKey(t, cfgPath); k.InFile() {
			t.Errorf("off left the key: %+v", k)
		}
		lanSwitchDecodes(t, cfgPath, "")
	})
}

// TestTheSwitchIsOfferedOnlyWhereTheNextStartsConsoleIsTheOneRunning: where
// another writer changed bridge.yaml on disk alone, so that the next start's
// console is not the one running (public mode at the same host and port, the
// setting the control plane's, another loopback host at the same port), the
// running console still loopback and the operator's at 127.0.0.1:7789, the
// switch is withdrawn: the page says the fixed sentence alone, and a save of
// it, on or off, is refused in that sentence, nothing written (F5).
func TestTheSwitchIsOfferedOnlyWhereTheNextStartsConsoleIsTheOneRunning(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(*config.Config)
	}{
		{"public mode at the same host and port", func(c *config.Config) {
			c.Deployment.Mode, c.Deployment.AdminTLSTerminatedByProxy, c.Autocert.Domain = "public", true, "bridge.example.com"
		}},
		{"the setting the control plane's", func(c *config.Config) { c.Deployment.ManagedSettings = []string{"adminLANAddress"} }},
		{"another loopback host at the same port", func(c *config.Config) { c.AdminAddress = "localhost:7789" }},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, cfgPath := newLANSwitchServer(t, "", "", lanSwitchBox(lanSwitchA+"/24"))
			staged := config.Clone(srv.deps.CfgHolder.Load())
			c.change(staged)
			if err := saveConfigAt(staged, cfgPath); err != nil { // the disk alone: the holder keeps its boot read
				t.Fatal(err)
			}
			before, err := os.ReadFile(cfgPath)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := config.LoadsAtNextStart(cfgPath, before); err != nil {
				t.Fatalf("the next start refuses the file another writer left: %v", err)
			}
			if live := srv.deps.CfgHolder.Load(); live.IsPublic() || live.Deployment.IsManagedSettingOrImplied(config.ConsoleLANField) ||
				live.AdminAddress != "127.0.0.1:7789" {
				t.Fatalf("the running console is not the operator's loopback one at 127.0.0.1:7789: %+v", live.Deployment)
			}
			lanSwitchPageHasNoSwitch(t, srv, lanWhyStaged)
			for _, v := range []string{lanSwitchA, ""} {
				if got := lanSwitchPatch(t, srv, nil, testConsoleHost, "", map[string]any{"adminLANAddress": v}); !lanSwitchUnavailable(got, lanWhyStaged) {
					t.Errorf("a save of %q: %+v", v, got)
				}
			}
			lanSwitchFileUnchanged(t, cfgPath, before, "a refused save")
		})
	}
}

// TestASameTabSaveOfTheConsolesPortWithdrawsTheSwitchAtOnce runs the switch
// under node: a Save on its own page that moves the console's port draws the
// switch again from the bridge as it lands, before another click: withdrawn,
// the fixed sentence in its place (F5); and a later Save whose reading fails
// leaves it withdrawn.
func TestASameTabSaveOfTheConsolesPortWithdrawsTheSwitchAtOnce(t *testing.T) {
	srv, cfgPath := newLANSwitchServer(t, "", "", lanSwitchBox(lanSwitchA+"/24"))
	got := runLANSwitch(t, srv, cfgPath, true, nil, []lanSwitchStep{{Kind: "form", Body: map[string]any{"adminAddress": "127.0.0.1:7790"}},
		{Kind: "form", Body: map[string]any{"libraryName": "Renamed"}, GetFail: true}})
	if s := got[0]; !s.ControlsHidden || !s.OnDisabled || !strings.Contains(s.Message, lanWhyStaged) || strings.Contains(s.Message, "on this machine only") {
		t.Errorf("the switch after the Save: %+v", s)
	}
	if s := got[1]; !s.ControlsHidden || !s.OnDisabled || !strings.Contains(s.Message, "could not read the bridge's settings again") {
		t.Errorf("the switch after a Save whose reading failed: %+v", s)
	}
}

// TestAnOffOnlySwitchDrawsTheAddressThatReturns runs the switch under node: a
// switch on at an address the box no longer offers is drawn so it can be
// turned off, its select there and hidden; and where the address is back by
// the reading after that off, the select is drawn with it, which can be
// chosen and turned on (F9).
func TestAnOffOnlySwitchDrawsTheAddressThatReturns(t *testing.T) {
	box := &lanSwitchLiveBox{}
	srv, cfgPath := newLANSwitchServer(t, "", "adminLANAddress: \""+lanSwitchA+"\"\n", box.read)
	state := lanSwitchPageState(t, pageOn(t, srv, "/settings", false), true)
	if state["on"] != true || state["select"] != true || state["selectHidden"] != true {
		t.Fatalf("the page of a switch on at an address the box no longer offers: %v", state)
	}
	srv.testAfterSettingsSave = func() { box.set(lanSwitchA + "/24") }
	got := runLANSwitchOn(t, srv, cfgPath, state, nil, []lanSwitchStep{
		{Kind: "check", On: false, Confirm: true},
		{Kind: "pick", Address: lanSwitchA},
		{Kind: "check", On: true, Confirm: true},
	})
	if s := got[0]; s.On || s.key(t).InFile() || s.PickHidden || s.OnDisabled || s.ControlsHidden ||
		!reflect.DeepEqual(s.Options, []string{"", lanSwitchA}) {
		t.Errorf("off, the address back by the reading after it: %+v", s)
	}
	if s := got[1]; len(s.Sent) != 0 || s.Address != lanSwitchA {
		t.Errorf("the address chosen while off: %+v", s)
	}
	if s := got[2]; !s.On || s.key(t) != (config.LANKey{State: config.LANKeyAddress, Address: lanSwitchA}) {
		t.Errorf("on at the address back: %+v", s)
	}
}

// TestTheSwitchsSaveIsItsFieldAloneWithThePortItConfirmed: the save takes
// adminLANAddress only as its request's one member, an address only with the
// console's port its page confirmed: an address with no port or an empty one,
// the field beside another setting (the old port confirmed beside a new
// adminAddress, an off beside port 0), beside a member the settings do not
// have or a null one, the field null, and the field named in another case,
// which the decode takes as it, are 400, nothing written; an address
// whose confirmed port is not the next start's is 409 in the fixed sentence;
// an off alone needs no port; and each save taken is what the next start
// loads (F2).
func TestTheSwitchsSaveIsItsFieldAloneWithThePortItConfirmed(t *testing.T) {
	srv, cfgPath := newLANSwitchServer(t, "", "", lanSwitchBox(lanSwitchA+"/24"))
	before, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	on := map[string]any{"adminLANAddress": lanSwitchA}
	for _, c := range []struct {
		name, query string
		body        map[string]any
	}{
		{"an address with no port", "", on},
		{"an address with an empty port", "?consoleLANPort=", on},
		{"the old port confirmed beside a new adminAddress", "?consoleLANPort=7789", map[string]any{"adminAddress": "127.0.0.1:7790", "adminLANAddress": lanSwitchA}},
		{"an off beside port 0", "", map[string]any{"adminLANAddress": "", "adminAddress": "127.0.0.1:0"}},
		{"an address beside a member the settings do not have", "?consoleLANPort=7789", map[string]any{"adminLANAddress": lanSwitchA, "noSuchSetting": 1}},
		{"an address beside a null setting", "?consoleLANPort=7789", map[string]any{"adminLANAddress": lanSwitchA, "adminAddress": nil}},
		{"the field null", "?consoleLANPort=7789", map[string]any{"adminLANAddress": nil}},
		{"the field in another case beside a new adminAddress", "?consoleLANPort=7789", map[string]any{"AdminLANAddress": lanSwitchA, "adminAddress": "127.0.0.1:7790"}},
		{"the field in another case with no port", "", map[string]any{"ADMINLANADDRESS": lanSwitchA}},
	} {
		if got := lanSwitchPatchTo(t, srv, nil, testConsoleHost, "", "/api/settings"+c.query, c.body); got.code != http.StatusBadRequest || got.err != "validate" {
			t.Errorf("%s: %+v", c.name, got)
		}
		lanSwitchFileUnchanged(t, cfgPath, before, c.name)
	}
	if got := lanSwitchPatchTo(t, srv, nil, testConsoleHost, "", "/api/settings?consoleLANPort=7790", on); !lanSwitchUnavailable(got, lanWhyPort) {
		t.Errorf("an address confirmed at a port the next start does not use: %+v", got)
	}
	lanSwitchFileUnchanged(t, cfgPath, before, "an address confirmed at another port")
	if got := lanSwitchPatchTo(t, srv, nil, testConsoleHost, "", "/api/settings?consoleLANPort=7789", on); got.code != http.StatusOK || got.field.Status != applyRestart {
		t.Errorf("an address with its confirmed port: %+v", got)
	}
	lanSwitchDecodes(t, cfgPath, lanSwitchA)
	if got := lanSwitchPatchTo(t, srv, nil, testConsoleHost, "", "/api/settings", map[string]any{"adminLANAddress": ""}); got.code != http.StatusOK || got.field.Status != applyRestart {
		t.Errorf("an off alone, with no port: %+v", got)
	}
	lanSwitchDecodes(t, cfgPath, "")
}

// TestATakenSaveStaysDrawnWhereSettingsCannotBeReadAgain runs the switch under
// node: a save the bridge took, on or off, whose reading after it fails stays
// drawn as taken, the restart asked, saying the page could not read the
// settings again, while a save the bridge refused is drawn as it was before;
// a save whose answer was lost after the bridge took it, the reading after it
// failing too, is said unknown and the switch withheld, never drawn as it was
// before; and a reading that answers and withdraws the switch is drawn so,
// unlike one that fails (F1).
func TestATakenSaveStaysDrawnWhereSettingsCannotBeReadAgain(t *testing.T) {
	onAtA := config.LANKey{State: config.LANKeyAddress, Address: lanSwitchA}
	t.Run("on, then the reading fails", func(t *testing.T) {
		srv, cfgPath := newLANSwitchServer(t, "", "", lanSwitchBox(lanSwitchA+"/24"))
		got := runLANSwitch(t, srv, cfgPath, true, nil, []lanSwitchStep{{Kind: "pick", Address: lanSwitchA},
			{Kind: "check", On: true, Confirm: true, GetFail: true}})
		if s := got[1]; !s.On || s.Address != lanSwitchA || !s.RestartShown || s.ControlsHidden || s.OnDisabled ||
			!strings.Contains(s.Message, "could not read the bridge's settings again") || s.key(t) != onAtA {
			t.Errorf("on, its reading failed: %+v", s)
		}
	})
	t.Run("off, then the reading fails", func(t *testing.T) {
		srv, cfgPath := newLANSwitchServer(t, "", "adminLANAddress: \""+lanSwitchA+"\"\n", lanSwitchBox(lanSwitchA+"/24"))
		got := runLANSwitch(t, srv, cfgPath, true, nil, []lanSwitchStep{{Kind: "check", On: false, Confirm: true, GetFail: true}})
		if s := got[0]; s.On || !s.RestartShown || s.ControlsHidden || s.OnDisabled ||
			!strings.Contains(s.Message, "could not read the bridge's settings again") || s.key(t).InFile() {
			t.Errorf("off, its reading failed: %+v", s)
		}
	})
	t.Run("on refused, then the reading fails", func(t *testing.T) {
		box := &lanSwitchLiveBox{addrs: []string{lanSwitchA + "/24"}}
		srv, cfgPath := newLANSwitchServer(t, "", "", box.read)
		state := lanSwitchPageState(t, pageOn(t, srv, "/settings", false), true)
		box.set()
		got := runLANSwitchOn(t, srv, cfgPath, state, nil, []lanSwitchStep{{Kind: "pick", Address: lanSwitchA},
			{Kind: "check", On: true, Confirm: true, GetFail: true}})
		if s := got[1]; s.On || s.ControlsHidden || !strings.Contains(s.Message, "Save failed: "+lanWhyNone) ||
			!strings.Contains(s.Message, "could not read the bridge's settings again") || s.key(t).InFile() {
			t.Errorf("on refused, its reading failed: %+v", s)
		}
	})
	t.Run("on, its answer lost, then the reading fails", func(t *testing.T) {
		srv, cfgPath := newLANSwitchServer(t, "", "", lanSwitchBox(lanSwitchA+"/24"))
		got := runLANSwitch(t, srv, cfgPath, true, nil, []lanSwitchStep{{Kind: "pick", Address: lanSwitchA},
			{Kind: "check", On: true, Confirm: true, Drop: true, GetFail: true}})
		if s := got[1]; !s.ControlsHidden || !s.OnDisabled || !strings.Contains(s.Message, "is not known") ||
			strings.Contains(s.Message, "Saved") || s.key(t) != onAtA {
			t.Errorf("on, its answer lost and its reading failed: %+v", s)
		}
	})
	t.Run("on, then a reading that withdraws the switch", func(t *testing.T) {
		srv, cfgPath := newLANSwitchServer(t, "", "", lanSwitchBox(lanSwitchA+"/24"))
		srv.testAfterSettingsSave = func() {
			raw, err := os.ReadFile(cfgPath)
			if err == nil {
				err = os.WriteFile(cfgPath, []byte(strings.Replace(string(raw), "adminAddress: 127.0.0.1:7789", "adminAddress: 127.0.0.1:7790", 1)), 0o600)
			}
			if err != nil {
				t.Error(err)
			}
		}
		got := runLANSwitch(t, srv, cfgPath, true, nil, []lanSwitchStep{{Kind: "pick", Address: lanSwitchA},
			{Kind: "check", On: true, Confirm: true}})
		if s := got[1]; !s.ControlsHidden || !s.OnDisabled || !strings.Contains(s.Message, "Saved.") ||
			!strings.Contains(s.Message, lanWhyStaged) || strings.Contains(s.Message, "could not read") || s.key(t) != onAtA {
			t.Errorf("on, its reading withdrawing the switch: %+v", s)
		}
	})
}

// TestTheTurnsOwnFailureIsTheOneTheSaveAnswers: a save of the switch whose
// turn found bridge.yaml's bytes not decoding, or could not read them, is
// answered in the file's fixed sentence, though the file reads well just
// after the turn has let go; and a lock held past its wait and a write that
// fails keep the holder's own answers, nothing written (F6).
func TestTheTurnsOwnFailureIsTheOneTheSaveAnswers(t *testing.T) {
	on := map[string]any{"adminLANAddress": lanSwitchA}
	for _, c := range []struct {
		name string
		read func() ([]byte, error)
	}{
		{"bytes that do not decode", func() ([]byte, error) { return []byte("adminLANAddress: [\n"), nil }},
		{"a read that fails", func() ([]byte, error) { return nil, errors.New("the disk did not answer") }},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, cfgPath := newLANSwitchServer(t, "", "", lanSwitchBox(lanSwitchA+"/24"))
			before, err := os.ReadFile(cfgPath)
			if err != nil {
				t.Fatal(err)
			}
			var first sync.Once
			restore := config.SetTurnReadForTest(func(path string) (data []byte, err error) {
				hit := false
				first.Do(func() { hit = true })
				if hit {
					return c.read()
				}
				return os.ReadFile(path)
			})
			got := lanSwitchPatch(t, srv, nil, testConsoleHost, "", on)
			restore()
			if !lanSwitchUnavailable(got, lanWhyFile) {
				t.Errorf("the save: %+v", got)
			}
			lanSwitchFileUnchanged(t, cfgPath, before, "the save")
		})
	}
	t.Run("a lock held past its wait", func(t *testing.T) {
		srv, cfgPath := newLANSwitchServer(t, "", "", lanSwitchBox(lanSwitchA+"/24"))
		held, err := config.LockFile(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		got := lanSwitchPatch(t, srv, nil, testConsoleHost, "", on)
		held.Unlock()
		if got.code == http.StatusOK || got.err == "console-lan-unavailable" {
			t.Errorf("the save beside a held lock: %+v", got)
		}
		if k := lanSwitchKey(t, cfgPath); k.InFile() {
			t.Errorf("the save beside a held lock wrote %+v", k)
		}
	})
	t.Run("a write that fails", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("a directory this user cannot write needs a non-root POSIX user")
		}
		srv, cfgPath := newLANSwitchServer(t, "", "", lanSwitchBox(lanSwitchA+"/24"))
		dir := filepath.Dir(cfgPath)
		if err := os.Chmod(dir, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
		got := lanSwitchPatch(t, srv, nil, testConsoleHost, "", on)
		if got.code == http.StatusOK || got.err == "console-lan-unavailable" {
			t.Errorf("the save whose write failed: %+v", got)
		}
		if k := lanSwitchKey(t, cfgPath); k.InFile() {
			t.Errorf("the save whose write failed wrote %+v", k)
		}
	})
}

// TestAReadingNotWholeIsSaidApartFromATableThatCannotBeRead: on Windows a
// table that reads but has no row for an interface holding an address, a
// reading not whole, offers no address and says so in its own sentence, never
// that the table could not be read (F8).
func TestAReadingNotWholeIsSaidApartFromATableThatCannotBeRead(t *testing.T) {
	ifs := []consolelan.Interface{lanSwitchIface("eth0", 2, net.FlagBroadcast, lanSwitchA+"/24"),
		lanSwitchIface("wlan0", 3, net.FlagBroadcast, "192.168.50.7/24")}
	missing := func(bool) (consolelan.Table, error) { return consolelan.Table{{Index: 2}}, nil }
	if got, why := consoleLANChoices(ifs, "windows", "", missing); len(got) != 0 || why != lanWhyPartial {
		t.Errorf("a table with no row for wlan0: %v (%q), want none (%q)", got, why, lanWhyPartial)
	}
}
