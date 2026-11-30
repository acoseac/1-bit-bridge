//go:build linux

package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/directmedia"
	"github.com/acoseac/1-bit-bridge/internal/directmedia/directmediatest"
	"github.com/acoseac/1-bit-bridge/internal/flactest"
)

// The copy route (backlog B1) in a real serve: the code the CLI issues,
// redeemed by the serve beside it, and a tenant that is both a hosted
// library and a home bridge's copy.

// mirrorClient is a client of a served bridge's API.
func mirrorClient() *http.Client {
	return &http.Client{Timeout: 30 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, DisableKeepAlives: true}}
}

type servedAnswer struct {
	status int
	header http.Header
	body   []byte
}

func (a servedAnswer) field(t *testing.T, name string) any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(a.body, &m); err != nil {
		t.Fatalf("the answer %d %q is no JSON object", a.status, a.body)
	}
	return m[name]
}

func callServed(t *testing.T, s servedBridge, method, path, bearer, body string) servedAnswer {
	t.Helper()
	req, err := http.NewRequest(method, "https://"+s.addr+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := mirrorClient().Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return servedAnswer{status: resp.StatusCode, header: resp.Header, body: raw}
}

// pairSync runs `bridge pair --scope sync` on cfgPath and returns its code
// and token id.
func pairSync(t *testing.T, cfgPath, bridge string) (code, tokenID string) {
	t.Helper()
	stdout, stderr, exit := runCapture(t, "pair", "--scope", "sync", "--bridge-id", bridge, "--code-only", "--json", "--config", cfgPath)
	if exit != 0 {
		t.Fatalf("bridge pair --scope sync: %d %s", exit, stderr)
	}
	var out struct{ Code, TokenID string }
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("bridge pair --scope sync printed %q: %v", stdout, err)
	}
	return out.Code, out.TokenID
}

// pairFull runs `bridge pair --name` on cfgPath and returns the token.
func pairFull(t *testing.T, cfgPath string) string {
	t.Helper()
	stdout, stderr, exit := runCapture(t, "pair", "--name", "the app", "--config", cfgPath)
	if exit != 0 {
		t.Fatalf("bridge pair: %d %s", exit, stderr)
	}
	tok := regexp.MustCompile(`(?m)^  ([A-Za-z0-9_-]{43})$`).FindStringSubmatch(stdout)
	if tok == nil {
		t.Fatalf("bridge pair printed no token: %q", stdout)
	}
	return tok[1]
}

// TestServeRedeemsTheSyncCodeTheCLIIssued: `bridge pair --scope sync`, a
// process of its own, issues the code, and the serve beside it redeems it
// once, for a token that reaches the copy's status and no hosted route; a
// second redemption, a code whose token was revoked between its issue and
// its redemption, and a sync code at /v1/pairing/redeem are each that
// route's 410; `bridge token revoke-scope` ends the token in the serving
// process.
func TestServeRedeemsTheSyncCodeTheCLIIssued(t *testing.T) {
	dir, trust, put := trustedStateDir(t)
	put(directmedia.MarkerFile, map[string]any{"schema": 1, "migration": "local", "since": "2026-11-24T11:00:00Z"})
	put(directmedia.HoldFile, holdFileDoc(1, "active", nil, 1))
	setMirrorOnly(t, dir)
	sig := directmediatest.Start(t)
	cfgPath := writeValidConfig(t)
	opts := serveOpts{configPath: cfgPath, addrOverride: "127.0.0.1:0", tailscaleCLI: noTailscaleCLI(),
		directMedia: directMediaWiring{Trust: trust},
		mirror:      mirrorWiring{Signer: &directmedia.Signer{Socket: sig.Socket, UID: os.Getuid()}}}
	s := launchServe(t, func(ctx context.Context, stdout, stderr io.Writer) int {
		return runServe(ctx, opts, stdout, stderr)
	})
	code, tokenID := pairSync(t, cfgPath, "home")
	a := callServed(t, s, "POST", "/v1/mirror/redeem", "", `{"code":"`+code+`"}`)
	if a.status != 200 || a.field(t, "tokenId") != tokenID || a.field(t, "bridgeId") != "home" {
		t.Fatalf("the redemption: %d %s", a.status, a.body)
	}
	token, _ := a.field(t, "token").(string)
	if again := callServed(t, s, "POST", "/v1/mirror/redeem", "", `{"code":"`+code+`"}`); again.status != 410 || again.header.Get(directmedia.HeaderErrorCode) != "sync_code_invalid" {
		t.Fatalf("a second redemption: %d %s", again.status, again.body)
	}
	if st := callServed(t, s, "GET", "/v1/mirror/status", token, ""); st.status != 200 {
		t.Fatalf("the sync token's status: %d %s", st.status, st.body)
	}
	if m := callServed(t, s, "GET", "/v1/manifest", token, ""); m.status != 403 || m.field(t, "error") != "forbidden" {
		t.Fatalf("the sync token on /v1/manifest: %d %s", m.status, m.body)
	}
	code2, _ := pairSync(t, cfgPath, "home-2")
	if _, stderr, exit := runCapture(t, "token", "revoke-scope", "sync", "--bridge", "home-2", "--config", cfgPath); exit != 0 {
		t.Fatalf("revoke-scope: %d %s", exit, stderr)
	}
	if r := callServed(t, s, "POST", "/v1/mirror/redeem", "", `{"code":"`+code2+`"}`); r.status != 410 {
		t.Fatalf("a code whose token was revoked: %d %s", r.status, r.body)
	}
	code3, _ := pairSync(t, cfgPath, "home-3")
	if r := callServed(t, s, "POST", "/v1/pairing/redeem", "", `{"code":"`+code3+`"}`); r.status != 410 || r.field(t, "error") != "pairing_code_invalid" {
		t.Fatalf("a sync code at /v1/pairing/redeem: %d %s", r.status, r.body)
	}
	if _, stderr, exit := runCapture(t, "token", "revoke-scope", "sync", "--bridge", "home", "--config", cfgPath); exit != 0 {
		t.Fatalf("revoke-scope: %d %s", exit, stderr)
	}
	if st := callServed(t, s, "GET", "/v1/mirror/status", token, ""); st.status != 401 {
		t.Fatalf("a revoked sync token's status: %d %s", st.status, st.body)
	}
}

// TestAMirrorOnlyTenantHoldsTheSignersAnswersToItsHosts: with direct media
// off and the copy route on, serve still holds every capability the signer
// answers to its host and its expiry's bounds: an upload capability on the
// media host or past its bound, and a read capability on the upload host or
// expired, are each 503 media_unavailable, and the answers on their own
// hosts within their bounds are served.
func TestAMirrorOnlyTenantHoldsTheSignersAnswersToItsHosts(t *testing.T) {
	dir, trust, put := trustedStateDir(t)
	put(directmedia.MarkerFile, map[string]any{"schema": 1, "migration": "local", "since": "2026-11-24T11:00:00Z"})
	put(directmedia.HoldFile, holdFileDoc(1, "active", nil, 1))
	setMirrorOnly(t, dir)
	sig := directmediatest.Start(t)
	cfgPath := writeValidConfig(t)
	full := pairFull(t, cfgPath)
	opts := serveOpts{configPath: cfgPath, addrOverride: "127.0.0.1:0", tailscaleCLI: noTailscaleCLI(),
		directMedia: directMediaWiring{Trust: trust},
		mirror:      mirrorWiring{Signer: &directmedia.Signer{Socket: sig.Socket, UID: os.Getuid()}}}
	s := launchServe(t, func(ctx context.Context, stdout, stderr io.Writer) int {
		return runServe(ctx, opts, stdout, stderr)
	})
	code, _ := pairSync(t, cfgPath, "home")
	redeemed := callServed(t, s, "POST", "/v1/mirror/redeem", "", `{"code":"`+code+`"}`)
	syncToken, _ := redeemed.field(t, "token").(string)
	if redeemed.status != 200 || syncToken == "" {
		t.Fatalf("the redemption: %d %s", redeemed.status, redeemed.body)
	}
	sha := strings.Repeat("e", 64)
	now := time.Now().UTC()
	soon, late, past := now.Add(5*time.Minute).Format(time.RFC3339), now.Add(time.Hour).Format(time.RFC3339), now.Add(-time.Minute).Format(time.RFC3339)
	refused := func(what string, a servedAnswer) {
		t.Helper()
		if a.status != 503 || a.header.Get(directmedia.HeaderErrorCode) != "media_unavailable" {
			t.Fatalf("%s: %d %s, want 503 media_unavailable", what, a.status, a.body)
		}
	}
	upload := `{"root":"Music","path":"A/1.flac","version":"v1","size":1234,"sha256":"` + sha + `"}`
	for _, c := range []struct{ what, url, expiry string }{
		{"an upload capability on the media host", "https://media.example/u?t=1", soon},
		{"an upload capability past its bound", "https://upload.example/u?t=1", late},
	} {
		sig.Program(directmediatest.Answer{Status: 200, Body: `{"objectId":"obj-1","url":"` + c.url + `","expiresAt":"` + c.expiry + `","partSize":33554432}`})
		refused(c.what, callServed(t, s, "POST", "/v1/mirror/upload", syncToken, upload))
	}
	sig.Program(directmediatest.Answer{Status: 200, Body: `{"objectId":"obj-1","url":"https://upload.example/u?t=1","expiresAt":"` + soon + `","partSize":33554432}`})
	if up := callServed(t, s, "POST", "/v1/mirror/upload", syncToken, upload); up.status != 200 || up.field(t, "url") != "https://upload.example/u?t=1" {
		t.Fatalf("the upload on its own host: %d %s", up.status, up.body)
	}
	sig.Program(directmediatest.Answer{Status: 200, Body: `{"state":"verified","size":1234,"sha256":"` + sha + `"}`})
	if cm := callServed(t, s, "POST", "/v1/mirror/commit", syncToken, `{"objectId":"obj-1","root":"Music","path":"A/1.flac","version":"v1","size":1234,"sha256":"`+sha+`"}`); cm.status != 200 {
		t.Fatalf("the commit: %d %s", cm.status, cm.body)
	}
	media := `{"bridgeId":"home","root":"Music","path":"A/1.flac","version":"v1"}`
	for _, c := range []struct{ what, url, expiry string }{
		{"a read capability on the upload host", "https://upload.example/m?t=1", soon},
		{"an expired read capability", "https://media.example/m?t=1", past},
	} {
		sig.Program(directmediatest.Answer{Status: 200, Body: `{"url":"` + c.url + `","expiresAt":"` + c.expiry + `","size":1234}`})
		refused(c.what, callServed(t, s, "POST", "/v1/mirror/media-url", full, media))
	}
	sig.Program(directmediatest.Answer{Status: 200, Body: `{"url":"https://media.example/m?t=1","expiresAt":"` + soon + `","size":1234}`})
	if mu := callServed(t, s, "POST", "/v1/mirror/media-url", full, media); mu.status != 200 || mu.field(t, "url") != "https://media.example/m?t=1" {
		t.Fatalf("the media URL on its own host: %d %s", mu.status, mu.body)
	}
}

// hostedTenant is one run of a tenant with a hosted library, its copy route
// on or off.
type hostedTenant struct {
	s       servedBridge
	reader  *directmedia.Reader
	put     func(string, any)
	cfgPath string
	token   string
}

// trackMTime is the hosted library's one track's mtime in every run.
var trackMTime = time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)

// startHostedTenant serves a tenant whose library is hosted, a trusted
// direct_enabled marker and its policy in its state directory, with the copy
// route on where mirror is set, and waits for its scan of the one track.
func startHostedTenant(t *testing.T, mirror bool, signer *directmediatest.Signer) hostedTenant {
	t.Helper()
	dir, trust, put := trustedStateDir(t)
	put(directmedia.MarkerFile, map[string]any{"schema": 1, "migration": "direct_enabled", "since": "2026-11-24T11:00:00Z"})
	put(directmedia.PolicyFile, policyFileDoc(42))
	put(directmedia.HoldFile, holdFileDoc(1, "active", nil, 1))
	cfgPath := writeValidConfig(t)
	// Enrichment off, so that no run's answers depend on how far its
	// enricher got.
	cfgFile, err := os.OpenFile(cfgPath, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cfgFile.WriteString("enrich:\n  enabled: false\n"); err != nil {
		t.Fatal(err)
	}
	if err := cfgFile.Close(); err != nil {
		t.Fatal(err)
	}
	lib := filepath.Join(filepath.Dir(cfgPath), "Music")
	track := filepath.Join(lib, "Album", "01 Track.flac")
	if err := os.MkdirAll(filepath.Dir(track), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(track, flactest.Stream(44100, 2, 16, 4410, 0), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{track, filepath.Dir(track), lib} {
		if err := os.Chtimes(p, trackMTime, trackMTime); err != nil {
			t.Fatal(err)
		}
	}
	unsetDirectMediaVars(t)
	for k, v := range map[string]string{
		"BRIDGE_DIRECT_MEDIA_ENABLED": "true", "BRIDGE_DIRECT_MEDIA_LIBRARY_ROOT": lib,
		"BRIDGE_DIRECT_MEDIA_STATE_DIR": dir, "BRIDGE_DIRECT_MEDIA_METRICS_SOCKET": "/run/dm/metrics.sock",
		"BRIDGE_DIRECT_MEDIA_SIGNER_SOCKET": "/run/signer/tenant.sock", "BRIDGE_DIRECT_MEDIA_SIGNER_UID": strconv.Itoa(os.Geteuid()),
		"BRIDGE_DIRECT_MEDIA_CAPABILITY_HOST": "media.example",
	} {
		t.Setenv(k, v)
	}
	if mirror {
		t.Setenv("BRIDGE_MIRROR_ENABLED", "true")
		t.Setenv("BRIDGE_MIRROR_UPLOAD_HOST", "upload.example")
	}
	token := pairFull(t, cfgPath)
	started := make(chan *directmedia.Reader, 1)
	opts := serveOpts{configPath: cfgPath, addrOverride: "127.0.0.1:0", tailscaleCLI: noTailscaleCLI(),
		directMedia: directMediaWiring{Trust: trust, Started: func(r *directmedia.Reader) { started <- r }},
		mirror:      mirrorWiring{Signer: &directmedia.Signer{Socket: signer.Socket, UID: os.Getuid()}}}
	s := launchServe(t, func(ctx context.Context, stdout, stderr io.Writer) int {
		return runServe(ctx, opts, stdout, stderr)
	})
	r := <-started
	deadline := serveGiveUpTime(t)
	for {
		h := callServed(t, s, "GET", "/v1/health", token, "")
		state, _ := h.field(t, "scanState").(map[string]any)
		if state != nil && state["tracksIndexed"] == float64(1) && state["isScanning"] == false {
			break
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			t.Fatalf("the hosted library's track was never indexed: %s", h.body)
		}
		time.Sleep(20 * time.Millisecond)
	}
	return hostedTenant{s: s, reader: r, put: put, cfgPath: cfgPath, token: token}
}

// hostedAnswers is what the hosted library's routes answer.
func (h hostedTenant) hostedAnswers(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	m := callServed(t, h.s, "GET", "/v1/manifest", h.token, "")
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(m.body, &doc); err != nil {
		t.Fatalf("the manifest %d: %v", m.status, err)
	}
	// A track's firstIndexedAt is its scan's instant, which no two runs
	// share: the rest of it is the run's answer.
	var tracks []map[string]any
	if err := json.Unmarshal(doc["tracks"], &tracks); err != nil {
		t.Fatalf("the manifest's tracks: %v", err)
	}
	for _, tr := range tracks {
		delete(tr, "firstIndexedAt")
	}
	norm, _ := json.Marshal(tracks)
	out["manifest tracks"], out["manifest folders"] = string(norm), string(doc["folders"])
	for _, p := range []string{"/v1/list?path=Album", "/v1/stat?path=Album/01%20Track.flac", "/v1/download?path=Album/01%20Track.flac"} {
		a := callServed(t, h.s, "GET", p, h.token, "")
		out[p] = strconv.Itoa(a.status) + " " + a.header.Get(directmedia.HeaderErrorCode) + " " + string(a.body)
	}
	return out
}

// stateOf is the reading of the marker and the policy a run's reader holds.
func (h hostedTenant) stateOf() string {
	s := h.reader.Snapshot()
	taken := "none"
	if p := s.Policy.Taken; p != nil {
		taken = strconv.FormatInt(p.Version, 10) + " " + string(p.DeliveryMode)
	}
	return string(s.Marker.State) + "/" + s.Marker.Reason + " " + string(s.Policy.State) + "/" + s.Policy.Reason + " " + taken
}

// TestATenantWithAHostedLibraryAndAMirror: a trusted direct_enabled marker
// and its policy, the copy route on beside them: a home bridge's upload,
// commit and the app's media URL work, while the marker's state, the policy
// taken, the manifest's tracks and the hosted routes' answers are those of
// the same tenant without the copy route; a held library hold refuses the
// media URL; `bridge mirror usage` counts the copy alone.
func TestATenantWithAHostedLibraryAndAMirror(t *testing.T) {
	sig := directmediatest.Start(t)
	plain := startHostedTenant(t, false, sig)
	both := startHostedTenant(t, true, sig)
	wantState, wantHosted := plain.stateOf(), plain.hostedAnswers(t)
	if !strings.HasPrefix(wantState, "direct_enabled/ current/ 42 direct") {
		t.Fatalf("the hosted tenant's state reads %q", wantState)
	}
	if got := both.stateOf(); got != wantState {
		t.Fatalf("beside the copy route the state reads %q, without it %q", got, wantState)
	}
	compare := func(when string) {
		t.Helper()
		got := both.hostedAnswers(t)
		for k, v := range wantHosted {
			if got[k] != v {
				t.Errorf("%s, %s answers\n%s\nwithout the copy route\n%s", when, k, got[k], v)
			}
		}
	}
	compare("before the copy")
	code, _ := pairSync(t, both.cfgPath, "home")
	redeemed := callServed(t, both.s, "POST", "/v1/mirror/redeem", "", `{"code":"`+code+`"}`)
	syncToken, _ := redeemed.field(t, "token").(string)
	sha := strings.Repeat("e", 64)
	expiry := time.Now().Add(5 * time.Minute).UTC().Format(time.RFC3339)
	sig.Program(directmediatest.Answer{Status: 200, Body: `{"objectId":"obj-1","url":"https://upload.example/u?t=1","expiresAt":"` + expiry + `","partSize":33554432}`})
	up := callServed(t, both.s, "POST", "/v1/mirror/upload", syncToken, `{"root":"Music","path":"Away/1.flac","version":"v1","size":1234,"sha256":"`+sha+`"}`)
	if up.status != 200 || up.field(t, "state") != "upload" {
		t.Fatalf("the upload: %d %s", up.status, up.body)
	}
	sig.Program(directmediatest.Answer{Status: 200, Body: `{"state":"verified","size":1234,"sha256":"` + sha + `"}`})
	cm := callServed(t, both.s, "POST", "/v1/mirror/commit", syncToken, `{"objectId":"obj-1","root":"Music","path":"Away/1.flac","version":"v1","size":1234,"sha256":"`+sha+`"}`)
	if cm.status != 200 || cm.field(t, "state") != "committed" {
		t.Fatalf("the commit: %d %s", cm.status, cm.body)
	}
	sig.Program(directmediatest.Answer{Status: 200, Body: `{"url":"https://media.example/m?t=1","expiresAt":"` + expiry + `","size":1234}`})
	media := `{"bridgeId":"home","root":"Music","path":"Away/1.flac","version":"v1"}`
	if mu := callServed(t, both.s, "POST", "/v1/mirror/media-url", both.token, media); mu.status != 200 || mu.field(t, "sha256") != sha {
		t.Fatalf("the media URL: %d %s", mu.status, mu.body)
	}
	compare("after the copy")
	if got := both.stateOf(); got != wantState {
		t.Fatalf("after the copy the state reads %q, want %q", got, wantState)
	}
	var usage struct {
		VerifiedBytes int64 `json:"verifiedBytes"`
	}
	stdout, stderr, exit := runCapture(t, "mirror", "usage", "--json", "--config", both.cfgPath)
	if exit != 0 || json.Unmarshal([]byte(stdout), &usage) != nil || usage.VerifiedBytes != 1234 {
		t.Fatalf("bridge mirror usage: %d %q %s, want the copy's 1234 bytes alone", exit, stdout, stderr)
	}
	both.put(directmedia.HoldFile, holdFileDoc(2, "held", []string{"lapsed"}, 2))
	deadline := serveGiveUpTime(t)
	for both.reader.Snapshot().Hold.State != directmedia.HoldHeld {
		if !deadline.IsZero() && time.Now().After(deadline) {
			t.Fatal("serve's watcher never read the held hold")
		}
		time.Sleep(20 * time.Millisecond)
	}
	held := callServed(t, both.s, "POST", "/v1/mirror/media-url", both.token, media)
	if held.status != 403 || held.header.Get(directmedia.HeaderErrorCode) != "library_held" || held.header.Get(directmedia.HeaderErrorScope) != "library" {
		t.Fatalf("the media URL of a held library: %d %v %s", held.status, held.header, held.body)
	}
	if !bytes.Contains(held.body, []byte(`"error":"library_held"`)) {
		t.Fatalf("the refusal's body: %s", held.body)
	}
}
