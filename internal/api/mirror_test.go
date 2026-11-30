package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/directmedia"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/mirror"
	"github.com/acoseac/1-bit-bridge/internal/pairingcode"
	"golang.org/x/time/rate"
)

// The copy route (backlog B1) through the router production runs
// (Server.Handler): the scope gate, the copy's routes, the sync code and the
// error headers. The signer is a stand-in here (stubSigner); the copy's work
// against the signer's fake on the real transport is internal/mirror's.

// mirrorHold is a state reader whose library hold a test sets.
type mirrorHold struct {
	p atomic.Pointer[directmedia.Snapshot]
}

func (f *mirrorHold) Snapshot() *directmedia.Snapshot { return f.p.Load() }
func (f *mirrorHold) HoldAdmits(epoch int64) bool {
	return f.Snapshot().Hold.AdmitsAt(epoch, time.Now())
}

func (f *mirrorHold) set(state directmedia.HoldState, reasons ...string) {
	now := time.Now()
	h := directmedia.Hold{State: state, Reasons: reasons, Epoch: 1, Since: now.Add(-time.Hour).UTC(),
		CheckedAt: now, ValidUntil: now.Add(time.Hour), Version: 1}
	if state == directmedia.HoldUnknown {
		h = directmedia.Hold{State: state, Reason: directmedia.ReasonMissing}
	}
	f.p.Store(&directmedia.Snapshot{Hold: h})
}

// stubSigner answers each path from its queue, the last repeated, and
// records every request.
type stubSigner struct {
	mu      sync.Mutex
	answers map[string][]*directmedia.Answer
	reqs    []stubRequest
}

type stubRequest struct {
	method, path string
	body         map[string]any
}

func (s *stubSigner) Do(_ context.Context, method, path string, body []byte, _ http.Header) (*directmedia.Answer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var m map[string]any
	if len(body) > 0 {
		_ = json.Unmarshal(body, &m)
	}
	s.reqs = append(s.reqs, stubRequest{method, path, m})
	q := s.answers[path]
	if len(q) == 0 {
		return &directmedia.Answer{Status: http.StatusServiceUnavailable, Code: "media_unavailable"}, nil
	}
	a := q[0]
	if len(q) > 1 {
		s.answers[path] = q[1:]
	}
	return a, nil
}

func (s *stubSigner) program(path string, answers ...*directmedia.Answer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.answers == nil {
		s.answers = map[string][]*directmedia.Answer{}
	}
	s.answers[path] = answers
}

func (s *stubSigner) requests() []stubRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]stubRequest(nil), s.reqs...)
}

func signerOK(body string) *directmedia.Answer {
	return &directmedia.Answer{Status: http.StatusOK, Body: []byte(body)}
}

func signerRefusal(status int, code string) *directmedia.Answer {
	return &directmedia.Answer{Status: status, Code: code, Body: []byte(`{"error":"` + code + `"}`),
		Envelope: &directmedia.Envelope{Error: code}}
}

// countingRegistrar counts the device bindings authed makes.
type countingRegistrar struct{ n atomic.Int64 }

func (r *countingRegistrar) UpsertDeviceRegistration(context.Context, string, string, string) error {
	r.n.Add(1)
	return nil
}

type mirrorFixture struct {
	srv        *Server
	handler    http.Handler
	store      *auth.Store
	full       string
	fullID     string
	tokensPath string
	sync       *auth.SyncStore
	codes      *auth.SyncCodes
	mstore     *manifest.Store
	dbPath     string
	signer     *stubSigner
	hold       *mirrorHold
	registrar  *countingRegistrar
	pairing    *pairingcode.Store
}

// newMirrorFixture is a tenant bridge, its copy route on where on is set.
func newMirrorFixture(t *testing.T, on bool, cannotRun ...string) *mirrorFixture {
	t.Helper()
	dir := t.TempDir()
	lib := filepath.Join(dir, "Music")
	if err := os.MkdirAll(lib, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{LibraryRoots: []string{lib}, ListenAddress: ":7788", LibraryName: "Tenant"}
	f := &mirrorFixture{tokensPath: filepath.Join(dir, "tokens.json"), signer: &stubSigner{}, hold: &mirrorHold{}, registrar: &countingRegistrar{}}
	var err error
	if f.store, err = auth.OpenStore(f.tokensPath); err != nil {
		t.Fatal(err)
	}
	raw, tok, err := f.store.Mint("the app")
	if err != nil {
		t.Fatal(err)
	}
	f.full, f.fullID = raw, tok.ID
	f.dbPath = filepath.Join(dir, "bridge.db")
	if f.mstore, err = manifest.OpenStore(f.dbPath); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.mstore.Close() })
	f.sync = auth.OpenSyncStore(filepath.Join(dir, auth.SyncTokensFileName))
	f.codes = auth.NewSyncCodes(dir)
	f.hold.set(directmedia.HoldActive)
	f.pairing = pairingcode.New()
	f.srv = New(cfg, f.store, nil, "fp").WithDeviceRegistrar(f.registrar).WithPairingCodes(f.pairing)
	if on {
		f.srv.WithMirror(&mirror.Service{
			Facts: f.hold, Signer: f.signer, Store: f.mstore, Links: f.sync,
			CapabilityHost: "media.example", UploadHost: "upload.example", CannotRun: cannotRun,
		}, f.sync, f.codes)
	}
	f.handler = f.srv.Handler()
	return f
}

// syncToken redeems a sync token for bridge as a home bridge holds one.
func (f *mirrorFixture) syncToken(t *testing.T, bridge string) string {
	t.Helper()
	_, tok, err := f.sync.Mint(bridge)
	if err != nil {
		t.Fatal(err)
	}
	raw, _, err := f.sync.Redeem(tok.ID, tok.Hash)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

type mirrorAnswer struct {
	status int
	header http.Header
	body   map[string]any
	raw    string
}

func (a mirrorAnswer) code() string { s, _ := a.body["error"].(string); return s }

// do sends one request through the router and reads its answer whole.
func (f *mirrorFixture) do(t *testing.T, method, path, bearer, body string, header ...string) mirrorAnswer {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req := httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(ctx)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	// Each request from a source of its own, so the per-IP pairing limiter
	// a redemption draws from counts no test's run of them.
	req.RemoteAddr = fmt.Sprintf("192.0.2.%d:1", 1+mirrorSource.Add(1)%250)
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	a := mirrorAnswer{status: rec.Code, header: rec.Header(), raw: rec.Body.String()}
	_ = json.Unmarshal(rec.Body.Bytes(), &a.body)
	return a
}

func wantMirrorAnswer(t *testing.T, a mirrorAnswer, status int, code string) {
	t.Helper()
	if a.status != status || a.code() != code {
		t.Fatalf("answer %d %q (%s), want %d %q", a.status, a.code(), a.raw, status, code)
	}
}

var mshaA, mshaB = strings.Repeat("a", 64), strings.Repeat("b", 64)

// mirrorSource numbers the requests' sources.
var mirrorSource atomic.Int64

func uploadBody(path, version string, size int64, sha string) string {
	return fmt.Sprintf(`{"root":"Music","path":%q,"version":%q,"size":%d,"sha256":%q}`, path, version, size, sha)
}

func commitBody(id, path, version string, size int64, sha string) string {
	return fmt.Sprintf(`{"objectId":%q,"root":"Music","path":%q,"version":%q,"size":%d,"sha256":%q}`, id, path, version, size, sha)
}

func mediaBody(bridge, path, version string) string {
	return fmt.Sprintf(`{"bridgeId":%q,"root":"Music","path":%q,"version":%q}`, bridge, path, version)
}

func capabilityExpiry() string { return time.Now().Add(5 * time.Minute).UTC().Format(time.RFC3339) }

// TestASyncTokenReachesTheCopysRoutesAlone: on a full token's route a sync
// token is 403 forbidden, before authed runs, so no client version and no
// device is recorded for it, and its copy's routes carry the error code;
// /v1/health gives it the public payload.
func TestASyncTokenReachesTheCopysRoutesAlone(t *testing.T) {
	f := newMirrorFixture(t, true)
	syncRaw := f.syncToken(t, "home")
	before, _ := os.ReadFile(f.tokensPath)
	for _, c := range []struct{ method, path string }{
		{"GET", "/v1/manifest"}, {"GET", "/v1/read?path=a.flac"}, {"GET", "/v1/list?path="},
		{"GET", "/v1/events"}, {"PUT", "/v1/favorites"}, {"POST", "/v1/mirror/media-url"},
	} {
		a := f.do(t, c.method, c.path, syncRaw, "{}", "X-Client-Version", "9.9", "X-Device-Token", "deadbeef")
		wantMirrorAnswer(t, a, http.StatusForbidden, "forbidden")
		mirrorRoute := strings.HasPrefix(c.path, "/v1/mirror/")
		if got := a.header.Get(directmedia.HeaderErrorCode); (got == "forbidden") != mirrorRoute {
			t.Errorf("%s %s: X-Onebit-Error-Code %q, want it on the copy's routes alone", c.method, c.path, got)
		}
	}
	if n := f.registrar.n.Load(); n != 0 {
		t.Fatalf("%d device binding(s) for a sync token", n)
	}
	if after, _ := os.ReadFile(f.tokensPath); !bytes.Equal(before, after) {
		t.Fatal("tokens.json changed for a sync token's requests")
	}
	h := f.do(t, "GET", "/v1/health", syncRaw, "")
	if h.status != http.StatusOK {
		t.Fatalf("health: %d", h.status)
	}
	if _, ok := h.body["scanState"]; ok {
		t.Fatal("health gave a sync token the authenticated payload")
	}
	if full := f.do(t, "GET", "/v1/health", f.full, ""); full.body["scanState"] == nil {
		t.Fatal("the control: health gave a full token the public payload")
	}
	wantMirrorAnswer(t, f.do(t, "GET", "/v1/mirror/status", syncRaw, ""), http.StatusOK, "")
}

// TestAFullTokenIsRefusedOnTheSyncRoutes: 403 forbidden with its code, and
// nothing recorded for the token (its client version stays as it was).
func TestAFullTokenIsRefusedOnTheSyncRoutes(t *testing.T) {
	f := newMirrorFixture(t, true)
	for _, path := range []string{"/v1/mirror/upload", "/v1/mirror/commit", "/v1/mirror/abort"} {
		a := f.do(t, "POST", path, f.full, "{}", "X-Client-Version", "9.9")
		wantMirrorAnswer(t, a, http.StatusForbidden, "forbidden")
		if a.header.Get(directmedia.HeaderErrorCode) != "forbidden" {
			t.Errorf("%s: no X-Onebit-Error-Code", path)
		}
	}
	if tok, _ := f.store.Get(f.fullID); tok.LastClientVersion != "" {
		t.Fatalf("a refused full token's client version was recorded: %q", tok.LastClientVersion)
	}
	wantMirrorAnswer(t, f.do(t, "POST", "/v1/mirror/upload", "", "{}"), http.StatusUnauthorized, "unauthorized")
	wantMirrorAnswer(t, f.do(t, "POST", "/v1/mirror/upload", "not-a-token", "{}"), http.StatusUnauthorized, "unauthorized")
	wantMirrorAnswer(t, f.do(t, "GET", "/v1/mirror/status", "not-a-token", ""), http.StatusUnauthorized, "unauthorized")
}

// concretePath is a registry pattern's path with each wildcard filled in.
func concretePath(pattern string) (method, path string) {
	method, path, _ = strings.Cut(pattern, " ")
	for strings.Contains(path, "{") {
		i, j := strings.Index(path, "{"), strings.Index(path, "}")
		path = path[:i] + "x" + path[j+1:]
	}
	return method, path
}

// TestEveryRouteTakesItsScopes walks the registry: a sync token is 403
// forbidden exactly on a full token's routes, and a full token exactly on a
// sync token's.
func TestEveryRouteTakesItsScopes(t *testing.T) {
	f := newMirrorFixture(t, true)
	syncRaw := f.syncToken(t, "home")
	for _, rt := range f.srv.routeRegistry() {
		method, path := concretePath(rt.pattern)
		forbidden := func(a mirrorAnswer) bool { return a.status == http.StatusForbidden && a.code() == "forbidden" }
		if got, want := forbidden(f.do(t, method, path, syncRaw, "{}")), rt.scopes == scopesFull; got != want {
			t.Errorf("%s with a sync token: forbidden %v, want %v", rt.pattern, got, want)
		}
		if got, want := forbidden(f.do(t, method, path, f.full, "{}")), rt.scopes == scopesSync; got != want {
			t.Errorf("%s with a full token: forbidden %v, want %v", rt.pattern, got, want)
		}
	}
}

// TestEveryFullTokenReachesWhatItReachedBefore: today's tokens.json, its
// entries in the form every version writes, answers every route alike with
// the copy route on and off, the copy's own routes aside.
func TestEveryFullTokenReachesWhatItReachedBefore(t *testing.T) {
	off, on := newMirrorFixture(t, false), newMirrorFixture(t, true)
	golden := `[
  {
    "id": "0123456789ab",
    "name": "iPhone",
    "hash": "%s",
    "createdAt": "2026-11-01T10:00:00Z",
    "lastClientVersion": "2.3.0",
    "lastClientVersionAt": "2026-11-20T10:00:00Z"
  }
]
`
	raw := "golden-full-token-of-todays-tokens-json-000"
	for _, f := range []*mirrorFixture{off, on} {
		if err := os.WriteFile(f.tokensPath, []byte(fmt.Sprintf(golden, hashRawForTest(raw))), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, rt := range on.srv.routeRegistry() {
		if strings.Contains(rt.pattern, "/v1/mirror/") || strings.Contains(rt.pattern, "/events") {
			continue
		}
		method, path := concretePath(rt.pattern)
		a, b := off.do(t, method, path, raw, ""), on.do(t, method, path, raw, "")
		if a.status != b.status || a.code() != b.code() {
			t.Errorf("%s: %d %q with the copy off, %d %q with it on", rt.pattern, a.status, a.code(), b.status, b.code())
		}
		if b.status == http.StatusUnauthorized || b.code() == "forbidden" {
			t.Errorf("%s refused the golden full token: %d %q", rt.pattern, b.status, b.code())
		}
	}
}

func hashRawForTest(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// TestEveryCopyRouteIs404WhileTheCopyIsOff, before any token is asked for,
// and with its code.
func TestEveryCopyRouteIs404WhileTheCopyIsOff(t *testing.T) {
	f := newMirrorFixture(t, false)
	for _, rt := range f.srv.routeRegistry() {
		if !strings.Contains(rt.pattern, "/v1/mirror/") {
			continue
		}
		method, path := concretePath(rt.pattern)
		for _, bearer := range []string{"", f.full, "a-home-bridges-sync-token"} {
			a := f.do(t, method, path, bearer, "{}")
			wantMirrorAnswer(t, a, http.StatusNotFound, "mirror_not_supported")
			if a.header.Get(directmedia.HeaderErrorCode) != "mirror_not_supported" {
				t.Errorf("%s: no X-Onebit-Error-Code", rt.pattern)
			}
		}
	}
}

// TestEveryCopyRouteIs503WhileItsSettingsCannotRun, once the token is the
// route's.
func TestEveryCopyRouteIs503WhileItsSettingsCannotRun(t *testing.T) {
	f := newMirrorFixture(t, true, "mirror.uploadHost")
	syncRaw := f.syncToken(t, "home")
	for _, c := range []struct{ method, path, bearer string }{
		{"POST", "/v1/mirror/upload", syncRaw}, {"POST", "/v1/mirror/commit", syncRaw},
		{"POST", "/v1/mirror/abort", syncRaw}, {"GET", "/v1/mirror/status", syncRaw},
		{"POST", "/v1/mirror/media-url", f.full}, {"POST", "/v1/mirror/redeem", ""},
	} {
		wantMirrorAnswer(t, f.do(t, c.method, c.path, c.bearer, "{}"), http.StatusServiceUnavailable, "media_unavailable")
	}
	wantMirrorAnswer(t, f.do(t, "POST", "/v1/mirror/upload", f.full, "{}"), http.StatusForbidden, "forbidden")
}

// TestACopyRouteTakesABodyUpToItsBound: an upload of exactly
// mirror.MaxBodyBytes reaches the signer, and one a byte longer is 400
// bad_request with its code.
func TestACopyRouteTakesABodyUpToItsBound(t *testing.T) {
	f := newMirrorFixture(t, true)
	home := f.syncToken(t, "home")
	body := uploadBody("A/1.flac", "v1", 100, mshaA)
	padded := func(n int) string { return "{" + strings.Repeat(" ", n-len(body)) + body[1:] }
	f.signer.program("/v1/mirror/admit", signerOK(`{"objectId":"o1","url":"https://upload.example/u","expiresAt":"`+capabilityExpiry()+`","partSize":33554432}`))
	if a := f.do(t, "POST", "/v1/mirror/upload", home, padded(mirror.MaxBodyBytes)); a.status != http.StatusOK {
		t.Fatalf("a body of exactly the bound: %d %s", a.status, a.raw)
	}
	a := f.do(t, "POST", "/v1/mirror/upload", home, padded(mirror.MaxBodyBytes+1))
	wantMirrorAnswer(t, a, http.StatusBadRequest, "bad_request")
	if a.header.Get(directmedia.HeaderErrorCode) != "bad_request" {
		t.Fatalf("a body past the bound carries no error code: %v", a.header)
	}
}

// TestACopyThroughTheRouter: an upload's capability, its commit, the
// file's read capability and the status, each with its answer's shape; and
// every error with its code.
func TestACopyThroughTheRouter(t *testing.T) {
	f := newMirrorFixture(t, true)
	home := f.syncToken(t, "home")
	f.signer.program("/v1/mirror/admit", signerOK(`{"objectId":"o1","url":"https://upload.example/u","expiresAt":"`+capabilityExpiry()+`","partSize":33554432}`))
	a := f.do(t, "POST", "/v1/mirror/upload", home, uploadBody("A/1.flac", "v1", 100, mshaA))
	if a.status != 200 || a.body["state"] != "upload" || a.body["objectId"] != "o1" || a.body["partSize"] != float64(33554432) {
		t.Fatalf("upload: %d %s", a.status, a.raw)
	}
	if a.header.Get("Cache-Control") != "no-store" {
		t.Error("an upload capability is cacheable")
	}
	f.signer.program("/v1/mirror/commit", signerOK(`{"state":"verified","size":100,"sha256":"`+mshaA+`"}`))
	c := f.do(t, "POST", "/v1/mirror/commit", home, commitBody("o1", "A/1.flac", "v1", 100, mshaA))
	if c.status != 200 || c.body["state"] != "committed" {
		t.Fatalf("commit: %d %s", c.status, c.raw)
	}
	d := f.do(t, "POST", "/v1/mirror/upload", home, uploadBody("B/1.flac", "v1", 100, mshaA))
	if d.status != 200 || d.raw != `{"state":"deduped"}`+"\n" {
		t.Fatalf("dedupe: %d %s", d.status, d.raw)
	}
	f.signer.program("/v1/mirror/read", signerOK(`{"url":"https://media.example/m?t=1","expiresAt":"`+capabilityExpiry()+`","size":100}`))
	m := f.do(t, "POST", "/v1/mirror/media-url", f.full, mediaBody("home", "A/1.flac", "v1"))
	if m.status != 200 || m.body["url"] != "https://media.example/m?t=1" || m.body["sha256"] != mshaA || m.body["size"] != float64(100) {
		t.Fatalf("media-url: %d %s", m.status, m.raw)
	}
	if m.header.Get("Cache-Control") != "no-store" {
		t.Error("a read capability is cacheable")
	}
	reqs := f.signer.requests()
	if last := reqs[len(reqs)-1]; last.body["objectId"] != "o1" || last.body["bridgeId"] != "home" {
		t.Fatalf("the read asked for %v", last.body)
	}
	for _, c := range []struct {
		name, path, body string
		status           int
		code             string
	}{
		{"another version", "/v1/mirror/media-url", mediaBody("home", "A/1.flac", "v2"), 412, "object_changed"},
		{"no copy", "/v1/mirror/media-url", mediaBody("home", "Z.flac", "v1"), 404, "not_found"},
		{"a bad body", "/v1/mirror/media-url", `{"bridgeId":"home"}`, 400, "bad_request"},
	} {
		a := f.do(t, "POST", c.path, f.full, c.body)
		wantMirrorAnswer(t, a, c.status, c.code)
		if a.header.Get(directmedia.HeaderErrorCode) != c.code {
			t.Errorf("%s: X-Onebit-Error-Code %q", c.name, a.header.Get(directmedia.HeaderErrorCode))
		}
	}
	f.hold.set(directmedia.HoldHeld, "lapsed")
	held := f.do(t, "POST", "/v1/mirror/media-url", f.full, mediaBody("home", "Z.flac", "v1"))
	wantMirrorAnswer(t, held, 403, "library_held")
	if held.header.Get(directmedia.HeaderErrorScope) != "library" || held.header.Get(directmedia.HeaderErrorCode) != "library_held" {
		t.Fatalf("library_held's headers: %v", held.header)
	}
	st := f.do(t, "GET", "/v1/mirror/status", home, "")
	hold, _ := st.body["libraryHold"].(map[string]any)
	if st.status != 200 || hold["state"] != "held" || fmt.Sprint(hold["reasons"]) != "[lapsed]" || hold["since"] == nil {
		t.Fatalf("status while held: %d %s", st.status, st.raw)
	}
	f.hold.set(directmedia.HoldUnknown)
	wantMirrorAnswer(t, f.do(t, "POST", "/v1/mirror/upload", home, uploadBody("C/1.flac", "v1", 1, mshaB)), 503, "policy_unavailable")
}

// TestTheStatusShowsASyncTokenItsOwnBridge, and a full token every bridge,
// each by its id, the copy's verified bytes each object once.
func TestTheStatusShowsASyncTokenItsOwnBridge(t *testing.T) {
	f := newMirrorFixture(t, true)
	ctx := context.Background()
	for _, b := range []string{"abc", "abcd"} {
		p := manifest.MirrorPlacement{Root: "Music", Path: "A/1.flac", Version: "v1"}
		if err := f.mstore.MirrorRecord(ctx, manifest.MirrorPublication{BridgeID: b, ObjectID: "o1", Generation: 1, Placement: p, Size: 100, SHA256: mshaA}); err != nil {
			t.Fatal(err)
		}
		if _, err := f.mstore.MirrorPublish(ctx, nil, b, "o1", p, 100, mshaA); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := f.mstore.MirrorDedupe(ctx, nil, "abc", manifest.MirrorPlacement{Root: "Music", Path: "B/1.flac", Version: "v1"}, 100, mshaA); err != nil {
		t.Fatal(err)
	}
	f.signer.program("/v1/mirror/usage", signerOK(`{"quotaBytes":1000,"reservedBytes":5}`))
	bridges := func(a mirrorAnswer) []string {
		var out []string
		list, _ := a.body["bridges"].([]any)
		for _, b := range list {
			m := b.(map[string]any)
			out = append(out, fmt.Sprintf("%v:%v:%v", m["bridgeId"], m["verifiedBytes"], m["files"]))
		}
		return out
	}
	mine := f.do(t, "GET", "/v1/mirror/status", f.syncToken(t, "abc"), "")
	if got := bridges(mine); fmt.Sprint(got) != "[abc:100:2]" {
		t.Fatalf("abc's sync token sees %v", got)
	}
	usage, _ := mine.body["usage"].(map[string]any)
	if usage["verifiedBytes"] != float64(100) || usage["quotaBytes"] != float64(1000) || usage["reservedBytes"] != float64(5) {
		t.Fatalf("usage = %v", usage)
	}
	if got := bridges(f.do(t, "GET", "/v1/mirror/status", f.full, "")); fmt.Sprint(got) != "[abc:100:2 abcd:100:1]" {
		t.Fatalf("a full token sees %v", got)
	}
}

// TestASyncCodeRedeemsOnceOnItsOwnRoute: once, then the same 410 for a
// second redemption, an expired code, a pairing link's code and a token
// revoked between issue and redemption; a sync code at /v1/pairing/redeem
// is that route's own 410; of concurrent redemptions one wins; the secret
// differs from the one minted.
func TestASyncCodeRedeemsOnceOnItsOwnRoute(t *testing.T) {
	f := newMirrorFixture(t, true)
	minted, tok, err := f.sync.Mint("home")
	if err != nil {
		t.Fatal(err)
	}
	code, _, err := f.codes.Issue(tok)
	if err != nil {
		t.Fatal(err)
	}
	a := f.do(t, "POST", "/v1/mirror/redeem", "", `{"code":"`+code+`"}`)
	if a.status != 200 || a.body["tokenId"] != tok.ID || a.body["bridgeId"] != "home" || a.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("redeem: %d %s", a.status, a.raw)
	}
	fresh, _ := a.body["token"].(string)
	if fresh == "" || fresh == minted {
		t.Fatal("the redeemed secret is the minted one")
	}
	wantMirrorAnswer(t, f.do(t, "GET", "/v1/mirror/status", fresh, ""), 200, "")
	wantMirrorAnswer(t, f.do(t, "GET", "/v1/mirror/status", minted, ""), 401, "unauthorized")
	gone := func(a mirrorAnswer) {
		t.Helper()
		wantMirrorAnswer(t, a, 410, "sync_code_invalid")
		if a.header.Get(directmedia.HeaderErrorCode) != "sync_code_invalid" {
			t.Error("no X-Onebit-Error-Code")
		}
	}
	gone(f.do(t, "POST", "/v1/mirror/redeem", "", `{"code":"`+code+`"}`))
	gone(f.do(t, "POST", "/v1/mirror/redeem", "", `{"code":"short"}`))
	_, full, _ := f.store.Mint("a device")
	pairing, err := f.pairing.Issue(full.ID, full.Hash)
	if err != nil {
		t.Fatal(err)
	}
	gone(f.do(t, "POST", "/v1/mirror/redeem", "", `{"code":"`+pairing+`"}`))
	_, tok2, _ := f.sync.Mint("home-2")
	code2, _, _ := f.codes.Issue(tok2)
	wantMirrorAnswer(t, f.do(t, "POST", "/v1/pairing/redeem", "", `{"code":"`+code2+`"}`), 410, "pairing_code_invalid")
	_, tok3, _ := f.sync.Mint("home-3")
	code3, _, _ := f.codes.Issue(tok3)
	if _, err := f.sync.RevokeBridge("home-3"); err != nil {
		t.Fatal(err)
	}
	gone(f.do(t, "POST", "/v1/mirror/redeem", "", `{"code":"`+code3+`"}`))
	_, tok4, _ := f.sync.Mint("home-4")
	code4, _, _ := f.codes.Issue(tok4)
	var wins atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			req := httptest.NewRequest("POST", "/v1/mirror/redeem", strings.NewReader(`{"code":"`+code4+`"}`)).WithContext(ctx)
			req.RemoteAddr = fmt.Sprintf("192.0.2.%d:1", 10+i)
			rec := httptest.NewRecorder()
			f.handler.ServeHTTP(rec, req)
			if rec.Code == 200 {
				wins.Add(1)
			} else if rec.Code != 410 {
				t.Errorf("a concurrent redemption answered %d", rec.Code)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("%d concurrent redemptions won, want 1", wins.Load())
	}
	wantMirrorAnswer(t, f.do(t, "POST", "/v1/mirror/redeem", "", `{"cod":"x"}`), 400, "bad_request")
}

// TestAFullCopyFitsTheWriteBucket sizes the write bucket for a home
// bridge's full sync: 23,600 files, 1.44 TB, an upload and a commit each,
// arriving at the pace the transfer of each file sets over the fastest link
// the plan names (185 Mbit/s): never refused. A copy whose every file
// deduplicates (a re-link of a copy still held), its uploads back to back,
// is bounded by the bucket's rate and finishes, a home bridge waiting out
// each Retry-After, within twice its count at that rate.
func TestAFullCopyFitsTheWriteBucket(t *testing.T) {
	const (
		files = 23_600
		bytes = 1_440_000_000_000
		link  = 185_000_000 / 8 // bytes a second
	)
	l := newTokenRateLimiter(config.DefaultWriteRequestsPerMinute, config.DefaultWriteBurst)
	lim := l.limiterFor("sync:home")
	linkRate := float64(link) // not a constant: the seconds a file takes are not whole
	per := time.Duration(float64(bytes) / files / linkRate * float64(time.Second))
	at := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	for i := 0; i < files; i++ {
		for _, step := range []string{"upload", "commit"} {
			if r := lim.ReserveN(at, 1); r.DelayFrom(at) > 0 {
				t.Fatalf("file %d's %s was refused at the transfer's pace (%v a file)", i, step, per)
			}
		}
		at = at.Add(per)
	}
	relink := rate.NewLimiter(l.rate, l.burst)
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	at = start
	for i := 0; i < files; i++ {
		r := relink.ReserveN(at, 1)
		at = at.Add(r.DelayFrom(at))
	}
	if took, bound := at.Sub(start), 2*time.Duration(files)*time.Minute/time.Duration(config.DefaultWriteRequestsPerMinute); took > bound {
		t.Fatalf("a re-link of %d deduplicated files took %v at the bucket's rate, past %v", files, took, bound)
	}
}
