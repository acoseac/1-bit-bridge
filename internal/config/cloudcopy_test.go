package config

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// cloudCopy.enabled (backlog B2023): where its value comes from, what a save
// writes of it, and where the copying is offered.

const cloudCopyVar = "BRIDGE_CLOUD_COPY_ENABLED"

// TestTheCloudCopySwitchComesFromTheConfig: it is off unless somebody turns it
// on, in the file or in the environment, and a config saved without it does not
// name it, so that an older bridge can still read the file.
func TestTheCloudCopySwitchComesFromTheConfig(t *testing.T) {
	const on = "cloudCopy:\n  enabled: true\n"
	for _, tc := range []struct {
		name, line, env string
		want            bool
	}{
		{"not set", "", "", false},
		{"in the file", on, "", true},
		{"in the environment", "", "true", true},
		{"the environment over the file", on, "false", false},
		{"a variable that is neither", "", "yes", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, _ := writeConfig(t, "libraryRoots:\n  - {{LIBRARY_ROOT}}\n"+tc.line)
			if tc.env != "" {
				t.Setenv(cloudCopyVar, tc.env)
			}
			cfg, err := Load(path)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.CloudCopy.Enabled != tc.want {
				t.Errorf("cloudCopy.enabled is %v, want %v", cfg.CloudCopy.Enabled, tc.want)
			}
			if tc.line != "" || tc.want {
				return
			}
			if err := saveAt(cfg, path); err != nil {
				t.Fatal(err)
			}
			if saved, err := os.ReadFile(path); err != nil || strings.Contains(string(saved), "cloudCopy") {
				t.Errorf("a config without the switch is saved with it (%v):\n%s", err, saved)
			}
		})
	}
}

// requireFilesOwnCloudCopy has save write another setting into files that have and have not the
// switch, under each value of BRIDGE_CLOUD_COPY_ENABLED, and fails the test unless the file then
// says of the switch what it said before, and names it nowhere where it did not.
func requireFilesOwnCloudCopy(t *testing.T, save func(t *testing.T, path string, change func(*Config)) error) {
	for _, tc := range []struct {
		name, file string
		want       any // what the file has of it, nil for nothing
	}{
		{"nothing written", "", nil},
		{"on", "cloudCopy:\n  enabled: true\n", true},
	} {
		for _, variable := range []string{"", "true", "false"} {
			t.Run(tc.name+", the variable "+variable, func(t *testing.T) {
				if variable != "" {
					t.Setenv(cloudCopyVar, variable)
				}
				path := envSaveConfig(t, tc.file)
				if err := save(t, path, func(cfg *Config) { cfg.LibraryName = "Saved" }); err != nil {
					t.Fatal(err)
				}
				if got, _ := fileLeaf(t, path, "libraryName"); got != "Saved" {
					t.Fatalf("the save did not reach the file: libraryName = %#v", got)
				}
				if got, there := fileLeaf(t, path, "cloudCopy.enabled"); got != tc.want || there != (tc.want != nil) {
					t.Errorf("the save wrote cloudCopy.enabled = %#v (there %t), want %#v", got, there, tc.want)
				}
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if named := strings.Contains(string(raw), "cloudCopy"); named != (tc.want != nil) {
					t.Errorf("the file names cloudCopy: %t, want %t:\n%s", named, !named, raw)
				}
			})
		}
	}
}

// TestAConsoleSaveKeepsTheFilesOwnCloudCopySwitch: the console has no such switch, and its saves
// write cloudCopy.enabled as the file has it, whatever a variable made of it at the bridge's start.
func TestAConsoleSaveKeepsTheFilesOwnCloudCopySwitch(t *testing.T) {
	requireFilesOwnCloudCopy(t, func(t *testing.T, path string, change func(*Config)) error {
		return bootHolder(t, path).Update(path, func(next *Config) error {
			change(next)
			return nil
		})
	})
}

// TestACLIWritersSaveKeepsTheFilesOwnCloudCopySwitch: so do those of a writer outside the live
// holder (Edit), whatever a variable of the shell that runs it has: a release from before the
// switch refuses a file that names it.
func TestACLIWritersSaveKeepsTheFilesOwnCloudCopySwitch(t *testing.T) {
	requireFilesOwnCloudCopy(t, func(_ *testing.T, path string, change func(*Config)) error {
		return Edit(path, func(cfg *Config) (bool, error) {
			change(cfg)
			return true, nil
		})
	})
}

// TestWhereCloudCopyIsOffered: on no bridge of cloudCopyNever, each of them by itself here and
// with the feature turned on in the file and by the variable, and on any other where it is on.
// An entry of that list without a bridge here turns the test red too.
func TestWhereCloudCopyIsOffered(t *testing.T) {
	const on, off = "cloudCopy:\n  enabled: true\n", "cloudCopy:\n  enabled: false\n"
	met := map[CloudCopyShut]bool{}
	for _, tc := range []struct {
		name, file string
		variables  []string // each of them true
		want       CloudCopyShut
	}{
		{"a demo bridge", "demo:\n  enabled: true\n" + on, []string{cloudCopyVar}, CloudCopyDemo},
		{"its restarts are a control plane's", "deployment:\n  managedControls: [restart]\n" + on, []string{cloudCopyVar}, CloudCopyControlled},
		{"another control is", "deployment:\n  managedControls: [roots]\n" + on, []string{cloudCopyVar}, CloudCopyControlled},
		{"a control of a later release", "deployment:\n  managedControls: [a-later-control]\n" + on, []string{cloudCopyVar}, CloudCopyControlled},
		{"the setting itself is", "deployment:\n  managedSettings: [cloudCopyEnabled]\n" + on, []string{cloudCopyVar}, CloudCopyOwned},
		{"a hosted tenant", on, []string{cloudCopyVar, "BRIDGE_DIRECT_MEDIA_HOSTED_TENANT"}, CloudCopyHosted},
		{"direct media", on, []string{cloudCopyVar, "BRIDGE_DIRECT_MEDIA_ENABLED"}, CloudCopyDirect},
		{"a mirror", on, []string{cloudCopyVar, "BRIDGE_MIRROR_ENABLED"}, CloudCopyMirror},
		{"a receiver", "upload:\n  receiver: true\n" + on, []string{cloudCopyVar}, CloudCopyReceiver},
		{"a receiver by its variable", on, []string{cloudCopyVar, "BRIDGE_UPLOAD_RECEIVER"}, CloudCopyReceiver},

		{"on in the file", on, nil, ""},
		{"on by the variable", "", []string{cloudCopyVar}, ""},
		{"off in the file", off, nil, CloudCopyOff},
		{"with another setting that is a control plane's", "deployment:\n  managedSettings: [libraryName]\n" + on, nil, ""},
		{"with uploads in the console", "upload:\n  enabled: true\n" + on, nil, ""},
		{"with a console for the internet", "deployment:\n  mode: public\n  adminTLSTerminatedByProxy: true\n" +
			"adminAddress: 127.0.0.1:7789\nautocert:\n  domain: bridge.example.com\n" + on, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, _ := writeConfig(t, "libraryRoots:\n  - {{LIBRARY_ROOT}}\n"+tc.file)
			for _, name := range tc.variables {
				t.Setenv(name, "true")
			}
			cfg, err := Load(path)
			if err != nil {
				t.Fatal(err)
			}
			if offered, why := cfg.CloudCopyOffered(); offered != (tc.want == "") || why != tc.want {
				t.Errorf("it is offered: %t, because %q, want %q", offered, why, tc.want)
			}
			if asked := cfg.CloudCopyAsked(); asked != (tc.want != CloudCopyOff) {
				t.Errorf("somebody turned it on: %t", asked)
			}
			met[tc.want] = true
		})
	}
	for _, never := range cloudCopyNever {
		if !met[never.why] {
			t.Errorf("no bridge here offers nothing because %q", never.why)
		}
	}
}

// TestTheConsoleIsToldWhoDecidesTheCloudCopySwitch: a control plane that decides when the bridge
// restarts decides this switch too, without naming it, and one that names it needs no control.
func TestTheConsoleIsToldWhoDecidesTheCloudCopySwitch(t *testing.T) {
	for _, tc := range []struct {
		name string
		d    DeploymentConfig
		want bool
	}{
		{"a bridge of one's own", DeploymentConfig{}, false},
		{"restarts", DeploymentConfig{ManagedControls: []string{ManagedControlRestart}}, true},
		{"the setting by name", DeploymentConfig{ManagedSettings: []string{"cloudCopyEnabled"}}, true},
		{"another setting", DeploymentConfig{ManagedSettings: []string{"libraryName"}}, false},
		{"the other controls", DeploymentConfig{ManagedControls: []string{
			ManagedControlUpdates, ManagedControlRoots, ManagedControlVariantsDir, ManagedControlBackups,
		}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := slices.Contains(tc.d.EffectiveManagedSettings(), "cloudCopyEnabled"); got != tc.want {
				t.Errorf("the console is told that the switch is managed: %t, want %t", got, tc.want)
			}
		})
	}
}
