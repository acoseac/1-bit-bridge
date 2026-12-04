package admin

import (
	"io/fs"
	"path"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// focusKinds are the focus inventory's kinds (B1093): every way the console
// moves the keyboard focus, takes or hides what holds it, or leaves it to the
// browser. A kind's code pattern is matched outside strings and comments (a
// call, an assignment, an object key); its markup pattern anywhere outside
// comments (markup, and the attribute names a script writes in strings). The
// css kinds read stylesheets and templates, the rest scripts and templates, a
// template's inline script read as a script.
var focusKinds = []struct {
	name       string
	css        bool
	code, mark *regexp.Regexp
}{
	{"focus", false, regexp.MustCompile(`\.focus\(`), nil},
	{"blur", false, regexp.MustCompile(`\.blur\(`), nil},
	{"dialog", false, regexp.MustCompile(`\.showModal\(`), regexp.MustCompile(`<dialog\b|method=["']dialog["']`)},
	// Every close by any name, a dialog's or another's (an EventSource's): its row says which.
	{"close", false, regexp.MustCompile(`\.close\(`), nil},
	{"autofocus", false, nil, regexp.MustCompile(`\bautofocus\b`)},
	{"mainSwap", false, regexp.MustCompile(`\bmain\.(?:(?:inner|outer)HTML|textContent)\s*=[^=]|\bmain\.(?:replaceChildren|replaceWith)\(`), nil},
	{"rerender", false, regexp.MustCompile(`\bclear\([^)]|\.replaceChildren\(|\.(?:inner|outer)HTML\s*=[^=]|\.remove\(\)|\.removeChild\(|\.replaceWith\(`), nil},
	// Text written over an element's children, whatever the text.
	{"textContent", false, regexp.MustCompile(`\.(?:textContent|innerText)\s*=[^=]`), nil},
	{"setDisabled", false, regexp.MustCompile(`\bsetDisabled\(`), nil},
	{"disabledWrite", false, regexp.MustCompile(`\.disabled\s*=[^=]|\bdisabled:\s`),
		regexp.MustCompile(`(?:set|remove|toggle)Attribute\(\s*["']disabled["']|<[a-zA-Z][^<>]*\sdisabled(?:[\s/>{]|=)`)},
	{"hiddenWrite", false, regexp.MustCompile(`\.hidden\s*=[^=]|\bhidden:\s|\.style\.(?:display|visibility)\s*=[^=]`),
		regexp.MustCompile(`(?:set|remove|toggle)Attribute\(\s*["']hidden["']|\.setProperty\(\s*["'](?:display|visibility)["']|<[a-zA-Z][^<>]*\shidden(?:[\s/>{]|=)`)},
	{"inert", false, regexp.MustCompile(`\.inert\s*=[^=]`), regexp.MustCompile(`(?:set|remove|toggle)Attribute\(\s*["']inert["']|<[a-zA-Z][^<>]*\sinert(?:[\s/>{]|=)`)},
	{"ariaDisabled", false, nil, regexp.MustCompile(`aria-disabled`)},
	{"tabindex", false, regexp.MustCompile(`\.tabIndex\s*=[^=]|\btabindex:`),
		regexp.MustCompile(`(?:set|remove|toggle)Attribute\(\s*["']tabindex["']|\btabindex\s*=\s*["']`)},
	{"detailsOpen", false, regexp.MustCompile(`\.open\s*=[^=]`), nil},
	{"confirm", false, regexp.MustCompile(`\b(?:confirm|alert|prompt)\(`), nil},
	// A class a stylesheet hides by, set from a script (classHiders' test below).
	{"classHide", false, regexp.MustCompile(`\.classList\.(?:add|remove|toggle|replace)\(([^)]*)\)|\.className\s*=([^=;\n][^;\n]*)`), nil},
	{"cssHide", true, nil, regexp.MustCompile(`display:\s*none|visibility:\s*hidden|content-visibility:\s*hidden`)},
	{"cssScroll", true, nil, regexp.MustCompile(`overflow(?:-[xy])?:\s*(?:auto|scroll)`)},
}

// sourceViews blanks a shipped file's comments and keeps its lines (keep), and
// blanks its strings' contents too (code). A script's, and a template's inline
// script's, are read quote-aware (a string or a template literal, whose ${…}
// is code; a quote's string ends at its line's end) with its line comments;
// block comments everywhere, and a template's markup comments outside its
// scripts.
func sourceViews(src, ext string) (keep, code string) {
	k, c := []byte(src), []byte(src)
	blank := func(b []byte, i, j int) {
		for ; i < j && i < len(b); i++ {
			if b[i] != '\n' {
				b[i] = ' '
			}
		}
	}
	var quote byte
	var depth int
	var tpl []int // the brace depth each open ${ … } of a template literal began at
	script := ext == ".js"
	for i := 0; i < len(src); i++ {
		ch, rest, end := src[i], src[i:], ""
		switch {
		case quote != 0 && ch == '\\':
			blank(c, i, i+2)
			i++
		case quote == '`' && strings.HasPrefix(rest, "${"):
			tpl, quote = append(tpl, depth), 0
			i++
		case quote != 0 && (ch == quote || ch == '\n' && quote != '`'):
			quote = 0
		case quote != 0:
			blank(c, i, i+1)
		case script && ch == '}' && len(tpl) > 0 && tpl[len(tpl)-1] == depth:
			tpl, quote = tpl[:len(tpl)-1], '`'
		case script && ch == '{':
			depth++
		case script && ch == '}':
			depth--
		case ext == ".html" && strings.HasPrefix(rest, "<script"):
			script = true
		case ext == ".html" && strings.HasPrefix(rest, "</script"):
			script = false
		case script && strings.IndexByte("\"'`", ch) >= 0:
			quote = ch
		case script && strings.HasPrefix(rest, "//"):
			end = "\n"
		case strings.HasPrefix(rest, "/*"):
			end = "*/"
		case ext == ".html" && !script && strings.HasPrefix(rest, "<!--"):
			end = "-->"
		}
		if end != "" {
			j := len(src)
			if n := strings.Index(rest[2:], end); n >= 0 {
				j = i + 2 + n + len(end)
			}
			blank(k, i, j)
			blank(c, i, j)
			i = j - 1
		}
	}
	return string(k), string(c)
}

// classHiders is every class a stylesheet's hiding rule names in its selector.
func classHiders(rows []string) map[string]bool {
	out := map[string]bool{}
	for _, r := range rows {
		if f := strings.Split(r, "\t"); f[2] == "cssHide" {
			for _, m := range regexp.MustCompile(`\.([A-Za-z_][\w-]*)`).FindAllStringSubmatch(f[1], -1) {
				out[m[1]] = true
			}
		}
	}
	return out
}

// hidesByClass reports whether a class write (its argument or value, as
// written to its statement's end) can set a class a stylesheet hides by: a
// class it names among the hiders, or a class it computes (no literal, or one
// built in a template).
func hidesByClass(written string, hiders map[string]bool) bool {
	lits := regexp.MustCompile(`["'\x60]([\w\s-]*)["'\x60]`).FindAllStringSubmatch(written, -1)
	if len(lits) == 0 || strings.Contains(written, "${") {
		return true
	}
	for _, l := range lits {
		for _, c := range strings.Fields(l[1]) {
			if hiders[c] {
				return true
			}
		}
	}
	return false
}

// focusSitesOf is a shipped file's inventory: each hit's row (its path, where
// it falls and its kind) and its line. Where is a script's top-level function
// (its own on its declaration's line), a stylesheet's rule, "-" in a template.
// hiders are the classes a stylesheet hides by (classHiders).
func focusSitesOf(name, src string, hiders map[string]bool) (rows []string, lines []int) {
	ext := path.Ext(name)
	keep, code := sourceViews(src, ext)
	for _, k := range focusKinds {
		if ext != ".html" && (ext != ".js" || k.css) && (ext != ".css" || !k.css) {
			continue
		}
		for _, v := range []struct {
			re   *regexp.Regexp
			text string
		}{{k.code, code}, {k.mark, keep}} {
			if v.re == nil {
				continue
			}
			for _, loc := range v.re.FindAllStringSubmatchIndex(v.text, -1) {
				if k.name == "classHide" {
					arg := loc[2]
					if arg < 0 {
						arg = loc[4]
					}
					if !hidesByClass(keep[arg:strings.IndexAny(keep[arg:]+";\n", ";\n")+arg], hiders) {
						continue
					}
				}
				where, head := "-", keep[:loc[0]]
				if o := strings.LastIndexByte(head, '{'); ext == ".css" && o >= 0 {
					where = strings.Join(strings.Fields(head[strings.LastIndexAny(head[:o], "{}")+1:o]), " ")
				} else if ext == ".js" {
					where = enclosingJSFunction(keep[:loc[0]+strings.IndexByte(keep[loc[0]:]+"\n", '\n')])
				}
				rows, lines = append(rows, name+"\t"+where+"\t"+k.name), append(lines, strings.Count(head, "\n")+1)
			}
		}
	}
	return rows, lines
}

// TestEveryFocusSiteIsTheOwnersOrListed walks every file the console embeds
// (staticFS and templateFS) and holds each focus site to
// testdata/focus_sites.txt: a row per file, place and kind, its count, and
// where a focus taken there goes. A new site fails until it goes through the
// owner or is listed with its reason; so does a count that moves, and a row
// no site is left for. The player's heading, which the owner lands on, is
// one of them (templates/player.html's tabindex).
func TestEveryFocusSiteIsTheOwnersOrListed(t *testing.T) {
	files := map[string]string{}
	for _, fsys := range []fs.FS{staticFS, templateFS} {
		err := fs.WalkDir(fsys, ".", func(name string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			raw, err := fs.ReadFile(fsys, name)
			files[name] = string(raw)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	var css []string
	for name, src := range files {
		if path.Ext(name) == ".css" {
			rows, _ := focusSitesOf(name, src, nil)
			css = append(css, rows...)
		}
	}
	hiders := classHiders(css)
	got, at := map[string]int{}, map[string]int{}
	for name, src := range files {
		rows, lines := focusSitesOf(name, src, hiders)
		for i, r := range rows {
			got[r], at[r] = got[r]+1, lines[i]
		}
	}
	if got["templates/player.html\t-\ttabindex"] != 1 {
		t.Errorf("the player's heading's tabindex (templates/player.html) is not seen: the inventory misses markup")
	}
	want := map[string]int{}
	for i, line := range strings.Split(readFile(t, "testdata/focus_sites.txt"), "\n") {
		f := append(strings.Split(line, "\t"), "", "", "", "")
		if n, err := strconv.Atoi(f[3]); line != "" && line[0] != '#' && (err != nil || n < 1 || f[4] == "" || f[5] != "") {
			t.Errorf("focus_sites.txt:%d: %q is not path, where, kind, count and reason, tab-separated", i+1, line)
		} else if line != "" && line[0] != '#' {
			want[strings.Join(f[:3], "\t")] = n
		}
	}
	for r, n := range got {
		if f := strings.Split(r, "\t"); want[r] != n {
			t.Errorf("%s:%d (%s, %s): %d site(s), listed %d: send it through focusOwner, or list it in testdata/focus_sites.txt with where a focus it takes goes", f[0], at[r], f[1], f[2], n, want[r])
		}
	}
	for r := range want {
		if got[r] == 0 {
			t.Errorf("focus_sites.txt lists %q, which no shipped file holds: take the row out", r)
		}
	}
}

// TestTheFocusInventorySeesEveryKind holds every pattern of every kind to a
// fixture it must find, and the blanking to the comments and strings it must
// not: a script's, and a template's inline script's.
func TestTheFocusInventorySeesEveryKind(t *testing.T) {
	hiders := map[string]bool{"folded": true}
	for _, c := range []struct{ name, src, kinds string }{
		{"a.js", "x.focus({ preventScroll: true }); input.blur();", "focus blur"},
		{"a.js", "d.showModal(); confirmDialog.close(); dlg.close(); es.close();", "dialog close close close"},
		{"a.html", `<dialog id="x"><form method="dialog"><input autofocus>`, "dialog dialog autofocus"},
		{"a.js", "main.innerHTML = s; main.replaceChildren(n);", "mainSwap mainSwap rerender rerender"},
		{"a.js", "clear(box); b.replaceChildren(); b.outerHTML = s; r.remove(); b.removeChild(c); o.replaceWith(c);", "rerender rerender rerender rerender rerender rerender"},
		{"a.js", `host.textContent = ""; box.textContent = message; p.innerText = t; setDisabled(b, true);`, "textContent textContent textContent setDisabled"},
		{"a.js", `b.disabled = !ok; b.toggleAttribute("disabled", on); p.hidden = true; p.setAttribute("hidden", "");`, "disabledWrite disabledWrite hiddenWrite hiddenWrite"},
		{"a.js", `el("p", { attrs: { hidden: true, disabled: false } }); n.style.display = "none"; n.style.setProperty("visibility", "hidden"); n.inert = true; n.setAttribute("inert", "");`,
			"disabledWrite hiddenWrite hiddenWrite hiddenWrite inert inert"},
		{"a.html", `<button disabled>Go</button><p class="x" hidden></p><div inert><h1 tabindex="-1">`, "disabledWrite hiddenWrite inert tabindex"},
		{"a.html", `<a aria-disabled="true">`, "ariaDisabled"},
		{"a.js", `p.tabIndex = -1; el("div", { attrs: { tabindex: "-1" } }); n.setAttribute("tabindex", "0"); d.open = false; confirm("Go?"); alert(m);`, "tabindex tabindex tabindex detailsOpen confirm confirm"},
		{"a.js", "a.classList.toggle(\"folded\", on); b.classList.add(\"lit\"); c.classList.add(kind); d.className = \"x folded\"; e.className = \"plain\";", "classHide classHide classHide"},
		{"a.css", "@media (x) { .a, .b { display: none; } } .r { content-visibility: hidden } .l { overflow-y: auto }", "cssHide cssHide cssScroll"},
		{"a.html", `<p style="visibility: hidden; overflow: scroll">`, "cssHide cssScroll"},
		{"a.html", "<script>\n x.focus(); // y.focus()\n s = 'z.blur()'; </script><style> .a { display: none } </style>", "focus cssHide"},
		{"a.js", "// x.focus()\n/* y.blur() */ s = \"z.focus()\" + `w.blur() ${q.close()}`;", "close"},
		{"a.css", "/* .x { display: none } */ .y { color: red }", ""},
		{"a.html", "<!-- <dialog> --> {{/* autofocus */}}", ""},
	} {
		rows, _ := focusSitesOf(c.name, c.src, hiders)
		var kinds []string
		for _, r := range rows {
			kinds = append(kinds, r[strings.LastIndexByte(r, '\t')+1:])
		}
		if strings.Join(kinds, " ") != c.kinds {
			t.Errorf("%s %q: found %q, want %q", c.name, c.src, kinds, c.kinds)
		}
	}
}
