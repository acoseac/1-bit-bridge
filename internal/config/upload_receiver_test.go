package config

import (
	"os"
	"strings"
	"testing"
)

// upload.receiver (backlog B2023): where its value comes from, and what a save
// writes of it.

// TestTheReceiverSwitchComesFromTheConfig: the setting is off unless somebody
// sets it, in the file or in the environment, it says nothing about the
// console's own switch, and a config saved without it does not name it, so that
// an older bridge can still read the file.
func TestTheReceiverSwitchComesFromTheConfig(t *testing.T) {
	for _, tc := range []struct {
		name, line, env   string
		receives, console bool
	}{
		{"not set", "", "", false, false},
		{"in the file", "upload:\n  receiver: true\n", "", true, false},
		{"beside the console's", "upload:\n  enabled: true\n", "", false, true},
		{"on in the environment", "", "true", true, false},
		{"off in the environment", "upload:\n  receiver: true\n", "false", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, _ := writeConfig(t, "libraryRoots:\n  - {{LIBRARY_ROOT}}\n"+tc.line)
			if tc.env != "" {
				t.Setenv("BRIDGE_UPLOAD_RECEIVER", tc.env)
			}
			cfg, err := Load(path)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Upload.Receiver != tc.receives || cfg.Upload.Enabled != tc.console {
				t.Errorf("upload.receiver is %t and upload.enabled %t, want %t and %t", cfg.Upload.Receiver, cfg.Upload.Enabled, tc.receives, tc.console)
			}
			if tc.receives {
				return
			}
			if err := saveAt(cfg, path); err != nil {
				t.Fatal(err)
			}
			if saved, err := os.ReadFile(path); err != nil || strings.Contains(string(saved), "receiver") {
				t.Errorf("a config with the setting off is saved with it (%v):\n%s", err, saved)
			}
		})
	}
}

// TestACLIWritersSaveKeepsTheReceiverSwitchTheFileHolds: a writer outside the
// live holder, config.Edit's, saves upload.receiver as the file writes it, be
// that nothing, on or off, never as a variable of the shell that runs it has
// it: a release from before the setting refuses a file that names it. A value
// the writer sets itself lands.
func TestACLIWritersSaveKeepsTheReceiverSwitchTheFileHolds(t *testing.T) {
	const env = "BRIDGE_UPLOAD_RECEIVER"
	for _, tc := range []struct {
		name, file, variable string
		turnsOn              bool
		want                 any // nil where the file is to name none
	}{
		{"the file names none", "", "true", false, nil},
		{"the file has it on", "upload:\n  receiver: true\n", "false", false, true},
		{"there is no variable", "upload:\n  receiver: true\n", "", false, true},
		{"the writer turns it on", "", "", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(env, tc.variable)
			if tc.variable == "" {
				os.Unsetenv(env)
			}
			path := envSaveConfig(t, tc.file)
			if err := Edit(path, func(cfg *Config) (bool, error) {
				cfg.LibraryName = "Edited"
				if tc.turnsOn {
					cfg.Upload.Receiver = true
				}
				return true, nil
			}); err != nil {
				t.Fatalf("Edit = %v", err)
			}
			if got, _ := fileLeaf(t, path, "libraryName"); got != "Edited" {
				t.Fatalf("the edit was not saved: libraryName = %#v", got)
			}
			if got, there := fileLeaf(t, path, "upload.receiver"); got != tc.want || there != (tc.want != nil) {
				t.Errorf("the save wrote upload.receiver = %#v (there %t), want %#v", got, there, tc.want)
			}
		})
	}
}
