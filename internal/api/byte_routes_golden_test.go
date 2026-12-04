package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// The byte routes' answers with direct media off, byte for byte, headers
// included, against a golden the base's own test binary wrote (backlog B1004
// PR 3b): `/v1/read` and `/v1/download` of an original, of a rendition and
// of a track proxied from an upstream server, and each refusal they make.
// A Date and an X-Request-Id header are compared by their presence and form
// alone; everything else exactly. BRIDGE_WRITE_BYTE_ROUTE_GOLDEN=1 writes
// the golden instead of comparing.

// byteRouteGoldenPath is the API's golden.
const byteRouteGoldenPath = "testdata/byte_routes_off.golden.json"

// byteRouteExchange is one request's answer as the golden keeps it.
type byteRouteExchange struct {
	Name   string              `json:"name"`
	Status int                 `json:"status"`
	Header map[string][]string `json:"header"`
	Body   []byte              `json:"body"`
}

// byteRouteCase is one request of the golden.
type byteRouteCase struct {
	name, method, target string
	header               map[string]string
	noAuth               bool
}

// goldenModTime is every fixture file's modification time.
var goldenModTime = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

var (
	goldenDateForm      = regexp.MustCompile(`^[A-Z][a-z]{2}, [0-9]{2} [A-Z][a-z]{2} [0-9]{4} [0-9]{2}:[0-9]{2}:[0-9]{2} GMT$`)
	goldenRequestIDForm = regexp.MustCompile(`^(t?)[0-9a-f]{16}$`)
)

// TestTheByteRoutesAnswerAsTheBaseWithDirectMediaOff: every byte route of
// the API answers each case as the base did, with direct media off.
func TestTheByteRoutesAnswerAsTheBaseWithDirectMediaOff(t *testing.T) {
	hs, token := byteRouteGoldenServer(t)
	cases := []byteRouteCase{
		{name: "download an original", method: http.MethodGet, target: "/v1/download?path=Artist/Album/01.flac"},
		{name: "download an original, ranged", method: http.MethodGet, target: "/v1/download?path=Artist/Album/01.flac", header: map[string]string{"Range": "bytes=100-199"}},
		{name: "download an original, HEAD", method: http.MethodHead, target: "/v1/download?path=Artist/Album/01.flac"},
		{name: "download an original, not modified", method: http.MethodGet, target: "/v1/download?path=Artist/Album/01.flac", header: map[string]string{"If-Modified-Since": goldenModTime.Format(http.TimeFormat)}},
		{name: "download an original, unsatisfiable range", method: http.MethodGet, target: "/v1/download?path=Artist/Album/01.flac", header: map[string]string{"Range": "bytes=9000-9100"}},
		{name: "download an original, two ranges", method: http.MethodGet, target: "/v1/download?path=Artist/Album/01.flac", header: map[string]string{"Range": "bytes=0-9,20-29"}},
		{name: "read an original", method: http.MethodGet, target: "/v1/read?path=Artist/Album/01.flac", header: map[string]string{"Range": "bytes=0-63"}},
		{name: "read an original, HEAD", method: http.MethodHead, target: "/v1/read?path=Artist/Album/01.flac", header: map[string]string{"Range": "bytes=0-63"}},
		{name: "read without a range", method: http.MethodGet, target: "/v1/read?path=Artist/Album/01.flac"},
		{name: "download a rendition", method: http.MethodGet, target: "/v1/download?path=Artist/Album/01.flac&variant=optimized-v2-44100-16"},
		{name: "download a rendition, HEAD", method: http.MethodHead, target: "/v1/download?path=Artist/Album/01.flac&variant=optimized-v2-44100-16"},
		{name: "read a rendition", method: http.MethodGet, target: "/v1/read?path=Artist/Album/01.flac&variant=optimized-v2-44100-16", header: map[string]string{"Range": "bytes=0-9"}},
		{name: "download a rendition the track lacks", method: http.MethodGet, target: "/v1/download?path=Artist/Album/01.flac&variant=upscaled-v1-96000-24"},
		{name: "download a stale rendition", method: http.MethodGet, target: "/v1/download?path=Artist/Album/02.flac&variant=optimized-v2-44100-16"},
		{name: "download a missing file", method: http.MethodGet, target: "/v1/download?path=Artist/Album/09.flac"},
		{name: "download a directory", method: http.MethodGet, target: "/v1/download?path=Artist/Album"},
		{name: "download a path that climbs", method: http.MethodGet, target: "/v1/download?path=../outside.flac"},
		{name: "download without a token", method: http.MethodGet, target: "/v1/download?path=Artist/Album/01.flac", noAuth: true},
		{name: "read without a token", method: http.MethodGet, target: "/v1/read?path=Artist/Album/01.flac", header: map[string]string{"Range": "bytes=0-9"}, noAuth: true},
		{name: "download a routed track", method: http.MethodGet, target: "/v1/download?path=Upstream/ok.flac"},
		{name: "download a routed track, HEAD", method: http.MethodHead, target: "/v1/download?path=Upstream/ok.flac"},
		{name: "read a routed track", method: http.MethodGet, target: "/v1/read?path=Upstream/ok.flac", header: map[string]string{"Range": "bytes=0-3"}},
		{name: "download a routed track the upstream refuses", method: http.MethodGet, target: "/v1/download?path=Upstream/refused.flac"},
		{name: "download a routed track the upstream answers 203", method: http.MethodGet, target: "/v1/download?path=Upstream/nonauthoritative.flac"},
	}
	var got []byteRouteExchange
	client := &http.Client{Transport: &http.Transport{DisableCompression: true, DisableKeepAlives: true}}
	t.Cleanup(client.CloseIdleConnections)
	for _, c := range cases {
		got = append(got, byteRouteExchangeOf(t, client, hs.URL, token, c))
	}
	compareByteRouteGolden(t, byteRouteGoldenPath, got)
}

// byteRouteGoldenServer is a server over a library with fixed contents and
// times: an original and a fresh rendition of it, a second original whose
// rendition is stale, and three tracks routed to an upstream server.
func byteRouteGoldenServer(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	dir := t.TempDir()
	root := filepath.Join(dir, "Music")
	album := filepath.Join(root, "Artist", "Album")
	if err := os.MkdirAll(album, 0o755); err != nil {
		t.Fatal(err)
	}
	original := goldenBytes(4096, 7)
	writeGoldenFile(t, filepath.Join(album, "01.flac"), original)
	writeGoldenFile(t, filepath.Join(album, "02.flac"), goldenBytes(2048, 11))
	sidecar := filepath.Join(dir, "variants", "01.optimized-v2-44100-16.flac")
	if err := os.MkdirAll(filepath.Dir(sidecar), 0o755); err != nil {
		t.Fatal(err)
	}
	writeGoldenFile(t, sidecar, goldenBytes(512, 3))
	variants := newStubVariantStore()
	variants.records["Artist/Album/01.flac|optimized-v2-44100-16"] = &VariantRecord{
		SourcePath: "Artist/Album/01.flac", VariantID: "optimized-v2-44100-16", SidecarPath: sidecar,
		SourceMTimeNS: goldenModTime.UnixNano(), SourceSize: int64(len(original)), SizeBytes: 512,
	}
	variants.records["Artist/Album/02.flac|optimized-v2-44100-16"] = &VariantRecord{
		SourcePath: "Artist/Album/02.flac", VariantID: "optimized-v2-44100-16", SidecarPath: sidecar,
		SourceMTimeNS: goldenModTime.UnixNano(), SourceSize: 1, SizeBytes: 512,
	}
	upstream := httptest.NewServer(http.HandlerFunc(goldenUpstream))
	t.Cleanup(upstream.Close)
	u, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	routing := &stubRoutingLookup{m: map[string]*manifest.UPnPRouting{}}
	for _, name := range []string{"ok", "refused", "nonauthoritative"} {
		p := "Upstream/" + name + ".flac"
		routing.m[p] = &manifest.UPnPRouting{SourcePath: p, ServerUDN: "uuid:golden", ObjectID: name,
			ResURL: "http://stored-host:8200/MediaItems/" + name + ".flac"}
	}
	cfg := &config.Config{LibraryRoots: []string{root}, ListenAddress: ":7788", LibraryName: "Golden"}
	store, err := auth.OpenStore(filepath.Join(dir, "tokens.json"))
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := store.Mint("golden-client")
	if err != nil {
		t.Fatal(err)
	}
	srv := New(cfg, store, nil, "AB:CD").
		WithUpscale(func() bool { return true }, variants).
		WithUPnPRouting(routing).
		WithUPnPHostResolver(&stubHostResolver{host: u.Host, ok: true})
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)
	return hs, token
}

// goldenUpstream is the routed tracks' upstream: a body for ok, a refusal
// carrying the bridge's own error headers for refused, and a 203.
func goldenUpstream(w http.ResponseWriter, r *http.Request) {
	switch {
	case strings.HasSuffix(r.URL.Path, "/ok.flac"):
		w.Header().Set("Content-Type", "audio/x-flac")
		w.Header().Set("Accept-Ranges", "bytes")
		if r.Header.Get("Range") == "bytes=0-3" {
			w.Header().Set("Content-Range", "bytes 0-3/14")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = io.WriteString(w, "UPST")
			return
		}
		_, _ = io.WriteString(w, "UPSTREAM-BYTES")
	case strings.HasSuffix(r.URL.Path, "/refused.flac"):
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Onebit-Error-Code", "library_held")
		w.Header().Set("X-Onebit-Error-Scope", "library")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"error":"library_held","message":"held upstream"}`)
	default:
		w.Header().Set("Content-Type", "audio/x-flac")
		w.WriteHeader(http.StatusNonAuthoritativeInfo)
		_, _ = io.WriteString(w, "NOT-AUTHORITATIVE")
	}
}

// goldenBytes is n bytes of a pattern seeded by seed.
func goldenBytes(n int, seed byte) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i)*seed + seed
	}
	return b
}

// writeGoldenFile writes b at p with goldenModTime.
func writeGoldenFile(t *testing.T, p string, b []byte) {
	t.Helper()
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, goldenModTime, goldenModTime); err != nil {
		t.Fatal(err)
	}
}

// byteRouteExchangeOf sends c and keeps its answer, its Date and
// X-Request-Id headers checked for their form and kept as placeholders.
func byteRouteExchangeOf(t *testing.T, client *http.Client, base, token string, c byteRouteCase) byteRouteExchange {
	t.Helper()
	req, err := http.NewRequest(c.method, base+c.target, nil)
	if err != nil {
		t.Fatalf("%s: %v", c.name, err)
	}
	req.Host = "bridge.test:7788"
	if !c.noAuth {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range c.header {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s: %v", c.name, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("%s: read the body: %v", c.name, err)
	}
	header := normalizedGoldenHeader(t, c.name, resp.Header)
	body = normalizedMultipartBoundary(header, body)
	return byteRouteExchange{Name: c.name, Status: resp.StatusCode, Header: header, Body: body}
}

// multipartPrefix opens the Content-Type of a multi-range answer, whose
// boundary http.ServeContent draws at random for each answer.
const multipartPrefix = "multipart/byteranges; boundary="

// normalizedMultipartBoundary replaces a multi-range answer's boundary, in
// its Content-Type and its body, by a placeholder of the same length.
func normalizedMultipartBoundary(header map[string][]string, body []byte) []byte {
	ct := header["Content-Type"]
	if len(ct) != 1 || !strings.HasPrefix(ct[0], multipartPrefix) {
		return body
	}
	boundary := strings.TrimPrefix(ct[0], multipartPrefix)
	placeholder := strings.Repeat("b", len(boundary))
	header["Content-Type"] = []string{multipartPrefix + placeholder}
	return []byte(strings.ReplaceAll(string(body), boundary, placeholder))
}

// normalizedGoldenHeader is h with each Date and X-Request-Id value checked
// for its form and replaced by a placeholder.
func normalizedGoldenHeader(t *testing.T, name string, h http.Header) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for k, vs := range h {
		vs = append([]string(nil), vs...)
		for i, v := range vs {
			switch {
			case k == "Date" && !goldenDateForm.MatchString(v):
				t.Errorf("%s: Date %q is not an HTTP date", name, v)
			case k == "X-Request-Id" && !goldenRequestIDForm.MatchString(v):
				t.Errorf("%s: X-Request-Id %q is not a request id", name, v)
			}
			if k == "Date" || k == "X-Request-Id" {
				vs[i] = "<" + strings.ToLower(k) + ">"
			}
		}
		out[k] = vs
	}
	return out
}

// compareByteRouteGolden compares got with the golden at path, or writes it
// there where BRIDGE_WRITE_BYTE_ROUTE_GOLDEN is 1.
func compareByteRouteGolden(t *testing.T, path string, got []byteRouteExchange) {
	t.Helper()
	if os.Getenv("BRIDGE_WRITE_BYTE_ROUTE_GOLDEN") == "1" {
		raw, err := json.MarshalIndent(got, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the golden: %v", err)
	}
	var want []byteRouteExchange
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatalf("the golden does not decode: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("%d exchanges, the golden holds %d", len(got), len(want))
	}
	for i := range want {
		if d := byteRouteDiff(want[i], got[i]); d != "" {
			t.Errorf("%s: %s", want[i].Name, d)
		}
	}
}

// byteRouteDiff says how got differs from want, or "".
func byteRouteDiff(want, got byteRouteExchange) string {
	var diffs []string
	if want.Name != got.Name {
		diffs = append(diffs, fmt.Sprintf("case %q, the golden's %q", got.Name, want.Name))
	}
	if want.Status != got.Status {
		diffs = append(diffs, fmt.Sprintf("status %d, the golden's %d", got.Status, want.Status))
	}
	keys := map[string]bool{}
	for k := range want.Header {
		keys[k] = true
	}
	for k := range got.Header {
		keys[k] = true
	}
	sorted := make([]string, 0, len(keys))
	for k := range keys {
		sorted = append(sorted, k)
	}
	sort.Strings(sorted)
	for _, k := range sorted {
		if strings.Join(want.Header[k], "\x00") != strings.Join(got.Header[k], "\x00") {
			diffs = append(diffs, fmt.Sprintf("header %s %q, the golden's %q", k, got.Header[k], want.Header[k]))
		}
	}
	if string(want.Body) != string(got.Body) {
		diffs = append(diffs, fmt.Sprintf("a body of %d bytes, the golden's %d differing", len(got.Body), len(want.Body)))
	}
	return strings.Join(diffs, "; ")
}
