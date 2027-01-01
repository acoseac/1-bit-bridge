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
  state, message: `The bridge on a plan that is «${state}».`, next: `The bridge after a plan that is «${state}».`,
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
  status: "cloudcopy.Status", "sign-in": "cloudcopy.Status", "sign-out": "cloudcopy.Status",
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
  constructor(says = {}) { Object.assign(this, { sign: sign("signed-out"), ...NONE, ...says }); }

  async open(url = "/cloud", page = "one") {
    const tab = new Tab({ clock: this.clock, net: (r) => this.net(r), url, html: input.pages[page].html, sources: input.scripts });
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
    else if (method === "GET" && ["status", "plan", "copy"].includes(route)) body = this[route === "status" ? "sign" : route];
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
  // sent is what was pressed since from, with what each press said.
  sent(from = 0) { return this.log.slice(from).filter((r) => r.method === "POST").map((r) => [r.path.replace(ROOT, ""), r.body]); }
  // queries is what one route was asked with since from.
  queries(path, from = 0) { return this.log.slice(from).filter((r) => r.path === path).map((r) => Object.fromEntries(r.query)); }
}

// What app.js and the other page ask for themselves.
const ELSEWHERE = {
  "GET /api/library/space": '{"probed": false}',
  "GET /api/pairing": "[]",
  "GET /api/settings": "{}",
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
    { name: "signed in", parts: ["account", "choice"], shows: ["The bridge on «signed-in».", "Attic"], buttons: ["Sign out", "Make a plan"] },
    { name: "ending", ...alone, says: { sign: sign("ending") }, shows: words("ending"), without: ["Attic"], buttons: [], polls: 30 },
    { name: "ending, and may be forgotten", ...alone, says: { sign: sign("ending", { mayForget: true, notSaved: true }) }, shows: words("ending"),
      buttons: ["Forget this sign-in"], polls: 30 },
    { name: "signed out after a sign-out", ...alone, says: { sign: sign("signed-out", { reason: "signed-out" }) }, shows: words("signed-out"), buttons: ["Sign in"] },
    { name: "one that cannot be read", ...alone, says: { sign: sign("unavailable", { reason: "file-damaged" }), plan: plan("unavailable"), copy: copy("unavailable") },
      shows: words("unavailable"), without: ["a plan that is", "a copy that is"], buttons: [] },
  ]);
};

S.TestTheCloudPageDrawsEveryStateOfThePlan = async () => {
  const world = new World();
  const [big, short] = [9_000_000_000, 1_000_000_000].map((n) => size(new Tab({ clock: world.clock, net: () => new Promise(() => {}), url: "/", html: input.pages.one.html, sources: input.scripts }), n));
  const told = (state) => [`The bridge on a plan that is «${state}».`, `The bridge after a plan that is «${state}».`];
  const made = ["What was chosen:", "Music", "The bridge on a choice of sources."];
  const there = { parts: ["account", "plan"] };
  const START = ["Sign out", "Copy 312 files", "Choose something else"];
  const ANEW = ["Sign out", "Make a new plan"];
  const compare = (count) => ({ "there-not-compared": { count, bytes: 4096 } });
  await every(world, [
    { name: "none", parts: ["account", "choice"], buttons: ["Sign out", "Make a plan"], without: ["a plan that is"],
      shows: ["What to copy", "Nothing on this bridge is changed or deleted, and no file in your cloud library is replaced.",
        "It shows what would be copied and whether it fits. No music is sent yet: your library is asked by the files' names and sizes which of them it has."] },
    { name: "being made", ...there, says: { plan: making("a") }, buttons: ["Sign out", "Cancel"], polls: 30,
      shows: [...told("making"), "The bridge has found 120 and heard of 100.", ...made] },
    { name: "ready, with room", ...there, says: { plan: ready("a") }, buttons: START, without: ["The bridge on the room.", "What isn't copied"],
      shows: [`312 files, ${big}. Your library has room for them.`, "The bridge on a plan that is «ready».", ...made] },
    { name: "ready for one file", ...there, says: { plan: ready("a", { "to-send": { count: 1, bytes: 2048 } }) }, shows: ["1 file, 2.0 KB. Your library has room for it."],
      buttons: ["Sign out", "Copy 1 file", "Choose something else"] },
    { name: "ready, without the room", ...there, says: { plan: ready("a", SEND, { room: room({ availableBytes: 8_000_000_000, shortBytes: 1_000_000_000 }) }) },
      shows: [`312 files, ${big}. Your library has ${short} too little room for them.`, "The bridge on the room."], buttons: ["Sign out", "Copy 312 files (held)", "Choose something else"] },
    { name: "ready, and the library does not say its room", ...there, says: { plan: ready("a", SEND, { room: room({ availableBytes: undefined }) }) },
      shows: [`312 files, ${big}. The bridge on the room.`], without: ["has room", "too little"], buttons: START },
    { name: "ready, with files to compare", ...there, says: { plan: ready("a", { ...SEND, ...compare(40) }) },
      shows: [`312 files, ${big}.`, "40 files are there already. They are compared, not sent."], without: ["What isn't copied"], buttons: START },
    { name: "ready, with nothing but files to compare", ...there, says: { plan: ready("a", compare(40)) }, without: ["room", "What isn't copied"],
      shows: ["Nothing has to be sent.", "40 files are there already. They are compared, not sent."], buttons: ["Sign out", "Compare 40 files", "Choose something else"] },
    { name: "ready, with one to compare", ...there, says: { plan: ready("a", compare(1)) }, shows: ["1 file is there already. It is compared, not sent."],
      buttons: ["Sign out", "Compare 1 file", "Choose something else"] },
    { name: "ready, with nothing to do", ...there, says: { plan: ready("a", { empty: { count: 3, bytes: 0 } }) }, shows: ["Nothing has to be sent.", "What isn't copied (3)"],
      buttons: ["Sign out", "Choose something else"] },
    { name: "ready, and not all of it", ...there, says: { plan: ready("a", { ...SEND, "not-on-disk": { count: 14, bytes: 0 } }, { complete: false }) },
      shows: ["The bridge on a plan that is «ready».", "What isn't copied (14)"], buttons: START },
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
    ["The plan", "The bridge on a plan that is «ready».", `312 files, ${big}. Your library has room for them.`]);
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
    { name: "none", parts: ["account", "choice"], shows: [], without: ["a copy that is"], buttons: ["Sign out", "Make a plan"] },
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
    { name: "stopped", ...there, says: { plan: plan("stopped", "a", { reason: "other-folders" }), copy: over("stopped", "a", going, left, { reason: "other-folders" }) },
      shows: told("stopped"), without: ["a plan that is"], buttons: ENDED },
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
};

S.TestTheWholeWayOnTheCloudPage = async () => {
  const world = new World();
  const tab = await world.open();
  const stands = async (what, lines) => {
    same(what, screen(tab).split("\n").slice(2), lines); // below the page's name and its one sentence
    await reloaded(world, tab, what);
  };
  const ACCOUNT = "Your library in 1-bit Cloud";
  const library = [ACCOUNT, "Attic", "The bridge on «signed-in».", "[Sign out]"];
  const chosen = ["What was chosen:", "Music", "The bridge on a choice of sources."];
  const shape = [
    "What to copy", "◉ Everything", "○ Albums", "○ Playlists",
    "Nothing on this bridge is changed or deleted, and no file in your cloud library is replaced.",
    "It shows what would be copied and whether it fits. No music is sent yet: your library is asked by the files' names and sizes which of them it has.",
    "[Make a plan]",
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
  await press(world, tab, "Make a plan");
  await stands("a plan being made", [...library, "The plan", "The bridge on a plan that is «making».", "The bridge has found 0 and heard of 0.",
    "The bridge after a plan that is «making».", ...chosen, "[Cancel]"]);
  world.plan = ready("p1", { ...SEND, "there-not-compared": { count: 40, bytes: 4096 }, empty: { count: 2, bytes: 0 } });
  await world.pass(3 * SECOND);
  same("the plan", screen(tab).split("\n").slice(2), [...library, "The plan", `312 files, ${size(tab, 9_000_000_000)}. Your library has room for them.`,
    "40 files are there already. They are compared, not sent.", "The bridge on a plan that is «ready».", ...chosen, "What isn't copied (2)",
    "[Copy 312 files]", "[Choose something else]"]);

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
  same("one request for each press, and none besides", world.sent(), [["sign-in", {}], ["plan", { sources: ["Music"] }], ["copy", { plan: "p1" }]]);
};

// ---- the start ----

const ANOTHER = "there is no plan that holds, or it is another one by now: look at the plan again";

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
  page.press(at(page, "start"));
  await later.settle();
  same("a press in the moment after the exchange starts neither", later.sent(), []);
  later.on["POST copy"] = ({ body }) => (later.copy = copy("running", body.plan));
  await later.pass(SECOND);
  await press(later, page, "Copy 312 files");
  same("one after it starts the one whose figures stand there", later.sent(), [["copy", { plan: "b" }]]);
};

S.TestAPlanThatChangedStartsNothing = async () => {
  for (const [what, now, shows, code] of [
    ["one that no longer holds", { plan: plan("stopped", "a", { reason: "other-folders" }) }, ["Sign out", "Make a new plan"], "cloud_copy_no_plan"],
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
    ["make a plan", { sign: inside() }, "Make a plan", "plan"],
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
  await press(world, tab, "Make a plan");
  await press(world, tab, "Cancel", { detail: 2 });
  same("the second click of a double click presses nothing", world.sent().length, 1);
  button(tab, "Cancel").focus();
  tab.key("Enter", { repeat: true });
  await world.settle();
  same("nor does an Enter that is held down", world.sent().length, 1);
  await enter(world, tab, "Cancel");
  same("a press of its own does", world.sent().map(([path]) => path), ["plan", "plan/cancel"]);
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
      ["the bridge lists the new one", () => ({ plan: "b", group: "empty", files: files(900, 903) }), "That list is of another plan by now."],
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
      same(`${what}: and drawn`, buttons(tab), ["Sign out", "Make a new plan"]);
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
  same("and one of another is thrown away", [rows(tab, "The bridge on copied:").length, seen(box(tab, "The bridge on copied:")).includes("That list is of another plan by now.")], [200, true]);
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
    await press(world, tab, "Make a plan");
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
    world.sign = inside({ libraryName: name, message: `${name} says the bridge.`, next: name });
    await anew(world, tab);
    same("the library's name and the bridge's words as they are", [text(tab, "name"), at(tab, "name").getAttribute("dir"), text(tab, "account-message"), text(tab, "account-next")],
      [name, "auto", `${name} says the bridge.`, name]);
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
  await press(world, tab, "Make a plan");
  same("a refusal", text(tab, "fault"), `Not done. The bridge says: ${bad[0]}. Load this page again to see what is here now.`);
  harmless("a refusal");

  // The library folders' names are in the page that the bridge writes.
  const named = await world.open("/cloud", "named");
  await pickKind(world, named, "sources");
  same("the library folders", ticks(named, "folders"), input.folders.map((name) => `☑ ${name}`));
  await press(world, named, "Make a plan");
  same("and what the page sends of them", world.sent().at(-1), ["plan", { sources: input.folders }]);
};

// ---- what the page does not know ----

S.TestWhatTheCloudPageDoesNotKnow = async () => {
  const world = new World();
  await every(world, [
    { name: "a state of the sign-in", parts: ["account"], says: { sign: sign("dreaming", { code: CODE }) }, shows: ["The bridge on «dreaming».", "The bridge after «dreaming»."],
      without: [CODE], buttons: ["Sign out"], polls: 4 },
    { name: "a state of the plan", parts: ["account", "plan"], says: { plan: plan("simmering", "a") }, buttons: ["Sign out", "Cancel"], polls: 4,
      shows: ["The bridge on a plan that is «simmering».", "The bridge after a plan that is «simmering»."] },
    { name: "a state of the copy", parts: ["account", "copy"], says: { copy: copy("dozing", "a") }, buttons: ["Sign out", "Cancel"], polls: 4, without: ["done,", "bar at"],
      shows: ["The bridge on a copy that is «dozing».", "The bridge after a copy that is «dozing»."] },
    { name: "a reason", parts: ["account", "plan"], says: { plan: plan("stopped", "a", { reason: "moonlight" }) }, buttons: ["Sign out", "Make a new plan"],
      shows: ["The bridge on a plan that is «stopped»."], without: ["moonlight"] },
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
  check("and is not taken for a whole one", seen(at(tab, "plan")).startsWith("The plan\nReady.\nNothing has to be sent."), seen(at(tab, "plan")));
  await draw({ plan: ready(undefined, SEND, { id: undefined }) });
  same("nor has one without its id", buttons(tab), ["Sign out", "Choose something else"]);
  await draw({ plan: ready("a", SEND, { room: undefined }) });
  same("one without its room is not said to fit", text(tab, "plan-sum"), `312 files, ${size(tab, 9_000_000_000)}.`);
  await draw({ plan: plan("making", "a", { choice: { kind: "sources", names: null, message: "" }, next: undefined }) });
  same("one that is being made, without its count", [text(tab, "plan-progress"), buttons(tab)], ["", ["Sign out", "Cancel"]]);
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

  await pickKind(world, tab, "playlists");
  same("the playlists come whole, with a choice and a search of their own", [stands(), at(tab, "search").value], [[130, "130 playlists", "None chosen"], ""]);
  await press(world, tab, "Make a plan");
  same("without a choice nothing is sent, and the page says why", [world.sent(), text(tab, "fault")], [[], "Choose at least one playlist."]);
  tick(tab, "list", "Playlist 7");
  same("until something is chosen", text(tab, "fault"), "");
  await pickKind(world, tab, "albums");
  same("the albums are still chosen", at(tab, "chosen-title").textContent, "3 chosen");
  await press(world, tab, "Make a plan");
  same("a plan is asked for of what is chosen, by its ids", world.sent(), [["plan", { albums: [3, 149, 5].map((n) => album(n).id) }]]);

  // One library folder, and several.
  const other = new World({ sign: inside() });
  other.on["POST plan"] = () => (other.plan = making("a"));
  const one = await other.open();
  same("one library folder needs no list", rendered(at(one, "folders")), false);
  await press(other, one, "Make a plan");
  other.plan = plan("none");
  const two = await other.open("/cloud", "two");
  same("several are listed, each ticked", seen(at(two, "folders")), "Library folders\n☑ Music\n☑ Archive");
  two.press('input[value="Music"]');
  await press(other, two, "Make a plan");
  same("what stays ticked is copied", other.sent().map(([, body]) => body), [{ sources: ["Music"] }, { sources: ["Archive"] }]);
  other.plan = plan("none");
  const neither = await other.open("/cloud", "two");
  for (const it of at(neither, "folders").querySelectorAll("input")) neither.press(it);
  await press(other, neither, "Make a plan");
  same("none of them is no choice", [other.sent().length, text(neither, "fault")], [2, "Choose at least one library folder."]);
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
  await press(world, tab, "Make a plan");
  same("and planned", world.sent(), [["plan", { albums: [last.id] }]]);
  same("the address has done its part then", tab.location.href, "http://127.0.0.1:7789/cloud");

  world.plan = plan("none");
  const gone = await world.open("/cloud?album=00000000000000ff");
  same("one that is not there is said, and nothing is chosen", [text(gone, "wanted"), at(gone, "chosen-title").textContent], ["The album that this page's address names isn't here.", "None chosen"]);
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
  const slow = world.hold(`GET ${ALBUMS}/${last.id}`);
  const late = await world.open(`/cloud?album=${last.id}`);
  await pickKind(world, late, "playlists");
  await slow.go();
  same("one that is found too late says nothing under another choice", [at(late, "chosen-title").textContent, text(late, "wanted")], ["None chosen", ""]);

  // Beside a plan that is ready an address means another choice. Beside a copy that goes on
  // it has to wait, and is forgotten.
  world.plan = ready("a");
  const beside = await world.open(`/cloud?album=${last.id}`);
  same("beside a plan", [parts(beside), at(beside, "chosen-title").textContent], [["account", "choice"], "1 chosen"]);
  world.copy = copy("running", "a");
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

  // And while a press is out.
  world.on["POST copy/pause"] = () => (world.copy = copy("pausing", "a"));
  const press_ = world.hold("POST copy/pause");
  await press(world, tab, "Pause");
  tab.look(true);
  await press_.go();
  same("nor does a press's", await minute(), [0, true]);
  tab.look(false);
  await world.settle();

  // A page that the browser brings back from its store, as it does for its Back button.
  const before = world.log.length;
  tab.place.dispatchEvent({ type: "pageshow", persisted: true });
  await world.settle();
  same("a page that the browser kept is read anew at once", world.asked("GET status", before), 1);
};

S.TestLeavingTheCloudPageAndComingBack = async () => {
  const world = new World({ sign: inside(), plan: ready("a"), copy: copy("running", "a") });
  const tab = await world.open();
  const ears = (of) => [of.document, of.place].map((place) => place.listening().length);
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
  await go(input.other);
  await search.go();
  same("nor does a list", [screen(tab), clocks(tab)], [screen(other), own[1]]);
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
    same("one that is resumed meanwhile", [world.sent(), buttons(tab)], [[["copy/resume", {}]], ["Sign out", "Pause", "Cancel"]]);
  }
  {
    const [world, tab] = await begin({ copy: copy("pausing", "a") });
    world.on["POST copy/cancel"] = () => (world.copy = copy("cancelling", "a"));
    tab.yes = false;
    await press(world, tab, "Cancel");
    same("a cancel asks first", [tab.asked, world.sent()], [["Cancel the copy? What was copied stays in your library in 1-bit Cloud."], []]);
    tab.yes = true;
    await press(world, tab, "Cancel");
    same("one that is cancelled meanwhile", [world.sent(), text(tab, "copy-message"), buttons(tab)], [[["copy/cancel", {}]], on("cancelling"), ["Sign out"]]);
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
    same(`beside ${what} it asks nothing`, [tab.asked, world.sent().length], [[], 1]);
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
    }
  }
};

S.TestEveryRefusalOfAPressIsSaid = async () => {
  for (const [route, part, words, says, codes] of [
    ["sign-in", "account", "Sign in", {}, [[409, "cloud_copy_taken"], [503, "cloud_copy_unavailable"]]],
    ["sign-out", "account", "Sign out", { sign: inside() }, [[503, "cloud_copy_unavailable"], [500, "internal"]]],
    ["sign-out", "account", "Forget this sign-in", { sign: sign("ending", { mayForget: true }) }, [[409, "cloud_copy_not_ending"]]],
    ["plan", "choice", "Make a plan", { sign: inside() }, [[409, "cloud_copy_not_signed_in"], [409, "cloud_copy_planning"], [409, "cloud_copy_copying"],
      [400, "bad_request"], [400, "bad-json"], [403, "cross_origin"]]],
    ["plan/cancel", "plan", "Cancel", { sign: inside(), plan: making("a") }, [[409, "cloud_copy_not_signed_in"]]],
    ["copy", "plan", "Copy 312 files", { sign: inside(), plan: ready("a") }, [[409, "cloud_copy_not_signed_in"], [409, "cloud_copy_no_plan"], [409, "cloud_copy_no_room"],
      [409, "cloud_copy_nothing_to_copy"], [409, "cloud_copy_planning"], [409, "cloud_copy_copying"], [500, "internal"]]],
    ["copy/pause", "copy", "Pause", { sign: inside(), copy: copy("running", "a") }, [[409, "cloud_copy_no_copy"]]],
    ["copy/resume", "copy", "Resume", { sign: inside(), copy: copy("paused", "a") }, [[409, "cloud_copy_not_paused"], [409, "cloud_copy_no_copy"]]],
    ["copy/cancel", "copy", "Cancel", { sign: inside(), copy: copy("running", "a") }, [[409, "cloud_copy_no_copy"]]],
  ]) {
    for (const [status, code] of codes) {
      const world = new World(says);
      const tab = await world.open();
      await world.pass(SECOND);
      world.on[`POST ${route}`] = () => refuse(status, code);
      const from = world.log.length;
      await press(world, tab, words);
      const line = `Not done. The bridge says: the bridge on ${code}.`;
      const what = `${words}, ${code}`;
      same(`${what}: said in the bridge's words, in its part`, [text(tab, "fault"), at(tab, "fault").closest("section").id], [line, `cloud-${part}`]);
      same(`${what}: read aloud`, tab.spoken, [line]);
      same(`${what}: a read follows, and no second press`, world.routes(from), [`POST ${route}`, "GET plan", "GET copy", "GET status"]);
      await world.pass(5 * SECOND);
      same(`${what}: it stays while nothing changes`, text(tab, "fault"), line);
      check(`${what}: the button can be pressed again, and has the focus`, !button(tab, words).disabled && tab.focused === button(tab, words), [buttons(tab), focus(tab)]);
      await press(world, tab, words);
      same(`${what}: the next press says it again`, [text(tab, "fault"), tab.spoken], [line, [line, line]]);
    }
  }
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
    const stood = tab.$("#cloud").querySelectorAll("p");
    const from = world.log.length;
    await world.pass(ms);
    if (world.routes(from).length === 0) await anew(world, tab);
    const stand = tab.$("#cloud").querySelectorAll("p");
    check(`${what}: the focus stays, and so does what stood there`, had && tab.focused === had && stood.length === stand.length && stood.every((p, i) => stand[i] === p), focus(tab));
  };
  button(tab, "Cancel").focus();
  await stays("the code");
  world.sign = inside();
  await world.pass(2 * SECOND);
  same("a button that says something else by now keeps it", focus(tab), "cloud-sign");

  // What goes away hands the focus to the heading of the next part.
  world.on["POST plan"] = () => (world.plan = making("a", 1, 0));
  await enter(world, tab, "Make a plan");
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
  world.sign = sign("waiting", { reason: "code-expired", message: "It has run out." });
  await says("that it has", 2 * SECOND, ["It has run out. The bridge after «waiting»."]);
  world.sign = inside();
  await says("the end of the sign-in", 2 * SECOND, ["The bridge on «signed-in»."]);

  world.on["POST plan"] = () => (world.plan = making("a", 0, 0));
  await press(world, tab, "Make a plan");
  same("a plan that is being made", aloud(), both("a plan that is «making»"));
  for (let n = 1; n < 20; n++) {
    world.plan = making("a", 100 * n, 50 * n);
    await world.pass(2 * SECOND);
  }
  check("whose count goes on", text(tab, "plan-progress").includes("1900"), text(tab, "plan-progress"));
  same("and is never read aloud", aloud(), []);
  world.plan = ready("a", { ...SEND, "there-not-compared": { count: 2, bytes: 4096 } });
  await says("its figures, once they stand", 3 * SECOND, [`312 files, ${size(tab, 9_000_000_000)}. Your library has room for them. 2 files are there already. They are compared, not sent.`]);
  await anew(world, tab);
  same("and once only", aloud(), []);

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
  world.copy = over("finished", "a", { copied: { count: 312, bytes: 4096 } });
  await says("its end", 15 * SECOND, both("a copy that is «finished»"));
  await press(world, tab, "Copy something else");
  await says("nothing of what one does oneself", MINUTE, []);
};

// ---- the run ----

try {
  if (!S[scenario]) throw new Error(`there is no scenario ${scenario}`);
  await S[scenario]();
} catch (err) {
  check("the scenario ran to its end", false, String(err?.stack || err));
}
check("nothing went wrong on the page, and every answer was one that the bridge can give", faults.length === 0, faults.slice(0, 5));
process.stdout.write(JSON.stringify(R) + "\n", () => process.exit(0));
