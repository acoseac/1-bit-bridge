## 2026-12-27 — B1811: a snapshot that finds its disk full makes room once and is taken once more

Every snapshot holds a full copy of the database, and a pass pruned only once it had kept a new one. So when the disk
that holds the backups had no room for one more copy, every pass failed, for good, and none of the old snapshots was
removed. The rule is in `.claude/rules/backup.md`, after the line that says every snapshot takes one path.

### On 6630f529, which this builds on

- **The prune was never reached.** SQLite answered "database or disk is full" to `bridge backup`, to serve's ticker and
  to the console's create alike, and again at every later pass.
- **Keeping fewer snapshots freed nothing.** "Snapshots to keep" and `bridge backup --keep 1` are read as a prune
  starts.
- **A folder that a power cut had left half-written stayed too**, since only a prune sweeps those.

### Settled

- **One function, `backup.CaptureMakingRoom`**, for `SnapshotAndVerify`, which the command and the ticker take, and for
  the console's create. `CaptureSnapshot` changes in one thing: it says when its own folder could not be removed, which
  it dropped before. No room is made beside such a folder.
- **The mark is set where the error arises** (`snapshotStep`), and an error without it makes no room, whatever it holds.
  A capture also meets volumes that are not the backups' own: at the store's lock, at the player's identity, and at a
  live file, whose read is told from the copy's write (`sourceReads`). When one of those is full, a prune of the backups
  frees nothing there.
- **The making of the backups folder is marked too**, so an install's first backup on a full disk says that the disk is
  full. Nothing is there to remove then, and it is tried once.
- **Full is told by SQLite's code or by the errno.** `internal/transcode` has a table of errnos too, and it is not
  shared: it sorts what stops a render into kinds of its own, among them a read-only volume and one that is gone, and
  `internal/backup` would import the transcoder for two errnos a platform.
- **A quota met by SQLite's own write removes nothing.** SQLite answers it as it answers a broken disk
  (`SQLITE_IOERR_WRITE`), and no backup may go for that. Met by a write of the bridge's own it is `EDQUOT`, and makes
  room.
- **One below `keep`, where `keep` is 2 or more**: the prune after the new snapshot would remove that same one a moment
  later. That holds only where the new one sorts first, so beside a snapshot dated later than now, after the clock was
  set back, room is made down to `keep`. The prune decides it under its lock, from the list it prunes.
- **One prune and one more capture, never a loop**, and that capture only where the prune is known to have removed
  something. So a pass that fails every time ends at the same snapshots, however often it runs.
- **A stop after that prune is the pass's error**, also where nothing was removed. The full disk stays in `Result.Room`.
- **What was removed is said at once** (`SnapshotOptions.OnRoom`), before the new snapshot's verification, which can
  take minutes.
- **The console answers 500 `snapshot-failed` as before**, with a sentence of its own for a full disk, and reads its
  last backup afresh after every create, one that failed included.
- **Settings counts the snapshots again after a "Snapshot now" that failed too**, since it may have removed some. It does
  so once the reason has been shown and the button is back, so a count that fails or hangs holds up neither.

### Left for a follow-up

The test with a real full volume runs on no Linux host yet: CI hands its small volume, `BRIDGE_TEST_SMALL_VOLUME`, to
`internal/transcode` alone, on a line of `gate.yml` that `scripts/third-party-licenses/tags.go` lists as reviewed. On
macOS the test makes a disk image of its own.

### Tests and controls

Ten tests in `internal/backup` take passes and hold how many captures and prunes each begins and what is left of the
snapshots; an eleventh asks `DiskFull` alone. `TestBridgeBackupSaysTheRoomItMade`, `TestTheTickerSaysTheRoomItMade` and
`TestTheConsolesCreateMakesRoomOnAFullDisk` hold what each caller says and answers. A first backup has a test in each of
the three packages, `TestTheFirstBackupSaysThatItsDiskIsFull` in `internal/backup`, and
`TestSnapshotNowCountsTheSnapshotsAgainHoweverItEnded` runs the Settings page's script under node.

The first commit adds a seam at the capture's own steps and the new fields of `Result`, empty, and changes no
behaviour. On it 7 of the 8 tests that `internal/backup` had then were red, the eighth being the one for a real volume,
and so were both in `cmd/bridge` and the one in `internal/admin`. Six rows of
`TestNothingGoesButForTheSnapshotsOwnFullVolume` were green there, since they hold what has to stay as it was. The
controls turn each of them red. The first backup and the count in Settings came later and the same way: a seam at the
folder's own making, since the first seam answers before its step runs, and on it their four tests, all red.

Twenty-six controls, each one edit of a committed file, given to `go test` through `-overlay`, the console's script in a
copy of its package's folder, so the tree stayed as committed. All are red:

- the prune stops at `keep`: 19 rows over the three packages;
- room is made on any error: a permission, a busy source, a source that is no database, and both volumes that are not
  the backups' own;
- no look at the context before the second capture: four rows, the ticker's shutdown and the console's client that went
  away among them;
- a loop in place of one retry: 22 rows, by the count of prunes where the captures are the same;
- a full volume elsewhere treated like the backups' own: the store's lock, the player's identity, and the test of
  `DiskFull` itself;
- the console calls `CaptureSnapshot`: every row of its three tests;
- one for each further decision: a `keep` of 1 goes one lower; the clock is not asked; room is made beside the attempt's
  own folder; a stopped pass goes on to its prune; a second capture runs though nothing was removed; a swept folder
  counts for nothing; an error beside a removal forbids the second capture; the first error stays the pass's; `EDQUOT`
  is no full disk; a read of the live file counts as a write; the retention is read once a pass; a prune given up is
  told with counts, and so is one that did not run; the sweep's error is not said; the stop is told as the prune's
  failure too; the console keeps its cached last backup when the pass fails;
- the backups folder is made outside its step: the three tests of a first backup;
- Settings counts again after a success alone: its two steps where the create fails;
- the first error is answered as the second capture's, which never runs: 34 rows, the 12 of
  `TestEveryWriteOfTheSnapshotsOwnCallsForRoom` with a half-written folder among them;
- the error of a source that is no database is swapped for another: that row alone.

Four of them showed a gap in the tests, closed since. The one for a `keep` of 1 stayed green until a row had a newest
snapshot from before verification, and no test had an error beside a removal. The last two stay green against the tests
they name as those stood first: one read `Retried` alone, and the row took any error. The one that captures again though
nothing was removed does not end by itself: its new snapshot waits for the lock the test holds, until the run's limit.

SQLite was shown the kernel's own errors once, outside the repository, by a filter on the test's process that answered
its page writes with them. With `ENOSPC` the pass over three snapshots, `keep` 3, read `SQLITE_FULL` at both captures,
pruned once and left the newest two. With `EDQUOT` SQLite answered `SQLITE_IOERR_WRITE`: one capture, no prune, and all
three left.

That a copy's `SQLITE_FULL` is about the snapshot's own volume was measured with `strace`, outside the repository too.
The copy of a store of 60,000 tracks wrote its 36 MB into the snapshot's folder alone, while an index build beside it,
the control, spilled its sort into SQLite's temporary folder. The one write elsewhere is to the live database's `-shm`,
which SQLite extends as it opens that database. Failed with `ENOSPC`, it answered `SQLITE_IOERR_SHMSIZE`: one capture,
no prune, and all three left.

### Checks

On go1.27.5, linux/amd64, as an ordinary user and with the release tags: `gofmt -l` lists nothing; `go vet` of the three
packages is clean, for Windows, macOS and linux/386 too; `make docs-check` passes. Under `-race`, every listed test
once, in shards:

| Package | Tests |
|---|---|
| `internal/backup` | 363 pass, 3 skip |
| `internal/admin` | 1,477 pass, 1 skip |
| `cmd/bridge`, its files on backups, restores and the player's identity | 159 pass |

The 411 tests of `cmd/bridge` in the files that read the repository's sources ran without `-race`: 408 pass, 3 skip. The
skips are the real full volume, two helper processes, two cases for a volume that folds case and two for root. Nothing
was run on Windows or macOS, and `make test` and `make build-all` were not run.
