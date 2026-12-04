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

The line after the bar's reasons in `.claude/rules/admin-console.md` (392 bytes; the file 99,680
of its 100,000), its long form after theirs in `ops/History-rules-admin-console.md`: a withdrawn
offer refuses the bridge's pick whatever the last state says, the pick's line says why and its
DAC's line is empty, and the menu stays open.
