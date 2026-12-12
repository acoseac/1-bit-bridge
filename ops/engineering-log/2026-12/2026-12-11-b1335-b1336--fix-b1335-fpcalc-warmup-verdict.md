## 2026-12-11 — B1335 and B1336: one warm-up verdict on every platform, a precheck that says how it ended, corrections in three records

Branch `fix/b1335-fpcalc-warmup-verdict`, from main `b8c3b7b8cb879f6a9fc7a0a5dd83da33b1446832` (#1673). Commits:
`42c866f1`, B1335, the cases and the change; `342751b0`, B1336, two records corrected in place, five corrections; this record's. Test files
and records alone: no production line changes, and `internal/standintest`, the stand-in's modes and exits, and every bound
and timing B1049 set are as they were. Runs: Linux x86_64 (Ubuntu 26.04), Go 1.27.5 by its toolchain's own `bin` first on
the path with `GOTOOLCHAIN=local`, tags `ts_omit_webclient,ts_omit_debugeventbus`, TMPDIR on disk.

### Premises, at `b8c3b7b8`

B1335's items 1 to 7 hold, each read at `b8c3b7b8`. Item 8 did not: both rules texts said "not established" before B1049
merged, and only its record's bullet said otherwise (A8 below). In Go 1.27.5's source:
- Windows' `wait` releases the handle once a wait succeeds, `p.doRelease(statusReleased)` (`os/exec_windows.go:48-50`),
  and `signal` answers a released handle with a bare `syscall.EINVAL` (`:60-61`), which `Kill` reaches
  (`os/exec.go:337-338`, `os/exec_posix.go:76-77`, `os/exec.go:352-353`); a `DuplicateHandle` or `TerminateProcess` that
  fails comes back wrapped in `*os.SyscallError` (`os/exec_windows.go:67-70`, `:73-74`). So A2's Windows clause stands.
- exec's watcher (`os/exec/exec.go:807-833`) calls `Cancel` at `:816`: a nil answer makes its error the context's
  (`:816-820`), one wrapping `os.ErrProcessDone` injects none (`:821-824`), and any other is wrapped as "exec: canceling
  Cmd" (`:825-830`, `:136-138`).
- `Wait` records `ProcessState` (`:948`) before the watcher's error replaces a nil answer (`:957-959`), and before a copying
  goroutine's error does (`:962-967`): an exit 0 recorded can come back as an error.

### B1335 (`42c866f1`)

- **The precheck's start (A1).** `installWarmFpcalcStandIn` runs `fpcalc -version` by `exec.LookPath`'s answer and hands
  what it saw to `fpcalcPrecheckVerdict` (`fingerprint_live_switch_test.go`), which does no I/O: nil only where a process
  started, the context had not ended by the verdict, Run answered nil and the exit, read as `warmExitCode` reads it, was 0
  with "fpcalc version" in the output. Otherwise, after "fpcalc precheck:", the elapsed time and the bound (`warmDur`), the
  first of: "it did not start: <err>"; "its bound had passed by the verdict", with the cause, Run's answer and the exit;
  "it exited <n>; Run answered <err>", or "it ended without an exit code: <err>"; "it exited 0 without the banner"; "it
  exited 0 but Run answered: <err>". The output follows each but the first. The docblock gives a slow first start no
  cause: "for a cause not established (backlog B1049)", as B617's rule line says.
  `TestTheStandInsVersionStartSaysWhichOutcome` is its table, seven rows, none saying "did not answer".
- **A kill answered after Wait (A2).** `warmKillFoundItFinished(goos, answer, recorded)`: `os.ErrProcessDone`, or on
  Windows a bare `syscall.EINVAL` (`==`, never `errors.Is`) with a state recorded. The verdict passes `runtime.GOOS` and
  `cmd.ProcessState != nil`. `TestWhichKillAnswersMeanTheProcessHadFinished` holds its seven rows on any host. The kill
  after exit 1 requires `os.ErrProcessDone` off Windows and the bare EINVAL there, and expects one text everywhere.
- **The exit from the state (A3).** `warmExitCode(state, waitErr)` reads `ProcessState.ExitCode()` where a state was
  recorded and Wait's answer only where none was; `run` reads the state only where `cmd != nil`; `warmExited` switches on
  the code. `afterWait` is `func(*exec.Cmd, error) error`, its answer the one the verdict reads. The new case returns
  `fmt.Errorf("exec: canceling Cmd: %w", syscall.EINVAL)` in place of an exit 0's nil itself: exec gives that answer only
  where its watcher runs `Cancel` between the child's exit and Wait collecting it, an order no seam outside `os/exec` can
  force.
- **A marker check that failed (A4).** A seam, `statMarker`; the check no longer ends the verdict. In the kill-nil and
  kill-failed branches `warmMarkerWords` says "its marker could not be checked: <err>" in the marker's place; in the other
  two, "; its marker could not be checked: <err>" follows the exit's words, before the context clause. A marker not
  checked is never "absent when checked".
- **One pass rule (A5).** Exit 2 from the state, the marker present and the context not ended by the verdict, whatever a
  kill request answered. An exit 2 reads "it answered 2 with its marker", "it exited 2 without the marker" or, its check
  failed, "it exited 2". A seam, `killProcess`, lets a case's kill request answer nil: with it the answer passes while the
  context lives, and fails in the kill-nil words once the context ends.
- **Held cases (A6).** `requireWarmFailure` answers the start, wait and elapsed time it read, and both held cases require a
  wait above zero. `run` calls a seam, `onStarted`, once it stamps the start; `runHeldWarmUp` stops the stand-in once it has
  seen the ready file and `onStarted`, then 20 ms later by a timer, past a step of Windows' clock.
- **The rename (A7).** "it held before its dispatch" is now "it held before writing its marker"; B1049's record keeps the
  old name where it records runs made under it.
- **The rule clause.** B1049's line in `.claude/rules/build-ci-tests.md` (`:181`, 777 bytes, no long form) gains "and a
  context that had not ended by the verdict, whatever a kill request answered" and "the exit `ProcessState` records": 892
  bytes.

### Red first

The cases were written over today's verdicts, the seams in place and every new function carrying today's behaviour (the
precheck's folded condition and message, `errors.Is(answer, os.ErrProcessDone)`, `warmExitCode` ignoring the state, a
failed marker check ending the verdict, the pass condition with its kill term), and run once without `-race`. Every result
was as predicted in writing:
- the precheck table: "it answered" passed; each of the six failure rows failed on exactly four assertions, its outcome's
  words, "elapsed 1.235s" and "bound 2m0s" absent, and "did not answer" present;
- the kill table: one row, windows, EINVAL, state recorded;
- the warm-up: 4 of its 18 subtests failed: the state ("it ended without an exit code: exec: canceling Cmd: invalid
  argument"), the marker check (the check's words alone), the answer whose context ended ("the warm-up passed") and the
  live kill-nil ("its kill request returned nil; Wait: exit status 2; its dispatch marker was present"). The held cases'
  wait and the kill after exit 1 passed, as predicted: the report is right here, and Linux answers `os.ErrProcessDone`;
- `TestAHungFpcalcDoesNotHoldTheSweep` and `TestBridgeFingerprintFollowsItsSwitchWhileItRuns` passed.

The copies as run, sha256:
- `fingerprint_fpcalc_timeout_test.go`: `dabef88d3b32bbf70a7bd632b2d7415f696aacb8c4b5eff1af91c51653484d87`;
- `fingerprint_fpcalc_warmup_test.go`: `65409a2c0d9ef4d2a0d3eb72a85f406dbbe2fcd507af289f129ec042358ed065`;
- `fingerprint_live_switch_test.go`: `38c6dc45c97fbbcb2d51f1a348355bd2c96da6cb6f4e7edf1e590b86805fbafd`.

The change's first run failed one row, the precheck's "it exited 1": its outcome named the code alone, and the row requires
Run's answer. It now names it; then 35 PASS lines and no FAIL.

### Controls

On `42c866f1`, each predicted in writing first, the mutation in an overlay copy (`go test -overlay`) so that no tracked
file changed, and `git diff --exit-code` clean after each. Each red came from its assertion, each run in about 20 s:
- K1, A1's context clause removed: the two bound rows, the answered one "passed" and the killed one without "its bound had
  passed by the verdict".
- K2, A2's state term removed: windows, EINVAL, not recorded.
- K3, its OS term removed: linux, EINVAL, recorded.
- K4, `warmExitCode` ignoring the state: the state's subtest alone.
- K5, a failed marker check ending the verdict: the marker check's subtest alone.
- K6, `!(requested && killErr == nil)` in place of the context's term: the answer whose context ended, and the live
  kill-nil subtest. The brief's table names the first alone; the second, added for K6b, carries the same kill term, so it
  was predicted red here too.
- K6b, the kill term beside the context's: the live kill-nil subtest alone.
- K7, the wait reported as zero: the two held cases, on the wait alone.
- K8, "Run's error is nil" dropped from A1's pass: the copy-error row alone.
- K9, `errors.Is(answer, syscall.EINVAL)` in A2's Windows term: the wrapped-EINVAL row alone.

Every other leaf of the five tests passed in each.

### Runs

On `42c866f1`: the five tests, `-count=1 -v` (35 PASS lines); cmd/bridge's four source guards; vet of cmd/bridge for
linux, windows and darwin. The gate on this record's commit is in the PR's body: no record holds its own commit's runs.

### B1336, two records corrected in place, five corrections (`342751b0`)

Each original as it read at `b8c3b7b8`, line counts by `git diff -w --numstat`.
- LOWS31's record, 2 lines in, 2 out. `:86`, "Now `:323-327`: it holds for", and `:172`, "the B1321 record's words
  (`:235`).". Both cites held at `b181e329`, where `git show` prints B1283's retry-boundary passage at 323-327 and B1321's
  FC4 sentence at 235, and #1673 moved them to `:323-330` and `:241`. Each now says "at `b181e329`".
- #1673's record, 8 lines in, 3 out.
  - `:76`, "18 lines in, 10 out).": `git diff --numstat b8c3b7b8^ b8c3b7b8` over LOWS31's record prints 18 and 10, so the
    count now names `b8c3b7b8`, the squash that brought those edits.
  - `:91`, "and the reservations test above holds a legacy tee to `engine.ReservationBackend`.": its `legacy` subtest
    (`cmd/bridge/output_play_reservations_test.go:56-61`) passes where the tee does not assert as
    `engine.ReservationBackend` and fails only on one that does and opts in (`:58`); it checks that a legacy backend
    never opts in, and the `opt_in` case (`:31-55`, its check `:48-49`) is the forwarding evidence. The sentence now says
    so.
  - `:15`, "R1's tally (`:174-176`) says nothing of what it counts;": the tally named the resolver test's rows and both
    failing groups, six type-term rows and three diagnostic rows (9 FAIL, 6 PASS); its "rows 1-4" were five shape rows
    (LOWS31's `:35-37`), so it named four of the five that passed. It now says so.

### A8, B1049's record (0 lines in, 2 out)

Under its "Left for a backlog item, changed nowhere here", `:253-254` read:

> - B617's stand-in bullet in `.claude/rules/build-ci-tests.md` and the B349 bullet in
>   `.claude/rules/enrichment.md` say the same of the copy's first start.

Both had changed before B1049 merged: `build-ci-tests.md:180` reads "(the cause is not established: in the one failing job
whose log B1049 could read, ...)", and `enrichment.md:330-332` reads "which can be slow on Windows for a reason not yet
established (B1049)". The bullet is gone; nothing else of B1335's item 8 was in scope.

### Not done

- The kill branches still print Wait's answer as it is.
- The precheck's failures are pinned only through `fpcalcPrecheckVerdict`: no stand-in mode answers `-version` otherwise,
  because the real probe runs that same invocation.
- The Windows EINVAL path runs only on windows-latest.
- The note that the start alone outlasted the bound still has no case.
