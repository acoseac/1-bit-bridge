package config

import (
	"os"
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
