package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/consolelan"
)

// The Settings switch for the console on the home network (backlog B1106),
// through the real serve: its save writes bridge.yaml and the running
// bridge keeps the socket its start built until it restarts, in both
// directions, and both doctors say after each save what the file holds and
// what the next start does.

// lanSwitchSave sends the switch's save, PATCH /api/settings with address,
// to s's loopback socket, as the Settings page does, confirming the console's
// port, and answers the status its report gives the field.
func lanSwitchSave(t *testing.T, s *lanServe, address string) string {
	t.Helper()
	ctx, cancel := lanWaitContext(s, serveGiveUpTime(t))
	defer cancel()
	body, err := json.Marshal(map[string]string{"adminLANAddress": address})
	if err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(s.admin)
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, "http://"+s.admin+"/api/settings?consoleLANPort="+port, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var got struct {
		Fields map[string]struct{ Status, Reason string } `json:"fields"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH /api/settings %s: %d %v", body, resp.StatusCode, err)
	}
	return got.Fields["adminLANAddress"].Status
}

// lanSwitchFileKey is cfg's adminLANAddress key as the file reads now.
func lanSwitchFileKey(t *testing.T, cfg string) config.LANKey {
	t.Helper()
	raw, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	k, err := config.LANKeyOf(raw)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// restartLANServe stops s and starts serve again over its config, on the
// admin port it had, over box: a restart of the bridge.
func restartLANServe(t *testing.T, s *lanServe, box *serveBox) *lanServe {
	t.Helper()
	s.stop(t)
	ln, err := net.Listen("tcp4", s.admin)
	if err != nil {
		t.Skipf("the admin port could not be bound again: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	return startLANServe(t, s.cfgPath, ln, box)
}

// lanSwitchDoctor is each doctor's line name over s: the console's own
// doctor's, then bridge doctor's, each its status and its text.
func lanSwitchDoctor(t *testing.T, s *lanServe, name string) (console, cli [2]string) {
	t.Helper()
	console[0], console[1] = consoleDoctorLine(t, s, name)
	cli[0], cli[1] = runDoctorJSON(t, s.cfgPath, name)
	return console, cli
}

// lanOff holds for a home-network socket off: no plan, or one with no
// address.
func lanOff(st consolelan.State) bool { return st.State == consolelan.StateOff }

// TestTheSettingsSwitchClosesTheConsoleOnTheHomeNetworkAtTheNextStart: the
// switch turned off while the socket listens takes the key out of the file,
// reported restart; a page open on the home network still gets its answers
// until the bridge stops; both doctors say that the file holds no key now
// and that the next start serves the console on this machine alone, and
// give no rollback line, while the old socket still serves; and after a
// restart nothing listens on the home network, the old address answers
// nothing, and neither doctor has a home-network line.
func TestTheSettingsSwitchClosesTheConsoleOnTheHomeNetworkAtTheNextStart(t *testing.T) {
	t.Setenv("BRIDGE_ADMIN_LAN_ADDRESS", "")
	adminLn := holdAdmin(t)
	port := lanPortOf(t, adminLn)
	cfg := writeConsoleLANConfig(t, t.TempDir(), adminLn.Addr().String(), "adminLANAddress: \""+serveLANAddr+"\"\n")
	box := newServeBox(serveLANAddr + "/24")
	s := startLANServe(t, cfg, adminLn, box)
	defer s.stop(t)
	waitLANState(t, s, "listening", lanListening)
	if got := lanSwitchSave(t, s, ""); got != "restart" {
		t.Fatalf("off: the field's status %q, want restart", got)
	}
	if k := lanSwitchFileKey(t, cfg); k.InFile() {
		t.Fatalf("off left the key in the file: %+v", k)
	}
	requireLANServes(t, box, serveLANAddr, port)
	if st := s.console(t); st.State != consolelan.StateListening {
		t.Errorf("the running socket after off: %+v", st)
	}
	console, cli := lanSwitchDoctor(t, s, "console-lan")
	for _, line := range [][2]string{console, cli} {
		if line[0] != "warn" || !strings.Contains(line[1], "bridge.yaml holds no adminLANAddress now") ||
			!strings.Contains(line[1], "the next start serves the console on this machine only") {
			t.Errorf("console-lan after off: %q", line)
		}
	}
	if console, cli := lanSwitchDoctor(t, s, "console-lan-rollback"); console[0] != "" || cli[0] != "" {
		t.Errorf("console-lan-rollback after off, the key gone and the old socket serving: %q %q", console, cli)
	}

	s2 := restartLANServe(t, s, newServeBox(serveLANAddr+"/24"))
	defer s2.stop(t)
	waitLANState(t, s2, "off", lanOff)
	if s2.box.count() != 0 {
		t.Error("the next start bound a home-network socket")
	}
	if resp, err := box.client(t, "192.168.88.5").Get("http://" + serveLANAddr + ":" + port + "/api/stats"); err == nil {
		_ = resp.Body.Close()
		t.Errorf("the old home-network socket still answers after the restart: %d", resp.StatusCode)
	}
	for _, name := range []string{"console-lan", "console-lan-rollback"} {
		if console, cli := lanSwitchDoctor(t, s2, name); console[0] != "" || cli[0] != "" {
			t.Errorf("%s after the restart, fully off: %q %q", name, console, cli)
		}
	}
}

// TestTheSettingsSwitchOpensTheConsoleOnTheHomeNetworkAtTheNextStart: the
// switch offers the box's address, as serve reads the box; turned on, the
// address goes into the file, reported restart, and nothing listens on the
// home network before the restart; both doctors say the file's address now,
// that the next start binds it, and what the key costs the rollback; and
// after a restart over a box that does not hold the address yet the socket
// waits, binds once the box holds it, and answers there.
func TestTheSettingsSwitchOpensTheConsoleOnTheHomeNetworkAtTheNextStart(t *testing.T) {
	t.Setenv("BRIDGE_ADMIN_LAN_ADDRESS", "")
	adminLn := holdAdmin(t)
	port := lanPortOf(t, adminLn)
	cfg := writeConsoleLANConfig(t, t.TempDir(), adminLn.Addr().String(), "")
	box := newServeBox(serveLANAddr + "/24")
	s := startLANServe(t, cfg, adminLn, box)
	defer s.stop(t)
	waitLANState(t, s, "off", lanOff)
	func() {
		ctx, cancel := lanWaitContext(s, serveGiveUpTime(t))
		defer cancel()
		var settings struct {
			ConsoleLAN *struct {
				Address string   `json:"address"`
				Choices []string `json:"choices"`
			} `json:"consoleLAN"`
		}
		if err := fetchAdminJSON(ctx, s.admin, "/api/settings", &settings); err != nil {
			t.Fatal(err)
		}
		if settings.ConsoleLAN == nil || settings.ConsoleLAN.Address != "" || !reflect.DeepEqual(settings.ConsoleLAN.Choices, []string{serveLANAddr}) {
			t.Fatalf("the switch serve offers: %+v", settings.ConsoleLAN)
		}
	}()
	if got := lanSwitchSave(t, s, serveLANAddr); got != "restart" {
		t.Fatalf("on: the field's status %q, want restart", got)
	}
	if k := lanSwitchFileKey(t, cfg); k.State != config.LANKeyAddress || k.Address != serveLANAddr {
		t.Fatalf("the file after on: %+v", k)
	}
	if st := s.console(t); st.State != consolelan.StateOff || box.count() != 0 {
		t.Errorf("the switch opened a socket before the restart: %+v, %d listeners", st, box.count())
	}
	console, cli := lanSwitchDoctor(t, s, "console-lan")
	for _, line := range [][2]string{console, cli} {
		if line[0] != "warn" || !strings.Contains(line[1], "bridge.yaml's adminLANAddress is "+serveLANAddr+" now") ||
			!strings.Contains(line[1], "the next start binds "+serveLANAddr) {
			t.Errorf("console-lan after on: %q", line)
		}
	}
	rbConsole, rbCLI := lanSwitchDoctor(t, s, "console-lan-rollback")
	for _, line := range [][2]string{rbConsole, rbCLI} {
		if line[0] != "warn" || !strings.Contains(line[1], "0.2.3 and earlier refuse this file") {
			t.Errorf("console-lan-rollback after on: %q", line)
		}
	}

	box2 := newServeBox("192.168.88.21/24")
	s2 := restartLANServe(t, s, box2)
	defer s2.stop(t)
	waitLANState(t, s2, "waiting, the address not on the box", lanWaitingFor(consolelan.ReasonAddressNotOnBox))
	box2.setAddrs(serveLANAddr + "/24")
	select {
	case s2.tick <- time.Now():
	case <-s2.served.exited:
		t.Fatalf("serve exited before the plan's loop took the tick; stderr=%s", s2.served.stderr.String())
	case <-serveGiveUp(t):
		t.Fatal("the plan's loop took no tick")
	}
	waitLANState(t, s2, "listening", lanListening)
	requireLANServes(t, box2, serveLANAddr, port)
	if console, _ := lanSwitchDoctor(t, s2, "console-lan"); !strings.Contains(console[1], "answers on the home network at http://"+serveLANAddr+":"+port) {
		t.Errorf("console-lan after the restart: %q", console)
	}
}

// TestServeJudgesTheSwitchsChoicesWithItsOwnTable: serve hands the Settings
// switch its own reading of the box, its platform and its Windows interface
// table (admin.Deps), so on Windows the switch offers the box's address only
// while every interface keeps the strong host model, and an empty list where
// one is weak.
func TestServeJudgesTheSwitchsChoicesWithItsOwnTable(t *testing.T) {
	t.Setenv("BRIDGE_ADMIN_LAN_ADDRESS", "")
	for _, c := range []struct {
		name  string
		table consolelan.Table
		want  []string
	}{
		{"every interface strong", consolelan.Table{{Index: 41}}, []string{serveLANAddr}},
		{"one interface weak", consolelan.Table{{Index: 41, WeakHostReceive: true}}, []string{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			adminLn := holdAdmin(t)
			cfg := writeConsoleLANConfig(t, t.TempDir(), adminLn.Addr().String(), "")
			box := newServeBox(serveLANAddr + "/24")
			seams := box.seams(make(chan time.Time))
			seams.goos, seams.hostTable = "windows", func(bool) (consolelan.Table, error) { return c.table, nil }
			opts := serveOpts{configPath: cfg, adminListener: adminLn, tailscaleCLI: noTailscaleCLI(), consoleLAN: seams}
			s := &lanServe{admin: adminLn.Addr().String(), cfgPath: cfg, box: box}
			s.served = launchServe(t, func(ctx context.Context, stdout, stderr io.Writer) int {
				return runServe(ctx, opts, stdout, stderr)
			})
			defer s.stop(t)
			ctx, cancel := lanWaitContext(s, serveGiveUpTime(t))
			defer cancel()
			var settings struct {
				ConsoleLAN *struct {
					Choices []string `json:"choices"`
				} `json:"consoleLAN"`
			}
			if err := fetchAdminJSON(ctx, s.admin, "/api/settings", &settings); err != nil {
				t.Fatal(err)
			}
			if settings.ConsoleLAN == nil || !reflect.DeepEqual(settings.ConsoleLAN.Choices, c.want) {
				t.Errorf("the switch serve offers: %+v, want %v", settings.ConsoleLAN, c.want)
			}
		})
	}
}
