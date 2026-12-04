## 2026-11-30 — B728 B12 PR 4a: the check's gate tests wait for its reading's count

Branch `feat/b12-pr4-check-routes` (PR #1564), head `6d122d3f` before this entry's commits: the
tests, `5d52f992` and `15a8e9fe`, `9a733815`, which added it beside the rule's words, and those
that correct it and publish its experiment. CI's gate on the PR's merge ref (`6d122d3f` with
main's `230e2cbf`; run 46320472764, job `test -race (rest)`) failed six assertions in five
subtests of `internal/player/playback/dsd_check_gate_test.go`. Five were a count read right
after a refused check, each "N goroutines and 0 writes counted": `TestTheChecksGateReadsTheDeviceSlot/the_gate_shut_for_an_output_gone`,
`TestTheCheckWaitsForAProbeOrAToneAmongTheWaiters/a_probe_past_ProbeWait`, both repetition
cases of `TestAnEndedRequestAdmitsNothing` and one of
`TestAStopBeforeTheSlotIsTakenEndsTheAdmission` (its repetition 14). The sixth, in
`a_probe_past_ProbeWait`, which failed twice, came before any answer: it counted two goroutines
while that check still waited for the slot, where the check's one was wanted. Each had passed in
the runs made before.

### The cause

`Check` counts its admission before its reading of the policy (`checkEnter`) and gives that
count back in a defer before its caller receives a refusal (`dsd_check.go:247-252`). The reading
runs on a goroutine of the backend's (`readForCheck`, `dsd_check.go:385-388`), which sends its
answer on a buffered channel and then returns, and `spawn` counts a goroutine until it has
returned (`backend.go:816`; `counted`'s deferred step, `:840`). So the admission can take the
answer, refuse and return, and its caller read `Running`, while the reading's goroutine is
between its send and its count's return. Under the race detector's load on CI's runner that
window was open at five refusals and, once, while a check still waited for the slot. It is the
window the entry of 2026-11-24 named
(`ops/engineering-log/2026-11/2026-11-24-b728-b12-pr-4a-cancelled-refusal--feat-b12-pr4-check-routes.md:81`,
backlog B1067).

The backend is right and the tests were not. The reading's count may outlive the answer by
design, above all when a request's end or a stop wins while the reading is held: the admission
answers at once and the reading goes on, counted, which the held-reading case of
`TestAnEndedRequestAdmitsNothing` requires at the answer and still does. Nothing in production
reads the count at a refusal: serve's stop waits with `Backend.Wait`
(`cmd/bridge/serve_player.go:909`) and reads `Running` only in `stillRunning` (`:1012-1017`),
once that wait has given up, and the routes that will call `Check` are PR 4b's. So the backend
stays as it is.

### The change, `5d52f992`

- `slotAsIs` reads the slot, the record, the waiters and the writes at the refusal, as before,
  and then drains the count through `Backend.Wait` (`joinedWithin`), which waits on the count's
  own zero channel, with no sleep and no poll; so do the counts after a wait's panic and after
  a changed DAC's refusal (`TestTheChecksCountIsGivenBackOnEveryWayOut`). Every caller of
  `slotAsIs` takes the drain, `TestTheSlotsBoundKeepsTheRefusalsOrder`'s three cases among them,
  whose bound case had the same window (one failure in 100 runs, recorded on 2026-11-24).
- The count of a check waiting for the slot cannot drain to zero, since the check is counted
  itself, and a count read as one or more would pass on the reading's alone. The four cases of
  `TestTheCheckWaitsForAProbeOrAToneAmongTheWaiters` run in a `testing/synctest` bubble, as
  cmd/bridge's and internal/mpd's tests use it, and read the count once `synctest.Wait` has
  returned: every other goroutine of the bubble is then durably blocked, the check in its
  select on the probe's or the tone's channel, its bound's and its stop signal, all made in the
  bubble (a nil `Done` is left out of that test, `runtime/select.go`), and the reading's
  goroutine, which blocks on nothing after its send, has returned. The probe or the tone still
  holds the slot and the bound has not fired, so the count is the check's own one.
- The drain still fails a refusal that keeps its count: with `Check`'s deferred `leave` removed
  by an overlay, `Wait` answered "1 goroutines still run" in each case sampled, the bubbled one
  at once on the bubble's clock and the others at the 10 s bound.
- `15a8e9fe`: where the fixture refuses before any reading can be spawned, nothing is counted at
  the refusal itself, read before the drain (`unread`): the three refusals `Check` makes before
  it counts anything (the gate table's rows say which), both requests ended before `Check`, and
  a new case, a live request whose stop signal is closed before `Check`, refused `stop`. The
  request ended during its reading reads the backend twice, changing nothing: at the refusal,
  the tone in the slot, no record, check or waiter and the reading alone counted; then, the
  reading let go and joined, the same with nothing counted, the tone cleared only after.

### The rule

`.claude/rules/output.md`'s line for PR 4a and its long form say what holds as a refusal is
answered: the admission's count is given back, and its reading's is held until that reading
returns, which `Backend.Wait` waits for; and they say not to take a refusal's answer for its
reading's return.

### Runs

On go1.27.3, under `-race`, the release tags, `TMPDIR` and `GOTMPDIR` under the worktree's `.tmp`.

- The window forced by a handshake, an overlay that edits nothing tracked: each reading on a
  backend its case armed gets a gate of its own before its send and is held there, before its
  goroutine returns, until the test lets it go, by no other release: at `6d122d3f`'s tests by
  the count's read (`Running` or `Stats` after the read, or `Wait`); at the head by `Wait`
  alone, once it has read `b.zero` and `b.live`, after which it must return, and in the four
  waiting cases at a named point just before `synctest.Wait`. A watchdog lets a reading go past
  10 s and fails its case by name. The 32 cases that read the count after a reading, predicted
  before the run and each run alone by its pattern, at `6d122d3f`'s tests each failed for its
  predicted count and nothing else: "1 goroutines and 0 writes counted" once in 24 cases (19 of
  `TestTheChecksGateReadsTheDeviceSlot`, both of `TestTheChecksCountIsGivenBackOnEveryWayOut`,
  and three single cases of `TestAStopBeforeTheSlotIsTakenEndsTheAdmission` and
  `TestTheSlotsBoundKeepsTheRefusalsOrder`) and at all 32 repetitions of the four repetition
  cases, and "2 goroutines counted; want the check's" in the four waiting cases. The 32 cases
  make 156 case runs and 157 readings, `a_refusal,_then_an_admission` spawning two: at the base
  let go by the count's read (156) and by `Wait` (1); at the head each case passed, its readings
  let go by `Wait`, each having read its reading counted and then returned (153), and at the
  named point (4). The watchdog let none go. The recipe, its program and the base test file as
  data, is `ops/experiments/b12-pr4a/README.md`. The 300 ms release belonged only to a
  superseded version of this experiment, never to the committed tests: its overlay let a held
  reading go after 300 ms with nobody reading its count, so an old assertion run late could pass
  there.
- Controls, predicted before their runs, each as predicted: with `Check` counting a goroutine,
  held until the next read of the count, before its `bad_request` refusal, the four malformed
  requests failed at the zero ("refused before any reading: 1 goroutines and 0 writes counted"),
  their drain green once it was let go, and serve's stop passed; with `readForCheck` keeping a
  waiter counted until its reading returns, the held reading's first snapshot failed ("1
  waiters"), where `9a733815`'s order, the slot read only after the join, passed; and at the
  head with the panic case's `joinedWithin` removed, that case failed at the watchdog ("held past
  the watchdog's 10s bound, never released"). The recipe's `watchdog` is that proof, and runs
  that case alone, invoking the binary directly, which exited 1 with the case's FAIL line
  (10.03 s). It does not run the case beside it, `a_refusal,_then_an_admission`, whose pass is
  shown by the head side of `replay`, where nothing is suppressed: there it passed, its two
  readings let go by `Wait`. At its bound the watchdog records its cause and closes the gate,
  which lets the reading go so the run can end; the case's cleanup, waiting on that gate, then
  fails the case. That order is the experiment's by design, so a reading the watchdog lets go
  always fails its case and earns no credit, and the proof observed it: one release, by the
  watchdog, and the case's FAIL line before the binary exited 1.
- The stress, beside it: the base's tests (`6d122d3f`'s file, by overlay) and the change's
  (`5d52f992`), two `-race` test binaries built once, four lanes of each running at the same
  time, 50 runs a lane (200 a binary), each lane at `GOMAXPROCS=2`, beside eight busy
  processes, 352 s. The base failed 32 of the 41 cases it ran, 1,377 case failures in all; the
  change failed none, 0 of 200 in every case. Failures per 200 at the base:
  `the_gate_shut_for_an_output_gone` 20, `a_probe_past_ProbeWait` 23, the two repetition cases
  of `TestAnEndedRequestAdmitsNothing` 196 and 195, `TestAStopBeforeTheSlotIsTakenEndsTheAdmission`'s
  192, the other waiting cases 30, 26 and 15, and the bound case of
  `TestTheSlotsBoundKeepsTheRefusalsOrder` 197. The base's binary is the change put back whole,
  so its rate is the control's under the stress too. A first attempt, its lanes one after
  another at nice 10 beside sixteen busy processes, was stopped after about ten runs of its
  first lane: the race binary got too little of the CPU to finish within hours.
- The gate at `15a8e9fe`, as at `5d52f992` before it, in one build slot session from 04:46 to
  05:25 UTC, the tree clean before and after: `make fmt` (nothing rewritten), `make vet`, `make
  test` (`-race -p 4 -count=1 ./...`: 2,135 s, 94 packages ok, none failed; cmd/bridge 2,044 s),
  `make build-all`, `make docs-check`, `make check-build-tags`, `go test -race -count=1` over
  `./internal/player/...` and `./internal/alsapcm/...` (18 packages ok), and `go vet ./...` for
  GOOS linux, darwin and windows: each exit 0. The file's 13 tests at `-race -count=50`: all 50
  of each passed.
- Both native-integration suites as `gate.yml` runs them, under `-race`, the overlay generated
  by `scripts/native-integration-overlay.py` from the committed tree, with `-count=1`: 16
  `TestNativeIntegration` tests in cmd/bridge and 33 in playback passed, `go test` exit 0 for
  each. The lines CI requires by name, and `TestNativeIntegrationSuccessfulCutReplacement`, as
  the two runs printed them:

  ```
  cmd/bridge (ok, 20.177s):
  --- PASS: TestNativeIntegrationDoPProbeRequiresAcknowledgement (0.09s)
  --- PASS: TestNativeIntegrationDoPProbeEvidence (4.51s)
  --- PASS: TestNativeIntegrationDoPProductionRefusals (0.68s)
  --- PASS: TestNativeIntegrationDoPEnvelope (2.65s)
  --- PASS: TestNativeIntegrationDoPBackendLifecycle (1.93s)
  --- PASS: TestNativeIntegrationApprovedNativeDoPNative (1.91s)
  internal/player/playback (ok, 3.093s):
  --- PASS: TestNativeIntegrationDoPThroughEngine (0.23s)
  --- PASS: TestNativeIntegrationDoPRetiring (0.22s)
  --- PASS: TestNativeIntegrationDoPTransitions (0.17s)
  --- PASS: TestNativeIntegrationApprovedDoPConstructor (0.52s)
  --- PASS: TestNativeIntegrationSuccessfulCutReplacement (0.02s)
  ```
- CI's version gate, as `gate.yml`'s step runs it, the merge base of main (`230e2cbf`) and
  `15a8e9fe` being `e68bb466`: "qualification version OK". The change touches no guarded path.
- cmd/bridge's source guards (`TestNoDocblockNamesAnotherDeclaration`,
  `TestEveryCitedTestNameExists`, `TestNoBlankKeepers` and
  `TestEveryBackgroundGoroutineDrainsOnCleanup`) before the commit: ok.
- The recipe's checkout. The program checks its four inputs by the Git blob ids of their bytes
  on disk, and up to `6729a054` nothing kept their line ends: a fresh clone of `6729a054` made
  with `core.autocrlf=true`, Git for Windows' default, wrote all four with CRLF (blobs
  `b952afef0b77a8b56ce567b10d31a1f785d194b9` for the base test file,
  `38e666b584dc8bb6e8de8802a4ffbb80589399be` for the head's,
  `0c60cabf1ac9728f646842bb4e5883469f5c092e` for `dsd_check.go` and
  `9690d2a9d4c6b774e3e45e6bc3eac43a96674026` for `backend.go`), and `replay` and `watchdog`
  each printed the four mismatches and the toolchain, go1.27.3 linux/amd64, and exited 1 before
  any build. `.gitattributes` now keeps the recipe's folder and the three package files LF on
  every checkout (`text eol=lf`), which changes none of their blobs, none holding a carriage
  return; and the program reads and writes its text as UTF-8, writing LF line ends, whatever the
  platform.

### What stays open

The rest of PR 4a's residuals are as its entries of 2026-11-24 and its long form in
`ops/History-rules-output.md` name them. The window the entry of 2026-11-24 named for the gate
tests (backlog B1067) is the one this change answers.
