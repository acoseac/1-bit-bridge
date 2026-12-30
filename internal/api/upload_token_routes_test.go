package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/config"
)

// uploadTokenServer is an API over a data directory that holds a paired
// device's token and one that can only add music, each in its own file, and
// answers with both.
func uploadTokenServer(t *testing.T) (srv *Server, device, upload string) {
	t.Helper()
	dir := t.TempDir()
	lib := filepath.Join(dir, "Music")
	if err := os.MkdirAll(lib, 0o755); err != nil {
		t.Fatal(err)
	}
	store, err := auth.OpenStore(filepath.Join(dir, "tokens.json"))
	if err != nil {
		t.Fatal(err)
	}
	if device, _, err = store.Mint("Kitchen iPhone"); err != nil {
		t.Fatal(err)
	}
	if upload, _, err = auth.NewUploadStore(filepath.Join(dir, "upload-tokens.json")).Make("library-a", "Attic server"); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{LibraryRoots: []string{lib}, ListenAddress: ":7788", LibraryName: "Test"}
	return New(cfg, store, &fakeManifestProvider{tracksIndexed: 1}, "fp").
		WithPairing(newPairingStoreForFeaturesTest(t, store)).
		WithUpdater(fakeUpdater{info: UpdateInfo{LatestVersion: "9.9.9", UpdateAvailable: true,
			ReleaseNotesURL: "https://example.test/r"}}), device, upload
}

// askRoute asks h for a route of the table with token, each part of its path
// that names something naming nothing there is.
func askRoute(h http.Handler, pattern, token string) *httptest.ResponseRecorder {
	method, path, ok := strings.Cut(pattern, " ")
	if !ok {
		method, path = http.MethodGet, pattern
	}
	req := httptest.NewRequest(method, routeWildcard.ReplaceAllString(path, "none-such"), nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

var routeWildcard = regexp.MustCompile(`\{[^}]+\}`)

// TestNoRouteTakesATokenThatCanOnlyAddMusic walks the server's own table: to
// every route such a token is an unknown one, so where a paired device's token
// is asked for the answer is 401.
func TestNoRouteTakesATokenThatCanOnlyAddMusic(t *testing.T) {
	// The routes that ask for no device's token, each with why.
	asksForNone := map[string]string{
		"GET /v1/health":                     "it answers everybody, and what it keeps for a paired device is asked in the next test",
		"/v1/media-url":                      "it is the twin of the POST, 405 for every other method before a token is asked for",
		"POST /v1/pairing/requests":          "a device that has no token yet asks to be paired",
		"POST /v1/pairing/redeem":            "the one-time code of a pairing link, in the body, is what it takes",
		"GET /v1/pairing/{requestID}":        "it takes the secret of the request it names, and here there is none by that name",
		"GET /v1/pairing/{requestID}/events": "it takes the secret of the request it names, and here there is none by that name",
		"DELETE /v1/pairing/{requestID}":     "it takes the secret of the request it names, and here there is none by that name",
	}
	srv, device, upload := uploadTokenServer(t)
	h := srv.Handler()
	unknown := strings.Repeat("0", len(upload))

	guarded := 0
	for _, rt := range srv.routeRegistry() {
		got, want := askRoute(h, rt.pattern, upload), askRoute(h, rt.pattern, unknown)
		if got.Code != want.Code || rt.pattern != "GET /v1/health" && got.Body.String() != want.Body.String() {
			t.Errorf("%s answers such a token %d %s and an unknown one %d %s", rt.pattern, got.Code, got.Body, want.Code, want.Body)
		}
		if why, open := asksForNone[rt.pattern]; open {
			delete(asksForNone, rt.pattern)
			if got.Code == http.StatusUnauthorized {
				t.Errorf("%s answers 401, so it is no exception (%s)", rt.pattern, why)
			}
			continue
		}
		guarded++
		if got.Code != http.StatusUnauthorized {
			t.Errorf("%s answers a token that can only add music %d, want 401", rt.pattern, got.Code)
		}
	}
	for pattern := range asksForNone {
		t.Errorf("the table has no route %s any more", pattern)
	}
	if guarded == 0 {
		t.Fatal("the table has no route that asks for a token")
	}
	if got := askRoute(h, "GET /v1/list", device); got.Code != http.StatusOK {
		t.Fatalf("the device beside it is answered %d %s, want 200: a premise of this test", got.Code, got.Body)
	}
}

// TestHealthTakesATokenThatCanOnlyAddMusicForNobodys: it answers one with the
// fields it gives everybody, and the device beside it with those it keeps for a
// paired device.
func TestHealthTakesATokenThatCanOnlyAddMusicForNobodys(t *testing.T) {
	srv, device, upload := uploadTokenServer(t)
	h := srv.Handler()
	fields := func(token string) []string {
		rec := askRoute(h, "GET /v1/health", token)
		var answer map[string]json.RawMessage
		if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("health answered %d %s (%v)", rec.Code, rec.Body, err)
		}
		return slices.Sorted(maps.Keys(answer))
	}
	everybodys, theirs, paired := fields("no-such-token"), fields(upload), fields(device)
	if !slices.Equal(theirs, everybodys) {
		t.Errorf("health answers such a token with %v, want what everybody gets: %v", theirs, everybodys)
	}
	for _, kept := range []string{"scanState", "latestServerVersion", "updateAvailable", "updateReleaseNotesURL"} {
		if !slices.Contains(paired, kept) {
			t.Errorf("health gives the paired device no %s, so this test asks nothing of it", kept)
		}
		if slices.Contains(theirs, kept) {
			t.Errorf("health gives such a token %s, which it keeps for a paired device", kept)
		}
	}
}
