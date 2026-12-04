## 2026-12-03 — B1001: the ticker's given-up verification holds its steps at their gates

Branch `fix/b1001-ticker-step-gates`, from main 4e936338 (#1607, which touches no backup
code), one commit past 90ab0548. Commit 280f2672 changes one test file of `cmd/bridge`
(`backup_round4_test.go`, 121 lines added and 42 removed), the B910 rule's line in
`.claude/rules/build-ci-tests.md` and its long form in `ops/History-rules-build-ci-tests.md`;
the commit after it holds this record. No production code changes: `git diff --stat 4e936338
HEAD -- '*.go' ':!*_test.go'` is empty, so every production line cited here is the same at
4e936338 and on the branch.

### The sightings

`TestTheTickerSaysWhatAGivenUpVerificationsRecordReads` failed twice on windows-latest, each
time on a PR that touched no backup code:

- 2026-11-23, `whose INCOMPLETE is not written` (run 45184140270). Its message is not on the
  host this record was written on.
- 2026-12-03, `whose write did not finish` (run 47177837059, job 144508536142): at
  `backup_round4_test.go:527` the pass said "its write did not finish, and its record reads
  database PENDING, files PENDING" where the case wants "… database INCOMPLETE: deadline,
  files INCOMPLETE: deadline", its error ending "… did not end within its bound (context
  deadline exceeded)".

`TestNativeHarnessPendingWorkers/native_open`, the other failure of 2026-11-23 filed under
B1001, has not recurred and stays out of this record's scope.

### What the ticker's case left to its bounds

Once a verification's check is given up, the write of its INCOMPLETE (`finish.go` 625-630)
and the read of the record after it (480-503, called at 637) are each a step bounded a second
from its start (`laterBound`, `hold.go` 539-545), and the read of the record before the check
(`finish.go` 527-533) is bounded at the deadline and half of `StopWriteBound` from the lock
(460-461), 1.3 s at `parkChecks`' 300 ms, past which the worker answers before any check,
write or read-back. `bridge backup --verify`'s case,
`TestBridgeBackupVerifySaysWhatAGivenUpVerificationsRecordReads`, has held the write and the
read-back at their gates since B910. The ticker's case (at 4e936338 `backup_round4_test.go`
478-537) held no step, and its barrier stalled the first sync of any path (`first.Do`,
495-506). A write whose staging and rename outlast a second on a slow runner is given up, its
rename skipped (`stageAndRename` asks its step's signal before every attempt,
`verify_record.go` 576), and the record read back reads PENDING: the 2026-12-03 message word
for word. As B910's record says of its own case, the command's words and the record agree,
so this is no production finding.

### What the case holds now

- `gateGivenUpSteps` (`backup_round4_test.go` 363), which both cases call, holds at their
  gates the read of the record before the check (`stepOfReadRecord`, the step's name at
  `hold.go` 80), the write of INCOMPLETE and the read-back; each ends when it answers, given up
  only where a case fires its gate. The ticker's pass makes the only snapshot, so its gates
  hold any (`""`, `seams.go` 461-472). The seam's restore is registered before `parkChecks`,
  so it runs after `parkChecks`' wait for the holds, and the stop the ticker's case hands
  `drainLoopOnCleanup` fires every gate before it cancels, so every gate fires before the
  ticker is joined, on a failure too.
- `bridge backup --verify`'s case left its read before the check to that read's bound, as B945
  left its own case's ("left to its bound", until B1092's `givenUpCheckOf` held it); it now
  holds it through the same helper, its assertions and messages unchanged.
- A gate is fired only once its step has come where the case means it given up, and the read's
  gate never before the test's end: `Fire` gives a step up (`seams.go` 482-490, `hold.go`
  529-531), so a read whose gate fired as the read was entered would be given up before it
  answers, and no check would follow (`finish.go` 532-533).
- `landedAt` (374), the barrier after a verdict's rename, which both cases call: the ticker's
  keyed on the record of the snapshot its pass makes directly under the backups folder
  (`filepath.Base(path) == backup.ManifestFile && filepath.Dir(filepath.Dir(path)) == root`,
  `root` resolved by `backupInstall`), stalling only in `whose write did not finish`. A key of
  `filepath.Join(root, backup.ManifestFile)` never matches the pass's record (C4 below).
- The write's gate is fired only in `whose write did not finish`, once that barrier is reached.
- The order is judged at the verdict. The pass writes its line of a verification given up in
  one `Fprintf` (`backup.go` 873) and the ticker then waits for its stop (`jobstate.go` 360),
  so a write the pass abandoned can reach the barrier between the two, and a note taken at the
  ticker's end passes an answer that came first (C2b below). The ticker's stderr
  (`verdictWriter`, 599) notes the barrier (`noteReached`) on the first write that carries
  "was given up, and its step still holds the snapshots until it ends", before the line
  reaches its `safeBuffer`, then closes `answered`. The case waits on `answered` through
  `reachedBeforeTheAnswer`, which now takes its caller's words ("the backup ticker"; `bridge
  backup --verify`'s case and `TestReachedBeforeTheAnswerJudgesTheStepAsItStoodAtTheAnswer`
  keep "bridge backup --verify"), and reads the note again once `answered` has closed. The
  ticker's `done` only joins the loop, in the cleanup, once every gate is fired and the context
  cancelled; the poll with a sleep for "was given up" is gone, its wait bounded on `answered`.
- Once the line is in, before any other assertion, every gate is required to have held its
  step (`StepGate.Entered`, a select that does not wait), `whose INCOMPLETE is not written`
  included.

The case keeps its three subtests, and the check keeps its real deadline, so its record says
deadline.

### Red first, at 4e936338

Each stressor replaced one block of the ticker's case with text of the same line count,
through `go test -overlay` of the test file alone, so the tree never held it and the line
numbers held; the ticker's case alone, `-count=3 -v`, non-race, on Linux, at 4e936338 with its
own test file and at 280f2672 with this one. Predictions were written before the runs.

- S1, the write's staging held 1.5 s in every subtest (`SetVerdictWriteFailuresForTest`'s
  stage hook sleeps, then answers the case's injected failure or nil; B910's stressor): at
  4e936338 every subtest red 3 of 3 at `:527`, each pass saying "its write did not finish,
  and its record reads database PENDING, files PENDING: a step of the verification did not end
  and was given up, and holds the snapshots until it does: its check did not end within its
  bound (context deadline exceeded)", the 2026-12-03 message, and `whose INCOMPLETE is not
  written` red at `:533` too, its write's failure dropped with its step; at 280f2672 every
  subtest green 3 of 3.
- S2a, the read-back held 1.5 s (`SetReadBackFailureForTest`): at 4e936338 every subtest red
  3 of 3 at `:527`, `whose INCOMPLETE is not written` saying "its write failed; its read-back
  was given up, so its record was not read"; at 280f2672 green 3 of 3.
- S2b, the record's read before the check held 1.5 s (the first call of
  `SetOnManifestReadForTest`'s hook): at 4e936338 every subtest red 3 of 3 at `:527`, each
  pass saying "it wrote nothing; its record was not read back: … its read of the snapshot's
  record did not end within its bound (context deadline exceeded)"; at 280f2672 green 3 of 3.

A delay of the write cannot make the 2026-11-23 red, since that case's write fails at its
staging at once; S2a and S2b each make a red of that subtest at 4e936338, and which of them,
if either, that run met cannot be told without its message.

### Controls, at 280f2672

Each predicted in writing first, applied by `go test -overlay` alone (the tree clean after
each), the ticker's case alone, `-count=3 -v`, non-race; a cleanup each adds logs the pass's
line.

- C1, the answer before the rename: in `whose write did not finish` the first verdict write
  parks in the hook before its rename (`SetVerdictWriteFailuresForTest(nil, hook, nil)`, the
  hook waiting on `stalled`, which the cleanup registered after `parkChecks` closes), and the
  case fires the write's gate once it has parked: red 3 of 3, "the backup ticker answered
  before the write's rename", the pass saying "its write did not finish, and its record reads
  database PENDING, files PENDING"; the two other subtests green.
- C2, the order alone: the barrier fires the write's gate itself and closes its reached signal
  only once the verdict line is written: red 3 of 3, "the backup ticker answered before the
  write's rename", while the pass says "its write did not finish, and its record reads database
  INCOMPLETE: deadline, files INCOMPLETE: deadline", its rename landed, so only the order
  catches it; the others green.
- C2b, C2's barrier with the note taken as the ticker's goroutine ends, once the case has
  cancelled it: green 3 of 3.
- C3, the gates' root another folder, so they match no hold: every subtest red 3 of 3, "no
  gate held …: it kept its own bound" for each of the three steps.
- C4, the barrier keyed on `filepath.Join(root, backup.ManifestFile)`: `whose write did not
  finish` red 3 of 3, "the backup ticker answered before the write's rename", its write never
  held and its pass saying "it wrote its record, which reads …"; the others green.

### Runs

- `go test -race -count=20 -run 'TestTheTickerSaysWhatAGivenUpVerificationsRecordReads|TestBridgeBackupVerifySaysWhatAGivenUpVerificationsRecordReads' ./cmd/bridge/`
  at 280f2672: ok in 438.8 s, run beside `make test` below.
- cmd/bridge's four source guards (`TestNoDocblockNamesAnotherDeclaration`,
  `TestEveryCitedTestNameExists`, `TestNoBlankKeepers`,
  `TestEveryBackgroundGoroutineDrainsOnCleanup`): pass at 280f2672.
- One build-slot session at 280f2672: go1.27.3's gofmt over the changed file listed nothing;
  `GOOS=windows` and `GOOS=darwin go vet ./cmd/bridge/` clean; `make vet` clean; `make
  docs-check` ok; `make test` exit 0 in 2,179 s, 94 packages ok and none failed or cached
  (`cmd/bridge` 2,068 s, `internal/manifest` 1,629 s, `internal/admin` 1,465 s,
  `internal/backup` 667 s); `make build-all` exit 0.
- The commit after 280f2672 changes the ticker case's doc paragraph alone besides this record:
  it said windows-latest passed the write's bound twice, as 280f2672's message does, where only
  the 2026-12-03 failure is known to have. With it and this record staged, go1.27.3's gofmt
  listed nothing, the four guards passed, the two cases passed once, and `make docs-check` was
  ok, its log checker counting this record.

Windows' runs, windows-latest and a Windows host, come before any merge.
