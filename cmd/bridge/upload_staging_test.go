package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/updater"
	"github.com/acoseac/1-bit-bridge/internal/upload"
)

// upload.stagingDir on the command line (backlog B1946): what serve and its
// settings check refuse, the folder a start makes and uses, and the commands
// that would put another folder over it.

// namesIn is the names in dir, sorted.
func namesIn(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

// TestServeAndItsSettingsCheckRefuseTheSameUploadFolders: a staging folder that
// overlaps another of the bridge's folders, or that no start could make, is a
// refusal of the settings, in the check's words and with its code, and serve
// refuses it before it looks at its library roots. Neither writes anything.
func TestServeAndItsSettingsCheckRefuseTheSameUploadFolders(t *testing.T) {
	top := filepath.VolumeName(t.TempDir()) + string(filepath.Separator)
	for _, tc := range []struct{ name, folder, says string }{
		{"inside the library", "Music/uploads", "upload.stagingDir and a library folder must be two separate folders"},
		{"the library", "Music", "upload.stagingDir and a library folder must be two separate folders"},
		{"the data directory", "data", "upload.stagingDir and dataDir must be two separate folders"},
		{"around both", ".", "upload.stagingDir and dataDir must be two separate folders"},
		{"its parent is missing", "disk/uploads", "upload.stagingDir: the folder, or the one above it, is not there"},
		{"a file", "bridge.yaml", "upload.stagingDir: it, or what is above it, is a file"},
		{"the top of a filesystem", top, "upload.stagingDir: it must not be the top of a filesystem"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, dataDir := checkedSettings(t, "upload:\n  stagingDir: '"+tc.folder+"'\n")
			dir := filepath.Dir(cfg)
			before, names := readFileBytes(t, cfg), namesIn(t, dir)
			code, _, stderr := runSettingsCheck(cfg)
			if code != updater.ConfigCheckRefusedExit || !strings.Contains(stderr, updater.ConfigRefusedPrefix+tc.says) {
				t.Errorf("the check = %d, %q, want %d and %q", code, stderr, updater.ConfigCheckRefusedExit, updater.ConfigRefusedPrefix+tc.says)
			}
			for line := range strings.Lines(stderr) {
				if strings.HasPrefix(line, updater.ConfigRefusedPrefix) && strings.Contains(line, dir) {
					t.Errorf("a refusal line names a path: %q", line)
				}
			}
			requireCheckWroteNothing(t, cfg, before, dataDir)

			var out, errs bytes.Buffer
			if code := runServe(t.Context(), serveOpts{configPath: cfg, rootsCheck: rootsTripwire(t)}, &out, &errs); code != 2 || !strings.Contains(errs.String(), tc.says) {
				t.Errorf("serve = %d, %q, want 2 and %q", code, errs.String(), tc.says)
			}
			if got := namesIn(t, dir); !slices.Equal(got, names) {
				t.Errorf("a refusal left %q beside the settings, want %q", got, names)
			}
		})
	}
}

// TestTheSettingsCheckLeavesAMissingUploadFolderMissing: a staging folder whose
// last part alone is missing is one a start makes, and the check, which writes
// nothing, does not.
func TestTheSettingsCheckLeavesAMissingUploadFolderMissing(t *testing.T) {
	cfg, dataDir := checkedSettings(t, "upload:\n  stagingDir: uploads\n")
	before := readFileBytes(t, cfg)
	code, _, stderr := runSettingsCheck(cfg)
	if code != updater.ConfigCheckValidExit {
		t.Errorf("the check = %d, want %d; stderr=%s", code, updater.ConfigCheckValidExit, stderr)
	}
	requireCheckWroteNothing(t, cfg, before, dataDir)
	if got := namesIn(t, filepath.Dir(cfg)); !slices.Equal(got, []string{"Music", "bridge.yaml"}) {
		t.Errorf("after the check there is %q beside the settings", got)
	}
}

// TestServeDoesNotStartOverAnUploadFolderItCannotUse: a folder that takes no
// file is found by the start's own trial, and stops it with the setting's name:
// uploads never fall back to the libraries' own folders.
func TestServeDoesNotStartOverAnUploadFolderItCannotUse(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("a folder's mode stops nobody here")
	}
	// Should serve start all the same, it does so on ports of this test's own and
	// ends with the context.
	cfg, dataDir := checkedSettings(t, "listenAddress: 127.0.0.1:0\nadminAddress: "+closedAdminAddr(t)+
		"\ndisableHttp3: true\nmdns:\n  enabled: false\nupload:\n  stagingDir: uploads\n")
	staging := filepath.Join(filepath.Dir(cfg), "uploads")
	if err := os.Mkdir(staging, 0o500); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := runSettingsCheck(cfg); code != updater.ConfigCheckValidExit {
		t.Errorf("the check = %d, want %d: it tries no file; stderr=%s", code, updater.ConfigCheckValidExit, stderr)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var out, errs bytes.Buffer
	if code := runServe(ctx, serveOpts{configPath: cfg}, &out, &errs); code != 2 || !strings.Contains(errs.String(), "config: upload.stagingDir: the folder cannot be used") {
		t.Errorf("serve = %d, %q, want 2 and the setting's name", code, errs.String())
	}
	if _, err := os.Lstat(dataDir); !os.IsNotExist(err) {
		t.Errorf("serve made the data dir before it refused the folder (%v)", err)
	}
}

// uploadStep makes one request of an upload and answers its body, which must
// come with the status wanted.
func uploadStep(t *testing.T, do func(method, path, body string) *http.Response, method, path, body string, want int) map[string]any {
	t.Helper()
	resp := do(method, path, body)
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != want {
		t.Fatalf("%s %s = %d, want %d: %s (%v)", method, path, resp.StatusCode, want, raw, err)
	}
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return out
}

// firstFileOf is the id of a session's first file.
func firstFileOf(t *testing.T, session map[string]any) string {
	t.Helper()
	files, _ := session["files"].([]any)
	if len(files) == 0 {
		t.Fatalf("the session has no files: %v", session)
	}
	file, _ := files[0].(map[string]any)
	id, _ := file["id"].(string)
	return id
}

// TestServePreparesUploadsInTheFolderItIsTold: a start makes the folder for its
// own user, leaves nothing of its trial there and says in the log where uploads
// go; an upload through the console is prepared in it, with nothing of the file
// in the library, and its commit brings the file in.
func TestServePreparesUploadsInTheFolderItIsTold(t *testing.T) {
	rec := loggingtest.Record(t)
	b := startConsoleBridge(t, "upload:\n  enabled: true\n  minFreeBytes: 1\n  stagingDir: uploads\n", nil)
	staging := filepath.Join(filepath.Dir(b.lib), "uploads")
	info, err := os.Stat(staging)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
		t.Errorf("the folder is made with mode %v, want 0700", info.Mode().Perm())
	}
	if got := namesIn(t, staging); len(got) != 0 {
		t.Errorf("the start leaves %q in the folder", got)
	}

	do := func(method, path, body string) *http.Response {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, b.adminBase+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := b.console.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v; stderr=%s", method, path, err, b.stderr.String())
		}
		return resp
	}
	session := uploadStep(t, do, http.MethodPost, "/api/upload/sessions", `{"files":[{"path":"Album/01.flac","size":4}]}`, http.StatusCreated)
	at := "/api/upload/sessions/" + session["id"].(string)
	uploadStep(t, do, http.MethodPut, at+"/files/"+firstFileOf(t, session)+"?offset=0", "song", http.StatusOK)
	if got := append(namesIn(t, b.lib), namesIn(t, filepath.Join(b.lib, upload.StagingDirName))...); !slices.Equal(got, []string{upload.StagingDirName}) {
		t.Errorf("before the commit the library holds %q, want its own staging folder alone, and empty", got)
	}
	if got := namesIn(t, staging); len(got) != 1 {
		t.Errorf("the upload is in %q, want it in the one library's folder", got)
	}
	if out := uploadStep(t, do, http.MethodPost, at+"/commit", "", http.StatusOK); out["committed"] != 1.0 {
		t.Errorf("the commit answers %v", out)
	}
	if got, err := os.ReadFile(filepath.Join(b.lib, "Album", "01.flac")); string(got) != "song" {
		t.Errorf("the library's file holds %q (%v)", got, err)
	}
	// The sweeper's goroutine says it, so it may come after all of this.
	const line = "uploads are staged in the folder upload.stagingDir names"
	for end := time.Now().Add(30 * time.Second); len(rec.Lines(line)) == 0 && time.Now().Before(end); {
		time.Sleep(10 * time.Millisecond)
	}
	if said := rec.Lines(line); len(said) != 1 || !strings.Contains(said[0], " dir="+staging+" ") {
		t.Errorf("the start says %q of where uploads go, want one line with the folder", said)
	}
}

// TestAPublicServeFinishesAnUploadBesideALibraryItCannotRead: a public bridge
// starts while one library's folder gives a read error, and an upload for
// another library that lay in the staging folder is listed, sent on and
// committed.
func TestAPublicServeFinishesAnUploadBesideALibraryItCannotRead(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a path below a file reads as nothing there")
	}
	var begun *upload.Session
	console, session, lib, stderr := publicServeOverRoot(t, func(lib, cfgPath string) {
		dir := filepath.Dir(cfgPath)
		staging, blocked := filepath.Join(dir, "uploads"), filepath.Join(dir, "blocked")
		if err := os.WriteFile(blocked, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := config.Load(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		// The library that cannot be read comes first.
		roots := []string{filepath.Join(blocked, "Away"), lib}
		if err := config.Edit(cfgPath, func(next *config.Config) (bool, error) {
			next.LibraryRoots, next.Upload.StagingDir, next.Upload.MinFreeBytes = roots, staging, 1
			return true, nil
		}); err != nil {
			t.Fatalf("edit the settings (%v): %v", cfg.LibraryRoots, err)
		}
		if err := os.MkdirAll(staging, 0o700); err != nil {
			t.Fatal(err)
		}
		m := upload.NewManager(upload.Config{MinFreeBytes: 1}, func() []string { return roots }, upload.WithStagingDir(staging))
		if begun, err = m.Create([]upload.FileDecl{{Path: "Album/01.flac", Size: 4}}, upload.CreateOptions{Root: lib}); err != nil {
			t.Fatal(err)
		}
		if _, err := m.WriteChunk(begun.ID, begun.Files[0].ID, 0, strings.NewReader("so"), nil, 0); err != nil {
			t.Fatal(err)
		}
	})
	do := func(method, path, body string) *http.Response {
		t.Helper()
		return console.do(t, method, path, body, session, stderr)
	}
	resp := do(http.MethodGet, "/api/upload/sessions", "")
	defer resp.Body.Close()
	var listed []map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&listed); err != nil || len(listed) != 1 || listed[0]["id"] != begun.ID {
		t.Fatalf("the uploads listed = %d, %v (%v), want the one that was begun", resp.StatusCode, listed, err)
	}
	at := "/api/upload/sessions/" + begun.ID
	uploadStep(t, do, http.MethodPut, at+"/files/"+begun.Files[0].ID+"?offset=2", "ng", http.StatusOK)
	if out := uploadStep(t, do, http.MethodPost, at+"/commit", "", http.StatusOK); out["committed"] != 1.0 {
		t.Errorf("the commit answers %v", out)
	}
	if got, err := os.ReadFile(filepath.Join(lib, "Album", "01.flac")); string(got) != "song" {
		t.Errorf("the library's file holds %q (%v)", got, err)
	}
}

// TestTheCommandLineKeepsOtherFoldersOffTheUploads: with no bridge running,
// `bridge library add` and `bridge variants move` refuse a folder that is, holds
// or lies inside the one uploads are prepared in, through a link as well, before
// they change the settings or a row of the index. A folder beside it is taken.
func TestTheCommandLineKeepsOtherFoldersOffTheUploads(t *testing.T) {
	cfg, dataDir := checkedSettings(t, "listenAddress: 127.0.0.1:0\nadminAddress: "+closedAdminAddr(t)+"\nupload:\n  stagingDir: parent/uploads\n")
	dir := filepath.Dir(cfg)
	staging, beside := filepath.Join(dir, "parent", "uploads"), filepath.Join(dir, "More")
	inside, link := filepath.Join(staging, "inside"), filepath.Join(dir, "link")
	for _, d := range []string{inside, beside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "Music", "01.flac"), []byte("not a real flac"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out := runCLI(t, "scan", "--config", cfg); code != 0 {
		t.Fatalf("bridge scan = %d: %s", code, out)
	}
	rows := func() []string {
		t.Helper()
		store, err := manifest.OpenStore(manifest.DefaultDBPath(dataDir))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		paths, err := store.TrackPaths(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return paths
	}
	if got := rows(); !slices.Equal(got, []string{"01.flac"}) {
		t.Fatalf("the index holds %q before anything is asked", got)
	}
	choices := []string{staging, inside, filepath.Dir(staging)}
	if err := os.Symlink(staging, link); err == nil {
		choices = append(choices, link)
	}
	before := readFileBytes(t, cfg)
	for _, cmd := range []struct {
		name string
		args func(folder string) []string
		want int
	}{
		{"library add", func(folder string) []string { return []string{"library", "add", "--config", cfg, folder} }, 1},
		{"variants move", func(folder string) []string {
			return []string{"variants", "move", "--config", cfg, "--to", folder, "--confirm", "MOVE"}
		}, 2},
	} {
		for _, folder := range choices {
			t.Run(fmt.Sprintf("%s %s", cmd.name, filepath.Base(folder)), func(t *testing.T) {
				code, out := runCLI(t, cmd.args(folder)...)
				if code != cmd.want || !strings.Contains(out, "upload.stagingDir and the folder chosen must be two separate folders") {
					t.Errorf("= %d, %q, want %d and the setting's name", code, out, cmd.want)
				}
				if after := readFileBytes(t, cfg); !bytes.Equal(after, before) {
					t.Errorf("the settings changed:\n%s", after)
				}
				if got := rows(); !slices.Equal(got, []string{"01.flac"}) {
					t.Errorf("the index holds %q, want it as it was", got)
				}
			})
		}
	}
	if code, out := runCLI(t, "variants", "move", "--config", cfg, "--to", filepath.Join(dir, "Renditions"), "--confirm", "MOVE"); code != 0 {
		t.Errorf("bridge variants move to a folder beside it = %d: %s", code, out)
	}
	if code, out := runCLI(t, "library", "add", "--config", cfg, beside); code != 0 {
		t.Errorf("bridge library add of a folder beside it = %d: %s", code, out)
	}
}
