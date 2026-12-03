package admin

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The focus a control keeps when it disables itself around a request.
//
// A browser moves focus off a focused control that becomes disabled (the
// focus fixup rule) and does not give it back when the control is enabled
// again: measured on Chrome 152, the Jobs page's "Scan now" read
// document.activeElement as the body after its click handler disabled it,
// and still as the body once it was enabled again, so a keyboard or
// screen-reader user lost their place after every "Scan now", "Retry
// missing" and the like (backlog B68). saveTrayField gave focus back for a
// tray's switch alone; setDisabled is that rule for every other control.

// setDisabledHarness models the focus fixup rule in a small DOM (a focused
// control that becomes disabled loses focus to the body, and enabling it
// again gives none back), runs the SHIPPED setDisabled from app.js over a
// script of steps per case, and prints where focus is after each one. The
// listener that ends its claims (focusOwner's) is registered once the
// document exists, as app.js registers it: a focus() that moves the focus
// tells the document's capture listeners (focusin), a move to the body tells
// nothing, as a browser's.
//
// A control is "connected" until a step replaces it, as a redraw does.
const setDisabledHarness = `
class El {
  constructor(name) { this.name = name; this.isDisabled = false; this.isConnected = true; this.dataset = {}; this.parentNode = null; this.children = []; }
  get disabled() { return this.isDisabled; }
  set disabled(v) { this.isDisabled = Boolean(v); }
  getClientRects() { return this.isConnected ? [{}] : []; }
  getAttribute() { return null; }
  focus() {
    if (this.isDisabled || !this.isConnected || document.activeElement === this) return;
    document.activeElement = this;
    for (const fn of document.capturing.focusin || []) fn({ type: "focusin", target: this });
  }
}
globalThis.document = {
  capturing: {},
  addEventListener(t, fn, capture) { if (capture === true) (this.capturing[t] ||= []).push(fn); },
  querySelector() { return null; },
  getElementById() { return null; },
};
document.body = new El("body");
document.activeElement = document.body;
// A frame after each step, as a browser's rendering step: a focus on a
// control disabled or taken out since goes to the body there, told by a
// focusout (a disable tells nothing at once: B1093), and the frame's
// callbacks run, then their tasks.
const frames = [];
globalThis.requestAnimationFrame = (f) => frames.push(f);
const frame = async () => {
  const a = document.activeElement;
  if (a !== document.body && (a.isDisabled || !a.isConnected)) {
    document.activeElement = document.body;
    for (const fn of document.capturing.focusout || []) fn({ type: "focusout", target: a, relatedTarget: null });
  }
  for (const f of frames.splice(0)) f(0);
  await new Promise((r) => setTimeout(r, 0));
};
focusOwner();
const cases = JSON.parse(await (await import("node:fs/promises")).readFile(process.argv[2], "utf8"));
const where = (btn, other) => {
  const at = document.activeElement;
  return at === btn ? "control" : at === other ? "other" : at === document.body ? "body" : "?";
};
const out = [];
for (const c of cases) {
  const btn = new El("btn"), other = new El("other");
  document.activeElement = document.body;
  const seen = [];
  for (const step of c.steps) {
    switch (step.replace(/!$/, "")) {
      case "focus": btn.focus(); break;
      case "focus-other": other.focus(); break;
      case "blur": document.activeElement = document.body; break;
      case "words": { const a = document.activeElement; document.activeElement = document.body;
        for (const fn of document.capturing.focusout || []) fn({ type: "focusout", target: a, relatedTarget: null }); break; }
      case "disable": setDisabled(btn, true); break;
      case "enable": setDisabled(btn, false); break;
      case "settle": focusOwner().settled(btn); break;
      case "replace": btn.isConnected = false; break;
      default: throw new Error("unknown step " + step);
    }
    // A step marked ! comes before the browser's next frame.
    if (!step.endsWith("!")) await frame();
    seen.push(where(btn, other));
  }
  out.push({ name: c.name, seen, disabled: btn.disabled });
}
console.log(JSON.stringify(out));
`

// TestSetDisabledGivesFocusBackToAControlThatHadIt runs the shipped
// setDisabled under node and pins where focus is at every step of a
// disable and the enable that ends it.
//
// It gives focus back to a control that had it, so a request does not cost a
// keyboard user their place; it takes none the control did not have (Safari
// does not focus a button on a click), none from what the reader moved to
// while the request was out, none once the focus has landed anywhere since,
// even where it went nowhere after (focusOwner ends the hold at the landing),
// none for a control a redraw replaced, and none for one enabled before the
// browser's next frame that the reader then left (the enable ends the hold).
func TestSetDisabledGivesFocusBackToAControlThatHadIt(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; this test executes the shipped console source")
	}
	type setDisabledCase struct {
		Name  string   `json:"name"`
		Steps []string `json:"steps"`
		want  []string // where focus is after each step
	}
	cases := []setDisabledCase{
		// The reported shape: focus is lost at the disable, as the browser
		// does it, and comes back at the enable.
		{Name: "focused, disabled, enabled", Steps: []string{"focus", "disable", "enable"},
			want: []string{"control", "body", "control"}},
		// Never focused: a pointer click on a platform that focuses no
		// button. The enable must not take focus the control never had.
		{Name: "never focused", Steps: []string{"disable", "enable"},
			want: []string{"body", "body"}},
		// The reader tabbed away while the request was out.
		{Name: "focus taken meanwhile", Steps: []string{"focus", "disable", "focus-other", "enable"},
			want: []string{"control", "body", "other", "other"}},
		// A redraw replaced the control: there is nothing to focus.
		{Name: "replaced meanwhile", Steps: []string{"focus", "disable", "replace", "enable"},
			want: []string{"control", "body", "body", "body"}},
		// A second disable of a control that is already disabled sees the
		// body and must not forget that the control had focus.
		{Name: "disabled twice", Steps: []string{"focus", "disable", "disable", "enable"},
			want: []string{"control", "body", "body", "control"}},
		// The focus is owed once per disable: a control the reader has since
		// left (the body, on purpose) is not pulled back to by a later request.
		{Name: "owed once", Steps: []string{"focus", "disable", "enable", "blur", "disable", "enable"},
			want: []string{"control", "body", "control", "body", "body", "body"}},
		// And a control that got focus back is owed it again when it is next
		// disabled, since it holds focus again.
		{Name: "owed again", Steps: []string{"focus", "disable", "enable", "disable", "enable"},
			want: []string{"control", "body", "control", "body", "control"}},
		// The reader moved while the request was out, and the focus then went
		// nowhere (a blur, or what held it taken out): the landing ended the
		// claim, so the enable takes nothing back.
		{Name: "moved, then nowhere", Steps: []string{"focus", "disable", "focus-other", "blur", "enable"},
			want: []string{"control", "body", "other", "body", "body"}},
		// Enabled before the browser's next frame, it never lost the focus:
		// the enable ends the hold (B1093), so a click on words and a later
		// settle of the control (a tray's sync) pull nothing back.
		{Name: "enabled before the frame, then left", Steps: []string{"focus", "disable!", "enable", "words", "settle"},
			want: []string{"control", "control", "control", "body", "body"}},
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "set_disabled.mjs")
	src := readFile(t, "static/app.js")
	owner := extractJSFunction(t, src, "setDisabled") + "\n" + extractJSFunction(t, src, "focusOwner") + "\n"
	if err := os.WriteFile(script, []byte(owner+setDisabledHarness), 0o600); err != nil {
		t.Fatal(err)
	}
	blob, err := json.Marshal(cases)
	if err != nil {
		t.Fatal(err)
	}
	casesPath := filepath.Join(dir, "cases.json")
	if err := os.WriteFile(casesPath, blob, 0o600); err != nil {
		t.Fatal(err)
	}
	raw, err := exec.Command(node, script, casesPath).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, raw)
	}
	var results []struct {
		Name     string   `json:"name"`
		Seen     []string `json:"seen"`
		Disabled bool     `json:"disabled"`
	}
	if err := json.Unmarshal(raw, &results); err != nil {
		t.Fatalf("the harness printed %q: %v", raw, err)
	}
	if len(results) != len(cases) {
		t.Fatalf("the harness ran %d cases for %d", len(results), len(cases))
	}
	for i, r := range results {
		c := cases[i]
		if strings.Join(r.Seen, ",") != strings.Join(c.want, ",") {
			t.Errorf("%s: focus after each of %v was %v, want %v", c.Name, c.Steps, r.Seen, c.want)
		}
		if r.Disabled {
			t.Errorf("%s: the control is still disabled after the last enable", c.Name)
		}
	}
}

// endedRequestHarness runs the SHIPPED initConsoleSessions (Devices' Sign out
// all other browsers, which enables its button only on a failure) and
// wireVariantsDirChange (the variants folder's dialog) over a page with an
// operator heading, each request held until the case answers it, a frame
// after each step as a browser's rendering step: a focus on a control
// disabled or hidden since goes to the body there, told by a focusout.
const endedRequestHarness = `
const els = {};
class El {
  constructor(id, parent) { this.id = id; this.attrs = {}; this.dataset = {}; this.children = []; this.parentNode = parent || null; this.listeners = {}; this.isDisabled = false; this.value = ""; this.textContent = ""; if (parent) parent.children.push(this); els[id] = this; }
  get disabled() { return this.isDisabled; }
  set disabled(v) { this.isDisabled = Boolean(v); }
  get isConnected() { return true; }
  getClientRects() { for (let x = this; x; x = x.parentNode) if (x.open === false) return []; return [{}]; }
  getAttribute(k) { return k in this.attrs ? this.attrs[k] : null; }
  hasAttribute(k) { return k in this.attrs; }
  setAttribute(k, v) { this.attrs[k] = String(v); }
  addEventListener(t, fn) { (this.listeners[t] ||= []).push(fn); }
  querySelector() { return els.h1; }
  focus() {
    if (this.isDisabled || !this.getClientRects().length || document.activeElement === this) return;
    document.activeElement = this;
    for (const fn of document.capturing.focusin || []) fn({ type: "focusin", target: this });
  }
  click() { return Promise.all((this.listeners.click || []).map((fn) => fn({ target: this }))); }
  showModal() { this.open = true; }
  close() { this.open = false; }
}
globalThis.document = {
  capturing: {},
  addEventListener(t, fn, capture) { if (capture === true) (this.capturing[t] ||= []).push(fn); },
  getElementById: (id) => els[id] || null,
  querySelector: (sel) => (sel === "main" ? els.main : sel === "dialog[open]" && els["variants-dir-dialog"].open ? els["variants-dir-dialog"] : null),
};
document.body = new El("body");
document.activeElement = document.body;
new El("h1", new El("main", document.body));
for (const id of ["sign-out-others", "console-sessions-count", "variants-change", "variants-status"]) new El(id, els.main);
const dialog = Object.assign(new El("variants-dir-dialog", document.body), { open: false });
for (const id of ["variants-dir-input", "variants-dir-default", "variants-dir-error", "variants-dir-save", "variants-dir-cancel"]) new El(id, dialog);
let pending = null;
let variantsDirState = null;
const API = { post: () => new Promise((ok, no) => { pending = { ok, no }; }) };
async function refreshVariantsDir() {}
const frames = [];
globalThis.requestAnimationFrame = (f) => frames.push(f);
const frame = async () => {
  const a = document.activeElement;
  if (a !== document.body && (a.isDisabled || !a.getClientRects().length)) {
    document.activeElement = document.body;
    for (const fn of document.capturing.focusout || []) fn({ type: "focusout", target: a, relatedTarget: null });
  }
  for (const f of frames.splice(0)) f(0);
  await new Promise((r) => setTimeout(r, 0));
};
initConsoleSessions();
wireVariantsDirChange();
const at = () => { const a = document.activeElement; return a === document.body ? "body" : a.id; };
const out = {};
for (const [name, button, open, then, answer] of [
  ["sign-out answered", "sign-out-others", false, null, "ok"], ["sign-out refused", "sign-out-others", false, null, "no"],
  ["dialog's Save refused", "variants-dir-save", true, null, "no"], ["dialog's Save refused, the reader on Cancel", "variants-dir-save", true, "variants-dir-cancel", "no"]]) {
  if (open) await els["variants-change"].click();
  els[button].isDisabled = false;
  els[button].focus();
  const seen = [at()];
  const done = els[button].click();
  await frame();
  seen.push(at());
  if (then) els[then].focus();
  if (answer === "ok") pending.ok({ ended: 1 }); else pending.no(new Error("refused"));
  await done;
  await frame();
  seen.push(at());
  out[name] = seen;
  dialog.open = false;
}
console.log(JSON.stringify(out));
`

// TestARequestsEndGivesTheFocusBackOrToThePage (B1093) runs the shipped Sign
// out all other browsers and the variants folder's dialog from their buttons
// focused, as the bar's harness runs its modules: a request answered that
// never enables its button again settles its end, the focus on the page's
// heading where it stayed on the body; one refused enables it, the focus back
// on it; and inside the open dialog Save refused takes the focus back, which
// a reader who moved on to Cancel meanwhile keeps.
func TestARequestsEndGivesTheFocusBackOrToThePage(t *testing.T) {
	node := barNode(t)
	src := readConsoleJS(t, "static/app.js")
	script := withReachedFunctions(t, endedRequestHarness, src, "initConsoleSessions", "wireVariantsDirChange")
	raw := runScriptUnderNode(t, node, script, nil)
	var got map[string][]string
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("the harness answered %s: %v", raw, err)
	}
	for name, want := range map[string]string{
		"sign-out answered": "sign-out-others,body,h1", "sign-out refused": "sign-out-others,body,sign-out-others",
		"dialog's Save refused":                       "variants-dir-save,body,variants-dir-save",
		"dialog's Save refused, the reader on Cancel": "variants-dir-save,body,variants-dir-cancel",
	} {
		if strings.Join(got[name], ",") != want {
			t.Errorf("%s: the focus before the press, while the request was out and after its end was %v, want %s", name, got[name], want)
		}
	}
}

// jobButtonHarness runs the SHIPPED wireJobButton (and setDisabled) under
// node, with the focus fixup rule in the DOM and the 4 s timer that
// re-enables the button under the harness's hand: the click's handler runs
// to its end, a frame moves the focus off the disabled button (told by a
// focusout, the owner's check a task after it), focus is read, the timer is
// fired, focus is read again. The timer always comes after a frame, so the
// Jobs page has no order where the enable beats the browser's.
const jobButtonHarness = `
class El {
  constructor(id) {
    this.id = id; this.isDisabled = false; this.isConnected = true; this.dataset = {};
    this.listeners = {}; this.text = ""; this.children = []; this.parentNode = null;
  }
  getClientRects() { return [{}]; }
  getAttribute() { return null; }
  get disabled() { return this.isDisabled; }
  set disabled(v) { this.isDisabled = Boolean(v); }
  get textContent() { return this.text; }
  set textContent(v) { this.text = String(v); }
  addEventListener(type, fn) { (this.listeners[type] ||= []).push(fn); }
  async click() { for (const fn of this.listeners.click || []) await fn(); }
  focus() {
    if (this.isDisabled || !this.isConnected || document.activeElement === this) return;
    document.activeElement = this;
    for (const fn of capturing.focusin || []) fn({ type: "focusin", target: this });
  }
}
const byId = new Map();
const capturing = {};
globalThis.document = { getElementById: (id) => byId.get(id) || null, querySelector: () => null,
  addEventListener: (t, fn, capture) => { if (capture === true) (capturing[t] ||= []).push(fn); } };
const frames = [];
globalThis.requestAnimationFrame = (f) => frames.push(f);
document.body = new El("body");
document.activeElement = document.body;
focusOwner();
const timers = [];
globalThis.setTimeout = (fn) => { timers.push(fn); return timers.length; };
const frame = () => {
  const a = document.activeElement;
  if (a !== document.body && a.isDisabled) {
    document.activeElement = document.body;
    for (const fn of capturing.focusout || []) fn({ type: "focusout", target: a, relatedTarget: null });
  }
  const queued = timers.length;
  for (const f of frames.splice(0)) f(0);
  for (const fn of timers.splice(queued)) fn();
};
console.warn = () => {};
const cases = JSON.parse(await (await import("node:fs/promises")).readFile(process.argv[2], "utf8"));
const out = [];
for (const c of cases) {
  const btn = new El("jobs-scan-now"), other = new El("other");
  btn.text = "Scan now";
  byId.set("jobs-scan-now", btn);
  document.activeElement = document.body;
  timers.length = 0;
  wireJobButton("jobs-scan-now", async () => { if (c.fails) throw new Error("boom"); return "started"; }, "Done");
  if (c.focus) btn.focus();
  await btn.click();
  frame();
  const at = () => document.activeElement === btn ? "button" : document.activeElement === other ? "other" : document.activeElement === document.body ? "body" : "?";
  const during = { focus: at(), disabled: btn.disabled, text: btn.textContent };
  if (c.moveTo === "other") other.focus();
  for (const fn of timers.splice(0)) fn();
  out.push({ name: c.name, during, after: { focus: at(), disabled: btn.disabled, text: btn.textContent } });
}
console.log(JSON.stringify(out));
`

// TestAJobButtonGivesFocusBackAfterItsRequest runs the shipped
// wireJobButton under node and pins where focus is once the button is
// enabled again.
//
// wireJobButton is the one function behind the Jobs page's Scan now,
// Analyze now, Sweep now, Snapshot now, Regenerate and Check buttons, and
// the button re-enables four seconds after its request ends, so a keyboard
// user pressing Enter on it was left on the body (seen in a browser, Chrome
// 152, on "Scan now"). Now the button takes focus back when it is enabled,
// after a request that answered and after one that failed, unless the
// reader moved on meanwhile, and never for a button that had none.
func TestAJobButtonGivesFocusBackAfterItsRequest(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; this test executes the shipped console source")
	}
	type jobButtonCase struct {
		Name   string `json:"name"`
		Focus  bool   `json:"focus"`
		Fails  bool   `json:"fails"`
		MoveTo string `json:"moveTo,omitempty"`
		want   string // where focus is once the timer has enabled the button
	}
	cases := []jobButtonCase{
		{Name: "answered", Focus: true, want: "button"},
		{Name: "failed", Focus: true, Fails: true, want: "button"},
		{Name: "focus taken meanwhile", Focus: true, MoveTo: "other", want: "other"},
		{Name: "never focused", want: "body"},
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "job_button.mjs")
	src := readFile(t, "static/app.js")
	body := extractJSFunction(t, src, "setDisabled") + "\n" + extractJSFunction(t, src, "focusOwner") + "\n" + extractJSFunction(t, src, "wireJobButton") + "\n" + jobButtonHarness
	if err := os.WriteFile(script, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	blob, err := json.Marshal(cases)
	if err != nil {
		t.Fatal(err)
	}
	casesPath := filepath.Join(dir, "cases.json")
	if err := os.WriteFile(casesPath, blob, 0o600); err != nil {
		t.Fatal(err)
	}
	raw, err := exec.Command(node, script, casesPath).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, raw)
	}
	type snapshot struct {
		Focus    string `json:"focus"`
		Disabled bool   `json:"disabled"`
		Text     string `json:"text"`
	}
	var results []struct {
		Name   string   `json:"name"`
		During snapshot `json:"during"`
		After  snapshot `json:"after"`
	}
	if err := json.Unmarshal(raw, &results); err != nil {
		t.Fatalf("the harness printed %q: %v", raw, err)
	}
	if len(results) != len(cases) {
		t.Fatalf("the harness ran %d cases for %d", len(results), len(cases))
	}
	for i, r := range results {
		c := cases[i]
		if !r.During.Disabled || r.During.Focus == "button" {
			t.Fatalf("%s: with the request over the button is disabled=%v with focus on %q; the harness "+
				"is not modelling a disabled button losing focus", c.Name, r.During.Disabled, r.During.Focus)
		}
		if r.After.Disabled || r.After.Text != "Scan now" {
			t.Errorf("%s: after the timer the button is disabled=%v and reads %q, want it enabled and "+
				"restored", c.Name, r.After.Disabled, r.After.Text)
		}
		if r.After.Focus != c.want {
			t.Errorf("%s: focus is on %q once the button is enabled again, want %q", c.Name, r.After.Focus, c.want)
		}
	}
}

// handshakeHarness runs app.js's own publication of setDisabled and the
// player's ui.js wrapper against each other: the wrapper is called the way a
// player control calls it, on a control that has focus, and must reach the
// shipped helper; then with nothing published, where it must still disable.
const handshakeHarness = `
globalThis.window = {};
globalThis.document = { activeElement: null, body: { name: "body" }, addEventListener() {}, querySelector: () => null };
` + "%s" + `
const { setDisabled: fromThePlayer, focusOwner: ownerOfThePlayer } = await import(process.argv[2]);
let refocused = false;
const control = { dataset: {}, disabled: false, isConnected: true, getClientRects: () => [{}], focus() { refocused = true; } };
document.activeElement = control;
fromThePlayer(control, true);
const owner = ownerOfThePlayer() === window.BridgeControls.focus && ownerOfThePlayer().held() === control;
document.activeElement = document.body;
fromThePlayer(control, false);
const shared = { owner, refocused, disabledAfterEnable: control.disabled };
window.BridgeControls = undefined;
const plain = { dataset: {}, disabled: false };
fromThePlayer(plain, true);
console.log(JSON.stringify({ shared, plainDisabled: plain.disabled }));
`

// TestThePlayerReachesSetDisabledThroughTheWindowHandshake runs app.js's
// publication of setDisabled and the player's ui.js wrapper against each
// other under node.
//
// The player's modules cannot import app.js, so every one of their controls
// gives focus back only if app.js publishes the helper on window and ui.js
// reads it from there: a harness that installs the handshake itself (the
// panel's does) passes with either half missing. Here the publication is the
// statement app.js ships, cut out of it, and the wrapper is ui.js's own. A
// page without app.js still disables its controls, and only loses the focus.
func TestThePlayerReachesSetDisabledThroughTheWindowHandshake(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; this test executes the shipped console source")
	}
	src := readFile(t, "static/app.js")
	publication := regexp.MustCompile(`window\.BridgeControls = \{[^}]*\};`).FindString(src)
	if publication == "" {
		t.Fatal("app.js does not publish window.BridgeControls, so no player control can give focus back")
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "handshake.mjs")
	body := fmt.Sprintf(handshakeHarness, extractJSFunction(t, src, "setDisabled")+"\n"+extractJSFunction(t, src, "focusOwner")+"\n"+publication)
	if err := os.WriteFile(script, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	module, err := filepath.Abs(filepath.Join("static", "player", "ui.js"))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := exec.Command(node, script, fileURL(module)).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, raw)
	}
	var out struct {
		Shared struct {
			Owner               bool `json:"owner"`
			Refocused           bool `json:"refocused"`
			DisabledAfterEnable bool `json:"disabledAfterEnable"`
		} `json:"shared"`
		PlainDisabled bool `json:"plainDisabled"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("the harness printed %q: %v", raw, err)
	}
	if !out.Shared.Owner || !out.Shared.Refocused || out.Shared.DisabledAfterEnable {
		t.Errorf("a player control disabled and enabled through ui.js: held by the owner ui.js reaches=%v, given back=%v, still "+
			"disabled=%v; want the shipped helper's behaviour (held, given back, enabled)",
			out.Shared.Owner, out.Shared.Refocused, out.Shared.DisabledAfterEnable)
	}
	if !out.PlainDisabled {
		t.Errorf("with nothing published, ui.js's setDisabled left the control enabled: the fallback is a plain assignment")
	}
}

// jsFunctionStartRe is where a top-level function of the console's scripts
// starts: its name is what points a reader at a site.
var jsFunctionStartRe = regexp.MustCompile(`(?m)^(?:export\s+)?(?:async\s+)?function\s+([A-Za-z0-9_$]+)`)

// enclosingJSFunction names the top-level function a position falls in, given
// the source up to it: the last function that started before it.
func enclosingJSFunction(before string) string {
	all := jsFunctionStartRe.FindAllStringSubmatch(before, -1)
	if len(all) == 0 {
		return "no function"
	}
	return all[len(all)-1][1] + "()"
}

// consoleScripts are the console's own scripts: app.js, and the player's
// modules beside it, whose controls reach the same helper through ui.js.
func consoleScripts(t *testing.T) map[string]string {
	t.Helper()
	files := map[string]string{"static/app.js": readFile(t, "static/app.js")}
	entries, err := os.ReadDir("static/player")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".js") || isEditorDetritus(e.Name()) {
			continue
		}
		files["static/player/"+e.Name()] = readFile(t, "static/player/"+e.Name())
	}
	return files
}

// disabledLiteralRe is a control disabled or enabled by a literal: the
// assignment that loses focus, in every shape the scripts write it (a
// statement, an arrow's body, a comma expression).
var disabledLiteralRe = regexp.MustCompile(`\.disabled\s*=\s*(?:true|false)\b`)

// disabledAttributeRe is the same act through the attribute.
var disabledAttributeRe = regexp.MustCompile(`(?:setAttribute|removeAttribute|toggleAttribute)\(\s*["']disabled["']`)

// TestNoConsoleControlDisablesItselfOutsideSetDisabled sweeps the console's
// scripts for a control that disables or enables itself by any route but
// setDisabled.
//
// Thirty-odd controls did, and every one left a keyboard user on the body
// (backlog B68): the sweep exists because the fix that closed the first of
// them (the tray's switch) was a private copy of the rule, and the next
// control written was not going to know it. So a literal `.disabled = true`
// or `= false`, and the attribute forms, are refused outside the helper
// itself: app.js's setDisabled holds the only two. ui.js's forwarding
// wrapper assigns a variable, which a control that is only ever passed
// through it never reads as a literal. A value computed from state
// (`gen.disabled = !actionable`) is not a request in flight and is not
// the sweep's subject.
//
// The scan reads the scripts with their comments stripped, since this
// repo's commentary names the very assignment it explains.
func TestNoConsoleControlDisablesItselfOutsideSetDisabled(t *testing.T) {
	files := consoleScripts(t)
	if len(files) < 8 {
		t.Fatalf("the sweep read %d scripts, want app.js and the player's modules", len(files))
	}
	helperBodies := 0
	for name, raw := range files {
		src := stripJSComments(raw)
		if name == "static/app.js" {
			body := extractJSFunction(t, src, "setDisabled")
			if n := len(disabledLiteralRe.FindAllString(body, -1)); n != 2 {
				t.Fatalf("setDisabled holds %d literal assignments, want its 2: the sweep would pass "+
					"vacuously if it could not see the helper's own", n)
			}
			helperBodies++
			src = strings.Replace(src, body, "", 1)
		}
		for _, re := range []*regexp.Regexp{disabledLiteralRe, disabledAttributeRe} {
			for _, loc := range re.FindAllStringIndex(src, -1) {
				t.Errorf("%s, in %s: %q disables or enables a control without setDisabled, so a focused "+
					"control loses focus and never gets it back", name, enclosingJSFunction(src[:loc[0]]),
					strings.TrimSpace(src[max(0, loc[0]-40):min(len(src), loc[1]+10)]))
			}
		}
	}
	if helperBodies != 1 {
		t.Fatalf("the sweep found the helper in %d scripts, want app.js's alone", helperBodies)
	}
}
