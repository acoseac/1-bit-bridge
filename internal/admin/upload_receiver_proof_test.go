package admin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// TestARootThatHoldsTheProofIsRefusedAtTheConsole: a folder that holds the document
// upload.receiverProofFile names is refused as a library root in words that name the
// setting and no path, and nothing changes: not bridge.yaml, not the live config, not a
// row of the index. A folder beside it is taken (backlog B2023).
func TestARootThatHoldsTheProofIsRefusedAtTheConsole(t *testing.T) {
	srv, cfg, cfgPath := newTestServer(t)
	seedLibraryFile(t, cfg.LibraryRoots[0], "01.wav", string(silence(400)))
	if _, err := srv.deps.Scanner.Scan(t.Context()); err != nil {
		t.Fatal(err)
	}
	top := t.TempDir()
	holds, beside := filepath.Join(top, "state"), filepath.Join(top, "More")
	for _, dir := range []string{holds, beside} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cfg = config.Clone(cfg)
	cfg.Upload.Receiver, cfg.Upload.StagingDir = true, filepath.Join(top, "staging")
	cfg.Upload.ReceiverProofFile = filepath.Join(holds, "proof.json")
	if err := saveConfigAt(cfg, cfgPath); err != nil {
		t.Fatal(err)
	}
	srv.deps.CfgHolder.Store(cfg)
	rows := func() []string {
		t.Helper()
		paths, err := srv.deps.Manifest.TrackPaths(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return paths
	}

	file := string(readFileOrNil(cfgPath))
	var out map[string]any
	code := doJSON(t, srv.Handler(), http.MethodPost, "/api/roots", map[string]string{"path": holds}, &out)
	said, _ := out["message"].(string)
	if code != http.StatusConflict || out["error"] != "holds-receiver-proof" || !strings.Contains(said, "upload.receiverProofFile") || strings.Contains(said, top) {
		t.Errorf("the folder that holds it = %d, %v, want 409 holds-receiver-proof with the setting's name and no path", code, out)
	}
	if got := string(readFileOrNil(cfgPath)); got != file {
		t.Errorf("the refusal changes bridge.yaml to %q", got)
	}
	if got := srv.deps.CfgHolder.Load().LibraryRoots; !slices.Equal(got, cfg.LibraryRoots) {
		t.Errorf("the refusal changes the live roots to %q", got)
	}
	if got := rows(); !slices.Equal(got, []string{"01.wav"}) {
		t.Errorf("the index holds %q after the refusal", got)
	}
	if code := doJSON(t, srv.Handler(), http.MethodPost, "/api/roots", map[string]string{"path": beside}, nil); code != http.StatusCreated {
		t.Errorf("the folder beside it = %d, want 201", code)
	}
	srvBgScansWait(t, srv)
}

// proofIn is the proof document in the folder name.
func (lib *servedLibrary) proofIn(t *testing.T, name string) string {
	t.Helper()
	return filepath.Join(lib.folder(t, name), "proof.json")
}

// receive makes the bridge one that receives music by a variable, and in the settings
// file too where filed says so, and that was started with a variable that names the proof
// document by, where the file names own.
func (lib *servedLibrary) receive(t *testing.T, filed bool, own, by string) {
	t.Helper()
	lib.change(t, func(c *config.Config) {
		c.Upload.Receiver, c.Upload.StagingDir, c.Upload.ReceiverProofFile = filed, filepath.Join(lib.base, "staging"), own
	})
	t.Setenv("BRIDGE_UPLOAD_RECEIVER", "true")
	t.Setenv("BRIDGE_UPLOAD_RECEIVER_PROOF_FILE", by)
	cfg, raw, file, err := config.LoadFileAt(lib.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Upload; !got.Receiver || got.ReceiverProofFile != by {
		t.Fatalf("the bridge runs with %+v, want it to receive and to read %s", got, by)
	}
	lib.srv.deps.CfgHolder.Store(cfg)
	lib.srv.deps.CfgHolder.RecordFile(file, raw)
}

// requireProofRefusal requires answer to be the refusal of a folder that holds the proof
// document, which names the setting and no path.
func (lib *servedLibrary) requireProofRefusal(t *testing.T, answer *httptest.ResponseRecorder) {
	t.Helper()
	var got struct{ Error, Message string }
	if err := json.Unmarshal(answer.Body.Bytes(), &got); err != nil {
		t.Errorf("the add's answer does not decode: %v", err)
	}
	if answer.Code != http.StatusConflict || got.Error != "holds-receiver-proof" ||
		!strings.Contains(got.Message, "upload.receiverProofFile") || strings.Contains(got.Message, lib.base) {
		t.Errorf("the add answered %d %+v, want 409 holds-receiver-proof with the setting's name and no path", answer.Code, got)
	}
}

// TestTheConsoleAsksForTheProofTheFileNames: a variable names the proof document of this
// run, and the settings file another, which a save leaves there and a start without the
// variable takes. A folder that holds the file's is refused as one that holds this run's
// is, whichever of the two has the bridge receive music, and the settings file and the
// index stay byte for byte as they were. One that holds neither is taken (backlog B2023).
func TestTheConsoleAsksForTheProofTheFileNames(t *testing.T) {
	for _, tc := range []struct {
		name          string
		own, variable string // the folders the two documents lie in
		filed         bool   // the settings file has the bridge receive music too
		taken         bool
	}{
		{name: "the file's", own: "state", variable: "apart", filed: true},
		{name: "the file's, which does not receive", own: "state", variable: "apart"},
		{name: "this run's", own: "apart", variable: "state", filed: true},
		{name: "neither", own: "apart", variable: "aside", filed: true, taken: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lib := serveLibrary(t, "Music")
			lib.receive(t, tc.filed, lib.proofIn(t, tc.own), lib.proofIn(t, tc.variable))
			db := manifest.DefaultDBPath(lib.dataDir)
			index := func() []byte { return slices.Concat(readFileOrNil(db), readFileOrNil(db+"-wal")) }
			folders, saved, rows := lib.folders(), readFileOrNil(lib.cfgPath), index()
			answer := lib.add(lib.folder(t, "state"))
			if tc.taken {
				if answer.Code != http.StatusCreated {
					t.Errorf("the add answered %d %s, want 201", answer.Code, answer.Body)
				}
				srvBgScansWait(t, lib.srv)
			} else {
				lib.requireProofRefusal(t, answer)
				lib.requireAsItWas(t, folders, saved)
				if !bytes.Equal(index(), rows) {
					t.Error("the refused add wrote to the index")
				}
			}
			// What a start without the variables reads, but for the receiver, which it can have on.
			var next config.Config
			if err := config.DecodeFile(readFileOrNil(lib.cfgPath), &next); err != nil {
				t.Fatal(err)
			}
			next.Upload.Receiver = true
			if err := next.CheckUploadReceiverProof(); err != nil || next.Upload.ReceiverProofFile != lib.proofIn(t, tc.own) {
				t.Errorf("a start without the variables answers %v, the document being %s", err, next.Upload.ReceiverProofFile)
			}
		})
	}
}

// TestAProofNamedWhileAnAddWaitsRefusesTheAdd: somebody writes into the settings file that
// the proof document lies in the folder being added, after the console first asked, while
// the add waits for the scan it stopped. The variable names another, so nothing else
// refuses the save; the add asks again in its turn, before the index changes (backlog
// B2023).
func TestAProofNamedWhileAnAddWaitsRefusesTheAdd(t *testing.T) {
	lib := serveLibrary(t, "Music")
	apart, state := lib.proofIn(t, "apart"), lib.proofIn(t, "state")
	lib.receive(t, true, apart, lib.proofIn(t, "aside"))
	folders := lib.folders()
	var saved []byte
	answer := lib.addWhileAScanStops(t, filepath.Dir(state), func() {
		was := readFileOrNil(lib.cfgPath)
		if saved = bytes.Replace(was, []byte(apart), []byte(state), 1); bytes.Equal(saved, was) {
			t.Errorf("the settings file does not name %s:\n%s", apart, was)
		}
		if err := os.WriteFile(lib.cfgPath, saved, 0o600); err != nil {
			t.Error(err)
		}
	})
	lib.requireProofRefusal(t, answer)
	lib.requireAsItWas(t, folders, saved)
}
