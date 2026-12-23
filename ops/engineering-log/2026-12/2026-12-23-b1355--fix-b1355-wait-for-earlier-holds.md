## 2026-12-23 — B1355: the player install in the tests waits for an earlier test's backup work

`TestServeAdoptsDisabledPlayerBeforeTLS` and `TestLiveBackupOfDisabledPlayerUpgrade` failed together three
times on the macOS runner, on PRs that touch no backup code (#1518, #1683 in run 48909962593 and #1708
in run 51239044916), and passed when rerun. Both end with a `bridge backup`, and both were refused: "a verification, a prune or a restore of
these snapshots that did not end still holds them".

The snapshot the refusal names is neither test's own. In the last run both name one snapshot, given up in
its check a second or so before: an earlier test's serve had stopped while its boot backup was still being
checked. Serve does not wait for such a check (`StopWriteBound`), and the check keeps this process's one
verification slot until its thread ends. On a loaded runner that is after the test it belongs to.

- The three fixtures that make an install whose backups must succeed, `resetInstall` (the one both failing
  tests use), `bootPlayerServe` and `seedRestorableInstall`, now wait for that work first, with the wait
  the backup tests already use (`awaitNoHolds`). `resetInstall` waits before it sets the `atomicwrite`
  seams, which that work may still read.
- The wait is bounded at 30 s. Past it the run ends and prints every goroutine, where before two tests
  failed: a check that never ends then says where it stands.
- Nothing in the bridge changed: a `bridge backup` right after a serve that stopped is still refused while
  that serve's check runs, on purpose (`.claude/rules/backup.md`).

Red before the wait, on 53202e63 with the test alone:
`TestThePlayerFixtureWaitsForAnEarlierTestsCheck`, "answered with 1 holds of an earlier check still held".
