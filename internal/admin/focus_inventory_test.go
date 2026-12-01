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
// browser, one pattern each. The css kinds read stylesheets and templates, the
// rest scripts and templates.
var focusKinds = []struct {
	name string
	css  bool
	re   *regexp.Regexp
}{
	{"focus", false, regexp.MustCompile(`\.focus\(`)},
	{"blur", false, regexp.MustCompile(`\.blur\(`)},
	{"dialog", false, regexp.MustCompile(`\.showModal\(|<dialog\b|method=["']dialog["']|\b\w*(?:[Dd]ialog|[Mm]odal)\.close\(`)},
	{"autofocus", false, regexp.MustCompile(`\bautofocus\b`)},
	{"mainSwap", false, regexp.MustCompile(`\bmain\.(?:(?:inner|outer)HTML|textContent)\s*=[^=]|\bmain\.(?:replaceChildren|replaceWith)\(`)},
	{"rerender", false, regexp.MustCompile(`\bclear\([^)]|\.replaceChildren\(|\.(?:inner|outer)HTML\s*=[^=]|\.remove\(\)|\.removeChild\(|\.replaceWith\(`)},
	{"textContent", false, regexp.MustCompile("\\.textContent\\s*=\\s*(?:\"\"|''|``)")},
	{"setDisabled", false, regexp.MustCompile(`\bsetDisabled\(`)},
	{"disabledWrite", false, regexp.MustCompile(`\.disabled\s*=[^=]|(?:set|remove|toggle)Attribute\(\s*["']disabled["']`)},
	{"hiddenWrite", false, regexp.MustCompile(`\.hidden\s*=[^=]|(?:set|remove|toggle)Attribute\(\s*["']hidden["']`)},
	{"ariaDisabled", false, regexp.MustCompile(`aria-disabled`)},
	{"tabindex", false, regexp.MustCompile(`\.tabIndex\s*=[^=]|(?:set|remove)Attribute\(\s*["']tabindex["']|\btabindex:`)},
	{"detailsOpen", false, regexp.MustCompile(`\.open\s*=[^=]`)},
	{"confirm", false, regexp.MustCompile(`\b(?:confirm|alert|prompt)\(`)},
	{"cssHide", true, regexp.MustCompile(`display:\s*none|visibility:\s*hidden|content-visibility:\s*hidden`)},
	{"cssScroll", true, regexp.MustCompile(`overflow(?:-[xy])?:\s*(?:auto|scroll)`)},
}

// blankComments blanks a shipped file's comments and keeps its lines: a
// script's, quote-aware (a string or a template literal passes; a quote's
// string ends at its line's end), block comments everywhere and a template's
// markup comments.
func blankComments(src, ext string) string {
	b := []byte(src)
	var quote byte
	for i := 0; i < len(b); i++ {
		c, rest, end := b[i], src[i:], ""
		switch {
		case quote != 0 && c == '\\':
			i++
		case quote != 0 && (c == quote || c == '\n' && quote != '`'):
			quote = 0
		case quote == 0 && ext == ".js" && strings.IndexByte("\"'`", c) >= 0:
			quote = c
		case quote == 0 && ext == ".js" && strings.HasPrefix(rest, "//"):
			end = "\n"
		case quote == 0 && strings.HasPrefix(rest, "/*"):
			end = "*/"
		case quote == 0 && ext == ".html" && strings.HasPrefix(rest, "<!--"):
			end = "-->"
		}
		if end != "" {
			j := len(src)
			if k := strings.Index(rest[2:], end); k >= 0 {
				j = i + 2 + k + len(end)
			}
			for ; i < j; i++ {
				if b[i] != '\n' {
					b[i] = ' '
				}
			}
			i--
		}
	}
	return string(b)
}

// focusSitesOf is a shipped file's inventory: each hit's row (its path, where
// it falls and its kind) and its line. Where is a script's top-level function
// (its own on its declaration's line), a stylesheet's rule, "-" in a template.
func focusSitesOf(name, src string) (rows []string, lines []int) {
	ext := path.Ext(name)
	text := blankComments(src, ext)
	for _, k := range focusKinds {
		if ext != ".html" && (ext != ".js" || k.css) && (ext != ".css" || !k.css) {
			continue
		}
		for _, loc := range k.re.FindAllStringIndex(text, -1) {
			where, head := "-", text[:loc[0]]
			if o := strings.LastIndexByte(head, '{'); ext == ".css" && o >= 0 {
				where = strings.Join(strings.Fields(head[strings.LastIndexAny(head[:o], "{}")+1:o]), " ")
			} else if ext == ".js" {
				where = enclosingJSFunction(text[:loc[0]+strings.IndexByte(text[loc[0]:]+"\n", '\n')])
			}
			rows, lines = append(rows, name+"\t"+where+"\t"+k.name), append(lines, strings.Count(head, "\n")+1)
		}
	}
	return rows, lines
}

// TestEveryFocusSiteIsTheOwnersOrListed walks every file the console embeds
// (staticFS and templateFS) and holds each focus site to
// testdata/focus_sites.txt: a row per file, place and kind, its count, and
// where a focus taken there goes. A new site fails until it goes through the
// owner or is listed with its reason; so does a count that moves, and a row
// no site is left for.
func TestEveryFocusSiteIsTheOwnersOrListed(t *testing.T) {
	got, at := map[string]int{}, map[string]int{}
	for _, fsys := range []fs.FS{staticFS, templateFS} {
		err := fs.WalkDir(fsys, ".", func(name string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			raw, err := fs.ReadFile(fsys, name)
			rows, lines := focusSitesOf(name, string(raw))
			for i, r := range rows {
				got[r], at[r] = got[r]+1, lines[i]
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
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
// fixture it must find, and the blanking to the comments it must not.
func TestTheFocusInventorySeesEveryKind(t *testing.T) {
	for _, c := range []struct{ name, src, kinds string }{
		{"a.js", "x.focus({ preventScroll: true }); input.blur();", "focus blur"},
		{"a.js", "d.showModal(); confirmDialog.close(); modal.close();", "dialog dialog dialog"},
		{"a.html", `<dialog id="x"><form method="dialog"><input autofocus>`, "dialog dialog autofocus"},
		{"a.js", "main.innerHTML = s; main.replaceChildren(n);", "mainSwap mainSwap rerender rerender"},
		{"a.js", "clear(box); b.replaceChildren(); b.outerHTML = s; r.remove(); b.removeChild(c); o.replaceWith(c);", "rerender rerender rerender rerender rerender rerender"},
		{"a.js", `host.textContent = ""; setDisabled(b, true);`, "textContent setDisabled"},
		{"a.js", `b.disabled = !ok; b.toggleAttribute("disabled", on); p.hidden = true; p.setAttribute("hidden", "");`, "disabledWrite disabledWrite hiddenWrite hiddenWrite"},
		{"a.html", `<a aria-disabled="true">`, "ariaDisabled"},
		{"a.js", `p.tabIndex = -1; el("div", { attrs: { tabindex: "-1" } }); d.open = false; confirm("Go?"); alert(m);`, "tabindex tabindex detailsOpen confirm confirm"},
		{"a.css", "@media (x) { .a, .b { display: none; } } .r { content-visibility: hidden } .l { overflow-y: auto }", "cssHide cssHide cssScroll"},
		{"a.html", `<p style="visibility: hidden; overflow: scroll">`, "cssHide cssScroll"},
		{"a.js", "// x.focus()\n/* y.blur() */ s = \"// z.focus()\" + `/* w.blur() */`;", "focus blur"},
		{"a.css", "/* .x { display: none } */ .y { color: red }", ""},
		{"a.html", "<!-- <dialog> --> {{/* autofocus */}}", ""},
	} {
		rows, _ := focusSitesOf(c.name, c.src)
		var kinds []string
		for _, r := range rows {
			kinds = append(kinds, r[strings.LastIndexByte(r, '\t')+1:])
		}
		if strings.Join(kinds, " ") != c.kinds {
			t.Errorf("%s %q: found %q, want %q", c.name, c.src, kinds, c.kinds)
		}
	}
}
