## 2026-12-06 — B1186: a Play at a failed native close's cancellation answers its cleanup

Branch `fix/b1186-release-unconfirmed-resume-gap`, from main 68ad2ed5, where B782 is merged. One
commit holds the fix in `session.closeOutput`, the regression row, the rule and its long form and this
record; a records-only commit after it adds the inverse control's and the final checks' results.

### The gap

`closeOutput` claims the output closed once, under the session's lock, and closes the sink unlocked;
the native adapter's Close waits for the writer's `Done` and answers `CleanupResult()`. It then
published the two native results in two holds with an unlocked step between: the terminal result as
the session's fault (where none stood), then the native life's cancellation (`out.nativeCancel`), and
only after that the cleanup's error joined to `releaseErr` with `engine.ErrReleaseUnconfirmed`. A
Resume reads the release, then the cleanup, then the fault in the step that decides
(`resumeRefusedLocked`), so one that ran during the cancellation found the fault and no cleanup and
answered the fault's words alone: `ReasonBackend`, with neither the sentinel nor the close's error in
its chain. B782's record named the window and left it open.

### The fix

After Close returns, one hold of the session's lock publishes both: the terminal result's reason and
detail as the fault only where there is a result and no fault stands, and, independently, a non-nil
cleanup error joined to `releaseErr` with `engine.ErrReleaseUnconfirmed`, an earlier fault
notwithstanding. The lock is let go before the cancellation; the close's note follows the cancellation
as before, and the fault's delivery stays the reporter's. The result is read before the lock is taken,
once the writer is done.

### The row

`TestNativeIntegrationPreparedDSDActivationAcrossPublication`'s `play_at_failed_native_close_cancel`,
two cases on one schedule, each case's rig, goroutines, gates and cleanup inside a `testing/synctest`
bubble: `newB782RigWith` with a row-only switch (`b782Opts.manual`) under which the reporter's tick is
the test's sends alone, no periodic pump, and an entry count on the rig's `Seams.SinkCall`.

1. The `p, a, p` queue, its DSD64 successor native, the producer held at `Installed` before its first
   write. Under the session's lock the test finds that output current by its occurrence, its native
   sink and no frame submitted, and wraps its life's cancellation in a function that says it was
   entered, waits for the test, then calls the saved one; opening the installation's gate orders that
   assignment before the producer's unlocked read in `closeOutput`. The gate's cleanup, idempotent, is
   registered before the producer goes on.
2. Fault forwarding held at its gate; the fake node's next close parked and set to fail with an error
   the row keeps; the middle entry deleted through the engine. The revoked node's close parks, the
   replacement is prepared, the installation is let go, and the producer's transition to the
   replacement claims the old output closed while it is still current and drained. With the close
   still parked, a Pause through the engine answers nil: paused, one live 30-second native release arm.
   The first case requires no fault there; the second records an earlier fault (`s.faulted`) and keeps
   its reason and detail.
3. The close let go, the producer held at the cancellation's entry, the fault kept from the owner: the
   fault standing is the native result's (`device_error`) or the earlier one (`backend_failed`). A
   fresh Play through the engine is answered while the cancellation waits, the bubble then quiescent:
   `ReasonBackend`, no sink call and no opener call between before and after, the same pause (its
   sequence) and the same release arm, neither stopped nor fired. `errors.Is` asks the Play's error
   for `engine.ErrReleaseUnconfirmed` and for the close's error apart: a missing sentinel is the verdict,
   kept, its unwrapped backend cause checked to be the stored fault's detail alone; the sentinel without
   the close's error fails at once.
4. The cancellation goes on and the fault is delivered: the owner holds that one fault, the session's
   `down` closes, and `releaseResult` wraps both errors. Only then is a kept verdict reported, as
   "Play at nativeCancel lost engine.ErrReleaseUnconfirmed".

### Red first

The test-only change over the parent's production code (68ad2ed5's `session.go`), Linux amd64, Go
1.27.3, tags `ts_omit_webclient,ts_omit_debugeventbus`, through `scripts/native-integration-overlay.py`,
`-race -v -count=1` and the row's anchored `-run`. Predicted in writing before the run, and so it ran:
both cases ran and failed solely at the row's last assertion (line 4248 of the overlay's copy, which
drops the build-tag line: line 4249 of the source), every earlier assertion passing, teardown included;
no skip, timeout, race report or deadlock.

- `the_close_faults_first`: "Play at nativeCancel lost engine.ErrReleaseUnconfirmed: player: play:
  backend_error: the backend could not resume (native release unconfirmed / b1186: the revoked node's
  close failed)", the cause's two lines the native result's text, which carries the close error's
  words and not the error.
- `an_earlier_fault_stands`: "Play at nativeCancel lost engine.ErrReleaseUnconfirmed: player: play:
  backend_error: the backend could not resume (player backend: an earlier step panicked; the bridge's
  log has why)".

The test patch was then saved outside the worktree, the parent restored clean and the same patch
applied again (its bytes and its diff identical). The row's opening comment was reworded once after a
first such cycle, so the cycle above, red to this green, ran again on the text committed, to the same
two messages.

### First green

With the fix alone added, the overlay regenerated, the identical command: both cases passed, no skip,
race report or deadlock. The whole integration test and `TestNativeIntegrationReleaseCleanup` then
passed beside it under `-race` (64 PASS lines, none skipped): the three refused-open Plays
(`an_empty_look_beside_a_refused_open_before_its_fault`, `an_empty_look_after_a_refused_open_faulted`,
`a_fresh_play_after_a_refused_open_faulted`) and the Stop row unchanged, both revoked-successor close
rows, the failed close's wait in its bubble and `TestNativeIntegrationReleaseCleanup/close`.

### Line counts

Added over 68ad2ed5 by `git diff --numstat`: production 9 (8 removed), `session.go` alone, against a
budget of 20; test 117 (5 removed), helpers included, against 120; the rule's line 96 bytes, the file
at 99,990 of its 100,000; its long form one sentence replaced, 416 bytes.

### The inverse control

On 6ac30265 the production diff from 68ad2ed5 is `session.go` alone, one hunk in `closeOutput` (three
at no context, each in it). The parent's `session.go` was written over the working tree's copy alone,
the index untouched; its `closeOutput` holds the split exactly once, in order: the fault's publication,
the unlock, the cancellation, a second lock, the cleanup's join. With the overlay regenerated, the
identical command failed both cases again at the same assertion (overlay line 4248, source line 4249)
with the same two messages, as predicted in writing. `session.go` was restored from 6ac30265 in a
`finally`, `git diff` and `git status` empty, the overlay regenerated, and the row passed again, both
cases.

### Other cleanup writers

No twin: the other writers of `releaseErr` (a native open that panicked with its close unconfirmed, a
refused native open whose close failed, the teardown's recovered close) each publish one result in one
hold, before any fault their caller records, so a Resume that reads the cleanup before the fault never
meets a fault without it; the DSD check publishes its end and its cleanup's verdict in one step under
the backend's lock.

### Final checks

On 6ac30265, Linux amd64, Go 1.27.3, tags `ts_omit_webclient,ts_omit_debugeventbus`, in one session:
the pinned gofmt listed neither Go file; `make vet` passed for linux/arm and for linux/386; `make
docs-check` passed; the row `-race -v -count=100` through the overlay gave 100 PASS lines for each
case, none failed or skipped (17.2 s); the package `-race -v -p 4 -count=3` through the overlay gave
1,836 PASS lines, none failed or skipped (44.8 s), each of the three refused-open Plays, the Stop row,
both revoked-successor close rows, the failed close's wait in its bubble, both new cases and
`TestNativeIntegrationReleaseCleanup/close` passing three times; the whole module under `-race`
(`go test -race -p 4 -timeout 45m -count=1 ./...`, its TMPDIR on disk), 95 packages ok (2,190 s;
cmd/bridge 2,105.5 s); `make fmt vet test build-all` passed, fmt changing nothing, vet clean, 95
packages ok (cmd/bridge 2,111.5 s), the build tags' check and all six targets built (2,221.6 s); the
tree clean after each. Before the fix's commit, playback's `-race` run plain (9.6 s) and through the
overlay (15.6 s), alsapcm's (156.2 s), and cmd/bridge's citation, docblock, keeper and drain guards with
the record staged had passed. Native Windows and macOS runs are the PR's CI's.
