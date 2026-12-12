## 2026-12-11 — LOWS33: the Lows carried from B1021P3B and B1023

Branch `fix/lows33-console-lows`, from main `e07c410a6d618c88dc0687eef037038446aef8ec` (#1675). Commits: `2785c30e`, the
rail's Lows (B1021P3BFU items 1, 2, 3, 5 and 6); `39e4f526`, the album Delete's (B1023FU items 1 and 2); this record's.
The console's static JavaScript, its two harnesses and their Go wrappers, two rules lines and their long forms change; no
Go production line. Runs: Linux x86_64 (Ubuntu 26.04), Go 1.27.5 by its toolchain's own `bin` first on the path with
`GOTOOLCHAIN=local`, tags `ts_omit_webclient,ts_omit_debugeventbus`, TMPDIR on disk under the worktree, `CI=1`, every
scenario under the JavaScript runtime (v26.14.0).

### Premises

The carries cite `58fe9c01`; their items were read again at `b8c3b7b8` (#1673). No file cited here changed between
`b8c3b7b8` and `e07c410a` (`git diff --stat` over them is empty), so each cite is at `e07c410a`.

B1021P3BFU:

1. Held. The filter's commit (`commits += 1`, `views.js:1877`) turned the rail's `live` false (`:1737`), and the rail
   ended a scrub only at the finger's next move (`ui.js:402-409`) or its lift (`:410-417`), so the callout stayed up
   beside the old list; the list harness's element had `setPointerCapture` (`list_harness.mjs:263`) and no
   `releasePointerCapture`. Fixed here (A1).
2. Held. The record of where a pointer went down (`ui.js:314`) was cleared only by the next pointerdown or a live entry's
   click (`:331-334`); `owedUntil` took its deadline at the owner's pointerup (`:412`) and was cleared at a keydown
   (`:315`), the record not, so a touch's record on the rail swallowed one later click with `detail >= 1`, however late
   (`:335`). Fixed here (A2).
3. Held. `append` let the jump's pin go at every append (`views.js:1688`), whether or not a finger held the rail
   (`held`, `:1677`, set at `:1736`, cleared at `:1734` and in the lift, `:1738`). Fixed here (A3).
4. Held, as described: a jump pins and empties the list (`views.js:1767-1772`); any other load drops `container`
   (`:1773`) and leaves that element in the body until `paint` clears it (`:1724`) or the catch does (`:1791`). The
   carry names no fix: deferred (Left open).
5. Held. The lift wrote whenever its body was drawn and the route owned the page (`views.js:1738`), whichever load was
   latest; Back to the top's load (`:1741-1742`) left `held` as it was, and a jump's landing wrote nothing while `held`
   was set (`:1817`). Fixed here (A4).
6. Held. The owner's pointer going down again installed `{ id, bucket: null }` (`ui.js:397-398`), and the end read
   `jumped` from that new owner alone (`:413`, `:416`). Fixed here (A5).
7. Fixed by LOWS21 (its item 12): `TestAnArtistsAlbumsFrameQueuedBeforeABoostAppendsNothing` and
   `TestTheFavoritesFrameQueuedBeforeABoostAppendsNothing` (`list_harness.mjs:2154-2157`;
   `player_output_list_test.go:588`, `:594`).
8. Fixed by LOWS21 (its item 13): `2026-11-26-b1021-pr-3b-scrub-and-list--fix-b1021-console-rail-pr3b.md:64-66` names no
   script.
9. Fixed by LOWS21 (its item 14): `2026-11-26-b1021-pr-3b--fix-b1021-console-rail-pr3b.md:123` reads "an earlier reading
   of them".

B1023FU:

1. Held. `trashAlbum` wrote its answer on the album's Delete shown when it landed (`views.js:517-518`, `:530-531`),
   whatever files that Delete was made for; a Delete made while the request was out read "Deleting…", disabled
   (`:458-461`, `:489`), and nothing recorded its files. Fixed here (B1).
2. Held. `deleteButton`'s `same` compared the paths by position (`views.js:460`). Fixed here (B1).
3. Fixed by CON025: `.edition-btn` takes 44px under `any-pointer: coarse` (`internal/admin/static/player.css:523-527`),
   and `.edition-options` spaces the buttons `var(--space-2)` apart (`:1631-1634`), 8px (`app.css:214`).
4. Fixed by LOWS21 (its item 7): `2026-11-26-b1023-delete-redraw--fix-b1023-album-editions.md:23`.
5. Fixed by LOWS21 (its item 8): `bar_harness.mjs:7698-7709` takes the listener off in a `finally`.
6. Its pointer to main is wrong, and stays so: no entry is edited this round. Git's answers, nothing fetched:
   `git merge-base --is-ancestor a23aab63 b8c3b7b8` exit 0, the same for `4bb2f948` exit 1 (the clone holds it, "B1023:
   the earlier records say the item's scope and name no tool", on `fix/b1023-album-editions` alone);
   `a23aab63^{tree}` is `fde206ba`, and its subject "B1023: an album's editions shown one at a time (#1570)"; `ebebaf18`
   and `7f6535e4` are not in this clone (`git rev-parse` exit 128), so their trees were not checked, and
   `git for-each-ref --points-at ebebaf18` fails on the object (exit 129), beside LOWS24's finding that no ref of its
   clone held `ebebaf18` (`2026-12-04-lows-24--fix-lows24-tests-and-records.md:79-82`). B1023's commit on main is the
   squash `a23aab63` (#1570), and LOWS21's entry names `4bb2f948` as its merge (Left open). The B1023 entry's runs stay
   attributed to `ebe72076` (`2026-11-26-b1023-delete-redraw--fix-b1023-album-editions.md:39`). No historical CI result
   is claimed.
7. Fixed by LOWS21 (its item 9) for the engine and the runtime; the one word left there names a page's element. Its
   file-name half is no defect: `CLAUDE.md:135` names a later entry of one PR with a word, `b601-round-2` its example.
8. Fixed by LOWS21 (its item 10): the delete-redraw entry's `:25`.
9. Fixed by LOWS21 (its item 11): `internal/trash/overlap_test.go:20-22`.

### The changes

Lines at `39e4f526`.

**A1 (item 1).** The rail gains `retire` (`ui.js:437-445`), on the element `indexRail` returns, so `views.js` and the bar
harness take that element as before: while a scrub is under way it lets the owner go, hides the callout and releases the
pointer's capture, the `NotFoundError` of a pointer no longer active caught, and calls no `lift`, since the list ended
the scrub. `paint` keeps the rail it draws (`views.js:1699`, `:1760`), and the filter's `commit` calls its `retire` right
after `commits += 1` (`:1907-1910`); the rail still asks `live` at each event, which is how it learns that the route
moved on. A1 ends the scrub at the commit, where B1021 PR 3b's second entry
(`2026-11-26-b1021-pr-3b-scrub-and-list--fix-b1021-console-rail-pr3b.md`) chose the finger's next move or lift
(`:104-107`) and left the callout up until then (`:239-240`). The list harness's element records each
`releasePointerCapture` (`releases`). `indexRail`'s parameter list holds no parentheses, as
`TestAppJSHasNoCallsToDeletedHelpers` needs.

**A2 (item 2).** The record keeps its pointer's id and a deadline, none while it stands (`ui.js:318`). At the owner's
pointerup a record that is that pointer's, a touch's or a pen's inside the rail, takes the deadline `owedUntil` takes
(`:429-433`); a keydown drops a record that has one, as it drops `owedUntil` (`:321`); at the click a record past its
deadline is none (`:337`). A record with none, a touch still down or a pointer the rail does not own, keeps the rule it
had. The trade-off the carry accepts: a scrub's own click more than a second after its lift now jumps.

**A3 (item 3).** A flag of the jump's own load, `landed`, cleared where it pins (`views.js:1801`) and set at its append
(`:1710`), says whether its rows are in: never `loading`, which `page()` sets too, or the container's children, which an
empty answer leaves at none. `append` lets the pin go only while no finger holds the rail (`:1711`); the lift lets it go
once the rows are in (`:1764`), else their append does, `held` false by then; the filter's commit, beside its `retire`,
lets the hold go and the pin of a jump whose rows are in (`:1911-1912`), a jump whose rows are still to come keeping it
(item 4). `container` can be null at the lift and at the commit, and both ask.

**A4 (item 5).** The generation of the scrub's last jump, `heldGen`, is `renderGen` once that jump's load has begun,
taken only where the rail calls with a finger (`views.js:1760`), since the callback serves a key's jump and a mouse's
too; the lift writes only while that load is still the latest (`:1765`). Back to the top lets the hold go (`:1770`), so
its rows write their place as they land (`:1847`).

**A5 (item 6).** A gesture's end is one function, `finish` (`ui.js:404-411`): the callout hidden and `lift` heard where
it jumped. The owner's pointer going down again calls it before the new owner is installed and the entry taken
(`:414`), so the list hears the old lift before the new gesture's first jump; it sets no deadline, which a pointerup
alone sets.

**B1 (B1023FU items 1 and 2).** One helper, `sameFiles` (`views.js:504-508`), compares two path lists as sets, the same
paths in any order, and both the Delete built after an answer kept for it (`same`, `:462`) and the landing (`:543`) use
it. `deleteButton` records the paths each Delete was made for, by its button, in `madeFor`, a `WeakMap` beside
`trashing` (`:491`, `:502`). At the landing a Delete shown that was made for the files asked takes the answer, as
before; one made for other files is given back, `setDisabled(btn, false)` and "Delete…" (`:545-548`); a refusal is
handled as before. While the request is out a redraw's Delete still reads "Deleting…", disabled, whatever its files.

The comments that stated the old behaviour say the new: `ui.js:262-279`, `:352-365`; `views.js:1690-1695`,
`:1755-1757`, `:1796-1799`, `:1908-1909`, `:426-446` and `:496-517`. The rail's rules line
(`.claude/rules/admin-console.md:668`) and its long form (`ops/History-rules-admin-console.md:230`) say a jump's height
is kept until its rows land and, while a finger holds the rail, until its lift; the long form also says that the owner's
pointer ends its gesture first, that the commit ends the scrub at once, when the lift writes and what the record
swallows, and its pin list takes the two new scenarios. The editions line (`:658`) and its long form (`:168`) say an
answer is shown only on a Delete made for the files asked, compared as a set.

Tests: `TestTheOldRailTakesNoScrubWhileAFiltersRowsAreHeld` 5 checks to 6, `TestAScrubsLiftOwesItsClickASecondAtMost` 5
to 10, `TestAScrubWritesItsPlaceOnceAtItsLift` 6 to 8, `TestAnAlbumsDeleteKeepsItsRequestThroughARedraw` 7 to 12; and two
new scenarios, `TestAHeldFingerKeepsTheJumpsHeightUntilItsLift` (6 checks, over the 320px window of
`TestAHeldFingerReadsTheRailWhereItsJumpFoundIt`, now the shared `shortWindow`, with 60 albums, Z's two in one row) and
`TestTheOwnersPointerDownAgainEndsItsScrubFirst` (3).

### Red first

R1, Part A's test edits alone over `e07c410a`'s `ui.js` and `views.js`. Predicted, as written before the run: "A1: the
new check is red (the callout is up and says M; nothing is released). The other five are green. A2: the 1001ms and
keydown checks are red (the touch's record swallows each click). The 900ms check, the held-touch check, the two-touch
check and the old five are green. A3: (a) red: the pin goes at the first append and the rail drops 87px. (b) red: a
second offset, for the letter the lowered rail puts under the point (E, for a finger in the middle of Z's cell). (c),
(d), (e) and (f) green ((e): the pin went at Z's first append). A4: both red. The first shows two writes; the second
shows no write at the landing and one at the lift. The old six are green. A5: all three red (the callout still says A,
and no lift is heard)." Met: the five scenarios failed by those checks alone, A1 `[false,"M",null]`, A2 `["A"]` twice,
A3 (a) `["Z Album 0025","",87]` and (b) `[[58,12],"E"]`, A4 `[2,1347]` and `[0,1,0]`, A5 `[false,"A",["A"]]`, `["A"]`
and `["M","Z"]`; the twenty other tests of S passed.

R2, Part B's test edits alone over `2785c30e`. Predicted, as written before the run: "(c1) red ("30 moved to trash",
disabled); (c2) red ("Delete…", live); (c3) green; (c4) red ("30 moved to trash", disabled); (c5) green. The old seven
are green." Met: (c1) and (c4) each `["[\"Delete…\"]","[\"30 moved to trash (disabled)\"]"]`, the fresh Delete and then
the one shown; (c2) `["[\"Delete…\"]","[\"Delete…\"]"]`; the scenario's nine other checks and the twenty-four other
tests of S passed.

### Controls

On `39e4f526`, each predicted in writing before any ran, the change made once in the tree, S run, then
`git checkout -- <file>` and `git diff --exit-code` 0. Each red was a failed check, none a throw, a timeout or a skip,
and every other test of S passed under each. All fourteen met their predictions.

- K1, no `retire` at the commit: A1's check alone, `[false,"M",null]`; the move after it still ends the scrub.
- K2, the owner's pointerup gives the record no deadline: A2's 1001ms and keydown checks, `["A"]` each.
- K3, a keydown drops every record: A2's held-touch check alone, `["A","M"]`.
- K4, `append` lets the pin go whatever `held` says: A3's (a) and (b), as R1.
- K5, the lift lets the pin go before the rows land: (d) alone, `["","M Album 0012",""]`.
- K6, the lift writes whichever load is latest: A4's two checks, `[2,1347]` and `[1,2,0]`.
- K7, Back to the top leaves `held` as it is: A4's Back to the top check alone, `[0,0,1347]`, Z's the last place written.
- K8, the owner's pointer going down again ends nothing first: A5's three checks, as R1.
- K9, the landing shows the answer on any Delete shown: (c1) and (c4) alone, "30 moved to trash", disabled.
- K10, `sameFiles` compares by position: (c2) and (c3), "Delete…".
- K11, the deadline to whoever's record, no comparison of pointer ids: A2's two-touch check alone, `["M","Z"]`.
- K12, the commit leaves a landed jump's pin: (e) alone, the old list pinned at `2000px`.
- K13, the commit lets the pin go whether or not the jump's rows landed: (f) alone, nothing pinned.
- K14, `sameFiles` compares counts alone: (c4) and (c5) alone, "30 moved to trash", disabled.

### Runs

Go 1.27.5 from its toolchain's own `bin` first on the path, `GOTOOLCHAIN=local` (`GOTOOLCHAIN=go1.27.5` would verify
that toolchain's module against the checksum database, which `GOSUMDB=off` turns off here), `CI=1`, TMPDIR on disk
under the worktree, GOTMPDIR unset, tags `ts_omit_webclient,ts_omit_debugeventbus`. S is the brief's twenty-five tests,
run as `go test -tags ts_omit_webclient,ts_omit_debugeventbus ./internal/admin -run "^(<S>)$" -count=1 -v` for R1, R2,
each green run and each control. Beside it, each changed scenario run alone under the JavaScript runtime for its whole
check list; before each code commit, cmd/bridge's `TestEveryCitedTestNameExists`,
`TestNoDocblockNamesAnotherDeclaration` and `TestNoBlankKeepers`, `make docs-check` and the pinned gofmt over the Go
files. The gate on this record's commit is in the PR's body: no record holds its own commit's runs.

### Left open

- B1021P3BFU item 4, deferred: the carry names no fix, and any fix is a choice about what the reader sees while a
  filter's answer is out, the emptied list collapsing at the commit (the page moving under the reader) or the pinned
  blank staying, as now. `views.js:1767-1773` (at `e07c410a`) is unchanged, and A3's commit keeps the pin of a jump whose
  rows are still to come.
- B1023FU item 6: LOWS21's entry (`2026-12-03-lows-21--fix-lows21-tests-and-records.md:58-59`) names `4bb2f948` as
  B1023's merge, which git shows is no ancestor of `b8c3b7b8`, where `a23aab63` (#1570) is. No entry is edited this
  round, and `ebebaf18` and `7f6535e4` were not checked, this clone holding neither.
- A scrub that ends by its `pointercancel` or by the rail's lost capture sets no deadline (`ui.js:412` at `e07c410a`;
  `:429-433` now, a `pointerup` alone), so its owner's record keeps the rule it had: it stands through a keydown until
  the next pointerdown or a live entry's click, and swallows that click however late.

### Round 2

#### Premises, run V and the changes

At `67484ad6`, paths under `internal/admin/`. P2-A: `held` (`static/player/views.js:1696`) meant both a finger on the
rail and the place write held back. The callback set it to `!!scrub` (`:1760`), a key's click passing none
(`static/player/ui.js:343`), and Back to the top to false (`views.js:1770`), so their jumps' `append` let the pin go
under a finger still down (`:1710-1711`); the lift (`:1763-1765`), the commit (`:1910-1912`), the repaint (`:1758`) and
the place write (`:1847`) shared it. P2-B: the pin was a `min-height` alone (`:1800`), as `listHeight` modelled it
(`testdata/list_harness.mjs:328`; a window 320px tall, rows 200px, `:2025-2036`, `:315`; sixty albums, `:2063`). V,
steps 1 to 7 after (d), alone under the JavaScript runtime over `67484ad6`'s `views.js`, predicted before it: (h) red
`[87,"E Album 0004",48,0,"200px","",""]`, the list grown past its pin, `lower()` 0; (i) red `[[12,58],"Z"]`, the point
clamped into the rail's last row, Z; (j) red `["","","","",87]`; (a) to (f) green. Met exactly, no throw: P2-B holds.

`e2b732ef` is the fix, `98bd2539` words alone; lines at either. The finger's hold is its own flag, `holding`
(`views.js:1701`), set where the rail calls with a scrub, before `load` pins (`:1770`), cleared only at the lift
(`:1773`), the filter's commit (`:1922`) and a repaint (`:1768`); `append` tests it (`:1721`), the lift lets a landed
pin go (`:1774`), and `held` keeps the place write alone (`:1770`, `:1780`, `:1858`). The pin (`:1708-1709`, a jump's at
`:1811`) is a `min-height` with `align-content: start` and, while the hold stands, a `max-height` with `overflow: clip`
(not `hidden`, which makes a scroll container): fixed both ways, all four let go together. `static/player.css:273-276`
gives the grid no `align-content`, so its auto rows stretch to a taller `min-height`: checked from that rule and by (g);
no browser was driven, and the harness's 200px rows cannot show the stretch. `listHeight` (`list_harness.mjs:328`) is
the harness's model of the CSS: the rows capped by `max-height`, then raised to `min-height`, which wins.
`TestAHeldFingerKeepsTheJumpsHeightUntilItsLift` goes from 6 checks to 12 (`list_harness.mjs:2061-2147`: (g) `:2092`,
(h) to (l) `:2093-2122`), and the keyboard case of `TestAScrubWritesItsPlaceOnceAtItsLift` counts Z's write at its
landing too (`:2202-2206`). `98bd2539` words the rules line (`.claude/rules/admin-console.md:668`, 14 bytes under its
base), its long form (`ops/History-rules-admin-console.md:230`) and `views.js:1806-1810`, `:1919-1920` as the code is:
the height kept until a jump's rows land and any scrub that jumped has lifted.

A correction: round 1's A3 (`:89-94`, `:115-116` above) says `append` let the pin go only while no finger held the rail,
and kept it until the lift while one did; at `67484ad6` a key's jump, a mouse's or Back to the top made meanwhile let it
go (P2-A). Now `append` tests `holding`, and the pin stays fixed until the lift, the owner's restart aside; Back to the
top, which "lets the hold go" in A4 (`:98`), ends only the place write's. Round 1's lines stay as written.

#### The routes while a finger holds

At `e2b732ef`; `ui.js` unchanged. A key's click and a mouse's call back with no scrub (`ui.js:335-343`), and Back to the
top sets `held` alone (`views.js:1780`): `holding` stands, and their `append` keeps the pin fixed until the lift ((k),
K15, K16; the others by the same code, unchecked). `page()`'s append (`:1869`) tests `holding` too, its rows clipped
below the pin until the lift; not exercised, `PAGE` (60) taking the rest of the sixty albums. A cancel or a lost capture
runs `finish` (`ui.js:434`), whose lift ends the hold, and the rail follows that pointer no more (`:420`). A move while
not live (`ui.js:422-425`) leaves `holding` set, but `live` (`views.js:1771`) is false only after a commit, which
cleared it (`:1922`), or once the route has moved on; a repaint clears it before its rail (`:1768`). `retire` at the
commit (`:1921`) calls no lift; the commit clears both flags and lets a landed pin go (`:1922-1923`). The catch
(`:1831-1833`) clears the body, the pinned element with it. A stale return (`:1819`, `:1822`, `:1831`) touches nothing:
a newer jump pins the same element at its height (`:1811`), or a load of another mode drops it (`:1814`). The owner's
restart (`ui.js:414`) is not closed: Left open.

Check (f)'s stale return: a filter committed while a jump's rows are held keeps that pin (`views.js:1923`, `landed`
false); its `load(0, null, "keep")` (`:1932`) nulls `container` (`:1814`), and the jump, aborted by that load's request
or answered after, returns (`:1831`, `:1822`) without touching the old element. That load's repaint removes it
(`clear(body)`, `:1757`), or its failure (`:1832`); no abort that would skip both reaches a current load (Left open).

#### Red first, controls and runs

R3, the test edits over `67484ad6`'s `views.js`, predicted before it: (g) red `["",""]`; (h) to (j) red, V's details;
(k) red `[0,"Z Album 0025","",87]`; the seven other checks and the keyboard case (`atZ` 1, Z's place 1347) green; S 24
passed, 1 failed. Met exactly; with the fix, S 25 of 25 and the scenario 12 of 12. Controls on `e2b732ef`, predicted
first and run as round 1's, S's other 24 tests green under each, met all six: K15 (`append` tests `held`) and K16
(`holding = !!scrub`), (k) alone, as in R3; K17 (no cap), (h) to (j), V's details; K18 (no `alignContent`), (g) alone;
K19 (`held = !!scrub || holding`), the keyboard case alone, `[0,0,324]`; K20 (the lift lets the minimum alone go),
P2-B's lift check (j) first, `["","200px","clip","start",87]`, then P2-A's (l), `["","3200px","clip","start",87]`. Runs
as round 1's, each run of S naming its twenty-five, none skipped; before commit 1 the pinned gofmt, before `98bd2539` S
again, before this record cmd/bridge's guards and `make docs-check`; the gate is in the PR's body.

#### Left open

- The owner's restart, its pointer down again with no end heard (`ui.js:414`): the old gesture's lift lets a landed pin
  go before the new one's first jump pins, so the rail can move under the new contact; `ui.js` was outside this round.
- `across` (`testdata/bar_harness.mjs:7647-7663`) returns only the fresh and final states, so (c1), (c4) and (c5)
  (`:7668`, `:7675`, `:7677`) can pass with no request sent.
- `rail.retire()` (`ui.js:439-445`) and the owner's pointer down again (`:413-418`) leave `pointerDown.until` at the
  capture listener's Infinity (`:317-320`) when no pointerup follows.
- `landed` after a failed jump: no abort reaches a load still current, so the early return at `views.js:1831` (`:1820`
  at `67484ad6`) leaves no pin on a list still its route's. A request is aborted only by a newer one under its key
  (`api.js:44-46`) or by `abortReads` (`:98-101`); only the list asks under its key while current (the axis page's name
  lookup shares `axis`, `views.js:1559`, on another route); a newer load moves `renderGen` first (`:1799`), `page()`
  asks nothing while one is out (`:1862`), and a route moves its generation first (`boot.js:665`, `:739`).

### Round 3

#### Premises

At `395dd67b`, paths under `internal/admin/`. P2-1: a jump's one scroll (`static/player/views.js:1847-1848`) runs as its
rows land, under the hold's cap (`:1708`), and the lift (`:1772-1776`) unpinned a landed jump (`:1774`), wrote only
after the scrub's own latest jump (`:1775`) and never scrolled, so a clamped scroll stayed short, and a key's, a mouse's
or Back to the top's jump in the hold (`static/player/ui.js:335-343`, `views.js:1770`, `:1780`) kept the place its
landing wrote (`:1858`). The decision's harness premise, no clamp on a written scroll, did not hold: the harness clamps
on write (`testdata/list_harness.mjs:332-335`) and on read (`:403`), as its header says (`:10`). The tail hid P2-1: the
target, 400 - 65 = 335 (`:265`, `:329`), is in reach under the fixed 300px tail (`:315`, `:330`), `maxScroll` 580 for a
capped 200px list in the 320px window, and 55px out of reach at `layout.tail = 0` (one process a scenario, `:629`,
`:703`), and (j) (`:2110-2111`) never asserts the scroll. The scroll writer (`static/player/boot.js:906-908`, `:520`)
writes 500ms after a scroll once the list is ready, marked (`views.js:1857`) before the held check (`:1858`), so a
finger held 500ms past a landing that moved the window writes there before the lift, as the long form records
(`ops/History-rules-admin-console.md:230`); the Don't covers the direct writes and is not narrowed.

#### S0, the changes and the controls

S0, named because the record names round 2's set only as "the brief's twenty-five" (`:171`, `:253` above):
`TestTheYearRailFollowsThePhonesBands`, `TestTheDateRailNamesItsPeriods`, `TestAFingerScrubsTheRail`,
`TestAScrubIsItsOwnersAlone`, `TestAScrubCrossesTheShortWindowsGrid`, `TestNoPointerTakesAScrubFromItsOwner`,
`TestAScrubsLiftOwesItsClickASecondAtMost`, `TestTheOwnersPointerDownAgainEndsItsScrubFirst`,
`TestAnAlbumsDeleteKeepsItsRequestThroughARedraw`, `TestBackReturnsTheAlbumListToItsPlace`,
`TestARailJumpIsTheWindowBackRestores`, `TestAPlaceIsWrittenOnlyIntoItsOwnEntry`, `TestTheFilterNarrowsTheListInPlace`,
`TestAListWritesNoPlaceUntilALoadsRowsStand`, `TestAWholeCollectionRestoresFromItsFirstRowByItsRowsID`,
`TestNoCallbackOfAListAFilterReplacedActs`, `TestARestoredListKeepsItsRailAndItsKind`,
`TestARapidScrubAppendsOnlyTheLastJumpsRows`, `TestAHeldFingerReadsTheRailWhereItsJumpFoundIt`,
`TestAHeldFingerKeepsTheJumpsHeightUntilItsLift`, `TestAScrubWritesItsPlaceOnceAtItsLift`,
`TestAFrameQueuedBeforeABoostAppendsNothing`, `TestAnArtistsAlbumsFrameQueuedBeforeABoostAppendsNothing`,
`TestTheFavoritesFrameQueuedBeforeABoostAppendsNothing` and `TestTheOldRailTakesNoScrubWhileAFiltersRowsAreHeld`; S is
S0 and `TestALiftCompletesTheJumpItsHoldCutShort`. B0 (S0 at `395dd67b`): 25 of 25. `f5585d66` (DE;
`testdata/list_harness.mjs:2091-2092`, `:2126-2140`, `:13-14`): (d) also wants the pin gone whole and the rail back up,
(e) Z's jump asked, pinned and let go at the commit, and the header says what `listHeight` does; R1, predicted 25 green,
met. `6ddb41ab` adds the test (`:2231-2306`, `player_output_list_test.go:592-598`); R2, predicted S0 green and (m1),
(m5), (m7) alone red (`[120,16,55]`, `[120,16,55]`, `[1,55,1,0,120,16,55]`), met exactly; F, predicted 26 green, met.

`20e531a9`, `views.js` alone, lines there: `jumpY` (`:1707`), cleared as each load begins (`:1807`), is set once a
jump's rows stand and it scrolled (`:1858`); the lift (`:1776-1783`) reads `own`, the window still at `jumpY`, before
the release (`:1778-1779`), scrolls the list to the edge if its top is 1px or more below it (`:1780-1781`) and writes
where it scrolled or after the scrub's own latest jump (`:1782`), as the comment says (`:1699-1702`). That test is
one-directional: a clamp only stops a scroll short, the top below the edge, and `unpin` (`:1713`) changes the height
below that top, a shrink clamping `scrollY` on read (`list_harness.mjs:403`; a browser on layout), moving the rows down.

Controls on `20e531a9`, predicted first and run as round 1's, S's other 25 green under each, met all six exactly: K21
(no completing scroll), R2's three reds; K24 (the append clears only the minimum and the alignment), (d) alone, the cap
and its clip left; K25 (no finger on Z), (e) alone, `zAsked` false; K28 (the commit clears only the minimum), (e) alone;
K29 (`own` without the window), (m6) alone, `[155,1]`; K30 (the write without `done`), (m5) alone, `[65,16,55]`. (m4),
K22, K23, K26 and K27 left with the cut. Runs as round 1's (`:167-176` above), `GOFLAGS` unset too, each run of S naming
its 25 or 26, none skipped; before `f5585d66` and `6ddb41ab` the pinned gofmt and cmd/bridge's three guards, before
`20e531a9` the admin package whole, before `98f0386b` the guards and `make docs-check`; the gate is in the PR's body.

- Not this round: P2-2, Back to the top between the rail and the list (`views.js:1778-1782`), its `hidden` set at a
  landing (`:1844`), so a jump across offset zero under a held finger can move the sticky rail under it.
- Not this round: paging, the sentinel armed after a held landing (`:1853-1855`) inside the observer's margin under the
  cap (`static/player/ui.js:227-233`), so a page due after the lift may not be asked (`list_harness.mjs:448-455`).
- Left open, unchanged: the owner's restart (`ui.js:414`), whose old lift can now also complete its jump; `across`
  (`testdata/bar_harness.mjs:7647-7663`); `pointerDown.until` (`ui.js:317-320`).
