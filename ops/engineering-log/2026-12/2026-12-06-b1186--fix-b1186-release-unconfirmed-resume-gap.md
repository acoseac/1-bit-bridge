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

### The two Play paths left

Over 0acee5c9 (2026-12-06): one commit holds the fix, the rows, the rule, its long form, the
qualification version and this section through the first green; a records-only commit adds the
per-path controls and the final checks. 0acee5c9 itself, the records commit above, also took out of
this entry's opening line the parenthetical that named B1181 beside B782.

What 0acee5c9 still did, two ways a live paused session answered a Play with its fault's words alone:

- The reporter met the failed close first. A revoked, unwritten native successor's node close failing
  while its sink was still current, drained and not claimed (the producer held at its installation):
  the reporter recorded the ended sink's fault (`device_error`, the result's text) and nothing of the
  cleanup, so `releaseErr` stayed nil until the teardown's `closeOutput`, and a Play answered the
  fault's detail. Behind an earlier fault the reporter is busy forwarding that fault and reads nothing
  more, and a Resume read only what was recorded.
- A Resume closed its own stale open. Paused between transports, the Resume opened the successor
  itself; the successor's entry was deleted as it opened; the Resume closed that open
  (`closeClaimed`, whose `closeOutput` joined the cleanup with the fault), then `unpausedLocked`
  stopped the pause's arm and answered the fault's words, `releaseErr` already holding both errors.

The fix: an output's failed cleanup is joined to `releaseErr` once, by whoever meets it first
(`cleanedLocked`, the output's `cleaned` mark), under the session's lock: `closeOutput` and the
teardown's recovery after a close note that panicked, which joined it a second time before, as well as
the reporter, which reads the current native sink's `CleanupResult` at every step, whatever fault
stands and whatever the end's cause, ahead of the stopped-sink fault it records in the same hold, and
`resumeRefusedLocked`, which collects it after the release and before it tells the cleanup from the
fault (`currentCleanedLocked`); no one waits for the sink's `Done` under the lock. The Resume's stale
open is refused by `resumeRefusedLocked` right after its close, before `unpausedLocked` stops the arm;
with nothing refused it continues as before.

### Their rows

`newB782RigWith` with the manual tick, the `p, a, p` queue, native DSD64, each case's rig and cleanup
inside a `testing/synctest` bubble; shared by both rows, `b782Rig.pauseAt` (the pause, its sequence
and its release's arms at one interval), `refused` (a Play's answer once the bubble is quiescent:
`ReasonBackend`, no sink call, the opener calls expected, then each `errors.Is` apart, a missing
sentinel saved with the cause checked to be the stored fault's detail alone, the sentinel without the
close's error failing at once, the pause and its arm compared whole) and `downChecked` (every hold let
go, the owner's one fault with the original reason and detail, the session's `down`, its release
holding both errors and the close error's words once, then the saved misses).

- `play_after_reported_native_close`: the unwritten successor held at its installation, its writer's
  end held by a new seam, `alsapcm.FakeKernel.ParkNextEnding` in `export_test.go` over the sink's
  existing `ending` hook, before `Done` closes; forwarding held; the next close parked and failing with
  a kept error; the middle entry deleted; the park and the replacement's Prepare; then one locked
  observation, the bubble quiescent, of the sink current, drained and not claimed; a Pause and its one
  live 30-second arm. `the_close_faults_first`: the close let go to the writer's end, the reporter's
  fault held at forwarding, and the result's fault and both errors in `releaseErr` checked before the
  Play, kept as a miss. `an_earlier_fault_stands`: an earlier fault (`s.faulted`) held at forwarding
  while the close is parked, then the close let go to the writer's end. In both a fresh Play with
  `Done` open and the gates held; the successor installed once, nothing submitted.
- `play_after_stale_resume_close`: the PCM predecessor held drained, a Pause and its one live
  one-minute arm; the producer parked once the successor is between transports; the Resume's open of
  the successor held at its open note, the middle entry deleted, the replacement's Prepare returned and
  the saved occurrence dropped under the lock; the next close parked and failing, the open let go, the
  park and its release; the producer and forwarding held through the Play's answer: one opener call,
  the Resume's, no sink call, no handover, no installation and no byte for that open.
- `teardown_counts_a_reported_cleanup_once`, a subtest of its own: the reporter's first case with the
  close note panicking at the teardown. It is apart from the rows because on 0acee5c9 the teardown's
  recovery counts the close error a second time, which inside the row would make the row's red differ
  from its prediction.
- The cancellation row of this entry's first section now waits for the bubble's quiescence and makes
  one locked assertion while the node's close is parked, in place of a polling wait.

The seam is a test file in `internal/alsapcm`, a prefix the qualification gate guards whatever the
file (`CheckVersion`, held to that by the gate's own tests), so `qualificationVersion` moves from 60
to 61 and the runbook's five pins with it (`TestQualificationRunbookVersion`), with a paragraph
saying what version 61 covers.

### Red first, the two paths

The test-only patch over 0acee5c9's production code, Linux amd64, Go 1.27.3, the standing tags,
through the overlay, `-race -v -count=1`, predicted in writing before the run. A first attempt failed
on a fault of the test's own (`downChecked` asked the backend for its session after the teardown,
when it no longer knows it: a nil dereference), which established nothing; with the session taken
before the holds go, the same command:

- `the_close_faults_first` failed solely at its last assertion with "Play lost
  engine.ErrReleaseUnconfirmed: player: play: backend_error: the backend could not resume (native
  release unconfirmed / b1186: the reported node's close failed); before the Play releaseErr <nil>".
- `an_earlier_fault_stands` failed solely there with "Play lost engine.ErrReleaseUnconfirmed: ...
  (player backend: an earlier step panicked; the bridge's log has why)".
- `play_after_stale_resume_close` failed solely there with "the pause {paused:true stopped:true
  fired:false seq:1 arms:1 ...} after the Play, {paused:true stopped:false ...} before; Play lost
  engine.ErrReleaseUnconfirmed: ... (native release unconfirmed / b1186: the stale successor's close
  failed)", the arm the same one.
- `teardown_counts_a_reported_cleanup_once`, by its own `-run`, failed at the release check: the
  release held "native release unconfirmed / b1186: the reported node's close failed" twice.

No skip, timeout, race report, panic or deadlock in any. The test patch was saved outside the
worktree, the parent restored clean and the same patch applied again, bytes and diff identical.

### First green, the two paths

With the fix added, the overlay regenerated: both rows, the teardown subtest and the cancellation row
passed (`-race -v`), none skipped. Before the commit, playback's `-race` run plain (9.6 s) and through
the overlay (16.0 s), engine's (29.2 s), qualification's (3.7 s) and alsapcm's (155.6 s) passed, and
the doc-split check proved the rules move: one block of 2,705 bytes, the runbook's five pins declared
as edits, nothing lost.

Added over 0acee5c9 by `git diff --numstat`: production 39 (13 removed): `session.go` 35 (11),
`reporter.go` 3 (1), `version.go` 1 (1), against a budget of 50; test 199 (16 removed):
`native_integration_test.go` 184 (13) and `export_test.go` 15 (3), helpers included, against 200.
`output.md`'s line 42, the ALSA device string's entry, moved verbatim to its History (99,990 to
97,407 bytes), then the two B1186 clauses on line 96 (97,734 bytes); the long form after its
`closeOutput` sentence, 1,216 bytes; the runbook 15 lines (5 removed). Platforms: Linux amd64 here; the
native Windows and macOS legs are the PR's CI's.

### The two paths' controls and final checks

Each control laid a mutated copy of dfa08d58's file over the tree through a Go overlay beside the
native-integration overlay, so no tracked file changed, and ran the two rows, the teardown subtest and
the cancellation row once under `-race -v`, predicted in writing first; the pristine overlay,
regenerated, then ran them all green, and `git status` was empty after each.

- Path 1 undone (the reporter's and `resumeRefusedLocked`'s `currentCleanedLocked` calls removed):
  the reporter row's two cases red at their last assertion with exactly the parent's messages, the
  teardown subtest red with its first case's two misses; the stale-Resume row and both cancellation
  cases green. As predicted.
- Path 2 undone (the refusal after `closeClaimed` removed): the stale-Resume row red at its last
  assertion with exactly the parent's message, the arm the same one and stopped; every other case
  green. As predicted.
- The mark undone (`cleanedLocked` joining every non-nil cleanup): the reporter row's two cases and
  the teardown subtest red at the release check, the stale-Resume row and the cancellation cases
  green, as predicted; the release held the close error 3 times in the first case and 4 in the
  subtest, against the 2 and 3 predicted (2 in the earlier-fault case, as predicted): the Play's
  Resume collects it too, which the prediction left out.

On dfa08d58, Linux amd64, Go 1.27.3, the standing tags, in one session: the pinned gofmt listed none of
the five Go files; `make vet` passed for linux/arm and for linux/386; `make docs-check` passed;
`scripts/qualification-version` against the merge base passed (60 to 61); the two rows, the subtest and
the cancellation row `-race -v -count=100` through the overlay gave 100 PASS lines for each of their
six cases, none failed or skipped (47.7 s); the playback package `-race -v -p 4 -count=3` through the
overlay gave 1,851 PASS lines, none failed or skipped (46.0 s), both cancellation cases, the three
refused-open Plays, the Stop row, both revoked-successor close rows, the new cases and
`TestNativeIntegrationReleaseCleanup/close` passing three times; playback, alsapcm, engine and
qualification under `-race` passed (10.1 s, 156.2 s, 29.4 s, 3.9 s); the whole module under `-race`
(`go test -race -p 4 -timeout 45m -count=1 ./...`, its TMPDIR on disk), 95 packages ok (2,175.5 s;
cmd/bridge 2,101.1 s); `make fmt vet test build-all` passed, fmt changing nothing, vet clean, 95
packages ok (cmd/bridge 2,113.7 s), the build tags' check and all six targets built (2,168.2 s); the
tree clean after each. Native Windows and macOS runs are the PR's CI's.

### The three decision points left

Over 1bdcc69e (2026-12-06): c031bb0a holds three fixes, their rows, the rule, its long form and the
first form of this section; the commit after it takes the third fix and its row back out (below),
correcting the rule, the long form and this section; a records-only commit adds the controls and the
final checks.

What 1bdcc69e still did, at three points where a paused session's answer missed the cleanup:

- A Play during a claimed close. The producer claims the revoked, unwritten native successor's close
  (`closed`) and waits for its writer's `Done`; the writer, held at its end, has recorded its node's
  failed close. `currentCleanedLocked` passed over a closed output, so neither the reporter nor a
  Resume collected that cleanup: a Play with no fault standing answered nil and resumed, and behind an
  earlier fault it answered that fault's words alone.
- The reporter's sample. The reporter collected the cleanup before its stopped-sink check sampled the
  sink's position, in the same hold of the session's lock: a writer that ended its failed close while
  that sample was taken was forwarded as its end's fault with `releaseErr` nil, and a sample that
  panicked as the reporter's fault (`recoverReporter`, which read no cleanup).
- A Resume's own open left selected. Paused between transports, the Resume opened the successor
  itself, its entry kept. With an earlier fault standing, `unpausedLocked` stopped the pause's arm and
  answered the fault's words, and the open's close joined its failed cleanup only after that answer was
  decided; a release timer whose stop panicked answered that fault's words the same way; a Stop that
  took the release while the open closed was answered with the earlier error, not `errReleased`.

The fix, for the first two: `currentCleanedLocked` reads the current native sink whether or not its
close is claimed, `cleanedLocked`'s mark still joining an output's cleanup once, and the stopped-sink
check still samples no closed sink. The reporter collects right after that check's sample, in the same
hold, before it forwards anything, and `recoverReporter` under the lock before it forwards its fault.
c031bb0a also had the branch that keeps a Resume's open selected ask `resumeRefusedLocked` before
`unpausedLocked` and, where either refused, give the claim back, close the open, take the lock again and
answer what `resumeRefusedLocked` read then (the release first, the cleanup, the fault), else the error
it had; that third fix is left out ("The third fix, left out", below).

### Their rows

The rows reuse the existing rows' helpers. `reported` is split where it stood: `revoked`, its schedule
to the Delete's quiescence and the locked read of the revoked sink, with a `b1186Pos` wrapping that
sink at its open note where one is given; and `reported`, the rest, which takes `claimed`. Its premise
also requires, behind an earlier fault, `releaseErr` nil and the sink's own `CleanupResult` the close's
error before the Play, and it reads the Play with `playMisses`: nil, or an answer without
`engine.ErrReleaseUnconfirmed`, saved as a miss the row names; otherwise `refused`.

- `play_during_a_claimed_close` (`no_standing_fault`, `an_earlier_fault`): `reported` with `claimed`,
  the installation hold let go and the bubble quiescent, the sink read current, claimed closed and
  nothing between, before the Pause.
- `reporter_reads_cleanup_after_its_sample` (`close_fault`, `panic_fault`): `revoked` with the wrapper;
  its gate (`gPos`) armed after the Delete's quiescence; one manual tick; the reporter's sample held at
  the gate inside its step; the node's close let go to the writer's end; the sample read, or panicking;
  the forwarded fault held and `releaseErr` read; the owner's fault the result's or the reporter's.
- `cleanup_counts_each_output_once`: outputs A, B, then A again under the lock; each error once.
- The cancellation row's earlier case holds the earlier fault at its forwarding, and requires
  `releaseErr` to hold both errors at the cancellation's entry, before its Play.
- c031bb0a also had `resume_closes_its_open_after_a_fault`, the stale row made a closure (`stale`)
  whose variants 0 to 2 kept the open selected, with no Delete: an earlier fault held at forwarding (0,
  2) or the release timer's next stop panicking (1, the rig's timers counting stops), the open's close
  parked, failing and let go, and for 2 a Stop between, its release taken and its Release held; and
  `downChecked` took a zero fault for no owner's fault. They left with the third fix.

### Red first, the three points

Predicted in writing before each run, on 1bdcc69e's production code, Linux amd64, Go 1.27.3, the
standing tags, through the regenerated overlay, `-race -v -count=1`. A first form, the rows apart from
the helpers (196 lines), gave the misses below; folded into the helpers for the line budget and
predicted again, the same:

- `no_standing_fault`: "claimed close: Play returned nil; before the Play releaseErr <nil>".
- `an_earlier_fault` (claimed): "claimed close: Play returned earlier fault without cleanup (player:
  play: backend_error: the backend could not resume (player backend: an earlier step panicked; the
  bridge's log has why))".
- `close_fault`: "reporter forwarded the close fault with releaseErr <nil>"; `panic_fault`: "reporter
  forwarded the panic fault with releaseErr <nil>".
- `an_earlier_fault` (the Resume's open): "undropped open: Play returned earlier fault without cleanup
  (... an earlier step panicked ...)"; `a_timer_stop_panic`: "undropped open: Play returned timer-stop
  fault without cleanup (... the pause release timer's stop panicked ...)";
  `a_stop_during_the_close`: "undropped open: backend Resume lost errReleased".
- Passed: `play_after_stale_resume_close`, both `play_after_reported_native_close` cases,
  `teardown_counts_a_reported_cleanup_once`, both cancellation cases and
  `cleanup_counts_each_output_once`.

No skip, timeout, race report, panic or deadlock.

### First green, the three points

With the three fixes, the overlay regenerated: every case above passed (`-race -v`), none skipped.
Before c031bb0a, playback's `-race` run plain (9.6 s) and through the overlay (16.6 s), cmd/bridge's
citation, docblock, keeper and drain guards and api's DSD census passed; alsapcm's was not run there.
c031bb0a added over 1bdcc69e production 18 (7 removed) and test 150 (23 removed), against budgets of 35
and 150. Its controls, each fix undone alone through an overlay, reddened only that fix's row with the
red-first messages, and the three undone gave the seven misses.

### The third fix, left out

The final checks on c031bb0a: every B1186 row `-race -count=100`, playback `-race -count=3` through the
overlay and playback, engine and qualification under `-race` passed; the whole module under `-race`
passed 94 packages and failed `internal/alsapcm` (163.7 s, 2,182.7 s in all) at
`TestPlaybackContinuesTeardownAfterATimerStopPanic/resume-reopened`, `playback_round2_test.go:223`:
"resume-reopened answer player backend: the session's release came first: nothing was opened, fault
{Reason:backend_failed Detail:player backend: the pause release timer's stop panicked; the bridge's log
has why ...}; want the same backend failure". The checks stopped there, before `make fmt vet test
build-all`. By its own `-run`, `-race -count=20`: 18 of 20 failed with that message alone, every other
check of the case passing; with the third fix undone through an overlay, 0 of 20.

The interleaving: the case pauses between transports, lets the pause's release fire and calls the
backend's Resume itself; the Resume opens the successor, which stays selected; `unpausedLocked` stops
the release timer, whose stop panics; `stopReleaseLocked`'s recovery records the fault and wakes the
reporter, which forwards it; the engine stops the session on it and takes the release while the
Resume, unlocked, runs `closeClaimed(next)`; the fresh `resumeRefusedLocked` then reads
`releasedLocked()` first and answers `errReleased`, where the case's check on line 222
(`answer.Error() != f.Detail`) wants the timer-stop fault's detail. That precedence is what the fix's
own Stop variant asked for, so the case and the fix cannot both hold, and making them would change that
case, in a directory the qualification-version gate guards, which this change did not set out to do.
The third fix, its row, the stale row's closure and the rig's stop counter left; the branch is as on
1bdcc69e, a residual the long form states.

Added over 1bdcc69e after that: production 8 (6 removed), `session.go` 3 (3) and `reporter.go` 5 (3),
against 35; test 105 (11 removed) in `native_integration_test.go`, helpers included, against 150. No
file the qualification-version gate guards changed. The rule's clauses on line 96, 98 bytes (97,832
bytes); the long form at the end of its paragraph, 1,547 bytes. Before the commit, the remaining rows
passed `-race -v` through the regenerated overlay, alsapcm's case `-race -count=20` and alsapcm's
package (157.1 s), playback plain (9.6 s) and through the overlay (16.4 s), and cmd/bridge's four
guards.

### The controls and final checks

On 4404674e each control laid a mutated copy of its file over the tree through a Go overlay beside the
native-integration overlay, so no tracked file changed, and ran every B1186 row once under `-race -v`,
predicted in writing first; the pristine overlay, regenerated, then ran all 15 cases green, and
`git status` was empty after each.

- The first fix undone (`currentCleanedLocked` passing over a claimed close again): both
  `play_during_a_claimed_close` cases red with exactly the red-first messages, every other case green,
  the cancellation cases and the accounting subtest among them. As predicted.
- The second fix undone (the reporter's collection back before its sample, none in
  `recoverReporter`): both `reporter_reads_cleanup_after_its_sample` cases red with exactly the
  red-first messages, every other case green. As predicted.
- Both undone (`session.go` and `reporter.go` as on 1bdcc69e under the committed tests): the four
  red-first misses, every other case green. As predicted.

On 4404674e, Linux amd64, Go 1.27.3, the standing tags, in one session: the pinned gofmt listed none of
the three Go files; `make vet` passed for linux/arm and for linux/386; `make docs-check` passed;
`scripts/qualification-version` against the merge base passed, no guarded file changed; every B1186 row
`-race -v -count=100` through the overlay gave 100 PASS lines for each of its 15 cases, none failed or
skipped (78.4 s); the playback package `-race -v -p 4 -count=3` through the overlay gave 1,872 PASS
lines, none failed or skipped (46.8 s), the 15 cases passing three times; playback, engine and
qualification under `-race` passed (10.0 s, 28.9 s, 3.8 s); the whole module under `-race` (`go test
-race -p 4 -timeout 45m -count=1 ./...`, its TMPDIR on disk), 95 packages ok, none failed (2,178.5 s;
alsapcm 165.0 s, cmd/bridge 2,109.9 s); `make fmt vet test build-all` passed, fmt changing nothing, vet
clean, 95 packages ok (cmd/bridge 2,104.0 s), the build tags' check and all six targets built (2,172.9
s); the tree clean after each. Native Windows and macOS runs are the PR's CI's.

### A reporter's panic before a detach, and a selected open's rollback

Over 09a3e0b6 (2026-12-06): one commit holds both fixes, their rows, the rule's clarification, the long
form's correction and this section through the first green; a records-only commit adds the controls
and the final checks. These are this section's own runs, apart from the sections above.

What 09a3e0b6 still did:

- A reporter's panic before a detach. The unwritten native successor's producer held at its activation
  check (`checkDSDActivation`, before it takes the lock), its entry deleted and its node's close failing:
  the reporter's sample of that sink panicked inside its step's hold, and the hold's release let the lock
  go with nothing collected; the producer, let go, met `errReplanned` and detached the sink (`unadopt`,
  `s.cur` nil, its close outstanding); the recovery (`recoverReporter`) then found no current sink and
  forwarded the reporter's fault with `releaseErr` nil, whether the writer had recorded the failed close
  before the panic or recorded it only after the detach, and a Play answered that fault alone.
- A selected open's rollback. Paused between transports, a Resume opened the successor itself and kept
  it selected; beside an earlier fault, or where the release timer's stop panicked, `unpausedLocked`
  stopped the arm (or attempted it) and selected the fault, `closeClaimed` closed the open, whose close
  joined its failed cleanup, and the Resume answered the fault's words alone. With the close's note
  panicking after the cleanup's publication, the panic escaped to `recoverCall`: the Play answered the
  Resume's panic, the selected words lost, and `s.closing` stayed 1.

The fix. `reportStep` registers, after `defer l.release()`, a defer that runs first on an unwind and,
while the hold is taken, collects the cleanup (`currentCleanedLocked`) before the lock goes. `detach`
keeps a native sink it takes from `s.cur` as `s.detached` while its close is outstanding and retires it
once `closeOutput` has returned; `currentCleanedLocked` reads that sink's `CleanupResult` beside the
current one's, so the recovery and a Resume collect it at their existing points, under the output's
`cleaned` mark; no device call, no wait on `Done` under the lock, no scan of the outputs and no seam. In
the selected branch `unpausedLocked` still decides; `closeSelected` closes the open with a recover of
its own (logged, never reaching `recoverCall`), collects the native cleanup once, gives the claim back
once and wakes the reporter; the Resume then answers `&causeError{err, cleanup}` where `releaseResult`
holds a cleanup, the fault's words otherwise, and asks no fresh verdict, so a release taken during the
close leaves the words. `causeError`'s comment names both uses.

### Their rows

- `panic_then_detach_before_recovery` (`cleanup_before_the_panic`, `cleanup_after_the_detach`): the rig
  over native DSD64 with manual ticks, a `b1186Pos` wrapping the successor's sink at its open note
  (panicking), `ParkNextEnding` armed before the successor opens, the producer held at `gAct`; the node's
  close parked and failing, the successor deleted, the close's park, a Pause; at quiescence, under the
  lock, the successor current, drained, unclosed and still claimed, `closing` 0, no fault or cleanup,
  one live one-minute arm (PCM installed last). A new gate holds the manual tick's stop
  (`gTickStop`, deferred where the reporter ends); one tick holds the reporter's sample at `gPos`. First
  ordering: the close let go to the writer's end, the sink's `CleanupResult` the close's error, then the
  sample panics. Second: the sample panics with the close still parked. Then, the reporter held at its
  tick stop, `gAct` let go: at quiescence `s.cur` nil, the sink closed, `closing` 1 (in the second
  ordering only then the close let go and the cleanup checked recorded, `Done` held open in both); the
  tick stop let go, the fault held at forwarding, `releaseErr` read under the lock, a Play while
  forwarding is held (`ReasonBackend`, both identities); the gates let go, the owner's one fault the
  reporter's panic, the release with the close's error once.
- `selected_open_rollback`: `play_after_stale_resume_close` made a closure (`stale`) whose variant 4 is
  that row, the release's forwarding held too; variants 0 to 3 keep the Resume's open selected (no
  Delete), the producer parked, the open's close failing: `an_earlier_fault` and
  `an_earlier_fault_its_close_note_panicking` (the rig's `closePanics`) beside an earlier fault held at
  forwarding, `a_timer_stop_panic` (the rig's timers counting stops, the next one panicking before it
  marks its arm) with forwarding held, and `a_timer_stop_panic_the_release_during_the_close`, the
  close parked, forwarding let through, the engine's release taken and its Release held before the close
  is let go, the backend's own answer (`resumeErr`) read before the Release goes. The answer's words
  (the backend's, under the engine's for a Play) the saved detail exactly, `engine.ErrReleaseUnconfirmed`
  and the close's error matched apart, `closing` 0 at the answer; the pause, its sequence and its one
  arm as they were, the arm stopped on the earlier fault's path and not on the panic's, one stop, the
  stop forgotten; one opener call, no sink call, the open never handed, installed or written
  (`Submitted` 0, no bytes for it); the owner's fault the original one, the release once.

### Red first, these two

Predicted in writing before the run, on 09a3e0b6's production code, Linux amd64, Go 1.27.3, the
standing tags, through the regenerated overlay, `-race -v -count=1`, every B1186 row:

- Both `panic_then_detach_before_recovery` cases: "reporter forwarded the panic fault after detach with
  releaseErr <nil>; panic then detach: the Play answered player: play: backend_error: the backend could
  not resume (player backend: the reporter panicked; the bridge's log has why) (reason
  "backend_error"); want the backend's refusal with both errors", every premise holding.
- `an_earlier_fault`: "selected open: Play returned earlier fault without cleanup (player: play:
  backend_error: the backend could not resume (player backend: an earlier step panicked; the bridge's
  log has why))".
- `an_earlier_fault_its_close_note_panicking`: "selected open: Play lost the selected text (player:
  play: backend_error: the backend could not resume (player backend: the backend's resume panicked; the
  bridge's log has why)); selected open: s.closing 1 at the answer".
- `a_timer_stop_panic`: "selected open: Play returned timer-stop fault without cleanup (player: play:
  backend_error: the backend could not resume (player backend: the pause release timer's stop panicked;
  the bridge's log has why))".
- `a_timer_stop_panic_the_release_during_the_close`: "selected open: backend Resume returned
  timer-stop fault without cleanup (player backend: the pause release timer's stop panicked; the
  bridge's log has why)".
- Passed: every earlier B1186 case, `play_after_stale_resume_close` among them.

No skip, timeout, race report, panic or deadlock.

### First green, these two

With both fixes, the overlay regenerated: all 23 B1186 cases passed (`-race -v`). Before the commit,
alsapcm's `TestPlaybackContinuesTeardownAfterATimerStopPanic/resume-reopened` `-race -count=20` (20
PASS) and alsapcm's package (156.4 s), playback plain (9.6 s) and through the overlay (16.7 s),
cmd/bridge's four guards and api's DSD census passed. Added over 09a3e0b6: production 61 (7 removed),
`session.go` 46 (7), `reporter.go` 9 and `producer.go` 6; test 149 (14 removed) in
`native_integration_test.go`. No file the qualification-version gate guards changed. Line 96 of
`output.md` gains 515 bytes outside its two bold sentences, which are byte for byte 09a3e0b6's (98,347
bytes); the long form's B1186 text is 3,230 bytes in place of 1,547.

### These two's controls and final checks

On cfdb1ae8 each control laid mutated copies of its files over the tree through a Go overlay beside the
native-integration overlay, so no tracked file changed, and ran every B1186 row once under `-race -v`,
predicted in writing first; the pristine overlay, regenerated, then ran all 23 cases green, and `git
status` was empty after each.

- The reporter fix undone (no collection in `reportStep`'s unwind, no `detached` in `detach`,
  `currentCleanedLocked` reading `s.cur` alone): both `panic_then_detach_before_recovery` cases red with
  exactly the red-first misses, every other case green, `selected_open_rollback`, the cancellation cases
  and the accounting subtest among them. As predicted.
- The selected-open rollback fix undone (`closeClaimed` again, the fault's words alone): the four
  `selected_open_rollback` cases red with exactly the red-first misses, every other case green,
  `play_after_stale_resume_close` and both detach orderings among them. As predicted.

On cfdb1ae8, Linux amd64, Go 1.27.3, the standing tags, in one session (333 s): the pinned gofmt listed
none of the four Go files; `make vet` passed, and `go vet` of playback through the overlay;
`make docs-check` passed; `scripts/qualification-version` passed against 68ad2ed5 and against 09a3e0b6,
and `git diff 09a3e0b6 HEAD` of `internal/player/qualification/version.go` and
`ops/b470-native-qualification.md` was empty (the version stays 61); `TestQualificationRunbookVersion`
passed its five pins (header, current, schema, invalidation, rerun); every B1186 row `-race -v
-count=100` through the overlay gave 100 PASS lines for each of its 23 cases, none failed or skipped
(121.8 s); the playback package `-race -v -p 4 -count=3` through the overlay gave 1,896 PASS lines,
none failed or skipped (48.0 s), the new cases passing three times; playback and alsapcm under `-race`
passed (9.7 s, 156.3 s), and alsapcm's `TestPlaybackContinuesTeardownAfterATimerStopPanic/resume-reopened`
`-race -count=20` gave 20 PASS lines; the tree clean after each. `make fmt vet test build-all` and the
native Windows and macOS runs are not part of these checks.

### Round 5 (merge)

bbf09700 merges main at d5356d22, B1228's 62b334c4 included: `qualificationVersion` 65 in main's
`version.go` (main skips the branch's 61, took 62 to 64); the runbook's five pins at 65, B1186's
paragraph after main's; line 96 of `output.md` the branch's with main's three replacements (3,139 bytes;
the file 98,409). G, R0 and each fix undone matched on abc7568a and the merge, G passing main's rows
too. Against the earlier records, on both the split `closeOutput` fails `/an_earlier_fault_stands`
alone; removing both collections, or undoing the sample's order, spares the panicking sample case, the
latter also failing `cleanup_after_the_detach`; removing the stale refusal fails at its row's arm check.

Each B1186 Pause finds the producer out of its alignment call (`producer.go:652-656`): in
`closeOutput(old)` (`:487`), at `transportDrained` or `waiting` (`:485`, `:517`), or past
`currentLocked` (`:625-627`). No B1186 writer of `s.fault` or `s.releaseErr` runs in it: `s.cur`,
`s.detached`, `s.between` are nil (`:493-495`, `:717-727`, `:547`), the teardown after the producer
(`session.go:1983`). A sink failing its close inside the call is neither, so a Play gets no cleanup
(`session.go:1609-1621`, `:1752-1759`): after A's Pause (`sink_dsd_writer.go:465-484`) on both parents,
before it, B's `HoldAgain` stamping the sink (`sink_dsd.go:1171-1178`) on main and the merge alone:
carried, not fixed. Installed, its close at B's due (past A's) goes with the reporter's fault
(`reporter.go:186`) and a Resume's refusal (`session.go:1613`): 15d7577b pins it,
`close_failed_at_a_later_pauses_due` (38 lines), with both collections gone red at the Play's error
chain alone. Locks: session, then sink, whose callbacks (`sink_dsd_writer.go:211`, `:244`) hold neither.

On 15d7577b, Linux amd64, Go 1.27.3: the test `-count=20`, its 82 subtests 20 PASS each (B1186's 18
cases, 7 parents); B1228's three by name at 1 and 20; resume-reopened 20 PASS; the version check (64 to
65); the qualification tests (five pins); CI's two overlay suites with their named tests; the player
packages, alsapcm `-race -count=3`, playback through the overlay (1,905 PASS, no fail or skip);
docs-check; `make fmt vet test build-all` (fmt changed nothing, 96 packages ok, six targets); vet for
linux/arm, linux/386, windows/amd64, darwin/arm64; gofmt and `git diff --check` clean. Windows and macOS
are CI's.
