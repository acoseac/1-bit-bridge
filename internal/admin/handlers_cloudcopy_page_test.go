package admin

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"golang.org/x/net/html"

	"github.com/acoseac/1-bit-bridge/internal/auth"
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

// shownText is the text inside n that is on the page as it arrives, each run of white
// space one space.
func shownText(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
		}
		if n.Type == html.ElementNode && htmlHasAttr(n, "hidden") {
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return strings.Join(strings.Fields(b.String()), " ")
}

// asServeDecides hands srv's console what serve does, by the settings that srv has now: the
// job, which here asks nobody anything, or why there is none.
func asServeDecides(srv *Server) {
	offered, why := srv.deps.CfgHolder.Load().CloudCopyOffered()
	srv.deps.CloudCopy, srv.deps.CloudCopyShut = nil, why
	if offered {
		srv.deps.CloudCopy = cloudcopy.WithoutLock()
	}
}

// requireCloudShown fails the test unless srv's menu, its page and its routes agree: that the
// feature is there, or, where says is not "", that it is not, for which the page has that one
// sentence and nothing to press. The home-network socket has it nowhere.
func requireCloudShown(t *testing.T, srv *Server, says string) {
	t.Helper()
	for _, onLAN := range []bool{false, true} {
		says := says
		if says == "" && onLAN {
			says = "Open this page on the bridge's own computer. At this address the console asks for no password, so it offers no sign-in to 1-bit Cloud."
		}
		page := parsedPage(t, srv, "/cloud", onLAN)
		main := railFind(page, func(n *html.Node) bool { return n.Data == "main" })
		if got := htmlByID(page, "cloud") != nil; got != (says == "") {
			t.Errorf("over the home network %t: the page has something to offer: %t", onLAN, got)
		}
		if says != "" {
			if got, want := shownText(main), "1-bit Cloud "+says; got != want {
				t.Errorf("over the home network %t: the page says:\n%s\nwant:\n%s", onLAN, got, want)
			}
			if railFind(main, func(n *html.Node) bool { return slices.Contains([]string{"a", "button", "input", "form"}, n.Data) }) != nil {
				t.Errorf("over the home network %t: a page that has nothing to offer has something to press", onLAN)
			}
		}
		for _, path := range []string{"/cloud", "/settings", "/"} {
			menu := menuEntries(parsedPage(t, srv, path, onLAN))
			at := slices.Index(menu, "/cloud")
			if got := at >= 0; got != (says == "") {
				t.Errorf("over the home network %t: the menu of %s lists the page: %t", onLAN, path, got)
			}
			if at == 0 || at > 0 && menu[at-1] != "/upload" {
				t.Errorf("the entry does not stand after \"Add music\": %q", menu)
			}
		}
	}
	requireCloudRoutes(t, srv, says)
}

// What the page and the routes say where the feature is turned off, and on a bridge that
// somebody else runs.
const (
	cloudTurnedOff = "Copying to 1-bit Cloud is turned off on this bridge, by cloudCopy.enabled in its settings file or by the variable BRIDGE_CLOUD_COPY_ENABLED."
	cloudHosted    = "The service that runs this bridge decides this, and it copies no music to 1-bit Cloud."
	cloudMirror    = "This bridge's library is a copy of another bridge's, and it copies no music to 1-bit Cloud."
	cloudUnasked   = "Some settings of this bridge are decided elsewhere, so it copies no music to 1-bit Cloud unless cloudCopy.enabled in its settings file, or the variable BRIDGE_CLOUD_COPY_ENABLED, turns that on."
)

// TestWhereCloudCopyIsShown: in the menu, right after "Add music", on its page and on all its
// routes, or in none of them, as serve decided from the settings. An ordinary bridge has it with
// nothing written. A bridge that never runs the feature shows it nowhere and says why, though its
// file and the variable both turn it on, and so does one where it is turned off, and one with a
// setting that a control plane decides until it is turned on. Somebody who is not signed in to a
// public console, or who presses from another site's page, is refused before any of that.
func TestWhereCloudCopyIsShown(t *testing.T) {
	const variable, on, off = "BRIDGE_CLOUD_COPY_ENABLED", "cloudCopy:\n  enabled: true\n", "cloudCopy:\n  enabled: false\n"
	const anothers = "deployment:\n  managedSettings: [libraryName]\n" // another setting is a control plane's
	type bridge struct {
		name, settings string
		variables      []string // each of them, and what it is set to, in turn
		says           string   // "" where it has the feature
	}
	bridges := []bridge{
		{name: "nothing written"},
		{name: "turned on in its file", settings: on},
		{name: "turned on by the variable", variables: []string{variable, "true"}},
		{name: "turned off in its file", settings: off, says: cloudTurnedOff},
		{name: "turned off by the variable, on in its file", settings: on, variables: []string{variable, "false"}, says: cloudTurnedOff},
		{name: "another setting is managed, nothing written", settings: anothers, says: cloudUnasked},
		{name: "another setting is managed, turned on", settings: anothers + on},
		{name: "another setting is managed, turned off", settings: anothers + off, says: cloudTurnedOff},
	}
	for _, never := range []bridge{
		{name: "a demo bridge", settings: "demo:\n  enabled: true\n", says: "This is a demo bridge, and it copies no music to 1-bit Cloud."},
		{name: "its restarts are a control plane's", settings: "deployment:\n  managedControls: [restart]\n", says: cloudHosted},
		{name: "any other control is", settings: "deployment:\n  managedControls: [backups]\n", says: cloudHosted},
		{name: "a control of a later release", settings: "deployment:\n  managedControls: [a-later-control]\n", says: cloudHosted},
		{name: "the setting itself is, by its name", settings: "deployment:\n  managedSettings: [cloudCopyEnabled]\n", says: cloudHosted},
		{name: "a hosted tenant", variables: []string{"BRIDGE_DIRECT_MEDIA_HOSTED_TENANT", "true"}, says: cloudHosted},
		{name: "direct media", variables: []string{"BRIDGE_DIRECT_MEDIA_ENABLED", "true"}, says: cloudHosted},
		{name: "a mirror", variables: []string{"BRIDGE_MIRROR_ENABLED", "true"}, says: cloudMirror},
		{name: "a receiver", settings: "upload:\n  receiver: true\n  minFreeBytes: 1\n", says: "This bridge takes music from other bridges, and it copies no music to 1-bit Cloud."},
	} {
		never.settings += on
		never.variables = append(never.variables, variable, "true")
		bridges = append(bridges, never)
	}
	for _, b := range bridges {
		t.Run(b.name, func(t *testing.T) {
			for i := 0; i < len(b.variables); i += 2 {
				t.Setenv(b.variables[i], b.variables[i+1])
			}
			srv, _, cfgPath := newTestServer(t)
			writePlayerConfig(t, srv, cfgPath, b.settings)
			asServeDecides(srv)
			requireCloudShown(t, srv, b.says)
		})
	}

	for _, why := range []config.CloudCopyShut{"", config.CloudCopyMirror} {
		t.Run("a public console: "+string(why), func(t *testing.T) {
			srv, store, _ := newPublicTestServer(t, signInPassword)
			srv.deps.CloudCopyShut = why
			if why == "" {
				srv.deps.CloudCopy = cloudcopy.WithoutLock()
			}
			session := signIn(t, store)
			ask := func(method, path, body, session, origin string) *httptest.ResponseRecorder {
				r := httptest.NewRequest(method, path, strings.NewReader(body))
				r.Header.Set("Content-Type", "application/json")
				if session != "" {
					r.AddCookie(&http.Cookie{Name: sessionCookieName, Value: session})
				}
				if origin != "" {
					r.Header.Set("Origin", origin)
				}
				return serveTo(srv, r)
			}
			for _, route := range cloudCopyRoutes {
				requireRefusal(t, ask(route.method, route.path, route.body, "", ""), http.StatusUnauthorized, "unauthenticated")
				if route.method == http.MethodPost {
					requireRefusal(t, ask(route.method, route.path, route.body, session, "https://elsewhere.example"), http.StatusForbidden, "cross_origin")
				}
				answers := route.withoutALock
				if why != "" {
					answers = route.off
				}
				if rr := ask(route.method, route.path, route.body, session, ""); rr.Code != answers {
					t.Errorf("%s %s with a session: %d %s, want %d", route.method, route.path, rr.Code, rr.Body, answers)
				}
			}
		})
	}
}

// TestTheCloudPageGoesByTheBridgesStart: the settings can be changed while the bridge runs, in
// the console or in the file, and the menu, the page and the routes go on as serve decided when
// it started, all of them alike.
func TestTheCloudPageGoesByTheBridgesStart(t *testing.T) {
	for _, tc := range []struct {
		name string
		now  func(*config.Config)
	}{
		{"turned on", func(c *config.Config) { c.CloudCopy.Enabled = boolPtrT(true) }},
		{"turned off", func(c *config.Config) { c.CloudCopy.Enabled = boolPtrT(false) }},
		{"a control plane's", func(c *config.Config) { c.Deployment.ManagedControls = []string{config.ManagedControlRestart} }},
		{"a control plane's, by the setting's name", func(c *config.Config) { c.Deployment.ManagedSettings = []string{"cloudCopyEnabled"} }},
		{"a demo bridge", func(c *config.Config) { c.Demo.Enabled = true }},
		{"a mirror", func(c *config.Config) { c.Mirror.Enabled = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, _, _ := newTestServer(t)
			cfg := srv.deps.CfgHolder.Clone()
			tc.now(cfg)
			srv.deps.CfgHolder.Store(cfg)
			srv.deps.CloudCopy = cloudcopy.WithoutLock()
			requireCloudShown(t, srv, "")
			srv.deps.CloudCopy, srv.deps.CloudCopyShut = nil, config.CloudCopyMirror
			requireCloudShown(t, srv, cloudMirror)
		})
	}
}

// TestNoCloudCopySetting: the console's settings have no switch for the copy to 1-bit Cloud,
// neither in what they answer nor on their page, whatever the file says and whoever runs the
// bridge. A window from before that was so still sends one with what it saves. The rest of that
// save is saved, where a control plane decides the switch too, and the switch does nothing: not
// to the file, not to the settings in effect, and not to what waits for a restart.
func TestNoCloudCopySetting(t *testing.T) {
	for _, tc := range []struct {
		name, settings string
		named          bool // among the settings that a control plane decides
	}{
		{"nothing written", "", false},
		{"turned on in its file", "cloudCopy:\n  enabled: true\n", false},
		{"turned off in its file", "cloudCopy:\n  enabled: false\n", false},
		{"its restarts are a control plane's", "deployment:\n  managedControls: [restart]\n", true},
		{"any other control is", "deployment:\n  managedControls: [backups]\n", false},
		{"the setting itself is, by its name", "deployment:\n  managedSettings: [cloudCopyEnabled]\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, _, cfgPath := newTestServer(t)
			writePlayerConfig(t, srv, cfgPath, tc.settings)

			var settings map[string]any
			if code := doJSON(t, srv.Handler(), http.MethodGet, "/api/settings", nil, &settings); code != http.StatusOK {
				t.Fatalf("GET /api/settings = %d", code)
			}
			for field := range settings {
				if strings.Contains(strings.ToLower(field), "cloud") {
					t.Errorf("the settings have %q", field)
				}
			}
			managed, _ := settings["managedSettings"].([]any)
			if got := slices.Contains(managed, any("cloudCopyEnabled")); got != tc.named {
				t.Errorf("a control plane decides the switch by the settings %t, want %t: %v", got, tc.named, managed)
			}

			main := railFind(parsedPage(t, srv, "/settings", false), func(n *html.Node) bool { return n.Data == "main" })
			if at := railFind(main, func(n *html.Node) bool {
				return strings.Contains(strings.ToLower(railAttr(n, "name")+" "+railAttr(n, "id")+" "+railAttr(n, "href")), "cloud")
			}); at != nil || strings.Contains(htmlText(main), "1-bit Cloud") {
				t.Errorf("the Settings page has something of the copy to 1-bit Cloud: %v", at)
			}
			if button := htmlByID(main, "restart-btn"); button != nil && !htmlHasAttr(button, "hidden") {
				t.Error("the Settings page says that something waits for a restart")
			}

			// As the console writes the file, which every save after this one is compared with.
			if code := doJSON(t, srv.Handler(), http.MethodPatch, "/api/settings", map[string]any{"libraryName": "Before"}, nil); code != http.StatusOK {
				t.Fatalf("a save of the library's name = %d", code)
			}
			before, inEffect := mustRead(t, cfgPath), srv.deps.CfgHolder.Load().CloudCopy
			for _, on := range []bool{true, false} {
				var answer settingsPatchResponse
				if code := doJSON(t, srv.Handler(), http.MethodPatch, "/api/settings",
					map[string]any{"cloudCopyEnabled": on, "libraryName": "After"}, &answer); code != http.StatusOK {
					t.Errorf("a save of the library's name with the switch at %t beside it = %d, want 200", on, code)
				}
				if _, there := answer.Fields["cloudCopyEnabled"]; there || answer.RestartRequired {
					t.Errorf("the answer to the switch at %t says something of it: %+v", on, answer)
				}
				live := srv.deps.CfgHolder.Load()
				if same := reflect.DeepEqual(live.CloudCopy, inEffect); live.LibraryName != "After" || !same {
					t.Errorf("with the switch at %t the library is called %q, want After, and the switch in effect is as it was: %t", on, live.LibraryName, same)
				}
				if got, want := mustRead(t, cfgPath), bytes.Replace(before, []byte("Before"), []byte("After"), 1); !bytes.Equal(got, want) {
					t.Errorf("with the switch at %t the save wrote:\n%s\nwant:\n%s", on, got, want)
				}
			}
		})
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
// has that one line of it, and nothing else of the page or of a switch for it.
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
		if lower := strings.ToLower(line); strings.Contains(lower, "initcloud") || strings.Contains(lower, "cloudcopy") || strings.Contains(line, `"cloud"`) {
			lines = append(lines, strings.TrimSpace(line))
		}
	}
	if !slices.Equal(lines, []string{`case "cloud": initCloud(); break;`}) {
		t.Errorf("app.js has of the page: %q", lines)
	}
}

// signedInJob is a bridge's sign-in to 1-bit Cloud, complete, as an earlier run left it on
// the disk. Such a one is at rest: it asks nobody anything before the next press.
func signedInJob(t *testing.T) *cloudcopy.Job {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, cloudcopy.FileName), []byte(`{"version": 1, "grantId": "g", "deviceSecret": "d",
		"step": "active", "issue": 1, "libraryURL": "https://library.example", "libraryName": "Attic", "uploadToken": "u"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	phones, err := auth.OpenStore(filepath.Join(dir, "tokens.json"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	job := cloudcopy.Start(ctx, dir, phones, func() { /* this folder has no lock to let go */ })
	t.Cleanup(func() {
		stop()
		<-job.Done()
	})
	if got := job.Status(cloudcopy.Console()).State; got != cloudcopy.StateSignedIn {
		t.Fatalf("the sign-in is %q, want %q", got, cloudcopy.StateSignedIn)
	}
	return job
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
