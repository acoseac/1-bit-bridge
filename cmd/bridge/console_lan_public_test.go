package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/admin"
	"github.com/acoseac/1-bit-bridge/internal/consolelan"
)

// TestThePublicModeDoctorsGiveTheWay: over a public-mode config whose console
// binds every interface behind its login, bridge doctor prints console-lan,
// the running bridge not asked, and the console's doctor prints it from its
// own socket, off, each with the way and neither with a rollback line. The
// way and its check speak of the socket adminLANAddress or
// BRIDGE_ADMIN_LAN_ADDRESS opens with no password alone, never of the
// console as a whole, so they stay true beside the public bind.
func TestThePublicModeDoctorsGiveTheWay(t *testing.T) {
	t.Setenv("BRIDGE_ADMIN_LAN_ADDRESS", "")
	dir := t.TempDir()
	lib := filepath.Join(dir, "Music")
	if err := os.MkdirAll(lib, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dir, "bridge.yaml")
	body := "libraryRoots:\n  - " + lib + "\ndataDir: " + filepath.Join(dir, "data") + "\n" +
		"listenAddress: \"0.0.0.0:7788\"\nadminAddress: \"0.0.0.0:7789\"\n" +
		"deployment:\n  mode: public\n  adminTLSTerminatedByProxy: true\nautocert:\n  domain: bridge.example.com\n"
	if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	printed, checks := lanDoctorReports(t, cfg)
	if c := checks["config-file"]; c.Status != "ok" {
		t.Fatalf("precondition: the public config does not load: %+v", c)
	}
	requireLANLine(t, printed, checks, "ok", "the running bridge was not asked where its console answers")
	if _, ok := checks["console-lan-rollback"]; ok {
		t.Errorf("bridge doctor over a public config has a rollback line: %+v", checks["console-lan-rollback"])
	}
	off := func() (admin.ConsoleLANState, int) { return (*admin.Server)(nil).ConsoleLAN(), 7789 }
	served := map[string]jsonDoctorCheck{}
	for _, c := range adminDoctorRunnerForServing(cfg, nil, nil, servingDACHost(hostTrees, nil), hostLogs(), off, nil)(context.Background()).Checks {
		served[c.Name] = jsonDoctorCheck{Name: c.Name, Status: c.Status, Summary: c.Summary, Hint: c.Hint}
	}
	requireLANLine(t, "", served, "ok", lanOffFact)
	if _, ok := served["console-lan-rollback"]; ok {
		t.Errorf("the console's doctor over a public config has a rollback line: %+v", served["console-lan-rollback"])
	}
	way := consolelan.TurnOff()
	if !strings.Contains(way, "holds no console socket opened by adminLANAddress or BRIDGE_ADMIN_LAN_ADDRESS, the one that answers with no password") {
		t.Errorf("the check does not say which socket it speaks of: %q", way)
	}
	for _, claim := range []string{"off the home network", "nothing on the home network", "on this machine only"} {
		if strings.Contains(way, claim) {
			t.Errorf("the way says %q of the console as a whole: %q", claim, way)
		}
	}
}
