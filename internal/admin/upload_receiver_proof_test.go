package admin

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/config"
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
