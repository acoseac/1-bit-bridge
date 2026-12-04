## 2026-12-04 — Lows 25 (bridge): tests and records

Branch `fix/lows25-tests-and-records`, from main 278bd72d (which holds 6ab07003, and Lows 24 as
0489a264). Each cited line was read at that base before it changed, and no item needed a change
of production code or a new seam. Commits: 8c6680d5 (B1148, with B910's rule line and its long
form), 8eab5990 (B1133) and the commit that adds this entry. The tests' lines against the base,
added and removed: `cmd/bridge/backup_round4_test.go` 53 and 4,
`internal/manifest/hdiutil_retry_test.go` 21 and 12, `internal/manifest/nested_roots_mount_test.go`
39 and 16, `internal/manifest/hdiutil_retry_darwin_test.go` 122 and 3; the rules line and its long
form one line each.

### B1148: the doctor case gave its verification up at the check

`TestTheDoctorNamesAHoldGivenUpWhileTheBackupsFolderDoesNotAnswer` failed CI's
`test (macos-latest)` job (gate run 47312748546, on a PR that changes no backup code) at its
answer, "its check did not end within its bound (context deadline exceeded), want it given up at
its verdict's write", after 2.48 s. Read at the base: the case set a 300 ms deadline and held the
write at its staging; the check runs on a thread of the lowest priority and, once its context has
ended, has half of `StopWriteBound` more before it is given up (`internal/backup/finish.go`
771-811, 573-577). On a loaded runner it was given up, the INCOMPLETE written after it
(`finish.go` 626-630) reached the same staging hook and closed `entered`, and its own second
(`laterBound`) gave it up, with the mark already naming the check (set once, `hold.go` 234). The
read of the record before the check (`finish.go` 527-534, bounded at the deadline and a second)
could be given up the same way, and then no write is staged and the case's `<-entered` waits
with no bound.

What changed, in the case alone (`cmd/bridge/backup_round4_test.go`):

- 1a. The read of the record, the verdict's write and the read-back after it are held at their
  gates (`backup.SetStepGateForTest`, 671), the read-back because the case needs it to end before
  it replaces `readDir` (`boundName` reads it, `internal/backup/verify_record.go` 384); the check's
  grace is a channel closed only at the release (`backup.SetCheckGraceForTest`, 674, nil for any
  other snapshot); both are put back after the drain's join; the release closes the write's stall
  and the grace and fires every gate. `stepOfWrite` joins the step constants (353), whose comment
  names this case.
- 1b. The caller's goroutine keeps FinishCapture's result, notes whether the write had reached its
  staging as it returns (`noteReached`), then sends it. The wait for the staging is a select on the
  staging, the caller's end and a minute; an answer noted before the write was held fails it at
  once (702), whichever case the select took. Then the record's read and the write must have
  reached their gates (708), the write's gate is fired, the answer's case reads the note again
  (715) before CI's check (718), and the read-back must have reached its gate (726).
- 1c. The docblock's paragraph cites backlog B1148.
- 1d. B910's rule line (`.claude/rules/build-ci-tests.md`) and its long form
  (`ops/History-rules-build-ci-tests.md`) name this case, since backlog B1148, in the same words.

Why it holds on any runner: the check's grace ends only at the case's end, so the check is never
given up; the read before it and the write are given up only by the case's fire, so no
INCOMPLETE is written; and the read-back answers before the answer, so none reads `readDir` once
the case has replaced it. The deadline stays 300 ms.

#### Runs

Every run on Linux, `GOTOOLCHAIN=go1.27.3`, `GOPROXY=off`, the Makefile's tags, `TMPDIR` under
`.tmp`, `GOTMPDIR` unset; overlays through `go test -overlay`, each replacement asserted to match
once, statements appended to existing lines so no cited line moves, nothing tracked edited and
the tree clean after each. Every prediction was written down before its run.

- S1, red first at the base before any edit: the base's file, the check parked by its own
  snapshot (`SetOnCheckEntryForTest`) until the INCOMPLETE write reached its staging or a cleanup
  registered after the drain, the read of the record held at its gate and never fired. Predicted
  3 of 3 red with CI's message: 3 of 3 red at 674, "its check did not end within its bound
  (context deadline exceeded), want it given up at its verdict's write", 2.70 to 2.72 s each.
- The fix, `-count=3 -v`: 3 of 3 passed, 0.73 to 0.75 s.
- S1 on the fix, the same park let go once the case's grace function noted its call for the
  snapshot (its own function changed, no second grace installed): predicted 3 of 3 green, and 3 of
  3 passed, 1.01 to 1.02 s.
- S2 on the fix, a 1.5 s sleep once on the record's first read (`SetOnManifestReadForTest`):
  predicted 3 of 3 green, each over 1.5 s; 3 of 3 passed, 2.21 to 2.23 s.

Controls on 8c6680d5, `-count=1`, each as predicted:

| Control | Mutation | Result |
|---|---|---|
| C1 | S1's park, never let go before cleanup, the grace answering nil | red: "no gate held its verdict's write: it kept its own bound" (708) and CI's message (718), 2.72 s |
| C2 | the gate's snapshot a name that matches nothing | red with the three "no gate held" errors alone (708 twice, 726), 2.02 s |
| C3 | no `gate.Fire(stepOfWrite)` | red at 30.50 s: "the verification whose write hangs was never given up" (721) |
| C4 | the record's read out of the gate and the `Entered` loop, its first read parked until a cleanup before the drain | red at 702, the answer naming "its read of the snapshot's record", 1.68 s |

Load on the fix: `-race -count=20`, predicted 20 of 20, passed 20 of 20 (1.60 to 1.66 s). Then a
plain test binary (`go test -c`) run with `-test.count=20` under `taskset -c 0` beside one nice-0
busy loop pinned to CPU 0, the loop's PID killed after: predicted 20 of 20, passed 20 of 20
(0.79 to 0.89 s). A binary of the base's file run the same way, `-test.count=10`, with no
prediction: 10 of 10 passed (2.04 to 2.07 s), so that load did not starve the check past its grace
there; S1 is what shows the red.

### B1133: B1046's Lows and round 2's leftovers (`internal/manifest`)

2.  `TestBoundWithinIsTheBoundOrHalfOfWhatTheDeadlineLeaves` asks with `noDeadline` and wants the
    bound exactly (709); its row with no deadline and 90 s left, which answered the bound whether
    or not `ok` was read, is gone, the two rows with a deadline kept.
3.  `listedIn` takes a declaration and a DOCTYPE only before the root (`roots == 0`, 229, 231),
    its comment saying so; the inventory table has the two rows after the root (738-739).
4.  `attachNow` adds the holders at its failure behind `!first || d.scripted` (146), so `attach`'s
    failure prints `why` alone, and its doc no longer says attach adds them.
5.  `killedHelper` reports a failed `Start` and a failed `Kill` each with its own error, waiting
    for the helper first on a failed `Kill` (676 at `38a908c5`), its `-test.timeout=2m` bounding
    that wait.
6.  `holders` takes `t` and runs lsof within `boundWithin(t.Deadline, holdersBound)`, a context of
    that less `min(time.Second, b/4)`, and that remainder as `cmd.WaitDelay`, set before the output
    is collected (279-293); its timeout says the bound it used; its callers and the two comments
    follow.
7.  An attach done after busy runs logs `hdiutil attach at <folder> done:` and every run (150),
    `tries` hoisted out of the `if`.
8.  The holders right after the first busy run, labelled `holders after run 1: `: in the attach's
    wait (140), in its `why` and item 7's log, and in the detach's wait at its first index before
    the backoff (203), in its `said`. At `38a908c5` both reports printed that snapshot after all
    runs.
9.  `TestTheDetachAtTheTestsEndRunsAgainWhileHdiutilIsBusy`: the end's detach busy twice, then
    done; the calls after the attach, both records cleared, the log's line and the sleeps
    `[250ms 500ms]`, checked in a cleanup registered before `scriptedImage`.
10. `TestALaterAttachBusyFiveTimesSaysEveryRunAndTheHolders`: `attachNow` with five busy plans;
    not ok, runs 1 to 5, the holders twice, five attach calls and the sleeps `[250ms 500ms 1s 2s]`.
11. `scriptedHdiutil` answers a non-zero status planned for info with that status (440), its doc
    saying so, and the detach table has the row `busy, and info busy`.
12. `TestTheImagesDetachAndALaterAttachRunAgainWhileHdiutilIsBusy` requires the sleeps
    `[250ms 500ms 250ms 500ms]` and reads its log apart for the detach (what was logged before the
    later attach) and the later attach (after it): each its own header, then runs 1, 2 and 3 in
    order, and the holders after run 1 exactly once.
13. `diskImage` has a `logf` field, `t.Logf` in `newDiskImage` and `scriptedImage`; the end's
    failure (`nested_roots_mount_test.go` 103), the attach's plist note (159), a detach done
    (223) and item 7's line log through it. `recorded` (`hdiutil_retry_darwin_test.go` 48) keeps
    what a case's image logs and sleeps. `TestTheDetachAtTheTestsEndRunsNoneOnADiskAnotherImageHolds`
    now requires its end's log to say `hdiutil detach of /dev/disk9 done:` and
    `no detach run on /dev/disk9` and not `did not succeed`: with `info: "other"` the end runs no
    detach and succeeds. `TestTheDetachAtTheTestsEndSaysItDidNotSucceed` is the end's failure,
    with `info: "elsewhere"`.
14. `TestADetachSaysEveryRunAndEveryLookInOrder` wraps `d.command` and requires two info runs,
    each with a context deadline in (0, `infoBound`] (188).

#### Runs

The darwin files (`nested_roots_mount_test.go`, `hdiutil_retry_darwin_test.go`) ran on Linux, not
macOS: laid over the package without their first two lines, as B1046 ran them, the second mapped
to a new name with no GOOS suffix (`hdiutil_retry_scripted_test.go`), lsof the host's. Each run's
`-v` output named every test and subtest.

- Red first, each test before its code: item 3's two rows over the base's files failed as
  predicted, each `listedIn = [] false <nil>, want [] false no inventory`; item 11's row failed
  its subtest alone, as predicted, its `said` holding `hdiutil info: exit status 2`.
- `-count=3 -v` of the brief's two sets (`TestBoundWithinIsTheBoundOrHalfOfWhatTheDeadlineLeaves`,
  `TestTheInventoryParseRefusesEveryShapeOutsideItsGrammar`, `TestHdiutilBusyIsExitStatus16Alone`,
  `TestHdiutilGoneIsExitStatus1SayingNoSuchFileAlone`; and the eight darwin cases): every test and
  subtest passed 3 of 3.

Controls on 8eab5990, both sets at once, `-count=1`, each as predicted, every other test passing:

| Item | Mutation | Result |
|---|---|---|
| 2 | `boundWithin` reading no `ok` | red on the no-deadline check alone (709), the two rows green |
| 4 | no holders at `attachNow`'s failure | `TestALaterAttachBusyFiveTimesSaysEveryRunAndTheHolders` red on the count (one holders line) |
| 12 | `backoffWithin` calling no `sleep` | items 9, 10 and 12's cases red on their sleeps (256, 282, 109), each `[]` |
| 13 | `detachAtEnd` logging nothing | `TestTheDetachAtTheTestsEndSaysItDidNotSucceed` red on both lines (226); the success case green |
| 14 | `listed` handing the command `context.Background()` | `TestADetachSaysEveryRunAndEveryLookInOrder` red: `[0s 0s]` (188) |

### Checked and not items

- B1134 was covered at 6ab07003 already, as Lows 24 records: the staged row requires
  `"that read was writing "+left[0]+","` after the snapshot path
  (`internal/backup/restore_reads_test.go` 207 with Lows 24), and the case calls
  `b.requireUntouched(t)` (217) once the parked read's worker has ended.
- B1129 was done at 6ab07003: the B766 entry names `e9d4d0cd`'s lines, the check at 932, and the
  broken-link reason on the link example alone, as `ops/History-rules-scanner.md` and
  `internal/fs/fs.go` do.
- B1149 is left to the next bundle: its sibling comment is
  `scripts/dac-profiles/ios-export/main_test.go` 595–602 (the inference is at 600). `1de8a147`
  (B1116) documented that the sibling names other than BTR15's were inferred, and `ad1758bc`
  (B1143) revised the comment when BTR15 gained its own row.
- B1046's entry stays as written: it is true of its commits.

### Checks

`go vet` with the tags on `./cmd/bridge` and `./internal/manifest`, and on `./internal/manifest`
for `GOOS=windows` and `GOOS=darwin`: clean. `make fmt vet` with the toolchain pinned and no proxy:
exit 0, nothing rewritten. With this entry staged, `make docs-check` was ok and counted it (116
entries since the archive, 115 before), and `TestEveryCitedTestNameExists` and
`TestNoDocblockNamesAnotherDeclaration` passed; a test name nothing declares, planted in the staged
entry, turned the first red naming this entry, and its bytes were put back. Both passed again on
the commit that adds it.

### Round 2

Commits on 38a908c5: 222ca33f (the tests) and the commit that corrects this entry. Round 1's
lines above are 38a908c5's. The tests' lines against 38a908c5, added and removed:
`hdiutil_retry_test.go` 14 and 4, `nested_roots_mount_test.go` 6 and 5,
`hdiutil_retry_darwin_test.go` 16 and 1.

- The first holders snapshot is printed where it was taken. Round 1 took it right after run 1
  and printed it after every run: the attach appended it to the runs `describeAttempts`
  described, the detach to its looks, and the case counted its label alone. `describeAttempts`
  takes it as `first` and prints it right after run 1's line, with a second run or none
  (`hdiutil_retry_test.go` 118-134); the attach (`nested_roots_mount_test.go` 144) and the
  detach (219) pass it there, the detach's looks after the runs in their order, the holders at
  a failure last, and a first attach takes none.
  `TestTheImagesDetachAndALaterAttachRunAgainWhileHdiutilIsBusy` requires the label between runs
  1 and 2 in each log (97), still once; `TestACommandBusyEveryTimeRunsFiveTimesAndFails`, one
  run and its snapshot exactly (580-583); the five-failure attach, run 5's line and then the
  holders (288-290); the failed detach row, its look after run 2 and then the holders (154-156).
- The end cases' cleanups return before reading what a setup stopped by a failed plan write
  never made: the failure-log case's recorder (230), and the other two's state folder (205,
  257), whose `calls` file would be read from the package's folder.
- `listedIn`'s comment says the grammar its loop takes at top level (221-224).
- This entry: the B1133 list in order, 2 to 14; the B1149 pointer and its history; item 5's
  line of the wait; item 8's placement at 38a908c5.

Runs on Linux through round 1's overlay. The brief's two sets, `-count=3 -v`: every case and
subtest passed 3 of 3 (9 cases, 12 subtests). Controls on 222ca33f, `-count=1`, each predicted
in writing before its run and red as predicted, the tree clean after each:

| Control | Mutation | Predicted, and seen |
|---|---|---|
| O1 | the snapshot printed after the loop | red in both halves: after the late label neither finds `run 2: exit status 16` nor `run 3: exit status 0` (99, four errors), each label still once |
| O2 | the snapshot only beside a second run | `TestACommandBusyEveryTimeRunsFiveTimesAndFails` red: one run described as its run line alone (582) |
| O3 | the final attach snapshot before run 5, the final detach snapshot before the last look | both final-line checks red (289, and 155 in the row), both snapshots still present |
| F1 | the failure-log case's plan written under a missing folder, its guard removed, then kept | the plan error (239) and a nil-pointer panic; then the plan error alone |
| F2, F3 | the same in the other two end cases (215, 271) | the plan error and `open calls: no such file or directory` (208, 261); then the plan error alone |
| K13 | round 1's: `detachAtEnd` logging nothing, setup valid | red: `the end's log does not say` both lines (235) |

`gofmt -l` printed nothing, and `go vet` with the tags was clean for linux, windows and darwin.
With this entry staged, `make docs-check` was ok and `TestEveryCitedTestNameExists` and
`TestNoDocblockNamesAnotherDeclaration` passed, and both passed again on the commit that adds it.
