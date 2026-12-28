package main

import (
	"path/filepath"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/doctor"
)

// TestThePortChecksAreHandedTheAddressesTheBridgeBinds pins, on every
// platform, where the two port checks get the addresses they ask for (backlog
// B1835). `bridge doctor` takes them from settings that load, as those spell
// them, and with no settings takes the defaults, which `bridge init` would
// write. Init takes them from the settings of the install it finds, and keeps
// the run's own where it finds none or where they do not load.
func TestThePortChecksAreHandedTheAddressesTheBridgeBinds(t *testing.T) {
	isolateConfigEnv(t)
	cfgDir := filepath.Join(t.TempDir(), "cfg")
	writeInstallConfig(t, cfgDir, testLibrary(t), "0.0.0.0:7801", "localhost:7802")
	brokenDir, _ := brokenInstall(t)

	// overInstall is what init hands its preflight over the install at dir, for
	// a run that writes 192.0.2.1:7803 and 127.0.0.2:7804.
	overInstall := func(dir string) doctor.Deps {
		d := initPreflightDeps(dir, filepath.Join(dir, "data"), nil, 7803, 7804, "192.0.2.1:7803", "127.0.0.2:7804")
		withExistingInstallDeps(&d, filepath.Join(dir, "bridge.yaml"))
		return d
	}
	for _, tc := range []struct {
		name       string
		d          doctor.Deps
		api, admin string
	}{
		{"doctor with no settings", buildDoctorDeps(""), config.DefaultListenAddress, config.DefaultAdminAddress},
		{"doctor over settings", buildDoctorDeps(filepath.Join(cfgDir, "bridge.yaml")), "0.0.0.0:7801", "localhost:7802"},
		{"init over settings", overInstall(cfgDir), "0.0.0.0:7801", "localhost:7802"},
		{"init over none", overInstall(t.TempDir()), "192.0.2.1:7803", "127.0.0.2:7804"},
		{"init over settings that do not load", overInstall(brokenDir), "192.0.2.1:7803", "127.0.0.2:7804"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.d.APIAddress != tc.api || tc.d.AdminAddress != tc.admin {
				t.Errorf("the checks ask for %q and %q, want %q and %q",
					tc.d.APIAddress, tc.d.AdminAddress, tc.api, tc.admin)
			}
			// Each address goes with the number graded beside it.
			if port, ok := configuredPort(tc.d.APIAddress); !ok || port != tc.d.APIPort {
				t.Errorf("port-api grades %d and asks for %q", tc.d.APIPort, tc.d.APIAddress)
			}
			if port, ok := configuredPort(tc.d.AdminAddress); !ok || port != tc.d.AdminPort {
				t.Errorf("port-admin grades %d and asks for %q", tc.d.AdminPort, tc.d.AdminAddress)
			}
		})
	}
}

// TestAddressARewriteBinds pins where init's preflight asks for a port of the
// install's on a rewrite: on the address the rewrite binds it on, which its
// listener in the same role gives where that one names the port, and the other
// listener only where that one does not.
func TestAddressARewriteBinds(t *testing.T) {
	const installed = "192.0.2.1:7001"
	for _, tc := range []struct {
		name, sameRole, otherRole, want string
	}{
		{"the listener keeps its port", ":7001", "127.0.0.1:7002", ":7001"},
		{"the other listener takes the port over", "127.0.0.1:7003", "0.0.0.0:7001", "0.0.0.0:7001"},
		{"both name the port", "127.0.0.1:7001", "127.0.0.2:7001", "127.0.0.1:7001"},
		{"the rewrite leaves the port", ":7003", "127.0.0.1:7002", installed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := addressARewriteBinds(installed, 7001, tc.sameRole, tc.otherRole); got != tc.want {
				t.Errorf("addressARewriteBinds(%q, 7001, %q, %q) = %q, want %q",
					installed, tc.sameRole, tc.otherRole, got, tc.want)
			}
		})
	}
}
