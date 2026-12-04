## 2026-12-04 — CON025 PR 2: main merged in, the focus replayed on it, and the claim's Stop cases brought onto B1096

Main at `583bf90a` merged into this branch at `57bd147d` (`62341593`); B1093's 25 focus rows
replayed on main, on `57bd147d` and on the merge; one rules entry's long form moved to its History
file for the console's budget (`61991064`, one phrase of its provenance changed in `d532ce88`); and
the two cases of `TestTheBarSettlesTheClaimASwitchLeaves` the merge turned red, diagnosed and
brought onto B1096's rule in the bar harness alone (`196383bc`). No production file changes after
the merge.

### The merge

Main at `583bf90a`, which holds `6ab07003`, merged into `57bd147d` as `62341593`, its parents
`57bd147d` and `583bf90a` (their base `230e2cbf`). One conflict, in
`internal/admin/testdata/list_harness.mjs` right after `let bridgeNow = null;`: this branch's
`const posts = new Map();` beside main's `let manyAlbums = 0;` and its comment. Both are kept,
`posts` first (613-618 at the merge), each still declared once for the cases that use it: `posts`
at 605 and 2615, this branch's; `manyAlbums` at 582, 597 and 1927, main's.

### The focus replayed on main, this branch and the merge

The 25 rows of B1093's focus record, replayed in a browser at its five checkpoints (in the
handler that moved the focus, after a microtask, in the next frame's callback, a task after it,
settled) on main (`583bf90a`), on `57bd147d` and on the merge, the page given the window's focus
and the bridge's player answered by a stand-in. B1093's steps are unchanged but for two additions:
row 1 on Now Playing too, and rows 1 and 2's reach, by Tab alone and by Shift+Tab alone, each pass
a replay of its own from the settled landing (row 1's offer brought back first by one player
frame). The layout rows ran with and without a capture of the page just before each change, and
five more runs of each variant whose landing differed between builds. Each step is judged at its
settled checkpoint against the row's target; where main cannot run a step (it has no Now Playing
route), `57bd147d` and the merge are judged against the target and B1093's record at `57bd147d`.

| # | Row | main | `57bd147d` | the merge | `57bd147d` vs main | merge vs main | merge vs `57bd147d` |
|---|---|---|---|---|---|---|---|
| 1 | Escape after the offer is withdrawn (and on Now Playing; reach) | Escape: body; the withdrawal: This browser; Output reached by Tab in 35 of 36, by Shift+Tab in 1 of 36 | Escape: body; the withdrawal: the bridge's pick (enabled); the same reach; Now Playing: body, Tab 17 of 18, Shift+Tab 1 of 18 | Escape: body; the withdrawal: This browser; the same reach; Now Playing as `57bd147d` | same | same | same |
| 2 | A crumb set again on an ancestor link (four; reach) | body, four times; the bar not drawn (no player offered, nothing playing): neither Play nor Output drawn, neither reached | the same | the same | same | same | same |
| 3 | Play disabled, an entry back | body, then Play | Output, Output (the target) | as `57bd147d` | better | better | same |
| 4 | A request button, its answer | Scan now (the target) | the target | the target | same | same | same |
| 5 | Moved on, then nowhere, the answer | Scan now (target: nowhere) | body (the target) | body (the target) | better | better | same |
| 6 | Two request buttons | Scan now, Scan now | body, Re-evaluate (the target) | as `57bd147d` | better | better | same |
| 7 | A redraw takes out the focused crumb | body at the hand-off; the heading (the target) | Output; the heading | as `57bd147d` | better | better | same |
| 8 | A switch with Play focused; a redraw meanwhile | the empty bar: the heading (target Play); Now Playing not there | Play (the target); Now Playing the target | as `57bd147d` | better | better | same |
| 9 | A switch through the menu lands, the reader on Output, a link, Queue, the crumb | the heading, three times (targets Output, the link, Play); no crumb on the albums | Output, the link, Play, the heading (Now Playing and the albums) | as `57bd147d` | better | better | same |
| 10 | A switch refused or its answer lost, Play disabled | body then Play; the heading; the menu's case the target | Output, Output; Output, Output; the menu's case the target | as `57bd147d` | better | better | same |
| 11 | Refused for no player, Stop focused | operator page: body; albums: the heading; the last step's premise not reached | operator page: body, Stop live, body (the target); albums: the heading (the target) | as main (the premise not reached), its landings as `57bd147d`'s | same, to the refusal | same, to the refusal | same, to the refusal |
| 12 | Repaints with the album link focused | body, four times | the link (the target) | as `57bd147d` | better | better | same |
| 13 | That link turned to words | body; Now Playing not there | the opener (the target); Now Playing: Play (the target) | as `57bd147d` | better | better | same |
| 14 | Narrowed past 768 px, the link focused | body (both variants) | the opener (the target) | as `57bd147d` | better | better | same |
| 15 | The bar hidden whole by the lock screen | albums: body; Now Playing not there | the heading (the target), twice | as `57bd147d` | better | better | same |
| 16 | Narrowed, Shuffle focused | body; with a capture, body (5 of 5) | body; with a capture, More (the target, 5 of 5) | as `57bd147d` (More, 5 of 5) | better | better | same |
| 17 | Widened, More focused; passed over | body | body | body | same | same | same |
| 18 | A phone turned upright, Queue focused | body; with a capture, body (5 of 5) | body; with a capture, More (the target, 5 of 5) | as `57bd147d` (More, 5 of 5) | better | better | same |
| 19 | The pointer stops hovering | body | body | body | same | same | same |
| 20 | Queue opened, Escape, a removal, an append | Queue, Queue, body, body | the first entry, Queue, the panel, the same entry (the targets) | as `57bd147d` | better | better | same |
| 21 | The opener; leaving Now Playing three ways; Forward into it | not there | the heading at each (the target), as recorded | as `57bd147d` | same (the target, the record) | same | same |
| 22 | `/` on the albums; on Now Playing | the target; Now Playing not there | the target; the target | as `57bd147d` | same | same | same |
| 23 | Redraws: a tile, a hidden link, a moved search | the heading (the target) | the target | the target | same | same | same |
| 24 | A filter redrawn; a navigation from it | the field (the target), then body | the field, the heading (the targets) | as `57bd147d` | better | better | same |
| 25 | The back/forward cache | not there | not restored (no-store pages) | not restored (no-store pages) | — | — | — |

Counted with row 25 left out: `57bd147d` against main 15 better, 9 same, none worse (better:
rows 3, 5 to 10, 12 to 16, 18, 20 and 24); the merge against main the same; the merge against
`57bd147d` 24 same. The merge lands where `57bd147d` does at every step but the withdrawal of the
offer in row 1, where it keeps main's This browser (B1096 disables the bridge's pick, which hands
its focus to the other pick), and on More after a captured frame in rows 16 and 18 in 5 of 5 runs,
where main lands on the body in 5 of 5. Rows 1 and 2 land on the body on every build: once the
offer is back in row 1, Play is not drawn and Tab reaches Output in 35 presses of a 36-press pass,
Shift+Tab in 1 (on Now Playing 17 of 18, and 1); in row 2 the bar is not shown and neither Play nor
Output is drawn. Those two rows stay with B1093 and B1094. Row 11's last step brought the offer
back as the bar harness's case did, by `sampleNow()` and then the pick, and so on main and the
merge it reached no picked bridge, for the cause found under "Two of the claim's cases" below; its
landing is the target's on all three. With the offer back by a frame, the step is measured under
"Row 11's last step (round 9)" below.

#### Row 11's last step (round 9)

Measured on main `e274e26e` and on the PR's merge into it, `e251b105`, built here from its two
parents (`e274e26e` and `8f71e585` merge cleanly; the console's scripts are `8f71e585`'s), in the
bar harness case's order: the bar on the bridge's player at revision 3, playing; Stop focused, and
the switch to this browser started by the output's own pick, by program; before its answer, Stop
disabled, the focus on the body and Stop's `data-refocus="1"` on both builds and pages; the switch
refused for no player offered (409 `player_not_offered`), this browser's queue empty; then a frame
of revision 6, the pick of the bridge by program and a frame of revision 7, nothing focused by
script after Stop. Three replays a build and page; every cell held at all five checkpoints, in all
three:

| Build | Page | The refusal | Stop's claim | Revision 6 | The pick | Revision 7 | Target |
|---|---|---|---|---|---|---|---|
| `e274e26e` | the operator page | the body, the bar hidden whole | standing | the body | Stop, from the handler on | Stop | the body: missed |
| `e274e26e` | the albums | the heading, the bar hidden whole | standing | the heading | the heading | the heading | the heading: met |
| `e251b105` | the operator page | the body, the bar hidden whole | cleared | the body | the body | the body | the body: met |
| `e251b105` | the albums | the heading, the bar hidden whole | cleared | the heading | the heading | the heading | the heading: met |

The pick, not the revision-7 frame, makes Stop live again: with this browser's queue empty it makes
the bridge the output at once and sends nothing (`output.js` 1196-1202), and the frame repaints.
Every build and page ends with the bar on the bridge, Stop shown and enabled. On main's operator
page Stop's claim, never cleared, is given back by `setDisabled` as the pick enables Stop with the
focus on the body; on main's albums the same enabling spends it, the focus being on the heading,
which route() gave it at the refusal.

The reach from the settled landing, one fresh replay a key, is the same on both builds (Tab, then
Shift+Tab: the presses to Play, named Pause, to Stop and to Output; the cycle): the operator page
51, 53 and 4, then 2, 53 and 49, a cycle of 53; the albums 14, 16 and 20, then 31, 29 and 25, a
cycle of 44. From the body on the merge's operator page the keys start where Stop was, as they do
from main's Stop.

The last step's verdict, the merge against main, outside the totals: better (the operator page's
body where main lands on Stop; the albums the same).

### One rules entry moved

The merge left `.claude/rules/admin-console.md` at 100,222 bytes, over its 100,000. The long form
of "…and so does every other console error body that carried a filesystem error: what failed and
what to do, in words that name no path, with the error logged whole at Error" moved verbatim to
`ops/History-rules-admin-console.md` (`61991064`), its line now its bold title and its bold Don't
sentence, "**Don't write a filesystem error's text, or a path a request carried or resolved, into
a console error body; add a class with its remedy.**", and its pointer to the History file: 98,614
bytes. `d532ce88` changed one phrase of the moved long form's provenance, which now says "a review
of the integrated branch" (`ops/History-rules-admin-console.md:392`).

### Two of the claim's cases, red after the merge

The gate on the merge, the move staged, was green but for two cases, in `make test` and in the
console's verbose run alike: `TestTheBarSettlesTheClaimASwitchLeaves/OnAnOperatorPage` and
`/OnAPlayerPageOffNow` failed their second check, "the player offered again, the bridge's Stop
live again: it takes nothing, the focus staying on the body" (`[false,"body"]`) and "… on the
heading" (`[false,["H1",""]]`); their first checks and the four other cases passed. A probe in
`aStopClaimAsThePlayerGoes`, never committed, read the bar at three points (lines of `output.js`
and `nowplaying.js` at `d532ce88`):

- (a) After `sampleNow()`: `offered` false, `notOffered` true, `canPick` false, `pickWhy` "The
  bridge offers no player now", the state's revision 3, and no request: the count of `GET now`
  requests was 2 before the call and 2 after it, so the case's revision 6 was never asked for and
  there was no answer for `take` to refuse. The switch-out's typed refusal `player_not_offered`
  had withdrawn the offer before it (807-808), and `sampleNow` returns at once while the offer is
  withdrawn (643).
- (b) Across `pick("bridge")`: no request sent (no POST), the pick answering
  `{ refused: "not_offered" }` (1414: `canPick`, 1401-1404, false while `offered` is false), this
  browser still the output.
- (c) After the revision-7 frame: `take` accepted it (570, 574), so `offered` and `canPick` were
  true, but nothing had moved the output from this browser, so the bar drew this browser's
  (`nowplaying.js` 703-704, `bridgeChosen` 57-59): shown, the empty strip a box that offers its
  player keeps (714-715); the bridge's Stop hidden (`showBridgeControls(false)`, 710 and 815) and
  still disabled, as the switch had left it (790), never live; the focus on the body on the
  operator page and on the heading on the albums.

The verdict: the case assumed the rule before B1096. B1096's record says "`sampleNow` asks nothing
once `offered` is false (643)"
(`ops/engineering-log/2026-12/2026-12-04-b1096--fix-b1096-withdrawn-offer-pick.md:144-145`) and "A
box that offers its player again with no new state shows no offer until its next accepted state,
as at the base: `sampleNow` asks nothing while the offer is withdrawn (643)" (:182-183), and
`output.js` says a withdrawn offer "comes back only with a state take accepts" (674-675). The case
brought the offer back by a `GET now`, which that rule no longer asks; production contradicts no
stated rule.

### The fix (`196383bc`)

`aStopClaimAsThePlayerGoes` brings the offer back as `TestTheOfferBackMakesTheBridgesPickLiveAgain`
does, by a stream frame of a revision above every state taken (6; the case had taken 3) and a
settle, in place of the `GET now` handler and `sampleNow()`. The pick, the revision-7 frame, every
check and its words, and the wrapper's counts (2 and 2) are as they were; the case's comment says
how the offer comes back. Four lines added, four removed, in `bar_harness.mjs` alone.

- Red first, at `d532ce88`, the two cases: check 2 of each red, `[false,"body"]` and
  `[false,["H1",""]]`; check 1 of each green.
- Green: the six cases of `TestTheBarSettlesTheClaimASwitchLeaves`, three runs, every case passing
  each time.
- The fixture control, `d532ce88`'s `GET now` handler and `sampleNow()` put back, predicted in
  writing before its run: the two cases red at check 2 alone, with the same details, the other four
  green. As predicted.
- The focus control, `null` in place of `document.querySelector("[data-refocus]")` in `keepFocus`
  (`nowplaying.js:308`), predicted in writing before its run: both Stop cases red at check 1 and
  at check 2, the second with Stop live and the focus on it; every check of
  ARefusedSwitchLeavesPlayDisabled, APlayThatTakesItsBoxAsTheSwitchLands and
  AnAnswerLostLeavesPlayDisabled red; ThroughTheMenuNoneIsMade green. As predicted, check by check,
  nine checks red over five cases: the Stop cases' first check `[false,false,true]` on the
  operator page and `[true,false,"BODY"]` on the albums (the claim left standing as the bar hides),
  their second `[true,["BUTTON","Stop"]]` on both; the refused switch's `[true,"bridge",true,"body"]`
  and then the focus on Play; the empty bar's Play with the focus on the body; the lost answer's
  `[true,"unconfirmed",true,"body"]` and then the focus on Play.

Each control was taken back out, and the tree read clean, before the next.

### The gate at `196383bc`

The tree clean before and after. `make fmt` rewrote nothing; `make vet` clean on the host and for
windows, darwin, linux/386 and linux/arm; `make docs-check` clean; `make test` (race, uncached,
`P=8`) ok, 95 packages passing and 16 with no test files, none failing (`cmd/bridge` 2,082 s,
`internal/manifest` 1,672 s and `internal/admin` 1,621 s of the 45-minute timeout);
`make build-all` built its six binaries. `internal/admin` once more, verbose: ok in 297 s, each of
the bar harness's 256 scenarios and the list harness's 59 passing by name, none skipped; the
package's seven skips are its case- and normalization-folding volume cases, on a volume that
folds neither. B1096's ten suites, three runs: 30 PASS lines, each name three times, no SKIP:
`TestAWithdrawnOfferDisablesTheBridgesPickAndSaysWhy`,
`TestAWithdrawnOfferSaysWhyWhereTheBridgeWasChosen`,
`TestAWithdrawnOfferSendsNoSwitchFromABrowserWithAQueue`,
`TestAWithdrawnOfferIsSaidBeforeTheFirstState`, `TestTheOfferBackMakesTheBridgesPickLiveAgain`,
`TestAGetNowAskedBeforeTheWithdrawalLeavesItWithdrawn`,
`TestAGetNowWithANewerStateBringsTheOfferBack`,
`TestARefusalBeforeAdmissionEndsTheSwitchToTheBridge`,
`TestAStartWaitsToKnowWhetherAPlayerIsOffered` and
`TestAPickThatGoesDisabledHandsItsFocusToTheOtherPick`.

### Not measured

Row 11's last step on `583bf90a` and `62341593`, whose replays reached no picked bridge
(`57bd147d`'s reached it by its `GET now`): it is measured on `e274e26e` and `e251b105` instead,
under "Row 11's last step (round 9)". Row 25's state, its page not restored from the back/forward
cache (no-store pages). The rows in any other browser.
