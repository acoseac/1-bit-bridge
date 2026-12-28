package admin

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/upload"
)

// The console over a bridge whose uploads are prepared in the folder
// upload.stagingDir names (backlog B1946).

// stageElsewhere has srv prepare uploads in a new folder outside its library,
// as serve does with the setting, and answers the folder. The two count as two
// disks unless opts say otherwise.
func stageElsewhere(t *testing.T, srv *Server, opts ...upload.Option) string {
	t.Helper()
	enableUploads(t, srv)
	staging := filepath.Join(t.TempDir(), "uploads")
	if err := os.Mkdir(staging, 0o700); err != nil {
		t.Fatal(err)
	}
	srv.deps.Upload = upload.NewManager(upload.Config{}, srv.deps.Scanner.Roots, append([]upload.Option{
		upload.WithStagingDir(staging),
		upload.WithSameVolume(func(string, string) (bool, error) { return false, nil }),
		upload.WithFreeBytes(func(string) (int64, error) { return 1 << 40, nil }),
	}, opts...)...)
	return staging
}

// silence is a WAV file of n bytes of 16-bit stereo silence at 44.1 kHz, which a
// scan indexes.
func silence(n int) []byte {
	head := binary.LittleEndian.AppendUint32([]byte("RIFF"), uint32(36+n))
	head = append(head, "WAVEfmt "...)
	for _, v := range []uint32{16, 1 | 2<<16, 44100, 176400, 4 | 16<<16} {
		head = binary.LittleEndian.AppendUint32(head, v)
	}
	head = binary.LittleEndian.AppendUint32(append(head, "data"...), uint32(n))
	return append(head, make([]byte, n)...)
}

// arrived waits until ch is closed.
func arrived(t *testing.T, what string, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(30 * time.Second):
		t.Fatalf("%s: nothing after 30 s", what)
	}
}

// TestACommitThatCopiesRefusesDiscardAndOutlivesItsClient: while the bridge
// copies an upload into the library, a discard is answered 409 commit_in_flight
// and removes nothing. The client may leave, as a proxy that gives up does: the
// commit goes on, the file lands, and the scan that indexes it starts.
func TestACommitThatCopiesRefusesDiscardAndOutlivesItsClient(t *testing.T) {
	srv, cfg, _ := newTestServer(t)
	copied, let := make(chan struct{}), make(chan struct{})
	letGo := sync.OnceFunc(func() { close(let) })
	var looks atomic.Int32
	stageElsewhere(t, srv, upload.WithDestStat(func(path string) (os.FileInfo, error) {
		if looks.Add(1) == 2 { // the look at the destination once the copy is made
			close(copied)
			<-let
		}
		return os.Stat(path)
	}))
	song := silence(20_000)
	sess := createSession(t, srv, []map[string]any{{"path": "Artist/Album/01.wav", "size": len(song)}}, nil)
	sid, _ := sess["id"].(string)
	fid, _ := firstFile(t, sess)["id"].(string)
	if code, body := putChunk(t, srv.Handler(), sid, fid, 0, song, nil); code != http.StatusOK {
		t.Fatalf("chunk = %d, %v", code, body)
	}

	h, left, over := srv.Handler(), make(chan struct{}), make(chan struct{})
	console := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(over)
		defer context.AfterFunc(r.Context(), func() { close(left) })()
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(console.Close)
	t.Cleanup(letGo) // before the server's close, which waits for the commit
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	answer := make(chan error, 1)
	go func() {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, console.URL+"/api/upload/sessions/"+sid+"/commit", nil)
		if err != nil {
			answer <- err
			return
		}
		req.Host = testConsoleHost
		resp, err := console.Client().Do(req)
		if err == nil {
			_ = resp.Body.Close()
			err = fmt.Errorf("answered %d", resp.StatusCode)
		}
		answer <- err
	}()
	select {
	case <-copied:
	case err := <-answer:
		t.Fatalf("the commit is over before its copy could be held: %v", err)
	case <-time.After(30 * time.Second):
		t.Fatal("the commit makes no copy")
	}

	var refused map[string]any
	if code := doJSON(t, h, http.MethodDelete, "/api/upload/sessions/"+sid, nil, &refused); code != http.StatusConflict || refused["error"] != "commit_in_flight" {
		t.Errorf("a discard during the commit = %d, %v, want 409 commit_in_flight", code, refused)
	}
	if said, _ := refused["message"].(string); !strings.Contains(said, "finishing this upload") {
		t.Errorf("a discard during the commit says %q", said)
	}
	leave()
	if err := <-answer; !errors.Is(err, context.Canceled) {
		t.Fatalf("the client that leaves is told %v", err)
	}
	arrived(t, "the bridge sees that its client left", left)
	letGo()
	arrived(t, "the commit's end", over)

	if got := readFileOrNil(filepath.Join(cfg.LibraryRoots[0], "Artist", "Album", "01.wav")); !bytes.Equal(got, song) {
		t.Errorf("the library's file has %d bytes, want the %d uploaded", len(got), len(song))
	}
	srvBgScansWait(t, srv)
	if paths, err := srv.deps.Manifest.TrackPaths(t.Context()); err != nil || !slices.Equal(paths, []string{"Artist/Album/01.wav"}) {
		t.Errorf("the scan after the commit indexed %q (%v), want the file that landed", paths, err)
	}
	if code := doJSON(t, h, http.MethodDelete, "/api/upload/sessions/"+sid, nil, nil); code != http.StatusNotFound {
		t.Errorf("a discard after the commit = %d, want 404", code)
	}
}

// TestAFolderThatOverlapsTheUploadFolderIsRefusedAtTheConsole: a library root
// and a renditions folder that is, holds or lies inside the folder uploads are
// prepared in are refused with the setting's name, through a link as well, and
// nothing changes: not bridge.yaml, not the live config, not the scanner's
// roots, not a row of the index. A folder beside it is taken.
func TestAFolderThatOverlapsTheUploadFolderIsRefusedAtTheConsole(t *testing.T) {
	srv, cfg, cfgPath := newTestServer(t)
	seedLibraryFile(t, cfg.LibraryRoots[0], "01.wav", string(silence(400)))
	if _, err := srv.deps.Scanner.Scan(t.Context()); err != nil {
		t.Fatal(err)
	}
	top := t.TempDir()
	staging, link := filepath.Join(top, "parent", "uploads"), filepath.Join(top, "link")
	inside, beside, more := filepath.Join(staging, "inside"), filepath.Join(top, "beside"), filepath.Join(top, "More")
	for _, dir := range []string{inside, beside, more} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	choices := []string{staging, inside, filepath.Dir(staging)}
	if err := os.Symlink(inside, link); err == nil {
		choices = append(choices, link)
	}
	cfg = config.Clone(cfg)
	cfg.Upload.StagingDir = staging
	if err := saveConfigAt(cfg, cfgPath); err != nil {
		t.Fatal(err)
	}
	srv.deps.CfgHolder.Store(cfg)

	state := func() map[string]string {
		t.Helper()
		rows, err := srv.deps.Manifest.TrackPaths(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		live := srv.deps.CfgHolder.Load()
		return map[string]string{
			"bridge.yaml": string(readFileOrNil(cfgPath)),
			"live roots":  strings.Join(live.LibraryRoots, "\n"),
			"renditions":  live.Upscale.VariantsDir,
			"scanned":     strings.Join(srv.deps.Scanner.Roots(), "\n"),
			"rows":        strings.Join(rows, "\n"),
		}
	}
	before := state()
	if before["rows"] != "01.wav" {
		t.Fatalf("the index holds %q before anything is asked", before["rows"])
	}
	for _, route := range []struct {
		path string
		want int
		says string
	}{
		{"/api/roots", http.StatusConflict, "the folder chosen"},
		{"/api/upscale/variants-dir", http.StatusBadRequest, "upscale.variantsDir"},
	} {
		for _, dir := range choices {
			var out map[string]any
			code := doJSON(t, srv.Handler(), http.MethodPost, route.path, map[string]string{"path": dir}, &out)
			said, _ := out["message"].(string)
			if code != route.want || out["error"] != "overlaps-upload-staging" ||
				!strings.Contains(said, "upload.stagingDir and "+route.says) || strings.Contains(said, top) {
				t.Errorf("%s with %s = %d, %v, want %d overlaps-upload-staging with the setting's name and no path",
					route.path, strings.TrimPrefix(dir, top), code, out, route.want)
			}
			if after := state(); !maps.Equal(after, before) {
				t.Errorf("%s with %s changes %v, want %v", route.path, strings.TrimPrefix(dir, top), after, before)
			}
		}
	}
	if code := doJSON(t, srv.Handler(), http.MethodPost, "/api/upscale/variants-dir", map[string]string{"path": beside}, nil); code != http.StatusOK {
		t.Errorf("a renditions folder beside the uploads' = %d, want 200", code)
	}
	if code := doJSON(t, srv.Handler(), http.MethodPost, "/api/roots", map[string]string{"path": more}, nil); code != http.StatusCreated {
		t.Errorf("a library root beside the uploads' = %d, want 201", code)
	}
	srvBgScansWait(t, srv)
}

// TestAFullUploadFolderIsToldFromAFullLibrary: the answer to an upload there is
// no room for keeps its code and its numbers. Its sentence says which disk is
// full, and only a full library names what its trash could free.
func TestAFullUploadFolderIsToldFromAFullLibrary(t *testing.T) {
	const library = "Your library is full. Free up space or remove something, then try again."
	for _, tc := range []struct {
		name          string
		staging, lib  int64
		oneDisk       bool
		message       string
		need, reclaim float64
	}{
		{"the upload folder's disk", 5, 1 << 40, false, "The bridge's upload folder is full. Free up space on its disk, then try again.", 100, 0},
		{"the library's", 1 << 40, 5, false, library, 100, 77},
		{"one disk for both", 5, 5, true, library, 200, 77},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, cfg, _ := newTestServer(t)
			var staging string
			staging = stageElsewhere(t, srv,
				upload.WithReclaimable(func(string) int64 { return 77 }),
				upload.WithSameVolume(func(string, string) (bool, error) { return tc.oneDisk, nil }),
				upload.WithFreeBytes(func(dir string) (int64, error) {
					if dir == staging {
						return tc.staging, nil
					}
					return tc.lib, nil
				}))
			var out map[string]any
			code := doJSON(t, srv.Handler(), http.MethodPost, "/api/upload/sessions",
				map[string]any{"files": []map[string]any{{"path": "01.wav", "size": 100}}}, &out)
			want := map[string]any{
				"error": "insufficient_storage", "message": tc.message, "freeBytes": float64(5),
				"neededBytes": tc.need + upload.DefaultMinFreeBytes, "reclaimableBytes": tc.reclaim,
			}
			if code != http.StatusInsufficientStorage || !maps.Equal(out, want) {
				t.Errorf("the create = %d, %v, want 507, %v", code, out, want)
			}
			if entries, err := os.ReadDir(cfg.LibraryRoots[0]); err != nil || len(entries) != 0 {
				t.Errorf("a refused create left %v in the library (%v)", entries, err)
			}
		})
	}
}

// TestAnUploadFolderThatIsGoneIsToldAsASetting: an upload into a staging folder
// whose disk is away is refused as a fault of the deployment, in words that name
// the setting and no path.
func TestAnUploadFolderThatIsGoneIsToldAsASetting(t *testing.T) {
	srv, _, _ := newTestServer(t)
	staging := stageElsewhere(t, srv)
	if err := os.Remove(staging); err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	code := doJSON(t, srv.Handler(), http.MethodPost, "/api/upload/sessions",
		map[string]any{"files": []map[string]any{{"path": "01.wav", "size": 100}}}, &out)
	said, _ := out["message"].(string)
	if code != http.StatusServiceUnavailable || out["error"] != "library_read_only" ||
		!strings.Contains(said, "upload.stagingDir") || strings.Contains(said, filepath.Dir(staging)) {
		t.Errorf("the create = %d, %v, want 503 with the setting's name and no path", code, out)
	}
}
