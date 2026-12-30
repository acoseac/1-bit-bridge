package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// upload.libraryLimitFile (backlog B2004): where its value comes from, and what
// a save writes of it.

// TestTheLibraryLimitFileComesFromTheConfig: the setting is empty unless
// somebody sets it, in the file or in the environment, a relative name is one
// beside the file, as every other path is, and a config saved without it does
// not name it, so that an older bridge can still read the file.
func TestTheLibraryLimitFileComesFromTheConfig(t *testing.T) {
	apart := filepath.Join(t.TempDir(), "limit")
	for _, tc := range []struct {
		name, line, env string
		want            func(beside string) string
	}{
		{"not set", "", "", func(string) string { return "" }},
		{"a relative name", "upload:\n  libraryLimitFile: host/../limit\n", "", func(beside string) string { return filepath.Join(beside, "limit") }},
		{"an absolute one", "upload:\n  libraryLimitFile: " + yamlStr(apart) + "\n", "", func(string) string { return apart }},
		{"in the environment", "upload:\n  libraryLimitFile: limit\n", "elsewhere", func(beside string) string { return filepath.Join(beside, "elsewhere") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, _ := writeConfig(t, "libraryRoots:\n  - {{LIBRARY_ROOT}}\n"+tc.line)
			if tc.env != "" {
				t.Setenv("BRIDGE_UPLOAD_LIBRARY_LIMIT_FILE", tc.env)
			}
			cfg, err := Load(path)
			if err != nil {
				t.Fatal(err)
			}
			if got, want := cfg.Upload.LibraryLimitFile, tc.want(filepath.Dir(path)); got != want {
				t.Errorf("upload.libraryLimitFile is %q, want %q", got, want)
			}
			if tc.line != "" {
				return
			}
			if err := saveAt(cfg, path); err != nil {
				t.Fatal(err)
			}
			if saved, err := os.ReadFile(path); err != nil || strings.Contains(string(saved), "libraryLimitFile") {
				t.Errorf("a config without the setting is saved with it (%v):\n%s", err, saved)
			}
		})
	}
}

// TestACLIWritersSaveKeepsTheLibraryLimitFileTheFileNames: a writer outside the
// live holder, config.Edit's, saves upload.libraryLimitFile as the file writes
// it, be that nothing, a relative name or an absolute one, never as a variable
// of the shell that runs it has it: a release from before the setting refuses a
// file that names it. A name the writer sets itself lands.
func TestACLIWritersSaveKeepsTheLibraryLimitFileTheFileNames(t *testing.T) {
	const env = "BRIDGE_UPLOAD_LIBRARY_LIMIT_FILE"
	top := t.TempDir()
	elsewhere, own, chosen := filepath.Join(top, "elsewhere"), filepath.Join(top, "own"), filepath.Join(top, "chosen")
	for _, tc := range []struct {
		name, file, variable, sets string
		want                       any // nil where the file is to name none
	}{
		{"the file names none", "", elsewhere, "", nil},
		{"the file's own is relative", "upload:\n  libraryLimitFile: limit\n", elsewhere, "", "limit"},
		{"the file's own is absolute", "upload:\n  libraryLimitFile: " + yamlStr(own) + "\n", elsewhere, "", own},
		{"there is no variable", "upload:\n  libraryLimitFile: limit\n", "", "", "limit"},
		{"the writer names another", "upload:\n  libraryLimitFile: limit\n", elsewhere, chosen, chosen},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(env, tc.variable)
			if tc.variable == "" {
				os.Unsetenv(env)
			}
			path := envSaveConfig(t, tc.file)
			if err := Edit(path, func(cfg *Config) (bool, error) {
				cfg.LibraryName = "Edited"
				if tc.sets != "" {
					cfg.Upload.LibraryLimitFile = tc.sets
				}
				return true, nil
			}); err != nil {
				t.Fatalf("Edit = %v", err)
			}
			if got, _ := fileLeaf(t, path, "libraryName"); got != "Edited" {
				t.Fatalf("the edit was not saved: libraryName = %#v", got)
			}
			if got, there := fileLeaf(t, path, "upload.libraryLimitFile"); got != tc.want || there != (tc.want != nil) {
				t.Errorf("the save wrote upload.libraryLimitFile = %#v (there %t), want %#v", got, there, tc.want)
			}
		})
	}
}
