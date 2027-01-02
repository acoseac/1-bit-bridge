// The console's page "1-bit Cloud" (backlog B2023): sign in, choose, see what it takes,
// start, follow. layout.html loads this file beside app.js, whose helpers it uses and
// whose dispatchPageInit calls initCloud whenever the page is shown.
//
// Three GETs say how the sign-in, the plan and the copy stand, and ask nobody but this bridge.
// The page shows that, and keeps nothing of its own but what is being chosen. Whether 1-bit
// Cloud still has the permission is asked for once, as the page is opened or shown again
// (stands), and the GETs say what came of it where that takes long. What the page starts adds
// files to a library elsewhere and can't be called back, so the press that starts a copy names
// the plan whose figures are drawn. Names and reasons come from files, from phones and from
// other servers: they are set as text, never as markup.

"use strict";

function initCloud() {
  const root = document.getElementById("cloud");
  if (!root) return; // nothing to offer here, and the page says why
  const signal = pageSignal(); // ends when the page is left, and everything below with it

  const FAST = 2_000; // between two looks at what goes on by itself,
  const SLOW = 15_000; // and at a copy that waits or is paused, or for an answer that takes long
  const READ = 15_000; // the longest wait for a read,
  const PRESS = 60_000; // and for the answer to a press
  const RIPE = 600; // a plan that has just come up can't be started for so long
  const STILL = 180_000; // nothing moved for so long: the page says since when
  const SEEK = 120_000; // a plan whose press got no answer is looked for so long
  const FEW = 5; // so many of the chosen names are shown at once

  const PARTS = ["account", "copy", "choice", "plan"];
  const OVER = ["cancelled", "finished", "stopped"];
  const GOES = ["running", "waiting"];
  const MOVES = [...GOES, "pausing", "paused", "cancelling"];
  const ONE = { sources: "library folder", albums: "album", playlists: "playlist" };
  const OUT = "out"; // why nothing is shown: the console's own session is over

  // What the bridge answered last.
  let now = {}; // sign, plan and copy
  let asOf = null; // when that was
  let newest = 0; // the number of the newest read or press: no older one's answer counts
  let timer = 0;
  let pressing = false; // a press waits for its answer
  let stale = true; // what is drawn may be old, and nothing can be pressed
  let misses = 0; // the reads in a row that failed,
  let why = ""; // and what the last of them failed for
  let shut = ""; // why no part can be shown any more: OUT, or the bridge's words
  let fault = null; // what came of a press that was refused or got no answer
  let awaited = null; // a press for a plan got no answer: which plan was there before, and until when to look
  let owed = true; // the page was opened or shown again, and nothing has come of stands since

  // What is drawn.
  let shown = {}; // the parts
  let green = false; // the plan has only just come up
  let ripening = 0;
  const told = {}; // what was last read aloud of each part
  const built = new Map(); // what each box was last filled for
  const held = new WeakSet(); // the buttons that are held for a reason of their own

  // What is being chosen. The address can name an album or a playlist, whose page led here.
  const address = new URLSearchParams(location.search);
  let wanted = address.get("album") || address.get("playlist") || "";
  let kind = !wanted ? "sources" : address.get("album") ? "albums" : "playlists";
  let choosing = Boolean(wanted); // also where a plan or an old copy stands
  let query = ""; // what the list that is drawn was searched for
  let typing = 0;
  const chosen = { albums: new Map(), playlists: new Map() }; // by id, whatever the list shows
  const items = new WeakMap(); // what each tick stands for

  // ---- words and elements ----

  const el = (id) => root.querySelector("#cloud-" + id);
  const on = (at, type, act, capture = false) => at.addEventListener(type, act, { signal, capture });
  const count = (n, of) => `${(n || 0).toLocaleString()} ${of}${n === 1 ? "" : "s"}`;
  const amount = (some) => `${count(some.count, "file")}, ${formatBytes(some.bytes)}`;
  const words = (some) => [some.message, amount(some)].filter(Boolean).join(" ");
  const date = (at) => new Date(at).toLocaleString();
  const total = (all) => all.reduce((sum, some) => (
    { count: sum.count + (some.count || 0), bytes: sum.bytes + (some.bytes || 0) }), { count: 0, bytes: 0 });

  function make(tag, cls, ...inside) {
    const it = document.createElement(tag);
    if (cls) it.className = cls;
    it.append(...inside);
    return it;
  }

  // name is a name or a reason that came from elsewhere, whose direction stays its own.
  const name = (text) => make("bdi", "", text);

  // say puts words in their place, and hides a place that has none. The same words are not
  // written again, so a repaint takes away neither the focus nor a selection.
  function say(id, text) {
    const at = el(id);
    if (at.textContent !== (text || "")) at.textContent = text || "";
    at.hidden = !text;
  }

  // fill builds what is in a box anew only where it is for something else than last time.
  function fill(id, what, build) {
    const key = JSON.stringify(what);
    if (built.get(id) === key) return;
    built.set(id, key);
    el(id).replaceChildren(...build());
  }

  // said is why a request failed: in the bridge's words, or that it gave none. The browser's
  // own error for a request that was ended has a number for a code.
  function said(err) {
    if (typeof err.code !== "string") return "The bridge doesn't answer.";
    return `The bridge says: ${err.message}${/[.!?]$/.test(err.message) ? "" : "."}`;
  }

  // ---- asking and pressing ----

  // within ends a request that takes too long, or once leave ends.
  async function within(ms, request, leave) {
    const bound = new AbortController();
    const end = () => bound.abort();
    const alarm = setTimeout(end, ms);
    leave?.addEventListener("abort", end, { once: true });
    try {
      return await request(bound.signal);
    } finally {
      clearTimeout(alarm);
      leave?.removeEventListener("abort", end);
    }
  }

  // stated refuses an answer that names no state: it is not this bridge's.
  function stated(answer) {
    if (typeof answer?.state !== "string") throw new Error("the answer names no state");
    return answer;
  }

  // pace is when to ask again: soon where something ends by itself, and not at all where
  // only a press can change something. A sign-in with a reason beside it waits for something
  // that passes by itself, and one that the bridge is checking can turn out to be over.
  function pace() {
    const { sign, plan, copy } = now;
    if (["asking", "waiting", "fetching", "ending"].includes(sign.state)) return FAST;
    if (["signed-out", "unavailable"].includes(sign.state)) return 0;
    if (plan.state === "making" || ["running", "pausing", "cancelling"].includes(copy.state)) return FAST;
    if (awaited && Date.now() < awaited.until) return FAST;
    const rests = sign.state === "signed-in" && !sign.reason && !sign.checking && ["none", ...OVER].includes(copy.state) &&
      ["none", "ready", "cancelled", "stopped"].includes(plan.state);
    return rests ? 0 : SLOW;
  }

  // again has the next look come after ms, and no other one before it; with 0 none comes.
  const again = (ms) => {
    clearTimeout(timer);
    if (ms) timer = setTimeout(look, ms);
  };

  // look reads the three again, but not while nobody sees the page or a press is out. The
  // sign-in comes last: a sign-out takes the plan and the copy with it, so whoever finds
  // them gone finds it gone too.
  async function look() {
    clearTimeout(timer);
    if (pressing || document.hidden) return;
    const mine = ++newest;
    const read = async (what) => stated(await within(READ, (s) => API.get("/api/cloud-copy/" + what, s), signal));
    let all;
    let err;
    try {
      const [plan, copy] = await Promise.all([read("plan"), read("copy")]);
      all = { plan, copy, sign: await read("status") };
    } catch (e) {
      err = e;
    }
    if (mine !== newest || signal.aborted) return;
    if (!err) {
      settle(all);
      return;
    }
    misses++;
    stale = true;
    why = said(err);
    shut = err.status === 401 ? OUT : ["cloud_copy_disabled", "cloud_copy_not_here"].includes(err.code) ? why : "";
    draw();
    again(shut ? 0 : Math.min(SLOW, FAST * misses));
  }

  // settle takes an answer for what is true now.
  function settle(answer) {
    now = { ...now, ...answer };
    asOf = new Date();
    stale = false;
    misses = 0;
    shut = "";
    if (awaited && now.plan.id && now.plan.id !== awaited.before) arrived();
    draw();
    again(pace());
    if (owed) stands();
  }

  // back is for whoever returns to the page: how things stand may be long ago by then.
  function back() {
    owed = !document.hidden;
    look();
  }

  // stands has a bridge that is signed in ask 1-bit Cloud whether the permission still stands:
  // whoever ended it in their account did so without this bridge. Nothing here waits for the
  // answer, and nothing is said of a question that failed, which changes nothing. The bridge
  // answers after ten seconds without knowing, if it has to: then the next looks say what came
  // of it, and those ask nobody else.
  async function stands() {
    owed = false;
    if (now.sign.state !== "signed-in") return;
    try {
      const sign = stated(await within(READ, (s) => API.post("/api/cloud-copy/stands", {}, s), signal));
      if (signal.aborted) return;
      if (sign.state !== "signed-in") {
        owed = pressing; // no look goes out beside a press, so the answer to that brings it up again
        look();
      } else if (sign.checking) {
        now.sign = { ...now.sign, checking: true };
        if (!pressing && !stale) again(pace()); // or else the next look is on its way already
      }
    } catch {
      // The next look says what is wrong, if anything is.
    }
  }

  // arrived ends the choice once the plan that a press was for is there. The address has done
  // its part with it: a reload shows the plan.
  function arrived() {
    awaited = null;
    choosing = false;
    history.replaceState(history.state, "", location.pathname);
  }

  // press sends one request for one press, and nothing else can be pressed until its answer
  // is there. Leaving the page does not end it: the bridge may have taken it. It answers
  // whether the bridge did, on a page that still stands.
  async function press(button, part, path, body) {
    if (pressing || stale) return false;
    newest++;
    clearTimeout(timer);
    pressing = true;
    awaited = null;
    clearFault();
    hold();
    let answer;
    let err;
    try {
      answer = stated(await within(PRESS, (s) => API.post("/api/cloud-copy/" + path, body, s)));
    } catch (e) {
      err = e;
    }
    pressing = false;
    if (signal.aborted) return false;
    if (!err) {
      if (path === "plan") arrived();
      settle({ [part]: answer });
      return true;
    }
    // Refused, or nobody knows: how things stand is read, and nothing is pressed again. The
    // bridge can still be at a press for a plan, so that one is looked for a while longer.
    stale = true;
    let text = "That press got no answer. See how things stand here before you press again.";
    if (typeof err.code === "string") text = `Not done. ${said(err)}`;
    else if (path === "plan") awaited = { before: now.plan.id, until: Date.now() + SEEK };
    if (err.code === "not_found") text += " Load this page again to see what is here now.";
    fault = { text, at: button.closest("section") };
    look();
    return false;
  }

  // clearFault also empties what is read aloud, so that the same words can be read again.
  function clearFault() {
    fault = null;
    say("fault", "");
    el("says").textContent = "";
  }

  // hold keeps every button back while a press waits for its answer and while what is drawn
  // may be old, and those that have a reason of their own.
  function hold() {
    for (const b of root.querySelectorAll("button")) setDisabled(b, pressing || stale || held.has(b));
  }

  // ---- drawing ----

  // draw shows what the three answers say. What did not change is left as it is. A part that
  // goes away hands the focus to the heading of the next, and nothing else here moves it.
  function draw() {
    const { sign, plan, copy } = now;
    const start = el("start");
    const had = root.contains(document.activeElement) ? document.activeElement : root.querySelector("[data-refocus]");
    const inside = sign?.state === "signed-in";
    const over = inside && OVER.includes(copy.state);
    const busy = inside && !over && copy.state !== "none";
    if (inside && (busy || plan.state === "making")) choosing = false;
    const planned = inside && !busy && !choosing && plan.state !== "none" && !(over && plan.id === copy.planId);
    const before = shown;
    shown = shut || !sign ? {} : {
      account: true,
      copy: busy || over,
      choice: inside && !busy && !planned && (choosing || !over),
      plan: planned,
    };
    for (const part of PARTS) el(part).hidden = !shown[part];
    const at = !inside ? "account" : busy ? "copy" : ["choice", "plan", "copy"].find((part) => shown[part]);

    let line = "";
    if (misses) {
      line = asOf ? `${why} This page shows how things stood at ${date(asOf)}, and tries again by itself.`
        : `${why} This page tries again by itself.`;
    }
    if (shut) line = shut === OUT ? "" : shut;
    say("line", line);
    el("signed-out").hidden = shut !== OUT;
    root.classList.toggle("is-old", misses > 0);

    // Read aloud is what has changed since the last drawing, and nothing at the first.
    const aloud = [];
    const away = shut || (misses ? "away" : "");
    if ((told.away || "") !== away) {
      aloud.push(shut === OUT ? el("signed-out").textContent : line || "The bridge answers again.");
    }
    told.away = away;
    if (!shown.plan) start.dataset.plan = ""; // it comes up anew, also with the same plan
    if (sign) {
      const paint = {
        account: () => drawAccount(sign),
        copy: () => drawCopy(copy, over),
        choice: () => ["choice", []],
        plan: () => drawPlan(plan),
      };
      const began = "account" in told;
      for (const part of PARTS) {
        const [state, text] = shown[part] ? paint[part]() : ["", []];
        const key = JSON.stringify(state);
        if (began && told[part] !== key) aloud.push(...text);
        told[part] = key;
      }
    }
    if (shown.choice && !before.choice) pick();

    if (fault && sign && !stale) {
      // It stands until something has changed since, or until the next press.
      const key = JSON.stringify([sign.state, plan.id, plan.state, copy.planId, copy.state]);
      if ((fault.key ??= key) !== key) fault = null;
    }
    say("fault", shut ? "" : fault?.text);
    if (fault && !shut) {
      (fault.at.hidden ? el(at) : fault.at).querySelector(".row-actions").before(el("fault"));
      if (!fault.told) aloud.push(fault.text);
      fault.told = true;
    }
    if (aloud.length) el("says").textContent = aloud.filter(Boolean).join(" ");

    hold();
    if (had && (!had.isConnected || had.closest("[hidden]") || (had === start && held.has(start)))) {
      const next = shut === OUT ? el("signed-out").querySelector("a") : shut ? el("line") : el(at + "-title");
      next.focus();
    }
  }

  // Each of the three that follow draws one part. It answers what tells the part's state
  // from another, and the words to read aloud once that has changed.

  function drawAccount(sign) {
    const code = (sign.state === "waiting" && sign.code) || "";
    const letters = code && `The code, letter by letter: ${[...code].map((c) => (c === "-" ? "dash" : c)).join(", ")}.`;
    const phone = sign.phone || ""; // whose the sign-in is, where it isn't this console's
    say("name", sign.libraryName);
    fill("phone", phone, () => (phone ? ["Set up on ", name(phone), "."] : []));
    el("phone").hidden = !phone;
    say("account-message", sign.message);
    say("code-shown", code);
    say("code-spoken", letters);
    say("account-next", sign.next);
    const until = code && sign.codeExpiresAt && new Date(sign.codeExpiresAt);
    say("code-until", until && `This code runs out ${formatTimeUntil(until)} (${date(until)}).`);

    let word = "Sign out";
    if (sign.state === "signed-out") word = "Sign in";
    else if (code || ["asking", "fetching"].includes(sign.state) || (phone && sign.state === "waiting")) word = "Cancel";
    else if (["ending", "unavailable"].includes(sign.state)) word = ""; // a press would do nothing
    say("sign", word);
    el("sign").classList.toggle("primary", word === "Sign in");
    el("forget").hidden = !sign.mayForget;
    return [[sign.state, sign.reason, code, phone], [phone && `Set up on ${phone}.`, sign.message, letters, sign.next]];
  }

  function drawPlan(plan) {
    const ready = plan.state === "ready";
    const ended = ["cancelled", "stopped"].includes(plan.state);
    const groups = (ready && plan.groups) || [];
    const group = (of) => groups.find((g) => g.group === of) || { count: 0, bytes: 0 };
    const send = group("to-send");
    const there = group("there-not-compared"); // read and compared, and never sent
    const room = plan.room || {};
    const short = room.shortBytes > 0;
    const partial = ready && plan.complete !== true;

    let sum = ready ? "Nothing new to copy." : "";
    if (send.count) {
      const them = send.count === 1 ? "it" : "them";
      let fits = room.message; // the library doesn't say how much room it has
      if (short) fits = `Your library has ${formatBytes(room.shortBytes)} too little room for ${them}.`;
      else if (Number.isFinite(room.availableBytes)) fits = `Your library has room for ${them}.`;
      sum = [`${amount(send)}.`, fits].filter(Boolean).join(" ");
    }
    const compared = there.count && `${count(there.count, "file")} ${there.count === 1
      ? "is there already. It is" : "are there already. They are"} checked against yours, not sent again.`;
    say("plan-partial", partial && plan.message);
    say("plan-sum", sum);
    say("plan-compare", compared);
    say("plan-message", !partial && plan.message);
    say("plan-progress", plan.progress?.message);
    say("plan-next", plan.next);
    drawNames("plan-choice", plan.choice);

    const files = (g) => folded("plan", { plan: plan.id, group: g.group }, g);
    const both = plan.mayNotBothFit;
    fill("plan-notes", [plan.id, plan.notes, both], () => [
      ...(plan.notes || []).map((note) => make("p", "hint", note)),
      ...(both ? [make("div", "hint warn", files(both))] : []),
    ]);
    const stay = groups.filter((g) => g.count > 0 && g !== send && g !== there);
    el("stays").hidden = !stay.length;
    fill("stays-groups", [plan.id, stay], () => {
      el("stays").open = false;
      el("stays-title").textContent = `What isn't copied (${total(stay).count.toLocaleString()})`;
      return stay.map(files);
    });

    // The button belongs to the figures above it: it sends the id that is drawn with them.
    // Where another button stood a moment ago, a press may still be meant for that one.
    const start = el("start");
    const n = send.count || there.count;
    const id = (n && plan.id) || "";
    say("start", id && `${send.count ? "Copy" : "Check"} ${count(n, "file")}`);
    say("start-why", id && short && room.message);
    if (start.dataset.plan !== id) {
      start.dataset.plan = id;
      green = true;
      clearTimeout(ripening);
      ripening = setTimeout(() => {
        green = false;
        draw();
      }, RIPE);
    }
    if (short || green) held.add(start);
    else held.delete(start);
    el("plan-cancel").hidden = ready || ended;
    say("other", ready ? "Choose something else" : ended && "Choose again");
    return [[plan.id, plan.state, plan.reason], [(!ready || partial) && plan.message, sum, compared, plan.next]];
  }

  function drawCopy(copy, over) {
    const outcomes = copy.outcomes || [];
    const left = copy.left || {};
    const received = outcomes.find((o) => o.outcome === "received"); // on its way, which is no end
    const done = total(outcomes.filter((o) => o !== received));
    const all = total([...outcomes, left]);

    const lacks = copy.shortBytes > 0 && `It needs ${formatBytes(copy.shortBytes)} more room.`;
    say("copy-message", copy.message);
    say("copy-short", lacks);
    const moves = MOVES.includes(copy.state);
    const sum = moves && all.count ? `${count(done.count, "file")} done, ${(left.count || 0).toLocaleString()} left. ` +
      `${formatBytes(done.bytes)} of ${formatBytes(all.bytes)}.` : "";
    say("copy-sum", sum);
    const bar = el("bar");
    bar.hidden = !sum;
    bar.value = all.bytes ? done.bytes / all.bytes : done.count / (all.count || 1);
    bar.setAttribute("aria-valuetext", sum);
    say("copy-received", moves && received?.count && words(received));
    say("copy-next", copy.next);

    const moved = GOES.includes(copy.state) && copy.movedAt && new Date(copy.movedAt);
    say("copy-times", [
      copy.startedAt && `Begun ${date(copy.startedAt)}.`,
      over && copy.endedAt && `Ended ${date(copy.endedAt)}.`,
      moved && Date.now() - moved >= STILL && `The last step forward was ${formatTimeAgo(moved)} (${date(moved)}).`,
    ].filter(Boolean).join(" "));
    drawNames("copy-choice", copy.choice);

    fill("copy-ends", over && [copy.planId, copy.startedAt, copy.endedAt, outcomes, left, copy.notPartOfIt], () => {
      if (!over) return [];
      const ends = outcomes.filter((o) => o.count > 0).sort((a, b) => (b.outcome === "copied") - (a.outcome === "copied"));
      return [
        ...ends.map((o) => folded("copy", { plan: copy.planId, outcome: o.outcome }, o)),
        ...[left, copy.notPartOfIt].filter((some) => some?.count > 0).map((some) => make("p", "", words(some))),
      ];
    });

    say("pause", GOES.includes(copy.state) ? "Pause" : ["pausing", "paused"].includes(copy.state) && "Resume");
    el("stop").hidden = over || copy.state === "cancelling";
    el("again").hidden = !over || Boolean(shown.choice || shown.plan);
    return [[copy.planId, copy.startedAt, copy.state, copy.reason], [copy.message, lacks, copy.next]];
  }

  // drawNames says what was chosen, by the names that the answer gives: the first few, and
  // the others once somebody asks for them.
  function drawNames(id, choice) {
    fill(id, choice, () => {
      if (!choice) return [];
      const names = choice.names || [];
      const list = (some) => make("ul", "cloud-names", ...some.map((n) => make("li", "", name(n))));
      const rest = make("details", "", make("summary", "", `and ${(names.length - FEW).toLocaleString()} more`));
      on(rest, "toggle", () => {
        if (rest.open && rest.children.length === 1) rest.append(list(names.slice(FEW)));
      });
      return [
        make("p", "", "What was chosen:"),
        list(names.slice(0, FEW)),
        ...(names.length > FEW ? [rest] : []),
        make("p", "hint", choice.message),
      ];
    });
  }

  // ---- lists that are read part by part ----

  // lister fills list a part at a time: line says how much of it stands there, and more asks
  // for the next part. read(next, signal) answers { items, next, total, of }: the items of
  // one part, where the next one begins if there is one, and how many there are in all, of
  // what. What lister answers is the question itself: ask(true) begins the list anew.
  function lister(list, line, more, read, row) {
    const here = new Set(); // what is drawn: between two parts a scan can move an album
    let turn = 0; // the number of the newest question: no older one's answer is drawn
    let anew = true;
    let next;
    async function ask(first) {
      const mine = ++turn;
      anew ||= first;
      if (anew) line.textContent = "Reading…";
      held.add(more);
      hold();
      let part;
      let err;
      try {
        part = await within(READ, (s) => read(anew ? undefined : next, s), signal);
      } catch (e) {
        err = e;
      }
      if (mine !== turn || signal.aborted) return;
      held.delete(more);
      if (err) {
        line.textContent = err.another || said(err);
        more.textContent = "Try again";
        more.hidden = false;
        look(); // whatever it failed for, this page may be behind
        return;
      }
      if (anew) {
        here.clear();
        list.replaceChildren();
      }
      anew = false;
      next = part.next;
      const rows = part.items.filter((it) => !here.has(it.id ?? it)).map(row);
      for (const it of part.items) here.add(it.id ?? it);
      list.append(...rows);
      line.textContent = here.size ? count(here.size, part.of) : "Nothing found.";
      if (next) line.textContent = `${here.size.toLocaleString()} of ${count(part.total, part.of)}`;
      const had = document.activeElement === more || more.dataset.refocus;
      more.textContent = "Show more";
      more.hidden = !next;
      hold();
      const at = rows[0] || list.lastElementChild;
      if (had && !next) (at?.querySelector("input") || at)?.focus();
    }
    on(more, "click", () => ask(false));
    return ask;
  }

  // folded is a closed list of files. Nothing of it is read before somebody opens it. Each
  // request names the plan whose figures are drawn, and a list of another is thrown away.
  function folded(route, asked, some) {
    const list = make("ul", "cloud-files");
    const line = make("p", "hint");
    const more = make("button", "btn");
    more.type = "button";
    more.hidden = true;
    const box = make("details", "", make("summary", "", words(some)), list, line, more);
    const ask = lister(list, line, more, async (after, s) => {
      const names = new URLSearchParams(asked);
      if (after) names.set("after", after);
      const part = await API.get(`/api/cloud-copy/${route}/files?${names}`, s);
      if (part.plan !== asked.plan) throw Object.assign(new Error(), { another: "This list is out of date." });
      return { items: part.files, next: part.next, total: some.count, of: "file" };
    }, fileRow);
    let unread = true;
    on(box, "toggle", () => {
      if (!box.open || !unread) return;
      unread = false;
      ask(true);
    });
    return box;
  }

  function fileRow(file) {
    const row = make("li", "", name(file.source ? `${file.source}/${file.path}` : file.path),
      make("span", "hint", [file.at && date(file.at), formatBytes(file.bytes)].filter(Boolean).join(" · ")));
    row.tabIndex = -1;
    if (file.song) row.append(make("span", "hint", "Goes with ", name(file.song)));
    if (file.reason) row.append(make("span", "hint", name(file.reason)));
    if (file.libraryReason) row.append(make("span", "hint", "Your library says: ", name(file.libraryReason)));
    return row;
  }

  // ---- what to copy ----

  const folders = [...el("folders").querySelectorAll("input")];
  const search = el("search");
  const album = (a) => (
    { of: "albums", id: a.id, name: a.title || "Unknown album", facts: [a.albumArtist, a.year, count(a.trackCount, "song")] });
  const playlist = (p) => ({ of: "playlists", id: p.id, name: p.name || p.id, facts: [count(p.count, "song")] });

  function tickRow(it) {
    const box = make("input");
    box.type = "checkbox";
    box.checked = chosen[it.of].has(it.id);
    items.set(box, it);
    const facts = it.facts.filter(Boolean).flatMap((fact) => [" · ", name(fact)]).slice(1);
    return make("label", "cloud-tick", box, make("span", "", name(it.name), make("span", "hint", ...facts)));
  }

  // list reads the albums or the playlists that the search finds, the albums a part at a time.
  const list = lister(el("list"), el("list-line"), el("list-more"), async (from = 0, s) => {
    if (!from) query = search.value;
    const albums = kind === "albums";
    const names = new URLSearchParams(albums ? { q: query, sort: "artist", limit: 60, offset: from } : { q: query });
    const part = await API.get(`/api/player/${kind}?${names}`, s);
    const found = albums ? part.albums : part.collections;
    const next = from + found.length;
    return {
      items: found.map(albums ? album : playlist),
      next: next < part.total ? next : undefined,
      total: part.total,
      of: albums ? ONE.albums : ONE.playlists,
    };
  }, tickRow);

  // showChosen brings the number and every tick in step with what is chosen, and with anew
  // the list of it too.
  function showChosen(anew) {
    if (anew) el("chosen-list").replaceChildren(...[...chosen[kind].values()].map(tickRow));
    for (const box of el("picker").querySelectorAll("input")) {
      const it = items.get(box);
      if (it) box.checked = chosen[it.of].has(it.id);
    }
    const n = chosen[kind].size;
    el("chosen-title").textContent = n ? `${n.toLocaleString()} chosen` : "None chosen";
  }

  // pick shows what there is to choose from.
  function pick() {
    clearTimeout(typing);
    for (const radio of el("kinds").querySelectorAll("input")) radio.checked = radio.value === kind;
    el("folders").hidden = kind !== "sources" || folders.length === 1;
    el("picker").hidden = kind === "sources";
    el("list").replaceChildren();
    if (kind === "sources") return;
    el("picker-title").textContent = kind === "albums" ? "Albums" : "Playlists";
    el("search-title").textContent = kind === "albums" ? "Search by title or artist" : "Search by name";
    showChosen(true);
    list(true);
    if (wanted) bring(wanted);
    wanted = "";
  }

  // bring chooses what the address names, or says that it isn't here.
  async function bring(id) {
    const of = kind;
    let text = "";
    try {
      const it = await within(READ, (s) => API.get(`/api/player/${of}/${encodeURIComponent(id)}`, s), signal);
      const found = of === "albums" ? album(it.album) : playlist(it.collection);
      chosen[of].set(found.id, found);
    } catch (err) {
      text = `The ${ONE[of]} that this page's address names `;
      text += [400, 404].includes(err.status) ? "isn't here."
        : `was not looked up. ${said(err)} Load this page again to try once more.`;
    }
    if (signal.aborted || kind !== of) return;
    say("wanted", text);
    el("chosen").open = !text;
    showChosen(true);
  }

  on(el("kinds"), "change", ({ target }) => {
    kind = target.value;
    search.value = "";
    say("wanted", "");
    pick();
  });
  on(el("picker"), "change", ({ target }) => {
    const it = items.get(target);
    if (!it) return; // the search field
    if (target.checked) chosen[it.of].set(it.id, it);
    else chosen[it.of].delete(it.id);
    // Among what is chosen, a row stays where its tick was taken away, to be ticked again.
    showChosen(!el("chosen-list").contains(target));
  });
  on(search, "input", () => {
    clearTimeout(typing);
    typing = setTimeout(() => list(true), 250);
  });
  on(search, "keydown", (e) => {
    if (e.key !== "Enter" || e.isComposing) return;
    e.preventDefault(); // it searches, and makes no plan
    clearTimeout(typing);
    list(true);
  });
  // scope is what the press for a plan names. Where no library folder is unticked it names
  // none: which there are is for the bridge to say, since one can have been added after this
  // page was drawn.
  function scope() {
    if (kind !== "sources") return { [kind]: [...chosen[kind].keys()] };
    const ticked = folders.filter((f) => f.checked);
    return ticked.length === folders.length ? { everything: true } : { sources: ticked.map((f) => f.value) };
  }
  on(el("form"), "change", clearFault);
  on(el("form"), "submit", (e) => {
    e.preventDefault();
    const what = scope();
    if (what[kind]?.length === 0) {
      fault = { text: `Choose at least one ${ONE[kind]}.`, at: el("choice") };
      draw();
      return;
    }
    press(el("make"), "plan", "plan", what);
  });

  // ---- the buttons ----

  const choose = () => {
    choosing = true;
    clearFault();
    draw();
  };
  on(el("other"), "click", choose);
  on(el("again"), "click", choose);
  on(el("sign"), "click", () => {
    const entry = now.sign.state === "signed-out";
    const ends = shown.copy && !OVER.includes(now.copy.state);
    if (ends && !confirm("Sign out? This ends the copy.")) return;
    press(el("sign"), "sign", entry ? "sign-in" : "sign-out", {});
  });
  on(el("forget"), "click", () => press(el("forget"), "sign", "sign-out", { forget: true }));
  // A press is for the plan or the copy that is drawn, and names it. Another window can have
  // ended that one since, and begun the next, which the bridge then leaves alone. The time is
  // sent as the string that it came as: a Date would lose the end of it.
  const drawn = () => ({ plan: now.copy.planId, startedAt: now.copy.startedAt });
  on(el("plan-cancel"), "click", () => press(el("plan-cancel"), "plan", "plan/cancel", { plan: now.plan.id }));
  on(el("start"), "click", async () => {
    const start = el("start");
    if (!await press(start, "copy", "copy", { plan: start.dataset.plan })) return;
    chosen.albums.clear();
    chosen.playlists.clear();
  });
  on(el("pause"), "click", () => {
    press(el("pause"), "copy", GOES.includes(now.copy.state) ? "copy/pause" : "copy/resume", drawn());
  });
  on(el("stop"), "click", () => {
    if (!confirm("Cancel the copy? What was copied stays in your library in 1-bit Cloud.")) return;
    press(el("stop"), "copy", "copy/cancel", drawn());
  });

  // The second click of a double click and an Enter that is held down are no presses of
  // their own: by then the button under them can say something else.
  on(root, "click", (e) => {
    if (e.detail < 2 || !e.target.closest("button")) return;
    e.preventDefault();
    e.stopPropagation();
  }, true);
  on(root, "keydown", (e) => {
    if (e.repeat && e.key === "Enter") e.preventDefault();
  }, true);

  on(document, "visibilitychange", back);
  on(window, "pageshow", (e) => {
    if (e.persisted) back();
  });
  signal.addEventListener("abort", () => {
    clearTimeout(timer);
    clearTimeout(typing);
    clearTimeout(ripening);
  }, { once: true });
  look();
}
