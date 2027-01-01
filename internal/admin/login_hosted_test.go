package admin

import (
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/version"
)

// The two pages a visitor meets before signing in, on a bridge that somebody
// else runs (deployment.managedControls, managedDeployment) and on one its
// reader runs.
//
// A hosted library's owner signed up in the app and was never given a
// password, so a page that opens with "Username / Password" tells them
// nothing they can use (backlog B2058). On a managed bridge the page says
// where the way in is, and folds the operator's form below it. On every other
// bridge both pages stay as they were, byte for byte: the baseline under
// testdata/login is what the code before that change served, the version
// alone replaced by a mark.

// signInTicket has a login ticket's shape. The GET asks no store, so the page
// is drawn for it.
const signInTicket = "AbC-_0123456789"

// signInPages is each page of the baseline, by its file's name.
var signInPages = map[string]string{
	"form":   "/login?next=/library",
	"stale":  "/login?link=stale",
	"ticket": "/login/ticket?t=" + signInTicket,
}

// signInServer is a public console whose library has a name HTML escapes, as
// the baseline's has, changed by each of edits.
func signInServer(t *testing.T, edits ...func(*config.Config)) (*Server, string) {
	t.Helper()
	srv, _, _ := newPublicTestServer(t, "correct horse battery staple")
	cfg := srv.deps.CfgHolder.Clone()
	cfg.LibraryName = "Jazz & Blues"
	for _, edit := range edits {
		edit(cfg)
	}
	srv.deps.CfgHolder.Store(cfg)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return srv, ts.URL
}

// managedForTest has a control plane own the restart button, which is all
// that managedDeployment asks.
func managedForTest(cfg *config.Config) {
	cfg.Deployment.ManagedControls = []string{config.ManagedControlRestart}
}

// signInPage is a page as it was served, its line ends LF: a Windows checkout
// gives the embedded template CRLF ones.
func signInPage(t *testing.T, url string) string {
	t.Helper()
	resp, err := noRedirectClient().Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: status %d, want 200", url, resp.StatusCode)
	}
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(b), "\r\n", "\n")
}

// signInBaseline is the self-hosted page of that name.
func signInBaseline(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "login", name+".golden.html"))
	if err != nil {
		t.Fatal(err)
	}
	page := strings.ReplaceAll(string(b), "\r\n", "\n")
	return strings.ReplaceAll(page, "@VERSION@", version.ServerVersion)
}

// firstDifference names the first line two pages differ in.
func firstDifference(got, want string) string {
	g, w := strings.Split(got, "\n"), strings.Split(want, "\n")
	for i := range max(len(g), len(w)) {
		line := func(s []string) string {
			if i < len(s) {
				return s[i]
			}
			return "(the page has ended)"
		}
		if line(g) != line(w) {
			return "got  " + line(g) + "\nwant " + line(w)
		}
	}
	return "none"
}

// TestASelfHostedBridgesSignInPagesAreTheBaseline: on a bridge no control
// plane runs, the form, the form after a stale link and the login link's own
// page are the baseline's bytes. Settings that are managed from outside do
// not make a bridge a hosted one: a self-hoster can pin those
// (config.DeploymentConfig.IsManaged).
func TestASelfHostedBridgesSignInPagesAreTheBaseline(t *testing.T) {
	for _, bridge := range []struct {
		name string
		edit func(*config.Config)
	}{
		{"nothing managed", func(*config.Config) {}},
		{"settings managed, no control", func(cfg *config.Config) {
			cfg.Deployment.ManagedSettings = []string{"libraryName", "listenAddress"}
		}},
	} {
		t.Run(bridge.name, func(t *testing.T) {
			_, base := signInServer(t, bridge.edit)
			for name, path := range signInPages {
				if got, want := signInPage(t, base+path), signInBaseline(t, name); got != want {
					t.Errorf("the %s page is not the self-hosted baseline:\n%s", name, firstDifference(got, want))
				}
			}
		})
	}
}

// hostedSignInWords is all that a managed bridge's pages have in another
// form than the baseline's: what stands there, and what stands there instead.
var hostedSignInWords = map[string][][2]string{
	"form": {hostedHeading, hostedHint, hostedFoldOpens, hostedFoldCloses},
	"stale": {hostedHeading, hostedHint, hostedFoldOpens, hostedFoldCloses, {
		"That sign-in link has expired or was already used — links are single-use. Request a new one to sign in.",
		"That sign-in link has expired or was already used. Send a new one from the 1-bit app, or ask the operator.",
	}},
	"ticket": {{
		"This link signs you in to the console for Jazz &amp; Blues — no password needed. It works once; Continue is what uses it.",
		"This link opens Jazz &amp; Blues on this device. It works once: press Continue.",
	}},
}

var (
	hostedHeading = [2]string{"<h1>Sign in</h1>", "<h1>Open this library from the 1-bit app</h1>"}
	hostedHint    = [2]string{
		"Admin console for 1-bit Bridge.",
		"If this is your 1-bit Cloud library: on your iPhone or iPad, open 1-bit, go to Sources, find your library " +
			"and send its upload link to this computer. The link works once and signs this computer in, so do this only on a computer you trust.",
	}
	hostedFoldOpens = [2]string{
		`<form id="login-form" method="post" action="/login">`,
		"<details class=\"login-operator\">\n  <summary>Operator sign-in</summary>\n  " +
			`<form id="login-form" method="post" action="/login">`,
	}
	hostedFoldCloses = [2]string{"</form>\n", "</form>\n  </details>\n"}
)

// TestAHostedLibrarysSignInPagesSayWhereToGo: on a managed bridge each page
// is the baseline with its own words and nothing else: a form folded shut
// that is the same form with the same script. The words do tell a stranger
// that somebody runs this bridge for its owner; they say nothing of what is
// managed, whose account it is or what the library holds. A control this
// build does not know counts as well, as it does for managedDeployment.
func TestAHostedLibrarysSignInPagesSayWhereToGo(t *testing.T) {
	for _, control := range []string{config.ManagedControlRestart, "a-control-of-a-later-build"} {
		t.Run(control, func(t *testing.T) {
			_, base := signInServer(t, func(cfg *config.Config) {
				cfg.Deployment.ManagedControls = []string{control}
			})
			for name, path := range signInPages {
				want := signInBaseline(t, name)
				for _, words := range hostedSignInWords[name] {
					if n := strings.Count(want, words[0]); n != 1 {
						t.Fatalf("the %s baseline has %q %d times, want once", name, words[0], n)
					}
					want = strings.Replace(want, words[0], words[1], 1)
				}
				if got := signInPage(t, base+path); got != want {
					t.Errorf("the hosted %s page is not the one wanted:\n%s", name, firstDifference(got, want))
				}
			}
		})
	}
}

var (
	signInFormRe = regexp.MustCompile(`(?s)<details class="login-operator">.*<form id="login-form" method="post" action="([^"]*)">(.*)</form>.*</details>`)
	signInNextRe = regexp.MustCompile(`<input type="hidden" name="next" value="([^"]*)">`)
)

// TestAHostedLibrarysFoldedFormStillSignsIn posts what the folded form holds
// the way the page's script does: to the form's own address, with the next it
// carries. A safe next is kept and comes back; one that leaves the console is
// dropped from the page.
func TestAHostedLibrarysFoldedFormStillSignsIn(t *testing.T) {
	_, base := signInServer(t, managedForTest)
	for _, tc := range []struct{ query, carried, landsAt string }{
		{"?next=/library%3Fq=a", "/library?q=a", "/library?q=a"},
		{"", "", "/"},
		{"?next=//elsewhere.example/", "", "/"},
		{"?next=https://elsewhere.example/", "", "/"},
	} {
		page := signInPage(t, base+"/login"+tc.query)
		form := signInFormRe.FindStringSubmatch(page)
		if form == nil {
			t.Fatalf("/login%s: no sign-in form inside the fold", tc.query)
		}
		next := signInNextRe.FindStringSubmatch(form[2])
		if next == nil {
			t.Fatalf("/login%s: the form carries no next", tc.query)
		}
		carried := html.UnescapeString(next[1])
		if carried != tc.carried {
			t.Errorf("/login%s: the form carries next %q, want %q", tc.query, carried, tc.carried)
		}
		for _, attempt := range []struct {
			password string
			status   int
			body     string
		}{
			{"not the password", http.StatusUnauthorized, `"error":"invalid_credentials"`},
			{"correct horse battery staple", http.StatusOK, `"next":"` + tc.landsAt + `"`},
		} {
			req, err := http.NewRequest(http.MethodPost, base+form[1], strings.NewReader(
				`{"username":"admin","password":"`+attempt.password+`","next":"`+carried+`"}`))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", publicFixtureOrigin)
			resp, err := noRedirectClient().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != attempt.status || !strings.Contains(string(body), attempt.body) {
				t.Errorf("/login%s, signing in with %q: %d %s, want %d with %s",
					tc.query, attempt.password, resp.StatusCode, body, attempt.status, attempt.body)
			}
			if in := sessionCookie(resp) != nil; in != (attempt.status == http.StatusOK) {
				t.Errorf("/login%s, signing in with %q: session given = %v", tc.query, attempt.password, in)
			}
		}
	}
}

// TestAHostedLibrarysLinkStillSignsIn: the link's page on a managed bridge
// says where it leads, and its one button still redeems the ticket once; the
// second press lands on the form that says where a new link comes from.
func TestAHostedLibrarysLinkStillSignsIn(t *testing.T) {
	srv, base := signInServer(t, managedForTest)
	ticket, err := srv.deps.AdminAuth.MintLoginTicket("admin")
	if err != nil {
		t.Fatal(err)
	}
	page := openLink(t, base, "?t="+ticket)
	defer page.Body.Close()
	b, err := io.ReadAll(page.Body)
	if err != nil {
		t.Fatal(err)
	}
	if got := page.Header.Get("Referrer-Policy"); got != loginTicketReferrerPolicy {
		t.Errorf("Referrer-Policy = %q, want %q", got, loginTicketReferrerPolicy)
	}
	if !strings.Contains(string(b), "This link opens Jazz &amp; Blues on this device. It works once: press Continue.") {
		t.Error("the link's page does not say what the link opens")
	}
	if !strings.Contains(string(b), `<form method="post" action="/login/ticket?t=`+ticket+`">`) {
		t.Error("the link's page lost the form that redeems it")
	}
	if strings.Contains(string(b), "<script") {
		t.Error("the link's page has a script: a link preview would run it")
	}

	first := redeemTicket(t, base, "?t="+ticket)
	first.Body.Close()
	if first.StatusCode != http.StatusFound || sessionCookie(first) == nil || first.Header.Get("Location") != "/" {
		t.Errorf("Continue: %d to %q, want a session and the console", first.StatusCode, first.Header.Get("Location"))
	}
	again := redeemTicket(t, base, "?t="+ticket)
	again.Body.Close()
	if sessionCookie(again) != nil {
		t.Error("the link signed in twice")
	}
	if again.StatusCode != http.StatusFound {
		t.Errorf("a spent link answers %d, want a redirect the browser follows", again.StatusCode)
	}
	if stale := signInPage(t, base+again.Header.Get("Location")); !strings.Contains(stale,
		"Send a new one from the 1-bit app, or ask the operator.") {
		t.Error("a spent link does not say where a new one comes from")
	}
}
