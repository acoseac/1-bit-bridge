package admin

import (
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/net/html"

	"github.com/acoseac/1-bit-bridge/internal/config"
)

// The Settings form and backup.keep (backlog B1849). The bridge takes every
// whole number there, and a negative one keeps every snapshot. The page gave
// the field a minimum of 1 and a maximum of 365, so a file with -1 or 366 made
// the browser refuse every save of the form; and each save sent the number the
// page had opened with, whatever had been set since.

// keepHint is what the page and the Backups tray say of the two numbers that
// are no count.
var keepHint = fmt.Sprintf("0 is the default, %d; a negative number keeps every snapshot.", config.DefaultBackupKeep)

// TestTheSettingsFormTakesWhatTheBridgeTakes: every input of the rendered form
// takes the value it is rendered with, by its own attributes, which the browser
// checks before it lets the form be saved. Quiet hours that do not read are the
// server's to refuse.
func TestTheSettingsFormTakesWhatTheBridgeTakes(t *testing.T) {
	const quiet = "23:00 - 06:00"
	for _, keep := range []int{-1, -2, 366, 1000} {
		t.Run(strconv.Itoa(keep), func(t *testing.T) {
			srv, _, _ := newTestServer(t)
			if code := doJSON(t, srv.Handler(), "PATCH", "/api/settings",
				map[string]any{"backupKeep": keep, "updateQuietHours": quiet}, nil); code != 200 {
				t.Fatalf("premise: the bridge answers these two values with %d", code)
			}
			page := pageOn(t, srv, "/settings", false)
			shown := map[string]string{}
			for _, in := range settingsInputs(t, page) {
				name, value := railAttr(in, "name"), railAttr(in, "value")
				shown[name] = value
				if broken := brokenConstraint(in); broken != "" {
					t.Errorf("the browser refuses the whole form: %s holds %q, against its own %s", name, value, broken)
				}
			}
			if shown["backupKeep"] != strconv.Itoa(keep) || shown["updateQuietHours"] != quiet {
				t.Errorf("the page shows the count %q and the quiet hours %q, want %d and %q",
					shown["backupKeep"], shown["updateQuietHours"], keep, quiet)
			}
			if want := "Snapshots to keep " + keepHint + " When retention is enabled, older snapshots are pruned"; !strings.Contains(pageText(page), want) {
				t.Errorf("the page does not say %q", want)
			}
		})
	}
	srv, _, _ := newTestServer(t)
	var refused struct{ Error, Message string }
	if code := doJSON(t, srv.Handler(), "PATCH", "/api/settings", map[string]any{"updateQuietHours": "23:00"}, &refused); code != 400 || !strings.Contains(refused.Message, "quietHours") {
		t.Errorf("quiet hours with no end are answered %d %+v, want a 400 that names them", code, refused)
	}
}

// settingsInputs is the named inputs of a rendered Settings page's form.
func settingsInputs(t *testing.T, page string) []*html.Node {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(page))
	if err != nil {
		t.Fatal(err)
	}
	form := htmlByID(doc, "settings-form")
	if form == nil {
		t.Fatal("the page has no settings form")
	}
	return railFindAll(form, func(n *html.Node) bool { return n.Data == "input" && railAttr(n, "name") != "" })
}

// brokenConstraint is the attribute of an input that refuses the value the
// input is rendered with, as a browser reads it, or "".
func brokenConstraint(in *html.Node) string {
	value := railAttr(in, "value")
	if value == "" {
		if htmlHasAttr(in, "required") {
			return "required"
		}
		return "" // the other three ask nothing of an empty box
	}
	if p := railAttr(in, "pattern"); p != "" && !regexp.MustCompile(`^(?:`+p+`)$`).MatchString(value) {
		return "pattern " + p
	}
	n, _ := strconv.ParseFloat(value, 64)
	if low, err := strconv.ParseFloat(railAttr(in, "min"), 64); err == nil && n < low {
		return "min " + railAttr(in, "min")
	}
	if high, err := strconv.ParseFloat(railAttr(in, "max"), 64); err == nil && n > high {
		return "max " + railAttr(in, "max")
	}
	return ""
}

// settingsSave is one click on Save: what is typed first, what is typed while
// the PATCH is out, and the error that PATCH ends in; and, once it ran, the
// body it sent and what the page then said.
type settingsSave struct {
	Typed  map[string]string          `json:"typed,omitempty"`
	During map[string]string          `json:"during,omitempty"`
	Fails  string                     `json:"fails,omitempty"`
	Sent   map[string]json.RawMessage `json:"sent,omitempty"`
	Said   string                     `json:"said,omitempty"`
}

// settingsFormRun is a rendered form's inputs under the submit handler of
// initSettings. An input holds what was typed, else its value attribute, which
// is defaultValue. A control that is not here is one the page did not offer.
const settingsFormRun = `
const input = JSON.parse(await (await import("node:fs/promises")).readFile(process.argv[2], "utf8"));
class Control {
  constructor(c) { Object.assign(this, { typed: null, hidden: false }, c); }
  get value() { return this.typed ?? this.defaultValue; }
  set value(v) { this.typed = String(v); }
  closest() { return null; }
}
const controls = input.controls.map((c) => new Control(c));
const control = (name) => controls.find((c) => c.name === name) ?? null;
const type = (texts) => { for (const name in texts) control(name).value = texts[name]; };
let submit = null, save = null, autocertPollTimer = null;
const form = {
  addEventListener: (_, fn) => { submit = fn; },
  querySelector: (sel) => control(/name="?(\w+)/.exec(sel)[1]),
};
globalThis.document = { getElementById: (id) => (id === "settings-form" ? form : null) };
globalThis.CSS = { escape: (s) => s };
globalThis.FormData = class {
  constructor() { this.held = new Map(controls.filter((c) => c.sends).map((c) => [c.name, c.value])); }
  get(name) { return this.held.get(name) ?? null; }
};
const API = {
  get: async () => ({}),
  patch: async (_, body) => {
    save.sent = JSON.parse(JSON.stringify(body));
    type(save.during);
    if (save.fails) throw new Error(save.fails);
    return { fields: {} };
  },
};
function showMsg(_, kind, text) { save.said = kind + ": " + text; }
initSettings();
for (save of input.saves) {
  type(save.typed);
  await submit({ preventDefault() {} });
}
console.log(JSON.stringify(input.saves));
`

// saveSettings makes the saves one after another on a rendered page's form, by
// the shipped submit handler under node, and fails unless the page said of each
// how it went.
func saveSettings(t *testing.T, page string, saves ...settingsSave) []settingsSave {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; this test executes the shipped console source")
	}
	type control struct {
		Name  string `json:"name"`
		Value string `json:"defaultValue"`
		Sends bool   `json:"sends"`
	}
	var controls []control
	for _, in := range settingsInputs(t, page) {
		c := control{railAttr(in, "name"), railAttr(in, "value"), !htmlHasAttr(in, "disabled")}
		if railAttr(in, "type") == "checkbox" {
			c.Value, c.Sends = "on", c.Sends && htmlHasAttr(in, "checked")
		}
		controls = append(controls, c)
	}
	src := readConsoleJS(t, "static/app.js")
	script := extractJSConst(t, src, "PATCH_INPUT_NAMES") + settingsFormRun
	for _, rest := range strings.Fields(`initSettingsTabs hideManagedSettings collapseEmptySettingsSections
		wireUpdatePanel renderSettingsPrereqs initEnrichmentSource refreshCertInfo refreshBackups
		bindTailscaleRefreshButton refreshAutocertTile pageInterval`) {
		script += "function " + rest + "() {}\n"
	}
	raw := runScriptUnderNode(t, node, withReachedFunctions(t, script, src, "initSettings"),
		map[string]any{"controls": controls, "saves": saves})
	var done []settingsSave
	if err := json.Unmarshal(raw, &done); err != nil || len(done) != len(saves) {
		t.Fatalf("node answered %s: %v", raw, err)
	}
	for i, s := range done {
		want := "ok: Saved."
		if s.Fails != "" {
			want = "err: Save failed: " + s.Fails
		}
		if s.Said != want {
			t.Fatalf("save %d: the page says %q, want %q", i+1, s.Said, want)
		}
	}
	return done
}

// TestTheSettingsFormSendsTheSnapshotCountOnlyWhereItChanged: the count goes
// out while its text is neither the one the page was given nor the one it last
// saved. A save that failed is sent again, one that landed is not, and what is
// typed before the answer is still to be saved.
func TestTheSettingsFormSendsTheSnapshotCountOnlyWhereItChanged(t *testing.T) {
	srv, _, _ := newTestServer(t)
	keep := func(n string) map[string]string { return map[string]string{"backupKeep": n} }
	steps := []struct {
		what string
		save settingsSave
		want string // the count the save sends, "" for none
	}{
		{"untouched", settingsSave{}, ""},
		{"changed, and the save fails", settingsSave{Typed: keep("-1"), Fails: "the bridge is stopping"}, "-1"},
		{"saved again", settingsSave{}, "-1"},
		{"once it is saved", settingsSave{}, ""},
		{"changed, and changed again before the answer", settingsSave{Typed: keep("9"), During: keep("12")}, "9"},
		{"what was typed before the answer", settingsSave{}, "12"},
		{"back to the count the page was given", settingsSave{Typed: keep("7")}, "7"},
		{"emptied", settingsSave{Typed: keep("")}, ""},
		{"the count last saved, typed again", settingsSave{Typed: keep("7")}, ""},
	}
	var saves []settingsSave
	for _, s := range steps {
		saves = append(saves, s.save)
	}
	for i, done := range saveSettings(t, pageOn(t, srv, "/settings", false), saves...) {
		if got := string(done.Sent["backupKeep"]); got != steps[i].want {
			t.Errorf("%s: the save sent the count %q, want %q", steps[i].what, got, steps[i].want)
		}
	}
}

// TestASaveOfAnotherSettingLeavesTheSnapshotCountAsItIs: the page opened over a
// count, a save of its form that changes the library's name, and that body
// through the real PATCH. The file keeps its count: one JavaScript cannot hold,
// and the -1 the Backups tray set while the page stood open at 7, which the
// save put back to 7, and so turned the deletion of old snapshots on.
func TestASaveOfAnotherSettingLeavesTheSnapshotCountAsItIs(t *testing.T) {
	for _, tc := range []struct{ name, file, since string }{
		{"minus one", "-1", ""}, {"366", "366", ""}, {"past 2^53", "9007199254740993", ""},
		{"zero", "0", ""}, {"no count", "", ""}, {"minus one set since the page was opened", "7", "-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := strconv.Atoi(tc.file); errors.Is(err, strconv.ErrRange) {
				t.Skip("this platform's int does not hold the count, so no file loads with it")
			}
			srv, _, cfgPath := newTestServer(t)
			if tc.file != "" {
				writePlayerConfig(t, srv, cfgPath, "backup:\n    keep: "+tc.file+"\n")
			}
			patch := func(body any) {
				t.Helper()
				if code := doJSON(t, srv.Handler(), "PATCH", "/api/settings", body, nil); code != 200 {
					t.Fatalf("PATCH %v = %d", body, code)
				}
			}
			inFile := func() int {
				t.Helper()
				cfg, err := config.Load(cfgPath)
				if err != nil {
					t.Fatal(err)
				}
				return cfg.Backup.Keep
			}
			page := pageOn(t, srv, "/settings", false)
			if tc.since != "" {
				patch(map[string]any{"backupKeep": json.RawMessage(tc.since)})
			}
			before := inFile()
			sent := saveSettings(t, page, settingsSave{Typed: map[string]string{"libraryName": "Renamed"}})[0].Sent
			if n, ok := sent["backupKeep"]; ok {
				t.Errorf("the save of another setting sent the count, as %s", n)
			}
			patch(sent)
			if name := srv.deps.CfgHolder.Load().LibraryName; name != "Renamed" {
				t.Errorf("the save left the library's name at %q", name)
			}
			if after := inFile(); after != before {
				t.Errorf("the save of another setting changed the file's count from %d to %d", before, after)
			}
		})
	}
}

// backupsTrayRun mounts the Jobs page's trays as they ship and prints the
// bounds and the hint of the row that holds the count.
const backupsTrayRun = `
const walk = (n, f) => { f(n); for (const c of n.children) walk(c, f); };
document.querySelector = () => Object.assign(new El("div"), { parentNode: { insertBefore: (tray) => walk(tray, (row) => {
  let count = null, hint = "";
  walk(row, (n) => {
    if (n.dataset.field === "backupKeep") count = n;
    if (n.className === "tray-hint") hint = n.textContent;
  });
  if (row.className === "tray-row" && count) console.log(JSON.stringify({ min: count.min ?? "", max: count.max ?? "", hint }));
}) } });
mountJobTrays();
`

// TestTheBackupsTrayTakesEveryCount: the tray saves on change and asks nothing
// of the input's bounds, so they are read from the input it makes.
func TestTheBackupsTrayTakesEveryCount(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; this test executes the shipped console source")
	}
	names := append([]string{"mountJobTrays", "attachFeatureTray", "carPlayBlurb"}, trayHarnessFunctions...)
	raw := runScriptUnderNode(t, node, withFunctions(t, trayHarnessPreamble+backupsTrayRun, readConsoleJS(t, "static/app.js"), names...), nil)
	var row struct{ Min, Max, Hint string }
	if err := json.Unmarshal(raw, &row); err != nil {
		t.Fatalf("node answered %s: %v", raw, err)
	}
	if row.Min != "" || row.Max != "" {
		t.Errorf("the tray's count takes %q to %q, want no bound", row.Min, row.Max)
	}
	if row.Hint != keepHint {
		t.Errorf("the tray says %q of the count, want %q", row.Hint, keepHint)
	}
}
