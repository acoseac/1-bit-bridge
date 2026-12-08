## 2026-12-01 — CON025 PR 2: a claim on the focus ends where the focus lands

#1595's review after the redraw entry's fixes found the console's keyboard focus taken back from
where the reader had put it, by one piece of state no owner bounded: `setDisabled`'s note on a
control that held the focus as it was disabled (`data-refocus`), a claim on the focus that only
its control's enabling ended. It was settled by one rule, shown red first through the shipped
modules and app.js's own helper, its failures written down before the run, with negative
controls. The tests first in `744d1500` (against `9765d671`'s production files, which that commit
leaves as they were), the fix in `9c8ab75d`, a harness comment's wording in `2cbd8442`, then the
rules and this entry. Against `9765d671`
the production files gain 18 lines and lose 3: `app.js` 8, `nowplaying.js` 9 and 3, `boot.js` 1
(a comment); no other module, template or stylesheet changes, nor `setDisabled`'s body.

### Found

- **A focus that had moved on and then gone nowhere read as the claim's.** On an album page,
  the bridge's player chosen and stopped with one entry queued, Play focused: another
  controller removes the entry, the engine offers no play, and the bar's repaint disables Play
  under the focus. `setDisabled` notes the claim and the bar hands the focus to More (the docked
  bar's chain; Output in the three zones), but nothing ends the claim. The reader moves to the
  album's crumb link by the keyboard (focused, not followed: following it is a navigation, whose
  route focuses the heading). A variant job's redraw (`rerenderView`'s `player:rerender`,
  route()) at the URL the entry holds clears the crumb before its focus decision, so the link is
  taken out and the focus is on the body; route() reads Play's claim, outside what it draws anew
  and with a box, and keeps the focus nowhere; an entry queued then enables Play, and
  `setDisabled`, finding the claim and the focus on the body, gives Play the focus. The same
  with Play's claim made as a switch to this browser starts and the reader then on the crumb
  link: nowhere at the redraw, Play as the switch lands.
- **A claim a switch left was never settled.** `keepFocus` saw the body as no focus of the bar's
  and moved nothing, so a switch refused with Play left disabled (the queue emptied while it ran),
  or one whose answer was lost and is read back, left the focus on the body until Play was
  enabled again, which took it; a Play this browser's empty bar hides as the switch lands
  (player.css hides the empty bar's transport once this browser is the output, so the
  enabling's own `focus()` finds no box) left it on the body for good; and a switch refused for
  no player offered, this browser's queue empty, hides the bar whole: the claim on the bridge's
  Stop stood, and once the player was offered again and the bridge's player picked, Stop's
  enabling took the focus, on an operator page and on the albums alike.

### The rule

The focus stays where the reader put it. A change moves it only when it takes away the element
that holds it (removes, hides, folds or disables it), and then once, at once, to the nearest place
the change leaves standing, the owner of what it took deciding: route() for what it draws anew,
the bar (`keepFocus`, `focusPanel`) for its controls and panels, a list for its filter, the
output menu's handlers for their picks. A claim is the one deferral, and it stands only while
the focus has landed nowhere since:

- App.js's `endRefocusClaims`, a capture listener on the document registered as app.js loads,
  beside `window.BridgeControls` and in no page's init, deletes every `data-refocus` at a
  `focusin` on any element but the body, the reader's landing or a script's.
- `keepFocus` reads a standing claim, where the focus is on the body, as the focus it repairs,
  read before its change runs: left standing while an output's switch disables its control
  (`switching`: the `toBridge` and `toBrowser` phases, so a switch whose answer was lost ends it
  as it enters `unconfirmed`, before its record is read back, not when the record resolves the
  operation); given to its control where that is shown and live again; else handed on by the
  bar's chain, the claim cleared even where nothing takes the focus.
- The chain ends at the page's heading on every player page, where it ended at Now Playing's
  alone; an operator page has no player heading (`#player-title` is the player shell's), and
  the focus stays where the browser leaves it, the claim cleared.
- route()'s redraw rule is unchanged: the claim it reads stands by construction now, which a
  comment says.

### The intended change of one expectation

`TestNowPlayingsHeadingTakesTheFocusWhenTheBarHides` asked that, on the albums, the bar hidden
whole with the focus on its opener leave no heading focused; the rule gives the albums' heading
the focus there, so the check now asks for it. At `9765d671` it is red, the focus left on the
hidden opener; the case's Now Playing check is kept as it was.

### Tests first, and their controls

Both harnesses keep the focus as a browser does where these cases need it: `focus()` takes no
element that is disabled or has no box, and tells its landing (a `focusin`, the document's
capture listeners first); a removal, a disable and `blur()` leave the focus on the body and tell
nothing. The list harness's `focus()` took any element until now. The bar harness runs app.js's
helper, its publication and the listener once its document exists (`pageRig`'s `controls`), where
the helper ran before the page's document was made, and its document answers the claim's
selector. The helper's harness registers the listener once its own document exists. With these
changes alone every scenario that stood before kept its result at the base: 242 of the bar's 243
unchanged (the one is the intended change above) and the list's 55.

`sharedControlsScript` cuts the listener with the helper and its publication only where app.js
has it, so a case reaches its own checks at the base and under a control that removes it;
`TestSetDisabledGivesFocusBackToAControlThatHadIt` fails, once its cases have run, where app.js
registers none.

The cases: `TestAClaimEndsWhereTheFocusLands`'s two in the list harness (the crumb case, and the
same while a switch runs); `TestTheBarSettlesTheClaimASwitchLeaves`'s six in the bar's (a switch
refused with Play left disabled, then an entry queued; This browser picked through the menu and
refused, where the focus is Output's throughout and Play holds no claim; the empty bar's Play as
the switch lands; a switch whose answer is lost, its record read back and held, the focus judged
before and after the record; the Stop case on an operator page and on the albums, then the player
offered again); `TestADisabledControlHandsItsFocusOn`'s case of a Play the engine no longer takes,
which gains an entry back leaving the focus on Output; and the helper's case of a focus moved,
then nowhere, then the enable. The bar's cases start the switch by the output's own pick, a start
by program, since the menu's pick leaves the focus on Output (its own case).

Written down before the run and met, against `9765d671`'s production files with its helper and
publication alone: the crumb case red in all three checks (a claim still standing after the
hand-off; the body after the redraw; Play after its enabling), the switch's two (the body, then
Play); the refused switch's two (the body, then Play), the empty bar's one (the body), the lost
answer's two (the body, then Play), the operator page's two (the claim standing beside the body,
then Stop) and the albums' two (the body, then Stop); the albums' hidden-bar check (the opener);
the helper's case (the control on its last step) and its listener's guard; green: the menu's
case, the entry back, and every older case, `TestAnOutputSwitchKeepsTheFocusWhereItIs`'s Output
and Play cases among them.

Controls at the final code, each on copies of the committed console files (the static modules,
`app.js` and the harnesses), every bar scenario (249), every list scenario (57) and the helper's
test run against it, the working tree untouched; each red as written down and in nothing else,
but one:

- C1, the listener's registration removed: the list's switch case (two checks) and the helper's
  case and guard; the bar's cases stay green, since the bar clears the claim as it hands the
  focus on, and so does the list's crumb case, whose claim the hand-off ended before the reader
  moved.
- C2, `keepFocus`'s claim read removed: the bar's refused switch (two), empty bar (one), lost
  answer (two), operator page (two) and albums (two).
- C3, the line that gives a live control its own claim back removed: the empty bar's case.
- C4, the heading on Now Playing alone again: the albums' hidden-bar check and the albums' Stop
  case (two).
- C5, the claim's clearing removed: the operator page's case (two); elsewhere the landing ends it.
- C6, the list harness's landing not told: the list's switch case (two).
- C7, the rule reverted whole (the three files as at `9765d671`): exactly the base run's reds.
- C8 was written down as route()'s claim read removed and run as `const live = typing;`, which
  also counts the body itself as a focus to keep: it reddened Now Playing's crumb case and the
  two new list cases' redraw checks, and left the predicted switch case green. The prediction was
  for another mutation; it is recorded as a control that missed, not as a pass. C8b, the claim
  read alone removed (`null` for the body), predicted before it ran: the switch case's two checks
  after its redraw, the heading taking the focus while the switch runs and Play none after; met,
  and nothing else.

Every bar scenario (249) and every list scenario (57) pass at the final code, as does the whole
admin package. The tests and harnesses gained 373 lines and lost 42, comments included, above the
design's "about 250": the five cases its four did not hold (the operator page apart from the
albums, the menu's refusal, the empty bar's Play, the lost answer with its record held, and the
albums' Stop) each answer a point its review asked for. The design's variant summary for the
crumb case's album, so that a variant job's own event reaches the redraw, was not added: the
redraw is dispatched as `rerenderView` dispatches it, through boot.js's shipped listener, and the
variant event's path to `rerenderView` is unchanged and not run by these cases.

### What the review asked, and the answer

- A switch's end: the claim stands through the `toBridge` and `toBrowser` phases alone; the
  lost-answer case holds the record's read back and judges the focus on both sides of it.
- A variant tray's failed refresh: the tray gives its switch its focus back before its
  `onSaved`, and a summary read that fails after a save redraws the album through `onChanged`
  (`rerenderView`): the switch is inside the view route() draws anew, so the heading takes the
  focus, as from an album's tile (`TestARedrawGivesTheHeadingAFocusItCannotKeep`); no case of its
  own, the tray's harness running no route().
- App.js's three `.disabled =` assignments of a computed value (the trash's Empty, the clear
  phrase's submit, the clear button) are no request's and make no claim; the sweep
  (`TestNoConsoleControlDisablesItselfOutsideSetDisabled`) refuses literals alone.
- The listener is registered after the publication; the function cut and the publication's
  pattern read neither.
- A boosted operator page focuses its `h1` alone and `main` has no tabindex, so a swap to a page
  with no `h1` leaves a bar's claim standing, as if the reader stayed, and a click where nothing
  focusable is tells no landing (measured below).
- `setDisabled` gives the focus back by `isConnected` alone, and its body is as it was: a
  browser's `focus()` does nothing on a control with no box, and the bar repairs its own (the
  empty bar's case).
- The open queue's rows are built anew and never disabled under the focus, so its redraw goes
  through `focusPanel` as before; no claim is made inside it.

### Measured in a browser

In a browser, a page with buttons, a link, a heading with a tabindex of -1 and a plain block in
a `main` with none, a capture `focusin` listener on the document heard exactly one landing for
each of Tab, Shift+Tab, a click on a link, a click on a button and a script's `focus()` on a
button and on the heading; and none for a focused button disabled (the focus on the body about
17 ms later, its blur then), a focused link removed (its blur during the removal), `blur()`, a
click on the plain block, the focused button hidden, or the window minimized and restored while
the focus was on the body. Two more facts: a disable, an enable and a `focus()` in one task
tell nothing, the focus never having left; and a window that regains the focus tells a landing
on the control that holds it, where no claim can stand.

### Not measured

In this round the claim's cases were measured in the harnesses' models alone, not end to end in a
browser: not in any engine, nor on a device, nor with a screen reader on the focus a claim leaves.
The facts under "Measured in a browser" were measured in one engine, not in a second. Some of these
cases were replayed later in one browser
(`ops/engineering-log/2026-12/2026-12-04-con025-pr-2-merge--feat-con025-now.md:21`). A redraw read
as a navigation where the tab's storage refuses a write is the follow-up backlog B1087's.
