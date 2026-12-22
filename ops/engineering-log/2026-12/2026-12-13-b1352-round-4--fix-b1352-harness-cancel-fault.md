## 2026-12-13 — B1352 round 4: a command the owner never took answers its context's end first

The fourth round on `fix/b1352-harness-cancel-fault`, from 6484c2c8; round 3 is `ops/engineering-log/2026-12/2026-12-13-b1352-round-3--fix-b1352-harness-cancel-fault.md`. Lines are at the branch's head. A file named without its directory is `cmd/bridge`'s, and `engine` is `internal/player/engine`. The integration test runs on the overlay `scripts/native-integration-overlay.py` writes, which drops the file's build-tag line, so a line it reports is the file's less one; the lines below are the file's. A failure inside a helper that calls `t.Helper` is reported, and cited, at its caller's line.

### The route

`send` (`engine/engine.go:1080-1110`) asks the command's context, then looks for the engine's end (`:1089-1093`), then waits for the owner to take the command, the context's end or the engine's end (`:1102-1109`). The commands channel is unbuffered, so the owner holds nothing of a command before that wait's first arm. A handled `s` cancels the harness's context, from which the run's context and each command's context derive, in one cancel. Where it came after `send` found the command's context alive and before the owner took the command, the engine shut down, and either look at its end answered `ReasonClosed` "the engine has shut down", with no shutdown marker and no decision: the harness kept it, a pause that never ran was reported as the shutdown, and a clean stop exited 1, where the runbook says a confirmed stop exits 0 (`ops/b470-native-qualification.md:175`).

### The seams

Commit ac7ed858, each nil in production:

- `engine.Seams.BeforeHandoff` (`engine/engine.go:150-157`, copied in `New` at `:325`), documented as `CallerCancelled` is: on send's caller once its context was found alive and before its look at the engine's end (`:1086-1088`), handed the engine's done channel.
- `seams.handoffWaits` and `seams.handoffArm` (`:205-212`), beside `checkWaits` and `checkArm`: the first sees the caller once it found the engine not ended, before its wait (`:1094-1096`); the second fixes the one arm that wait takes (`:1099-1101`) through `handoffWait.only` (`:735-757`), shaped as `grantWait.only` and named by `grantArm`. `handoffWait` is a type of its own because its first arm sends on the commands channel, which `grantWait`'s receive-only fields cannot hold.
- `nativePlayerSeams.built` (`output_dsdtest.go:104-106`), handed the lifecycle engine once `engine.New` has made it (`output_dsdtest_backend.go:215-217`), so a test reads its `Snapshot` and `Changed`, bounded.

### P0

Commit 0e3889f4, tests alone and the gate's loop line. The predictions were written before the first run, on the seams' commit with these tests, and each held:

| Case | Test | At P0 |
|---|---|---|
| E | `TestACommandHeldBeforeItsHandoffPastTheShutdownDidNotRun` (`engine/admission_test.go:324-408`) | `firstReturnEnded` and `secondReturnEnded` red at `:397`: "player: set repeat: closed: the engine has shut down", want `ReasonCancelled` wrapping `ErrNotAdmitted` and `context.Canceled`; the two live leaves pass |
| Ch | `TestNativeIntegrationCommandHeldPastTheShutdownIsNotAdmitted` (`:2776-2790`) | its raw check, then `ReasonClosed`, passes; red at `requireOutcome` (`:2789`): exit 1, the report's error "player: pause: closed: the engine has shut down" and stderr that and a newline, want 0, "" and "" |
| Cf | `TestNativeIntegrationFaultBesideAHeldCommandIsReported` (`:2792-2832`) | red at its raw check (`:2824`): the lifecycle's result the pause's `ReasonClosed` alone, no word of the fault |

E's first-return leaves hold a set repeat at `BeforeHandoff` across the shutdown and let it go once done has closed; its second-return leaves hold it at `handoffWaits` while done closes, its arm then fixed to done's. In no leaf does the owner take the command (the `admitted` seam). Ch and Cf share `startHeldPause` (`:2705-2774`): round 3's Cp arguments played until file:1 is heard, a pause held at `BeforeHandoff`, `s` sent, the stopped hook's stop and the engine's done awaited, then the pause let go; no reply to the pause and no Pause sink call may come, and the DAC is opened and closed once with no native sink. Cf first underruns file:1's sink (`FakeKernel.XrunAt` past the frames written, time granted) until the lifecycle engine, read through `built`, shows one fault, no skip and Stopped, all before `s`.

### A third case, stopped

A third case, a fault recorded after the held command returns, was not written, nor the control of its join: nothing existing orders it. The owner's select picks at random among commands, backend messages and the stop; the pause's context and the run's end in one cancel, so the stop is ready whenever the pause can return; a PCM fault counts only while its session starts or lives, which `beginShutdown` ends, and only a native session's retiring ledger records a fault once shutdown has begun, while file:1 is PCM; a fault held at `playback.Seams.Reporting` reaches the owner only after its shutdown began, where it is dropped. What is missing is a seam that orders the owner's handling of a backend event before the stop, or a case whose session at the stop is native.

### The fix

Commit 06b78d29. send's two returns at the engine's end (`engine/engine.go:1091`, `:1108`) call one helper, `notTaken` (`:1112-1120`): not admitted, wrapping `ErrNotAdmitted` and the context's error, where the command's context ended, first, else today's `ReasonClosed`. The owner answers every command it took before `Done` closes, so only a command it never took changes, `EnterCheck`'s too; `ReserveConfiguration` sends on a context that never ends and keeps `ReasonClosed`. `do`'s fallback and every answer of the owner's are unchanged: `do` and `awaitGrant` answer a command the owner took `ReasonClosed` only after an owner panic. send's and do's docs, `doc.go:27-28` and `errors.go:14-15` say so, and `ops/History-rules-player.md:183`'s "every method answers `closed`" after Run now holds for a context that never ends, as `TestAfterRunReturnsEveryCommandIsClosed` asks.

In the harness, `errLifecycleFault` (`output_dsdtest_backend.go:156-158`) is the loop's words, one sentinel for both sites (`:340`). In the final-snapshot block, before the unconfirmed release's join (`:271-274`), a result that wraps `engine.ErrNotAdmitted` beside a snapshot holding a fault or a skip has those words joined once, the raw error kept: a command not admitted can return before the loop reads the fault, and `withoutNativeCancellation` drops its cancellation, so with the helper alone such a run exits 0, its fault unreported. Ch's raw check (`:2783-2786`) now wants `ReasonCancelled`, op pause, `ErrNotAdmitted` and `context.Canceled`, unmarked.

### The other items

- Item 2 (543bede6): `playbackWaiterAndParked` (`engine/command_decision_test.go:314-332`) shut the engine down with `h.shutdown()`, which cancels and drives the fake clock at once, so the held Start's expiry could answer the play before `beginShutdown`. It now cancels alone, waits for the closed snapshot as its sibling does, reads both answers, then drives the shutdown.
- Item 5 (7b5ec932): the native step's loop (`.github/workflows/gate.yml:793`) named none of round 3's cases. Its one line now names the held-run case and the seven shutdown-first cases, checked over round 3's own log of that step (18 names, exit 0); 0e3889f4 adds Ch and Cf.
- Item 8: round 3's record's K-19 row (its `:65`) now says what that control's red was: the case's own 5 s watchdog freed the held run, the unbounded drain then returned and the expiry assertion failed, nothing reported; the outer `-watchdog` never fired.
- Item 9: the controls K-23a and K-23b below; no code.

### Results

Both G-1 commands at 06b78d29: `cmd/bridge` 34 PASS lines, no FAIL and no SKIP; `playback` 4. The two engine cases, E and round 3's marker case, 9. Ch exits 0 with nothing said, its raw return not admitted; Cf exits 1 with the loop's words alone beside the pause's not-admitted return; E's four leaves pass.

### Negative controls

Each was predicted in writing before it ran, at 06b78d29 on a clean tree, ahead of commit 6, which changes no Go code but the version constant: one file mutated, its anchor counted once, both G-1 commands run (and the engine cases with `-v` for an engine file), the file restored from HEAD, the tree clean before and after. Each matched its prediction, and every leaf outside its red column passed.

| Control | Mutation | Red, observed |
|---|---|---|
| K-22 | send's first return without the recheck | Ch at its raw check (`:2785`) and Cf at its (`:2824`), each the pause's `ReasonClosed`, no words joined; E's `firstReturnEnded` (`admission_test.go:397`) |
| K-28 | send's second return without it | E's `secondReturnEnded` alone |
| K-27 | the teardown's join removed | Cf at its raw check: the pause's not-admitted return alone, no words. The exit, which that fatal check hides, was read with no tracked edit, through an overlay whose copy of Cf does not stop there: 0, nothing said, End stopped |
| K-18b | the parked answer marked (`owner.go:322`) | `playbackWaiterAndParked`'s parked pause (`command_decision_test.go:330`), 20 of 20 at `-count=20`; both G-1 commands green |
| K-23a | a playback waiter's shutdown answer unmarked (`owner.go:328`) | `playbackWaiterAndParked`'s waiting play (`:329`); C4s, Cn, Cs, Ct and Ck at `stopFirst`'s fatal check, at their calls (`:2488`, `:2578`, `:2634`, `:2659`, `:2689`) |
| K-23b | a backend call's waiter's unmarked (`owner.go:333`) | `callWaiterAndClosingDispatch`'s held pause (`:346`); both C3s leaves (`:2537`) and Cp (`:2610`) at `stopFirst`'s |

Item 2's commit moved the marker case's leaves down, one line in `playbackWaiterAndParked` and two in `callWaiterAndClosingDispatch`; the predictions name the lines at 06b78d29. K-24, the gate's loop over the native step's log with one new name's PASS line removed, needs that step's log at the final head and is reported with the gates.

### Caps

The three engine files are +62 net against +55, each within its own cap (`engine.go` +70/-8 against +72/-10). The seams take +51: `BeforeHandoff` and its doc 8, the internal seams and their doc 8, `New`'s copy 1, `handoffWait` and `only` 24, send's hooks 10; the fix's helper and its doc 10, send's doc 1. `handoffWait` is a type of its own for the reason above, and the docs follow `grantWait.only`'s and the other seams' shapes line for line. The two harness files are +14 net together, at their cap.

### The version and the rule

Commit 6: `qualificationVersion` 76, the runbook's five pins and a paragraph on what 76 covers (`ops/b470-native-qualification.md:1367-1377`); `LegacyVersion` stays 35. `.claude/rules/player.md:81` gains one sentence, its long form after round 3's in `ops/History-rules-player.md` (`:96`). For the budget, `player.md`'s entry "B470 2c.1 native is provisional and CLI-only" moved verbatim to that History file (`:288`, by `scripts/doc-split/move_entry.py`), leaving its one-line pointer: `player.md` is 99,211 B, from 99,856.

### Left open

Backlog B1352-R1-A, B1352-R2-A, B1352-R3-A and B1352-R4-A (provisional ids).
