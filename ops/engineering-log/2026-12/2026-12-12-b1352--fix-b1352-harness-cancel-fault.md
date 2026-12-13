## 2026-12-12 — B1352: the native harness keeps a backend refusal at a stop (B1350 decided with it)

The fix on `fix/b1352-harness-cancel-fault`, from 1ddbf1f0. Lines are at the branch's head. A file named without its directory is `cmd/bridge`'s, and `playback` is `internal/player/playback`. The native-integration test runs on the overlay `scripts/native-integration-overlay.py` writes, whose copy of the test drops its build-tag line, so a line it reports is the file's less one; the lines below are the file's.

### The defect

`bridge output dsd-test` ends a run on a handled `s` or `q` by cancelling it with a `*nativeStop` (`output_dsdtest_input.go:178`, its end the word `Error` gives at `:38`). The stop's defer in `executeNativeTest` (`output_dsdtest_run.go:100-107`) takes the end from it, sets the contact to nil and filters the run's error through `withoutNativeCancellation`, which split a `[]error` wrapper and dropped whatever matched `context.Canceled` unless it matched `alsapcm.ErrReleaseUnconfirmed`.

The B1233-FU round 2 entry (`ops/engineering-log/2026-12/2026-12-11-b1233-fu-round-2--fix-b1233-fu-leafd-pr1fu.md:43-46`) read from the code, and never ran, how that hides a backend refusal. A Pause cuts a successor's prefill (`internal/alsapcm/sink_dsd.go:1113-1118`); the producer's `openFailed` selects a fault whose cause is that cut's cancellation; a Resume is refused with the fault's words and that cause; the engine answers the Play `ReasonBackend`, "the backend could not resume" (`internal/player/engine/transport.go:1464`); the backend-lifecycle loop returns it as the run's result; and a later `s` joins the context's error. The filter dropped both, and the run exited 0 over a backend refusal. C1 below runs it.

### The decision

D-1. An admission refused because the run had ended carries `errNativeRunEnded`. The harness's `admit` returns `nativeRunEnded(runCtx)` at each of its three checks (`output_dsdtest.go`): nil while the run runs, and `fmt.Errorf("%w: %w", errNativeRunEnded, ctx.Err())` once it has ended. Its `context.Canceled` identity stays, and `errors.Is` finds the sentinel through the check after open's wrap (`internal/alsapcm/sink.go:197-198`) and the engine's (`transport.go:1464`).

D-2. `withoutNativeCancellation` (`output_dsdtest_input.go:216-239`) splits a `[]error` wrapper unless the value itself is an `*engine.Error`, classifies each part whole, and answers a new join of what the parts keep, nil for none. An error it does not split is kept or dropped by the first step it matches:

1. `alsapcm.ErrReleaseUnconfirmed`: kept.
2. `errNativeRunEnded`: dropped.
3. `engine.ReasonOf` is `ReasonBackend`: kept, whatever its cause holds.
4. `context.Canceled`: dropped.
5. Anything else: kept.

The guard on `*engine.Error` has no row and no control: that type unwraps singly (`internal/player/engine/errors.go:232`), so no value reaches the guard today. It keeps a later `[]error` unwrap on the type from stripping its reason.

D-3. Step 1 stays ahead of step 2. On a refused reopen whose close failed, the DSD sink answers `errors.Join(ErrReleaseUnconfirmed, refusal, closeErr)` (`internal/alsapcm/sink_dsd_writer.go:249-252`), which carries the sentinel beside the release, and `Backend.Wait` never reports it, so the filter is the only place the harness sees it where that answer reaches the run's error. Where the engine's shutdown had answered the Resume first, that answer reached no caller and nothing said the release until the lifecycle read its ended engine's final state (3f20689d; `ops/engineering-log/2026-12/2026-12-13-b1352-round-2--fix-b1352-harness-cancel-fault.md`).

### The seams

Item 1b: `playback.Seams.Faulted` (`playback/backend.go:104-106`, called through `Backend.faulted`, `:476-481`). `openFailed` (`playback/producer.go:836-862`) tells it once it has selected the open's fault and let the session's lock go, before its wake (`:857-859`). It is nil in production: one nil check for each fault an open selects. `playback/backend.go` and `producer.go` are outside the qualification guard.

Item 7: the harness's player seams (`nativePlayerSeams`, `output_dsdtest.go`) take the backend's test seams (`backend`, passed as `playback.Config.Seams`, `output_dsdtest_backend.go:193`) and a stop hook (`stopped`). The hook hears each cause `executeNativeTest` passes through `runCancel`, the `cancelRun` it is handed, once `cancelRun` has returned, repeated calls and nil included; it hears neither the parent's cancellation nor the outer deferred cancel. Both seams are nil in a run.

### C1

`TestNativeIntegrationRefusedResumeSurvivesStop` (`output_dsdtest_integration_test.go:1580-1723`) runs the DoP backend-lifecycle scenario with a 300 ms prefill, which outlasts the fake DAC's 200 ms buffer. The run plays at once (`output_dsdtest_backend.go:232`, before its loop), so the brief's first space was left out: a space while it plays pauses (`:277-284`).

The steps:

1. The test grants the DAC 20 ms at a time until the DoP sink opens, then revokes it. The prefill fills the buffer, starts the stream and waits for room with its activation unanswered (the `NativeActivate` steps hold `activate`, not `answered`).
2. With the reporter parked at its next step (`Seams.Reporting`), a space pauses. The engine shows the pause and no fault, and the producer selects the open's fault (`Seams.Faulted`).
3. A second space's Resume is refused with `ReasonBackend`, which the loop returns. Its teardown's cancel releases the session (`Seams.Releasing`), whose release waits on the parked reporter.
4. `s` comes then, and the stop hook must hear it within 1 s.
5. With the reporter let go, the run must exit 1, its end `stopped` and no contact, its stderr carrying `player: play: backend_error: the backend could not resume (the device could not be opened for the next transport: `.

Every wait for an event is bounded, at 30 s or the stop hook's 1 s, and lets the reporter go before it fails; the grant loop as a whole has no deadline of its own, and the key writes no bound (backlog B1352-R2-A, a provisional id).

At dfefcfe0, the test's commit before the fix, it failed in 0.27 s:

- `:1714: the run exited 0 over the refused resume, want 1; stderr ""`
- `:1720: stderr "" does not carry the refusal ...`

The overlay reported these as :1713 and :1719. From 76f589d2 on, the test passes in 0.27 s.

### The rows

- `TestAStopKeepsABackendRefusal` (`output_dsdtest_test.go:124-179`) holds the filter row by row. R1 to R3 are dropped, and R4 and R7 keep a new join of what stays. R5, R6, R10 and R12 are kept as they are. R8 and R9 are dropped: the refusal of an admission that found the run ended, alone and beside a cancellation. R11 is a backend refusal in a `[]error` wrapper that is not a join, kept as a new join of it.
- `TestAnAdmissionOnceTheRunEndedSaysSo` (`:181-208`) holds the sentinel: nil while the run runs, and a live run's refusal kept. Once the run ends, the error matches `errNativeRunEnded` and `context.Canceled`, and its refusal, wrapped as the sink and the engine wrap it, is dropped.
- `TestAFaultSelectedAtAnOpenIsToldWithNoLockHeld` (`playback/fault_cause_internal_test.go`) holds the seam. It is told once of a fault an open selected, with the session's lock free, and told nothing of a transport's refusal or of a refusal beside a standing fault.

### Negative controls

Each was predicted in writing before it ran. Each mutated one file of the committed tree at 952a6390, was reverted with `git checkout --`, and left the tree clean.

One command ran each control: the overlay, `-race`, `-count=1`, over R1 to R12, A1 and C1. K-7 also ran F1 in `playback`. To keep each control building:

- K-1, K-4 and K-5 disable their step by adding `&& e == nil` to its case, which never holds there. Deleting step 1 would leave `alsapcm` unused in the file.
- K-2 adds the same to the split's condition.
- K-8 adds `_ = runCancel` beside the call.

| Control | Mutation | Red, observed | Green, observed |
|---|---|---|---|
| K-1 | step 3 disabled | R6, R7, R11; C1 (exit 0, stderr empty) | R1-R5, R8-R10, R12, A1 |
| K-2 | no split | R4, R7, R11 (each the input itself) | R1-R3, R5, R6, R8-R10, R12, A1, C1 |
| K-3 | `nativeRunEnded` returns the bare `ctx.Err()` | A1 | every R row, C1 |
| K-4 | step 1 disabled | R5, R10 | R4 and the other rows, A1, C1 |
| K-5 | step 2 disabled | R8, R9, A1 | R10 and the other rows, C1 |
| K-6 | step 2 ahead of step 1 | R10 | the other rows, A1, C1 |
| K-7 | `faulted` called before `s.mu.Unlock()` | F1's refused open on a live session (the lock held) | F1's other two cases, every R row, A1, C1 |
| K-8 | `cancelRun` handed to `executeNativeTest` | C1, at its 1 s bound (`:1708`) | every R row, A1 |

### The version and the rule

`cmd/bridge/output_dsdtest` is a guarded prefix, so `qualificationVersion` moves to 73. The runbook's five pins move with it: lines 3, 4, 253, 342 and 390 of `ops/b470-native-qualification.md`. A paragraph there says what 73 covers.

`player.md:81`'s last bolded sentence carries the harness's half. Its long form in `ops/History-rules-player.md` gives the order and the reason.

To fit `player.md`'s budget, the ALAC edit-list entry moved to that History file verbatim (`move_entry.py --line 54`); its pointer keeps its Don't sentence. `player.md` went from 99,895 to 99,247 bytes. `verify_moves.py --base 1ddbf1f0` passes when given an `--edit` for each block the branch rewrites: line 81, its long form, and the runbook's four version blocks.

### Left open

Backlog B1352-R1-A (a provisional id).
