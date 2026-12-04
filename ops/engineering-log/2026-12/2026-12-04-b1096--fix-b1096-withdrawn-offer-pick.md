## 2026-12-04 — B1096: a withdrawn player offer refuses the Output menu's bridge pick

Branch `fix/b1096-withdrawn-offer-pick`, from main 1b33ac26, whose `internal/admin/static/player`
is 4e936338's and 12b38fb5's byte for byte. Commit aa236bac changes `output.js` and
`nowplaying.js` (11 lines added) and adds the harness cases; the commit after it holds this
record, the rules line and its long form. Line numbers are 4e936338's unless aa236bac is named.

### The defect

Backlog B1096 (bridge 0.2.5, low), first seen in a real-browser replay of the console's focus
study on main 12b38fb5: the empty strip shows with the offer, the reader opens the Output menu
with Enter on Output (its bridge pick enabled and focused), and the bridge withdraws its offer: a
pending `GET now` is answered with the typed `player_not_offered` refusal. Then:

- `output.js` sets `offered = false` (663-666), but `canPick()` (1395-1398) read the last
  accepted state, so `view().canPick` stayed true and `pick("bridge")` (1406-1416, its check at
  1408) went on: with a queue in this browser it sends `switchIn`'s replace (1214) for a player
  the bridge has just said it does not offer; with none it stores `"bridge"` and sends nothing
  (1190-1198).
- `pickWhy` (1550) read the same state, so it was empty.
- The paint (`nowplaying.js` 318-336) hid the Output button (320) and left the bridge pick
  enabled (`off`, 331), its line (`bridgeLine`, 340-348) and its DAC's line (328-329) the stale
  state's: "stopped", or "playing «…»" beside what the DAC was handed.
- Before the first frame there is no state: a `GET now` that answers shows the Output button
  (672-674), and a withdrawal then left the pick's line `""`, `bridgeLine` returning at 341
  before it read `pickWhy`.
- A command's refusal before admission with those words sets the same `offered = false`
  (803-805), and left the pick as it was.
- The strip hides (`renderBrowser`, 560); the menu, appended to the document's body, stays open
  (`render`, 550).

Not this path: a frame with `offered: false`. There the state itself says the bridge is not
offered; with this browser the output the pick goes disabled and C9 (333-335) moves the focus to
This browser (`TestAPickThatGoesDisabledHandsItsFocusToTheOtherPick` shows it for a hold), and
with the bridge the saved output the pick stays enabled (`bridge` true at 331). Unchanged.

### The change (aa236bac)

- `output.js`: `WITHDRAWN`, "The bridge offers no player now", kept beside `WHY` (163). While
  `offered` is false, `canPick()` is false (1400-1403) and `pickWhy` is that sentence, with a
  state or none (1555). The offer comes back two ways, each setting `offered` true, after which
  both read the state as before: a frame of a higher revision `take` accepts (574), or a
  `GET now` that answers (675-676), even where its state is not taken. Nothing else in
  `output.js` changed: the gate, `chosenOutput`, the operations and the samples.
- `nowplaying.js`: while the offer is withdrawn, `bridgeLine` returns `pickWhy` first, before
  its missing-state return and whatever `output` says (343), and the DAC's line is empty (329).
  The disable stays `setDisabled`'s (337), after C9's line (336): the focus move is that rule's.
  No `.focus(` call was added: `internal/admin/static/player/*.js` holds 11 before and after.
- Kept as they were: with the bridge chosen, `pick("bridge")` answers `{ already: true }`
  (1412 at aa236bac) before it reads `canPick`, and `pick("browser")` sends the switch-out
  (`switchOut`, `POST /api/output/player/switch-out` with `take: true`), the reader's way back,
  whose refusal takes the refusal-before-admission path; the pick's name comes from the box's
  status (`dacName`), not the player's state.

### Why the menu stays open

Closing it on the withdrawal would hide the focused pick, and a browser drops the focus from a
hidden ancestor's subtree after the next frame: the focus would go to the body with no action of
the reader's. Where the focus goes when the strip and its menu go is backlog B1093's design; its
row 1 is this sequence's Escape, with the page's heading as its target. The menu's Escape
(274-279) and its focus on the hidden Output button stay as they are, for B1093.

### Proof

The harness cases (`internal/admin/testdata/bar_harness.mjs`), each with its wrapper in
`player_output_bar_test.go`, written first and run at 1b33ac26 under node:

- `TestAWithdrawnOfferDisablesTheBridgesPickAndSaysWhy` (8 checks): a playing state with a
  signal, this browser the output, the menu open on the bridge's pick showing "playing «A»" and
  what the DAC is handed; a `GET now` asked while offered is held (the pick checked unchanged
  meanwhile) and answered 409 `player_not_offered`. Red at the base: canPick, the pick disabled,
  the focus on This browser inside the open menu, the line the sentence, the DAC's line empty,
  and `pick("bridge")` answering `{ refused: "not_offered" }` with nothing sent and the output
  (the view's and the stored key) still this browser's (the base answered `{ nothing: true }`
  and stored `"bridge"`).
- `TestAWithdrawnOfferSaysWhyWhereTheBridgeWasChosen` (5): the same with the bridge the saved
  output. Red at the base: the pick disabled with the focus on This browser, its line the
  sentence (the base showed "playing «A»"), its DAC's line empty.
- `TestAWithdrawnOfferSendsNoSwitchFromABrowserWithAQueue` (2): a queue in this browser; the
  pick refused, no replace sent, the browser neither suspended nor moved. Red at the base (it
  sent the replace and suspended the browser).
- `TestAWithdrawnOfferIsSaidBeforeTheFirstState` (2): `GET now` answered with no frame, the
  menu open on This browser, the bridge's pick already disabled with no line; after the
  withdrawal its line is the sentence. Red at the base (`""`).
- `TestTheOfferBackMakesTheBridgesPickLiveAgain` (6): after the withdrawal, a frame of
  revision 4 on the live stream: canPick, the Output button shown, the pick enabled, its line
  "paused on «A»". Passes at the base too, which never refused the pick.
- `TestARefusalBeforeAdmissionEndsTheSwitchToTheBridge` (11 to 12 checks): after a switch-in
  refused `player_not_offered`, canPick is false and `pickWhy` the sentence. Red at the base.

Negative controls, each on a copy of `static/player` run through the harness's module-directory
argument (no tracked file edited), predicted by check name before the run, each as predicted:

- (a) `canPick()` without the withdrawal's term: red the first case's canPick, disabled, focus
  and refusal checks, the bridge-chosen case's disabled-and-focus check, the queue case's
  refusal and the refusal-before-admission check; green the line and DAC-line checks, the
  no-state case and the offer back.
- (b) the `nowplaying.js` change reverted alone: red the first case's DAC-line check, the
  bridge-chosen case's sentence and DAC-line checks and the no-state case's sentence; green the
  first case's sentence check (the base `bridgeLine` returns `pickWhy` there once `canPick` is
  false) and every canPick, disabled, focus and refusal check.

A real-browser replay (headless Chrome 159, 1440×900, keyboard input: Enter on Output, then
Escape) of the focus study's `escape` and `escape-nostate` sequences against a bridge built from
1b33ac26 and one from aa236bac, the withdrawal the real bridge's own `player_not_offered` (the
test bridge offers no player of its own). After the withdrawal, at each of the five checkpoints
(in the handler, after a microtask, in the next frame, after it, settled), the same reading:

| build | sequence | the bridge's pick after the withdrawal | its lines | the focus | after Escape |
|---|---|---|---|---|---|
| 1b33ac26 | escape | enabled, `canPick` true | "stopped", "" | the bridge's pick | the body, after the next frame |
| aa236bac | escape | disabled, `canPick` false | "The bridge offers no player now", "" | This browser, the menu open | the body, after the next frame |
| 1b33ac26 | escape-nostate | disabled | "", "" | This browser | the body, after the next frame |
| aa236bac | escape-nostate | disabled | "The bridge offers no player now", "" | This browser | the body, after the next frame |

Escape ends as on main, on the body: B1093's row 1, which this change leaves to B1093.

Runs: the six cases above with `TestAPickThatGoesDisabledHandsItsFocusToTheOtherPick`,
`TestTheMenuAndTheQueueCloseOnEscapeAndOutsideClicks`,
`TestTheMenuSaysWhatTheBridgesPlayerDoesNotDoAndItsControlsNameIt`,
`TestTheMenuSaysWhatTheDACIsHandedWhileTheBridgePlays` and
`TestTheMenuSaysWhereTheConsoleAnswers`, `go test -v -count=3`, node on the path: 33 PASS, no
SKIP. `internal/admin`'s whole `go test` once, node on the path: ok (390 s). `make fmt vet` and
`make docs-check` clean; cmd/bridge's
`TestEveryCitedTestNameExists` and `TestNoDocblockNamesAnotherDeclaration` pass with this record
in place.

### The rule

The line after the bar's reasons in `.claude/rules/admin-console.md` (round 1's figures, at
24f50d48: 392 bytes with its newline, the file 99,680 of its 100,000; round 2's, at 2530ef75: 459
bytes with its newline, the file 99,747 of its 100,000), its long form after theirs in
`ops/History-rules-admin-console.md`: a withdrawn offer refuses the bridge's pick whatever the
last state says, the pick's line says why and its DAC's line is empty, and the menu stays open.

### Round 2: a withdrawn offer comes back only with a state the bar takes

Commit 4bdb1fd1 changes `output.js` (6 lines added, 5 removed) and the harness cases; the commit
after it holds this section, the rules line's new "Don't" sentence and the long form. Line numbers
are 24f50d48's unless 4bdb1fd1 is named. Lines 41-43 above, round 1's account of the way back ("or
a `GET now` that answers"), are superseded by this section.

#### The findings

1. A `GET now` asked before a withdrawal brought the withdrawn offer back. `sampleNow` asks
   nothing once `offered` is false (643), but one asked earlier is still answered: answered OK
   after a typed refusal had set `offered` false (GET now's at 667, a command's before admission
   at 807), 675-676 set `offered` true again whether or not `take` accepted its state (570 refuses
   a revision it holds), and `canPick()` (1400-1403) and `pickWhy` (1555) read the withdrawn
   offer's last state again: the pick enabled, its line and its DAC's line that state's, and a
   pick sent its switch. The race lies within one sampling generation, since `resetSamples`
   raises `samplingGen` (637) and `sampleNow` drops an older generation's answer: it clears
   `sampleInFlight` once the headers have come (655), awaits the body (657), and only then
   compares the generation (661), before it uses the answer. The reachable overlaps are a
   pending `GET now` beside the reconnect poll with the bridge chosen (1504-1506), beside a
   command refused before admission, or, with this browser the output, a `GET now` whose body is
   still coming beside the tick's retry (1503): a body still coming no longer counts as in
   flight, so the retry asks again in the same generation once 5 s have passed since the last
   ask, while the offer is not withdrawn and the clock's offset is unset.
2. The records claimed pins no case made: the long form said the offer comes back on "a GET now
   that answers", that with the bridge chosen `pick("bridge")` answers `already` and
   `pick("browser")` sends the switch-out, and that its six cases pin it; none drove any of the
   three. `TestTheOfferBackMakesTheBridgesPickLiveAgain` passed at the base, checking nothing
   between the withdrawal and its frame.
3. `TestAWithdrawnOfferSendsNoSwitchFromABrowserWithAQueue` answered its `409` at once, so nothing
   showed that the answer was what withdrew the offer.

#### The change (4bdb1fd1)

- An OK `GET now` sets `offered` true only while it is `null`, an offer not known yet (676 at
  4bdb1fd1). A withdrawn offer comes back only with a state `take` accepts (569-574): a frame, or
  a `GET now`'s or a command's answer of a newer revision. The comments above it and above
  `canPick` say so (673-675 and 1399-1400 at 4bdb1fd1). The answer's clock sample (680-686 at
  4bdb1fd1) stays as it was: it measures the box's clock, not the offer.
- `pick` stays: with the bridge chosen outside `PHASE.unconfirmed`, `pick("bridge")` answers
  `already`, sending nothing; with an epoch known, `pick("browser")` sends one switch-out with
  `take: true`: its typed refusal makes this browser the output (R2). A lost answer starts the
  operation's read-back (`lost`, 829; `readBack`, 879-904; below): a read-back answered with no
  record, its own `player_not_offered` refusal among them, leaves the operation pending, and so
  does a record still `running` (899); a record `done` recovers the switch (G8, 1318-1321); a
  record `refused` or `changed` ends the switch-out on the bridge with its own words, and one the
  bridge recorded `cancelled` (`cmd/bridge/serve_player_control.go` 1902) or `unknown` with the
  pick-again words (1323, `switchOutWord` 1336-1340); and an `operation_gone` or `epoch_changed`
  answer, which carries no record, settles it `unknown` on a path of its own (893-897,
  `settleUnknown` 918-928).

With this browser the output the tick starts no second `GET now` while one is held before its
headers, as the harness holds it (`bar_harness.mjs` 2022-2023 at 4bdb1fd1), though one whose body
is slow lets the tick's retry start a second (1503, above); so the new case calls `sampleNow()`
twice for the reachable withdrawals; the fix does not depend on which.

#### What stays, with no code

- A state of a newer revision, answered before the withdrawal and delivered after it, still brings
  the offer back. A pick that sends a request (one with a queue in this browser) then sends its
  switch, and the bridge's typed refusal withdraws the offer again (807); a pick with no queue in
  this browser sends nothing and stores the bridge as the output.
- A box that offers its player again with no new state shows no offer until its next accepted
  state, as at the base: `sampleNow` asks nothing while the offer is withdrawn (643), and a frame
  that repeats a revision leaves it withdrawn.
- An OK `GET now` whose state `take` refuses still records its clock sample and emits while the
  offer is withdrawn (680-686 at 4bdb1fd1).
- A lost switch-out starts its operation's read-back (`lost`, 829), which can itself be refused
  `player_not_offered` while the offer is withdrawn and leave the operation pending (`readBack`,
  899: an answer with no record); a record read back done recovers the switch (G8), and one gone,
  or an epoch changed, ends it unknown.

#### Proof

The cases (`bar_harness.mjs`, each wrapper's check count), under node:

- `TestAGetNowAskedBeforeTheWithdrawalLeavesItWithdrawn` (14, new): the playing revision 3, this
  browser the output, the menu open on the bridge's pick; a `GET now` asked while offered is held,
  the next answered `409` `player_not_offered` (the pick refused), then the held one answers OK
  with revision 3. Red at 24f50d48 by name, as predicted: the offer withdrawn (`notOffered`,
  `canPick` false), `pickWhy`, the pick disabled, its line, its DAC's line, a start asked then going
  on in this browser at once with no permit (the gate's withdrawn branch, 982-985: the fixture has
  this browser the output, so this is its playback check), the pick refused, this browser still the
  output and the stored output not the bridge. Green there, as predicted: the revision still 3 and
  nothing sent (with no queue in this browser the base's pick answered `{ nothing: true }` and
  stored `"bridge"`).
- `TestAGetNowWithANewerStateBringsTheOfferBack` (5, new): the same, the held answer carrying a
  paused revision 4: the pick live again, its line "paused on «A»". It passes at 24f50d48, where
  `take` sets `offered` true for a newer revision; control (e) is its proof.
- `TestAWithdrawnOfferSaysWhyWhereTheBridgeWasChosen` (5 to 8): `pick("bridge")` answers
  `already` and sends nothing; with the switch-out answered `409` `player_not_offered`,
  `pick("browser")` sends exactly one, `take: true`, after which this browser is the output and
  the stored key is not the bridge.
- `TestAWithdrawnOfferSendsNoSwitchFromABrowserWithAQueue` (2 to 3): the `409` held, the pick
  still live until it answers.
- `TestTheOfferBackMakesTheBridgesPickLiveAgain` (6 to 7): between the withdrawal and the frame,
  the pick refused and its line the sentence.

Negative controls, each on a copy of `static/player` over all 231 bar harness scenarios, predicted
by check name before the run, each as predicted, every scenario not named green:

- (c) 676's condition back to `offered !== true`: the new case's nine checks red, as at the base.
- (d) `pick`'s `already` line moved after its `canPick` line: the bridge-chosen case's `already`
  check red.
- (e) `sampleNow` returning before `offer(body, "now")` while `offered` is false: both checks of
  `TestAGetNowWithANewerStateBringsTheOfferBack` red, the pick and its line.
- (a) round 1's control again, `canPick()` without the withdrawal's term: the offer-back case's
  new check red, beside round 1's seven reds and the seven checks of the two new cases that read
  `canPick` or the pick: fifteen checks over seven scenarios.

Runs: the seven B1096 cases with `TestARefusalBeforeAdmissionEndsTheSwitchToTheBridge`,
`TestAStartWaitsToKnowWhetherAPlayerIsOffered` and
`TestAPickThatGoesDisabledHandsItsFocusToTheOtherPick`, `go test -v -count=3`, node on the path:
30 PASS, no SKIP. The bar harness's 231 scenarios on the fix: 1,058 checks, none red.
`internal/admin`'s whole `go test` once, node on the path: ok (392 s). `make fmt vet`
and `make docs-check` clean; cmd/bridge's `TestEveryCitedTestNameExists` and
`TestNoDocblockNamesAnotherDeclaration` pass with this section in place.
