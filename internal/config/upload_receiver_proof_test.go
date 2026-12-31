package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// upload.receiverProofFile and upload.receiverMaxBacklogBytes (backlog B2023):
// where their values come from, what a save writes of them, and which proof file
// a bridge that receives music refuses.

const (
	proofEnv   = "BRIDGE_UPLOAD_RECEIVER_PROOF_FILE"
	backlogEnv = "BRIDGE_UPLOAD_RECEIVER_MAX_BACKLOG_BYTES"
)

// TestTheReceiverProofSettingsComeFromTheConfig: both are unset unless somebody
// sets them, in the file or in the environment. A relative proof file is not
// made one beside the config, so that it can be refused for what it is, and a
// config saved without the two does not name them, so that an older bridge can
// still read the file.
func TestTheReceiverProofSettingsComeFromTheConfig(t *testing.T) {
	proof := filepath.Join(t.TempDir(), "proof.json")
	for _, tc := range []struct {
		name, line, proofEnv, backlogEnv string
		file                             string
		backlog                          int64
	}{
		{name: "not set"},
		{name: "in the file", line: "upload:\n  receiverProofFile: " + yamlStr(proof) + "\n  receiverMaxBacklogBytes: 1073741824\n",
			file: proof, backlog: 1 << 30},
		{name: "in the environment", line: "upload:\n  receiverProofFile: written.json\n  receiverMaxBacklogBytes: 5\n",
			proofEnv: proof, backlogEnv: "-1", file: proof, backlog: -1},
		{name: "a relative name", line: "upload:\n  receiverProofFile: beside/../proof.json\n", file: "beside/../proof.json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, _ := writeConfig(t, "libraryRoots:\n  - {{LIBRARY_ROOT}}\n"+tc.line)
			if tc.proofEnv != "" {
				t.Setenv(proofEnv, tc.proofEnv)
				t.Setenv(backlogEnv, tc.backlogEnv)
			}
			cfg, err := Load(path)
			if err != nil {
				t.Fatal(err)
			}
			if got := cfg.Upload; got.ReceiverProofFile != tc.file || got.ReceiverMaxBacklogBytes != tc.backlog {
				t.Errorf("the proof file is %q and the backlog %d, want %q and %d",
					got.ReceiverProofFile, got.ReceiverMaxBacklogBytes, tc.file, tc.backlog)
			}
			if tc.line != "" {
				return
			}
			if err := saveAt(cfg, path); err != nil {
				t.Fatal(err)
			}
			if saved, err := os.ReadFile(path); err != nil || strings.Contains(string(saved), "receiver") {
				t.Errorf("a config without the settings is saved with them (%v):\n%s", err, saved)
			}
		})
	}
}

// TestACLIWritersSaveKeepsTheReceiverProofSettingsTheFileNames: a writer outside
// the live holder saves both as the file writes them, be that nothing, never as
// a variable of the shell that runs it has them, since a release from before the
// settings refuses a file that names one. A value the writer sets itself lands.
func TestACLIWritersSaveKeepsTheReceiverProofSettingsTheFileNames(t *testing.T) {
	top := t.TempDir()
	elsewhere, own, chosen := filepath.Join(top, "elsewhere"), filepath.Join(top, "own"), filepath.Join(top, "chosen")
	for _, tc := range []struct {
		name, file, sets string
		proof, backlog   any // nil where the file is to name none
	}{
		{"the file names neither", "", "", nil, nil},
		{"the file names both", "upload:\n  receiverProofFile: " + yamlStr(own) + "\n  receiverMaxBacklogBytes: 7\n", "", own, 7},
		{"the writer names another", "upload:\n  receiverProofFile: " + yamlStr(own) + "\n", chosen, chosen, 9},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(proofEnv, elsewhere)
			t.Setenv(backlogEnv, "3")
			path := envSaveConfig(t, tc.file)
			if err := Edit(path, func(cfg *Config) (bool, error) {
				cfg.LibraryName = "Edited"
				if tc.sets != "" {
					cfg.Upload.ReceiverProofFile, cfg.Upload.ReceiverMaxBacklogBytes = tc.sets, 9
				}
				return true, nil
			}); err != nil {
				t.Fatalf("Edit = %v", err)
			}
			if got, _ := fileLeaf(t, path, "libraryName"); got != "Edited" {
				t.Fatalf("the edit was not saved: libraryName = %#v", got)
			}
			for leaf, want := range map[string]any{"upload.receiverProofFile": tc.proof, "upload.receiverMaxBacklogBytes": tc.backlog} {
				if got, there := fileLeaf(t, path, leaf); got != want || there != (want != nil) {
					t.Errorf("the save wrote %s = %#v (there %t), want %#v", leaf, got, there, want)
				}
			}
		})
	}
}

// TestAReceiverProofFileThatCannotBeUsedIsRefused: a bridge that receives music
// refuses a proof file named by a relative path, one inside a library folder,
// also where a link hides that or the folder is only about to be one, and one
// with no folder of the bridge's own to stage uploads in. With the receiver off, and
// on a demo, which never receives, nothing is refused, since nothing reads the file.
func TestAReceiverProofFileThatCannotBeUsedIsRefused(t *testing.T) {
	top := t.TempDir()
	lib, other, apart := filepath.Join(top, "Music"), filepath.Join(top, "Other"), filepath.Join(top, "apart")
	for _, dir := range []string{filepath.Join(lib, "Artist"), other, apart} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	const (
		relative = "upload.receiverProofFile: it must be an absolute path"
		inside   = "upload.receiverProofFile: it must not lie in a library folder"
		alone    = "upload.receiverProofFile needs upload.stagingDir too, a folder on a disk of this machine's own: set both, or neither"
	)
	staging := filepath.Join(top, "staging")
	type refusal struct {
		name, proof, staging string
		off, demo            bool
		chosen               []string
		says                 string
	}
	cases := []refusal{
		{name: "no proof file", staging: staging},
		{name: "one that stands apart", proof: filepath.Join(apart, "proof.json"), staging: staging},
		{name: "a relative one", proof: "proof.json", staging: staging, says: relative},
		{name: "in a library folder", proof: filepath.Join(lib, "proof.json"), staging: staging, says: inside},
		{name: "deep in the second one", proof: filepath.Join(other, "a", "b", "proof.json"), staging: staging, says: inside},
		{name: "in a folder that is to be one", proof: filepath.Join(apart, "proof.json"), staging: staging, chosen: []string{apart}, says: inside},
		{name: "beside a folder that is to be one", proof: filepath.Join(apart, "proof.json"), staging: staging, chosen: []string{staging}},
		{name: "no staging folder", proof: filepath.Join(apart, "proof.json"), says: alone},
		{name: "the receiver off", proof: "proof.json", off: true},
		{name: "a demo", proof: filepath.Join(lib, "proof.json"), demo: true},
	}
	if link := filepath.Join(top, "link"); os.Symlink(filepath.Join(lib, "Artist"), link) == nil {
		cases = append(cases, refusal{name: "in a library folder through a link", proof: filepath.Join(link, "proof.json"), staging: staging, says: inside})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &Config{LibraryRoots: []string{lib, other}, Demo: DemoConfig{Enabled: tc.demo}}
			cfg.Upload = UploadConfig{Receiver: !tc.off, ReceiverProofFile: tc.proof, StagingDir: tc.staging}
			got := ""
			if err := cfg.CheckUploadReceiverProof(tc.chosen...); err != nil {
				got = err.Error()
			}
			if got != tc.says {
				t.Errorf("CheckUploadReceiverProof says %q, want %q", got, tc.says)
			}
		})
	}
}

// TestAnAddedFolderIsAskedForTheProofTheFileNames: the settings file's own proof document
// may not lie in the folder, whatever the config in force names, and whichever of the two
// has the bridge receive music. A file that says nothing of it, or that cannot be read as
// one, refuses nothing here, nor does a demo's, where both say that it is one.
func TestAnAddedFolderIsAskedForTheProofTheFileNames(t *testing.T) {
	top := t.TempDir()
	chosen := filepath.Join(top, "state")
	if err := os.Mkdir(chosen, 0o755); err != nil {
		t.Fatal(err)
	}
	names := func(receiver, proof string) string {
		return "upload:\n  receiver: " + receiver + "\n  receiverProofFile: " + yamlStr(proof) + "\n"
	}
	holds := filepath.Join(chosen, "deep", "proof.json")
	type asked struct {
		name, file string
		receives   bool // the config in force
		demo       bool // which is a demo's
		refused    bool
	}
	const demo = "demo:\n  enabled: true\n"
	cases := []asked{
		{name: "both receive", file: names("true", holds), receives: true, refused: true},
		{name: "the file receives", file: names("true", holds), refused: true},
		{name: "this run receives", file: names("false", holds), receives: true, refused: true},
		{name: "neither receives", file: names("false", holds)},
		{name: "both are a demo", file: names("true", holds) + demo, receives: true, demo: true},
		{name: "the file is a demo", file: names("true", holds) + demo, receives: true, refused: true},
		{name: "this run is a demo", file: names("true", holds), receives: true, demo: true, refused: true},
		{name: "a folder beside it", file: names("true", filepath.Join(top, "state2", "proof.json")), receives: true},
		{name: "a relative one", file: names("true", "state/proof.json"), receives: true},
		{name: "none", file: "upload:\n  receiver: true\n", receives: true},
		{name: "no settings", receives: true},
		{name: "a key nobody knows", file: names("true", holds) + "  more: 1\n", receives: true},
	}
	if link := filepath.Join(top, "link"); os.Symlink(chosen, link) == nil {
		cases = append(cases, asked{name: "through a link", file: names("true", filepath.Join(link, "proof.json")), refused: true})
	}
	at := filepath.Join(top, "bridge.yaml")
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(at, []byte(tc.file), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg := &Config{Upload: UploadConfig{Receiver: tc.receives, ReceiverProofFile: filepath.Join(top, "apart", "proof.json")}, Demo: DemoConfig{Enabled: tc.demo}}
			err := cfg.CheckFiledReceiverProof(at, chosen)
			if refused := err != nil; refused != tc.refused {
				t.Errorf("CheckFiledReceiverProof says %v, want a refusal: %v", err, tc.refused)
			}
		})
	}
	if err := (&Config{}).CheckFiledReceiverProof(filepath.Join(top, "none.yaml"), chosen); err != nil {
		t.Errorf("a file that is not there refuses: %v", err)
	}
}
