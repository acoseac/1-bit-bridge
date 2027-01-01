// The player bar's output under node (B634, PR 2): the SHIPPED output.js,
// format.js and, for the cases that need them, audio.js and nowplaying.js
// over a DOM model, driven scenario by scenario. Each scenario reports named
// checks; player_output_bar_test.go runs one scenario a test and fails it on
// any check that failed, or on too few checks (a scenario that stopped
// checking anything).
//
//   node bar_harness.mjs <player module directory URL> <scenario> [app.js's controls]
//
// Every race is made by holding a request (hold), never by a timer: a held
// request answers when the scenario lets it go. The script after the scenario,
// where its Go test hands one over, is app.js's setDisabled and its
// publication on window, cut from the shipped app.js (sharedControls); a
// scenario that wires no controls reads its own input there (process.argv[4]).

const [, , dirURL, scenarioName, controlsScript] = process.argv;
const R = { pass: [], fail: [], log: [] };
const check = (name, cond, detail) => {
  if (cond) R.pass.push(name);
  else R.fail.push({ name, detail: detail === undefined ? "" : JSON.stringify(detail) });
};
// The clock's own timers, which a case that holds audio.js's (longTimers)
// leaves to settle.
const realTimeout = globalThis.setTimeout;
const realClear = globalThis.clearTimeout;
const settle = async () => { for (let i = 0; i < 12; i++) await new Promise((r) => realTimeout(r, 0)); };

// ---- The page the modules see (enough for import, then each case's own) ----

const listenersOf = new Map();
const winTarget = {
  addEventListener(type, fn) { (listenersOf.get(type) || listenersOf.set(type, []).get(type)).push(fn); },
  removeEventListener() {},
  dispatchEvent(e) { for (const fn of listenersOf.get(e.type) || []) fn(e); return true; },
};
globalThis.window = Object.assign(winTarget, { location: { pathname: "/", search: "", href: "http://x/", origin: "http://x" } });
globalThis.location = globalThis.window.location;
const store = new Map();
globalThis.sessionStorage = {
  getItem: (k) => (store.has(k) ? store.get(k) : null),
  setItem: (k, v) => { store.set(k, String(v)); },
  removeItem: (k) => { store.delete(k); },
};

const { createOutput, listen, installOutput, PHASE, WORDS, ROUTES, CLOCK_HEADER, OUTPUT_KEY, OP_KEY, opKey, READ_BACK_MS, REQUEST_MS, SAMPLE_RETRY_MS, QUEUE_RETRY_MS, START_WAIT_MS } =
  await import(new URL("output.js", dirURL));
const { playFor } = await import(new URL("format.js", dirURL));

// ---- Fakes ----

const E1 = "e1".repeat(16);
const E2 = "e2".repeat(16);
const T0 = Date.parse("2026-11-23T10:00:00.000Z");

function clock(start = T0) {
  const c = { t: start, mono: 1000 };
  c.now = () => c.t;
  c.perf = () => c.mono;
  c.advance = (ms) => { c.t += ms; c.mono += ms; };
  c.jump = (ms) => { c.t += ms; };
  return c;
}

function gate() {
  let open;
  const p = new Promise((r) => { open = r; });
  return { p, open };
}

// server is a fake console: each route answers from a handler, which can
// hold the answer until the scenario lets it go; every request is logged.
function server(c) {
  const log = [];
  const handlers = [];
  const s = {
    log,
    order: [],
    on(method, path, fn) { handlers.unshift({ method, path, fn }); return s; },
    posts(path) { return log.filter((e) => e.method === "POST" && (!path || e.path === path)); },
    gets(path) { return log.filter((e) => e.method === "GET" && e.path === path); },
    async fetch(url, init = {}) {
      const method = init.method || "GET";
      const [path, query] = url.split("?");
      const body = init.body ? JSON.parse(init.body) : null;
      const e = { method, path, query: new URLSearchParams(query || ""), body, at: c.now() };
      log.push(e);
      s.order.push(`fetch ${method} ${path}`);
      const h = handlers.find((x) => x.method === method && x.path === path);
      if (!h) throw new TypeError("no route");
      const res = await h.fn(e);
      if (res === "lost") throw new TypeError("the connection was lost");
      return response(res, () => { e.reads = (e.reads || 0) + 1; });
    },
  };
  return s;
}

// response is an answer whose body's every read is counted on its request's
// log entry (reads).
function response({ status = 200, body = null, headers = {} }, read = () => {}) {
  const lower = Object.fromEntries(Object.entries(headers).map(([k, v]) => [k.toLowerCase(), v]));
  return {
    ok: status >= 200 && status < 300,
    status,
    headers: { get: (n) => lower[n.toLowerCase()] ?? null },
    json: async () => {
      read();
      if (body === "malformed") throw new SyntaxError("not JSON");
      return body;
    },
  };
}

// pub is a publication's state, PlayerState's shape, with defaults: as the
// publisher's commandsOf, a queue that holds no entry offers nothing that
// starts a session (play, next, previous, index).
function pub(o = {}) {
  return {
    epoch: E1, revision: 1, at: new Date(T0).toISOString(), running: true, why: "", offered: true, offeredWhy: "",
    transport: "stopped", starting: false, pending: "", hold: "none", release: { state: "confirmed" },
    commands: ["stop", "pause", "repeat", "replace", "append", "delete", ...((o.length ?? 0) > 0 ? ["play", "next", "previous", "index"] : [])],
    silent: true, tone: false, generation: "0123456789abcdef.1", token: 1, length: 0, queueRev: 1, selected: 0,
    repeat: false, track: null, anchor: null, signal: null, seek: false, lastStop: { reason: "", entry: 0 },
    lastAttempt: { seq: 0, failed: false, busy: false, denied: false }, operations: [], ...o,
  };
}

const playing = (o = {}) => pub({
  transport: "playing", silent: false, length: 3, selected: 11, seek: true,
  track: { entry: 11, path: "Album/01 A.flac", named: true, title: "A", artist: "Artist", album: "Album", codec: "FLAC", bits: 24, rateHz: 96000, channels: 2, duration: 300 },
  anchor: { id: 4, occurrence: 1, entry: 11, seconds: 10, at: new Date(T0).toISOString(), advancing: true },
  commands: ["stop", "pause", "repeat", "replace", "append", "delete", "play", "next", "previous", "index", "seek"],
  ...o,
});

// The bridge's pick's reason once the bridge has said it offers no player (B1096).
const WITHDRAWN = "The bridge offers no player now";

// browser is the web player as the switch needs it, every call recorded in
// the server's order beside the requests.
function browser(s, o = {}) {
  const b = {
    calls: [],
    queue: o.queue === undefined ? [{ path: "Album/01 A.flac", title: "A" }, { path: "Album/02 B.flac", title: "B" }] : o.queue,
    note(x) { b.calls.push(x); s.order.push(`browser.${x}`); },
    handover() {
      b.note("handover");
      return { queue: b.queue, index: o.index ?? 1, playing: o.playing ?? true, position: o.position ?? 42, pcm: o.pcm ?? true };
    },
    hasQueue() { return b.queue.length > 0; },
    suspend() { b.note("suspend"); },
    resume(h) { b.note("resume"); b.resumed = h; },
    take(h, play) { b.note(`take:${play}`); b.taken = h; },
    start() { b.note("start"); },
    mediaSession(active) { b.calls.push(`session:${active}`); },
  };
  return b;
}

let tabCounter = 0;
function env(s, c, b, storage) {
  return {
    fetch: (u, i) => s.fetch(u, i),
    storage: storage || sessionStorage,
    random: (bytes) => { tabCounter += 1; for (let i = 0; i < bytes.length; i++) bytes[i] = (tabCounter * 31 + i) & 0xff; },
    now: c.now,
    perf: c.perf,
    browser: b,
  };
}

// storageOf is a session storage of its own over m, as a copy of a tab
// gets: what one writes the other never reads (R8).
function storageOf(m) {
  return {
    getItem: (k) => (m.has(k) ? m.get(k) : null),
    setItem: (k, v) => { m.set(k, String(v)); },
    removeItem: (k) => { m.delete(k); },
  };
}

// stored is session storage's record of operations not yet resolved, as
// round 2 keeps them: the document's identity, and each operation by its
// epoch, its tab and its count (R7).
function stored(tab, seq, list) {
  const pending = {};
  for (const p of list) pending[opKey(p.epoch, p.tab, p.seq)] = { kind: "", handover: null, ...p };
  return JSON.stringify({ tab, seq, pending });
}

// pendingIn is what a storage holds of operations not yet resolved.
function pendingIn(m) {
  try { return Object.keys(JSON.parse(m.get(OP_KEY) || "{}").pending || {}); } catch { return null; }
}

// rig is one tab: a fresh session storage (unless keep, or one of its own),
// a console, a clock, a browser and the output over them, its GET now
// answering the latest state the scenario set with the clock at send.
function rig(o = {}) {
  if (!o.keep && !o.storage) store.clear();
  if (o.output) (o.storage || sessionStorage).setItem(OUTPUT_KEY, o.output);
  const c = clock();
  const s = server(c);
  const b = browser(s, o.browser || {});
  const r = { c, s, b, latest: o.latest || pub(), queueAnswer: null };
  s.on("GET", ROUTES.now, async () => ({ status: 200, body: r.latest, headers: { [CLOCK_HEADER]: new Date(c.now()).toISOString() } }));
  s.on("GET", ROUTES.queue, async () => r.queueAnswer || ({ body: { epoch: r.latest.epoch, readAt: r.latest.revision, queueRev: r.latest.queueRev, token: 1, selected: r.latest.selected, entries: [] } }));
  r.out = createOutput(env(s, c, b, o.storage));
  r.serial = 0;
  r.open = () => { r.serial += 1; r.out.streamOpen(r.serial); };
  r.frame = (st) => r.out.frame(JSON.stringify(st), r.serial);
  r.v = () => r.out.view();
  return r;
}

// started is a rig on the stream with its first frame and its clock sampled.
async function started(o = {}) {
  const r = rig(o);
  r.open();
  r.frame(r.latest);
  await settle();
  return r;
}

const answer = (record, st, status) => ({
  status: status || (record.status === "done" ? 200 : (record.status === "running" ? 202 : 409)),
  body: { record, player: JSON.stringify(st), ...(record.status === "done" || record.status === "running" ? {} : { error: record.error || record.status }) },
});

const rec = (r, o = {}) => ({ tab: r.out.identity().tab, seq: r.out.identity().seq, kind: "transport", status: "done", effect: "some", sent: 1, of: 1, last: "ok", release: "none", ...o });

// ---- Scenarios ----

const S = {};

S.TestAStaleCommandRereadsAndNeverReplays = async () => {
  const r = await started({ output: "bridge", latest: playing({ revision: 5, queueRev: 3 }) });
  const before = r.s.gets(ROUTES.queue).length;
  const newer = playing({ revision: 7, queueRev: 6, generation: "0123456789abcdef.9" });
  r.s.on("POST", ROUTES.transport, async () => { r.latest = newer; return answer(rec(r, { status: "refused", error: "stale", effect: "none", last: "conflict" }), newer); });
  await r.out.command("next");
  await settle();
  check("the stale answer's state taken", r.v().state.revision === 7, r.v().state.revision);
  check("the queue read again for the newer queueRev", r.s.gets(ROUTES.queue).length > before);
  check("the command sent once, never again", r.s.posts(ROUTES.transport).length === 1, r.s.posts(ROUTES.transport).length);
  check("the bar says the player changed", r.v().line === WORDS.stale, r.v().line);
};

S.TestAPartialReplaceIsShownAsItIs = async () => {
  const r = await started({ output: "bridge" });
  const after = pub({ revision: 9, length: 5, queueRev: 9 });
  r.s.on("POST", ROUTES.replace, async (e) => answer(rec(r, { kind: "replace", status: "changed", sent: 4, of: 12, entries: [21, 22, 23], last: "ok" }), after));
  await r.out.replace({ album: "a1" }, { start: 0, play: true });
  await settle();
  check("the partial edit shown as it is", r.v().line === "The queue changed while the console was replacing it: it holds 3 of the 10 tracks, and the player is stopped", r.v().line);
  check("nothing rolled back or sent again", r.s.log.filter((e) => e.method === "POST").length === 1, r.s.posts());
  check("the state as it is", r.v().state.revision === 9 && r.v().phase === PHASE.bridge, r.v().phase);
};

S.TestAnUnconfirmedOperationClearsOnlyOnItsRecord = async () => {
  const r = await started({ output: "bridge", latest: playing({ revision: 3 }) });
  r.s.on("POST", ROUTES.transport, async () => "lost");
  r.s.on("GET", ROUTES.operation, async () => ({ body: { epoch: E1, revision: 4, record: rec(r, { status: "running", sent: 1 }) } }));
  await r.out.command("pause");
  await settle();
  check("unconfirmed once the answer is lost", r.v().phase === PHASE.unconfirmed, r.v().phase);
  r.frame(playing({ revision: 4, transport: "paused", silent: true }));
  await settle();
  check("still unconfirmed after a change that looks like the command's", r.v().phase === PHASE.unconfirmed, r.v().phase);
  const id = r.out.identity();
  r.frame(playing({ revision: 5, transport: "paused", operations: [{ tab: id.tab, seq: id.seq, kind: "transport", command: "pause", status: "done", effect: "some", sent: 1, of: 1, last: "ok", release: "none" }] }));
  await settle();
  check("cleared on its record", r.v().phase === PHASE.bridge, r.v().phase);
  check("never sent again", r.s.posts(ROUTES.transport).length === 1, r.s.posts(ROUTES.transport).length);
};

S.TestAReloadedTabFindsItsOperation = async () => {
  store.clear();
  const old = "ab".repeat(16);
  store.set(OUTPUT_KEY, "bridge");
  store.set(OP_KEY, stored(old, 3, [{ tab: old, seq: 3, epoch: E1, role: "command" }]));
  const r = rig({ keep: true, latest: playing({ revision: 6 }) });
  r.s.on("GET", ROUTES.operation, async (e) => ({ body: { epoch: E1, revision: 6, record: { tab: e.query.get("tab"), seq: Number(e.query.get("seq")), kind: "transport", status: "done", effect: "some", sent: 1, of: 1, last: "ok", release: "none" } } }));
  check("unconfirmed at boot with an operation inherited", r.v().phase === PHASE.unconfirmed, r.v().phase);
  check("a tab identity of its own", r.out.identity().tab !== old && /^[0-9a-f]{32}$/.test(r.out.identity().tab), r.out.identity());
  r.open();
  r.frame(r.latest);
  await settle();
  const rb = r.s.gets(ROUTES.operation)[0];
  check("its operation read back by the inherited identity", rb && rb.query.get("tab") === old && rb.query.get("seq") === "3" && rb.query.get("epoch") === E1, rb && rb.query.toString());
  check("resolved by its record", r.v().phase === PHASE.bridge, r.v().phase);
};

S.TestTheSwitchToTheBridgeStopsTheBrowserFirst = async () => {
  const r = await started({});
  r.s.on("POST", ROUTES.replace, async () => answer(rec(r, { kind: "replace", status: "done" }), playing({ revision: 4 })));
  await r.out.pick("bridge");
  await settle();
  const o = r.s.order.filter((x) => x.startsWith("browser.") || x === `fetch POST ${ROUTES.replace}`);
  check("the handover read, the browser stopped, then the request", JSON.stringify(o.slice(0, 3)) === JSON.stringify(["browser.handover", "browser.suspend", `fetch POST ${ROUTES.replace}`]), o);
  check("on the bridge once done", r.v().phase === PHASE.bridge && r.v().output === "bridge", r.v().phase);
};

S.TestTheSwitchToTheBrowserStartsItOnlyOnSilence = async () => {
  const r = await started({ output: "bridge", latest: playing({ revision: 3 }) });
  const g = gate();
  const st = pub({ revision: 5, transport: "paused", silent: true });
  const handover = { tracks: [{ id: "x1", path: "Album/01 A.flac", track: { path: "Album/01 A.flac", title: "A" } }, { id: "x2", path: "Album/02 B.flac", track: { path: "Album/02 B.flac", title: "B" } }], selected: 1, position: 61, playing: true };
  r.s.on("POST", ROUTES.switchOut, async () => { await g.p; return answer(rec(r, { kind: "switch-out", status: "done", silence: 5, handover }), st); });
  const p = r.out.pick("browser");
  await settle();
  r.frame(pub({ revision: 4, transport: "paused", silent: true }));
  await settle();
  check("nothing started while the barrier has not answered", !r.b.calls.some((x) => x.startsWith("take") || x === "start" || x === "resume"), r.b.calls);
  check("the bar says it is moving", r.v().phase === PHASE.toBrowser, r.v().phase);
  g.open();
  await p;
  await settle();
  check("the browser takes the bridge's queue on the barrier's done, playing", r.b.calls.includes("take:true") && r.b.taken?.index === 1 && r.b.taken?.position === 61, [r.b.calls, r.b.taken]);
  check("this browser chosen", r.v().output === "browser" && r.v().phase === PHASE.browser, r.v().phase);
};

S.TestARefusalOrAPausesSuccessIsNotSilence = async () => {
  {
    const r = await started({ output: "bridge", latest: playing({ revision: 3 }) });
    r.s.on("POST", ROUTES.switchOut, async () => answer(rec(r, { kind: "switch-out", status: "refused", error: "check", effect: "some", last: "maintenance" }), pub({ revision: 4, silent: true, hold: "check" })));
    await r.out.pick("browser");
    await settle();
    check("a refused barrier starts nothing, whatever its publication reads", !r.b.calls.some((x) => x.startsWith("take") || x === "start" || x === "resume"), r.b.calls);
    check("the check's words", r.v().line === "The DSD check is playing on the DAC: Stop ends it" && r.v().phase === PHASE.bridge, r.v().line);
  }
  {
    const r = await started({ output: "bridge", latest: playing({ revision: 3, transport: "releasing", pending: "play" }) });
    r.s.on("POST", ROUTES.switchOut, async () => answer(rec(r, { kind: "switch-out", status: "changed", effect: "some", sent: 3, of: 3, last: "ok" }), playing({ revision: 6 })));
    await r.out.pick("browser");
    await settle();
    check("a Pause that succeeded beside a play that followed it starts nothing", !r.b.calls.some((x) => x.startsWith("take") || x === "start" || x === "resume"), r.b.calls);
    check("the bar says the bridge went on playing", r.v().line === WORDS.wentOn && r.v().output === "bridge", r.v().line);
  }
};

S.TestAnUnknownSwitchNeverStartsTheBrowser = async () => {
  {
    const r = await started({});
    const g = gate();
    r.s.on("POST", ROUTES.replace, async () => "lost");
    r.s.on("GET", ROUTES.operation, async (e) => { await g.p; return { body: { epoch: E1, revision: 5, record: { tab: e.query.get("tab"), seq: Number(e.query.get("seq")), kind: "replace", status: "unknown", effect: "unknown", sent: 2, of: 4, last: "closed", release: "none" } } }; });
    await r.out.pick("bridge");
    await settle();
    check("to the bridge, lost: unconfirmed and the browser stopped", r.v().phase === PHASE.unconfirmed && !r.b.calls.includes("resume"), [r.v().phase, r.b.calls]);
    g.open();
    await settle();
    check("to the bridge, unknown read back: the browser never resumes", !r.b.calls.includes("resume") && !r.b.calls.includes("start") && r.v().output === "bridge", [r.b.calls, r.v().output]);
  }
  {
    const r = await started({ output: "bridge", latest: playing({ revision: 3 }) });
    r.s.on("POST", ROUTES.switchOut, async () => "lost");
    await r.out.pick("browser");
    await settle();
    check("to the browser, lost: unconfirmed", r.v().phase === PHASE.unconfirmed, r.v().phase);
    // A restart: the new epoch's first frame makes the outcome unknown.
    r.out.streamError(r.serial);
    r.open();
    r.frame(pub({ epoch: E2, revision: 1 }));
    await settle();
    check("to the browser, a new epoch: nothing started, the pick to make again", !r.b.calls.some((x) => x.startsWith("take") || x === "start" || x === "resume") && r.v().phase === PHASE.bridge && r.v().line === WORDS.pickAgain, [r.b.calls, r.v().phase, r.v().line]);
  }
};

S.TestARefusalThatChangedNothingLetsTheBrowserPlayOnOnlyBesideSilence = async () => {
  {
    const r = await started({});
    r.s.on("POST", ROUTES.replace, async () => answer(rec(r, { kind: "replace", status: "refused", error: "stale", effect: "none", sent: 1, of: 4, last: "conflict" }), pub({ revision: 4, silent: true })));
    r.s.on("POST", ROUTES.switchOut, async (e) => answer(rec(r, { kind: "switch-out", status: "done", silence: 6 }), pub({ revision: 6, silent: true })));
    await r.out.pick("bridge");
    await settle();
    const so = r.s.posts(ROUTES.switchOut)[0];
    check("beside silence the browser's resume goes through the barrier, take false", so && so.body.take === false, so && so.body);
    check("and resumes on its done, at the position it read", r.b.calls.includes("resume") && r.b.resumed?.position === 42 && r.v().output === "browser", [r.b.calls, r.b.resumed]);
  }
  {
    const r = await started({});
    r.s.on("POST", ROUTES.replace, async () => answer(rec(r, { kind: "replace", status: "refused", error: "stale", effect: "none", sent: 1, of: 4, last: "conflict" }), playing({ revision: 4 })));
    await r.out.pick("bridge");
    await settle();
    check("beside a bridge that plays no barrier is sent", r.s.posts(ROUTES.switchOut).length === 0, r.s.posts());
    check("and the browser stays stopped, the bar saying so", !r.b.calls.includes("resume") && r.v().line === WORDS.bridgePlaying && r.v().output === "browser", [r.b.calls, r.v().line]);
  }
};

S.TestThePositionCarriesOverForPCM = async () => {
  {
    const r = await started({ browser: { position: 42, pcm: true, index: 1, playing: true } });
    r.s.on("POST", ROUTES.replace, async () => answer(rec(r, { kind: "replace", status: "done" }), playing({ revision: 4 })));
    await r.out.pick("bridge");
    await settle();
    const b = r.s.posts(ROUTES.replace)[0]?.body;
    check("PCM: the replace carries its whole seconds, its track and play", b && b.position === 42 && b.start === 1 && b.play === true && b.tracks.length === 2, b);
  }
  {
    const r = await started({ browser: { position: 42, pcm: false, index: 0, playing: true } });
    r.s.on("POST", ROUTES.replace, async () => answer(rec(r, { kind: "replace", status: "done" }), playing({ revision: 4 })));
    await r.out.pick("bridge");
    await settle();
    const b = r.s.posts(ROUTES.replace)[0]?.body;
    check("DSD: no position, the track plays from its start", b && b.position === undefined, b);
  }
};

// anchored is a rig on the bridge whose state is an advancing anchor at T0,
// 10 s in, its clock sampled at T0 + 2 s (no skew).
async function anchored() {
  const r = rig({ output: "bridge", latest: playing({ revision: 5 }) });
  r.c.advance(2000);
  r.open();
  r.frame(r.latest);
  await settle();
  return r;
}

S.TestTheBarsPositionHoldsThroughARepeatChange = async () => {
  const r = await anchored();
  check("sampled", r.v().sampled);
  const p0 = r.out.position();
  check("the anchor's position at the sample", Math.abs(p0 - 12) < 0.01, p0);
  r.c.advance(5000);
  r.frame(playing({ revision: 6, repeat: true }));
  await settle();
  const p = r.out.position();
  check("a repeat change moves no position", Math.abs(p - 17) < 0.01, p);
};

S.TestTheBarsPositionHoldsThroughAQueueUpdate = async () => {
  const r = await anchored();
  r.c.advance(5000);
  r.frame(playing({ revision: 6, queueRev: 6, length: 4 }));
  await settle();
  const p = r.out.position();
  check("a queue update moves no position", Math.abs(p - 17) < 0.01, p);
};

S.TestTheBarsPositionHoldsAcrossAReconnection = async () => {
  const r = await anchored();
  r.c.advance(5000);
  r.out.streamError(r.serial);
  r.open();
  r.frame(playing({ revision: 5 }));
  await settle();
  const p = r.out.position();
  check("sampled again on the new connection", r.v().sampled);
  check("a reconnection's first frame carries the anchor, the position goes on", Math.abs(p - 17) < 0.01, p);
};

S.TestANewEpochWinsAndAnOldOneIsDropped = async () => {
  const r = await started({ output: "bridge", latest: playing({ revision: 9 }) });
  r.out.streamError(r.serial);
  r.open();
  r.latest = pub({ epoch: E2, revision: 2 });
  r.frame(r.latest);
  await settle();
  check("the new epoch taken from the connection's first frame", r.v().state.epoch === E2 && r.v().state.revision === 2, r.v().state);
  r.frame(playing({ epoch: E1, revision: 30 }));
  r.s.on("POST", ROUTES.transport, async () => answer(rec(r, { status: "done" }), playing({ epoch: E1, revision: 31 })));
  await r.out.command("stop");
  await settle();
  check("an older epoch's state dropped, by frame or by answer", r.v().state.epoch === E2, r.v().state.epoch);
};

S.TestAHoldNeverWipesTheView = async () => {
  const r = await started({ output: "bridge", latest: playing({ revision: 3 }) });
  r.frame(playing({ revision: 4, hold: "check", commands: ["stop"] }));
  await settle();
  const v = r.v();
  check("the track kept through the hold", v.state && v.state.track && v.state.track.title === "A", v.state && v.state.track);
  check("only Stop enabled, the hold said", v.commands.has("stop") && !v.commands.has("play") && !v.canPick, [...v.commands]);
  check("the bar stays on the bridge", v.output === "bridge" && v.phase === PHASE.bridge, v.phase);
};

S.TestReturningEligibilityShowsTheActualState = async () => {
  const r = await started({ output: "bridge", latest: pub({ revision: 3, offered: false, offeredWhy: "device_missing", transport: "stopped" }) });
  r.frame(playing({ revision: 4 }));
  await settle();
  const v = r.v();
  check("back, it shows what plays, never a prescribed stopped", v.state.transport === "playing" && v.state.track?.title === "A", v.state.transport);
  check("and sends nothing", r.s.log.filter((e) => e.method === "POST").length === 0, r.s.posts());
};

S.TestTheBarKeepsTheViewWhileTheBridgeIsUnavailable = async () => {
  const r = await started({ output: "bridge", latest: playing({ revision: 3 }) });
  r.frame(playing({ revision: 4, offered: false, offeredWhy: "device_missing", transport: "stopped", commands: ["stop", "pause", "repeat", "replace", "append", "delete"] }));
  await settle();
  const v = r.v();
  check("the bar stays on the bridge's view", v.output === "bridge" && v.phase === PHASE.bridge && v.state.track?.title === "A", v.phase);
  check("its word for the DAC away", v.pickWhy === "The DAC is not connected", v.pickWhy);
  check("only the commands the engine takes", !v.commands.has("play") && v.commands.has("stop"), [...v.commands]);
};

S.TestTheBridgesReturnPlaysNothing = async () => {
  const r = await started({ output: "bridge", latest: pub({ revision: 3, length: 2 }) });
  r.frame(pub({ revision: 4, offered: false, offeredWhy: "device_missing", length: 2 }));
  r.frame(pub({ revision: 5, offered: true, length: 2 }));
  await settle();
  check("the DAC back, nothing is sent", r.s.log.filter((e) => e.method === "POST").length === 0, r.s.posts());
  check("and the bar shows the player stopped as published", r.v().state.transport === "stopped" && r.v().canPick, r.v().state.transport);
};

S.TestRowsFollowTheChosenOutput = async () => {
  // A page, so this browser's decoder is asked as the queue asks it.
  page();
  const pcm = { path: "A/01.flac", codec: "FLAC", rateHz: 96000, play: { kind: "universal", contentType: "audio/flac" }, bridge: { way: "pcm" } };
  const native = { path: "D/01.dsf", codec: "DSF", isDsd: true, rateHz: 2822400, play: { kind: "none" }, bridge: { way: "native" } };
  const dop = { path: "D/02.dsf", codec: "DSF", isDsd: true, rateHz: 5644800, play: { kind: "none" }, bridge: { way: "dop" } };
  const conv = { path: "D/03.dsf", codec: "DSF", isDsd: true, rateHz: 11289600, play: { kind: "none" }, bridge: { way: "converted" } };
  const routed = { path: "R/01.flac", codec: "FLAC", routed: true, play: { kind: "universal" }, bridge: { way: "none", reason: "routed" } };
  const b = (t) => playFor(t, "bridge");
  const w = (t) => playFor(t, "browser");
  check("the browser: DSD not playable, PCM plays", !w(native).playable && w(native).chip === "DSD — not playable in a browser · the bridge's player plays it (DSD64, native)" && w(pcm).playable, [w(native), w(pcm)]);
  check("the bridge: DSD plays and reads its way", b(native).playable && b(native).chip === "DSD64, native" && b(dop).chip === "DSD128, DoP" && b(conv).chip === "DSD256, converted to PCM", [b(native), b(dop), b(conv)]);
  check("the bridge: a routed row reads why", !b(routed).playable && b(routed).chip === "On another server: the bridge's player plays this bridge's own files", b(routed));
  check("the bridge: PCM plays with no chip", b(pcm).playable && b(pcm).chip === "", b(pcm));
};

S.TestADSDOnlyAlbumPlaysOnTheBridgeFromAnEmptyBar = async () => {
  const r = await started({ browser: { queue: [] } });
  check("offered from empty session storage", r.v().offered && r.v().output === "browser" && r.v().canPick, r.v());
  await r.out.pick("bridge");
  await settle();
  check("picked from an empty bar: the bridge's at once, nothing sent", r.v().output === "bridge" && r.s.log.filter((e) => e.method === "POST").length === 0, r.s.posts());
  r.s.on("POST", ROUTES.replace, async () => answer(rec(r, { kind: "replace", status: "done", of: 4, sent: 4 }), playing({ revision: 4, track: { entry: 11, path: "DSD/01.dsf", named: true, title: "D1", codec: "DSD", bits: 1, rateHz: 2822400, channels: 2, duration: 200 }, signal: { transport: "native", format: "DSD_U32_BE", rateHz: 88200, channels: 2, validBits: 32, state: "running" }, seek: false })));
  await r.out.replace({ album: "dsdalbum" }, { start: 0, play: true });
  await settle();
  const body = r.s.posts(ROUTES.replace)[0]?.body;
  check("the album by its id, played from its first track", body && body.album === "dsdalbum" && body.start === 0 && body.play === true && body.op.seq === 1 && body.op.epoch === E1 && body.at === r.latest.generation, body);
  check("the bar on the bridge, playing", r.v().state.transport === "playing" && r.v().phase === PHASE.bridge, r.v().state.transport);
};

S.TestTheBarOffersItsOutputFromEmptySessionStorage = async () => {
  store.clear();
  const r = rig({ keep: true, browser: { queue: [] } });
  await r.out.sampleNow();
  await settle();
  check("GET now's answer offers the bridge's player before the stream opens", r.v().output === "browser" && r.v().offered === true && r.v().state === null, r.v());
  r.open();
  r.frame(r.latest);
  await settle();
  check("the first frame offers it from empty storage", r.v().offered && r.v().canPick && r.v().output === "browser", r.v());
  const r2 = rig({ browser: { queue: [] } });
  r2.s.on("GET", ROUTES.now, async () => ({ status: 409, body: { error: "player_not_offered", message: "no player" } }));
  await r2.out.sampleNow();
  await settle();
  check("a box that offers no player says so at once", r2.v().notOffered && !r2.v().offered, r2.v());
};

S.TestPickingTheBridgeFromAnEmptyBarSendsNothing = async () => {
  const r = await started({ browser: { queue: [] } });
  await r.out.pick("bridge");
  await settle();
  check("nothing sent", r.s.log.filter((e) => e.method === "POST").length === 0, r.s.posts());
  check("the bridge chosen and kept in session storage", r.v().output === "bridge" && store.get(OUTPUT_KEY) === "bridge");
  check("the browser untouched", !r.b.calls.includes("handover") && !r.b.calls.includes("suspend"), r.b.calls);
};

S.TestEveryBrowserStartGoesThroughTheBarrier = async () => {
  {
    const r = await started({});
    const so = gate();
    r.s.on("POST", ROUTES.replace, async () => answer(rec(r, { kind: "replace", status: "refused", error: "not_playable", effect: "none", sent: 0 }), pub({ revision: 4, silent: true })));
    r.s.on("POST", ROUTES.switchOut, async () => { await so.p; return answer(rec(r, { kind: "switch-out", status: "done", silence: 7 }), pub({ revision: 7 })); });
    await r.out.pick("bridge");
    await settle();
    check("the refusal's publication reads silent, and nothing has started", !r.b.calls.includes("resume"), r.b.calls);
    check("the barrier asked, its Pause the console's own", r.s.posts(ROUTES.switchOut).length === 1);
    so.open();
    await settle();
    check("the browser resumes on the barrier's done alone", r.b.calls.includes("resume"), r.b.calls);
  }
  {
    const r = await started({});
    r.s.on("POST", ROUTES.replace, async () => answer(rec(r, { kind: "replace", status: "refused", error: "not_playable", effect: "none", sent: 0 }), playing({ revision: 4 })));
    await r.out.pick("bridge");
    await settle();
    check("refused with the bridge playing: no barrier, nothing started", r.s.posts(ROUTES.switchOut).length === 0 && !r.b.calls.includes("resume"), [r.s.posts(), r.b.calls]);
  }
};

S.TestALateAnswerFromBeforeARestartNeverReplacesTheNewEpoch = async () => {
  {
    // The old serve's answer after the new epoch's first frame.
    const r = await started({ output: "bridge", latest: playing({ revision: 9 }) });
    const g = gate();
    r.s.on("POST", ROUTES.transport, async () => { await g.p; return answer(rec(r, { status: "done" }), playing({ epoch: E1, revision: 12 })); });
    const p = r.out.command("next");
    await settle();
    r.out.streamError(r.serial);
    r.open();
    r.frame(pub({ epoch: E2, revision: 1 }));
    await settle();
    g.open();
    await p;
    await settle();
    check("the old serve's answer after the restart's first frame never takes the bar back", r.v().state.epoch === E2, r.v().state.epoch);
  }
  {
    // The old serve's answer before the restart's first frame.
    const r = await started({ output: "bridge", latest: playing({ revision: 9 }) });
    r.s.on("POST", ROUTES.transport, async () => answer(rec(r, { status: "done" }), playing({ epoch: E1, revision: 12 })));
    await r.out.command("next");
    r.out.streamError(r.serial);
    r.open();
    r.frame(pub({ epoch: E2, revision: 1 }));
    await settle();
    check("before the first frame: the new epoch wins at the frame", r.v().state.epoch === E2, r.v().state.epoch);
  }
  {
    // The new serve's answer while the stream still reconnects: held, then
    // taken by revision once the first frame confirms its epoch.
    const r = await started({ output: "bridge", latest: playing({ revision: 9 }) });
    r.out.streamError(r.serial);
    r.s.on("GET", ROUTES.now, async () => ({ body: pub({ epoch: E2, revision: 5, length: 4 }), headers: { [CLOCK_HEADER]: new Date(r.c.now()).toISOString() } }));
    await r.out.sampleNow();
    await settle();
    check("held while the stream reconnects", r.v().state.epoch === E1 && r.v().reconnecting, r.v().state.epoch);
    r.open();
    r.frame(pub({ epoch: E2, revision: 3 }));
    await settle();
    check("taken once the first frame confirms its epoch, by revision", r.v().state.epoch === E2 && r.v().state.revision === 5, r.v().state);
  }
};

S.TestAnOperationIsConfirmedByItsRecordNeverByAChange = async () => {
  const r = await started({ output: "bridge", latest: pub({ revision: 4 }) });
  r.s.on("POST", ROUTES.transport, async () => answer(rec(r, { status: "done", command: "pause" }), pub({ revision: 5 })));
  await r.out.command("pause");
  await settle();
  check("a Pause of a stopped bridge confirmed by its answer's record under its own revision", r.v().phase === PHASE.bridge && r.v().state.revision === 5 && r.v().line === "", [r.v().phase, r.v().state.revision]);
  // The bar starts on the bridge's phase with an empty line, so the record's
  // resolution is what the operation's end shows.
  check("its operation resolved by that record, none left pending", r.out.pending().length === 0, r.out.pending());
};

S.TestTheFirstStateOfAnEpochLeadsToAQueueReadWhateverTheToken = async () => {
  for (const token of [0, 5]) {
    const r = rig({ output: "bridge", latest: pub({ revision: 1, token, queueRev: 1, length: token ? 3 : 0 }) });
    r.open();
    r.frame(r.latest);
    await settle();
    check(`the first frame reads the queue, token ${token}`, r.s.gets(ROUTES.queue).length >= 1, r.s.gets(ROUTES.queue).length);
    const n = r.s.gets(ROUTES.queue).length;
    r.latest = pub({ revision: 2, token, queueRev: 2, length: 3 });
    r.frame(r.latest);
    await settle();
    check(`and again at the next queueRev, token ${token}`, r.s.gets(ROUTES.queue).length > n, r.s.gets(ROUTES.queue).length);
  }
};

S.TestAnOlderQueueReadNeverWinsOverANewerFrame = async () => {
  const r = rig({ output: "bridge", latest: pub({ revision: 1, queueRev: 1 }) });
  const g = gate();
  let reads = 0;
  r.s.on("GET", ROUTES.queue, async () => {
    reads += 1;
    if (reads === 1) { await g.p; return { body: { epoch: E1, readAt: 1, queueRev: 1, token: 1, selected: 0, entries: [{ id: 1, path: "old" }] } }; }
    return { body: { epoch: E1, readAt: 2, queueRev: 2, token: 2, selected: 0, entries: [{ id: 2, path: "new" }] } };
  });
  r.open();
  r.frame(r.latest);
  await settle();
  r.frame(pub({ revision: 2, queueRev: 2 }));
  await settle();
  g.open();
  await settle();
  check("the older read dropped, the queue read again", r.v().queue?.readAt === 2 && r.v().queue.entries[0].path === "new", r.v().queue);
};

S.TestAReloadedTabReadsItsOperationBack = async () => {
  store.clear();
  const old = "cd".repeat(16);
  store.set(OUTPUT_KEY, "bridge");
  store.set(OP_KEY, stored(old, 2, [{ tab: old, seq: 2, epoch: E1, role: "switch-out" }]));
  // Eight operations of other tabs fill the stream's eight: the tab's record
  // is not among them.
  const others = Array.from({ length: 8 }, (_, i) => ({ tab: String(i).repeat(32), seq: 1, kind: "transport", status: "done", effect: "some", sent: 1, of: 1, last: "ok", release: "none" }));
  const r = rig({ keep: true, latest: pub({ revision: 20, operations: others }) });
  const handover = { tracks: [{ id: "x1", path: "Album/01 A.flac", track: { path: "Album/01 A.flac", title: "A" } }], selected: 0, position: 33, playing: true };
  r.s.on("GET", ROUTES.operation, async (e) => ({ body: { epoch: E1, revision: 20, record: { tab: old, seq: 2, kind: "switch-out", status: "done", effect: "some", sent: 1, of: 1, last: "ok", release: "none", silence: 15, handover } } }));
  r.s.on("POST", ROUTES.switchOut, async (e) => answer({ tab: r.out.identity().tab, seq: r.out.identity().seq, kind: "switch-out", status: "done", effect: "some", sent: 1, of: 1, last: "ok", release: "none", silence: 21 }, pub({ revision: 21 })));
  r.open();
  r.frame(r.latest);
  await settle();
  check("read back whole though not in the stream's eight", r.s.gets(ROUTES.operation).length >= 1 && r.b.taken?.position === 33, [r.s.gets(ROUTES.operation).length, r.b.taken]);
};

S.TestARecoveredHandoverIsHistory = async () => {
  // G8: this tab's own switch to this browser, its answer lost and its
  // record read back done. (A record another document left is R8's,
  // TestACopiedTabTakesTheMoveStoppedAndStartsNothing.)
  for (const sounding of [true, false]) {
    const r = await started({ output: "bridge", latest: playing({ revision: 3 }) });
    const handover = { tracks: [{ id: "x1", path: "Album/01 A.flac", track: { path: "Album/01 A.flac", title: "A" } }], selected: 0, position: 33, playing: true };
    r.s.on("POST", ROUTES.switchOut, async (e) => (e.body.take ? "lost"
      : answer({ tab: e.body.op.tab, seq: e.body.op.seq, kind: "switch-out", status: "done", effect: "some", sent: 1, of: 1, last: "ok", release: "none", silence: 31 }, pub({ revision: 31 }))));
    r.s.on("GET", ROUTES.operation, async (e) => ({ body: { epoch: E1, revision: 30, record: { tab: e.query.get("tab"), seq: Number(e.query.get("seq")), kind: "switch-out", status: "done", effect: "some", sent: 1, of: 1, last: "ok", release: "none", silence: 12, handover } } }));
    // Before the record is read back, the bridge plays again, or reads silent.
    r.latest = sounding ? playing({ revision: 30 }) : pub({ revision: 30, silent: true });
    r.frame(r.latest);
    await r.out.pick("browser");
    await settle();
    check(`the handover taken, stopped (${sounding ? "the bridge plays again" : "the bridge silent"})`, r.b.calls.includes("take:false") && r.b.taken?.position === 33, [r.b.calls, r.b.taken]);
    const barriers = r.s.posts(ROUTES.switchOut).filter((e) => e.body.take === false);
    if (sounding) {
      check("the bridge plays again: no barrier, nothing started, said", barriers.length === 0 && !r.b.calls.includes("start") && r.v().line === WORDS.bridgeAgain, [r.s.posts(), r.b.calls, r.v().line]);
    } else {
      check("the bridge silent: a new barrier, and the start on its done", barriers.length === 1 && r.b.calls.includes("start"), [r.s.posts(), r.b.calls]);
    }
  }
};

S.TestARefusedSwitchInReadsNothingChangedFromItsEffect = async () => {
  const r = await started({});
  r.s.on("POST", ROUTES.replace, async () => answer(rec(r, { kind: "replace", status: "refused", error: "stale", effect: "none", sent: 1, of: 4, last: "conflict" }), pub({ revision: 4, silent: true })));
  r.s.on("POST", ROUTES.switchOut, async () => answer(rec(r, { kind: "switch-out", status: "done", silence: 6 }), pub({ revision: 6 })));
  await r.out.pick("bridge");
  await settle();
  check("a stale first step sent and refused reads nothing changed: back to the browser", r.v().output === "browser" && r.v().phase === PHASE.browser, r.v().phase);
  check("which resumes through the barrier", r.b.calls.includes("resume"), r.b.calls);
};

S.TestAClockSampleIsTheServersClockAtSend = async () => {
  // M1: a fresh tab given an aged, advancing anchor (its publication 100 s
  // old, steady playback publishing nothing since), then a fresh sample.
  const r = rig({ output: "bridge", latest: playing({ revision: 5, at: new Date(T0).toISOString() }) });
  r.c.advance(100000);
  r.open();
  r.frame(r.latest);
  check("before a sample lands: the anchor's seconds, not extrapolated", Math.abs(r.out.position() - 10) < 0.01, r.out.position());
  await settle();
  const p = r.out.position();
  check("a fresh sample: the anchor advanced by its own age", Math.abs(p - 110) < 0.01, p);
};

S.TestALateClockSampleIsDropped = async () => {
  {
    const r = rig({ output: "bridge", latest: playing({ revision: 5 }) });
    const g = gate();
    let n = 0;
    r.s.on("GET", ROUTES.now, async () => { n += 1; const at = r.c.now(); const late = n <= 2; if (late) await g.p; return { body: r.latest, headers: { [CLOCK_HEADER]: new Date(late ? at + 50000 : at).toISOString() } }; });
    r.c.advance(2000);
    r.open();
    r.frame(r.latest);
    await settle();
    r.out.streamError(r.serial);
    r.open();
    r.frame(r.latest);
    g.open();
    await settle();
    check("a sample asked on an earlier connection is dropped", r.v().sampled && Math.abs(r.out.position() - 12) < 0.01, [r.v().sampled, r.out.position()]);
  }
  {
    const r = rig({ output: "bridge", latest: playing({ revision: 5 }) });
    const g = gate();
    let first = true;
    r.s.on("GET", ROUTES.now, async () => { const at = r.c.now(); const late = first; if (first) { first = false; await g.p; } return { body: r.latest, headers: { [CLOCK_HEADER]: new Date(late ? at + 50000 : at).toISOString() } }; });
    r.c.advance(2000);
    r.open();
    await settle();
    r.frame(r.latest);
    await settle();
    g.open();
    await settle();
    check("a sample asked before the epoch was taken is dropped", Math.abs(r.out.position() - 12) < 0.01, r.out.position());
  }
};

S.TestAFailedClockSampleExtrapolatesNothing = async () => {
  for (const kind of ["lost", "malformed", "no clock"]) {
    const r = rig({ output: "bridge", latest: playing({ revision: 5 }) });
    r.s.on("GET", ROUTES.now, async () => {
      if (kind === "lost") return "lost";
      if (kind === "malformed") return { body: "malformed", headers: { [CLOCK_HEADER]: new Date(r.c.now()).toISOString() } };
      return { body: r.latest };
    });
    r.c.advance(2000);
    r.open();
    r.frame(r.latest);
    await settle();
    r.c.advance(3000);
    check(`a ${kind} sample: the anchor's seconds, no extrapolation`, !r.v().sampled && Math.abs(r.out.position() - 10) < 0.01, [r.v().sampled, r.out.position()]);
    const asked = r.s.gets(ROUTES.now).length;
    r.c.advance(5000);
    r.out.tick();
    await settle();
    check(`a ${kind} sample: asked again within 5 s`, r.s.gets(ROUTES.now).length > asked, r.s.gets(ROUTES.now).length);
  }
};

S.TestAResetSamplesTheClockAgain = async () => {
  for (const reset of ["visible", "jump"]) {
    const r = await anchored();
    const asked = r.s.gets(ROUTES.now).length;
    const g = gate();
    r.s.on("GET", ROUTES.now, async () => { const at = r.c.now(); await g.p; return { body: r.latest, headers: { [CLOCK_HEADER]: new Date(at).toISOString() } }; });
    if (reset === "visible") r.out.resume();
    else { r.out.tick(); r.c.jump(5000); r.out.tick(); }
    await settle();
    check(`a ${reset} reset forgets the samples`, !r.v().sampled, r.v().sampled);
    check(`a ${reset} reset samples again`, r.s.gets(ROUTES.now).length > asked);
    g.open();
    await settle();
    check(`a ${reset} reset's new sample lands`, r.v().sampled);
  }
};

S.TestAClockSampleAskedBeforeAResetIsDropped = async () => {
  // P7: held across a clock jump within one connection and epoch.
  const r = rig({ output: "bridge", latest: playing({ revision: 5 }) });
  const g = gate();
  let n = 0;
  r.s.on("GET", ROUTES.now, async () => { n += 1; const at = r.c.now(); const late = n <= 2; if (late) await g.p; return { body: r.latest, headers: { [CLOCK_HEADER]: new Date(late ? at + 50000 : at).toISOString() } }; });
  r.c.advance(2000);
  r.open();
  r.frame(r.latest);
  await settle();
  r.out.tick();
  r.c.jump(5000);
  r.out.tick();
  g.open();
  await settle();
  check("only a sample asked after the reset enables extrapolation", r.v().sampled && Math.abs(r.out.position() - 17) < 0.01, [r.v().sampled, r.out.position()]);
  check("the held samples, their clock 50 s ahead, did not land", r.out.position() < 30, r.out.position());
};

S.TestClonedTabsNeverShareAnOperation = async () => {
  // M2: two documents from one session storage send identical commands.
  store.clear();
  const tabA = rig({ keep: true, output: "bridge", latest: playing({ revision: 3 }) });
  const copied = new Map(store);
  store.clear();
  for (const [k, v] of copied) store.set(k, v);
  const tabB = rig({ keep: true, output: "bridge", latest: playing({ revision: 3 }) });
  check("two documents, two tab identities", tabA.out.identity().tab !== tabB.out.identity().tab, [tabA.out.identity(), tabB.out.identity()]);
  for (const t of [tabA, tabB]) {
    t.open();
    t.frame(t.latest);
    t.s.on("POST", ROUTES.switchOut, async (e) => answer({ tab: e.body.op.tab, seq: e.body.op.seq, kind: "switch-out", status: "done", effect: "some", sent: 1, of: 1, last: "ok", release: "none", silence: 4 }, pub({ revision: 4 })));
  }
  await settle();
  await tabA.out.pick("browser");
  await tabB.out.pick("browser");
  const a = tabA.s.posts(ROUTES.switchOut)[0]?.body.op;
  const b = tabB.s.posts(ROUTES.switchOut)[0]?.body.op;
  check("identical commands under distinct identities", a && b && a.tab !== b.tab && a.seq === 1 && b.seq === 1, [a, b]);
};

S.TestAnOperationConflictTakesANewTabIdentity = async () => {
  // P2: a 409 operation_conflict, injected.
  const r = await started({ output: "bridge", latest: playing({ revision: 3 }) });
  r.s.on("POST", ROUTES.transport, async () => ({ status: 409, body: { error: "operation_conflict", message: "conflict", player: JSON.stringify(playing({ revision: 3 })) } }));
  const before = r.out.identity();
  await r.out.command("next");
  await settle();
  const after = r.out.identity();
  check("a new tab identity, its count reset", after.tab !== before.tab && after.seq === 0, [before, after]);
  check("the command not sent again", r.s.posts(ROUTES.transport).length === 1);
  check("the bar says so", r.v().line === WORDS.conflict, r.v().line);
};

S.TestARevisionZeroIsNoState = async () => {
  // M5: a publication of revision 0 (the publisher ended before its first).
  const r = rig({ output: "bridge" });
  r.open();
  r.frame(pub({ revision: 0 }));
  await settle();
  check("revision 0 is no state", r.v().state === null, r.v().state);
  r.frame(pub({ revision: 1 }));
  await settle();
  check("revision 1 is", r.v().state?.revision === 1, r.v().state);
};

// ---- The page cases (a DOM model): the shipped audio.js and nowplaying.js ----
//
// Enough of a page for the bar: elements with attributes, classes, children
// and listeners; an <audio> whose load() resets its position, as a browser's
// does, and whose play() answers a promise; navigator.mediaSession with its
// handlers. Each page case runs in its own node process, so its modules'
// state is its own.

class El {
  constructor(tag) {
    this.tagName = String(tag).toUpperCase();
    this.children = []; this.parentNode = null; this.attrs = {}; this.listeners = {};
    this.className = ""; this.dataset = {}; this.hidden = false; this.disabled = false; this.own = "";
    // A box's rendered height, none until a case gives one.
    this.offsetHeight = 0;
    const self = this;
    // An inline style keeps what is set on it, by assignment or setProperty.
    this.style = { setProperty(k, v) { this[k] = String(v); }, removeProperty(k) { delete this[k]; } };
    this.classList = {
      add: (...c) => { for (const x of c) if (!self.classList.contains(x)) self.className = (self.className + " " + x).trim(); },
      remove: (...c) => { self.className = self.className.split(/\s+/).filter((x) => x && !c.includes(x)).join(" "); },
      toggle: (c, on) => { const want = on === undefined ? !self.classList.contains(c) : !!on; if (want) self.classList.add(c); else self.classList.remove(c); return want; },
      contains: (c) => self.className.split(/\s+/).includes(c),
    };
  }
  get textContent() { return this.children.length ? this.children.map((c) => c.textContent).join("") : this.own; }
  set textContent(v) { this.children = []; this.own = String(v); }
  setAttribute(k, v) { this.attrs[k] = String(v); if (k === "src") this._src = String(v); }
  getAttribute(k) { return k in this.attrs ? this.attrs[k] : null; }
  removeAttribute(k) { delete this.attrs[k]; if (k === "src") this._src = ""; }
  hasAttribute(k) { return k in this.attrs; }
  appendChild(c) { if (c.parentNode) c.parentNode.removeChild(c); this.children.push(c); c.parentNode = this; return c; }
  append(...cs) { for (const c of cs) this.appendChild(typeof c === "string" ? textNode(c) : c); }
  insertBefore(c, ref) { this.appendChild(c); return c; }
  // A focused element taken out of the document leaves the focus on the
  // body, as a browser's focus fixup does; the test browser tells it first, a
  // focusout with no element after it, from the element still in place, the
  // focus on the body already (measured in a browser: CON025).
  removeChild(c) {
    const d = globalThis.document;
    const had = d && c.contains(d.activeElement) ? d.activeElement : null;
    if (had) {
      d.activeElement = d.body;
      had.fire("focusout", { relatedTarget: null });
    }
    this.children = this.children.filter((x) => x !== c);
    c.parentNode = null;
    return c;
  }
  remove() { if (this.parentNode) this.parentNode.removeChild(this); }
  get firstChild() { return this.children[0] || null; }
  addEventListener(t, fn) { (this.listeners[t] ||= []).push(fn); }
  removeEventListener(t, fn) { this.listeners[t] = (this.listeners[t] || []).filter((x) => x !== fn); }
  // fire runs the element's listeners, and a click, a keydown and a focusin
  // bubble to the document's, as a browser's do; a click, a pointerdown, a
  // keydown and a focusout bubble through the element's ancestors first
  // (CON025: the queue panel hears the Escape of the entry that holds the
  // focus; B2040: a track list hears its rows' clicks). The document's
  // capture listeners hear a click, a keydown, a pointerdown and a focusin
  // first, before the element's own.
  fire(t, e = {}) {
    const ev = { type: t, target: this, ...e };
    const toDocument = t === "click" || t === "keydown" || t === "pointerdown" || t === "focusin";
    if (toDocument) for (const fn of [...(globalThis.document?.capturing?.[t] || [])]) fn(ev);
    for (const fn of [...(this.listeners[t] || [])]) fn(ev);
    if (t === "click" || t === "pointerdown" || t === "keydown" || t === "focusout") for (let n = this.parentNode; n; n = n.parentNode) for (const fn of [...(n.listeners?.[t] || [])]) fn(ev);
    if (toDocument) for (const fn of [...(globalThis.document?.listeners?.[t] || [])]) fn(ev);
  }
  click() { if (!this.disabled) this.fire("click"); }
  // The focus as a browser keeps it: on one element, which takes it only where
  // it is a control not disabled, a link or anything with a tabindex, and is
  // laid out (CON025: a disabled Play, a plain div and a folded control take
  // none, focus() doing nothing); moved to the body when the element that
  // holds it is disabled (the focus fixup rule). A move to it is told, a
  // focusin from it; a move to the body tells nothing, as a browser's.
  focus() {
    const takes = ["BUTTON", "INPUT", "SELECT", "TEXTAREA"].includes(this.tagName) ? !this.disabled
      : this.tagName === "A" ? this.hasAttribute("href") : this.hasAttribute("tabindex");
    const d = globalThis.document;
    // Under an open <dialog> the rest of the page is inert (B2040).
    if (!d || !takes || (d.modal && !d.modal.contains(this)) || this.getClientRects().length === 0 || d.activeElement === this) return;
    d.activeElement = this;
    this.fire("focusin");
  }
  get disabled() { return !!this._disabled; }
  set disabled(v) {
    this._disabled = !!v;
    if (v && globalThis.document && globalThis.document.activeElement === this) globalThis.document.activeElement = globalThis.document.body;
  }
  contains(n) { for (let x = n; x; x = x.parentNode) if (x === this) return true; return false; }
  // A pointer's capture is the browser's, each one an element takes recorded
  // (`captures`); the box is the one a case lays out (railModel), none by
  // default.
  setPointerCapture(id) { (this.captures ||= []).push(id); }
  releasePointerCapture() {}
  getBoundingClientRect() { return this.rect || { top: 0, bottom: 0, left: 0, right: 0, width: 0, height: 0, x: 0, y: 0 }; }
  // The boxes a browser lays the element out in: none while it or an
  // ancestor is hidden or out of the document, or while a case says the
  // stylesheet gives it none (`folded`: player.css's display: none, which no
  // script here computes); one otherwise.
  getClientRects() {
    for (let x = this; x; x = x.parentNode) if (x.hidden || x.folded) return [];
    return this.isConnected ? [this.getBoundingClientRect()] : [];
  }
  get isConnected() { let x = this; while (x.parentNode) x = x.parentNode; return x === globalThis.document?.body; }
  // A tag or a class (".track"), in document order, as far as the modules the
  // cases load ask.
  querySelector(sel) { return this.querySelectorAll(sel)[0] || null; }
  querySelectorAll(sel) {
    const want = sel.startsWith(".") ? (c) => c.classList.contains(sel.slice(1)) : (c) => c.tagName === sel.toUpperCase();
    const out = [];
    const walk = (n) => { for (const c of n.children) { if (want(c)) out.push(c); walk(c); } };
    walk(this);
    return out;
  }
  // A class alone (".track-more") is answered; anything else finds nothing here.
  closest(sel) {
    if (!/^\.[\w-]+$/.test(sel)) return null;
    for (let x = this; x; x = x.parentNode) if (x.classList.contains(sel.slice(1))) return x;
    return null;
  }
}
// A <dialog> as far as the songs' menu asks one (B2040): no box until
// showModal opens it; the focus of the element that had it kept, and given
// back as it closes where that still takes it; `close` told a task later; and
// Escape a `cancel`, which closes it unless that is prevented.
class DialogEl extends El {
  constructor() { super("dialog"); this.before = null; }
  get open() { return this.hasAttribute("open"); }
  get folded() { return !this.open; }
  showModal() {
    if (this.open) return;
    if (!this.isConnected) throw domError("InvalidStateError");
    this.before = document.activeElement;
    this.setAttribute("open", "");
    document.modal = this;
    document.activeElement = this;
    this.fire("focusin");
  }
  close() {
    if (!this.open) return;
    this.removeAttribute("open");
    document.modal = null;
    if (this.contains(document.activeElement)) document.activeElement = document.body;
    this.before?.focus();
    this.before = null;
    realTimeout(() => this.fire("close"), 0);
  }
  escape() {
    let prevented = false;
    this.fire("cancel", { preventDefault() { prevented = true; } });
    if (!prevented) this.close();
  }
}
function textNode(s) { const t = new El("#text"); t.own = String(s); return t; }

// The element's media state as the HTML spec moves it, as far as the cases
// need it (round 3, Q6; round 4, W2): play() on a paused element flips
// `paused` at once, and its `play` event and its promise's settlement come
// later as queued media element tasks, in the browser's order; pause() flips
// it at once and queues `pause` with the AbortError of every play still
// pending; load() pauses the element with no event, removes the queued tasks,
// settling at once the promises they would have settled (a play's resolved,
// those a pause took refused with AbortError), as the spec's load algorithm
// does, refuses the pending plays (AbortError) and resets its position, its
// duration and its error; a new src runs that same load at once, before the
// page's own load(); a track's end (end()) and a media error (fail()) are
// queued tasks too, an error of code 4 refusing the pending plays
// (NotSupportedError). A play's promise resolves after its event by default
// (playMode "resolve"), stays pending until the case settles it ("pend":
// settlePlays()), or is refused at once with NotAllowedError ("deny"). One not
// refused, at the track's end, goes back to 0 before it plays. Every play() is
// recorded with the source it played (plays) and the place it played from
// (playedAt), and every write of currentTime, which is a seek, with its value
// (seeks): what playback itself reaches is no write, so a case that plays on
// to a place sets `place`.
const domError = (name) => Object.assign(new Error(name), { name });
class AudioEl extends El {
  constructor() {
    super("audio");
    this.place = 0; this.duration = NaN; this.paused = true; this.readyState = 0; this.error = null; this.ended = false;
    this.buffered = { length: 0 }; this.playbackRate = 1; this.volume = 1; this.preload = "none"; this._src = "";
    this.plays = []; this.playedAt = []; this.seeks = [];
    this.playMode = "resolve"; this.pending = []; this.tasks = [];
  }
  get currentTime() { return this.place; }
  set currentTime(v) { this.seeks.push(v); this.place = v; }
  get src() { return this._src; }
  set src(v) { this._src = String(v); this.attrs.src = String(v); this.load(); }
  canPlayType(ct) { return /flac|wav|mpeg|mp4|aac/.test(ct) ? "probably" : ""; }
  // task queues fn as a media element task, which a load() removes, running
  // its settle (the promises fn would have settled) as it does.
  task(fn, settle) {
    const t = { live: true, settle };
    this.tasks.push(t);
    realTimeout(() => { if (t.live) { t.live = false; fn(); } }, 0);
  }
  refusePlays(name) { const ps = this.pending; this.pending = []; for (const q of ps) q.reject(domError(name)); }
  settlePlays() { const ps = this.pending; this.pending = []; for (const q of ps) q.resolve(); }
  load() {
    for (const t of this.tasks) {
      if (t.live) t.settle?.();
      t.live = false;
    }
    this.tasks = [];
    this.place = 0; this.duration = NaN; this.readyState = 0; this.ended = false; this.error = null;
    if (!this.paused) this.paused = true;
    this.refusePlays("AbortError");
  }
  play() {
    const refused = this.playMode === "deny" ? "NotAllowedError" : this.error?.code === 4 ? "NotSupportedError" : "";
    if (!refused && this.place >= this.duration) this.place = 0;
    this.plays.push(this._src);
    this.playedAt.push(this.place);
    if (refused) return Promise.reject(domError(refused));
    const p = new Promise((resolve, reject) => this.pending.push({ resolve, reject }));
    if (this.paused) {
      this.paused = false;
      this.ended = false;
      this.task(() => this.fire("play"));
    }
    // "Resolve": the element can play, so the promises pending now are taken
    // and resolved by a task of their own (the spec's notify about playing);
    // a later play's are not.
    if (this.playMode === "resolve") {
      const taken = this.pending;
      this.pending = [];
      const resolve = () => { for (const q of taken) q.resolve(); };
      this.task(resolve, resolve);
    }
    return p;
  }
  pause() {
    if (this.paused) return;
    this.paused = true;
    const ps = this.pending;
    this.pending = [];
    const refuse = () => { for (const q of ps) q.reject(domError("AbortError")); };
    this.task(() => { this.fire("pause"); refuse(); }, refuse);
  }
  // browserPlay is the browser's own play (a call ending, the audio focus
  // given back): no page script holds its promise.
  browserPlay() { this.play().catch(() => {}); }
  // metadata is the browser's loadedmetadata for the source it holds.
  metadata(duration) { this.duration = duration; this.readyState = 1; this.fire("loadedmetadata"); }
  // end is the playback's end: paused, pause fired, then ended.
  end() {
    this.task(() => {
      if (Number.isFinite(this.duration)) this.place = this.duration;
      this.ended = true;
      if (!this.paused) {
        this.paused = true;
        this.fire("pause");
        this.refusePlays("AbortError");
      }
      this.fire("ended");
    });
  }
  // fail is a media error of code at the source it holds, fired as error.
  fail(code) {
    this.task(() => {
      this.error = { code };
      this.fire("error");
      if (code === 4) this.refusePlays("NotSupportedError");
    });
  }
}

const session = { handlers: {}, metadata: undefined, playbackState: "", setActionHandler(a, fn) { this.handlers[a] = fn; }, setPositionState() {} };

function page() {
  const body = new El("body");
  const audios = [];
  globalThis.document = {
    body,
    documentElement: new El("html"),
    visibilityState: "visible",
    activeElement: body,
    listeners: {},
    createElement: (tag) => { if (tag === "audio") { const a = new AudioEl(); audios.push(a); return a; } return tag === "dialog" ? new DialogEl() : new El(tag); },
    createElementNS: (ns, tag) => new El(tag),
    createTextNode: textNode,
    // The first element under the body with that id, as a browser's.
    getElementById: (id) => findAll(body, (n) => n.getAttribute("id") === id)[0] || null,
    // setDisabled's claims, by their dataset, the one selector the modules and
    // app.js ask of the document here (CON025).
    querySelector(sel) { return this.querySelectorAll(sel)[0] || null; },
    querySelectorAll: (sel) => (sel === "[data-refocus]" ? findAll(body, (n) => "refocus" in n.dataset) : []),
    // Nothing is under a point until a case lays its elements out (railModel).
    elementFromPoint: () => null,
    // A listener for the capture phase (true, or { capture: true }) is kept
    // apart, for fire to run first.
    capturing: {},
    addEventListener(t, fn, o) { (this[o === true || o?.capture ? "capturing" : "listeners"][t] ||= []).push(fn); },
  };
  // navigator is a getter on node's global (as crypto is), so it is
  // replaced by defineProperty, never assigned.
  Object.defineProperty(globalThis, "navigator", { value: { mediaSession: session }, configurable: true, writable: true });
  globalThis.MediaMetadata = class { constructor(m) { Object.assign(this, m); } };
  window.MediaMetadata = globalThis.MediaMetadata;
  globalThis.setInterval = () => 0;
  return { body, audios };
}

// pageRig is a page with the shipped audio.js (its element the page's
// first <audio>) and an output over the fake console, the browser half the
// shipped audio.js's own exports.
async function pageRig(o = {}) {
  const p = page();
  // app.js's helper, its publication and its listener, once the document
  // they register on exists, before any module (`controls`).
  if (o.controls) p.wired = await sharedControls();
  if (o.saved) store.set("bridge-player-queue", JSON.stringify(o.saved));
  const audio = await import(new URL("audio.js", dirURL));
  audio.init();
  const el = p.audios[0];
  const c = clock();
  const s = server(c);
  const latest = o.latest || pub();
  s.on("GET", ROUTES.now, async () => ({ body: latest, headers: { [CLOCK_HEADER]: new Date(c.now()).toISOString() } }));
  s.on("GET", ROUTES.queue, async () => ({ body: { epoch: latest.epoch, readAt: latest.revision, queueRev: latest.queueRev, token: 1, selected: 0, entries: [] } }));
  const b = { handover: audio.handover, hasQueue: audio.hasQueue, suspend: audio.suspend, resume: audio.resume, take: audio.take, start: audio.start, mediaSession: audio.setMediaSession };
  const out = createOutput(env(s, c, b));
  installOutput(out);
  // As boot.js wires it: every start of this browser asks the output (R1),
  // and so does what playback does by itself (round 3, S1).
  if (o.gate) {
    audio.setStartGate(out.gateStart, out.cancelStarts);
    audio.setContinueGate?.(out.gateContinue);
  } else if (!o.unwired) {
    // A case about something else gets a gate that lets every start go on;
    // `unwired` stands for a boot that failed before it wired either gate.
    audio.setStartGate((run) => run(null));
    audio.setContinueGate?.((permit, run) => run(permit));
  }
  if (!o.noFrame) {
    out.streamOpen(1);
    out.frame(JSON.stringify(latest), 1);
  }
  await settle();
  return { ...p, audio, el, s, c, out, latest, frame: (st) => out.frame(JSON.stringify(st), 1) };
}

const flac = (n, o = {}) => ({ path: `Album/0${n}.flac`, title: `T${n}`, codec: "FLAC", rateHz: 44100, bits: 16, duration: 200, play: { kind: "universal", contentType: "audio/flac" }, ...o });
const dsd = (n, o = {}) => ({ path: `DSD/0${n}.dsf`, title: `D${n}`, codec: "DSF", isDsd: true, rateHz: 2822400, duration: 200, play: { kind: "none", contentType: "audio/x-dsf" }, ...o });

// longTimers holds every timer of a second or more that the modules arm (the
// skip past a source that cannot play, its probe's deadline) until the case
// fires it; a shorter one runs as it would.
function longTimers() {
  const held = new Map();
  let id = 1e6;
  globalThis.setTimeout = (fn, ms, ...a) => {
    if (!(ms >= 1000)) return realTimeout(fn, ms, ...a);
    id += 1;
    held.set(id, { fn, ms });
    return id;
  };
  globalThis.clearTimeout = (t) => { if (!held.delete(t)) realClear(t); };
  return {
    count: (ms) => [...held.values()].filter((t) => t.ms === ms).length,
    fire(ms) { for (const [k, t] of [...held]) if (t.ms === ms) { held.delete(k); t.fn(); } },
  };
}

S.TestTheSwitchReadsTheBrowsersHandoverBeforeItLetsGoOfItsSource = async () => {
  const r = await pageRig();
  r.s.on("POST", ROUTES.replace, async () => answer({ tab: r.out.identity().tab, seq: 1, kind: "replace", status: "done", effect: "some", sent: 4, of: 4, last: "ok", release: "none" }, playing({ revision: 4 })));
  r.audio.playQueue([flac(1), flac(2), flac(3)], 1);
  r.el.metadata(200);
  r.el.currentTime = 42.7;
  r.audio.setShuffle(true);
  await r.out.pick("bridge");
  await settle();
  const b = r.s.posts(ROUTES.replace)[0]?.body;
  check("the position read before the source was let go", b && b.position === 42, b);
  check("the queue as listed, never a shuffle order, from its current track", b && JSON.stringify(b.tracks) === JSON.stringify(["Album/01.flac", "Album/02.flac", "Album/03.flac"]) && b.start === 1, b);
  check("the source let go", !r.el.getAttribute("src") && r.el.currentTime === 0, [r.el.getAttribute("src"), r.el.currentTime]);
  const saved = JSON.parse(store.get("bridge-player-queue") || "{}");
  check("the saved queue keeps the position read, not the element's reset one", saved.at === 42, saved.at);
};

S.TestTheSwitchInvalidatesTheBrowsersPendingFailureProbe = async () => {
  const g = gate();
  globalThis.fetch = async () => { await g.p; return { ok: true, status: 200 }; };
  globalThis.AbortController = class { constructor() { this.signal = {}; } abort() {} };
  const r = await pageRig();
  r.s.on("POST", ROUTES.replace, async () => answer({ tab: r.out.identity().tab, seq: 1, kind: "replace", status: "done", effect: "some", sent: 3, of: 3, last: "ok", release: "none" }, playing({ revision: 4 })));
  const tracks = [flac(1), flac(2)];
  r.audio.playQueue(tracks, 0);
  r.el.error = { code: 4 };
  r.el.fire("error");
  await settle();
  await r.out.pick("bridge");
  await settle();
  g.open();
  await settle();
  const s = r.audio.snapshot();
  check("the probe that finished after the switch marked nothing unplayable", s.queue[0].play.kind === "universal", s.queue[0].play);
  check("and wrote no error", s.error === "", s.error);
};

S.TestTheSwitchCancelsTheRestoredPosition = async () => {
  const r = await pageRig({ saved: { queue: [flac(1), flac(2)], index: 0, at: 77, shuffle: false, repeat: "off" } });
  r.s.on("POST", ROUTES.switchOut, async () => answer({ tab: r.out.identity().tab, seq: r.out.identity().seq, kind: "switch-out", status: "done", effect: "some", sent: 1, of: 1, last: "ok", release: "none", silence: 4,
    handover: { tracks: [{ id: "x9", path: "Album/09.flac", track: flac(9) }], selected: 0, position: 0, playing: false } }, pub({ revision: 4 })));
  r.s.on("POST", ROUTES.replace, async () => answer({ tab: r.out.identity().tab, seq: r.out.identity().seq, kind: "replace", status: "done", effect: "some", sent: 3, of: 3, last: "ok", release: "none" }, playing({ revision: 3 })));
  // The restored track's metadata parked; the bar moves to the bridge and back.
  await r.out.pick("bridge");
  await settle();
  await r.out.pick("browser");
  await settle();
  r.el.metadata(300);
  await settle();
  check("the handover's track from its start, never at the restored track's position", r.el.currentTime === 0, r.el.currentTime);
};

S.TestTheMediaSessionIsClearedWhileTheBridgeIsChosen = async () => {
  const r = await pageRig();
  r.audio.playQueue([flac(1)], 0);
  check("the browser's handlers set", typeof session.handlers.play === "function");
  await r.out.pick("bridge");
  await settle();
  const cleared = ["play", "pause", "previoustrack", "nexttrack", "stop", "seekto", "seekbackward", "seekforward"].every((a) => session.handlers[a] === null);
  check("every handler cleared with the bridge chosen", cleared, Object.keys(session.handlers).filter((a) => session.handlers[a] !== null));
  check("its metadata cleared and its state none", session.metadata === null && session.playbackState === "none", [session.metadata, session.playbackState]);
};

S.TestADSDTrackSwitchedToTheBrowser = async () => {
  const r = await pageRig({ latest: playing({ revision: 3 }) });
  store.set(OUTPUT_KEY, "bridge");
  r.audio.take({ queue: [dsd(1), flac(2)], index: 0, position: 30, playing: true }, true);
  await settle();
  let s = r.audio.snapshot();
  check("a DSD track this browser cannot play stays, paused, with its reason", s.track?.path === "DSD/01.dsf" && !s.playing && /not playable in this browser/.test(s.error), s);
  r.audio.advance(1);
  s = r.audio.snapshot();
  check("Next moves to a track the browser plays", s.track?.path === "Album/02.flac", s.track);
  r.audio.take({ queue: [dsd(3, { play: { kind: "none", contentType: "audio/x-dsf", variantId: "pcm-1", variantContentType: "audio/flac" } })], index: 0, position: 30, playing: true }, true);
  r.el.metadata(200);
  await settle();
  s = r.audio.snapshot();
  check("a DSD track with a fresh FLAC sidecar plays it, said to be a converted copy, from the position", s.degraded && r.el.currentTime === 30, [s.degraded, r.el.currentTime]);
};

// barPage is a page with the shipped bar mounted over it.
async function barPage(o = {}) {
  const r = await pageRig(o);
  const np = await import(new URL("nowplaying.js", dirURL));
  np.mount();
  const bar = r.body.children.find((c) => c.attrs.id === "nowplaying");
  const find = (label) => {
    const walk = (n) => { for (const c of n.children) { if (c.tagName === "BUTTON" && c.attrs["aria-label"] === label) return c; const f = walk(c); if (f) return f; } return null; };
    return walk(bar);
  };
  const byClass = (cls) => { const walk = (n) => { for (const c of n.children) { if (c.classList?.contains(cls)) return c; const f = walk(c); if (f) return f; } return null; }; return walk(bar); };
  return { ...r, bar, find, byClass };
}

S.TestTheBarShowsItsEmptyStripWhereThePlayerIsOffered = async () => {
  const r = await barPage();
  r.out.subscribe(() => {});
  await settle();
  check("offered with nothing chosen: the bar shows", r.bar.hidden === false, r.bar.hidden);
  check("an empty strip saying so", r.byClass("np-title").textContent === WORDS.nothing, r.byClass("np-title").textContent);
  check("with its output button", r.byClass("np-extra").children.some((c) => c.attrs["aria-label"] === "Output: this browser" && !c.hidden));
};

S.TestTheBarDisablesWhatTheEngineDoesNotDo = async () => {
  const st = playing({ revision: 3, commands: ["stop", "pause", "repeat", "replace", "append", "delete"], seek: false });
  store.set(OUTPUT_KEY, "bridge");
  const r = await barPage({ latest: st });
  await settle();
  const off = (label) => r.find(label)?.disabled === true;
  check("pause enabled while the engine takes it", r.find("Pause") && !r.find("Pause").disabled, r.find("Pause")?.disabled);
  check("next and previous disabled where the engine does not take them", off("Next") && off("Previous"));
  check("stop shown and enabled", r.find("Stop") && !r.find("Stop").hidden && !r.find("Stop").disabled);
  check("shuffle disabled, saying why", off("Shuffle") && r.find("Shuffle").title === WORDS.noShuffle, r.find("Shuffle")?.title);
  check("repeat two states, saying repeat-one is not offered", r.find("Repeat off") && r.find("Repeat off").title.includes(WORDS.noRepeatOne), r.find("Repeat off")?.title);
  const vol = r.byClass("np-vol");
  check("volume and mute disabled, the level fixed", vol.disabled === true && vol.title === WORDS.fixedLevel && off("Mute"), [vol.disabled, vol.title]);
  check("the seek disabled where none is offered", r.byClass("np-seek").disabled === true);
};

// ---- Round 2: the bar never plays in both places, never sticks moving ----

const findAll = (root, pred) => { const out = []; const walk = (n) => { for (const c of n.children || []) { if (pred(c)) out.push(c); walk(c); } }; walk(root); return out; };
const refusal = (error, st, status = 409, message) => ({ status, body: { error, message: message || `refused: ${error}`, ...(st ? { player: JSON.stringify(st) } : {}) } });
const recOf = (e, o = {}) => ({ tab: e.body.op.tab, seq: e.body.op.seq, kind: "transport", status: "done", effect: "some", sent: 1, of: 1, last: "ok", release: "none", ...o });
const handoverOf = (o = {}) => ({ tracks: [{ id: "x1", path: "Album/01 A.flac", track: { path: "Album/01 A.flac", title: "A" } }, { id: "x2", path: "Album/02 B.flac", track: { path: "Album/02 B.flac", title: "B" } }], selected: 1, position: 61, playing: true, ...o });
const readBackOf = (e, o = {}) => ({ body: { epoch: E1, revision: 9, record: { tab: e.query.get("tab"), seq: Number(e.query.get("seq")), kind: "switch-out", status: "done", effect: "some", sent: 1, of: 1, last: "ok", release: "none", ...o } } });
const started2 = (o) => started(o);

S.TestARefusalBeforeAdmissionEndsTheSwitchToTheBridge = async () => {
  // R2: a structured refusal with no record ends the switch, back on this
  // browser with the refusal's line.
  for (const k of [
    { name: "epoch_changed", ans: () => refusal("epoch_changed", null), line: WORDS.epochChanged },
    { name: "operation_conflict", ans: () => refusal("operation_conflict", null), line: WORDS.conflict },
    { name: "body_too_large", ans: () => refusal("body_too_large", null, 413, "the request's body is larger than the 8 MiB the player's control takes"), line: "the request's body is larger than the 8 MiB the player's control takes" },
  ]) {
    const r = await started2({ browser: { playing: false } });
    const before = r.out.identity().tab;
    r.s.on("POST", ROUTES.replace, async () => k.ans());
    await r.out.pick("bridge");
    await settle();
    check(`${k.name}: the switch ended on this browser, its line said`, r.v().output === "browser" && r.v().phase === PHASE.browser && r.v().line === k.line, [r.v().output, r.v().phase, r.v().line]);
    check(`${k.name}: a browser that was not playing resumes nothing`, !r.b.calls.includes("resume") && r.s.posts(ROUTES.switchOut).length === 0, [r.b.calls, r.s.posts()]);
    if (k.name === "operation_conflict") check("operation_conflict: a new identity, its count from 0", r.out.identity().tab !== before && r.out.identity().seq === 0, r.out.identity());
  }
  {
    // A browser that was playing resumes, through the gate: a barrier's done.
    const r = await started2({ browser: { playing: true } });
    r.s.on("POST", ROUTES.replace, async () => refusal("bad_json", pub({ revision: 4, silent: true }), 400, "one JSON object, and nothing after it"));
    r.s.on("POST", ROUTES.switchOut, async (e) => answer(recOf(e, { kind: "switch-out", silence: 5 }), pub({ revision: 5 })));
    await r.out.pick("bridge");
    await settle();
    check("a playing browser resumes only through the barrier, take false", r.s.posts(ROUTES.switchOut)[0]?.body.take === false && r.b.calls.includes("resume") && r.v().output === "browser", [r.s.posts(), r.b.calls]);
  }
  {
    // No player offered: this browser is the output, and resumes at once.
    const r = await started2({ browser: { playing: true } });
    r.s.on("POST", ROUTES.replace, async () => refusal("player_not_offered", null, 409, "this bridge offers no player of its own"));
    await r.out.pick("bridge");
    await settle();
    check("not offered: the browser's, no barrier, resumed", r.v().output === "browser" && r.v().notOffered && r.b.calls.includes("resume") && r.s.posts(ROUTES.switchOut).length === 0, [r.v().notOffered, r.b.calls, r.s.posts()]);
    check("not offered: the bridge's pick refused, saying why", !r.v().canPick && r.v().pickWhy === WITHDRAWN, [r.v().canPick, r.v().pickWhy]);
  }
  for (const k of [{ name: "an unclassified 5xx", ans: () => refusal("internal_failure", null, 500) }, { name: "a network error", ans: () => "lost" }]) {
    // V2: neither proves the command never ran: unconfirmed, for its record.
    const r = await started2({ browser: { playing: true } });
    r.s.on("POST", ROUTES.replace, async () => k.ans());
    r.s.on("GET", ROUTES.operation, async (e) => readBackOf(e, { kind: "replace", status: "running" }));
    await r.out.pick("bridge");
    await settle();
    check(`${k.name}: unconfirmed on the bridge, read back, no barrier, nothing resumed`, r.v().output === "bridge" && r.v().phase === PHASE.unconfirmed && r.s.gets(ROUTES.operation).length >= 1 &&
      r.s.posts(ROUTES.switchOut).length === 0 && !r.b.calls.includes("resume"), [r.v().output, r.v().phase, r.s.gets(ROUTES.operation).length, r.s.posts(), r.b.calls]);
  }
};

S.TestARefusalBeforeAdmissionEndsTheSwitchToThisBrowserAndTheBarrier = async () => {
  for (const k of [
    { name: "epoch_changed", ans: () => refusal("epoch_changed", null), line: WORDS.epochChanged },
    { name: "operation_conflict", ans: () => refusal("operation_conflict", null), line: WORDS.conflict },
    { name: "bad_json", ans: () => refusal("bad_json", null, 400, "a JSON body is required"), line: "a JSON body is required" },
  ]) {
    const r = await started2({ output: "bridge", latest: playing({ revision: 3 }) });
    r.s.on("POST", ROUTES.switchOut, async () => k.ans());
    await r.out.pick("browser");
    await settle();
    check(`switch-out, ${k.name}: back on the bridge, its line said, nothing taken`, r.v().output === "bridge" && r.v().phase === PHASE.bridge && r.v().line === k.line && !r.b.calls.some((x) => x.startsWith("take")), [r.v().phase, r.v().line, r.b.calls]);
  }
  {
    const r = await started2({ output: "bridge", latest: playing({ revision: 3 }) });
    r.s.on("POST", ROUTES.switchOut, async () => refusal("player_not_offered", null, 409, "no player"));
    await r.out.pick("browser");
    await settle();
    check("switch-out, not offered: this browser the output, nothing taken or started", r.v().output === "browser" && r.v().phase === PHASE.browser && !r.b.calls.some((x) => x.startsWith("take") || x === "start" || x === "resume"), [r.v().output, r.b.calls]);
  }
  {
    const r = await started2({ output: "bridge", latest: playing({ revision: 3 }) });
    r.s.on("POST", ROUTES.switchOut, async () => refusal("internal_failure", null, 500));
    r.s.on("GET", ROUTES.operation, async (e) => readBackOf(e, { status: "running" }));
    await r.out.pick("browser");
    await settle();
    check("switch-out, an unclassified 5xx: unconfirmed, read back", r.v().phase === PHASE.unconfirmed && r.s.gets(ROUTES.operation).length >= 1, r.v().phase);
  }
  {
    // A barrier refused before it ran starts nothing, its line said.
    const r = await started2({ latest: pub({ revision: 3, silent: true }) });
    r.s.on("POST", ROUTES.switchOut, async () => refusal("epoch_changed", null));
    let ran = 0;
    r.out.gateStart(() => { ran += 1; });
    await settle();
    check("a barrier refused epoch_changed: nothing starts, said", ran === 0 && r.v().line === WORDS.epochChanged && r.v().phase === PHASE.browser, [ran, r.v().line]);
  }
};

S.TestOnlyTheNewestPickMovesTheOutput = async () => {
  {
    // The hazard: the bridge picked, its answer slow; this browser picked,
    // done; the first pick's late done moves nothing.
    const r = await started2({ browser: { playing: true } });
    const g = gate();
    r.s.on("POST", ROUTES.replace, async (e) => { await g.p; return answer(recOf(e, { kind: "replace", sent: 4, of: 4 }), pub({ revision: 6 })); });
    r.s.on("POST", ROUTES.switchOut, async (e) => answer(recOf(e, { kind: "switch-out", silence: 5, handover: handoverOf() }), pub({ revision: 5 })));
    const first = r.out.pick("bridge");
    await settle();
    await r.out.pick("browser");
    await settle();
    check("the newer pick, done: this browser takes the queue, playing", r.b.calls.includes("take:true") && r.v().output === "browser", [r.b.calls, r.v().output]);
    const n = r.b.calls.length;
    g.open();
    await first;
    await settle();
    check("the older pick's late done moves neither the output, the phase nor the browser", r.v().output === "browser" && r.v().phase === PHASE.browser && r.b.calls.length === n, [r.v().output, r.v().phase, r.b.calls.slice(n)]);
  }
  {
    // lost(): the older pick's answer lost while the newer one is out.
    const r = await started2({ browser: { playing: true } });
    const g1 = gate();
    const g2 = gate();
    r.s.on("POST", ROUTES.replace, async () => { await g1.p; return "lost"; });
    r.s.on("POST", ROUTES.switchOut, async (e) => { await g2.p; return answer(recOf(e, { kind: "switch-out", silence: 5, handover: handoverOf() }), pub({ revision: 5 })); });
    r.s.on("GET", ROUTES.operation, async (e) => readBackOf(e, { kind: "replace", status: "running" }));
    const first = r.out.pick("bridge");
    await settle();
    const second = r.out.pick("browser");
    await settle();
    g1.open();
    await first;
    await settle();
    check("the older pick's lost answer leaves the newer pick's phase", r.v().phase === PHASE.toBrowser, r.v().phase);
    g2.open();
    await second;
    await settle();
    check("the newer pick ends it", r.v().output === "browser" && r.b.calls.includes("take:true"), [r.v().output, r.b.calls]);
  }
  {
    // unknown: the older pick's record read back gone, after the newer one.
    const r = await started2({ browser: { playing: true } });
    const g = gate();
    r.s.on("POST", ROUTES.replace, async () => "lost");
    r.s.on("GET", ROUTES.operation, async () => { await g.p; return { status: 404, body: { error: "operation_gone", epoch: E1, revision: 5 } }; });
    r.s.on("POST", ROUTES.switchOut, async (e) => answer(recOf(e, { kind: "switch-out", silence: 5, handover: handoverOf() }), pub({ revision: 5 })));
    await r.out.pick("bridge");
    await settle();
    await r.out.pick("browser");
    await settle();
    g.open();
    await settle();
    check("the older pick's record gone: this browser stays the output", r.v().output === "browser" && r.v().phase === PHASE.browser, [r.v().output, r.v().phase]);
  }
  {
    // A refusal before admission of the older pick: no resume, no line.
    const r = await started2({ browser: { playing: true } });
    const g = gate();
    r.s.on("POST", ROUTES.replace, async () => { await g.p; return refusal("epoch_changed", null); });
    r.s.on("POST", ROUTES.switchOut, async (e) => answer(recOf(e, { kind: "switch-out", silence: 5, handover: handoverOf() }), pub({ revision: 5 })));
    const first = r.out.pick("bridge");
    await settle();
    await r.out.pick("browser");
    await settle();
    const n = r.b.calls.length;
    g.open();
    await first;
    await settle();
    check("the older pick refused: nothing resumed, no barrier, the newer pick's line kept", r.b.calls.length === n && r.s.posts(ROUTES.switchOut).length === 1 && r.v().line === "", [r.b.calls.slice(n), r.s.posts(), r.v().line]);
  }
  {
    // V11: a switch-in that ends at once (nothing in the browser) is a
    // pick: the older switch-out's record read back moves nothing.
    const r = await started2({ output: "bridge", latest: playing({ revision: 3 }), browser: { queue: [] } });
    const g = gate();
    r.s.on("POST", ROUTES.switchOut, async () => "lost");
    r.s.on("GET", ROUTES.operation, async (e) => { await g.p; return readBackOf(e, { silence: 5, handover: handoverOf() }); });
    await r.out.pick("browser");
    await settle();
    check("the switch-out lost: unconfirmed", r.v().phase === PHASE.unconfirmed, r.v().phase);
    await r.out.pick("bridge");
    await settle();
    g.open();
    await settle();
    check("the newer pick, at once: the bridge stays the output, nothing taken", r.v().output === "bridge" && r.v().phase === PHASE.bridge && !r.b.calls.some((x) => x.startsWith("take")), [r.v().output, r.v().phase, r.b.calls]);
  }
};

S.TestAStartReadsTheLatestStateAccepted = async () => {
  {
    const r = await started2({ output: "bridge", latest: playing({ revision: 3 }) });
    const g = gate();
    r.s.on("POST", ROUTES.switchOut, async (e) => { await g.p; return answer(recOf(e, { kind: "switch-out", silence: 5, handover: handoverOf() }), pub({ revision: 5 })); });
    const p = r.out.pick("browser");
    await settle();
    r.frame(playing({ revision: 6 }));
    await settle();
    g.open();
    await p;
    await settle();
    check("switch-out done, the bridge playing again since: the queue taken stopped, said", r.b.calls.includes("take:false") && !r.b.calls.includes("take:true") && r.v().line === WORDS.bridgeAgain && r.v().output === "browser", [r.b.calls, r.v().line]);
  }
  {
    const r = await started2({ latest: pub({ revision: 3, silent: true }) });
    const g = gate();
    r.s.on("POST", ROUTES.switchOut, async (e) => { await g.p; return answer(recOf(e, { kind: "switch-out", silence: 5 }), pub({ revision: 5 })); });
    let ran = 0;
    r.out.gateStart(() => { ran += 1; });
    await settle();
    r.frame(playing({ revision: 6 }));
    await settle();
    g.open();
    await settle();
    check("a barrier's done, the bridge playing again since: nothing starts", ran === 0 && r.v().line === WORDS.bridgeAgain, [ran, r.v().line]);
  }
  {
    const r = await started2({ browser: { playing: true } });
    const g = gate();
    r.s.on("POST", ROUTES.replace, async (e) => { await g.p; return answer(recOf(e, { kind: "replace", status: "refused", error: "stale", effect: "none", sent: 1, of: 4, last: "conflict" }), pub({ revision: 4, silent: true })); });
    const p = r.out.pick("bridge");
    await settle();
    r.frame(playing({ revision: 6 }));
    await settle();
    g.open();
    await p;
    await settle();
    check("a refused switch-in, the bridge playing in the latest state: no barrier, nothing resumed", r.s.posts(ROUTES.switchOut).length === 0 && !r.b.calls.includes("resume") && r.v().line === WORDS.bridgePlaying, [r.s.posts(), r.b.calls, r.v().line]);
  }
  {
    // ...and a hold in the latest state, which its answer's did not show:
    // not silent, though nothing sounds, so no barrier either.
    const r = await started2({ browser: { playing: true } });
    const g = gate();
    r.s.on("POST", ROUTES.replace, async (e) => { await g.p; return answer(recOf(e, { kind: "replace", status: "refused", error: "stale", effect: "none", sent: 1, of: 4, last: "conflict" }), pub({ revision: 4, silent: true })); });
    r.s.on("POST", ROUTES.switchOut, async (e) => answer(recOf(e, { kind: "switch-out", status: "refused", error: "check", effect: "none" }), pub({ revision: 7, silent: false, hold: "check" })));
    const p = r.out.pick("bridge");
    await settle();
    r.frame(pub({ revision: 6, silent: false, hold: "check" }));
    await settle();
    g.open();
    await p;
    await settle();
    check("a refused switch-in, a hold in the latest state: no barrier, the hold's words", r.s.posts(ROUTES.switchOut).length === 0 && !r.b.calls.includes("resume") && r.v().line === "The DSD check is playing on the DAC: Stop ends it", [r.s.posts(), r.v().line]);
  }
};

S.TestAStreamRecordWithoutItsWholeRecordIsReadBack = async () => {
  {
    const r = await started2({ output: "bridge", latest: playing({ revision: 3 }) });
    const g = gate();
    let asked = 0;
    r.s.on("POST", ROUTES.switchOut, async () => "lost");
    r.s.on("GET", ROUTES.operation, async (e) => {
      asked += 1;
      if (asked === 1) return readBackOf(e, { status: "running" });
      await g.p;
      return readBackOf(e, { silence: 6, handover: handoverOf({ position: 33, playing: false }) });
    });
    await r.out.pick("browser");
    await settle();
    const id = r.out.identity();
    r.frame(pub({ revision: 7, silent: true, operations: [{ tab: id.tab, seq: id.seq, kind: "switch-out", status: "done", effect: "some", sent: 1, of: 1, last: "ok", release: "none", silence: 6 }] }));
    await settle();
    check("a switch-out's record on the stream, its handover left out: nothing taken, read back", !r.b.calls.some((x) => x.startsWith("take")) && asked >= 2 && r.v().phase === PHASE.unconfirmed, [r.b.calls, asked, r.v().phase]);
    g.open();
    await settle();
    check("the record read back whole completes it, its handover taken stopped", r.b.calls.includes("take:false") && r.b.taken?.position === 33 && r.v().output === "browser", [r.b.calls, r.b.taken]);
  }
  {
    const r = await started2({ output: "bridge", latest: playing({ revision: 3 }) });
    let asked = 0;
    r.s.on("POST", ROUTES.replace, async () => "lost");
    r.s.on("GET", ROUTES.operation, async (e) => {
      asked += 1;
      if (asked === 1) return readBackOf(e, { kind: "replace", status: "running" });
      return readBackOf(e, { kind: "replace", sent: 3, of: 3, leftOut: [{ path: "R/01 X.flac", word: "routed" }] });
    });
    await r.out.replace({ tracks: ["A/01.flac", "R/01 X.flac"] }, { start: 0, play: true });
    await settle();
    const id = r.out.identity();
    r.frame(playing({ revision: 8, operations: [{ tab: id.tab, seq: id.seq, kind: "replace", status: "done", effect: "some", sent: 3, of: 3, last: "ok", release: "none" }] }));
    await settle();
    check("a replace's record on the stream, what it left out left out: read back whole, and said", asked >= 2 && /left out/.test(r.v().line), [asked, r.v().line]);
  }
};

S.TestARequestUnansweredPast30SecondsIsUnconfirmed = async () => {
  for (const order of ["the late answer first", "the read back first"]) {
    const r = await started2({ output: "bridge", latest: playing({ revision: 3 }) });
    const ga = gate();
    const gr = gate();
    r.s.on("POST", ROUTES.switchOut, async (e) => { await ga.p; return answer(recOf(e, { kind: "switch-out", silence: 5, handover: handoverOf() }), pub({ revision: 5 })); });
    r.s.on("GET", ROUTES.operation, async (e) => { await gr.p; return readBackOf(e, { silence: 5, handover: handoverOf({ playing: false }) }); });
    const p = r.out.pick("browser");
    await settle();
    r.c.advance(REQUEST_MS);
    r.out.tick();
    await settle();
    check(`${order}: past 30 s, unconfirmed and read back`, r.v().phase === PHASE.unconfirmed && r.s.gets(ROUTES.operation).length === 1, [r.v().phase, r.s.gets(ROUTES.operation).length]);
    if (order === "the late answer first") {
      ga.open();
      await p;
      await settle();
      check("the late done, its answer not read: nothing taken, still unconfirmed", !r.b.calls.some((x) => x.startsWith("take")) && r.v().phase === PHASE.unconfirmed, [r.b.calls, r.v().phase]);
      gr.open();
      await settle();
    } else {
      gr.open();
      await settle();
      ga.open();
      await p;
      await settle();
    }
    check(`${order}: the record read back resolves it, once, stopped`, r.b.calls.filter((x) => x.startsWith("take")).length === 1 && r.b.calls.includes("take:false"), r.b.calls);
    check(`${order}: the late answer's body is never read`, !r.s.posts(ROUTES.switchOut)[0]?.reads, r.s.posts(ROUTES.switchOut)[0]?.reads);
  }
};

S.TestEveryUnresolvedOperationIsKeptUntilItResolves = async () => {
  {
    // V3: a conflict while an older operation is unresolved, then the
    // records of both identities.
    const r = await started2({ output: "bridge", latest: playing({ revision: 3 }) });
    let n = 0;
    r.s.on("POST", ROUTES.transport, async () => { n += 1; return n === 2 ? refusal("operation_conflict", null) : "lost"; });
    r.s.on("GET", ROUTES.operation, async (e) => readBackOf(e, { kind: "transport", status: "running" }));
    const t1 = r.out.identity().tab;
    await r.out.command("next");
    await r.out.command("pause");
    await settle();
    const t2 = r.out.identity().tab;
    await r.out.command("play");
    await settle();
    check("a new identity, the older identity's operation kept beside the new one's", t2 !== t1 && pendingIn(store)?.length === 2, [t1, t2, pendingIn(store)]);
    r.frame(playing({ revision: 4, operations: [
      { tab: t2, seq: 1, kind: "transport", command: "play", status: "done", effect: "some", sent: 1, of: 1, last: "ok", release: "none" },
      { tab: t1, seq: 1, kind: "transport", command: "next", status: "refused", error: "stale", effect: "none", sent: 1, of: 1, last: "conflict", release: "none" },
    ] }));
    await settle();
    check("each resolved by its own record, the older identity's too", pendingIn(store)?.length === 0 && r.v().line === WORDS.stale && r.v().phase === PHASE.bridge, [pendingIn(store), r.v().line, r.v().phase]);
  }
  {
    // A reload, then another: each reads the inherited operation back
    // until it resolves.
    store.clear();
    const old = "ab".repeat(16);
    store.set(OUTPUT_KEY, "bridge");
    store.set(OP_KEY, stored(old, 3, [{ tab: old, seq: 3, epoch: E1, role: "command" }]));
    for (const doc of ["the first reload", "the second"]) {
      const r = rig({ keep: true, latest: playing({ revision: 6 }) });
      r.s.on("GET", ROUTES.operation, async (e) => readBackOf(e, { kind: "transport", status: "running" }));
      r.open();
      r.frame(r.latest);
      await settle();
      const rb = r.s.gets(ROUTES.operation)[0];
      check(`${doc} reads the inherited operation back`, rb && rb.query.get("tab") === old && rb.query.get("seq") === "3", rb && rb.query.toString());
    }
  }
};

S.TestACopiedTabTakesTheMoveStoppedAndStartsNothing = async () => {
  const ma = new Map();
  const a = rig({ storage: storageOf(ma), output: "bridge", latest: playing({ revision: 3 }) });
  a.open();
  a.frame(a.latest);
  await settle();
  const ga = gate();
  let recordA = null;
  a.s.on("POST", ROUTES.switchOut, async (e) => {
    recordA = recOf(e, { kind: "switch-out", status: "running", effect: "none", sent: 0, last: "" });
    await ga.p;
    recordA = { ...recordA, status: "done", effect: "some", sent: 1, last: "ok", silence: 5, handover: handoverOf() };
    return answer(recordA, pub({ revision: 5 }));
  });
  const pa = a.out.pick("browser");
  await settle();
  // A copy of the tab: its session storage, A's operation in it.
  const b = rig({ storage: storageOf(new Map(ma)), latest: playing({ revision: 3 }) });
  b.s.on("GET", ROUTES.operation, async () => ({ body: { epoch: E1, revision: 5, record: recordA } }));
  b.open();
  b.frame(b.latest);
  await settle();
  check("the copy reads the operation back, its record still running", b.s.gets(ROUTES.operation).length >= 1 && b.v().phase === PHASE.unconfirmed, [b.s.gets(ROUTES.operation).length, b.v().phase]);
  ga.open();
  await pa;
  await settle();
  check("the tab that sent it takes the queue, playing", a.b.calls.includes("take:true"), a.b.calls);
  b.frame(pub({ revision: 5, silent: true }));
  b.c.advance(READ_BACK_MS);
  b.out.tick();
  await settle();
  check("the copy takes what it moved, stopped", b.v().output === "browser" && b.b.calls.includes("take:false"), [b.v().output, b.b.calls]);
  check("and starts nothing: no barrier, no start, no resume, no take to play", b.s.posts().length === 0 && !b.b.calls.some((x) => x === "start" || x === "resume" || x === "take:true"), [b.s.posts(), b.b.calls]);
  check("and says to press Play", b.v().line === WORDS.pressPlay, b.v().line);
};

S.TestACopiedTabsRecoveredSwitchInStartsNothing = async () => {
  const ma = new Map();
  const a = rig({ storage: storageOf(ma), latest: pub({ revision: 3, silent: true }), browser: { playing: true } });
  a.open();
  a.frame(a.latest);
  await settle();
  const ga = gate();
  let recordA = null;
  a.s.on("POST", ROUTES.replace, async (e) => {
    recordA = recOf(e, { kind: "replace", status: "running", effect: "none", sent: 0, of: 4, last: "" });
    await ga.p;
    recordA = { ...recordA, status: "refused", error: "stale", effect: "none", sent: 1, last: "conflict" };
    return answer(recordA, pub({ revision: 4, silent: true }));
  });
  a.s.on("POST", ROUTES.switchOut, async (e) => answer(recOf(e, { kind: "switch-out", silence: 6 }), pub({ revision: 6 })));
  const pa = a.out.pick("bridge");
  await settle();
  const b = rig({ storage: storageOf(new Map(ma)), latest: pub({ revision: 3, silent: true }) });
  b.s.on("GET", ROUTES.operation, async () => ({ body: { epoch: E1, revision: 4, record: recordA } }));
  b.open();
  b.frame(b.latest);
  await settle();
  ga.open();
  await pa;
  await settle();
  check("the tab that sent it resumes, through its own barrier", a.b.calls.includes("resume"), a.b.calls);
  b.c.advance(READ_BACK_MS);
  b.out.tick();
  await settle();
  check("the copy: this browser the output", b.v().output === "browser" && b.v().phase === PHASE.browser, [b.v().output, b.v().phase]);
  check("the copy plays nothing: no barrier, no resume, no take to play, no start", b.s.posts().length === 0 && !b.b.calls.some((x) => x === "resume" || x === "start" || x === "take:true"), [b.s.posts(), b.b.calls]);
};

S.TestARecoveredSwitchOutThatDidNotFinishSaysHowItEnded = async () => {
  for (const k of [
    { status: "changed", line: WORDS.wentOn },
    { status: "refused", error: "check", line: "The DSD check is playing on the DAC: Stop ends it" },
    { status: "unknown", line: WORDS.pickAgain },
  ]) {
    store.clear();
    const old = "fa".repeat(16);
    store.set(OUTPUT_KEY, "bridge");
    store.set(OP_KEY, stored(old, 1, [{ tab: old, seq: 1, epoch: E1, role: "switch-out" }]));
    const r = rig({ keep: true, latest: playing({ revision: 9 }) });
    r.s.on("GET", ROUTES.operation, async (e) => readBackOf(e, { status: k.status, error: k.error || "" }));
    r.open();
    r.frame(r.latest);
    await settle();
    check(`a switch-out read back ${k.status}: on the bridge, its words said`, r.v().output === "bridge" && r.v().phase === PHASE.bridge && r.v().line === k.line && !r.b.calls.some((x) => x.startsWith("take")), [r.v().phase, r.v().line]);
  }
};

S.TestAFailedQueueReadIsAskedAgain = async () => {
  const r = rig({ output: "bridge", latest: playing({ revision: 3, queueRev: 3, length: 1 }) });
  let reads = 0;
  r.s.on("GET", ROUTES.queue, async () => { reads += 1; if (reads === 1) return "lost"; return { body: { epoch: E1, readAt: 3, queueRev: 3, token: 1, selected: 11, entries: [{ id: 11, path: "Album/01 A.flac" }] } }; });
  r.open();
  r.frame(r.latest);
  await settle();
  check("the first read failed: no queue", r.v().queue === null && reads === 1, [r.v().queue, reads]);
  r.c.advance(QUEUE_RETRY_MS);
  r.out.tick();
  await settle();
  check("asked again with no new state: the queue read", reads === 2 && r.v().queue?.entries?.length === 1, [reads, r.v().queue]);
};

// ---- Round 2's page cases: the shipped audio.js, nowplaying.js and the gate ----

S.TestEveryStartOfThisBrowserGoesThroughTheGate = async () => {
  const r = await barPage({ gate: true, saved: { queue: [flac(1), flac(2)], index: 0, at: 0, shuffle: false, repeat: "off" }, latest: playing({ revision: 3 }) });
  r.out.subscribe(() => {});
  await settle();
  const quiet = () => r.el.paused && r.s.posts().length === 0;
  r.audio.playQueue([flac(3)], 0);
  await settle();
  check("a row's click beside the bridge playing: nothing plays, nothing sent, the queue kept, said", quiet() && r.audio.snapshot().queue[0].path === "Album/01.flac" && r.out.view().line === WORDS.bridgePlaying, [r.el.paused, r.s.posts(), r.out.view().line]);
  r.find("Play").click();
  await settle();
  check("Play beside the bridge playing: nothing plays", quiet(), [r.el.paused, r.s.posts()]);
  r.find("Next").click();
  await settle();
  check("Next beside the bridge playing: nothing plays, nothing moves", quiet() && r.audio.snapshot().index === 0, [r.el.paused, r.audio.snapshot().index]);
  check("the lock screen's Play and Next are set", typeof session.handlers.play === "function" && typeof session.handlers.nexttrack === "function",
    [typeof session.handlers.play, typeof session.handlers.nexttrack]);
  session.handlers.play();
  session.handlers.nexttrack();
  await settle();
  check("a lock-screen Play or Next beside the bridge playing: nothing plays", quiet(), [r.el.paused, r.s.posts()]);
  // The bridge stops: Play runs the barrier, and plays on its done alone.
  r.frame(pub({ revision: 4, silent: true }));
  const g = gate();
  r.s.on("POST", ROUTES.switchOut, async (e) => { await g.p; return answer({ tab: e.body.op.tab, seq: e.body.op.seq, kind: "switch-out", status: "done", effect: "some", sent: 1, of: 1, last: "ok", release: "none", silence: 5 }, pub({ revision: 5 })); });
  r.find("Play").click();
  await settle();
  const so = r.s.posts(ROUTES.switchOut)[0];
  check("beside a bridge that does not sound, Play asks the barrier, take false, and waits", so && so.body.take === false && r.el.paused, [so && so.body, r.el.paused]);
  g.open();
  await settle();
  check("and plays on its done", !r.el.paused, r.el.paused);
  const posts = r.s.posts().length;
  r.find("Pause").click();
  check("Pause never waits: paused at once, nothing sent", r.el.paused && r.s.posts().length === posts, [r.el.paused, r.s.posts().length]);
};

S.TestAStartWaitsToKnowWhetherAPlayerIsOffered = async () => {
  // A box that offers no player sends no frame: GET now's typed refusal says so.
  const r = await pageRig({ gate: true, noFrame: true });
  let calls = 0;
  const g = gate();
  r.s.on("GET", ROUTES.now, async () => { calls += 1; if (calls === 1) return "lost"; await g.p; return { status: 409, body: { error: "player_not_offered", message: "no player" } }; });
  await r.out.sampleNow();
  await settle();
  r.audio.playQueue([flac(1)], 0);
  await settle();
  check("not known yet: the start waits, and says so", r.el.paused && r.out.view().line === WORDS.startWaits, [r.el.paused, r.out.view().line]);
  r.c.advance(SAMPLE_RETRY_MS);
  r.out.tick();
  await settle();
  check("a failed first GET now is asked again", calls === 2, calls);
  g.open();
  await settle();
  check("no player offered: the start goes on in this browser, nothing sent", !r.el.paused && r.s.posts().length === 0, [r.el.paused, r.s.posts()]);
};

S.TestAStartBeforeTheFirstFrameWaitsForTheEpoch = async () => {
  const r = await pageRig({ gate: true, noFrame: true, latest: pub({ revision: 2, silent: true }) });
  await r.out.sampleNow();
  await settle();
  r.s.on("POST", ROUTES.switchOut, async (e) => answer({ tab: e.body.op.tab, seq: e.body.op.seq, kind: "switch-out", status: "done", effect: "some", sent: 1, of: 1, last: "ok", release: "none", silence: 3 }, pub({ revision: 3 })));
  r.audio.playQueue([flac(1)], 0);
  await settle();
  r.c.advance(START_WAIT_MS);
  r.out.tick();
  await settle();
  check("a start that never learns the epoch: dropped, said", r.el.paused && r.s.posts().length === 0 && r.out.view().line === WORDS.startUnanswered, [r.el.paused, r.out.view().line]);
  r.audio.playQueue([flac(1)], 0);
  await settle();
  check("offered, no epoch yet: the start waits, nothing sent", r.el.paused && r.s.posts().length === 0 && r.out.view().line === WORDS.startWaits, [r.el.paused, r.s.posts()]);
  r.out.streamOpen(1);
  r.frame(pub({ revision: 2, silent: true }));
  await settle();
  check("the first frame: the barrier, then the start on its done", r.s.posts(ROUTES.switchOut)[0]?.body.take === false && !r.el.paused, [r.s.posts(), r.el.paused]);
};

S.TestADeferredStartAsksItsPermitAgain = async () => {
  store.set(OUTPUT_KEY, "bridge");
  const r = await pageRig({ gate: true, latest: playing({ revision: 3 }) });
  r.s.on("POST", ROUTES.switchOut, async (e) => answer({ tab: e.body.op.tab, seq: e.body.op.seq, kind: "switch-out", status: "done", effect: "some", sent: 1, of: 1, last: "ok", release: "none", silence: 5,
    handover: { tracks: [{ id: "x1", path: "Album/01.flac", track: flac(1) }], selected: 0, position: 30, playing: true } }, pub({ revision: 5 })));
  await r.out.pick("browser");
  await settle();
  check("the barrier's done: the queue taken, its play waiting for the metadata", r.el.paused && !!r.el.getAttribute("src"), [r.el.paused, r.el.getAttribute("src")]);
  r.frame(playing({ revision: 6 }));
  await settle();
  r.el.metadata(200);
  await settle();
  check("the bridge playing since: the deferred play plays nothing", r.el.paused, r.el.paused);
  // Round 4 (T2's class): that refusal ends the intent too, so a retry after
  // an error, the bridge silent since, plays nothing.
  r.frame(pub({ revision: 7, silent: true }));
  await settle();
  const plays = r.el.plays.length;
  r.el.fail(2);
  await settle();
  check("the bridge silent since, a retry after an error plays nothing", r.el.paused && r.el.plays.length === plays, [r.el.paused, r.el.plays.slice(plays)]);
};

S.TestADeferredStartPlaysWhileItsPermitHolds = async () => {
  store.set(OUTPUT_KEY, "bridge");
  const r = await pageRig({ gate: true, latest: playing({ revision: 3 }) });
  r.s.on("POST", ROUTES.switchOut, async (e) => answer({ tab: e.body.op.tab, seq: e.body.op.seq, kind: "switch-out", status: "done", effect: "some", sent: 1, of: 1, last: "ok", release: "none", silence: 5,
    handover: { tracks: [{ id: "x1", path: "Album/01.flac", track: flac(1) }], selected: 0, position: 30, playing: true } }, pub({ revision: 5 })));
  await r.out.pick("browser");
  await settle();
  check("the barrier's done: its play waiting for the metadata", r.el.paused, r.el.paused);
  r.el.metadata(200);
  await settle();
  check("nothing newer: it plays, from its position", !r.el.paused && r.el.currentTime === 30, [r.el.paused, r.el.currentTime]);
};

S.TestAPositionalPickWaitsForTheQueueItNames = async () => {
  store.set(OUTPUT_KEY, "bridge");
  const r = await barPage({ latest: playing({ revision: 3, queueRev: 3, length: 2 }) });
  r.out.subscribe(() => {});
  let reads = 0;
  const g = gate();
  r.s.on("GET", ROUTES.queue, async () => {
    reads += 1;
    if (reads === 1) return { body: { epoch: E1, readAt: 4, queueRev: 4, token: 2, selected: 11, entries: [{ id: 11, path: "Album/01 A.flac" }, { id: 12, path: "Album/02 B.flac" }] } };
    await g.p;
    return { body: { epoch: E1, readAt: 5, queueRev: 5, token: 3, selected: 11, entries: [{ id: 21, path: "Album/09 New.flac" }, { id: 11, path: "Album/01 A.flac" }, { id: 12, path: "Album/02 B.flac" }] } };
  });
  r.frame(playing({ revision: 4, queueRev: 4, length: 2 }));
  await settle();
  r.find("Queue").click();
  await settle();
  const rows = () => findAll(r.body, (n) => n.tagName === "BUTTON" && n.classList.contains("np-queue-title"));
  check("the queue drawn: its rows enabled", rows().length === 2 && rows().every((b) => !b.disabled), rows().map((b) => b.disabled));
  r.frame(playing({ revision: 5, queueRev: 5, length: 3 }));
  await settle();
  check("behind the state's queueRev: every row disabled", rows().length === 2 && rows().every((b) => b.disabled), rows().map((b) => b.disabled));
  rows()[0].fire("click");
  await settle();
  check("a pick by position sends nothing, and says why", r.s.posts(ROUTES.transport).length === 0 && r.out.view().line === WORDS.queueBehind, [r.s.posts(), r.out.view().line]);
  g.open();
  await settle();
  check("the queue read: the rows enabled again", rows().length === 3 && rows().every((b) => !b.disabled), rows().map((b) => b.disabled));
};

S.TestTheMenuAndTheQueueCloseOnEscapeAndOutsideClicks = async () => {
  store.set(OUTPUT_KEY, "bridge");
  const r = await barPage({ latest: playing({ revision: 3 }) });
  r.out.subscribe(() => {});
  await settle();
  const panel = findAll(r.body, (n) => n.attrs?.id === "np-queue")[0];
  const menu = findAll(r.body, (n) => n.attrs?.id === "np-output-menu")[0];
  const qbtn = r.find("Queue");
  qbtn.click();
  check("the queue opens", panel && !panel.hidden, panel?.hidden);
  panel.fire("keydown", { key: "Escape" });
  check("Escape closes the queue, its focus on the Queue button", panel.hidden && document.activeElement === qbtn, [panel.hidden, document.activeElement?.attrs?.["aria-label"]]);
  qbtn.click();
  panel.fire("click");
  check("a click inside the queue leaves it open", !panel.hidden, panel.hidden);
  r.body.fire("click");
  check("a click outside closes the queue", panel.hidden, panel.hidden);
  r.find("Output: the bridge's player").click();
  check("the menu opens", !menu.hidden, menu.hidden);
  r.body.fire("click");
  check("a click outside closes the menu", menu.hidden, menu.hidden);
};

S.TestAPickThatGoesDisabledHandsItsFocusToTheOtherPick = async () => {
  const r = await barPage({ latest: pub({ revision: 3, silent: true }) });
  r.out.subscribe(() => {});
  await settle();
  r.find("Output: this browser").click();
  await settle();
  const [browserPick, bridgePick] = findAll(r.body, (n) => n.tagName === "BUTTON" && n.classList.contains("np-pick"));
  check("the menu opens on the bridge's pick", document.activeElement === bridgePick, document.activeElement?.className);
  r.frame(pub({ revision: 4, silent: true, hold: "check" }));
  await settle();
  check("its pick disabled, the focus on the other pick, inside the menu", bridgePick.disabled && document.activeElement === browserPick, [bridgePick.disabled, document.activeElement?.className]);
};

// withdrawnMenu is the bar beside the bridge's player offered and playing, the
// DAC's line shown, its menu open on the bridge's pick, this browser the output
// unless `output` says the bridge; withdraw() asks GET now while it is offered,
// holds it, and answers it with the typed refusal (B1096).
async function withdrawnMenu(output) {
  if (output) store.set(OUTPUT_KEY, output);
  const sig = { transport: "", format: "S24_3LE", rateHz: 96000, channels: 2, validBits: 24, state: "running" };
  const r = await barPage({ latest: playing({ revision: 3, signal: sig }) });
  r.out.subscribe(() => {});
  await settle();
  r.find(output ? "Output: the bridge's player" : "Output: this browser").click();
  await settle();
  const [browserPick, bridgePick] = findAll(r.body, (n) => n.tagName === "BUTTON" && n.classList.contains("np-pick"));
  const lines = () => findAll(bridgePick, (n) => n.classList.contains("np-pick-line")).map((n) => n.textContent);
  const menu = findAll(r.body, (n) => n.attrs?.id === "np-output-menu")[0];
  check("the menu open on the bridge's pick, saying what plays and what the DAC is handed", document.activeElement === bridgePick &&
    lines()[0] === "playing «A»" && lines()[1] === "What the DAC is handed: S24_3LE · 2 ch · running", [document.activeElement?.className, lines()]);
  const withdraw = async () => {
    const g = gate();
    const asked = r.s.gets(ROUTES.now).length;
    r.s.on("GET", ROUTES.now, async () => { await g.p; return { status: 409, body: { error: "player_not_offered", message: "no player" } }; });
    const sample = r.out.sampleNow();
    await settle();
    check("GET now asked while offered: the pick as it was until it answers", r.s.gets(ROUTES.now).length === asked + 1 && !bridgePick.disabled &&
      lines()[0] === "playing «A»", [r.s.gets(ROUTES.now).length - asked, bridgePick.disabled, lines()]);
    g.open();
    await sample;
    await settle();
  };
  return { ...r, browserPick, bridgePick, lines, menu, withdraw };
}

S.TestAWithdrawnOfferDisablesTheBridgesPickAndSaysWhy = async () => {
  const r = await withdrawnMenu();
  await r.withdraw();
  check("withdrawn: the bridge's player cannot be picked", r.out.view().notOffered && !r.out.view().canPick, r.out.view().canPick);
  check("the bridge's pick disabled", r.bridgePick.disabled, r.bridgePick.disabled);
  check("the focus on This browser, inside the open menu", document.activeElement === r.browserPick && !r.menu.hidden && r.menu.contains(r.browserPick),
    [document.activeElement?.className, r.menu.hidden]);
  check("the pick's line says the bridge offers no player now", r.lines()[0] === WITHDRAWN, r.lines());
  check("its DAC's line empty", (r.lines()[1] ?? "") === "", r.lines());
  const got = await r.out.pick("bridge");
  await settle();
  check("a pick of the bridge refused, nothing sent, this browser still the output", got?.refused === "not_offered" && r.s.posts().length === 0 &&
    r.out.view().output === "browser" && store.get(OUTPUT_KEY) !== "bridge", [got, r.s.posts().length, r.out.view().output, store.get(OUTPUT_KEY)]);
};

S.TestAWithdrawnOfferSaysWhyWhereTheBridgeWasChosen = async () => {
  const r = await withdrawnMenu("bridge");
  await r.withdraw();
  check("withdrawn with the bridge chosen: its pick disabled, the focus on This browser, inside the open menu",
    r.bridgePick.disabled && document.activeElement === r.browserPick && !r.menu.hidden, [r.bridgePick.disabled, document.activeElement?.className, r.menu.hidden]);
  check("its line says the bridge offers no player now, never what the last state played", r.lines()[0] === WITHDRAWN, r.lines());
  check("its DAC's line empty", (r.lines()[1] ?? "") === "", r.lines());
  const already = await r.out.pick("bridge");
  check("a pick of the bridge answers already and sends nothing", already?.already === true && r.s.posts().length === 0, [already, r.s.posts().length]);
  r.s.on("POST", ROUTES.switchOut, async () => refusal("player_not_offered", null, 409, "no player"));
  await r.out.pick("browser");
  await settle();
  const outs = r.s.posts(ROUTES.switchOut);
  check("a pick of this browser sends one switch-out, take true", outs.length === 1 && outs[0].body.take === true && r.s.posts().length === 1,
    [outs.length, outs[0]?.body]);
  check("its typed refusal makes this browser the output", r.out.view().output === "browser" && store.get(OUTPUT_KEY) !== "bridge",
    [r.out.view().output, store.get(OUTPUT_KEY)]);
};

S.TestAWithdrawnOfferSendsNoSwitchFromABrowserWithAQueue = async () => {
  const r = await started({ latest: playing({ revision: 3 }) });
  r.s.on("POST", ROUTES.replace, async () => answer(rec(r, { kind: "replace" }), playing({ revision: 4 })));
  check("offered and pickable, a queue in this browser", r.v().offered && r.v().canPick && r.b.hasQueue(), [r.v().offered, r.v().canPick]);
  const g = gate();
  r.s.on("GET", ROUTES.now, async () => { await g.p; return { status: 409, body: { error: "player_not_offered", message: "no player" } }; });
  const sample = r.out.sampleNow();
  await settle();
  check("GET now asked while offered: the pick still live until it answers", r.v().canPick, r.v().canPick);
  g.open();
  await sample;
  await settle();
  const got = await r.out.pick("bridge");
  await settle();
  check("withdrawn: the pick refused, no replace sent, this browser neither suspended nor moved", got?.refused === "not_offered" &&
    r.s.posts(ROUTES.replace).length === 0 && !r.b.calls.includes("suspend") && r.v().output === "browser", [got, r.s.posts(ROUTES.replace).length, r.b.calls, r.v().output]);
};

S.TestAWithdrawnOfferIsSaidBeforeTheFirstState = async () => {
  const r = await barPage({ noFrame: true });
  r.out.subscribe(() => {});
  await r.out.sampleNow();
  await settle();
  r.find("Output: this browser").click();
  await settle();
  const [browserPick, bridgePick] = findAll(r.body, (n) => n.tagName === "BUTTON" && n.classList.contains("np-pick"));
  const line = () => findAll(bridgePick, (n) => n.classList.contains("np-pick-line"))[0]?.textContent;
  check("offered with no state yet: the menu open on This browser, the bridge's pick disabled with no line", r.out.view().offered && !r.out.view().state &&
    document.activeElement === browserPick && bridgePick.disabled && line() === "", [r.out.view().offered, document.activeElement?.className, bridgePick.disabled, line()]);
  r.s.on("GET", ROUTES.now, async () => ({ status: 409, body: { error: "player_not_offered", message: "no player" } }));
  await r.out.sampleNow();
  await settle();
  check("withdrawn: the pick's line says the bridge offers no player now", line() === WITHDRAWN, line());
};

S.TestTheOfferBackMakesTheBridgesPickLiveAgain = async () => {
  const r = await withdrawnMenu();
  await r.withdraw();
  check("withdrawn before the frame: the pick refused, its line the sentence", !r.out.view().canPick && r.lines()[0] === WITHDRAWN,
    [r.out.view().canPick, r.lines()]);
  r.frame(playing({ revision: 4, transport: "paused", silent: true }));
  await settle();
  const btn = r.find("Output: this browser");
  check("a frame of a higher revision: the bridge's player can be picked again", r.out.view().offered && r.out.view().canPick, [r.out.view().offered, r.out.view().canPick]);
  check("the Output button shown", !r.bar.hidden && !!btn && !btn.hidden, [r.bar.hidden, btn?.hidden]);
  check("the bridge's pick enabled", !r.bridgePick.disabled, r.bridgePick.disabled);
  check("its line the new state's", r.lines()[0] === "paused on «A»", r.lines());
};

// heldNow holds a GET now asked while the offer stands, answers the next one
// with the typed refusal, then lets the held one answer OK with st (B1096).
async function heldNow(r, st) {
  const g = gate();
  let calls = 0;
  r.s.on("GET", ROUTES.now, async () => {
    calls += 1;
    if (calls > 1) return { status: 409, body: { error: "player_not_offered", message: "no player" } };
    await g.p;
    return { body: st, headers: { [CLOCK_HEADER]: new Date(r.c.now()).toISOString() } };
  });
  const held = r.out.sampleNow();
  await settle();
  check("a GET now asked while offered, held", calls === 1, calls);
  await r.out.sampleNow();
  await settle();
  check("the next answered with the typed refusal: the pick refused", calls === 2 && !r.out.view().canPick, [calls, r.out.view().canPick]);
  g.open();
  await held;
  await settle();
}

S.TestAGetNowAskedBeforeTheWithdrawalLeavesItWithdrawn = async () => {
  const r = await withdrawnMenu();
  await heldNow(r, r.latest);
  const v = r.out.view();
  check("the held OK answer leaves the offer withdrawn", v.notOffered && !v.canPick, [v.notOffered, v.canPick]);
  check("pickWhy the withdrawal's sentence", v.pickWhy === WITHDRAWN, v.pickWhy);
  check("the bridge's pick disabled", r.bridgePick.disabled, r.bridgePick.disabled);
  check("its line the withdrawal's sentence", r.lines()[0] === WITHDRAWN, r.lines());
  check("its DAC's line empty", (r.lines()[1] ?? "") === "", r.lines());
  check("the answer's state not taken: revision 3", v.state?.revision === 3, v.state?.revision);
  const permits = [];
  r.out.gateStart((p) => permits.push(p));
  check("a start asked now goes on in this browser at once, with no permit", permits.length === 1 && permits[0] === null, permits);
  const got = await r.out.pick("bridge");
  await settle();
  check("a pick of the bridge refused", got?.refused === "not_offered", got);
  check("nothing sent", r.s.posts().length === 0, r.s.posts().length);
  check("this browser still the output", r.out.view().output === "browser", r.out.view().output);
  check("the stored output not the bridge", store.get(OUTPUT_KEY) !== "bridge", store.get(OUTPUT_KEY));
};

S.TestAGetNowWithANewerStateBringsTheOfferBack = async () => {
  const r = await withdrawnMenu();
  await heldNow(r, playing({ revision: 4, transport: "paused", silent: true }));
  check("a newer state on the held answer: the bridge's player can be picked again, its pick enabled",
    r.out.view().offered && r.out.view().canPick && !r.bridgePick.disabled, [r.out.view().offered, r.out.view().canPick, r.bridgePick.disabled]);
  check("its line the new state's", r.lines()[0] === "paused on «A»", r.lines());
};

// ---- Round 3: no start outside the gate, no latch that outlives its barrier ----

// gatedPlaying is a page with the gate wired as boot.js wires it, the bridge
// silent, every barrier answering done at a revision of its own (r.hold
// holds the next one until the case lets it go), and this browser playing
// tracks from a row's start through the gate, its metadata in; with `pend`,
// its element leaves a play's promise pending (playMode "pend"), as a browser
// does while the source has not loaded, and no metadata has come; with `bar`,
// the shipped bar is mounted over it (barPage).
async function gatedPlaying(o = {}) {
  const r = await (o.bar ? barPage : pageRig)({ gate: true, latest: pub({ revision: 3, silent: true }), ...o });
  let n = 0;
  r.hold = null;
  r.s.on("POST", ROUTES.switchOut, async (e) => {
    n += 1;
    const rev = 3 + n;
    const g = r.hold;
    r.hold = null;
    if (g) await g.p;
    return answer(recOf(e, { kind: "switch-out", silence: rev }), pub({ revision: rev, silent: true }));
  });
  if (o.pend) r.el.playMode = "pend";
  r.audio.playQueue(o.tracks || [flac(1), flac(2), flac(3)], 0, { albumArt: o.albumArt });
  await settle();
  if (o.pend) return r;
  r.el.metadata(200);
  await settle();
  return r;
}

S.TestASkipPastATrackThatCannotPlayAsksTheGate = async () => {
  // S1, Q5: a source that played, then cannot, its probe done. The error
  // comes after the metadata, its play already settled, an order that stands
  // for the paths where a play's rejection was swallowed; a source a browser
  // cannot play fails before its metadata and refuses its pending play,
  // which no skip follows (round 4, W11: that order is the follow-up's).
  const t = longTimers();
  globalThis.fetch = async () => ({ ok: true, status: 200 });
  const r = await gatedPlaying();
  r.el.fail(4);
  await settle();
  check("a source that cannot play: its probe done, the skip scheduled", t.count(1200) === 1, t.count(1200));
  t.fire(1200);
  await settle();
  check("beside a silent bridge the skip goes through a barrier of its own, and plays the next track on its done",
    r.s.posts(ROUTES.switchOut).length === 2 && !r.el.paused && r.audio.snapshot().index === 1 && /02\.flac/.test(r.el.plays.at(-1) || ""),
    [r.s.posts(ROUTES.switchOut).length, r.el.paused, r.audio.snapshot().index, r.el.plays]);
  r.el.metadata(200);
  r.el.fail(4);
  await settle();
  r.frame(playing({ revision: 20 }));
  await settle();
  const plays = r.el.plays.length;
  t.fire(1200);
  await settle();
  check("the bridge playing since: the skip plays nothing and moves nothing",
    r.el.plays.length === plays && r.audio.snapshot().index === 1 && r.s.posts(ROUTES.switchOut).length === 2,
    [r.el.plays.slice(plays), r.audio.snapshot().index, r.s.posts(ROUTES.switchOut).length]);
  check("and the bar says so, this browser stopped", r.out.view().line === WORDS.bridgePlaying && !r.audio.snapshot().playing, [r.out.view().line, r.audio.snapshot().playing]);
};

S.TestATracksEndAsksItsStartsPermitAgain = async () => {
  // S1: the next track at a track's end goes on its start's permit, asked again.
  const r = await gatedPlaying();
  const posts = r.s.posts().length;
  r.el.end();
  await settle();
  check("a track's end with nothing newer: the next track plays at once on its start's permit, no barrier",
    !r.el.paused && r.audio.snapshot().index === 1 && r.s.posts().length === posts, [r.el.paused, r.audio.snapshot().index, r.s.posts().length - posts]);
  r.el.metadata(200);
  r.frame(playing({ revision: 20 }));
  await settle();
  const plays = r.el.plays.length;
  r.el.end();
  await settle();
  check("a track's end beside the bridge playing since: the next track plays nothing",
    r.el.paused && r.el.plays.length === plays && r.audio.snapshot().index === 1 && r.s.posts().length === posts, [r.el.paused, r.el.plays.slice(plays), r.audio.snapshot().index]);
  check("and the bar says so, this browser stopped", r.out.view().line === WORDS.bridgePlaying && !r.audio.snapshot().playing, [r.out.view().line, r.audio.snapshot().playing]);
};

S.TestARepeatOneReplayAsksTheGate = async () => {
  // S1, Q5: the replay starts the element its end paused, as a start does.
  const r = await gatedPlaying();
  r.audio.cycleRepeat();
  r.audio.cycleRepeat();
  check("repeat one", r.audio.snapshot().repeat === "one", r.audio.snapshot().repeat);
  r.el.end();
  await settle();
  check("its end beside a silent bridge: the replay goes through a barrier of its own and plays on its done, from the start",
    r.s.posts(ROUTES.switchOut).length === 2 && !r.el.paused && r.el.currentTime === 0 && r.audio.snapshot().index === 0, [r.s.posts(ROUTES.switchOut).length, r.el.paused, r.el.currentTime]);
  r.frame(playing({ revision: 20 }));
  await settle();
  const plays = r.el.plays.length;
  r.el.end();
  await settle();
  check("its end beside the bridge playing since: the replay plays nothing", r.el.paused && r.el.plays.length === plays && r.s.posts(ROUTES.switchOut).length === 2, [r.el.paused, r.el.plays.slice(plays)]);
  check("and the bar says so", r.out.view().line === WORDS.bridgePlaying, r.out.view().line);
};

S.TestARemovedRowsSuccessorAsksTheGate = async () => {
  // S1, Q5: the row that plays removed, its successor starts as a start does.
  // Round 4 (T2, W7): four playable tracks, so the last removal still leaves
  // a successor to start.
  const r = await gatedPlaying({ tracks: [flac(1), flac(2), flac(3), flac(4)] });
  r.audio.removeAt(0);
  await settle();
  check("the playing row removed beside a silent bridge: its successor plays on a barrier of its own",
    r.s.posts(ROUTES.switchOut).length === 2 && !r.el.paused && r.audio.snapshot().track?.path === "Album/02.flac" && /02\.flac/.test(r.el.plays.at(-1) || ""),
    [r.s.posts(ROUTES.switchOut).length, r.el.paused, r.audio.snapshot().track?.path, r.el.plays]);
  r.frame(playing({ revision: 20 }));
  await settle();
  const plays = r.el.plays.length;
  r.audio.removeAt(0);
  await settle();
  check("the playing row removed beside the bridge playing since: its successor is loaded and stays paused",
    r.el.paused && r.el.plays.length === plays && r.audio.snapshot().track?.path === "Album/03.flac" && /03\.flac/.test(r.el.src),
    [r.el.paused, r.el.plays.slice(plays), r.audio.snapshot().track?.path, r.el.src]);
  check("and the bar says so, this browser stopped", r.out.view().line === WORDS.bridgePlaying && !r.audio.snapshot().playing, [r.out.view().line, r.audio.snapshot().playing]);
  // T2: that refusal ended what this browser meant to play, so with the
  // bridge silent again the next removal starts nothing.
  r.frame(pub({ revision: 21, silent: true }));
  await settle();
  const after = r.el.plays.length;
  r.audio.removeAt(0);
  await settle();
  check("the bridge silent again, the row removed once more: nothing plays and no barrier is asked",
    r.el.paused && r.el.plays.length === after && r.s.posts(ROUTES.switchOut).length === 2 && r.audio.snapshot().track?.path === "Album/04.flac",
    [r.el.paused, r.el.plays.slice(after), r.s.posts(ROUTES.switchOut).length, r.audio.snapshot().track?.path]);
};

S.TestARefusedContinuationEndsTheIntentToPlay = async () => {
  // T2, W6: a continuation refused at once (its permit no longer holds) and
  // one its barrier refuses later each end what this browser meant to play;
  // a held barrier that answers done still plays its continuation.
  const r = await gatedPlaying({ tracks: [flac(1), flac(2), flac(3), flac(4), flac(5)] });
  r.frame(playing({ revision: 20 }));
  await settle();
  r.el.end();
  await settle();
  r.frame(pub({ revision: 21, silent: true }));
  await settle();
  let plays = r.el.plays.length;
  r.el.fail(2);
  await settle();
  check("refused at once at a track's end: the retry after an error, the bridge silent since, plays nothing",
    r.el.plays.length === plays && r.s.posts(ROUTES.switchOut).length === 1 && !r.audio.snapshot().playing, [r.el.plays.slice(plays), r.s.posts(ROUTES.switchOut).length]);
  // The reader's Play, through the gate: playing again.
  r.audio.toggle();
  await settle();
  check("the reader's Play plays again, on a barrier", !r.el.paused && r.s.posts(ROUTES.switchOut).length === 2, [r.el.paused, r.s.posts(ROUTES.switchOut).length]);
  // A removed row's successor waits on a barrier the bridge's start
  // overtakes: refused later, at its done.
  const held = gate();
  r.hold = held;
  r.audio.removeAt(0);
  await settle();
  r.frame(playing({ revision: 30 }));
  await settle();
  held.open();
  await settle();
  r.frame(pub({ revision: 31, silent: true }));
  await settle();
  plays = r.el.plays.length;
  r.audio.removeAt(0);
  await settle();
  check("refused at its barrier's done: the next removal, the bridge silent since, starts nothing",
    r.el.plays.length === plays && r.s.posts(ROUTES.switchOut).length === 3 && r.el.paused, [r.el.plays.slice(plays), r.s.posts(ROUTES.switchOut).length]);
  // The reader's Play again, then a removal whose held barrier answers done.
  r.audio.toggle();
  await settle();
  const held2 = gate();
  r.hold = held2;
  plays = r.el.plays.length;
  r.audio.removeAt(0);
  await settle();
  held2.open();
  await settle();
  check("a held barrier that answers done: the successor plays", r.el.plays.length === plays + 1 && !r.el.paused && r.audio.snapshot().track?.path === "Album/04.flac",
    [r.el.plays.slice(plays), r.el.paused, r.audio.snapshot().track?.path]);
};

S.TestPlaybackLetGoWithNoPlayerOfferedAsksTheGateToGoOn = async () => {
  // Q1: a start let go on where no player was offered holds no permit, and
  // a null permit is no pass: what follows asks the gate.
  const r = await pageRig({ gate: true, noFrame: true });
  r.s.on("GET", ROUTES.now, async () => ({ status: 409, body: { error: "player_not_offered", message: "no player" } }));
  await r.out.sampleNow();
  await settle();
  r.audio.playQueue([flac(1), flac(2), flac(3)], 0);
  await settle();
  r.el.metadata(200);
  check("no player offered: the start goes on at once, nothing sent", !r.el.paused && r.s.posts().length === 0, [r.el.paused, r.s.posts()]);
  r.el.end();
  await settle();
  check("and so does its end", !r.el.paused && r.audio.snapshot().index === 1 && r.s.posts().length === 0, [r.el.paused, r.audio.snapshot().index, r.s.posts()]);
  r.el.metadata(200);
  // The bridge's player comes up, playing for another controller: a new
  // epoch's first frame.
  r.out.streamOpen(1);
  r.frame(playing({ epoch: E2, revision: 1 }));
  await settle();
  const plays = r.el.plays.length;
  r.el.end();
  await settle();
  check("a player offered since, playing: the next track plays nothing",
    r.el.paused && r.el.plays.length === plays && r.audio.snapshot().index === 1 && r.s.posts().length === 0, [r.el.paused, r.el.plays.slice(plays), r.audio.snapshot().index]);
  check("and the bar says so", r.out.view().line === WORDS.bridgePlaying, r.out.view().line);
};

// skipWaiting is gatedPlaying's first track failing, its skip fired and
// waiting on a barrier the case holds; its error comes after the metadata,
// in TestASkipPastATrackThatCannotPlayAsksTheGate's order (round 4, W11).
async function skipWaiting() {
  const t = longTimers();
  globalThis.fetch = async () => ({ ok: true, status: 200 });
  const r = await gatedPlaying();
  r.el.fail(4);
  await settle();
  const held = gate();
  r.hold = held;
  t.fire(1200);
  await settle();
  check("the skip waits on a barrier of its own", r.s.posts(ROUTES.switchOut).length === 2 && r.audio.snapshot().index === 0, [r.s.posts(ROUTES.switchOut).length, r.audio.snapshot().index]);
  return { r, held };
}

S.TestAContinuationBehindABarrierStopsForAPause = async () => {
  // Q3: the continuation asks again, when it runs, whether this browser
  // still means to play what it continues. The element's own pause: the
  // bar's Play/Pause over a failed track is a start.
  const { r, held } = await skipWaiting();
  const plays = r.el.plays.length;
  r.el.pause();
  await settle();
  held.open();
  await settle();
  check("paused before the barrier's answer: the skip neither plays nor moves",
    r.el.plays.length === plays && r.audio.snapshot().index === 0 && !r.audio.snapshot().playing, [r.el.plays.slice(plays), r.audio.snapshot().index, r.audio.snapshot().playing]);
};

S.TestAContinuationBehindABarrierStopsForTheBrowsersOwnPause = async () => {
  // Q3, Q8: the browser's own pause (a headset unplugged, another tab's
  // audio) ends what this browser means to play, as the reader's does.
  const { r, held } = await skipWaiting();
  const plays = r.el.plays.length;
  r.el.pause();
  await settle();
  held.open();
  await settle();
  check("paused by the browser before the barrier's answer: the skip neither plays nor moves",
    r.el.plays.length === plays && r.audio.snapshot().index === 0 && r.el.paused, [r.el.plays.slice(plays), r.audio.snapshot().index, r.el.paused]);
};

S.TestAContinuationNeverDisplacesAStartTheReaderAsked = async () => {
  // S1: a row the reader played waits on its barrier; the old track's end
  // (a repeat-one replay, asked as a start is) does not take its place.
  const r = await gatedPlaying();
  r.audio.cycleRepeat();
  r.audio.cycleRepeat();
  const held = gate();
  r.hold = held;
  r.audio.playQueue([flac(7), flac(8)], 0);
  await settle();
  check("the reader's row waits on its barrier", r.s.posts(ROUTES.switchOut).length === 2 && r.audio.snapshot().track?.path === "Album/01.flac", [r.s.posts(ROUTES.switchOut).length, r.audio.snapshot().track?.path]);
  const plays = r.el.plays.length;
  r.el.end();
  await settle();
  check("the old track's end meanwhile replays nothing and sends nothing", r.el.plays.length === plays && r.el.paused && r.s.posts(ROUTES.switchOut).length === 2, [r.el.plays.slice(plays), r.el.paused, r.s.posts(ROUTES.switchOut).length]);
  held.open();
  await settle();
  check("on the barrier's done the reader's row plays", r.audio.snapshot().track?.path === "Album/07.flac" && /07\.flac/.test(r.el.plays.at(-1) || "") && !r.el.paused, [r.audio.snapshot().track?.path, r.el.plays]);
};

S.TestAContinuationBehindABarrierLeavesAReplacedQueueAlone = async () => {
  // Q3: a queue the reader replaced meanwhile is the start the barrier
  // runs, and the skip moves nothing of it.
  const { r, held } = await skipWaiting();
  r.audio.playQueue([flac(7), flac(8)], 0);
  await settle();
  check("the replacement waits on the same barrier, nothing sent again", r.s.posts(ROUTES.switchOut).length === 2 && r.audio.snapshot().track?.path === "Album/01.flac", [r.s.posts(ROUTES.switchOut).length, r.audio.snapshot().track?.path]);
  held.open();
  await settle();
  const s = r.audio.snapshot();
  check("on the barrier's done the replacement plays from its start, and the skip moves nothing",
    s.queue.length === 2 && s.track?.path === "Album/07.flac" && s.index === 0 && /07\.flac/.test(r.el.plays.at(-1) || "") && !r.el.paused, [s.queue.length, s.track?.path, s.index, r.el.plays]);
};

S.TestARetryPlaysOnlyWhatThisBrowserMeantToPlay = async () => {
  // S2, Q6, Q8: the retry after a network or decode error reloads the
  // source, which pauses the element; it plays only where this browser
  // meant to play, and asks the start's permit again.
  const r = await gatedPlaying();
  // A take made stopped, as output.js makes one beside a bridge that plays
  // again: its metadata in, then a Range fetch fails.
  r.audio.take({ queue: [flac(4), flac(5), flac(6)], index: 0, position: 30, playing: true }, false);
  r.el.metadata(200);
  await settle();
  let plays = r.el.plays.length;
  r.el.fail(2);
  await settle();
  check("a take made stopped meets a network error: the retry plays nothing", r.el.paused && r.el.plays.length === plays && !r.audio.snapshot().playing, [r.el.paused, r.el.plays.slice(plays)]);
  // Playing, through the gate: the retry plays again, under its permit.
  r.audio.advance(1);
  await settle();
  r.el.metadata(200);
  plays = r.el.plays.length;
  check("Next plays the next track, through a barrier", !r.el.paused && r.audio.snapshot().track?.path === "Album/05.flac", [r.el.paused, r.audio.snapshot().track?.path]);
  r.el.fail(2);
  await settle();
  check("a playing track meets a network error: the retry reloads it, paused by the reload, and plays it again",
    !r.el.paused && r.el.plays.length === plays + 1 && /05\.flac.*_r=/.test(r.el.plays.at(-1) || ""), [r.el.paused, r.el.plays.slice(plays)]);
  // Playing, then a state that shows the bridge playing: the permit refuses.
  r.audio.advance(1);
  await settle();
  r.el.metadata(200);
  r.frame(playing({ revision: 20 }));
  await settle();
  plays = r.el.plays.length;
  r.el.fail(2);
  await settle();
  check("the bridge playing since: the retry plays nothing, said", r.el.paused && r.el.plays.length === plays && r.out.view().line === WORDS.bridgePlaying,
    [r.el.paused, r.el.plays.slice(plays), r.out.view().line]);
};

S.TestARestoredQueuesRetryPlaysNothing = async () => {
  // S2: a queue restored at page load, paused, whose metadata is in when a
  // Range fetch fails; the bridge silent, so a retry the gate let through
  // would sound beside the tab this one was copied from.
  const r = await pageRig({ gate: true, saved: { queue: [flac(1), flac(2)], index: 0, at: 40, shuffle: false, repeat: "off" }, latest: pub({ revision: 3, silent: true }) });
  r.s.on("POST", ROUTES.switchOut, async (e) => answer(recOf(e, { kind: "switch-out", silence: 4 }), pub({ revision: 4, silent: true })));
  r.el.metadata(200);
  await settle();
  check("restored paused at its position", r.el.paused && r.el.currentTime === 40 && r.el.plays.length === 0, [r.el.paused, r.el.currentTime]);
  r.el.fail(2);
  await settle();
  // Its reload's metadata, where a retry that meant to play would (B1854).
  r.el.metadata(200);
  await settle();
  check("its retry plays nothing and asks nothing", r.el.paused && r.el.plays.length === 0 && !r.audio.snapshot().playing && r.s.posts().length === 0, [r.el.paused, r.el.plays, r.s.posts()]);
};

// failingBar is gatedPlaying under the mounted bar, r.said keeping what the
// first track's elapsed time reads at every render of the bar and the place
// every save of it keeps.
async function failingBar() {
  const r = await gatedPlaying({ bar: true });
  const say = (v) => { if (r.audio.snapshot().index === 0) r.said.push(v); };
  const set = store.set.bind(store);
  store.set = (k, v) => { if (k === "bridge-player-queue") say(JSON.parse(v).at); return set(k, v); };
  const time = r.byClass("np-time");
  Object.defineProperty(time, "textContent", { get: () => time.own, set: (v) => { time.own = v; say(v); } });
  // look has the bar drawn and the queue saved as they stand; never at 0 is
  // that nothing drawn or saved since the failure put the track at its start.
  r.look = () => r.audio.setShuffle(false);
  r.neverAt0 = () => r.said.length > 1 && !r.said.some((v) => v === 0 || v === "0:00");
  r.said = [];
  return r;
}

// failsAt plays tracks from the first, through the gate, to the place `at`,
// where the element fails with code: what it seeks and plays is counted from
// there, before its retry's metadata has come. With code 0 it plays on.
async function failsAt(r, { at = 40, code = 2, tracks = [flac(1), flac(2)], length = 200, before } = {}) {
  r.audio.playQueue(tracks, 0);
  await settle();
  r.el.metadata(length);
  await settle();
  r.el.place = at;
  await before?.();
  await settle();
  r.look();
  Object.assign(r.el, { plays: [], playedAt: [], seeks: [] });
  r.said = [];
  if (code) r.el.fail(code);
  await settle();
  r.look();
}

// slideTo moves the bar's slider to a place, in thousandths of the track, and
// lets it go there.
function slideTo(r, thousandths) {
  const s = r.byClass("np-seek");
  s.value = String(thousandths);
  s.fire("input");
  s.fire("change");
}

S.TestARetryGoesOnWhereTheTrackFailed = async () => {
  const r = await failingBar();
  const sidecar = { kind: "none", contentType: "audio/x-dsf", variantId: "pcm-1", variantContentType: "audio/flac" };
  for (const [what, o, waits, reloaded, seeks, playedAt] of [
    ["a network error at 40 s: one seek there, then one play", {}, true, 200, [40], [40]],
    ["a decode error the same", { code: 3 }, true, 200, [40], [40]],
    ["a DSD track's FLAC sidecar at its place too", { tracks: [dsd(1, { play: sidecar })] }, true, 200, [40], [40]],
    ["paused at 40 s: it stands there and plays nothing", { before: () => session.handlers.pause() }, true, 200, [40], []],
    ["reloaded shorter than the place: just before its new end", {}, true, 30, [29.75], [29.75]],
    ["reloaded with no length: from its start, no seek", {}, true, Infinity, [], [0]],
    ["a source without a length: from its start", { length: Infinity }, false, Infinity, [], [0]],
    ["a track at its start: from there", { at: 0 }, false, 200, [], [0]],
  ]) {
    await failsAt(r, o);
    check(`${what}: ${waits ? "until the metadata nothing plays or puts it at 0" : "it plays at once, as it always has"}`,
      waits ? r.neverAt0() && r.el.plays.length === 0 : r.el.plays.length === 1, [r.said, r.el.plays]);
    r.el.metadata(reloaded);
    await settle();
    check(what, sameJSON([r.el.seeks, r.el.playedAt], [seeks, playedAt]) && r.audio.snapshot().playing === playedAt.length > 0 && r.el.place === (seeks[0] || 0),
      [r.el.seeks, r.el.playedAt, r.audio.snapshot().playing, r.el.place]);
  }
};

S.TestWhatComesWhileARetryWaitsKeepsTheTracksPlace = async () => {
  const { duration } = await import(new URL("format.js", dirURL));
  const r = await failingBar();
  let held;
  const resumes = async () => { held = await resumeQueued(r); };
  const slide = () => slideTo(r, 500);
  const press = () => r.byClass("np-btn-play").click();
  for (const { what, before, act, late, seeks, playedAt } of [
    { what: "Next: the next track, and nothing of this one", act: () => r.audio.advance(1), seeks: [], playedAt: [0] },
    { what: "Next, its barrier answered after the metadata", act: () => { held = r.hold = gate(); r.audio.advance(1); }, late: () => held.open(), seeks: [40], playedAt: [0] },
    { what: "the bar's slider moved to 100 s", act: slide, seeks: [100], playedAt: [100] },
    { what: "the lock screen's 10 s back, from 40", act: () => session.handlers.seekbackward({}), seeks: [30], playedAt: [30] },
    { what: "its 5 s forward", act: () => session.handlers.seekforward({ seekOffset: 5 }), seeks: [45], playedAt: [45] },
    { what: "its 200 s forward: just before the track's end", act: () => session.handlers.seekforward({ seekOffset: 200 }), seeks: [199.75], playedAt: [199.75] },
    { what: "the bar's Pause pressed", act: press, seeks: [40], playedAt: [] },
    { what: "that Pause, then Play", act: () => { press(); press(); }, seeks: [40], playedAt: [0] },
    { what: "that Pause, then Play once the metadata has come", act: press, late: press, seeks: [40], playedAt: [40] },
    { what: "the lock screen's Pause", act: () => session.handlers.pause(), seeks: [40], playedAt: [] },
    { what: "a resume of the browser's own admitted before the metadata", before: resumes, act: () => held.open(), seeks: [40], playedAt: [0] },
    { what: "and one admitted after it", before: resumes, late: () => held.open(), seeks: [40], playedAt: [40] },
    { what: "the bridge playing since: the start refused", act: () => r.frame(playing({ revision: 900 })), seeks: [40], playedAt: [] },
  ]) {
    await failsAt(r, { before });
    r.el.fire("emptied");
    r.el.fire("stalled");
    const s = r.audio.snapshot();
    // A resume that waited before the failure still shows it starting.
    const button = before ? "Play" : "Pause";
    check(`${what}: until then the bar shows ${button}, waiting at 0:40 of 3:20`,
      s.loading && s.playing === !before && !!r.find(button) && r.el.paused && r.byClass("np-time").own === "0:40" && r.byClass("np-time-total").textContent === "3:20",
      [s.loading, s.playing, !!r.find(button), r.el.paused, r.byClass("np-time").own, r.byClass("np-time-total").textContent]);
    act?.();
    await settle();
    r.look();
    // What plays before the metadata, with nothing to sound yet, is what was
    // pressed or admitted then; the seek still comes before the first sound.
    const early = r.el.plays.length;
    const shown = r.byClass("np-time").own;
    r.el.metadata(200);
    await settle();
    late?.();
    await settle();
    check(what, sameJSON([r.el.seeks, r.el.playedAt, early], [seeks, playedAt, playedAt[0] === 0 && !late ? 1 : 0]) && r.el.paused === !playedAt.length && r.audio.snapshot().playing === !!playedAt.length,
      [r.el.seeks, r.el.playedAt, early, r.el.paused, r.audio.snapshot().playing]);
    check(`${what}: the bar shows where it will go on, and neither it nor a save put it at 0`, r.neverAt0() && (!seeks.length || shown === duration(seeks[0])), [shown, r.said]);
  }
  check("the start refused is said", r.out.view().line === WORDS.bridgePlaying && !r.audio.snapshot().loading, [r.out.view().line, r.audio.snapshot().loading]);
};

S.TestNextWhileARetryWaitsLeavesNoPauseToPress = async () => {
  const r = await failingBar();
  // The bar's button, whether it shows a wait, and the lock screen's state.
  const shows = (what, want) => {
    const got = [r.byClass("np-btn-play").attrs["aria-label"], r.audio.snapshot().loading, session.playbackState];
    check(what, sameJSON(got, want), got);
  };
  await failsAt(r);
  shows("a retry waits: Pause, busy, and the lock screen playing", ["Pause", true, "playing"]);
  const held = gate();
  heldBarrier(r, held, { refuse: true });
  r.find("Next").click();
  await settle();
  shows("Next pressed, its barrier held: Play, busy, and the lock screen paused", ["Play", true, "paused"]);
  held.open();
  await settle();
  shows("that Next refused: both stopped", ["Play", false, "paused"]);
  r.el.metadata(200);
  await settle();
  check("the metadata then puts the track at its place and plays nothing", sameJSON([r.el.seeks, r.el.plays], [[40], []]) && r.el.paused, [r.el.seeks, r.el.plays, r.el.paused]);
};

S.TestEveryStopWithNoPauseEventIsToldToTheLockScreen = async () => {
  // A source refused: its probe says an upstream is away, so none is marked
  // as one this browser cannot play, and the skip past it is the case's to fire.
  const t = longTimers();
  globalThis.fetch = async () => ({ ok: false, status: 503 });
  const r = await failingBar();
  const cannotPlay = async (skips) => { r.el.fail(4); await settle(); if (skips) t.fire(1200); await settle(); };
  let held;
  let holds = true;
  let revision = 900;
  for (const { what, o, until, stops, says = "" } of [
    { what: "the lock screen's Pause while a retry waits", stops: () => session.handlers.pause() },
    { what: "a second error then", stops: () => r.el.fail(2), says: 'Playback failed for "T1".' },
    { what: "a play the browser refuses", until: () => { r.el.playMode = "deny"; }, stops: () => r.el.metadata(200), says: "Press play to start." },
    { what: "the bridge playing as the retry would go on", until: () => r.frame(playing({ revision })), stops: () => r.el.metadata(200), says: WORDS.bridgePlaying },
    { what: "a Next pressed before the error, refused while the retry waits", o: { before: () => { held = r.hold = gate(); r.audio.advance(1); } },
      until: () => r.frame(playing({ revision })), stops: () => held.open(), says: WORDS.bridgeAgain },
    { what: "the last track's reload one the browser cannot use, its skip at the queue's end", o: { tracks: [flac(1)] }, until: () => cannotPlay(), stops: () => t.fire(1200) },
    { what: "the third source in a row it cannot use", o: { code: 0, tracks: [flac(1), flac(2), flac(3)] }, until: async () => { await cannotPlay(true); await cannotPlay(true); },
      stops: () => cannotPlay(), says: "The next tracks could not be loaded." },
    { what: "a queue taken over the track that sounds, its permit gone by its metadata", o: { code: 0 },
      until: () => r.audio.take({ queue: [flac(4)], index: 0, position: 30, playing: true }, true, () => holds), stops: () => { holds = false; r.el.metadata(200); } },
  ]) {
    revision += 2;
    r.frame(pub({ revision: revision - 1, silent: true }));
    r.el.playMode = "resolve";
    await failsAt(r, o);
    await until?.();
    await settle();
    check(`${what}: the lock screen says playing until then`, session.playbackState === "playing", session.playbackState);
    await stops();
    await settle();
    const s = r.audio.snapshot();
    const line = r.byClass("np-notice").textContent;
    check(`${what}: then paused, the bar stopped${says && ", saying why"}`, session.playbackState === "paused" && !s.playing && !s.loading && line.includes(says), [session.playbackState, s.playing, s.loading, line]);
  }
  await failsAt(r);
  r.audio.setMediaSession(false);
  session.playbackState = "playing";
  r.el.fail(2);
  await settle();
  check("a session given up: another holder's state stands", session.playbackState === "playing" && !r.audio.snapshot().playing, [session.playbackState, r.audio.snapshot().playing]);
};

S.TestPlayOverARetrysMessageStartsWhereTheBarStands = async () => {
  const r = await failingBar();
  for (const [what, reloaded, at] of [["before its metadata", false, 40], ["five seconds on", true, 45]]) {
    await failsAt(r);
    if (reloaded) r.el.metadata(200);
    await settle();
    if (reloaded) r.el.place = at;
    r.el.fail(2);
    await settle();
    r.look();
    const s = r.audio.snapshot();
    check(`a second error ${what}: the message, the track left at its place`, /^Playback failed for "T1"/.test(s.error) && !s.playing && !s.loading && s.currentTime === at && r.neverAt0(),
      [s.error, s.playing, s.loading, s.currentTime, r.said]);
    Object.assign(r.el, { plays: [], playedAt: [], seeks: [] });
    r.byClass("np-btn-play").click();
    await settle();
    r.el.fire("emptied");
    check("Play over it waits for the metadata, shown starting", r.audio.snapshot().loading && r.el.plays.length === 0, [r.audio.snapshot().loading, r.el.plays]);
    r.el.metadata(200);
    await settle();
    check("and starts there, once", sameJSON([r.el.seeks, r.el.playedAt], [[at], [at]]) && r.audio.snapshot().playing, [r.el.seeks, r.el.playedAt, r.audio.snapshot().playing]);
  }
};

S.TestAPlaceAtTheVeryEndIsPlayedToItsEndAndNotStartedOver = async () => {
  const r = await failingBar();
  const toTheEnd = () => slideTo(r, 1000);
  // Play over the message of a second error, the place moved before it: once
  // it is pressed the slider moves nothing until the metadata.
  const playOver = async (move) => {
    r.el.fail(2);
    await settle();
    move?.();
    r.byClass("np-btn-play").click();
  };
  for (const { what, act, reloaded = 200, from = 199.75, one } of [
    { what: "the slider dragged to the end while the retry waits", act: toTheEnd },
    { what: "the retry's reload shorter than the place", reloaded: 30, from: 29.75 },
    { what: "its reload shorter than that moment", reloaded: 0.2, from: 0 },
    { what: "Play over the message, the place at the end", act: () => playOver(toTheEnd) },
    { what: "Play over the message, its reload shorter than the place", act: () => playOver(), reloaded: 30, from: 29.75 },
    { what: "repeat one, the slider dragged to the end", act: toTheEnd, one: true },
    { what: "repeat one, Play over the message at the end", act: () => playOver(toTheEnd), one: true },
  ]) {
    await failsAt(r);
    while (r.audio.snapshot().repeat !== (one ? "one" : "off")) r.audio.cycleRepeat();
    await act?.();
    await settle();
    r.el.metadata(reloaded);
    await settle();
    check(`${what}: one seek, to ${from} s, and one play from there`, sameJSON([r.el.seeks, r.el.playedAt], [[from], [from]]) && !r.el.paused,
      [r.el.seeks, r.el.playedAt, r.el.paused]);
    const held = r.hold = one ? gate() : null;
    r.el.end();
    await settle();
    if (one) check(`${what}: its end waits for the gate`, r.el.plays.length === 1 && r.el.paused, [r.el.plays, r.el.paused]);
    held?.open();
    await settle();
    check(`${what}: then ${one ? "the track once more, from its start" : "the next track"}, one play`,
      r.audio.snapshot().index === (one ? 0 : 1) && r.el.plays.length === 2 && r.el.playedAt[1] === 0 && !r.el.paused, [r.audio.snapshot().index, r.el.plays, r.el.playedAt, r.el.paused]);
  }
  // Where nothing plays by itself the track stands at its end, and Play there
  // starts it over, as it always has.
  for (const [what, before, act] of [
    ["a handover taken stopped at the track's end", undefined, () => r.audio.take({ queue: [flac(1), flac(2)], index: 0, position: 200, playing: true }, false)],
    ["a track paused before its error, the slider dragged to the end", () => session.handlers.pause(), toTheEnd],
  ]) {
    await failsAt(r, { before });
    act();
    r.el.metadata(200);
    await settle();
    check(`${what}: the seek is to the end itself, and nothing plays`, sameJSON([r.el.seeks, r.el.plays], [[200], []]) && r.el.paused, [r.el.seeks, r.el.plays, r.el.paused]);
    r.byClass("np-btn-play").click();
    await settle();
    check(`${what}: Play there starts it over`, sameJSON(r.el.playedAt, [0]) && !r.el.paused, [r.el.playedAt, r.el.paused]);
  }
};

S.TestAResumeDuringPlayOverAnErrorPlaysOnItsOwnAnswerAlone = async () => {
  // The browser's own resume before the metadata, its barrier held: the
  // start's own permit still holds as the metadata comes.
  const r = await failingBar();
  for (const [what, refuse, playedAt] of [["admitted", false, [40]], ["refused", true, []]]) {
    await failsAt(r);
    r.el.fail(2);
    await settle();
    r.byClass("np-btn-play").click();
    await settle();
    const held = gate();
    if (refuse) heldBarrier(r, held, { refuse });
    await resumeQueued(r, held);
    Object.assign(r.el, { plays: [], playedAt: [], seeks: [] });
    r.el.metadata(200);
    await settle();
    check(`to be ${what}: the metadata seeks, and nothing plays before the answer`, sameJSON([r.el.seeks, r.el.playedAt], [[40], []]) && r.el.paused && r.audio.snapshot().loading,
      [r.el.seeks, r.el.playedAt, r.el.paused, r.audio.snapshot().loading]);
    held.open();
    await settle();
    check(`${what}: ${refuse ? "nothing plays" : "one play, from the place"}`, sameJSON([r.el.seeks, r.el.playedAt], [[40], playedAt]) && r.el.paused === refuse && r.audio.snapshot().playing === !refuse,
      [r.el.seeks, r.el.playedAt, r.el.paused, r.audio.snapshot().playing]);
  }
};

S.TestATrackIsRetriedOnceForEachStretchThatPlayed = async () => {
  const r = await failingBar();
  for (const [what, length, places, playedAt, ends] of [
    ["five seconds after the retry: the message", 200, [40, 45], [40], true],
    ["30 seconds after it: the message", 200, [40, 70], [40], true],
    ["more than 30 seconds after it: a retry at its own place", 200, [40, 71], [40, 71], false],
    ["a source that cannot be sought, at 40 s twice: from its start, then the message", Infinity, [40, 40], [0], true],
    ["at its start twice: the message", 200, [0, 0], [0], true],
    ["a jump far ahead after the retry, two errors there: one retry, then the message", 200, [40, 150, 150], [40, 150], true],
  ]) {
    await failsAt(r, { at: places[0], length });
    r.el.metadata(length);
    await settle();
    for (const at of places.slice(1)) {
      r.el.place = at;
      r.el.fail(2);
      await settle();
      if (r.el.readyState === 0) r.el.metadata(length);
      await settle();
    }
    const s = r.audio.snapshot();
    check(what, sameJSON(r.el.playedAt, playedAt) && /^Playback failed for "T1"/.test(s.error) === ends && s.playing === !ends, [r.el.playedAt, s.error, s.playing]);
  }
};

S.TestAnErrorBeforeAPositionedStartsMetadataIsRetriedAsItWas = async () => {
  const r = await handedOver(handoverAt30);
  r.el.fail(2);
  await settle();
  check("the retry plays at once, nothing kept to seek to", sameJSON([r.el.seeks, r.el.playedAt], [[], [0]]), [r.el.seeks, r.el.playedAt]);
  r.el.metadata(200);
  await settle();
  check("the handover's own listener seeks to its place, nothing played twice", sameJSON([r.el.seeks, r.el.plays.length], [[30], 1]) && !r.el.paused, [r.el.seeks, r.el.plays, r.el.paused]);
};

S.TestASwitchToTheBridgeWhileARetryWaitsHandsOverItsPlace = async () => {
  const r = await failingBar();
  r.s.on("POST", ROUTES.replace, async (e) => answer(recOf(e, { kind: "replace", sent: 2, of: 2 }), playing({ revision: 900 })));
  // The probe of a source that cannot be used stays unanswered.
  longTimers();
  globalThis.fetch = () => new Promise(() => {});
  let held;
  for (const [what, plays, before, act] of [
    ["a retry waiting", true],
    ["its reload a source the browser cannot use", false, undefined, () => r.el.fail(4)],
    ["paused before the error", false, () => session.handlers.pause()],
    ["a resume of the browser's own waiting", false, async () => { held = await resumeQueued(r); }],
  ]) {
    await failsAt(r, { before });
    act?.();
    await settle();
    const h = r.audio.handover();
    check(`${what}: handed over at its place, ${plays ? "playing" : "stopped"}`, sameJSON([h.position, h.playing], [40, plays]), h);
  }
  held.open();
  await settle();
  await failsAt(r);
  await r.out.pick("bridge");
  await settle();
  const sent = r.s.posts(ROUTES.replace)[0]?.body;
  check("playing before it: the bridge is asked to play on from there", sent?.position === 40 && sent?.play === true, sent);
  const { at } = JSON.parse(store.get("bridge-player-queue"));
  check("the saved queue has the place, and this browser, its source let go, none", at === 40 && r.audio.snapshot().currentTime === 0, [at, r.audio.snapshot().currentTime]);
};

S.TestARepeatOneReplayBeginsAtItsStartThoughItsSourceFailed = async () => {
  // Under repeat one the track's end waits on its barrier while the element
  // fails there; the replay admitted before the reload's metadata.
  const r = await gatedPlaying();
  r.audio.cycleRepeat();
  r.audio.cycleRepeat();
  const held = r.hold = gate();
  r.el.end();
  await settle();
  r.el.fail(2);
  await settle();
  held.open();
  await settle();
  r.el.metadata(200);
  await settle();
  check("the replay stands at the track's start, never at the end it failed at", r.el.place === 0 && r.el.playedAt.length === 2 && !r.el.paused, [r.el.place, r.el.playedAt, r.el.paused]);
};

// barrierRig is a tab beside a silent bridge whose first barrier's POST
// never answers (a half-open connection) and whose later ones answer done
// in the epoch the latest state names.
async function barrierRig(o = {}) {
  const r = await started2({ latest: pub({ revision: 3, silent: true }), ...o });
  let n = 0;
  r.s.on("POST", ROUTES.switchOut, async (e) => {
    n += 1;
    if (n === 1) return new Promise(() => {});
    const ep = r.v().state?.epoch || E1;
    return answer(recOf(e, { kind: "switch-out", silence: 30 + n }), pub({ epoch: ep, revision: 30 + n, silent: true }));
  });
  r.ran = 0;
  r.out.gateStart(() => { r.ran += 1; });
  await settle();
  check("the barrier sent, unanswered", r.s.posts(ROUTES.switchOut).length === 1 && r.ran === 0, [r.s.posts(ROUTES.switchOut).length, r.ran]);
  return r;
}

S.TestABarrierLostPastItsDeadlineFreesTheNextStart = async () => {
  // S3, Q2, Q9: lost at 30 s, its record read back done: the latch goes
  // with it, nothing starts, and the next start needs a barrier of its own.
  const r = await barrierRig();
  r.s.on("GET", ROUTES.operation, async (e) => readBackOf(e, { silence: 4 }));
  r.c.advance(REQUEST_MS);
  r.out.tick();
  await settle();
  check("past 30 s its record read back done: nothing starts, and the bar asks for Play again",
    r.ran === 0 && r.s.gets(ROUTES.operation).length >= 1 && r.v().line === WORDS.startAgain && r.v().phase === PHASE.browser,
    [r.ran, r.s.gets(ROUTES.operation).length, r.v().line, r.v().phase]);
  r.out.gateStart(() => { r.ran += 1; });
  await settle();
  check("Play again sends a barrier of its own, and starts on its answer alone", r.s.posts(ROUTES.switchOut).length === 2 && r.ran === 1, [r.s.posts(ROUTES.switchOut).length, r.ran]);
};

S.TestEveryEndOfABarrierFreesTheNextStart = async () => {
  // Q9: a barrier its epoch's end made unknown, and one a newer pick
  // superseded, free the next start as its record does.
  {
    const r = await barrierRig();
    r.out.streamError(r.serial);
    r.open();
    r.frame(pub({ epoch: E2, revision: 1, silent: true }));
    await settle();
    check("a restart makes it unknown: nothing starts, and the bar asks for Play again", r.ran === 0 && r.v().line === WORDS.startAgain, [r.ran, r.v().line]);
    r.out.gateStart(() => { r.ran += 1; });
    await settle();
    check("the next start sends a barrier of its own in the new epoch, and starts on its answer", r.s.posts(ROUTES.switchOut).length === 2 && r.s.posts(ROUTES.switchOut)[1].body.op.epoch === E2 && r.ran === 1,
      [r.s.posts(ROUTES.switchOut).map((e) => e.body.op.epoch), r.ran]);
  }
  {
    const r = await barrierRig({ browser: { playing: true } });
    r.s.on("POST", ROUTES.replace, async (e) => answer(recOf(e, { kind: "replace", status: "refused", error: "stale", effect: "none", sent: 1, of: 4, last: "conflict" }), pub({ revision: 4, silent: true })));
    await r.out.pick("bridge");
    await settle();
    check("a pick of the bridge meanwhile, refused with nothing changed: the browser's resume sends a barrier of its own and resumes on its answer",
      r.s.posts(ROUTES.switchOut).length === 2 && r.b.calls.includes("resume") && r.ran === 0 && r.v().output === "browser", [r.s.posts(ROUTES.switchOut).length, r.b.calls, r.ran]);
  }
  {
    // ...and one refused before it ran.
    const r = await started2({ latest: pub({ revision: 3, silent: true }) });
    let n = 0;
    r.s.on("POST", ROUTES.switchOut, async (e) => { n += 1; return n === 1 ? refusal("operation_conflict", null) : answer(recOf(e, { kind: "switch-out", silence: 5 }), pub({ revision: 5, silent: true })); });
    let ran = 0;
    r.out.gateStart(() => { ran += 1; });
    await settle();
    check("a barrier refused before it ran starts nothing", ran === 0 && r.v().line === WORDS.conflict, [ran, r.v().line]);
    r.out.gateStart(() => { ran += 1; });
    await settle();
    check("the next start sends a barrier of its own, and starts on its answer", r.s.posts(ROUTES.switchOut).length === 2 && ran === 1, [r.s.posts(ROUTES.switchOut).length, ran]);
  }
};

S.TestAReloadKeepsANewerPicksSupersession = async () => {
  // S4, Q4, Q10: round 2's V11 case (a switch to this browser lost, then a
  // pick of the bridge from an empty browser, which ends at once and sends
  // nothing), then a reload over a copy of its session storage, and a
  // second over the first's: the switch-out read back done, its handover
  // with it, moves nothing, and neither document holds the phase for it.
  const ma = new Map();
  const a = rig({ storage: storageOf(ma), output: "bridge", latest: playing({ revision: 3 }), browser: { queue: [] } });
  a.open();
  a.frame(a.latest);
  await settle();
  a.s.on("POST", ROUTES.switchOut, async () => "lost");
  a.s.on("GET", ROUTES.operation, async () => new Promise(() => {}));
  await a.out.pick("browser");
  await settle();
  check("the switch to this browser lost: unconfirmed", a.v().phase === PHASE.unconfirmed, a.v().phase);
  await a.out.pick("bridge");
  await settle();
  check("the newer pick, at once: the bridge, nothing sent", a.v().output === "bridge" && a.v().phase === PHASE.bridge && a.s.posts().length === 1, [a.v().output, a.v().phase, a.s.posts().length]);
  const doc = (storage, held) => {
    const r = rig({ storage, latest: playing({ revision: 9 }) });
    r.s.on("GET", ROUTES.operation, async (e) => { await held.p; return readBackOf(e, { silence: 5, handover: handoverOf() }); });
    return r;
  };
  const mb = new Map(ma);
  const gb = gate();
  const b = doc(storageOf(mb), gb);
  check("the reload: the bridge, its phase not held", b.v().output === "bridge" && b.v().phase === PHASE.bridge && b.v().line !== WORDS.unconfirmed, [b.v().output, b.v().phase, b.v().line]);
  b.open();
  b.frame(b.latest);
  await settle();
  const gc = gate();
  const c = doc(storageOf(new Map(mb)), gc);
  check("a second reload, over the first's storage: the bridge, its phase not held", c.v().output === "bridge" && c.v().phase === PHASE.bridge && c.v().line !== WORDS.unconfirmed, [c.v().output, c.v().phase, c.v().line]);
  c.open();
  c.frame(c.latest);
  await settle();
  gb.open();
  gc.open();
  await settle();
  for (const [n, r] of [["the reload", b], ["the second reload", c]]) {
    check(`${n}: the switch-out read back done moves nothing: the bridge, nothing taken`,
      r.s.gets(ROUTES.operation).length >= 1 && r.v().output === "bridge" && r.v().phase === PHASE.bridge && !r.b.calls.some((x) => x.startsWith("take")),
      [r.s.gets(ROUTES.operation).length, r.v().output, r.v().phase, r.b.calls]);
  }
};

S.TestABarrierRefusedForNoPlayerLetsItsStartGoOn = async () => {
  // A barrier refused with a not-offered word (the console's player taken
  // away meanwhile): no player is offered, so the start it held goes on in
  // this browser, as a start does where none is offered, and as a refused
  // switch to the bridge's resume already does.
  const r = await started2({ latest: pub({ revision: 3, silent: true }) });
  r.s.on("POST", ROUTES.switchOut, async () => refusal("player_not_offered", null, 409, "this bridge offers no player of its own"));
  let ran = 0;
  const permits = [];
  r.out.gateStart((p) => { ran += 1; permits.push(p); });
  await settle();
  check("refused for no player: the start goes on in this browser, with no permit to ask", ran === 1 && permits[0] === null && r.v().notOffered, [ran, permits, r.v().notOffered]);
  r.out.gateStart(() => { ran += 1; });
  await settle();
  check("and the next start goes on at once, nothing sent", ran === 2 && r.s.posts(ROUTES.switchOut).length === 1, [ran, r.s.posts(ROUTES.switchOut).length]);
};

// ---- Round 4: no play the bar did not start sounds outside the gate ----
//
// The browser's own pause and resume (a call, another app's audio) are the
// element's pause() and play() called by the case, never through audio.js.

S.TestTheBrowsersOwnResumeBesideAPlayingBridgeStaysPaused = async () => {
  // T1(a): another controller starts the bridge while a call has the
  // browser paused; the call ends and the browser resumes by itself.
  const r = await gatedPlaying();
  r.frame(playing({ revision: 20 }));
  await settle();
  r.el.pause();
  await settle();
  const plays = r.el.plays.length;
  const posts = r.s.posts().length;
  r.el.browserPlay();
  await settle();
  check("the browser's own resume beside the bridge playing: the element ends paused", r.el.paused && !r.audio.snapshot().playing, [r.el.paused, r.audio.snapshot().playing]);
  check("no play of the bar's after it, nothing sent", r.el.plays.length === plays + 1 && r.s.posts().length === posts, [r.el.plays.slice(plays), r.s.posts().length - posts]);
  check("and the bar says the bridge plays", r.out.view().line === WORDS.bridgePlaying, r.out.view().line);
};

S.TestTheBrowsersOwnResumeBesideASilentBridgeGoesThroughTheGate = async () => {
  // T1(b): the same beside a silent bridge: one barrier, then one play of
  // the bar's, and the intent it sets carries the album on.
  const r = await gatedPlaying();
  r.el.pause();
  await settle();
  const plays = r.el.plays.length;
  const posts = r.s.posts(ROUTES.switchOut).length;
  r.el.browserPlay();
  await settle();
  check("beside a silent bridge the browser's own resume plays again through a barrier and one play of the bar's",
    !r.el.paused && r.s.posts(ROUTES.switchOut).length === posts + 1 && r.el.plays.length === plays + 2, [r.el.paused, r.s.posts(ROUTES.switchOut).length - posts, r.el.plays.slice(plays)]);
  r.el.end();
  await settle();
  check("its intent set: the track's end plays the next track", !r.el.paused && r.audio.snapshot().index === 1, [r.el.paused, r.audio.snapshot().index]);
};

S.TestAPlayMarkLivesOnlyUntilItsEventOrItsSettlement = async () => {
  // T1(c), W1: a play the browser refuses at once, and one made on an
  // element already playing, leave no mark a later play of the browser's
  // own could take.
  const r = await gatedPlaying();
  r.audio.toggle();
  await settle();
  r.el.playMode = "deny";
  r.audio.toggle();
  await settle();
  check("the reader's Play, refused by the browser: paused, and said", r.el.paused && !r.audio.snapshot().playing && r.audio.snapshot().error === "Press play to start.",
    [r.el.paused, r.audio.snapshot().playing, r.audio.snapshot().error]);
  r.el.playMode = "resolve";
  r.frame(playing({ revision: 20 }));
  await settle();
  r.el.browserPlay();
  await settle();
  check("a refused play left no mark: the browser's own play beside the bridge playing ends paused", r.el.paused, r.el.paused);
  r.frame(pub({ revision: 21, silent: true }));
  await settle();
  r.audio.toggle();
  await settle();
  check("the reader's Play again: playing", !r.el.paused, r.el.paused);
  r.audio.start();
  await settle();
  r.frame(playing({ revision: 22 }));
  await settle();
  r.el.pause();
  await settle();
  r.el.browserPlay();
  await settle();
  check("a play on an element already playing left no mark: the browser's own play ends paused", r.el.paused, r.el.paused);
};

S.TestTheBrowsersOwnResumeWaitingOnItsGateEndsForTheReader = async () => {
  // T1(d), W4: while the browser's own resume waits on its barrier the bar
  // shows it starting; the reader's Play/Pause cancels it, and a queue the
  // reader replaces meanwhile plays in its place.
  const r = await gatedPlaying();
  r.el.pause();
  await settle();
  const h1 = gate();
  r.hold = h1;
  r.el.browserPlay();
  await settle();
  check("the browser's own resume waits on a barrier, the element paused, shown starting", r.el.paused && r.audio.snapshot().loading && r.s.posts(ROUTES.switchOut).length === 2,
    [r.el.paused, r.audio.snapshot().loading, r.s.posts(ROUTES.switchOut).length]);
  const plays = r.el.plays.length;
  r.audio.toggle();
  await settle();
  check("the reader's Play/Pause while it waits cancels it, asking nothing", !r.audio.snapshot().loading && r.s.posts(ROUTES.switchOut).length === 2, [r.audio.snapshot().loading, r.s.posts(ROUTES.switchOut).length]);
  h1.open();
  await settle();
  check("its barrier's answer then resumes nothing", r.el.paused && r.el.plays.length === plays, [r.el.paused, r.el.plays.slice(plays)]);
  r.audio.toggle();
  await settle();
  r.el.pause();
  await settle();
  const h2 = gate();
  r.hold = h2;
  r.el.browserPlay();
  await settle();
  const before = r.el.plays.length;
  r.audio.playQueue([flac(7), flac(8)], 0);
  await settle();
  h2.open();
  await settle();
  const s = r.audio.snapshot();
  check("a queue replaced while it waits: the replacement plays, the old track never resumes",
    s.track?.path === "Album/07.flac" && !r.el.paused && r.el.plays.slice(before).every((src) => /07\.flac/.test(src)) && r.el.plays.length === before + 1, [s.track?.path, r.el.paused, r.el.plays.slice(before)]);
};

S.TestAnAdmittedResumeOfTheBrowsersOwnGoesOnAtTheTracksEnd = async () => {
  // W3: the protective pause is no cancellation: with no player offered the
  // browser's own resume is admitted at once, and once every queued event
  // has run the track's end still plays the next one.
  const r = await pageRig({ gate: true, noFrame: true });
  r.s.on("GET", ROUTES.now, async () => ({ status: 409, body: { error: "player_not_offered", message: "no player" } }));
  await r.out.sampleNow();
  await settle();
  r.audio.playQueue([flac(1), flac(2)], 0);
  await settle();
  r.el.metadata(200);
  r.el.pause();
  await settle();
  r.el.browserPlay();
  await settle();
  check("no player offered: the browser's own resume is admitted, playing", !r.el.paused && r.audio.snapshot().playing, [r.el.paused, r.audio.snapshot().playing]);
  r.el.end();
  await settle();
  check("every queued event run, the track's end plays the next track", !r.el.paused && r.audio.snapshot().index === 1, [r.el.paused, r.audio.snapshot().index]);
};

S.TestTheBrowsersOwnResumeNeverTakesAReadersPlace = async () => {
  // W5: a row the reader played waits on its barrier; the old track's own
  // resume asks with a continuation's priority and takes nothing of it.
  const r = await gatedPlaying();
  const held = gate();
  r.hold = held;
  r.audio.playQueue([flac(7), flac(8)], 0);
  await settle();
  r.el.pause();
  await settle();
  const plays = r.el.plays.length;
  r.el.browserPlay();
  await settle();
  check("the old track's own resume while the reader's row waits: paused, no play of the bar's", r.el.paused && r.el.plays.length === plays + 1, [r.el.paused, r.el.plays.slice(plays)]);
  held.open();
  await settle();
  check("the barrier's done plays the reader's row", r.audio.snapshot().track?.path === "Album/07.flac" && !r.el.paused && /07\.flac/.test(r.el.plays.at(-1) || ""), [r.audio.snapshot().track?.path, r.el.plays]);
};

S.TestARejectedPlayEndsTheIntentToPlay = async () => {
  // W8: a play the browser refuses ends what this browser meant to play,
  // wherever the bar made it: the retry after an error, a repeat-one replay.
  const r = await gatedPlaying({ tracks: [flac(1), flac(2), flac(3), flac(4), flac(5)] });
  r.el.playMode = "deny";
  r.el.fail(2);
  await settle();
  check("the retry's play refused: paused, not playing, said", r.el.paused && !r.audio.snapshot().playing && r.audio.snapshot().error === "Press play to start.",
    [r.el.paused, r.audio.snapshot().playing, r.audio.snapshot().error]);
  r.el.playMode = "resolve";
  let plays = r.el.plays.length;
  let posts = r.s.posts(ROUTES.switchOut).length;
  r.audio.removeAt(0);
  await settle();
  check("its intent gone: the removed row's successor starts nothing", r.el.plays.length === plays && r.s.posts(ROUTES.switchOut).length === posts, [r.el.plays.slice(plays), r.s.posts(ROUTES.switchOut).length - posts]);
  r.audio.toggle();
  await settle();
  r.audio.cycleRepeat();
  r.audio.cycleRepeat();
  r.el.playMode = "deny";
  r.el.end();
  await settle();
  check("a repeat-one replay refused: paused, said", r.el.paused && r.audio.snapshot().error === "Press play to start.", [r.el.paused, r.audio.snapshot().error]);
  r.el.playMode = "resolve";
  plays = r.el.plays.length;
  posts = r.s.posts(ROUTES.switchOut).length;
  r.audio.removeAt(0);
  await settle();
  check("its intent gone too: the next removal starts nothing", r.el.plays.length === plays && r.s.posts(ROUTES.switchOut).length === posts, [r.el.plays.slice(plays), r.s.posts(ROUTES.switchOut).length - posts]);
};

// notOfferedResume is a browser playing at 42 s whose pick of the bridge is
// refused as not offered, so it resumes at once, with no permit, its play
// deferred to the track's metadata.
async function notOfferedResume() {
  const r = await gatedPlaying();
  r.el.currentTime = 42;
  r.s.on("POST", ROUTES.replace, async () => refusal("player_not_offered", null, 409, "this bridge offers no player of its own"));
  await r.out.pick("bridge");
  await settle();
  check("refused as not offered: this browser the output, its resume waiting for the metadata", r.out.view().output === "browser" && r.out.view().notOffered && r.el.paused, [r.out.view().output, r.out.view().notOffered, r.el.paused]);
  return r;
}

S.TestADeferredStartWithNoPermitAsksTheGateThatHoldsWhenItRuns = async () => {
  // W9: a player offered since, playing, before the metadata: the deferred
  // play asks the gate as it is then, which refuses it.
  const r = await notOfferedResume();
  r.frame(playing({ revision: 20 }));
  await settle();
  const plays = r.el.plays.length;
  r.el.metadata(200);
  await settle();
  check("a player offered since that plays: the deferred play plays nothing", r.el.paused && r.el.plays.length === plays, [r.el.paused, r.el.plays.slice(plays)]);
  check("and the bar says so", r.out.view().line === WORDS.bridgePlaying, r.out.view().line);
};

S.TestADeferredStartWithNoPermitPlaysWhileNoPlayerIsOffered = async () => {
  // W9's other side: still no player offered at the metadata, it plays, from
  // its position.
  const r = await notOfferedResume();
  r.el.metadata(200);
  await settle();
  check("still no player offered: the deferred play plays, from its position", !r.el.paused && r.el.currentTime === 42, [r.el.paused, r.el.currentTime]);
};

// ---- Round 5: a load leaves no protective pause counted, and no gate means no start ----

// oneTask lets the tasks queued so far run, and none of those they queue.
const oneTask = () => new Promise((resolve) => realTimeout(resolve, 0));

S.TestALoadClearsTheProtectivePausesCount = async () => {
  // A load that lands between the protective pause of the browser's own play
  // and that pause's event removes the event, and the count of protective
  // pauses goes with it: the browser's next pause still ends the intent.
  const r = await pageRig({ gate: true, noFrame: true });
  r.s.on("GET", ROUTES.now, async () => ({ status: 409, body: { error: "player_not_offered", message: "no player" } }));
  await r.out.sampleNow();
  await settle();
  r.audio.playQueue([flac(1), flac(2), flac(3)], 0);
  await settle();
  r.el.metadata(200);
  r.el.pause();
  await settle();
  r.el.browserPlay();
  await oneTask();
  r.audio.removeAt(0);
  await settle();
  check("the playing row removed before the protective pause's event: its successor plays", !r.el.paused && r.audio.snapshot().track?.path === "Album/02.flac",
    [r.el.paused, r.audio.snapshot().track?.path]);
  r.el.pause();
  await settle();
  const plays = r.el.plays.length;
  r.audio.removeAt(0);
  await settle();
  check("the browser's next pause ended the intent: the next removal starts nothing",
    r.el.paused && r.el.plays.length === plays && r.audio.snapshot().track?.path === "Album/03.flac", [r.el.paused, r.el.plays.slice(plays), r.audio.snapshot().track?.path]);
};

S.TestALoadBesideASoundingBridgeLeavesTheBrowserSilent = async () => {
  // The same sequence beside the bridge's player playing: its gate refuses
  // the browser's resume at once, so the browser stays silent.
  const r = await gatedPlaying();
  r.frame(playing({ revision: 20 }));
  await settle();
  r.el.pause();
  await settle();
  r.el.browserPlay();
  await oneTask();
  r.audio.removeAt(0);
  await settle();
  r.el.pause();
  await settle();
  const plays = r.el.plays.length;
  r.audio.removeAt(0);
  await settle();
  check("beside the bridge playing the browser stays silent", r.el.paused && r.el.plays.length === plays, [r.el.paused, r.el.plays.slice(plays)]);
  check("and the bar says the bridge plays", r.out.view().line === WORDS.bridgePlaying, r.out.view().line);
};

// unwiredPage is a boot that threw after audio.init() restored a queue and
// set its source, before it wired either gate.
async function unwiredPage() {
  const r = await pageRig({ unwired: true, noFrame: true, saved: { queue: [flac(1), flac(2)], index: 0, at: 0, shuffle: false, repeat: "off" } });
  check("the restore set a source", !!r.el.getAttribute("src"), r.el.getAttribute("src"));
  return r;
}

S.TestAnUnwiredGateRefusesTheBrowsersOwnPlay = async () => {
  const r = await unwiredPage();
  r.el.browserPlay();
  await settle();
  check("the browser's own play with no gate wired: the element ends paused", r.el.paused && !r.audio.snapshot().playing, [r.el.paused, r.audio.snapshot().playing]);
};

S.TestAnUnwiredGateRefusesEveryStart = async () => {
  const r = await unwiredPage();
  check("the lock screen's Play and Next are set", typeof session.handlers.play === "function" && typeof session.handlers.nexttrack === "function",
    [typeof session.handlers.play, typeof session.handlers.nexttrack]);
  session.handlers.play();
  await settle();
  check("the lock screen's Play with no gate wired: nothing plays", r.el.paused && r.el.plays.length === 0, [r.el.paused, r.el.plays]);
  session.handlers.nexttrack();
  await settle();
  check("and its Next: nothing plays and nothing moves", r.el.paused && r.el.plays.length === 0 && r.audio.snapshot().index === 0, [r.el.paused, r.el.plays, r.audio.snapshot().index]);
};

// ---- A resume's wait, a failed track, a deferred start, a handover and the menu ----

// browserResumeWaits pauses the element as the browser does, lets the bar's
// barrier for the browser's own resume be held (r.hold) and resumes it as the
// browser does: the resume then waits on that barrier, shown starting.
async function browserResumeWaits(r) {
  r.el.pause();
  await settle();
  const held = gate();
  r.hold = held;
  r.el.browserPlay();
  await settle();
  return held;
}

S.TestAResumeWaitTheReaderCancelsStopsItsSpinner = async () => {
  const r = await gatedPlaying();
  let shown = null;
  r.audio.subscribe((s) => { shown = s; });
  for (const [how, act] of [["a row clicked", () => r.audio.playQueue([flac(7)], 0)], ["Next", () => r.audio.advance(1)]]) {
    r.frame(pub({ revision: how === "Next" ? 30 : 10, silent: true }));
    await settle();
    const held = await browserResumeWaits(r);
    check(`${how}: the browser's own resume waits on its barrier, shown starting`, r.audio.snapshot().loading && shown?.loading, [r.audio.snapshot().loading, shown?.loading]);
    r.frame(playing({ revision: how === "Next" ? 31 : 20 }));
    await settle();
    act();
    await settle();
    held.open();
    await settle();
    check(`${how} beside the bridge playing, refused, ends the resume and its spinner, the bar told`, !r.audio.snapshot().loading && shown && !shown.loading && r.el.paused,
      [r.audio.snapshot().loading, shown?.loading, r.el.paused]);
  }
};

S.TestRemovingARowThatIsNotPlayingCancelsNoResume = async () => {
  const r = await gatedPlaying({ tracks: [flac(1), flac(2), flac(3), flac(4)] });
  const resumed = async (act) => {
    const held = await browserResumeWaits(r);
    const plays = r.el.plays.length;
    act();
    held.open();
    await settle();
    return r.el.plays.length - plays;
  };
  const removed = await resumed(() => r.audio.removeAt(2));
  check("a row that is not playing removed while the browser's own resume waits: it resumes", removed === 1 && !r.el.paused && r.audio.snapshot().index === 0,
    [removed, r.el.paused, r.audio.snapshot().index]);
  const others = await resumed(() => {
    r.audio.enqueue([flac(5)]);
    r.audio.seek(10);
    r.audio.setVolume(0.5);
    r.audio.setShuffle(false);
    r.audio.cycleRepeat();
  });
  check("an append, a seek, the level, shuffle and repeat meanwhile cancel nothing either", others === 1 && !r.el.paused, [others, r.el.paused]);
};

S.TestRemovingTheOnlyRowLeavesNoTrackAndNothingPlaying = async () => {
  const r = await gatedPlaying({ tracks: [flac(1)] });
  check("playing its one track", !r.el.paused && r.audio.snapshot().index === 0, [r.el.paused, r.audio.snapshot().index]);
  r.audio.removeAt(0);
  await settle();
  const s = r.audio.snapshot();
  check("the queue empty points at no track, and nothing plays", s.queue.length === 0 && s.index === -1 && s.track === null && r.el.paused && !s.playing && !s.loading,
    [s.queue.length, s.index, s.track, r.el.paused, s.playing, s.loading]);
};

// failing is gatedPlaying whose skips past a source that cannot play are held
// until the case fires them, the probe answering that the bridge served it.
async function failing(o = {}) {
  const t = longTimers();
  globalThis.fetch = async () => ({ ok: true, status: 200 });
  const r = await gatedPlaying(o);
  return { r, t };
}

S.TestAnAlbumSkipsPastATrackTheBrowserCannotPlay = async () => {
  // A browser raises the source's error before its metadata, the bar's play
  // still pending, and refuses that play with NotSupportedError: the error's
  // skip moves on, through a barrier of its own.
  const { r, t } = await failing({ pend: true });
  r.el.fail(4);
  await settle();
  check("the source refused before its metadata: the skip scheduled, the bar showing it stopped", t.count(1200) === 1 && !r.audio.snapshot().playing,
    [t.count(1200), r.audio.snapshot().playing]);
  t.fire(1200);
  await settle();
  check("the skip plays the next track on its barrier's done", r.audio.snapshot().index === 1 && /02\.flac/.test(r.el.plays.at(-1) || "") && r.s.posts(ROUTES.switchOut).length === 2,
    [r.audio.snapshot().index, r.el.plays, r.s.posts(ROUTES.switchOut).length]);
};

S.TestTheStopAfterThreeUnplayableTracksStartsNothingMore = async () => {
  const { r, t } = await failing({ pend: true, tracks: [flac(1), flac(2), flac(3), flac(4), flac(5)] });
  for (let i = 0; i < 2; i++) {
    r.el.fail(4);
    await settle();
    t.fire(1200);
    await settle();
  }
  r.el.fail(4);
  await settle();
  const s = r.audio.snapshot();
  check("the third unplayable track in a row: stopped, and said", s.index === 2 && !s.playing && t.count(1200) === 0 && /can't play in this browser/.test(s.error),
    [s.index, s.playing, t.count(1200), s.error]);
  const plays = r.el.plays.length;
  const posts = r.s.posts(ROUTES.switchOut).length;
  r.audio.removeAt(2);
  await settle();
  check("that stop ended the intent: removing its row starts nothing", r.el.plays.length === plays && r.s.posts(ROUTES.switchOut).length === posts,
    [r.el.plays.slice(plays), r.s.posts(ROUTES.switchOut).length - posts]);
};

S.TestASkipUnderRepeatOneMovesPastTheFailedTrack = async () => {
  const { r, t } = await failing({ pend: true });
  r.audio.cycleRepeat();
  r.audio.cycleRepeat();
  check("repeat one", r.audio.snapshot().repeat === "one", r.audio.snapshot().repeat);
  r.el.fail(4);
  await settle();
  t.fire(1200);
  await settle();
  check("under repeat one the skip moves past the failed track and never replays it", r.audio.snapshot().index === 1 && /02\.flac/.test(r.el.plays.at(-1) || ""),
    [r.audio.snapshot().index, r.el.plays]);
  r.el.settlePlays();
  r.el.playMode = "resolve";
  r.el.metadata(200);
  await settle();
  const plays = r.el.plays.length;
  r.el.end();
  await settle();
  check("a track that plays still repeats at its end", r.audio.snapshot().index === 1 && r.el.plays.length === plays + 1 && /02\.flac/.test(r.el.plays.at(-1) || "") && r.el.currentTime === 0 && !r.el.paused,
    [r.audio.snapshot().index, r.el.plays.slice(plays), r.el.currentTime, r.el.paused]);
};

// handedOver is a tab on the bridge picking this browser: its switch-out
// answers done with handover, under a state that shows the bridge playing
// again where `again` says so, and every barrier after it answers done.
async function handedOver(handover, o = {}) {
  store.set(OUTPUT_KEY, "bridge");
  const r = await pageRig({ gate: true, latest: playing({ revision: 3 }) });
  r.n = 0;
  r.s.on("POST", ROUTES.switchOut, async (e) => {
    r.n += 1;
    const rev = 4 + r.n;
    const st = o.again && r.n === 1 ? playing({ revision: rev + 1 }) : pub({ revision: rev, silent: true });
    return answer(recOf(e, { kind: "switch-out", silence: rev, ...(r.n === 1 ? { handover } : {}) }), st);
  });
  await r.out.pick("browser");
  await settle();
  return r;
}

const handoverAt30 = { tracks: [{ id: "x1", path: "Album/01.flac", track: flac(1) }, { id: "x2", path: "Album/02.flac", track: flac(2) }], selected: 0, position: 30, playing: true };

S.TestAPlayingHandoverWhoseSourceFailsBeforeItsMetadataSkips = async () => {
  const t = longTimers();
  globalThis.fetch = async () => ({ ok: true, status: 200 });
  const r = await handedOver(handoverAt30);
  check("the handover taken to play at 30 s, waiting for its metadata", r.el.paused && r.audio.snapshot().index === 0, [r.el.paused, r.audio.snapshot().index]);
  r.el.fail(4);
  await settle();
  t.fire(1200);
  await settle();
  check("its source refused before the metadata: the skip plays the next track on a barrier of its own", r.audio.snapshot().index === 1 && /02\.flac/.test(r.el.plays.at(-1) || "") && r.n === 2,
    [r.audio.snapshot().index, r.el.plays, r.n]);
};

S.TestAHandoverTakenStoppedWhoseSourceFailsStartsNothing = async () => {
  const t = longTimers();
  globalThis.fetch = async () => ({ ok: true, status: 200 });
  const r = await handedOver(handoverAt30, { again: true });
  check("the bridge playing again: the handover taken stopped", r.el.paused && r.out.view().line === WORDS.bridgeAgain, [r.el.paused, r.out.view().line]);
  r.frame(pub({ revision: 9, silent: true }));
  await settle();
  r.el.fail(4);
  await settle();
  t.fire(1200);
  await settle();
  check("its source refused before the metadata: nothing skips, nothing plays", r.audio.snapshot().index === 0 && r.el.plays.length === 0 && r.n === 1,
    [r.audio.snapshot().index, r.el.plays, r.n]);
};

// gatesSeen wraps the page's two gates so a case reads what each was asked
// and what each ran or dropped, in order: a start's ("start asked", "start
// ran"), and what playback does by itself ("skip asked", "skip ran", "skip
// dropped").
function gatesSeen(r) {
  const seen = [];
  r.audio.setStartGate((run, o) => {
    seen.push("start asked");
    r.out.gateStart((p) => { seen.push("start ran"); run(p); }, o);
  }, r.out.cancelStarts);
  r.audio.setContinueGate((permit, run, drop) => {
    seen.push("skip asked");
    r.out.gateContinue(permit, (p) => { seen.push("skip ran"); run(p); }, () => { seen.push("skip dropped"); drop?.(); });
  });
  return seen;
}

S.TestPlayOverAFailedTrackStartsAgain = async () => {
  // skipWaiting's steps, the gates watched before the skip asks: Play over
  // the failed track takes the skip's place, and the barrier's answer runs
  // the reader's start, never the skip.
  const t = longTimers();
  globalThis.fetch = async () => ({ ok: true, status: 200 });
  const r = await gatedPlaying();
  const seen = gatesSeen(r);
  r.el.fail(4);
  await settle();
  const held = gate();
  r.hold = held;
  t.fire(1200);
  await settle();
  check("the failed track shown stopped, its skip waiting on a barrier of its own", !r.audio.snapshot().playing && r.s.posts(ROUTES.switchOut).length === 2 && seen.join() === "skip asked",
    [r.audio.snapshot().playing, r.s.posts(ROUTES.switchOut).length, seen]);
  r.audio.toggle();
  await settle();
  check("Play over it takes the skip's place behind the barrier, asking nothing more", r.s.posts(ROUTES.switchOut).length === 2 && seen.join() === "skip asked,start asked,skip dropped",
    [r.s.posts(ROUTES.switchOut).length, seen]);
  held.open();
  await settle();
  check("on the barrier's done the reader's start runs, the skip never", seen.join() === "skip asked,start asked,skip dropped,start ran", seen);
  check("and plays the next playable track", r.audio.snapshot().index === 1 && /02\.flac/.test(r.el.plays.at(-1) || "") && !r.el.paused,
    [r.audio.snapshot().index, r.el.plays, r.el.paused]);
};

// reloadsAfter is Play over a track whose error (2, network; 3, decode) came
// back after its retry: a start that reloads the track, its retry there again.
const reloadsAfter = (code) => async () => {
  const r = await gatedPlaying();
  r.el.fail(code);
  await settle();
  r.el.metadata(200);
  await settle();
  check(`an error of code ${code} retried at once`, /01\.flac.*_r=/.test(r.el.plays.at(-1) || "") && !r.el.paused, [r.el.plays, r.el.paused]);
  r.el.fail(code);
  await settle();
  check("a second one: it failed, said, stopped", r.audio.snapshot().error === 'Playback failed for "T1".' && !r.audio.snapshot().playing, [r.audio.snapshot().error, r.audio.snapshot().playing]);
  const plays = r.el.plays.length;
  r.audio.toggle();
  await settle();
  check("Play over it reloads the track through a barrier and plays it", r.el.plays.length === plays + 1 && /01\.flac$/.test(r.el.plays.at(-1) || "") && !r.el.paused && r.audio.snapshot().error === "",
    [r.el.plays.slice(plays), r.el.paused, r.audio.snapshot().error]);
  r.el.metadata(200);
  await settle();
  r.el.fail(code);
  await settle();
  check("its automatic retry is there again", r.el.plays.length === plays + 2 && /01\.flac.*_r=/.test(r.el.plays.at(-1) || "") && r.audio.snapshot().error === "",
    [r.el.plays.slice(plays), r.audio.snapshot().error]);
};

S.TestPlayOverATrackThatFailedForGoodReloadsIt = reloadsAfter(2);
S.TestPlayOverATrackThatFailedToDecodeForGoodReloadsIt = reloadsAfter(3);

S.TestPlayOverAFailedLastTrackStopsAtTheEnd = async () => {
  // The stop is the reader's Play's, seen before the skip's timer fires.
  const { r, t } = await failing({ tracks: [flac(1)] });
  r.el.fail(4);
  await settle();
  const plays = r.el.plays.length;
  const posts = r.s.posts(ROUTES.switchOut).length;
  check("the failed last track shown stopped, its skip scheduled, its element not paused", !r.audio.snapshot().playing && t.count(1200) === 1 && !r.el.paused,
    [r.audio.snapshot().playing, t.count(1200), r.el.paused]);
  r.audio.toggle();
  await settle();
  check("Play over it, repeat off, before its skip: through a barrier it stops at the end and plays nothing",
    r.s.posts(ROUTES.switchOut).length === posts + 1 && r.el.paused && !r.audio.snapshot().playing && r.el.plays.length === plays && r.audio.snapshot().index === 0,
    [r.s.posts(ROUTES.switchOut).length - posts, r.el.paused, r.audio.snapshot().playing, r.el.plays.slice(plays), r.audio.snapshot().index]);
  t.fire(1200);
  await settle();
  check("its skip then does nothing more", r.s.posts(ROUTES.switchOut).length === posts + 1 && r.el.plays.length === plays && r.el.paused,
    [r.s.posts(ROUTES.switchOut).length - posts, r.el.plays.slice(plays), r.el.paused]);
};

S.TestTheLockScreensPauseOverAFailedTrackStaysAPause = async () => {
  const { r, held } = await skipWaiting();
  const plays = r.el.plays.length;
  check("the lock screen's Pause is set", typeof session.handlers.pause === "function", typeof session.handlers.pause);
  session.handlers.pause();
  await settle();
  held.open();
  await settle();
  check("the lock screen's Pause while the skip waits: nothing plays, nothing moves", r.el.plays.length === plays && r.audio.snapshot().index === 0 && r.el.paused && !r.audio.snapshot().playing,
    [r.el.plays.slice(plays), r.audio.snapshot().index, r.el.paused]);
};

S.TestAPlayBeforeAHandoversMetadataIsItsOnlyStart = async () => {
  const r = await pageRig({ gate: true, noFrame: true });
  r.s.on("GET", ROUTES.now, async () => ({ status: 409, body: { error: "player_not_offered", message: "no player" } }));
  await r.out.sampleNow();
  await settle();
  r.audio.take({ queue: [flac(1), flac(2)], index: 0, position: 30, playing: true }, true, null);
  await settle();
  r.audio.toggle();
  await settle();
  check("the reader's Play before the metadata plays", !r.el.paused && r.el.plays.length === 1, [r.el.paused, r.el.plays]);
  r.el.metadata(200);
  await settle();
  check("the metadata seeks and starts nothing more", r.el.plays.length === 1 && !r.el.paused && r.el.currentTime === 30 && r.audio.snapshot().playing,
    [r.el.plays, r.el.paused, r.el.currentTime, r.audio.snapshot().playing]);
};

S.TestAPauseBeforeAHandoversMetadataCancelsItsDeferredStart = async () => {
  const r = await handedOver(handoverAt30);
  check("the handover taken, its play deferred to the metadata", r.el.paused && !!r.el.getAttribute("src"), [r.el.paused, r.el.getAttribute("src")]);
  r.audio.toggle();
  await settle();
  check("the reader's Play plays, on a barrier", !r.el.paused && r.n === 2, [r.el.paused, r.n]);
  r.audio.toggle();
  await settle();
  const plays = r.el.plays.length;
  r.el.metadata(200);
  await settle();
  check("the reader's Pause before the metadata: the deferred start plays nothing", r.el.paused && r.el.plays.length === plays && !r.audio.snapshot().playing,
    [r.el.paused, r.el.plays.slice(plays), r.audio.snapshot().playing]);
};

S.TestAHandoverWhoseSelectedEntryIsGoneStartsTheNextKeptEntry = async () => {
  const r = await handedOver({ tracks: [{ id: "a", path: "Album/01.flac", track: flac(1) }, { id: "x", path: "Gone/09.flac" }, { id: "c", path: "Album/03.flac", track: flac(3) }], selected: 1, position: 120, playing: true });
  const s = r.audio.snapshot();
  check("the next kept entry is selected", s.track?.path === "Album/03.flac" && s.queue.length === 2, [s.track?.path, s.queue.length]);
  r.el.metadata(200);
  await settle();
  check("and plays as the handover did, from its start", !r.el.paused && /03\.flac/.test(r.el.plays.at(-1) || "") && r.el.currentTime === 0, [r.el.paused, r.el.plays, r.el.currentTime]);
};

S.TestAHandoverWhoseSelectedLastEntryIsGoneIsTakenStopped = async () => {
  const r = await handedOver({ tracks: [{ id: "a", path: "Album/01.flac", track: flac(1) }, { id: "x", path: "Gone/09.flac" }], selected: 1, position: 120, playing: true });
  check("with no kept entry after it, the first kept entry is selected", r.audio.snapshot().track?.path === "Album/01.flac", r.audio.snapshot().track?.path);
  r.el.metadata(200);
  await settle();
  check("taken stopped, from its start", r.el.paused && r.el.plays.length === 0 && r.el.currentTime === 0 && !r.audio.snapshot().playing,
    [r.el.paused, r.el.plays, r.el.currentTime, r.audio.snapshot().playing]);
};

S.TestATrackThatFailsForGoodPlaysNothingWhenItsBarrierAnswers = async () => {
  const r = await pageRig({ gate: true, noFrame: true });
  r.s.on("GET", ROUTES.now, async () => ({ status: 409, body: { error: "player_not_offered", message: "no player" } }));
  await r.out.sampleNow();
  await settle();
  r.audio.playQueue([flac(1), flac(2)], 0);
  await settle();
  r.el.metadata(200);
  // The bridge's player comes up, silent: a retry of what started with no
  // player offered asks a barrier, held here.
  const held = gate();
  r.s.on("GET", ROUTES.now, async () => ({ body: pub({ epoch: E2, revision: 1, silent: true }), headers: { [CLOCK_HEADER]: new Date(r.c.now()).toISOString() } }));
  r.s.on("POST", ROUTES.switchOut, async (e) => { await held.p; return answer(recOf(e, { kind: "switch-out", silence: 2 }), pub({ epoch: E2, revision: 2, silent: true })); });
  r.out.streamOpen(1);
  r.frame(pub({ epoch: E2, revision: 1, silent: true }));
  await settle();
  r.el.fail(2);
  await settle();
  check("a network error's retry waits on a barrier", r.s.posts(ROUTES.switchOut).length === 1 && r.el.paused, [r.s.posts(ROUTES.switchOut).length, r.el.paused]);
  r.el.fail(2);
  await settle();
  const plays = r.el.plays.length;
  check("a second one meanwhile: it failed, said", r.audio.snapshot().error === 'Playback failed for "T1".', r.audio.snapshot().error);
  held.open();
  await settle();
  check("the barrier's done then plays nothing over the failed track", r.el.paused && r.el.plays.length === plays && !r.audio.snapshot().loading && !r.audio.snapshot().playing,
    [r.el.paused, r.el.plays.slice(plays), r.audio.snapshot().loading]);
};

S.TestAContinuationBehindABarrierLeavesATakenQueueAlone = async () => {
  // A queue output.js hands this browser while a skip waits on its barrier:
  // the skip, let go on, asks again whether the playback it continues is
  // still the one this browser plays, and it is not.
  const { r, held } = await skipWaiting();
  r.audio.take({ queue: [flac(7), flac(8)], index: 0, position: 0, playing: true }, true, () => true);
  await settle();
  check("the taken queue plays from its start while the skip waits", r.audio.snapshot().track?.path === "Album/07.flac" && /07\.flac/.test(r.el.plays.at(-1) || ""),
    [r.audio.snapshot().track?.path, r.el.plays]);
  held.open();
  await settle();
  const s = r.audio.snapshot();
  check("the skip's barrier answers done and moves nothing of it", s.index === 0 && s.track?.path === "Album/07.flac" && !r.el.plays.some((src) => /08\.flac/.test(src)),
    [s.index, s.track?.path, r.el.plays]);
};

S.TestAnUnwiredGateLetsNoTrackGoOnByItself = async () => {
  const r = await unwiredPage();
  r.audio.take({ queue: [flac(1), flac(2)], index: 0, position: 0, playing: true }, true);
  await settle();
  check("a queue taken to play", !r.el.paused, r.el.paused);
  const plays = r.el.plays.length;
  r.el.end();
  await settle();
  check("its end with no gate wired: no next track goes on", r.el.paused && r.audio.snapshot().index === 0 && r.el.plays.length === plays && !r.audio.snapshot().playing,
    [r.el.paused, r.audio.snapshot().index, r.el.plays.slice(plays)]);
};

S.TestTheOldestMarkGoesToTheFirstPlayEventAndNothingUnaskedSounds = async () => {
  // No player offered, the gate counting what it is asked. The browser's own
  // play is queued, then the reader's Pause and Play before any of the
  // element's events: the browser's event takes the reader's mark, so the
  // reader's own event is paused and asked as the browser's; nothing sounds
  // that the gate did not let.
  const r = await pageRig({ unwired: true, noFrame: true });
  let asks = 0;
  r.audio.setStartGate((run) => run(null));
  r.audio.setContinueGate((permit, run) => { asks += 1; run(permit); });
  r.audio.playQueue([flac(1), flac(2)], 0);
  await settle();
  r.el.metadata(200);
  r.el.pause();
  await settle();
  asks = 0;
  const plays = r.el.plays.length;
  r.el.browserPlay();
  r.audio.toggle();
  r.audio.toggle();
  await settle();
  check("playing, through one ask of the gate and one play of the bar's after the reader's", !r.el.paused && r.audio.snapshot().playing && asks === 1 && r.el.plays.length === plays + 3,
    [r.el.paused, r.audio.snapshot().playing, asks, r.el.plays.slice(plays)]);
  r.el.end();
  await settle();
  check("and the track's end plays the next one", !r.el.paused && r.audio.snapshot().index === 1, [r.el.paused, r.audio.snapshot().index]);
};

S.TestTheHarnessElementSettlesWhatALoadDrops = async () => {
  page();
  const el = document.createElement("audio");
  const outcomeOf = async (p) => {
    let out = "pending";
    p.then(() => { out = "resolved"; }, (e) => { out = e?.name || "rejected"; });
    await settle();
    return out;
  };
  const resolved = el.play();
  el.load();
  check("a play whose settlement a load overtakes resolves", (await outcomeOf(resolved)) === "resolved");
  el.playMode = "pend";
  const refused = el.play();
  el.pause();
  el.load();
  check("a play a pause took, the pause overtaken by a load, is refused with AbortError", (await outcomeOf(refused)) === "AbortError");
};

S.TestTheOutputMenuClosesAsTheFocusLeavesIt = async () => {
  store.set(OUTPUT_KEY, "bridge");
  const r = await barPage({ latest: playing({ revision: 3 }) });
  r.out.subscribe(() => {});
  await settle();
  const menu = findAll(r.body, (n) => n.attrs?.id === "np-output-menu")[0];
  const btn = r.find("Output: the bridge's player");
  const [browserPick, bridgePick] = findAll(r.body, (n) => n.tagName === "BUTTON" && n.classList.contains("np-pick"));
  const outside = r.find("Queue");
  const open = () => !menu.hidden && btn.attrs["aria-expanded"] === "true";
  const closed = () => menu.hidden && btn.attrs["aria-expanded"] === "false";
  btn.click();
  check("the menu opens", open(), [menu.hidden, btn.attrs["aria-expanded"]]);
  menu.fire("focusout", { target: bridgePick, relatedTarget: browserPick });
  check("moving between its picks leaves it open", open(), menu.hidden);
  menu.fire("focusout", { target: browserPick, relatedTarget: outside });
  check("Tab past its last pick closes it", closed(), [menu.hidden, btn.attrs["aria-expanded"]]);
  btn.click();
  menu.fire("focusout", { target: bridgePick, relatedTarget: btn });
  check("Shift+Tab back to the Output button closes it", closed(), [menu.hidden, btn.attrs["aria-expanded"]]);
  btn.click();
  let prevented = false;
  btn.fire("mousedown", { preventDefault() { prevented = true; } });
  // A browser moves the focus to the button it presses, unless the press is
  // prevented.
  if (!prevented) menu.fire("focusout", { target: bridgePick, relatedTarget: btn });
  btn.click();
  check("a click on the Output button while the menu is open closes it once", prevented && closed(), [prevented, menu.hidden, btn.attrs["aria-expanded"]]);
};

S.TestTheOutputButtonClaimsNoPopup = async () => {
  const r = await barPage({ latest: pub({ revision: 3, silent: true }) });
  r.out.subscribe(() => {});
  await settle();
  const btn = r.find("Output: this browser");
  check("the Output button found", !!btn);
  check("it claims no popup: its menu is a group of buttons", btn && !("aria-haspopup" in btn.attrs), btn?.attrs);
};

// ---- An explicit Pause, a handover's wait, the failure streak and an abort ----

S.TestAnExplicitPauseCancelsAStartWaitingForTheEpoch = async () => {
  // No frame yet: a row's start waits for the epoch. The lock screen's Pause
  // lets it go, so the first frame sends no barrier, which would pause the
  // bridge's engine, and plays nothing.
  const r = await pageRig({ gate: true, noFrame: true, saved: { queue: [flac(1), flac(2)], index: 0, at: 0, shuffle: false, repeat: "off" }, latest: pub({ revision: 2, silent: true }) });
  r.s.on("POST", ROUTES.switchOut, async (e) => answer(recOf(e, { kind: "switch-out", silence: 3 }), pub({ revision: 3, silent: true })));
  r.audio.playQueue([flac(3)], 0);
  await settle();
  check("the row's start waits for the epoch, said, nothing sent", r.out.view().line === WORDS.startWaits && r.s.posts().length === 0, [r.out.view().line, r.s.posts()]);
  check("the lock screen's Pause is set", typeof session.handlers.pause === "function", typeof session.handlers.pause);
  session.handlers.pause();
  await settle();
  r.out.streamOpen(1);
  r.frame(pub({ revision: 2, silent: true }));
  await settle();
  const s = r.audio.snapshot();
  check("the first frame then sends no barrier and nothing plays", r.s.posts(ROUTES.switchOut).length === 0 && r.el.plays.length === 0 && r.el.paused,
    [r.s.posts(ROUTES.switchOut).length, r.el.plays, r.el.paused]);
  check("the selection the browser held stays", s.queue.length === 2 && s.track?.path === "Album/01.flac" && s.index === 0, [s.queue.length, s.track?.path, s.index]);
  r.c.advance(START_WAIT_MS);
  r.out.tick();
  await settle();
  check("no wait is left to time out", r.out.view().line !== WORDS.startWaits && r.out.view().line !== WORDS.startUnanswered, r.out.view().line);
  r.audio.toggle();
  await settle();
  check("a fresh Play then plays, through a barrier of its own", r.s.posts(ROUTES.switchOut).length === 1 && !r.el.paused && r.el.plays.length === 1 && /01\.flac/.test(r.el.plays[0] || ""),
    [r.s.posts(ROUTES.switchOut).length, r.el.paused, r.el.plays]);
};

S.TestAnExplicitPauseCancelsAStartWaitingOnItsBarrier = async () => {
  // A row clicked beside a silent bridge waits on its barrier; the lock
  // screen's Pause, and then the bar's Pause on a second row, let it go: the
  // barrier's answer plays nothing, the selection stays, and Play still plays.
  const r = await gatedPlaying({ bar: true });
  for (const [how, pause] of [["the lock screen's Pause", () => session.handlers.pause()], ["the bar's Pause", () => r.find("Pause").click()]]) {
    const held = gate();
    r.hold = held;
    const posts = r.s.posts(ROUTES.switchOut).length;
    r.audio.playQueue([flac(7), flac(8)], 0);
    await settle();
    check(`${how}: the row waits on its barrier`, r.s.posts(ROUTES.switchOut).length === posts + 1 && !r.el.paused, [r.s.posts(ROUTES.switchOut).length - posts, r.el.paused]);
    const plays = r.el.plays.length;
    pause();
    await settle();
    held.open();
    await settle();
    let s = r.audio.snapshot();
    check(`${how}: the barrier's answer plays nothing, the selection stays`,
      r.el.plays.length === plays && r.el.paused && !s.playing && s.queue.length === 3 && s.track?.path === "Album/01.flac",
      [r.el.plays.slice(plays), r.el.paused, s.playing, s.queue.length, s.track?.path]);
    r.find("Play").click();
    await settle();
    s = r.audio.snapshot();
    check(`${how}: a fresh Play then plays what the browser held`, !r.el.paused && r.el.plays.length === plays + 1 && /01\.flac/.test(r.el.plays.at(-1) || "") && s.track?.path === "Album/01.flac",
      [r.el.paused, r.el.plays.slice(plays), s.track?.path]);
  }
};

S.TestAnExplicitPauseCancelsAPlayThatTookASkipsPlace = async () => {
  // Play over a failed track takes the skip's place behind its barrier; the
  // lock screen's Pause then lets it go, and the next track never plays.
  const { r, held } = await skipWaiting();
  r.audio.toggle();
  await settle();
  const plays = r.el.plays.length;
  session.handlers.pause();
  await settle();
  held.open();
  await settle();
  check("the barrier's answer plays nothing and moves nothing", r.el.plays.length === plays && r.audio.snapshot().index === 0 && r.el.paused && !r.audio.snapshot().playing,
    [r.el.plays.slice(plays), r.audio.snapshot().index, r.el.paused]);
  r.audio.toggle();
  await settle();
  check("a fresh Play then plays the next playable track", r.audio.snapshot().index === 1 && /02\.flac/.test(r.el.plays.at(-1) || "") && !r.el.paused,
    [r.audio.snapshot().index, r.el.plays.slice(plays), r.el.paused]);
};

// heldBarrier answers the next barriers when the case lets held go: done at
// revision 20 beside a silent bridge, or refused under the DSD check.
function heldBarrier(r, held, { refuse = false } = {}) {
  r.s.on("POST", ROUTES.switchOut, async (e) => {
    await held.p;
    return refuse
      ? answer(recOf(e, { kind: "switch-out", status: "refused", error: "check", effect: "none", last: "maintenance" }), pub({ revision: 20, silent: true, hold: "check" }))
      : answer(recOf(e, { kind: "switch-out", silence: 20 }), pub({ revision: 20, silent: true }));
  });
}

S.TestAPauseDuringAHandoversWaitStopsItsSpinner = async () => {
  // A playing handover at 30 s waits for its metadata, shown starting; the
  // lock screen's Pause shows it stopped at once, and its metadata then
  // plays nothing.
  const r = await handedOver(handoverAt30);
  let shown = null;
  r.audio.subscribe((s) => { shown = s; });
  check("the handover waits for its metadata, shown starting", r.el.paused && shown?.loading === true, [r.el.paused, shown?.loading]);
  session.handlers.pause();
  check("the lock screen's Pause shows it stopped at once", shown && !shown.playing && !shown.loading && !r.audio.snapshot().loading, [shown?.playing, shown?.loading]);
  await settle();
  r.el.metadata(200);
  await settle();
  check("its metadata then plays nothing, and it stays shown stopped", r.el.plays.length === 0 && r.el.paused && !shown.playing && !shown.loading,
    [r.el.plays, r.el.paused, shown.playing, shown.loading]);
};

S.TestAReaderPlaySupersedesAHandoversDeferredStart = async () => {
  // The reader's Play during a positioned handover's wait, its barrier held:
  // the metadata seeks and plays nothing, and the Play plays once admitted.
  const r = await handedOver(handoverAt30);
  const held = gate();
  heldBarrier(r, held);
  r.audio.toggle();
  await settle();
  r.el.metadata(200);
  await settle();
  check("the metadata first: the seek to 30 s and no play before the Play is admitted", r.el.currentTime === 30 && r.el.plays.length === 0 && r.el.paused,
    [r.el.currentTime, r.el.plays, r.el.paused]);
  held.open();
  await settle();
  check("admitted, the Play plays once, at 30 s", r.el.plays.length === 1 && !r.el.paused && r.el.currentTime === 30 && r.audio.snapshot().playing,
    [r.el.plays, r.el.paused, r.el.currentTime, r.audio.snapshot().playing]);
};

S.TestARefusedReaderPlayDuringAHandoversWaitShowsItStopped = async () => {
  // The same Play, its barrier refused: the seek stays, nothing plays, and
  // the bar shows the handover stopped, its spinner gone.
  const r = await handedOver(handoverAt30);
  const held = gate();
  heldBarrier(r, held, { refuse: true });
  r.audio.toggle();
  await settle();
  r.el.metadata(200);
  await settle();
  held.open();
  await settle();
  const s = r.audio.snapshot();
  check("refused: the seek to 30 s, no play, shown stopped and not starting", r.el.currentTime === 30 && r.el.plays.length === 0 && r.el.paused && !s.playing && !s.loading,
    [r.el.currentTime, r.el.plays, r.el.paused, s.playing, s.loading]);
};

// failsAndSkips is the current track failing, its source refused, and its
// skip fired, through a barrier of its own.
async function failsAndSkips(r, t) {
  r.el.fail(4);
  await settle();
  t.fire(1200);
  await settle();
}

S.TestATrackThatPlaysToItsEndBreaksTheFailureStreak = async () => {
  // Bad, good, bad, good, bad, good: each good track plays to its end, so no
  // three failures come in a row and the album reaches its sixth track.
  const { r, t } = await failing({ pend: true, tracks: [flac(1), flac(2), flac(3), flac(4), flac(5), flac(6)] });
  for (let i = 0; i < 3; i++) {
    await failsAndSkips(r, t);
    r.el.metadata(200);
    await settle();
    if (i < 2) {
      r.el.end();
      await settle();
    }
  }
  const s = r.audio.snapshot();
  check("the sixth track plays, no stop said", s.index === 5 && /06\.flac/.test(r.el.plays.at(-1) || "") && s.playing && !/next tracks/.test(s.error),
    [s.index, r.el.plays.at(-1), s.playing, s.error]);
};

S.TestThreeFailuresInARowStopOnTheThirdThoughEachHadItsPlayEvent = async () => {
  // Each unplayable track's play event comes before its error: that play
  // breaks no streak, and the third in a row stops, said.
  const { r, t } = await failing({ pend: true, tracks: [flac(1), flac(2), flac(3), flac(4), flac(5)] });
  let played = 0;
  for (let i = 0; i < 3; i++) {
    if (r.audio.snapshot().playing) played += 1;
    r.el.fail(4);
    await settle();
    if (i < 2) {
      t.fire(1200);
      await settle();
    }
  }
  const s = r.audio.snapshot();
  check("each of the three had its play event before its error", played === 3, played);
  check("the third in a row stops, said", s.index === 2 && !s.playing && t.count(1200) === 0 && /can't play in this browser/.test(s.error),
    [s.index, s.playing, t.count(1200), s.error]);
};

S.TestAFailureAfterARepeatOneReplayStartsANewStreak = async () => {
  // Repeat one: two tracks fail, the third plays to its end and is replayed,
  // and its replay's failure is the first of a new streak, its skip scheduled.
  const { r, t } = await failing({ pend: true, tracks: [flac(1), flac(2), flac(3), flac(4)] });
  r.audio.cycleRepeat();
  r.audio.cycleRepeat();
  await failsAndSkips(r, t);
  await failsAndSkips(r, t);
  check("two failures skip to the third track", r.audio.snapshot().index === 2 && /03\.flac/.test(r.el.plays.at(-1) || ""), [r.audio.snapshot().index, r.el.plays]);
  r.el.metadata(200);
  await settle();
  const plays = r.el.plays.length;
  r.el.end();
  await settle();
  check("it plays to its end and is replayed, from its start", r.el.plays.length === plays + 1 && /03\.flac/.test(r.el.plays.at(-1) || "") && r.el.currentTime === 0,
    [r.el.plays.slice(plays), r.el.currentTime]);
  r.el.fail(4);
  await settle();
  const s = r.audio.snapshot();
  check("the replay's failure is the first of a new streak: its skip scheduled, no stop said", t.count(1200) === 1 && s.error === `Can't play "T3" in this browser.`,
    [t.count(1200), s.error]);
};

S.TestAfterAnAbortTheButtonDoesWhatItShows = async () => {
  // A fetch the user aborted after playback began (code 1) fires abort and
  // no pause, so the bar still shows Pause: pressed, it pauses and asks the
  // gate nothing; stopped, it shows Play, which starts through the gate.
  const r = await gatedPlaying({ bar: true });
  let asks = 0;
  r.audio.setStartGate((run, o) => { asks += 1; r.out.gateStart(run, o); }, r.out.cancelStarts);
  r.el.error = { code: 1 };
  r.el.fire("abort");
  await settle();
  const pause = r.find("Pause");
  check("after the abort the bar still shows Pause over a playing element", !!pause && !r.el.paused, [!!pause, r.el.paused]);
  const posts = r.s.posts(ROUTES.switchOut).length;
  const plays = r.el.plays.length;
  pause?.click();
  await settle();
  check("pressed, it pauses and asks the gate nothing", r.el.paused && asks === 0 && r.s.posts(ROUTES.switchOut).length === posts && r.el.plays.length === plays,
    [r.el.paused, asks, r.s.posts(ROUTES.switchOut).length - posts, r.el.plays.slice(plays)]);
  const play = r.find("Play");
  check("stopped, it shows Play", !!play && !r.audio.snapshot().playing, [!!play, r.audio.snapshot().playing]);
  const [asked, sent, played] = [asks, r.s.posts(ROUTES.switchOut).length, r.el.plays.length];
  play?.click();
  await settle();
  check("and Play starts through the gate, a barrier of its own, the track it showed", asks === asked + 1 && r.s.posts(ROUTES.switchOut).length === sent + 1 && !r.el.paused && r.el.plays.length === played + 1 &&
    r.audio.snapshot().index === 0 && /01\.flac/.test(r.el.plays.at(-1) || ""),
    [asks - asked, r.s.posts(ROUTES.switchOut).length - sent, r.el.paused, r.el.plays.slice(played), r.audio.snapshot().index]);
};

S.TestTheBrowsersOwnPlayTakesTheSlotAPauseLetGo = async () => {
  // A row's start behind a held barrier, let go by the lock screen's Pause:
  // the browser's own play then takes that barrier, as it would take no
  // barrier at all, and resumes on its answer what the browser held.
  const r = await gatedPlaying();
  const held = gate();
  r.hold = held;
  r.audio.playQueue([flac(7), flac(8)], 0);
  await settle();
  session.handlers.pause();
  await settle();
  const plays = r.el.plays.length;
  r.el.browserPlay();
  await settle();
  check("the browser's own play waits on the barrier in flight, shown starting, nothing more sent",
    r.el.paused && r.audio.snapshot().loading && r.s.posts(ROUTES.switchOut).length === 2, [r.el.paused, r.audio.snapshot().loading, r.s.posts(ROUTES.switchOut).length]);
  held.open();
  await settle();
  check("and resumes on its answer what the browser held", !r.el.paused && r.audio.snapshot().track?.path === "Album/01.flac" && r.el.plays.length === plays + 2,
    [r.el.paused, r.audio.snapshot().track?.path, r.el.plays.slice(plays)]);
};

S.TestABarrierWhoseStartAPauseLetGoEndsQuietly = async () => {
  // A row's barrier never answers; the lock screen's Pause lets its start go,
  // and at 30 s the barrier is lost and read back done: the bar comes back to
  // this browser's phase saying nothing of a start, and Play still plays.
  const r = await gatedPlaying();
  r.s.on("GET", ROUTES.operation, async (e) => readBackOf(e, { silence: 9 }));
  r.hold = gate();
  r.audio.playQueue([flac(7), flac(8)], 0);
  await settle();
  const plays = r.el.plays.length;
  session.handlers.pause();
  await settle();
  r.c.advance(REQUEST_MS);
  r.out.tick();
  await settle();
  const v = r.out.view();
  check("lost and read back done: this browser's phase, no line of a start, nothing played",
    r.s.gets(ROUTES.operation).length >= 1 && v.phase === PHASE.browser && v.line === "" && r.el.plays.length === plays && r.audio.snapshot().track?.path === "Album/01.flac",
    [r.s.gets(ROUTES.operation).length, v.phase, v.line, r.el.plays.slice(plays), r.audio.snapshot().track?.path]);
  r.audio.toggle();
  await settle();
  check("Play then plays through a barrier of its own", !r.el.paused && r.el.plays.length === plays + 1 && r.s.posts(ROUTES.switchOut).length === 3,
    [r.el.paused, r.el.plays.slice(plays), r.s.posts(ROUTES.switchOut).length]);
};

S.TestAPlayAfterAnExplicitPauseOutlivesThatPausesEvent = async () => {
  // The bar's Pause lets the row's start go and queues the element's pause
  // event; a fresh Play before that event takes the barrier in flight; the
  // event, which the element's own pause fires too, cancels nothing of it.
  const r = await gatedPlaying();
  const held = gate();
  r.hold = held;
  r.audio.playQueue([flac(7), flac(8)], 0);
  await settle();
  const plays = r.el.plays.length;
  r.audio.toggle();
  r.audio.toggle();
  await settle();
  check("the fresh Play waits on the barrier in flight, nothing more sent", r.s.posts(ROUTES.switchOut).length === 2 && r.el.paused, [r.s.posts(ROUTES.switchOut).length, r.el.paused]);
  held.open();
  await settle();
  const s = r.audio.snapshot();
  check("the barrier's answer plays the fresh Play, what the browser held, never the row",
    !r.el.paused && r.el.plays.length === plays + 1 && /01\.flac/.test(r.el.plays.at(-1) || "") && s.track?.path === "Album/01.flac" && s.queue.length === 3,
    [r.el.paused, r.el.plays.slice(plays), s.track?.path, s.queue.length]);
  r.el.end();
  await settle();
  check("and what it means to play goes on at the track's end", !r.el.paused && r.audio.snapshot().index === 1, [r.el.paused, r.audio.snapshot().index]);
};

// ---- A resume a pause overtook, the bar's Pause shown at once, and a Stop ----

// overtakenResume is track 1 paused by the reader while a row's start waits
// on its barrier, held; the browser's own resume of track 1 queues its play
// event, and the lock screen's Pause comes before that event, so the event
// runs, the barrier answers as it ends (reply), and the Pause's own pause
// event comes last. plays counts the plays before the browser's own.
async function overtakenResume(reply) {
  const r = await gatedPlaying();
  r.audio.toggle();
  await settle();
  const held = gate();
  r.s.on("POST", ROUTES.switchOut, async (e) => {
    await held.p;
    return reply(e);
  });
  r.audio.playQueue([flac(7), flac(8)], 0);
  await settle();
  check("track 1 paused, the row's start waits on its barrier", r.el.paused && r.audio.snapshot().track?.path === "Album/01.flac" && r.s.posts(ROUTES.switchOut).length === 2,
    [r.el.paused, r.audio.snapshot().track?.path, r.s.posts(ROUTES.switchOut).length]);
  const plays = r.el.plays.length;
  r.el.browserPlay();
  session.handlers.pause();
  r.el.addEventListener("play", function once() {
    r.el.removeEventListener("play", once);
    held.open();
  });
  await settle();
  return { r, plays };
}

// overtakenResumeEnds checks what that resume leaves: track 1 not played
// again, the row the Pause let go of not played, and nothing played after
// the browser's own, track 1 selected, paused and shown stopped.
function overtakenResumeEnds(r, plays, how) {
  const after = r.el.plays.slice(plays + 1);
  const s = r.audio.snapshot();
  check(`${how}: the paused track is not played again`, !after.some((src) => /01\.flac/.test(src)), after);
  check(`${how}: the row the Pause let go of is not played`, !after.some((src) => /07\.flac/.test(src)), after);
  check(`${how}: nothing plays after the browser's own, track 1 selected, paused and shown stopped`,
    r.el.plays.length === plays + 1 && r.el.paused && s.index === 0 && s.track?.path === "Album/01.flac" && !s.playing && !s.loading,
    [r.el.plays.slice(plays), r.el.paused, s.index, s.track?.path, s.playing, s.loading]);
}

S.TestTheBrowsersOwnResumeAPauseOvertookPlaysNothingOnItsBarriersDone = async () => {
  const { r, plays } = await overtakenResume((e) => answer(recOf(e, { kind: "switch-out", silence: 20 }), pub({ revision: 20, silent: true })));
  overtakenResumeEnds(r, plays, "the barrier answered done beside a silent bridge");
};

S.TestTheBrowsersOwnResumeAPauseOvertookPlaysNothingOnANoPlayerRefusal = async () => {
  const { r, plays } = await overtakenResume(() => refusal("player_not_offered", null, 409, "this bridge offers no player of its own"));
  check("the barrier refused as no player offered", r.out.view().notOffered, r.out.view().notOffered);
  overtakenResumeEnds(r, plays, "the barrier refused as no player offered");
};

S.TestTheBrowsersOwnResumeAPauseOvertookAsksNothingWhereNoPlayerIsOffered = async () => {
  // No player offered, so the gate lets a start go on at once: the browser's
  // own resume of the paused track, its play event queued before the lock
  // screen's Pause, asks nothing when that event comes; a resume of the
  // browser's own made after the Pause still plays.
  const r = await pageRig({ gate: true, noFrame: true });
  r.s.on("GET", ROUTES.now, async () => ({ status: 409, body: { error: "player_not_offered", message: "no player" } }));
  await r.out.sampleNow();
  await settle();
  r.audio.playQueue([flac(1), flac(2)], 0);
  await settle();
  r.el.metadata(200);
  r.audio.toggle();
  await settle();
  check("no player offered, track 1 paused", r.out.view().notOffered && r.el.paused && r.audio.snapshot().track?.path === "Album/01.flac",
    [r.out.view().notOffered, r.el.paused, r.audio.snapshot().track?.path]);
  const plays = r.el.plays.length;
  r.el.browserPlay();
  session.handlers.pause();
  await settle();
  const s = r.audio.snapshot();
  check("the resume the Pause overtook asks nothing: no play after the browser's own, paused and shown stopped",
    r.el.plays.length === plays + 1 && r.el.paused && !s.playing && !s.loading && s.track?.path === "Album/01.flac",
    [r.el.plays.slice(plays), r.el.paused, s.playing, s.loading, s.track?.path]);
  r.el.browserPlay();
  await settle();
  check("a resume of the browser's own made after the Pause still plays", !r.el.paused && r.audio.snapshot().playing && r.el.plays.length === plays + 3 && /01\.flac/.test(r.el.plays.at(-1) || ""),
    [r.el.paused, r.audio.snapshot().playing, r.el.plays.slice(plays)]);
};

S.TestAfterAnAbortThePausePressedShowsPlayAtOnce = async () => {
  // A fetch the user aborted (code 1) fires abort and no pause. The bar's
  // Pause pressed pauses and shows Play at once, before the element's pause
  // event; that Play pressed before the event asks the gate once and plays
  // the track the bar showed, and what it means to play goes on at its end.
  const r = await gatedPlaying({ bar: true });
  let asks = 0;
  r.audio.setStartGate((run, o) => { asks += 1; r.out.gateStart(run, o); }, r.out.cancelStarts);
  r.el.error = { code: 1 };
  r.el.fire("abort");
  await settle();
  const posts = r.s.posts(ROUTES.switchOut).length;
  const plays = r.el.plays.length;
  r.find("Pause")?.click();
  const shown = r.find("Play") ? "Play" : (r.find("Pause") ? "Pause" : "");
  check("pressed, the Pause pauses and shows Play at once, before its pause event, asking the gate nothing",
    shown === "Play" && r.el.paused && asks === 0 && r.s.posts(ROUTES.switchOut).length === posts, [shown, r.el.paused, asks, r.s.posts(ROUTES.switchOut).length - posts]);
  r.find(shown)?.click();
  check("the control shown, pressed before that event, does what it shows: a Pause asks nothing, a Play one start",
    (shown === "Pause" && asks === 0) || (shown === "Play" && asks === 1), [shown, asks]);
  await settle();
  const s = r.audio.snapshot();
  check("one start, through a barrier of its own, plays the track the bar showed",
    asks === 1 && r.s.posts(ROUTES.switchOut).length === posts + 1 && !r.el.paused && r.el.plays.length === plays + 1 && /01\.flac/.test(r.el.plays.at(-1) || "") && s.index === 0 && s.track?.path === "Album/01.flac",
    [asks, r.s.posts(ROUTES.switchOut).length - posts, r.el.paused, r.el.plays.slice(plays), s.index, s.track?.path]);
  r.el.end();
  await settle();
  check("and what it means to play goes on at the track's end", !r.el.paused && r.audio.snapshot().index === 1 && /02\.flac/.test(r.el.plays.at(-1) || ""),
    [r.el.paused, r.audio.snapshot().index, r.el.plays.slice(plays)]);
};

S.TestAStopLetsGoOfAStartWaitingForTheEpoch = async () => {
  // No frame yet: a row's start waits for the epoch. The lock screen's Stop
  // clears the queue and lets the start go: the first frame sends no barrier
  // and plays nothing, and the queue stays empty. Play on it does nothing, and
  // a row played after it plays.
  const r = await pageRig({ gate: true, noFrame: true, saved: { queue: [flac(1), flac(2)], index: 0, at: 0, shuffle: false, repeat: "off" }, latest: pub({ revision: 2, silent: true }) });
  r.s.on("POST", ROUTES.switchOut, async (e) => answer(recOf(e, { kind: "switch-out", silence: 3 }), pub({ revision: 3, silent: true })));
  r.audio.playQueue([flac(7), flac(8)], 0);
  await settle();
  check("the row's start waits for the epoch, said, nothing sent", r.out.view().line === WORDS.startWaits && r.s.posts().length === 0, [r.out.view().line, r.s.posts()]);
  check("the lock screen's Stop is set", typeof session.handlers.stop === "function", typeof session.handlers.stop);
  session.handlers.stop();
  await settle();
  r.out.streamOpen(1);
  r.frame(pub({ revision: 2, silent: true }));
  await settle();
  let s = r.audio.snapshot();
  check("the first frame then sends no barrier and nothing plays, the queue empty",
    r.s.posts(ROUTES.switchOut).length === 0 && r.el.plays.length === 0 && r.el.paused && s.queue.length === 0 && s.index === -1 && !s.track,
    [r.s.posts(ROUTES.switchOut).length, r.el.plays, r.el.paused, s.queue.length, s.index]);
  r.c.advance(START_WAIT_MS);
  r.out.tick();
  await settle();
  check("no wait is left to time out", r.out.view().line !== WORDS.startWaits && r.out.view().line !== WORDS.startUnanswered, r.out.view().line);
  session.handlers.play();
  await settle();
  check("Play on the cleared queue does nothing", r.s.posts(ROUTES.switchOut).length === 0 && r.el.plays.length === 0 && r.audio.snapshot().index === -1,
    [r.s.posts(ROUTES.switchOut).length, r.el.plays, r.audio.snapshot().index]);
  r.audio.playQueue([flac(9)], 0);
  await settle();
  s = r.audio.snapshot();
  check("a row played after the Stop plays, through a barrier of its own",
    r.s.posts(ROUTES.switchOut).length === 1 && !r.el.paused && r.el.plays.length === 1 && /09\.flac/.test(r.el.plays[0] || "") && s.track?.path === "Album/09.flac",
    [r.s.posts(ROUTES.switchOut).length, r.el.paused, r.el.plays, s.track?.path]);
};

S.TestAStopLetsGoOfAStartWaitingOnItsBarrier = async () => {
  // A row clicked beside a silent bridge waits on its barrier, held; the lock
  // screen's Stop clears the queue and lets the start go: the barrier's answer
  // plays nothing and the queue stays empty. Play on it does nothing, and a
  // row played after it plays.
  const r = await gatedPlaying();
  const held = gate();
  r.hold = held;
  r.audio.playQueue([flac(7), flac(8)], 0);
  await settle();
  check("the row waits on its barrier", r.s.posts(ROUTES.switchOut).length === 2, r.s.posts(ROUTES.switchOut).length);
  const plays = r.el.plays.length;
  session.handlers.stop();
  await settle();
  held.open();
  await settle();
  let s = r.audio.snapshot();
  check("the barrier's answer plays nothing, the queue empty",
    r.el.plays.length === plays && r.el.paused && !s.playing && s.queue.length === 0 && s.index === -1 && !s.track,
    [r.el.plays.slice(plays), r.el.paused, s.playing, s.queue.length, s.index]);
  session.handlers.play();
  await settle();
  check("Play on the cleared queue does nothing", r.s.posts(ROUTES.switchOut).length === 2 && r.el.plays.length === plays && r.audio.snapshot().index === -1,
    [r.s.posts(ROUTES.switchOut).length, r.el.plays.slice(plays), r.audio.snapshot().index]);
  r.audio.playQueue([flac(9)], 0);
  await settle();
  s = r.audio.snapshot();
  check("a row played after the Stop plays, through a barrier of its own",
    r.s.posts(ROUTES.switchOut).length === 3 && !r.el.paused && r.el.plays.length === plays + 1 && /09\.flac/.test(r.el.plays.at(-1) || "") && s.track?.path === "Album/09.flac",
    [r.s.posts(ROUTES.switchOut).length, r.el.paused, r.el.plays.slice(plays), s.track?.path]);
};

// ---- A reader's action while a switch to this browser is outstanding ----
//
// The switch to this browser takes the bridge's queue and plays it only where
// the reader has done nothing to playback in this browser since it was sent:
// a Stop, a Pause or a row played meanwhile is what the browser keeps, and a
// row played in a document that reads an earlier one's switch back is too. A
// switch to the bridge refused, or refused with nothing changed, resumes
// nothing past the reader's Next. And a resume of the browser's own waiting on
// its barrier plays nothing a cancel or an error's retry would start.

// albums is the library the cases' album pages show, by id.
const albums = new Map();

// libraryRows renders the shipped views.js's album page over tracks, from the
// modules at base, and returns its rows' title buttons (the view on .view):
// the browser's row, which plays its track on the output chosen (playOn),
// where the bar's queue panel, hidden while this browser is chosen, drives the
// bridge. Its fetch answers the albums' details and nothing else, each answer
// parsed afresh, as the server's is: no two requests share a row. An album in
// editions lists the rows of the one it shows (shown, every row by default);
// cover is the album's, none by default, which its rows never state.
async function libraryRows(tracks, { id = "a1", base = dirURL, shown = tracks.length, cover } = {}) {
  albums.set(id, tracks);
  globalThis.fetch = async (url) => {
    const m = /^\/api\/player\/albums\/([^?]+)/.exec(String(url));
    const t = m ? albums.get(decodeURIComponent(m[1])) : null;
    const body = t ? { album: { id: m[1], title: "Album", albumArtist: "Artist", artistId: "", artworkMBID: cover }, tracks: t, variants: null, release: null } : {};
    return { ok: true, status: 200, json: async () => JSON.parse(JSON.stringify(body)) };
  };
  document.title = "Player";
  const views = await import(new URL("views.js", base));
  const view = document.createElement("main");
  await views.renderAlbum(view, { id, gen: () => 1, setToolbar: () => {}, setCrumb: () => {}, trail: [] });
  const rows = findAll(view, (n) => n.classList.contains("track-title"));
  check(`the album page lists its ${shown} rows`, rows.length === shown, rows.length);
  rows.view = view;
  return rows;
}

// theConsole is the console a switch to this browser meets, keeping its
// records as serve's control does: each tab's last operation alone, so that a
// read back of an older one answers operation_gone, and the eight most recent,
// which every publication it makes carries, their handovers left out (k.pub(o)
// is its latest publication, k.publish(st) a new one). routes(s) puts its
// routes on a connection, a reload's too. Its first barrier (k.setup) is lost
// while it runs, read back running at revision 38; the switch that takes the
// bridge's queue, admitted next, ends that barrier's unsent steps (cancelled)
// and runs to done, its silence 40, handing over 09.flac playing, which every
// publication from then on holds as a one-track queue, paused: its answer
// waits for k.held, or, with `lost`, is lost, and a read back of it waits for
// k.readBack. Each later barrier runs to done at a revision above the
// switch's: its answer waits for k.hold where set (once) and, with
// `lostAfter`, is lost, and a read back of it waits for k.backHold; with
// k.stuck (once) it is still running as its answer is lost, its admission
// published above the switch's silence too. A read back of a sequence in
// k.unreachable fails once, as a dropped connection does. k.revs records the
// revisions that history ran at. With `empty` the bridge's queue holds
// nothing, and the switch hands that over.
function theConsole({ lost = false, lostAfter = false, empty = false } = {}) {
  const k = { held: gate(), readBack: { p: Promise.resolve() }, backHold: { p: Promise.resolve() }, hold: null,
    unreachable: new Set(), setup: null, switched: null, revs: { running: 0, switched: 0, after: [], stuck: 0 } };
  const last = new Map();
  const recent = [];
  const keep = (e, rec) => {
    last.set(e.body.op.tab, rec);
    recent.push(rec);
    if (recent.length > 8) recent.shift();
    return rec;
  };
  const summaries = () => recent.map((r) => ({ ...r, handover: null }));
  const handover = empty ? { tracks: [], selected: -1, position: 0, playing: false }
    : { tracks: [{ id: "x9", path: "Album/09.flac", track: flac(9) }], selected: 0, position: 0, playing: true };
  let rev = 38;
  let queue = {};
  k.pub = (o = {}) => pub({ revision: rev, silent: true, ...queue, ...o, operations: summaries() });
  k.publish = (st) => { rev += 1; return { ...st, revision: rev, operations: summaries() }; };
  k.routes = (s) => {
    s.on("POST", ROUTES.switchOut, async (e) => {
      if (!k.setup) {
        k.setup = keep(e, recOf(e, { kind: "switch-out", status: "running", effect: "none", sent: 0, last: "" }));
        return "lost";
      }
      if (e.body.take) {
        Object.assign(k.setup, { status: "cancelled", sent: 0, of: 1, last: "" });
        rev = 40;
        k.revs.switched = rev;
        queue = empty ? {} : { transport: "paused", length: 1, selected: 9, track: { entry: 9, path: "Album/09.flac", named: true, title: "T9", artist: "", album: "",
          codec: "FLAC", bits: 16, rateHz: 44100, channels: 2, duration: 200 } };
        k.switched = keep(e, recOf(e, { kind: "switch-out", silence: rev, handover }));
        const st = k.pub();
        if (lost) return "lost";
        await k.held.p;
        return answer(k.switched, st);
      }
      if (k.stuck) {
        // Still running as its answer is lost: its Pause not answered yet.
        k.stuck = false;
        rev += 1;
        k.revs.stuck = rev;
        keep(e, recOf(e, { kind: "switch-out", status: "running", effect: "none", sent: 0, last: "" }));
        return "lost";
      }
      rev += 1;
      k.revs.after.push(rev);
      const rec = keep(e, recOf(e, { kind: "switch-out", silence: rev }));
      const st = k.pub();
      const h = k.hold;
      k.hold = null;
      if (h) await h.p;
      return lostAfter ? "lost" : answer(rec, st);
    });
    s.on("GET", ROUTES.operation, async (e) => {
      const seq = Number(e.query.get("seq"));
      if (k.unreachable.delete(seq)) return "lost";
      const rec = last.get(e.query.get("tab"));
      if (!rec || rec.seq !== seq) return { status: 404, body: { error: "operation_gone", epoch: E1, revision: rev } };
      if (rec === k.setup) k.revs.running = rev;
      else await (rec === k.switched ? k.readBack : k.backHold).p;
      return { body: { epoch: E1, revision: rev, record: rec } };
    });
  };
  return k;
}

// afterTheSwitch checks the console's history past the switch: every barrier
// it admitted since ran at a revision above the switch's silence.
function afterTheSwitch(k) {
  check("the console's history: each later barrier's silence above the switch's",
    k.revs.after.length > 0 && k.revs.after.every((x) => x > k.revs.switched), k.revs);
}

// switchOutstanding is gatedPlaying beside theConsole, o the options of both:
// a row of the library played, its barrier lost while the console runs it, so
// the bar is unconfirmed with this browser chosen and track 1 playing on;
// then, unless o.pick is false, this browser picked again, which sends the
// switch that takes the bridge's queue (r.switchSeq; its promise k.p).
async function switchOutstanding(o = {}) {
  const r = await gatedPlaying(o);
  const k = theConsole(o);
  k.routes(r.s);
  (await libraryRows([flac(5), flac(6)], { id: "a5" }))[0].click();
  await settle();
  const v = r.out.view();
  check("a row's barrier lost: unconfirmed, this browser chosen, track 1 playing on",
    v.phase === PHASE.unconfirmed && v.output === "browser" && !r.el.paused && r.audio.snapshot().track?.path === "Album/01.flac",
    [v.phase, v.output, r.el.paused, r.audio.snapshot().track?.path]);
  if (o.pick === false) return { r, k };
  k.p = r.out.pick("browser");
  r.switchSeq = r.out.identity().seq;
  await settle();
  check("the switch to this browser sent to take the bridge's queue, unanswered",
    r.s.posts(ROUTES.switchOut).some((e) => e.body.take === true && e.body.op.seq === r.switchSeq) && r.out.view().phase === (o.lost ? PHASE.unconfirmed : PHASE.toBrowser),
    [r.s.posts(ROUTES.switchOut).map((e) => [e.body.take, e.body.op.seq]), r.out.view().phase]);
  check("the console's history: the setup barrier's running read back at a revision below the switch's silence",
    k.revs.running > 0 && k.revs.running < k.revs.switched, k.revs);
  return { r, k };
}

// answered lets the switch's answer go and waits for it.
async function answered(k) {
  k.held.open();
  await k.p;
  await settle();
}

// stopLeftAlone checks what the Stop left once the switch has ended: nothing
// of the handover taken or played, the queue empty at no track, the element
// paused, and this browser the output, in its own phase, nothing said.
function stopLeftAlone(r, how) {
  const s = r.audio.snapshot();
  const v = r.out.view();
  check(`${how}: nothing taken or played, the queue empty as the Stop left it, silent`,
    !r.el.plays.some((src) => /09\.flac/.test(src)) && s.queue.length === 0 && s.index === -1 && r.el.paused && !s.playing,
    [r.el.plays, s.queue.length, s.index, r.el.paused, s.playing]);
  check(`${how}: this browser the output, in its own phase, nothing said`,
    v.output === "browser" && v.phase === PHASE.browser && v.line === "", [v.output, v.phase, v.line]);
}

// pausedOnTrack1 checks that nothing of the handover was taken or played and
// that this browser's own queue is paused on track 1.
function pausedOnTrack1(r, how) {
  const s = r.audio.snapshot();
  check(`${how}: nothing taken or played, this browser's queue paused on track 1`,
    !r.el.plays.some((src) => /09\.flac/.test(src)) && s.queue.length === 3 && s.index === 0 && s.track?.path === "Album/01.flac" && r.el.paused && !s.playing,
    [r.el.plays, s.queue.length, s.index, s.track?.path, r.el.paused, s.playing]);
}

S.TestAStopWhileASwitchToThisBrowserIsOutstandingTakesNothing = async () => {
  const { r, k } = await switchOutstanding();
  session.handlers.stop();
  await settle();
  await answered(k);
  stopLeftAlone(r, "the switch answered done beside a silent bridge after the lock screen's Stop");
};

S.TestAPauseWhileASwitchToThisBrowserIsOutstandingTakesNothing = async () => {
  const { r, k } = await switchOutstanding({ bar: true });
  session.handlers.pause();
  await settle();
  await answered(k);
  pausedOnTrack1(r, "the switch answered done beside a silent bridge after the lock screen's Pause");
  const v = r.out.view();
  check("this browser the output, in its own phase, nothing said", v.output === "browser" && v.phase === PHASE.browser && v.line === "", [v.output, v.phase, v.line]);
  const posts = r.s.posts(ROUTES.switchOut).length;
  r.find("Play")?.click();
  await settle();
  check("the bar's Play then plays track 1, through a barrier of its own",
    r.s.posts(ROUTES.switchOut).length === posts + 1 && !r.el.paused && /01\.flac/.test(r.el.plays.at(-1) || "") && r.audio.snapshot().track?.path === "Album/01.flac",
    [r.s.posts(ROUTES.switchOut).length - posts, r.el.paused, r.el.plays]);
};

S.TestARowWhileASwitchToThisBrowserIsOutstandingPlaysAndTakesNothing = async () => {
  const { r, k } = await switchOutstanding();
  const rows = await libraryRows([flac(7), flac(8)], { id: "a7" });
  const posts = r.s.posts(ROUTES.switchOut).length;
  rows[1].click();
  await settle();
  const sent = r.s.posts(ROUTES.switchOut);
  check("the library's row plays through a barrier of its own, 08.flac selected and playing",
    sent.length === posts + 1 && sent.at(-1).body.take === false && !r.el.paused && r.audio.snapshot().track?.path === "Album/08.flac" && /08\.flac/.test(r.el.plays.at(-1) || ""),
    [sent.length - posts, sent.at(-1)?.body.take, r.el.paused, r.audio.snapshot().track?.path, r.el.plays]);
  await answered(k);
  const s = r.audio.snapshot();
  const v = r.out.view();
  check("the switch answered done beside a silent bridge after the row: nothing taken or played, the row's album playing on",
    !r.el.plays.some((src) => /09\.flac/.test(src)) && s.queue.length === 2 && s.index === 1 && s.track?.path === "Album/08.flac" && !r.el.paused && s.playing,
    [r.el.plays, s.queue.length, s.index, s.track?.path, r.el.paused, s.playing]);
  check("this browser the output, in its own phase, nothing said", v.output === "browser" && v.phase === PHASE.browser && v.line === "", [v.output, v.phase, v.line]);
};

S.TestTheSwitchsLateAnswerLeavesThePhaseARowsLostBarrierSet = async () => {
  // The console runs the switch to done and holds its answer, then admits the
  // row's barrier at a higher revision and runs it, its answer lost.
  const { r, k } = await switchOutstanding({ lostAfter: true });
  const rows = await libraryRows([flac(7), flac(8)], { id: "a7" });
  const posts = r.s.posts(ROUTES.switchOut).length;
  rows[0].click();
  await settle();
  check("the row's barrier lost once the console ran it: unconfirmed again, track 1 playing on",
    r.s.posts(ROUTES.switchOut).length === posts + 1 && r.out.view().phase === PHASE.unconfirmed && r.out.view().line === WORDS.unconfirmed &&
      !r.el.paused && r.audio.snapshot().track?.path === "Album/01.flac",
    [r.s.posts(ROUTES.switchOut).length - posts, r.out.view().phase, r.out.view().line, r.el.paused, r.audio.snapshot().track?.path]);
  await answered(k);
  const s = r.audio.snapshot();
  const v = r.out.view();
  check("the switch's late answer: nothing taken or played, track 1 playing on",
    !r.el.plays.some((src) => /09\.flac/.test(src)) && s.queue.length === 3 && s.track?.path === "Album/01.flac" && !r.el.paused,
    [r.el.plays, s.queue.length, s.track?.path, r.el.paused]);
  check("this browser the output, the phase and the line as the row's lost barrier left them",
    v.output === "browser" && v.phase === PHASE.unconfirmed && v.line === WORDS.unconfirmed, [v.output, v.phase, v.line]);
};

S.TestTheSwitchsAnswerAfterTheBridgePlaysAgainSaysSoAndTakesNothing = async () => {
  const { r, k } = await switchOutstanding();
  session.handlers.pause();
  await settle();
  r.frame(k.publish(playing()));
  await settle();
  await answered(k);
  pausedOnTrack1(r, "the bridge playing again before the switch's answer, after the lock screen's Pause");
  const v = r.out.view();
  check("this browser the output, in its own phase, saying the bridge plays again",
    v.output === "browser" && v.phase === PHASE.browser && v.line === WORDS.bridgeAgain, [v.output, v.phase, v.line]);
};

S.TestAPausesEventAfterThePickOfThisBrowserLetsItsHandoverPlay = async () => {
  // The Pause is the reader's action before the switch was sent, and its
  // pause event, which comes after, is no action of the reader's.
  const { r, k } = await switchOutstanding({ pick: false });
  let events = 0;
  r.el.addEventListener("pause", () => { events += 1; });
  session.handlers.pause();
  k.p = r.out.pick("browser");
  check("the lock screen's Pause, then the pick of this browser before the Pause's event: the switch sent",
    events === 0 && r.el.paused && r.s.posts(ROUTES.switchOut).some((e) => e.body.take === true), [events, r.el.paused, r.s.posts(ROUTES.switchOut).map((e) => e.body.take)]);
  await settle();
  check("the Pause's event came after the switch was sent", events === 1, events);
  await answered(k);
  const s = r.audio.snapshot();
  check("the switch answered done beside a silent bridge: the handover taken, its 09.flac playing, once",
    r.el.plays.filter((src) => /09\.flac/.test(src)).length === 1 && s.queue.length === 1 && s.track?.path === "Album/09.flac" && !r.el.paused,
    [r.el.plays, s.queue.length, s.track?.path, r.el.paused]);
};

S.TestASeekOrAnAddWhileASwitchToThisBrowserIsOutstandingLeavesItsHandoverToPlay = async () => {
  // None of these changes what plays, so the switch's answer still takes the
  // bridge's queue in place of what they left, as it did before.
  const { r, k } = await switchOutstanding({ bar: true });
  const rows = await libraryRows([flac(7)], { id: "a7" });
  findAll(rows.view, (n) => n.tagName === "BUTTON" && n.textContent === "Add to queue")[0]?.click();
  session.handlers.seekto({ seekTime: 10 });
  const vol = r.byClass("np-vol");
  vol.value = "50";
  vol.fire("input");
  r.find("Shuffle")?.click();
  r.find("Repeat off")?.click();
  const s0 = r.audio.snapshot();
  check("an album added, a seek, the level, shuffle and repeat while the switch is outstanding",
    s0.queue.length === 4 && r.el.currentTime === 10 && r.el.volume === 0.5 && s0.shuffle && s0.repeat === "all" && !r.el.paused,
    [s0.queue.length, r.el.currentTime, r.el.volume, s0.shuffle, s0.repeat, r.el.paused]);
  await answered(k);
  const s = r.audio.snapshot();
  check("the switch answered done beside a silent bridge: the handover taken, its 09.flac playing, once",
    r.el.plays.filter((src) => /09\.flac/.test(src)).length === 1 && s.queue.length === 1 && s.track?.path === "Album/09.flac" && !r.el.paused,
    [r.el.plays, s.queue.length, s.track?.path, r.el.paused]);
};

S.TestAStopBeforeTheSwitchsLostAnswerIsReadBackTakesAndStartsNothing = async () => {
  const { r } = await switchOutstanding({ lost: true });
  session.handlers.stop();
  await settle();
  const posts = r.s.posts(ROUTES.switchOut).length;
  r.c.advance(READ_BACK_MS);
  r.out.tick();
  await settle();
  const backs = r.s.gets(ROUTES.operation).map((e) => Number(e.query.get("seq")));
  check("the switch's record read back done after the Stop", backs.includes(r.switchSeq), backs);
  check("no barrier asked for its handover", r.s.posts(ROUTES.switchOut).length === posts, r.s.posts(ROUTES.switchOut).length - posts);
  stopLeftAlone(r, "read back done after the lock screen's Stop");
};

// reloaded is this tab loaded again over the same session storage: every
// shipped module a fresh instance, from a copy of their directory, as a new
// document has them; a console connection of its own, over the console the
// case's routes keep, its GET now answering st; the gate wired as boot.js
// wires it; and the stream's first frame st.
async function reloaded(routes, st) {
  const fs = await import("node:fs");
  const path = await import("node:path");
  const os = await import("node:os");
  const { fileURLToPath, pathToFileURL } = await import("node:url");
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "bar-reload-"));
  process.on("exit", () => fs.rmSync(dir, { recursive: true, force: true }));
  fs.cpSync(fileURLToPath(dirURL), dir, { recursive: true });
  const base = pathToFileURL(dir + path.sep).href;
  const p = page();
  const o = await import(new URL("output.js", base));
  const audio = await import(new URL("audio.js", base));
  audio.init();
  const c = clock();
  const s = server(c);
  s.on("GET", ROUTES.now, async () => ({ body: st, headers: { [CLOCK_HEADER]: new Date(c.now()).toISOString() } }));
  s.on("GET", ROUTES.queue, async () => ({ body: { epoch: st.epoch, readAt: st.revision, queueRev: st.queueRev, token: 1, selected: 0, entries: [] } }));
  routes(s);
  const b = { handover: audio.handover, hasQueue: audio.hasQueue, suspend: audio.suspend, resume: audio.resume, take: audio.take, start: audio.start, mediaSession: audio.setMediaSession };
  const out = o.createOutput(env(s, c, b));
  o.installOutput(out);
  audio.setStartGate(out.gateStart, out.cancelStarts);
  audio.setContinueGate(out.gateContinue);
  out.streamOpen(1);
  out.frame(JSON.stringify(st), 1);
  await settle();
  return { ...p, audio, el: p.audios[0], s, c, out, base };
}

S.TestAStopBeforeAReloadIsNotSeenAndTheMoveComesBackPaused = async () => {
  // What this change leaves as it was: the reader's generation is the
  // document's own, so the reload's read back of the switch knows nothing of
  // the Stop made before it.
  const { r, k } = await switchOutstanding();
  session.handlers.stop();
  await settle();
  const tab = r.out.identity().tab;
  const d = await reloaded(k.routes, k.pub());
  const backs = d.s.gets(ROUTES.operation).filter((e) => e.query.get("tab") === tab).map((e) => Number(e.query.get("seq")));
  check("the reload reads the switch back by its tab's identity", backs.includes(r.switchSeq), backs);
  const s = d.audio.snapshot();
  check("and takes the bridge's queue back paused: 09.flac alone at index 0, nothing played",
    s.queue.length === 1 && s.index === 0 && s.track?.path === "Album/09.flac" && d.el.plays.length === 0 && d.el.paused && !s.playing,
    [s.queue.length, s.index, s.track?.path, d.el.plays, d.el.paused, s.playing]);
  check("nothing asked of the gate, the bar saying to press Play",
    d.s.posts(ROUTES.switchOut).length === 0 && d.out.view().phase === PHASE.browser && d.out.view().line === WORDS.pressPlay,
    [d.s.posts(ROUTES.switchOut).length, d.out.view().phase, d.out.view().line]);
};

S.TestARowPlayedAfterAReloadStaysWhenTheMoveIsReadBack = async () => {
  const { r, k } = await switchOutstanding();
  k.readBack = gate();
  const d = await reloaded(k.routes, k.pub());
  const backs = d.s.gets(ROUTES.operation).map((e) => Number(e.query.get("seq")));
  check("the reload asks for the switch's record, its answer held, unconfirmed meanwhile",
    backs.includes(r.switchSeq) && d.out.view().phase === PHASE.unconfirmed, [backs, d.out.view().phase]);
  const rows = await libraryRows([flac(7), flac(8)], { id: "a7", base: d.base });
  rows[0].click();
  await settle();
  const sent = d.s.posts(ROUTES.switchOut);
  check("the library's row plays in the new document, through a barrier of its own",
    sent.length === 1 && sent[0].body.take === false && !d.el.paused && d.audio.snapshot().track?.path === "Album/07.flac" && /07\.flac/.test(d.el.plays.at(-1) || ""),
    [sent.map((e) => e.body.take), d.el.paused, d.audio.snapshot().track?.path, d.el.plays]);
  k.readBack.open();
  await settle();
  const s = d.audio.snapshot();
  const v = d.out.view();
  check("the switch's record read back done: the row stays, playing, nothing taken",
    !d.el.plays.some((src) => /09\.flac/.test(src)) && s.queue.length === 2 && s.track?.path === "Album/07.flac" && !d.el.paused && s.playing,
    [d.el.plays, s.queue.length, s.track?.path, d.el.paused, s.playing]);
  check("this browser the output, in its own phase, nothing said", v.output === "browser" && v.phase === PHASE.browser && v.line === "", [v.output, v.phase, v.line]);
};

S.TestAHandoverPlaysAndGoesOnWithNoReaderActionBetween = async () => {
  // The switch's own take moves what plays and voids nothing of its permit:
  // the play its metadata defers, and the next track at its end.
  const r = await handedOver(handoverAt30);
  check("the handover taken to play at 30 s, waiting for its metadata",
    r.el.paused && r.audio.snapshot().index === 0 && r.audio.snapshot().queue.length === 2 && r.el.plays.length === 0, [r.el.paused, r.audio.snapshot().index, r.el.plays]);
  r.el.metadata(200);
  await settle();
  check("its metadata in, it plays once, from its position", !r.el.paused && r.el.currentTime === 30 && r.el.plays.length === 1 && /01\.flac/.test(r.el.plays[0] || ""),
    [r.el.paused, r.el.currentTime, r.el.plays]);
  const n = r.n;
  r.el.end();
  await settle();
  check("its end plays the next track on the switch's permit, no barrier",
    !r.el.paused && r.audio.snapshot().index === 1 && r.el.plays.length === 2 && /02\.flac/.test(r.el.plays.at(-1) || "") && r.n === n,
    [r.el.paused, r.audio.snapshot().index, r.el.plays, r.n - n]);
};

// nextDuringASwitchIn is track 1 playing under the bar, the bridge picked:
// this browser stopped for it and the replace sent, its answer reply(e) when
// the case lets it go; before(r, e), where given, runs next, then GET now says
// no player is offered, so the bar drives this browser again, and its Next
// plays track 2 at once. plays counts the plays up to that one.
async function nextDuringASwitchIn(reply, before) {
  const r = await gatedPlaying({ bar: true });
  const held = gate();
  r.s.on("POST", ROUTES.replace, async (e) => { await held.p; return reply(e); });
  const p = r.out.pick("bridge");
  await settle();
  check("the switch to the bridge sent, this browser stopped for it",
    r.s.posts(ROUTES.replace).length === 1 && r.el.paused && r.out.view().phase === PHASE.toBridge, [r.s.posts(ROUTES.replace).length, r.el.paused, r.out.view().phase]);
  if (before) {
    before(r, r.s.posts(ROUTES.replace)[0]);
    await settle();
  }
  r.s.on("GET", ROUTES.now, async () => ({ status: 409, body: { error: "player_not_offered", message: "this bridge offers no player of its own" } }));
  await r.out.sampleNow();
  await settle();
  const next = r.find("Next");
  check("GET now says no player is offered: the bar drives this browser", r.out.view().notOffered && next && !next.disabled, [r.out.view().notOffered, next?.disabled]);
  next?.click();
  await settle();
  check("the bar's Next plays track 2 at once", !r.el.paused && r.audio.snapshot().index === 1 && /02\.flac/.test(r.el.plays.at(-1) || ""), [r.el.paused, r.audio.snapshot().index, r.el.plays]);
  const plays = r.el.plays.length;
  held.open();
  await p;
  await settle();
  return { r, plays };
}

// nextStands checks that the switch's end left the reader's Next standing:
// track 2 playing on, nothing of track 1 played after it, this browser the
// output in its own phase, saying the switch's words.
function nextStands(r, plays, how, line) {
  const after = r.el.plays.slice(plays);
  const v = r.out.view();
  check(`${how}: the Next stands, track 2 playing on, nothing of track 1 played again`,
    !after.some((src) => /01\.flac/.test(src)) && !r.el.paused && r.audio.snapshot().index === 1 && r.audio.snapshot().track?.path === "Album/02.flac",
    [after, r.el.paused, r.audio.snapshot().index]);
  check(`${how}: this browser the output, in its own phase, its words said`,
    v.output === "browser" && v.phase === PHASE.browser && v.line === line, [v.output, v.phase, v.line]);
}

S.TestANextWhileTheSwitchToTheBridgeIsRefusedForNoPlayerStands = async () => {
  const { r, plays } = await nextDuringASwitchIn(() => refusal("player_not_offered", null, 409, "this bridge offers no player of its own"));
  nextStands(r, plays, "the switch refused for no player", "this bridge offers no player of its own");
};

S.TestANextWhileTheSwitchToTheBridgeIsRefusedWithNothingChangedStands = async () => {
  // The console publishes the refusal's terminal record at revision 6, above
  // every publication before it, and the stream delivers that state first;
  // then GET now says no player is offered, and the HTTP answer carrying the
  // same state comes last, not taken again, so no player is offered still.
  const refused = (e) => recOf(e, { kind: "replace", status: "refused", error: "stale", effect: "none", sent: 1, of: 4, last: "conflict" });
  let st = null;
  const { r, plays } = await nextDuringASwitchIn((e) => answer(refused(e), st), (r, e) => {
    st = pub({ revision: 6, silent: true, operations: [refused(e)] });
    r.frame(st);
  });
  check("the refusal's state taken from the stream before its answer, no barrier sent for a resume",
    r.out.view().state?.revision === 6 && r.out.view().notOffered && r.s.posts(ROUTES.switchOut).length === 1,
    [r.out.view().state?.revision, r.out.view().notOffered, r.s.posts(ROUTES.switchOut).length]);
  nextStands(r, plays, "the switch refused with nothing changed", "The player changed since this page last read it: nothing was changed");
};

// resumeQueued is the browser pausing the element that plays and resuming it
// at once, both events still to come, its next barrier held (r.hold): the
// pause's event finds the element playing again, so what this browser meant
// to play stands, and the play's pauses the element and waits on that
// barrier, shown starting.
async function resumeQueued(r, held = gate()) {
  r.hold = held;
  r.el.pause();
  r.el.browserPlay();
  await settle();
  check("the browser's resume waits on its barrier, the element paused, shown starting",
    r.el.paused && r.audio.snapshot().loading && !r.audio.snapshot().playing, [r.el.paused, r.audio.snapshot().loading, r.audio.snapshot().playing]);
  return held;
}

S.TestCancellingAResumeWaitLeavesNothingForItsRetryToPlay = async () => {
  const r = await gatedPlaying({ bar: true });
  const held = await resumeQueued(r);
  const plays = r.el.plays.length;
  r.byClass("np-btn-play").click();
  r.el.fail(2);
  await settle();
  check("the bar's spinner pressed, then a network error: the retry reloads the track and plays nothing",
    r.el.plays.length === plays && r.el.paused && /01\.flac.*_r=/.test(r.el.src), [r.el.plays.slice(plays), r.el.paused, r.el.src]);
  held.open();
  await settle();
  check("the barrier's answer plays nothing either, the element paused",
    r.el.plays.length === plays && r.el.paused && !r.audio.snapshot().playing, [r.el.plays.slice(plays), r.el.paused, r.audio.snapshot().playing]);
};

S.TestAnErrorWhileAResumeWaitsPlaysOnlyOnTheResumesAdmission = async () => {
  const r = await gatedPlaying();
  let held = await resumeQueued(r);
  let plays = r.el.plays.length;
  r.el.fail(2);
  await settle();
  check("a network error while the resume waits on its barrier: the retry reloads the track and plays nothing",
    r.el.plays.length === plays && r.el.paused && /01\.flac.*_r=/.test(r.el.src), [r.el.plays.slice(plays), r.el.paused, r.el.src]);
  held.open();
  await settle();
  check("the resume's admission plays the reloaded track, once",
    r.el.plays.length === plays + 1 && !r.el.paused && /01\.flac.*_r=/.test(r.el.plays.at(-1) || ""), [r.el.plays.slice(plays), r.el.paused]);
  // Track 2, and a resume its barrier refuses: nothing plays at all.
  session.handlers.nexttrack();
  await settle();
  r.el.metadata(200);
  held = gate();
  heldBarrier(r, held, { refuse: true });
  await resumeQueued(r, held);
  plays = r.el.plays.length;
  r.el.fail(2);
  await settle();
  held.open();
  await settle();
  check("on track 2 a network error while its resume waits, then the barrier refused: nothing plays",
    r.audio.snapshot().index === 1 && r.el.plays.length === plays && r.el.paused && !r.audio.snapshot().playing,
    [r.audio.snapshot().index, r.el.plays.slice(plays), r.el.paused, r.audio.snapshot().playing]);
};

// ---- What a switch's end settles, and a failure during a resume's wait ----
//
// A switch to this browser settles, however it ends, only what it shows
// itself: its moving words, which no other operation sets, and its own phase,
// its move or the unconfirmed its own loss set while no other operation of the
// current pick is lost here or inherited and unresolved. And a failure past
// its retry, or a source the browser cannot use, ends a resume of the
// browser's own that waits on its barrier.

S.TestAStopAfterARowRetiresTheSwitchsMovingWordsWhenItIsAnswered = async () => {
  // As the hazard has it: this browser the output and the bar unconfirmed
  // before the pick, so the row's start is admitted as a barrier.
  const { r, k } = await switchOutstanding();
  const rows = await libraryRows([flac(7), flac(8)], { id: "a7" });
  const latch = gate();
  k.hold = latch;
  rows[0].click();
  await settle();
  const row = opKey(E1, r.out.identity().tab, r.out.identity().seq);
  check("the row's barrier sent, its answer held, the bar still moving to this browser",
    r.s.posts(ROUTES.switchOut).at(-1).body.take === false && r.out.pending().includes(row) && r.out.view().phase === PHASE.toBrowser && r.out.view().line === WORDS.toBrowser,
    [r.out.pending(), r.out.view().phase, r.out.view().line]);
  session.handlers.stop();
  await settle();
  check("the lock screen's Stop while the row's answer is held: the queue empty, the row's operation still pending",
    r.audio.snapshot().queue.length === 0 && r.out.pending().includes(row), [r.audio.snapshot().queue.length, r.out.pending()]);
  latch.open();
  await settle();
  check("the row's barrier answered after the Stop: nothing plays, this browser's phase, the switch's moving words still shown",
    r.el.paused && r.out.view().phase === PHASE.browser && r.out.view().line === WORDS.toBrowser, [r.el.paused, r.out.view().phase, r.out.view().line]);
  await answered(k);
  const s = r.audio.snapshot();
  const v = r.out.view();
  check("the switch's answer then retires its moving words: nothing said, this browser's phase",
    v.line === "" && v.phase === PHASE.browser && v.output === "browser", [v.line, v.phase, v.output]);
  check("the queue empty, nothing of the handover played, no operation pending",
    s.queue.length === 0 && !r.el.plays.some((src) => /09\.flac/.test(src)) && r.out.pending().length === 0, [s.queue.length, r.el.plays, r.out.pending()]);
  afterTheSwitch(k);
};

S.TestAnInheritedSwitchLeavesTheWarningOfARowLostSinceTheReload = async () => {
  const { r, k } = await switchOutstanding({ lostAfter: true });
  k.readBack = gate();
  const d = await reloaded(k.routes, k.pub());
  check("the reload asks for the switch's record, its answer held, unconfirmed meanwhile",
    d.s.gets(ROUTES.operation).some((e) => Number(e.query.get("seq")) === r.switchSeq) && d.out.view().phase === PHASE.unconfirmed,
    [d.s.gets(ROUTES.operation).map((e) => e.query.get("seq")), d.out.view().phase]);
  (await libraryRows([flac(7), flac(8)], { id: "a7", base: d.base }))[0].click();
  await settle();
  check("a row in the new document, its barrier's answer lost once the console ran it: unconfirmed, its words said",
    d.s.posts(ROUTES.switchOut).length === 1 && d.out.view().phase === PHASE.unconfirmed && d.out.view().line === WORDS.unconfirmed,
    [d.s.posts(ROUTES.switchOut).length, d.out.view().phase, d.out.view().line]);
  k.readBack.open();
  await settle();
  const s = d.audio.snapshot();
  check("the switch's record read back done: nothing taken, the row's warning kept as the switch settles",
    d.out.view().phase === PHASE.unconfirmed && d.out.view().line === WORDS.unconfirmed && !d.el.plays.some((src) => /09\.flac/.test(src)) &&
      s.queue.length === 3 && s.track?.path === "Album/01.flac",
    [d.out.view().phase, d.out.view().line, d.el.plays, s.queue.length, s.track?.path]);
  d.c.advance(READ_BACK_MS);
  d.out.tick();
  await settle();
  check("the row's own read back then: this browser's phase and the row's own words, nothing pending",
    d.out.view().phase === PHASE.browser && d.out.view().line === WORDS.startAgain && d.out.pending().length === 0,
    [d.out.view().phase, d.out.view().line, d.out.pending()]);
  afterTheSwitch(k);
};

S.TestAnInheritedSwitchLeavesTheWarningOfAnInheritedBarrierStillUnresolved = async () => {
  // Three documents of one tab: the first sends the switch; the second,
  // loaded again over it, plays a row whose barrier the console still runs as
  // its answer is lost; the third, loaded again over the second, inherits the
  // switch and that barrier, both of its pick, and its reader presses the lock
  // screen's Stop, which sends nothing, so no newer barrier runs at the
  // console beside the one still running.
  const { r, k } = await switchOutstanding();
  k.readBack = gate();
  const d1 = await reloaded(k.routes, k.pub());
  k.stuck = true;
  (await libraryRows([flac(5), flac(6)], { id: "a5", base: d1.base }))[0].click();
  await settle();
  const barrier = opKey(E1, d1.out.identity().tab, d1.out.identity().seq);
  check("the second document's row: its barrier lost while the console runs it, published above the switch's silence",
    d1.s.posts(ROUTES.switchOut).length === 1 && d1.out.view().phase === PHASE.unconfirmed && k.revs.stuck > k.revs.switched,
    [d1.s.posts(ROUTES.switchOut).length, d1.out.view().phase, k.revs]);
  const d2 = await reloaded(k.routes, k.pub());
  check("the third document inherits the switch and that barrier, unconfirmed, the switch's record asked for and held",
    d2.out.pending().length === 2 && d2.out.view().phase === PHASE.unconfirmed &&
      d2.s.gets(ROUTES.operation).some((e) => Number(e.query.get("seq")) === r.switchSeq),
    [d2.out.pending(), d2.out.view().phase]);
  session.handlers.stop();
  await settle();
  const s0 = d2.audio.snapshot();
  check("the third document's lock-screen Stop: no barrier asked, its queue empty and paused",
    d2.s.posts(ROUTES.switchOut).length === 0 && s0.queue.length === 0 && s0.index === -1 && d2.el.paused,
    [d2.s.posts(ROUTES.switchOut).length, s0.queue.length, s0.index, d2.el.paused]);
  check("the Stop leaves the bar unconfirmed, both inherited operations pending",
    d2.out.view().phase === PHASE.unconfirmed && d2.out.pending().length === 2, [d2.out.view().phase, d2.out.pending()]);
  k.readBack.open();
  await settle();
  const s = d2.audio.snapshot();
  const v = d2.out.view();
  check("the switch's record read back done: nothing taken or played, the inherited barrier alone pending, its warning kept",
    s.queue.length === 0 && s.index === -1 && d2.el.paused && d2.el.plays.length === 0 && JSON.stringify(d2.out.pending()) === JSON.stringify([barrier]) &&
      v.phase === PHASE.unconfirmed && v.line === WORDS.unconfirmed,
    [s.queue.length, s.index, d2.el.paused, d2.el.plays, d2.out.pending(), v.phase, v.line]);
};

S.TestAGoneSwitchLeavesTheWarningOfARowLostSinceItWasSent = async () => {
  // The console runs the switch, then the row's barrier, both answers lost:
  // once it keeps the row's record it no longer keeps the switch's.
  const { r, k } = await switchOutstanding({ lost: true, lostAfter: true });
  (await libraryRows([flac(7), flac(8)], { id: "a7" }))[0].click();
  await settle();
  const rowSeq = r.out.identity().seq;
  check("the row's barrier lost too once the console ran it: unconfirmed, its words said",
    r.s.posts(ROUTES.switchOut).at(-1).body.op.seq === rowSeq && r.out.view().phase === PHASE.unconfirmed && r.out.view().line === WORDS.unconfirmed,
    [r.out.view().phase, r.out.view().line]);
  k.backHold = gate();
  r.c.advance(READ_BACK_MS);
  r.out.tick();
  await settle();
  const backs = r.s.gets(ROUTES.operation).map((e) => Number(e.query.get("seq")));
  check("read back: the switch's record gone, the row's read back held, the row's warning kept",
    backs.includes(r.switchSeq) && backs.includes(rowSeq) && !r.out.pending().includes(opKey(E1, r.out.identity().tab, r.switchSeq)) &&
      r.out.view().phase === PHASE.unconfirmed && r.out.view().line === WORDS.unconfirmed,
    [backs, r.out.pending(), r.out.view().phase, r.out.view().line]);
  k.backHold.open();
  await settle();
  check("the row's own read back then: this browser's phase and the row's own words, nothing pending",
    r.out.view().phase === PHASE.browser && r.out.view().line === WORDS.startAgain && r.out.pending().length === 0,
    [r.out.view().phase, r.out.view().line, r.out.pending()]);
  afterTheSwitch(k);
};

S.TestASwitchsReadBackClearsItsOwnWarningBesideAnOlderPicksLostBarrier = async () => {
  // The barrier sent under the older pick is still lost here as the switch's
  // record is read back: its own read back failed, and its operation_gone
  // comes later.
  const { r, k } = await switchOutstanding({ lost: true });
  session.handlers.stop();
  await settle();
  k.unreachable.add(k.setup.seq);
  r.c.advance(READ_BACK_MS);
  r.out.tick();
  await settle();
  const setup = opKey(E1, r.out.identity().tab, k.setup.seq);
  check("the switch read back done after the Stop, the older pick's barrier still lost: the switch's own warning cleared at once",
    r.out.pending().includes(setup) && r.out.view().phase === PHASE.browser && r.out.view().line === "", [r.out.pending(), r.out.view().phase, r.out.view().line]);
  r.c.advance(READ_BACK_MS);
  r.out.tick();
  await settle();
  check("that barrier's operation_gone next: nothing pending, the bar as it was",
    r.out.pending().length === 0 && r.out.view().phase === PHASE.browser && r.out.view().line === "", [r.out.pending(), r.out.view().phase, r.out.view().line]);
};

S.TestTheSwitchsAnswerKeepsTheGatesWordsAsItSettlesThePhase = async () => {
  const { r, k } = await switchOutstanding();
  r.frame(k.publish(playing()));
  await settle();
  const rows = await libraryRows([flac(7), flac(8)], { id: "a7" });
  const posts = r.s.posts(ROUTES.switchOut).length;
  rows[0].click();
  await settle();
  check("a row clicked beside the bridge playing: refused, the gate's words said, the phase still the switch's move",
    r.s.posts(ROUTES.switchOut).length === posts && r.out.view().line === WORDS.bridgePlaying && r.out.view().phase === PHASE.toBrowser,
    [r.s.posts(ROUTES.switchOut).length - posts, r.out.view().line, r.out.view().phase]);
  await answered(k);
  const s = r.audio.snapshot();
  const v = r.out.view();
  check("the switch's answer: this browser's phase, the gate's words kept, never the switch's own",
    v.phase === PHASE.browser && v.line === WORDS.bridgePlaying && v.output === "browser", [v.phase, v.line, v.output]);
  check("nothing taken: this browser's queue on track 1",
    !r.el.plays.some((src) => /09\.flac/.test(src)) && s.queue.length === 3 && s.track?.path === "Album/01.flac", [r.el.plays, s.queue.length, s.track?.path]);
};

// failedAndPaused checks that a track that failed past its retry was played
// no more: no play attempt since plays, the element paused, the failure said.
function failedAndPaused(r, plays, how) {
  const s = r.audio.snapshot();
  check(`${how}: no play attempt, the element paused, the failure shown`,
    r.el.plays.length === plays && r.el.paused && !s.playing && s.error === 'Playback failed for "T1".', [r.el.plays.slice(plays), r.el.paused, s.playing, s.error]);
}

S.TestAFailurePastItsRetryEndsAResumeWait = async () => {
  const r = await gatedPlaying();
  const held = await resumeQueued(r);
  check("the resume's barrier pending", r.s.posts(ROUTES.switchOut).length === 2, r.s.posts(ROUTES.switchOut).length);
  const plays = r.el.plays.length;
  r.el.fail(2);
  await settle();
  r.el.fail(2);
  await settle();
  failedAndPaused(r, plays, "a network error while the resume waits, then another past its retry");
  held.open();
  await settle();
  failedAndPaused(r, plays, "the resume's admission then");
};

S.TestAFailurePastItsRetryEndsAResumeWaitAfterAStartWithNoPermit = async () => {
  const r = await pageRig({ gate: true, noFrame: true });
  r.s.on("GET", ROUTES.now, async () => ({ status: 409, body: { error: "player_not_offered", message: "no player" } }));
  await r.out.sampleNow();
  await settle();
  (await libraryRows([flac(1), flac(2), flac(3)], { id: "a1" }))[0].click();
  await settle();
  r.el.metadata(200);
  check("no player offered: the library's row plays at once, with no permit, nothing sent",
    !r.el.paused && r.s.posts().length === 0 && /01\.flac/.test(r.el.plays.at(-1) || ""), [r.el.paused, r.s.posts().length, r.el.plays]);
  // The bridge's player comes up, silent: the stream opens, then its frame.
  const latest = pub({ revision: 3, silent: true });
  r.s.on("GET", ROUTES.now, async () => ({ body: latest, headers: { [CLOCK_HEADER]: new Date(r.c.now()).toISOString() } }));
  const held = gate();
  r.s.on("POST", ROUTES.switchOut, async (e) => { await held.p; return answer(recOf(e, { kind: "switch-out", silence: 4 }), pub({ revision: 4, silent: true })); });
  r.out.streamOpen(1);
  r.frame(latest);
  await settle();
  check("the bridge's player offered since, silent, its state taken", r.out.view().offered && r.out.view().state?.revision === 3,
    [r.out.view().offered, r.out.view().state?.revision]);
  r.el.pause();
  r.el.browserPlay();
  await settle();
  check("the browser's resume waits on its barrier, held", r.s.posts(ROUTES.switchOut).length === 1 && r.el.paused && r.audio.snapshot().loading,
    [r.s.posts(ROUTES.switchOut).length, r.el.paused, r.audio.snapshot().loading]);
  const plays = r.el.plays.length;
  r.el.fail(2);
  await settle();
  r.el.fail(2);
  await settle();
  failedAndPaused(r, plays, "a network error while the resume waits, then another past its retry");
  held.open();
  await settle();
  failedAndPaused(r, plays, "the resume's admission then");
};

S.TestASourceTheBrowserCannotUsePlaysNothingOnTheResumesAdmission = async () => {
  const t = longTimers();
  globalThis.fetch = async () => ({ ok: true, status: 200 });
  const r = await gatedPlaying();
  const held = await resumeQueued(r);
  check("the resume's barrier pending", r.s.posts(ROUTES.switchOut).length === 2, r.s.posts(ROUTES.switchOut).length);
  const plays = r.el.plays.length;
  r.el.fail(4);
  await settle();
  check("a source the browser cannot use while the resume waits: its skip scheduled, nothing played",
    t.count(1200) === 1 && r.el.plays.length === plays, [t.count(1200), r.el.plays.slice(plays)]);
  held.open();
  await settle();
  check("the resume's admission then plays nothing of the failed track",
    r.el.plays.length === plays && r.el.paused && r.audio.snapshot().index === 0, [r.el.plays.slice(plays), r.el.paused, r.audio.snapshot().index]);
  t.fire(1200);
  await settle();
  check("the skip then plays the next track through a barrier of its own, as before",
    r.audio.snapshot().index === 1 && /02\.flac/.test(r.el.plays.at(-1) || "") && !r.el.paused && r.s.posts(ROUTES.switchOut).length === 3,
    [r.audio.snapshot().index, r.el.plays.slice(plays), r.el.paused, r.s.posts(ROUTES.switchOut).length]);
};

// sourceFails is gatedPlaying whose source error probe answers that the
// bridge served the track, the skip past it held until the case fires it.
async function sourceFails(o = {}) {
  const t = longTimers();
  globalThis.fetch = async () => ({ ok: true, status: 200 });
  const r = await gatedPlaying(o);
  return { r, t };
}

S.TestASourceTheBrowserCannotUseShowsNoSpinnerForTheResumeItLeaves = async () => {
  // The browser's resume and the source's failure both queued while the
  // element played: the resume's protective pause comes after the failure.
  const { r } = await sourceFails();
  r.hold = gate();
  r.el.pause();
  r.el.browserPlay();
  r.el.fail(4);
  await settle();
  check("the resume waits on its barrier, and no spinner shows over the track that failed",
    r.s.posts(ROUTES.switchOut).length === 2 && r.el.paused && !r.audio.snapshot().loading && !r.audio.snapshot().playing,
    [r.s.posts(ROUTES.switchOut).length, r.el.paused, r.audio.snapshot().loading, r.audio.snapshot().playing]);
};

S.TestTheBarsPlayOverASourceTheBrowserCannotUseIsAStartThoughAResumeWaits = async () => {
  const { r } = await sourceFails({ bar: true });
  const held = await resumeQueued(r);
  r.el.fail(4);
  await settle();
  r.find("Play")?.click();
  await settle();
  held.open();
  await settle();
  check("the bar's Play over the failed track while the resume waits: a start, which plays track 2 on the barrier's answer",
    r.audio.snapshot().index === 1 && /02\.flac/.test(r.el.plays.at(-1) || "") && !r.el.paused, [r.audio.snapshot().index, r.el.plays, r.el.paused]);
};

S.TestAResumesRefusalAfterASourceTheBrowserCannotUseStillEndsItsSkip = async () => {
  // As before this change: the resume's refusal ends what this browser meant
  // to play, so the skip's timer starts nothing.
  const { r, t } = await sourceFails();
  const held = gate();
  let n = 0;
  r.s.on("POST", ROUTES.switchOut, async (e) => {
    n += 1;
    if (n > 1) return answer(recOf(e, { kind: "switch-out", silence: 20 + n }), pub({ revision: 20 + n, silent: true }));
    await held.p;
    return answer(recOf(e, { kind: "switch-out", status: "refused", error: "check", effect: "none", last: "maintenance" }), pub({ revision: 20, silent: true, hold: "check" }));
  });
  await resumeQueued(r, held);
  check("the resume's barrier pending", r.s.posts(ROUTES.switchOut).length === 2, r.s.posts(ROUTES.switchOut).length);
  const plays = r.el.plays.length;
  r.el.fail(4);
  await settle();
  held.open();
  await settle();
  check("a source the browser cannot use, then the resume's barrier refused: nothing played, paused",
    r.el.plays.length === plays && r.el.paused, [r.el.plays.slice(plays), r.el.paused]);
  const posts = r.s.posts(ROUTES.switchOut).length;
  t.fire(1200);
  await settle();
  check("the skip's timer then asks no barrier and plays nothing of track 2, as before",
    r.s.posts(ROUTES.switchOut).length === posts && r.el.plays.length === plays && r.audio.snapshot().index === 0 && r.el.paused,
    [r.s.posts(ROUTES.switchOut).length - posts, r.el.plays.slice(plays), r.audio.snapshot().index, r.el.paused]);
};

S.TestAResumesAdmissionAfterASourceTheBrowserCannotUseLetsItsSkipGoOn = async () => {
  // The browser's own pause ended what this browser meant to play; its own
  // resume, admitted, means to play again, as before this change, so the
  // skip's timer goes on to track 2 through the gate, the failed source never
  // played.
  const { r, t } = await sourceFails();
  const held = await browserResumeWaits(r);
  check("the browser's own pause delivered, then its resume waiting on its barrier",
    r.s.posts(ROUTES.switchOut).length === 2 && r.el.paused && r.audio.snapshot().loading, [r.s.posts(ROUTES.switchOut).length, r.el.paused, r.audio.snapshot().loading]);
  const plays = r.el.plays.length;
  r.el.fail(4);
  await settle();
  held.open();
  await settle();
  check("a source the browser cannot use, then the resume admitted: nothing of the failed track played",
    r.el.plays.length === plays && r.el.paused, [r.el.plays.slice(plays), r.el.paused]);
  const posts = r.s.posts(ROUTES.switchOut).length;
  t.fire(1200);
  await settle();
  check("the skip's timer then plays track 2 through a barrier of its own, as before",
    r.s.posts(ROUTES.switchOut).length === posts + 1 && r.audio.snapshot().index === 1 && /02\.flac/.test(r.el.plays.at(-1) || "") && !r.el.paused,
    [r.s.posts(ROUTES.switchOut).length - posts, r.audio.snapshot().index, r.el.plays.slice(plays), r.el.paused]);
};

S.TestTheNextTrackAfterASkipStartedWhileAResumeWaitedRetriesItsFirstError = async () => {
  // No player offered as the resume's barrier is held: the skip starts track 2
  // at once, and the resume's late admission leaves track 2's playback alone.
  const { r, t } = await sourceFails();
  const held = await resumeQueued(r);
  r.s.on("GET", ROUTES.now, async () => ({ status: 409, body: { error: "player_not_offered", message: "no player" } }));
  await r.out.sampleNow();
  await settle();
  check("no player offered now, the resume's barrier held", r.out.view().notOffered && r.s.posts(ROUTES.switchOut).length === 2,
    [r.out.view().notOffered, r.s.posts(ROUTES.switchOut).length]);
  r.el.fail(4);
  await settle();
  t.fire(1200);
  await settle();
  check("the skip plays track 2 at once", r.audio.snapshot().index === 1 && /02\.flac/.test(r.el.plays.at(-1) || "") && !r.el.paused,
    [r.audio.snapshot().index, r.el.plays, r.el.paused]);
  r.el.metadata(200);
  held.open();
  await settle();
  const plays = r.el.plays.length;
  r.el.fail(2);
  await settle();
  check("the old barrier admitted after track 2 started: track 2's first network error retries once",
    r.el.plays.length === plays + 1 && /02\.flac.*_r=/.test(r.el.plays.at(-1) || "") && !r.el.paused, [r.el.plays.slice(plays), r.el.paused]);
};

S.TestASkipTimerBeforeAResumesAnswerPlaysNothingOfTheNextTrack = async () => {
  // The skip, asked behind the resume's barrier, takes the resume's place
  // there, which ends what this browser meant to play, as before this change.
  const { r, t } = await sourceFails();
  const held = await resumeQueued(r);
  check("the resume's barrier pending", r.s.posts(ROUTES.switchOut).length === 2, r.s.posts(ROUTES.switchOut).length);
  const plays = r.el.plays.length;
  r.el.fail(4);
  await settle();
  t.fire(1200);
  await settle();
  held.open();
  await settle();
  check("the skip's timer before the resume's barrier answers: no barrier more asked and nothing of track 2 played",
    r.s.posts(ROUTES.switchOut).length === 2 && r.el.plays.length === plays && r.audio.snapshot().index === 0 && r.el.paused,
    [r.s.posts(ROUTES.switchOut).length, r.el.plays.slice(plays), r.audio.snapshot().index, r.el.paused]);
};

S.TestAResumeHeldAcrossTheStopAfterThreeUnplayableTracksStartsNothingAfterIt = async () => {
  const { r, t } = await failing({ pend: true, tracks: [flac(1), flac(2), flac(3), flac(4), flac(5)] });
  for (let i = 0; i < 2; i++) {
    r.el.fail(4);
    await settle();
    t.fire(1200);
    await settle();
  }
  check("two tracks that cannot play skipped: track 3 playing", r.audio.snapshot().index === 2 && !r.el.paused, [r.audio.snapshot().index, r.el.paused]);
  const held = await resumeQueued(r);
  r.el.fail(4);
  await settle();
  check("the third in a row while the browser's resume waits on its barrier: stopped, said",
    t.count(1200) === 0 && /can't play in this browser/.test(r.audio.snapshot().error) && r.s.posts(ROUTES.switchOut).length === 4,
    [t.count(1200), r.audio.snapshot().error, r.s.posts(ROUTES.switchOut).length]);
  held.open();
  await settle();
  const [posts, plays] = [r.s.posts(ROUTES.switchOut).length, r.el.plays.length];
  r.audio.removeAt(2);
  await settle();
  check("the resume admitted after the stop, then the failed row removed: no successor started, nothing more played",
    r.s.posts(ROUTES.switchOut).length === posts && r.el.plays.length === plays && r.el.paused,
    [r.s.posts(ROUTES.switchOut).length - posts, r.el.plays.slice(plays), r.el.paused]);
};

// ---- The console by touch (B1021): where a DSD row plays, the album's
// controls, the phone's times ----
//
// In this browser a DSD row says it cannot play here and, by its catalog way,
// what the bridge's player does with it; the album's count line says how many
// rows the bridge's player plays and points to Output; Play, Shuffle and Add
// to queue are disabled, their reason in the count line, where no row plays
// on the output chosen, by the decision the queue plays by; and the bar keeps
// its seek and both times (a phone shows the times, read-only beside the
// rail, its seek hidden), and says how tall it renders.

// albumParts is an album page's count line and its three action buttons.
const albumParts = (view) => {
  const btn = (text) => findAll(view, (n) => n.tagName === "BUTTON" && n.textContent === text)[0] || null;
  return {
    line: findAll(view, (n) => n.tagName === "P" && /can't play/.test(n.textContent))[0] || null,
    play: btn("Play"), shuffle: btn("Shuffle"), add: btn("Add to queue"),
  };
};

// rowChips is the chip of each row of an album page, "" for a row with none.
const rowChips = (view) => findAll(view, (n) => n.classList.contains("track-why")).map((n) => n.textContent);

const viaBridge = (n, way, o = {}) => dsd(n, { bridge: way === "none" ? { way, reason: "dsd_rate_not_played" } : { way }, ...o });
const DSD_WORDS = "DSD — not playable in a browser";

S.TestADSDRowSaysWhereItPlays = async () => {
  await pageRig();
  const native = viaBridge(1, "native");
  const dop = viaBridge(2, "dop", { rateHz: 5644800 });
  const conv = viaBridge(3, "converted", { rateHz: 11289600 });
  const none = viaBridge(4, "none", { rateHz: 22579200 });
  const bare = dsd(5);
  const w = (t) => playFor(t, "browser");
  const b = (t) => playFor(t, "bridge");
  check("this browser: a native row says the bridge's player plays it, at its rate, natively",
    !w(native).playable && w(native).why && w(native).chip === `${DSD_WORDS} · the bridge's player plays it (DSD64, native)`, w(native));
  check("a DoP row says so as DoP", !w(dop).playable && w(dop).chip === `${DSD_WORDS} · the bridge's player plays it (DSD128, DoP)`, w(dop));
  check("a converted row says converted to PCM, never bit-exact",
    !w(conv).playable && w(conv).chip === `${DSD_WORDS} · the bridge's player plays it (DSD256, converted to PCM)` && !/bit-exact/i.test(w(conv).chip), w(conv));
  check("a row the bridge's player refuses keeps the browser's words alone", !w(none).playable && w(none).chip === DSD_WORDS, w(none));
  check("a row with no bridge field keeps them too", !w(bare).playable && w(bare).chip === DSD_WORDS, w(bare));
  check("the bridge's player chosen: each row's chip as before",
    b(native).playable && b(native).chip === "DSD64, native" && b(dop).chip === "DSD128, DoP" && b(conv).chip === "DSD256, converted to PCM" &&
    !b(none).playable && b(none).chip === "A DSD rate the bridge's DAC does not take" && !b(bare).playable && b(bare).chip === "The bridge's player has not said what it plays",
    [b(native), b(dop), b(conv), b(none), b(bare)]);
  const all = [native, dop, conv, none, bare];
  let rows = await libraryRows(all, { id: "w1" });
  check("this browser's album page draws each row's words", JSON.stringify(rowChips(rows.view)) === JSON.stringify(all.map((t) => w(t).chip)), rowChips(rows.view));
  store.set(OUTPUT_KEY, "bridge");
  await pageRig();
  rows = await libraryRows(all, { id: "w2" });
  check("the bridge's player's album page draws its own", JSON.stringify(rowChips(rows.view)) === JSON.stringify(all.map((t) => b(t).chip)), rowChips(rows.view));
};

S.TestTheAlbumsCountLineSaysHowManyPlayWhere = async () => {
  const mixed = [flac(1, { bridge: { way: "pcm" } }), viaBridge(2, "native"), viaBridge(3, "dop", { rateHz: 5644800 }), viaBridge(4, "none", { rateHz: 22579200 })];
  const words = "3 of 4 can't play in a browser. The bridge's player plays 2 of them: choose it under Output, which says whether it can be chosen now. Download them from their menus instead.";
  const r = await barPage({ latest: pub() });
  r.find("Output: this browser")?.click();
  await settle();
  const pick = () => findAll(r.body, (n) => n.classList.contains("np-pick") && n.textContent.startsWith("The bridge's player"))[0] || null;
  for (const [name, st] of [["the bridge's player free", null], ["held by the DSD check", pub({ revision: 2, hold: "check" })]]) {
    if (st) {
      r.frame(st);
      await settle();
    }
    const rows = await libraryRows(mixed, { id: st ? "n-held" : "n-free" });
    const { line } = albumParts(rows.view);
    check(`${name}: how many, and where they play`, line?.textContent === words, line?.textContent);
    // The line's own words, in no box of their own a phone could hide: the menu
    // that holds a row's Download is there at every width (B2040).
    check(`${name}: Download offered in the line's own words, a menu on every row`,
      !!line && line.children.every((n) => n.tagName === "#TEXT") && mores(rows.view).length === mixed.length, [line?.children.map((n) => n.className), mores(rows.view).length]);
    const p = pick();
    check(`${name}: Output says whether it can be chosen now`,
      st ? p?.disabled === true && p.textContent.includes("The DSD check is playing on the DAC") : p?.disabled === false, [p?.disabled, p?.textContent]);
  }
  {
    const rows = await libraryRows([flac(1), dsd(2), dsd(3)], { id: "n-bare" });
    const { line } = albumParts(rows.view);
    check("rows the bridge's player has not described: no word of it, Download from their menus",
      line?.textContent === "2 of 3 can't play in a browser. Download them from their menus instead.", line?.textContent);
  }
  store.set(OUTPUT_KEY, "bridge");
  await pageRig();
  const rows = await libraryRows(mixed, { id: "n-bridge" });
  const { line } = albumParts(rows.view);
  check("the bridge's player chosen: its count as before", line?.textContent === "1 of 4 can't play on the bridge's player.", line?.textContent);
};

S.TestAnAlbumNoRowOfWhichPlaysHereOffersNoPlayShuffleOrAdd = async () => {
  const r = await pageRig({ gate: true, latest: pub({ revision: 3, silent: true }) });
  r.s.on("POST", ROUTES.switchOut, async (e) => answer(recOf(e, { kind: "switch-out", silence: 4 }), pub({ revision: 4, silent: true })));
  const dsdOnly = [viaBridge(1, "native"), viaBridge(2, "native")];
  let rows = await libraryRows(dsdOnly, { id: "x1" });
  let p = albumParts(rows.view);
  check("no row plays in this browser: Play, Shuffle and Add to queue disabled", p.play?.disabled && p.shuffle?.disabled && p.add?.disabled, [p.play?.disabled, p.shuffle?.disabled, p.add?.disabled]);
  check("their reason in words the page shows, which each names", /^2 of 2 can't play in a browser\. The bridge's player plays them: choose it under Output/.test(p.line?.textContent || "") &&
    !!p.line?.getAttribute("id") && [p.play, p.shuffle, p.add].every((x) => x?.getAttribute("aria-describedby") === p.line.getAttribute("id")),
    [p.line?.textContent, p.line?.getAttribute("id"), p.play?.getAttribute("aria-describedby")]);
  p.play?.click();
  p.shuffle?.click();
  p.add?.click();
  await settle();
  check("a disabled Play sends no barrier and starts nothing", r.s.posts(ROUTES.switchOut).length === 0 && r.el.plays.length === 0 && r.audio.snapshot().queue.length === 0,
    [r.s.posts(ROUTES.switchOut).length, r.el.plays, r.audio.snapshot().queue.length]);
  // The same album with a fresh FLAC copy of its first row, which the queue plays.
  const copy = { kind: "none", contentType: "audio/x-dsf", variantId: "pcm-1", variantContentType: "audio/flac" };
  rows = await libraryRows([viaBridge(1, "native", { play: copy }), viaBridge(2, "native")], { id: "x2" });
  p = albumParts(rows.view);
  check("a row with a copy this browser plays is playable, by the queue's own decision",
    rows[0].getAttribute("aria-disabled") === null && rows[1].getAttribute("aria-disabled") === "true" && JSON.stringify(rowChips(rows.view)) === JSON.stringify(["", `${DSD_WORDS} · the bridge's player plays it (DSD64, native)`]),
    [rows[0].getAttribute("aria-disabled"), rowChips(rows.view)]);
  check("and its album's Play, Shuffle and Add to queue are live", !p.play?.disabled && !p.shuffle?.disabled && !p.add?.disabled && p.play?.getAttribute("aria-describedby") === null,
    [p.play?.disabled, p.shuffle?.disabled, p.add?.disabled]);
  p.play?.click();
  await settle();
  check("its Play asks the barrier and plays the copy", r.s.posts(ROUTES.switchOut).length === 1 && /variant=pcm-1/.test(r.el.plays.at(-1) || ""), [r.s.posts(ROUTES.switchOut).length, r.el.plays]);
  rows = await libraryRows([dsd(1), flac(2)], { id: "x3" });
  p = albumParts(rows.view);
  check("one PCM row beside DSD: all three live in this browser", !p.play?.disabled && !p.shuffle?.disabled && !p.add?.disabled, [p.play?.disabled, p.shuffle?.disabled, p.add?.disabled]);
  store.set(OUTPUT_KEY, "bridge");
  await pageRig();
  rows = await libraryRows(dsdOnly, { id: "x4" });
  p = albumParts(rows.view);
  check("the bridge's player chosen, which plays them: Play and Add to queue live, Shuffle off as before",
    !p.play?.disabled && !p.add?.disabled && p.shuffle?.disabled && p.shuffle?.title === WORDS.noShuffle && !p.line, [p.play?.disabled, p.add?.disabled, p.shuffle?.disabled, p.shuffle?.title, p.line?.textContent]);
  rows = await libraryRows([viaBridge(1, "none"), dsd(2)], { id: "x5" });
  p = albumParts(rows.view);
  check("rows the bridge's player does not play: all three disabled, the reason said",
    p.play?.disabled && p.shuffle?.disabled && p.add?.disabled && p.line?.textContent === "2 of 2 can't play on the bridge's player." && p.add?.getAttribute("aria-describedby") === p.line.getAttribute("id"),
    [p.play?.disabled, p.add?.disabled, p.line?.textContent]);
};

S.TestAnOutputSwitchRedrawsAnAlbumsRowsLineAndControls = async () => {
  const r = await pageRig();
  const tracks = [viaBridge(1, "native"), viaBridge(2, "none", { rateHz: 22579200 })];
  const rows = await libraryRows(tracks, { id: "o1" });
  const view = rows.view;
  const views = await import(new URL("views.js", dirURL));
  // As boot.js wires it (wireOutput): the output picked redraws the route.
  let redrawn = null;
  listen(r.out, { win: window, doc: document, onOutput: () => { redrawn = views.renderAlbum(view, { id: "o1", gen: () => 1, setToolbar: () => {}, setCrumb: () => {}, trail: [] }); } });
  let p = albumParts(view);
  check("this browser: no row plays, the controls off, the line its words",
    p.play?.disabled && p.add?.disabled && /^2 of 2 can't play in a browser\. The bridge's player plays 1 of them/.test(p.line?.textContent || ""), [p.play?.disabled, p.line?.textContent]);
  await r.out.pick("bridge");
  await settle();
  await redrawn;
  p = albumParts(view);
  check("the switch to the bridge's player redraws the page", redrawn !== null && r.out.view().output === "bridge", r.out.view().output);
  check("its rows read the bridge's player's ways", JSON.stringify(rowChips(view)) === JSON.stringify(["DSD64, native", "A DSD rate the bridge's DAC does not take"]), rowChips(view));
  check("its line and its controls follow: Play and Add to queue live", !p.play?.disabled && !p.add?.disabled && p.shuffle?.disabled && p.line?.textContent === "1 of 2 can't play on the bridge's player.",
    [p.play?.disabled, p.add?.disabled, p.line?.textContent]);
};

S.TestTheBarCarriesItsSeekAndBothTimesAndSaysHowTallItIs = async () => {
  const observed = [];
  globalThis.ResizeObserver = class { constructor(fn) { this.fn = fn; } observe(n) { observed.push({ n, fn: this.fn }); } disconnect() {} };
  const r = await pageRig();
  const ticks = [];
  globalThis.setInterval = (fn) => { ticks.push(fn); return 0; };
  const props = {};
  document.documentElement.style.setProperty = (k, v) => { props[k] = v; };
  const np = await import(new URL("nowplaying.js", dirURL));
  np.mount();
  const bar = r.body.children.find((c) => c.attrs.id === "nowplaying");
  const one = (cls) => findAll(bar, (n) => n.classList.contains(cls));
  r.audio.playQueue([flac(1)], 0);
  r.el.metadata(200);
  r.el.currentTime = 42;
  await settle();
  ticks.forEach((fn) => fn());
  const scrub = one("np-scrub")[0];
  const seek = one("np-seek")[0];
  const times = one("np-time");
  check("the bar's scrub row holds the seek and both times", !!scrub && !!seek && scrub.contains(seek) && times.length === 2 && times.every((x) => scrub.contains(x)), [!!scrub, !!seek, times.length]);
  check("the times say where the track is and how long it is", times[0]?.textContent === "0:42" && times[1]?.textContent === "3:20", times.map((x) => x.textContent));
  check("the seek live for a source that seeks", seek?.tagName === "INPUT" && seek.getAttribute("type") === "range" && !seek.disabled, seek?.disabled);
  const watch = observed.find((o) => o.n === bar);
  bar.offsetHeight = 152;
  watch?.fn([]);
  check("the bar's height as it renders is handed to what sits above it", !!watch && props["--np-bar-h"] === "152px", [!!watch, props]);
};

// The seek where it is shown, wider than 768px, lands as it always has: at
// its change alone, never at an input or a pointer's lift, in either output.
S.TestTheSeekLandsOnlyAtItsChange = async () => {
  const r = await barPage();
  r.s.on("POST", ROUTES.replace, async (e) => answer(recOf(e, { kind: "replace", sent: 1, of: 1 }), playing({ revision: 4 })));
  r.s.on("POST", ROUTES.transport, async (e) => answer(recOf(e), playing({ revision: 4 })));
  const seek = r.byClass("np-seek");
  r.audio.playQueue([flac(1)], 0);
  r.el.metadata(200);
  await settle();
  let writes = 0;
  let at = r.el.currentTime;
  Object.defineProperty(r.el, "currentTime", { get: () => at, set: (v) => { writes += 1; at = v; }, configurable: true });
  const down = () => seek.fire("pointerdown", { pointerId: 1, isPrimary: true, pointerType: "mouse" });
  const up = () => seek.fire("pointerup", { pointerId: 1, isPrimary: true, pointerType: "mouse" });
  down();
  seek.value = "500";
  seek.fire("input");
  check("this browser: an input previews and seeks nothing", writes === 0, writes);
  up();
  check("this browser: the pointer's lift seeks nothing", writes === 0, writes);
  seek.fire("change");
  check("this browser: the change lands one seek, where the value was let go", writes === 1 && at === 100, [writes, at]);
  await r.out.pick("bridge");
  await settle();
  const seeks = () => r.s.posts(ROUTES.transport).filter((e) => e.body?.command === "seek").map((e) => e.body.seconds);
  down();
  seek.value = "500";
  seek.fire("input");
  up();
  await settle();
  check("the bridge's player: an input and the pointer's lift send no seek", r.out.view().output === "bridge" && seeks().length === 0, [r.out.view().output, seeks()]);
  seek.fire("change");
  await settle();
  check("the bridge's player: the change sends one seek, where the value was let go", JSON.stringify(seeks()) === "[150]", seeks());
};

// A preview no change has ended (a drag in a window wider than 768px that a
// resize to a phone's width cut short, the seek hidden from under it) holds
// nothing of the 2px rail, a phone's progress there: at each tick the rail
// is where the track is, in either output.
S.TestTheRailFollowsTheTrackPastAPreview = async () => {
  const r = await pageRig();
  r.s.on("POST", ROUTES.replace, async (e) => answer(recOf(e, { kind: "replace", sent: 1, of: 1 }), playing({ revision: 4 })));
  const ticks = [];
  globalThis.setInterval = (fn) => { ticks.push(fn); return 0; };
  const np = await import(new URL("nowplaying.js", dirURL));
  np.mount();
  const bar = r.body.children.find((c) => c.attrs.id === "nowplaying");
  const seek = findAll(bar, (n) => n.classList.contains("np-seek"))[0];
  const rail = findAll(bar, (n) => n.classList.contains("np-rail"))[0];
  const props = {};
  rail.style = { setProperty: (k, v) => { props[k] = v; }, removeProperty: (k) => { delete props[k]; } };
  r.audio.playQueue([flac(1)], 0);
  r.el.metadata(200);
  await settle();
  seek.fire("pointerdown", { pointerId: 1, isPrimary: true, pointerType: "mouse" });
  seek.value = "900";
  seek.fire("input");
  r.el.currentTime = 50;
  ticks[0]?.();
  check("this browser: at the next tick the rail is where the track is", ticks.length === 1 && props["--np-progress"] === "25%", [ticks.length, props["--np-progress"]]);
  r.el.currentTime = 100;
  ticks[0]?.();
  check("this browser: and it follows the track as it plays", props["--np-progress"] === "50%", props["--np-progress"]);
  await r.out.pick("bridge");
  await settle();
  r.c.advance(20000);
  ticks[0]?.();
  const p = r.out.position();
  check("the bridge's player: at the next tick the rail is where its track is",
    r.out.view().output === "bridge" && p > 0 && props["--np-progress"] === `${(p / 300) * 100}%`,
    [r.out.view().output, p, props["--np-progress"]]);
};

// ---- CON025: the bar is one row, and More lays its own controls out again ----
//
// Where a finger may be the bar is one row of its controls, and what that row
// has no room for is reached through More, which lays the bar's own nodes out
// again in rows: no second set of controls, and More asks neither the console
// nor this browser anything.

S.TestTheBarsMoreLaysItsOwnControlsOutAgain = async () => {
  const r = await barPage();
  r.out.subscribe(() => {});
  r.audio.playQueue([flac(1), flac(2)], 0);
  r.el.metadata(200);
  await settle();
  const more = r.find("More controls");
  const extra = r.byClass("np-extra");
  check("the bar holds one More, the last of its extras, folded, naming the bar it lays out",
    !!more && findAll(r.bar, (n) => n.attrs?.["aria-label"] === "More controls").length === 1 && extra?.children[extra.children.length - 1] === more &&
    more.getAttribute("aria-expanded") === "false" && more.getAttribute("aria-controls") === "nowplaying" && !r.bar.classList.contains("npbar-more"),
    [!!more, extra?.children.map((c) => c.attrs["aria-label"]), more?.getAttribute("aria-expanded"), more?.getAttribute("aria-controls")]);
  const asked = r.s.log.length;
  const plays = r.el.plays.length;
  const was = () => JSON.stringify([r.audio.snapshot().playing, r.audio.snapshot().index, r.el.paused, r.el.currentTime]);
  const before = was();
  more?.click();
  check("a press lays the bar out again and says so", r.bar.classList.contains("npbar-more") && more?.getAttribute("aria-expanded") === "true",
    [r.bar.className, more?.getAttribute("aria-expanded")]);
  more?.click();
  check("a second press folds it", !r.bar.classList.contains("npbar-more") && more?.getAttribute("aria-expanded") === "false", [r.bar.className]);
  await settle();
  check("neither press asks the console or this browser anything", r.s.log.length === asked && r.el.plays.length === plays && was() === before,
    [r.s.log.slice(asked).map((e) => e.path), r.el.plays.length - plays, was(), before]);
  const once = (labels) => labels.filter((l) => findAll(r.bar, (n) => n.tagName === "BUTTON" && n.attrs["aria-label"] === l).length !== 1);
  const mine = ["Shuffle", "Previous", "Pause", "Next", "Repeat off", "Mute", "Output: this browser", "More controls"];
  check("this browser's every action is one button of the bar, none of them a copy", once(mine).length === 0, once(mine));
  // Nothing more to lay out on the empty strip: a bar laid out again folds as its queue empties.
  more?.click();
  r.audio.clearQueue();
  await settle();
  check("the empty strip folds the bar", r.bar.classList.contains("npbar-empty") && !r.bar.classList.contains("npbar-more") && more?.getAttribute("aria-expanded") === "false",
    [r.bar.className, more?.getAttribute("aria-expanded")]);
  await r.out.pick("bridge");
  await settle();
  r.frame(playing({ revision: 5 }));
  await settle();
  const bridge = ["Shuffle", "Previous", "Pause", "Next", "Stop", "Repeat off", "Queue", "Mute", "Output: the bridge's player", "More controls"];
  check("the bridge's every action is one button of the bar, its Stop and its Queue shown", r.bar.dataset.output === "bridge" && once(bridge).length === 0 &&
    r.find("Stop")?.hidden === false && r.find("Queue")?.hidden === false, [r.bar.dataset.output, once(bridge), r.find("Stop")?.hidden, r.find("Queue")?.hidden]);
  more?.click();
  check("and More lays the bridge's bar out again", r.bar.classList.contains("npbar-more") && more?.getAttribute("aria-expanded") === "true", r.bar.className);
};

// ---- B1021 PR 2: the bar's cover in both outputs, its reasons in words, and
// this browser's times, rail and band painted at every render ----

// coveredQueue is the bridge's queue as GET queue answers it, each row with
// its album's cover (hydrateByPath): two albums that share one cover, one
// with a cover of its own, and one with none, which "" says.
const coveredQueue = [
  { id: 11, path: "Album/01 A.flac", track: { path: "Album/01 A.flac", title: "A", albumId: "a1", artworkMBID: "local-a1", artworkVersion: "v1" } },
  { id: 12, path: "Other/01 B.flac", track: { path: "Other/01 B.flac", title: "B", albumId: "a2", artworkMBID: "local-b2" } },
  { id: 13, path: "Twin/01 C.flac", track: { path: "Twin/01 C.flac", title: "C", albumId: "a3", artworkMBID: "local-b2" } },
  { id: 14, path: "Bare/01 D.flac", track: { path: "Bare/01 D.flac", title: "D", albumId: "a4", artworkMBID: "" } },
];

// heardAt is the bridge's player playing coveredQueue's entry id.
const heardAt = (id, o = {}) => {
  const e = coveredQueue.find((x) => x.id === id);
  return playing({ length: 4, selected: id, queueRev: 4, track: { ...playing().track, entry: id, path: e.path, title: e.track.title, album: `Album ${e.track.albumId}` },
    anchor: { ...playing().anchor, entry: id }, ...o });
};

// coveredBar is a page on the bridge's player whose queue is coveredQueue.
async function coveredBar() {
  store.set(OUTPUT_KEY, "bridge");
  const r = await barPage({ latest: playing({ revision: 3, queueRev: 3, length: 4 }) });
  r.out.subscribe(() => {});
  r.s.on("GET", ROUTES.queue, async () => ({ body: { epoch: E1, readAt: 4, queueRev: 4, token: 2, selected: 11, entries: coveredQueue } }));
  return r;
}

// coverOf is the bar's cover square: its image, any link inside it (none
// since CON025's Now Playing, the opener over the square opening /now), the
// title's album link, and whether it draws the mark of an album with no cover.
const coverOf = (r) => {
  const art = r.byClass("np-art");
  const imgs = findAll(art, (n) => n.tagName === "IMG");
  const a = findAll(art, (n) => n.tagName === "A")[0] || null;
  const t = findAll(r.byClass("np-title"), (n) => n.tagName === "A")[0] || null;
  return { img: imgs[0] || null, images: imgs.length, src: imgs[0]?.getAttribute("src") || null, href: a?.getAttribute("href") || null,
    album: t?.getAttribute("href") || null, mark: art.classList.contains("cover-empty") };
};

S.TestTheBarShowsTheCoverOfTheEntryTheBridgePlays = async () => {
  const r = await coveredBar();
  r.frame(heardAt(11, { revision: 4 }));
  await settle();
  let c = coverOf(r);
  check("the entry heard: one image, its album's cover at the album page's URL", c.images === 1 && c.src === "/api/library/artwork/local-a1?size=500&v=v1", [c.images, c.src]);
  check("the square holds no link, its title the link to its album", c.href === null && c.album === "/album/a1", [c.href, c.album]);
  const first = c.img;
  r.frame(heardAt(11, { revision: 5 }));
  await settle();
  check("a render that changes nothing keeps the element", coverOf(r).img === first && coverOf(r).images === 1, coverOf(r).images);
  r.frame(heardAt(12, { revision: 6 }));
  await settle();
  c = coverOf(r);
  check("the next entry heard shows its own cover, its title linked to its album", c.src === "/api/library/artwork/local-b2?size=500" && c.href === null && c.album === "/album/a2", [c.src, c.href, c.album]);
  const shared = c.img;
  r.frame(heardAt(13, { revision: 7 }));
  await settle();
  c = coverOf(r);
  check("another album with the same cover: the same image, its title the second album's link", c.img === shared && c.href === null && c.album === "/album/a3",
    [c.img === shared, c.href, c.album]);
  r.frame(heardAt(14, { revision: 8 }));
  await settle();
  c = coverOf(r);
  check("an album with no cover: no image and no link, the mark", c.images === 0 && c.href === null && c.mark, [c.images, c.href, c.mark]);
  r.frame(pub({ revision: 9, queueRev: 4, length: 4, selected: 11 }));
  await settle();
  c = coverOf(r);
  check("no track: an empty square, without the mark", c.images === 0 && !c.mark, [c.images, c.mark]);
};

S.TestACoverThatFailsGivesWayToTheMarkAndOneLeftBehindChangesNothing = async () => {
  const r = await coveredBar();
  r.frame(heardAt(11, { revision: 4 }));
  await settle();
  const old = coverOf(r).img;
  r.frame(heardAt(12, { revision: 5 }));
  await settle();
  old?.fire("error");
  let c = coverOf(r);
  check("an error of the image the bar moved past leaves the current cover", !!old && c.src === "/api/library/artwork/local-b2?size=500" && c.href === null && !c.mark, [!!old, c.src, c.mark]);
  c.img?.fire("error");
  c = coverOf(r);
  check("the current image's error: the mark, with no image and no link", c.images === 0 && c.href === null && c.mark, [c.images, c.href, c.mark]);
  r.frame(heardAt(12, { revision: 6 }));
  await settle();
  c = coverOf(r);
  check("a render after it does not ask for that image again", c.images === 0 && c.mark, [c.images, c.mark]);
};

S.TestThisBrowserShowsTheCoverOfTheTrackItTookFromTheBridge = async () => {
  const r = await barPage();
  r.audio.playQueue([flac(1, { albumId: "q1" })], 0, { albumArt: "/cover/a" });
  r.el.metadata(200);
  await settle();
  let c = coverOf(r);
  check("a queue this browser built: the queue's cover, its title linked to the track's album", c.src === "/cover/a" && c.href === null && c.album === "/album/q1", [c.src, c.href, c.album]);
  // The bridge's queue taken, its rows each stating their album's cover.
  r.audio.take({ queue: [flac(3, { albumId: "b2", artworkMBID: "" })], index: 0, position: 0, playing: false }, false);
  await settle();
  c = coverOf(r);
  check("an album with no cover handed over after the queue's cover: the mark at once, never that cover", c.images === 0 && c.mark, [c.images, c.src, c.mark]);
  r.audio.take({ queue: [flac(2, { albumId: "b1", artworkMBID: "local-b1" })], index: 0, position: 0, playing: false }, false);
  await settle();
  c = coverOf(r);
  check("a track handed over with a cover: its own over the queue's, its title linked to its album", c.src === "/api/library/artwork/local-b1?size=500" && c.href === null && c.album === "/album/b1" && !c.mark, [c.src, c.href, c.album]);
};

// reloadedBar is reloaded's page with the shipped bar mounted over it, from
// the same fresh copy of the modules.
async function reloadedBar(routes, st) {
  const d = await reloaded(routes, st);
  const np = await import(new URL("nowplaying.js", d.base));
  np.mount();
  const bar = d.body.children.find((c) => c.attrs.id === "nowplaying");
  const byClass = (cls) => { const walk = (n) => { for (const c of n.children) { if (c.classList?.contains(cls)) return c; const f = walk(c); if (f) return f; } return null; }; return walk(bar); };
  return { ...d, bar, byClass };
}

S.TestAHandedOverAlbumWithNoCoverKeepsTheMarkAfterAReload = async () => {
  // This browser's queue with the queue's cover, then the bridge's queue
  // taken, an album with no cover, its row saying so; reloaded over what the
  // take stored, never over a value the case writes.
  const r = await barPage();
  r.audio.playQueue([flac(1, { albumId: "q1" })], 0, { albumArt: "/cover/a" });
  r.el.metadata(200);
  await settle();
  r.audio.take({ queue: [flac(3, { albumId: "b2", artworkMBID: "" })], index: 0, position: 0, playing: false }, false);
  await settle();
  const stored = JSON.parse(store.get("bridge-player-queue") || "null");
  check("the take stores its row's empty cover beside the queue's cover", stored?.queue?.[0]?.artworkMBID === "" && stored?.albumArt === "/cover/a",
    [stored?.queue?.[0]?.artworkMBID, stored?.albumArt]);
  const d = await reloadedBar(() => {}, pub({ revision: 3 }));
  const c = coverOf(d);
  check("reloaded over it: the mark, never the queue's cover", c.images === 0 && c.mark && d.audio.snapshot().track?.path === "Album/03.flac",
    [c.images, c.src, c.mark, d.audio.snapshot().track?.path]);
};

S.TestACoverThatFailedIsAskedForAgainOnceTheBarHasShownAnother = async () => {
  // With the bridge's player chosen: A's image fails, then the strip holds no
  // track and A is heard again, no other cover between (still the mark); then
  // B is heard, then A again, asked for afresh.
  const r = await coveredBar();
  r.frame(heardAt(11, { revision: 4 }));
  await settle();
  coverOf(r).img?.fire("error");
  r.frame(pub({ revision: 5, queueRev: 4, length: 4, selected: 11 }));
  await settle();
  r.frame(heardAt(11, { revision: 6 }));
  await settle();
  let c = coverOf(r);
  check("A failed, no track between: A is not asked for again", c.images === 0 && c.mark, [c.images, c.src, c.mark]);
  r.frame(heardAt(12, { revision: 7 }));
  await settle();
  c = coverOf(r);
  check("B heard: its own cover", c.src === "/api/library/artwork/local-b2?size=500" && !c.mark, [c.src, c.mark]);
  r.frame(heardAt(11, { revision: 8 }));
  await settle();
  c = coverOf(r);
  check("A heard again after B: asked for afresh, the mark gone, the square holding no link", c.images === 1 && c.src === "/api/library/artwork/local-a1?size=500&v=v1" && c.href === null && !c.mark,
    [c.images, c.src, c.mark]);
};

S.TestThisBrowserAsksAgainForACoverThatFailedOnceItHasShownAnother = async () => {
  const r = await barPage();
  const rowA = flac(1, { albumId: "a1", artworkMBID: "local-a1" });
  const rowB = flac(2, { albumId: "a2", artworkMBID: "local-b2" });
  r.audio.take({ queue: [rowA], index: 0, position: 0, playing: false }, false);
  await settle();
  coverOf(r).img?.fire("error");
  let c = coverOf(r);
  check("A's cover fails: the mark", c.images === 0 && c.mark, [c.images, c.mark]);
  r.audio.take({ queue: [rowB], index: 0, position: 0, playing: false }, false);
  await settle();
  c = coverOf(r);
  check("B's track: its own cover", c.src === "/api/library/artwork/local-b2?size=500" && !c.mark, [c.src, c.mark]);
  r.audio.take({ queue: [rowA], index: 0, position: 0, playing: false }, false);
  await settle();
  c = coverOf(r);
  check("A's track again after B's: asked for afresh", c.images === 1 && c.src === "/api/library/artwork/local-a1?size=500" && !c.mark, [c.images, c.src, c.mark]);
};

S.TestTheBridgesEntryTheCatalogNoLongerHoldsShowsTheMark = async () => {
  // The heard entry's row read, holding no track: the catalog no longer has
  // it, so its album and its cover are unknown for good, not yet to come. One
  // hydrated queue holds it beside a covered entry, heard first; the next
  // state hears it, the queue's revision the same, so nothing reads the
  // queue again and the square goes from that cover to the mark.
  store.set(OUTPUT_KEY, "bridge");
  const r = await barPage({ latest: playing({ revision: 3, queueRev: 3, length: 5 }) });
  r.out.subscribe(() => {});
  r.s.on("GET", ROUTES.queue, async () => ({ body: { epoch: E1, readAt: 4, queueRev: 4, token: 2, selected: 11,
    entries: [...coveredQueue, { id: 15, path: "Gone/01 E.flac" }] } }));
  r.frame(heardAt(11, { revision: 4, length: 5 }));
  await settle();
  let c = coverOf(r);
  check("first the covered entry: its image, its title linked to its album", c.images === 1 && c.src === "/api/library/artwork/local-a1?size=500&v=v1" && c.href === null && c.album === "/album/a1",
    [c.images, c.src, c.album]);
  const reads = r.s.gets(ROUTES.queue).length;
  r.frame(playing({ revision: 5, queueRev: 4, length: 5, selected: 15, track: { ...playing().track, entry: 15, path: "Gone/01 E.flac", title: "E", album: "Gone" },
    anchor: { ...playing().anchor, entry: 15 } }));
  await settle();
  c = coverOf(r);
  const links = findAll(r.byClass("np-art"), (n) => n.tagName === "A").length;
  check("then its row read with no track: the mark, the square holding no image and no link, the queue not read again",
    c.mark && c.images === 0 && links === 0 && r.s.gets(ROUTES.queue).length === reads, [c.mark, c.images, links, r.s.gets(ROUTES.queue).length - reads]);
};

S.TestASwitchToThisBrowserShowsTheCoverOfTheTrackThatSurvives = async () => {
  // This browser's queue with the queue's cover, moved to the bridge's player
  // and back: each switch-out's handover holds a selected entry the catalog no
  // longer has, which handoverOf leaves out.
  const r = await barPage({ latest: pub({ revision: 2, silent: true }) });
  r.audio.playQueue([flac(1, { albumId: "q1" })], 0, { albumArt: "/cover/a" });
  r.el.metadata(200);
  await settle();
  let ho = null;
  let rev = 3;
  r.s.on("POST", ROUTES.replace, async (e) => answer(recOf(e, { kind: "replace" }), playing({ revision: rev++ })));
  r.s.on("POST", ROUTES.switchOut, async (e) => answer(recOf(e, { kind: "switch-out", silence: 4, handover: ho }), pub({ revision: rev++, silent: true })));
  const gone = (id) => ({ id, path: `Gone/${id}.flac` });
  const move = async (h) => {
    ho = h;
    await r.out.pick("bridge");
    await settle();
    await r.out.pick("browser");
    await settle();
    return coverOf(r);
  };
  let c = await move({ tracks: [gone("x1"), { id: "x2", path: "Album/02.flac", track: flac(2, { albumId: "b1", artworkMBID: "local-b1" }) }], selected: 0, position: 30, playing: false });
  check("the selected entry gone: the next survivor's own cover, its title linked to its album, never the queue's", c.src === "/api/library/artwork/local-b1?size=500" && c.href === null && c.album === "/album/b1" && !c.mark,
    [c.src, c.album, c.mark]);
  c = await move({ tracks: [gone("x3"), { id: "x4", path: "Album/04.flac", track: flac(4, { albumId: "b2", artworkMBID: "" }) }], selected: 0, position: 0, playing: false });
  check("a survivor whose album has no cover: the mark, never the queue's cover", c.images === 0 && c.mark, [c.images, c.src, c.mark]);
  c = await move({ tracks: [gone("x5"), gone("x6")], selected: 0, position: 0, playing: false });
  check("no entry survives: an empty strip, without the mark", c.images === 0 && !c.mark && r.audio.snapshot().track === null, [c.images, c.src, c.mark, r.audio.snapshot().track]);
};

// ---- CON025 PR 2: the bar's opener of Now Playing ----

// media stands in for matchMedia: the window's width and height, whether any
// pointer is coarse and whether the main one hovers, each set apart by the
// case (set); a query, a list of parts any of which matches, each its
// conditions joined by "and", all of which hold, answers from them as it is
// read, as a browser's does, and a change tells each list whose answer it
// changed, and no other (CON025: a phone turned from 844px to 390px under a
// finger still matches the one-row query, while 768px folds its Queue).
function media(o = {}) {
  const m = { width: 1440, height: 900, coarse: false, hover: true, ...o };
  const lists = [];
  const holds = (c) => {
    const s = /^\((max|min)-(width|height): (\d+)px\)$/.exec(c);
    if (s) return s[1] === "max" ? m[s[2]] <= Number(s[3]) : m[s[2]] >= Number(s[3]);
    if (c === "(any-pointer: coarse)") return m.coarse;
    if (c === "(hover: hover)") return m.hover;
    throw new Error(`the media model answers no condition ${c}`);
  };
  const answer = (q) => q.split(",").some((c) => c.split(" and ").every((x) => holds(x.trim())));
  window.matchMedia = (q) => {
    const l = { media: q, last: answer(q), listeners: [], get matches() { return answer(q); },
      addEventListener(t, fn) { if (t === "change") l.listeners.push(fn); } };
    lists.push(l);
    return l;
  };
  m.set = (to) => {
    Object.assign(m, to);
    for (const l of lists) {
      if (l.matches === l.last) continue;
      l.last = l.matches;
      for (const fn of l.listeners) fn({ matches: l.last, media: l.media });
    }
  };
  return m;
}

// linksToNow is the bar's links to /now of a class: the opener over the cover
// (np-open), and the button in the extras that shows it (np-expand, B1995).
const linksToNow = (r, cls) => findAll(r.bar, (n) => n.tagName === "A" && n.getAttribute("href") === "/now" && n.classList.contains(cls));

S.TestTheBarsOpenerIsOneLinkToNow = async () => {
  // A mouse's wide window first: the three zones, the opener over the cover alone.
  const mq = media({ width: 1440 });
  const r = await barPage();
  r.out.subscribe(() => {});
  await settle();
  const toNow = () => linksToNow(r, "np-open");
  const titleLinks = () => findAll(r.byClass("np-title"), (n) => n.tagName === "A");
  const opener = toNow()[0] || null;
  check("the bar holds one opener, a player link to /now", toNow().length === 1 && opener.hasAttribute("data-route"), toNow().length);
  check("not drawn on this browser's empty strip", opener?.hidden === true, opener?.hidden);
  r.audio.playQueue([flac(1, { albumId: "q1" }), flac(2, { albumId: "q2" })], 0);
  r.el.metadata(200);
  await settle();
  check("drawn with a track, named for it", opener?.hidden === false && opener?.getAttribute("aria-label") === "Now playing: «T1»", [opener?.hidden, opener?.getAttribute("aria-label")]);
  check("the three zones: the title its album's link beside the opener, the cover holding none",
    titleLinks().length === 1 && titleLinks()[0].getAttribute("href") === "/album/q1" && findAll(r.byClass("np-art"), (n) => n.tagName === "A").length === 0,
    [titleLinks().map((a) => a.getAttribute("href")), findAll(r.byClass("np-art"), (n) => n.tagName === "A").length]);
  mq.set({ width: 700 });
  await settle();
  const links = () => findAll(r.bar, (n) => n.tagName === "A" && !n.classList.contains("np-expand"));
  check("one row: the opener the bar's one link but its button's, the title its words alone", links().length === 1 && links()[0] === opener && titleLinks().length === 0 &&
    r.byClass("np-title").textContent === "T1", [links().map((a) => a.getAttribute("href")), r.byClass("np-title").textContent]);
  r.audio.advance(1);
  await settle();
  check("the same element renamed with the track", toNow()[0] === opener && toNow().length === 1 && opener.getAttribute("aria-label") === "Now playing: «T2»",
    opener?.getAttribute("aria-label"));
  // Where the bar is one row (player.css): a window zoomed to 768.5px, right
  // past the phone's layout, under a finger and under a mouse; a mouse's up to
  // 1219px; and a finger's at every width.
  const wordsAt = async (to) => {
    mq.set(to);
    await settle();
    return titleLinks().length === 0 && r.byClass("np-title").textContent === "T2" && r.byClass("np-title").getAttribute("aria-hidden") === "true";
  };
  const zoomed = [await wordsAt({ width: 768.5, coarse: true }), await wordsAt({ coarse: false })];
  check("768.5px, one row under a finger and under a mouse: the title its words alone", zoomed.every(Boolean), zoomed);
  const narrow = await wordsAt({ width: 1219 });
  mq.set({ width: 1219.5 });
  await settle();
  check("a mouse's window: words alone at 1219px, half a pixel on the three zones, the title its album's link",
    narrow && titleLinks().length === 1 && titleLinks()[0].getAttribute("href") === "/album/q2" && !r.byClass("np-title").hasAttribute("aria-hidden"),
    [narrow, titleLinks().map((a) => a.getAttribute("href")), r.byClass("np-title").getAttribute("aria-hidden")]);
  const wide = await wordsAt({ width: 1920, coarse: true });
  check("a finger's window 1920px wide: one row, words alone", wide, [titleLinks().map((a) => a.getAttribute("href"))]);
  mq.set({ width: 700, coarse: false });
  await settle();
  const asked = r.s.log.length;
  const plays = r.el.plays.length;
  const was = () => JSON.stringify([r.audio.snapshot().playing, r.audio.snapshot().index, r.el.paused, r.el.currentTime, r.out.view().output]);
  const before = was();
  opener?.fire("click");
  await settle();
  check("a press calls nothing of audio.js or output.js", r.s.log.length === asked && r.el.plays.length === plays && was() === before,
    [r.s.log.slice(asked).map((e) => e.path), was(), before]);
  // The bridge's player: the same opener, its entry's title the album's link.
  r.audio.clearQueue();
  await settle();
  check("queue cleared, player offered: the opener hidden, named Now playing", r.out.view()?.offered === true && opener?.hidden === true &&
    opener?.getAttribute("aria-label") === "Now playing", [r.out.view()?.offered, opener?.hidden, opener?.getAttribute("aria-label")]);
  await r.out.pick("bridge");
  r.s.on("GET", ROUTES.queue, async () => ({ body: { epoch: E1, readAt: 4, queueRev: 4, token: 2, selected: 11, entries: coveredQueue } }));
  mq.set({ width: 1440 });
  r.frame(heardAt(11, { revision: 4 }));
  await settle();
  check("the bridge's player: the same opener, named for its entry, the title its album's link, the cover holding none",
    toNow()[0] === opener && toNow().length === 1 && opener.hidden === false && opener.getAttribute("aria-label") === "Now playing: «A»" &&
    titleLinks()[0]?.getAttribute("href") === "/album/a1" && findAll(r.byClass("np-art"), (n) => n.tagName === "A").length === 0,
    [opener?.hidden, opener?.getAttribute("aria-label"), titleLinks().map((a) => a.getAttribute("href"))]);
  r.frame(pub({ revision: 5, queueRev: 4, length: 4, selected: 11 }));
  await settle();
  check("stopped with no entry heard: still drawn, named Now playing", opener?.hidden === false && opener?.getAttribute("aria-label") === "Now playing" &&
    r.byClass("np-title").textContent === "Stopped", [opener?.hidden, opener?.getAttribute("aria-label"), r.byClass("np-title").textContent]);
};

S.TestTheBarsButtonOpensNowPlayingWhereTheOpenerDoes = async () => {
  // The button that shows how Now Playing opens (B1995): the opener's own
  // link, in the extras, drawn and hidden with it in every state of the bar.
  media({ width: 1440 });
  const r = await barPage();
  r.out.subscribe(() => {});
  await settle();
  const button = () => findAll(r.bar, (n) => n.classList.contains("np-expand"));
  const b = button()[0] || null;
  const opener = linksToNow(r, "np-open")[0] || null;
  const both = (hidden) => !!b && button().length === 1 && button()[0] === b && b.hidden === hidden && opener.hidden === hidden;
  const say = () => [button().length, b?.hidden, opener?.hidden];
  check("one button, a player link to /now, named and titled for what it opens", button().length === 1 && linksToNow(r, "np-expand")[0] === b && b.hasAttribute("data-route") &&
    b.getAttribute("aria-label") === "Open Now Playing" && b.getAttribute("title") === "Open Now Playing",
    [button().length, b?.tagName, b?.getAttribute("href"), b?.getAttribute("aria-label"), b?.getAttribute("title")]);
  const extra = r.byClass("np-extra").children;
  const glyph = b && findAll(b, (n) => n.tagName === "USE")[0]?.getAttribute("href");
  check("a small button of the bar, the extras' first after the chip, with a glyph of its own", !!b && b.classList.contains("np-btn") && b.classList.contains("np-btn-sm") &&
    extra.indexOf(b) === 1 && extra[0] === r.byClass("np-chip") && glyph === "#i-np-expand", [b?.className, extra.indexOf(b), glyph]);
  check("this browser's empty strip: hidden, as the opener is", both(true), say());
  r.audio.playQueue([flac(1, { albumId: "q1" })], 0);
  r.el.metadata(200);
  await settle();
  check("a track in this browser: drawn, as the opener is", both(false), say());
  const asked = r.s.log.length;
  const plays = r.el.plays.length;
  const was = () => JSON.stringify([r.audio.snapshot().playing, r.audio.snapshot().index, r.el.paused, r.el.currentTime, r.out.view().output, r.bar.className]);
  const before = was();
  b?.fire("click");
  await settle();
  check("a press calls nothing of audio.js or output.js and lays nothing out", !!b && r.s.log.length === asked && r.el.plays.length === plays && was() === before,
    [r.s.log.slice(asked).map((e) => e.path), was(), before]);
  r.audio.clearQueue();
  await settle();
  check("the queue cleared: hidden again with it", both(true), say());
  await r.out.pick("bridge");
  r.s.on("GET", ROUTES.queue, async () => ({ body: { epoch: E1, readAt: 4, queueRev: 4, token: 2, selected: 11, entries: coveredQueue } }));
  r.frame(heardAt(11, { revision: 4 }));
  await settle();
  check("the bridge's player, an entry heard: drawn with it", r.bar.dataset.output === "bridge" && both(false), say());
  r.frame(pub({ revision: 5, queueRev: 4, length: 4, selected: 11 }));
  await settle();
  check("the bridge stopped, no entry heard: still drawn with it", r.byClass("np-title").textContent === "Stopped" && both(false), [r.byClass("np-title").textContent, ...say()]);
};

// ---- CON025 PR 2: what a render keeps of the title, and where the focus goes ----

// titleLink is the title's album link, where it is one.
const titleLink = (r) => findAll(r.byClass("np-title"), (n) => n.tagName === "A")[0] || null;
// shown is whether a browser lays the node out (the model's getClientRects).
const shown = (n) => !!n && n.getClientRects().length > 0;
// focusName says where the focus is, for a check's detail.
const focusName = () => { const f = document.activeElement; return f === document.body ? "body" : [f?.tagName, f?.getAttribute?.("aria-label") || f?.getAttribute?.("href") || f?.textContent]; };
// openerOf is the bar's opener of /now, and expandOf the button that shows it.
const openerOf = (r) => linksToNow(r, "np-open")[0] || null;
const expandOf = (r) => linksToNow(r, "np-expand")[0] || null;

// nowRoutes is the page as a route or a swap of main leaves it for the bar: a
// player view named for the route it renders, the bar told (syncNow) with the
// focus where the case put it (route() moves it to its heading first, a swap
// to its own), and what player.css draws on each page, which no script here
// computes: on Now Playing every control and neither More nor the opener nor
// the button beside it; on another page the opener, and where the bar is one
// row (`row`) More, with the row's folded controls, that button among them,
// behind it, else the button. The page's heading stands before the view and
// outside it, taking the focus by its tabindex, as player.html draws it.
async function nowRoutes(r, { row, folds }) {
  const np = await import(new URL("nowplaying.js", dirURL));
  const heading = document.createElement("h1");
  heading.setAttribute("id", "player-title");
  heading.setAttribute("tabindex", "-1");
  r.body.appendChild(heading);
  const view = document.createElement("div");
  view.setAttribute("id", "player-view");
  r.body.appendChild(view);
  return async (key) => {
    const now = key === "now";
    view.setAttribute("data-view", key);
    for (const c of folds) c.folded = !now;
    r.find("More controls").folded = now || !row;
    openerOf(r).folded = now;
    const expand = expandOf(r);
    if (expand) expand.folded = now || row;
    np.syncNow();
    await settle();
  };
}

S["TestTheAlbumLinkKeepsTheFocusAcrossPlaybackUpdates/ThisBrowser"] = async () => {
  // A mouse's wide window, three zones, the title its album's link.
  media({ width: 1440 });
  const r = await barPage();
  r.out.subscribe(() => {});
  r.audio.playQueue([flac(1, { albumId: "q1" }), flac(2, { albumId: "q1" }), flac(3, { albumId: "q3" })], 0);
  r.el.metadata(200);
  await settle();
  const a = titleLink(r);
  a?.focus();
  r.el.currentTime = 12;
  r.el.fire("timeupdate");
  await settle();
  check("a timeupdate keeps the album's link and the focus on it", !!a && titleLink(r) === a && a.isConnected && document.activeElement === a,
    [!!a, titleLink(r) === a, a?.isConnected, focusName()]);
  r.audio.advance(1);
  await settle();
  check("the album's next track: the same link, its words the track's, the focus on it", titleLink(r) === a && a?.textContent === "T2" && document.activeElement === a,
    [titleLink(r) === a, a?.textContent, focusName()]);
  r.audio.advance(1);
  await settle();
  check("another album's track: the same link, moved to that album, the focus on it", titleLink(r) === a && a?.getAttribute("href") === "/album/q3" && document.activeElement === a,
    [titleLink(r)?.getAttribute("href"), focusName()]);
};

S["TestTheAlbumLinkKeepsTheFocusAcrossPlaybackUpdates/TheBridgesPlayer"] = async () => {
  media({ width: 1440 });
  const r = await coveredBar();
  r.frame(heardAt(11, { revision: 4 }));
  await settle();
  const a = titleLink(r);
  a?.focus();
  r.frame(heardAt(11, { revision: 5, anchor: { ...playing().anchor, entry: 11, seconds: 40 } }));
  await settle();
  check("a state that repaints the same album keeps its link and the focus on it", !!a && a.getAttribute("href") === "/album/a1" && titleLink(r) === a && a.isConnected && document.activeElement === a,
    [a?.getAttribute("href"), titleLink(r) === a, a?.isConnected, focusName()]);
  r.frame(heardAt(12, { revision: 6 }));
  await settle();
  check("the next entry, another album's: the same link, moved to it, the focus on it", titleLink(r) === a && a?.getAttribute("href") === "/album/a2" && a?.textContent === "B" && document.activeElement === a,
    [titleLink(r)?.getAttribute("href"), a?.textContent, focusName()]);
};

S["TestTheFocusLeavesWhatTheBarFoldsOrHides/TheRowChanging"] = async () => {
  // A mouse's wide window first, three zones: every control drawn, More not (player.css).
  const mq = media({ width: 1440 });
  const r = await barPage();
  r.out.subscribe(() => {});
  r.audio.playQueue([flac(1, { albumId: "q1" })], 0);
  r.el.metadata(200);
  await settle();
  const more = r.find("More controls");
  const play = r.byClass("np-btn-play");
  const folds = [r.find("Shuffle"), r.find("Previous"), r.find("Mute")];
  // One row draws More and folds Shuffle, Previous and Mute behind it.
  const row = async (one) => {
    more.folded = !one;
    for (const c of folds) c.folded = one;
    mq.set({ width: one ? 700 : 1280 });
    await settle();
  };
  await row(false);
  titleLink(r)?.focus();
  const linked = document.activeElement === titleLink(r) && !!titleLink(r);
  await row(true);
  check("one row: the focus on the album's link, now words under the opener, goes to the opener", linked && document.activeElement === openerOf(r) && shown(openerOf(r)),
    [linked, focusName()]);
  await row(false);
  r.find("Shuffle").focus();
  await row(true);
  check("one row: the focus on Shuffle, which the row folds, goes to More", document.activeElement === more && shown(more), focusName());
  await row(false);
  check("the three zones: the focus on More, which they do not draw, goes to Play", document.activeElement === play && shown(play), focusName());
};

S["TestTheFocusLeavesWhatTheBarFoldsOrHides/LeavingNow"] = async () => {
  // A phone, one row: the bridge's player playing, its queue read.
  media({ width: 390, coarse: true, hover: false });
  const r = await coveredBar();
  r.frame(heardAt(11, { revision: 4 }));
  await settle();
  const more = r.find("More controls");
  const queue = r.find("Queue");
  const output = r.find("Output: the bridge's player");
  const panel = findAll(r.body, (n) => n.attrs?.id === "np-queue")[0];
  const menu = findAll(r.body, (n) => n.attrs?.id === "np-output-menu")[0];
  const routeTo = await nowRoutes(r, { row: true, folds: [r.find("Shuffle"), r.find("Previous"), r.find("Stop"), queue, r.find("Mute")] });
  await routeTo("now");
  queue.click();
  await settle();
  const entry = findAll(panel, (n) => n.tagName === "BUTTON")[0] || null;
  entry?.focus();
  const inQueue = !!entry && !panel.hidden && document.activeElement === entry;
  await routeTo("albums");
  check("leaving Now Playing with the focus in its queue: the queue closed, the focus on More, which holds the folded Queue",
    inQueue && panel.hidden && document.activeElement === more && shown(more), [inQueue, panel.hidden, focusName()]);
  await routeTo("now");
  const a = titleLink(r);
  a?.focus();
  await routeTo("albums");
  check("leaving it with the focus on the album's link, words under the opener on the docked row: the focus on the opener",
    !!a && document.activeElement === openerOf(r) && shown(openerOf(r)), [!!a, focusName()]);
  output.click();
  await settle();
  const inMenu = !menu.hidden && menu.contains(document.activeElement);
  await routeTo("now");
  check("entering Now Playing with the focus in the output menu: the menu closed, the focus on Output", inMenu && menu.hidden && document.activeElement === output && shown(output),
    [inMenu, menu.hidden, focusName()]);
};

S["TestTheFocusLeavesWhatTheBarFoldsOrHides/TheThreeZonesAndTheStripKeepTheirs"] = async () => {
  // A mouse's wide window, this browser's empty strip on a box that offers its player.
  media({ width: 1440 });
  const r = await barPage();
  r.out.subscribe(() => {});
  await settle();
  const output = r.find("Output: this browser");
  const menu = findAll(r.body, (n) => n.attrs?.id === "np-output-menu")[0];
  const routeTo = await nowRoutes(r, { row: false, folds: [] });
  output.focus();
  await routeTo("now");
  check("the strip: the focus on Output stays as Now Playing comes", document.activeElement === output, focusName());
  output.click();
  await settle();
  const inMenu = !menu.hidden && menu.contains(document.activeElement);
  await routeTo("albums");
  check("the strip: the focus in the output menu, which closes, goes to Output", inMenu && menu.hidden && document.activeElement === output, [inMenu, menu.hidden, focusName()]);
  r.audio.playQueue([flac(1, { albumId: "q1" })], 0);
  r.el.metadata(200);
  await settle();
  r.find("Shuffle").focus();
  await routeTo("now");
  await routeTo("albums");
  check("the three zones: the focus on Shuffle stays through Now Playing's entry and exit", document.activeElement === r.find("Shuffle"), focusName());
  const a = titleLink(r);
  a?.focus();
  await routeTo("now");
  await routeTo("albums");
  check("the three zones: the album's link kept through both, the focus on it", !!a && titleLink(r) === a && document.activeElement === a, [!!a, titleLink(r) === a, focusName()]);
};

S["TestTheFocusLeavesWhatTheBarFoldsOrHides/ARotationUnderAFinger"] = async () => {
  // A phone held sideways, 844px under a finger: the bar one row of its
  // controls, the bridge's Queue in it; the bridge's player playing.
  const mq = media({ width: 844, coarse: true, hover: false });
  const r = await coveredBar();
  r.frame(heardAt(11, { revision: 4 }));
  await settle();
  const more = r.find("More controls");
  const queue = r.find("Queue");
  const play = r.byClass("np-btn-play");
  const seek = r.byClass("np-seek");
  // What player.css draws as the phone turns, which no script here computes:
  // up to 768px the row folds Queue behind More, and Now Playing draws no
  // seek; from 769px the docked row folds the seek with the times.
  const turn = async (width, onNow) => {
    queue.folded = !onNow && width <= 768;
    seek.folded = !onNow || width <= 768;
    mq.set({ width });
    await settle();
  };
  seek.folded = true;
  queue.focus();
  const onQueue = document.activeElement === queue;
  await turn(390, false);
  check("turned upright to 390px, the one-row query matching throughout: the focus on Queue, which the row folds, goes to More",
    onQueue && document.activeElement === more && shown(more), [onQueue, focusName()]);
  await turn(844, false);
  const routeTo = await nowRoutes(r, { row: true, folds: [] });
  seek.folded = false;
  await routeTo("now");
  seek.focus();
  const onSeek = document.activeElement === seek;
  await turn(390, true);
  check("on Now Playing turned upright: the focus on the seek, which it no longer draws, goes to Play, shown and live",
    onSeek && document.activeElement === play && shown(play) && !play.disabled, [onSeek, focusName(), play.disabled]);
};

S["TestTheFocusLeavesWhatTheBarFoldsOrHides/APlayItCannotTakeIsPassedOver"] = async () => {
  // A narrow window under a mouse, the bar one row; the bridge's player chosen
  // with its queue empty, so the engine offers no play.
  const mq = media({ width: 700 });
  store.set(OUTPUT_KEY, "bridge");
  const r = await barPage({ latest: pub({ revision: 3 }) });
  r.out.subscribe(() => {});
  await settle();
  const more = r.find("More controls");
  const play = r.byClass("np-btn-play");
  const output = r.find("Output: the bridge's player");
  more.focus();
  const onMore = document.activeElement === more;
  play.focus();
  check("the disabled Play takes no focus, as a browser's does not", play.disabled && document.activeElement === more, [play.disabled, focusName()]);
  // Widened past the one row: the three zones, which draw no More.
  more.folded = true;
  mq.set({ width: 1280 });
  await settle();
  check("widened to 1280px: the focus on More, which the three zones do not draw, passes the disabled Play for Output",
    onMore && document.activeElement === output && shown(output) && !output.disabled, [onMore, focusName()]);
};

S["TestTheFocusLeavesWhatTheBarFoldsOrHides/TheBridgeStoppingTurnsTheAlbumsLinkToWords"] = async () => {
  // Now Playing on a phone, the bridge's player playing an entry of its album.
  media({ width: 390, coarse: true, hover: false });
  const r = await coveredBar();
  r.frame(heardAt(11, { revision: 4 }));
  await settle();
  const routeTo = await nowRoutes(r, { row: true, folds: [r.find("Shuffle"), r.find("Previous"), r.find("Stop"), r.find("Queue"), r.find("Mute")] });
  await routeTo("now");
  const a = titleLink(r);
  a?.focus();
  const linked = !!a && document.activeElement === a;
  // Another controller stops it: no entry heard, four queued.
  r.frame(pub({ revision: 5, queueRev: 4, length: 4, selected: 11 }));
  await settle();
  const play = r.byClass("np-btn-play");
  check("the bridge stopped by another controller: its album's link, now the words Stopped, leaves the focus on Play, shown and live",
    linked && !titleLink(r) && r.byClass("np-title").textContent === "Stopped" && document.activeElement === play && shown(play) && !play.disabled,
    [linked, r.byClass("np-title").textContent, focusName(), play.disabled]);
};

S["TestTheFocusLeavesWhatTheBarFoldsOrHides/ATrackWithNoAlbumTurnsItsLinkToWords"] = async () => {
  // A mouse's wide window, three zones, the title its album's link.
  media({ width: 1440 });
  const r = await barPage();
  r.out.subscribe(() => {});
  r.audio.playQueue([flac(1, { albumId: "q1" }), flac(2)], 0);
  r.el.metadata(200);
  await settle();
  const a = titleLink(r);
  a?.focus();
  const linked = !!a && document.activeElement === a;
  r.audio.advance(1);
  await settle();
  const opener = openerOf(r);
  check("this browser's next track, a row with no album: its link, now its words, leaves the focus on the opener over the cover, shown",
    linked && !titleLink(r) && r.byClass("np-title").textContent === "T2" && document.activeElement === opener && shown(opener),
    [linked, r.byClass("np-title").textContent, focusName()]);
};

S["TestTheFocusLeavesWhatTheBarFoldsOrHides/AWidthBetweenTheBreakpoints"] = async () => {
  // 768.5px, a zoomed window's width: past the phone's layout and short of
  // 769px, and one row under every pointer (player.css), as at 769px, so More
  // is drawn throughout; this browser playing.
  const mq = media({ width: 769, coarse: true, hover: false });
  const r = await barPage();
  r.out.subscribe(() => {});
  r.audio.playQueue([flac(1, { albumId: "q1" })], 0);
  r.el.metadata(200);
  await settle();
  const more = r.find("More controls");
  const zoomed = async (pointers) => {
    mq.set({ width: 769, ...pointers });
    await settle();
    document.activeElement = document.body;
    more.focus();
    const onMore = document.activeElement === more && !titleLink(r);
    mq.set({ width: 768.5 });
    await settle();
    return onMore && document.activeElement === more && !titleLink(r) && r.byClass("np-title").getAttribute("aria-hidden") === "true";
  };
  check("a finger's window zoomed from 769px to 768.5px stays one row: the focus stays on More, the title its words under the opener",
    await zoomed({ coarse: true, hover: false }), [focusName(), !!titleLink(r)]);
  check("a mouse's window does the same", await zoomed({ coarse: false, hover: true }), [focusName(), !!titleLink(r)]);
};

S["TestTheFocusLeavesWhatTheBarFoldsOrHides/AWindowWidenedPastTheOneRow"] = async () => {
  // A mouse's window at the one row's last width, its controls laid out by
  // More; half a pixel on, the three zones, which draw no More.
  const mq = media({ width: 1219 });
  const r = await barPage();
  r.out.subscribe(() => {});
  r.audio.playQueue([flac(1, { albumId: "q1" })], 0);
  r.el.metadata(200);
  await settle();
  const more = r.find("More controls");
  const play = r.byClass("np-btn-play");
  more.focus();
  more.click();
  await settle();
  const open = r.bar.classList.contains("npbar-more") && document.activeElement === more;
  more.folded = true;
  mq.set({ width: 1219.5 });
  await settle();
  check("a mouse's window widened from 1219px to 1219.5px: what More laid out folds with the row, the focus on More goes to Play",
    open && !r.bar.classList.contains("npbar-more") && more.getAttribute("aria-expanded") === "false" && document.activeElement === play && shown(play),
    [open, r.bar.className, more.getAttribute("aria-expanded"), focusName()]);
};

S["TestTheFocusLeavesWhatTheBarFoldsOrHides/TheButtonThatOpensNowPlaying"] = async () => {
  // A mouse's wide window, three zones, the button drawn; this browser playing.
  const mq = media({ width: 1440 });
  const r = await barPage();
  r.out.subscribe(() => {});
  const play = async () => {
    r.audio.playQueue([flac(1, { albumId: "q1" })], 0);
    r.el.metadata(200);
    await settle();
  };
  await play();
  const button = expandOf(r);
  const opener = openerOf(r);
  const more = r.find("More controls");
  more.folded = true;
  button?.focus();
  const on = !!button && document.activeElement === button;
  // What player.css draws as the window narrows, which no script here
  // computes: at 1100px one row that holds the button; between 1080 and 1023px,
  // between 820 and 768px and under 641px one that folds it behind More.
  more.folded = false;
  mq.set({ width: 1100 });
  await settle();
  check("narrowed to 1100px, one row that holds the button: the focus stays on it", on && document.activeElement === button, [on, focusName()]);
  const folds = [];
  for (const [from, to] of [[1080, 1079.5], [1023, 1023.5], [820, 819.5], [641, 640.5]]) {
    if (button) button.folded = false;
    mq.set({ width: from });
    await settle();
    document.activeElement = document.body;
    button?.focus();
    const held = !!button && document.activeElement === button;
    if (button) button.folded = true;
    mq.set({ width: to });
    await settle();
    folds.push(held && document.activeElement === opener && shown(opener));
  }
  check("half a pixel under 1080, 820 and 641px, and over 1023px, the row folds it behind More: the focus goes to the opener, shown", folds.length === 4 && folds.every(Boolean), [folds, focusName()]);
  // More's rows in a short window from 720px have no room for it either.
  if (button) button.folded = false;
  mq.set({ width: 1100, height: 501 });
  more.click();
  await settle();
  document.activeElement = document.body;
  button?.focus();
  const inMore = !!button && document.activeElement === button;
  if (button) button.folded = true;
  mq.set({ height: 500 });
  await settle();
  check("More's rows in a window that becomes 500px tall leave it out: the focus goes to the opener", inMore && document.activeElement === opener && shown(opener), [inMore, focusName()]);
  more.click();
  mq.set({ width: 1440, height: 900 });
  // Into Now Playing, which draws neither link, and as the queue empties: where
  // the opener's focus goes.
  const routeTo = await nowRoutes(r, { row: false, folds: [] });
  const into = async (link) => {
    await routeTo("albums");
    link?.focus();
    const held = !!link && document.activeElement === link;
    await routeTo("now");
    return held && shown(document.activeElement) ? document.activeElement : null;
  };
  const fromOpener = await into(opener);
  const fromButton = await into(button);
  check("into Now Playing: the button's focus goes where the opener's does, to a control it draws", !!fromOpener && fromButton === fromOpener, [fromOpener?.className, fromButton?.className]);
  await routeTo("albums");
  const emptied = async (link) => {
    await play();
    link?.focus();
    const held = !!link && document.activeElement === link;
    r.audio.clearQueue();
    await settle();
    return held && shown(document.activeElement) ? document.activeElement : null;
  };
  const byOpener = await emptied(opener);
  const byButton = await emptied(button);
  check("the queue emptied, both hidden with it: the button's focus goes where the opener's does", !!byOpener && byButton === byOpener, [byOpener?.className, byButton?.className]);
};

S["TestTheFocusLeavesWhatTheBarFoldsOrHides/AClickOnMoreThatMovesNoFocus"] = async () => {
  // A mouse's window, 1100 by 500: one row that holds the button that opens Now
  // Playing. More's rows there leave it out and lay out Shuffle, which the row
  // folds. What player.css draws of the two follows the bar's own class here, so
  // it changes within the click, with no change of the window and no repaint
  // after it. The click moves no focus, as in a browser that focuses no button
  // it presses.
  media({ width: 1100, height: 500 });
  const r = await barPage();
  r.out.subscribe(() => {});
  r.audio.playQueue([flac(1, { albumId: "q1" })], 0);
  r.el.metadata(200);
  await settle();
  const button = expandOf(r);
  const opener = openerOf(r);
  const more = r.find("More controls");
  const shuffle = r.find("Shuffle");
  const open = () => r.bar.classList.contains("npbar-more");
  Object.defineProperty(button, "folded", { get: open });
  Object.defineProperty(shuffle, "folded", { get: () => !open() });
  button.focus();
  const onButton = document.activeElement === button;
  more.click();
  check("More opened, its rows without the button that held the focus: the focus goes to the opener, shown",
    onButton && open() && !shown(button) && document.activeElement === opener && shown(opener), [onButton, open(), focusName()]);
  shuffle.focus();
  const onShuffle = document.activeElement === shuffle;
  more.click();
  check("More folded, the row without the Shuffle that held the focus: the focus goes to More",
    onShuffle && !open() && !shown(shuffle) && document.activeElement === more && shown(more), [onShuffle, open(), focusName()]);
};

S["TestTheFocusLeavesWhatTheBarFoldsOrHides/AMainPointerThatNoLongerHovers"] = async () => {
  // A mouse's wide window, three zones, the volume drawn while the main
  // pointer hovers; this browser playing.
  const mq = media({ width: 1440 });
  const r = await barPage();
  r.out.subscribe(() => {});
  r.audio.playQueue([flac(1, { albumId: "q1" })], 0);
  r.el.metadata(200);
  await settle();
  r.find("More controls").folded = true;
  const vol = r.byClass("np-vol");
  const play = r.byClass("np-btn-play");
  vol.focus();
  const onVolume = document.activeElement === vol;
  // The main pointer no longer hovers, the width and the pointers as they
  // were: `(hover: none)` hides the volume, and the hover alone changes.
  vol.folded = true;
  mq.set({ hover: false });
  await settle();
  check("the main pointer no longer hovering, no other condition changed: the focus on the volume, which hover: none hides, goes to Play",
    onVolume && document.activeElement === play && shown(play), [onVolume, focusName()]);
};

// The open queue holds the focus (CON025): Queue puts it on the panel's first
// live control, or on the panel itself (its tabindex) where none is; a
// revision of the queue keeps it inside, on the panel itself where it takes
// out the entry or disables the action that held it (never another entry's
// control); Escape from what holds it closes the panel, the focus on Queue;
// the focus leaving it closes it, as the output menu's does; and the two never
// stand open together. Each step starts from the panels closed by a click
// outside, so no check reads what an earlier one left.
S.TestTheOpenQueueHoldsTheFocus = async () => {
  // Now Playing on a 320px phone, the panel over its own Queue button: the
  // bridge's player playing, its four entries read.
  media({ width: 320, coarse: true, hover: false });
  const r = await coveredBar();
  r.frame(heardAt(11, { revision: 4 }));
  await settle();
  const queue = r.find("Queue");
  const output = r.find("Output: the bridge's player");
  const panel = findAll(r.body, (n) => n.attrs?.id === "np-queue")[0];
  const menu = findAll(r.body, (n) => n.attrs?.id === "np-output-menu")[0];
  const routeTo = await nowRoutes(r, { row: true, folds: [r.find("Shuffle"), r.find("Previous"), r.find("Stop"), queue, r.find("Mute")] });
  await routeTo("now");
  const buttons = () => findAll(panel, (n) => n.tagName === "BUTTON");
  const firstLive = () => buttons().find((b) => !b.disabled) || null;
  const inside = () => !panel.hidden && panel.contains(document.activeElement);
  // Escape as a keyboard sends it: to the element that holds the focus,
  // bubbling.
  const escape = async () => { document.activeElement.fire("keydown", { key: "Escape" }); await settle(); };
  // open closes what stands open (a click outside closes both panels), then
  // presses Queue with the focus on it, as Enter does; it answers whether the
  // panel opened.
  const open = async () => {
    r.body.fire("click");
    queue.focus();
    queue.click();
    await settle();
    return !panel.hidden;
  };
  let opened = await open();
  const first = document.activeElement;
  check("Queue opened: the focus on its first entry, inside the panel over the button", opened && first === firstLive() && first?.classList.contains("np-queue-title"),
    [opened, focusName()]);
  let was = inside();
  await escape();
  check("Escape from the entry that holds the focus closes the panel, the focus back on Queue", was && panel.hidden && document.activeElement === queue,
    [was, panel.hidden, focusName()]);
  opened = await open();
  // The entry holding the focus, by its Remove, which stays live while every
  // pick waits, removed by the queue's next revision, which tells the panel as
  // it leaves (the model's removeChild, as the test browser does): drawn first
  // from the queue it had while the read is held, then without it.
  const removeOf = (t) => findAll(panel, (n) => n.tagName === "BUTTON" && n.getAttribute("aria-label") === `Remove ${t} from the bridge's queue`)[0] || null;
  const ofA = removeOf("A");
  ofA?.focus();
  was = inside() && document.activeElement === ofA;
  const g = gate();
  r.s.on("GET", ROUTES.queue, async () => { await g.p; return { body: { epoch: E1, readAt: 5, queueRev: 5, token: 3, selected: 12, entries: coveredQueue.slice(1) } }; });
  r.frame(heardAt(12, { revision: 5, queueRev: 5, length: 3 }));
  await settle();
  check("read held: A's Remove, redrawn, keeps the focus", was && !panel.hidden && !!removeOf("A") && removeOf("A") !== ofA && document.activeElement === removeOf("A"),
    [was, panel.hidden, removeOf("A") === ofA, focusName()]);
  const held = document.activeElement;
  g.open();
  await settle();
  check("its focused entry removed by the queue's next revision: the panel open, the focus on the panel itself, never on another entry's control or the covered Queue",
    was && !panel.hidden && !held.isConnected && buttons().length === 6 && document.activeElement === panel,
    [was, panel.hidden, held.isConnected, buttons().length, focusName()]);
  // A hold: the engine takes no action but Stop, so every entry's is
  // disabled; from a live entry's control, which the focus is on again.
  firstLive()?.focus();
  was = inside() && document.activeElement !== panel;
  r.frame(heardAt(12, { revision: 6, queueRev: 5, length: 3, hold: "check", commands: ["stop"] }));
  await settle();
  check("a revision that disables every action of its entries: the focus on the panel itself, which takes it by its tabindex",
    was && !panel.hidden && buttons().length > 0 && buttons().every((b) => b.disabled) && document.activeElement === panel && panel.getAttribute("tabindex") === "-1",
    [was, panel.hidden, buttons().map((b) => b.disabled), focusName(), panel.getAttribute("tabindex")]);
  was = !panel.hidden && document.activeElement === panel;
  await escape();
  check("Escape from the panel itself closes it, the focus back on Queue", was && panel.hidden && document.activeElement === queue, [was, panel.hidden, focusName()]);
  // The queue emptied: opened, it has nothing but the panel to hold the focus.
  r.s.on("GET", ROUTES.queue, async () => ({ body: { epoch: E1, readAt: 7, queueRev: 7, token: 4, selected: 0, entries: [] } }));
  r.frame(pub({ revision: 7, queueRev: 7, length: 0 }));
  await settle();
  opened = await open();
  check("an empty queue opened: the focus on the panel itself", opened && buttons().length === 0 && document.activeElement === panel, [opened, buttons().length, focusName()]);
  // Its entries back: the focus leaving the panel closes it.
  r.s.on("GET", ROUTES.queue, async () => ({ body: { epoch: E1, readAt: 8, queueRev: 8, token: 5, selected: 11, entries: coveredQueue } }));
  r.frame(heardAt(11, { revision: 8, queueRev: 8 }));
  await settle();
  opened = await open();
  const [one, two] = buttons().filter((b) => b.classList.contains("np-queue-title"));
  two?.focus();
  panel.fire("focusout", { target: one, relatedTarget: two });
  await settle();
  check("the focus moving between its entries leaves it open", opened && !panel.hidden && document.activeElement === two, [opened, panel.hidden, focusName()]);
  output.focus();
  panel.fire("focusout", { target: two, relatedTarget: output });
  await settle();
  check("the focus leaving it (Tab past its last entry, Shift+Tab out) closes it, its aria-expanded false",
    panel.hidden && queue.getAttribute("aria-expanded") === "false" && document.activeElement === output, [panel.hidden, queue.getAttribute("aria-expanded"), focusName()]);
  opened = await open();
  let prevented = false;
  queue.fire("mousedown", { preventDefault() { prevented = true; } });
  // A browser moves the focus to the button it presses, unless the press is
  // prevented, and the panel hears it leave.
  if (!prevented) {
    const from = document.activeElement;
    queue.focus();
    panel.fire("focusout", { target: from, relatedTarget: queue });
    await settle();
  }
  queue.click();
  await settle();
  check("a press of Queue while it is open closes it once, taking no focus on the way, the focus back on Queue",
    opened && prevented && panel.hidden && document.activeElement === queue, [opened, prevented, panel.hidden, focusName()]);
  opened = await open();
  output.click();
  await settle();
  check("the output menu opened beside the open queue: the queue closed, its aria-expanded false",
    opened && !menu.hidden && panel.hidden && queue.getAttribute("aria-expanded") === "false", [opened, menu.hidden, panel.hidden, queue.getAttribute("aria-expanded")]);
  r.body.fire("click");
  output.click();
  await settle();
  const menuOpen = !menu.hidden;
  queue.click();
  await settle();
  check("the queue opened beside the open menu: the menu closed, its aria-expanded false, the focus in the queue",
    menuOpen && !panel.hidden && menu.hidden && output.getAttribute("aria-expanded") === "false" && panel.contains(document.activeElement),
    [menuOpen, panel.hidden, menu.hidden, output.getAttribute("aria-expanded"), focusName()]);
};

// A redraw of the open queue keeps the focus on the action of the entry that
// held it, found by the entry's id, never by its row (CON025): another
// controller appends an entry and removes the first while the queue is read
// again, the read held, then answered with the entry a row up; Enter on what
// holds the focus then removes that entry.
S.TestTheOpenQueuesFocusStaysOnItsEntryAcrossARedraw = async () => {
  media({ width: 320, coarse: true, hover: false });
  const r = await coveredBar();
  const [A, B, C, D] = coveredQueue;
  r.s.on("GET", ROUTES.queue, async () => ({ body: { epoch: E1, readAt: 4, queueRev: 4, token: 2, selected: 12, entries: [A, B, C] } }));
  r.frame(heardAt(12, { revision: 4, length: 3 }));
  await settle();
  const queue = r.find("Queue");
  const panel = findAll(r.body, (n) => n.attrs?.id === "np-queue")[0];
  const routeTo = await nowRoutes(r, { row: true, folds: [r.find("Shuffle"), r.find("Previous"), r.find("Stop"), queue, r.find("Mute")] });
  await routeTo("now");
  queue.focus();
  queue.click();
  await settle();
  const removeOf = (t) => findAll(panel, (n) => n.tagName === "BUTTON" && n.getAttribute("aria-label") === `Remove ${t} from the bridge's queue`)[0] || null;
  const picks = () => findAll(panel, (n) => n.tagName === "BUTTON" && n.classList.contains("np-queue-title"));
  removeOf("C")?.focus();
  const onC = !panel.hidden && !!removeOf("C") && document.activeElement === removeOf("C");
  const g = gate();
  r.s.on("GET", ROUTES.queue, async () => { await g.p; return { body: { epoch: E1, readAt: 6, queueRev: 6, token: 3, selected: 12, entries: [B, C, D] } }; });
  r.frame(heardAt(12, { revision: 5, queueRev: 5, length: 4 }));
  await settle();
  check("another controller's append while the queue is read again: C's Remove, drawn again, keeps the focus, every entry's pick waiting",
    onC && !panel.hidden && picks().length === 3 && picks().every((b) => b.disabled) && document.activeElement === removeOf("C"),
    [onC, panel.hidden, picks().map((b) => b.disabled), focusName()]);
  r.frame(heardAt(12, { revision: 6, queueRev: 6, length: 3 }));
  await settle();
  check("its removal of the first entry, the read still held: C's Remove keeps the focus", !panel.hidden && document.activeElement === removeOf("C"), focusName());
  g.open();
  await settle();
  const rows = findAll(panel, (n) => n.tagName === "LI");
  check("the read answered, the first entry gone and D after C: C's Remove, now the second row's, keeps the focus",
    rows.length === 3 && !!rows[1] && rows[1].contains(document.activeElement) && document.activeElement === removeOf("C"), [rows.length, focusName()]);
  r.s.on("POST", ROUTES.remove, async (e) => answer(recOf(e, { kind: "delete" }), heardAt(12, { revision: 7, queueRev: 7, length: 2 })));
  document.activeElement.click();
  await settle();
  const removals = r.s.posts(ROUTES.remove).map((e) => e.body.entry);
  check("Enter on it asks the bridge to remove C, by C's id", JSON.stringify(removals) === JSON.stringify([C.id]), [removals, r.s.posts().map((e) => e.path)]);
};

// sharedControls runs app.js's own setDisabled and its publication on window,
// and the listener that ends its claims on the document, cut from the shipped
// app.js by the case's test (the harness's last argument), so the bar's
// controls disable and give the focus back as the console's do, never by
// ui.js's plain assignment; it answers whether the helper was published.
// pageRig runs it (`controls`) once the page's document exists.
async function sharedControls() {
  if (!controlsScript) return false;
  const fs = await import("node:fs");
  const vm = await import("node:vm");
  vm.runInThisContext(fs.readFileSync(controlsScript, "utf8"), { filename: "app-controls.js" });
  return typeof window.BridgeControls?.setDisabled === "function";
}

S["TestADisabledControlHandsItsFocusOn/APlayTheEngineNoLongerTakes"] = async () => {
  // Now Playing on a phone: the bridge's player chosen and stopped, one entry
  // queued, so the engine offers its play.
  media({ width: 390, coarse: true, hover: false });
  store.set(OUTPUT_KEY, "bridge");
  const r = await barPage({ latest: pub({ revision: 3, queueRev: 3, length: 1 }), controls: true });
  const wired = r.wired;
  r.out.subscribe(() => {});
  await settle();
  const play = r.byClass("np-btn-play");
  const output = r.find("Output: the bridge's player");
  const routeTo = await nowRoutes(r, { row: true, folds: [r.find("Shuffle"), r.find("Previous"), r.find("Stop"), r.find("Queue"), r.find("Mute")] });
  await routeTo("now");
  const heading = document.getElementById("player-title");
  play.focus();
  const onPlay = wired && !play.disabled && document.activeElement === play;
  // Another controller removes the entry: the engine offers no play.
  r.frame(pub({ revision: 4, queueRev: 4, length: 0 }));
  await settle();
  check("another controller empties the queue: Play, disabled under the focus, hands it to Output, shown and live",
    onPlay && play.disabled && document.activeElement === output && shown(output) && !output.disabled, [wired, onPlay, play.disabled, focusName()]);
  // An entry back, then removed again, Output given no box: the heading.
  r.frame(pub({ revision: 5, queueRev: 5, length: 1 }));
  await settle();
  check("an entry back: Play, live again, takes nothing, the focus staying on Output", !play.disabled && document.activeElement === output, focusName());
  play.focus();
  const again = !play.disabled && document.activeElement === play;
  output.folded = true;
  r.frame(pub({ revision: 6, queueRev: 6, length: 0 }));
  await settle();
  check("emptied again where Output has no box: Now Playing's heading takes the focus", again && play.disabled && document.activeElement === heading,
    [again, play.disabled, focusName()]);
  output.folded = false;
};

S["TestADisabledControlHandsItsFocusOn/ASwitchUnderWayLeavesItToSetDisabled"] = async () => {
  // A mouse's wide window, three zones, which draw no More; the bridge's
  // player playing, its Play (named Pause) focused.
  media({ width: 1440 });
  store.set(OUTPUT_KEY, "bridge");
  const r = await barPage({ latest: playing({ revision: 3 }), controls: true });
  const wired = r.wired;
  r.out.subscribe(() => {});
  await settle();
  r.find("More controls").folded = true;
  const play = r.byClass("np-btn-play");
  play.focus();
  const onPlay = wired && !play.disabled && document.activeElement === play;
  // A switch to this browser, its barrier held: the bridge's commands wait.
  const g = gate();
  const handover = { tracks: [{ id: "x1", path: "Album/01.flac", track: flac(1) }], selected: 0, position: 0, playing: false };
  r.s.on("POST", ROUTES.switchOut, async (e) => { await g.p; return answer(recOf(e, { kind: "switch-out", silence: 5, handover }), pub({ revision: 5, silent: true })); });
  const p = r.out.pick("browser");
  await settle();
  check("a switch under way disables Play, whose focus is left to setDisabled, not handed on",
    onPlay && play.disabled && document.activeElement === document.body && play.dataset.refocus === "1", [wired, onPlay, play.disabled, focusName(), play.dataset.refocus]);
  g.open();
  await p;
  await settle();
  check("the switch done, this browser's track taken: Play live again, setDisabled gives it the focus back",
    r.out.view().output === "browser" && !play.disabled && document.activeElement === play && shown(play), [r.out.view().output, play.disabled, focusName()]);
};

// ---- What becomes of a claim a switch leaves (CON025) ----
//
// setDisabled's claim on a control an output's switch disables stands until
// the focus lands anywhere (app.js's endRefocusClaims, run on the page's
// document) or the switch's phase ends: the bar then gives the focus to the
// control where it is live again, else hands it on by its chain, clearing the
// claim even where nothing takes it. Each case starts its switch by the
// output's own pick (a start by program: the menu's pick leaves the focus on
// Output, ThroughTheMenuNoneIsMade), the bar in the three zones.

// claimedBySwitch opens the bar on the bridge's player in st, on `page` (a
// player route, or none for an operator page), focuses `label`'s control, and
// starts a switch to this browser that `answer` answers once land() lets it go.
async function claimedBySwitch(st, label, answer, page = "now") {
  media({ width: 1440 });
  store.set(OUTPUT_KEY, "bridge");
  const r = await barPage({ latest: st, controls: true });
  r.out.subscribe(() => {});
  await settle();
  r.find("More controls").folded = true;
  if (page) await (await nowRoutes(r, { row: false, folds: [] }))(page);
  const c = label === "Play" ? r.byClass("np-btn-play") : r.find(label);
  c?.focus();
  const on = r.wired && !!c && document.activeElement === c;
  const g = gate();
  r.s.on("POST", ROUTES.switchOut, async (e) => { await g.p; return answer(e); });
  void r.out.pick("browser");
  await settle();
  const claimed = on && c.disabled && document.activeElement === document.body && c.dataset.refocus === "1";
  return { r, c, claimed, output: r.find("Output: the bridge's player"), land: async () => { g.open(); await settle(); } };
}

S["TestTheBarSettlesTheClaimASwitchLeaves/ARefusedSwitchLeavesPlayDisabled"] = async () => {
  const { r, c: play, claimed, output, land } = await claimedBySwitch(playing({ revision: 3, length: 1 }), "Play", () => refusal("bad_json", null, 400, "a JSON body is required"));
  // Another controller empties the bridge's queue while the switch runs.
  r.frame(pub({ revision: 4, queueRev: 4, length: 0 }));
  await settle();
  await land();
  check("the switch refused, back on the bridge with Play disabled: the bar hands Play's focus to Output",
    claimed && r.out.view().output === "bridge" && play.disabled && document.activeElement === output, [claimed, r.out.view().output, play.disabled, focusName()]);
  r.frame(pub({ revision: 5, queueRev: 5, length: 1 }));
  await settle();
  check("an entry queued again: Play, live again, takes nothing, the focus staying on Output", !play.disabled && document.activeElement === output, focusName());
};

S["TestTheBarSettlesTheClaimASwitchLeaves/ThroughTheMenuNoneIsMade"] = async () => {
  media({ width: 1440 });
  store.set(OUTPUT_KEY, "bridge");
  const r = await barPage({ latest: playing({ revision: 3, length: 1 }), controls: true });
  r.out.subscribe(() => {});
  await settle();
  await (await nowRoutes(r, { row: false, folds: [] }))("now");
  const play = r.byClass("np-btn-play");
  const output = r.find("Output: the bridge's player");
  const g = gate();
  r.s.on("POST", ROUTES.switchOut, async () => { await g.p; return refusal("bad_json", null, 400, "a JSON body is required"); });
  output.focus();
  output.click();
  const pick = findAll(document.getElementById("np-output-menu"), (n) => n.tagName === "BUTTON" && n.textContent === "This browser")[0];
  pick?.focus();
  pick?.click();
  await settle();
  r.frame(pub({ revision: 4, queueRev: 4, length: 0 }));
  await settle();
  const running = r.s.posts(ROUTES.switchOut).length === 1 && document.activeElement === output;
  g.open();
  await settle();
  check("This browser picked from the menu, the switch refused with Play disabled: Output keeps the focus and Play holds no claim",
    running && r.wired && r.out.view().output === "bridge" && play.disabled && document.activeElement === output && !("refocus" in play.dataset),
    [running, r.out.view().output, play.disabled, focusName(), play.dataset.refocus]);
};

S["TestTheBarSettlesTheClaimASwitchLeaves/APlayThatTakesItsBoxAsTheSwitchLands"] = async () => {
  // The bridge stopped with two queued and none heard: the bar is empty, and
  // once this browser is the output player.css hides its transport
  // (.npbar-empty[data-output="browser"] .np-center), until the queue taken
  // gives it a track.
  const handover = { tracks: [{ id: "x1", path: "Album/01.flac", track: flac(1) }, { id: "x2", path: "Album/02.flac", track: flac(2) }], selected: 0, position: 0, playing: false };
  const { r, c: play, claimed, land } = await claimedBySwitch(pub({ revision: 3, queueRev: 3, length: 2 }), "Play",
    (e) => answer(recOf(e, { kind: "switch-out", silence: 5, handover }), pub({ revision: 5, silent: true })));
  Object.defineProperty(r.byClass("np-center"), "folded", { get: () => r.bar.classList.contains("npbar-empty") && r.bar.dataset.output === "browser" });
  const empty = r.bar.classList.contains("npbar-empty");
  await land();
  check("the empty bar's Play, given back while this browser's empty bar hides it and shown once the queue is taken: it has the focus",
    claimed && empty && r.out.view().output === "browser" && !r.bar.classList.contains("npbar-empty") && !play.disabled && document.activeElement === play && shown(play),
    [claimed, empty, r.out.view().output, r.bar.className, play.disabled, focusName()]);
};

S["TestTheBarSettlesTheClaimASwitchLeaves/AnAnswerLostLeavesPlayDisabled"] = async () => {
  const handover = { tracks: [{ id: "x1", path: "Album/01.flac", track: flac(1) }], selected: 0, position: 0, playing: false };
  const { r, c: play, claimed, output, land } = await claimedBySwitch(playing({ revision: 3, length: 1 }), "Play", () => "lost");
  const held = gate();
  r.s.on("GET", ROUTES.operation, async (e) => { await held.p; return readBackOf(e, { handover }); });
  r.frame(pub({ revision: 4, queueRev: 4, length: 0 }));
  await settle();
  await land();
  check("the switch's answer lost, its record read back and held, Play disabled: as the switch's phase ends the bar hands Play's focus to Output",
    claimed && r.out.view().phase === PHASE.unconfirmed && play.disabled && document.activeElement === output, [claimed, r.out.view().phase, play.disabled, focusName()]);
  held.open();
  await settle();
  check("the record read back done, this browser the output, Play live: the focus stays on Output",
    r.out.view().output === "browser" && !play.disabled && document.activeElement === output, [r.out.view().output, play.disabled, focusName()]);
};

// aStopClaimAsThePlayerGoes: the bridge's Stop focused as a switch starts,
// which is refused for no player offered, this browser's queue empty, so the
// bar hides whole; then the player offered again by a newer revision's frame,
// the bridge's player picked, its Stop live. It says the focus after each.
async function aStopClaimAsThePlayerGoes(page) {
  const { r, c: stop, claimed, land } = await claimedBySwitch(playing({ revision: 3 }), "Stop", () => refusal("player_not_offered", null, 409, "no player"), page);
  await land();
  const hid = { gone: claimed && r.bar.hidden === true && !("refocus" in stop.dataset), at: document.activeElement };
  r.frame(playing({ revision: 6 }));
  await settle();
  await r.out.pick("bridge");
  r.frame(playing({ revision: 7 }));
  await settle();
  return { hid, back: !r.bar.hidden && shown(stop) && !stop.disabled, at: document.activeElement, heading: document.getElementById("player-title") };
}

S["TestTheBarSettlesTheClaimASwitchLeaves/OnAnOperatorPage"] = async () => {
  const { hid, back, at, heading } = await aStopClaimAsThePlayerGoes(null);
  check("an operator page, which has no heading for it: the bar hidden whole, the claim cleared, the focus left on the body",
    !heading && hid.gone && hid.at === document.body, [!!heading, hid.gone, hid.at === document.body]);
  check("the player offered again, the bridge's Stop live again: it takes nothing, the focus staying on the body", back && at === document.body, [back, focusName()]);
};

S["TestTheBarSettlesTheClaimASwitchLeaves/OnAPlayerPageOffNow"] = async () => {
  const { hid, back, at, heading } = await aStopClaimAsThePlayerGoes("albums");
  check("the albums: the bar hidden whole, the claim cleared, the page's heading takes the focus",
    !!heading && hid.gone && hid.at === heading, [!!heading, hid.gone, hid.at?.tagName]);
  check("the player offered again, the bridge's Stop live again: it takes nothing, the focus staying on the heading", back && at === heading, [back, focusName()]);
};

// Where the whole bar hides on a player page, Now Playing or another, the
// page's heading takes the focus (CON025): a box that offers no player, this
// browser's track ended by the lock screen's Stop, which empties its queue (a
// queue's own end pauses and keeps the track).
S.TestNowPlayingsHeadingTakesTheFocusWhenTheBarHides = async () => {
  media({ width: 390, coarse: true, hover: false });
  const r = await barPage({ noFrame: true });
  r.s.on("GET", ROUTES.now, async () => ({ status: 409, body: { error: "player_not_offered", message: "no player" } }));
  await r.out.sampleNow();
  await settle();
  r.audio.playQueue([flac(1, { albumId: "q1" })], 0);
  r.el.metadata(200);
  await settle();
  const routeTo = await nowRoutes(r, { row: true, folds: [r.find("Shuffle"), r.find("Previous"), r.find("Mute")] });
  await routeTo("now");
  const heading = document.getElementById("player-title");
  const a = titleLink(r);
  a?.focus();
  const linked = r.out.view().notOffered && !!a && document.activeElement === a && typeof session.handlers.stop === "function";
  session.handlers.stop();
  await settle();
  check("no player offered, Now Playing's album link focused: the lock screen's Stop hides the bar, the focus on the page's heading",
    linked && r.bar.hidden === true && r.audio.snapshot().track === null && document.activeElement === heading,
    [linked, r.bar.hidden, r.audio.snapshot().track, focusName()]);
  r.audio.playQueue([flac(1, { albumId: "q1" })], 0);
  r.el.metadata(200);
  await settle();
  await routeTo("albums");
  const opener = openerOf(r);
  opener?.focus();
  const onOpener = !!opener && document.activeElement === opener;
  session.handlers.stop();
  await settle();
  check("on the albums the bar hides with the focus on its opener: their heading takes it", onOpener && r.bar.hidden === true && document.activeElement === heading,
    [onOpener, r.bar.hidden, focusName()]);
};

S.TestTheOneRowTitleIsLeftToTheOpenersName = async () => {
  const mq = media({ width: 390, coarse: true, hover: false });
  const r = await barPage();
  r.out.subscribe(() => {});
  r.audio.playQueue([flac(1, { albumId: "q1" })], 0);
  r.el.metadata(200);
  await settle();
  const title = r.byClass("np-title");
  check("one row: the title, which the opener over it names, is out of the accessibility tree",
    title.getAttribute("aria-hidden") === "true" && openerOf(r)?.getAttribute("aria-label") === "Now playing: «T1»", [title.getAttribute("aria-hidden"), openerOf(r)?.getAttribute("aria-label")]);
  mq.set({ width: 1440, coarse: false, hover: true });
  await settle();
  check("the three zones: the title, its album's link, is read", title.getAttribute("aria-hidden") === null && !!titleLink(r), [title.getAttribute("aria-hidden"), !!titleLink(r)]);
  mq.set({ width: 390, coarse: true, hover: false });
  r.audio.clearQueue();
  await settle();
  await r.out.pick("bridge");
  r.frame(pub({ revision: 5, queueRev: 4, length: 2, selected: 11 }));
  await settle();
  check("one row, the bridge stopped: its words, which the opener does not name, are read", title.textContent === "Stopped" && title.getAttribute("aria-hidden") === null &&
    openerOf(r)?.getAttribute("aria-label") === "Now playing", [title.textContent, title.getAttribute("aria-hidden"), openerOf(r)?.getAttribute("aria-label")]);
};

S.TestABrowserRowsAlbumJoinsItsArtistUnderTheTitle = async () => {
  const r = await barPage();
  r.out.subscribe(() => {});
  // One row naming its album, as the bridge's rows do; the catalog's rows name none.
  r.audio.playQueue([flac(1, { artist: "Ada Fields", album: "First Light" }), flac(2, { artist: "Ada Fields" })], 0);
  r.el.metadata(200);
  await settle();
  check("a row that names its album: its artist and its album under the title", r.byClass("np-sub").textContent === "Ada Fields — First Light", r.byClass("np-sub").textContent);
  r.audio.advance(1);
  await settle();
  check("a row that names none: its artist alone", r.byClass("np-sub").textContent === "Ada Fields", r.byClass("np-sub").textContent);
};

S.TestTheMenuSaysWhatTheBridgesPlayerDoesNotDoAndItsControlsNameIt = async () => {
  store.set(OUTPUT_KEY, "bridge");
  const r = await barPage({ latest: playing({ revision: 3, seek: false }) });
  r.out.subscribe(() => {});
  r.s.on("POST", ROUTES.switchOut, async (e) => answer(recOf(e, { kind: "switch-out", silence: 4 }), pub({ revision: 4, silent: true })));
  await settle();
  const line = findAll(r.body, (n) => n.attrs?.id === "np-bridge-limits")[0];
  const menu = findAll(r.body, (n) => n.attrs?.id === "np-output-menu")[0];
  check("the output menu holds one line of what the bridge's player does not do, in its words",
    !!line && !!menu && menu.contains(line) && [WORDS.noShuffle, WORDS.noRepeatOne, WORDS.fixedLevel, WORDS.noSeekDSD].every((w) => line.textContent.includes(w)), line?.textContent);
  const named = () => [r.find("Shuffle"), r.find("Repeat off"), r.find("Mute"), r.byClass("np-vol"), r.byClass("np-seek")];
  check("with the bridge's player chosen, Shuffle, Repeat, Mute, the volume and the seek name it",
    named().every((c) => c?.getAttribute("aria-describedby") === "np-bridge-limits"), named().map((c) => c?.getAttribute("aria-describedby")));
  check("their titles and their disabled stay", r.find("Shuffle").title === WORDS.noShuffle && r.find("Shuffle").disabled && r.find("Repeat off").title.includes(WORDS.noRepeatOne) &&
    r.byClass("np-vol").title === WORDS.fixedLevel && r.byClass("np-vol").disabled && r.find("Mute").disabled, [r.find("Shuffle").title, r.byClass("np-vol").title]);
  await r.out.pick("browser");
  await settle();
  check("back on this browser no control names it", r.out.view().output === "browser" && named().every((c) => c && c.getAttribute("aria-describedby") === null),
    [r.out.view().output, named().map((c) => c?.getAttribute("aria-describedby"))]);
};

// B1275: the bridge's player seeks DSD it plays native or as DoP and not DSD
// it converts to PCM, so the words say that alone, the scrubber names it
// only on converted DSD the state does not seek, and a move to the bridge's
// player still keeps no position within DSD, in its record's words.
S.TestTheConsoleSaysTheBridgeSeeksAllButConvertedDSD = async () => {
  const conv = "The bridge's player does not seek within DSD it converts to PCM";
  const { refusedWord } = await import(new URL("output.js", dirURL));
  check("the words name DSD the bridge's player converts", WORDS.noSeekDSD === conv && refusedWord("seek_unsupported") === conv, [WORDS.noSeekDSD, refusedWord("seek_unsupported")]);
  store.set(OUTPUT_KEY, "bridge");
  const native = { entry: 11, path: "DSD/01.dsf", named: true, title: "D1", codec: "DSD", bits: 1, rateHz: 2822400, channels: 2, duration: 200 };
  const r = await barPage({ latest: playing({ revision: 3, track: native, seek: true }) });
  r.out.subscribe(() => {});
  await settle();
  const seek = r.byClass("np-seek");
  check("DSD the state seeks: the scrubber live, its title naming no reason", !seek.disabled && seek.title === "", [seek.disabled, seek.title]);
  r.frame(playing({ revision: 4, track: { ...native, bits: 24, rateHz: 176400 }, seek: false }));
  await settle();
  check("DSD it converts: the scrubber disabled, its title the reason", seek.disabled && seek.title === WORDS.noSeekDSD, [seek.disabled, seek.title]);
  r.frame(playing({ revision: 5, track: native, seek: false }));
  await settle();
  check("DSD it plays natively, the state not seeking: no reason named", seek.disabled && seek.title === "", [seek.disabled, seek.title]);
  const s = await started({ browser: { position: 42, pcm: false, index: 0, playing: true } });
  s.s.on("POST", ROUTES.replace, async () => answer(rec(s, { kind: "replace", status: "done", seek: "dsd_or_unknown_length" }), playing({ revision: 4 })));
  await s.out.pick("bridge");
  await settle();
  check("a move to the bridge's player keeps no position within DSD, its record says",
    s.v().line === "The track plays from its start: a move to the bridge's player keeps no position within DSD, or the track's length is not known", s.v().line);
};

S.TestTheQueuePanelSaysWhyItsEntriesWaitWhileItsQueueIsReadAgain = async () => {
  store.set(OUTPUT_KEY, "bridge");
  const r = await barPage({ latest: playing({ revision: 3, queueRev: 3, length: 2 }) });
  r.out.subscribe(() => {});
  let reads = 0;
  const g = gate();
  r.s.on("GET", ROUTES.queue, async () => {
    reads += 1;
    if (reads === 1) return { body: { epoch: E1, readAt: 4, queueRev: 4, token: 2, selected: 11, entries: [{ id: 11, path: "Album/01 A.flac" }, { id: 12, path: "Album/02 B.flac" }] } };
    await g.p;
    return { body: { epoch: E1, readAt: 5, queueRev: 5, token: 3, selected: 11, entries: [{ id: 21, path: "Album/09 New.flac" }, { id: 11, path: "Album/01 A.flac" }, { id: 12, path: "Album/02 B.flac" }] } };
  });
  r.frame(playing({ revision: 4, queueRev: 4, length: 2 }));
  await settle();
  r.find("Queue").click();
  await settle();
  const panel = findAll(r.body, (n) => n.attrs?.id === "np-queue")[0];
  const note = () => findAll(panel, (n) => n.attrs?.id === "np-queue-behind")[0] || null;
  const rows = () => findAll(panel, (n) => n.tagName === "BUTTON" && n.classList.contains("np-queue-title"));
  check("the queue current: no line, no entry naming one", rows().length === 2 && !note() && rows().every((b) => b.getAttribute("aria-describedby") === null), [rows().length, !!note()]);
  r.frame(playing({ revision: 5, queueRev: 5, length: 3 }));
  await settle();
  check("while it is read again: a line at the panel's top in its words, each entry it disables naming it",
    !!note() && panel.children[0] === note() && note().textContent === WORDS.queueBehind && rows().every((b) => b.disabled && b.getAttribute("aria-describedby") === "np-queue-behind"),
    [note()?.textContent, rows().map((b) => [b.disabled, b.getAttribute("aria-describedby")])]);
  g.open();
  await settle();
  check("once read: the line gone, its entries naming nothing", rows().length === 3 && !note() && rows().every((b) => !b.disabled && b.getAttribute("aria-describedby") === null),
    [rows().length, !!note()]);
};

S.TestTheMenuSaysWhatTheDACIsHandedWhileTheBridgePlays = async () => {
  store.set(OUTPUT_KEY, "bridge");
  const sig = { transport: "", format: "DSD_U32_BE", rateHz: 88200, channels: 2, validBits: 0, state: "running" };
  const dsdTrack = { ...playing().track, codec: "DSD", bits: 1, rateHz: 2822400 };
  const r = await barPage({ latest: playing({ revision: 3, signal: sig, track: dsdTrack }) });
  r.out.subscribe(() => {});
  await settle();
  r.find("Output: the bridge's player").click();
  await settle();
  const pick = findAll(r.body, (n) => n.classList.contains("np-pick") && n.textContent.startsWith("The bridge's player"))[0];
  const lines = () => findAll(pick, (n) => n.classList.contains("np-pick-line"));
  check("the pick's line says what plays, as it did", lines()[0]?.textContent === "playing «A»", lines()[0]?.textContent);
  check("a line of its own says what the DAC is handed: its format, its channels and the sink's state",
    lines().length === 2 && lines()[1].textContent === "What the DAC is handed: DSD_U32_BE · 2 ch · running", lines().map((n) => n.textContent));
  check("the chip keeps its title", r.byClass("np-chip").title === "DSD_U32_BE · 2 ch · running", r.byClass("np-chip").title);
  r.frame(playing({ revision: 4, transport: "paused", silent: true, signal: sig, track: dsdTrack }));
  await settle();
  check("paused: no line of the DAC", lines()[0]?.textContent === "paused on «A»" && (lines()[1]?.textContent ?? "") === "", lines().map((n) => n.textContent));
};

S.TestARenderPaintsThisBrowsersTimesRailAndBandForTheTrackItShows = async () => {
  const r = await pageRig();
  const ticks = [];
  globalThis.setInterval = (fn) => { ticks.push(fn); return 0; };
  const np = await import(new URL("nowplaying.js", dirURL));
  np.mount();
  const bar = r.body.children.find((c) => c.attrs.id === "nowplaying");
  const one = (cls) => findAll(bar, (n) => n.classList.contains(cls))[0];
  const rail = {};
  const seek = {};
  one("np-rail").style = { setProperty: (k, v) => { rail[k] = v; }, removeProperty() {} };
  one("np-seek").style = { setProperty: (k, v) => { seek[k] = v; }, removeProperty() {} };
  const times = () => findAll(bar, (n) => n.classList.contains("np-time")).map((n) => n.textContent);
  r.audio.playQueue([flac(1), flac(2), flac(3)], 0);
  r.el.metadata(200);
  r.el.currentTime = 100;
  r.el.buffered = { length: 1, start: () => 0, end: () => 150 };
  ticks[0]?.();
  check("playing: the times, the rail and the band where the track is",
    times()[0] === "1:40" && times()[1] === "3:20" && rail["--np-progress"] === "50%" && rail["--np-loaded"] === "75%" && seek["--np-loaded"] === "75%", [times(), rail, seek]);
  r.el.buffered = { length: 0 };
  r.audio.advance(1);
  await settle();
  check("a track change: right after its render, before any tick, the new track's times, rail and band",
    times()[0] === "0:00" && times()[1] === "0:00" && rail["--np-progress"] === "0%" && rail["--np-loaded"] === "0%" && seek["--np-loaded"] === "0%", [times(), rail, seek]);
  r.el.metadata(300);
  await settle();
  check("its length as soon as the render knows it, before any tick", times()[1] === "5:00", times());
  r.el.currentTime = 60;
  r.el.buffered = { length: 1, start: () => 0, end: () => 150 };
  ticks[0]?.();
  r.audio.advance(1);
  r.el.metadata(Infinity);
  await settle();
  ticks[0]?.();
  check("an unseekable track after a fetched one: no band on the rail or the seek, and no length",
    rail["--np-loaded"] === "0%" && seek["--np-loaded"] === "0%" && times()[1] === "—", [rail, seek, times()]);
  // The bridge's player, then back to this browser on a handover.
  r.s.on("POST", ROUTES.replace, async (e) => answer(recOf(e, { kind: "replace", sent: 1, of: 1 }), playing({ revision: 4 })));
  await r.out.pick("bridge");
  await settle();
  ticks[0]?.();
  check("the bridge's player chosen: its times", r.out.view().output === "bridge" && times()[1] === "5:00", [r.out.view().output, times()]);
  // The answer's state keeps the bridge's track, paused at 10 s, which the bar
  // paints while the bridge's player is still the output.
  r.s.on("POST", ROUTES.switchOut, async (e) => answer(recOf(e, { kind: "switch-out", silence: 5,
    handover: { tracks: [{ id: "x9", path: "Album/09.flac", track: flac(9) }], selected: 0, position: 0, playing: false } }),
  playing({ revision: 5, transport: "paused", silent: true, anchor: { ...playing().anchor, advancing: false } })));
  await r.out.pick("browser");
  await settle();
  check("a switch to this browser: right after its render, before any tick, this browser's track's times, rail and band",
    r.out.view().output === "browser" && r.audio.snapshot().track?.path === "Album/09.flac" && times()[0] === "0:00" && times()[1] === "0:00" &&
    rail["--np-progress"] === "0%" && rail["--np-loaded"] === "0%", [r.out.view().output, times(), rail]);
};

S.TestAnAlbumAsksThisBrowserWhatTheQueuePlays = async () => {
  const r = await pageRig({ gate: true, latest: pub({ revision: 3, silent: true }) });
  r.s.on("POST", ROUTES.switchOut, async (e) => answer(recOf(e, { kind: "switch-out", silence: 4 }), pub({ revision: 4, silent: true })));
  // A row the server calls universal whose type this browser's decoder does
  // not take, and no copy it does: the queue plays nothing of it.
  const ogg = flac(1, { path: "Album/01.ogg", codec: "Vorbis", play: { kind: "universal", contentType: "audio/ogg" } });
  let rows = await libraryRows([ogg], { id: "q1" });
  let p = albumParts(rows.view);
  check("a universal row this browser cannot decode: unplayable, its album's Play, Shuffle and Add to queue disabled",
    rows[0].getAttribute("aria-disabled") === "true" && p.play?.disabled && p.shuffle?.disabled && p.add?.disabled,
    [rows[0].getAttribute("aria-disabled"), p.play?.disabled, p.shuffle?.disabled, p.add?.disabled]);
  check("its reason said in the count line and the row's chip",
    /^1 of 1 can't play in a browser\./.test(p.line?.textContent || "") && rowChips(rows.view)[0] === "May not play in this browser",
    [p.line?.textContent, rowChips(rows.view)]);
  p.play?.click();
  await settle();
  check("its Play sends no barrier and plays nothing", r.s.posts(ROUTES.switchOut).length === 0 && r.el.plays.length === 0,
    [r.s.posts(ROUTES.switchOut).length, r.el.plays]);
  rows = await libraryRows([flac(2)], { id: "q2" });
  p = albumParts(rows.view);
  check("a row this browser decodes: playable, the album's controls live",
    rows[0].getAttribute("aria-disabled") === null && !p.play?.disabled && !p.shuffle?.disabled && !p.add?.disabled && !p.line,
    [rows[0].getAttribute("aria-disabled"), p.play?.disabled, p.line?.textContent]);
  // A row with no play field: the queue plays nothing of it, and its reason
  // is an element the page renders.
  rows = await libraryRows([{ path: "Album/03.flac", title: "T3", codec: "FLAC" }, flac(4)], { id: "q3" });
  const named = rows[0].getAttribute("aria-describedby");
  const reason = findAll(rows.view, (n) => n.getAttribute?.("id") === named)[0];
  check("a row with no play field: unplayable, its reason rendered where it points",
    rows[0].getAttribute("aria-disabled") === "true" && !!named && reason?.textContent === "Not playable in a browser",
    [rows[0].getAttribute("aria-disabled"), named, reason?.textContent]);
};

S.TestAnAlbumRedrawsWhenTheOutputFallsBackToThisBrowser = async () => {
  store.set(OUTPUT_KEY, "bridge");
  const r = await pageRig({ latest: playing({ revision: 3 }) });
  const rows = await libraryRows([flac(1)], { id: "f1" });
  const view = rows.view;
  const views = await import(new URL("views.js", dirURL));
  // As boot.js wires it (wireOutput): the output's change redraws the route.
  let redraws = 0;
  let redrawn = null;
  listen(r.out, { win: window, doc: document, onOutput: () => { redraws += 1; redrawn = views.renderAlbum(view, { id: "f1", gen: () => 1, setToolbar: () => {}, setCrumb: () => {}, trail: [] }); } });
  let p = albumParts(view);
  check("the bridge's player chosen: a row it says nothing of plays nowhere, the album's Play off",
    r.out.view().output === "bridge" && !r.out.view().notOffered && p.play?.disabled === true, [r.out.view().output, p.play?.disabled]);
  // GET now answers that no player is wired: this browser is the output now,
  // the pick of the bridge kept.
  r.s.on("GET", ROUTES.now, async () => ({ status: 409, body: { error: "player_not_wired", message: "no player" } }));
  await r.out.sampleNow();
  await settle();
  await redrawn;
  p = albumParts(view);
  const row = findAll(view, (n) => n.classList.contains("track-title"))[0];
  check("no player offered: the pick kept, this browser the output", r.out.view().notOffered && r.out.view().output === "bridge", r.out.view());
  check("the album redraws once for this browser: its FLAC row live, Play, Shuffle and Add to queue enabled",
    redraws === 1 && row?.getAttribute("aria-disabled") === null && p.play?.disabled === false && p.shuffle?.disabled === false && p.add?.disabled === false,
    [redraws, row?.getAttribute("aria-disabled"), p.play?.disabled, p.shuffle?.disabled, p.add?.disabled]);
};

S.TestAConfirmedDecodeFailureDisablesTheAlbumsHopelessPlay = async () => {
  const r = await pageRig({ gate: true, latest: pub({ revision: 3, silent: true }) });
  r.s.on("POST", ROUTES.switchOut, async (e) => answer(recOf(e, { kind: "switch-out", silence: 4 }), pub({ revision: 4, silent: true })));
  const t = longTimers();
  let rows = await libraryRows([flac(1)], { id: "d1" });
  rows[0].click();
  await settle();
  check("a start from the album: one barrier, one play", r.s.posts(ROUTES.switchOut).length === 1 && r.el.plays.length === 1, [r.s.posts(ROUTES.switchOut).length, r.el.plays]);
  // The album shown again after the queue started: its rows parsed afresh,
  // none of them an object the queue holds.
  rows = await libraryRows([flac(1)], { id: "d1" });
  const view = rows.view;
  // The byte probe of the source that fails: the bridge served it.
  const read = globalThis.fetch;
  globalThis.fetch = (url, init) => /^\/api\/player\/albums\//.test(String(url)) ? read(url, init) : Promise.resolve({ ok: true, status: 206, json: async () => ({}) });
  const views = await import(new URL("views.js", dirURL));
  let redrawn = null;
  let redraws = 0;
  // As boot.js wires it: a view's rerender is the route's (cut at three, so a
  // storm of them ends the case).
  window.addEventListener("player:rerender", () => {
    redraws += 1;
    if (redraws <= 3) redrawn = views.renderAlbum(view, { id: "d1", gen: () => 1, setToolbar: () => {}, setCrumb: () => {}, trail: [] });
  });
  r.el.fail(4);
  await settle();
  await redrawn;
  await settle();
  const p = albumParts(view);
  const row = findAll(view, (n) => n.classList.contains("track-title"))[0];
  check("the decode failure confirmed: the album redraws once, the row reads why, the album's Play, Shuffle and Add to queue disabled, the count line saying so",
    redraws === 1 && row?.getAttribute("aria-disabled") === "true" && rowChips(view)[0] === "Not playable in a browser" && p.play?.disabled && p.shuffle?.disabled && p.add?.disabled &&
    /^1 of 1 can't play in a browser\./.test(p.line?.textContent || ""), [redraws, row?.getAttribute("aria-disabled"), rowChips(view), p.play?.disabled, p.line?.textContent]);
  const barriers = r.s.posts(ROUTES.switchOut).length;
  const plays = r.el.plays.length;
  p.play?.click();
  await settle();
  check("its Play, with the skip held, sends no barrier and plays nothing", t.count(1200) === 1 && r.s.posts(ROUTES.switchOut).length === barriers && r.el.plays.length === plays,
    [t.count(1200), r.s.posts(ROUTES.switchOut).length - barriers, r.el.plays.length - plays]);
  t.fire(1200);
  await settle();
  check("the skip, let go, goes on as it did: through the gate, to the queue's end, nothing played",
    r.s.posts(ROUTES.switchOut).length === barriers + 1 && r.el.plays.length === plays && !r.audio.snapshot().playing,
    [r.s.posts(ROUTES.switchOut).length - barriers, r.el.plays.length - plays, r.audio.snapshot().playing]);
};

S.TestATapOnTheRailJumpsOnlyFromTheLetterItBeganOn = async () => {
  page();
  const ui = await import(new URL("ui.js", dirURL));
  const jumps = [];
  const rail = ui.indexRail([{ key: "A", offset: 1, count: 3 }, { key: "M", offset: 14, count: 2 }, { key: "Z", offset: 28, count: 1 }], (b) => jumps.push(b.key));
  const letter = (k) => rail.children.find((n) => n.textContent === k);
  const empty = rail.children.filter((n) => n.hasAttribute("disabled"));
  // A touch as WebKit delivers it: its pointerdown on the letter under the
  // finger, which the rail hears, then the click: a live letter's own, and an
  // empty letter's handed by touch adjustment to the nearest live one.
  const tap = (under, clicked) => {
    rail.fire("pointerdown", { target: under, pointerType: "touch", pointerId: 7, isPrimary: true });
    clicked?.fire("click", { detail: 1 });
  };
  for (const k of ["A", "M", "Z"]) tap(letter(k), letter(k));
  check("a tap on each live letter asks for its bucket once", JSON.stringify(jumps) === '["A","M","Z"]', jumps);
  const near = (n) => { const i = rail.children.indexOf(n); return letter(i < 7 ? "A" : (i < 21 ? "M" : "Z")); };
  for (const n of empty) tap(n, near(n));
  check("a tap on each of the 24 empty letters asks for nothing, whatever live letter its click is handed",
    empty.length === 24 && jumps.length === 3, [empty.length, jumps]);
  // No suppression left over: a key on a focused live letter, right after an
  // empty tap whose click went elsewhere and after one that made no click.
  tap(letter("B"), letter("A"));
  letter("A").fire("click", { detail: 0 });
  tap(letter("N"), null);
  letter("M").fire("click", { detail: 0 });
  rail.fire("pointerdown", { target: letter("Z"), pointerType: "mouse", pointerId: 1, isPrimary: true });
  letter("Z").fire("click", { detail: 1 });
  check("a key's click right after an empty tap, and a mouse's, each ask once", JSON.stringify(jumps) === '["A","M","Z","A","M","Z"]', jumps);
  // A touch that began beside the rail, its click handed to a live letter
  // after an empty tap's was refused: the letter's, as it was.
  tap(letter("B"), letter("A"));
  letter("A").fire("click", { detail: 1 });
  check("a click no touch on the rail began, after an empty tap's, asks once", JSON.stringify(jumps.slice(6)) === '["A"]', jumps.slice(6));
};

S.TestADecodeFailureClosesTheAlbumThatStartedIt = async () => {
  const r = await pageRig({ gate: true, latest: pub({ revision: 3, silent: true }) });
  r.s.on("POST", ROUTES.switchOut, async (e) => answer(recOf(e, { kind: "switch-out", silence: 4 }), pub({ revision: 4, silent: true })));
  const t = longTimers();
  const rows = await libraryRows([flac(1)], { id: "s1" });
  const view = rows.view;
  const views = await import(new URL("views.js", dirURL));
  let redraws = 0;
  let redrawn = null;
  // As boot.js wires it (cut at three, so a storm of them ends the case).
  window.addEventListener("player:rerender", () => {
    redraws += 1;
    if (redraws <= 3) redrawn = views.renderAlbum(view, { id: "s1", gen: () => 1, setToolbar: () => {}, setCrumb: () => {}, trail: [] });
  });
  // The byte probe of the source that fails: the bridge served it.
  const read = globalThis.fetch;
  globalThis.fetch = (url, init) => /^\/api\/player\/albums\//.test(String(url)) ? read(url, init) : Promise.resolve({ ok: true, status: 206, json: async () => ({}) });
  albumParts(view).play?.click();
  await settle();
  check("the album's Play: one barrier, one play", r.s.posts(ROUTES.switchOut).length === 1 && r.el.plays.length === 1, [r.s.posts(ROUTES.switchOut).length, r.el.plays]);
  // A network error's retry first, then the decode failure the probe confirms.
  r.el.fail(2);
  await settle();
  r.el.metadata(200);
  await settle();
  r.el.fail(4);
  await settle();
  await redrawn;
  await settle();
  let p = albumParts(view);
  const row = findAll(view, (n) => n.classList.contains("track-title"))[0];
  check("the failure confirmed after a retry: the page that started it redraws once, the row reads why, the count line says so, Play, Shuffle and Add to queue disabled",
    redraws === 1 && row?.getAttribute("aria-disabled") === "true" && rowChips(view)[0] === "Not playable in a browser" &&
    /^1 of 1 can't play in a browser\./.test(p.line?.textContent || "") && p.play?.disabled === true && p.shuffle?.disabled === true && p.add?.disabled === true,
    [redraws, row?.getAttribute("aria-disabled"), rowChips(view), p.line?.textContent, p.play?.disabled, p.shuffle?.disabled, p.add?.disabled]);
  const barriers = r.s.posts(ROUTES.switchOut).length;
  const plays = r.el.plays.length;
  p.play?.click();
  await settle();
  check("its Play, with the skip held, sends no barrier and plays nothing", t.count(1200) === 1 && r.s.posts(ROUTES.switchOut).length === barriers && r.el.plays.length === plays,
    [t.count(1200), r.s.posts(ROUTES.switchOut).length - barriers, r.el.plays.length - plays]);
  r.el.fire("timeupdate");
  r.audio.setShuffle(false);
  await settle();
  check("no redraw for the snapshots after it", redraws === 1, redraws);
  window.dispatchEvent(new Event("pagehide"));
  const stored = JSON.parse(store.get("bridge-player-queue") || "null");
  check("the stored queue keeps the row's play as the catalog sent it, so a reload plays it again",
    stored?.queue?.[0]?.play?.kind === "universal", stored?.queue?.[0]?.play);
  t.fire(1200);
  await settle();
  p = albumParts(view);
  check("the skip, let go, goes on as it did: through the gate, to the queue's end, nothing played",
    r.s.posts(ROUTES.switchOut).length === barriers + 1 && r.el.plays.length === plays && !r.audio.snapshot().playing && redraws === 1,
    [r.s.posts(ROUTES.switchOut).length - barriers, r.el.plays.length - plays, r.audio.snapshot().playing, redraws]);
  check("on this page the source stays refused: the row reads why and the album's Play is disabled",
    rowChips(view)[0] === "Not playable in a browser" && p.play?.disabled === true, [rowChips(view), p.play?.disabled]);
  // A reload over the queue the page stored: the failures are the page's
  // own, so the new page asks for the same source again.
  const failedSrc = r.el.plays[0];
  const st = pub({ revision: 5, silent: true });
  const d = await reloaded((s) => s.on("POST", ROUTES.switchOut, async (e) => answer(recOf(e, { kind: "switch-out", silence: 4 }), st)), st);
  const restored = d.audio.snapshot();
  check("the reload restores the row, paused, the same source on its element",
    restored.track?.path === "Album/01.flac" && !restored.playing && d.el.src === failedSrc && d.el.plays.length === 0,
    [restored.track?.path, restored.playing, d.el.src, failedSrc, d.el.plays]);
  d.audio.toggle();
  await settle();
  check("its Play asks the barrier and plays that source again",
    d.s.posts(ROUTES.switchOut).length === 1 && d.el.plays.length === 1 && d.el.plays[0] === failedSrc,
    [d.s.posts(ROUTES.switchOut).length, d.el.plays, failedSrc]);
};

S.TestAFailedVariantIsThatSourceAlone = async () => {
  const r = await pageRig({ gate: true, latest: pub({ revision: 3, silent: true }) });
  r.s.on("POST", ROUTES.switchOut, async (e) => answer(recOf(e, { kind: "switch-out", silence: 4 }), pub({ revision: 4, silent: true })));
  longTimers();
  const viaVariant = (v) => dsd(1, { play: { kind: "none", contentType: "audio/x-dsf", variantId: v, variantContentType: "audio/flac" } });
  let rows = await libraryRows([viaVariant("A")], { id: "v1" });
  const view = rows.view;
  const views = await import(new URL("views.js", dirURL));
  let redraws = 0;
  let redrawn = null;
  window.addEventListener("player:rerender", () => {
    redraws += 1;
    if (redraws <= 3) redrawn = views.renderAlbum(view, { id: "v1", gen: () => 1, setToolbar: () => {}, setCrumb: () => {}, trail: [] });
  });
  const read = globalThis.fetch;
  globalThis.fetch = (url, init) => /^\/api\/player\/albums\//.test(String(url)) ? read(url, init) : Promise.resolve({ ok: true, status: 206, json: async () => ({}) });
  albumParts(view).play?.click();
  await settle();
  check("the DSD row plays its browser variant A", r.el.plays.length === 1 && /variant=A$/.test(r.el.src), [r.el.plays.length, r.el.src]);
  r.el.fail(4);
  await settle();
  await redrawn;
  await settle();
  let p = albumParts(view);
  check("variant A confirmed undecodable: the album's Play disabled", redraws === 1 && p.play?.disabled === true, [redraws, p.play?.disabled]);
  // A fresh answer for the same path whose variant is now B, a source of its
  // own; the queue still holds the row whose A failed.
  rows = await libraryRows([viaVariant("B")], { id: "v1" });
  p = albumParts(rows.view);
  check("a fresh answer naming variant B: the album's Play enabled", p.play?.disabled === false && rows[0].getAttribute("aria-disabled") === null,
    [p.play?.disabled, rows[0].getAttribute("aria-disabled")]);
  p.play?.click();
  await settle();
  check("pressing it loads B", r.el.plays.length === 2 && /variant=B$/.test(r.el.src), [r.el.plays.length, r.el.src]);
};

// ---- An album's editions (B1023) ----
//
// An album whose folders hold the same songs (one album by its tags, as the
// phone's is) shows one edition at a time: each a folder by the catalog's own
// disc-folder fold, where a song repeats across them; the best the output
// chosen plays by default, a pick repainting the page in place; its rows,
// headings, count line, controls, stat line and Delete the edition's; and the
// bridge's player is sent the edition's paths, never the album's id.

// SONGS are the three-edition album's songs.
const SONGS = ["Open Field", "Low Tide", "Paper Moon", "Iron Gate", "Slow River", "Glass House", "Red Kite",
  "North Light", "Salt Road", "Quiet Hour", "Bright Wire", "Long Shadow", "Last Train"];
const nn = (n) => String(n).padStart(2, "0");
// edDsd, edHi and edCd are that album's folders' rows: DSF files at DSD64
// tagged with their tracks and no disc, FLAC 192/24 tagged disc 1, and a CD
// rip tagged disc 1, of which the album holds four songs, its track 1 not one.
const edDsd = (n, o = {}) => ({ path: `Lib/DSD/Album/${nn(n)} ${SONGS[n - 1]}.dsf`, title: SONGS[n - 1], track: n, codec: "DSF", isDsd: true,
  rateHz: 2822400, duration: 240, sizeBytes: 120000000, play: { kind: "none", contentType: "audio/x-dsf" }, ...o });
const edHi = (n, o = {}) => ({ path: `Lib/Hi/Album [24-192]/${nn(n)} ${SONGS[n - 1]}.flac`, title: SONGS[n - 1], track: n, disc: 1, codec: "FLAC",
  rateHz: 192000, bits: 24, duration: 240, sizeBytes: 90000000, play: { kind: "universal", contentType: "audio/flac" }, ...o });
const edCd = (n, o = {}) => ({ path: `Lib/CD/Album [2004]/${nn(n)} ${SONGS[n - 1]}.flac`, title: SONGS[n - 1], track: n, disc: 1, codec: "FLAC",
  rateHz: 44100, bits: 16, duration: 240, sizeBytes: 25000000, play: { kind: "universal", contentType: "audio/flac" }, ...o });
const CD_SONGS = [2, 5, 8, 11];

// threeEditions is the album's 30 rows in the server's order (resolved disc,
// then track, then path), o.dsd, o.hi and o.cd laid over each folder's rows.
function threeEditions(o = {}) {
  const rows = [];
  for (let n = 1; n <= 13; n++) {
    if (CD_SONGS.includes(n)) rows.push(edCd(n, o.cd));
    rows.push(edDsd(n, o.dsd), edHi(n, o.hi));
  }
  return rows;
}

// WAYS are the bridge's player's fields for that album: DSD64 natively, the
// FLAC rows as PCM.
const WAYS = { dsd: { bridge: { way: "native" } }, hi: { bridge: { way: "pcm" } }, cd: { bridge: { way: "pcm" } } };

// editionPage renders the shipped views.js's album page over tracks for the
// generation gen gives, as libraryRows does, the view on the page's body so
// the focus can be followed; its fetch answers the album's detail (album its
// own numbers), the settings (allowDelete) and the trash (trash's answer for
// the paths sent), and logs every request it answers (log).
async function editionPage(tracks, { id = "e1", album = { year: 2004 }, gen = () => 1, allowDelete = false, trash = null, base = dirURL } = {}) {
  albums.set(id, tracks);
  const log = [];
  globalThis.fetch = async (url, init = {}) => {
    const path = String(url).split("?")[0];
    const e = { method: init.method || "GET", path, body: init.body ? JSON.parse(init.body) : null };
    log.push(e);
    const m = /^\/api\/player\/albums\/(.+)$/.exec(path);
    let body = {};
    if (m) body = { album: { id: m[1], title: "Album", albumArtist: "Artist", artistId: "", ...album }, tracks: albums.get(decodeURIComponent(m[1])) || [], variants: null, release: null };
    else if (path === "/api/settings") body = { allowDelete };
    else if (path === "/api/library/trash" && trash) body = await trash(e.body.paths);
    return { ok: true, status: 200, json: async () => JSON.parse(JSON.stringify(body)) };
  };
  document.title = "Player";
  const views = await import(new URL("views.js", base));
  const view = document.createElement("main");
  document.body.appendChild(view);
  const render = () => views.renderAlbum(view, { id, gen, setToolbar: () => {}, setCrumb: () => {}, trail: [] });
  await render();
  await settle();
  return { view, log, render, views };
}

// editions is an album page's edition picker: its group, its options, their
// words and their names, and the one pressed.
const editions = (view) => {
  const group = findAll(view, (n) => n.classList.contains("edition-picker"))[0] || null;
  const options = group ? findAll(group, (n) => n.tagName === "BUTTON") : [];
  return { group, options, words: options.map((b) => b.textContent), names: options.map((b) => b.getAttribute("aria-label")),
    pressed: options.find((b) => b.getAttribute("aria-pressed") === "true") || null };
};

// listing is an album page's track list as it reads: each disc heading and
// each row's title, in order.
const listing = (view) => findAll(view, (n) => n.classList.contains("track-disc") || n.classList.contains("track-title")).map((n) => n.textContent);

// statOf is an album page's stat line: its words and its format chip.
const statOf = (view) => {
  const p = findAll(view, (n) => n.classList.contains("detail-stats"))[0];
  return { line: p?.own || "", chip: (p && findAll(p, (n) => n.classList.contains("chip-quality"))[0]?.textContent) || "" };
};

// mores is the "⋯" of each row a page lists, and addFrom opens row i's menu
// (B2040) and presses its Add to the bridge's queue, answering how that item
// stood: disabled or not, and the words beside it that say why.
const mores = (view) => findAll(view, (n) => n.classList.contains("track-more"));
async function addFrom(view, i) {
  mores(view)[i]?.click();
  const menu = findAll(document.body, (n) => n.tagName === "DIALOG" && n.open)[0] || null;
  const add = menu && findAll(menu, (n) => n.tagName === "BUTTON" && n.textContent === "Add to the bridge's queue")[0];
  const stood = { disabled: add?.disabled, why: document.getElementById(add?.getAttribute("aria-describedby"))?.textContent || "" };
  add?.click();
  await settle();
  menu?.close();
  await settle();
  return stood;
}
const PATH_TOO_LONG = "Its path is longer than the 4,096 bytes the bridge's player takes";

// deletes is every Delete button an album page holds, and deleteOf its first.
const deletes = (view) => findAll(view, (n) => n.tagName === "BUTTON" && n.classList.contains("danger"));
const deleteOf = (view) => deletes(view)[0] || null;

// deleteState is an album page's Delete buttons as they read, a disabled one so marked.
const deleteState = (view) => deletes(view).map((b) => `${b.textContent}${b.disabled ? " (disabled)" : ""}`);

// trashAll answers a trash request with every path moved.
const trashAll = (into) => async (paths) => { into.push(paths); return { ok: paths.length, failed: 0, outcomes: paths.map((path) => ({ path, status: "trashed" })) }; };

// trashPosts is the body of every trash request an album page's log holds.
const trashPosts = (log) => log.filter((e) => e.method === "POST" && e.path === "/api/library/trash").map((e) => e.body);

// TRASH_KEEPS is the sentence every Delete's confirmation says of the trash.
const TRASH_KEEPS = "They stay recoverable from the Library page until the trash is emptied.";

S.TestAnAlbumOfOneEditionDrawsAsItDid = async () => {
  await pageRig();
  const asked = [];
  let taken = false;
  globalThis.confirm = (m) => { asked.push(m); return taken; };
  const solo = [1, 2, 3].map((n) => flac(n, { path: `Solo/Album/0${n}.flac`, disc: 1, track: n }));
  const sets = [1, 2].flatMap((d) => [1, 2, 3].map((n) => flac(n, { path: `Set/Album CD${d}/0${n}.flac`, title: `S${n}`, disc: d, track: n })));
  // Untagged folders whose first files share the number the scanner takes
  // from a file's name, and a title that reads as another's only past its
  // leading number: no song repeats.
  const pair = [flac(1, { path: "Pair/First/01. Overture.flac", title: "01. Overture", track: 1 }),
    flac(1, { path: "Pair/Second/01. Finale.flac", title: "01. Finale", track: 1 }),
    flac(7, { path: "Pair/Second/07 Seconds.flac", title: "7 Seconds", track: 7 }),
    flac(8, { path: "Pair/First/08.flac", title: "Seconds", track: 8 })];
  const cases = [
    ["one folder tagged disc 1", solo, { trackCount: 3, discCount: 1, duration: 600, sizeBytes: 30000000, rateHz: 44100, bits: 16, quality: "cdQuality" },
      ["Disc 1", "T1", "T2", "T3"], "", "2004 · 3 tracks · 10 min · 29 MB", "CD · 44.1/16"],
    ["a FLAC row beside two DSD rows", [flac(1), dsd(2), dsd(3)], { trackCount: 3, duration: 600 },
      ["T1", "D2", "D3"], "2 of 3 can't play in a browser. Download them from their menus instead.", "2004 · 3 tracks · 10 min", ""],
    ["sibling folders tagged discs 1 and 2, the same titles in each", sets, { trackCount: 6, discCount: 2, duration: 1200 },
      ["Disc 1", "S1", "S2", "S3", "Disc 2", "S1", "S2", "S3"], "", "2004 · 2 discs · 6 tracks · 20 min", ""],
    ["untagged folders, no song of which repeats", pair, { trackCount: 4, duration: 800 },
      ["01. Overture", "01. Finale", "7 Seconds", "Seconds"], "", "2004 · 4 tracks · 13 min", ""],
  ];
  for (const [i, [name, tracks, album, list, why, line, fmt]] of cases.entries()) {
    const { view, log } = await editionPage(tracks, { id: `one-${i}`, album: { year: 2004, ...album }, allowDelete: true, trash: trashAll([]) });
    const p = albumParts(view);
    const s = statOf(view);
    check(`${name}: no picker, every row listed`, !editions(view).group && findAll(view, (n) => n.classList.contains("track-title")).length === tracks.length,
      [!!editions(view).group, listing(view)]);
    check(`${name}: its headings as before`, JSON.stringify(listing(view)) === JSON.stringify(list), listing(view));
    check(`${name}: its count line and controls as before`, (p.line?.textContent || "") === why && !p.play?.disabled && !p.shuffle?.disabled && !p.add?.disabled,
      [p.line?.textContent, p.play?.disabled, p.shuffle?.disabled, p.add?.disabled]);
    check(`${name}: its stat line as before`, s.line === line && s.chip === fmt, s);
    if (i === 0) {
      deleteOf(view)?.click();
      await settle();
      check("its Delete asks in the words it always did", asked.length === 1 &&
        asked[0] === "Move 3 files from \"Album\" to the trash?\n\nThey stay recoverable from the Library page until the trash is emptied.", asked);
      check("called off, it sends nothing", trashPosts(log).length === 0, trashPosts(log));
      taken = true;
      deleteOf(view)?.click();
      await settle();
      check("taken, it asks the same words again", asked.length === 2 && asked[1] === asked[0], asked);
      check("taken, it sends the album's files once, in its order",
        JSON.stringify(trashPosts(log)) === JSON.stringify([{ paths: solo.map((t) => t.path) }]), trashPosts(log));
    }
  }
  store.set(OUTPUT_KEY, "bridge");
  const b = await pageRig();
  b.s.on("POST", ROUTES.replace, async (e) => answer(recOf(e, { kind: "replace", sent: 3, of: 3 }), playing({ revision: 4 })));
  b.s.on("POST", ROUTES.append, async (e) => answer(recOf(e, { kind: "append", sent: 3, of: 3 }), playing({ revision: 5 })));
  for (const [i, [name, tracks, album]] of cases.entries()) {
    const id = `one-bridge-${i}`;
    const { view } = await editionPage(tracks.map((t) => ({ ...t, bridge: { way: t.isDsd ? "native" : "pcm" } })), { id, album: { year: 2004, ...album } });
    const p = albumParts(view);
    p.play?.click();
    await settle();
    p.add?.click();
    await settle();
    const rep = b.s.posts(ROUTES.replace).at(-1)?.body;
    const app = b.s.posts(ROUTES.append).at(-1)?.body;
    check(`${name}: on the bridge's player, Play and Add to queue send the album by its id`,
      rep?.album === id && !("tracks" in rep) && app?.album === id && !("tracks" in app), [rep, app]);
  }
};

S.TestAnAlbumsEditionsAreItsFoldersOneShownAtATime = async () => {
  await pageRig();
  const rows = await libraryRows(threeEditions(), { id: "three-rows", shown: 13 });
  const e = editions(rows.view);
  check("three options in the format order, each its format and count", JSON.stringify(e.words) === JSON.stringify(["DSD64 · 13", "FLAC 192/24 · 13", "FLAC 44.1/16 · 4"]), e.words);
  const word = findAll(rows.view, (n) => n.getAttribute?.("id") === e.group?.getAttribute("aria-labelledby"))[0];
  check("each named with its tracks, the group named by the word it shows",
    JSON.stringify(e.names) === JSON.stringify(["DSD64, 13 tracks", "FLAC 192/24, 13 tracks", "FLAC 44.1/16, 4 tracks"]) && e.group?.getAttribute("role") === "group" &&
    word?.textContent === "Edition" && e.group.contains(word), [e.names, e.group?.getAttribute("role"), word?.textContent]);
  check("FLAC 192/24 shown, pressed alone", e.pressed?.textContent === "FLAC 192/24 · 13" && e.options.filter((b) => b.getAttribute("aria-pressed") === "true").length === 1,
    e.options.map((b) => b.getAttribute("aria-pressed")));
  const { view } = await editionPage(threeEditions(), { id: "three" });
  check("its rows alone, in order, under its heading, no row above it", JSON.stringify(listing(view)) === JSON.stringify(["Disc 1", ...SONGS]), listing(view));
  check("its stat line: the album's year, its tracks, duration and size, its format", JSON.stringify(statOf(view)) === JSON.stringify({ line: "2004 · 13 tracks · 52 min · 1.1 GB", chip: "FLAC 192/24" }), statOf(view));
  editions(view).options[0]?.click();
  check("DSD64 picked: its rows alone, untagged and in no disc folder, so no heading", JSON.stringify(listing(view)) === JSON.stringify(SONGS), listing(view));
  check("its stat line", JSON.stringify(statOf(view)) === JSON.stringify({ line: "2004 · 13 tracks · 52 min · 1.5 GB", chip: "DSD64" }), statOf(view));
  editions(view).options[2]?.click();
  check("FLAC 44.1/16 picked: its four rows under their heading", JSON.stringify(listing(view)) === JSON.stringify(["Disc 1", ...CD_SONGS.map((n) => SONGS[n - 1])]), listing(view));
  check("its stat line", JSON.stringify(statOf(view)) === JSON.stringify({ line: "2004 · 4 tracks · 16 min · 95 MB", chip: "FLAC 44.1/16" }), statOf(view));
};

S.TestADiscFolderBelongsToItsEdition = async () => {
  await pageRig();
  const song = (d, n) => `${d === 1 ? "A" : "B"}${n}`;
  const folded = (d, n) => flac(n, { path: `Box/Album/CD${d}/0${n}.flac`, title: song(d, n), track: n });
  const tagged = (d, n) => flac(n, { path: `Box/Remaster/${d}-0${n}.flac`, title: song(d, n), track: n, disc: d });
  const { view } = await editionPage([1, 2].flatMap((d) => [1, 2, 3].flatMap((n) => [folded(d, n), tagged(d, n)])), { id: "folds" });
  const e = editions(view);
  check("two editions, the disc folders one of them", JSON.stringify(e.words) === JSON.stringify(["FLAC 44.1/16 · 6 · Album", "FLAC 44.1/16 · 6 · Remaster"]), e.words);
  const both = ["Disc 1", "A1", "A2", "A3", "Disc 2", "B1", "B2", "B3"];
  check("the folders' edition shown, headed Disc 1 and Disc 2 by its folders", e.pressed === e.options[0] && JSON.stringify(listing(view)) === JSON.stringify(both), listing(view));
  e.options[1]?.click();
  check("the tagged edition by its tags", JSON.stringify(listing(view)) === JSON.stringify(both), listing(view));
  // The table TestTheConsoleFoldsDiscFoldersAsTheCatalogDoes holds the
  // catalog to: each path beside a twin of its song under another folder, and
  // a row in the folder above its own. A folded path's edition is that folder
  // above, headed by its disc; one that stays is its own, with no heading.
  const fs = await import("node:fs");
  const table = JSON.parse(fs.readFileSync(new URL("disc-folder-fold-cases.json", import.meta.url), "utf8"));
  for (const [i, c] of table.entries()) {
    const parts = c.path.split("/");
    const folds = c.album !== parts[parts.length - 2];
    const tracks = [flac(1, { path: c.path, title: "Same Song" }), flac(1, { path: `Twin/${c.path}`, title: "SAME song!" })];
    if (parts.length > 2) tracks.push(flac(9, { path: `${parts.slice(0, -2).join("/")}/09.flac`, title: "Other" }));
    const page = await editionPage(tracks, { id: `fold-${i}` });
    const opts = editions(page.view).options;
    let mine = null;
    for (const o of opts) {
      o.click();
      if (listing(page.view).includes("Same Song")) {
        mine = listing(page.view);
        break;
      }
    }
    const want = folds
      ? (x) => x[0] === `Disc ${c.disc}` && x[1] === "Same Song" && x.includes("Other")
      : (x) => JSON.stringify(x) === JSON.stringify(["Same Song"]);
    check(`${c.path}: ${folds ? `in the edition of ${c.album}, disc ${c.disc}` : `an edition of its own, ${c.album}`}`,
      opts.length === (folds || parts.length < 3 ? 2 : 3) && !!mine && want(mine), [opts.map((o) => o.textContent), mine]);
  }
};

S.TestAnEditionHeadsAnUntaggedRowByItsDisc = async () => {
  await pageRig();
  // One edition: an untagged row first, a tagged one, and untagged rows in a
  // disc folder.
  const one = [flac(1, { path: "Mixed/Album/01.flac", title: "U1", track: 1 }), flac(2, { path: "Mixed/Album/02.flac", title: "U2", track: 2, disc: 1 }),
    flac(1, { path: "Mixed/Album/CD2/01.flac", title: "W1", track: 1 }), flac(2, { path: "Mixed/Album/CD2/02.flac", title: "W2", track: 2 })];
  let { view } = await editionPage(one, { id: "heads-one" });
  check("one edition: no row above Disc 1, the disc folder's untagged rows under Disc 2",
    !editions(view).group && JSON.stringify(listing(view)) === JSON.stringify(["Disc 1", "U1", "U2", "Disc 2", "W1", "W2"]), listing(view));
  // Two editions of the same songs, the first an untagged row beside a tagged one.
  const two = [flac(1, { path: "Two/A/01.flac", title: "S1", track: 1 }), flac(1, { path: "Two/B/01.flac", title: "S1", track: 1, disc: 1 }),
    flac(2, { path: "Two/A/02.flac", title: "S2", track: 2, disc: 1 }), flac(2, { path: "Two/B/02.flac", title: "S2", track: 2, disc: 1 })];
  ({ view } = await editionPage(two, { id: "heads-two" }));
  const e = editions(view);
  const lists = [];
  for (const o of e.options) {
    o.click();
    lists.push(listing(view));
  }
  check("in editions: each headed from its first row, its untagged row under Disc 1",
    e.options.length === 2 && lists.every((l) => JSON.stringify(l) === JSON.stringify(["Disc 1", "S1", "S2"])), [e.words, lists]);
};

S.TestTheDefaultEditionIsTheBestTheOutputPlays = async () => {
  await pageRig();
  let n = 0;
  const shown = async (tracks) => editions((await editionPage(tracks, { id: `best-${n++}` })).view).pressed?.textContent || "";
  const copy = (bits, rate) => ({ play: { kind: "none", contentType: "audio/x-dsf", variantId: "pcm-1", variantContentType: "audio/flac", variantBits: bits, variantRateHz: rate } });
  let got = await shown(threeEditions());
  check("this browser: FLAC 192/24 over 44.1/16 and over DSD it plays no copy of", got === "FLAC 192/24 · 13", got);
  got = await shown([1, 2, 3].flatMap((k) => [edDsd(k, copy(24, 176400)), edHi(k)]));
  check("this browser: FLAC 192/24 over a DSD edition with fresh copies", got === "FLAC 192/24 · 3", got);
  got = await shown([1, 2, 3].flatMap((k) => [edCd(k), edDsd(k, copy(24, 176400))]));
  check("this browser: its own file before a copy, a CD rip over DSD's 176.4/24 copies", got === "FLAC 44.1/16 · 3", got);
  const part = [1, 2, 3, 4].map((k) => edHi(k, { path: `Lib/Part/Album/${nn(k)}.flac`, rateHz: 96000 }));
  got = await shown([...part, ...[1, 2, 3, 4, 5, 6, 7, 8, 9].map((k) => edCd(k, { path: `Lib/Full/Album/${nn(k)}.flac` }))]);
  check("this browser: quality before completeness, a 4-track 96/24 edition over a 9-track CD rip", got === "FLAC 96/24 · 4", got);
  got = await shown([1, 2].flatMap((k) => [edDsd(k), edDsd(k, { path: `Lib/DSD128/Album/${nn(k)}.dsf`, rateHz: 5644800 })]));
  check("this browser: DSD editions it plays none of, by the format order", got === "DSD128 · 2", got);
  got = await shown([1, 2].flatMap((k) => [edDsd(k, copy(24, 88200)), edDsd(k, { path: `Lib/DSD128/Album/${nn(k)}.dsf`, rateHz: 5644800, ...copy(16, 176400) })]));
  check("this browser: copies by their depth before their rate, 88.2/24 over 176.4/16", got === "DSD64 · 2", got);
  got = await shown([1, 2, 3, 4].flatMap((k) => [edHi(k, { path: `Lib/P/Album/${nn(k)}.flac`, ...(k > 1 ? { rateHz: 44100, bits: 16 } : {}) }),
    edHi(k, { path: `Lib/Q/Album/${nn(k)}.flac`, rateHz: 96000 })]));
  check("this browser: the key most rows share, never the best row, an edition all 96/24 over one of 44.1/16 with a 192/24 row", got === "FLAC 96/24 · 4", got);
  store.set(OUTPUT_KEY, "bridge");
  await pageRig();
  const way = (w) => threeEditions({ ...WAYS, dsd: { bridge: w === "none" ? { way: w, reason: "dsd_rate_not_played" } : { way: w } } });
  got = await shown(way("native"));
  check("the bridge's player, DSD64 native: DSD64", got === "DSD64 · 13", got);
  got = await shown(way("dop"));
  check("the bridge's player, DSD64 by DoP: DSD64, above PCM", got === "DSD64 · 13", got);
  got = await shown(way("converted"));
  check("the bridge's player, DSD converted: FLAC 192/24, PCM above converted", got === "FLAC 192/24 · 13", got);
  got = await shown(way("none"));
  check("the bridge's player, a DSD rate it does not take: FLAC 192/24", got === "FLAC 192/24 · 13", got);
  got = await shown(threeEditions());
  check("the bridge's player, no row it has said anything of: the format order", got === "DSD64 · 13", got);
  got = await shown([1, 2].flatMap((k) => [edDsd(k), edCd(k, { path: `Lib/CD/Album/${nn(k)}.flac`, bridge: { way: "pcm" } })]));
  check("the bridge's player: a CD rip it plays over DSD64 it has said nothing of", got === "FLAC 44.1/16 · 2", got);
  got = await shown([1, 2].flatMap((k) => [edDsd(k, { bridge: { way: "dop" } }), edDsd(k, { path: `Lib/Native/Album/${nn(k)}.dsf`, bridge: { way: "native" } })]));
  check("the bridge's player: native over DoP, the same DSD64 each", got === "DSD64 · 2 · Native/Album", got);
  store.delete(OUTPUT_KEY);
  await pageRig();
  const row = (dir, k, o = {}) => flac(k, { path: `${dir}/0${k}.flac`, title: `S${k}`, track: k, ...o });
  const none = { play: { kind: "none", contentType: "audio/x-ape" } };
  got = await shown([row("T/A", 1, none), row("T/B", 1), row("T/A", 2), row("T/B", 2)]);
  check("ties: more rows playing first", got === "FLAC 44.1/16 · 2 · B", got);
  got = await shown([row("U/A", 1), row("U/B", 1), row("U/A", 2), row("U/B", 2), row("U/B", 3, none)]);
  check("ties: then more rows", got === "FLAC 44.1/16 · 3", got);
  got = await shown([row("V/A/B", 1), row("V/Longer Name", 1)]);
  check("ties: then the fewer folders", got === "FLAC 44.1/16 · 1 · Longer Name", got);
  got = await shown([row("W/Aaaa", 1), row("W/Zz", 1)]);
  check("ties: then the shorter path", got === "FLAC 44.1/16 · 1 · Zz", got);
  got = await shown([row("X/Bb", 1), row("X/Aa", 1)]);
  check("ties: then the path that sorts first", got === "FLAC 44.1/16 · 1 · Aa", got);
  got = await shown([row("Y/é", 1), row("Y/zz", 1)]);
  check("ties: lengths and order in UTF-8's bytes, as the catalog's are: zz before é", got === "FLAC 44.1/16 · 1 · zz", got);
  const routed = (k, o = {}) => flac(k, { path: `Upstream/Album/0${k}.flac`, title: `R${k}`, track: k, routed: true, sourceId: "uuid:up", rateHz: 48000, bits: 24, ...o });
  const local = (k) => flac(k, { path: `Local/Album/0${k}.flac`, title: `R${k}`, track: k, rateHz: 192000, bits: 16 });
  got = await shown([routed(1), local(1), routed(2), local(2)]);
  check("a routed 48/24 edition over a local 192/16 one: depth first, a routed row no lower", got === "FLAC 48/24 · 2", got);
  got = await shown([routed(1, { bits: 0 }), local(1), routed(2, { bits: 0 }), local(2)]);
  check("the routed depth not known: the local 192/16 one", got === "FLAC 192/16 · 2", got);
};

S.TestAnOutputChangeChoosesTheEditionAgain = async () => {
  const r = await pageRig();
  r.s.on("POST", ROUTES.switchOut, async (e) => answer(recOf(e, { kind: "switch-out", silence: 4 }), pub({ revision: 4, silent: true })));
  const { view, views } = await editionPage(threeEditions(WAYS), { id: "out" });
  let redrawn = null;
  const draw = () => { redrawn = views.renderAlbum(view, { id: "out", gen: () => 1, setToolbar: () => {}, setCrumb: () => {}, trail: [] }); };
  // As boot.js wires it: a change of the output and a view's rerender each
  // redraw the route.
  listen(r.out, { win: window, doc: document, onOutput: draw });
  window.addEventListener("player:rerender", draw);
  const pressed = () => editions(view).pressed?.textContent || "";
  const to = async (which) => {
    await r.out.pick(which);
    await settle();
    await redrawn;
    await settle();
  };
  check("this browser: FLAC 192/24", pressed() === "FLAC 192/24 · 13", pressed());
  await to("bridge");
  check("the bridge's player: DSD64", r.out.view().output === "bridge" && pressed() === "DSD64 · 13", [r.out.view().output, pressed()]);
  await to("browser");
  check("this browser again: FLAC 192/24", r.out.view().output === "browser" && pressed() === "FLAC 192/24 · 13", [r.out.view().output, pressed()]);
  editions(view).options[2]?.click();
  window.dispatchEvent(new CustomEvent("player:rerender"));
  await redrawn;
  await settle();
  check("a pick on this browser stands through a redraw", pressed() === "FLAC 44.1/16 · 4", pressed());
  await to("bridge");
  await to("browser");
  check("and gives way to a change of output: this browser's default again", r.out.view().output === "browser" && pressed() === "FLAC 192/24 · 13", [r.out.view().output, pressed()]);
};

S.TestPlayShuffleAndAddTakeTheEditionShown = async () => {
  const r = await pageRig({ gate: true, latest: pub({ revision: 3, silent: true }) });
  r.s.on("POST", ROUTES.switchOut, async (e) => answer(recOf(e, { kind: "switch-out", silence: 4 }), pub({ revision: 4, silent: true })));
  const tracks = threeEditions();
  const pathsOf = (dir, from = tracks) => from.filter((t) => t.path.startsWith(dir)).map((t) => t.path);
  const hi = pathsOf("Lib/Hi/");
  const q = () => r.audio.snapshot().queue.map((t) => t.path);
  let { view } = await editionPage(tracks, { id: "acts" });
  let p = albumParts(view);
  p.play?.click();
  await settle();
  check("this browser: Play's queue the edition shown, in order, from its first", JSON.stringify(q()) === JSON.stringify(hi) && r.audio.snapshot().index === 0, q());
  p.shuffle?.click();
  await settle();
  check("Shuffle's the same rows, shuffled", JSON.stringify([...q()].sort()) === JSON.stringify([...hi].sort()) && r.audio.snapshot().shuffle === true, [q(), r.audio.snapshot().shuffle]);
  r.audio.setShuffle(false);
  p.add?.click();
  await settle();
  check("Add to queue appends them", q().length === 26 && JSON.stringify(q().slice(13)) === JSON.stringify(hi), q());
  findAll(view, (n) => n.classList.contains("track-title"))[4]?.click();
  await settle();
  check("a row's own Play plays the edition from that row", JSON.stringify(q()) === JSON.stringify(hi) && r.audio.snapshot().index === 4, [q(), r.audio.snapshot().index]);
  store.set(OUTPUT_KEY, "bridge");
  const b = await pageRig();
  b.s.on("POST", ROUTES.replace, async (e) => answer(recOf(e, { kind: "replace", sent: 13, of: 13 }), playing({ revision: 4 })));
  b.s.on("POST", ROUTES.append, async (e) => answer(recOf(e, { kind: "append", sent: 13, of: 13 }), playing({ revision: 5 })));
  // The catalog counts the album's 30 rows, as it does: an album in editions
  // goes as the edition's paths all the same.
  const bt = threeEditions(WAYS);
  ({ view } = await editionPage(bt, { id: "acts-bridge", album: { year: 2004, trackCount: 30 } }));
  p = albumParts(view);
  p.play?.click();
  await settle();
  p.add?.click();
  await settle();
  const dsdPaths = pathsOf("Lib/DSD/", bt);
  const rep = b.s.posts(ROUTES.replace)[0]?.body;
  const app = b.s.posts(ROUTES.append)[0]?.body;
  const only = (body, keys) => !!body && Object.keys(body).every((k) => keys.includes(k));
  check("the bridge's player: Play replaces the queue with the edition's paths, in order, from its first, no album",
    !!rep && JSON.stringify(rep.tracks) === JSON.stringify(dsdPaths) && rep.start === 0 && rep.play === true && only(rep, ["op", "at", "tracks", "start", "play"]), rep);
  check("its Add to queue appends them, no album", !!app && JSON.stringify(app.tracks) === JSON.stringify(dsdPaths) && only(app, ["op", "at", "tracks"]), app);
};

S.TestAnEditionThatPlaysNothingHereSaysWhy = async () => {
  const r = await pageRig({ gate: true, latest: pub({ revision: 3, silent: true }) });
  r.s.on("POST", ROUTES.switchOut, async (e) => answer(recOf(e, { kind: "switch-out", silence: 4 }), pub({ revision: 4, silent: true })));
  const { view } = await editionPage(threeEditions(WAYS), { id: "why" });
  editions(view).options[0]?.click();
  let p = albumParts(view);
  check("the DSD edition shown in this browser: Play, Shuffle and Add to queue disabled",
    editions(view).pressed?.textContent === "DSD64 · 13" && p.play?.disabled && p.shuffle?.disabled && p.add?.disabled,
    [editions(view).pressed?.textContent, p.play?.disabled, p.shuffle?.disabled, p.add?.disabled]);
  check("each named by the count line, which says 13 of 13 and offers the bridge's player",
    p.line?.textContent === "13 of 13 can't play in a browser. The bridge's player plays them: choose it under Output, which says whether it can be chosen now. Download them from their menus instead." &&
    [p.play, p.shuffle, p.add].every((x) => x?.getAttribute("aria-describedby") === p.line.getAttribute("id")), [p.line?.textContent, p.play?.getAttribute("aria-describedby")]);
  p.play?.click();
  p.shuffle?.click();
  p.add?.click();
  await settle();
  check("a disabled Play sends no barrier and starts nothing", r.s.posts(ROUTES.switchOut).length === 0 && r.el.plays.length === 0, [r.s.posts(ROUTES.switchOut).length, r.el.plays]);
  editions(view).options[1]?.click();
  p = albumParts(view);
  check("FLAC 192/24 picked: all three live, no count line", !p.play?.disabled && !p.shuffle?.disabled && !p.add?.disabled && !p.line,
    [p.play?.disabled, p.shuffle?.disabled, p.add?.disabled, p.line?.textContent]);
  p.play?.click();
  await settle();
  check("its Play asks the barrier once and plays", r.s.posts(ROUTES.switchOut).length === 1 && r.el.plays.length === 1, [r.s.posts(ROUTES.switchOut).length, r.el.plays]);
};

S.TestAnEditionKeepsThePagesFailedSources = async () => {
  const r = await pageRig({ gate: true, latest: pub({ revision: 3, silent: true }) });
  r.s.on("POST", ROUTES.switchOut, async (e) => answer(recOf(e, { kind: "switch-out", silence: 4 }), pub({ revision: 4, silent: true })));
  const t = longTimers();
  const F = await import(new URL("format.js", dirURL));
  const copy = { kind: "none", contentType: "audio/x-dsf", variantId: "pcm-1", variantContentType: "audio/flac" };
  const tracks = [flac(1, { path: "Keep/Rip/01.flac", title: "Song" }), dsd(1, { path: "Keep/DSD/01.dsf", title: "Song", play: copy })];
  const page = await editionPage(tracks, { id: "keep" });
  const view = page.view;
  // The byte probe of the source that fails: the bridge served it.
  const read = globalThis.fetch;
  globalThis.fetch = (url, init) => /^\/api\/player\/albums\//.test(String(url)) ? read(url, init) : Promise.resolve({ ok: true, status: 206, json: async () => ({}) });
  let redraws = 0;
  let redrawn = null;
  // As boot.js wires it (cut at three, so a storm of them ends the case).
  window.addEventListener("player:rerender", () => {
    redraws += 1;
    if (redraws <= 3) redrawn = page.render();
  });
  const pressed = () => editions(view).pressed?.textContent || "";
  albumParts(view).play?.click();
  await settle();
  check("the FLAC edition shown and its row played", pressed() === "FLAC 44.1/16 · 1" && r.el.plays.length === 1, [pressed(), r.el.plays]);
  r.el.fail(4);
  await settle();
  await redrawn;
  await settle();
  const p = albumParts(view);
  check("its decode confirmed failed: one redraw, the same edition, its row unplayable, the count line saying so, its controls disabled",
    redraws === 1 && pressed() === "FLAC 44.1/16 · 1" && rowChips(view)[0] === "Not playable in a browser" &&
    p.line?.textContent === "1 of 1 can't play in a browser. Download it from its menu instead." && p.play?.disabled && p.shuffle?.disabled && p.add?.disabled,
    [redraws, pressed(), rowChips(view), p.line?.textContent, p.play?.disabled]);
  const failures = F.failures();
  editions(view).options[0]?.click();
  editions(view).options[1]?.click();
  check("picks redraw nothing and leave the sources it failed as they were",
    redraws === 1 && F.failures() === failures && !F.playFor(tracks[0], "browser").playable && pressed() === "FLAC 44.1/16 · 1" && rowChips(view)[0] === "Not playable in a browser",
    [redraws, F.failures(), failures, pressed(), rowChips(view)]);
  window.dispatchEvent(new Event("pagehide"));
  const stored = JSON.parse(store.get("bridge-player-queue") || "null");
  check("the stored queue keeps each row's play as the catalog sent it", stored?.queue?.[0]?.play?.kind === "universal", stored?.queue?.[0]?.play);
  t.fire(1200);
  await settle();
  // The edition picked since: its copy played, then confirmed undecodable,
  // redraws the page once more, that edition still shown.
  editions(view).options.find((b) => b.textContent.startsWith("DSD64"))?.click();
  albumParts(view).play?.click();
  await settle();
  check("an edition picked since: its copy plays", pressed() === "DSD64 · 1" && /variant=pcm-1/.test(r.el.src), [pressed(), r.el.src]);
  r.el.fail(4);
  await settle();
  await redrawn;
  await settle();
  check("its copy confirmed undecodable: one redraw more, that edition shown, its row unplayable",
    redraws === 2 && pressed() === "DSD64 · 1" && albumParts(view).play?.disabled === true, [redraws, pressed(), albumParts(view).play?.disabled]);
  t.fire(1200);
  await settle();
};

S.TestAPickRepaintsThePageInPlace = async () => {
  await pageRig();
  let g = 1;
  const page = await editionPage(threeEditions(), { id: "in-place", gen: () => g });
  const view = page.view;
  let rerenders = 0;
  window.addEventListener("player:rerender", () => { rerenders += 1; });
  const asked = page.log.length;
  const e = editions(view);
  const cd = e.options[2];
  cd?.focus();
  cd?.click();
  await settle();
  const after = editions(view);
  check("a pick asks nothing of the bridge and redraws nothing", page.log.length === asked && rerenders === 0, [page.log.slice(asked), rerenders]);
  check("aria-pressed moves to it, the options where they were, the focus on it",
    !!cd && after.pressed === cd && after.options.length === 3 && after.options.every((b, i) => b === e.options[i]) && document.activeElement === cd && cd.isConnected,
    [after.pressed?.textContent, after.options.length, document.activeElement === cd, cd?.isConnected]);
  let p = albumParts(view);
  check("the list, the stat line and the controls follow it",
    JSON.stringify(listing(view)) === JSON.stringify(["Disc 1", ...CD_SONGS.map((n) => SONGS[n - 1])]) && statOf(view).line === "2004 · 4 tracks · 16 min · 95 MB" &&
    statOf(view).chip === "FLAC 44.1/16" && !p.play?.disabled && !p.line, [listing(view), statOf(view), p.play?.disabled]);
  e.options[0]?.click();
  p = albumParts(view);
  check("and so does the count line, for an edition this browser plays none of", p.line?.textContent === "13 of 13 can't play in a browser. Download them from their menus instead." && p.play?.disabled === true,
    [p.line?.textContent, p.play?.disabled]);
  // The route has moved on: a pick on the page it left paints nothing.
  g = 2;
  e.options[1]?.click();
  check("a pick the route has gone past paints nothing", editions(view).pressed === e.options[0] && JSON.stringify(listing(view)) === JSON.stringify(SONGS) && page.log.length === asked,
    [editions(view).pressed?.textContent, listing(view).length]);
  // An edition spanning two sources repaints at once too, its source filter
  // and all: the names are read once a render, so a pick waits for nothing.
  const mixed = await editionPage([flac(1, { path: "Lib/Mix/01.flac", title: "M1" }), flac(1, { path: "Lib/Solo/01.flac", title: "M1" }),
    flac(2, { path: "Lib/Mix/02.flac", title: "M2", routed: true, sourceId: "uuid:up" }), flac(2, { path: "Lib/Solo/02.flac", title: "M2" })], { id: "in-place-mixed" });
  const m = editions(mixed.view);
  m.options[1]?.click();
  m.options[0]?.click();
  check("an edition spanning two sources repaints at once, its source filter included, the names read once",
    m.options[0]?.textContent === "FLAC 44.1/16 · 2 · Mix" && !!findAll(mixed.view, (x) => x.classList.contains("source-filter"))[0] &&
    JSON.stringify(listing(mixed.view)) === JSON.stringify(["M1", "M2"]) && mixed.log.filter((x) => x.path === "/api/player/sources").length === 1,
    [m.words, listing(mixed.view), mixed.log.map((x) => x.path)]);
};

// The album's head is its own (CON025): its class beside the one the artist's
// and a collection's heads share, its stat line, editions and controls each a
// box of its own; its editions one enclosure of buttons; and a pick builds the
// edition's row of controls anew, Play first, its reason beside it, the
// album's one Delete moved into that row.
S.TestTheAlbumsHeadIsItsOwnAndAPickMovesItsDeleteIntoItsRow = async () => {
  await pageRig();
  const { view } = await editionPage(threeEditions(), { id: "head", allowDelete: true });
  const head = findAll(view, (n) => n.classList.contains("detail"))[0] || null;
  const box = (cls) => (head ? findAll(head, (n) => n.classList.contains(cls)) : []);
  check("the album's head carries a class of its own beside the shared one", !!head && head.classList.contains("detail-album"), head?.className);
  const e = editions(view);
  const row = () => findAll(view, (n) => n.classList.contains("detail-actions"))[0] || null;
  const stat = findAll(view, (n) => n.classList.contains("detail-stats"))[0] || null;
  check("its stat line, its editions and its controls each in a box of its own",
    box("album-stats").length === 1 && box("album-stats")[0].contains(stat) && box("album-editions").length === 1 && !!e.group && box("album-editions")[0].contains(e.group) &&
    box("album-parts").length === 1 && box("album-parts")[0].contains(row()), [box("album-stats").length, box("album-editions").length, box("album-parts").length]);
  const enclosure = e.group ? findAll(e.group, (n) => n.classList.contains("edition-options")) : [];
  const word = e.group ? findAll(e.group, (n) => n.classList.contains("edition-word"))[0] : null;
  check("its editions one enclosure inside their group, the group's word outside it, each edition a button of its own",
    enclosure.length === 1 && e.options.length === 3 && e.options.every((b) => b.parentNode === enclosure[0] && b.attrs.type === "button" && !!b.getAttribute("aria-label")) &&
    !!word && !enclosure[0].contains(word), [enclosure.length, e.options.map((b) => b.parentNode?.className)]);
  const labels = (n) => (n ? n.children.map((b) => b.textContent) : []);
  const first = row();
  const del = deleteOf(view);
  const mine = first?.children.slice(3) || [];
  check("Play first, the primary, then Shuffle, Add to queue, the album's heart, its Add to playlist… and its Delete, in one row",
    JSON.stringify(labels(first)) === JSON.stringify(["Play", "Shuffle", "Add to queue", "♡", "Add to playlist…", "Delete…"]) && first?.children[0].classList.contains("btn-primary") && !!del && first.contains(del),
    labels(first));
  e.options[0]?.click();
  const next = row();
  const p = albumParts(view);
  check("a pick builds the edition's row anew and moves the album's one heart, Add to playlist… and Delete into it",
    !!next && next !== first && JSON.stringify(labels(next)) === JSON.stringify(["Play", "Shuffle", "Add to queue", "♡", "Add to playlist…", "Delete…"]) && deletes(view).length === 1 &&
    deleteOf(view) === del && mine.length === 3 && next.children.slice(3).every((b, i) => b === mine[i]), [labels(next), deletes(view).length]);
  check("the edition's Play, Shuffle and Add to queue and their reason change together, each naming the count line, the line and the row in their box",
    [p.play, p.shuffle, p.add].every((b) => b?.disabled === true && b.getAttribute("aria-describedby") === "album-why") && p.line?.getAttribute("id") === "album-why" &&
    box("album-parts")[0]?.children[0] === p.line && box("album-parts")[0]?.children[1] === next, [p.play?.disabled, p.line?.textContent, box("album-parts")[0]?.children.length]);
  const solo = await editionPage([flac(1), flac(2)], { id: "head-solo" });
  check("an album of one edition keeps its editions' box empty, no picker drawn", !editions(solo.view).group &&
    findAll(solo.view, (n) => n.classList.contains("album-editions"))[0]?.children.length === 0, !!editions(solo.view).group);
};

S.TestAReloadShowsTheDefaultEdition = async () => {
  await pageRig();
  const tracks = threeEditions();
  const page = await editionPage(tracks, { id: "reload" });
  editions(page.view).options[2]?.click();
  await page.render();
  await settle();
  check("the pick stands through a redraw of the page", editions(page.view).pressed?.textContent === "FLAC 44.1/16 · 4", editions(page.view).pressed?.textContent);
  const st = pub({ revision: 5, silent: true });
  const d = await reloaded(() => {}, st);
  let again = await editionPage(tracks, { id: "reload", base: d.base });
  check("a reload opens the default", editions(again.view).pressed?.textContent === "FLAC 192/24 · 13", editions(again.view).pressed?.textContent);
  store.clear();
  const link = await reloaded(() => {}, st);
  again = await editionPage(tracks, { id: "reload", base: link.base });
  check("a link opened afresh opens the default", editions(again.view).pressed?.textContent === "FLAC 192/24 · 13", editions(again.view).pressed?.textContent);
};

S.TestAnSACDImageIsAnEditionOfItsOwn = async () => {
  // The bridge's player plays the image natively and the files as PCM, so the
  // image's edition is the one an album page opens on, no pick made.
  store.set(OUTPUT_KEY, "bridge");
  await pageRig();
  const asked = [];
  globalThis.confirm = (m) => { asked.push(m); return true; };
  const trashed = [];
  const image = (k) => ({ path: `Lib/SACD/Album.iso/st/${nn(k)}.dff`, title: SONGS[k - 1], track: k, codec: "DSD", isDsd: true, rateHz: 2822400,
    duration: 240, sizeBytes: 3000000000, play: { kind: "none", contentType: "audio/x-dff" }, bridge: { way: "native" } });
  const tracks = [1, 2, 3].flatMap((k) => [image(k), edHi(k, { bridge: { way: "pcm" } })]);
  const { view } = await editionPage(tracks, { id: "sacd", allowDelete: true, trash: trashAll(trashed) });
  const e = editions(view);
  check("an SACD image's tracks are an edition beside the files', the one shown first on the bridge's player", JSON.stringify(e.words) === JSON.stringify(["DSD64 · 3", "FLAC 192/24 · 3"]) &&
    editions(view).pressed?.textContent === "DSD64 · 3", [e.words, editions(view).pressed?.textContent]);
  check("its size counted once, never a track at a time", statOf(view).line === "2004 · 3 tracks · 12 min · 2.8 GB", statOf(view));
  check("with the image shown from the first, the album's one Delete is there, for its files", JSON.stringify(deleteState(view)) === '["Delete…"]', deleteState(view));
  deleteOf(view)?.click();
  await settle();
  check("it moves the files alone, never the image's tracks, which are no files: its confirmation names the files' edition, and the image's as left alone and why",
    asked[0] === "Move 3 files from \"Album\" to the trash?\n\nWhichever edition is shown, these files are moved:\nFLAC 192/24, 3 tracks: 3 files\n\n" +
      `${TRASH_KEEPS}\n\nLeft alone:\nDSD64, 3 tracks: an SACD image, whose tracks are not files`, asked);
  check("its request names the files alone, in the album's order", JSON.stringify(trashed) === JSON.stringify([tracks.filter((t) => !t.isDsd).map((t) => t.path)]), trashed);
  // Two rips of one image, each folder the image's stereo area, as the
  // catalog's fold takes it.
  const rip = (dir, k) => ({ ...image(k), path: `Lib/${dir}/Album.iso/st/${nn(k)}.dff` });
  const twins = await editionPage([1, 2].flatMap((k) => [rip("RipA", k), rip("RipB", k)]), { id: "sacd-twins" });
  check("two rips of one image read alike: each named by the shortest end of its path that tells it apart",
    JSON.stringify(editions(twins.view).words) === JSON.stringify(["DSD64 · 2 · RipA/Album.iso/st", "DSD64 · 2 · RipB/Album.iso/st"]), editions(twins.view).words);
};

S.TestAnEditionPastTheBridgesBoundsIsRefusedInWords = async () => {
  store.set(OUTPUT_KEY, "bridge");
  const b = await pageRig();
  b.s.on("POST", ROUTES.replace, async (e) => answer(recOf(e, { kind: "replace", sent: 1, of: 1 }), playing({ revision: 4 })));
  const words = "This edition is more than the bridge's player takes in one request (20,000 tracks of 4,096 bytes a path, 8 MiB in all): " +
    "choose this browser under Output to play it, or add the tracks you want from their rows.";
  let n = 0;
  // shown is the page of tracks with the edition whose words end so shown.
  const shown = async (tracks, end) => {
    const { view } = await editionPage(tracks, { id: `bound-${n++}` });
    editions(view).options.find((o) => o.textContent.endsWith(end))?.click();
    return view;
  };
  const refused = (view) => {
    const p = albumParts(view);
    const why = findAll(view, (x) => x.getAttribute?.("id") === "album-scope")[0];
    return p.play?.disabled === true && p.add?.disabled === true && why?.textContent === words &&
      [p.play, p.add].every((x) => x?.getAttribute("aria-describedby") === "album-scope");
  };
  const pcm = (path, title, o = {}) => flac(1, { path, title, bridge: { way: "pcm" }, ...o });
  // A path of so many bytes, two a letter past its folder's.
  const wide = (bytes) => {
    const fill = bytes - "Wide/Long/".length - ".flac".length;
    return `Wide/Long/${"é".repeat(Math.floor(fill / 2))}${fill % 2 ? "x" : ""}.flac`;
  };
  let view = await shown([pcm(wide(4096), "Wide"), pcm("Wide/Short/01.flac", "Wide")], "Long");
  albumParts(view).play?.click();
  await settle();
  const sent = b.s.posts(ROUTES.replace).at(-1)?.body;
  check("a path of 4,096 bytes: Play live, the edition sent as its path", !refused(view) && JSON.stringify(sent?.tracks) === JSON.stringify([wide(4096)]),
    [albumParts(view).play?.disabled, sent?.tracks?.[0]?.length]);
  view = await shown([pcm(wide(4097), "Wide"), pcm("Wide/Short/01.flac", "Wide")], "Long");
  const posts = b.s.posts(ROUTES.replace).length;
  albumParts(view).play?.click();
  albumParts(view).add?.click();
  await settle();
  check("one of 4,097 bytes, fewer letters than that: Play and Add to queue disabled, named by the words that say why and what to do",
    refused(view) && b.s.posts(ROUTES.replace).length === posts && b.s.posts(ROUTES.append).length === 0, [albumParts(view).play?.disabled, b.s.posts(ROUTES.replace).length - posts]);
  // The body: paths of 4,000 bytes, so many that the list and a KiB for the
  // rest of the request fill 8 MiB, and one more.
  const big = (dir, k) => {
    const head = `Big/${dir}/${String(k).padStart(5, "0")} `;
    return head + "x".repeat(4000 - head.length - ".flac".length) + ".flac";
  };
  const body = (count) => [pcm(big("Short", 1), "B1"), ...Array.from({ length: count }, (_, i) => pcm(big("Long", i + 1), `B${i + 1}`))];
  view = await shown(body(2095), " · 2095");
  check("2,095 such paths: Play live", !refused(view) && albumParts(view).play?.disabled === false, albumParts(view).play?.disabled);
  view = await shown(body(2096), " · 2096");
  check("2,096: refused in its words", refused(view), albumParts(view).play?.disabled);
  // The count: 20,000 short paths, and one more.
  const many = (count) => [pcm("Many/Short/1.flac", "M1"), ...Array.from({ length: count }, (_, i) => pcm(`Many/Long/${i + 1}.flac`, `M${i + 1}`))];
  view = await shown(many(20000), " · 20000");
  check("20,000 tracks: Play live", !refused(view) && albumParts(view).play?.disabled === false, albumParts(view).play?.disabled);
  view = await shown(many(20001), " · 20001");
  check("20,001: refused in its words", refused(view), albumParts(view).play?.disabled);
};

S.TestAnOutputChangeAwayFromTheAlbumShowsTheDefault = async () => {
  const r = await pageRig();
  r.s.on("POST", ROUTES.switchOut, async (e) => answer(recOf(e, { kind: "switch-out", silence: 4 }), pub({ revision: 4, silent: true })));
  const page = await editionPage(threeEditions(WAYS), { id: "away" });
  const pressed = () => editions(page.view).pressed?.textContent || "";
  editions(page.view).options[2]?.click();
  check("this browser, the CD rip picked", pressed() === "FLAC 44.1/16 · 4", pressed());
  // The album left for another page: nothing draws it while the output goes
  // to the bridge's player and back.
  await r.out.pick("bridge");
  await settle();
  await r.out.pick("browser");
  await settle();
  await page.render();
  await settle();
  check("an output change made away from the album shows its default when it opens again",
    r.out.view().output === "browser" && pressed() === "FLAC 192/24 · 13", [r.out.view().output, pressed()]);
  editions(page.view).options[2]?.click();
  await page.render();
  await settle();
  check("with no change of output, a pick stands through leaving and coming back", pressed() === "FLAC 44.1/16 · 4", pressed());
};

S.TestAnEditionsRowsAreHeldToTheBridgesBounds = async () => {
  store.set(OUTPUT_KEY, "bridge");
  const b = await pageRig();
  b.s.on("POST", ROUTES.replace, async (e) => answer(recOf(e, { kind: "replace", sent: 1, of: 1 }), playing({ revision: 4 })));
  b.s.on("POST", ROUTES.append, async (e) => answer(recOf(e, { kind: "append", sent: 1, of: 1 }), playing({ revision: 5 })));
  const pcm = (path, title, o = {}) => flac(1, { path, title, bridge: { way: "pcm" }, ...o });
  const titles = (view) => findAll(view, (n) => n.classList.contains("track-title"));
  const replaced = () => b.s.posts(ROUTES.replace);
  const appended = () => b.s.posts(ROUTES.append);
  // An edition of 20,001 rows, its first three on an upstream, beside an
  // edition of one row of the same song.
  const up = { routed: true, sourceId: "uuid:up" };
  const long = Array.from({ length: 20001 }, (_, i) => pcm(`Many/Long/${i + 1}.flac`, `M${i + 1}`, i < 3 ? up : {}));
  let { view } = await editionPage([pcm("Many/Short/1.flac", "M1"), ...long], { id: "rows-many" });
  titles(view)[5]?.click();
  await settle();
  check("an edition of 20,001 tracks: a title's tap sends nothing, the title named by the words that say why",
    editions(view).pressed?.textContent === "FLAC 44.1/16 · 20001" && replaced().length === 0 &&
    titles(view)[5]?.getAttribute("aria-disabled") === "true" && titles(view)[5]?.getAttribute("aria-describedby") === "album-scope",
    [editions(view).pressed?.textContent, replaced().length, titles(view)[5]?.getAttribute("aria-describedby")]);
  await addFrom(view, 5);
  check("a row's menu adds that row's path alone", JSON.stringify(appended().at(-1)?.body?.tracks) === JSON.stringify([long[5].path]), appended().at(-1)?.body);
  // Narrowed by its source filter to the three on the upstream, the list fits.
  findAll(view, (n) => n.classList.contains("source-filter-btn"))[1]?.click();
  titles(view)[1]?.click();
  await settle();
  const rep = replaced().at(-1)?.body;
  check("filtered to the three on an upstream: a title's tap sends those three, in order, from the one tapped",
    !!rep && JSON.stringify(rep.tracks) === JSON.stringify(long.slice(0, 3).map((t) => t.path)) && rep.start === 1 && rep.play === true, rep);
  // A path of 4,097 bytes, two a letter past its folder's, beside a short one.
  const fill = 4097 - "Wide/Long/".length - ".flac".length;
  const wide = `Wide/Long/${"é".repeat(Math.floor(fill / 2))}${fill % 2 ? "x" : ""}.flac`;
  ({ view } = await editionPage([pcm("Wide/Short/01.flac", "Wide"), pcm(wide, "Wide"), pcm("Wide/Long/02.flac", "Two")], { id: "rows-wide" }));
  editions(view).options.find((o) => o.textContent.endsWith(" · 2"))?.click();
  const sent = appended().length;
  const [wideAdd, twoAdd] = [await addFrom(view, 0), await addFrom(view, 1)];
  check("a path of 4,097 bytes: its row's menu can't add it and says why in words, the other row's adding its path",
    wideAdd.disabled === true && wideAdd.why === PATH_TOO_LONG && twoAdd.disabled === false && twoAdd.why === "" &&
    appended().length === sent + 1 && JSON.stringify(appended().at(-1)?.body?.tracks) === JSON.stringify(["Wide/Long/02.flac"]), [wideAdd, twoAdd, appended().length - sent]);
  // Past the bounds, and played by the bridge's player not at all.
  const none = { bridge: { way: "none", reason: "dsd_rate_not_played" } };
  ({ view } = await editionPage([pcm("Both/Short/1.flac", "B1"), ...Array.from({ length: 20001 }, (_, i) => flac(1, { path: `Both/Long/${i + 1}.flac`, title: `B${i + 1}`, ...none }))],
    { id: "rows-both" }));
  editions(view).options.find((o) => o.textContent.endsWith(" · 20001"))?.click();
  const p = albumParts(view);
  check("past the bounds and playing nothing there: Play and Add to queue name both, the count line and the bounds' words",
    !!p.line && [p.play, p.add].every((x) => x?.disabled === true && x.getAttribute("aria-describedby") === `${p.line.getAttribute("id")} album-scope`),
    [p.play?.getAttribute("aria-describedby"), p.line?.textContent]);
  // A playlist, another page drawn by the same rows, sends its list as it did.
  const list = Array.from({ length: 20001 }, (_, i) => pcm(`List/${i + 1}.flac`, `L${i + 1}`));
  globalThis.fetch = async () => ({ ok: true, status: 200, json: async () => ({ collection: { id: "p1", name: "List", count: list.length }, tracks: list }) });
  const views = await import(new URL("views.js", dirURL));
  const pv = document.createElement("main");
  document.body.appendChild(pv);
  await views.renderPlaylistDetail(pv, { id: "p1", gen: () => 1, setToolbar: () => {}, setCrumb: () => {}, trail: [] });
  const asked = replaced().length;
  titles(pv)[2]?.click();
  await settle();
  const own = replaced().at(-1)?.body;
  check("a playlist's title, on its own page, sends the list it was drawn in, as before",
    replaced().length === asked + 1 && own?.tracks?.length === 20001 && own.start === 2, [replaced().length - asked, own?.tracks?.length, own?.start]);
};

S.TestAnAlbumsDeleteMovesEveryEditionsFiles = async () => {
  await pageRig();
  const asked = [];
  globalThis.confirm = (m) => { asked.push(m); return true; };
  // words is a confirmation's paragraphs, each as it reads.
  const words = (...parts) => parts.join("\n\n");
  const held = gate();
  const sent = [];
  const tracks = threeEditions();
  const page = await editionPage(tracks, { id: "delete-all", allowDelete: true, trash: async (paths) => {
    sent.push(paths);
    await held.p;
    return { ok: paths.length, failed: 0, outcomes: paths.map((path) => ({ path, status: "trashed" })) };
  } });
  const view = page.view;
  deleteOf(view)?.click();
  await settle();
  check("three editions: Delete's confirmation names the album, its 30 files and each edition with the files it moves of it, whichever is shown",
    asked[0] === words("Move 30 files from \"Album\" to the trash?",
      "Whichever edition is shown, these files are moved:\nDSD64, 13 tracks: 13 files\nFLAC 192/24, 13 tracks: 13 files\nFLAC 44.1/16, 4 tracks: 4 files", TRASH_KEEPS), asked);
  check("its request names every file of every edition, in the album's order",
    sent.length === 1 && JSON.stringify(sent[0]) === JSON.stringify(tracks.map((t) => t.path)), [sent.length, sent[0]?.length]);
  editions(view).options[2]?.click();
  deleteOf(view)?.click();
  await settle();
  check("an edition picked while its answer is held: the one Delete reads Deleting…, disabled, a press sending nothing",
    editions(view).pressed?.textContent === "FLAC 44.1/16 · 4" && JSON.stringify(deleteState(view)) === '["Deleting… (disabled)"]' && sent.length === 1,
    [editions(view).pressed?.textContent, deleteState(view), sent.length]);
  held.open();
  await settle();
  check("its answer is said on the Delete the page shows: one request, the settings read once",
    deleteOf(view)?.textContent === "30 moved to trash" && deleteOf(view)?.disabled === true && sent.length === 1 &&
    page.log.filter((e) => e.path === "/api/settings").length === 1, [deleteOf(view)?.textContent, sent.length, page.log.map((e) => e.path)]);
  check("and the page stays as it was, every edition drawn", JSON.stringify(editions(view).words) === JSON.stringify(["DSD64 · 13", "FLAC 192/24 · 13", "FLAC 44.1/16 · 4"]),
    editions(view).words);
  // Local files beside an edition on an upstream and an SACD image's.
  const img = (k) => ({ path: `Lib/SACD/Album.iso/st/${nn(k)}.dff`, title: SONGS[k - 1], track: k, codec: "DSD", isDsd: true, rateHz: 2822400,
    duration: 240, sizeBytes: 3000000000, play: { kind: "none", contentType: "audio/x-dff" } });
  const up = (k) => edCd(k, { path: `Upstream/Album/${nn(k)}.flac`, routed: true, sourceId: "uuid:up" });
  const local = [1, 2, 3].flatMap((k) => [edHi(k), edCd(k)]);
  asked.length = 0;
  sent.length = 0;
  const mixed = await editionPage([...local, ...[1, 2, 3].map(up), ...[1, 2, 3].map(img)], { id: "delete-mixed", allowDelete: true, trash: trashAll(sent) });
  deleteOf(mixed.view)?.click();
  await settle();
  check("local files, an edition on an upstream and an SACD image's: Delete names the 2 editions it moves, each it leaves alone and why, and the upstream's tracks",
    asked[0] === words("Move 6 files from \"Album\" to the trash?",
      "Whichever edition is shown, these files are moved:\nFLAC 192/24, 3 tracks: 3 files\nFLAC 44.1/16, 3 tracks, Album [2004]: 3 files", TRASH_KEEPS,
      "Left alone:\nDSD64, 3 tracks: an SACD image, whose tracks are not files\nFLAC 44.1/16, 3 tracks, Album: on an upstream server",
      "3 tracks on an upstream server are left alone."), asked);
  check("its request names the local files alone, in the album's order", sent.length === 1 && JSON.stringify(sent[0]) === JSON.stringify(local.map((t) => t.path)), sent);
  asked.length = 0;
  sent.length = 0;
  const two = await editionPage([1, 2, 3].flatMap((k) => [edCd(k), up(k)]), { id: "delete-two", allowDelete: true, trash: trashAll(sent) });
  deleteOf(two.view)?.click();
  await settle();
  check("one edition's files beside an edition on an upstream: that edition named, the upstream's as left alone, and its upstream line",
    asked[0] === words("Move 3 files from \"Album\" to the trash?", "Whichever edition is shown, these files are moved:\nFLAC 44.1/16, 3 tracks, Album [2004]: 3 files", TRASH_KEEPS,
      "Left alone:\nFLAC 44.1/16, 3 tracks, Album: on an upstream server", "3 tracks on an upstream server are left alone."), asked);
  check("its request names that edition's files alone, in the album's order",
    sent.length === 1 && JSON.stringify(sent[0]) === JSON.stringify([1, 2, 3].map((k) => edCd(k).path)), sent);
  const none = await editionPage([1, 2, 3].flatMap((k) => [up(k), img(k)]), { id: "delete-none", allowDelete: true, trash: trashAll(sent) });
  check("no file the trash can move (an edition on an upstream and an SACD image's): no Delete, and no settings read for one",
    deleteOf(none.view) === null && none.log.filter((e) => e.path === "/api/settings").length === 0, [deleteOf(none.view)?.textContent, none.log.map((e) => e.path)]);
};

S.TestAnAlbumsDeleteNamesEachEditionItMoves = async () => {
  await pageRig();
  const asked = [];
  globalThis.confirm = (m) => { asked.push(m); return true; };
  const words = (...parts) => parts.join("\n\n");
  // pressed is a page's Delete pressed, and what it sent once settled.
  const pressed = async (page) => {
    asked.length = 0;
    deleteOf(page.view)?.click();
    await settle();
    return trashPosts(page.log);
  };
  // One edition's local row beside its routed one, and an edition alike but
  // for its folder: each named in full, the mixed one by both its rows.
  const mix = [flac(1, { path: "Lib/Mix/01.flac", title: "M1" }), flac(1, { path: "Lib/Solo/01.flac", title: "M1" }),
    flac(2, { path: "Lib/Mix/02.flac", title: "M2", routed: true, sourceId: "uuid:up" }), flac(2, { path: "Lib/Solo/02.flac", title: "M2" })];
  const m = await editionPage(mix, { id: "names-mix", allowDelete: true, trash: trashAll([]) });
  check("two editions alike but for their folders, named in full, the mixed one by both its rows",
    JSON.stringify(editions(m.view).names) === JSON.stringify(["FLAC 44.1/16, 2 tracks, Mix", "FLAC 44.1/16, 2 tracks, Solo"]), editions(m.view).names);
  let sent = await pressed(m);
  check("an edition's routed row is no file of it: the confirmation names it with its 1 file, and the upstream's track as left alone",
    asked[0] === words("Move 3 files from \"Album\" to the trash?",
      "Whichever edition is shown, these files are moved:\nFLAC 44.1/16, 2 tracks, Mix: 1 file\nFLAC 44.1/16, 2 tracks, Solo: 2 files", TRASH_KEEPS,
      "1 track on an upstream server is left alone."), asked);
  check("its request names the local files alone, in the album's order",
    JSON.stringify(sent) === JSON.stringify([{ paths: ["Lib/Mix/01.flac", "Lib/Solo/01.flac", "Lib/Solo/02.flac"] }]), sent);
  // An album of one edition, no song repeated, holding an SACD image's tracks
  // beside its files, and an upstream's track too.
  const img = (k) => ({ path: `Lib/SACD/Album.iso/st/${nn(k)}.dff`, title: SONGS[k - 1], track: k, codec: "DSD", isDsd: true, rateHz: 2822400,
    duration: 240, sizeBytes: 3000000000, play: { kind: "none", contentType: "audio/x-dff" } });
  const up = (k) => edCd(k, { path: `Upstream/Album/${nn(k)}.flac`, routed: true, sourceId: "uuid:up" });
  const one = await editionPage([edHi(1), edHi(2), img(3)], { id: "names-one-image", allowDelete: true, trash: trashAll([]) });
  sent = await pressed(one);
  check("an album of one edition keeps its words, and says its SACD image's track is left alone, being no file",
    !editions(one.view).group && asked[0] === words("Move 2 files from \"Album\" to the trash?", TRASH_KEEPS, "1 track of an SACD image is left alone: it is not a file."), asked);
  check("its request names its files alone, in the album's order", JSON.stringify(sent) === JSON.stringify([{ paths: [edHi(1).path, edHi(2).path] }]), sent);
  const both = await editionPage([edHi(1), up(2), img(3), img(4)], { id: "names-one-both", allowDelete: true, trash: trashAll([]) });
  sent = await pressed(both);
  check("with an upstream's track too: the upstream's sentence as it always was, then the image's",
    !editions(both.view).group && asked[0] === words("Move 1 file from \"Album\" to the trash?", TRASH_KEEPS, "1 track on an upstream server is left alone.",
      "2 tracks of an SACD image are left alone: they are not files."), asked);
  check("its request names its one file", JSON.stringify(sent) === JSON.stringify([{ paths: [edHi(1).path] }]), sent);
  // Two rips of the same songs, a DSD64 folder of four and a CD folder of
  // three: the bridge's player opens on the DSD rip, and the reader picks the
  // CD rip before pressing Delete.
  store.set(OUTPUT_KEY, "bridge");
  await pageRig();
  asked.length = 0;
  const rips = [1, 2, 3, 4].flatMap((n) => [edDsd(n, WAYS.dsd), ...(n < 4 ? [edCd(n, WAYS.cd)] : [])]);
  const r = await editionPage(rips, { id: "names-rips", allowDelete: true, trash: trashAll([]) });
  const e = editions(r.view);
  const opened = e.pressed;
  e.options[1]?.click();
  check("the CD rip picked before Delete is pressed: pressed, its rows alone shown, nothing asked yet",
    opened === e.options[0] && JSON.stringify(e.names) === JSON.stringify(["DSD64, 4 tracks", "FLAC 44.1/16, 3 tracks"]) && editions(r.view).pressed === e.options[1] &&
    JSON.stringify(listing(r.view)) === JSON.stringify(["Disc 1", ...SONGS.slice(0, 3)]) && asked.length === 0 && trashPosts(r.log).length === 0,
    [opened?.textContent, e.names, editions(r.view).pressed?.textContent, listing(r.view)]);
  sent = await pressed(r);
  check("the CD rip shown: Delete's confirmation names both rips, each with the files it moves, whichever edition is shown",
    asked[0] === words("Move 7 files from \"Album\" to the trash?", "Whichever edition is shown, these files are moved:\nDSD64, 4 tracks: 4 files\nFLAC 44.1/16, 3 tracks: 3 files",
      TRASH_KEEPS), asked);
  check("its request names both rips' files, in the album's order", JSON.stringify(sent) === JSON.stringify([{ paths: rips.map((t) => t.path) }]), sent);
};

S.TestAnAlbumsDeleteKeepsItsRequestThroughARedraw = async () => {
  const r = await pageRig();
  r.s.on("POST", ROUTES.switchOut, async (e) => answer(recOf(e, { kind: "switch-out", silence: 4 }), pub({ revision: 4, silent: true })));
  globalThis.confirm = () => true;
  let g = 1;
  const gen = () => g;
  let held = gate();
  const sent = [];
  const { view, views, log } = await editionPage(threeEditions(WAYS), { id: "redraw", gen, allowDelete: true, trash: async (paths) => {
    sent.push(paths);
    await held.p;
    return { ok: paths.length, failed: 0, outcomes: paths.map((path) => ({ path, status: "trashed" })) };
  } });
  // The settings a redraw reads: held where a case holds them, or deleting turned off.
  let hold = null;
  let off = false;
  const served = globalThis.fetch;
  globalThis.fetch = async (url, init) => {
    if (String(url) === "/api/settings") {
      if (hold) await hold.p;
      if (off) return { ok: true, status: 200, json: async () => ({ allowDelete: false }) };
    }
    return served(url, init);
  };
  // As boot.js wires it: a change of the output and a view's rerender each
  // redraw the route, at a generation of its own.
  let redrawn = null;
  const draw = () => { g += 1; redrawn = views.renderAlbum(view, { id: "redraw", gen, setToolbar: () => {}, setCrumb: () => {}, trail: [] }); };
  listen(r.out, { win: window, doc: document, onOutput: draw });
  window.addEventListener("player:rerender", draw);
  const rerender = async () => { window.dispatchEvent(new CustomEvent("player:rerender")); await redrawn; await settle(); };
  deleteOf(view)?.click();
  await settle();
  await r.out.pick("bridge");
  await settle();
  await redrawn;
  await settle();
  check("an output switch while its answer is held: one Delete, Deleting…, disabled",
    r.out.view().output === "bridge" && JSON.stringify(deleteState(view)) === '["Deleting… (disabled)"]' && sent.length === 1, [r.out.view().output, deleteState(view), sent.length]);
  held.open();
  await settle();
  check("its answer is said on the Delete the switch's redraw built", JSON.stringify(deleteState(view)) === '["30 moved to trash (disabled)"]', deleteState(view));
  await rerender();
  check("the redraw after it builds a fresh Delete", JSON.stringify(deleteState(view)) === '["Delete…"]', deleteState(view));
  // An answer while a redraw has read the album and waits for its settings.
  held = gate();
  deleteOf(view)?.click();
  await settle();
  hold = gate();
  await rerender();
  const waiting = deleteState(view);
  held.open();
  await settle();
  const answered = deleteState(view);
  hold.open();
  hold = null;
  await settle();
  check("an answer while the redraw waits for its settings: no Delete until they come, then the one Delete it builds says the answer, disabled",
    waiting.length === 0 && answered.length === 0 && JSON.stringify(deleteState(view)) === '["30 moved to trash (disabled)"]' && sent.length === 2,
    [waiting, answered, deleteState(view), sent.length]);
  // A redraw that offers no Delete: deleting turned off, or no file to move.
  held = gate();
  await rerender();
  deleteOf(view)?.click();
  await settle();
  off = true;
  await rerender();
  const turnedOff = deleteState(view);
  albums.set("redraw", [1, 2, 3].map((k) => edCd(k, { path: `Upstream/Album/${nn(k)}.flac`, routed: true, sourceId: "uuid:up" })));
  const reads = log.filter((e) => e.path === "/api/settings").length;
  await rerender();
  const nothing = deleteState(view);
  const read = log.filter((e) => e.path === "/api/settings").length - reads;
  held.open();
  await settle();
  check("a redraw while it is out where deleting is off, or with no file to move: no Delete, no settings read for none, and none once it is answered",
    turnedOff.length === 0 && nothing.length === 0 && read === 0 && deleteState(view).length === 0 && sent.length === 3,
    [turnedOff, nothing, read, deleteState(view), sent.length]);
  off = false;
  albums.set("redraw", threeEditions(WAYS));
  await rerender();
  check("the redraw after an answer no Delete took builds a fresh Delete", JSON.stringify(deleteState(view)) === '["Delete…"]', deleteState(view));
  // An answer while a redraw whose rows are not the ones asked waits for its settings.
  held = gate();
  deleteOf(view)?.click();
  await settle();
  hold = gate();
  albums.set("redraw", threeEditions(WAYS).filter((t) => !t.path.startsWith("Lib/CD/")));
  await rerender();
  held.open();
  await settle();
  hold.open();
  hold = null;
  await settle();
  check("an answer kept for a redraw whose files are not the ones asked: the Delete it builds is a fresh one",
    JSON.stringify(deleteState(view)) === '["Delete…"]' && sent.length === 4, [deleteState(view), sent.length]);
  // A fresh Delete over the three editions pressed, then a redraw over rows
  // while its request is out, its settings held while the answer lands where
  // waits says so: the fresh Delete, and the Delete shown once both are in.
  const across = async (rows, waits) => {
    albums.set("redraw", threeEditions(WAYS));
    await rerender();
    const fresh = JSON.stringify(deleteState(view));
    held = gate();
    deleteOf(view)?.click();
    await settle();
    if (waits) hold = gate();
    albums.set("redraw", rows);
    await rerender();
    held.open();
    await settle();
    hold?.open();
    hold = null;
    await settle();
    return [fresh, JSON.stringify(deleteState(view))];
  };
  const shows = (got, want) => got[0] === '["Delete…"]' && got[1] === want;
  const reversed = threeEditions(WAYS).reverse();
  const swapped = threeEditions(WAYS).map((t) => (t.path === edHi(13).path ? { ...t, path: "Lib/Hi/Album [24-192]/13 Last Train (2).flac" } : t));
  let got = await across(threeEditions(WAYS).filter((t) => !t.path.startsWith("Lib/CD/")), false);
  check("(c1) a redraw with other files while it is out: once the answer lands, its Delete reads Delete… and is live", shows(got, '["Delete…"]'), got);
  got = await across(reversed, true);
  check("(c2) the same files in reverse order, its settings held while the answer lands: the Delete it builds says the answer, disabled",
    shows(got, '["30 moved to trash (disabled)"]'), got);
  got = await across(reversed, false);
  check("(c3) the same files in reverse order while it is out: the answer is said on its Delete, disabled", shows(got, '["30 moved to trash (disabled)"]'), got);
  got = await across(swapped, false);
  check("(c4) as many files, one local path replaced, while it is out: once the answer lands, its Delete reads Delete… and is live", shows(got, '["Delete…"]'), got);
  got = await across(swapped, true);
  check("(c5) the same, its settings held while the answer lands: the Delete it builds reads Delete… and is live", shows(got, '["Delete…"]'), got);
};

S.TestAnAlbumsDeleteAnswerIsSaidOnTheDeleteShown = async () => {
  await pageRig();
  globalThis.confirm = () => true;
  const alerts = [];
  globalThis.alert = (m) => { alerts.push(String(m)); };
  let g = 1;
  const gen = () => g;
  const { view, views } = await editionPage(threeEditions(), { id: "said", gen, allowDelete: true });
  // The trash's answer to each request, held until its case lets it go: a
  // refusal, an answer whose every file failed, or every file moved.
  const sent = [];
  let next = null;
  const served = globalThis.fetch;
  globalThis.fetch = async (url, init = {}) => {
    if (String(url) !== "/api/library/trash") return served(url, init);
    const paths = JSON.parse(init.body).paths;
    sent.push(paths);
    const { held, how } = next;
    await held.p;
    if (how === "refuse") return { ok: false, status: 500, json: async () => ({ message: "The trash could not be written." }) };
    const failed = how === "fail";
    const body = { ok: failed ? 0 : paths.length, failed: failed ? paths.length : 0, outcomes: paths.map((path) => ({ path, status: failed ? "failed" : "trashed" })) };
    return { ok: true, status: 200, json: async () => body };
  };
  const redraw = async () => { g += 1; await views.renderAlbum(view, { id: "said", gen, setToolbar: () => {}, setCrumb: () => {}, trail: [] }); await settle(); };
  next = { held: gate(), how: "refuse" };
  deleteOf(view)?.click();
  await settle();
  await redraw();
  check("a request out through a redraw: the Delete it builds reads Deleting…, disabled", JSON.stringify(deleteState(view)) === '["Deleting… (disabled)"]', deleteState(view));
  next.held.open();
  await settle();
  check("the bridge refusing it: that Delete given back, Delete…, the refusal said once",
    JSON.stringify(deleteState(view)) === '["Delete…"]' && JSON.stringify(alerts) === '["The trash could not be written."]', [deleteState(view), alerts]);
  next = { held: gate(), how: "moved" };
  deleteOf(view)?.click();
  await settle();
  next.held.open();
  await settle();
  check("a press then sends one new request, its answer said on it", sent.length === 2 && JSON.stringify(deleteState(view)) === '["30 moved to trash (disabled)"]',
    [sent.length, deleteState(view)]);
  await redraw();
  next = { held: gate(), how: "fail" };
  deleteOf(view)?.click();
  await settle();
  await redraw();
  next.held.open();
  await settle();
  check("an answer whose every file failed: the redraw's Delete says so, disabled",
    JSON.stringify(deleteState(view)) === '["0 deleted, 30 failed (disabled)"]' && sent.length === 3, [deleteState(view), sent.length]);
};

S.TestEachAlbumsDeleteKeepsItsOwnRequest = async () => {
  // Every rejection nothing handles, counted by a listener the case takes
  // off as it ends, however it ends.
  const thrown = [];
  const count = (e) => thrown.push(String(e));
  process.on("unhandledRejection", count);
  try {
    await eachAlbumsOwnRequest(thrown);
  } finally {
    process.off("unhandledRejection", count);
  }
};

// eachAlbumsOwnRequest is TestEachAlbumsDeleteKeepsItsOwnRequest's body,
// thrown the rejections nothing handled while it runs.
const eachAlbumsOwnRequest = async (thrown) => {
  await pageRig();
  globalThis.confirm = () => true;
  const alerts = [];
  globalThis.alert = (m) => { alerts.push(String(m)); };
  let g = 1;
  const gen = () => g;
  albums.set("album-b", [1, 2, 3].flatMap((k) => [edHi(k, { path: `Lib/Other/Hi/${nn(k)}.flac` }), edCd(k, { path: `Lib/Other/CD/${nn(k)}.flac` })]));
  const { view, views } = await editionPage(threeEditions(), { id: "album-a", gen, allowDelete: true });
  // Each album's trash requests, held until the case lets each go, then
  // answered or refused.
  const sent = { a: 0, b: 0 };
  const holds = {};
  const served = globalThis.fetch;
  globalThis.fetch = async (url, init = {}) => {
    if (String(url) !== "/api/library/trash") return served(url, init);
    const paths = JSON.parse(init.body).paths;
    const which = paths[0].startsWith("Lib/Other/") ? "b" : "a";
    sent[which] += 1;
    const h = holds[which] = { ...gate(), refuse: false };
    await h.p;
    if (h.refuse) return { ok: false, status: 500, json: async () => ({ message: `${which}: the trash could not be written.` }) };
    const body = { ok: paths.length, failed: 0, outcomes: paths.map((path) => ({ path, status: "trashed" })) };
    return { ok: true, status: 200, json: async () => body };
  };
  // One view, as boot.js's route keeps it: an album, or another route, each
  // drawn at a generation of its own.
  const open = async (id) => { g += 1; await views.renderAlbum(view, { id, gen, setToolbar: () => {}, setCrumb: () => {}, trail: [] }); await settle(); };
  const away = async () => { g += 1; while (view.firstChild) view.removeChild(view.firstChild); view.appendChild(document.createElement("div")); await settle(); };
  deleteOf(view)?.click();
  await settle();
  await away();
  await open("album-a");
  check("away and back while its answer is held: the album's one Delete reads Deleting…, disabled",
    JSON.stringify(deleteState(view)) === '["Deleting… (disabled)"]', deleteState(view));
  await open("album-b");
  const fresh = deleteState(view);
  const first = deleteOf(view);
  first?.click();
  await settle();
  check("another album's Delete is its own: live, a press sending its request", JSON.stringify(fresh) === '["Delete…"]' && sent.b === 1, [fresh, sent]);
  await open("album-a");
  check("back on the first with both held: its Delete still Deleting…, disabled", JSON.stringify(deleteState(view)) === '["Deleting… (disabled)"]', deleteState(view));
  holds.b.open();
  await settle();
  const after = deleteState(view);
  await open("album-a");
  check("the other's answer while the first shows: the first's Delete stays Deleting…, through a redraw too, the other's old Delete untouched, nothing thrown",
    JSON.stringify(after) === '["Deleting… (disabled)"]' && JSON.stringify(deleteState(view)) === '["Deleting… (disabled)"]' &&
    first?.textContent === "Deleting…" && first?.disabled === true && thrown.length === 0, [after, deleteState(view), first?.textContent, thrown]);
  holds.a.open();
  await settle();
  check("the first's own answer is said on its Delete", JSON.stringify(deleteState(view)) === '["30 moved to trash (disabled)"]', deleteState(view));
  await open("album-b");
  const again = deleteState(view);
  deleteOf(view)?.click();
  await settle();
  check("the other again after its answer: a fresh Delete, a press sending one new request", JSON.stringify(again) === '["Delete…"]' && sent.b === 2, [again, sent]);
  const second = deleteOf(view);
  await open("album-a");
  holds.b.refuse = true;
  holds.b.open();
  await settle();
  check("its refusal while the first shows: said once, nothing else changed",
    JSON.stringify(alerts) === '["b: the trash could not be written."]' && JSON.stringify(deleteState(view)) === '["Delete…"]' &&
    second?.textContent === "Deleting…" && second?.disabled === true && thrown.length === 0, [alerts, deleteState(view), second?.textContent, thrown]);
};

S.TestAnAlbumTheCatalogCountsMoreOfGoesAsTheRowsItShows = async () => {
  store.set(OUTPUT_KEY, "bridge");
  const b = await pageRig();
  b.s.on("POST", ROUTES.replace, async (e) => answer(recOf(e, { kind: "replace", sent: 3, of: 3 }), playing({ revision: 4 })));
  b.s.on("POST", ROUTES.append, async (e) => answer(recOf(e, { kind: "append", sent: 3, of: 3 }), playing({ revision: 5 })));
  const rows = [1, 2, 3].map((k) => flac(k, { path: `Count/Album/0${k}.flac`, title: `C${k}`, track: k, bridge: { way: "pcm" } }));
  // sends is what Play and then Add to queue send for the album as the catalog counts it.
  const sends = async (id, trackCount) => {
    const { view } = await editionPage(rows, { id, album: { year: 2004, trackCount } });
    const p = albumParts(view);
    p.play?.click();
    await settle();
    p.add?.click();
    await settle();
    return [b.s.posts(ROUTES.replace).at(-1)?.body, b.s.posts(ROUTES.append).at(-1)?.body];
  };
  let [rep, app] = await sends("count-whole", 3);
  check("one edition the catalog counts as its rows: Play and Add to queue send the album by its id",
    rep?.album === "count-whole" && !("tracks" in rep) && app?.album === "count-whole" && !("tracks" in app), [rep, app]);
  [rep, app] = await sends("count-more", 5);
  const paths = rows.map((t) => t.path);
  check("one the catalog counts more of than it shows: Play sends the rows it shows, in order, from the first, no album",
    JSON.stringify(rep?.tracks) === JSON.stringify(paths) && rep.start === 0 && !("album" in rep), rep);
  check("and so does Add to queue", JSON.stringify(app?.tracks) === JSON.stringify(paths) && !("album" in app), app);
};

S.TestAnAlbumSentByItsIdHoldsItsRowsToTheBridgesBounds = async () => {
  store.set(OUTPUT_KEY, "bridge");
  const b = await pageRig();
  b.s.on("POST", ROUTES.replace, async (e) => answer(recOf(e, { kind: "replace", sent: 1, of: 1 }), playing({ revision: 4 })));
  b.s.on("POST", ROUTES.append, async (e) => answer(recOf(e, { kind: "append", sent: 1, of: 1 }), playing({ revision: 5 })));
  const pcm = (path, title, o = {}) => flac(1, { path, title, bridge: { way: "pcm" }, ...o });
  const titles = (view) => findAll(view, (n) => n.classList.contains("track-title"));
  const scope = (view) => findAll(view, (x) => x.getAttribute?.("id") === "album-scope")[0]?.textContent || "";
  const words = "A row's title here sends more than the bridge's player takes in one request (20,000 tracks of 4,096 bytes a path, " +
    "8 MiB in all): play the album with Play, or add the tracks you want from their rows.";
  // One edition of 20,001 rows, every one the catalog's.
  const many = Array.from({ length: 20001 }, (_, i) => pcm(`One/Album/${i + 1}.flac`, `N${i + 1}`));
  let { view } = await editionPage(many, { id: "id-many", album: { year: 2004, trackCount: many.length } });
  albumParts(view).play?.click();
  await settle();
  let rep = b.s.posts(ROUTES.replace).at(-1)?.body;
  check("one edition of 20,001 rows the catalog counts as its own: Play sends the album by its id", rep?.album === "id-many" && !("tracks" in rep), rep);
  const asked = b.s.posts(ROUTES.replace).length;
  titles(view)[7]?.click();
  await settle();
  check("its title's tap sends nothing, the title named by the words that say why",
    b.s.posts(ROUTES.replace).length === asked && titles(view)[7]?.getAttribute("aria-disabled") === "true" &&
    titles(view)[7]?.getAttribute("aria-describedby") === "album-scope", [b.s.posts(ROUTES.replace).length - asked, titles(view)[7]?.getAttribute("aria-describedby")]);
  check("the words say what a row cannot send and that Play takes the album, Play and Add to queue live",
    scope(view) === words && albumParts(view).play?.disabled === false && albumParts(view).add?.disabled === false, [scope(view), albumParts(view).play?.disabled]);
  await addFrom(view, 7);
  check("a row's menu adds its own path", JSON.stringify(b.s.posts(ROUTES.append).at(-1)?.body?.tracks) === JSON.stringify([many[7].path]), b.s.posts(ROUTES.append).at(-1)?.body);
  // One edition holding a path of 4,097 bytes, two a letter past its folder's.
  const fill = 4097 - "One/Wide/".length - ".flac".length;
  const wide = `One/Wide/${"é".repeat(Math.floor(fill / 2))}${fill % 2 ? "x" : ""}.flac`;
  ({ view } = await editionPage([pcm(wide, "W1"), pcm("One/Wide/02.flac", "W2")], { id: "id-wide", album: { year: 2004, trackCount: 2 } }));
  const before = b.s.posts(ROUTES.append).length;
  const [wa, wb] = [await addFrom(view, 0), await addFrom(view, 1)];
  check("one holding a path of 4,097 bytes: that row's menu can't add it and says why in words, the other row's adding its path",
    wa.disabled === true && wa.why === PATH_TOO_LONG && wb.disabled === false && wb.why === "" &&
    b.s.posts(ROUTES.append).length === before + 1 && JSON.stringify(b.s.posts(ROUTES.append).at(-1)?.body?.tracks) === JSON.stringify(["One/Wide/02.flac"]),
    [wa, wb, b.s.posts(ROUTES.append).length - before]);
  albumParts(view).play?.click();
  await settle();
  rep = b.s.posts(ROUTES.replace).at(-1)?.body;
  check("and its Play still sends the album by its id", rep?.album === "id-wide" && !("tracks" in rep), rep);
};

S.TestTheRailTakesEveryPointerDownForItsClick = async () => {
  const pg = page();
  const ui = await import(new URL("ui.js", dirURL));
  const jumps = [];
  const rail = ui.indexRail([{ key: "A", offset: 1, count: 3 }, { key: "M", offset: 14, count: 2 }, { key: "Z", offset: 28, count: 1 }], (b) => jumps.push(b.key));
  pg.body.appendChild(rail);
  const letter = (k) => rail.children.find((n) => n.textContent === k);
  const outside = document.createElement("div");
  pg.body.appendChild(outside);
  // An empty tap that makes no click; a touch that goes down outside the
  // rail; the click WebKit hands that touch's tap, on a live letter.
  letter("B").fire("pointerdown", { pointerType: "touch", pointerId: 7, isPrimary: true });
  outside.fire("pointerdown", { pointerType: "touch", pointerId: 8, isPrimary: true });
  letter("A").fire("click", { detail: 1 });
  check("an empty tap that made no click, then a click a touch outside the rail is handed: one jump", JSON.stringify(jumps) === '["A"]', jumps);
  // A touch held on an empty letter, a key's click on a live one, then the
  // touch's click handed to another live letter.
  letter("N").fire("pointerdown", { pointerType: "touch", pointerId: 9, isPrimary: true });
  letter("A").fire("click", { detail: 0 });
  letter("M").fire("click", { detail: 1 });
  check("a key's click beside a held touch jumps, and that touch's handed click does not", JSON.stringify(jumps) === '["A","A"]', jumps);
};

// ---- The jump rail's kinds and its scrub (B1021 PR 3b): ui.js alone ----

// railModel lays a rail's entries out in cols columns of w by h from
// (left, top), the rail's box around them, and makes elementFromPoint answer
// the entry under a point, the rail inside its box elsewhere, null outside it.
function railModel(rail, { cols = 1, w = 44, h = 10, left = 300, top = 100 } = {}) {
  const entries = rail.children.filter((n) => n.classList.contains("az-letter"));
  const box = (x, y, bw, bh) => ({ left: x, right: x + bw, top: y, bottom: y + bh, width: bw, height: bh, x, y });
  entries.forEach((n, i) => { n.rect = box(left + (i % cols) * w, top + Math.floor(i / cols) * h, w, h); });
  rail.rect = box(left, top, cols * w, Math.ceil(entries.length / cols) * h);
  const inside = (r, x, y) => x >= r.left && x < r.right && y >= r.top && y < r.bottom;
  document.elementFromPoint = (x, y) => entries.find((n) => inside(n.rect, x, y)) || (inside(rail.rect, x, y) ? rail : null);
  // at is a point inside an entry: across its width by fx, down its height by fy.
  return { entries, at: (n, fy = 0.5, fx = 0.5) => ({ clientX: n.rect.left + w * fx, clientY: n.rect.top + h * fy }) };
}
const labelsOf = (rail) => rail.children.filter((n) => n.classList.contains("az-letter")).map((n) => n.textContent);
const nameOf = (n) => n.getAttribute("aria-label") || n.textContent;
const sameJSON = (a, b) => JSON.stringify(a) === JSON.stringify(b);
// yearBuckets is the server's Year buckets over years, newest first, each
// two albums, and n albums under "?" after them.
function yearBuckets(years, n = 0) {
  const out = years.map((y, i) => ({ key: String(y), offset: 2 * i, count: 2 }));
  if (n) out.push({ key: "?", offset: 2 * years.length, count: n });
  return out;
}
// atDate runs fn with the clock at iso.
function atDate(iso, fn) {
  const Real = Date;
  const t = Real.parse(iso);
  globalThis.Date = class extends Real {
    constructor(...a) { super(...(a.length ? a : [t])); }
    static now() { return t; }
  };
  try { return fn(); } finally { globalThis.Date = Real; }
}

S.TestTheYearRailFollowsThePhonesBands = async () => {
  page();
  const ui = await import(new URL("ui.js", dirURL));
  const jumps = [];
  const rail = (years, n) => atDate("2026-11-26T12:00:00Z", () => ui.indexRail(yearBuckets(years, n), (b) => jumps.push(b.key), "years"));
  const sixteen = [2025, 2024, 2019, 2018, 2010, 2003, 1999, 1998, 1990, 1987, 1985, 1982, 1979, 1975, 1970, 1966];
  const r16 = rail(sixteen, 3);
  check("16 years make 16 bands, ? a band of its own, each a year's without the century",
    sameJSON(labelsOf(r16), ["’25", "’24", "’19", "’18", "’10", "’03", "’99", "’98", "’90", "’87", "’85", "’82", "’79", "’75", "’70", "’66", "?"]), labelsOf(r16));
  const band82 = r16.children.find((n) => n.textContent === "’82");
  const unknown = r16.children.find((n) => n.textContent === "?");
  check("the nav is the year index, a band says its year whole and counts it, ? says Year unknown",
    r16.getAttribute("aria-label") === "Jump to year" && nameOf(band82) === "1982" && band82.getAttribute("title") === "2 under 1982" && nameOf(unknown) === "Year unknown",
    [r16.getAttribute("aria-label"), nameOf(band82), band82.getAttribute("title"), nameOf(unknown)]);
  const r17 = rail([2025, 2024, 2019, 2018, 2010, 2003, 1999, 1998, 1990, 1987, 1985, 1983, 1982, 1979, 1975, 1970, 1966], 1);
  check("17 years make a band to each decade", sameJSON(labelsOf(r17), ["’20s", "’10s", "’00s", "’90s", "’80s", "’70s", "’60s", "?"]), labelsOf(r17));
  const eighties = r17.children.find((n) => n.textContent === "’80s");
  check("a decade's band says its decade and counts its years", nameOf(eighties) === "1980s" && eighties.getAttribute("title") === "8 under 1980s",
    [nameOf(eighties), eighties.getAttribute("title")]);
  check("every band is an equal share: none is sized by its count", r17.children.every((n) => Object.keys(n.style).every((k) => typeof n.style[k] === "function")),
    r17.children.map((n) => Object.keys(n.style).filter((k) => typeof n.style[k] !== "function")));
  const old = rail([2025, 2024, 1982, 1874]);
  check("an 1874 album puts the century on every label", sameJSON(labelsOf(old), ["2025", "2024", "1982", "1874"]), labelsOf(old));
  const oldDecades = rail([2025, 2024, 2019, 2018, 2010, 2003, 1999, 1998, 1990, 1987, 1985, 1983, 1982, 1979, 1975, 1970, 1874]);
  check("and on every decade's", sameJSON(labelsOf(oldDecades), ["2020s", "2010s", "2000s", "1990s", "1980s", "1970s", "1870s"]), labelsOf(oldDecades));
  // A key on a decade's band jumps to its first year, the newest as the list
  // sorts; a finger in it, to the year at its height there.
  eighties.fire("click", { detail: 0 });
  check("a key on a decade's band jumps to its first year", sameJSON(jumps, ["1987"]), jumps);
  const m = railModel(r17, { h: 40 });
  for (const [fy, want] of [[0.1, "1987"], [0.6, "1983"], [0.95, "1982"]]) {
    r17.fire("pointerdown", { target: eighties, pointerType: "touch", pointerId: 4, isPrimary: true, ...m.at(eighties, fy) });
    r17.fire("pointerup", { target: r17, pointerType: "touch", pointerId: 4, isPrimary: true, ...m.at(eighties, fy) });
  }
  check("a finger's height in a decade's band picks its year, top to bottom", sameJSON(jumps.slice(1), ["1987", "1983", "1982"]), jumps.slice(1));
  const callout = r17.querySelector(".az-callout");
  r17.fire("pointerdown", { target: eighties, pointerType: "touch", pointerId: 5, isPrimary: true, ...m.at(eighties, 0.3) });
  check("the callout names the year under the finger", callout.textContent === "1985" && !callout.hidden, [callout.textContent, callout.hidden]);
  // A finger above the rail, then below it, its point held inside the rail:
  // the first decade's band at its first year, the last decade's at its last.
  const ends = rail([2025, 2021, 2019, 2018, 2010, 2003, 1999, 1998, 1990, 1987, 1985, 1983, 1982, 1979, 1975, 1966, 1962]);
  railModel(ends, { h: 40 });
  const past = (type, dy) => ends.fire(type, { target: ends, pointerType: "touch", pointerId: 7, isPrimary: true,
    clientX: ends.rect.left + 10, clientY: dy < 0 ? ends.rect.top + dy : ends.rect.bottom + dy });
  past("pointerdown", -30);
  past("pointermove", 30);
  check("a finger above the rail takes the first decade's first year, and below it the last decade's last", sameJSON(jumps.slice(-2), ["2025", "1962"]), jumps.slice(-2));
};

S.TestTheDateRailNamesItsPeriods = async () => {
  page();
  const ui = await import(new URL("ui.js", dirURL));
  const jumps = [];
  const buckets = [{ key: "this-month", offset: 0, count: 4 }, { key: "this-year", offset: 4, count: 10 },
    { key: "2025", offset: 14, count: 30 }, { key: "2019", offset: 44, count: 2 }, { key: "?", offset: 46, count: 1 }];
  const rail = atDate("2026-03-15T12:00:00Z", () => ui.indexRail(buckets, (b) => jumps.push(b.key), "dates"));
  const entries = rail.children.filter((n) => n.classList.contains("az-letter"));
  check("an entry to each period, in the list's order, labelled short: the month, the year, each earlier year, ?",
    sameJSON(labelsOf(rail), ["Mar", "2026", "2025", "2019", "?"]), labelsOf(rail));
  check("each one's name is its words whole", sameJSON(entries.map(nameOf), ["This month", "Earlier this year", "2025", "2019", "Date unknown"]), entries.map(nameOf));
  check("the nav is the date index and each entry counts its albums",
    rail.getAttribute("aria-label") === "Jump to date added" && entries[0].getAttribute("title") === "4 under This month" && entries[2].getAttribute("title") === "30 under 2025",
    [rail.getAttribute("aria-label"), entries.map((n) => n.getAttribute("title"))]);
  for (const n of entries) n.fire("click", { detail: 0 });
  check("a key on each entry jumps to its period", sameJSON(jumps, ["this-month", "this-year", "2025", "2019", "?"]), jumps);
  const m = railModel(rail, { h: 40 });
  rail.fire("pointerdown", { target: entries[1], pointerType: "touch", pointerId: 6, isPrimary: true, ...m.at(entries[1]) });
  const callout = rail.querySelector(".az-callout");
  check("a finger's callout says the period's words", callout.textContent === "Earlier this year" && !callout.hidden, [callout.textContent, callout.hidden]);
};

S.TestAFingerScrubsTheRail = async () => {
  page();
  const ui = await import(new URL("ui.js", dirURL));
  const jumps = [];
  let moved = null;
  const rail = ui.indexRail([{ key: "A", offset: 0, count: 5 }, { key: "C", offset: 5, count: 2 }, { key: "D", offset: 7, count: 4 },
    { key: "M", offset: 11, count: 3 }, { key: "Z", offset: 14, count: 1 }], (b) => { jumps.push(b.key); moved?.(); });
  const m = railModel(rail);
  const letter = (k) => m.entries.find((n) => n.textContent === k);
  const callout = rail.querySelector(".az-callout");
  const finger = (type, k, o = {}) => rail.fire(type, { target: type === "pointerdown" ? letter(k) : rail, pointerType: "touch", pointerId: 3, isPrimary: true, ...m.at(letter(k)), ...o });
  check("no callout before a finger", callout?.hidden === true && callout.getAttribute("aria-hidden") === "true", [callout?.hidden]);
  finger("pointerdown", "A");
  check("a finger down on a live letter jumps to it once", sameJSON(jumps, ["A"]), jumps);
  check("the callout names it beside the rail at the finger's height", !callout.hidden && callout.textContent === "A" && callout.style.top === `${letter("A").rect.top + 5 - rail.rect.top}px`,
    [callout.hidden, callout.textContent, callout.style.top]);
  const seen = [];
  for (const k of ["A", "B", "C", "C", "D", "E", "F", "M", "N", "Y", "Z"]) {
    finger("pointermove", k);
    seen.push(callout.textContent);
  }
  check("a drag jumps at each new live letter, once each, never at an empty one", sameJSON(jumps, ["A", "C", "D", "M", "Z"]), jumps);
  check("over an empty letter the callout keeps the live one the list is at", sameJSON(seen, ["A", "A", "C", "C", "D", "D", "D", "M", "M", "M", "Z"]), seen);
  check("the callout follows the finger's height", callout.style.top === `${letter("Z").rect.top + 5 - rail.rect.top}px`, callout.style.top);
  finger("pointerup", "Z");
  letter("Z").fire("click", { detail: 1 });
  check("the lift and the touch's click after it jump nothing more, and the callout hides", sameJSON(jumps, ["A", "C", "D", "M", "Z"]) && callout.hidden, [jumps, callout.hidden]);
  finger("pointerdown", "B");
  check("a finger down on an empty letter jumps nothing and shows no callout", jumps.length === 5 && callout.hidden, [jumps, callout.hidden]);
  finger("pointermove", "M");
  finger("pointercancel", "M");
  finger("pointermove", "Z");
  check("a cancel ends the scrub: what the finger does after it moves nothing", sameJSON(jumps.slice(5), ["M"]) && callout.hidden, [jumps.slice(5), callout.hidden]);
  // A finger beside the rail, its point held inside it: the letter at its height.
  rail.fire("pointerdown", { target: rail, pointerType: "touch", pointerId: 8, isPrimary: true, clientX: rail.rect.left + 0.2, clientY: letter("D").rect.top + 5 });
  rail.fire("pointermove", { target: rail, pointerType: "touch", pointerId: 8, isPrimary: true, clientX: rail.rect.right + 30, clientY: letter("Z").rect.top + 5 });
  check("a finger on the rail's edge, or past it, takes the letter at its height", sameJSON(jumps.slice(6), ["D", "Z"]), jumps.slice(6));
  // A mouse's down and click are PR 1's: one jump, no callout.
  rail.fire("pointerup", { target: rail, pointerType: "touch", pointerId: 8, isPrimary: true });
  rail.fire("pointerdown", { target: letter("C"), pointerType: "mouse", pointerId: 1, isPrimary: true, ...m.at(letter("C")) });
  letter("C").fire("click", { detail: 1 });
  check("a mouse's click jumps once and shows no callout", sameJSON(jumps.slice(8), ["C"]) && callout.hidden, [jumps.slice(8), callout.hidden]);
  // A callout 40px tall at the first letter and at the last: its middle held
  // 20px inside the rail's height, so what is pinned above the rail or the
  // bar below it covers none of it.
  callout.offsetHeight = 40;
  finger("pointerdown", "A", { pointerId: 12 });
  const atFirst = callout.style.top;
  finger("pointermove", "Z", { pointerId: 12 });
  check("a tall callout stays inside the rail's height at its first and last letters", atFirst === "20px" && callout.style.top === `${rail.rect.height - 20}px`,
    [atFirst, callout.style.top]);
  finger("pointerup", "Z", { pointerId: 12 });
  // Placed before the jump, which empties the list and can move the rail (a
  // short window's grid stood 87px lower while its list was empty): the
  // callout's height is the finger's against the rail where it stood.
  callout.offsetHeight = 0;
  const before = rail.rect.top;
  moved = () => { rail.rect = { ...rail.rect, top: rail.rect.top + 87, bottom: rail.rect.bottom + 87 }; };
  finger("pointerdown", "M", { pointerId: 13 });
  check("the callout is placed against the rail where it stood before the jump moved it",
    callout.style.top === `${letter("M").rect.top + 5 - before}px`, [callout.style.top, letter("M").rect.top + 5 - before]);
};

S.TestAScrubIsItsOwnersAlone = async () => {
  const pg = page();
  const ui = await import(new URL("ui.js", dirURL));
  const jumps = [];
  const rail = ui.indexRail([{ key: "A", offset: 1, count: 3 }, { key: "M", offset: 14, count: 2 }, { key: "Z", offset: 28, count: 1 }], (b) => jumps.push(b.key));
  pg.body.appendChild(rail);
  const outside = document.createElement("div");
  pg.body.appendChild(outside);
  const m = railModel(rail);
  const letter = (k) => m.entries.find((n) => n.textContent === k);
  const callout = rail.querySelector(".az-callout");
  const ev = (id, primary, k, o = {}) => ({ pointerType: "touch", pointerId: id, isPrimary: primary, ...m.at(letter(k)), ...o });
  // One finger owns the scrub; a second beside it moves nothing.
  letter("A").fire("pointerdown", ev(1, true, "A"));
  letter("M").fire("pointerdown", ev(2, false, "M"));
  rail.fire("pointermove", { target: rail, ...ev(2, false, "Z") });
  check("a second finger on the rail beside the scrub's owner jumps nothing", sameJSON(jumps, ["A"]) && callout.textContent === "A", [jumps, callout.textContent]);
  // The implicit capture moving from the letter to the rail is no end.
  rail.fire("lostpointercapture", { target: letter("A"), ...ev(1, true, "A") });
  rail.fire("pointermove", { target: rail, ...ev(1, true, "M") });
  check("the owner's moves jump, its letter's lost capture ending nothing", sameJSON(jumps, ["A", "M"]), jumps);
  rail.fire("lostpointercapture", { target: rail, ...ev(1, true, "M") });
  check("the rail's lost capture ends the scrub and hides the callout", callout.hidden, callout.hidden);
  rail.fire("pointermove", { target: rail, ...ev(1, true, "Z") });
  rail.fire("pointerup", { target: rail, ...ev(1, true, "Z") });
  letter("M").fire("click", { detail: 1 });
  check("after it, the owner's moves and lift, and the second finger's click, jump nothing", sameJSON(jumps, ["A", "M"]), jumps);
  letter("Z").fire("click", { detail: 0 });
  check("a key's click jumps", sameJSON(jumps, ["A", "M", "Z"]), jumps);
  // A tap whose click comes after another pointer went down elsewhere: the
  // tap's one jump, at its down; the mouse's own click is the mouse's.
  letter("A").fire("pointerdown", ev(3, true, "A"));
  outside.fire("pointerdown", { pointerType: "mouse", pointerId: 9, isPrimary: true });
  rail.fire("pointerup", { target: rail, ...ev(3, true, "A") });
  letter("A").fire("click", { detail: 1 });
  check("a tap's click after a mouse went down elsewhere is the tap's: one jump for the tap", sameJSON(jumps.slice(3), ["A"]) && callout.hidden, [jumps.slice(3), callout.hidden]);
  letter("Z").fire("pointerdown", { pointerType: "mouse", pointerId: 9, isPrimary: true, ...m.at(letter("Z")) });
  letter("Z").fire("click", { detail: 1 });
  check("and the mouse's click after it jumps", sameJSON(jumps.slice(3), ["A", "Z"]), jumps.slice(3));
};

S.TestAScrubCrossesTheShortWindowsGrid = async () => {
  page();
  const ui = await import(new URL("ui.js", dirURL));
  const jumps = [];
  const live = ["A", "C", "H", "J", "M", "Q", "Z"];
  const rail = ui.indexRail(live.map((k, i) => ({ key: k, offset: i * 3, count: 3 })), (b) => jumps.push(b.key));
  // PR 1's short window: seven columns of four rows, # and A-F the first.
  const m = railModel(rail, { cols: 7, w: 20, h: 18 });
  const letter = (k) => m.entries.find((n) => n.textContent === k);
  const at = (k, fx = 0.5) => m.at(letter(k), 0.5, fx);
  rail.fire("pointerdown", { target: letter("A"), pointerType: "touch", pointerId: 2, isPrimary: true, ...at("A") });
  for (const [k, fx] of [["B", 0.5], ["C", 0.9], ["G", 0.1], ["H", 0.5], ["J", 0.5], ["M", 0.5], ["N", 0.5]]) {
    rail.fire("pointermove", { target: rail, pointerType: "touch", pointerId: 2, isPrimary: true, ...at(k, fx) });
  }
  check("a drag across two rows of the grid jumps at each new live letter, by the cell under the finger", sameJSON(jumps, ["A", "C", "H", "J", "M"]), jumps);
  rail.fire("pointermove", { target: rail, pointerType: "touch", pointerId: 2, isPrimary: true, clientX: rail.rect.right - 2, clientY: rail.rect.bottom - 2 });
  check("the grid's empty last cell is no entry: nothing moves", sameJSON(jumps, ["A", "C", "H", "J", "M"]), jumps);
  rail.fire("pointerup", { target: rail, pointerType: "touch", pointerId: 2, isPrimary: true });
  // Taps at both edges of a row: the cell at the edge.
  rail.fire("pointerdown", { target: rail, pointerType: "touch", pointerId: 5, isPrimary: true, clientX: rail.rect.left, clientY: letter("G").rect.top + 9 });
  rail.fire("pointerup", { target: rail, pointerType: "touch", pointerId: 5, isPrimary: true });
  rail.fire("pointerdown", { target: rail, pointerType: "touch", pointerId: 5, isPrimary: true, clientX: rail.rect.right, clientY: letter("M").rect.top + 9 });
  rail.fire("pointerup", { target: rail, pointerType: "touch", pointerId: 5, isPrimary: true });
  check("a tap on a row's left or right edge takes the cell there (G empty, M live)", sameJSON(jumps.slice(5), ["M"]), jumps.slice(5));
};

S.TestNoPointerTakesAScrubFromItsOwner = async () => {
  const pg = page();
  const ui = await import(new URL("ui.js", dirURL));
  const jumps = [];
  const rail = ui.indexRail([{ key: "A", offset: 1, count: 3 }, { key: "M", offset: 14, count: 2 }, { key: "Z", offset: 28, count: 1 }], (b) => jumps.push(b.key));
  pg.body.appendChild(rail);
  const m = railModel(rail);
  const letter = (k) => m.entries.find((n) => n.textContent === k);
  const callout = rail.querySelector(".az-callout");
  const ev = (pointerType, id, isPrimary, k) => ({ target: rail, pointerType, pointerId: id, isPrimary, ...m.at(letter(k)) });
  // A touch that is not primary (a first finger resting elsewhere on the
  // glass), down on the rail while no scrub holds it: the first there.
  letter("A").fire("pointerdown", { ...ev("touch", 5, false, "A"), target: letter("A") });
  check("a touch that is not primary, down on the idle rail, owns the scrub: its jump, its callout, the capture",
    sameJSON(jumps, ["A"]) && callout.textContent === "A" && !callout.hidden && sameJSON(rail.captures, [5]), [jumps, callout.textContent, rail.captures]);
  // A primary pen and a primary touch down on the rail it owns, and moved.
  letter("M").fire("pointerdown", { ...ev("pen", 9, true, "M"), target: letter("M") });
  rail.fire("pointermove", ev("pen", 9, true, "Z"));
  letter("Z").fire("pointerdown", { ...ev("touch", 6, true, "Z"), target: letter("Z") });
  rail.fire("pointermove", ev("touch", 6, true, "M"));
  check("a primary pen and a primary touch down on it take nothing: no jump, the callout and the capture the owner's",
    sameJSON(jumps, ["A"]) && callout.textContent === "A" && !callout.hidden && sameJSON(rail.captures, [5]), [jumps, callout.textContent, rail.captures]);
  rail.fire("pointerup", ev("pen", 9, true, "Z"));
  rail.fire("pointercancel", ev("touch", 6, true, "M"));
  rail.fire("lostpointercapture", ev("pen", 9, true, "Z"));
  check("nor do their lift, cancel or lost capture end the owner's scrub", !callout.hidden && callout.textContent === "A", [callout.hidden, callout.textContent]);
  rail.fire("pointermove", ev("touch", 5, false, "Z"));
  rail.fire("pointerup", ev("touch", 5, false, "Z"));
  check("the owner's move jumps, and its lift ends the scrub and hides the callout", sameJSON(jumps, ["A", "Z"]) && callout.hidden, [jumps, callout.hidden]);
  letter("M").fire("pointerdown", { ...ev("pen", 9, true, "M"), target: letter("M") });
  check("then the pen's next down takes the rail", sameJSON(jumps, ["A", "Z", "M"]) && callout.textContent === "M" && sameJSON(rail.captures, [5, 9]),
    [jumps, callout.textContent, rail.captures]);
};

S.TestAScrubsLiftOwesItsClickASecondAtMost = async () => {
  const pg = page();
  const ui = await import(new URL("ui.js", dirURL));
  const jumps = [];
  const rail = ui.indexRail([{ key: "A", offset: 1, count: 3 }, { key: "M", offset: 14, count: 2 }, { key: "Z", offset: 28, count: 1 }], (b) => jumps.push(b.key));
  pg.body.appendChild(rail);
  const outside = document.createElement("div");
  pg.body.appendChild(outside);
  // PR 1's short window: seven columns of four rows, the last cell empty.
  const m = railModel(rail, { cols: 7, w: 20, h: 18 });
  const letter = (k) => m.entries.find((n) => n.textContent === k);
  const real = performance.now.bind(performance);
  let skew = 0;
  performance.now = () => real() + skew;
  try {
    // A scrub a mouse went down beside, elsewhere, so the record of where a
    // pointer went down is the mouse's, lifted where the browser makes no click;
    // or, `alone`, one no other pointer went down beside, the record its own.
    const scrub = (id, alone = false) => {
      skew = 0;
      letter("A").fire("pointerdown", { pointerType: "touch", pointerId: id, isPrimary: true, ...m.at(letter("A")) });
      if (!alone) outside.fire("pointerdown", { pointerType: "mouse", pointerId: 1, isPrimary: true });
      rail.fire("pointerup", { target: rail, pointerType: "touch", pointerId: id, isPrimary: true, ...m.at(letter("A")) });
    };
    scrub(2);
    skew = 900;
    letter("Z").fire("click", { detail: 1 });
    check("a click 900ms after the lift is the scrub's tap's: no jump", sameJSON(jumps, ["A"]), jumps);
    scrub(3);
    skew = 1001;
    letter("Z").fire("click", { detail: 1 });
    check("a click past the second, with no click of the tap's before it, is its own: it jumps", sameJSON(jumps, ["A", "A", "Z"]), jumps);
    scrub(4);
    outside.fire("keydown", { key: "Tab" });
    letter("M").fire("click", { detail: 1 });
    check("as is one after a keydown", sameJSON(jumps, ["A", "A", "Z", "A", "M"]), jumps);
    // A tap on the grid's empty cell, then one on an empty letter, each click
    // handed to a live letter.
    rail.fire("pointerdown", { target: rail, pointerType: "touch", pointerId: 6, isPrimary: true, clientX: rail.rect.right - 2, clientY: rail.rect.bottom - 2 });
    rail.fire("pointerup", { target: rail, pointerType: "touch", pointerId: 6, isPrimary: true });
    letter("Z").fire("click", { detail: 1 });
    letter("B").fire("pointerdown", { pointerType: "touch", pointerId: 7, isPrimary: true, ...m.at(letter("B")) });
    rail.fire("pointerup", { target: rail, pointerType: "touch", pointerId: 7, isPrimary: true });
    letter("A").fire("click", { detail: 1 });
    check("a tap on the grid's empty cell or on an empty letter jumps nothing, nor does the click each is handed", jumps.length === 5, jumps);
    letter("M").fire("click", { detail: 0 });
    check("and a key's click after them jumps", sameJSON(jumps.slice(5), ["M"]), jumps.slice(5));
    // A scrub alone: its own record owes the click its tap makes a second
    // after the lift, and no more, nor past a keydown.
    let n = jumps.length;
    scrub(10, true);
    skew = 900;
    letter("Z").fire("click", { detail: 1 });
    check("with no pointer down since the scrub, a click 900ms after its lift jumps nothing", sameJSON(jumps.slice(n), ["A"]), jumps.slice(n));
    n = jumps.length;
    scrub(11, true);
    skew = 1001;
    letter("Z").fire("click", { detail: 1 });
    check("a click 1001ms after such a lift jumps", sameJSON(jumps.slice(n), ["A", "Z"]), jumps.slice(n));
    n = jumps.length;
    scrub(12, true);
    outside.fire("keydown", { key: "Tab" });
    letter("M").fire("click", { detail: 1 });
    check("as does one after a keydown", sameJSON(jumps.slice(n), ["A", "M"]), jumps.slice(n));
    // A touch held on an empty letter, no lift of its own: its record stands
    // through a keydown and a key's click, and takes the click it is handed.
    n = jumps.length;
    letter("B").fire("pointerdown", { pointerType: "touch", pointerId: 13, isPrimary: true, ...m.at(letter("B")) });
    outside.fire("keydown", { key: "Tab" });
    letter("A").fire("click", { detail: 0 });
    letter("M").fire("click", { detail: 1 });
    check("a touch held on an empty letter keeps its record through a keydown and a key's click, which jumps: the click it is handed jumps nothing",
      sameJSON(jumps.slice(n), ["A"]), jumps.slice(n));
    rail.fire("pointercancel", { target: rail, pointerType: "touch", pointerId: 13, isPrimary: true });
    // Two touches: the owner's lift gives the other's record no deadline.
    n = jumps.length;
    letter("M").fire("pointerdown", { pointerType: "touch", pointerId: 14, isPrimary: true, ...m.at(letter("M")) });
    letter("C").fire("pointerdown", { pointerType: "touch", pointerId: 15, isPrimary: false, ...m.at(letter("C")) });
    rail.fire("pointerup", { target: rail, pointerType: "touch", pointerId: 14, isPrimary: true, ...m.at(letter("M")) });
    skew = 1001;
    letter("Z").fire("click", { detail: 1 });
    check("a second touch down on an empty letter takes no deadline from the owner's lift: past that second, the click it is handed jumps nothing",
      sameJSON(jumps.slice(n), ["M"]), jumps.slice(n));
  } finally {
    delete performance.now;
  }
};

S.TestTheOwnersPointerDownAgainEndsItsScrubFirst = async () => {
  const pg = page();
  const ui = await import(new URL("ui.js", dirURL));
  const calls = [];
  let lifts = 0;
  const rail = ui.indexRail([{ key: "A", offset: 1, count: 3 }, { key: "M", offset: 14, count: 2 }, { key: "Z", offset: 28, count: 1 }],
    (b) => calls.push(b.key), "letters", { lift: () => { lifts += 1; calls.push("lift"); } });
  pg.body.appendChild(rail);
  const m = railModel(rail);
  const letter = (k) => m.entries.find((n) => n.textContent === k);
  const callout = rail.querySelector(".az-callout");
  const down = (k) => letter(k).fire("pointerdown", { pointerType: "touch", pointerId: 3, isPrimary: true, ...m.at(letter(k)) });
  // Down on A, its end never delivered, then down again on an empty letter.
  down("A");
  down("B");
  check("the owner's pointer down again on an empty letter ends its scrub first: the callout hidden, the lift heard once, A the only jump",
    callout.hidden && lifts === 1 && sameJSON(calls, ["A", "lift"]), [callout.hidden, callout.textContent, calls]);
  rail.fire("pointerup", { target: rail, pointerType: "touch", pointerId: 3, isPrimary: true, ...m.at(letter("B")) });
  check("that pointer's lift then: no second lift, no jump", lifts === 1 && sameJSON(calls, ["A", "lift"]), calls);
  const n = calls.length;
  down("M");
  down("Z");
  check("down on M, its end never delivered, then down on Z: the lift heard between M's jump and Z's", sameJSON(calls.slice(n), ["M", "lift", "Z"]), calls.slice(n));
};

S.TestALetterInTwoGroupsIsOneEntryOfTheRail = async () => {
  const pg = page();
  const ui = await import(new URL("ui.js", dirURL));
  // Each list as the bridge answered it: its names, in order, and its buckets.
  for (const { list, names, buckets } of JSON.parse(process.argv[4])) {
    let jumps = [];
    const rail = ui.indexRail(buckets, (b) => jumps.push(names[b.offset]));
    pg.body.appendChild(rail);
    const m = railModel(rail, { h: 40 });
    const letter = (k) => m.entries.find((n) => n.textContent === k);
    const counts = ["#", "B"].map((k) => letter(k).getAttribute("title"));
    check(`${list}: the one # counts the names of both its groups`, sameJSON(counts, ["2 under #", "1 under B"]), counts);
    const point = (type, on, k, fy, o) => on.fire(type, { pointerType: "touch", pointerId: 3, isPrimary: true, ...m.at(letter(k), fy), ...o });
    const ways = {
      click: [["123"], (fy) => {
        point("pointerdown", letter("#"), "#", fy, { pointerType: "mouse", pointerId: 1 });
        point("click", letter("#"), "#", fy, { detail: 1 });
      }],
      tap: [["123"], (fy) => {
        point("pointerdown", letter("#"), "#", fy);
        point("pointerup", rail, "#", fy);
        point("click", letter("#"), "#", fy, { detail: 1 });
      }],
      scrub: [["Bach", "123"], (fy) => {
        point("pointerdown", letter("B"), "B", 0.5);
        point("pointermove", rail, "#", fy);
        point("pointerup", rail, "#", fy);
      }],
    };
    for (const [way, [want, go]] of Object.entries(ways)) {
      const took = [0.1, 0.9].map((fy) => { jumps = []; go(fy); return jumps; });
      check(`${list}: a ${way} at the top of # and one at its bottom each jump to 123, once`, sameJSON(took, [want, want]), took);
    }
  }
};

// ---- This browser's shuffle order, and an add at no track (B1852, B1853) ----
//
// A shuffle order is drawn with the track that will be current first, and is
// edited where a row is added or removed; at no track, an add selects the
// first row it can play, stopped. The draws are each case's own, so that it
// says the whole order, and the place each added row lands at.

// dealt is a case over the page's crypto.getRandomValues, which randomBelow
// reads, answering the nth draw with draws[n] and 0 where there is none, each
// counted (d.n), and puts the page's own back. Draws of 0 deal n rows as 2, 3,
// …, n, 1; the row that will be current then changes places with the first.
const dealt = (draws, run) => async () => {
  const own = Object.getOwnPropertyDescriptor(globalThis, "crypto");
  const d = { n: 0 };
  Object.defineProperty(globalThis, "crypto", { configurable: true, value: { getRandomValues: (b) => { b[0] = draws[d.n] ?? 0; d.n += 1; return b; } } });
  try { await run(d); } finally { Object.defineProperty(globalThis, "crypto", own); }
};
const rowsOf = (from, to) => Array.from({ length: to - from + 1 }, (_, i) => flac(from + i));
// heard is the tracks played, by number, from the nth play on.
const heard = (r, n = 0) => r.el.plays.slice(n).map((src) => Number(/0(\d+)\.flac/.exec(src)?.[1]));
// playOn lets the track playing end, and each that follows it, n of them or
// until this browser stops by itself.
async function playOn(r, n = 40) {
  for (let i = 0; i < n && !r.el.paused; i++) {
    r.el.metadata(200);
    r.el.end();
    await settle();
  }
}
// element is what a load, a seek, a pause or a play of it would change.
const element = ({ el }) => [el.src, el.currentTime, el.duration, el.paused, el.plays.length];
// soFar is what was asked of the bridge and played until now; stoppedAt checks
// that track n is loaded since then and stopped, nothing more asked or played.
const soFar = (r) => [r.s.posts().length, r.el.plays.length];
function stoppedAt(r, n, since, how) {
  const s = r.audio.snapshot();
  check(`${how}: track ${n} selected, stopped, nothing asked of the bridge and nothing played`,
    s.track?.path === `Album/0${n}.flac` && r.el.src.endsWith(`0${n}.flac`) && !!r.el.getAttribute("src") && r.el.paused && !s.playing && !s.loading && sameJSON(soFar(r), since),
    [s.track?.path, r.el.src, r.el.paused, s.playing, s.loading, soFar(r), since]);
}
// playlistPage is the controls of a playlist's page, with a cover of its own.
async function playlistPage(tracks) {
  globalThis.fetch = async () => ({ ok: true, status: 200, json: async () => ({ collection: { id: "p1", name: "List", hasCover: true }, tracks }) });
  document.title = "Player";
  const views = await import(new URL("views.js", dirURL));
  const page = document.createElement("main");
  await views.renderPlaylistDetail(page, { id: "p1", gen: () => 1, setToolbar: () => {}, setCrumb: () => {}, trail: [] });
  return albumParts(page);
}

S.TestAShuffledQueuePlaysEachOfItsTracksOnce = dealt([], async () => {
  const r = await pageRig();
  const order = [1, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 2];
  r.audio.playQueue(rowsOf(1, 12), 0, { shuffle: true });
  await playOn(r);
  check("twelve tracks in a fresh tab: the one chosen first, each of the others once, then a stop", sameJSON(heard(r), order) && r.el.paused, heard(r));
  r.audio.playQueue(rowsOf(21, 28), 5, { shuffle: false });
  await settle();
  check("a queue before them, at its sixth track", r.audio.snapshot().index === 5 && !r.el.paused, r.audio.snapshot().index);
  const n = r.el.plays.length;
  r.audio.playQueue(rowsOf(1, 12), 0, { shuffle: true });
  await playOn(r);
  check("twelve after it: the same", sameJSON(heard(r, n), order) && r.el.paused, heard(r, n));
});

S.TestAShuffledQueueTakenFromTheBridgePlaysEachOfItsTracksOnce = dealt([], async () => {
  // Shuffle stays on from the tab's own queue, whose place the bridge's takes.
  store.set("bridge-player-queue", JSON.stringify({ queue: [flac(20)], index: 0, at: 0, shuffle: true, repeat: "off" }));
  const r = await handedOver({ tracks: rowsOf(1, 12).map((t) => ({ id: t.path, path: t.path, track: t })), selected: 3, position: 0, playing: true });
  await playOn(r);
  check("the bridge's fourth track first, each of the others once, then a stop", sameJSON(heard(r), [4, 3, 2, 5, 6, 7, 8, 9, 10, 11, 12, 1]) && r.el.paused, heard(r));
});

S.TestAShuffledQueueRestoredAtALoadPlaysEachOfItsTracksOnce = dealt([], async () => {
  const r = await pageRig({ saved: { queue: rowsOf(1, 12), index: 3, at: 0, shuffle: true, repeat: "off" } });
  r.audio.toggle();
  await playOn(r);
  check("the fourth track first, each of the others once, then a stop", sameJSON(heard(r), [4, 3, 2, 5, 6, 7, 8, 9, 10, 11, 12, 1]) && r.el.paused, heard(r));
});

S.TestTracksAddedToAShuffledQueueLandAheadOfTheOnePlaying = dealt([0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 3, 1], async (d) => {
  const r = await pageRig();
  r.audio.playQueue(rowsOf(1, 12), 0, { shuffle: true });
  await playOn(r, 3);
  r.el.metadata(200);
  r.el.currentTime = 180;
  r.el.fire("timeupdate");
  const warmed = () => r.audios[1].src;
  check("the fourth track near its end, the next of the order warmed", sameJSON(heard(r), [1, 3, 4, 5]) && warmed().endsWith("06.flac"), [heard(r), warmed()]);
  const before = element(r);
  r.audio.enqueue([flac(13), flac(14)]);
  await settle();
  check("two tracks added: a draw each, the element untouched, what was warmed still next",
    d.n === 13 && sameJSON(element(r), before) && r.audio.snapshot().index === 4 && warmed().endsWith("06.flac"), [d.n, element(r), before, r.audio.snapshot().index, warmed()]);
  r.audio.enqueue([flac(15)]);
  check("one that lands right after the track playing is warmed in its place", sameJSON(element(r), before) && warmed().endsWith("015.flac"), [element(r), warmed()]);
  await playOn(r);
  check("each track not heard yet plays once, the added ones at the places drawn, and none heard plays again",
    sameJSON(heard(r), [1, 3, 4, 5, 15, 6, 14, 7, 8, 13, 9, 10, 11, 12, 2]) && r.el.paused, heard(r));
  const n = r.el.plays.length;
  r.audio.enqueue([flac(16)]);
  await settle();
  check("one added once the order has ended starts nothing", r.el.paused && r.el.plays.length === n, heard(r, n));
  r.audio.advance(1);
  await playOn(r);
  check("and Next plays it, and nothing heard again", sameJSON(heard(r, n), [16]) && r.el.paused, heard(r, n));
});

S.TestARowRemovedFromAShuffledQueueLeavesTheRestOfItsOrder = dealt([], async (d) => {
  const r = await pageRig();
  r.audio.playQueue(rowsOf(1, 12), 3, { shuffle: true });
  await playOn(r, 1);
  r.el.metadata(200);
  r.el.currentTime = 50;
  const before = element(r);
  r.audio.removeAt(3);
  r.audio.removeAt(6);
  await settle();
  const s = r.audio.snapshot();
  check("a heard row and one ahead removed: nothing drawn, the element untouched, its track the current one",
    sameJSON(heard(r), [4, 3]) && d.n === 11 && sameJSON(element(r), before) && s.track?.path === "Album/03.flac", [heard(r), d.n, element(r), before, s.track?.path]);
  r.audio.removeAt(s.index);
  await settle();
  check("the row playing removed: the next of the order plays, not of the list", sameJSON(heard(r), [4, 3, 2]) && !r.el.paused, heard(r));
  r.audio.toggle();
  await settle();
  const since = soFar(r);
  r.audio.removeAt(r.audio.snapshot().index);
  await settle();
  stoppedAt(r, 5, since, "the current row removed while paused");
  r.audio.toggle();
  await playOn(r);
  check("the rest play once, in the order they had, no row removed or heard again", sameJSON(heard(r), [4, 3, 2, 5, 6, 7, 9, 10, 11, 12, 1]) && r.el.paused, heard(r));
});

S.TestTheLastPlayableRowOfAShuffleOrderRemovedGivesWayToItsFirst = dealt([], async () => {
  const r = await gatedPlaying();
  for (const repeat of ["off", "all"]) {
    if (repeat === "all") r.audio.cycleRepeat();
    r.audio.playQueue([dsd(1), flac(2), flac(3), flac(4), flac(5)], 2, { shuffle: true });
    await settle();
    await playOn(r, 3);
    check(`repeat ${repeat}: the last playable row of the order playing, one this browser cannot play after it`, sameJSON(heard(r).slice(-4), [3, 2, 4, 5]), heard(r));
    const since = soFar(r);
    r.audio.removeAt(4);
    await settle();
    if (repeat === "all") check("repeat all: the order's first row plays, through a barrier of its own", heard(r).at(-1) === 3 && !r.el.paused && sameJSON(soFar(r), since.map((n) => n + 1)), [heard(r), soFar(r), since]);
    else {
      stoppedAt(r, 3, since, "repeat off, the order's first row");
      check("the lock screen told so", session.playbackState === "paused", session.playbackState);
    }
  }
});

S.TestAnAddAtNoTrackSelectsItsFirstPlayableRowStopped = async () => {
  // No player offered, so the bar hides at no track; the queue this tab saved
  // stands at a row this browser cannot play, one it plays before it.
  const r = await barPage({ gate: true, noFrame: true, saved: { queue: [flac(1), dsd(2)], index: 1, at: 0, shuffle: false, repeat: "off" } });
  r.s.on("GET", ROUTES.now, async () => ({ status: 409, body: { error: "player_not_offered", message: "no player" } }));
  await r.out.sampleNow();
  r.audio.enqueue([dsd(3)]);
  await settle();
  const s = r.audio.snapshot();
  check("a row it cannot play added: nothing selected, the playable row before it neither, the bar hidden", s.queue.length === 3 && s.index === -1 && !r.el.getAttribute("src") && r.bar.hidden === true, [s.queue.length, s.index, r.el.src, r.bar.hidden]);
  const rows = await libraryRows([dsd(4), flac(5), flac(6)], { id: "a5", cover: "local-a5" });
  albumParts(rows.view).add?.click();
  await settle();
  stoppedAt(r, 5, [0, 0], "an album added by its page, its first row one this browser cannot play");
  check("the bar shows it, under its album's cover, with a Play", r.bar.hidden === false && r.byClass("np-title").textContent === "T5" && coverOf(r).src === "/api/library/artwork/local-a5?size=500" && r.find("Play")?.disabled === false,
    [r.bar.hidden, r.byClass("np-title").textContent, coverOf(r).src, r.find("Play")?.disabled]);
  r.find("Play")?.click();
  await settle();
  check("which plays it", sameJSON(heard(r), [5]) && !r.el.paused, heard(r));
};

S.TestAnAddAtNoTrackDrawsItsShuffleOrderFromTheRowSelected = dealt([], async () => {
  const r = await pageRig();
  r.audio.enqueue(rowsOf(1, 5));
  stoppedAt(r, 1, [0, 0], "five tracks added in a fresh tab");
  session.handlers.stop();
  r.audio.setShuffle(true);
  r.audio.enqueue(rowsOf(1, 5));
  await settle();
  stoppedAt(r, 1, [0, 0], "a Stop, shuffle turned on at no track, then the five again");
  r.audio.toggle();
  await playOn(r);
  check("Play plays it first, each of the others once, then a stop", sameJSON(heard(r), [1, 3, 4, 5, 2]) && r.el.paused, heard(r));
});

S.TestAnAlbumAddedAfterAStopPlaysOnceUnderItsOwnCover = dealt([], async () => {
  const { r, t } = await failing({ bar: true });
  const fails = async () => { r.el.fail(4); await settle(); t.fire(1200); await settle(); };
  r.audio.playQueue(rowsOf(1, 12), 0, { albumArt: "/cover/gone", shuffle: true });
  r.audio.cycleRepeat();
  await settle();
  await playOn(r, 2);
  await fails();
  await fails();
  session.handlers.stop();
  await settle();
  const s = r.audio.snapshot();
  check("two tracks that could not play, then the lock screen's Stop: no queue, no track and no cover, shuffle and repeat kept",
    sameJSON(heard(r, 1), [1, 3, 4, 5, 6]) && s.queue.length === 0 && s.index === -1 && s.albumArt === null && s.shuffle && s.repeat === "all",
    [heard(r), s.queue.length, s.index, s.albumArt, s.shuffle, s.repeat]);
  r.audio.cycleRepeat();
  r.audio.cycleRepeat();
  const since = soFar(r);
  const rows = await libraryRows(rowsOf(21, 24), { id: "a9", cover: "local-a9" });
  albumParts(rows.view).add?.click();
  await settle();
  stoppedAt(r, 21, since, "a shorter album added by its page");
  const art = "/api/library/artwork/local-a9?size=500";
  check("under its own cover, in the bar and on the lock screen, which says it is paused",
    coverOf(r).src === art && session.metadata?.artwork?.[0]?.src === art && session.playbackState === "paused", [coverOf(r).src, session.metadata?.artwork, session.playbackState]);
  r.find("Play")?.click();
  await settle();
  await fails();
  await playOn(r);
  check("Play plays it first and, though it fails, each of the others once, then a stop", sameJSON(heard(r, since[1]), [21, 23, 24, 22]) && r.el.paused, [heard(r, since[1]), r.audio.snapshot().error]);
  session.handlers.stop();
  (await playlistPage(rowsOf(31, 32))).add?.click();
  await settle();
  const p = r.audio.snapshot();
  check("a playlist added by its page after the next Stop: under its own cover", p.track?.path === "Album/031.flac" && coverOf(r).src === "/api/library/collection-cover/playlist/p1", [p.track?.path, coverOf(r).src]);
});

S.TestAnAddAfterAPlayOfNothingPlayableIsShuffledToo = dealt({ 2: 1, 3: 1, 4: 3, 6: 2, 20: 3, 37: 1, 39: 2, 40: 1 }, async () => {
  const { r, t } = await failing();
  const list = await playlistPage(rowsOf(1, 2));
  list.shuffle.click();
  await settle();
  for (let i = 0; i < 2; i++) { r.el.fail(4); await settle(); t.fire(1200); await settle(); }
  list.shuffle.click();
  await settle();
  let n = r.el.plays.length;
  check("a playlist's two tracks failed, then its Shuffle again: nothing in it can play", r.audio.snapshot().error.startsWith("Nothing in this selection") && r.el.paused, [r.audio.snapshot().error, r.el.paused]);
  r.audio.enqueue(rowsOf(3, 7));
  r.audio.toggle();
  await settle();
  await playOn(r);
  check("five tracks added then, and Play: each once, at the places drawn", sameJSON(heard(r, n), [6, 7, 4, 3, 5]) && r.el.paused, heard(r, n));
  for (const [again, order] of [["", [5, 3, 4]], [", shuffle turned on again", [4, 5, 3]]]) {
    r.audio.playQueue(rowsOf(11, 22), 5);
    await settle();
    list.shuffle.click();
    await settle();
    n = r.el.plays.length;
    r.audio.enqueue(rowsOf(3, 5));
    if (again) r.audio.setShuffle(true);
    await playOn(r);
    check(`the same where the last queue's place is past this one's end${again}: each once after the track that played on`, sameJSON(heard(r, n), order) && r.el.paused, heard(r, n));
  }
});

// deadList is failing beside a playlist's page whose two tracks have both
// failed, by button, so that nothing in it can play as r.press presses it.
async function deadList(button) {
  const { r, t } = await failing();
  const list = await playlistPage(rowsOf(1, 2));
  r.press = () => list[button].click();
  r.press();
  await settle();
  for (let i = 0; i < 2; i++) { r.el.fail(4); await settle(); t.fire(1200); await settle(); }
  return r;
}
// addedOver presses that list over the song at place at of a queue of twelve,
// near its end, then runs add, and checks that the song plays on as it was,
// that place kept over the list, and that the next to play is warmed: track
// warmed, or none, where the next row is one this browser cannot play.
async function addedOver(r, at, add, { shuffle, warmed = null }, how) {
  r.audio.playQueue(rowsOf(11, 22), at);
  await settle();
  r.el.metadata(200);
  r.el.currentTime = 180;
  r.press();
  await settle();
  const before = element(r);
  const since = soFar(r);
  add();
  await settle();
  const s = r.audio.snapshot();
  const next = r.audios[1].src;
  check(`${how}: shuffle ${shuffle ? "on" : "off"}, the song that played plays on as it was, and what comes next is warmed`,
    s.shuffle === shuffle && s.repeat === "off" && s.index === at && r.el.src.endsWith(`0${11 + at}.flac`) && !r.el.paused && sameJSON(element(r), before) && sameJSON(soFar(r), since)
      && (warmed ? next.endsWith(`0${warmed}.flac`) : next === ""),
    [s.shuffle, s.repeat, s.index, element(r), before, soFar(r), since, next]);
  return since[1];
}
// eachOnce lets the song end, and each that follows it, and checks that the
// tracks played from the nth play on are want, then a stop.
async function eachOnce(r, n, want, how) {
  await playOn(r);
  check(`${how}: each track that can play heard once, then a stop`, sameJSON(heard(r, n), want) && r.el.paused, heard(r, n));
}

S.TestTracksAddedAfterAPlayOfNothingAreEachHeardShuffled = dealt({ 13: 1, 15: 4 }, async () => {
  const r = await deadList("shuffle");
  const how = "three added, the last queue's place among them";
  await eachOnce(r, await addedOver(r, 2, () => r.audio.enqueue(rowsOf(3, 5)), { shuffle: true, warmed: 4 }, how), [4, 3, 5], how);
});

S.TestTracksAddedAfterAPlayOfNothingAreEachHeardInTheirOrder = async () => {
  const r = await deadList("play");
  const add = () => r.audio.enqueue(rowsOf(3, 5));
  let how = "three added, the last queue's place at the first of them";
  await eachOnce(r, await addedOver(r, 2, add, { shuffle: false }, how), [3, 4, 5], how);
  how = "at the second, and the song that played on fails for good, then Play";
  let n = await addedOver(r, 3, add, { shuffle: false }, how);
  r.el.fail(2);
  await settle();
  // Its retry plays once its reload's metadata has come (B1854).
  r.el.metadata(200);
  await settle();
  r.el.fail(2);
  await settle();
  r.audio.toggle();
  await settle();
  await eachOnce(r, n, [14, 3, 4, 5], how);
  how = "past them, and the song that played on paused, then Play";
  n = await addedOver(r, 5, add, { shuffle: false }, how);
  r.audio.toggle();
  await settle();
  r.audio.toggle();
  await settle();
  await eachOnce(r, n, [16, 3, 4, 5], how);
};

S.TestTracksAddedAfterAPlayOfNothingAreEachHeardOnceShuffleIsPressedAgain = dealt({ 13: 1, 15: 4, 16: 2, 18: 2, 19: 1 }, async () => {
  const r = await deadList("shuffle");
  const how = "three added, then shuffle off and on again";
  const add = () => { r.audio.enqueue(rowsOf(3, 5)); r.audio.setShuffle(false); r.audio.setShuffle(true); };
  await eachOnce(r, await addedOver(r, 2, add, { shuffle: true, warmed: 4 }, how), [4, 5, 3], how);
});

S.TestTracksOfTwoAddsAfterAPlayOfNothingAreEachHeard = dealt({ 13: 1, 14: 3, 15: 2 }, async () => {
  const r = await deadList("shuffle");
  const add = () => { r.audio.enqueue(rowsOf(3, 4)); r.audio.enqueue(rowsOf(5, 6)); };
  let how = "two added, then two, the last queue's place among the second";
  await eachOnce(r, await addedOver(r, 4, add, { shuffle: true, warmed: 6 }, how), [6, 3, 5, 4], how);
  how = "the same, then shuffle turned off";
  const off = () => { add(); r.audio.setShuffle(false); };
  await eachOnce(r, await addedOver(r, 4, off, { shuffle: false }, how), [3, 4, 5, 6], how);
});

// lockScreen is what the lock screen shows: a title, its cover, and the state.
const lockScreen = () => [session.metadata?.title, session.metadata?.artwork?.[0]?.src, session.playbackState];
// offTheLockScreen checks that nothing of what played is on it any more.
const offTheLockScreen = (how) => check(`${how}: no song on the lock screen, and it says paused`, session.metadata === null && session.playbackState === "paused", [session.metadata, session.playbackState]);

S.TestAStopTakesItsSongOffTheLockScreen = async () => {
  const r = await pageRig();
  r.audio.playQueue(rowsOf(1, 3), 0, { albumArt: "/cover/a" });
  await settle();
  check("a song playing, its title and its cover on the lock screen", sameJSON(lockScreen(), ["T1", "/cover/a", "playing"]), lockScreen());
  session.handlers.stop();
  offTheLockScreen("right after the Stop");
  await settle();
  offTheLockScreen("and once the element has told what it had left to tell");
};

S.TestAnEmptyQueueTakenFromTheBridgeTakesTheSongOffTheLockScreen = async () => {
  const { r, k } = await switchOutstanding({ empty: true, albumArt: "/cover/a" });
  check("a song playing on, its title and its cover on the lock screen", sameJSON(lockScreen(), ["T1", "/cover/a", "playing"]), lockScreen());
  await answered(k);
  check("the bridge's queue, taken, holds nothing", r.audio.snapshot().queue.length === 0, r.audio.snapshot().queue.length);
  offTheLockScreen("once it is taken");
};

S.TestAnEmptiedQueueLeavesAnotherHoldersLockScreenAlone = async () => {
  const r = await pageRig();
  r.audio.playQueue(rowsOf(1, 3), 0, { albumArt: "/cover/a" });
  await settle();
  r.audio.setMediaSession(false);
  const theirs = new MediaMetadata({ title: "Another's" });
  session.metadata = theirs;
  session.playbackState = "playing";
  r.audio.clearQueue();
  await settle();
  check("the session given up, then the queue emptied: another holder's title and state stand", r.audio.snapshot().queue.length === 0 && session.metadata === theirs && session.playbackState === "playing",
    [r.audio.snapshot().queue.length, session.metadata, session.playbackState]);
};

S.TestAnAlbumPlayedAfterAStopIsOnTheLockScreen = async () => {
  const r = await pageRig();
  r.audio.playQueue(rowsOf(1, 3), 0, { albumArt: "/cover/a" });
  await settle();
  session.handlers.stop();
  await settle();
  r.audio.playQueue(rowsOf(21, 23), 1, { albumArt: "/cover/b" });
  await settle();
  check("an album played after a Stop: its own title and cover on the lock screen", sameJSON(lockScreen(), ["T22", "/cover/b", "playing"]), lockScreen());
};

S.TestAnEmptyQueueTakenFromTheBridgeLeavesNothingPlaying = async () => {
  const { r, k } = await switchOutstanding({ empty: true });
  await answered(k);
  const s = r.audio.snapshot();
  check("the bridge's queue holds nothing: no track, and what played on until then stopped, its source let go, the lock screen told so",
    s.queue.length === 0 && s.index === -1 && r.el.paused && !s.playing && !r.el.getAttribute("src") && session.playbackState === "paused",
    [s.queue.length, s.index, r.el.paused, s.playing, r.el.getAttribute("src"), session.playbackState]);
  const since = soFar(r);
  r.audio.enqueue([flac(7)]);
  await settle();
  stoppedAt(r, 7, since, "a track added then");
};

S.TestAnAddAtNoTrackLeavesASwitchToThisBrowserToPlay = async () => {
  const { r, k } = await switchOutstanding({ pick: false });
  session.handlers.stop();
  k.p = r.out.pick("browser");
  await settle();
  const since = soFar(r);
  r.audio.enqueue([flac(7)]);
  await settle();
  stoppedAt(r, 7, since, "a track added at no track while the switch is outstanding");
  await answered(k);
  const s = r.audio.snapshot();
  check("the switch then takes the bridge's queue and plays it, the add no action of the reader's", heard(r).at(-1) === 9 && s.queue.length === 1 && s.track?.path === "Album/09.flac" && !r.el.paused,
    [heard(r), s.queue.length, s.track?.path, r.el.paused]);
};

const name = scenarioName;
if (!S[name]) {
  R.fail.push({ name: "scenario", detail: `no scenario ${name}` });
} else {
  try {
    await S[name]();
  } catch (e) {
    R.fail.push({ name: "threw", detail: String(e && e.stack || e) });
  }
}
console.log(JSON.stringify(R));
process.exit(0);
