## 2026-12-11 — B1345: B1335's carried Lows, the warm-up verdicts' diagnostics and coverage, and one rules line

Branch `fix/b1345-fpcalc-warmup-lows`, from main `12b5632f390743c7915f4508243871963e5505c5` (#1680), nothing merged: the
worktree has no remote, and its `main` was that commit. Commits: `b8603d08`, the new and changed cases, red first;
`8841b34f`, the two verdicts' change and the delay's comment; this record's, with the rules line. Test files and records
alone; `internal/standintest` and every bound and timing are as they were. Runs: Linux x86_64 (Ubuntu 26.04), Go 1.27.5
by its toolchain's own `bin` first on the path, `GOTOOLCHAIN=local`, tags `ts_omit_webclient,ts_omit_debugeventbus`.

### Premises, at `12b5632f`

B1340's squash changed none of the files read here, so each holds at `e07c410a` (#1675, B1335's) as well.
1. Holds: the precheck's exit 0 without the banner dropped Run's error, and no row had the shape that reaches that
   branch with a Run error: a process that started, its bound not passed by the verdict, exit 0, a Run error, no banner;
   the rows "it did not start", "its bound passed after it was killed" and "it exited 1" had a Run error and no banner.
2. Holds, at `fingerprint_live_switch_test.go:176-177`: no row reached `case exit < 0`, and the two bound rows pinned
   neither "no exit code" nor "exit 0".
3. Holds: no subtest reached `warmExited`'s fallback, an exit 2 whose marker was not checked.
4. Holds: the state subtest passed with `afterWait`'s answer dropped, since `warmExited(0, ...)` printed no Wait answer.
5. Holds: B1049's line in `.claude/rules/build-ci-tests.md` (`:181`, no long form) said a failure names Wait's answer
   and the exit recorded, where the kill-nil and kill-failed branches print Wait's answer and never the exit, and
   `warmExited` printed Wait's answer only below 0.
6. The miscount holds (B1336's section of the B1335 record lists five corrections in two records under "three records
   corrected in place"), but the item's check did not: `git show --stat 12b5632f -- ops/engineering-log` lists one
   file, B1340's new record, where it expects LOWS31's, B1049's and LOWS32's records and the B1335 record; `342751b0`'s
   lists LOWS31's and LOWS32's, as expected, and `e07c410a`'s the four. By the item's stop, the record is unchanged.
7. Holds: the ready file and `onStarted` already put the held cases' stop after the stand-in's start, and the docblock
   gave the 20 ms timer only as "past a step of Windows' clock".

### The change (`8841b34f`)

- **The precheck (items 1 and 2).** An exit 0 without the banner adds "; Run answered: <err>" where Run answered an
  error, and the docblock says so. `TestTheStandInsVersionStartSaysWhichOutcome` gains a `rejects` field its loop
  checks, "Run answered" on "it exited 0 without the banner" (Run answered nil), and the rows "it exited 0 with a copy
  error and no banner" and "it ended without an exit code", the one row to reach `case exit < 0`; the two bound rows
  now require the whole outcome, "no exit code" and "exit 0" included. Nine rows.
- **The warm-up (items 3 and 4).** `warmExited`'s exit 0 adds "; Wait answered: <err>" where Wait returned an error,
  and its docblock says so. In `TestTheFpcalcWarmUpSaysWhatTookTheTime`, the state subtest binds the error its
  `afterWait` returns as `answer` and requires that clause with `answer.Error()`; the row "it exited 0" (Wait answered
  nil) rejects "Wait answered" through a `rejects` field of its own; and "it exited 2 and its marker check failed"
  reaches the fallback, "it exited 2; its marker could not be checked: <err>", rejecting the marker's other words, a
  kill request and an ended context.
- **The delay (item 7).** Comment only, at the timer and in `runHeldWarmUp`'s docblock: the timer orders nothing; the
  20 ms keeps above zero the wait the held cases require, which the report rounds to the millisecond, where two readings
  of Windows' clock can be a whole step apart, about 15.6 ms, or the same; a clock step is no event a case can wait for.
- **The rules line (item 5, this record's commit).** B1049's line now says: for a stand-in that started, the kill
  request's answer; where that request returned nil or failed, Wait's answer; otherwise the exit `ProcessState`
  records, with Wait's answer beside no exit code or beside an exit 0 when Wait returned an error; what the marker
  shows; and the context's cause (892 bytes, now 1063). Each clause was read against `run` at `8841b34f`
  (`fingerprint_fpcalc_timeout_test.go:460-472`), `warmExited` and the report, which names the marker in every failure.
  LOWS35's note: that reading of `run` and `warmExited` missed two answers, `warmExited`'s exit 3, said without its
  code, and the exit read from Wait's answer where no state was recorded; the line names both since LOWS35 (its record).

### Red first (`b8603d08`)

Run once without `-race` over `12b5632f`'s verdicts (the six tests below, `-count=1 -v`), on the files `b8603d08`
holds (sha256 checked): 36 leaves, 34 PASS and 2 FAIL, each as predicted in writing; the four source guards passed.
- "it exited 0 with a copy error and no banner" failed on exactly its two assertions, both "the failure does not say":
  its whole clause and the copy error's words. The state subtest failed on its clause alone.
- "it exited 0 without the banner" and "it exited 0", each with its rejection, "it ended without an exit code", the two
  bound rows and "it exited 2 and its marker check failed" passed, as predicted: they pin code that was right, and
  the controls below turn each red but the killed bound row.

### Controls

On `8841b34f`, each predicted in writing first, the mutation in an overlay copy (`go test -overlay`) so that no tracked
file changed, and `git diff --exit-code` clean after each. K1 to K4b ran the six tests, `-count=1 -v` without `-race`;
each turned one leaf red by its own assertion, and the other 35 passed:
- K1, item 1's append removed: the copy-error row without the banner, on its two assertions.
- K1b, that append made unconditional: "it exited 0 without the banner", on its rejection (`Run answered: <nil>`).
- K2, `case exit < 0` deleted: "it ended without an exit code", on its clause (its verdict kept the error's words).
- K2b, the exit's words always "no exit code": "its bound passed after it answered", on its clause.
- K3, the fallback saying `it exited %d without the marker`: "it exited 2 and its marker check failed", on its clause
  and on its rejection of "without the marker".
- K4, `afterWait`'s answer not assigned: the state subtest, on its clause.
- K4b, item 4's append made unconditional: "it exited 0", on its rejection (`Wait answered: <nil>`).
- K7, the timer deleted and the two held cases run alone under `-count=10`: 20 of 20 passed. Ten runs show only what
  those runs did; they do not show that the timer orders nothing, which rests on the ready file and `onStarted`.

### Runs

On `8841b34f`: `TestTheStandInsVersionStartSaysWhichOutcome`, `TestTheFpcalcWarmUpSaysWhatTookTheTime`,
`TestWhichKillAnswersMeanTheProcessHadFinished`, `TestAHungFpcalcDoesNotHoldTheSweep`,
`TestBridgeFingerprintFollowsItsSwitchWhileItRuns` and `TestBridgeFingerprintFollowsItsSwitchFromItsFirstRead`,
`-count=1 -v`: 36 PASS leaves and no FAIL, without `-race` and with it; cmd/bridge's four source guards; Go 1.27.5's
`gofmt -l` over the three files, clean; vet of cmd/bridge for windows and darwin, and its Windows test binary compiled.
Windows is compile-only here: CI's windows-latest leg runs these cases, and item 4's text there is built from
`answer.Error()`. The gate on this record's commit is in the PR's body: no record holds its own commit's runs.

### Not done

- The kill-nil and kill-failed branches print Wait's answer and not the recorded exit, so the rule text was aligned to
  the output rather than the output to the text.
- The B1335 record's counts (`:1`, `:4`, `:109`) stand: item 6 stopped at its check (premise 6).
