package admin

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Now Playing, /now (CON025), at the source: what player.css lays out for it
// and what boot.js names it by. Its geometry (no page scroll, the head
// uncovered, every control at its floor) is the record's browser evidence,
// which no Go guard can see.

// nowKey is the selector /now's rules key on: the view route() renders, named
// on itself, which a route, or a boost swapping main's content, takes away with
// it.
const nowKey = `#player-view[data-view="now"]`

// queriedRule is a stylesheet's rule with the @media query it sits in, ""
// at the top level.
type queriedRule struct {
	query string
	touchRule
}

// stylesheetRules is every rule of the stylesheet at path (comments
// stripped), each with its @media query; @supports and @keyframes blocks are
// left out.
func stylesheetRules(t *testing.T, path string) []queriedRule {
	t.Helper()
	css := cssCommentRe.ReplaceAllString(readFile(t, path), "")
	var out []queriedRule
	for i := 0; i < len(css); {
		open := strings.IndexByte(css[i:], '{')
		if open < 0 {
			break
		}
		open += i
		head := strings.TrimSpace(css[i:open])
		depth, j := 0, open
		for ; j < len(css); j++ {
			if css[j] == '{' {
				depth++
			} else if css[j] == '}' {
				if depth--; depth == 0 {
					break
				}
			}
		}
		if j >= len(css) {
			t.Fatalf("%s: a block opened at %d never closes", path, open)
		}
		switch {
		case strings.HasPrefix(head, "@media"):
			q := strings.TrimSpace(strings.TrimPrefix(head, "@media"))
			for _, r := range touchRulesOf(css[open+1 : j]) {
				out = append(out, queriedRule{q, r})
			}
		case !strings.HasPrefix(head, "@"):
			out = append(out, queriedRule{"", touchRule{head, css[open+1 : j]}})
		}
		i = j + 1
	}
	return out
}

// nowRulesOf is every rule of rules whose selector names /now's key.
func nowRulesOf(rules []queriedRule) []queriedRule {
	var out []queriedRule
	for _, r := range rules {
		if strings.Contains(r.sel, nowKey) {
			out = append(out, r)
		}
	}
	return out
}

// topLevelSelectors is a selector list's selectors, split at its commas
// outside parentheses (an :is() or :has() list stays whole).
func topLevelSelectors(sel string) []string {
	var out []string
	depth, from := 0, 0
	for i, c := range sel {
		switch c {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				out = append(out, strings.TrimSpace(sel[from:i]))
				from = i + 1
			}
		}
	}
	return append(out, strings.TrimSpace(sel[from:]))
}

// declValue is the value the rule gives prop, white space folded, or "".
func (r touchRule) declValue(prop string) string {
	v := ""
	for _, d := range strings.Split(r.decl, ";") {
		if k, val, ok := strings.Cut(d, ":"); ok && strings.TrimSpace(k) == prop {
			v = strings.Join(strings.Fields(val), " ")
		}
	}
	return v
}

// TestNowIsKeyedOnTheViewsName pins /now's key (CON025): route() names the
// route it renders on the view (data-view), never on the body, and every
// rule player.css gives /now keys on that name through the body's :has(), so
// a boost that swaps an operator page into main takes the key with the view,
// where a body class would outlive it (no route() runs there); no stylesheet
// keys on a body class or attribute naming now; and the page's own "Nothing
// playing" shows only while the body holds no bar, following the bar's
// visibility.
func TestNowIsKeyedOnTheViewsName(t *testing.T) {
	route := extractJSFunction(t, stripJSComments(readFile(t, "static/player/boot.js")), "route")
	if !strings.Contains(route, `view.setAttribute("data-view", `) {
		t.Error(`route() does not name the route it renders on the view (view.setAttribute("data-view", …))`)
	}
	for _, body := range []string{"document.body.classList", "document.body.dataset", "document.body.setAttribute", "document.documentElement.classList"} {
		if strings.Contains(route, body) {
			t.Errorf("route() keys the page on the body (%s): a boost into an operator page runs no route() to take it back", body)
		}
	}
	rules := stylesheetRules(t, "static/player.css")
	now := nowRulesOf(rules)
	if len(now) < 10 {
		t.Fatalf("player.css gives /now %d rules keyed on %s: the reader or the key has moved", len(now), nowKey)
	}
	keyed := regexp.MustCompile(`^body(\.[\w-]+)*:has\(` + regexp.QuoteMeta(nowKey) + `\)`)
	for _, r := range now {
		for _, s := range topLevelSelectors(r.sel) {
			if !keyed.MatchString(s) {
				t.Errorf("%q (in %q) styles /now but does not key on the body's :has(%s)", s, r.query, nowKey)
			}
		}
	}
	bodyNow := regexp.MustCompile(`(^|[\s,>+~(])(body|html|:root)(\.[\w-]*now\b|\[data-[\w-]+="?now)`)
	for _, path := range []string{"static/player.css", "static/app.css"} {
		for _, r := range stylesheetRules(t, path) {
			if bodyNow.MatchString(r.sel) {
				t.Errorf("%s keys on a body class or attribute naming now (%q): a boost would leave it behind", path, r.sel)
			}
		}
	}
	shows := false
	for _, r := range now {
		if r.query == "" && strings.Contains(r.sel, "body.has-player-bar:has(") && strings.Contains(r.sel, ".player-empty") && r.declares("display", "none") {
			shows = true
		}
	}
	if !shows {
		t.Error("no rule hides /now's Nothing playing while the body holds the bar (body.has-player-bar), so the words do not follow the bar")
	}
}

// TestNowLaysTheBarOutInTheContentWell pins at the source (CON025) where the
// bar stands on /now: fixed in the content well under the shell's top bar
// (z-index 30), so the drawer opens over it, at the sidebar's edge or, where
// the shell drops it, the window's; main's bottom inset and the menu's and
// the queue's offset replaced by plain values of /now's own, no rule of /now
// reading the bar's height (--np-bar-h, --player-bottom-inset), which the bar
// itself sets; More, the opener and the button beside it not drawn there, nor
// the seek up to 768px; and no floor a coarse pointer's control takes lowered.
func TestNowLaysTheBarOutInTheContentWell(t *testing.T) {
	now := nowRulesOf(stylesheetRules(t, "static/player.css"))
	bar := `body:has(` + nowKey + `) .npbar`
	body := `body:has(` + nowKey + `)`
	var z string
	for _, r := range now {
		if r.query == "" && r.selects(bar) {
			if v := r.declValue("z-index"); v != "" {
				z = v
			}
			for _, w := range [][2]string{{"position", "fixed"}, {"bottom", "0"}} {
				if !r.declares(w[0], w[1]) {
					t.Errorf("%s does not set %s: %s", bar, w[0], w[1])
				}
			}
			if r.declValue("top") == "" {
				t.Errorf("%s sets no top: the bar is not placed in the content well under the page's head", bar)
			}
		}
	}
	if n, err := strconv.Atoi(z); err != nil || n >= 30 {
		t.Errorf("the bar on /now stands at z-index %q, not under the shell's top bar's 30: the drawer would open under it", z)
	}
	insets := map[string]string{}
	for _, r := range now {
		for _, p := range []string{"--player-bottom-inset", "--np-panel-bottom", "--npbar-left"} {
			if v := r.declValue(p); v != "" {
				insets[p+" "+r.query] = v
			}
		}
		for _, v := range []string{"var(--np-bar-h", "var(--player-bottom-inset"} {
			if strings.Contains(r.decl, v) {
				t.Errorf("%q (in %q) reads %s): on /now the bar's height is the page's, and a rule sizing by it feeds back", r.sel, r.query, v)
			}
		}
	}
	for p, want := range map[string]string{"--player-bottom-inset ": "", "--np-panel-bottom ": "", "--npbar-left ": "0px", "--npbar-left not all and (max-width: 1023px)": "var(--sidebar-w)"} {
		if got, ok := insets[p]; !ok || (want != "" && got != want) {
			t.Errorf("/now does not set %s to %q (it sets %q)", strings.TrimSpace(p), want, got)
		}
	}
	hidden := map[string]bool{}
	for _, r := range now {
		for _, s := range []string{".np-more", ".np-open", ".np-expand"} {
			if r.query == "" && strings.HasPrefix(r.sel, body+" ") && strings.Contains(r.sel, s) && r.declares("display", "none") {
				hidden[s] = true
			}
		}
		if strings.Contains(r.sel, ".np-seek") && r.declValue("display") != "" && r.declValue("display") != "none" &&
			!strings.Contains(r.query, "min-width: 769px") {
			t.Errorf("%q (in %q) draws the seek on /now up to 768px, where it lands only at its change", r.sel, r.query)
		}
		for _, s := range topLevelSelectors(r.sel) {
			// A button's glyph, and the ring drawn in the glyph's place, are no target.
			if strings.HasSuffix(s, " .np-ico") || strings.HasSuffix(s, " .np-btn-busy::after") ||
				!regexp.MustCompile(`np-btn|np-open|np-expand|np-seek|np-vol|np-pick|np-queue-title|np-queue-remove|crumb-link|np-title`).MatchString(s) {
				continue
			}
			for _, p := range []string{"min-width", "min-height", "width", "height"} {
				if m := regexp.MustCompile(`^(\d+(?:\.\d+)?)px$`).FindStringSubmatch(r.declValue(p)); m != nil {
					if px, _ := strconv.ParseFloat(m[1], 64); px < 44 {
						t.Errorf("%q (in %q) sets %s %spx, under a finger's 44px", s, r.query, p, m[1])
					}
				}
			}
		}
	}
	for _, s := range []string{".np-more", ".np-open", ".np-expand"} {
		if !hidden[s] {
			t.Errorf("/now draws %s, which the page does not draw", s)
		}
	}
}

// TestWhatStandsBesideTheSidebarFlipsWithTheShell (CON025): the four rules of
// player.css reading var(--sidebar-w), which stand the bar and the band beside
// the shell's sidebar, hold under the complement of app.css's one query that
// drops it, (max-width: 1023px): under (min-width: 1024px) a window zoomed to
// 1023.5px matched neither, and the bar stood under the sidebar still drawn.
// app.css names the shell's width in that query and in that same complement,
// which holds what is the sidebar's alone, the menu folded to its icons
// (B1998), and in no other.
func TestWhatStandsBesideTheSidebarFlipsWithTheShell(t *testing.T) {
	const shell, beside = "(max-width: 1023px)", "not all and (max-width: 1023px)"
	heads := 0
	for _, m := range regexp.MustCompile(`@media([^{]*)\{`).FindAllStringSubmatch(cssCommentRe.ReplaceAllString(readFile(t, "static/app.css"), ""), -1) {
		switch q := strings.TrimSpace(m[1]); {
		case q == shell:
			heads++
		case q != beside && (strings.Contains(q, "1023px") || strings.Contains(q, "1024px")):
			t.Errorf("app.css has the @media head %q, neither %q nor its complement %q: what stands beside the sidebar cannot follow it", q, shell, beside)
		}
	}
	if heads == 0 {
		t.Fatalf("app.css has no @media head %q: the shell's breakpoint has moved", shell)
	}
	var readers []string
	for _, r := range stylesheetRules(t, "static/player.css") {
		if strings.Contains(r.decl, "var(--sidebar-w)") {
			readers = append(readers, r.sel+" in "+r.query)
			if r.query != beside {
				t.Errorf("%q reads var(--sidebar-w) under %q, not %q: between the two it stands under the sidebar", r.sel, r.query, beside)
			}
		}
	}
	if len(readers) != 4 {
		t.Errorf("player.css has %d rules reading var(--sidebar-w), not four: %q", len(readers), readers)
	}
}

// TestTheBarsOpenerTakesAFingersSquare replaces the docked bar's title link
// square (CON025): the opener, a player link to /now, is positioned in the
// words' block (.np-now) over the cover alone, 48px, in the three zones, and
// over the cover and the words wherever the bar is one row (barRowQuery), the
// words' block a finger's 44px tall and grown to its column up to 640px and
// wherever a pointer is coarse; on /now, where the opener is not drawn, the
// title is the album's link and its block takes the square.
func TestTheBarsOpenerTakesAFingersSquare(t *testing.T) {
	rules := stylesheetRules(t, "static/player.css")
	top := func(sel, prop, value string) bool {
		for _, r := range rules {
			if r.query == "" && r.selects(sel) && r.declares(prop, value) {
				return true
			}
		}
		return false
	}
	for _, w := range [][3]string{
		{".np-now", "position", "relative"}, {".np-open", "position", "absolute"},
		{".np-open", "width", "48px"}, {".np-open", "height", "48px"},
	} {
		if !top(w[0], w[1], w[2]) {
			t.Errorf("%s does not set %s: %s, so the opener is not over the cover alone in the three zones", w[0], w[1], w[2])
		}
	}
	if !anyRule(mediaRulesOf(t, "static/player.css", barRowQuery), ".np-open", "inset", "0") {
		t.Error("where the bar is one row the opener does not cover the cover and the words (inset: 0)")
	}
	for _, q := range []string{"(max-width: 640px)", "(any-pointer: coarse)"} {
		rs := mediaRulesOf(t, "static/player.css", q)
		for _, w := range [][3]string{{".np-meta", "flex", "1 1 auto"}, {".np-meta", "min-height", "44px"}} {
			if !anyRule(rs, w[0], w[1], w[2]) {
				t.Errorf("%s: %s does not set %s: %s, so the opener over the words is no finger's square", q, w[0], w[1], w[2])
			}
		}
	}
	title := `body:has(` + nowKey + `) .np-title`
	for _, w := range [][3]string{
		{title, "position", "relative"}, {title, "min-height", "44px"},
		{title + " a::after", "content", `""`}, {title + " a::after", "position", "absolute"}, {title + " a::after", "inset", "0"},
	} {
		if !top(w[0], w[1], w[2]) {
			t.Errorf("%s does not set %s: %s, so the title's album link on /now is one line of its words", w[0], w[1], w[2])
		}
	}
}

// TestTheOpenerCoversTheWordsWhereTheBarIsOneRow (CON025, B1995): the opener
// covers the words (inset: 0) under one query, the query nowplaying.js's row
// reads (refs.row) and the query of the block that lays the one row out, so
// the title is its album's link in the three zones and words alone in the one
// row, for a mouse in a narrow window as for a finger. That query begins right
// where the phone's layout ends: a window zoomed to 768.5px, which neither the
// phone's block nor one from 769px held, is one row for every pointer, where
// it kept three zones its buttons do not fit.
func TestTheOpenerCoversTheWordsWhereTheBarIsOneRow(t *testing.T) {
	var at []string
	for _, r := range stylesheetRules(t, "static/player.css") {
		if r.selects(".np-open") && r.declares("inset", "0") {
			at = append(at, r.query)
		}
	}
	row := regexp.MustCompile(`refs\.row = [^;]*matchMedia\("([^"]*)"\)`).FindStringSubmatch(stripJSComments(readFile(t, "static/player/nowplaying.js")))
	if row == nil || row[1] != barRowQuery || !slices.Equal(at, []string{barRowQuery}) {
		t.Fatalf("player.css's opener covers the words under %q, and nowplaying.js's row reads %q: both are %q alone", at, row, barRowQuery)
	}
	if areas, rows := barAreas(mediaRulesOf(t, "static/player.css", barRowQuery)); len(rows) == 0 || rows[0] != "now ctl extra" {
		t.Errorf("the block of the opener's query lays the bar out in %q, not in one row of its controls", areas)
	}
	for _, w := range []struct {
		w      float64
		coarse bool
		row    bool
	}{
		{768, false, true}, {768.5, false, true}, {769, false, true}, {1219, false, true}, {1219.5, false, false}, {1220, false, false},
		{768, true, true}, {768.5, true, true}, {769, true, true}, {1219.5, true, true}, {1920, true, true},
	} {
		if got := (barWindow{w: w.w, h: 900, coarse: w.coarse}).holds(t, barRowQuery); got != w.row {
			t.Errorf("at %gpx (a coarse pointer %t) the bar is one row: %t, want %t", w.w, w.coarse, got, w.row)
		}
	}
}

// TestNowsCoverStandsApartFromTheWordsInLandscape (CON025): wider than tall
// from 769px, /now's cover keeps a gap of its own before the words, a margin
// inside its column: everywhere else on /now the cover's box is its column's
// width (width: 100%), and a margin beside a box that wide ran out of the
// column, the cover meeting the words. The gap's rendered width is the
// record's browser evidence.
func TestNowsCoverStandsApartFromTheWordsInLandscape(t *testing.T) {
	const landscape = "(min-width: 769px) and (orientation: landscape)"
	art := `body:has(` + nowKey + `) .np-art`
	margin, width := "", ""
	for _, r := range nowRulesOf(stylesheetRules(t, "static/player.css")) {
		if r.query == landscape && r.selects(art) {
			if v := r.declValue("margin-inline-end"); v != "" {
				margin = v
			}
			if v := r.declValue("width"); v != "" {
				width = v
			}
		}
	}
	if margin == "" {
		t.Fatalf("no rule in %s gives /now's cover a gap before the words (margin-inline-end)", landscape)
	}
	if width != "auto" {
		t.Errorf("in %s /now's cover keeps the width %q beside its margin of %s: a box its column's width, with a margin past it, reaches the words (width: auto is the column less the margin)",
			landscape, width, margin)
	}
}

// TestAShortLandscapeWindowTakesTheShortLayoutWhole (CON025): a window 500px
// tall or less and wider than tall from 769px matches both of /now's blocks,
// and the short one wins whole by order alone: each property a landscape rule
// declares, a later rule of exactly (max-height: 500px) declares on its selector.
func TestAShortLandscapeWindowTakesTheShortLayoutWhole(t *testing.T) {
	const landscape, short = "(min-width: 769px) and (orientation: landscape)", "(max-height: 500px)"
	rules := stylesheetRules(t, "static/player.css")
	seen := 0
	for i, r := range rules {
		if r.query != landscape {
			continue
		}
		for _, d := range strings.Split(r.decl, ";") {
			prop, _, ok := strings.Cut(d, ":")
			if prop = strings.TrimSpace(prop); !ok || prop == "" {
				continue
			}
			seen++
			if !slices.ContainsFunc(rules[i+1:], func(s queriedRule) bool { return s.query == short && s.selects(r.sel) && s.declValue(prop) != "" }) {
				t.Errorf("%s's %s under %s: no later rule under %s declares it, so a short landscape window keeps it", r.sel, prop, landscape, short)
			}
		}
	}
	if seen == 0 {
		t.Fatalf("no rule of player.css under %s declares anything: the reader or the block has moved", landscape)
	}
}

// TestNowsCoverlessAlbumKeepsTheCoversSquare (CON025): an album with no cover
// draws its mark on /now in the square its cover would take, centred in the
// cover's column, on the cover's ground with its radius and its ring: /now
// gives the cover's box to the image, so the mark stood alone, a faint note
// in an empty column. The square's rendered size is the record's browser
// evidence.
func TestNowsCoverlessAlbumKeepsTheCoversSquare(t *testing.T) {
	mark := `body:has(` + nowKey + `) .np-art.cover-empty::after`
	got := map[string]string{}
	for _, r := range nowRulesOf(stylesheetRules(t, "static/player.css")) {
		if r.query == "" && r.selects(mark) {
			for _, p := range []string{"width", "height", "margin", "background", "border-radius", "box-shadow"} {
				if v := r.declValue(p); v != "" {
					got[p] = v
				}
			}
		}
	}
	for p, want := range map[string]string{
		"width": "min(100cqw, 100cqh)", "height": "min(100cqw, 100cqh)", "margin": "auto",
		"background": "var(--bg-elev)", "border-radius": "var(--cover-radius)", "box-shadow": "var(--cover-ring)",
	} {
		if got[p] != want {
			t.Errorf("/now's mark of an album with no cover sets %s %q, want %q: it is not the cover's square", p, got[p], want)
		}
	}
}

// TestNowsTitleAndShortWindowShowWhatTheirClipsHid (CON025): /now's title,
// three lines at most, clips what overflows it, so the focus ring of its
// album's link is drawn around the title's block (:has(a:focus-visible)),
// which the clip does not reach; and a window 500px tall or less centres the
// bar's rows only where they fit (align-content: safe center), so rows taller
// than the window start at its top, where its scroll reaches them.
func TestNowsTitleAndShortWindowShowWhatTheirClipsHid(t *testing.T) {
	now := nowRulesOf(stylesheetRules(t, "static/player.css"))
	ring := `body:has(` + nowKey + `) .np-title:has(a:focus-visible)`
	bar := `body:has(` + nowKey + `) .npbar`
	drawn, safe := false, false
	for _, r := range now {
		if r.query == "" && r.selects(ring) && r.declValue("outline") != "" && r.declValue("outline") != "none" {
			drawn = true
		}
		if r.query == "(max-height: 500px)" && r.selects(bar) && r.declValue("align-content") == "safe center" {
			safe = true
		}
	}
	if !drawn {
		t.Errorf("no rule draws the focus ring of /now's album link around the title's block (%s): the title's clip cuts the link's own", ring)
	}
	if !safe {
		t.Error("a window 500px tall or less centres /now's rows whether they fit or not: rows taller than it begin above its top, out of the scroll's reach (align-content: safe center)")
	}
}
