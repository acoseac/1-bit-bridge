package admin

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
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

	"github.com/acoseac/1-bit-bridge/internal/dlna/discovery"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/upnpproxy"
)

// The console's two byte routes' answers with direct media off, byte for
// byte, headers included, against a golden the base's own test binary wrote
// (backlog B1004 PR 3b): `/api/player/audio` and `/api/player/download` of
// an original, of a rendition and of a routed track, and each refusal they
// make. A Date header is compared by its presence and form alone;
// everything else exactly. BRIDGE_WRITE_BYTE_ROUTE_GOLDEN=1 writes the
// golden instead of comparing.
//
// Two cases are no longer the base's: the DSD compact tier's rendition and
// its HEAD are answered as a rendition the track lacks, 404, where the base
// refused that id, 400. The page offers the compact copy of every DSD track
// that has one, so on a home bridge none played (backlog B1845).

// playerBytesGoldenPath is the console's golden.
const playerBytesGoldenPath = "testdata/player_bytes_off.golden.json"

// playerBytesExchange is one request's answer as the golden keeps it.
type playerBytesExchange struct {
	Name   string              `json:"name"`
	Status int                 `json:"status"`
	Header map[string][]string `json:"header"`
	Body   []byte              `json:"body"`
}

// playerBytesCase is one request of the golden.
type playerBytesCase struct {
	name, method, target string
	header               map[string]string
}

// playerGoldenModTime is every fixture file's modification time.
var playerGoldenModTime = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// playerGoldenDateForm is an HTTP date.
var playerGoldenDateForm = regexp.MustCompile(`^[A-Z][a-z]{2}, [0-9]{2} [A-Z][a-z]{2} [0-9]{4} [0-9]{2}:[0-9]{2}:[0-9]{2} GMT$`)

// TestTheConsolesByteRoutesAnswerAsTheBaseWithDirectMediaOff: the console's
// byte routes answer each case as the golden has it, with direct media off:
// as the base did, but for the compact tier's two.
func TestTheConsolesByteRoutesAnswerAsTheBaseWithDirectMediaOff(t *testing.T) {
	base := playerBytesGoldenServer(t)
	const src = "path=Artist/Album/01.flac"
	cases := []playerBytesCase{
		{name: "audio of an original", method: http.MethodGet, target: "/api/player/audio?" + src},
		{name: "audio of an original, ranged", method: http.MethodGet, target: "/api/player/audio?" + src, header: map[string]string{"Range": "bytes=100-199"}},
		{name: "audio of an original, HEAD", method: http.MethodHead, target: "/api/player/audio?" + src},
		{name: "audio of an original, unsatisfiable range", method: http.MethodGet, target: "/api/player/audio?" + src, header: map[string]string{"Range": "bytes=9000-9100"}},
		{name: "download of an original", method: http.MethodGet, target: "/api/player/download?" + src},
		{name: "download of an original, HEAD", method: http.MethodHead, target: "/api/player/download?" + src},
		{name: "audio of a rendition", method: http.MethodGet, target: "/api/player/audio?" + src + "&variant=optimized-v2-44100-16"},
		{name: "audio of a rendition, ranged", method: http.MethodGet, target: "/api/player/audio?" + src + "&variant=optimized-v2-44100-16", header: map[string]string{"Range": "bytes=0-9"}},
		{name: "download of a rendition", method: http.MethodGet, target: "/api/player/download?" + src + "&variant=optimized-v2-44100-16"},
		{name: "audio of the compact tier's rendition", method: http.MethodGet, target: "/api/player/audio?" + src + "&variant=optimized-dsd-v2-44100-16"},
		{name: "audio of the compact tier's rendition, HEAD", method: http.MethodHead, target: "/api/player/audio?" + src + "&variant=optimized-dsd-v2-44100-16"},
		{name: "audio of a rendition the track lacks", method: http.MethodGet, target: "/api/player/audio?" + src + "&variant=upscaled-v1-96000-24"},
		{name: "audio of a stale rendition", method: http.MethodGet, target: "/api/player/audio?path=Artist/Album/02.flac&variant=optimized-v2-44100-16"},
		{name: "audio of a missing file", method: http.MethodGet, target: "/api/player/audio?path=Artist/Album/09.flac"},
		{name: "audio of a directory", method: http.MethodGet, target: "/api/player/audio?path=Artist/Album"},
		{name: "audio of a path that climbs", method: http.MethodGet, target: "/api/player/audio?path=../outside.flac"},
		{name: "audio of a routed track", method: http.MethodGet, target: "/api/player/audio?path=Upstream/ok.flac"},
		{name: "audio of a routed track, ranged", method: http.MethodGet, target: "/api/player/audio?path=Upstream/ok.flac", header: map[string]string{"Range": "bytes=0-3"}},
		{name: "audio of a routed track, HEAD", method: http.MethodHead, target: "/api/player/audio?path=Upstream/ok.flac"},
		{name: "download of a routed track", method: http.MethodGet, target: "/api/player/download?path=Upstream/ok.flac"},
		{name: "audio of a routed track the upstream refuses", method: http.MethodGet, target: "/api/player/audio?path=Upstream/refused.flac"},
		{name: "audio of a routed track the upstream answers 203", method: http.MethodGet, target: "/api/player/audio?path=Upstream/nonauthoritative.flac"},
	}
	client := &http.Client{Transport: &http.Transport{DisableCompression: true, DisableKeepAlives: true}}
	t.Cleanup(client.CloseIdleConnections)
	var got []playerBytesExchange
	for _, c := range cases {
		got = append(got, playerBytesExchangeOf(t, client, base, c))
	}
	comparePlayerBytesGolden(t, got)
}

// playerBytesGoldenServer is the console over a library with fixed contents
// and times: an original and a fresh rendition of it, a second original
// whose rendition is stale, and three tracks routed to an upstream server.
func playerBytesGoldenServer(t *testing.T) string {
	t.Helper()
	srv, cfg, _ := newTestServer(t)
	st := srv.deps.Manifest
	album := filepath.Join(cfg.LibraryRoots[0], "Artist", "Album")
	if err := os.MkdirAll(album, 0o755); err != nil {
		t.Fatal(err)
	}
	original := playerGoldenBytes(4096, 7)
	writePlayerGoldenFile(t, filepath.Join(album, "01.flac"), original)
	writePlayerGoldenFile(t, filepath.Join(album, "02.flac"), playerGoldenBytes(2048, 11))
	for _, p := range []string{"Artist/Album/01.flac", "Artist/Album/02.flac"} {
		if err := st.UpsertTrack(t.Context(), &manifest.Track{Path: p, Title: p, Codec: "FLAC",
			Size: int64(len(original)), ModTime: playerGoldenModTime}); err != nil {
			t.Fatal(err)
		}
	}
	variantsDir := cfg.Upscale.EffectiveVariantsDir(cfg.DataDir)
	sidecar := filepath.Join(variantsDir, "Artist", "Album", "01.optimized-v2-44100-16.flac")
	if err := os.MkdirAll(filepath.Dir(sidecar), 0o755); err != nil {
		t.Fatal(err)
	}
	writePlayerGoldenFile(t, sidecar, playerGoldenBytes(512, 3))
	for _, v := range []manifest.VariantRow{
		{SourcePath: "Artist/Album/01.flac", VariantID: "optimized-v2-44100-16", SidecarPath: sidecar, Format: "flac",
			SampleRate: 44100, BitsPerSample: 16, SizeBytes: 512, SourceMTimeNS: playerGoldenModTime.UnixNano(), SourceSize: int64(len(original))},
		{SourcePath: "Artist/Album/02.flac", VariantID: "optimized-v2-44100-16", SidecarPath: sidecar, Format: "flac",
			SampleRate: 44100, BitsPerSample: 16, SizeBytes: 512, SourceMTimeNS: playerGoldenModTime.UnixNano(), SourceSize: 1},
	} {
		if err := st.UpsertVariant(t.Context(), v); err != nil {
			t.Fatal(err)
		}
	}
	upstream := httptest.NewServer(http.HandlerFunc(playerGoldenUpstream))
	t.Cleanup(upstream.Close)
	u, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ok", "refused", "nonauthoritative"} {
		p := "Upstream/" + name + ".flac"
		if err := st.UpsertTrack(t.Context(), &manifest.Track{Path: p, Title: name, Codec: "FLAC", Size: 14, ModTime: playerGoldenModTime}); err != nil {
			t.Fatal(err)
		}
		if err := st.UpsertUPnPRouting(t.Context(), &manifest.UPnPRouting{SourcePath: p, ServerUDN: "uuid:golden",
			ObjectID: name, ResURL: "http://stored-host:8200/MediaItems/" + name + ".flac", LastSeenAt: playerGoldenModTime}); err != nil {
			t.Fatal(err)
		}
	}
	proxy := upnpproxy.New(playerGoldenHost{host: u.Host}, nil)
	srv.deps.ProxyUPnPAudio = func(w http.ResponseWriter, r *http.Request, rt *manifest.UPnPRouting) *RoutedAudioError {
		if err := proxy.Serve(r.Context(), w, r.Method, r.Header, rt); err != nil {
			return &RoutedAudioError{Status: err.Status, Code: err.Code, Message: err.Message}
		}
		return nil
	}
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)
	return hs.URL
}

// playerGoldenHost is the routed tracks' upstream's live host, announced
// from 127.0.0.1, where the upstream listens.
type playerGoldenHost struct{ host string }

func (h playerGoldenHost) LiveHost(string) (string, discovery.DialApproval, bool) {
	return h.host, discovery.AnnouncedFrom(&net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}), true
}

// playerGoldenUpstream is the routed tracks' upstream: a body for ok, a
// refusal carrying the bridge's own error headers for refused, and a 203.
func playerGoldenUpstream(w http.ResponseWriter, r *http.Request) {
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

// playerGoldenBytes is n bytes of a pattern seeded by seed.
func playerGoldenBytes(n int, seed byte) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i)*seed + seed
	}
	return b
}

// writePlayerGoldenFile writes b at p with playerGoldenModTime.
func writePlayerGoldenFile(t *testing.T, p string, b []byte) {
	t.Helper()
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, playerGoldenModTime, playerGoldenModTime); err != nil {
		t.Fatal(err)
	}
}

// playerBytesExchangeOf sends c from the loopback, as the console's own
// page does, and keeps its answer, its Date header checked for its form and
// kept as a placeholder.
func playerBytesExchangeOf(t *testing.T, client *http.Client, base string, c playerBytesCase) playerBytesExchange {
	t.Helper()
	req, err := http.NewRequest(c.method, base+c.target, nil)
	if err != nil {
		t.Fatalf("%s: %v", c.name, err)
	}
	req.Host = testConsoleHost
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
	header := map[string][]string{}
	for k, vs := range resp.Header {
		vs = append([]string(nil), vs...)
		if k == "Date" {
			for i, v := range vs {
				if !playerGoldenDateForm.MatchString(v) {
					t.Errorf("%s: Date %q is not an HTTP date", c.name, v)
				}
				vs[i] = "<date>"
			}
		}
		header[k] = vs
	}
	return playerBytesExchange{Name: c.name, Status: resp.StatusCode, Header: header, Body: body}
}

// comparePlayerBytesGolden compares got with the golden, or writes it where
// BRIDGE_WRITE_BYTE_ROUTE_GOLDEN is 1.
func comparePlayerBytesGolden(t *testing.T, got []playerBytesExchange) {
	t.Helper()
	if os.Getenv("BRIDGE_WRITE_BYTE_ROUTE_GOLDEN") == "1" {
		raw, err := json.MarshalIndent(got, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(playerBytesGoldenPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(playerBytesGoldenPath, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	raw, err := os.ReadFile(playerBytesGoldenPath)
	if err != nil {
		t.Fatalf("read the golden: %v", err)
	}
	var want []playerBytesExchange
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatalf("the golden does not decode: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("%d exchanges, the golden holds %d", len(got), len(want))
	}
	for i := range want {
		if d := playerBytesDiff(want[i], got[i]); d != "" {
			t.Errorf("%s: %s", want[i].Name, d)
		}
	}
}

// playerBytesDiff says how got differs from want, or "".
func playerBytesDiff(want, got playerBytesExchange) string {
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
