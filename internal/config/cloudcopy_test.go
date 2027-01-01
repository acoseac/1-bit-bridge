package config

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// cloudCopy.enabled (backlog B2023): where its value comes from, and what a
// save writes of it.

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
				t.Setenv("BRIDGE_CLOUD_COPY_ENABLED", tc.env)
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

// TestTheConsolesSaveOfTheCloudCopySwitch: on writes the key and off takes it out
// whole, since a release from before it refuses a file that writes it, off as well as
// on; and a save of something else leaves the key as the file has it, whatever
// BRIDGE_CLOUD_COPY_ENABLED made of the switch at the start.
func TestTheConsolesSaveOfTheCloudCopySwitch(t *testing.T) {
	const on = "cloudCopy:\n  enabled: true\n"
	type step struct {
		set  any // nil for a save of something else
		want bool
	}
	for _, tc := range []struct {
		name, file, variable string
		steps                []step
	}{
		{"on and off again", "", "", []step{{nil, false}, {true, true}, {nil, true}, {false, false}, {nil, false}}},
		{"the file's off goes too", "cloudCopy:\n  enabled: false\n", "", []step{{nil, false}}},
		{"on by the environment alone", "", "true", []step{{nil, false}, {false, false}, {true, true}, {false, false}}},
		{"off by the environment over the file", on, "false", []step{{nil, true}, {true, true}, {false, false}, {nil, false}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.variable != "" {
				t.Setenv("BRIDGE_CLOUD_COPY_ENABLED", tc.variable)
			}
			path := envSaveConfig(t, tc.file)
			holder := bootHolder(t, path)
			for n, s := range tc.steps {
				if err := holder.Update(path, func(next *Config) error {
					if s.set != nil {
						next.CloudCopy.Enabled = s.set.(bool)
						return nil
					}
					next.LibraryName = "Saved " + strings.Repeat("I", n+1)
					return nil
				}); err != nil {
					t.Fatalf("save %d: %v", n+1, err)
				}
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(raw), "cloudCopy") != s.want {
					t.Errorf("save %d (%v): the file names cloudCopy %t, want %t:\n%s", n+1, s.set, !s.want, s.want, raw)
				}
				if written, err := WritesCloudCopyKey(raw); err != nil || written != s.want {
					t.Errorf("save %d (%v): WritesCloudCopyKey = %t, %v; want %t", n+1, s.set, written, err, s.want)
				}
				if s.set != nil && holder.Load().CloudCopy.Enabled != s.set {
					t.Errorf("save %d: the holder gives %t, want %v", n+1, holder.Load().CloudCopy.Enabled, s.set)
				}
			}
		})
	}
}

// TestWhatWritesTheCloudCopyKey: the key's name counts, whatever its value, and a
// comment that names it does not.
func TestWhatWritesTheCloudCopyKey(t *testing.T) {
	for _, tc := range []struct {
		name, file string
		want, bad  bool
	}{
		{"on", "cloudCopy:\n  enabled: true\n", true, false},
		{"off", "libraryName: Home\ncloudCopy:\n  enabled: false\n", true, false},
		{"with nothing under it", "cloudCopy:\n", true, false},
		{"as an empty mapping", "cloudCopy: {}\n", true, false},
		{"in a comment", "# cloudCopy:\n#   enabled: true\nlibraryName: Home\n", false, false},
		{"under another key", "upload:\n  cloudCopy: true\n", false, false},
		{"an empty file", "", false, false},
		{"no YAML", "libraryName: Home\n\tcloudCopy: 7c1f-secret\n", false, true},
		{"no mapping", "- cloudCopy\n", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := WritesCloudCopyKey([]byte(tc.file))
			if got != tc.want || (err != nil) != tc.bad {
				t.Errorf("WritesCloudCopyKey = %t, %v; want %t, an error %t", got, err, tc.want, tc.bad)
			}
			if err != nil && strings.Contains(err.Error(), "secret") {
				t.Errorf("the error quotes the file: %v", err)
			}
		})
	}
}

// TestAHostedBridgesControlPlaneDecidesTheCloudCopySwitch: a control plane that
// decides when the bridge restarts decides this switch too, without naming it, and one
// that names it needs no control. What it decides, the console is told.
func TestAHostedBridgesControlPlaneDecidesTheCloudCopySwitch(t *testing.T) {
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
			cfg := &Config{Deployment: tc.d}
			if got := cfg.CloudCopyManaged(); got != tc.want {
				t.Errorf("CloudCopyManaged = %t, want %t", got, tc.want)
			}
			if got := slices.Contains(tc.d.EffectiveManagedSettings(), "cloudCopyEnabled"); got != tc.want {
				t.Errorf("the console is told that the switch is managed: %t, want %t", got, tc.want)
			}
		})
	}
}

// TestACLIWritersSaveKeepsTheFilesOwnCloudCopySwitch: a writer outside the live
// holder, config.Edit's, saves cloudCopy.enabled as the file writes it, never
// as a variable of the shell that runs it has it: a release from before the
// switch refuses a file that names it. A value the writer sets itself lands.
func TestACLIWritersSaveKeepsTheFilesOwnCloudCopySwitch(t *testing.T) {
	const on = "cloudCopy:\n  enabled: true\n"
	for _, tc := range []struct {
		name, file, variable string
		turns                bool // the writer turns the switch over itself
		want                 any  // nil where the file is to name none
	}{
		{"the file names none", "", "true", false, nil},
		{"the file has it on", on, "false", false, true},
		{"there is no variable", on, "", false, true},
		{"the writer turns it on", "", "", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.variable != "" {
				t.Setenv("BRIDGE_CLOUD_COPY_ENABLED", tc.variable)
			}
			path := envSaveConfig(t, tc.file)
			if err := Edit(path, func(cfg *Config) (bool, error) {
				cfg.LibraryName = "Edited"
				if tc.turns {
					cfg.CloudCopy.Enabled = !cfg.CloudCopy.Enabled
				}
				return true, nil
			}); err != nil {
				t.Fatalf("Edit = %v", err)
			}
			if got, _ := fileLeaf(t, path, "libraryName"); got != "Edited" {
				t.Fatalf("the edit was not saved: libraryName = %#v", got)
			}
			if got, there := fileLeaf(t, path, "cloudCopy.enabled"); got != tc.want || there != (tc.want != nil) {
				t.Errorf("the save wrote cloudCopy.enabled = %#v (there %t), want %#v", got, there, tc.want)
			}
		})
	}
}
