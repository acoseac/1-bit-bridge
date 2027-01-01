package config

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

// cloudCopy.enabled (backlog B2023; on without it since B2059): where its value
// comes from, what a save writes of it, and where the copying is offered.

const (
	cloudCopyVar   = "BRIDGE_CLOUD_COPY_ENABLED"
	cloudCopyOn    = "cloudCopy:\n  enabled: true\n"
	cloudCopyIsOff = "cloudCopy:\n  enabled: false\n"
)

// TestTheCloudCopySwitchComesFromTheConfig: it is on unless the file or the variable turns it
// off. The variable wins for the run, and reads as those of the opt-outs do: each spelling of on
// and off that the file takes, white space alone as nothing, and a word that is neither as off,
// with one warning that names the variable and not the word, since a typing mistake would turn on
// what somebody meant to turn off. The load adds nothing of its own to the settings: a config
// without the switch is saved without it, and an older bridge can still read the file.
func TestTheCloudCopySwitchComesFromTheConfig(t *testing.T) {
	type given struct {
		name, file, variable string
		on, unread           bool
	}
	cases := []given{
		{name: "nothing written", on: true},
		{name: "on in the file", file: cloudCopyOn, on: true},
		{name: "off in the file", file: cloudCopyIsOff},
		{name: "No in the file", file: "cloudCopy:\n  enabled: No\n"},
		{name: "an empty block in the file", file: "cloudCopy: {}\n", on: true},
		{name: "a switch without a value in the file", file: "cloudCopy:\n  enabled:\n", on: true},
		{name: "a blank variable, nothing written", variable: " \t", on: true},
		{name: "a blank variable, off in the file", file: cloudCopyIsOff, variable: " \t"},
	}
	for _, word := range switchEnvOn {
		cases = append(cases, given{name: fmt.Sprintf("the variable %q, off in the file", word), file: cloudCopyIsOff, variable: word, on: true})
	}
	for _, word := range slices.Concat(switchEnvOff, switchEnvUnread) {
		unread := slices.Contains(switchEnvUnread, word)
		cases = append(cases,
			given{name: fmt.Sprintf("the variable %q, nothing written", word), variable: word, unread: unread},
			given{name: fmt.Sprintf("the variable %q, on in the file", word), file: cloudCopyOn, variable: word, unread: unread})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(cloudCopyVar, tc.variable)
			rec := loggingtest.Record(t)
			path, _ := writeConfig(t, "libraryRoots:\n  - {{LIBRARY_ROOT}}\n"+tc.file)
			cfg, err := Load(path)
			if err != nil {
				t.Fatal(err)
			}
			if offered, why := cfg.CloudCopyOffered(); offered != tc.on {
				t.Errorf("the copying is offered: %t (%s), want %t", offered, why, tc.on)
			}
			lines := rec.Lines(unreadableSwitchEnv)
			if len(lines) > 1 || (len(lines) == 1) != tc.unread || tc.unread && !strings.Contains(lines[0], "var="+cloudCopyVar) {
				t.Errorf("the log says %q of the variable, want a line that names it: %t", lines, tc.unread)
			}
			if carrying := rec.Carrying(tc.variable); tc.unread && len(carrying) != 0 {
				t.Errorf("the log has what the variable holds: %q", carrying)
			}
			if tc.file != "" || tc.variable != "" {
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
		{"an empty block", "cloudCopy: {}\n", nil},
		{"on", cloudCopyOn, true},
		{"off", cloudCopyIsOff, false},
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
// with the feature turned on in the file and by the variable. On any other unless it is turned
// off, and, where a control plane decides another setting, only where it is turned on. An entry
// of that list without a bridge here turns the test red too.
func TestWhereCloudCopyIsOffered(t *testing.T) {
	const on, off = cloudCopyOn, cloudCopyIsOff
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

		{"nothing written", "", nil, ""},
		{"on in the file", on, nil, ""},
		{"on by the variable", "", []string{cloudCopyVar}, ""},
		{"off in the file", off, nil, CloudCopyOff},
		{"off in the file, on by the variable", off, []string{cloudCopyVar}, ""},
		{"with uploads in the console", "upload:\n  enabled: true\n", nil, ""},
		{"with a console for the internet", "deployment:\n  mode: public\n  adminTLSTerminatedByProxy: true\n" +
			"adminAddress: 127.0.0.1:7789\nautocert:\n  domain: bridge.example.com\n", nil, ""},
		{"with another setting that is a control plane's, nothing written", "deployment:\n  managedSettings: [libraryName]\n", nil, CloudCopyUnasked},
		{"with another setting that is a control plane's, on in the file", "deployment:\n  managedSettings: [libraryName]\n" + on, nil, ""},
		{"with another setting that is a control plane's, on by the variable", "deployment:\n  managedSettings: [libraryName]\n", []string{cloudCopyVar}, ""},
		{"with another setting that is a control plane's, off in the file", "deployment:\n  managedSettings: [libraryName]\n" + off, nil, CloudCopyOff},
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
			wroteOn := strings.HasSuffix(tc.file, on) || slices.Contains(tc.variables, cloudCopyVar)
			if asked := cfg.CloudCopyAsked(); asked != wroteOn {
				t.Errorf("somebody turned it on: %t, want %t", asked, wroteOn)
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
