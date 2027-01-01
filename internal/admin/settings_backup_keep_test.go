package admin

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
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

// labelOf is the text of an input's label, the one around it or the one that
// names its id, or "".
func labelOf(in *html.Node) string {
	root := in
	for n := in; n != nil; n = n.Parent {
		if n.Data == "label" {
			return htmlText(n)
		}
		root = n
	}
	id := railAttr(in, "id")
	if l := railFind(root, func(n *html.Node) bool { return n.Data == "label" && id != "" && railAttr(n, "for") == id }); l != nil {
		return htmlText(l)
	}
	return ""
}

// settingsFormRun is a rendered form's inputs under the submit handler of
// initSettings. An input holds what was typed, else its value attribute, which
// is defaultValue. A control that is not here is one the page did not offer.
// The steps begin once the page has hidden what the bridge says is managed: the
// .field around an input, by its number, the one ancestor an input has here.
// Each save's PATCH goes to the bridge, and what the page hears of it waits for
// the step that settles that save. The page's lines that a save changes are
// read with the inputs, by their ids, and what the page says of a save is read
// as that save's handler ends.
const settingsFormRun = `
const input = JSON.parse(await (await import("node:fs/promises")).readFile(process.argv[2], "utf8"));
const fields = input.controls.map(() => ({ hidden: false }));
class Control {
  constructor(c) {
    Object.assign(this, { typed: null, hidden: false, dataset: {}, defaultChecked: c.checked, labels: c.label ? [{ textContent: c.label }] : [] }, c);
  }
  get value() { return this.typed ?? this.defaultValue; }
  set value(v) { this.typed = String(v); }
  getAttribute(key) { return key === "name" ? this.name : null; }
  closest(sel) {
    const field = fields[this.field] ?? null;
    return sel === ".field" || (sel === "[hidden]" && field?.hidden) ? field : null;
  }
}
const controls = input.controls.map((c) => new Control(c));
const control = (name) => controls.find((c) => c.name === name) ?? null;
const lines = Object.fromEntries(input.lines.map((l) => [l.id, { value: l.id, hidden: l.hidden, gone: false, remove() { this.gone = true; } }]));
const boxes = () => Object.fromEntries(controls.map((c) => [c.name, { value: c.value, placeholder: c.placeholder, hidden: c.hidden || c.closest("[hidden]") !== null }])
  .concat(Object.entries(lines).map(([id, l]) => [id, { value: l.value, hidden: l.hidden || l.gone }])));
const ticks = () => Object.fromEntries(controls.filter((c) => c.type === "checkbox").map((c) => [c.name, { on: c.checked, held: c.disabled }]));
const msg = { textContent: "", className: "", hidden: true };
const restart = input.restart && { ...input.restart, addEventListener() {} }; // null where the page has no such button
const RESTART_PENDING_KEY = "restart"; // by any name
const kept = new Map(); // what this tab remembers from page to page
Object.defineProperty(globalThis, "sessionStorage", { value: {
  getItem: (key) => kept.get(key) ?? null, setItem: (key, v) => { kept.set(key, v); }, removeItem: (key) => { kept.delete(key); },
} });
globalThis.location = { hash: "" };
let submit = null, autocertPollTimer = null, opened;
const open = new Promise((r) => { opened = r; });
function collapseEmptySettingsSections() { opened(); }
const form = {
  addEventListener: (_, fn) => { submit = fn; },
  querySelector: (sel) => control(/name="?(\w+)/.exec(sel)[1]),
  querySelectorAll: (sel) => controls.filter((c) => sel === 'input[type="' + c.type + '"]'),
};
globalThis.document = {
  activeElement: null,
  getElementById: (id) => ({ "settings-form": form, "settings-msg": msg, "restart-btn": restart })[id] ?? (lines[id]?.gone === false ? lines[id] : null),
  querySelectorAll: (sel) => (sel === "[name]" ? controls : []),
};
globalThis.CSS = { escape: (s) => s };
globalThis.FormData = class {
  constructor() { this.held = new Map(controls.filter((c) => !c.disabled && (c.type !== "checkbox" || c.checked)).map((c) => [c.name, c.value])); }
  get(name) { return this.held.get(name) ?? null; }
};
const LOST = "Failed to fetch";
function said() {
  const line = msg.className.replace("status ", "") + ": " + msg.textContent;
  if (line === "ok: Saved.") return "saved";
  return line.startsWith("err: Save failed: " + LOST) ? "lost" : line.replace(/^err: Save failed: .*/s, "failed");
}
const bridge = globalThis.fetch, saves = [];
const patch = (body) => bridge(input.bridge + "/api/settings", { method: "PATCH", headers: { "content-type": "application/json" }, body });
let reads = "work", asked = 0, cut = false; // how the page's reads of the settings go, their number, and that the next save never reaches the bridge
let ending = null; // the save whose handler goes on to its end: a read is asked there
let held, waits = new Promise((r) => { held = r; }); // that the answer to the next read is held
async function readSettings() {
  const how = reads;
  asked++;
  if (how === "fail") throw new TypeError(LOST);
  const answer = how === "odd" ? new Response("{}") : await bridge(input.bridge + "/api/settings");
  if (how === "wait") {
    const now = held;
    waits = new Promise((r) => { held = r; });
    await new Promise((r) => { ending.hear = r; now(); });
  }
  return answer;
}
globalThis.fetch = async (path, init) => {
  if (init.method !== "PATCH") return path === "/api/settings" ? readSettings() : new Response("{}");
  const save = saves.at(-1), lost = cut;
  save.sent = JSON.parse(init.body);
  cut = false;
  const real = lost ? null : await patch(init.body), body = await real?.text();
  save.reached();
  const as = await save.answer;
  if (as.lost) throw new TypeError(LOST);
  return new Response(as.body ?? body, { status: as.status ?? real.status });
};
const end = (n, as) => { ending = saves[n - 1]; ending.settle(as); return Promise.race([ending.ended, waits]); };
const steps = {
  send: () => {
    const save = { sent: null, how: "out" }, before = asked;
    const reached = new Promise((r) => { save.reached = r; });
    save.answer = new Promise((r) => { save.settle = r; });
    saves.push(save);
    save.ended = submit({ preventDefault() {} }).then(() => {
      Object.assign(save, { how: said(), says: msg.textContent, boxes: boxes(), ticks: ticks(), reads: asked - before,
        restart: restart?.hidden === false, due: kept.get(RESTART_PENDING_KEY) === "1" });
    });
    return Promise.race([reached, save.ended]);
  },
  save: async () => { await steps.send(); await end(saves.length, {}); },
  answer: (n, status, body) => end(n, { status, body }),
  lose: (n) => end(n, { lost: true }),
  cut: async () => { cut = true; await steps.send(); await end(saves.length, { lost: true }); },
  late: (n) => patch(JSON.stringify(saves[n - 1].sent)),
  elsewhere: (what) => patch(what.startsWith("{") ? what : '{"backupKeep":' + what + "}"),
  tick: (name) => { control(name).checked = !control(name).checked; },
  reads: (how) => { reads = how; },
  hear: (n) => { saves[n - 1].hear(); return saves[n - 1].ended; },
};
initSettings();
await open;
for (const step of input.steps.split(", ")) {
  const typed = /^(\w+)=(.*)$/.exec(step), [name, ...rest] = step.split(" ");
  if (typed) control(typed[1]).value = typed[2];
  else await steps[name](...rest);
}
const did = saves.map(({ sent, how }) => (sent ? sent.backupKeep ?? "no count" : "nothing") + " " + how);
process.stdout.write("\n" + JSON.stringify(saves) + "\n" + did.join("; "), () => process.exit(0));
`

// settingsForm takes the steps, in order, on the Settings page srv renders, by
// the shipped submit handler under node, and returns for each save the count it
// sent and how it ended: "7 lost; -1 saved", or "nothing" and the page's words
// where no request went out. The steps:
//
//	box=text     text is typed in the box of that name
//	send         Save is clicked, and the bridge has the request
//	answer N     the Nth save hears the bridge's answer, or the status and the
//	             body that follow in its place
//	lose N       the Nth save hears nothing
//	save         Save is clicked, and hears the bridge's answer
//	cut          Save is clicked, its request never reaches the bridge, and it
//	             hears nothing
//	late N       the request of the Nth save, which was cut, reaches the bridge
//	             after all
//	elsewhere K  another page saves the count K, or the JSON object given
//	tick box     the box of that name is ticked, or is no longer
//	reads HOW    the page's reads of the settings from here on fail, wait for
//	             their answer, are answered with an object that names nothing
//	             (odd), or work
//	hear N       the Nth save hears what the bridge said as the save read the
//	             settings, whose answer waited
func settingsForm(t *testing.T, srv *Server, steps string) string {
	t.Helper()
	_, did := settingsFormSaves(t, srv, steps)
	return did
}

// settingsFormSave is one save of the form: the whole body it sent, how it
// ended, what the page then said, every box and every checkbox as the end of
// the save left it, and how often the page read the settings meanwhile. Restart
// says that the button that restarts the bridge is there then, and Due that the
// tab remembers a restart that is still to come.
type settingsFormSave struct {
	Sent      map[string]any
	How, Says string
	Boxes     map[string]settingsFormBox
	Ticks     map[string]settingsFormTick
	Reads     int
	Restart   bool
	Due       bool
}

// settingsFormTick is a checkbox of the form: ticked, and held, which is
// disabled.
type settingsFormTick struct{ On, Held bool }

// settingsFormBox is an input of the form as the page shows it, or one of the
// page's lines that a save changes.
type settingsFormBox struct {
	Value, Placeholder string
	Hidden             bool
}

// settingsFormSaves takes settingsForm's steps and returns every save whole
// beside settingsForm's answer.
func settingsFormSaves(t *testing.T, srv *Server, steps string) ([]settingsFormSave, string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; this test executes the shipped console source")
	}
	page := pageOn(t, srv, "/settings", false)
	doc, err := html.Parse(strings.NewReader(page))
	if err != nil {
		t.Fatal(err)
	}
	lines := []map[string]any{}
	for _, id := range []string{"cloud-copy-rollback", "cloud-copy-filed"} {
		if line := htmlByID(doc, id); line != nil {
			lines = append(lines, map[string]any{"id": id, "hidden": htmlHasAttr(line, "hidden")})
		}
	}
	var controls []map[string]any
	fields := map[*html.Node]int{}
	for _, in := range settingsInputs(t, page) {
		c := map[string]any{"name": railAttr(in, "name"), "type": railAttr(in, "type"), "label": labelOf(in), "defaultValue": railAttr(in, "value"),
			"placeholder": railAttr(in, "placeholder"), "disabled": htmlHasAttr(in, "disabled"), "checked": htmlHasAttr(in, "checked")}
		if c["type"] == "checkbox" {
			c["defaultValue"] = "on"
		}
		if field := fieldOf(in); field != nil {
			if _, seen := fields[field]; !seen {
				fields[field] = len(fields)
			}
			c["field"] = fields[field]
		}
		controls = append(controls, c)
	}
	var restart map[string]any
	if button := htmlByID(doc, "restart-btn"); button != nil {
		restart = map[string]any{"hidden": htmlHasAttr(button, "hidden")}
	}
	src := readConsoleJS(t, "static/app.js")
	script := extractJSConst(t, src, "API") + extractJSConst(t, src, "PATCH_INPUT_NAMES") + settingsFormRun
	for _, rest := range strings.Fields(`initSettingsTabs
		wireUpdatePanel renderSettingsPrereqs initEnrichmentSource refreshCertInfo refreshBackups
		bindTailscaleRefreshButton refreshAutocertTile pageInterval`) {
		script += "function " + rest + "() {}\n"
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	printed := strings.Split(string(runScriptUnderNode(t, node, withReachedFunctions(t, script, src, "initSettings", "errorFromResponse"),
		map[string]any{"controls": controls, "lines": lines, "restart": restart, "steps": steps, "bridge": ts.URL})), "\n")
	var saves []settingsFormSave
	if len(printed) < 2 {
		t.Fatalf("the form's run printed %q, want its saves and what they did", printed)
	}
	if err := json.Unmarshal([]byte(printed[len(printed)-2]), &saves); err != nil {
		t.Fatalf("the form's saves do not read: %v", err)
	}
	return saves, printed[len(printed)-1]
}

// fieldOf is the .field around an input, which is what the page hides when the
// control plane owns the setting, or nil.
func fieldOf(in *html.Node) *html.Node {
	for n := in; n != nil; n = n.Parent {
		if railHasClass(n, "field") {
			return n
		}
	}
	return nil
}

// bridgeKeeping is a bridge whose file holds the count, none where it is "",
// and what reads the count back from the file.
func bridgeKeeping(t *testing.T, count string) (*Server, func() string) {
	t.Helper()
	if _, err := strconv.Atoi(count); errors.Is(err, strconv.ErrRange) {
		t.Skip("this platform's int does not hold the count, so no file loads with it")
	}
	srv, _, cfgPath := newTestServer(t)
	if count != "" {
		writePlayerConfig(t, srv, cfgPath, "backup:\n    keep: "+count+"\n")
	}
	return srv, func() string {
		t.Helper()
		cfg, err := config.Load(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		return strconv.Itoa(cfg.Backup.Keep)
	}
}

// TestTheSettingsFormSendsTheSnapshotCountOnlyWhereItChanged: the count goes
// out while its text is neither the one the page was given nor the one it last
// saved. A save that failed is sent again, one that landed is not, and what is
// typed before the answer is still to be saved.
func TestTheSettingsFormSendsTheSnapshotCountOnlyWhereItChanged(t *testing.T) {
	saves := []struct{ what, steps, want string }{
		{"untouched", "save", "no count saved"},
		{"changed, and the save fails", "backupKeep=-1, send, lose 2", "-1 lost"},
		{"saved again", "save", "-1 saved"},
		{"once it is saved", "save", "no count saved"},
		{"changed, and changed again before the answer", "backupKeep=9, send, backupKeep=12, answer 5", "9 saved"},
		{"what was typed before the answer", "save", "12 saved"},
		{"back to the count the page was given", "backupKeep=7, save", "7 saved"},
		{"emptied", "backupKeep=, save", "no count saved"},
		{"the count last saved, typed again", "backupKeep=7, save", "no count saved"},
	}
	var steps []string
	for _, s := range saves {
		steps = append(steps, s.steps)
	}
	srv, _, _ := newTestServer(t)
	did := strings.Split(settingsForm(t, srv, strings.Join(steps, ", ")), "; ")
	if len(did) != len(saves) {
		t.Fatalf("the page made the saves %q, want %d", did, len(saves))
	}
	for i, s := range saves {
		if did[i] != s.want {
			t.Errorf("%s: %q, want %q", s.what, did[i], s.want)
		}
	}
}

// TestASaveOfAnotherSettingLeavesTheSnapshotCountAsItIs: the page opened over a
// count, and a save of its form that changes the library's name. The file keeps
// its count: one JavaScript cannot hold, and the -1 the Backups tray set while
// the page stood open at 7, which the save put back to 7, and so turned the
// deletion of old snapshots on.
func TestASaveOfAnotherSettingLeavesTheSnapshotCountAsItIs(t *testing.T) {
	for _, tc := range []struct{ name, file, since string }{
		{"minus one", "-1", ""}, {"366", "366", ""}, {"past 2^53", "9007199254740993", ""},
		{"zero", "0", ""}, {"no count", "", ""}, {"minus one set since the page was opened", "7", "-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, inFile := bridgeKeeping(t, tc.file)
			steps, want := "libraryName=Renamed, save", inFile()
			if tc.since != "" {
				steps, want = "elsewhere "+tc.since+", "+steps, tc.since
			}
			if did := settingsForm(t, srv, steps); did != "no count saved" {
				t.Errorf("the save of another setting: %q, want it to send no count", did)
			}
			if name := srv.deps.CfgHolder.Load().LibraryName; name != "Renamed" {
				t.Errorf("the save left the library's name at %q", name)
			}
			if got := inFile(); got != want {
				t.Errorf("after the save of another setting the file's count is %s, want %s", got, want)
			}
		})
	}
}

// TestACountWhoseSaveIsNotConfirmedIsSentAgain: a save of the count whose end
// the page does not know may have written the file. The next save then sends the
// box's count, the page's own included, or the page would say "Saved." over a
// file that holds the other one, and the next prune would delete by it. Only
// the latest save that carried the count says how that stands: its success,
// after which the count is left out again, or the bridge's own refusal, which
// wrote nothing and so changes nothing.
func TestACountWhoseSaveIsNotConfirmedIsSentAgain(t *testing.T) {
	for _, tc := range []struct{ name, page, steps, want, file string }{
		{"no answer, and the page's count typed back", "-1",
			"backupKeep=7, send, lose 1, backupKeep=-1, save",
			"7 lost; -1 saved", "-1"},
		{"the page's count typed back before the answer", "-1",
			"backupKeep=7, send, backupKeep=-1, send, answer 1, answer 2, libraryName=Renamed, save",
			"7 saved; -1 saved; no count saved", "-1"},
		{"an older save's success, a newer one out, and the older count typed again", "-1",
			"backupKeep=7, send, backupKeep=9, send, answer 1, backupKeep=7, save",
			"7 saved; 9 out; 7 saved", "7"},
		{"an older save's success, a newer one out, and the page's count typed back", "-1",
			"backupKeep=7, send, backupKeep=9, send, answer 1, backupKeep=-1, save",
			"7 saved; 9 out; -1 saved", "-1"},
		{"a newer save with no answer after an older one's success", "-1",
			"backupKeep=7, send, backupKeep=9, send, answer 1, lose 2, backupKeep=7, save",
			"7 saved; 9 lost; 7 saved", "7"},
		{"a save with no answer after one that is confirmed", "-1",
			"backupKeep=7, save, backupKeep=9, send, lose 2, backupKeep=7, save",
			"7 saved; 9 lost; 7 saved", "7"},
		{"an older save with no answer after a newer one's success", "-1",
			"backupKeep=7, send, backupKeep=9, send, answer 2, lose 1, libraryName=Renamed, save",
			"7 lost; 9 saved; no count saved", "9"},
		{"the bridge's refusal, and -1 set elsewhere since", "7",
			"backupKeep=9, updateQuietHours=23:00, save, elsewhere -1, backupKeep=7, updateQuietHours=, save",
			"9 failed; no count saved", "-1"},
		{"the bridge's refusal after a save with no answer", "7",
			"backupKeep=9, send, lose 1, backupKeep=12, updateQuietHours=23:00, save, backupKeep=7, updateQuietHours=, save",
			"9 lost; 12 failed; 7 saved", "7"},
		{"the bridge's refusal of an older save, a newer one out", "7",
			"backupKeep=9, updateQuietHours=23:00, send, updateQuietHours=, send, answer 1, backupKeep=7, save",
			"9 failed; 9 out; 7 saved", "7"},
		{"a 4xx that is not the bridge's", "-1",
			"backupKeep=7, send, answer 1 404 <html>, backupKeep=-1, save",
			"7 failed; -1 saved", "-1"},
		{"a failure of the bridge's own", "-1",
			`backupKeep=7, send, answer 1 500 {"error":"save-config"}, backupKeep=-1, save`,
			"7 failed; -1 saved", "-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, inFile := bridgeKeeping(t, tc.page)
			if did := settingsForm(t, srv, tc.steps); did != tc.want {
				t.Errorf("the saves: %q, want %q", did, tc.want)
			}
			if got := inFile(); got != tc.file {
				t.Errorf("the file's count is %s, want %s", got, tc.file)
			}
		})
	}
}

// TestTheSettingsFormRefusesANumberThatIsNotPlainDigits: a browser takes 1e3
// for a number, of which parseInt reads the 1, and past 2^53 a number is
// rounded. The form sends nothing then and names the box; the plain digits
// typed after it are saved. The count the page was given is asked too, once the
// page has to send it.
func TestTheSettingsFormRefusesANumberThatIsNotPlainDigits(t *testing.T) {
	refused := func(label string) string { return "nothing err: " + label + ": write a whole number in digits." }
	for _, tc := range []struct{ box, label, typed string }{
		{"backupKeep", "Snapshots to keep", "1e3"},
		{"backupKeep", "Snapshots to keep", "9007199254740993"},
		{"backupKeep", "Snapshots to keep", "1e-400"},
		{"scanIntervalSec", "Scan interval (seconds)", "1e3"},
		{"updateCheckIntervalHours", "Check interval (hours)", "1e3"},
		{"backupIntervalHours", "Snapshot every (hours)", "1e3"},
		{"retentionPlaybackHistoryDays", "Keep playback history for (days)", "1e3"},
		{"retentionDeviceRegistrationDays", "Forget unseen devices after (days)", "1e3"},
	} {
		t.Run(tc.box+" "+tc.typed, func(t *testing.T) {
			srv, _, _ := newTestServer(t)
			did, _, _ := strings.Cut(settingsForm(t, srv, tc.box+"="+tc.typed+", save, "+tc.box+"=120, save"), "; ")
			if want := refused(tc.label); did != want {
				t.Errorf("the save of %s: %q, want %q", tc.typed, did, want)
			}
			var now map[string]any
			if doJSON(t, srv.Handler(), "GET", "/api/settings", nil, &now); now[tc.box] != 120.0 {
				t.Errorf("the 120 typed after it is not saved: the bridge holds %v", now[tc.box])
			}
		})
	}
	t.Run("the page's own count after a save with no answer", func(t *testing.T) {
		srv, inFile := bridgeKeeping(t, "9007199254740993")
		did := settingsForm(t, srv, "backupKeep=7, send, lose 1, backupKeep=9007199254740993, save")
		if want := "7 lost; " + refused("Snapshots to keep"); did != want || inFile() != "7" {
			t.Errorf("the saves: %q over a file at %s, want %q over 7", did, inFile(), want)
		}
	})
}

// jobTraysRun mounts the Jobs page's trays as they ship, makes the changes in
// their number boxes, and prints the bounds and the hint of the count's row,
// and what each change sent and the tray then said.
const jobTraysRun = `
const cases = JSON.parse(await (await import("node:fs/promises")).readFile(process.argv[2], "utf8"));
const walk = (n, f) => { f(n); for (const c of n.children) walk(c, f); };
const rows = {};
document.querySelector = () => Object.assign(new El("div"), { parentNode: { insertBefore: (tray) => {
  let status = null;
  walk(tray, (n) => { if (n.className === "tray-status") status = n; });
  walk(tray, (row) => {
    if (row.className !== "tray-row") return;
    let box = null, hint = "";
    walk(row, (n) => {
      if (n.type === "number") box = n;
      if (n.className === "tray-hint") hint = n.textContent;
    });
    if (box) rows[box.dataset.field] = { box, hint, status };
  });
} } });
mountJobTrays();
await new Promise((r) => setTimeout(r, 0)); // the settings snapshot lands
const changes = [];
for (const c of cases ?? []) {
  const { box, status } = rows[c.field];
  patches = [];
  patchAnswer = {};
  box.value = c.text;
  box.validity.badInput = c.unreadable;
  await box.dispatch("change");
  changes.push((patches.map((p) => JSON.stringify(p)).join() || "nothing") + " " + status.textContent);
}
const { box, hint } = rows.backupKeep;
console.log(JSON.stringify({ min: box.min ?? "", max: box.max ?? "", hint, changes }));
`

// jobTrays is what jobTraysRun printed.
type jobTrays struct {
	Min, Max, Hint string
	Changes        []string
}

// runJobTrays runs jobTraysRun over the changes.
func runJobTrays(t *testing.T, changes any) jobTrays {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; this test executes the shipped console source")
	}
	script := withReachedFunctions(t, trayHarnessPreamble+jobTraysRun, readConsoleJS(t, "static/app.js"), "mountJobTrays", "carPlayBlurb")
	raw := runScriptUnderNode(t, node, script, changes)
	var out jobTrays
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("node answered %s: %v", raw, err)
	}
	return out
}

// TestTheBackupsTrayTakesEveryCount: the tray saves on change and asks nothing
// of the input's bounds, so they are read from the input it makes.
func TestTheBackupsTrayTakesEveryCount(t *testing.T) {
	row := runJobTrays(t, nil)
	if row.Min != "" || row.Max != "" {
		t.Errorf("the tray's count takes %q to %q, want no bound", row.Min, row.Max)
	}
	if row.Hint != keepHint {
		t.Errorf("the tray says %q of the count, want %q", row.Hint, keepHint)
	}
}

// TestATrayRefusesANumberThatIsNotPlainDigits: every number row of the trays
// refuses what the Settings form refuses, and a box the browser cannot read,
// whose value is "" as a blank one's is: the update check's blank box asks for
// the default, and sends 0.
func TestATrayRefusesANumberThatIsNotPlainDigits(t *testing.T) {
	const refused = "nothing Enter a whole number."
	type change struct {
		Field      string `json:"field"`
		Text       string `json:"text"`
		Unreadable bool   `json:"unreadable"`
		want       string
	}
	changes := []change{
		{"scanIntervalSec", "1e3", false, refused},
		{"backupIntervalHours", "1e3", false, refused},
		{"backupKeep", "1e3", false, refused},
		{"updateCheckIntervalHours", "1e3", false, refused},
		{"backupKeep", "9007199254740993", false, refused},
		{"backupKeep", "", true, refused},
		{"updateCheckIntervalHours", "", true, refused},
		{"backupKeep", "", false, refused},
		{"backupKeep", "-1", false, `{"backupKeep":-1} Saved.`},
		{"updateCheckIntervalHours", "", false, `{"updateCheckIntervalHours":0} Saved.`},
	}
	did := runJobTrays(t, changes).Changes
	if len(did) != len(changes) {
		t.Fatalf("the trays made the changes %q, want %d", did, len(changes))
	}
	for i, c := range changes {
		if did[i] != c.want {
			t.Errorf("%s at %q, unreadable %v: %q, want %q", c.Field, c.Text, c.Unreadable, did[i], c.want)
		}
	}
}
