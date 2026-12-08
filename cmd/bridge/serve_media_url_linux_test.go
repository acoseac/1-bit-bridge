//go:build linux

package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/directmedia"
	"github.com/acoseac/1-bit-bridge/internal/directmedia/directmediatest"
)

// POST /v1/media-url at a real start (backlog B1004 PR 3c), each with the
// variables set in the process's environment as the control plane sets
// them, over a trusted state directory, and a fake signer reached through a
// link whose path stays inside sun_path.

// signerLine is the doctors' line for the signer.
const signerLine = "direct-media-signer"

// signerLink is a path inside sun_path that leads to fake's socket.
func signerLink(t *testing.T, fake *directmediatest.Signer) string {
	t.Helper()
	link := filepath.Join(shortSocketDir(t), "s.sock")
	if err := os.Symlink(fake.Path, link); err != nil {
		t.Fatal(err)
	}
	return link
}

// startResolverBridge starts serve with direct media and its resolver on,
// its library hold active, the signer at link and env's variables over
// them; it answers the bridge and its metrics socket's path.
func startResolverBridge(t *testing.T, link string, env map[string]string) (*consoleBridge, string) {
	t.Helper()
	socket := filepath.Join(shortSocketDir(t), "m.sock")
	b, _ := startDirectMediaBridge(t, socket, holdFileDoc(1, "active", nil, 1), func(o *serveOpts) {
		t.Setenv("BRIDGE_DIRECT_MEDIA_RESOLVER_ENABLED", "true")
		t.Setenv("BRIDGE_DIRECT_MEDIA_SIGNER_SOCKET", link)
		t.Setenv("BRIDGE_DIRECT_MEDIA_CAPABILITY_HOST", "media.example")
		for k, v := range env {
			t.Setenv(k, v)
		}
	})
	return b, socket
}

// dmPost sends POST target with body to the bridge's v1 API, as an app at
// 2.4, token's bearer where it is not "".
func dmPost(t *testing.T, b *consoleBridge, target, token, body string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, b.apiBase+target, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("X-Client-Version", "2.4")
	resp, err := b.phone.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, answer
}

// dmHealthFeatures is the bridge's /v1/health features.
func dmHealthFeatures(t *testing.T, b *consoleBridge, token string) []string {
	t.Helper()
	_, body := dmGet(t, b, http.MethodGet, "/v1/health", token, nil)
	var h struct{ Features []string }
	if err := json.Unmarshal(body, &h); err != nil {
		t.Fatal(err)
	}
	return h.Features
}

// dmDoctorLine is the console doctor's line named name, as its status
// and summary.
func dmDoctorLine(t *testing.T, b *consoleBridge, name string) (string, string) {
	t.Helper()
	var resp struct {
		Report struct {
			Checks []struct{ Name, Status, Summary string } `json:"checks"`
		} `json:"report"`
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if err := fetchAdminJSON(ctx, strings.TrimPrefix(b.adminBase, "http://"), "/api/doctor", &resp); err != nil {
		t.Fatal(err)
	}
	for _, c := range resp.Report.Checks {
		if c.Name == name {
			return c.Status, c.Summary
		}
	}
	return "", ""
}

// TestServeResolvesAMediaURLThroughItsSigner: a real start with the
// resolver on, its signer listening as signerUID: directMediaV1 is
// advertised, an eligible original is asked of the signer by its path below
// the mount and relayed as its capability, no fact recorded; the console's
// doctor says the signer answers its health check, asking it as the serving
// process; and bridge doctor, which cannot tell the running bridge's user
// in this process, says so and asks nothing.
func TestServeResolvesAMediaURLThroughItsSigner(t *testing.T) {
	fake := directmediatest.Start(t)
	b, metrics := startResolverBridge(t, signerLink(t, fake), nil)
	token := dmToken(t, b)
	if !slices.Contains(dmHealthFeatures(t, b, token), "directMediaV1") {
		t.Error("directMediaV1 is not advertised")
	}
	capability := "https://media.example/m?t=SERVE-CAPABILITY"
	answer, _ := json.Marshal(map[string]any{"delivery": "direct", "url": capability,
		"expiresAt": time.Now().Add(5 * time.Minute).UTC().Format(time.RFC3339), "size": len(dmTrackBytes),
		"objectVersion": "v1", "etag": `"e1"`})
	fake.Program(directmediatest.Answer{Status: http.StatusOK, Body: string(answer)})
	resp, body := dmPost(t, b, "/v1/media-url", token, `{"path":"`+dmTrack+`"}`)
	var got struct{ Delivery, URL string }
	if resp.StatusCode != http.StatusOK || json.Unmarshal(body, &got) != nil || got.Delivery != "direct" || got.URL != capability {
		t.Fatalf("answered %d %s", resp.StatusCode, body)
	}
	reqs := fake.Requests()
	if len(reqs) != 1 || !strings.Contains(string(reqs[0]), `{"path":"`+dmTrack+`","variant":null,"stat":{"size":`) {
		t.Errorf("the signer was asked %q", reqs)
	}
	if doc := readMetricsSocket(t, metrics); doc.Facts.Publication != 0 || doc.Facts.Rollback != nil {
		t.Errorf("facts recorded: %+v", doc.Facts)
	}
	fake.Program(directmediatest.Answer{Status: http.StatusOK, Body: `{"status":"ok"}`})
	if status, summary := dmDoctorLine(t, b, signerLine); status != "ok" || summary != "the signer answers its health check" {
		t.Errorf("the console's signer line is %s: %s", status, summary)
	}
	asked := len(fake.Requests())
	cfg, err := config.Load(filepath.Join(filepath.Dir(b.lib), "bridge.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var line string
	for _, c := range doctorDirectMedia(cfg)(t.Context()) {
		if c.Name == signerLine {
			line = string(c.Status) + ": " + c.Summary
		}
	}
	if !strings.HasPrefix(line, "warn: the signer is not asked: ") || len(fake.Requests()) != asked {
		t.Errorf("bridge doctor's signer line is %q, the signer asked %d times more", line, len(fake.Requests())-asked)
	}
}

// TestAStartWhoseSignerCannotRunFailsClosed: both switches on and signerUID
// set to white space, which does not parse: directMediaV1 is advertised,
// what the classifier answers stands, an original the signer would answer
// is 503 media_unavailable with its code, the signer is sent nothing and no
// fact is recorded, and the console's doctor names the setting.
func TestAStartWhoseSignerCannotRunFailsClosed(t *testing.T) {
	fake := directmediatest.Start(t)
	b, metrics := startResolverBridge(t, signerLink(t, fake), map[string]string{"BRIDGE_DIRECT_MEDIA_SIGNER_UID": "  "})
	token := dmToken(t, b)
	if !slices.Contains(dmHealthFeatures(t, b, token), "directMediaV1") {
		t.Error("directMediaV1 is not advertised")
	}
	resp, body := dmPost(t, b, "/v1/media-url", token, `{"path":"`+dmTrack+`"}`)
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get(directmedia.HeaderErrorCode) != "media_unavailable" {
		t.Errorf("answered %d %s with %q", resp.StatusCode, body, resp.Header.Get(directmedia.HeaderErrorCode))
	}
	if n := len(fake.Requests()); n != 0 {
		t.Errorf("the signer was sent %d requests", n)
	}
	if doc := readMetricsSocket(t, metrics); doc.Facts.Publication != 0 || doc.Facts.Rollback != nil {
		t.Errorf("facts recorded: %+v", doc.Facts)
	}
	if status, summary := dmDoctorLine(t, b, signerLine); status != "fail" ||
		!strings.Contains(summary, "directMedia.signerUID") {
		t.Errorf("the console's signer line is %s: %s", status, summary)
	}
	cfg, err := config.Load(filepath.Join(filepath.Dir(b.lib), "bridge.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range doctorDirectMedia(cfg)(t.Context()) {
		if c.Name == signerLine && (c.Status != "fail" || !strings.Contains(c.Summary, "directMedia.signerUID")) {
			t.Errorf("bridge doctor's signer line is %s: %s", c.Status, c.Summary)
		}
	}
	if n := len(fake.Requests()); n != 0 {
		t.Errorf("a doctor asked the signer %d times", n)
	}
}

// TestTheResolverFollowsItsSwitchAtARealStart: with direct media off, with
// it on and the resolver off, and with the resolver set to white space,
// which reads invalid, directMediaV1 is not advertised and the route
// answers 404 direct_media_not_supported with its code, the signer asked
// nothing.
func TestTheResolverFollowsItsSwitchAtARealStart(t *testing.T) {
	for _, c := range []struct{ name, resolver string }{{"direct media off", ""}, {"the resolver off", "false"}, {"the resolver set to white space", " "}} {
		t.Run(c.name, func(t *testing.T) {
			fake := directmediatest.Start(t)
			var b *consoleBridge
			if c.resolver == "" {
				unsetDirectMediaVars(t)
				b = startConsoleBridge(t, "", fillDMTrack(t))
			} else {
				b, _ = startResolverBridge(t, signerLink(t, fake), map[string]string{"BRIDGE_DIRECT_MEDIA_RESOLVER_ENABLED": c.resolver})
			}
			token := dmToken(t, b)
			if slices.Contains(dmHealthFeatures(t, b, token), "directMediaV1") {
				t.Error("directMediaV1 is advertised")
			}
			resp, body := dmPost(t, b, "/v1/media-url", token, `{"path":"`+dmTrack+`"}`)
			if resp.StatusCode != http.StatusNotFound || resp.Header.Get(directmedia.HeaderErrorCode) != "direct_media_not_supported" {
				t.Errorf("answered %d %s with %q", resp.StatusCode, body, resp.Header.Get(directmedia.HeaderErrorCode))
			}
			if n := len(fake.Requests()); n != 0 {
				t.Errorf("the signer was sent %d requests", n)
			}
		})
	}
}
