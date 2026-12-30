package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/admin"
	"github.com/acoseac/1-bit-bridge/internal/api"
	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/config"
	bridgefs "github.com/acoseac/1-bit-bridge/internal/fs"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// blankTwinTracks are tracks whose folders' names differ in blanks alone, each
// with one rendition. The renditions' own files have plain names, so the test
// runs on Windows too.
var blankTwinTracks = []string{"Live/01.flac", "Live /01.flac", " Live/01.flac", " /01.flac"}

// blankTwinLibrary is a library of blankTwinTracks behind the two routes that
// delete renditions, each over the store and the files a bridge runs them on.
type blankTwinLibrary struct {
	store    *manifest.Store
	sidecars map[string]string
	routes   map[string]http.Handler
	token    string
}

func newBlankTwinLibrary(t *testing.T) blankTwinLibrary {
	t.Helper()
	dir := t.TempDir()
	lib, variants := filepath.Join(dir, "lib"), filepath.Join(dir, "variants")
	for _, d := range []string{lib, variants} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	store, err := manifest.OpenStore(filepath.Join(dir, "bridge.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	l := blankTwinLibrary{store: store, sidecars: map[string]string{}}
	for i, source := range blankTwinTracks {
		sidecar := filepath.Join(variants, strconv.Itoa(i)+".flac.optimized-v1-44100-16.flac")
		if err := os.WriteFile(sidecar, []byte("rendition"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := store.UpsertTrack(t.Context(), &manifest.Track{Path: source, Size: 1, ModTime: time.Unix(0, 1)}); err != nil {
			t.Fatal(err)
		}
		if err := store.UpsertVariant(t.Context(), manifest.VariantRow{
			SourcePath: source, VariantID: "optimized-v1-44100-16", SidecarPath: sidecar,
			Format: "flac", SizeBytes: 9, SourceMTimeNS: 1, SourceSize: 1, CreatedAt: 1,
		}); err != nil {
			t.Fatal(err)
		}
		l.sidecars[source] = sidecar
	}

	tokens, err := auth.OpenStore(filepath.Join(dir, "tokens.json"))
	if err != nil {
		t.Fatal(err)
	}
	if l.token, _, err = tokens.Mint("blanks"); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{LibraryRoots: []string{lib}, AdminAddress: "127.0.0.1:7789", DataDir: dir}
	provider := manifest.NewProvider(store, nil)
	variantsDir := func() string { return variants }
	public := api.New(cfg, tokens, provider, "blanks-fingerprint").
		WithUpscale(func() bool { return true }, &variantStoreAdapter{provider: provider, store: store, variantsDir: variantsDir}).
		WithVariantDeleter(&variantDeleterAdapter{store: store, variantsDir: variantsDir})
	console, err := admin.New(admin.Deps{
		CfgHolder: config.NewRuntimeConfig(cfg), CfgPath: filepath.Join(dir, "bridge.yaml"), Auth: tokens,
		Manifest: store, Scanner: manifest.NewScanner(cfg.LibraryRoots, store, ""), Resolver: bridgefs.New(cfg.LibraryRoots),
		StartedAt: time.Now(), Restart: func() {}, VariantDeleter: &adminVariantDeleterAdapter{apiSrv: public},
		UploadTokens: uploadTokensIn(dir),
	})
	if err != nil {
		t.Fatal(err)
	}
	l.routes = map[string]http.Handler{"/v1/upscale/variants": public.Handler(), "/api/upscale/variants": console.Handler()}
	return l
}

// TestADeleteOfRenditionsTakesTheFolderItNamesAlone: a blank is part of the
// name it stands in (B1841), so a delete takes the renditions of the folder or
// the track it names, never a neighbour's, and one of blanks alone never those
// of the whole library.
func TestADeleteOfRenditionsTakesTheFolderItNamesAlone(t *testing.T) {
	for _, tc := range []struct {
		query  string
		status int
		gone   []string
	}{
		{"prefix=Live%20", http.StatusOK, []string{"Live /01.flac"}},
		{"prefix=Live", http.StatusOK, []string{"Live/01.flac"}},
		{"path=%20Live/01.flac", http.StatusOK, []string{" Live/01.flac"}},
		{"prefix=%20", http.StatusOK, []string{" /01.flac"}},
		{"prefix=%20%20", http.StatusOK, []string{}},
		{"path=%20", http.StatusOK, []string{}},
		{"prefix=", http.StatusBadRequest, nil},
		{"prefix=%20/..", http.StatusBadRequest, nil},
	} {
		for _, route := range []string{"/v1/upscale/variants", "/api/upscale/variants"} {
			t.Run(route+"?"+tc.query, func(t *testing.T) {
				l := newBlankTwinLibrary(t)
				hs := httptest.NewServer(l.routes[route])
				defer hs.Close()
				req, err := http.NewRequestWithContext(t.Context(), http.MethodDelete, hs.URL+route+"?"+tc.query, nil)
				if err != nil {
					t.Fatal(err)
				}
				req.Host = "127.0.0.1:7789" // the console's own, which its guard asks for
				req.Header.Set("Authorization", "Bearer "+l.token)
				resp, err := hs.Client().Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				var got api.VariantDeleteResponse
				if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
					t.Fatal(err)
				}
				if resp.StatusCode != tc.status || got.DeletedCount != len(tc.gone) || !slices.Equal(got.DeletedPaths, tc.gone) {
					t.Errorf("answered %d with %d renditions of %q gone, want %d with those of %q",
						resp.StatusCode, got.DeletedCount, got.DeletedPaths, tc.status, tc.gone)
				}
				for source, sidecar := range l.sidecars {
					rows, err := l.store.ListVariantsForPath(t.Context(), source)
					if err != nil {
						t.Fatal(err)
					}
					_, statErr := os.Stat(sidecar)
					if statErr != nil && !errors.Is(statErr, fs.ErrNotExist) {
						t.Fatal(statErr)
					}
					if want := !slices.Contains(tc.gone, source); (len(rows) == 1) != want || (statErr == nil) != want {
						t.Errorf("%q has %d rows and its file there is %v, want both %v", source, len(rows), statErr == nil, want)
					}
				}
			})
		}
	}
}
