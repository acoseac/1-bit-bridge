## 2026-12-12 — LOWS35: the Lows carried from B1340 and B1345

Branch `fix/lows35-carried-lows`, from main `2cfc775d36de13dc4934021e789542af22f9dc8e` (#1681), four commits past
`68dc25ee` (#1682, B1345's merge), where the round's cites were first read. Commits: `6c5e0d9a`, B1346 item 1, the B1340
record's longer-name claims narrowed; `cb7f6678`, B1346 item 2, the exact-port-name table reporting each row;
`99513c38`, B1347 item 1, the warm-up rules line and a note in B1345's record; `22ecc983`, B1347 item 2, B1345's first
premise; `0a3fa663`, B1347 item 3, the held warm-up cases' sleep; `752bd6ca`, B1347 item 4, the B1335 record's counts;
this record's. Records, one rules line and two test files: no production line changes, no file the binary embeds, and
nothing in behaviour. Runs: Linux x86_64 (Ubuntu 26.04), Go 1.27.5 by its toolchain's own `bin` first on the path with
`GOTOOLCHAIN=local`, tags `ts_omit_webclient,ts_omit_debugeventbus`, TMPDIR under the scratch folder, outside the
checkout, `GOTMPDIR` unset.

### Premises

Each read at `2cfc775d`. `git diff 68dc25ee 2cfc775d` over every file the round cites is empty, so each cite first read
at `68dc25ee` stands at the same line here. All six items hold. B1347's items 1 and 2 are wider than carried, item 1 by
the exit read where no state was recorded, and B1347 item 4's carry miscounted, though the defect it points at holds.

**B1346, from B1340.**

1. Holds. The B1340 record (`ops/engineering-log/2026-12/2026-12-11-b1340--feat-b1340-fiio-q1-mark-ii-row.md`) is too
   broad in two places. Its residual-risk bullet (`:293-297`) says "A longer name that holds another row's token or
   legacy pattern reaches that row" (`:295-297`). Its Q11/Q15 table row ends "names that hold it and go on take none"
   (`:311`), false the other way too: `FiiO Q1  ` (two trailing spaces) holds `FiiO Q1`, goes on, and takes this row.
   Case-folded means A to Z folded alone (`fold`, `scripts/dac-profiles/ios-export/main_test.go:234-241`). The strict
   matcher (`strictMatch`, `:254-286`; the lint's twin `strictHits`, `internal/player/dacprofile/lint.go:844-870`) gives
   a name equal to a generic name, both trimmed and case-folded, no row (`:259-261`); next come the rows with a port
   name equal to the name, both trimmed, case kept (`:266-268`); next the rows holding a token the name holds, both
   case-folded, where the name holds none of that row's excluded tokens, both case-folded (`:262-264`, `:269`;
   `lint.go:854-861`); at the first tier with any hit, one row is the answer, and two or more give
   `{"unknown":"ambiguous"}` (`:278-283`). The live matcher (`firstHit`, `:243-252`) takes the first row in export order
   one of whose legacy patterns the name holds, both case-folded, and reads no generic name and no excluded token.
   `jcally.jm98max` (`internal/player/dacprofile/profiles.json:2074`, keys `:2103-2116`) has the legacy pattern, port
   name and token `JM98MAX`, and the excluded tokens `JM98MAX 2` and `JM98MAX2`; `fiio.qx13` comes before it in the
   export (`scripts/dac-profiles/ios-export/DACCatalog.ios.json:580` against `:780`), with the pattern and token `QX13`
   and the port name `FIIO QX13 ` (`:583-606`); `fiio.q1markii`'s one key is the port name `FiiO Q1 `
   (`profiles.json:3060-3064`). The corpus declares `fiio q1`, `FIIO Q1`, `Fiio Q1` and `FiiO Q1 Mark II` no row
   (`main_test.go:753`), and `FiiO Q1 ` and `FiiO Q1` the exact match (`:751-752`). The B1340 record's handoff item 7
   (`:358-359`) carries "the residual risk above", so correcting `:293-297` and `:311` corrects what it carries;
   `ops/History-rules-dac-catalog.md:11` and `:13` make no such claim. The catalog makes the same claim
   (`profiles.json:3082`, Left open).
2. Holds. In `TestARowWithNoPatternOrTokenIsMatchedByItsExactPortNameAlone`, the table loop's key check is `t.Fatalf`
   (`internal/player/dacprofile/lint_test.go:1096`), which stops the later rows, where the guard just before it reports
   and goes on (`t.Errorf` and `continue`, `:1091-1093`). The `Fatalf` prints `tc.portNames`, the row's wanted port
   names.

**B1347, from B1345.**

1. Holds, and is wider than carried. B1049's line in `.claude/rules/build-ci-tests.md:181`, which has no long form, says
   that otherwise the failure gives "the exit `ProcessState` records", which is wrong in two places. Where no state was
   recorded, `run` hands `warmExitCode` a nil state (`cmd/bridge/fingerprint_fpcalc_timeout_test.go:440-444`), and the
   exit is read from Wait's answer: 0 for nil, an `ExitError`'s code, or -1 (`:586-601`). The stand-in's own exit 3
   (`fpcalcWarmMarkerUnwritten`, `:78`) is said by `warmExited` only as "it could not write its marker" (`:617-618`),
   without its code; `run` reaches that clause at `:470` and `:472`, where every other positive code is said with its
   code and without Wait's answer (`:619-626`). The kill branches (`:466`, `:468`) print Wait's answer whatever the
   code, and a case requires the literal `Wait: exit status 2` (`cmd/bridge/fingerprint_fpcalc_warmup_test.go:273-275`).
   The write's error reaches the failure from elsewhere: the stand-in prints it to its stderr before it returns 3
   (`fingerprint_fpcalc_timeout_test.go:673-675`), and on every failure of a started stand-in (`:474-476`) `run` appends
   through `warmStderr` the stand-in's stderr when nonempty after trimming, taking at most the first 2 KiB of the
   trimmed text and appending an ellipsis if truncated (`:629-641`). The B1345 record restates the clause without either
   point (`ops/engineering-log/2026-12/2026-12-11-b1345--fix-b1345-fpcalc-warmup-lows.md:43-47`), recording what its own
   commit wrote.
2. Holds, and is wider than carried. The B1345 record says "no row had a Run error and no banner" (`:12`), beside its
   true clause that the precheck's exit 0 without the banner dropped Run's error. At `12b5632f` the precheck table had
   B1335's seven rows (the B1335 record, `:33`), three of them with a Run error and no banner (answer C below), now at
   `cmd/bridge/fingerprint_live_switch_test.go:215-216`, `:217-219` and `:224-225`. `fpcalcPrecheckVerdict` reaches the
   exit-0-without-the-banner branch (`:181-185`) only for a started process whose bound had not passed, since
   `case ended != nil` (`:171`) comes first, with exit 0. The missing case was that branch with a Run error, which B1345
   added (`:228-229`), beside the row at `:222-223`.
3. Holds. `cmd/bridge/fingerprint_fpcalc_warmup_test.go:392` is `<-time.NewTimer(20 * time.Millisecond).C`.
   `runHeldWarmUp`'s docblock says "by a timer" (`:357`), and the comment at `:384-391`, which already says why a fixed
   time is right, calls it "this timer" (`:385`). No guard in cmd/bridge forbids `time.Sleep` in a test, and the package
   uses it (`cmd/bridge/fingerprint_fpcalc_timeout_test.go:134`).
4. The carry miscounted, and the defect it points at holds. The B1335 record's B1336 section
   (`ops/engineering-log/2026-12/2026-12-11-b1335-b1336--fix-b1335-fpcalc-warmup-verdict.md:109-125`) lists five
   corrections in two records, LOWS31's at `:86` and `:172` (2 lines in, 2 out, `:112`) and #1673's (LOWS32's) at `:76`,
   `:91` and `:15` (8 in, 3 out, `:115`), under "three records corrected in place" (`:4`, `:109`). B1049's record (A8,
   `:127-136`) is a third record, outside `342751b0`'s list, and the title (`:1`) says "three record corrections". The
   B1345 record agrees: five corrections in two records (`:20-23`).

Git's answers, each predicted in writing before its run, and each as predicted. A,
`git show --name-status --format= e07c410a -- ops/engineering-log`, which gates the title alone:

```
M	ops/engineering-log/2026-12/2026-12-10-lows31--fix-lows31-census-shapes-and-records.md
M	ops/engineering-log/2026-12/2026-12-11-b1049--fix-b1049-fpcalc-warmup.md
A	ops/engineering-log/2026-12/2026-12-11-b1335-b1336--fix-b1335-fpcalc-warmup-verdict.md
M	ops/engineering-log/2026-12/2026-12-11-lows32--fix-lows32-carried-lows.md
```

B, `git diff -w --numstat 342751b0^ 342751b0 -- ops/engineering-log`, which gates `:4` and `:109` alone:

```
2	2	ops/engineering-log/2026-12/2026-12-10-lows31--fix-lows31-census-shapes-and-records.md
8	3	ops/engineering-log/2026-12/2026-12-11-lows32--fix-lows32-carried-lows.md
```

Then `git show -w -U0 --format= 342751b0 -- ops/engineering-log`, by each hunk's header: LOWS31's `@@ -86 +86 @@` and
`@@ -172 +172 @@`; LOWS32's `@@ -15 +15,2 @@`, `@@ -76 +77,2 @@` and `@@ -91 +93,4 @@`; no other hunk. `342751b0^`'s
copies of both records equal `b8c3b7b8`'s, so those old-side starts are as at `b8c3b7b8`. The clone holds `342751b0`, so
B' was not run.

C, `git show 12b5632f:cmd/bridge/fingerprint_live_switch_test.go`, read at the precheck table alone (`:208-220`), which
gates C4 alone: seven rows, "it answered", "it did not start", "its bound passed after it was killed", "its bound passed
after it answered", "it exited 1", "it exited 0 without the banner" and "it exited 0 with the banner and a copy error".
Three have a `runErr` and an `out` without the banner: "it did not start", its `runErr` an error reading
`exec: "fpcalc": executable file not found` and its `out` unset; "its bound passed after it was killed",
`signal: killed` and `out` unset; "it exited 1", `exit status 1` and `out` `"fpcalc: no such option\n"`. No row is
started, with `ended` nil, exit 0, a `runErr` and no banner: "it exited 0 without the banner" has no `runErr`, and the
copy-error row has the banner.

### The changes

No item stopped. `git diff -w --numstat 2cfc775d` over the branch before this record: the B1340 record 14 lines in, 6
out; `internal/player/dacprofile/lint_test.go` 2 in, 1 out; `.claude/rules/build-ci-tests.md` 1 in, 1 out; the B1345
record 5 in, 1 out; `cmd/bridge/fingerprint_fpcalc_warmup_test.go` 3 in, 3 out; the B1335 record 3 in, 3 out.

**C1, `6c5e0d9a` (B1346 item 1).** The B1340 record's residual-risk bullet (`:293-297`, now `:293-305`) stays one bullet
in the record's indentation. Only a name that trims to `FiiO Q1`, its case kept, selects `fiio.q1markii`, and no name
longer once trimmed does; the four spellings the corpus lists reach no row, a miss, never another row's values; a longer
name reaches another row only as that row's keys and each matcher allow, the strict matcher's tiers and the live
matcher's first row stated as Premises gives them. Three examples follow, each run first (the matcher check below):
`FiiO Q1 QX13`, `fiio.qx13` to both matchers, by its token to the strict matcher and by its legacy pattern to the live
matcher, in a sentence of its own; `FiiO Q1 JM98MAX 2`, no row to the strict matcher, because `JM98MAX 2` is
`jcally.jm98max`'s excluded token, and `jcally.jm98max` to the live matcher; `FiiO Q1 QX13 JM98MAX`, `ambiguous` to the
strict matcher and `fiio.qx13` to the live matcher. The Q11/Q15 row (`:311`, now `:319`), still one table row on one
line, ends "a name longer once trimmed does not take this row (another row's keys may take it, as the residual risk
says)" in place of "names that hold it and go on take none". The word "exactly" on `:310` to `:312` (now `:318-320`)
stays as it is, and the record keeps its two jobs apart: on `:310` it is a reported spelling, the bytes a unit sends
("reporting `FiiO Q1` exactly", "report `FiiO Q1 ` exactly"); on `:311` and `:312`, "reporting `FiiO Q1` exactly" is a
reported name, which the strict matcher's exact tier takes trimmed, case kept (`main_test.go:267`, `:280`), as the
record's `:293` states. Nothing else in that record changed, the handoff included: its item 7 (now `:366-367`) carries
the corrected residual risk by reference. `profiles.json` is untouched.

**C2, `cb7f6678` (B1346 item 2).** The key check at `lint_test.go:1096` is `t.Errorf`, its message as it was, followed
by `continue` on its own line (`:1097`): every row is reported, and a row whose keys are wrong skips its matcher checks.
Red first and the control are below.

**C3, `99513c38` (B1347 item 1).** The rules line's clause "otherwise the exit `ProcessState` records, with Wait's
answer beside no exit code or beside an exit 0 when Wait returned an error" now reads "otherwise the exit `ProcessState`
records, or, where no state was recorded, Wait's answer read as an exit (`warmExitCode`), with Wait's answer beside no
exit code or beside an exit 0 when Wait returned an error, and the stand-in's own exit 3 said only as a marker it could
not write, without its code, the write's error being in the stand-in's stderr, which the failure quotes, as every
failure of a started stand-in quotes its stderr (its first 2 KiB, trimmed)" (LOWS37 corrected that clause: the failure
quotes stderr when nonempty after trimming, taking at most the first 2 KiB of the trimmed text and appending an ellipsis
if truncated). Both additions sit under "otherwise", the branches that say the exit through `warmExited`; the line
claims nothing of Wait's answer and exit 3 in the kill branches, which print Wait's answer whatever the code. Every
other byte is as it was, and the line still has no long form: 1395 bytes, where it was 1063; the B1345 record's "(892
bytes, now 1063)" is B1345's account of its own commit and
stays. Before the commit each clause was checked again against `run` (`fingerprint_fpcalc_timeout_test.go:440-444`,
`:456-477`, the kill branches included), `warmExitCode` (`:586-601`), `warmExited` (`:603-627`), `warmStderr`
(`:629-641`), `runFpcalcWarmUp` (`:667-676`) and the kill-nil case's literal
(`fingerprint_fpcalc_warmup_test.go:273-275`). The B1345 record keeps `:43-46` as they are and gains, at the end of the
bullet `:47` closes (now `:50-51`), two lines in the bullet's indentation: "LOWS35's note: that reading of `run` and
`warmExited` missed two answers, `warmExited`'s exit 3, said without its code, and the exit read from Wait's answer
where no state was recorded; the line names both since LOWS35 (its record)."

**C4, `22ecc983` (B1347 item 2).** The B1345 record's `:12` keeps its first clause, "1. Holds: the precheck's exit 0
without the banner dropped Run's error", and in place of "and no row had a Run error and no banner" says what answer C
showed: no row had the shape that reaches that branch with a Run error, a process that started, its bound not passed by
the verdict, exit 0, a Run error, no banner; the rows "it did not start", "its bound passed after it was killed" and "it
exited 1" had a Run error and no banner. It stays item 1, in three lines (now `:12-14`).

**C5, `0a3fa663` (B1347 item 3).** `fingerprint_fpcalc_warmup_test.go:392` is `time.Sleep(20 * time.Millisecond)`. The
docblock reads "then 20 ms more by a sleep, which orders nothing" (`:356-357`), and the comment says "this sleep"
(`:385`). Their reasoning stays, and no line is rewrapped or added. Nothing in behaviour changes, so there is no red.
The B1335 record (`:52-54`) and the B1345 record (`:26-27`, `:42`, `:76-77` at this record's commit) still say "timer"
where they record what their own commits wrote and ran.

**C6, `752bd6ca` (B1347 item 4).** By answer B, the B1335 record's `:4` says "two records corrected in place, five
corrections" in place of "three records corrected in place", still one line, and `:109` reads "### B1336, two records
corrected in place, five corrections (`342751b0`)". By answer A, the title (`:1`) says "corrections in three records" in
place of "three record corrections", its date, dash and form kept: `e07c410a` changed LOWS31's, B1049's and LOWS32's
records and added the B1335 record. No other line changed. The B1345 record's `:20-23` and `:89` (now `:22-25` and
`:93`) record what that round saw, and are not edited.

### The matcher check

Before C1's edit, a throwaway test laid over `scripts/dac-profiles/ios-export` with `go test -overlay` (one `_test.go`
file in that package's directory, its content from the scratch folder, never committed) read the golden export into an
`export`, built `ids` and `patterns` from its rows as `parity` does (`main_test.go:882-905`), and for each of five names
asserted that `firstHit(name, ids, patterns)` equals the predicted live answer and that `jsonEqual` (`:1605`) holds for
`strictMatch(name, x)` and the predicted strict answer, logging both answers either way. Predicted in writing first;
every answer, from either matcher, as predicted:

| Name | `strictMatch`, predicted and answered | `firstHit`, predicted and answered |
|---|---|---|
| `FiiO Q1 JM98MAX 2` | `{"unknown":"noMatch"}` | `jcally.jm98max` |
| `FiiO Q1 QX13` | `{"known":{"id":"fiio.qx13","scope":"model","tier":"token"}}` | `fiio.qx13` |
| `FiiO Q1 QX13 JM98MAX` | `{"unknown":"ambiguous"}` | `fiio.qx13` |
| `FiiO Q1 Mark II` | `{"unknown":"noMatch"}` | `""` |
| `FiiO Q1  ` (two trailing spaces) | `{"known":{"id":"fiio.q1markii","scope":"model","tier":"exact"}}` | `""` |

The two known answers were predicted as `known("fiio.qx13", "token")` and `known("fiio.q1markii", "exact")`
(`main_test.go:832`), which print as above. The run's `-v` output shows `=== RUN` and `--- PASS` for the test's name,
then `PASS` and the package's `ok`; nothing in it says that no tests ran.

### Red first and the control

One mutation, made in an overlay copy of `lint_test.go` and never in the tracked file: row 1, `kiwiears.ad1`, its
`portNames` `[]string{"AD1x"}` and `"AD1x"` appended to its `matched`; row 2, `fiio.q1markii`, its `portNames`
`[]string{"FiiO Q1x"}`. Each run is the test alone (Runs), and `git diff --exit-code` printed nothing after each. A
diagnostic is a line matching `lint_test.go:[0-9]+:`; a key diagnostic holds `row's keys are` and `want its port names`;
a matched-name diagnostic holds `the strict matcher finds`. Each run was predicted in writing first and judged by text,
row ID, quoted input and count; the line numbers are the copy's, read before its run.

- R1, red first, on `2cfc775d`'s file before C2's edit. Predicted: FAIL, exactly one diagnostic, the key diagnostic
  naming `kiwiears.ad1`, the `Fatalf` stopping the test before row 1's matched check and row 2. Met, with nothing after
  it:
  `lint_test.go:1096: the kiwiears.ad1 row's keys are the legacy patterns [], the tokens [] and the port names ["AD1"], want its port names ["AD1x"] alone`.
- Clean, on the edited file with no overlay. Predicted: PASS. Met; C2 was committed after it.
- R2, on `cb7f6678`'s file. Predicted: FAIL, exactly two diagnostics, both key diagnostics, one naming `kiwiears.ad1`
  and `"AD1x"` and one naming `fiio.q1markii` and `"FiiO Q1x"`, and no line holding `the strict matcher finds`, since
  the `continue` skips that row's matcher checks. Met: R1's line, then
  `lint_test.go:1096: the fiio.q1markii row's keys are the legacy patterns [], the tokens [] and the port names ["FiiO Q1 "], want its port names ["FiiO Q1x"] alone`.
- K1, the control, on `cb7f6678`'s file with that `continue` (`:1097`) also deleted in the copy, the guard's (`:1093`)
  kept. Predicted: FAIL, exactly three diagnostics, R2's two and one matched-name diagnostic holding `"AD1x"`. Met, the
  third between the two key diagnostics:
  `lint_test.go:1100: "AD1x": the strict matcher finds 0 rows by its "", want the kiwiears.ad1 row's by its port name`.
  The `continue` is load-bearing, and C2 stands.

### Runs

Every Go command ran on Go 1.27.5 with the tags `ts_omit_webclient,ts_omit_debugeventbus`, TMPDIR under the scratch
folder and `GOTMPDIR` unset. `GOTOOLCHAIN=go1.27.5 go version` exits 1 here, the go command verifying the toolchain
module against a checksum database `GOSUMDB=off` disables, so the cached go1.27.5 toolchain's own `bin` ran first on the
path with `GOTOOLCHAIN=local`, `go version` answering `go version go1.27.5 linux/amd64`, and `$(go env GOROOT)/bin` was
then put first on the path, so that `go` and `gofmt` are 1.27.5's.

- The matcher check:
  `go test -tags ts_omit_webclient,ts_omit_debugeventbus -overlay <scratch>/c1-overlay.json ./scripts/dac-profiles/ios-export -run '^<the throwaway test>$' -count=1 -v`.
- R1, R2 and K1:
  `go test -tags ts_omit_webclient,ts_omit_debugeventbus -overlay <scratch>/<run>-overlay.json ./internal/player/dacprofile -run '^TestARowWithNoPatternOrTokenIsMatchedByItsExactPortNameAlone$' -count=1 -v`;
  Clean, the same with no overlay.
- C5, on its edit before its commit:
  `go test -tags ts_omit_webclient,ts_omit_debugeventbus ./cmd/bridge -run '^TestTheFpcalcWarmUpSaysWhatTookTheTime$' -count=1 -v`,
  with `-race` and without: the test and its 19 subtests passed each time, and nothing failed.
- Before each commit, after its edit: `python3 scripts/rules-for.py --changed`, and each rules file it names read; for
  C2 and C5, `"$(go env GOROOT)/bin/gofmt" -l` over the file, which printed nothing; for C1, C3, C4 and C6,
  `make docs-check`, which passed.
- This record, staged before its commit: `make docs-check`, and cmd/bridge's three doc guards,
  `go test -tags ts_omit_webclient,ts_omit_debugeventbus ./cmd/bridge -run '^(TestEveryCitedTestNameExists|TestNoDocblockNamesAnotherDeclaration|TestNoBlankKeepers)$' -count=1`;
  both passed.

The gate on this record's commit is in the PR's body: no record holds its own commit's runs.

### Left open

- `internal/player/dacprofile/profiles.json:3082`, `fiio.q1markii`'s `ios:` provenance, still says that a longer name
  holding another row's token reaches that row: "a longer name that holds another row's token to that row (the live
  matcher likewise by that row's legacy pattern)". The binary embeds that file, and this round changes none of it: its
  rows, the export and the pin stayed the same.
- The iOS half (B1321IOS) takes its residual-risk text from the B1340 record's "Residual risk" section as C1 left it,
  cited by that heading at LOWS35's merge commit on main, never from the old sentence.
