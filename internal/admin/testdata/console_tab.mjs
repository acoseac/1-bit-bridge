// A browser's tab for the console's classic scripts, as far as they need one (backlog
// B2023): a document made from the HTML that the bridge serves, events that travel through
// it, the focus and what takes it away, a clock that moves when a test moves it, and a
// network that the test answers. app.js and the scripts beside it run whole, in the order in
// which the document names them. A selector or an entity that is not known here throws, and
// whatever throws in the page is kept in faults, so nothing passes for want of it.

import vm from "node:vm";

export const faults = [];
const fault = (what) => { faults.push(String(what?.stack || what)); };
process.on("unhandledRejection", fault);

// ---- HTML ----

const VOID = new Set("area base br col embed hr img input link meta source track wbr".split(" "));
const NAMED = { amp: "&", lt: "<", gt: ">", quot: '"', mdash: "—", nbsp: "\u00a0", rsquo: "’", ldquo: "“", rdquo: "”" };
const TOKEN = /<!--[\s\S]*?-->|<!doctype[^>]*>|<\/([a-z][^\s>]*)[^>]*>|<([a-z][^\s/>]*)((?:"[^"]*"|'[^']*'|[^"'>])*)>|[^<]+|</gi;
const ATTRIBUTE = /([^\s=/]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'>]+)))?/g;

const decode = (text) => text.replace(/&(?:#(\d+)|#x([0-9a-f]+)|([a-z]+));/gi, (all, dec, hex, name) => {
  if (!name) return String.fromCodePoint(dec ? Number(dec) : parseInt(hex, 16));
  if (!(name in NAMED)) throw new Error(`the entity ${all} is not known here`);
  return NAMED[name];
});

// parse reads HTML whose elements are closed as they were opened, which is how the
// console's templates write it. The tests compare what it makes of a page with what
// golang.org/x/net/html does.
function parse(tab, source) {
  const text = source.replace(/\r\n?/g, "\n"); // a checkout on Windows ends the lines of a page so
  const top = [];
  const open = [];
  const put = (node) => (open.length ? open.at(-1).put([node]) : top.push(node));
  TOKEN.lastIndex = 0;
  for (let m; (m = TOKEN.exec(text));) {
    const [all, closes, opens, attributes] = m;
    if (closes) {
      const at = open.findLastIndex((el) => el.localName === closes.toLowerCase());
      if (at >= 0) open.length = at;
    } else if (opens) {
      const el = new Tag(tab, opens.toLowerCase());
      for (const [, name, a, b, c] of attributes.matchAll(ATTRIBUTE)) el.attrs.set(name.toLowerCase(), decode(a ?? b ?? c ?? ""));
      el.born();
      put(el);
      if (["script", "style"].includes(el.localName)) {
        const end = text.toLowerCase().indexOf(`</${el.localName}`, TOKEN.lastIndex);
        el.put([new Words(tab, text.slice(TOKEN.lastIndex, end))]);
        TOKEN.lastIndex = text.indexOf(">", end) + 1;
      } else if (!VOID.has(el.localName) && !attributes.endsWith("/")) {
        open.push(el);
      }
    } else if (!all.startsWith("<!")) {
      put(new Words(tab, decode(all)));
    }
  }
  return top;
}

// tree writes nodes down so that two parsers can be compared: no white space between
// elements, and the attributes by their names.
export function tree(node) {
  if (node instanceof Words) return node.data.trim() ? JSON.stringify(node.data) : "";
  const attrs = [...node.attrs].sort(([a], [b]) => (a < b ? -1 : 1)).map(([k, v]) => ` ${k}=${JSON.stringify(v)}`).join("");
  return `<${node.localName}${attrs}>${node.childNodes.map(tree).join("")}</>`;
}

// ---- events ----

class Ev {
  constructor(type, how = {}) {
    Object.assign(this, { bubbles: false, cancelable: true, detail: 0, button: 0, key: "", repeat: false, isComposing: false,
      metaKey: false, ctrlKey: false, shiftKey: false, altKey: false }, how, { type, defaultPrevented: false, ends: 0 });
  }
  preventDefault() { this.defaultPrevented ||= this.cancelable; }
  stopPropagation() { this.ends ||= 1; }
  stopImmediatePropagation() { this.ends = 2; }
}

class Place {
  ears = [];
  addEventListener(type, act, how) {
    const { capture = false, once = false, signal } = typeof how === "object" && how ? how : { capture: Boolean(how) };
    if (signal?.aborted || this.ears.some((e) => e.type === type && e.act === act && e.capture === capture)) return;
    this.ears.push({ type, act, capture, once, signal });
  }
  removeEventListener(type, act, how) {
    const capture = Boolean(typeof how === "object" && how ? how.capture : how);
    this.ears = this.ears.filter((e) => !(e.type === type && e.act === act && e.capture === capture));
  }
  // listening is what listens here now: a listener is gone once its signal has ended.
  listening() {
    this.ears = this.ears.filter((e) => !e.signal?.aborted);
    return this.ears;
  }
  hear(ev, capture) {
    for (const ear of [...this.listening()]) {
      if (ear.type !== ev.type || ear.capture !== capture || ear.signal?.aborted || ev.ends === 2) continue;
      if (ear.once) this.ears = this.ears.filter((e) => e !== ear);
      ev.currentTarget = this;
      try { ear.act.call(this, ev); } catch (err) { fault(err); }
    }
  }
  // dispatchEvent sends ev down to this place and, if it bubbles, up again.
  dispatchEvent(ev) {
    ev.target = this;
    const way = [this];
    while (way.at(-1).parentNode) way.push(way.at(-1).parentNode);
    if (way.at(-1) instanceof Doc) way.push(way.at(-1).tab.place);
    for (const at of [...way].reverse()) if (!ev.ends) at.hear(ev, true);
    for (const at of ev.bubbles ? way : [this]) if (!ev.ends) at.hear(ev, false);
    return !ev.defaultPrevented;
  }
}

// ---- nodes ----

class Item extends Place {
  parentNode = null;
  constructor(tab) { super(); this.tab = tab; }
  get ownerDocument() { return this.tab.document; }
  get parentElement() { return this.parentNode instanceof Doc ? null : this.parentNode; }
  get isConnected() {
    let at = this;
    while (at.parentNode) at = at.parentNode;
    return at === this.tab.document;
  }
  remove() {
    const from = this.parentNode;
    if (!from) return;
    from.childNodes.splice(from.childNodes.indexOf(this), 1);
    this.parentNode = null;
    // What is taken out takes the focus with it, and no event says so.
    for (let at = this.tab.focused; at; at = at.parentNode) if (at === this) this.tab.focused = null;
  }
  before(...nodes) { this.parentNode.put(nodes, this); }
  replaceWith(...nodes) { this.before(...nodes); this.remove(); }
}

class Words extends Item {
  constructor(tab, data) { super(tab); this.data = data; }
  get textContent() { return this.data; }
}

const CONTROLS = ["button", "input", "select", "textarea"];
const kebab = (name) => "data-" + name.replace(/[A-Z]/g, (c) => "-" + c.toLowerCase());

class Tag extends Item {
  childNodes = [];
  attrs = new Map();
  constructor(tab, name) { super(tab); this.localName = name; }

  // born gives a control the state that its attributes say it begins with.
  born() {
    if (!CONTROLS.includes(this.localName)) return;
    this.checked = this.attrs.has("checked");
    if (this.localName === "input" && !["checkbox", "radio"].includes(this.type)) this.typed = this.attrs.get("value") ?? "";
  }

  put(nodes, ahead = null) {
    for (let node of nodes) {
      if (!(node instanceof Item)) node = new Words(this.tab, String(node));
      node.remove();
      this.childNodes.splice(ahead ? this.childNodes.indexOf(ahead) : this.childNodes.length, 0, node);
      node.parentNode = this;
    }
  }
  append(...nodes) { this.put(nodes); }
  prepend(...nodes) { this.put(nodes, this.childNodes[0]); }
  appendChild(node) { this.put([node]); return node; }
  insertBefore(node, ahead) { this.put([node], ahead); return node; }
  replaceChildren(...nodes) {
    for (const node of [...this.childNodes]) node.remove();
    this.put(nodes);
  }
  get children() { return this.childNodes.filter((n) => n instanceof Tag); }
  get firstElementChild() { return this.children[0] ?? null; }
  get lastElementChild() { return this.children.at(-1) ?? null; }
  contains(node) {
    let at = node;
    while (at && at !== this) at = at.parentNode;
    return Boolean(at);
  }

  get textContent() { return this.childNodes.map((n) => n.textContent).join(""); }
  set textContent(text) { this.replaceChildren(...(text === "" || text == null ? [] : [String(text)])); }
  set innerHTML(html) { this.replaceChildren(...parse(this.tab, String(html))); }

  get attributes() { return [...this.attrs].map(([name, value]) => ({ name, value })); }
  getAttribute(name) { return this.attrs.get(name) ?? null; }
  hasAttribute(name) { return this.attrs.has(name); }
  removeAttribute(name) { this.set(name, null); }
  setAttribute(name, value) { this.set(name, String(value)); }
  set(name, value) {
    const was = this.attrs.has(name);
    if (value === null) this.attrs.delete(name);
    else this.attrs.set(name, value);
    // A control that is disabled loses the focus at once, as app.js's setDisabled says
    // of Chrome; what is hidden loses it at the next rendering (Tab.render).
    if (name === "disabled" && value !== null && this.tab.focused === this) this.tab.focused = null;
    if (name === "open" && this.localName === "details" && was !== (value !== null)) {
      this.toggles ??= setImmediate(() => { this.toggles = null; this.dispatchEvent(new Ev("toggle")); });
    }
  }

  get id() { return this.attrs.get("id") ?? ""; }
  set id(value) { this.set("id", value); }
  get className() { return this.attrs.get("class") ?? ""; }
  set className(value) { this.set("class", value); }
  get classList() {
    const all = () => this.className.split(/\s+/).filter(Boolean);
    const list = {
      contains: (c) => all().includes(c),
      toggle: (c, on = !all().includes(c)) => { this.className = [...all().filter((x) => x !== c), ...(on ? [c] : [])].join(" "); return on; },
      add: (...cs) => cs.forEach((c) => list.toggle(c, true)),
      remove: (...cs) => cs.forEach((c) => list.toggle(c, false)),
    };
    return list;
  }
  get dataset() {
    return new Proxy(this, {
      get: (el, name) => el.attrs.get(kebab(name)),
      set: (el, name, value) => { el.set(kebab(name), String(value)); return true; },
      has: (el, name) => el.attrs.has(kebab(name)),
      deleteProperty: (el, name) => { el.set(kebab(name), null); return true; },
    });
  }
  get style() { return (this.styles ??= { setProperty() {}, removeProperty() {} }); }

  get type() {
    const none = { input: "text", button: "submit" }[this.localName] ?? "";
    return this.attrs.get("type") ?? none;
  }
  set type(value) { this.set("type", value); }
  get value() {
    if (this.localName === "progress") return Number(this.attrs.get("value") ?? 0);
    if (["checkbox", "radio"].includes(this.type)) return this.attrs.get("value") ?? "on";
    return this.typed ?? this.attrs.get("value") ?? "";
  }
  set value(value) {
    if (this.typed !== undefined) this.typed = String(value);
    else this.set("value", String(value));
  }
  get href() { return this.attrs.has("href") ? new URL(this.attrs.get("href"), this.tab.location.href).href : ""; }
  set href(value) { this.set("href", value); }
  get tabIndex() { return Number(this.attrs.get("tabindex") ?? (takesFocus(this) ? 0 : -1)); }
  set tabIndex(value) { this.set("tabindex", String(value)); }

  querySelectorAll(selector) {
    const wanted = read(selector);
    const found = [];
    const walk = (at) => at.children.forEach((el) => {
      if (wanted.some((one) => fits(el, one, this))) found.push(el);
      walk(el);
    });
    walk(this);
    return found;
  }
  querySelector(selector) { return this.querySelectorAll(selector)[0] ?? null; }
  matches(selector) { return read(selector).some((one) => fits(this, one)); }
  closest(selector) {
    let at = this;
    while (at && !at.matches(selector)) at = at.parentElement;
    return at;
  }

  focus() {
    const { tab } = this;
    if (tab.focused === this || !takesFocus(this)) return;
    const from = tab.focused;
    tab.focused = null;
    from?.dispatchEvent(new Ev("blur"));
    from?.dispatchEvent(new Ev("focusout", { bubbles: true }));
    tab.focused = this;
    this.dispatchEvent(new Ev("focus"));
    this.dispatchEvent(new Ev("focusin", { bubbles: true }));
  }

  // scrollIntoView has the window stand at this element, if there is anything of it to see.
  scrollIntoView() { if (rendered(this)) this.tab.stands = this.id || this.localName; }

  // click is a click and what the browser does for one that nobody prevents.
  click(how = {}) {
    if (CONTROLS.includes(this.localName) && this.disabled) return;
    const ticks = this.localName === "input" && ["checkbox", "radio"].includes(this.type);
    const before = this.checked;
    const others = ticks && this.type === "radio"
      ? this.tab.document.querySelectorAll("input").filter((i) => i.type === "radio" && i !== this && i.checked && i.attrs.get("name") === this.attrs.get("name")) : [];
    if (ticks) {
      this.checked = this.type === "radio" || !before;
      others.forEach((i) => { i.checked = false; });
    }
    const ev = new Ev("click", { bubbles: true, ...how });
    this.dispatchEvent(ev);
    if (ev.defaultPrevented) {
      if (ticks) this.checked = before;
      if (ticks) others.forEach((i) => { i.checked = true; });
      return;
    }
    let at = this;
    while (at && !["a", "label", "summary", ...CONTROLS].includes(at.localName)) at = at.parentElement;
    if (ticks && this.checked !== before && this.isConnected) {
      this.dispatchEvent(new Ev("input", { bubbles: true }));
      this.dispatchEvent(new Ev("change", { bubbles: true }));
    } else if (at?.localName === "button" && at.type === "submit" && !at.disabled) {
      const form = at.closest("form");
      if (form?.dispatchEvent(new Ev("submit", { bubbles: true, submitter: at }))) fault("a form was sent by the browser itself");
    } else if (at?.localName === "summary" && at.parentElement.localName === "details") {
      at.parentElement.open = !at.parentElement.open;
    } else if (at?.localName === "label") {
      at.querySelectorAll(CONTROLS.join(","))[0]?.click();
    } else if (at?.localName === "a" && at.attrs.has("href")) {
      this.tab.location.assign(at.href);
    }
  }
}

for (const name of ["hidden", "disabled", "open"]) {
  Object.defineProperty(Tag.prototype, name, {
    get() { return this.attrs.has(name); },
    set(on) { this.set(name, on ? "" : null); },
  });
}
for (const name of ["name", "src", "title", "target", "rel", "placeholder", "alt", "dir"]) {
  Object.defineProperty(Tag.prototype, name, {
    get() { return this.attrs.get(name) ?? ""; },
    set(value) { this.set(name, String(value)); },
  });
}

class Doc extends Tag {
  title = "";
  hidden_ = false;
  constructor(tab) { super(tab, "#document"); }
  get hidden() { return this.hidden_; }
  get visibilityState() { return this.hidden_ ? "hidden" : "visible"; }
  get documentElement() { return this.children[0]; }
  get head() { return this.querySelector("head"); }
  get body() { return this.querySelector("body"); }
  get activeElement() { return this.tab.focused ?? this.body; }
  getElementById(id) { return this.querySelectorAll("[id]").find((el) => el.id === id) ?? null; }
  createElement(name) {
    const el = new Tag(this.tab, name.toLowerCase());
    el.born();
    return el;
  }
  createElementNS(_, name) { return new Tag(this.tab, name); }
  createTextNode(text) { return new Words(this.tab, text); }
}

// ---- selectors ----

const COMPOUND = /^([a-z][\w-]*)?((?:#[\w-]+|\.[\w-]+|\[[\w-]+(?:=(?:"[^"]*"|[\w-]+))?\]|:not\(\[[\w-]+\]\)|:checked|:scope)*)$/i;
const known = new Map();

// read takes a list of selectors apart: tags, ids, classes, attributes, :not([x]),
// :checked and :scope, one below another or a child of it.
function read(selector) {
  if (known.has(selector)) return known.get(selector);
  const list = selector.split(",").map((one) => one.trim().replace(/\s*>\s*/g, " >").split(/\s+/).map((step) => {
    const m = COMPOUND.exec(step.replace(/^>/, ""));
    if (!m || !step) throw new Error(`the selector ${selector} is not known here`);
    return { child: step.startsWith(">"), tag: m[1]?.toLowerCase(), parts: m[2].match(/#[\w-]+|\.[\w-]+|\[[^\]]+\]|:not\(\[[^\]]+\]\)|:checked|:scope/g) ?? [] };
  }));
  known.set(selector, list);
  return list;
}

function fits(el, steps, scope = null, at = steps.length - 1) {
  if (!(el instanceof Tag) || el instanceof Doc) return false;
  const { child, tag, parts } = steps[at];
  const has = (part) => {
    if (part.startsWith("#")) return el.id === part.slice(1);
    if (part.startsWith(".")) return el.classList.contains(part.slice(1));
    if (part === ":checked") return Boolean(el.checked);
    if (part === ":scope") return el === scope;
    if (part.startsWith(":not(")) return !has(part.slice(5, -1));
    const [, name, quoted, value = quoted] = /^\[([\w-]+)(?:=(?:"([^"]*)"|([\w-]+)))?\]$/.exec(part);
    return el.attrs.has(name) && (value === undefined || el.attrs.get(name) === value);
  };
  if ((tag && el.localName !== tag) || !parts.every(has)) return false;
  if (at === 0) return true;
  for (let up = el.parentElement; up; up = child ? null : up.parentElement) if (fits(up, steps, scope, at - 1)) return true;
  return false;
}

// ---- what is seen, and what takes the focus ----

// rendered is false for what is hidden, or folded away, or never drawn at all.
export function rendered(el) {
  for (let at = el; at && !(at instanceof Doc); at = at.parentNode) {
    if (at.hidden || ["head", "script", "style", "template"].includes(at.localName)) return false;
    const box = at.parentNode;
    if (box?.localName === "details" && !box.open && at !== box.children.find((c) => c.localName === "summary")) return false;
  }
  return el.isConnected;
}

function takesFocus(el) {
  if (!rendered(el)) return false;
  if (CONTROLS.includes(el.localName)) return !el.disabled;
  return el.attrs.has("tabindex") || el.localName === "summary" || (el.localName === "a" && el.attrs.has("href"));
}

const INLINE = ["a", "bdi", "span", "em", "strong", "code", "b"];

// seen writes down what somebody sees of el, a line for each block (app.css makes one of a
// .hint too): [a button], [a held button|held], a tick or a round mark, and a box that is
// closed by its own line alone. What only a screen reader gets is left out.
export function seen(el) {
  const lines = [""];
  const walk = (at) => {
    if (at instanceof Words) { lines[lines.length - 1] += at.data.replace(/\s+/g, " "); return; }
    if (!rendered(at) || at.classList.contains("sr-only")) return;
    const mark = at.localName === "input" && { checkbox: "☐☑", radio: "○◉" }[at.type];
    const block = (!INLINE.includes(at.localName) || at.classList.contains("hint")) && !mark;
    if (block) lines.push("");
    if (at.localName === "button") lines.push(`[${at.textContent}${at.disabled ? "|held" : ""}]`);
    else if (mark) lines[lines.length - 1] += mark[Number(at.checked)] + " ";
    else if (at.localName === "input") lines[lines.length - 1] += `<${at.value}>`;
    else if (at.localName === "progress") lines[lines.length - 1] += `bar at ${at.value.toFixed(3)}: ${at.getAttribute("aria-valuetext")}`;
    else at.childNodes.forEach(walk);
    if (block) lines.push("");
  };
  walk(el);
  return lines.map((line) => line.replace(/ +/g, " ").trim()).filter(Boolean).join("\n");
}

// ---- the clock ----

export class Clock {
  timers = new Map();
  last = 0;
  constructor(at) { this.at = at; }
  set(tab, act, ms, every) {
    this.timers.set(++this.last, { tab, act, due: this.at + Math.max(0, Number(ms) || 0), every });
    return this.last;
  }
  // of is how many of a tab's timers run.
  of(tab) { return [...this.timers.values()].filter((t) => t.tab === tab).length; }
  // move lets ms pass. Each timer that falls due runs at its time, and settle after it.
  async move(ms, settle) {
    const until = this.at + ms;
    for (;;) {
      const [id, next] = [...this.timers].filter(([, t]) => t.due <= until).sort(([, a], [, b]) => a.due - b.due)[0] ?? [];
      if (!next) break;
      this.at = Math.max(this.at, next.due);
      if (next.every) next.due = this.at + next.every;
      else this.timers.delete(id);
      try { next.act(); } catch (err) { fault(err); }
      await settle();
    }
    this.at = until;
    await settle();
  }
}

// ---- the tab ----

const ORIGIN = "http://127.0.0.1:7789";

// Tab opens url with html in it and runs its scripts, whose text is in sources by their
// paths. net answers each request (ask below). A module script is not run. Where the tab had a
// page before, session is what it kept for its session there.
export class Tab {
  focused = null;
  spoken = []; // what a screen reader has read aloud of the live regions
  asked = []; // the questions of confirm
  yes = true; // and the answer to them
  left = []; // where the browser itself was sent
  stands = "top"; // where a script had the window go last: an element's id
  sizes = new Set(); // what the page has told the browser to tell it the size of
  streams = [];
  live = new Map();

  constructor({ clock, net, url, html, sources, session }) {
    Object.assign(this, { clock, net, sources, session });
    this.place = new Place(); // the window, as far as events go
    this.entries = [{ href: new URL(url, ORIGIN).href, state: null }];
    this.entry = 0;
    const tab = this;
    this.location = {
      get href() { return tab.entries[tab.entry].href; },
      set href(to) { this.assign(to); },
      assign(to) { tab.left.push(new URL(to, this.href).href.replace(ORIGIN, "")); },
      reload() { tab.left.push("reload"); },
      toString() { return this.href; },
    };
    for (const part of ["pathname", "search", "hash", "origin", "host"]) {
      Object.defineProperty(this.location, part, { get: () => new URL(tab.location.href)[part] });
    }
    this.document = new Doc(this);
    this.document.put(parse(this, html).filter((n) => n instanceof Tag));
    this.run();
  }

  run() {
    const { clock, document, place, location } = this;
    const tab = this;
    const storage = () => {
      const kept = new Map();
      return { getItem: (k) => kept.get(k) ?? null, setItem: (k, v) => { kept.set(k, String(v)); }, removeItem: (k) => { kept.delete(k); } };
    };
    class PageDate extends Date {
      constructor(...a) { super(...(a.length ? a : [clock.at])); }
      static now() { return clock.at; }
    }
    class EventSource extends Place {
      static CLOSED = 2;
      readyState = 1;
      constructor(url) { super(); this.url = url; tab.streams.push(this); }
      close() { this.readyState = 2; }
    }
    class ResizeObserver {
      constructor(act) { this.act = act; }
      observe(of) { tab.sizes.add(Object.assign(this, { of })); }
      disconnect() { tab.sizes.delete(this); }
    }
    const go = (state, to) => ({ href: new URL(to ?? location.href, location.href).href, state });
    const window = {
      document, location, EventSource, ResizeObserver, AbortController, AbortSignal, URL, URLSearchParams, TextEncoder, TextDecoder,
      Event: Ev, CustomEvent: Ev, EventTarget: Place, Date: PageDate,
      console: { log() {}, info() {}, warn() {}, error: (...a) => fault(a.map((x) => x?.stack || x).join(" ")) },
      addEventListener: (...a) => place.addEventListener(...a),
      removeEventListener: (...a) => place.removeEventListener(...a),
      dispatchEvent: (ev) => place.dispatchEvent(ev),
      setTimeout: (act, ms, ...a) => clock.set(tab, () => act(...a), ms, 0),
      setInterval: (act, ms, ...a) => clock.set(tab, () => act(...a), ms, Math.max(1, ms)),
      clearTimeout: (id) => { clock.timers.delete(id); },
      clearInterval: (id) => { clock.timers.delete(id); },
      requestAnimationFrame: (act) => clock.set(tab, act, 16, 0),
      fetch: (url, how) => tab.ask(url, how),
      confirm: (text) => { tab.asked.push(text); return tab.yes; },
      alert: (text) => fault(`alert: ${text}`),
      matchMedia: () => ({ matches: false, addEventListener() {}, removeEventListener() {} }),
      scrollTo({ top }) { tab.stands = top === 0 ? "top" : top; },
      sessionStorage: this.session ?? storage(),
      localStorage: storage(),
      history: {
        get state() { return tab.entries[tab.entry].state; },
        pushState(state, _, to) { tab.entries.splice(tab.entry + 1, Infinity, go(state, to)); tab.entry++; },
        replaceState(state, _, to) { tab.entries[tab.entry] = go(state, to); },
      },
    };
    this.context = vm.createContext(window);
    window.window = vm.runInContext("globalThis", this.context);
    this.ran = [];
    for (const script of document.querySelectorAll("script[src]")) {
      const path = new URL(script.src, location.href).pathname;
      if (script.type === "module" || !(path in this.sources)) continue;
      vm.runInContext(this.sources[path], this.context, { filename: path });
      this.ran.push(path);
    }
    this.render();
    document.dispatchEvent(new Ev("DOMContentLoaded", { bubbles: true }));
  }

  // ask is fetch: a request that net answers, loses by throwing, or keeps waiting. Its
  // signal ends it, as in a browser.
  ask(url, { method = "GET", headers = {}, body, signal } = {}) {
    const to = new URL(url, this.location.href);
    const request = { tab: this, method, path: to.pathname, query: to.searchParams, signal, at: this.clock.at,
      headers: Object.fromEntries(Object.entries(headers).map(([k, v]) => [k.toLowerCase(), v])), text: body ?? "", body: body ? JSON.parse(body) : undefined };
    return new Promise((resolve, reject) => {
      const cut = () => {
        request.end ??= "ended";
        reject(new DOMException("This operation was aborted", "AbortError"));
      };
      if (signal?.aborted) { cut(); return; }
      signal?.addEventListener("abort", cut, { once: true });
      this.net(request).then(({ status, text = "", headers: gives = {}, redirected = false }) => {
        if (this.closed) return;
        request.end ??= status;
        const lower = Object.fromEntries(Object.entries(gives).map(([k, v]) => [k.toLowerCase(), v]));
        resolve({
          ok: status >= 200 && status < 300, status, statusText: `Status ${status}`, redirected,
          headers: { get: (name) => lower[name.toLowerCase()] ?? null },
          text: async () => text,
          json: async () => vm.runInContext("JSON.parse", this.context)(text),
        });
      }, (err) => { request.end ??= "lost"; reject(err); });
    });
  }

  // render is the browser's turn: the focus leaves what is no longer there to be seen, and
  // a live region that was written again is read aloud, with the same words too, where it is
  // not hidden.
  render() {
    if (this.focused && !takesFocus(this.focused)) this.focused = null;
    for (const at of this.document.querySelectorAll("[aria-live]")) {
      const written = at.childNodes[0];
      if (at.textContent && this.live.has(at) && this.live.get(at) !== written && rendered(at)) this.spoken.push(at.textContent);
      this.live.set(at, written);
    }
  }

  // grow has more come into the page above what the window stands at, which pushes that out of it.
  grow() {
    this.stands = "elsewhere";
    for (const one of [...this.sizes]) if (one.of.isConnected) one.act([]);
  }

  // ---- what somebody does ----

  $(selector) {
    const el = typeof selector === "string" ? this.document.querySelector(selector) : selector;
    if (!el) throw new Error(`there is no ${selector} on the page`);
    return el;
  }

  // press is a click of a mouse. It lands on what can be seen alone, moves the focus there
  // as Chrome does, and comes to nothing on a control that is disabled.
  press(selector, how = {}) {
    const el = this.$(selector);
    if (!rendered(el)) throw new Error(`${selector} cannot be pressed: it is not there to be seen`);
    let at = el;
    while (at && !takesFocus(at)) at = at.parentElement;
    if (at) at.focus();
    else this.focused = null;
    el.click({ detail: 1, ...how });
  }

  // key is a key on whatever has the focus. One that an input method takes for a word that
  // is being put together does nothing more than to be heard.
  key(key, how = {}) {
    const at = this.document.activeElement;
    if (!at.dispatchEvent(new Ev("keydown", { bubbles: true, key, ...how })) || key !== "Enter" || how.isComposing) return;
    if (at.localName === "button" || at.localName === "summary" || at.localName === "a") at.click();
    else if (at.localName === "input") at.closest("form")?.querySelectorAll("button").find((b) => b.type === "submit")?.click();
  }

  type(selector, text) {
    const at = this.$(selector);
    if (!takesFocus(at)) throw new Error(`nobody can type into ${selector} now`);
    at.focus();
    at.value = text;
    at.dispatchEvent(new Ev("input", { bubbles: true }));
  }

  // look is somebody going to another window, or coming back.
  look(away) {
    this.document.hidden_ = away;
    this.document.dispatchEvent(new Ev("visibilitychange", { bubbles: true }));
  }

  // back is the browser's button for it.
  back() {
    this.entry--;
    this.place.dispatchEvent(new Ev("popstate", { state: this.entries[this.entry].state }));
  }

  // close ends the tab: nothing of it runs any more.
  close() {
    for (const [id, t] of this.clock.timers) if (t.tab === this) this.clock.timers.delete(id);
    this.closed = true;
  }
}
