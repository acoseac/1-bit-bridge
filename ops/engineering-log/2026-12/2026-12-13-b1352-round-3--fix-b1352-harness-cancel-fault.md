## 2026-12-13 — B1352 round 3: a handled stop's shutdown answer keeps the command's decision

The third round on `fix/b1352-harness-cancel-fault`, from d9fd9dbd; round 2 is `ops/engineering-log/2026-12/2026-12-13-b1352-round-2--fix-b1352-harness-cancel-fault.md`. Lines are at the branch's head. A file named without its directory is `cmd/bridge`'s, and `engine` is `internal/player/engine`. The integration test runs on the overlay `scripts/native-integration-overlay.py` writes, which drops the file's build-tag line, so a line it reports is the file's less one; the lines below are the file's.

### The race

A handled `s` or `q` cancels the harness's context with a `*nativeStop` cause, and the engine's run context and each command's context derive from it. The shutdown (`beginShutdown`, `engine/owner.go:314-352`) answers each playback waiter `waited(closing)` and each backend call's waiter `closing`, both `ReasonClosed`. Where that reply reached the command's one-slot channel before the caller's look once its context had ended (`engine/engine.go:1005-1016`), the call returned the shutdown's answer and never an admitted cancellation: round 2's `command` kept no decision's reader for it, and the teardown kept `ReasonClosed`. A Start the backend refused was reported as the shutdown, and a clean pause or stop exited 1.

### The order, forced

Item 3 (de0e1d1a) adds two engine seams, nil in production: `Seams.CallerCancelled` (`engine.go:1009-1011`), on the caller's goroutine once its context has ended and before its look, and `Seams.AfterReply` (`:1219-1221`), on the owner's once a reply is sent. Item 4 (8ef52271) adds `stopWitness.stopFirst` (`output_dsdtest_integration_test.go:1810-1843`): it sends `s` with the reply held at `BeforeReply` and the caller at `CallerCancelled`, requires the stop hook's `s` and both holds within 1 s, lets the reply go, waits for its send (`AfterReply`), then lets the caller look, and requires the raw return to be the reply sent: the op's `ReasonClosed` with no answer, `ErrAfterChange` as given and, since Decision 1, `ErrShutdownAnswer`. Seven cases run it on the real engine and backend:

| Case | Test | The run |
|---|---|---|
| C4s | `TestNativeIntegrationStartRefusalSurvivesShutdownAnswerFirst` (`:2473-2496`) | C4's PCM Start, its sink's open refused |
| C3s | `TestNativeIntegrationCancelledReopenShutdownAnswerFirst` (`:2501-2553`) | C3's held reopen, its node's close clean and failed |
| Cn | `TestNativeIntegrationNextStartRefusalShutdownAnswerFirst` (`:2559-2588`) | a Next to a track whose sink's open is refused |
| Cp | `TestNativeIntegrationCleanPauseShutdownAnswerFirst` (`:2593-2618`) | a clean Pause |
| Cs | `TestNativeIntegrationCleanStopShutdownAnswerFirst` (`:2623-2639`) | a clean Stop |
| Ct | `TestNativeIntegrationStartTimeoutShutdownAnswerFirst` (`:2645-2664`) | a Start past its 5 s timeout |
| Ck | `TestNativeIntegrationRefusedEntryShutdownAnswerFirst` (`:2670-2699`) | an entry refused at its start, its file moved |

### P0

The predictions were written before the run, on de0e1d1a with item 4's tests alone, committed as 8ef52271 after it. Each held, and `stopFirst` passed in every case, so the seams force the order:

| Case | At P0 |
|---|---|
| C4s, Cn | keeps [closed after change], want [start]; exit 1 with the play's or the next's shutdown answer |
| C3s/failedClose | keeps [closed release], want [release]; exit 1 |
| C3s/successfulClose, Cp | keeps [closed], want []; exit 1, want 0 |
| Cs | keeps [closed after change], want []; exit 1, want 0 |
| Ct, Ck | pass: the shutdown's answer kept, as `shutdownAnswerWant` (`:2053`) freezes it |

A scratch probe read each final snapshot: no fault, no skip and no unconfirmed release in C4s, C3s/successfulClose, Cn, Cp, Cs and Ct; one `device_error` fault, the native release's failed cleanup, and an unconfirmed release in C3s/failedClose; one `missing_file` skip in Ck. Ct's last stop was `backend_timeout`, its decision `ReasonTimeout`.

### The marker

Decision 1 (4d19b85e). `engine.ErrShutdownAnswer` (`engine/errors.go:204-211`) is carried by `shutdownAnswer` (`:213-219`): its `Error` the refusal's own text, one `Unwrap() error` to the refusal and none of `[]error`, its `Is` true for the sentinel alone. `marked` (`:221-222`) is applied at the shutdown's two waiter answers alone (`owner.go:325-336`): `waited(marked(closing(w.c)))`, inside `waited`, so the filter's split of `waited`'s two children leaves the printed text as it was, and `marked(closing(c.waiter))`. A parked command's answer (`:321-323`), one the owner dispatches once closing, and `do`'s once the owner has gone (`Done`, which an owner panic closes) carry none. No answer's text, reason, `ErrAfterChange` or other `errors.Is` target changes, and nothing matches on `Detail`. `TestOnlyTheShutdownsWaiterAnswersCarryItsMarker` (`engine/command_decision_test.go:305-390`) pins all five answers, each by its exact text through `closedAnswer` (`:292-303`).

### The harness

`answeredByStop` (`output_dsdtest_backend.go:384-392`) is the marker under a `*nativeStop` cause. `command` (`:280-297`) keeps the decision's reader for it, every lifecycle op alike, beside an admitted cancellation. The teardown (`:217-279`) sets the marked answer aside, reads the decision once, joins a `ReasonBackend` decision as round 2 did, and drops the answer only where all of these hold: the cause a handled stop and the reader kept; `done` closed within the first bound; `Backend.Wait` nil; the decision none or `ReasonBackend`; the final snapshot with no skip and no fault but beside an unconfirmed release. Otherwise it joins the answer back first, its bytes as before. A signal or the `--seconds` deadline is no handled stop. `TestOnlyAHandledStopsShutdownAnswerKeepsTheDecision` (`output_dsdtest_test.go:217-258`) pins `answeredByStop` in eight rows.

Two readings, both in the rule. The unconfirmed release is reported on its own and keeps nothing: C3s/failedClose's failed cleanup records a `device_error` fault beside it, so the no-fault condition is waived while that release is reported, which the K-U control below removes. Ck's skip is in the final snapshot alone: the run reports the kept shutdown answer and not the skip, and K-21 shows that the skip is what keeps it.

### The bounded drain and the wording

Item 5 (ac48abc1): `drainLoopOnCleanupWithin` (`background_drain_test.go:127-147`) cancels, waits at most its bound, reports past it and returns, never waiting on the test's deadline after; `startBackendScenario` joins its run with it (`output_dsdtest_integration_test.go:1401`: 10 s, `t.Errorf`), its `cancel()` and pipe closes registered after it so they run first, and the audit takes it (`background_drain_test.go:255`). `TestNativeIntegrationBoundedDrainReportsAHeldRunAtItsBound` (`output_dsdtest_integration_test.go:1418-1464`) holds a run past a 100 ms bound, a watchdog letting it go 5 s on. Commit 7 gave it that name: its first did not begin with `TestNativeIntegration`, the `-run` of the one CI step that builds its file (`.github/workflows/gate.yml:791`) and of the runbook's own command, so neither would have run it. Item 7 (122bbb9a): round 2's record and History said stderr where only the run's injected writer is compared; the process's own stderr, where the engine logs, is not. No assertion changed.

### Results

Decision 1's predictions were written before its first run, and each held. Both G-1 commands at 4d19b85e: `cmd/bridge` 32 PASS lines, no FAIL and no SKIP; `playback` 4 PASS lines. C4s and Cn keep the start refusal alone, C3s/failedClose the release alone, and C3s/successfulClose, Cp and Cs exit 0 with nothing said; Ct and Ck keep the frozen shutdown answer; C1 to C4, the held-run case, the drain audit and the eight `answeredByStop` rows pass. The engine's marker case passes its three leaves: the waiting Play's answer marked and the parked Pause's not; a backend-held Pause's marked and a Stop dispatched once the engine is closing not; `do`'s answer once the owner has panicked not.

### Negative controls

Each was predicted in writing before it ran, at 4d19b85e on a clean tree, ahead of commit 6, which changes no Go code but the version constant: one file mutated, each anchor counted once, both G-1 commands run, the file restored from HEAD, the tree clean before and after. Every leaf outside the red column passed.

| Control | Mutation | Red, observed |
|---|---|---|
| K-16 | `command`'s marker branch dropped | C4s, both C3s leaves, Cn, Cp and Cs keep the shutdown's answer |
| K-17 | the drop no longer asks for the decision | Ct exits 0, nothing said |
| K-18a | `answeredByStop` takes every `ReasonClosed` | P3, P4 and P5 answer true (`output_dsdtest_test.go:254`) |
| K-18b | the parked answer marked (`owner.go:322`) | the engine's parked Pause (`command_decision_test.go:329`); both G-1 commands green |
| K-19 | the bounded drain unbounded | the held leaf at its expiry assertion (`:1460`): the case's own 5 s watchdog freed the held run, the unbounded drain then returned and the assertion failed, nothing reported; the outer `-watchdog` never fired |
| K-20 | the marker branch for op `play` alone | Cn, Cp and Cs; C4s, C3s, Ct and Ck green |
| K-21 | the final state's condition dropped | Ck exits 0, nothing said |
| K-U | the U waiver removed | C3s/failedClose keeps [closed release] |

K-16 also turns C3s/failedClose and Cs red, and K-20 Cp and Cs, beyond the case each was first written for; each was predicted.

### The version and the rule

Commit 6: `qualificationVersion` 75, the runbook's five pins and a paragraph on what 75 covers; `LegacyVersion` stays 35. `player.md:81` gains one sentence, and its long form follows round 2's in `ops/History-rules-player.md`.

### Left open

Backlog B1352-R1-A and B1352-R2-A (provisional ids) stand, and R2-A now also takes the cancellation path's discard of decisions other than a backend refusal. Nothing was stopped.
