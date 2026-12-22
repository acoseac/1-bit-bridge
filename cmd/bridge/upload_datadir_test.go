package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A public serve whose library root is the folder its configuration and its
// data directory are in: the bridge's own data directory is never served as
// library content, and the console's uploads write nothing into it.

// publicServeOverItsOwnFolder inits a public install whose library root is
// the folder its configuration is in, lets prepare change that folder, turns
// uploads on, starts bridge serve and signs in to its console, returning the
// console, the session, the root, the data directory and serve's stderr.
func publicServeOverItsOwnFolder(t *testing.T, prepare func(root, dataDir string)) (*liveConsole, string, string, string, *safeBuffer) {
	t.Helper()
	root := t.TempDir()
	ports := pickPublicInitPorts(t)
	code, out := publicInit(t, root, ports, "Live", "--library", root)
	if code != 0 {
		t.Fatalf("bridge init --public = %d:\n%s", code, out)
	}
	password := mintedPassword(t, out)
	cfgPath := filepath.Join(root, "bridge.yaml")
	dataDir := filepath.Join(root, "data")
	if info, err := os.Stat(dataDir); err != nil || !info.IsDir() {
		t.Fatalf("premise: the init wrote no data directory in the root's data folder: %v", err)
	}
	// UDP is not what this is about, and the port picked free for TCP is not
	// known to be free for UDP.
	appendToFile(t, cfgPath, "disableHttp3: true\nupload:\n  enabled: true\n")
	prepare(root, dataDir)

	console := newLiveConsole(ports.admin)
	ctx, cancel := context.WithCancel(context.Background())
	stdout, stderr := &safeBuffer{}, &safeBuffer{}
	done := make(chan int, 1)
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		done <- run(ctx, []string{"serve", "--config", cfgPath}, stdout, stderr)
	}()
	drainServeOnCleanup(t, cancel, exited, done, stderr)
	waitForAdminReady(t, console.addr, done, stderr)
	return console, console.login(t, password, http.StatusOK, stderr), root, dataDir, stderr
}

// consoleAnswer sends a request to the console and answers its status and its
// decoded body.
func consoleAnswer(t *testing.T, c *liveConsole, method, path, body, session string, stderr *safeBuffer) (int, map[string]any) {
	t.Helper()
	resp := c.do(t, method, path, body, session, stderr)
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

// TestAPublicBridgesConsoleUploadsNothingIntoItsDataDirectory: an upload to a
// destination in the data directory, spelled through it or through a link to
// it, is answered 404 not_found, naming no path; and an upload elsewhere in
// the root, whose folder becomes a link to the data directory before its
// commit, has its commit answered so too, nothing landing there.
func TestAPublicBridgesConsoleUploadsNothingIntoItsDataDirectory(t *testing.T) {
	linked := false
	console, session, root, dataDir, stderr := publicServeOverItsOwnFolder(t, func(root, dataDir string) {
		linked = os.Symlink(dataDir, filepath.Join(root, "alias")) == nil
	})
	notFound := func(what string, code int, out map[string]any) {
		t.Helper()
		if code != http.StatusNotFound || out["error"] != "not_found" {
			t.Errorf("%s = %d %v, want 404 not_found", what, code, out)
		}
		if msg, _ := out["message"].(string); strings.Contains(msg, root) {
			t.Errorf("%s is answered %q, which names a path", what, msg)
		}
	}

	paths := []string{"data/01.flac"}
	if linked {
		paths = append(paths, "alias/01.flac")
	}
	for _, p := range paths {
		code, out := consoleAnswer(t, console, http.MethodPost, "/api/upload/sessions",
			`{"files":[{"path":"`+p+`","size":4}]}`, session, stderr)
		notFound("an upload to "+p, code, out)
	}

	code, created := consoleAnswer(t, console, http.MethodPost, "/api/upload/sessions",
		`{"files":[{"path":"Album/01.flac","size":4}]}`, session, stderr)
	if code != http.StatusCreated {
		t.Fatalf("an upload to Album/01.flac = %d %v, want 201", code, created)
	}
	sid, _ := created["id"].(string)
	files, _ := created["files"].([]any)
	if sid == "" || len(files) != 1 {
		t.Fatalf("the session created = %v", created)
	}
	file, _ := files[0].(map[string]any)
	fid, _ := file["id"].(string)
	if code, out := consoleAnswer(t, console, http.MethodPut,
		"/api/upload/sessions/"+sid+"/files/"+fid+"?offset=0", "DATA", session, stderr); code != http.StatusOK {
		t.Fatalf("the chunk = %d %v", code, out)
	}
	if err := os.Symlink(dataDir, filepath.Join(root, "Album")); err != nil {
		t.Skipf("this host cannot make a symbolic link: %v", err)
	}
	code, out := consoleAnswer(t, console, http.MethodPost, "/api/upload/sessions/"+sid+"/commit", "", session, stderr)
	notFound("the commit of Album/01.flac, its folder a link to the data directory", code, out)
	if _, err := os.Lstat(filepath.Join(dataDir, "01.flac")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the commit put the file in the data directory: %v", err)
	}
}
