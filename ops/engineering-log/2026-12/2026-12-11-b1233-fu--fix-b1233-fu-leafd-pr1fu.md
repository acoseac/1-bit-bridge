## 2026-12-11 — B1233-FU: a parked panic's identity, a setup panic's publication and PR 1's test gaps

### A (B1332): a fault keeps the typed error it was built from
While an adopted native sink b's paused writer had panicked and its close was still in flight, a Play waiting on b's decision was refused by the session's fault, and `resumeRefusedLocked` answered `errors.New(s.fault.Detail)`: the panic's words, never its `*alsapcm.Error`. Whichever site comes first selects that fault: `openFailed`, from the decision's answer (`out.native.Result()`, which reads the writer's error while the close is parked), or the reporter, from its sample's `p.Err`. Looking the panic up later on the current sink could attach it to an earlier, unrelated fault. Now each site that builds the fault from a typed error selects it through `causedLocked`, under the same lock: the reporter's xrun and ended sink, `openFailed`, the producer's clean opener panic and `closeOutput`'s native result. It records that error for the fault it built (`faultErr`, `faultFor`). `faultErrLocked` answers the fault's words with that error beside them in their chain (`causeError`) only while `faultFor` is the fault, so a fault selected later by a site that records nothing (`finish`'s decode failure, a revocation, `faulted`) never answers an earlier fault's cause. The three places that answered `errors.New(s.fault.Detail)` answer through it: `resumeRefusedLocked`, and `unpausedLocked` and `pausedLocked`, the same words-only answer beside it in `session.go`; the words are unchanged everywhere. `engine.ErrReleaseUnconfirmed` is still absent from that answer while the close is in flight, as the player history records.

### B (B1332): a setup panic's cleanup and fault in one hold
`loopNative`'s recovery published a reopen's failed close (`cleanupErr`, with `ErrReleaseUnconfirmed`) under the sink's lock, then logged the panic, then called `setNativeError`, so a reader between the two saw an unconfirmed cleanup and no panic. The fault first would be no fix: `setNativeError` begins the release and notifies, so a Resume would see the panic while `CleanupResult` still lacked a close failure the writer knew of. Now the writer logs first, outside the lock, then records the failed close and the panic in one hold, beginning the release and notifying in it.

### Reds (c35939fb: the tests over the base's production code)
- A: `TestNativeIntegrationPreparedDSDActivationAcrossPublication/a_parked_panics_identity_selected_at_the_decision` and `.../a_parked_panics_identity_selected_by_the_reporter`, each in a bubble: b's decision held at its deciding step, a Play waiting on it, b's paused writer panicking at its clock read with its close parked (`ParkNextClose`); the second sends the reporter a tick first, so the reporter selects the fault. Red 20 of 20 under `-race` at the identity check (`errors.As` finds no `*alsapcm.Error`), the earlier checks holding: the site each leaf names selected the fault, and the backend's answer is that fault's detail. Green 20 of 20 under `-race` at 15bd7f74.
- B: `TestANativeSinksCleanupThatPanicsStaysInThePlayer`'s case "a reopen's setup, its close failing", its writer held at its panic's log line (`nativeLog.hold`): red 10 of 10 under `-race`, the cleanup `native release unconfirmed` and `the node's close failed` visible and the outcome `<nil>`, every later check of the case holding. The whole test green 20 of 20 under `-race` at 15bd7f74.

### C to F (B1333; 136e3ff6, green over the base's production code and at the fix, 20 of 20 under -race)
- C: `a_writer_panic_and_a_close_panic_before_the_decision`. The writer and its close both panic, so both match `ErrPanicked`: the Play's answer must hold each one's own `*alsapcm.Error` (`errors.Is` with each pointer) and each operation's words once. C injected an ordinary close failure and C2 a close panic alone, so neither told `cleanedLocked`'s pointer from the sentinel.
- D: `a_play_while_the_decision_is_held` wants an activation of b, and b's deciding step before the first. The delete and the re-plan keep `decidedFirst` as a check that a discarded b never activates.
- E: `TestEveryNativeStreamLiteralSetsItsStep`, untagged, parses the package's non-test files and fails on a `nativeStream` literal that is empty, positional or keyed without `step`, since `activate` and `resume` call it unguarded, and on a package with none.
- F: the release leaf and the judgment-wait leaf each read b's bytes once after the waiting record, which the Resume writes before its sink call, so with the Resume's wait removed that read raced the prefill. `a_release_while_a_play_waits_on_the_decision` now runs in a synctest bubble and, once the Play is seen waiting, wants b with no step and no byte while the bubble is quiescent. The judgment-wait leaf is unchanged.

### Controls (overlays of the committed files but K-E1's file; predicted in writing before the first run; the tree clean after each)
- K-A1 (at 15bd7f74), `resumeRefusedLocked`'s answer back to `errors.New(s.fault.Detail)`: both A leaves red at the identity check.
- K-A2, `openFailed`'s cause dropped: `..._selected_at_the_decision` alone red. K-A3, the reporter's ended-sink cause dropped: `..._selected_by_the_reporter` alone red.
- K-B1, `sink_dsd_writer.go` as at b8c3b7b8: B's case red at the held log line alone.
- K-C1 (at 136e3ff6), `cleanedLocked` comparing the cleanup with the sentinel `alsapcm.ErrPanicked` in place of the panic's pointer: the new C leaf red at its call of `ended`, C and C2 green.
- K-D1, `native.go`'s deciding step moved from before the decision's hold to the playing branch's activation, the leaf run alone: red at the ordering check (deciding at -1, the activation at 23) in 0.06 s, no watchdog.
- K-E1, a temporary `zz_b1233fu_e_control.go` holding `package playback` and `var _ = nativeStream{}`: the package built and the test was red naming `zz_b1233fu_e_control.go:3:9`; the file was deleted.
- K-F1, the Resume's wait removed and its waiting step kept (47bb545e's control of it): the release leaf red 5 of 5 at the quiescent check (b's steps `[resume]`, 141120 bytes). The judgment-wait leaf, unchanged, red 1 of 5 and green 4 of 5 under it: its one read races, as before.

### Version
qualificationVersion 71: `sink_dsd_writer.go` and `sink_dsd_panic_test.go` are under the guard. The runbook's five pins move; a version 71 entry follows version 70's, which is unchanged.

### The merge's gates, attributed
The merge's record, `ops/engineering-log/2026-12/2026-12-10-b1233-pr1-round-4--fix-b1233-pr1-decision-before-play.md`, gives its gates as run on the merge commit ("On `a5b93309`, all pass", its line 18). `git show --stat 5642f0b0` shows the merged head adding that record alone, 18 lines, so its citation guard, `make docs-check` and `git diff --check` ran on a tree without it. This PR's runs of `TestEveryCitedTestNameExists`, `make docs-check` and `git diff --check` cover a tree that holds it.

### Left open
- B's case cannot tell the panic published first, its cleanup after, from one hold: the log line comes before both either way. One hold is the fix by construction.
- No test reaches `unpausedLocked`'s or `pausedLocked`'s answer with a recorded cause: they take the same `faultErrLocked`.
- Faults whose words come from `releaseErr` (answered first), a revocation's reason, `faulted`, a decode failure or the converter's join window (`convert.go`) carry no typed cause.
- B1233 PR 2's items stand as the player history lists them.

### Gates
Run on this branch's final head, which holds this entry: `internal/player/playback` with the native-integration overlay at `-count=20` and `-race -count=20` under `-json`, each new or changed leaf counted by name; `internal/alsapcm` at `-count=20` and `-race -count=20`; the qualification check against the merge base; `TestEveryCitedTestNameExists`; `make docs-check`; the pinned gofmt; `git diff --check`. Their results are the PR's.
