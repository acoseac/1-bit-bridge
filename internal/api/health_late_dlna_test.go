package api

import (
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/config"
)

// TestAHealthResponseShowsALateMediaServerWholeOrNotAtAll pins that one
// /v1/health response reads once whether the DLNA MediaServer runs (backlog
// B1981): the server can start while a response is built, and four features
// say it runs. Here it starts between dlnaServer and dsdSilence, inside the
// live predicate dsdRender asks: that response shows none of the four, and
// the next one all.
func TestAHealthResponseShowsALateMediaServerWholeOrNotAtAll(t *testing.T) {
	dir := t.TempDir()
	store, err := auth.OpenStore(filepath.Join(dir, "tokens.json"))
	if err != nil {
		t.Fatal(err)
	}
	srv := New(&config.Config{LibraryRoots: []string{dir}, ListenAddress: ":7788", LibraryName: "Late"}, store, nil, "fp").
		WithArtworkDirs(fakeArtworkDirs{dir: t.TempDir()}).
		WithRendererDiscovery(&stubRendererDiscovery{}).
		WithUpscale(func() bool { return true }, newStubVariantStore())
	srv.WithDSDRender(func() bool { srv.WithDLNA(true); return true })
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)

	whole := []string{"dlnaArtwork", "dlnaServer", "dsdSilence", "rendererDiscovery"}
	for i, want := range [][]string{nil, whole} {
		resp := authGet(t, hs, "/v1/health", "")
		body := readAllOrFail(t, resp)
		resp.Body.Close()
		var got HealthResponse
		if err := jsonUnmarshalForTest(body, &got); err != nil {
			t.Fatalf("decode: %v", err)
		}
		shown := slices.DeleteFunc(got.Features, func(f string) bool { return !slices.Contains(whole, f) })
		if !slices.Equal(shown, want) {
			t.Errorf("response %d, the server starting inside the first one, shows %q of the MediaServer, want %q", i+1, shown, want)
		}
	}
}
