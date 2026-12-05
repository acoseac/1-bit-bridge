## 2026-12-05 — B1167: a restore refuses a snapshot config that selects another data dir

Branch `fix/b1167-restore-data-dir-refusal`, from main 4f4e32cc: the test first (b0be718f, tightened
in 8e03c5f7 with the same rows), the fix in 6a185bdf, the test's drain in ec911c05.

### What was wrong

`bridge restore` locked the data dir its config selects, held its database and asked, then
installed the snapshot's `bridge.yaml` whatever dir that file selects at the live config's name: a
full restore recorded the store change in an armed install marker, replaced the database and minted
its epoch in the locked dir, a config-only snapshot switched the next start, and "Restore complete"
was followed by a start that opened, or made, a library elsewhere. A link reaching the data dir,
repointed at the prompt, sent the restore's holds and writes to another directory.

### Order, consent and the override

The data dir's identity is read through a handle once it is prepared and before its lock, and asked
again after it (`holdDataDirIdentified`); after the prompt and the second admin probe a path that no
longer leads there refuses before `RestoreWithOptions` makes anything through it. As the restore's
last read, a worker bounded by its context and its wait plus slack compares the dir the snapshot's
bytes select (`config.DataDirIn`) with the locked one by identity; the answer is used after the
config turn's and the account's last checks, outside the marker branch, before `recordRestoredStore`
and any write. Restoring into the other dir would exceed what was confirmed, so a mismatch refuses,
naming both. Restore reads the snapshot's config with its own `BRIDGE_DATA_DIR`, and the next start
agrees only with the same config name and value: run restore with the service's setting and keep it
for the restart (restore's help says so). With it cleared, the restored config selects the captured
dir, the boundary the test pins.

### Evidence

`TestRestoreEffectiveDataDir`, 18 rows, predicted in writing first. At base 13 failed as predicted:
each mismatch `bridge restore = 0, want 1 and no completion`, the locked dir's `bridge.db`, `-wal`,
`-shm` and `update-state.json` changed, the config written; the repointed link left `bridge.db` and
its lock files in the other dir; the stalled rows "answered 0 before it looked up the data dir". The
five acceptances pass at base and now: the exact spelling, dots with a trailing separator, a symlink,
an omitted key beside its default, and a relative override from another working directory restore
into the locked dir, its library the captured one. This ext4 tells case apart, so `DATA` is a folder
of its own and refuses; a folding volume's alias branch and Windows' junction were vetted, not run.

Controls, each one production diff on the committed fix, then restored and green: the decision
bypassed (every mismatch, the config-only one too, as at base); moved after `recordRestoredStore` (the
exact line, `update-state.json` changed); the post-prompt guard bypassed (the other dir gained
`bridge.db-open.lock` and `update-state.lock`); the lookup made synchronous ("did not answer within
20 s while its lookup was parked", again at ec911c05); the outer error printed (D2 as `../snaps/backups/snap/d2`).

### Gates (linux/amd64, go1.27.3, the release tags, GOTMPDIR unset, half the cores)

`go vet ./...` clean for linux/amd64, linux/arm64, darwin/arm64 and windows/amd64; the pinned gofmt
lists no changed file; the test under `-race -count=3` 3 of 3 at 6a185bdf and at ec911c05. `-race`
over cmd/bridge, internal/backup and internal/config at 6a185bdf: backup and config ok, cmd/bridge
failed the goroutine census (the stalled rows' launch, drained in ec911c05) and the stale-marker row
of `TestBridgeRestoreAsksTheMarkerAgainstTheLockBeforeItsPrompt`, which restores another install's
snapshot and is now refused as intended. `go test ./...` at ec911c05: 94 packages ok, cmd/bridge that
row alone. Its fixture needs the override the player fixtures got, in a file outside this change: open.
