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
