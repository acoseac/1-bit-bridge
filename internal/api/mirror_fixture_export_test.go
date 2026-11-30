package api

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/directmedia"
)

// mirrorFixtureAnswer is one answer of the copy route as the app reads it:
// the request it sent, the status, the headers it acts on and the body.
type mirrorFixtureAnswer struct {
	Case        string            `json:"case"`
	Request     string            `json:"request"`
	RequestBody json.RawMessage   `json:"requestBody,omitempty"`
	Status      int               `json:"status"`
	Headers     map[string]string `json:"headers"`
	Body        json.RawMessage   `json:"body"`
}

// TestExportIOSMirrorFixtures renders, through the router production runs,
// every answer of the copy route the app reads (backlog B1): the media URL
// and each refusal the app falls through to the home bridge on or stops at
// (PROTOCOL.md's Mirror section), copy_unlinked among them, and the status
// with the library hold active, held and unknown. With BRIDGE_EXPORT_IOS_FIXTURES set it writes them to
// mirror_answers.json in that directory, for the iOS mirror to decode; its
// assertions run either way.
func TestExportIOSMirrorFixtures(t *testing.T) {
	var doc struct {
		Answers []mirrorFixtureAnswer `json:"answers"`
	}
	add := func(name, method, path, bearer, body string, f *mirrorFixture, status int, code string) {
		t.Helper()
		a := f.do(t, method, path, bearer, body)
		if a.status != status || a.code() != code || a.header.Get(directmedia.HeaderErrorCode) != code {
			t.Fatalf("%s: %d %q %v (%s), want %d %q", name, a.status, a.code(), a.header, a.raw, status, code)
		}
		h := map[string]string{}
		for _, k := range []string{directmedia.HeaderErrorCode, directmedia.HeaderErrorScope, "Retry-After", "Cache-Control"} {
			if v := a.header.Get(k); v != "" {
				h[k] = v
			}
		}
		ans := mirrorFixtureAnswer{Case: name, Request: method + " " + path, Status: a.status, Headers: h, Body: json.RawMessage(strings.TrimSpace(a.raw))}
		if body != "" {
			ans.RequestBody = json.RawMessage(body)
		}
		doc.Answers = append(doc.Answers, ans)
	}
	media := mediaBody("home", "A/1.flac", "v1")
	off := newMirrorFixture(t, false)
	add("mirror_not_supported", "POST", "/v1/mirror/media-url", off.full, media, off, http.StatusNotFound, "mirror_not_supported")

	f := newMirrorFixture(t, true)
	home := f.syncToken(t, "home")
	f.signer.program("/v1/mirror/admit", signerOK(`{"objectId":"o1","url":"https://upload.example/u","expiresAt":"`+capabilityExpiry()+`","partSize":33554432}`))
	if a := f.do(t, "POST", "/v1/mirror/upload", home, uploadBody("A/1.flac", "v1", 100, mshaA)); a.status != http.StatusOK {
		t.Fatalf("upload: %d %s", a.status, a.raw)
	}
	f.signer.program("/v1/mirror/commit", signerOK(`{"state":"verified","size":100,"sha256":"`+mshaA+`"}`))
	if a := f.do(t, "POST", "/v1/mirror/commit", home, commitBody("o1", "A/1.flac", "v1", 100, mshaA)); a.status != http.StatusOK {
		t.Fatalf("commit: %d %s", a.status, a.raw)
	}
	f.signer.program("/v1/mirror/read", signerOK(`{"url":"https://media.example/m?t=1","expiresAt":"`+capabilityExpiry()+`","size":100}`))
	add("media_url", "POST", "/v1/mirror/media-url", f.full, media, f, http.StatusOK, "")
	add("media_url_not_found", "POST", "/v1/mirror/media-url", f.full, mediaBody("home", "B/1.flac", "v1"), f, http.StatusNotFound, "not_found")
	add("media_url_object_changed", "POST", "/v1/mirror/media-url", f.full, mediaBody("home", "A/1.flac", "v2"), f, http.StatusPreconditionFailed, "object_changed")
	add("media_url_unauthorized", "POST", "/v1/mirror/media-url", "not-a-token", media, f, http.StatusUnauthorized, "unauthorized")
	f.signer.program("/v1/mirror/read", signerOK(`{"url":"https://other.example/m?t=1","expiresAt":"`+capabilityExpiry()+`","size":100}`))
	add("media_url_media_unavailable", "POST", "/v1/mirror/media-url", f.full, media, f, http.StatusServiceUnavailable, "media_unavailable")
	f.signer.program("/v1/mirror/usage", signerOK(`{"quotaBytes":1000000,"reservedBytes":200}`))
	add("status", "GET", "/v1/mirror/status", f.full, "", f, http.StatusOK, "")
	if _, err := f.sync.RevokeBridge("home"); err != nil {
		t.Fatal(err)
	}
	add("media_url_copy_unlinked", "POST", "/v1/mirror/media-url", f.full, media, f, http.StatusGone, "copy_unlinked")
	f.hold.set(directmedia.HoldHeld, "lapsed")
	add("media_url_library_held", "POST", "/v1/mirror/media-url", f.full, media, f, http.StatusForbidden, "library_held")
	add("status_library_held", "GET", "/v1/mirror/status", f.full, "", f, http.StatusOK, "")
	f.hold.set(directmedia.HoldUnknown)
	add("media_url_policy_unavailable", "POST", "/v1/mirror/media-url", f.full, media, f, http.StatusServiceUnavailable, "policy_unavailable")
	add("status_hold_unknown", "GET", "/v1/mirror/status", f.full, "", f, http.StatusOK, "")

	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if dir := os.Getenv("BRIDGE_EXPORT_IOS_FIXTURES"); dir != "" {
		if err := os.WriteFile(filepath.Join(dir, "mirror_answers.json"), append(b, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
