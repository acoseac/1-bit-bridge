package admin

import (
	"encoding/json"
	"regexp"
	"testing"
)

// The pairing dialog's result step, which a pairing and a rotation share: a
// new token is shown there once, whole, under the heading of the write that
// made it, and one such write is out at a time on the whole page (backlog
// B1101).

// pairTokenHarness is the console the cases press: pages of plain objects,
// with the dialog as layout.html renders it, a bridge that answers a token's
// write when the case says so, and what the person was asked and told. It runs
// the shipped page functions; a case's steps follow it.
const pairTokenHarness = `
const { mint, rotation, heading, checklist } = JSON.parse(await (await import("node:fs/promises")).readFile(process.argv[2], "utf8"));
const sent = [], asked = [], said = [], held = [], wrong = [];
let page, reloads = 0, agrees = true;
const settle = () => new Promise((resolve) => setTimeout(resolve, 0));

// check wants a text a RegExp matches, a list entry by entry, or an equal value.
const same = (got, want) => want instanceof RegExp ? want.test(got)
  : Array.isArray(want) ? got.length === want.length && want.every((w, i) => same(got[i], w))
  : JSON.stringify(got) === JSON.stringify(want);
const words = (v) => Array.isArray(v) ? "[" + v.map(words).join(", ") + "]" : v instanceof RegExp ? String(v) : JSON.stringify(v);
const check = (what, got, want) => { if (!same(got, want)) wrong.push(what + ": got " + words(got) + ", want " + words(want)); };

const el = (more) => {
  const heard = {};
  return {
    dataset: {}, kids: [], hidden: false, textContent: "", value: "",
    addEventListener: (type, fn) => { (heard[type] ||= []).push(fn); },
    append(...kids) { this.kids.push(...kids); },
    appendChild(kid) { this.kids.push(kid); },
    replaceChildren() { this.kids = []; },
    fire(type) {
      const e = { prevented: false, preventDefault() { e.prevented = true; } };
      for (const fn of heard[type] || []) fn(e);
      return e.prevented;
    },
    ...more,
  };
};

// dialog is closed at its first step. Like a browser's, its showModal throws
// on a dialog that is open, or whose page has gone.
const dialog = () => {
  const h2 = el({ textContent: heading }), url = el({ value: mint.url, defaultValue: mint.url });
  const cancel = el(), done = el();
  return {
    h2, "pair-step-form": el(), "pair-qr-img": el(), "pair-url": el(), "pair-token": el(), "pair-fp": el(),
    "pair-alternates": el(), "pair-alternates-block": el({ hidden: true }),
    "pair-step-result": el({ hidden: true, querySelector: (sel) => (sel === "h2" ? h2 : null) }),
    "pair-form": el({ name: el(), url, reset() { this.name.value = ""; }, querySelector: () => url }),
    "pair-modal": el({
      open: false, cancel, done,
      querySelector: (sel) => (sel === "#pair-step-result h2" ? h2 : null),
      querySelectorAll: (sel) => (sel === "[data-close]" ? [cancel, done] : []),
      showModal() {
        if (this.open || page.ids["pair-modal"] !== this) throw new Error("InvalidStateError");
        this.open = true;
      },
      close() { this.open = false; this.fire("close"); },
    }),
  };
};

// The pages, wired as dispatchPageInit wires them: two with the dialog, one without.
const row = (id, name) => el({ closest: () => ({ dataset: { id, name } }) });
const devices = () => {
  page = { ids: { ...dialog(), "pair-open": el() }, rotate: [row(rotation.id, rotation.name), row("other", "Car")] };
  initDevices();
};
const dashboard = () => {
  page = { ids: { ...dialog(), "player-checklist-panel": el(), "player-checklist": el() }, rotate: [] };
  initStats();
  return settle();
};
const anotherPage = () => { page = { ids: {}, rotate: [] }; };
// The dashboard's other panels, and a page one of initStats' comments names.
function initCamelotWheel() {}
function loadEnrichMisses() {}
function applyEnrichment() {}
function retryAnswerText() {}
function initSettings() {}

globalThis.document = {
  body: { dataset: { socket: "loopback" } },
  getElementById: (id) => page.ids[id] || null,
  querySelectorAll: (sel) => (sel === ".rotate-token" ? page.rotate : []),
  createElement: () => el(),
};
globalThis.window = { location: { reload: () => { reloads++; } } };
globalThis.confirm = (ask) => asked.push(ask) > 0 && agrees;
globalThis.alert = (line) => { said.push(line); };
globalThis.prompt = () => null;
globalThis.fetch = (path) => {
  if (path === "/api/output/checklist") return Promise.resolve({ ok: true, status: 200, json: async () => checklist });
  sent.push(path);
  return new Promise((resolve) => held.push(resolve));
};

// What a person does, and the bridge's answer to the oldest write out.
const rotate = (at = 0) => page.rotate[at].fire("click");
const pairManually = () => page.ids["pair-open"].fire("click");
const generate = () => {
  page.ids["pair-form"].name.value = mint.name;
  check("Generate keeps the browser from sending the form", page.ids["pair-form"].fire("submit"), true);
};
const press = (button) => page.ids["pair-modal"][button].fire("click");
const pressEscape = () => page.ids["pair-modal"].close();
const phoneLine = () => {
  const find = (e) => (e.textContent === "Show pairing QR" ? e : (e.kids || []).map(find).find(Boolean));
  find(page.ids["player-checklist"]).fire("click");
};
const answer = (status, body) => {
  held.shift()?.({ ok: status < 300, status, json: async () => body });
  return settle();
};

// shown is the token the page's dialog shows, null while it shows none; whole
// is all of an answer under its heading; look is every mark on a dialog.
const shown = () => {
  const at = page.ids;
  if (!at["pair-modal"].open || !at["pair-step-form"].hidden || at["pair-step-result"].hidden) return null;
  const others = at["pair-alternates-block"].hidden ? [] : at["pair-alternates"].kids.map((li) => li.kids[0].textContent);
  return { heading: at.h2.textContent, token: at["pair-token"].textContent, url: at["pair-url"].textContent,
    fingerprint: at["pair-fp"].textContent, qr: at["pair-qr-img"].src, others };
};
const whole = (r, over) => ({ heading: over, token: r.rawToken, url: r.url, fingerprint: r.fingerprint, qr: r.qrDataURL, others: r.alternates.slice(1) });
const look = (ids) => Object.entries(ids).map(([id, e]) => [id, e.textContent, e.src, e.hidden, e.open, e.kids.length].join(" "));
const ROTATED = "Token rotated — re-scan on the device";
const BUSY = /has not answered yet.*wait/;
`

// pairTokenEnd ends every case: no alert carries a token, and what was not as
// the case wants it is printed.
const pairTokenEnd = `
check("the alerts that carry a token", said.filter((line) => line.includes(mint.rawToken) || line.includes(rotation.rawToken)), []);
console.log(JSON.stringify(wrong));
`

// pairTokenCases are what a person does at the console, step by step.
var pairTokenCases = []struct{ name, steps string }{
	// The pairing's answer finds its dialog open, which showModal would refuse.
	{"a pairing after a rotation", `
devices(); rotate();
await answer(200, rotation);
check("the rotation's token", shown(), whole(rotation, ROTATED));
pressEscape(); pairManually(); generate();
await answer(201, mint);
check("the pairing's token", shown(), whole(mint, heading));
check("what the page says", said, []);
`},
	{"a rotation out", `
devices(); rotate();
const before = look(page.ids);
pairManually(); generate(); rotate(1);
check("the requests", sent, ["/api/tokens/" + rotation.id + "/rotate"]);
check("the questions asked", asked.length, 1);
check("what the page says", said, [BUSY, BUSY, BUSY]);
check("the page", look(page.ids), before);
await answer(200, rotation);
check("the rotation's token", shown(), whole(rotation, ROTATED));
`},
	// The second Generate is a double press, the dialog still open.
	{"a pairing out", `
devices(); pairManually(); generate(); generate(); pressEscape(); rotate();
check("the questions asked", asked.length, 0);
check("the requests", sent, ["/api/tokens"]);
check("what the page says", said, [BUSY, BUSY]);
await answer(201, mint);
check("the pairing's token", shown(), whole(mint, heading));
`},
	{"the dialog closed before the answer", `
devices(); pairManually(); generate(); press("cancel");
check("the dialog is open after Cancel", page.ids["pair-modal"].open, false);
await answer(201, mint);
check("the pairing's token", shown(), whole(mint, heading));
`},
	// A question declined and a form without a name send nothing, so they hold
	// no later write up either.
	{"each write fails", `
devices(); agrees = false; rotate(); agrees = true;
pairManually(); page.ids["pair-form"].fire("submit"); generate();
await answer(500, { error: "mint", message: "no device token was made" });
pressEscape(); rotate();
await answer(404, { error: "unknown-token", message: rotation.id });
check("what the page says", said, ["Pair failed: no device token was made", "Rotate failed: " + rotation.id]);
rotate();
check("the requests", sent.length, 3);
`},
	{"the page replaced by the dashboard", `
devices(); rotate();
const old = page.ids, before = look(old);
await dashboard();
phoneLine();
check("what the page says", said, [BUSY]);
check("the dialog is open while the rotation is out", page.ids["pair-modal"].open, false);
await answer(200, rotation);
check("the rotation's token", shown(), whole(rotation, ROTATED));
check("the dialog of the page that went", look(old), before);
`},
	{"the page replaced by one without the dialog", `
for (const socket of ["loopback", "lan"]) {
  document.body.dataset.socket = socket;
  devices(); rotate(); anotherPage();
  await answer(200, rotation);
  devices(); pairManually(); generate(); anotherPage();
  await answer(201, mint);
}
const lost = (r, where) => new RegExp(r.name + ".*" + r.id + ".*could not be shown.*otat.*" + where + ".*gives a new one");
const lan = "from the bridge.s own machine, or over an SSH tunnel";
check("what the page says", said, [lost(rotation, "Devices page"), lost(mint, "Devices page"), lost(rotation, lan), lost(mint, lan)]);
check("the LAN page's lines that send the person to a page", said.slice(2).filter((line) => line.includes("page")), []);
`},
	{"closing the dialog", `
devices(); pairManually(); generate();
await answer(201, mint);
pressEscape();
check("the reloads after Escape", reloads, 0);
pairManually(); generate();
await answer(201, mint);
press("done");
check("the reloads after Done", reloads, 1);
pairManually(); generate(); press("cancel");
check("the reloads after a Cancel before the answer", reloads, 1);
`},
}

// pairTokenMark is app.js's statement of the mark that a write is out.
var pairTokenMark = regexp.MustCompile(`(?m)^let pairTokenOut = .*$`)

// pairResultHeading is the heading layout.html renders over a new token.
var pairResultHeading = regexp.MustCompile(`<section id="pair-step-result" hidden>\s*<h2>([^<]+)</h2>`)

// pairTokenScript is pairTokenHarness with the functions of app.js its pages
// run.
func pairTokenScript(t *testing.T, src string) string {
	t.Helper()
	harness := extractJSConst(t, src, "API") + pairTokenMark.FindString(src) + "\n" + pairTokenHarness
	script := withReachedFunctions(t, harness, src, "initDevices", "initStats", "showPairToken", "pairTokenBusy", "errorFromResponse")
	requireCarried(t, harness, script[len(harness):], src)
	return script
}

// TestOneTokenAtATimeEachUnderItsOwnHeading runs the shipped Devices page and
// dashboard under node over pairTokenCases, one process each, since the mark
// that a write is out outlives a page. The answers are the handlers' own
// pairResult, a different value in every field, and the pairing's heading is
// the one layout.html renders.
func TestOneTokenAtATimeEachUnderItsOwnHeading(t *testing.T) {
	src := readConsoleJS(t, "static/app.js")
	heading := pairResultHeading.FindStringSubmatch(readFile(t, "templates/layout.html"))
	if heading == nil {
		t.Fatal("layout.html renders no heading over a new token")
	}
	input := map[string]any{
		"heading": heading[1],
		"mint": pairResult{RawToken: "raw-of-the-pairing", ID: "5a1e", Name: "Kitchen iPad", Fingerprint: "AA:11",
			URL: "https://bridge.local:7788", Alternates: []string{"https://bridge.local:7788", "https://192.0.2.10:7788"},
			QRDataURL: "data:image/png;base64,cGFpcmluZw=="},
		"rotation": pairResult{RawToken: "raw-of-the-rotation", ID: "c0de", Name: "Old iPhone", Fingerprint: "BB:22",
			URL: "https://192.0.2.20:7788", Alternates: []string{"https://192.0.2.20:7788", "https://nas.local:7788", "https://192.0.2.21:7788"},
			QRDataURL: "data:image/png;base64,cm90YXRpb24="},
		"checklist": outputChecklistResponse{Active: true, Lines: []OutputCheckLine{{Key: "phone", Title: "Phone", Status: "warn"}}},
	}
	script := pairTokenScript(t, src)
	node := barNode(t)
	for _, c := range pairTokenCases {
		t.Run(c.name, func(t *testing.T) {
			raw := runScriptUnderNode(t, node, script+c.steps+pairTokenEnd, input)
			var wrong []string
			if err := json.Unmarshal(raw, &wrong); err != nil {
				t.Fatalf("node answered %s: %v", raw, err)
			}
			for _, line := range wrong {
				t.Error(line)
			}
		})
	}
}
