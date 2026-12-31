package api

import (
	"context"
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
	"time"

	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/pairing"
	"github.com/acoseac/1-bit-bridge/internal/pairingcode"
	"github.com/acoseac/1-bit-bridge/internal/upload"
)

// uploadTokenServer is an API over a data directory that holds a paired
// device's token and one that can only add music, each in its own file, and
// answers with both. The pairing links' codes and the event broker are there as
// in serve: without them redeem and the event streams answer 404 before they
// look at what they are sent.
func uploadTokenServer(t *testing.T) (srv *Server, device, sender string) {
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
	senders := auth.NewUploadStore(filepath.Join(dir, "upload-tokens.json"))
	if sender, _, err = senders.Make("library-a", "Attic server"); err != nil {
		t.Fatal(err)
	}
	requests := pairing.NewStore(pairing.Options{TTL: pairingTestTTL, Grace: pairingTestTTL, RevokeToken: store.Revoke})
	t.Cleanup(requests.Close)
	cfg := &config.Config{LibraryRoots: []string{lib}, ListenAddress: ":7788", LibraryName: "Test"}
	srv = New(cfg, store, &fakeManifestProvider{tracksIndexed: 1}, "fp").
		WithPairing(requests).
		WithPairingCodes(pairingcode.New()).
		WithUpdater(fakeUpdater{info: UpdateInfo{LatestVersion: "9.9.9", UpdateAvailable: true,
			ReleaseNotesURL: "https://example.test/r"}}).
		WithUploadTokens(senders)
	srv.ReceiveUploads(UploadReceiving{Stopping: t.Context(), Scan: func(string, []string) {},
		Manager: upload.NewManager(upload.Config{}, func() []string { return cfg.LibraryRoots })})
	t.Cleanup(srv.StartEventBroker())
	return srv, device, sender
}

// askRoute asks h for a route of the table with token and an empty body, each
// part of its path that names something naming nothing there is.
func askRoute(h http.Handler, pattern, token string) *httptest.ResponseRecorder {
	method, path, ok := strings.Cut(pattern, " ")
	if !ok {
		method, path = http.MethodGet, pattern
	}
	return askPath(h, method, routeWildcard.ReplaceAllString(path, "none-such"), token, "")
}

// askPath asks h for path with bearer and body. The request's context ends by
// itself: a stream that takes the bearer returns no earlier.
func askPath(h http.Handler, method, path, bearer, body string) *httptest.ResponseRecorder {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+bearer)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

var routeWildcard = regexp.MustCompile(`\{[^}]+\}`)

// TestNoRouteTakesATokenThatCanOnlyAddMusic walks the server's own table: to
// every route but those it is for, which take no other, such a token is an
// unknown one, so where a paired device's token is asked for the answer is 401.
func TestNoRouteTakesATokenThatCanOnlyAddMusic(t *testing.T) {
	itsOwn := maps.Clone(uploadRoutes)
	// The routes that ask for no device's token: what each answers here, and
	// why. The pairing routes answer before they look at a secret or a code;
	// the next test asks them where they do.
	asksForNone := map[string]struct {
		status    int
		says, why string
	}{
		"GET /v1/health":                     {200, "", "it answers everybody; what it keeps for a paired device has a test of its own"},
		"/v1/media-url":                      {405, "method_not_allowed", "the twin of the POST refuses every other method before a token is asked for"},
		"POST /v1/pairing/requests":          {400, "bad_request", "a device that has no token yet asks to be paired, and this body is empty"},
		"POST /v1/pairing/redeem":            {400, "bad_request", "it takes the code of a pairing link in the body, and this body is empty"},
		"GET /v1/pairing/{requestID}":        {404, "unknown_request", "it takes the secret of a request, and says first that there is no such request"},
		"GET /v1/pairing/{requestID}/events": {404, "unknown_request", "it takes the secret of a request, and says first that there is no such request"},
		"DELETE /v1/pairing/{requestID}":     {204, "", "it takes the secret of a request, and one that is not there needs no deleting"},
	}
	srv, device, upload := uploadTokenServer(t)
	h := srv.Handler()
	unknown := strings.Repeat("0", len(upload))

	guarded := 0
	for _, rt := range srv.routeRegistry() {
		got, want := askRoute(h, rt.pattern, upload), askRoute(h, rt.pattern, unknown)
		if _, own := itsOwn[rt.pattern]; own {
			delete(itsOwn, rt.pattern)
			devices := askRoute(h, rt.pattern, device)
			if got.Code == http.StatusUnauthorized || want.Code != http.StatusUnauthorized || devices.Code != http.StatusUnauthorized {
				t.Errorf("%s answers such a token %d, want anything but 401; an unknown one %d and a paired device's %d, want 401",
					rt.pattern, got.Code, want.Code, devices.Code)
			}
			continue
		}
		if got.Code != want.Code || rt.pattern != "GET /v1/health" && got.Body.String() != want.Body.String() {
			t.Errorf("%s answers such a token %d %s and an unknown one %d %s", rt.pattern, got.Code, got.Body, want.Code, want.Body)
		}
		if open, ok := asksForNone[rt.pattern]; ok {
			delete(asksForNone, rt.pattern)
			if got.Code != open.status || !strings.Contains(got.Body.String(), open.says) {
				t.Errorf("%s answers %d %s, want %d %s: %s", rt.pattern, got.Code, got.Body, open.status, open.says, open.why)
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
	for pattern := range itsOwn {
		t.Errorf("the table has no route %s any more", pattern)
	}
	if guarded == 0 {
		t.Fatal("the table has no route that asks for a token")
	}
	if got := askRoute(h, "GET /v1/list", device); got.Code != http.StatusOK {
		t.Fatalf("the device beside it is answered %d %s, want 200: a premise of this test", got.Code, got.Body)
	}
}

// TestNoPairingTakesATokenThatCanOnlyAddMusic asks the pairing routes where they
// look at what they are sent. As the code of a pairing link such a token has the
// right shape and is one nobody issued. As the secret of a request that waits for
// its answer it is a wrong one, so it reads, follows and deletes nothing, and the
// request's own secret finds it there before and after.
func TestNoPairingTakesATokenThatCanOnlyAddMusic(t *testing.T) {
	srv, _, upload := uploadTokenServer(t)
	h := srv.Handler()
	if got := askPath(h, http.MethodPost, "/v1/pairing/redeem", "", codeBody(upload)); got.Code != http.StatusGone || !strings.Contains(got.Body.String(), "pairing_code_invalid") {
		t.Errorf("redeem answers such a token as the code %d %s, want 410 pairing_code_invalid", got.Code, got.Body)
	}

	secret, hash := makePollSecret(t, "waiting")
	made := askPath(h, http.MethodPost, "/v1/pairing/requests", "", `{"deviceName":"Hall iPhone","pollSecretHash":"`+hash+`"}`)
	var request pairingCreateResponse
	if err := json.Unmarshal(made.Body.Bytes(), &request); err != nil || made.Code != http.StatusCreated || request.RequestID == "" {
		t.Fatalf("a device's request to be paired is answered %d %s (%v), want 201: a premise of this test", made.Code, made.Body, err)
	}
	path := "/v1/pairing/" + request.RequestID
	requireWaiting := func(when string) {
		t.Helper()
		if got := askPath(h, http.MethodGet, path, secret, ""); got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"status":"pending"`) {
			t.Fatalf("%s the request's own secret is answered %d %s, want 200 and pending", when, got.Code, got.Body)
		}
	}
	requireWaiting("before such a token is sent")
	for _, ask := range [][2]string{{http.MethodGet, path}, {http.MethodGet, path + "/events"}, {http.MethodDelete, path}} {
		if got := askPath(h, ask[0], ask[1], upload, ""); got.Code != http.StatusUnauthorized {
			t.Errorf("%s %s answers such a token as the secret %d %s, want 401", ask[0], ask[1], got.Code, got.Body)
		}
	}
	requireWaiting("after it was sent")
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
