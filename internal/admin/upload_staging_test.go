package admin

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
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

// setUploadFolderBesideTheConsole tells the console's holder the config file as
// serve's boot read leaves it, then sets upload.stagingDir in the file as
// another writer does, and returns what that writer left.
func setUploadFolderBesideTheConsole(t *testing.T, srv *Server, cfgPath, staging string) []byte {
	t.Helper()
	recordBootRead(t, srv, cfgPath)
	if err := config.Edit(cfgPath, func(c *config.Config) (bool, error) {
		c.Upload.StagingDir = staging
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	return readFileOrNil(cfgPath)
}

// TestARootAddedOverAnUploadFolderSetSinceWipesNothing: another writer sets
// upload.stagingDir inside a folder the console then adds as the second root.
// The live config names no such folder, so only the file the save would write
// shows that the next start would refuse it, and it is asked before the wipe
// that a library going from one root to two takes.
func TestARootAddedOverAnUploadFolderSetSinceWipesNothing(t *testing.T) {
	rec := loggingtest.Record(t)
	srv, dataDir, cfgPath, _, _, _ := seedSingleRootTrack(t)
	sidecar := seedRendition(t, srv, dataDir, singleRootSong)
	roots := slices.Clone(srv.deps.Scanner.Roots())
	extra := emptyExtraRoot(t, dataDir)
	edited := setUploadFolderBesideTheConsole(t, srv, cfgPath, filepath.Join(extra, "uploads"))
	requireTheRootChangeRefused(t, srv, dataDir, cfgPath, http.MethodPost, map[string]string{"path": extra}, sidecar, roots,
		func() []byte { return edited })
	if len(rec.Carrying("upload.stagingDir and a library folder")) == 0 {
		t.Error("the log does not say which two folders overlap")
	}
}

// TestARenditionsMoveOverAnUploadFolderSetSinceIsRefused: the same for the
// folder the renditions are moved to, which nothing but the save asks about: the
// file and the live config stay as they were.
func TestARenditionsMoveOverAnUploadFolderSetSinceIsRefused(t *testing.T) {
	rec := loggingtest.Record(t)
	srv, dataDir, cfgPath, _, _, _ := seedSingleRootTrack(t)
	sidecar := seedRendition(t, srv, dataDir, singleRootSong)
	live := srv.deps.CfgHolder.Load().Upscale.VariantsDir
	staging := filepath.Join(t.TempDir(), "parent", "uploads")
	edited := setUploadFolderBesideTheConsole(t, srv, cfgPath, staging)
	for _, dir := range []string{staging, filepath.Join(staging, "inside"), filepath.Dir(staging)} {
		var out map[string]any
		if code := doJSON(t, srv.Handler(), http.MethodPost, "/api/upscale/variants-dir", map[string]string{"path": dir}, &out); code != http.StatusInternalServerError {
			t.Errorf("a renditions folder over the uploads' = %d, %v, want 500", code, out)
		}
		if got := readFileOrNil(cfgPath); !bytes.Equal(got, edited) {
			t.Errorf("the refused move wrote the config:\n%s", got)
		}
		if got := srv.deps.CfgHolder.Load().Upscale.VariantsDir; got != live {
			t.Errorf("the refused move is live: %q, want %q", got, live)
		}
	}
	if _, err := os.Stat(sidecar); err != nil {
		t.Errorf("a refused move takes a rendition: %v", err)
	}
	if len(rec.Carrying("upload.stagingDir and upscale.variantsDir")) == 0 {
		t.Error("the log does not say which two folders overlap")
	}
}

// TestACommitWithoutItsLibraryIsRefusedAtTheConsole: the volume of a library
// nothing is indexed of goes away before the commit, and the guard takes the
// folder left there for the library. The commit is refused with the guard's own
// code, for which the page offers to try again, in words that name no path; and
// the same session lands its file once the volume is back.
func TestACommitWithoutItsLibraryIsRefusedAtTheConsole(t *testing.T) {
	srv, cfg, _ := newTestServer(t)
	stageElsewhere(t, srv, upload.WithRootGuard(srv.deps.Scanner.WriteGuard(srv.deps.ScanCtx)))
	root, aside, song := cfg.LibraryRoots[0], filepath.Join(t.TempDir(), "volume"), silence(20_000)
	sess := createSession(t, srv, []map[string]any{{"path": "Album/01.wav", "size": len(song)}}, nil)
	sid, _ := sess["id"].(string)
	fid, _ := firstFile(t, sess)["id"].(string)
	if code, body := putChunk(t, srv.Handler(), sid, fid, 0, song, nil); code != http.StatusOK {
		t.Fatalf("chunk = %d, %v", code, body)
	}
	commit := func() (int, map[string]any) {
		var out map[string]any
		return doJSON(t, srv.Handler(), http.MethodPost, "/api/upload/sessions/"+sid+"/commit", nil, &out), out
	}

	if err := cmp.Or(os.Rename(root, aside), os.Mkdir(root, 0o755)); err != nil {
		t.Fatal(err)
	}
	code, out := commit()
	said, _ := out["message"].(string)
	if code != http.StatusConflict || out["error"] != "root_not_mounted" ||
		!strings.Contains(said, "not the one the upload was begun in") || strings.Contains(said, filepath.Dir(root)) {
		t.Errorf("the commit = %d, %v, want 409 root_not_mounted with what to do and no path", code, out)
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatalf("the refused commit left %v where the volume was (%v)", entries, err)
	}
	if err := cmp.Or(os.Remove(root), os.Rename(aside, root)); err != nil {
		t.Fatal(err)
	}
	if code, out := commit(); code != http.StatusOK {
		t.Errorf("the commit once the volume is back = %d, %v, want 200", code, out)
	}
	if got := readFileOrNil(filepath.Join(root, "Album", "01.wav")); !bytes.Equal(got, song) {
		t.Errorf("the library's file has %d bytes, want the %d uploaded", len(got), len(song))
	}
	srvBgScansWait(t, srv)
}

// TestAListOfUploadsThatMissesAPlaceIsAnErrorAtTheConsole: the page takes a list
// for all there is, and loses an upload that one leaves out. With a place that
// cannot be read the answer is 500, for which the page keeps what it had, and the
// log names the place, which the answer does not.
func TestAListOfUploadsThatMissesAPlaceIsAnErrorAtTheConsole(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a file in the place of a folder reads as nothing there")
	}
	rec := loggingtest.Record(t)
	srv, cfg, _ := newTestServer(t)
	stageElsewhere(t, srv)
	sess := createSession(t, srv, []map[string]any{{"path": "01.wav", "size": 100}}, nil)
	own, aside := filepath.Join(cfg.LibraryRoots[0], upload.StagingDirName), filepath.Join(t.TempDir(), "aside")
	// The answer, with its status and, of a list, the ids alone.
	list := func() string {
		var out any
		code := doJSON(t, srv.Handler(), http.MethodGet, "/api/upload/sessions", nil, &out)
		if uploads, ok := out.([]any); ok {
			for i := range uploads {
				up, _ := uploads[i].(map[string]any)
				uploads[i] = up["id"]
			}
		}
		return fmt.Sprint(code, out)
	}

	if err := cmp.Or(os.Rename(own, aside), os.WriteFile(own, nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	if got, want := list(), fmt.Sprint(500, map[string]any{"error": "internal", "message": "upload failed"}); got != want {
		t.Errorf("a list with a place that cannot be read = %s, want %s", got, want)
	}
	if len(rec.Carrying(own)) == 0 {
		t.Error("the log does not name the place that cannot be read")
	}
	if err := cmp.Or(os.Remove(own), os.Rename(aside, own)); err != nil {
		t.Fatal(err)
	}
	if got, want := list(), fmt.Sprint(200, []any{sess["id"]}); got != want {
		t.Errorf("a list once the place can be read again = %s, want %s", got, want)
	}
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
	requireTheUploadFolderIsNamed(t, srv, staging)
}

// TestAnUploadFolderTheBridgeMayNotEnterIsToldAsASetting: so is one into a
// staging folder the bridge may not enter, with the data directory fenced off as
// serve fences it, whose look at where an upload leads that folder is none of.
func TestAnUploadFolderTheBridgeMayNotEnterIsToldAsASetting(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("a folder's mode stops nobody here")
	}
	srv, cfg, _ := newTestServer(t)
	dataDir, err := fsutil.IdentifyDataDir(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	staging := stageElsewhere(t, srv, upload.WithDataDir(dataDir))
	if err := os.Chmod(staging, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(staging, 0o700) })
	requireTheUploadFolderIsNamed(t, srv, staging)
}

// requireTheUploadFolderIsNamed asks srv for an upload it cannot stage in
// staging.
func requireTheUploadFolderIsNamed(t *testing.T, srv *Server, staging string) {
	t.Helper()
	var out map[string]any
	code := doJSON(t, srv.Handler(), http.MethodPost, "/api/upload/sessions",
		map[string]any{"files": []map[string]any{{"path": "01.wav", "size": 100}}}, &out)
	said, _ := out["message"].(string)
	if code != http.StatusServiceUnavailable || out["error"] != "library_read_only" ||
		!strings.Contains(said, "upload.stagingDir") || strings.Contains(said, filepath.Dir(staging)) {
		t.Errorf("the create = %d, %v, want 503 with the setting's name and no path", code, out)
	}
}
