## 2026-12-11 — B1049: the fpcalc stand-in's warm-up names what took the time

Branch `fix/b1049-fpcalc-warmup`, from main `b181e329c50734414257341e2b83831a1a13ffe4` (#1671).
Commits: `598127d7`, the cases, red first; `315a641f`, the change; this record's. Test files alone
(`cmd/bridge/fingerprint_fpcalc_timeout_test.go`, `cmd/bridge/fingerprint_fpcalc_warmup_test.go`): no
production line changes. Runs: Linux x86_64 (Ubuntu 26.04), Go 1.27.5 by its toolchain's own `bin` on
the path, tags `ts_omit_webclient,ts_omit_debugeventbus`, TMPDIR on disk.

### What failed

`TestAHungFpcalcDoesNotHoldTheSweep` failed twice on windows-latest in its warm-up, "fpcalc stand-in did
not start: exit status 1": gate run 46003278454 attempt 2 (the test at 52.22 s) and run 48635217315
attempt 1 (20.26 s). That is 2 of 382 gate runs since 2026-11-26; 50 of 50 runs were green on Linux under
load.

### Premises, at b181e329

1. The warm-up (`fingerprint_fpcalc_timeout_test.go:238-255` there) ran `fpcalc warm.flac` under 20 s
   (`:244`) and read any expired context as "did not start" (`:248-250`), whatever `Run` returned. An
   error that is no exit status failed (`:251-254`); every exit passed, 0 included. In Go 1.27.5's
   `os/exec/exec.go`:
   - `CommandContext` cancels by `Process.Kill` (`:495-505`);
   - `Start` returns the context's error, with no process, where the context ended first (`:713-719`);
   - `os.StartProcess` runs synchronously (`:744`), and the watcher starts only after it returns
     (`:791-795`);
   - `Wait` prefers the process's exit to the watcher's error (`:944-959`).

   On Windows `Kill` is `TerminateProcess(h, 1)` (`os/exec_windows.go:73`). So both sightings had an
   expired context when it was asked after `Run`, and exit 1 names neither what killed the stand-in nor
   what held it. A start that blocked in `CreateProcess` past the deadline and was killed as `Start`
   returned reads the same as a stand-in killed at the deadline.
2. The dispatch is `TestMain`'s first statement (`hashcost_test.go:65`, `:69-71`), and
   `runFpcalcStandIn`'s default case answers `warm.flac` with 2 at once (`:94-96`). cmd/bridge has no
   `init` function; its package-level initialisers are regexp compiles, errors and closures. Measured on
   this host with `GODEBUG=inittrace=1` (the `-race` figures in brackets):
   - cmd/bridge's own init takes 0.85 ms (6.9 ms);
   - all 383 packages' inits take 6.9 ms together (27 ms);
   - the stand-in answers `warm.flac` in 9-10.6 ms from its start (34-40 ms).

   Nothing in initialisation takes seconds here.
3. On Windows `standintest.Install` always copies (`internal/standintest/standintest.go:31-32`,
   `copyFile` at `:37-55`). cmd/bridge's test binary, built with the gate's tags:
   - windows/amd64, the windows-latest leg's own build (no `-race`): 101,480,448 bytes;
   - linux/amd64: 102,714,902 bytes, and 136,376,068 with `-race`.

   This host copies the Linux binary in about 32 ms. What Windows takes is for the new report to say.
4. `standintest.Install` has two direct callers:
   - `installFpcalcStandIn` (`fingerprint_fpcalc_timeout_test.go`);
   - `standInToolsScripted` (`internal/transcode/standin_tool_test.go:82`), reached through
     `standInsWriting`.

   The first starts that run under a bound are this warm-up (20 s) and `installWarmFpcalcStandIn`'s
   `fpcalc -version` (2 min, `fingerprint_live_switch_test.go:124`).
   `TestBridgeFingerprintFollowsItsSwitchFromItsFirstRead` installs and starts nothing (`:350`).
   transcode's four tests start their sox and ffprobe copies through `transcode.Run`, on
   `context.Background()` or under the pool's per-job timeout. On Windows each subtest gets a fresh
   copy, with no short bound on its start. So the fix stays in cmd/bridge, and `standintest` is
   unchanged.

### The change

- `fpcalcWarmUp.run` is the warm-up. It returns an error, and `warmFpcalcStandIn` is its `Fatalf`
  wrapper. It looks `fpcalc` up with `exec.LookPath`, and times the lookup and `Start` apart from
  `Wait`. The first matching outcome wins:
  - exit 2 with the dispatch's marker passes;
  - no process is "did not start", a context that ended before `Start` included;
  - a marker it could not check is an outcome of its own, and so is a stand-in that could not write it
    (exit 3);
  - an ended context is "reached its dispatch and was still running" with the marker, and "had not
    reached its dispatch" without it. The failure names the context's cause, and says so where the
    start alone outlasted the bound;
  - anything else names its exit: 0, another code, or 2 without the marker.
- Every failure, and the line a pass logs (`t.Logf`), carries `[elapsed E (start S, wait W), bound B,
  marker present|absent when checked|not checked, install I]`. A marker that is present shows a
  dispatch, not a dispatch within the bound.
- The stand-in writes the marker at the top of its warm-up dispatch, where `FPCALC_STANDIN_WARM_MARKER`
  names one, a fresh path for each start. It reads its mode (`FPCALC_STANDIN_WARM`) and its ready file
  (`FPCALC_STANDIN_WARM_READY`) only for the exact one-argument invocation `fpcalc warm.flac`. The
  warm-up passes all three in its command's own `Env`, never through `t.Setenv`.
- `acoustid.Compute` passes `-json -length <n>` and the path (`internal/acoustid/fpcalc.go:205`), and
  its child inherits the environment. A subtest runs it with all three variables inherited: no run
  answers as the warm-up.
- The bound is 90 s. The slower sighting failed 52 s into its test against 20 s: the copy is a new
  97 MiB executable, which Windows scans as it first starts, and exec cannot end a start before
  `CreateProcess` returns.
  - The bound waits on the operating system before the per-file budget (5 s) and the sweep's 15 s
    bound start. Both are unchanged, and so are the hang and next cases.
  - It bounds nothing the test asserts: a start that ends at it says on which side of its dispatch it
    was.
  - As the stand-in rule in `.claude/rules/build-ci-tests.md` (B617) asks: the bound is the test's own,
    the production bound is untouched, one copy serves each test, and a failed start fails by its own
    name before anything the test asserts.
  - The legs' package timeout is 30 m (`gate.yml:754`, and `test-shard.sh:79` with cmd/bridge sharded
    four ways). cmd/bridge took 714-1,167 s on windows-latest (`gate.yml:736-740`), so 70 s more on a
    failing start fits.
- windows-latest's native leg runs `go test` without `-v` (`gate.yml:753-754`), so a pass's line is
  printed only under `-v`. A failure's fields are always printed.

### Red first

At `598127d7`: the cases over b181e329's verdicts, with the helper error-returning and its bound and
mode the caller's. Run with `-count=1 -v`; every result as predicted in writing:

- it reached its dispatch and held: does not say "reached its dispatch and was still running", and
  carries none of the four fields: "fpcalc stand-in did not start: signal: killed";
- it held before its dispatch: does not say "had not reached its dispatch", no fields, the same text;
- it exited 1, it exited 0, it exited 2 without the marker: "the warm-up passed";
- it did not start (PATH empty): no "did not start", and no fields: "fpcalc stand-in: exec: "fpcalc":
  executable file not found in $PATH";
- the stand-in's answer passes (the preservation case), and so do Compute's runs and
  `TestAHungFpcalcDoesNotHoldTheSweep`.

No case races a first start:
- a held case ends the warm-up's context itself, once the stand-in has written its ready file;
- in the held-after-dispatch mode that file comes after the marker's point;
- each held case runs under a 2-minute watchdog and a 3-minute bound.

The change added three subtests: a pass logs what it took; the stand-in could not write its marker;
the context ended before the start.

### Controls

Run on `315a641f`. Each was predicted in writing first, applied uncommitted and restored from memory,
and `git diff --exit-code` was clean after it. Every red came from its assertion, in milliseconds:

- K1, the marker write removed:
  - the held-after-dispatch case reads "had not reached its dispatch", with marker "absent when
    checked";
  - exited 1 and exited 0 fail on the marker;
  - the answer's case, the pass's log and the marker-write case read "exited 2 without the marker";
  - `TestAHungFpcalcDoesNotHoldTheSweep` fails at its warm-up;
  - the other four subtests pass.
- K2, the exit-code check removed (`answered := true`): held-after-dispatch, exited 1 and exited 0
  "passed"; the rest pass.
- K3, the context asked before the start (b181e329's order): the context that ended before the start
  reads "had not reached its dispatch"; the rest pass.

### Runs

On `315a641f`:
- the cases and `TestAHungFpcalcDoesNotHoldTheSweep` at `-count=20`: 20 of 20 for each of the 13
  leaves, with and without `-race` (103 s and 111 s);
- cmd/bridge's four source guards;
- vet for linux, windows and darwin.

The pre-merge gate ran on this record's commit, and its results are in the PR's body: no record holds
its own commit's runs.

### Still open

- windows-latest's result comes from CI on the PR.
- A pass's timings reach the windows-latest log only under `-v`; a failure prints them.
- Two outcomes have no case, because neither can be made here without a seam:
  - the note that the start alone outlasted the bound, which needs a `CreateProcess` that blocks;
  - the marker check that failed, which needs a `Stat` that fails otherwise than "not found".
