package admin

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/net/html"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
	"github.com/acoseac/1-bit-bridge/internal/config"
)

// The page "1-bit Cloud" and its entry in the menu (backlog B2023), as the server renders
// them. What the page's script makes of them is cloud_page_node_test.go's.

// parsedPage is srv's page at path, asked for on the home-network socket or on loopback.
func parsedPage(t *testing.T, srv *Server, path string, onLAN bool) *html.Node {
	t.Helper()
	page, err := html.Parse(strings.NewReader(pageOn(t, srv, path, onLAN)))
	if err != nil {
		t.Fatal(err)
	}
	return page
}

// menuEntries are the addresses that a page's menu lists, in their order.
func menuEntries(page *html.Node) []string {
	var to []string
	for _, a := range railFindAll(htmlByID(page, "primary-nav"), func(n *html.Node) bool { return n.Data == "a" }) {
		to = append(to, railAttr(a, "href"))
	}
	return to
}

// TestTheCloudPageAndItsEntry: on, the page has what its script draws into. Everywhere
// else it has one card that says why there is nothing, and nothing to press. The menu lists
// it right after "Add music", also while the switch is off, or nobody would find it, and
// not on a demo bridge, on one whose control plane decides the switch, or on the
// home-network socket.
func TestTheCloudPageAndItsEntry(t *testing.T) {
	const (
		hosted = "The service that runs this bridge decides this, and it copies no music to 1-bit Cloud."
		away   = "Open this page on the bridge's own computer. At this address the console asks for no password, so it offers no sign-in to 1-bit Cloud."
	)
	restarts := config.DeploymentConfig{ManagedControls: []string{config.ManagedControlRestart}}
	byName := config.DeploymentConfig{ManagedSettings: []string{"cloudCopyEnabled"}}
	for _, tc := range []struct {
		name    string
		enabled bool // in the settings now
		job     bool // as the bridge made at its start
		demo    bool
		managed config.DeploymentConfig
		onLAN   bool
		listed  bool
		says    string // the whole card, "" where the page has something to offer
	}{
		{name: "off", listed: true, says: `This is turned off It copies music from this bridge into your own library in 1-bit Cloud. ` +
			`You choose what: everything, some albums, or some playlists. You see what it would take before any music is sent. ` +
			`To use it, turn on "Copy music to 1-bit Cloud" in Settings.`},
		{name: "on", enabled: true, job: true, listed: true},
		{name: "turned on since the start", enabled: true, listed: true,
			says: `"Copy music to 1-bit Cloud" is turned on in Settings. This page is ready once the bridge has restarted.`},
		{name: "turned off since the start", job: true, listed: true},
		{name: "a demo bridge", enabled: true, demo: true, says: "This is a demo bridge, and it copies no music to 1-bit Cloud."},
		{name: "the control plane restarts this bridge", enabled: true, managed: restarts, says: hosted},
		{name: "the same over the home network", enabled: true, managed: restarts, onLAN: true, says: hosted},
		{name: "the control plane names the switch", managed: byName, says: hosted},
		{name: "the same over the home network, by name", managed: byName, onLAN: true, says: hosted},
		{name: "over the home network", enabled: true, job: true, onLAN: true, says: away},
		{name: "off, over the home network", onLAN: true, says: away},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, _, _ := newTestServer(t)
			cfg := srv.deps.CfgHolder.Clone()
			cfg.CloudCopy.Enabled = tc.enabled
			cfg.Demo.Enabled = tc.demo
			cfg.Deployment = tc.managed
			srv.deps.CfgHolder.Store(cfg)
			if tc.job {
				srv.deps.CloudCopy = cloudcopy.WithoutLock()
			}

			page := parsedPage(t, srv, "/cloud", tc.onLAN)
			main := railFind(page, func(n *html.Node) bool { return n.Data == "main" })
			if got := htmlByID(page, "cloud") != nil; got != (tc.says == "") {
				t.Errorf("the page has something to offer: %t", got)
			}
			if tc.says != "" {
				if got, want := shownText(main), "1-bit Cloud "+tc.says; got != want {
					t.Errorf("the page says:\n%s\nwant:\n%s", got, want)
				}
				if railFind(main, func(n *html.Node) bool { return slices.Contains([]string{"button", "input", "form"}, n.Data) }) != nil {
					t.Error("a page that has nothing to offer has something to press")
				}
			}
			for _, path := range []string{"/cloud", "/settings", "/"} {
				menu := menuEntries(parsedPage(t, srv, path, tc.onLAN))
				at := slices.Index(menu, "/cloud")
				if got := at >= 0; got != tc.listed {
					t.Errorf("the menu of %s lists the page: %t, want %t", path, got, tc.listed)
				}
				if tc.listed && (at == 0 || menu[at-1] != "/upload") {
					t.Errorf("the entry does not stand after \"Add music\": %q", menu)
				}
			}
		})
	}
}

// TestWhereTheCloudPageSendsToInTheSettings: each link of the page into Settings names a
// place that the Settings page has, or it would land on the top of a long page. It and the one
// that leads from there to the page are the console's own to follow, which ends nothing that
// this browser plays (TestTheLinksBetweenTheCloudPageAndTheSettings follows them).
func TestWhereTheCloudPageSendsToInTheSettings(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		srv, _, _ := newTestServer(t)
		cfg := srv.deps.CfgHolder.Clone()
		cfg.CloudCopy.Enabled = enabled
		srv.deps.CfgHolder.Store(cfg)
		main := railFind(parsedPage(t, srv, "/cloud", false), func(n *html.Node) bool { return n.Data == "main" })
		links := railFindAll(main, func(n *html.Node) bool { return n.Data == "a" })
		if len(links) != 1 {
			t.Fatalf("switched on %t: the page has %d links, want one", enabled, len(links))
		}
		settings := parsedPage(t, srv, "/settings", false)
		path, place, _ := strings.Cut(railAttr(links[0], "href"), "#")
		if path != "/settings" || place == "" || htmlByID(settings, place) == nil {
			t.Errorf("switched on %t: the link leads to %s#%s, which is no place on the Settings page", enabled, path, place)
		}
		if !htmlHasAttr(links[0], "data-boost") {
			t.Errorf("switched on %t: the browser loads the Settings page anew, which ends what it plays", enabled)
		}
		back := railFind(htmlByID(settings, "settings-cloud-copy"), func(n *html.Node) bool { return n.Data == "a" })
		if back == nil || railAttr(back, "href") != "/cloud" || !htmlHasAttr(back, "data-boost") {
			t.Errorf("switched on %t: beside the switch there is no link to the page that the console follows itself", enabled)
		}
	}
}

// TestTheSwitchStandsClearOfTheHeader where the browser itself goes to it, as it does in a new
// tab: it puts the row at the top of the window, where the header of a narrow one (65 pixels)
// lies over it. The margin is in rem, since the header grows with the letters.
func TestTheSwitchStandsClearOfTheHeader(t *testing.T) {
	rules, err := cssRuleList(readCSSNoComments(t, "static/app.css"))
	if err != nil {
		t.Fatal(err)
	}
	var room float64
	for _, r := range rules {
		if normSelector(r.sel) != "#settings-cloud-copy" {
			continue
		}
		if m := regexp.MustCompile(`scroll-margin-top:\s*([0-9.]+)rem`).FindStringSubmatch(r.body); m != nil {
			room, _ = strconv.ParseFloat(m[1], 64)
		}
	}
	if room*16 < 65+8 {
		t.Errorf("the switch in Settings keeps %g rem from the top of the window, and the header covers 65 pixels there", room)
	}
}

// TestTheCloudPageListsTheLibraryFolders: by the names that the plan's route takes, all of
// them ticked, and a name that reads like markup is text.
func TestTheCloudPageListsTheLibraryFolders(t *testing.T) {
	srv, _, _ := newTestServer(t)
	srv.deps.CloudCopy = cloudcopy.WithoutLock()
	names := []string{`Music`, `<img src=x onerror=alert(1)>`, `"Öl" & 'Wasser'`}
	var roots []string
	for _, name := range names {
		roots = append(roots, filepath.Join(t.TempDir(), name))
	}
	srv.deps.Resolver.SetRoots(roots) // none of them is on the disk, which no page asks

	folders := htmlByID(parsedPage(t, srv, "/cloud", false), "cloud-folders")
	var values, labels []string
	for _, in := range railFindAll(folders, func(n *html.Node) bool { return n.Data == "input" }) {
		if railAttr(in, "type") != "checkbox" || !htmlHasAttr(in, "checked") {
			t.Errorf("the folder %q is not ticked", railAttr(in, "value"))
		}
		values = append(values, railAttr(in, "value"))
		labels = append(labels, strings.TrimSpace(htmlText(in.Parent)))
	}
	if !slices.Equal(values, names) || !slices.Equal(labels, names) {
		t.Errorf("the page lists %q, called %q, want %q", values, labels, names)
	}
	if railFind(folders, func(n *html.Node) bool { return n.Data == "img" }) != nil {
		t.Error("a folder's name became markup")
	}

	srv.deps.Resolver.SetRoots(nil)
	if got := htmlText(htmlByID(parsedPage(t, srv, "/cloud", false), "cloud-folders")); !strings.Contains(got, "This bridge has no library folder.") {
		t.Errorf("without a library folder the page says %q", got)
	}
}

// TestTheCloudPageWantsASessionOfAPublicConsole: without one it is not shown, whole or as
// the part that a move inside the console asks for, and the way in leads back to it.
func TestTheCloudPageWantsASessionOfAPublicConsole(t *testing.T) {
	srv, store, _ := newPublicTestServer(t, signInPassword)
	srv.deps.CloudCopy = cloudcopy.WithoutLock()
	h := srv.Handler()
	ask := func(session string, part bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/cloud", nil)
		if session != "" {
			r.AddCookie(&http.Cookie{Name: sessionCookieName, Value: session})
		}
		if part {
			r.Header.Set("X-Bridge-Partial", "1")
		}
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, r)
		return rr
	}
	for _, part := range []bool{false, true} {
		rr := ask("", part)
		to, err := url.Parse(rr.Header().Get("Location"))
		if err != nil || rr.Code != http.StatusFound || to.Path != "/login" || to.Query().Get("next") != "/cloud" {
			t.Errorf("without a session, a part of it %t: %d to %s (%v), want the way in", part, rr.Code, to, err)
		}
		if strings.Contains(rr.Body.String(), `id="cloud"`) {
			t.Errorf("without a session, a part of it %t: the page is there", part)
		}
		if rr := ask(signIn(t, store), part); rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `id="cloud"`) {
			t.Errorf("with a session, a part of it %t: %d without the page", part, rr.Code)
		}
	}
	// The page's own way back in, for a session that ends while it is open.
	page, err := html.Parse(strings.NewReader(ask(signIn(t, store), false).Body.String()))
	if err != nil {
		t.Fatal(err)
	}
	again := railFind(htmlByID(page, "cloud-signed-out"), func(n *html.Node) bool { return n.Data == "a" })
	if again == nil || railAttr(again, "href") != "/login?next="+url.QueryEscape("/cloud") {
		t.Error("the page has no way back to itself for a console that was signed out")
	}
}

// TestTheCloudScriptStandsInTheLayout: every page loads it, once and right after app.js,
// whose helpers it uses, and the part of the page that a move inside the console fetches
// does not bring it: it would come only after dispatchPageInit has called for it. app.js
// has that one line of it, and nothing else of the page.
func TestTheCloudScriptStandsInTheLayout(t *testing.T) {
	srv, _, _ := newTestServer(t)
	srv.deps.CloudCopy = cloudcopy.WithoutLock()
	scripts := func(body string) []string {
		page, err := html.Parse(strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		var from []string
		for _, s := range railFindAll(page, func(n *html.Node) bool { return n.Data == "script" && htmlHasAttr(n, "src") }) {
			path, _, _ := strings.Cut(railAttr(s, "src"), "?")
			if path == "/static/app.js" || path == "/static/cloud.js" {
				if !htmlHasAttr(s, "defer") || !strings.Contains(railAttr(s, "src"), "?v=") {
					t.Errorf("%s is loaded without defer or without the version in its address", path)
				}
				from = append(from, path)
			}
		}
		return from
	}
	want := []string{"/static/app.js", "/static/cloud.js"}
	for _, path := range []string{"/cloud", "/settings"} {
		if got := scripts(pageOn(t, srv, path, false)); !slices.Equal(got, want) {
			t.Errorf("GET %s loads %q, want %q", path, got, want)
		}
	}
	r := loopbackRequest(http.MethodGet, "/cloud", testConsoleHost, nil)
	r.Header.Set("X-Bridge-Partial", "1")
	part := serveTo(srv, r).Body.String()
	if !strings.Contains(part, `id="cloud"`) || strings.Contains(part, "<script") {
		t.Error("the part that a move inside the console fetches is no page, or brings a script")
	}

	var lines []string
	for _, line := range strings.Split(stripJSComments(readFile(t, "static/app.js")), "\n") {
		if strings.Contains(strings.ToLower(line), "initcloud") || strings.Contains(line, `"cloud"`) {
			lines = append(lines, strings.TrimSpace(line))
		}
	}
	if !slices.Equal(lines, []string{`case "cloud": initCloud(); break;`}) {
		t.Errorf("app.js has of the page: %q", lines)
	}
}

// TestTheCloudPageAsksNobodyAnything: rendering the page reads the settings and the
// library folders' names, and neither the sign-in, the plan nor the copy: the page of a
// bridge that is signed in names no library, which only the routes do.
func TestTheCloudPageAsksNobodyAnything(t *testing.T) {
	srv, _, _ := newTestServer(t)
	srv.deps.CloudCopy = signedInJob(t)
	if page := pageOn(t, srv, "/cloud", false); strings.Contains(page, "Attic") || strings.Contains(page, "library.example") {
		t.Error("the page as it is rendered says something of the sign-in")
	}
}
