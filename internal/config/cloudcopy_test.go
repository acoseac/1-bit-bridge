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
				t.Setenv(cloudCopyVar, tc.variable)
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
				t.Setenv(cloudCopyVar, tc.variable)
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
