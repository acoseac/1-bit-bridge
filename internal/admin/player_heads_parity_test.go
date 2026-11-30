package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// TestPlayerHeadsMatchServerRoutes pins the client boost router's notion of
// "which paths are the player's" to the server's registered player routes.
//
// isPlayerPath (boot.js) decides whether a navigation stays inside the player
// module or is fetched as an operator partial and run through dispatchPageInit.
// A path head that the server serves as a player route but that PLAYER_HEADS
// omits would be fetched as an operator page — the fragment IS the player
// shell, but boostSwap would call dispatchPageInit("player") (a no-op) instead
// of mountShell(), leaving the shell un-booted. The reverse drift (a head in
// the JS set with no server route) is a dead entry. Either way the two must
// agree, and only a test that reads both catches it — this exact drift was
// present when the router was first written (genre/composer/playlist/mix).
func TestPlayerHeadsMatchServerRoutes(t *testing.T) {
	// Server truth: the first path segment of every playerRoutes entry.
	wantHeads := map[string]bool{}
	for _, r := range playerRoutes {
		seg := strings.SplitN(strings.TrimPrefix(r, "/"), "/", 2)[0]
		if seg != "" {
			wantHeads[seg] = true
		}
	}

	// Client set: parse the PLAYER_HEADS literal out of boot.js.
	src, err := staticFS.ReadFile("static/player/boot.js")
	if err != nil {
		t.Fatal(err)
	}
	gotHeads := parsePlayerHeads(t, string(src))

	if !equalStringSets(wantHeads, gotHeads) {
		t.Errorf("PLAYER_HEADS (boot.js) and server playerRoutes disagree:\n"+
			"  server heads: %s\n"+
			"  boot.js heads: %s\n"+
			"They must match, or the boost router misroutes a player path. Update "+
			"PLAYER_HEADS in boot.js (and, if a route was added, its route() case).",
			sortedKeys(wantHeads), sortedKeys(gotHeads))
	}
}

// TestPlayerRoutesTableCoversEveryPlayerHead pins the OTHER half of the
// same contract, which the test above never checked despite its failure
// message promising it ("and, if a route was added, its route() case").
//
// route() dispatches through an object literal and falls back with
// `routes[section] || routes.albums`. That fallback is silent by design
// — a mistyped path should render something rather than nothing — but it
// also means a head PLAYER_HEADS claims and the table forgets renders
// the ALBUM GRID under the wrong title, with no error anywhere. That is
// not hypothetical: /genre, /composer, /playlist and /mix were all
// registered, all claimed, and all silently fell through to Albums from
// the day the router was written until the case that added them.
func TestPlayerRoutesTableCoversEveryPlayerHead(t *testing.T) {
	src, err := staticFS.ReadFile("static/player/boot.js")
	if err != nil {
		t.Fatal(err)
	}
	heads := parsePlayerHeads(t, string(src))
	cases := parseRouteTableKeys(t, string(src))

	// Every head must have its own case. The reverse is allowed: `search`
	// and the section-only entries can legitimately exist as cases
	// without being reachable heads.
	var missing []string
	for h := range heads {
		if knownRouteGaps[h] {
			continue
		}
		if !cases[h] {
			missing = append(missing, h)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		t.Errorf("route() has no case for %s.\n"+
			"  heads:        %s\n"+
			"  route() cases: %s\n"+
			"Without a case, `routes[section] || routes.albums` renders the album "+
			"grid under that section's title instead — silently, with no error.",
			strings.Join(missing, " "), sortedKeys(heads), sortedKeys(cases))
	}
}

// TestNowIsAPlayerRoute pins Now Playing's route (CON025) in all three
// parties of the contract: the server renders the player shell for /now, its
// seed naming the section now, as a page and as the fragment a boost asks for
// (X-Bridge-Partial: 1), which says it is the player's in its headers and holds
// the player view without the layout around it; a public bridge sends a reader
// who has not signed in to the sign-in first, as it does for every page;
// PLAYER_HEADS holds now; and route() renders it as "Now playing". Until then
// /now was the catch-all's 404.
func TestNowIsAPlayerRoute(t *testing.T) {
	s, _, _ := newTestServer(t)
	h := s.Handler()
	seedRe := regexp.MustCompile(`(?s)<script type="application/json" id="player-seed">(.*?)</script>`)
	shell := func(t *testing.T, w *httptest.ResponseRecorder, layout bool) {
		t.Helper()
		if w.Code != http.StatusOK {
			t.Fatalf("status %d, want 200\n%s", w.Code, truncate(w.Body.String(), 300))
		}
		body := w.Body.String()
		m := seedRe.FindStringSubmatch(body)
		var seed playerPageData
		if m == nil || json.Unmarshal([]byte(m[1]), &seed) != nil || seed.Section != "now" {
			t.Errorf("the body carries no player seed naming the section now (%v, %+v)", m != nil, seed)
		}
		if !strings.Contains(body, `id="player-view"`) || !strings.Contains(body, `id="player-title"`) {
			t.Error("the body holds no player view and title: it is not the player's shell")
		}
		// Each of the layout's marks on its own: a fragment that carried the
		// sidebar without the document's head is the layout leaking too.
		for _, mark := range []string{"<html", `<header class="sidebar"`} {
			if got := strings.Contains(body, mark); got != layout {
				t.Errorf("the layout's %s around the shell: %v, want %v", mark, got, layout)
			}
		}
	}
	t.Run("page", func(t *testing.T) {
		w := smokeRequest(t, h, "/now")
		shell(t, w, true)
		// No sidebar entry of its own until the listening face: Browse is lit.
		if !strings.Contains(w.Body.String(), `<a href="/" data-tab="player" aria-current="page">`) {
			t.Error("the sidebar's Browse entry is not the current one on /now")
		}
		// The page names the console's tab and section as the fragment's
		// headers do (player, player); the seed's section is the route's own
		// head, now, as every player route's is, which route() derives from
		// the address again and nothing on the page reads.
		if !strings.Contains(w.Body.String(), `<body data-active="player" data-section="player"`) {
			t.Error("the page's body does not name the player's tab and section, as the fragment's X-Bridge-Active and X-Bridge-Section do")
		}
	})
	t.Run("fragment", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/now", nil)
		req.RemoteAddr = "127.0.0.1:54321"
		req.Host = testConsoleHost
		req.Header.Set("X-Bridge-Partial", "1")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		shell(t, w, false)
		if a, sec := w.Header().Get("X-Bridge-Active"), w.Header().Get("X-Bridge-Section"); a != "player" || sec != "player" {
			t.Errorf("X-Bridge-Active %q and X-Bridge-Section %q, want player and player", a, sec)
		}
	})
	t.Run("public", func(t *testing.T) {
		srv, _, _ := newPublicTestServer(t, "test-password-123")
		ts := httptest.NewServer(srv.Handler())
		defer ts.Close()
		client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, err := client.Get(ts.URL + "/now")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if loc := resp.Header.Get("Location"); resp.StatusCode != http.StatusFound || !strings.HasPrefix(loc, "/login?next=") || !strings.Contains(loc, "%2Fnow") {
			t.Errorf("a public /now not signed in: %d to %q, want 302 to the sign-in with next=%%2Fnow", resp.StatusCode, loc)
		}
	})
	src, err := staticFS.ReadFile("static/player/boot.js")
	if err != nil {
		t.Fatal(err)
	}
	if !parsePlayerHeads(t, string(src))["now"] {
		t.Error("PLAYER_HEADS has no now: the boost router would fetch /now as an operator page")
	}
	if !regexp.MustCompile(`(?m)^\s{4}now: \["Now playing", `).Match(src) {
		t.Error(`route()'s table renders no now case titled "Now playing"`)
	}
}

// knownRouteGaps are heads deliberately still falling through. It is
// EMPTY, and the emptiness is the assertion: every registered player
// route now has a route() case, so nothing silently renders the album
// grid under someone else's title.
//
// Kept rather than deleted so a future gap has to be added here
// explicitly — a visible, reviewable line — instead of being introduced
// by simply forgetting a case, which is how genre, composer, playlist
// and mix all went unnoticed for the router's whole life.
var knownRouteGaps = map[string]bool{}

// routeTableBlockRe captures the body of route()'s dispatch literal. It
// is anchored on the `const routes = {` declaration and stops at the
// lookup that consumes it, so an added case is picked up automatically.
var routeTableBlockRe = regexp.MustCompile(`(?s)const routes = \{(.*?)
  \};`)
var routeKeyRe = regexp.MustCompile(`(?m)^\s{4}([a-z]+):`)

func parseRouteTableKeys(t *testing.T, src string) map[string]bool {
	t.Helper()
	m := routeTableBlockRe.FindStringSubmatch(src)
	if m == nil {
		t.Fatal("could not find `const routes = {...}` in boot.js — " +
			"the route-table guard's anchor moved")
	}
	out := map[string]bool{}
	for _, k := range routeKeyRe.FindAllStringSubmatch(m[1], -1) {
		out[k[1]] = true
	}
	if len(out) == 0 {
		t.Fatal("parsed an empty route table — the anchor matched but the body didn't")
	}
	return out
}

var playerHeadsBlockRe = regexp.MustCompile(`(?s)const PLAYER_HEADS = new Set\(\[(.*?)\]\)`)
var quotedRe = regexp.MustCompile(`"([a-z]+)"`)

func parsePlayerHeads(t *testing.T, src string) map[string]bool {
	t.Helper()
	m := playerHeadsBlockRe.FindStringSubmatch(src)
	if m == nil {
		t.Fatal("could not find `const PLAYER_HEADS = new Set([...])` in boot.js — " +
			"the parity guard's anchor moved")
	}
	out := map[string]bool{}
	for _, q := range quotedRe.FindAllStringSubmatch(m[1], -1) {
		out[q[1]] = true
	}
	if len(out) == 0 {
		t.Fatal("parsed an empty PLAYER_HEADS set — the anchor matched but the body didn't")
	}
	return out
}

func equalStringSets(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

func sortedKeys(m map[string]bool) string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return strings.Join(ks, " ")
}
