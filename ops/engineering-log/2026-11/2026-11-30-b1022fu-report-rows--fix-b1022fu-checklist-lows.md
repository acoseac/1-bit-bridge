## 2026-11-30 — B1022FU: the doctor report's test helpers find a check by its own row

### What

After main was merged into this branch (a0126f9d), CI's gate failed its Linux race shards 1/4
and 4/4 (run 46504300716) on `TestBridgeDoctorNamesTheConfigItWasGivenInTheCommandItAdvises`
(three subtests) and `TestOnlyBridgeDoctorsOwnConfigFlagIsNamedInTheAdvice` (four): the DAC
line's fix they read was empty.

### The cause

Neither the merge nor the product: the tests' reader of the printed report. On Linux, bridge
doctor over the tests' config (the bridge's own player on, no DAC bound) prints the player-dac
line with the hint "bind one on the console's Player page, or with bridge output dac bind"
(`playerDACCheck`'s unbound case, `cmd/bridge/doctor_player_dac.go`) before the checklist's four
lines (`doctor.Run` appends `PlayerDAC` before `OutputChecklist`). `reportHint`
(`cmd/bridge/doctor_roots_test.go`) took the first line holding " dac " for the check's row,
which was that hint, read the line under it, the checklist's player row, as no hint, and
answered "". The checklist's dac row, two lines on, carried the fix the tests want, word for
word. Off Linux there is no player-dac line.

It is the same at the branch's head before the merge (7fe40974), on a Linux host: the seven
subtests failed alike, filtered as CI's shards run them (`-race -count=1` with the release
tags), and in an in-order run of the whole package without `-race`, stopped once both had
failed, the only failures among the 1,153 top-level tests it had run. The previous entry of
this PR, `ops/engineering-log/2026-11/2026-11-26-b1022fu--fix-b1022fu-checklist-lows.md`, says
`make test` passed at f8e96fbd, whose tests are 7fe40974's; that does not reproduce. Main's
change to the report since the branch's base, the direct-media line between player-dac and the
checklist, prints nothing for this config.

### The change

Tests alone. `reportRow` finds a check's own row in a printed report: the line whose first
field is a status's badge (`badgeForStatus`, its colour stripped) and whose second, the name
column, is the check. `reportHint` reads only the hint line right under that row. `reportLine`
and `hintUnder` found a check by the same substring and use `reportRow` too; every test that
calls the three passes with it. Each still reads the rendered output.

### Tests

`TestTheReportsHelpersReadACheckByItsOwnRow`: a report `printReport` prints in that shape (the
player-dac line and its hint, the player row, the dac row with a fix of its own, an ok row, a
row with a hint), so it runs on every platform. The three helpers read the dac row and its fix;
an ok row reads no hint; a check the report does not grade reads neither; and `reportRow` takes
a hint whose second word is the name for no row, and a badge in colour for one.

### Red first, and the control

- The two tests, at a0126f9d and at 7fe40974: red, as above.
- The control, predicted in writing before its run: `reportRow`'s condition put back to the
  old lookup (`strings.Contains(l, " "+check+" ")`) by `-overlay`, no tracked file edited, over
  the 80 tests of the ten files that call the helpers and `cmd/bridge`'s four source guards.
  Red exactly as predicted: the new case by its four dac assertions (`reportHint` and
  `hintUnder` read "", `reportLine` the player-dac hint line, `reportRow` line 0), and the two
  tests' seven subtests; the 187 other results green.

### The rule

`build-ci-tests.md` gains a line: a test reads a printed doctor report by a check's own row,
and its hint only on the line right under it.

### Runs

Before the gate, on Go 1.27.3 with the release tags: the same 80 tests under `-race`, green,
`TestNoDocblockNamesAnotherDeclaration`, `TestEveryCitedTestNameExists`, `TestNoBlankKeepers` and
`TestEveryBackgroundGoroutineDrainsOnCleanup` among them; the pinned gofmt over the three
changed files listed none.

The gate at ea4244c8, the record's commit, in one build-slot session on Go 1.27.3: `make fmt`
rewrote nothing; `make vet` clean on the host and for windows, darwin, linux/386 and linux/arm;
`make docs-check` ok; `make test` with `TEST_PKGS='-count=1 ./...'`, 94 packages ok under
`-race` (`cmd/bridge` 2,048 s of its 45m, `internal/manifest` 1,632 s, `internal/admin`
1,438 s); `make build-all`, its build-tag check OK and six binaries.
