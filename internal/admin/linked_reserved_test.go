package admin

import (
	"net/http"
	"strings"
	"testing"
)

// TestTheConsoleRegistersNoLinkedRoute: the shared listening state
// contract (B1041) reserves the console's linked routes and registers none.
// No pattern admin.go hands its mux names a path under /api/linked/, and
// the real handler answers each reserved route, from the loopback listener
// with a loopback Host, with the console's catch-all 404 (`not_found`, "no
// such endpoint"), the answer a path no route takes gets.
func TestTheConsoleRegistersNoLinkedRoute(t *testing.T) {
	src := readFile(t, "admin.go")
	patterns := 0
	for _, line := range strings.Split(src, "\n") {
		const marker = `mux.HandleFunc("`
		i := strings.Index(line, marker)
		if i < 0 {
			continue
		}
		rest := line[i+len(marker):]
		end := strings.IndexByte(rest, '"')
		if end < 0 {
			continue
		}
		patterns++
		pattern := rest[:end]
		if _, p, ok := strings.Cut(pattern, " "); ok {
			pattern = p
		}
		if strings.HasPrefix(pattern, "/api/linked/") {
			t.Errorf("admin.go registers %q under the reserved /api/linked/", rest[:end])
		}
	}
	if patterns < 50 {
		t.Fatalf("found %d mux patterns in admin.go; the scan is broken and this test would pass vacuously", patterns)
	}

	srv, _, _ := newTestServer(t)
	h := srv.Handler()
	for _, rt := range []struct{ method, path string }{
		{http.MethodGet, "/api/linked/membership"},
		{http.MethodGet, "/api/linked/inventory"},
		{http.MethodGet, "/api/linked/changes?cursor=c1"},
		{http.MethodGet, "/api/linked/history?cursor=c1"},
		{http.MethodGet, "/api/linked/favorites"},
		{http.MethodGet, "/api/linked/playlists"},
		{http.MethodGet, "/api/linked/playlists/0f8fad5b-d9cb-469f-a165-70867728950e"},
		{http.MethodGet, "/api/linked/mappings"},
		{http.MethodPost, "/api/linked/operations"},
	} {
		var body any
		if rt.method == http.MethodPost {
			body = map[string]any{}
		}
		var out struct {
			Error   string `json:"error"`
			Message string `json:"message"`
		}
		code := doJSON(t, h, rt.method, rt.path, body, &out)
		if code != http.StatusNotFound || out.Error != "not_found" || out.Message != "no such endpoint" {
			t.Errorf("%s %s = %d %+v, want the catch-all 404 not_found", rt.method, rt.path, code, out)
		}
	}
}
