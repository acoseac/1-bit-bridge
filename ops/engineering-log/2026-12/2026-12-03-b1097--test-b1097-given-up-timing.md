## 2026-12-03 — B1097: the checks of a verification given up time the give-up from its grace in internal/backup

Branch `test/b1097-given-up-timing`, from main ba960ee7. Commit 22fadd1a changes four test files
of `internal/backup`; the commit after it holds this record. No production code changes, so
every production line cited here is the same at ba960ee7 and on the branch.

### The hazard

B1092 (`ops/engineering-log/2026-12/2026-12-01-b1092--fix-b1092-given-up-bound.md`) moved
`givenUpCheckOf` off a bound timed from before its call was launched, after a Windows run
answered 3.63 s into a 3.3 s bound. Five more checks of a verification given up still timed
from before the launch, or from a moment before the lock, and left steps under the lock to
their own bounds; one timed its answer from the launch against 2.3 s; and one case ran
`givenUpCheckOf` before the step that skips it.

### What each check timed before

At ba960ee7, its line numbers:

- `TestAVetoThatStoodBeforeAVerificationStaysOverTheVERIFIEDItCarries`, its retry given up
  (`verify_hold_test.go` 487-492): from `start`, taken before `callers.start` launched
  `VerifySnapshot`, to the answer where the test's goroutine received it
  (`awaitParkedAndGivenUp`, which with no gate times the answer, `verify_stuck_test.go` 260 and
  268-271), against `givenUpDeadline+backup.StopWriteBound/2+2*time.Second`, 3.3 s. Inside it:
  the slot and the lock, which no term of the bound covers; the read of the record before the
  check and the veto a recheck of a VERIFIED puts in place before it (`finish.go` 527 and
  549-570), neither held, each given up past `early`, the deadline and half of
  `StopWriteBound` from the lock (461), 1.3 s here, which leaves no check to give up; the
  deadline; the grace (793); the write of INCOMPLETE (626) and the read-back (480), each with
  its own second (`laterBound`, `hold.go` 539); and the handoffs.
- `TestARecheckGivenUpLeavesTheVetoItMade` (587-592): the same, against the same 3.3 s.
- `TestAGivenUpVerificationReadsItsRecordBack`, its three cases (850-860): from `start` before
  the launch to the worker's arrival at its write of INCOMPLETE, held at its gate and timed as
  the worker recorded it (`StepGate.EnteredAt`), against 3.3 s; the write and the read-back
  held (840), the read before the check left to its bound.
- `TestAnAbandonedCheckKeepsItsHoldsUntilItsCheckerEnds` (`verify_stuck_test.go` 481-483): as
  the last, its gates at 474.
- `TestAVerificationWaitingItsTurnHearsOfACheckGivenUp` (744-746): from the let-go of the lock
  the test held as another process to the first verification's answer where the test's
  goroutine received it (`requireReturnedWithin`, `verify_bound_test.go` 24-37), against 3.3 s:
  the lock wait's next try (every 50 ms, `verify_lock.go` 54), the lock, the read before the
  check, the deadline, the grace, the two later steps, none held, and the handoffs.
- `TestAVerificationPastItsDeadlineReturnsWithItsCallerStillWaiting`, its worker answer
  (`verify_bound_test.go` 150-156): from `start` before the launch to the receipt on the test's
  goroutine, against `deadline+backup.StopWriteBound/2+time.Second`, 2.3 s, then a bare
  `<-entered` (156), which a verification that answered with no check parked (its read before
  the check failed, or given up) leaves waiting until the package's timeout.
- `TestEveryAdmissionRefusalNamesTheSnapshotAsItWasGiven`, the hold given up by the folder the
  snapshot resolves into (`restore_words_test.go` 268-274): `givenUpCheckOf` (272) ran before
  `throughALinkedFolder` (273), so where no link can be made a check was given up before the
  case skipped.

The two rechecks skip where no directory can be synced (`requireDirectorySync`,
`verify_hold_test.go` 118-126), that is on Windows, so their exposure there is inferred from
B1092's failure on that runner, not seen; the other four run on every platform.

### What each check times now

At 22fadd1a:

- The five checks of a verification given up take `givenUpCheckOf`'s arrangement.
  `graceBegunOf` records, on the worker, when the check entered its grace, and keeps the
  timer. Every step under the lock but the check is held at its gate (`SetStepGateForTest`):
  the read of the record before the check, the write of INCOMPLETE and the read-back, and for
  the two rechecks the veto put in place before the check (`stepOfVeto`,
  `verify_hold_test.go` 931), which a recheck of a VERIFIED enters wherever a directory can be
  synced (`finish.go` 549-554). `graceEntry.await` waits for the grace's entry, failing at once
  on an answer with none, and hands it to `awaitParkedAndGivenUpAt` as its start: the bound is
  the grace and the two later steps' bounds, three halves of `StopWriteBound`, timed to the
  worker's arrival at the held write. Each check then requires every gate held
  (`requireGatesHeld`), and the two rechecks the check's mark too (`StuckCheckHere`, step "its
  check"), before the check is let go: `verify_hold_test.go` 492-509 and 598-621,
  `TestAGivenUpVerificationReadsItsRecordBack` 870-894, `verify_stuck_test.go` 477-490 and
  728-761. The answers travel as `backup.Result` (`Verify`, `VerifyErr`), so `graceEntry.await`
  and `finishAnswer` read them as they stand; no helper was added. Each test's release of its
  callers fires the gates before the callers are joined.
  `TestARecheckGivenUpLeavesTheVetoItMade` puts its gates back (641: its restore fires every
  gate, and runs again harmlessly at the test's end) once the recheck given up has been let go
  and its holds drained, before the verification that must finish, which keeps every step's
  own bound.
- The worker answer is timed from the lock, the moment its deadline counts from, to its
  caller's return. `SetTryLockBackupsForTest` wraps the try in `lockBackupsWith`
  (`verify_lock.go` 186), and the time of its first nil answer on the snapshot's folder is kept
  (`verify_bound_test.go` 145-154); `verifyHeld` records the lock (`hold.held`, `hold.go` 138,
  called at `finish.go` 455) right after that try returns, with no I/O between, and counts the
  deadline from it (460). The return is timed on the caller's goroutine as `VerifySnapshot`
  returns (167). The bound (177) is what the verification budgets from the lock: the deadline,
  the grace and the two later steps' bounds, 3.3 s. Neither later step is held, so their own
  bounds are what keep the answer within it, and a late handoff still counts against it; the
  outer watchdog (`finish.go` 344) is a caller's bound where the lock is contended, which this
  case does not assert. The wait for the park is bounded (`awaitEntered`, 180).
- The linked folder is made before the check is given up (`restore_words_test.go` 274-275),
  its assertions as they were.

Net +70 lines over the four test files (126 added, 56 removed).

### Controls

Predicted in writing before any ran. Each is an overlay of test files (`go test -overlay`),
never the tree: "old" is the file at ba960ee7 and "new" the file at 22fadd1a, each with the same
injected change; non-race, the release tags, the case alone. Every one as predicted, `git
status` clean after the batch:

- a step before the grace delayed, a 3.5 s sleep once in the open of the snapshot folder's lock
  file (`SetOpenBackupsLockForTest`), installed just before the call: old red, the two rechecks
  "answered 4.80…s after it began; its bound is 3.3s", `TestAGivenUpVerificationReadsItsRecordBack`'s
  three cases and `TestAnAbandonedCheckKeepsItsHoldsUntilItsCheckerEnds` "came to the step held
  at its gate 4.80…s after it began; its bound is 3.3s", the worker answer "returned 4.83…s
  after its stop; its bound is 2.3s"; new green, all six. In
  `TestAVerificationWaitingItsTurnHearsOfACheckGivenUp` the open comes before the old clock
  starts, so the same 3.5 s went into the first try of the lock after its let-go
  (`SetTryLockBackupsForTest`, armed just before the let-go): old red, "returned 4.88…s after
  its stop; its bound is 3.3s"; new green;
- the arrival delayed past its budget, a 3.5 s stall once after the check's give-up and before
  its write of INCOMPLETE (`SetAfterCheckForTest`): new red in all five checks of a give-up,
  "came to the step held at its gate 4.50…s after it began; its bound is 3s", and in the worker
  answer, "returned 4.83…s after it took its lock; its bound is 3.3s";
- the linked folder's order, the link forced to fail in `throughALinkedFolder` (made under a
  folder that is not there: `os.Symlink` answers no such file or directory) and a fatal sentinel
  as `givenUpCheckOf`'s first statement after `t.Helper`: old red by the sentinel, at the case's
  call of `givenUpCheckOf` (272); new skipped, "no symbolic link can be made here: symlink …
  no such file or directory", the sentinel never reached;
- the return timed where it happens, the test's goroutine asleep 4 s before its receive: green;
  with the return timed at the receipt instead, red, "returned 4.00…s after it took its lock;
  its bound is 3.3s";
- the veto's gate, the veto's sync stalled 3.5 s once (`SetSyncVetoForTest`): both rechecks
  green; with the veto dropped from their gates, both red at once in `graceEntry.await`,
  "premise: the verification answered … putting its veto in place did not end within its bound
  (context deadline exceeded), its record INCOMPLETE [unsynced], before its check entered its
  grace: no check was left to give up";
- the read before the check's gate, the removal of a stale marker that read begins with stalled
  3.5 s once (`SetRemoveStaleMarkerForTest`), `TestAGivenUpVerificationReadsItsRecordBack`'s
  case over a PENDING: green; with that read dropped from its gates, red at once, "… its read of
  the snapshot's record did not end within its bound (context deadline exceeded), its record
  [], before its check entered its grace".

### Runs

On 22fadd1a, on Linux as a non-root user, from one race binary built with the release tags,
inside the build slot, the host otherwise quiet (a load average of 0.2 before): the seven
touched tests at `-count=50` in four lanes, each test alone, 350 runs, every one passed, none
skipped, no race reported: `TestAVetoThatStoodBeforeAVerificationStaysOverTheVERIFIEDItCarries`
(250 cases, 871 s), `TestAVerificationPastItsDeadlineReturnsWithItsCallerStillWaiting` (100
cases, 500 s), `TestAVerificationWaitingItsTurnHearsOfACheckGivenUp` (186 s),
`TestEveryAdmissionRefusalNamesTheSnapshotAsItWasGiven` (550 cases, 1,281 s),
`TestARecheckGivenUpLeavesTheVetoItMade` (220 s), `TestAGivenUpVerificationReadsItsRecordBack`
(150 cases, 382 s) and `TestAnAbandonedCheckKeepsItsHoldsUntilItsCheckerEnds` (359 s), 1,519 s
in all. Before them, `cmd/bridge`'s four source guards passed over the changed files, and so did
`go vet` of the package for windows. Native Windows runs are CI's. The gate on this record's own
commit is in the branch's report: a record cannot hold the runs made on its own commit.

### Left as it is

- `TestBridgeBackupVerifySaysWhatAGivenUpVerificationsRecordReads`, in `cmd/bridge` and so
  outside this change, holds the write of INCOMPLETE and the read-back at their gates and
  waits for its answer under a minute, timing nothing from its launch, but leaves the read of
  the record before the check to its bound, 1.3 s from the lock at `parkChecks`' 300 ms
  deadline, which a slow host can give up before any check parks. A follow-up: hold that read
  at its gate there too. `TestTheTickerSaysWhatAGivenUpVerificationsRecordReads`, in the same
  file, holds none of the three steps.
- `awaitParkedAndGivenUp`, the wait with no gate, has no caller left, nor has
  `verifyAnswer.read`; the line of `.claude/rules/build-ci-tests.md` on a check given up past a
  short deadline names the former, so both stay.
- The long form of that file's line on a case that holds the steps after the give-up
  (`ops/History-rules-build-ci-tests.md`) says the read before the check is left to its bound
  in `TestAGivenUpVerificationReadsItsRecordBack` and
  `TestAnAbandonedCheckKeepsItsHoldsUntilItsCheckerEnds`; since 22fadd1a both hold it at its
  gate, timed from the grace's entry, where a held read no longer comes inside the bound.
- What stays: the three seconds count on the worker resuming within two seconds of the grace's
  timer, as B1092's do. The worker answer's 3.3 s counts on the read before the check ending
  within the deadline (a read past it moves the grace later by as much, which the verification
  allows up to `early`, half of `StopWriteBound` more), and on the scheduling after each timer
  where both later steps run to their bounds; on this host the read and both steps take
  milliseconds.
