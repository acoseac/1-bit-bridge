## 2026-11-30 — CON025 PR 2: the focus a queue redraw, a control disabled under it and a bar hidden on Now Playing left behind

#1595's review after the keyboard entry's fixes found three more ways the console's keyboard
focus went where it should not, and two smaller items. Each was shown red in a test first, its
failures written down before the run, or pinned by a case of its own; each fix has a negative
control. The tests first in `c5064ba8` (against `47eb6726`'s production files, which that
commit leaves as they were), the fix in `daea7321`; the width's and the hover's cases in
`51257ca4`, the width's fix in `60251c92`; the keyboard entry's browser paragraph corrected in
`e311cd20`; then the rules and this entry.
Against `47eb6726` the production files gain 38 lines and lose 24, in `nowplaying.js` alone; no
shell file, template, `app.js`, `audio.js` or `output.js` changes.

### Confirmed, and fixed

- **A redraw of the open queue moved the focus to another entry.** `paintPanel` builds every row
  again whenever the queue's key moves (its read, the state's `queueRev`, whether the read is
  behind, the selection, the entry heard, the commands), and `keepFocus` then gave the focus to
  the panel's first live control. With an entry's Remove focused, another controller appending
  an entry while the queue was read again (every pick by position disabled meanwhile, the read
  behind the state's `queueRev`) left the focus on the first entry's Remove, so Enter removed
  another entry than the one the reader was on; once the read answered, on the first entry's
  pick. Each control of a row names its action and its entry's id (`data-action`: `index 13`,
  `delete 13`), and a redraw that takes out the control holding the focus gives it to the same
  action of the same entry while that is live, else to the panel itself, never to another
  entry's. Opening the queue still focuses its first live control, and a focus on the panel
  stays there through later redraws: none of them moves it, so the panel's focusout check has
  nothing to hear.
- **A control disabled under the focus kept nothing.** On Now Playing, Play focused on a stopped
  bridge with one entry queued; another controller removed the entry, the engine offered no play
  (the publisher's `commandsOf`), and `renderBridge` disabled Play. The browser's focus fixup put
  the focus on the body, and `keepFocus` returned because Play kept its box. A control the bar
  disables under the focus counts as gone: the focus goes to the next control the bar shows and
  takes, Output on Now Playing, which draws no More, and where Output has no box, the page's
  heading. An output's switch disables the bridge's commands only while it runs; the focus of a
  control it disables is left to `setDisabled` (app.js's, which the player's modules reach
  through `window.BridgeControls`), which gives it back as the switch ends, as before. The
  switch's predicate is one helper (`switching`), which `renderBridge` reads too.
- **A bar hidden whole on Now Playing left the focus nowhere.** On a box that offers no player
  (GET now's typed `player_not_offered` refusal) this browser's bar hides with its track. The
  lock screen's Stop (`clearQueue`) empties the queue, the bar hides, and every control
  `keepFocus` could choose was inside it. On Now Playing the page's heading (`#player-title`,
  outside the view, its tabindex -1) takes the focus; on any other page nothing does, as before.
  A queue's own end pauses and keeps its track, so the bar stays there.

### The smaller ones

- **A width between the breakpoints.** A window zoomed to a width between 768px and 769px
  matches neither `(max-width: 768px)` nor `(min-width: 769px)`, so a finger's one row from 769px
  gives way to the three zones, More with it, while none of the four conditions the bar followed
  changes, and the focus stayed on More with no box. The bar follows `(min-width: 769px)` as well:
  the focus goes to Play.
- **A main pointer that stops hovering.** No case took the hover's condition apart from a change
  of width: with its listener deleted the rotation's case stayed green. One now changes the hover
  alone (`(hover: none)` hides the volume), and the focus on the volume goes to Play.
- **The keyboard entry's browser paragraph** named how the measurement was driven. It gives the
  browser, the simulated player, the input conditions and the runs since; its viewports and the
  focus destinations it observed stand as they were.

### Tests first, and their controls

The bar harness's `/now` fixture draws the page's heading as `player.html` does, before the view
and outside it, with its tabindex; a case that needs the console's own `setDisabled` gets app.js's
function and its publication on `window`, cut from `app.js` by its Go test
(`sharedControlsScript`) and run in the harness, never `ui.js`'s plain assignment. Every existing
bar scenario passed at the base with them.

Written down before the run and met, against `47eb6726`'s production files:
`TestTheOpenQueuesFocusStaysOnItsEntryAcrossARedraw` red in its four checks (the first entry's
Remove while the read was held, twice; the first entry's pick once it answered; a transport
command and no removal from Enter); `TestTheOpenQueueHoldsTheFocus` red in the one check whose
expectation changed, its focused entry removed (the next entry's pick where the panel itself is
wanted), green in its other ten; `TestADisabledControlHandsItsFocusOn`'s Play case red in both
checks (the body), its switch case green in both, the behaviour kept;
`TestNowPlayingsHeadingTakesTheFocusWhenTheBarHides` red on Now Playing (the hidden album link)
and green off it. Against `daea7321`: the width's case red (More, with no box), the hover's green.

Controls at the final code, each run on a copy of the committed player modules, every bar and
list scenario run against it, the working tree untouched, every one red as written down and in
nothing else: N1, a redraw's focus back to the first live control: the redraw case's four checks
and the open queue's removal check; N1b, a Remove named by its row, not its entry's id: the redraw
case's two checks after the read moves the entry up a row (the next entry's Remove takes the
focus, and Enter removes it); N2, a disabled control kept as shown: the Play case's two; N2b, the
switch's exemption dropped: the switch case's two (the focus handed to Output, which keeps it after
the switch); N3, no heading as the last resort: the hidden bar's case on Now Playing and the Play
case's heading check; N3b, the heading off Now Playing too: the hidden bar's case off it; N4, no
`(min-width: 769px)`: the width's case; N4b, no `(hover: hover)`: the hover's case.

Every bar scenario (243) and every list scenario (45) pass at the final code, as does the whole
admin package.

### Left for later

- The page's own words for its two ways back after a boost from an operator page (the crumb names
  Albums, the browser's Back returns to the operator page), as the keyboard entry left it.

### Not measured

In this round these three were measured in the bar harness's model alone, not in a browser: not in
any engine, nor on a device, nor with a screen reader on the open queue or the heading. Some of
these cases were replayed later in one browser
(`ops/engineering-log/2026-12/2026-12-04-con025-pr-2-merge--feat-con025-now.md:21`).
