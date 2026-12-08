## 2026-12-01 — CON025 PR 2: a page drawn again at its entry's URL keeps the focus an output's switch leaves

#1595's review after the recovery entry's fixes found one more way the console's keyboard focus
went where it should not. It was shown red first, through the shipped listener, its failures
written down before the run, and the fix has negative controls. The tests first in `4f6c3b62`
(against `d121fad0`'s production files, which that commit leaves as they were), the fix in
`a8481d5c`; the first entry's correction in `a0190ad4`; then the rules and this entry.
Against `d121fad0` the production files gain 9 lines and lose 2, in `boot.js` alone; no other
player module, shell file, template, `app.js`, `audio.js` or `output.js` changes.

### Confirmed, and fixed

- **A switch of the output that landed gave the page's heading the focus.** On Now Playing,
  This browser picked from Output's menu: `pickOutput` closes the menu, starts the switch and
  puts the focus back on Output while the request runs. When the switch lands, the output's
  listener (`wireOutput`'s `onOutput`) draws the route again in place, and route()'s focus rule
  gave the heading the focus unless the search field or a list's filter held it: the focus left
  Output, left Play where `setDisabled` had just given it back, and left whatever the reader had
  moved it to meanwhile. `TestADisabledControlHandsItsFocusOn`'s switch case mounts the bar
  alone, with no listener and no route, so it passed with the defect.
- **The rule.** On a redraw at the URL its entry held, a focus its rendering keeps stays where it
  is. A redraw is the page shown, its history entry and its view (`redraw`), at the URL that
  entry last recorded (`recordedURLs`): the router records it as it routes and a list's filter as
  it moves the URL in place, while a sort's or a search's words move it with the route itself,
  so a page whose query changed is entered as before. A focus its rendering keeps is on an
  element shown (`getClientRects`) outside the view, the crumb and the toolbar, which route()
  draws anew: route() decides before the view renders, and a control the view shows at the
  decision (an album's tile) falls to the body once the view is rebuilt, so the rule judges by
  where the element is, not by whether it is shown then. The body is kept only where a control
  holds a focus `setDisabled` is to give back (its `data-refocus`). The search field's and a
  list filter's exceptions stand as they were, and a navigation focuses the heading as before.
- **The order.** The output's listeners run as boot() registers them: the bar's subscription
  (`mount`, in `nowplaying.js`) before the redraw's (`wireOutput`). So when a switch lands the
  bar has painted its end, handed the focus on from a control the end takes away, and
  `setDisabled` given Play its focus back, before route() decides. A redraw before that paint,
  which the other order makes, as a redraw while the switch runs does, finds the focus on the
  body and Play's focus still to be given back, keeps it, and Play takes it as the switch ends:
  the rule holds in either order.

### Tests first, and their controls

The list harness boots the shipped `boot.js`, `views.js` and the bar, the output's listener and
route() among them. It now keeps the focus as a browser does where these cases need it: a focused
control disabled leaves the focus on the body; a `data-` attribute and its `dataset` entry are one,
so a selector finds `data-refocus`; it answers a POST a case sets (a switch to this browser that
lands, its record done with its handover, held until the case lets it go); and it runs app.js's own
`setDisabled` and its publication on `window` before `boot.js`, cut from `app.js` by
`sharedControlsScript`, as the bar's harness does. An element there has a box unless it or an
ancestor is hidden, a case folds it (a stylesheet's display: none the harness does not compute), or
player.css hides it under the view's name on Now Playing: the harness reads that rule's list (the
shell's sections, search field and toolbar, the bar's More and its opener) and asks the document
for `#player-view[data-view="now"]`, so the boxes route() and the bar ask for follow the view
route() names. On Now Playing More has no box, so the bar hands the focus on from the Queue a
switch takes away to Play. Every list scenario that stood before (45) passed at the base with these
changes.

`TestAnOutputSwitchKeepsTheFocusWhereItIs`'s six cases, each requiring the redraw itself (Now
Playing's crumb, or the albums' toolbar, made anew), since a listener's fault is its own
(`output.js`'s emit): Output, where This browser is picked from its menu, on Now Playing and on the
albums once their filter has moved their URL, and Back from it to the albums' heading; Play,
focused as the switch starts, its focus noted by `setDisabled` as the switch disables it and on
the body, then given back as the switch lands, and past a redraw while the switch runs; the
console's navigation link the reader moved to; and Play where the bar hands it the focus from
Queue. `TestARedrawGivesTheHeadingAFocusItCannotKeep`'s four: Now Playing's crumb as a switch
lands, an album's tile as a variant job draws the albums again, the console's navigation link
once a stylesheet gives it no box, and Output's where a search commits the query typed before
the reader moved on.

Written down before the run and met, against `d121fad0`'s production files: the six cases red in
their keeping checks, seven in all, the heading holding the focus (Output's case green in its
pick, its redraw and Back's heading; both Play cases green in the disabled Play's noted focus);
the four green.

Controls at the final code, each run on a copy of the committed player modules, every bar and
list scenario run against it, the working tree untouched, every one red as written down and in
nothing else: R, the rule reverted alone (`boot.js` as at `d121fad0`): the six cases' seven
keeping checks, the four and the navigation green; K1, the URL's condition dropped: the search's
case (Output kept); K2, the view, crumb and toolbar no longer excluded: the tile's case (the body
once the grid is rebuilt); K3, the box's condition dropped: the hidden link's case; K4, a focus
`setDisabled` is to give back not counted: the redraw while the switch runs, its two keeping
checks; K5, the body counted as a focus: the crumb's case (the body kept).

Every bar scenario (243) and every list scenario (55) pass at the final code, as does the whole
admin package.

### The first entry's record

The first entry named the harnesses' runtime and the command that restored a control's file. Both
are gone; the procedure, the CI coverage and the results stand as they were.

### Not measured

In this round the redraw's focus was measured in the list harness's model alone, not in a browser:
not in any engine, nor on a device, nor with a screen reader on the focus a switch leaves. Some of
these cases were replayed later in one browser
(`ops/engineering-log/2026-12/2026-12-04-con025-pr-2-merge--feat-con025-now.md:21`).
