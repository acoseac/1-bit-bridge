package main

import (
	"bytes"
	"cmp"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/updater"
)

// upload.receiverProofFile on the command line (backlog B2023): what serve and its
// settings check refuse, and the command that would put it into the library.

// addUploadSettings puts an upload block at the end of the settings in cfg.
func addUploadSettings(t *testing.T, cfg, block string) {
	t.Helper()
	if err := os.WriteFile(cfg, append(readFileBytes(t, cfg), "upload:\n"+block...), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestServeAndItsSettingsCheckRefuseTheSameProofFiles: a proof document with a relative
// path, one in a library folder and one with no staging folder beside it are refusals of
// the settings, in the check's words and with its code, and serve refuses each before it
// looks at its library roots. Neither writes anything. A bridge that takes no music from
// another, by its switch or as a demo, reads none, so there the check takes the same
// settings.
func TestServeAndItsSettingsCheckRefuseTheSameProofFiles(t *testing.T) {
	const staging = "  stagingDir: uploads\n"
	for _, tc := range []struct {
		name, others string
		proof        func(dir string) string
		says         string
	}{
		{"a relative path", staging, func(string) string { return "proof.json" },
			"upload.receiverProofFile: it must be an absolute path"},
		{"in the library", staging, func(dir string) string { return filepath.Join(dir, "Music", "state", "proof.json") },
			"upload.receiverProofFile: it must not lie in a library folder"},
		{"no staging folder", "", func(dir string) string { return filepath.Join(dir, "proof.json") },
			"upload.receiverProofFile needs upload.stagingDir too"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			block := func(dir string) string { return tc.others + "  receiverProofFile: '" + tc.proof(dir) + "'\n" }

			for what, by := range map[string][2]string{"the receiver off": {}, "a demo": {"  receiver: true\n", "demo:\n  enabled: true\n"}} {
				off, _ := checkedSettings(t, "")
				addUploadSettings(t, off, by[0]+block(filepath.Dir(off))+by[1])
				if code, _, stderr := runSettingsCheck(off); code != updater.ConfigCheckValidExit {
					t.Errorf("with %s the check = %d, %q, want %d", what, code, stderr, updater.ConfigCheckValidExit)
				}
			}

			cfg, dataDir := checkedSettings(t, "")
			dir := filepath.Dir(cfg)
			addUploadSettings(t, cfg, "  receiver: true\n"+block(dir))
			before, names := readFileBytes(t, cfg), namesIn(t, dir)
			code, _, stderr := runSettingsCheck(cfg)
			if code != updater.ConfigCheckRefusedExit || !strings.Contains(stderr, updater.ConfigRefusedPrefix+tc.says) {
				t.Errorf("the check = %d, %q, want %d and %q", code, stderr, updater.ConfigCheckRefusedExit, tc.says)
			}
			for line := range strings.Lines(stderr) {
				if strings.HasPrefix(line, updater.ConfigRefusedPrefix) && strings.Contains(line, dir) {
					t.Errorf("the refusal names a path of this machine: %q", line)
				}
			}
			requireCheckWroteNothing(t, cfg, before, dataDir)

			var out, errs bytes.Buffer
			code = runServe(t.Context(), serveOpts{configPath: cfg, rootsCheck: rootsTripwire(t)}, &out, &errs)
			if code != 2 || !strings.Contains(errs.String(), tc.says) {
				t.Errorf("serve = %d, %q, want 2 and %q", code, errs.String(), tc.says)
			}
			if after := namesIn(t, dir); !slices.Equal(after, names) {
				t.Errorf("serve leaves %q, want %q", after, names)
			}
		})
	}
}

// TestLibraryAddKeepsTheProofOutOfTheLibrary: with no bridge running, `bridge library
// add` refuses a folder that holds the proof document before it changes the settings,
// and takes the one beside it.
func TestLibraryAddKeepsTheProofOutOfTheLibrary(t *testing.T) {
	cfg, _ := checkedSettings(t, "listenAddress: 127.0.0.1:0\nadminAddress: "+closedAdminAddr(t)+"\n")
	dir := filepath.Dir(cfg)
	holds, beside := filepath.Join(dir, "state"), filepath.Join(dir, "More")
	for _, d := range []string{holds, beside} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	addUploadSettings(t, cfg, "  receiver: true\n  stagingDir: uploads\n  receiverProofFile: '"+filepath.Join(holds, "proof.json")+"'\n")
	before := readFileBytes(t, cfg)
	code, out := runCLI(t, "library", "add", "--config", cfg, holds)
	if code != 1 || !strings.Contains(out, "upload.receiverProofFile: it must not lie in a library folder") {
		t.Errorf("the folder that holds it = %d, %q, want 1 and the setting's name", code, out)
	}
	if !bytes.Equal(readFileBytes(t, cfg), before) {
		t.Error("the refusal changes the settings")
	}
	if code, out = runCLI(t, "library", "add", "--config", cfg, beside); code != 0 {
		t.Errorf("the folder beside it = %d, %q, want 0", code, out)
	}
}

// TestLibraryAddAsksForTheProofTheFileNames: the settings file names one proof document,
// and a variable of this shell another. The save keeps the file's, so a folder that holds
// it is refused too, in the setting's name, with the settings and the index byte for byte
// as they were. The folder beside it is taken, and the file goes on naming its own.
func TestLibraryAddAsksForTheProofTheFileNames(t *testing.T) {
	top := t.TempDir()
	holds, beside, own := filepath.Join(top, "state"), filepath.Join(top, "More"), filepath.Join(top, "state", "proof.json")
	for _, dir := range []string{holds, beside} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cfg, dataDir := lockTestConfig(t, []string{libraryDir(t, "Music")},
		"upload:\n  receiver: true\n  stagingDir: uploads\n  receiverProofFile: '"+own+"'\n")
	store, err := manifest.OpenStore(manifest.DefaultDBPath(dataDir))
	if err != nil {
		t.Fatal(err)
	}
	err = store.UpsertTrack(t.Context(), &manifest.Track{Path: "01.flac", Size: 1, ModTime: time.Unix(0, 0).UTC()})
	if err := cmp.Or(err, store.Close()); err != nil {
		t.Fatal(err)
	}

	settings, index := readFileBytes(t, cfg), readFileBytes(t, manifest.DefaultDBPath(dataDir))
	t.Setenv("BRIDGE_UPLOAD_RECEIVER_PROOF_FILE", filepath.Join(t.TempDir(), "elsewhere.json"))
	code, out := runLibraryCapture(libraryEnv{}, "add", "--config", cfg, holds)
	if code != 1 || !strings.Contains(out, "upload.receiverProofFile") {
		t.Errorf("the folder that holds the file's = %d, %q, want 1 and the setting's name", code, out)
	}
	if after := readFileBytes(t, cfg); !bytes.Equal(after, settings) {
		t.Errorf("the refusal changes the settings:\n%s", after)
	}
	if !bytes.Equal(readFileBytes(t, manifest.DefaultDBPath(dataDir)), index) {
		t.Error("the refusal changes the index")
	}
	if code, out = runLibraryCapture(libraryEnv{}, "add", "--config", cfg, beside); code != 0 {
		t.Errorf("the folder beside it = %d, %q, want 0", code, out)
	}
	block, _ := topLevelInFile(t, cfg, "upload")
	if keys, _ := block.(map[string]any); keys["receiverProofFile"] != own {
		t.Errorf("the file names %v after that, want its own %s", keys["receiverProofFile"], own)
	}
}
