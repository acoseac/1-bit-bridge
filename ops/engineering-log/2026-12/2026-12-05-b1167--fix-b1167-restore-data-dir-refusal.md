## 2026-12-05 — B1167: a restore refuses a snapshot config that selects another data dir

Branch `fix/b1167-restore-data-dir-refusal`, from main 4f4e32cc: the test first (b0be718f, tightened
in 8e03c5f7 with the same rows), the fix in 6a185bdf, the test's drain in ec911c05; the second
round's tests and pass-through hooks in 3ea6e33e, its fix in 9610ea62.

### What was wrong

`bridge restore` locked the data dir its config selects, held its database and asked, then
installed the snapshot's `bridge.yaml` whatever dir that file selects at the live config's name: a
full restore recorded the store change in an armed install marker, replaced the database and minted
its epoch in the locked dir, a config-only snapshot switched the next start, and "Restore complete"
was followed by a start that opened, or made, a library elsewhere. A link reaching the data dir,
repointed at the prompt, sent the restore's holds and writes to another directory.

### Order, consent and the override

The first round read the data dir's identity by its name before the lock and after it
(`holdDataDirIdentified`), which the second round replaced (below); after the prompt and the second
admin probe a path that no longer leads there refuses before `RestoreWithOptions` makes anything
through it. As the restore's last read, a worker bounded by its context and its wait plus slack
compares the locked spelling and the one the snapshot's bytes select (`config.DataDirIn`) with the
locked directory by identity; the answer is used after the config turn's and the account's last
checks, outside the marker branch, before `recordRestoredStore` and any write. Restoring into the
other dir would exceed what was confirmed, so a mismatch refuses, naming both. Restore reads the
snapshot's config with its own `BRIDGE_DATA_DIR`, and the next start agrees only with the same config
name and value: run restore with the service's setting and keep it for the restart (restore's help
says so). With it cleared, the restored config selects the captured dir, the boundary the test pins.

### Evidence

`TestRestoreEffectiveDataDir`, 18 rows, predicted in writing first. At base 13 failed as predicted,
each `bridge restore = 0, want 1 and no completion`: a database-bearing mismatch replaced the locked
dir's `bridge.db`, removed its `-wal` and `-shm`, recorded `update-state.json` and wrote the config;
the config-only row wrote the config alone, its database unchanged; the repointed link left `bridge.db` and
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

The first round's, kept as measured then: `go vet ./...` clean for linux/amd64, linux/arm64,
darwin/arm64 and windows/amd64; the pinned gofmt listed no changed file; the test under
`-race -count=3` 3 of 3 at 6a185bdf and at ec911c05. `-race` over cmd/bridge, internal/backup and
internal/config at 6a185bdf: backup and config ok, cmd/bridge failed the goroutine census (drained
in ec911c05) and the stale-marker row of `TestBridgeRestoreAsksTheMarkerAgainstTheLockBeforeItsPrompt`,
which restored another install's snapshot; `go test ./...` at ec911c05: 94 packages ok, cmd/bridge
that row alone. The second round repairs that fixture; its gates are below.

### Round 2

The first round sampled the name, opened `server.lock` through that name on its own and sampled the
name again, so a D1-D2-D1 retarget left both samples on D1 and the kernel lock on D2; its probes ran
on the command's goroutine, dropped their causes, and the pid was read by the name. Restore now keeps
one root on the data dir (`holdRestoreDataDir`, `lockRestoreDataDir`): its identity through a handle
opened in it, the lock file made and opened there (`fsutil.OpenLockFileIn`; as root a private file
given the owner looked up through the root and linked into place, never over another opener's file),
the pid from a regular `server.pid` there (`fsutil.ReadRegularIn`), each probe on a bounded worker
that closes what it opened once its caller has left, and every refusal naming its phase and keeping
its cause. Observations: the root identifies D1 and supplies its lock; the path is asked once the
lock is taken and after the confirmation, which shows the spelling sampled first; the first store
hold and journal lookup come before the prompt; the captured config's lookup compares the locked and
selected spellings with D1 before the marker's record. A retarget between them, or after the last,
still redirects pathname operations: the separate pathname item, there since 4f4e32cc. The restart
needs the same config name, directory mapping and `BRIDGE_DATA_DIR`.

C1 again at 88e5f933 on the original 18 rows, the final selector error dropped: 6 pass (the five
acceptances, the prompt retarget), 12 fail, 0 skip, as predicted; the config-only row wrote the
config alone, every database-bearing row the database, its sidecars and the marker. At 3ea6e33e
(88e5f933's restore with pass-through hooks) every new row failed as predicted, by assertion: D2's
lock held through the D1-D2-D1 name; pids 222 and 333 read, the path checked after a lock not taken;
a named pipe waited on 10 s; each parked probe not answered within 5 s; no root opened; causes and
phases dropped; the owner looked up by path; a published lock file unlinked; and the backup's
locked spelling said a read error as a move. The repaired rows passed there: the stale-marker row
with `BRIDGE_DATA_DIR` set to B (A's snapshot then selects B), the config-name link required, the
undefined alias `*b1167-sentinel-c0ffee` (its raw decoder error quotes the sentinel, stderr does not),
the stalled rows selecting D1 with one late nil answer observed.

Controls at 9610ea62 through `go test -overlay` (the tree never edited), 25, each red as predicted:
the lock opened by the path (D2's held, D1's free); the post-lock move ignored (D2's store lock made);
the pid read by the path (222, 333, the pipe's wait); the owner skipped; a refused chown that removes
the published name; the retry suppressed; each probe made synchronous (no answer within 5 s, drained);
the abandoned root left open; the accepted root closed after the lock; a probe error ignored; a path
checked after a failed lock; the cause unwrapped away; a read error said as a move, in the CLI and in
the backup; the marker fixture's override removed (its prerequisite and "= 1"); a link maker making
nothing; the raw decoder error passed through; a late write gated on the nil answer; and C2 to C5 as
in the first round. Native: linux/amd64 ext4, uid 1000, real symlinks and named pipes, a real mode-0
data dir; the owner rows under `SimulateRootInForTest` (4242:4343 asked, no chown made); the retry's
`fs.ErrNotExist` injected, not macOS's; the junction and Windows' privilege skip compile-only
(`GOOS=windows go test -c` of the four packages). A read error said as a move also failed the
permission row (its words replaced), beyond that control's prediction.

Runs at 9610ea62: `-race -count=3 -v` of every touched row, cmd/bridge 201 leaf passes, backup 3,
fsutil 3, config 129 (`TestALockFileMadeAsRootTakesTheConfigsOwner` among them), none failed or
skipped; `go vet ./...` for the four targets and the pinned gofmt clean. Gates at 9610ea62 in an
exact archive, git's view through `GIT_DIR`, `GIT_WORK_TREE` and a private `GIT_INDEX_FILE`: `-race`
over cmd/bridge (2,158 s), internal/backup (798 s) and internal/config (17 s) ok; `go test ./...` 94
packages ok, internal/player/qualification failing `TestQualificationVersionGate` and
`TestAChangeOutsideTheDSDBytePathNeedsNoBump` ("git diff: exit status 128"): those variables reached
the git their own fixtures run, and both pass, 44 rows, on the worktree at 9610ea62 without them.
