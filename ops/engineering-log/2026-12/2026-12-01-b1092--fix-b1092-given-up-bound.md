## 2026-12-01 — B1092: the restore fixture times its check's give-up from the grace in internal/backup

Branch `fix/b1092-given-up-bound`, from main 12b38fb5. Commit 83f68b4f changes one test file of
`internal/backup` (`restore_source_test.go`); the commit after it holds this record and the
rule. No production code changes, so every production line cited here is the same at 12b38fb5
and on the branch.

### The sighting

An unrelated PR's CI, its `test (windows-latest)` leg, which runs without `-race`, 2026-12-01:
`TestEveryAdmissionRefusalNamesTheSnapshotAsItWasGiven/a_hold_given_up_in_this_process,_by_the_folder_the_snapshot_resolves_into`
failed at `restore_words_test.go:272`, "the verification whose check was given up answered
3.6281228s after it began; its bound is 3.3s". The package took 570 s on that runner.

### What the bound was made of

At 12b38fb5 `givenUpCheckOf` (`restore_source_test.go` 201-214) took `start` (208) before
`callers.start` launched `FinishCapture` (209) and timed the answer where the test's goroutine
received it, `awaitParkedAndGivenUp`'s path with no gate (`verify_stuck_test.go` 260 and
268-271), against `deadline+backup.StopWriteBound/2+2*time.Second` (210): the test's 300 ms
deadline (203), the check's grace, half of `StopWriteBound` (`finish.go` 19 and 793), and a bare
two seconds. Production constants plus a slack that is a guess, and the stopwatch started
before the phase those constants bound. What the worker does in that interval:

- before the lock, which none of the bound's terms bounds: the caller's goroutine starting,
  this process's slot (`takeSlot`, `verify_lock.go` 280), the snapshot's resolution
  (`resolveSnapshotIn`, `verify_paths.go` 40) and the lock file's open and try
  (`lockBackupsWith`, `verify_lock.go` 113, its wait `AutoLockWait`, 65, thirty minutes);
- the deadline, counted from the lock (`hold.held`, `hold.go` 138; `verifyHeld`, `finish.go`
  455-460), the record's read before the check inside it (527-531);
- the grace, a timer armed once `runCheck` sees the deadline (`finish.go` 791-793), which
  gives the check up as it fires (806-807);
- the write of INCOMPLETE (`finish.go` 625-630) and the read-back (480-503), each a step with
  half of `StopWriteBound` from its own start (`laterBound`, `hold.go` 539-545; `runStep`, 487
  and 526-528);
- the handoffs: the worker's answer (`finish.go` 341), `verifyAndThen`'s return (349-350), the
  caller's send, the test goroutine's receive.

The two seconds are exactly the two later steps' bounds, so the bound left nothing for the time
before the lock, the timers' firing, the handoffs, or later steps whose I/O runs near its
second, as the write of INCOMPLETE did on that leg once before (B945's record).

### Not a production finding

No step on the return path waits on I/O or a lock without a bound once a timer fires.
`runCheck` returns at the grace's expiry and leaves the check's goroutine to the hold
(`finish.go` 574). The give-up marks with no filesystem asked (`giveUpAs`, `hold.go` 221-247;
`markStuckAfter`, `stuck.go` 189-210, the marker written on a goroutine of its own, 207). The
verdict's write is refused at its admission (`publishOf`, `hold.go` 462-466). The later steps
are given up at their bounds (`expire`, 495-507). The worker answers before it lets go of
anything (`finish.go` 329-341), and `finish` adds a select that does not wait (948-956). The
sighting measured only the launch to the answer, so it cannot say how much of its 3.63 s went
to the I/O before the lock, to the later steps' I/O or to the scheduling after each timer, which
on a starved Windows runner can reach hundreds of milliseconds: each is a possible contributor.
The stalls under Controls are a control's result, not a measurement of that runner: the later
steps' I/O alone, each step within its bound, takes the old bound past 3.3 s.

### The fix

`givenUpCheckOf` (`restore_source_test.go` 196-242 at 83f68b4f) keeps the check parked
(`parkCheck`) and its grace the timer: `graceBegunOf` (259) installs `SetCheckGraceForTest`
with a function that records, on the worker, when the check entered its grace, just after the
timer is armed, and answers nil, which keeps the timer. It holds the write of INCOMPLETE and the
read-back at their gates (`SetStepGateForTest`, 223), so neither is given up by its second and
each ends when it answers, and its callers' release fires them before the callers are joined.
It waits for the grace's entry or the answer (`graceEntry.await`, 280), failing at once on an
answer with no grace entered, then hands the shared `awaitParkedAndGivenUpAt` that entry as its
start (234): the park and the answer in either order under its watchdog, the arrival at the held
write timed where the worker recorded it (`StepGate.EnteredAt`), an answer before that arrival a
failure at once. The bound (233) is what the verification budgets from the grace's entry: the
grace and the two held steps' bounds, three halves of `StopWriteBound`, three seconds. The
arrival follows the grace and a give-up that asks no filesystem, so the two held steps' bounds
are the slack, taken from the steps the test holds rather than from the host's speed. As it
returns the fixture requires the gates held (`requireGatesHeld`) and the check's mark still
holding the backups folder (`StuckCheckHere`, 239: the snapshot's name, step "its check").

The shared helpers are unchanged: `TestAGivenUpVerificationReadsItsRecordBack` and
`TestAnAbandonedCheckKeepsItsHoldsUntilItsCheckerEnds` time the worker's arrival from the
launch, the slot, the lock, the record's read and the deadline included, on purpose.

### Controls

Predicted in writing before any ran. Each is an overlay of a test file (`go test -overlay`),
never the tree, each hook joined onto one existing line; non-race, the release tags, the four
callers (`TestARestoreRefusesASnapshotAGivenUpCheckHolds`,
`TestARestoreRefusedByTheSpellingItIsGivenResolvesNothing` and the two holds given up in this
process of `TestEveryAdmissionRefusalNamesTheSnapshotAsItWasGiven`). Every one as predicted,
`git status` clean after each:

- the answer, buffered 1.32 s after the launch, looked at by the test's goroutine only 4 s
  after it: at 12b38fb5 all four red, each alone at its caller's line (228, 261, 265, 272),
  "answered 4.00…s after it began; its bound is 3.3s"; at 83f68b4f all four green;
- the write of INCOMPLETE's staging and the read-back each stalled 1.5 s
  (`SetVerdictWriteFailuresForTest`'s stage, `SetReadBackFailureForTest`), an injected delay
  of their I/O: at 12b38fb5 all four red, "answered 3.302…s" to "3.303…s after it began; its bound is
  3.3s", each step given up at its second and every production bound kept; at 83f68b4f all four
  green, the steps held at their gates;
- the check released as its grace begins, before the give-up: at 83f68b4f all four red at once,
  "the verification answered context deadline exceeded, its record INCOMPLETE [deadline],
  before it came to the step held at its gate: the case held nothing";
- the check released and the holds drained before the fixture's last look: all four red at
  once, "premise: the backups folder's mark is {Snapshot: Step: Since:0001-01-01 00:00:00 +0000
  UTC Restore:false} (held false), want its check given up still holding it";
- the grace held 4 s in the timer's place: all four red, "came to the step held at its gate
  4.00…s after it began; its bound is 3s", so the bound still times the give-up;
- the check parked 2.5 s late, after the verification answered: all four green, the two orders
  accepted.

### Runs

On 83f68b4f, from race binaries built once with the release tags, inside the build slot:

- quiet, each caller in a lane of its own at `-count=50`: 50 of 50 passed in each, none skipped
  (176-182 s a lane);
- beside 16 busy loops on 16 CPUs (a 1-min load average of 19.6 median, 22.4 at most), each
  lane at GOMAXPROCS 2: the same four lanes, 50 of 50 passed in each, none skipped (348-380 s);
  a lane of the four callers x25 that logged the interval timed measured the arrival 1.000 s to
  1.004 s after the grace's entry, against three, and the launch to the answer 1.315-1.334 s;
  and a lane of 12b38fb5's fixture x25 beside them passed all 100 runs: on this host the later
  steps' I/O takes milliseconds, so CPU load alone does not reach that bound, and the stalls
  above inject that I/O, a control's result rather than a measurement of the runner's.

Native Windows runs are CI's: the failing leg runs without `-race`. `go vet` of the package for
linux, windows and darwin with the release tags is clean. The gate on this record's own commit
is in the branch's report: a record cannot hold the runs made on its own commit.

### Left as it is

- `TestAVetoThatStoodBeforeAVerificationStaysOverTheVERIFIEDItCarries/a_retry_given_up` and
  `TestARecheckGivenUpLeavesTheVetoItMade` still time the answer from the launch where the
  test's goroutine receives it, against the same 3.3 s: the veto step before the check, the
  write's reads and the read-back are inside it. Backlog B1097 holds them, with a third check
  named below.
- `TestEveryAdmissionRefusalNamesTheSnapshotAsItWasGiven`'s case by the folder the snapshot
  resolves into makes its link after the fixture (`restore_words_test.go` 273), so where no
  link can be made it runs the fixture before it skips.

### Rules

`.claude/rules/build-ci-tests.md` gains a line after B945's: a fixture that gives a check up as
its premise times the give-up from the check's entry into its grace, to the arrival at the write
it holds, and requires the check's mark as it returns.

### The record's read before the check, held at its gate

Commit 6c80752a changes `restore_source_test.go` and `verify_hold_test.go`; the commit after it
holds this section, the corrections above (the sighting's causes given as possible
contributors, the stalls as control results, backlog B1097) and the rule's edit.

At 83f68b4f the fixture held the write of INCOMPLETE and the read-back at their gates and left
the read of the snapshot's record before the check (`stepReadRecord`, `finish.go` 527-531) to
its bound, `early`: the deadline and half of `StopWriteBound` from the lock (461), 1.3 s here.
A read stalled past it is given up (532-534): the worker answers `ErrCheckGivenUp` naming that
step and runs no check, so no check parks, no grace begins, and every caller fails in
`graceEntry.await`. The fixture now holds that read at its gate as well (`stepOfReadRecord`,
`restore_source_test.go` 249, registered at 225) and requires all three gates held (240), so a
step named in other words than the package's fails at once rather than passing on a fast read.
The interval timed is unchanged: the check's entry into its grace to the worker's arrival at the
held write. `requireGatesHeld` said a step no gate held "kept its bound of a second", which the
read before the check does not have; it now says the step kept its own bound
(`verify_hold_test.go` 915).

Controls, predicted in writing before any ran, each an overlay of `restore_source_test.go` at
6c80752a, the four callers, non-race, the release tags, `git status` clean after each. The stall
waits 3.5 s once, in the read before the check alone: at that step's first call, the removal of
a marker left beside the lock (`SetRemoveStaleMarkerForTest`), which no other step of this
verification makes. Every one as predicted:

- the stall, the read not held (the fixture as at 06e88b82): all four red at once in
  `graceEntry.await`, at the caller's line (320, 353, 265, 272): "premise: the verification
  answered a step of the verification did not end and was given up, and holds the snapshots
  until it does: its read of the snapshot's record did not end within its bound (context
  deadline exceeded), its record  [], before its check entered its grace: no check was left to
  give up";
- the stall, the read held (6c80752a as committed): all four green, 4.90-5.01 s each;
- the stall and the gate, the give-up timed from the launch again: all four red, "came to the
  step held at its gate 4.503…s" to "4.504…s after it began; its bound is 3s", so the start at
  the grace's entry is load-bearing apart from the gate;
- the step's words misspelled, no stall: all four red, "no gate held its read of the snapshots
  record: it kept its own bound".

Runs on 6c80752a, from race binaries built once with the release tags, inside the build slot:
quiet, each caller in a lane of its own at `-count=50`, 50 of 50 passed in each, none skipped
(174-182 s a lane); beside 16 busy loops on 16 CPUs (a 1-min load average of 18.1 median, 21.1
at most), each lane at GOMAXPROCS 2, 50 of 50 passed in each, none skipped (345-362 s), and a
lane of the four callers x25 that logged the interval measured the arrival 1.000 s to 1.002 s
after the grace's entry, against three.

The follow-up is backlog B1097: the two checks under "Left as it is", and
`TestAVerificationPastItsDeadlineReturnsWithItsCallerStillWaiting/worker_answer`
(`verify_bound_test.go` 150-155), which times its answer from before the launch, where the
test's goroutine receives it (`requireReturnedWithin`), against the deadline, the grace and one
second, 2.3 s, with the time before the lock, the write of INCOMPLETE and the read-back inside
it.

What stays: the three seconds count on the worker resuming within two seconds of the grace's
timer, so a host that kept it off the CPU longer would still fail the bound. The rule's line now
names the read before the check among the steps held and requires every gate held.
