package admin

import (
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The docked bar's layouts (B1995), read from player.css's own cascade on
// every host: which of the bar's parts a window draws, by the rule that wins,
// so a rule another one overrides and a width no block covers are told. What
// the parts measure (their widths, their gaps, whether two of them meet) is a
// browser's measurement, which no Go guard can see.

// barRowQuery is where the bar is one row of its controls: up to the last
// width the three zones do not fit, whatever the pointer, and wherever a
// pointer is coarse. player.css's opener and nowplaying.js's refs.row hold it
// too (TestTheOpenerCoversTheWordsWhereTheBarIsOneRow).
const barRowQuery = "(max-width: 1219px), (any-pointer: coarse)"

// barRowShortQuery is that query in a window 500px tall or less, where More
// lays the one row out in two rows.
const barRowShortQuery = "(max-width: 1219px) and (max-height: 500px), (any-pointer: coarse) and (max-height: 500px)"

// barWindow is a window as player.css's @media queries ask of it, and the bar
// docked in it with a track: on the bridge's player or this browser, laid out
// again by More or folded.
type barWindow struct {
	w, h          float64
	coarse, hover bool
	bridge, more  bool
}

var mediaLength = regexp.MustCompile(`^\((min|max)-(width|height): (\d+)px\)$`)

// meets reports whether one condition of a query holds in the window; one it
// does not know ends the test.
func (win barWindow) meets(t *testing.T, cond string) bool {
	t.Helper()
	if m := mediaLength.FindStringSubmatch(cond); m != nil {
		have := win.w
		if m[2] == "height" {
			have = win.h
		}
		n, err := strconv.ParseFloat(m[3], 64)
		if err != nil {
			t.Fatal(err)
		}
		if m[1] == "min" {
			return have >= n
		}
		return have <= n
	}
	switch cond {
	case "(any-pointer: coarse)":
		return win.coarse
	case "(hover: hover)":
		return win.hover
	case "(hover: none)":
		return !win.hover
	case "(orientation: landscape)":
		return win.w >= win.h
	case "(prefers-color-scheme: dark)", "(prefers-reduced-motion: reduce)":
		return false
	}
	t.Fatalf("the window answers no condition %q", cond)
	return false
}

// holds reports whether an @media query holds in the window, as matchMedia
// answers it: a list of parts, any of which holds, each its conditions joined
// by "and", all of which hold, or, where it begins "not all and", not all.
func (win barWindow) holds(t *testing.T, query string) bool {
	t.Helper()
	for _, part := range strings.Split(query, ",") {
		conds, negated := strings.CutPrefix(strings.TrimSpace(part), "not all and ")
		all := true
		for _, c := range strings.Split(conds, " and ") {
			all = all && win.meets(t, strings.TrimSpace(c))
		}
		if all != negated {
			return true
		}
	}
	return false
}

// barNodes is the bar as mount() builds it: each part a case asks after, with
// the classes it carries and then those of each node around it, up to the
// bar's own child.
var barNodes = map[string][]string{
	"rail":     {"np-rail"},
	"opener":   {"np-open", "np-now"},
	"shuffle":  {"np-btn np-btn-toggle np-shuffle", "np-transport", "np-center"},
	"previous": {"np-btn np-prev", "np-transport", "np-center"},
	"play":     {"np-btn np-btn-play", "np-transport", "np-center"},
	"stop":     {"np-btn np-stop", "np-transport", "np-center"},
	"repeat":   {"np-btn np-btn-toggle", "np-transport", "np-center"},
	"times":    {"np-time", "np-scrub", "np-center"},
	"seek":     {"np-seek", "np-scrub", "np-center"},
	"chip":     {"np-chip", "np-extra"},
	"expand":   {"np-btn np-btn-sm np-expand", "np-extra"},
	"queue":    {"np-btn np-btn-sm np-queue-toggle", "np-extra"},
	"output":   {"np-btn np-btn-sm", "np-extra"},
	"mute":     {"np-btn np-btn-sm np-mute", "np-extra"},
	"volume":   {"np-vol", "np-extra"},
	"more":     {"np-btn np-btn-sm np-more", "np-extra"},
}

// barRule is a rule of player.css that sets the display of a node of the bar.
type barRule struct{ query, display string }

// barCascade is those rules, Now Playing's (keyed on its view) left out, by the
// output and by More: for each part, itself and each node around it, the rules
// that select it, the one that wins last (the heaviest and, of equals, the
// later); and what each window looked at draws.
type barCascade struct {
	queries []string
	parts   map[[2]bool]map[string][][]barRule
	seen    map[barWindow]map[string]bool
}

// barClass is a class of the bar's own nodes.
var barClass = regexp.MustCompile(`\.np(bar)?-?[\w-]*`)

func barCascadeOf(t *testing.T) *barCascade {
	t.Helper()
	c := &barCascade{parts: map[[2]bool]map[string][][]barRule{}, seen: map[barWindow]map[string]bool{}}
	var rules []queriedRule
	for _, r := range stylesheetRules(t, "static/player.css") {
		if v := r.declValue("display"); v != "" && barClass.MatchString(r.sel) && !strings.Contains(r.sel, nowKey) {
			if strings.Contains(v, "!important") {
				t.Fatalf("%s sets display %s, which this reader does not weigh", r.sel, v)
			}
			rules, c.queries = append(rules, r), append(c.queries, r.query)
		}
	}
	if len(rules) < 20 {
		t.Fatalf("only %d rules of player.css set the display of the bar's nodes: the reader has stopped finding them", len(rules))
	}
	slices.Sort(c.queries)
	c.queries = slices.Compact(c.queries)
	for i := range 4 {
		win := barWindow{bridge: i&1 != 0, more: i&2 != 0}
		bar := "npbar"
		if win.more {
			bar += " npbar-more"
		}
		parts := map[string][][]barRule{}
		for name, node := range barNodes {
			for chain := append(slices.Clone(node), bar); len(chain) > 0; chain = chain[1:] {
				byWeight := map[int][]barRule{}
				for _, r := range rules {
					heaviest := -1
					for _, s := range topLevelSelectors(r.sel) {
						if n, ok := win.weigh(s, chain); ok {
							heaviest = max(heaviest, n)
						}
					}
					if heaviest >= 0 {
						byWeight[heaviest] = append(byWeight[heaviest], barRule{r.query, r.declValue("display")})
					}
				}
				var in []barRule
				for _, n := range slices.Sorted(maps.Keys(byWeight)) {
					in = append(in, byWeight[n]...)
				}
				parts[name] = append(parts[name], in)
			}
		}
		c.parts[[2]bool{win.bridge, win.more}] = parts
	}
	return c
}

// barCondition is one condition of a compound as the bar's rules write them:
// a class, an attribute's value, or the absence of a class.
var barCondition = regexp.MustCompile(`^(?:\.([\w-]+)|\[([\w-]+)="([^"]*)"\]|:not\(\.([\w-]+)\))`)

// weigh reports whether the selector selects the node at the head of chain
// (its classes, then each ancestor's, the bar's last) and how many conditions
// it has, each a class's weight. One with a state or a pseudo-element of its
// own (:hover, ::after) selects no node at rest.
func (win barWindow) weigh(sel string, chain []string) (int, bool) {
	compounds := strings.Fields(sel)
	weight, at := 0, 0
	for i := len(compounds) - 1; i >= 0; i-- {
		found := false
		for ; at < len(chain) && !found; at++ {
			n, ok := win.meetsAll(compounds[i], chain[at], at == len(chain)-1)
			if found = ok; ok {
				weight += n
			}
			if i == len(compounds)-1 && !ok {
				return 0, false
			}
		}
		if !found {
			return 0, false
		}
	}
	return weight, true
}

// meetsAll reports whether a node of these classes meets every condition of
// the compound, and how many it has. The bar alone says its output.
func (win barWindow) meetsAll(compound, classes string, bar bool) (int, bool) {
	n, has := 0, strings.Fields(classes)
	for ; compound != ""; n++ {
		m := barCondition.FindStringSubmatch(compound)
		if m == nil {
			return 0, false
		}
		compound = compound[len(m[0]):]
		output := map[bool]string{true: "bridge", false: "browser"}[win.bridge]
		switch {
		case m[1] != "" && !slices.Contains(has, m[1]),
			m[2] != "" && (!bar || m[2] != "data-output" || m[3] != output),
			m[4] != "" && slices.Contains(has, m[4]):
			return 0, false
		}
	}
	return n, true
}

// drawn is the parts of the bar the window draws: those whose display, and
// that of every node around them, the rule that wins leaves anything but
// none. Stop and the queue's button are the bridge's alone (the script hides
// them with this browser chosen).
func (c *barCascade) drawn(t *testing.T, win barWindow) map[string]bool {
	t.Helper()
	if out, ok := c.seen[win]; ok {
		return out
	}
	held := map[string]bool{}
	for _, q := range c.queries {
		held[q] = q == "" || win.holds(t, q)
	}
	out := map[string]bool{}
	for name, nodes := range c.parts[[2]bool{win.bridge, win.more}] {
		shown := win.bridge || name != "stop" && name != "queue"
		for _, rules := range nodes {
			for _, r := range slices.Backward(rules) {
				if held[r.query] {
					shown = shown && r.display != "none"
					break
				}
			}
		}
		if shown {
			out[name] = true
		}
	}
	c.seen[win] = out
	return out
}

// barWindows is every window the bar's cases look at: common widths, and each
// width player.css's rules for the bar turn at with the half pixels beside it,
// tall, short and either side of 500px, under a mouse, a finger, a touch
// laptop's two pointers and a mouse's window whose main pointer does not
// hover, on each output, folded and, where the bar is one row, laid out by
// More.
func barWindows(t *testing.T, c *barCascade) []barWindow {
	t.Helper()
	widths := []float64{320, 375, 600, 700, 800, 834, 900, 1050, 1100, 1180, 1250, 1280, 1440, 1920}
	for _, m := range regexp.MustCompile(`(?:min|max)-width: (\d+)px`).FindAllStringSubmatch(strings.Join(c.queries, " "), -1) {
		n, err := strconv.ParseFloat(m[1], 64)
		if err != nil {
			t.Fatal(err)
		}
		widths = append(widths, n-0.5, n, n+0.5)
	}
	slices.Sort(widths)
	var out []barWindow
	for _, w := range slices.Compact(widths) {
		for _, h := range []float64{320, 500, 500.5, 501, 900} {
			for i := range 16 {
				win := barWindow{w, h, i&1 != 0, i&2 != 0, i&4 != 0, i&8 != 0}
				if !win.more || win.holds(t, barRowQuery) {
					out = append(out, win)
				}
			}
		}
	}
	return out
}

// TestEveryButtonOfTheBarIs44PixelsWhateverThePointer (B1995): the floor of
// the bar's buttons, 44px both ways, stands in .np-btn's own rule, outside
// every @media block, so a mouse's window has it as a finger's does, on the
// bar and on Now Playing; no rule of player.css, in a block or outside, gives
// a button of the bar (every one a .np-btn, the small ones .np-btn-sm) a size
// under it, or one in any other unit than px; and no block sets the floor a
// second time. Until then a mouse met 40 and 32px, the floors conditional on a
// phone's width or a coarse pointer. The glyphs are the ones the sizes were
// drawn for: 22px, 20px in a small button, and on Now Playing 24px, Play's
// 28px.
func TestEveryButtonOfTheBarIs44PixelsWhateverThePointer(t *testing.T) {
	rules := stylesheetRules(t, "static/player.css")
	top := func(sel, prop string) (v string) {
		for _, r := range rules {
			if r.query == "" && r.selects(sel) && r.declValue(prop) != "" {
				v = r.declValue(prop)
			}
		}
		return v
	}
	for _, p := range []string{"min-width", "min-height"} {
		if v := top(".np-btn", p); v != "44px" {
			t.Errorf(".np-btn's own rule sets %s %q, not 44px: a mouse's window has a smaller button", p, v)
		}
	}
	// A rule's subject is its last compound: the button itself, not its glyph
	// (.np-btn-sm .np-ico) nor the ring it draws (.np-btn-busy::after).
	button := regexp.MustCompile(`(\.np-(btn[\w-]*|expand|more|prev|stop|shuffle|mute|queue-toggle)|\[aria-controls="np-output-menu"\])([^\s>+~]*)$`)
	px := regexp.MustCompile(`^(\d+(?:\.\d+)?)px$`)
	buttons := 0
	for _, r := range rules {
		for _, s := range topLevelSelectors(r.sel) {
			s = strings.TrimSuffix(s, ")")
			if !button.MatchString(s) || strings.Contains(s, "::") {
				continue
			}
			buttons++
			for _, p := range []string{"min-width", "min-height", "width", "height", "max-width", "max-height"} {
				v := r.declValue(p)
				if v == "" {
					continue
				}
				if r.query != "" && (s == ".np-btn" || s == ".np-btn-sm") {
					t.Errorf("%q (in %q) sets %s: %s: the buttons' one floor is .np-btn's own rule, for every width and pointer", s, r.query, p, v)
				}
				if m := px.FindStringSubmatch(v); m == nil {
					t.Errorf("%q (in %q) sizes a button by %s: %s, which no floor of 44px holds to", s, r.query, p, v)
				} else if n, _ := strconv.ParseFloat(m[1], 64); n < 44 {
					t.Errorf("%q (in %q) gives a button %s: %s, under 44px", s, r.query, p, v)
				}
			}
		}
	}
	if buttons < 20 {
		t.Fatalf("only %d selectors of player.css name a button of the bar: the reader has stopped finding them", buttons)
	}
	now := `body:has(` + nowKey + `) `
	for _, w := range [][2]string{{".np-ico", "22px"}, {".np-btn-sm .np-ico", "20px"}, {now + ".np-ico", "24px"}, {now + ".np-btn-play .np-ico", "28px"}} {
		if top(w[0], "width") != w[1] || top(w[0], "height") != w[1] {
			t.Errorf("%s is %s by %s, want %s both ways", w[0], top(w[0], "width"), top(w[0], "height"), w[1])
		}
	}
}

// TestAMouseKeepsItsSeekWhereverTheBarIsDocked (B1995): from the phone's end
// on, 768.5px of a zoomed window included, a window with no coarse pointer
// draws the times and the seek between them whatever its layout (the one row,
// folded or laid out by More, tall or short, and the three zones), and never
// the 2px rail beside it. Under a finger the folded bar draws the rail in the
// seek's place, since a seek there lands only at its change, which the engine
// of B1021's touch audit fires after no touch, and More draws the seek. Up to
// 768px, whatever the pointer, the bar draws the times with the rail between
// them and no seek.
func TestAMouseKeepsItsSeekWhereverTheBarIsDocked(t *testing.T) {
	css := barCascadeOf(t)
	mouse := 0
	for _, win := range barWindows(t, css) {
		got := css.drawn(t, win)
		phone := win.w <= 768
		seek := !phone && (!win.coarse || win.more)
		want := map[string]bool{"seek": seek, "times": seek || phone, "rail": !seek}
		for _, part := range []string{"seek", "times", "rail"} {
			if got[part] != want[part] {
				t.Errorf("%+v: the %s drawn %t, want %t", win, part, got[part], want[part])
			}
		}
		if seek && !win.coarse {
			mouse++
		}
		if t.Failed() {
			return
		}
	}
	if mouse == 0 {
		t.Fatal("no window under a mouse alone was looked at")
	}
}

// TestEachLayoutOfTheBarDrawsItsOwnControls (B1995) says what the bar draws
// beside its seek, window by window. The one row (barRowQuery) keeps Play,
// Next, Output and More, and past 768px Previous and the bridge's Queue, and
// More lays out the rest; the three zones draw every control but More. The
// button that opens Now Playing stands in the row only where the words keep
// 120px beside the cover on a player page with either output (measured: 641
// to 768px, 820 to 1023px, from 1080px), else in More, but for a short
// window's one or two rows of controls from 720px, where it would take the
// words' floor. The volume is this browser's, where the main pointer hovers:
// past 768px in More's rows, and in the three zones from 1310px, as the
// bridge's chip is, this browser's shorter one from their start.
func TestEachLayoutOfTheBarDrawsItsOwnControls(t *testing.T) {
	css := barCascadeOf(t)
	for _, win := range barWindows(t, css) {
		phone, narrow := win.w <= 768, win.w <= 640 && win.bridge
		row := win.holds(t, barRowQuery)
		folded, wide := row && !win.more, !row && win.w > 1309
		room := win.w >= 641 && phone || win.w >= 820 && win.w <= 1023 || win.w >= 1080
		want := map[string]bool{
			"opener": true, "play": true, "output": true, "more": row,
			"previous": !(folded && phone), "queue": win.bridge && !(folded && phone),
			"shuffle": !folded && !narrow, "mute": !folded && !narrow, "repeat": !folded, "stop": win.bridge && !folded,
			"expand": !row || (folded && room) || (win.more && (win.w < 720 || win.h > 500)),
			"volume": !win.bridge && win.hover && !phone && (win.more || wide),
			"chip":   !phone && (win.more || !row && (!win.bridge || wide)),
		}
		got := css.drawn(t, win)
		for _, part := range slices.Sorted(maps.Keys(want)) {
			if got[part] != want[part] {
				t.Errorf("%+v: %s drawn %t, want %t", win, part, got[part], want[part])
			}
		}
		if t.Failed() {
			return
		}
	}
}

// TestTheThreeZonesGiveTheirControlsTheRoomTheyNeed (B1995) pins the columns
// of a mouse's wide window: the extras' never narrower than what they hold,
// the centre's never narrower than its transport nor wider than 560px, and
// the words' the rest, 180px at least with the cover; the side columns are
// equal, and so the transport centred, wherever the centre leaves each of
// them the extras' own width (--np-sides, both together: with the volume and
// the bridge's chip, and without them up to 1309px). The centre's floor is
// min-content, which the seek under the transport, as wide as its column, adds
// nothing to: max-content counts the width a range input has by default, which
// is each browser's own, and one wider than Chrome's would lay the zones past
// the bar.
// The extras stand in the third column with the centre hidden too, on this
// browser's empty strip, the buttons 2px apart and the chip's words 6px more
// from the button beside them, whose focus ring reaches 4px out. The chip's
// own bound is TestMoresChipLeavesTheTitleItsSquare's.
func TestTheThreeZonesGiveTheirControlsTheRoomTheyNeed(t *testing.T) {
	top := touchRulesOf(outsideMedia(cssCommentRe.ReplaceAllString(readFile(t, "static/player.css"), "")))
	for _, w := range [][3]string{
		{".npbar", "grid-template-columns", "minmax(180px, 1fr) minmax(min-content, min(560px, 100% - var(--np-sides, 650px))) minmax(max-content, 1fr)"},
		{".np-seek", "width", "100%"},
		{".np-extra", "grid-column", "3"},
		{".np-transport", "gap", "2px"}, {".np-extra", "gap", "2px"}, {".np-chip", "margin-inline-end", "6px"},
	} {
		if !anyRule(top, w[0], w[1], w[2]) {
			t.Errorf("%s does not set %s: %s outside every @media block", w[0], w[1], w[2])
		}
	}
	if !anyRule(mediaRulesOf(t, "static/player.css", "(max-width: 1309px)"), ".npbar", "--np-sides", "490px") {
		t.Error("up to 1309px, with no volume and no chip of the bridge's, the centre still leaves the side columns their width")
	}
}

// TestTheBarHearsEveryChangeOfWhatItDraws (B1995): between any two windows
// that differ in one thing (the width across a breakpoint of player.css, half
// a pixel included, the height across 500px, the coarse pointer, the hover)
// and draw different parts of the bar, one of the queries mount() listens to
// changes its answer, so the bar is drawn again and a focus on what went
// moves (keepFocus). A condition player.css hides a control by and mount()
// does not listen to leaves the focus on a control that is not there.
func TestTheBarHearsEveryChangeOfWhatItDraws(t *testing.T) {
	js := stripJSComments(readFile(t, "static/player/nowplaying.js"))
	list := regexp.MustCompile(`for \(const q of \[([^\]]*)\]\) \{\s*window\.matchMedia\(q\)`).FindStringSubmatch(js)
	if list == nil {
		t.Fatal("mount() listens to no list of queries: the reader or the code has moved")
	}
	var heard []string
	for _, m := range regexp.MustCompile(`"([^"]*)"`).FindAllStringSubmatch(list[1], -1) {
		heard = append(heard, m[1])
	}
	css := barCascadeOf(t)
	hears := func(a, b barWindow) {
		if maps.Equal(css.drawn(t, a), css.drawn(t, b)) {
			return
		}
		for _, q := range heard {
			if a.holds(t, q) != b.holds(t, q) {
				return
			}
		}
		t.Errorf("from %+v to %+v the bar draws %v, then %v, and no query mount() listens to (%q) changes", a, b, css.drawn(t, a), css.drawn(t, b), heard)
	}
	last := map[barWindow]barWindow{}
	for _, win := range barWindows(t, css) {
		// The window beside it: the last one narrower, all else as it is.
		key := win
		key.w = 0
		if was, ok := last[key]; ok {
			hears(was, win)
		}
		last[key] = win
		for _, f := range []func(*barWindow){
			func(o *barWindow) { o.h = 900 },
			func(o *barWindow) { o.coarse = !o.coarse },
			func(o *barWindow) { o.hover = !o.hover },
		} {
			o := win
			f(&o)
			hears(win, o)
		}
		if t.Failed() {
			return
		}
	}
}

// TestTheSpriteHoldsTheButtonsOwnGlyph (B1995): layout.html's sprite holds the
// glyph of the button that opens Now Playing, two arrows of its own, no other
// glyph's shape (More's chevron stands beside it), and nowplaying.js draws the
// button with it.
func TestTheSpriteHoldsTheButtonsOwnGlyph(t *testing.T) {
	glyphs := map[string]string{}
	for _, m := range regexp.MustCompile(`(?s)<g id="(i-[\w-]+)">(.*?)</g>`).FindAllStringSubmatch(readFile(t, "templates/layout.html"), -1) {
		glyphs[m[1]] = m[2]
	}
	if len(glyphs) < 20 {
		t.Fatalf("the sprite holds %d glyphs: the reader has stopped finding them", len(glyphs))
	}
	own := glyphs["i-np-expand"]
	if !strings.Contains(own, "<path ") {
		t.Fatal("layout.html's sprite holds no glyph i-np-expand: the button that opens Now Playing draws nothing")
	}
	for id, g := range glyphs {
		if id != "i-np-expand" && g == own {
			t.Errorf("i-np-expand is %s's shape", id)
		}
	}
	if !regexp.MustCompile(`refs\.expand = [^;]*spriteIcon\("expand", "np-ico"\)`).MatchString(stripJSComments(readFile(t, "static/player/nowplaying.js"))) {
		t.Error("nowplaying.js does not draw the button that opens Now Playing with i-np-expand")
	}
}
