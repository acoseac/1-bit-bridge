package main

// What asks the disk for the bridge's own data directory, and what does not.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/api"
	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/formatgate"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// TestResolveAndScanAskTheDiskNothingMore: a scan, a resolution, the DLNA
// index and the names of a listing know the data directory by its name, so
// none looks at the disk for it, and a listing looks for the folder it lists
// alone, whatever that folder holds.
func TestResolveAndScanAskTheDiskNothingMore(t *testing.T) {
	for _, tc := range []struct{ name, state string }{
		{"with the data directory in a root", "music/state"},
		{"with none in a root", "state"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			music, more := filepath.Join(tmp, "music"), filepath.Join(tmp, "more")
			state := filepath.Join(tmp, filepath.FromSlash(tc.state))
			for _, p := range []string{"album/a.flac", "album/a.lrc", "album/cover.jpg", "bare/b.flac"} {
				writeSpelled(t, filepath.Join(music, filepath.FromSlash(p)), "content")
			}
			writeSpelled(t, filepath.Join(more, "c.flac"), "content")
			writeSpelled(t, filepath.Join(state, "x.flac"), "content")
			linkSpelled(t, filepath.Join(music, "album", "a.flac"), filepath.Join(music, "album", "again.flac"))

			var looks atomic.Int64
			dataDir := identifiedDataDir(t, state)
			dataDir.Stat = func(p string) (os.FileInfo, error) { looks.Add(1); return os.Stat(p) }
			requireNoLook := func(what string) {
				t.Helper()
				if n := looks.Swap(0); n != 0 {
					t.Errorf("%s looks at the disk %d times for the data directory, want none", what, n)
				}
			}
			roots := []string{music, more}
			store, err := manifest.OpenStore(filepath.Join(t.TempDir(), "index.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = store.Close() })
			scanner := manifest.NewScanner(roots, store, t.TempDir())
			scanner.SetDataDir(dataDir)
			if _, err := scanner.Scan(context.Background()); err != nil {
				t.Fatal(err)
			}
			requireNoLook("a scan")

			cfg := &config.Config{LibraryRoots: roots, DataDir: state, ListenAddress: ":7788", LibraryName: "Test"}
			tokens, err := auth.OpenStore(filepath.Join(t.TempDir(), "tokens.json"))
			if err != nil {
				t.Fatal(err)
			}
			token, _, err := tokens.Mint("test")
			if err != nil {
				t.Fatal(err)
			}
			srv := api.New(cfg, tokens, nil, "fp")
			resolver := srv.Resolver().WithDataDir(dataDir)
			for _, p := range []string{"music", "music/album/a.flac", "music/state/x.flac", "more/c.flac"} {
				_, _ = resolver.Resolve(p)
				_, _, _ = resolver.SplitRoot(p)
			}
			requireNoLook("a resolution")
			if tracks := newManifestLibraryAdapter(store, resolver, roots, formatgate.All(), testLogger()).ListTrackInfos(); len(tracks) != 4 {
				t.Fatalf("premise: the DLNA index holds %d tracks, want the library's 4", len(tracks))
			}
			requireNoLook("the DLNA index")

			// get asks a route for p and answers how often it looked.
			get := func(route, p string, entries int) int64 {
				t.Helper()
				req := httptest.NewRequest(http.MethodGet, route+"?path="+p, nil)
				req.Header.Set("Authorization", "Bearer "+token)
				rec := httptest.NewRecorder()
				srv.Handler().ServeHTTP(rec, req)
				var listed []api.Entry
				if route == "/v1/list" {
					_ = json.Unmarshal(rec.Body.Bytes(), &listed)
				}
				if rec.Code != http.StatusOK || len(listed) != entries {
					t.Fatalf("%s %q = %d %s, want 200 and %d entries", route, p, rec.Code, rec.Body, entries)
				}
				return looks.Swap(0)
			}
			for _, at := range []struct {
				route, path string
				entries     int
			}{{"/v1/list", "", 2}, {"/v1/stat", "music", 0}} {
				if n := get(at.route, at.path, at.entries); n != 0 {
					t.Errorf("%s of %q looks at the disk %d times for the data directory, want none", at.route, at.path, n)
				}
			}
			bare, album := get("/v1/list", "music/bare", 1), get("/v1/list", "music/album", 4)
			if bare == 0 || album != bare {
				t.Errorf("a folder of 1 entry is listed with %d looks and one of 4 with %d, want the same, for the folder alone", bare, album)
			}
		})
	}
}

// TestServeRefusesToStartWithoutTheDataDirectorysIdentity: a data directory
// that cannot be identified once the database is open ends serve's start, in a
// line that names the setting and no path. One that may be written and passed
// through but not read, here from right before serve writes its first file in
// it, is such a one.
func TestServeRefusesToStartWithoutTheDataDirectorysIdentity(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a folder this process may not read")
	}
	cfg := writeValidConfig(t)
	dataDir, pair := filepath.Join(filepath.Dir(cfg), "state"), filepath.Join(filepath.Dir(cfg), "pair")
	// The certificate elsewhere: minted in the data directory, it would set
	// that folder's mode again.
	appendToFile(t, cfg, "dataDir: "+dataDir+"\ntlsCertPath: "+filepath.Join(pair, "server.crt")+"\ntlsKeyPath: "+filepath.Join(pair, "server.key")+"\n")
	store, err := manifest.OpenStore(manifest.DefaultDBPath(dataDir)) // its first open migrates it, which opens the folder
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dataDir, 0o700) })
	code, served, stdout, stderr := runServeWith(t, serveOpts{
		configPath: cfg, addrOverride: "127.0.0.1:0", tailscaleCLI: noTailscaleCLI(),
		playerStatePreflight: func(string, bool) error { return os.Chmod(dataDir, 0o300) },
	})
	if served || code != 1 {
		t.Fatalf("serve = %d, serving %v, want exit 1; stdout=%s\nstderr=%s", code, served, stdout, stderr)
	}
	i := strings.Index(stderr, "could not be identified")
	if i < 0 {
		t.Fatalf("serve does not say what ended its start: %s", stderr)
	}
	line := stderr[strings.LastIndexByte(stderr[:i], '\n')+1:]
	line, _, _ = strings.Cut(line, "\n")
	if !strings.Contains(line, "dataDir") || strings.ContainsRune(line, filepath.Separator) {
		t.Errorf("serve says %q, want the setting named and no path", line)
	}
}
