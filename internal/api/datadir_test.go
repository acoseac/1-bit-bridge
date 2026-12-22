package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/config"
	bridgefs "github.com/acoseac/1-bit-bridge/internal/fs"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/urlquery"
)

// The bridge's own data directory is never served as library content. Each
// server here is built as serve builds it, through New with cfg.DataDir set
// and the data directory's identity given to its resolver, over a data
// directory named state that holds a file named library.bin.

// fenceLibrary is a server over a library and the data directory beside it.
type fenceLibrary struct {
	hs    *httptest.Server
	token string
}

func newFenceLibrary(t *testing.T, roots []string, dataDir string, wrap func(*Server) *Server) fenceLibrary {
	t.Helper()
	state, err := fsutil.IdentifyDataDir(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	return serveFenceLibrary(t, roots, state, wrap)
}

// serveFenceLibrary is newFenceLibrary over a data directory identified
// already.
func serveFenceLibrary(t *testing.T, roots []string, state fsutil.DataDir, wrap func(*Server) *Server) fenceLibrary {
	t.Helper()
	cfg := &config.Config{
		LibraryRoots:  roots,
		DataDir:       state.Dir,
		ListenAddress: ":7788",
		LibraryName:   "Test",
	}
	store, err := auth.OpenStore(filepath.Join(t.TempDir(), "tokens.json"))
	if err != nil {
		t.Fatal(err)
	}
	raw, _, err := store.Mint("test")
	if err != nil {
		t.Fatal(err)
	}
	srv := New(cfg, store, nil, "fp")
	srv.Resolver().WithDataDir(state)
	if wrap != nil {
		srv = wrap(srv)
	}
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)
	return fenceLibrary{hs: hs, token: raw}
}

// fenceReply is what a client reads of an answer: its status, its headers
// but the two that change with every request, and its body.
type fenceReply struct {
	Status int
	Header http.Header
	Body   string
}

// get asks route for p; a read asks for the first four bytes, as a read must
// name a range.
func (l fenceLibrary) get(t *testing.T, route, p string) fenceReply {
	t.Helper()
	return l.ask(t, route+"?path="+urlquery.Escape(p), route == "/v1/read")
}

// ask sends a GET for target through the test server's own transport.
func (l fenceLibrary) ask(t *testing.T, target string, ranged bool) fenceReply {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, l.hs.URL+target, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+l.token)
	if ranged {
		req.Header.Set("Range", "bytes=0-3")
	}
	resp, err := l.hs.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	header := resp.Header.Clone()
	header.Del("Date")
	header.Del("X-Request-Id")
	return fenceReply{Status: resp.StatusCode, Header: header, Body: string(body)}
}

var fenceRoutes = []string{"/v1/list", "/v1/stat", "/v1/read", "/v1/download"}

// requireAnsweredAsMissing asks every route for each path and requires the
// answer it gives missing, a path that is not there: 404 not_found, the same
// body and the same headers.
func (l fenceLibrary) requireAnsweredAsMissing(t *testing.T, missing string, paths ...string) {
	t.Helper()
	for _, route := range fenceRoutes {
		want := l.get(t, route, missing)
		var envelope ErrorResponse
		if err := json.Unmarshal([]byte(want.Body), &envelope); err != nil || want.Status != http.StatusNotFound || envelope.Error != "not_found" {
			t.Fatalf("%s %q answered %d %s, want 404 not_found (the premise)", route, missing, want.Status, want.Body)
		}
		for _, p := range paths {
			if got := l.get(t, route, p); !reflect.DeepEqual(got, want) {
				t.Errorf("%s %q answered\n\t%+v\nwhere a path that is not there is answered\n\t%+v", route, p, got, want)
			}
		}
	}
}

// requireServed requires the file at p served whole, by its first bytes and
// by its stat.
func (l fenceLibrary) requireServed(t *testing.T, p string, content []byte) {
	t.Helper()
	if got := l.get(t, "/v1/download", p); got.Status != http.StatusOK || got.Body != string(content) {
		t.Errorf("/v1/download %q answered %d %q, want 200 %q", p, got.Status, got.Body, content)
	}
	if got := l.get(t, "/v1/read", p); got.Status != http.StatusPartialContent || got.Body != string(content[:4]) {
		t.Errorf("/v1/read %q answered %d %q, want 206 %q", p, got.Status, got.Body, content[:4])
	}
	if got := l.get(t, "/v1/stat", p); got.Status != http.StatusOK {
		t.Errorf("/v1/stat %q answered %d %s, want 200", p, got.Status, got.Body)
	}
}

// listNames lists p and returns the names of its entries.
func (l fenceLibrary) listNames(t *testing.T, p string) []string {
	t.Helper()
	got := l.get(t, "/v1/list", p)
	if got.Status != http.StatusOK {
		t.Fatalf("/v1/list %q answered %d %s, want 200", p, got.Status, got.Body)
	}
	var entries []Entry
	if err := json.Unmarshal([]byte(got.Body), &entries); err != nil {
		t.Fatalf("/v1/list %q: %v", p, err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name)
	}
	return names
}

func requireNames(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s lists %q, want %q", what, got, want)
	}
}

func writeFenceFile(t *testing.T, p string, content []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, content, 0o644); err != nil {
		t.Fatal(err)
	}
}

// symlinkOrSkip makes a symbolic link, and skips where the host gives none.
func symlinkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("this host makes no symbolic link: %v", err)
	}
}

var (
	trackBytes = []byte("track bytes")
	stateBytes = []byte("state bytes")
)

func TestTheRoutesServeNothingOfTheDataDirectoryInARoot(t *testing.T) {
	tmp := t.TempDir()
	music := filepath.Join(tmp, "Music")
	state := filepath.Join(music, "state")
	writeFenceFile(t, filepath.Join(music, "a.flac"), trackBytes)
	writeFenceFile(t, filepath.Join(music, "album", "b.flac"), trackBytes)
	writeFenceFile(t, filepath.Join(state, "library.bin"), stateBytes)
	writeFenceFile(t, filepath.Join(state, "sub", "c.bin"), stateBytes)

	check := func(t *testing.T, dataDir string, listed ...string) {
		lib := newFenceLibrary(t, []string{music}, dataDir, nil)
		requireNames(t, "the root", lib.listNames(t, ""), listed...)
		requireNames(t, "album", lib.listNames(t, "album"), "b.flac")
		lib.requireAnsweredAsMissing(t, "nothing.bin",
			"state", "state/library.bin", "state/sub", "state/sub/c.bin", "state/new.bin", "STATE/library.bin")
		lib.requireServed(t, "a.flac", trackBytes)
		lib.requireServed(t, "album/b.flac", trackBytes)
	}
	t.Run("as configured", func(t *testing.T) { check(t, state, "a.flac", "album") })
	// A listing goes by the name alone, and nothing it names is served.
	t.Run("through a link", func(t *testing.T) {
		link := filepath.Join(tmp, "state-link")
		symlinkOrSkip(t, state, link)
		check(t, link, "a.flac", "album", "state")
	})
}

func TestTheRoutesServeNothingThroughALinkIntoTheDataDirectory(t *testing.T) {
	tmp := t.TempDir()
	music := filepath.Join(tmp, "Music")
	state := filepath.Join(tmp, "state")
	elsewhere := filepath.Join(tmp, "elsewhere")
	writeFenceFile(t, filepath.Join(music, "a.flac"), trackBytes)
	writeFenceFile(t, filepath.Join(state, "library.bin"), stateBytes)
	writeFenceFile(t, filepath.Join(state, "sub", "c.bin"), stateBytes)
	writeFenceFile(t, filepath.Join(elsewhere, "d.flac"), trackBytes)
	symlinkOrSkip(t, state, filepath.Join(music, "to-state"))
	symlinkOrSkip(t, filepath.Join(state, "sub"), filepath.Join(music, "to-sub"))
	symlinkOrSkip(t, filepath.Join(state, "library.bin"), filepath.Join(music, "to-file.flac"))
	symlinkOrSkip(t, elsewhere, filepath.Join(music, "to-elsewhere"))
	symlinkOrSkip(t, filepath.Join(elsewhere, "d.flac"), filepath.Join(music, "to-d.flac"))

	lib := newFenceLibrary(t, []string{music}, state, nil)
	requireNames(t, "the root", lib.listNames(t, ""), "a.flac", "to-d.flac", "to-elsewhere", "to-file.flac", "to-state", "to-sub")
	lib.requireAnsweredAsMissing(t, "nothing.bin",
		"to-state", "to-state/library.bin", "to-state/sub/c.bin", "to-sub", "to-sub/c.bin", "to-file.flac")
	lib.requireServed(t, "a.flac", trackBytes)
	lib.requireServed(t, "to-d.flac", trackBytes)
	lib.requireServed(t, "to-elsewhere/d.flac", trackBytes)
}

func TestTheRoutesServeARootInsideTheDataDirectory(t *testing.T) {
	tmp := t.TempDir()
	state := filepath.Join(tmp, "state")
	inner := filepath.Join(state, "inner")
	writeFenceFile(t, filepath.Join(state, "library.bin"), stateBytes)
	writeFenceFile(t, filepath.Join(inner, "album", "b.flac"), trackBytes)
	symlinkOrSkip(t, state, filepath.Join(inner, "up"))
	symlinkOrSkip(t, filepath.Join(state, "library.bin"), filepath.Join(inner, "up.flac"))

	lib := newFenceLibrary(t, []string{inner}, state, nil)
	requireNames(t, "the root", lib.listNames(t, ""), "album", "up", "up.flac")
	requireNames(t, "album", lib.listNames(t, "album"), "b.flac")
	lib.requireServed(t, "album/b.flac", trackBytes)
	lib.requireAnsweredAsMissing(t, "nothing.bin", "up", "up/library.bin", "up.flac")
}

func TestTheRoutesServeNothingOfARootThatIsTheDataDirectory(t *testing.T) {
	tmp := t.TempDir()
	state := filepath.Join(tmp, "state")
	music := filepath.Join(tmp, "Music")
	gone := filepath.Join(tmp, "Gone")
	writeFenceFile(t, filepath.Join(state, "library.bin"), stateBytes)
	writeFenceFile(t, filepath.Join(music, "a.flac"), trackBytes)

	t.Run("its only root", func(t *testing.T) {
		lib := newFenceLibrary(t, []string{state}, state, nil)
		lib.requireAnsweredAsMissing(t, "nothing.bin", "", "library.bin", "new.bin")
	})
	t.Run("one of its roots", func(t *testing.T) {
		lib := newFenceLibrary(t, []string{state, music, gone}, state, nil)
		requireNames(t, "the top level", lib.listNames(t, ""), "Gone", "Music")
		lib.requireAnsweredAsMissing(t, "Music/nothing.bin", "state", "state/library.bin", "state/new.bin")
		lib.requireServed(t, "Music/a.flac", trackBytes)

		// A root that is away keeps its answer.
		got := lib.get(t, "/v1/stat", "Gone")
		var sr StatResponse
		if err := json.Unmarshal([]byte(got.Body), &sr); err != nil || got.Status != http.StatusOK ||
			sr.Reachable == nil || *sr.Reachable || sr.Reason != "not_mounted" {
			t.Errorf("/v1/stat Gone answered %d %s, want 200 with reachable false and not_mounted", got.Status, got.Body)
		}

		// The roots health names are the configured ones.
		resp, err := lib.hs.Client().Get(lib.hs.URL + "/v1/health")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var health HealthResponse
		if err := json.NewDecoder(resp.Body).Decode(&health); err != nil {
			t.Fatal(err)
		}
		requireNames(t, "/v1/health", health.LibraryRoots, "state", "Music", "Gone")
	})
}

// TestAFailedLookupKeepsItsOwnError: a folder above a file that cannot be
// looked at is answered as a stat that fails is, 500 internal, by every route,
// never as a path that is not there and never with the file.
func TestAFailedLookupKeepsItsOwnError(t *testing.T) {
	tmp := t.TempDir()
	music := filepath.Join(tmp, "Music")
	writeFenceFile(t, filepath.Join(music, "album", "b.flac"), trackBytes)
	writeFenceFile(t, filepath.Join(tmp, "state", "library.bin"), stateBytes)
	state, err := fsutil.IdentifyDataDir(filepath.Join(tmp, "state"))
	if err != nil {
		t.Fatal(err)
	}
	failing := &os.PathError{Op: "stat", Path: "album", Err: fs.ErrPermission}
	state.Stat = func(p string) (os.FileInfo, error) {
		if filepath.Base(p) == "album" {
			return nil, failing
		}
		return os.Stat(p)
	}
	resolver := bridgefs.New([]string{music}).WithDataDir(state)
	if abs, _, err := resolver.ResolveChecked("album/b.flac"); !errors.Is(err, failing) || errors.Is(err, bridgefs.ErrNotFound) {
		t.Errorf("ResolveChecked = %q, %v, want the lookup's own error", abs, err)
	}
	lib := serveFenceLibrary(t, []string{music}, state, nil)
	for _, c := range []struct{ route, path string }{
		{"/v1/list", "album"}, {"/v1/stat", "album/b.flac"}, {"/v1/read", "album/b.flac"}, {"/v1/download", "album/b.flac"},
	} {
		got := lib.get(t, c.route, c.path)
		var envelope ErrorResponse
		if err := json.Unmarshal([]byte(got.Body), &envelope); err != nil || got.Status != http.StatusInternalServerError || envelope.Error != "internal" {
			t.Errorf("%s %q answered %d %s, want 500 internal", c.route, c.path, got.Status, got.Body)
		}
	}
}

func TestARenditionInTheDataDirectoryIsStillServed(t *testing.T) {
	tmp := t.TempDir()
	music := filepath.Join(tmp, "Music")
	state := filepath.Join(music, "state")
	writeFenceFile(t, filepath.Join(music, "a.flac"), trackBytes)
	rendition := bytes.Repeat([]byte{0xCC}, 64)
	renditionFile := filepath.Join(state, "transcoded", "a-upscaled-v2-176400-24.flac")
	writeFenceFile(t, renditionFile, rendition)
	source, err := os.Stat(filepath.Join(music, "a.flac"))
	if err != nil {
		t.Fatal(err)
	}
	variants := newStubVariantStore()
	variants.records["a.flac|upscaled-v2-176400-24"] = &VariantRecord{
		SidecarPath:   renditionFile,
		SourceMTimeNS: source.ModTime().UnixNano(),
		SourceSize:    source.Size(),
	}

	lib := newFenceLibrary(t, []string{music}, state, func(s *Server) *Server {
		return s.WithUpscale(func() bool { return true }, variants)
	})
	got := lib.ask(t, "/v1/download?path=a.flac&variant=upscaled-v2-176400-24", false)
	if got.Status != http.StatusOK || got.Body != string(rendition) {
		t.Errorf("the rendition answered %d %q, want 200 and its bytes", got.Status, got.Body)
	}
}
