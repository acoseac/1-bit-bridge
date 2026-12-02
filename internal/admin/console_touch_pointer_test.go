package admin

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The console by touch, by the pointer and on a phone's and a tablet's pages
// (B1021's second PR): what player.css and app.css give a coarse pointer at
// every width, the bar's one row and its More (CON025), the hover paints that
// wait for a pointer that hovers, a phone's text, the tablet band and the
// narrow grids, pinned at the source on every host. What the rules do in a
// real engine is the record's WebKit evidence, which no Go guard can see.

// mediaRulesOf is every rule of the stylesheet at path whose @media query is
// query exactly (comments stripped first), where cssMediaBlocks takes every
// query that begins with it.
func mediaRulesOf(t *testing.T, path, query string) []touchRule {
	t.Helper()
	css := cssCommentRe.ReplaceAllString(readFile(t, path), "")
	var rules []touchRule
	head := "@media " + query
	for at := strings.Index(css, head); at >= 0; {
		rest := css[at+len(head):]
		if strings.HasPrefix(strings.TrimLeft(rest, " \t\n"), "{") {
			rules = append(rules, touchRulesOf(cssMediaBlocks(css[at:], query)[0])...)
		}
		next := strings.Index(rest, head)
		if next < 0 {
			break
		}
		at += len(head) + next
	}
	if len(rules) == 0 {
		t.Fatalf("no rule found in %s's %s blocks: the reader has stopped finding them", path, query)
	}
	return rules
}

// TestEveryControlTakesAFingerWhereACoarsePointerIs pins B1021's touch sizes
// at the source: in an (any-pointer: coarse) block of each stylesheet, which
// holds at every width, the bar's buttons, the output menu's picks, the queue
// panel's entries and Remove, and the player's sections and crumbs are at
// least 44px, a crumb at least 44px wide with its words at its middle, the
// transport's buttons, the queue's entries and a trail's wrapped rows of
// crumbs 8px apart; and app.css's operator controls (a button, an <a
// class="btn"> made an inline-block that a min-height grows, a select, a
// switch's row, the gear, a summary row) are 44px, a radio's glyph 24px in a
// 44px label row, the Player page's radio, which no label holds, a 44px target
// itself, and the buttons of a row of actions (the UPnP page's, a page's or a
// dialog's row-actions) 8px apart, where 6.4px and a space's 4.3px stood.
func TestEveryControlTakesAFingerWhereACoarsePointerIs(t *testing.T) {
	for _, file := range []struct {
		path  string
		wants [][3]string
	}{
		{"static/player.css", [][3]string{
			{".np-btn", "min-width", "44px"}, {".np-btn", "min-height", "44px"},
			{".np-btn-sm", "min-width", "44px"}, {".np-btn-sm", "min-height", "44px"},
			{".np-transport", "gap", "var(--space-2)"},
			{".np-pick", "min-height", "44px"},
			{".np-queue-list", "gap", "var(--space-2)"},
			{".np-queue-title", "min-height", "44px"},
			{".np-queue-remove", "min-width", "44px"}, {".np-queue-remove", "min-height", "44px"},
			{".player-section", "min-height", "44px"},
			{".crumb-link", "min-height", "44px"},
			{".crumb-link", "min-width", "44px"}, {".crumb-link", "text-align", "center"},
			{".crumb-list", "row-gap", "var(--space-2)"},
		}},
		{"static/app.css", [][3]string{
			{".btn", "min-height", "44px"},
			{"a.btn", "display", "inline-block"},
			{"select", "min-height", "44px"},
			{"label.checkbox", "min-height", "44px"},
			{".tray-toggle", "width", "44px"}, {".tray-toggle", "height", "44px"},
			{"summary", "min-height", "44px"},
			{`input[type="radio"]`, "width", "24px"}, {`input[type="radio"]`, "height", "24px"},
			{`label:has(> input[type="radio"])`, "min-height", "44px"},
			{`td > input[type="radio"]`, "width", "44px"}, {`td > input[type="radio"]`, "height", "44px"},
			{".upnp-upstream-actions", "gap", "var(--space-2)"},
			{"div.row-actions", "display", "flex"}, {"div.row-actions", "flex-wrap", "wrap"},
			{"div.row-actions", "gap", "var(--space-2)"},
		}},
	} {
		rules := mediaRulesOf(t, file.path, "(any-pointer: coarse)")
		for _, w := range file.wants {
			if !anyRule(rules, w[0], w[1], w[2]) {
				t.Errorf("%s's (any-pointer: coarse) block does not give %s %s: %s, so a finger on a tablet or a touch laptop meets a mouse's size",
					file.path, w[0], w[1], w[2])
			}
		}
	}
	// A table cell's actions from 641px, where the phone's column of them
	// ends: 8px apart side by side and once their column wraps them (the
	// Paired Devices page's three touched at 0px), the cell still a table
	// cell, whose borders are the table's, and a cell of one button or none
	// left as it was.
	cell := mediaRulesOf(t, "static/app.css", "(any-pointer: coarse) and (min-width: 641px)")
	if !anyRule(cell, "table.rows td.row-actions > .btn:not(:last-child)", "margin-inline-end", "8px") ||
		!anyRule(cell, "table.rows td.row-actions:has(> .btn + .btn) > .btn", "margin-block", "4px") {
		t.Error("from 641px under a coarse pointer a table cell's actions stand a space apart, and touch once wrapped")
	}
	for _, r := range cell {
		if strings.Contains(r.sel, "td.row-actions") && strings.Contains(r.decl, "display") {
			t.Errorf("%s sets the action cell's display, which takes it out of the table's collapsed borders", r.sel)
		}
	}
}

// TestTheOutputMenuScrollsRatherThanSqueezeAPick pins at the source that no
// child of the output menu shrinks, whatever the pointer: the menu is a column
// the room above the bar caps, and a coarse pointer's 44px floor stands in for
// a flex item's own minimum, its words' height, so a short window squeezed the
// bridge's pick to 44px and ran its words over the line below it (WebKit at
// 568 by 320 and 844 by 390, and at 320 by 568 while a long title played).
// Each child keeps its height, outside every @media block, and the menu
// scrolls inside.
func TestTheOutputMenuScrollsRatherThanSqueezeAPick(t *testing.T) {
	css := cssCommentRe.ReplaceAllString(readFile(t, "static/player.css"), "")
	for _, b := range cssMediaBlocks(css, "") {
		css = strings.Replace(css, b, "", 1)
	}
	if !anyRule(touchRulesOf(css), ".np-menu > *", "flex-shrink", "0") {
		t.Error("a child of the output menu shrinks below its words where they outgrow the room above the bar")
	}
}

// TestTheBarIsOneRowAndItsMoreLaysOutTheRest pins the bar wherever a finger
// may be (CON025) at the source: up to 768px whatever the pointer, and from
// 769px under a coarse pointer, it is one row of its controls (up to 768px the
// words, Play and Next, Output and More, over the times' row; from 769px the
// words, Previous, Play and Next, the extras, the rail on its top edge), each
// layout leaving out of the folded bar what its row has no room for (the
// toggles, Previous, Stop, the queue's button and Mute up to 768px; the times
// and the seek, the toggles, Stop, Mute, the volume and the chip from 769px,
// where a player page's bar can be 556px wide), which its More lays out again
// in rows of the bar's own nodes, 8px apart, by one template and one override
// after it for a window 500px tall or less, so no window height falls between
// two blocks (500.5px fell between 500 and 501); up to 768px that override,
// every control in one row, only from 720px, where the bridge's ten buttons
// leave its words 80px (at 641px they left none, and below it eight buttons
// overlapped the transport at 375px). More is no control of the bar's three
// zones or of the empty strip, and the rows B1021 gave the folded bar under a
// coarse pointer from 641px and on a phone up to 480px are gone.
func TestTheBarIsOneRowAndItsMoreLaysOutTheRest(t *testing.T) {
	const (
		phone      = "(max-width: 768px)"
		phoneShort = "(min-width: 720px) and (max-width: 768px) and (max-height: 500px)"
		wide       = "(any-pointer: coarse) and (min-width: 769px)"
		wideShort  = "(any-pointer: coarse) and (min-width: 769px) and (max-height: 500px)"
	)
	for _, c := range []struct {
		query  string
		rows   []string
		leaves []string
	}{
		{phone, []string{"now ctl extra", "scrub scrub scrub"}, []string{".np-btn-toggle", ".np-prev", ".np-stop", ".np-queue-toggle", ".np-mute"}},
		{wide, []string{"now ctl extra"}, []string{".np-scrub", ".np-btn-toggle", ".np-stop", ".np-mute", ".np-vol", ".np-chip"}},
	} {
		rules := mediaRulesOf(t, "static/player.css", c.query)
		if areas, rows := areasOf(rules, ".npbar"); strings.Join(rows, "|") != strings.Join(c.rows, "|") {
			t.Errorf("%s: the folded bar's rows are %q, want one row of its controls %q", c.query, areas, c.rows)
		}
		for _, w := range [][3]string{
			{".np-center", "display", "contents"}, {".np-now", "grid-area", "now"}, {".np-transport", "grid-area", "ctl"},
			{".np-scrub", "grid-area", "scrub"}, {".np-extra", "grid-area", "extra"}, {".np-more", "display", "grid"},
		} {
			if !anyRule(rules, w[0], w[1], w[2]) {
				t.Errorf("%s: %s does not set %s: %s", c.query, w[0], w[1], w[2])
			}
		}
		for _, cls := range c.leaves {
			if !anyRule(rules, ".npbar:not(.npbar-more) "+cls, "display", "none") {
				t.Errorf("%s: the folded bar keeps %s, which its one row has no room for", c.query, cls)
			}
		}
	}
	wideRules := mediaRulesOf(t, "static/player.css", wide)
	if !anyRule(wideRules, ".npbar", "grid-template-columns", "minmax(0, 1fr) auto auto") {
		t.Error("from 769px under a coarse pointer the words do not take the row's room the transport and the extras leave")
	}
	if !anyRule(wideRules, ".npbar:not(.npbar-more):not(.npbar-empty) .np-rail", "display", "block") {
		t.Error("from 769px under a coarse pointer the folded bar, holding no seek, does not show where the track is on its rail")
	}
	for _, c := range []struct {
		query string
		rows  []string
	}{
		{phone, []string{"now now extra", "ctl ctl ctl", "scrub scrub scrub"}},
		{phoneShort, []string{"now ctl extra", "scrub scrub scrub"}},
		{wide, []string{"now now extra", "ctl ctl ctl", "scrub scrub scrub"}},
		{wideShort, []string{"now ctl", "scrub extra"}},
	} {
		if areas, rows := areasOf(mediaRulesOf(t, "static/player.css", c.query), ".npbar.npbar-more"); strings.Join(rows, "|") != strings.Join(c.rows, "|") {
			t.Errorf("%s: More lays the bar out in %q, want %q", c.query, areas, c.rows)
		}
	}
	for _, q := range []string{phone, wide} {
		if !anyRule(mediaRulesOf(t, "static/player.css", q), ".npbar.npbar-more", "row-gap", "var(--space-2)") {
			t.Errorf("%s: More's rows do not stand 8px apart, the extras 4px over the transport", q)
		}
	}
	css := cssCommentRe.ReplaceAllString(readFile(t, "static/player.css"), "")
	for _, b := range cssMediaBlocks(css, "(max-width: 768px) and (max-height: 500px)") {
		for _, r := range touchRulesOf(b) {
			if r.selects(".npbar.npbar-more") && r.sets("grid-template-areas") {
				t.Error("More lays every control in one row in a short window narrower than 720px, where the bridge's ten buttons leave its words nothing")
			}
		}
	}
	if strings.Contains(css, "(min-height: 501px)") {
		t.Error("a block for windows taller than 500px is back: a template by two height blocks leaves the heights between them none")
	}
	// What the cascade gives a short window is the last of these declarations:
	// each once in the template's block, then once in the short window's, so a
	// second copy of the template after the override, which leaves both blocks'
	// own rules as they are, is told.
	for _, pair := range [][2]string{{phone, phoneShort}, {wide, wideShort}} {
		if got := barDeclarations(css, ".npbar.npbar-more", "grid-template-areas", pair[0], pair[1]); strings.Join(got, " | ") != pair[0]+" | "+pair[1] {
			t.Errorf("More's rows are set in %q, want once in %s's block and then once in its short window's", got, pair[0])
		}
	}
	rest := css
	for _, b := range cssMediaBlocks(css, "") {
		rest = strings.Replace(rest, b, "", 1)
	}
	if !anyRule(touchRulesOf(rest), ".np-more", "display", "none") {
		t.Error("More is a control of the bar's three zones, where every control has its place")
	}
	if !anyRule(touchRulesOf(css), `.npbar-empty[data-output="browser"] .np-more`, "display", "none") {
		t.Error("the empty strip offers More, with nothing more to lay out")
	}
	for _, q := range []string{"(any-pointer: coarse) and (min-width: 641px)", "(max-width: 480px)", "(max-width: 640px)"} {
		for _, b := range cssMediaBlocks(css, q) {
			for _, r := range touchRulesOf(b) {
				if r.selects(".npbar") && r.sets("grid-template-areas") {
					t.Errorf("a %s block gives the folded bar rows of its own (%s): its controls are one row", q, strings.TrimSpace(r.decl))
				}
			}
		}
	}
}

// TestTheBarsTitleLinkTakesAFingersSquare pins at the source (CON025) that
// wherever a finger may be (up to 640px, and wherever any pointer is coarse)
// the bar's title link takes its words' whole block, at least 44px tall and
// as wide as the words' column: the block (.np-meta) is the link's positioned
// box, grown to the column and centring the words where they stood, and the
// link's ::after covers it. Its box was one line of its words, a one-letter
// title's 11 by 16px, and it is B1061's link. The square a finger meets is
// the browser's measurement, which no Go guard can see.
func TestTheBarsTitleLinkTakesAFingersSquare(t *testing.T) {
	for _, q := range []string{"(max-width: 640px)", "(any-pointer: coarse)"} {
		rules := mediaRulesOf(t, "static/player.css", q)
		for _, w := range [][3]string{
			{".np-meta", "position", "relative"}, {".np-meta", "flex", "1 1 auto"}, {".np-meta", "min-height", "44px"},
			{".np-meta", "justify-content", "center"},
			{".np-title a[data-route]::after", "content", `""`}, {".np-title a[data-route]::after", "position", "absolute"},
			{".np-title a[data-route]::after", "inset", "0"},
		} {
			if !anyRule(rules, w[0], w[1], w[2]) {
				t.Errorf("%s: %s does not set %s: %s, so the title link is one line of its words", q, w[0], w[1], w[2])
			}
		}
	}
}

// TestMoresChipLeavesTheTitleItsSquare pins at the source (CON025) that with
// More open under a coarse pointer from 769px the format chip takes a box 9em
// wide and wraps, its whole text on two lines at most, its lines ending by
// the extras: the extras' auto column takes its whole width first, and on one
// line the bridge's "DSD converted to PCM 176.4/24", 195px in the rendered
// font, left the words' block 0px of a 1024px player page's bar, so the
// title link had no square and the cover ran onto the chip. The short
// window's override sets no chip of its own, so the bound holds there too.
// The square and the lines are the browser's measurement, which no Go guard
// can see.
func TestMoresChipLeavesTheTitleItsSquare(t *testing.T) {
	const wide = "(any-pointer: coarse) and (min-width: 769px)"
	rules := mediaRulesOf(t, "static/player.css", wide)
	for _, w := range [][3]string{
		{".npbar-more .np-chip", "max-width", "9em"}, {".npbar-more .np-chip", "white-space", "normal"},
		{".npbar-more .np-chip", "text-align", "end"},
	} {
		if !anyRule(rules, w[0], w[1], w[2]) {
			t.Errorf("%s: %s does not set %s: %s, so a long chip takes the title's column", wide, w[0], w[1], w[2])
		}
	}
	for _, r := range mediaRulesOf(t, "static/player.css", wide+" and (max-height: 500px)") {
		if strings.Contains(r.sel, ".np-chip") {
			t.Errorf("the short window's override sets the chip (%s { %s }), which More's bound alone sizes", r.sel, strings.TrimSpace(r.decl))
		}
	}
}

// TestMoresColumnsKeepTheTitlesSquare pins at the source (CON025) that with
// More open under a coarse pointer from 769px the words' column is the
// layout's to keep: 104px at least where More takes three rows (the cover's
// 48, its 12px gap and the title link's 44px square) and 160px where the
// window is 500px tall or less, where the column holds the times and the
// seek too (two times past an hour and a 44px seek with their gaps, 155.4px
// in the rendered font); and that the bridge's volume, fixed while its player
// is chosen and so disabled, gives More its room. With a classic scrollbar a
// 1024px player page's bar is 541px, and the column, sized by what the
// extras left, held the title link's square to 33.5px beside the bridge's
// chip. The folded bar's columns are as they were. The square and the
// columns are the browser's measurement, which no Go guard can see.
func TestMoresColumnsKeepTheTitlesSquare(t *testing.T) {
	const (
		wide      = "(any-pointer: coarse) and (min-width: 769px)"
		wideShort = "(any-pointer: coarse) and (min-width: 769px) and (max-height: 500px)"
	)
	for _, c := range []struct{ query, sel, prop, value string }{
		{wide, ".npbar", "grid-template-columns", "minmax(0, 1fr) auto auto"},
		{wide, ".npbar.npbar-more", "grid-template-columns", "minmax(104px, 1fr) auto auto"},
		{wideShort, ".npbar.npbar-more", "grid-template-columns", "minmax(160px, 1fr) auto"},
		{wide, `.npbar[data-output="bridge"] .np-vol`, "display", "none"},
	} {
		if !anyRule(mediaRulesOf(t, "static/player.css", c.query), c.sel, c.prop, c.value) {
			t.Errorf("%s: %s does not set %s: %s", c.query, c.sel, c.prop, c.value)
		}
	}
	css := cssCommentRe.ReplaceAllString(readFile(t, "static/player.css"), "")
	// What the cascade gives More's columns is the last declaration: once in the
	// template's block, then once in the short window's.
	if got := barDeclarations(css, ".npbar.npbar-more", "grid-template-columns", wide, wideShort); strings.Join(got, " | ") != wide+" | "+wideShort {
		t.Errorf("More's columns are set in %q, want once in %s's block and then once in its short window's", got, wide)
	}
}

// TestMoresSeekTakesAFingerBothWays pins at the source (CON025) that with
// More open under a coarse pointer from 769px the seek, which the folded bar
// hides with the times, is shown and takes a finger's 44px in width as in
// height, and that the times keep their words' width: a time past an hour
// (h:mm:ss) shrank to its 3.2em minimum and ran its words over the seek, and
// at 1024 by 500 the seek was 40.9px wide, 25.9px beside a classic scrollbar.
// No rule in a block whose query names a coarse pointer, whatever else it
// names and in whatever order, hides the seek or its row with More open, the
// short window's block among them; the phone's own hiding up to 768px names
// no pointer and is the phone's. Its width in a window is the browser's
// measurement, which no Go guard can see.
func TestMoresSeekTakesAFingerBothWays(t *testing.T) {
	const wide = "(any-pointer: coarse) and (min-width: 769px)"
	if !anyRule(mediaRulesOf(t, "static/player.css", wide), ".npbar-more .np-seek", "min-width", "44px") {
		t.Errorf("%s: More's seek takes no finger's width", wide)
	}
	if !anyRule(mediaRulesOf(t, "static/player.css", "(any-pointer: coarse)"), ".np-seek", "height", "44px") {
		t.Error("(any-pointer: coarse): the seek takes no finger's height")
	}
	css := cssCommentRe.ReplaceAllString(readFile(t, "static/player.css"), "")
	if !anyRule(touchRulesOf(outsideMedia(css)), ".np-time", "flex-shrink", "0") {
		t.Error("a time shrinks below its words' width, so a time past an hour runs over the seek")
	}
	queries, blocks := coarseMediaBlocks(css)
	for _, q := range []string{"(any-pointer: coarse)", wide, wide + " and (max-height: 500px)"} {
		if !slices.Contains(queries, q) {
			t.Fatalf("the scan of the coarse pointer's blocks did not reach %s (it read %q): the reader has stopped finding them", q, queries)
		}
	}
	for i, b := range blocks {
		for _, r := range touchRulesOf(b) {
			for _, s := range strings.Split(r.sel, ",") {
				s = strings.TrimSpace(s)
				hides := r.declares("display", "none") && (strings.HasSuffix(s, ".np-seek") || strings.HasSuffix(s, ".np-scrub"))
				if hides && !strings.Contains(s, ":not(.npbar-more)") {
					t.Errorf("%s hides the seek with More open (%s { %s })", queries[i], s, strings.TrimSpace(r.decl))
				}
			}
		}
	}
}

// coarsePointerQuery is a media query's clause on a coarse pointer, any
// pointer's or the main one's, in either case.
var coarsePointerQuery = regexp.MustCompile(`(?i)\b(any-)?pointer\s*:\s*coarse\b`)

// coarseMediaBlocks is the body of every @media block of css whose query
// names a coarse pointer, whatever else the query names and in whatever
// order, a block inside another's included, each beside its query.
func coarseMediaBlocks(css string) (queries, blocks []string) {
	for i := strings.Index(css, "@media"); i >= 0; {
		open := strings.IndexByte(css[i:], '{')
		if open < 0 {
			break
		}
		open += i
		query := strings.TrimSpace(css[i+len("@media") : open])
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
		if coarsePointerQuery.MatchString(query) {
			queries = append(queries, query)
			blocks = append(blocks, css[open+1:j])
		}
		next := strings.Index(css[open+1:], "@media")
		if next < 0 {
			break
		}
		i = open + 1 + next
	}
	return queries, blocks
}

// outsideMedia is css with every @media block, its query included, taken out.
func outsideMedia(css string) string {
	var b strings.Builder
	for {
		i := strings.Index(css, "@media ")
		if i < 0 {
			b.WriteString(css)
			return b.String()
		}
		b.WriteString(css[:i])
		depth, j := 0, i+strings.Index(css[i:], "{")
		for ; j < len(css); j++ {
			if css[j] == '{' {
				depth++
			} else if css[j] == '}' {
				if depth--; depth == 0 {
					break
				}
			}
		}
		css = css[min(j+1, len(css)):]
	}
}

// barDeclarations is, in source order, the query of every declaration of prop
// on sel in css's @media blocks whose query is exactly one of queries.
func barDeclarations(css, sel, prop string, queries ...string) []string {
	var out []string
	for i := strings.Index(css, "@media "); i >= 0; {
		open := i + strings.Index(css[i:], "{")
		query := strings.TrimSpace(css[i+len("@media ") : open])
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
		if slices.Contains(queries, query) {
			for _, r := range touchRulesOf(css[open+1 : j]) {
				for _, d := range strings.Split(r.decl, ";") {
					if k, _, ok := strings.Cut(d, ":"); ok && r.selects(sel) && strings.TrimSpace(k) == prop {
						out = append(out, query)
					}
				}
			}
		}
		next := strings.Index(css[j:], "@media ")
		if next < 0 {
			break
		}
		i = j + next
	}
	return out
}

// TestTheVolumeTakesAFingerAndLooksDisabledWhileItIs pins the bar's volume at
// the source: under a coarse pointer, where a pointer that hovers keeps it
// from 769px (a touch laptop), it is 44px tall, where it stood 16px; and
// disabled, as it is with the bridge's player chosen (its level is fixed), it
// looks it, as the seek does, where it kept a live slider's look.
func TestTheVolumeTakesAFingerAndLooksDisabledWhileItIs(t *testing.T) {
	if !anyRule(mediaRulesOf(t, "static/player.css", "(any-pointer: coarse)"), ".np-vol", "height", "44px") {
		t.Error("under a coarse pointer the volume keeps its 16px height")
	}
	all := touchRulesOf(cssCommentRe.ReplaceAllString(readFile(t, "static/player.css"), ""))
	if !anyRule(all, ".np-vol:disabled", "opacity", ".35") || !anyRule(all, ".np-vol:disabled", "cursor", "default") {
		t.Error("a disabled volume keeps a live slider's look")
	}
}

// TestTheBarAndTheSectionsHoverOnlyForAPointerThatHovers pins B1021's hover
// paints at the source: every :hover paint of the bar, its menu and its queue
// panel, of the player's sections and of the crumbs sits in a (hover: hover)
// block, so a tap's paint does not stick on a touch screen, and none stands
// outside one.
func TestTheBarAndTheSectionsHoverOnlyForAPointerThatHovers(t *testing.T) {
	css := cssCommentRe.ReplaceAllString(readFile(t, "static/player.css"), "")
	all := touchRulesOf(css)
	hovering := touchRulesOf(strings.Join(cssMediaBlocks(css, "(hover: hover)"), "\n"))
	for _, sel := range []string{".player-section:hover", ".crumb-link:hover", ".np-title a:hover", ".np-btn:hover", ".np-btn-play:hover",
		`.np-btn-toggle[aria-pressed="true"]:hover`, `.np-btn-toggle[data-repeat="all"]:hover`, `.np-btn-toggle[data-repeat="one"]:hover`,
		".np-btn:disabled:hover", ".np-pick:hover", ".np-queue-title:hover", ".np-queue-remove:hover"} {
		inside, everywhere := 0, 0
		for _, r := range hovering {
			if r.selects(sel) {
				inside++
			}
		}
		for _, r := range all {
			if r.selects(sel) {
				everywhere++
			}
		}
		if inside == 0 || inside != everywhere {
			t.Errorf("%s: %d of its %d rules in a (hover: hover) block, want every one and at least one", sel, inside, everywhere)
		}
	}
}

// TestAPhonesTextIsReadable pins B1021's text on a phone at the source: up to
// 640px, whatever the pointer, the text tokens are 15, 14 and 12.5px, a
// hint's and a button's text --text-sm, a chip --text-xs, and no rule there
// shrinks a page's intro below them.
func TestAPhonesTextIsReadable(t *testing.T) {
	app := mediaRulesOf(t, "static/app.css", "(max-width: 640px)")
	for _, w := range [][3]string{
		{":root", "--text-base", "15px"}, {":root", "--text-sm", "14px"}, {":root", "--text-xs", "12.5px"},
		{".hint", "font-size", "var(--text-sm)"}, {".btn", "font-size", "var(--text-sm)"},
	} {
		if !anyRule(app, w[0], w[1], w[2]) {
			t.Errorf("up to 640px app.css does not give %s %s: %s", w[0], w[1], w[2])
		}
	}
	for _, r := range app {
		if (r.selects(".lede") || r.selects(".page > .muted")) && strings.Contains(r.decl, "font-size") {
			t.Errorf("up to 640px %s shrinks a page's intro (%s)", r.sel, strings.TrimSpace(r.decl))
		}
	}
	if !anyRule(mediaRulesOf(t, "static/player.css", "(max-width: 640px)"), ".chip", "font-size", "var(--text-xs)") {
		t.Error("up to 640px a chip keeps its 11.5px")
	}
}

// TestTheTabletBandEndsWhereTheContentBegins pins B1021's tablet band at the
// source: below 1024px the shell's gutter is 20px (16px up to 520px) and
// main's side padding reads it, so the band the player draws by the gutter
// (gutter, rail and 12px) ends before main's content begins (gutter, rail and
// the player's 24px gap), where a 36px gutter beside 20px of padding covered
// the content's first 4px.
func TestTheTabletBandEndsWhereTheContentBegins(t *testing.T) {
	for _, c := range []struct{ query, gutter, padding string }{
		{"(max-width: 1023px)", "20px", "22px var(--shell-gutter) 96px"},
		{"(max-width: 520px)", "16px", "18px var(--shell-gutter) 96px"},
	} {
		rules := mediaRulesOf(t, "static/app.css", c.query)
		if !anyRule(rules, ":root", "--shell-gutter", c.gutter) || !anyRule(rules, "main", "padding", c.padding) {
			t.Errorf("%s: the gutter is not %s with main's side padding reading it (%s)", c.query, c.gutter, c.padding)
		}
	}
	if !strings.Contains(cssCommentRe.ReplaceAllString(readFile(t, "static/player.css"), ""), "width: calc(var(--shell-gutter) + var(--nav-w) + 12px)") {
		t.Error("the player's band is no longer drawn by the shell's gutter")
	}
}

// TestNoNarrowGridKeepsAMinContentTrack pins B1021's narrow pages at the
// source: Settings' one column up to 768px and Jobs' cards take minmax(0,
// 1fr), where a 1fr track kept its widest item's minimum and ran the page
// sideways, and Settings' selects no wider than that column; up to 640px the
// stat cards take one full-width column, a switch's badges lines of their own
// under its words, and the duplicates' tier table scrolls inside its panel.
func TestNoNarrowGridKeepsAMinContentTrack(t *testing.T) {
	tablet := mediaRulesOf(t, "static/app.css", "(max-width: 768px)")
	if !anyRule(tablet, ".settings .settings-layout", "grid-template-columns", "minmax(0, 1fr)") {
		t.Error("up to 768px Settings' one column keeps a 1fr track's minimum")
	}
	if !anyRule(tablet, ".settings select", "max-width", "100%") {
		t.Error("up to 768px a Settings select is as wide as its longest option")
	}
	phone := mediaRulesOf(t, "static/app.css", "(max-width: 640px)")
	if !anyRule(phone, ".settings label.checkbox:has(> .prereq)", "grid-template-columns", "auto minmax(0, 1fr)") ||
		!anyRule(phone, ".settings label.checkbox > .prereq", "grid-column", "2") || !anyRule(phone, ".settings label.checkbox > .recommended", "grid-column", "2") {
		t.Error("up to 640px a switch's badges share its words' row and run the page sideways")
	}
	if !anyRule(phone, ".dupes-tier-table", "overflow-x", "auto") || !anyRule(phone, ".dupes-tier-table", "display", "block") {
		t.Error("up to 640px the duplicates' tier table runs the page sideways")
	}
	if !anyRule(touchRulesOf(cssCommentRe.ReplaceAllString(readFile(t, "static/app.css"), "")), ".jobs-cards", "grid-template-columns", "minmax(0, 1fr)") {
		t.Error("Jobs' cards keep a 1fr track's minimum")
	}
	if !anyRule(mediaRulesOf(t, "static/app.css", "(max-width: 640px)"), ".cards", "grid-template-columns", "minmax(0, 1fr)") {
		t.Error("up to 640px the stat cards stop short of the page's width")
	}
}

// TestTheBarDrawsNothingToMuteAndTheSectionsSayTheyScroll pins B1021's
// cosmetics and the no-cover mark at the source: the empty strip in this
// browser draws neither Mute nor the volume; the cover's square holds the mark
// inside itself at a size for its box; and up to 768px the section strip fades
// at its trailing edge over a spacer as wide as the fade, as .tab-nav does, so
// its last link scrolls clear of it.
func TestTheBarDrawsNothingToMuteAndTheSectionsSayTheyScroll(t *testing.T) {
	all := touchRulesOf(cssCommentRe.ReplaceAllString(readFile(t, "static/player.css"), ""))
	for _, sel := range []string{`.npbar-empty[data-output="browser"] .np-mute`, `.npbar-empty[data-output="browser"] .np-vol`} {
		if !anyRule(all, sel, "display", "none") {
			t.Errorf("the empty strip draws %s, with nothing to mute", sel)
		}
	}
	if !anyRule(all, ".np-art", "position", "relative") || !anyRule(all, ".np-art.cover-empty::after", "font-size", "1.25rem") {
		t.Error("the bar's square does not hold the no-cover mark inside itself at a size for its box")
	}
	tablet := playerCSSBlocks(t, "(max-width: 768px)")
	fade := "linear-gradient(to right, #000 calc(100% - 48px), transparent)"
	if !anyRule(tablet, ".player-nav nav", "mask-image", fade) || !anyRule(tablet, ".player-nav nav", "-webkit-mask-image", fade) ||
		!anyRule(tablet, ".player-nav nav::after", "width", "48px") {
		t.Error("up to 768px the section strip gives no sign that it scrolls, or its last link stays under the fade")
	}
}
