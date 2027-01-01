package admin

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/net/html"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/consolelan"
)

// The two columns at the left of the web player, the shell's menu and the
// player's Browse column, each fold to a strip of icons and back by a button of
// their own (backlog B1998). The cases under node run the shipped boot.js and
// app.js's part over the console's own markup, inline script and stylesheets
// (testdata/list_harness.mjs's page file); the rest is held at the source. What
// a browser draws of it, the widths, the first paint and what lies over what,
// is the record's evidence, which no test here can see.

// foldPage is the page file: the album grid as the console serves it.
type foldPage struct {
	Inline string     `json:"inline"`
	Header any        `json:"header"`
	Shell  []any      `json:"shell"`
	Sprite []string   `json:"sprite"`
	Rules  []foldRule `json:"rules"`
}

// foldElement is an element of the page file, its children elements and texts.
type foldElement struct {
	Tag      string            `json:"tag"`
	Attrs    map[string]string `json:"attrs"`
	Children []any             `json:"children"`
}

// foldRule is one selector of a stylesheet's rule, with the @media query the
// rule sits in and what it declares of whether an element is drawn or clipped.
type foldRule struct {
	Query string            `json:"query"`
	Sel   string            `json:"sel"`
	Decl  map[string]string `json:"decl"`
}

// foldTrees is what a browser that runs scripts makes of the children of n: a
// run of white space one blank, a comment and a noscript block nothing.
func foldTrees(n *html.Node) []any {
	out := []any{}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		switch {
		case c.Type == html.TextNode && strings.TrimSpace(c.Data) == "":
			out = append(out, " ")
		case c.Type == html.TextNode:
			out = append(out, c.Data)
		case c.Type == html.ElementNode && c.Data != "noscript":
			out = append(out, foldTree(c))
		}
	}
	return out
}

// foldTree is the element n with everything in it.
func foldTree(n *html.Node) foldElement {
	attrs := map[string]string{}
	for _, a := range n.Attr {
		attrs[a.Key] = a.Val
	}
	return foldElement{n.Data, attrs, foldTrees(n)}
}

// foldPageFile writes the page file of the album grid, rendered by its own
// handler with two media servers, one of them away: on the bridge's own machine
// or, public, behind a sign-in, whose menu has Sign out; with sets up the rest.
func foldPageFile(t *testing.T, public bool, with ...func(*Server)) string {
	t.Helper()
	srv, cfg, _ := newTestServer(t)
	srv.deps.CloudCopy = cloudcopy.WithoutLock() // whose page the menu lists
	srv.deps.UPnPSources = func() []UPnPSource {
		return []UPnPSource{{Key: testUpstreamKey, Name: "Chord 2go", Online: true}, {Key: "uuid:attic", Name: "Attic"}}
	}
	if public {
		cfg.Deployment.Mode = "public"
		cfg.Deployment.AdminTLSTerminatedByProxy = true
		cfg.Autocert.Domain = "bridge.example.com"
		srv.deps.CfgHolder.Store(cfg)
	}
	for _, set := range with {
		set(srv)
	}
	rw := httptest.NewRecorder()
	srv.pagePlayer(rw, httptest.NewRequest(http.MethodGet, "/albums", nil))
	if rw.Code != http.StatusOK {
		t.Fatalf("the album grid answers %d: %s", rw.Code, rw.Body)
	}
	doc, err := html.Parse(rw.Body)
	if err != nil {
		t.Fatal(err)
	}
	inline := railFindAll(doc, func(n *html.Node) bool {
		return n.Data == "script" && railAttr(n, "src") == "" && railAttr(n, "type") == ""
	})
	header := railFind(doc, func(n *html.Node) bool { return n.Data == "header" && railHasClass(n, "sidebar") })
	main := railFind(doc, byID("main"))
	if len(inline) != 1 || inline[0].FirstChild == nil || header == nil || main == nil {
		t.Fatalf("the page has %d inline scripts, a menu %t and a main %t: the page file needs one of each", len(inline), header != nil, main != nil)
	}
	page := foldPage{Inline: inline[0].FirstChild.Data, Header: foldTree(header), Shell: foldTrees(main)}
	for _, g := range railFindAll(doc, func(n *html.Node) bool { return n.Data == "g" && railAttr(n, "id") != "" }) {
		page.Sprite = append(page.Sprite, railAttr(g, "id"))
	}
	for _, path := range []string{"static/app.css", "static/player.css"} {
		for _, r := range stylesheetRules(t, path) {
			decl := map[string]string{}
			for _, p := range []string{"display", "visibility", "clip", "clip-path"} {
				if v := r.declValue(p); v != "" {
					decl[p] = v
				}
			}
			if len(decl) == 0 {
				continue
			}
			for _, s := range topLevelSelectors(r.sel) {
				page.Rules = append(page.Rules, foldRule{r.query, s, decl})
			}
		}
	}
	blob, err := json.Marshal(page)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "page.json")
	if err := os.WriteFile(path, blob, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// foldScriptFile writes app.js's part in the two columns, the boost router, the
// `sources` event, the pairing count and the space meter, assembled from the
// shipped app.js.
func foldScriptFile(t *testing.T) string {
	t.Helper()
	src := readConsoleJS(t, "static/app.js")
	prefix := extractJSConst(t, src, "API") + jsStatement(t, src, "const BYTE_UNITS = ") + "let lastPendingCount = null;\n" + boostPrefix
	script := withReachedFunctions(t, prefix, src, "wireBoostRouter", "applySources", "updatePairingBadge", "refreshSpaceMeter", "errorFromResponse")
	requireCarried(t, prefix, script[len(prefix):], src)
	path := filepath.Join(t.TempDir(), "columns.js")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// foldScenario runs the list harness's scenario named as the calling test is
// over the console's own page, on the bridge's machine or, public, behind a
// sign-in.
func foldScenario(t *testing.T, checks int, public bool, with ...func(*Server)) {
	t.Helper()
	listScenario(t, checks, foldScriptFile(t), "", foldPageFile(t, public, with...))
}

// TestTheInlineScriptFoldsEachColumnOnlyForItsStoredChoice: layout.html's
// inline script, which runs before the first paint, sets data-menu and
// data-sections on the root only where local storage holds `icons` under
// bridge-menu and bridge-sections; any other value reads as wide, and a read
// that fails, the theme's among them, takes no other one's choice away.
func TestTheInlineScriptFoldsEachColumnOnlyForItsStoredChoice(t *testing.T) {
	foldScenario(t, 10, false)
}

// TestAPressFoldsAColumnAndAnotherUnfoldsIt: a press of a column's button folds
// that column alone, keeps the choice and renames the button for what the next
// press does; the next takes all of it back and keeps nothing; and neither
// moves the focus or the page, or asks the bridge for anything.
func TestAPressFoldsAColumnAndAnotherUnfoldsIt(t *testing.T) { foldScenario(t, 12, false) }

// TestAColumnFoldsWhereTheChoiceCannotBeKept: in a browser whose storage
// refuses every call, a press still folds a column and another unfolds it.
func TestAColumnFoldsWhereTheChoiceCannotBeKept(t *testing.T) { foldScenario(t, 5, false) }

// TestAColumnFoldsWhereTheBrowserGivesNoStorage: so too, and the page boots,
// where the browser refuses both of its storages whole.
func TestAColumnFoldsWhereTheBrowserGivesNoStorage(t *testing.T) { foldScenario(t, 5, false) }

// TestAFoldedColumnIsFoldedAgainOnTheNextLoad: with both choices kept the next
// page is folded before a module has run, its buttons and titles right once
// they have, and with both taken back the load after that is wide.
func TestAFoldedColumnIsFoldedAgainOnTheNextLoad(t *testing.T) { foldScenario(t, 4, false) }

// TestEverySectionHasAnIconTheSpriteHolds: each of the Browse column's sections,
// their words and order as they were, has its own glyph, that the page's
// sprite holds, drawn only while the column is folded and is a column; and both
// buttons' one glyph is there too.
func TestEverySectionHasAnIconTheSpriteHolds(t *testing.T) { foldScenario(t, 7, false) }

// TestAFoldedLinkKeepsItsAccessibleName: every link of a folded column has the
// accessible name it has wide, from its content, the pairing count and a media
// server's status included: its word is clipped, never taken out or stood in
// for by a label, and its icon, the count and the status dot are drawn whole.
func TestAFoldedLinkKeepsItsAccessibleName(t *testing.T) { foldScenario(t, 5, false) }

// TestNothingThatTakesTheFocusIsOnlyClipped: in a folded column the Tab key
// stops at its button and its links alone. What a strip has no room for and a
// reader can press (the media servers' Manage, the theme, Sign out, the space
// meter's trash) has no box there, nor has the version line, and the space
// meter keeps its bar. With no line on the home network there is no mark for it.
func TestNothingThatTakesTheFocusIsOnlyClipped(t *testing.T) {
	for name, public := range map[string]bool{"Loopback": false, "Public": true} {
		t.Run(name, func(t *testing.T) { foldScenario(t, 8, public) })
	}
}

// TestTheFoldedMenuKeepsAMarkForItsLineOnTheHomeNetwork: whatever the line says,
// the folded menu, which has no room for it, has a button in its place, drawn
// only while the menu is folded and is a column. A press unfolds the menu and
// shows the line, the focus on it.
func TestTheFoldedMenuKeepsAMarkForItsLineOnTheHomeNetwork(t *testing.T) {
	key := config.LANKey{State: config.LANKeyAddress, Address: testLANAddr}
	for name, set := range map[string]func(*Server){
		"Listening": func(s *Server) { listeningState(t, s, consolelan.SourceFile, key) },
		"Waiting":   func(s *Server) { waitingState(t, s, consolelan.ReasonAddressNotOnBox, consolelan.SourceFile, key) },
		"AfterRollback": func(s *Server) {
			s.PrepareConsoleLAN(t.Context(), &ConsoleLANPlan{Port: 7789, FileKey: config.LANKey{State: config.LANKeyEmpty}})
		},
	} {
		t.Run(name, func(t *testing.T) { foldScenario(t, 5, false, set) })
	}
}

// TestAFoldedColumnsLinksCarryTheirWordsAsTitles: while a column shows its
// icons alone each link has its word as a title, a media server keeping its
// own, and unfolded only that one is left. The titles and the buttons follow
// the screen: a window made narrower than the column's width drops them and a
// wider one brings them back, the choice standing throughout.
func TestAFoldedColumnsLinksCarryTheirWordsAsTitles(t *testing.T) { foldScenario(t, 20, false) }

// TestAMediaServerThatGoesOfflineInTheFoldedMenu: a `sources` event that takes
// a media server offline while the menu is folded leaves its link's name, its
// status and its title saying so, folded and unfolded again, and one that
// brings it back likewise, every other link as it was.
func TestAMediaServerThatGoesOfflineInTheFoldedMenu(t *testing.T) { foldScenario(t, 5, false) }

// TestTheBrowseColumnAfterAPageSwap: each time app.js's own boost router swaps
// a player page in over an operator page, the new Browse column's button and
// links are a folded column's, and its button works; the two width listeners
// are there once whatever was swapped.
func TestTheBrowseColumnAfterAPageSwap(t *testing.T) { foldScenario(t, 7, false) }

// TestTheCurrentSectionStaysInsideTheListInALowWindow: where the list has to
// scroll, the section the reader is in lies whole inside it, whatever brought
// the list or changed its size, by the list's own scroll alone, which stays
// where the reader left it while that section shows.
func TestTheCurrentSectionStaysInsideTheListInALowWindow(t *testing.T) { foldScenario(t, 9, false) }

// TestAFoldedColumnsRulesHoldOnlyWhereItIsAColumn holds the stylesheets to the
// widths a column is a column at: every rule keyed on the menu's choice stands
// in app.css under the complement of the shell's one breakpoint, and every one
// keyed on the Browse column's in player.css from 769px, so the drawer and the
// strip below them never see either; each choice sets its column's width by
// that column's token alone, which nothing else sets, and animates nothing; a
// folded link and both buttons are a finger's 44px tall; and the folded menu's
// space meter has its sides in px, as the strip has its width, since in rem
// they leave its bar none under a large browser font.
func TestAFoldedColumnsRulesHoldOnlyWhereItIsAColumn(t *testing.T) {
	sheets := map[string][]queriedRule{}
	for _, path := range []string{"static/app.css", "static/player.css"} {
		sheets[path] = stylesheetRules(t, path)
	}
	for _, c := range []struct{ key, sheet, query, token, wide, folded, link string }{
		{"data-menu", "static/app.css", "not all and (max-width: 1023px)", "--sidebar-w", "248px", "64px", "#primary-nav a"},
		{"data-sections", "static/player.css", "(min-width: 769px)", "--nav-w", "172px", "52px", ".player-section"},
	} {
		root := `:root[` + c.key + `="icons"]`
		widths, tall := map[string]string{}, false
		for path, rules := range sheets {
			for _, r := range rules {
				if v := r.declValue(c.token); v != "" {
					widths[r.query+" "+r.sel] = v
				}
				for _, s := range topLevelSelectors(r.sel) {
					if !strings.Contains(s, c.key) {
						continue
					}
					if path != c.sheet || r.query != c.query || !strings.HasPrefix(s, root) {
						t.Errorf("%s has %q under %q: a rule of this choice begins with %s and stands in %s under %q", path, s, r.query, root, c.sheet, c.query)
					}
					if strings.Contains(r.decl, "transition") || strings.Contains(r.decl, "animation") {
						t.Errorf("%q animates as its column folds: %s", s, strings.TrimSpace(r.decl))
					}
					tall = tall || (s == root+" "+c.link && r.declares("min-height", "44px"))
				}
			}
		}
		if want := map[string]string{" :root": c.wide, c.query + " " + root: c.folded}; !maps.Equal(widths, want) {
			t.Errorf("%s is set by %v, want %v", c.token, widths, want)
		}
		if !tall {
			t.Errorf("no rule gives %s %s a min-height of 44px", root, c.link)
		}
	}
	for _, w := range []struct{ query, sel, prop, value string }{
		{"", ".fold-btn", "width", "44px"},
		{"", ".fold-btn", "height", "44px"},
		{"not all and (max-width: 1023px)", `:root[data-menu="icons"] .space-meter`, "padding-inline", "4px"},
	} {
		if !slices.ContainsFunc(sheets["static/app.css"], func(r queriedRule) bool {
			return r.query == w.query && r.selects(w.sel) && r.declares(w.prop, w.value)
		}) {
			t.Errorf("no rule of app.css under %q gives %s its %s: %s", w.query, w.sel, w.prop, w.value)
		}
	}
}

// TestTheBrowseColumnSticksUnderTheShellsTopBar: from 769px the Browse column's
// button and list stick as one, .player-nav, clear of the shell's top bar where
// there is one, by the height every other sticky head clears it by
// (--list-head-top). Until B1998 the list alone stuck, 16px down, and at a
// tablet's width its first entries went under the 65px bar. It does so at every
// height, folded as wide: the column is never taller than the window leaves over
// the bar at its foot, counted from where the column stands on a page not
// scrolled (--nav-from, main's padding), but for the 104px its button and one
// whole section need, and its list scrolls inside it. Nor
// does a page's end lift it: main's 96px foot is the column's too, but for 8px.
func TestTheBrowseColumnSticksUnderTheShellsTopBar(t *testing.T) {
	const folded = `:root[data-sections="icons"] `
	want := []string{
		"(min-width: 769px) .player-nav: sticky at calc(var(--list-head-top) + var(--space-4)), start",
		"(min-width: 769px) .player-nav nav: relative at 0, ",
	}
	var got []string
	rules := append(stylesheetRules(t, "static/player.css"), stylesheetRules(t, "static/app.css")...)
	for _, r := range rules {
		for _, s := range topLevelSelectors(r.sel) {
			part := strings.TrimPrefix(s, folded)
			// Not the plain rules, a phone's strip, nor the phone's own.
			if p := r.declValue("position"); (p+r.declValue("top")+r.declValue("max-height") != "" || strings.Contains(r.query, "height")) && (part == ".player-nav" || part == ".player-nav nav") && r.query != "" && r.query != "(max-width: 768px)" {
				got = append(got, r.query+" "+s+": "+p+" at "+r.declValue("top")+", "+r.declValue("align-self"))
			}
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("the Browse column stands so, in this order:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, w := range []struct{ query, sel, prop, value string }{
		{"(min-width: 769px)", ".player-nav", "max-height", "max(104px, calc(100dvh - var(--list-head-top) - var(--nav-from) - var(--np-bar-h, var(--bar-h)) - 8px))"},
		{"(min-width: 769px)", ".player-nav", "display", "flex"},
		{"(min-width: 769px)", ".player-nav", "flex-direction", "column"},
		{"(min-width: 769px)", ".sections-fold", "flex", "none"},
		{"(min-width: 769px)", ".player-nav", "margin-bottom", "-88px"},
		{"(min-width: 769px)", ".player-nav", "--nav-from", "22px"},
		{"(max-width: 1023px)", "main", "padding", "22px var(--shell-gutter) 96px"},
		{"not all and (max-width: 1023px)", ".player-nav", "--nav-from", "34px"},
		{"", "main", "padding", "34px var(--shell-gutter) 96px"},
		{"(min-width: 769px)", ".player-nav nav", "min-height", "0"},
		{"(min-width: 769px)", ".player-nav nav", "overflow-y", "auto"},
		{"(min-width: 769px)", ".player-nav nav", "padding", "4px"}, // the links' focus rings, which the list would cut off
	} {
		if !slices.ContainsFunc(rules, func(r queriedRule) bool {
			return r.query == w.query && r.selects(w.sel) && r.declares(w.prop, w.value)
		}) {
			t.Errorf("no rule under %q gives %s its %s: %s", w.query, w.sel, w.prop, w.value)
		}
	}
}
