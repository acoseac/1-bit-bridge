## 2027-01-01 — The test of the backup loop's rearms waits for the time the loop publishes (backlog B1990)

`TestMenuRestartBackupScheduleAndRearmWhileParked` failed now and then, as backlog B1869's record of 2026-12-27 says:
"NextDueAt after 24h->12h rearm". The loop (`runSweepLoopWith`) reads its interval, and then publishes when the next pass
is due. The case waited for the read and looked at the time at once, so on a slow machine it saw the old one. The loop is
right, and nothing of it changed.

### What was wrong in the test

Each was shown with the loop's publication (`scheduleNext`) held back by 50 ms, in a build of its own.

- **A case looked at the due time without waiting for it**: the one of the rearms. It failed in 9 runs of 9.
- **A read was counted before it had its value.** A cadence stored in between went to a read already counted, so the
  rearm that was to bring it was not needed. Two later cases, of a disable and of a release beside one, counted the same
  way; the times they look at they waited for already.
- **A tick could meet the release**, in the first case, whose loop ran every 40 ms. A tick that comes once the hold has
  ended takes a snapshot, the boot's recovery finds that one verified and skips, and the check the case waits for never
  comes. It failed in 5 runs of 9. The next pass is now a day away, and seen to be, before the release.

### What the waits had to allow for

- **The loop publishes twice before any rearm**: for its boot pass, and as it first arms. The line the case waits for
  comes between the two, so a time 24 h away could be the boot's, and the loop's own arm then passed for the rearm's. The
  boot's read answers 48 h now, which tells the two apart.
- **Two times can be equal on Windows**, whose clock can stand still for 16 ms. The rearm is sent once the clock has
  passed the time seen, so that the next one is later.

### Left as they were

The other cases have one fixed interval, or a serve of their own, and look at no due time.
`TestSweepLoopDormantIntervalIsResumable` and `TestABackupTickerWhoseCadenceIsOffTakesNoPassUntilItIsSwitchedOn` count a
read before it has its value too. That cannot make them fail, only pass without the rearm they are about.
