package admin

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// framing is what an answer says of who may show it in a frame: its
// Content-Security-Policy and its X-Frame-Options.
type framing struct{ policy, option string }

var (
	// framedByTheConsole is a page's: no other site may frame it.
	framedByTheConsole = framing{"frame-ancestors 'self'", "SAMEORIGIN"}
	// framedByNobody is the sign-in pages' and the home-network socket's.
	framedByNobody = framing{"frame-ancestors 'none'", "DENY"}
)

// requireFraming fails the test unless h holds each of want's two headers
// once, with want's value.
func requireFraming(t *testing.T, what string, h http.Header, want framing) {
	t.Helper()
	if got := h.Values("Content-Security-Policy"); !slices.Equal(got, []string{want.policy}) {
		t.Errorf("%s: Content-Security-Policy %q, want %q once", what, got, want.policy)
	}
	if got := h.Values("X-Frame-Options"); !slices.Equal(got, []string{want.option}) {
		t.Errorf("%s: X-Frame-Options %q, want %q once", what, got, want.option)
	}
}

// loopbackGet asks srv's own handler for path as a browser on the bridge's
// machine does, for the part that a move inside the console asks for where
// part says so.
func loopbackGet(srv *Server, path string, part bool) *http.Response {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.RemoteAddr = "127.0.0.1:54321"
	req.Host = testConsoleHost
	if part {
		req.Header.Set("X-Bridge-Partial", "1")
	}
	rw := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rw, req)
	return rw.Result()
}

// TestEveryPageSaysOnceThatNoOtherSiteMayFrameIt asks a loopback console for
// each page it has, whole and as a part, for one it doesn't have, and for one
// without a template.
func TestEveryPageSaysOnceThatNoOtherSiteMayFrameIt(t *testing.T) {
	srv, _, _ := newTestServer(t)
	const noSuchPage = "/no/such/page"
	paths := append([]string{
		"/", "/stats", "/library", "/library/duplicates", "/upload", "/cloud", "/jobs",
		"/devices", "/upnp", "/history", "/settings", "/diagnostics", "/output", noSuchPage,
	}, playerRoutes...)
	drawn := map[string]bool{}
	for _, route := range paths {
		path := strings.NewReplacer("{id}", "1", "{slug}", "1").Replace(route)
		want := http.StatusOK
		if path == noSuchPage {
			want = http.StatusNotFound
		}
		for _, part := range []bool{false, true} {
			resp := loopbackGet(srv, path, part)
			what := fmt.Sprintf("%s, a part of it %t", path, part)
			if resp.StatusCode != want {
				t.Errorf("%s: status %d, want %d", what, resp.StatusCode, want)
			}
			requireFraming(t, what, resp.Header, framedByTheConsole)
			if part {
				drawn[resp.Header.Get("X-Bridge-Active")] = true
			}
		}
	}
	for name := range pages {
		if !drawn[name] {
			t.Errorf("no path of this test draws the page %q: add it", name)
		}
	}

	rw := httptest.NewRecorder()
	srv.renderPageStatus(rw, httptest.NewRequest(http.MethodGet, "/", nil), "no-such-template", http.StatusOK, nil)
	if rw.Code != http.StatusInternalServerError {
		t.Errorf("a page without a template: status %d, want 500", rw.Code)
	}
	requireFraming(t, "a page without a template", rw.Result().Header, framedByTheConsole)
}

// TestAPageKeepsWhatItsAnswerAlreadySaysOfFrames: a page gives each of the two
// headers only where its answer has none, in either mode.
func TestAPageKeepsWhatItsAnswerAlreadySaysOfFrames(t *testing.T) {
	for _, public := range []bool{false, true} {
		srv, cfg, _ := newTestServer(t)
		if public {
			cfg.Deployment.Mode = "public"
			cfg.Deployment.AdminTLSTerminatedByProxy = true
			cfg.Autocert.Domain = "bridge.example.com"
			srv.deps.CfgHolder.Store(cfg)
		}
		for _, tc := range []struct {
			name         string
			before, want framing
		}{
			{"neither", framing{}, framedByTheConsole},
			{"both", framedByNobody, framedByNobody},
			{"the policy alone", framing{policy: framedByNobody.policy},
				framing{framedByNobody.policy, framedByTheConsole.option}},
			{"the option alone", framing{option: framedByNobody.option},
				framing{framedByTheConsole.policy, framedByNobody.option}},
		} {
			rw := httptest.NewRecorder()
			if tc.before.policy != "" {
				rw.Header().Set("Content-Security-Policy", tc.before.policy)
			}
			if tc.before.option != "" {
				rw.Header().Set("X-Frame-Options", tc.before.option)
			}
			srv.pageDevices(rw, httptest.NewRequest(http.MethodGet, "/devices", nil))
			what := fmt.Sprintf("public %t, %s set before", public, tc.name)
			if rw.Code != http.StatusOK {
				t.Errorf("%s: status %d, want 200", what, rw.Code)
			}
			requireFraming(t, what, rw.Result().Header, tc.want)
		}
	}
}

// TestTheSignInPagesMayBeFramedByNobody asks the console's own handler for the
// sign-in page, in both modes, and for the page that a login link opens.
func TestTheSignInPagesMayBeFramedByNobody(t *testing.T) {
	loopback, _, _ := newTestServer(t)
	public, store, _ := newPublicTestServer(t, signInPassword)
	ticket, err := store.MintLoginTicket("admin")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		srv  *Server
		path string
	}{
		{"a loopback console's sign-in page", loopback, "/login"},
		{"a public console's sign-in page", public, "/login"},
		{"the page a login link opens", public, "/login/ticket?t=" + ticket},
	} {
		resp := loopbackGet(tc.srv, tc.path, false)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s: status %d, want 200", tc.name, resp.StatusCode)
		}
		requireFraming(t, tc.name, resp.Header, framedByNobody)
	}
}
