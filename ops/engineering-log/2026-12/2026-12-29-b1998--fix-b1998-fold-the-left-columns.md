## 2026-12-29 — B1998: the web player's two columns at the left fold down to icons

With a mouse on a wide window the two columns at the left of the web player, the menu and the Browse column, take a lot
of room, and a user asked for a way to show them as icons. Each has a button of its own for that now, and the choice is
kept in the browser. The rule is in `.claude/rules/admin-console.md`, "The menu and the player's Browse column each fold
to a strip of icons", and its reasons are in `ops/History-rules-admin-console.md`.

### On 737abd432, which this builds on

The menu is 248px wide from 1024px, the Browse column 172px from 769px. With their gutters a player page began 480px
from the window's left edge, a third of a 1440px window.

The Browse column's list stuck 16px below the window's top. Below 1024px the shell has a 65px top bar there, so on a
scrolled page at 900px "Albums" lay under it, with the keyboard focus on it too.

### Settled

- **A column's choice is an attribute of the root and one stored key.** Without them it is wide, so a browser that was
  never asked shows what it did.
- **The widths change in the two tokens that were there.** The page's grid, the grey band, the skip link and the bar's
  left edge already read them.
- **Each choice holds where its column is one:** the menu's from 1024px and the Browse column's from 769px. The drawer
  and the phone's strip have words whatever was chosen.
- **A word is clipped, never taken out,** so a folded link has the name it has wide, a pairing count and a media
  server's status with it. What takes the focus and could not be read at 64px is not drawn: Manage, the theme button,
  Sign out and the space meter's trash button.
- **The line on the home network leaves a mark.** The strip has no room for it, so where there is one a button with a
  warning sign stands at the menu's head, in view in a low window too. A press unfolds the menu and shows the line.
- **One function sets names and titles.** A button says what its next press does. A folded link has its word as a title
  while the column shows icons, so a window dragged narrower drops it and a wider one brings it back.
- **The Browse column sticks whole, its button with its list, clear of the top bar,** at every height, wide and folded.
  It is no taller than the window leaves over the bar, its list scrolls inside it, and a page's end does not lift it: it
  may stand in the page's 96px foot. The list's own scroll alone brings the section the reader is in into view.
- **A browser that refuses storage has the player too.** Reading its session storage threw, and the page stayed empty.
- **A folded Browse column stands in the middle of its grey band,** which has the gutter before it and 12px after.

Seven glyphs are new for the sections, drawn as the menu's are, and one for the two buttons. Folders takes the menu's
glyph for Roots. `spriteIcon` drew from the player's own set alone and takes the menu's too.

### Measured

In headless Chrome 159, on a bridge on loopback with a made-up library of 60 albums. The bar hides itself without a
track, so it had one loaded. The media servers' rows and the state of the bridge's player came from the script; the long
library name, the pairing request and the space to reclaim were the bridge's own.

The left edge of the page and of the bar, in px:

| | Both wide | The menu folded | The sections folded | Both folded |
|---|---|---|---|---|
| Albums at 1440, 1280 and 1024px | 480 / 468 | 296 / 284 | 360 / 348 | 176 / 164 |
| Albums at 1023, 900 and 769px | 216 / 204 | 216 / 204 | 96 / 84 | 96 / 84 |
| Albums at 768px | 20 / 0 | 20 / 0 | 20 / 0 | 20 / 0 |
| Albums at 390px | 16 / 0 | 16 / 0 | 16 / 0 | 16 / 0 |
| Devices and Now Playing from 1024px | 284 / 248 | 100 / 64 | 284 / 248 | 100 / 64 |

- **Pages.** Albums, one album, Folders, Now Playing, Devices and Settings at those eight widths, in the four states,
  light and dark, and again with a long library name, two media servers, a pairing request and space to reclaim: 768
  cases, no script error, no icon cut off, every folded link and both buttons 44px high at least, nothing of the bar
  outside it. Settings alone runs sideways, as it did.
- **A larger browser font.** At 16, 20, 24 and 32px, from 1440 down to 769px, in the four states and with all of the
  above in the menu, 80 cases: nothing leaves its column, and the folded links and both buttons are whole, on top and
  44px high at least. The first pictures at 32px showed the folded menu's space meter without its bar, since the meter's
  sides are in rem and the strip is 64px at every size. While the menu is folded they are in px now, and the bar is 40px
  wide.
- **The bar.** Its layouts turn at the window's width, and a folded column makes it wider. From 1440 down to 769px, in
  both outputs, More folded and open: 120 cases, nothing cut off or over another. At 1280px it is 797px wide beside both
  columns and 1101px with both folded.
- **What must not change.** 288 pairs of pictures that differ only in a choice their width ignores are the same bytes.
  With both columns wide the page beside them is the picture it was, but for smoothed edges at 900px, where no element
  has moved. In the Browse column the list begins under its button.
- **The first paint.** With both folded and the scripts held back half a second, none of some 150 frames of a load is
  wide, and nothing shifts that did not before. With the choice set late on purpose the same instrument sees 248 become
  64 and 172 become 52px, and a shift of 0.037.
- **A press on a scrolled page.** By mouse, Enter and Space from 769 to 1440px, 54 cases: the button is in view, on top,
  works and keeps the focus, with its ring for the keys. The browser holds the list where the reader has it, and
  unfolding returns to the exact scroll position.
- **Low windows.** 932x430, 900x320, 900x412, 900x501 and 1280x480, wide and folded, with the bar and without, on a long
  and a short page, with four, five and eight sections, by mouse, keys, wheel and touch: 102 cases. The button is whole
  and clear of both bars in each, before and after a press and at the page's end, and so is every link the keys reach,
  with its ring. A version before this one lost the button in 92 of them. WebKit gives the same places.
- **The Tab key.** It stops at the folded menu's button and links and at the Browse column's button and eight links,
  each in view with a ring. In the browser's accessibility tree every link has the name it has wide.

### Left as it is

- A window so low that the folded menu scrolls gives it a scrollbar, which leaves its button and links 38px wide, and
  44px high.
- With the button beside it a long library name is cut a little earlier while the menu is wide.
- An operator page is 1240px wide at most, so on a wide window part of the room a folded menu gives stays empty.
- Settings runs sideways while Tailscale is off, as it did: the hint there names the whole path of `bridge.yaml`, which
  cannot break, so how far depends on the path. Here it was up to 74px at 1024px, 65px at 769px and 134px at 390px. With
  the menu folded it fits at 1024px.
- Several tabs do not follow each other's choice.

### Tests

`columns_fold_test.go` is new, with fifteen tests. Thirteen run the page's scripts under node, over the page the console
serves, with its inline script, its sprite and what its two stylesheets hide or clip. Two read the stylesheets: each
choice's rules stand under its column's own width, the folded meter's sides are in px, and the Browse column sticks as
above, its list scrolling inside it. Each was red before what it tests was there, on the base's files or on a version
before this one, and so was `TestTheFourthStepOpensAMenuShownAsIcons`, for the words on closing the console.
`TestWhatStandsBesideTheSidebarFlipsWithTheShell`, which lets app.css name the shell's breakpoint in one form alone,
takes that query's complement too.

A first version hid Manage with a rule that lost to `#primary-nav a`, which gives every link of the menu its `display`:
it stayed on the strip and in the Tab order. `TestNothingThatTakesTheFocusIsOnlyClipped` found it.

### Controls

Sixty-five, each one mistake made alone in the committed code. Sixty-four turn a test red, among them these:

- the menu's words, and the sections', out of the page with `display: none`: `TestAFoldedLinkKeepsItsAccessibleName`;
- the menu's width set at every width, and the sections'; folded links lower than 44px; the space meter's sides in rem:
  `TestAFoldedColumnsRulesHoldOnlyWhereItIsAColumn`;
- the titles set at the first page alone, and the listeners registered at every page:
  `TestTheBrowseColumnAfterAPageSwap`;
- one `try` around both stored choices, and any stored value folding:
  `TestTheInlineScriptFoldsEachColumnOnlyForItsStoredChoice`;
- the choice written with no `try`: `TestAColumnFoldsWhereTheChoiceCannotBeKept`;
- a value stored for wide, the button not renamed, and the focus given away:
  `TestAPressFoldsAColumnAndAnotherUnfoldsIt`;
- a server's own title written over or taken, the titles following the stored choice, and no listener for the width:
  `TestAFoldedColumnsLinksCarryTheirWordsAsTitles`;
- an icon from the wrong set, a glyph the sprite lacks, and the icons drawn while wide:
  `TestEverySectionHasAnIconTheSpriteHolds`;
- Manage, Sign out and the trash button left on the strip: `TestNothingThatTakesTheFocusIsOnlyClipped`;
- the menu folded under `(min-width: 1024px)`, which leaves a gap below it:
  `TestWhatStandsBesideTheSidebarFlipsWithTheShell`;
- the list sticking alone or not scrolling, the column unlimited: `TestTheBrowseColumnSticksUnderTheShellsTopBar`;
- none or two observers of the list, or the window scrolled: `TestTheCurrentSectionStaysInsideTheListInALowWindow`;
- the mark at other widths, with no name or no glyph: `TestTheFoldedMenuKeepsAMarkForItsLineOnTheHomeNetwork`.

The last one, the menu not named again after a `sources` event, turns none red, and none could be: every media server's
link has a title of its own today. The call is there for a link that comes without one.

A review found two more cases in a low window, both mended with a test. A redraw or a change of size scrolled the link
with the keyboard's focus out of the list, and the column could get lower than its button. Four mistakes made for them
(the redraw, the observer, a navigation that keeps to the focus, no flex on the column) each turn their test red.

### Checks

On go1.27.5, linux/amd64: all of `internal/admin` passes without `-race`, 1,633 tests, one of them skipped for want of a
volume that ignores letter case. The new tests pass with `-race` too. gofmt, `go vet` of the package and the checks of
the documents are clean. Of the other packages all of `internal/consolelan` ran, and in four more the tests of what
changed, 354 of them in `cmd/bridge`, and they pass. `make test`, which is the whole suite, and
`make build-all` were not run.

### Not verified

Safari, Firefox, Windows and macOS, a screen reader's own voice, a finger on glass, real media servers and a real DAC.
