## 2026-12-01 — B1093: the orderings the focus owner left, through it

The focus owner (`focusOwner`, app.js, at `8f800c41`) left nine orderings outside it or inside its
state, and its inventory and three harnesses short of what ships. Each ordering was replayed in Chrome
159 on a bridge built from `8f800c41`, red, then on one built from the fix, green, every `focusin`
recorded through the last answer, frame and timer; the served `app.js`, `ui.js`, `nowplaying.js`,
`boot.js` and `views.js` compared byte for byte with the build's tree first. The tests first in
`1a7c9ab4`, the fix in `09af9399`, the inventory in `936f309d`, then the rules and this entry.

### Found, and the fix (each through the owner: a region, the hold, the settle, the route's checks)

1. **The pairing dialog.** A mint answered while Generate token held the focus hid its form: the
   loss check found the dialog open, no region, the page's fallback withheld, and left the focus on
   the body. Past the regions an open modal dialog now gives its first live control, as the
   browser's own opening chooses (here the Bridge URL's Copy), and the step change is one settle.
   Pair manually, the checklist's QR and a rotation reuse the dialog's nodes: an answer is shown and
   settled only in the opening it was asked in (a close ends one), so a mint held across a close and
   a new opening leaves the new form's text, selection and focus alone (on the base it hid that form).
2. **Approve or Decline.** The card drawn again with no buttons (the stream's snapshot or the read
   after the answer, an empty list, the read's error) took the held button out unsettled: the body.
   The pending list now settles as it is drawn (`applyPairing`, `renderPendingPairing`'s error); it
   is a region keyed by each card's button (`data-focus-key`), registered in `initDevices`, before
   `startEventStream` sends its first snapshot, so the countdown's redraws keep a card's button,
   and past it the page's heading, Paired devices, the Devices page's first `h1`.
3. **A save answered before the next frame.** Its enable found the switch still focused and
   `repair` returned before clearing the hold; a click on words, then the other save's sync of
   every tray, took the focus back to the switch. A live focus on the held control now ends the hold
   there; a slow save still gives its switch back (the focus on the body when it enables).
4. **A click away, then a repaint.** A click on words left the bar's album link, and a track with no
   album repainted the bar before the look after the frame: the settle saw the link detached and
   sent the focus to the opener. The outermost settle now tells the departure as it begins, while
   the link stands live with the focus off it; a control disabled or hidden by the browser is never
   live, so its fixup never reads as a departure.
5. **A list's filter across a redraw.** An output withdrawn inside the 400 ms pause redrew the same
   entry (a new field, the old gone, no commit yet): the field was rebuilt from the URL ('Fild',
   the caret at 4) and the old pause's commit ended with its generation. The same entry's field now
   carries its draft, selection and direction into the new field and its pause commits once
   ('Field', the caret at 3, a backward selection kept; `q=Field` once); another entry's never
   (Artists, entered inside the pause, keeps its heading and its own query); with the reader on a
   shell link the draft commits once and the link keeps the focus.
6. **A tray's open.** Opened while its switches loaded, or with its first row managed, its first
   input was not live and resolved to the heading, where Escape missed the tray. It opens on its
   first live control (All audio settings; Audio analysis), Escape back on the gear, and the
   snapshot's arrival lands nothing; a snapshot that then manages every row hides the open tray and
   its gear, and the focus goes on to the heading, not the body.
7. **Clear all.** Its deferred move to the field took the focus from the opener after an Escape
   (the Settings heading) and from Cancel (the field). It is gone: the browser's opening focuses
   the field. A delete that lands settles its disabled Delete to the dialog's first live control,
   the confirmation field, for the 1.5 s readback (the body before); the close gives the opener
   back, or the Settings heading where the emptied cache disabled it, whether the stats land before
   or after the close (the body before, where they landed first); a close or a new opening ends the
   auto-close, which had closed a new opening.
8. **The queue.** A click on words outside it that came before its focusout's check, a task later,
   closed it with the departure untold, and the look after the frame took the focus to Queue. The
   click itself now tells it. A reorder keeps the focus on the same entry's Remove, and an entry
   taken out gives it to the panel, as before.
9. **Answers after a boost.** A Smart Mixes read answering `enabled: false`, Recently deleted's
   Try again and Save as playlist's answer, each held across a boost to Devices, settled a node the
   swap had detached (no landing, the record replaced by the boost). Each now asks its route's
   ownership (`overtaken`) or its node's place in the document; on its own page Save as playlist's
   form still settles on Save as playlist.

### Replays (Chrome 159; a mouse; 1440 by 900; the window focused; the bridge's answers held and released)

34 cases: on `8f800c41` 25 red, each for the reason
predicted before the run (no landing and the body: 1a, 2a to 2d, 7d; a stolen landing: 3a the
switch, 4a the opener, 6a and 6b the heading, 7a the heading, 7b the field, 8a Queue; the draft:
5a, 5b, 5d; nothing shown in a closed opening: 1b, 1c; the readback on the body: 7c, 7e; the old
auto-close: 7f; a settle of a detached node: 9a to 9d), nine green (1d, 2e, 3b, 4b, 5c, 6c, 9e,
and the positive controls 8b and 8c); on `936f309d` all 34 green. #1595's and the
owner's 58 replays (142 steps) give each step the same settled focus and the same landings on the
base and the fix.

### Controls (each a copy of `936f309d` with one mutation, its anchor found once)

- The hold's end at a live enable removed: 3a red (a landing on the switch), 3b green; the tray's
  fast case and the setDisabled harness's step before the frame red.
- The departure told at the settle's start removed: 4a red (a landing on the opener), 4b green;
  the bar's link left before a repaint red.
- The carried draft dropped (`draft` null): 5a red ('Fild', the caret at 4, no commit), 5b and
  5d red, 5c green; the filter's harness case red.
- The outside click's `left(panel)` omitted: 8a red (a landing on Queue), 8b and 8c green; the
  queue's harness case red.

### Tests

The extracted Jobs, tray and variants harnesses moved the focus to the body in the disabled setter
and told no focusout; each keeps it until a frame, which moves it told by one, and the tray's runs
a save both ways. Red on `8f800c41`'s production, green on the fix: the tray's fast save then
words and a sync, the setDisabled harness's enable before the frame, the bar's link left before a
repaint, the queue's click before its check, and the filter's draft across a redraw of its entry
(both passes). The inventory reads code outside strings and markup outside comments, inline
scripts as scripts and `${…}` as code; its new fixtures fail 7 of 18 on `8f800c41`'s detectors, and
over `8f800c41`'s files and list it reports 160 sites, the player's heading's `tabindex` among them.
The list grows from 344 rows to 480: 137 new (100 text writes, 14 hides and 6 disables, most a
template's markup, 9 class writes a stylesheet hides by, 7 closes, five dialogs' and two
EventSources', the heading's `tabindex`), one gone (the UPnP dialog's closes, now `close` rows),
30 changed (counts, the dialogs' without their closes, the pending list's reasons, and the pairing
row's claim of an enable corrected).

Production from `8f800c41`: app.js +56/−23, nowplaying.js +5/−3, views.js +14/−4 (+75/−30); from
`57bd147d`, +235/−105. Tests from `8f800c41`, the list aside: +371/−97; the list +169/−32.

### Left

- A player page loaded cold builds its toolbar's tray before the page's init, which then drops it
  from the trays a save syncs and discards its snapshot (its switches stay disabled until the
  gear opens): not focus, seen while replaying item 3, which reaches Smart Mixes by navigation.
- Items 1, 2, 6, 7 and 9 are pinned by the browser's replays alone; the harnesses do not model the
  operator pages' dialogs and lists.
- The inventory's blanker has no regex-literal state: a quote inside a regex literal opens a string.
- As before: an operator page's timer redraws without row identity; browsers not driven here.
