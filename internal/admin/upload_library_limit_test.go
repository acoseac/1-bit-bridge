package admin

import (
	"bytes"
	"cmp"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/upload"
)

// The console over a bridge that holds its library to the number in the file
// upload.libraryLimitFile names (backlog B2004).

// limitLibrary has srv hold its library to 4000 bytes, as serve does with the
// setting, and answers what its host does to change that: a new file, renamed
// over the last.
func limitLibrary(t *testing.T, srv *Server) (set func(text string) error) {
	t.Helper()
	enableUploads(t, srv)
	file := filepath.Join(t.TempDir(), "library-limit")
	set = func(text string) error {
		return cmp.Or(os.WriteFile(file+".new", []byte(text), 0o600), os.Rename(file+".new", file))
	}
	if err := set("4000\n"); err != nil {
		t.Fatal(err)
	}
	srv.deps.Upload = upload.NewManager(upload.Config{}, srv.deps.Scanner.Roots,
		upload.WithLibraryLimitFile(file),
		upload.WithReclaimable(func(string) int64 { return 77 }),
		upload.WithFreeBytes(func(string) (int64, error) { return 1 << 40, nil }))
	return set
}

// libraryRefusals are the answers to an upload of 4000 bytes that an empty
// library may not take, each whole: its words, its numbers, and no path.
var libraryRefusals = []struct {
	name, limit string
	status      int
	body        map[string]any
}{
	{"a full library", "3999\n", http.StatusInsufficientStorage, map[string]any{
		"error":     "insufficient_storage",
		"message":   "Your library is full. Free up space or remove something, then try again.",
		"freeBytes": 3999.0, "neededBytes": 4000.0, "reclaimableBytes": 77.0,
	}},
	{"a limit that is no number", "a lot\n", http.StatusServiceUnavailable, map[string]any{
		"error":   "storage_unavailable",
		"message": "The library can't take more files just now. Try again shortly.",
	}},
}

// TestALibraryThatTakesNoMoreSaysSoAtACreateAndAtACommit: in the same words at
// both, and the upload that was sent whole is still there for the next try.
func TestALibraryThatTakesNoMoreSaysSoAtACreateAndAtACommit(t *testing.T) {
	for _, c := range libraryRefusals {
		t.Run(c.name, func(t *testing.T) {
			srv, cfg, _ := newTestServer(t)
			set, h, song := limitLibrary(t, srv), srv.Handler(), silence(4000-44)
			sess := createSession(t, srv, []map[string]any{{"path": "Artist/Album/01.wav", "size": len(song)}}, nil)
			sid, _ := sess["id"].(string)
			fid, _ := firstFile(t, sess)["id"].(string)
			if code, body := putChunk(t, h, sid, fid, 0, song, nil); code != http.StatusOK {
				t.Fatalf("chunk = %d, %v", code, body)
			}

			if err := set(c.limit); err != nil {
				t.Fatal(err)
			}
			at, more := "/api/upload/sessions/"+sid, map[string]any{"files": []any{map[string]any{"path": "Artist/Album/02.wav", "size": 4000}}}
			for _, ask := range []struct {
				what, path string
				body       any
			}{
				{"a create", "/api/upload/sessions", more},
				{"the commit", at + "/commit", nil},
			} {
				var out map[string]any
				if code := doJSON(t, h, http.MethodPost, ask.path, ask.body, &out); code != c.status || !reflect.DeepEqual(out, c.body) {
					t.Errorf("%s = %d %v, want %d %v", ask.what, code, out, c.status, c.body)
				}
			}
			var kept, done map[string]any
			if code := doJSON(t, h, http.MethodGet, at, nil, &kept); code != http.StatusOK || firstFile(t, kept)["offset"] != 4000.0 {
				t.Errorf("the refused upload reads back as %d %v, want all of its 4000 bytes there", code, kept)
			}

			if err := set("4000\n"); err != nil {
				t.Fatal(err)
			}
			if code := doJSON(t, h, http.MethodPost, at+"/commit", nil, &done); code != http.StatusOK || done["committed"] != 1.0 {
				t.Errorf("the commit with room again = %d %v", code, done)
			}
			if got, err := os.ReadFile(filepath.Join(cfg.LibraryRoots[0], "Artist", "Album", "01.wav")); !bytes.Equal(got, song) {
				t.Errorf("the library's file has %d bytes (%v), want the %d sent", len(got), err, len(song))
			}
		})
	}
}

// TestTheUploadPageKeepsAnUploadTheLibraryHasNoRoomFor runs the shipped upload
// page under node, where node is installed, against the console's real handlers,
// through uploadRetryRun. The limit changes as the commit arrives, every byte
// sent. The page shows the answer's sentence with Try again, and has the upload
// on its list of interrupted ones; Try again then commits the same session, with
// nothing sent twice.
func TestTheUploadPageKeepsAnUploadTheLibraryHasNoRoomFor(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; this test executes the shipped console source")
	}
	src := readConsoleJS(t, "static/app.js")
	prelude := extractJSConst(t, src, "API")
	for _, c := range []string{"const BYTE_UNITS = ", "const UPLOAD_PARALLEL_FILES = ", "const UPLOAD_DIGEST_RETRIES = ", "const UPLOAD_JUNK_NAMES = ", "const resumableReads = "} {
		prelude += jsStatement(t, src, c)
	}
	const shows = "const shown = () => ({\n"
	if strings.Count(uploadRetryRun, shows) != 1 {
		t.Fatal("premise: uploadRetryRun reads what the page shows in one place")
	}
	script := withReachedFunctions(t, prelude+strings.Replace(uploadRetryRun, shows, shows+"  listed: resumableSessions.map((s) => s.id),\n", 1), src,
		"wireUpload", "stageFiles", "startUpload", "retryUpload", "errorFromResponse")

	for _, c := range libraryRefusals {
		t.Run(c.name, func(t *testing.T) {
			srv, cfg, _ := newTestServer(t)
			set, h := limitLibrary(t, srv), srv.Handler()
			var mu sync.Mutex
			var sent []string // what the page asked the bridge to do
			var faults []error
			note := func(err error) {
				if err != nil {
					faults = append(faults, err)
				}
			}
			change := sync.OnceFunc(func() { note(set(c.limit)) })
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				if r.URL.Path == "/__test/back" {
					note(set("4000\n"))
					w.WriteHeader(http.StatusNoContent)
					return
				}
				if strings.HasSuffix(r.URL.Path, "/commit") {
					change()
				}
				if r.Method != http.MethodGet {
					sent = append(sent, r.Method+" "+r.URL.Path)
				}
				r.Host = testConsoleHost
				r.Header.Set("Origin", "http://"+testConsoleHost)
				h.ServeHTTP(w, r)
			}))
			t.Cleanup(ts.Close)

			song := strings.Repeat("song", 1000)
			raw := runScriptUnderNode(t, node, script, map[string]any{"base": ts.URL, "path": "New Album/01.flac", "bytes": song})
			type page struct {
				uploadPageShown
				Listed []string `json:"listed"`
			}
			var got struct{ Refused, Retried page }
			lines := strings.Split(strings.TrimSpace(string(raw)), "\n") // a node that warns writes before the last
			if err := json.Unmarshal([]byte(lines[len(lines)-1]), &got); err != nil {
				t.Fatalf("node answered %s: %v", raw, err)
			}
			srvBgScansWait(t, srv)

			mu.Lock()
			defer mu.Unlock()
			if len(faults) > 0 {
				t.Fatalf("the limit could not be changed: %v", faults)
			}
			if words, _ := c.body["message"].(string); !got.Refused.ReviewHidden || got.Refused.RetryHidden || !strings.Contains(got.Refused.Error, words) {
				t.Errorf("after the refused commit the page shows %+v, want %q and Try again", got.Refused, words)
			}
			if got.Retried.Error != "" || !got.Retried.RetryHidden || !strings.Contains(got.Retried.Result, "1 added") || len(got.Retried.Listed) != 0 {
				t.Errorf("after Try again the page shows %+v, want the file added and no upload on its list", got.Retried)
			}
			if len(got.Refused.Listed) != 1 {
				t.Fatalf("after the refused commit the page's list holds %q, want the upload", got.Refused.Listed)
			}
			at := "/api/upload/sessions/" + got.Refused.Listed[0]
			if len(sent) != 4 || !strings.HasPrefix(sent[1], "PUT "+at+"/files/") ||
				!slices.Equal(slices.Delete(slices.Clone(sent), 1, 2), []string{"POST /api/upload/sessions", "POST " + at + "/commit", "POST " + at + "/commit"}) {
				t.Errorf("the page sent %q, want one session, its one chunk and two commits of it", sent)
			}
			if got, err := os.ReadFile(filepath.Join(cfg.LibraryRoots[0], "New Album", "01.flac")); string(got) != song {
				t.Errorf("the library's file has %d bytes (%v), want the %d sent", len(got), err, len(song))
			}
		})
	}
}
