// The section views. Each render* returns nothing and paints into the
// container it is handed; each is responsible for its own loading and
// error states.

import { api, coverURL, artistImageURL, collectionCoverURL, bookletURL,
         playlistExportURL, isAborted } from "./api.js";
import { duration, totalDuration, qualityLabel, formatChip, plural, playFor, failures, rankFor, dsdName,
         bytes, variantKindLabel, variantSkipLabel, timeAgo } from "./format.js";
import { el, clear, link, cover, chip, spinner, emptyState, errorState, chunkAppend, onVisible, indexRail, aboutBlock, detailTabs, crumbs, announce, setDisabled } from "./ui.js";
import * as audio from "./audio.js";
import { variantPanel, onVariantChange } from "./variants.js";
import { bindTrackMarks, bindHearts, heartMark } from "./trackmarks.js";
import { chosenOutput, currentOutput, WORDS } from "./output.js";
import { openSongMenu, albumButtons, sayQueued, saves } from "./songmenu.js";

// ---- Rows by output (B634, §7.6) ----
//
// One decision, playFor, gives a row its playability, its chip and its
// handler from the row and the chosen output: the browser's as it always
// was, or the bridge's player's (the row's bridge field). Playing,
// shuffling and adding go to the output chosen: the browser's queue, or the
// bridge's engine through the console's control, an album and a playlist by
// their ids, which the server expands.

/** Play scope from start on the output chosen; tracks is what the browser plays. */
function playOn(scope, tracks, start, albumArt) {
  if (chosenOutput() === "bridge") {
    currentOutput()?.replace(scope.album || scope.playlist ? scope : { tracks: tracks.map((t) => t.path) },
      { start, play: true });
    return;
  }
  audio.playQueue(tracks, start, { albumArt });
}

/**
 * Add scope at the end of the output chosen's queue. The browser's takes
 * albumArt too, for where the add selects its track: an album's rows state no
 * cover of their own (B1853). What went in is said (B2040): here for this
 * browser, and for the bridge once the operation's own record has ended, which
 * the promise answered waits for.
 */
function addOn(scope, tracks, albumArt) {
  if (chosenOutput() === "bridge") {
    return currentOutput()?.append(scope.album || scope.playlist ? scope : { tracks: tracks.map((t) => t.path) });
  }
  return sayQueued(audio.enqueue(tracks, { albumArt }), "browser");
}

/** The Shuffle button: the browser's, disabled with its words for the bridge (§7.5). */
function shuffleButton(tracks, albumArt) {
  const b = el("button", {
    class: "btn", text: "Shuffle",
    on: {
      click: () => {
        if (chosenOutput() === "bridge") return;
        // Shuffle on and play, as one start the gate lets through or
        // refuses whole (R1).
        audio.playQueue(tracks, 0, { albumArt, shuffle: true });
      },
    },
  });
  if (chosenOutput() === "bridge") {
    b.title = WORDS.noShuffle;
    setDisabled(b, true);
  }
  return b;
}

/**
 * "3 of 12 can't play in a browser", or on the bridge's player, for the
 * output chosen. In this browser it says how many of those the bridge's
 * player plays, pointing to Output, whose pick says whether it can be chosen
 * now (B1021), and that their menus hold their Download, at every width
 * (B2040). Its id names it as the reason of the controls an album disables.
 */
function unplayableNote(tracks) {
  const output = chosenOutput();
  const left = tracks.filter((t) => !playFor(t, output).playable);
  const n = left.length;
  if (!n) return null;
  const attrs = { id: "album-why" };
  if (output === "bridge") return el("p", { class: "muted small", attrs, text: `${n} of ${tracks.length} can't play on the bridge's player.` });
  const k = left.filter((t) => playFor(t, "bridge").playable).length;
  const them = k < n ? `${k} of them` : (n === 1 ? "it" : "them");
  return el("p", { class: "muted small", attrs }, `${n} of ${tracks.length} can't play in a browser.`,
    k ? ` The bridge's player plays ${them}: choose it under Output, which says whether it can be chosen now.` : null,
    ` Download ${n === 1 ? "it from its menu" : "them from their menus"} instead.`);
}

const PAGE = 60;

// The count of undecodable sources an album's redraw was last asked for.
let redrawnFor = 0;

// The album-grid filters filterAlbums accepts. Kept as one list so a new
// axis is forwarded and preserved by every helper below at once.
//
// "source" belongs here for the same reason the other three do: it is a
// query param the server intersects into the same allow-set, so it must
// survive a sort change, a jump and a genre drill exactly as they do.
const AXIS_FILTERS = ["artist", "genre", "composer", "source"];

// The variant kinds a coverage readout reports, in the order they are
// shown. One list, and the labels come from variantKindLabel — so the
// folder rows and the folder's own summary line cannot name or order
// them differently, and a third kind reaches both at once.
const COVERAGE_KINDS = ["upscale", "optimize"];

// The top-level section each detail view hangs off, as ONE table.
//
// A crumb pointing at a path the shell does not own would fall out of
// the player and take a full page load with it — which stops playback,
// the one thing the client-side router exists to prevent. Keeping the
// hrefs here rather than inline at seven call sites means a renamed
// section is one edit, and TestCrumbRootsAreRealSections pins these
// against boot.js's own SECTIONS list so a rename that misses this
// table fails loudly instead of shipping seven dead links.
const CRUMB_ROOTS = {
  albums: { label: "Albums", href: "/albums" },
  artists: { label: "Artists", href: "/artists" },
  genres: { label: "Genres", href: "/genres" },
  composers: { label: "Composers", href: "/composers" },
  playlists: { label: "Playlists", href: "/playlists" },
  mixes: { label: "Smart Mixes", href: "/mixes" },
  folders: { label: "Folders", href: "/folders" },
};

/**
 * The crumb ancestors for a detail page: the route the reader actually
 * took, when the router recorded one, and the page's own structural
 * chain when it did not.
 *
 * The fallback is not a degraded mode — it is the right answer for a
 * pasted link, a new tab or a reload into a fresh entry, where there is
 * no route to report and the structural chain is the only true one.
 *
 * Folders deliberately do NOT use this: a folder path IS a hierarchy, it
 * is derivable without any history, and drilling down produces the same
 * trail anyway.
 */
function crumbAncestors(trail, structural) {
  return trail?.length ? trail : structural;
}

/**
 * The banner every browse grid shows while a source filter is active.
 *
 * Without it the filter is invisible: a scoped album grid looks exactly
 * like a library that is missing most of its music, and the only clue is
 * a query parameter. It carries the way out as well as the state, since
 * the toolbar selects preserve the scope by design.
 *
 * The name is resolved from the sources list rather than passed down,
 * because the scope survives navigation between four different grids and
 * threading a label through all of them would mean four chances to drop
 * it. A failed lookup still renders — with the generic wording, since
 * being unable to name the source is not a reason to hide that one is
 * applied.
 */
function sourceScopeBanner(sourceID) {
  if (!sourceID) return null;
  const box = el("div", { class: "scope-banner" });
  const label = el("span", { class: "scope-label", text: "Filtered to one source" });
  const clearURL = new URL(location.href);
  clearURL.searchParams.delete("source");
  box.append(label, link(clearURL.pathname + clearURL.search,
    { class: "scope-clear", text: "Show all sources" }));
  // Returned synchronously and named later, so the grid never waits on
  // a second request to paint. The banner already says the true thing
  // without the name; the name only makes it a better sentence.
  //
  // sourceNames, not sources: the map is memoised (the banner renders on
  // every scoped grid) and it does not share the Sources page's request
  // key, so the two cannot abort each other mid-navigation.
  api.sourceNames().then((names) => {
    const name = names.get(sourceID);
    if (name) label.textContent = `Showing ${name}`;
  }).catch(() => {
    /* the banner's job is to say a filter is on; the name is a bonus */
  });
  return box;
}

/**
 * A player route with the CURRENT source scope carried along.
 *
 * Detail pages had no scope in their URL, so clicking an album inside
 * Chord 2go landed on /album/<id> — and the sidebar reverted to Browse,
 * the rail un-narrowed, and the reader was out of the source without
 * having asked to leave. The scoped GRIDS were fixed by rewriting the
 * rail's own links; this is the same rule for the links a view builds.
 *
 * Reads the live URL rather than taking the scope as an argument, so a
 * tile builder cannot be given the wrong one — and so a builder shared by
 * a scoped and an unscoped grid needs no branch at all.
 */
function scopedRoot(root) {
  return { label: root.label, href: scopedHref(root.href) };
}

function scopedHref(path) {
  const source = new URLSearchParams(location.search).get("source");
  if (!source) return path;
  // Built through URL rather than concatenated: every caller today passes
  // a bare path, but the day one passes "/albums?sort=title" a naive
  // append produces a second "?" and a URL that silently means nothing.
  // This also replaces an existing source= rather than duplicating it.
  const u = new URL(path, location.origin);
  u.searchParams.set("source", source);
  return u.pathname + u.search;
}

/**
 * The crumb ancestors, rooted at the library source when one is in scope.
 *
 * "Chord 2go > Albums > Waltz for Debby" answers, at a glance, the thing
 * the source facet exists for: where this music actually lives. Without
 * it a scoped detail page is indistinguishable from an unscoped one.
 *
 * The name is looked up rather than passed down because the scope
 * survives navigation across four different views, and threading a label
 * through all of them is four chances to drop it. A failed lookup yields
 * no root rather than a placeholder: a crumb that says "Source" tells the
 * reader less than one that says nothing.
 */
async function sourceRootedCrumbs(trail, structural) {
  const items = crumbAncestors(trail, structural);
  const source = new URLSearchParams(location.search).get("source");
  if (!source) return items;
  try {
    const name = (await api.sourceNames()).get(source);
    if (!name) return items;
    return [{ label: name, href: scopedHref("/albums") }, ...items];
  } catch {
    return items;
  }
}

// ---- Albums grid ----

export async function renderAlbums(view, ctx) {
  const { params, setToolbar, scopeLabel } = ctx;
  const sort = params.get("sort") || keptAlbumSort() || "recent";
  const quality = params.get("quality") || "all";
  const needs = params.get("needs") || "all";
  // artist / genre / composer narrow the grid. filterAlbums has always
  // implemented all three (including intersection), but they were never
  // forwarded — so every genre and composer link landed on the FULL
  // library and the filter looked broken from the outside.
  const scope = {};
  for (const key of AXIS_FILTERS) {
    const v = params.get(key);
    if (v) scope[key] = v;
  }
  setToolbar(albumToolbar(sort, quality, needs));

  // One paging engine, not two. The grid used to carry its own copy of
  // the fetch/sentinel/chunk loop, which is why the A–Z rail and the
  // jump-reset appeared on every browse view EXCEPT the biggest one.
  await renderPagedList(view, ctx, {
    // `needs` is sent only when it narrows. The server treats `all` as no
    // filter either way (parseVariantFilter), so this is belt-and-braces —
    // but the parameter's mere presence once read as "a filter is active"
    // and defeated the variant-free shortcut on every default load, and a
    // query that says nothing about a filter cannot be misread that way.
    // tz is the reader's calendar, which Recently Added's rail files by.
    fetchPage: (offset, limit, q) => api.albums({ sort, quality, needs: needs === "all" ? "" : needs, ...scope, q, offset, limit,
      tz: new Date().getTimezoneOffset() }),
    pick: (r) => r.albums,
    make: albumTile,
    containerClass: "grid",
    countNoun: "album",
    label: scopeLabel,
    banner: sourceScopeBanner(scope.source),
    emptyTitle: "No albums here",
    emptyDetail: emptyGridDetail({ needs, quality, scoped: Object.keys(scope).length > 0 }),
    emptyAction: emptyGridAction({ needs, quality, scoped: Object.keys(scope).length > 0 }),
    filter: true,
    // The kept sort a place must have been measured under: none where the URL
    // names the sort, or under Recently Added.
    variant: params.get("sort") || sort === "recent" ? "" : sort,
  });
}

/**
 * Why the album grid is empty, in the terms of whatever narrowed it.
 *
 * The order is most-specific-first: a variant filter explains itself
 * before an axis filter does, and an axis filter before a quality one,
 * because that is the order the reader most recently touched them.
 * "Add a library root" is the only answer that means the LIBRARY is
 * empty rather than the view.
 */
function emptyGridDetail({ needs, quality, scoped }) {
  if (needs !== "all") return "Every album that can take these already has them.";
  if (scoped) return "Nothing here matches the current filter.";
  if (quality !== "all") return "Nothing in the library matches this quality filter.";
  return "Add music through this page, or point the bridge at a library root and scan it.";
}

/**
 * The button for a library that is genuinely empty — not one a filter emptied.
 *
 * It used to say only "Add a library root and run a scan", which is the right
 * advice for someone with a shell on the host and impossible advice for anyone
 * else: on a hosted bridge `libraryRoots` is a managed setting the console
 * refuses to change, so the only way in is this page. It is the first thing a
 * new library shows, and it pointed at the one door that is locked.
 *
 * Unconditional, matching the sidebar entry beside it: `/upload` explains
 * itself when uploads are switched off, which is better than a console that
 * silently offers no way to add anything.
 */
function emptyGridAction({ needs, quality, scoped }) {
  if (needs !== "all" || scoped || quality !== "all") return null;
  return { href: "/upload", label: "Add music" };
}

function albumTile(a) {
  const q = qualityLabel(a.quality);
  return link(scopedHref(`/album/${a.id}`), { class: "tile" },
    cover(coverURL(a, 500), a.title),
    el("div", { class: "tile-body" },
      el("span", { class: "tile-title", text: a.title || "Unknown album" }),
      el("span", { class: "tile-sub", text: a.albumArtist || "" }),
      el("span", { class: "tile-meta" },
        a.year ? el("span", { text: String(a.year) }) : null,
        q ? chip(q, "chip-quality") : null,
        a.routed && a.routedOnline === false ? chip("offline", "chip-warn") : null),
      variantBadge(a.variants)));
}

/**
 * The tile's coverage badge.
 *
 * Only DONE and STALE are shown. An album that is merely missing copies
 * gets no badge, because most of a library is in that state on any
 * bridge that has not run a full pass — a badge on nearly every tile is
 * wallpaper, and the "needs" filter is the way to ask that question
 * anyway. What earns a mark is a state worth noticing at a glance:
 * finished, or finished-but-rotten.
 */
function variantBadge(cov) {
  if (!cov) return null;
  const wrap = el("span", { class: "tile-variants" });
  for (const [key, label] of [["upscale", "Hi-res"], ["optimize", "CarPlay"]]) {
    const c = cov[key];
    if (!c || c.eligible === 0) continue;
    if (c.stale > 0) {
      // `covered` counts fresh copies only (backlog B100), so the album's
      // copies are the covered and the stale together.
      wrap.appendChild(el("span", {
        class: "tile-variant tile-variant-stale", text: label,
        attrs: { title: `${label}: ${c.stale} of ${c.covered + c.stale} out of date` },
      }));
    } else if (c.covered >= c.eligible) {
      wrap.appendChild(el("span", {
        class: "tile-variant", text: label,
        attrs: { title: `${label}: all ${c.eligible} covered` },
      }));
    }
  }
  return wrap.childElementCount ? wrap : null;
}

// The album sorts, in the select's order: its options and the one check of a
// kept sort. The last sort chosen is kept per browser (B1276) and is the
// default wherever the URL names none, never written into a URL that named
// none, so a crumb back to a bare /albums still finds its entry. A choice this
// document could not store wins over storage while the document lasts.
const ALBUM_SORTS = [["recent", "Recently Added"], ["artist", "Artist"], ["title", "Title"], ["year", "Year"]];
const ALBUM_SORT_KEY = "bridge-player-album-sort";
let unstoredAlbumSort = "";

function keepAlbumSort(v) {
  try { localStorage.setItem(ALBUM_SORT_KEY, v); } catch { unstoredAlbumSort = v; return; }
  unstoredAlbumSort = "";
}

function keptAlbumSort() {
  if (unstoredAlbumSort) return unstoredAlbumSort;
  try {
    const v = localStorage.getItem(ALBUM_SORT_KEY);
    return ALBUM_SORTS.some(([k]) => k === v) ? v : "";
  } catch { return ""; }
}

function albumToolbar(sort, quality, needs) {
  const bar = el("div", { class: "toolbar" });
  bar.appendChild(select("sort", sort, ALBUM_SORTS));
  bar.appendChild(select("quality", quality, [
    ["all", "All Qualities"], ["dsd", "Any DSD"], ["dsd64", "DSD64"], ["dsd128", "DSD128"],
    ["dsd256Plus", "DSD256+"], ["anyPCM", "Any PCM"], ["hiresPCM", "Hi-Res PCM"],
    ["cdQuality", "CD Quality"], ["lossy", "Lossy"],
  ]));
  // "Needs" is the question the Inspector's folder tree existed to
  // answer, asked of the library instead of a directory.
  bar.appendChild(select("needs", needs, [
    ["all", "Any variant state"],
    ["optimize", "Needs CarPlay"],
    ["upscale", "Needs hi-res"],
    ["stale", "Out-of-date copies"],
  ]));
  return bar;
}

function select(name, value, options) {
  const s = el("select", { class: "toolbar-select", attrs: { "aria-label": name } });
  for (const [v, label] of options) {
    const o = el("option", { text: label, attrs: { value: v } });
    if (v === value) o.selected = true;
    s.appendChild(o);
  }
  s.addEventListener("change", () => {
    // A sort chosen is kept per browser too (B1276).
    if (name === "sort") keepAlbumSort(s.value);
    // Mutating the CURRENT url preserves any axis filter already on it,
    // so changing sort inside a genre does not silently widen the view
    // back to the whole library.
    const u = new URL(location.href);
    u.searchParams.set(name, s.value);
    // replaceState, not push: four sort attempts should not cost four
    // presses of Back to leave the page.
    history.replaceState(history.state, "", u);
    window.dispatchEvent(new CustomEvent("player:rerender"));
  });
  return s;
}

// ---- Album detail ----

// deleteButton is an album's Delete, made once a render where the console
// allows deleting: a failure to learn the setting leaves the toolbar as it was,
// which is the safe direction for a destructive control.
//
// ROUTED tracks are excluded here, not just refused server-side. Their bytes
// live on an upstream UPnP server and their "path" is a DIDL container path
// that means nothing on this filesystem, so the endpoint refuses them — and a
// button that renders, is pressed, and then reports a failure reads as a broken
// console rather than as somebody else’s library. An album spanning both
// keeps its button for the local half and says what it is leaving alone.
// An album in editions (B1023) keeps the one Delete: it moves every file of
// every edition, never an SACD image's track, which is no file. Its
// confirmation (B1036) names each edition whose files it moves, by its name,
// with how many it moves of it, whichever edition is shown, and each edition it
// leaves alone, with why: an SACD image's, or an upstream's. An album of one
// edition keeps its words, and says its SACD image's tracks are left alone as
// it says its routed ones are. Its request is the album's (trashing), so a
// pick, which only moves the button, and a redraw, which builds another, show
// it alike: Deleting… while it is out, then its answer, where the Delete was
// made for the files asked, in any order (madeFor, sameFiles); one made for
// other files then reads Delete…, live.
function deleteButton(id, tracks, label, editions, gen) {
  const all = (tracks || []).filter((t) => t?.path);
  const routed = all.filter((t) => t.routed).length;
  const files = new Set(all.filter((t) => !t.routed && !imageOf(t.path)));
  if (!files.size) return null;
  const paths = [...files].map((t) => t.path);
  // An edition's files are those of its rows the trash is sent, never a routed
  // row; an edition with none is left alone.
  const named = editions.length > 1 ? editions.map((ed) => ({ ed, k: ed.rows.filter((t) => files.has(t)).length })) : [];
  const why = (ed) => (ed.rows.some((t) => imageOf(t?.path)) ? "an SACD image, whose tracks are not files" : "on an upstream server");
  const moved = named.filter((e) => e.k).map((e) => `\n${e.ed.name}: ${plural(e.k, "file")}`).join("");
  const kept = named.filter((e) => !e.k).map((e) => `\n${e.ed.name}: ${why(e.ed)}`).join("");
  const images = named.length ? 0 : all.filter((t) => imageOf(t.path)).length;
  const out = trashing.get(id);
  if (out?.said) trashing.delete(id);
  const same = out && sameFiles(out.paths, paths);
  const words = !out ? "" : !out.said ? "Deleting…" : same ? out.said : "";

  const btn = el("button", {
    class: "btn danger", text: words || "Delete…", attrs: { id: "album-delete", "data-album": id },
    on: {
      click: async () => {
        const n = paths.length;
        const upstream = routed
          ? `\n\n${routed} track${routed === 1 ? "" : "s"} on an upstream server ` +
            `${routed === 1 ? "is" : "are"} left alone.`
          : "";
        const image = images
          ? `\n\n${plural(images, "track")} of an SACD image ${images === 1 ? "is left alone: it is not a file" : "are left alone: they are not files"}.`
          : "";
        if (!confirm(
          `Move ${n} file${n === 1 ? "" : "s"} from "${label}" to the trash?` +
          (moved && `\n\nWhichever edition is shown, these files are moved:${moved}`) +
          `\n\nThey stay recoverable from the Library page until the trash is emptied.` +
          (kept && `\n\nLeft alone:${kept}`) +
          upstream + image)) {
          return;
        }
        setDisabled(btn, true);
        btn.textContent = "Deleting…";
        trashAlbum(id, paths, gen);
      },
    },
  });
  madeFor.set(btn, paths);
  if (words) setDisabled(btn, true);
  return btn;
}

// An album's Delete request (B1023), by album id: the paths it asked, the
// render of its album shown now (at, which each render of the album takes at
// its start), and once answered with that render's Delete not built yet, what
// the answer said (said), for that Delete; a later render lets it go. Beside
// it, the paths each Delete was made for, by its button (madeFor).
const trashing = new Map();
const madeFor = new WeakMap();

// sameFiles: two path lists name the same files, in any order.
function sameFiles(a, b) {
  const s = new Set(a);
  return s.size === new Set(b).size && b.every((p) => s.has(p));
}

/**
 * trashAlbum sends album id's Delete and takes its answer holding no node: the
 * answer goes on the album's Delete shown when it lands, else to the Delete
 * the album's render shown then builds, else nowhere, and only on a Delete
 * made for the files asked, compared as a set: a Delete shown that was made
 * for other files is given back. A refusal gives the Delete shown back and is
 * said wherever the reader is, as it always was.
 */
async function trashAlbum(id, paths, gen) {
  const out = { paths, at: gen() };
  trashing.set(id, out);
  let said = "";
  let err = null;
  try {
    const res = await api.trash(paths);
    const failed = (res.outcomes || []).filter((o) => o.status === "failed");
    said = failed.length ? `${res.ok} deleted, ${failed.length} failed` : `${res.ok} moved to trash`;
  } catch (e) {
    err = e;
  }
  const live = document.getElementById("album-delete");
  const btn = live?.getAttribute("data-album") === id ? live : null;
  if (!err && !btn && out.at === gen()) {
    out.said = said;
    return;
  }
  if (trashing.get(id) === out) trashing.delete(id);
  if (err) {
    if (btn) {
      setDisabled(btn, false);
      btn.textContent = "Delete…";
    }
    alert(err?.message ? err.message : String(err));
  } else if (btn && sameFiles(madeFor.get(btn), paths)) {
    btn.textContent = said;
  } else if (btn) {
    setDisabled(btn, false);
    btn.textContent = "Delete…";
  }
}

// ---- An album's editions (B1023) ----
//
// The catalog's album is its tags', as the phone's is, so a DSD rip, a hi-res
// download and a CD rip of one release are one album. Where a song repeats
// across its folders the page shows one folder at a time, the best the output
// plays by default; an album no song of which repeats draws as it always did.

// The catalog's disc-folder rule (dupes.discNumberForFolderName): the whole
// name, cd, disc, disk, vol or volume, each letter as unicode.ToLower folds
// it (a dotted capital I an i, the Kelvin sign a k), between Go's white
// space (unicode.IsSpace: U+0085 is, U+FEFF is not), then a number whose
// last one or two digits past its zeros are the disc; a folder above it is
// needed.
const GO_SPACE = "[\\t\\n\\v\\f\\r \\u0085\\u00a0\\u1680\\u2000-\\u200a\\u2028\\u2029\\u202f\\u205f\\u3000]*";
const DISC_FOLDER = new RegExp(`^${GO_SPACE}(?:[vV][oO][lL][uU][mM][eE]|[dD][iI\\u0130][sS][cC]|[dD][iI\\u0130][sS][kK\\u212a]|[vV][oO][lL]|[cC][dD])` +
  `${GO_SPACE}0*(\\d{1,2})${GO_SPACE}$`);

/** folderOf is the folder a row's edition is, and its disc folder's number (null for none). */
function folderOf(t) {
  const parts = String(t.path || "").replace(/\\/g, "/").split("/").filter(Boolean);
  parts.pop();
  const m = parts.length > 1 ? DISC_FOLDER.exec(parts[parts.length - 1]) : null;
  if (m) parts.pop();
  return { folder: parts.join("/"), disc: m ? Number(m[1]) : null };
}

/** songOf is the name a row's song goes by (its title, else its file's name past a track number), "" for none. */
function songOf(t) {
  const name = String(t.title || "").trim() ||
    String(t.path || "").split("/").pop().replace(/\.[^.]*$/, "").replace(/^\s*\d{1,3}[\s._\-–—]+/, "");
  return name.toLowerCase().replace(/[^\p{L}\p{N}]+/gu, " ").trim();
}

// An SACD image's virtual track (manifest.SACDVirtualContainer's grammar):
// each carries the whole image's size, and none is a file the trash can move.
const SACD_TRACK = /^(.*\.[iI][sS][oO])\/(?:st|mc)\/(?:0[1-9]|[1-9]\d|1\d\d|2[0-4]\d|25[0-5])\.dff$/;
const imageOf = (path) => SACD_TRACK.exec(path || "")?.[1] || "";

// An edition's format and its order on every output: DSD by its 1-bit rate,
// then PCM by its depth and rate (dupes.outranks' order), then the rest.
const formatOf = (t) => (t.isDsd ? dsdName(t.rateHz) : formatChip(t)) || "Other";
const formatKey = (t) => (t.isDsd ? [2, t.rateHz || 0, 0] : t.rateHz ? [1, t.bits || 0, t.rateHz] : [0, 0, 0]);

/** cmpKeys orders two keys term by term, the greater first. */
const cmpKeys = (a, b) => a.reduce((d, x, i) => d || b[i] - x, 0);

/** modal is the item most of items share by name, the greater key on a tie. */
function modal(items) {
  const n = new Map();
  for (const it of items) n.set(it.name, { ...it, n: (n.get(it.name)?.n || 0) + 1 });
  let best = null;
  for (const c of n.values()) if (!best || c.n > best.n || (c.n === best.n && cmpKeys(c.key, best.key) < 0)) best = c;
  return best;
}

/** folderOrder is dupes.outranks' own tail: the fewer folders, then the shorter path, then the one that sorts first, in UTF-8's bytes as Go's are. */
const utf8 = new TextEncoder();
const folderOrder = ({ folder: a }, { folder: b }) => {
  const [x, y] = [utf8.encode(a), utf8.encode(b)];
  const i = x.findIndex((c, k) => c !== y[k]);
  return a.split("/").length - b.split("/").length || x.length - y.length || (i < 0 ? 0 : x[i] - y[i]);
};

/**
 * albumEditions is an album's folders by the catalog's fold, in the picker's
 * order (by format, then more rows, then the folder), where a song repeats
 * across them (the same resolved disc and name, never a track number, which
 * the scanner takes from a file's name too), else one edition of every row.
 * Each has its format, the one most of its rows share; its words (its folder's
 * name where another reads the same, the end of its path that tells it apart
 * where the names match too); its stat line's numbers (an SACD image counted
 * once); and its rows' heading discs (tag, else disc folder, else 1, where any
 * of its rows has either).
 */
function albumEditions(tracks) {
  const by = new Map();
  const seen = new Map();
  let repeats = false;
  for (const t of tracks) {
    const f = folderOf(t);
    const ed = by.get(f.folder) || by.set(f.folder, { folder: f.folder, rows: [], at: [] }).get(f.folder);
    ed.rows.push(t);
    ed.at.push(f);
    const song = songOf(t);
    if (!song) continue;
    const k = `${t.disc || (f.disc ?? 1)}\n${song}`;
    if (!seen.has(k)) seen.set(k, f.folder);
    else if (seen.get(k) !== f.folder) repeats = true;
  }
  const eds = repeats ? [...by.values()] : [{ folder: "", rows: tracks, at: tracks.map(folderOf) }];
  for (const ed of eds) {
    const f = modal(ed.rows.map((t) => ({ name: formatOf(t), key: formatKey(t) })));
    ed.format = f?.name || "";
    ed.key = f?.key || [0, 0, 0];
    const disc = (t, i) => t.disc || (ed.at[i].disc ?? 1);
    const marked = ed.rows.some((t, i) => t.disc || ed.at[i].disc !== null);
    ed.discOf = new Map(ed.rows.map((t, i) => [t, marked ? disc(t, i) : null]));
    const sizes = new Map(ed.rows.map((t) => [imageOf(t.path) || t.path, t.sizeBytes || 0]));
    ed.stats = { discCount: new Set(ed.rows.map(disc)).size, trackCount: ed.rows.length,
      duration: ed.rows.reduce((s, t) => s + (t.duration || 0), 0), sizeBytes: [...sizes.values()].reduce((s, n) => s + n, 0) };
  }
  eds.sort((a, b) => cmpKeys(a.key, b.key) || b.rows.length - a.rows.length || folderOrder(a, b));
  for (const ed of eds) {
    const twins = eds.filter((o) => o.format === ed.format && o.rows.length === ed.rows.length);
    const segs = ed.folder.split("/");
    let part = "";
    for (let j = 1; twins.length > 1 && !part && j <= segs.length; j++) {
      const tail = segs.slice(-j).join("/");
      if (j === segs.length || twins.every((o) => o === ed || !`/${o.folder}`.endsWith(`/${tail}`))) part = tail;
    }
    ed.label = [ed.format, ed.rows.length, part].filter((x) => x !== "").join(" · ");
    ed.name = [ed.format, plural(ed.rows.length, "track"), part].filter(Boolean).join(", ");
  }
  return eds;
}

/**
 * bestFor is the edition the output chosen plays best, which an album opens
 * on, compared term by term: whether any of its rows plays there, the
 * key most of its playing rows share (rankFor; its format's where none plays),
 * how many play, how many rows it has, then its folder.
 */
function bestFor(eds, output) {
  const key = (ed) => {
    const ranks = ed.rows.map((t) => rankFor(t, output)).filter(Boolean);
    const top = ranks.length ? modal(ranks.map((k) => ({ name: k.join(), key: k }))).key : ed.key;
    return [ranks.length ? 1 : 0, ...top, ranks.length, ed.rows.length];
  };
  return eds.map((ed) => ({ ed, k: key(ed) })).sort((x, y) => cmpKeys(x.k, y.k) || folderOrder(x.ed, y.ed))[0].ed;
}

// The edition an album page shows: one slot for the page's life, keyed by the
// album and the output, as detailTabs' tab memory is, so a redraw keeps it and
// another album, another output or a reload shows the default.
const editionShown = { key: "", folder: "" };

// An output change shows the default wherever it is made: the output's own
// subscription (output.js's subscribe, which listen turns into boot.js's
// redraw) lets the slot go at each change of the output in effect.
let watched = null;
function watchOutput() {
  const o = currentOutput();
  if (!o || o === watched) return;
  watched = o;
  let last = chosenOutput();
  o.subscribe(() => {
    if (currentOutput() !== o) return;
    if (chosenOutput() !== last) editionShown.key = "";
    last = chosenOutput();
  });
}

// What the bridge's player's control takes a request (handlers_player_control.go),
// a KiB left to the rest of the body: an edition goes as its paths (its album's
// id is every edition's), and one past it is refused here, in words of its own,
// on the toolbar, a title (its list) and a row's menu (its path); an album sent
// by its id keeps its toolbar, its rows held to the same bounds.
const SCOPE_WORDS = "This edition is more than the bridge's player takes in one request (20,000 tracks of " +
  "4,096 bytes a path, 8 MiB in all): choose this browser under Output to play it, or add the tracks you want from their rows.";
const ROW_WORDS = "A row's title here sends more than the bridge's player takes in one request (20,000 tracks of " +
  "4,096 bytes a path, 8 MiB in all): play the album with Play, or add the tracks you want from their rows.";
const PATH_WORDS = "Its path is longer than the 4,096 bytes the bridge's player takes";
const fitsAPath = (p) => !!p && utf8.encode(p).length <= 4096;
function fitsTheBridge(rows) {
  const paths = rows.map((t) => t.path || "");
  return paths.length <= 20000 && paths.every(fitsAPath) && utf8.encode(JSON.stringify(paths)).length + 1024 <= 8 << 20;
}

/**
 * The edition picker: the word Edition and a button an edition ("DSD64 · 13",
 * named "DSD64, 13 tracks"), built once a render, so a pick moves aria-pressed
 * alone and the pressed option keeps the focus. The buttons stand in one
 * enclosure (CON025), each a target of its own 8px from the next, the word
 * outside it.
 */
function editionPicker(eds, onPick) {
  const options = el("div", { class: "edition-options" });
  const bar = el("div", { class: "edition-picker", attrs: { role: "group", "aria-labelledby": "edition-word" } },
    el("span", { class: "edition-word", text: "Edition", attrs: { id: "edition-word" } }), options);
  for (const ed of eds) {
    ed.button = el("button", { class: "edition-btn", text: ed.label, attrs: { type: "button", "aria-label": ed.name }, on: { click: () => onPick(ed) } });
    options.appendChild(ed.button);
  }
  return bar;
}

export async function renderAlbum(view, ctx) {
  const { id, gen, setToolbar, setCrumb, trail } = ctx;
  // Captured BEFORE any await. The album fetch is abort-guarded, but the
  // source-name lookup behind the crumb root is MEMOISED — after its
  // first resolution it is not a request at all, so abortReads cannot
  // reach it and a superseded render would sail past to write its crumb
  // over the page that replaced it.
  const at = gen();
  // The album's Delete request, if one is out, is this render's to show; an
  // answer kept for a render before this one goes.
  const out = trashing.get(id);
  if (out?.said) trashing.delete(id);
  else if (out) out.at = at;
  watchOutput();
  setToolbar(null);
  clear(view);
  view.appendChild(spinner());
  let d;
  try {
    d = await api.album(id);
  } catch (e) {
    if (isAborted(e) || overtaken(ctx, at)) return;
    clear(view);
    view.appendChild(errorState(e));
    return;
  }
  clear(view);
  const a = d.album;
  const art = coverURL(a, 500);

  // Structural, not a record of how the reader got here: an album is
  // reachable from the grid, an artist, a genre, a playlist and search,
  // so "where you came from" is a different answer every time and is
  // not in the URL. The artist chain is true from every one of those
  // routes and is the only up-link the page has — the .detail-artist
  // line below is the same destination, but it reads as a byline, not
  // as a way out.
  //
  // A provenance trail (?from=..., or a stack in history.state) was
  // considered and left out: it makes the URL unshareable and the same
  // page render differently for two readers, and Back already answers
  // the literal question.
  const albumName = a.title || "Unknown album";
  // The artist chain is the structural fallback, not the first choice:
  // an album opened from a composer or a genre belongs, for the reader,
  // to the list they were just in. The artist stays one click away as the
  // byline beside the cover either way.
  const structural = a.artistId
    ? [scopedRoot(CRUMB_ROOTS.artists),
       { label: a.albumArtist || "Unknown artist", href: scopedHref(`/artist/${a.artistId}`) }]
    : [scopedRoot(CRUMB_ROOTS.albums)];
  const crumbChain = await sourceRootedCrumbs(trail, structural);
  // Nor once an operator page has replaced this one, which moves no
  // generation (B1021): the page must still be this route's.
  if (gen() !== at || !owned(ctx)) return;
  setCrumb(crumbs(crumbChain, albumName));
  // The heading names the album, the way every other detail page names
  // its subject. It used to stay the generic word "Album", which left the
  // page with no heading of its own and put a category label between the
  // trail and the title beside the cover.
  setAxisTitle(albumName);

  // An album in editions (B1023) shows the slot's, else the best the output
  // plays; a mixed album's source names are read once, so a pick never waits.
  const output = chosenOutput();
  const slot = `${id}\n${output}`;
  const eds = albumEditions(d.tracks);
  // An album shown whole goes to the bridge's player by its id; one in
  // editions, or one whose catalog counts tracks the page does not show (a
  // row deleted or suppressed since the catalog was built, which the id would
  // still expand to), as the paths it shows.
  const byId = eds.length === 1 && a.trackCount === d.tracks.length;
  const names = eds.some((e) => albumSourceIDs(e.rows).length > 1) ? await api.sourceNames().catch(() => null) : null;
  // Nor, past the names, a page its route no longer owns: it subscribes, keeps
  // an edition and paints nothing there (B1021).
  if (gen() !== at || !owned(ctx)) return;

  // A row that played here at render and no longer does (a source the
  // browser confirmed it cannot decode) redraws the album, once a failure.
  let live = [];
  let off = null;
  off = audio.subscribe(() => {
    const lost = gen() === at && live.some((t) => !playFor(t, "browser").playable);
    if (gen() === at && !lost) return;
    off?.();
    if (lost && failures() > redrawnFor) {
      redrawnFor = failures();
      rerenderView();
    }
  });

  // A pick repaints these in place from the album fetched, the picker kept.
  // Each is a box of its own, which a phone's head lays out by its class
  // (CON025): the stat line beside the cover, the editions and the parts (the
  // count line, the row of controls) across the head under it.
  const statBox = el("div", { class: "album-stats" });
  const pickerBox = el("div", { class: "album-editions" });
  const partsBox = el("div", { class: "album-parts" });
  const tracksBox = el("div");
  let shown = null;
  let actions = null;
  // Delete is appended ASYNCHRONOUSLY and only when the operator has turned
  // it on, so a bridge without it renders exactly the toolbar it did before.
  // Deleting moves the files to the library's trash rather than unlinking
  // them, which is why the confirm can be a plain one: it is recoverable, and
  // the Library page is where the space is actually reclaimed. It is the
  // album's, made once a render (deleteButton), and each paint moves it into
  // its row.
  let del = null;
  // So are its heart and its "Add to playlist…" (B2040), which adds what its
  // list shows: the edition's songs, or those of the source chosen alone.
  let listed = [];
  const mine = albumButtons(a, () => listed.map((t) => t.path));
  const paint = () => {
    const ed = shown;
    live = ed.rows.filter((t) => playFor(t, "browser").playable);
    for (const e of eds) e.button?.setAttribute("aria-pressed", String(e === ed));
    clear(statBox);
    statBox.appendChild(albumStatLine(a, byId ? null : ed));
    const note = unplayableNote(ed.rows);
    const scope = byId ? { album: id } : {};
    actions = el("div", { class: "detail-actions" },
      el("button", { class: "btn btn-primary", text: "Play", on: { click: () => playOn(scope, ed.rows, 0, art) } }),
      shuffleButton(ed.rows, art),
      el("button", { class: "btn", text: "Add to queue", on: { click: () => addOn(scope, ed.rows, art) } }));
    // Where no row plays on the output chosen, the three are disabled, the
    // count line saying why (B1021): a Play that can start nothing still asked
    // the start's barrier of the bridge.
    if (!ed.rows.some((t) => playFor(t, chosenOutput()).playable)) {
      for (const b of [...actions.children]) {
        setDisabled(b, true);
        if (note) b.setAttribute("aria-describedby", note.getAttribute("id"));
      }
    }
    const over = chosenOutput() === "bridge" && !fitsTheBridge(ed.rows)
      ? el("p", { class: "muted small", text: byId ? ROW_WORDS : SCOPE_WORDS, attrs: { id: "album-scope" } }) : null;
    if (over && !byId) for (const b of [actions.children[0], actions.children[2]]) {
      setDisabled(b, true);
      b.setAttribute("aria-describedby", [b.getAttribute("aria-describedby"), "album-scope"].filter(Boolean).join(" "));
    }
    for (const n of [...mine, del]) if (n) actions.appendChild(n);
    clear(partsBox);
    for (const n of [note, over, actions]) if (n) partsBox.appendChild(n);
    clear(tracksBox);
    tracksBox.appendChild(albumTracksPanel(ed.rows, art, names, ed.discOf, (rows) => { listed = rows; }));
  };
  const setup = () => {
    shown = (editionShown.key === slot && eds.find((e) => e.folder === editionShown.folder)) || bestFor(eds, output);
    Object.assign(editionShown, { key: slot, folder: shown.folder });
    clear(pickerBox);
    if (eds.length > 1) pickerBox.appendChild(editionPicker(eds, (ed) => {
      // A pick on a page another route or render has replaced paints nothing.
      if (gen() !== at || ed === shown) return;
      shown = ed;
      editionShown.folder = ed.folder;
      paint();
    }));
  };
  setup();
  paint();
  if (d.tracks.some((t) => t?.path && !t.routed && !imageOf(t.path))) api.settings().then((cfg) => {
    if (!cfg?.allowDelete || gen() !== at) return;
    del = deleteButton(id, d.tracks, a.title, eds, gen);
    if (del) actions.appendChild(del);
  }, () => {});

  // The album's head has a class of its own beside the layout the artist's
  // and a collection's heads share, so a phone's layout of it moves no other
  // head (CON025).
  view.appendChild(el("div", { class: "detail detail-album" },
    el("div", { class: "detail-art" }, cover(art, a.title)),
    el("div", { class: "detail-head" },
      // No title here: setAxisTitle above has put it in the page heading,
      // and rendering it again beside the cover printed the album name
      // twice — the same reason renderCollectionDetail dropped its own.
      link(`/artist/${a.artistId}`, { class: "detail-artist", text: a.albumArtist || "" }),
      statBox,
      pickerBox,
      partsBox,
      d.booklet ? bookletLink(d.booklet) : null)));

  // Tracks, About and Variants are TABS rather than a stack. Stacked,
  // the About card and the variant panel together pushed the first
  // track most of a screen down — on a one-track album with nothing to
  // generate, entirely below the fold. Both are things the reader asks
  // for deliberately; the track list is what they came for.
  //
  // Nothing is lost by hiding the coverage: the album tile in the grid
  // carries its variant badge, and each track row carries its own
  // marks, so "does this have CarPlay copies" is still answerable from
  // the default tab.
  //
  // The variant panel's onChanged callback is the DELETE path's
  // refresh: deletion is synchronous, so its numbers are already true
  // when the response lands. Generation deliberately does not use it —
  // see variants.js. A tray save redraws the panel in place instead, from
  // `refresh` (a fresh summary) while `alive` says this route is still the
  // current one.
  const variants = variantPanel(d.variants, { albumIds: [id] }, rerenderView, {
    plain: true,
    // A tray save redraws the panel in place from a fresh summary, so the
    // tray, its "Saved." and the reader's focus stay (variantPanel).
    refresh: async () => (await api.album(id))?.variants,
    alive: () => gen() === at,
  });
  appendIf(view, detailTabs(`album:${id}`, [
    // An empty track list is a truthy <ol>, so detailTabs would keep the
    // tab and open on a blank panel. Say what happened instead: a row
    // deleted between the catalog build and this fetch is the realistic
    // way to get here, and "no tracks" is the useful thing to know.
    {
      id: "tracks", label: "Tracks",
      panel: d.tracks.length
        ? tracksBox
        : emptyState("No tracks here",
            "This album's files are gone from the library — a rescan will remove it."),
    },
    { id: "about", label: "About", panel: aboutBlock(d.release, { plain: true }) },
    { id: "variants", label: "Variants", panel: variants },
  ]));

  // Generation IS asynchronous, so the numbers just rendered are a
  // snapshot of a moving target. app.js re-broadcasts the pool's
  // progress from the console's existing SSE stream; re-rendering on it
  // is what keeps the bars from sitting stale until a manual reload.
  // Only worth hooking when there is a panel to refresh — a bridge that
  // sent no summary would otherwise re-render the whole page for
  // numbers it never showed.
  if (variants) onVariantChange(rerenderView);
}

/** appendChild that tolerates a null child. */
function appendIf(parent, node) {
  if (node) parent.appendChild(node);
}

/**
 * Re-run the current view in place.
 *
 * Dispatched through the shell's rerender event rather than calling
 * renderAlbum directly: route() owns the generation counter that
 * invalidates an in-flight render, and a direct call would paint over a
 * view the user has already navigated away from.
 */
function rerenderView() {
  window.dispatchEvent(new CustomEvent("player:rerender"));
}

/**
 * The stat line under an album title.
 *
 * Deliberately does NOT repeat the album artist: it is the link on the
 * line directly above, and spending the first slot on a duplicate pushed
 * out the detail nobody else shows. The DTO has carried rateHz, bits and
 * discCount all along — they were simply never rendered, so the page
 * said "Hi-Res" where it could say "FLAC 96/24".
 *
 * An album in editions states the edition shown (ed), with the album's year.
 */
function albumStatLine(a, ed = null) {
  const s = ed ? ed.stats : a;
  const parts = [];
  if (a.year) parts.push(String(a.year));
  if (s.discCount > 1) parts.push(plural(s.discCount, "disc"));
  parts.push(plural(s.trackCount, "track"));
  const dur = totalDuration(s.duration);
  if (dur) parts.push(dur);

  // Size joins the line rather than the chip: it is a fact about the
  // files, like the track count, not a claim about their quality.
  const size = bytes(s.sizeBytes);
  if (size) parts.push(size);

  const line = el("p", { class: "detail-stats muted small", text: parts.join(" · ") });
  // Format rides as a chip rather than more grey text: it is the one
  // fact on this line a listener actually scans for.
  const fmt = ed ? ed.format : albumFormatLabel(a);
  if (fmt) line.appendChild(chip(fmt, "chip-quality"));
  return line;
}

/**
 * "FLAC 96/24" for an album, falling back to the coarse quality tier.
 *
 * formatChip() in format.js answers the same question for a TRACK; an
 * album has no codec of its own, so this reads the geometry the fold
 * already voted on and only falls back to the tier ("Hi-Res", "CD") when
 * the album mixes formats or carries no geometry at all.
 */
function albumFormatLabel(a) {
  const tier = qualityLabel(a.quality);
  if (Array.isArray(a.qualities) && a.qualities.length > 1) return tier; // mixed — don't imply one
  if (!a.rateHz) return tier;
  const khz = (a.rateHz / 1000).toFixed(a.rateHz % 1000 ? 1 : 0);
  const geometry = a.bits ? `${khz}/${a.bits}` : `${khz} kHz`;
  return tier ? `${tier} · ${geometry}` : geometry;
}

function bookletLink(booklet) {
  const href = bookletURL(booklet.mbid);
  return el("p", {},
    el("a", { class: "btn btn-quiet", text: "Booklet (PDF)",
      attrs: { href, target: "_blank", rel: "noopener" } }),
    booklet.state === "pending"
      ? el("span", { class: "muted small", text: " — downloading, try again shortly" })
      : null);
}

/**
 * @param {object} [opts]
 * @param {boolean} [opts.collection] - render as an ordered COLLECTION
 *   rather than an album: no disc headings, and rows numbered by their
 *   position in the list.
 *
 *   A playlist spanning six albums is not an album. Disc headings would
 *   punctuate it with "Disc 1" wherever a member happened to come from a
 *   multi-disc release, and album track numbers would run 3, 1, 8, 2 —
 *   both true of the underlying files and both meaningless here, where
 *   the ORDER is the thing the user chose.
 */
/**
 * An album's track list, with a source filter when the album spans more
 * than one place.
 *
 * A mixed album is an ordinary shape on a hybrid bridge — the same
 * release ripped locally AND present on an upstream — and until this the
 * page gave no sign of it: five rows, one track count, one modal quality
 * chip, and nothing to say that two of them live somewhere that can go
 * offline.
 *
 * The list is NOT filtered to the source you browsed in. An album is one
 * release, and showing two of its five tracks because of how you arrived
 * would read as tracks missing rather than as a filter.
 *
 * Its caller reads the names, once a render (B1023); discOf is each row's disc,
 * and each list it draws holds what its rows send to the bridge's player's bounds.
 * `showing` is told the rows of each list it draws.
 */
function albumTracksPanel(tracks, art, names, discOf, showing) {
  const bound = true;
  const ids = albumSourceIDs(tracks);
  // The split is real whether or not we can name the halves; without names
  // there is nothing useful to label them with, so fall back to the plain list
  // rather than to "Unknown source" twice.
  if (ids.length < 2 || !names) {
    showing(tracks);
    return trackList(tracks, art, { discOf, bound });
  }

  const box = el("div");
  let current = "";
  const paint = () => {
    clear(box);
    box.appendChild(sourceFilterBar(ids, names, current, (v) => {
      current = v;
      paint();
    }));
    const shown = current
      ? tracks.filter((t) => (t.sourceId || LOCAL_SOURCE_ID) === current)
      : tracks;
    showing(shown);
    // The per-track chip earns its cell only in the combined view: inside
    // a filtered one every row has the same answer, which the button
    // above already gives.
    box.appendChild(trackList(shown, art, current ? { discOf, bound } : { sourceNames: names, discOf, bound }));
  };
  paint();
  return box;
}

/**
 * Where one track of a mixed album lives.
 *
 * Only ever rendered when the album actually spans sources: on a
 * single-source album every row would carry the same chip, which is
 * wallpaper rather than information — the same reasoning that keeps the
 * variant marks off tracks with nothing to say.
 *
 * Absence of `sourceId` means the filesystem. That is what keeps the
 * field off every row of a pure-filesystem library, where the answer is
 * never in question.
 */
function sourceChip(t, names) {
  const id = t.sourceId || LOCAL_SOURCE_ID;
  const name = names.get(id);
  return name ? chip(name, "chip-quiet") : null;
}

// The facet id of the bridge's own filesystem, mirroring
// librarycat.LocalSourceID. A track carries no sourceId when it is local,
// so this is what absence resolves to.
const LOCAL_SOURCE_ID = "local";

/**
 * The distinct sources an album's tracks come from, in a stable order.
 *
 * Derived from the TRACKS rather than from the album, because those are
 * the rows actually on screen: hydrateTracks drops anything deleted or
 * newly duplicate-suppressed since the catalog snapshot, and a chip
 * describing a row that is not there would be worse than none.
 */
function albumSourceIDs(tracks) {
  const seen = [];
  for (const t of tracks || []) {
    const id = t.sourceId || LOCAL_SOURCE_ID;
    if (!seen.includes(id)) seen.push(id);
  }
  return seen;
}

/**
 * The per-source filter shown above a mixed album's track list.
 *
 * "All" stays first and is the default, because an album is one release
 * and playing it whole is the ordinary thing to want — a page that opened
 * on a filtered subset would read as an album with missing tracks. The
 * per-source views answer the other question: which of these can this
 * bridge play on its own, and which need the upstream to be up.
 */
function sourceFilterBar(ids, names, current, onPick) {
  const bar = el("div", { class: "source-filter", attrs: { role: "group",
    "aria-label": "Filter tracks by source" } });
  const opts = [["", "All"], ...ids.map((id) => [id, names.get(id) || "Unknown source"])];
  for (const [value, label] of opts) {
    const b = el("button", {
      class: `source-filter-btn${value === current ? " active" : ""}`,
      text: label, attrs: { type: "button", "aria-pressed": String(value === current) },
      on: { click: () => onPick(value) },
    });
    bar.appendChild(b);
  }
  return bar;
}

function trackList(tracks, albumArt, opts = {}) {
  const list = el("ol", { class: "tracks" });
  // The list a title sends, held once a list to the bridge's player's bounds
  // where the album page asks (B1023).
  const rowOpts = opts.bound && chosenOutput() === "bridge" ? { ...opts, fits: fitsTheBridge(tracks) } : opts;
  let disc = null;
  tracks.forEach((t, i) => {
    // An album's page gives each row its heading disc, an untagged row's too.
    const d = opts.discOf ? opts.discOf.get(t) ?? null : t.disc || null;
    if (!opts.collection && d !== null && d !== disc) {
      disc = d;
      list.appendChild(el("li", { class: "track-disc", text: `Disc ${disc}` }));
    }
    list.appendChild(trackRow(t, i, tracks, albumArt, rowOpts));
  });
  songMenus(list, albumArt, (more) => tracks[[...list.querySelectorAll(".track-more")].indexOf(more)]);
  // Every list, not just the album page's: the row that is playing is
  // worth marking wherever a track list is rendered, and binding here is
  // what makes that true without each of the six callers remembering to.
  bindTrackMarks(list, tracks);
  return list;
}

/** The button of a song's menu (B2040): a character, no icon, and no listener of its own. */
const moreButton = (t) => el("button", { class: "track-more", text: "⋯",
  attrs: { type: "button", "aria-label": `More for ${t.title || t.path}`, "aria-haspopup": "dialog" } });

// songMenus opens a list's songs' menus: one listener for every row's "⋯", since
// a list can hold tens of thousands. songOf is the song a button stands for.
function songMenus(list, albumArt, songOf) {
  list.addEventListener("click", (ev) => {
    const more = ev.target.closest(".track-more");
    if (!more) return;
    const t = songOf(more);
    openSongMenu(more, {
      track: t, title: t.title || t.path, artist: t.artist, paths: () => [t.path],
      add: () => addOn({}, [t], albumArt), why: () => noQueue(t),
    });
  });
}

/** Why the output chosen can't take one song into its queue, in the row's own words, or "". */
function noQueue(t) {
  const output = chosenOutput();
  const pf = playFor(t, output);
  if (!pf.playable) return pf.chip;
  return output === "bridge" && !fitsAPath(t.path) ? PATH_WORDS : "";
}

function trackRow(t, i, all, albumArt, opts = {}) {
  const output = chosenOutput();
  const pf = playFor(t, output);
  const playable = pf.playable;
  const row = el("li", { class: `track${playable ? "" : " track-unplayable"}` });
  const num = opts.collection ? i + 1 : (t.track || i + 1);
  // The digit is wrapped so the now-playing mark can cover it without
  // covering the cell — see trackmarks.js, which injects that mark into
  // this cell rather than every row carrying one. At most one row is ever
  // marked, and a playlist list can hold tens of thousands of rows, each
  // of which would otherwise pay for an <svg><use> and the shadow tree it
  // instantiates.
  //
  // Into the NUMBER's cell, note, and not a cell of its own: .tracks
  // declares a fixed subgrid column count and
  // TestTrackSubgridColumnsMatchTheRow holds trackRow to it, so a tenth
  // append here would shift every column past it — the regression the
  // column comment in player.css records, where a whole album rendered
  // its last cells on lines of their own.
  row.appendChild(el("span", { class: "track-num" },
    el("span", { class: "track-n", text: String(num) })));
  // A title whose list is past the bridge's bounds sends nothing, the album
  // page's words saying why.
  const sends = playable && opts.fits !== false;
  const title = el("button", {
    class: "track-title", text: t.title || t.path,
    attrs: sends ? {} : { "aria-disabled": "true", "aria-describedby": playable ? "album-scope" : "why-" + i },
  });
  if (sends) {
    title.addEventListener("click", () => playOn({}, all, i, albumArt));
  }
  // A favorite's heart shares the title's cell and is no part of the button
  // that plays the song, or of its name.
  row.appendChild(el("span", { class: "track-name" }, title, t.favorite ? heartMark() : null));
  // The reason cell is ALWAYS appended, empty for a playable track, so
  // every row has the same number of cells. That is what lets the list
  // share one grid (see .track's subgrid rule) — with a conditional cell
  // the 7-child rows would auto-place their metadata into the 8-child
  // rows' columns and nothing would line up. The wrapper carries no chip
  // styling of its own; the chip goes inside it only when there is one.
  //
  // An empty one does NOT simply vanish under the shared grid: the reason
  // column is `auto`, so once any row carries a chip every row reserves
  // that width — which is exactly what puts the following columns on a
  // common x. It costs nothing on an album where nothing is unplayable.
  // Where the columns are not shared (the no-subgrid fallback, and
  // mobile) the stylesheet hides it, because there it would only add a
  // gap.
  // With the bridge's player chosen a DSD row it plays reads its way here
  // ("DSD128, DoP"), a plain chip, and one it does not play reads why.
  row.appendChild(el("span", { class: "track-why" },
    !pf.chip ? null : el("span", {
      class: pf.why ? "chip chip-warn" : "chip", text: pf.chip, attrs: { id: "why-" + i },
    })));
  // Always appended, empty unless this album spans sources — the same
  // constant-cell rule .track-why documents above. A conditional cell
  // would put the 8-child rows' metadata in the 9-child rows' columns and
  // nothing below the title would line up.
  row.appendChild(el("span", { class: "track-src" },
    opts.sourceNames ? sourceChip(t, opts.sourceNames) : null));
  row.appendChild(el("span", { class: "track-meta", text: formatChip(t) }));
  row.appendChild(variantMarks(t));
  row.appendChild(el("span", { class: "track-size", text: bytes(t.sizeBytes) }));
  row.appendChild(el("span", { class: "track-dur", text: duration(t.duration) }));
  row.appendChild(moreButton(t));
  return row;
}

/**
 * The per-track variant marks.
 *
 * Two states are worth distinguishing and a third is not. A FRESH
 * variant is a copy that will actually be served; a STALE one is a copy
 * the serve path answers 410 for, so showing it as plain presence would
 * promise something that does not exist. "Absent" gets no mark at all —
 * a column of empty placeholders down a track list is noise, and the
 * album-level bar above already says how many are missing.
 *
 * A track that can never take a variant says so once, in place of the
 * marks, because a permanent impossibility is a different fact from a
 * gap someone could close.
 */
function variantMarks(t) {
  const wrap = el("span", { class: "track-variants" });
  const skip = variantSkipLabel(t.variantSkip);
  if (skip) {
    wrap.appendChild(el("span", {
      class: "track-variant-skip", text: "—", attrs: { title: skip },
    }));
    return wrap;
  }
  for (const v of t.variants || []) {
    const label = variantKindLabel(v.kind);
    wrap.appendChild(el("span", {
      class: `track-variant${v.fresh ? "" : " track-variant-stale"}`,
      text: label,
      attrs: { title: variantMarkTitle(v, label) },
    }));
  }
  return wrap;
}

/** The tooltip on a variant mark: what it is, or why it will not serve. */
function variantMarkTitle(v, label) {
  if (!v.fresh) {
    return `${label} copy is out of date — the source changed after it was made`;
  }
  const parts = [label, variantGeometry(v), bytes(v.sizeBytes)].filter(Boolean);
  return parts.length > 1 ? `${parts[0]} ${parts.slice(1).join(" · ")}` : parts[0];
}

function variantGeometry(v) {
  if (!v.rateHz) return "";
  const khz = (v.rateHz / 1000).toFixed(v.rateHz % 1000 ? 1 : 0);
  return v.bits ? `${khz}/${v.bits}` : `${khz} kHz`;
}

// ---- Artists ----

export async function renderArtists(view, ctx) {
  ctx.setToolbar(null);
  const source = ctx.params.get("source") || "";
  await renderPagedList(view, ctx, {
    banner: sourceScopeBanner(source),
    fetchPage: (offset, limit, q) => api.artists({ source, q, offset, limit }),
    pick: (r) => r.artists,
    make: artistTile,
    containerClass: "grid grid-round",
    countNoun: "artist",
    emptyTitle: "No artists yet",
    filter: true,
  });
}

/**
 * A round artist tile.
 *
 * The image is a three-step cascade, because most libraries have a
 * portrait for only some artists and a grid of placeholder glyphs looks
 * broken rather than sparse:
 *   1. the cached portrait, when `hasImage` says one exists — asked for
 *      at 250 px, since these are small circles and the stored file is
 *      a full-size download;
 *   2. otherwise the artist's top album cover — carried as an artwork
 *      ref on the artist row, so coverURL() works on it unchanged;
 *   3. otherwise a monogram, which `cover()` already falls back to when
 *      the src is null.
 *
 * hasImage is what keeps step 1 from firing a request per artist and
 * eating a 404 for everyone without a portrait.
 */
function artistTile(a) {
  const src = a.hasImage && a.artistMBID
    ? artistImageURL(a.artistMBID, 250, a.imageVersion)
    : coverURL(a, 250);
  const tile = link(scopedHref(`/artist/${a.id}`), { class: "tile tile-round" },
    cover(src, a.name),
    el("div", { class: "tile-body" },
      el("span", { class: "tile-title", text: a.name }),
      el("span", { class: "tile-sub", text: plural(a.albumCount, "album") })));
  if (!src) tile.querySelector(".cover")?.setAttribute("data-monogram", monogram(a.name));
  return tile;
}

/**
 * Initials for the no-artwork fallback. Two letters at most, from the
 * first two words — enough to tell tiles apart at a glance without
 * turning the grid into a wall of text.
 */
function monogram(name) {
  return (name || "?").trim().split(/\s+/).slice(0, 2)
    .map((w) => [...w][0] || "").join("").toUpperCase() || "?";
}


export async function renderArtist(view, ctx) {
  const { id, gen, setToolbar, setCrumb, trail } = ctx;
  // See renderAlbum: captured before any await, because the memoised
  // source-name lookup is not reachable by abortReads.
  const at = gen();
  setToolbar(null);
  clear(view);
  view.appendChild(spinner());
  let d;
  try {
    d = await api.artist(id);
  } catch (e) {
    if (isAborted(e) || overtaken(ctx, at)) return;
    clear(view);
    view.appendChild(errorState(e));
    return;
  }
  clear(view);
  // Falls back for an EMPTY name, not an absent d.artist: the lines below
  // dereference it unconditionally, so optional chaining here would title
  // the page "Unknown artist" and then throw three lines later — hiding
  // the failure without preventing it. An empty name is the reachable
  // case, and it would leave the page with no heading at all.
  const artistName = d.artist.name || "Unknown artist";
  const artistCrumbs = await sourceRootedCrumbs(trail, [scopedRoot(CRUMB_ROOTS.artists)]);
  if (gen() !== at || !owned(ctx)) return;
  setCrumb(crumbs(artistCrumbs, artistName));
  setAxisTitle(artistName);
  const portrait = d.hasImage
    ? artistImageURL(d.artist.artistMBID, 500, d.artist.imageVersion)
    : null;
  view.appendChild(el("div", { class: "detail detail-artist-head" },
    el("div", { class: "detail-art detail-art-round" }, cover(portrait, d.artist.name)),
    el("div", { class: "detail-head" },
      // Named by the heading, like every other detail page.
      el("p", { class: "muted small",
        text: `${plural(d.artist.albumCount, "album")} · ${plural(d.artist.trackCount, "track")}` }))));
  // Same tab set as an album, one level up: the discography is what the
  // page is for, and a long bio plus a variant panel between the header
  // and the first cover is exactly the burial this replaced.
  //
  // No "Discography" heading inside the panel — the tab says Albums,
  // and a heading under it would be the same word twice.
  const grid = el("div", { class: "grid" });
  // An artist is where a bulk variant action actually belongs — "give
  // this whole discography CarPlay copies" is the request, and doing it
  // album by album is the tedium the Inspector's folder tree absorbed.
  const variants = variantPanel(d.variants, { artistId: id }, rerenderView, {
    plain: true,
    refresh: async () => (await api.artist(id))?.variants,
    alive: () => gen() === at,
  });
  const albums = d.albums.length
    ? grid
    : emptyState("No albums here",
        "This artist's files are gone from the library — a rescan will remove them.");
  appendIf(view, detailTabs(`artist:${id}`, [
    { id: "albums", label: "Albums", panel: albums },
    { id: "about", label: "About", panel: aboutBlock(d.about, { plain: true }) },
    { id: "variants", label: "Variants", panel: variants },
  ]));
  if (variants) onVariantChange(rerenderView);

  // chunkAppend, not a bare forEach: the artist detail returns the whole
  // discography unpaginated, so a prolific artist built every tile in
  // one synchronous pass and dropped frames doing it.
  //
  // After the grid is in the document, so the chunks land in a node the
  // reader can actually see fill. Skipped when the grid was replaced by
  // an empty state and is not in the document at all.
  if (albums === grid) chunkAppend(grid, d.albums, albumTile, ownedGen(ctx, gen));
}

// ---- Genres / Composers ----

export function renderGenres(view, ctx) {
  return renderAxis(view, ctx, api.genres, "genre", "No genres tagged",
    "Genre tags fill in as the library is scanned and enriched.");
}

export function renderComposers(view, ctx) {
  return renderAxis(view, ctx, api.composers, "composer", "No composers tagged",
    "Composer tags are read from the files; classical releases usually carry them.");
}

async function renderAxis(view, ctx, fetcher, kind, emptyTitle, emptyDetail) {
  ctx.setToolbar(null);
  const source = ctx.params.get("source") || "";
  await renderPagedList(view, ctx, {
    banner: sourceScopeBanner(source),
    fetchPage: (offset, limit, q) => fetcher({ source, q, offset, limit }),
    pick: (r) => r.entries,
    make: (e) => link(scopedHref(`/${kind}/${e.id}`), { class: "row" },
      el("span", { class: "row-title", text: e.name }),
      el("span", { class: "row-meta",
        text: `${plural(e.albumCount, "album")} · ${plural(e.trackCount, "track")}` })),
    countNoun: kind,
    emptyTitle, emptyDetail,
    filter: true,
  });
}

// Whether the page a view was routed for is still the page shown: its entry
// current and its view in the document (boot.js's ctx.owns). A caller that
// hands no check is its page's.
function owned(ctx) {
  return !ctx.owns || ctx.owns();
}

// The generation a chunked append (ui.js's chunkAppend) runs under, none
// that any matches once the page is no longer its route's: a frame queued
// before a boost to an operator page, which moves no generation, appends
// nothing to the page it left.
function ownedGen(ctx, gen) {
  return () => (owned(ctx) ? gen() : NaN);
}

// Whether a render asked under generation at has been overtaken, by a newer
// render of its entry or by a page its route no longer owns: its failure then
// paints nothing (B1021), and a folder's or a key's page draws no answer that
// comes then (B1840). A refined search keeps the entry and the view while
// route() moves the generation; a boost to an operator page moves none.
function overtaken(ctx, at) {
  return ctx.gen() !== at || !owned(ctx);
}

/**
 * One genre's or one composer's albums.
 *
 * `/genre/{id}` and `/composer/{id}` were registered server-side and
 * claimed by PLAYER_HEADS, but boot.js's route table had no case for
 * either — so both fell through to the album grid, unfiltered and
 * titled "Albums", with no sign of which genre had been clicked.
 *
 * Implemented as the album grid with the axis pinned rather than as a
 * separate view: the grid already has the paging, the toolbar and the
 * tile, and the only thing missing was the filter and a name for it.
 * The axis id is taken from the PATH, so it survives a sort change and
 * cannot be dropped by a toolbar rebuild.
 */
export async function renderAxisAlbums(view, ctx, kind) {
  const id = ctx.id;
  if (!id) return renderAlbums(view, ctx);
  const params = new URLSearchParams(ctx.params);
  params.set(kind, id);

  // Set before the label lookup, not after: the crumb is derivable from
  // the ROUTE alone, so it can be on screen while the name is still in
  // flight — and it survives the lookup failing, which is the case
  // where a way back matters most.
  const root = kind === "genre" ? CRUMB_ROOTS.genres : CRUMB_ROOTS.composers;
  const base = crumbAncestors(ctx.trail, [scopedRoot(root)]);
  ctx.setCrumb(crumbs(base));

  // The source root is a SECOND paint, not a delay on the first. Awaiting
  // the name before showing anything would have cost exactly the property
  // the comment above describes — a crumb on screen while a lookup is in
  // flight — and this one is a lookup too.
  const myGen = ctx.gen();
  let chain = base;
  const rooted = await sourceRootedCrumbs(ctx.trail, [scopedRoot(root)]);
  if (ctx.gen() !== myGen || !owned(ctx)) return;
  // Compared by LENGTH, not by reference: sourceRootedCrumbs builds its
  // own array from the same ancestors, so it is never the same object
  // even when it added nothing — and the only thing it can add is the one
  // prepended root.
  if (rooted.length !== base.length) {
    chain = rooted;
    ctx.setCrumb(crumbs(chain));
  }

  // The label lookup is a second round trip, so the route can change
  // under it. api.genres/api.composers share the "axis" key and so abort
  // each OTHER, but navigating to a DIFFERENT section does not — the
  // fetch completes and setAxisTitle would then stamp a genre name onto
  // whatever page the reader is now looking at. The generation counter
  // is what route() bumps on every navigation, so comparing it is the
  // reliable test rather than relying on which requests happen to share
  // a key. Nor does a boosted navigation to an operator page, which moves no
  // generation: the page must still be this route's (B1021).
  let label = "";
  try {
    const r = await (kind === "genre" ? api.genres({ limit: 200 }) : api.composers({ limit: 200 }));
    if (ctx.gen() !== myGen || !owned(ctx)) return;
    label = (r.entries || []).find((e) => e.id === id)?.name || "";
  } catch (e) {
    if (isAborted(e) || ctx.gen() !== myGen || !owned(ctx)) return;
    // A missing label costs a heading, never the albums — the grid below
    // is driven by the id, not the name.
    label = "";
  }
  if (label) {
    setAxisTitle(label);
    // Re-set now that the name is known, so the trail ends on the page the
    // reader is on. The ancestors-only form above stays as the immediate
    // paint and as the fallback when the lookup fails.
    ctx.setCrumb(crumbs(chain, label));
  }
  return renderAlbums(view, { ...ctx, params, scopeLabel: label });
}

/**
 * Retitle the page once the real name is known.
 *
 * Re-announces as well as retitling. route() announces the SECTION name
 * ("Folders", "Genre") because that is all it knows at dispatch time, so
 * without this a screen reader hears the same word on every folder in a
 * tree while the heading says something different each time — the one
 * reader who cannot see the crumb gets the least orientation.
 */
function setAxisTitle(label) {
  const h = document.getElementById("player-title");
  if (h) h.textContent = label;
  const base = document.title.split(" — ").slice(1).join(" — ");
  document.title = base ? `${label} — ${base}` : label;
  announce(label);
}

/**
 * The paged-list engine behind every browse view.
 *
 * Replaces a single `{limit: 200}` fetch that silently truncated at the
 * server's own cap — a library with more than 200 artists showed the
 * first 200 with no count line and no hint that the rest existed.
 *
 * `fetchPage(offset, limit, q)` returns the raw response; `pick` extracts
 * the items; `make` builds one node. `containerClass` chooses rows or a
 * grid, which is the only difference between the artist tiles and the
 * genre list.
 *
 * The list keeps the reader's place in its own history entry (B1021): its
 * measure, the first row below what is pinned over it (its rows'
 * scroll-margin-top), is what boot.js's writer records, and a list drawn on
 * the URL it was measured on restores it: the rows from its window's start
 * through that row, and on until the row can stand where it stood, in pages
 * of 200 at once, then one scroll. A list with no place starts at its top;
 * either way it is its page's one scroll writer. `filter` gives it a head
 * holding its name filter (the URL's q), which a change leaves in place,
 * its focus and caret too, while the count line, the rail and the rows
 * below it are drawn again. `whole` is a list its endpoint answers at once
 * from its first row, whatever the offset asked (Playlists, Smart Mixes):
 * its window always starts there, and its place's row is found by its id.
 * `variant` is what the list is drawn under that its URL does not say (the
 * albums' kept sort, B1276): its place restores only under the same.
 */
async function renderPagedList(view, ctx, opts) {
  const { gen } = ctx;
  const { fetchPage, pick, make, containerClass = "rows",
    emptyTitle, emptyDetail, emptyAction = null,
    countNoun = "", label = "", banner = null, filter = false, whole = false, variant = "" } = opts;
  const at = gen();
  const key = history.state?.key;
  let href = location.pathname + location.search;
  const typing = document.activeElement?.classList?.contains("list-filter");
  let q = filter ? (ctx.params.get("q") || "").trim() : "";

  clear(view);
  if (banner) view.appendChild(banner);
  let pause = 0;
  const field = filter ? filterField() : null;
  const body = el("div", { class: "list-body" }, spinner());
  view.appendChild(body);

  let start = 0; // the window's first offset: 0, a jump's or a place's
  let offset = 0;
  let total = 0;
  let loading = false;
  let disposeSentinel = null;
  let container = null;
  let ids = [];
  let snapshotAt = "";
  const sentinel = el("div", { class: "sentinel" });
  // The way back to the first row from a window that starts past it, whose
  // rows above come back by no scrolling: drawn with each body (paint).
  let top = null;

  // renderGen invalidates a fetch that was in flight when a jump reset
  // the list.
  //
  // Be precise about what this does and does not fix. The obvious
  // hazard — a stale page appending into the freshly cleared container —
  // is ALREADY prevented, because getJSON aborts the previous request
  // under the same key and every fetchPage here happens to use one. It
  // is not reproducible: four rapid jumps against a build with this
  // guard removed still rendered exactly the last bucket.
  //
  // What the counter buys is that the protection stops being
  // INCIDENTAL. renderPagedList accepts an arbitrary fetchPage and does
  // not require a keyed request, so the day one is added without a key
  // the abort quietly stops covering it. And the abort never covered
  // `loading` at all: the superseded call's `finally` clears it while
  // the jump's own fetch is still running, which lets the sentinel start
  // a third page. That part is a real ordering defect today.
  //
  // And a load answered after a boosted navigation to an operator page, which
  // replaces <main> and pushes its own entry with no route, is stale too: it
  // must neither page on nor scroll the page that replaced the list's. Nor
  // does a load or a page start once its route has moved on (`gone`): its
  // request would cancel the next page's under a key they share, a genre's
  // or a composer's name and the axis lists' pages both being "axis".
  let renderGen = 0;
  const gone = () => gen() !== at || !owned(ctx);
  const stale = (mine) => mine !== renderGen || gone();
  const listGen = ownedGen(ctx, () => `${gen()}:${renderGen}`);
  // The filter's commits so far: a body's callbacks (its rail's letters, its
  // Back to the top, its Try again, its Clear) act only while no commit has
  // come since it was drawn, so none drawn for the old q acts while the new
  // q's rows are still on their way.
  let commits = 0;
  const whileDrawn = (fn) => {
    const drawn = commits;
    return (...a) => { if (drawn === commits) fn(...a); };
  };
  // A finger holds the rail (`holding`, from its scrub's first jump to its
  // lift, a filter's commit or a repaint): every jump meanwhile, a key's, a
  // mouse's and Back to the top's too, fixes the list's height (`pin`) until
  // that lift, once the last jump's rows are in (`landed`), so the rail stays
  // where the jump found it whether the rows that land are shorter or taller.
  // The scrub's own jumps (`held`) write no place as they land; its lift
  // writes the place of its last jump while that jump's load is the latest
  // (`heldGen`), once its rows stand (B1021), where a drag across the rail
  // wrote one a letter, past WebKit's rate of history writes. A key's jump, a
  // mouse's and Back to the top write theirs as they land. The lift also
  // completes the scroll of the latest jump, whatever made it, that the held
  // height stopped short of the pinned edge, while that jump's rows stand and
  // the window is where it left it (`jumpY`), and writes the place it reaches.
  let held = false;
  let holding = false;
  let heldGen = 0;
  let landed = true;
  let jumpY = null; // the scroll the latest load left, while that load is a jump whose rows stand
  let rail = null; // the rail paint drew, whose scrub a filter's commit ends
  // A jump's hold on the list's height: a minimum, the rows aligned to its
  // start (a grid stretches its rows to fill one), and while a finger holds,
  // a maximum, the rows past it clipped; let go whole.
  const pin = (h) => Object.assign(container.style, { minHeight: h, alignContent: "start", maxHeight: holding ? h : "", overflow: holding ? "clip" : "" });
  const unpin = () => { if (container) Object.assign(container.style, { minHeight: "", maxHeight: "", overflow: "", alignContent: "" }); };
  const pinned = () => parseFloat(getComputedStyle(container).scrollMarginTop) || 0;
  const countText = () => (label ? `${plural(total, countNoun)} in ${label}` : plural(total, countNoun));
  const stopPaging = () => {
    if (disposeSentinel) { disposeSentinel(); disposeSentinel = null; }
    sentinel.remove();
  };
  const append = (items, atOnce) => {
    ids.push(...items.map((i) => i.id));
    if (atOnce) for (const i of items) container.appendChild(make(i));
    else chunkAppend(container, items, make, listGen);
    landed = true;
    if (!holding) unpin();
  };
  // A place's row: by its id where the window holds it and the catalog was
  // rebuilt since it was measured, or the list is whole (whose window an
  // earlier build re-based past its first row); else by its offset in the
  // window it was measured in. And where the window's scroll puts it, its
  // delta below the pinned edge.
  const rowOf = (place) => {
    const i = (whole || place.snapshotAt !== snapshotAt) && ids.includes(place.anchorId)
      ? ids.indexOf(place.anchorId) : place.anchor - (whole ? place.start : start);
    return container.children[Math.min(i, container.children.length - 1)];
  };
  const placeTop = (place, row) => window.scrollY + row.getBoundingClientRect().top - pinned() - place.delta;
  const reachable = (place, row = rowOf(place)) =>
    !!row && document.documentElement.scrollHeight - window.innerHeight >= placeTop(place, row);

  // The first row whose bottom is below what is pinned over the list: its
  // offset and id, and its top less that edge.
  const measure = () => {
    if (!container?.isConnected) return null;
    const rows = container.children;
    const edge = pinned();
    let lo = 0;
    for (let hi = rows.length; lo < hi;) {
      const m = (lo + hi) >> 1;
      if (rows[m].getBoundingClientRect().bottom > edge) hi = m;
      else lo = m + 1;
    }
    return { href, start, anchor: start + lo, anchorId: ids[lo] ?? null,
      delta: rows[lo] ? rows[lo].getBoundingClientRect().top - edge : 0, snapshotAt, variant };
  };

  // A fresh window's count line, rail and rows, below the head. The banner
  // and the head stay on the EMPTY view too: "no albums here" with no sign
  // of an active filter reads as a broken library rather than a narrow view.
  function paint(r) {
    clear(body);
    total = r.total ?? (pick(r) || []).length;
    snapshotAt = r.snapshotAt || "";
    if (total === 0) {
      body.appendChild(q ? noMatch() : emptyState(emptyTitle, emptyDetail, emptyAction));
      return;
    }
    if (countNoun) body.appendChild(el("p", { class: "muted small", text: countText() }));
    // The rail takes no scrub once a filter has committed (its rows still to
    // come), whose commit ends one at once, or once the route has moved on,
    // which ends one at its next move.
    held = holding = false;
    const drawn = commits;
    rail = indexRail(r.buckets, whileDrawn((b, scrub) => { held = !!scrub; if (scrub) holding = true; void load(b.offset, null, "jump"); if (scrub) heldGen = renderGen; }), r.rail, {
      live: () => drawn === commits && !gone(),
      lift: whileDrawn(() => {
        held = holding = false;
        const own = jumpY !== null && window.scrollY === jumpY;
        if (landed) unpin();
        const done = own && !!container?.isConnected && !gone() && container.getBoundingClientRect().top - pinned() >= 1;
        if (done) container.scrollIntoView({ block: "start", behavior: "auto" });
        if (!gone() && (heldGen === renderGen || done)) ctx.savePlace?.();
      }),
    });
    if (rail) body.appendChild(rail);
    top = el("button", { class: "btn btn-quiet", text: "Back to the top",
      attrs: { type: "button", hidden: true }, on: { click: whileDrawn(() => { held = false; void load(0, null, "jump"); }) } });
    container = el("div", { class: containerClass });
    for (const n of [top, container, sentinel]) body.appendChild(n);
  }

  // A jump is a RESET, not an append. page() appends into the existing
  // container, so jumping to "S" (offset 240) while the reader has only
  // scrolled through offset 40 would splice 240 straight after 40 — one
  // list, two discontiguous alphabets, and a sentinel that then pages on
  // from the wrong place. So: tear down the observer, drop the nodes,
  // reset the cursor, and rebuild from the new offset, the rail kept.
  //
  // load draws the window from `from`: a jump's rows, or a fresh window
  // through a place's row, scrolled to it, else to the page's top ("top")
  // or, where the reader is past the list's top, to the list's ("keep").
  // The list is measurable (boot.js's ready) only once a load's rows stand:
  // never across its fetches, nor after one that failed or was superseded.
  async function load(from, place, mode) {
    if (gone()) return;
    const mine = ++renderGen;
    jumpY = null;
    stopPaging();
    ctx.listed?.(false);
    loading = true;
    start = offset = from;
    ids = [];
    if (mode === "jump" && container) {
      // Its height kept until its rows land and any scrub that jumped has
      // lifted, fixed while that scrub holds the rail: emptied, the list
      // shortened the page, and a short window's sticky rail stood 87px lower
      // under a finger held on it, which then read the letter above; rows
      // taller than the window, landing under it, moved the rail back up as far.
      pin(`${container.getBoundingClientRect().height}px`);
      landed = false;
      clear(container);
    } else container = null;
    try {
      // A window past the first row asks the first page for the rail and
      // the total the server sends there alone.
      const head = !container && from > 0 ? await fetchPage(0, 1, q) : null;
      if (stale(mine)) return;
      for (;;) {
        const r = await fetchPage(offset, place ? 200 : PAGE, q);
        if (stale(mine)) return;
        if (!container) paint(head || r);
        if (!container) return;
        const items = pick(r) || [];
        append(items, !!place);
        offset += items.length;
        if (!place || !items.length || offset >= total || (offset > place.anchor && reachable(place))) break;
      }
    } catch (e) {
      if (isAborted(e) || stale(mine)) return;
      clear(body);
      container = null;
      // A refused request (the server's 400, a q past its bound) would be
      // refused again: the field above is the way on, not Try again.
      body.appendChild(errorState(e, e.status === 400 ? null : whileDrawn(() => void load(from, place, mode))));
      return;
    } finally {
      // Only the CURRENT generation may release the flag: a superseded
      // page clearing it would let the sentinel fire while the jump's
      // own fetch is still in flight.
      if (mine === renderGen) loading = false;
    }
    top.hidden = start === 0;
    const row = place && rowOf(place);
    if (row) window.scrollTo({ top: placeTop(place, row) });
    else if (mode === "jump" || (mode === "keep" && container.getBoundingClientRect().top < pinned())) {
      container.scrollIntoView({ block: "start", behavior: "auto" });
    } else if (mode === "top") window.scrollTo({ top: 0 });
    if (mode === "jump") jumpY = window.scrollY;
    // Armed once the rows stand, so its first answer pages on from them; put
    // back below them first, since a jump keeps its container and paints
    // nothing, and stopPaging took the sentinel out.
    if (offset < total) {
      body.appendChild(sentinel);
      disposeSentinel = onVisible(sentinel, () => { if (offset < total) void page(); });
    } else sentinel.remove();
    ctx.listed?.(true);
    if (mode !== "top" && !(mode === "jump" && held)) ctx.savePlace?.();
  }

  async function page() {
    if (loading || gone()) return;
    loading = true;
    const mine = renderGen;
    try {
      const r = await fetchPage(offset, PAGE, q);
      if (stale(mine)) return;
      const items = pick(r) || [];
      append(items, false);
      offset += items.length;
      // A page that returns nothing would otherwise leave the sentinel
      // armed and spin: stop on a short page as well as a full one.
      if (items.length === 0 || offset >= total) stopPaging();
    } catch (e) {
      if (isAborted(e) || stale(mine)) return;
      clear(body);
      container = null;
      body.appendChild(errorState(e, whileDrawn(() => void load(start, null, "keep"))));
    } finally {
      if (mine === renderGen) loading = false;
    }
  }

  // The name filter: the page-top search's pause, which belongs to this
  // list's route and entry and, once either has moved on, writes and fetches
  // nothing; Enter commits at once, Escape clears. A change writes q into the
  // list's own entry, no new one, and draws the list below the head again.
  function filterField() {
    const noun = `${countNoun}s`;
    const input = el("input", { class: "list-filter",
      attrs: { type: "search", "aria-label": `Filter ${noun}`, placeholder: `Filter ${noun}` } });
    input.value = q;
    input.addEventListener("input", () => { clearTimeout(pause); pause = setTimeout(commit, 400); });
    input.addEventListener("keydown", (e) => {
      if (e.key === "Escape") input.value = "";
      if (e.key === "Enter" || e.key === "Escape") void commit();
    });
    view.appendChild(el("div", { class: "list-head" }, input));
    if (typing) input.focus();
    return input;
  }

  async function commit() {
    clearTimeout(pause);
    if (gen() !== at || history.state?.key !== key) return;
    const next = field.value.trim();
    if (next === q) return;
    q = next;
    const u = new URL(location.href);
    if (q) u.searchParams.set("q", q);
    else u.searchParams.delete("q");
    const { place: _, ...s } = history.state;
    history.replaceState(s, "", u);
    // The entry's URL has moved: a crumb whose trail recorded the old one
    // must not go back to it, whatever this load answers; and the source
    // banner's way out keeps the filter the URL now holds.
    ctx.moved?.();
    commits += 1;
    // The old rail's scrub ends now, and the finger's hold with it, and a
    // jump's pin once its rows are in; one whose rows are to come keeps it.
    rail?.retire();
    held = holding = false;
    if (landed) unpin();
    const out = banner?.querySelector?.(".scope-clear");
    if (out) {
      const all = new URL(u);
      all.searchParams.delete("source");
      out.setAttribute("href", all.pathname + all.search);
    }
    href = u.pathname + u.search;
    const mine = renderGen + 1;
    await load(0, null, "keep");
    if (mine === renderGen && gen() === at) announce(total ? countText() : `No ${countNoun}s match “${q}”`);
  }

  // Its Clear, once the route has moved on, empties and focuses nothing.
  function noMatch() {
    const box = emptyState(`No ${countNoun}s match “${q}”`);
    box.appendChild(el("button", { class: "btn", text: "Clear", attrs: { type: "button" },
      on: { click: whileDrawn(() => { if (gone()) return; field.value = ""; void commit(); field.focus(); }) } }));
    return box;
  }

  ctx.listing?.(measure);
  const saved = history.state?.place;
  const place = saved?.href === href && (saved.variant || "") === variant &&
    [saved.start, saved.anchor, saved.delta].every(Number.isFinite) ? saved : null;
  // Up to 1,000 rows of a window are restored; past them it starts again at
  // the page that holds the place's row. A whole list starts at its first
  // row, whatever start its place names.
  let from = place && !whole ? place.start : 0;
  if (place && !whole && place.anchor - from > 1000) from = place.anchor - ((place.anchor - from) % PAGE);
  await load(from, place, "top");
}

// ---- Favorites / Playlists / Mixes / Folders / Search ----

/**
 * Hearted albums and hearted tracks, as two tabs.
 *
 * This used to be two stacked lists of unclickable grey text — the
 * stored backup document printed verbatim, which is the operator's
 * question, not a listener's. Now the albums ARE albums (the same tile
 * as the grid, opening the same page) and the tracks are a playable
 * queue, because both resolve server-side through the same catalog the
 * rest of the player reads.
 *
 * Tabs rather than a stack for the reason the album page has them: a
 * long album grid pushed every hearted track off the bottom of the
 * screen, and the two are answers to different questions asked one at a
 * time.
 */
export async function renderFavorites(view, ctx) {
  const { gen, setToolbar } = ctx;
  const at = gen();
  setToolbar(null);
  clear(view);
  view.appendChild(spinner());
  let r;
  try {
    r = await api.favorites();
  } catch (e) {
    if (isAborted(e) || overtaken(ctx, at)) return;
    clear(view);
    view.appendChild(errorState(e));
    return;
  }
  clear(view);
  const albums = r.albums || [];
  const tracks = r.tracks || [];
  const lostAlbums = r.unresolvedAlbums || 0;
  const lostTracks = r.unresolvedTracks || 0;
  // BEFORE the empty-state branch below, not after the tabs. A stored
  // document whose every entry is foreign or deleted returns early, and
  // that is exactly the state where "backed up by X, 3 months ago" does
  // the most work — it is what tells the reader the hearts are real and
  // simply belong somewhere else. (CodeRabbit on PR #763.)
  appendIf(view, collectionProvenance(r));

  // Nothing hearted at all is a different state from nothing that
  // RESOLVES here: the first is a setup hint, the second means the
  // hearts belong to another source and no amount of setup on this
  // bridge will show them.
  if (!albums.length && !tracks.length) {
    view.appendChild(r.stored && (lostAlbums || lostTracks)
      ? emptyState("Nothing hearted from this library",
          `${plural(lostAlbums + lostTracks, "favorite")} came from another bridge, ` +
          "a device's own files, or something removed since — none of them live here.")
      : emptyState("No favorites yet",
          "Hearts sync from the 1-bit app when a device backs them up to this bridge" +
          (saves() ? ", and a song's menu or an album's page adds them here." : ".")));
    return;
  }

  const grid = el("div", { class: "grid" });
  // The provenance line is already in place above (and above the tabs,
  // not inside one: it describes the whole stored document, and
  // repeating it on both tabs would say the same thing twice while
  // implying the two halves were pushed separately).
  appendIf(view, detailTabs("favorites", [
    {
      id: "albums", label: `Albums (${albums.length})`,
      panel: albums.length
        ? withUnresolved(grid, lostAlbums, "album")
        : (lostAlbums ? unresolvedOnly(lostAlbums, "album") : null),
    },
    {
      id: "tracks", label: `Tracks (${tracks.length})`,
      panel: tracks.length
        ? favoriteTracksPanel(tracks, lostTracks)
        : (lostTracks ? unresolvedOnly(lostTracks, "track") : null),
    },
  ]));

  // After the grid is in the document, so the reader watches it fill —
  // and only when it actually got there, since a tab whose panel was
  // replaced by the unresolved notice never holds it.
  if (albums.length) chunkAppend(grid, albums, albumTile, ownedGen(ctx, gen));
}

/**
 * The three shapes a tab takes when some hearts belong somewhere else.
 *
 * They are said out loud rather than dropped, for the same reason the
 * collection detail reports its own unresolved members: the operator's
 * Favorites panel counts every entry, so a page that quietly shows
 * fewer disagrees with it in a way that reads as a bug.
 *
 * withUnresolved is the tab that HAS content — a note above it.
 * unresolvedOnly is the tab that has none, where the count is the whole
 * answer and needs to explain itself rather than read as "empty".
 * unresolvedNote is the line they share.
 */
function withUnresolved(node, lost, noun) {
  if (!lost) return node;
  return el("div", {}, unresolvedNote(lost, noun), node);
}

function unresolvedOnly(lost, noun) {
  return emptyState(`No hearted ${noun}s from this library`,
    `${plural(lost, noun)} came from another bridge, a device's own files, ` +
    "or something removed since.");
}

function unresolvedNote(lost, noun) {
  return el("p", { class: "muted small", text:
    `${plural(lost, noun)} not shown — from another bridge, or removed since.` });
}

/**
 * The tracks tab: transport, then the list.
 *
 * albumArt is deliberately null. The queue carries ONE cover and
 * favorites span the library, so any choice would be the wrong cover
 * for all but one track — the now-playing bar shows none rather than a
 * confident lie, exactly as it does for a playlist with no cover.
 */
function favoriteTracksPanel(tracks, lost) {
  const box = el("div", {}, collectionActions(tracks, null));
  if (lost) box.appendChild(unresolvedNote(lost, "track"));
  // Numbered by position with no disc headings: favorites are an
  // ordered set drawn from many albums, which is exactly what
  // `collection` means here.
  box.appendChild(trackList(tracks, null, { collection: true }));
  return box;
}

export async function renderPlaylists(view, ctx) {
  ctx.setToolbar(null);
  await renderPagedList(view, ctx, {
    fetchPage: (offset, limit, q) => api.playlists({ q }),
    pick: (r) => r.collections || [],
    // Subtitle computed here rather than server-side: it is one line of
    // presentation over two fields the response already carries, and
    // baking it into the DTO would make the same string the mix grid's
    // real subtitle (a family's description) shares a field with.
    make: (c) => collectionTile({ ...c, subtitle: playlistSubtitle(c) },
      `/playlist/${c.id}`, "playlist"),
    containerClass: "grid",
    countNoun: "playlist",
    filter: true,
    whole: true,
    emptyTitle: "No playlists yet",
    emptyDetail: "Playlists appear here when a paired device has playlist backup switched on" +
      (saves() ? ", or when you make one from a song's menu." : "."),
    // The banner slot, not a section appended after the grid — and that
    // is the whole point. renderPagedList paints the banner on the EMPTY
    // view too, and "every playlist was just deleted" is exactly the
    // state where the grid is empty and the restore panel is the only
    // thing on the page worth reading.
    banner: deletedPlaylistsPanel(),
  });
}

/**
 * "Recently deleted", with an undo.
 *
 * DELETE /v1/playlists/{id} writes a tombstone and keeps every item row for
 * 30 days, so nothing is gone yet — but until this panel the only way back
 * was an UPDATE against the live database. On 2026-09-20 a freshly
 * paired phone replayed a queued delete and sent 17 DELETEs in 26
 * seconds; the bridge did exactly what the contract says and the
 * operator had no button.
 *
 * Returned SYNCHRONOUSLY and filled later, the sourceScopeBanner idiom:
 * the grid must never wait on this read to paint. It starts `hidden`, so
 * the common case — nothing deleted — costs no layout at all and the
 * panel appears only when it has something to say.
 *
 * A FAILED read does get a retry, unlike the scope banner. The state that
 * matters is the one this panel exists for: every playlist deleted, the
 * grid showing "No playlists yet", and nothing on the page saying
 * anything was ever there. Staying silent then is the page telling the
 * reader their library was never backed up (CodeRabbit on #942). An
 * ABORT is not a failure — the reader navigated away — and stays silent.
 *
 * No generation guard beyond that. A reader who navigates away leaves
 * this node detached, and filling a detached node paints nothing.
 */
function deletedPlaylistsPanel() {
  const box = el("div", { class: "deleted-panel", attrs: { hidden: true } });
  void loadDeletedPlaylists(box);
  return box;
}

async function loadDeletedPlaylists(box, notice = "") {
  try {
    const r = await api.deletedPlaylists();
    clear(box);
    // Re-hide before filling: a RETRY that succeeds with nothing deleted
    // would otherwise leave the error state's reveal behind as an empty
    // bordered box. fillDeletedPlaylists reveals it only when it has rows.
    box.setAttribute("hidden", "");
    notice = sayNotRestored(box, notice);
    fillDeletedPlaylists(box, r);
  } catch (e) {
    if (isAborted(e)) return;
    clear(box);
    notice = sayNotRestored(box, notice);
    box.append(
      el("p", { class: "muted small deleted-note",
        text: "Could not check for deleted playlists." }),
      el("button", {
        class: "btn btn-quiet", text: "Try again",
        on: { click: () => void loadDeletedPlaylists(box, notice) },
      }));
    box.removeAttribute("hidden");
  }
}

// What a Restore did not bring back, and why: said by the next panel whose
// read ends, since the redraw takes the panel its button was in. Two Restores
// can be under way at once, and the second one's redraw ends the first one's
// read, so the words add up until a panel has said them.
let restoreNotice = "";

/** Say notice, or that, at the top of box, and answer it for a Try again to keep. */
function sayNotRestored(box, notice) {
  const said = notice || restoreNotice;
  restoreNotice = "";
  if (said) {
    box.append(el("p", { class: "small deleted-note", text: said }));
    box.removeAttribute("hidden");
  }
  return said;
}

function fillDeletedPlaylists(box, r) {
  const rows = r?.deleted || [];
  if (!rows.length) return;

  const head = el("div", { class: "deleted-head" },
    el("h2", { class: "deleted-title", text: "Recently deleted" }));
  const status = el("span", { class: "muted small", attrs: { role: "status" } });
  if (rows.length > 1) {
    head.appendChild(restoreButton(rows, `Restore all ${rows.length}`, status));
  }
  head.appendChild(status);

  const note = el("p", { class: "muted small deleted-note" },
    burstSentence(rows, r.burst) +
    " A deleted playlist stays here for 30 days; after that its name and " +
    "track list are erased from the bridge's database. A cover you " +
    "uploaded is not restored.");

  const list = el("ul", { class: "deleted-list" });
  for (const p of rows) list.appendChild(deletedRow(p, status));

  box.append(head, note, list);
  box.removeAttribute("hidden");
}

/**
 * The first line of the panel: a plain count, or the mass-delete sentence
 * when the server found a run worth calling one.
 *
 * `burst` is computed by manifest.LargestPlaylistDeleteRun from the same
 * window and threshold the bridge's own "playlist mass delete" WARN fires
 * on, over the whole `deleted_by` token. This used to be reconstructed
 * here from `deletedByPrefix` and pairwise gaps, which could not agree
 * with the journal even in principle — eight redacted characters are not
 * a device id, and a chain of gaps is not a fixed window, so one
 * interleaved delete from another device ended the run and the panel
 * said "3" where the log said 6 (CodeRabbit on #942). The predicate lives
 * server-side now and this only words it.
 */
function burstSentence(rows, burst) {
  if (!burst) {
    return `${plural(rows.length, "playlist")} deleted and not yet restored.`;
  }
  const who = burst.deviceName || (burst.devicePrefix ? `device ${burst.devicePrefix}` : "one device");
  // spanSec is truncated whole seconds, so a run inside one second is 0 —
  // said as such rather than rounded up into a measurement nobody made.
  const span = burst.spanSec >= 1 ? `within ${plural(burst.spanSec, "second")}` : "in under a second";
  return `${plural(burst.count, "playlist")} deleted by ${who} ${span} — ` +
    "usually a client replaying a queued delete.";
}

function deletedRow(p, status) {
  const by = p.deletedByName || (p.deletedByPrefix ? `device ${p.deletedByPrefix}` : "");
  const meta = [plural(p.trackCount ?? 0, "track"),
    timeAgo(p.deletedAt), by ? `by ${by}` : ""].filter(Boolean).join(" · ");
  return el("li", { class: "deleted-item" },
    el("div", { class: "deleted-item-text" },
      el("span", { class: "deleted-item-name", text: p.name || p.id }),
      el("span", { class: "muted small", text: meta })),
    restoreButton([p], "Restore", status));
}

/**
 * One Restore control, for a single row or for the whole panel.
 *
 * Sequential, not Promise.all: the console is one operator's loopback
 * session and seventeen concurrent writes against a store that
 * serialises every writer on one mutex buys nothing but a less legible
 * failure. A partial result is REPORTED rather than swallowed — "restored
 * 15 of 17" is the true thing — with the names it did not bring back and the
 * bridge's own words for why: one erased since this page was drawn (410
 * `erased`) is not in the list the re-render reads, so nothing else would say.
 *
 * Then route(), the regenerateAllButton idiom: a restored playlist has to
 * appear in the grid above and leave this panel, and re-running the route
 * is one honest refetch rather than two in-place mutations that can
 * disagree with the server. The words come after it: route() announces its
 * title, which would take their place in the live region.
 */
function restoreButton(rows, label, status) {
  const btn = el("button", { class: "btn btn-quiet", text: label });
  btn.addEventListener("click", async () => {
    setDisabled(btn, true);
    status.textContent = "Restoring…";
    let ok = 0;
    const refused = new Map(); // the bridge's words, to the names they are about
    for (const p of rows) {
      try {
        await api.restorePlaylist(p.id);
        ok++;
      } catch (e) {
        refused.set(e.message, [...(refused.get(e.message) || []), p.name || p.id]);
      }
    }
    let said = `Restored ${plural(ok, "playlist")}.`;
    if (refused.size) {
      said = [`Restored ${ok} of ${rows.length}.`,
        ...[...refused].map(([why, names]) => `Not restored: ${names.join(", ")}. ${why}`)].join(" ");
      restoreNotice = [restoreNotice, said].filter(Boolean).join(" ");
      status.textContent = said;
      setDisabled(btn, false);
    }
    await window.__player?.route?.();
    announce(said);
  });
  return btn;
}

export async function renderMixes(view, ctx) {
  // The toolbar is built ONCE per route and outlives a redraw. The gear's
  // tray holds a save's "Saved." and the focus, and a redraw that rebuilt
  // the toolbar would take both away. (The variant panel keeps its trays the
  // same way, in variants.js.) "Regenerate all" joins the bar, ahead of the
  // gear, when there are mixes to regenerate.
  const page = { view, ctx, bar: el("div", { class: "toolbar" }), gear: null, at: ctx.gen() };
  const built = mixesTray((field) => {
    // Only the Smart mixes switch decides what this page shows. Audio
    // analysis changes what the next regeneration can build, not what is
    // here now, and a redraw for it would repaint the same page.
    if (field === "smartPlaylistsEnabled") void drawMixes(page);
  });
  if (built) {
    page.gear = built.button;
    page.bar.appendChild(built.button);
  }
  ctx.setToolbar(built ? el("div", { class: "toolbar-stack" }, page.bar, built.tray) : page.bar);
  await drawMixes(page);
}

/**
 * Paint the mixes page from the server's answer: the grid while smart mixes
 * are switched on, "Smart mixes are off" while they are not, and "Regenerate
 * all" only where there is an engine to run.
 *
 * The switch comes from /api/player/mixes, which reads it per request. The
 * page seed carried it until 2026-09-28, read once per page load, so a save
 * in this page's own gear left "Smart mixes are off" beside "Saved.", and
 * the player's own navigation back here showed it again, until a reload
 * (backlog B35). The tray's onSaved calls this for that switch.
 *
 * `page.at` is the route this page was drawn for: a redraw a save starts
 * after the reader has moved on must not paint over the page they are on.
 */
async function drawMixes(page) {
  const { view, ctx, bar, gear, at } = page;
  if (ctx.gen() !== at) return;
  clear(view);
  view.appendChild(spinner());
  let r;
  try {
    r = await api.mixes();
  } catch (e) {
    if (isAborted(e) || overtaken(ctx, at)) return;
    clear(view);
    view.appendChild(errorState(e, () => { void drawMixes(page); }));
    return;
  }
  if (ctx.gen() !== at) return;
  // `!== false`: an answer that does not say reads as on, and the grid (or
  // its own empty state) is what the reader then sees.
  const on = r.enabled !== false;
  // Everything ahead of the gear is this draw's. The gear stays put, so a
  // redraw cannot move an element the reader is on.
  while (bar.firstChild && bar.firstChild !== gear) bar.removeChild(bar.firstChild);
  if (on) {
    for (const n of regenerateAllControls()) {
      if (gear) bar.insertBefore(n, gear);
      else bar.appendChild(n);
    }
  }
  if (!on) {
    clear(view);
    // The gear is the POINT of this state: the empty state used to name a
    // page in Settings and leave the reader to walk there. Unless the
    // control plane owns the switch: then the gear leaves it out, and
    // pointing at it would send the reader to nothing.
    view.appendChild(emptyState("Smart mixes are off", r.managed
      ? "They are generated from your listening history, and are switched off for this bridge."
      : "Turn them on with the gear above — they are generated from your listening history."));
    return;
  }
  // "Regenerate all" came from the retired /smartmixes page. It belongs
  // on the grid rather than on a mix: it runs the whole engine, and
  // every family's contents change at once.
  await renderPagedList(view, ctx, {
    fetchPage: () => Promise.resolve(r),
    pick: (d) => d.collections || [],
    make: (c) => collectionTile(c, `/mix/${c.id}`, "smartmix"),
    containerClass: "grid",
    countNoun: "mix",
    whole: true,
    emptyTitle: "No mixes generated yet",
    emptyDetail: "Mixes are rebuilt periodically once there is listening history to work from.",
  });
}

/**
 * The mixes page's feature tray, or null when app.js did not publish one.
 *
 * window.BridgeFeatureTray, not an import: the tray lives in app.js,
 * which is a deferred classic script — the same one-way window handshake
 * boot.js uses in the other direction for window.__player. Guarded,
 * because a missing app.js must cost the gear and not the grid.
 *
 * The caller puts the tray INSIDE the toolbar node rather than beside it,
 * because setToolbar clears only #player-toolbar: a sibling would survive
 * every route change and stack a copy per visit.
 */
function mixesTray(onSaved) {
  return window.BridgeFeatureTray?.build({
    title: "Smart mixes",
    blurb: "Auto-generated playlists — Heavy Rotation, Forgotten Favorites, " +
      "Auto Mix — rebuilt daily from what your devices have played.",
    rows: [
      {
        field: "smartPlaylistsEnabled", type: "switch", label: "Generate smart mixes",
      },
      {
        field: "analysisEnabled", type: "switch", label: "Audio analysis",
        hint: "Only the harmonic Auto Mix needs it. The history-based families " +
          "generate without it.",
      },
    ],
    link: { href: "/settings?tab=audio", text: "All audio settings →" },
    onSaved,
  }) || null;
}

/**
 * The mixes grid's one operator control, as the button and its status
 * line, for the caller to place ahead of the gear.
 *
 * A rebuild takes a while and changes every family, so the button
 * reports and then re-routes rather than mutating tiles in place —
 * there is no partial state worth painting.
 */
function regenerateAllControls() {
  const status = el("span", { class: "muted small", attrs: { role: "status" } });
  const btn = el("button", { class: "btn", text: "Regenerate all" });
  btn.addEventListener("click", async () => {
    setDisabled(btn, true);
    const was = btn.textContent;
    btn.textContent = "Regenerating…";
    status.textContent = "";
    try {
      const r = await api.regenerateMixes();
      status.textContent = r?.families != null
        ? `Rebuilt ${plural(r.families, "mix", "mixes")}.`
        : "Rebuilt.";
      await window.__player?.route?.();
    } catch (e) {
      status.textContent = e.message || "Could not regenerate.";
    } finally {
      setDisabled(btn, false);
      btn.textContent = was;
    }
  });
  return [btn, status];
}

/**
 * "12 tracks · 3d ago" for a playlist tile.
 *
 * The date is the bridge's RECEIPT time, not the client's own
 * last-modified stamp: the question a backup listing answers is "is
 * this device still syncing", and the answer has to be in the
 * bridge's own clock to be trustworthy.
 */
function playlistSubtitle(c) {
  return [plural(c.count ?? 0, "track"), timeAgo(c.updatedAt)].filter(Boolean).join(" · ");
}

/**
 * "Backed up by Arsenie's iPhone · 3d ago", or null.
 *
 * Null for a smart mix, which has no provenance to report — it is
 * generated here — so the shared detail renderer needs no flag: the
 * fields are simply absent and omitempty never put them on the wire.
 *
 * The token prefix rides the title attribute rather than the text. Two
 * devices can share a name ("iPhone") and the prefix is what the CLI
 * and every other console surface key on, so it has to stay
 * recoverable — but it is a hex string, and putting it in the line
 * would make the line about the identifier instead of the device.
 *
 * What this console wrote last (B2040) was changed here, backed up by nothing.
 */
function collectionProvenance(c) {
  const when = timeAgo(c.updatedAt);
  if (!c.deviceName && !c.deviceTokenPrefix && !when) return null;
  const who = c.deviceName || c.deviceTokenPrefix;
  const text = who
    ? `${who === "this console" ? "Changed on" : "Backed up by"} ${who}${when ? ` · ${when}` : ""}`
    : `Backed up ${when}`;
  const node = el("p", { class: "detail-provenance muted small", text });
  if (c.deviceTokenPrefix) node.title = c.deviceTokenPrefix;
  return node;
}

/**
 * The members that could not be turned into playable rows: a count, and
 * — when the server named them — the list behind a disclosure.
 *
 * Said out loud rather than hidden, because the count above includes
 * them and a silent discrepancy reads as a bug. Collapsed by default
 * because on a healthy playlist there is nothing here, and on an
 * unhealthy one the reader wants the number first and the names second.
 */
function unresolvedBlock(d) {
  const n = d.unresolved || 0;
  if (n <= 0) return null;
  const note = el("summary", { class: "muted small",
    text: `${plural(n, "track")} not in this library — from another bridge, or removed since.` });
  const items = d.unresolvedItems || [];
  if (!items.length) return el("p", { class: "muted small", text: note.textContent });

  const list = el("ol", { class: "unresolved-list" });
  for (const it of items) {
    list.appendChild(el("li", {},
      el("span", { class: "unresolved-pos", text: String((it.position ?? 0) + 1) }),
      el("span", { class: "unresolved-title", text: it.title || it.origin || "Unknown track" }),
      it.artist ? el("span", { class: "unresolved-artist", text: it.artist }) : null,
      chip(it.foreign ? "another source" : "missing", "chip-quiet")));
  }
  if (items.length < n) {
    list.appendChild(el("li", { class: "muted small",
      text: `…and ${n - items.length} more.` }));
  }
  return el("details", { class: "unresolved" }, note, list);
}

/**
 * A playlist or smart-mix tile.
 *
 * Artwork is a ladder, not a single source: an operator-uploaded cover
 * wins outright; otherwise a 2x2 mosaic of the collection's leading
 * DISTINCT album covers; otherwise a single cover when the collection
 * spans fewer than four albums; otherwise the empty-cover glyph. The
 * server has already dropped members with no artwork, so a quadrant is
 * never a hole.
 */
function collectionTile(c, href, scope) {
  return link(href, { class: "tile" },
    collectionArt(c, scope),
    el("div", { class: "tile-body" },
      el("span", { class: "tile-title", text: c.name || c.id }),
      el("span", { class: "tile-sub", text: c.subtitle || plural(c.count ?? 0, "track") }),
      c.outOfSeason ? el("span", { class: "tile-meta" }, chip("Out of season", "chip-quiet")) : null));
}

/**
 * Why a smart mix the 1-bit app is not shown now is still here, or null.
 *
 * The Christmas mix is served to the app from 1 December to 5 January
 * (UTC) alone, and generated all year, so the console lists it all year:
 * an operator can play it, regenerate it or give it a cover before its
 * season. The server marks it (outOfSeason); the page only words it.
 */
function seasonNote(c) {
  if (!c.outOfSeason) return null;
  return el("p", {
    class: "detail-provenance muted small",
    text: "Out of season. The 1-bit app shows this mix from 1 December to 5 January (UTC); " +
      "it is rebuilt with the others all year, so it is ready when the season opens.",
  });
}

function collectionArt(c, scope) {
  if (c.hasCover) return cover(collectionCoverURL(scope, c.id, c.coverVersion), c.name || "");
  const refs = Array.isArray(c.covers) ? c.covers : [];
  if (refs.length >= 4) {
    const box = el("div", { class: "cover cover-mosaic" });
    for (const ref of refs.slice(0, 4)) {
      box.appendChild(el("img", {
        attrs: { src: coverURL(ref, 250), alt: "", loading: "lazy", decoding: "async" },
      }));
    }
    return box;
  }
  return cover(refs.length ? coverURL(refs[0], 500) : null, c.name || "");
}

// ---- Playlist / mix detail ----

export async function renderPlaylistDetail(view, ctx) {
  await renderCollectionDetail(view, ctx, {
    fetch: () => api.playlist(ctx.id),
    scope: "playlist",
    root: CRUMB_ROOTS.playlists,
    // Cover only — a backed-up playlist has no server-side regenerate
    // or snapshot to offer. POST /api/playlists/{id}/cover has existed
    // since the covers work landed with no caller at all: the only UI
    // ever built was the smart-mix half, on a page that is now gone.
    actions: (c) => playlistActions(c),
  });
}

export async function renderMixDetail(view, ctx) {
  await renderCollectionDetail(view, ctx, {
    fetch: () => api.mix(ctx.id),
    scope: "smartmix",
    root: CRUMB_ROOTS.mixes,
    actions: mixActions,
  });
}

async function renderCollectionDetail(view, ctx, opts) {
  ctx.setToolbar(null);
  // Above the title, where a way back belongs. It used to be appended after
  // the Play / Shuffle / Add-to-queue row, which put a navigation link in the
  // middle of an action group — and on a smart mix, which has a SECOND action
  // row below (Regenerate / Save as playlist), it wrapped to a line of its own
  // and read as a third kind of button sandwiched between the two.
  const chain = crumbAncestors(ctx.trail, [opts.root]);
  ctx.setCrumb(crumbs(chain));
  const at = ctx.gen();
  clear(view);
  view.appendChild(spinner());
  let d;
  try {
    d = await opts.fetch();
  } catch (e) {
    if (isAborted(e) || overtaken(ctx, at)) return;
    clear(view);
    view.appendChild(errorState(e));
    return;
  }
  // Every route ends this request (abortReads); a boosted navigation to an
  // operator page ends none, so the page must still be this route's (B1021).
  if (!owned(ctx)) return;
  clear(view);
  const c = d.collection;
  const tracks = d.tracks || [];
  const name = c.name || c.id;
  setAxisTitle(name);
  // Re-set with the name now that it is known; the ancestors-only form
  // above was the immediate paint while the fetch was in flight.
  ctx.setCrumb(crumbs(chain, name));

  // The single URL, for the things that can only carry one: the
  // now-playing bar's queue art and the track rows' fallback.
  const art = c.hasCover
    ? collectionCoverURL(opts.scope, c.id, c.coverVersion)
    : (c.covers?.length ? coverURL(c.covers[0], 500) : null);

  const stats = [plural(c.count ?? tracks.length, "track"), totalDuration(
    tracks.reduce((n, t) => n + (t.duration || 0), 0))].filter(Boolean).join(" · ");

  // No title here: setAxisTitle above has already put this exact string in
  // the page's <h1>, and rendering it again beside the art printed the
  // collection name twice. Albums and artists now do the same — the
  // .detail-title class this note used to carve them out for is gone, and
  // every detail page names its subject in the heading.
  const head = el("div", { class: "detail-head" },
    c.subtitle ? el("p", { class: "detail-artist", text: c.subtitle }) : null,
    el("p", { class: "detail-stats muted small", text: stats }),
    seasonNote(c),
    collectionProvenance(c),
    unresolvedBlock(d),
    // A playlist travels to the bridge's player by its id, which the server
    // expands, however long it is (K5); a smart mix by its tracks.
    collectionActions(tracks, art, opts.scope === "playlist" ? { playlist: c.id } : {}));

  if (opts.actions) head.appendChild(opts.actions(c, view, ctx));

  // The BOX gets collectionArt, not `art` — the same ladder the tile in
  // the grid uses, mosaic and all. Rendering only covers[0] here meant a
  // playlist showed four covers on the way in and one on arrival, which
  // reads as the wrong page having loaded.
  view.appendChild(el("div", { class: "detail" },
    el("div", { class: "detail-art" }, collectionArt(c, opts.scope)), head));

  if (tracks.length) {
    view.appendChild(trackList(tracks, art, { collection: true }));
  } else {
    view.appendChild(emptyState("Nothing playable here",
      "None of this collection's tracks resolve to a file in this library."));
  }
}

function collectionActions(tracks, art, scope = {}) {
  // Playable for the output chosen: a DSD-only playlist has its Play with
  // the bridge's player chosen (§7.6).
  const output = chosenOutput();
  const playable = tracks.filter((t) => playFor(t, output).playable);
  const row = el("div", { class: "detail-actions" });
  if (!playable.length) return row;
  row.appendChild(el("button", {
    class: "btn btn-primary", text: "Play",
    on: { click: () => playOn(scope, tracks, 0, art) },
  }));
  row.appendChild(shuffleButton(tracks, art));
  row.appendChild(el("button", {
    class: "btn", text: "Add to queue",
    on: { click: () => addOn(scope, tracks, art) },
  }));
  return row;
}

/**
 * Regenerate / Save as playlist for a smart mix.
 *
 * Both call the EXISTING operator endpoints — no new backend. Feedback
 * is inline and the buttons disable while in flight, because regenerate
 * runs the whole engine and a second click would queue a second run.
 */
function mixActions(c, view, ctx) {
  const status = el("p", { class: "muted small", attrs: { role: "status" } });
  const box = el("div", { class: "detail-actions detail-actions-secondary" });

  const regen = el("button", { class: "btn btn-quiet", text: "Regenerate" });
  regen.addEventListener("click", async () => {
    setDisabled(regen, true);
    const was = regen.textContent;
    regen.textContent = "Regenerating…";
    status.textContent = "";
    try {
      const r = await api.regenerateMix(c.id);
      if (r?.removed) {
        status.textContent = "This mix no longer has enough to draw from and was removed.";
        return;
      }
      status.textContent = "Rebuilt.";
      await window.__player?.route?.();
    } catch (e) {
      status.textContent = e.message || "Could not regenerate.";
    } finally {
      setDisabled(regen, false);
      regen.textContent = was;
    }
  });
  box.appendChild(regen);

  const save = el("button", { class: "btn btn-quiet", text: "Save as playlist" });
  save.addEventListener("click", () => {
    if (box.querySelector(".save-form")) return;
    const input = el("input", {
      class: "toolbar-select save-name",
      attrs: { type: "text", value: c.name || c.id, "aria-label": "Playlist name" },
    });
    const confirm = el("button", { class: "btn btn-primary", text: "Save" });
    const form = el("form", { class: "save-form" }, input, confirm);
    form.addEventListener("submit", async (ev) => {
      ev.preventDefault();
      setDisabled(confirm, true);
      try {
        const r = await api.saveMixAsPlaylist(c.id, input.value.trim() || c.name);
        status.textContent = `Saved "${r?.name || input.value}" as a playlist.`;
        form.remove();
      } catch (e) {
        status.textContent = e.message || "Could not save.";
        setDisabled(confirm, false);
      }
    });
    box.appendChild(form);
    input.focus();
    input.select();
  });
  box.appendChild(save);
  box.appendChild(coverControl("smartmix", c, status));

  return el("div", {}, box, status);
}

/**
 * The playlist detail's secondary row: export, then a cover control.
 *
 * Export is the one thing the retired operator table did that had no
 * equivalent here, and it is the reason a backup listing exists at all
 * — a playlist you cannot get out of the bridge is not backed up in any
 * useful sense. Three formats, unchanged from that page: JSON (the
 * document verbatim), CSV (a spreadsheet), M3U8 (openable by a player
 * on the bridge host). A fourth button is the M3U8 with each track's
 * library path, relative to the library's root, as the iOS app's own
 * export writes it: saved at that root, it resolves for any player and
 * for the bridge's and the app's playlist-file imports. With several
 * roots each path starts with its root's name, so the file belongs beside
 * the root folders.
 *
 * location assignment, not fetch: the response carries
 * Content-Disposition, so it has to reach the browser's own download
 * path rather than a JS reader.
 */
function playlistActions(c) {
  const status = el("p", { class: "muted small", attrs: { role: "status" } });
  const box = el("div", { class: "detail-actions detail-actions-secondary" });
  box.appendChild(el("span", { class: "export-label muted small", text: "Export" }));
  for (const fmt of ["json", "csv", "m3u8"]) {
    box.appendChild(el("button", {
      class: "btn btn-quiet", text: fmt.toUpperCase(),
      on: { click: () => { location.href = playlistExportURL(c.id, fmt); } },
    }));
  }
  box.appendChild(el("button", {
    class: "btn btn-quiet", text: "M3U8 (RELATIVE)",
    attrs: { title: "Each track's path relative to the library. Save the file at the library's root; with several roots, beside the root folders, since each path starts with its root's name." },
    on: { click: () => { location.href = playlistExportURL(c.id, "m3u8", "relative"); } },
  }));
  box.appendChild(coverControl("playlist", c, status));
  return el("div", {}, box, status);
}

/**
 * Set / replace / remove an operator-uploaded cover.
 *
 * The file input is inside its <label>, visually hidden but NOT
 * `hidden`: [hidden] is display:none !important, which drops the input
 * from the tab order, and a <label> is not natively focusable — so the
 * upload would be unreachable by keyboard. The label paints the focus
 * ring via :focus-within. (Same reasoning as the retired page's control,
 * which learned it from a review.)
 *
 * Re-routes on success rather than swapping the <img> src: the page reads
 * its collection again and draws the new picture's address, which carries
 * its version, and a grid does when it is next opened. A queue started from
 * here keeps the address it began with, in the now-playing bar too, until
 * it is started again.
 */
function coverControl(scope, c, status) {
  const box = el("span", { class: "cover-control" });

  const input = el("input", {
    class: "sr-only",
    attrs: { type: "file", accept: "image/jpeg,image/png" },
  });
  const label = el("label", { class: "btn btn-quiet" },
    input, c.hasCover ? "Replace cover…" : "Set cover…");
  input.addEventListener("change", async () => {
    const file = input.files?.[0];
    if (!file) return;
    status.textContent = "Uploading…";
    try {
      await api.uploadCover(scope, c.id, await readAsDataURL(file));
      status.textContent = "Cover saved.";
      await window.__player?.route?.();
    } catch (e) {
      status.textContent = e.message || "Upload failed.";
    } finally {
      // Cleared unconditionally, so re-picking the SAME file fires
      // `change` again — without this a failed upload could not be
      // retried with the same image.
      input.value = "";
    }
  });
  box.appendChild(label);

  if (c.hasCover) {
    const remove = el("button", { class: "btn btn-quiet", text: "Remove cover" });
    remove.addEventListener("click", async () => {
      setDisabled(remove, true);
      status.textContent = "Removing…";
      try {
        await api.deleteCover(scope, c.id);
        status.textContent = "Cover removed.";
        await window.__player?.route?.();
      } catch (e) {
        setDisabled(remove, false);
        status.textContent = e.message || "Remove failed.";
      }
    });
    box.appendChild(remove);
  }
  return box;
}

/** Read a picked image as a data: URL, which is what the endpoint takes. */
function readAsDataURL(file) {
  return new Promise((resolve, reject) => {
    const fr = new FileReader();
    fr.onload = () => {
      // readAsDataURL always yields a string, but FileReader.result is
      // typed string | ArrayBuffer | null — and String(anArrayBuffer) is
      // "[object ArrayBuffer]", which would be POSTed as an image and
      // rejected by the server with a confusing message. Fail here, where
      // the cause is nameable.
      if (typeof fr.result !== "string") {
        reject(new Error("Could not read that file."));
        return;
      }
      resolve(fr.result);
    };
    fr.onerror = () => reject(new Error("Could not read that file."));
    fr.readAsDataURL(file);
  });
}

// ---- The library browser: a folder's level, a key's tracks (B1840) ----
//
// GET /api/library/browse answers 500 rows of each list, that list's whole
// count and, where the page was full, a cursor for the rows past it.

// The lists in the order a page draws them, every folder before every track:
// what the answer calls a list's rows, its count and its cursor, what a request
// calls that cursor, and how a row of it is made.
const BROWSE_LISTS = [
  { rows: "folders", total: "totalFolders", next: "nextFolderCursor", after: "afterFolder", make: folderRow },
  { rows: "tracks", total: "totalTracks", next: "nextTrackCursor", after: "afterTrack", make: browseTrackRow },
];

// The most rows the bridge answers in one page.
const BROWSE_MAX = 2000;

/**
 * How many rows a list shows, by its kind and its page, where that is more than
 * the first page: what the page's next draw asks for again. A folder's page is
 * drawn again each time generated variants land, every few seconds during a
 * batch, and on the way back from another page.
 *
 * In memory, as folderVariantsOpen is.
 */
const browseDepths = new Map();

/**
 * Draw a folder's level or a key: its head, then each list that has rows, or
 * `empty` where none has. `ask` requests an answer, api.browse's `more` its
 * argument, and `scope` names the page in browseDepths.
 *
 * It draws once, when every list is as deep as the reader had it: route()
 * restores the place right after, and its row has to be there by then.
 */
async function renderBrowse(view, ctx, { scope, ask, head, empty }) {
  const at = ctx.gen();
  const left = () => overtaken(ctx, at);
  clear(view);
  view.appendChild(spinner());
  let r;
  try {
    r = await ask();
  } catch (e) {
    if (isAborted(e) || left()) return;
    clear(view);
    view.appendChild(errorState(e));
    return;
  }
  // Before the lists ask for more, too: what a page the reader has left asked
  // for here would end the request of the page drawn since (getJSON's keys).
  if (left()) return;
  const lists = BROWSE_LISTS.map((kind) => browseList(kind, `${kind.rows} ${scope}`, ask, left));
  await Promise.all(lists.map((l) => l.open(r)));
  if (left()) return;
  clear(view);
  view.appendChild(head(r));
  const drawn = lists.map((l) => l.draw()).filter(Boolean);
  if (!drawn.length) view.appendChild(empty());
  drawn.forEach((n) => view.appendChild(n));
}

/**
 * One list of a browse page: its rows and, while the bridge has more of them, a
 * foot under them, Show more and how many of how many are shown. `key` is the
 * list's in browseDepths. `left` says whether the reader has left the page: an
 * answer that comes after that is not drawn, and no depth is kept of it.
 */
function browseList(kind, key, ask, left) {
  const rows = el("div", { class: "rows" });
  let first = 0; // how many the first page brought
  let total = 0;
  let next = "";
  const shown = () => rows.childElementCount;
  const more = () => next !== "" && shown() < total;

  // A page with no rows ends the list, and so does one whose cursor is the one
  // that asked for it: a name that is no UTF-8 reaches the browser with other
  // characters in it, and its cursor can bring the same page for ever.
  const take = (page, sent) => {
    const came = page[kind.rows] || [];
    came.forEach((x) => rows.appendChild(kind.make(x)));
    total = page[kind.total] || 0;
    next = came.length && page[kind.next] !== sent ? page[kind.next] || "" : "";
  };
  const load = async (limit) => {
    const sent = next;
    const page = await ask({ after: kind.after, cursor: sent, limit });
    if (!left()) take(page, sent);
  };
  const keepDepth = () => {
    if (shown() > first) browseDepths.set(key, shown());
    else browseDepths.delete(key);
  };

  const foot = () => {
    const id = `${kind.rows}-shown`;
    const count = el("span", { attrs: { id } });
    const note = el("span", { attrs: { role: "status" } });
    const button = el("button", { class: "btn", text: "Show more", attrs: { type: "button", "aria-describedby": id } });
    const box = el("div", { class: "detail-actions" }, button, el("span", { class: "detail-stats muted small" }, count, note));
    const say = () => { count.textContent = `${shown().toLocaleString("en")} of ${total.toLocaleString("en")} ${kind.rows}`; };
    say();
    button.addEventListener("click", async () => {
      const had = shown();
      let failed = "";
      setDisabled(button, true);
      note.textContent = "";
      try {
        await load();
      } catch (e) {
        failed = `Could not load more: ${e.message}`;
      }
      if (left()) return;
      keepDepth();
      say();
      note.textContent = failed;
      setDisabled(button, false);
      if (more()) return;
      // The button goes, and the focus it has, or setDisabled has just given it
      // back, goes to the first new row, or to the last where none came.
      const focused = document.activeElement === button;
      box.remove();
      if (!focused) return;
      const row = rows.children[Math.min(had, shown() - 1)];
      if (row.tagName !== "A") row.setAttribute("tabindex", "-1");
      row.focus({ preventScroll: true });
    });
    return box;
  };

  return {
    // open takes the page's first answer and then, in one request, the rest of
    // what the reader had open. Where that fails the first page stands, its
    // Show more under it.
    open: async (r) => {
      take(r);
      first = shown();
      const rest = (browseDepths.get(key) || 0) - first;
      if (rest > 0 && next) await load(Math.min(rest, BROWSE_MAX)).catch(() => {});
    },
    // draw is the list as the page shows it, null where it has no rows. The
    // rows lie in a list-body, as renderPagedList's do: there player.css gives
    // them their heights as they go in, and without those WebKit restores no
    // place.
    draw: () => {
      keepDepth();
      return shown() ? el("div", { class: "list-body" }, rows, more() ? foot() : null) : null;
    },
  };
}

export async function renderFolders(view, ctx) {
  const { params, setToolbar, setCrumb } = ctx;
  setToolbar(null);
  const path = params.get("path") || "";
  // Both derived from the path, so both are painted BEFORE the fetch:
  // they are the answer to "where am I", which is exactly the question a
  // reader has while the folder is still loading, and they stay correct
  // if it fails to load at all.
  //
  // The heading takes the leaf and the crumb takes its ancestors, so the
  // page names itself the way /genre/{id} and a playlist do rather than
  // sitting under a permanent "Folders". The full path used to be a grey
  // line under a lone "← Up" link, which said where you were but gave no
  // way to any level except one step up — on Artist/Album/Disc 03 that
  // meant clicking up twice to reach the artist.
  const segments = pathSegments(path);
  const leaf = segments.length ? segments[segments.length - 1] : "";
  setCrumb(crumbs(folderAncestors(path), leaf));
  if (leaf) setAxisTitle(leaf);

  await renderBrowse(view, ctx, {
    scope: `path=${path}`,
    ask: (more) => api.browse(path, more),
    // The whole node, not this page. The rollup is the only honest source
    // for a folder's totals — summing the returned page under-counts the
    // moment a node has more children than one page, which on a
    // 647-folder root meant showing half the library.
    head: (r) => folderSummary(r, path),
    empty: () => emptyState("Nothing here"),
  });
}

/**
 * A browse path split into its segments.
 *
 * Empty segments are dropped so a stray or doubled separator — which a
 * hand-edited URL can carry — cannot produce a blank crumb linking to a
 * path that differs from the one it was derived from.
 */
function pathSegments(path) {
  return (path || "").split("/").filter(Boolean);
}

/**
 * The ancestors of a browse path: the root, then every segment ABOVE
 * the current one, each linking to its own level.
 *
 * The leaf is excluded because it is the heading (see renderFolders).
 * At the root the whole trail is empty, so crumbs() returns null and the
 * slot collapses — "Folders › " above a heading that already says
 * Folders would be one word twice and a link to the page you are on.
 */
function folderAncestors(path) {
  const segments = pathSegments(path);
  if (!segments.length) return [];
  const trail = [CRUMB_ROOTS.folders];
  let prefix = "";
  for (const segment of segments.slice(0, -1)) {
    prefix = prefix ? `${prefix}/${segment}` : segment;
    trail.push({ label: segment, href: `/folders?path=${encodeURIComponent(prefix)}` });
  }
  return trail;
}

/**
 * The current folder's variant readout and actions.
 *
 * Folders are the one scope that IS a path prefix, so these act through
 * the folder form — which is also what makes the empty path work as
 * "the whole library", the bulk control that has no album or artist
 * equivalent.
 */
function folderSummary(r, path) {
  const total = r.subtreeTracks || 0;
  if (!total) return el("span");

  // `??`, not `||`. A missing denominator (the store failed) and a
  // genuine zero (nothing here is eligible) are different answers, and
  // `||` silently turns the second into the first — which would render
  // a folder full of finished work as a folder full of missing work.
  const summary = {
    upscale: {
      covered: r.subtreeUpscaled || 0,
      eligible: r.subtreeUpscaleEligible ?? total,
      exempt: Math.max(0, total - (r.subtreeUpscaleEligible ?? total)),
      stale: r.subtreeUpscaledStale || 0,
    },
    optimize: {
      covered: r.subtreeOptimized || 0,
      eligible: r.subtreeOptimizeEligible ?? total,
      exempt: Math.max(0, total - (r.subtreeOptimizeEligible ?? total)),
      stale: r.subtreeOptimizedStale || 0,
    },
    sourceBytes: r.subtreeSizeBytes || 0,
    variantBytes: 0,
    // The browse endpoint carries no feature/toolchain state, and
    // guessing would either hide working buttons or offer broken ones.
    // All three true means the panel renders its controls and lets the
    // endpoint answer — a 503 with a real message beats a disabled
    // button with an invented one. That includes the CarPlay switch,
    // which the album and artist summaries do carry.
    enabled: true,
    soxAvailable: true,
    optimizeActive: true,
  };
  const heading = el("p", { class: "muted small", text: tracksAndSize(total, r.subtreeSizeBytes) });
  const wrap = el("div", {}, heading);
  // Plain, because the disclosure below supplies the frame and the
  // label — the card chrome inside it would draw a box in a box under a
  // heading that already says "Variants".
  const panel = variantPanel(summary, { path }, rerenderView, { plain: true });
  if (panel) wrap.appendChild(variantDisclosure(summary, panel));
  onVariantChange(rerenderView);
  return wrap;
}

/**
 * Whether the folder view's variant panel is expanded.
 *
 * Remembering it at all is what makes the disclosure usable: the panel
 * re-renders whenever generated variants land (onVariantChange above),
 * so without this, pressing Generate would collapse the panel that
 * reported the result.
 *
 * NOT keyed on the folder path, so walking into a subfolder keeps it
 * open rather than making the reader re-open it at every level of the
 * tree — which is how it is used, one directory at a time.
 *
 * In memory, and deliberately NOT sessionStorage (suggested on review).
 * The player's own analogue, detailTabs' tabMemory, is in memory for the
 * same reason: a fresh load should open on the default, and here the
 * default — collapsed — is the whole point of the change. Persisting it
 * would mean an operator who once expanded the panel gets a screenful
 * of it back on every load thereafter, which is the state this replaced.
 * app.js persists the SETTINGS tab across reloads, but that is a
 * navigation position: losing it lands you somewhere you were not,
 * whereas losing this only re-collapses a tool that is one click away.
 */
let folderVariantsOpen = false;

/**
 * The folder view's variant panel, collapsed behind a summary line.
 *
 * Two coverage bars, four buttons, two notes and a totals line is most
 * of a screen, and on the Folders page it sat above the listing — so
 * browsing a tree meant scrolling past the same panel at every level to
 * reach the folders, which is what the page is for.
 *
 * Nothing is lost while it is closed: the summary carries both ratios,
 * and every folder row already shows its own coverage marks. Kinds with
 * nothing eligible are left out of the summary for the same reason
 * folderRow leaves them out of a row — "0 / 0" is noise that reads like
 * a problem.
 */
function variantDisclosure(summary, panel) {
  const line = el("span", { class: "variants-summary" });
  for (const key of COVERAGE_KINDS) {
    const c = summary[key];
    if (!c || !c.eligible) continue;
    line.appendChild(coverageMark(key, c.covered, c.eligible));
  }
  const box = el("details", { class: "variants variants-disclosure" });
  box.open = folderVariantsOpen;
  box.appendChild(el("summary", { class: "variants-summary-row" },
    el("span", { class: "variants-head", text: "Variants" }), line));
  box.appendChild(panel);
  box.addEventListener("toggle", () => { folderVariantsOpen = box.open; });
  return box;
}

/**
 * One "Hi-res 3/12" coverage mark.
 *
 * Shared by the folder rows and the folder's own summary line so the two
 * can't drift in label, order or the done state — the summary is a
 * roll-up of exactly what the rows below it say.
 */
function coverageMark(kind, covered, eligible) {
  return el("span", {
    class: `row-cov${covered >= eligible ? " row-cov-done" : ""}`,
    text: `${variantKindLabel(kind)} ${covered}/${eligible}`,
    attrs: { "data-kind": kind },
  });
}

/** "12 tracks · 1.2 GB", dropping the size when there isn't one. */
function tracksAndSize(count, sizeBytes) {
  return [plural(count, "track"), bytes(sizeBytes)].filter(Boolean).join(" · ");
}

function folderRow(f) {
  const marks = el("span", { class: "row-coverage" });
  const counts = {
    upscale: [f.upscaledCount || 0, f.upscaleEligibleCount ?? f.trackCount ?? 0],
    optimize: [f.optimizedCount || 0, f.optimizeEligibleCount ?? f.trackCount ?? 0],
  };
  for (const key of COVERAGE_KINDS) {
    const [covered, eligible] = counts[key];
    // A folder with nothing eligible for a kind shows no mark for it at
    // all. "0 / 0" down a long list of folders is noise that reads like
    // a problem.
    if (eligible === 0) continue;
    marks.appendChild(coverageMark(key, covered, eligible));
  }
  return link(`/folders?path=${encodeURIComponent(f.path)}`, { class: "row" },
    el("span", { class: "row-title", text: `📁 ${f.name}` }),
    marks,
    el("span", { class: "row-meta", text: tracksAndSize(f.trackCount || 0, f.totalSizeBytes) }));
}

/**
 * A loose track in the folder tree.
 *
 * Deliberately NOT the album track row: this one has no play button
 * (browse rows carry no playability verdict), and it shows the
 * variant-eligibility skip reason, which is the question a folder view
 * is being asked.
 */
function browseTrackRow(t) {
  const marks = el("span", { class: "row-coverage" });
  const skip = variantSkipLabel(t.skipReason);
  if (skip) {
    marks.appendChild(el("span", { class: "track-variant-skip", text: "—", attrs: { title: skip } }));
  } else {
    for (const [label, has] of [["Hi-res", t.isUpscaled], ["CarPlay", t.isOptimized]]) {
      if (has) marks.appendChild(el("span", { class: "track-variant", text: label }));
    }
  }
  return el("div", { class: "row" },
    el("span", { class: "row-title", text: t.name }, t.favorite ? heartMark() : null),
    marks,
    el("span", { class: "row-meta", text:
      [t.codec, bytes(t.sizeBytes)].filter(Boolean).join(" · ") }));
}

/**
 * Now Playing, /now (CON025): player.css lays the bar's own nodes out as the
 * page, keyed on this view's name. The view is the way back, one crumb to the
 * player page the reader came from (an operator page is never one, so after a
 * boost from it the crumb names Albums and Back returns there), and the words
 * a hidden bar leaves, which player.css shows only while the body holds no bar.
 */
export function renderNow(view, ctx) {
  ctx.setToolbar(null);
  ctx.setCrumb(crumbs([ctx.trail?.at(-1) || CRUMB_ROOTS.albums]));
  clear(view);
  view.appendChild(emptyState(WORDS.nothing));
}

/**
 * A key-filtered track list.
 *
 * This exists because the harmonic wheel on Stats deep-links to a
 * single Camelot code, and the only view that ever answered that was
 * the Library Inspector. Folders would be the wrong home for it —
 * harmonic key has nothing to do with directory structure — so the
 * question gets a view of its own, backed by the same
 * `/api/library/browse?camelot=` the Inspector used, which already
 * returns exactly a filtered track list and no folders. The list is
 * drawn as a folder's tracks are, Show more under it.
 */
export async function renderTracks(view, ctx) {
  const { params, setToolbar, setCrumb, trail } = ctx;
  setToolbar(null);
  const camelot = (params.get("camelot") || "").toUpperCase();
  if (!/^\d+[AB]$/.test(camelot)) {
    clear(view);
    view.appendChild(emptyState("Tracks by key",
      "Open a segment of the harmonic wheel on Smart Mixes to list the tracks in that key."));
    return;
  }
  await renderBrowse(view, ctx, {
    scope: `camelot=${camelot}`,
    ask: (more) => api.browseByKey(camelot, more),
    head: (r) => {
      // The human pitch, not the wheel code: "A minor" names the page in the
      // same vocabulary the line below it uses.
      const keyName = r.keyName || camelot;
      setCrumb(crumbs(crumbAncestors(trail, [CRUMB_ROOTS.mixes]), keyName));
      setAxisTitle(keyName);
      // keyName is the human pitch ("A minor"); the code alone is jargon to
      // anyone who has not memorised the wheel. The key's whole count, not the
      // rows of a page, which stop at 500.
      const n = r.totalTracks || 0;
      return el("p", { class: "muted small", text:
        `${n.toLocaleString("en")} ${n === 1 ? "track" : "tracks"} in ${keyName} (${r.keyFilter || camelot})` });
    },
    empty: () => emptyState("Nothing in this key",
      "No analysed track carries this key. Run an analysis pass if the library is new."),
  });
}

export async function renderSearch(view, ctx) {
  const { params, setToolbar } = ctx;
  const at = ctx.gen();
  setToolbar(null);
  const q = (params.get("q") || "").trim();
  if (q.length < 2) {
    clear(view);
    view.appendChild(emptyState("Search the library",
      "Type at least two characters. Albums and artists match on a folded key, so " +
      "\u201cbeatles\u201d finds \u201cThe Beatles\u201d."));
    return;
  }

  // Refining a query keeps the previous results on screen, dimmed, while
  // the next one is in flight. Clearing to a spinner on every commit is
  // what made typing feel like a series of separate searches: the page
  // blanked, redrew, and blanked again a word later, so nothing was ever
  // stable long enough to read. A spinner is right for the FIRST search,
  // where there is nothing to keep.
  const previous = view.querySelector(".search-results");
  if (previous) previous.setAttribute("aria-busy", "true");
  else {
    clear(view);
    view.appendChild(spinner());
  }

  let r;
  try {
    r = await api.search(q);
  } catch (e) {
    if (isAborted(e) || overtaken(ctx, at)) return;
    clear(view);
    view.appendChild(errorState(e));
    return;
  }
  clear(view);
  // Everything below goes into one container, which is also the marker
  // the refinement path above looks for. It has to be a real element
  // rather than a fragment for that reason.
  const results = view.appendChild(el("div", { class: "search-results" }));

  const albums = r.albums || [];
  const artists = r.artists || [];
  const tracks = r.tracks || [];
  if (!albums.length && !artists.length && !tracks.length) {
    results.appendChild(emptyState(`Nothing matches \u201c${q}\u201d`,
      r.tracksAvailable === false
        ? "Track search is unavailable on this bridge (SQLite built without FTS5), so only " +
          "albums and artists were searched."
        : null));
    return;
  }

  if (albums.length) {
    results.appendChild(el("h3", { class: "section-head", text: "Albums" }));
    const grid = el("div", { class: "grid" });
    albums.forEach((a) => grid.appendChild(
      link(`/album/${a.id}`, { class: "tile" },
        cover(coverURL(a, 500), a.name),
        el("div", { class: "tile-body" },
          el("span", { class: "tile-title", text: a.name }),
          el("span", { class: "tile-sub", text: a.detail || "" })))));
    results.appendChild(grid);
  }

  if (artists.length) {
    results.appendChild(el("h3", { class: "section-head", text: "Artists" }));
    const list = el("div", { class: "rows" });
    artists.forEach((a) => list.appendChild(
      link(`/artist/${a.id}`, { class: "row" },
        el("span", { class: "row-title", text: a.name }),
        el("span", { class: "row-meta", text: a.detail || "" }))));
    results.appendChild(list);
  }

  if (tracks.length) {
    results.appendChild(el("h3", { class: "section-head", text: "Tracks" }));
    const list = el("div", { class: "rows" });
    // Each "⋯" and the hit it was made for (B2040): one the catalog has no row
    // for says nothing of its file, and has none.
    const songs = new Map();
    const titles = tracks.map((t) => {
      const label = el("span", { class: "row-title", text: t.title || t.path }, t.favorite ? heartMark() : null);
      const meta = el("span", { class: "row-meta",
        text: [t.artist, t.album].filter(Boolean).join(" \u00b7 ") });
      // A track hit links to its ALBUM: that is where it can be played,
      // and the album view is what gives it context.
      const row = t.albumId
        ? link(`/album/${t.albumId}`, { class: "row" }, label, meta)
        : el("div", { class: "row" }, label, meta);
      const more = t.play && moreButton(t);
      if (more) songs.set(more, t);
      list.appendChild(more ? el("div", { class: "row-song" }, row, more) : row);
      return label;
    });
    songMenus(list, null, (more) => songs.get(more));
    bindHearts(list, tracks, titles);
    results.appendChild(list);
  } else if (r.tracksAvailable === false) {
    results.appendChild(el("p", { class: "muted small",
      text: "Track search is unavailable on this bridge (SQLite built without FTS5)." }));
  }
}
