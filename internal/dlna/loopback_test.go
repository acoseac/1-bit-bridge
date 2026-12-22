package dlna

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// loopbackLib is the track lookup the loopback route reads: a track id to
// its file. The production adapter is the DLNA listener's manifest adapter.
type loopbackLib map[string]TrackInfo

func (l loopbackLib) GetTrackInfo(id string) (TrackInfo, bool) {
	ti, ok := l[id]
	return ti, ok
}

func (loopbackLib) CheckDataDir(string) error { return nil }

// loopbackFixture is one library root with a track inside it, a directory
// beside the root holding a file the route must never serve, and the
// handler under test.
type loopbackFixture struct {
	root    string
	outside string
	track   []byte
	secret  []byte
	lib     loopbackLib
	h       http.Handler
}

func newLoopbackFixture(t *testing.T) *loopbackFixture {
	t.Helper()
	base := t.TempDir()
	f := &loopbackFixture{
		root:    filepath.Join(base, "Music"),
		outside: filepath.Join(base, "outside"),
		track:   randomBytes(t, 64<<10),
		secret:  []byte("SECRET-OUTSIDE-THE-LIBRARY"),
		lib:     loopbackLib{},
	}
	mustMkdir(t, filepath.Join(f.root, "Artist", "Album"))
	mustMkdir(t, f.outside)
	mustWrite(t, filepath.Join(f.root, "Artist", "Album", "01.flac"), f.track)
	mustWrite(t, filepath.Join(f.outside, "secret.flac"), f.secret)
	f.add("inside", filepath.Join(f.root, "Artist", "Album", "01.flac"), ".flac")
	f.h = LoopbackFileHandler(f.lib, f.roots, serving)
	return f
}

func (f *loopbackFixture) add(id, abs, ext string) {
	f.lib[id] = TrackInfo{TrackID: id, AbsolutePath: abs, FileExtension: ext}
}

// roots is the fixture's one library root.
func (f *loopbackFixture) roots() []string { return []string{f.root} }

// hooked is the fixture's handler with a hook in each race window: before
// the open, after it, and before the identity check.
func (f *loopbackFixture) hooked(beforeOpen, afterOpen, beforeConfirm func()) *loopbackHandler {
	return &loopbackHandler{lib: f.lib, roots: f.roots, enabled: serving,
		beforeOpen: beforeOpen, afterOpen: afterOpen, beforeConfirm: beforeConfirm}
}

// serving is the route's enabled answer while output.mpd resolves on.
func serving() bool { return true }

func randomBytes(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	// Every byte value appears, so a transform of any of them shows.
	for i := 0; i < 256 && i < n; i++ {
		b[i] = byte(i)
	}
	return b
}

func mustMkdir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
}

func mustWrite(t *testing.T, path string, b []byte) {
	t.Helper()
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func mustSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("cannot create a symlink here: %v", err)
	}
}

// loopbackGet sends one request through the handler from remote. The Host
// is 127.0.0.1:7791 unless hdr names another.
func loopbackGet(h http.Handler, method, path, remote string, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "http://127.0.0.1:7791"+path, nil)
	req.RemoteAddr = remote
	for k, v := range hdr {
		if k == "Host" {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// assertRefusal requires a typed refusal: the status, a JSON body whose
// error is code, a message, and none of the bytes the route must not serve.
func assertRefusal(t *testing.T, rec *httptest.ResponseRecorder, status int, code string, never ...[]byte) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status %d, want %d (body %q)", rec.Code, status, short(rec.Body.String()))
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("content type %q, want application/json", ct)
	}
	var body struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("refusal is not JSON: %v (%q)", err, short(rec.Body.String()))
	}
	if body.Error != code || body.Message == "" {
		t.Fatalf("refusal %+v, want error %q with a message", body, code)
	}
	for _, b := range never {
		if strings.Contains(rec.Body.String(), string(b)) {
			t.Fatalf("refusal carried bytes it must not serve")
		}
	}
}

// TestLoopbackRouteRefusesARemoteThatIsNotLoopback is the defence for a
// listener that is ever bound beyond loopback: the handler itself refuses
// a request whose remote address is not this host's loopback.
func TestLoopbackRouteRefusesARemoteThatIsNotLoopback(t *testing.T) {
	f := newLoopbackFixture(t)
	for _, remote := range []string{
		"192.168.1.20:50000",
		"10.0.0.8:1234",
		"100.101.102.103:41641",
		"[fd7a:115c:a1e0::1]:41641",
		"[fe80::1%en0]:5000",
		"[2001:db8::7]:443",
		"0.0.0.0:1",
		"[::]:1",
		"",
		"not-an-address",
		"localhost:1",
	} {
		t.Run(remote, func(t *testing.T) {
			rec := loopbackGet(f.h, http.MethodGet, "/dlna/file/inside", remote, nil)
			assertRefusal(t, rec, http.StatusForbidden, "loopback_only", f.track[:256])
		})
	}
	for _, remote := range []string{"127.0.0.1:50000", "127.0.0.2:9", "[::1]:50000", "[::ffff:127.0.0.1]:1"} {
		t.Run(remote, func(t *testing.T) {
			rec := loopbackGet(f.h, http.MethodGet, "/dlna/file/inside", remote, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d from %s, want 200 (%q)", rec.Code, remote, short(rec.Body.String()))
			}
		})
	}
}

// TestLoopbackRouteServesOnlyWhileOutputIsOn: the route asks on every
// request whether output.mpd resolves on now, so a route that started
// while it did refuses once it does not, with a typed not_serving for
// every path and method and no byte of a track, and serves again once
// output.mpd is back on. The listener stays up throughout. Who asked is
// judged first, and a route given nothing to ask serves nothing.
func TestLoopbackRouteServesOnlyWhileOutputIsOn(t *testing.T) {
	f := newLoopbackFixture(t)
	var on atomic.Bool
	on.Store(true)
	srv := NewLoopbackServer(LoopbackConfig{Library: f.lib, Roots: f.roots, Enabled: on.Load, Port: 0})
	if err := srv.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = srv.Stop(context.Background()) })
	track := srv.BaseURL() + "/dlna/file/inside"
	requireServed(t, track, f.track)

	on.Store(false)
	status, body := serverGet(t, track)
	if status != http.StatusNotFound || refusalCode(body) != "not_serving" || strings.Contains(string(body), string(f.track[:256])) {
		t.Fatalf("output off: status %d, %q", status, short(string(body)))
	}
	h := LoopbackFileHandler(f.lib, f.roots, on.Load)
	for _, req := range [][2]string{
		{http.MethodGet, "/dlna/file/inside"},
		{http.MethodHead, "/dlna/file/inside"},
		{http.MethodGet, "/dlna/file/"},
		{http.MethodPost, "/dlna/file/inside"},
	} {
		rec := loopbackGet(h, req[0], req[1], "127.0.0.1:1", nil)
		assertRefusal(t, rec, http.StatusNotFound, "not_serving", f.track[:256])
	}
	rec := loopbackGet(h, http.MethodGet, "/dlna/file/inside", "192.168.1.20:5000", nil)
	assertRefusal(t, rec, http.StatusForbidden, "loopback_only")

	on.Store(true)
	requireServed(t, track, f.track)

	rec = loopbackGet(LoopbackFileHandler(f.lib, f.roots, nil), http.MethodGet, "/dlna/file/inside", "127.0.0.1:1", nil)
	assertRefusal(t, rec, http.StatusNotFound, "not_serving", f.track[:256])
}

// TestLoopbackRouteAnswersOnlyALoopbackHost: a page a browser loads from a
// name its author controls can re-point that name at 127.0.0.1 (DNS
// rebinding), and the browser then asks the route from loopback with the
// page's name as the Host. The route answers only a Host of 127.0.0.1,
// [::1] or localhost, with any port or none, and says nothing else first,
// not even whether it is serving.
func TestLoopbackRouteAnswersOnlyALoopbackHost(t *testing.T) {
	f := newLoopbackFixture(t)
	off := LoopbackFileHandler(f.lib, f.roots, func() bool { return false })
	for _, host := range []string{
		"evil.example:7791", "evil.example", "127.0.0.1.nip.io:7791", "localhost.evil.example:7791",
		"192.168.1.42:7791", "127.0.0.2:7791", "[::ffff:127.0.0.1]:7791", "::1", "",
	} {
		hdr := map[string]string{"Host": host}
		assertRefusal(t, loopbackGet(f.h, http.MethodGet, "/dlna/file/inside", "127.0.0.1:50000", hdr),
			http.StatusForbidden, "loopback_host_only", f.track[:256])
		assertRefusal(t, loopbackGet(off, http.MethodGet, "/dlna/file/inside", "127.0.0.1:50000", hdr),
			http.StatusForbidden, "loopback_host_only")
	}
	for _, host := range []string{"127.0.0.1:7791", "localhost:7791", "[::1]:7791", "127.0.0.1", "localhost", "[::1]", "LocalHost:7791"} {
		rec := loopbackGet(f.h, http.MethodGet, "/dlna/file/inside", "127.0.0.1:50000", map[string]string{"Host": host})
		if rec.Code != http.StatusOK || string(rec.Body.Bytes()) != string(f.track) {
			t.Errorf("Host %q: status %d (%q)", host, rec.Code, short(rec.Body.String()))
		}
	}
}

// TestLoopbackRouteRefusesAForwardedRequest: a request a proxy forwarded
// came from beyond this host, whatever its remote address says. One that
// carries Forwarded, X-Forwarded-For, X-Forwarded-Host or X-Real-IP, even
// empty, is refused, through a real listener as through the handler.
func TestLoopbackRouteRefusesAForwardedRequest(t *testing.T) {
	f := newLoopbackFixture(t)
	srv := NewLoopbackServer(LoopbackConfig{Library: f.lib, Roots: f.roots, Enabled: serving, Port: 0})
	if err := srv.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = srv.Stop(context.Background()) })
	for _, name := range []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Real-IP"} {
		for _, value := range []string{"for=192.168.1.20", "192.168.1.20", ""} {
			rec := loopbackGet(f.h, http.MethodGet, "/dlna/file/inside", "127.0.0.1:50000", map[string]string{name: value})
			assertRefusal(t, rec, http.StatusForbidden, "forwarded_request", f.track[:256])
		}
		status, body := serverGet(t, srv.BaseURL()+"/dlna/file/inside", name, "192.168.1.20")
		if status != http.StatusForbidden || refusalCode(body) != "forwarded_request" {
			t.Errorf("%s through the listener: status %d, %q", name, status, short(string(body)))
		}
	}
	requireServed(t, srv.BaseURL()+"/dlna/file/inside", f.track)
}

// serverGet fetches url from a real listener, with each name and value
// pair in header set on the request: the status and the body.
func serverGet(t *testing.T, url string, header ...string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := loopbackClient().Do(req)
	if err != nil {
		t.Fatalf("get %s: %v", url, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s: %v", url, err)
	}
	return resp.StatusCode, body
}

// requireServed requires url to answer 200 with want, byte for byte.
func requireServed(t *testing.T, url string, want []byte) {
	t.Helper()
	status, body := serverGet(t, url)
	if status != http.StatusOK || string(body) != string(want) {
		t.Fatalf("%s: status %d, %d bytes of %d (%q)", url, status, len(body), len(want), short(string(body)))
	}
}

// refusalCode is a refusal body's error code, "" when it is not one.
func refusalCode(body []byte) string {
	var refusal struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(body, &refusal)
	return refusal.Error
}

// TestLoopbackRouteServesTheFileUnaltered: the bytes are the file's, whole
// or by range, and HEAD sends none. No transcoding, ever.
func TestLoopbackRouteServesTheFileUnaltered(t *testing.T) {
	f := newLoopbackFixture(t)
	mpd := map[string]string{"User-Agent": "Music Player Daemon 0.24.0"}

	rec := loopbackGet(f.h, http.MethodGet, "/dlna/file/inside", "127.0.0.1:1", mpd)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d (%q)", rec.Code, short(rec.Body.String()))
	}
	if got := rec.Body.Bytes(); string(got) != string(f.track) {
		t.Fatalf("body is %d bytes and differs from the %d-byte file", len(got), len(f.track))
	}
	if got := rec.Header().Get("Content-Length"); got != strconv.Itoa(len(f.track)) {
		t.Fatalf("content length %q", got)
	}
	if got := rec.Header().Get("Accept-Ranges"); got != "bytes" {
		t.Fatalf("accept-ranges %q", got)
	}
	// The serving half is the DLNA file route's: MPD gets the same type it
	// gets from the LAN listener.
	if got, want := rec.Header().Get("Content-Type"), dlnaRouteContentType(f.lib["inside"], mpd["User-Agent"]); got != want || got == "" {
		t.Fatalf("content type %q, the DLNA route sends %q", got, want)
	}
	requireRangesServed(t, f)
	requireHeadSendsNoBody(t, f)
}

// dlnaRouteContentType is the type the DLNA listener's file route sends
// for ti to a client that names itself userAgent.
func dlnaRouteContentType(ti TrackInfo, userAgent string) string {
	ref := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/dlna/file/"+ti.TrackID, nil)
	req.Header.Set("User-Agent", userAgent)
	FileHandler(newTestLib(ti), nil, nil, nil)(ref, req)
	return ref.Header().Get("Content-Type")
}

// requireRangesServed requires each range of the fixture's track to be
// answered 206 with exactly those bytes and a Content-Range.
func requireRangesServed(t *testing.T, f *loopbackFixture) {
	t.Helper()
	for _, tc := range []struct {
		rng  string
		want []byte
	}{
		{"bytes=10-19", f.track[10:20]},
		{"bytes=0-0", f.track[0:1]},
		{"bytes=-5", f.track[len(f.track)-5:]},
		{"bytes=65000-", f.track[65000:]},
	} {
		rec := loopbackGet(f.h, http.MethodGet, "/dlna/file/inside", "[::1]:1", map[string]string{"Range": tc.rng})
		if rec.Code != http.StatusPartialContent || rec.Header().Get("Content-Range") == "" {
			t.Fatalf("%s: status %d, content range %q", tc.rng, rec.Code, rec.Header().Get("Content-Range"))
		}
		if string(rec.Body.Bytes()) != string(tc.want) {
			t.Fatalf("%s: wrong bytes", tc.rng)
		}
	}
}

// requireHeadSendsNoBody requires HEAD of the fixture's track to answer
// 200 with its length and no byte of it.
func requireHeadSendsNoBody(t *testing.T, f *loopbackFixture) {
	t.Helper()
	head := loopbackGet(f.h, http.MethodHead, "/dlna/file/inside", "127.0.0.1:1", nil)
	if head.Code != http.StatusOK || head.Body.Len() != 0 {
		t.Fatalf("HEAD status %d body %d bytes", head.Code, head.Body.Len())
	}
	if got := head.Header().Get("Content-Length"); got != strconv.Itoa(len(f.track)) {
		t.Fatalf("HEAD content length %q", got)
	}
}

// TestLoopbackRouteConfinesToTheLibraryRoots: a file outside every root, a
// symlink out of a root, and a path with `..` are refused, by the id the
// client names and by the path the index holds. A link that stays inside
// a root, and a root that is itself a link, are served.
func TestLoopbackRouteConfinesToTheLibraryRoots(t *testing.T) {
	f := newLoopbackFixture(t)
	secret := filepath.Join(f.outside, "secret.flac")

	// The index holds a path outside every root: a row the roots no longer
	// cover, or one that never should have been there.
	f.add("outside", secret, ".flac")
	// The index holds a path whose `..` leaves the root. Joined by hand:
	// filepath.Join would clean the `..` away.
	sep := string(filepath.Separator)
	f.add("dotdot", strings.Join([]string{f.root, "Artist", "..", "..", "outside", "secret.flac"}, sep), ".flac")

	links := runtime.GOOS != "windows"
	if links {
		// A file in the root that links out of it.
		mustSymlink(t, secret, filepath.Join(f.root, "Artist", "Album", "02.flac"))
		f.add("link-out", filepath.Join(f.root, "Artist", "Album", "02.flac"), ".flac")
		// A directory in the root that links out of it.
		mustSymlink(t, f.outside, filepath.Join(f.root, "jump"))
		f.add("dir-link-out", filepath.Join(f.root, "jump", "secret.flac"), ".flac")
		// The link itself, which names a directory outside: judged before
		// it is opened, so it is outside_library, never not_a_file.
		f.add("link-to-dir-out", filepath.Join(f.root, "jump"), ".flac")
		// A relative link out.
		mustSymlink(t, filepath.Join("..", "..", "..", "outside", "secret.flac"),
			filepath.Join(f.root, "Artist", "Album", "03.flac"))
		f.add("relative-link-out", filepath.Join(f.root, "Artist", "Album", "03.flac"), ".flac")
		// A link that stays inside the root is served.
		mustSymlink(t, filepath.Join(f.root, "Artist", "Album", "01.flac"), filepath.Join(f.root, "alias.flac"))
		f.add("link-in", filepath.Join(f.root, "alias.flac"), ".flac")
	}

	for _, id := range []string{"outside", "dotdot", "link-out", "dir-link-out", "link-to-dir-out", "relative-link-out"} {
		if _, ok := f.lib[id]; !ok {
			continue
		}
		t.Run("index "+id, func(t *testing.T) {
			rec := loopbackGet(f.h, http.MethodGet, "/dlna/file/"+id, "127.0.0.1:1", nil)
			assertRefusal(t, rec, http.StatusForbidden, "outside_library", f.secret)
		})
	}
	if links {
		rec := loopbackGet(f.h, http.MethodGet, "/dlna/file/link-in", "127.0.0.1:1", nil)
		if rec.Code != http.StatusOK || string(rec.Body.Bytes()) != string(f.track) {
			t.Fatalf("a link inside the root: status %d", rec.Code)
		}
	}

	// What the client names is a track id, one path segment, never a path.
	for _, path := range []string{
		"/dlna/file/..",
		"/dlna/file/../../outside/secret.flac",
		"/dlna/file/%2e%2e/%2e%2e/outside/secret.flac",
		"/dlna/file/..%2f..%2foutside%2fsecret.flac",
		"/dlna/file/" + strings.TrimPrefix(filepath.ToSlash(secret), "/"),
		"/dlna/file//" + strings.TrimPrefix(filepath.ToSlash(secret), "/"),
		"/dlna/file/inside/../outside",
		"/dlna/file/inside/..",
		"/dlna/file/inside/extra",
		"/dlna/file/inside%2f..%2f..",
	} {
		t.Run("url "+path, func(t *testing.T) {
			// The raw request target, as a client sends it: nothing on the
			// way to the handler removes a dot segment (the server mounts no
			// ServeMux, which would clean and redirect).
			rec := loopbackGet(f.h, http.MethodGet, path, "127.0.0.1:1", nil)
			assertRefusal(t, rec, http.StatusNotFound, "not_found", f.secret)
		})
	}

	if links {
		t.Run("a root that is itself a link", func(t *testing.T) {
			linkedRoot := filepath.Join(filepath.Dir(f.root), "MusicLink")
			mustSymlink(t, f.root, linkedRoot)
			lib := loopbackLib{"via-link": {
				TrackID: "via-link", FileExtension: ".flac",
				AbsolutePath: filepath.Join(linkedRoot, "Artist", "Album", "01.flac"),
			}}
			h := LoopbackFileHandler(lib, func() []string { return []string{linkedRoot} }, serving)
			rec := loopbackGet(h, http.MethodGet, "/dlna/file/via-link", "127.0.0.1:1", nil)
			if rec.Code != http.StatusOK || string(rec.Body.Bytes()) != string(f.track) {
				t.Fatalf("status %d (%q)", rec.Code, short(rec.Body.String()))
			}
		})
	}

	t.Run("no roots serve nothing", func(t *testing.T) {
		h := LoopbackFileHandler(f.lib, func() []string { return nil }, serving)
		rec := loopbackGet(h, http.MethodGet, "/dlna/file/inside", "127.0.0.1:1", nil)
		assertRefusal(t, rec, http.StatusForbidden, "outside_library", f.track[:256])
	})
}

// TestLoopbackRouteRefusesALinkSwappedAfterTheCheck: a link that points
// inside a root when the route judges it, and out of the roots when the
// route opens it, is refused. The request is parked between the two.
func TestLoopbackRouteRefusesALinkSwappedAfterTheCheck(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("swaps a symlink in place")
	}
	f := newLoopbackFixture(t)
	link := filepath.Join(f.root, "Artist", "Album", "swap.flac")
	mustSymlink(t, filepath.Join(f.root, "Artist", "Album", "01.flac"), link)
	f.add("swap", link, ".flac")
	swapped := false
	h := f.hooked(func() {
		if err := os.Remove(link); err != nil {
			t.Errorf("remove the link: %v", err)
		}
		if err := os.Symlink(filepath.Join(f.outside, "secret.flac"), link); err != nil {
			t.Errorf("swap the link: %v", err)
		}
		swapped = true
	}, nil, nil)
	rec := loopbackGet(h, http.MethodGet, "/dlna/file/swap", "127.0.0.1:1", nil)
	if !swapped {
		t.Fatal("the request never reached the open")
	}
	assertRefusal(t, rec, http.StatusForbidden, "outside_library", f.secret)
}

// TestLoopbackRouteRefusesADirectorySwappedAfterTheCheck: a directory on
// the track's path that is replaced, after the route judged the path, by
// a link to a directory outside the roots is refused. The open and a stat
// of the path judged earlier both follow the new link, so the identity
// check alone sees one file twice; the path is resolved again after the
// open.
func TestLoopbackRouteRefusesADirectorySwappedAfterTheCheck(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("swaps a directory for a symlink in place")
	}
	f := newLoopbackFixture(t)
	album := filepath.Join(f.root, "Artist", "Album")
	decoy := filepath.Join(f.outside, "Album")
	mustMkdir(t, decoy)
	mustWrite(t, filepath.Join(decoy, "01.flac"), f.secret)
	swapped := false
	h := f.hooked(func() {
		if err := os.Rename(album, album+".real"); err != nil {
			t.Errorf("move the album aside: %v", err)
		}
		if err := os.Symlink(decoy, album); err != nil {
			t.Errorf("link the album out: %v", err)
		}
		swapped = true
	}, nil, nil)
	rec := loopbackGet(h, http.MethodGet, "/dlna/file/inside", "127.0.0.1:1", nil)
	if !swapped {
		t.Fatal("the request never reached the open")
	}
	assertRefusal(t, rec, http.StatusForbidden, "outside_library", f.secret)
}

// TestLoopbackRouteRefusesADirectorySwappedBackAfterTheOpen: the link out
// is in place for the open and gone again for the second resolution, which
// then reads as inside. The file that opened is not the file that path
// names now, and it is refused.
func TestLoopbackRouteRefusesADirectorySwappedBackAfterTheOpen(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("swaps a directory for a symlink in place")
	}
	f := newLoopbackFixture(t)
	album := filepath.Join(f.root, "Artist", "Album")
	decoy := filepath.Join(f.outside, "Album")
	mustMkdir(t, decoy)
	mustWrite(t, filepath.Join(decoy, "01.flac"), f.secret)
	steps := 0
	h := f.hooked(func() {
		if err := os.Rename(album, album+".real"); err != nil {
			t.Errorf("move the album aside: %v", err)
		}
		if err := os.Symlink(decoy, album); err != nil {
			t.Errorf("link the album out: %v", err)
		}
		steps++
	}, func() {
		if err := os.Remove(album); err != nil {
			t.Errorf("remove the link: %v", err)
		}
		if err := os.Rename(album+".real", album); err != nil {
			t.Errorf("put the album back: %v", err)
		}
		steps++
	}, nil)
	rec := loopbackGet(h, http.MethodGet, "/dlna/file/inside", "127.0.0.1:1", nil)
	if steps != 2 {
		t.Fatalf("the request took %d of the two swaps", steps)
	}
	assertRefusal(t, rec, http.StatusForbidden, "outside_library", f.secret)
}

// TestLoopbackRouteRefusesASwapInEveryWindow: the link out is in place for
// the open, gone for the second resolution, and back for the identity
// check. The check walks the path inside the root it matched, where a link
// that is absolute or that climbs out does not resolve, so the file that
// opened is never confirmed by a path that leaves the root.
func TestLoopbackRouteRefusesASwapInEveryWindow(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("swaps a directory for a symlink in place")
	}
	for _, kind := range []string{"absolute", "relative"} {
		t.Run(kind, func(t *testing.T) {
			f := newLoopbackFixture(t)
			album := filepath.Join(f.root, "Artist", "Album")
			decoy := filepath.Join(f.outside, "Album")
			mustMkdir(t, decoy)
			mustWrite(t, filepath.Join(decoy, "01.flac"), f.secret)
			target := decoy
			if kind == "relative" {
				// From Music/Artist: up to the parent of Music, then outside.
				target = filepath.Join("..", "..", "outside", "Album")
			}
			linkOut := func() {
				if err := os.Rename(album, album+".real"); err != nil {
					t.Errorf("move the album aside: %v", err)
				}
				if err := os.Symlink(target, album); err != nil {
					t.Errorf("link the album out: %v", err)
				}
			}
			putBack := func() {
				if err := os.Remove(album); err != nil {
					t.Errorf("remove the link: %v", err)
				}
				if err := os.Rename(album+".real", album); err != nil {
					t.Errorf("put the album back: %v", err)
				}
			}
			steps := 0
			h := f.hooked(func() { linkOut(); steps++ }, func() { putBack(); steps++ }, func() { linkOut(); steps++ })
			rec := loopbackGet(h, http.MethodGet, "/dlna/file/inside", "127.0.0.1:1", nil)
			if steps != 3 {
				t.Fatalf("the request took %d of the three swaps", steps)
			}
			assertRefusal(t, rec, http.StatusForbidden, "outside_library", f.secret)
		})
	}
}

// TestLoopbackRouteListsNothing: the file route is the only route, and it
// serves one file by id. No directory, no description, no control.
func TestLoopbackRouteListsNothing(t *testing.T) {
	f := newLoopbackFixture(t)
	for _, path := range []string{
		"/",
		"/dlna",
		"/dlna/",
		"/dlna/file",
		"/dlna/file/",
		"/dlna/description.xml",
		"/dlna/cds/control",
		"/dlna/silence.wav",
		"/dlna/artwork/abc",
		"/v1/list",
		"/v1/download?path=Artist/Album/01.flac",
		"/Artist/Album/01.flac",
	} {
		t.Run(path, func(t *testing.T) {
			rec := loopbackGet(f.h, http.MethodGet, path, "127.0.0.1:1", nil)
			assertRefusal(t, rec, http.StatusNotFound, "not_found", f.track[:256])
		})
	}
}

// TestLoopbackRouteServesNoVariantAndNoRoutedTrack: the route serves the
// library's own files. A rendition is not one, and neither is a track the
// bridge proxies from an upstream server.
func TestLoopbackRouteServesNoVariantAndNoRoutedTrack(t *testing.T) {
	f := newLoopbackFixture(t)
	sidecar := filepath.Join(t.TempDir(), "x.flac")
	mustWrite(t, sidecar, []byte("RENDITION"))
	ti := f.lib["inside"]
	ti.Variants = []VariantInfo{{VariantID: "v1", AbsolutePath: sidecar, FileExtension: ".flac"}}
	f.lib["inside"] = ti
	f.lib["routed"] = TrackInfo{TrackID: "routed", RelativePath: "2go/a.flac", FileExtension: ".flac"}

	rec := loopbackGet(f.h, http.MethodGet, "/dlna/file/inside/variant-v1.flac", "127.0.0.1:1", nil)
	assertRefusal(t, rec, http.StatusNotFound, "not_found", []byte("RENDITION"))
	rec = loopbackGet(f.h, http.MethodGet, "/dlna/file/routed", "127.0.0.1:1", nil)
	assertRefusal(t, rec, http.StatusNotFound, "not_found")
}

// TestLoopbackRouteServesNoCorrectionFile: MPD's WavPack plugin asks for a
// hybrid stream's correction file at the stream's URI with "c" appended. The
// route serves a track's own file by its id alone, so that URI names no
// track and is refused, and the correction file beside the .wv is never
// served: MPD decodes the hybrid stream lossy, as the output reading says
// (internal/api's TestAHybridMPDFetchesThroughTheLoopbackRouteIsLossy; round
// 2 of backlog B489).
func TestLoopbackRouteServesNoCorrectionFile(t *testing.T) {
	f := newLoopbackFixture(t)
	wv := filepath.Join(f.root, "Artist", "Album", "02.wv")
	correction := []byte("THE-CORRECTION-FILE")
	mustWrite(t, wv, f.track)
	mustWrite(t, wv+"c", correction)
	f.add("hybrid", wv, ".wv")

	if rec := loopbackGet(f.h, http.MethodGet, "/dlna/file/hybrid", "127.0.0.1:1", nil); rec.Code != http.StatusOK {
		t.Fatalf("the hybrid stream itself: status %d, want 200", rec.Code)
	}
	rec := loopbackGet(f.h, http.MethodGet, "/dlna/file/hybridc", "127.0.0.1:1", nil)
	assertRefusal(t, rec, http.StatusNotFound, "not_found", correction)
}

// TestLoopbackRouteRefusesOtherMethods: GET and HEAD only.
func TestLoopbackRouteRefusesOtherMethods(t *testing.T) {
	f := newLoopbackFixture(t)
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodOptions, "SUBSCRIBE"} {
		t.Run(m, func(t *testing.T) {
			rec := loopbackGet(f.h, m, "/dlna/file/inside", "127.0.0.1:1", nil)
			assertRefusal(t, rec, http.StatusMethodNotAllowed, "method_not_allowed", f.track[:256])
			if got := rec.Header().Get("Allow"); got != "GET, HEAD" {
				t.Fatalf("Allow %q", got)
			}
		})
	}
}

// TestLoopbackRouteRefusesWhatIsNotAFile: a directory at a track's path,
// and a file that is gone, are refused by type.
func TestLoopbackRouteRefusesWhatIsNotAFile(t *testing.T) {
	f := newLoopbackFixture(t)
	f.add("dir", filepath.Join(f.root, "Artist"), ".flac")
	f.add("gone", filepath.Join(f.root, "Artist", "Album", "99.flac"), ".flac")
	rec := loopbackGet(f.h, http.MethodGet, "/dlna/file/dir", "127.0.0.1:1", nil)
	assertRefusal(t, rec, http.StatusNotFound, "not_a_file")
	rec = loopbackGet(f.h, http.MethodGet, "/dlna/file/gone", "127.0.0.1:1", nil)
	assertRefusal(t, rec, http.StatusNotFound, "not_found")
}

// TestLoopbackServerBindsOnlyLoopback: every address the server listens on
// is a loopback address, the base URL names 127.0.0.1, and a real request
// through it is served.
func TestLoopbackServerBindsOnlyLoopback(t *testing.T) {
	f := newLoopbackFixture(t)
	srv := NewLoopbackServer(LoopbackConfig{Library: f.lib, Roots: f.roots, Enabled: serving, Port: 0})
	if err := srv.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = srv.Stop(context.Background()) })
	addrs := srv.Addrs()
	if len(addrs) == 0 {
		t.Fatal("no listener")
	}
	port := ""
	for _, a := range addrs {
		tcp, ok := a.(*net.TCPAddr)
		if !ok || !tcp.IP.IsLoopback() {
			t.Fatalf("listens on %v, which is not loopback", a)
		}
		p := strconv.Itoa(tcp.Port)
		if port != "" && p != port {
			t.Fatalf("two ports: %s and %s", port, p)
		}
		port = p
	}
	if got, want := srv.BaseURL(), "http://127.0.0.1:"+port; got != want {
		t.Fatalf("base URL %q, want %q", got, want)
	}
	for _, a := range addrs {
		url := "http://" + a.String() + "/dlna/file/inside"
		resp, err := loopbackClient().Get(url)
		if err != nil {
			t.Fatalf("get %s: %v", url, err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK || string(body) != string(f.track) {
			t.Fatalf("%s: status %d, %d bytes, err %v", url, resp.StatusCode, len(body), err)
		}
	}
}

// TestLoopbackServerStopsWithTheServer: Stop ends a body still streaming
// and closes the port.
func TestLoopbackServerStopsWithTheServer(t *testing.T) {
	f := newLoopbackFixture(t)
	big := filepath.Join(f.root, "big.dsf")
	file, err := os.Create(big)
	if err != nil {
		t.Fatal(err)
	}
	const size = 64 << 20
	if err := file.Truncate(size); err != nil {
		t.Fatal(err)
	}
	file.Close()
	f.add("big", big, ".dsf")

	srv := NewLoopbackServer(LoopbackConfig{Library: f.lib, Roots: f.roots, Enabled: serving, Port: 0})
	if err := srv.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			_ = srv.Stop(context.Background())
		}
	})
	listeners := append([]net.Listener(nil), srv.lns...)
	base := srv.BaseURL()
	// The listeners observed after Stop must include the one clients reach
	// (BaseURL), or the check below could pass over an empty or unrelated
	// set. One listener on a host without IPv6 loopback, two otherwise.
	if len(listeners) == 0 {
		t.Fatal("the server recorded no listeners")
	}
	served := false
	for _, l := range listeners {
		if l.Addr().String() == strings.TrimPrefix(base, "http://") {
			served = true
		}
	}
	if !served {
		t.Fatalf("BaseURL %s is not among the recorded listeners", base)
	}
	resp, err := loopbackClient().Get(base + "/dlna/file/big")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	defer resp.Body.Close()
	one := make([]byte, 1)
	if _, err := io.ReadFull(resp.Body, one); err != nil {
		t.Fatalf("first byte: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // no grace: Stop must close the stream, not wait for it
	_ = srv.Stop(ctx)
	stopped = true

	n, rerr := io.Copy(io.Discard, resp.Body)
	if n+1 >= size && rerr == nil {
		t.Fatalf("the stream ran to its end after Stop (%d bytes)", n+1)
	}
	// Observe both original sockets; their port can already belong to
	// another test after Stop. Keep the stream-termination check above too.
	for _, l := range listeners {
		_ = l.(*net.TCPListener).SetDeadline(time.Now().Add(5 * time.Second))
		if c, err := l.Accept(); !errors.Is(err, net.ErrClosed) {
			if c != nil {
				_ = c.Close()
			}
			t.Errorf("listener %s after Stop: Accept = %v, want net.ErrClosed", l.Addr(), err)
		}
	}
}

// short keeps a failure message readable when the body is a track.
func short(s string) string {
	if len(s) > 80 {
		return s[:80] + "…"
	}
	return s
}

// loopbackClient keeps its own transport so a closed connection from one
// test is never handed to another (backlog B456).
func loopbackClient() *http.Client {
	return &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
}
