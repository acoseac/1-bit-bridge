// Which row of a rendered track list is the one playing, and which rows are
// favorites (B2040, at the end of this file).
//
// Nothing on the page said which one plays. You clicked a title and the only
// acknowledgement was the dock at the very bottom of the window — so on a
// long album a click at row 14 was answered off-screen, which is the same
// "did that do anything?" the buffering work is about, one surface over.
// This puts the dock's own three states back where the click happened.
//
// Bound per rendered list and cleared at the route head, the way
// clearVariantRefresh is: a subscription that outlived its page would go
// on writing into a detached <ol> for the life of the tab.

import * as audio from "./audio.js";
import { el, spriteIcon } from "./ui.js";

let unsub = null;
let bound = [];
// What this page made a favorite, or not one any more, since its route began:
// a song by its songKey, an album by its id.
let hearts = new Map();

/**
 * Mark the row in `list` whose track is playing, and keep it marked.
 *
 * `tracks` is the array trackList rendered, in the same order. The .track
 * rows and the .track-disc headings are siblings in one <ol>, and a query
 * for .track alone skips the headings — so index i of that result is
 * tracks[i], with no per-row bookkeeping to keep true.
 *
 * Matched on PATH, not identity: playQueue CLONES the tracks it is given,
 * so the queue never holds the objects this list was built from. A path
 * appearing twice in one list (a playlist can do that) marks the first —
 * predictable, and the alternative is threading a queue index through a
 * list that may not be the queue at all.
 */
export function bindTrackMarks(list, tracks) {
  const b = { list, tracks, paths: tracks.map((t) => (t ? t.path : null)), at: -1, state: "", seen: false };
  bound.push(b);
  paintHearts(b);
  // subscribe() calls back immediately with the current snapshot, which is
  // what marks a list rendered mid-playback. A second bind must not
  // subscribe again — it applies by hand instead.
  if (unsub) apply(audio.snapshot());
  else unsub = audio.subscribe(apply);
}

export function clearTrackMarks() {
  if (unsub) unsub();
  unsub = null;
  bound = [];
  hearts = new Map();
}

function apply(s) {
  bound = bound.filter(stillLive);
  const cur = s.track ? s.track.path : null;
  const state = playState(s, cur);
  for (const b of bound) applyTo(b, cur, state);
}

/**
 * Whether a binding still refers to a list on the page.
 *
 * A view can re-render its list without a route change — the album page's
 * source filter does — leaving the previous <ol> detached with this
 * holding the only reference to it. Dropping it here is what saves every
 * caller from having to remember to unbind.
 *
 * Only once it has BEEN connected, though. trackList binds and then
 * RETURNS the <ol> for its caller to append, so at bind time the list is
 * detached and looks exactly like a discarded one — a plain isConnected
 * filter dropped every binding on the spot, inside the same synchronous
 * apply() that subscribe() fires, and nothing was ever marked. A list
 * that is built and never appended stays until the route head clears it,
 * which is bounded and the harmless direction.
 */
function stillLive(b) {
  b.seen = b.seen || b.list.isConnected;
  return !b.seen || b.list.isConnected;
}

/** The dock's three states, named, or "" when nothing is playing. */
function playState(s, cur) {
  if (!cur) return "";
  if (s.loading) return "loading";
  return s.playing ? "playing" : "paused";
}

function applyTo(b, cur, state) {
  const at = cur === null ? -1 : b.paths.indexOf(cur);
  // apply runs on every emit — roughly once a second from timeupdate —
  // and a playlist list can hold tens of thousands of rows. This early
  // exit is what keeps it from being tens of thousands of DOM writes per
  // second for a value that changes a handful of times per track; the
  // querySelectorAll below must stay behind it.
  if (at === b.at && state === b.state) return;
  const rows = b.list.querySelectorAll(".track");
  // `b.at !== at` is what makes a STATE change an update rather than a
  // teardown. Clearing the row unconditionally would remove the mark and
  // paint() would rebuild it a line later — on every play/pause and every
  // rebuffer, which is several times a second on a link that stutters.
  // That is the shadow-tree cost this mark is lazy to avoid, paid on a
  // loop; and it strips and restores aria-current each time, which a
  // screen reader can read as the row becoming current all over again.
  if (b.at >= 0 && b.at !== at && rows[b.at]) paint(rows[b.at], "");
  if (at >= 0 && rows[at]) paint(rows[at], state);
  b.at = at;
  b.state = state;
}

function paint(row, state) {
  const on = state !== "";
  row.classList.toggle("track-current", on);
  row.classList.toggle("track-waiting", state === "loading");
  row.classList.toggle("track-paused", state === "paused");
  const title = row.querySelector(".track-title");
  if (title) {
    // aria-current is what carries this to a screen reader. The mark is
    // aria-hidden and the digit it covers goes with visibility:hidden,
    // which takes that out of the accessibility tree too — the <ol> still
    // supplies the position, so nothing is lost.
    if (on) title.setAttribute("aria-current", "true");
    else title.removeAttribute("aria-current");
  }
  const mark = row.querySelector(".track-mark");
  if (!on) {
    // Removed rather than hidden. This is the half that makes the mark
    // affordable at playlist scale: one <svg><use> in the document
    // instead of one per row, each of which instantiates a shadow tree
    // from the sprite. Building it costs a handful of nodes per track
    // change, which happens a few times a minute.
    if (mark) mark.remove();
    return;
  }
  // The glyph states what pressing the row's title would now do, which is
  // the dock's convention. While waiting it is hidden behind the ring, so
  // the value it holds only matters for where the wait ends up.
  const icon = state === "playing" ? "pause" : "play";
  if (mark) {
    mark.querySelector("use")?.setAttribute("href", `#i-np-${icon}`);
    return;
  }
  const cell = row.querySelector(".track-num");
  if (!cell) return;
  cell.appendChild(el("span", { class: "track-mark", attrs: { "aria-hidden": "true" } },
    spriteIcon(icon, "track-ico")));
}

// ---- Favorites (B2040) ----

// U+2665 with U+FE0E after it, which keeps it a character and no emoji.
export const HEART = String.fromCodePoint(0x2665, 0xfe0e);

/** The mark of a favorite, after a song's title. */
export function heartMark() {
  return el("span", { class: "track-heart", text: HEART, attrs: { role: "img", "aria-label": "Favorite" } });
}

/**
 * What a phone and the bridge know a song by (manifest.SongKey): its path
 * without a leading slash, in lower case, however its accents are written. Each
 * letter is lowered by itself, as they do: of a whole string JavaScript lowers a
 * capital sigma at a word's end to the final one, "ς", which they do not.
 */
export const songKey = (path) => [...path.replace(/^\//, "")].map((c) => c.toLowerCase()).join("").normalize("NFC");

/** Whether the song or album of that key is a favorite; `was` is what the page's answer said. */
export const isFavorite = (key, was) => hearts.get(key) ?? !!was;

/**
 * Keep the hearts of a list that is no track list, the search's songs: cells[i]
 * holds the title of tracks[i], and its heart.
 */
export function bindHearts(list, tracks, cells) {
  const b = { list, tracks, cells, paths: [], at: -1, state: "", seen: false };
  bound.push(b);
  paintHearts(b);
}

/**
 * The bridge has made the song or album of that key a favorite, or not one any
 * more: the rows on the page say so without a new load, and so does a list
 * drawn later in the same route, whose answer can have been read before.
 */
export function markFavorite(key, on) {
  hearts.set(key, on);
  for (const b of bound) paintHearts(b);
}

// paintHearts goes by the mark a row has and not by its track's flag: two lists
// can hold one track, an edition's redrawn or one a source filter left.
function paintHearts(b) {
  if (!hearts.size) return;
  let rows = null;
  b.tracks.forEach((t, i) => {
    const on = t?.path ? hearts.get(songKey(t.path)) : undefined;
    if (on === undefined) return;
    t.favorite = on;
    const cell = b.cells ? b.cells[i] : (rows ||= b.list.querySelectorAll(".track"))[i]?.querySelector(".track-name");
    const mark = cell?.querySelector(".track-heart");
    if (on && !mark) cell?.appendChild(heartMark());
    else if (!on) mark?.remove();
  });
}
