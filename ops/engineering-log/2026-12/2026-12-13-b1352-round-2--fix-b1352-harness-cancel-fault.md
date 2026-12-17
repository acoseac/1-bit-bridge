## 2026-12-13 — B1352 round 2: a decided backend refusal and a failed release survive a stop

The second round on `fix/b1352-harness-cancel-fault`, from b9935c81; round 1 is `ops/engineering-log/2026-12/2026-12-12-b1352--fix-b1352-harness-cancel-fault.md`. Lines are at the branch's head. A file named without its directory is `cmd/bridge`'s, and `engine` is `internal/player/engine`. The integration test runs on the overlay `scripts/native-integration-overlay.py` writes, which drops the file's build-tag line, so a line it reports is the file's less one; the lines below are the file's.

### The interleavings

Round 1 kept a backend refusal the lifecycle's loop returned. Two ways past it were left, read from the code; each case below now runs one:

- A refusal the engine decided while the command's context was live, which a handled `s` outran. Once the owner has admitted a command and its one-slot reply is still empty, the command's recheck finds no answer and returns an admitted cancellation (`ReasonCancelled`, `context.Canceled`, not `ErrNotAdmitted`), which the filter drops, and the run exited 0.
  - C2, `TestNativeIntegrationQueuedRefusalSurvivesStop` (`output_dsdtest_integration_test.go:2101-2183`): C1's refused Resume, its reply held on the owner after its step published and before its send (`engine.Seams.BeforeReply`, item 1a) while `s` stops the run. `failedClose` also fails the DoP node's close.
  - C4, `TestNativeIntegrationStartRefusalSurvivesStop` (`:2185-2214`): a PCM Start the backend refused (the sink's open refused), its session's release held (`playback.Seams.Releasing`) while `s` stops the run and the shutdown's marked `ReasonClosed` answer to the Play is held.
- A release the engine left unconfirmed, which no diagnostic said. C3, `TestNativeIntegrationCancelledReopenCloseFailure` (`:2216-2271`): a pause past 30 s, then a Resume whose reopen's admission is held at its attachment while `s` stops the run; the shutdown answers the Resume `ReasonClosed`, unmarked, and clears its waiter; the admission then refuses, the run having ended, and in `failedClose` the reopened node's close fails. The sink's joined answer reaches no caller, and `Backend.Wait` answers nil beside the failed cleanup.

Each case witnesses its order: the stop hook's `*nativeStop` for `s` and the armed Play's admitted cancellation within 1 s of `s` (`stopNow`), the held reply (`requireClosed`), the one session started and released, and the one native sink's `Done` and `CleanupResult` (nil, or the injected error and `alsapcm.ErrReleaseUnconfirmed`) with the DAC's opens and closes counted and its node closed (`requireSinkCleanup`). `requireOutcome` (`:1784-1839`) names each leaf of the lifecycle's result and requires the exit, the report's error and the bytes of the run's injected stderr writer byte for byte; the process's own stderr, where the engine logs, is not compared. `startBackendScenario` starts the run on a parent its cleanup cancels, lets go every hold an override registered, closes both pipe ends and joins the run within 10 s.

Before C2 was written, C1 ran at b9935c81 on a logging copy of the test: exit 1, End `stopped`, no contact, its report's error and its injected stderr writer's bytes one refusal, the writer's with one newline more. That text is frozen as `refusedResumeWant` (`:2098-2099`).

### P0

The predictions were written before any run, on 0b7942a1 (item 1a's observation seams) with the tests alone, the tree 303267a0 committed. Every precondition held, and each red was the one predicted:

| Case | At P0 |
|---|---|
| C2/successfulClose | `:2182` keeps [cancellation], want [cancellation resume]; exit 0, error and injected stderr writer empty |
| C2/failedClose | `:2182` keeps [cancellation], want [cancellation resume release]; exit 0 |
| C4 | `:2213` keeps [cancellation], want [cancellation start]; exit 0 |
| C3/failedClose | `:2270` keeps [cancellation], want [cancellation release]; exit 0 |
| C3/successfulClose | passes |

C2 ran standalone first, then both leaves together; every other native-integration test passed beside them. The cleanup witnesses passed in every leaf.

### The decision record

Item 2b (ed15be76). `engine.WithCommandDecision` (`internal/player/engine/engine.go:1072-1093`) returns a context carrying a private record and a reader that never waits and hands an error over once. `decide` (`:1113-1127`) takes a command's first decision at two sites: `answer` (`:1164-1177`), after its replied and grant guards and right before the outbox append; and `playFailed` (`transport.go:445-461`), at each undecided playback waiter's first outcome and at an outstanding Resume waiter's `waitErr`. It samples the command's context at the decision, nothing between: an error decided while it was live is staged, one decided once it had ended never is, and the first decision stands, a success's included. `flushDecisions` (`engine.go:1129-1141`) sends what is staged, never waiting, on each record's one-slot channel, right after each `publishIfDirty` of `advance` (`owner.go:298-299`, `:308-309`) and `finish` (`:406-407`), before `sendReplies`, whether or not the step published and whether or not it holds a reply.

The lifecycle (`output_dsdtest_backend.go:253-269`) runs its eight engine command sites (`:273`, `:281`, `:286`, `:329`, `:333`, `:336`, `:340`, `:343`) through `command`, keeps the reader only where the raw return is an admitted cancellation (`:265`), dropping the one kept before, and at its bounded teardown joins, for a `*nativeStop` cause alone, a top-level `ReasonBackend` decision once, as decided (`:228-236`), before the backend's wait.

A native Start is outside it: its failure faults (`onFault`) and is answered `ReasonFault` `backend_error` with no cause, which nothing rebuilds.

### The final release

Item 3b (3f20689d). The teardown (`:217-252`) marks the engine ended when `done` closes within its one bound, joins the bound's error otherwise, always joins `Backend.Wait`, and after it may still find `done` closed by a receive that never waits. Only for an engine seen to end does it read `eng.Snapshot().ReleaseUnconfirmed()`, joining `alsapcm.ErrReleaseUnconfirmed` wrapped with the session, "the release of session N was never confirmed: the device may still be held", whatever else was joined (`:245-251`). The filter and `executeNativeTest`'s cleanup guard are unchanged.

### The opt-in

The new API has one production user: `command` (`output_dsdtest_backend.go:259`), the only call of `WithCommandDecision` outside the engine's tests (`command_decision_test.go:164`, `:199`, `:236`). `Engine.do`, admission, `publishIfDirty` and its call sites, the outbox and `sendReplies` are unchanged. `answer` appends the same reply and returns the same value, `decide` records nothing for a context without the record, and `playFailed`'s assignments are as they were. The private bracket seam (`seams.deciding`) is set by the engine's package tests alone, and `Seams.BeforeReply` is nil in production.

The existing tests on that path pass: `TestACommandAdmittedBeforeItsCallersDeadlineMayHaveRun` (`admission_test.go:158`), `TestAReplyComesAfterItsSnapshot` (`lifecycle_test.go:285`), `TestARefusedReopenStaysPausedWithTheReason` (`pause_test.go:37`) and the engine package whole. A delivered answer is never recovered: the reader is dropped on every return but an admitted cancellation, and C1, whose refusal is delivered, keeps that refusal alone.

### The admission limitation

The filter's order is round 1's. A refusal delivered to a waiter is `waited(err)`, whose two children, the refusal and `ErrAfterChange` (`errors.go:187-202`), the filter splits. Where the refusal is an admission that found the run ended, it drops and `ErrAfterChange` stays alone, so a PCM Start's refusal so delivered exits 1. `TestAnAdmissionOnceTheRunEndedSaysSo` builds only the inner refusal. A stop exits 0 only with its release confirmed and nothing else kept: not every run-ended admission exits 0.

### Results

E1 and E2 are `TestCommandDecisionCancellationOrder`'s `cancelBeforeDecision` and `cancelAfterDecision` (a Resume's refusal, its context ended just before the decision, and just after it), E4 its `cleanPause` (a refused Pause, whose step publishes nothing), and E3 `TestCommandDecisionStartWaiter`'s four leaves (a Start refused at a held release, the context ended before the waiter's outcome, after it and after its publication, and a Play left live, `delivered`, answered the refusal marked `ErrAfterChange`). They were written with 2b, their predictions first, and passed at their first run.

| Case | 2b alone (ed15be76's tree) | Both (3f20689d) |
|---|---|---|
| C2/successfulClose | passes: the refusal, exit 1 | passes |
| C2/failedClose | `:2182` keeps [cancellation resume], want [cancellation resume release]; exit 1 | passes: the refusal, then the release |
| C4 | passes: the refusal, exit 1 | passes |
| C3/failedClose | as at P0 | passes: the release alone, exit 1 |
| C3/successfulClose | passes | passes |
| C1 | passes | passes, its diagnostic exact from item 4 on |

### Negative controls

Each was predicted in writing before it ran, at ead817b4 on a clean tree: one file mutated, each anchor counted once, then restored from HEAD, the tree clean after. Each ran G-1's cases with the three other lifecycle users, `TestNativeIntegrationDoPBackendLifecycle`, `TestNativeIntegrationApprovedNativeDoPNative` and `TestApprovedTransitionScenarioNeverProbes`, and E1 to E4. Every case outside the red column passed.

| Control | Mutation | Red, observed |
|---|---|---|
| K-9 | the teardown's join of a recovered decision disabled | C2/successfulClose and C4 exit 0; C2/failedClose keeps the release alone, exit 1 |
| K-10 | the final release's join disabled, both waits kept | C3/failedClose exits 0; C2/failedClose keeps the refusal alone, exit 1 |
| K-12 | the release's `%w` made `%v` | both failedClose cases keep a `*errors.errorString` of the same text where the release was; exit, report and injected stderr writer unchanged |
| K-11 | `playFailed`'s playback-waiter `decide` removed | E3 `cancelAfterDecision` and `cancelAfterPublication` read nothing (`command_decision_test.go:271`), the witness kept; C4 exits 0 |
| K-13d | `answer` stages a decision whatever the context | E1 reads the refusal at the reply (`:187`) |
| K-13w | the playback waiter's decision staged whatever the context | E3 `cancelBeforeDecision` reads the refusal (`:269`) |
| K-14d | `answer`'s context sampled at the flush | E2 reads nothing at the reply (`:185`) |
| K-14w | the waiter's context sampled at the flush where the deciding seam is set | E3 `cancelAfterDecision` reads nothing (`:271`); C4 passes |
| K-15 | `answer` hands its decision over at once | E2 reads it at the decision (`:171`), then nothing at the reply (`:185`) |

### The version, the rule and the corrections

Item 4 (a4758d5c): C1 requires its report's error to be the frozen refusal and its injected stderr writer's bytes that refusal and one newline; the gate's real-sink step requires a PASS line for C1, C2, C4 and C3 beside its six earlier names; the stop hook's doc and round 1's account of it say what it hears; `player.md`'s ALAC edit-list title ends with its period.

Item 5 (ead817b4): `qualificationVersion` 74, the runbook's five pins and a paragraph on what 74 covers; `LegacyVersion` stays 35.

Item 6: `player.md:81` gains the decision and release sentence, and its long form follows round 1's in `ops/History-rules-player.md`, which now qualifies round 1's claim that the filter is the only place the harness sees a release not confirmed. Round 1's entry qualifies that claim (`:25`) and its bounded waits (`:45`).

### Left open

Backlog B1352-R1-A (a provisional id) stands, and backlog B1352-R2-A (a provisional id) is new. Nothing was stopped.
