// The songs' menu, and the line that says what an action did (B2040).
//
// One <dialog> for the whole page, on the body, beside what a view draws
// again. The browser's own dialog holds the focus, closes on Escape, gives the
// focus back and is drawn over everything, so it has no place in player.css's
// z-index ledger.
//
// What is saved here is on every phone a moment later. So a save never sends a
// list back: it names songs to add, and the bridge adds them to what it has
// stored. And a heart's press says which of the two it wants, never "the other
// one": this page can be older than what a phone just did.

import { api, downloadURL } from "./api.js";
import { plural } from "./format.js";
import { el, clear, setDisabled } from "./ui.js";
import { chosenOutput } from "./output.js";
import { HEART, songKey, isFavorite, markFavorite } from "./trackmarks.js";

const SAY_MS = 6000;
const queueName = (output) => (output === "bridge" ? "the bridge's queue" : "this browser's queue");

let demo = false;      // a demo bridge saves nothing: no playlists, no hearts
let line = null;       // the message line's words and its Dismiss
let timer = 0;
let dialog = null;
let box = null;        // all the dialog shows
let at = null;         // the opening shown: its button and where that last was, its song, the page's address, whether a request of it is out
let held = null;       // what is said once the open menu has closed
let albumHeart = null; // draws the album page's heart again

/**
 * Make the line and the menu, once, as the player boots: a live region says
 * only what is written into it once it stands. The page's seed says whether
 * the bridge is a demo.
 */
export function mountSongMenu(seed) {
  demo = !!seed?.demo;
  if (dialog) return;
  line = {
    words: el("span", { class: "player-say-words", attrs: { role: "status" } }),
    dismiss: el("button", { class: "btn", text: "Dismiss", attrs: { type: "button", hidden: true }, on: { click: () => { hush(); toHeading(); } } }),
  };
  box = el("div", { class: "song-menu-box" });
  dialog = el("dialog", { class: "song-menu", attrs: { "aria-labelledby": "song-menu-title" } }, box);
  // A press beside the menu closes it: the dialog's own box is all covered by
  // what it shows. One that began inside, a selection dragged out of the name's
  // field, does not.
  let down = null;
  dialog.addEventListener("pointerdown", (ev) => { down = ev.target; });
  dialog.addEventListener("click", (ev) => { if (ev.target === dialog && down === dialog) dialog.close(); });
  dialog.addEventListener("close", () => {
    if (dialog.open || !at) return; // opened again before this was told
    const { button } = at;
    const waits = held;
    at = held = null;
    clear(box);
    if (!button.isConnected) toHeading();
    if (waits) say(waits.text, waits.error);
  });
  window.addEventListener("popstate", leaveSongMenu);
  // A page the browser keeps for Back has no menu open.
  window.addEventListener("pagehide", () => dialog.close());
  window.addEventListener("resize", place);
  document.body.append(el("div", { class: "player-say" }, line.words, line.dismiss), dialog);
}

/** Whether playlists and favorites can be changed here: a demo bridge keeps neither. */
export const saves = () => !demo;

const toHeading = () => document.getElementById("player-title")?.focus({ preventScroll: true });

// ---- The line ----

/**
 * Say what an action did, in place of what stands there: for six seconds, or an
 * error until it is dismissed. Under an open menu, this action's own or another
 * song's, the page is inert, and this line with it: then it is said as that
 * closes, and of several an error before a success, otherwise the latest.
 */
export function say(text, error = false) {
  if (!dialog) mountSongMenu();
  if (dialog.open || held) {
    if (error || !held?.error) held = { text, error };
    return;
  }
  hush();
  line.words.textContent = text;
  line.dismiss.hidden = !error;
  if (!error) timer = setTimeout(hush, SAY_MS);
}

function hush() {
  clearTimeout(timer);
  line.words.textContent = "";
  line.dismiss.hidden = true;
}

/** Say that n songs went into the queue of that output. */
export function sayQueued(n, output) {
  if (n) say(`${n === 1 ? "Added" : `${plural(n, "song")} added`} to ${queueName(output)}.`);
}

// sayNot says why a save was not made, in the bridge's words, or, where no
// answer of its came, that nobody knows whether it was.
function sayNot(e, unknown) {
  say(e.code === "internal" ? "The bridge couldn't save this: its log says why." : (e.code && e.message) || unknown, true);
}

// ---- The menu ----

/**
 * Open the menu at a button: for a song of a list (`track`; `add` puts it into
 * the queue of the output chosen, `why` says why that output can't play it), or
 * for an album's songs, at its page of playlists. `paths` are the songs a
 * playlist takes.
 */
export function openSongMenu(button, song) {
  if (!dialog) mountSongMenu();
  at = { button, song, url: location.href, busy: false };
  // The dialog gives the focus back to what had it, and Safari gives a button
  // that is clicked none.
  button.focus({ preventScroll: true });
  dialog.showModal();
  if (song.track) drawSong();
  else drawPlaylists();
}

/** Close the menu once the page it was opened on is left. A redraw of that page leaves it open. */
export function leaveSongMenu() {
  if (dialog?.open && location.href !== at.url) dialog.close();
}

// place puts the menu beside a song's button, or under an album's, inside the
// window, by the three properties player.css reads; a phone's stylesheet puts it
// at the bottom. A button a redraw took out of the page counts where it last was.
// Under an album's button the menu is as high as the room there, 240px at the
// least, and scrolls: many playlists would move it up over Play and Shuffle.
function place() {
  if (!dialog.open) return;
  if (at.button.isConnected) at.spot = at.button.getBoundingClientRect();
  const [b, song, high] = [at.spot, at.song.track, window.innerHeight - 16];
  dialog.style.setProperty("--menu-h", `${song ? high : Math.min(high, Math.max(240, high + 4 - b.bottom))}px`);
  const m = dialog.getBoundingClientRect();
  const left = b.left - m.width - 4;
  const [x, y] = song ? [left >= 8 ? left : b.right + 4, b.top] : [b.left, b.bottom + 4];
  const inside = (v, size, room) => `${Math.max(8, Math.min(v, room - size - 8))}px`;
  dialog.style.setProperty("--menu-x", inside(x, m.width, window.innerWidth));
  dialog.style.setProperty("--menu-y", inside(y, m.height, window.innerHeight));
}

// draw shows one page of the menu, with the focus on `first`.
function draw(first, title, by, ...items) {
  clear(box);
  box.append(...[
    el("h2", { class: "song-menu-title", text: title, attrs: { id: "song-menu-title" } }),
    by && el("p", { class: "song-menu-by", text: by }), ...items,
  ].filter(Boolean));
  place();
  first.focus();
}

// While a request of the menu is out, a press of any of its items does nothing.
const item = (text, press) => el("button", {
  class: "song-menu-item", text, attrs: { type: "button" }, on: { click: () => { if (!at.busy) press(); } },
});

// act makes a request from one of the menu's buttons, which is disabled until
// the answer: a second press sends nothing. The menu closes once it has come,
// unless the work answers true: it has more to ask. An opening that is over by
// then closes nothing: the menu may be open again, for another song.
async function act(button, work) {
  const mine = at;
  if (mine.busy) return;
  mine.busy = true;
  setDisabled(button, true);
  const more = await work();
  mine.busy = false;
  if (more === true) setDisabled(button, false);
  else if (at === mine) dialog.close();
}

function drawSong() {
  const { track, title, artist, add, why } = at.song;
  const output = chosenOutput();
  const queue = item(`Add to ${queueName(output)}`, () => {
    // The output can move under an open menu: its words come first.
    if (chosenOutput() === output) act(queue, add);
    else drawSong();
  });
  const items = [queue];
  const reason = why();
  if (reason) {
    setDisabled(queue, true);
    queue.setAttribute("aria-describedby", "song-menu-why");
    items.push(el("p", { class: "song-menu-note", text: reason, attrs: { id: "song-menu-why" } }));
  }
  if (!demo) {
    const on = isFavorite(songKey(track.path), track.favorite);
    const heart = item(on ? "Remove from favorites" : "Add to favorites", () => act(heart, () => saveFavorite({ track: track.path }, !on)));
    items.push(item("Add to playlist…", drawPlaylists), heart);
  }
  items.push(el("a", {
    class: "song-menu-item", text: "Download", attrs: { href: downloadURL(track.path), download: "" }, on: { click: () => dialog.close() },
  }));
  draw(items.find((n) => n.tagName !== "P" && !n.disabled), title, artist, ...items);
}

const fold = (s) => s.normalize("NFD").replace(/\p{M}/gu, "").toLowerCase();

async function drawPlaylists() {
  const make = item("New playlist…", drawNew);
  const names = el("div", { class: "song-menu-names" }, el("p", { class: "song-menu-note", text: "Loading…" }));
  // An album's button opens this page: nothing is behind it.
  draw(make, "Add to playlist", null, at.song.track && item("Back", drawSong), make, names);
  let all;
  try {
    all = (await api.playlistNames()).playlists;
  } catch {
    names.firstChild.textContent = "The playlists couldn't be read.";
    return;
  }
  // Closed, or on another page of it, meanwhile.
  if (!names.isConnected) return;
  clear(names);
  if (!all.length) names.remove(); // it begins with the divider
  const rows = el("div");
  const show = (q) => {
    clear(rows);
    for (const p of all.filter((x) => fold(x.name).includes(fold(q)))) {
      const b = item(p.name, () => act(b, () => addTo(p)));
      b.appendChild(el("span", { class: "song-menu-count", text: ` · ${plural(p.count, "song")}` }));
      rows.appendChild(b);
    }
  };
  if (all.length > 10) names.appendChild(el("input", {
    class: "song-menu-field", attrs: { type: "search", placeholder: "Filter playlists", "aria-label": "Filter playlists" },
    on: { input: (ev) => show(ev.target.value) },
  }));
  names.appendChild(rows);
  show("");
  place();
}

function drawNew() {
  // No type: the console's stylesheet dresses a type=text as a settings field.
  const field = el("input", { class: "song-menu-field", attrs: { placeholder: "Name", "aria-label": "Name of the playlist", autocomplete: "off" } });
  const create = el("button", { class: "btn btn-primary", text: "Create", attrs: { type: "submit" } });
  const refused = el("div", { class: "song-menu-note", attrs: { role: "alert" } });
  const form = el("form", { class: "song-menu-form" }, field, create);
  form.addEventListener("submit", (ev) => {
    ev.preventDefault();
    act(create, () => addTo({ name: field.value }, refused));
  });
  draw(field, "New playlist", null, item("Back", drawPlaylists), form, refused);
}

// addTo puts the opening's songs into a playlist, a new one of that name where
// it has no id yet, and says what became of them. A name the bridge refuses is
// said in `refused`, beside the field, while that opening is still open; then it
// answers true, and the menu stays. Once it is closed the line says it.
async function addTo(list, refused) {
  const paths = at.song.paths();
  try {
    const r = await (list.id ? api.addToPlaylist(list.id, paths) : api.createPlaylist(list.name, paths));
    say(addedWords(r, paths.length > 1));
  } catch (e) {
    const { code, said } = e;
    if (dialog.open && refused?.isConnected && (code === "playlist_name_taken" || code === "bad_name")) {
      clear(refused);
      if (code === "bad_name") refused.append(e.message);
      else {
        const b = item(`Add to ${said.name}`, () => act(b, () => addTo(said)));
        refused.append(`There is a playlist “${said.name}” already.`, b);
      }
      place();
      return true;
    }
    sayNot(e, "It isn't known whether this was added: look at the playlist.");
  }
  return false;
}

function addedWords(r, many) {
  const were = (n) => (n === 1 ? "was" : "were");
  let words = many ? `They're already in ${r.name}.` : `It's already in ${r.name}.`;
  if (r.added) {
    words = `${many ? `${plural(r.added, "song")} added` : "Added"} to ${r.name}` +
      `${r.already ? `, ${r.already} ${were(r.already)} in it already` : ""}.`;
  }
  for (const [n, why] of [
    [r.leftOut - r.backslash, "not in this bridge's library any more"],
    [r.backslash, "phones can't save a file name with a backslash in it"],
  ]) if (n) words += ` ${plural(n, "song")} ${were(n)} left out: ${why}.`;
  return words;
}

// ---- Favorites ----

// saveFavorite makes one song or one album a favorite, or not one any more, and
// says so; the page's own marks follow the bridge's answer.
async function saveFavorite(what, on) {
  try {
    const r = await api.setFavorite(what, on);
    markFavorite(what.album || songKey(what.track), r.favorite);
    albumHeart?.();
    if (on) say(r.changed ? "Added to your favorites." : "It's already in your favorites.");
    else say(r.changed ? "Removed from your favorites." : "It wasn't in your favorites any more.");
  } catch (e) {
    sayNot(e, "It isn't known whether this was saved: look at your favorites.");
  }
}

/**
 * An album's heart and its "Add to playlist…", for its head; a demo bridge has
 * neither. The heart is the album's, whatever edition is shown; a playlist takes
 * the songs that `paths` names when it is chosen.
 */
export function albumButtons(a, paths) {
  albumHeart = null;
  if (demo) return [];
  const heart = el("button", { class: "btn btn-heart", attrs: { type: "button", "aria-label": "Favorite", title: "Favorite" } });
  albumHeart = () => {
    const on = isFavorite(a.id, a.favorite);
    heart.textContent = on ? HEART : "♡";
    heart.setAttribute("aria-pressed", String(on));
  };
  albumHeart();
  heart.addEventListener("click", async () => {
    setDisabled(heart, true);
    await saveFavorite({ album: a.id }, !isFavorite(a.id, a.favorite));
    setDisabled(heart, false);
  });
  const add = el("button", { class: "btn", text: "Add to playlist…", attrs: { type: "button", "aria-haspopup": "dialog" } });
  add.addEventListener("click", () => openSongMenu(add, { paths }));
  return [heart, add];
}
