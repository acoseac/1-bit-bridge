// The player's lists under node (B1021 PR 3a): the SHIPPED boot.js, which
// boots the player as a page does, and views.js's lists, over a page model,
// driven scenario by scenario. Each scenario reports named checks, as
// bar_harness.mjs's do; player_output_list_test.go runs one scenario a test.
//
//   node list_harness.mjs <player module directory URL> <scenario> [app.js boost script] [app.js controls script] [page file] [song keys file]
//
// The model: a session history (entries of a state and a URL; a push drops
// the entries ahead; go and back dispatch popstate after a turn); the
// window's scroll, clamped to the document's height, its scroll events
// delivered as settle() runs; each list row's box from its index (a column
// count and a row height the case sets, the list's top, less the scroll),
// the list's height its rows' capped by its max-height, then raised to its
// min-height, and an
// element's box where a case lays one out (its `box`); the pinned edge the
// list's rows carry as their scroll-margin-top; a pointer's capture recorded
// on the element that takes it (its `captures`); an
// IntersectionObserver that answers when the sentinel is within its margin;
// a ResizeObserver that tells the bar's height as it changes (the page's on
// Now Playing, the docked bar's elsewhere), and an inline style that keeps
// what is set on it;
// requestAnimationFrame queued and run by settle(); the shell's elements by
// id; every timer of 50 ms or more held until the case advances the clock
// (the filter's pause, the place writer's 500 ms); and a fetch that answers
// the list endpoints by offset, limit, sort and q from a generated library,
// each first page with its rail's kind and buckets.
// What boot.js needs to import and boot and is not a list's is stubbed: the
// audio element, paused until a play and recording every play, pause and load
// (Media), navigator.mediaSession, the bridge player's GET now (no player
// offered, unless a case holds it or offers one, bridgeNow, with its queue),
// and the detail pages' answers: an album's, a playlist's and a smart mix's
// (their rows where a case sets them, else none), an artist's and a search's
// albums.
// A folder's level and a key's tracks, where a case sets their rows, are
// answered in pages as the server answers them, by a cursor's presence
// (browse), each request's address kept as the page wrote it (its `url` on the
// log), since a decoded query hides a blank written as a plus; and a case can
// stand a folder's two lists one under the other, each with its foot
// (layout's `stacked`). A case can
// load an operator page in place of a player page (rig's `operator`), which
// holds the dashboard's Camelot wheel where the case gives its counts
// (wheelCounts). A full page load the page asks for, through location.assign
// or location.href, is recorded and loads nothing (loads). A reload keeps the
// tab's history and its session and local storage and makes everything else anew, the
// modules from a copy of their directory, since node evaluates a module once
// per URL.
// A <dialog> is drawn only while it is open, over a page that is inert then
// (Dialog).
// The focus as a browser keeps it: a focused element taken out of the document,
// or a focused control disabled, leaves it on the body, telling nothing; focus()
// moves it only to an element not disabled with a box, a focusin telling the
// landing; an element's boxes
// (getClientRects) none while it or an ancestor is hidden, a case folds it, or
// player.css hides it under the view's name on Now Playing (styleHides); a
// data- attribute and its dataset entry one. A POST and a GET a case sets an
// answer for (posts, gets) are answered by it, a POST's JSON body on the
// request's log entry. A script after the boost router, where its Go test hands one over, is
// app.js's setDisabled and its publication on window, run before boot.js as
// app.js runs before it on a page.
// The page file, where a case's Go test hands one over (backlog B1998), is a
// page the console's own server rendered, read as data: layout.html's inline
// script, the header and main's children as trees, the sprite's ids, and each
// rule of the two stylesheets that says whether an element is drawn or clipped,
// with its @media query. The document is then built from that markup and not by
// hand, the inline script runs before any module, as on a page load, an
// element's boxes follow the stylesheets, and the window answers matchMedia by
// a width the case sets (resize).
// The song keys file, where a case's Go test hands one over (B2040), is the
// table of paths and keys that the Go tests hold manifest.SongKey to.

import { cpSync, mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import vm from "node:vm";

const [, , dirURL, scenarioName, boostScript, controlsScript, pageFile, songKeysFile] = process.argv;
const PAGE = pageFile ? JSON.parse(readFileSync(pageFile, "utf8")) : null;
const R = { pass: [], fail: [] };
const check = (name, cond, detail) => {
  if (cond) R.pass.push(name);
  else R.fail.push({ name, detail: detail === undefined ? "" : JSON.stringify(detail) });
};
const realTimeout = globalThis.setTimeout;
const realClear = globalThis.clearTimeout;
const turn = () => new Promise((r) => realTimeout(r, 0));

// ---- Selectors, as far as the modules, app.js and the stylesheets' readable rules ask ----

function simple(s) {
  const t = { tag: null, id: null, cls: [], attrs: [], not: [], root: false };
  let rest = s;
  const tag = /^[a-zA-Z][\w-]*/.exec(rest);
  if (tag) { t.tag = tag[0].toUpperCase(); rest = rest.slice(tag[0].length); }
  while (rest) {
    let m;
    if ((m = /^#([\w-]+)/.exec(rest))) t.id = m[1];
    else if ((m = /^\.([\w-]+)/.exec(rest))) t.cls.push(m[1]);
    else if ((m = /^\[([\w-]+)(?:="([^"]*)")?\]/.exec(rest))) t.attrs.push([m[1], m[2]]);
    else if ((m = /^:not\(([^()]+)\)/.exec(rest))) t.not.push(simple(m[1]));
    else if ((m = /^:root(?![\w-])/.exec(rest))) t.root = true;
    else throw new Error(`the model reads no selector ${s}`);
    rest = rest.slice(m[0].length);
  }
  return (n) => n instanceof El && (!t.tag || n.tagName === t.tag) && (!t.id || n.attrs.id === t.id) &&
    t.cls.every((c) => n.classList.contains(c)) && t.attrs.every(([k, v]) => (v === undefined ? k in n.attrs : n.attrs[k] === v)) &&
    !t.not.some((x) => x(n)) && (!t.root || n === doc?.documentElement);
}
const compiled = new Map();
function matcher(sel) {
  if (!compiled.has(sel)) {
    // Each alternative's compounds, each with whether a ">" stands before it.
    const alts = sel.split(",").map((a) => {
      const parts = [];
      let child = false;
      for (const w of a.replace(/>/g, " > ").trim().split(/\s+/)) {
        if (w === ">") child = true;
        else { parts.push({ is: simple(w), child }); child = false; }
      }
      return parts;
    });
    const meets = (n, parts, k) => {
      if (!parts[k].is(n)) return false;
      if (k === 0) return true;
      for (let x = n.parentNode; x; x = parts[k].child ? null : x.parentNode) if (meets(x, parts, k - 1)) return true;
      return false;
    };
    compiled.set(sel, (n) => alts.some((parts) => meets(n, parts, parts.length - 1)));
  }
  return compiled.get(sel);
}

// ---- Elements ----

let doc = null;
const bubbling = new Set(["click", "keydown", "input", "change", "pointerdown", "submit", "focusin"]);
// A MutationObserver as far as the bar asks one: an observed element's
// children changing tells its observer after a turn, once a turn.
const mutationObservers = [];
globalThis.MutationObserver = class {
  constructor(cb) { this.cb = cb; this.targets = new Set(); mutationObservers.push(this); }
  observe(t) { this.targets.add(t); }
  disconnect() { this.targets.clear(); }
};
function mutated(n) {
  for (const o of mutationObservers) {
    if (!o.targets.has(n) || o.queued) continue;
    o.queued = true;
    realTimeout(() => { o.queued = false; o.cb([{ type: "childList", target: n }], o); }, 0);
  }
}

// listenOn keeps a node's listener for the capture phase (true, or
// { capture: true }) apart from its others, for fire to run first.
function listenOn(n, t, fn, o) {
  const k = o === true || o?.capture ? "capturing" : "listeners";
  ((n[k] ||= {})[t] ||= []).push(fn);
}
function unlistenOn(n, t, fn) {
  for (const k of ["capturing", "listeners"]) if (n[k]?.[t]) n[k][t] = n[k][t].filter((x) => x !== fn);
}

// A dataset key's data- attribute, and an attribute's key, as a browser maps them.
const dataAttr = (k) => `data-${String(k).replace(/[A-Z]/g, (c) => `-${c.toLowerCase()}`)}`;
const dataKey = (a) => a.slice(5).replace(/-(\w)/g, (_, c) => c.toUpperCase());

class El {
  constructor(tag) {
    this.tagName = String(tag).toUpperCase();
    this.children = []; this.parentNode = null; this.attrs = {}; this.listeners = {}; this.capturing = {};
    this.className = ""; this.own = ""; this.value = ""; this.selectionStart = 0;
    // What a script sets through dataset is its data- attribute too, so a
    // selector finds it (setDisabled's data-refocus).
    this.dataset = new Proxy({}, {
      set: (o, k, v) => { o[k] = String(v); this.attrs[dataAttr(k)] = String(v); return true; },
      deleteProperty: (o, k) => { delete o[k]; delete this.attrs[dataAttr(k)]; return true; },
    });
    // An inline style keeps what is set on it, a custom property included (the
    // root's --np-bar-h, which the bar's ResizeObserver writes).
    this.style = { setProperty(k, v) { this[k] = String(v); }, removeProperty(k) { delete this[k]; }, getPropertyValue(k) { return this[k] ?? ""; } };
    const self = this;
    this.classList = {
      add: (...c) => { for (const x of c) if (!self.classList.contains(x)) self.className = `${self.className} ${x}`.trim(); },
      remove: (...c) => { self.className = self.className.split(/\s+/).filter((x) => x && !c.includes(x)).join(" "); },
      toggle: (c, on) => { const want = on === undefined ? !self.classList.contains(c) : !!on; if (want) self.classList.add(c); else self.classList.remove(c); return want; },
      contains: (c) => self.className.split(/\s+/).includes(c),
    };
  }
  get id() { return this.attrs.id || ""; }
  set id(v) { this.attrs.id = String(v); }
  get disabled() { return "disabled" in this.attrs; }
  // A focused control disabled leaves the focus on the body, as a browser's
  // focus fixup does (app.js's setDisabled says so, measured).
  set disabled(v) {
    if (!v) { delete this.attrs.disabled; return; }
    this.attrs.disabled = "";
    if (doc && doc.activeElement === this) doc.activeElement = doc.body;
  }
  get hidden() { return "hidden" in this.attrs; }
  set hidden(v) { if (v) this.attrs.hidden = ""; else delete this.attrs.hidden; }
  get href() { return this.attrs.href === undefined ? "" : new URL(this.attrs.href, "http://x/").href; }
  set href(v) { this.setAttribute("href", v); }
  get target() { return this.attrs.target || ""; }
  get title() { return this.attrs.title || ""; }
  set title(v) { this.attrs.title = String(v); }
  // Its own words, then its children's: a child added after them leaves them.
  get textContent() { return this.own + this.children.map((c) => c.textContent).join(""); }
  set textContent(v) { for (const c of [...this.children]) this.removeChild(c); this.own = String(v); }
  setAttribute(k, v) {
    this.attrs[k] = String(v);
    if (k === "class") this.className = String(v); // an SVG's, which a script names no other way
    if (k.startsWith("data-")) this.dataset[dataKey(k)] = String(v);
  }
  getAttribute(k) { return k in this.attrs ? this.attrs[k] : null; }
  removeAttribute(k) {
    delete this.attrs[k];
    if (k.startsWith("data-")) delete this.dataset[dataKey(k)];
  }
  hasAttribute(k) { return k in this.attrs; }
  get attributes() { return Object.entries(this.attrs).map(([name, value]) => ({ name, value })); }
  appendChild(c) {
    if (c.tagName === "#FRAGMENT") { for (const x of [...c.children]) this.appendChild(x); return c; }
    if (c.parentNode) c.parentNode.removeChild(c);
    this.children.push(c);
    c.parentNode = this;
    mutated(this);
    return c;
  }
  append(...cs) { for (const c of cs) this.appendChild(typeof c === "string" ? text(c) : c); }
  replaceChildren(...cs) { this.textContent = ""; this.append(...cs); }
  insertBefore(c, ref) {
    if (!ref) return this.appendChild(c);
    if (c.parentNode) c.parentNode.removeChild(c);
    this.children.splice(this.children.indexOf(ref), 0, c);
    c.parentNode = this;
    mutated(this);
    return c;
  }
  // A focused element taken out of the document leaves the focus on the
  // body, as a browser's focus fixup does.
  removeChild(c) {
    this.children = this.children.filter((x) => x !== c);
    c.parentNode = null;
    if (doc && c.contains(doc.activeElement)) doc.activeElement = doc.body;
    mutated(this);
    return c;
  }
  remove() { if (this.parentNode) this.parentNode.removeChild(this); }
  replaceWith(n) { const p = this.parentNode; if (p) { p.insertBefore(n, this); p.removeChild(this); } }
  get firstChild() { return this.children[0] || null; }
  get childElementCount() { return this.children.length; }
  get isConnected() { let x = this; while (x.parentNode) x = x.parentNode; return !!doc && x === doc.documentElement; }
  contains(n) { for (let x = n; x; x = x.parentNode) if (x === this) return true; return false; }
  closest(sel) { const m = matcher(sel); for (let x = this; x; x = x.parentNode) if (m(x)) return x; return null; }
  querySelector(sel) { return this.querySelectorAll(sel)[0] || null; }
  querySelectorAll(sel) {
    const m = matcher(sel);
    const out = [];
    const walk = (n) => { for (const c of n.children) { if (m(c)) out.push(c); walk(c); } };
    walk(this);
    return out;
  }
  addEventListener(t, fn, o) { listenOn(this, t, fn, o); }
  removeEventListener(t, fn) { unlistenOn(this, t, fn); }
  // fire dispatches an event at the element as a browser does: the capture
  // listeners from the window down to its parent, then its own, then, where
  // the event bubbles, its ancestors', the document's and the window's;
  // stopPropagation ends it once the listeners of the node it is at have run.
  fire(type, init = {}) {
    const ev = { type, target: this, button: 0, detail: 1, defaultPrevented: false, bubbles: bubbling.has(type), ...init };
    let stopped = false;
    ev.preventDefault = () => { ev.defaultPrevented = true; };
    ev.stopPropagation = () => { stopped = true; };
    const up = [];
    for (let n = this.parentNode; n; n = n.parentNode) up.push(n);
    if (doc) up.push(doc, win);
    const run = (n, k) => { for (const fn of [...(n[k]?.[type] || [])]) fn(ev); return stopped; };
    for (const n of [...up].reverse()) if (run(n, "capturing")) return ev;
    if (run(this, "capturing") || run(this, "listeners") || !ev.bubbles) return ev;
    for (const n of up) if (run(n, "listeners")) return ev;
    return ev;
  }
  click() { if (!this.disabled) this.fire("click", { detail: 1 }); }
  // The focus moves to an element not disabled with a box, as a browser's,
  // and its landing is told (focusin, capture listeners first); a move to the
  // body (a removal, a disable, blur()) tells nothing (CON025).
  focus() {
    if (!doc || doc.activeElement === this || this.disabled || (doc.modal && !doc.modal.contains(this)) || this.getClientRects().length === 0) return;
    doc.activeElement = this;
    this.fire("focusin");
  }
  blur() { if (doc && doc.activeElement === this) doc.activeElement = doc.body; }
  // A field's whole text selected, as a browser's select() does.
  select() { this.selectionStart = 0; this.selectionEnd = this.value.length; }
  getBoundingClientRect() { return rectOf(this); }
  // The boxes a browser lays the element out in: none while it or an
  // ancestor is hidden or out of the document, or while a case says the
  // stylesheet gives it none (`folded`, a display: none no script here
  // computes) or, with a page file, the stylesheets do (undrawn); one
  // otherwise.
  getClientRects() {
    for (let x = this; x; x = x.parentNode) if (x.hidden || x.folded || styleHides(x) || undrawn(x)) return [];
    return this.isConnected ? [rectOf(this)] : [];
  }
  setPointerCapture(id) { (this.captures ||= []).push(id); }
  releasePointerCapture(id) { (this.releases ||= []).push(id); }
  scrollIntoView() { if (isList(this)) { codeScrolls.push(["intoView", top(this)]); scrollTo(top(this) - layout.pinned); } }
  set innerHTML(h) { for (const c of [...this.children]) this.removeChild(c); if (h === "SHELL") shell(this); else if (h) operatorPage(this); }
  // The bar's rendered height, as player.css lays it out: none while hidden,
  // the page's on Now Playing, the docked bar's elsewhere (layout's barH and
  // nowBarH); any other element's none.
  get offsetHeight() {
    if (this.attrs.id !== "nowplaying" || this.getClientRects().length === 0) return 0;
    return doc.querySelector('#player-view[data-view="now"]') ? layout.nowBarH : layout.barH;
  }
  get clientWidth() { return 0; }
  get scrollWidth() { return 0; }
  load() {}
  play() { return Promise.resolve(); }
  pause() {}
  canPlayType() { return "probably"; }
}
// A <dialog> as far as the songs' menu asks one (B2040), in the browser's
// order: no box until showModal opens it, which makes the rest of the page
// inert (nothing outside takes the focus) and keeps which element had the
// focus; close gives it back there, where that still takes it, and tells
// `close` a task later; Escape tells `cancel`, and closes unless it is
// prevented.
class Dialog extends El {
  constructor() { super("dialog"); this.before = null; }
  get open() { return this.hasAttribute("open"); }
  get folded() { return !this.open; }
  showModal() {
    if (this.open) return;
    if (!this.isConnected) throw new Error("showModal of a dialog out of the document");
    this.before = doc.activeElement;
    this.setAttribute("open", "");
    doc.modal = this;
    doc.activeElement = this;
    this.fire("focusin");
  }
  close() {
    if (!this.open) return;
    this.removeAttribute("open");
    doc.modal = null;
    if (this.contains(doc.activeElement)) doc.activeElement = doc.body;
    this.before?.focus();
    this.before = null;
    realTimeout(() => this.fire("close"), 0);
  }
  escape() { if (!this.fire("cancel").defaultPrevented) this.close(); }
}
const text = (s) => { const t = new El("#text"); t.own = String(s); return t; };
// An <audio> as far as a case follows it across a navigation: paused until a
// play, its play and pause events as tasks, a play's promise settled after
// its event, as a browser orders them (audio.js takes a play event with no
// mark for the browser's own), and every play, pause and load recorded
// (calls).
class Media extends El {
  constructor(tag) {
    super(tag);
    this.paused = true; this.currentTime = 0; this.duration = NaN; this.readyState = 0; this.ended = false; this.error = null;
    this.buffered = { length: 0 }; this.volume = 1; this.calls = [];
  }
  play() {
    this.calls.push("play");
    if (!this.paused) return Promise.resolve();
    this.paused = false;
    this.readyState = 4;
    return new Promise((resolve) => realTimeout(() => { this.fire("play"); resolve(); }, 0));
  }
  pause() {
    this.calls.push("pause");
    if (!this.paused) { this.paused = true; realTimeout(() => this.fire("pause"), 0); }
  }
  load() { this.calls.push("load"); this.paused = true; this.currentTime = 0; }
}
function mk(tag, attrs = {}, ...children) {
  const n = new El(tag);
  for (const [k, v] of Object.entries(attrs)) { if (k === "class") n.className = v; else n.setAttribute(k, v); }
  n.append(...children);
  return n;
}
// grown is an element of the page file, its children with it.
const grown = (t) => (typeof t === "string" ? t : mk(t.tag, t.attrs, ...t.children.map(grown)));

// ---- The stylesheets and the window's width, with a page file (backlog B1998) ----

// The window as the page's media queries ask of it: a mouse, no touch.
const media = { width: 1440, height: 900, asked: [] };
function mediaHolds(query) {
  return !query || query.split(",").some((part) => {
    const [, none, conditions] = /^\s*(not all and )?(.*?)\s*$/.exec(part);
    return !none === conditions.split(" and ").every((c) => {
      const m = /^\((min|max)-(width|height): ([\d.]+)px\)$/.exec(c);
      if (m) return m[1] === "min" ? media[m[2]] >= Number(m[3]) : media[m[2]] <= Number(m[3]);
      if (c === "(orientation: landscape)") return media.width >= media.height;
      if (c === "(hover: hover)" || c === "(prefers-color-scheme: light)") return true;
      if (["(hover: none)", "(any-pointer: coarse)", "(prefers-color-scheme: dark)", "(prefers-reduced-motion: reduce)"].includes(c)) return false;
      throw new Error(`the window answers no condition ${c}`);
    });
  });
}
// resize gives the window another width and tells each query whose answer it
// changes, as a browser does.
async function resize(width) {
  media.width = width;
  for (const q of [...media.asked]) {
    if (q.matches === q.told) continue;
    q.told = q.matches;
    for (const fn of [...q.changes]) fn({ matches: q.told, media: q.media });
  }
  await settle();
}

// styled is the value the stylesheets' cascade gives prop on n: of the rules
// that hold at this width and select it, the heaviest's, the later of equals. A
// rule whose selector the model does not read (a pseudo-element, :hover, :has())
// is left out, but one that keys on a folded column has to be read.
const weightOf = (sel) => {
  const s = sel.replace(/\[[^\]]*\]|:root(?![\w-])/g, ".x").replace(/:not\(([^()]*)\)/g, " $1");
  const n = (re) => (s.match(re) || []).length;
  return n(/#/g) * 1e6 + n(/\./g) * 1e3 + n(/(^|[\s>])[a-zA-Z]/g);
};
const STYLE = (PAGE?.rules || []).flatMap((r) => {
  try { return [{ ...r, selects: matcher(r.sel), weight: weightOf(r.sel) }]; }
  catch (e) { if (/data-(menu|sections)|fold-btn|(menu|sections)-fold/.test(r.sel)) throw e; return []; }
});
function styled(n, prop) {
  let won = null;
  for (const r of STYLE) {
    const value = r.decl[prop];
    if (value === undefined || !mediaHolds(r.query) || !r.selects(n)) continue;
    const weight = r.weight + (value.endsWith("!important") ? 1e9 : 0);
    if (!won || weight >= won.weight) won = { weight, value: value.replace(/\s*!important$/, "") };
  }
  return won?.value;
}
const undrawn = (n) => styled(n, "display") === "none" || styled(n, "visibility") === "hidden";
// clippedAway says whether n, or what holds it, is clipped to nothing: still in
// the accessibility tree, and still in the way of the Tab key.
function clippedAway(n) {
  for (let x = n; x; x = x.parentNode) if (styled(x, "clip-path") === "inset(50%)" || (styled(x, "clip") || "").startsWith("rect(0")) return true;
  return false;
}
// contentName is n's accessible name as its content gives it: what is hidden
// from the accessibility tree or not drawn is left out, what is clipped is not,
// and an aria-label stands in for the content of the element that carries one.
// Its title, which a browser falls back on where the content gives nothing, is
// no part of it.
function contentName(n) {
  const said = (x) => {
    if (x.tagName === "#TEXT") return x.own;
    if (x.attrs["aria-hidden"] === "true" || x.hidden || undrawn(x)) return "";
    if (x.attrs["aria-label"]) return x.attrs["aria-label"];
    return x.own + x.children.map(said).join("");
  };
  return said(n).replace(/\s+/g, " ").trim();
}

// ---- Layout: the list's rows in a grid of `cols`, `rowH` tall, from `listTop` ----
//
// A page of several lists lays each from listTop, as if it were alone, unless a
// case stacks them (`stacked`), where the place of a row in the second follows
// the first's height: a folder's folders, their foot, then its tracks.

const layout = { cols: 5, rowH: 200, listTop: 400, tail: 300, pageH: 1600, pinned: 65, innerHeight: 800, barH: 112, nowBarH: 667, stacked: false, footH: 60 };
// What player.css hides that no script here computes and a case reads: on Now
// Playing, the shell's sections, its search field and its toolbar, and the
// bar's More, its opener and the button beside it (its rule `:is(.player-nav,
// .player-search, .player-toolbar, .np-more, .np-open, .np-expand) { display:
// none }` under the view's name), so the boxes route() and the bar ask for
// follow the view's name.
const NOW_HIDES = ["player-nav", "player-search", "player-toolbar", "np-more", "np-open", "np-expand"];
const styleHides = (n) => NOW_HIDES.some((c) => n.classList.contains(c)) && !!doc?.querySelector('#player-view[data-view="now"]');
let sy = 0;
let pendingScroll = false;
const codeScrolls = [];
const isList = (n) => n.isConnected && (n.classList.contains("grid") || n.classList.contains("rows")) && !!n.closest("#player-view");
const listEl = () => doc?.getElementById("player-view")?.querySelectorAll(".grid, .rows").find(isList) || null;
const listHeight = (c) => Math.max(Math.min(Math.ceil(c.children.length / layout.cols) * layout.rowH, parseFloat(c.style.maxHeight) || Infinity), parseFloat(c.style.minHeight) || 0);
// stackedAt is where n begins in a stack of the view's lists, or, with none,
// where the stack ends: each list its height, each button under one its foot's
// (footH). What stands over the first list is listTop's.
function stackedAt(n = null) {
  let y = layout.listTop;
  let listed = false;
  for (const x of doc.getElementById("player-view").querySelectorAll(".grid, .rows, button")) {
    if (x === n) return y;
    if (isList(x)) { listed = true; y += listHeight(x); }
    else if (listed) y += layout.footH;
  }
  return y;
}
const top = (c) => (layout.stacked ? stackedAt(c) : layout.listTop);
const docHeight = () => { const c = listEl(); return !c ? layout.pageH : (layout.stacked ? stackedAt() : layout.listTop + listHeight(c)) + layout.tail; };
const maxScroll = () => Math.max(0, docHeight() - layout.innerHeight);
function scrollTo(y) {
  const v = Math.max(0, Math.min(Math.round(y), maxScroll()));
  if (v !== sy) { sy = v; pendingScroll = true; }
}
const zero = { top: 0, bottom: 0, left: 0, right: 0, width: 0, height: 0, x: 0, y: 0 };
function rectOf(n) {
  if (n.box) return n.box();
  const c = n.parentNode && isList(n.parentNode) ? n.parentNode : null;
  if (c) {
    const t = top(c) + Math.floor(c.children.indexOf(n) / layout.cols) * layout.rowH - win.scrollY;
    return { ...zero, top: t, bottom: t + layout.rowH, y: t, height: layout.rowH, width: 100, right: 100 };
  }
  if (isList(n)) { const t = top(n) - win.scrollY; return { ...zero, top: t, y: t, bottom: t + listHeight(n), height: listHeight(n) }; }
  if (n.classList.contains("sentinel") && n.isConnected) {
    const c2 = listEl();
    const t = layout.listTop + (c2 ? listHeight(c2) : 0) - win.scrollY;
    return { ...zero, top: t, y: t, bottom: t + 1, height: 1 };
  }
  return { ...zero };
}

// ---- The window, its history and its location ----

const H = { entries: [], index: 0, pushes: 0, replaces: 0, gos: [] };
// The address of each full page load the page asked for, by either way.
const loads = [];
const loc = {
  origin: "http://x", hash: "", pathname: "/", search: "",
  get href() { return `http://x${this.pathname}${this.search}`; },
  set href(h) { loads.push(String(h)); },
  assign(h) { loads.push(String(h)); },
};
function setURL(url) {
  const u = new URL(String(url), "http://x/");
  loc.pathname = u.pathname;
  loc.search = u.search;
}
const here = () => H.entries[H.index];
const history = {
  get state() { return here().state; },
  get length() { return H.entries.length; },
  scrollRestoration: "auto",
  pushState(state, _t, url) {
    H.pushes += 1;
    H.entries.splice(H.index + 1);
    H.entries.push({ state: structuredClone(state), url: new URL(String(url), loc.href).pathname + new URL(String(url), loc.href).search });
    H.index += 1;
    setURL(here().url);
  },
  replaceState(state, _t, url) {
    H.replaces += 1;
    const next = url === undefined || url === null ? here().url : new URL(String(url), loc.href).pathname + new URL(String(url), loc.href).search;
    H.entries[H.index] = { state: structuredClone(state), url: next };
    setURL(next);
  },
  go(n) {
    H.gos.push(n);
    realTimeout(() => {
      const to = H.index + n;
      if (to < 0 || to >= H.entries.length || n === 0) return;
      H.index = to;
      setURL(here().url);
      win.dispatchEvent({ type: "popstate", state: here().state });
    }, 0);
  },
  back() { this.go(-1); },
  forward() { this.go(1); },
};
const win = {
  listeners: {},
  capturing: {},
  addEventListener(t, fn, o) { listenOn(this, t, fn, o); },
  removeEventListener(t, fn) { unlistenOn(this, t, fn); },
  dispatchEvent(e) { for (const fn of [...(this.capturing[e.type] || []), ...(this.listeners[e.type] || [])]) fn(e); return true; },
  get scrollY() { if (sy > maxScroll()) { sy = maxScroll(); pendingScroll = true; } return sy; },
  get pageYOffset() { return this.scrollY; },
  get innerHeight() { return layout.innerHeight; },
  innerWidth: 390,
  scrollTo(a, b) { const y = typeof a === "object" ? a.top : b; codeScrolls.push(["scrollTo", y]); scrollTo(y); },
  location: loc,
  history,
};
// With a page file the window answers media queries, and keeps each one asked,
// what it last answered and who listens to it.
if (PAGE) win.matchMedia = (q) => {
  const list = {
    media: q, changes: [], get matches() { return mediaHolds(q); },
    addEventListener(_type, fn) { this.changes.push(fn); },
    removeEventListener(_type, fn) { this.changes = this.changes.filter((x) => x !== fn); },
  };
  list.told = list.matches;
  media.asked.push(list);
  return list;
};
globalThis.window = win;
globalThis.location = loc;
globalThis.history = history;
globalThis.getComputedStyle = (n) => ({ scrollMarginTop: isList(n) ? `${layout.pinned}px` : "0px", position: "static" });
const store = new Map();
globalThis.sessionStorage = {
  getItem: (k) => (store.has(k) ? store.get(k) : null),
  setItem: (k, v) => { store.set(k, String(v)); },
  removeItem: (k) => { store.delete(k); },
};
// Local storage (B1276): a Map of its own, kept across a reload as the session
// store is; localRefuses.get, .set or .remove makes getItem, setItem or
// removeItem throw, as a browser that keeps nothing for the page can: for every
// key where it is true, for one where it names it.
const localStore = new Map();
const localRefuses = { get: false, set: false, remove: false };
const refusal = (call) => Object.assign(new Error(`${call} refused`), { name: "SecurityError" });
const localAsk = (call, k) => { if (localRefuses[call] === true || localRefuses[call] === k) throw refusal(`${call}Item`); };
globalThis.localStorage = {
  getItem: (k) => { localAsk("get", k); return localStore.has(k) ? localStore.get(k) : null; },
  setItem: (k, v) => { localAsk("set", k); localStore.set(k, String(v)); },
  removeItem: (k) => { localAsk("remove", k); localStore.delete(k); },
};
const session = { handlers: {}, metadata: undefined, playbackState: "", setActionHandler(a, fn) { this.handlers[a] = fn; }, setPositionState() {} };
Object.defineProperty(globalThis, "navigator", { value: { mediaSession: session }, configurable: true, writable: true });
globalThis.MediaMetadata = class { constructor(m) { Object.assign(this, m); } };
globalThis.setInterval = () => 0;
globalThis.clearInterval = () => {};

// ---- Frames, the observer and the clock ----

const frames = [];
globalThis.requestAnimationFrame = (f) => { frames.push(f); return frames.length; };
globalThis.cancelAnimationFrame = () => {};
const observers = new Set();
globalThis.IntersectionObserver = class {
  constructor(cb, o = {}) { this.cb = cb; this.margin = parseInt(o.rootMargin, 10) || 0; this.targets = new Map(); observers.add(this); }
  observe(t) { this.targets.set(t, undefined); }
  disconnect() { this.targets.clear(); observers.delete(this); }
  check() {
    let fired = false;
    for (const [t, last] of this.targets) {
      const now = t.isConnected && rectOf(t).top < layout.innerHeight + this.margin;
      if (now !== last) { this.targets.set(t, now); this.cb([{ isIntersecting: now, target: t }]); fired = true; }
    }
    return fired;
  }
};
// A ResizeObserver as far as the bar asks one: each observed element's height
// (offsetHeight), or a case's box of it, told to its observer at its first look and at each look that
// finds it changed, grown or shrunk, as a browser tells it at its next
// rendering step; settle() looks.
const resizeObservers = new Set();
globalThis.ResizeObserver = class {
  constructor(cb) { this.cb = cb; this.heights = new Map(); resizeObservers.add(this); }
  observe(t) { this.heights.set(t, undefined); resizeObservers.add(this); }
  disconnect() { this.heights.clear(); resizeObservers.delete(this); }
  check() {
    let told = false;
    for (const [t, last] of this.heights) {
      const h = t.box ? JSON.stringify(t.box()) : t.offsetHeight;
      if (h === last) continue;
      this.heights.set(t, h);
      this.cb([{ target: t, contentRect: { height: h } }], this);
      told = true;
    }
    return told;
  }
};
let clock = 0;
let timerSeq = 1e6;
const held = new Map();
globalThis.setTimeout = (fn, ms, ...a) => {
  if (!(ms >= 50)) return realTimeout(fn, ms, ...a);
  timerSeq += 1;
  held.set(timerSeq, { fn, at: clock + ms, a });
  return timerSeq;
};
globalThis.clearTimeout = (id) => { if (!held.delete(id)) realClear(id); };
// advance moves the held clock, firing each timer due by then in its order.
async function advance(ms) {
  const end = clock + ms;
  for (;;) {
    const due = [...held.entries()].filter(([, t]) => t.at <= end).sort((x, y) => x[1].at - y[1].at)[0];
    if (!due) break;
    held.delete(due[0]);
    clock = due[1].at;
    due[1].fn(...due[1].a);
    await settle();
  }
  clock = end;
  await settle();
}
let inflight = 0;
// settle runs what the page has queued until nothing is left: tasks,
// scroll events, frames and the observer's answers.
async function settle() {
  for (let i = 0; i < 400; i++) {
    for (let k = 0; k < 4; k++) await turn();
    let did = false;
    if (pendingScroll) { pendingScroll = false; win.dispatchEvent({ type: "scroll" }); did = true; }
    if (frames.length) { for (const f of frames.splice(0)) f(0); did = true; }
    for (const o of [...observers]) if (o.check()) did = true;
    for (const o of [...resizeObservers]) if (o.check()) did = true;
    if (!did && inflight === 0) return;
  }
}

// ---- The library and the console's list endpoints ----

const LETTERS = "ABCDEFGHIJKLMNOPQRSTUVWXYZ";
const hex = (n) => n.toString(16).padStart(16, "0");
const fold = (s) => s.replace(/^the /i, "").normalize("NFD").replace(/\p{M}/gu, "").toUpperCase().replace(/[^\p{L}\p{N}]/gu, "");
const SNAP = "2026-11-26T08:00:00Z";
// tracks are the rows of an album, a playlist or a mix by its id, which its
// detail answers, keys the tracks of a key by its wheel code, and levels a
// folder's own folders and tracks by its path (each none unless a case sets
// them).
const lib = { albums: [], artists: [], genres: [], composers: [], playlists: [], mixes: [], tracks: new Map(), keys: new Map(), levels: new Map() };
function library(o = {}) {
  const n = { albums: 1400, artists: 400, genres: 80, composers: 80, playlists: 6, mixes: 12, ...o };
  lib.tracks = new Map();
  lib.albums = Array.from({ length: n.albums }, (_, i) => ({
    id: hex(i + 1), title: `${LETTERS[i % 26]} Album ${String(i).padStart(4, "0")}`,
    albumArtist: i % 50 === 7 ? "The Brass Lanterns" : `Artist ${String(i % n.artists).padStart(3, "0")}`,
    artistId: hex(0x10000 + (i % n.artists)), year: 1950 + (i % 70), addedAt: n.albums - i, genre: i % n.genres,
  }));
  lib.artists = Array.from({ length: n.artists }, (_, j) => ({
    id: hex(0x10000 + j), name: `${LETTERS[j % 26]} Artist ${String(j).padStart(3, "0")}`, albumCount: 1, trackCount: 1,
  })).sort((x, y) => fold(x.name).localeCompare(fold(y.name)));
  lib.genres = Array.from({ length: n.genres }, (_, g) => ({ id: hex(0x20000 + g), name: `Genre ${String(g).padStart(2, "0")}`, albumCount: 3, trackCount: 1000 - g, g }));
  lib.composers = Array.from({ length: n.composers }, (_, c) => ({ id: hex(0x30000 + c), name: `${LETTERS[c % 26]} Composer ${c}`, albumCount: 2, trackCount: 2 }))
    .sort((x, y) => fold(x.name).localeCompare(fold(y.name)));
  lib.playlists = Array.from({ length: n.playlists }, (_, k) => ({ id: `p${k}`, name: `Playlist ${k}`, count: 10 }));
  lib.mixes = Array.from({ length: n.mixes }, (_, k) => ({ id: `m${k}`, name: `Mix ${k}`, count: 10 }));
}
const buckets = (rows, letter) => {
  const out = [];
  rows.forEach((r, i) => {
    const k = letter(r);
    if (out.length && out[out.length - 1].key === k) out[out.length - 1].count += 1;
    else out.push({ key: k, offset: i, count: 1 });
  });
  return out;
};
const initial = (s) => (/^[A-Z]/.test(fold(s)) ? fold(s)[0] : "#");
// An album's period of Recently Added, by its place in the list's order.
const period = (a) => { const i = parseInt(a.id, 16) - 1; return i < 100 ? "this-month" : i < 400 ? "this-year" : i < 800 ? "2025" : i < 1200 ? "2024" : "?"; };
function page(rows, q, letter, key, rail = "letters") {
  const offset = Number(q.get("offset") || 0);
  const limit = Math.min(Number(q.get("limit") || 60), 200);
  const body = { total: rows.length, offset, limit, snapshotAt: SNAP, [key]: rows.slice(offset, offset + limit) };
  if (offset === 0 && letter) Object.assign(body, { rail, buckets: buckets(rows, letter) });
  return body;
}
const named = (rows, q, ...fields) => {
  const f = fold(q.get("q") || "");
  return f ? rows.filter((r) => fields.some((x) => fold(r[x]).includes(f))) : rows;
};
// browse answers GET /api/library/browse for a level or a key a case has set,
// a page at a time, as the server does (handlers_library_browse.go): a
// cursor's presence, an empty one's too, turns its list on and leaves the
// other off, and a request with neither takes the first page of both; a page
// is 500 rows, or the request's limit, 2,000 at most; both totals are on every
// page and the subtree's on a first page alone; and a list's cursor, its last
// row's path, is there only where its page is full. The rows go by path, which
// for a name that is no UTF-8 the server orders by its bytes (`bytes`) and
// sends mangled. A total counts a level's `unlisted` tracks too, which no page
// holds.
function browse(q) {
  const code = q.get("camelot");
  const level = code ? { folders: [], tracks: lib.keys.get(code) || [] } : lib.levels.get(q.get("path") || "");
  if (!level) return { status: 404, body: { error: "not_found" } };
  // A key has no folders, and the server reads no folders' cursor for one.
  const first = !q.has("afterTrack") && (!!code || !q.has("afterFolder"));
  const limit = Number(q.get("limit")) > 0 ? Math.min(Number(q.get("limit")), 2000) : 500;
  const page = (rows, after) => (first || q.has(after) ? rows.filter((r) => (r.bytes || r.path) > (q.get(after) || "")).slice(0, limit) : []);
  const folders = page(level.folders, "afterFolder");
  const tracks = page(level.tracks, "afterTrack");
  return { body: {
    path: q.get("path") || "", folders, tracks, totalFolders: level.folders.length, totalTracks: level.tracks.length + (level.unlisted || 0), limit,
    ...(folders.length === limit ? { nextFolderCursor: folders[limit - 1].path } : {}),
    ...(tracks.length === limit ? { nextTrackCursor: tracks[limit - 1].path } : {}),
    ...(first ? { subtreeTracks: level.tracks.length + 2 * level.folders.length } : {}),
    ...(code ? { keyFilter: code, keyName: "A minor" } : {}),
  } };
}
function answer(e) {
  const q = e.query;
  const p = e.path;
  const own = (e.method === "POST" ? posts : gets).get(p);
  if (own) return own(e);
  if (e.partial) {
    const player = win.__player?.isPlayerPath(p);
    return { body: player ? "SHELL" : "OPERATOR", headers: { "X-Bridge-Active": player ? "player" : "stats", "X-Bridge-Section": player ? "player" : "server" } };
  }
  // The server's bound on q: trimmed, at most 256 bytes.
  if (p.startsWith("/api/player/") && new TextEncoder().encode((q.get("q") || "").trim()).length > 256) {
    return { status: 400, body: { error: "bad_request", message: "q is longer than 256 bytes" } };
  }
  if (p === "/api/player/albums") {
    let rows = named(lib.albums, q, "title", "albumArtist");
    if (q.get("genre")) rows = rows.filter((a) => lib.genres[a.genre]?.id === q.get("genre"));
    const sort = q.get("sort") || "recent";
    if (sort === "title") rows = [...rows].sort((x, y) => fold(x.title).localeCompare(fold(y.title)));
    if (sort === "year") rows = [...rows].sort((x, y) => y.year - x.year || x.id.localeCompare(y.id));
    const rail = { title: ["letters", (a) => initial(a.title)], year: ["years", (a) => String(a.year)], recent: ["dates", period] }[sort];
    return { body: page(rows, q, rail?.[1], "albums", rail?.[0]) };
  }
  let m;
  if ((m = /^\/api\/player\/albums\/(\w+)$/.exec(p))) {
    const a = lib.albums.find((x) => x.id === m[1]);
    return a ? { body: { album: a, tracks: structuredClone(lib.tracks.get(a.id) || []), variants: null } } : { status: 404, body: { error: "not_found" } };
  }
  if (p === "/api/player/artists") return { body: page(named(lib.artists, q, "name"), q, (a) => initial(a.name), "artists") };
  if ((m = /^\/api\/player\/artists\/(\w+)$/.exec(p))) {
    const a = lib.artists.find((x) => x.id === m[1]);
    return { body: { artist: { ...a, artistMBID: "" }, albums: lib.albums.filter((x) => x.artistId === m[1]).slice(0, manyAlbums || 3), hasImage: false, variants: null } };
  }
  if (p === "/api/player/genres") return { body: page(named(lib.genres, q, "name"), q, null, "entries") };
  if (p === "/api/player/composers") return { body: page(named(lib.composers, q, "name"), q, (c) => initial(c.name), "entries") };
  if (p === "/api/player/playlists") return { body: { collections: named(lib.playlists, q, "name"), snapshotAt: SNAP } };
  if (p === "/api/player/mixes") return { body: { enabled: true, collections: lib.mixes, snapshotAt: SNAP } };
  if ((m = /^\/api\/player\/(playlists|mixes)\/(\w+)$/.exec(p))) {
    const c = lib[m[1]].find((x) => x.id === m[2]);
    return c ? { body: { collection: c, tracks: structuredClone(lib.tracks.get(c.id) || []) } } : { status: 404, body: { error: "not_found" } };
  }
  if (p === "/api/library/browse") return browse(q);
  if (p === "/api/player/search") {
    const f = fold(q.get("q") || "");
    return { body: { albums: lib.albums.filter((a) => fold(a.title).includes(f)).slice(0, 12).map((a) => ({ id: a.id, name: a.title, detail: a.albumArtist })), artists: [], tracks: [] } };
  }
  if (p === "/api/player/favorites" && manyAlbums) return { body: { albums: lib.albums.slice(0, manyAlbums), tracks: [] } };
  if (p === "/api/playlists/deleted") return { body: { deleted: deletedNow } };
  if (p === "/api/player/sources") return { body: { sources: [{ id: "nas", name: "NAS" }] } };
  if (p === "/api/settings") return { body: { allowDelete: false } };
  // The bridge's player where a case offers one (bridgeNow): its state now
  // and its queue.
  if (bridgeNow && p === "/api/output/player/now") return { body: bridgeNow.now, headers: { "X-Bridge-Clock": SNAP } };
  if (bridgeNow && p === "/api/output/player/queue") return { body: bridgeNow.queue };
  if (p === "/api/library/space" && spaceNow) return { body: spaceNow };
  if (p.startsWith("/api/output/player")) return { status: 503, body: { error: "player_not_offered" } };
  return { status: 404, body: { error: "not_found" } };
}
const log = [];
// The bridge's player a case offers: GET now's state and GET queue's answer;
// and an answer by its path, where a case sets one, to a POST (posts) or to a
// GET (gets).
let bridgeNow = null;
const posts = new Map();
const gets = new Map();
// The rows of Recently deleted, as the bridge lists them now.
let deletedNow = [];
// What the bridge says of the library's disk (the sidebar's space meter),
// where a case sets it.
let spaceNow = null;
// manyAlbums, where a case sets it, is how many of its own albums an artist's
// detail answers (else three) and how many albums the favorites answer (else
// a 404).
// Never reset: harnessScenario gives each scenario a node process of its own.
let manyAlbums = 0;
const holds = new Map();
// hold makes the next request for path (whose query meets when, if given)
// wait until the case lets it go; a deaf hold's request answers then whatever
// its signal says, as a failure that is no abort would reach its render. A
// path has one hold at a time, and one more for each name a case gives them
// (two requests to one endpoint, both under way).
function hold(path, when = null, deaf = false, name = path) {
  let open;
  const p = new Promise((r) => { open = r; });
  holds.set(name, { path, p, when, deaf });
  return () => open();
}
const fails = new Map();
// fail makes the next request for path (whose query meets when, if given)
// answer 500.
function fail(path, when = null) { fails.set(path, when); }
globalThis.fetch = async (url, init = {}) => {
  const u = new URL(String(url), "http://x/");
  // The library browser's handlers read a query through safeQuery (query.go),
  // which keeps a plus a plus, where URLSearchParams reads it as a blank.
  const query = u.pathname === "/api/library/browse" ? new URLSearchParams(u.search.replaceAll("+", "%2B")) : u.searchParams;
  let sent = null;
  try { sent = typeof init.body === "string" ? JSON.parse(init.body) : null; } catch { /* not JSON: no body read */ }
  const e = { url: String(url), path: u.pathname, query, partial: !!init.headers?.["X-Bridge-Partial"], method: init.method || "GET", body: sent };
  log.push(e);
  const [name, gate] = [...holds].find(([, g]) => g.path === e.path && (!g.when || g.when(e.query))) || [];
  const deaf = !!gate?.deaf;
  if (gate) {
    holds.delete(name);
    await new Promise((resolve, reject) => {
      gate.p.then(resolve);
      if (!deaf) init.signal?.addEventListener?.("abort", () => reject(Object.assign(new Error("aborted"), { name: "AbortError" })));
    });
  }
  inflight += 1;
  await turn();
  inflight -= 1;
  if (init.signal?.aborted && !deaf) throw Object.assign(new Error("aborted"), { name: "AbortError" });
  const failed = fails.has(e.path) && (!fails.get(e.path) || fails.get(e.path)(e.query)) && fails.delete(e.path);
  const { status = 200, body = null, headers = {} } = failed ? { status: 500, body: { error: "internal", message: "The list could not be read." } } : answer(e);
  const lower = Object.fromEntries(Object.entries(headers).map(([k, v]) => [k.toLowerCase(), v]));
  return {
    ok: status >= 200 && status < 300, status, statusText: "", redirected: false,
    headers: { get: (n) => lower[n.toLowerCase()] ?? null },
    json: async () => body, text: async () => String(body),
  };
};
const listGets = (path) => log.filter((e) => e.path === path && !e.partial);

// ---- The page ----

let sized = () => {}; // a case's, handed the list of sections of each shell a page file gives
let pageSeed = {}; // what the server writes into the page (a demo bridge's says so)
// shell builds templates/player.html's mount points inside main, or, with a
// page file, the page's own.
function shell(main) {
  if (PAGE) { main.append(...PAGE.shell.map(grown)); sized(main.querySelector("#player-sections")); return; }
  const seed = mk("script", { type: "application/json", id: "player-seed" });
  seed.textContent = JSON.stringify(pageSeed);
  main.append(seed,
    mk("div", { id: "player-root", class: "player", "data-booting": "1" },
      mk("div", { class: "player-nav" }, mk("nav", { id: "player-sections" })),
      mk("div", { class: "player-main" },
        mk("form", { id: "player-search-form", class: "player-search" }, mk("input", { id: "player-search-input", type: "search" })),
        mk("nav", { id: "player-crumb", class: "player-crumb" }),
        mk("h1", { id: "player-title", class: "player-title" }, "Library"),
        mk("div", { id: "player-toolbar", class: "player-toolbar" }),
        mk("div", { id: "player-view", class: "player-view" }))),
    mk("p", { id: "player-live" }));
}

// operatorPage builds an operator page inside main: its heading alone and,
// where a case gives its counts by key (wheelCounts), what
// templates/dashboard.html holds for the Camelot wheel.
let wheelCounts = null;
function operatorPage(main) {
  main.append(mk("h1", {}, "Stats"));
  if (!wheelCounts) return;
  const data = mk("script", { type: "application/json", id: "key-coverage-data" });
  data.textContent = JSON.stringify(wheelCounts);
  main.append(mk("div", { id: "camelot-wheel", "data-label": "Camelot wheel" }), mk("div", { id: "camelot-readout" }), data);
}

// rig opens the page at path and boots the shipped player there, as a page
// load does: one entry, its state null (or `state`, an entry an older build
// recorded); with `operator`, an operator page, whose main holds no player
// shell, is the page loaded. app.js's boost router, where a case is given it,
// adds its click listener after boot.js's, as a page load's scripts do now:
// boot.js's module runs as it loads and the router waits for
// DOMContentLoaded; with `routerFirst` it adds it before, the order nothing
// but that load order rules out. app.js's setDisabled, where a case is given
// it, is published before boot.js runs.
async function rig(path = "/albums", o = {}) {
  library(o.library);
  Object.assign(layout, o.layout || {});
  H.entries = [{ state: o.state ?? null, url: path }];
  H.index = 0;
  setURL(path);
  makePage(!!o.operator);
  if (o.output) store.set("bridge-player-output", o.output);
  const nowHeld = o.holdNow ? hold("/api/output/player/now") : null;
  const router = () => vm.runInThisContext(readFileSync(boostScript, "utf8"), { filename: "app-boost.js" });
  if (boostScript && o.routerFirst) router();
  if (controlsScript) vm.runInThisContext(readFileSync(controlsScript, "utf8"), { filename: "app-controls.js" });
  const views = await import(new URL("views.js", dirURL));
  await import(new URL("boot.js", dirURL));
  if (boostScript && !o.routerFirst) router();
  await settle();
  return { views, nowHeld };
}

// reload loads the page again where it stands, as a browser's reload does:
// the tab's history (its entries and their states) and its session and local
// storage stay; the document, the window's listeners, the timers, the frames, the
// observers and every module are made anew, the modules from a copy of their
// directory; with `holdNow`, the new page's GET now is held as rig's is.
const copies = [];
process.on("exit", () => { for (const d of copies) rmSync(d, { recursive: true, force: true }); });
async function reload(o = {}) {
  await settle();
  for (const k of Object.keys(win.listeners)) delete win.listeners[k];
  for (const k of Object.keys(win.capturing)) delete win.capturing[k];
  held.clear();
  frames.length = 0;
  observers.clear();
  resizeObservers.clear();
  holds.clear();
  mutationObservers.length = 0;
  const nowHeld = o.holdNow ? hold("/api/output/player/now") : null;
  media.asked.length = 0;
  sy = 0;
  pendingScroll = false;
  setURL(here().url);
  makePage();
  const tmp = mkdtempSync(join(tmpdir(), "list-harness-"));
  copies.push(tmp);
  cpSync(fileURLToPath(dirURL), join(tmp, "player"), { recursive: true });
  const dir = pathToFileURL(join(tmp, "player") + "/");
  await import(new URL("views.js", dir));
  await import(new URL("boot.js", dir));
  await settle();
  return { nowHeld };
}

// makePage builds the document a player page loads into: the shell's
// header, main and the player's mount points; an operator page's main holds
// what operatorPage builds. With a page file the header is the page's own, and
// its inline script runs once the document is there, before any module.
function makePage(operator = false) {
  const html = new El("html");
  const body = new El("body");
  html.appendChild(body);
  const main = mk("main");
  body.append(PAGE ? grown(PAGE.header) : mk("header", { class: "sidebar" },
    mk("button", { id: "nav-toggle", class: "nav-toggle", type: "button", "aria-controls": "sidebar-drawer", "aria-expanded": "false", "aria-label": "Menu" }),
    mk("nav", { id: "primary-nav" }, mk("a", { href: "/stats", "data-tab": "stats" }, "Stats"), mk("a", { href: "/albums", "data-tab": "player" }, "Browse"))), main);
  if (operator) operatorPage(main);
  else shell(main);
  doc = {
    documentElement: html, body, activeElement: body, listeners: {}, visibilityState: "visible", title: "",
    createElement: (tag) => (tag === "dialog" ? new Dialog() : String(tag).toLowerCase() === "audio" ? new Media(tag) : new El(tag)),
    createElementNS: (_ns, tag) => new El(tag),
    createTextNode: text,
    createDocumentFragment: () => new El("#fragment"),
    getElementById: (id) => html.querySelectorAll(`#${id}`)[0] || null,
    // Nothing is under a point unless a case says what is.
    elementFromPoint: () => null,
    querySelector: (sel) => html.querySelector(sel),
    querySelectorAll: (sel) => html.querySelectorAll(sel),
    capturing: {},
    addEventListener(t, fn, o) { listenOn(this, t, fn, o); },
    removeEventListener(t, fn) { unlistenOn(this, t, fn); },
  };
  Object.defineProperty(html, "scrollHeight", { get: docHeight });
  globalThis.document = doc;
  if (PAGE) vm.runInThisContext(PAGE.inline, { filename: "layout-inline.js" });
}

// The rows of the list on screen, and what the reader sees of them.
const rows = () => listEl()?.children || [];
const titleOf = (n) => (n?.querySelector(".tile-title") || n?.querySelector(".row-title"))?.textContent || "";
function topRow() {
  const rs = rows();
  for (let i = 0; i < rs.length; i++) {
    const r = rectOf(rs[i]);
    if (r.bottom > layout.pinned) return { title: titleOf(rs[i]), delta: r.top - layout.pinned };
  }
  return null;
}
// loadThrough scrolls the reader to the list's foot until row n is loaded.
async function loadThrough(n) {
  for (let i = 0; i < 200 && rows().length <= n; i++) {
    scrollTo(docHeight());
    await settle();
  }
}
// readerAt scrolls the reader so the list's row n stands delta below the
// pinned edge, as a reader's fling leaves it.
async function readerAt(n, delta) {
  await loadThrough(n);
  // Again once the observer has paged on below a scroll the list's end cut.
  const y = layout.listTop + Math.floor(n / layout.cols) * layout.rowH - layout.pinned - delta;
  for (let i = 0; i < 4 && win.scrollY !== y; i++) {
    scrollTo(y);
    await settle();
  }
}
const tile = (n) => rows()[n].closest("a") || rows()[n];
const crumb = (label) => doc.getElementById("player-crumb").querySelectorAll("a").find((a) => a.textContent === label);
const field = () => doc.getElementById("player-view").querySelector(".list-filter");
const viewText = () => doc.getElementById("player-view").textContent;
const button = (words) => doc.getElementById("player-view").querySelectorAll("button").find((b) => b.textContent === words);
async function navigate(n) { n.fire("click", { detail: 1 }); await settle(); }
async function back() { history.back(); await settle(); }
async function forward() { history.forward(); await settle(); }
async function type(input, s) {
  for (const ch of s) {
    input.value += ch;
    input.selectionStart = input.value.length;
    input.fire("input");
    await advance(100);
  }
}
const title = () => doc.getElementById("player-title").textContent;
const same = (a, b) => JSON.stringify(a) === JSON.stringify(b);

// ---- Scenarios ----

const S = {};

S.TestBackReturnsTheAlbumListToItsPlace = async () => {
  await rig("/albums");
  await readerAt(150, -37);
  const before = topRow();
  check("the reader's top row is album 150, 37px under the edge", before?.title === "U Album 0150" && before.delta === -37, before);
  await navigate(tile(150));
  check("its tile opens the album", title() === "U Album 0150" && location.pathname.startsWith("/album/"), [title(), location.pathname]);
  const asked = log.length;
  const scrolls = codeScrolls.length;
  await back();
  const after = topRow();
  check("Back: row 150 is the top row again, at its delta", same(after, before), [after, before]);
  check("the window starts at the list's first row", titleOf(rows()[0]) === "A Album 0000", titleOf(rows()[0]));
  check("rows 0 to 150 are loaded", rows().length >= 151, rows().length);
  const gets = listGets("/api/player/albums").filter((e) => log.indexOf(e) >= asked);
  check("the restore asks pages of 200 from 0", gets[0]?.query.get("offset") === "0" && gets[0]?.query.get("limit") === "200", gets.map((e) => e.query.toString()));
  check("one list scroll", codeScrolls.length - scrolls === 1, codeScrolls.slice(scrolls));

  // A place at row 199 of one column, more rows behind it: the rows below it
  // are loaded before the one scroll, and it stands after the observer pages on.
  layout.cols = 1;
  await readerAt(199, -12);
  const deep = topRow();
  check("the reader's top row is album 199, 12px under the edge", deep?.title === "R Album 0199" && deep.delta === -12, deep);
  await navigate(tile(199));
  const scrolls2 = codeScrolls.length;
  await back();
  check("a place at row 199 stands at its delta once the observer has paged on", same(topRow(), deep) && rows().length > 200, [topRow(), deep, rows().length]);
  check("and its restore scrolled once", codeScrolls.length - scrolls2 === 1, codeScrolls.slice(scrolls2));

  // A place 1,200 rows in: the window is re-based at the place's page, with
  // a way back to the list's first row.
  layout.cols = 5;
  await readerAt(1200, 0);
  const far = topRow();
  check("the reader's top row is album 1200", far?.title === "E Album 1200" && far.delta === 0, far);
  await navigate(tile(1200));
  await back();
  check("a place past 1,000 rows comes back with its window re-based at its page", same(topRow(), far) && titleOf(rows()[0]) === "E Album 1200", [topRow(), far, titleOf(rows()[0])]);
  const toTop = button("Back to the top");
  check("a re-based window offers Back to the top", !!toTop && !toTop.hidden, !!toTop);
  await navigate(toTop);
  check("Back to the top reaches the list's first row", titleOf(rows()[0]) === "A Album 0000" && topRow()?.title === "A Album 0000", [titleOf(rows()[0]), topRow()]);
  const pagedFrom = log.length;
  await loadThrough(60);
  check("and the list it draws pages on past its first 60 rows as the reader scrolls to their end",
    rows().length > 60 && listGets("/api/player/albums").some((e) => log.indexOf(e) >= pagedFrom && e.query.get("offset") === "60"),
    [rows().length, listGets("/api/player/albums").filter((e) => log.indexOf(e) >= pagedFrom).map((e) => e.query.toString())]);
};

S.TestBackReturnsTheArtistAndAxisListsToTheirPlace = async () => {
  await rig("/artists");
  await readerAt(150, -20);
  const artist = topRow();
  await navigate(tile(150));
  check("an artist tile opens the artist", location.pathname.startsWith("/artist/"), location.pathname);
  await back();
  check("Back returns the artists' grid to its top row", same(topRow(), artist), [topRow(), artist]);

  layout.cols = 1;
  layout.rowH = 48;
  doc.getElementById("player-sections").querySelectorAll("a").find((a) => a.dataset.section === "genres").fire("click", { detail: 1 });
  await settle();
  await readerAt(40, -10);
  const genre = topRow();
  check("the genres' rows stand at row 40", genre?.title === "Genre 40", genre);
  await navigate(tile(40));
  await back();
  check("Back returns the genres' rows to their top row", same(topRow(), genre), [topRow(), genre]);

  layout.rowH = 300;
  doc.getElementById("player-sections").querySelectorAll("a").find((a) => a.dataset.section === "playlists").fire("click", { detail: 1 });
  await settle();
  await readerAt(3, 0);
  const playlist = topRow();
  await navigate(tile(3));
  await back();
  check("Back returns the playlists, one page, to their top row", same(topRow(), playlist) && playlist?.title === "Playlist 3", [topRow(), playlist]);
};

S.TestTheCrumbReturnsToTheEntryTheReaderCameFrom = async () => {
  await rig("/albums");
  await readerAt(150, -37);
  const before = topRow();
  await navigate(tile(150));
  const length = history.length;
  await navigate(crumb("Albums"));
  check("the album's Albums crumb goes back one entry", same(H.gos, [-1]) && history.length === length && location.pathname === "/albums", [H.gos, history.length, length]);
  check("and its list stands at its place", same(topRow(), before), [topRow(), before]);
  await forward();
  check("Forward reaches the album again", location.pathname.startsWith("/album/") && title() === "U Album 0150", [location.pathname, title()]);
  await navigate(doc.getElementById("player-view").querySelector(".detail-artist"));
  check("the album's byline opens its artist", location.pathname.startsWith("/artist/"), location.pathname);
  await navigate(crumb("Albums"));
  check("the artist's Albums crumb goes back two entries to the list at its place", same(H.gos.slice(-1), [-2]) && same(topRow(), before), [H.gos, topRow(), before]);

  // Back, a filter edited in place, Forward: the list's entry no longer holds
  // the URL the album's trail recorded, and the crumb pushes.
  await forward();
  await back();
  const f = field();
  f.focus();
  await type(f, "x");
  await advance(400);
  check("the filter edited the list's own entry", location.search === "?q=x", location.search);
  await forward();
  const pushed = H.pushes;
  const gos = H.gos.length;
  await navigate(crumb("Albums"));
  check("its crumb then pushes the URL it names, never going back to the edited list",
    H.pushes === pushed + 1 && H.gos.length === gos && location.pathname === "/albums" && location.search === "", [H.pushes - pushed, H.gos.slice(gos), location.search]);
};

S.TestACrumbOutsideThisTabsHistoryPushesAsBefore = async () => {
  await rig(`/album/${hex(151)}`);
  scrollTo(500);
  await settle();
  let length = history.length;
  await navigate(crumb("Artists"));
  check("a structural crumb pushes", history.length === length + 1 && H.gos.length === 0 && location.pathname === "/artists", [history.length, length, H.gos]);
  check("and its list starts at its top", win.scrollY === 0 && titleOf(rows()[0]) === "A Artist 000", [win.scrollY, titleOf(rows()[0])]);

  // A trail an older build recorded, no depth or key on its entries.
  history.pushState({ scrollY: 0, trail: [{ label: "Albums", href: "/albums" }] }, "", `/album/${hex(152)}`);
  win.dispatchEvent({ type: "popstate" });
  await settle();
  length = history.length;
  await navigate(crumb("Albums"));
  check("a trail entry with no depth pushes", history.length === length + 1 && H.gos.length === 0 && location.pathname === "/albums", [history.length, length, H.gos]);
  check("and its list starts at its top", win.scrollY === 0 && titleOf(rows()[0]) === "A Album 0000", [win.scrollY, titleOf(rows()[0])]);

  // A source's root crumb, which no trail entry's URL is.
  history.pushState({ scrollY: 0 }, "", "/artists?source=nas");
  win.dispatchEvent({ type: "popstate" });
  await settle();
  await navigate(tile(3));
  length = history.length;
  await navigate(crumb("NAS"));
  check("a source root that is no trail entry's URL pushes", history.length === length + 1 && H.gos.length === 0 && location.search === "?source=nas" && location.pathname === "/albums", [history.length, length, location.href]);
  check("and its list starts at its top", win.scrollY === 0, win.scrollY);
};

S.TestARailJumpIsTheWindowBackRestores = async () => {
  await rig("/albums?sort=title");
  const letter = (k) => doc.getElementById("player-view").querySelectorAll(".az-letter").find((b) => b.textContent === k);
  letter("M").fire("click", { detail: 0 });
  await settle();
  check("the jump draws the list from M", titleOf(rows()[0]).startsWith("M"), titleOf(rows()[0]));
  scrollTo(win.scrollY + 830);
  await settle();
  const before = topRow();
  const first = titleOf(rows()[0]);
  await navigate(tile(rows().indexOf(rows().find((n) => titleOf(n) === before.title))));
  await back();
  check("Back: the list's first row is M's first", titleOf(rows()[0]) === first, [titleOf(rows()[0]), first]);
  check("and the top row stands where it stood", same(topRow(), before), [topRow(), before]);
  check("the restored window keeps its rail, A among its live letters", !!letter("A") && !letter("A").disabled, !!letter("A"));
  letter("A").fire("click", { detail: 0 });
  await settle();
  check("a jump to A from the restored window draws the list from A", titleOf(rows()[0]) === "A Album 0000", titleOf(rows()[0]));
  const pagedFrom = log.length;
  await loadThrough(60);
  check("and the jump's window pages on past its first 60 rows as the reader scrolls to their end",
    rows().length > 60 && titleOf(rows()[0]) === "A Album 0000" && listGets("/api/player/albums").some((e) => log.indexOf(e) >= pagedFrom && e.query.get("offset") === "60"),
    [rows().length, listGets("/api/player/albums").filter((e) => log.indexOf(e) >= pagedFrom).map((e) => e.query.toString())]);
};

S.TestAPlaceIsRestoredOnlyOnTheURLItWasMeasuredOn = async () => {
  await rig("/albums");
  await readerAt(150, -37);
  await navigate(tile(150));
  await back();
  check("Back restored the place", topRow()?.title === "U Album 0150", topRow());
  const sort = doc.getElementById("player-toolbar").querySelectorAll("select").find((s) => s.attrs["aria-label"] === "sort");
  sort.value = "title";
  sort.fire("change");
  await settle();
  check("a sort change starts the list at its top", win.scrollY === 0 && topRow()?.title === "A Album 0000", [win.scrollY, topRow()]);
  await readerAt(100, 0);
  const f = field();
  f.focus();
  await type(f, "Album 1");
  await advance(400);
  check("a filter change starts the list at its top", topRow()?.title === titleOf(rows()[0]) && titleOf(rows()[0]).includes("Album 1"), [topRow(), titleOf(rows()[0])]);
};

// The albums' quality select offers Any PCM (backlog B1277), its value the
// app's raw value, between DSD256+ and Hi-Res PCM; choosing it asks the albums
// with quality=anyPCM and writes it into the list's own entry. The harness
// answers that request itself, so this says nothing of the handler.
S.TestTheQualitySelectOffersAnyPCM = async () => {
  await rig("/albums");
  const quality = doc.getElementById("player-toolbar").querySelectorAll("select").find((s) => s.attrs["aria-label"] === "quality");
  const options = quality?.querySelectorAll("option") || [];
  const values = options.map((o) => o.getAttribute("value"));
  check("the quality select's values, in order, put anyPCM between dsd256Plus and hiresPCM",
    same(values, ["all", "dsd", "dsd64", "dsd128", "dsd256Plus", "anyPCM", "hiresPCM", "cdQuality", "lossy"]), values);
  const anyPCM = options.find((o) => o.getAttribute("value") === "anyPCM");
  if (!anyPCM) return;
  check("its option says Any PCM", anyPCM.textContent === "Any PCM", anyPCM.textContent);
  const asked = log.length;
  quality.value = anyPCM.getAttribute("value");
  quality.fire("change");
  await settle();
  const gets = listGets("/api/player/albums").filter((e) => log.indexOf(e) >= asked);
  check("an albums request after the change carries quality=anyPCM", gets.some((e) => e.query.get("quality") === "anyPCM"),
    gets.map((e) => e.query.toString()));
  check("the list's entry holds quality=anyPCM", new URL(here().url, "http://x/").searchParams.get("quality") === "anyPCM", here().url);
};

// ---- The kept album sort (backlog B1276) ----

const SORT_KEY = "bridge-player-album-sort";
const sortSelect = () => doc.getElementById("player-toolbar").querySelectorAll("select").find((s) => s.attrs["aria-label"] === "sort");
// What the select shows: the option marked selected, in the toolbar drawn last.
const sortShown = () => sortSelect()?.querySelectorAll("option").find((o) => o.selected)?.getAttribute("value");
// The reader's choice: the select's value, then its change.
async function chooseSort(v) {
  const s = sortSelect();
  s.value = v;
  s.fire("change");
  await settle();
}
const albumsSection = () => doc.getElementById("player-sections").querySelectorAll("a").find((a) => a.dataset.section === "albums");
// The sorts the albums were asked with since the log's nth entry; asksOnly:
// at least one, and every one of them sort.
const sortsSince = (n) => listGets("/api/player/albums").filter((e) => log.indexOf(e) >= n).map((e) => e.query.get("sort"));
const asksOnly = (n, sort) => sortsSince(n).length > 0 && sortsSince(n).every((s) => s === sort);
// A kept sort: chosen through the select on /albums, then the Albums section
// link's bare /albums, which the case goes on with.
async function keptSort(sort) {
  await rig("/albums");
  await chooseSort(sort);
  await navigate(albumsSection());
}

S.TestTheAlbumSortIsKeptWhenTheReaderReturns = async () => {
  await rig("/albums");
  check("the albums' first request asks sort=recent, the select showing recent",
    listGets("/api/player/albums")[0]?.query.get("sort") === "recent" && sortShown() === "recent", [sortsSince(0), sortShown()]);
  let asked = log.length;
  await chooseSort("artist");
  check("choosing Artist asks sort=artist and writes it into the entry's URL", here().url === "/albums?sort=artist" && asksOnly(asked, "artist"),
    [here().url, sortsSince(asked)]);
  await navigate(tile(3));
  const toList = crumb("Albums");
  check("the album's Albums crumb names the sorted entry", toList?.getAttribute("href") === "/albums?sort=artist", toList?.getAttribute("href"));
  let pushes = H.pushes;
  asked = log.length;
  await navigate(toList);
  check("it goes Back to that entry, which asks sort=artist",
    H.pushes === pushes && same(H.gos.slice(-1), [-1]) && here().url === "/albums?sort=artist" && asksOnly(asked, "artist"),
    [H.pushes - pushes, H.gos, here().url, sortsSince(asked)]);
  await navigate(tile(3));
  pushes = H.pushes;
  asked = log.length;
  await navigate(albumsSection());
  check("the Albums section link pushes a bare /albums", H.pushes === pushes + 1 && here().url === "/albums", [H.pushes - pushes, here().url]);
  check("which asks the kept sort, artist", here().url === "/albums" && asksOnly(asked, "artist"), sortsSince(asked));
  check("and its select shows artist", sortShown() === "artist", sortShown());
  const genre = lib.genres[3].id;
  history.pushState({ scrollY: 0 }, "", `/genre/${genre}`);
  asked = log.length;
  win.dispatchEvent({ type: "popstate" });
  await settle();
  const gets = listGets("/api/player/albums").filter((e) => log.indexOf(e) >= asked);
  check("a genre's albums, pushed with no sort, ask sort=artist",
    gets.length > 0 && gets.every((e) => e.query.get("genre") === genre && e.query.get("sort") === "artist"), gets.map((e) => e.query.toString()));
};

S.TestTheAlbumSortIsKeptAcrossAReload = async () => {
  await rig("/albums");
  let asked = log.length;
  await chooseSort("year");
  check("choosing Year asks sort=year", here().url === "/albums?sort=year" && asksOnly(asked, "year"), [here().url, sortsSince(asked)]);
  check("local storage holds year under the kept sort's key", localStore.get(SORT_KEY) === "year", [...localStore]);
  history.pushState({ scrollY: 0 }, "", "/albums");
  asked = log.length;
  await reload();
  check("a bare /albums loaded again asks sort=year", here().url === "/albums" && asksOnly(asked, "year"), [here().url, sortsSince(asked)]);
};

S.TestASortInTheURLWinsOverTheKeptOne = async () => {
  await keptSort("artist");
  history.pushState({ scrollY: 0 }, "", "/albums?sort=title");
  let asked = log.length;
  win.dispatchEvent({ type: "popstate" });
  await settle();
  check("/albums?sort=title asks sort=title", here().url === "/albums?sort=title" && asksOnly(asked, "title"), [here().url, sortsSince(asked)]);
  check("and its select shows title", sortShown() === "title", sortShown());
  asked = log.length;
  await navigate(albumsSection());
  check("a bare /albums after it still asks the kept artist: reading a URL stores nothing", here().url === "/albums" && asksOnly(asked, "artist"),
    [here().url, sortsSince(asked)]);
};

S.TestAKeptSortThatIsNoSortIsIgnored = async () => {
  localStore.set(SORT_KEY, "nonsense");
  await rig("/albums");
  check("with nonsense under the key, /albums asks sort=recent", localStore.get(SORT_KEY) === "nonsense" && asksOnly(0, "recent"), sortsSince(0));
  check("and its select shows recent", sortShown() === "recent", sortShown());
};

S.TestTheAlbumSortWhereStorageRefuses = async () => {
  localRefuses.get = localRefuses.set = true;
  await rig("/albums");
  check("with storage refusing both calls, /albums draws and asks sort=recent", rows().length > 0 && asksOnly(0, "recent"), [rows().length, sortsSince(0)]);
  let asked = log.length;
  let threw = null;
  try { await chooseSort("artist"); } catch (e) { threw = String(e); }
  check("choosing Artist throws nothing, and its entry asks sort=artist", threw === null && here().url === "/albums?sort=artist" && asksOnly(asked, "artist"),
    [threw, here().url, sortsSince(asked)]);
  asked = log.length;
  await navigate(albumsSection());
  check("(a) the section link's bare /albums asks the choice storage refused, artist", here().url === "/albums" && asksOnly(asked, "artist"),
    [here().url, sortsSince(asked)]);
  localRefuses.get = false;
  localStore.set(SORT_KEY, "artist");
  asked = log.length;
  await chooseSort("year");
  check("(b) Year chosen with the write refused and reads working: storage still holds artist",
    localStore.get(SORT_KEY) === "artist" && here().url === "/albums?sort=year" && asksOnly(asked, "year"), [[...localStore], here().url, sortsSince(asked)]);
  asked = log.length;
  await navigate(albumsSection());
  check("(b) the section link's bare /albums asks year, never the stale artist", here().url === "/albums" && asksOnly(asked, "year"),
    [here().url, sortsSince(asked)]);
};

S.TestAPlaceMeasuredUnderOneKeptSortIsNotRestoredUnderAnother = async () => {
  await keptSort("artist");
  await readerAt(150, -37);
  await navigate(tile(150));
  await navigate(albumsSection());
  await chooseSort("title");
  await back();
  const asked = log.length;
  await back();
  check("Back twice reaches the first bare /albums, its entry holding the place at row 150", here().url === "/albums" && here().state?.place?.anchor === 150,
    [here().url, here().state?.place]);
  check("which asks the sort kept now, title", asksOnly(asked, "title"), sortsSince(asked));
  check("and starts at its top: the place measured under artist is not restored under title",
    rows().length > 0 && win.scrollY === 0 && topRow()?.title === titleOf(rows()[0]), [win.scrollY, topRow(), titleOf(rows()[0])]);
};

S.TestTheCrumbStillReturnsToAListDrawnUnderAKeptSort = async () => {
  await keptSort("artist");
  await readerAt(150, -37);
  const before = topRow();
  await navigate(tile(150));
  const pushes = H.pushes;
  const gos = H.gos.length;
  const asked = log.length;
  await navigate(crumb("Albums"));
  check("the album's Albums crumb goes Back to the bare /albums, pushing nothing", H.pushes === pushes && same(H.gos.slice(gos), [-1]) && here().url === "/albums",
    [H.pushes - pushes, H.gos.slice(gos), here().url]);
  check("row 150 is the top row again", before?.title === "U Album 0150" && same(topRow(), before), [topRow(), before]);
  check("and the list asked the kept sort, artist", asksOnly(asked, "artist"), sortsSince(asked));
};

// The bare /albums is the tab's first entry throughout; its place is made the
// one an older build saved, with no variant, before each return to it.
S.TestAPlaceSavedWithNoVariantIsRestoredOnlyUnderRecentlyAdded = async () => {
  await rig("/albums");
  await readerAt(150, -37);
  const before = topRow();
  await navigate(tile(150));
  delete H.entries[0].state.place?.variant;
  const old = H.entries[0].state.place;
  check("the bare /albums's entry holds a place at row 150 with no variant", H.entries[0].url === "/albums" && old?.anchor === 150 && !("variant" in old), old);
  await back();
  check("(a) under Recently Added it is restored: row 150 is the top row again", before?.title === "U Album 0150" && same(topRow(), before), [topRow(), before]);
  await readerAt(150, -37);
  await navigate(tile(150));
  await navigate(albumsSection());
  await chooseSort("artist");
  delete H.entries[0].state.place?.variant;
  await back();
  const asked = log.length;
  await back();
  const place = here().state?.place;
  check("(b) Back twice to it, its place again with no variant, asks the kept sort, artist",
    here().url === "/albums" && place?.anchor === 150 && !("variant" in place) && asksOnly(asked, "artist"), [here().url, place, sortsSince(asked)]);
  check("(b) and it starts at its top: that place is not restored under artist",
    rows().length > 0 && win.scrollY === 0 && topRow()?.title === titleOf(rows()[0]), [win.scrollY, topRow(), titleOf(rows()[0])]);
};

S.TestAPlaceIsWrittenOnlyIntoItsOwnEntry = async () => {
  await rig("/artists");
  await readerAt(150, -20);
  const artists = topRow();
  const albumsLink = doc.getElementById("player-sections").querySelectorAll("a").find((a) => a.dataset.section === "albums");
  await navigate(albumsLink);
  await readerAt(120, -5);
  scrollTo(win.scrollY + 40);
  await settle();
  check("a write is pending as the reader goes Back", held.size > 0, held.size);
  await back();
  check("the pending write landed nowhere: the artists' entry holds their own place", here().state?.place?.href === "/artists" && same(topRow(), artists), [here().state?.place?.href, topRow(), artists]);

  // A route that is still rendering writes nothing into its entry.
  const release = hold("/api/player/albums");
  await navigate(albumsLink);
  const stamped = structuredClone(here().state);
  scrollTo(300);
  await settle();
  await advance(600);
  check("nothing is written into the entry while its list renders", same(here().state, stamped), [here().state, stamped]);
  release();
  await settle();
  check("the list renders once its answer comes", rows().length > 0, rows().length);
};

S.TestARedrawOfTheSameEntryKeepsTheListsPlace = async () => {
  const { nowHeld } = await rig("/albums", { output: "bridge", holdNow: true });
  await readerAt(150, -37);
  scrollTo(win.scrollY + 3);
  await settle();
  const before = topRow();
  check("a write is pending as the output changes", held.size > 0, held.size);
  const asked = log.length;
  nowHeld();
  await settle();
  check("the output's change redrew the route", listGets("/api/player/albums").some((e) => log.indexOf(e) >= asked), log.slice(asked).map((e) => e.path));
  check("the redraw keeps the list's top row where it stood", same(topRow(), before), [topRow(), before]);
};

S.TestBackFromAnOperatorPageReturnsTheListToItsPlace = async () => {
  if (!boostScript) {
    check("app.js's boost router is given", false, "no boost script");
    return;
  }
  await backFromAnOperatorPage({});
};

// The same with the router listening first: its swap takes the operator
// link's click, and the list's place is written before it does.
S.TestBackFromAnOperatorPageReturnsTheListToItsPlaceWhicheverListenerComesFirst = async () => {
  if (!boostScript) {
    check("app.js's boost router is given", false, "no boost script");
    return;
  }
  await backFromAnOperatorPage({ routerFirst: true });
};

async function backFromAnOperatorPage(o) {
  await rig("/albums", o);
  await readerAt(150, -37);
  scrollTo(win.scrollY + 3);
  await settle();
  const before = topRow();
  check("a write is pending as the reader leaves", held.size > 0, held.size);
  await navigate(doc.getElementById("primary-nav").querySelector('a[href="/stats"]'));
  check("the operator link swapped the operator page in, its own entry pushed", location.pathname === "/stats" && !doc.getElementById("player-view") && here().state?.boost === true,
    [location.pathname, here().state]);
  await back();
  check("Back swaps the shell in and the list stands at its place", same(topRow(), before), [topRow(), before]);
}

S.TestTheFilterNarrowsTheListInPlace = async () => {
  await rig("/albums?sort=title");
  const f = field();
  check("the head holds a search field labelled for the list", f?.attrs.type === "search" && f.attrs["aria-label"] === "Filter albums" && f.attrs.placeholder === "Filter albums", f?.attrs);
  f.focus();
  const asked = log.length;
  const length = history.length;
  await type(f, "bra");
  check("three keystrokes inside the pause ask nothing", listGets("/api/player/albums").filter((e) => log.indexOf(e) >= asked).length === 0);
  await advance(400);
  const gets = listGets("/api/player/albums").filter((e) => log.indexOf(e) >= asked);
  check("the pause asks once, with q", gets.length === 1 && gets[0].query.get("q") === "bra", gets.map((e) => e.query.toString()));
  check("the same field keeps the focus and its value", field() === f && doc.activeElement === f && f.value === "bra" && f.selectionStart === 3, [field() === f, doc.activeElement === f, f.value]);
  check("q is written into the list's own entry, no new one", location.search === "?sort=title&q=bra" && history.length === length, [location.search, history.length]);
  const count = doc.getElementById("player-view").querySelector(".list-body").children[0].textContent;
  const letters = doc.getElementById("player-view").querySelectorAll(".az-letter").filter((b) => !b.disabled).map((b) => b.textContent);
  const brass = lib.albums.filter((a) => fold(a.title).includes("BRA") || fold(a.albumArtist).includes("BRA"));
  check("the count line and the rail are the filtered first page's", count === `${brass.length} albums` && same(letters, [...new Set(brass.map((a) => a.title[0]))].sort()),
    [count, letters]);
  check("the new count is announced", doc.getElementById("player-live").textContent === `${brass.length} albums`, doc.getElementById("player-live").textContent);
  f.fire("keydown", { key: "Escape" });
  await settle();
  check("Escape clears the field and the filter", f.value === "" && location.search === "?sort=title" && rows().length > 0, [f.value, location.search]);
  f.value = "zzzz";
  f.fire("keydown", { key: "Enter" });
  await settle();
  check("Enter commits at once, and a filter matching nothing says so with Clear", viewText().includes("No albums match “zzzz”") && !!button("Clear") && field() === f, viewText());
  await navigate(button("Clear"));
  check("Clear empties the field, keeps it focused and draws the list", f.value === "" && doc.activeElement === f && rows().length > 0 && location.search === "?sort=title", [f.value, location.search]);

  // A list opened on a filter that matches nothing keeps its head; a genre's
  // grid writes q alone into its URL; a redraw keeps the field focused.
  history.pushState({ scrollY: 0 }, "", "/artists?q=zzz");
  win.dispatchEvent({ type: "popstate" });
  await settle();
  check("a list opened on a filter matching nothing keeps its field", !!field() && field().value === "zzz" && viewText().includes("No artists match “zzz”"), viewText());
  history.pushState({ scrollY: 0 }, "", `/genre/${lib.genres[3].id}`);
  win.dispatchEvent({ type: "popstate" });
  await settle();
  field().focus();
  await type(field(), "0");
  await advance(400);
  check("a genre's album grid writes q alone into its URL", location.pathname === `/genre/${lib.genres[3].id}` && location.search === "?q=0", location.href);
  win.dispatchEvent(new CustomEvent("player:rerender"));
  await settle();
  check("a redraw while the field is focused keeps the focus in its field", doc.activeElement === field() && field().value === "0", [doc.activeElement?.className, field()?.value]);
  history.pushState({ scrollY: 0 }, "", "/playlists");
  win.dispatchEvent({ type: "popstate" });
  await settle();
  field().focus();
  await type(field(), "3");
  await advance(400);
  check("the playlists' filter shows the filtered collection and its count", rows().length === 1 && titleOf(rows()[0]) === "Playlist 3" && viewText().includes("1 playlist"), [rows().length, viewText()]);

  // A source's grid: its banner's way out keeps the filter the URL now holds.
  history.pushState({ scrollY: 0 }, "", "/albums?source=nas");
  win.dispatchEvent({ type: "popstate" });
  await settle();
  field().focus();
  await type(field(), "b");
  await advance(400);
  const out = doc.getElementById("player-view").querySelector(".scope-clear");
  check("a source's banner leads out of the source with the filter kept", out?.attrs.href === "/albums?q=b" && location.search === "?source=nas&q=b", [out?.attrs.href, location.search]);
  // A filter the server refuses, past its 256 bytes, offers no Try again that
  // would be refused again: the field is the way on.
  field().value = "é".repeat(130);
  field().fire("keydown", { key: "Enter" });
  await settle();
  check("a filter past the server's bound offers no Try again", !button("Try again") && viewText().includes("longer than 256 bytes") && !!field(), viewText());
};

S.TestAFilterPauseWritesNothingAfterANavigation = async () => {
  await rig("/albums");
  const f = field();
  f.focus();
  f.value = "b";
  f.fire("input");
  await settle();
  await navigate(tile(4));
  const url = location.pathname + location.search;
  const state = structuredClone(here().state);
  const asked = log.length;
  await advance(400);
  check("the album's URL and entry are as the tile left them", location.pathname + location.search === url && same(here().state, state), [location.href, here().state]);
  check("the pause asked for no list", listGets("/api/player/albums").filter((e) => log.indexOf(e) >= asked).length === 0, log.slice(asked).map((e) => e.path));
};

S.TestALateAnswerTouchesNoOperatorPage = async () => {
  if (!boostScript) {
    check("app.js's boost router is given", false, "no boost script");
    return;
  }
  // A restore whose rows come once an operator page has replaced the list.
  await rig("/albums");
  await readerAt(150, -37);
  await navigate(tile(150));
  const release = hold("/api/player/albums");
  await back();
  const stats = () => doc.getElementById("primary-nav").querySelector('a[href="/stats"]');
  await navigate(stats());
  check("an operator page replaced the list while its restore waited", location.pathname === "/stats" && !doc.getElementById("player-view") && here().state?.boost === true,
    [location.pathname, here().state]);
  let scrolls = codeScrolls.length;
  release();
  await settle();
  check("the restore's rows, come after it, scroll the operator page nowhere", codeScrolls.length === scrolls, codeScrolls.slice(scrolls));

  // A genre's albums, whose name comes once an operator page has replaced them.
  await back();
  doc.getElementById("player-sections").querySelectorAll("a").find((a) => a.dataset.section === "genres").fire("click", { detail: 1 });
  await settle();
  const named = hold("/api/player/genres");
  await navigate(tile(3));
  check("the genre's page waits for its name", location.pathname.startsWith("/genre/") && holds.size === 0, location.pathname);
  await navigate(stats());
  const titled = doc.title;
  scrolls = codeScrolls.length;
  named();
  await settle();
  check("the name, come after it, retitles the operator page with nothing", titled === "Stats" && doc.title === titled, [doc.title, titled]);
  check("and nothing scrolls the operator page after its own scroll", codeScrolls.length === scrolls, codeScrolls.slice(scrolls));
};

S.TestAListLeftForAnAxisPageAsksNothingWhileItsNameIsHeld = async () => {
  // The genres' rows, past their first page: a genre opened, its name held,
  // and the genres' list, still in the page, scrolled to its end meanwhile.
  await rig("/genres", { layout: { cols: 1, rowH: 48 } });
  const axisGets = (path, from) => listGets(path).filter((e) => log.indexOf(e) >= from).map((e) => e.query.toString());
  const genre = lib.genres[3];
  let named = hold("/api/player/genres", (q) => !q.has("offset"));
  await navigate(tile(3));
  check("the genre's page waits for its name", location.pathname === `/genre/${genre.id}` && holds.size === 0, [location.pathname, holds.size]);
  let asked = log.length;
  scrollTo(docHeight());
  await settle();
  check("the genres' list, scrolled to its end meanwhile, asks for nothing", axisGets("/api/player/genres", asked).length === 0, axisGets("/api/player/genres", asked));
  named();
  await settle();
  const want = lib.albums.filter((a) => a.genre === genre.g);
  check("and the genre's grid opens once its name comes", title() === genre.name && titleOf(rows()[0]) === want[0].title, [title(), titleOf(rows()[0]), want[0].title]);

  // The composers' rail, a jump, a composer opened, Back with the restore
  // failing, Forward with the composer's name held, and the old Try again.
  doc.getElementById("player-sections").querySelectorAll("a").find((a) => a.dataset.section === "composers").fire("click", { detail: 1 });
  await settle();
  doc.getElementById("player-view").querySelectorAll(".az-letter").find((b) => b.textContent === "M").fire("click", { detail: 0 });
  await settle();
  const composer = lib.composers[lib.composers.findIndex((c) => c.name.startsWith("M")) + 1];
  await navigate(tile(1));
  fail("/api/player/composers");
  await back();
  check("the composers' restore failed, offering Try again", !!button("Try again"), viewText());
  named = hold("/api/player/composers", (q) => !q.has("offset"));
  await forward();
  check("the composer's page waits for its name", location.pathname === `/composer/${composer.id}` && holds.size === 0, [location.pathname, holds.size]);
  asked = log.length;
  await navigate(button("Try again"));
  check("the old Try again, pressed meanwhile, asks for nothing", axisGets("/api/player/composers", asked).length === 0, axisGets("/api/player/composers", asked));
  named();
  await settle();
  check("and the composer's grid opens once its name comes", title() === composer.name && rows().length > 0, [title(), rows().length]);

  // A genre opened and Back, the genres filtered to nothing, Forward with the
  // genre's name held, the focus on another control, and the old Clear.
  doc.getElementById("player-sections").querySelectorAll("a").find((a) => a.dataset.section === "genres").fire("click", { detail: 1 });
  await settle();
  const opened = lib.genres[5];
  await navigate(tile(5));
  await back();
  const f = field();
  f.focus();
  await type(f, "zzzz");
  await advance(400);
  const clear = button("Clear");
  check("the genres filtered to nothing offer Clear", !!clear && viewText().includes("No genres match “zzzz”"), viewText());
  named = hold("/api/player/genres", (q) => !q.has("offset"));
  await forward();
  const search = doc.getElementById("player-search-input");
  search.focus();
  check("the genre's page waits for its name, the genres' Clear still in the page", location.pathname === `/genre/${opened.id}` && holds.size === 0 && !!clear?.isConnected,
    [location.pathname, holds.size, !!clear?.isConnected]);
  await navigate(clear);
  check("the old Clear, pressed meanwhile, leaves the field's words and the focus where they were", f.value === "zzzz" && doc.activeElement === search,
    [f.value, doc.activeElement === search, doc.activeElement === f]);
  named();
  await settle();
  check("and the genre's grid opens once its name comes", title() === opened.name && rows().length > 0, [title(), rows().length]);
};

S.TestALateDetailAnswerRetitlesNoOperatorPage = async () => {
  if (!boostScript) {
    check("app.js's boost router is given", false, "no boost script");
    return;
  }
  await rig("/albums");
  const stats = () => doc.getElementById("primary-nav").querySelector('a[href="/stats"]');
  const section = (s) => doc.getElementById("player-sections").querySelectorAll("a").find((a) => a.dataset.section === s);
  // A detail page whose answer is held while an operator page replaces it,
  // then let go, and Back.
  const late = async (what, path, open) => {
    const release = hold(path);
    await open();
    const waiting = holds.size === 0;
    await navigate(stats());
    const titled = doc.title;
    const scrolls = codeScrolls.length;
    release();
    await settle();
    check(`the answer for ${what}, come after an operator page replaced it, retitles and scrolls that page with nothing`,
      waiting && location.pathname === "/stats" && titled === "Stats" && doc.title === titled && codeScrolls.length === scrolls,
      [waiting, location.pathname, doc.title, titled, codeScrolls.slice(scrolls)]);
    await back();
  };
  await late("an album", `/api/player/albums/${lib.albums[3].id}`, () => navigate(tile(3)));
  await navigate(section("artists"));
  await late("an artist", `/api/player/artists/${lib.artists[3].id}`, () => navigate(tile(3)));
  await navigate(section("playlists"));
  await late("a playlist", "/api/player/playlists/p2", () => navigate(tile(2)));
  await navigate(section("mixes"));
  await late("a smart mix", "/api/player/mixes/m2", () => navigate(tile(2)));
  await late("a key's tracks", "/api/library/browse", async () => {
    history.pushState({ scrollY: 0 }, "", "/tracks?camelot=8A");
    win.dispatchEvent({ type: "popstate" });
    await settle();
  });
};

S.TestAListWritesNoPlaceUntilALoadsRowsStand = async () => {
  await rig("/albums");
  await readerAt(450, -20);
  const before = topRow();
  await navigate(tile(450));
  const saved = structuredClone(H.entries[H.index - 1].state.place);
  check("the list's place at row 450 is recorded", saved?.anchor === 450 && before?.title === "I Album 0450", [saved, before]);
  fail("/api/player/albums");
  await back();
  check("a restore that fails shows its error with Try again, the entry's place as it was",
    !!button("Try again") && same(here().state.place, saved), [viewText(), here().state.place]);

  // Try again, its second page held, and a row of its first page opened.
  const release = hold("/api/player/albums", (q) => q.get("offset") === "200");
  await navigate(button("Try again"));
  check("the retry's first page stands while its second is held", rows().length === 200, rows().length);
  await navigate(tile(10));
  release();
  check("leaving then keeps the place the restore was for in the list's entry", same(H.entries[H.index - 1].state.place, saved), [H.entries[H.index - 1].state.place, saved]);

  // Back, the restore failing again, a retry that stands, and a scroll.
  fail("/api/player/albums");
  await back();
  await navigate(button("Try again"));
  check("a retry that stands restores the place", same(topRow(), before), [topRow(), before]);
  scrollTo(win.scrollY + 3 * layout.rowH);
  await settle();
  await advance(600);
  check("and a scroll after it records the new place", here().state.place?.anchor === 465, here().state.place);

  // A restore superseded by a jump whose rows are held, and the list left.
  const sort = doc.getElementById("player-toolbar").querySelectorAll("select").find((s) => s.attrs["aria-label"] === "sort");
  sort.value = "title";
  sort.fire("change");
  await settle();
  await readerAt(450, 0);
  await navigate(tile(450));
  const deep = structuredClone(H.entries[H.index - 1].state.place);
  const restoring = hold("/api/player/albums", (q) => q.get("offset") === "200");
  await back();
  const atM = String([...lib.albums].sort((x, y) => fold(x.title).localeCompare(fold(y.title))).findIndex((a) => a.title.startsWith("M")));
  const jumping = hold("/api/player/albums", (q) => q.get("offset") === atM);
  doc.getElementById("player-view").querySelectorAll(".az-letter").find((b) => b.textContent === "M").fire("click", { detail: 0 });
  await settle();
  await navigate(doc.getElementById("player-sections").querySelectorAll("a").find((a) => a.dataset.section === "artists"));
  restoring();
  jumping();
  check("a restore a jump superseded, left while the jump's rows were held, keeps its place", deep?.anchor === 450 && same(H.entries[H.index - 1].state.place, deep),
    [H.entries[H.index - 1].state.place, deep]);
};

S.TestAWholeCollectionRestoresFromItsFirstRowByItsRowsID = async () => {
  await rig("/playlists", { library: { playlists: 1300 }, layout: { cols: 1, rowH: 300 } });
  const toTop = () => button("Back to the top");
  await readerAt(1200, 0);
  const far = topRow();
  check("the reader's top row is playlist 1200", far?.title === "Playlist 1200" && far.delta === 0, far);
  await navigate(tile(1200));
  const asked = log.length;
  await back();
  check("Back returns playlist 1200 to the top row, the whole collection from its first row", same(topRow(), far) && titleOf(rows()[0]) === "Playlist 0",
    [topRow(), far, titleOf(rows()[0])]);
  check("asked for once, with no way back to a top it never left",
    listGets("/api/player/playlists").filter((e) => log.indexOf(e) >= asked).length === 1 && toTop()?.hidden === true,
    [listGets("/api/player/playlists").filter((e) => log.indexOf(e) >= asked).length, toTop()?.hidden]);

  // A place an earlier build wrote over a window it re-based at 1,200.
  history.pushState({ scrollY: 0, place: { href: "/playlists", start: 1200, anchor: 1203, anchorId: "p3", delta: 0, snapshotAt: SNAP } }, "", "/playlists");
  win.dispatchEvent({ type: "popstate" });
  await settle();
  check("a place an earlier build re-based lands on its row, the window from the first row", topRow()?.title === "Playlist 3" && titleOf(rows()[0]) === "Playlist 0" && toTop()?.hidden === true,
    [topRow(), titleOf(rows()[0]), toTop()?.hidden]);
  scrollTo(win.scrollY + layout.rowH);
  await settle();
  await advance(600);
  check("and the place it records next starts its window at the first row", here().state.place?.start === 0 && here().state.place?.anchorId === "p4", here().state.place);

  // A playlist gone above the place's row: the row is found by its id.
  lib.playlists.splice(1, 1);
  history.pushState({ scrollY: 0, place: { href: "/playlists", start: 0, anchor: 10, anchorId: "p10", delta: 0, snapshotAt: SNAP } }, "", "/playlists");
  win.dispatchEvent({ type: "popstate" });
  await settle();
  check("a playlist gone above the place's row: the row is found by its id", topRow()?.title === "Playlist 10", topRow());
  history.pushState({ scrollY: 0, place: { href: "/playlists", start: 1200, anchor: 1203, anchorId: "p1", delta: 0, snapshotAt: SNAP } }, "", "/playlists");
  win.dispatchEvent({ type: "popstate" });
  await settle();
  check("a re-based place whose row is gone lands at the index it was measured at in its window", topRow()?.title === "Playlist 4", topRow());

  // Smart Mixes, which their endpoint answers whole too.
  history.pushState({ scrollY: 0, place: { href: "/mixes", start: 1200, anchor: 1205, anchorId: "m5", delta: 0, snapshotAt: SNAP } }, "", "/mixes");
  win.dispatchEvent({ type: "popstate" });
  await settle();
  check("Smart Mixes land on the recorded mix, the window from their first row", topRow()?.title === "Mix 5" && titleOf(rows()[0]) === "Mix 0" && toTop()?.hidden === true,
    [topRow(), titleOf(rows()[0]), toTop()?.hidden]);
};

S.TestACrumbPushesWhereItsEntryNowHoldsAnotherURL = async () => {
  // A filter that matches nothing, the list at its top with no write pending.
  await rig("/albums");
  await navigate(tile(3));
  await back();
  check("Back returns the list at its top, nothing scrolled to write", win.scrollY === 0 && topRow()?.title === titleOf(rows()[0]), [win.scrollY, topRow()]);
  const f = field();
  f.focus();
  await type(f, "zzzz");
  await advance(400);
  check("a filter matching nothing moved the list's URL", location.search === "?q=zzzz" && viewText().includes("No albums match “zzzz”"), [location.search, viewText()]);
  await forward();
  let pushes = H.pushes;
  let gos = H.gos.length;
  await navigate(crumb("Albums"));
  check("the album's crumb then pushes the URL it names", H.pushes === pushes + 1 && H.gos.length === gos && location.pathname === "/albums" && location.search === "",
    [H.pushes - pushes, H.gos.slice(gos), location.href]);

  // A filter that matches, its answer held, and Forward the moment the URL moved.
  await navigate(tile(4));
  await back();
  const g = field();
  g.focus();
  const release = hold("/api/player/albums");
  await type(g, "x");
  await advance(400);
  check("the URL moved, the filter's answer still held", location.search === "?q=x" && holds.size === 0, [location.search, holds.size]);
  await forward();
  release();
  pushes = H.pushes;
  gos = H.gos.length;
  await navigate(crumb("Albums"));
  check("the album's crumb pushes then too", H.pushes === pushes + 1 && H.gos.length === gos && location.pathname === "/albums" && location.search === "",
    [H.pushes - pushes, H.gos.slice(gos), location.href]);
};

S.TestACrumbReturnsToItsEntryAfterAReload = async () => {
  await rig("/albums");
  await readerAt(150, -37);
  const before = topRow();
  await navigate(tile(150));
  const length = history.length;
  await reload();
  check("the reload draws the album again", location.pathname.startsWith("/album/") && title() === "U Album 0150", [location.pathname, title()]);
  let pushes = H.pushes;
  let gos = H.gos.length;
  await navigate(crumb("Albums"));
  check("after it the album's Albums crumb goes back one entry", same(H.gos.slice(gos), [-1]) && H.pushes === pushes && history.length === length && location.pathname === "/albums",
    [H.gos.slice(gos), H.pushes - pushes, history.length, length]);
  check("and the list stands at its place", same(topRow(), before), [topRow(), before]);
  await forward();
  check("Forward reaches the album again", location.pathname.startsWith("/album/") && title() === "U Album 0150", [location.pathname, title()]);

  // Back, the filter edited in place, Forward, a reload: the list's entry no
  // longer holds the URL the album's trail recorded, and the crumb pushes.
  await back();
  const f = field();
  f.focus();
  await type(f, "zzzz");
  await advance(400);
  check("the filter edited the list's own entry", location.search === "?q=zzzz", location.search);
  await forward();
  await reload();
  pushes = H.pushes;
  gos = H.gos.length;
  await navigate(crumb("Albums"));
  check("after a reload the crumb of an entry edited since pushes the URL it names", H.pushes === pushes + 1 && H.gos.length === gos && location.pathname === "/albums" && location.search === "",
    [H.pushes - pushes, H.gos.slice(gos), location.href]);
};

S.TestNoCallbackOfAListAFilterReplacedActs = async () => {
  // The rail drawn for the old q: a letter pressed while the new q's rows are held.
  await rig("/albums?sort=title");
  const letter = (k) => doc.getElementById("player-view").querySelectorAll(".az-letter").find((b) => b.textContent === k);
  const byTitle = (rs) => [...rs].sort((x, y) => fold(x.title).localeCompare(fold(y.title)));
  const atM = byTitle(lib.albums).findIndex((a) => a.title.startsWith("M"));
  const want = byTitle(lib.albums.filter((a) => fold(a.title).includes("ALBUM1") || fold(a.albumArtist).includes("ALBUM1")));
  const f = field();
  f.focus();
  let release = hold("/api/player/albums");
  await type(f, "Album 1");
  await advance(400);
  let asked = log.length;
  check("the old rail stands while the filter's rows are held", !!letter("M") && !letter("M").disabled, !!letter("M"));
  letter("M").fire("click", { detail: 0 });
  await settle();
  release();
  await settle();
  const after = (from) => listGets("/api/player/albums").filter((e) => log.indexOf(e) >= from).map((e) => e.query.get("offset"));
  check("its letter, pressed then, asks for nothing", !after(asked).includes(String(atM)), after(asked));
  check("and the filtered list stands from its first row", rows().length > 0 && titleOf(rows()[0]) === want[0].title && viewText().includes(`${want.length} albums`),
    [rows().length, titleOf(rows()[0]), want[0].title]);

  // A restore 1,200 rows in that failed; a filter, its rows held; the old Try again.
  f.fire("keydown", { key: "Escape" });
  await settle();
  await readerAt(1200, 0);
  await navigate(tile(1200));
  fail("/api/player/albums");
  await back();
  check("the restore failed, offering Try again", !!button("Try again"), viewText());
  const g = field();
  g.focus();
  release = hold("/api/player/albums");
  await type(g, "Album 1");
  await advance(400);
  asked = log.length;
  await navigate(button("Try again"));
  release();
  await settle();
  check("the old Try again, pressed then, asks for no window of the old place", !after(asked).some((o) => Number(o) >= 1200), after(asked));
  check("and the filtered list stands from its first row again", rows().length > 0 && titleOf(rows()[0]) === want[0].title && viewText().includes(`${want.length} albums`),
    [rows().length, titleOf(rows()[0]), want[0].title]);

  // A jump's window, a filter, its rows held, and the old Back to the top.
  g.fire("keydown", { key: "Escape" });
  await settle();
  letter("M").fire("click", { detail: 0 });
  await settle();
  check("the jump's window offers Back to the top", !!button("Back to the top") && !button("Back to the top").hidden, !!button("Back to the top"));
  release = hold("/api/player/albums");
  await type(g, "Album 1");
  await advance(400);
  asked = log.length;
  await navigate(button("Back to the top"));
  const held = after(asked);
  release();
  await settle();
  check("the old Back to the top, pressed while the filter's rows are held, asks for nothing", held.length === 0, held);
  check("and the filtered list stands from its first row, its count announced",
    titleOf(rows()[0]) === want[0].title && doc.getElementById("player-live").textContent === `${want.length} albums`,
    [titleOf(rows()[0]), doc.getElementById("player-live").textContent]);
  letter("M").fire("click", { detail: 0 });
  await settle();
  const atFilteredM = want.find((a) => a.title.startsWith("M"));
  check("a jump in the filtered list puts M's first row first", titleOf(rows()[0]) === atFilteredM.title, [titleOf(rows()[0]), atFilteredM.title]);
  check("and shows its own Back to the top", button("Back to the top")?.hidden === false, button("Back to the top")?.hidden);
  await navigate(button("Back to the top"));
  check("a jump in the filtered list, then its own Back to the top, reaches its first row", titleOf(rows()[0]) === want[0].title && topRow()?.title === want[0].title,
    [titleOf(rows()[0]), topRow()]);

  // A filter matching nothing, a matching one, its rows held, and the old Clear.
  g.value = "zzzz";
  g.fire("keydown", { key: "Enter" });
  await settle();
  check("a filter matching nothing offers Clear", !!button("Clear"), viewText());
  release = hold("/api/player/albums");
  g.value = "";
  await type(g, "Album 1");
  await advance(400);
  asked = log.length;
  await navigate(button("Clear"));
  const cleared = log.slice(asked).filter((e) => e.path === "/api/player/albums").length;
  check("the old Clear, pressed while a matching filter's rows are held, empties no field and asks for nothing",
    g.value === "Album 1" && new URLSearchParams(location.search).get("q") === "Album 1" && cleared === 0, [g.value, location.search, cleared]);
  release();
  await settle();
  check("and the matching filter's rows stand", titleOf(rows()[0]) === want[0].title && viewText().includes(`${want.length} albums`), [titleOf(rows()[0]), viewText().slice(0, 200)]);
};

S.TestALateFailurePaintsOnlyThePageThatAsked = async () => {
  if (!boostScript) {
    check("app.js's boost router is given", false, "no boost script");
    return;
  }
  await rig("/albums");
  const stats = () => doc.getElementById("primary-nav").querySelector('a[href="/stats"]');
  const section = (s) => doc.getElementById("player-sections").querySelectorAll("a").find((a) => a.dataset.section === s);
  const to = async (url) => {
    history.pushState({ scrollY: 0 }, "", url);
    win.dispatchEvent({ type: "popstate" });
    await settle();
  };
  const away = () => navigate(section("albums"));
  const failure = (v) => v.querySelectorAll(".player-empty").find((n) => n.textContent.includes("The list could not be read.")) || null;
  // A page whose request is held and then answers 500: let go while the page
  // is its route's, the page shows the error; let go once an operator page has
  // replaced it, the page's view, out of the document, keeps the spinner it
  // had and shows no error. Back then returns to the page.
  const late = async (what, path, open, leave) => {
    fail(path);
    let release = hold(path);
    await open();
    release();
    await settle();
    check(`${what}: a failure while its page is the route's shows the error`, !!failure(doc.getElementById("player-view")), viewText());
    await leave();
    fail(path);
    release = hold(path);
    await open();
    const view = doc.getElementById("player-view");
    const spin = view.children[0];
    const waiting = holds.size === 0 && view.children.length === 1 && !!spin?.classList.contains("player-status");
    await navigate(stats());
    const swapped = location.pathname === "/stats" && !view.isConnected;
    release();
    await settle();
    check(`${what}: a failure come once an operator page replaced the page paints nothing on it`,
      waiting && swapped && view.children.length === 1 && view.children[0] === spin && !failure(view),
      [waiting, swapped, view.children.map((n) => n.textContent)]);
    await back();
  };
  await late("an album", `/api/player/albums/${lib.albums[3].id}`, () => navigate(tile(3)), back);
  await navigate(section("artists"));
  await late("an artist", `/api/player/artists/${lib.artists[3].id}`, () => navigate(tile(3)), back);
  await navigate(section("playlists"));
  await late("a playlist", "/api/player/playlists/p2", () => navigate(tile(2)), back);
  await navigate(section("mixes"));
  await late("a smart mix", "/api/player/mixes/m2", () => navigate(tile(2)), back);
  await late("the smart mixes", "/api/player/mixes", () => navigate(section("mixes")), away);
  await late("the favorites", "/api/player/favorites", () => navigate(section("favorites")), away);
  await late("a folder", "/api/library/browse", () => navigate(section("folders")), away);
  await late("a key's tracks", "/api/library/browse", () => to("/tracks?camelot=8A"), away);
  await late("a search", "/api/player/search", () => to("/search?q=Album%200"), away);
};

S.TestAFailureOfASupersededRenderLeavesTheNewerResults = async () => {
  await rig("/albums");
  const input = doc.getElementById("player-search-input");
  const results = () => doc.getElementById("player-view").querySelector(".search-results");
  const first = () => results()?.querySelector(".tile-title")?.textContent;
  // A search whose answer is held where the abort that ends it reaches nothing.
  const release = hold("/api/player/search", null, true);
  input.focus();
  input.value = "Album 0";
  input.fire("input");
  await advance(400);
  const key = here().state?.key;
  check("the search waits for its answer", location.pathname === "/search" && holds.size === 0 && !results(), [location.href, holds.size]);
  // Refined on the same entry, its results drawn.
  input.value = "Album 01";
  input.fire("input");
  await advance(400);
  check("the refined search, on the same entry, draws its results", here().state?.key === key && location.search === "?q=Album%2001" && first() === "W Album 0100",
    [here().state?.key === key, location.search, first()]);
  // The first search's answer, a failure, comes after them.
  fail("/api/player/search");
  release();
  await settle();
  check("the first search's failure, come after, leaves the refined results", first() === "W Album 0100" && !doc.getElementById("player-view").querySelector(".player-empty"),
    viewText().slice(0, 200));
};

S.TestAnAbortedBodyReadStaysAnAbort = async () => {
  const api = await import(new URL("api.js", dirURL));
  const reply = (json) => ({ ok: false, status: 404, statusText: "Not Found", redirected: false, headers: { get: () => null }, json });
  // A 404 whose body is still being read when its request's signal aborts.
  let reading;
  const read = new Promise((r) => { reading = r; });
  globalThis.fetch = async (_url, init = {}) => reply(() => new Promise((_, reject) => {
    reading(init.signal);
    init.signal.addEventListener("abort", () => reject(init.signal.reason));
  }));
  const p = api.getJSON("/api/player/albums/held", { key: "detail" }).catch((e) => e);
  const signal = await read;
  api.abortReads();
  const e = await p;
  check("a body read its request's abort ends is an abort", signal.aborted && api.isAborted(e), [signal.aborted, e?.name, e?.message, e?.status]);
  // A 404 whose body is no JSON, read whole, with no abort.
  globalThis.fetch = async () => reply(async () => { throw new SyntaxError("Unexpected token 'n', \"not json\" is not valid JSON"); });
  const m = await api.getJSON("/api/player/albums/bad", { key: "detail" }).catch((x) => x);
  check("a body that is no JSON, read with no abort, keeps its status and the status's words", !api.isAborted(m) && m.status === 404 && m.message === "404 Not Found",
    [m?.name, m?.message, m?.status]);
};

S.TestAnAlbumLeftWhileItsSourceNamesAreHeldDoesNothingOnceTheyCome = async () => {
  if (!boostScript) {
    check("app.js's boost router is given", false, "no boost script");
    return;
  }
  await rig("/albums");
  const nav = (href) => doc.getElementById("primary-nav").querySelector(`a[href="${href}"]`);
  const flac = { codec: "FLAC", duration: 200, play: { kind: "universal", contentType: "audio/flac" } };
  // E holds the same three songs in two folders, two editions; M one edition
  // of this library's rows and an upstream's, whose source names it looks up.
  const E = lib.albums[3];
  const M = lib.albums[4];
  lib.tracks.set(E.id, [1, 2, 3].flatMap((n) => [
    { ...flac, path: `Lib/E/Hi/0${n} Song ${n}.flac`, title: `Song ${n}`, track: n, disc: 1, rateHz: 96000, bits: 24 },
    { ...flac, path: `Lib/E/CD/0${n} Song ${n}.flac`, title: `Song ${n}`, track: n, disc: 1, rateHz: 44100, bits: 16 },
  ]));
  lib.tracks.set(M.id, [
    { ...flac, path: "Lib/M/01 Near.flac", title: "Near", track: 1, rateHz: 44100, bits: 16 },
    { ...flac, path: "Lib/M/02 Nearer.flac", title: "Nearer", track: 2, rateHz: 44100, bits: 16 },
    { ...flac, path: "Upstream/M/03 Far.flac", title: "Far", track: 3, rateHz: 44100, bits: 16, routed: true, sourceId: "uuid:upstream" },
    { ...flac, path: "Upstream/M/04 Farther.flac", title: "Farther", track: 4, rateHz: 44100, bits: 16, routed: true, sourceId: "uuid:upstream" },
  ]);
  const editions = () => doc.getElementById("player-view").querySelector(".edition-picker")?.querySelectorAll("button") || [];
  const pressed = () => editions().find((b) => b.getAttribute("aria-pressed") === "true")?.textContent || "";
  await navigate(tile(3));
  const shown = pressed();
  editions().find((b) => b.getAttribute("aria-pressed") !== "true")?.click();
  await settle();
  const picked = pressed();
  check("an album in two editions shows the one picked", editions().length === 2 && !!picked && picked !== shown, [shown, picked, editions().length]);
  await back();
  const names = hold("/api/player/sources");
  await navigate(tile(4));
  const view = doc.getElementById("player-view");
  check("the mixed album draws its heading and asks for its source names", title() === M.title && holds.size === 0 && listGets("/api/player/sources").length === 1,
    [title(), holds.size, listGets("/api/player/sources").length]);
  const drawn = view.children.length;
  let redraws = 0;
  win.addEventListener("player:rerender", () => { redraws += 1; });
  await navigate(nav("/stats"));
  names();
  await settle();
  check("its names, come once an operator page replaced the album, draw nothing on it", location.pathname === "/stats" && view.children.length === drawn && !view.querySelector(".detail"),
    [location.pathname, view.children.length, drawn]);
  // A subscription the album took would redraw the page once a row it plays
  // here could not be decoded.
  const format = await import(new URL("format.js", dirURL));
  const audio = await import(new URL("audio.js", dirURL));
  format.markUnplayable("Lib/M/01 Near.flac\n");
  audio.setShuffle(false);
  await settle();
  check("nor do they subscribe it to the player's changes", redraws === 0, redraws);
  // Nor take the albums' edition slot: the album in two editions keeps its pick.
  await navigate(nav("/albums"));
  await navigate(tile(3));
  check("the album in two editions still shows the one picked", pressed() === picked, [pressed(), picked]);
};

// ---- The rail's kinds on a restored list, and a scrub's jumps (B1021 PR 3b) ----

const railNav = () => doc.getElementById("player-view").querySelector(".az-rail");
const railEntry = (label) => doc.getElementById("player-view").querySelectorAll(".az-letter").find((b) => b.textContent === label);
const yearOf = (n) => n?.querySelector(".tile-meta")?.textContent || "";

S.TestARestoredListKeepsItsRailAndItsKind = async () => {
  // Title: a jump to M, an album, Back, then the restored rail's jump to Z.
  await rig("/albums?sort=title");
  railEntry("M").fire("click", { detail: 0 });
  await settle();
  await navigate(tile(3));
  await back();
  check("Back restores M's window under its letter rail", titleOf(rows()[0]).startsWith("M") && railNav()?.getAttribute("aria-label") === "Jump to letter",
    [titleOf(rows()[0]), railNav()?.getAttribute("aria-label")]);
  railEntry("Z").fire("click", { detail: 0 });
  await settle();
  check("the restored rail's jump to Z draws the list from Z", titleOf(rows()[0]).startsWith("Z") && titleOf(rows()[1]).startsWith("Z"), titleOf(rows()[0]));
  // Year: decades; a jump to the 1990s, an album, Back, then the 1960s.
  history.pushState({ scrollY: 0 }, "", "/albums?sort=year");
  win.dispatchEvent({ type: "popstate" });
  await settle();
  railEntry("’90s").fire("click", { detail: 0 });
  await settle();
  check("Year's rail is its decades, and a jump to the 1990s draws the list from 1999", railNav()?.getAttribute("aria-label") === "Jump to year" && yearOf(rows()[0]) === "1999",
    [railNav()?.getAttribute("aria-label"), yearOf(rows()[0])]);
  await navigate(tile(2));
  await back();
  check("Back restores the 1990s window under the year rail", yearOf(rows()[0]) === "1999" && railNav()?.getAttribute("aria-label") === "Jump to year" && !!railEntry("’60s"),
    [yearOf(rows()[0]), railNav()?.getAttribute("aria-label")]);
  railEntry("’60s").fire("click", { detail: 0 });
  await settle();
  check("the restored rail's jump to the 1960s draws the list from 1969", yearOf(rows()[0]) === "1969", yearOf(rows()[0]));
  // Recently Added: its periods; a jump to 2025, an album, Back, then "?".
  history.pushState({ scrollY: 0 }, "", "/albums");
  win.dispatchEvent({ type: "popstate" });
  await settle();
  railEntry("2025").fire("click", { detail: 0 });
  await settle();
  check("Recently Added's rail is its periods, and a jump to 2025 draws the list from its first album",
    railNav()?.getAttribute("aria-label") === "Jump to date added" && titleOf(rows()[0]) === "K Album 0400", [railNav()?.getAttribute("aria-label"), titleOf(rows()[0])]);
  await navigate(tile(1));
  await back();
  check("Back restores 2025's window under the date rail", titleOf(rows()[0]) === "K Album 0400" && railNav()?.getAttribute("aria-label") === "Jump to date added",
    [titleOf(rows()[0]), railNav()?.getAttribute("aria-label")]);
  railEntry("?").fire("click", { detail: 0 });
  await settle();
  check("the restored rail's jump to ? draws the list from the first album with no date", titleOf(rows()[0]) === "E Album 1200", titleOf(rows()[0]));
  const asked = listGets("/api/player/albums");
  check("every albums request carries the reader's tz", asked.length > 0 && asked.every((e) => e.query.get("tz") === String(new Date().getTimezoneOffset())),
    asked.map((e) => e.query.get("tz")));
};

S.TestARapidScrubAppendsOnlyTheLastJumpsRows = async () => {
  await rig("/albums?sort=title");
  const rail = railNav();
  let under = railEntry("M");
  doc.elementFromPoint = () => under;
  const finger = (type, o = {}) => rail.fire(type, { target: rail, pointerType: "touch", pointerId: 1, isPrimary: true, clientX: 0, clientY: 0, ...o });
  finger("pointerdown", { target: under });
  // M's first page in: its first rows appended at once, the rest held in a
  // frame the page has not run yet.
  for (let i = 0; i < 50 && rows().length === 0; i++) await turn();
  check("M's first rows are in, a frame holding the rest of its page", rows().length > 0 && rows().length < 60 && frames.length > 0 && titleOf(rows()[0]).startsWith("M"),
    [rows().length, frames.length, titleOf(rows()[0])]);
  under = railEntry("Z");
  finger("pointermove");
  await settle();
  finger("pointerup");
  const sorted = [...lib.albums].sort((x, y) => fold(x.title).localeCompare(fold(y.title)));
  const z = sorted.findIndex((a) => initial(a.title) === "Z");
  const got = rows().map(titleOf);
  const want = sorted.slice(z, z + got.length).map((a) => a.title);
  check("the list is Z's rows alone, in order, none of M's frame after the jump", got.length === sorted.length - z && same(got, want), [got.length, got.slice(0, 3), got.filter((t) => !t.startsWith("Z")).slice(0, 3)]);
};

// The albums by title, as the server sorts them, and where a letter's begin.
const titleOrder = () => [...lib.albums].sort((x, y) => fold(x.title).localeCompare(fold(y.title)));
const firstAt = (k) => titleOrder().findIndex((a) => initial(a.title) === k);
const offsetsAsked = (from) => listGets("/api/player/albums").filter((e) => log.indexOf(e) >= from).map((e) => Number(e.query.get("offset")));

// shortWindow draws Albums by title over the library o names in a window
// 320px tall, its rail in seven columns of four rows, which, while the list is
// shorter than the window, stands 87px lower: as WebKit measured it once a
// jump had emptied the list. It answers the rail and how far lower it stands.
async function shortWindow(o) {
  await rig("/albums?sort=title", { library: o, layout: { innerHeight: 320, cols: 3 } });
  const rail = railNav();
  const cells = rail.children.filter((n) => n.classList.contains("az-letter"));
  const box = (x, y, w, h) => ({ left: x, right: x + w, top: y, bottom: y + h, width: w, height: h, x, y });
  const lower = () => (listHeight(listEl()) < layout.innerHeight ? 87 : 0);
  rail.box = () => box(400, 60 + lower(), 140, 72);
  cells.forEach((n, i) => { n.box = () => box(400 + (i % 7) * 20, 60 + lower() + Math.floor(i / 7) * 18, 20, 18); });
  const inside = (r, x, y) => x >= r.left && x < r.right && y >= r.top && y < r.bottom;
  doc.elementFromPoint = (x, y) => cells.find((n) => inside(n.box(), x, y)) || (inside(rail.box(), x, y) ? rail : null);
  return { rail, lower };
}

S.TestAHeldFingerReadsTheRailWhereItsJumpFoundIt = async () => {
  const { rail, lower } = await shortWindow();
  const M = railEntry("M");
  const point = { clientX: M.box().left + 10, clientY: M.box().top + 9 };
  check("F, above M in the grid, and M are live", !railEntry("F").disabled && !M.disabled && firstAt("F") >= 0 && firstAt("M") >= 0);
  const callout = rail.querySelector(".az-callout");
  const from = log.length;
  const releaseM = hold("/api/player/albums", (q) => q.get("offset") === String(firstAt("M")));
  M.fire("pointerdown", { pointerType: "touch", pointerId: 1, isPrimary: true, ...point });
  await settle();
  // The finger held where it went down, M's rows not in yet.
  rail.fire("pointermove", { target: rail, pointerType: "touch", pointerId: 1, isPrimary: true, ...point });
  await settle();
  check("a move where the finger went down, M's rows held, jumps nothing: the rail stands where the jump found it",
    same(offsetsAsked(from), [firstAt("M")]) && callout.textContent === "M" && !callout.hidden && lower() === 0,
    [offsetsAsked(from), firstAt("F"), callout.textContent, lower()]);
  releaseM();
  await settle();
  rail.fire("pointerup", { target: rail, pointerType: "touch", pointerId: 1, isPrimary: true, ...point });
  check("M's rows land, the list's height its own again", titleOf(rows()[0]).startsWith("M") && !listEl().style.minHeight,
    [titleOf(rows()[0]), listEl().style.minHeight]);
};

S.TestAHeldFingerKeepsTheJumpsHeightUntilItsLift = async () => {
  // Sixty albums: Z, the last live letter, holds two, one row shorter than the window.
  const { rail, lower } = await shortWindow({ albums: 60 });
  const callout = rail.querySelector(".az-callout");
  const Z = railEntry("Z");
  const point = { clientX: Z.box().left + 10, clientY: Z.box().top + 9 };
  const touch = (n, type, id, o = {}) => n.fire(type, { pointerType: "touch", pointerId: id, isPrimary: true, ...o });
  const pin = () => listEl().style.minHeight;
  const css = (k) => listEl().style[k] || "", PIN = ["minHeight", "maxHeight", "overflow", "alignContent"];
  const from = log.length;
  touch(Z, "pointerdown", 1, point);
  await settle();
  check("(a) a finger down on Z, its two rows in: the jump's height kept, the rail where the jump found it",
    titleOf(rows()[0]).startsWith("Z") && !!pin() && lower() === 0, [titleOf(rows()[0]), pin(), lower()]);
  const aligned = css("alignContent");
  touch(rail, "pointermove", 1, point);
  await settle();
  check("(b) a move where the finger went down asks for no second offset, the callout still Z",
    same(offsetsAsked(from), [firstAt("Z")]) && callout.textContent === "Z", [offsetsAsked(from), callout.textContent]);
  touch(rail, "pointerup", 1, point);
  check("(c) the lift lets the height go", !pin(), pin());
  // M's rows held past the finger's lift.
  const releaseM = hold("/api/player/albums", (q) => q.get("offset") === String(firstAt("M")));
  touch(railEntry("M"), "pointerdown", 2);
  await settle();
  touch(rail, "pointerup", 2);
  const atLift = pin();
  releaseM();
  await settle();
  check("(d) a lift before M's rows land: the height kept until they land, then the whole pin let go, the rail back up",
    !!atLift && titleOf(rows()[0]).startsWith("M") && !PIN.some(css) && lower() === 0, [atLift, titleOf(rows()[0]), ...PIN.map(css), lower()]);
  check("(g) the pin aligns the list's rows to its start while it holds, and that goes with it", aligned === "start" && !css("alignContent"), [aligned, css("alignContent")]);
  // A finger down on E while Z's one row stands, the rail 87px lower; E's rows are taller than the window.
  touch(Z, "pointerdown", 5, point);
  await settle();
  touch(rail, "pointerup", 5, point);
  const low = lower(), E = railEntry("E"), pE = { clientX: E.box().left + 10, clientY: E.box().top + 9 }, fromE = log.length;
  const releaseE = hold("/api/player/albums", (q) => q.get("offset") === String(firstAt("E")));
  touch(E, "pointerdown", 6, pE);
  await settle();
  releaseE();
  await settle();
  check("(h) E's rows in under that finger, taller than the window uncapped: the rail where the jump found it, the pin fixed, its overflow clipped",
    low === 87 && titleOf(rows()[0]).startsWith("E") && Math.ceil(rows().length / layout.cols) * layout.rowH > layout.innerHeight
      && lower() === 87 && !!pin() && css("overflow") === "clip", [low, titleOf(rows()[0]), rows().length, lower(), pin(), css("maxHeight"), css("overflow")]);
  touch(rail, "pointermove", 6, pE);
  await settle();
  check("(i) a move where that finger went down asks for no second offset, the callout still E",
    same(offsetsAsked(fromE), [firstAt("E")]) && callout.textContent === "E", [offsetsAsked(fromE), callout.textContent]);
  touch(rail, "pointerup", 6, pE);
  check("(j) its lift lets the whole pin go, the rail back up", !PIN.some(css) && lower() === 0, [...PIN.map(css), lower()]);
  E.fire("click", { detail: 0 }); // E's rows again, by a key with no finger down: the list taller than the window
  await settle();
  const tall = lower();
  touch(railEntry("M"), "pointerdown", 7);
  await settle();
  railEntry("Z").fire("click", { detail: 0 });
  await settle();
  check("(k) a key's jump to Z while a finger holds M, Z's rows in: the height kept, the rail where it stood",
    tall === 0 && titleOf(rows()[0]).startsWith("Z") && !!pin() && lower() === 0, [tall, titleOf(rows()[0]), pin(), lower()]);
  touch(rail, "pointerup", 7);
  check("(l) M's lift lets the whole pin go", !PIN.some(css) && lower() === 87, [...PIN.map(css), lower()]);
  // A filter committed while a finger holds the rail, its rows held: the
  // list it replaces, and what is pinned on it at the commit.
  const commit = async (words) => {
    const list = listEl();
    const release = hold("/api/player/albums");
    await type(field(), words);
    await advance(400);
    return { list, release, pinned: list.style.minHeight, styles: PIN.map((k) => list.style[k] || "") };
  };
  const fromZ = log.length;
  touch(Z, "pointerdown", 3);
  await settle();
  const zAsked = offsetsAsked(fromZ).includes(firstAt("Z")), zPin = pin();
  let c = await commit("Album");
  check("(e) a filter committed once the finger's jump to Z is asked, pinned and its rows in, the finger still down: the old list's whole pin let go at the commit",
    holds.size === 0 && titleOf(c.list.children[0]).startsWith("Z") && !c.pinned && zAsked && !!zPin && !c.styles.some(Boolean),
    [holds.size, titleOf(c.list.children[0]), zAsked, zPin, ...c.styles]);
  c.release();
  await settle();
  const releaseM2 = hold("/api/player/albums", (q) => q.get("offset") === String(firstAt("M")));
  touch(railEntry("M"), "pointerdown", 4);
  await settle();
  c = await commit(" 0");
  check("(f) a filter committed while the jump's rows are held: the height kept", holds.size === 0 && !!c.pinned, [holds.size, c.pinned]);
  c.release();
  releaseM2();
  await settle();
};

S.TestAScrubWritesItsPlaceOnceAtItsLift = async () => {
  await rig("/albums?sort=title");
  const rail = railNav();
  let under = null;
  doc.elementFromPoint = () => under;
  const finger = (type, k, id = 4) => {
    under = railEntry(k);
    rail.fire(type, { target: type === "pointerdown" ? under : rail, pointerType: "touch", pointerId: id, isPrimary: true, clientX: 0, clientY: 0 });
  };
  const placeStart = () => here().state?.place?.start;
  // A drag across every live letter, each one's rows in before the next move.
  let w = H.replaces;
  finger("pointerdown", "A");
  await settle();
  for (const k of LETTERS.slice(1)) {
    finger("pointermove", k);
    await settle();
  }
  const during = H.replaces - w;
  finger("pointerup", "Z");
  await settle();
  check("a drag across every live letter, each one's rows in before the next move, writes no place as it goes", during === 0 && titleOf(rows()[0]).startsWith("Z"), during);
  check("its lift writes one, Z's", H.replaces - w === 1 && placeStart() === firstAt("Z"), [H.replaces - w, placeStart(), firstAt("Z")]);
  // Z's rows held past the lift: its place is written once they land.
  w = H.replaces;
  finger("pointerdown", "M", 5);
  await settle();
  const releaseZ = hold("/api/player/albums", (q) => q.get("offset") === String(firstAt("Z")));
  finger("pointermove", "Z", 5);
  await settle();
  finger("pointerup", "Z", 5);
  await settle();
  const atLift = H.replaces - w;
  releaseZ();
  await settle();
  check("a lift before Z's rows land writes nothing then, and Z's place once they do", atLift === 0 && H.replaces - w === 1 && placeStart() === firstAt("Z"),
    [atLift, H.replaces - w, placeStart()]);
  // A key's jump and a mouse's write theirs as their rows land.
  w = H.replaces;
  railEntry("C").fire("click", { detail: 0 });
  await settle();
  check("a key's jump writes its place as its rows land", H.replaces - w === 1 && placeStart() === firstAt("C"), [H.replaces - w, placeStart()]);
  railEntry("G").fire("pointerdown", { pointerType: "mouse", pointerId: 1, isPrimary: true });
  railEntry("G").fire("click", { detail: 1 });
  await settle();
  check("and so does a mouse's", H.replaces - w === 2 && placeStart() === firstAt("G"), [H.replaces - w, placeStart()]);
  // A key's jump, and Back to the top, while a finger holds the rail: each
  // writes its place as its rows land, and the finger's lift writes no other.
  finger("pointerdown", "M", 7);
  await settle();
  w = H.replaces;
  railEntry("Z").fire("click", { detail: 0 });
  await settle();
  const atZ = H.replaces - w;
  finger("pointerup", "M", 7);
  await settle();
  check("a key's jump to Z while a finger holds M: one write as its rows land, Z's, the lift's none", atZ === 1 && H.replaces - w === 1 && placeStart() === firstAt("Z"),
    [atZ, H.replaces - w, placeStart()]);
  finger("pointerdown", "M", 8);
  await settle();
  w = H.replaces;
  button("Back to the top").fire("click", { detail: 1 });
  await settle();
  const atLanding = H.replaces - w;
  finger("pointerup", "M", 8);
  await settle();
  check("Back to the top while a finger holds M: one write as its rows land, from 0, the lift's none",
    atLanding === 1 && H.replaces - w === 1 && placeStart() === 0, [atLanding, H.replaces - w, placeStart()]);
  // A scrub whose page its route left by its lift writes nothing there.
  finger("pointerdown", "K", 6);
  await settle();
  await navigate(tile(2));
  w = H.replaces;
  finger("pointerup", "K", 6);
  await settle();
  check("a lift after the list's route moved on writes nothing", H.replaces === w && location.pathname.startsWith("/album/"), [H.replaces - w, location.pathname]);
};

S.TestALiftCompletesTheJumpItsHoldCutShort = async () => {
  const { rail } = await shortWindow({ albums: 100 });
  layout.tail = 0; // no room below the list, so the held height can stop a jump's scroll short of the edge
  const place = () => here().state.place, triple = () => [rectOf(rows()[0]).top, place().anchor, place().delta];
  const at = (n) => ({ clientX: n.box().left + 10, clientY: n.box().top + 9 });
  const touch = async (n, type, id, o) => { n.fire(type, { pointerType: "touch", pointerId: id, isPrimary: true, ...o }); await settle(); };
  const down = (k, id) => touch(railEntry(k), "pointerdown", id, at(railEntry(k))), lift = (id) => touch(rail, "pointerup", id);
  const key = async (k) => { railEntry(k).fire("click", { detail: 0 }); await settle(); };
  const heldFor = (k) => hold("/api/player/albums", (q) => q.get("offset") === String(firstAt(k)));
  const free = async (...releases) => { for (const r of releases) r(); await settle(); };
  const toZ = async () => { await down("Z", 9); await lift(9); }; // Z's one row then stands, the window at 280, as far as it goes
  await toZ();
  const grew = [];
  let n = codeScrolls.length, releaseM = heldFor("M");
  await down("M", 1);
  await lift(1);
  grew.push(codeScrolls.length - n);
  await free(releaseM);
  grew.push(codeScrolls.length - n);
  n = codeScrolls.length;
  releaseM = heldFor("M");
  await down("M", 2);
  const releaseZ = heldFor("Z");
  await touch(rail, "pointermove", 2, at(railEntry("Z")));
  await lift(2);
  grew.push(codeScrolls.length - n);
  await free(releaseM, releaseZ);
  grew.push(codeScrolls.length - n);
  check("(m3) a lift before its jump's rows land scrolls nothing, and their landing scrolls once", same(grew, [0, 1, 0, 1]), grew);
  await toZ();
  const releaseE = heldFor("E");
  await down("E", 3);
  await free(releaseE);
  await lift(3);
  check("(m1) a finger's jump to E whose rows land under the held height, its scroll stopped 55px short: the lift completes it and writes that place",
    same(triple(), [65, 16, 0]), triple());
  await down("M", 4);
  n = codeScrolls.length;
  await lift(4);
  check("(m2) then a finger's jump to M, whose rows are taller than the window and stand at the edge: its lift scrolls nothing",
    titleOf(rows()[0]).startsWith("M") && Math.ceil(rows().length / layout.cols) * layout.rowH > layout.innerHeight && rectOf(rows()[0]).top === 65 && codeScrolls.length === n,
    [titleOf(rows()[0]), rows().length, rectOf(rows()[0]).top, codeScrolls.length - n]);
  await toZ();
  await down("M", 5);
  await key("E");
  await lift(5);
  check("(m5) a key's jump to E while a finger holds M, cut short as it lands: the finger's lift completes it and writes that place", same(triple(), [65, 16, 0]), triple());
  await toZ();
  await down("M", 6);
  await key("E");
  scrollTo(win.scrollY - 100); // the reader's own scroll up, which is no code scroll
  await settle();
  const y = win.scrollY;
  n = codeScrolls.length;
  await lift(6);
  check("(m6) the same, the reader scrolling up after E's landing: the lift leaves the window where the reader put it",
    win.scrollY === y && codeScrolls.length === n, [win.scrollY - y, codeScrolls.length - n]);
  await toZ();
  scrollTo(100);
  await settle();
  await advance(500); // the reader's own write
  let w = H.replaces;
  const releaseE2 = heldFor("E");
  await down("E", 7);
  await free(releaseE2); // E's landing moves the window from 100 to 280, under the held height
  await advance(500);
  const during = H.replaces - w, dDuring = place().delta;
  w = H.replaces;
  await lift(7);
  const atLift = H.replaces - w;
  w = H.replaces;
  await advance(500);
  const got = [during, dDuring, atLift, H.replaces - w, ...triple()];
  check("(m7) the scroll writer writes E's cut-short landing while the finger holds; the lift completes the jump and writes it, and the writer then writes the completed place",
    same(got, [1, 55, 1, 1, 65, 16, 0]), got);
};

S.TestAFrameQueuedBeforeABoostAppendsNothing = async () => {
  if (!boostScript) {
    check("app.js's boost router is given", false, "no boost script");
    return;
  }
  await rig("/albums?sort=title");
  railEntry("M").fire("click", { detail: 0 });
  for (let i = 0; i < 50 && rows().length === 0; i++) await turn();
  const list = listEl();
  const n = list.children.length;
  const queued = frames.splice(0);
  check("M's first rows are in, a frame holding the rest of its page", n > 0 && n < 60 && queued.length > 0 && titleOf(rows()[0]).startsWith("M"), [n, queued.length]);
  await navigate(doc.getElementById("primary-nav").querySelector('a[href="/stats"]'));
  check("an operator page replaces the list", location.pathname === "/stats" && !list.isConnected, [location.pathname, list.isConnected]);
  for (const f of queued) f(0);
  await settle();
  check("the frame, let go after, appends nothing to the list its page left", list.children.length === n, [list.children.length, n]);
};

// gridFrameBeforeABoost: a detail page whose 45 albums chunkAppend fills,
// opened from the artists' list by the link open names, its first 40 in and
// a frame holding the rest, then an operator page replacing it through app.js's
// own boost router: let go after, the frame appends nothing to its grid.
async function gridFrameBeforeABoost(open) {
  if (!boostScript) {
    check("app.js's boost router is given", false, "no boost script");
    return;
  }
  manyAlbums = 45;
  await rig("/artists", { library: { artists: 20 } });
  const artists = listEl();
  open().fire("click", { detail: 1 });
  for (let i = 0; i < 50 && (listEl() === artists || !listEl()?.children.length); i++) await turn();
  const grid = listEl();
  const n = grid?.children.length;
  const queued = frames.splice(0);
  check("its first 40 albums are in, a frame holding the rest", grid !== artists && n === 40 && queued.length > 0, [n, queued.length]);
  await navigate(doc.getElementById("primary-nav").querySelector('a[href="/stats"]'));
  check("an operator page replaces it", location.pathname === "/stats" && !grid?.isConnected, [location.pathname, grid?.isConnected]);
  for (const f of queued) f(0);
  await settle();
  check("the frame, let go after, appends nothing to the grid its page left", grid?.children.length === 40, grid?.children.length);
}

S.TestAnArtistsAlbumsFrameQueuedBeforeABoostAppendsNothing = () => gridFrameBeforeABoost(() => tile(2));

S.TestTheFavoritesFrameQueuedBeforeABoostAppendsNothing = () =>
  gridFrameBeforeABoost(() => doc.getElementById("player-sections").querySelectorAll("a").find((a) => a.dataset.section === "favorites"));

S.TestTheOldRailTakesNoScrubWhileAFiltersRowsAreHeld = async () => {
  await rig("/albums?sort=title");
  const rail = railNav();
  const callout = rail.querySelector(".az-callout");
  let under = railEntry("M");
  doc.elementFromPoint = () => under;
  const finger = (type, id, o = {}) => rail.fire(type, { target: rail, pointerType: "touch", pointerId: id, isPrimary: true, clientX: 0, clientY: 0, ...o });
  finger("pointerdown", 1, { target: under });
  await settle();
  check("a finger down on M jumps there, the callout saying M", titleOf(rows()[0]).startsWith("M") && callout.textContent === "M" && !callout.hidden,
    [titleOf(rows()[0]), callout.textContent]);
  // The filter commits while the finger holds the rail, its rows held.
  const release = hold("/api/player/albums");
  await type(field(), "Album 1");
  await advance(400);
  const from = log.length;
  check("the filter's rows are on their way", holds.size === 0 && listGets("/api/player/albums").length > 0, holds.size);
  check("the commit ends the scrub at once: the callout hidden, the finger's capture released", callout.hidden && same(rail.releases || [], [1]),
    [callout.hidden, callout.textContent, rail.releases]);
  under = railEntry("Z");
  finger("pointermove", 1);
  await settle();
  check("the finger's move after the commit asks for nothing, the callout still hidden", offsetsAsked(from).length === 0 && callout.hidden,
    [offsetsAsked(from), callout.textContent, callout.hidden]);
  finger("pointerup", 1);
  under = railEntry("C");
  finger("pointerdown", 2, { target: under });
  finger("pointermove", 2);
  await settle();
  check("a new finger on the old rail, its rows still held, is not taken: no request, no callout, no capture",
    offsetsAsked(from).length === 0 && callout.hidden && !(rail.captures || []).includes(2), [offsetsAsked(from), callout.hidden, rail.captures]);
  finger("pointerup", 2);
  release();
  await settle();
  const want = titleOrder().filter((a) => fold(a.title).includes("ALBUM1") || fold(a.albumArtist).includes("ALBUM1"));
  check("the filtered list stands from its first row under a rail of its own", titleOf(rows()[0]) === want[0].title && railNav() !== rail && !!railNav(),
    [titleOf(rows()[0]), want[0].title]);
};

// ---- The bar's links from an operator page (backlog B1061) ----
//
// The bar is mounted on every page, so its title and its cover, links to the
// album of what it plays, are there on an operator page, where route()
// renders nothing: boot.js leaves such a link to the boost router, which
// swaps the album in with one history entry, the same audio element playing
// on, or to the browser's own load with boost off.

// barRows are an album's rows, each naming its album, which this browser plays.
const barRows = (a) => [1, 2].map((n) => ({ id: `${a.id}-${n}`, path: `Lib/${a.id}/0${n}.flac`, title: `${a.title} ${n}`, track: n, albumId: a.id,
  codec: "FLAC", rateHz: 44100, bits: 16, duration: 300, play: { kind: "universal", contentType: "audio/flac" } }));
const npBar = () => doc.getElementById("nowplaying");
const mainHeading = () => doc.querySelector("main h1")?.textContent || "";
const albumShown = (id) => location.pathname === `/album/${id}` && !!doc.getElementById("player-view")?.querySelector(".detail");
// ownClick follows a player link on a player page and says what it took: the
// requests for a page (X-Bridge-Partial, a boost's) made while it ran, the
// history entries it pushed, and whether its route rendered in the player view
// it began in.
async function ownClick(link) {
  const view = doc.getElementById("player-view");
  const asked = log.length;
  const pushes = H.pushes;
  await navigate(link);
  return { pages: log.slice(asked).filter((e) => e.partial).map((e) => e.path), pushed: H.pushes - pushes, sameView: doc.getElementById("player-view") === view };
}

S.TestABarLinkOnAnOperatorPageRendersItsPage = async () => {
  if (!boostScript) {
    check("app.js's boost router is given", false, "no boost script");
    return;
  }
  await rig("/albums");
  const a = lib.albums[0];
  a.artworkMBID = "local-a";
  lib.tracks.set(a.id, barRows(a));
  // A player link on a player page stays the player's own (CON025).
  const own = await ownClick(tile(0));
  check("a player link on a player page asks the server for no page", own.pages.length === 0, own.pages);
  check("and renders its album in the player view it began in", own.sameView && albumShown(a.id), [own.sameView, location.pathname]);
  check("pushing one history entry", own.pushed === 1, own.pushed);
  await navigate(button("Play"));
  const el = doc.getElementById("bridge-audio");
  check("this browser plays the album", location.pathname === `/album/${a.id}` && el?.paused === false, [location.pathname, el?.paused]);
  await navigate(doc.getElementById("primary-nav").querySelector('a[href="/stats"]'));
  // The cover is no link since CON025's Now Playing: the opener over it opens
  // /now (TestTheBarsOpenerOpensNowFromAnOperatorPage), the title the album.
  check("an operator page is in, the bar's title linking to the album and its cover to nothing", location.pathname === "/stats" && !doc.getElementById("player-view") &&
    npBar()?.querySelector(".np-title a")?.attrs.href === `/album/${a.id}` && !npBar()?.querySelector(".np-art a"),
    [location.pathname, npBar()?.querySelector(".np-title a")?.attrs.href, npBar()?.querySelector(".np-art a")?.attrs.href]);
  for (const [what, sel] of [["the bar's title", ".np-title a"]]) {
    const pushes = H.pushes;
    const calls = el.calls.length;
    await navigate(npBar().querySelector(sel));
    const heading = doc.getElementById("player-title")?.textContent;
    check(`${what} renders its album there`, albumShown(a.id) && heading === a.title, [location.pathname, heading, mainHeading()]);
    check(`${what} pushes one history entry`, H.pushes === pushes + 1 && H.index === H.entries.length - 1, [H.pushes - pushes, H.index, H.entries.length]);
    check(`${what}: the same audio element plays on, neither paused nor loaded`,
      doc.getElementById("bridge-audio") === el && el.paused === false && el.calls.length === calls, el.calls.slice(calls));
    await back();
    check(`${what}: Back returns to the operator page in one step`, location.pathname === "/stats" && !doc.getElementById("player-view") && mainHeading() === "Stats",
      [location.pathname, mainHeading()]);
  }
  // A boost that fails: the page is loaded as it always was, nothing pushed.
  fail(`/album/${a.id}`);
  const pushes = H.pushes;
  await navigate(npBar().querySelector(".np-title a"));
  check("a boost that fails loads the album's page as it always has, pushing nothing", same(loads, [`http://x/album/${a.id}`]) && H.pushes === pushes,
    [loads, H.pushes - pushes]);
};

// With app.js's router listening before boot.js's (rig's routerFirst), a
// player link on a player page is still the player's: the router leaves it to
// boot.js wherever the page holds a player view, whichever listener hears the
// click first.
S.TestAPlayerLinkOnAPlayerPageIsThePlayersWhicheverListenerComesFirst = async () => {
  if (!boostScript) {
    check("app.js's boost router is given", false, "no boost script");
    return;
  }
  await rig("/albums", { routerFirst: true });
  const a = lib.albums[0];
  const own = await ownClick(tile(0));
  check("the router listening first, a player link on a player page asks the server for no page", own.pages.length === 0, own.pages);
  check("and renders its album in the player view it began in", own.sameView && albumShown(a.id) && title() === a.title,
    [own.sameView, location.pathname, title()]);
  check("pushing one history entry", own.pushed === 1, own.pushed);
};

// bridgeState is the bridge's player playing entry 11 of a queue of two rows
// of album id, as GET now and GET queue answer it.
function bridgeState(id) {
  const epoch = "e1".repeat(16);
  const path = `Lib/${id}/01.flac`;
  return {
    now: {
      epoch, revision: 3, at: SNAP, running: true, why: "", offered: true, offeredWhy: "", transport: "playing", starting: false, pending: "", hold: "none",
      release: { state: "confirmed" }, commands: ["stop", "pause", "repeat", "replace", "append", "delete", "play", "next", "previous", "index", "seek"],
      silent: false, tone: false, generation: "0123456789abcdef.1", token: 1, length: 2, queueRev: 2, selected: 11, repeat: false,
      track: { entry: 11, path, named: true, title: "Heard", artist: "Artist", album: "Album", codec: "FLAC", bits: 16, rateHz: 44100, channels: 2, duration: 300 },
      anchor: { id: 4, occurrence: 1, entry: 11, seconds: 10, at: SNAP, advancing: true }, signal: null, seek: true,
      lastStop: { reason: "", entry: 0 }, lastAttempt: { seq: 0, failed: false, busy: false, denied: false }, operations: [],
    },
    queue: { epoch, readAt: 3, queueRev: 2, token: 1, selected: 11, entries: [11, 12].map((e) => ({ id: e, path: `Lib/${id}/0${e - 10}.flac`,
      track: { path: `Lib/${id}/0${e - 10}.flac`, title: e === 11 ? "Heard" : "Next", albumId: id, artworkMBID: "local-a" } })) },
  };
}

S.TestTheBridgesBarLinkOnAnOperatorPageRendersItsPage = async () => {
  if (!boostScript) {
    check("app.js's boost router is given", false, "no boost script");
    return;
  }
  // An operator page loaded afresh, the bridge's player chosen and playing an
  // entry of the library's first album (its id is its place's, hex(1)).
  const id = hex(1);
  bridgeNow = bridgeState(id);
  await rig("/stats", { operator: true, output: "bridge" });
  lib.tracks.set(id, barRows(lib.albums[0]));
  win.dispatchEvent({ type: "bridge:player-stream", detail: { kind: "open", serial: 1 } });
  win.dispatchEvent({ type: "bridge:player", detail: { data: JSON.stringify(bridgeNow.now), serial: 1 } });
  await settle();
  const link = npBar()?.querySelector(".np-title a");
  check("the bar shows the bridge's entry, its title linking to its album", npBar()?.dataset.output === "bridge" && link?.attrs.href === `/album/${id}`,
    [npBar()?.dataset.output, link?.attrs.href]);
  const pushes = H.pushes;
  const sent = log.filter((e) => e.method !== "GET").length;
  await navigate(link);
  check("the bridge's title renders its album there", albumShown(id), [location.pathname, mainHeading()]);
  check("one history entry, and nothing sent to the bridge's player", H.pushes === pushes + 1 && log.filter((e) => e.method !== "GET").length === sent,
    [H.pushes - pushes, log.filter((e) => e.method !== "GET").map((e) => e.path)]);
  await back();
  check("Back returns to the operator page in one step", location.pathname === "/stats" && !doc.getElementById("player-view") && mainHeading() === "Stats",
    [location.pathname, mainHeading()]);
};

S.TestABarLinkWithTheBoostRouterOffIsTheBrowsersOwnLoad = async () => {
  if (boostScript) {
    check("no boost router is given: boost is off", false, boostScript);
    return;
  }
  // An operator page loaded afresh, this browser's queue restored, paused,
  // as a load onto an operator page restores it.
  const id = hex(1);
  store.set("bridge-player-queue", JSON.stringify({ queue: barRows({ id, title: "A Album 0000" }), index: 0, shuffle: false, repeat: "off", at: 0, albumArt: null }));
  await rig("/stats", { operator: true });
  const link = npBar()?.querySelector(".np-title a");
  check("the operator page's bar links its track to its album", link?.attrs.href === `/album/${id}`, link?.attrs.href);
  const pushes = H.pushes;
  const ev = link?.fire("click", { detail: 1 });
  await settle();
  check("the click is left to the browser, which loads the album's page, and the player pushes nothing",
    !!ev && ev.defaultPrevented === false && H.pushes === pushes && location.pathname === "/stats" && mainHeading() === "Stats",
    [ev?.defaultPrevented, H.pushes - pushes, location.pathname]);
};

// ---- The dashboard's Camelot wheel (backlog B1850) ----
//
// A key of the wheel lists its tracks on a player page, which the boost router
// swaps in over the dashboard, this browser playing on. With boost off nothing
// would bring the dashboard back at Back, so the key is an ordinary load.

// KEY is a key of the wheel and KEY_ROWS its tracks, as GET
// /api/library/browse answers them.
const KEY = "8A";
const KEY_ROWS = ["Anchor", "Beacon", "Cinder"].map((name) => ({ name, path: `Lib/Keys/${name}.flac`, sizeBytes: 1048576, codec: "FLAC", isUpscaled: false, isOptimized: false }));
const wheelKey = () => doc.getElementById("camelot-wheel")?.querySelector(`[data-code="${KEY}"]`) || null;

// opensAKey presses a key of the dashboard's wheel while this browser plays an
// album, then goes Back.
async function opensAKey(press) {
  if (!boostScript) return check("app.js's wheel and its boost router are given", false, "no boost script");
  wheelCounts = { [KEY]: KEY_ROWS.length };
  const el = await playingThenStats();
  lib.keys.set(KEY, KEY_ROWS);
  const key = wheelKey();
  check("the dashboard's wheel draws the key as a button, this browser playing", location.pathname === "/stats" && key?.attrs.role === "button" && el.paused === false,
    [location.pathname, key?.attrs, el.paused]);
  if (!key) return;
  const asked = log.length;
  const pushes = H.pushes;
  const calls = el.calls.length;
  press(key);
  await settle();
  const address = `/tracks?camelot=${KEY}`;
  const pages = log.slice(asked).filter((e) => e.partial).map((e) => `${e.path}?${e.query}`);
  check("the key's page is swapped in, at its whole address", location.pathname + location.search === address && !!doc.getElementById("player-view") && same(pages, [address]),
    [location.pathname + location.search, pages]);
  const reads = log.slice(asked).filter((e) => e.path === "/api/library/browse").map((e) => e.query.toString());
  check("the player asks the bridge once for that key's tracks and shows them", same(reads, [`camelot=${KEY}`]) && same(rows().map(titleOf), KEY_ROWS.map((t) => t.name)),
    [reads, rows().map(titleOf)]);
  check("one history entry is added", H.pushes === pushes + 1 && H.index === H.entries.length - 1 && here().url === address, [H.pushes - pushes, here().url]);
  await back();
  check("one Back returns to the dashboard, its wheel drawn again", location.pathname === "/stats" && !doc.getElementById("player-view") && mainHeading() === "Stats" && !!wheelKey(),
    [location.pathname, mainHeading(), !!wheelKey()]);
  // A full page load ends the document, and the audio element with it.
  check("no full page load, and the same audio element plays on, neither paused nor loaded",
    loads.length === 0 && doc.getElementById("bridge-audio") === el && el.paused === false && el.calls.length === calls, [loads, el.calls.slice(calls)]);
}

S["TestAKeyOfTheCamelotWheelLeavesTheMusicPlaying/AClick"] = () => opensAKey((key) => key.fire("click", { detail: 1 }));

S["TestAKeyOfTheCamelotWheelLeavesTheMusicPlaying/Enter"] = () => opensAKey((key) => key.fire("keydown", { key: "Enter" }));

S["TestAKeyOfTheCamelotWheelLeavesTheMusicPlaying/TheBoostRouterOff"] = async () => {
  if (!boostScript) return check("app.js's wheel is given, its boost router off", false, "no boost script");
  wheelCounts = { [KEY]: KEY_ROWS.length };
  await rig("/stats", { operator: true });
  const key = wheelKey();
  check("the dashboard's wheel draws the key as a button", key?.attrs.role === "button", key?.attrs);
  const asked = log.length;
  const pushes = H.pushes;
  key?.fire("click", { detail: 1 });
  await settle();
  check("a click is one ordinary load of the key's page", same(loads, [`/tracks?camelot=${KEY}`]), loads);
  check("no page is asked for to swap in, and nothing is pushed", !log.slice(asked).some((e) => e.partial) && H.pushes === pushes && location.pathname === "/stats" && !!wheelKey(),
    [log.slice(asked).filter((e) => e.partial).map((e) => e.path), H.pushes - pushes, location.pathname]);
};

// ---- A folder's and a key's lists past their first page (backlog B1840) ----
//
// The bridge answers a level of the library, and a harmonic key, 500 rows of
// each list at a time (browse, above). The page draws a folder's folders and
// then its tracks, or a key's tracks, and while the bridge has more of a list a
// foot stands under it: Show more, and how many of how many are shown.

const BROWSE = "/api/library/browse";
const four = (i) => String(i).padStart(4, "0");
const inDir = (dir, name) => (dir ? `${dir}/${name}` : name);
const folderRows = (dir, n, name = (i) => `Artist ${four(i)}`) => Array.from({ length: n }, (_, i) =>
  ({ name: name(i), path: inDir(dir, name(i)), trackCount: 2, totalSizeBytes: 2097152 }));
const trackRows = (dir, n, name = (i) => `Track ${four(i)}.flac`) => Array.from({ length: n }, (_, i) =>
  ({ name: name(i), path: inDir(dir, name(i)), sizeBytes: 1048576, codec: "FLAC", isUpscaled: false, isOptimized: false }));
// setLevel gives the folder at path its own folders and tracks.
function setLevel(path, folders, tracks) {
  lib.levels.set(path, { folders, tracks });
  return lib.levels.get(path);
}

const playerView = () => doc.getElementById("player-view");
const pageRows = () => playerView()?.querySelectorAll(".row") || [];
// showing is whether the page's rows are the level's first folders and then
// its first tracks, as many as said, each once, in the server's order.
const showing = (level, folders, tracks) => same(pageRows().map(titleOf),
  [...level.folders.slice(0, folders).map((f) => `📁 ${f.name}`), ...level.tracks.slice(0, tracks).map((t) => t.name)]);
// What the page shows, in short, for a check that fails: its rows counted run
// by run, folders and tracks, and what each foot says.
function whatShows() {
  const runs = [];
  for (const t of pageRows().map(titleOf)) {
    const kind = t.startsWith("📁") ? "folders" : "tracks";
    if (runs.at(-1)?.[1] !== kind) runs.push([0, kind, t]);
    runs.at(-1)[0] += 1;
  }
  return [...runs.map(([n, kind, t]) => `${n} ${kind} from ${t}`), ...feet().map((n) => n.textContent)];
}
// The feet on the page, and the one whose words hold what is said ("tracks",
// "500 of 647 folders"), with its Show more.
const feet = () => (playerView()?.querySelectorAll("button") || []).filter((b) => b.textContent === "Show more").map((b) => b.parentNode);
const footOf = (words) => feet().find((n) => n.textContent.includes(words)) || null;
const showMore = (noun) => footOf(noun)?.querySelector("button") || null;
// What describes a list's Show more, whose own words are the same under both.
const describes = (noun) => doc.getElementById(showMore(noun)?.attrs["aria-describedby"] || "none")?.textContent;
async function pressMore(noun) { showMore(noun)?.click(); await settle(); }
// The query of each request made of the endpoint since the log held from
// entries, as the page wrote it.
const browseAsks = (from = 0) => log.slice(from).filter((e) => e.path === BROWSE).map((e) => e.url.slice(BROWSE.length + 1));

async function goTo(url) {
  history.pushState({ scrollY: 0 }, "", url);
  win.dispatchEvent({ type: "popstate" });
  await settle();
}
async function drawAgain() { win.dispatchEvent({ type: "player:rerender" }); await settle(); }
// A variant job lands with its queue empty, which a folder's page draws again on.
async function jobLands() { win.dispatchEvent({ type: "bridge:upscale", detail: { settled: true } }); await settle(); }

S.TestAFolderShowsEveryRowOfItsLevel = async () => {
  const L = setLevel("", folderRows("", 647), trackRows("", 1204));
  await rig("/folders", { layout: { cols: 1 } });
  check("one request, and the level's first 500 folders, then its first 500 tracks", same(browseAsks(), ["path="]) && showing(L, 500, 500), [browseAsks(), whatShows()]);
  check("under each list, how many of how many it shows, which its button is described by", describes("folders") === "500 of 647 folders" && describes("tracks") === "500 of 1,204 tracks",
    [describes("folders"), describes("tracks"), whatShows()]);
  let from = log.length;
  await pressMore("folders");
  check("Show more under the folders asks for folders alone, after the last one shown", same(browseAsks(from), ["path=&afterFolder=Artist%200499"]), browseAsks(from));
  check("they go in before the first track, and their Show more goes, the tracks' as it was", showing(L, 647, 500) && !footOf("folders") && !!footOf("500 of 1,204 tracks"), whatShows());
  from = log.length;
  await pressMore("tracks");
  check("Show more under the tracks asks for tracks alone, after the last one shown", same(browseAsks(from), ["path=&afterTrack=Track%200499.flac"]), browseAsks(from));
  check("and stays while the bridge has more", showing(L, 647, 1000) && !!footOf("1,000 of 1,204 tracks"), whatShows());
  await pressMore("tracks");
  check("every folder and every track of the level is there once, in order, and no Show more is left", showing(L, 647, 1204) && feet().length === 0, whatShows());
};

S.TestAFoldersTwoListsLoadAtOnce = async () => {
  const L = setLevel("Lib", folderRows("Lib", 647), trackRows("Lib", 1204));
  await rig("/folders?path=Lib", { layout: { cols: 1 } });
  const folders = hold(BROWSE, (q) => q.has("afterFolder"), false, "folders");
  const tracks = hold(BROWSE, (q) => q.has("afterTrack"), false, "tracks");
  const from = log.length;
  const buttons = [showMore("folders"), showMore("tracks")];
  for (const b of buttons) { b?.click(); b?.click(); }
  await settle();
  check("each list's button, pressed twice at once, asks once", holds.size === 0 && same(browseAsks(from), ["path=Lib&afterFolder=Lib%2FArtist%200499", "path=Lib&afterTrack=Lib%2FTrack%200499.flac"]),
    [holds.size, browseAsks(from)]);
  for (const b of buttons) b?.click();
  await settle();
  check("and is disabled while its rows load, and pressed then asks for nothing", browseAsks(from).length === 2 && buttons.every((b) => b?.disabled === true),
    [browseAsks(from), buttons.map((b) => b?.disabled)]);
  tracks();
  await settle();
  check("the tracks' answer is drawn while the folders' is still to come", showing(L, 500, 1000), whatShows());
  folders();
  await settle();
  check("and then the folders': neither request ended the other", showing(L, 647, 1000) && showMore("tracks")?.disabled === false, whatShows());
};

S.TestAListWithNothingMoreHasNoButton = async () => {
  const even = setLevel("Even", folderRows("Even", 500), trackRows("Even", 500));
  const few = setLevel("Few", folderRows("Few", 3), []);
  setLevel("None", [], []);
  await rig("/folders?path=Even", { layout: { cols: 1 } });
  check("exactly 500 folders and 500 tracks, each page full and its cursor given: no Show more", showing(even, 500, 500) && feet().length === 0, whatShows());
  await goTo("/folders?path=Few");
  check("folders alone are one list, with no empty one under it", showing(few, 3, 0) && playerView().querySelectorAll(".rows").length === 1,
    [whatShows(), playerView().querySelectorAll(".rows").length]);
  await goTo("/folders?path=None");
  check("a level with neither says that nothing is here, and draws no list", viewText() === "Nothing here" && playerView().querySelectorAll(".rows").length === 0, viewText());
};

S.TestAPathGoesOutWholeInEveryRequest = async () => {
  const dir = "Lib/R&B + 50% off ";
  const L = setLevel(dir, folderRows(dir, 620, (i) => `A+B & 50% ${four(i)} `), trackRows(dir, 620, (i) => `C+D & 50% ${four(i)} `));
  const path = "path=Lib%2FR%26B%20%2B%2050%25%20off%20";
  const afterFolder = "afterFolder=Lib%2FR%26B%20%2B%2050%25%20off%20%2FA%2BB%20%26%2050%25%200499%20";
  const afterTrack = "afterTrack=Lib%2FR%26B%20%2B%2050%25%20off%20%2FC%2BD%20%26%2050%25%200499%20";
  await rig(`/folders?${path}`, { layout: { cols: 1 } });
  await pressMore("folders");
  await pressMore("tracks");
  check("a plus, an ampersand, a percent sign and a blank, inside and at the end, go out escaped in the folder's path and in each cursor",
    same(browseAsks(), [path, `${path}&${afterFolder}`, `${path}&${afterTrack}`]), browseAsks());
  check("so the rows after each cursor come, each once, in order", showing(L, 620, 620), whatShows());
  const from = log.length;
  await drawAgain();
  check("and so they do in what a redraw asks for", same([...browseAsks(from)].sort(), [path, `${path}&${afterFolder}&limit=120`, `${path}&${afterTrack}&limit=120`]) && showing(L, 620, 620),
    [browseAsks(from), whatShows()]);
};

S.TestAPageThatFailsLeavesItsListAndItsButton = async () => {
  const L = setLevel("Lib", [], trackRows("Lib", 1204));
  await rig("/folders?path=Lib", { layout: { cols: 1 } });
  const b = showMore("tracks");
  const words = footOf("tracks")?.textContent;
  b?.focus();
  fail(BROWSE);
  await pressMore("tracks");
  const why = "Could not load more: The list could not be read.";
  check("the rows stay, and one line beside the button, a status, says that no more came and why",
    showing(L, 0, 500) && footOf("500 of 1,204 tracks")?.textContent === words + why && footOf("tracks").querySelector('[role="status"]')?.textContent === why, whatShows());
  check("the button is live again, with the focus it had", !!b && b.isConnected && !b.disabled && doc.activeElement === b, [b?.disabled, focusOf()]);
  const from = log.length;
  await pressMore("tracks");
  check("pressed again, it brings the same page, and the line goes", same(browseAsks(from), ["path=Lib&afterTrack=Lib%2FTrack%200499.flac"]) && showing(L, 0, 1000) &&
    !viewText().includes("Could not load more"), [browseAsks(from), whatShows()]);
};

// lateAnswers opens a folder and a key of 1,204 tracks each. On each, begin
// makes the request under test, held where its abort reaches nothing; then the
// page is drawn again or, with boosted, replaced by an operator page through
// app.js's boost router, and the answer is let go: out of 1,300 tracks by then,
// so that whatever is drawn or kept of it shows, or, with broken, a failure.
// The page it was asked for must stay as it is, drawn again or left behind, and
// nothing be asked for, scrolled, retitled or, where the page had drawn nothing
// yet, hooked to a variant job; and the page's next draw shows deep tracks, as
// before.
async function lateAnswers(begin, { boosted = false, broken = false, deep = 500 } = {}) {
  if (boosted && !boostScript) return check("app.js's boost router is given", false, "no boost script");
  const fill = (n) => {
    lib.keys.set(KEY, trackRows("Keys", n));
    return setLevel("Lib", [], trackRows("Lib", n));
  };
  fill(1204);
  await rig("/albums", { layout: { cols: 1 } });
  let redraws = 0;
  win.addEventListener("player:rerender", () => { redraws += 1; });
  for (const [what, url] of [["a folder", "/folders?path=Lib"], ["a key", `/tracks?camelot=${KEY}`]]) {
    const L = fill(1204);
    const late = await begin(url);
    const waiting = holds.size === 0;
    const view = playerView();
    const bare = pageRows().length === 0;
    if (boosted) await navigate(doc.getElementById("primary-nav").querySelector('a[href="/stats"]'));
    else await drawAgain();
    const went = boosted ? location.pathname === "/stats" && !view.isConnected : view.isConnected && showing(L, 0, deep);
    const seen = () => [view.children.length, view.querySelectorAll(".row").length, view.textContent, log.length, codeScrolls.length, doc.title];
    const nodes = [...view.children];
    const before = seen();
    fill(1300);
    if (broken) fail(BROWSE);
    late();
    await settle();
    check(`${what}: the answer, come late, draws nothing, asks for nothing and scrolls nothing`,
      waiting && went && fails.size === 0 && same(seen(), before) && nodes.every((n, i) => view.children[i] === n),
      [waiting, went, fails.size, view.querySelectorAll(".row").length, log.length - before[3], doc.title]);
    if (boosted && bare) {
      redraws = 0;
      await jobLands();
      check(`${what}: and hooks nothing to a variant job`, waiting && redraws === 0, [waiting, redraws]);
    }
    fill(1204);
    await (boosted ? back() : drawAgain());
    check(`${what}: and no depth is kept of it`, waiting && showing(L, 0, deep), [waiting, whatShows()]);
  }
}
const heldFirstPage = async (url) => {
  const late = hold(BROWSE, null, true);
  await goTo(url);
  return late;
};
const heldFurtherPage = async (url) => {
  await goTo(url);
  const late = hold(BROWSE, (q) => q.has("afterTrack"), true);
  await pressMore("tracks");
  return late;
};
// The first page of a redraw of a list the reader had opened to 1,000, which
// asks for the rest once it has come.
const heldRedraw = async (url) => {
  await goTo(url);
  await pressMore("tracks");
  const late = hold(BROWSE, null, true);
  await drawAgain();
  return late;
};
// And that rest.
const heldRest = async (url) => {
  await goTo(url);
  await pressMore("tracks");
  const late = hold(BROWSE, (q) => q.has("afterTrack"), true);
  await drawAgain();
  return late;
};
for (const [name, begin, o] of [
  ["AFirstPageAfterARedraw", heldFirstPage, {}],
  ["AFirstPageAfterAnOperatorPage", heldFirstPage, { boosted: true }],
  ["AnOpenedListsFirstPageAfterARedraw", heldRedraw, { deep: 1000 }],
  ["AnOpenedListsFirstPageAfterAnOperatorPage", heldRedraw, { boosted: true, deep: 1000 }],
  ["AFurtherPageAfterARedraw", heldFurtherPage, {}],
  ["AFurtherPageAfterAnOperatorPage", heldFurtherPage, { boosted: true }],
  ["AFailedFurtherPageAfterAnOperatorPage", heldFurtherPage, { boosted: true, broken: true }],
  ["ARememberedRestAfterARedraw", heldRest, { deep: 1000 }],
  ["ARememberedRestAfterAnOperatorPage", heldRest, { boosted: true, deep: 1000 }],
  ["AFailedRememberedRestAfterARedraw", heldRest, { broken: true, deep: 1000 }],
]) S[`TestALateAnswerDrawsNothingOnAFoldersOrAKeysPage/${name}`] = () => lateAnswers(begin, o);

// lastPage opens a folder, focuses the Show more of its one list, presses it
// with the answer held, does what meanwhile does, and lets the answer go.
async function lastPage(level, noun, { focused = true, meanwhile = null } = {}) {
  lib.levels.set("Lib", level);
  await rig("/folders?path=Lib", { layout: { cols: 1 } });
  const b = showMore(noun);
  if (focused) b?.focus();
  const release = hold(BROWSE);
  await pressMore(noun);
  const waiting = holds.size === 0 && !!b?.disabled;
  meanwhile?.();
  release();
  await settle();
  return { b, waiting };
}
S["TestTheLastPageHandsOnItsButtonsFocus/ToTheFirstNewFolder"] = async () => {
  const L = { folders: folderRows("Lib", 647), tracks: [] };
  const { b, waiting } = await lastPage(L, "folders");
  check("the last page takes the button away, and the first new folder's link has the focus",
    waiting && !b.isConnected && showing(L, 647, 0) && doc.activeElement === pageRows()[500] && pageRows()[500].tagName === "A", [waiting, whatShows(), focusOf()]);
};
S["TestTheLastPageHandsOnItsButtonsFocus/ToTheFirstNewTrack"] = async () => {
  const L = { folders: [], tracks: trackRows("Lib", 620) };
  const { b, waiting } = await lastPage(L, "tracks");
  check("the first new track, which is no control, takes it by its tabindex of -1",
    waiting && !b.isConnected && showing(L, 0, 620) && doc.activeElement === pageRows()[500] && pageRows()[500].attrs.tabindex === "-1", [waiting, whatShows(), focusOf()]);
};
S["TestTheLastPageHandsOnItsButtonsFocus/ToTheListsLastRowWhereNoneCame"] = async () => {
  const L = { folders: [], tracks: trackRows("Lib", 620) };
  // The rows past the first page are removed from the library meanwhile.
  const { b, waiting } = await lastPage(L, "tracks", { meanwhile: () => { L.tracks = L.tracks.slice(0, 500); } });
  check("the page brings no row: the button goes, and the list's last row has the focus",
    waiting && !b.isConnected && showing(L, 0, 500) && doc.activeElement === pageRows()[499] && pageRows()[499].attrs.tabindex === "-1", [waiting, whatShows(), focusOf()]);
};
S["TestTheLastPageHandsOnItsButtonsFocus/NotWhereTheReaderMovedOn"] = async () => {
  const L = { folders: folderRows("Lib", 647), tracks: [] };
  const { b, waiting } = await lastPage(L, "folders", { meanwhile: () => crumbLink()?.focus() });
  check("the reader moved to the crumb while it loaded: the focus stays there", waiting && !b.isConnected && showing(L, 647, 0) && !!crumbLink() && doc.activeElement === crumbLink(),
    [waiting, whatShows(), focusOf()]);
};
S["TestTheLastPageHandsOnItsButtonsFocus/NotWhereTheButtonNeverHadIt"] = async () => {
  const L = { folders: folderRows("Lib", 647), tracks: [] };
  const { b, waiting } = await lastPage(L, "folders", { focused: false });
  check("pressed without the focus, the button hands none on: it stays on the heading", waiting && !b.isConnected && showing(L, 647, 0) && headingFocused(), [waiting, whatShows(), focusOf()]);
};
S["TestTheLastPageHandsOnItsButtonsFocus/NotBeforeTheLastPage"] = async () => {
  const L = { folders: [], tracks: trackRows("Lib", 1204) };
  const { b, waiting } = await lastPage(L, "tracks");
  check("a page with more after it gives the focus back to the button", waiting && b.isConnected && !b.disabled && showing(L, 0, 1000) && doc.activeElement === b,
    [waiting, whatShows(), focusOf()]);
};

S.TestAListEndsWhereTheBridgeBringsNothingNew = async () => {
  // A name that is no UTF-8 is sent with a mark in its place, here "?", which
  // the server orders before the bytes it stands for: the cursor made of it is
  // a place before every one of these names, and each page is the first again.
  const L = setLevel("Lib", [], trackRows("Lib", 1300, (i) => `T?r ${four(i)}.flac`));
  L.tracks.forEach((t, i) => { t.bytes = `Lib/T~r ${four(i)}.flac`; });
  const M = setLevel("Gone", folderRows("Gone", 620), []);
  await rig("/folders?path=Lib", { layout: { cols: 1 } });
  let from = log.length;
  await pressMore("tracks");
  await pressMore("tracks");
  check("a page whose cursor is the one that was sent ends its list: one request, the rows stay, no button", browseAsks(from).length === 1 && pageRows().length === 1000 && feet().length === 0,
    [browseAsks(from), whatShows()]);
  from = log.length;
  await drawAgain();
  check("and so it does in a redraw, which asks for the rest once", browseAsks(from).length === 2 && pageRows().length === 1000 && feet().length === 0, [browseAsks(from), whatShows()]);
  await goTo("/folders?path=Gone");
  const offered = !!showMore("folders");
  M.folders = M.folders.slice(0, 500);
  await pressMore("folders");
  check("and so does a page with no rows", offered && showing(M, 500, 0) && feet().length === 0, [offered, whatShows()]);
  // The server reads its rows and their count one after the other, so the count
  // can hold a row that no page brings.
  const N = setLevel("More", [], trackRows("More", 620));
  N.unlisted = 30;
  await goTo("/folders?path=More");
  const counted = !!footOf("500 of 650 tracks");
  await pressMore("tracks");
  check("and so does a page that is not full, whatever the count", counted && showing(N, 0, 620) && feet().length === 0, [counted, whatShows()]);
};

S.TestEachListKeepsItsDepthAndTheReaderTheirPlace = async () => {
  const L = setLevel("Lib", folderRows("Lib", 647), trackRows("Lib", 1204));
  setLevel("Lib/Artist 0003", [], trackRows("Lib/Artist 0003", 2));
  await rig("/folders?path=Lib", { layout: { cols: 1, rowH: 40, stacked: true } });
  await pressMore("tracks");
  // Where the 901st track stands in the window, which the first page does not
  // hold.
  const at = () => { const row = pageRows().find((n) => titleOf(n) === L.tracks[900].name); return row ? rectOf(row).top : null; };
  scrollTo(win.scrollY + (at() ?? 0) - layout.pinned - 20);
  await settle();
  const stood = at();
  check("the tracks opened to 1,000, the folders not, and the reader at the 901st track", showing(L, 500, 1000) && stood === layout.pinned + 20, [whatShows(), stood]);
  // This page has every row's height at once. WebKit has them only where
  // player.css shows a list's rows outright, which it does in a list-body.
  const lists = playerView().querySelectorAll(".rows");
  check("each list's rows lie in a list-body, whose rule a restored place needs in WebKit", lists.length === 2 && lists.every((n) => n.parentNode.classList.contains("list-body")),
    lists.map((n) => n.parentNode.className));
  let from = log.length;
  await jobLands();
  check("a variant job lands: the page asks for its first page, and then for the rest of the tracks alone, as deep as they were",
    same(browseAsks(from), ["path=Lib", "path=Lib&afterTrack=Lib%2FTrack%200499.flac&limit=500"]), browseAsks(from));
  check("500 folders and 1,000 tracks again, the same track at the same place", showing(L, 500, 1000) && stood !== null && at() === stood, [whatShows(), at(), stood]);
  await navigate(pageRows()[3]);
  const away = location.search;
  await back();
  check("and so after another folder and Back", away === "?path=Lib%2FArtist%200003" && location.search === "?path=Lib" && showing(L, 500, 1000) && stood !== null && at() === stood,
    [away, location.search, whatShows(), at(), stood]);
  from = log.length;
  await pressMore("folders");
  await drawAgain();
  check("the folders opened too, each list has its own depth", same([...browseAsks(from + 1)].sort(), ["path=Lib", "path=Lib&afterFolder=Lib%2FArtist%200499&limit=147", "path=Lib&afterTrack=Lib%2FTrack%200499.flac&limit=500"]) &&
    showing(L, 647, 1000), [browseAsks(from), whatShows()]);
};

S.TestAListOpenedPastTheServersBoundComesBackShorter = async () => {
  const L = setLevel("Lib", [], trackRows("Lib", 3400));
  await rig("/folders?path=Lib", { layout: { cols: 1 } });
  for (let i = 0; i < 5; i++) await pressMore("tracks");
  check("five more pages: 3,000 of 3,400 tracks", showing(L, 0, 3000) && !!footOf("3,000 of 3,400 tracks"), whatShows());
  const from = log.length;
  await drawAgain();
  check("a redraw asks for 2,000 past the first page, the most the bridge answers", same(browseAsks(from), ["path=Lib", "path=Lib&afterTrack=Lib%2FTrack%200499.flac&limit=2000"]), browseAsks(from));
  check("and shows 2,500 with the button, which goes on from there", showing(L, 0, 2500) && !!footOf("2,500 of 3,400 tracks"), whatShows());
  await pressMore("tracks");
  check("to 3,000 again", showing(L, 0, 3000), whatShows());
};

S.TestARestThatFailsLeavesTheFirstPageAndItsButton = async () => {
  const L = setLevel("Lib", folderRows("Lib", 647), trackRows("Lib", 1204));
  await rig("/folders?path=Lib", { layout: { cols: 1 } });
  await pressMore("folders");
  await pressMore("tracks");
  check("both lists opened", showing(L, 647, 1000), whatShows());
  fail(BROWSE, (q) => q.has("afterTrack"));
  await drawAgain();
  check("a redraw whose rest of the tracks fails: the first 500 with their button, the folders as they were", showing(L, 647, 500) && !!footOf("500 of 1,204 tracks") && fails.size === 0,
    [whatShows(), fails.size]);
  await pressMore("tracks");
  check("which brings the next page", showing(L, 647, 1000), whatShows());
};

S.TestAFolderNamedLikeAKeyHasADepthOfItsOwn = async () => {
  const L = setLevel(KEY, [], trackRows(KEY, 1204));
  const K = { folders: [], tracks: trackRows("Keys", 1204, (i) => `Key ${four(i)}.flac`) };
  lib.keys.set(KEY, K.tracks);
  await rig(`/folders?path=${KEY}`, { layout: { cols: 1 } });
  await pressMore("tracks");
  check("the folder opened to 1,000 tracks", showing(L, 0, 1000), whatShows());
  let from = log.length;
  await goTo(`/tracks?camelot=${KEY}`);
  check("the key of its name shows its first 500, asked for once", same(browseAsks(from), [`camelot=${KEY}`]) && showing(K, 0, 500), [browseAsks(from), whatShows()]);
  await pressMore("tracks");
  await pressMore("tracks");
  await goTo(`/folders?path=${KEY}`);
  check("and the folder still its 1,000 once the key shows all of its own", showing(L, 0, 1000), whatShows());
};

S.TestAKeyOfTheWheelShowsEveryTrackOfIt = async () => {
  if (!boostScript) return check("app.js's wheel and its boost router are given", false, "no boost script");
  const K = { folders: [], tracks: trackRows("Keys", 1204) };
  lib.keys.set(KEY, K.tracks);
  wheelCounts = { [KEY]: 1204 };
  await rig("/stats", { operator: true, layout: { cols: 1 } });
  wheelKey()?.fire("click", { detail: 1 });
  await settle();
  check("the key's page says how many tracks the key has, not how many it shows", viewText().startsWith("1,204 tracks in A minor (8A)") && showing(K, 0, 500) && !!footOf("500 of 1,204 tracks"),
    [viewText().slice(0, 60), whatShows()]);
  await pressMore("tracks");
  await pressMore("tracks");
  check("each request for more names the key", same(browseAsks(), [`camelot=${KEY}`, `camelot=${KEY}&afterTrack=Keys%2FTrack%200499.flac`, `camelot=${KEY}&afterTrack=Keys%2FTrack%200999.flac`]), browseAsks());
  check("every track of the key is there once, in order, and no Show more is left", showing(K, 0, 1204) && feet().length === 0, whatShows());
  await back();
  check("Back returns to Stats, its wheel drawn again", location.pathname === "/stats" && !playerView() && mainHeading() === "Stats" && !!wheelKey(), [location.pathname, mainHeading()]);
};

// ---- Now Playing, /now (CON025) ----
//
// The bar's opener, a player link to /now, opens the page that lays the bar
// out as itself: its view the heading, a crumb back and, while the bar is
// hidden, "Nothing playing". Leaving it docks the bar. The button in the
// extras that shows it (np-expand, B1995) is the same link: byEach names a
// scenario once for each, opener() the one the case follows.

let nowLink = ".np-open";
const opener = () => npBar()?.querySelector(nowLink) || null;
const byEach = (name, run) => {
  for (const [link, sel] of [["TheOpener", ".np-open"], ["TheButton", ".np-expand"]]) {
    S[`${name}/${link}`] = async () => { nowLink = sel; await run(); };
  }
};
const barButton = (label) => npBar()?.querySelectorAll("button").find((b) => b.attrs["aria-label"] === label) || null;
const nowView = () => doc.querySelector('#player-view[data-view="now"]');
const crumbsShown = () => doc.getElementById("player-crumb")?.querySelectorAll("a").map((a) => [a.textContent, a.attrs.href]) || [];
const pageHeading = () => doc.getElementById("player-title") || doc.querySelector("main h1");
const barShown = () => !npBar()?.hidden && doc.body.classList.contains("has-player-bar");
// The page's "Nothing playing" shows while the body holds no bar, by
// player.css's rule (TestNowIsKeyedOnTheViewsName pins it): its words in the
// view, and the body's class the bar keeps.
const saysNothing = () => (doc.getElementById("player-view")?.textContent || "").includes("Nothing playing") && !doc.body.classList.contains("has-player-bar");
// nowKeys are where a /now key could stand in the document: the view's name,
// and a class or data attribute of the body or the root that names now.
function nowKeys() {
  const out = nowView() ? ["the view's data-view"] : [];
  for (const n of [doc.body, doc.documentElement]) {
    if (/\bnow\b/i.test(n.className)) out.push(`${n.tagName} class ${n.className}`);
    for (const [k, v] of Object.entries(n.attrs)) if (k.startsWith("data-") && /\bnow\b/i.test(v)) out.push(`${n.tagName} ${k}=${v}`);
  }
  return out;
}
// hasOpener checks that the bar holds the link to Now Playing a case follows.
function hasOpener() {
  const o = opener();
  check("the bar holds the link, a player link to Now Playing", !!o && o.attrs.href === "/now" && "data-route" in o.attrs && !o.hidden, [!!o, o?.attrs, o?.hidden]);
  return o;
}

byEach("TestTheBarsOpenerOpensNowOnAPlayerPage", async () => {
  if (!boostScript) {
    check("app.js's boost router is given", false, "no boost script");
    return;
  }
  await rig("/albums");
  const a = lib.albums[0];
  lib.tracks.set(a.id, barRows(a));
  await navigate(tile(0));
  await navigate(button("Play"));
  const el = doc.getElementById("bridge-audio");
  await back();
  await readerAt(150, -37);
  const before = topRow();
  const view = doc.getElementById("player-view");
  const asked = log.length;
  const pushes = H.pushes;
  const calls = el.calls.length;
  const o = hasOpener();
  if (!o) return;
  await navigate(o);
  check("the opener renders Now Playing in the view it began in, pushing one entry", location.pathname === "/now" && doc.getElementById("player-view") === view &&
    !!nowView() && title() === "Now playing" && H.pushes === pushes + 1, [location.pathname, title(), H.pushes - pushes]);
  check("asking the server for no page, and for nothing but reads", log.slice(asked).every((e) => !e.partial && e.method === "GET"),
    log.slice(asked).map((e) => [e.method, e.path, e.partial]));
  check("this browser plays on, its element called for nothing", el.paused === false && el.calls.length === calls, el.calls.slice(calls));
  check("Now playing has the focus", doc.activeElement === doc.getElementById("player-title"), doc.activeElement?.attrs?.id);
  check("its crumb is the page it came from, Albums", same(crumbsShown(), [["Albums", "/albums"]]), crumbsShown());
  await back();
  check("Back puts the list at row 150, at its delta", same(topRow(), before), [topRow(), before]);
  await navigate(opener());
  const gos = H.gos.length;
  const length = history.length;
  await navigate(crumb("Albums"));
  check("on a second visit its crumb goes back one entry, the list at row 150 at its delta",
    same(H.gos.slice(gos), [-1]) && history.length === length && location.pathname === "/albums" && same(topRow(), before), [H.gos.slice(gos), topRow(), before]);
  // The title there is its album's link, which pushes as any player link
  // does; Now Playing is no entry of a trail, so Albums stays the album's
  // crumb, and Now Playing opened from the album names the album.
  await navigate(opener());
  const titlePushes = H.pushes;
  await navigate(npBar().querySelector(".np-title a"));
  check("the title on Now Playing opens its album with one entry, the album's crumb Albums, never Now Playing",
    albumShown(a.id) && H.pushes === titlePushes + 1 && same(crumbsShown(), [["Albums", "/albums"]]), [location.pathname, H.pushes - titlePushes, crumbsShown()]);
  await navigate(opener());
  check("Now Playing opened from that album: its crumb is the album", same(crumbsShown(), [[a.title, `/album/${a.id}`]]), crumbsShown());
  const gos2 = H.gos.length;
  await navigate(crumb(a.title));
  check("which goes back one entry to it", same(H.gos.slice(gos2), [-1]) && albumShown(a.id), [H.gos.slice(gos2), location.pathname]);
});

// playingThenStats plays the library's first album in this browser, then
// leaves for Stats through the primary nav (the boost router's swap).
async function playingThenStats(o = {}) {
  await rig("/albums", o);
  const a = lib.albums[0];
  lib.tracks.set(a.id, barRows(a));
  await navigate(tile(0));
  await navigate(button("Play"));
  await navigate(doc.getElementById("primary-nav").querySelector('a[href="/stats"]'));
  return doc.getElementById("bridge-audio");
}

// opensNowFromStats follows the link from Stats: the boost router renders
// Now Playing with one entry, this browser's element (where given) playing on
// uncalled, nothing sent, the crumb Albums (an operator page is never a
// crumb), and Back returns to Stats in one step.
async function opensNowFromStats(el) {
  const o = hasOpener();
  if (!o || location.pathname !== "/stats") return;
  const asked = log.length;
  const pushes = H.pushes;
  const calls = el?.calls.length;
  await navigate(o);
  check("the boost router renders Now Playing there, its view named now", location.pathname === "/now" && !!nowView() && title() === "Now playing" &&
    log.slice(asked).some((e) => e.partial && e.path === "/now"), [location.pathname, title(), log.slice(asked).filter((e) => e.partial).map((e) => e.path)]);
  check("pushing one history entry", H.pushes === pushes + 1 && H.index === H.entries.length - 1, H.pushes - pushes);
  if (el) {
    check("this browser's element plays on, called for nothing", doc.getElementById("bridge-audio") === el && el.paused === false && el.calls.length === calls,
      el.calls.slice(calls));
  }
  check("nothing sent to the bridge's player", log.slice(asked).every((e) => e.method === "GET"), log.slice(asked).filter((e) => e.method !== "GET").map((e) => e.path));
  check("its crumb names Albums, never the operator page it came from", same(crumbsShown(), [["Albums", "/albums"]]), crumbsShown());
  await back();
  check("Back returns to Stats in one step", location.pathname === "/stats" && !doc.getElementById("player-view") && mainHeading() === "Stats",
    [location.pathname, mainHeading()]);
}

byEach("TestTheBarsOpenerOpensNowFromAnOperatorPage/ThisBrowser", async () => {
  if (!boostScript) return check("app.js's boost router is given", false, "no boost script");
  await opensNowFromStats(await playingThenStats());
});

byEach("TestTheBarsOpenerOpensNowFromAnOperatorPage/ThisBrowserTheRouterListeningFirst", async () => {
  if (!boostScript) return check("app.js's boost router is given", false, "no boost script");
  await opensNowFromStats(await playingThenStats({ routerFirst: true }));
});

byEach("TestTheBarsOpenerOpensNowFromAnOperatorPage/TheBridgesPlayer", async () => {
  if (!boostScript) return check("app.js's boost router is given", false, "no boost script");
  const id = hex(1);
  bridgeNow = bridgeState(id);
  await rig("/stats", { operator: true, output: "bridge" });
  lib.tracks.set(id, barRows(lib.albums[0]));
  win.dispatchEvent({ type: "bridge:player-stream", detail: { kind: "open", serial: 1 } });
  win.dispatchEvent({ type: "bridge:player", detail: { data: JSON.stringify(bridgeNow.now), serial: 1 } });
  await settle();
  await opensNowFromStats(null);
});

byEach("TestTheBarsOpenerOpensNowFromAnOperatorPage/TheBoostRouterOff", async () => {
  if (boostScript) return check("no boost router is given: boost is off", false, boostScript);
  const id = hex(1);
  store.set("bridge-player-queue", JSON.stringify({ queue: barRows({ id, title: "A Album 0000" }), index: 0, shuffle: false, repeat: "off", at: 0, albumArt: null }));
  await rig("/stats", { operator: true });
  const o = hasOpener();
  const pushes = H.pushes;
  const ev = o?.fire("click", { detail: 1 });
  await settle();
  check("the click is left to the browser, which loads Now Playing, and the player pushes nothing",
    !!ev && ev.defaultPrevented === false && H.pushes === pushes && location.pathname === "/stats" && mainHeading() === "Stats",
    [ev?.defaultPrevented, H.pushes - pushes, location.pathname]);
});

byEach("TestAClickWithAModifierOnALinkToNowIsTheBrowsers", async () => {
  if (!boostScript) return check("app.js's boost router is given", false, "no boost script");
  // This browser playing, Stats in: then Back to the album's page.
  await playingThenStats();
  const left = async () => {
    const at = location.pathname;
    const pushes = H.pushes;
    const asked = log.length;
    const out = [];
    for (const key of ["metaKey", "ctrlKey", "shiftKey", "altKey"]) {
      const ev = opener()?.fire("click", { detail: 1, [key]: true });
      await settle();
      out.push([key, !!ev && !ev.defaultPrevented && H.pushes === pushes && location.pathname === at && loads.length === 0 && !log.slice(asked).some((e) => e.partial)]);
    }
    return out;
  };
  const onStats = await left();
  check("on an operator page a click with Cmd, Ctrl, Shift or Alt is the browser's: the router takes nothing", location.pathname === "/stats" && onStats.every((x) => x[1]), [location.pathname, onStats]);
  await back();
  const onAlbum = await left();
  check("on a player page too: the player's navigation takes nothing", albumShown(lib.albums[0].id) && onAlbum.every((x) => x[1]), [location.pathname, onAlbum]);
  await navigate(opener());
  check("and the plain click after them opens Now Playing", location.pathname === "/now" && !!nowView(), location.pathname);
});

S.TestLeavingNowDocksTheBar = async () => {
  if (!boostScript) return check("app.js's boost router is given", false, "no boost script");
  // The bridge's player chosen and playing, so its Queue is on the bar.
  const id = hex(1);
  bridgeNow = bridgeState(id);
  await rig("/albums", { output: "bridge" });
  lib.tracks.set(id, barRows(lib.albums[0]));
  win.dispatchEvent({ type: "bridge:player-stream", detail: { kind: "open", serial: 1 } });
  win.dispatchEvent({ type: "bridge:player", detail: { data: JSON.stringify(bridgeNow.now), serial: 1 } });
  await settle();
  const menu = doc.getElementById("np-output-menu");
  const panel = doc.getElementById("np-queue");
  const ways = [
    ["Back", () => back()],
    ["its crumb", () => navigate(crumb("Albums"))],
    ["the title", () => navigate(npBar().querySelector(".np-title a"))],
    ["a nav link to Stats", () => navigate(doc.getElementById("primary-nav").querySelector('a[href="/stats"]'))],
    // Forward to the album its title opened, after Back to Now Playing.
    ["Forward", () => forward(), async () => { await navigate(npBar().querySelector(".np-title a")); await back(); }],
  ];
  for (const [i, [how, leave, before]] of ways.entries()) {
    const o = opener();
    if (!o) return check("the bar holds its opener", false, how);
    await navigate(o);
    if (before) await before();
    // More, then the queue or the menu: a press outside either closes it.
    barButton("More controls")?.click();
    (i % 2 ? barButton("Output: the bridge's player") : barButton("Queue"))?.click();
    await settle();
    const opened = location.pathname === "/now" && npBar().classList.contains("npbar-more") && (i % 2 ? !menu.hidden : !panel.hidden);
    // The focus inside the open one, as a keyboard leaves it, and every focus
    // the way out moves, recorded.
    (i % 2 ? menu : panel).querySelectorAll("button")[0]?.focus();
    const moved = [];
    const realFocus = El.prototype.focus;
    El.prototype.focus = function () { moved.push(this); return realFocus.call(this); };
    // The bar's height as its observer last wrote it: the page's on Now
    // Playing, and once it is left the docked bar's, which the observer writes
    // as the bar shrinks (what sits above the bar reads it).
    const barH = () => doc.documentElement.style.getPropertyValue("--np-bar-h");
    const pageH = barH();
    try {
      await leave();
    } finally {
      El.prototype.focus = realFocus;
    }
    check(`${how}: the bar's height variable the page's before (${layout.nowBarH}px), the docked bar's after (${layout.barH}px)`,
      pageH === `${layout.nowBarH}px` && barH() === `${layout.barH}px`, [pageH, barH()]);
    const expanded = ["More controls", "Queue", "Output: the bridge's player"].filter((l) => barButton(l)?.getAttribute("aria-expanded") !== "false");
    const focus = doc.activeElement;
    check(`${how} from Now Playing, More and ${i % 2 ? "the menu" : "the queue"} open, leaves no /now key in the document`,
      opened && location.pathname !== "/now" && nowKeys().length === 0, [opened, location.pathname, nowKeys()]);
    check(`${how}: the bar folded, its menu and its queue closed, every aria-expanded false`,
      !npBar().classList.contains("npbar-more") && menu.hidden && panel.hidden && expanded.length === 0, [npBar().className, menu.hidden, panel.hidden, expanded]);
    check(`${how}: the focus on the page's heading, outside the bar`, focus === pageHeading() && !npBar().contains(focus),
      [focus?.tagName, focus?.attrs?.id, focus?.textContent]);
    // The page's heading takes the focus before the bar docks, so the bar
    // moves none of its own on the way.
    check(`${how}: no focus moved into the bar or its panels on the way out`,
      moved.length > 0 && moved.every((n) => !npBar().contains(n) && !menu.contains(n) && !panel.contains(n)),
      moved.map((n) => [n.tagName, n.attrs?.id || n.attrs?.["aria-label"] || n.textContent]));
  }
};

// bridgePlaying boots the player at path on the bridge's output, playing, so
// its Queue is on the bar.
async function bridgePlaying(path = "/albums") {
  const id = hex(1);
  bridgeNow = bridgeState(id);
  await rig(path, { output: "bridge" });
  lib.tracks.set(id, barRows(lib.albums[0]));
  win.dispatchEvent({ type: "bridge:player-stream", detail: { kind: "open", serial: 1 } });
  win.dispatchEvent({ type: "bridge:player", detail: { data: JSON.stringify(bridgeNow.now), serial: 1 } });
  await settle();
}

S.TestThePhonesNavigationClosesTheQueueAndTheMenu = async () => {
  if (!boostScript) return check("app.js's phone navigation is given", false, "no script");
  await bridgePlaying();
  const toggle = doc.getElementById("nav-toggle");
  const header = doc.querySelector("header");
  const panel = doc.getElementById("np-queue");
  const menu = doc.getElementById("np-output-menu");
  for (const [what, onNow, label, shut] of [
    ["Now Playing's queue", true, "Queue", panel],
    ["Now Playing's output menu", true, "Output: the bridge's player", menu],
    ["a docked bar's queue", false, "Queue", panel],
  ]) {
    if (onNow && location.pathname !== "/now") await navigate(opener());
    if (!onNow && location.pathname === "/now") await back();
    barButton(label)?.click();
    await settle();
    const opened = !shut.hidden && (location.pathname === "/now") === onNow;
    toggle.click();
    await settle();
    check(`${what}: the hamburger opens the navigation and closes it, its aria-expanded false`,
      opened && header.dataset.navOpen === "true" && shut.hidden && barButton(label)?.getAttribute("aria-expanded") === "false",
      [opened, header.dataset.navOpen, shut.hidden, barButton(label)?.getAttribute("aria-expanded")]);
    toggle.click();
    await settle();
  }
};

S.TestAPageShownAgainFromTheBackForwardCacheHoldsNoOpenPanel = async () => {
  await bridgePlaying();
  const panel = doc.getElementById("np-queue");
  const menu = doc.getElementById("np-output-menu");
  // Left for another document and shown again from the cache: nothing else of
  // this document runs between the two.
  const awayAndBack = async () => {
    win.dispatchEvent({ type: "pagehide", persisted: true });
    win.dispatchEvent({ type: "pageshow", persisted: true });
    await settle();
  };
  for (const [what, onNow, label, shut, to] of [
    ["Now Playing's queue", true, "Queue", panel, "Queue"],
    ["Now Playing's output menu", true, "Output: the bridge's player", menu, "Output: the bridge's player"],
    ["a docked bar's queue, More open", false, "Queue", panel, "More controls"],
  ]) {
    if (onNow && location.pathname !== "/now") await navigate(opener());
    if (!onNow && location.pathname === "/now") await back();
    if (!onNow) barButton("More controls")?.click();
    barButton(label)?.click();
    await settle();
    // The focus inside it, as a keyboard leaves it.
    const inside = shut.querySelectorAll("button")[0] || null;
    inside?.focus();
    const opened = !!inside && !shut.hidden && doc.activeElement === inside;
    // Where the bar is one row, More folded folds the Queue button (player.css).
    if (!onNow) barButton("Queue").folded = true;
    await awayAndBack();
    const expanded = ["More controls", "Queue", "Output: the bridge's player"].filter((l) => barButton(l)?.getAttribute("aria-expanded") !== "false");
    check(`${what}: shown again from the cache closed, More folded, every aria-expanded false`,
      opened && shut.hidden && !npBar().classList.contains("npbar-more") && expanded.length === 0, [opened, shut.hidden, npBar().className, expanded]);
    check(`${what}: the focus on ${to}, shown`, doc.activeElement === barButton(to) && barButton(to).getClientRects().length > 0,
      [doc.activeElement?.tagName, doc.activeElement?.attrs?.["aria-label"]]);
    if (!onNow) barButton("Queue").folded = false;
  }
};

S.TestNowSaysWhatPlaysOnAColdLoad = async () => {
  await rig("/now");
  check("a cold load of /now renders Now Playing, its view named now", location.pathname === "/now" && !!nowView() && title() === "Now playing", [location.pathname, title()]);
  check("nothing playing and no player offered: the bar hidden, the page saying Nothing playing", !barShown() && saysNothing(),
    [npBar()?.hidden, doc.body.className, viewText()]);
  check("its crumb Albums", same(crumbsShown(), [["Albums", "/albums"]]), crumbsShown());

  // A player offered, its GET now answered after route(): the hidden bar
  // becomes this browser's strip, and the page's words follow the bar.
  const base = bridgeState(hex(1));
  const stopped = (o) => ({ ...base.now, transport: "stopped", track: null, anchor: null, ...o });
  bridgeNow = { now: stopped({ length: 0, selected: 0, queueRev: 1 }), queue: { ...base.queue, readAt: 1, queueRev: 1, selected: 0, entries: [] } };
  const { nowHeld } = await reload({ holdNow: true });
  check("reloaded with GET now still out: the bar hidden, the page saying Nothing playing", location.pathname === "/now" && !barShown() && saysNothing(),
    [npBar()?.hidden, viewText()]);
  nowHeld();
  await settle();
  const output = barButton("Output: this browser");
  check("GET now offering the player: the bar is this browser's strip, Output on it and no opener, the page's words giving way to it",
    barShown() && !!output && !output.hidden && opener()?.hidden === true, [npBar()?.hidden, doc.body.className, output?.hidden, opener()?.hidden]);
  // The player's state comes by the event stream, as a page's does.
  win.dispatchEvent({ type: "bridge:player-stream", detail: { kind: "open", serial: 1 } });
  win.dispatchEvent({ type: "bridge:player", detail: { data: JSON.stringify(bridgeNow.now), serial: 1 } });
  await settle();
  const asked = log.length;
  output?.click();
  doc.getElementById("np-output-menu")?.querySelectorAll("button").find((b) => b.textContent.startsWith("The bridge's player"))?.click();
  await settle();
  check("the bridge's player picked from the strip: nothing sent, its opener drawn, named Now playing",
    npBar()?.dataset.output === "bridge" && log.slice(asked).every((e) => e.method === "GET") && opener()?.hidden === false && opener()?.attrs["aria-label"] === "Now playing",
    [npBar()?.dataset.output, log.slice(asked).filter((e) => e.method !== "GET").map((e) => e.path), opener()?.hidden, opener()?.attrs["aria-label"]]);

  // Stopped with two queued: its words, its count, Queue and its commands.
  bridgeNow = { now: stopped({ revision: 4, length: 2, selected: 11, queueRev: 4 }), queue: { ...base.queue, readAt: 4, queueRev: 4 } };
  win.dispatchEvent({ type: "bridge:player", detail: { data: JSON.stringify(bridgeNow.now), serial: 1 } });
  await settle();
  const queue = barButton("Queue");
  check("the bridge stopped with two queued: Stopped, its count, Queue and Play live, its opener still drawn",
    npBar().querySelector(".np-title").textContent === "Stopped" && npBar().querySelector(".np-sub").textContent === "2 in the bridge's queue" &&
    !!queue && !queue.hidden && barButton("Play")?.disabled === false && opener()?.hidden === false && barShown() && !saysNothing(),
    [npBar().querySelector(".np-title").textContent, npBar().querySelector(".np-sub").textContent, queue?.hidden, barButton("Play")?.disabled, opener()?.hidden]);
  queue?.click();
  await settle();
  check("and its Queue lists them", doc.getElementById("np-queue")?.hidden === false && doc.getElementById("np-queue").querySelectorAll("li").length === 2,
    [doc.getElementById("np-queue")?.hidden, doc.getElementById("np-queue")?.querySelectorAll("li").length]);
  // Playing: the engine's track names its artist and its album.
  bridgeNow = { now: { ...base.now, revision: 5, queueRev: 4 }, queue: bridgeNow.queue };
  win.dispatchEvent({ type: "bridge:player", detail: { data: JSON.stringify(bridgeNow.now), serial: 1 } });
  await settle();
  check("the bridge playing: its track's artist and album, its title the album's link", npBar().querySelector(".np-sub").textContent === "Artist — Album" &&
    npBar().querySelector(".np-title a")?.attrs.href === `/album/${hex(1)}`, [npBar().querySelector(".np-sub").textContent, npBar().querySelector(".np-title a")?.attrs.href]);

  // This browser's saved queue, its row as the catalog sends one (an artist
  // and an album's id, no album's name), reloaded on /now: paused.
  store.set("bridge-player-output", "browser");
  const row = { path: `Lib/${hex(1)}/01.flac`, title: "First Light", artist: "Ada Fields", albumId: hex(1), track: 1, duration: 300, sizeBytes: 31457280,
    codec: "FLAC", rateHz: 44100, bits: 16, play: { kind: "universal", contentType: "audio/flac" } };
  store.set("bridge-player-queue", JSON.stringify({ queue: [row], index: 0, shuffle: false, repeat: "off", at: 42, albumArt: null }));
  bridgeNow = null;
  await reload();
  const el = doc.getElementById("bridge-audio");
  check("a reload stays on Now Playing", location.pathname === "/now" && !!nowView() && title() === "Now playing", [location.pathname, title()]);
  check("this browser's saved queue there: its track paused, its artist alone as its row says, its title the album's link, the page's words giving way",
    barShown() && el?.paused === true && npBar().querySelector(".np-title").textContent === "First Light" && npBar().querySelector(".np-sub").textContent === "Ada Fields" &&
    npBar().querySelector(".np-title a")?.attrs.href === `/album/${hex(1)}`,
    [npBar()?.hidden, el?.paused, npBar().querySelector(".np-title").textContent, npBar().querySelector(".np-sub").textContent, npBar().querySelector(".np-title a")?.attrs.href]);
};

// A page entered with the focus in a list's name filter, by Back, Forward or a
// link, has its heading focused, whatever page it is (CON025): the filter's
// own focus is kept only while its page draws itself again, and the search
// field's only while the page entered draws it (Now Playing does not).
S.TestEnteringAPageFromAListFilterFocusesItsHeading = async () => {
  if (!boostScript) return check("app.js's boost router is given", false, "no boost script");
  await rig("/albums");
  const a = lib.albums[0];
  lib.tracks.set(a.id, barRows(a));
  const section = (s) => doc.getElementById("player-sections").querySelectorAll("a").find((x) => x.dataset.section === s);
  // filtering puts the focus in the list's filter, as a reader's Tab does.
  const filtering = () => { const f = field(); f?.focus(); return !!f && doc.activeElement === f; };
  const onHeading = () => doc.activeElement === doc.getElementById("player-title");
  const where = () => [location.pathname, doc.activeElement?.tagName, doc.activeElement?.attrs?.id || doc.activeElement?.className];
  await navigate(tile(0));
  await navigate(button("Play"));
  await back();
  let f = filtering();
  await forward();
  check("Forward from Filter albums to an album: the album's heading takes the focus", f && albumShown(a.id) && onHeading(), [f, ...where()]);
  await back();
  await navigate(opener());
  await back();
  f = filtering();
  await forward();
  check("Forward from Filter albums to Now Playing: its heading takes the focus", f && location.pathname === "/now" && !!nowView() && onHeading(), [f, ...where()]);
  await back();
  await navigate(section("artists"));
  await back();
  f = filtering();
  await forward();
  check("Forward from Filter albums to the artists: their heading takes the focus, never their own filter", f && location.pathname === "/artists" && onHeading(), [f, ...where()]);
  f = filtering();
  await back();
  check("Back from Filter artists to the albums: their heading, never their filter", f && location.pathname === "/albums" && onHeading(), [f, ...where()]);
  await navigate(section("playlists"));
  await navigate(tile(0));
  await back();
  f = filtering();
  await forward();
  check("Forward from Filter playlists to a playlist: its heading", f && location.pathname === "/playlist/p0" && onHeading(), [f, ...where()]);
  await navigate(section("mixes"));
  await navigate(tile(0));
  await navigate(section("albums"));
  f = filtering();
  await back();
  check("Back from Filter albums to a smart mix: its heading", f && location.pathname === "/mix/m0" && onHeading(), [f, ...where()]);
  // The same page drawn again (a variant job landing) keeps the focus in its
  // filter, which its list keeps as it redraws.
  await forward();
  f = filtering();
  win.dispatchEvent({ type: "player:rerender" });
  await settle();
  check("the albums drawn again while their filter holds the focus: the focus stays in their filter", f && location.pathname === "/albums" && doc.activeElement === field(), [f, ...where()]);
  // Two characters typed into the search from the albums: /search, the caret
  // still in the field.
  const search = doc.getElementById("player-search-input");
  search.focus();
  await type(search, "ab");
  await advance(400);
  check("two characters of a search typed from the albums: the search's page, the caret still in its field",
    location.pathname === "/search" && doc.activeElement === search && search.value === "ab" && search.selectionStart === 2, [search.value, search.selectionStart, ...where()]);
  await navigate(opener());
  await back();
  search.focus();
  await forward();
  check("Forward to Now Playing from the search field, which Now Playing does not draw: its heading", location.pathname === "/now" && onHeading(), where());
};

// The / shortcut puts the focus in the search field only where the page draws
// it (CON025): on Now Playing it takes nothing, the key left to the page.
S.TestTheSearchShortcutFocusesOnlyAFieldThePageDraws = async () => {
  await rig("/now");
  const heading = doc.getElementById("player-title");
  const search = doc.getElementById("player-search-input");
  heading.focus();
  const onNow = heading.fire("keydown", { key: "/" });
  await settle();
  check("on Now Playing, which draws no search field: / prevents nothing and leaves the focus on the heading",
    location.pathname === "/now" && !onNow.defaultPrevented && doc.activeElement === heading, [location.pathname, onNow.defaultPrevented, doc.activeElement?.attrs?.id]);
  await navigate(crumb("Albums"));
  heading.focus();
  const onAlbums = heading.fire("keydown", { key: "/" });
  await settle();
  check("on the albums: / puts the focus in the search field", location.pathname === "/albums" && onAlbums.defaultPrevented && doc.activeElement === search,
    [location.pathname, onAlbums.defaultPrevented, doc.activeElement?.attrs?.id]);
};

// Back from Now Playing after a reload reveals the active section on a phone's
// strip (CON025): route() measures the strip once the view is named, never the
// strip player.css hides on Now Playing. The reloaded strip is 390px wide, each
// section it shows 100px in order less its scroll, the whole their sum, and
// every box of it zero while player.css hides it.
S.TestLeavingNowAfterAReloadRevealsTheActiveSection = async () => {
  await bridgePlaying("/genres");
  await navigate(opener());
  await reload();
  const nav = doc.getElementById("player-sections");
  const hid = () => styleHides(nav.parentNode);
  const shown = () => nav.querySelectorAll("a").filter((a) => !a.hidden);
  let left = 0;
  Object.defineProperties(nav, {
    clientWidth: { get: () => (hid() ? 0 : 390) },
    scrollWidth: { get: () => (hid() ? 0 : shown().length * 100) },
    scrollLeft: { get: () => (hid() ? 0 : left), set: (v) => { if (!hid()) left = v; } },
  });
  for (const a of nav.querySelectorAll("a")) {
    a.box = () => {
      const i = hid() ? -1 : shown().indexOf(a);
      const x = i < 0 ? 0 : i * 100 - left;
      return { ...zero, left: x, x, right: i < 0 ? 0 : x + 100, width: i < 0 ? 0 : 100 };
    };
  }
  await back();
  check("Back from Now Playing after a reload: the genres' view", location.pathname === "/genres" && title() === "Genres" &&
    doc.getElementById("player-view").getAttribute("data-view") === "genres", [location.pathname, title()]);
  check("the strip scrolled to the active section", nav.scrollLeft > 0, nav.scrollLeft);
  const b = shown().find((a) => a.dataset.section === "genres")?.getBoundingClientRect();
  check("Genres' box inside the strip", !!b && b.width > 0 && b.left >= 0 && b.right <= nav.clientWidth, [b?.left, b?.right, nav.clientWidth]);
};

// ---- An output's switch and the focus (CON025) ----
//
// A switch of the output that lands redraws the page in place (wireOutput's
// onOutput, route()). The output's listeners run as boot() registers them, the
// bar's subscription (mount) before that redraw, so the bar has painted the
// switch's end, and setDisabled given back a focus it noted, before route()
// decides; a redraw while the switch runs stands for the other order. On a
// redraw at its entry's URL, route() keeps a live focus its rendering leaves
// (the bar's, the shell's, a control's setDisabled is to give back) and gives
// the page's heading one it takes out, the body, one with no box, and one
// under a URL that moved.

const SWITCH_OUT = "/api/output/player/switch-out";
const headingFocused = () => doc.activeElement === doc.getElementById("player-title");
const focusOf = () => (doc.activeElement === doc.body ? "body"
  : [doc.activeElement?.tagName, doc.activeElement?.attrs?.id || doc.activeElement?.attrs?.["aria-label"] || doc.activeElement?.textContent]);

// switchLands answers the next switch to this browser as the bridge's control
// answers one that lands, held until the case lets it go: its record done, the
// bridge silent for 5 s, its queue handed over stopped at the entry it played,
// as the catalog's rows, and the state that answers it.
function switchLands() {
  posts.set(SWITCH_OUT, (e) => {
    const rows = barRows(lib.albums[0]);
    const player = { ...bridgeNow.now, revision: bridgeNow.now.revision + 1, transport: "paused", silent: true, anchor: { ...bridgeNow.now.anchor, advancing: false } };
    const handover = { tracks: bridgeNow.queue.entries.map((x, i) => ({ id: x.id, path: x.path, track: rows[i] })), selected: 0, position: 0, playing: false };
    const record = { tab: e.body?.op?.tab, seq: e.body?.op?.seq, kind: "switch-out", status: "done", effect: "some", sent: 1, of: 1, last: "ok", release: "none", silence: 5, handover };
    return { body: { record, player: JSON.stringify(player) } };
  });
  return hold(SWITCH_OUT);
}

// nowOnTheBridge opens Now Playing from the albums by the bar's opener, the
// bridge's player chosen and playing.
async function nowOnTheBridge() {
  await bridgePlaying("/albums");
  await navigate(opener());
  return location.pathname === "/now" && !!nowView();
}

// pickThisBrowser opens Output's menu by its press and picks This browser by
// its own button, focused and pressed as a keyboard presses it: the switch is
// sent, and held where the case holds it.
async function pickThisBrowser() {
  const output = barButton("Output: the bridge's player");
  output?.click();
  await settle();
  const pick = doc.getElementById("np-output-menu").querySelectorAll("button").find((b) => b.textContent === "This browser");
  pick?.focus();
  pick?.click();
  await settle();
  return { output, sent: !!pick && log.some((e) => e.method === "POST" && e.path === SWITCH_OUT) };
}

// redrawn says whether route() drew Now Playing again in place since its crumb
// was `before`: a crumb made anew, the old one gone. A listener's fault is its
// own (output.js's emit), so the focus alone cannot say the redraw ran.
const redrawn = (before) => !!before && !before.isConnected && !!crumb("Albums") && crumb("Albums") !== before;

S["TestAnOutputSwitchKeepsTheFocusWhereItIs/OnOutput"] = async () => {
  const onNow = await nowOnTheBridge();
  const release = switchLands();
  const { output, sent } = await pickThisBrowser();
  check("This browser picked from Output's menu on Now Playing: the switch sent and held, the menu closed, the focus on Output",
    onNow && sent && doc.getElementById("np-output-menu").hidden && doc.activeElement === output, [onNow, sent, focusOf()]);
  const before = crumb("Albums");
  release();
  await settle();
  check("the switch lands: this browser the output, Now Playing drawn again in place", npBar().dataset.output === "browser" && location.pathname === "/now" && redrawn(before),
    [npBar().dataset.output, location.pathname, redrawn(before)]);
  check("Output keeps the focus, shown and live", doc.activeElement === output && output.getClientRects().length > 0 && !output.disabled, focusOf());
  await back();
  check("Back to the albums from Output: their heading takes the focus", location.pathname === "/albums" && headingFocused(), [location.pathname, focusOf()]);
};

S["TestAnOutputSwitchKeepsTheFocusWhereItIs/OnAListItsFilterMoved"] = async () => {
  await bridgePlaying("/albums");
  const f = field();
  f?.focus();
  if (f) await type(f, "al");
  await advance(400);
  const moved = location.pathname === "/albums" && new URLSearchParams(location.search).get("q") === "al";
  const release = switchLands();
  const { output, sent } = await pickThisBrowser();
  const tools = doc.getElementById("player-toolbar").firstChild;
  release();
  await settle();
  check("the albums' filter moved their URL in place, then the switch lands from Output: the albums drawn again at that URL, Output keeps the focus",
    moved && sent && npBar().dataset.output === "browser" && new URLSearchParams(location.search).get("q") === "al" && !!tools && !tools.isConnected &&
    doc.activeElement === output, [moved, sent, location.search, !!tools && !tools.isConnected, focusOf()]);
};

// playFocusedAsTheSwitchStarts starts the switch to this browser with the bar's
// Play focused (named Pause while the bridge plays), by the output's own pick,
// since a press of the menu's pick leaves the focus on Output: app.js's
// setDisabled notes Play's focus as the switch disables it, and the focus goes
// to the body, as a browser's focus fixup leaves it.
async function playFocusedAsTheSwitchStarts() {
  const onNow = await nowOnTheBridge();
  const release = switchLands();
  const play = npBar().querySelector(".np-btn-play");
  play?.focus();
  const onPlay = onNow && !!play && !play.disabled && doc.activeElement === play && typeof win.BridgeControls?.setDisabled === "function";
  const { currentOutput } = await import(new URL("output.js", dirURL));
  void currentOutput()?.pick("browser");
  await settle();
  check("Play focused as a switch to this browser starts: the switch disables it, setDisabled noting its focus, which is on the body",
    onPlay && play.disabled && doc.activeElement === doc.body && play.dataset.refocus === "1" && log.some((e) => e.method === "POST" && e.path === SWITCH_OUT),
    [onPlay, play?.disabled, focusOf(), play?.dataset.refocus]);
  return { play, release };
}

S["TestAnOutputSwitchKeepsTheFocusWhereItIs/OnPlayAsSetDisabledGivesItBack"] = async () => {
  const { play, release } = await playFocusedAsTheSwitchStarts();
  const before = crumb("Albums");
  release();
  await settle();
  check("the switch lands, Now Playing drawn again in place: Play, live again, keeps the focus setDisabled gave it back",
    npBar().dataset.output === "browser" && redrawn(before) && !play.disabled && doc.activeElement === play, [npBar().dataset.output, redrawn(before), play.disabled, focusOf()]);
};

S["TestAnOutputSwitchKeepsTheFocusWhereItIs/OnPlayPastARedrawWhileItRuns"] = async () => {
  const { play, release } = await playFocusedAsTheSwitchStarts();
  const before = crumb("Albums");
  win.dispatchEvent({ type: "player:rerender" });
  await settle();
  check("Now Playing drawn again while the switch runs, before the bar's paint of its end: the heading takes no focus setDisabled is to give back",
    redrawn(before) && doc.activeElement === doc.body && play.dataset.refocus === "1", [redrawn(before), focusOf(), play.dataset.refocus]);
  release();
  await settle();
  check("the switch lands: Play has the focus setDisabled gave it back", npBar().dataset.output === "browser" && !play.disabled && doc.activeElement === play,
    [npBar().dataset.output, play.disabled, focusOf()]);
};

S["TestAnOutputSwitchKeepsTheFocusWhereItIs/WhereTheReaderMovedIt"] = async () => {
  const onNow = await nowOnTheBridge();
  const release = switchLands();
  const { sent } = await pickThisBrowser();
  // While the switch runs the reader moves to the console's navigation.
  const stats = doc.getElementById("primary-nav").querySelector('a[href="/stats"]');
  stats.focus();
  const before = crumb("Albums");
  release();
  await settle();
  check("the focus moved to the console's navigation while the switch ran: it stays there as the switch lands and Now Playing is drawn again",
    onNow && sent && npBar().dataset.output === "browser" && redrawn(before) && doc.activeElement === stats, [onNow, sent, redrawn(before), focusOf()]);
};

S["TestAnOutputSwitchKeepsTheFocusWhereItIs/WhereTheBarHandsItOn"] = async () => {
  const onNow = await nowOnTheBridge();
  const release = switchLands();
  const { sent } = await pickThisBrowser();
  // While the switch runs the reader moves to Queue, which the switch's end
  // takes away: this browser plays no queue of the bridge's.
  const queue = barButton("Queue");
  queue?.focus();
  const onQueue = !!queue && doc.activeElement === queue && queue.getClientRects().length > 0 && !queue.disabled;
  const play = npBar().querySelector(".np-btn-play");
  const before = crumb("Albums");
  release();
  await settle();
  check("Queue focused as the switch lands, which takes Queue away: the bar hands the focus to Play (More has no box on Now Playing), and Now Playing drawn again keeps it there",
    onNow && sent && onQueue && queue.hidden && redrawn(before) && doc.activeElement === play && !play.disabled, [onQueue, queue?.hidden, redrawn(before), focusOf()]);
};

// ---- What a redraw gives the page's heading (CON025) ----
//
// A focus route() takes out (Now Playing's crumb, an album's tile), one no box
// holds, and one under a URL the redraw moves go to the page's heading, as
// before.

S["TestARedrawGivesTheHeadingAFocusItCannotKeep/OnNowPlayingsCrumb"] = async () => {
  const onNow = await nowOnTheBridge();
  const release = switchLands();
  const { sent } = await pickThisBrowser();
  const before = crumb("Albums");
  before?.focus();
  const onCrumb = !!before && doc.activeElement === before;
  release();
  await settle();
  check("Now Playing's crumb focused as the switch lands: the redraw makes the crumb anew, and the page's heading takes the focus",
    onNow && sent && onCrumb && npBar().dataset.output === "browser" && redrawn(before) && headingFocused(), [onCrumb, redrawn(before), focusOf()]);
};

S["TestARedrawGivesTheHeadingAFocusItCannotKeep/OnAnAlbumTile"] = async () => {
  await rig("/albums");
  const t = tile(0);
  t.focus();
  const onTile = doc.activeElement === t;
  // A variant job's landing draws the page again (player:rerender).
  win.dispatchEvent({ type: "player:rerender" });
  await settle();
  check("an album's tile focused, the albums drawn again in place: the grid made anew, the page's heading has the focus once it has rendered",
    onTile && !t.isConnected && !!tile(0) && headingFocused(), [onTile, t.isConnected, focusOf()]);
};

S["TestARedrawGivesTheHeadingAFocusItCannotKeep/OnALinkTheStylesheetHides"] = async () => {
  await rig("/albums");
  const nav = doc.getElementById("primary-nav");
  const stats = nav.querySelector('a[href="/stats"]');
  stats.focus();
  // A window narrowed below 1024px folds the console's navigation into its
  // closed drawer, whose stylesheet gives it no box (folded).
  nav.folded = true;
  win.dispatchEvent({ type: "player:rerender" });
  await settle();
  check("the console's navigation link focused, then given no box, the albums drawn again in place: the page's heading takes the focus",
    stats.isConnected && stats.getClientRects().length === 0 && headingFocused(), [stats.isConnected, focusOf()]);
  nav.folded = false;
};

S["TestARedrawGivesTheHeadingAFocusItCannotKeep/OnASearchItsQueryMoved"] = async () => {
  await bridgePlaying("/search?q=ab");
  const search = doc.getElementById("player-search-input");
  search.focus();
  await type(search, "c");
  // The reader moves to Output before the pause ends, and the search commits
  // the query typed: the page's URL moves in place, its entry kept.
  const output = barButton("Output: the bridge's player");
  output?.focus();
  const onOutput = !!output && doc.activeElement === output;
  const entries = H.entries.length;
  await advance(400);
  check("a search's query moved in place while Output held the focus: the search drawn at its new query, its heading takes the focus",
    onOutput && location.pathname === "/search" && new URLSearchParams(location.search).get("q") === "abc" && H.entries.length === entries && headingFocused(),
    [onOutput, location.search, H.entries.length - entries, focusOf()]);
};

// ---- A claim ends where the focus lands (CON025) ----
//
// setDisabled's claim (data-refocus) stands only until the focus lands
// anywhere: once the bar has handed a disabled Play's focus on, or the reader
// has moved, a redraw at the URL the entry holds that leaves the focus nowhere
// (the album's crumb link it takes out, which the reader reached by the
// keyboard) gives the page's heading the focus, and Play live again takes
// none. The redraw is a variant job's, rerenderView's player:rerender.

// crumbLink is the first link of the page's crumb (an album's: Artists).
const crumbLink = () => doc.getElementById("player-crumb")?.querySelector("a.crumb-link") || null;

S["TestAClaimEndsWhereTheFocusLands/TheReaderMovedToACrumb"] = async () => {
  // An album page, the bridge's player chosen and stopped with one entry
  // queued, so the engine offers its play.
  const id = hex(1);
  const base = bridgeState(id);
  const stopped = (length, revision) => {
    const now = { ...base.now, transport: "stopped", track: null, anchor: null, revision, queueRev: revision, length, selected: length ? 11 : 0,
      commands: ["stop", "repeat", "replace", "append", "delete", ...(length ? ["play", "next", "previous", "index"] : [])] };
    return { now, queue: { ...base.queue, readAt: revision, queueRev: revision, selected: now.selected, entries: base.queue.entries.slice(0, length) } };
  };
  const state = (length, revision) => {
    bridgeNow = stopped(length, revision);
    win.dispatchEvent({ type: "bridge:player", detail: { data: JSON.stringify(bridgeNow.now), serial: 1 } });
  };
  bridgeNow = stopped(1, 3);
  await rig(`/album/${id}`, { output: "bridge" });
  win.dispatchEvent({ type: "bridge:player-stream", detail: { kind: "open", serial: 1 } });
  state(1, 3);
  await settle();
  const play = npBar().querySelector(".np-btn-play");
  play?.focus();
  const onPlay = !!play && !play.disabled && doc.activeElement === play && play.getClientRects().length > 0 && typeof win.BridgeControls?.setDisabled === "function";
  // Another controller removes the entry: the engine offers no play.
  state(0, 4);
  await settle();
  const handed = doc.activeElement;
  check("another controller empties the queue: Play, disabled under the focus, hands it to a control the bar shows and takes, no claim standing",
    onPlay && play.disabled && npBar().contains(handed) && handed !== play && handed.getClientRects().length > 0 && !handed.disabled && !("refocus" in play.dataset),
    [onPlay, play?.disabled, focusOf(), play?.dataset.refocus]);
  const link = crumbLink();
  link?.focus();
  const onLink = !!link && link.tagName === "A" && link.hasAttribute("href") && link.classList.contains("crumb-link") && doc.activeElement === link;
  const where = [location.href, history.state?.key, H.entries.length];
  win.dispatchEvent({ type: "player:rerender" });
  await settle();
  const still = same(where, [location.href, history.state?.key, H.entries.length]);
  check("the reader on the album's crumb link, the album drawn again at its URL, the link taken out: the page's heading takes the focus",
    onLink && !link.isConnected && !!crumbLink() && still && play.getClientRects().length > 0 && headingFocused(), [onLink, link?.isConnected, still, focusOf()]);
  state(1, 5);
  await settle();
  check("an entry queued again: Play, live again, takes nothing, the focus staying on the heading", !play.disabled && headingFocused(), [play.disabled, focusOf()]);
};

S["TestAClaimEndsWhereTheFocusLands/TheReaderMovedWhileASwitchRuns"] = async () => {
  // An album page, the bridge's player playing, Play (named Pause) focused as
  // a switch to this browser starts by the output's own pick, held.
  await bridgePlaying(`/album/${hex(1)}`);
  const release = switchLands();
  const play = npBar().querySelector(".np-btn-play");
  play?.focus();
  const onPlay = !!play && !play.disabled && doc.activeElement === play;
  const { currentOutput } = await import(new URL("output.js", dirURL));
  void currentOutput()?.pick("browser");
  await settle();
  const claimed = onPlay && play.disabled && doc.activeElement === doc.body && play.dataset.refocus === "1";
  const link = crumbLink();
  link?.focus();
  const onLink = !!link && doc.activeElement === link;
  win.dispatchEvent({ type: "player:rerender" });
  await settle();
  check("Play's claim made as the switch starts, the reader then on the album's crumb link, the album drawn again: the page's heading takes the focus",
    claimed && onLink && !link.isConnected && headingFocused(), [claimed, onLink, link?.isConnected, focusOf()]);
  release();
  await settle();
  check("the switch lands, this browser the output with Play live: the focus stays on the heading", npBar().dataset.output === "browser" && !play.disabled && headingFocused(),
    [npBar().dataset.output, play.disabled, focusOf()]);
};

// ---- A deleted playlist erased since the page was drawn (B749) ----
//
// The page reads Recently deleted once a draw, so one left open offers a
// Restore for a playlist the daily pass has erased since. The bridge answers
// it 410 with a sentence, and the restore draws the page anew.

const erasedSaid = "The playlist's content was erased 30 days after it was deleted, so it cannot be restored.";
const erased = () => ({ status: 410, body: { error: "erased", message: erasedSaid } });
const deletedRows = (...names) => names.map((name) => ({ id: name.toLowerCase(), name, trackCount: 3, deletedAt: "2026-11-20T08:00:00Z" }));
// restoreOf is the Restore button of the deleted playlist named so.
const restoreOf = (name) => doc.getElementById("player-view").querySelectorAll(".deleted-item")
  .find((li) => li.querySelector(".deleted-item-name").textContent === name)?.querySelector("button");
const liveSays = () => doc.getElementById("player-live").textContent;

S.TestARestoreOfAnErasedPlaylistSaysWhy = async () => {
  deletedNow = deletedRows("Dusk", "Dawn");
  await rig("/playlists");
  check("Recently deleted lists both, and says for how long", !!restoreOf("Dusk") && !!restoreOf("Dawn") && viewText().includes("30 days"), viewText());
  // The daily pass erases Dusk behind the page.
  deletedNow = deletedRows("Dawn");
  posts.set("/api/playlists/dusk/restore", erased);
  await navigate(restoreOf("Dusk"));
  check("its Restore: the page drawn again lists Dawn alone, and names Dusk with the bridge's sentence",
    !restoreOf("Dusk") && !!restoreOf("Dawn") && viewText().includes("Dusk") && viewText().includes(erasedSaid), viewText());
  check("which the live region says last", liveSays().includes(erasedSaid), liveSays());
  // Dawn is erased too, and the list drawn after its Restore fails to load.
  deletedNow = [];
  posts.set("/api/playlists/dawn/restore", erased);
  fail("/api/playlists/deleted");
  await navigate(restoreOf("Dawn"));
  const unread = viewText();
  await navigate(button("Try again"));
  check("a list that does not load keeps the sentence beside its Try again, and after it",
    unread.includes("Could not check for deleted playlists.") && unread.includes(erasedSaid) && viewText().includes(erasedSaid) && !button("Try again"), [unread, viewText()]);
};

S.TestARestoreAllSaysWhichPlaylistWasErased = async () => {
  deletedNow = deletedRows("Dusk", "Dawn");
  await rig("/playlists");
  posts.set("/api/playlists/dusk/restore", erased);
  posts.set("/api/playlists/dawn/restore", () => { deletedNow = []; return { body: { id: "dawn", restored: true } }; });
  const redraw = async () => { win.dispatchEvent({ type: "player:rerender" }); await settle(); };
  const release = hold("/api/playlists/deleted");
  await navigate(button("Restore all 2"));
  const said = liveSays();
  // The page is drawn once more before the list its Restore asked for is read.
  await redraw();
  release();
  check("Restore all over one erased and one still there: the page drawn again, with nothing left to list, says one of two came back and which did not, and why",
    !restoreOf("Dawn") && ["Restored 1 of 2.", "Dusk", erasedSaid].every((s) => viewText().includes(s)) && !viewText().includes("Dawn"), viewText());
  check("and so did the live region, last", ["Restored 1 of 2.", "Dusk", erasedSaid].every((s) => said.includes(s)), said);
  deletedNow = deletedRows("Dawn");
  await redraw();
  check("the page's next draw says nothing of it", !!restoreOf("Dawn") && !viewText().includes(erasedSaid), viewText());
  await navigate(restoreOf("Dawn"));
  check("a Restore that brings its playlist back says so last", liveSays() === "Restored 1 playlist.", liveSays());
};

S.TestTwoRestoresAtOnceBothSayWhy = async () => {
  deletedNow = deletedRows("Dusk", "Dawn", "Noon");
  await rig("/playlists");
  posts.set("/api/playlists/dusk/restore", erased);
  posts.set("/api/playlists/dawn/restore", erased);
  const pressed = [restoreOf("Dusk"), restoreOf("Dawn")];
  deletedNow = deletedRows("Noon");
  // Both are answered before the list that either asked for is read.
  const release = hold("/api/playlists/deleted");
  for (const b of pressed) b.fire("click", { detail: 1 });
  await settle();
  release();
  await settle();
  check("the page drawn after them names both", !!restoreOf("Noon") && ["Not restored: Dusk.", "Not restored: Dawn."].every((s) => viewText().includes(s)), viewText());
  win.dispatchEvent({ type: "player:rerender" });
  await settle();
  check("and its next draw neither", !!restoreOf("Noon") && !viewText().includes("Not restored"), viewText());
};

// ---- A playlist's and a smart mix's own cover (backlog B1844) ----

S.TestANewCoverHasAnAddressOfItsOwn = async () => {
  globalThis.FileReader = class { readAsDataURL() { this.result = "data:image/png;base64,"; this.onload(); } };
  await rig("/albums");
  const { snapshot } = await import(new URL("audio.js", dirURL));
  const inView = (s) => doc.getElementById("player-view").querySelector(s);
  const drawn = (n) => n?.querySelector("img")?.attrs.src;
  for (const [list, scope, admin] of [["playlists", "playlist", "playlists"], ["mixes", "smartmix", "smart-playlists"]]) {
    const c = Object.assign(lib[list][1], { hasCover: true, coverVersion: "one" });
    const address = (v) => `/api/library/collection-cover/${scope}/${c.id}?v=${v}`;
    lib.tracks.set(c.id, barRows(lib.albums[0]));
    await navigate(doc.getElementById("player-sections").querySelectorAll("a").find((a) => a.dataset.section === list));
    check(`${list}: the tile's picture has its version in its address`, drawn(tile(1)) === address("one"), drawn(tile(1)));
    await navigate(tile(1));
    check(`${list}: so has the page's`, drawn(inView(".detail-art")) === address("one"), drawn(inView(".detail-art")));
    await navigate(button("Play"));
    check(`${list}: and the one the queue takes from Play`, snapshot().albumArt === address("one"), snapshot().albumArt);
    posts.set(`/api/${admin}/${c.id}/cover`, () => { c.coverVersion = "two"; return { body: { imageHash: "two" } }; });
    const picked = inView('input[type="file"]');
    picked.files = [{}];
    picked.fire("change");
    await settle();
    check(`${list}: once another is uploaded, the page draws that one's address`, drawn(inView(".detail-art")) === address("two"), drawn(inView(".detail-art")));
    await back();
    check(`${list}: and so does the tile`, drawn(tile(1)) === address("two"), drawn(tile(1)));
  }
};

// ---- The two columns at the left fold to icons (backlog B1998) ----
//
// Each case is given a page file, so both columns are the console's own markup
// under its own stylesheets, and app.js's part in them: the boost router, the
// `sources` event, the pairing count and the space meter.

const COLUMNS = {
  menu: { other: "sections", links: "#primary-nav > a", fold: "Show the menu as icons", unfold: "Show the menu with names" },
  sections: { other: "menu", links: "#player-sections > a", fold: "Show the sections as icons", unfold: "Show the sections with names" },
};
const BOTH = Object.keys(COLUMNS);
const foldButton = (key) => doc.querySelector(`[data-fold="${key}"]`);
const linksOf = (key) => doc.querySelectorAll(COLUMNS[key].links);
const isFolded = (key) => doc.documentElement.getAttribute(`data-${key}`) === "icons";
const drawn = (n) => !!n && n.getClientRects().length === 1;
// press clicks a column's button on its glyph, where a mouse lands.
async function press(key) {
  foldButton(key)?.querySelector("svg").fire("click", { detail: 1 });
  await settle();
}
// says is what a column's button says a press does, by its accessible name and
// by its title, once where the two agree.
const says = (key) => [...new Set(["aria-label", "title"].map((a) => foldButton(key)?.getAttribute(a)))];
// stands is whether a column is folded as said, its button named for it.
const stands = (key, folded) => isFolded(key) === folded && same(says(key), [COLUMNS[key][folded ? "unfold" : "fold"]]);
// wordOf is the word beside a link's icon, a server's its name; ownTitle the
// title the bridge itself gives a server's link.
const wordOf = (a) => (a.querySelector("span") || a).textContent;
const ownTitle = (a) => (a.dataset.sourceId ? `${wordOf(a)} — ${a.querySelector(".source-online") ? "Online" : "Offline"}` : "");
// titled is whether each link of a column has the title it should: its word
// while only its icon is on the screen, none otherwise, a server its own always.
const titled = (key, iconsAlone) => linksOf(key).length > 7 && linksOf(key).every((a) => a.title === (ownTitle(a) || (iconsAlone ? wordOf(a) : "")));
const titles = (key) => linksOf(key).map((a) => [wordOf(a), a.title]);

S.TestTheInlineScriptFoldsEachColumnOnlyForItsStoredChoice = async () => {
  const [theme, menu, sections] = ["bridge-theme", "bridge-menu", "bridge-sections"];
  const load = (kept, refused = false) => {
    localStore.clear();
    for (const [k, v] of Object.entries(kept)) localStore.set(k, v);
    localRefuses.get = refused;
    makePage();
    localRefuses.get = false;
    return ["data-theme", "data-menu", "data-sections"].map((a) => doc.documentElement.getAttribute(a));
  };
  const reads = (what, kept, want, refused) => { const got = load(kept, refused); check(what, same(got, want), got); };
  reads("with nothing kept both columns are wide", {}, [null, null, null]);
  reads("the menu's choice folds the menu alone", { [menu]: "icons" }, [null, "icons", null]);
  reads("the Browse column's folds that column alone", { [sections]: "icons" }, [null, null, "icons"]);
  const all = { [theme]: "light", [menu]: "icons", [sections]: "icons" };
  reads("both fold, beside a theme", all, ["light", "icons", "icons"]);
  const others = ["", "wide", "names", "ICONS", "icons ", "true", "1"].filter((v) => !same(load({ [menu]: v, [sections]: v }), [null, null, null]));
  check("any other value kept reads as wide", others.length === 0, others);
  reads("a theme that cannot be read leaves both columns their choice", all, [null, "icons", "icons"], theme);
  reads("the menu's choice refused leaves the Browse column and the theme theirs", all, ["light", null, "icons"], menu);
  reads("the Browse column's refused leaves the menu and the theme theirs", all, ["light", "icons", null], sections);
  reads("storage that refuses every read leaves both wide", all, [null, null, null], true);
  const kept = globalThis.localStorage;
  Object.defineProperty(globalThis, "localStorage", { configurable: true, get() { throw refusal("localStorage"); } });
  reads("and so does a browser that refuses the storage whole", all, [null, null, null]);
  Object.defineProperty(globalThis, "localStorage", { configurable: true, writable: true, value: kept });
};

S.TestAPressFoldsAColumnAndAnotherUnfoldsIt = async () => {
  await rig("/albums");
  await readerAt(40, -20);
  for (const key of BOTH) {
    const { other } = COLUMNS[key];
    const b = foldButton(key);
    check(`${key}: the column has a button of its own, drawn, that says what a press does`,
      b?.tagName === "BUTTON" && b.attrs.type === "button" && drawn(b) && stands(key, false) && !b.hasAttribute("aria-expanded"), [b?.attrs, says(key)]);
    b?.focus();
    const page = () => [doc.activeElement === b, win.scrollY, codeScrolls.length, log.length, H.pushes, H.replaces];
    const before = page();
    await press(key);
    check(`${key}: a press folds it, keeps that and renames the button`, stands(key, true) && localStore.get(`bridge-${key}`) === "icons", [says(key), [...localStore]]);
    check(`${key}: the other column stays wide`, !!b && stands(other, false) && !localStore.has(`bridge-${other}`), [says(other), [...localStore]]);
    check(`${key}: the focus stays on the button, the page where it was, nothing asked for`, before[0] && same(page(), before), [before, page()]);
    await press(key);
    check(`${key}: another press unfolds it, keeps nothing and names the button as before`, !!b && stands(key, false) && localStore.size === 0, [says(key), [...localStore]]);
    check(`${key}: and leaves the focus and the page alone too`, before[0] && same(page(), before), [before, page()]);
  }
};

S.TestAColumnFoldsWhereTheChoiceCannotBeKept = async () => {
  localRefuses.get = localRefuses.set = localRefuses.remove = true;
  await rig("/albums").catch((e) => check("the page boots", false, String(e)));
  for (const key of BOTH) {
    await press(key);
    check(`${key}: a press folds it though the choice cannot be kept`, stands(key, true) && titled(key, true), [says(key), titles(key)]);
    await press(key);
    check(`${key}: and another unfolds it`, !!foldButton(key) && stands(key, false) && titled(key, false), [says(key), titles(key)]);
  }
  check("nothing was kept", localStore.size === 0, [...localStore]);
};
S.TestAColumnFoldsWhereTheBrowserGivesNoStorage = () => {
  for (const s of ["sessionStorage", "localStorage"]) Object.defineProperty(globalThis, s, { configurable: true, get() { throw refusal(s); } });
  return S.TestAColumnFoldsWhereTheChoiceCannotBeKept();
};

S.TestAFoldedColumnIsFoldedAgainOnTheNextLoad = async () => {
  await rig("/albums");
  for (const key of BOTH) await press(key);
  makePage();
  check("the next page is folded in both columns before any module has run", BOTH.every(isFolded), doc.documentElement.attrs);
  await reload();
  for (const key of BOTH) check(`${key}: loaded again, its button and its links' titles are a folded column's`, stands(key, true) && titled(key, true), [says(key), titles(key)]);
  for (const key of BOTH) await press(key);
  await reload();
  check("unfolded, the load after that is wide", BOTH.every((key) => foldButton(key) && stands(key, false) && titled(key, false)), BOTH.map(says));
};

S.TestEverySectionHasAnIconTheSpriteHolds = async () => {
  await rig("/albums");
  const links = linksOf("sections");
  const want = [["Albums", "/albums"], ["Artists", "/artists"], ["Favorites", "/favorites"], ["Playlists", "/playlists"],
    ["Smart Mixes", "/mixes"], ["Composers", "/composers"], ["Genres", "/genres"], ["Folders", "/folders"]];
  check("the column's eight sections are what they were, in their order", same(links.map((a) => [a.textContent, a.attrs["data-base"]]), want), links.map((a) => a.textContent));
  const uses = links.map((a) => a.querySelectorAll("use").map((u) => u.attrs.href));
  check("each has its own glyph, Folders the Roots entry's", same(uses, ["albums", "artists", "favorites", "playlists", "mixes", "composers", "genres", "roots"].map((g) => [`#i-${g}`])), uses);
  check("the sprite holds every one", uses.flat().length === want.length && uses.flat().every((h) => PAGE.sprite.includes(h.slice(1))), [uses, PAGE.sprite]);
  const icons = () => new Set(links.map((a) => drawn(a.querySelector("svg"))));
  check("wide, none is drawn", same([...icons()], [false]), [...icons()]);
  await press("sections");
  check("folded, every one is", isFolded("sections") && same([...icons()], [true]), [...icons()]);
  await resize(768);
  check("and up to 768px, where the sections are a strip of words, none", isFolded("sections") && same([...icons()], [false]), [...icons()]);
  const own = BOTH.map((key) => foldButton(key)?.querySelectorAll("use").map((u) => u.attrs.href));
  check("both buttons have one glyph, the same, and the sprite holds it", own[0]?.length === 1 && same(own[0], own[1]) && PAGE.sprite.includes(own[0][0].slice(1)), own);
};

S.TestAFoldedLinkKeepsItsAccessibleName = async () => {
  await rig("/albums");
  updatePairingBadge([{ status: "pending" }, { status: "pending" }, { status: "approved" }]);
  const links = BOTH.flatMap(linksOf);
  const wide = links.map(contentName);
  check("wide, the names hold the pairing count and each server's status", ["Browse", "Devices 2 pending", "Chord 2go , Online", "Attic , Offline", "Smart Mixes"].every((n) => wide.includes(n)), wide);
  for (const key of BOTH) await press(key);
  const now = links.map(contentName);
  check("folded, every link's name is the one it had", BOTH.every(isFolded) && same(now, wide), now);
  check("and none is a label's in place of its content", links.length === 23 && !links.some((a) => a.hasAttribute("aria-label") || a.querySelector("[aria-label]")), links.map((a) => a.attrs));
  const words = links.map((a) => a.querySelector("span"));
  check("each word is clipped and still has its box", words.every((w) => drawn(w) && clippedAway(w)), words.map((w) => [w?.textContent, drawn(w), !!w && clippedAway(w)]));
  const seen = [...links.map((a) => a.querySelector("svg")), doc.querySelector(".pairing-badge-count"), ...doc.querySelectorAll(".nav-source-dot")];
  check("each icon, the pairing count and each server's dot are drawn whole", seen.length === 26 && seen.every((n) => drawn(n) && !clippedAway(n)), seen.map((n) => [n?.parentNode.textContent, drawn(n)]));
};

// theStripsTabStops folds both columns over a space meter with something to
// reclaim and says what the Tab key stops at in each, and that what `leftOut`
// names, which it stopped at or a reader read, has no box there.
async function theStripsTabStops(leftOut) {
  spaceNow = { probed: true, configured: true, totalBytes: 4e12, freeBytes: 1e12, minFreeBytes: 0, reclaimableBytes: 3e9 };
  await rig("/albums");
  await refreshSpaceMeter();
  const boxes = () => leftOut.map((sel) => [sel, drawn(doc.querySelector(sel))]);
  check("wide, each of them is drawn", boxes().every(([, on]) => on), boxes());
  for (const key of BOTH) await press(key);
  for (const [key, column] of [["menu", "header"], ["sections", ".player-nav"]]) {
    const stops = doc.querySelector(column).querySelectorAll("a, button").filter((n) => (n.tagName === "BUTTON" || n.hasAttribute("href")) && !n.disabled && drawn(n));
    const want = [foldButton(key), ...linksOf(key)];
    check(`${key}: folded, the Tab key stops at its button and its links alone`, isFolded(key) && stops.length === want.length && stops.every((n, i) => n === want[i]), stops.map(contentName));
    check(`${key}: and at nothing that is only clipped`, isFolded(key) && !stops.some(clippedAway), stops.filter(clippedAway).map(contentName));
  }
  check("folded, none of them has a box", boxes().every(([, on]) => !on), boxes());
  const [fill, words] = ["space-meter-fill", "space-meter-text"].map((id) => doc.getElementById(id));
  check("the space meter keeps its bar and clips its words", drawn(fill) && !clippedAway(fill) && drawn(words) && clippedAway(words), [drawn(fill), drawn(words), clippedAway(words)]);
  check("with no line on the home network the menu holds no mark for one", !doc.getElementById("console-lan-line") && !doc.querySelector(".lan-mark"));
}
S["TestNothingThatTakesTheFocusIsOnlyClipped/Loopback"] = () => theStripsTabStops([".nav-group-action", ".theme-toggle", ".space-meter-reclaim", ".build-line"]);
S["TestNothingThatTakesTheFocusIsOnlyClipped/Public"] = () => theStripsTabStops([".nav-group-action", ".theme-toggle", ".logout-btn", ".space-meter-reclaim", ".build-line"]);

// The mark a folded menu keeps for its line on the home network, which begins
// as said and lies 900px down a menu 720px tall that scrolls as one.
for (const [state, begins] of [["Listening", "Open on your home network"], ["Waiting", "Not open on your home network yet"], ["AfterRollback", "Bridge 0.2.3 and earlier"]]) {
  S[`TestTheFoldedMenuKeepsAMarkForItsLineOnTheHomeNetwork/${state}`] = async () => {
    await rig("/albums");
    const [menu, line, mark] = ["header", "#console-lan-line", ".lan-mark"].map((sel) => doc.querySelector(sel));
    const named = () => drawn(mark) && same([contentName(mark), mark.title], Array(2).fill("About your home network: show the menu"));
    check("with the menu wide the line is drawn and its mark is not", drawn(line) && line.textContent.startsWith(begins) && !!mark && !drawn(mark), line?.textContent);
    await press("menu");
    check("folded, the mark is, a button named in words, its glyph in the sprite",
      !drawn(line) && named() && mark.tagName === "BUTTON" && PAGE.sprite.includes(mark.querySelector("use")?.attrs.href.slice(1)), mark?.attrs);
    await resize(1023);
    const inDrawer = drawn(mark);
    await resize(1023.5);
    check("where the menu is a drawer, at 1023px, it is not drawn, and at 1023.5px it is", !inDrawer && named(), [inDrawer, mark?.attrs]);
    let at = 0, asked = null;
    const tall = line.textContent.length / 2, writes = codeScrolls.length;
    Object.defineProperty(menu, "scrollTop", { get: () => at, set: (y) => { at = Math.max(0, Math.min(y, 210 + tall)); } });
    menu.box = () => ({ ...zero, bottom: 720, height: 720 });
    line.box = () => (isFolded("menu") ? zero : { ...zero, top: 900 - at, bottom: 900 - at + tall, height: tall });
    line.focus = (o) => { asked = o; El.prototype.focus.call(line); };
    mark?.querySelector("svg").fire("click");
    await settle();
    check("a press unfolds the menu and puts the focus on the line, which the Tab key passes, scrolling nothing by that",
      stands("menu", false) && doc.activeElement === line && line.attrs.tabindex === "-1" && !!asked?.preventScroll, [says("menu"), focusOf(), line.attrs, asked]);
    const { top, bottom } = line.box();
    check("the line shows, from its first words where it is the longer, by the menu's scroll alone", top < bottom && top >= 0 && (bottom <= 720 || top < 24) && codeScrolls.length === writes, [top, bottom]);
  };
}

S.TestAFoldedColumnsLinksCarryTheirWordsAsTitles = async () => {
  await rig("/albums");
  check("wide, no link has a title but a media server its own", BOTH.every((key) => titled(key, false)), BOTH.map(titles));
  for (const key of BOTH) await press(key);
  for (const key of BOTH) check(`${key}: folded, each link has its word as a title, a media server its own`, isFolded(key) && titled(key, true), titles(key));
  // As the window goes narrow and wide again: at each width, whether each
  // column is one there and so shows its icons alone.
  for (const [width, menu, sections] of [[1023.5, true, true], [1023, false, true], [769, false, true], [768, false, false], [390, false, false], [769, false, true], [1023, false, true], [1024, true, true]]) {
    await resize(width);
    check(`at ${width}px the titles and the buttons are those of what is on the screen`,
      [["menu", menu], ["sections", sections]].every(([key, on]) => titled(key, on) && drawn(foldButton(key)) === on), BOTH.map((key) => [drawn(foldButton(key)), titles(key)]));
    check(`and at ${width}px the choice stays`, BOTH.every((key) => stands(key, true) && localStore.get(`bridge-${key}`) === "icons"), [BOTH.map(says), [...localStore]]);
  }
  for (const key of BOTH) await press(key);
  check("unfolded, no link has a title but a media server its own", BOTH.every((key) => foldButton(key) && !isFolded(key) && titled(key, false)), BOTH.map(titles));
};

S.TestAMediaServerThatGoesOfflineInTheFoldedMenu = async () => {
  await rig("/albums");
  const [chord, attic] = linksOf("menu").filter((a) => a.dataset.sourceId);
  const reads = (a) => [contentName(a), a.querySelector(".nav-source-status").className, a.title, drawn(a.querySelector(".nav-source-dot"))];
  const online = ["Chord 2go , Online", "nav-source-status source-online", "Chord 2go — Online", true];
  const offline = ["Chord 2go , Offline", "nav-source-status source-offline", "Chord 2go — Offline", true];
  const away = ["Attic , Offline", "nav-source-status source-offline", "Attic — Offline", true];
  check("online to begin with", same(reads(chord), online), reads(chord));
  await press("menu");
  applySources({ servers: [{ sourceId: chord.dataset.sourceId, online: false }] });
  check("folded, its name, its status and its title say it is offline", isFolded("menu") && same(reads(chord), offline), reads(chord));
  check("and the rest of the column is as it was", isFolded("menu") && same(reads(attic), away) && titled("menu", true), [reads(attic), titles("menu")]);
  await press("menu");
  check("unfolded, they still do, and its title is its own", !!foldButton("menu") && stands("menu", false) && same(reads(chord), offline) && titled("menu", false), [reads(chord), titles("menu")]);
  await press("menu");
  applySources({ servers: [{ sourceId: chord.dataset.sourceId, online: true }] });
  check("folded again, they say it is back", isFolded("menu") && same(reads(chord), online) && titled("menu", true), [reads(chord), titles("menu")]);
};

S.TestTheBrowseColumnAfterAPageSwap = async () => {
  localStore.set("bridge-sections", "icons");
  await rig("/stats", { operator: true });
  const entry = (word) => linksOf("menu").find((a) => wordOf(a) === word);
  for (const time of ["first", "second"]) {
    await navigate(entry("Browse"));
    check(`the ${time} swap brings a folded Browse column, its button and its links' titles right`, location.pathname === "/" && loads.length === 0 && stands("sections", true) && titled("sections", true),
      [location.pathname, loads, says("sections"), titles("sections")]);
    await press("sections");
    check(`the ${time} one's button unfolds it`, stands("sections", false) && titled("sections", false), [says("sections"), titles("sections")]);
    await press("sections");
    check("and folds it again", stands("sections", true) && titled("sections", true), [says("sections"), titles("sections")]);
    await navigate(entry("Stats"));
  }
  const heard = ["not all and (max-width: 1023px)", "(min-width: 769px)"].map((q) => media.asked.filter((x) => x.media === q).reduce((n, x) => n + x.changes.length, 0));
  check("each column's width has one listener, whatever was swapped", same(heard, [1, 1]), heard);
};

// In a window 430px tall each list of sections a page brings has, from the
// moment it comes, the sizes player.css gives it: as tall as what stands over
// it and the play bar, by the root's height for that, leave it, and none, its
// place lost, while Now Playing hides it.
S.TestTheCurrentSectionStaysInsideTheListInALowWindow = async () => {
  layout.innerHeight = 430;
  sized = (nav) => {
    let at = 0;
    const step = () => (isFolded("sections") ? 46 : 35);
    const tall = () => (styleHides(nav.parentNode) ? (at = 0) : Math.max(0, 291 - parseFloat(doc.documentElement.style["--np-bar-h"] ?? 68)));
    const end = () => (tall() ? Math.max(0, nav.children.length * step() - 2 - tall()) : 0);
    const box = (y, height) => ({ ...zero, top: y, bottom: y + height, height, width: step() });
    Object.defineProperties(nav, {
      clientHeight: { get: tall }, scrollHeight: { get: () => tall() + end() },
      scrollTop: { get: () => (at = Math.max(0, Math.min(at, end()))), set: (y) => { at = y; } },
    });
    nav.box = () => box(131, tall());
    const add = nav.appendChild;
    nav.appendChild = (a) => {
      a.box = () => box(131 + nav.children.indexOf(a) * step() - nav.scrollTop, step() - 2);
      a.scrollIntoView = () => check("no section's link is scrolled into view, which scrolls the window too", false);
      return add.call(nav, a);
    };
  };
  const list = () => doc.getElementById("player-sections");
  const shows = () => { const a = list().querySelector('[aria-current="page"]').box(), b = list().box(); return a.top >= b.top && a.bottom <= b.bottom; };
  const barAt = async (h) => { layout.barH = h; await settle(); };
  const after = async (what, does) => { await does(); check(`${what}: the whole of its link is inside the list`, shows(), [list().scrollTop, list().clientHeight]); };
  lib.levels.set("", { folders: [], tracks: [] });
  await after("Folders, the last section, loaded", () => bridgePlaying("/folders"));
  scrollTo(300);
  await advance(500);
  await navigate(linksOf("menu").find((a) => wordOf(a) === "Stats"));
  const writes = codeScrolls.length;
  await after("swapped in again", back);
  check("the swap wrote the window's scroll once, the route's return to the reader's place", same(codeScrolls.slice(writes), [["scrollTo", 300]]), codeScrolls.slice(writes));
  const watched = [...resizeObservers].flatMap((o) => [...o.heights.keys()]).filter((t) => t.attrs.id === "player-sections");
  check("one observer watches one list, the new one", watched.length === 1 && watched[0] === list(), watched.length);
  await after("Back from Now Playing", async () => { await navigate(opener()); await back(); });
  await after("More opened", () => barAt(200));
  await after("folded", () => press("sections"));
  await barAt(112);
  await after("Playlists, above what the list showed", () => navigate(linksOf("sections")[3]));
  list().scrollTop = 100;
  await barAt(200);
  win.dispatchEvent({ type: "player:rerender" });
  await settle();
  check("a list the reader scrolled stays there while the section shows, More opened and the page drawn again", list().scrollTop === 100 && shows(), list().scrollTop);
  // Playlists is the page's; the keyboard's focus is on Folders, at the list's other end.
  const held = linksOf("sections").at(-1);
  const holds = () => { const a = held.box(), b = list().box(); return doc.activeElement === held && a.top >= b.top && a.bottom <= b.bottom; };
  held.focus();
  list().scrollTop = 1000;
  check("the focused section's link begins inside the list", holds(), list().scrollTop);
  win.dispatchEvent({ type: "player:rerender" });
  await settle();
  check("the page drawn again leaves the focused section's link in the list", holds(), list().scrollTop);
  await barAt(230);
  check("and so does a list grown shorter", holds(), list().scrollTop);
  await after("Albums, opened while the focus was on Folders", () => navigate(linksOf("sections")[0]));
};

// ---- The songs' menu (B2040) ----
//
// A song's "⋯", the one <dialog> it opens, what its buttons send, and the line
// that says what came of it. A case answers a save as the bridge's routes do
// (handlers_player_songs.go), by its path in `posts`.

const [LISTS, NAMES, HEARTS] = ["playlists", "playlist-names", "favorites"].map((p) => `/api/player/${p}`);
const APPEND = "/api/output/player/queue/append";
const HEART = String.fromCodePoint(0x2665, 0xfe0e);
const song = (n, o = {}) => ({ id: `s${n}`, path: `Lib/Menu/0${n}.flac`, title: `Song ${n}`, artist: `Singer ${n}`, track: n, codec: "FLAC", rateHz: 44100, bits: 16,
  duration: 200, play: { kind: "universal", contentType: "audio/flac" }, bridge: { way: "pcm" }, ...o });
const dsdSong = (n, o = {}) => song(n, { path: `Lib/Menu/0${n}.dsf`, codec: "DSF", isDsd: true, rateHz: 2822400, bits: 1,
  play: { kind: "none", contentType: "audio/x-dsf" }, bridge: { way: "native" }, ...o });
// songsAt opens the library's first album, its rows these, on that output.
async function songsAt(songs, output = "browser") {
  if (output === "bridge") await bridgePlaying();
  else await rig("/albums");
  lib.tracks.set(hex(1), songs);
  await navigate(tile(0));
}
const songRow = (i) => playerView().querySelectorAll(".track")[i];
const heartsShown = () => playerView().querySelectorAll(".track").map((r) => !!r.querySelector(".track-heart"));
const menu = () => doc.querySelector("dialog");
const menuItems = () => menu().querySelectorAll(".song-menu-item");
const itemWords = () => menuItems().map((n) => n.textContent);
const itemOf = (words) => menuItems().find((n) => n.textContent === words);
const open = async (more) => { more.click(); await settle(); return more; };
const openSong = (i) => open(songRow(i).querySelector(".track-more"));
const headButton = (words) => playerView().querySelector(".detail-actions").querySelectorAll("button").find((b) => b.textContent === words);
const pressItem = async (words) => { itemOf(words).click(); await settle(); };
const said = () => doc.querySelector(".player-say-words").textContent;
const dismissal = () => doc.querySelector(".player-say button");
const sentTo = (path) => log.filter((e) => e.method === "POST" && e.path === path).map((e) => e.body);
const refuses = (status, error, message, more = {}) => () => ({ status, body: { error, message, ...more } });
const saves = (e) => ({ body: { favorite: e.body.favorite, changed: true } });
const noAnswer = () => { throw new TypeError("Failed to fetch"); };
// oneList gives the bridge one playlist, Late Night, which takes all it is sent;
// albumAdds presses the album's button and that list, and says what went to it.
const [LIST, TO_LIST] = ["Late Night · 3 songs", `${LISTS}/n/tracks`];
function oneList() {
  gets.set(NAMES, () => ({ body: { playlists: [{ id: "n", name: "Late Night", count: 3 }] } }));
  posts.set(TO_LIST, (e) => ({ body: { id: "n", name: "Late Night", added: e.body.tracks.length, already: 0, leftOut: 0, backslash: 0 } }));
}
async function albumAdds() {
  await open(headButton("Add to playlist…"));
  await pressItem(LIST);
  return sentTo(TO_LIST).at(-1).tracks;
}
// pressedIn opens song i's menu and presses these items of it in turn; the last
// one's request, to path, waits until the case lets its answer come.
async function pressedIn(i, path, ...items) {
  await openSong(i);
  for (const words of items.slice(0, -1)) await pressItem(words);
  const release = hold(path);
  await pressItem(items.at(-1));
  return async () => { release(); await settle(); };
}
const escapes = async () => { menu().escape(); await settle(); };
// A box laid out by the case; the menu's own, as high as what it shows or as
// songmenu.js lets it be (player.css reads that); and where it has put the menu.
const boxAt = (left, top, width, height) => () => ({ ...zero, left, top, width, height, right: left + width, bottom: top + height });
const menuOf = (width, height) => () => boxAt(0, 0, width, Math.min(height, parseFloat(menu().style.getPropertyValue("--menu-h")) || height))();
const spot = () => ["--menu-x", "--menu-y"].map((k) => menu().style.getPropertyValue(k));
const heard = (n) => [n.listeners, n.capturing].flatMap((x) => Object.values(x).flat()).length;

for (const [name, output, queue, why] of [
  ["ThisBrowser", "browser", "Add to this browser's queue",
    ["", "DSD — not playable in a browser · the bridge's player plays it (DSD64, native)", "", "DSD — not playable in a browser"]],
  ["TheBridge", "bridge", "Add to the bridge's queue", ["", "", "", "A DSD rate the bridge's DAC does not take"]],
]) {
  S[`TestASongsMenuOffersWhatTheOutputPlays/${name}`] = async () => {
    await songsAt([song(1), dsdSong(2), song(3, { favorite: true }), dsdSong(4, { bridge: { way: "none", reason: "dsd_rate_not_played" } })], output);
    for (let i = 0; i < 4; i++) {
      const [n, row] = [`Song ${i + 1}`, songRow(i)];
      const more = row.children.at(-1);
      check(`${n}: nine cells, the last its menu's button, a character named for the song`, row.children.length === 9 && more.tagName === "BUTTON" &&
        more.textContent === "⋯" && more.children.length === 0 && same([more.attrs.type, more.attrs["aria-label"]], ["button", `More for ${n}`]), [row.children.length, more.attrs]);
      const [title, heart] = [".track-title", ".track-heart"].map((sel) => row.querySelector(sel));
      check(`${n}: its title's button says its title alone, and a favorite's heart stands beside it, in words too`,
        title.textContent === n && !!heart === (i === 2) && (!heart || (heart.parentNode === title.parentNode && heart.textContent === HEART && heart.attrs["aria-label"] === "Favorite")),
        [title.textContent, heart?.attrs]);
      await open(more);
      const [first] = menuItems();
      const words = [queue, "Add to playlist…", i === 2 ? "Remove from favorites" : "Add to favorites", "Download"];
      check(`${n}: its menu names it and its artist, and offers what can be done with it`, menu().open && same(itemWords(), words) &&
        doc.getElementById(menu().attrs["aria-labelledby"])?.textContent === n && menu().querySelector(".song-menu-by")?.textContent === `Singer ${i + 1}`, [itemWords(), menu().textContent]);
      const reason = doc.getElementById(first.attrs["aria-describedby"] || "none")?.textContent || "";
      check(`${n}: the queue is offered where this output plays it, and else says why in the row's words`,
        first.disabled === !!why[i] && reason === why[i] && (!why[i] || row.querySelector(".track-why").textContent === why[i]), [first.disabled, reason]);
      check(`${n}: the focus is on the first that can be pressed`, doc.activeElement === menuItems()[why[i] ? 1 : 0], focusOf());
      check(`${n}: Download is its link`, itemOf("Download").tagName === "A" && itemOf("Download").hasAttribute("download") &&
        itemOf("Download").attrs.href === `/api/player/download?path=Lib%2FMenu%2F0${i + 1}.${i % 2 ? "dsf" : "flac"}`, itemOf("Download").attrs);
      menu().escape();
      await settle();
      check(`${n}: Escape closes it and gives the focus back to its button`, !menu().open && doc.activeElement === more, focusOf());
    }
    check("nothing was sent, and nothing said", log.every((e) => e.method === "GET") && said() === "", said());
  };
}

S.TestALongListHasOneMenuAndOneListener = async () => {
  await rig("/playlists");
  lib.tracks.set("p0", Array.from({ length: 20000 }, (_, i) => song(i + 1, { path: `Lib/Long/${i + 1}.flac` })));
  await navigate(tile(0));
  const list = playerView().querySelector(".tracks");
  const drawnRows = list.querySelectorAll(".track");
  check("20,000 rows, each of nine cells that end with a plain button", drawnRows.length === 20000 &&
    drawnRows.every((r) => r.children.length === 9 && r.children[8].className === "track-more" && r.children[8].children.length === 0), drawnRows.length);
  check("no row's button has a listener, and the list has one", drawnRows.every((r) => heard(r.children[8]) === 0) && heard(list) === 1, heard(list));
  const dialogs = doc.querySelectorAll("dialog");
  check("one menu for the page, outside what a view draws", dialogs.length === 1 && !doc.querySelector("main").contains(dialogs[0]), dialogs.length);
  await openSong(19999);
  check("the last row's button opens it for that song", menu().open && menu().textContent.startsWith("Song 20000"), menu().textContent);
  posts.set(HEARTS, saves);
  await pressItem("Add to favorites");
  check("and saves that one", same(sentTo(HEARTS), [{ track: "Lib/Long/20000.flac", favorite: true }]) && !!drawnRows[19999].querySelector(".track-heart"), sentTo(HEARTS));
};

S.TestAHeartIsGivenAndTakenFromASongsMenu = async () => {
  // The third row is the first's song, as another device wrote its path.
  await songsAt([song(1), song(2), song(3, { path: "/lib/menu/01.FLAC" })]);
  posts.set(HEARTS, saves);
  const more = songRow(0).querySelector(".track-more");
  await open(more);
  const release = hold(HEARTS);
  const give = itemOf("Add to favorites");
  await pressItem("Add to favorites");
  check("while the bridge has not answered: the button disabled, the menu open, nothing said and no heart", give.disabled && menu().open && said() === "" && !heartsShown().includes(true),
    [give.disabled, said(), heartsShown()]);
  give.fire("click");
  await pressItem("Add to playlist…");
  check("a second press, and one of another button, send and open nothing", sentTo(HEARTS).length === 1 && !!itemOf("Add to favorites"), [sentTo(HEARTS), itemWords()]);
  release();
  await settle();
  check("answered: the song's rows have their heart, without a new load, and the words", same(heartsShown(), [true, false, true]) && said() === "Added to your favorites.", [heartsShown(), said()]);
  check("the menu is closed, the focus on the song's button", !menu().open && doc.activeElement === more, focusOf());
  await open(more);
  check("the menu now offers to take it away", same(itemWords().slice(1), ["Add to playlist…", "Remove from favorites", "Download"]), itemWords());
  await pressItem("Remove from favorites");
  check("which says which of the two it wants", same(sentTo(HEARTS), [true, false].map((favorite) => ({ track: "Lib/Menu/01.flac", favorite }))), sentTo(HEARTS));
  check("and takes the hearts off, in words", !heartsShown().includes(true) && said() === "Removed from your favorites.", [heartsShown(), said()]);
  // A phone was there first, both ways: the page follows what the bridge has.
  for (const [i, words, favorite, now] of [[1, "Add to favorites", true, "It's already in your favorites."], [1, "Remove from favorites", false, "It wasn't in your favorites any more."]]) {
    posts.set(HEARTS, () => ({ body: { favorite, changed: false } }));
    await openSong(i);
    await pressItem(words);
    check(`${words}, as a phone had done already`, said() === now && heartsShown()[i] === favorite, [said(), heartsShown()]);
  }
};

S.TestANewPlaylistIsNamedAndATakenNameOffered = async () => {
  await songsAt([song(1)]);
  gets.set(NAMES, () => ({ body: { playlists: [{ id: "a", name: "<b>Late</b> & Night", count: 1 }, { id: "b", name: "Morning", count: 12 }] } }));
  await openSong(0);
  await pressItem("Add to playlist…");
  check("New playlist… first, then the playlists by name, each a name and its songs, with no field to filter two",
    same(itemWords(), ["Back", "New playlist…", "<b>Late</b> & Night · 1 song", "Morning · 12 songs"]) && !menu().querySelector("input"), itemWords());
  check("a name is text, never markup", itemOf("<b>Late</b> & Night · 1 song").children.length === 1 && !menu().querySelector("b"), menu().textContent);
  check("the focus is on New playlist…", doc.activeElement === itemOf("New playlist…"), focusOf());
  await pressItem("New playlist…");
  const [name, create, alert] = ["input", "form button", '[role="alert"]'].map((sel) => menu().querySelector(sel));
  check("a named field with Create, the focus in it", doc.activeElement === name && !!name.attrs["aria-label"] && create.textContent === "Create", [focusOf(), create?.textContent]);
  const submit = async (words) => { name.value = words; create.focus(); menu().querySelector("form").fire("submit"); await settle(); };
  posts.set(LISTS, refuses(400, "bad_name", "A playlist needs a name, at most 1,024 bytes long."));
  await submit("  ");
  check("a name the bridge refuses says so beside the field, which stays, with Create live and focused again",
    menu().open && alert.textContent === "A playlist needs a name, at most 1,024 bytes long." && !create.disabled && doc.activeElement === create, [alert.textContent, create.disabled, focusOf()]);
  posts.set(LISTS, refuses(409, "playlist_name_taken", "There is one.", { id: "a", name: "<b>Late</b> & Night" }));
  await submit("<B>LATE</B> & night");
  check("a name that is taken says so, in the name the playlist has", menu().open && alert.textContent.startsWith("There is a playlist “<b>Late</b> & Night” already.") && said() === "", [alert.textContent, said()]);
  posts.set(`${LISTS}/a/tracks`, () => ({ body: { id: "a", name: "<b>Late</b> & Night", added: 1, already: 0, leftOut: 0, backslash: 0 } }));
  await pressItem("Add to <b>Late</b> & Night");
  check("and offers to add to that one", same(sentTo(`${LISTS}/a/tracks`), [{ tracks: ["Lib/Menu/01.flac"] }]) && !menu().open && said() === "Added to <b>Late</b> & Night.", [said(), menu().open]);
  posts.set(LISTS, () => ({ body: { id: "c", name: "Fresh", added: 1, already: 0, leftOut: 0, backslash: 0 } }));
  await openSong(0);
  await pressItem("Add to playlist…");
  await pressItem("New playlist…");
  menu().querySelector("input").value = " Fresh ";
  menu().querySelector("form").fire("submit");
  menu().querySelector("form").fire("submit");
  await settle();
  check("a free name makes it, with the song in it, once", same(sentTo(LISTS).slice(2), [{ name: " Fresh ", tracks: ["Lib/Menu/01.flac"] }]) && !menu().open && said() === "Added to Fresh.",
    [sentTo(LISTS), said()]);
};

S.TestTheMenuClosesWithItsPage = async () => {
  if (!boostScript) return check("app.js's boost router is given", false, "no boost script");
  await songsAt([song(1), song(2)]);
  const old = await openSong(1);
  await drawAgain();
  check("the page drawn again at its address leaves the menu open, and the focus in it", menu().open && menu().contains(doc.activeElement) && !old.isConnected, [menu().open, focusOf()]);
  menu().escape();
  await settle();
  check("closed then, its button gone: the page's heading has the focus", !menu().open && headingFocused(), focusOf());
  await openSong(0);
  await back();
  check("Back closes it, the heading of the page it leads to with the focus", location.pathname === "/albums" && !menu().open && headingFocused(), [location.pathname, menu().open, focusOf()]);
  await forward();
  const more = await openSong(0);
  menu().fire("pointerdown");
  menu().fire("click");
  await settle();
  check("a press beside it closes it", !menu().open && doc.activeElement === more, focusOf());
  await openSong(0);
  itemOf("Download").fire("pointerdown");
  menu().fire("click");
  await settle();
  check("one that began inside it does not", menu().open);
  const ev = itemOf("Download").fire("click");
  await settle();
  check("Download is left to the browser, and closes it", !ev.defaultPrevented && !menu().open && loads.length === 0, [ev.defaultPrevented, menu().open, loads]);
  await openSong(0);
  win.dispatchEvent({ type: "pagehide", persisted: true });
  await settle();
  check("so does a page the browser keeps for Back", !menu().open);
  await openSong(0);
  menu().escape();
  await openSong(1);
  check("another song's opened before the browser has told of the closing stands, whole", menu().open && menu().textContent.startsWith("Song 2") && menuItems().length === 4, menu().textContent);
  await escapes();
  await navigate(doc.getElementById("primary-nav").querySelector('a[href="/stats"]'));
  await back();
  check("back from an operator page there is one menu and one message line still", !!songRow(0) && [doc.querySelectorAll("dialog"), doc.querySelectorAll(".player-say")].every((n) => n.length === 1));
};

S.TestASavesAnswerFindsThePageAsItIsThen = async () => {
  await songsAt([song(1), song(2)]);
  posts.set(HEARTS, saves);
  const press = async (i) => { await openSong(i); const release = hold(HEARTS); await pressItem("Add to favorites"); return async () => { release(); await settle(); }; };
  let answers = await press(0);
  await drawAgain();
  await answers();
  check("the list drawn again while the request was out has the heart", same(heartsShown(), [true, false]) && !menu().open && said() === "Added to your favorites.", [heartsShown(), said()]);
  // The album is read before the save, and drawn after it.
  answers = await press(1);
  const drawsLate = hold(`/api/player/albums/${hex(1)}`);
  await drawAgain();
  await answers();
  drawsLate();
  await settle();
  check("and so has one whose rows were read before the save", heartsShown()[1] === true, heartsShown());
  answers = await press(0);
  await back();
  const left = [location.pathname, menu().open];
  await answers();
  check("on a page left meanwhile the menu is closed, and what was done is said there", same(left, ["/albums", false]) && said() === "Added to your favorites.", [left, said()]);
};

S.TestWhatAnAddToAPlaylistSays = async () => {
  await songsAt([song(1), song(2), song(3)]);
  gets.set(NAMES, () => ({ body: { playlists: [{ id: "n", name: "Late Night", count: 3 }] } }));
  const did = (added, already, leftOut, backslash = 0) => () => ({ body: { id: "n", name: "Late Night", added, already, leftOut, backslash } });
  const gone = "not in this bridge's library any more.";
  const renamed = "phones can't save a file name with a backslash in it.";
  const alone = "This song's file name has a backslash in it, which phones can't save. Rename the file first.";
  const unknown = "It isn't known whether this was added: look at the playlist.";
  for (const [album, answer, words, error] of [
    [false, did(1, 0, 0), "Added to Late Night."],
    [false, did(0, 1, 0), "It's already in Late Night."],
    [true, did(3, 0, 0), "3 songs added to Late Night."],
    [true, did(1, 2, 0), "1 song added to Late Night, 2 were in it already."],
    [true, did(2, 1, 0), "2 songs added to Late Night, 1 was in it already."],
    [true, did(0, 3, 0), "They're already in Late Night."],
    [true, did(1, 1, 1), `1 song added to Late Night, 1 was in it already. 1 song was left out: ${gone}`],
    [true, did(1, 0, 2), `1 song added to Late Night. 2 songs were left out: ${gone}`],
    [true, did(1, 0, 2, 2), `1 song added to Late Night. 2 songs were left out: ${renamed}`],
    [true, did(0, 1, 2, 1), `They're already in Late Night. 1 song was left out: ${gone} 1 song was left out: ${renamed}`],
    [false, refuses(404, "not_in_library", "This bridge's library doesn't have that any more."), "This bridge's library doesn't have that any more.", true],
    [false, refuses(400, "backslash_in_name", alone), alone, true],
    [true, refuses(409, "playlist_full", "Nothing was added: the playlist would be larger than a phone can send back."), "Nothing was added: the playlist would be larger than a phone can send back.", true],
    [false, refuses(500, "internal", "internal error"), "The bridge couldn't save this: its log says why.", true],
    [false, noAnswer, unknown, true],
    [true, () => ({ status: 502, body: null }), unknown, true],
  ]) {
    posts.set(TO_LIST, answer);
    const before = sentTo(TO_LIST).length;
    if (album) await open(headButton("Add to playlist…"));
    else {
      await openSong(1);
      await pressItem("Add to playlist…");
    }
    const list = itemOf(LIST);
    list.click();
    list.fire("click");
    await settle();
    const sent = sentTo(TO_LIST).slice(before);
    check(`${album ? "an album" : "a song"}: ${words}`, said() === words && dismissal().hidden === !error && !menu().open, [said(), dismissal().hidden, menu().open]);
    check("sent once, the songs to add and no list", same(sent, [{ tracks: album ? [1, 2, 3].map((n) => `Lib/Menu/0${n}.flac`) : ["Lib/Menu/02.flac"] }]), sent);
  }
};

S.TestAnAlbumsHeartIsItsOwn = async () => {
  await songsAt([song(1)]);
  const heart = () => playerView().querySelector(".btn-heart");
  const reads = () => [heart().textContent, heart().attrs["aria-pressed"], heart().attrs["aria-label"]];
  const [empty, full] = [["♡", "false", "Favorite"], [HEART, "true", "Favorite"]];
  check("an album that is no favorite has an empty heart, not pressed", same(reads(), empty), reads());
  posts.set(HEARTS, saves);
  const release = hold(HEARTS);
  heart().focus();
  await open(heart());
  heart().click();
  check("while the request is out it is disabled, and as it was", heart().disabled && same(reads(), empty) && sentTo(HEARTS).length === 1, [heart().disabled, reads()]);
  release();
  await settle();
  check("then it is pressed, in words too, the focus on it and no song's row marked",
    same(reads(), full) && !heart().disabled && doc.activeElement === heart() && said() === "Added to your favorites." && !heartsShown().includes(true), [reads(), said(), focusOf()]);
  await open(heart());
  check("a second press takes it away, both naming the album", same(reads(), empty) && said() === "Removed from your favorites." &&
    same(sentTo(HEARTS), [true, false].map((favorite) => ({ album: hex(1), favorite }))), [reads(), sentTo(HEARTS)]);
  for (const [answer, words] of [
    [refuses(409, "favorites_full", "The favorites are full: a phone couldn't send one more back."), "The favorites are full: a phone couldn't send one more back."],
    [refuses(500, "internal", "internal error"), "The bridge couldn't save this: its log says why."],
    [noAnswer, "It isn't known whether this was saved: look at your favorites."],
  ]) {
    posts.set(HEARTS, answer);
    await open(heart());
    check(`a save that fails leaves the heart as it was: ${words}`, same(reads(), empty) && !heart().disabled && said() === words && !dismissal().hidden, [reads(), said()]);
  }
  // The album's own answer brings the flag on the next load.
  lib.albums[0].favorite = true;
  await drawAgain();
  check("an album the bridge says is a favorite has a full heart", same(reads(), full), reads());
};

S.TestAHeartTakenAwayLeavesItsSongOnTheFavorites = async () => {
  let kept = [song(1, { favorite: true }), song(2, { favorite: true })];
  gets.set(HEARTS, () => ({ body: { stored: true, albums: [], tracks: structuredClone(kept) } }));
  posts.set(HEARTS, saves);
  await rig("/favorites");
  check("both favorites have their heart", same(heartsShown(), [true, true]), heartsShown());
  await openSong(0);
  await pressItem("Remove from favorites");
  check("the song stays where it is, without its heart", same(heartsShown(), [false, true]) && titleOfSong(0) === "Song 1", heartsShown());
  await openSong(0);
  await pressItem("Add to favorites");
  check("so that a second press undoes a wrong one", same(heartsShown(), [true, true]) && same(sentTo(HEARTS).map((b) => b.favorite), [false, true]), [heartsShown(), sentTo(HEARTS)]);
  await openSong(0);
  await pressItem("Remove from favorites");
  kept = kept.slice(1);
  await drawAgain();
  check("until the page is drawn anew", same(heartsShown(), [true]) && titleOfSong(0) === "Song 2", heartsShown());
};
const titleOfSong = (i) => songRow(i).querySelector(".track-title").textContent;

S.TestWhatIsAddedIsTheEditionShown = async () => {
  const [flac, dsd] = [[1, 2, 3].map((n) => song(n, { path: `Lib/Two/FLAC/0${n}.flac` })), [3, 1, 2].map((n) => dsdSong(n, { path: `Lib/Two/DSD/0${n}.dsf` }))];
  await songsAt([...flac, ...dsd]);
  oneList();
  const pick = async (label) => { playerView().querySelectorAll(".edition-btn").find((b) => b.textContent === label).click(); await settle(); };
  const first = await albumAdds();
  check("the album opens on the edition this browser plays, and adds that one", same(first, flac.map((t) => t.path)) && titleOfSong(0) === "Song 1", first);
  await pick("DSD64 · 3");
  const second = await albumAdds();
  check("the other one picked, it adds that one, in the order it shows", titleOfSong(0) === "Song 3" && same(second, ["03", "01", "02"].map((n) => `Lib/Two/DSD/${n}.dsf`)), second);
  // Picked back: the first list and this one draw the same songs.
  await pick("FLAC 44.1/16 · 3");
  posts.set(HEARTS, saves);
  await openSong(1);
  await pressItem("Add to favorites");
  check("the first picked again, a song's heart is on the list that shows", same(sentTo(HEARTS), [{ track: "Lib/Two/FLAC/02.flac", favorite: true }]) && same(heartsShown(), [false, true, false]), heartsShown());
};

S.TestWhatIsAddedIsTheSourceShown = async () => {
  // Its second and fourth songs are another server's.
  const songs = [1, 2, 3, 4].map((n) => song(n, n % 2 ? {} : { path: `NAS/Two/0${n}.flac`, sourceId: "nas" }));
  const [one, two, three, four] = songs.map((t) => t.path);
  gets.set("/api/player/sources", () => ({ body: { sources: [{ id: "local", name: "This bridge" }, { id: "nas", name: "NAS" }] } }));
  await songsAt(songs);
  oneList();
  const pick = async (label) => { playerView().querySelectorAll(".source-filter-btn").find((b) => b.textContent === label).click(); await settle(); };
  const whole = await albumAdds();
  check("an album of two sources opens on all its songs, and adds them all", same(whole, [one, two, three, four]), whole);
  for (const [label, want] of [["This bridge", [one, three]], ["NAS", [two, four]], ["All", [one, two, three, four]]]) {
    await pick(label);
    const added = await albumAdds();
    check(`${label} chosen: what is added is what the list shows`, same(added, want) && playerView().querySelectorAll(".track").length === want.length, added);
  }
  await pick("NAS");
  await navigate(button("Add to queue"));
  check("Add to queue still takes the album whole, as its Play does", said() === "4 songs added to this browser's queue.", said());
};

S.TestAnAlbumsButtonOpensItsPlaylistsAtOnce = async () => {
  await songsAt([song(1), song(2)]);
  oneList();
  const add = headButton("Add to playlist…");
  check("it stands after the album's heart, the last of the head's buttons, under the name it shows", !add.attrs["aria-label"] &&
    same(add.parentNode.children.map((b) => b.textContent), ["Play", "Shuffle", "Add to queue", "♡", "Add to playlist…"]), add.parentNode.textContent);
  win.innerWidth = 1280;
  layout.innerHeight = 700;
  const placed = () => [...spot(), menu().getBoundingClientRect().height];
  menu().box = menuOf(320, 230);
  add.box = boxAt(850, 200, 140, 36);
  await open(add);
  const lists = ["New playlist…", LIST];
  check("one press opens the list of playlists, with no Back: nothing is behind it", menu().open && menu().textContent.startsWith("Add to playlist") && same(itemWords(), lists), menu().textContent);
  check("the focus on New playlist…", doc.activeElement === itemOf("New playlist…"), focusOf());
  check("under its button, not over the ones before it", same(placed(), ["850px", "240px", 230]), placed());
  await pressItem("New playlist…");
  await pressItem("Back");
  check("Back from a new playlist's name leads to that list, which has none still", same(itemWords(), lists), itemWords());
  await escapes();
  check("Escape gives the focus back to it", !menu().open && doc.activeElement === add, focusOf());
  menu().box = menuOf(320, 2000);
  await open(add);
  check("more playlists than the window holds stand there too, and scroll", same(placed(), ["850px", "240px", 452]), placed());
  await escapes();
  await openSong(0);
  check("a song's menu, opened after it, has the window's height", same([placed()[1], placed()[2]], ["8px", 684]), placed());
  await escapes();
  add.box = boxAt(1100, 600, 140, 36);
  await open(add);
  check("low at the window's right edge it is moved inside, by no more than it needs", same(placed(), ["952px", "452px", 240]), placed());
  layout.innerHeight = 200;
  win.dispatchEvent({ type: "resize" });
  check("and into a window lower than that", same(placed(), ["952px", "8px", 184]), placed());
  await pressItem(LIST);
  check("and a playlist takes the album's songs, in one press more", same(sentTo(TO_LIST), [{ tracks: ["Lib/Menu/01.flac", "Lib/Menu/02.flac"] }]) &&
    !menu().open && doc.activeElement === add && said() === "2 songs added to Late Night.", [sentTo(TO_LIST), said(), focusOf()]);
};

S.TestASongsKeyIsTheBridgesOnThePageToo = async () => {
  await rig("/albums");
  const { songKey } = await import(new URL("trackmarks.js", dirURL));
  for (const { name, path, key } of JSON.parse(readFileSync(songKeysFile, "utf8"))) check(`${name}: ${path}`, songKey(path) === key, [songKey(path), key]);
};

S.TestAHeartIsOnEverySpellingOfItsSong = async () => {
  // Two spellings of one song, whose capital sigma ends a word, and a song whose
  // small letters are others.
  await songsAt([song(1, { path: "ΟΔΟΣ/ΦΩΣ.flac" }), song(2, { path: "οδοσ/φωσ.flac" }), song(3, { path: "οδος/φως.flac" })]);
  posts.set(HEARTS, saves);
  for (const i of [0, 1]) {
    for (const [words, on] of [["Add to favorites", true], ["Remove from favorites", false]]) {
      await openSong(i);
      await pressItem(words);
      check(`${words}, pressed on ${songRow(i).querySelector(".track-title").textContent}: on both spellings, and on no other song`, same(heartsShown(), [on, on, false]), heartsShown());
    }
  }
};

S.TestAnAnswerClosesOnlyTheMenuItWasPressedIn = async () => {
  await songsAt([song(1), song(2)]);
  oneList();
  posts.set(HEARTS, saves);
  const heart = (words) => pressedIn(0, HEARTS, words);
  const lists = () => pressedIn(1, TO_LIST, "Add to playlist…", LIST);
  const second = () => songRow(1).querySelector(".track-more");
  // The first menu is left with Escape while its request is out.
  let [answers, others] = [await heart("Add to favorites"), null];
  await escapes();
  others = await lists();
  await answers();
  check("the first menu's answer leaves the second one open, its own press still out", menu().open && itemOf(LIST)?.disabled === true, [menu().open, itemWords()]);
  check("the song has its heart behind it, and nothing is said under it", same(heartsShown(), [true, false]) && said() === "", [heartsShown(), said()]);
  await others();
  check("the second's answer closes it, the focus on its button, and is what is said", !menu().open && doc.activeElement === second() && said() === "Added to Late Night.", [menu().open, focusOf(), said()]);
  answers = await heart("Remove from favorites");
  await escapes();
  others = await lists();
  await others();
  const closed = [menu().open, said()];
  await advance(5000);
  await answers();
  check("the other way round: the second's closes it and is said, and the first's takes its place", same(closed, [false, "Added to Late Night."]) && said() === "Removed from your favorites.", [closed, said()]);
  // The album's heart is pressed in no menu at all.
  posts.set(HEARTS, saves);
  const release = hold(HEARTS);
  await open(playerView().querySelector(".btn-heart"));
  await advance(6000);
  others = await lists();
  release();
  await settle();
  check("the answer to the album's heart closes no menu either", menu().open && itemOf(LIST)?.disabled === true && said() === "", [menu().open, said()]);
  await others();
  check("which its own answer does", !menu().open && said() === "Added to Late Night.", [menu().open, said()]);
};

S.TestWhatComesUnderAnOpenMenuIsSaidAsItCloses = async () => {
  await songsAt([song(1), song(2), song(3)]);
  oneList();
  posts.set(HEARTS, saves);
  const stands = async (ms) => { await advance(ms); return said(); };
  let heart = await pressedIn(0, HEARTS, "Add to favorites");
  await escapes();
  await openSong(1);
  await heart();
  const under = said();
  check("under an open menu nothing is said, however long it stays open", under === "" && await stands(20000) === "" && menu().open && !itemOf("Add to favorites").disabled, [under, said(), menu().open]);
  await escapes();
  check("its closing says it", said() === "Added to your favorites." && dismissal().hidden, said());
  check("for six seconds from then", await stands(5999) === "Added to your favorites." && await stands(1) === "", said());
  // Two answers under one open menu, a heart's and a playlist's, in both orders.
  const unknown = "It isn't known whether this was saved: look at your favorites.";
  for (const [what, heartSays, heartFirst, words] of [
    ["an error before a success", noAnswer, true, unknown],
    ["a success before an error", noAnswer, false, unknown],
    ["two successes, the playlist's the later", saves, true, "Added to Late Night."],
    ["two successes, the heart's the later", saves, false, "Added to your favorites."],
  ]) {
    posts.set(HEARTS, heartSays);
    heart = await pressedIn(1, HEARTS, "Add to favorites");
    await escapes();
    const list = await pressedIn(0, TO_LIST, "Add to playlist…", LIST);
    await escapes();
    await openSong(2);
    for (const answers of heartFirst ? [heart, list] : [list, heart]) await answers();
    const under = said();
    await escapes();
    const error = words === unknown;
    check(`${what}: ${error ? "the error is said" : "the later one is said"}`, under === "" && said() === words && dismissal().hidden === !error, [under, said()]);
    check(error ? "and stands until it is dismissed" : "and goes after six seconds", await stands(60000) === (error ? words : ""), said());
    if (error) await open(dismissal());
    posts.set(HEARTS, saves);
    if (!error) { await openSong(1); await pressItem("Remove from favorites"); await advance(6000); }
  }
  // The browser tells of a menu's closing in a task of its own: an answer can come before that.
  const list = await pressedIn(0, TO_LIST, "Add to playlist…", LIST);
  await escapes();
  heart = await pressedIn(1, HEARTS, "Add to favorites");
  await list();
  posts.set(HEARTS, () => { menu().escape(); return noAnswer(); });
  await heart();
  check("an error that comes just as the menu closes is said, not the success that waited there", !menu().open && said() === unknown && !dismissal().hidden, said());
};

S.TestANameRefusedOnceItsMenuIsClosedIsSaidOnTheLine = async () => {
  await songsAt([song(1), song(2)]);
  oneList();
  const taken = "A playlist has that name already.";
  const bad = "A playlist needs a name, at most 1,024 bytes long.";
  for (const [answer, words] of [[refuses(409, "playlist_name_taken", taken, { id: "n", name: "Late Night" }), taken], [refuses(400, "bad_name", bad), bad]]) {
    // The browser tells of a closing in a task of its own, so the last of these finds the field there still.
    for (const [when, another, own] of [["with no menu open, said at once"], ["said as another song's menu closes", true], ["said where its own menu closes just as it comes", false, true]]) {
      posts.set(LISTS, (e) => { if (own) menu().escape(); return answer(e); });
      await openSong(0);
      await pressItem("Add to playlist…");
      await pressItem("New playlist…");
      menu().querySelector("input").value = "late night";
      const release = hold(LISTS);
      menu().querySelector("form").fire("submit");
      await settle();
      if (!own) await escapes();
      if (another) await openSong(1);
      const before = menu().textContent;
      release();
      await settle();
      if (another) {
        check(`under another song's menu, which stays as it is: ${words}`, menu().open && menu().textContent === before && before.startsWith("Song 2") && said() === "", [menu().textContent, said()]);
        await escapes();
      }
      check(`${when}, until it is dismissed: ${words}`, !menu().open && said() === words && !dismissal().hidden, [said(), dismissal().hidden]);
      await open(dismissal());
    }
  }
};

S.TestAMenuLeftOpenKeepsItsButtonsPlace = async () => {
  await songsAt([song(1)]);
  oneList();
  const more = songRow(0).querySelector(".track-more");
  // Out of the page a button has no box, as in a browser.
  more.box = () => (more.isConnected ? boxAt(1100, 600, 44, 44)() : zero);
  const inside = ([x, y], w, h) => parseFloat(x) >= 8 && parseFloat(y) >= 8 && parseFloat(x) + w <= win.innerWidth - 8 && parseFloat(y) + h <= layout.innerHeight - 8;
  win.innerWidth = 1280;
  layout.innerHeight = 700;
  menu().box = boxAt(0, 0, 320, 240);
  await open(more);
  const first = spot();
  await drawAgain();
  check("the page drawn again leaves it where its button was", menu().open && !more.isConnected && same(first, ["776px", "452px"]) && same(spot(), first), [first, spot()]);
  menu().box = boxAt(0, 0, 320, 500);
  await pressItem("Add to playlist…");
  check("the taller list of playlists stands there too, moved up into a window of 1280x700", same(spot(), ["776px", "192px"]) && inside(spot(), 320, 500), spot());
  win.innerWidth = 375;
  layout.innerHeight = 600;
  win.dispatchEvent({ type: "resize" });
  check("and into one of 375x600", same(spot(), ["47px", "92px"]) && inside(spot(), 320, 500), spot());
};

// The search's songs, as apiPlayerSearch answers them: a row of the catalog with
// the album it leads to; and one the catalog has no row for, between two it has.
const hit = (t, n) => ({ ...t, album: `Record ${n}`, albumId: hex(n) });
const lostHit = (n) => hit({ path: `Lib/Menu/0${n}.flac`, title: `Song ${n}`, artist: `Singer ${n}`, favorite: true }, n);
for (const [name, output, queue, why] of [
  ["ThisBrowser", "browser", "Add to this browser's queue", "DSD — not playable in a browser"],
  ["TheBridge", "bridge", "Add to the bridge's queue", "A DSD rate the bridge's DAC does not take"],
]) {
  S[`TestASongTheSearchFindsHasTheSameMenu/${name}`] = async () => {
    const hits = [hit(song(1), 1), lostHit(2), hit(song(3), 3), hit(dsdSong(4, { bridge: { way: "none", reason: "dsd_rate_not_played" } }), 4)];
    gets.set("/api/player/search", () => ({ body: { query: "song", albums: [], artists: [], tracks: structuredClone(hits), tracksAvailable: true } }));
    if (output === "bridge") await bridgePlaying("/search?q=song");
    else await rig("/search?q=song");
    oneList();
    posts.set(HEARTS, saves);
    posts.set(APPEND, (e) => ({ body: { record: { tab: e.body.op.tab, seq: e.body.op.seq, kind: "append", status: "done", effect: "some", sent: 1, of: 1, last: "ok", release: "none" }, player: JSON.stringify(bridgeNow.now) } }));
    const list = playerView().querySelector(".rows");
    const links = () => list.querySelectorAll("a");
    const more = (i) => list.children[i].querySelector(".track-more");
    const hearts = () => list.querySelectorAll(".row-title").map((n) => !!n.querySelector(".track-heart"));
    const third = "Lib/Menu/03.flac";
    check("the songs in the search's order, each a link to its album", list.children.length === 4 && same(links().map((a) => [a.querySelector(".row-title").textContent.slice(0, 6), a.attrs.href]),
      [1, 2, 3, 4].map((n) => [`Song ${n}`, `/album/${hex(n)}`])), links().map((a) => a.attrs.href));
    check("one the catalog has no row for is drawn as before, its heart too, with no menu", list.children[1] === links()[1] && !more(1) && same(hearts(), [false, true, false, false]), hearts());
    check("each other one has its menu's button beside the link, never inside it, a character named for the song", [0, 2, 3].every((i) => more(i)?.tagName === "BUTTON" &&
      !more(i).closest("a") && more(i).parentNode === links()[i].parentNode && more(i).textContent === "⋯" && more(i).attrs["aria-label"] === `More for Song ${i + 1}`), list.querySelectorAll(".track-more").length);
    check("no button has a listener, and the list has one", [0, 2, 3].every((i) => heard(more(i)) === 0) && heard(list) === 1, heard(list));
    await open(more(2));
    check("a press of it opens the song's menu and not its album", menu().open && location.pathname === "/search" && !log.some((e) => e.path.startsWith("/api/player/albums/")) &&
      menu().querySelector(".song-menu-title").textContent === "Song 3" && menu().querySelector(".song-menu-by").textContent === "Singer 3", [location.pathname, menu().textContent]);
    check("with a list's own entries", same(itemWords(), [queue, "Add to playlist…", "Add to favorites", "Download"]) && itemOf("Download").attrs.href === "/api/player/download?path=Lib%2FMenu%2F03.flac", itemWords());
    await pressItem(queue);
    const queued = output === "bridge" ? sentTo(APPEND).flatMap((b) => b.tracks) : (await import(new URL("audio.js", dirURL))).snapshot().queue.map((t) => t.path);
    check("the queue takes that song", same(queued, [third]) && said() === `Added to ${queue.slice(7)}.` && doc.activeElement === more(2), [queued, said()]);
    await open(more(2));
    await pressItem("Add to playlist…");
    await pressItem(LIST);
    check("a playlist takes that song", same(sentTo(TO_LIST), [{ tracks: [third] }]) && said() === "Added to Late Night.", sentTo(TO_LIST));
    await open(more(2));
    await pressItem("Add to favorites");
    check("a heart is that song's, and on its row at once", same(sentTo(HEARTS), [{ track: third, favorite: true }]) && same(hearts(), [false, true, true, false]), [sentTo(HEARTS), hearts()]);
    await open(more(2));
    await pressItem("Remove from favorites");
    check("and off it again, with no new search", same(hearts(), [false, true, false, false]) && sentTo(HEARTS).at(-1).favorite === false && log.filter((e) => e.path === "/api/player/search").length === 1, hearts());
    await open(more(3));
    check("a song this output can't play has its queue disabled, and says why", itemOf(queue).disabled && menu().querySelector("#song-menu-why")?.textContent === why, menu().textContent);
    await escapes();
    await navigate(links()[2]);
    check("the row is a link to its album still", location.pathname === `/album/${hex(3)}`, location.pathname);
  };
}

S["TestAnAddToAQueueSaysWhatWentIn/ThisBrowser"] = async () => {
  await songsAt([song(1), dsdSong(2), song(3)]);
  await openSong(0);
  await pressItem("Add to this browser's queue");
  check("a song", said() === "Added to this browser's queue." && !menu().open, said());
  await navigate(button("Add to queue"));
  check("an album, with how many went in: the queue takes the one it skips too", said() === "3 songs added to this browser's queue.", said());
  for (const [list, id] of [["playlists", "p0"], ["mixes", "m0"]]) {
    lib.tracks.set(id, [1, 2, 3].map((n) => song(n, { path: `Lib/${id}/${n}.flac` })));
    await navigate(doc.getElementById("player-sections").querySelectorAll("a").find((a) => a.dataset.section === list));
    await navigate(tile(0));
    await advance(6000);
    const quiet = said() === "";
    await navigate(button("Add to queue"));
    check(`one of the ${list}, from its head`, quiet && location.pathname.endsWith(`/${id}`) && said() === "3 songs added to this browser's queue.", [quiet, location.pathname, said()]);
  }
  check("nothing was sent to the bridge", log.every((e) => e.method === "GET"));
};

S["TestAnAddToAQueueSaysWhatWentIn/TheBridge"] = async () => {
  await songsAt([song(1), song(2), song(3)], "bridge");
  const record = (op, o) => ({ tab: op.tab, seq: op.seq, kind: "append", status: "done", effect: "some", sent: 1, of: 1, last: "ok", release: "none", ...o });
  const answers = (o, status) => posts.set(APPEND, (e) => ({ status, body: { record: record(e.body.op, o), player: JSON.stringify(bridgeNow.now) } }));
  const notice = () => npBar().querySelector(".np-notice")?.textContent || "";
  answers({});
  const release = hold(APPEND);
  await openSong(1);
  await pressItem("Add to the bridge's queue");
  check("nothing is said while the bridge has not answered", said() === "" && menu().open && itemOf("Add to the bridge's queue").disabled, said());
  release();
  await settle();
  check("a song, once its record is done", said() === "Added to the bridge's queue." && !menu().open && same(sentTo(APPEND).map((b) => b.tracks), [["Lib/Menu/02.flac"]]), [said(), sentTo(APPEND)]);
  answers({ sent: 3, of: 3 });
  await navigate(button("Add to queue"));
  check("an album, with the record's number", said() === "3 songs added to the bridge's queue.", said());
  // What went in in part, or not at all, is the bar's to say, as before.
  for (const [what, o, words] of [
    ["tracks left out", { of: 2, leftOut: [{ path: "R/01 X.flac", word: "routed" }] }, "1 of 1 tracks are left out"],
    ["a refusal", { status: "refused", error: "stale", effect: "none", sent: 0, last: "conflict" }, "The player changed since this page last read it"],
    ["an add another controller broke off", { status: "changed", sent: 1, of: 3, entries: [21] }, "it holds 1 of the 3 tracks"],
  ]) {
    await advance(6000);
    answers(o);
    await openSong(0);
    await pressItem("Add to the bridge's queue");
    check(`${what}: no success is said, and the bar says what it says`, said() === "" && notice().includes(words) && !menu().open, [said(), notice()]);
  }
  // No answer, or one that says the add still runs: nothing until its record is read back.
  for (const [what, lose] of [["no answer", () => posts.set(APPEND, noAnswer)], ["an answer that it runs", () => answers({ status: "running", effect: "none", sent: 0 }, 202)]]) {
    await advance(6000);
    lose();
    gets.delete("/api/output/player/operation");
    await navigate(button("Add to queue"));
    const quiet = said();
    const { op } = sentTo(APPEND).at(-1);
    gets.set("/api/output/player/operation", () => ({ body: { epoch: op.epoch, revision: 9, record: record(op, { sent: 3, of: 3 }) } }));
    bridgeNow.now.revision += 1;
    win.dispatchEvent({ type: "bridge:player", detail: { data: JSON.stringify({ ...bridgeNow.now, operations: [record(op, { sent: 3, of: 3 })] }), serial: 1 } });
    await settle();
    check(`${what}: said once the record says so, not before`, quiet === "" && said() === "3 songs added to the bridge's queue.", [quiet, said()]);
  }
};

S.TestASongGoesToTheQueueTheMenuNamed = async () => {
  await songsAt([song(1), song(2)], "bridge");
  await openSong(0);
  // The output moves under the open menu, whose page is drawn again.
  const release = switchLands();
  const { currentOutput } = await import(new URL("output.js", dirURL));
  void currentOutput().pick("browser");
  release();
  await settle();
  const [there, here] = ["Add to the bridge's queue", "Add to this browser's queue"];
  check("this browser is the output now, under a menu that still names the bridge's queue", npBar().dataset.output === "browser" && menu().open && !!itemOf(there), [npBar().dataset.output, itemWords()]);
  await pressItem(there);
  check("a press of it adds to neither, and names the queue it is now", menu().open && !!itemOf(here) && sentTo(APPEND).length === 0 && said() === "", [itemWords(), sentTo(APPEND), said()]);
  await pressItem(here);
  check("which the next press adds to", !menu().open && said() === "Added to this browser's queue." && sentTo(APPEND).length === 0, said());
};

S.TestTheMenuStandsBesideItsButtonInsideTheWindow = async () => {
  await songsAt([song(1)]);
  const more = songRow(0).querySelector(".track-more");
  menu().box = boxAt(0, 0, 320, 300);
  // The window is 800px high.
  for (const [where, width, left, top, want] of [
    ["at the end of a wide row", 1200, 1100, 300, ["776px", "300px"]],
    ["low in the window", 1200, 1100, 700, ["776px", "492px"]],
    ["near its left edge", 1200, 20, 300, ["68px", "300px"]],
    ["in a window with no room on either side", 700, 330, 300, ["372px", "300px"]],
  ]) {
    win.innerWidth = width;
    more.box = boxAt(left, top, 44, 44);
    await open(more);
    check(`${where}: beside its button, 8px inside the window at the least`, same(spot(), want), spot());
    await escapes();
  }
  win.innerWidth = 1200;
  more.box = boxAt(1100, 700, 44, 44);
  await open(more);
  menu().box = menuOf(320, 700);
  await pressItem("Add to playlist…");
  check("a page of it that is taller moves it up", same(spot(), ["776px", "92px"]), spot());
  layout.innerHeight = 600;
  win.dispatchEvent({ type: "resize" });
  check("and so does a window that shrinks, never past its top", same(spot(), ["776px", "8px"]), spot());
};

S.TestADemoBridgesMenuSavesNothing = async () => {
  pageSeed = { demo: true };
  await songsAt([song(1, { favorite: true })]);
  await openSong(0);
  check("a song's menu offers its queue and its download alone", same(itemWords(), ["Add to this browser's queue", "Download"]), itemWords());
  const head = playerView().querySelector(".detail-actions").querySelectorAll("button").map((b) => b.textContent);
  check("an album's head has neither a heart nor a button for playlists", same(head, ["Play", "Shuffle", "Add to queue"]), head);
};

S.TestTheMenusPlaylistsAreFoundByName = async () => {
  await songsAt([song(1)]);
  const names = ["Été", "Late Night", ...Array.from({ length: 8 }, (_, i) => `List ${i}`)];
  const answers = () => ({ body: { playlists: names.map((name, i) => ({ id: `n${i}`, name, count: 1 })) } });
  gets.set(NAMES, answers);
  const lists = () => itemWords().slice(2).map((w) => w.replace(" · 1 song", ""));
  await openSong(0);
  const release = hold(NAMES);
  await pressItem("Add to playlist…");
  check("while they are read it says so, New playlist… there to press", menu().textContent.includes("Loading…") && doc.activeElement === itemOf("New playlist…"), menu().textContent);
  release();
  await settle();
  check("ten have no field", same(lists(), names) && !menu().querySelector("input"), lists());
  names.push("Zebra");
  await pressItem("Back");
  check("Back leads to the song's own page", menu().textContent.startsWith("Song 1") && !!itemOf("Download"), menu().textContent);
  await pressItem("Add to playlist…");
  const filter = menu().querySelector("input");
  check("eleven have one, named", same(lists(), names) && filter?.attrs["aria-label"] === "Filter playlists", [lists(), filter?.attrs]);
  filter.focus();
  for (const [words, want] of [["ete", ["Été"]], ["NIGHT", ["Late Night"]], ["list", names.slice(2, 10)], ["none of them", []], ["", names]]) {
    filter.value = words;
    filter.fire("input");
    check(`“${words}” finds ${want.length}, the field kept`, same(lists(), want) && doc.activeElement === filter, lists());
  }
  menu().escape();
  gets.set(NAMES, () => ({ body: { playlists: [] } }));
  await openSong(0);
  await pressItem("Add to playlist…");
  check("with none yet no line is drawn over nothing", same(itemWords(), ["Back", "New playlist…"]) && !menu().querySelector(".song-menu-names") && doc.activeElement === itemOf("New playlist…"), menu().textContent);
  menu().escape();
  gets.set(NAMES, refuses(500, "internal", "internal error"));
  await openSong(0);
  await pressItem("Add to playlist…");
  check("names that can't be read say so, and a new playlist can still be made", menu().textContent.includes("The playlists couldn't be read.") && !!itemOf("New playlist…") && !menu().querySelector("input"), menu().textContent);
};

S.TestTheMessageStandsForSixSecondsAnErrorUntilDismissed = async () => {
  await songsAt([song(1), song(2)]);
  posts.set(HEARTS, saves);
  const words = doc.querySelector(".player-say-words");
  check("the line is there before its first words, a status outside what a view draws", words.attrs.role === "status" && words.textContent === "" && !doc.querySelector("main").contains(words), words.attrs);
  const press = async (i, item) => { await openSong(i); await pressItem(item); };
  await press(0, "Add to favorites");
  await advance(5999);
  const stood = said();
  await advance(1);
  check("a message stands for six seconds", stood === "Added to your favorites." && said() === "", [stood, said()]);
  await press(0, "Remove from favorites");
  await advance(4000);
  await press(1, "Add to favorites");
  await advance(4000);
  check("a new one takes its place, for six seconds of its own", said() === "Added to your favorites.", said());
  posts.set(HEARTS, noAnswer);
  await press(0, "Add to favorites");
  await advance(60000);
  check("an error stands until it is dismissed", said().startsWith("It isn't known") && !dismissal().hidden && dismissal().textContent === "Dismiss", [said(), dismissal().hidden]);
  dismissal().focus();
  await open(dismissal());
  check("which empties the line and leaves the focus on the page's heading", said() === "" && dismissal().hidden && headingFocused(), [said(), focusOf()]);
  posts.set(HEARTS, noAnswer);
  await press(0, "Add to favorites");
  posts.set(HEARTS, saves);
  await press(0, "Add to favorites");
  check("a message after an error has no Dismiss, and goes by itself", said() === "Added to your favorites." && dismissal().hidden, [said(), dismissal().hidden]);
  await advance(6000);
  check("so nothing stands, and the page's own live region never said it", said() === "" && !doc.getElementById("player-live").textContent.includes("favorites"), doc.getElementById("player-live").textContent);
};

const name = scenarioName;
if (!S[name]) {
  R.fail.push({ name: "scenario", detail: `no scenario ${name}` });
} else {
  try {
    await S[name]();
  } catch (e) {
    R.fail.push({ name: "threw", detail: String((e && e.stack) || e) });
  }
}
console.log(JSON.stringify(R));
process.exit(0);
