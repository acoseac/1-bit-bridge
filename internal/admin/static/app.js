// 1-bit bridge admin console — vanilla JS, no framework.
//
// Every page refreshes the lightweight /api/stats poll in the background so
// the dashboard numbers tick without a reload. Mutations (pair, revoke,
// add/remove root, save settings) hit the typed JSON endpoints in
// handlers_api.go and reload the row/page on success.

"use strict";

const API = {
  // signal, optional, ends the request when aborted: a Stop's confirmation of
  // the Player page's test tone (B601) bounds each read of the status by it.
  async get(path, signal) {
    const r = await fetch(path, { headers: { accept: "application/json" }, signal });
    if (!r.ok) throw await errorFromResponse(r);
    return r.json();
  },
  // signal, optional, ends the request when aborted: the Player page's test
  // tone (B601), whose request lasts as long as the tone, passes its own.
  async post(path, body, signal) {
    const r = await fetch(path, {
      method: "POST",
      headers: { "content-type": "application/json", accept: "application/json" },
      body: body == null ? null : JSON.stringify(body),
      signal,
    });
    if (!r.ok) throw await errorFromResponse(r);
    return r.status === 204 ? null : r.json();
  },
  async patch(path, body) {
    const r = await fetch(path, {
      method: "PATCH",
      headers: { "content-type": "application/json", accept: "application/json" },
      body: JSON.stringify(body),
    });
    if (!r.ok) throw await errorFromResponse(r);
    return r.json();
  },
  async delete(path, body) {
    const r = await fetch(path, {
      method: "DELETE",
      headers: body ? { "content-type": "application/json" } : {},
      body: body ? JSON.stringify(body) : null,
    });
    if (!r.ok) throw await errorFromResponse(r);
    return r.status === 204 ? null : r.json();
  },
};

/**
 * setDisabled is how the console disables a control while a request is out,
 * and enables it again. It gives focus back.
 *
 * A browser moves focus off a focused control that becomes disabled (the
 * focus fixup rule) and does not give it back when the control is enabled
 * again (measured on Chrome 152: a focused button reads document.activeElement
 * as the body after `disabled = true`, and still after `disabled = false`).
 * So every control that disabled itself around a request left a keyboard or
 * screen-reader user on the body, whatever the answer: the Jobs page's "Scan
 * now" did, and every button beside it (backlog B68). `saveTrayField` gave
 * focus back for a tray's switch alone, and this is that rule for every other
 * control.
 *
 * Disabling notes whether the control had focus, on the control itself, so
 * the enabling call (a `finally`, a timer, another handler) needs no variable
 * carried to it. Enabling gives focus back to a control that had it, unless
 * something else took focus while it was disabled, and never takes focus a
 * control did not have (Safari does not focus a button on a click). A control
 * that is gone or hidden by then, because a redraw replaced it, takes none.
 *
 * Every control that disables itself goes through here, and never sets
 * `.disabled` to a literal itself: TestNoConsoleControlDisablesItselfOutsideSetDisabled
 * sweeps the console's scripts for it. The player's modules reach this
 * through window.BridgeControls, since app.js is a classic script and they
 * cannot import it.
 */
function setDisabled(control, disabled) {
  if (disabled) {
    if (document.activeElement === control) control.dataset.refocus = "1";
    control.disabled = true;
    return;
  }
  control.disabled = false;
  if (!control.dataset.refocus) return;
  delete control.dataset.refocus;
  const at = document.activeElement;
  if ((!at || at === document.body) && control.isConnected) {
    control.focus({ preventScroll: true });
  }
}

window.BridgeControls = { setDisabled };

// endRefocusClaims ends every claim setDisabled noted (data-refocus) at the
// first landing anywhere since, the reader's or a script's: a claim stands
// only while the focus has gone nowhere since its control lost it (CON025).
function endRefocusClaims(e) {
  if (e.target !== document.body) for (const c of document.querySelectorAll("[data-refocus]")) delete c.dataset.refocus;
}
document.addEventListener("focusin", endRefocusClaims, true);

// Returns true when the update payload's `lastCheck` field reflects
// a Go `time.Time{}` zero value rather than a real timestamp. The
// server marshals zero time as the literal RFC-3339 `0001-01-01T00:00:00Z`
// (the field carries `omitempty` but that flag doesn't drop zero
// `time.Time` structs — only zero pointers / strings / numerics). The
// dashboard's Updates tile uses this to distinguish "no poll has
// fired yet" from "poll just landed", surfacing the former as
// `scheduled` + `Last check never` instead of `checking… 739736d ago`.
// (User feedback on PR #129.)
//
// Defensive: missing field, empty string, year-prefix `0001` all
// count as the zero value. Anything else is a real timestamp.
function isUpdateLastCheckZero(u) {
  if (!u) return true;
  const v = u.lastCheck;
  if (!v) return true;
  if (typeof v !== "string") return false;
  return v.startsWith("0001-01-01");
}

async function errorFromResponse(r) {
  try {
    const j = await r.json();
    // Prefer j.message so a typed refusal's operator-facing text reaches
    // every alert. A cross_origin body (csrfGuard / the SSE Origin gate)
    // carries the admin-listener port in that message — recognise it by
    // e.code === "cross_origin", never by matching prose (B471). A
    // plain-text 403 still falls through to status text in the catch.
    const e = new Error(j.message || j.error || `${r.status} ${r.statusText}`);
    // The stable machine-readable half. Callers that need to tell one failure
    // from another must never have to match on prose.
    e.code = j.error;
    e.status = r.status;
    return e;
  } catch {
    const e = new Error(`${r.status} ${r.statusText}`);
    e.status = r.status;
    return e;
  }
}

// Returns true when an error thrown by `API.post("/api/restart")` is
// the expected post-exit shape rather than a real HTTP failure. The
// bridge's restart handler writes 202 then `os.Exit(0)` 100 ms
// later, so we typically catch one of:
//
//   * `TypeError` — fetch's connection-drop signal when the server
//     tears the listener down mid-read.
//   * `SyntaxError` — `r.json()` failing on a TRUNCATED body. The
//     handler does write a JSON body with the 202 now (the drain
//     result), but the process exits 100 ms later, so a slow read can
//     still catch the connection going away mid-parse.
//
// Anything else (notably a plain `Error` from `errorFromResponse`,
// which wraps real 4xx/5xx) is a genuine failure and the caller
// should surface it instead of claiming the restart was signalled.
// (CodeRabbit on PR #124.)
function isExpectedRestartDisconnect(err) {
  return err instanceof TypeError || err instanceof SyntaxError;
}

// --- dashboard ---

// wireUpdatePanel binds the Updates panel's three controls.
//
// Called from initSettings, because that is where the panel lives —
// dashboard.html carries no update-* id at all. It used to sit inside
// the dashboard init, from the era when Stats and Settings were one
// page, which is why "Check now" and "Roll back" were dead even after
// the dispatch bug below was accounted for.
//
// bindInstallButton is NOT idempotent, and renderUpdateTile also calls
// it — but only in the branch where it CREATES the button, so the
// server-rendered one is bound here and the JS-created one at birth.
// Exactly one listener either way; keep that split if either side moves.
function wireUpdatePanel() {
  // "Roll back" swaps the previous binary back in. Guarded by a
  // typed-intent confirm rather than a bare one — this replaces the
  // running binary, and the operator should not be able to do it by
  // reflex from a dialog they were already dismissing.
  const rollbackBtn = document.getElementById("update-rollback");
  if (rollbackBtn) {
    rollbackBtn.addEventListener("click", async () => {
      if (!confirm(
        "Roll back to the previous bridge binary?\n\n" +
        "This swaps the running binary and clears the update state. " +
        "The bridge must be restarted afterwards to load it."
      )) return;
      setDisabled(rollbackBtn, true);
      rollbackBtn.textContent = "Rolling back…";
      try {
        await API.post("/api/updates/rollback");
        rollbackBtn.textContent = "Rolled back — restart to apply";
      } catch (err) {
        rollbackBtn.textContent = "Roll back";
        setDisabled(rollbackBtn, false);
        alert("Rollback failed: " + err.message);
      }
    });
  }

  // "Check now" forces a fresh GitHub poll. The handler returns the
  // post-check status so the tile refreshes in one trip, a poll that
  // failed upstream included: that answer is a 200 whose status carries
  // its own lastError. Only a request that fails (no answer, or one that
  // is not a 2xx) reaches the catch, and it renders no status: the rows
  // stay as the last status rendered them, with the error beside them
  // (showUpdateCheckFailure, backlog B720).
  const updateCheckBtn = document.getElementById("update-check");
  if (updateCheckBtn) {
    updateCheckBtn.addEventListener("click", async () => {
      const oldText = updateCheckBtn.textContent;
      setDisabled(updateCheckBtn, true);
      updateCheckBtn.textContent = "Checking…";
      try {
        const u = await API.post("/api/updates/check");
        renderUpdateTile(u);
      } catch (err) {
        showUpdateCheckFailure(err?.message);
      } finally {
        updateCheckBtn.textContent = oldText;
        setDisabled(updateCheckBtn, false);
      }
    });
  }

  // "Install & restart" downloads, verifies, swaps the binary, then
  // hits the existing /api/restart endpoint. The two are kept
  // sequential rather than fused into one server-side handler so the
  // user sees distinct success / failure surfaces for each step.
  // The 409 active-sessions branch surfaces an "Install anyway" prompt
  // backed by ?force=1.
  bindInstallButton(document.getElementById("update-install"));
}

// initStats wires the Stats page's controls and paints its harmonic
// wheel.
//
// It was `initDashboard`, dispatched on a tab named "dashboard" — a name
// no page has rendered since the player took over "/" and the operator
// dashboard moved to /stats (#739). Every lookup inside is nil-guarded,
// so nothing failed: the function simply never ran, and "Scan now",
// "Which tracks?" and "Retry missing" have had no click handler at all.
// The update-panel wiring that used to live here moved to initSettings
// along with the panel itself.
function initStats() {
  // The Camelot wheel, inherited from the retired /smartmixes page. Its
  // container is absent unless something has been analyzed, and the
  // helper no-ops on that — so this is safe on a library with no
  // analysis, and on every other page.
  initCamelotWheel();

  // The player checklist: hidden unless this bridge is a player, and its
  // Phone line opens the pairing dialog the Devices page uses.
  const openPair = initPairModal();
  void loadPlayerChecklist(openPair);
  const checkAgain = document.getElementById("player-checklist-refresh");
  if (checkAgain) {
    checkAgain.addEventListener("click", async () => {
      setDisabled(checkAgain, true);
      try {
        await loadPlayerChecklist(openPair);
      } finally {
        setDisabled(checkAgain, false);
      }
    });
  }

  const scanBtn = document.getElementById("scan-now");
  if (scanBtn) {
    scanBtn.addEventListener("click", async () => {
      setDisabled(scanBtn, true);
      try {
        await API.post("/api/scan");
      } finally {
        setTimeout(() => setDisabled(scanBtn, false), 500);
      }
    });
  }

  // Enrichment panel: "Which tracks?" opens the per-facet breakdown.
  // Fetch happens on the FIRST open only — the endpoint walks the library
  // with json_extract, so re-fetching on every toggle would make an
  // expensive query a function of how often someone collapses a panel.
  // "Retry missing" clears the cached view, since after a re-queue the
  // old answer is exactly the thing the operator is trying to change.
  const enrichMissesBtn = document.getElementById("enrich-misses-toggle");
  const enrichMissesSection = document.getElementById("enrich-misses");
  let enrichMissesLoaded = false;
  if (enrichMissesBtn && enrichMissesSection) {
    enrichMissesBtn.addEventListener("click", async () => {
      const opening = enrichMissesSection.hidden;
      enrichMissesSection.hidden = !opening;
      enrichMissesBtn.setAttribute("aria-expanded", String(opening));
      enrichMissesBtn.textContent = opening ? "Hide tracks" : "Which tracks?";
      // Only mark it loaded if it actually loaded. Setting the flag
      // before the await left a failed fetch permanently "loaded", so
      // closing and reopening never retried and the error message was
      // terminal until a page reload.
      if (opening && !enrichMissesLoaded) {
        enrichMissesLoaded = await loadEnrichMisses();
      }
    });
  }

  // Enrichment panel: "Retry missing" re-queues enriched-but-incomplete
  // tracks + nudges the harvest re-submit. Success shows the re-queued
  // count briefly; the server 429s repeat clicks inside its rate window.
  const enrichRetryBtn = document.getElementById("enrich-retry");
  if (enrichRetryBtn) {
    const idleText = enrichRetryBtn.textContent;
    enrichRetryBtn.addEventListener("click", async () => {
      setDisabled(enrichRetryBtn, true);
      enrichRetryBtn.textContent = "Retrying…";
      try {
        const r = await API.post("/api/enrichment/retry");
        enrichRetryBtn.textContent = retryAnswerText(r);
        // Repaint from the snapshot the handler computed post-reset. The
        // enrichment SSE event rides the 30s slow ticker, so without this the
        // panel keeps showing "0 tracks in the queue · all caught up" for up
        // to half a minute after a click that just queued thousands.
        if (r?.enrichment) applyEnrichment(r.enrichment);
        // The breakdown just became stale by construction. Drop it so a
        // reopen re-fetches rather than showing the pre-retry answer.
        enrichMissesLoaded = false;
        if (enrichMissesSection && !enrichMissesSection.hidden) {
          enrichMissesLoaded = await loadEnrichMisses();
        }
      } catch (err) {
        enrichRetryBtn.textContent = idleText;
        alert("Retry failed: " + err.message);
      } finally {
        setTimeout(() => {
          setDisabled(enrichRetryBtn, false);
          enrichRetryBtn.textContent = idleText;
        }, 4000);
      }
    });
  }

  // Backups + Tailscale wiring moved to initSettings (PR #129)
  // — the panels themselves moved from this dashboard page to the
  // Settings tabs. The SSE-driven `renderTailscaleTile` /
  // backup count refresh paths are page-agnostic (they look up
  // their target elements by id and no-op when missing), so
  // streaming updates on Settings still work without a re-arm.
  // Live updates for stats, updates, tailscale arrive over the SSE
  // stream wired at the bottom of this file (`/api/events`). The
  // dashboard's first paint is server-rendered from template data
  // (TracksIndexed / DeviceCount / etc.); the SSE initial snapshot
  // lands within milliseconds of `EventSource` connect and keeps
  // every tile live without per-page setInterval polls.
}

// applyStats updates every dashboard tile that reflects /api/stats.
// Called by the SSE `stats` event listener with the parsed payload.
// Self-guards via per-element existence checks so calling it on a
// page that doesn't render every tile (e.g. Devices, Settings) is
// a no-op.
function applyStats(s) {
  if (!s) return;
  // Duplicates page: a full scan completing means the stamping pass just
  // re-evaluated serving — refresh that page's data on the true→false
  // edge (no dedicated SSE event; the Diagnostics-page precedent).
  if (dupesLastIsScanning && !s.isScanning) refreshDuplicatesPage();
  // Same edge, for the upload page's "rescanning…" line.
  if (dupesLastIsScanning && !s.isScanning) uploadNoteScanFinished();
  dupesLastIsScanning = !!s.isScanning;
  setText("tracks-indexed", s.tracksIndexed);
  setText("device-count", s.deviceCount);
  // Library composition tiles (dashboard only; no-op elsewhere).
  setText("comp-originals", s.tracksIndexed);
  setText("comp-upscaled", s.tracksWithUpscaled ?? 0);
  setText("comp-optimized", s.tracksWithOptimized ?? 0);
  setText("comp-variant-files", s.variantFiles ?? 0);
  setText("comp-variant-bytes", formatBytes(s.variantBytes ?? 0));
  // Sources the decoders refuse — hidden at zero, which is every healthy
  // bridge. This read is also the whole justification for the COUNT:
  // `tracksUnreadable` is the one field readStatsDBPart runs a query of its
  // own for, so with nothing rendering it the endpoint paid a SELECT per
  // snapshot, every five seconds, for nobody. That is the #891 shape, and
  // TestEveryStatsFieldIsReadSomewhere now fails if this read goes away.
  const unreadableAlarm = document.getElementById("comp-unreadable");
  if (unreadableAlarm) {
    const n = s.tracksUnreadable ?? 0;
    unreadableAlarm.hidden = n === 0;
    // "could not be read", NOT "excluded from analysis". This count is
    // every track carrying a CURRENT verdict — a file on its first or
    // second strike is still being retried, and only the third stops
    // it. Saying excluded about all of them contradicts the Jobs panel,
    // which gets the split right from the same query's second column
    // and is where the detail belongs; this line is the pointer to it.
    setText("comp-unreadable-text", n === 1
      ? "1 track could not be read by the decoder."
      : `${n} tracks could not be read by the decoders.`);
  }
  const scanStatus = document.getElementById("scan-status");
  if (scanStatus) {
    scanStatus.innerHTML = s.isScanning
      ? `<span class="badge running">scanning</span><span>· ${s.scanProgress} tracks so far</span>`
      : `<span class="badge idle">idle</span>`;
  }
  // "Last full scan" tile: pre-fix this was server-rendered once at
  // page load and never repainted, so a scan that completed mid-
  // session left the tile showing "never" until manual refresh.
  // /api/stats carries lastFullScan; route it through so the value
  // tracks the in-memory truth at SSE cadence.
  const lastFull = document.getElementById("last-full-scan");
  if (lastFull) {
    lastFull.textContent = s.lastFullScan
      ? formatTimeAgo(new Date(s.lastFullScan))
      : "never";
  }
}

// applyComposition renders the dashboard "Master quality" distribution
// bars from the SSE `composition` event (PCM sampling density, DSD
// streams, codec layout). No-op on pages without the container. The DSD
// section hides when the library has no DSD; the whole block hides on an
// empty/zero-total snapshot.
function applyComposition(c) {
  const root = document.getElementById("master-quality");
  if (!root || !c) return;
  const total = c.total || 0;
  renderDistBar("comp-pcm-bar", "comp-pcm-legend", c.pcm || [], total, "pcm");
  renderDistBar("comp-codec-bar", "comp-codec-legend", c.codecs || [], total, "codec");
  const dsd = c.dsd || [];
  const dsdSection = document.getElementById("comp-dsd-section");
  if (dsdSection) dsdSection.hidden = dsd.length === 0;
  renderDistBar("comp-dsd-bar", "comp-dsd-legend", dsd, total, "dsd");
  // WavPack and Monkey's Audio (backlog B489): indexed like every file,
  // served to a 1-bit app only when it says it plays them, and listed by
  // this console's player with their download, marked not playable in a
  // browser. The operator is told here, hidden at zero.
  const gatedNote = document.getElementById("comp-wavpack-ape");
  if (gatedNote) {
    const n = c.wavpackApe ?? 0;
    gatedNote.hidden = n === 0;
    gatedNote.textContent = (n === 1
      ? "1 track is a WavPack or Monkey's Audio file"
      : `${n} tracks are WavPack or Monkey's Audio files`) +
      ", indexed and served as they are to a 1-bit app that plays these formats." +
      " Earlier versions of the app and DLNA renderers leave them out;" +
      " this console lists them and offers their download, marked not playable in a browser.";
  }
  root.hidden = total === 0;
}

// renderDistBar paints one proportional stacked bar + legend from a set
// of {label,count} segments. Built via createElement/textContent (never
// innerHTML) so codec/tier labels can't inject markup. Segment colour is
// a chart token from app.css set inline as var(--chart-...): the ordered
// bars (pcm, dsd — tier index IS the rate order) walk the sequential
// yellow ramp so lightness encodes the tier; the codec bar walks the
// fixed categorical order. Tokens, not literals, so both themes resolve
// from the same place the rest of the palette lives.
function renderDistBar(barId, legendId, segs, total, kind) {
  const bar = document.getElementById(barId);
  const legend = document.getElementById(legendId);
  if (!bar || !legend) return;
  bar.textContent = "";
  legend.textContent = "";
  const denom = total > 0 ? total : 1;
  segs.forEach((seg, i) => {
    const pct = (seg.count / denom) * 100;
    // "Unknown" = the bridge knows the codec but not the PCM geometry
    // (it stream-parses rate/bits for FLAC + DSD only; the tag-library
    // path for MP3/M4A/WAV/AIFF doesn't expose them). Render it neutral
    // grey so it reads as "unanalysed", not a quality tier.
    const unknown = seg.label === "Unknown";
    // Sequential ramp for the ordered kinds, fixed categorical order for
    // codec; the ramp clamps at its darkest step rather than wrapping
    // (a wrapped sequential would un-order the encoding). The Unknown
    // bucket keeps its neutral class — its CSS wins via !important, and
    // skipping the inline set keeps the cascade honest.
    const tok = kind === "codec"
      ? `--chart-cat-${(i % 8) + 1}`
      : `--chart-seq-${Math.min(i, 4) + 1}`;
    const span = document.createElement("span");
    span.className = unknown ? "dist-seg is-unknown" : "dist-seg";
    span.style.width = pct.toFixed(2) + "%";
    if (!unknown) span.style.background = `var(${tok})`;
    span.dataset.kind = kind;
    span.title = `${seg.label}: ${seg.count} (${pct.toFixed(1)}%)`;
    bar.appendChild(span);

    const item = document.createElement("span");
    item.className = unknown ? "dist-legend-item is-unknown" : "dist-legend-item";
    item.dataset.kind = kind;
    const swatch = document.createElement("i");
    swatch.className = "dist-swatch";
    if (!unknown) swatch.style.background = `var(${tok})`;
    item.appendChild(swatch);
    item.appendChild(document.createTextNode(`${seg.label} `));
    const b = document.createElement("b");
    b.textContent = String(seg.count);
    item.appendChild(b);
    legend.appendChild(item);
  });
}

// applySources renders the dashboard "Sources" breakdown from the SSE
// `sources` event: filesystem ("on this bridge") vs each configured UPnP
// upstream (with an online / offline / manual status chip, offline rows
// dimmed) vs total. Cosmetic — it just makes the headline provenance
// honest; the offline upstream's tracks stay in the library either way.
//
// Built via createElement/textContent (never innerHTML) so third-party
// server names can't inject markup. The list is cleared each frame
// (replaceChildren) so the 30 s tick can't stack duplicate rows, and
// visibility is assigned in both directions so removing the last upstream
// re-hides the block.
/**
 * Repaint the sidebar's UPnP dots from the `sources` event.
 *
 * Matched on the source ID the server stamps into both the nav row and
 * this payload — not on the display name, which is operator-editable and
 * would silently stop matching after a rename.
 *
 * A row the payload does not mention is LEFT ALONE rather than blanked:
 * the event lists configured upstreams, and anything else on that row is
 * a state this function has no opinion about.
 */
function applySidebarSourceStatus(servers) {
  const nav = document.getElementById("primary-nav");
  if (!nav) return;
  const byID = new Map();
  for (const srv of servers) {
    if (srv?.sourceId) byID.set(srv.sourceId, !!srv.online);
  }
  for (const a of nav.querySelectorAll("[data-source-id]")) {
    const online = byID.get(a.dataset.sourceId);
    if (online === undefined) continue;
    const box = a.querySelector(".nav-source-status");
    if (!box) continue;
    box.classList.toggle("source-online", online);
    box.classList.toggle("source-offline", !online);
    const word = online ? "Online" : "Offline";
    const label = box.querySelector(".sr-only");
    if (label) label.textContent = `, ${word}`;
    const name = a.querySelector("span:not(.nav-source-status):not(.sr-only)");
    a.title = `${name ? name.textContent : a.dataset.sourceId} — ${word}`;
  }
}

function applySources(data) {
  if (!data) return;

  // Master-quality caption: reveal only when some tracks are UPnP-routed
  // (otherwise the bars already reflect only this bridge). Reversible.
  const note = document.getElementById("master-quality-note");
  const routedTotal = data.routedTotal || 0;
  if (note) note.hidden = routedTotal === 0;

  const servers = Array.isArray(data.servers) ? data.servers : [];
  // The sidebar's UPnP group is server-rendered on every page, so its dots
  // are only as fresh as the last full load — and a boosted navigation
  // never reloads the shell. This event already carries the liveness and
  // already fires on every page, so refreshing them here costs nothing and
  // keeps a dropped upstream from staying green for the whole session.
  applySidebarSourceStatus(servers);
  // The menu folded to its icons shows a link's word in its title alone
  // (B1998), so a row this rewrote is named again.
  window.__player?.nameColumn?.("menu");

  const list = document.getElementById("sources-list");
  const block = document.getElementById("sources-block");
  if (!list || !block) return;
  // The breakdown only earns its space when a UPnP upstream is actually in
  // the mix; a pure-filesystem bridge shows nothing but its headline total.
  const hasUPnP = !!data.upnpEnabled && (servers.length > 0 || routedTotal > 0);
  block.hidden = !hasUPnP;
  list.replaceChildren(); // clear first — reversible + no 30 s row stacking
  if (!hasUPnP) return;

  const nf = (n) => Number(n || 0).toLocaleString();
  const tracksWord = (n) => (Number(n) === 1 ? "track" : "tracks");

  // addRow appends a dt (label [+ status chip]) / dd (count) pair.
  const addRow = (label, count, opts = {}) => {
    const dt = document.createElement("dt");
    dt.textContent = label;
    if (opts.chip) {
      const chip = document.createElement("span");
      chip.className = "badge " + opts.chip.cls;
      chip.textContent = opts.chip.text;
      dt.appendChild(document.createTextNode(" "));
      dt.appendChild(chip);
    }
    const dd = document.createElement("dd");
    dd.textContent = `${nf(count)} ${tracksWord(count)}`;
    if (opts.dim) {
      dt.classList.add("source-offline");
      dd.classList.add("source-offline");
    }
    if (opts.total) {
      dt.classList.add("source-total");
      dd.classList.add("source-total");
    }
    list.appendChild(dt);
    list.appendChild(dd);
  };

  // Filesystem — the tracks that actually live on this bridge.
  addRow("On this bridge", data.filesystem || 0);

  // One row per configured UPnP upstream.
  let sumRows = 0;
  servers.forEach((srv) => {
    const routed = srv.routedTracks || 0;
    sumRows += routed;
    let chip, dim = false;
    if (!srv.monitored) {
      // Manual-URL upstream: no SSDP presence to watch, so "offline" would
      // be a false alarm — badge it neutral instead.
      chip = { cls: "idle", text: "manual" };
    } else if (srv.online) {
      chip = { cls: "idle", text: "online" };
    } else {
      chip = { cls: "warn", text: "offline" };
      dim = true;
    }
    addRow(srv.name || "UPnP upstream", routed, { chip, dim });
  });

  // Orphan remainder — routing rows whose upstream was just removed and
  // haven't been reaped yet. The server-side budget guarantees this is >= 0.
  const other = routedTotal - sumRows;
  if (other > 0) addRow("Other UPnP sources", other);

  // Total — reconciles: filesystem + servers + other == total.
  addRow("Total", data.total || 0, { total: true });
}

// applyEnrichment renders the dashboard "Enrichment" panel from the SSE
// `enrichment` event: the derived pending/matched/missing counts, a coarse
// ETA, the last-enriched time, and the matched-vs-missing coverage bar. The
// whole panel stays hidden until the first frame lands (cold cache / empty
// library shows nothing rather than zeros). No-op on pages without the panel.
function applyEnrichment(e) {
  const panel = document.getElementById("enrichment-panel");
  if (!panel || !e) return;
  panel.hidden = false;

  const pending = e.pending ?? 0;
  setText("enrich-pending", pending);
  setText("enrich-matched", e.matched ?? 0);
  setText("enrich-missing", e.missing ?? 0);

  // enrich.enabled off (backlog B617): the Pending row says "Off" and where
  // to turn it on, never a queue or an ETA the enricher will not keep.
  const off = e.off === true;
  const pendingRow = document.getElementById("enrich-pending-dd");
  const offRow = document.getElementById("enrich-off-dd");
  if (pendingRow && offRow) {
    pendingRow.hidden = off;
    offRow.hidden = !off;
  }

  const last = document.getElementById("enrich-last");
  if (last) {
    last.textContent = e.lastEnrichedAt
      ? formatTimeAgo(new Date(e.lastEnrichedAt))
      : "never";
  }

  const etaEl = document.getElementById("enrich-eta");
  if (etaEl) etaEl.textContent = off ? "" : formatEnrichEta(pending, e.etaSecondsEstimate);

  // Source row — config-derived label, hidden on frames that omit it.
  const srcDt = document.getElementById("enrich-source-dt");
  const srcDd = document.getElementById("enrich-source");
  if (srcDt && srcDd) {
    const label = ENRICH_SOURCE_LABELS[e.source];
    srcDt.hidden = srcDd.hidden = !label;
    if (label) srcDd.textContent = label;
  }

  // Coverage rows: artist images / bios / album descriptions. Each is
  // omitted from the payload when its data source isn't wired (e.g. bios
  // on a bridge without Atlas) — the row stays hidden in that case.
  setEnrichCoverage("enrich-artist-images", e.artistImages);
  setEnrichCoverage("enrich-artist-bios", e.artistBios);
  setEnrichCoverage("enrich-album-desc", e.albumDescriptions);

  // PDF booklets: "N available · M cached" (different vocabulary from the
  // have/missing coverage rows — availability is upstream-driven).
  const bkDt = document.getElementById("enrich-booklets-dt");
  const bkDd = document.getElementById("enrich-booklets");
  if (bkDt && bkDd) {
    const bk = e.booklets;
    const show = bk && typeof bk.available === "number";
    bkDt.hidden = bkDd.hidden = !show;
    if (show) bkDd.textContent = `${bk.available} available · ${bk.cached} cached`;
  }

  // Reveal "Retry missing" only when a facet that can run has gaps
  // (enrichmentRetryOffers).
  const retryBtn = document.getElementById("enrich-retry");
  if (retryBtn) retryBtn.hidden = !enrichmentRetryOffers(e);

  // "Which tracks?" is gated on `missing` ALONE, not the same anyMissing
  // test as Retry. The endpoint enumerates the three per-track enricher
  // facets (artwork / artist / release); it has nothing to say about
  // artist images, bios or descriptions, so offering the drill-down on
  // their account would open an empty panel.
  const missesBtn = document.getElementById("enrich-misses-toggle");
  if (missesBtn) missesBtn.hidden = (e.missing ?? 0) <= 0;

  renderCoverageBar(e.matched ?? 0, e.missing ?? 0);
}

// enrichmentRetryOffers says whether "Retry missing" has a facet it can run
// with gaps to fill (backlog B617): a control the server will refuse or skip
// must not look live. It reads the server's own enrichmentState, sent on the
// enrichment payload: the enricher's facets (`missing`, and `artistImages`
// while Deezer is on too) count only while enrichment is on, and bios and
// descriptions only while the Atlas harvest runs.
function enrichmentRetryOffers(e) {
  const enricher = e.off !== true;
  const portraits = enricher && e.deezerOff !== true;
  const harvest = e.harvestActive === true;
  return (enricher && (e.missing ?? 0) > 0) ||
    (portraits && (e.artistImages?.missing ?? 0) > 0) ||
    (harvest && ((e.artistBios?.missing ?? 0) > 0 || (e.albumDescriptions?.missing ?? 0) > 0));
}

// retryAnswerText words what a "Retry missing" did, from the facets its
// answer says ran (backlog B617): with enrichment off only the Atlas
// harvest's re-submit can have run, and with Deezer off no row was queued
// again for its portrait.
function retryAnswerText(r) {
  if (r?.enrichmentOff) {
    return r.harvestResubmitted ? "Atlas re-submitted; enrichment is off" : "Enrichment is off";
  }
  const queued = r?.resetTracks > 0 ? `Re-queued ${r.resetTracks}` : "Re-checked";
  return r?.deezerOff ? `${queued}; Deezer is off, no artist photos` : queued;
}

// Human labels for enrichmentResponse.source (deriveEnrichSource values).
const ENRICH_SOURCE_LABELS = {
  musicbrainz: "MusicBrainz (public)",
  atlas: "Atlas (self-hosted)",
  custom: "Custom mirrors",
};

// setEnrichCoverage paints one "N have · M missing" coverage row, keyed by
// the shared id prefix (dt = `${baseId}-dt`, dd = baseId). Hides the pair
// when the facet is absent from the payload.
function setEnrichCoverage(baseId, counts) {
  const dt = document.getElementById(baseId + "-dt");
  const dd = document.getElementById(baseId);
  if (!dt || !dd) return;
  const show = counts && typeof counts.have === "number";
  dt.hidden = dd.hidden = !show;
  if (show) dd.textContent = `${counts.have} have · ${counts.missing} missing`;
}

// Facet labels for the misses drill-down. Keys mirror
// manifest.MissFacet* — artwork / artist / release — which are the three
// things the enricher looks for per track and the exact set
// enrichmentMissPredicateSQL selects on.
const ENRICH_MISS_FACET_LABELS = {
  artwork: "No cover art",
  artist: "No artist MBID",
  release: "No release MBID",
};

// The same facets as bare nouns, for the inline "also missing …" note.
// Two maps rather than one because the section headings read best as
// negations ("No cover art — 6,816 tracks") and the inline note supplies
// its own — reusing the headings there produced "also missing no artist
// mbid, no release mbid", which is how it rendered against the live
// bridge before this map existed.
const ENRICH_MISS_FACET_NOUNS = {
  artwork: "cover art",
  artist: "artist MBID",
  release: "release MBID",
};

// Why the enricher gave up, keyed by the bounded reason constants it
// tallies (skipReason* in internal/enrich). Bounded by design — a
// formatted error string must never become a key — so this map can be
// exhaustive, with an unknown key falling back to the raw reason.
const ENRICH_SKIP_REASON_LABELS = {
  no_search_terms: "Track had no artist/album tags to search on",
  no_mb_match: "Searched, but the source returned no match",
  mb_error: "The enrichment source errored",
};

// loadEnrichMisses fetches GET /api/enrichment/misses and paints the
// per-facet breakdown.
//
// Click-driven only. The query behind it is a json_extract subtree walk
// (the AtlasMetaBreakdownCounts cost class), which is why the endpoint
// caches behind a TTL + singleflight and why this must never be attached
// to a poll or an SSE tick.
//
// Returns whether the panel now holds real data. The caller uses that to
// decide whether it may skip the fetch next time — a failed load must
// stay retryable, or the operator is stuck looking at an error message
// with no way back short of reloading the page.
async function loadEnrichMisses() {
  const section = document.getElementById("enrich-misses");
  const status = document.getElementById("enrich-misses-status");
  const body = document.getElementById("enrich-misses-body");
  if (!section || !status || !body) return false;
  status.textContent = "Looking…";
  body.replaceChildren();
  try {
    const data = await API.get("/api/enrichment/misses");
    renderEnrichMisses(data);
    return true;
  } catch (err) {
    // Say what failed. The pre-existing pattern on this page swallowed
    // errors into a silent no-op, which is indistinguishable from "you
    // have no misses" — the one answer this panel must never fake.
    status.textContent = `Couldn't load the breakdown: ${err.message}`;
    return false;
  }
}

// renderEnrichMisses paints the response. Everything user-visible goes
// through createElement/textContent: track paths and skip reasons are
// third-party strings (tag data and upstream error text).
function renderEnrichMisses(data) {
  const status = document.getElementById("enrich-misses-status");
  const body = document.getElementById("enrich-misses-body");
  if (!status || !body) return;
  body.replaceChildren();

  const scanned = data?.scanned ?? 0;
  const missing = data?.missing ?? 0;
  status.textContent = missing === 0
    ? `Nothing short — all ${scanned} tracks carry a cover, an artist and a release ID.`
    : `${missing} of ${scanned} tracks are short of at least one field. ` +
      `A track missing two things is counted under both, so the rows below add up to more than ${missing}.`;
  if (missing === 0) return;

  const facets = data.facets || {};
  const samples = data.sample || {};
  const truncated = new Set(data.truncated || []);

  for (const key of Object.keys(ENRICH_MISS_FACET_LABELS)) {
    const count = facets[key] ?? 0;
    if (count <= 0) continue;
    const rows = samples[key] || [];

    const details = document.createElement("details");
    details.className = "enrich-miss-facet";
    const summary = document.createElement("summary");
    summary.textContent = `${ENRICH_MISS_FACET_LABELS[key]} — ${count} track${count === 1 ? "" : "s"}`;
    details.appendChild(summary);

    if (truncated.has(key)) {
      const note = document.createElement("p");
      note.className = "hint";
      // Be explicit that the LIST is capped while the COUNT is exact —
      // a silently-truncated list reads as "that's all of them".
      note.textContent =
        `Showing the first ${rows.length}. The count above is exact; ` +
        `run \`bridge enrichment misses\` for the full list.`;
      details.appendChild(note);
    }

    const ul = document.createElement("ul");
    ul.className = "enrich-miss-list";
    for (const row of rows) {
      const li = document.createElement("li");
      li.textContent = row.path;
      // A track short of more than one field is listed under each; say
      // so inline so the same path appearing three times reads as one
      // badly-tagged track rather than three separate problems.
      const others = (row.facets || []).filter((f) => f !== key);
      if (others.length) {
        const also = document.createElement("span");
        also.className = "hint";
        also.textContent = ` — also missing ${others.map((f) => ENRICH_MISS_FACET_NOUNS[f] || f).join(", ")}`;
        li.appendChild(also);
      }
      ul.appendChild(li);
    }
    details.appendChild(ul);
    body.appendChild(details);
  }

  renderEnrichSkipReasons(body, data.skipReasons);
}

// renderEnrichSkipReasons paints the enricher's process-lifetime tally of
// WHY it gave up. Absent on a bridge with no enricher wired, and absent
// when nothing has been skipped since start — in both cases the section
// is simply omitted rather than shown as zeros.
function renderEnrichSkipReasons(body, reasons) {
  const entries = Object.entries(reasons || {}).filter(([, n]) => n > 0);
  if (!entries.length) return;
  entries.sort((a, b) => b[1] - a[1]);

  const wrap = document.createElement("div");
  wrap.className = "enrich-miss-reasons";
  const title = document.createElement("div");
  title.className = "dist-title";
  title.textContent = "Why the enricher gave up";
  wrap.appendChild(title);

  const note = document.createElement("p");
  note.className = "hint";
  // Process-lifetime, not all-time: a restart zeroes it, and it counts
  // ATTEMPTS rather than tracks, so it deliberately doesn't reconcile
  // with the per-facet counts above.
  note.textContent = "Counted since this bridge started, per attempt — not directly comparable with the totals above.";
  wrap.appendChild(note);

  const dl = document.createElement("dl");
  dl.className = "composition";
  for (const [reason, n] of entries) {
    const dt = document.createElement("dt");
    dt.textContent = ENRICH_SKIP_REASON_LABELS[reason] || reason;
    const dd = document.createElement("dd");
    dd.textContent = String(n);
    dl.appendChild(dt);
    dl.appendChild(dd);
  }
  wrap.appendChild(dl);
  body.appendChild(wrap);
}

// formatEnrichEta turns the pending count + coarse server estimate into a
// human string. Guards zero-pending / non-finite FIRST so a stray empty SSE
// frame can never render "NaN seconds". Sub-2min → seconds; else minutes/hours,
// always tagged "(estimate)" so a slowly-draining queue never reads as frozen.
function formatEnrichEta(pending, etaSeconds) {
  if (!pending || pending <= 0) return "all caught up";
  const secs = Number(etaSeconds);
  if (!Number.isFinite(secs) || secs <= 0) return "processing…";
  if (secs < 120) return `processing… (~${Math.round(secs)}s remaining)`;
  const mins = secs / 60;
  if (mins < 90) return `~${Math.round(mins)} min remaining (estimate)`;
  return `~${(mins / 60).toFixed(1)} hours remaining (estimate)`;
}

// renderCoverageBar paints the two-segment matched-vs-missing bar (reusing the
// composition .dist-bar styles; colour comes from data-cov in CSS: matched =
// --ok, missing = --warn). Hidden until at least one track is enriched.
// Built via createElement/textContent (never innerHTML) — same XSS posture as
// renderDistBar, though these labels are static.
function renderCoverageBar(matched, missing) {
  const bar = document.getElementById("enrich-coverage-bar");
  const legend = document.getElementById("enrich-coverage-legend");
  const section = document.getElementById("enrich-coverage-section");
  if (!bar || !legend || !section) return;
  const total = matched + missing;
  section.hidden = total === 0;
  bar.textContent = "";
  legend.textContent = "";
  if (total === 0) return;
  const segs = [
    { label: "Matched", count: matched, cov: "matched" },
    { label: "Missing", count: missing, cov: "missing" },
  ];
  segs.forEach((seg) => {
    const pct = (seg.count / total) * 100;
    const span = document.createElement("span");
    span.className = "dist-seg";
    span.dataset.cov = seg.cov;
    span.style.width = pct.toFixed(2) + "%";
    span.title = `${seg.label}: ${seg.count} (${pct.toFixed(1)}%)`;
    bar.appendChild(span);

    const item = document.createElement("span");
    item.className = "dist-legend-item";
    item.dataset.cov = seg.cov;
    const swatch = document.createElement("i");
    swatch.className = "dist-swatch";
    item.appendChild(swatch);
    item.appendChild(document.createTextNode(`${seg.label} `));
    const b = document.createElement("b");
    b.textContent = String(seg.count);
    item.appendChild(b);
    legend.appendChild(item);
  });
}

// backupVerdict is a snapshot's verdict with its reason codes, as every
// surface words it (backup.StateWords on the Go side): "VERIFIED", or
// "FAILED: hash-mismatch".
function backupVerdict(state, reasons) {
  const codes = Array.isArray(reasons) ? reasons : [];
  return codes.length ? `${state}: ${codes.join(", ")}` : String(state || "—");
}

// refreshBackups fetches /api/backups and renders into the Settings page's
// Backups panel the count, the newest snapshot with its two verdicts, and
// apart the newest whose database is verified (backlog B653). The payload
// names no path. Errors degrade gracefully — the panel just shows the
// placeholder dashes.
async function refreshBackups() {
  try {
    const data = await API.get("/api/backups");
    const list = data.backups || [];
    setText("backup-count", String(list.length));
    if (list.length > 0) {
      const latest = list[0]; // newest-first
      let files = backupVerdict(latest.filesState, latest.filesReasons);
      if ((latest.filesFailed || []).length) files += ` (${latest.filesFailed.join(", ")})`;
      setText("backup-latest", `${latest.dirName} · ${latest.bridgeVersion}`);
      setText("backup-latest-check",
        `database ${backupVerdict(latest.databaseState, latest.databaseReasons)}, files ${files}`);
    } else {
      setText("backup-latest", "no snapshots yet");
      setText("backup-latest-check", "—");
    }
    const verified = data.newestVerified;
    setText("backup-verified", verified ? `${verified.dirName} · ${agoOrDash(verified.createdAt)}` : "none yet");
  } catch {
    // Quietly leave the placeholders alone.
  }
}

// CERT_EXPIRY_WARNING_MS mirrors servertls.ExpiryWarningWindow — the 30
// days `bridge doctor`, `bridge cert info` and the startup warning all
// grade against — and CERT_EXPIRING_SOON_MS is the console's own,
// narrower red band beneath it.
//
// Milliseconds because that is what Date arithmetic yields, and the
// comparison is against an exact remaining DURATION, never a day count:
// `Math.floor(ms / 86400000)` and the server's `DaysUntilExpiry` both
// truncate toward zero, so 30 days 23 hours reads as 30 and a tile
// keyed on `<= 30` says "expiring" about a certificate every CLI
// surface calls healthy. #951 moved the Go side off the day count for
// exactly this; these two constants are what let all three tiles here
// follow. Shared rather than repeated: three copies of a threshold is
// how two of them came to be green when the third was yellow.
const CERT_EXPIRY_WARNING_MS = 30 * 24 * 60 * 60 * 1000;
const CERT_EXPIRING_SOON_MS = 7 * 24 * 60 * 60 * 1000;

// certExpiryBadge is the ONE ladder all three cert tiles grade with —
// self-signed, Tailscale and autocert — taking the milliseconds of
// validity remaining and returning the badge markup, or "" for healthy.
//
// A shared function and not three copies, because three copies is
// precisely what this PR is about: the 30-day threshold was spelled in
// each tile, two of them rendered the band in `.badge.running` (green,
// the healthy colour) under the word "expiring", and only the third was
// ever corrected. Sharing the CONSTANTS alone would have left the same
// shape one level down — the ordering is as driftable as the numbers.
//
// The ordering is the load-bearing part. `left <= 0` satisfies the
// seven-day test too, so an expired certificate reads as "expiring
// soon" — future tense about something that has already happened —
// unless expired is checked FIRST. That was the state of the Tailscale
// and autocert tiles, whose day count was clamped at `Math.max(0, …)`;
// only the self-signed one had the split. (Gemini and CodeRabbit on
// #952, one finding each, converging on this function.)
//
// Milliseconds rather than a day count throughout: `DaysUntilExpiry`
// and `Math.floor(ms / 86_400_000)` both truncate toward zero, so 30
// days 23 hours reads as 30 and a tile keyed on it disagrees with every
// CLI surface about the same certificate.
function certExpiryBadge(left) {
  if (left <= 0) return '<span class="badge danger">expired</span> ';
  if (left <= CERT_EXPIRING_SOON_MS) return '<span class="badge danger">expiring soon</span> ';
  if (left <= CERT_EXPIRY_WARNING_MS) return '<span class="badge warn">expiring</span> ';
  return "";
}

// certValidityText is the ONE phrase all three cert tiles use for how
// much of the window is left — the sibling of certExpiryBadge's ONE
// ladder, derived from the same signed `left`, so the badge and the
// sentence beside it cannot disagree.
//
// The tailnet and autocert tiles used `Math.max(0, …)`, which came from
// the pre-#952 ladder: that one had no expired arm, so the badge could
// only ever say "expiring" and clamping the count at zero read as
// "today". #952 swapped in certExpiryBadge — which returns `expired` for
// `left <= 0` — and left the text alone, so an expired certificate
// rendered `expired · expires in 0 days`. Past tense against future
// tense, on the surface where the operator chooses between rotating now
// and scheduling it.
//
// The self-signed tile reached the same place from the other side. It
// displayed `daysUntilExpiry`, which Inspect forces NEGATIVE past
// NotAfter on purpose (the -1 sentinel, and the true count beyond it),
// so a certificate forty days dead rendered `expired 8/1/2026
// (-40 days)`.
//
// Magnitude only — the tense carries the direction. "Today" gets its own
// wording at both ends because "expires in 0 days" and "expired 0 days
// ago" are the two spellings this function exists to remove.
//
// The whole count is a CALENDAR question, not a 24-hour one, because
// the number is printed beside `when.toLocaleDateString()` and has to
// agree with it. "Today" got the calendar in #962 and the days after it
// kept `Math.round` over a duration, which disagrees with the date in
// both directions: 47 hours from 00:30 reads "in 2 days" beside
// TOMORROW's date, and 25.5 hours from 23:30 reads "in 1 day" beside
// the day after tomorrow. Same sentence, same defect, one row down
// (CodeRabbit on #962).
//
// `now` is derived from the caller's own `left` rather than read again,
// so the badge and the phrase cannot drift and a test can drive any
// instant without touching the clock.
//
// Date.UTC over the LOCAL Y/M/D is the standard calendar-difference
// idiom and is DST-safe for the reason the same-day test is: a 23- or
// 25-hour day changes the duration between two instants, not which
// calendar date each falls on, and the two UTC midnights it builds are
// exactly N×86_400_000 apart by construction.
function certValidityText(left, when) {
  const now = new Date(when.getTime() - left);
  if (
    when.getFullYear() === now.getFullYear() &&
    when.getMonth() === now.getMonth() &&
    when.getDate() === now.getDate()
  ) {
    return left > 0 ? "expires today" : "expired today";
  }
  // Calendar days between the two local dates, which is at least one by
  // construction: the test above has already ruled out the same date,
  // and two different dates' midnights are a whole number of days
  // apart. The duration form needed a Math.max(1, …) here — two hours
  // across midnight rounds to zero, reprinting the "0 days" wording
  // this function exists to remove — and clamping calendar arithmetic
  // would only suggest it can produce a zero (Gemini on #971).
  const midnight = (d) => Date.UTC(d.getFullYear(), d.getMonth(), d.getDate());
  const days = Math.abs(midnight(when) - midnight(now)) / 86_400_000;
  const plural = days === 1 ? "" : "s";
  return left > 0 ? `expires in ${days} day${plural}` : `expired ${days} day${plural} ago`;
}

// refreshCertInfo populates the "Expires" line under the TLS
// fingerprint panel (Settings → Networking) with the live cert's
// validity. Errors degrade silently — the panel just shows the
// placeholder dashes. Self-guards via `if (!cell) return` so calling
// it from a page that doesn't render the panel is a no-op.
//
// The ladder grades BOTH ends of the window, in order:
//
//   not yet valid → red, and the START date rather than the end
//   expired       → red
//   ≤7 days       → red
//   ≤30 days      → yellow
//   otherwise     → the plain count, no badge
//
// The near end comes first because it is the one `daysUntilExpiry`
// cannot express: a certificate starting in 30 days still has ~426 days
// of NotAfter ahead of it, so grading the day count alone rendered a
// comfortable `(426 days)` with no badge about a certificate every
// paired device refuses — the same blind spot `bridge doctor` and the
// serve-time warning had before PR #950. `notBefore` has always been on
// this payload (`/api/cert` marshals servertls.CertInfo), so this is a
// client-side fix with no wire change.
//
// The expired band is split out of `days <= 7` for the same reason
// `bridge cert info` splits it: Inspect forces a -1 sentinel past
// NotAfter, so an expired certificate reached that arm and was
// announced as "expiring soon" — future tense about something that has
// already happened.
async function refreshCertInfo() {
  const cell = document.getElementById("cert-expiry");
  if (!cell) return;
  try {
    const info = await API.get("/api/cert");
    if (!info?.notAfter) {
      cell.textContent = "—";
      return;
    }
    const when = new Date(info.notAfter);
    const starts = info.notBefore ? new Date(info.notBefore) : null;
    if (starts && starts.getTime() > Date.now()) {
      // Named for the CAUSE, not the symptom: the operator's next
      // question is "why", and on this hardware the answer is almost
      // always a host clock that was ahead when the cert was minted.
      // The CLI carries the full remedy (`bridge cert info`), which is
      // where it can be acted on — rotating from here would mint the
      // same wrong dates again.
      cell.innerHTML =
        '<span class="badge danger">not valid yet</span> ' +
        `starts ${starts.toLocaleDateString()} — check the host clock`;
      return;
    }
    // GRADED ON THE EXACT REMAINING TIME, never on `daysUntilExpiry` —
    // see certExpiryBadge, which is the one ladder all three tiles use.
    // The DISPLAY comes from the same number via certValidityText, for
    // the same reason: `daysUntilExpiry` is forced negative past
    // NotAfter, so showing it rendered `(-40 days)` beside the badge.
    const left = when.getTime() - Date.now();
    const badge = certExpiryBadge(left);
    cell.innerHTML = `${badge}${certValidityText(left, when)} (${when.toLocaleDateString()})`;
  } catch {
    cell.textContent = "—";
  }
}

// renderTailscaleTile updates the Status / Node / Cert dl rows and the
// "iOS clients reach the bridge over Tailscale at <url>" hint. State
// machine matches the plan's 5-cell breakdown, and what was added since:
//
//   • disablePending=true                    → "Off after a restart": the mode is saved as
//                                              disabled, but this process still has its
//                                              built-in node (backlog B1839). Shown on a
//                                              public bridge too, which hides the rest
//   • starting=true                          → "Starting…": the built-in node isn't up yet
//                                              and the bridge keeps trying (backlog B1982)
//   • CLIAvailable=false, lastError empty    → tile hidden (host has no Tailscale)
//   • CLIAvailable=false, lastError set      → tile shown with the recovery message
//                                              (e.g. tailscale.mode=disabled sentinel)
//   • magic-DNS empty                        → "MagicDNS not enabled"
//   • lastError set                          → "Cert error" + the LastError text
//   • cert present + fresh                   → "✓ HTTPS certs enabled"
//   • cert absent / expiry within 14 days    → "Detecting…" / "Minting"
//
// The CLIAvailable=false-but-lastError-set branch was added so the
// disabled-mode sentinel ("Tailscale integration disabled. To enable,
// set tailscale.mode...") reaches operators in the admin UI; the
// pre-fix gate `if (!s || !s.cliAvailable)` hid the panel
// unconditionally on cliAvailable=false, so the recovery message
// was never visible (Qodo on PR #148).
function renderTailscaleTile(s) {
  const panel = document.getElementById("tailscale-panel");
  if (!panel) return;
  // Public/autocert mode: the Tailscale auto-pilot doesn't apply at all
  // (the bridge serves an LE cert on its public domain, not a tailnet
  // magic-DNS cert). Hide the tile entirely so it can never render a
  // misleading "Disabled" badge on a VPS where Tailscale was never the
  // point. The built-in node works there, though, so an off that waits for
  // a restart is said.
  if (s?.publicMode && !s.disablePending) {
    panel.hidden = true;
    return;
  }
  if (!s || (!s.cliAvailable && !s.lastError)) {
    panel.hidden = true;
    return;
  }
  panel.hidden = false;

  const statusEl = document.getElementById("tailscale-status");
  const nodeEl = document.getElementById("tailscale-node");
  const certEl = document.getElementById("tailscale-cert");
  const noteEl = document.getElementById("tailscale-magicdns-url");
  const uploadsEl = document.getElementById("tailscale-uploads");
  const uploadsLabel = document.getElementById("tailscale-uploads-label");

  // Status badge — pick state machine first cell that matches.
  // Disabled-mode sentinel takes precedence over the generic "Error"
  // branch so an intentionally-disabled bridge doesn't render a red
  // "Error" badge that would send operators chasing an imaginary
  // misconfiguration. Detected via the cliAvailable=false +
  // lastError-set combination, which is uniquely produced by
  // tailscaleAdminSource.Status() in disabled mode (cli/tsnet
  // success paths set cliAvailable=true; cli/tsnet failure paths
  // set cliAvailable=true with an error suffix).
  // The configured mode (s.mode) disambiguates two states that used to
  // collapse into an identical misleading "Disabled" badge:
  //   - mode === "disabled": the operator genuinely turned it off. With
  //     disablePending the built-in node goes only at the next restart,
  //     so that comes first, in words that hold for a node that runs,
  //     starts or failed.
  //   - mode === "cli"/"tsnet" but !cliAvailable: the mode is set but the
  //     auto-pilot isn't running (tailscale CLI missing on this host, or
  //     a mode change in Settings that needs a restart to apply). The
  //     server's lastError now spells out which — show it, but don't call
  //     it "Disabled" (it isn't), which sent operators chasing the wrong fix.
  let badgeClass = "idle", badgeText = "Detecting…", suffix = "";
  if (s.disablePending) {
    badgeClass = "warn";
    badgeText = "Off after a restart";
    const why = s.lastError || "Until then the bridge may stay reachable through its built-in Tailscale node.";
    suffix = ` <span class="hint">${escapeHTML(why)}</span>`;
  } else if (s.mode === "disabled") {
    badgeClass = "idle";
    badgeText = "Disabled";
    if (s.lastError) suffix = ` <span class="hint">${escapeHTML(s.lastError)}</span>`;
  } else if (s.starting) {
    badgeClass = "warn";
    badgeText = "Starting…";
    suffix = ` <span class="hint">Not connected yet. The bridge keeps trying. If Tailscale asks for a sign-in, open the latest link in the bridge's log. To read it, open Diagnostics, Export logs, choose Everything and Last 24 hours, leave redaction off and download the log. If it asks for approval, approve this device in Tailscale's admin console.</span>`;
  } else if (!s.cliAvailable && s.lastError) {
    badgeClass = "idle";
    badgeText = "Inactive";
    suffix = ` <span class="hint">${escapeHTML(s.lastError)}</span>`;
  } else if (s.lastError) {
    badgeClass = "danger";
    badgeText = "Error";
    suffix = ` <span class="hint">${escapeHTML(s.lastError)}</span>`;
  } else if (!s.magicDNSName) {
    badgeClass = "running";
    badgeText = "MagicDNS not enabled";
  } else if (s.certPresent) {
    badgeClass = "running";
    badgeText = "HTTPS certs enabled";
  } else {
    badgeClass = "idle";
    badgeText = "No cert yet";
  }
  if (statusEl) {
    statusEl.innerHTML = `<span class="badge ${badgeClass}">${escapeHTML(badgeText)}</span>${suffix}`;
  }

  if (nodeEl) {
    nodeEl.textContent = s.magicDNSName || s.nodeName || "—";
  }

  if (certEl) {
    // The built-in node says it has a certificate, not when it ends.
    if (!s.certPresent || !s.certNotAfter) {
      certEl.textContent = "—";
    } else {
      const when = new Date(s.certNotAfter);
      const left = when.getTime() - Date.now();
      const tooltip = s.certPath ? ` title="${escapeHTML(s.certPath)}"` : "";
      const badge = certExpiryBadge(left);
      certEl.innerHTML = `${badge}<span${tooltip}>${certValidityText(left, when)} (${when.toLocaleDateString()})</span>`;
    }
  }

  // What holds the embedded node's diagnostic-log uploads off where the
  // setting allows them (backlog B749), in a row of its own, so a node the
  // tailnet accepted keeps its badge. Text, never HTML.
  if (uploadsEl && uploadsLabel) {
    uploadsEl.textContent = s.uploadsHeldOff || "";
    uploadsEl.hidden = !s.uploadsHeldOff;
    uploadsLabel.hidden = !s.uploadsHeldOff;
  }

  if (noteEl) {
    // Use the backend-composed MagicDNSURL so the link reflects the
    // actual `cfg.ListenAddress` port, not a hard-coded :7788
    // (CodeRabbit on PR #102 — operators on non-default listen ports
    // would otherwise see the wrong URL during a manual pair recovery).
    // Fall back to the bare hostname if the backend couldn't compose
    // the URL (e.g. listen port is `:0` in test mode).
    noteEl.textContent = s.magicDNSURL || s.magicDNSName || "—";
  }
}

// bindTailscaleRefreshButton wires the "Re-mint cert" button. Disables
// the button + flips it to "Minting…" while the request is in flight
// to absorb impatient double-clicks before they reach Let's Encrypt's
// per-domain rate limits. The auto-pilot also rate-limits server-side
// (30s window) — the disabled state is the UX layer of the same
// defence.
function bindTailscaleRefreshButton() {
  const btn = document.getElementById("tailscale-refresh");
  if (!btn) return;
  btn.addEventListener("click", async () => {
    const oldText = btn.textContent;
    setDisabled(btn, true);
    btn.textContent = "Minting…";
    try {
      const s = await API.post("/api/tailscale/refresh-cert");
      renderTailscaleTile(s);
    } catch (err) {
      alert("Re-mint failed: " + (err?.message ?? "unknown error"));
    } finally {
      btn.textContent = oldText;
      setDisabled(btn, false);
    }
  });
}

// autocertPollTimer holds the active setInterval handle so a
// re-entrant `initSettings()` (SPA navigation re-fires init on
// every page change back to Settings) clears the previous one
// before starting the next. Without this, polling stacks across
// every Settings visit and the bridge's /api/autocert/status
// gets hammered with duplicate requests. CodeRabbit Major review
// on PR #293.
let autocertPollTimer = null;

// refreshAutocertTile fetches /api/autocert/status and repaints
// the autocert panel on the Settings page. Hides the panel when
// Domain is empty (autocert.enabled=false or no autocert closure
// wired) so loopback installs see zero clutter.
//
// State machine:
//   • empty Domain               → tile hidden
//   • LastError set              → "Error" badge + the LastError text
//   • cert absent (no NotAfter)  → "Minting…" / "No cert yet"
//   • cert present + fresh       → "✓ HTTPS cert active" + days remaining
//   • cert present + expiring    → "expiring soon" badge alongside the days
//
// Only the Settings page hosts the autocert panel, so this is a
// noop on other pages (the getElementById returns null).
async function refreshAutocertTile() {
  const panel = document.getElementById("autocert-panel");
  if (!panel) return;
  let snap;
  try {
    snap = await API.get("/api/autocert/status");
  } catch {
    panel.hidden = true;
    return;
  }
  if (!snap || !snap.domain) {
    panel.hidden = true;
    return;
  }
  panel.hidden = false;

  const statusEl = document.getElementById("autocert-status");
  const domainEl = document.getElementById("autocert-domain");
  const expiryEl = document.getElementById("autocert-expiry");

  let badgeClass = "idle", badgeText = "Detecting…", suffix = "";
  if (snap.lastError) {
    badgeClass = "danger";
    badgeText = "Error";
    suffix = ` <span class="hint">${escapeHTML(snap.lastError)}</span>`;
  } else if (snap.certPresent) {
    badgeClass = "running";
    badgeText = "HTTPS cert active";
  } else {
    // badgeClass stays "idle" (the default) — no need to re-assign (S4165).
    badgeText = "Minting…";
  }
  if (statusEl) {
    statusEl.innerHTML = `<span class="badge ${badgeClass}">${escapeHTML(badgeText)}</span>${suffix}`;
  }
  if (domainEl) domainEl.textContent = snap.domain || "—";
  if (expiryEl) {
    if (!snap.certPresent || !snap.notAfter) {
      expiryEl.textContent = "—";
    } else {
      const when = new Date(snap.notAfter);
      const left = when.getTime() - Date.now();
      const badge = certExpiryBadge(left);
      expiryEl.innerHTML = `${badge}${certValidityText(left, when)} (${when.toLocaleDateString()})`;
    }
  }
}

// bindInstallButton attaches the click handler to the Install &
// restart button. No-op when btn is null (server didn't render the
// button at first paint, e.g. the platform doesn't support install
// or no update was known). The renderUpdateTile path uses the same
// helper when it dynamically materialises the button mid-session.
function bindInstallButton(btn) {
  if (!btn) return;
  btn.addEventListener("click", async () => {
    const supervised = btn.dataset.supervised === "true";
    const prompt = supervised
      ? "Install the new bridge release and restart?\n\nActive iOS downloads will be interrupted and will need to be retried."
      : "Install the new bridge release and stop the bridge?\n\nThis bridge isn't running under a service manager, so it won't auto-restart — you'll need to start it manually after the install. Active iOS downloads will be interrupted and will need to be retried.";
    if (!confirm(prompt)) return;
    await runInstall(btn, false);
  });
}

// runInstall hits POST /api/updates/install (with ?force=1 if the
// user opted past the active-downloads guard) and then POSTs
// /api/restart. The two requests are kept distinct so the install
// vs. restart failure modes stay distinguishable in the UI; the
// server-side handlers are also separate (see admin.go routing) so
// the `force` semantics only affect install, not restart. Recursive
// retry-with-force keeps the call site clean.
async function runInstall(btn, force) {
  const supervised = btn.dataset.supervised === "true";
  const oldText = btn.textContent;
  setDisabled(btn, true);
  btn.textContent = "Installing…";
  try {
    const path = force ? "/api/updates/install?force=1" : "/api/updates/install";
    const installed = await API.post(path);
    // A version that predates the settings check is installed without
    // one: say so before the restart that starts it.
    if (installed?.installWarning) {
      alert(installed.installWarning);
    }
    btn.textContent = supervised ? "Restarting…" : "Stopping…";
    // AWAIT the restart now, where the old code deliberately did not.
    // The handler drains in-flight streams first, so the response marks
    // the moment the exit is actually imminent — starting the 2.5 s
    // reload timer before that would land the operator on a page served
    // by the OLD process, which then restarts under them.
    //
    // Failures are swallowed on purpose: the connection dropping mid-read
    // is the expected shape of a server on its way out, and the reload
    // below recovers either way.
    await fetch("/api/restart", {
      method: "POST",
      headers: { "content-type": "application/json" },
    }).catch(() => {});
    if (supervised) {
      setTimeout(() => window.location.reload(), 2500);
    } else {
      btn.textContent = "Stopped — start manually";
      // Bail before the finally-style cleanup; the bridge is on
      // its way out and the operator now needs to restart it
      // from a shell.
    }
  } catch (err) {
    // By the code, never the prose: a refusal of the settings is a 409 too,
    // and its message names a line, which can be line 409.
    if (err.code === "active-sessions") {
      const proceed = confirm("Active downloads are in flight — installing now will interrupt them and could glitch any iOS device currently playing a track.\n\nInstall anyway?");
      if (proceed) {
        return runInstall(btn, true);
      }
    } else {
      alert("Install failed: " + err.message);
    }
    btn.textContent = oldText;
    setDisabled(btn, false);
  }
}

// renderUpdateTile writes the Settings page's Updates panel from a whole
// status, as an updates frame or a Check now answer carries it. Every row
// is written from what the status says, so a status that leaves a field
// out hides that field's row: hand it nothing partial (a Check now whose
// request fails shows its error through showUpdateCheckFailure instead).
// Mirrors the server-rendered first paint in templates/settings.html.
//
// The release-notes anchor is created fresh on each render rather than
// preserved from the prior tree — `status.innerHTML = ...` wipes the
// node, so caching a reference to it is a use-after-detach bug (PR #41
// CodeRabbit review): once the tile transitions through "up to date"
// or "check failed", a subsequent "update available" response could no
// longer surface the link.
function renderUpdateTile(u) {
  // Jobs-page status line (guarded — the Settings panel below has its
  // own richer rendering).
  if (u && document.getElementById("job-upd-status")) {
    setText("job-upd-status", updateStatusLine(u));
  }
  const status = document.getElementById("update-status");
  const lastCheck = document.getElementById("update-last-check");
  const lastError = document.getElementById("update-last-error");
  if (!status) return;

  // Update checks off (update.checkEnabled, backlog B761): the status says
  // so, and the panel offers neither Check now nor Install, which the server
  // refuses with 409 update-checks-off while they are off. Only an explicit
  // false is off, as the server sends it. Roll back is not the switch's.
  const checksOff = u?.checkEnabled === false;
  const checkBtn = document.getElementById("update-check");
  if (checkBtn) checkBtn.hidden = checksOff;

  // Add or remove the "Install & restart" button to match the
  // server-rendered first-paint logic. The button only exists when
  // the platform supports self-install AND an update is available.
  // Without this, a "checking…" → "update available" transition
  // mid-session would leave a paired client without a button.
  // Roll back is revealed only where the rollback would run: a previous
  // binary actually on disk, and an install marker that does not refuse
  // it (canRollback; where the marker refuses, the Rollback row below
  // says why). It is deliberately NOT gated on updateAvailable: the case
  // it exists for is "the version I just installed is broken", where by
  // definition there is no newer release to offer.
  const rollbackBtn = document.getElementById("update-rollback");
  if (rollbackBtn) rollbackBtn.hidden = !u?.canRollback;

  // The Updates panel's own actions, which hold Check now: the page's first
  // .panel-actions is the Tailscale panel's (backlog B1847).
  const actions = checkBtn?.closest(".panel-actions");
  let installBtn = document.getElementById("update-install");
  if (actions) {
    const should = u?.updateAvailable && u?.canInstall && !checksOff;
    if (should && !installBtn) {
      // Mirror the supervision-aware label + dataset attribute the
      // server-rendered first-paint path emits — without this the
      // dynamic-create branch would always render "Install &
      // restart" + supervised=undefined, defeating the supervision
      // gate when the operator was on the dashboard during a
      // mid-session "checking…" → "update available" transition.
      // The parent `.panel-actions` carries the flag at first
      // paint so we can read it here without re-fetching from
      // /api/settings. (Qodo on PR #124.)
      const supervised = actions.dataset.supervised === "true";
      installBtn = document.createElement("button");
      installBtn.type = "button";
      installBtn.id = "update-install";
      installBtn.className = "btn btn-primary";
      installBtn.dataset.supervised = supervised ? "true" : "false";
      installBtn.textContent = supervised ? "Install & restart" : "Install & stop";
      bindInstallButton(installBtn);
      actions.insertBefore(installBtn, actions.firstChild);
    } else if (!should && installBtn) {
      installBtn.remove();
    }
  }

  if (checksOff) {
    status.innerHTML = `<span class="badge idle">update checks off</span>`;
  } else if (u?.updateAvailable && u?.latestVersion) {
    status.innerHTML = `<span class="badge running">update available</span><span>· <code>${escapeHTML(u.latestVersion)}</code></span>`;
    if (u.releaseNotesURL) {
      const notes = document.createElement("a");
      notes.id = "update-notes";
      notes.href = u.releaseNotesURL;
      notes.target = "_blank";
      notes.rel = "noopener";
      notes.textContent = "release notes";
      status.appendChild(document.createTextNode(" "));
      status.appendChild(notes);
    }
  } else if (u?.latestVersion) {
    status.innerHTML = `<span class="badge idle">up to date</span><span>· latest <code>${escapeHTML(u.latestVersion)}</code></span>`;
  } else if (u?.lastError) {
    status.innerHTML = `<span class="badge idle">check failed</span>`;
  } else if (u && isUpdateLastCheckZero(u)) {
    // Distinguish "no check has fired yet" from "check is in
    // flight". Pre-fix the operator saw "checking…" for hours
    // because the default poll interval is 6h and no first check
    // had run after a fresh bridge start. (User feedback on PR
    // #129.)
    status.innerHTML = `<span class="badge idle">scheduled</span>`;
  } else {
    status.innerHTML = `<span class="badge idle">checking…</span>`;
  }

  if (lastCheck && u) {
    if (isUpdateLastCheckZero(u)) {
      // Server marshals Go's `time.Time{}` zero value as
      // `0001-01-01T00:00:00Z` over the wire. The prior
      // truthy-string check missed it and `formatTimeAgo` cheerfully
      // rendered "739736d ago". Render "never" instead.
      lastCheck.textContent = "never";
    } else if (u.lastCheck) {
      lastCheck.textContent = formatTimeAgo(new Date(u.lastCheck));
    }
  }
  if (lastError) {
    if (u?.lastError) {
      lastError.innerHTML = `<code>${escapeHTML(u.lastError)}</code>`;
      lastError.hidden = false;
      const dt = lastError.previousElementSibling;
      if (dt) dt.hidden = false;
    } else {
      lastError.hidden = true;
      lastError.innerHTML = "";
      const dt = lastError.previousElementSibling;
      if (dt) dt.hidden = true;
    }
  }
  // DeferredReason: the auto-installer's gate refused this cycle
  // (currently MinClientVersion compat). Surface as a yellow
  // "deferred" badge so the operator can see why an available
  // update isn't installing automatically.
  const deferred = document.getElementById("update-deferred");
  if (deferred) {
    if (u?.deferredReason) {
      deferred.innerHTML = `<span class="badge running">deferred</span> ${escapeHTML(u.deferredReason)}`;
      deferred.hidden = false;
      const dt = deferred.previousElementSibling;
      if (dt) dt.hidden = false;
    } else {
      deferred.hidden = true;
      deferred.innerHTML = "";
      const dt = deferred.previousElementSibling;
      if (dt) dt.hidden = true;
    }
  }
  // RollbackRefusal: a previous binary is on disk and the rollback would
  // refuse to put it back (the version installed has opened the data dir,
  // or the install marker cannot be read), so Roll back stays hidden and
  // this row says why, in the rollback's own words (backlog B707).
  const refusal = document.getElementById("update-rollback-refused");
  if (refusal) {
    if (u?.rollbackRefusal) {
      refusal.innerHTML = `<span class="badge idle">unavailable</span> ${escapeHTML(u.rollbackRefusal)}`;
      refusal.hidden = false;
      const dt = refusal.previousElementSibling;
      if (dt) dt.hidden = false;
    } else {
      refusal.hidden = true;
      refusal.innerHTML = "";
      const dt = refusal.previousElementSibling;
      if (dt) dt.hidden = true;
    }
  }
  // Probation: an install of the running version awaits its confirmation,
  // which a start that has answered and stayed up makes (backlog B660). The
  // row says where it stands, in the running start's own words, and its
  // badge is the level: "on probation", or "warn" or "fail".
  const probation = document.getElementById("update-probation");
  if (probation) {
    if (u?.probation) {
      const onProbation = u.probationLevel === "ok";
      const badge = onProbation ? "on probation" : escapeHTML(u.probationLevel ?? "");
      probation.innerHTML = `<span class="badge ${onProbation ? "idle" : "warn"}">${badge}</span> ${escapeHTML(u.probation)}`;
      probation.hidden = false;
      const dt = probation.previousElementSibling;
      if (dt) dt.hidden = false;
    } else {
      probation.hidden = true;
      probation.innerHTML = "";
      const dt = probation.previousElementSibling;
      if (dt) dt.hidden = true;
    }
  }
}

// showUpdateCheckFailure shows why a Check now's request failed (the
// bridge not reached, or an answer that is not a 2xx) in the Updates
// panel's Last error row, with its label, and leaves every other row as
// the last status rendered it (backlog B720). It renders no status. The
// catch used to hand renderUpdateTile the error alone, which hid Roll
// back, Install and the Held update and Rollback rows and read "check
// failed" and "Last check: never"; and the stream sends an updates frame
// only when the status's bytes change, so nothing put them back while the
// status stood. The next status rendered, from an updates frame or the
// next Check now's answer, writes this row from what that status carries;
// no timer clears it.
function showUpdateCheckFailure(message) {
  const lastError = document.getElementById("update-last-error");
  if (!lastError) return;
  lastError.innerHTML = message
    ? `Check now failed: <code>${escapeHTML(message)}</code>`
    : "Check now failed.";
  lastError.hidden = false;
  const dt = lastError.previousElementSibling;
  if (dt) dt.hidden = false;
}

function escapeHTML(s) {
  return String(s).replace(/[&<>"']/g, (c) => ({
    "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;",
  }[c]));
}

function formatTimeAgo(d) {
  const sec = Math.max(0, Math.floor((Date.now() - d.getTime()) / 1000));
  if (sec < 60) return `${sec}s ago`;
  if (sec < 3600) return `${Math.floor(sec / 60)}m ago`;
  if (sec < 86400) return `${Math.floor(sec / 3600)}h ago`;
  return `${Math.floor(sec / 86400)}d ago`;
}

// formatTimeUntil is the FUTURE counterpart. formatTimeAgo clamps at zero, so
// feeding it a future timestamp renders "0s ago" — which for a trash expiry
// says the entry is going away right now when it has a week left. A wrong
// answer that looks like a real one, so the two are kept separate.
function formatTimeUntil(d) {
  const sec = Math.floor((d.getTime() - Date.now()) / 1000);
  if (sec <= 0) return "any moment";
  if (sec < 3600) return `in ${Math.max(1, Math.floor(sec / 60))}m`;
  // ROUND, not floor, on the coarse buckets. A 7-day window read back
  // milliseconds after the delete is 6.9999 days, and flooring it renders
  // "in 6d" — which reads as a bug immediately after an action that
  // promised a week. The most this over-states is half a bucket.
  if (sec < 86400) return `in ${Math.round(sec / 3600)}h`;
  return `in ${Math.round(sec / 86400)}d`;
}

function setText(id, v) {
  const el = document.getElementById(id);
  if (el) el.textContent = String(v);
}

// --- library ---

// --- Sidebar space meter ----------------------------------------------------
//
// Three numbers, because "free" alone cannot answer the question a quota user
// has. Trash does not free space until it is purged, so the reclaimable figure
// sits next to the free one — otherwise an operator at the ceiling is told they
// are stuck when they are one click from not being.
//
// Progressive: the widget stays hidden unless a floor or quota is configured,
// or free space is already inside twice the floor.
async function refreshSpaceMeter() {
  const el = document.getElementById("space-meter");
  if (!el) return;
  let sp;
  try {
    sp = await API.get("/api/library/space");
  } catch {
    return; // a missing number degrades the widget, it does not break the page
  }
  if (!sp || !sp.probed) return;
  const near = sp.minFreeBytes > 0 && sp.freeBytes < sp.minFreeBytes * 2;
  if (!sp.configured && !near) return;

  el.hidden = false;
  el.classList.toggle("low", sp.minFreeBytes > 0 && sp.freeBytes <= sp.minFreeBytes);

  const used = sp.totalBytes > 0 ? sp.totalBytes - sp.freeBytes : sp.libraryBytes;
  const denom = sp.totalBytes > 0 ? sp.totalBytes : used + sp.freeBytes;
  const fill = document.getElementById("space-meter-fill");
  if (fill && denom > 0) fill.style.width = `${Math.min(100, Math.round((used / denom) * 100))}%`;

  const text = document.getElementById("space-meter-text");
  if (!text) return;
  text.replaceChildren();
  text.appendChild(document.createTextNode(`${formatBytes(sp.freeBytes)} free`));
  if (sp.reclaimableBytes > 0) {
    text.appendChild(document.createTextNode(" · "));
    const btn = document.createElement("button");
    btn.type = "button";
    btn.className = "space-meter-reclaim";
    btn.textContent = `${formatBytes(sp.reclaimableBytes)} in trash`;
    // boostNavigate, NOT location.href: a full page load destroys the DOM and
    // with it the <audio> element, stopping playback. Surviving navigation to
    // an operator page is the whole point of the partial-boost router.
    btn.addEventListener("click", () => { boostNavigate("/library"); });
    text.appendChild(btn);
  }
}

// --- Trash ------------------------------------------------------------------
//
// Deleting moves files into a hidden folder inside the library rather than
// unlinking them, so this panel is where the space actually comes back: an
// operator who deleted to make room and never emptied the trash is still full.
// That is why the summary leads with what emptying would reclaim.

function initTrash() {
  const panel = document.getElementById("trash-panel");
  if (!panel) return;
  API.get("/api/settings")
    .then((cfg) => {
      if (!cfg || !cfg.allowDelete) return;
      panel.hidden = false;
      document.getElementById("trash-empty")?.addEventListener("click", emptyTrash);
      refreshTrash();
    })
    .catch(() => {});
}

async function refreshTrash() {
  const body = document.getElementById("trash-body");
  const table = document.getElementById("trash-table");
  if (!body) return;
  let entries;
  try {
    entries = await API.get("/api/library/trash");
  } catch {
    return;
  }
  body.replaceChildren();
  const total = (entries || []).reduce((n, e) => n + e.size, 0);
  const empty = !entries || entries.length === 0;
  table.hidden = empty;
  document.getElementById("trash-empty").disabled = empty;
  setText(
    "trash-summary",
    empty
      ? "Nothing in the trash."
      : `${entries.length} file${entries.length === 1 ? "" : "s"} · ${formatBytes(total)} — ` +
        `emptying the trash is what returns this space.`,
  );
  for (const e of entries || []) {
    const tr = document.createElement("tr");
    const path = document.createElement("td");
    path.textContent = e.originalPath;
    const size = document.createElement("td");
    size.textContent = formatBytes(e.size);
    const when = document.createElement("td");
    when.textContent = formatTimeAgo(new Date(e.trashedAt));
    const exp = document.createElement("td");
    exp.textContent = formatTimeUntil(new Date(e.expiresAt));
    const act = document.createElement("td");
    const btn = document.createElement("button");
    btn.type = "button";
    btn.className = "btn";
    btn.textContent = "Restore";
    btn.addEventListener("click", () => restoreTrash(e.id));
    act.appendChild(btn);
    tr.append(path, size, when, exp, act);
    body.appendChild(tr);
  }
}

async function restoreTrash(id) {
  try {
    const res = await API.post("/api/library/trash/restore", { ids: [id] });
    const failed = (res.outcomes || []).find((o) => o.status === "failed");
    setText("trash-status", failed ? `Could not restore: ${failed.reason}` : "Restored.");
  } catch (e) {
    setText("trash-status", e?.message ? e.message : String(e));
  }
  refreshTrash();
  refreshSpaceMeter();
}

async function emptyTrash() {
  // Deliberately a plain confirm rather than the typed-phrase gate the
  // whole-library variant clear uses: this destroys only what the operator
  // already chose to delete, and it is the documented way to reclaim space,
  // so a high-friction ceremony here would train them to avoid the one
  // action that fixes being full.
  if (!confirm("Permanently delete everything in the trash? This cannot be undone.")) return;
  try {
    const res = await API.delete("/api/library/trash");
    setText("trash-status", `Reclaimed ${formatBytes(res.bytes || 0)}.`);
  } catch (e) {
    setText("trash-status", e?.message ? e.message : String(e));
  }
  refreshTrash();
  refreshSpaceMeter();
}

// --- Upload -----------------------------------------------------------------
//
// The console's file/folder upload. Chunked PUTs against the /api/upload
// routes, which
// is why it can resume and why a 200 MB file is not at the mercy of the admin
// server's ReadTimeout.
//
// Two behaviours here are deliberate rather than incidental:
//
//   * The destination PREVIEW is shown before anything transfers.
//     webkitRelativePath includes the folder you picked, so selecting an artist
//     folder nests one level deeper than selecting one of its albums — and
//     because those land at DIFFERENT paths, nothing collides and you end up
//     with two copies of the same album on disk. Showing the resolved path is
//     the only place that is preventable.
//
//   * Files the server flags as already present are DESELECTED, not removed.
//     The pre-flight warns; it does not decide. A track legitimately on both an
//     album and a compilation is a real library.

const UPLOAD_PARALLEL_FILES = 3;
// A chunk the server rejects as corrupt is re-sent this many extra times.
const UPLOAD_DIGEST_RETRIES = 2;
// OS junk that appears in folders WITHOUT ANYONE PUTTING IT THERE. Filtered on
// the client so it never reaches the preview or the rejection report: an
// operator who drags an album should not be told about a .DS_Store they did
// not create and cannot avoid. The server refuses these too (dot-prefixed
// segments, unaccepted extensions) — this is about not making it their problem.
//
// Mirrors the spirit of manifest.shouldSkipDir, which the scanner applies to
// the same names on the read side.
const UPLOAD_JUNK_NAMES = new Set([
  ".ds_store", ".localized", ".spotlight-v100", ".trashes", ".fseventsd",
  ".temporaryitems", ".appledouble", ".appledesktop", ".documentrevisions-v100",
  "thumbs.db", "desktop.ini", "$recycle.bin", "system volume information",
  "@eadir", ".sync", ".dropbox", ".dropbox.attr",
]);

function isOSJunkPath(path) {
  for (const seg of String(path).split("/")) {
    const low = seg.toLowerCase();
    if (UPLOAD_JUNK_NAMES.has(low)) return true;
    // AppleDouble resource forks: "._01 Track.dsf" beside the real file.
    if (low.startsWith("._")) return true;
  }
  return false;
}

// uploadState is the page's upload: the files staged (picked), the session
// made or carried on for them, and the run under way (run), null between
// runs. A pick replaces it; Cancel and a navigation clear it.
//
// One run owns the page at a time (backlog B797). A run is startUpload's (a
// new upload, or the resume of an interrupted one) or retryUpload's. It takes
// the page and its files and session before its first await
// (beginUploadRun), and until it ends everything that would start or replace
// an upload is refused (setUploadBusy, stageFiles, the drop handler). Every
// continuation of a run asks whether it still owns the page before it touches
// the page or this state (uploadOwns), and whether it may still send right
// before each request (uploadCheckpoint): a run Cancel or a navigation took
// the page from sends nothing new and touches nothing, though a request it had
// already made may finish. Refusing, not superseding: a run superseded by a
// new pick would leave its session with no control on the page, and before
// this a pick while Try again read its session handed the session another
// file's bytes, which no chunk digest sees and no whole-file digest is
// declared to catch.
let uploadState = null;

function initUpload() {
  const panel = document.getElementById("upload-panel");
  if (!panel) return;
  const signal = pageSignal();

  API.get("/api/settings")
    .then((cfg) => {
      if (cfg?.uploadEnabled) {
        panel.hidden = false;
        wireUpload(signal);
        return;
      }
      // Off: explain it HERE and offer the switch here too. On the Roots page
      // this branch simply rendered nothing, which was right when uploading
      // was one panel among several; on a page called "Add music" an empty
      // page is a dead end.
      const off = document.getElementById("upload-disabled-panel");
      if (!off) return;
      off.hidden = false;
      // attachFeatureTray, not a hand-rolled append: buildFeatureTray returns
      // { button, tray } — two elements with a placement relationship — and
      // the helper already encodes where each goes, including the
      // .panel-actions wrapping that a bare append to .panel-head gets wrong.
      attachFeatureTray(off.querySelector(".panel-head"), {
        title: "Uploads",
        blurb: "Adds a drop target on this page. Applies immediately.",
        rows: [{ field: "uploadEnabled", type: "switch", label: "Allow uploads from this console" }],
        link: { href: "/settings", text: "All settings" },
      });
    })
    .catch((e) => {
      // NOT swallowed. A blanket catch here hid a TypeError from appending the
      // wrong thing, so the gear silently never appeared and nothing said why.
      console.error("upload page init", e);
    });
}

function wireUpload(signal) {
  const drop = document.getElementById("upload-drop");
  const filesInput = document.getElementById("upload-files");
  const folderInput = document.getElementById("upload-folder");

  API.get("/api/library/space")
    .then((sp) => {
      // A navigation since the read took the page it was for.
      if (!signal?.aborted) setText("upload-root", sp?.root ? sp.root : "your library");
    })
    .catch(() => {});

  // Surface an interrupted session BEFORE the operator re-picks. A browser
  // cannot reopen files from a previous page load, so resume still needs them
  // to choose the same folder — but knowing the bytes are still there is what
  // makes them choose it rather than give up. The list is the console's, kept
  // across a boosted navigation, and this page's banner starts hidden: draw
  // the list as it stands before reading it, so a read that fails leaves the
  // banner and the list agreeing (B797 round 4).
  renderResumable();
  refreshResumable();
  // Before any upload: what a page with no SubtleCrypto checks (B989).
  uploadLengthOnlyNote();

  filesInput?.addEventListener("change", () => stageFromInput(filesInput));
  folderInput?.addEventListener("change", () => stageFromInput(folderInput));

  for (const evt of ["dragenter", "dragover"]) {
    drop?.addEventListener(evt, (e) => {
      e.preventDefault();
      drop.classList.add("dragging");
    });
  }
  for (const evt of ["dragleave", "drop"]) {
    drop?.addEventListener(evt, () => drop.classList.remove("dragging"));
  }
  drop?.addEventListener("drop", async (e) => {
    e.preventDefault();
    // A div cannot be disabled, so the drop target refuses here while a run
    // owns the page, and the note beside the pickers says why.
    if (uploadState?.run) return;
    // What the page holds as the folder is read: its upload, and how many
    // runs that upload has had (beginUploadRun counts them).
    const staged = uploadState;
    const runs = staged?.runs;
    const picked = await collectFromDataTransfer(e.dataTransfer);
    // Reading a dropped folder takes time. The page it was dropped on may
    // have gone meanwhile (a navigation), its upload been replaced or cleared
    // (a pick, Cancel, a commit's report), or a run begun on it, under way or
    // ended since, its report or the Try again it offers the page's now (a
    // run that ends leaves its upload in place): none of those is staged over.
    if (signal?.aborted || uploadState !== staged || uploadState?.runs !== runs) return;
    stageFiles(picked);
  });

  document.getElementById("upload-resume-discard")?.addEventListener("click", discardResumable);
  document.getElementById("upload-cancel")?.addEventListener("click", resetUpload);
  document.getElementById("upload-start")?.addEventListener("click", startUpload);
  document.getElementById("upload-retry-button")?.addEventListener("click", retryUpload);
  // Stop is the run's alone: it sends nothing more and says it stopped.
  document.getElementById("upload-abort")?.addEventListener("click", () => {
    const run = uploadState?.run;
    if (run) run.aborted = true;
  });

  // A boosted navigation takes the page from its upload: a run under way
  // stops at its next step, and touches nothing on the page that replaces
  // this one, which starts with no upload of its own.
  signal?.addEventListener("abort", () => {
    const run = uploadState?.run;
    if (run) run.aborted = true;
    uploadState = null;
  });
}

// --- Resume -----------------------------------------------------------------
//
// Staged bytes and their durable offsets survive a restart — that is what the
// session manifest is for — but the client used to create a NEW session on
// every pick, so an interruption meant re-uploading everything while the old
// session sat untouched until the sweeper reaped it. The server has always
// listed live sessions with per-file offsets for exactly this.
//
// The constraint that shapes the UX: a browser cannot reopen files from a
// previous page load. Resume therefore cannot be a single button — the
// operator has to re-pick the same folder, and we match what they picked
// against what is already staged.

let resumableSessions = [];

// resumableReads orders the page's reads of that list against the changes the
// page makes to it itself (B797's round 3). The page changes the list where
// it knows the server's answer has changed before a read could say so: a stop
// or a failure, a commit's refusal among them, puts its session on it
// (keepUploadSession), and a commit that succeeded, Discard it once answered,
// or a session's own read that says it is gone takes its session off
// (forgetResumable). Each change advances the generation. A read asked under
// an older generation may have been answered before the change, a session not
// made yet or not committed yet, so its answer changes nothing; nor does a
// read answered after a newer one was taken (believed), or a read that fails.
// A read asked under the current generation is the server's word and replaces
// the list, a session another tab deleted or the server swept going with it.
// Before this the page-load read, answered before Stop's session existed and
// delivered after Stop put it on the list, took it off again, a failed read
// emptied the list, and the same files chosen again started over in a second
// session; and a read answered before a commit listed the committed session
// again.
// The list and this are the console's, kept across a boosted navigation.
const resumableReads = { generation: 0, asked: 0, askedIn: 0, believed: 0 };
// The sessions Discard it is deleting, which no pick resumes until the delete
// has answered (discardResumable).
const resumableDiscarding = new Set();

async function refreshResumable() {
  const banner = document.getElementById("upload-resume");
  if (!banner) return;
  const read = { n: ++resumableReads.asked, generation: resumableReads.generation };
  resumableReads.askedIn = read.generation;
  let sessions;
  try {
    sessions = (await API.get("/api/upload/sessions")) || [];
  } catch {
    // A read that fails says nothing of the list, which stays as it was.
    return;
  }
  // A navigation since the read took the page this banner was on, and the
  // page now shown reads its own.
  if (!banner.isConnected) return;
  if (read.generation !== resumableReads.generation) {
    // The page changed the list since this read was asked. Where no read has
    // been asked since (a commit that lands after its page was left changes
    // the list and asks none), one is asked now, for the server's word.
    if (resumableReads.askedIn !== resumableReads.generation) refreshResumable();
    return;
  }
  if (read.n < resumableReads.believed) return;
  resumableReads.believed = read.n;
  resumableSessions = sessions;
  renderResumable();
}

// changeResumable is the page's own change of the list (resumableReads): it
// advances the list's generation, so that no read asked before it changes the
// list back, and draws the banner again.
function changeResumable(sessions) {
  resumableReads.generation += 1;
  resumableSessions = sessions;
  renderResumable();
}

// forgetResumable takes off the list a session the server no longer holds: a
// commit's once it has succeeded, the answer the server gives when every file
// is in the library or was skipped because one is there already (B2008; it
// refuses a commit that left a file out, and keeps that session), Discard
// it's, the one a pre-flight deleted, and one whose own read says so
// (readUploadSession).
function forgetResumable(id) {
  changeResumable(resumableSessions.filter((s) => s.id !== id));
}

// renderResumable draws the banner from the list's first session, the one
// Discard it takes: every change of the list, the page's own or a read's,
// draws it again.
function renderResumable() {
  const banner = document.getElementById("upload-resume");
  if (!banner) return;
  if (!resumableSessions.length) {
    banner.hidden = true;
    return;
  }
  const s = resumableSessions[0];
  if (resumableDiscarding.has(s.id)) {
    // Its delete is pending: choosing the same folder would start over, not
    // carry it on (findResumable), so the banner says what is happening.
    setText("upload-resume-text", "Discarding the interrupted upload…");
    banner.hidden = false;
    return;
  }
  const total = s.files.reduce((n, f) => n + f.size, 0);
  const done = s.files.reduce((n, f) => n + f.offset, 0);
  setText(
    "upload-resume-text",
    `An upload was interrupted: ${s.files.length} file${s.files.length === 1 ? "" : "s"}, ` +
      `${formatBytes(done)} of ${formatBytes(total)} already transferred. ` +
      `Choose the same folder again to carry on from where it stopped.`,
  );
  banner.hidden = false;
}

// A pick can resume only when it carries a real lastModified and a 128-hex
// fingerprint. A session written before that identity, or a pick that could
// not be annotated, fails this and is not resumed.
function uploadAbortError() {
  const e = new Error("Upload stopped.");
  e.code = "aborted";
  return e;
}

// rotr is SHA-256's rotate. It sits here so createSHA256 does not nest it.
function rotr(x, n) {
  return ((x >>> n) | (x << (32 - n))) >>> 0;
}

// createSHA256 is an incremental SHA-256. The head/tail fingerprint goes
// through it, so a browser without SubtleCrypto still tells two versions of
// a same-sized file apart. crypto.subtle.digest needs its whole buffer at
// once and is missing outside a secure context; the fingerprint is at most
// 128 KiB.
function createSHA256() {
  const K = new Uint32Array([
    0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5,
    0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174,
    0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
    0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967,
    0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
    0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
    0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
    0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2,
  ]);
  let h0 = 0x6a09e667, h1 = 0xbb67ae85, h2 = 0x3c6ef372, h3 = 0xa54ff53a;
  let h4 = 0x510e527f, h5 = 0x9b05688c, h6 = 0x1f83d9ab, h7 = 0x5be0cd19;
  const w = new Uint32Array(64);
  const block = new Uint8Array(64);
  let blockLen = 0;
  let total = 0;

  function processBlock(buf, offset) {
    for (let i = 0; i < 16; i++) {
      const j = offset + i * 4;
      w[i] = ((buf[j] << 24) | (buf[j + 1] << 16) | (buf[j + 2] << 8) | buf[j + 3]) >>> 0;
    }
    for (let i = 16; i < 64; i++) {
      const s0 = (rotr(w[i - 15], 7) ^ rotr(w[i - 15], 18) ^ (w[i - 15] >>> 3)) >>> 0;
      const s1 = (rotr(w[i - 2], 17) ^ rotr(w[i - 2], 19) ^ (w[i - 2] >>> 10)) >>> 0;
      w[i] = (w[i - 16] + s0 + w[i - 7] + s1) >>> 0;
    }
    let a = h0, b = h1, c = h2, d = h3, e = h4, f = h5, g = h6, h = h7;
    for (let i = 0; i < 64; i++) {
      const S1 = (rotr(e, 6) ^ rotr(e, 11) ^ rotr(e, 25)) >>> 0;
      const ch = ((e & f) ^ (~e & g)) >>> 0;
      const t1 = (h + S1 + ch + K[i] + w[i]) >>> 0;
      const S0 = (rotr(a, 2) ^ rotr(a, 13) ^ rotr(a, 22)) >>> 0;
      const maj = ((a & b) ^ (a & c) ^ (b & c)) >>> 0;
      const t2 = (S0 + maj) >>> 0;
      h = g; g = f; f = e; e = (d + t1) >>> 0; d = c; c = b; b = a; a = (t1 + t2) >>> 0;
    }
    h0 = (h0 + a) >>> 0; h1 = (h1 + b) >>> 0; h2 = (h2 + c) >>> 0; h3 = (h3 + d) >>> 0;
    h4 = (h4 + e) >>> 0; h5 = (h5 + f) >>> 0; h6 = (h6 + g) >>> 0; h7 = (h7 + h) >>> 0;
  }

  return {
    update(bytes) {
      total += bytes.length;
      let off = 0;
      if (blockLen > 0) {
        const n = Math.min(64 - blockLen, bytes.length);
        block.set(bytes.subarray(0, n), blockLen);
        blockLen += n;
        off = n;
        if (blockLen === 64) {
          processBlock(block, 0);
          blockLen = 0;
        }
      }
      while (off + 64 <= bytes.length) {
        processBlock(bytes, off);
        off += 64;
      }
      if (off < bytes.length) {
        block.set(bytes.subarray(off), 0);
        blockLen = bytes.length - off;
      }
    },
    hex() {
      const bits = BigInt(total) * 8n;
      const hi = Number((bits >> 32n) & 0xffffffffn);
      const lo = Number(bits & 0xffffffffn);
      block[blockLen] = 0x80;
      blockLen++;
      if (blockLen > 56) {
        block.fill(0, blockLen);
        processBlock(block, 0);
        block.fill(0);
      } else {
        block.fill(0, blockLen);
      }
      const view = new DataView(block.buffer, block.byteOffset, 64);
      view.setUint32(56, hi);
      view.setUint32(60, lo);
      processBlock(block, 0);
      const words = [h0, h1, h2, h3, h4, h5, h6, h7];
      let s = "";
      for (const word of words) {
        s += (word >>> 24).toString(16).padStart(2, "0");
        s += ((word >>> 16) & 0xff).toString(16).padStart(2, "0");
        s += ((word >>> 8) & 0xff).toString(16).padStart(2, "0");
        s += (word & 0xff).toString(16).padStart(2, "0");
      }
      return s;
    },
  };
}

function sha256Bytes(bytes) {
  const h = createSHA256();
  h.update(bytes);
  return h.hex();
}

async function fileFingerprint(file) {
  const windowBytes = 65536;
  const headN = Math.min(windowBytes, file.size);
  const head = new Uint8Array(await file.slice(0, headN).arrayBuffer());
  const tailStart = Math.max(0, file.size - windowBytes);
  const tail = new Uint8Array(await file.slice(tailStart, file.size).arrayBuffer());
  return sha256Bytes(head) + sha256Bytes(tail);
}

// attachUploadIdentity reads each pick's resume identity for run, asking
// before each file whether the run may go on, so a Cancel stops the reads.
//
// A choice with two files at one path gets no fingerprints, and so has no
// identity (resumeIdentityComplete): no later choice carries its upload on.
// The server records the first of the two and transferAll sends that one, but
// no picker promises which it lists first, and an identity does not hold the
// order (sessionKey): the same two listed the other way round would finish the
// one's staged bytes with the other's (B1848).
async function attachUploadIdentity(picked, run) {
  const twins = new Set(picked.map((p) => p.path)).size !== picked.length;
  for (const p of picked) {
    uploadCheckpoint(run);
    p.modified = Math.trunc(p.file.lastModified);
    p.fingerprint = twins ? undefined : await fileFingerprint(p.file);
  }
}

function resumeIdentityComplete(entry) {
  return typeof entry.modified === "number" && entry.modified > 0
    && typeof entry.fingerprint === "string" && entry.fingerprint.length === 128;
}

// sessionKey is the identity two picks must share to be the same upload:
// every path, its size, the file's lastModified, and a fingerprint of its
// head and tail. Path and size alone would adopt staged bytes of a different
// version of a same-sized file.
function sessionKey(entries) {
  const parts = [];
  for (const e of entries) {
    if (!resumeIdentityComplete(e)) return null;
    parts.push(`${e.path}\u0000${e.size}\u0000${e.modified}\u0000${e.fingerprint}`);
  }
  // Code-unit order, not localeCompare: the key has to be the same in every
  // browser locale, and localeCompare follows the operator's locale.
  const ordered = [...parts];
  ordered.sort((a, b) => (a < b ? -1 : a > b ? 1 : 0));
  return ordered.join("\u0001");
}

// uploadEntries is the files of a choice as a session lists its own, which is
// what sessionKey reads.
function uploadEntries(picked) {
  return picked.map((p) => ({ path: p.path, size: p.file.size, modified: p.modified, fingerprint: p.fingerprint }));
}

// pickMark is the mark of a choice, which every session made from it carries
// (pick): the SHA-256 of sessionKey over all that was chosen, the files the
// bridge does not take and the tracks the library has already among it. The
// session holds neither, so its own files cannot say what was chosen, and a
// folder with one .log in it never resumed (B1848). A choice with no full
// identity has no mark (undefined).
function pickMark(picked) {
  const entries = uploadEntries(picked);
  const key = sessionKey(entries);
  if (key == null) return undefined;
  const bytes = new TextEncoder().encode(key);
  return sha256Bytes(bytes);
}

// isSessionOfPick says whether session s was made from the choice picked, whose
// mark is pick, so that carrying it on finishes each file's staged bytes with
// that same file. A session that has a mark is its own choice's alone; one that
// has none (made before there was a mark) is matched by its files, which then
// have to be everything that was chosen.
//
// A session with nothing staged is passed over. A Cancel or a failure before
// the pre-flight leaves one that still holds the tracks the library has, and a
// resume runs no pre-flight, so it would add each a second time; a new upload
// loses nothing by it. The page does not delete it: an offset the server could
// not read is listed as 0, and another tab may be sending to it. Passed over
// too is one Discard it is deleting (resumableDiscarding).
function isSessionOfPick(s, picked, pick) {
  if (resumableDiscarding.has(s.id) || !s.files.some((f) => f.offset > 0)) return false;
  if (s.pick) return s.pick === pick;
  const entries = uploadEntries(picked);
  const want = sessionKey(entries);
  return want != null && sessionKey(s.files) === want;
}

// findResumable returns a staged session that matches BOTH the choice
// (isSessionOfPick) and the current overwrite choice.
//
// overwrite is fixed when the session is created and is what commit consults,
// so adopting a session created with overwrite:true while the operator has
// since unticked "Replace files that already exist" would overwrite their
// library against their stated wish — the one direction of this mismatch that
// destroys data. Treating it as part of the identity refuses both directions
// rather than reasoning about which is safe.
function findResumable(picked, overwrite, pick) {
  return resumableSessions.find((s) => !!s.overwrite === !!overwrite && isSessionOfPick(s, picked, pick));
}

// findFilesOnlyMatch is the diagnostic half: same files, different overwrite.
// Without it the operator ticks a box, watches a full re-upload start, and has
// no idea why the resume they were offered did not happen.
function findFilesOnlyMatch(picked, pick) {
  return resumableSessions.find((s) => isSessionOfPick(s, picked, pick));
}

async function discardResumable() {
  // ONLY the session the banner is describing. The banner shows
  // resumableSessions[0] (every change of the list draws it again); discarding
  // the whole list would throw away staged progress for uploads the operator
  // never saw, let alone chose to abandon. Once the delete has answered the
  // session leaves the list at once, before the read after it, which lets the
  // next one surface and, should it fail, changes nothing (B797's round 3).
  //
  // Refused while a run owns the page (Discard it is disabled then), whose
  // session this may be. What it says comes after a request, so it is said
  // only on the page it was asked on, and never over a run begun meanwhile.
  const s = resumableSessions[0];
  // A second Discard it of a session whose delete is pending asks nothing:
  // its refusal would give back a session the first delete may still take.
  if (!s || uploadState?.run || resumableDiscarding.has(s.id)) return;
  const banner = document.getElementById("upload-resume");
  // While its delete is pending no pick resumes it (findResumable): the same
  // files chosen meanwhile start a session of their own rather than feed one
  // about to go (B797's round 5). A refused delete gives it back.
  resumableDiscarding.add(s.id);
  renderResumable();
  try {
    await API.delete(`/api/upload/sessions/${encodeURIComponent(s.id)}`);
  } catch (e) {
    resumableDiscarding.delete(s.id);
    renderResumable();
    if (banner?.isConnected && !uploadState?.run) showUploadError(e?.message ? e.message : String(e));
    return;
  }
  resumableDiscarding.delete(s.id);
  forgetResumable(s.id);
  // A failed run's Try again offered this session: it is gone, and so is
  // the word that it was being discarded.
  if (uploadState?.session?.id === s.id) {
    hideUploadRetry();
    document.getElementById("upload-error").hidden = true;
  }
  await refreshResumable();
  if (banner?.isConnected && !uploadState?.run) showUploadResult("Discarded the interrupted upload.");
}

function collectFromInput(input) {
  return Array.from(input.files || []).map((f) => ({
    file: f,
    path: f.webkitRelativePath || f.name,
  }));
}

// stageFromInput stages what a picker holds, copied and the input then cleared.
// An input that still holds its last choice need not say that the same one was
// made again (WebKit sends cancel for it, not change), and choosing the same
// files again is how an interrupted upload is carried on (B1848). Clearing it
// empties the list a page reads its files from, so the copy comes first, and
// nothing else reads an input's files.
function stageFromInput(input) {
  const picked = collectFromInput(input);
  input.value = "";
  stageFiles(picked);
}

// collectFromDataTransfer walks a dropped folder via webkitGetAsEntry, which is
// the only cross-browser way to get a directory out of a drop (the File System
// Access API's showDirectoryPicker is Chromium-only).
async function collectFromDataTransfer(dt) {
  const out = [];
  const roots = [];
  for (const item of Array.from(dt?.items || [])) {
    const entry = item.webkitGetAsEntry?.();
    if (entry) roots.push(entry);
  }
  if (roots.length === 0) {
    return Array.from(dt?.files || []).map((f) => ({ file: f, path: f.name }));
  }
  const walk = (entry, prefix) =>
    new Promise((resolve) => {
      if (entry.isFile) {
        entry.file(
          (f) => {
            out.push({ file: f, path: prefix + entry.name });
            resolve();
          },
          () => resolve(),
        );
        return;
      }
      const reader = entry.createReader();
      const batch = () =>
        reader.readEntries(async (entries) => {
          if (!entries.length) return resolve();
          await Promise.all(entries.map((e) => walk(e, prefix + entry.name + "/")));
          batch(); // readEntries returns at most 100 per call
        }, () => resolve());
      batch();
    });
  await Promise.all(roots.map((r) => walk(r, "")));
  return out;
}

function stageFiles(picked) {
  // While a run owns the page its files are what it sends, and a pick would
  // replace them: the pickers are disabled and the note beside them says why
  // (setUploadBusy), and this is the refusal itself.
  if (uploadState?.run) return;
  const present = picked.filter((p) => p.file?.size >= 0);
  const usable = present.filter((p) => !isOSJunkPath(p.path));
  const junk = present.length - usable.length;
  if (!usable.length) {
    showUploadError(
      junk > 0
        ? `Nothing to upload — all ${junk} item${junk === 1 ? "" : "s"} were system files.`
        : "Nothing to upload.",
    );
    return;
  }
  uploadState = { picked: usable, session: null, run: null, runs: 0, preflightSkipped: 0, junkSkipped: junk, digestUnavailable: false };
  hideUploadRetry();
  const note = document.getElementById("upload-dupe-note");
  if (note) note.hidden = true;
  renderUploadReview();
}

function renderUploadReview() {
  const review = document.getElementById("upload-review");
  const list = document.getElementById("upload-preview");
  if (!review || !list || !uploadState) return;

  document.getElementById("upload-progress").hidden = true;
  document.getElementById("upload-result").hidden = true;
  document.getElementById("upload-error").hidden = true;
  review.hidden = false;
  list.replaceChildren();

  const picked = uploadState.picked;
  const total = picked.reduce((n, p) => n + p.file.size, 0);
  setText("upload-count", String(picked.length));
  setText("upload-count-plural", picked.length === 1 ? "" : "s");
  const junk = uploadState.junkSkipped || 0;
  setText("upload-total", formatBytes(total) + (junk ? ` (${junk} system file${junk === 1 ? "" : "s"} skipped)` : ""));

  // Preview the RESOLVED destination for a bounded sample — the full list can
  // be thousands of rows and the point is the shape, not the enumeration.
  const shown = picked.slice(0, 8);
  for (const p of shown) {
    const li = document.createElement("li");
    li.textContent = p.path;
    list.appendChild(li);
  }
  if (picked.length > shown.length) {
    const li = document.createElement("li");
    li.className = "muted";
    li.textContent = `…and ${picked.length - shown.length} more`;
    list.appendChild(li);
  }
}

// beginUploadRun makes a run of the page's upload and gives it the page, before
// the run's first await: the files it sends and the session it carries on are
// taken here, so nothing picked, dropped or navigated to afterwards reaches
// them. Until the run ends, everything that would start or replace an upload
// is refused (setUploadBusy). The upload counts its runs, which a folder
// dropped before one began and read after it ended is told by (the drop
// handler in wireUpload).
function beginUploadRun() {
  const state = uploadState;
  const run = { state, picked: [...state.picked], session: state.session, aborted: false };
  state.run = run;
  state.runs += 1;
  setUploadBusy(true);
  return run;
}

// uploadOwns says whether run still owns the page: the page's upload is the
// one the run began on, and the run is that upload's. Cancel and a navigation
// take the page from a run (resetUpload, wireUpload's abort), and its own end
// gives the page back (endUploadRun). A run's continuations ask this before
// they touch the page or uploadState.
function uploadOwns(run) {
  return uploadState === run.state && run.state.run === run;
}

// uploadRunLive says whether run may still send: it owns the page, and it was
// not stopped.
function uploadRunLive(run) {
  return !run.aborted && uploadOwns(run);
}

// uploadCheckpoint is asked after each await of a run and right before each
// request it makes: a run that may not go on ends there, with the stop its
// catch answers (showUploadRunEnd).
function uploadCheckpoint(run) {
  if (!uploadRunLive(run)) throw uploadAbortError();
}

// endUploadRun gives the page back as a run ends, where the run still owns
// it: the controls take a new upload again and the progress is hidden. A run
// Cancel or a navigation took the page from left it as they wanted it, and a
// commit's report has reset it already (reportCommit).
function endUploadRun(run) {
  if (!uploadOwns(run)) return;
  run.state.run = null;
  setUploadBusy(false);
  document.getElementById("upload-progress").hidden = true;
}

// setUploadBusy refuses, while a run owns the page, everything that would
// start or replace an upload: both pickers, Upload, Try again and Discard it
// are disabled, and the drop target, a div no disabled state stops, says so
// in aria-disabled while its handler refuses the drop. The note in the drop
// zone says why. Cancel and Stop stay: they are how a run is stopped.
function setUploadBusy(busy) {
  for (const id of ["upload-files", "upload-folder", "upload-start", "upload-retry-button", "upload-resume-discard"]) {
    const el = document.getElementById(id);
    if (el) setDisabled(el, busy);
  }
  const drop = document.getElementById("upload-drop");
  if (drop) {
    if (busy) drop.setAttribute("aria-disabled", "true");
    else drop.removeAttribute("aria-disabled");
  }
  const note = document.getElementById("upload-busy");
  if (note) note.hidden = !busy;
}

// showUploadRunEnd says why a run ended before its commit, where the run still
// owns the page: a stop as a stop, anything else as the failure, with Try
// again where showUploadFailure offers it. A run that no longer owns the page
// says nothing, since the page is no longer its own.
function showUploadRunEnd(run, e) {
  if (!uploadOwns(run)) return;
  if (e?.code === "aborted") showUploadStopped(run);
  else showUploadFailure(e, run.state);
}

// showUploadStopped says a run was stopped. Its session keeps what it was
// sent, and choosing the same files carries it on, as the message says.
function showUploadStopped(run) {
  showUploadResult("Upload stopped. What was sent so far is kept: choose the same files again to carry on.");
  keepUploadSession(run.session);
}

// keepUploadSession puts the session of a run that was stopped or failed on
// the page's list of interrupted uploads, where the same files chosen again
// find it (findResumable), and reads the list back. It goes there at once,
// since one made since the page's last read is in none, and the controls come
// back as the run ends, before that read answers (B797's round 2: the same
// files chosen in between started over in a second session). It goes there as
// the page's own change of the list (changeResumable), so that no read asked
// before takes it off again, nor a read that fails (round 3: the page-load
// read, answered before the session existed, did). It goes at the list's end,
// so the session the banner shows, the one Discard it takes, stays the first;
// a session the list holds already (a resume's, Try again's) takes its place.
// Its offsets are what its chunks answered (transferAll), which the banner
// says. A run that ended before its session was made has none, and the list
// is only read back.
//
// readBack is false where a library root is away. The server lists no session
// under such a root, so a read would take off the list one that the volume's
// return carries on; and a stale read that lands now asks for none either
// (refreshResumable, which goes by askedIn).
function keepUploadSession(session, readBack = true) {
  if (session?.id) {
    changeResumable(
      resumableSessions.some((x) => x.id === session.id)
        ? resumableSessions.map((x) => (x.id === session.id ? session : x))
        : [...resumableSessions, session],
    );
  }
  if (readBack) refreshResumable();
  else resumableReads.askedIn = resumableReads.generation;
}

// readUploadSession reads session sid, which run carries on, and answers null
// where the server says that it holds no such session. This read alone proves
// that (a commit and a chunk answer not_found for other reasons too), so the
// session leaves the run, and the page's list whoever owns the page by then,
// as a committed one does.
async function readUploadSession(run, sid) {
  try {
    return await API.get(`/api/upload/sessions/${encodeURIComponent(sid)}`);
  } catch (e) {
    if (e?.code !== "not_found") throw e;
  }
  forgetResumable(sid);
  run.session = null;
  run.state.session = null;
  return null;
}

// uploadGoneError is what a run says of a session the server no longer holds.
function uploadGoneError() {
  return new Error(
    "That upload is no longer on the bridge: it finished, was discarded or expired. " +
      "Choose the files again to send what is missing.",
  );
}

// uploadFailureOf is why a run's transfer or commit failed, e being what it
// threw: e itself, but for a not_found whose session, read once, turns out to
// be gone. Where that read says anything else, or fails, e stands and the
// session is kept. A run that may not go on asks nothing.
async function uploadFailureOf(run, e) {
  if (e?.code !== "not_found" || !uploadRunLive(run)) return e;
  try {
    if (await readUploadSession(run, run.session.id)) return e;
  } catch {
    return e;
  }
  return uploadGoneError();
}

async function startUpload() {
  // A run owns the page already: Upload is disabled then, and this is the
  // refusal itself.
  if (!uploadState || uploadState.run) return;
  const run = beginUploadRun();
  document.getElementById("upload-error").hidden = true;
  // An earlier run of these files may have said which of them the library has:
  // this one says so again, where it is still so with the box as it is now.
  document.getElementById("upload-dupe-note").hidden = true;
  hideUploadRetry();
  try {
    const overwrite = document.getElementById("upload-overwrite")?.checked === true;

    // Is something already staged from this same choice, each of its files with
    // the path, size, lastModified and head/tail fingerprint it had then?
    // Continue it. A same-size edit starts over: the staged prefix belongs to
    // the version the session recorded. transferAll skips complete files and
    // resumes partial ones from their recorded offset. One the server no
    // longer holds is no failure: the choice is uploaded as a new one.
    await attachUploadIdentity(run.picked, run);
    uploadCheckpoint(run);
    // Taken here, before the pre-flight leaves anything out, and sent with
    // every create of this run.
    run.pick = pickMark(run.picked);
    const existing = findResumable(run.picked, overwrite, run.pick);
    let session = existing ? await readUploadSession(run, existing.id) : null;
    uploadCheckpoint(run);
    const isResumed = session !== null;
    let startingOver = "";
    if (!isResumed) {
      // Its setting is compared: another session of this choice may stand
      // beside one found gone just now, and have the setting as it is.
      const otherSetting = findFilesOnlyMatch(run.picked, run.pick);
      if (otherSetting && !!otherSetting.overwrite !== overwrite) {
        startingOver =
          `Starting over rather than resuming: the interrupted upload was created with ` +
          `"Replace files that already exist" ${overwrite ? "off" : "on"}, and it is now ` +
          `${overwrite ? "on" : "off"}. That setting is fixed when an upload starts.`;
        showUploadError(startingOver);
      }
      session = await createUploadSession(run.picked, overwrite, run);
      uploadCheckpoint(run);
    } else {
      const done = session.files.reduce((n, f) => n + f.offset, 0);
      const held = new Set(session.files.map((f) => f.path));
      const left = run.picked.filter((p) => !held.has(p.path)).length;
      showUploadResult(
        `Continuing the interrupted upload from ${formatBytes(done)}.` +
          (left
            ? ` ${left} of the files you chose ${left === 1 ? "was" : "were"} left out when it began, ` +
              `because the bridge does not take them or already had them.`
            : ""),
      );
    }

    // Files the SERVER would not take. Reported, not fatal — the acceptable
    // ones still upload. Said after why the upload starts over, where it does:
    // the page has one place for both.
    // Kept with the upload, since a failure's reason takes that place and Try
    // again has to say them once more (retryUpload).
    run.state.rejected = session.rejected;
    showUploadRejected(session.rejected, startingOver);

    // The pre-flight WARNS. Anything the server recognises is dropped from the
    // set by default, and the operator is told what happened and can re-run
    // with overwrite if that is what they meant. What is left, the files this
    // session accepted and the library does not have, is only what the second
    // create declares: the run keeps every file that was chosen, so where that
    // create is refused Upload still offers them all.
    const dupes = isResumed ? [] : session.files.filter((f) => f.duplicateOf);
    if (dupes.length && !overwrite) {
      const fresh = new Set(session.files.filter((f) => !f.duplicateOf).map((f) => f.path));
      const keep = run.picked.filter((p) => fresh.has(p.path));
      const note = document.getElementById("upload-dupe-note");
      note.hidden = false;
      const one = dupes.length === 1;
      note.textContent =
        `${dupes.length} file${one ? "" : "s"} already ${one ? "exists" : "exist"} in your ` +
        `library (for example ${dupes[0].duplicateOf}) and will be skipped. ` +
        `Tick "Replace files that already exist" if you meant to overwrite them.`;
      await API.delete(`/api/upload/sessions/${encodeURIComponent(session.id)}`);
      // Gone from the server: off the page's list too, should a read have
      // listed it meanwhile.
      forgetResumable(session.id);
      uploadCheckpoint(run);
      if (!keep.length) {
        document.getElementById("upload-review").hidden = true;
        showUploadResult(
          session.rejected?.length
            ? "Nothing to upload — every file the bridge takes is already in the library."
            : "Nothing to upload — every file is already in the library.",
        );
        return;
      }
      session = await createUploadSession(keep, overwrite, run);
      uploadCheckpoint(run);
      run.state.preflightSkipped = dupes.length;
    }

    run.session = session;
    run.state.session = session;
    document.getElementById("upload-review").hidden = true;
    document.getElementById("upload-progress").hidden = false;
    try {
      await transferAll(run, session);
      uploadCheckpoint(run);
      const res = await API.post(`/api/upload/sessions/${encodeURIComponent(session.id)}/commit`);
      // The server ends a session with the commit that succeeds, and with no
      // other (one that left a file out is refused, below): it leaves the
      // page's list at once, whether or not the page is still the run's, so
      // that no read answered before the commit lists it again (the list is
      // the console's, kept across a navigation).
      forgetResumable(session.id);
      // A commit already asked for may land after Cancel or a navigation took
      // the page; it is said only on the page it was asked from.
      if (!uploadOwns(run)) return;
      reportCommit(run.state, res);
    } catch (e) {
      const why = await uploadFailureOf(run, e);
      if (!uploadOwns(run)) return;
      throw why;
    }
  } catch (e) {
    showUploadRunEnd(run, e);
  } finally {
    endUploadRun(run);
  }
}

// showUploadFailure says why an upload failed, the reason first, and takes
// away the line that said an interrupted one was being continued. Where its
// session was made, that session is kept as a stop's is (keepUploadSession),
// and Try again is offered beside the reason, whatever the reason is (backlog
// B1848; until then for a library root that reads as a volume not mounted
// alone, backlog B776): the review that holds the Upload button is hidden by
// then. No retry mends some reasons (uploads turned off, a console signed
// out), and those stand above the button. A failure before the session was
// made leaves the review and its Upload button where they were. state is the
// failed run's upload, which owns the page (showUploadRunEnd).
function showUploadFailure(e, state) {
  const session = state?.session;
  let msg = e?.message ? e.message : String(e);
  document.getElementById("upload-result").hidden = true;
  if (session) {
    if (!/[.!?]$/.test(msg)) msg += ".";
    msg += " What was sent so far is kept: choose Try again, or the same files, to carry on.";
    document.getElementById("upload-retry").hidden = false;
  }
  showUploadError(msg);
  keepUploadSession(session, e?.code !== "root_not_mounted");
}

// hideUploadRetry takes Try again away: a new pick, a new upload, a reset,
// or the retry's own start.
function hideUploadRetry() {
  const retry = document.getElementById("upload-retry");
  if (retry) retry.hidden = true;
}

// retryUpload carries on the upload a failure ended (showUploadFailure): the
// same session, read again from the server, the files it holds complete
// passed over (transferAll) and the rest sent from the offsets it holds, then
// committed. It makes no session and sends no finished file again. The
// session and the files are the run's from its start (beginUploadRun), so
// nothing picked while the session is read can reach them. A session that
// read finds gone is said to be, whether or not Stop was pressed meanwhile:
// a stop would say that it is kept.
async function retryUpload() {
  const sid = uploadState?.session?.id;
  // A run owns the page already: Try again is disabled then, and this is the
  // refusal itself. Nor into a session Discard it is deleting (B797's round 6).
  if (!sid || uploadState.run) return;
  if (resumableDiscarding.has(sid)) {
    showUploadError("That interrupted upload is being discarded.");
    return;
  }
  const run = beginUploadRun();
  hideUploadRetry();
  document.getElementById("upload-error").hidden = true;
  // Stop is there from the start: the session's read can take as long as a
  // chunk.
  document.getElementById("upload-progress").hidden = false;
  try {
    const session = await readUploadSession(run, sid);
    if (!uploadOwns(run)) return;
    if (!session) throw uploadGoneError();
    uploadCheckpoint(run);
    run.session = session;
    run.state.session = session;
    try {
      await transferAll(run, session);
      uploadCheckpoint(run);
      const res = await API.post(`/api/upload/sessions/${encodeURIComponent(sid)}/commit`);
      // Off the page's list at once, as startUpload's commit.
      forgetResumable(sid);
      if (!uploadOwns(run)) return;
      reportCommit(run.state, res);
      // Said when the upload began, and written over by the failure since.
      showUploadRejected(run.state.rejected);
    } catch (e) {
      const why = await uploadFailureOf(run, e);
      if (!uploadOwns(run)) return;
      throw why;
    }
  } catch (e) {
    showUploadRunEnd(run, e);
  } finally {
    endUploadRun(run);
  }
}

// createUploadSession declares picked, with the resume identity already
// computed for each file, and the mark of everything the run was given
// (run.pick), whatever part of it picked is. It does not hash the file. A
// whole-file digest is optional on the server, and this console does not
// declare one. A run Cancel or a navigation stopped makes no session.
async function createUploadSession(picked, overwrite, run) {
  const files = [];
  for (const p of picked) {
    files.push({
      path: p.path,
      size: p.file.size,
      modified: p.modified > 0 ? p.modified : undefined,
      fingerprint: p.fingerprint,
    });
  }
  uploadCheckpoint(run);
  return API.post("/api/upload/sessions", { overwrite, files, pick: run.pick });
}

// transferAll sends what session still lacks of run's files: the files the
// run took at its start, never the page's later pick. Of two files at one path
// it sends the first, the one the server records (Manager.Create).
async function transferAll(run, session) {
  const byPath = new Map();
  for (const p of run.picked) {
    if (!byPath.has(p.path)) byPath.set(p.path, p.file);
  }
  const queue = session.files.filter((f) => !f.complete);
  const totalBytes = session.files.reduce((n, f) => n + f.size, 0) || 1;
  let doneBytes = session.files.reduce((n, f) => n + f.offset, 0);

  const bar = document.getElementById("upload-bar");
  const paint = () => {
    // A chunk answered once the page was no longer the run's paints nothing.
    if (!uploadOwns(run)) return;
    bar.value = Math.min(100, Math.round((doneBytes / totalBytes) * 100));
    setText("upload-status", `${formatBytes(doneBytes)} of ${formatBytes(totalBytes)}`);
  };
  paint();

  let next = 0;
  // The first failure stops this transfer's other workers at their next
  // chunk, and the transfer answers it only once every worker has settled,
  // the chunk each had out answered: answered at once, the page offered Try
  // again while a sibling was still sending, the retry ran beside it, and
  // that sibling's own failure, which then set the page's stop flag, stopped
  // the retry (backlog B776's round 2). A run's stop is the operator's Stop,
  // Cancel or a navigation alone, and a worker that finds it before a chunk's
  // request ends as stopped, not failed (uploadCheckpoint). failed is asked
  // again right before each request (putUploadChunk): a worker reading or
  // hashing its chunk when a sibling's chunk failed sends nothing more
  // (B797's round 2; the check there asked only for the run's own stop).
  let failure = null;
  const failed = () => failure !== null;
  const stopped = () => !uploadRunLive(run) || failed();
  const worker = async () => {
    try {
      await workerLoop();
    } catch (err) {
      if (failure === null && err?.code !== "aborted") failure = err;
    }
  };
  const workerLoop = async () => {
    while (!stopped()) {
      const i = next++;
      if (i >= queue.length) return;
      const meta = queue[i];
      const file = byPath.get(meta.path);
      if (!file) continue;
      let offset = meta.offset;
      while (offset < meta.size && !stopped()) {
        const end = Math.min(offset + session.chunkBytes, meta.size);
        // Read the chunk once, into memory: the digest needs the bytes, and
        // handing the same buffer to fetch avoids reading the slice twice.
        // Peak cost is UPLOAD_PARALLEL_FILES x chunkBytes (3 x 4 MiB).
        const bytes = await file.slice(offset, end).arrayBuffer();
        // Nothing left to read, with bytes still owed: the file got shorter
        // since it was chosen. The server answers an empty chunk with the
        // offset it had, so sending it would go round for good.
        if (!bytes.byteLength) {
          throw new Error(`${meta.path} is shorter than it was when you chose it.`);
        }
        const res = await putUploadChunkVerified(run, session.id, meta.id, offset, bytes, failed);
        doneBytes += res.offset - offset;
        offset = res.offset;
        // The session's own record follows, so that a stop puts it on the
        // page's list with what it holds (showUploadStopped).
        meta.offset = offset;
        paint();
      }
    }
  };
  await Promise.all(
    Array.from({ length: Math.min(UPLOAD_PARALLEL_FILES, queue.length) }, worker),
  );
  if (failure !== null) throw failure;
}

// uploadLengthOnlyNoteText and uploadLengthOnlyEndText say, before an upload
// and at its end, what a page with no SubtleCrypto checks: the browser gives
// the console SHA-256 only in a secure context, which plain HTTP on the home
// network is not (backlog B989, the plan's section 6.3). The end names that
// cause, where it once blamed the browser.
// Functions rather than constants, so a harness that carries what a page's
// functions reach carries these too.
function uploadLengthOnlyNoteText() {
  return "From this device, uploads are checked for length only: the browser gives the console SHA-256 only on the bridge's own machine or over HTTPS.";
}
function uploadLengthOnlyEndText() {
  return "Note: each chunk was checked for its length only, since the browser gives the console SHA-256 only on the bridge's own machine or over HTTPS.";
}

// uploadLengthOnlyNote shows uploadLengthOnlyNoteText on the upload page where
// the page is no secure context, before any upload begins.
function uploadLengthOnlyNote() {
  const el = document.getElementById("upload-length-only");
  if (!el) return;
  const secure = globalThis.isSecureContext !== false && !!globalThis.crypto?.subtle;
  el.textContent = secure ? "" : uploadLengthOnlyNoteText();
  el.hidden = secure;
}

// chunkDigestHeaders builds the RFC 9530 Content-Digest for one chunk.
//
// Each chunk is checked against the bytes in that request. That does not say
// the chunks are one version of the file: a prefix from an earlier copy and a
// tail from a later one both verify. The resume identity, the mtime and the
// head/tail fingerprint, is what stops this console from continuing a session
// of a different version. A client that declares a whole-file digest still
// gets that check on the completing chunk; this console does not declare one.
//
// crypto.subtle exists only in a secure context. Loopback is one (it is
// potentially-trustworthy) and public mode serves the console over TLS, but
// the console a loopback bridge opens on the home network (adminLANAddress,
// backlog B989) is plain HTTP on a private address, which is not: there each
// chunk is checked for its length and its offset alone, and the page says so
// before an upload begins (uploadLengthOnlyNote) and at its end. A page with
// no SubtleCrypto must lose verification rather than the ability to upload,
// so a missing or failing SubtleCrypto degrades to no header, and says so,
// because silently dropping an integrity guarantee is worse than not having
// offered one: null here, which the chunk's run records on its own upload
// (putUploadChunk), never on whatever upload the page holds by then.
async function chunkDigestHeaders(bytes) {
  const subtle = globalThis.crypto?.subtle;
  if (!subtle) return null;
  try {
    const hash = new Uint8Array(await subtle.digest("SHA-256", bytes));
    let raw = "";
    for (const b of hash) raw += String.fromCharCode(b);
    return { "content-digest": `sha-256=:${btoa(raw)}:` };
  } catch {
    return null;
  }
}

// putUploadChunkVerified re-sends a chunk the server rejected as corrupt.
//
// A digest mismatch is the one failure where retrying is unambiguously safe:
// the server refused the bytes and did NOT advance its offset, and reopening
// the staged file truncates back to that offset — so the retry writes the same
// range over nothing. Without it, adding verification could only ever convert
// silent corruption into a dead multi-gigabyte upload. Every other failure
// keeps its existing behaviour and propagates on the first occurrence. Each
// attempt asks right before its request whether run may still send, and
// whether its transfer has failed (putUploadChunk), so a re-send of a run
// stopped, or of a transfer failed, meanwhile sends nothing.
async function putUploadChunkVerified(run, sid, fid, offset, bytes, failed) {
  for (let attempt = 0; ; attempt++) {
    try {
      return await putUploadChunk(run, sid, fid, offset, bytes, failed);
    } catch (e) {
      if (
        attempt >= UPLOAD_DIGEST_RETRIES ||
        !e ||
        e.code !== "digest_mismatch"
      ) {
        throw e;
      }
    }
  }
}

async function putUploadChunk(run, sid, fid, offset, bytes, failed) {
  const url =
    `/api/upload/sessions/${encodeURIComponent(sid)}/files/${encodeURIComponent(fid)}` +
    `?offset=${offset}`;
  const digest = await chunkDigestHeaders(bytes);
  // Asked here, after the chunk was read and hashed and right before its
  // request: a run stopped, cancelled or navigated away from meanwhile sends
  // nothing new, nor does a worker whose sibling's chunk failed meanwhile
  // (failed, the transfer's own, which answers that failure once every worker
  // has settled). A request already made may still finish.
  uploadCheckpoint(run);
  if (failed()) throw uploadAbortError();
  if (!digest) run.state.digestUnavailable = true;
  const r = await fetch(url, {
    method: "PUT",
    headers: {
      // octet-stream is what csrfGuard's narrow allowlist admits, and it is
      // preflight-forced, unlike a multipart form.
      "content-type": "application/octet-stream",
      ...(digest || {}),
    },
    body: bytes,
  });
  if (r.ok) return r.json();
  // A refusal's body is read once and answers both questions: a 409 that
  // names the server's offset is a resume (the server holds a different
  // offset, so resume rather than guess), and anything else is the refusal,
  // its code kept (root_not_mounted, digest_mismatch), which a second read of
  // a body already read lost to a bare status line.
  let body;
  try {
    body = await r.json();
  } catch {
    body = undefined;
  }
  if (r.status === 409 && typeof body?.offset === "number") return { offset: body.offset };
  throw await errorFromResponse({
    status: r.status,
    statusText: r.statusText,
    json: async () => {
      if (body === undefined) throw new Error("not JSON");
      return body;
    },
  });
}

// reportCommit says what a run's commit did, state being the run's upload,
// which owns the page (the run asks uploadOwns first), then resets the page.
function reportCommit(state, res) {
  const parts = [];
  if (res.committed) parts.push(`${res.committed} added`);
  // Files the PRE-FLIGHT dropped never reached the session, so the server
  // cannot count them. Reporting only the server's number would leave the
  // operator staring at "1 added" after picking three files.
  const preflight = state.preflightSkipped || 0;
  if (preflight) parts.push(`${preflight} already in your library`);
  if (res.skipped) parts.push(`${res.skipped} skipped (already present)`);
  if (res.failed) parts.push(`${res.failed} failed`);
  let msg = parts.length ? parts.join(" · ") : "Nothing to do.";
  if (res.committed) {
    msg += res.fullScan
      ? " — rescanning the library."
      : ` — rescanning ${res.scanDirs.length} folder${res.scanDirs.length === 1 ? "" : "s"}.`;
  }
  const failed = (res.outcomes || []).filter((o) => o.status === "failed");
  if (failed.length) msg += ` First failure: ${failed[0].path} (${failed[0].reason}).`;
  if (state.digestUnavailable) msg += " " + uploadLengthOnlyEndText();
  uploadAwaitingScan = !!res.committed;
  showUploadResult(msg, !!res.committed);
  resetUpload();
  refreshResumable();
}

// showUploadError puts the message somewhere it will actually be read. The
// first version wrote to a <p class="error"> that had NO CSS RULE anywhere, so
// a rejection rendered as ordinary body text under a long file list and was
// missed — which is exactly how this function came to exist.
function showUploadError(msg, details) {
  const el = document.getElementById("upload-error");
  if (!el) return;
  el.replaceChildren();
  el.appendChild(document.createTextNode(msg));
  if (details?.length) {
    const ul = document.createElement("ul");
    ul.className = "error-details";
    for (const d of details.slice(0, 6)) {
      const li = document.createElement("li");
      li.textContent = d;
      ul.appendChild(li);
    }
    if (details.length > 6) {
      const li = document.createElement("li");
      li.className = "muted";
      li.textContent = `…and ${details.length - 6} more`;
      ul.appendChild(li);
    }
    el.appendChild(ul);
  }
  el.hidden = false;
  el.scrollIntoView({ block: "nearest", behavior: "smooth" });
}

// showUploadRejected names the files the bridge would not take when the
// session was made, after lead where there is one to say first.
function showUploadRejected(rejected, lead) {
  if (!rejected?.length) return;
  const skipped = `${rejected.length} file${rejected.length === 1 ? " was" : "s were"} skipped:`;
  showUploadError(
    lead ? `${lead} ${skipped}` : skipped,
    rejected.map((r) => `${r.path} — ${r.reason}`),
  );
}

function showUploadResult(msg, withBrowseLink) {
  const el = document.getElementById("upload-result");
  el.hidden = false;
  el.textContent = msg;
  // A commit ends the upload page's job and begins a scan somewhere else, so
  // without this the last thing shown is "rescanning the library." forever.
  // Nothing said when it finished, and nothing offered a way onward — the
  // operator was left on a page whose work was done, reading a progress
  // message about work happening elsewhere.
  //
  // The link is added on commit, NOT when the scan reports finished, so it is
  // there even if that report never arrives.
  if (withBrowseLink) {
    const a = document.createElement("a");
    a.href = "/";
    a.className = "btn primary";
    a.textContent = "Browse your library";
    el.appendChild(document.createElement("br"));
    el.appendChild(a);
  }
}

// Set when a commit started a scan, so the true→false isScanning edge can say
// the library has caught up. Same shape as `dupesLastIsScanning` above, and for
// the same reason: there is no dedicated SSE event for "a scan finished".
let uploadAwaitingScan = false;

// uploadNoteScanFinished rewrites the result line once the scan that a commit
// triggered has ended. Best-effort by design — the browse link is already in
// place from the commit itself, so missing this only costs a sentence.
function uploadNoteScanFinished() {
  if (!uploadAwaitingScan) return;
  uploadAwaitingScan = false;
  const el = document.getElementById("upload-result");
  if (!el || el.hidden) return;
  // The FIRST TEXT NODE, not el.textContent. The getter concatenates every
  // descendant, so it returns the message plus the link's own label — and
  // assigning that back flattens the element to one text node, destroying the
  // link and leaving its words duplicated in the sentence. Rewriting the text
  // node in place leaves the <br> and the <a> beside it untouched.
  const text = [...el.childNodes].find((n) => n.nodeType === Node.TEXT_NODE);
  if (!text) return;
  text.nodeValue = text.nodeValue.replace(/ — rescanning[^.]*\./, " — your library is up to date.");
}

// resetUpload clears the page's upload: Cancel, and a commit's report.
//
// Cancel is offered while a run prepares (the review stays up until its
// session is ready): it stops the run there. The run no longer owns the page,
// so it sends nothing more and touches nothing, though a request it had
// already made may finish; a session the server made for it meanwhile holds
// nothing it sent, and stays on the server as an interrupted upload, listed
// by the banner at its next read and taken away by Discard it, which no choice
// carries on (isSessionOfPick). The page is clear at once, for a new pick.
function resetUpload() {
  const run = uploadState?.run;
  if (run) run.aborted = true;
  uploadState = null;
  document.getElementById("upload-review").hidden = true;
  document.getElementById("upload-progress").hidden = true;
  hideUploadRetry();
  setUploadBusy(false);
  // The duplicate note is deliberately NOT cleared here. resetUpload runs
  // immediately after a commit, and the note is the explanation for the
  // number the operator is about to read — hiding it leaves "1 added" with
  // no account of where the other two went. It is cleared when a NEW
  // selection is staged, which is the moment it goes stale.
}

function initLibrary() {
  initTrash();
  initVariantsPanel();
  const form = document.getElementById("add-root-form");
  if (form) {
    form.addEventListener("submit", async (e) => {
      e.preventDefault();
      const path = form.path.value.trim();
      if (!path) return;
      try {
        await API.post("/api/roots", { path });
        window.location.reload();
      } catch (err) {
        alert("Add failed: " + err.message);
      }
    });
  }
  document.querySelectorAll(".remove-root").forEach((btn) => {
    btn.addEventListener("click", async () => {
      const tr = btn.closest("tr");
      const path = tr.dataset.path;
      if (!confirm(`Remove ${path}?\nTracks under it will vanish from the iOS manifest.`)) return;
      try {
        await API.delete("/api/roots", { path });
        tr.remove();
      } catch (err) {
        alert("Remove failed: " + err.message);
      }
    });
  });
}

// --- networking telemetry (Settings page) ---

// applyEndpoints renders the "Reachable endpoints" panel on the
// Settings page (Networking section) from a parsed endpoints array.
// Called by the SSE `endpoints` event listener — the bridge recomputes
// the list per-call from net.Interfaces() at the SSE handler's 5 s
// medium-tier cadence, so a Tailscale tunnel coming up mid-session
// reflects without operator intervention. Self-guards via
// `if (!list) return` so calling it from a page that doesn't render
// the panel is a no-op.
function applyEndpoints(entries) {
  const list = document.getElementById("endpoints-list");
  if (!list) return;
  if (!Array.isArray(entries) || entries.length === 0) {
    // Real-world: only happens when the bridge is binding to a
    // loopback-only address. The /v1/health endpoints array would
    // also be empty in that case — paired devices treat the listen
    // address directly as the only known URL.
    list.innerHTML = `<li class="endpoints-empty"><em>No external addresses detected. Devices will use the address you provided when pairing.</em></li>`;
    return;
  }
  list.innerHTML = entries
    .map((e) => {
      const cls = String(e.class || "");
      const url = String(e.url || "");
      // Group LAN/Tailscale/mDNS/Public via a class-tag. CSS in
      // app.css colors each group distinctly so the operator can
      // skim by interface type.
      const tagClass = "endpoint-tag " + cls.toLowerCase().replace(/\s+/g, "-");
      return `
        <li class="endpoint-row">
          <span class="${tagClass}">${escapeHTML(cls)}</span>
          <code class="endpoint-url">${escapeHTML(url)}</code>
        </li>`;
    })
    .join("");
}

// renderPendingPairing fetches /api/pairing and paints the
// "Pending join requests" panel on the devices page. Optimistic UI:
// when the operator taps Approve / Decline the JS flips the card to a
// transient state immediately, then the next 3 s poll either confirms
// (card transitions to "approved · awaiting device acknowledgment" or
// to "declined") or the row disappears server-side and the card is
// removed by this renderer. No manual refresh required.
//
// pendingActionLatch tracks rows the operator has just acted on so a
// brief race between optimistic-flip and the next poll can't
// resurrect the prior "pending" badge while the server is still
// computing the transition.
const pendingActionLatch = new Map();

// Cross-page pending-pairing count tracking. Drives the global
// header-bar pairing badge, including the pulse-on-increase animation
// so an operator on Settings / Library / Dashboard sees a new request
// arrive (not just operators who happen to be on Devices when it
// lands). The badge listener is wired in layout.html — it appears on
// every admin page.
//
// Initialised to `null` so the FIRST snapshot is treated as a baseline
// rather than a pulse trigger. Without this, opening a fresh tab while
// a pending request is already in flight would misleadingly pulse the
// badge (the prior frame the operator never saw was 0 → the current
// non-zero value). After the first snapshot lands, we switch to the
// increase-only comparison (CodeRabbit on PR #161).
let lastPendingCount = null;

// applyPairing renders the "Pending join requests" panel from a
// parsed entries array. Called by the SSE `pairing` event listener
// (initial snapshot + ~1 s cadence while a request is in flight,
// because pendingPairingRow.SecondsUntilExpiry decrements every
// second and naturally streams the countdown over the wire). Also
// called directly by handlePairingAction after a tap so the
// optimistic re-render lands without waiting for the next SSE frame.
function applyPairing(entries) {
  // Update the global header badge first — it's present on every
  // admin page, whereas the pending-pairing-panel only exists on
  // Devices. Operators on other pages still need to see new requests
  // arrive.
  updatePairingBadge(entries);

  const panel = document.getElementById("pending-pairing-panel");
  const list = document.getElementById("pending-pairing-list");
  if (!panel || !list) return;
  if (!Array.isArray(entries) || entries.length === 0) {
    // Empty-snapshot teardown: the bridge was just restarted (in-
    // memory pairing store cleared) or every request resolved or
    // timed out. Drop the latch so a fresh request landing in the
    // same `id` slot doesn't inherit stale optimistic state.
    pendingActionLatch.clear();
    panel.hidden = true;
    list.innerHTML = "";
    return;
  }
  panel.hidden = false;
  // Drop latch entries that the server no longer reports — once the
  // row is gone the optimistic flip has served its purpose.
  const live = new Set(entries.map((e) => e.id));
  for (const id of pendingActionLatch.keys()) {
    if (!live.has(id)) pendingActionLatch.delete(id);
  }
  list.innerHTML = entries.map((e) => renderPendingPairingCard(e)).join("");

  // Wire approve / decline buttons every render — innerHTML wiped any
  // prior listeners.
  list.querySelectorAll("[data-pairing-approve]").forEach((btn) => {
    btn.addEventListener("click", () => handlePairingAction(btn, "approve"));
  });
  list.querySelectorAll("[data-pairing-decline]").forEach((btn) => {
    btn.addEventListener("click", () => handlePairingAction(btn, "decline"));
  });
}

// updatePairingBadge — drives the global header pairing badge. Called
// from applyPairing (which itself is called by the SSE `pairing`
// listener on every admin page). Counts only `pending` entries
// because approved/declined/expired states are operator-actioned
// (they shouldn't pulse the operator's attention; the cards on the
// Devices page show the post-action status). Pulse animation fires
// when the count INCREASES — a new request arrived — but NOT when
// the count drops (operator just approved one). prefers-reduced-
// motion strips the pulse and shows a static brighter background
// instead.
function updatePairingBadge(entries) {
  const badge = document.getElementById("pairing-badge");
  if (!badge) return;
  const pendingCount = Array.isArray(entries)
    ? entries.filter((e) => String(e.status || "pending") === "pending").length
    : 0;
  const countEl = badge.querySelector(".pairing-badge-count");
  if (pendingCount === 0) {
    badge.hidden = true;
    if (countEl) {
      countEl.textContent = "0";
      countEl.dataset.count = "0";
    }
  } else {
    badge.hidden = false;
    if (countEl) {
      countEl.textContent = String(pendingCount);
      countEl.dataset.count = String(pendingCount);
    }
    // Increase-only pulse — operator just got a NEW request, deserves
    // attention. Decrease (operator approved one) doesn't re-fire.
    // First snapshot (`lastPendingCount === null`) is the baseline; we
    // skip the pulse and just establish the count, otherwise opening
    // a fresh admin tab while a request is already pending would
    // falsely fire the pulse for an event the operator never missed.
    if (lastPendingCount !== null && pendingCount > lastPendingCount) {
      badge.classList.remove("pairing-badge-pulse");
      // Force reflow so re-adding the class restarts the animation.
      void badge.offsetWidth;
      badge.classList.add("pairing-badge-pulse");
    }
  }
  lastPendingCount = pendingCount;
}

// renderPendingPairing fetches once and applies. Used by
// handlePairingAction to flip the card immediately after Approve /
// Decline rather than waiting for the next SSE frame (the typical
// frame lands within ~500 ms, but the operator's tap deserves
// instant visual feedback).
async function renderPendingPairing() {
  const panel = document.getElementById("pending-pairing-panel");
  const list = document.getElementById("pending-pairing-list");
  if (!panel || !list) return;
  try {
    applyPairing(await API.get("/api/pairing"));
  } catch (e) {
    panel.hidden = false;
    list.innerHTML = `<p class="pairing-error"><em>Couldn't load pending requests: ${escapeHTML(e.message)}</em></p>`;
  }
}

function renderPendingPairingCard(e) {
  const status = String(e.status || "pending");
  const latched = pendingActionLatch.get(e.id);
  const effective = latched || status;
  const code = String(e.verificationCode || "").replace(/(\d{3})(\d{3})/, "$1 $2");
  const sourceLine = [
    e.sourceIP ? `from <code>${escapeHTML(e.sourceIP)}</code>` : "",
    e.clientVersion ? `client ${escapeHTML(e.clientVersion)}` : "",
  ].filter(Boolean).join(" · ");
  let badge = "";
  let actions = "";
  switch (effective) {
    case "pending":
      badge = `<span class="badge running">expires in ${formatPairingCountdown(e.secondsUntilExpiry)}</span>`;
      actions = `
        <div class="pairing-actions">
          <button type="button" class="btn" data-pairing-decline data-id="${escapeHTML(e.id)}">Decline</button>
          <button type="button" class="btn primary" data-pairing-approve data-id="${escapeHTML(e.id)}">Approve</button>
        </div>`;
      break;
    case "approved":
      badge = `<span class="badge idle">approved · awaiting device acknowledgment</span>`;
      break;
    case "declined":
      badge = `<span class="badge danger">declined</span>`;
      break;
    case "expired":
      badge = `<span class="badge danger">expired</span>`;
      break;
    case "cert_rotated":
      badge = `<span class="badge danger">cert rotated · device must request again</span>`;
      break;
    default:
      badge = `<span class="badge">${escapeHTML(effective)}</span>`;
  }
  return `
    <div class="pairing-card pairing-${effective}">
      <div class="pairing-card-head">
        <div class="pairing-name">"${escapeHTML(e.deviceName || "(unnamed)")}"</div>
        ${badge}
      </div>
      <div class="pairing-code">
        <span class="pairing-code-label">Verification code</span>
        <code class="pairing-code-value">${escapeHTML(code)}</code>
      </div>
      <div class="pairing-meta">
        ${sourceLine || ""}
        ${e.fingerprintSuffix ? ` · TLS fingerprint suffix <code>…${escapeHTML(e.fingerprintSuffix)}</code>` : ""}
      </div>
      <p class="pairing-warn">
        Device name is supplied by the client — verify the code on the device screen before approving.
      </p>
      ${actions}
    </div>`;
}

function formatPairingCountdown(sec) {
  const n = Math.max(0, Number(sec) || 0);
  const m = Math.floor(n / 60);
  const s = n % 60;
  return `${m}:${String(s).padStart(2, "0")}`;
}

async function handlePairingAction(btn, action) {
  const id = btn.dataset.id;
  if (!id) return;
  // Disable both buttons in the card while the call is in flight to
  // prevent double-tap submitting both actions.
  const card = btn.closest(".pairing-card");
  card?.querySelectorAll("button").forEach((b) => setDisabled(b, true));
  // Latch the optimistic state so the next render doesn't briefly
  // flip back to "pending" before the server has processed.
  pendingActionLatch.set(id, action === "approve" ? "approved" : "declined");
  try {
    await API.post(`/api/pairing/${encodeURIComponent(id)}/${action}`);
  } catch (err) {
    // Server rejected (cert rotated mid-tap, race lost to expire) —
    // drop the latch so the next poll surfaces the actual state.
    pendingActionLatch.delete(id);
    alert(`${action} failed: ${err.message}`);
  }
  // Force an immediate re-render so the card flips without waiting
  // for the next 3 s tick.
  renderPendingPairing();
}

// Console sign-ins (Devices page, public mode). "Sign out all other
// sessions" ends every console session but this browser's; the count is
// redrawn from the answer, since the page is not polled. A failure leaves
// the button enabled and says why in the count's place. `saved: false` is
// neither: the others are refused already, and a restart before the bridge
// next writes its sessions would sign them back in, which is said as such.
function initConsoleSessions() {
  const btn = document.getElementById("sign-out-others");
  const count = document.getElementById("console-sessions-count");
  if (!btn || !count) return;
  btn.addEventListener("click", async () => {
    setDisabled(btn, true);
    try {
      const r = await API.post("/api/console-sessions/sign-out-others");
      const n = r?.ended ?? 0;
      const ended = n === 1 ? "Signed out 1 other browser." : `Signed out ${n} other browsers.`;
      count.textContent = r?.saved === false
        ? `${ended} The bridge could not save that yet: a restart before it does would sign them back in.`
        : `${ended} Only this browser is signed in to this console now.`;
    } catch (err) {
      setDisabled(btn, false);
      count.textContent = `Could not sign the other browsers out: ${err.message}`;
    }
  });
}

// pairTokenOut: a mint or a rotation is out, one at a time on the whole page, across its swaps.
let pairTokenOut = false;
function pairTokenBusy() {
  if (pairTokenOut) alert("The bridge has not answered yet about the last token: wait for it.");
  return pairTokenOut;
}

// showPairToken shows a new token, whole and under the heading of the write
// that made it, in the dialog of the page shown when the bridge answers.
function showPairToken(r, heading) {
  const modal = document.getElementById("pair-modal");
  if (!modal) {
    const where = document.body.dataset.socket === "lan" ? "from the bridge's own machine, or over an SSH tunnel to it," : "on the Devices page";
    alert(`The new token of ${r.name} (ID ${r.id}) could not be shown. Rotating that device's token ${where} gives a new one.`);
    return;
  }
  document.getElementById("pair-qr-img").src = r.qrDataURL;
  document.getElementById("pair-url").textContent = r.url;
  document.getElementById("pair-token").textContent = r.rawToken;
  document.getElementById("pair-fp").textContent = r.fingerprint;
  renderPairAlternates(r.alternates || [], r.url);
  modal.querySelector("#pair-step-result h2").textContent = heading;
  document.getElementById("pair-step-form").hidden = true;
  document.getElementById("pair-step-result").hidden = false;
  if (!modal.open) modal.showModal();
}

// initPairModal wires the pairing dialog (layout.html's "pair-dialog")
// on a page that renders it, and returns the function that opens it at
// its first step; null on a page without it. The Devices page's "Pair
// manually" button and the dashboard checklist's Phone line both call
// it, so the QR is the same token, from the same POST /api/tokens, on
// either page. Closing after a pairing reloads the page, so a new device
// shows in the Devices list and turns the Phone line green.
function initPairModal() {
  const modal = document.getElementById("pair-modal");
  const form = document.getElementById("pair-form");
  const stepForm = document.getElementById("pair-step-form");
  const stepResult = document.getElementById("pair-step-result");
  if (!modal || !form || !stepForm || !stepResult) return null;

  modal.querySelectorAll("[data-close]").forEach((b) =>
    b.addEventListener("click", () => {
      modal.close();
      // A brand-new pairing might need to appear in the list.
      if (!stepResult.hidden) window.location.reload();
    })
  );

  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    if (pairTokenBusy()) return;
    const name = form.name.value.trim();
    const url = form.url.value.trim();
    if (!name || !url) return;
    pairTokenOut = true;
    try {
      const r = await API.post("/api/tokens", { name, url });
      showPairToken(r, "Scan, then paste");
    } catch (err) {
      alert("Pair failed: " + err.message);
    } finally {
      pairTokenOut = false;
    }
  });

  modal.querySelectorAll("[data-copy]").forEach((btn) => {
    btn.addEventListener("click", async () => {
      const id = btn.dataset.copy;
      const el = document.getElementById(id);
      if (!el) return;
      try {
        await navigator.clipboard.writeText(el.textContent);
        const old = btn.textContent;
        btn.textContent = "Copied";
        setTimeout(() => (btn.textContent = old), 1200);
      } catch {
        // Fallback: select the code so the user can cmd-C.
        const range = document.createRange();
        range.selectNodeContents(el);
        const sel = window.getSelection();
        sel.removeAllRanges();
        sel.addRange(range);
      }
    });
  });

  return () => {
    if (pairTokenBusy()) return;
    stepForm.hidden = false;
    stepResult.hidden = true;
    form.reset();
    // reset defaults from input attributes after reset()
    const urlInput = form.querySelector("input[name=url]");
    if (urlInput) urlInput.value = urlInput.defaultValue;
    modal.showModal();
  };
}

// lanRotationWarning is the rotation's confirmation on a page the
// home-network socket served (backlog B989, the plan's §6.2): it names no
// remedy that sends a new credential across the network.
function lanRotationWarning() {
  return "This page is not encrypted: the new token would cross your network in the clear, as the old one did. Rotate from the bridge's own machine, or over an SSH tunnel to it.";
}

function initDevices() {
  initConsoleSessions();
  const openBtn = document.getElementById("pair-open");

  // Pending pairing requests are hydrated by the SSE stream wired at
  // the bottom of this file. The initial snapshot lands within ms of
  // EventSource connect; thereafter, frames arrive on state change
  // and on the per-second SecondsUntilExpiry countdown while requests
  // are pending. handlePairingAction still calls renderPendingPairing
  // for instant post-tap visual feedback.

  const openPair = initPairModal();
  if (openBtn && openPair) openBtn.addEventListener("click", openPair);

  document.querySelectorAll(".revoke-token").forEach((btn) => {
    btn.addEventListener("click", async () => {
      const tr = btn.closest("tr");
      const id = tr.dataset.id;
      // A token that can only add music disconnects no device.
      const ask = tr.dataset.uploadOnly !== undefined
        ? `Revoke ${tr.dataset.name}? This token can add music to the library, and it stops working immediately.`
        : `Revoke ${tr.querySelector("td").textContent}? It'll disconnect immediately.`;
      if (!confirm(ask)) return;
      try {
        await API.delete(`/api/tokens/${id}`);
        tr.remove();
      } catch (err) {
        alert("Revoke failed: " + err.message);
      }
    });
  });

  // Rotate: replace the raw bytes of an existing token. Reuses the
  // pair-result modal layout so the operator gets a fresh QR + raw
  // shown ONCE — same UX as Mint, just keyed off `id` instead of a
  // new row. The previous raw stops validating immediately.
  document.querySelectorAll(".rotate-token").forEach((btn) => {
    btn.addEventListener("click", async () => {
      if (pairTokenBusy()) return;
      const tr = btn.closest("tr");
      const id = tr.dataset.id;
      const name = tr.dataset.name || tr.querySelector("td").textContent;
      // A page the home-network socket served (backlog B989) is plain
      // HTTP: the rotation's answer carries the new token across the
      // network as the old one crossed it, so the confirmation says so
      // before anything is sent, and the result step keeps the advice the
      // layout renders for that socket alone.
      let ask = `Rotate the token for ${name}?\n\nThe device will need to scan a fresh QR (or paste the new raw token) before it can reach the bridge again. The previous raw token stops working immediately.`;
      if (document.body && document.body.dataset.socket === "lan") ask += `\n\n${lanRotationWarning()}`;
      if (!confirm(ask)) return;
      pairTokenOut = true;
      try {
        const r = await API.post(`/api/tokens/${id}/rotate`, {});
        showPairToken(r, "Token rotated — re-scan on the device");
      } catch (err) {
        alert("Rotate failed: " + err.message);
      } finally {
        pairTokenOut = false;
      }
    });
  });

  // Set / clear expiry. The PATCH endpoint accepts an explicit JSON
  // null to clear, or an RFC3339 timestamp to set. The prompt uses
  // a duration shorthand (`24h`, `30d`, etc.) for ergonomics; empty
  // input is treated as "clear".
  document.querySelectorAll(".set-expiry-token").forEach((btn) => {
    btn.addEventListener("click", async () => {
      const tr = btn.closest("tr");
      const id = tr.dataset.id;
      const name = tr.dataset.name || tr.querySelector("td").textContent;
      const ans = prompt(
        `Expiry for ${name} — duration from now (e.g. "24h", "30d", "1y") or blank to clear.\n\nLeave blank to remove an existing expiry.`,
        ""
      );
      if (ans === null) return; // user pressed Cancel
      const trimmed = ans.trim();
      let body;
      if (trimmed === "") {
        body = { expiresAt: null };
      } else {
        const ms = parseDurationShorthand(trimmed);
        if (ms === null) {
          alert(`Couldn't parse "${trimmed}" — use 24h, 30d, 1y, etc.`);
          return;
        }
        const when = new Date(Date.now() + ms);
        body = { expiresAt: when.toISOString() };
      }
      try {
        const r = await API.patch(`/api/tokens/${id}`, body);
        const cell = tr.querySelector(".expires-cell");
        if (cell) {
          // With its zone named: loaded again, the page shows the expiry in
          // UTC (expiresText in handlers_pages.go), where it can be another day.
          cell.textContent = r.expiresAt
            ? new Date(r.expiresAt).toLocaleString(undefined, { timeZoneName: "short" })
            : "never";
        }
      } catch (err) {
        alert("Set expiry failed: " + err.message);
      }
    });
  });

  // UPnP upstream card moved to its dedicated /upnp page. Devices is
  // now strictly for paired iOS clients.
}

// initUPnP wires the /upnp page (Configured / Discovered / Add manually
// sections + the shared add/edit modal). Mounted from the
// DOMContentLoaded dispatcher below.
function initUPnP() {
  loadUpnpConfigured();
  loadUpnpDiscovered();
  wireUpnpAddManualButton();
  wireUpnpEditModal();
}

// loadUpnpConfigured fetches /api/upnp/servers and renders the
// "Configured" section. Disabled-feature state hides the section so
// the SSR-rendered feature-disabled panel is the only visible content.
async function loadUpnpConfigured() {
  const panel = document.getElementById("upnp-configured-panel");
  const list = document.getElementById("upnp-configured-list");
  if (!panel || !list) return;
  try {
    const r = await API.get("/api/upnp/servers");
    if (!r.enabled) {
      panel.hidden = true;
      return;
    }
    panel.hidden = false;
    renderUpnpConfiguredList(list, r.servers || []);
    // The add-manual panel mirrors the configured-panel visibility:
    // enabled feature → both visible.
    const addPanel = document.getElementById("upnp-add-manual-panel");
    if (addPanel) addPanel.hidden = false;
  } catch (err) {
    panel.hidden = false;
    list.innerHTML = `<p class="muted">UPnP upstream status unavailable: ${escapeHTML(err.message || String(err))}</p>`;
  }
}

// renderUpnpConfiguredList paints one row per configured server. Empty
// config list = a friendly empty state directing the operator to the
// Discovered section.
function renderUpnpConfiguredList(list, servers) {
  if (!servers.length) {
    list.innerHTML = `<p class="muted"><em>No upstream servers configured yet. Look in the <strong>Discovered on LAN</strong> section below, or use <strong>Add manually</strong>.</em></p>`;
    return;
  }
  const rows = servers.map((s) => upnpConfiguredRowHTML(s)).join("");
  list.innerHTML = `<div class="upnp-upstream-rows">${rows}</div>`;
  list.querySelectorAll("[data-upnp-rescan]").forEach((btn) => {
    btn.addEventListener("click", () => onUpnpRescanClick(btn));
  });
  list.querySelectorAll("[data-upnp-edit]").forEach((btn) => {
    btn.addEventListener("click", () => openUpnpEditModal(JSON.parse(btn.dataset.upnpEdit)));
  });
  list.querySelectorAll("[data-upnp-remove]").forEach((btn) => {
    btn.addEventListener("click", () => onUpnpRemoveClick(btn));
  });
}

// upnpConfiguredRowHTML renders one configured-server row.
function upnpConfiguredRowHTML(s) {
  const statusClass = s.discovered ? "ok" : "warn";
  const statusText = s.discovered ? "Discovered" : "Not seen yet";
  const friendly = s.friendlyName ? escapeHTML(s.friendlyName) : "<em class=\"muted\">unresolved</em>";
  const routed = s.routedTracks || 0;
  // Go's time.Time zero value serializes to "0001-01-01T00:00:00Z" — JS
  // parses that as a real year-1 date. Guard explicitly so we render
  // "never" instead of "1/1/0001, 12:00:00 AM".
  const lastWalk = (s.lastWalkFinishedAt && !s.lastWalkFinishedAt.startsWith("0001-01-01"))
    ? new Date(s.lastWalkFinishedAt).toLocaleString()
    : "never";
  const lastWalked = s.lastWalkedCount || 0;
  const lastReaped = s.lastReapedCount || 0;
  const errLine = s.lastWalkErr
    ? `<div class="upnp-upstream-err">${escapeHTML(s.lastWalkErr)}</div>`
    : "";
  const udn = s.configuredUDN || "";
  const manualURL = s.manualDescriptionURL || "";
  // Identity for DELETE / PATCH endpoints — prefer UDN when present, fall
  // back to manualDescriptionURL for SSDP-unreachable entries.
  const identity = udn || manualURL;
  // Edit payload — stashed on the button's data attr so the modal
  // can prefill without a second fetch.
  //
  // pathPrefix / rootObjectID / skipTopLevelContainers MUST carry the
  // server's real stored values. The submit handler PATCHes all four
  // editable fields unconditionally, and JSON.stringify preserves ""
  // and [] (only `undefined` is dropped) — so hardcoding blanks here,
  // as this did until 2026-08-06, meant a plain rename silently
  // cleared all three on save. They now come from
  // GET /api/upnp/servers, which echoes them for exactly this reason.
  const editPayload = JSON.stringify({
    identity, name: s.name, udn, manualURL,
    pathPrefix: s.pathPrefix || "",
    rootObjectID: s.rootObjectID || "",
    skipTopLevelContainers: s.skipTopLevelContainers || [],
  });
  return `
    <div class="upnp-upstream-row" data-name="${escapeHTML(s.name)}" data-source-id="${escapeHTML(s.sourceId || "")}">
      <div class="upnp-upstream-head">
        <strong>${escapeHTML(s.name)}</strong>
        <span class="pill ${statusClass}">${statusText}</span>
      </div>
      <div class="upnp-upstream-meta">
        <div>Friendly name: ${friendly}</div>
        <div>Routed tracks: <strong>${routed.toLocaleString()}</strong></div>
        <div>Last walk: ${lastWalk} (walked ${lastWalked.toLocaleString()}, reaped ${lastReaped.toLocaleString()})</div>
        <div class="upnp-walk-live" hidden></div>
        ${errLine}
      </div>
      <div class="upnp-upstream-actions">
        <button type="button" class="btn" data-upnp-rescan data-udn="${escapeHTML(udn)}">Rescan</button>
        <button type="button" class="btn" data-upnp-edit='${escapeHTML(editPayload)}'>Edit</button>
        <button type="button" class="btn danger" data-upnp-remove data-identity="${escapeHTML(identity)}" data-name="${escapeHTML(s.name)}">Remove</button>
      </div>
    </div>`;
}

/**
 * `upnpwalk` event: the live item count of the walk in flight.
 *
 * A walk of a 15,000-track upstream took minutes with nothing on screen,
 * and this page does not re-fetch after load — so even the after-the-fact
 * "Last walk" line only appeared on a manual reload. The event rides the
 * 500ms tick, which is affordable only because its snapshot is atomic
 * reads on the ingester; the sources event beside it costs a COUNT(*) per
 * upstream and stays on the 30s tick for that reason.
 *
 * Matched on sourceId, not the server's name: the name is operator-
 * editable and would stop matching after a rename.
 *
 * When a walk ENDS the configured list is re-fetched once, so the counts
 * the walk just changed ("Last walk", "Routed tracks") land without a
 * reload. Once, on the falling edge — not per frame.
 */
let upnpWasWalking = false;
function applyUpnpWalk(data) {
  const walking = !!(data?.walking);
  // Recorded BEFORE anything can return early. A frame arriving while the
  // list is still loading would otherwise leave the transition
  // unrecorded, and the closing frame would then find no rising edge to
  // fall from — so the refresh that makes "Last walk" current never runs.
  const wasWalking = upnpWasWalking;
  upnpWasWalking = walking;

  const rows = document.querySelectorAll(".upnp-upstream-row");
  for (const row of rows) {
    const line = row.querySelector(".upnp-walk-live");
    if (!line) continue;
    const mine = walking && data.sourceId && row.dataset.sourceId === data.sourceId;
    line.hidden = !mine;
    if (mine) {
      const count = Number(data.items || 0);
      line.textContent =
        `Walking now — ${count.toLocaleString()} ${count === 1 ? "item" : "items"} so far…`;
    }
  }
  // Gated on the container, not on the rows: this handler runs on EVERY
  // page (the SSE stream is shared), and only the UPnP page has a list to
  // refresh.
  if (wasWalking && !walking && document.getElementById("upnp-configured-list")) {
    void loadUpnpConfigured();
  }
}

// loadUpnpDiscovered fetches /api/upnp/discovered and renders the
// "Discovered on LAN" section. Each row has a "Configure…" button that
// opens the add-modal pre-filled with the discovered UDN + friendly
// name.
async function loadUpnpDiscovered() {
  const panel = document.getElementById("upnp-discovered-panel");
  const list = document.getElementById("upnp-discovered-list");
  if (!panel || !list) return;
  try {
    const r = await API.get("/api/upnp/discovered");
    if (!r.enabled) {
      panel.hidden = true;
      return;
    }
    panel.hidden = false;
    renderUpnpDiscoveredList(list, r.servers || []);
  } catch (err) {
    panel.hidden = false;
    list.innerHTML = `<p class="muted">UPnP discovery status unavailable: ${escapeHTML(err.message || String(err))}</p>`;
  }
}

function renderUpnpDiscoveredList(list, servers) {
  if (!servers.length) {
    list.innerHTML = `<p class="muted"><em>No new MediaServers seen on the LAN. The bridge sweeps every 60s by default — if a server you expect isn't here, check that it's powered on, on the same subnet, and that the router isn't blocking SSDP multicast.</em></p>`;
    return;
  }
  const rows = servers.map((s) => upnpDiscoveredRowHTML(s)).join("");
  list.innerHTML = `<div class="upnp-upstream-rows">${rows}</div>`;
  list.querySelectorAll("[data-upnp-configure]").forEach((btn) => {
    btn.addEventListener("click", () => openUpnpEditModal(JSON.parse(btn.dataset.upnpConfigure)));
  });
}

function upnpDiscoveredRowHTML(s) {
  // Pre-escape EITHER the user-supplied friendlyName OR the literal
  // fallback markup — never escape the assembled string downstream,
  // since `escapeHTML('<em ...>')` would render literal angle-bracket
  // text in place of the muted-italic placeholder. Per CodeRabbit
  // minor on PR #357 round-2.
  const friendly = s.friendlyName
    ? escapeHTML(s.friendlyName)
    : '<em class="muted">no friendly name</em>';
  const model = s.modelName || s.modelDescription || "";
  const mfr = s.manufacturer || "";
  const subtitle = [mfr, model].filter(Boolean).join(" · ");
  const seen = s.lastSeenAt ? new Date(s.lastSeenAt).toLocaleString() : "—";
  // Configure-form prefill payload. PathPrefix defaults to a sanitized
  // form of the friendly name (lowercase, alphanumeric); the operator
  // can edit before saving.
  const prefill = JSON.stringify({
    identity: "", // add-mode
    name: s.friendlyName || "",
    udn: s.udn,
    manualURL: "",
    pathPrefix: defaultPathPrefix(s.friendlyName || ""),
    rootObjectID: "",
    skipTopLevelContainers: [],
  });
  return `
    <div class="upnp-upstream-row" data-udn="${escapeHTML(s.udn)}">
      <div class="upnp-upstream-head">
        <strong>${friendly}</strong>
        <span class="pill ok">${escapeHTML(s.udn)}</span>
      </div>
      <div class="upnp-upstream-meta">
        ${subtitle ? `<div>${escapeHTML(subtitle)}</div>` : ""}
        <div>Last seen: ${escapeHTML(seen)}</div>
      </div>
      <div class="upnp-upstream-actions">
        <button type="button" class="btn primary" data-upnp-configure='${escapeHTML(prefill)}'>Configure…</button>
      </div>
    </div>`;
}

// defaultPathPrefix produces a YAML-loader-equivalent sanitized prefix:
// lowercase, alphanumeric only. Mirrors the bridge's UPnPUpstreamServerConfig
// fallback so the operator sees the same default the server would compute.
function defaultPathPrefix(name) {
  return (name || "")
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "")
    .slice(0, 32);
}

function wireUpnpAddManualButton() {
  const btn = document.getElementById("upnp-add-open");
  if (!btn) return;
  btn.addEventListener("click", () => openUpnpEditModal({
    identity: "", name: "", udn: "", manualURL: "",
    pathPrefix: "", rootObjectID: "", skipTopLevelContainers: [],
  }));
}

// openUpnpEditModal opens the add/edit dialog pre-filled with the
// supplied payload. `identity` === "" means add-mode (POST); non-empty
// means edit-mode (PATCH on that identity).
function openUpnpEditModal(payload) {
  const modal = document.getElementById("upnp-edit-modal");
  const form = document.getElementById("upnp-edit-form");
  const title = document.getElementById("upnp-edit-title");
  const errBox = document.getElementById("upnp-edit-error");
  if (!modal || !form || !title) return;
  title.textContent = payload.identity ? "Edit UPnP server" : "Add UPnP server";
  form.elements.name.value = payload.name || "";
  form.elements.udn.value = payload.udn || "";
  form.elements.manualDescriptionURL.value = payload.manualURL || "";
  form.elements.pathPrefix.value = payload.pathPrefix || "";
  form.elements.rootObjectID.value = payload.rootObjectID || "";
  form.elements.skipTopLevelContainers.value = (payload.skipTopLevelContainers || []).join("\n");
  // UDN + manualURL are identity in edit-mode; lock them so the
  // operator can't accidentally rename the row out from under the
  // PATCH endpoint (which keys on the URL path UDN, not the payload).
  form.elements.udn.readOnly = !!payload.identity;
  form.elements.manualDescriptionURL.readOnly = !!payload.identity;
  form.dataset.editIdentity = payload.identity || "";
  if (errBox) { errBox.hidden = true; errBox.textContent = ""; }
  modal.showModal();
}

function wireUpnpEditModal() {
  const modal = document.getElementById("upnp-edit-modal");
  const form = document.getElementById("upnp-edit-form");
  const cancelBtn = document.getElementById("upnp-edit-cancel");
  if (!modal || !form || !cancelBtn) return;
  cancelBtn.addEventListener("click", () => modal.close());
  form.addEventListener("submit", async (ev) => {
    ev.preventDefault();
    const identity = form.dataset.editIdentity || "";
    const body = {
      name: form.elements.name.value.trim(),
      udn: form.elements.udn.value.trim(),
      manualDescriptionURL: form.elements.manualDescriptionURL.value.trim(),
      pathPrefix: form.elements.pathPrefix.value.trim(),
      rootObjectID: form.elements.rootObjectID.value.trim(),
      skipTopLevelContainers: form.elements.skipTopLevelContainers.value
        .split(/\r?\n/)
        .map((s) => s.trim())
        .filter(Boolean),
    };
    const errBox = document.getElementById("upnp-edit-error");
    try {
      if (identity) {
        // Edit mode: PATCH only the editable fields (Name + PathPrefix +
        // RootObjectID + SkipTopLevelContainers). UDN + ManualURL are
        // identity, not editable.
        const patch = {
          name: body.name,
          pathPrefix: body.pathPrefix,
          rootObjectID: body.rootObjectID,
          skipTopLevelContainers: body.skipTopLevelContainers,
        };
        await API.patch("/api/upnp/servers?udn=" + encodeURIComponent(identity), patch);
      } else {
        await API.post("/api/upnp/servers", body);
      }
      modal.close();
      showUpnpRestartBanner();
      loadUpnpConfigured();
      loadUpnpDiscovered();
    } catch (err) {
      if (errBox) {
        errBox.hidden = false;
        errBox.textContent = err.message || String(err);
      }
    }
  });
}

async function onUpnpRescanClick(btn) {
  const udn = btn.dataset.udn || "";
  setDisabled(btn, true);
  const original = btn.textContent;
  btn.textContent = "Rescanning…";
  try {
    const q = udn ? "?udn=" + encodeURIComponent(udn) : "";
    await API.post("/api/upnp/rescan" + q);
    // Refresh the whole card so post-walk stats land in the UI.
    setTimeout(() => loadUpnpConfigured(), 1500);
  } catch (err) {
    alert("Rescan failed: " + (err.message || err));
  } finally {
    setDisabled(btn, false);
    btn.textContent = original;
  }
}

// onUpnpRemoveClick handles the Remove button on a configured-server
// row. Confirms with the operator (server name → simple confirm
// dialog; this is a destructive action that drops manifest tracks on
// the next restart), then DELETE /api/upnp/servers?udn={identity}.
async function onUpnpRemoveClick(btn) {
  const identity = btn.dataset.identity || "";
  const name = btn.dataset.name || identity;
  if (!identity) return;
  if (!confirm(`Remove "${name}" from the configured UPnP servers? Its routed tracks will drop from the manifest on the next restart.`)) {
    return;
  }
  setDisabled(btn, true);
  const original = btn.textContent;
  btn.textContent = "Removing…";
  try {
    await API.delete("/api/upnp/servers?udn=" + encodeURIComponent(identity));
    showUpnpRestartBanner();
    loadUpnpConfigured();
    loadUpnpDiscovered();
  } catch (err) {
    alert("Remove failed: " + (err.message || err));
  } finally {
    setDisabled(btn, false);
    btn.textContent = original;
  }
}

// RESTART_PENDING_KEY carries "a config change needs a restart" across a
// page navigation. There is no server-side pending-restart state — the
// `restartRequired` flag lives only on a PATCH response, and GET
// /api/settings doesn't carry one — so the browser is where this has to
// live. sessionStorage (not localStorage) scopes it to the tab session:
// a restart the operator never performed shouldn't haunt them next week.
const RESTART_PENDING_KEY = "bridge.restartPending";

/**
 * One field's outcome from a PATCH /api/settings response.
 *
 * The server reports `fields: {name: {status, reason?}}` alongside the
 * legacy `restartRequired` boolean. Falls back to the boolean when the
 * key is absent, which covers exactly one case worth covering: a console
 * served by a bridge older than the per-field report. Same-origin, so the
 * two can only disagree across a mid-upgrade page load — cheap insurance
 * against a stale tab reporting nothing at all.
 */
function applyStatusFor(resp, field) {
  const entry = resp?.fields?.[field];
  if (entry?.status) return entry;
  return { status: resp?.restartRequired ? "restart" : "live" };
}

/** Field names from a PATCH response whose status is `restart`. */
function fieldsNeedingRestart(resp) {
  const fields = (resp?.fields) || {};
  const out = Object.keys(fields).filter((k) => fields[k].status === "restart");
  // Sorted so the same set of edits always reads the same way; an
  // object's key order is insertion-dependent and would otherwise shuffle
  // between saves for no reason the operator can see.
  //
  // With an explicit comparator, not the default: a bare sort() coerces to
  // string and orders by UTF-16 code unit, which is a trap the moment the
  // array holds anything but ASCII. These are field names today, so the
  // two agree — the comparator is what keeps that from being load-bearing.
  out.sort((a, b) => a.localeCompare(b));
  // A bridge too old to send `fields` still sets the boolean.
  if (!out.length && resp?.restartRequired) return ["some settings"];
  return out;
}

/**
 * Hide settings a control plane owns on this bridge.
 *
 * A control the operator cannot act on is worse than no control: it will
 * eventually be flipped, do nothing, and be reported as a bug. The server
 * refuses these in PATCH too — this only stops them being offered.
 *
 * Hides the whole enclosing `.field` (label, input and hint together), so
 * a hidden setting leaves no orphaned caption behind. A managed field the
 * page does not render is a no-op, which is what makes the list safe to
 * carry names this build has never heard of.
 */
function hideManagedSettings(managed) {
  if (!Array.isArray(managed) || !managed.length) return;
  for (const name of managed) {
    // Attribute-value lookup, not an interpolated selector: the list
    // comes from bridge.yaml, and a name containing a quote would throw a
    // DOMException that takes the rest of the page's init down with it.
    for (const el of document.querySelectorAll("[name]")) {
      if (el.getAttribute("name") !== name) continue;
      const field = el.closest(".field") || el.closest("label") || el;
      field.hidden = true;
    }
    // Controls with no server field of their own that RESOLVE into this
    // one — the enrichment source picker becomes the two base URLs. Left
    // visible they are the worst shape a settings page has: they change,
    // they save, the page says "Saved.", and nothing happened.
    for (const el of document.querySelectorAll(`[data-managed-with="${CSS.escape(name)}"]`)) {
      el.hidden = true;
    }
  }
}

/**
 * Collapse what hiding the fields left behind.
 *
 * `hideManagedSettings` hides controls; a settings section is a heading,
 * its prose and its controls sitting as SIBLINGS under the pane, so a
 * section whose every control is managed keeps a heading and a paragraph
 * explaining a switch that is no longer on the page. On the hosted
 * product that is most of two tabs.
 *
 * The rule is deliberately conservative: a section collapses only if it
 * had at least one `.field` and every one of them is now hidden. One
 * surviving control keeps the whole section, prose included, because the
 * prose is usually about the control that survived.
 *
 * The tabs are jump links over one long form — not show/hide panes — so
 * an emptied pane needs its link hidden too, or the nav offers a scroll
 * to nothing.
 */
function collapseEmptySettingsSections() {
  for (const pane of document.querySelectorAll(".tab-pane[data-tab]")) {
    collapseSectionsIn(pane);

    // Nothing left to scroll to: hide the pane and its jump link. Guarded
    // on the pane having had fields at all, so a read-only pane (Status is
    // panels and definition lists, no inputs) is never mistaken for empty.
    const fields = Array.from(pane.querySelectorAll(".field"));
    if (fields.length && fields.every(f => f.hidden)) {
      pane.hidden = true;
      const link = document.querySelector(`.jump-link[data-tab="${CSS.escape(pane.dataset.tab)}"]`);
      if (link) link.hidden = true;
    }
  }
}

/**
 * Hide each `.section-head` in `pane` whose section has no visible field
 * left, along with everything between it and the next heading.
 *
 * A section is a heading plus the siblings that follow it — there is no
 * wrapper element — so this walks the pane's children and closes off the
 * run whenever the next heading arrives (and once more at the end).
 */
function collapseSectionsIn(pane) {
  let head = null, group = [], sawField = false, allHidden = true;
  const flush = () => {
    if (head && sawField && allHidden) {
      head.hidden = true;
      for (const el of group) el.hidden = true;
    }
  };
  for (const el of pane.children) {
    if (el.classList.contains("section-head")) {
      flush();
      head = el; group = []; sawField = false; allHidden = true;
      continue;
    }
    if (!head) continue;   // content before the first heading stays
    group.push(el);
    for (const f of fieldsWithin(el)) {
      sawField = true;
      if (!f.hidden) allHidden = false;
    }
  }
  flush();
}

/**
 * Input name behind a settings-PATCH field, where the two differ.
 *
 * Three do: the endpoints textarea is sent under a `…Text` key, and the
 * two enrich base URLs are derived from the source picker but are backed
 * by raw inputs of their own names in the Advanced block, which is what
 * `hideManagedSettings` hides when the control plane owns them.
 */
const PATCH_INPUT_NAMES = {
  customEndpointsText: "customEndpoints",
};

/**
 * Delete every key of `body` whose control this page did not offer.
 *
 * "Did not offer" is absent from the form, or inside something hidden —
 * `hideManagedSettings` hides the enclosing `.field`, and the section and
 * pane collapse hide their ancestors, so `closest("[hidden]")` catches
 * all three. A field the caller already resolved to `undefined` is left
 * alone; JSON.stringify drops it either way.
 */
function dropUnofferedFields(form, body) {
  for (const key of Object.keys(body)) {
    if (body[key] === undefined) continue;
    const name = PATCH_INPUT_NAMES[key] || key;
    const el = form.querySelector(`[name="${CSS.escape(name)}"]`);
    if (!el || el.hidden || el.closest("[hidden]")) delete body[key];
  }
}

/** The `.field` elements at or inside `el`. */
function fieldsWithin(el) {
  return el.classList.contains("field") ? [el] : el.querySelectorAll(".field");
}

function markRestartPending(pending) {
  try {
    if (pending) sessionStorage.setItem(RESTART_PENDING_KEY, "1");
    else sessionStorage.removeItem(RESTART_PENDING_KEY);
  } catch { /* private-mode / disabled storage — degrade to no memory */ }
}

function restartPending() {
  try {
    return sessionStorage.getItem(RESTART_PENDING_KEY) === "1";
  } catch { return false; }
}


// ===========================================================
// Per-page feature trays
// ===========================================================
//
// A small gear beside a heading that opens the switches for THAT
// feature, in place. Settings stays the one exhaustive surface; these
// are the two or three fields the operator is looking at the page for,
// where they are already looking.
//
// The precedent is the Duplicates page, which has carried its serving
// policy inline since it shipped. Every other togglable feature had its
// status on one page (Jobs, Smart mixes, History) and its switch on
// another, so the loop "is this on? → Settings → find the tab → toggle
// → navigate back" ran for a single checkbox.
//
// No new endpoint: PATCH /api/settings is already a partial update with
// pointer-typed fields, so a tray sends only the field it owns and the
// server's own hot-apply / restart-required rules answer for it. That
// is deliberate — a tray must never be able to mean something different
// from the same control on the Settings page.
//
// Trays are INLINE, not floating popovers. An anchored popover needs
// viewport clamping, a z-index in the ledger, outside-click dismissal
// and its own phone layout; a disclosure that expands under its heading
// needs none of those and cannot be clipped by the card it lives in.

let traySeq = 0;

// The shared /api/settings snapshot. One fetch backs every tray on a
// page — the Jobs page mounts nine — and a successful save updates it in
// place so a tray opened afterwards shows the new value rather than the
// one from page load.
//
// Dropped on every page init (see dispatchPageInit) and on every player
// route (window.BridgeFeatureTray.invalidate, from boot.js's route(); the
// player never runs a page init, and until 2026-09-28 it held one snapshot
// for the whole page load), NOT held for the session: config changes from
// places this module never sees — the Settings form, the CLI, another tab,
// a second browser — and a tray showing a value from three navigations ago
// is the same two-surfaces-disagree failure the cross-tray re-sync below
// exists to prevent. One request per visit to a page that has trays.
let traySettings = null;
let traySettingsPromise = null;

// The settings fields the control plane owns on this bridge (a snapshot's
// `managedSettings`, the effective set the PATCH refuses), or null before
// any snapshot has landed in this document. Kept across
// invalidateTraySettings on purpose: a console cannot change the deployment
// block, so a tray built after the first snapshot leaves a managed row out
// from its first paint, rather than showing it until its own fetch lands.
// Every snapshot that lands replaces it.
let trayManaged = null;

// trayFieldManaged reports whether the control plane owns a field, as the
// last snapshot said. Unknown is not managed: before the first snapshot a
// tray's rows are all shown, and all disabled until it lands (syncTray).
function trayFieldManaged(field) {
  return !!trayManaged && trayManaged.has(field);
}

// trayManagedKnown reports whether a snapshot has told this document which
// fields are managed. A tray shows every row until one has, because its rows
// sit in a gear the reader opens; a control on the page itself that only
// offers a change (the fingerprint Enable button) waits for it instead, since
// showing it to a bridge that turns out to own the switch is offering
// something that can only fail.
function trayManagedKnown() {
  return trayManaged !== null;
}

// Every tray mounted on the CURRENT page, so a save in one can re-sync
// the others: analysisEnabled appears on both the Audio analysis card
// and the Smart mixes card, and two open trays disagreeing about the
// same field is worse than either being stale.
const mountedTrays = new Set();

// Deleting from a Set during its own forEach is well-defined — a removed
// entry simply is not visited — so this needs no copy.
function pruneDetachedTrays() {
  mountedTrays.forEach((entry) => {
    if (!entry.tray.isConnected) mountedTrays.delete(entry);
  });
}

function invalidateTraySettings() {
  traySettings = null;
  traySettingsPromise = null;
}

// traySettingsSnapshot answers the shared settings snapshot, fetching it
// once per drop. A request answers the cache only while it is still the
// request the cache is waiting on: invalidateTraySettings says that
// anything fetched before it is stale, and until 2026-09-28 it left the
// request running, so its answer still became the snapshot when it landed,
// over a newer answer or in place of the one the new page waited for, and
// its failure dropped the newer request (CodeRabbit on #1088).
function traySettingsSnapshot() {
  if (traySettings) return Promise.resolve(traySettings);
  if (!traySettingsPromise) {
    const request = API.get("/api/settings")
      .then((s) => {
        const answer = s || {};
        if (traySettingsPromise !== request) return answer;
        traySettings = answer;
        trayManaged = new Set(Array.isArray(answer.managedSettings) ? answer.managedSettings : []);
        return answer;
      })
      .catch((err) => {
        if (traySettingsPromise === request) traySettingsPromise = null;
        throw err;
      });
    traySettingsPromise = request;
  }
  return traySettingsPromise;
}

/**
 * Build a feature tray. Returns { button, tray } for the caller to
 * place — attachFeatureTray below is the placement every operator page
 * wants, and the player supplies its own because its toolbar is rebuilt
 * on every route.
 *
 * spec = {
 *   title: string,          // names the feature, not the page
 *   blurb?: string | ((shown: Set<string>) => string),
 *                           // one line: what turning this on does. A function is
 *                           // given the fields of the rows the reader can see (a
 *                           // managed row is hidden, applyTrayManaged) and is asked
 *                           // again whenever that set may have changed, for a blurb
 *                           // that says how many switches it needs
 *   rows: Row[],
 *   link?: { href, text },  // deep link to the full settings section
 *   onSaved?: (field) => void, // after a save the server applied live; see saveTrayField
 * }
 * Row =
 *   { field, type: "switch", label, hint?, restart? }
 * | { field, type: "select", label, hint?, restart?, options: [[value, label], …] }
 * | { field, type: "number", label, hint?, restart?, min?, max?, unit?,
 *     placeholder?, emptyValue? }   // emptyValue: what a CLEARED box sends
 * | { type: "note", text }   // no field: an explanation, not a control
 */
function buildFeatureTray(spec) {
  const id = `feature-tray-${++traySeq}`;
  const button = document.createElement("button");
  button.type = "button";
  button.className = "tray-toggle";
  button.setAttribute("aria-expanded", "false");
  button.setAttribute("aria-controls", id);
  // The gear is decorative; the accessible name comes from the text
  // beside it, which is clipped rather than removed so the control still
  // announces WHICH feature it configures. Two gears on one page with
  // the name "Settings" would be indistinguishable by voice.
  button.innerHTML =
    `<svg class="tray-ico" viewBox="0 0 24 24" aria-hidden="true" focusable="false">` +
    `<use href="#i-settings"/></svg>` +
    `<span class="tray-toggle-label">${escapeHTML(spec.title)} settings</span>`;

  const tray = document.createElement("div");
  tray.className = "feature-tray";
  tray.id = id;
  tray.hidden = true;

  const head = document.createElement("div");
  head.className = "tray-head";
  const h = document.createElement("p");
  h.className = "tray-title";
  h.textContent = spec.title;
  head.appendChild(h);
  // The text is written by applyTrayManaged, which knows which rows the
  // reader can see: a blurb may depend on that.
  let blurbEl = null;
  if (spec.blurb) {
    blurbEl = document.createElement("p");
    blurbEl.className = "tray-blurb";
    head.appendChild(blurbEl);
  }
  tray.appendChild(head);

  const status = document.createElement("p");
  status.className = "tray-status";
  status.setAttribute("role", "status");
  status.setAttribute("aria-live", "polite");

  const controls = [];
  const body = document.createElement("div");
  body.className = "tray-rows";
  for (const row of spec.rows || []) {
    const built = buildTrayRow(row, status, controls, spec.onSaved);
    if (built) body.appendChild(built);
  }
  tray.appendChild(body);
  tray.appendChild(status);

  if (spec.link) {
    const foot = document.createElement("p");
    foot.className = "tray-foot";
    const a = document.createElement("a");
    a.href = spec.link.href;
    a.textContent = spec.link.text;
    foot.appendChild(a);
    tray.appendChild(foot);
  }

  // Prune BEFORE adding, not only when a save happens to re-sync.
  //
  // pageSignal aborts on dispatchPageInit, which the player never calls:
  // navigating /mixes → /albums → /mixes inside the player rebuilds the
  // toolbar without any teardown, so each visit would leave its tray —
  // and the detached DOM it holds — in the set forever. syncTray drops a
  // disconnected entry when it runs, but it only runs on open and after
  // a save, so a reader who never opens one accumulates them silently.
  // (Gemini on PR #763.)
  pruneDetachedTrays();
  const hasNote = (spec.rows || []).some((row) => row.type === "note");
  const entry = { button, tray, controls, hasNote, blurbEl, blurb: spec.blurb };
  // From the first paint when a snapshot has already told this document
  // which fields are managed; syncTray applies it again when one lands.
  applyTrayManaged(entry);
  mountedTrays.add(entry);
  pageSignal().addEventListener("abort", () => mountedTrays.delete(entry), { once: true });

  // Warm the shared snapshot at MOUNT, not at first open.
  //
  // The controls start disabled and unchecked, so an open that has to
  // wait for the fetch shows every switch briefly in the OFF position
  // before flipping — a reader watching that has just been told the
  // wrong thing about their own configuration, however briefly. One
  // request per page (all trays share the promise, and the Jobs page
  // mounts nine of them), issued while the reader is still reading the
  // page.
  void traySettingsSnapshot().then(() => syncTray(entry)).catch(() => {
    // Silent: nothing is open yet, so there is nowhere to report it. The
    // open path below retries and shows the error there.
  });

  const close = () => {
    tray.hidden = true;
    button.setAttribute("aria-expanded", "false");
  };
  button.addEventListener("click", () => {
    if (!tray.hidden) { close(); return; }
    tray.hidden = false;
    button.setAttribute("aria-expanded", "true");
    // Normally a no-op: the mount-time warm above has already landed and
    // syncTray has run. This is the retry path for a snapshot that failed
    // or is still in flight, and the only place the failure can be
    // reported, because it is the only place the reader is looking.
    if (!traySettings) {
      status.textContent = "Loading…";
      status.dataset.tone = "";
      traySettingsSnapshot()
        .then(() => { status.textContent = ""; syncTray(entry); })
        .catch((err) => {
          status.dataset.tone = "err";
          status.textContent = `Could not read settings: ${err.message || err}`;
        });
    }
    const first = tray.querySelector("input, select, button, a");
    if (first) first.focus();
  });
  tray.addEventListener("keydown", (e) => {
    if (e.key !== "Escape") return;
    e.stopPropagation();
    close();
    button.focus();
  });

  return { button, tray };
}

// buildTrayRow renders one row and registers its control so syncTray can
// push server values into it. A "note" row has no control and is just
// prose — used where a page has something to explain but nothing to
// switch (History, whose recording gate is per-device on iOS by design).
//
// Split into trayControlFor / trayLabelFor rather than one branchy
// function: the two type switches are independent decisions (what
// element the value lives in, and where the badge sits relative to it)
// and reading them apart is what makes the badge rule legible.
function buildTrayRow(row, status, controls, onSaved) {
  if (row.type === "note") {
    const p = document.createElement("p");
    p.className = "tray-note";
    p.textContent = row.text || "";
    return p;
  }
  if (!row.field) return null;

  const input = trayControlFor(row);
  // Disabled until the snapshot lands: an unpopulated switch shows
  // "off", and a reader who flips it is turning ON something that may
  // already be on — or, worse, watching a PATCH send the value the
  // control happened to default to.
  setDisabled(input, true);
  input.dataset.field = row.field;

  const wrap = document.createElement("div");
  wrap.className = "tray-row";
  wrap.appendChild(trayLabelFor(row, input));
  if (row.hint) {
    const hint = document.createElement("small");
    hint.className = "tray-hint";
    hint.textContent = row.hint;
    wrap.appendChild(hint);
  }

  const ctl = { row, input, onSaved, wrap };
  controls.push(ctl);
  // change, not input: a number field would otherwise PATCH on every
  // keystroke, and "6" on the way to "60" is a real, saved value.
  input.addEventListener("change", () => saveTrayField(ctl, status));
  return wrap;
}

// trayControlFor builds the element the value lives in.
function trayControlFor(row) {
  if (row.type === "select") {
    const sel = document.createElement("select");
    for (const [value, label] of row.options || []) {
      const opt = document.createElement("option");
      opt.value = value;
      opt.textContent = label;
      sel.appendChild(opt);
    }
    return sel;
  }
  if (row.type === "number") {
    const num = document.createElement("input");
    num.type = "number";
    if (row.min != null) num.min = String(row.min);
    if (row.max != null) num.max = String(row.max);
    // A field whose settings response carries `omitempty` and whose
    // stored value is 0 arrives ABSENT, and an empty box beside a card
    // reading "every 6 h" looks like a disagreement rather than "unset,
    // so the default applies". updateCheckIntervalHours is the one field
    // in that shape — backups report their effective values.
    if (row.placeholder) num.placeholder = row.placeholder;
    return num;
  }
  const box = document.createElement("input");
  box.type = "checkbox";
  box.setAttribute("role", "switch");
  return box;
}

// trayLabelFor wraps the control in its label, with the restart badge on
// the side the layout needs it.
function trayLabelFor(row, input) {
  const label = document.createElement("label");
  // A switch borrows app.css's `label.checkbox` outright rather than
  // restyling one: the console has one toggle, and a tray that grew its
  // own would be a second thing to keep in step with it. `.tray-switch`
  // carries only the compact metrics (a tray is denser than a settings
  // pane), which is why the borrowed class comes first.
  const isField = row.type === "select" || row.type === "number";
  label.className = isField ? "tray-field" : "checkbox tray-switch";

  const text = document.createElement("span");
  text.className = "tray-label";
  text.textContent = row.label;
  const badge = row.restart ? document.createElement("span") : null;
  if (badge) {
    badge.className = "badge warn";
    badge.textContent = "restart";
  }

  if (!isField) {
    // A switch reads left to right — toggle, what it does, then the
    // caveat — which is also the order the Settings page uses.
    label.append(input, text);
    if (badge) label.appendChild(badge);
    return label;
  }

  // Badge with the LABEL, not after the control. In a narrow tray the
  // label takes its own line and the control keeps its unit beside it,
  // so a trailing badge landed alone on a third line and read as a
  // stray chip belonging to nothing.
  const headGroup = document.createElement("span");
  headGroup.className = "tray-field-head";
  headGroup.appendChild(text);
  if (badge) headGroup.appendChild(badge);
  label.append(headGroup, input);
  if (row.unit) {
    const u = document.createElement("span");
    u.className = "tray-unit";
    u.textContent = row.unit;
    label.appendChild(u);
  }
  return label;
}

// trayValueOf reads a control's current value in the shape the PATCH
// field expects — bool for a switch, string for a select, number for a
// number field, or null for a number box that holds no whole number.
function trayValueOf(ctl) {
  if (ctl.row.type === "select") return ctl.input.value;
  if (ctl.row.type === "number") {
    // A box whose text the browser cannot read has the value "" too, and is
    // not a blank one.
    if (ctl.input.validity.badInput) return null;
    if (ctl.input.value !== "") return wholeNumber(ctl.input.value) ?? null;
    // A field whose stored 0 means "use the built-in default" can be
    // cleared back to it, the way the Settings form's own `|| "0"` does.
    // Only where the row says so: for a field with no such sentinel a
    // blank box is a mistake, and silently sending 0 would turn a
    // fat-finger into a saved value.
    return ctl.row.emptyValue ?? null;
  }
  return ctl.input.checked;
}

function trayApplyValue(ctl, value) {
  if (ctl.row.type === "select") ctl.input.value = value == null ? "" : String(value);
  else if (ctl.row.type === "number") ctl.input.value = value == null ? "" : String(value);
  else ctl.input.checked = !!value;
}

// syncTray pushes the shared snapshot into a tray's controls and enables
// them. Called on first open and after any tray's successful save.
function syncTray(entry) {
  if (!traySettings) return;
  // Self-pruning. Operator pages tear their trays down through
  // pageSignal, but the player rebuilds its toolbar on every internal
  // route WITHOUT re-running dispatchPageInit — so a tray left behind by
  // a navigation from /mixes to /albums would stay in the set with a
  // detached node. Cheap, and it means the player needs no hook of its own.
  if (!entry.tray.isConnected) {
    mountedTrays.delete(entry);
    return;
  }
  for (const ctl of entry.controls) {
    trayApplyValue(ctl, traySettings[ctl.row.field]);
    setDisabled(ctl.input, false);
  }
  applyTrayManaged(entry);
}

// applyTrayManaged leaves out of a tray every row whose field the control
// plane owns on this bridge, and hides the gear once nothing is left to
// show.
//
// The settings PATCH refuses a managed field, so a switch offered for one
// could only answer "Save failed", which is what every tray did on a
// managed bridge until 2026-09-28 (backlog B35): the variant panel's gear
// offered PCM upscaling and CarPlay, the Jobs page's Backups and Update
// checks gears offered nothing else. Hidden, not shown disabled, as the
// Settings page hides the same fields (hideManagedSettings) and the library
// page leaves out the roots form: a greyed switch on a hosted bridge reads
// as something the reader could earn. The row's input is disabled too, so
// nothing can send it. A tray keeps its gear while a field row or a note
// row is left, since a note is written for the reader whatever the switches
// are (History's). A blurb given as a function is written here too, from the
// fields the reader can see: the CarPlay pre-generation tray said "All three
// switches have to be on" beside the two rows a managed bridge leaves it
// (backlog B68), and a sentence that counts switches has to count the ones
// the reader can see.
function applyTrayManaged(entry) {
  let shown = entry.hasNote;
  const shownFields = new Set();
  for (const ctl of entry.controls) {
    const managed = trayFieldManaged(ctl.row.field);
    ctl.wrap.hidden = managed;
    if (managed) setDisabled(ctl.input, true);
    else {
      shown = true;
      shownFields.add(ctl.row.field);
    }
  }
  if (entry.blurbEl) {
    entry.blurbEl.textContent = typeof entry.blurb === "function" ? entry.blurb(shownFields) : entry.blurb;
  }
  entry.button.hidden = !shown;
  if (!shown && !entry.tray.hidden) {
    entry.tray.hidden = true;
    entry.button.setAttribute("aria-expanded", "false");
  }
}

// updateChecksOffLost is what a settings save that sent update checks off
// (sent, its body) adds to its failure where the bridge gave no answer at
// all, err carrying no status (backlog B761's round 3): with no answer, the
// console cannot tell whether the off was saved or what stopped it, so the
// words claim no cause and say to check the switch once the bridge answers.
// The off waits for an install of another process that is past its decision
// and is saved after its swap (round 4); on the bridge's Windows service,
// which that swap stops, it is refused at once instead, a 409 with words of
// its own. A refusal the bridge answered, the 503 of a stop among them, says
// what happened in its own words, and gets nothing.
function updateChecksOffLost(sent, err) {
  if (sent?.updateCheckEnabled !== false || err?.status) return "";
  return "; update checks may not have been turned off: once the bridge answers, " +
    "check the switch and turn them off again if they are on.";
}

async function saveTrayField(ctl, status) {
  // The console sends only what it showed. A managed row is hidden and its
  // input disabled (applyTrayManaged), so only a change dispatched from
  // script gets here, and the PATCH would refuse it whole: snap the control
  // back and send nothing.
  if (trayFieldManaged(ctl.row.field)) {
    if (traySettings) trayApplyValue(ctl, traySettings[ctl.row.field]);
    return;
  }
  const value = trayValueOf(ctl);
  if (value == null) {
    status.dataset.tone = "err";
    status.textContent = "Enter a whole number.";
    return;
  }
  status.dataset.tone = "";
  status.textContent = "Saving…";
  // setDisabled gives focus back to the switch once it is enabled again,
  // unless something else took focus while the save was out: every tray
  // save left a keyboard user's focus on the body until 2026-09-28 (Chrome
  // 152). syncTray enables the switch too, on a save that landed, and gives
  // it back there; the finally does for every other outcome.
  setDisabled(ctl.input, true);
  let appliedLive = false;
  try {
    const r = await API.patch("/api/settings", { [ctl.row.field]: value });
    if (traySettings) traySettings[ctl.row.field] = value;
    // A tray saves exactly ONE field, so read that field's own answer
    // rather than the request-wide rollup. They agree here today, but
    // the rollup is an OR: the moment a tray ever sends a second field
    // it would start reporting a neighbour's restart as this switch's.
    const applied = applyStatusFor(r, ctl.row.field);
    if (applied.status === "restart") {
      markRestartPending(true);
      status.dataset.tone = "warn";
      // The server's reason, when it has one, beats our generic line:
      // it is the difference between "restart to apply" and "there is no
      // sweeper on this bridge, so it will never apply until you do".
      status.textContent = applied.reason
        ? `Saved — ${applied.reason}`
        : "Saved — restart the bridge to apply.";
      if (applied.reason) status.title = applied.reason;
    } else if (applied.status === "unchanged") {
      status.dataset.tone = "ok";
      status.textContent = "Already set.";
    } else {
      status.dataset.tone = "ok";
      status.textContent = "Saved.";
    }
    appliedLive = applied.status === "live";
    // Every OTHER tray on the page, so a shared field can't show two
    // different answers at once.
    for (const other of mountedTrays) syncTray(other);
  } catch (err) {
    // Snap the control back to what the server still holds: leaving it
    // showing the rejected value is the one outcome that lies.
    if (traySettings) trayApplyValue(ctl, traySettings[ctl.row.field]);
    status.dataset.tone = "err";
    status.textContent = `Save failed: ${err.message || err}` +
      updateChecksOffLost({ [ctl.row.field]: value }, err);
  } finally {
    setDisabled(ctl.input, false);
  }
  // A save the server applied live can change what the page around the
  // tray shows, and only the page can redraw that: the variant panel's
  // "switched off" note sat beside "Saved." until the next render
  // (CodeRabbit on #1068). The field goes with it, so a caller redraws
  // only for a switch that changes what it draws. Not on "restart" or
  // "unchanged": nothing on the page has moved, and a redraw would take
  // the tray, and the restart instruction in it, away with it. After the
  // snapshot, the status and every other tray have taken the new value,
  // and outside the try, so a callback that throws cannot turn a save
  // that landed into "Save failed".
  if (appliedLive && ctl.onSaved) ctl.onSaved(ctl.row.field);
}

/**
 * Mount a tray onto a heading row: the gear goes INSIDE `head`, the tray
 * immediately after it. That lands the panel under the heading and above
 * the card's body on the Jobs page, and under the page title on a page
 * head — the same relationship in both, with no per-caller placement.
 *
 * A missing head is a no-op, not a throw: every operator initX is
 * nil-guarded so a page that renders without a given card stays silent.
 */
function attachFeatureTray(head, spec) {
  if (!head || !head.parentNode) return null;
  const { button, tray } = buildFeatureTray(spec);
  // Into the head's action GROUP when it has one, not the head itself.
  //
  // .panel-head wraps, and a job card in the two-up grid is ~320px wide:
  // heading + badge + trigger button + gear overflows it, so a gear added
  // as a third child of the head dropped onto a line of its own at the
  // LEFT edge — below the heading, nowhere near the controls it belongs
  // with. Inside .panel-actions the whole group wraps together and stays
  // one block.
  (head.querySelector(":scope > .panel-actions") || head).appendChild(button);
  head.parentNode.insertBefore(tray, head.nextSibling);
  return { button, tray };
}

// The player module is an ES module and app.js is a deferred classic
// script, so there is no import between them — the same one-way window
// handshake boot.js already uses for window.__player, in the other
// direction. Exposed as functions rather than the internals so the
// player cannot reach the snapshot cache. `invalidate` is what the
// player's router calls on each route, the drop an operator page gets
// from dispatchPageInit, which the player never runs.
window.BridgeFeatureTray = { build: buildFeatureTray, invalidate: invalidateTraySettings };

// showUpnpRestartBanner injects (or refreshes) a one-time "Restart
// required" banner above the configured panel so the operator knows
// their CRUD action won't take effect until the next bridge restart.
// Idempotent — calling it twice doesn't stack banners.
//
// The link used to target an anchor named `danger` that exists in no
// template, and the Settings page's only restart affordance
// (`#restart-btn`) is `hidden` until a restart-requiring save reveals it
// — so following the banner landed the operator on a page with no
// Restart button at all. The flag below is what lets Settings reveal it
// on load; `#restart-actions` is a real anchor.
// (TestAppJSSettingsAnchorsExistInTheRenderedPage pins that pairing, and
// it scans this file's raw text — don't write a settings-anchor URL in a
// comment here or it reads as a live link.)
function showUpnpRestartBanner() {
  markRestartPending(true);
  const host = document.querySelector(".page.upnp");
  if (!host) return;
  let banner = document.getElementById("upnp-restart-banner");
  if (!banner) {
    banner = document.createElement("div");
    banner.id = "upnp-restart-banner";
    banner.className = "panel banner-warn";
    banner.innerHTML = `
      <strong>Restart required</strong> — changes to the upstream
      server list don't take effect until the bridge restarts.
      Use the <a href="/settings#restart-actions">Restart</a> button on the
      Settings page when you're ready.`;
    host.insertBefore(banner, host.firstChild.nextSibling); // after h1
  }
}

// renderPairAlternates populates the Pair-modal "Other URLs the
// device will try" list. The QR's onebit://pair?...&urls=... payload
// already carries every alternate; the displayed list mirrors that
// so the operator sees what they actually shared with the device
// (pre-fix the modal showed only the primary URL, which mislead an
// operator into thinking only one URL had been shared and the iOS
// app couldn't roam). The primary URL appears first in the alternates
// slice and is rendered separately as `pair-url`, so it's filtered
// out here.
function renderPairAlternates(alternates, primary) {
  const block = document.getElementById("pair-alternates-block");
  const list = document.getElementById("pair-alternates");
  if (!block || !list) return;
  list.replaceChildren();
  const others = (alternates || []).filter((u) => u !== primary);
  if (others.length === 0) {
    block.hidden = true;
    return;
  }
  for (const u of others) {
    const li = document.createElement("li");
    const code = document.createElement("code");
    code.textContent = u;
    li.appendChild(code);
    list.appendChild(li);
  }
  block.hidden = false;
}

// parseDurationShorthand handles the prompt's free-text input —
// "24h", "30d", "1y" — and converts to milliseconds. Returns null
// for anything it can't parse. Deliberately small/forgiving; the
// PATCH endpoint accepts a full RFC3339 if the operator wants more
// precision than this helper offers.
function parseDurationShorthand(s) {
  const m = /^(\d+)\s*([hdwmy])$/i.exec(s);
  if (!m) return null;
  const n = parseInt(m[1], 10);
  const unit = m[2].toLowerCase();
  const hour = 3600 * 1000;
  switch (unit) {
    case "h": return n * hour;
    case "d": return n * 24 * hour;
    case "w": return n * 7 * 24 * hour;
    case "m": return n * 30 * 24 * hour; // approximate; calendar-aware would need a date library
    case "y": return n * 365 * 24 * hour;
  }
  return null;
}

// --- settings ---

// Settings is ONE SCROLLING SCREEN with a sticky jump list.
//
// It was seven tabs, which flattened a long form but made the operator
// hunt: the General tab held three fields, the state that explains why
// a feature is doing nothing lived on a different tab from its toggle,
// and two of the seven were read-only. Everything is on one page now;
// the old tab strip becomes an in-page jump list, and per-section
// <details> carry the fields most operators never touch.
//
// The no-JS fallback is what made this cheap: the template never
// marked panes hidden, so "every section visible" was already the
// pre-init state. This function now only wires navigation — it never
// hides anything, so a JS failure degrades to a plain long form rather
// than an empty page.
//
// ?tab=<id> still works: the Jobs page deep-links into a section, and
// that link now scrolls rather than switching. Same URL, same landing
// place.
function initSettingsTabs() {
  const links = document.querySelectorAll(".jump-link[data-tab]");
  const panes = document.querySelectorAll(".tab-pane[data-tab]");
  if (links.length === 0 || panes.length === 0) return;

  const byId = new Map();
  panes.forEach(p => byId.set(p.dataset.tab, p));

  function markActive(id) {
    links.forEach(l => {
      const on = l.dataset.tab === id;
      l.classList.toggle("active", on);
      if (on) l.setAttribute("aria-current", "true");
      else l.removeAttribute("aria-current");
    });
  }

  function goTo(id, { push }) {
    const pane = byId.get(id);
    if (!pane) return;
    pane.scrollIntoView({ behavior: prefersReducedMotion() ? "auto" : "smooth", block: "start" });
    markActive(id);
    if (push) {
      try { sessionStorage.setItem("settings.activeTab", id); } catch { /* private mode */ }
    }
  }

  links.forEach(l => {
    l.addEventListener("click", (e) => {
      e.preventDefault();
      goTo(l.dataset.tab, { push: true });
    });
  });

  // Scrollspy: highlight whichever section owns the top of the
  // viewport. rootMargin pulls the trigger line down from the very top
  // so a heading that has just scrolled under the sticky header still
  // reads as current.
  if ("IntersectionObserver" in window) {
    const io = new IntersectionObserver((entries) => {
      const visible = entries.filter(e => e.isIntersecting)
        .sort((a, b) => a.boundingClientRect.top - b.boundingClientRect.top);
      if (visible.length) markActive(visible[0].target.dataset.tab);
    }, { rootMargin: "-80px 0px -70% 0px" });
    panes.forEach(p => io.observe(p));
  }

  const urlTab = new URLSearchParams(window.location.search).get("tab");
  let saved = null;
  try { saved = sessionStorage.getItem("settings.activeTab"); } catch { /* private mode */ }
  // URL wins over the remembered tab, and both must still name a section
  // that exists — a saved id survives a release that removed its pane.
  let initial = null;
  if (urlTab && byId.has(urlTab)) initial = urlTab;
  else if (saved && byId.has(saved)) initial = saved;
  if (initial) {
    // Jump without smooth scrolling on load — animating to a section
    // the operator asked for by URL just delays it.
    byId.get(initial).scrollIntoView({ block: "start" });
    markActive(initial);
  } else {
    markActive(panes[0].dataset.tab);
  }
}

// renderSettingsPrereqs answers, next to each toggle, the question the
// operator actually has: "it says on — is it doing anything?"
//
// This exists because of a real state on the author's own bridge.
// bridge.yaml said analysis.enabled: true and the toggle rendered on;
// /api/jobs said degradedReason "sox_missing" (the boot-time precheck
// failed, so the pool was never wired); /api/analysis/stats said
// enabled:false, soxAvailable:true (sox is findable NOW); /api/doctor
// said audio-toolchain ok. Four endpoints, four true statements, and
// audio analysis had done nothing for nine days of uptime.
//
// None of those facts was next to the switch. Putting the gate's
// VERDICT and the PREREQUISITE side by side is worth more than any
// default change. The verdict was a boot snapshot then, so the chip
// said "restart to apply" when the two disagreed; both sox gates are
// live now (a 30 s probe), and a disagreement is a probe about to
// catch up.
async function renderSettingsPrereqs() {
  const slots = {
    analysis: document.getElementById("prereq-analysis"),
    upscale: document.getElementById("prereq-upscale"),
    fingerprint: document.getElementById("prereq-fingerprint"),
  };
  if (!slots.analysis && !slots.upscale && !slots.fingerprint) return;

  // Upscale is NOT a node on /api/jobs — it has no sweeper, so it never
  // grew a card there. Reading `jobs.upscale` (which this function did
  // until 2026-08-30) yields undefined on every bridge, so the chip
  // could never paint "active" for anyone. It is the same endpoint the
  // stats block on this page already polls, so taking the verdict from
  // there means the chip and the numbers beneath it cannot disagree.
  const [jobs, doctor, upscale] = await Promise.all([
    API.get("/api/jobs").catch(() => null),
    API.get("/api/doctor").catch(() => null),
    API.get("/api/upscale/stats").catch(() => null),
  ]);
  const checks = new Map();
  if (doctor?.available && doctor.report && Array.isArray(doctor.report.checks)) {
    for (const c of doctor.report.checks) checks.set(c.name, c);
  }

  const paint = (slot, { running, degradedReason, check, justFound, offLabel }) => {
    if (!slot) return;
    slot.hidden = false;
    if (running) {
      slot.dataset.state = "ok";
      slot.textContent = "active";
      return;
    }
    if (degradedReason) {
      // The toggle is on and the feature is not running. Say which
      // way the disagreement points, because the fix differs: a
      // missing tool needs installing, while one the doctor finds
      // usable now is one the gate's probe has not caught up with.
      // A restart changes neither.
      const live = check?.status === "ok";
      slot.dataset.state = "warn";
      slot.textContent = live
        ? `not running yet — ${justFound}; picked up within a minute`
        : `not running — ${check ? check.summary : degradedReason}`;
      return;
    }
    slot.dataset.state = "off";
    slot.textContent = offLabel;
  };

  const audio = checks.get("audio-toolchain");
  paint(slots.analysis, {
    running: !!(jobs?.analysis?.enabled && !jobs.analysis.degradedReason),
    degradedReason: jobs?.analysis?.enabled ? jobs.analysis.degradedReason : "",
    check: audio,
    justFound: "sox was just found",
    offLabel: audio?.status === "ok" ? "off — sox is available" : "off",
  });
  // `enabled` here is the RUNTIME verdict, not the persisted config flag:
  // the live upscale gate, the flag AND a usable sox, the one /v1/health
  // reads. The switch beside the chip is the flag as saved (the page
  // renders it checked from the config, and this runs once, at load), so
  // a switch that is on beside a verdict that is off is the missing tool,
  // which is the disagreement this chip exists to surface. Until
  // 2026-09-28 the verdict read the flag alone and this chip said
  // "active" on a bridge with no sox.
  const upscaleSwitch = document.querySelector('input[name="upscaleEnabled"]');
  paint(slots.upscale, {
    running: !!(upscale?.enabled),
    degradedReason: upscale && !upscale.enabled && upscaleSwitch?.checked ? "sox_missing" : "",
    check: audio,
    justFound: "sox was just found",
    offLabel: audio?.status === "ok" ? "off — sox is available" : "off",
  });
  // `active` is the fingerprint gate (the switch AND fpcalc AND a key),
  // `enabled` the switch alone. The chip read `enabled` as running until
  // 2026-09-28, so it said "active" beside a switch whose card said
  // degraded, on a bridge without fpcalc: the upscale chip's defect, one
  // switch over.
  //
  // The check's one warning is a missing user key, which the gate opens
  // without (backlog B1972), so for this chip it stands as ok: named as the
  // cause, it would send its reader after a key that is not in the way.
  const fpJob = jobs?.fingerprint;
  const fp = checks.get("fingerprint-toolchain");
  paint(slots.fingerprint, {
    running: !!(fpJob?.active),
    degradedReason: fpJob?.enabled && !fpJob.active ? (fpJob.degradedReason || "degraded") : "",
    check: fp?.status === "warn" ? { ...fp, status: "ok" } : fp,
    justFound: "fpcalc was just found",
    offLabel: fp?.status === "ok" ? "off" : "off — needs fpcalc and an AcoustID key",
  });
}

// numOrUndef parses a numeric form field, yielding undefined (which
// JSON.stringify drops, leaving the server's pointer nil = "unchanged")
// for a blank or malformed value. Distinct from `|| 0` because 0 is a
// real value for at least one of these fields.
function numOrUndef(v) {
  if (v === null || String(v).trim() === "") return undefined;
  const n = Number.parseInt(v, 10);
  return Number.isNaN(n) ? undefined : n;
}

// wholeNumber is the number a text writes in plain digits, or undefined where
// it writes none that can be sent as typed: a browser's number box takes 1e3,
// of which parseInt reads the 1, and past 2^53 a number is rounded.
function wholeNumber(text) {
  const n = Number(text);
  return /^-?\d+$/.test(text) && Number.isSafeInteger(n) ? n : undefined;
}

// notPlainDigits is the label of the form's first number box whose text cannot
// be sent as typed, or "". A blank box and one that holds what the bridge gave
// it pass, whatever that is; the snapshot count's does not where the save has
// to send it anyway (keepUnconfirmed, buildSettingsPayload).
function notPlainDigits(form, keepUnconfirmed) {
  for (const box of form.querySelectorAll('input[type="number"]')) {
    const asked = box.value !== box.defaultValue || (keepUnconfirmed && box.name === "backupKeep");
    if (box.disabled || box.value === "" || !asked || wholeNumber(box.value) !== undefined) continue;
    return (box.labels[0]?.textContent || box.name).replace(/\s+/g, " ").trim();
  }
  return "";
}

function prefersReducedMotion() {
  return window.matchMedia && window.matchMedia("(prefers-reduced-motion: reduce)").matches;
}

// initEnrichmentSource wires the Enrichment tab's source picker: the Atlas
// URL field shows only for source=atlas, "custom" opens the Advanced raw
// fields, and hand-editing a raw URL flips the picker to Custom so the
// submit-time mapping never silently overwrites a manual edit.
function initEnrichmentSource() {
  const sel = document.querySelector('select[name="enrichSource"]');
  if (!sel) return;
  const atlasField = document.getElementById("enrich-atlas-field");
  const advanced = document.getElementById("enrich-advanced");
  const apply = () => {
    if (atlasField) atlasField.hidden = sel.value !== "atlas";
    if (advanced && sel.value === "custom") advanced.open = true;
  };
  sel.addEventListener("change", apply);
  for (const name of ["enrichMusicBrainzBaseURL", "enrichCoverArtBaseURL"]) {
    document.querySelector(`[name="${name}"]`)?.addEventListener("input", () => {
      if (sel.value !== "custom") {
        sel.value = "custom";
        apply();
      }
    });
  }
}

// mapEnrichSourceToBases resolves the source picker + Atlas URL + raw fields
// into the two base URLs the PATCH actually carries (the config schema is
// unchanged — URLs stay the single source of truth). Returns null with an
// error message when Atlas is selected without a URL.
function mapEnrichSourceToBases(fd) {
  const src = fd.get("enrichSource") || "custom";
  if (src === "musicbrainz") {
    return { mb: "", ca: "" }; // public defaults
  }
  if (src === "atlas") {
    // Trailing-slash trim via a loop, not /\/+$/ — Sonar flags that regex
    // class as super-linear under backtracking.
    let a = (fd.get("enrichAtlasURL") || "").trim();
    while (a.endsWith("/")) a = a.slice(0, -1);
    if (!a) return { err: "Atlas URL is required when the enrichment source is Atlas." };
    return { mb: a + "/ws/2", ca: a };
  }
  return {
    mb: fd.get("enrichMusicBrainzBaseURL") || "",
    ca: fd.get("enrichCoverArtBaseURL") || "",
  };
}

/**
 * Build the PATCH body for a Settings save.
 *
 * An explicit allowlist, NOT a FormData dump: this payload IS the
 * settings wire surface, so a control that renders without a line here
 * saves nothing while the page still reports "Saved." — worse than not
 * offering it, and caught exactly that way in a browser more than once.
 * Adding a control to the template means adding it here in the same
 * change.
 *
 * `enrichBases` is passed in rather than resolved here because resolving
 * it can FAIL (an unparseable Atlas URL), and the caller is where that
 * error has a message element to go to. `keepUnconfirmed` is the caller's
 * too: it hears how each save ended.
 */
function buildSettingsPayload(form, fd, enrichBases, keepUnconfirmed) {
  const copyBox = form.querySelector('[name="cloudCopyEnabled"]');
  const body = {
    libraryName: fd.get("libraryName"),
    listenAddress: fd.get("listenAddress"),
    adminAddress: fd.get("adminAddress"),
    scanIntervalSec: parseInt(fd.get("scanIntervalSec"), 10),
    // Phase C update settings. Checkbox is "on"/null per FormData
    // semantics; coerce to bool so the server's pointer-typed
    // patch field always receives a real value (not null/missing).
    updateAutoInstall: fd.get("updateAutoInstall") === "on",
    updateQuietHours: fd.get("updateQuietHours") || "",
    updateCheckIntervalHours: parseInt(fd.get("updateCheckIntervalHours") || "0", 10),
    // update.checkEnabled (backlog B761), the same checkbox coercion.
    updateCheckEnabled: fd.get("updateCheckEnabled") === "on",
    // Custom endpoints come in as a single textarea string ("URL\n
    // URL\n…"). Send the textarea form — the server splits on
    // newlines or commas and validates each entry. Sending the
    // explicit string (not the parsed array) lets the server be
    // the single source of truth on splitting/validation.
    customEndpointsText: fd.get("customEndpoints") || "",
    // v1.2 Audio quality opt-in — same checkbox-coerce-to-bool
    // pattern as updateAutoInstall above so the server's
    // pointer-typed patch field always receives a real value.
    upscaleEnabled: fd.get("upscaleEnabled") === "on",
    analysisEnabled: fd.get("analysisEnabled") === "on",
    smartPlaylistsEnabled: fd.get("smartPlaylistsEnabled") === "on",
    // CarPlay-optimize gate (default ON in YAML; only active while
    // upscaleEnabled). Restart-required — the optimize closures are
    // resolved once at `bridge serve` startup.
    optimizeEnabled: fd.get("optimizeEnabled") === "on",
    // Background pre-generation of those optimize variants. NOT
    // restart-required — the sweeper reads the flag live and the PATCH
    // nudges it, so an off→on flip starts work immediately.
    autoOptimizeEnabled: fd.get("autoOptimizeEnabled") === "on",
    // DSD → PCM renditions. NOT restart-required — every DSD gate reads
    // the caps live and the PATCH nudges the sweeper.
    dsdRenderEnabled: fd.get("dsdRenderEnabled") === "on",
    // fsnotify library watcher opt-in. Restart-required — the
    // watcher goroutine starts at `bridge serve` startup.
    libraryWatchEnabled: fd.get("libraryWatchEnabled") === "on",
    // cloudCopy.enabled (backlog B2023). Restart-required: serve starts the
    // sign-in to 1-bit Cloud, or none, once. It goes out only where its box is
    // not as the page was given it or last saved it, or a save of another
    // setting from an old window would turn on again what another one turned
    // off. cloudCopySwitch holds the box while nobody knows how that stands.
    cloudCopyEnabled: copyBox?.disabled || copyBox?.checked === copyBox?.defaultChecked
      ? undefined
      : fd.get("cloudCopyEnabled") === "on",
    uploadEnabled: fd.get("uploadEnabled") === "on",
    allowDelete: fd.get("allowDelete") === "on",
    // Backup cadence + retention. These became editable with the
    // settings consolidation and MUST be listed here: this payload is
    // an explicit allowlist, not a FormData dump, so a field that
    // renders but isn't mapped saves nothing while the page still
    // reports "Saved." — which is worse than not offering it. Caught
    // exactly that way in the browser.
    //
    // parseInt with a NaN guard rather than `|| 0`: 0 is a MEANINGFUL
    // value for the interval (it disables the periodic ticker), so
    // coercing a blank field to 0 would silently turn backups off.
    backupIntervalHours: numOrUndef(fd.get("backupIntervalHours")),
    // The count goes out only where its text is no longer the one the page
    // was given or last saved (its defaultValue, which the submit handler
    // moves). A save of another setting must not put an old page's number
    // back over one set since: 7 over -1 turns the deletion of old snapshots
    // on. Nor may it round a number past 2^53. But while a count this page
    // sent is unconfirmed, the file may hold that one, and the box's goes out
    // whatever its text.
    backupKeep: !keepUnconfirmed && fd.get("backupKeep") === form.querySelector('[name="backupKeep"]')?.defaultValue
      ? undefined
      : numOrUndef(fd.get("backupKeep")),
    // Data retention. numOrUndef for the same reason as the interval
    // above and a sharper one: 0 is the MEANINGFUL default here ("keep
    // everything"), and it is also how an operator turns a window back
    // off, so a blank box must send nothing rather than coerce to 0.
    retentionPlaybackHistoryDays: numOrUndef(fd.get("retentionPlaybackHistoryDays")),
    retentionDeviceRegistrationDays: numOrUndef(fd.get("retentionDeviceRegistrationDays")),
    // enrich.enabled and enrich.deezerEnabled (backlog B617). Live; the
    // server writes only off, so a save with both on leaves no key.
    enrichEnabled: fd.get("enrichEnabled") === "on",
    enrichDeezerEnabled: fd.get("enrichDeezerEnabled") === "on",
    // Enrich upstream base URLs, resolved from the source picker above
    // (blank = public MusicBrainz / Cover Art defaults; atlas = derived
    // <url>/ws/2 + <url>; custom = the raw Advanced fields). Server
    // validates + normalizes; live.
    enrichMusicBrainzBaseURL: enrichBases.mb,
    enrichCoverArtBaseURL: enrichBases.ca,
    // Rich-tier Atlas metadata opt-in (bios/descriptions via the app
    // ferry). Restart-required; same checkbox-coerce pattern.
    atlasEnabled: fd.get("atlasEnabled") === "on",
    atlasLyricsEnabled: fd.get("atlasLyricsEnabled") === "on",
    // Acoustic fingerprinting: toggle + two set-only key fields. A blank
    // key input means "keep the current key" — drop the field entirely
    // (undefined → removed by JSON.stringify → server pointer stays
    // nil) rather than relying on the server's blank-is-noop guard.
    fingerprintEnabled: fd.get("fingerprintEnabled") === "on",
    fingerprintApiKey: (fd.get("fingerprintApiKey") || "").trim() || undefined,
    fingerprintUserKey: (fd.get("fingerprintUserKey") || "").trim() || undefined,
    // PR 4 — Tailscale + mDNS hot-reload fields. Tailscale
    // dropdown value is one of "cli" / "tsnet" / "disabled";
    // it stays offered in public mode (tailnet-routed public
    // bridges are legitimate). A change to "disabled" stops the
    // cli helper at once and the built-in node at the next
    // restart; one into "cli" or "tsnet" waits for a restart
    // (the answer's `fields` say which). The mDNS checkbox is the
    // FormData "on"/null shape, coerced to bool — and in
    // public mode its field is hidden, which dropUnofferedFields
    // below now turns into an omission. This comment used to say
    // the literal `false` was needed "to keep the server's
    // pointer-typed patch field happy"; it is not, and an omitted
    // pointer field is the honest way to say "not offered, so
    // not changed".
    tailscaleMode: fd.get("tailscaleMode") || "",
    // The embedded node's diagnostic-log uploads (B749). Restart-required:
    // the node reads the consent as it is built at startup.
    tailscaleUploadDiagnosticLogs: fd.get("tailscaleUploadDiagnosticLogs") === "on",
    mdnsEnabled: fd.get("mdnsEnabled") === "on",
    // UPnP/DLNA toggle (restart-required). In public mode the checkbox
    // is rendered `disabled`, so omit the field entirely there (undefined
    // → dropped by JSON.stringify → server's pointer stays nil → no
    // change). Coercing a disabled checkbox to false would silently
    // overwrite a stored dlnaEnabled=true and trigger a spurious
    // restartRequired (Gemini on PR #342).
    dlnaEnabled: form.querySelector('input[name="dlnaEnabled"]')?.disabled
      ? undefined
      : fd.get("dlnaEnabled") === "on",
  };

  // Send what the page SHOWED, and nothing else.
  //
  // This payload is an explicit allowlist that names every field, so a
  // control the page did not offer was still being sent — as `false`,
  // `""` or `0`, because that is what `fd.get` on a missing or hidden
  // input coerces to. On a bridge with managed settings the PATCH is
  // refused WHOLE if any managed field is supplied, so renaming the
  // library failed with a wall of nineteen field names it had nothing
  // to do with. Driven in a browser against a managed fixture, where
  // the only editable field on the page could not be saved at all.
  //
  // `dlnaEnabled` above already did this for its own case (a disabled
  // checkbox, Gemini on PR #342); this is the same rule for every
  // field, keyed on whether the control is in the document and visible
  // rather than on what its value coerced to — a checkbox legitimately
  // reads `false` when it is offered and unticked.
  dropUnofferedFields(form, body);
  return body;
}

// landOnRestart brings the row with the Restart button into the window and holds
// it there while the page still grows: the endpoints and the certificate are asked
// for once the page is shown, and their cards came in above the row and pushed it
// out again. It lets go at the first thing somebody does, when the page is left,
// and after five seconds.
function landOnRestart() {
  const row = document.getElementById("restart-actions");
  const centre = () => row.scrollIntoView({ block: "center" });
  centre();
  const grows = new ResizeObserver(centre);
  grows.observe(document.querySelector("main"));
  const over = new AbortController();
  const letGo = () => {
    grows.disconnect();
    clearTimeout(late);
    over.abort();
  };
  const late = setTimeout(letGo, 5000);
  for (const act of ["keydown", "wheel", "touchstart", "pointerdown"]) {
    window.addEventListener(act, letGo, { capture: true, passive: true, signal: over.signal });
  }
  pageSignal().addEventListener("abort", letGo, { signal: over.signal });
}

// cloudCopySwitch keeps the switch "Copy music to 1-bit Cloud" (backlog B2023) and
// the lines under it in step with what the bridge has saved, as far as the page
// knows that. The box's defaultChecked is what the page was given or last saved,
// with which the next save compares the box. It is held while a save that carries
// it is out. A save that got no answer may have been written or not, and another
// window may have changed the switch since, so the bridge is asked then. Until it
// has said how the switch stands, the box stays held, which keeps it out of every
// save, and the end of each save asks again.
//
// The line on going back to an older version is there while bridge.yaml holds the
// key, or may. Where the bridge says something else than what the save sent, that
// proves nothing of the file: the save can have been overtaken by the question and
// still be on its way into it, so the line stays until another save has settled
// that, and the page says no more than how the switch stood. Its advice to take the
// key out by hand holds for the file that the page was opened over, until a save has
// changed that.
//
// A save whose answer got lost and that the bridge has all the same waits for a
// restart like any other, which restartWaits is told.
//
// The rules of this switch: .claude/rules/cloudcopy.md, "The switch, the lock and the start".
function cloudCopySwitch(form, restartWaits) {
  const box = form.querySelector('[name="cloudCopyEnabled"]');
  const line = document.getElementById("cloud-copy-rollback");
  const advice = document.getElementById("cloud-copy-filed");
  let filed = line?.hidden === false;
  let coming = false; // that a save which the bridge had not when it was asked may still be written
  let doubt = null; // stands for the save that got no answer, until the bridge was heard
  const showLines = () => {
    line.hidden = !filed && !coming && !doubt;
    if (advice) advice.hidden = !filed || Boolean(doubt);
  };
  const show = (on, written) => {
    doubt = null;
    box.checked = box.defaultChecked = on;
    setDisabled(box, false);
    if (on || written) {
      filed = on;
      coming = false;
      advice?.remove();
    }
    showLines();
  };
  return {
    out: () => setDisabled(box, true),
    saved: (on, status) => show(on, status === "restart"),
    // A refusal of the save that sent on wrote nothing, so box and line stay as they
    // are.
    failed(refused, on) {
      if (refused) setDisabled(box, false);
      else doubt = { sent: on };
    },
    // settle ends a save: where nobody knows how the switch stands, it asks the
    // bridge, and adds what came of that to what the page says of the save.
    async settle(msg) {
      const about = doubt;
      if (!about) return;
      const said = msg.textContent;
      let on;
      try {
        on = (await API.get("/api/settings", AbortSignal.timeout(15_000))).cloudCopyEnabled;
      } catch {
        // The bridge is not heard, and on stays undefined.
      }
      if (doubt && doubt !== about) return; // this answer is older than the save in doubt now
      if (doubt && typeof on === "boolean") {
        about.came = on === about.sent;
        if (about.came) restartWaits();
        else coming = true;
        show(on, false); // which ends the doubt
      }
      if (doubt) showLines();
      const words = doubt ? 'Load this page again to see whether "Copy music to 1-bit Cloud" is on.'
        : about.came ? '"Copy music to 1-bit Cloud" shows what the bridge has saved.'
        : '"Copy music to 1-bit Cloud" shows how it stood a moment ago. Your change may still come through: load this page again to see.';
      if (msg.textContent === said) msg.textContent = `${said}${/[.!?]$/.test(said) ? "" : "."} ${words}`;
    },
  };
}

function initSettings() {
  initSettingsTabs();
  // Hide control-plane-owned settings before anything else wires them:
  // the operator should never see a switch this bridge will refuse.
  // Fire-and-forget — a failed read leaves every field visible, which is
  // the pre-existing behaviour and strictly better than a blank page.
  API.get("/api/settings")
    .then(d => {
      hideManagedSettings(d?.managedSettings);
      collapseEmptySettingsSections();
    })
    .catch(() => {});
  // The Updates panel lives on this page; its wiring used to sit in the
  // dashboard init, from when Stats and Settings were one page.
  wireUpdatePanel();
  void renderSettingsPrereqs();
  initEnrichmentSource();
  // Cert info is a one-shot fetch — the cert doesn't change without
  // a restart, so polling it is wasted work. The endpoints panel is
  // hydrated by the SSE stream wired at the bottom of this file.
  refreshCertInfo();

  // Backups panel (moved from dashboard in PR #129) — refresh
  // count/most-recent on settings page load + wire the snapshot-now
  // button. The download/export button is intentionally missing —
  // backups contain the TLS private key and token hashes, and a
  // one-click web download would be a credential extraction surface.
  // Operators move snapshots offsite with scp/rsync.
  const backupBtn = document.getElementById("backup-now");
  if (backupBtn) {
    backupBtn.addEventListener("click", async () => {
      const oldText = backupBtn.textContent;
      setDisabled(backupBtn, true);
      backupBtn.textContent = "Snapshotting…";
      try {
        await API.post("/api/backups");
      } catch (err) {
        alert("Snapshot failed: " + err.message);
      } finally {
        backupBtn.textContent = oldText;
        setDisabled(backupBtn, false);
      }
      // After a failure too: on a full disk the bridge may have removed older
      // snapshots for one it then could not write (B1811).
      await refreshBackups();
    });
  }
  refreshBackups();

  // Tailscale HTTPS panel (moved from dashboard in PR #129) — bind
  // the Re-mint cert button. The panel itself stays hidden until
  // the SSE-driven `renderTailscaleTile` reveals it on a tailscaled
  // node detection event; that handler is page-agnostic and finds
  // the element by id regardless of which page hosts it.
  bindTailscaleRefreshButton();

  // Autocert (ACME / Let's Encrypt) panel (PR 3) — fetch once on
  // page load + repaint on a slow tick (cert renewal is ~60 days,
  // so a 60 s poll is well within the freshness window). Hidden
  // by default; refreshAutocertTile reveals it when the closure
  // returns a non-empty Domain (= operator configured
  // `autocert.enabled: true`).
  //
  // Re-init guard: initSettings() is re-entrant on SPA navigation
  // back to Settings; clear any previous timer before starting a
  // fresh one to prevent poll stacking (CodeRabbit Major on PR
  // #293).
  refreshAutocertTile();
  if (autocertPollTimer) {
    clearInterval(autocertPollTimer);
    autocertPollTimer = null;
  }
  // pageInterval clears the poll when the Settings page scope is torn
  // down (a boost navigation away), so it can't keep hitting the network
  // in the background. The clear-before-set above stays as a defensive
  // no-op — dispatchPageInit runs each init once per scope.
  autocertPollTimer = pageInterval(refreshAutocertTile, 60_000);

  const form = document.getElementById("settings-form");
  const msg = document.getElementById("settings-msg");
  const restartBtn = document.getElementById("restart-btn");
  if (!form) return;

  // Reveal the Restart button on load when a restart is already pending
  // from an earlier action in this session — a settings save, or a UPnP
  // upstream add/remove/edit on the /upnp page (whose banner links here).
  // Without this the button stays `hidden` until the operator happens to
  // make another restart-requiring save on this page, so following that
  // banner led to a page with no way to restart. Where the bridge itself knows
  // of a change that waits (cloudCopyWaits), it has drawn the button, and no
  // save takes that one away.
  const restartDrawn = restartBtn?.hidden === false;
  if (restartBtn && (restartDrawn || restartPending())) {
    restartBtn.hidden = false;
    // The hash lands before this runs, and the browser won't scroll to
    // an element that was hidden at that moment — do it ourselves.
    if (location.hash === "#restart-actions") landOnRestart();
  }

  // Snapshot the customEndpoints textarea at page-load so the submit
  // handler can detect operator-driven changes and warn before
  // submitting. The bridge doesn't auto-rotate the cert when this list
  // changes (preserves iOS pinning until the operator explicitly
  // rotates), but the cert STAYS stale relative to the new list until
  // the operator hits Rotate — which loses every paired iOS device.
  // Loud confirm preempts the "saved but doesn't work, why?"
  // troubleshooting cycle.
  const customEndpointsField = form.querySelector("[name=customEndpoints]");
  const customEndpointsOriginal = customEndpointsField
    ? normaliseCustomEndpointsText(customEndpointsField.value)
    : "";

  // keepSaves numbers the saves that carry the snapshot count, and
  // keepUnconfirmed says that the latest of them went out and has no answer
  // that settles it: the bridge may have written its count or not. Only that
  // save's own answer takes the mark down. An older one's says nothing of the
  // count sent after it.
  let keepSaves = 0;
  let keepUnconfirmed = false;
  const restartWaits = () => {
    markRestartPending(true);
    if (restartBtn) restartBtn.hidden = false;
  };
  const copySwitch = cloudCopySwitch(form, restartWaits);

  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    const badBox = notPlainDigits(form, keepUnconfirmed);
    if (badBox) {
      showMsg(msg, "err", badBox + ": write a whole number in digits.");
      return;
    }
    const fd = new FormData(form);

    // Custom-endpoints diff check. Only confirm when the normalised
    // form differs — whitespace / blank-line edits don't trip the
    // dialog, since the server normalises the same way.
    const customNow = normaliseCustomEndpointsText(fd.get("customEndpoints") || "");
    if (customNow !== customEndpointsOriginal) {
      const ok = confirm(
        "Saving will change the advertised endpoint list, but the TLS " +
        "certificate's SAN coverage stays unchanged until you rotate it.\n\n" +
        "iOS devices will only be able to connect to a custom endpoint " +
        "AFTER you rotate the cert (`bridge cert rotate` — there is no " +
        "console button, by design) and re-pair every device." +
        "\n\nProceed with saving?"
      );
      if (!ok) return;
    }

    // Resolve the Enrichment tab's source picker into the two base URLs
    // the server expects (PATCH surface unchanged; picker is UI-only).
    const enrichBases = mapEnrichSourceToBases(fd);
    if (enrichBases.err) {
      showMsg(msg, "err", enrichBases.err);
      return;
    }

    const body = buildSettingsPayload(form, fd, enrichBases, keepUnconfirmed);
    const keepSave = body.backupKeep === undefined ? 0 : ++keepSaves;
    const unconfirmedBefore = keepUnconfirmed;
    if (keepSave) keepUnconfirmed = true;
    const copySent = body.cloudCopyEnabled !== undefined;
    if (copySent) copySwitch.out();

    try {
      const r = await API.patch("/api/settings", body);
      // The next save compares the snapshot count with the text just saved,
      // never with the box, which may have been typed in since.
      if (keepSave && keepSave === keepSaves) {
        form.querySelector('[name="backupKeep"]').defaultValue = fd.get("backupKeep");
        keepUnconfirmed = false;
      }
      // Sync the Advanced raw inputs to what was actually saved so the
      // picker view and the raw view can't disagree after a save.
      const mbRaw = form.querySelector('[name="enrichMusicBrainzBaseURL"]');
      const caRaw = form.querySelector('[name="enrichCoverArtBaseURL"]');
      if (mbRaw) mbRaw.value = enrichBases.mb;
      if (caRaw) caRaw.value = enrichBases.ca;
      // An AcoustID key was just persisted: clear the secret from the DOM
      // and flip the placeholder to the on-file state so a later unrelated
      // save can't re-send it and the UI reflects that a key is stored.
      // A key corrected while this save was out stays for the next one.
      for (const name of ["fingerprintApiKey", "fingerprintUserKey"]) {
        const fpKey = form.querySelector(`[name="${name}"]`);
        if (!fpKey || !body[name]) continue;
        if (fpKey.value.trim() === body[name]) fpKey.value = "";
        fpKey.placeholder = "key on file — leave blank to keep it";
      }
      // Name the pending fields instead of "some fields": this form
      // submits ~20 at once, and "some" leaves the operator to guess
      // which of their edits is the one still waiting.
      const pending = fieldsNeedingRestart(r);
      // No button means the host owns the lifecycle (the template drops
      // it when `restart` is a managed control), so telling the operator
      // to restart names an action they have no way to take. The DOM is
      // the signal on purpose: it IS the server's decision, so the two
      // cannot disagree the way a second copy of the flag could.
      let saved = "Saved.";
      if (r.restartRequired) {
        saved = restartBtn
          ? `Saved. Needs a restart to apply: ${pending.join(", ")}.`
          : `Saved. Applies when the host next restarts this bridge: ${pending.join(", ")}.`;
      }
      showMsg(msg, r.restartRequired ? "warn" : "ok", saved);
      // Sticky across navigation: a save that needs a restart must still
      // be pending when the operator comes back to this page. Never
      // CLEAR it here — an unrelated hot-applied save doesn't undo a
      // restart another change is still waiting on.
      if (r.restartRequired) {
        restartWaits();
      } else if (!restartDrawn && !restartPending()) {
        if (restartBtn) restartBtn.hidden = true;
      }
      // The update check's switch changed (backlog B761): the Updates panel
      // shows it now, from a whole status, rather than at the next updates
      // frame (renderUpdateTile writes every row from what it is handed).
      if (r?.fields?.updateCheckEnabled?.status === "live") {
        void API.get("/api/updates").then(renderUpdateTile).catch(() => {});
      }
      if (copySent) copySwitch.saved(body.cloudCopyEnabled, r?.fields?.cloudCopyEnabled?.status);
      // The Tailscale mode changed (backlog B1839): the tile below says what
      // that did now, rather than at the next tailscale frame, which does not
      // come at all when the status is the one the stream sent last.
      if (["live", "restart"].includes(r?.fields?.tailscaleMode?.status)) {
        void API.get("/api/tailscale/status").then(renderTailscaleTile).catch(() => {});
      }
    } catch (err) {
      // A 4xx with a code is the bridge's own refusal, which wrote nothing:
      // the count stands as it did before this save.
      const refused = Boolean(err.code) && err.status >= 400 && err.status < 500;
      if (keepSave && keepSave === keepSaves && refused) keepUnconfirmed = unconfirmedBefore;
      if (copySent) copySwitch.failed(refused, body.cloudCopyEnabled);
      showMsg(msg, "err", "Save failed: " + err.message + updateChecksOffLost(body, err));
    }
    await copySwitch.settle(msg);
  });

  restartBtn?.addEventListener("click", () => requestBridgeRestart(restartBtn, msg, ""));

  // Audio-quality + audio-analysis tiles are driven by the SSE
  // `upscale` / `analysis` events (applyUpscaleStats / applyAnalysisStats)
  // — the initial-emit hydrates them on page load and the 5 s medium tick
  // refreshes them, diff-suppressed. No per-tab 5 s pollers. The
  // clear-all-variants modal still does a one-shot refresh for immediate
  // post-delete feedback.
  initUpscaleClearAllModal();
  initUpscaleTarget();
}

// requestBridgeRestart is the console's restart, from the button btn, saying
// how it went in msg: the Settings page's, and the Player page's, which adds
// note to the question. One flow, so the two pages cannot word a restart two
// ways.
//
// The dataset attribute is rendered by the template from IsSupervised, which
// the server populates from `supervision.IsSupervised()`. When false, the
// bridge isn't under launchd / systemd / SCM and an exit won't be relaunched —
// pre-fix this confirm dialog claimed otherwise ("until the service manager
// relaunches it") and the operator was left staring at a dead admin page
// wondering why nothing came back. Branch on the live flag so the dialog tells
// the truth. A host that owns restarts (`managedControls: [restart]`) renders
// no button, and the route refuses one.
async function requestBridgeRestart(btn, msg, note) {
  const supervised = btn.dataset.supervised === "true";
  const prompt = supervised
    ? "Restart the bridge now? The page will become unreachable until the service manager relaunches it (~1–2 s)."
    : "Stop the bridge now? This bridge isn't running under a service manager, so the page will go down and you'll need to start it again manually.";
  if (!confirm(note ? `${prompt}\n\n${note}` : prompt)) return;
  showMsg(msg, "warn", "Waiting for in-flight streams to finish…");
  try {
    // The handler now waits for /v1/read + /v1/download to drain before
    // exiting, and only answers once it has. Awaiting it is therefore
    // the moment the restart is genuinely about to happen — and the
    // body says whether anyone got cut off. It says nothing of the
    // bridge's own player, which the restart stops.
    const r = await API.post("/api/restart");
    // Honoured — the pending-restart debt is settled.
    markRestartPending(false);
    let post = supervised
      ? "Restart signalled. Reload the page in a few seconds."
      : "Stop signalled. Start the bridge again manually, then reload.";
    if (r?.drained === false && r.inflight > 0) {
      // Say it plainly rather than reporting a clean restart: someone
      // was listening and we went ahead anyway.
      post = `${post} (${r.inflight} stream${r.inflight === 1 ? "" : "s"} still ` +
        `in flight after ${Math.round((r.waitedMs || 0) / 1000)}s — interrupted.)`;
    }
    showMsg(msg, "warn", post);
  } catch (err) {
    if (isExpectedRestartDisconnect(err)) {
      // The bridge writes 202 then `os.Exit(0)` after a 100 ms
      // grace window — we may catch the response (`TypeError`
      // when the connection drops mid-read, or `SyntaxError`
      // when the empty body fails JSON.parse). Both mean
      // "request was honoured, server is on its way out."
      markRestartPending(false);
      const post = supervised
        ? "Restart signalled (server went away)."
        : "Stop signalled (server went away). Start it again manually.";
      showMsg(msg, "warn", post);
    } else {
      // A real HTTP error (4xx/5xx) is wrapped by `errorFrom-
      // Response` as a plain `Error` whose message starts with
      // the status code. Don't claim "signalled" — the request
      // never landed. CodeRabbit on PR #124 caught the prior
      // catch path conflating these two branches.
      const verb = supervised ? "Restart" : "Stop";
      showMsg(msg, "err", `${verb} request failed: ${err.message}`);
    }
  }
}

// Required typed phrase for the "Clear all upscaled variants"
// destructive action. Matches the `bridge artwork --gc
// --confirm GC-ARTWORK` CLI convention — exact case + dash
// sensitivity so an accidental click can't tab-+-Enter through.
const UPSCALE_CLEAR_PHRASE = "delete-all-variants";

function initUpscaleClearAllModal() {
  const btn = document.getElementById("upscale-clear-all-btn");
  const modal = document.getElementById("upscale-clear-modal");
  if (!btn || !modal) return; // settings page not loaded yet
  const input = document.getElementById("upscale-clear-modal-input");
  const submitBtn = document.getElementById("upscale-clear-modal-submit");
  const statusEl = document.getElementById("upscale-clear-modal-status");

  btn.addEventListener("click", () => {
    input.value = "";
    setDisabled(submitBtn, true);
    statusEl.hidden = true;
    statusEl.textContent = "";
    modal.showModal();
    // Defer focus to next tick so the dialog has time to mount.
    setTimeout(() => input.focus(), 0);
  });

  modal.querySelectorAll("[data-close]").forEach((closeBtn) =>
    closeBtn.addEventListener("click", () => modal.close())
  );

  input.addEventListener("input", () => {
    submitBtn.disabled = input.value !== UPSCALE_CLEAR_PHRASE;
  });

  submitBtn.addEventListener("click", async () => {
    // Belt-and-braces: re-check the phrase here too. The disabled
    // gate above should make this branch unreachable, but a future
    // JS regression that leaves the button enabled mustn't be able
    // to fire the delete without the operator's exact typed
    // confirmation.
    if (input.value !== UPSCALE_CLEAR_PHRASE) return;
    setDisabled(submitBtn, true);
    statusEl.hidden = false;
    statusEl.textContent = "Deleting every variant…";
    try {
      const res = await fetch("/api/upscale/variants?confirm=true", {
        method: "DELETE",
        headers: { "Content-Type": "application/json" },
      });
      if (res.status === 503) {
        // Bridge upscale feature toggled off mid-flight. Re-enable
        // the submit button so the operator can retry after
        // toggling the feature back on without having to close
        // and re-open the modal (which would also force them to
        // re-type the confirmation phrase). Mirror of the
        // variant-delete 503 handler — same
        // reasoning, same fix shape. CodeRabbit Minor on PR #220
        // (post-merge — comment landed 37 s after merge).
        statusEl.textContent = "Upscale feature is disabled on this bridge.";
        setDisabled(submitBtn, false);
        return;
      }
      if (!res.ok) {
        const body = await res.text();
        throw new Error(body || `HTTP ${res.status}`);
      }
      const data = await res.json();
      statusEl.textContent =
        `Done · deleted ${data.deletedCount} variants, ` +
        `freed ${formatBytes(data.freedBytes ?? 0)}.`;
      // Refresh stats so the "Cached variants" / "Cached on disk"
      // counters reflect the post-delete state. The SSE `upscale` frame
      // would catch up within 5 s anyway, but this one-shot fetch closes
      // the visual loop on the operator's action immediately.
      refreshUpscaleStats();
      // Auto-close after a short readback window so the operator
      // sees the result before the modal disappears.
      setTimeout(() => {
        if (modal.open) modal.close();
      }, 1500);
    } catch (err) {
      statusEl.textContent = `Couldn’t delete: ${err.message}`;
      setDisabled(submitBtn, false); // allow retry without retyping
    }
  });
}

// applyUpscaleStats renders the Settings "Audio quality" tile from an
// /api/upscale/stats payload. Driven by the SSE `upscale` event (and the
// clear-all modal's one-shot refreshUpscaleStats). Looks up the tile
// itself, so it's a no-op on every page except Settings.
function applyUpscaleStats(r) {
  const tile = document.getElementById("upscale-stats");
  if (!tile || !r) return;
  // Hide the whole tile when the feature has never been used (no cached
  // variants AND feature is currently off). A disabled feature with
  // cached files keeps the tile up so the operator sees historical state
  // and disk usage.
  const hasHistory = r.cachedVariants > 0;
  if (!r.enabled && !hasHistory) {
    tile.hidden = true;
    return;
  }
  tile.hidden = false;
  // Honest per-kind split — the combined "cached variants" line used
  // to lump upscaled + optimized together, so an all-optimize library
  // read as if it had upscaled work it never did.
  const upN = r.upscaledVariants ?? 0;
  const optN = r.optimizedVariants ?? 0;
  setText("upscale-upscaled", `${upN} file${upN === 1 ? "" : "s"} · ${formatBytes(r.upscaledBytes ?? 0)}`);
  setText("upscale-optimized", `${optN} file${optN === 1 ? "" : "s"} · ${formatBytes(r.optimizedBytes ?? 0)}`);
  setText("upscale-cached-count", r.cachedVariants ?? 0);
  setText("upscale-cached-bytes", formatBytes(r.cachedBytes ?? 0));
  if (r.pool) {
    setText("upscale-workers", r.pool.workers);
    setText("upscale-queue", r.pool.queueLen + " / " + r.pool.queueCap);
    setText("upscale-inflight", r.pool.inflight);
    setText("upscale-done", r.pool.done);
    setText("upscale-failed", r.pool.failed);
  } else {
    // Feature is off but we have cached variants — show the historical
    // fields, em-dash the live ones: the payload leaves the pool out while
    // the upscale gate is closed, though the pool itself runs on every
    // bridge, so a counter here would read as a feature on and idle.
    setText("upscale-workers", "—");
    setText("upscale-queue", "—");
    setText("upscale-inflight", "—");
    setText("upscale-done", "—");
    setText("upscale-failed", "—");
  }
  // Toggle the "Clear all upscaled variants" button: nothing to clear
  // when the cache is empty, so disable to communicate that visually.
  const clearBtn = document.getElementById("upscale-clear-all-btn");
  if (clearBtn) {
    clearBtn.disabled = !(r.cachedVariants > 0);
  }
}

// initUpscaleTarget seeds the Settings → Audio "Upscale target" picker
// from GET /api/upscale/target and wires the Apply button to the
// existing PATCH /api/upscale/target endpoint (the same one the batch
// coordinator reads per submission — hot-applied, no restart). The
// selects are deliberately name-less so they never serialise into the
// surrounding settings <form>'s Save payload; this control owns its
// own apply path. No-op on pages without the picker.
function initUpscaleTarget() {
  const rateSel = document.getElementById("upscale-target-rate");
  const bitsSel = document.getElementById("upscale-target-bits");
  const applyBtn = document.getElementById("upscale-target-apply");
  const msg = document.getElementById("upscale-target-msg");
  if (!rateSel || !bitsSel || !applyBtn) return;

  // Select `value` on a <select> silently no-ops when no <option>
  // matches — a bootstrap-seeded or hand-PATCHed off-list value would
  // then render as whatever option happens to be first, and Apply
  // would silently rewrite the stored target. Inject the live value
  // as an option instead so the picker always shows reality.
  const selectValue = (sel, value) => {
    const v = String(value);
    if (![...sel.options].some((o) => o.value === v)) {
      const opt = document.createElement("option");
      opt.value = v;
      opt.textContent = sel === rateSel ? `${(value / 1000).toFixed(1)} kHz` : `${v}-bit`;
      sel.appendChild(opt);
    }
    sel.value = v;
  };

  (async () => {
    try {
      const t = await API.get("/api/upscale/target");
      if (t.targetRate > 0) selectValue(rateSel, t.targetRate);
      if (t.targetBits > 0) selectValue(bitsSel, t.targetBits);
      setDisabled(applyBtn, false);
    } catch (err) {
      // 503 = manifest store not wired (test harness) — leave the
      // button disabled so Apply can't fire against a dead endpoint.
      showMsg(msg, "err", `Couldn’t load the current target: ${err.message}`);
    }
  })();

  applyBtn.addEventListener("click", async () => {
    const body = {
      targetRate: parseInt(rateSel.value, 10),
      targetBits: parseInt(bitsSel.value, 10),
    };
    setDisabled(applyBtn, true);
    try {
      const r = await API.patch("/api/upscale/target", body);
      showMsg(msg, "ok",
        `Target set to ${(r.targetRate / 1000).toFixed(1)} kHz / ${r.targetBits}-bit — applies to the next generation request.`);
    } catch (err) {
      showMsg(msg, "err", `Couldn’t set the target: ${err.message}`);
    } finally {
      setDisabled(applyBtn, false);
    }
  });
}

// refreshUpscaleStats does a one-shot fetch + render — used by the
// clear-all modal to close the visual loop immediately (the SSE `upscale`
// frame would otherwise catch up within 5 s).
async function refreshUpscaleStats() {
  try {
    applyUpscaleStats(await API.get("/api/upscale/stats"));
  } catch (err) {
    console.warn("upscale stats fetch failed:", err);
  }
}

// applyUpscale is the `upscale` SSE entry point — it drives BOTH the
// Settings "Audio quality" tile and the Jobs page "Workers" grid. Each
// renderer is a no-op on the page that lacks its container, so one event
// feeds whichever surface is open.
// The pool's lifetime completion count as of the last frame, so the
// player can tell when generated variants have actually landed.
// `null` until the first frame: the initial snapshot on a bridge that
// has done work since boot must not read as a batch finishing now.
let lastUpscaleCompleted = null;

function applyUpscale(r) {
  applyUpscaleStats(r); // Settings tile
  renderWorkerGrid(r); // Jobs page live pipeline
  notifyUpscaleProgress(r); // Player variant panels
}

/**
 * Tell the player when generated variants have actually landed.
 *
 * The player rides this stream rather than opening its own — boot.js is
 * loaded after app.js precisely so it can reuse this one EventSource.
 *
 * The signal is the pool's lifetime DONE + FAILED count advancing, not
 * a busy→idle edge. The edge looked like the natural choice and is
 * wrong: a small batch can start and finish between two frames, so the
 * client never observes `busy` at all and the edge never fires. Two
 * tracks on two workers reproduced it every time — the server had the
 * variants, the panel sat at 0 / 2 until a manual reload.
 *
 * The counters do not have that hole, because SSE frames are
 * diff-suppressed: a completion CHANGES the payload, so a completion
 * always produces a frame, however brief the work was.
 *
 * `settled` additionally reports that the queue is now empty, which the
 * player uses to bypass its own throttle — a long batch creeps under
 * the throttle, and its final result must never be the update that gets
 * throttled away.
 */
function notifyUpscaleProgress(r) {
  const pool = r?.pool;
  if (!pool) return;
  const completed = (pool.done || 0) + (pool.failed || 0);
  const idle = !(pool.inflight > 0 || pool.queueLen > 0);
  const advanced = lastUpscaleCompleted !== null && completed > lastUpscaleCompleted;
  lastUpscaleCompleted = completed;
  if (!advanced) return;
  window.dispatchEvent(new CustomEvent("bridge:upscale", {
    detail: { settled: idle },
  }));
}

// workerElapsedTimer ticks the per-worker elapsed labels locally (1 s) so
// the SSE frame can stay diff-suppressed while a job runs (it carries an
// immutable startedAtUnixMs, not a server-computed elapsed). Only runs
// while at least one worker is busy.
let workerElapsedTimer = null;

// renderWorkerGrid paints the Jobs page "Workers" panel from the SSE
// `upscale` payload's pool.activeWorkers. No-op off the Jobs page. The
// panel hides when the upscale feature is off: the payload leaves the
// pool out while the gate is closed, so there are no workers to show.
function renderWorkerGrid(r) {
  const panel = document.getElementById("workers-panel");
  const grid = document.getElementById("workers-grid");
  if (!panel || !grid) return; // not on the Jobs page
  const workers = (r?.pool?.activeWorkers) || [];
  if (workers.length === 0) {
    panel.hidden = true;
    grid.textContent = "";
    stopWorkerElapsedTicker();
    return;
  }
  panel.hidden = false;
  grid.textContent = "";
  let anyBusy = false;
  workers.forEach((w) => {
    const row = document.createElement("div");
    row.className = w.busy ? "worker-row busy" : "worker-row idle";

    const head = document.createElement("div");
    head.className = "worker-head";
    const id = document.createElement("span");
    id.className = "worker-id";
    id.textContent = `Worker #${(w.workerId ?? 0) + 1}`;
    head.appendChild(id);

    const status = document.createElement("span");
    status.className = "worker-status";
    if (w.busy) {
      // Normalise backslashes first — a Windows host's library-relative
      // paths can carry `\` separators (Gemini on #437).
      const name = w.sourceRel ? w.sourceRel.replace(/\\/g, "/").split("/").pop() : "(working)";
      status.textContent = name;
      status.title = w.sourceRel || "";
    } else {
      status.textContent = "Idle";
    }
    head.appendChild(status);

    if (w.busy && w.startedAtUnixMs) {
      anyBusy = true;
      const el = document.createElement("span");
      el.className = "worker-elapsed";
      el.dataset.started = String(w.startedAtUnixMs);
      el.textContent = elapsedStr(w.startedAtUnixMs);
      head.appendChild(el);
    }
    row.appendChild(head);

    if (w.busy) {
      const chain = document.createElement("div");
      chain.className = "worker-chain";
      chain.textContent = signalChain(w);
      row.appendChild(chain);
    }
    grid.appendChild(row);
  });
  if (anyBusy) startWorkerElapsedTicker();
  else stopWorkerElapsedTicker();
}

// signalChain renders an audiophile signal-chain string for a busy
// worker, e.g. "Upscale: 44.1 kHz/16-bit ➔ 176.4 kHz/24-bit · SoX
// very-high · linear phase · clip-guarded". Source bit depth is shown
// only when known (the bridge extracts it for FLAC/DSD; 0 = unknown is
// omitted). The "linear phase" + "clip-guarded" labels are truthful
// build-constants: every conversion pins `rate … -L` (linear phase) and
// `-G` (gain-guard) — see JobSpec.SoxArgs in internal/transcode. They're
// rendered as static labels rather than per-job fields because they
// don't vary; if the phase/guard ever becomes per-job, promote them to
// ActiveJob fields so the label can't drift from the actual command.
function signalChain(w) {
  // A DSD source is named by its DSD multiple (DSD64 / DSD128 …), not as a
  // 2822.4 kHz PCM rate — the nominal rate is the 1-bit stream's.
  const src = (w.sourceIsDSD ? fmtDSD(w.sourceSampleRate) : fmtRate(w.sourceSampleRate)) +
    (w.sourceBits && !w.sourceIsDSD ? `/${w.sourceBits}-bit` : "");
  const tgt = fmtRate(w.targetSampleRate) + (w.targetBits ? `/${w.targetBits}-bit` : "");
  // A DSD source names its decode in the label, because the two optimize
  // shapes are different work: a PCM optimize is a resample, a DSD one is
  // an ffmpeg decode plus decimation.
  const kindLabels = { optimize: "Optimize", pcm: "PCM render (DSD → PCM)" };
  let kind = kindLabels[w.kind] || "Upscale";
  if (w.kind === "optimize" && w.sourceIsDSD) {
    kind = "Optimize (DSD → PCM)";
  }
  const q = w.quality ? ` · SoX ${w.quality}` : "";
  // Gate the DSP labels on the same signal (a real sox conversion) that
  // gates the quality preset, so a placeholder/idle row stays terse.
  const dsp = w.quality ? " · linear phase · clip-guarded" : "";
  return `${kind}: ${src} ➔ ${tgt}${q}${dsp}`;
}

// fmtDSD names a nominal DSD rate by its multiple of 44.1 kHz ("DSD64"),
// or of 48 kHz for that family ("DSD64 (48k)"); an off-family rate falls
// back to the raw MHz figure so nothing is invented.
function fmtDSD(hz) {
  if (!hz) return "DSD";
  if (hz % 44100 === 0) return `DSD${hz / 44100}`;
  if (hz % 48000 === 0) return `DSD${hz / 48000} (48k)`;
  return `DSD ${(hz / 1e6).toFixed(3)} MHz`;
}

// batchTargetLabel renders a Jobs-page batch row's target: an upscale
// carries a literal rate; the per-track kinds carry TargetRate 0 (the
// documented "family-preserved" sentinel) and are named by kind instead.
// `kind` is empty on pre-v43 rows, whose optimize batches carry the
// (0, 16) sentinel — derived here so the old rows read right too.
function batchTargetLabel(r) {
  const kind = r.kind || (r.targetRate === 0 && r.targetBits === 16 ? "optimize" : "upscale");
  if (kind === "optimize") return "CarPlay-optimized · 16-bit · family rate";
  if (kind === "pcm") return "DSD → PCM · 24-bit · 4× family rate";
  return `${(r.targetRate / 1000).toFixed(1)} kHz · ${r.targetBits}-bit`;
}

function fmtRate(hz) {
  if (!hz) return "?";
  const k = hz / 1000;
  return (Number.isInteger(k) ? k : k.toFixed(1)) + " kHz";
}

function elapsedStr(startedMs) {
  const s = Math.max(0, Math.floor((Date.now() - startedMs) / 1000));
  const m = Math.floor(s / 60);
  const sec = s % 60;
  return m > 0 ? `${m}m ${sec}s` : `${sec}s`;
}

function startWorkerElapsedTicker() {
  if (workerElapsedTimer) return;
  workerElapsedTimer = setInterval(() => {
    const els = document.querySelectorAll(".worker-elapsed");
    if (els.length === 0) {
      stopWorkerElapsedTicker();
      return;
    }
    els.forEach((el) => {
      const s = el.dataset.started;
      if (s) el.textContent = elapsedStr(Number(s));
    });
  }, 1000);
}

function stopWorkerElapsedTicker() {
  if (workerElapsedTimer) {
    clearInterval(workerElapsedTimer);
    workerElapsedTimer = null;
  }
}

// applyAnalysisStats renders the Settings "Audio analysis" tile from an
// /api/analysis/stats payload (SSE `analysis` event). No-op off Settings.
function applyAnalysisStats(r) {
  if (!r) return;
  // Jobs-page bindings (SSE is fresher than the 10 s /api/jobs poll
  // for the pool + sweep lines). Guarded on the card's presence so
  // this stays a no-op on every other page.
  if (document.getElementById("job-analysis-card")) {
    const q = document.getElementById("job-analysis-queue");
    if (q) {
      // `pool` is present only while the analysis gate is open (the
      // handler's rule, the upscale tile's too), so the line reads "—"
      // beside an off or degraded badge rather than counters that read as
      // a feature on and idle.
      q.textContent = r.pool
        ? `${r.pool.queueLen} queued · ${r.pool.inflight} in flight · ${r.pool.done} done · ${r.pool.failed} failed (${r.pool.workers} worker${r.pool.workers === 1 ? "" : "s"})`
        : "—";
    }
    if (r.sweep) {
      setText("job-analysis-sweep", r.sweep.running
        ? "sweeping now"
        : r.sweep.lastFinishedAt ? `last swept ${agoOrDash(r.sweep.lastFinishedAt)}` : "not yet run");
      // Absent while the gate is closed, as on /api/jobs (renderJobCards).
      setText("job-analysis-next", formatInFuture(r.sweep.nextDueAt));
    }
  }
  const tile = document.getElementById("analysis-stats");
  if (!tile) return;
  // Hide the tile when the feature has never been used (no cached
  // waveforms AND currently off). A disabled feature with cached files
  // keeps the tile up so the operator sees historical state.
  const hasHistory = (r.cachedWaveforms ?? 0) > 0;
  if (!r.enabled && !hasHistory) {
    tile.hidden = true;
    return;
  }
  tile.hidden = false;
  setText("analysis-cached-count", r.cachedWaveforms ?? 0);
  setText("analysis-cached-bytes", formatBytes(r.cachedBytes ?? 0));
  setText("analysis-storage-path", r.storagePath ?? "—");
}

// BYTE_UNITS / formatBytes: binary units, and the ladder MUST reach PB.
//
// It stopped at GB until 2026-08-30, so a petabyte-class object-storage
// mount rendered as "1048576 GB free" in the sidebar of every page and
// twice more on Roots. The number was right; only the unit ran out.
//
// Binary (1024) rather than decimal is the deliberate half: these numbers
// sit beside disk free space, the bridge host is Linux, and `df -h` — the
// thing an operator compares against — is binary. It is also what every
// operator page has shown for its whole life, so the "209 GB on disk" in
// anyone's head keeps meaning what it meant.
//
// LOCKSTEP MIRROR of `bytes()` in static/player/format.js. The two files
// cannot share code — app.js is a deferred classic script and the player
// is ES modules — so TestByteFormattersAgree compares them. Change one,
// change the other.
const BYTE_UNITS = ["B", "KB", "MB", "GB", "TB", "PB"];

function formatBytes(n) {
  if (!Number.isFinite(n) || n <= 0) return "0 B";
  let v = n, u = 0;
  while (v >= 1024 && u < BYTE_UNITS.length - 1) { v /= 1024; u++; }
  if (u === 0) return v + " B";
  return v.toFixed(v >= 10 ? 0 : 1) + " " + BYTE_UNITS[u];
}

function showMsg(el, kind, text) {
  if (!el) return;
  el.textContent = text;
  el.className = "status " + kind;
  el.hidden = false;
}

// normaliseCustomEndpointsText canonicalises a textarea value so the
// "did the operator change anything?" diff doesn't trip on cosmetic
// whitespace. Mirrors the server-side splitter:
//   - Replace commas with newlines so a paste-friendly comma list and
//     a one-per-line list produce identical normal forms.
//   - Trim each line; drop blanks.
//
// **Order is preserved** (Qodo bot review on PR #93). The server's
// splitter and `advertise.Endpoints()` both keep input order, and the
// position of each ClassCustom entry affects iOS connection-attempt
// priority. Sorting in the diff would suppress the confirm dialog for
// a reorder-only edit, but the change WOULD be persisted and shift
// which custom URL iOS tries first — confusing for the operator.
// Reorder-only edits now correctly fire the dialog so the operator
// can confirm or cancel before saving.
function normaliseCustomEndpointsText(s) {
  return String(s)
    .replace(/,/g, "\n")
    .split("\n")
    .map((l) => l.trim())
    .filter((l) => l !== "")
    .join("\n");
}

// --- live updates over SSE ---
//
// Replaces the previous per-page setInterval polling against
// /api/stats (3 s), /api/endpoints (30 s), /api/pairing (3 s),
// /api/updates (3 s, inside the stats tick), and /api/tailscale/status
// (30 s). The bridge multiplexes named events at three cadences over
// a single connection (see internal/admin/handlers_events.go), and
// diff-suppresses unchanged frames so an idle bridge produces zero
// wire traffic between heartbeats.
//
// Each apply* / render* handler is page-aware: it self-guards on the
// presence of its target DOM elements, so this single EventSource
// works on every admin page (Dashboard / Devices / Settings /
// Library) without per-page wiring. EventSource auto-reconnects on
// transport error; the connection-status badge surfaces "reconnecting"
// to the operator until onopen fires again.

function applyConnState(state) {
  // States: "connected" (steady, subtly green or hidden),
  // "reconnecting" (amber pill — EventSource is between attempts),
  // "disconnected" (red pill — used only for terminal close, which
  // EventSource doesn't reach on its own; reserved for future use).
  //
  // Every .conn-badge, not #conn-status alone: the foot's badge sits in the
  // phone drawer (display: none until the menu opens), so the top bar
  // carries a second, dot-only copy inside .brand. One state source, both
  // updated — a viewport shows exactly one of them.
  const text =
    state === "connected" ? "Live" :
    state === "reconnecting" ? "Reconnecting…" :
    "Disconnected";
  document.querySelectorAll(".conn-badge").forEach((el) => {
    el.dataset.state = state;
    el.textContent = text;
  });
}

// Active EventSource. Tracked at module scope so the
// visibility-change handler can close + replace it on a long sleep
// resume (laptop closed for hours; the in-flight ES may have silently
// failed to reconnect post-wake).
let activeEventSource = null;
// Last time we saw evidence the SSE stream was alive — bumped on
// `onopen`, on every successful event, AND on visibilitychange to
// `visible`. Used by the visibility-restore handler to decide whether
// the user has been away long enough to warrant a force-cycle
// (CodeRabbit on PR #161 caught that the prior `lastEventSourceConnectAt`
// was stream-creation time, NOT user-last-seen time, so a long-running
// stream + short tab switch would falsely trigger reconnect).
let lastEventSourceSeenAt = 0;
const SSE_RECONNECT_IDLE_THRESHOLD_MS = 60 * 1000;

// The serial of the stream's connections, for the player bar (B634). Every
// open is a connection of its own, a native reconnection of one EventSource
// included, and a connection's first player frame is the only one the bar
// takes a new epoch from; a frame of a connection it has left is dropped.
// handlePlayerStream hands the bar each open and each error with its serial,
// and each player frame with the serial it arrived on, and drops whatever a
// retired EventSource still dispatches (recycleEventStream replaces it).
let playerStreamSerial = 0;

function playerStreamEvent(es, kind) {
  if (es !== activeEventSource) return;
  if (kind === "open") {
    playerStreamSerial += 1;
    es.bridgeSerial = playerStreamSerial;
  }
  window.dispatchEvent(new CustomEvent("bridge:player-stream", {
    detail: { kind, serial: es.bridgeSerial || 0 },
  }));
}

function playerFrame(es, data) {
  if (es !== activeEventSource) return;
  window.dispatchEvent(new CustomEvent("bridge:player", {
    detail: { data, serial: es.bridgeSerial || 0 },
  }));
}

function startEventStream() {
  // A source replaced (recycleEventStream, a long sleep's restore) ends its
  // connection: the bar hears it as an error of that connection, so it
  // holds what another epoch says until the new connection's first frame.
  if (activeEventSource) playerStreamEvent(activeEventSource, "error");
  // EventSource is a built-in browser API; no polyfill needed for
  // any iOS / desktop browser the admin console targets.
  const es = new EventSource("/api/events");
  activeEventSource = es;
  lastEventSourceSeenAt = Date.now();

  // Wrap each handler so we can refresh `lastEventSourceSeenAt` on
  // every successful frame — that way a long-running stream that's
  // continuously delivering events keeps its "seen" timestamp fresh
  // and the visibility-restore handler doesn't mis-classify it as
  // idle when the user briefly switches tabs.
  const seen = (fn) => (e) => { lastEventSourceSeenAt = Date.now(); fn(e); };
  es.addEventListener("stats",       seen((e) => safeApply("stats",       e.data, applyStats)));
  es.addEventListener("composition", seen((e) => safeApply("composition", e.data, applyComposition)));
  es.addEventListener("sources",     seen((e) => safeApply("sources",     e.data, applySources)));
  es.addEventListener("upnpwalk",    seen((e) => safeApply("upnpwalk",    e.data, applyUpnpWalk)));
  es.addEventListener("enrichment",  seen((e) => safeApply("enrichment",  e.data, applyEnrichment)));
  es.addEventListener("endpoints",   seen((e) => safeApply("endpoints",   e.data, applyEndpoints)));
  es.addEventListener("pairing",     seen((e) => safeApply("pairing",     e.data, applyPairing)));
  es.addEventListener("updates",     seen((e) => safeApply("updates",     e.data, renderUpdateTile)));
  es.addEventListener("tailscale",   seen((e) => safeApply("tailscale",   e.data, renderTailscaleTile)));
  es.addEventListener("upscale",     seen((e) => safeApply("upscale",     e.data, applyUpscale)));
  es.addEventListener("analysis",    seen((e) => safeApply("analysis",    e.data, applyAnalysisStats)));
  // The bridge's own player's state (B634): handed to the bar, which orders
  // it by its epoch and revision, as a bridge:player window event.
  es.addEventListener("player",      seen((e) => playerFrame(es, e.data)));

  es.onopen = () => {
    lastEventSourceSeenAt = Date.now();
    applyConnState("connected");
    playerStreamEvent(es, "open");
  };
  // EventSource fires onerror on every transport hiccup AND between
  // reconnect attempts. Transient network blips → readyState === 0
  // (CONNECTING) and the browser will retry on its own backoff.
  // Terminal failures → readyState === 2 (CLOSED), at which point
  // we surface "disconnected" instead of "reconnecting".
  es.onerror = () => {
    applyConnState(es.readyState === EventSource.CLOSED ? "disconnected" : "reconnecting");
    playerStreamEvent(es, "error");
  };
}

// SSE reconnection resilience for the global pairing badge — the
// badge is only useful if SSE keeps delivering events through laptop
// sleep / wake cycles. The browser's auto-reconnect handles the
// common case, but a long sleep (laptop closed for hours) can leave
// the in-flight EventSource silently failed post-wake. When the tab
// becomes visible again after >60 s away, force-close + re-arm the
// EventSource and immediately fetch /api/pairing once to backfill any
// pairing requests that arrived during the sleep gap.
function handleVisibilityRestore() {
  if (document.visibilityState !== "visible") return;
  const idleMs = Date.now() - lastEventSourceSeenAt;
  // Refresh `seen` on visibility change either way, so a brief
  // tab-out followed by a longer tab-out doesn't accumulate idle time
  // across the gap. Only the gap between successive `visible` states
  // counts.
  lastEventSourceSeenAt = Date.now();
  if (idleMs < SSE_RECONNECT_IDLE_THRESHOLD_MS) return;
  // Force-cycle the connection — auto-reconnect doesn't always cover
  // post-sleep recovery cleanly.
  if (activeEventSource) {
    try { activeEventSource.close(); } catch { /* ignore */ }
  }
  startEventStream();
  // Belt-and-braces: backfill the pairing snapshot directly so the
  // global badge updates immediately even if the first SSE frame
  // takes a moment to arrive.
  (async () => {
    try {
      applyPairing(await API.get("/api/pairing"));
    } catch {
      // Transient — the next SSE frame will catch up.
    }
  })();
}

function safeApply(name, raw, fn) {
  try {
    fn(JSON.parse(raw));
  } catch (err) {
    // Bad JSON is an admin-side bug, not an operator-actionable
    // condition. Log to the console rather than alert() — the SSE
    // stream may deliver dozens of events per minute under load and
    // any popup loop would be hostile.
    console.error(`SSE ${name}: parse/apply failed`, err);
  }
}

// =============================================================
// Jobs page — background-activity cards + upscale batch history
// =============================================================

// makeVisibilityChain builds a setTimeout chain (not setInterval, so a
// slow response can't stack overlapping requests — CodeRabbit on PR
// #205) that PAUSES while the tab is hidden: admin tabs live for days
// in the background, and unconditional polling would be pure server
// load for data nobody is looking at. When the chain pauses (tick
// fires while hidden) it stops re-arming; resume() re-enters it — the
// caller wires that to visibilitychange. The page-root guard stops a
// stale chain from a previous page's DOM surviving into a future SPA-
// style navigation.
function makeVisibilityChain(fn, ms) {
  let timer = null;
  let ranOnce = false;
  let inFlight = false;
  const tick = async () => {
    timer = null;
    if (!document.getElementById("jobs-page-root")) return;
    // First paint always runs — a page opened in a background tab
    // still gets content for when it's foregrounded. Only the
    // RECURRING polls pause while hidden; resume() re-arms them.
    if (document.hidden && ranOnce) return;
    ranOnce = true;
    // Re-entry guard: while fn() is awaited, timer is null — a
    // visibilitychange in that window would otherwise let resume()
    // start a SECOND concurrent chain that never converges (Gemini
    // HIGH on PR #621).
    if (inFlight) return;
    inFlight = true;
    try { await fn(); } catch { /* fn owns its error surface */ }
    finally { inFlight = false; }
    timer = setTimeout(tick, ms);
  };
  return {
    start() { if (timer === null && !inFlight) tick(); },
    resume() { if (timer === null && !inFlight && !document.hidden) tick(); },
  };
}

function initJobs() {
  if (!document.getElementById("jobs-page-root")) return;
  mountJobTrays();

  // Two chains: the 5 s upscale-batch table (fast — live counters
  // during a batch) and the 10 s /api/jobs snapshot (slow-moving
  // per-job state). Both pause in background tabs.
  const batches = makeVisibilityChain(jobsRefresh, 5000);
  const snapshot = makeVisibilityChain(jobsSnapshotRefresh, 10000);
  // The unreadable list rides the SLOW chain: it changes only when a decode
  // fails, which happens at sweep cadence at most.
  const unreadable = makeVisibilityChain(unreadableRefresh, 10000);
  batches.start();
  snapshot.start();
  unreadable.start();
  document.addEventListener("visibilitychange", () => {
    batches.resume();
    snapshot.resume();
    unreadable.resume();
  }, { signal: pageSignal() });

  wireJobButton("jobs-scan-now", () => API.post("/api/scan"), "Scan started");
  wireJobButton("jobs-analyze-now", () => API.post("/api/analysis/sweep"), "Sweep queued");
  wireJobButton("jobs-fp-now", () => API.post("/api/fingerprint/sweep"), "Sweep queued");
  wireJobButton("jobs-dupes-restamp", () => API.post("/api/duplicates/sweep"), "Re-evaluate queued");
  wireJobButton("jobs-ao-now", () => API.post("/api/upscale/auto-optimize/sweep"), "Sweep queued");
  // Refresh straight after: the clear empties the list, and leaving the rows
  // on screen for up to 10 s would read as "the button did nothing".
  wireJobButton("jobs-unreadable-retry", async () => {
    const r = await API.post("/api/analysis/unreadable/retry");
    await unreadableRefresh();
    return r;
  }, "Cleared — will retry");

  // Fingerprint Enable: a settings PATCH rather than a job trigger, so it
  // gets its own handler instead of wireJobButton (enableFingerprint), and
  // it waits for the settings snapshot that says whether the control plane
  // owns the switch (syncFingerprintEnable). The trays' mount already
  // started that request, and it is shared.
  document.getElementById("jobs-fp-enable")?.addEventListener("click", (e) => enableFingerprint(e.currentTarget));
  void traySettingsSnapshot().then(syncFingerprintEnable).catch(() => {
    // Silent: the button simply stays hidden, and the card's gear shows the
    // error where the reader opens it.
  });
  wireJobButton("jobs-backup-now", () => API.post("/api/backups"), "Snapshot written");
  wireJobButton("jobs-mix-regen", async () => {
    // Synchronous server-side regeneration — can take a while on a
    // big library, hence the disabled+spinner treatment from
    // wireJobButton's in-flight state.
    const r = await API.post("/api/smart-playlists/regenerate");
    return `${r.families ?? 0} families`;
  }, null);
  wireJobButton("jobs-upd-check", async () => {
    const r = await API.post("/api/updates/check");
    setText("job-upd-status", updateStatusLine(r));
    return "Checked";
  }, null);

  // "Retry missing" on the enrichment card — same endpoint + repaint
  // contract as the dashboard's button (initDashboard wires that one;
  // this page wires its own copy).
  const retry = document.getElementById("enrich-retry");
  if (retry) {
    retry.addEventListener("click", async () => {
      setDisabled(retry, true);
      try {
        const r = await API.post("/api/enrichment/retry");
        if (r?.enrichment) applyEnrichment(r.enrichment);
        retry.textContent = retryAnswerText(r);
      } catch (err) {
        // The refusal's code, never its prose: the 429's message says "wait
        // a minute" and names no code.
        if (err.code === "enrichment-off") retry.textContent = "Enrichment is off";
        else retry.textContent = err.code === "rate_limited" ? "Try again in a minute" : "Retry failed";
      }
      setTimeout(() => { retry.textContent = "Retry missing"; setDisabled(retry, false); }, 4000);
    });
  }
}


// carPlayBlurb words the CarPlay pre-generation tray's blurb for the switches
// the reader can see. The three that have to be on are PCM upscaling (the
// pool), CarPlay-optimized variants (the kind) and the sweep itself; the
// DSD → PCM row beside them is not one of the three. Where the control plane
// owns some, the tray hides those rows, and the sentence says how many are set
// for the bridge rather than counting switches that are not on the screen.
function carPlayBlurb(shown) {
  const hidden = ["upscaleEnabled", "optimizeEnabled", "autoOptimizeEnabled"]
    .filter((field) => !shown.has(field)).length;
  const base = "Builds the optimized copies ahead of time instead of waiting for a " +
    "device to ask for one. All three switches have to be on for anything to run";
  if (hidden === 0) return `${base}.`;
  if (hidden === 3) return `${base}; all three are set for this bridge.`;
  return `${base}; the ${hidden === 1 ? "one not shown here is" : "two not shown here are"} set for this bridge.`;
}

// mountJobTrays hangs a feature tray off every job card that HAS a
// switch. The Jobs page shows what each job is doing; before this, the
// switch that governs it lived one page away, so "is analysis on?" was
// answered here and "turn it on" was answered in Settings.
//
// The restart badges mirror the Settings page field-for-field on
// purpose. They are a PREDICTION — the authoritative answer is the
// restartRequired flag on the PATCH response, which the tray reports
// after the save either way — so a badge that disagreed with Settings
// would be two different predictions for one field. autoOptimizeEnabled
// carries none, exactly as it carries none there: it hot-applies
// whenever a sweeper is wired.
function mountJobTrays() {
  const head = (id) => document.querySelector(`#${id} .panel-head`);

  attachFeatureTray(head("job-scan-card"), {
    title: "Library scanner",
    blurb: "The periodic full walk is always on. These change how often it " +
      "runs and whether newly-dropped files are picked up before the next one.",
    rows: [
      {
        field: "scanIntervalSec", type: "number", min: 60,
        label: "Full scan every", unit: "seconds",
        hint: "Defaults to 21600 (6 h). Raise it for a mechanical NAS you want " +
          "to let spin down; the on-demand trigger above still works either way.",
      },
      {
        field: "libraryWatchEnabled", type: "switch", restart: true,
        label: "Watch folders for changes",
        hint: "Files appear within seconds instead of at the next scan. Best on " +
          "local disks — a NAS on a flaky network can thrash incremental scans.",
      },
    ],
    link: { href: "/settings?tab=general", text: "Library settings →" },
  });

  attachFeatureTray(head("enrichment-panel"), {
    title: "Enrichment",
    blurb: "Covers, artist and release IDs are looked up while enrichment is on. " +
      "Atlas adds the rich tier — biographies and release descriptions — from your own mirror.",
    rows: [
      {
        field: "enrichEnabled", type: "switch",
        label: "Look up covers, artist and release IDs",
        hint: "Off, nothing goes to MusicBrainz, the Cover Art Archive, Deezer or a " +
          "mirror, and fingerprinting stops; what was fetched stays and is served.",
      },
      {
        field: "enrichDeezerEnabled", type: "switch",
        label: "Artist photos from Deezer",
        hint: "Off, the photo of an artist enriched meanwhile is fetched once this " +
          "is on again; Retry missing asks Deezer again for the rest.",
      },
      {
        field: "atlasEnabled", type: "switch", restart: true,
        label: "Atlas biographies and descriptions",
        hint: "Needs a reachable Atlas mirror; set its URL under enrichment settings.",
      },
    ],
    link: { href: "/settings?tab=enrichment", text: "Enrichment settings →" },
  });

  attachFeatureTray(head("job-analysis-card"), {
    title: "Audio analysis",
    blurb: "Decodes each track once through sox to pre-compute a waveform, " +
      "loudness, key and tempo.",
    rows: [
      {
        field: "analysisEnabled", type: "switch", label: "Analyse the library",
        hint: "Sidecars survive a toggle, so turning this off and on again " +
          "costs nothing already computed.",
      },
    ],
    link: { href: "/settings?tab=audio", text: "Audio settings →" },
  });

  attachFeatureTray(head("job-fp-card"), {
    title: "Acoustic fingerprinting",
    blurb: "Identifies tracks whose tags no text match can fix, by fingerprinting " +
      "the audio itself and asking AcoustID.",
    rows: [
      {
        field: "fingerprintEnabled", type: "switch", label: "Fingerprint unmatched tracks",
        hint: "Needs enrichment on, fpcalc on the bridge host and a free AcoustID " +
          "application key; without one of them the card says which, and it starts " +
          "once all are there, with no restart. From 1 January 2027 AcoustID wants your free user key too.",
      },
    ],
    link: { href: "/settings?tab=enrichment", text: "Fingerprint settings →" },
  });

  attachFeatureTray(head("job-ao-card"), {
    title: "CarPlay pre-generation",
    blurb: carPlayBlurb,
    rows: [
      { field: "upscaleEnabled", type: "switch", label: "PCM upscaling" },
      { field: "optimizeEnabled", type: "switch", label: "CarPlay-optimized variants" },
      {
        field: "autoOptimizeEnabled", type: "switch",
        label: "Pre-generate them",
        hint: "Applies immediately. Spends disk and CPU on tracks nobody has " +
          "asked for yet, newest first, and stops before the variants volume fills.",
      },
      {
        field: "dsdRenderEnabled", type: "switch",
        label: "DSD → PCM renditions",
        hint: "Lets the sweep render DSD tracks to a compact PCM copy too (and the app " +
          "request a faithful one). Applies immediately; needs ffmpeg with the DSD " +
          "decoders on this host.",
      },
    ],
    link: { href: "/settings?tab=audio", text: "Audio settings →" },
  });

  attachFeatureTray(head("job-dupes-card"), {
    title: "Duplicate serving",
    blurb: "Which copy of a duplicated recording the bridge serves. Nothing is " +
      "ever deleted or moved — this changes what is offered, not what is stored.",
    rows: [
      {
        field: "duplicatesFilter", type: "select",
        label: "Policy",
        options: [
          ["highest-quality", "Highest quality"],
          ["same-format", "Same format only"],
          ["off", "Off — serve everything"],
        ],
        hint: "Applies immediately: saving re-runs the stamping pass. " +
          "The full explanation of each policy is on the Duplicates page.",
      },
    ],
    link: { href: "/library/duplicates", text: "Duplicates →" },
  });

  attachFeatureTray(head("job-mix-card"), {
    title: "Smart mixes",
    blurb: "Auto-generated playlists built from listening history, rebuilt daily.",
    rows: [
      {
        field: "smartPlaylistsEnabled", type: "switch", label: "Generate smart mixes",
      },
      {
        field: "analysisEnabled", type: "switch", label: "Audio analysis",
        hint: "Only the harmonic Auto Mix needs it; the history-based families " +
          "generate without it.",
      },
    ],
    link: { href: "/mixes", text: "Smart mixes →" },
  });

  attachFeatureTray(head("job-backup-card"), {
    title: "Backups",
    blurb: "Periodic snapshots of the manifest database, token store and certificates.",
    rows: [
      {
        field: "backupIntervalHours", type: "number", min: 0,
        label: "Snapshot every", unit: "hours",
        hint: "0 turns the periodic snapshot off; the button above still writes one.",
      },
      {
        field: "backupKeep", type: "number",
        label: "Keep", unit: "snapshots",
        hint: "0 is the default, 7; a negative number keeps every snapshot.",
      },
    ],
    link: { href: "/settings?tab=backups", text: "Backup settings →" },
  });

  attachFeatureTray(head("job-upd-card"), {
    title: "Update checks",
    blurb: "Whether and how often the bridge asks GitHub for a newer release, and " +
      "whether it installs one on its own.",
    rows: [
      {
        // update.checkEnabled (backlog B761): live, and the card draws from
        // it, so a save redraws it (onSaved below).
        field: "updateCheckEnabled", type: "switch", label: "Check for updates",
        // The rollbacks' claim carries its caveat (B761's round 3): a release
        // from before the switch refuses the key an off writes.
        hint: "Off, the bridge asks GitHub nothing and installs nothing new; Roll " +
          "back, a start's rollback and an install past its decision to swap still " +
          "work. Applies at once. A release from before this switch does not start " +
          "with the key this off writes: where the bridge may go back to one, keep " +
          "the checks off by BRIDGE_UPDATE_CHECK_ENABLED=false in the service's " +
          "environment instead, with update.checkEnabled out of bridge.yaml, and " +
          "restart the service (that release ignores the variable).",
      },
      {
        field: "updateCheckIntervalHours", type: "number", min: 1,
        label: "Check every", unit: "hours", placeholder: "6 (default)",
        // 0 IS the unset sentinel for this field (cmd/bridge only
        // overrides the updater's own 6 h when the config value is > 0),
        // so clearing the box has to mean the default, as the hint
        // promises, rather than "Enter a whole number." (PR #763.)
        emptyValue: 0,
        hint: "Clear it to go back to the bridge's default of 6 hours.",
      },
      {
        field: "updateAutoInstall", type: "switch", label: "Install updates automatically",
        hint: "Verifies the signature, swaps the binary and restarts. Quiet hours " +
          "are set under update settings.",
      },
    ],
    link: { href: "/settings?tab=updates", text: "Update settings →" },
    onSaved: (field) => {
      if (field === "updateCheckEnabled") void jobsSnapshotRefresh().catch(() => {});
    },
  });
}

// syncFingerprintEnable shows the fingerprint card's Enable button while the
// switch is off AND the control plane leaves it to this console.
//
// The button PATCHes fingerprintEnabled, which the PATCH refuses whole on a
// bridge that lists it in deployment.managedSettings: until 2026-09-29 the
// button was offered there and answered "Enable failed — retry" (backlog
// B68), the trays' defect (B35) on a control beside them. Hidden, not
// greyed, as the trays hide a managed row. It stays hidden until a snapshot
// has named the managed set (trayManagedKnown), so a managed bridge never
// flashes it, and initJobs calls this again the moment one lands. The card's
// own state is on the button (data-switch-on), written by renderJobCards.
function syncFingerprintEnable() {
  const btn = document.getElementById("jobs-fp-enable");
  if (!btn?.dataset.switchOn) return;
  btn.hidden = btn.dataset.switchOn === "1" || !trayManagedKnown() || trayFieldManaged("fingerprintEnabled");
}

// enableFingerprint is the Enable button's click: a settings PATCH rather
// than a job trigger, so it is not wireJobButton's. The switch applies live,
// so the card is redrawn as soon as the save lands: it reads "active", or
// "degraded" with what is missing (fpcalc, the AcoustID key) in its note,
// and the button goes. It sends nothing for a managed field, as a tray's
// save does (saveTrayField): the button is hidden there, so only a click
// dispatched from script gets here.
async function enableFingerprint(btn) {
  if (trayFieldManaged("fingerprintEnabled")) return;
  setDisabled(btn, true);
  try {
    await API.patch("/api/settings", { fingerprintEnabled: true });
  } catch (err) {
    setDisabled(btn, false);
    btn.textContent = "Enable failed — retry";
    return;
  }
  setDisabled(btn, false);
  btn.textContent = "Enable";
  // The card's own gear offers the same switch: show it saved there too,
  // as a tray's own save does for every tray on the page.
  if (traySettings) traySettings.fingerprintEnabled = true;
  for (const t of mountedTrays) syncTray(t);
  // A failed refresh is the 10 s poll's to repeat: the save has landed.
  await jobsSnapshotRefresh().catch(() => {});
}

// wireJobButton — shared trigger-button UX: disable while in flight,
// flash the outcome (the action's own return string, or `okText`),
// restore after 4 s. All POSTs route through API.post so the CSRF
// content-type discipline holds.
function wireJobButton(id, action, okText) {
  const btn = document.getElementById(id);
  if (!btn) return;
  const original = btn.textContent;
  btn.addEventListener("click", async () => {
    setDisabled(btn, true);
    btn.textContent = "Working…";
    try {
      const out = await action();
      btn.textContent = typeof out === "string" && out ? out : (okText || "Done");
    } catch (err) {
      btn.textContent = "Failed";
      console.warn(`${id}:`, err.message);
    }
    setTimeout(() => { btn.textContent = original; setDisabled(btn, false); }, 4000);
  });
}

// --- /api/jobs snapshot → cards ---

async function jobsSnapshotRefresh() {
  const data = await API.get("/api/jobs");
  renderJobCards(data);
}

// zeroTimeISO — Go's zero time.Time marshals as "0001-01-01T…"; every
// jobs DTO uses *time.Time+omitempty so it shouldn't reach the wire,
// but a future bare-time.Time field would (the PR #68 lesson) — treat
// it as absent rather than rendering a nonsense value.
function isAbsentTime(iso) {
  return !iso || String(iso).startsWith("0001-01-01");
}

// formatInFuture — "in 42m" / "in 3h" for next-due timestamps. The
// server ships absolute times only (no ticking countdowns on the wire,
// the PR #107 diff lesson); the browser derives the countdown.
function formatInFuture(iso) {
  if (isAbsentTime(iso)) return "—";
  const sec = Math.floor((new Date(iso).getTime() - Date.now()) / 1000);
  if (sec <= 0) return "due now";
  if (sec < 60) return `in ${sec}s`;
  if (sec < 3600) return `in ${Math.floor(sec / 60)}m`;
  if (sec < 86400) return `in ${Math.floor(sec / 3600)}h`;
  return `in ${Math.floor(sec / 86400)}d`;
}

function agoOrDash(iso) {
  return isAbsentTime(iso) ? "—" : formatTimeAgo(new Date(iso));
}

// formatAutoOptimizeRemaining renders the outstanding backlog. Absent /
// disabled reads as unknown rather than "all caught up" — a turned-off
// sweeper has no opinion about the backlog, and claiming zero would be a
// lie the operator can act on.
function formatAutoOptimizeRemaining(last) {
  if (!last || last.disabled) return "—";
  if (last.remaining > 0) return `${last.remaining} tracks want a variant`;
  return "all caught up";
}

// formatAutoOptimizeResult renders one auto-optimize sweep's outcome.
//
// The two "stopped early" reasons are what an operator actually needs:
// without them a sweep that enqueued nothing because the volume is nearly
// full is indistinguishable from one that had nothing left to do.
function formatAutoOptimizeResult(last) {
  if (!last) return "—";
  if (last.disabled) return "turned off";
  const parts = [`${last.enqueued} queued`];
  if (last.regenerated) parts.push(`${last.regenerated} refreshed (source changed)`);
  if (last.alreadyInflight) parts.push(`${last.alreadyInflight} already building`);
  // "unresolvable", the sweeper's own word: these are tracks whose
  // eligibility could not be decided — a path that no longer resolves, a
  // format the classifier could not read. NOT the decoder's
  // "unreadable", which is the analysis strike population one card over,
  // counted from a different predicate and listed on the Jobs page.
  if (last.unresolvable) parts.push(`${last.unresolvable} unresolvable`);
  // Files that changed after the scan that recorded them: rendering one
  // now would record a version that is already gone, so the sweep waits
  // for the next scan to read it.
  if (last.changedSinceScan) parts.push(`${last.changedSinceScan} waiting for a scan (changed on disk)`);
  let text = parts.join(" · ");
  if (last.diskFloorReached) {
    text += ` — paused, ${formatBytes(last.freeBytes)} free is at the ${formatBytes(last.minFreeBytes)} floor`;
  } else if (last.queueSaturated) {
    text += " — queue full, rest deferred";
  }
  return text;
}

// formatFingerprintResult renders one fingerprint sweep's outcome.
//
// A sweep a refused key ended says that instead of its counts, which would
// read as songs nobody recognised, and which of the two keys to add or check.
// A reason this page does not know is said as a wrong application key.
function formatFingerprintResult(last) {
  if (!last) return "—";
  if (last.keyRefused === "user_key_required") {
    return "AcoustID now asks for a user key, so this sweep stopped early. Add yours in Settings.";
  }
  if (last.keyRefused === "user_key_invalid") {
    return "AcoustID refused the user key, so this sweep stopped early. Check the AcoustID user key in Settings.";
  }
  if (last.keyRefused) {
    return "AcoustID refused the application key, so this sweep stopped early. " +
      "Check the AcoustID application key in Settings.";
  }
  return `${last.candidates} examined · ${last.resolved} identified · ${last.requeued} re-queued`;
}

function setBadge(id, cls, text) {
  const el = document.getElementById(id);
  if (!el) return;
  el.className = "badge " + cls;
  el.textContent = text;
}

// Bounded degraded-reason keys → operator copy (server sends keys, not
// prose — same discipline as the enricher's skip reasons).
const JOB_DEGRADED_LABELS = {
  // The server sends this key whenever its sox gate says no, and that
  // gate (soxUsable) also refuses a sox built without FLAC.
  sox_missing: "sox is not installed on the bridge host, or has no FLAC support",
  fpcalc_missing: "fpcalc is not installed on the bridge host",
  no_api_key: "no AcoustID API key configured (ACOUSTID_API_KEY)",
  // fingerprintGates sends this while enrich.enabled is off (backlog B617):
  // a fingerprint's answer feeds the enricher alone.
  enrichment_off: "enrichment is switched off (Settings → Enrichment), and fingerprints only feed it",
};

// jobDegradedLabel words a card's degraded key, the key itself when the
// table has no words for it.
function jobDegradedLabel(key) {
  return JOB_DEGRADED_LABELS[key] || key || "a prerequisite is missing";
}

// showJobDegraded says why a card whose switch is on does no work, in the
// card's degraded note, or hides the note when `why` is "". `trigger`
// names the card's own sweep button.
//
// An element of its own, never the description's text. Every gate these
// cards report is live (the flag AND the tool, or the key, probed on a 30 s
// cache), so a card that goes degraded comes back by itself once the tool is
// installed, and its description has to come back with it. The analysis and
// fingerprint cards wrote the reason OVER the description until 2026-09-28,
// with "Restart after fixing.", false since #781 made the gates live, and
// the reason then stayed beside an "active" badge until a reload.
function showJobDegraded(id, why, trigger) {
  const note = document.getElementById(id);
  if (!note) return;
  note.hidden = !why;
  note.textContent = why
    ? `Enabled but inactive: ${why}. No restart is needed once it is fixed: ` +
      `the card turns on within a minute, and the next sweep (or ${trigger}) takes up the work.`
    : "";
}

function renderJobCards(j) {
  if (!j || !document.getElementById("jobs-page-root")) return;

  // Scanner (live status + last-scan ride the SSE stats frame via the
  // shared scan-status / last-full-scan ids).
  setText("job-scan-next", formatInFuture(j.scanner?.nextScanDue));
  setText("job-scan-cadence", j.scanner?.intervalSec ? `every ${formatDuration(j.scanner.intervalSec)}` : "—");
  setText("job-scan-watcher", j.scanner?.watcherEnabled
    ? "on — new files indexed within seconds"
    : "off — changes land on the next periodic scan");

  // Enrichment: its switch, enrich.enabled (backlog B617), and the harvest;
  // the counts ride the SSE enrichment frame.
  if (j.enrichment?.off) setBadge("job-enrich-state", "idle", "off");
  else setBadge("job-enrich-state", "running", "on");
  setText("job-harvest-state", j.enrichment?.harvestActive
    ? "active — bios, descriptions & premium covers"
    : "off");

  // Audio analysis.
  const an = j.analysis || {};
  const analyzeBtn = document.getElementById("jobs-analyze-now");
  if (an.active) {
    setBadge("job-analysis-state", "running", "active");
  } else if (an.enabled) {
    setBadge("job-analysis-state", "warn", "degraded");
  } else {
    setBadge("job-analysis-state", "idle", "off");
  }
  if (analyzeBtn) analyzeBtn.hidden = !an.active;
  showJobDegraded("job-analysis-degraded",
    an.enabled && !an.active ? jobDegradedLabel(an.degradedReason) : "", "Analyze now");
  renderAnalysisCoverage(an.coverage);
  const sweep = an.sweep;
  if (sweep) {
    setText("job-analysis-sweep", sweep.running
      ? "sweeping now"
      : sweep.lastFinishedAt ? `last swept ${agoOrDash(sweep.lastFinishedAt)}` : "not yet run");
    // The server sends a next sweep only while the card's gate is open
    // (nextSweepWhileOpen), for this card and the fingerprint, CarPlay and
    // smart mixes cards: a pass the gate refuses does nothing, so this line
    // reads "—" beside an off or degraded badge. It read "in 5h" there
    // until 2026-09-29 (backlog B156).
    setText("job-analysis-next", formatInFuture(sweep.nextDueAt));
    setText("job-analysis-lastrun", describeAnalysisSweep(sweep.last));
  }

  // Fingerprint.
  const fp = j.fingerprint;
  const fpBtn = document.getElementById("jobs-fp-now");
  if (fp) {
    if (fp.active) setBadge("job-fp-state", "running", "active");
    else if (fp.enabled) setBadge("job-fp-state", "warn", "degraded");
    else setBadge("job-fp-state", "idle", "off");
    if (fpBtn) fpBtn.hidden = !fp.active;
    // The Enable button shows while the switch is off. The switch is live
    // (fingerprintEnabled answers `live`, and /api/jobs reads it per
    // request), so the refresh after a click hides it; it latched
    // "Enabled — restart to apply" until 2026-09-28, written when this card
    // reported the switch as it was at startup. Where the control plane owns
    // the switch it is never shown (syncFingerprintEnable).
    const fpEnable = document.getElementById("jobs-fp-enable");
    if (fpEnable) {
      fpEnable.dataset.switchOn = fp.enabled ? "1" : "0";
      syncFingerprintEnable();
    }
    // The description beneath keeps its "Fingerprint settings" link, which
    // is where a missing key is fixed.
    showJobDegraded("job-fp-degraded",
      fp.enabled && !fp.active ? jobDegradedLabel(fp.degradedReason) : "", "Sweep now");
    setText("job-fp-last", fp.running ? "sweeping now" : agoOrDash(fp.lastFinishedAt));
    setText("job-fp-next", formatInFuture(fp.nextDueAt));
    setText("job-fp-counts", formatFingerprintResult(fp.last));
  }

  // CarPlay pre-generation (auto-optimize). The whole card stays hidden
  // when the field is absent, which only a Server with no card closure
  // sends (a test harness): serve wires it on every bridge, the sweeper
  // running whatever the switches say, and the card then says why nothing
  // runs.
  const ao = j.autoOptimize;
  const aoCard = document.getElementById("job-ao-card");
  if (aoCard) aoCard.hidden = !ao;
  if (ao) {
    // `enabled` is the operator's switches, `active` the sweeper's gate
    // (the switches AND a usable sox). Switched on and not active is the
    // missing tool, and it is said, not rendered as "off": every sweep
    // the gate refuses records `disabled`, which formatAutoOptimizeResult
    // alone would call "turned off" beside a switch that is on.
    const aoDegraded = ao.enabled && !ao.active ? jobDegradedLabel(ao.degradedReason) : "";
    if (ao.active) setBadge("job-ao-state", "running", "on");
    else if (aoDegraded) setBadge("job-ao-state", "warn", "degraded");
    else setBadge("job-ao-state", "idle", "off");
    const aoBtn = document.getElementById("jobs-ao-now");
    if (aoBtn) aoBtn.hidden = !ao.active;
    showJobDegraded("job-ao-degraded", aoDegraded, "Sweep now");
    const last = ao.last;
    setText("job-ao-remaining", formatAutoOptimizeRemaining(last));
    setText("job-ao-last", ao.running ? "sweeping now" : agoOrDash(ao.lastFinishedAt));
    setText("job-ao-next", formatInFuture(ao.nextDueAt));
    // "not run" rather than the sweep's own "turned off": the hint above
    // the description says why.
    setText("job-ao-counts", aoDegraded && last?.disabled
      ? "not run"
      : formatAutoOptimizeResult(last));
  }

  // Network lyrics (Atlas). Hidden entirely when the tier is off: the card
  // explains a feature that is not running, and the Enrichment settings link
  // in the hint is where it gets turned on.
  //
  // `available` is a fact about the READ, not about the tier — a failed
  // counts query must render as unknown rather than as a confident zero,
  // which is what a card keyed on the numbers alone would show.
  const lyr = j.lyrics;
  const lyrCard = document.getElementById("job-lyrics-card");
  if (lyrCard) lyrCard.hidden = !(lyr?.enabled);
  if (lyr?.enabled) {
    setBadge("job-lyrics-state", "running", "on");
    if (lyr.available) {
      setText("job-lyrics-stored",
        `${lyr.syncedRows} synced · ${lyr.plainRows} plain`);
      setText("job-lyrics-addressable",
        lyr.addressable === 0 ? "nothing left" : `${lyr.addressable} tracks`);
      // The three terminal-ish answers, so "still to try" not falling to zero
      // has a visible explanation beside it.
      setText("job-lyrics-answered",
        `${lyr.instrumental} instrumental · ${lyr.unavailable} none found · ` +
        `${lyr.pending} warming · ${lyr.unresolved} unmatched`);
    } else {
      setText("job-lyrics-stored", "—");
      setText("job-lyrics-addressable", "—");
      setText("job-lyrics-answered", "counts unavailable");
    }
  }

  // Duplicate serving.
  const dup = j.duplicates || {};
  if (dup.policy === "off") setBadge("job-dupes-state", "idle", "off");
  else setBadge("job-dupes-state", "running", dup.policy || "—");
  setText("job-dupes-groups", dup.stamped ? String(dup.groups) : "—");
  setText("job-dupes-suppressed", dup.stamped ? `${dup.suppressed} copies excluded from serving` : "not yet evaluated");
  setText("job-dupes-last", dup.run?.running ? "re-evaluating now" : agoOrDash(dup.stampedAt));

  // Smart mixes.
  const mix = j.smartMixes || {};
  setBadge("job-mix-state", mix.enabled ? "running" : "idle", mix.enabled ? "on" : "off");
  const mixBtn = document.getElementById("jobs-mix-regen");
  if (mixBtn) mixBtn.hidden = !mix.enabled;
  setText("job-mix-last", mix.run ? agoOrDash(mix.run.lastFinishedAt) : "—");
  setText("job-mix-next", mix.run ? formatInFuture(mix.run.nextDueAt) : "—");
  setText("job-mix-cadence", mix.intervalSec ? `every ${formatDuration(mix.intervalSec)}` : "—");

  // Backups.
  const bk = j.backups || {};
  setText("job-backup-state", bk.intervalHours > 0
    ? `scheduled every ${bk.intervalHours} h`
    : "scheduler off — on-demand only");
  setText("job-backup-last", agoOrDash(bk.lastBackupAt));
  setText("job-backup-check", bk.newestDatabase
    ? `database ${bk.newestDatabase}, files ${bk.newestFiles || "—"}`
    : "—");
  setText("job-backup-verified", bk.lastVerifiedAt ? agoOrDash(bk.lastVerifiedAt) : "none yet");
  setText("job-backup-next", bk.run ? formatInFuture(bk.run.nextDueAt) : "—");
  setText("job-backup-keep", bk.keep > 0 ? `keep last ${bk.keep}` : "keep all");

  // Updates. With update checks off (backlog B761) the card says so in place
  // of the cadence, auto-install keeps its setting and waits, and Check now
  // is hidden: the server refuses it while they are off. Only an explicit
  // false is off, as the server sends it.
  const upd = j.updates || {};
  const updChecksOff = upd.checkEnabled === false;
  setText("job-upd-cadence", updChecksOff ? "update checks off"
    : (upd.checkIntervalHours ? `every ${upd.checkIntervalHours} h` : "—"));
  setText("job-upd-auto", upd.autoInstall
    ? (updChecksOff ? "on — waits while update checks are off" : "on")
    : "off — install from Settings → Updates");
  const updCheck = document.getElementById("jobs-upd-check");
  if (updCheck) updCheck.hidden = updChecksOff;

  // Maintenance + UPnP.
  const mt = j.maintenance || {};
  // Neither chip depends on the upscale flag: the sweepers reconcile
  // EXISTING sidecars and run whenever their interval is positive.
  renderVariantIntegrity(mt);
  renderOrphanSidecarGC(mt);
  setText("job-maint-artwork", mt.artworkCacheLRU ? "capped — every 15 min; covers in use are kept" : "unlimited");
  const up = j.upnp || {};
  setText("job-upnp", up.enabled
    ? `on — ${up.configuredServers} upstream server${up.configuredServers === 1 ? "" : "s"}`
    : "off");
}

// renderMaintenanceLine paints one of the Jobs card's maintenance lines
// for a sweep that can refuse, and the warning under the card's list that
// says why. While the sweep is not refusing (`why` empty) the line reads
// `text`, on or off; while it is, a "refusing" badge and when the streak
// started, with `why` in the warning, since a sentence in a list cell
// wraps into a tall column on a phone. Built with textContent.
function renderMaintenanceLine(lineId, whyId, text, why, since) {
  const el = document.getElementById(lineId);
  const note = document.getElementById(whyId);
  if (!el) return;
  if (note) {
    note.hidden = !why;
    note.textContent = why;
  }
  if (!why) {
    el.textContent = text;
    return;
  }
  const badge = document.createElement("span");
  badge.className = "badge warn";
  badge.textContent = "refusing";
  el.textContent = "";
  el.append(badge, ` since ${agoOrDash(since)}`);
}

// renderOrphanSidecarGC — the Jobs card's "Orphan sidecar GC" line: off,
// on, or refusing. The background orphan sweep refuses a tick that would
// reap a tree its catalog no longer describes, that counted over a walk
// which could not list part of the variants directory, or whose catalog
// names no rendition at all, and it has no override; it says so in the
// journal once a day. This line read "on" throughout until 2026-09-28, so
// a sweep that had unlinked nothing for weeks looked healthy here. The
// refusal kind is a key the server sends and describeOrphanGCRefusal
// words.
function renderOrphanSidecarGC(mt) {
  const kind = mt.orphanSidecarGC ? mt.orphanSidecarGCRefusal : "";
  renderMaintenanceLine("job-maint-gc", "job-maint-gc-refusal",
    mt.orphanSidecarGC ? "on" : "off (default)",
    kind ? `Orphan sidecar GC is refusing. ${describeOrphanGCRefusal(kind)}` : "",
    mt.orphanSidecarGCRefusingSince);
}

// renderVariantIntegrity — the Jobs card's "Variant integrity" line, the
// same three states for the variant integrity watcher. It refuses to
// delete rows that look relocated, and skips every tick over a variants
// directory that reads as unmounted, with no override for either, and
// says so in the journal once a day. This line read "on" throughout until
// 2026-09-29 (backlog B131). The refusal kind is a key the server sends
// and describeVariantIntegrityRefusal words.
function renderVariantIntegrity(mt) {
  const kind = mt.variantIntegrityActive ? mt.variantIntegrityRefusal : "";
  renderMaintenanceLine("job-maint-integrity", "job-maint-integrity-refusal",
    mt.variantIntegrityActive ? "on" : "off (integrity.variantSweepIntervalSec: 0)",
    kind ? `Variant integrity is refusing. ${describeVariantIntegrityRefusal(kind)}` : "",
    mt.variantIntegrityRefusingSince);
}

// describeVariantIntegrityRefusal words a refusal kind of the variant
// integrity watcher (integrity.VariantRefusalKind): why no row is being
// deleted, and what to do. TestEveryVariantRefusalKindIsWorded runs it
// under node for every kind the server can send, so a new kind cannot
// reach this line as its bare key.
function describeVariantIntegrityRefusal(kind) {
  switch (kind) {
    case "relocation":
      return "More of the catalog's renditions are missing than one sweep will delete, while the variants " +
        "directory still holds renditions: that is what a moved tree looks like, so no row is deleted. If " +
        "they were moved, put them back at their places under the variants directory; if they really are " +
        "gone, bridge upscale --gc --allow-mass-delete removes the rows.";
    case "variantsDirUnavailable":
      return "The variants directory is missing, holds no rendition or cannot be read while the catalog lists " +
        "renditions: that is what an unmounted volume looks like, so nothing is swept and no row is deleted. " +
        "Until it is back, the renditions stored there cannot be downloaded. Mount the volume, or point the " +
        "variants directory at where the renditions are; if every rendition was deleted on purpose, " +
        "bridge upscale --gc --allow-mass-delete removes the rows.";
    default:
      return `No row is deleted (${kind}).`;
  }
}

// describeOrphanGCRefusal words a refusal kind of the background orphan
// sweep (integrity.OrphanRefusalKind): why nothing is being unlinked, and
// what to do. TestEveryOrphanRefusalKindIsWorded runs it under node for
// every kind the server can send, so a new kind cannot reach this line as
// its bare key.
function describeOrphanGCRefusal(kind) {
  switch (kind) {
    case "massOrphans":
      return "The variant catalog is far smaller than the tree it describes, which is what a lost index " +
        "looks like, so nothing is unlinked. Check bridge doctor (variants-index) first.";
    case "partialWalk":
      return "It could not list part of the variants directory, and a count over part of the tree could " +
        "let a lost index through, so nothing is unlinked. Make every directory there listable by the " +
        "user the bridge runs as.";
    case "emptyCatalog":
      return "No variant row names a rendition while the variants directory holds renditions, so every one " +
        "of them would read as an orphan, and nothing is unlinked. The catalog is empty for a while after the " +
        "database is reset or the library folders change; if it stays empty, check that the bridge is using " +
        "the database you meant.";
    case "libraryRoot":
      return "A library folder and the variants directory overlap, or the bridge cannot tell, so a recording of yours " +
        "could read as an orphan: nothing is unlinked until you move that folder out or choose another variants directory. " +
        "If a folder cannot be reached, make it reachable, or take it out of the settings.";
    case "settingsFile":
      return "The bridge cannot tell which library folders its settings file names: the file could not be read, its name " +
        "now opens another file than the one this bridge started with, or the bridge could not tell at its start which " +
        "file it opened. Nothing is unlinked. Make the file readable; if you pointed the settings at another file, point " +
        "them back, or make sure the file they open now names every folder that holds recordings of yours before you " +
        "restart the bridge.";
    default:
      return `Nothing is unlinked (${kind}).`;
  }
}

// renderAnalysisCoverage — analysed-vs-eligible bar + the exclusion
// line that answers "why is analysed < total tracks". Reuses the
// dist-bar visual language (matched = analysed, missing = remaining).
function renderAnalysisCoverage(cov) {
  const section = document.getElementById("job-analysis-coverage-section");
  const bar = document.getElementById("job-analysis-coverage-bar");
  const legend = document.getElementById("job-analysis-coverage-legend");
  const excl = document.getElementById("job-analysis-excluded");
  if (!section || !bar || !legend || !excl) return;
  if (!cov || !cov.eligible) {
    section.hidden = true;
    return;
  }
  section.hidden = false;
  bar.textContent = "";
  legend.textContent = "";
  const analysed = Math.min(cov.analysed ?? 0, cov.eligible);
  const remaining = Math.max(0, cov.eligible - analysed);
  const segs = [
    { label: "Analysed", count: analysed, cov: "matched" },
    { label: "Remaining", count: remaining, cov: "missing" },
  ];
  for (const seg of segs) {
    if (seg.count === 0) continue;
    const pct = (seg.count / cov.eligible) * 100;
    const span = document.createElement("span");
    span.className = "dist-seg";
    span.dataset.cov = seg.cov;
    span.style.width = pct.toFixed(2) + "%";
    span.title = `${seg.label}: ${seg.count} (${pct.toFixed(1)}%)`;
    bar.appendChild(span);
    const item = document.createElement("span");
    item.className = "dist-legend-item";
    item.dataset.cov = seg.cov;
    const swatch = document.createElement("i");
    swatch.className = "dist-swatch";
    item.appendChild(swatch);
    item.appendChild(document.createTextNode(`${seg.label} `));
    const b = document.createElement("b");
    b.textContent = String(seg.count);
    item.appendChild(b);
    legend.appendChild(item);
  }
  const parts = [];
  if (cov.dsdExcluded > 0) parts.push(`${cov.dsdExcluded} DSD excluded by design (sox can't decode DSD)`);
  if (cov.wavpackApeExcluded > 0) parts.push(`${cov.wavpackApeExcluded} WavPack or Monkey's Audio, served as they are and never decoded`);
  if (cov.zeroByteExcluded > 0) parts.push(`${cov.zeroByteExcluded} zero-byte (upload never finished)`);
  // `unreadableExcluded` is the SUPPRESSED subset — the right number for
  // "not counted as eligible". The list below is broader: it carries every
  // recorded strike, including files still being retried, which are still
  // eligible. "(see below)" implied the two were the same set; the panel's
  // own hint has always drawn the distinction, and now so does the pointer.
  if (cov.unreadableExcluded > 0) parts.push(`${cov.unreadableExcluded} the decoder gave up on (listed below, among the ones still being retried)`);
  if (cov.stale > 0) parts.push(`${cov.stale} awaiting re-analysis (schema update)`);
  excl.textContent = parts.length
    ? `Not counted as eligible: ${parts.join(" · ")}.`
    : "Every track is eligible.";
}

// describeAnalysisSweep — the sweeper's OWN last-run breakdown, which is the
// exact per-run truth the approximate SQL coverage bar above it is not (see
// AnalysisSweepCounts). Every bucket is named, so the numbers visibly account
// for `total`: a skip category that renders nowhere is a count that silently
// stops adding up, which is how a reader concludes the sweeper lost tracks.
//
// `alreadyQueued` sits beside `enqueued` and is never folded into it. During a
// long first analysis every sweep re-offers the whole backlog, and counting
// what the pool already held as enqueued put a full queue (5000 by default) on
// this line as new work, every sweep.
function describeAnalysisSweep(last) {
  if (!last) return "not yet run";
  const parts = [`${last.enqueued ?? 0} enqueued`];
  if (last.alreadyQueued > 0) parts.push(`${last.alreadyQueued} already queued`);
  parts.push(`${last.upToDate ?? 0} up to date`);
  if (last.dsdExcluded > 0) parts.push(`${last.dsdExcluded} DSD`);
  if (last.wavpackApe > 0) parts.push(`${last.wavpackApe} WavPack or Monkey's Audio`);
  if (last.zeroByte > 0) parts.push(`${last.zeroByte} zero-byte`);
  if (last.missing > 0) parts.push(`${last.missing} unresolvable`);
  if (last.unreadable > 0) parts.push(`${last.unreadable} unreadable`);
  let text = `${last.total ?? 0} tracks — ${parts.join(" · ")}`;
  if (last.queueSaturated) text += " (queue full — the rest follow next sweep)";
  return text;
}

// renderUnreadableTracks — the list of sources the decoders refuse, with the
// error and when it was first seen, so the operator can replace the files.
//
// Hidden when the list is empty, which is every healthy bridge. Rows are
// built with textContent, never innerHTML: `path` and `reason` are a library
// path and a decoder's stderr, i.e. content this bridge did not author.
function renderUnreadableTracks(data) {
  const panel = document.getElementById("unreadable-panel");
  const body = document.getElementById("unreadable-body");
  if (!panel || !body) return;
  const tracks = data?.tracks || [];
  if (tracks.length === 0) {
    panel.hidden = true;
    body.textContent = "";
    return;
  }
  panel.hidden = false;
  const suppressed = data.suppressed ?? 0;
  const threshold = data.threshold ?? 0;
  const hint = document.getElementById("unreadable-hint");
  if (hint) {
    // Two populations with different meanings, and the sentence says which
    // is which: a file still being retried is not yet a file to go and
    // replace.
    let stopped;
    if (suppressed === 0) {
      stopped = `None has failed ${threshold} times yet, so all are still being retried.`;
    } else if (suppressed === 1) {
      stopped = `One failed ${threshold} times running and is no longer retried.`;
    } else {
      stopped = `${suppressed} of them failed ${threshold} times running and are no longer retried.`;
    }
    hint.textContent =
      `${tracks.length} track${tracks.length === 1 ? "" : "s"} the decoder could not read. ` +
      `${stopped} Replacing a file re-opens it automatically — nothing to click. ` +
      `“Retry all” only clears the record, so a file that is still broken lands back here.`;
  }
  body.textContent = "";
  for (const t of tracks) {
    const tr = document.createElement("tr");
    // data-label is not decoration: below 1024px app.css stacks every
    // table.rows row into a card and renders `attr(data-label)` as the
    // cell's only heading, so a cell without one is a value with nothing
    // saying what it is.
    const path = document.createElement("td");
    path.dataset.label = "Track";
    path.textContent = t.path;
    const reason = document.createElement("td");
    reason.className = "small";
    reason.dataset.label = "Error";
    reason.textContent = t.reason || "—";
    const first = document.createElement("td");
    first.dataset.label = "First seen";
    first.textContent = agoOrDash(t.firstSeenAt);
    first.title = t.firstSeenAt || "";
    const tries = document.createElement("td");
    tries.className = "num";
    tries.dataset.label = "Tries";
    tries.textContent = String(t.strikes ?? 0);
    // A row still being retried says so, rather than looking identical to
    // one the bridge has given up on.
    if (!t.suppressed) tries.title = "still being retried";
    else tries.title = "no longer retried";
    tr.append(path, reason, first, tries);
    body.appendChild(tr);
  }
}

async function unreadableRefresh() {
  const err = document.getElementById("unreadable-error");
  try {
    renderUnreadableTracks(await API.get("/api/analysis/unreadable"));
    if (err) err.hidden = true;
  } catch (e) {
    // Reveal the PANEL too. It starts hidden and only renderUnreadableTracks
    // unhides it, so on a failed first fetch the error sat inside a hidden
    // parent and the page silently omitted the whole feature — `hidden =
    // false` says nothing about an ancestor. (CodeRabbit on #947.)
    const panel = document.getElementById("unreadable-panel");
    if (panel) panel.hidden = false;
    if (err) {
      err.hidden = false;
      // Generic on the PAGE, detail in the browser console. The handler
      // passes err.Error() through as the JSON `message`, and a store
      // failure can name the database file — a host path, on a surface
      // this console promises library-relative ones on. The operator
      // debugging still has it one keystroke away. (CodeRabbit on #947;
      // the sibling panels render e.message directly and are left alone,
      // since changing one site does not close a codebase-wide pattern.)
      err.textContent = "Couldn’t load the unreadable list. Try again.";
      console.warn("unreadable list:", e);
    }
  }
}

function updateStatusLine(r) {
  if (!r) return "—";
  // Update checks off (backlog B761): an explicit false, as the server sends.
  if (r.checkEnabled === false) return "update checks off";
  if (r.updateAvailable) return `update available: ${r.latestVersion || "?"}`;
  if (r.lastError) return `check failed: ${r.lastError}`;
  return "up to date";
}

async function jobsRefresh() {
  try {
    const res = await fetch("/api/upscale/batches?limit=100");
    if (res.status === 503) {
      document.getElementById("jobs-body").innerHTML =
        '<tr><td colspan="8"><em>Upscale is disabled on this bridge.</em></td></tr>';
      return;
    }
    if (!res.ok) {
      throw new Error(`HTTP ${res.status}`);
    }
    const data = await res.json();
    jobsRender(data);
    document.getElementById("jobs-error").hidden = true;
  } catch (err) {
    document.getElementById("jobs-error").hidden = false;
    document.getElementById("jobs-error").textContent =
      `Couldn’t load jobs: ${err.message}`;
  }
}

function jobsRender(payload) {
  const rows = payload.batches || [];
  const tp = payload.throughput;
  // Hide the panel + reset its fields when there isn't a fresh
  // sample window. Pre-fix the panel stayed visible with stale
  // values when a later poll yielded `samples < 3` (e.g., after
  // the bridge restarted and the rolling window emptied). Per
  // CodeRabbit minor on PR #205 round 2.
  if (tp?.samples >= 3) {
    document.getElementById("jobs-throughput-panel").hidden = false;
    document.getElementById("jobs-throughput-rate").textContent =
      tp.jobsPerHour.toFixed(0);
    document.getElementById("jobs-throughput-eta").textContent =
      formatDuration(tp.etaSeconds);
    document.getElementById("jobs-throughput-samples").textContent =
      ` · based on ${tp.samples} recent jobs`;
  } else {
    document.getElementById("jobs-throughput-panel").hidden = true;
    document.getElementById("jobs-throughput-rate").textContent = "—";
    document.getElementById("jobs-throughput-eta").textContent = "—";
    document.getElementById("jobs-throughput-samples").textContent = "";
  }
  const body = document.getElementById("jobs-body");
  if (rows.length === 0) {
    body.innerHTML = '<tr><td colspan="8"><em>No batches yet.</em></td></tr>';
    return;
  }
  body.innerHTML = "";
  for (const r of rows) {
    const tr = document.createElement("tr");
    tr.dataset.id = r.id;
    const scopeLabel = r.path || "(whole library)";
    // `r.updatedAt` is RFC 3339 (server-side time.Time JSON
    // marshalling). `new Date(string)` parses it safely.
    const updated = new Date(r.updatedAt).toLocaleString();
    const target = batchTargetLabel(r);
    tr.innerHTML = `
      <td data-label="Status"><span class="status status-${r.status}">${r.status}</span></td>
      <td data-label="Scope"><code>${escapeHTML(scopeLabel)}</code></td>
      <td data-label="Target">${target}</td>
      <td class="num" data-label="Done">${r.processedFiles}</td>
      <td class="num" data-label="Failed">${r.failedFiles}</td>
      <td class="num" data-label="Total">${r.totalFiles}</td>
      <td data-label="Updated"><time>${escapeHTML(updated)}</time></td>
      <td class="row-actions" data-label="Actions"></td>
    `;
    if (r.status === "pending" || r.status === "running") {
      const cancelBtn = document.createElement("button");
      cancelBtn.type = "button";
      cancelBtn.className = "btn danger";
      cancelBtn.textContent = "Cancel";
      cancelBtn.addEventListener("click", () => jobsCancel(r.id));
      tr.lastElementChild.appendChild(cancelBtn);
    }
    body.appendChild(tr);
    if (r.error) {
      const errRow = document.createElement("tr");
      errRow.className = "job-error-row";
      errRow.innerHTML = `<td colspan="8" class="error">${escapeHTML(r.error)}</td>`;
      body.appendChild(errRow);
    }
    // Skip-count sub-line. Surfaces "X tracks skipped" when Submit /
    // SubmitOptimize saw projection-eligible-by-format tracks but
    // didn't enqueue them (already at target, lossy, DSD, etc.).
    // Backed by upscale_batches.skipped_files (migration v9). Hidden
    // on rows where skippedFiles is 0 / missing — keeps pre-feature
    // batches and clean-everything-eligible batches uncluttered.
    if (r.skippedFiles && r.skippedFiles > 0) {
      const skipRow = document.createElement("tr");
      skipRow.className = "job-skipped-row";
      skipRow.innerHTML = `<td colspan="8" class="hint">${r.skippedFiles} track${r.skippedFiles === 1 ? "" : "s"} skipped (ineligible for this batch kind — already at target, lossy, DSD, or unknown format)</td>`;
      body.appendChild(skipRow);
    }
  }
}

async function jobsCancel(id) {
  if (!confirm("Cancel this batch? Workers will finish their current track but no new files will be enqueued.")) return;
  try {
    const res = await fetch(`/api/upscale/batches/${encodeURIComponent(id)}`, {
      method: "DELETE",
    });
    if (!res.ok) {
      throw new Error(`HTTP ${res.status}`);
    }
    jobsRefresh();
  } catch (err) {
    alert(`Cancel failed: ${err.message}`);
  }
}

function formatDuration(seconds) {
  if (!seconds || seconds <= 0) return "—";
  if (seconds < 60) return `${seconds.toFixed(0)} s`;
  if (seconds < 3600) return `${(seconds / 60).toFixed(1)} min`;
  return `${(seconds / 3600).toFixed(1)} h`;
}

// Mobile hamburger nav. Toggles `data-nav-open` on the <header> + the
// `aria-expanded` attr on the button. The CSS at <=1023px reveals the
// button, hides the drawer (.sidebar-drawer: the nav, the space meter and
// the foot block) by default, and renders it as an absolute-positioned
// dropdown when data-nav-open=true. Closes on outside click, Escape,
// or any link tap (the page is about to navigate anyway).
function initMobileNav() {
  const toggle = document.getElementById("nav-toggle");
  const header = document.querySelector("header");
  const nav = document.getElementById("primary-nav");
  if (!toggle || !header || !nav) return;

  // `aria-expanded` stays on setAttribute — ARIA attrs aren't part of
  // the data-* family that dataset projects.
  const isOpen = () => header.dataset.navOpen === "true";
  function setOpen(open) {
    header.dataset.navOpen = open ? "true" : "false";
    toggle.setAttribute("aria-expanded", open ? "true" : "false");
    // ARIA disclosure pattern: move keyboard focus into the menu
    // on open. Mouse users don't see the ring (:focus-visible).
    if (open) nav.querySelector("a")?.focus();
  }

  toggle.addEventListener("click", (e) => {
    e.stopPropagation();
    setOpen(!isOpen());
  });

  document.addEventListener("click", (e) => {
    if (!isOpen()) return;
    if (!header.contains(e.target)) setOpen(false);
  });

  document.addEventListener("keydown", (e) => {
    if (e.key === "Escape" && isOpen()) {
      setOpen(false);
      // Return focus to the toggle so a keyboard user can re-open
      // without re-tabbing — completes the disclosure-pattern loop.
      toggle.focus();
    }
  });

  nav.querySelectorAll("a").forEach((link) => {
    link.addEventListener("click", () => setOpen(false));
  });
}

// ---- Diagnostics page ----

// DIAGNOSTICS_POLL_MS: most of these are cheap — atomic counters and
// sliding-window quantiles — so this can poll rather than ride the SSE
// stream. The database block is NOT cheap (its MIN(started_at) is a full
// table scan: ~9 ms at 90k history rows, ~40 ms at 500k), which is why
// the server puts that block behind a TTL rather than why this poll got
// slower. This comment claimed "no database" for four days after the
// compaction and retention panels made it false, and it was the stated
// JUSTIFICATION for the interval — which is how the next database read
// gets added to that handler.
//
// It is NOT on SSE deliberately: every field changes
// continuously, so a diff-suppressed event would fire on every tick and
// the frames would go to every open tab regardless of which page it is
// showing. A poll scoped to this page costs nothing when nobody is
// looking at it.
const DIAGNOSTICS_POLL_MS = 5000;

// formatSeconds renders a quantile. Sub-millisecond values are the normal
// case for a healthy lock wait, and "0.00s" would read as "not measured";
// the unit scales instead so a healthy bridge shows a small number rather
// than a zero.
function formatSeconds(v) {
  const n = Number(v);
  if (!Number.isFinite(n) || n <= 0) return "—";
  if (n < 0.001) return `${(n * 1e6).toFixed(0)} µs`;
  if (n < 1) return `${(n * 1000).toFixed(1)} ms`;
  return `${n.toFixed(2)} s`;
}

// formatUptime renders whole seconds as a coarse human duration.
function formatUptime(secs) {
  const n = Number(secs);
  if (!Number.isFinite(n) || n <= 0) return "—";
  if (n < 60) return `${Math.round(n)}s`;
  if (n < 3600) return `${Math.floor(n / 60)}m ${Math.round(n % 60)}s`;
  if (n < 86400) return `${Math.floor(n / 3600)}h ${Math.floor((n % 3600) / 60)}m`;
  return `${Math.floor(n / 86400)}d ${Math.floor((n % 86400) / 3600)}h`;
}

function setDiagText(id, text) {
  const el = document.getElementById(id);
  if (el) el.textContent = text;
}

// applyDiagnostics paints one /api/diagnostics snapshot.
function applyDiagnostics(d) {
  if (!d) return;
  setDiagText("diag-sqlite-p50", formatSeconds(d.sqliteLockWaitP50));
  setDiagText("diag-sqlite-p99", formatSeconds(d.sqliteLockWaitP99));

  // "No lookups yet" is NOT "0% hit ratio". Painting a 0% on a bridge
  // that has simply never enriched anything would read as a broken
  // cache, which is the opposite of the truth.
  const lookups = Number(d.mbCacheLookups) || 0;
  setDiagText("diag-mb-ratio", lookups === 0
    ? "no lookups yet"
    : `${(Number(d.mbCacheHitRatio) * 100).toFixed(1)}%`);
  setDiagText("diag-mb-lookups", lookups.toLocaleString());

  // Database size, and a FLOOR on what a compaction would return.
  // formatBytes is binary here as everywhere else (the #798 one-formatter
  // decision).
  //
  // The floor wording is load-bearing, not hedging. databaseFreePageBytes
  // is page_size x freelist_count, which counts only WHOLLY free pages;
  // VACUUM also repacks intra-page fragmentation, and scattered deletion
  // is what every reaping path in this bridge produces. Measured: a
  // 72.5 MB store with every second row deleted reports freelist_count 0
  // while a VACUUM returns half the file. The old "nothing to reclaim"
  // string told the operator not to press the button in exactly that
  // case — a confident wrong answer about the one number the panel
  // exists to show.
  if (d.databaseStatsAvailable === false) {
    setDiagText("diag-db-size", "unavailable");
    setDiagText("diag-db-reclaimable", "unavailable");
  } else {
    const dbBytes = Number(d.databaseBytes) || 0;
    const freePages = Number(d.databaseFreePageBytes) || 0;
    setDiagText("diag-db-size", formatBytes(dbBytes));
    setDiagText("diag-db-reclaimable", freePages === 0
      ? "no whole free pages — compacting may still reclaim space"
      : `at least ${formatBytes(freePages)} (${((freePages / Math.max(dbBytes, 1)) * 100).toFixed(0)}%)`);
  }

  // Retention: the visibility half. An operator cannot sensibly choose a
  // policy for a table whose size they have never seen.
  //
  // The availability flag is load-bearing: the handler preserves zeros
  // when the query fails, so without it a failed read would render as a
  // bridge that has never recorded anything — a confident wrong answer,
  // and the worse of the two.
  if (d.retentionCountsAvailable === false) {
    setDiagText("diag-history-rows", "unavailable");
    setDiagText("diag-history-oldest", "unavailable");
    setDiagText("diag-device-rows", "unavailable");
  } else {
    const histRows = Number(d.playbackHistoryRows) || 0;
    setDiagText("diag-history-rows", histRows === 0
      ? "no events yet"
      : `${histRows.toLocaleString()} events`);
    setDiagText("diag-history-oldest", d.oldestPlaybackStartedAt
      ? formatTimeAgo(new Date(d.oldestPlaybackStartedAt))
      : "—");
    setDiagText("diag-device-rows", (Number(d.deviceRegistrationRows) || 0).toLocaleString());
  }

  setDiagText("diag-upscale-inflight", String(d.upscaleJobsInFlight ?? 0));
  setDiagText("diag-upscale-done", (Number(d.upscaleJobsCompletedTotal) || 0).toLocaleString());
  setDiagText("diag-upscale-p50", formatSeconds(d.upscaleDurationP50));
  setDiagText("diag-upscale-p99", formatSeconds(d.upscaleDurationP99));

  // Tailscale rows only mean something in tsnet mode. On a CLI-mode or
  // disabled bridge the collector reports "down" with zero peers, which
  // would read as a broken tailnet rather than one that was never
  // configured — so hide the panel instead.
  const tsPanel = document.getElementById("diag-tailscale-panel");
  if (tsPanel) {
    const state = d.tailscaleNodeState || "down";
    // Allowlist, not a denylist. A plain loopback install with no
    // Tailscale config reports "disabled", and a CLI-mode bridge reports
    // "down" — neither has a tailnet to describe, and a panel reading
    // "disabled · 0 peers" looks like a fault rather than an absence.
    // Verified against a fresh fixture, which returns "disabled": an
    // earlier denylist checking only "down" showed the panel there.
    // Listing the states that DO mean something also keeps a future
    // fourth state from defaulting to visible.
    tsPanel.hidden = !(state === "running" || state === "starting");
    setDiagText("diag-ts-state", state);
    setDiagText("diag-ts-peers", String(d.tailscalePeersOnline ?? 0));
  }

  renderLogEventCounts(d.logEventCounts);
  setDiagText("diag-uptime", formatUptime(d.serverUptime));
}

// logExportAvailable caches the /api/logs/status verdict: null while the
// answer is outstanding, then true / false.
//
// The level tally reads it to decide whether its entries are buttons at all.
// It starts null and renders as plain text until proven otherwise, so the
// unknown window never offers an affordance that cannot be honoured — the
// safe direction, since the tally paints on the first diagnostics poll and
// would otherwise spend that tick showing a dead button.
let logExportAvailable = null;

// lastLogEventCounts is the most recent tally, kept so the status answer can
// repaint immediately instead of waiting out a poll interval.
let lastLogEventCounts = null;

// setLogExportAvailable records the verdict and repaints the tally.
function setLogExportAvailable(available) {
  if (logExportAvailable === available) return;
  logExportAvailable = available;
  if (lastLogEventCounts !== null) renderLogEventCounts(lastLogEventCounts);
}

// renderLogEventCounts paints the per-level tally. Built with
// createElement/textContent — the level keys come from the logging
// package rather than user input, but this is a list rendered from a
// server map and the page's posture is uniform.
function renderLogEventCounts(counts) {
  const dl = document.getElementById("diag-log-events");
  if (!dl) return;
  lastLogEventCounts = counts || null;
  const hint = document.getElementById("diag-log-events-hint");
  const entries = Object.entries(counts || {}).filter(([, n]) => n > 0);
  dl.replaceChildren();
  if (!entries.length) {
    const dt = document.createElement("dt");
    dt.textContent = "—";
    const dd = document.createElement("dd");
    dd.textContent = "no events recorded yet";
    dl.appendChild(dt);
    dl.appendChild(dd);
    if (hint) hint.hidden = true;
    return;
  }
  // Severity order, not count order: an operator scanning this wants
  // errors first regardless of how many debug lines are above them.
  // The server emits UPPERCASE level keys ("INFO", "ERROR"), so rank on
  // a lowercased key — matching on lowercase silently ranked every level
  // at the fallback and sorted them alphabetically instead, putting
  // DEBUG above ERROR. Caught against a live fixture, not in review.
  const rank = { error: 0, warn: 1, info: 2, debug: 3 };
  const rankOf = (k) => rank[String(k).toLowerCase()] ?? 9;
  entries.sort((a, b) => rankOf(a[0]) - rankOf(b[0]) || a[0].localeCompare(b[0]));
  // Each level is a button that arms the export below for that severity.
  // The counts are the natural entry point — an operator who sees a
  // climbing warn tally wants those lines, and making them click through
  // to a pre-filled export saves re-deriving the filter by hand.
  //
  // A button ONLY when there is an export to arm. With no log file the
  // controls below are hidden, so arming them sets a hidden <select> and
  // scrolls to a panel already on screen — a click with no observable effect
  // whatsoever, which reads as a broken console rather than as this install
  // logging somewhere else. Reported live on bridge.ars.md, whose systemd
  // unit sends output to the journal and therefore has no file at all.
  for (const [level, n] of entries) {
    const dt = document.createElement("dt");
    const label = String(level).toLowerCase();
    if (logExportAvailable) {
      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = "level-link";
      btn.textContent = label;
      btn.dataset.level = label;
      btn.title = `Prepare a log export at ${label} and above`;
      btn.addEventListener("click", () => armLogExport(btn.dataset.level));
      dt.appendChild(btn);
    } else {
      dt.textContent = label;
    }
    const dd = document.createElement("dd");
    dd.textContent = Number(n).toLocaleString();
    dl.appendChild(dt);
    dl.appendChild(dd);
  }
  // The hint promises a control "below"; hide it when there is none.
  if (hint) hint.hidden = !logExportAvailable;
}

// ---- Log export (Diagnostics page) ----

// armLogExport points the export controls at one level and scrolls to them.
//
// Does NOT start a download. The operator still picks a period and decides
// about redaction — clicking a count is "show me how to get these", not
// "send these somewhere", and a click that immediately wrote a file
// containing absolute paths would be the wrong default on a page whose
// whole posture is that sharing should be deliberate.
function armLogExport(level) {
  const sel = document.getElementById("logs-level");
  const panel = document.getElementById("logs-panel");
  if (!sel || !panel) return;
  // DEBUG has no "and above" of its own — it IS everything.
  sel.value = level === "debug" ? "all" : level;
  panel.scrollIntoView({ behavior: "smooth", block: "center" });
  sel.focus({ preventScroll: true });
}

// logExportQuery serialises the three controls.
function logExportQuery() {
  const q = new URLSearchParams();
  const level = document.getElementById("logs-level");
  const since = document.getElementById("logs-since");
  const redact = document.getElementById("logs-redact");
  if (level) q.set("level", level.value);
  if (since) q.set("since", since.value);
  if (redact) q.set("redact", redact.checked ? "true" : "false");
  return q;
}

// loadLogStatus asks whether the log file the console would offer is there.
//
// It often is not: the bridge logs to stderr, which only a service install
// or the sign-in launcher redirects to the file, so a bridge run in the
// foreground writes none (the file there may then be an earlier launch's,
// offered as it is).
// Rendering the reason beats offering a button that 404s, which would read
// as a broken console.
async function loadLogStatus() {
  const status = document.getElementById("logs-status");
  const controls = document.getElementById("logs-controls");
  const actions = document.getElementById("logs-actions");
  if (!status) return;
  try {
    const s = await API.get("/api/logs/status");
    setLogExportAvailable(s.available === true);
    if (!s.available) {
      status.textContent = s.reason || "no log file available";
      if (controls) controls.hidden = true;
      if (actions) actions.hidden = true;
      return;
    }
    const size = formatBytes(s.sizeBytes || 0);
    status.textContent = s.truncates
      ? `${s.path} — ${size}. Larger than one export can scan; the most recent portion is exported and the file says so.`
      : `${s.path} — ${size}.`;
    if (controls) controls.hidden = false;
    if (actions) actions.hidden = false;
    for (const id of ["logs-redact-hint", "logs-bundle-hint"]) {
      const el = document.getElementById(id);
      if (el) el.hidden = false;
    }
  } catch (err) {
    // Unreachable status is not "available" — leave the tally as plain text
    // rather than offering to arm controls that are still hidden.
    setLogExportAvailable(false);
    status.textContent = `could not check for a log file: ${err.message}`;
  }
}

function initLogExport() {
  loadLogStatus();
  const dl = document.getElementById("logs-download");
  if (dl) {
    dl.addEventListener("click", () => {
      globalThis.location = `/api/logs/export?${logExportQuery().toString()}`;
    });
  }
  const bundle = document.getElementById("logs-bundle");
  if (bundle) {
    bundle.addEventListener("click", () => {
      // The bundle fixes its own window, level and redaction, whatever the
      // address asks. The controls above are the download's.
      globalThis.location = "/api/logs/bundle";
    });
  }
}

// ---- Preflight (doctor) panel on the Diagnostics page ----

// runDoctor executes the preflight checks and paints the result.
//
// Click-driven only: the checks stat the filesystem and may exec sox /
// fpcalc, so polling them would turn a diagnostic into a load source.
async function runDoctor() {
  const btn = document.getElementById("doctor-run");
  const status = document.getElementById("doctor-status");
  const results = document.getElementById("doctor-results");
  if (!status || !results) return;
  if (btn) { setDisabled(btn, true); btn.textContent = "Running…"; }
  status.textContent = "Running checks…";
  results.replaceChildren();
  try {
    const d = await API.get("/api/doctor");
    if (!d || !d.available) {
      status.textContent = d?.reason || "Preflight is not available on this bridge.";
      return;
    }
    renderDoctorReport(d.report);
  } catch (err) {
    status.textContent = `Couldn't run the checks: ${err.message}`;
  } finally {
    if (btn) { setDisabled(btn, false); btn.textContent = "Run checks"; }
  }
}

// renderDoctorReport paints one report. Built with
// createElement/textContent: summaries and hints carry filesystem paths
// and upstream error text.
function renderDoctorReport(report) {
  const status = document.getElementById("doctor-status");
  const results = document.getElementById("doctor-results");
  if (!status || !results) return;
  const checks = report?.checks || [];
  results.replaceChildren();
  if (!checks.length) {
    status.textContent = "No checks reported.";
    return;
  }
  const fail = report.fail ?? 0;
  const warn = report.warn ?? 0;
  // Lead with the verdict, in the operator's terms. "11 ok, 0 warn,
  // 0 fail" is the CLI footer; saying whether anything needs attention
  // first means the common case is readable without parsing counts.
  let verdict = "All checks passed.";
  if (fail > 0) verdict = `${fail} check${fail === 1 ? "" : "s"} failing — see below.`;
  else if (warn > 0) verdict = `No failures, ${warn} warning${warn === 1 ? "" : "s"}.`;
  status.textContent = verdict;

  const ul = document.createElement("ul");
  ul.className = "doctor-list";
  // Worst first: on a report with one failure among a dozen passes, the
  // failure is the entire reason the operator pressed the button.
  const rank = { fail: 0, warn: 1, ok: 2 };
  const ordered = [...checks].sort(
    (a, b) => (rank[a.status] ?? 9) - (rank[b.status] ?? 9)
  );
  for (const c of ordered) {
    const li = document.createElement("li");
    li.className = "doctor-check";
    li.dataset.status = c.status || "ok";

    const badge = document.createElement("span");
    badge.className = "doctor-badge";
    badge.textContent = c.status || "ok";
    li.appendChild(badge);

    const name = document.createElement("span");
    name.className = "doctor-name";
    name.textContent = c.name || "";
    li.appendChild(name);

    const summary = document.createElement("span");
    summary.className = "doctor-summary";
    summary.textContent = c.summary || "";
    li.appendChild(summary);

    if (c.hint) {
      const hint = document.createElement("div");
      hint.className = "doctor-hint";
      hint.textContent = c.hint;
      li.appendChild(hint);
    }
    ul.appendChild(li);
  }
  results.appendChild(ul);
}

// ---- The player checklist on the dashboard (backlog B473) ----

// loadPlayerChecklist fetches Player, DAC, Music and Phone, the lines
// `bridge doctor` prints for a bridge that is a player, and paints them.
// The panel stays hidden unless the bridge is one. Loaded with the page
// and on "Check again", never polled: a build can ask MPD to find tracks.
async function loadPlayerChecklist(openPair) {
  const panel = document.getElementById("player-checklist-panel");
  const list = document.getElementById("player-checklist");
  const status = document.getElementById("player-checklist-status");
  if (!panel || !list) return;
  try {
    const d = await API.get("/api/output/checklist");
    if (!d || !d.active) {
      panel.hidden = true;
      return;
    }
    renderPlayerChecklist(list, d.lines || [], openPair);
    if (status) status.textContent = "";
    panel.hidden = false;
  } catch (err) {
    // Said only on a panel already showing: a failed first load of a
    // bridge that may not be a player at all says nothing.
    if (status && !panel.hidden) status.textContent = `Couldn't check: ${err.message}`;
  }
}

// renderPlayerChecklist paints the lines in their own order (Player, DAC,
// Music, Phone), each green or with its fix under it, in the doctor
// panel's layout. Built with createElement/textContent: summaries carry
// names a sound card and a player report. A Phone line that is not green
// carries the pairing QR, through the pairing dialog.
function renderPlayerChecklist(list, lines, openPair) {
  list.replaceChildren();
  for (const l of lines) {
    const li = document.createElement("li");
    li.className = "doctor-check";
    li.dataset.status = l.status || "ok";

    const badge = document.createElement("span");
    badge.className = "doctor-badge";
    badge.textContent = l.status || "ok";
    li.appendChild(badge);

    const name = document.createElement("span");
    name.className = "doctor-name";
    name.textContent = l.title || l.key || "";
    li.appendChild(name);

    const summary = document.createElement("span");
    summary.className = "doctor-summary";
    summary.textContent = l.summary || "";
    li.appendChild(summary);

    const qr = l.key === "phone" && l.status !== "ok" && typeof openPair === "function";
    if (l.fix || qr) {
      const hint = document.createElement("div");
      hint.className = "doctor-hint";
      hint.textContent = l.fix || "";
      if (qr) {
        const btn = document.createElement("button");
        btn.type = "button";
        btn.className = "btn";
        btn.textContent = "Show pairing QR";
        btn.addEventListener("click", openPair);
        hint.append(" ", btn);
      }
      li.appendChild(hint);
    }
    list.appendChild(li);
  }
}

// ---- The Player page (B601): the bridge's own player ----

// playerOutputLatest is the status the page last painted, which its
// controls decide from (on or off; whether a change stops what plays), and
// playerOutputSeq numbers the paints, so a status fetched before a change
// cannot paint over the status the change answered. A test tone's start and
// its result are such changes (wirePlayerOutputTone): a status read before
// either cannot paint over what the page says of the tone.
let playerOutputLatest = null;
let playerOutputSeq = 0;

// PLAYER_BINDING_WORDS says what each kind of binding follows, as the page
// offers it.
const PLAYER_BINDING_WORDS = {
  serial: "by serial: this unit, in any port",
  uniqueModel: "by model: the one unit of its model on the box",
  port: "by port: whatever unit is in that port",
};

// initOutput wires the Player page: its status, painted from GET
// /api/output/player on load, every five seconds while the page is in view,
// and after each change; the test tone; the switch; the OpenHome switch; the
// DAC list and its choice; and the restart. A public bridge's page renders
// none of it.
function initOutput() {
  if (!document.getElementById("player-output-status")) return;
  playerOutputLatest = null;
  loadPlayerOutput();
  pageInterval(() => {
    if (document.visibilityState === "visible") loadPlayerOutput();
  }, 5000);
  document.getElementById("player-output-refresh")?.addEventListener("click", () => loadPlayerOutput());
  wirePlayerOutputTone();
  wirePlayerOutputSwitch();
  wirePlayerOutputOpenHome();
  wirePlayerOutputDACs();
  const restart = document.getElementById("player-output-restart");
  restart?.addEventListener("click", () => requestBridgeRestart(restart, document.getElementById("player-output-msg"),
    "If the bridge's player is playing, or holds a pause, the restart stops it, and it comes back stopped."));
}

// loadPlayerOutput fetches the status and paints it, unless a later paint
// overtook it.
async function loadPlayerOutput() {
  const seq = ++playerOutputSeq;
  const msg = document.getElementById("player-output-msg");
  try {
    const st = await API.get("/api/output/player");
    if (seq === playerOutputSeq) renderPlayerOutput(st);
  } catch (err) {
    if (seq === playerOutputSeq) showMsg(msg, "err", `Couldn't read the player: ${err.message}`);
  }
}

// renderPlayerOutput paints the status. A bridge where the player cannot run
// shows why and nothing else; one whose player block does not read shows
// what serve runs, and no control; a control the control plane owns is not
// offered: the switch panel, and the OpenHome switch inside it, where it
// owns the player's switch, which owns the OpenHome switch too, and the
// OpenHome switch alone where it owns that one alone. Every string goes in
// as text.
function renderPlayerOutput(st) {
  playerOutputLatest = st;
  const show = (id, on) => {
    const el = document.getElementById(id);
    if (el) el.hidden = !on;
  };
  const why = document.getElementById("player-output-why");
  if (why) {
    why.textContent = st.why || "";
    why.dataset.code = st.unavailable || "";
  }
  show("player-output-unavailable", !st.available);
  const shown = st.available || st.unavailable === "player_block_unreadable";
  show("player-output-status", shown);
  show("player-output-transports-panel", shown);
  show("player-output-switch-panel", st.available && !st.managed.enabled);
  show("player-output-openhome", !st.managed.openHome);
  show("player-output-dac-panel", st.available && !st.managed.device);
  show("player-output-tone-panel", st.available && Boolean(st.running.tone));
  if (!shown) {
    show("player-output-pending-panel", false);
    return;
  }
  renderPlayerOutputRunning(st.running);
  renderPlayerOutputTone(st.running);
  renderPlayerOutputTransports(st.transports);
  renderPlayerOutputConfigured(st.configured);
  renderPlayerOutputOpenHome(st.configured);
  // The note is a live region and the status is painted every five seconds:
  // its text is set only when it changes, so it is announced once.
  const note = document.getElementById("player-output-openhome-note");
  const noteText = playerOpenHomeNote(st.configured, st.running.started, st.pending);
  if (note) {
    if (note.textContent !== noteText) note.textContent = noteText;
    note.hidden = noteText === "";
  }
  renderPlayerOutputPending(st.pending);
}

// playerOutputText sets an element's text, by id.
function playerOutputText(id, text) {
  const el = document.getElementById(id);
  if (el) el.textContent = text;
}

// playerBindingText words a binding: its kind, model, serial's label, port
// and stream, each as the server gave it (the serial is its label alone).
function playerBindingText(kind, usbId, serialLabel, port, endpoint) {
  const parts = [];
  if (kind === "port") parts.push(`the port ${port}`);
  else if (kind === "uniqueModel") parts.push(`the model ${usbId}`);
  else parts.push(`the unit ${usbId}, ${serialLabel}`);
  parts.push(`(${PLAYER_BINDING_WORDS[kind] || kind})`);
  if (endpoint) parts.push(`on ${endpoint}`);
  return parts.join(" ");
}

// playerRateText words a PCM rate in kHz.
function playerRateText(hz) {
  return hz > 0 ? `${(hz / 1000).toLocaleString(undefined, { maximumFractionDigits: 3 })} kHz` : "—";
}

// playerDSDRateText words a native DSD rate (bits a second) by its family's
// name.
function playerDSDRateText(hz) {
  if (hz > 0 && hz % 44100 === 0) return `DSD${hz / 44100}`;
  if (hz > 0 && hz % 48000 === 0) return `DSD${hz / 48000} (48 kHz family)`;
  return `${hz} bit/s`;
}

// playerTimeText words seconds as m:ss.
function playerTimeText(seconds) {
  const s = Math.max(0, Math.floor(seconds || 0));
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, "0")}`;
}

// renderPlayerOutputRunning paints what serve runs: the player, its DAC, the
// track it plays and what the DAC receives.
function renderPlayerOutputRunning(run) {
  const words = { playing: "playing", paused: "paused", stopped: "stopped", unavailable: "not available" };
  let state;
  if (!run.started) {
    state = run.detail ? `Off. ${run.detail}` : "Off.";
  } else {
    state = `On, ${words[run.state] || run.state}`;
    if (run.transport && run.transport !== run.state) state += ` (${run.transport})`;
    state += ".";
    if (run.detail) state += ` ${run.detail}`;
    if (run.withheld && run.reason !== run.withheld) {
      state += " The config has changed since it started: it plays nothing until the bridge restarts.";
    }
    // The cause of the last play that failed, while no later one succeeded
    // (B676): the DAC another program holds, or the DAC's node this process
    // may not open, whose user and group, and the commands that fix it, the
    // doctor's line names.
    if (run.lastError === "device_busy") state += " Its last play found the DAC held by another program.";
    else if (run.lastError === "permission_denied") state += " Its last play was refused the DAC: the bridge's user may not open the DAC's node, which the audio group owns on most boxes. The checks on the Diagnostics page (bridge doctor) name the user and the group, and the commands that let it open the node.";
    // What serves, whatever the config says now: the Source on the LAN, or,
    // for one the bridge started with and that is not, the server's reason.
    // The surface follows the box's addresses itself, so no restart is
    // offered for it.
    if (run.openHome) state += " Its OpenHome source is on the LAN.";
    else if (run.openHomeDetail) state += ` ${run.openHomeDetail}`;
  }
  playerOutputText("player-output-state", state.trim());
  const stateEl = document.getElementById("player-output-state");
  if (stateEl) stateEl.dataset.reason = run.reason || "";

  const b = run.binding;
  const d = run.dac;
  let dac = "No DAC was bound when the bridge started.";
  if (b) {
    dac = `Bound to ${playerBindingText(b.kind, b.usbId, b.serialLabel, b.port, b.endpoint)}.`;
    if (d) {
      const name = d.name ? `${d.name} (${d.usbId})` : (d.usbId || "The DAC");
      if (d.state === "available") {
        dac = `${name}: available. ${dac}`;
      } else if (d.state) {
        dac = `${name}: not available (${d.state}): ${d.reason}. ${dac}`;
      } else {
        dac = `${d.reason}. ${dac}`;
      }
      if (d.stale) dac += " The box could not be read since: this is the last reading that worked.";
      if (d.maxPCMRate > 0) {
        dac += ` It takes PCM up to ${playerRateText(d.maxPCMRate)} at ${d.pcmBitDepths.join(", ")} bits`;
        dac += d.nativeDSDRates.length
          ? `, and native DSD at ${d.nativeDSDRates.map(playerDSDRateText).join(", ")} (${d.dsdFormats.join(", ")}).`
          : ", and no native DSD.";
      }
    }
  }
  playerOutputText("player-output-dac", dac);

  const tr = run.track;
  let track = "Nothing.";
  if (tr) {
    const title = tr.named ? (tr.title || tr.path.split("/").pop()) : `Queue entry ${tr.entry}`;
    track = title;
    if (tr.artist) track += ` · ${tr.artist}`;
    if (tr.album) track += ` · ${tr.album}`;
    if (tr.codec) {
      track += ` · ${tr.codec}, ${tr.bits}-bit, ${playerRateText(tr.rateHz)}, ${tr.channels} channels`;
    }
    track += tr.duration > 0
      ? ` · ${playerTimeText(tr.position)} of ${playerTimeText(tr.duration)}`
      : ` · ${playerTimeText(tr.position)}`;
  }
  playerOutputText("player-output-track", track);
  const trackEl = document.getElementById("player-output-track");
  if (trackEl) trackEl.title = tr && tr.named ? tr.path : "";

  const sig = run.signal;
  playerOutputText("player-output-signal", sig
    ? `${sig.format} at ${sig.transport === "pcm" ? playerRateText(sig.rateHz) : `${sig.rateHz} frames/s`}, ${sig.channels} channels, ${sig.validBits} valid bits (${sig.transport}; the stream is ${sig.state}).`
    : "Nothing: no stream is open.");
}

// renderPlayerOutputTransports paints each transport's row: whether it plays,
// and the three facts it rests on (what the DAC takes, what it is set to, the
// rates it plays at).
function renderPlayerOutputTransports(transports) {
  const body = document.getElementById("player-output-transports");
  if (!body) return;
  const names = { pcm: "PCM", dop: "DoP", native: "Native DSD", converted: "DSD converted to PCM" };
  body.replaceChildren();
  for (const t of transports) {
    const tr = document.createElement("tr");
    const name = document.createElement("td");
    name.textContent = names[t.kind] || t.kind;
    if (t.note) {
      const note = document.createElement("span");
      note.className = "hint";
      note.textContent = t.note;
      name.appendChild(note);
    }
    tr.appendChild(name);
    for (const text of [t.plays ? "yes" : "no", t.capable, t.mode, t.rates.length ? t.rates.join(", ") : "none"]) {
      const td = document.createElement("td");
      td.textContent = text;
      tr.appendChild(td);
    }
    body.appendChild(tr);
  }
}

// renderPlayerOutputConfigured paints what the config asks for, and the
// switch's word.
function renderPlayerOutputConfigured(conf) {
  const btn = document.getElementById("player-output-switch");
  if (btn) btn.textContent = conf.enabled ? "Turn off" : "Turn on";
  let text = conf.enabled ? "The config turns the player on." : "The config turns the player off.";
  if (conf.starts) text += " The bridge starts it when it starts.";
  else if (conf.reason) text += ` It does not start: ${conf.reason}.`;
  playerOutputText("player-output-configured", text);
  const b = conf.binding;
  playerOutputText("player-output-bound", b
    ? `The config binds ${playerBindingText(b.kind, b.usbId, b.serialLabel, b.port, b.endpoint)}.`
    : "The config binds no DAC yet.");
}

// renderPlayerOutputOpenHome paints the OpenHome switch (B612) from what the
// config asks for: the opt-in as it holds it, and what it does, by the name
// and port the status gives. renderPlayerOutput hides it where the control
// plane owns the opt-in; the switch panel around it is hidden where it owns
// the player's switch, which owns this one too. What serves now is the
// status line's (renderPlayerOutputRunning).
function renderPlayerOutputOpenHome(conf) {
  const btn = document.getElementById("player-output-openhome-switch");
  if (btn) btn.textContent = conf.openHome ? "Turn off" : "Turn on";
  const port = conf.openHomePort > 0 ? `TCP port ${conf.openHomePort}` : "a TCP port chosen for each address";
  playerOutputText("player-output-openhome-about",
    `The bridge advertises the player on the LAN as an OpenHome renderer named ${conf.openHomeName}, which the 1-bit app lists and casts to. ` +
    `Like DLNA, it asks for no sign-in: any device on the LAN can find it and play to it. It uses UDP port 1900 and ${port}.`);
  playerOutputText("player-output-openhome-configured", conf.openHome
    ? "The config lets the 1-bit app cast to this player."
    : "The config keeps the player off the LAN for the 1-bit app.");
}

// playerOpenHomeNote is the note under the OpenHome switch while the config
// asks for what does not run yet, "" for none: the opt-in on with the player
// off (conf, the configured player; started, a player serve runs), with the
// player switch's own restart line when it waits for one; otherwise an
// opt-in that waits for a restart, in the server's words, beside the
// pending list's supervision-aware restart. A steady state has no note.
function playerOpenHomeNote(conf, started, pending) {
  const waiting = (change) => pending.find((p) => p.change === change);
  if (conf.openHome && !(conf.enabled && started)) {
    const playerSwitch = waiting("start") || waiting("stop");
    const note = `Saved. The 1-bit app can cast to ${conf.openHomeName} once the player is on.`;
    return playerSwitch ? `${note} ${playerSwitch.text}` : note;
  }
  const optIn = waiting("openHome");
  return optIn ? optIn.text : "";
}

// renderPlayerOutputPending lists what waits for the next start, in the
// server's own words, with the restart beside it.
function renderPlayerOutputPending(pending) {
  const panel = document.getElementById("player-output-pending-panel");
  const list = document.getElementById("player-output-pending");
  if (!panel || !list) return;
  list.replaceChildren();
  for (const p of pending) {
    const li = document.createElement("li");
    li.dataset.change = p.change;
    li.textContent = p.text;
    list.appendChild(li);
  }
  panel.hidden = pending.length === 0;
}

// playerOutputPost sends one of the page's writes. The server refuses a write
// that would stop what the player plays or holds paused now, in its config
// turn and with nothing saved (would_interrupt), in words that say what it
// stops; the page asks the operator in those words, and sends the write again
// with their go-ahead (interrupt). The page never decides from its last status
// whether a write stops anything: a controller can start a play after it. It
// answers the server's answer, or null for a write the operator called off.
async function playerOutputPost(path, body) {
  try {
    return await API.post(path, body);
  } catch (err) {
    if (err.code !== "would_interrupt") throw err;
    if (!confirm(`${err.message}\n\nGo ahead?`)) return null;
    return await API.post(path, { ...body, interrupt: true });
  }
}

// showPlayerOutputKept says a write the operator called off saved nothing.
function showPlayerOutputKept(msg) {
  showMsg(msg, "ok", "Not saved: nothing changed.");
}

// showPlayerOutputChange says what a write did, in the server's words: saved
// for the next start, whether it stopped what played, and what waits; or
// nothing to save. A change that waits for a restart marks the console's
// pending restart, so Settings offers it too.
function showPlayerOutputChange(msg, r) {
  if (!r) return;
  const pending = (r.player && r.player.pending) || [];
  if (r.status === "unchanged") {
    showMsg(msg, "ok", "Nothing to save: the config says that already.");
  } else {
    let text = "Saved.";
    if (r.interrupted) text += " Playback stopped.";
    text += pending.length ? ` ${pending.map((p) => p.text).join(" ")}` : " Nothing waits for a restart.";
    showMsg(msg, r.interrupted || pending.length ? "warn" : "ok", text);
    if (pending.length) markRestartPending(true);
  }
  if (r.player) {
    playerOutputSeq++;
    renderPlayerOutput(r.player);
  }
}

// wirePlayerOutputSwitch arms the switch: it turns the player on or off in
// the config, the server asking first when that stops what plays
// (playerOutputPost).
function wirePlayerOutputSwitch() {
  const btn = document.getElementById("player-output-switch");
  const msg = document.getElementById("player-output-msg");
  if (!btn) return;
  btn.addEventListener("click", async () => {
    const st = playerOutputLatest;
    if (!st || !st.available) return;
    const on = !st.configured.enabled;
    setDisabled(btn, true);
    try {
      const r = await playerOutputPost("/api/output/player/enabled", { enabled: on });
      if (r) showPlayerOutputChange(msg, r);
      else showPlayerOutputKept(msg);
    } catch (err) {
      showMsg(msg, "err", `Save failed: ${err.message}`);
    } finally {
      setDisabled(btn, false);
    }
  });
}

// wirePlayerOutputOpenHome arms the OpenHome switch: it turns the opt-in on or
// off in the config. It goes through API.post and never playerOutputPost: the
// switch stops nothing the player plays, so the server never answers it
// would_interrupt, and its route takes no go-ahead. It asks nothing of its
// own either: a port another listener binds is the server's refusal, in its
// words. A click dispatched to it while the control plane owns the opt-in
// sends nothing, as a tray's managed row sends nothing.
function wirePlayerOutputOpenHome() {
  const btn = document.getElementById("player-output-openhome-switch");
  const msg = document.getElementById("player-output-msg");
  if (!btn) return;
  btn.addEventListener("click", async () => {
    const st = playerOutputLatest;
    if (!st || !st.available || st.managed.openHome) return;
    const on = !st.configured.openHome;
    setDisabled(btn, true);
    try {
      showPlayerOutputChange(msg, await API.post("/api/output/player/openhome", { openhome: on }));
    } catch (err) {
      showMsg(msg, "err", `Save failed: ${err.message}`);
    } finally {
      setDisabled(btn, false);
    }
  });
}

// wirePlayerOutputDACs arms the DAC list and its choice: Find DACs lists the
// box's cards, and Use this DAC sends the token of the one picked and the
// kind of binding, the server asking first when the choice stops what plays
// (playerOutputPost). A list the box no longer answers for is refused, and
// the page asks for a new one.
function wirePlayerOutputDACs() {
  const find = document.getElementById("player-output-list");
  const use = document.getElementById("player-output-use");
  const msg = document.getElementById("player-output-dac-msg");
  if (!find || !use) return;
  find.addEventListener("click", async () => {
    setDisabled(find, true);
    try {
      renderPlayerOutputDACs(await API.get("/api/output/player/dacs"));
    } catch (err) {
      showMsg(msg, "err", `Couldn't list the DACs: ${err.message}`);
    } finally {
      setDisabled(find, false);
    }
  });
  use.addEventListener("click", async () => {
    const picked = document.querySelector('input[name="player-output-dac"]:checked');
    const kind = document.getElementById("player-output-kind")?.value;
    if (!picked || !kind) {
      showMsg(msg, "warn", "Choose a DAC in the list first.");
      return;
    }
    setDisabled(use, true);
    try {
      const r = await playerOutputPost("/api/output/player/dac", { selection: picked.value, binding: kind });
      if (r) showPlayerOutputChange(msg, r);
      else showPlayerOutputKept(msg);
    } catch (err) {
      if (err.code === "stale_selection") {
        document.getElementById("player-output-dacs")?.replaceChildren();
        const choose = document.getElementById("player-output-choose");
        if (choose) choose.hidden = true;
      }
      showMsg(msg, "err", `Save failed: ${err.message}`);
    } finally {
      setDisabled(use, false);
    }
  });
}

// renderPlayerOutputDACs paints the box's cards: one row per playback
// stream, a radio for each that can be bound, and why for one that cannot.
// Picking a row offers its kinds of binding, the server's proposal first.
function renderPlayerOutputDACs(list) {
  const host = document.getElementById("player-output-dacs");
  const choose = document.getElementById("player-output-choose");
  const kinds = document.getElementById("player-output-kind");
  const msg = document.getElementById("player-output-dac-msg");
  if (!host || !choose || !kinds) return;
  host.replaceChildren();
  choose.hidden = true;
  if (!list.read) {
    showMsg(msg, "err", `The box's sound cards could not be read: ${list.problem}`);
    return;
  }
  if (!list.cards.length) {
    showMsg(msg, "warn", "This box has no sound card.");
    return;
  }
  showMsg(msg, "ok", "Pick the DAC, then how to bind it.");
  const table = document.createElement("table");
  table.className = "rows";
  const head = document.createElement("tr");
  for (const h of ["", "Card", "DAC", "Serial", "Port", "Stream", ""]) {
    const th = document.createElement("th");
    th.scope = "col";
    th.textContent = h;
    head.appendChild(th);
  }
  const thead = document.createElement("thead");
  thead.appendChild(head);
  table.appendChild(thead);
  const body = document.createElement("tbody");
  const offer = (c) => {
    kinds.replaceChildren();
    for (const k of c.kinds) {
      const opt = document.createElement("option");
      opt.value = k.kind;
      opt.textContent = k.available ? PLAYER_BINDING_WORDS[k.kind] || k.kind : `${PLAYER_BINDING_WORDS[k.kind] || k.kind}: not now (${k.why})`;
      opt.disabled = !k.available;
      opt.selected = k.kind === c.recommended;
      kinds.appendChild(opt);
    }
    choose.hidden = false;
  };
  list.cards.forEach((c, i) => {
    const tr = document.createElement("tr");
    const pick = document.createElement("td");
    if (c.selection) {
      const radio = document.createElement("input");
      radio.type = "radio";
      radio.name = "player-output-dac";
      radio.value = c.selection;
      radio.id = `player-output-dac-${i}`;
      radio.setAttribute("aria-label", `Card ${c.card}, ${c.name || c.id}, ${c.endpoint}`);
      radio.addEventListener("change", () => offer(c));
      pick.appendChild(radio);
    }
    tr.appendChild(pick);
    const now = c.running ? "the player plays it" : c.configured ? "the config names it" : "";
    for (const text of [String(c.card), [c.name || c.id, c.usbId].filter(Boolean).join(" · "), c.serialLabel, c.port, c.endpoint, c.why || now]) {
      const td = document.createElement("td");
      td.textContent = text || "";
      tr.appendChild(td);
    }
    body.appendChild(tr);
  });
  table.appendChild(body);
  host.appendChild(table);
}

// ---- The Player page's test tone (B601) ----

// PLAYER_TONE_WORDS words each word a test tone is refused or ends with: the
// console's view's (the player not running, sounding or busy; its output
// withheld, unknown or unavailable; a release never confirmed) and the player
// backend's. cmd/bridge's TestEveryToneWordIsWorded holds every word to a
// sentence here. A refused open's cause is PLAYER_TONE_LAST_ERRORS'.
const PLAYER_TONE_WORDS = {
  player_not_running: "The player is not running, so it has no DAC to play the tone on.",
  player_sounding: "The player is playing, or holds a pause: stop it from the 1-bit app, or the controller that plays it, first.",
  player_busy: "The player is busy with its DAC (letting go of it, or held for maintenance): try again in a moment.",
  withheld: "The player's output is withheld: the config turns it off, or names another DAC than the one it started with.",
  output_unknown: "The player has not heard yet whether its DAC is there.",
  output_unavailable: "The player's DAC is not available.",
  output_changed: "The player's DAC changed (unplugged and plugged in again, or another in its place): play the tone again.",
  snapshot_stale: "The box could not be read just now, so the player cannot vouch for its DAC: try again in a moment.",
  release_unconfirmed: "The DAC's last release was never confirmed, so nothing opens it until it is, or until the bridge restarts.",
  level_refused: "The level is a number from -90 to -30 dBFS.",
  length_refused: "The tone lasts from 1 to 30 seconds.",
  serve_stopping: "The bridge is stopping.",
  probe_running: "The player is checking what its DAC takes: try again in a moment.",
  choice_write: "A DSD choice for the DAC is being saved: try again in a moment.",
  start_waiting: "The player is about to play.",
  session_holds: "The player holds its DAC.",
  tone_playing: "A test tone is playing already: stop it first, or wait for its end.",
  check_running: "The player's DSD check is playing on the DAC: try again once it ends.",
  request_ended: "The tone's request ended, and the tone with it.",
  played: "The tone played to its end.",
  preempted: "The player started to play, and the tone stopped.",
  output_gone: "The DAC went away during the tone.",
  device_error: "The DAC failed during the tone.",
  wrong_device: "The DAC the player opened is not the one it is bound to, so the tone did not play.",
  not_located: "The player's DAC could not be found on the box.",
  open_refused: "The DAC did not open for the tone.",
  no_format: "The DAC takes none of the tone's formats: 48 or 44.1 kHz, at 24 or 16 bits.",
  failed: "The tone failed: the bridge's log says why.",
  stop_unconfirmed: "The tone was stopped, and the DAC has not confirmed that it let go: nothing else opens the DAC until it does.",
};

// PLAYER_TONE_LAST_ERRORS words a refused open's cause: the tone's own
// lastError (running.tone.lastError, and the tone's answer), never the
// player's last play attempt, which renderPlayerOutputRunning words.
const PLAYER_TONE_LAST_ERRORS = {
  device_busy: "Another program holds the DAC.",
  permission_denied: "The bridge's user may not open the DAC's node: the checks on the Diagnostics page (bridge doctor) name the user, the group and the commands that let it.",
};

// PLAYER_TONE_STATES words each state of the tone the status reads
// (running.tone.state) but idle, whose line is how the last tone ended.
const PLAYER_TONE_STATES = {
  playing: "A test tone is playing",
  stopping: "A test tone was stopped, and the DAC is letting go of it.",
  stop_unconfirmed: "A test tone was stopped, and the DAC has not confirmed that it let go: nothing else opens the DAC until it does.",
  release_unconfirmed: "A test tone's DAC did not close cleanly, so nothing opens the DAC until the bridge restarts.",
};

// playerTone is the page's own test tone: the controller of its request
// while it is out, which Stop, the page's scope and its leaving abort; a
// Stop's confirmation running, and the count that lets a later Play or Stop
// end an earlier one; and whether the tone's line holds what the next status
// must say again (renderPlayerOutputTone): a tone that was not idle, or a stop
// not confirmed; and whether it holds a refused Play's words, which a status
// still reading the tone before it leaves as they are.
const playerTone = { controller: null, confirming: false, stopSeq: 0, busyShown: false, refusalShown: false };

// playerToneFormatText words what the kernel committed for a tone, as it
// plays or played, "" before an open did.
function playerToneFormatText(format, rateHz, validBits, verb) {
  return format ? ` It ${verb} as ${format} at ${playerRateText(rateHz)}, ${validBits} valid bits.` : "";
}

// playerToneEndText words how a tone ended, or why it was refused, and a
// refused open's cause.
function playerToneEndText(outcome, lastError) {
  let text = PLAYER_TONE_WORDS[outcome] || `The tone ended: ${outcome}.`;
  if (lastError) text += ` ${PLAYER_TONE_LAST_ERRORS[lastError] || lastError}`;
  return text;
}

// playerToneStatusText words the tone as the status reads it: a playing one
// with its level, length and format; another state that is not idle by its
// words; an idle one by how the last tone ended, "" before one ended.
function playerToneStatusText(tone) {
  if (tone.state === "playing") {
    return `${PLAYER_TONE_STATES.playing} at ${tone.levelDBFS} dBFS for ${tone.seconds} seconds.` +
      playerToneFormatText(tone.format, tone.rateHz, tone.validBits, "plays");
  }
  if (PLAYER_TONE_STATES[tone.state]) return PLAYER_TONE_STATES[tone.state];
  if (!tone.outcome) return "";
  return playerToneEndText(tone.outcome, tone.lastError) + playerToneFormatText(tone.format, tone.rateHz, tone.validBits, "played");
}

// showPlayerToneLine sets the tone's line, a live region, only where its
// words or its kind change, so a repaint every five seconds announces
// nothing new.
function showPlayerToneLine(kind, text) {
  const line = document.getElementById("player-output-tone-msg");
  if (!line) return;
  if (line.textContent !== text) line.textContent = text;
  const cls = `status ${kind}`;
  if (line.className !== cls) line.className = cls;
}

// renderPlayerOutputTone paints the tone's line from the running player's
// tone (running.tone, whose panel renderPlayerOutput shows while it is there
// and the page's controls apply) while the page has no tone of its own out
// and no Stop's confirmation running: a tone that is not idle (another
// page's, or one still letting go of the DAC), then, once it is idle again,
// how it ended, and on a line still empty how the last tone ended; an idle
// tone otherwise leaves the line as the page last set it. A refused Play's
// words stand while the status still reads the tone before it: only a tone
// read idle, playing or release_unconfirmed ends that (refusalShown).
function renderPlayerOutputTone(run) {
  const tone = run.tone;
  if (!tone || playerTone.controller || playerTone.confirming) return;
  if (["idle", "playing", "release_unconfirmed"].includes(tone.state)) playerTone.refusalShown = false;
  if (playerTone.refusalShown) return;
  const line = document.getElementById("player-output-tone-msg");
  const busy = tone.state !== "idle";
  if (busy || playerTone.busyShown || (line && !line.textContent)) {
    showPlayerToneLine(busy && tone.state !== "playing" ? "warn" : "ok", playerToneStatusText(tone));
  }
  playerTone.busyShown = busy;
}

// wirePlayerOutputTone arms the test tone. Play posts
// POST /api/output/player/tone through API.post with a signal of the tone's
// own, and the request lasts as long as the tone: its answer is how the tone
// ended, or why it was refused, in the page's own words. Stop aborts that
// request, which ends the tone on the server, and posts nothing: no route
// stops a tone. A navigation inside the console ends it as it begins, as Stop
// does (pageLeaving): the page's scope ends only once the next page is in,
// which a stalled fetch can hold back, and aborts what is left then. The
// page's being hidden (pagehide: a full navigation, a closed tab, the
// back/forward cache) ends it too, and a page the cache shows again says
// nothing of a tone before it has read the status (pageshow). Play is
// disabled only while the page's own tone is out: a tone another page plays
// is the server's refusal (tone_playing), never the page's guess.
function wirePlayerOutputTone() {
  const play = document.getElementById("player-output-tone-play");
  const stop = document.getElementById("player-output-tone-stop");
  const level = document.getElementById("player-output-tone-level");
  const seconds = document.getElementById("player-output-tone-seconds");
  if (!play || !stop || !level || !seconds) return;
  const scope = pageSignal();
  scope.addEventListener("abort", () => playerTone.controller?.abort(), { once: true });
  pageLeaving.addEventListener("leave", () => stopPlayerTone(scope), { signal: scope });
  window.addEventListener("pagehide", hidePlayerTone, { signal: scope });
  window.addEventListener("pageshow", (e) => {
    if (e.persisted) showPlayerToneAgain(play, stop);
  }, { signal: scope });
  playerTone.controller = null;
  playerTone.confirming = false;
  playerTone.busyShown = false;
  playerTone.refusalShown = false;
  play.addEventListener("click", async () => {
    const st = playerOutputLatest;
    if (!st || !st.available || playerTone.controller) return;
    const controller = new AbortController();
    playerTone.controller = controller;
    playerTone.stopSeq++;
    playerTone.confirming = false;
    // What the line said of an earlier tone is no longer the status's to say
    // again: this tone's own words win.
    playerTone.busyShown = false;
    playerTone.refusalShown = false;
    // A status read before the tone starts, or while it plays, would paint
    // over what the page says of it once it answers: the tone's start, and
    // its result below, end every read still out (playerOutputSeq).
    playerOutputSeq++;
    setDisabled(play, true);
    setDisabled(stop, false);
    const body = { level: Number(level.value), seconds: Number(seconds.value) };
    showPlayerToneLine("ok", `Playing a 1 kHz tone at ${body.level} dBFS for ${body.seconds} seconds.`);
    try {
      const r = await API.post("/api/output/player/tone", body, controller.signal);
      if (!scope.aborted) {
        playerOutputSeq++;
        showPlayerToneLine(r.outcome === "played" ? "ok" : "warn",
          playerToneEndText(r.outcome, r.lastError) + playerToneFormatText(r.format, r.rateHz, r.validBits, "played"));
        // A stop the DAC has not confirmed is the next status's to say again,
        // so the warning gives way once the DAC closes.
        playerTone.busyShown = r.outcome === "stop_unconfirmed";
      }
    } catch (err) {
      // An abort is Stop's, whose confirmation says what followed, or the
      // page's own going: nothing to say for it here.
      if (!controller.signal.aborted && !scope.aborted) {
        playerOutputSeq++;
        showPlayerToneLine("err", err.status === 409
          ? `The tone did not play: ${PLAYER_TONE_WORDS[err.code] || err.message}`
          : `The tone did not play: ${err.message}`);
        // A refusal stands while the status still reads the tone before it.
        playerTone.refusalShown = err.status === 409;
      }
    } finally {
      if (playerTone.controller === controller) playerTone.controller = null;
      if (!scope.aborted) {
        setDisabled(stop, true);
        setDisabled(play, false);
      }
    }
  });
  stop.addEventListener("click", () => stopPlayerTone(scope));
}

// stopPlayerTone ends the page's own tone as Stop does: it aborts the tone's
// request, which ends the tone on the server, and confirms the stop from the
// status (confirmPlayerToneStop). Nothing while the page has no tone out.
function stopPlayerTone(scope) {
  const controller = playerTone.controller;
  if (!controller) return;
  controller.abort();
  confirmPlayerToneStop(scope);
}

// hidePlayerTone is the page's being hidden (pagehide): it ends the page's
// tone and a Stop's confirmation, which a hidden page's timers do not run and
// which, resumed by the back/forward cache, would speak of a stop long past,
// and leaves the tone's line for the status to say again (busyShown).
function hidePlayerTone() {
  playerTone.controller?.abort();
  playerTone.stopSeq++;
  playerTone.confirming = false;
  playerTone.busyShown = true;
  playerTone.refusalShown = false;
}

// showPlayerToneAgain is a page the back/forward cache shows again (pageshow,
// persisted), on the DOM and with the listeners it had: what its tone's line
// said before the page was hidden may no longer hold, so the line is emptied,
// the controls are those of a page with no tone out (its tone was ended as
// it was hidden), a Stop's confirmation still out is ended, and the status
// is read at once, whose tone renderPlayerOutputTone then says whatever its
// state, idle included (busyShown).
function showPlayerToneAgain(play, stop) {
  playerTone.controller?.abort();
  playerTone.controller = null;
  playerTone.stopSeq++;
  playerTone.confirming = false;
  playerTone.busyShown = true;
  playerTone.refusalShown = false;
  showPlayerToneLine("ok", "");
  setDisabled(stop, true);
  setDisabled(play, false);
  loadPlayerOutput();
}

// confirmPlayerToneStop reads the status at once and every 250 ms while the
// tone reads playing or stopping, for at most three seconds (the backend's
// two-second wait for the node's close, and one more), each read bounded by
// what is left of them: an abort reaches the server only as its connection
// closes, which the page cannot see. It says the stop was confirmed once the
// tone reads anything else, and past the three seconds that it was not, never
// that it was, by the last tone a read answered: a read that failed, or was
// cut off at the three seconds, keeps the tone read before it, and one that
// answered replaces it, with none where no tone runs. A stop not confirmed,
// past the three seconds or read so (a tone neither idle, playing nor
// stopping: stop_unconfirmed), leaves its line for the next status to say
// again (busyShown), so the warning gives way once the DAC closes. A later Play
// or Stop ends it, and so do the page's going (scope) and its being hidden;
// a read it made paints only while it stands (current).
async function confirmPlayerToneStop(scope) {
  const seq = ++playerTone.stopSeq;
  playerTone.confirming = true;
  playerTone.refusalShown = false;
  const deadline = Date.now() + 3000;
  const current = () => seq === playerTone.stopSeq && !scope.aborted;
  showPlayerToneLine("ok", "Stopping the tone…");
  let tone = null;
  let answered = false;
  for (;;) {
    const st = await readPlayerOutputForTone(scope, deadline - Date.now(), current);
    if (!current()) return;
    const t = st && st.available && st.running ? st.running.tone : null;
    if (st) tone = t;
    answered = answered || Boolean(st);
    const state = t ? t.state : "";
    if (t && state !== "playing" && state !== "stopping") {
      playerTone.confirming = false;
      playerTone.busyShown = state !== "idle";
      if (state === "idle") showPlayerToneLine("ok", "The tone stopped.");
      else showPlayerToneLine("warn", playerToneStatusText(t));
      return;
    }
    if (Date.now() >= deadline) break;
    await new Promise((resolve) => setTimeout(resolve, 250));
    if (!current()) return;
    if (Date.now() >= deadline) break;
  }
  playerTone.confirming = false;
  playerTone.busyShown = true;
  let text = "The stop is not confirmed: the bridge's status could not be read.";
  if (tone) text = `The stop is not confirmed: three seconds on, the bridge still reads the tone as ${tone.state}.`;
  else if (answered) text = "The stop is not confirmed: the bridge's player is not running, and its status says nothing of the tone.";
  showPlayerToneLine("warn", text);
}

// readPlayerOutputForTone reads the status for a Stop's confirmation within
// ms and the page's scope, a read past either answering null as one that
// failed does, and paints it only while the confirmation stands (current)
// and no later paint overtook it; null where it could not be read.
async function readPlayerOutputForTone(scope, ms, current) {
  const seq = ++playerOutputSeq;
  const bound = new AbortController();
  const end = () => bound.abort();
  const timer = setTimeout(end, Math.max(0, ms));
  scope.addEventListener("abort", end, { once: true });
  try {
    const st = await API.get("/api/output/player", bound.signal);
    if (current() && seq === playerOutputSeq) renderPlayerOutput(st);
    return st;
  } catch {
    return null;
  } finally {
    clearTimeout(timer);
    scope.removeEventListener("abort", end);
  }
}

async function loadDiagnostics() {
  try {
    applyDiagnostics(await API.get("/api/diagnostics"));
  } catch (err) {
    // Surface it rather than leaving every row on its em-dash
    // placeholder, which is indistinguishable from "nothing measured".
    setDiagText("diag-uptime", `unavailable: ${err.message}`);
  }
}

// wireDatabaseCompact arms the Compact button. Scoped to pageSignal() so a
// boosted navigation away does not leave a second listener behind.
function wireDatabaseCompact() {
  const btn = document.getElementById("db-compact-btn");
  const status = document.getElementById("db-compact-status");
  if (!btn) return;
  btn.addEventListener("click", async () => {
    // Re-check rather than trusting `disabled`: a programmatic click
    // walks straight past the attribute.
    if (btn.dataset.busy === "1") return;
    btn.dataset.busy = "1";
    setDisabled(btn, true);
    const previous = btn.textContent;
    btn.textContent = "Compacting…";
    if (status) status.textContent = "";
    try {
      const res = await API.post("/api/database/compact", {});
      const reclaimed = Number(res.reclaimedBytes) || 0;
      if (status) {
        if (res.checkpointBusy) {
          // The vacuum ran; a reader still held the old WAL snapshot, so
          // the file has not shrunk yet. Saying "reclaimed 0" without
          // this reads as a broken button.
          status.textContent = "Compacted, but a reader still held the old snapshot — "
            + "the space is returned once that clears. Re-run to confirm.";
        } else if (reclaimed > 0) {
          status.textContent = `Reclaimed ${formatBytes(reclaimed)}.`;
        } else {
          status.textContent = "Nothing to reclaim.";
        }
      }
      loadDiagnostics();
    } catch (err) {
      if (status) status.textContent = "Compaction failed: " + err.message;
    } finally {
      btn.dataset.busy = "";
      setDisabled(btn, false);
      btn.textContent = previous;
    }
  }, { signal: pageSignal() });
}

function initDiagnostics() {
  wireDatabaseCompact();
  // Actually STOP the interval while the tab is hidden, rather than only
  // refreshing on return. The first version of this carried a comment
  // saying it paused and did not: the timer kept firing every 5s in the
  // background, which is the whole cost the comment claimed to avoid.
  let timer = null;
  const start = () => {
    if (timer === null) timer = setInterval(loadDiagnostics, DIAGNOSTICS_POLL_MS);
  };
  const stop = () => {
    if (timer !== null) {
      clearInterval(timer);
      timer = null;
    }
  };

  loadDiagnostics();
  start();

  // Preflight is click-driven and never polled — the checks stat the
  // filesystem and may exec sox / fpcalc.
  const doctorBtn = document.getElementById("doctor-run");
  if (doctorBtn) doctorBtn.addEventListener("click", runDoctor);

  // Log export. Status is fetched once on load, not polled: whether a log
  // file exists is a property of how this bridge was STARTED, so it cannot
  // change while the page is open.
  initLogExport();

  document.addEventListener("visibilitychange", () => {
    if (document.hidden) {
      stop();
      return;
    }
    // Repaint immediately on return so the operator doesn't stare at
    // values frozen from before the tab was backgrounded.
    loadDiagnostics();
    start();
  }, { signal: pageSignal() });
  window.addEventListener("pagehide", stop, { signal: pageSignal() });
  // Under partial-boost, leaving Diagnostics is not a page load, so the
  // 5 s poll would keep firing in the background. Stop it when the page
  // scope is torn down. (On a full load the interval dies with the page.)
  pageSignal().addEventListener("abort", stop, { once: true });
}

// --- boot ---

// ---- Listening history page ----
//
// Telemetry only. Playlists and favorites used to share this page with
// it, duplicating the player's own Playlists and Favorites views; they
// consolidated into Browse, taking their provenance and unresolved-member
// detail with them (see handlers_player_collections.go). What stayed is
// the one thing that was never anywhere else.

// History paging cursor state (module-scoped for the "Load more" button).
let historyCursor = 0;
let historyLoading = false;
// The device prefix the table is filtered to, "" for every device. Also
// module-scoped: "Load more" has to keep paging the SAME filter, and
// re-reading the select at click time would page a filter the operator
// changed mid-scroll.
let historyDevice = "";

function initHistory() {
  const root = document.getElementById("history-events-body");
  if (!root) return;

  attachFeatureTray(document.querySelector(".page.history .page-head"), {
    title: "Listening history",
    blurb: "Recording is a per-device switch in the 1-bit app, not a bridge " +
      "setting — each paired device decides whether to send its plays here.",
    rows: [
      {
        type: "note",
        text: "There is deliberately no server-side kill switch: every paired " +
          "device is yours, each already chooses for itself under Edit Bridge → " +
          "Sync & History, and a gate here would only shadow that choice. To " +
          "stop a device reporting, turn it off on the device — or unpair it.",
      },
      {
        field: "smartPlaylistsEnabled", type: "switch", label: "Build smart mixes from this history",
        hint: "Heavy Rotation, Forgotten Favorites and the rest are generated " +
          "from these plays. Off means the history is still recorded, just not used.",
      },
    ],
    link: { href: "/devices", text: "Paired devices →" },
  });

  loadHistorySummary();
  loadHistoryDeviceFilter();
  historyCursor = 0;
  historyDevice = "";
  loadHistoryEvents(true);

  document.querySelectorAll(".export-history").forEach((btn) => {
    btn.addEventListener("click", () => {
      const q = new URLSearchParams({ format: btn.dataset.format });
      // The export follows the table's filter. An "Export" beside a
      // table showing one device that silently wrote every device's
      // plays would be the wrong file with the right name.
      if (historyDevice) q.set("device", historyDevice);
      globalThis.location = `/api/history/export?${q.toString()}`;
    });
  });
  const sel = document.getElementById("history-device");
  if (sel) {
    sel.addEventListener("change", () => {
      historyDevice = sel.value || "";
      historyCursor = 0;
      loadHistoryEvents(true);
    });
  }
  const moreBtn = document.getElementById("history-load-more");
  if (moreBtn) moreBtn.addEventListener("click", () => loadHistoryEvents(false));
}

// loadDeviceNames maps a redacted device-token prefix to the device's
// name, from the registrations /api/devices already returns.
//
// Failure is non-fatal and returns an empty map: the caller falls back to
// the prefix, which is exactly the pre-existing display. A device list
// that fails to load must not take the history table down with it.
async function loadDeviceNames() {
  try {
    const d = await API.get("/api/devices");
    const out = new Map();
    for (const dev of d?.devices || []) {
      if (dev.deviceTokenPrefix && dev.deviceName) out.set(dev.deviceTokenPrefix, dev.deviceName);
    }
    return out;
  } catch {
    return new Map();
  }
}

// loadHistoryDeviceFilter fills the per-device dropdown.
//
// GET /api/history/events has accepted a `device` prefix since it
// shipped and the console never offered one, so "what has the study
// speaker been playing?" was answerable by the API and not by the page.
//
// A roster that fails to load leaves the select with its "All devices"
// option, which is the unfiltered view the page opens on anyway.
async function loadHistoryDeviceFilter() {
  const sel = document.getElementById("history-device");
  if (!sel) return;
  const names = await loadDeviceNames();
  for (const [prefix, name] of names) {
    const opt = document.createElement("option");
    opt.value = prefix;
    opt.textContent = name;
    opt.title = prefix;
    sel.appendChild(opt);
  }
  // Nothing to choose between: one device (or none) makes the control a
  // decoration that implies a comparison the data can't offer.
  sel.parentElement.hidden = names.size < 2;
}

async function loadHistorySummary() {
  try {
    const data = await API.get("/api/history");
    setText("history-total", (data.totalEvents || 0).toLocaleString());
    renderHistogram("history-codecs", data.codecs);
    renderHistogram("history-routes", data.routes);
    renderHistogram("history-top", data.topTracks, true);
    // The tiles are the same three histograms' leading buckets, read as
    // sentences. No extra query: every number here is already in the
    // response the histograms below are drawn from, so the summary
    // cannot disagree with the detail under it.
    fillHistoryLeader("history-top-track", data.topTracks, data.totalEvents, true);
    fillHistoryLeader("history-top-route", data.routes, data.totalEvents, false);
    fillHistoryLeader("history-top-codec", data.codecs, data.totalEvents, false);
  } catch (err) {
    setText("history-total", "—");
    console.warn("history summary:", err);
  }
}

// fillHistoryLeader writes one tile: the biggest bucket's label, with its
// share of all plays underneath.
//
// Share is of TOTAL events, not of the histogram's own sum: the codec and
// route histograms only cover events that reported one, so a percentage
// of their own total would read as "78% of plays" while meaning "78% of
// the plays that said".
// historyTrackLabel renders a top-tracks row the way a person would name
// it: "Title · Artist". The path is what the table stores, so before the
// /api/history join landed this panel listed bare filenames — the most
// human view in the console was the least readable one.
//
// Falls back to the basename when the row carries no title, which is the
// honest answer for a play of a file that has since been deleted or
// renamed: the play happened, the catalog can no longer name it.
function historyTrackLabel(b) {
  if (!b) return "(unknown)";
  const title = (b.title || "").trim();
  const artist = (b.artist || "").trim();
  if (title && artist) return `${title} · ${artist}`;
  if (title) return title;
  return (b.label || "").split("/").pop() || "(unknown)";
}

function fillHistoryLeader(id, buckets, total, basename) {
  const el = document.getElementById(id);
  const foot = document.getElementById(`${id}-foot`);
  const top = (buckets || [])[0];
  if (!el) return;
  if (!top) {
    el.textContent = "—";
    if (foot) foot.textContent = "no plays recorded yet";
    return;
  }
  const label = basename ? historyTrackLabel(top) : top.label;
  el.textContent = label || "(unknown)";
  el.title = top.label || "";
  if (!foot) return;
  const share = total > 0 ? Math.round((top.count / total) * 100) : 0;
  foot.textContent = `${top.count.toLocaleString()} plays · ${share}% of all`;
}

function renderHistogram(id, buckets, basename) {
  const el = document.getElementById(id);
  if (!el) return;
  const rows = buckets || [];
  if (rows.length === 0) {
    el.innerHTML = `<li class="muted">No data yet.</li>`;
    return;
  }
  const max = Math.max(...rows.map((b) => b.count), 1);
  el.innerHTML = rows.slice(0, 12).map((b) => {
    let label = b.label || "(unknown)";
    if (basename) label = historyTrackLabel(b);
    const pct = Math.round((b.count / max) * 100);
    return `<li title="${escapeHTML(b.label || "")}">
      <span class="histogram-bar" style="width:${pct}%"></span>
      <span class="histogram-label">${escapeHTML(label)}</span>
      <span class="histogram-count">${b.count}</span>
    </li>`;
  }).join("");
}

async function loadHistoryEvents(reset) {
  const body = document.getElementById("history-events-body");
  const moreBtn = document.getElementById("history-load-more");
  if (!body || historyLoading) return;
  historyLoading = true;
  try {
    const q = new URLSearchParams({ limit: "50" });
    if (historyDevice) q.set("device", historyDevice);
    if (!reset && historyCursor > 0) q.set("after", String(historyCursor));
    const data = await API.get(`/api/history/events?${q.toString()}`);
    const events = data.events || [];
    const rowsHTML = events.map((e) => `
      <tr>
        <td data-label="When">${e.startedAt ? formatTimeAgo(new Date(e.startedAt)) : "—"}</td>
        <td data-label="Track"><code>${escapeHTML((e.path || "").split("/").pop())}</code></td>
        <td data-label="Device">${escapeHTML(e.sourceDevice || "—")}</td>
        <td data-label="Codec">${escapeHTML(e.codec || "—")}</td>
        <td data-label="Route" title="${escapeHTML(e.deviceName || "")}">${escapeHTML(e.route || "—")}</td>
        <td class="num" data-label="Rate">${e.outputRate ? (e.outputRate / 1000).toFixed(1) + "k" : "—"}</td>
        <td class="num" data-label="Played">${Math.round(e.durationUsed || 0)}s</td>
      </tr>`).join("");
    if (reset) {
      body.innerHTML = events.length === 0
        ? `<tr><td colspan="7"><em>${historyDevice
            ? "No plays recorded for that device yet."
            : "No plays recorded yet."}</em></td></tr>`
        : rowsHTML;
    } else if (events.length > 0) {
      body.insertAdjacentHTML("beforeend", rowsHTML);
    }
    if (data.nextCursor && events.length > 0) {
      historyCursor = data.nextCursor;
    }
    // Show "Load more" only when the server handed back a cursor AND a
    // full page — guards the exact-page-boundary case where 50 events
    // come back with no nextCursor (the next click would re-send the
    // same cursor). CodeRabbit on PR #341.
    if (moreBtn) moreBtn.hidden = !(data.nextCursor && events.length >= 50);
  } catch (err) {
    if (reset) body.innerHTML = `<tr><td colspan="7" class="error">Failed to load history.</td></tr>`;
    console.warn("history events:", err);
  } finally {
    historyLoading = false;
  }
}

// Read a File as a base64 data URL (data:<mime>;base64,...). The bridge's
// cover-upload handler strips the data: prefix.
function readFileAsDataURL(file) {
  return new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => resolve(reader.result);
    reader.onerror = () => reject(new Error("could not read file"));
    reader.readAsDataURL(file);
  });
}

// Smart mixes page: wire the "Regenerate now" button + per-family custom-cover
// upload/remove controls, reloading so the freshly-rendered state shows.
// =============================================================
// Camelot wheel — harmonic key-coverage (Smart Mixes page)
// =============================================================

const CAMELOT_NS = "http://www.w3.org/2000/svg";

// initCamelotWheel builds the 24-segment Camelot wheel from the embedded
// key-coverage JSON: inner ring = minor (A), outer ring = major (B), 1 at
// 12 o'clock going clockwise. Segments shade by track count; hovering a
// key highlights its harmonic neighbours. No-op off the Smart Mixes page
// (or when the feature is disabled — the container isn't rendered).
function initCamelotWheel() {
  const host = document.getElementById("camelot-wheel");
  const dataEl = document.getElementById("key-coverage-data");
  if (!host || !dataEl) return;
  let coverage = {};
  try {
    coverage = JSON.parse(dataEl.textContent) || {};
  } catch {
    coverage = {};
  }

  const cx = 200, cy = 200;
  // Ring GEOMETRY is the major/minor encoding; colour is redundant with
  // it, so the fills come from the theme's wheel tokens (major = brand
  // yellow, minor = warm grey) and fill-opacity keeps carrying the
  // per-key intensity.
  const rings = {
    A: { rInner: 62, rOuter: 116, fill: "var(--chart-wheel-minor)" }, // minor (inner)
    B: { rInner: 120, rOuter: 182, fill: "var(--chart-wheel-major)" }, // major (outer)
  };
  let maxCount = 0;
  for (const n of Object.values(coverage)) if (n > maxCount) maxCount = n;

  const svg = document.createElementNS(CAMELOT_NS, "svg");
  svg.setAttribute("viewBox", "0 0 400 400"); // responsive — no fixed px
  svg.setAttribute("class", "camelot-svg");
  // role + name live on the real <svg>, not on the host div. A div with
  // role="img" is a claim about an element that is not one; the graphic
  // itself is, and it is the element assistive tech should stop on.
  // Read off the host so the template still owns the wording.
  svg.setAttribute("role", "img");
  const wheelLabel = host.dataset.label;
  if (wheelLabel) svg.setAttribute("aria-label", wheelLabel);

  const segByCode = new Map();
  for (let num = 1; num <= 12; num++) {
    const centerDeg = -90 + (num - 1) * 30; // 1 at top, clockwise
    const a0 = centerDeg - 15, a1 = centerDeg + 15;
    for (const letter of ["B", "A"]) {
      const ring = rings[letter];
      const code = `${num}${letter}`;
      const count = coverage[code] || 0;
      const intensity = maxCount > 0 ? count / maxCount : 0;

      const seg = document.createElementNS(CAMELOT_NS, "path");
      seg.setAttribute("d", camelotWedge(cx, cy, ring.rInner, ring.rOuter, a0, a1));
      seg.setAttribute("class", count > 0 ? "camelot-seg" : "camelot-seg empty");
      seg.style.fill = ring.fill;
      seg.style.fillOpacity = count > 0 ? (0.18 + 0.82 * intensity).toFixed(3) : "0.06";
      seg.dataset.code = code;
      const title = document.createElementNS(CAMELOT_NS, "title");
      title.textContent = `${code} — ${count} track${count === 1 ? "" : "s"}`;
      seg.appendChild(title);
      seg.addEventListener("mouseenter", () => highlightCamelot(code, segByCode, coverage));
      seg.addEventListener("mouseleave", () => clearCamelot(segByCode));
      // Click / tap / keyboard → list the tracks in this key.
      // Only keyed segments (count > 0) are interactive — an empty key
      // would deep-link to an empty list. touchstart ALSO previews the
      // readout so tablet users get the metrics as they tap (the
      // synthesized click then performs the navigation).
      if (count > 0) {
        seg.classList.add("is-clickable");
        seg.setAttribute("role", "button");
        seg.setAttribute("tabindex", "0");
        seg.setAttribute("aria-label",
          `${code}: ${count} track${count === 1 ? "" : "s"} — list them`);
        seg.addEventListener("click", () => camelotOpenKeyByCode(code));
        seg.addEventListener("keydown", (e) => {
          if (e.key === "Enter" || e.key === " ") {
            e.preventDefault();
            camelotOpenKeyByCode(code);
          }
        });
        seg.addEventListener("touchstart",
          () => highlightCamelot(code, segByCode, coverage), { passive: true });
      }
      svg.appendChild(seg);
      segByCode.set(code, seg);

      const midR = (ring.rInner + ring.rOuter) / 2;
      const [lx, ly] = camelotPolar(cx, cy, midR, centerDeg);
      const label = document.createElementNS(CAMELOT_NS, "text");
      label.setAttribute("x", lx.toFixed(1));
      label.setAttribute("y", ly.toFixed(1));
      label.setAttribute("class", "camelot-label");
      label.textContent = code;
      svg.appendChild(label);
    }
  }
  host.textContent = "";
  host.appendChild(svg);

  const total = Object.values(coverage).reduce((a, b) => a + b, 0);
  const readout = document.getElementById("camelot-readout");
  if (readout) {
    const summary = total > 0
      ? `${total} analysed track${total === 1 ? "" : "s"} keyed across ${Object.keys(coverage).length} of 24 wheel positions. Hover a key for its harmonic neighbours.`
      : "No analysed keys yet — enable Audio analysis and run it to populate the wheel.";
    readout.dataset.summary = summary;
    readout.textContent = summary;
  }
}

// camelotCompatible returns the harmonically-compatible codes for a wheel
// code: relative (same number, opposite letter) + adjacent (±1, same
// letter). The ±1 uses a SAFE cyclic wrap because JS `%` is remainder,
// not modulo — a bare (n-1)%12 underflows at the 12↔1 seam.
function camelotCompatible(code) {
  const m = /^(\d+)([AB])$/.exec(code);
  if (!m) return [];
  const n = parseInt(m[1], 10);
  const letter = m[2];
  const other = letter === "A" ? "B" : "A";
  const prev = ((n - 2 + 12) % 12) + 1; // n-1 with wrap (prev(1)=12)
  const next = (n % 12) + 1; // n+1 with wrap (next(12)=1)
  return [`${n}${other}`, `${prev}${letter}`, `${next}${letter}`];
}

function highlightCamelot(code, segByCode, coverage) {
  const compat = new Set(camelotCompatible(code));
  segByCode.forEach((seg, c) => {
    seg.classList.remove("is-hover", "is-compat", "is-dim");
    if (c === code) seg.classList.add("is-hover");
    else if (compat.has(c)) seg.classList.add("is-compat");
    else seg.classList.add("is-dim");
  });
  const readout = document.getElementById("camelot-readout");
  if (readout) {
    const cnt = coverage[code] || 0;
    const compatList = [...compat].map((c) => `${c} (${coverage[c] || 0})`).join(", ");
    readout.textContent = `${code}: ${cnt} track${cnt === 1 ? "" : "s"} · harmonic neighbours → ${compatList}`;
  }
}

function clearCamelot(segByCode) {
  segByCode.forEach((seg) => seg.classList.remove("is-hover", "is-compat", "is-dim"));
  const readout = document.getElementById("camelot-readout");
  if (readout?.dataset.summary) readout.textContent = readout.dataset.summary;
}

// camelotOpenKeyByCode deep-links to the player's key-filtered track
// list for a wheel code (e.g. "8A").
//
// It used to point at the Library Inspector, which owned the only view
// that answered this. When that page was retired the obvious
// replacement was /folders, and that would have been wrong: a harmonic
// key is not a place, and a folder tree cannot filter by one. It goes
// to /tracks, which is a list of tracks — the shape the question has.
//
// boostNavigate, not location.href, which stopped the music (B1850): a full
// page load takes the <audio> element with it.
function camelotOpenKeyByCode(code) {
  if (!/^\d+[AB]$/i.test(code)) return;
  boostNavigate(`/tracks?camelot=${encodeURIComponent(code)}`);
}

function camelotPolar(cx, cy, r, deg) {
  const rad = (deg * Math.PI) / 180;
  return [cx + r * Math.cos(rad), cy + r * Math.sin(rad)];
}

// camelotWedge builds the SVG path for one annular wedge (a ring segment).
function camelotWedge(cx, cy, rInner, rOuter, a0, a1) {
  const [ox0, oy0] = camelotPolar(cx, cy, rOuter, a0);
  const [ox1, oy1] = camelotPolar(cx, cy, rOuter, a1);
  const [ix1, iy1] = camelotPolar(cx, cy, rInner, a1);
  const [ix0, iy0] = camelotPolar(cx, cy, rInner, a0);
  const large = Math.abs(a1 - a0) > 180 ? 1 : 0;
  return [
    `M ${ox0.toFixed(2)} ${oy0.toFixed(2)}`,
    `A ${rOuter} ${rOuter} 0 ${large} 1 ${ox1.toFixed(2)} ${oy1.toFixed(2)}`,
    `L ${ix1.toFixed(2)} ${iy1.toFixed(2)}`,
    `A ${rInner} ${rInner} 0 ${large} 0 ${ix0.toFixed(2)} ${iy0.toFixed(2)}`,
    "Z",
  ].join(" ");
}

// Light / dark / system theme toggle. Cycles system → light → dark and
// persists to localStorage["bridge-theme"]. applyTheme mirrors the pre-paint
// IIFE in layout.html <head> (which prevents the flash-of-wrong-theme on load).
// No matchMedia listener is needed: "system" removes the attribute and the CSS
// :root:not([data-theme]) dark media query tracks OS changes natively.
const THEME_KEY = "bridge-theme";
const THEME_ORDER = ["system", "light", "dark"];
const THEME_LABEL = { system: "System", light: "Light", dark: "Dark" };
const THEME_GLYPH = { system: "◑", light: "☀", dark: "☾" }; // ◑ ☀ ☾

function currentTheme() {
  try {
    const t = localStorage.getItem(THEME_KEY);
    if (t === "light" || t === "dark") return t;
  } catch (e) { /* storage disabled / private mode */ }
  return "system";
}

function applyTheme(mode, persist) {
  const root = document.documentElement;
  if (mode === "light" || mode === "dark") {
    root.setAttribute("data-theme", mode);
  } else {
    mode = "system";
    root.removeAttribute("data-theme");
  }
  if (persist) {
    try { localStorage.setItem(THEME_KEY, mode); } catch (e) { /* ignore */ }
  }
  const btn = document.getElementById("theme-toggle");
  if (btn) {
    btn.textContent = THEME_GLYPH[mode] + " " + THEME_LABEL[mode];
    btn.setAttribute("aria-label", "Theme: " + mode + " (click to change)");
  }
}

function initTheme() {
  // Sync the button label with the persisted choice (the pre-paint IIFE
  // already applied data-theme, so this doesn't repaint).
  applyTheme(currentTheme(), false);
  const btn = document.getElementById("theme-toggle");
  if (!btn) return;
  btn.addEventListener("click", () => {
    const next = THEME_ORDER[(THEME_ORDER.indexOf(currentTheme()) + 1) % THEME_ORDER.length];
    applyTheme(next, true);
  });
}

// Public-mode sign-out (M10). The button renders only when IsPublic
// (layout.html), so this is a no-op on loopback installs. POST /logout
// invalidates the session server-side and clears the cookie; the
// redirect to /login happens regardless of the POST outcome — an
// operator who wants out lands on the login page even if the request
// failed (the session still dies at its server-side cap).
function initLogout() {
  const btn = document.getElementById("logout-btn");
  if (!btn) return;
  btn.addEventListener("click", async () => {
    setDisabled(btn, true);
    try {
      await API.post("/logout");
    } catch (e) { /* fall through to the redirect either way */ }
    window.location.href = "/login";
  });
}

// ---------------- Duplicates page ----------------
//
// Data flow: summary tiles + tier table read GET /api/duplicates/summary
// (the persisted stamping-pass document — cheap, no polling); the group
// list pages GET /api/duplicates/groups. Refreshes happen on explicit
// edges only: policy save, "Re-evaluate now", and the SSE stats event's
// isScanning true→false edge (see applyStats) — no timers.
let dupesLastIsScanning = false;
let dupesGroupsCursor = "";
let dupesRefreshTimers = [];

function refreshDuplicatesPage() {
  if (document.body.dataset.active !== "duplicates") return;
  refreshDupesSummary();
  loadDupeGroups(true);
}

// The restamp is asynchronous (a coalescing nudge to the sweeper), so a
// policy save / re-evaluate schedules two refreshes: one for the fast
// common case, one to converge if the pass took longer.
function scheduleDupesRefresh() {
  for (const t of dupesRefreshTimers) clearTimeout(t);
  dupesRefreshTimers = [
    setTimeout(refreshDuplicatesPage, 1200),
    setTimeout(refreshDuplicatesPage, 5000),
  ];
}

async function refreshDupesSummary() {
  let sum;
  try {
    sum = await API.get("/api/duplicates/summary");
  } catch (err) {
    console.warn("duplicates summary", err);
    return;
  }
  // Policy radio reflects the live setting (checked state only — never
  // clobber a selection the user is mid-flight on: radios fire change
  // immediately, so a mismatch here only exists on first paint or after
  // an external change).
  const radio = document.querySelector(`#dupes-policy input[value="${CSS.escape(sum.policy || "")}"]`);
  if (radio && !radio.checked) radio.checked = true;
  // What a bridge that owns the policy shows in the radios' place: the
  // policy in force, named as the radio names it.
  setText("dupes-policy-name", dupesPolicyName(radio, sum.policy));

  const stampLine = document.getElementById("dupes-stamp-line");
  if (!sum.stamped) {
    if (stampLine) {
      stampLine.hidden = false;
      // Say WHICH wait this is: during a scan the first evaluation is
      // already on its way (the scan tail runs it), and Re-evaluate is
      // deliberately deferred — an unexplained empty state here read as
      // a dead button on the first production deploy.
      stampLine.textContent = sum.scanInFlight
        ? "A library scan is running — the first duplicate evaluation happens automatically when it finishes."
        : "No stamping pass has run yet — counts appear after the first full scan.";
    }
    return;
  }
  if (stampLine) {
    if (sum.scanInFlight) {
      stampLine.hidden = false;
      stampLine.textContent = "A library scan is running — duplicates re-evaluate automatically at its tail; the counts below are from the previous pass.";
    } else if (sum.stampedPolicy && sum.policy && sum.stampedPolicy !== sum.policy) {
      stampLine.hidden = false;
      stampLine.textContent = `Re-evaluating under the new policy… (counts below still reflect “${sum.stampedPolicy}”)`;
    } else {
      stampLine.hidden = true;
    }
  }
  setText("dupes-groups", sum.groups);
  setText("dupes-suppressed", sum.suppressed);
  setText("dupes-served", sum.served);
  const foot = document.getElementById("dupes-groups-foot");
  if (foot) foot.textContent = `across ${sum.scanned} scanned tracks`;
  const stampedAt = document.getElementById("dupes-stamped-at");
  if (stampedAt && sum.stampedAt) stampedAt.textContent = `as of ${formatTimeAgo(new Date(sum.stampedAt))}`;
  document.getElementById("dupes-tiles")?.removeAttribute("hidden");
  // Rides the tiles: the scope note is only meaningful once there are
  // numbers to scope, and every one of them counts the scanned filesystem
  // library rather than the bridge-wide served total.
  document.getElementById("dupes-scope-note")?.removeAttribute("hidden");
  // Audio-checksum evidence coverage — the identical/different-audio
  // tiers need FULL per-group coverage, so while the ExtractorVersion-3
  // re-extract backfills, say the evidence is still arriving.
  const md5Line = document.getElementById("dupes-md5-coverage");
  if (md5Line) {
    if (sum.md5Total > 0) {
      md5Line.hidden = false;
      md5Line.textContent = `Audio-checksum evidence: ${sum.md5Known} of ${sum.md5Total} group members` +
        (sum.md5Known < sum.md5Total ? " — still arriving; groups refine into the audio tiers as it completes." : ".");
    } else {
      md5Line.hidden = true;
    }
  }

  const rows = document.getElementById("dupes-tier-rows");
  if (rows) {
    rows.replaceChildren();
    for (const t of sum.tiers || []) {
      const tr = document.createElement("tr");
      if (!t.groups) tr.classList.add("dupes-tier-empty");
      const cells = [
        t.tier,
        String(t.groups),
        String(t.redundantFiles),
        formatBytes(t.bytesInNonLargestCopies || 0),
        String(t.suppressed),
      ];
      for (const c of cells) {
        const td = document.createElement("td");
        td.textContent = c;
        tr.appendChild(td);
      }
      rows.appendChild(tr);
    }
    document.getElementById("dupes-tier-panel")?.removeAttribute("hidden");
  }
  document.getElementById("dupes-groups-panel")?.removeAttribute("hidden");
}

function dupeMemberGeometry(m) {
  const parts = [];
  parts.push(m.codec || "unknown");
  if (m.sampleRate > 0 && m.bitsPerSample > 0) parts.push(`${m.sampleRate}/${m.bitsPerSample}`);
  if (m.isDSD) parts.push("DSD");
  if (m.durationSec > 0) {
    const mins = Math.floor(m.durationSec / 60);
    const secs = String(Math.floor(m.durationSec % 60)).padStart(2, "0");
    parts.push(`${mins}:${secs}`);
  }
  parts.push(formatBytes(m.sizeBytes || 0));
  return parts.join(" · ");
}

async function loadDupeGroups(reset) {
  const list = document.getElementById("dupes-groups-list");
  if (!list) return;
  if (reset) {
    dupesGroupsCursor = "";
    list.replaceChildren();
  }
  const tier = document.getElementById("dupes-tier-filter")?.value || "";
  const params = new URLSearchParams();
  if (tier) params.set("tier", tier);
  if (dupesGroupsCursor) params.set("cursor", dupesGroupsCursor);
  let resp;
  try {
    resp = await API.get(`/api/duplicates/groups${params.size ? "?" + params.toString() : ""}`);
  } catch (err) {
    console.warn("duplicates groups", err);
    return;
  }
  for (const g of resp.groups || []) {
    // All content rendered via createElement/textContent — titles,
    // albums and paths are library-supplied strings.
    const details = document.createElement("details");
    details.className = "dupes-group";
    const summary = document.createElement("summary");
    const head = g.members?.[0] || {};
    const title = head.title || g.members?.[0]?.path || g.groupID;
    const who = [head.albumArtist, head.album].filter(Boolean).join(" — ");
    summary.textContent = `${title}${who ? "  ·  " + who : ""}`;
    const badge = document.createElement("span");
    badge.className = "badge idle dupes-tier-badge";
    badge.textContent = g.tier;
    summary.appendChild(badge);
    details.appendChild(summary);
    for (const m of g.members || []) {
      const row = document.createElement("div");
      row.className = "dupes-member";
      const geo = document.createElement("span");
      geo.className = "dupes-geo";
      geo.textContent = dupeMemberGeometry(m);
      const path = document.createElement("span");
      path.className = "dupes-path";
      path.textContent = m.path;
      const state = document.createElement("span");
      state.className = m.suppressed ? "badge idle" : "badge running";
      state.textContent = m.suppressed ? "suppressed" : "serving";
      row.append(geo, path, state);
      details.appendChild(row);
    }
    list.appendChild(details);
  }
  if (reset && !(resp.groups || []).length) {
    const empty = document.createElement("p");
    empty.className = "hint";
    empty.textContent = tier
      ? "No groups in this tier."
      : "No duplicate groups detected — nothing to see here.";
    list.appendChild(empty);
  }
  dupesGroupsCursor = resp.nextCursor || "";
  const more = document.getElementById("dupes-load-more");
  if (more) more.hidden = !dupesGroupsCursor;
}

// dupesPolicyName names the serving policy as its radio does ("Highest
// quality"), for the line a managed bridge shows in the radios' place; the
// raw policy value when the page has no radio for it, a dash for none.
function dupesPolicyName(radio, policy) {
  return radio?.closest("label")?.querySelector("strong")?.textContent || policy || "—";
}

// applyDupesPolicyManaged hides the serving-policy radios, and the prose
// about saving one, on a bridge whose control plane owns duplicatesFilter,
// and shows the policy in force in their place.
//
// The radios PATCH duplicatesFilter, which the PATCH refuses whole there:
// until 2026-09-29 they were offered, and a click answered an alert saying
// the setting is managed (backlog B68), the trays' defect (B35) on a
// control beside them. Hidden, not greyed, as the trays hide a managed row;
// the inputs are disabled too, so nothing can send one. The page is
// readable without them only because it says which policy is in force, the
// one thing the radios also told. Unlike the fingerprint Enable button this
// shows the control until a snapshot says otherwise (trayFieldManaged reads
// an unknown as not managed): the radios also carry the policy in force, and
// initDuplicates applies the set an earlier page's snapshot left before the
// first paint, so a boosted navigation never shows them.
function applyDupesPolicyManaged() {
  const managed = trayFieldManaged("duplicatesFilter");
  for (const id of ["dupes-policy", "dupes-policy-hint"]) {
    const node = document.getElementById(id);
    if (node) node.hidden = managed;
  }
  const readout = document.getElementById("dupes-policy-managed");
  if (readout) readout.hidden = !managed;
  document.querySelectorAll("#dupes-policy input").forEach((input) => setDisabled(input, managed));
}

// saveDupesPolicy is a radio's change: PATCH the policy, then refresh the
// counts the pass will move. It sends nothing for a managed field (the
// radios are hidden there, so only a change dispatched from script gets
// here) and snaps the radios back to what the bridge holds.
async function saveDupesPolicy(value) {
  if (!value) return;
  if (trayFieldManaged("duplicatesFilter")) {
    refreshDupesSummary();
    return;
  }
  try {
    await API.patch("/api/settings", { duplicatesFilter: value });
  } catch (err) {
    alert(`Saving the policy failed: ${err.message || err}`);
    refreshDupesSummary(); // snap the radio back to reality
    return;
  }
  scheduleDupesRefresh();
}

function initDuplicates() {
  if (!document.getElementById("duplicates-page-root")) return;
  applyDupesPolicyManaged();
  void traySettingsSnapshot().then(applyDupesPolicyManaged).catch(() => {
    // Silent: the radios stay, and a save that the bridge refuses says why.
  });
  refreshDupesSummary();
  loadDupeGroups(true);
  document.getElementById("dupes-policy")?.addEventListener("change", (e) => saveDupesPolicy(e.target?.value));
  document.getElementById("dupes-reevaluate")?.addEventListener("click", async (e) => {
    const btn = e.currentTarget;
    setDisabled(btn, true);
    try {
      const ack = await API.post("/api/duplicates/sweep");
      if (ack?.scanInFlight) {
        // The nudge is deferred while a scan runs (its tail stamps under
        // the current policy) — say so instead of silently no-opping.
        const stampLine = document.getElementById("dupes-stamp-line");
        if (stampLine) {
          stampLine.hidden = false;
          stampLine.textContent = "A library scan is running — the re-evaluation happens automatically when it finishes.";
        }
      } else {
        scheduleDupesRefresh();
      }
    } catch (err) {
      alert(`Re-evaluate failed: ${err.message || err}`);
    } finally {
      setTimeout(() => setDisabled(btn, false), 1500);
    }
  });
  document.getElementById("dupes-tier-filter")?.addEventListener("change", () => loadDupeGroups(true));
  document.getElementById("dupes-load-more")?.addEventListener("click", () => loadDupeGroups(false));
}

// ===========================================================================
// Partial-boost client router (PR 11)
//
// Leaving the library player for an operator page (Stats / Settings / Server)
// used to be a full page load, which destroys the DOM and with it the
// player's <audio> element — so playback stopped. This router turns those
// navigations into an in-place swap of <main> only: the persistent chrome
// (header, top-nav) and the player module's <audio> + now-playing bar, which
// both live on <body>, are never touched, so audio keeps playing.
//
// The server renders the target as a content-only fragment on X-Bridge-Partial
// (see renderPage). This side fetches it, swaps <main>, re-runs the target's
// init, and recycles the SSE stream so freshly-injected tiles get a snapshot.
//
// Two structural hazards, both handled below:
//   1. Operator initX register document/window-level listeners and intervals
//      that nothing removed. On a full load that never mattered; under boost
//      they would stack a fresh copy per visit. Every such registration is
//      scoped to an AbortController (pageSignal) that is aborted before the
//      next swap. Element-level listeners need no scope — they die with the
//      swapped DOM node.
//   2. innerHTML does not execute <script> elements. runInlineScripts
//      re-creates the classic ones so a content template's inline script
//      still runs; JSON data islands (<script type="application/json">) are
//      left in place and read as text, exactly as on a full load.
//
// Escape hatch: ?boost=0 on the initial URL disables the whole thing and
// every navigation is an ordinary full load again. And any single boost that
// can't complete cleanly falls back to location.assign — a hard load of the
// same target — so this is a pure enhancement with no new failure mode.
// ===========================================================================

// pageAbort scopes the per-page teardown. pageSignal() hands operator initX a
// signal to pass as { signal } to document/window addEventListener calls (and
// to hang interval cleanup off); dispatchPageInit aborts it before running the
// next page's init.
let pageAbort = null;

// pageLeaving tells the mounted page that a navigation away from it begins:
// boostSwap dispatches "leave" on it before its fetch, which can stall, while
// the page's scope is torn down only once the incoming page is in. A page
// listens with its scope's signal (pageSignal), so its listeners go with it.
// The Player page's test tone ends there, as its Stop ends it (B601).
const pageLeaving = new EventTarget();

function pageSignal() {
  if (!pageAbort) pageAbort = new AbortController();
  return pageAbort.signal;
}

// pageInterval is setInterval bound to the page scope: the timer is cleared
// when the scope is torn down, so a poller can't keep firing after the
// operator has boosted to another page.
function pageInterval(fn, ms) {
  const id = setInterval(fn, ms);
  pageSignal().addEventListener("abort", () => clearInterval(id), { once: true });
  return id;
}

// dispatchPageInit is the SINGLE entry point for operator page init, used by
// both first paint (DOMContentLoaded) and every boost swap, so the two can
// never drift. It resets the page scope first: the previous page's listeners
// and intervals are aborted, then a fresh controller backs the new page's.
function dispatchPageInit(tab) {
  if (pageAbort) pageAbort.abort();
  pageAbort = new AbortController();
  invalidateTraySettings();
  switch (tab) {
    case "stats": initStats(); break;
    case "library": initLibrary(); break;
    case "upload": initUpload(); break;
    case "cloud": initCloud(); break;
    case "duplicates": initDuplicates(); break;
    case "jobs": initJobs(); break;
    case "devices": initDevices(); break;
    case "upnp": initUPnP(); break;
    case "history": initHistory(); break;
    case "settings": initSettings(); break;
    case "diagnostics": initDiagnostics(); break;
    case "output": initOutput(); break;
    // "player" has no per-page initX — that is boot.js's job. Every other
    // tab MUST appear above: a case labelled with a tab no page renders
    // is silent, and leaves its controls dead with correct-looking
    // markup. TestEveryPageTabHasAnInitCase pins the two together.
  }
}

// recycleEventStream closes and reopens the SSE connection. The server
// byte-diff-suppresses frames PER CONNECTION, so a just-injected panel would
// get nothing until a value actually changed (up to 30 s). A fresh connection
// is sent a full initial snapshot of every tile — the resnapshot the plan
// calls for, reusing exactly the mechanism handleVisibilityRestore relies on.
function recycleEventStream() {
  if (activeEventSource) {
    try { activeEventSource.close(); } catch { /* ignore */ }
  }
  startEventStream();
}

// BOOST_ENABLED gates the whole router. AbortController + fetch are required
// for the machinery, so a browser without them stays on full loads.
//
// ?boost=0 is the documented escape hatch, and it LATCHES for the tab session
// via sessionStorage — otherwise it would disable boost for exactly one page
// load and then re-enable on the very next (full-load) navigation, which is
// useless when the reason you set it is that boost is misbehaving. Clear the
// latch by opening a fresh tab; it is deliberately not a persistent, all-tabs
// kill switch.
const BOOST_ENABLED = (() => {
  if (typeof window.AbortController !== "function" || typeof window.fetch !== "function") {
    return false;
  }
  const off = new URLSearchParams(location.search).get("boost") === "0";
  try {
    if (off) sessionStorage.setItem("bridge.boostOff", "1");
    return sessionStorage.getItem("bridge.boostOff") !== "1";
  } catch {
    // Private mode / storage disabled: fall back to the per-URL reading.
    return !off;
  }
})();

// isPlayerPath defers to the player module. When the module isn't present
// (failed to load), everything reads as an operator route, so "/" is fetched
// as a partial and — unable to mount without the module — falls back to a
// hard load. Safe either way.
function boostIsPlayerPath(pathname) {
  const p = window.__player;
  return !!(p && typeof p.isPlayerPath === "function" && p.isPlayerPath(pathname));
}

// lastBoostPath is the pathname of the currently-mounted page. A popstate
// that kept the pathname is an in-page state change (the player's views, the
// player's search query) owned by that page's own handler, not a page swap.
let lastBoostPath = location.pathname;

// boostLiveRegion is a single polite live region for route-change
// announcements — SPA navigation is otherwise silent to a screen reader.
let boostLiveRegion = null;
function boostAnnounce(text) {
  if (!boostLiveRegion) {
    boostLiveRegion = document.createElement("div");
    boostLiveRegion.className = "sr-only";
    boostLiveRegion.setAttribute("aria-live", "polite");
    boostLiveRegion.setAttribute("aria-atomic", "true");
    document.body.appendChild(boostLiveRegion);
  }
  boostLiveRegion.textContent = text;
}

// runInlineScripts re-creates the classic <script> elements in a
// freshly-injected fragment so they execute — innerHTML parses them into the
// DOM but never runs them. JSON data islands and module scripts are left
// alone: the former are read as text by their consumers, and no content
// template ships a module script.
function runInlineScripts(root) {
  for (const old of root.querySelectorAll("script")) {
    const type = (old.getAttribute("type") || "").toLowerCase();
    if (type === "application/json" || type === "module") continue;
    const s = document.createElement("script");
    for (const attr of old.attributes) s.setAttribute(attr.name, attr.value);
    // An inline (no-src) script is wrapped in a block so any top-level
    // const/let it declares is block-scoped. Re-running the same script on a
    // later swap would otherwise throw a redeclaration SyntaxError against
    // the global binding the first run left behind; var / function still
    // hoist as before. A src script has no inline body to redeclare.
    s.textContent = old.src ? old.textContent : `{\n${old.textContent}\n}`;
    old.replaceWith(s);
  }
}

// boostUpdateTopNav sets aria-current on the one sidebar entry that matches
// the page we just swapped in.
//
// Three arms, checked in order, each against EVERY entry before the next is
// considered — a three-pass scan, not one pass with an OR:
//
//   1. playerNav, when the page is a player route with a sidebar entry of
//      its own (Smart mixes). Every player route renders the same tab and
//      the same section, so nothing else can tell /mixes from /albums.
//   2. the tab, which is how every operator page is keyed (jobs, devices,
//      upnp, …) now that the sidebar has absorbed the old .subnav. Entries
//      carrying a data-player-section are SKIPPED here: they belong to arm
//      1 alone, and they share data-tab="player" with Browse, so matching
//      them by tab would depend on their order in the markup.
//   3. the section, the fallback that keeps Browse lit for the player's
//      other sub-routes (/albums, /artists, /playlists, …).
//
// A single-pass OR would light two entries at once: "data" carries a tab of
// its own while still belonging to the "server" section.
//
// All three values arrive from the server on X-Bridge-Active /
// X-Bridge-Section / X-Bridge-Player-Nav, so sectionForTab and
// playerNavEntry stay the single source of truth and this never re-derives
// them. boot.js applies the same rule again for player navigations that
// never reach the server at all.
function boostUpdateTopNav(active, section, playerNav) {
  const links = [...document.querySelectorAll("#primary-nav a")];
  const match =
    (playerNav && links.find((a) => a.dataset.playerSection === playerNav)) ||
    links.find((a) => !a.dataset.playerSection && a.dataset.tab === active) ||
    links.find((a) => a.dataset.tab === section) ||
    null;
  markNavCurrent(links, match);
}

// markNavCurrent paints exactly one entry, and clears the rest.
//
// Shared with the player's own router (via updateSidebarNav in boot.js,
// which resolves its match a different way): both must leave exactly one
// aria-current, because that attribute is what the CSS paints from AND
// what a screen reader announces, so two of them is a visual bug and an
// a11y bug at once.
function markNavCurrent(links, match) {
  for (const a of links) {
    if (a === match) a.setAttribute("aria-current", "page");
    else a.removeAttribute("aria-current");
  }
}

// boostFocusMain moves focus to the new view's first heading and announces
// its title, so a keyboard / screen-reader user gets the same signal a full
// page load would have given. Without this, client-side navigation is silent.
function boostFocusMain(main) {
  const h = main.querySelector("h1");
  const label = h?.textContent.trim() || "";
  if (h) {
    if (!h.hasAttribute("tabindex")) h.setAttribute("tabindex", "-1");
    try { h.focus({ preventScroll: true }); } catch { /* ignore */ }
  }
  if (label) {
    boostAnnounce(label);
    const name = document.querySelector("header .name");
    document.title = name ? `${label} — ${name.textContent}` : label;
  }
}

// boostGen serialises overlapping navigations. Every boostSwap claims the
// next generation up front; if a newer navigation starts while this one is
// awaiting the network, its response is discarded rather than swapped in — so
// two fast clicks (or fast back/forward) can't let a slow-resolving earlier
// fetch overwrite the page the operator actually landed on. Same idea as the
// the player's route generation counter.
let boostGen = 0;

// boostSwap fetches the target as a content-only fragment and puts it in
// <main>, tearing down the outgoing page's scope first and running the
// incoming page's init after. Returns true on success OR when superseded (the
// caller must not hard-navigate then); false means the caller should
// hard-navigate. No history is touched until the fetch succeeds, so a failure
// that falls back to a hard load leaves no phantom entry.
async function boostSwap(url, opts = {}) {
  const gen = ++boostGen;
  // The outgoing page hears the navigation begin now, before the fetch: what
  // it ends at once (the Player page's tone) cannot wait for the swap.
  pageLeaving.dispatchEvent(new Event("leave"));
  let resp;
  try {
    resp = await fetch(url, {
      headers: { "X-Bridge-Partial": "1" },
      credentials: "same-origin",
    });
  } catch {
    return false; // network error → hard load
  }
  if (gen !== boostGen) return true; // superseded by a newer navigation
  // A redirect (public-mode session expiry bouncing to /login) or any
  // non-OK status isn't a boostable page — fall back so the operator lands
  // on the real target.
  if (!resp.ok || resp.redirected) return false;
  const active = resp.headers.get("X-Bridge-Active");
  const section = resp.headers.get("X-Bridge-Section");
  if (!active || !section) return false; // not a boost-aware response
  let html;
  try {
    html = await resp.text();
  } catch {
    return false;
  }
  if (gen !== boostGen) return true; // superseded while reading the body

  const main = document.querySelector("main");
  if (!main) return false;

  // Commit history only now that the fetch has succeeded, and BEFORE the
  // swap, so location.pathname is correct when the incoming init / player
  // route reads it. On a popstate the browser already moved history, so
  // opts.push is null.
  if (opts.push) history.pushState({ boost: true }, "", opts.push);

  // Tear down the outgoing operator page's scope before its DOM is removed.
  // The player path (below) is exempt: the module owns its own teardown.
  if (pageAbort) { pageAbort.abort(); pageAbort = null; }

  main.innerHTML = html;
  runInlineScripts(main);

  document.body.dataset.active = active;
  document.body.dataset.section = section;
  boostUpdateTopNav(active, section, resp.headers.get("X-Bridge-Player-Nav") || "");

  if (boostIsPlayerPath(location.pathname) && window.__player) {
    // The injected fragment is the player shell; the module wires its
    // sections + search and renders the current route (and does its own
    // focus / announce / scroll restore).
    window.__player.mountShell();
  } else {
    dispatchPageInit(active);
    boostFocusMain(main);
    // A same-document swap doesn't reset scroll, so without this the
    // operator lands already scrolled past the top after clicking a nav
    // entry from partway down a long page. A full load starts at the top;
    // match it. (Operator scroll isn't tracked, so popstate lands at the
    // top too — an acceptable default.)
    window.scrollTo({ top: 0 });
    // An address that names a place on the page goes there, as a full load
    // does, and the focus goes with it: left on the heading, the next Tab
    // would scroll back to the top. #main is the skip link's, and the page's
    // top.
    const place = location.hash && document.getElementById(location.hash.slice(1));
    if (place && place !== main) {
      place.scrollIntoView({ block: "center" });
      if (place.tabIndex < 0) place.tabIndex = -1; // a row that takes no focus by itself
      place.focus({ preventScroll: true });
    }
  }

  recycleEventStream();
  lastBoostPath = location.pathname;
  return true;
}

// boostNavigate is a forward navigation (a click). It fetches first and pushes
// history only on success, so a failed boost degrades to a clean hard load.
//
// With the router off it is an ordinary full load. A control's own handler
// calls this whether the router runs or not, and wireBoostRouter then adds no
// popstate listener: Back after a swap would change the address and leave the
// page as it was.
function boostNavigate(href) {
  if (!BOOST_ENABLED) {
    location.assign(href);
    return;
  }
  boostSwap(href, { push: href }).then((ok) => {
    if (!ok) location.assign(href);
  });
}

function wireBoostRouter() {
  if (!BOOST_ENABLED) return;

  // Delegated click on the persistent nav. A player link (a[data-route]) is
  // boot.js's job where the page holds a player view, and this handler leaves
  // it there whichever of the two listeners the click reaches first (CON025):
  // boot.js's module adds its own as it loads, before this one, by the
  // scripts' load order alone.
  document.addEventListener("click", (e) => {
    if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    // The persistent nav, plus any link that opts in with data-boost.
    //
    // A page-body link to an operator route is matched by NEITHER router
    // otherwise: this one only looks at the nav, and the player's only looks
    // at a[data-route] — which is not the answer for an operator route, since
    // that handler routes every match through the player and /upload is not a
    // player path (PLAYER_HEADS). So such a link was a full page load, which
    // tears down the persistent DOM and stops playback.
    //
    // And a player link on a page with no player view: the now-playing bar's
    // title and cover on an operator page, which boot.js leaves to this
    // router (B1061), so the album they name is swapped in, the bar and its
    // audio element playing on.
    const a = e.target.closest("#primary-nav a, .subnav a, a[data-boost], a[data-route]");
    if (!a) return;
    // Where a player view renders the player's routes, a player link is
    // boot.js's to route: taken here, it was a fetch of its page and a swap of
    // the view, with boot.js's place and route never run.
    if (a.hasAttribute("data-route") && document.getElementById("player-view")) return;
    // Respect a link that explicitly opens elsewhere or downloads — a boost
    // swap would wrongly load it in place. None ship in the nav today; this
    // keeps the router correct if one is ever added.
    if (a.hasAttribute("download")) return;
    if (a.target && a.target !== "_self") return;
    const url = new URL(a.href, location.origin);
    if (url.origin !== location.origin) return;
    // A hash on the current page (Settings jump list) is not a navigation.
    if (url.pathname === location.pathname && url.hash) return;
    if (url.href === location.href) { e.preventDefault(); return; }
    // The outgoing player's place, written into its own entry before this swap
    // takes the click (CON025): boot.js writes it from its own listener only
    // where that listener hears the click before this one, since a click
    // prevented here it leaves alone.
    window.__player?.savePlace?.();
    e.preventDefault();
    boostNavigate(url.href);
  });

  // Single popstate owner for page changes. In-page state changes (same
  // pathname) and player-internal back/forward are left to their own
  // handlers; only a change of mounted page is swapped here.
  window.addEventListener("popstate", () => {
    if (location.pathname === lastBoostPath) return;
    if (boostIsPlayerPath(location.pathname) && boostIsPlayerPath(lastBoostPath)) {
      lastBoostPath = location.pathname;
      return; // player ↔ player: boot.js route() handles it
    }
    boostSwap(location.href, { push: null }).then((ok) => {
      if (!ok) location.assign(location.href);
    });
  });
}

document.addEventListener("DOMContentLoaded", () => {
  initMobileNav();
  initTheme();
  // Sidebar widget: every page, once. Cheap (one query + one statfs) and
  // self-hiding when neither a floor nor a quota is configured.
  refreshSpaceMeter();
  initLogout();
  wireBoostRouter();
  // First paint routes through the same dispatcher every boost swap uses, so
  // the page scope is established identically on load and on navigation.
  dispatchPageInit(document.body.dataset.active);
  // Start the SSE stream after page-init so the initial snapshot
  // can paint into a fully-bootstrapped DOM. The first snapshot
  // typically lands within a few ms; until it arrives, dashboard
  // tiles show their server-rendered first-paint values and the
  // pairing / endpoints panels show their template-default empty
  // state.
  startEventStream();

  // Visibility-change re-arm — covers the laptop-sleep-then-wake
  // case where the in-flight EventSource silently failed to
  // reconnect. Cheap no-op on every short tab-switch (<60 s), but
  // closes + recycles the stream on a real long-idle wake.
  document.addEventListener("visibilitychange", handleVisibilityRestore);
});

// ---- Roots: the transcoded cache panel ----
//
// These controls came from the Library Inspector's storage bar. They
// belong here because this page is about where library data lives, and
// because the whole-library clear needs a typed confirmation that has
// no place beside a per-album coverage bar in Browse.

function initVariantsPanel() {
  const panel = document.getElementById("variants-panel");
  if (!panel) return;
  refreshVariantsDir();
  wireVariantsDirChange();
  wireVariantsClear();
  wireVariantsRetry();
}

// Last snapshot from /api/upscale/variants-dir. Held so the two dialogs
// can quote real numbers without a second round-trip on open.
let variantsDirState = null;

async function refreshVariantsDir() {
  try {
    variantsDirState = await API.get("/api/upscale/variants-dir");
  } catch (err) {
    // The panel is server-rendered with the counts it had at page load,
    // so a failed refresh leaves a correct-if-stale readout rather than
    // a blank one. Say so quietly instead of replacing the numbers.
    setText("variants-status", "Could not refresh cache figures: " + err.message);
    return;
  }
  const s = variantsDirState;
  setText("variants-dir", s.current);
  setText("variants-free", formatBytes(s.freeBytes) + " free");
  // Sizes only. The file counts beside them are server-rendered and
  // stay put: this endpoint reports usedByKind, not a per-kind file
  // count, so writing the whole row would drop the count.
  const byKind = s.usedByKind || {};
  setText("variants-upscaled", formatBytes(byKind.upscale || 0));
  setText("variants-optimized", formatBytes(byKind.optimize || 0));

  const legacy = document.getElementById("variants-legacy");
  if (legacy) {
    legacy.hidden = !s.legacyCount;
    if (s.legacyCount) {
      setText("variants-legacy-count", String(s.legacyCount));
      setText("variants-legacy-plural", s.legacyCount === 1 ? "" : "s");
      setText("variants-legacy-bytes", formatBytes(s.legacyBytes));
    }
  }
  const clear = document.getElementById("variants-clear");
  if (clear) clear.disabled = !s.usedBytes;
}

function wireVariantsDirChange() {
  const dialog = document.getElementById("variants-dir-dialog");
  const open = document.getElementById("variants-change");
  const save = document.getElementById("variants-dir-save");
  if (!dialog || !open || !save) return;

  open.addEventListener("click", () => {
    const input = document.getElementById("variants-dir-input");
    if (input) input.value = variantsDirState?.current || "";
    setText("variants-dir-default", variantsDirState?.default || "—");
    hideEl("variants-dir-error");
    dialog.showModal();
  });
  // Enter in the field would otherwise submit the <form method="dialog">
  // — and Cancel is the submit button, so the dialog closed and threw
  // the typed path away. Route it to Save, which is what pressing Enter
  // in a single-field dialog means.
  submitOnEnter("variants-dir-input", save);

  save.addEventListener("click", async () => {
    const input = document.getElementById("variants-dir-input");
    setDisabled(save, true);
    try {
      // The server validates: absolute, writable, and NOT inside a
      // library root. Re-checking here would be a second copy of a rule
      // that has already bitten once by drifting — config.Load rejects
      // symlinked paths this endpoint used to accept, and the bridge
      // then refused to start over a value the UI called fine.
      variantsDirState = await API.post("/api/upscale/variants-dir",
        { path: (input?.value || "").trim() });
      dialog.close();
      await refreshVariantsDir();
      setText("variants-status", "Storage path updated. Existing variants stay where they are.");
    } catch (err) {
      showError("variants-dir-error", err.message);
    } finally {
      setDisabled(save, false);
    }
  });
}

function wireVariantsClear() {
  const dialog = document.getElementById("variants-clear-dialog");
  const open = document.getElementById("variants-clear");
  const go = document.getElementById("variants-clear-go");
  const phrase = document.getElementById("variants-clear-phrase");
  if (!dialog || !open || !go || !phrase) return;

  open.addEventListener("click", () => {
    phrase.value = "";
    setDisabled(go, true);
    hideEl("variants-clear-error");
    setText("variants-clear-dir", variantsDirState?.current || "the cache");
    setText("variants-clear-bytes", formatBytes(variantsDirState?.usedBytes || 0));
    dialog.showModal();
  });

  // The typed phrase is the guard, so the button follows it exactly —
  // no trimming, no case folding. A prefix match is what made the old
  // bare [y/N] uninstall prompt a fat-finger hazard.
  phrase.addEventListener("input", () => { go.disabled = phrase.value !== "CLEAR"; });
  // Same trap as the path dialog, with more at stake: Enter closed the
  // confirmation without clearing anything, which reads as the button
  // being broken. It routes to the action — still gated on the exact
  // phrase, since `go` refuses when the value is anything else.
  submitOnEnter("variants-clear-phrase", go);

  go.addEventListener("click", async () => {
    if (phrase.value !== "CLEAR") return;
    setDisabled(go, true);
    try {
      const res = await API.delete("/api/upscale/variants?confirm=true");
      dialog.close();
      await refreshVariantsDir();
      setText("variants-status",
        `Cleared ${res.deletedCount} variant${res.deletedCount === 1 ? "" : "s"}, ` +
        `freed ${formatBytes(res.freedBytes)}.`);
    } catch (err) {
      showError("variants-clear-error", err.message);
      setDisabled(go, false);
    }
  });
}

function wireVariantsRetry() {
  const btn = document.getElementById("variants-retry-failures");
  if (!btn) return;
  btn.addEventListener("click", async () => {
    setDisabled(btn, true);
    setText("variants-status", "Clearing failure debounces…");
    try {
      // No body: the endpoint's unscoped form is the whole library,
      // which is what a global control should mean. Its `{path}` form
      // exists for a future folder-scoped version.
      const res = await API.post("/api/upscale/failures/retry");
      setText("variants-status", res.cleared > 0
        ? `Cleared ${res.cleared} failure record${res.cleared === 1 ? "" : "s"}. ` +
          `Those sources will be retried on the next run.`
        : "No failing sources were being held back.");
    } catch (err) {
      setText("variants-status", "Retry failed: " + err.message);
    } finally {
      setDisabled(btn, false);
    }
  });
}

// submitOnEnter makes Enter in a dialog field mean "do the thing"
// rather than "submit the form". A <form method="dialog"> treats Enter
// as a submit, which closes the dialog and discards the input — and
// since these dialogs put Cancel first, that is exactly the wrong
// button.
function submitOnEnter(inputID, button) {
  const input = document.getElementById(inputID);
  if (!input || !button) return;
  input.addEventListener("keydown", (e) => {
    if (e.key !== "Enter") return;
    e.preventDefault();
    if (!button.disabled) button.click();
  });
}

function showError(id, msg) {
  const el = document.getElementById(id);
  if (!el) return;
  el.textContent = msg;
  el.hidden = false;
}

function hideEl(id) {
  const el = document.getElementById(id);
  if (el) el.hidden = true;
}
