## 2026-11-30 — CON025 PR 2: the bar's focus and panels around Now Playing, and its page's styles, after #1595's review

The review of #1595 at `26d676bd` found the bar's own changes leaving the focus where nothing
showed it, its panels outliving the phone's navigation and a pagehide, and Now Playing's styles
losing three things the bar had. Each finding was shown red in a test first, its failures written
down before the run, or refuted from the code; each fix has a negative control. The tests first in
`274516c6`, the fix in `1ac94af8`, two later tests in `63f6462a` and `9773bc89` (each run against
`26d676bd`'s production files), then the rules, the corrected wording of a boost's swap and this
entry. Against `26d676bd` the production files gain 102 lines and lose 29 (the fix alone 97 and
25), in `nowplaying.js`, `boot.js` and `player.css` alone; no shell file, template, `app.js`,
`audio.js` or `output.js` changes.

### Confirmed, and fixed

- **The album's link lost the focus to playback.** `paintTrack` and `paintBridgeTrack` cleared the
  title and built its link again at every render, so a focused link left the document at this
  browser's next `timeupdate` (a repaint about once a second while it plays, `audio.js`'s
  throttle) and at each state of the bridge's, and the focus fell to the body. `paintTitle` keeps
  the element and moves its `href` and words with the album; a keyboard's Enter opens the album
  the bar shows.
- **The focus on what the bar's own changes hid, folded or took out.** A change of the one-row
  query's match (a window resized past 768px, a pointer added) made the title words under the
  opener, folded Shuffle, Previous, Stop, Queue and Mute behind More, or put More away in the
  three zones, and nothing moved the focus; `syncNow` closed the menu and the queue, both
  `<body>`'s children, with the focus inside them. In Chromium, the album's link focused at
  1024px and the window narrowed to 700px: the focus on the body. `keepFocus` runs each such
  change (the row's match, `syncNow`, pagehide): a focus left on a node with no box after it
  (`getClientRects`) goes to the closed panel's own button, else the opener where the title was,
  else More, which holds what the row folds, else Play, else Output; a focus elsewhere, on a node
  still shown, or taken by something else meanwhile stays. The same Chromium run since: the
  focus on the opener. The departures themselves did end on a heading (below), and route() now
  tells the bar only once its heading has the focus, so a route moves none into the bar.
- **The hamburger left the queue over the drawer.** app.js's `initMobileNav` stops its toggle's
  click (app.js:7385) and the bar listened for the click outside its panels on the document in
  the bubble phase, so it never heard it; the panels stand at z-index 41, over the top bar's 30,
  inside which the drawer's 50 counts. In Chromium at 320x568, the bridge's player with 34
  entries queued (the panel 284px tall, at its cap), the real toggle tapped: on Now Playing three
  of the seven links in the drawer's view hit the queue (Devices, Roots, Duplicates), on a docked
  bar five of six; since, the queue closes with its `aria-expanded` and every link in view hits
  itself. The bar hears the click on its way down (the capture phase), before what it lands on.
- **Now Playing's landscape cover met the words.** From 769px wider than tall, `.np-art` kept
  `width: 100%` beside its `margin-inline-end`, so the box ran past its column and the image, a
  column narrower than tall, filled it: a gap of 0px before the title, the chip, the times and
  the seek at 1024x768, 820x768 and 1440x900. `width: auto` there gives the box its column less
  the margin: 32px (`--space-6`) at all three, the image 254, 292 and 462px.
- **An album with no cover lost its square on Now Playing.** Its cover's box is given to the image
  there (no ground, radius or ring), so the note stood alone: its `::after` was the whole column
  (358x422.6 at 390px wide, 454x816 at 1440), transparent, at opacity .35. It is the square the
  cover would take since (`min(100cqw, 100cqh)`, centred by `margin: auto`: 358x358 and 422x422,
  0px off centre), on `--bg-elev` with the cover's 14px radius and ring, the note 35% of its
  colour, as faint as the pages'.
- **Smaller ones.** Where the opener covers the title (one row, off Now Playing) the title's words
  are `aria-hidden`, read once through the opener's name, which the first entry's long form said
  and the code had not done; the bridge's words for no track (Stopped, Nothing playing), which the
  opener does not name, stay read. The title's three lines clip its link's focus ring, so the ring
  is drawn around the title's block (`:has(a:focus-visible)`). A window 500px tall or less
  centred its rows whether they fit or not: at 844x340 and 667x320 in Chromium, touch, a title of
  119 characters, the chip and a notice, the first row began 22.8 and 19.7px above the bar's top,
  out of the scroll's reach; `safe center` (after a plain `center` for a browser that reads no
  `safe`) puts it at 0 since. At 844x390 the rows fit with 2.2px to spare, so that window cannot
  show it. A browser row's album, where the row names one, joins its artist under the title, as
  the bridge's does (the catalog's rows name none). `TestNowIsAPlayerRoute` checked the
  fragment's two layout marks together, so a fragment carrying the sidebar without `<html>`
  passed: run against such a leak, `26d676bd`'s assertion stays green, and each mark is checked
  on its own since.

### Refuted from the code, at `26d676bd`

- **"boostSwap replaces `<main>`, so the observer misses the swap."** app.js:9916 writes
  `main.innerHTML = html`: main stays, the element the observer watches (nowplaying.js:228-229),
  and `TestLeavingNowDocksTheBar`'s nav link to Stats runs app.js's own `boostSwap` and docks the
  bar. Our own words ("a boost replacing main") read that way; they are corrected in boot.js,
  player.css, nowplaying.js, the test's comment, the long form and the earlier entry.
- **"A departure leaves the focus on a control folded behind More."** `boostFocusMain`
  (app.js:9930) focuses the new page's heading in the task of the swap, before the observer's
  callback runs, and route() focused its heading right after `syncNow` (boot.js:782, :802): every
  departure ended on a heading. What the bar did on its own did not, the second finding above.
- **"The rail is never in Now Playing's times row up to 768px."** player.css's
  `@media (max-width: 768px)` (1145) places it for every bar (1179-1182: `position: static;
  grid-area: scrub; align-self: center`, clear of the times by `margin-inline`), and Now Playing's
  `.np-scrub` takes the area `scrub`; from 769px Now Playing hides it (1880).
- **"/now's display rules beat `[hidden]` and show a stopped bridge's dead times."** app.css:1242
  is `[hidden] { display: none !important; }`; player.css:1275-1279 hide the transport and times
  for this browser's empty strip alone, so the docked bar shows a stopped bridge's as Now Playing
  does, which the first brief's item on the stopped bridge set.
- **"`nowShown` is never reset in `mount()`."** `mount()` returns once the bar exists
  (nowplaying.js:62): one module's state serves one page, and route() asks `syncNow` at every
  route, a cold load's first among them; each harness case runs in a node process of its own, and
  `reload()` imports fresh copies.
- **"320px leaves no slack."** `--shell-gutter` is 16px up to 520px (app.css:1141-1142), and the
  first entry's Chromium runs found nothing past 320x568's width, every control in view.
- **"«» in the opener's name."** The first brief names it "Now playing: «title»", and the console
  quotes a title so elsewhere (`bridgeLine`'s "playing «title»").

### Not reproduced, fixed all the same

**"A back/forward cache can show Now Playing again with its queue open."** A real cross-document
round trip, `/stats` loaded, `/now` loaded, Queue opened, Back, Forward: Chromium (Chrome for
Testing 159) and WebKit 27.2 loaded both returns afresh, every pageshow's `persisted` false, and
Chromium said why, verbatim: `MainResourceHasCacheControlNoStore`,
`JsNetworkRequestReceivedCacheControlNoStoreResource`, `BrowsingInstanceNotSwapped`,
`BackForwardCacheDisabledForDelegate`; WebKit restored no console page with no interception at
all. A browser that does keep a no-store page would show it as it was left, so pagehide now docks
the bar: a pagehide listener added after the page's own read the queue open at `26d676bd` and
closed since, in both browsers.

### Tests first, and their controls

Written down before each run (`.tmp`, not tracked) and met exactly. Against `26d676bd`:
`TestTheAlbumLinkKeepsTheFocusAcrossPlaybackUpdates` red in its five checks (the focus on the
body, the link not the one focused); `TestTheFocusLeavesWhatTheBarFoldsOrHides` red in eight of
its ten (the focus on the body, on a folded Shuffle, on a queue entry or a menu pick inside a
closed panel) and green where the focus is meant to stay (the strip's Output, the three zones'
Shuffle); `TestTheOneRowTitleIsLeftToTheOpenersName` red in one of three;
`TestThePhonesNavigationClosesTheQueueAndTheMenu` red in its three;
`TestAPageShownAgainFromTheBackForwardCacheHoldsNoOpenPanel` red in its six; the three source
pins red; `TestLeavingNowDocksTheBar`, Forward added to its ways, and `TestNowIsAPlayerRoute`
green. The harnesses gained what these need: the focus fixup when a focused node is taken out
(the bar's), the boxes a node is laid out in (none hidden, out of the document, or folded by the
stylesheet where a case says so, which no script computes), a capture phase with a
`stopPropagation` that stops (the list harness's was a no-op, so the hamburger's case would have
passed at the base), and the shell's hamburger, run from the shipped `initMobileNav`. Every
existing case passed at the base with them. Two tests came after the fix: the departures,
the focus put inside the open panel and every focus recorded, move none into the bar on the way
(green at the base too, which moved no focus at all; its control below is its red), and a
browser row's album (red against the base's production files, "Ada Fields" alone).

Controls at `9773bc89`, the tree mutated, run and restored to a clean status each time, every
one red as written down: K1, the title's link built again (`if (href && a && false)`): six
checks, the five link checks and the three zones' link; K2, `keepFocus` moving nothing: ten
(the row's match three, leaving Now Playing three, the strip's menu, the cache's three focus
checks); K3, route() telling the bar before its heading has the focus: four (Back, the crumb,
the title and Forward each moved the focus to Queue or Output first; the nav link, a boost,
stayed green); K4, the click outside heard in the bubble phase: the hamburger's three; K5, no
pagehide: the cache's six; K6, no `aria-hidden`: one; K7 to K10, each style rule taken out: its
pin; K11, the artist alone: one; K12, the player shell carrying `<header class="sidebar">`: the
fragment's sidebar mark red, the page green.

### Rules

admin-console.md's Now Playing entry, its line and its long form: the title's words out of the
accessibility tree where the opener covers them and its link one element the renders keep; the
focus a change of the bar leaves on a node it hides, folds or takes out goes to a control the bar
shows, route() focusing its heading before it tells the bar; the click outside the panels heard
on its way down, and pagehide docking the bar; the landscape gap, the coverless square, the ring
and the short window's safe centring; and the tests that pin each.

### Left for later

- The page's own words for its two ways back after a boost from an operator page: the crumb names
  Albums and the browser's Back returns to the operator page, which only a comment says
  (views.js's `renderNow`).
- At 320x568 five of the drawer's twelve links lie below its scrolled box in both builds: the
  drawer scrolls, as it did before Now Playing.
- A track's end that turns this browser's bar into its strip while a transport control has the
  focus (the strip draws no transport): not looked at.

### Not measured

A browser that restores a console page from its back/forward cache; WebKit for the drawer, the
cover's gap, the coverless square, the short window and the focus across a resize; a screen
reader on the one-row bar.
