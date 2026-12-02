# The B728 B12 PR 4a reading-count experiment

The red-first evidence for the gate tests' wait on a DSD check's reading of the policy
(`internal/player/playback/dsd_check_gate_test.go`, commits `5d52f992` and `15a8e9fe`; the
record is `ops/engineering-log/2026-11/2026-11-30-b728-b12-pr-4a-reading-count--feat-b12-pr4-check-routes.md`).
A check's reading sends its answer before its goroutine returns and gives its count back, so a
count read at a refusal can still hold it. The experiment holds each reading in exactly that
window until the test lets it go, and shows the old tests fail there for the counts predicted
and the new tests pass.

## Files

- `replay.py.txt`: the program, Python 3.8 or later and its standard library alone. It writes
  the overlay (the instruments below), builds the test binaries, runs the cases and checks
  them. It is stored as `.txt` so no build, vet, fmt or build-tag check reads it; Python runs
  it by its path.
- `dsd_check_gate_test.go.txt`: the base test file, `6d122d3f`'s
  `internal/player/playback/dsd_check_gate_test.go` as data, Git blob
  `8aa0cb0dfef56026feebb7fd38aa6e725130b8f7`.

The head side runs the checkout's own `internal/player/playback/dsd_check_gate_test.go` (blob
`3391fc61021cb1a3bddb1d16c8dfba6c7fff66ae`, as at `15a8e9fe`). Both sides build every other
file of the package from the checkout; `dsd_check.go` (blob
`85a52d296602fdb9432c172344d27c51701acae7`) and `backend.go` (blob
`9c8839360bf44f0c328f25294370c30d453497aa`), the two the overlay instruments, and every other
file of the package are as at `6d122d3f` but the test file. The program checks the four blobs
before it builds anything and stops if one differs.

## What the replay needs

- A checkout holding these files, its root the working directory.
- Go 1.27.3: the program runs `go` with `GOTOOLCHAIN=go1.27.3` and `GOPROXY=off`, so the `go`
  on `PATH` must either be go1.27.3 or find that toolchain in the module cache, and the
  modules `go.mod` needs must be in the module cache. With network access, once, in the
  checkout:

  ```text
  GOTOOLCHAIN=go1.27.3 go mod download
  ```

- A host where `make test`, which builds with `-race`, runs.

Everything the program writes is under `.tmp/b12-pr4a-replay/` in the checkout, its own
`TMPDIR` and `GOTMPDIR` among it (`.tmp` is ignored by git).

## The overlay

`go test -overlay` replaces two production files and the test file with instrumented copies and
adds two files; nothing tracked is edited.

- `dsd_check.go`: `readForCheck`'s reading takes a gate of its own just before it sends its
  answer (`handshakeGateFor`, nil unless its case armed the backend) and waits on it just after
  (`handshakeHold`), before its goroutine returns.
- `backend.go`: `Running` and `Stats` call `handshakeSnapshot` after they have read the count;
  `Wait` calls `handshakeWaitRelease` once it has read `b.zero` and `b.live`, and records that it
  returned.
- `zz_handshake.go` (added): the gates. A gate is let go once, by one cause, recorded:
  `snapshot` (a read of the count, under the mode `snapshot`), `wait` (`Wait`, under either
  mode, recording the count it read), `named` (the test's call `handshakeRelease(b)`) or
  `watchdog` (past `handshakeBound`, 10 s). Nothing else lets a reading go.
- `zz_handshake_test.go` (added): `handshakeArmT(t, b)` arms a backend when `BRIDGE_HANDSHAKE`
  names a mode, and the case's cleanup waits for each of its gates, prints a line naming the
  cause (`handshake: <case>: reading <i> let go by <cause> (Wait read <n> counted, returned
  <bool>)`) and fails the case for a reading the watchdog let go, or one `Wait` let go without
  having read it counted or without returning.
- the test file: `publishedBackend` and `checkBackend` call `handshakeArmT`; on the head side
  the four waiting cases' helper calls `handshakeRelease(b)` just before `synctest.Wait()`, its
  named point.

The base side runs with `BRIDGE_HANDSHAKE=snapshot`: a reading is let go by the old test's read
of the count, after that read, or by a `Wait`. The head side runs with `BRIDGE_HANDSHAKE=wait`:
by `Wait` alone, after it has read the count with the reading still counted, which must then
return, or at the named point.

## The commands

```text
python3 -I -B ops/experiments/b12-pr4a/replay.py.txt replay
python3 -I -B ops/experiments/b12-pr4a/replay.py.txt watchdog
```

`replay` runs, for each side, one build and then each case alone:

```text
go test -c -race -tags ts_omit_webclient,ts_omit_debugeventbus -overlay .tmp/b12-pr4a-replay/<side>/overlay.json -o .tmp/b12-pr4a-replay/<side>/playback.test ./internal/player/playback/
cd internal/player/playback && BRIDGE_HANDSHAKE=<mode> ../../../.tmp/b12-pr4a-replay/<side>/playback.test -test.run "^<test>$/^<subtest>$" -test.count=1 -test.v -test.timeout 5m
```

with `GOTOOLCHAIN=go1.27.3`, `GOPROXY=off`, an empty `GOFLAGS`, and `TMPDIR` and `GOTMPDIR`
`.tmp/b12-pr4a-replay/tmp`, the base's `<mode>` `snapshot` and the head's `wait`.

## The 32 cases

Each is run alone. At the base each fails, the binary exiting non-zero, with the predicted
number of failing assertions, each ending in the line shown; at the head each passes, the binary
exiting 0, with no failing assertion. Releases are by cause.

| Case | Base: failing assertion, how many | Base releases | Head releases |
|---|---|---|---|
| `TestTheChecksGateReadsTheDeviceSlot/` `another_key`, `a_token_another_reading_made`, `a_tuple_the_set_plays_the_other_way`, `a_changed_token_beside_a_shut_gate`, `a_changed_token_beside_a_lease`, `a_tuple_the_set_plays_the_other_way_beside_the_fence`, `the_gate_as_it_starts`, `the_gate_shut_withheld`, `the_gate_shut_for_an_output_gone`, `the_gate_shut_for_a_unit_that_changed`, `the_gate_shut_for_a_report_the_engine_did_not_take`, `the_gate_shut_for_a_stale_snapshot`, `the_gate_closed_by_the_tones'_stop`, `a_release_never_confirmed`, `a_choice's_lease`, `a_session's_record`, `the_device's_holder`, `another_check` (18 rows the slot refuses past the reading) | `<row, its underscores spaces>: 1 goroutines and 0 writes counted`, 1 | snapshot 1 | wait 1 |
| `TestTheChecksGateReadsTheDeviceSlot/a_read_side_that_names_no_DAC` | `no DAC: 1 goroutines and 0 writes counted`, 1 | snapshot 1 | wait 1 |
| `TestTheCheckWaitsForAProbeOrAToneAmongTheWaiters/` `a_probe_that_ends`, `a_probe_past_ProbeWait`, `a_tone,_ended_and_past_ToneYield`, `its_request's_end` | `a check waiting for the slot: 2 goroutines counted; want the check's`, 1 | snapshot 1 | named 1 |
| `TestAnEndedRequestAdmitsNothing/as_the_probe_it_waits_for_ends`, `/as_its_wait's_bound_passes` (32 repetitions each) | `<case>: 1 goroutines and 0 writes counted`, 32 | snapshot 32 | wait 32 |
| `TestTheChecksCountIsGivenBackOnEveryWayOut/a_panic_in_its_wait_for_a_probe` | `a check whose wait panicked left 1 goroutines and 0 writes counted`, 1 | snapshot 1 | wait 1 |
| `TestTheChecksCountIsGivenBackOnEveryWayOut/a_refusal,_then_an_admission` (two readings) | `a refused check left 1 goroutines and 0 writes counted`, 1 | snapshot 1, wait 1 | wait 2 |
| `TestAStopBeforeTheSlotIsTakenEndsTheAdmission/while_it_waits_for_the_probe` | `a stop while it waits for the probe: 1 goroutines and 0 writes counted`, 1 | snapshot 1 | wait 1 |
| `TestAStopBeforeTheSlotIsTakenEndsTheAdmission/as_the_probe_it_waits_for_ends` (32 repetitions) | `repetition <n>: a stop ready beside the probe's end: 1 goroutines and 0 writes counted`, 32 | snapshot 32 | wait 32 |
| `TestTheSlotsBoundKeepsTheRefusalsOrder/a_token_another_reading_made_while_it_waits`, `/the_token_it_asked_with` | `<case>: 1 goroutines and 0 writes counted`, 1 | snapshot 1 | wait 1 |
| `TestTheSlotsBoundKeepsTheRefusalsOrder/the_bound_and_the_probe's_end_ready_together` (32 repetitions) | `<case>: 1 goroutines and 0 writes counted`, 32 | snapshot 32 | wait 32 |

The program holds the case names and the predicted assertion suffixes and counts (`CASES`). The
32 cases make 156 case runs (28 run once, four 32 times) and 157 readings,
`a_refusal,_then_an_admission` spawning two: at the base 156 let go by the snapshot and one by
`Wait`; at the head 153 by `Wait`, each having read its reading counted and then returned, and
four at the named points; none by the watchdog.

## Reading the output

`replay` prints each input's blob, the toolchain, each build command and, per case, one line:
`as predicted` or `DIFFERS`, the side, the case, its status, the binary's exit status, its
failing assertions against the prediction, and its releases by cause; then each side's totals
and `replay: as published`, exiting 0, or `DIFFERS`, exiting 1. A case is credited only when
all of these hold: its status and the binary's exit status as predicted, its failing
assertions the predicted count, each ending with the predicted suffix (none at the head), its
releases exactly as the table gives them (a PASS with no release fails), every release by
`Wait` having read a positive count and returned, and no release by the watchdog. The full
output of every case is in `.tmp/b12-pr4a-replay/<side>/cases.log`.

## The watchdog, proven once on purpose

`watchdog` builds the head's overlay with one release point suppressed, the generator's
`suppress` parameter `panic-drain`: the `joinedWithin` of
`TestTheChecksCountIsGivenBackOnEveryWayOut/a_panic_in_its_wait_for_a_probe` is removed, so
nothing lets that case's reading go. The case is outside any synctest bubble, so the 10 s bound
is real time. It invokes the binary directly and checks the binary's exit status, the
diagnostic and the case's FAIL line. At its bound the watchdog records its cause and closes the
gate, which lets the held reading go, so its goroutine returns and the run can end; the case's
cleanup, which waits on that gate, then reads the cause and fails the case, so its FAIL line and
the non-zero exit come before the process exits. The run earns no red-first credit. As run:

```text
$ BRIDGE_HANDSHAKE=wait .tmp/b12-pr4a-replay/head-panic-drain/playback.test -test.run '^TestTheChecksCountIsGivenBackOnEveryWayOut$/^a_panic_in_its_wait_for_a_probe$' -test.count=1 -test.v -test.timeout 5m
exit status: 1
diagnostic: zz_handshake_test.go:28: handshake: reading 0 held past the watchdog's 10s bound, never released
FAIL line: --- FAIL: TestTheChecksCountIsGivenBackOnEveryWayOut/a_panic_in_its_wait_for_a_probe (10.03s)
releases: watchdog
watchdog: expired, the case failed and the binary exited non-zero
```

## As published

From a fresh `git worktree` of `1ab4d774`, the commit that published this recipe, on go1.27.3,
linux/amd64, with the module cache already filled: `replay` printed each of the 64 case lines
`as predicted` and

```text
base releases: 157 in 156 case runs, {'snapshot': 156, 'wait': 1} (as predicted)
head releases: 157 in 156 case runs, {'named': 4, 'wait': 153} (as predicted)
replay: as published
```

exiting 0, with no release by the watchdog in either side's `cases.log`; `watchdog` printed the
lines above and exited 0.

Up to `6729a054` nothing kept the four inputs' line ends: a checkout made with
`core.autocrlf=true` (Git for Windows' default) wrote them with CRLF, and both commands stopped
at their check of the blobs, before any build. The commit after `6729a054` names this folder and
the three package files in `.gitattributes` (`text eol=lf`), which changes none of their bytes,
so from it on every checkout holds the blobs above, whatever its `core.autocrlf`.
