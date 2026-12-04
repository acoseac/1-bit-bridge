## 2026-12-04 — Lows 24: eighteen Lows from Lows 22, B1001, B1096, Lows 23, B769, B927 and B766, tests and records

Branch `fix/lows24-tests-and-records`, from main 6ab07003. Each item was read at that base before
it changed, and none needed a change of production code. Commits: 2682ba8e (the tests), 59de8b09
(the records' corrections) and the commit that adds this entry. The tests' lines against the base:
`internal/backup/restore_reads_test.go` 4 added and 3 removed, `cmd/bridge/backup_round4_test.go`
3 and 3, `internal/mdns/responder_linux_test.go` 1 and 1. Items 15 to 18 were covered at the base
already, and changed nothing.

### From Lows 22 (#1612)

1. `TestARestoreStoppedAtAReadThatDoesNotAnswerWritesNothing` asked the whole error whether a read
   given up said so (`which did not answer within`, 201 at the base), and every error it reads
   names the snapshot's path, the test's temp dir in it, so a temp dir holding those words failed
   the two rows that answer. `readStopped` (`internal/backup/restore_source.go` 377-386) writes
   that clause right after the read's path, so the case now requires it at the start of the text
   after that path (`strings.HasPrefix(rest, ", which did not answer within ")`, 202), which
   neither the snapshot's path nor the staging file's can supply; the comment above it says so
   (198-200). Only that predicate changed.
2. The Lows 22 entry said its staged entry's checks had their results in the branch's report; it
   now records them from that report: `make docs-check`, `TestEveryCitedTestNameExists` and
   `TestNoDocblockNamesAnotherDeclaration` each passed with the entry staged.

Red first, at 6ab07003 before the edit: the case alone, `-count=1 -v`, `GOTMPDIR` unset and
`TMPDIR` a directory under `.tmp` named `which did not answer within`. As predicted in writing,
exactly the two rows that answer failed, `read bridge.yaml at answered` and
`stage server.key at answered`, each by that check (its message at 202), and the eight others
passed. With the change, under the same `TMPDIR`, all ten rows passed three times (Runs).

### From B1001 (#1610)

3. `TestBridgeBackupVerifySaysWhatAGivenUpVerificationsRecordReads` required the gates of the
   write of INCOMPLETE and of the read-back alone (276), though `gateGivenUpSteps` registers the
   read of the record before the check too (365). Its loop now names all three steps, as the
   ticker case's does, and its message says each kept "its own bound", which holds for that read's
   bound (the deadline and half of `StopWriteBound` from the lock) as for the others' second.
4. The ticker case's wait for the write's rename failed printing neither buffer (568); it now
   prints both, as the wait for the pass's line after it does.
5. The B1001 entry's opening said the commit after 280f2672 holds the record; it now names that
   commit's other change, the ticker case's doc paragraph, which its Runs section describes.
6. The entry's C2b at 807fe142 left out (4), and with it the wait for `landed` that (4)'s helper
   made first at 280f2672. The recipe now adds that wait, bounded at a minute, before (5)'s
   `cancel()`, in `whose write did not finish` alone, the one subtest whose write is held
   (`held != nil`): `whose INCOMPLETE is not written` fails its staging before any rename, so its
   `landed` never closes. The recorded 3 of 3 stays, attributed to the run made without that
   wait; the corrected recipe was not run.

Item 3's control, after 2682ba8e, predicted in writing first, through `go test -overlay` of copies
of the two files, each edit asserted to match once, no tracked file edited and the tree clean
after each run: `gateOf` (`internal/backup/seams.go` 532) answering nil first for the read of the
record (`stepReadRecord`, `internal/backup/hold.go` 80), all three gates still registered, and
the row `over a PENDING` alone. With the loop's list cut back to its two original steps it
passed; with the committed list of three it failed with one message, at 280: "no gate held its
read of the snapshot's record: it kept its own bound".

### From B1096 (#1609)

7. The B1096 entry said a lost answer of `pick("browser")`'s switch-out "ends `unknown`". It starts
   the operation's read-back, and the entry now names each outcome at 24f50d48: an answer with no
   record, the read-back's own `player_not_offered` refusal among them, or a record still
   `running` leaves the operation pending (899); a record `done` recovers the switch; one
   `refused` or `changed` ends it on the bridge with its own words, and one `cancelled` or
   `unknown` with the pick-again words; and an `operation_gone` or `epoch_changed` answer settles
   it `unknown` on a path of its own (`settleUnknown`). Its citation of the no-record `continue`
   moved from 898 to 899.
8. It said `sampleNow` drops an older generation's answer "before it reads it"; at 24f50d48 it
   clears `sampleInFlight` once the headers come (655), awaits the body (657) and only then
   compares the generation (661). Its reachable overlaps now include, with this browser the
   output, the tick's retry (1503) beside a body still coming, which no longer counts as in
   flight; and its paragraph on the new case says the tick starts no second `GET now` while one
   is held before its headers, as the harness holds it (`bar_harness.mjs` 2022-2023 at
   4bdb1fd1).
9. The rules line's figures are labelled round 1's (at 24f50d48: 392 bytes with its newline, the
   file 99,680), beside round 2's, measured on `git show 2530ef75:.claude/rules/admin-console.md`:
   459 bytes with its newline, the file 99,747 of its 100,000.

### From Lows 23 (#1613)

10. The Lows 23 entry said no other commit after f073f0c7 touched the bar's harness or its
    wrappers; it now says so of `f073f0c7..ebe72076`, in which 4f68f4aa and ebe72076 alone touched
    them. No ref of this clone holds ebebaf18, named as a later commit that changed both; later
    commits on main changed both files, 2530ef75 among them.
11. Its Runs said every Go command used the release tags; `make fmt` runs `go fmt ./...`
    (`Makefile` 132), which takes none, so the sentence now names the direct `go` invocations.
12. Its title and its line of commits called 5d4e8001 the comments; that commit also changed
    `TestEffectiveKeepZeroVsNegative`'s failure message (`internal/config/config_test.go` 790,
    "the keep-policy's disable sentinel"), which both now name.

### From B769 (#1611)

13. `TestAListenerIsConfinedToItsInterfaceOrSaysWhyNot`'s cleanup read any `LeaveGroup` error as
    a group the responder's socket never joined (113); a kernel can refuse a leave for another
    reason, so the message keeps the error and drops the inference.
14. The B769 entry's control D now says that the `sync: negative WaitGroup counter` panic its
    prediction gave the close test's own run did not come.

### From B927 (#1608) and B766 (#1607): covered at the base

15. The staged row's check already requires `"that read was writing "+left[0]+","` in the text
    after the read's path (206 at the base, 207 now), so a name the error gives elsewhere cannot
    pass it, and cutting at the clause's first comma would refuse a valid temp dir that holds one.
    Nothing changed.
16. Straight after the parked read's worker has ended (`within(t, s.ended, …)`, 215 at the base),
    the case calls `b.requireUntouched(t)` (216 at the base), which fails for every staging file
    left (`internal/backup/restore_config_turn_test.go` 88-93). No second scan was added.
17. The B766 entry already says (196-197) that the quoted red-first run came from an earlier tree
    and that the check is at line 932 at e9d4d0cd. Nothing changed.
18. The B766 entry (56-59) and `ops/History-rules-scanner.md` (198-203) already keep the broken
    link's explanation on the link and leave the rest "another cause". Nothing changed.

### Runs

Every direct `go` invocation on go1.27.3 with `GOPROXY=off`, the release tags, `GOTMPDIR` unset and
a scratch `TMPDIR` under `.tmp`; every `go test` with `GOMAXPROCS` at most 8, half the host's
cores.

- The red first and item 3's control, as above.
- On 2682ba8e, `go test -count=3 -v`: `-run
  '^TestARestoreStoppedAtAReadThatDoesNotAnswerWritesNothing$' ./internal/backup/` under the
  red's `TMPDIR`, 33 PASS lines, the ten rows and the case three times each (57 s); `-run
  '^(TestBridgeBackupVerifySaysWhatAGivenUpVerificationsRecordReads|TestTheTickerSaysWhatAGivenUpVerificationsRecordReads)$'
  ./cmd/bridge/`, 30 PASS lines, the eight rows and the two cases three times each; `-run
  '^TestAListenerIsConfinedToItsInterfaceOrSaysWhyNot$' ./internal/mdns/`, 21 PASS lines, `IPv6,
  pinned` and `IPv6, the kernel refuses the arrival report` among them three times each, on this
  host's LAN interface with its link-local IPv6 address. No SKIP in any of them.
- `go vet` of `./internal/backup`, `./cmd/bridge` and `./internal/mdns`, in the shared build
  lock, clean; go1.27.3's gofmt over the three test files listed nothing, and listed a
  misformatted probe beside them.
- On this entry as staged, before this line was written: `make docs-check`, ok, its log checker
  counting 112 entries since the archive, this one among them; in the shared build lock,
  `make fmt` (no file rewritten) and `make vet`, clean; `go test ./cmd/bridge -run
  'TestEveryCitedTestNameExists|TestNoDocblockNamesAnotherDeclaration' -count=1 -v`, both PASS;
  a test name that does not exist, planted in the entry and staged, turned the citation guard
  red naming this file, and the entry's bytes were put back and staged again. The guards' run on
  the commit that adds this entry is in the branch's report, a record holding no run made on its
  own commit.
