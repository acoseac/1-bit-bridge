## 2026-12-23 — B1680: the native writer's fault test no longer waits for its own clock

`TestNativeWriterFaultTerminal` (`internal/alsapcm`) ran into the 30 minute limit of `test -race (rest)`
on Linux in run 51408271405, on PR #1712, which touches no audio code.

The test injects a write that fails, then parks the writer in the cleanup after it. It called `WriteDSD`
on its own goroutine. Where the writer reached the fault before `WriteDSD` had its answer, `WriteDSD` met
the release the fault begins and waited for its outcome (`settle`, `releaseOutcome`), as it should: the
writer was parked, and the release's budget runs on the fake clock, which only the test advances, after
`WriteDSD` returns. Neither could go on. Where `WriteDSD` answered first, the test passed.

- `WriteDSD` runs on a goroutine of its own, which the test's cleanup joins. `Finish` now starts once the
  writer is parked: started beside the write, it could come first and the fault would never happen.
- The cleanup revokes the sink first, so a run where the fault never comes ends too, and a `Finish` that
  misses its deadline ends the test there. The test also checks that the recorded fault is the injected one.
- `qualificationVersion` is 78: the check behind "native qualification evidence" counts the package's test
  files. Nothing else in the bridge changed. With a real clock the budget ends the wait after 2 s.

Shown with a 50 ms sleep before `WriteDSD`'s answer (`sink_dsd.go`, not committed), which forces the order:
the old test hangs in `releaseOutcome`, as in the run's dump; the new one passed 20 of 20 under the race
detector. The package's 104 other `TestNative…` cases pass with a sleep of 3 ms there, which looks at that
one answer and at no other write. Without
the sleep the new test passed 200 of 200 under the race detector.
