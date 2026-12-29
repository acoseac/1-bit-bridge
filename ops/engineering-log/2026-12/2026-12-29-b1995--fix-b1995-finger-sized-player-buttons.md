## 2026-12-29 — B1995: the player bar's buttons are finger-sized for every pointer, and one opens Now Playing

With a mouse on a wide window the buttons of the web player's bar were small, Now Playing's the same, and nothing
showed how to open Now Playing: a user had found it by clicking on the cover. Every button of both is 44px at least
now, whatever the pointer, and the bar has one that opens Now Playing. The rule is in `.claude/rules/admin-console.md`,
"Every button of the bar, on Now Playing too, is 44px at least", and its reasons are in
`ops/History-rules-admin-console.md`; what changed for Now Playing is in both files' entry on that page.

### On 4b341152d, which this builds on

`.np-btn` was 40px and `.np-btn-sm` 32px with a 16px glyph, 2px apart. Both were 44px only up to 640px and wherever a
coarse pointer is. The opener, the link over the cover, draws nothing.

Measuring the base showed two more faults:

- The three zones' side columns were equal at any cost. On a player page the bridge's format chip lay over the
  transport's buttons at every mouse's width measured from 768.5 to 1440px, over five of the six at 1024px.
- A window zoomed to 768.5px met neither the phone's rules nor those from 769px and got the three zones, under a finger
  too, where the chip lay over the buttons and the seek.

### Settled

- **One floor, `.np-btn`'s own, for every pointer and width.** No block restates it, and `.np-btn-sm` has the smaller
  glyph alone.
- **What the three zones hold comes before their symmetry.** The words keep 180px with the cover, the extras what they
  hold, the centre its transport. Where there is room the two sides are equal and the transport is in the middle.
- **Where they don't fit, a mouse gets the one row with More that a finger has,** its times and seek in a row under the
  buttons. A finger's seek stays in More.
- **One query says where that is,** in player.css and in nowplaying.js. It takes in the phone's, so no width falls
  between two layouts.
- **Two bounds, 1220 and 1310px.** The zones begin at the first. This browser's volume and the bridge's chip come at the
  second: with them the zones would begin past 1280px, the width of many laptops. Mute stays, and Now Playing shows
  both.
- **The bar's spacing keeps its pixels whatever the browser's font size.** `.npbar`'s own rule sets app.css's spacing
  scale, which is in rem, to the pixels it has at a 16px root, for the bar and Now Playing. The output menu and the
  queue, which stand beside the bar, keep the page's scale.
- **The bridge's volume is drawn nowhere.** It is disabled while the bridge's player is chosen and took 84px.
- **The button is the opener's link made again,** so every router takes it as it takes the opener. The one row draws it
  only where the words keep 120px beside the cover. Elsewhere it is in More's rows, but for a short window's from 720px,
  where it would cost the words their floor.
- **The focus on it goes to the opener** when a layout hides it, since that opens the same page. A press of More runs
  through `keepFocus` for that: a browser may focus no button a click presses, so with More opened in a short window the
  focus had stayed on the button its rows leave out.
- **A window widened past the one row folds More,** which the three zones do not draw.
- **The extras stand in the third column by name.** This browser's empty strip draws no centre, so its Output had stood
  up to 259px in from the bar's right end.

Two things came out of measuring the first version again with each output's longest chip. The chip's words ended 2px
from the new button, inside its focus ring; they stand 8px clear. And the centre's floor was `max-content`, which counts
the width a range input has by default, each browser's own; it is `min-content`, which the seek adds nothing to. The
first bound had been 1200px, 15px short for this browser's longest chip.

### With a larger font

The bounds were measured at a font of 16px, and a browser can have its own set larger. The bar's padding and gaps were
steps of a scale in rem, so they grew where the buttons and the widths the layouts turn at did not, and the bar clips
what does not fit. On a player page with both columns on the left and a classic scrollbar, each output's longest chip
and times past an hour, 32 cases at each size: a mouse from 1220 to 1440px, and a finger and a touch laptop at 769 and
1024 by 500px, More folded and open.

| The browser's font | 16px | 20px | 24px | 32px |
|---|---|---|---|---|
| A control in the bar's padding or cut off, before | 0 | 3 | 8 | 14 |
| Of those, cut off | 0 | 0 | 2 | 9 |
| Either, after | 0 | 0 | 0 | 0 |

At 32px the bar cut 25.6px of this browser's Mute off at 1220px, 28.5px of the bridge's at 1310px and, with More open at
1024 by 500, 16px of Repeat and of More under a finger and 31px on a touch laptop. Now Playing ran 14px sideways at
320×568 and 55px at 568×320. A wider sweep, windows from 320 to 1920px wide and from 320 to 900px tall, had 49 of its
2,496 cases wrong and has none now. Now Playing and the docked bar at a font of 32px, the menu and the queue opened in
each window, had 8 of 290 wrong, all of them Now Playing's, and have none now.

At 16px nothing moved: in 946 cases every box of the bar and of Now Playing stands where it stood, to a thousandth of a
pixel. The title's own size is in rem and still grows, as a reader with a larger font wants: at 32px this browser's
three lines of words make the bar 97px tall, where it is 81px at 16px, and the output menu stands 8px above it all the
same.

Writing the pixels into each rule that takes a step was tried too, and left out the phone's own gaps: at 320px with a
32px font More's transport still ran 7.5px into the padding at both ends. One rule sets them all now.

### Measured

In headless Chrome 159, on a bridge on loopback whose player's answers came from the script: a track, a queue, times
past an hour and each output's longest chip. A player page with both columns on the left and an operator page; a mouse,
a finger, and both (a touch laptop), the mouse's and the laptop's windows with a classic 15px scrollbar; widths from 320
to 1920px and half a pixel on each side of every bound; 500 and 501px tall as well; More folded and open.

| | Before | After |
|---|---|---|
| Cases | 924 | 1,032 |
| A control over another, or cut off | 83 | 0 |
| Smallest button | 32×32px | 44×44px |
| Smallest gap, a mouse's and a finger's | 1.5 and 8px | 2 and 8px |
| The bar in the three zones | 80.8px | 80.8px |
| The bar in a mouse's one row, this browser's and the bridge's | | 94.8 and 84.8px |

What decides the bounds is the player page with both columns (468px) and the scrollbar. This browser's buttons and chip
need 1214.5px there and the bridge's buttons 1195px; with the volume 1300.5px, with the bridge's chip 1306.5px. The font
was DejaVu Sans, which is wider than most systems' own.

Now Playing at 320×568, 568×320, 1024×768 and 1440×900: the smallest button 44×44px (32×32px under a mouse in the two
wide windows before), 8px apart at least, nothing cut off or over another. At 568×320 it scrolls, as it did.

WebKit, headless too, measured 436 of these cases with the same layouts, the same buttons and nothing wrong. It draws no
classic scrollbar on Linux, so its windows were 15px wider inside.

### Left as it is

- The heights of the seek and the volume, the menu's picks, the queue's rows, the sections and the crumbs.
- The seek of the three zones is shorter on a player page: 171px in this browser and 182px with the bridge at 1440px,
  where it was 342px, and 136px at the least, this browser's at 1220 and 1310px. The centre is as wide as its transport
  until the words and the extras have theirs.
- The transport leaves the bar's middle where the extras need more than their side: on a player page, beside this
  browser's longest chip, by 26px at 1220px, 18px at 1280px, 67px at 1310px, where the volume has just come, and 24px
  at 1440px; with the bridge's chip by 51px at 1310px and not at all at 1440px.
- With More open the title keeps 56px at the least, in a touch laptop's window of 769 or 1024px (95 and 86px before).
  The words' column there is 104px with the cover, as it was.
- The columns on the left have rules of their own from 769px, so a page zoomed to 768.5px still has a gap there.

### Tests

`bar_layout_test.go` is new. It reads from player.css's own cascade what the bar draws in a window, for each pointer
and output, More folded and open, so a width that no block covers is told. Its seven tests hold the floor and the
glyphs, a mouse's seek, each layout's controls, the zones' columns, the bar's room at every font size, the conditions
nowplaying.js listens to, and the button's glyph. Two more run the page's own scripts under node:
`TestTheBarsButtonOpensNowPlayingWhereTheOpenerDoes` and `TestAClickWithAModifierOnALinkToNowIsTheBrowsers`. The
opener's scenarios run for the button too, and the focus has three cases more.

The readers of the stylesheet are stricter than they first were, each after a defect passed the test that is there for
it: the chip's own rule is read for every property that could bring its one line back, Next is among the controls each
layout must draw, an `:is(…)` is read name by name, and two neighbouring heights are compared as two widths are.

Thirteen older tests say the new rule where they said the old one. With the tests as they are now, 21 are red on the
base's files: those thirteen and eight of the nine new ones. The ninth,
`TestTheBarHearsEveryChangeOfWhatItDraws`, is green there, since the old layouts' conditions were all listened to; it
holds the new ones, as its controls show.

### Controls

Twenty-five, each one change to a copy of the tree, each red on the test named for it, the unchanged copy green:

- `.np-btn-sm` back at 32px, and a floor of 32px in three `:is(…)` rules, Now Playing's mixed one, one of Output's
  attribute alone and one with that attribute first: `TestEveryButtonOfTheBarIs44PixelsWhateverThePointer`;
- the spacing scale left to the page, one step of it back in rem, a step set again under a finger, and a gap of the
  bar's own in rem: `TestTheBarsRoomIsTheSameAtEveryFontSize`;
- the button shown on the empty strip: `TestTheBarsButtonOpensNowPlayingWhereTheOpenerDoes`;
- the button outside what the player's navigation listens to: `TestTheBarsOpenerOpensNowOnAPlayerPage`;
- the button left out of the focus's fallback, More's press outside `keepFocus`, and a listener for 1024px where the
  stylesheet says 1023px: `TestTheFocusLeavesWhatTheBarFoldsOrHides`;
- `refs.row` with the old query: `TestTheOpenerCoversTheWordsWhereTheBarIsOneRow`;
- the seek hidden in a mouse's one row, and the rail drawn beside it: `TestAMouseKeepsItsSeekWhereverTheBarIsDocked`;
- the button's own widths not listened to, and a listener for 501px where the stylesheet says 500px:
  `TestTheBarHearsEveryChangeOfWhatItDraws`;
- Next left out of the phone's bar, alone and in one `:is(…)` with Output: `TestEachLayoutOfTheBarDrawsItsOwnControls`;
- `white-space: nowrap` in the chip's rule: `TestMoresChipLeavesTheTitleItsSquare`;
- the button drawn on Now Playing: `TestNowLaysTheBarOutInTheContentWell`;
- the button with More's glyph: `TestTheSpriteHoldsTheButtonsOwnGlyph`;
- the extras' column free to shrink, and the centre's floor at `max-content`:
  `TestTheThreeZonesGiveTheirControlsTheRoomTheyNeed`.

### Checks

On go1.27.5, linux/amd64, with the release tags: all of `internal/admin`, in parts from one binary (1,618 tests, 3,409
with their cases; seven skip, for want of a volume that folds case or Unicode forms). It ran with `-race` before the
bar's spacing and More's press changed, and the bar's 39 tests of then ten times over: no race. gofmt, `go vet ./...`
and `make docs-check` are clean. Of `cmd/bridge` only the tests that read the repository's sources ran. `make test`,
which is the whole suite, and `make build-all` were not run.

### Not verified

Safari, Firefox and a real finger, and the bridge's player with a real DAC: its answers came from the script. The larger
fonts were set as Chrome's own font size, through its DevTools; no other browser was tried with one.
