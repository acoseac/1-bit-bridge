package api

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"testing"
)

// TestABatchTakesItsFolderWithItsBlanks: a blank is part of the name it stands
// in (B1841), so a batch is of the folder its path names, and of the whole
// library for an empty path, or one of slashes and single dots, alone.
func TestABatchTakesItsFolderWithItsBlanks(t *testing.T) {
	for _, tc := range []struct {
		path, scope string
		refused     bool
	}{
		{path: "Live ", scope: "Live "},
		{path: " Live", scope: " Live"},
		{path: "A/Live /B", scope: "A/Live /B"},
		{path: " ", scope: " "},
		{path: ""},
		{path: "/./"},
		{path: " /..", refused: true},
		{path: " /../", refused: true},
		{path: "foo/..", refused: true},
		{path: ` \..`, refused: true},
	} {
		t.Run(strconv.Quote(tc.path), func(t *testing.T) {
			hs, tok, stub := batchFixture(t)
			resp := postJSON(t, hs, "/v1/upscale/batch", tok, map[string]string{"path": tc.path})
			defer resp.Body.Close()
			if tc.refused {
				if resp.StatusCode != http.StatusBadRequest || stub.submits != 0 {
					t.Fatalf("answered %d after %d submits, want 400 and none", resp.StatusCode, stub.submits)
				}
				assertWireErrorCode(t, resp, "bad_request")
				return
			}
			var got BatchSubmitResult
			if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != http.StatusAccepted || stub.submits != 1 || got.Path != tc.scope {
				t.Errorf("answered %d with the scope %q after %d submits, want 202 with %q after one",
					resp.StatusCode, got.Path, stub.submits, tc.scope)
			}
		})
	}
}

// TestASubmitWalksTheFolderItNamesAlone: with folders whose names differ in
// blanks alone, a submit queues the one track of the folder it names.
func TestASubmitWalksTheFolderItNamesAlone(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows keeps no folder name that ends in a blank")
	}
	folders := []string{"Live", "Live ", " Live", " "}
	for _, folder := range folders {
		t.Run(strconv.Quote(folder), func(t *testing.T) {
			tmp := t.TempDir()
			root := filepath.Join(tmp, "Music")
			for _, f := range folders {
				if err := os.MkdirAll(filepath.Join(root, f), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, f, "01.flac"), []byte("x"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			hs, tok, stub := upscaleServer(t, tmp, root, true, true)
			resp := postJSON(t, hs, "/v1/upscale", tok, UpscaleRequest{Path: folder})
			defer resp.Body.Close()
			if want := []string{folder + "/01.flac"}; resp.StatusCode != http.StatusAccepted || !slices.Equal(stub.calls, want) {
				t.Errorf("answered %d and queued %q, want 202 and %q", resp.StatusCode, stub.calls, want)
			}
		})
	}
}

// TestASubmitOfBlanksAloneIsNeverTheWholeLibrary: blanks alone name a folder
// that is not there, and a folder with its parent after it is refused. It runs
// on Windows too, which drops the blanks a path ends in, so that there the
// path of such a folder is its library root's.
func TestASubmitOfBlanksAloneIsNeverTheWholeLibrary(t *testing.T) {
	for _, tc := range []struct {
		path   string
		status int
		code   string
	}{
		{" ", http.StatusNotFound, "not_found"},
		{"  ", http.StatusNotFound, "not_found"},
		{" /..", http.StatusBadRequest, "bad_request"},
		{" /../", http.StatusBadRequest, "bad_request"},
		{"foo/..", http.StatusBadRequest, "bad_request"},
		{"", http.StatusBadRequest, "bad_request"},
	} {
		t.Run(strconv.Quote(tc.path), func(t *testing.T) {
			hs, tok, _, stub := upscaleFixture(t, true)
			resp := postJSON(t, hs, "/v1/upscale", tok, UpscaleRequest{Path: tc.path})
			defer resp.Body.Close()
			if resp.StatusCode != tc.status || len(stub.calls) != 0 {
				t.Fatalf("answered %d and queued %q, want %d and nothing", resp.StatusCode, stub.calls, tc.status)
			}
			assertWireErrorCode(t, resp, tc.code)
		})
	}
}
