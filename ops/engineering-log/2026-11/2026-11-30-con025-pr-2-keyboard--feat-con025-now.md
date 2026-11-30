## 2026-11-30 — CON025 PR 2: the focus a layout change, a disabled Play, a repaint, the open queue and a list's filter left behind

#1595's next review found five more ways the console's keyboard focus was left where nothing
showed it, and three smaller items. Each was shown red in a test first, its failures written down
before the run, or refuted from the code; each fix has a negative control. The tests first in
`89f24f91` (run against `51b7fc68`'s production files, which that commit leaves as they were), the
fix in `df660cd1`, the harness's removal as Chromium tells it in `41fc951d`, then the rules and
this entry. Against `51b7fc68` the production files gain 62 lines and lose 23, in
`nowplaying.js` and `boot.js` alone; no shell file, template, `app.js`, `audio.js` or
`output.js` changes.

### Confirmed, and fixed

- **A rotation under a finger.** The bar followed the one-row query alone,
  `(max-width: 768px), (any-pointer: coarse)`, which a phone turned from 844px to 390px matches
  throughout, while the 768px rules fold the docked bar's Queue behind More and hide Now Playing's
  seek: no change event, so `keepFocus` never ran and the focus stayed on a control with no box.
  The bar follows each condition player.css hides a control of the bar's or Now Playing's by,
  `(max-width: 768px)`, `(max-width: 640px)`, `(any-pointer: coarse)` and `(hover: hover)`, each
  change through `keepFocus`: the docked Queue's focus goes to More, the seek's to Play. In Chrome
  159, touch, turned from 844x390 to 390x844, only `(max-width: 768px)` and `(max-width: 640px)`
  told a change; the one-row query, `(any-pointer: coarse)` and `(hover: hover)` stayed silent.
  At the base Chrome dropped the focus to the body (a focusout with no element after it, 1 to 2 ms
  after the queries' events), from the docked Queue and from Now Playing's seek; since, the focus
  is on More and on Play, each shown and live (below).
- **A disabled Play took the focus's recovery.** A bridge whose queue is empty offers no play (the
  publisher's `commandsOf`), so Play is disabled; widened past 768px, a More focused in the one row
  has no box in the three zones, and `keepFocus` picked Play, shown, whose `focus()` a browser
  ignores: the focus stayed on More. Its candidates skip a disabled control, and the focus goes to
  Output. A control disabled in place is left as it was, to the browser's focus fixup and to
  `setDisabled`, which gives the focus back where it went to the body (Play through an output's
  switch).
- **A repaint took out the album's link.** The two subscriptions rendered with no `keepFocus`, so
  the title's link became words, and left the document with the focus, when the bridge stopped
  (another controller's Stop: "Stopped", no album) or this browser went on to a row with no album.
  Both render through `keepFocus`: the focus goes to Play on Now Playing, to the opener in the three
  zones. The earlier entry's open item, a track's end that turns this browser's bar into its strip
  while a transport control has the focus, goes through the same `keepFocus` (to Output, the
  strip's one control), not tested on its own.
- **The open queue covered its own focused button.** On Now Playing the panel stands 8px from the
  window's foot, over Queue, and its press left the focus on Queue, under it; Escape was heard on
  the panel alone, so a keyboard's Escape went to Queue and closed nothing, and Tab went on to
  Output, under it too. Queue's press moves the focus into the panel, on its first live control,
  else the panel itself, which takes it by a tabindex of -1 (an empty queue, or one whose every
  action a hold disables); a repaint that takes out the entry holding it keeps it inside the open
  panel, on its first live control, never on the covered button; Escape, heard from the entry or
  the panel, closes it and gives the focus to Queue; the focus leaving the open panel closes it, as
  the output menu's does, asked once the move has landed (a `setTimeout`), so a repaint that takes
  out the entry holding the focus closes nothing: Chrome 159 tells a removed focused element's
  blur and focusout during `removeChild`, from the element still in place, with no element after
  it and the focus already on the body, which a check made at once reads as the focus leaving
  (the bar harness tells it so since `41fc951d`, and K13 below); and Queue's own press keeps
  the focus while the panel is open (its mousedown prevented), so its click closes the panel
  once.
- **Forward from a list's filter skipped the heading.** route() kept the focus wherever a list's
  filter or the search field held it, for a reader typing; on another page the filter is in the
  view the route replaces, so Forward from Filter albums to Now Playing, an album, a playlist or a
  smart mix left the focus on the body, and to the artists (or Back to the albums) the new list's
  own filter took it. route() keeps a filter's focus only through a redraw of its own page (the
  same history entry and view, as an output's change or a variant job redraws it), and the search
  field's only while the page draws it (Now Playing does not): any page entered from a filter, or
  onto one that hides the field, has its heading focused. Two characters typed into the search
  from the albums still keep the caret in the field on /search.

### Held at the base, and pinned

- **The queue and the menu never stood open together.** A press of Output, or of Queue, is a click
  outside the other panel, which the capture-phase listener (`nowplaying.js:238-242` at `51b7fc68`)
  closes, a keyboard's Enter and Space included (each fires a click). No code was added for it; the
  queue's test holds both ways.

### The smaller ones

- **The `/` shortcut on Now Playing** took the key and focused the search field Now Playing does
  not draw. It leaves the key to a page that does not draw the field (`getClientRects()` of the
  field empty).
- **The stale height.** `TestLeavingNowDocksTheBar` could not see a `--np-bar-h` left at Now
  Playing's height: the list harness's elements had no height and its style kept nothing. Its
  model now keeps a root style's properties, gives the bar Now Playing's height (667px) and the
  docked bar's (112px), and tells the bar's ResizeObserver each change, shrink included; each way
  out reads the page's value before and the docked one after. It passed at the base, which writes
  it as the bar shrinks; with the model's shrink suppressed it fails five checks.
- **The seed's section.** The seed's `section` is the route's head, `now`, as every player
  route's is (`playerSectionFor`), and nothing on the page reads it: route() derives its view from
  the address, and boot.js reads the seed's `libraryName` alone. The console's tab and section
  are the page's `<body data-active data-section>`, `player` and `player` on /now, the values the
  fragment's `X-Bridge-Active` and `X-Bridge-Section` carry, and the sidebar's Browse entry stays
  the current one until the listening face. `TestNowIsAPlayerRoute` reads the page's body too
  since.

### Tests first, and their controls

The bar harness answers `matchMedia` from the window's width, a coarse pointer and hover set
apart, each list's answer read as it is asked and a change told only to the lists whose answer it
changed; its `focus()` takes only a control not disabled, a link or an element with a tabindex,
laid out; a keydown and a focusout bubble through the element's ancestors; and an empty bridge
queue offers nothing that starts a session. Every existing bar scenario passed at the base with
them (232), and every list scenario with the list harness's models (43).

Written down before the run and met, against `51b7fc68`'s production files: the rotation red in
both its checks (the focus on the folded Queue, then on the hidden seek); the disabled Play red in
one of two (the focus on More; the other, that a disabled Play takes no focus, the fixture's);
each repaint case red (the body); `TestTheOpenQueueHoldsTheFocus` red in nine of its eleven
checks, green in the one written down green (the focus moving between entries) and in one written
down red: "the output menu opened beside the open queue", which the click outside already closed
(above); `TestEnteringAPageFromAListFilterFocusesItsHeading` red in seven of nine (the body on the
album, Now Playing, the playlist and the smart mix, the artists' or the albums' own filter, the
hidden search field), green on the albums' redraw and the search's caret; the shortcut red in one
of two; the stale-height and section checks green. The list harness's input had no `select()`,
which the shortcut calls, and gained it before the run counted.

Controls at `df660cd1`, the tree mutated, run and restored to a clean status each time, every one
red as written down: K1, the four listeners back to the one-row query's: the rotation's two; K2,
the candidates taking a disabled control: the disabled Play's; K3, the subscriptions' plain
render(): both repaint cases and three of the queue's checks; K4, no focus into the opened panel:
seven of the queue's checks, and, not written down,
`TestTheMenuAndTheQueueCloseOnEscapeAndOutsideClicks`'s Escape, which it sends to the panel with
the focus outside it (a browser sends a key to what holds the focus, so it reaches the panel
only from inside it); K5, no open-panel rule in `keepFocus`:
three of the queue's checks; K6, no focusout listener: the leaving one; K7, no mousedown listener:
the press's; K8, the filter kept on any route: six of the filter test's; K9, the search field kept
undrawn: its one; K10, the shortcut without the drawn field: its one; K11, the list harness's
ResizeObserver telling no shrink: the five height checks; K12, layout.html's body section written
from another field: the page's check alone; K13, after the browser's measure of a removal (below)
was modeled, the panel's focusout check made at once: three of the queue's checks (the removal's
focusout closed the open panel, the focus then on Queue, and the two after it began outside).

### In a browser

Chrome for Testing 159.0.8154.6 (chrome-headless-shell, the DevTools pipe), each build's console
over the test library, the bridge's player simulated (its GET now and queue answered through the
Fetch domain, its states as the event stream's), touch emulation, focus emulation on, three runs
of each build, all three alike. `89f24f91` (the base's production files) and `df660cd1`:

- **The turn, 844x390 to 390x844.** The docked Queue focused on the albums: the body, then More
  (`button.np-more`, one box, visible). Now Playing's seek focused: the body, then Play (shown,
  live, named Pause while it plays).
- **The open queue, Now Playing at 320x568, 20 entries.** Enter on Queue: the panel open over the
  button with the focus left on it, an entry at its centre, then the focus on the first entry.
  Escape: the panel still open and the focus on Queue, then the panel closed and the focus on
  Queue. Tab until the focus left the panel (press 40 to 42, out of the document): the panel
  still open, then closed.
- **A removal.** A focused button taken out of a div fired blur and focusout during
  `removeChild`, the button still connected, `relatedTarget` null and `document.activeElement`
  already the body; the div's listener heard it, and nothing fired after.

### Left for later

- The page's own words for its two ways back after a boost from an operator page (the crumb names
  Albums, the browser's Back returns to the operator page). Now Playing's head is one row, its
  crumb and its heading, with the bar fixed below it, so the words need room the head does not
  have: a change of the head's layout, re-measured at 320x568, beyond `views.js`.

### Not measured

WebKit for any of this; a device; a screen reader on the open queue.
