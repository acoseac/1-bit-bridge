// The console's page "1-bit Cloud" under node (backlog B2023): app.js and cloud.js as the
// bridge serves them, whole, in a tab of their own (console_tab.mjs), over a bridge whose
// answers a scenario scripts. cloud_page_node_test.go runs one scenario for each of its
// tests, by the test's name, and fails it on any check that failed or on too few of them.
// It gives the pages, the scripts and the shapes of the answers, which it reads off the Go
// types: an answer that the bridge could not give fails the test too.
//
//   node cloud_harness.mjs <not used here> <scenario> <input file>
//
// The bridge's words are made up here, so that whatever the page shows of them it can only
// have from the answer. Every race is made by holding a request, never by a timer.

import { getEventListeners } from "node:events";
import { readFileSync } from "node:fs";
import { Clock, Tab, faults, rendered, seen, tree } from "./console_tab.mjs";

const [, , , scenario, inputFile] = process.argv;
const input = JSON.parse(readFileSync(inputFile, "utf8"));

const R = { pass: [], fail: [] };
const check = (name, ok, detail) => {
  if (ok) R.pass.push(name);
  else R.fail.push({ name, detail: detail === undefined ? "" : JSON.stringify(detail) });
};
const same = (name, got, want) => check(name, JSON.stringify(got) === JSON.stringify(want), { got, want });
const turn = () => new Promise((go) => setImmediate(go));

// ---- what the page calls things ----

const SEE = "See what would be copied"; // the button under the choice
const WHY = "This shows what would be copied, and whether there is room. No music is sent yet. " +
  "To find out what is there already, this bridge tells your library the files' names and sizes.";
const HEADING = "What would be copied"; // above what came of it
const CHOOSE = "Choose again";

// The code and the routes call that a plan, which says nothing to somebody who copies music.
// So no text of the page does, whatever a scenario has it draw: read takes up every one that
// stands there, hidden ones and what only a screen reader gets too, and the run ends with a
// look at them all. What something is called is not the page's own: a name stands in a bdi,
// but for the library's, and a folder's in quotes in a sentence of the bridge's.
const OURS = /\bplans?\b/i;
const texts = new Set();
const called = new Set(); // the library, and such a folder
function read(el) {
  if (el.localName === "bdi") return;
  for (const what of ["aria-label", "aria-valuetext", "title", "placeholder", "alt"]) if (el.hasAttribute(what)) texts.add(el.getAttribute(what));
  for (const node of el.childNodes) {
    if (node.childNodes) read(node);
    else texts.add(node.data);
  }
}
const saysPlan = (text) => !called.has(text) && OURS.test([...called].reduce((rest, name) => rest.replaceAll(JSON.stringify(name), ""), text));

// ---- what the bridge says ----

const T0 = Date.parse("2027-01-02T10:00:00Z");
const SECOND = 1_000;
const MINUTE = 60 * SECOND;
const when = (ms) => new Date(T0 + ms).toISOString();
const spelled = (at) => new Date(at).toLocaleString();

const sign = (state, more = {}) => ({ state, message: `The bridge on «${state}».`, next: `The bridge after «${state}».`, ...more });
const CODE = "N4KB-XYTX";
const coded = (more = {}) => sign("waiting", { code: CODE, codeExpiresAt: when(14 * MINUTE), ...more });
const inside = (more = {}) => sign("signed-in", { libraryName: "Attic", libraryURL: "https://library.example", next: undefined, ...more });

const choice = (kind = "sources", names = ["Music"]) => ({ kind, names, message: `The bridge on a choice of ${kind}.` });
const listed = (ids, some, member) => ids.map((id) => ({ [member]: id, count: 0, bytes: 0, message: `The bridge on ${id}:`, ...some[id] }));
const plan = (state, id, more = {}) => ({
  state, message: `The bridge on a look that is «${state}».`, next: `The bridge after a look that is «${state}».`,
  ...(id ? { id, madeAt: when(0), choice: choice() } : {}), ...more,
});
const making = (id, files = 120, asked = 100, more = {}) =>
  plan("making", id, { progress: { files, asked, message: `The bridge has found ${files} and heard of ${asked}.` }, ...more });
const SEND = { "to-send": { count: 312, bytes: 9_000_000_000 } };
const room = (more = {}) => ({ availableBytes: 50_000_000_000, neededBytes: 9_000_000_000, message: "The bridge on the room.", ...more });
const ready = (id, groups = SEND, more = {}) =>
  plan("ready", id, { next: undefined, complete: true, groups: listed(input.groups, groups, "group"), room: room(), ...more });

const counted = (count, bytes, what) => ({ count, bytes, message: `The bridge on ${what}:` });
const copy = (state, id, outcomes = {}, left = [312, 9_000_000_000], more = {}) => ({
  state, message: `The bridge on a copy that is «${state}».`, next: `The bridge after a copy that is «${state}».`,
  ...(id ? {
    planId: id, madeAt: when(0), choice: choice(), startedAt: when(0), movedAt: when(0),
    outcomes: listed(input.outcomes, outcomes, "outcome"), left: counted(...left, "what is left"), notPartOfIt: counted(0, 0, "what is not part of it"),
  } : {}), ...more,
});
const over = (state, id, outcomes, left = [0, 0], more = {}) => copy(state, id, outcomes, left, { endedAt: when(20 * MINUTE), ...more });

const NONE = { plan: plan("none"), copy: copy("none") };

const file = (n, more = {}) => ({ path: `Album/${String(n).padStart(6, "0")}.flac`, source: "Music", bytes: 1_000_000 + n, ...more });
const files = (from, to, more) => Array.from({ length: to - from }, (_, i) => file(from + i, more));

const album = (n, more = {}) => ({
  id: n.toString(16).padStart(16, "0"), title: `Album ${n}`, albumArtist: `Artist ${n % 7}`, artistId: "a", year: 1990 + (n % 30),
  trackCount: 10, quality: "lossless", ...more,
});
const playlist = (n, more = {}) => ({ id: `list-${n}`, name: `Playlist ${n}`, count: n, ...more });

// fits holds an answer against the Go type that the bridge answers with: nothing in it that
// the type does not have, nothing of another kind, and nothing missing that is always there.
function fits(value, shape, where) {
  const wrong = (what) => { faults.push(`the answer of this scenario is none of the bridge's: ${where} ${what}`); };
  const members = input.shapes[shape];
  if (Array.isArray(shape)) {
    if (value !== null && !Array.isArray(value)) wrong("is no list");
    else value?.forEach((v, i) => fits(v, shape[0], `${where}[${i}]`));
  } else if (!members) {
    const ok = shape === "time" ? typeof value === "string" && !Number.isNaN(Date.parse(value)) : typeof value === shape;
    if (!ok) wrong(`is ${JSON.stringify(value)}, no ${shape}`);
  } else {
    for (const key of Object.keys(value)) if (!(key in members)) wrong(`has no ${key}`);
    for (const [key, { optional, of }] of Object.entries(members)) {
      if (value[key] !== undefined) fits(value[key], of, `${where}.${key}`);
      else if (!optional) wrong(`always has ${key}`);
    }
  }
}

// ---- the bridge ----

const LOST = Symbol("the connection was lost");
const ROOT = "/api/cloud-copy/";
const SHAPES = {
  status: "cloudcopy.Status", "sign-in": "cloudcopy.Status", "sign-out": "cloudcopy.Status", stands: "cloudcopy.Status",
  plan: "cloudcopy.PlanStatus", "plan/cancel": "cloudcopy.PlanStatus", "plan/files": "cloudcopy.PlanPage",
  copy: "cloudcopy.CopyStatus", "copy/pause": "cloudcopy.CopyStatus", "copy/resume": "cloudcopy.CopyStatus", "copy/cancel": "cloudcopy.CopyStatus",
  "copy/files": "cloudcopy.CopyPage",
};
const refuse = (status, error, message = `the bridge on ${error}`) => ({ refusal: status, error, message });

class World {
  clock = new Clock(T0);
  tabs = [];
  log = []; // every request, in the order in which it came
  on = {}; // what a request is answered: "POST sign-in", "GET plan/files"
  holds = [];
  busy = 0;
  away = false; // nothing answers
  albums = [];
  playlists = [];

  // A world begins with what says has of sign, plan and copy.
  constructor(says = {}) {
    Object.assign(this, { sign: sign("signed-out"), ...NONE, ...says });
    World.made = true;
  }

  // open is a tab at url. Where had is one, it is that one, whose browser loads the page anew.
  async open(url = "/cloud", page = "one", had = null) {
    const tab = new Tab({ clock: this.clock, net: (r) => this.net(r), url, html: input.pages[page].html, sources: input.scripts, session: had?.context.sessionStorage });
    this.tabs.push(tab);
    await this.settle();
    return tab;
  }

  // settle lets everything happen that waits for no clock and for no held answer.
  async settle() {
    for (let calm = 0; calm < 3;) {
      await turn();
      for (const tab of this.tabs) if (!tab.closed) tab.render();
      calm = this.busy ? 0 : calm + 1;
    }
    for (const tab of this.tabs) {
      const page = !tab.closed && tab.document.querySelector(".page-cloud");
      if (page) read(page);
      for (const text of [...tab.spoken, ...tab.asked]) texts.add(text);
    }
  }
  pass(ms) { return this.clock.move(ms, () => this.settle()); }

  // hold keeps the answer to the next request of its kind back until go: it is what the
  // bridge said when it was asked.
  hold(what) {
    const [method, route] = what.split(" ");
    const held = { method, path: route.startsWith("/") ? route : ROOT + route };
    held.gate = new Promise((open) => { held.go = async () => { open(); await this.settle(); }; });
    this.holds.push(held);
    return held;
  }

  async net(request) {
    this.log.push(request);
    const answer = this.answer(request);
    const held = this.holds.find((h) => h.method === request.method && h.path === request.path);
    if (held) {
      this.holds.splice(this.holds.indexOf(held), 1);
      held.request = request;
      await held.gate;
    }
    this.busy++;
    await turn();
    this.busy--;
    if (answer === LOST) throw new TypeError("fetch failed");
    return answer;
  }

  answer(request) {
    const { method, path, query, headers } = request;
    if (this.away) return LOST;
    if (headers["x-bridge-partial"]) return { status: 200, ...input.fragments[path] };
    const route = path.startsWith(ROOT) ? path.slice(ROOT.length) : path;
    const key = `${method} ${route}`;
    let body;
    let shape = SHAPES[route];
    if (this.on[key]) body = this.on[key](request);
    else if (["GET status", "POST stands"].includes(key)) body = this.sign; // the permission stands, unless a scenario ends it
    else if (method === "GET" && ["plan", "copy"].includes(route)) body = this[route];
    else if (key in ELSEWHERE) return { status: 200, text: ELSEWHERE[key] };
    else if (method === "GET" && path.startsWith("/api/player/")) [body, shape] = this.catalog(path.slice("/api/player/".length), query);
    else {
      faults.push(`nobody expected ${key}`);
      return LOST;
    }
    if (body === LOST || typeof body.status === "number") return body; // lost, or whole as it is
    if (body.refusal) return { status: body.refusal, text: JSON.stringify({ error: body.error, message: body.message }) };
    const text = JSON.stringify(body);
    fits(JSON.parse(text), shape, route);
    for (const name of [body.libraryName, body.folder]) if (name) called.add(name);
    return { status: method === "POST" ? 202 : 200, text };
  }

  // catalog answers as the routes of the albums and the playlists do.
  catalog(path, query) {
    const [kind, id] = path.split("/");
    const snapshotAt = "2027-01-02T09:00:00Z";
    if (id) {
      const found = this[kind].find((one) => one.id === id);
      if (!found) return [refuse(404, "not_found", `no such ${kind.slice(0, -1)}`)];
      return kind === "albums" ? [{ album: found, tracks: [], atlasEnabled: false, snapshotAt }, "admin.playerAlbumDetailResponse"]
        : [{ collection: found, tracks: [], snapshotAt }, "admin.playerCollectionDetailResponse"];
    }
    const q = (query.get("q") ?? "").trim().toLowerCase();
    const found = this[kind].filter((one) => [one.title, one.albumArtist, one.name].some((text) => text?.toLowerCase().includes(q)));
    if (kind === "playlists") return [{ collections: found, snapshotAt }, "admin.playerCollectionsResponse"];
    const offset = Number(query.get("offset") ?? 0);
    const limit = Number(query.get("limit") ?? 60);
    return [{ total: found.length, offset, limit, snapshotAt, albums: found.slice(offset, offset + limit) }, "admin.playerAlbumsResponse"];
  }

  // asked is how often a route was asked for since from, by one tab or by all.
  asked(what, from = 0, tab = null) {
    const [method, route] = what.split(" ");
    return this.log.slice(from).filter((r) => r.method === method && r.path === ROOT + route && (!tab || r.tab === tab)).length;
  }
  // routes are the requests since from, by their routes.
  routes(from = 0) { return this.log.slice(from).map((r) => `${r.method} ${r.path.replace(ROOT, "")}`); }
  // sent is what was pressed since from, with what each press said. Whether the permission
  // still stands the page asks by itself, which nobody presses: asked counts it.
  sent(from = 0) { return this.log.slice(from).filter((r) => r.method === "POST" && r.path !== `${ROOT}stands`).map((r) => [r.path.replace(ROOT, ""), r.body]); }
  // queries is what one route was asked with since from.
  queries(path, from = 0) { return this.log.slice(from).filter((r) => r.path === path).map((r) => Object.fromEntries(r.query)); }
}

// What app.js and the other pages ask for themselves, which nothing here looks at.
const ELSEWHERE = {
  "GET /api/library/space": '{"probed": false}',
  "GET /api/pairing": "[]",
  ...Object.fromEntries(["settings", "jobs", "doctor", "cert", "backups", "upscale/stats", "upscale/target", "autocert/status"].map((of) => [`GET /api/${of}`, "{}"])),
};

// ---- what stands on the page ----

const at = (tab, id) => tab.$(`#cloud-${id}`);
const text = (tab, id) => (rendered(at(tab, id)) ? at(tab, id).textContent : "");
const screen = (tab) => seen(tab.$("main"));
const parts = (tab) => ["account", "copy", "choice", "plan"].filter((part) => rendered(at(tab, part)));
const pressable = (tab) => tab.$("#cloud").querySelectorAll("button").filter(rendered);
const buttons = (tab) => pressable(tab).map((b) => b.textContent + (b.disabled ? " (held)" : ""));
const focus = (tab) => tab.focused?.id || tab.focused?.textContent || "";
const times = (words, text) => text.split(words).length - 1;
const size = (tab, n) => tab.context.formatBytes(n);
const button = (tab, words) => {
  const found = pressable(tab).filter((b) => b.textContent === words);
  if (found.length !== 1) throw new Error(`${found.length} buttons say ${words}: ${buttons(tab)}`);
  return found[0];
};
const box = (tab, words) => {
  const found = tab.$("#cloud").querySelectorAll("details").filter((d) => rendered(d) && d.children[0].textContent.includes(words));
  if (found.length !== 1) throw new Error(`${found.length} boxes say ${words}`);
  return found[0];
};
const rows = (tab, words) => box(tab, words).querySelectorAll("li");
// ticks are the rows to tick in a list, by name; tick is a press on the one of that name.
const ticks = (tab, id) => at(tab, id).querySelectorAll("label").map((row) => (row.querySelector("input").checked ? "☑ " : "☐ ") + row.querySelector("bdi").textContent);
const tick = (tab, id, name) => tab.press(at(tab, id).querySelectorAll("label").find((row) => row.querySelector("bdi").textContent === name).querySelector("input"));

// press is one press of the button that says words, and what comes of it.
async function press(world, tab, words, how) {
  tab.press(button(tab, words), how);
  await world.settle();
}

// enter is the same by the keyboard.
async function enter(world, tab, words) {
  button(tab, words).focus();
  tab.key("Enter");
  await world.settle();
}

// unfold opens or folds a box by its line.
async function unfold(world, tab, words) {
  tab.press(box(tab, words).children[0]);
  await world.settle();
}

// pickKind is a press on one of the three choices.
async function pickKind(world, tab, kind) {
  tab.press(`input[value="${kind}"]`);
  await world.settle();
}

// anew has a tab read how things stand again, as one that somebody comes back to does.
async function anew(world, tab) {
  tab.look(true);
  tab.look(false);
  await world.settle();
}

// reloaded checks that a page opened now shows what this one does, whatever way it came.
async function reloaded(world, tab, what) {
  const cold = await world.open();
  same(`${what}: a reload shows the same`, screen(tab), screen(cold));
  cold.close();
}

// ---- scenarios, each by the name of its test ----

const S = {};

S.TestTheHarnessReadsAPageAsAParserDoes = async () => {
  const net = () => new Promise(() => {});
  for (const [name, { html, tree: want }] of Object.entries(input.pages)) {
    const tab = new Tab({ clock: new Clock(T0), net, url: "/cloud", html, sources: {} });
    const got = tree(tab.document.documentElement);
    let i = 0;
    while (i < want.length && got[i] === want[i]) i++;
    check(`the whole page ${name}`, got === want, { got: got.slice(Math.max(0, i - 60), i + 200), want: want.slice(Math.max(0, i - 60), i + 200) });
  }
  const tab = new Tab({ clock: new Clock(T0), net, url: "/cloud", html: input.pages.one.html, sources: input.scripts });
  same("a page runs its scripts in their order", tab.ran, ["/static/app.js", "/static/cloud.js"]);
};

// every draws each of rows from a cold start, and compares it with a page that has been open
// through all the rows before. polls is how often a page asks in a minute of it.
async function every(world, rows) {
  const lasting = await world.open();
  for (const row of rows) {
    const { name, says = {}, shows, without = [], polls = 0 } = row;
    Object.assign(world, { sign: inside(), ...NONE }, says);
    await anew(world, lasting);
    await world.pass(SECOND); // a start button that has just come up is held for a moment
    const cold = await world.open();
    await world.pass(SECOND);
    const drawn = screen(cold);
    same(`${name}: a page that stayed open shows the same`, screen(lasting), drawn);
    for (const words of shows) check(`${name}: shows once "${words}"`, times(words, drawn) === 1, drawn);
    for (const words of without) check(`${name}: does not show "${words}"`, !drawn.includes(words), drawn);
    same(`${name}: the parts`, parts(cold), row.parts);
    same(`${name}: the buttons`, buttons(cold), row.buttons);
    same(`${name}: a cold start reads nothing aloud`, cold.spoken, []);
    const from = world.log.length;
    await world.pass(MINUTE);
    same(`${name}: how often it asks in a minute`, world.asked("GET status", from, cold), polls);
    cold.close();
  }
}

S.TestTheCloudPageDrawsEveryStateOfTheSignIn = async () => {
  const words = (state) => [`The bridge on «${state}».`, `The bridge after «${state}».`];
  const alone = { parts: ["account"] };
  const until = T0 + 60 * MINUTE;
  await every(new World(), [
    { name: "signed out", ...alone, says: { sign: sign("signed-out") }, shows: words("signed-out"), buttons: ["Sign in"] },
    { name: "asking", ...alone, says: { sign: sign("asking") }, shows: words("asking"), without: [CODE, "runs out"], buttons: ["Cancel"], polls: 30 },
    { name: "waiting", ...alone, says: { sign: coded({ codeExpiresAt: new Date(until).toISOString() }) }, buttons: ["Cancel"], polls: 30,
      shows: [...words("waiting"), CODE, "This code runs out in ", `(${spelled(until)}).`] },
    { name: "a code that has run out", ...alone, says: { sign: sign("waiting", { reason: "code-expired" }) }, shows: words("waiting"),
      without: [CODE, "runs out"], buttons: ["Sign out"], polls: 30 },
    { name: "fetching", ...alone, says: { sign: sign("fetching") }, shows: words("fetching"), without: [CODE], buttons: ["Cancel"], polls: 30 },
    { name: "signed in", parts: ["account", "choice"], shows: ["The bridge on «signed-in».", "Attic"], buttons: ["Sign out", SEE] },
    { name: "ending", ...alone, says: { sign: sign("ending") }, shows: words("ending"), without: ["Attic"], buttons: [], polls: 30 },
    { name: "ending, and may be forgotten", ...alone, says: { sign: sign("ending", { mayForget: true, notSaved: true }) }, shows: words("ending"),
      buttons: ["Forget this sign-in"], polls: 30 },
    { name: "signed out after a sign-out", ...alone, says: { sign: sign("signed-out", { reason: "signed-out" }) }, shows: words("signed-out"), buttons: ["Sign in"] },
    { name: "one that cannot be read", ...alone, says: { sign: sign("unavailable", { reason: "file-damaged" }), plan: plan("unavailable"), copy: copy("unavailable") },
      shows: words("unavailable"), without: ["a look that is", "a copy that is"], buttons: [] },
  ]);
};

// Of a sign-in that a phone began the console says whose it is, and never the code: that is
// for the phone alone.
S.TestAPhonesSignInOnTheCloudPage = async () => {
  const phone = "Ada's phone";
  const whose = `Set up on ${phone}.`;
  const words = (state) => [`The bridge on «${state}».`, `The bridge after «${state}».`];
  const alone = { parts: ["account"], without: [CODE, "runs out"] };
  const shows = (state) => [whose, ...words(state)];
  await every(new World(), [
    { name: "asking", ...alone, says: { sign: sign("asking", { phone }) }, shows: shows("asking"), buttons: ["Cancel"], polls: 30 },
    { name: "waiting for the approval on that phone", ...alone, says: { sign: sign("waiting", { phone }) }, shows: shows("waiting"), buttons: ["Cancel"], polls: 30 },
    { name: "fetching", ...alone, says: { sign: sign("fetching", { phone }) }, shows: shows("fetching"), buttons: ["Cancel"], polls: 30 },
    { name: "signed in", parts: ["account", "choice"], says: { sign: inside({ phone }) }, shows: [whose, "Attic", "The bridge on «signed-in»."], buttons: ["Sign out", SEE] },
    { name: "signed in, with something in the way that passes by itself", parts: ["account", "choice"], shows: [whose, "Attic", "It cannot be looked up."],
      says: { sign: inside({ phone, reason: "pairings-unreadable", message: "It cannot be looked up." }) }, buttons: ["Sign out", SEE], polls: 4 },
    { name: "ending", ...alone, says: { sign: sign("ending", { phone, reason: "unpaired" }) }, shows: shows("ending"), buttons: [], polls: 30 },
    { name: "ending, and may be forgotten", ...alone, says: { sign: sign("ending", { phone, reason: "unpaired", mayForget: true }) }, shows: shows("ending"),
      buttons: ["Forget this sign-in"], polls: 30 },
    { name: "over, and nobody's any more", ...alone, says: { sign: sign("signed-out", { reason: "unpaired" }) }, shows: words("signed-out"), without: ["Set up on"], buttons: ["Sign in"] },
  ]);

  // A code of the console's own can still stand there, or have been read aloud, when the next
  // sign-in is a phone's.
  const world = new World({ sign: sign("asking") });
  const tab = await world.open();
  const places = () => ["code-shown", "code-spoken", "code-until", "says"].map((id) => at(tab, id).textContent);
  const ofCode = () => [CODE, "N, 4, K, B"].map((some) => times(some, tab.$("#cloud").textContent));
  world.sign = coded();
  await world.pass(2 * SECOND);
  same("the console's own code stands there, and was read aloud", ofCode(), [1, 2]);
  world.sign = sign("waiting", { phone });
  await world.pass(2 * SECOND);
  same("nothing of it is left beside a phone's", [places(), ofCode()], [["", "", "", shows("waiting").join(" ")], [0, 0]]);
  world.on["POST sign-out"] = () => (world.sign = sign("ending", { phone }));
  await press(world, tab, "Cancel");
  same("what waits for a phone can be cancelled here", [world.sent(), text(tab, "phone"), text(tab, "account-message")], [[["sign-out", {}]], whose, "The bridge on «ending»."]);
};

S.TestTheCloudPageDrawsEveryStateOfThePlan = async () => {
  const world = new World();
  const [big, short] = [9_000_000_000, 1_000_000_000].map((n) => size(new Tab({ clock: world.clock, net: () => new Promise(() => {}), url: "/", html: input.pages.one.html, sources: input.scripts }), n));
  const told = (state) => [`The bridge on a look that is «${state}».`, `The bridge after a look that is «${state}».`];
  const made = ["What was chosen:", "Music", "The bridge on a choice of sources."];
  const there = { parts: ["account", "plan"] };
  const START = ["Sign out", "Copy 312 files", "Choose something else"];
  const ANEW = ["Sign out", CHOOSE];
  const compare = (count) => ({ "there-not-compared": { count, bytes: 4096 } });
  await every(world, [
    { name: "none", parts: ["account", "choice"], buttons: ["Sign out", SEE], without: ["a look that is"],
      shows: ["What to copy", "Nothing on this bridge is changed or deleted, and no file in your cloud library is replaced.",
        WHY] },
    { name: "being made", ...there, says: { plan: making("a") }, buttons: ["Sign out", "Cancel"], polls: 30,
      shows: [...told("making"), "The bridge has found 120 and heard of 100.", ...made] },
    { name: "ready, with room", ...there, says: { plan: ready("a") }, buttons: START, without: ["The bridge on the room.", "What isn't copied"],
      shows: [`312 files, ${big}. Your library has room for them.`, "The bridge on a look that is «ready».", ...made] },
    { name: "ready for one file", ...there, says: { plan: ready("a", { "to-send": { count: 1, bytes: 2048 } }) }, shows: ["1 file, 2.0 KB. Your library has room for it."],
      buttons: ["Sign out", "Copy 1 file", "Choose something else"] },
    { name: "ready, without the room", ...there, says: { plan: ready("a", SEND, { room: room({ availableBytes: 8_000_000_000, shortBytes: 1_000_000_000 }) }) },
      shows: [`312 files, ${big}. Your library has ${short} too little room for them.`, "The bridge on the room."], buttons: ["Sign out", "Copy 312 files (held)", "Choose something else"] },
    { name: "ready, and the library does not say its room", ...there, says: { plan: ready("a", SEND, { room: room({ availableBytes: undefined }) }) },
      shows: [`312 files, ${big}. The bridge on the room.`], without: ["has room", "too little"], buttons: START },
    { name: "ready, with files to compare", ...there, says: { plan: ready("a", { ...SEND, ...compare(40) }) },
      shows: [`312 files, ${big}.`, "40 files are there already. They are checked against yours, not sent again."], without: ["What isn't copied"], buttons: START },
    { name: "ready, with nothing but files to compare", ...there, says: { plan: ready("a", compare(40)) }, without: ["room", "What isn't copied"],
      shows: ["Nothing new to copy.", "40 files are there already. They are checked against yours, not sent again."], buttons: ["Sign out", "Check 40 files", "Choose something else"] },
    { name: "ready, with one to compare", ...there, says: { plan: ready("a", compare(1)) }, shows: ["1 file is there already. It is checked against yours, not sent again."],
      buttons: ["Sign out", "Check 1 file", "Choose something else"] },
    { name: "ready, with nothing to do", ...there, says: { plan: ready("a", { empty: { count: 3, bytes: 0 } }) }, shows: ["Nothing new to copy.", "What isn't copied (3)"],
      buttons: ["Sign out", "Choose something else"] },
    { name: "ready, and not all of it", ...there, says: { plan: ready("a", { ...SEND, "not-on-disk": { count: 14, bytes: 0 } }, { complete: false }) },
      shows: ["The bridge on a look that is «ready».", "What isn't copied (14)"], buttons: START },
    { name: "ready, with notes", ...there, buttons: START, shows: ["A note of the bridge.", "Another.", "The bridge on two names: 2 files"],
      says: { plan: ready("a", SEND, { notes: ["A note of the bridge.", "Another."], mayNotBothFit: { group: "may-not-both-fit", count: 2, bytes: 4096, message: "The bridge on two names:" } }) } },
    { name: "stopped, or no longer holding", ...there, says: { plan: plan("stopped", "a", { reason: "other-folders" }) }, shows: told("stopped"), buttons: ANEW },
    { name: "cancelled", ...there, says: { plan: plan("cancelled", "a") }, shows: told("cancelled"), buttons: ANEW },
    { name: "stopped beside the one before", ...there, shows: told("stopped"), without: ["77", "«ready»"], buttons: ANEW,
      says: { plan: plan("stopped", "b", { reason: "restarted", before: ready("a", { "to-send": { count: 77, bytes: 1 } }) }) } },
  ]);

  Object.assign(world, { plan: ready("a", SEND, { complete: false }) });
  const tab = await world.open();
  same("a plan that is not all of what was chosen says so before anything else", at(tab, "plan").children.filter(rendered).slice(0, 3).map(seen),
    [HEADING, "The bridge on a look that is «ready».", `312 files, ${big}. Your library has room for them.`]);

  const names = Array.from({ length: 1_200 }, (_, i) => `Album ${i}`);
  world.plan = ready("b", SEND, { choice: choice("albums", names) });
  await anew(world, tab);
  const chosen = () => seen(at(tab, "plan-choice")).split("\n");
  const MORE = `and ${(1_195).toLocaleString()} more`;
  same("of many names the first five", chosen(), ["What was chosen:", ...names.slice(0, 5), MORE, "The bridge on a choice of albums."]);
  await unfold(world, tab, MORE);
  const all = ["What was chosen:", ...names.slice(0, 5), MORE, ...names.slice(5), "The bridge on a choice of albums."];
  same("and the others for whoever asks", chosen(), all);
  for (let i = 0; i < 2; i++) await unfold(world, tab, MORE);
  same("each of them once, however often", chosen(), all);
  world.plan = ready("c", SEND, { choice: choice("albums", names.slice(0, 5)) });
  await anew(world, tab);
  same("where there are no others nothing says so", chosen(), ["What was chosen:", ...names.slice(0, 5), "The bridge on a choice of albums."]);
};

S.TestTheCloudPageDrawsEveryStateOfTheCopy = async () => {
  const world = new World();
  const told = (state) => [`The bridge on a copy that is «${state}».`, `The bridge after a copy that is «${state}».`];
  const there = { parts: ["account", "copy"] };
  const begun = `Begun ${spelled(T0)}.`;
  const going = { copied: { count: 150, bytes: 1536 }, changed: { count: 6, bytes: 512 } };
  const left = [156, 2048];
  const sum = "156 files done, 156 left. 2.0 KB of 4.0 KB.";
  const bar = `bar at 0.500: ${sum}\n${sum}`;
  const moving = (state, more) => copy(state, "a", going, left, { movedAt: when(10 ** 9), ...more }); // nothing stands still
  const [GOES, PAUSED, ENDED] = [["Sign out", "Pause", "Cancel"], ["Sign out", "Resume", "Cancel"], ["Sign out", "Copy something else"]];
  await every(world, [
    { name: "none", parts: ["account", "choice"], shows: [], without: ["a copy that is"], buttons: ["Sign out", SEE] },
    { name: "running", ...there, says: { plan: ready("a"), copy: moving("running") }, shows: [...told("running"), bar, begun, "What was chosen:"],
      without: ["last step forward", "«ready»"], buttons: GOES, polls: 30 },
    { name: "waiting", ...there, says: { copy: moving("waiting", { reason: "unreachable" }) }, shows: [...told("waiting"), bar], buttons: GOES, polls: 4 },
    { name: "pausing", ...there, says: { copy: moving("pausing") }, shows: [...told("pausing"), bar], buttons: PAUSED, polls: 30 },
    { name: "paused", ...there, says: { copy: moving("paused", { reason: "library-full", shortBytes: 4096 }) }, shows: [...told("paused"), bar], buttons: PAUSED, polls: 4 },
    { name: "cancelling", ...there, says: { copy: moving("cancelling") }, shows: [...told("cancelling"), bar], buttons: ["Sign out"], polls: 30 },
    { name: "with files on their way", ...there, buttons: GOES, polls: 30,
      says: { copy: copy("running", "a", { copied: { count: 100, bytes: 2048 }, received: { count: 12, bytes: 1024 } }, [200, 1024], { movedAt: when(10 ** 9) }) },
      shows: ["bar at 0.500: 100 files done, 200 left. 2.0 KB of 4.0 KB.", "The bridge on received: 12 files, 1.0 KB"] },
    { name: "cancelled", ...there, says: { plan: ready("a"), copy: over("cancelled", "a", going, left) }, buttons: ENDED, without: ["bar at", "done,", "«ready»"],
      shows: [...told("cancelled"), "The bridge on copied: 150 files, 1.5 KB", "The bridge on changed: 6 files", "The bridge on what is left: 156 files"] },
    { name: "finished", ...there, buttons: ENDED, without: ["bar at", "what is left"],
      says: { plan: ready("a"), copy: over("finished", "a", { copied: { count: 312, bytes: 2048 } }, [0, 0], { notPartOfIt: counted(14, 4096, "what is not part of it") }) },
      shows: [...told("finished"), "The bridge on copied: 312 files, 2.0 KB", "The bridge on what is not part of it: 14 files, 4.0 KB", `${begun} Ended ${spelled(T0 + 20 * MINUTE)}.`] },
    { name: "cancelled, with files on their way", ...there, says: { copy: over("cancelled", "a", { ...going, received: { count: 12, bytes: 1024 } }, left) }, buttons: ENDED,
      shows: ["The bridge on received: 12 files, 1.0 KB"] },
    { name: "stopped", ...there, says: { plan: plan("stopped", "a", { reason: "other-folders" }), copy: over("stopped", "a", going, left, { reason: "other-folders" }) },
      shows: told("stopped"), without: ["a look that is"], buttons: ENDED },
    { name: "finished, beside the next plan", parts: ["account", "copy", "plan"], says: { plan: ready("b"), copy: over("finished", "a", { copied: { count: 9, bytes: 4096 } }) },
      shows: [...told("finished"), "The bridge on copied: 9 files", "312 files, "], buttons: ["Sign out", "Copy 312 files", "Choose something else"] },
  ]);

  // Of what became of the files, what was copied comes first, whatever order the bridge has.
  Object.assign(world, { copy: over("finished", "a", Object.fromEntries(input.outcomes.map((o, i) => [o, { count: i + 1, bytes: 4096 }]))) });
  world.copy.outcomes.reverse();
  const tab = await world.open();
  const ends = at(tab, "copy-ends").children.map((el) => el.children[0].textContent.split(":")[0]);
  same("every outcome that has files is there, and what was copied comes first", ends,
    ["copied", ...input.outcomes.filter((o) => o !== "copied").reverse()].map((o) => `The bridge on ${o}`));

  // Where nothing has moved for some minutes the page says since when, and only then.
  const since = new Date(world.clock.at - 2 * MINUTE).toISOString();
  Object.assign(world, { plan: plan("none"), copy: copy("running", "a", going, left, { movedAt: since }) });
  await anew(world, tab);
  same("two minutes without a step are nothing to speak of", text(tab, "copy-times"), begun);
  await world.pass(3 * MINUTE);
  same("after some minutes the page says since when", text(tab, "copy-times"), `${begun} The last step forward was 5m ago (${spelled(since)}).`);
  world.copy = copy("paused", "a", going, left, { movedAt: since });
  await anew(world, tab);
  same("but not of one that is paused, which nobody expects to move", text(tab, "copy-times"), begun);
};

S.TestHowMuchRoomIsMissing = async () => {
  const world = new World({ sign: inside(), plan: ready("a", SEND, { room: room({ availableBytes: 7_000_000_000, shortBytes: 2_000_000_000 }) }) });
  const tab = await world.open();
  const often = (words) => times(words, screen(tab));
  const MORE = "It needs 1.9 GB more room.";
  same("before a copy the figures say it, once", [text(tab, "plan-sum").endsWith("Your library has 1.9 GB too little room for them."), often("1.9 GB"), often(MORE)], [true, 1, 0]);
  same("and why there is no start", [text(tab, "start-why"), buttons(tab)[1]], ["The bridge on the room.", "Copy 312 files (held)"]);

  world.plan = ready("a");
  await anew(world, tab);
  await world.pass(SECOND);
  same("with room there is nothing to say", [often("1.9 GB"), often("more room"), text(tab, "start-why")], [0, 0, ""]);
  for (const state of ["paused", "pausing"]) {
    world.copy = copy(state, "a", {}, undefined, { reason: "library-full", shortBytes: 2_000_000_000 });
    const from = tab.spoken.length;
    await anew(world, tab);
    const told = [`The bridge on a copy that is «${state}».`, `The bridge after a copy that is «${state}».`];
    same(`a copy that is ${state} for want of it says it once`, [text(tab, "copy-short"), often("1.9 GB")], [MORE, 1]);
    same(`${state}: between the bridge's words`, at(tab, "copy").children.filter(rendered).map(seen).slice(1, 3), [told[0], MORE]);
    same(`${state}: read aloud so too`, tab.spoken.slice(from), [`${told[0]} ${MORE} ${told[1]}`]);
  }
  world.copy = copy("running", "a");
  await anew(world, tab);
  same("once it goes on nothing is missing", often("more room"), 0);
  check("and no size is ever a number of bytes", ![...texts].some((text) => text.includes("2000000000")), "");
};

S.TestTheWholeWayOnTheCloudPage = async () => {
  const world = new World();
  const tab = await world.open();
  const first = []; // what stands out as the thing to do, at each step
  const stands = async (what, lines) => {
    first.push(...pressable(tab).filter((b) => b.classList.contains("primary")).map((b) => b.textContent));
    same(what, screen(tab).split("\n").slice(2), lines); // below the page's name and its one sentence
    await reloaded(world, tab, what);
  };
  const ACCOUNT = "Your library in 1-bit Cloud";
  const library = [ACCOUNT, "Attic", "The bridge on «signed-in».", "[Sign out]"];
  const chosen = ["What was chosen:", "Music", "The bridge on a choice of sources."];
  const shape = [
    "What to copy", "◉ Everything", "○ Albums", "○ Playlists",
    "Nothing on this bridge is changed or deleted, and no file in your cloud library is replaced.",
    WHY,
    `[${SEE}]`,
  ];

  await stands("signed out", [ACCOUNT, "The bridge on «signed-out».", "The bridge after «signed-out».", "[Sign in]"]);
  world.on["POST sign-in"] = () => (world.sign = sign("asking"));
  await press(world, tab, "Sign in");
  await stands("asking", [ACCOUNT, "The bridge on «asking».", "The bridge after «asking».", "[Cancel]"]);
  world.sign = coded();
  await world.pass(2 * SECOND);
  await stands("the code", [ACCOUNT, "The bridge on «waiting».", CODE, "The bridge after «waiting».", `This code runs out in 13m (${spelled(T0 + 14 * MINUTE)}).`, "[Cancel]"]);
  same("the code letter by letter", at(tab, "code-spoken").textContent, "The code, letter by letter: N, 4, K, B, dash, X, Y, T, X.");
  world.sign = sign("fetching");
  await world.pass(2 * SECOND);
  await stands("fetching", [ACCOUNT, "The bridge on «fetching».", "The bridge after «fetching».", "[Cancel]"]);
  world.sign = inside();
  await world.pass(2 * SECOND);
  await stands("what to copy", [...library, ...shape]);

  world.on["POST plan"] = () => (world.plan = making("p1", 0, 0));
  await press(world, tab, SEE);
  await stands("a plan being made", [...library, HEADING, "The bridge on a look that is «making».", "The bridge has found 0 and heard of 0.",
    "The bridge after a look that is «making».", ...chosen, "[Cancel]"]);
  world.plan = ready("p1", { ...SEND, "there-not-compared": { count: 40, bytes: 4096 }, empty: { count: 2, bytes: 0 } });
  await world.pass(3 * SECOND);
  const figures = [...library, HEADING, `312 files, ${size(tab, 9_000_000_000)}. Your library has room for them.`,
    "40 files are there already. They are checked against yours, not sent again.", "The bridge on a look that is «ready».", ...chosen, "What isn't copied (2)"];
  same("the plan", screen(tab).split("\n").slice(2), [...figures, "[Copy 312 files]", "[Choose something else]"]);
  first.push(...pressable(tab).filter((b) => b.classList.contains("primary")).map((b) => b.textContent));

  world.on["POST copy"] = () => (world.copy = copy("running", "p1", {}, [352, 4096]));
  await press(world, tab, "Copy 312 files");
  const begun = "0 files done, 352 left. 0 B of 4.0 KB.";
  await stands("the copy begins", [...library, "The copy", "The bridge on a copy that is «running».", `bar at 0.000: ${begun}`, begun,
    "The bridge after a copy that is «running».", `Begun ${spelled(T0)}.`, ...chosen, "[Pause]", "[Cancel]"]);
  world.copy = copy("running", "p1", { copied: { count: 176, bytes: 2048 } }, [176, 2048]);
  await world.pass(2 * SECOND);
  same("the copy goes on, and the bar with it", [text(tab, "copy-sum"), at(tab, "bar").value, at(tab, "bar").getAttribute("aria-valuetext")],
    ["176 files done, 176 left. 2.0 KB of 4.0 KB.", 0.5, "176 files done, 176 left. 2.0 KB of 4.0 KB."]);
  world.copy = over("finished", "p1", { copied: { count: 351, bytes: 3072 }, changed: { count: 1, bytes: 1024 } }, [0, 0], { notPartOfIt: counted(2, 0, "what is not part of it") });
  await world.pass(2 * SECOND);
  await stands("the end", [...library, "The copy", "The bridge on a copy that is «finished».", "The bridge after a copy that is «finished».",
    `Begun ${spelled(T0)}. Ended ${spelled(T0 + 20 * MINUTE)}.`, ...chosen, "The bridge on copied: 351 files, 3.0 KB",
    "The bridge on changed: 1 file, 1.0 KB", "The bridge on what is not part of it: 2 files, 0 B", "[Copy something else]"]);

  // Each file of a list has the time that the answer gives for it, and the list none.
  const found = [when(7 * MINUTE), when(9 * MINUTE)];
  world.on["GET copy/files"] = ({ query }) => ({ plan: "p1", outcome: query.get("outcome"), files: found.map((time, n) => file(n, { at: time, sha256: "ab" })) });
  await unfold(world, tab, "The bridge on copied:");
  same("what was copied, file by file with its time", rows(tab, "The bridge on copied:").map(seen),
    found.map((time, n) => `Music/Album/00000${n}.flac\n${spelled(time)} · ${size(tab, 1_000_000 + n)}`));

  await press(world, tab, "Copy something else");
  same("then the choice again", screen(tab).split("\n").slice(-shape.length), shape);
  same("below the last copy, which can still be read", parts(tab), ["account", "copy", "choice"]);
  same("one request for each press, and none besides", world.sent(), [["sign-in", {}], ["plan", { everything: true }], ["copy", { plan: "p1" }]]);
  same("one thing to do stands out, where there is one", first, ["Sign in", SEE, "Copy 312 files"]);
};

// ---- the start ----

const ANOTHER = "something else has been chosen by now, or this does not hold any more: look at it again";

S.TestTheStartSendsThePlanThatIsDrawn = async () => {
  const world = new World({ sign: inside(), plan: ready("first") });
  const tab = await world.open();
  await world.pass(SECOND);

  // Another window has signed out and in again: the new plan has the same row in the
  // database, the same figures and the same time, and nothing but its id tells it apart.
  world.plan = ready("second");
  world.on["POST copy"] = ({ body }) => (body.plan === world.plan.id ? (world.copy = copy("running", body.plan)) : refuse(409, "cloud_copy_no_plan", ANOTHER));
  await press(world, tab, "Copy 312 files");
  same("the press names the plan that was drawn", world.sent(), [["copy", { plan: "first" }]]);
  same("the page says that it is another one", text(tab, "fault"), `Not done. The bridge says: ${ANOTHER}.`);
  same("nothing was started, and the new plan's button is held for a moment", [parts(tab), buttons(tab)],
    [["account", "plan"], ["Sign out", "Copy 312 files (held)", "Choose something else"]]);
  await world.pass(SECOND);
  same("nor is anything sent by itself", world.sent().length, 1);
  await press(world, tab, "Copy 312 files");
  same("the next press names the plan that is drawn then", world.sent().slice(1), [["copy", { plan: "second" }]]);
  same("and starts it", parts(tab), ["account", "copy"]);

  // A look brings another plan while somebody is about to press for the one before.
  const later = new World({ sign: inside(), plan: ready("a") });
  const page = await later.open();
  await later.pass(SECOND);
  later.plan = ready("b");
  await anew(later, page);
  await later.pass(SECOND / 2);
  page.press(at(page, "start"));
  await later.settle();
  same("a press in the moment after the exchange starts neither", later.sent(), []);
  later.plan = ready("c");
  await anew(later, page);
  await later.pass(300);
  same("each exchange has a moment of its own", buttons(page)[1], "Copy 312 files (held)");
  later.plan = ready("b");
  await anew(later, page);
  later.on["POST copy"] = ({ body }) => (later.copy = copy("running", body.plan));
  await later.pass(SECOND);
  await press(later, page, "Copy 312 files");
  same("one after it starts the one whose figures stand there", later.sent(), [["copy", { plan: "b" }]]);

  // The click that brings somebody back to the page is no press on what comes up with it.
  const back = new World({ sign: inside(), plan: ready("a") });
  const again = await back.open();
  await back.pass(SECOND);
  back.on["GET status"] = () => refuse(401, "unauthenticated", "session required");
  await anew(back, again);
  delete back.on["GET status"];
  await anew(back, again);
  same("the same plan is held for a moment too where it comes up again", buttons(again)[1], "Copy 312 files (held)");
  await back.pass(SECOND);
  same("and then no longer", buttons(again)[1], "Copy 312 files");
};

S.TestEachPressNamesWhatIsDrawn = async () => {
  // The time as the bridge writes it, to the billionth of a second, which no Date here holds.
  const begun = (state, id, second) => ({ copy: copy(state, id, {}, undefined, { startedAt: `2027-01-02T10:00:0${second}.123456789Z` }) });
  const ofPlan = (world) => ({ plan: world.plan.id });
  const ofCopy = (world) => ({ plan: world.copy.planId, startedAt: world.copy.startedAt });
  for (const [what, words, route, name, one, another, taken] of [
    ["the plan's Cancel", "Cancel", "plan/cancel", ofPlan, { plan: making("a") }, { plan: making("b") }, { plan: plan("cancelled", "b") }],
    ["Pause", "Pause", "copy/pause", ofCopy, begun("running", "a", 1), begun("running", "b", 2), begun("paused", "b", 2)],
    ["Resume", "Resume", "copy/resume", ofCopy, begun("paused", "a", 1), begun("paused", "b", 2), begun("running", "b", 2)],
    ["Cancel, of two copies of one plan", "Cancel", "copy/cancel", ofCopy, begun("running", "a", 1), begun("running", "a", 2), begun("cancelled", "a", 2)],
  ]) {
    const world = new World({ sign: inside(), ...one });
    const tab = await world.open();
    const [first, second] = [name(world), name({ ...world, ...another })];
    world.on[`POST ${route}`] = ({ body }) => {
      if (JSON.stringify(body) !== JSON.stringify(name(world))) return refuse(409, "cloud_copy_another");
      Object.assign(world, taken);
      return route.startsWith("plan") ? world.plan : world.copy;
    };
    const stood = buttons(tab);

    // Another window has ended it and begun the next, and this one has not looked since.
    Object.assign(world, another);
    await press(world, tab, words);
    same(`${what}: names the one that is drawn`, world.sent(), [[route, first]]);
    same(`${what}: which another is not, and the page says so beside that one`, [text(tab, "fault"), buttons(tab)], ["Not done. The bridge says: the bridge on cloud_copy_another.", stood]);
    Object.assign(world, one);
    await anew(world, tab);
    await press(world, tab, words);
    same(`${what}: and the one that a look has brought since`, world.sent().slice(1), [[route, first]]);
    Object.assign(world, another);
    await anew(world, tab);
    await press(world, tab, words);
    same(`${what}: each time`, [world.sent().slice(2), text(tab, "fault"), buttons(tab) + "" !== stood + ""], [[[route, second]], "", true]);
  }
};

S.TestAPlanThatChangedStartsNothing = async () => {
  for (const [what, now, shows, code] of [
    ["one that no longer holds", { plan: plan("stopped", "a", { reason: "other-folders" }) }, ["Sign out", CHOOSE], "cloud_copy_no_plan"],
    ["one without the room by now", { plan: ready("a", SEND, { room: room({ shortBytes: 4096 }) }) }, ["Sign out", "Copy 312 files (held)", "Choose something else"], "cloud_copy_no_room"],
    ["one with nothing left to do", { plan: ready("a", {}) }, ["Sign out", "Choose something else"], "cloud_copy_nothing_to_copy"],
    ["one beside a newer that is being made", { plan: making("b") }, ["Sign out", "Cancel"], "cloud_copy_planning"],
    ["one whose sign-in is over", { plan: plan("none"), sign: sign("signed-out", { reason: "over" }) }, ["Sign in"], "cloud_copy_not_signed_in"],
  ]) {
    const world = new World({ sign: inside(), plan: ready("a") });
    const tab = await world.open();
    await world.pass(SECOND);
    Object.assign(world, now);
    world.on["POST copy"] = () => refuse(409, code);
    await press(world, tab, "Copy 312 files");
    same(`${what}: one line says so`, [text(tab, "fault"), times("Not done.", screen(tab))], [`Not done. The bridge says: the bridge on ${code}.`, 1]);
    await world.pass(SECOND);
    same(`${what}: the new state is drawn`, buttons(tab), shows);
    same(`${what}: one request, and nothing started`, [world.sent().length, parts(tab).includes("copy")], [1, false]);
  }
};

S.TestTwoFastPressesSendOneRequest = async () => {
  const takes = (world) => ({
    "POST sign-in": () => (world.sign = sign("asking")),
    "POST plan": () => (world.plan = making("a")),
    "POST plan/cancel": () => (world.plan = plan("cancelled", "a")),
    "POST copy": () => (world.copy = copy("running", "a")),
    "POST copy/pause": () => (world.copy = copy("paused", "a")),
  });
  for (const [what, says, words, route] of [
    ["sign in", {}, "Sign in", "sign-in"],
    ["make a plan", { sign: inside() }, SEE, "plan"],
    ["cancel a plan", { sign: inside(), plan: making("a") }, "Cancel", "plan/cancel"],
    ["start", { sign: inside(), plan: ready("a") }, "Copy 312 files", "copy"],
    ["pause", { sign: inside(), copy: copy("running", "a") }, "Pause", "copy/pause"],
  ]) {
    for (const [how, twice] of Object.entries({
      "two clicks": (tab, b) => { tab.press(b); tab.press(b); },
      "a click and a key": (tab, b) => { tab.press(b); b.focus(); tab.key("Enter"); },
      "two events that no held button stops": (tab, b) => { b.click(); b.disabled = false; b.click(); },
    })) {
      const world = new World(says);
      Object.assign(world.on, takes(world));
      const tab = await world.open();
      await world.pass(SECOND);
      const from = world.log.length;
      const answer = world.hold(`POST ${route}`);
      const one = button(tab, words);
      twice(tab, one);
      await world.settle();
      same(`${what}, ${how}: one request`, world.routes(from), [`POST ${route}`]);
      check(`${what}, ${how}: every button is held until the answer is there`, pressable(tab).every((b) => b.disabled || (b === one && how.startsWith("two events"))), buttons(tab));
      await answer.go();
      check(`${what}, ${how}: and no longer`, pressable(tab).some((b) => !b.disabled), buttons(tab));
      same(`${what}, ${how}: still one`, world.sent(from).length, 1);
    }
  }

  // The second click of a double click, and an Enter that is held down, meet another button
  // than the one that they were meant for.
  const world = new World({ sign: inside() });
  Object.assign(world.on, takes(world));
  const tab = await world.open();
  await press(world, tab, SEE);
  await press(world, tab, "Cancel", { detail: 2 });
  same("the second click of a double click presses nothing", world.sent().length, 1);
  button(tab, "Cancel").focus();
  tab.key("Enter", { repeat: true });
  await world.settle();
  same("nor does an Enter that is held down", world.sent().length, 1);
  await enter(world, tab, "Cancel");
  same("a press of its own does", world.sent().map(([path]) => path), ["plan", "plan/cancel"]);
  await press(world, tab, CHOOSE);
  await press(world, tab, SEE, { detail: 2 });
  same("nor does a second click send the form", world.sent().length, 2);
};

S.TestAPressWithoutAnAnswerIsFollowedByARead = async () => {
  const LINE = "That press got no answer. See how things stand here before you press again.";
  for (const [what, answer, then] of [
    ["lost, and taken", (world) => { world.copy = copy("running", "a"); return LOST; }, ["account", "copy"]],
    ["lost, and not taken", () => LOST, ["account", "plan"]],
    ["nothing that the bridge writes", () => ({ status: 200, text: "<html>a proxy's page</html>" }), ["account", "plan"]],
    ["JSON that names no state", () => ({ status: 200, text: "{}" }), ["account", "plan"]],
    ["an error that is not the bridge's", () => ({ status: 502, text: "Bad Gateway" }), ["account", "plan"]],
  ]) {
    const world = new World({ sign: inside(), plan: ready("a") });
    const tab = await world.open();
    await world.pass(SECOND);
    world.on["POST copy"] = () => answer(world);
    const from = world.log.length;
    const read = world.hold("GET status");
    await press(world, tab, "Copy 312 files");
    same(`${what}: a read follows, and no second press`, world.routes(from), ["POST copy", "GET plan", "GET copy", "GET status"]);
    check(`${what}: the buttons are held until it is there`, pressable(tab).every((b) => b.disabled), buttons(tab));
    await read.go();
    same(`${what}: the page says it, and shows how things stand`, [text(tab, "fault"), parts(tab)], [LINE, then]);
    await world.pass(5 * MINUTE);
    same(`${what}: nothing is pressed again by itself`, world.sent().length, 1);
  }

  // A list that answers between such a press and its read gives no button back.
  {
    const world = new World({ sign: inside() });
    world.albums = [album(1)];
    const tab = await world.open();
    await pickKind(world, tab, "albums");
    tick(tab, "list", "Album 1");
    const list = world.hold("GET /api/player/albums");
    tab.type("#cloud-search", "a");
    await world.pass(SECOND);
    world.on["POST plan"] = () => LOST;
    const read = world.hold("GET status");
    await press(world, tab, SEE);
    await list.go();
    check("a list that answers meanwhile gives no button back", pressable(tab).length === 2 && pressable(tab).every((b) => b.disabled), buttons(tab));
    await read.go();
    same("the read does", [buttons(tab), text(tab, "fault")], [["Sign out", SEE], LINE]);
  }

  // An answer that does not come is given up after a minute, and read after.
  const world = new World({ sign: inside(), plan: ready("a") });
  const tab = await world.open();
  await world.pass(SECOND);
  world.on["POST copy"] = () => (world.copy = copy("running", "a"));
  const hangs = world.hold("POST copy");
  const from = world.log.length;
  await press(world, tab, "Copy 312 files");
  await world.pass(59 * SECOND);
  same("for a minute the page waits for an answer", [hangs.request.end, world.routes(from), pressable(tab).every((b) => b.disabled)], [undefined, ["POST copy"], true]);
  await world.pass(SECOND);
  same("then it reads how things stand", [hangs.request.end, text(tab, "fault"), parts(tab)], ["ended", LINE, ["account", "copy"]]);
  same("with one press in all", world.sent().length, 1);
};

S.TestAPlanWhosePressGotNoAnswer = async () => {
  const LINE = "That press got no answer. See how things stand here before you press again.";
  const [PLAN, CHOICE] = [["account", "plan"], ["account", "choice"]];
  const named = album(1);
  // begin is a page whose address names an album, with the choice open beside what is there.
  const begin = async (there = ready("a")) => {
    const world = new World({ sign: inside(), plan: there });
    world.albums = [named];
    const tab = await world.open(`/cloud?album=${named.id}`);
    await world.pass(SECOND);
    return [world, tab];
  };
  const stands = (tab) => [parts(tab), text(tab, "fault"), tab.location.search];
  const asks = async (world, ms) => {
    const from = world.log.length;
    await world.pass(ms);
    return world.asked("GET status", from);
  };
  const begun = [["plan", { albums: [named.id] }]]; // one press, and no other

  // The bridge has taken it, and the read that follows finds what came of it.
  for (const [what, there] of [["being made", making("b")], ["ready", ready("b")], ["stopped", plan("stopped", "b", { reason: "source-away" })],
    ["in a state that the page does not know", plan("simmering", "b")]]) {
    for (const [beside, before] of [["another", ready("a")], ["none", NONE.plan]]) {
      const [world, tab] = await begin(before);
      world.on["POST plan"] = () => { world.plan = there; return LOST; };
      await press(world, tab, SEE);
      same(`${what}, where there was ${beside}: the plan shows, and the address has done its part`, stands(tab), [PLAN, LINE, ""]);
      same(`${what}, where there was ${beside}: after one press`, world.sent(), begun);
    }
  }

  // The read comes before the bridge is through with the press, and finds what was there.
  for (const [beside, before] of [["another", ready("a")], ["none", NONE.plan]]) {
    const [world, tab] = await begin(before);
    world.on["POST plan"] = () => LOST;
    await press(world, tab, SEE);
    const still = [CHOICE, LINE, `?album=${named.id}`];
    same(`where there was ${beside}: what was there keeps the choice open`, [stands(tab), at(tab, "chosen-title").textContent], [still, "1 chosen"]);
    same(`where there was ${beside}: the page goes on looking at its pace`, [await asks(world, 30 * SECOND), stands(tab)], [15, still]);
    world.plan = ready("b");
    await world.pass(2 * SECOND);
    same(`where there was ${beside}: and shows the plan once it is there`, [stands(tab), world.sent()], [[PLAN, "", ""], begun]);
    same(`where there was ${beside}: then it rests`, await asks(world, MINUTE), 0);
    await press(world, tab, "Choose something else");
    await anew(world, tab);
    same(`where there was ${beside}: that plan ends no later choice`, parts(tab), CHOICE);
  }

  // It looks for two minutes and no longer. Somebody who comes back after that finds the plan.
  {
    const [world, tab] = await begin();
    world.on["POST plan"] = () => LOST;
    await press(world, tab, SEE);
    same("two minutes without a plan", [await asks(world, 2 * MINUTE), await asks(world, 5 * MINUTE)], [60, 0]);
    same("and the choice is still open", [parts(tab), world.sent()], [CHOICE, begun]);
    world.plan = ready("b");
    await anew(world, tab);
    same("whoever comes back finds the plan", [stands(tab), world.sent()], [[PLAN, "", ""], begun]);
  }

  // Once the bridge has answered a press there is nothing to look for, whatever comes.
  for (const [what, first] of [["a refusal", []], ["a refusal after a press that got no answer", [LOST]]]) {
    const [world, tab] = await begin();
    const answers = [...first, refuse(409, "cloud_copy_copying")];
    world.on["POST plan"] = () => answers.shift();
    for (let n = answers.length; n > 0; n--) await press(world, tab, SEE);
    const line = "Not done. The bridge says: the bridge on cloud_copy_copying.";
    same(`${what} keeps the choice open, and the page at rest`, [stands(tab), await asks(world, MINUTE)], [[CHOICE, line, `?album=${named.id}`], 0]);
    world.plan = ready("b");
    await anew(world, tab);
    same(`${what}: also beside another plan`, parts(tab), CHOICE);
  }
  {
    const [world, tab] = await begin();
    world.on["POST plan"] = () => LOST;
    await press(world, tab, SEE);
    Object.assign(world, { sign: sign("signed-out"), ...NONE });
    await world.pass(2 * SECOND);
    same("nor is there without a sign-in", [parts(tab), await asks(world, MINUTE)], [["account"], 0]);
  }
};

// ---- lists of files ----

S.TestAListOfFilesNamesItsPlan = async () => {
  const EMPTY = { ...SEND, empty: { count: 450, bytes: 4096 } };
  const LIST = "The bridge on empty:";
  const some = ({ query }) => {
    const [id, from] = [query.get("plan"), Number(query.get("after")?.split("-")[1] ?? 0)];
    return { plan: id, group: query.get("group"), files: files(from, Math.min(450, from + 200)), ...(from + 200 < 450 ? { next: `${id}-${from + 200}` } : {}) };
  };
  const open = async () => {
    const world = new World({ sign: inside(), plan: ready("a", EMPTY) });
    world.on["GET plan/files"] = some;
    const tab = await world.open();
    await world.pass(SECOND);
    await unfold(world, tab, "What isn't copied (450)");
    return [world, tab];
  };
  const PLAN = ROOT + "plan/files";
  {
    const [world, tab] = await open();
    const line = () => seen(box(tab, LIST)).split("\n").slice(-2);
    for (let i = 0; i < 2; i++) tab.press(box(tab, LIST).children[0]); // opened, and closed again at once
    await world.settle();
    same("nothing is read before somebody opens a list", world.queries(PLAN), []);
    await unfold(world, tab, LIST);
    same("the first request names the plan", world.queries(PLAN), [{ plan: "a", group: "empty" }]);
    same("and brings a part", [rows(tab, LIST).length, line()], [200, ["200 of 450 files", "[Show more]"]]);
    await press(world, tab, "Show more");
    await press(world, tab, "Show more");
    same("so does each after it", world.queries(PLAN).slice(1), [{ plan: "a", group: "empty", after: "a-200" }, { plan: "a", group: "empty", after: "a-400" }]);
    same("until all of it is there", [rows(tab, LIST).length, line().at(-1)], [450, "450 files"]);
    await unfold(world, tab, LIST);
    await unfold(world, tab, LIST);
    same("a list that is opened again is not read again", world.queries(PLAN).length, 3);
  }

  // The plan is exchanged before the first request for a list of it, or between two parts.
  for (const first of [true, false]) {
    for (const [how, answer, line] of [
      ["the bridge lists the new one", () => ({ plan: "b", group: "empty", files: files(900, 903) }), "This list is out of date."],
      ["the bridge refuses", () => refuse(409, "cloud_copy_no_plan", ANOTHER), `The bridge says: ${ANOTHER}.`],
    ]) {
      const what = `exchanged before its ${first ? "first" : "next"} part, ${how}`;
      const [world, tab] = await open();
      if (!first) await unfold(world, tab, LIST);
      const list = box(tab, LIST);
      world.plan = plan("stopped", "a", { reason: "other-sign-in" });
      const state = world.hold("GET plan");
      world.on["GET plan/files"] = answer;
      if (first) await unfold(world, tab, LIST);
      else await press(world, tab, "Show more");
      same(`${what}: nothing of it is drawn`, [list.querySelectorAll("li").length, seen(list).includes("000900")], [first ? 0 : 200, false]);
      check(`${what}: the list says so`, seen(list).includes(line), seen(list));
      check(`${what}: how things stand is read again`, Boolean(state.request), world.routes().slice(-4));
      await state.go();
      same(`${what}: and drawn`, buttons(tab), ["Sign out", CHOOSE]);
    }
  }

  // The lists of a copy name its plan too, also beside the next one.
  const world = new World({ sign: inside(), plan: ready("b"), copy: over("finished", "a", { copied: { count: 201, bytes: 4096 } }) });
  const tab = await world.open();
  world.on["GET copy/files"] = ({ query }) => (query.has("after") ? { plan: "b", outcome: "copied", files: files(200, 201, { at: when(0) }) }
    : { plan: "a", outcome: "copied", files: files(0, 200, { at: when(0) }), next: "a-200" });
  await unfold(world, tab, "The bridge on copied:");
  await press(world, tab, "Show more");
  same("a list of the copy names the copy's plan", world.queries(ROOT + "copy/files"), [{ plan: "a", outcome: "copied" }, { plan: "a", outcome: "copied", after: "a-200" }]);
  same("and one of another is thrown away", [rows(tab, "The bridge on copied:").length, seen(box(tab, "The bridge on copied:")).includes("This list is out of date.")], [200, true]);
};

// ---- answers out of order ----

S.TestAnOlderAnswerNeverReplacesANewerOne = async () => {
  {
    const world = new World({ sign: inside(), plan: ready("a"), copy: copy("running", "a") });
    const tab = await world.open();
    const slow = world.hold("GET copy");
    await world.pass(2 * SECOND);
    world.on["POST copy/pause"] = () => (world.copy = copy("paused", "a"));
    await press(world, tab, "Pause");
    const drawn = screen(tab);
    check("a press draws its own answer", drawn.includes("a copy that is «paused»"), drawn);
    await slow.go();
    same("a slow look from before it changes nothing", screen(tab), drawn);
    const from = world.log.length;
    await world.pass(14 * SECOND);
    same("nor does it start a clock of its own", world.asked("GET copy", from), 0);
  }
  {
    const world = new World({ sign: inside(), plan: making("a", 10, 0) });
    const tab = await world.open();
    const slow = world.hold("GET status");
    await world.pass(2 * SECOND);
    world.plan = making("a", 500, 400);
    await anew(world, tab);
    same("of two looks the newer is drawn", text(tab, "plan-progress"), "The bridge has found 500 and heard of 400.");
    await slow.go();
    same("and the older not, though it comes last", text(tab, "plan-progress"), "The bridge has found 500 and heard of 400.");
  }
  {
    const world = new World({ sign: inside(), plan: ready("a") });
    const tab = await world.open();
    const slow = world.hold("GET plan");
    await anew(world, tab);
    await press(world, tab, "Choose something else");
    world.on["POST plan"] = () => (world.plan = making("b", 7, 0));
    await press(world, tab, SEE);
    await slow.go();
    same("a look from before another choice does not bring the plan back", [text(tab, "plan-progress"), buttons(tab)], ["The bridge has found 7 and heard of 0.", ["Sign out", "Cancel"]]);
  }
  {
    // While a press is out nothing is read, so no look can overtake its answer.
    const world = new World({ sign: inside(), plan: ready("a"), copy: copy("running", "a") });
    const tab = await world.open();
    world.on["POST copy/pause"] = () => (world.copy = copy("paused", "a"));
    const slow = world.hold("POST copy/pause");
    await press(world, tab, "Pause");
    const from = world.log.length;
    await world.pass(30 * SECOND);
    await anew(world, tab);
    same("while a press is out nothing is read", world.routes(from), []);
    await slow.go();
    check("and its answer is drawn when it comes", screen(tab).includes("a copy that is «paused»"), screen(tab));
  }
  {
    // The lists to choose from: of two searches, and of the albums under the playlists.
    const world = new World({ sign: inside() });
    world.albums = [album(1, { title: "Ab ovo" }), album(2, { title: "Aria" })];
    world.playlists = [playlist(1)];
    const tab = await world.open();
    await pickKind(world, tab, "albums");
    const first = world.hold("GET /api/player/albums");
    tab.type("#cloud-search", "a");
    await world.pass(SECOND);
    tab.type("#cloud-search", "ab");
    await world.pass(SECOND);
    same("the newer search is drawn", ticks(tab, "list"), ["☐ Ab ovo"]);
    await first.go();
    same("and the older one's late answer not", ticks(tab, "list"), ["☐ Ab ovo"]);
    const late = world.hold("GET /api/player/albums");
    tab.type("#cloud-search", "");
    await world.pass(SECOND);
    await pickKind(world, tab, "playlists");
    await late.go();
    same("nor albums under the playlists", ticks(tab, "list"), ["☐ Playlist 1"]);
  }
};

// ---- what comes from elsewhere ----

S.TestNamesOnTheCloudPageAreText = async () => {
  const bad = [`<img src=x onerror="document.title='taken'">`, "line one\nline two", "\u202Egnp.cilam\u202C", "x".repeat(1_000), "&lt;b&gt; &amp;amp; </li></ul><script>document.title='taken'</script>"];
  const world = new World({ sign: inside() });
  const tab = await world.open();
  const harmless = (what) => {
    same(`${what}: no element came of it, and nothing ran`, [["img", "script", "b"].filter((tag) => tab.$("main").querySelector(tag)), tab.document.title], [[], ""]);
  };
  // own is whether words stand alone in an element that keeps their direction to itself.
  const own = (words) => tab.$("main").querySelectorAll("bdi").some((el) => el.textContent === words && el.children.length === 0);

  for (const name of bad) {
    world.sign = inside({ libraryName: name, message: `${name} says the bridge.`, next: name, phone: name });
    await anew(world, tab);
    same("the library's name and the bridge's words as they are", [text(tab, "name"), at(tab, "name").getAttribute("dir"), text(tab, "account-message"), text(tab, "account-next")],
      [name, "auto", `${name} says the bridge.`, name]);
    same("and the name of the phone that set it up", [text(tab, "phone"), at(tab, "phone").children.map((some) => [some.localName, some.textContent])],
      [`Set up on ${name}.`, [["bdi", name]]]);
  }
  harmless("the sign-in");

  world.sign = inside();
  world.plan = ready("a", { ...SEND, "other-file-there": { count: 5, bytes: 4096, message: bad[0] } }, { choice: { ...choice("albums", bad), message: bad[0] }, notes: bad });
  await anew(world, tab);
  check("each name that was chosen", bad.every(own) && at(tab, "plan-choice").querySelectorAll("bdi").length === bad.length, seen(at(tab, "plan-choice")));
  same("the notes", at(tab, "plan-notes").children.map((p) => p.textContent), bad);
  await unfold(world, tab, "What isn't copied");
  same("the words on a group", box(tab, "5 files").children[0].textContent, `${bad[0]} 5 files, 4.0 KB`);
  world.on["GET plan/files"] = ({ query }) => ({ plan: "a", group: query.get("group"), files: bad.map((name, i) => ({ path: name, source: name, bytes: i, song: name })) });
  await unfold(world, tab, "5 files");
  same("a file's folder and name, and the song that it goes with", rows(tab, "5 files").map((li) => li.querySelectorAll("bdi").map((b) => b.textContent)), bad.map((name) => [`${name}/${name}`, name]));
  harmless("the plan");

  world.plan = plan("stopped", "a", { reason: bad[0], folder: bad[1], message: `The folder ${bad[0]} is away.` });
  await anew(world, tab);
  same("a reason that names a folder", text(tab, "plan-message"), `The folder ${bad[0]} is away.`);
  harmless("a plan that stopped");

  world.copy = over("finished", "a", { copied: { count: 5, bytes: 4096 } }, [0, 0], { reason: bad[0], folder: bad[2], message: bad[0], next: bad[1], choice: choice("sources", bad) });
  await anew(world, tab);
  world.on["GET copy/files"] = () => ({ plan: "a", outcome: "copied", files: bad.map((name, i) => ({ path: name, source: "Music", bytes: i, at: when(0), reason: name, libraryReason: name })) });
  await unfold(world, tab, "The bridge on copied:");
  same("a file's name in a copy, with this bridge's reason and the library's", rows(tab, "The bridge on copied:").map((li) => li.querySelectorAll("bdi").map((b) => b.textContent)),
    bad.map((name) => [`Music/${name}`, name, name]));
  check("the library's marked as its own", rows(tab, "The bridge on copied:").every((li) => li.children.at(-1).textContent.startsWith("Your library says: ")), "");
  same("the words on the copy", [text(tab, "copy-message"), text(tab, "copy-next")], [bad[0], bad[1]]);
  harmless("the copy");

  // What there is to choose from, and a refusal with such words in it.
  Object.assign(world, NONE);
  world.albums = bad.map((name, i) => album(i, { title: name, albumArtist: name }));
  world.playlists = bad.map((name, i) => playlist(i, { name }));
  await anew(world, tab);
  for (const kind of ["albums", "playlists"]) {
    await pickKind(world, tab, kind);
    same(`the ${kind}`, ticks(tab, "list"), bad.map((name) => `☐ ${name}`));
    for (const name of bad) tick(tab, "list", name);
    await unfold(world, tab, `${bad.length} chosen`);
    same(`the ${kind} that are chosen`, ticks(tab, "chosen-list"), bad.map((name) => `☑ ${name}`));
    await unfold(world, tab, `${bad.length} chosen`);
    harmless(`the ${kind}`);
  }
  world.on["POST plan"] = () => refuse(404, "not_found", bad[0]);
  await press(world, tab, SEE);
  same("a refusal", text(tab, "fault"), `Not done. The bridge says: ${bad[0]}. Load this page again to see what is here now.`);
  harmless("a refusal");

  // The library folders' names are in the page that the bridge writes, and go out as they came.
  const named = await world.open("/cloud", "named");
  await pickKind(world, named, "sources");
  same("the library folders", ticks(named, "folders"), input.folders.map((name) => `☑ ${name}`));
  const from = world.log.length;
  for (const name of input.folders) {
    tick(named, "folders", name);
    await press(world, named, SEE);
    tick(named, "folders", name);
  }
  same("and what the page sends of them where one is unticked", world.sent(from),
    input.folders.map((name) => ["plan", { sources: input.folders.filter((other) => other !== name) }]));
};

// ---- what the page does not know ----

S.TestWhatTheCloudPageDoesNotKnow = async () => {
  const world = new World();
  await every(world, [
    { name: "a state of the sign-in", parts: ["account"], says: { sign: sign("dreaming", { code: CODE, codeExpiresAt: when(MINUTE) }) }, shows: ["The bridge on «dreaming».", "The bridge after «dreaming»."],
      without: [CODE, "runs out"], buttons: ["Sign out"], polls: 4 },
    { name: "a state of the plan", parts: ["account", "plan"], buttons: ["Sign out", "Cancel"], polls: 4,
      says: { plan: plan("simmering", "a", { groups: listed(input.groups, { ...SEND, empty: { count: 3, bytes: 1 } }, "group"), room: room() }) }, without: ["312", "What isn't copied"],
      shows: ["The bridge on a look that is «simmering».", "The bridge after a look that is «simmering»."] },
    { name: "a state of the copy", parts: ["account", "copy"], says: { copy: copy("dozing", "a") }, buttons: ["Sign out", "Cancel"], polls: 4, without: ["done,", "bar at"],
      shows: ["The bridge on a copy that is «dozing».", "The bridge after a copy that is «dozing»."] },
    { name: "a reason", parts: ["account", "plan"], says: { plan: plan("stopped", "a", { reason: "moonlight" }) }, buttons: ["Sign out", CHOOSE],
      shows: ["The bridge on a look that is «stopped»."], without: ["moonlight"] },
  ]);

  const tab = await world.open();
  const draw = async (says) => {
    Object.assign(world, { sign: inside(), ...NONE }, says);
    await anew(world, tab);
    await world.pass(SECOND);
  };
  const START = ["Sign out", "Copy 312 files", "Choose something else"];
  const stranger = { group: "struck-by-lightning", count: 3, bytes: 4096, message: "The bridge on lightning:" };
  await draw({ plan: ready("a", SEND, { groups: [...listed(input.groups, SEND, "group"), stranger] }) });
  check("a group stays behind", seen(at(tab, "plan")).includes("What isn't copied (3)"), seen(at(tab, "plan")));
  same("and is not among the files to send", buttons(tab), START);
  await unfold(world, tab, "What isn't copied");
  same("in the bridge's words", at(tab, "stays-groups").children.map(seen), ["The bridge on lightning: 3 files, 4.0 KB"]);
  const odd = { outcome: "turned-to-gold", count: 4, bytes: 4096, message: "The bridge on gold:" };
  await draw({ copy: over("finished", "a", {}, [0, 0], { outcomes: [odd, ...listed(input.outcomes, { copied: { count: 1, bytes: 1 } }, "outcome")] }) });
  same("an outcome is listed in the bridge's words, after what was copied", at(tab, "copy-ends").children.map(seen), ["The bridge on copied: 1 file, 1 B", "The bridge on gold: 4 files, 4.0 KB"]);

  // What an answer may leave out, left out.
  await draw({ sign: { state: "signed-in", message: "In." }, plan: { state: "ready", message: "Ready.", id: "a" } });
  same("a plan without its figures has no start", buttons(tab), ["Sign out", "Choose something else"]);
  check("and is not taken for a whole one", seen(at(tab, "plan")).startsWith(`${HEADING}\nReady.\nNothing new to copy.`), seen(at(tab, "plan")));
  await draw({ plan: ready(undefined, SEND, { id: undefined }) });
  same("nor has one without its id", buttons(tab), ["Sign out", "Choose something else"]);
  await draw({ plan: ready("a", SEND, { room: undefined }) });
  same("one without its room is not said to fit", text(tab, "plan-sum"), `312 files, ${size(tab, 9_000_000_000)}.`);
  await draw({ plan: plan("making", "a", { choice: { kind: "sources", names: null, message: "" }, next: undefined }) });
  same("one that is being made, without its count", [text(tab, "plan-progress"), buttons(tab)], ["", ["Sign out", "Cancel"]]);
  await draw({ plan: ready("a", { "not-on-disk": { count: 1, bytes: 0 } }, { complete: false }) });
  world.on["GET plan/files"] = () => ({ plan: "a", group: "not-on-disk", files: [{ path: "Album/gone.flac", bytes: 0 }] });
  await unfold(world, tab, "What isn't copied (1)");
  await unfold(world, tab, "The bridge on not-on-disk:");
  same("a file that is not here has no library folder before its name", rows(tab, "The bridge on not-on-disk:").map(seen), ["Album/gone.flac\n0 B"]);
  await draw({ copy: { state: "running", message: "Running." } });
  same("a copy without its figures", seen(at(tab, "copy")), "The copy\nRunning.\n[Pause]\n[Cancel]");
  await draw({ sign: sign("waiting", { code: CODE }) });
  same("a code without its time", [text(tab, "code-shown"), text(tab, "code-until")], [CODE, ""]);

  // Figures at their ends.
  await draw({});
  world.on["GET plan"] = () => ({ status: 200, text: '{"state": "ready", "message": "M", "id": "a", "complete": true,' +
    ' "groups": [{"group": "to-send", "count": 9007199254740993, "bytes": 9223372036854775807, "message": "M"}],' +
    ' "room": {"neededBytes": 9223372036854775807, "availableBytes": 9223372036854775807, "message": "M"}}' });
  await anew(world, tab);
  same("sizes that no number here holds exactly", text(tab, "plan-sum"), `${(2 ** 53).toLocaleString()} files, 8192 PB. Your library has room for them.`);
  delete world.on["GET plan"];
  await draw({ copy: copy("running", "b", {}, [0, 0]) });
  same("a copy of no files has no bar", [rendered(at(tab, "bar")), text(tab, "copy-sum")], [false, ""]);
  await draw({ copy: copy("running", "b", { copied: { count: 1, bytes: 0 } }, [3, 0]) });
  same("one of empty files goes by their number", at(tab, "bar").value, 0.25);

  // Of a very large group no more is read and drawn than somebody asks for.
  await draw({ plan: ready("a", { ...SEND, kind: { count: 200_000, bytes: 4096 } }) });
  let given = 0;
  world.on["GET plan/files"] = ({ query }) => {
    const from = Number(query.get("after") ?? 0);
    given += 200;
    return { plan: "a", group: "kind", files: files(from, from + 200), next: String(from + 200) };
  };
  await unfold(world, tab, `What isn't copied (${(200_000).toLocaleString()})`);
  await unfold(world, tab, "The bridge on kind:");
  await press(world, tab, "Show more");
  await world.pass(5 * MINUTE);
  same("of 200,000 files two parts are read and drawn", [given, rows(tab, "The bridge on kind:").length], [400, 400]);
};

// What the page's own words never say, a name can be: a library's, an album's, a folder's, a
// file's. It stands there as it is, and so does a large number.
S.TestWhatIsCalledAPlanStaysSo = async () => {
  const world = new World({ sign: inside({ libraryName: "Plan B" }) });
  const names = ["The Plan", "Plans for Tomorrow"];
  const some = files(0, 1, { path: "The Plan/The Plan.flac", source: "plan", song: "The Plan.wv" });
  world.plan = ready("a", { "to-send": { count: 123_456, bytes: 4096 }, empty: { count: 1, bytes: 0 } }, { choice: choice("albums", names) });
  world.on["GET plan/files"] = () => ({ plan: "a", group: "empty", files: some });
  const tab = await world.open();
  same("the library and what was chosen", [text(tab, "name"), at(tab, "plan-choice").querySelectorAll("bdi").map((b) => b.textContent)], ["Plan B", names]);
  same("123,456 files", text(tab, "plan-sum"), `${(123_456).toLocaleString()} files, 4.0 KB. Your library has room for them.`);
  await unfold(world, tab, "What isn't copied (1)");
  await unfold(world, tab, "The bridge on empty:");
  same("a file and its song", rows(tab, "The bridge on empty:").map(seen), [`plan/The Plan/The Plan.flac\n${size(tab, some[0].bytes)}\nGoes with The Plan.wv`]);

  world.plan = plan("stopped", "a", { reason: "source-away", folder: "Plan 9", message: 'The library folder "Plan 9" is away.' });
  world.copy = over("stopped", "b", { refused: { count: 1, bytes: 1 } }, [0, 0], { choice: choice("sources", ["Plan 9"]) });
  await anew(world, tab);
  same("a folder in a sentence of the bridge's", text(tab, "plan-message"), 'The library folder "Plan 9" is away.');
  same("and in a choice", at(tab, "copy-choice").querySelectorAll("bdi").map((b) => b.textContent), ["Plan 9"]);
  world.on["GET copy/files"] = () => ({ plan: "b", outcome: "refused", files: files(0, 1, { path: "The Plan.flac", at: when(0), libraryReason: "Not in my plan." }) });
  await unfold(world, tab, "The bridge on refused:");
  same("the library's own reason", rows(tab, "The bridge on refused:").map((li) => li.children.at(-1).textContent), ["Your library says: Not in my plan."]);

  Object.assign(world, NONE);
  world.albums = [album(1, { title: "The Plan", albumArtist: "Plan" })];
  world.playlists = [playlist(1, { name: "plan" })];
  await anew(world, tab);
  const listed = [];
  for (const kind of ["albums", "playlists"]) {
    await pickKind(world, tab, kind);
    listed.push(...ticks(tab, "list"));
  }
  same("an album and a playlist to choose", listed, ["☐ The Plan", "☐ plan"]);
};

// ---- the choice ----

const ALBUMS = "/api/player/albums";

S.TestChoosingOnTheCloudPage = async () => {
  const world = new World({ sign: inside() });
  world.albums = Array.from({ length: 150 }, (_, i) => album(i));
  world.playlists = Array.from({ length: 130 }, (_, i) => playlist(i));
  world.on["POST plan"] = () => (world.plan = making("a"));
  const tab = await world.open();
  const stands = () => [ticks(tab, "list").length, text(tab, "list-line"), at(tab, "chosen-title").textContent];
  const search = async (words, ms = SECOND) => { tab.type("#cloud-search", words); await world.pass(ms); };
  same("nothing is listed before somebody asks for it", world.queries(ALBUMS), []);
  await pickKind(world, tab, "albums");
  same("the albums come a part at a time", [world.queries(ALBUMS), stands()], [[{ q: "", sort: "artist", limit: "60", offset: "0" }], [60, "60 of 150 albums", "None chosen"]]);
  await press(world, tab, "Show more");
  same("the next part when it is asked for", [world.queries(ALBUMS).at(-1).offset, stands()], ["60", [120, "120 of 150 albums", "None chosen"]]);
  await press(world, tab, "Show more");
  same("until all are there", [stands(), buttons(tab).includes("Show more")], [[150, "150 albums", "None chosen"], false]);

  for (const n of [3, 77, 149]) tick(tab, "list", `Album ${n}`);
  same("how many are chosen", stands(), [150, "150 albums", "3 chosen"]);
  const from = world.log.length;
  await search("album 14", 100);
  await search("album 149");
  same("a search waits until the typing rests", world.queries(ALBUMS, from).map((q) => q.q), ["album 149"]);
  same("what was chosen stays so in another list", [ticks(tab, "list"), stands()], [["☑ Album 149"], [1, "1 album", "3 chosen"]]);
  await search("nothing by this name");
  same("and where nothing is found", stands(), [0, "Nothing found.", "3 chosen"]);
  tab.type("#cloud-search", "album 5");
  tab.key("Enter");
  await world.settle();
  same("Enter in the search searches at once, and sends nothing", [world.queries(ALBUMS).at(-1).q, world.sent()], ["album 5", []]);
  tick(tab, "list", "Album 5");
  await unfold(world, tab, "4 chosen");
  same("what is chosen, by name", ticks(tab, "chosen-list"), ["☑ Album 3", "☑ Album 77", "☑ Album 149", "☑ Album 5"]);
  tick(tab, "chosen-list", "Album 77");
  same("a tick taken away there counts, and its row stays to be ticked again", [at(tab, "chosen-title").textContent, ticks(tab, "chosen-list")],
    ["3 chosen", ["☑ Album 3", "☐ Album 77", "☑ Album 149", "☑ Album 5"]]);
  tick(tab, "chosen-list", "Album 5");
  same("in the list beside it too", ticks(tab, "list")[0], "☐ Album 5");
  tick(tab, "chosen-list", "Album 5");
  const stood = () => [stands(), ticks(tab, "list"), ticks(tab, "chosen-list"), at(tab, "search").value, world.queries(ALBUMS).length];
  const before = stood();
  await anew(world, tab);
  same("a look at how things stand leaves the search, the list and every tick alone", stood(), before);

  await pickKind(world, tab, "playlists");
  same("the playlists come whole, with a choice and a search of their own", [stands(), at(tab, "search").value], [[130, "130 playlists", "None chosen"], ""]);
  await press(world, tab, SEE);
  same("without a choice nothing is sent, and the page says why", [world.sent(), text(tab, "fault")], [[], "Choose at least one playlist."]);
  tick(tab, "list", "Playlist 7");
  same("until something is chosen", text(tab, "fault"), "");
  await pickKind(world, tab, "albums");
  same("the albums are still chosen", at(tab, "chosen-title").textContent, "3 chosen");
  await press(world, tab, SEE);
  same("a plan is asked for of what is chosen, by its ids", world.sent(), [["plan", { albums: [3, 149, 5].map((n) => album(n).id) }]]);

  // What was chosen stays so until a copy of it has begun.
  world.plan = ready("a");
  await world.pass(3 * SECOND);
  world.on["POST copy"] = () => refuse(409, "cloud_copy_no_room");
  await press(world, tab, "Copy 312 files");
  await press(world, tab, "Choose something else");
  same("a start that is refused leaves the choice as it was", at(tab, "chosen-title").textContent, "3 chosen");
  await press(world, tab, SEE);
  world.plan = ready("b");
  await world.pass(3 * SECOND);
  world.on["POST copy"] = () => (world.copy = copy("running", "b"));
  await press(world, tab, "Copy 312 files");
  world.copy = over("finished", "b", {});
  await world.pass(2 * SECOND);
  await press(world, tab, "Copy something else");
  const left = [at(tab, "chosen-title").textContent];
  await pickKind(world, tab, "playlists");
  same("one that is taken ends it", [...left, at(tab, "chosen-title").textContent], ["None chosen", "None chosen"]);
};

S.TestTheLibraryFoldersOnTheCloudPage = async () => {
  const ALL = { everything: true };
  const world = new World({ sign: inside() });
  const sent = () => world.sent().map(([, body]) => body);
  const anyOther = (page) => { world.plan = plan("none"); return world.open("/cloud", page); };
  world.on["POST plan"] = () => (world.plan = making("a"));

  const one = await anyOther("one");
  same("one library folder needs no list", rendered(at(one, "folders")), false);
  await press(world, one, SEE);
  same("nor does the press name it, since another can have been added", sent(), [ALL]);

  const two = await anyOther("two");
  same("several are listed, each ticked", seen(at(two, "folders")), "Library folders\n☑ Music\n☑ Archive");
  await press(world, two, SEE);
  same("which is everything too", sent(), [ALL, ALL]);

  const some = await anyOther("two");
  await pickKind(world, some, "albums");
  same("they do not stand beside the albums", rendered(at(some, "folders")), false);
  await pickKind(world, some, "sources");
  tick(some, "folders", "Music");
  await press(world, some, SEE);
  same("where one is unticked the others are named", sent().slice(2), [{ sources: ["Archive"] }]);

  const back = await anyOther("two");
  tick(back, "folders", "Music");
  tick(back, "folders", "Music");
  await press(world, back, SEE);
  same("and once it is ticked again, none is", sent().slice(3), [ALL]);

  const neither = await anyOther("two");
  for (const name of ["Music", "Archive"]) tick(neither, "folders", name);
  await press(world, neither, SEE);
  same("none of them is no choice", [sent().length, text(neither, "fault")], [4, "Choose at least one library folder."]);

  // Whether a bridge that had none still has none is for the bridge to say.
  world.on["POST plan"] = () => refuse(404, "not_found", "this bridge has no library folder");
  const none = await anyOther("none");
  same("a page without a library folder says so", seen(at(none, "folders")), "Library folders\nThis bridge has no library folder.");
  await press(world, none, SEE);
  same("and the bridge does, once it is asked", [sent().slice(4), text(none, "fault")],
    [[ALL], "Not done. The bridge says: this bridge has no library folder. Load this page again to see what is here now."]);

  world.on["POST plan"] = () => (world.plan = plan("stopped", "b", { reason: "source-away" }));
  const away = await anyOther("one");
  await press(world, away, SEE);
  const shows = [["account", "plan"], ["Sign out", CHOOSE]];
  same("a plan that stops at once is shown", [parts(away), buttons(away)], shows);
  await press(world, away, CHOOSE);
  await press(world, away, SEE);
  same("and so is the next that does", [parts(away), buttons(away), sent().length], [...shows, 7]);
};

S.TestTheListsToChooseFrom = async () => {
  const world = new World({ sign: inside() });
  world.albums = Array.from({ length: 150 }, (_, i) => album(i));
  world.albums[1] = album(1, { title: "", albumArtist: "", year: 0, trackCount: 1 });
  world.playlists = [playlist(1), playlist(2, { name: "" })];
  const tab = await world.open();
  const names = () => [text(tab, "picker-title"), text(tab, "search-title"), text(tab, "list-line"), ticks(tab, "list").length];
  const stands = () => [ticks(tab, "list").length, text(tab, "list-line"), buttons(tab)];
  const search = async (words, ms = SECOND) => { tab.type("#cloud-search", words); await world.pass(ms); };
  const DONE = ["Sign out", SEE];

  await pickKind(world, tab, "albums");
  same("an album's row, and one of which nothing is known", seen(at(tab, "list")).split("\n").slice(0, 4), ["☐ Album 0", "Artist 0 · 1990 · 10 songs", "☐ Unknown album", "1 song"]);
  const hangs = world.hold("GET /api/player/playlists");
  await pickKind(world, tab, "playlists");
  same("a list that is being read says so, and shows none of the one before", names(), ["Playlists", "Search by name", "Reading…", 0]);
  await hangs.go();
  same("a playlist's row, and one without a name", seen(at(tab, "list")).split("\n"), ["☐ Playlist 1", "1 song", "☐ list-2", "2 songs"]);
  await pickKind(world, tab, "albums");
  same("each list under its own name", names(), ["Albums", "Search by title or artist", "60 of 150 albums", 60]);

  // The button for the next part is held while that is on its way, and keeps the focus as
  // long as it is needed.
  const part = world.hold(`GET ${ALBUMS}`);
  await enter(world, tab, "Show more");
  check("the button for more is held while its part is on its way", button(tab, "Show more").disabled, buttons(tab));
  await part.go();
  same("and keeps the focus while there is more", [focus(tab), ticks(tab, "list").length], ["cloud-list-more", 120]);
  await enter(world, tab, "Show more");
  check("the last part takes it to its first album", tab.focused === at(tab, "list").querySelectorAll("input")[120], focus(tab));

  // Between two parts a scan can move an album into the next one, or take the rest away.
  await search("");
  world.albums.unshift(album(900));
  await press(world, tab, "Show more");
  same("an album that moved between two parts is there once", [stands()[1], new Set(ticks(tab, "list")).size, ticks(tab, "list").length], ["119 of 151 albums", 119, 119]);
  world.albums.length = 100;
  await enter(world, tab, "Show more");
  same("a next part that is gone by now ends the list", stands(), [119, "119 albums", DONE]);
  check("with the focus on its last album", tab.focused === at(tab, "list").lastElementChild.querySelector("input"), focus(tab));

  world.on[`GET ${ALBUMS}`] = () => LOST;
  await search("album 7");
  const AGAIN = ["The bridge doesn't answer.", ["Sign out", "Try again", SEE]];
  same("a list that could not be read says so", stands().slice(1), AGAIN);
  delete world.on[`GET ${ALBUMS}`];
  await press(world, tab, "Try again");
  same("and is there with the next try, in place of the one before", stands(), [11, "11 albums", DONE]);
  tab.type("#cloud-search", "");
  tab.key("a");
  await world.settle();
  same("whoever types on", [world.queries(ALBUMS).at(-1).q, focus(tab)], ["album 7", "cloud-search"]);
  const never = world.hold(`GET ${ALBUMS}`);
  await world.pass(15 * SECOND);
  same("is not waiting for a list for ever", [never.request.end, ...stands().slice(1)], [undefined, "Reading…", DONE]);
  await world.pass(SECOND);
  same("but reads that it did not come", [never.request.end, ...stands().slice(1)], ["ended", ...AGAIN]);
  await search("album 7");
  same("and keeps the focus where it is as the next one comes", [stands(), focus(tab)], [[11, "11 albums", DONE], "cloud-search"]);
  await search("");
  world.on[`GET ${ALBUMS}`] = () => LOST;
  await press(world, tab, "Show more");
  same("where only the next part could not be read, the first ones stay", stands(), [60, ...AGAIN]);
  delete world.on[`GET ${ALBUMS}`];
  await press(world, tab, "Try again");
  same("and it goes on after them", stands(), [100, "100 albums", DONE]);

  // Somebody types on while the next part is asked for, or takes another kind meanwhile.
  await search("");
  let from = world.log.length;
  tab.type("#cloud-search", "album 9");
  await press(world, tab, "Show more");
  same("a next part is one of the list that stands there", world.queries(ALBUMS, from).map((q) => [q.q, q.offset]), [["", "60"]]);
  await world.pass(SECOND);
  same("until the new one is there", stands(), [11, "11 albums", DONE]);
  tab.type("#cloud-search", "x");
  from = world.log.length;
  await pickKind(world, tab, "playlists");
  await world.pass(SECOND);
  same("another kind is read once, also in the middle of a word", world.routes(from), ["GET /api/player/playlists"]);

  tab.type("#cloud-search", "list");
  from = world.log.length;
  tab.key("Enter", { isComposing: true });
  await world.settle();
  same("an Enter that an input method takes searches nothing", world.routes(from), []);
  tab.key("Enter");
  await world.pass(SECOND);
  same("one of its own searches, and once", world.queries("/api/player/playlists", from), [{ q: "list" }]);
  at(tab, "search").dispatchEvent(new tab.context.Event("change", { bubbles: true }));
  same("leaving the field changes nothing", [at(tab, "chosen-title").textContent, world.routes(from).length], ["None chosen", 1]);
  const row = at(tab, "list").querySelector("input");
  tab.press(row);
  tab.press(row, { detail: 2 });
  same("a second click on a tick is one of its own", row.checked, false);
};

S.TestAnAddressThatNamesAnAlbum = async () => {
  const world = new World({ sign: inside() });
  world.albums = Array.from({ length: 150 }, (_, i) => album(i));
  world.playlists = [playlist(1), playlist(2)];
  world.on["POST plan"] = () => (world.plan = making("a"));
  const last = album(149);
  const tab = await world.open(`/cloud?album=${last.id}`);
  same("one on a later page is chosen", [at(tab, "chosen-title").textContent, ticks(tab, "chosen-list"), text(tab, "wanted")], ["1 chosen", ["☑ Album 149"], ""]);
  same("among the albums, whose first part is listed", [tab.$('input[value="albums"]').checked, ticks(tab, "list").length], [true, 60]);
  check("for everybody to see", rendered(at(tab, "chosen-list")), "the box is closed");
  const stays = { of: "the console" }; // what the console's own way to another page keeps there
  tab.context.history.replaceState(stays, "", tab.location.href);
  const makes = world.on["POST plan"];
  world.on["POST plan"] = () => refuse(409, "cloud_copy_not_signed_in");
  await press(world, tab, SEE);
  same("a plan that is refused leaves the address", tab.location.search, `?album=${last.id}`);
  world.on["POST plan"] = makes;
  await press(world, tab, SEE);
  same("it is planned", world.sent().at(-1), ["plan", { albums: [last.id] }]);
  same("and the address has done its part then", [tab.location.href, tab.context.history.state], ["http://127.0.0.1:7789/cloud", stays]);

  world.plan = plan("none");
  const gone = await world.open("/cloud?album=00000000000000ff");
  same("one that is not there is said, and nothing is chosen", [text(gone, "wanted"), at(gone, "chosen-title").textContent, rendered(at(gone, "chosen-list"))],
    ["The album that this page's address names isn't here.", "None chosen", false]);
  await pickKind(world, gone, "playlists");
  same("until another kind is chosen", text(gone, "wanted"), "");
  world.on[`GET ${ALBUMS}/nonsense`] = () => refuse(400, "bad_request", "invalid album id");
  same("nor is one that is no album's name", text(await world.open("/cloud?album=nonsense"), "wanted"), "The album that this page's address names isn't here.");
  const once = await world.open(`/cloud?album=${last.id}`);
  tick(once, "chosen-list", "Album 149");
  for (const kind of ["playlists", "albums"]) await pickKind(world, once, kind);
  same("an address chooses once, and not again after somebody has taken the tick away", [at(once, "chosen-title").textContent, world.log.filter((r) => r.tab === once && r.path === `${ALBUMS}/${last.id}`).length], ["None chosen", 1]);
  const list = await world.open("/cloud?playlist=list-2");
  same("a playlist", [at(list, "chosen-title").textContent, ticks(list, "chosen-list")], ["1 chosen", ["☑ Playlist 2"]]);
  const from = world.log.length;
  const odd = await world.open("/cloud?playlist=" + encodeURIComponent("../../x?y=<b>"));
  check("an address cannot lead to another route", world.log.slice(from).some((r) => r.path === "/api/player/playlists/..%2F..%2Fx%3Fy%3D%3Cb%3E"), world.routes(from));
  same("and what it names is not there", text(odd, "wanted"), "The playlist that this page's address names isn't here.");

  world.on[`GET ${ALBUMS}/${last.id}`] = () => LOST;
  const lost = await world.open(`/cloud?album=${last.id}`);
  same("one that could not be looked up is not called missing", text(lost, "wanted"),
    "The album that this page's address names was not looked up. The bridge doesn't answer. Load this page again to try once more.");
  delete world.on[`GET ${ALBUMS}/${last.id}`];

  // An answer that comes once another kind was chosen says nothing there.
  for (const [id, chosen] of [[last.id, "1 chosen"], ["00000000000000ff", "None chosen"]]) {
    const slow = world.hold(`GET ${ALBUMS}/${id}`);
    const late = await world.open(`/cloud?album=${id}`);
    await pickKind(world, late, "playlists");
    await slow.go();
    same(`${id}, which is answered too late, says nothing under another choice`, [at(late, "chosen-title").textContent, text(late, "wanted")], ["None chosen", ""]);
    await pickKind(world, late, "albums");
    same(`${id} under its own`, at(late, "chosen-title").textContent, chosen);
  }

  // Beside a plan that is ready an address means another choice. Beside a plan that is being
  // made and a copy that goes on it has to wait, and is forgotten.
  world.plan = ready("a");
  const beside = await world.open(`/cloud?album=${last.id}`);
  same("beside a plan", [parts(beside), at(beside, "chosen-title").textContent], [["account", "choice"], "1 chosen"]);
  world.plan = making("a");
  same("beside a plan that is being made", parts(await world.open(`/cloud?album=${last.id}`)), ["account", "plan"]);
  Object.assign(world, { plan: ready("a"), copy: copy("running", "a") });
  const busy = await world.open(`/cloud?album=${last.id}`);
  same("beside a copy that goes on", parts(busy), ["account", "copy"]);
  world.copy = over("finished", "a", {});
  await anew(world, busy);
  same("and once that is over", parts(busy), ["account", "copy"]);
};

// ---- the clock ----

S.TestTheCloudPageAsksAgainByItself = async () => {
  const world = new World();
  const tab = await world.open();
  // minute is how often the page asks in one, and whether that is all it asks.
  const minute = async () => {
    const from = world.log.length;
    await world.pass(MINUTE);
    const since = world.routes(from);
    return [world.asked("GET status", from), since.length === 3 * world.asked("GET status", from)];
  };
  same("at rest nothing is asked", await minute(), [0, true]);

  // The real way of a sign-in, without a reload.
  const way = [];
  const stands = () => way.push([buttons(tab)[0], text(tab, "code-shown") || text(tab, "name")]);
  world.on["POST sign-in"] = () => (world.sign = sign("asking"));
  await press(world, tab, "Sign in");
  stands();
  for (const next of [coded({ codeExpiresAt: when(3 * MINUTE) }), sign("waiting", { reason: "code-expired" }), sign("fetching"), inside()]) {
    world.sign = next;
    await world.pass(2 * SECOND);
    stands();
  }
  same("each state of a sign-in comes by itself", way, [["Cancel", ""], ["Cancel", CODE], ["Sign out", ""], ["Cancel", ""], ["Sign out", "Attic"]]);
  same("and then the page rests", await minute(), [0, true]);
  world.on["POST sign-out"] = () => (world.sign = sign("ending"));
  await press(world, tab, "Sign out");
  same("a sign-out is followed too", await minute(), [30, true]);
  world.sign = sign("signed-out", { reason: "signed-out" });
  await world.pass(2 * SECOND);
  same("to its end", [buttons(tab), await minute()], [["Sign in"], [0, true]]);

  // The two paces, and none while nobody looks.
  Object.assign(world, { sign: inside(), plan: ready("a"), copy: copy("running", "a") });
  await anew(world, tab);
  same("a copy that runs is looked at every two seconds", await minute(), [30, true]);
  world.copy = copy("waiting", "a");
  await world.pass(2 * SECOND);
  same("one that waits every fifteen", await minute(), [4, true]);
  tab.look(true);
  same("none while the page is hidden", await minute(), [0, true]);
  const from = world.log.length;
  tab.look(false);
  await world.settle();
  same("at once when it is seen again", world.asked("GET status", from), 1);
  same("and then at its pace", await minute(), [4, true]);

  // The page is hidden while a look is under way: its answer starts no clock.
  world.copy = copy("running", "a");
  await anew(world, tab);
  const slow = world.hold("GET status");
  await world.pass(2 * SECOND);
  tab.look(true);
  await slow.go();
  same("an answer that comes while it is hidden starts no clock", await minute(), [0, true]);
  tab.look(false);
  await world.settle();

  // And while a press is out, whatever becomes of it.
  for (const [what, answer] of [["refused", () => refuse(409, "cloud_copy_no_copy")], ["taken", () => (world.copy = copy("pausing", "a"))]]) {
    world.on["POST copy/pause"] = answer;
    const out = world.hold("POST copy/pause");
    await press(world, tab, "Pause");
    tab.look(true);
    await out.go();
    same(`nor does a press's that is ${what}`, await minute(), [0, true]);
    tab.look(false);
    await world.settle();
  }

  // A page that the browser brings back from its store, as it does for its Back button, is
  // read at once, and its pace begins anew with that.
  const kept = async (ms) => {
    const before = world.log.length;
    if (!ms) tab.place.dispatchEvent({ type: "pageshow", persisted: true });
    await world.pass(ms);
    return world.asked("GET status", before);
  };
  await world.pass(SECOND);
  const slower = world.hold("GET status");
  same("a page that the browser kept is read anew at once, and once", [await kept(0), await kept(1_500)], [1, 0]);
  await slower.go();
  same("and then at its pace", [await kept(1_900), await kept(100)], [0, 1]);
  tab.place.dispatchEvent({ type: "pageshow", persisted: false });
  same("one that was only loaded is not read twice", await kept(0.5), 0);

  // A press that brings the page to rest leaves no clock behind.
  Object.assign(world, { plan: making("a"), copy: copy("none") });
  await anew(world, tab);
  await world.pass(SECOND);
  world.on["POST plan/cancel"] = () => (world.plan = plan("cancelled", "a"));
  await press(world, tab, "Cancel");
  same("nor does a press that brings it to rest", await minute(), [0, true]);
};

// Whoever ends the permission in their account at 1-bit Cloud does so without this bridge. So
// the page has it ask, once as it is opened and once each time that it is shown again.
S.TestTheCloudPageAsksWhetherThePermissionStands = async () => {
  const LOOK = ["GET plan", "GET copy", "GET status"];
  const asked = (world) => world.asked("POST stands");
  const asks = (world) => world.routes().filter((route) => !(route in ELSEWHERE));
  {
    const world = new World({ sign: inside(), plan: ready("a") });
    const tab = await world.open();
    same("a page that is opened asks once, when it knows that the bridge is signed in", [asks(world), world.log.at(-1).body], [[...LOOK, "POST stands"], {}]);
    await world.pass(10 * MINUTE);
    same("and not again while it stays open", asked(world), 1);
    tab.look(true);
    await world.pass(10 * MINUTE);
    same("nor while nobody sees it", asked(world), 1);
    tab.look(false);
    await world.settle();
    same("once more as it is shown again", [asked(world), asks(world).slice(-4)], [2, [...LOOK, "POST stands"]]);
    for (const persisted of [true, false]) {
      tab.place.dispatchEvent({ type: "pageshow", persisted });
      await world.settle();
    }
    same("and as the browser brings it back, which is not the same as loading it", asked(world), 3);
  }

  // Without a sign-in nobody is asked, and one that comes while the page is open is new.
  for (const state of ["signed-out", "asking", "waiting", "fetching", "ending", "unavailable"]) {
    const world = new World({ sign: sign(state) });
    const tab = await world.open();
    await anew(world, tab);
    await world.pass(MINUTE);
    same(`${state}: there is nothing to ask for`, asked(world), 0);
  }
  {
    const world = new World({ sign: coded() });
    const tab = await world.open();
    world.sign = inside();
    await world.pass(MINUTE);
    same("a sign-in that has just come is not doubted", [parts(tab), asked(world)], [["account", "choice"], 0]);
    await anew(world, tab);
    same("but asked about once the page is shown again", asked(world), 1);
  }

  // ends is a world whose permission is over by the time that it is asked for.
  const ends = (says) => {
    const world = new World({ sign: inside(), ...says });
    world.on["POST stands"] = () => Object.assign(world, NONE, { sign: sign("ending", { reason: "over" }) }).sign;
    return world;
  };
  const END = [["account"], "The bridge on «ending»."];
  const stands = (tab) => [parts(tab), text(tab, "account-message")];
  {
    const world = ends({ plan: ready("a"), copy: copy("running", "a") });
    const tab = await world.open();
    same("where it is over, the page shows that at once", [stands(tab), asked(world)], [END, 1]);
    same("and reads it aloud, once", tab.spoken, ["The bridge on «ending». The bridge after «ending»."]);
    await reloaded(world, tab, "over");
  }
  {
    // The answer comes beside a press, whose own answer is from before the end.
    const world = ends({ plan: making("a") });
    const end = world.hold("POST stands");
    const tab = await world.open();
    world.on["POST plan/cancel"] = () => plan("cancelled", "a");
    const out = world.hold("POST plan/cancel");
    await press(world, tab, "Cancel");
    const from = world.log.length;
    await end.go();
    same("beside a press nothing is read", world.routes(from), []);
    await out.go();
    same("but after it", stands(tab), END);
  }

  // No button waits for the answer, and one from before a press changes nothing.
  {
    const world = new World({ sign: inside() });
    const slow = world.hold("POST stands");
    const tab = await world.open();
    same("nothing on the page waits for it", buttons(tab), ["Sign out", SEE]);
    world.on["POST sign-out"] = () => (world.sign = sign("signed-out", { reason: "signed-out" }));
    await press(world, tab, "Sign out");
    const [drawn, from] = [screen(tab), world.log.length];
    await slow.go();
    same("and an answer from before a press changes nothing", [screen(tab), world.routes(from)], [drawn, []]);
  }

  // What is no answer changes nothing either, and the page does not speak of it.
  for (const [what, answer] of [
    ["no answer", () => LOST],
    ["an error", () => refuse(500, "internal")],
    ["a sign-in that is off", () => refuse(503, "cloud_copy_unavailable")],
    ["a page of a proxy", () => ({ status: 200, text: "<html></html>" })],
    ["JSON that names no state", () => ({ status: 200, text: "{}" })],
  ]) {
    const world = new World({ sign: inside(), plan: ready("a") });
    const tab = await world.open();
    await world.pass(SECOND);
    const drawn = screen(tab);
    world.on["POST stands"] = answer;
    await anew(world, tab);
    const from = world.log.length;
    await world.pass(5 * MINUTE);
    same(`${what}: nothing is shown, said or asked again for it`, [screen(tab), tab.spoken, asked(world), world.routes(from)], [drawn, [], 2, []]);
  }
  {
    const world = new World({ sign: inside() });
    const hangs = world.hold("POST stands");
    const tab = await world.open();
    const drawn = screen(tab);
    await world.pass(14 * SECOND);
    same("one that does not come is waited for", hangs.request.end, undefined);
    await world.pass(MINUTE);
    same("and given up, with nothing said of it", [hangs.request.end, screen(tab), tab.spoken, asked(world)], ["ended", drawn, [], 1]);
  }
};

// The bridge answers that one question after ten seconds at the latest, and 1-bit Cloud can take
// longer: then the answer says that the question is out still. The page reads how things stand
// until it isn't, and asks nobody else.
S.TestTheCloudPageFollowsAQuestionThatIsOut = async () => {
  const LOOK = ["GET plan", "GET copy", "GET status"];
  const looks = (n) => Array.from({ length: n }, () => LOOK).flat();
  const asked = (world) => world.asked("POST stands");
  // late is a page that has waited for the answer for those ten seconds, and the answer.
  const late = async (says = {}) => {
    const world = new World({ sign: inside(), plan: ready("a"), ...says });
    world.on["POST stands"] = () => (world.sign = { ...world.sign, checking: true });
    const answer = world.hold("POST stands");
    const tab = await world.open();
    await world.pass(10 * SECOND);
    return [world, tab, answer];
  };
  // since is what the page has asked for since from, and during while so much time passes.
  const since = (world, from) => world.routes(from).filter((route) => !(route in ELSEWHERE));
  const during = async (world, ms) => {
    const from = world.log.length;
    await world.pass(ms);
    return since(world, from);
  };

  {
    const [world, tab, answer] = await late();
    const [drawn, from] = [screen(tab), world.log.length];
    await answer.go();
    same("an answer that says so draws nothing and has nothing read at once", [screen(tab), tab.spoken, since(world, from)], [drawn, [], []]);
    same("then how things stand is read slowly, and nothing else asked", [await during(world, MINUTE), asked(world)], [looks(4), 1]);
    same("with nothing shown or said of it", [screen(tab), tab.spoken], [drawn, []]);
    Object.assign(world, NONE, { sign: sign("signed-out", { reason: "over" }) });
    same("the end is there with the next look", [await during(world, 15 * SECOND), parts(tab), text(tab, "account-message")], [LOOK, ["account"], "The bridge on «signed-out»."]);
    same("and is read aloud, once", tab.spoken, ["The bridge on «signed-out». The bridge after «signed-out»."]);
    same("after that one question, and the page rests", [await during(world, 10 * MINUTE), asked(world)], [[], 1]);
    await reloaded(world, tab, "the end of a permission");
  }
  {
    // The bridge can have begun to take the permission back by then, which goes on by itself.
    const [world, tab, answer] = await late();
    await answer.go();
    Object.assign(world, NONE, { sign: sign("ending", { reason: "over" }) });
    await world.pass(15 * SECOND);
    same("an end that is not confirmed yet is followed at the quick pace", [text(tab, "account-message"), (await during(world, MINUTE)).length, asked(world)], ["The bridge on «ending».", looks(30).length, 1]);
  }

  // The permission stands, or the bridge gave up asking: either way the status says no more
  // that the question is out.
  for (const [what, ms, n] of [["a question that is answered well", 10 * SECOND, 1], ["one that gets no answer", 20 * SECOND, 2]]) {
    const [world, tab, answer] = await late();
    const drawn = screen(tab);
    await answer.go();
    const before = await during(world, ms);
    world.sign = inside();
    const after = await during(world, 10 * MINUTE);
    same(`${what}: the page rests once the bridge says so`, [[...before, ...after], screen(tab), tab.spoken, asked(world)], [looks(n), drawn, [], 1]);
  }

  // A page that reads for another reason as well has one clock for both.
  {
    const [world, tab, answer] = await late({ copy: copy("running", "a") });
    await answer.go();
    const clocks = world.clock.of(tab);
    same("beside a copy that runs the page reads as often as ever", (await during(world, MINUTE)).length, looks(30).length);
    same("and never by two clocks, of which one would outlive the page", clocks, world.clock.of(tab));
    world.copy = over("finished", "a", {});
    await world.pass(2 * SECOND);
    same("and slowly once that is over", await during(world, MINUTE), looks(4));
  }

  // Beside a press nothing is read, and its answer says nothing of the question.
  {
    const [world, tab, answer] = await late({ copy: copy("paused", "a") });
    world.on["POST copy/cancel"] = () => (world.copy = over("cancelled", "a", {}));
    const out = world.hold("POST copy/cancel");
    await press(world, tab, "Cancel");
    const from = world.log.length;
    await answer.go();
    await world.pass(30 * SECOND);
    same("beside a press nothing is read", since(world, from), []);
    await out.go();
    same("but slowly after it", [await during(world, 30 * SECOND), asked(world)], [looks(2), 1]);
  }
  {
    const [world, tab, answer] = await late();
    world.on["POST sign-out"] = () => (world.sign = sign("signed-out", { reason: "signed-out" }));
    await press(world, tab, "Sign out");
    const drawn = screen(tab);
    await answer.go();
    same("nor is anything after a sign-out that came before the answer", [await during(world, 10 * MINUTE), screen(tab)], [[], drawn]);
  }
  {
    const [world, tab, answer] = await late({ copy: copy("paused", "a") });
    world.on["POST copy/resume"] = world.on["GET status"] = () => LOST;
    await press(world, tab, "Resume");
    delete world.on["GET status"];
    await answer.go();
    same("where the last look failed the next one comes as soon as ever", [await during(world, 2 * SECOND), asked(world)], [looks(1), 1]);
  }

  // A page that nobody sees reads nothing, and begins anew when it is shown again, as ever.
  for (const [what, meanwhile] of [["before the answer", true], ["after it", false]]) {
    const [world, tab, answer] = await late();
    if (!meanwhile) await answer.go();
    tab.look(true);
    if (meanwhile) await answer.go();
    same(`hidden ${what}, nothing is read`, await during(world, 10 * MINUTE), []);
    const from = world.log.length;
    tab.look(false);
    await world.settle();
    same(`hidden ${what} and shown again: read at once, and one question more`, since(world, from), [...LOOK, "POST stands"]);
    same(`hidden ${what} and shown again: then read slowly`, await during(world, MINUTE), looks(4));
  }
};

S.TestLeavingTheCloudPageAndComingBack = async () => {
  const world = new World({ sign: inside(), plan: ready("a"), copy: copy("running", "a") });
  const tab = await world.open();
  const ears = (of) => [...[of.document, of.place].map((place) => place.listening().length), getEventListeners(of.context.pageSignal(), "abort").length];
  const clocks = (of) => world.clock.of(of);
  const go = async (path) => {
    tab.press(tab.$("#primary-nav").querySelectorAll("a").find((a) => a.getAttribute("href") === path));
    await world.settle();
  };
  const looks = async () => {
    const from = world.log.length;
    await world.pass(20 * SECOND);
    return world.asked("GET status", from, tab);
  };
  const other = await world.open(input.other, "other"); // what that page has of its own
  const own = [ears(other), clocks(other)];
  const [there, ticking] = [ears(tab), clocks(tab)];
  check("the page has listeners and a clock of its own", there.some((n, i) => n > own[0][i]) && ticking > own[1], { there, ticking, own });
  same("and asks at its pace", await looks(), 10);
  same("with no more listeners for it", ears(tab), there);

  const slow = world.hold("GET status"); // the last of a look's three
  await world.pass(2 * SECOND);
  await go(input.other);
  same("the console's own way to another page, with no full load", [tab.location.pathname, tab.left, screen(tab)], [input.other, [], screen(other)]);
  same("ends the look that was under way", slow.request.end, "ended");
  await slow.go();
  same("whose answer draws nothing there", screen(tab), screen(other));
  same("nothing of the page goes on", [await looks(), ears(tab), clocks(tab)], [0, ...own]);
  await anew(world, tab);
  same("whatever somebody does there", await looks(), 0);

  for (let i = 1; i <= 3; i++) {
    await go("/cloud");
    same(`back for the ${i}. time: the page, one set of listeners and one clock`, [parts(tab), ears(tab), clocks(tab)], [["account", "copy"], there, ticking]);
    same(`back for the ${i}. time: one look at a time`, await looks(), 10);
    if (i < 3) await go(input.other);
  }

  // A press that is out as the page is left is not ended: the bridge may have taken it.
  world.on["POST copy/pause"] = () => (world.copy = copy("paused", "a"));
  const out = world.hold("POST copy/pause");
  await press(world, tab, "Pause");
  await go(input.other);
  same("a press that is out is not ended by leaving", out.request.end, undefined);
  await out.go();
  same("and draws nothing into the other page", [screen(tab), await looks(), clocks(tab)], [screen(other), 0, own[1]]);

  tab.back();
  await world.settle();
  same("back by the browser's own button", [parts(tab), text(tab, "copy-message")], [["account", "copy"], "The bridge on a copy that is «paused»."]);

  // What there is to choose from comes late.
  Object.assign(world, NONE);
  await anew(world, tab);
  await pickKind(world, tab, "playlists");
  const search = world.hold("GET /api/player/playlists");
  tab.type("#cloud-search", "x");
  await world.pass(SECOND);
  const since = world.log.length;
  await go(input.other);
  await search.go();
  same("nor does a list, and nothing is asked for it", [screen(tab), clocks(tab), world.asked("GET plan", since)], [screen(other), own[1], 0]);

  // Two clocks that run for a moment only: of a search that waits for the next letter, and
  // of a start button that has just come up.
  await go("/cloud");
  await pickKind(world, tab, "playlists");
  tab.type("#cloud-search", "x");
  check("a search waits for the next letter", clocks(tab) > own[1], clocks(tab));
  await go(input.other);
  same("but not on another page", clocks(tab), own[1]);
  world.plan = ready("b");
  await go("/cloud");
  same("a start button that has just come up is held", buttons(tab)[1], "Copy 312 files (held)");
  await go(input.other);
  same("nor does that wait on another page", clocks(tab), own[1]);
};

// A place on a page that the address names is gone to by the console as by the browser itself.
S.TestAnAddressThatNamesAPlaceInTheSettings = async () => {
  const world = new World();
  // where somebody is: the address, what the window stands at, what has the focus, and what
  // the browser was sent to load.
  const is = (tab) => [tab.location.pathname + tab.location.hash, tab.stands, focus(tab), tab.left];
  const menu = async (tab, words) => {
    tab.press(tab.$("#primary-nav").querySelectorAll("a").find((a) => a.textContent.trim() === words));
    await world.settle();
  };
  const back = async (tab) => {
    tab.back();
    await world.settle();
  };
  // again is a tab that was at that place, went on by the menu, and has come back. In between a
  // change was saved that waits for a restart, or none was.
  const again = async (place, waits) => {
    const tab = await world.open(`/settings${place}`, "settings");
    await menu(tab, "Add music");
    if (waits) tab.context.markRestartPending(true);
    await back(tab);
    return tab;
  };
  const button = (tab) => rendered(tab.$("#restart-btn"));

  for (const place of ["settings-panel-backups", "restart-actions"]) {
    const tab = await again(`#${place}`, false);
    same(`back to ${place}, and the focus with it`, is(tab), [`/settings#${place}`, place, place, []]);
    same("where nothing waits for a restart, no button offers one", [button(tab), tab.sizes.size], [false, 0]);
  }
  const waiting = await again("#restart-actions", true);
  same("to the button for a restart, where one waits", [button(waiting), ...is(waiting)], [true, "/settings#restart-actions", "restart-actions", "restart-actions", []]);

  // What the Settings page still reads at that moment comes in above that place.
  const pushed = (tab) => { tab.grow(); return tab.stands; };
  same("what comes in above it does not push it out of the window", [pushed(waiting), pushed(waiting)], ["restart-actions", "restart-actions"]);
  for (const act of ["keydown", "wheel", "touchstart", "pointerdown"]) {
    const tab = await again("#restart-actions", true);
    tab.$("main").dispatchEvent(new tab.context.Event(act, { bubbles: true }));
    same(`whoever does something there is left alone (${act})`, [pushed(tab), tab.sizes.size], ["elsewhere", 0]);
  }
  await menu(waiting, "Add music");
  same("the page that comes after it is not held", [pushed(waiting), waiting.sizes.size], ["elsewhere", 0]);
  const late = await again("#restart-actions", true);
  await world.pass(5 * SECOND);
  same("nor is this one for longer than it takes to come in", [pushed(late), late.sizes.size], ["elsewhere", 0]);
  const anew = await world.open("/settings#restart-actions", "settings", late);
  same("the same where the browser loads the page anew", [button(anew), anew.stands, pushed(anew)], [true, "restart-actions", "restart-actions"]);

  // Every address that names no place on the page begins at its top, as before.
  const tab = await world.open(input.other, "other");
  for (const [words, path] of [["1-bit Cloud", "/cloud"], ["Settings", "/settings"]]) {
    await menu(tab, words);
    same(`to ${path} by the menu`, is(tab), [path, "top", words, []]);
  }
  for (const place of ["#main", "#nothing-of-this-name", "#%"]) {
    same(`back to ${place}`, is(await again(place, false)), [`/settings${place}`, "top", "Settings", []]);
  }
};

// ---- what goes otherwise ----

S.TestACopyThatIsBeingPaused = async () => {
  const RESUME = ["Sign out", "Resume", "Cancel"];
  const begin = async (says) => {
    const world = new World({ sign: inside(), plan: ready("a"), ...says });
    const tab = await world.open();
    await world.pass(SECOND);
    return [world, tab];
  };
  const on = (state) => `The bridge on a copy that is «${state}».`;
  {
    const [world, tab] = await begin({ copy: copy("running", "a") });
    world.on["POST copy/pause"] = () => (world.copy = copy("pausing", "a"));
    await press(world, tab, "Pause");
    same("a pause is not done at its answer", [text(tab, "copy-message"), buttons(tab)], [on("pausing"), RESUME]);
    world.copy = copy("paused", "a");
    await world.pass(2 * SECOND);
    same("until the bridge says so", [text(tab, "copy-message"), buttons(tab)], [on("paused"), RESUME]);
  }
  {
    const [world, tab] = await begin({ copy: copy("pausing", "a") });
    world.on["POST copy/resume"] = () => (world.copy = copy("running", "a"));
    await press(world, tab, "Resume");
    same("one that is resumed meanwhile", [world.sent(), buttons(tab)], [[["copy/resume", { plan: "a", startedAt: when(0) }]], ["Sign out", "Pause", "Cancel"]]);
  }
  {
    const [world, tab] = await begin({ copy: copy("pausing", "a") });
    world.on["POST copy/cancel"] = () => (world.copy = copy("cancelling", "a"));
    tab.yes = false;
    await press(world, tab, "Cancel");
    same("a cancel asks first", [tab.asked, world.sent()], [["Cancel the copy? What was copied stays in your library in 1-bit Cloud."], []]);
    tab.yes = true;
    await press(world, tab, "Cancel");
    same("one that is cancelled meanwhile", [world.sent(), text(tab, "copy-message"), buttons(tab)], [[["copy/cancel", { plan: "a", startedAt: when(0) }]], on("cancelling"), ["Sign out"]]);
  }
  {
    const [world, tab] = await begin({});
    world.on["POST copy"] = () => (world.copy = copy("pausing", "a", {}, undefined, { reason: "own-files" }));
    await press(world, tab, "Copy 312 files");
    same("a start that is answered with pausing", [parts(tab), text(tab, "copy-message"), buttons(tab), tab.asked], [["account", "copy"], on("pausing"), RESUME, []]);
  }
  {
    const [world, tab] = await begin({ copy: copy("paused", "a") });
    world.on["POST copy/resume"] = () => (world.copy = copy("paused", "a", {}, undefined, { reason: "own-files", message: "The disk did not take it." }));
    await press(world, tab, "Resume");
    same("a resume that the disk does not take", [text(tab, "copy-message"), buttons(tab), text(tab, "fault")], ["The disk did not take it.", RESUME, ""]);
  }
  for (const state of ["running", "waiting", "pausing", "paused", "cancelling"]) {
    const [world, tab] = await begin({ copy: copy(state, "a") });
    world.on["POST sign-out"] = () => { Object.assign(world, NONE); return (world.sign = sign("ending")); };
    tab.yes = false;
    await press(world, tab, "Sign out");
    same(`a sign-out asks while a copy is ${state}`, [tab.asked, world.sent()], [["Sign out? This ends the copy."], []]);
    tab.yes = true;
    await press(world, tab, "Sign out");
    same(`and takes one that is ${state} along`, [world.sent(), parts(tab)], [[["sign-out", {}]], ["account"]]);
  }
  for (const [what, says] of Object.entries({ "no copy": {}, "a copy that has come to its end": { copy: over("finished", "a", {}) } })) {
    const [world, tab] = await begin(says);
    world.on["POST sign-out"] = () => (world.sign = sign("ending"));
    await press(world, tab, "Sign out");
    same(`beside ${what} it asks nothing, and leaves the sign-in alone there`, [tab.asked, world.sent().length, parts(tab)], [[], 1, ["account"]]);
  }
  {
    const world = new World({ sign: sign("ending", { mayForget: true }) });
    world.on["POST sign-out"] = () => (world.sign = sign("signed-out", { reason: "forgotten" }));
    const tab = await world.open();
    await press(world, tab, "Forget this sign-in");
    same("a forget says that it is one", [world.sent(), buttons(tab)], [[["sign-out", { forget: true }]], ["Sign in"]]);
  }
};

S.TestTheCloudPageWithoutItsBridge = async () => {
  const world = new World({ sign: inside(), plan: ready("a"), copy: copy("running", "a", { copied: { count: 5, bytes: 4096 } }) });
  const tab = await world.open();
  await world.pass(10 * SECOND);
  const before = screen(tab);
  const since = world.clock.at;
  const from = world.log.length;
  world.away = true;
  await world.pass(2 * SECOND);
  const line = `The bridge doesn't answer. This page shows how things stood at ${spelled(since)}, and tries again by itself.`;
  const old = () => tab.$("#cloud").classList.contains("is-old");
  same("one quiet line says so, and that what stands there is old", [text(tab, "line"), old()], [line, true]);
  same("what was drawn stays, and nothing can be pressed", screen(tab).split("\n").filter((l) => l !== line), before.replaceAll(/\[(.*)\]/g, "[$1|held]").split("\n"));
  await world.pass(2 * MINUTE);
  same("it is tried again, after waits that grow to a limit", world.log.slice(from).filter((r) => r.path === ROOT + "plan").map((r) => (r.at - since) / SECOND),
    [2, 4, 8, 14, 22, 32, 44, 58, 73, 88, 103, 118]);
  same("and the line stays the one line", text(tab, "line"), line);
  at(tab, "pause").disabled = false;
  at(tab, "pause").click();
  await world.settle();
  same("nothing is pressed on what is old, not by an event that no held button stops either", world.sent(), []);
  world.away = false;
  await world.pass(15 * SECOND);
  same("until the bridge is back", [screen(tab), old()], [before, false]);
  same("both are read aloud, once", tab.spoken, [line, "The bridge answers again."]);
  const again = world.log.length;
  await world.pass(20 * SECOND);
  same("and the pace is the old one", world.asked("GET status", again), 10);

  // From a cold start with nobody there, and one that hangs.
  const other = new World({ sign: inside() });
  other.away = true;
  const cold = await other.open();
  same("a page that never had an answer", screen(cold).split("\n").slice(2), ["The bridge doesn't answer. This page tries again by itself."]);
  other.away = false;
  await other.pass(2 * SECOND);
  same("shows everything once it has one", parts(cold), ["account", "choice"]);
  const hangs = other.hold("GET plan");
  await anew(other, cold);
  await other.pass(14 * SECOND);
  same("a look that hangs is waited for", [hangs.request.end, text(cold, "line")], [undefined, ""]);
  await other.pass(SECOND);
  same("and given up after a while", [hangs.request.end, text(cold, "line").startsWith("The bridge doesn't answer.")], ["ended", true]);
  await other.pass(2 * SECOND);
  same("and asked anew", text(cold, "line"), "");

  // An error of the bridge's own, and answers that are not its own.
  for (const [what, answer, says] of [
    ["an error", () => refuse(500, "internal", "this bridge could not read its own file"), "The bridge says: this bridge could not read its own file."],
    ["a page of a proxy", () => ({ status: 200, text: "<html></html>" }), "The bridge doesn't answer."],
    ["JSON of something else", () => ({ status: 200, text: "{}" }), "The bridge doesn't answer."],
  ]) {
    other.on["GET copy"] = answer;
    await anew(other, cold);
    same(`${what}: said, and what was drawn stays`, [text(cold, "line").startsWith(`${says} This page shows`), parts(cold)], [true, ["account", "choice"]]);
    delete other.on["GET copy"];
    await other.pass(2 * SECOND);
    same(`${what}: gone with the next answer`, text(cold, "line"), "");
  }
};

S.TestTheCloudPageOnceTheSessionOrTheSwitchIsGone = async () => {
  const ended = () => refuse(401, "unauthenticated", "session required");
  const ROUTES = ["GET status", "GET plan", "GET copy", "POST copy/pause"];
  for (const how of ["a look", "a press"]) {
    for (const [what, answer, line] of [
      ["the console's session", ended, "This console has signed you out. Sign in to the console again"],
      ["the switch", () => refuse(404, "cloud_copy_disabled"), "The bridge says: the bridge on cloud_copy_disabled."],
      ["the bridge's own computer", () => refuse(403, "cloud_copy_not_here"), "The bridge says: the bridge on cloud_copy_not_here."],
    ]) {
      const world = new World({ sign: inside(), plan: ready("a"), copy: copy("running", "a") });
      const tab = await world.open();
      for (const route of ROUTES) world.on[route] = answer;
      button(tab, "Pause").focus();
      if (how === "a look") await world.pass(2 * SECOND);
      else await press(world, tab, "Pause");
      const where = `${what} gone, met by ${how}`;
      same(`${where}: one line, and no part`, [screen(tab).split("\n").slice(2), parts(tab)], [[line], []]);
      same(`${where}: read aloud once`, tab.spoken, [line]);
      same(`${where}: the focus is there`, tab.focused && seen(tab.focused.closest("p")), line);
      const from = world.log.length;
      await world.pass(5 * MINUTE);
      same(`${where}: nothing is asked any more`, world.routes(from), []);
      same(`${where}: and nothing was pressed by itself`, world.sent().length, how === "a press" ? 1 : 0);

      // Somebody puts it right in another window, and comes back to this one.
      for (const route of ROUTES) delete world.on[route];
      await anew(world, tab);
      same(`${where}: back, the page is as it was`, [parts(tab), text(tab, "line"), rendered(at(tab, "signed-out"))], [["account", "copy"], "", false]);
      check(`${where}: and says that the press was not done`, text(tab, "fault").startsWith("Not done. The bridge says: ") === (how === "a press"), text(tab, "fault"));
    }
  }

  // Where the bridge has nothing to offer its page says so, and there is nothing to ask.
  const off = new World();
  await off.open("/cloud", "off");
  await off.pass(MINUTE);
  same("a page with nothing to offer asks nothing", off.routes().filter((route) => !(route in ELSEWHERE)), []);
};

S.TestEveryRefusalOfAPressIsSaid = async () => {
  for (const [route, part, words, says, codes] of [
    ["sign-in", "account", "Sign in", {}, [[409, "cloud_copy_taken"], [503, "cloud_copy_unavailable", "It is off. Restart the bridge."]]],
    ["sign-out", "account", "Sign out", { sign: inside() }, [[503, "cloud_copy_unavailable"], [500, "internal"]]],
    ["sign-out", "account", "Forget this sign-in", { sign: sign("ending", { mayForget: true }) }, [[409, "cloud_copy_not_ending"]]],
    ["plan", "choice", SEE, { sign: inside() }, [[409, "cloud_copy_not_signed_in"], [409, "cloud_copy_planning"], [409, "cloud_copy_copying"],
      [400, "bad_request"], [400, "bad-json"], [403, "cross_origin"]]],
    ["plan/cancel", "plan", "Cancel", { sign: inside(), plan: making("a") }, [[409, "cloud_copy_not_signed_in"]]],
    ["copy", "plan", "Copy 312 files", { sign: inside(), plan: ready("a") }, [[409, "cloud_copy_not_signed_in"], [409, "cloud_copy_no_plan"], [409, "cloud_copy_no_room"],
      [409, "cloud_copy_nothing_to_copy"], [409, "cloud_copy_planning"], [409, "cloud_copy_copying"], [500, "internal"]]],
    ["copy/pause", "copy", "Pause", { sign: inside(), copy: copy("running", "a") }, [[409, "cloud_copy_no_copy"]]],
    ["copy/resume", "copy", "Resume", { sign: inside(), copy: copy("paused", "a") }, [[409, "cloud_copy_not_paused"], [409, "cloud_copy_no_copy"]]],
    ["copy/cancel", "copy", "Cancel", { sign: inside(), copy: copy("running", "a") }, [[409, "cloud_copy_no_copy"]]],
  ]) {
    for (const [status, code, message = `the bridge on ${code}`] of codes) {
      const world = new World(says);
      const tab = await world.open();
      await world.pass(SECOND);
      world.on[`POST ${route}`] = () => refuse(status, code, message);
      const from = world.log.length;
      await press(world, tab, words);
      const line = `Not done. The bridge says: ${message.replace(/\.$/, "")}.`;
      const what = `${words}, ${code}`;
      same(`${what}: said in the bridge's words, in its part`, [text(tab, "fault"), at(tab, "fault").closest("section").id], [line, `cloud-${part}`]);
      same(`${what}: read aloud`, tab.spoken, [line]);
      same(`${what}: a read follows, and no second press`, world.routes(from), [`POST ${route}`, "GET plan", "GET copy", "GET status"]);
      await world.pass(5 * SECOND);
      same(`${what}: it stays while nothing changes`, text(tab, "fault"), line);
      check(`${what}: the button can be pressed again, and has the focus`, !button(tab, words).disabled && tab.focused === button(tab, words), [buttons(tab), focus(tab)]);
      const out = world.hold(`POST ${route}`);
      await press(world, tab, words);
      same(`${what}: the next press takes it away at first`, [text(tab, "fault"), at(tab, "says").textContent], ["", ""]);
      await out.go();
      same(`${what}: and says it again`, [text(tab, "fault"), tab.spoken], [line, [line, line]]);
    }
  }

  // What the read after it brings belongs to it, also where that read comes late; and once
  // something has changed since, it goes.
  const world = new World({ sign: inside(), copy: copy("running", "a") });
  const tab = await world.open();
  world.on["POST copy/pause"] = () => { world.away = true; return refuse(409, "cloud_copy_no_copy"); };
  await press(world, tab, "Pause");
  Object.assign(world, { away: false, copy: over("finished", "a", {}) });
  await world.pass(2 * SECOND);
  same("it stands beside what the read after it shows", [text(tab, "fault"), buttons(tab)], ["Not done. The bridge says: the bridge on cloud_copy_no_copy.", ["Sign out", "Copy something else"]]);
  world.plan = ready("b");
  await anew(world, tab);
  same("until something changes", [text(tab, "fault"), parts(tab)], ["", ["account", "copy", "plan"]]);
  await world.pass(SECOND);
  world.on["POST copy"] = () => refuse(409, "cloud_copy_no_room");
  await press(world, tab, "Copy 312 files");
  await press(world, tab, "Choose something else");
  same("or somebody goes on to something else", [text(tab, "fault"), parts(tab)], ["", ["account", "copy", "choice"]]);
};

// ---- for everybody ----

S.TestTheFocusOnTheCloudPage = async () => {
  const world = new World({ sign: coded() });
  const tab = await world.open();
  same("a page that opens takes no focus", focus(tab), "");
  // stays is a repaint of a state that is the same: the focus is where it was, and what
  // stood on the page stands there still.
  const stays = async (what, ms = 2 * SECOND) => {
    const had = tab.focused;
    const stood = tab.$("#cloud").querySelectorAll("p").map((p) => [p, p.textContent, p.childNodes[0]]);
    const from = world.log.length;
    await world.pass(ms);
    if (world.routes(from).length === 0) await anew(world, tab);
    const stand = tab.$("#cloud").querySelectorAll("p");
    check(`${what}: the focus stays`, had && tab.focused === had, focus(tab));
    same(`${what}: and so does every word that stood there and stands there still`, stood.filter(([p, words, first], i) => stand[i] !== p || (p.textContent === words && p.childNodes[0] !== first)).map(([, words]) => words), []);
  };
  button(tab, "Cancel").focus();
  await stays("the code");
  world.sign = inside();
  await world.pass(2 * SECOND);
  same("a button that says something else by now keeps it", focus(tab), "cloud-sign");

  // What goes away hands the focus to the heading of the next part.
  world.on["POST plan"] = () => (world.plan = making("a", 1, 0));
  await enter(world, tab, SEE);
  same("from the choice to the plan", focus(tab), "cloud-plan-title");
  button(tab, "Cancel").focus();
  world.plan = making("a", 400, 300);
  await stays("a plan being made");
  world.plan = ready("a", { ...SEND, empty: { count: 250, bytes: 4096 } });
  await world.pass(3 * SECOND);
  same("a button that is gone hands it to its part's heading", focus(tab), "cloud-plan-title");

  world.on["GET plan/files"] = ({ query }) => ({ plan: "a", group: "empty", ...(query.has("after") ? { files: files(200, 250) } : { files: files(0, 200), next: "a-200" }) });
  for (const words of ["What isn't copied", "The bridge on empty:"]) {
    box(tab, words).children[0].focus();
    tab.key("Enter");
    await world.settle();
  }
  await stays("a list that is open");
  same("which stays open", rows(tab, "The bridge on empty:").length, 200);
  await enter(world, tab, "Show more");
  check("a button for more that is no longer needed hands it to the first new file", tab.focused === rows(tab, "The bridge on empty:")[200], focus(tab));

  world.on["POST copy"] = () => (world.copy = copy("running", "a"));
  await enter(world, tab, "Copy 312 files");
  same("from the plan to the copy", focus(tab), "cloud-copy-title");
  button(tab, "Pause").focus();
  world.copy = copy("running", "a", { copied: { count: 99, bytes: 4096 } }, [213, 4096]);
  await stays("a copy that goes on");
  world.on["POST copy/pause"] = () => (world.copy = copy("paused", "a"));
  await enter(world, tab, "Pause");
  same("a press that gives its button another word leaves it there", [focus(tab), buttons(tab)[1]], ["cloud-pause", "Resume"]);
  world.copy = over("finished", "a", { copied: { count: 312, bytes: 4096 } });
  await world.pass(15 * SECOND);
  same("the end of the copy", focus(tab), "cloud-copy-title");
  await enter(world, tab, "Copy something else");
  same("from the copy to the choice", focus(tab), "cloud-choice-title");

  // Nobody else loses it, and nobody gets it unasked.
  const link = tab.$("#primary-nav a");
  link.focus();
  world.sign = sign("ending");
  await anew(world, tab);
  check("outside the page's parts it is left alone", tab.focused === link, focus(tab));
  tab.focused = null;
  world.sign = inside();
  await anew(world, tab);
  same("and where nothing had it nothing gets it", focus(tab), "");

  // A start that can't be pressed any more, and the bridge away while a button has it.
  Object.assign(world, { plan: ready("c"), copy: copy("none") });
  const other = await world.open();
  await world.pass(SECOND);
  button(other, "Copy 312 files").focus();
  world.plan = ready("c", SEND, { room: room({ shortBytes: 4096 }) });
  await anew(world, other);
  same("a start that is held by now hands it to the heading", focus(other), "cloud-plan-title");
  for (const id of ["d", "e"]) {
    world.plan = ready(id, { ...SEND, empty: { count: 3, bytes: 4096 } });
    await anew(world, other);
    if (id === "e") continue;
    await unfold(world, other, "What isn't copied");
    box(other, "The bridge on empty:").children[0].focus();
  }
  same("a line that went with its plan hands it there too", focus(other), "cloud-plan-title");
  button(other, "Sign out").focus();
  world.away = true;
  await anew(world, other);
  same("a button that is held has none", focus(other), "");
  world.away = false;
  await world.pass(2 * SECOND);
  same("and has it again with the bridge", focus(other), "cloud-sign");
  world.on["POST sign-out"] = () => (world.sign = sign("ending"));
  await enter(world, other, "Sign out");
  same("the last button that goes hands it to the heading", focus(other), "cloud-account-title");
};

S.TestWhatTheCloudPageReadsAloud = async () => {
  const world = new World();
  const tab = await world.open();
  let heard = 0;
  const aloud = () => tab.spoken.slice(heard, (heard = tab.spoken.length));
  const both = (what) => [`The bridge on ${what}. The bridge after ${what}.`];
  const says = async (what, ms, want) => { await world.pass(ms); same(what, aloud(), want); };
  same("one place is read aloud", tab.$("#cloud").querySelectorAll("[aria-live]").map((el) => [el.id, el.getAttribute("aria-live")]), [["cloud-says", "polite"]]);
  same("nothing at the start", aloud(), []);
  world.on["POST sign-in"] = () => (world.sign = sign("asking"));
  await press(world, tab, "Sign in");
  same("a state that begins", aloud(), both("«asking»"));
  world.sign = coded();
  await says("the code, letter by letter", 2 * SECOND, ["The bridge on «waiting». The code, letter by letter: N, 4, K, B, dash, X, Y, T, X. The bridge after «waiting»."]);
  await says("not again while it runs out", 5 * MINUTE, []);
  world.sign = coded({ code: "M2PQ-RSTU" });
  await says("another code", 2 * SECOND, ["The bridge on «waiting». The code, letter by letter: M, 2, P, Q, dash, R, S, T, U. The bridge after «waiting»."]);
  world.sign = sign("waiting", { reason: "code-expired", message: "It has run out." });
  await says("that it has", 2 * SECOND, ["It has run out. The bridge after «waiting»."]);
  world.sign = sign("fetching");
  await says("the approval", 2 * SECOND, both("«fetching»"));
  world.sign = sign("fetching", { reason: "unreachable", message: "It is out of reach." });
  await says("what is in its way", 2 * SECOND, ["It is out of reach. The bridge after «fetching»."]);
  world.sign = inside();
  await says("the end of the sign-in", 2 * SECOND, ["The bridge on «signed-in»."]);

  world.on["POST plan"] = () => (world.plan = making("a", 0, 0));
  await press(world, tab, SEE);
  same("a plan that is being made", aloud(), both("a look that is «making»"));
  for (let n = 1; n < 20; n++) {
    world.plan = making("a", 100 * n, 50 * n);
    await world.pass(2 * SECOND);
  }
  check("whose count goes on", text(tab, "plan-progress").includes("1900"), text(tab, "plan-progress"));
  same("and is never read aloud", aloud(), []);
  world.plan = ready("a", { ...SEND, "there-not-compared": { count: 2, bytes: 4096 } });
  await says("its figures, once they stand", 3 * SECOND, [`312 files, ${size(tab, 9_000_000_000)}. Your library has room for them. 2 files are there already. They are checked against yours, not sent again.`]);
  await anew(world, tab);
  same("and once only", aloud(), []);
  const figures = `312 files, ${size(tab, 9_000_000_000)}. Your library has room for them.`;
  world.plan = ready("b");
  await anew(world, tab);
  same("those of another plan", aloud(), [figures]);
  world.plan = ready("a", SEND, { complete: false });
  await anew(world, tab);
  same("and that one is not all of what was chosen", aloud(), [`The bridge on a look that is «ready». ${figures}`]);
  await world.pass(SECOND);

  world.on["POST copy"] = () => (world.copy = copy("running", "a"));
  await press(world, tab, "Copy 312 files");
  same("a copy", aloud(), both("a copy that is «running»"));
  for (let n = 1; n < 20; n++) {
    world.copy = copy("running", "a", { copied: { count: n, bytes: 4096 * n }, received: { count: n, bytes: 1 } }, [312 - 2 * n, 9_000_000_000 - n], { movedAt: new Date(world.clock.at).toISOString() });
    await world.pass(2 * SECOND);
  }
  check("whose count goes on", text(tab, "copy-sum").startsWith("19 files done"), text(tab, "copy-sum"));
  await says("and is never read aloud, nor that it stands still", 10 * MINUTE, []);
  world.copy = copy("waiting", "a", {}, undefined, { reason: "unreachable" });
  await says("that it waits", 2 * SECOND, both("a copy that is «waiting»"));
  world.copy = copy("waiting", "a", {}, undefined, { reason: "busy", message: "Another reason." });
  await says("and for another reason", 15 * SECOND, ["Another reason. The bridge after a copy that is «waiting»."]);
  world.copy = copy("pausing", "a");
  await says("that it is being paused", 15 * SECOND, both("a copy that is «pausing»"));
  world.copy = copy("paused", "a");
  await says("and that it is", 2 * SECOND, both("a copy that is «paused»"));
  world.copy = over("finished", "a", { copied: { count: 312, bytes: 4096 } });
  await says("its end", 15 * SECOND, both("a copy that is «finished»"));
  await press(world, tab, "Copy something else");
  await says("nothing of what one does oneself", MINUTE, []);

  const other = new World();
  const late = await other.open();
  Object.assign(other, { sign: inside(), copy: copy("running", "a") });
  await anew(other, late);
  same("two that changed at once, in the page's order", late.spoken, [`The bridge on «signed-in». ${both("a copy that is «running»")}`]);
};

// ---- the run ----

try {
  if (!S[scenario]) throw new Error(`there is no scenario ${scenario}`);
  await S[scenario]();
} catch (err) {
  check("the scenario ran to its end", false, String(err?.stack || err));
}
check("nothing went wrong on the page, and every answer was one that the bridge can give", faults.length === 0, faults.slice(0, 5));
const ours = [...texts].filter(saysPlan);
check("no text of the page says plan, and there were some", ours.length === 0 && (texts.size > 9 || !World.made), ours);
process.stdout.write(JSON.stringify(R) + "\n", () => process.exit(0));
