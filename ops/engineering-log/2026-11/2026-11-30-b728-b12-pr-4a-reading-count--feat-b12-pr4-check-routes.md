## 2026-11-30 — B728 B12 PR 4a: the check's gate tests wait for its reading's count

Branch `feat/b12-pr4-check-routes` (PR #1564), head `6d122d3f` before this entry's two commits:
`5d52f992`, the tests, and this entry's, which adds it beside the rule's words. CI's gate on
the PR's merge ref (`6d122d3f` with main's `230e2cbf`; run 46320472764, job `test -race
(rest)`) failed six cases of `internal/player/playback/dsd_check_gate_test.go`, each a count
read right after a refused check: `TestTheChecksGateReadsTheDeviceSlot/the_gate_shut_for_an_output_gone`,
`TestTheCheckWaitsForAProbeOrAToneAmongTheWaiters/a_probe_past_ProbeWait`, both repetition
cases of `TestAnEndedRequestAdmitsNothing` and one of
`TestAStopBeforeTheSlotIsTakenEndsTheAdmission` (its repetition 14), each "N goroutines and 0
writes counted", and the count of a check waiting for the slot, two where one was wanted. Each
had passed in the runs made before.

### The cause

`Check` counts its admission before its reading of the policy (`checkEnter`) and gives that
count back in a defer before its caller receives a refusal (`dsd_check.go:247-252`). The reading
runs on a goroutine of the backend's (`readForCheck`, `dsd_check.go:385-388`), which sends its
answer on a buffered channel and then returns, and `spawn` counts a goroutine until it has
returned (`backend.go:816`; `counted`'s deferred step, `:840`). So the admission can take the
answer, refuse and return, and its caller read `Running`, while the reading's goroutine is
between its send and its count's return. Under the race detector's load on CI's runner that
window was open for six cases at once. It is the window the entry of 2026-11-24 named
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

### The rule

`.claude/rules/output.md`'s line for PR 4a and its long form say what holds as a refusal is
answered: the admission's count is given back, and its reading's is held until that reading
returns, which `Backend.Wait` waits for; and they say not to take a refusal's answer for its
reading's return.

### Runs

On go1.27.3, under `-race`, the release tags, `TMPDIR` and `GOTMPDIR` under the worktree's `.tmp`.

- The window forced, by an overlay that edits nothing tracked: the reading, once it has sent its
  answer, is held before its goroutine returns until the count is next read (`Running` or
  `Stats` after the read, `Wait` at its start), or 300 pulses of 1 ms have passed, every channel
  it waits on made by a goroutine outside any bubble, so the hold never blocks durably in one.
  At `6d122d3f`'s tests 32 of the file's 43 cases failed, as predicted, each with CI's shape: 19
  of `TestTheChecksGateReadsTheDeviceSlot` (every refusal past the reading), the four waiting
  cases ("2 goroutines counted"), both repetition cases of `TestAnEndedRequestAdmitsNothing`,
  both cases of `TestTheChecksCountIsGivenBackOnEveryWayOut`, both of
  `TestAStopBeforeTheSlotIsTakenEndsTheAdmission` and the three of
  `TestTheSlotsBoundKeepsTheRefusalsOrder`, each loop at every repetition; the 11 that passed
  are refused before the reading, admitted, or the held-reading case. With the change, none.
  With one piece of the change put back in a copy of the test file each: `slotAsIs` read at the
  refusal, 26 (the 32 but the four waiting cases, whose reading had returned at their wait, and
  the two direct reads); the waiting cases read without `synctest.Wait`, those four; the two
  direct reads at once, those two.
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
- The gate at `5d52f992`, in one build slot session from 01:08 to 01:47 UTC, the tree clean
  before and after: `make fmt` (nothing rewritten), `make vet`, `make test` (`-race -p 4
  -count=1 ./...`: 2,129 s, 94 packages ok, none failed; cmd/bridge 2,043 s), `make build-all`,
  `make docs-check`, `make check-build-tags`, `go test -race -count=1` over
  `./internal/player/...` and `./internal/alsapcm/...` (18 packages ok), and `go vet ./...` for
  GOOS linux, darwin and windows: each exit 0.
- Both native-integration suites as `gate.yml` runs them, under `-race`, the overlay generated
  by `scripts/native-integration-overlay.py` from the committed tree, with `-count=1`: 16
  `TestNativeIntegration` tests in cmd/bridge and 33 in playback passed, `go test` exit 0 for
  each. The lines CI requires by name, and `TestNativeIntegrationSuccessfulCutReplacement`, as
  the two runs printed them:

  ```
  cmd/bridge (ok, 20.199s):
  --- PASS: TestNativeIntegrationDoPProbeRequiresAcknowledgement (0.11s)
  --- PASS: TestNativeIntegrationDoPProbeEvidence (4.51s)
  --- PASS: TestNativeIntegrationDoPProductionRefusals (0.68s)
  --- PASS: TestNativeIntegrationDoPEnvelope (2.63s)
  --- PASS: TestNativeIntegrationDoPBackendLifecycle (1.96s)
  --- PASS: TestNativeIntegrationApprovedNativeDoPNative (1.89s)
  internal/player/playback (ok, 2.974s):
  --- PASS: TestNativeIntegrationDoPThroughEngine (0.20s)
  --- PASS: TestNativeIntegrationDoPRetiring (0.18s)
  --- PASS: TestNativeIntegrationDoPTransitions (0.15s)
  --- PASS: TestNativeIntegrationApprovedDoPConstructor (0.48s)
  --- PASS: TestNativeIntegrationSuccessfulCutReplacement (0.02s)
  ```
- CI's version gate, as `gate.yml`'s step runs it, the merge base of main (`230e2cbf`) and
  `5d52f992` being `e68bb466`: "qualification version OK". The change touches no guarded path.
- cmd/bridge's source guards (`TestNoDocblockNamesAnotherDeclaration`,
  `TestEveryCitedTestNameExists`, `TestNoBlankKeepers` and
  `TestEveryBackgroundGoroutineDrainsOnCleanup`) before the commit: ok.

### What stays open

The rest of PR 4a's residuals are as its entries of 2026-11-24 and its long form in
`ops/History-rules-output.md` name them. The window the entry of 2026-11-24 named for the gate
tests (backlog B1067) is the one this change answers.
