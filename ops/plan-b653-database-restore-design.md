# B653: restore the library database alone, keeping both halves of the original set

Design, 2026-12-05, for bridge 0.2.5. This change writes no code: this file is all of it, and its
implementation is a later change that a separate review decides on.

**Status.** For review. The database-only restore was built once and parked on 2026-11-17 (head
`d3d966cb`, base `fcdf951c`, 6,096 added lines over 58 files). Its put-back core held under three
reviews. They also found three new defects: a replaced binary strands the way back, the clock
guard reaches requests that send no epoch, and the by-hand recipes are unsafe. Five test groups
were left unbuilt. This design starts again from main, keeps what held, settles every finding and
gap of that attempt (§1.6), and stays within four mechanisms (§1.3).

**Citations.** Every current behaviour is cited `path:line` at bridge main `9a6e77a1`.
`parked:path:line` cites the parked head `d3d966cb`, and `base:path:line` its base `fcdf951c`.
Main has since moved to `5e8b5a54`, three merges later (#1619, #1621, #1622). None of them
touches `internal/backup`, `internal/updater`, `internal/atlasharvest`, `internal/api`, the
restore, delta or epoch code of `internal/manifest`, `cmd/bridge/backup.go` or
`cmd/bridge/update.go`. At `5e8b5a54`:
- the `cmd/bridge/main.go` lines cited below past line 3818 sit 7 lower;
- `cmd/bridge/doctor.go` past line 418 and `internal/doctor/doctor.go` past line 360 gained
  B796's root probes, which this design does not touch.

No host, address or key path appears here. `<dataDir>` is the data directory, `<config>` the
settings file the bridge loads, `<run>` one restore's run name, and `<V>` and `<D>` the version and
the executable's SHA-256 that a restore records.

**In one paragraph.**
- **The command.** `bridge restore --database-only --config <config> <snapshot>` replaces the
  library database alone, from a snapshot whose database every reader reads as VERIFIED. It runs
  offline, after a consent, and keeps every file it replaces.
- **Preparation, with nothing live touched.**
  - It reads every snapshot input before anything else, through the cancellable reads the full
    restore uses since B927: the database and the captured `bridge.yaml`.
  - It prepares a copy in a private directory on the data directory's volume: migrated, given a
    fresh backup epoch, its deletion coverage restarted in the same transaction, checkpointed,
    closed, checked read-only and hashed.
  - It promotes only that checkpointed file, as `bridge.db-restore` beside the database.
- **Final admission.** It admits itself again under the install marker's lock, then
  `bridge.yaml`'s. There it records the store change in the install marker, whatever the
  snapshot's version, and stops listening to the terminal's cancel.
- **The swap.** It writes a run record into `restore-originals/<run>/` and publishes the journal
  `bridge.db-restore.json`. Then it moves `bridge.db`'s sidecars and `bridge.db` into that
  folder, each by a rename that never replaces, each followed by a sync of both directories.
- **Finishing.** It installs the prepared file, records `installed`, rewinds the harvest's sync
  position durably, and only then removes the journal.
- **Openers.** While the journal stands every opener of the database refuses, and so do
  `bridge update` (twice: before its download, and again under the install marker's lock) and
  every rollback.
- **Recovery.** One command, with no snapshot, recovers:
  `bridge restore --database-only --config <config>`. It runs only as the exact build that
  began the restore, its version and SHA-256 both recorded. It finishes an `installed` restore,
  after checking every original in the archive. Any other phase it puts back:
  - it classifies everything first;
  - publishes `puttingBack`;
  - moves the installed copy aside;
  - returns the database, then its sidecars;
  - checks the whole set before it removes the journal.
- **Without that build.** Where the exact build cannot be had, a by-hand recipe does the same by
  recorded size and SHA-256, across both places, and survives its own interruption.
- **Sync clients.** A manifest delta that sends `epoch` is held to the history it came from; one
  that sends none is answered exactly as today.

## 0. At a glance

| Today at `9a6e77a1` | Where | This design |
|---|---|---|
| A store that does not open stops serve before the console exists | `cmd/bridge/main.go:4180-4184` | Unchanged; serve's refusal of a standing journal names the recovery command and the build that began it (§4.4) |
| The one recovery is the full restore. It takes any verdict, removes the live `-wal` and `-shm`, renames the snapshot's database over `bridge.db` and restores the credentials and settings with it, keeping nothing | `cmd/bridge/backup.go:442-585`; `internal/backup/backup.go:764-811`, `:913-955` | The full restore is unchanged but for refusing a trailing operand (§2.1). `--database-only` restores the database alone, from a database-VERIFIED snapshot, keeping both halves of the original set (§2, §3) |
| `bridge restore <snapshot> --database-only` would run the full restore: a trailing operand is never checked | `cmd/bridge/backup.go:451-456` | Every operand after the snapshot is a usage error, exit 2, in both modes (§2.1) |
| Nothing writes a restore journal; every check of one is inert | `internal/manifest/restore_journal.go:13-20` | The database-only restore writes and clears it (§3) |
| `bridge update`, the console's install, the auto-installer and the operator's rollback ask no journal | `cmd/bridge/update.go:65-195`; `internal/updater/install.go:500-557` | `bridge update` refuses before it downloads. Every install refuses again under the install marker's lock before it arms or swaps, through a guard `cmd/bridge` hands the updater (§5.1, §3.7) |
| A delta's coverage reads `since >= C` alone, whatever the client sent | `internal/manifest/deletion_journal.go:275-288` | Unchanged for a request with no `epoch`. A request that sends `epoch` is held to the history the cursor came from (§2.9) |
| The harvest's cursor never rewinds | `internal/atlasharvest/state.go:226-237` | A restore that is `installed` rewinds it durably, without repairing the file, before it removes the journal (§4.7) |
| No doctor line names a restore | `internal/doctor/doctor.go` | Both doctors' `restore-originals` line, managed bridges included (§4.5) |

## 1. Premises, hazard and budget

### 1.1 The hazard at `9a6e77a1`

1. **A damaged library database stops the bridge before its console exists.** Serve opens the
   store through `manifest.OpenStoreAdmitted` and exits 1 on any failure
   (`cmd/bridge/main.go:4180-4184`).
2. **The one way back is the full restore, and it destroys the evidence.**
   - `bridge stop`, then `bridge restore --config <config> <snapshot>` and `yes`
     (`cmd/bridge/backup.go:442-585`).
   - It reads no verdict: `readVerdict`, `vetoedAt` and `probeOwner` have no caller on the restore
     path (`internal/backup/verify.go:277`, `:331-338`; `internal/backup/owner.go:145-165`). The
     look before its prompt reads the manifest's schema alone
     (`internal/backup/restore_source.go:506-536`).
   - It stages every snapshot file before its first write (B927,
     `internal/backup/backup.go:764-788`), records the store change (`:807-811`), and writes.
   - For `bridge.db` it removes the live `-wal` and `-shm` (`:935-939`) and renames the staged
     database over `bridge.db` (`:941`). Neither removal is synced first, and the WAL's frames
     are gone whatever happens next.
   - It also writes the token store, the TLS pair, `bridge.yaml`, the console account (signed
     out), the harvest state and the player's identity (`:859-961`).
3. **What that costs.** A power cut after the WAL's removal loses every commit that lived only in
   it. A full restore that succeeds leaves no copy of the damaged set to salvage. A snapshot
   whose database is FAILED, INCOMPLETE, PENDING or vetoed is installed just the same.

**The sequence this design is built for (0.2.5).**
1. The operator stops the service and every other bridge process, runs
   `bridge restore --database-only --config <config> <snapshot>`, and consents.
2. The machine loses power after the WAL has moved into the archive, while the original
   `bridge.db` is still at its name.
3. Before anyone retries, the container is recreated from a newer image on the same data volume.
4. The snapshot may be gone.

The operator must be able to find and recover both halves of the original set. A second
interruption may come while they are put back. Each of these loses the WAL's commits:
- a bridge started on the partial set;
- a guess at which database to keep;
- a journal cleared too soon.

A restored database kept with the harvest cursor where it was skips, silently, the metadata that
database does not hold.

**How the design meets it.**
1. **The journal stands before the first move** (C2, synced). The newer image's serve refuses at
   its store open, naming the command and the build that began the restore (§4.4). Its
   `bridge restore --database-only` refuses with nothing moved and names how to run that build
   (§5.2).
2. **The original image, run by its digest, recovers without the snapshot.** It reads the
   journal (`forward`) and the run record and checks they are one run. It finds `bridge.db` at
   its name with its recorded SHA-256, the WAL in `restore-originals/<run>/` with its recorded
   SHA-256, and the prepared copy at `bridge.db-restore`. On consent it:
   - publishes `puttingBack`;
   - returns the WAL;
   - checks that every original recorded present is at its name with its bytes and every one
     recorded absent is absent;
   - only then removes the journal.
3. **A stop at any step of that put-back** leaves `puttingBack`, and the same command takes it up
   from what it finds (§3.5).
4. **Without that build, by hand.** The recipe of §5.3 reaches the same end by the recorded size
   and SHA-256 of each original, across both places.

### 1.2 Main, the parked attempt and its base, by symbol

What exists where, and what this design takes from each. "Parked" lines are `d3d966cb`'s.

| Symbol | Main `9a6e77a1` | Parked `d3d966cb` | This design |
|---|---|---|---|
| The store's lifetime lock, held exclusively by a restore | `manifest.HoldStoreExclusive`, `internal/manifest/store_open_lock.go:337`; shared, `HoldLiveStore` `:294`; asked by `OpenStoreAdmitted`, `internal/manifest/store.go:339-356` | the same, from its base | Reused, unchanged |
| The journal's refusal | `manifest.CheckRestoreJournal`, `RestoreJournalPath`, `ErrRestoreIncomplete`, `internal/manifest/restore_journal.go:21-64`; inert | words name the command, `parked:internal/manifest/restore_journal.go:61` | Reused; its words name the command and the build (§4.4) |
| The rename that never replaces | `fsutil.RenameNoReplace` / `RenameNoReplaceCtx`, `internal/fsutil/rename_noreplace.go:67-116`; Windows retries a sharing violation five times over 750 ms (`:77-86`, `:126-130`); no production caller | its first callers; test seam `SetBeforeNoReplaceRenameForTest`, `parked:internal/fsutil/rename_noreplace.go:157-164` | Reused for every move and the first publication of each record; the parked seam carried over |
| The phase's replacing rename | `atomicwrite.RenameWithRetryUnsynced`, `internal/atomicwrite/atomicwrite.go:491`: no context, every error retried on every OS | `atomicwrite.RenameWithRetry` with its tolerant directory sync, `parked:internal/backup/restore_journal.go:331` | `RenameWithRetryUnsynced`, then the restore's own barrier (§3.1) |
| The barrier | `atomicwrite.ProbeDurable(root, path)`, `:870-895`: syncs each directory from the path's up to the root, writes nothing, `ErrNoDirectoryBarrier` where none exists | `restoreBarrier` over it, `parked:internal/backup/restore_journal.go:357-390` | Reused, with the order of §3.1 |
| The source folder's lock and admission | `holdSource`, `internal/backup/restore_source.go:246-293`; `CheckRestoreSource`, `:492-503` (manifest and schema alone) | `CheckRestoreSource` returns a `SourceLook` with `snapshotVerdict`, `parked:internal/backup/restore_source.go:409-470` | Main's, extended as the parked did (§2.3) |
| Reads before the first write (B927) | `readFirst`, `internal/backup/restore_source.go:323-371`; `readFileFirst`, `internal/backup/backup.go:1764`; `stageCopy` / `stageHashed`, `:1843-1925` | absent: the parked branch predates B927 | Every snapshot input goes through them, the captured `bridge.yaml` too (§2.4) |
| The install marker's hold and record | `updater.HoldMarkerForRestore`, `RestoreHold.Record`, `.Release` (`sync.Once`), `internal/updater/disarm.go:266-325`; `holdRestoreMarker`, `recordRestoredStore`, `internal/backup/restore_store.go:97`, `:123` | the same, held around the parked read-only check of the prepared copy (`parked:internal/backup/restore_database.go:187-209`) | Reused twice, at both admissions (§2.6) |
| The config turn | `config.LockFile`, `internal/config/lock.go:323`; `configStillAsRead`, `internal/backup/backup.go:1041-1054` | the same | Reused at both admissions |
| Verdict and its owner | `readVerdict`, `internal/backup/verify.go:277`; vetoes `:257-263`, `:331-338`; `probeOwner`, `internal/backup/owner.go:145-165` | `snapshotVerdict`, `parked:internal/backup/restore_database.go:263-269` | As the parked, before the prompt and under the folder's lock (§2.3) |
| The snapshot reader | `checkSQLite`, `openSnapshotReader`, `internal/backup/verify_db.go:161`, `:189` | `checkPrepared`, `parked:internal/backup/restore_database.go:412-449` | Reused for the read-only check of the prepared file (§2.5) |
| Epoch and coverage | `ReplaceBackupEpoch` / `ResetBackupEpoch`, `internal/manifest/sync_epoch.go:38`, `:119`; `resetDeletionJournalCoverageTx`, `internal/manifest/deletion_journal.go:175-188` | both in one transaction, `renewHistory`, `parked:internal/manifest/restore_prepare.go:68-97` | As the parked, in the private stage (§2.5) |
| Delta coverage | `DeltaSinceCovered`, `deletion_journal.go:275-288` (`since >= C`) | unconditional `C <= since < next`, `parked:internal/manifest/deletion_journal.go:286-309` | Today's rule without `epoch`; the epoch rule of §2.9 with it |
| Manifest epoch on the wire | absent (`internal/manifest/types.go:634-687`) | `Epoch`, `ClientEpoch`, `responseEpoch`; `manifestEpoch` (`parked:internal/manifest/types.go:644`, `sync_cursor_epoch.go`, `parked:internal/api/api.go:2165`) | As the parked, scoped (§2.9) |
| Harvest rewind | absent; the cursor never rewinds, `internal/atlasharvest/state.go:226-237` | `ResetSyncPosition` through `OpenStateStore`, which repairs, `parked:internal/atlasharvest/state.go:362-392` | A strict rewind with no repair (§4.7) |
| The restore itself | absent | `RestoreDatabase`, `swapDatabase`, `classify`, `putBack`, `FinishDatabaseRestore`, `parked:internal/backup/restore_database.go:102-582`, `restore_putback.go:72-524` | Rebuilt on main from the parked core, changed where §1.6 says |
| Root form | `config.LibraryRootsOf`, `internal/config/rootsof.go:24` (reads `BRIDGE_LIBRARY_ROOTS`) | `FileLibraryRoots` (file only), `checkRootForm`, `sameRootForm`, `parked:internal/config/rootsof.go:35-64`, `parked:internal/backup/restore_rootform.go:82-191` | As the parked, its bytes read before the locks (§2.7) |
| Doctor line | absent; an opener's refusal is "not checked" (`cmd/bridge/doctor_install_probation.go:131-134`) | `restore-originals`, skipped when managed, `parked:cmd/bridge/doctor_restore.go:54-140`, `parked:internal/doctor/doctor.go:556-562` | Kept, failing on a journal when managed too (§4.5) |
| `bridge update` | no journal check, `cmd/bridge/update.go:65-195`; install under the marker lock from `internal/updater/install.go:500` | unchanged | Early refusal, inner guard, `--check` advice, exact-build remedy (§5) |

**What main gained since the parked base** (112 commits; the restore paths were touched by five):
- B927 (#1608): the full restore reads its whole snapshot before its first write. This design
  reuses its reads.
- B894 (#1516): the crash rollback asks its backup before the marker lock, and asks the journal at
  `cmd/bridge/serve_crashed_install.go:122`.
- B898's follow-up (#1518): `fsutil.EntryIdentity`, and the boot rollback keeps its marker.
- B1035 (#1576): `bridge backup` takes its retention from the config.
- #1544: lock words, B831's off-save and B708's runbook.

**At the base**, the full restore removed the live `-wal` and `-shm`
(`base:internal/backup/backup.go:873`) before it read the snapshot's database through `copyFile`
(`:878`), whose context is `context.Background()` (`:1693-1694`). None of B927's reads existed:
`readFirst`, `readFileFirst`, `stageCopy`, `statFirst`. Its install marker's hold, its record and
its store hold are main's, moved: `base:internal/backup/restore_store.go:78`, `:104`, `:201`
against main's `:97`, `:123`, `:220`.

None changes a premise below. B927 removes one of the parked attempt's findings: the stalled read
under the locks (§1.6, row 4).

### 1.3 Mechanism budget

Four pieces. Each is used by the rest; nothing outside them is added.

| Piece | What it is | Owner | On disk | Failure it prevents |
|---|---|---|---|---|
| 1. Journal | `bridge.db-restore.json` (versioned, one mutable member: its phase); `bridge.db-restore`, the prepared file beside the database; `restore-originals/<run>/restore.json`, an immutable run record beside that run's originals. The two records are bound to one run by its name, its creator, its prepared file and its originals (§3.1) | `internal/backup` writes, recovers and finishes. Main's `manifest.CheckRestoreJournal` makes every opener, the live snapshot, the full restore and serve's rollbacks refuse while the journal stands | about 1.5 KB for each record; the prepared file is one database, and it becomes `bridge.db`; the archive is the originals' own bytes, moved not copied, kept until the operator removes it, outside backup retention; the private stage holds one database and its WAL during preparation and is gone before the first live move | a bridge started on a partial set; a guess at which database to keep; an original split across two places and lost; a later build acting on a journal it was not built for |
| 2. Epoch | The prepared copy gets a fresh backup epoch and its deletion coverage restarted, in one transaction. The v1 manifest carries `epoch` on built, streamed and paged responses, a delta may send `epoch=`, and `/v1/health` adds `manifestEpoch` (§2.9) | `internal/manifest` (preparation, coverage decision, builders); `internal/api` (query, feature); `PROTOCOL.md` and its iOS mirror | nothing new: the epoch row exists since migration v52, the coverage key since v41 | a cursor from before the restore read as covered over the restored history, so its client keeps tracks the restore removed and misses tombstones |
| 3. Locks | Main's data-dir lock, exclusive store hold, source folder lock, install marker lock and config turn, at two admissions (§2.6). The install refuses again under the install marker's lock (§3.7) | `cmd/bridge` (data-dir lock, store hold, probes, the guard's wiring); `internal/backup` (source, marker, config); `internal/updater` (calls the guard it is handed: it cannot import `internal/manifest`, which imports it, `internal/manifest/store.go:31`) | none new | an update, a config change, a migration or another opener between the restore's checks and its moves; a binary swapped under a journal within the data directory |
| 4. Put-back | One recovery command that reads no snapshot: it finishes `installed`, and puts back `forward` and `puttingBack`; a by-hand recipe for the case where the command cannot run (§3.3, §5.3) | `internal/backup` (classify, put back, finish); `cmd/bridge` (command, remedy, doctor); `docs/backup.md` (recipe) | nothing new | a lost WAL after an interruption; a second interruption mid put-back; a journal cleared too soon; a restored database kept with the harvest cursor ahead of it |

### 1.4 Deferrals and residuals

Each residual below has its boundary stated with an example.

- **Deferred features:**
  - `--undo`, a restore in the console, and PR 3's hint on a managed bridge. Recovery needs
    offline CLI access or the by-hand recipe.
  - The full restore keeps its behaviour, its loss of originals and its coverage semantics
    included. It gains only the refusal of a trailing operand (§2.1).
- **Cross-dir coordination (deferred).** Two data directories can share one executable: data
  directory B's `bridge update` asks B's journal alone and replaces the program A's journal names.
  - *Example:* A's restore stops at C4. `bridge update --config B.yaml` installs 0.2.6 over the
    shared 0.2.5 and keeps 0.2.5 as `.bak`. A's recovery under 0.2.6 refuses, names the matching
    `.bak` (§5.2), and finishes when run as it.
- **External binary replacement (deferred).** A route that never runs this build's guard can
  replace the program under a journal:
  - `scripts/install.sh` delegates to the installed program's `update --yes`
    (`scripts/install.sh:1445`), so an installed program older than the guard installs freely;
  - Docker with an auto-updater recreates the container from a newer image;
  - a Windows executable can be replaced by hand.
  - *Example:* Watchtower recreates the container from 0.2.6. Serve refuses at its store open,
    naming bridge 0.2.5 and its SHA-256. The image of 0.2.5 run by its digest finishes the
    recovery (§5.2). The recipe of §5.3 needs no bridge at all.
- **B926: the app's cursor is the phone's clock (deferred to the app).** No change here, but
  the app sends `epoch` only once it takes the bridge's `generatedAt` as its cursor (§2.9).
- **B921: a cursor at or past the new coverage start misses the discarded history.** A request
  with no `epoch` keeps today's rule, which is covered for any `since >= C`.
  - *Example:* a phone 10 minutes fast syncs at 12:00 bridge time (cursor 12:10). The database
    is restored at 12:05 and coverage starts at 12:05. Its next delta (`since` 12:10, no epoch)
    reads as covered, and a track the restore removed stays on the phone until a full sync.
  - The same phone sending the epoch it last saw gets `deltaIncomplete`.
  - A cursor below 12:05 gets `deltaIncomplete` either way.
- **B919: a clock rollback that the clock has since passed again.** Two cases, one epoch:
  - *Covered by the guard:* a cursor taken at 12:00 when the clock then steps back to 11:50 and
    the bridge writes at 11:55. While the clock reads earlier than 12:00, that cursor is past
    anything the history issued and reads `deltaIncomplete` (§2.9).
  - *The residual:* once the clock passes 12:00 again, the same cursor reads covered, and the
    write stamped 11:55 is not listed.
- **B920: on Windows no directory can be synced.**
  - Every step there is atomic under a process kill; T19 and T21 run natively there.
  - Under power loss, what holds is NTFS's own ordering, never a barrier of the bridge's.
  - *Example:* a power cut on Windows just after C3's rename may come back with the WAL at its
    live name or in the run folder. Recovery classifies either, but no claim is made that the
    rename survived.
  - Where directory sync is promised (Linux, macOS), a barrier that fails stops the next
    dependent operation (§3.1).
- **B927's boundary.** It bounds the wait on a snapshot that stops answering only after
  cancellation, and only beside a destination that answers. An uncancelled slow read, or a
  stalled data directory (whose syncs and renames are synchronous), can still wait.
  - *Example:* a snapshot on an NFS mount that hangs mid-copy holds the restore until Ctrl-C,
    then `StopWriteBound` (2 s) more.
  - A data directory on that same hung mount holds it in its own write, which no cancel reaches.
- **The snapshot's capture is not atomic across files (deferred).** The database and
  `bridge.yaml` are captured one after the other, so the root form is assured from the settings
  file alone, which the output says (§2.7, T26).
- **`BRIDGE_LIBRARY_ROOTS`.** An override in either environment takes no part in the root-form
  comparison.

### 1.5 Resolved conflicts

Where the earlier texts disagree, this design decides:

1. **A `forward` journal puts back.** It is never resumed forward (the eighth disposition). This
   replaces the earlier design's forward resume.
2. **A journal plus a snapshot operand is a usage error,** exit 2: retry with no snapshot. This
   replaces the earlier rule that the operand must name the journaled snapshot.
3. **A failed harvest rewind keeps the journal at `installed`.** This replaces the earlier test's
   "a Warn, and the journal still goes".
4. **The installed file is proven by its size and SHA-256 alone,** never by `os.SameFile` across
   renames (the first disposition). This replaces the earlier C5 check.
5. **The copy is prepared in a private directory on the data directory's volume,** not beside the
   live database (§2.5, T15's control).
6. **The clock guard applies to a request that sends `epoch` and to no other** (§2.9).
7. **The harvest rewind reads its file without the loader,** because the loader repairs (§4.7).
8. **Every cancellation check comes before the store change is recorded** (§2.6, §2.8).

### 1.6 Dispositions

Every finding of the parked attempt and of the reviews of its follow-up brief, the nine
dispositions of the design before it, and each test gap. "Adopted" means changed as said, with
where; "kept" means it holds and stays.

| # | Finding | Disposition |
|---|---|---|
| 1 | **A binary replacement strands the way back.** `bridge update` asks no journal (`cmd/bridge/update.go:65-195`). The bounded path refuses another version exactly (`parked:internal/backup/restore_putback.go:443`), rollbacks refuse while the journal stands, and `.bak` is never named. Routes: `bridge update`, `install.sh`'s delegation (`scripts/install.sh:1445`), Docker and its auto-updaters, a hand-replaced Windows program | **Adopted (§5).** `bridge update` refuses before it downloads, and every install refuses again under the install marker's lock. The recovery's refusal names the exact build: a matching `.bak`, the release by tag, the image by digest, or the build the operator made. The routes no guard reaches are §1.4's residuals |
| 1a | **The race.** An update passes its early check and swaps after the journal appears. The installer takes the marker lock later and never asks (`internal/updater/install.go:500-557`); the parked restore let the marker go before it completed (`parked:internal/backup/restore_database.go:576`) | **Adopted.** The guard is asked under the marker lock before the marker is armed (§5.1). The restore publishes its journal while it holds the marker lock its final admission took, and lets it go only once that journal is durable. §3.7 proves the two serialize in either order |
| 1b | **Version strings.** Local builds stamp `git describe --tags --always --dirty` (`Makefile:34`); releases stamp `.Version` (`.goreleaser.yaml:94`) | **Adopted.** The comparison stays exact. The executable's SHA-256 is added. A release URL is given only for a published version shape, never for a development build (§5.2) |
| 1c | **`.bak`** sits beside the program `EvalSymlinks` resolves (`cmd/bridge/update.go:166-174`); `swapBinary` hard-links it (`internal/updater/swap_unix.go:77`, `:122`) | **Adopted.** It is named only where it is a regular file whose SHA-256 is the journal's. Run as it, the command checks its own version and SHA-256 again (§5.2) |
| 1d | **`--check`** is gated apart from the install (`cmd/bridge/update.go:90`, `:148-150`) | **Adopted.** `--check` gives the same advice and installs nothing (§5.1) |
| 2 | **The clock guard reaches requests that send no epoch** (`parked:internal/manifest/deletion_journal.go:309`), against the parked `PROTOCOL.md:280`. The app's cursor is the phone's clock (B926), so a phone ahead of the bridge got a full sync on every delta | **Adopted (§2.9).** With no epoch, today's decision, unchanged. With one, the guard. Tests run through an epoch-aware entry point, since `BuildManifest` passes none |
| 2a | **The Windows failure.** On the draft PR's CI, `TestJournal_DeleteTracksBatchMassOpResetsCoverage` (`internal/manifest/deletion_journal_test.go:124-134`) failed under the strict guard: a cursor taken "now" equals the next stamp within one coarse tick | **Adopted.** The no-epoch decision that test asks is today's. The epoch guard covers a cursor up to the clock's present tick and lists from the cursor inclusive (§2.9) |
| 3a | **The by-hand "keep the restored database" recipe** (`parked:docs/backup.md:581-582`) skips the harvest rewind and names no phase | **Adopted.** No by-hand keep exists. Keeping goes through the command's verified `installed` finish (§4.7, §5.3) |
| 3b | **The by-hand put-back** (`parked:docs/backup.md:567-579`) moves every live name aside and returns from the folder. After a split interruption it can drop an original still at its live name | **Adopted.** The recipe classifies across both places by recorded size and SHA-256, keeps originals already back, moves aside only a proven prepared copy, returns without overwriting, and checks the whole set before the journal goes (§5.3) |
| 4 | **Lock retention under a stalled snapshot read:** pre-existing in the full restore | **Settled by B927 (#1608).** This design reads every snapshot input through it before taking the marker and config locks (§2.4). Its boundary is §1.4's |
| 5 | **Root-owned archive folders:** refuted. `fsutil.Mkdir` gives a root run's new directory its parent's owner (`internal/fsutil/owner.go:70`), and each file is staged with `fsutil.KeepOwner` | **Kept, and tested.** T21's root row, which was T33, runs a restore under `fsutil.SimulateRootForTest` (`internal/fsutil/owner_unix.go:374`) and requires the install's owner on the journal, the stage, the archive and the harvest |
| 6 | **Classify before `puttingBack`:** no data-loss sequence was found | **Kept,** with its hazard analysis in §3.6 |
| 7 | **The double release:** refuted. `FileLock.Unlock` has a released flag (`internal/config/lock.go:684-693`); `RestoreHold.Release` runs once (`internal/updater/disarm.go:321-325`) | **Kept.** Each hold is let go once, at a named step anyway (§3.7) |
| 8 | **T21's Windows and macOS legs, unbuilt** | **Adopted.** T21 holds real handles on Windows; T19 kills real processes on all three systems (§6) |
| 9 | **T19: the interruption after the put-back's aside step** | **Adopted.** A two-stage stop: C5, then the recovery stopped at P:aside, then a third run with the snapshot gone (§6) |
| 10 | **T14: the database-only marker-then-config handshake** (the cited test drove the full restore) | **Adopted.** A real writer rendezvous across the release, the staged open and the final admission (§6) |
| 11 | **T15: each preparation failure propagated** (the cited test injected one) | **Adopted.** One row per failure (§6) |
| 12 | **T20: a model of lost directory changes** (the cited tests injected sync errors) | **Adopted.** The real recovery replayed over modelled power-loss layouts (§6) |
| 13 | **T13, T30, T34, serve's remedy line, the doctor's line per step** (the gaps judged minor) | **Adopted,** each mapped to a test in §6 |
| 14 | **T33: the owner under a root run** (a test gap) | **Adopted,** as row 5 |
| 15 | **Assertions that could not fail** (a planted file counted around a read-only planner; "data dir unchanged" around `Plan`) | **Adopted.** Every such assertion runs the mutating path, a planted name included (§6) |
| 16 | **Remedy and doc overclaims** ("with the journal kept and nothing moved" where something had moved; "every stop prints the remedy") | **Adopted.** Each refusal says what moved and what remains (§4.6) |
| 17 | **The managed doctor skipped the line while a journal stood** (`parked:internal/doctor/doctor.go:557-558`) | **Adopted.** The line fails on the journal there too, skipping only the listing (§4.5) |
| 18 | **A record-only run folder after a kill between C1 and C2** | **Adopted.** The doctor counts only folders that hold an original. The no-snapshot refusal says such a folder moved nothing (§4.3) |
| 19 | **Which by-hand sentences go into `docs/backup.md`** | **Adopted.** §4 and §5.3 draft them word for word |
| 20 | **The captured `bridge.yaml` was read with no bound under the marker and config locks** (`parked:internal/backup/restore_rootform.go:136-143`) | **Adopted.** It is read through `readFirst`, before those locks (§2.4) |
| 21 | **Cancellation was asked after the store-change record** (`parked:internal/backup/restore_database.go:209-212`) | **Adopted.** The last ask comes before the record (§2.6) |
| 22 | **The prepared copy was validated under the marker lock** (`parked:internal/backup/restore_database.go:187-193`) | **Adopted.** Validation and read-back come before the final admission (§2.5) |
| 23 | **The copy was prepared beside the live database.** Its open records in the live install marker (`internal/manifest/migration_disarm.go:26-39`) and leaves sidecars and lock files at names beside `bridge.db` | **Adopted.** A private stage directory. The staged open asks the data directory's marker and records nothing (§2.5) |
| 24 | **The harvest rewind went through `OpenStateStore`,** which holds a malformed file as an empty state the rewind then writes, and writes back an invalid base at open (`internal/atlasharvest/state.go:101-120`) | **Adopted.** A strict rewind that refuses and keeps both the file and the journal (§4.7) |
| 25 | **The journal parser was lenient** (plain `json.Unmarshal`, its id and start unchecked) | **Adopted.** Strict (§3.1) |
| 26 | **The run record was written and never read** | **Adopted.** It is bound to the journal and checked before any rewind or move (§3.1, §3.3) |
| 27 | **The `installed` finish checked the live database and sidecars only** (`parked:internal/backup/restore_putback.go:466-482`) | **Adopted.** It first runs the durable-phase barrier and checks the run record and every archived original (§3.3) |
| 28 | **Found here.** Main ignores an operand after the snapshot (`cmd/bridge/backup.go:451-456`), so `bridge restore <snapshot> --database-only` runs the full restore after its prompt | **Adopted.** Both modes refuse it, exit 2 (§2.1) |

**The nine dispositions of the design before the parked attempt**, each kept:

1. **Content over inode identity.** An original, the prepared copy and the installed file are
   proven by size and SHA-256. Nothing compares identities across a rename.
2. **Original hashes.** C0 hashes and syncs each original through one handle before any move.
   Classification and the final check go by those hashes.
3. **Version refusal.** Exact, and now the executable's SHA-256 too (§3.3).
4. **Pre-move fsync.** Each original's content is synced before it moves, and both directories
   after each move, before the next dependent step (§3.1).
5. **B919.** Kept as a named residual, bounded by the guard (§1.4, §2.9).
6. **The doctor's hold through its reads.** The doctor's shared hold spans its classified reads.
   It takes none, and so makes no lock file, where neither the journal nor
   `restore-originals/` stands. That is a stated trade (§4.5).
7. **Prune isolation.** `restore-originals/` is a sibling of `backups/`. `Prune`, `PruneContext`
   and `ReapOrphans` read `<dataDir>/backups/` one level deep and nothing else
   (`internal/backup/backup.go:1279-1380`, `:1538-1629`). T23 names both sweeps.
8. **Finish or put back only.** `installed` finishes. `forward` and `puttingBack` put back.
   Nothing moves forward from a journal.
9. **Verdict and schema before the prompt.** The look before the prompt reads the database's
   verdict with its owner and both veto locations, and refuses a newer schema (§2.3).

**The earlier design's other settled points, kept:**
- CLI only;
- Windows restores, with B920 named;
- only a VERIFIED database;
- coverage restarted;
- the harvest cursor rewound;
- the store-path rule amended for the staged path;
- a differing root form refused;
- the doctor's line;
- refusal during an update's probation.

## 2. Admission and preparation

### 2.1 The command and its usage

```
bridge restore [--config <config>] [--yes] [--database-only [--full]] [<snapshot>]
```

**Flags come before the snapshot.** `flag.Parse` stops at the first argument that is not a flag
(the positional-scope rule in `.claude/rules/cli-serve.md`), so a flag after the snapshot is an
operand. Main never checks for an extra operand (`cmd/bridge/backup.go:451-456`). On 0.2.4,
`bridge restore <snapshot> --database-only` therefore runs the full restore after its prompt.
The flags-first spelling (`bridge restore --database-only …`) is refused by 0.2.4's parser, exit
2, with nothing done. That is why `docs/backup.md` always writes the flags first.

**Usage, decided after the parse and before the config is loaded:**

| Mode | Operands | Answer |
|---|---|---|
| full | 0 | exit 2: today's "missing snapshot directory argument" and the usage line |
| full | 1 | today's restore |
| full | 2 or more | **exit 2 (new):** "restore: give the flags before the snapshot directory; `<operand>` came after it. Nothing was read or restored." |
| `--database-only` | 0 | the recovery path, or the refusal below where no journal stands |
| `--database-only` | 1 | a fresh restore, or the refusal below where a journal stands |
| `--database-only` | 2 or more | exit 2, the same words |
| `--full` without `--database-only`, or with no snapshot | any | exit 2: "restore: `--full` is the check of the database a `--database-only` restore prepares from a snapshot; give it with both." |

**Usage, decided once the journal has been asked (step A5 below):**
- **`--database-only`, a snapshot, and a journal standing:** exit 2. "An unfinished restore of
  the library database stands; it is finished with no snapshot." The command to run follows
  (§4.3). Nothing was read or moved.
- **`--database-only`, no snapshot, and no journal:** exit 2. "No unfinished restore of the
  library database stands; give the snapshot to restore from." Each run folder holding only its
  record is named and said to have moved nothing (§4.3).
- **The full restore with a journal standing:** exit 1, as today
  (`cmd/bridge/backup.go:512-515`), its words naming the recovery command.

**Exit codes:**
- 2 is a usage error, or a snapshot that is not one (today's).
- 1 is every refusal of state, a stop, and a fresh restore that ended by putting back.
- 0 is a restore finished, a recovery finished, or a recovery's put-back finished.

### 2.2 The admission, both paths

Steps A1 to A4 are today's (`cmd/bridge/backup.go:443-507`). The exclusive hold is taken before
the prompt, and the journal is asked before any snapshot is looked at.

1. **A1.** Flags and the operand rules of §2.1.
2. **A2.** `loadCLIConfigFile`, keeping its bytes as `ConfigAsRead` (`:463-467`; exit 2 on
   failure).
3. **A3.** `holdDataDirForMutation`, which refuses a data directory the record names but cannot
   find, prepares it and locks `server.lock`. Then the first admin-port probe
   (`probeAdminBesideTheLock`, `refuseIfBridgeMayBeRunning`; `:476-487`).
4. **A4.** `manifest.HoldStoreExclusive(DefaultDBPath(dataDir))`, held to the command's end,
   across the prompt (`:496-507`).
5. **A5.** `manifest.CheckRestoreJournal`. Any entry there means a journal stands: the recovery
   path (§3.3), or the full restore's refusal. None means the fresh path. The usage rules that
   depend on the journal apply here.
6. **A6.** The running executable's SHA-256 (§3.1), on both paths. The fresh path records it;
   the recovery compares it.

**The fresh path:**
1. **A7.** The run's name: the UTC time as backups write it, `2006-01-02T15-04-05Z`, a hyphen,
   then 8 random lower-case hex digits. For example `2026-12-05T10-15-00Z-3fa9c2d1`.
2. **A8.** The bounded look (§2.3).
3. **A9.** The originals' look. `Lstat` each of `bridge.db`, `-wal`, `-shm` and `-journal`:
   - each must be absent, or a regular file that opens for reading;
   - a link, a directory or any other kind refuses, naming it;
   - so does a file this user cannot open (§2.10).
   Nothing is hashed yet; the sizes are for the prompt.
4. **A10.** Free space (§2.11), and the barrier probed on `<dataDir>` (§3.1).
5. **A11.** The prompt (§4.3), unless `--yes`. Then the second admin-port probe, as today
   (`:563-565`).

**The recovery path:**
1. **A7r.** The strict read of the journal and of the run record it names, and the creator check
   (§3.3). A refusal here exits 1 with nothing moved.
2. **A8r.** The layout read and classified, read-only (§3.3).
3. **A9r.** The prompt (§4.3), unless `--yes`, between the two admin-port probes.

### 2.3 The look before the prompt (fresh path)

`backup.CheckRestoreSource` keeps its worker, its bound and its refusals
(`internal/backup/restore_source.go:492-536`; about 20 s, `docs/backup.md:263-266`). It is
extended, as the parked attempt extended it (`parked:internal/backup/restore_source.go:409-470`),
to hand back what it read:
- the manifest;
- the database's verdict through `readVerdict`, with the owner probe and both veto locations
  (`internal/backup/verify.go:257-263`, `:331-338`; `internal/backup/owner.go:145-165`);
- the files' verdict.

It reads nothing else: no sibling snapshot, no `bridge.yaml`, no live file.

**Refused before the prompt, exit 1, with nothing written:**
- a database verdict other than VERIFIED: PENDING held by its owner, INCOMPLETE (a dead owner,
  `unsynced` beside a veto in the bundle or beside it in the backups folder), FAILED, UNVERIFIED
  (`no-baseline`, `other-snapshot`);
- a schema newer than this bridge reads;
- no baseline for the database;
- `bridge.yaml` not listed with a baseline (the root form cannot be shown, §2.7).

The files' verdict is reported and never required. The prompt labels the verdict as the record
read before the question, read again once the operator answers.

### 2.4 The snapshot read first: B927's reads, every input (B0-B3)

After the consent, with the data directory's lock and the exclusive store hold still held:

1. **B0. Leftovers of an earlier preparation that never published a journal.** No journal
   stands, since A5 found none, so these belong to no restore:
   - each `<dataDir>/.restore-stage-<name>` whose name fits the run-name pattern: its known
     entries (`bridge.db` and its `-wal`, `-shm`, `-journal`, `-open.lock`, `-migrate.lock`,
     `update-state.lock`, `.bridge-bak-*`) are removed where each is a regular file, then the
     directory;
   - `bridge.db-restore`, where it is a regular file;
   - the staged names `.bridge.db-restore.json.tmp-*`, `.bridge.db-restore-record.tmp-*` and
     `.atlas-harvest-restore.tmp-*`.

   Anything else in a stage, or a link or directory at `bridge.db-restore`, refuses: "an entry
   the restore did not make stands at `<name>`: move it out of the data directory." Nothing in
   `restore-originals/` is touched.
2. **B1. The source folder's lock** (`holdSource`, bounded; `internal/backup/restore_source.go:246-293`).
   Under it:
   - the manifest is read again;
   - the database's verdict is decided again by `readVerdict` with its owner and both vetoes, and
     must be VERIFIED;
   - the schema must lie within this bridge's ladder;
   - both baselines must stand.

   The lock is held until the command returns: no verification or prune can write the snapshot
   meanwhile.
3. **B2. The captured `bridge.yaml`.** It is read through `readFirst` (B927; a stop or a give-up
   refuses with nothing live touched), at most its baseline's size plus one byte, hashed as it
   streams, and its size and SHA-256 must equal the baseline. The bytes are kept in memory for
   both admissions. This replaces the parked attempt's read under the marker and config locks
   with `context.Background()` (`parked:internal/backup/restore_rootform.go:136-143`).
4. **B3. The first admission** (§2.6), then its release.

### 2.5 The private stage and the prepared file (B4-B7)

1. **B4. The stage.** `fsutil.Mkdir(<dataDir>/.restore-stage-<run>, 0o700)`. It is exclusive,
   and a root run gives it the data directory's owner (`internal/fsutil/owner.go:70`). The
   snapshot's database is copied into it by `readFirst` with `stageCopy`, which stops between
   chunks on a cancel (`internal/backup/backup.go:1900-1925`).
   - `stageCopy` is extended to answer the size and SHA-256 `stageHashed` already computes
     (`:1843-1893`), and both must equal the database's baseline. Otherwise: "the snapshot's
     database changed after its verification", nothing restored.
   - The staging file takes the live `bridge.db`'s owner (`fsutil.KeepOwner` with
     `DefaultDBPath(dataDir)` as the reference, else the data directory's) and is renamed,
     without replacing, to `<stage>/bridge.db`.
2. **B5. Prepare**, through `manifest.PrepareRestoredDatabase(ctx, stageDir, dataDir)`, new:
   1. **`user_version`**, read through the snapshot reader, must lie in 1 to `LadderTop`.
   2. **The store's own open of `<stage>/bridge.db`.** Its lifetime and ladder locks are the
      stage's own files (`<stage>/bridge.db-open.lock`, `-migrate.lock`), never the live
      database's.
      - **A pending migration step asks the data directory's install marker** under its lock
        (`update-state.lock`), through `updater.AskBeforeMigrating(dataDir, version)`, new. It
        refuses under a veto (`ErrMigrationVetoed`), a hold (`ErrMigrationHeld`) or a marker it
        cannot lock or read, and records nothing.
      - **The store change is recorded once, at the final admission**, whatever the snapshot's
        version. Until then an armed install marker stays byte for byte as it was, so a
        preparation that fails leaves the crash rollback available (T15).
      - **Why not the normal record.** The data directory is named because the default record
        keys the marker on the database's own directory (`internal/manifest/migration_disarm.go:26-39`),
        which in a stage would be a marker no rollback reads.
   3. **One transaction** under `Store.mu`: a fresh epoch (the `backup_epoch` upsert of
      `ReplaceBackupEpoch`, `internal/manifest/sync_epoch.go:38-49`) and
      `resetDeletionJournalCoverageTx(ctx, tx, s.now().UnixNano())` as it stands
      (`internal/manifest/deletion_journal.go:175-188`). Both are read back inside the
      transaction before its commit. This is the parked `renewHistory`
      (`parked:internal/manifest/restore_prepare.go:68-97`).
   4. **`PRAGMA wal_checkpoint(TRUNCATE)`.** Its one row must read busy 0, and log equal to
      checkpointed.
   5. **Close.** Every connection is closed and the stage's lifetime lock let go: the handles
      are drained.
   6. **The stage's leftovers.** The stage's `-wal` must be absent or empty and its `-journal`
      absent. A WAL holding frames refuses: "the prepared copy's WAL still holds frames;
      nothing was restored." The `-shm`, an empty `-wal` and the stage's lock files stay in the
      stage and go with it.
   7. **Cancellation.** The command's context is asked between these steps; a migration step's
      statements are not cut midway. A stop refuses with nothing live touched.
3. **B6. Promote only the checkpointed database.**
   1. The staged file's mode is set through its open handle to the live `bridge.db`'s mode, else
      `0o644`, the store's own (`internal/manifest/store.go:361`), and its content synced.
   2. `fsutil.RenameNoReplace(<stage>/bridge.db, <dataDir>/bridge.db-restore)`, then the barrier
      on the data directory (§3.1). Each failure refuses:
      - an entry at that name: "occupied", naming it;
      - `ErrNoReplaceUnsupported`: "this filesystem has no rename that never replaces";
      - `EXDEV`.
   3. The stage's known entries are removed, then the stage itself, then the barrier again.
4. **B7. Read-only validation and read-back**, before any live move. Only the data directory's
   lock, the store hold and the source lock are held.
   1. **The read-only check.** `checkSQLite` over `bridge.db-restore` through the snapshot
      reader (`immutable=1`; `internal/backup/verify_db.go:161-188`): `quick_check`, or
      `integrity_check` and `foreign_key_check` with `--full`, answering ok;
      `RequiredSchema(LadderTop)`; the epoch and the coverage key read back equal to B5's.
   2. **The prepared fact.** The file's size and SHA-256, streamed through a handle of its own,
      which then syncs it.
   3. **Any failure or stop** removes `bridge.db-restore` and refuses with nothing restored.

**Defined before the first live move:**
- free space (§2.11);
- ownership: B4's owner, B6's mode;
- the read-only validation and the read-back (B7);
- the checkpoint's answer (B5.4).

Each is decided before C1. The original database is never opened by SQLite: it is only
`Lstat`'ed, read for its hash and synced through a plain file handle (§3.2).

### 2.6 Two admissions: the install marker first, then `bridge.yaml`

Both admissions take the install marker's hold first (`holdRestoreMarker`,
`internal/backup/restore_store.go:97`, whose 30 s wait no restore context stops), then
`bridge.yaml`'s turn (`config.LockFile`, 5 s). That is main's order (`internal/backup/backup.go:544-546`).

**The first admission (B3), after B2:**
1. The marker's admission refuses, writing nothing:
   - under a veto of this version's migrations;
   - under a hold (probation after a start that did not end cleanly);
   - where an armed install replaces this version (`ErrRestoreByPreviousVersion`;
     `internal/updater/disarm.go:292-347`).
2. `configStillAsRead` (`internal/backup/backup.go:1041-1054`) against A2's bytes and the turn's
   own read.
3. The root form, from B2's bytes against the turn's (§2.7).
4. The config turn is let go, then the marker hold, each once.

**Why both go before the preparation.** The staged open may take `update-state.lock` (B5.2). A
writer that takes the marker's lock and then `bridge.yaml`'s is the order every writer that
takes both keeps; `TestAWriterOfTheMarkerThenTheConfigMeetsNoLockCycleBesideARestore`
(`internal/backup/store_exclusion_round4_test.go:63`) drives one beside the full restore. Such a
writer would hold the marker while waiting for a `bridge.yaml` lock the restore held, while the
staged open waited for the marker: a cycle ended only by a wait running out. With both let go,
the writer goes through, and the staged open waits at most for it.

**The final admission (B8), after B7.** The marker's hold, then the config turn, and under both:
1. The marker's admission again.
2. `configStillAsRead` against A2's bytes and the new turn's read.
3. The root form again, B2's bytes against the new turn's.
4. The executable's SHA-256 again, which must equal A6's.
5. `bridge.db-restore`, by `Lstat`: a regular file of the prepared size. Its bytes are proven
   again after the install (C5).
6. **The last ask of the command's context.** A stop here removes the prepared file and refuses,
   nothing restored.
7. **The store-change record,** `recordRestoredStore` (`internal/backup/restore_store.go:123`).
   Where an install is armed and this version is not its backup's, it records `DataDirOpenedBy`
   and `StoreMigratedBy` durably, whatever the snapshot's version, the ladder's top included.
   Every rollback then refuses (`internal/updater/probation.go:236-241`;
   `internal/updater/configcheck.go:501-503`).
   - A refusal here (veto, hold, previous version, a marker that cannot be written) removes the
     prepared file and refuses: nothing moved.
   - A record that landed stays. It only keeps a rollback off a store this version meant to
     change, as a migration that began does.

**From the record on, the command's context stops nothing.** Every later step runs on a context
that never ends (`context.WithoutCancel`). An interrupt from the terminal is noted and said at
the end, never obeyed, through the last barrier of the swap or of its put-back.

**The marker's hold is let go once C2's barrier has answered:** the journal stands and is
durable, so every install that comes refuses (§3.7). **The config turn is let go once C6's
barrier has answered** (`installed`), or once an in-process put-back has ended: the root form
decided at B8 holds until the restored database is in place.

### 2.7 The root form, from verified settings bytes

The scanner stores a path bare under one root, and as the root's folder name, `/`, then the path
under several (`internal/manifest/scanner.go:983`, `:3961-3971`). A database indexed under one
form is meaningless under the other.

**The evidence, from the snapshot's side:**
- only B2's bytes, which equal `bridge.yaml`'s baseline;
- decoded by `config.FileLibraryRoots(<config>, bytes)`, new: `LibraryRootsOf`
  (`internal/config/rootsof.go:24`) without its `BRIDGE_LIBRARY_ROOTS` step, every root resolved
  against the live config's directory;
- absent, unlisted, changed or undecodable refuses: "the snapshot cannot show which library form
  its database was indexed under", naming the full restore.

**The live side:** the turn's own bytes, through the same reader.

**The comparison:**
- one side with more than one root against the other with one or none refuses;
- one or none on both sides is one form;
- several on both: the multisets of `filepath.Base` of each root must be equal byte for byte;
- a name that is empty, `.`, `..` or holds a separator refuses as unproven;
- routed rows take no part.

**Residuals, said in `docs/backup.md`:**
- an override in either environment takes no part;
- a single root moved elsewhere is restored;
- the capture is not atomic across files.

**On that last residual:**
- *How it bites.* A snapshot whose settings were changed from one root to two between the
  database's capture and the settings' capture carries two good baselines, and its form is the
  settings'.
- *What the restore says.* The prompt and the success output say that the form was checked
  against the snapshot's `bridge.yaml`, never against its database's rows (T26).
- *Deferred.* Making the capture atomic.

### 2.8 What a stop does, step by step

| Where | A stop (Ctrl-C) does | What remains |
|---|---|---|
| A1 to A11 (fresh path) | the command ends, exit 1 | nothing written but lock files |
| A7r to A9r (recovery path) | the command ends, exit 1 | the journal and the layout as they were |
| B0 to B7 | B927's reads give up within `StopWriteBound` (2 s) of the stop, once beside a destination that answers. The stage and `bridge.db-restore` are removed. Refused: "stopped before it restored anything" | the live set untouched; a stage a given-up read was writing is named and removed when its read returns, or left behind if the process ends first. The next fresh run removes it (B0) |
| B8, before the record | refused, the prepared file removed | the live set untouched |
| from the record to the last barrier | not obeyed | the run ends at its journal's end, or at a stop the crash table names (§3.5) |

### 2.9 The wire: the epoch, and the delta it decides (mechanism 2)

**Preparation** gives the prepared copy a fresh backup epoch and restarts its coverage in one
transaction (B5.3). The reset reads `MAX(now, MAX(indexed_at)+1, MAX(deleted_at)+1, coverage+1)`
before it deletes every tombstone (`internal/manifest/deletion_journal.go:175-188`). The restored
history's coverage start C is therefore past every stamp the snapshot holds and past the
restore's clock.

**Responses.** The built (`BuildManifest`, `internal/manifest/scanner.go:4636`, used by tests),
streamed (`writeManifestGated`, `:4776`, written after `generatedAt` at `:4841`) and paged
(`buildManifestPageGated`, generatedAt at `:4988`) manifests all carry a top-level `epoch`: the
store's backup epoch. It is omitted, with one log line, where it cannot be read. `Manifest` gains
`Epoch string` with `json:"epoch,omitempty"` (`internal/manifest/types.go:634-687`).
`/v1/health.features` gains `manifestEpoch` unconditionally, so 41 keys become 42
(`internal/api/api.go:2067-2368`; `TestHealthFeaturesCompleteSet`).

**Requests.**
- A delta (`since` set) may send `epoch=`. `safeQuery`'s `q.Has("epoch")` decides whether it was
  sent, so an empty value counts as sent (`internal/api/api.go:2711`).
- `epoch` on a request without `since` is ignored. That includes the paged path, which takes no
  `since` (`:2715`, `:2722-2737`).
- `manifest.ClientEpoch{Value, Sent}` reaches `Provider.WriteManifest` (`internal/manifest/provider.go:191`)
  and the builders. An epoch-aware test entry beside `BuildManifest` asks the same decision.

**The decision.** One read transaction holds the epoch, C, `W = MAX(indexed_at)`,
`D = MAX(deleted_at)`, and the store's clock (`s.now()`) read inside it:

| The request | Covered (tombstones listed) | Rows and tombstones listed |
|---|---|---|
| no `epoch` | `since >= C`: today's `DeltaSinceCovered` (`internal/manifest/deletion_journal.go:275-288`), unchanged | `indexed_at > since`, `deleted_at > since`: unchanged |
| `epoch` sent, empty or another history's | never: `deltaIncomplete: true`, no `deleted` | rows past `since`, as today |
| `epoch` sent, this history's | `C < since <= G`, where `G = MAX(now, W, D, C)` | from the cursor inclusive, `> since − 1 ns` |
| `epoch` sent, and the store's cannot be read | never: `deltaIncomplete: true`, no `deleted` | rows past `since`, as today |

**Why G, and why inclusive.**
- *What G bounds.* A cursor this history issued is either a `generatedAt`, which is a clock
  reading, or a watermark (`library.changed`'s `indexedAt`, `PROTOCOL.md:1573`), which is a
  stamp. Either is at most G now, while the clock has not stepped back since.
- *Above G.* A cursor past G came from another history, or from before a step back the clock has
  not yet passed, and it reads `deltaIncomplete`.
- *At G.* A cursor equal to the clock's present tick is covered: Windows' coarse clock makes
  `since == now` routine, which is how the strict guard failed there.
- *Strictly above C.* A coverage reset (a mass removal, or a change between one root and
  several) stamps C at the clock's present tick where nothing is stamped later, and deletes
  every tombstone (`:175-188`). A cursor taken in that same tick, before the reset, would read
  covered and list nothing. Under an epoch a cursor equal to C therefore reads
  `deltaIncomplete`; with none it keeps today's answer, covered, as the examples show.
- *Why inclusive.* Every write is stamped `MAX(now, W+1, D+1, C+1)` (`:86-94`), so a write in the
  same tick as the cursor's issue is stamped at the cursor itself, which `> since` would miss.
  Listing from the cursor inclusive lists that write. Doing so again is idempotent for a client:
  it upserts a row it may hold and removes a path it may already have removed. A path added again
  after its removal holds no tombstone, since `clearTombstoneSQL` at `:165` drops it.

**Examples at each boundary** (each a row of the test of §6):

| Case | Answer |
|---|---|
| Clock frozen at T above every watermark; a this-epoch cursor at T; no write since | covered, nothing listed |
| The same, then a removal stamped T | covered, and the tombstone at T listed |
| The same with strict `> since` | the tombstone missed: the control |
| The same, then a mass removal resetting coverage at T | `deltaIncomplete` |
| No `epoch`, the same reset at T | covered, as today: the reset's removals are not listed |
| A this-epoch cursor 1 min past the clock, nothing stamped there | `deltaIncomplete` |
| No `epoch`, `since` 1 min in the future | covered, as today |
| A cursor sent after a restore with the epoch it had before it | `deltaIncomplete` (another history's epoch) |
| No `epoch`, cursor below the restored C | `deltaIncomplete`, as today |
| B919, B921 | §1.4 |

**The protocol.**
- **`PROTOCOL.md`'s manifest section** gains the `epoch` member, the `epoch` parameter and two
  reasons for `deltaIncomplete`: another history's epoch, and a cursor past anything this
  history issued. It stays additive; `ProtocolVersion` stays 1.
- **The B489 goldens keep their bytes.** Their comparisons drop `epoch` as they drop
  `generatedAt` (`internal/manifest/golden_wavpack_ape_test.go:73-81`), and
  `TestTheStreamedManifestIsTheBuiltOneInEveryView`
  (`internal/manifest/format_view_test.go:281`) compares both with it.
- **The iOS mirror lands with the implementation:** `docs/BridgeProtocol.md` byte-identical,
  its DTO and its fixtures.
- **The app sends `epoch` only with a cursor the bridge issued** (`generatedAt` or `indexedAt`).
  An app that sent it with its phone clock's cursor would read `deltaIncomplete` on every delta
  while that clock runs ahead, the parked defect again (B926). `PROTOCOL.md` says so, and the
  app's mirror takes `generatedAt` as its cursor in the release that starts sending `epoch`.

### 2.10 Absent, empty, damaged and unreadable originals

| An original | At A9 | At C0 | Moved | Put back |
|---|---|---|---|---|
| `bridge.db` absent | recorded absent; the prompt says there is none | recorded absent | the prepared file is installed at a free name | the name left absent |
| any original empty (0 bytes) | its size, 0 | SHA-256 of nothing; synced | yes | yes, its 0 bytes checked |
| `bridge.db` damaged | its size | its bytes hashed as they are; never opened by SQLite | yes | yes, byte for byte |
| a sidecar with no `bridge.db` | as found | as found | yes | yes |
| one this user cannot read (EACCES; a Windows sharing violation past atomicwrite's retries) | **refused before the prompt**, naming it and saying to run the command as the user the service runs as | if it became unreadable since: refused before C1, nothing moved; the store-change record stays and is harmless | no | — |
| a link, a directory or another kind at any of the four names | **refused before the prompt** (`OpenStore` refuses a link there too, B262) | — | no | — |

### 2.11 Free space, and the owner of what the restore makes

**Free space (A10).**
- `transcode.AvailableDiskSpace(<dataDir>)` (`internal/transcode/projection_unix.go:41`, Windows
  `:44`) must be at least twice the database's baseline plus 16 MiB. That covers the staged copy
  and the WAL its migration and checkpoint write; the prepared file is the copy renamed, and
  every archive move is a rename.
- **A size that cannot be read refuses:** "the free space beside the database could not be read;
  nothing was restored". Nothing on main checks free space today: B927's record says so.

**Ownership.** Under a root run:
- every directory the restore makes goes through `fsutil.Mkdir`, which gives it its parent's
  owner;
- every file the restore writes is staged with `fsutil.KeepOwner` against the file it replaces,
  or else its directory;
- the harvest's rewrite goes through a staged write with `KeepOwner` (§4.7);
- moved originals keep their own owner and mode, being renamed, never copied.

**Modes:**

| What | Mode |
|---|---|
| The stage, `restore-originals/` and `<run>/` | `0o700` |
| The journal and the run record | `0o600` |
| The prepared file | the live database's mode, else `0o644` |

## 3. State machine and records

### 3.1 Names, records, writes and barriers

**Fixed names**, all in `<dataDir>` but where shown:

| Name | What it is | Made at | Gone at |
|---|---|---|---|
| `bridge.db`, `bridge.db-wal`, `bridge.db-shm`, `bridge.db-journal` | the live set; before C3 the originals | — | moved at C3 and C4; back at P2 and P3 |
| `.restore-stage-<run>/` | the private stage: the copy, its migration's WAL, `-shm` and lock files | B4 | B6, or a later fresh run's B0 |
| `bridge.db-restore` | the prepared file | B6 | C5, renamed to `bridge.db`; P6 or B0 after a put-back |
| `.bridge.db-restore-record.tmp-<run>-<8 hex>` | the run record's staged bytes, under a name of this attempt's | C1 | C1's rename; B0 |
| `restore-originals/` | the archive's root, a sibling of `backups/` | C1 | never by the bridge |
| `restore-originals/<run>/` | one run's folder | C1 | by the operator; or P6, where its record is all it holds |
| `restore-originals/<run>/restore.json` | the run record, immutable | C1 | as its folder |
| `restore-originals/<run>/bridge.db` and its three sidecars | the originals moved | C3, C4 | P2, P3 |
| `bridge.db-restore.json` | the journal | C2 | C8 or P5 |
| `.bridge.db-restore.json.tmp-<run>-<8 hex>` | the journal's staged bytes, under a name of this attempt's | C2, C6, P0 | their rename; a leftover by R4, B0, C9 or P6 |
| `.atlas-harvest-restore.tmp-<run>-<8 hex>` | the harvest's rewrite, staged | C7 | its rename; a leftover by R4, B0, C9 or P6 |
| `.bridge-restore-barrier` | a name the barrier is asked about, never made | — | — |

**The two records.** Format 2 (format 1 is the parked branch's, refused as another build's). The
journal holds exactly these members, in this order. The run record holds the same members but
`phase`.

```json
{
  "format": 2,
  "run": "2026-12-05T10-15-00Z-3fa9c2d1",
  "phase": "forward",
  "creator": {"version": "0.2.5", "executableSHA256": "<64 lower-case hex>"},
  "startedAt": "2026-12-05T10:15:00Z",
  "snapshot": "2026-12-01T03-00-00Z",
  "prepared": {"size": 104857600, "sha256": "<64 lower-case hex>"},
  "originals": [
    {"name": "bridge.db", "present": true, "size": 98566144, "sha256": "<64 lower-case hex>"},
    {"name": "bridge.db-wal", "present": true, "size": 4120032, "sha256": "<64 lower-case hex>"},
    {"name": "bridge.db-shm", "present": true, "size": 32768, "sha256": "<64 lower-case hex>"},
    {"name": "bridge.db-journal", "present": false}
  ]
}
```

- **`phase`** is the journal's one mutable member: `forward`, `installed` or `puttingBack`.
- **`snapshot`** is the snapshot folder's base name, for the operator's words alone. No decision
  and no path is made from it.
- **`startedAt`** is informational too.

**Binding.** The two records are one run's when all of these hold:
- the journal's `run`, the run record's `run` and the folder's name are one string;
- `creator`, `startedAt`, `snapshot`, `prepared` and `originals` are equal member for member.

The run record is written once, at C1, and never rewritten. A journal alone, a record alone, or a
pair that differs in any member is unreadable evidence: the command stops, and the recipe of §5.3
starts from what reads.

**Strict parsing**, of either record:
1. **`Lstat` first.** It must be a regular file of at most 64 KiB. A link, a directory or any
   other kind is "does not read", never followed.
2. **The read.** Opened with `fsutil.OpenAsFile`, which refuses a named pipe at once, through
   `atomicwrite.ReadWithRetryCtx`, and read through a bound of 64 KiB plus one byte.
3. **One JSON object.** A `json.Decoder` with `DisallowUnknownFields`, and nothing but white space
   after the object.
4. **Every member present with its type,** and:
   - `format` is 2;
   - `run` matches `^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}-[0-9]{2}-[0-9]{2}Z-[0-9a-f]{8}$`;
   - `phase` is one of the three in the journal, and absent from the run record, where it would
     be an unknown member;
   - `creator.version` is 1 to 128 bytes of printable ASCII;
   - every hash is 64 lower-case hex;
   - every size is at least 0, and `prepared.size` above 0;
   - `originals` holds exactly the four names, in that order, each with a size and a hash where
     present and neither where absent;
   - the prepared hash differs from every present original's, since a prepared copy equal to an
     original could not be told apart from it (C0 refuses such a pair before C1).
5. **No path is built from a record** but `restore-originals/` and the validated `run`.

**The first publication of each record** (the run record at C1, the journal at C2):
1. Stage the bytes in `<dataDir>` with `O_CREATE|O_EXCL` at `0o600`, under a name of this
   attempt's (the run's name, then 8 random hex digits, drawn again on a collision), so that a
   leftover of an earlier attempt never blocks it. Give them the owner by `fsutil.KeepOwner`
   against `bridge.db` (else the data directory).
2. Write, `Sync` and close.
3. `fsutil.RenameNoReplace(staged, target)`.
4. The barrier.

Staging the run record in `<dataDir>` makes its rename into `<run>/` the first cross-directory
rename, on the very pair the originals will take: an `EXDEV` or `ErrNoReplaceUnsupported` refuses
at C1, before any original moves.

**A phase's replacement** (C6 `installed`, P0 `puttingBack`):
1. Stage as above.
2. `atomicwrite.RenameWithRetryUnsynced(staged, journal)` (`internal/atomicwrite/atomicwrite.go:491`).
   It replaces; it takes no context and so can never be cancelled; it retries every error on the
   0, 50, 100, 200 and 400 ms schedule.
3. The barrier on `<dataDir>`.

A replacement that fails past its schedule leaves the old phase (the staged file removed) and
stops.

**A removal** (C8, P5): `os.Remove(journal)`, then the barrier on `<dataDir>`.

**The barrier.** `restoreBarrier(dataDir, dir)` is `atomicwrite.ProbeDurable(dataDir,
dir/.bridge-restore-barrier)` (`internal/atomicwrite/atomicwrite.go:870-895`): it syncs `dir` and
each directory above it up to `<dataDir>`, an overlay's copy-ups included, and writes nothing.
The order for each operation:

| After | The barrier | Why that order |
|---|---|---|
| a rename into `<run>/` (C1's record, C3, C4) | on `<run>/`, which syncs `<run>/`, then `restore-originals/`, then `<dataDir>` | the destination first, then the source |
| a rename out of `<run>/` (P2, P3) | on `<dataDir>`, then on `<run>/` | the destination first, then the source |
| a rename within `<dataDir>` (C2, C5, C6, P0, P1, the harvest's), and every removal there (C8, P5) | on `<dataDir>` | one directory |
| the promotion out of the stage (B6) | on `<dataDir>` | the destination; the stage is removed next, and a leftover of it is B0's |
| any record, the prepared file, the harvest's rewrite | the file's own `Sync` before its rename | content before the name that publishes it |
| each original (C0) | its own handle's `Sync` before it moves | its content durable before any rename |

**What a barrier's answer means:**
- **`ErrNoDirectoryBarrier`** (Windows, where `fsutil.SyncsParentDir` is false) is taken as done
  and said once in the output: B920.
- **Any other error** (`ErrBarrierFailed`, `ErrVolatile`, `ErrMediumUnknown`, an open's error)
  stops the run before the next dependent operation, the journal kept where one stands.
- **At A10 the barrier is probed** on `<dataDir>`, so storage that refuses it is refused before the
  prompt, with nothing written.

**The executable's SHA-256** (A6, and again at B8):
- **On Linux,** `/proc/self/exe`: the image this process runs, even after its path was replaced.
- **Elsewhere,** `os.Executable()` resolved by `filepath.EvalSymlinks`, opened with
  `fsutil.OpenAsFile` and hashed.
- **One read of the program,** tens of megabytes.
- **Where it cannot be read,** the restore refuses: "the restore cannot tell which program is
  running; nothing was restored".

### 3.2 The forward swap, C0 to C9

All of it runs after B8's record, on a context that never ends.

1. **C0.** Each of the four names in turn:
   1. `Lstat`; a present one must be a regular file.
   2. Opened for reading through `fsutil.OpenAsFile`, or with `O_RDWR` on Windows, whose
      `FlushFileBuffers` needs it.
   3. Hashed, synced through that handle, and closed (the parked `readAndSyncOriginal`,
      `parked:internal/backup/restore_journal.go:456-487`).
   - The prepared hash must differ from every present original's.
   - Anything else stops with nothing moved: the prepared file is removed, and the store-change
     record stays.
2. **C1.** The archive's folder and the run record:
   1. `restore-originals/` is made by `fsutil.Mkdir` where missing (a link or another kind
      there refuses), with the barrier on `<dataDir>`.
   2. `<run>/` is made by `fsutil.Mkdir`, which is exclusive (an entry there refuses), with the
      barrier on `restore-originals/`.
   3. The run record is published (§3.1).
3. **C2.** The journal is published at `forward`. Once its barrier answers, the install marker's
   hold is let go.
4. **C3.** Each present sidecar in turn (`bridge.db-wal`, `bridge.db-shm`, then
   `bridge.db-journal`): `fsutil.RenameNoReplace(<dataDir>/<name>, <run>/<name>)`, then its
   barrier.
5. **C4.** `bridge.db`, where present, the same way.
6. **C5.** The install:
   1. `Lstat` the four live names: all must be absent.
   2. `fsutil.RenameNoReplace(bridge.db-restore, bridge.db)`, then the barrier on `<dataDir>`.
   3. `Lstat` the three sidecar names again: still absent.
   4. Read back: the live `bridge.db` is a regular file of the prepared size and SHA-256.
7. **C6.** The phase is replaced by `installed`. Once its barrier answers, the config turn is let
   go.
8. **C7.** The harvest's rewind (§4.7), durable.
9. **C8.** The journal is removed, then the barrier on `<dataDir>`.
10. **C9.** The staged names of §3.1 this run left are removed, each a regular file. The output
    (§4.3).

**When a forward step fails:**

| Failure | What follows |
|---|---|
| C1 fails before its record's rename | refused, nothing moved; the prepared file removed; a folder holding at most its record may stay (rows 8 and 9 of §3.5) |
| C2's rename fails | refused, nothing moved, the prepared file removed |
| C2's barrier fails once the rename landed | stop, the journal kept; recovery puts back, moving nothing, and removes it |
| A move in C3, C4 or C5 is refused before C5's rename has landed: a sharing violation past `RenameNoReplace`'s five tries, `EXDEV`, `ErrNoReplaceUnsupported`, an entry where none was due | the in-process put-back (§3.3) runs at once, with the same classification |
| Any barrier in C3 to C5 fails | stop where the run is, the journal kept: the storage the put-back would use is the one that failed |
| C5 finds a sidecar after the install, or a read-back that differs | stop, the journal kept at `forward`. Recovery's classification refuses a sidecar beside the prepared copy, so the operator moves it out of the data directory, and the command puts back |
| C6's replacement fails past its schedule | stop at `forward`; recovery puts back (the cost of never resuming forward) |
| C7 fails | stop at `installed`, nothing moved: "the database is restored; the harvest's sync position could not be rewound" (§4.6); recovery finishes |
| C8 fails | stop at `installed`; recovery finishes |

### 3.3 Recovery: reads, classification, finish and put-back

The recovery path is A1 to A6, then:

1. **R0.** Read the journal and the run record it names, both strictly, and check that they are
   one run (§3.1). Otherwise refuse, nothing moved, naming what does not read.
2. **R1. The creator check.** `creator.version` must equal `version.ServerVersion` byte for byte,
   and the running executable's SHA-256 must equal `creator.executableSHA256`. Otherwise refuse
   with the exact-build remedy (§5.2).
3. **R2. The durable-phase barrier.** The journal's content is synced through its own handle, then
   the barrier on `<dataDir>`. A failure stops with nothing moved.
   - *Why.* A process death keeps a phase whose rename was never synced. The finish's harvest
     write (C7) is in the same directory, and its barrier would make the phase durable too, but
     only after the write. Without R2, a power loss after C7's rename and before its barrier
     could keep the rewind and lose `installed`, and the recovery would then put back over a
     rewound harvest. R2 makes the phase durable before anything changes under it (T20's
     continued rows).
4. **R3. The layout and its classification**, read-only (§3.4). Each of the four names is read at
   its live place and in `<run>/`, and `bridge.db-restore` too:
   - by `Lstat`;
   - a regular file is hashed through its own `fsutil.OpenAsFile` handle;
   - a link, a directory, another kind or a file this user cannot read is a fact of its own,
     never followed and never hashed.
5. **R4. The prompt**, then R0 to R3 again. The plan consented to must equal the plan read again:
   the same run, phase and action, and every name's class. Otherwise stop: "the unfinished
   restore changed after it was described; nothing was moved; run the command again".
6. **Then, before any write,** the leftovers of this run's staged names are removed, each a
   regular file (§3.1).

**Cancellation in the recovery.** R0 to R4 obey the command's context: a stop there ends the
command with nothing moved. From the consent's second reading on, the recovery runs on a
context that never ends, through its last barrier, as the fresh run does from its record.

**The finish (`installed`).** It requires all of these:
- the live `bridge.db` is a regular file of the prepared size and SHA-256;
- the three live sidecar names are absent;
- `bridge.db-restore` is absent;
- in `<run>/`, every original recorded present is there with its recorded size and SHA-256, and
  every one recorded absent is absent.

Then C7, C8 and C9. Any difference stops, with nothing moved and the journal kept, naming what
differs: an archived WAL removed after the consent included (§6, the manual-recovery case).

**The put-back (`forward` or `puttingBack`).** Once every name has a class:

1. **P0.** `puttingBack` is published by replacement, unless the journal says it already.
2. **P1** (P:aside). Where the live `bridge.db` is the prepared copy:
   `fsutil.RenameNoReplace(bridge.db, bridge.db-restore)`, then the barrier on `<dataDir>`.
3. **P2.** Where `bridge.db` is in `<run>/`: `fsutil.RenameNoReplace(<run>/bridge.db,
   bridge.db)`, then the barrier on `<dataDir>`, then on `<run>/`.
4. **P3.** Each sidecar in `<run>/` in turn, in the reverse of C3's order (`-journal`, `-shm`,
   `-wal`), the same way, each with its barriers.
5. **P4. The whole set, read again:**
   - every original recorded present is at its live name with its recorded size and SHA-256;
   - every one recorded absent is absent at its live name;
   - none is left in `<run>/`.

   A difference stops, `puttingBack` kept.
6. **P5.** The journal is removed, then the barrier on `<dataDir>`.
7. **P6. Cleanup.** A failure here is said, never a stop:
   - `bridge.db-restore` is removed where it is a regular file of the prepared SHA-256;
   - `<run>/restore.json` and `<run>/` are removed where the record is all the folder holds;
   - the staged-record names are removed.

Every move in P1 to P3 is a rename that never replaces. An entry made at a target since the
classification stops the put-back with `puttingBack` kept, naming it, and the next run classifies
again. The in-process put-back after a failed forward move is this same routine, from R3, with
no prompt.

### 3.4 The classification

Notation, for each name:
- `r` is the record's fact: a size and SHA-256, or absent.
- `L` and `A` are what stands at the live name and at `<run>/<name>`: absent, a regular file (with
  its size and SHA-256), or *other* (a link, a directory, any other kind, or a file that cannot be
  read).
- `= r` means a regular file with `r`'s size and SHA-256.
- `= p` means a regular file with the prepared size and SHA-256.

| `r` | `L` | `A` | Class |
|---|---|---|---|
| present | absent | `= r` | archived: to be returned |
| present | `= r` | absent | back already |
| present (`bridge.db` only) | `= p` | `= r` | archived, the prepared copy at its name: aside, then returned |
| absent | absent | absent | absent, as recorded |
| absent (`bridge.db` only) | `= p` | absent | the prepared copy at its name: aside |
| any | other | any | **stop**: no regular file at a live name |
| any | any | other | **stop** |
| present | `= r` | `= r` | **stop**: duplicate |
| present | absent | absent | **stop**: missing from both places |
| present (`bridge.db`) | `= p` | absent | **stop**: the original is in neither place, the prepared copy at its name |
| present | another file (not `r`, nor `p` for `bridge.db`) | any | **stop**: changed or unknown |
| present | any | a file that is not `r` | **stop**: changed in the archive |
| absent | a file (for `bridge.db`, one that is not `p`) | any | **stop**: an entry where none was due |
| absent | any | a file | **stop**: an entry in the archive where none was moved |

**Across names:**
- **Where the prepared copy is at `bridge.db`:**
  - `bridge.db-restore`, the aside's target, must be absent;
  - no sidecar may be back already: "a sidecar stands beside the prepared copy: something opened
    it, or put it there".
- **Where it is not at `bridge.db`:** `bridge.db-restore` must be absent or `= p`.
- **`installed` takes one layout and no other:**
  - `bridge.db` archived with the prepared copy at its name (or, recorded absent, just the
    prepared copy there);
  - each sidecar archived or absent as recorded;
  - `bridge.db-restore` absent.

  Any other layout under `installed` stops. Nothing is ever put back from `installed`.
- **`forward` and `puttingBack` put back** any layout in which every name has a class.

### 3.5 The crash table

Shorthand:
- `db`, `wal`, `shm` and `jnl` are `bridge.db` and its three sidecars.
- *L* is the live set and *A* is `restore-originals/<run>/`.
- *prep* is `bridge.db-restore`; *stage* is `.restore-stage-<run>/`.

Opener answers:
- **opens:** no journal stands; serve, a CLI command, a doctor probe or a live snapshot opens the
  live database.
- **refused:** `ErrRestoreIncomplete` before anything is made. The journal is asked under the
  hold, before `Precreate`, so no empty store appears.

Doctor answers:
- **ok:** nothing kept, or *n* sets kept.
- **fail:** a journal stands; the line names the command.

*Fresh* is the restore run again with its snapshot. *Recover* is the command with no snapshot.
Rows marked † are layouts a power loss can also leave, a barrier earlier.

Rows 12 to 14 are for each sidecar that was present: one recorded absent has no row, and its
name stays absent throughout. A kill just after a staging (rows 18, 21 and 26) leaves that
attempt's staged name, which the next run removes before it writes (R4's sixth step).

| # | Stopped | Phase | *L* | *A* | prep / stage | Opener · doctor | Next | Ends as |
|---|---|---|---|---|---|---|---|---|
| 1 | A1 to A11 | none | as before | none | none | opens · ok | fresh | as before, or restored |
| 2 | B0, B1, B2, B3 | none | as before | none | none, or leftovers going | opens · ok | fresh (B0 removes leftovers) | as row 1 |
| 3 | B4, B5: stage made, copied, prepared | none | as before | none | stage | opens · ok | fresh | as row 1 |
| 4 | B6, before its rename / after it | none | as before | none | stage / prep, † stage | opens · ok | fresh | as row 1 |
| 5 | B6's stage removal; B7 | none | as before | none | prep | opens · ok | fresh | as row 1 |
| 6 | B8, before / after its record | none | as before | none | prep; the marker's record may stand | opens · ok; every rollback refuses on the record (harmless) | fresh | as row 1 |
| 7 | C0 | none | as before, synced | none | prep | opens · ok | fresh | as row 1 |
| 8 | C1: `restore-originals/` or `<run>/` made, the record staged | none | as before | empty `<run>/` | prep, staged record | opens · ok (a folder with no original is not counted) | fresh | as row 1; the empty folder stays |
| 9 | C1: the record renamed in, before / after its barrier | none | as before | record only, † empty | prep | opens · ok | fresh; the no-snapshot command says the folder moved nothing | as row 1; the record-only folder stays |
| 10 | C2, before the journal's rename | none | as before | record only | prep, staged journal | opens · ok | fresh | as row 9 |
| 11 | C2, after the rename, before / after its barrier | `forward`, † none | as before | record only | prep | refused · fail (†: opens · ok) | recover (†: fresh) | P0 to P6: nothing to move; the original set (†: as row 10) |
| 12 | C3 `wal`, before / after its rename, before / after its barrier | `forward` | `db`, `shm`, `jnl` (+ `wal` before, † after) | `wal` after | prep | refused · fail | recover | the original set, `wal`'s bytes back |
| 13 | C3 `shm`, the same three sides | `forward` | `db`, `jnl` (+ `shm` before, †) | `wal`, `shm` after | prep | refused · fail | recover | the original set |
| 14 | C3 `jnl`, the same three sides | `forward` | `db` (+ `jnl` before, †) | sidecars | prep | refused · fail | recover | the original set |
| 15 | C4 `db`, the same three sides | `forward` | none (+ `db` before, †) | all | prep | refused · fail | recover | the original set, `db` returned first |
| 16 | C5, before its rename | `forward` | none | all | prep | refused · fail | recover | the original set |
| 17 | C5, after its rename, before / after its barrier; the read-back | `forward` | `db` = prepared (†: none) | all | none (†: prep) | refused · fail | recover: P1 moves the prepared copy aside | the original set |
| 18 | C6, the staged `installed` written | `forward` | `db` = prepared | all | none | refused · fail | recover | as row 17 |
| 19 | C6, after its rename, before its barrier | `installed`, † `forward` | `db` = prepared | all | none | refused · fail | recover: R2, then the finish (†: the put-back) | restored (†: the original set) |
| 20 | C6, after its barrier | `installed` | `db` = prepared | all | none | refused · fail | recover | restored |
| 21 | C7: the harvest's staged file, its rename, before / after its barrier | `installed` | `db` = prepared | all | none | refused · fail | recover: the rewind again, idempotent | restored |
| 22 | C8, before the removal | `installed` | `db` = prepared | all | none | refused · fail | recover | restored |
| 23 | C8, after the removal, before its barrier | none, † `installed` | `db` = prepared | all | none | opens the restored database (†: refused) · ok, 1 set kept (†: fail) | none (†: recover) | restored |
| 24 | C8, after its barrier; C9 | none | `db` = prepared | all | none | opens · ok | none | restored |
| 25 | R0 to R4: reads, R2's sync, classification, prompt, classification again | as found | as found | as found | as found | refused · fail | the same command | retryable with the phase it had (§3.6) |
| 26 | P0, the staged `puttingBack` written / renamed / before its barrier | `forward`, `puttingBack` after the rename (†: `forward`) | as found | as found | as found | refused · fail | recover | the original set |
| 27 | P0, after its barrier | `puttingBack` | as found | as found | as found | refused · fail | recover | the original set |
| 28 | P1, before its rename | `puttingBack` | `db` = prepared | all | none | refused · fail | recover | the original set |
| 29 | P1, after its rename (P:aside), before / after its barrier | `puttingBack` | none (†: `db` = prepared) | all | prep (†: none) | refused · fail | recover: no aside left to do | the original set |
| 30 | P2 `db`, before / after its rename, before / after each barrier | `puttingBack` | none before; `db` after (†: none) | the sidecars, and `db` before (†: `db`) | prep | refused · fail | recover | the original set |
| 31 | P3, each sidecar in turn, the same sides | `puttingBack` | `db` and those returned | the rest | prep | refused · fail | recover | the original set |
| 32 | P4, the whole set read again | `puttingBack` | the original set | record only | prep | refused · fail | recover: nothing to move, the check, then P5 | the original set |
| 33 | P5, after the removal, before its barrier | none, † `puttingBack` | the original set | record only | prep | opens the original (†: refused) · ok (†: fail) | none (†: recover) | the original set |
| 34 | P5, after its barrier; P6 partly done | none | the original set | record only, or none | prep, or none | opens the original · ok | none; the next fresh restore's B0 removes prep | the original set |

**A second interruption** is any row from 25 on, reached from any row from 11 on. The put-back
undoes the swap in reverse (P1 undoes C5, P2 undoes C4, P3 undoes C3 in its reverse order), so
each of rows 26 to 34 is a layout rows 11 to 18 can also leave, with `puttingBack` in place of
`forward`.
Classification decides it again from what stands, and puts back whatever is still archived. The
two-stage case the proof asks for is: row 17 (stopped at C5 before `installed`), then the
recovery stopped at row 29 (P:aside), then a third run with the snapshot gone, which ends at
row 34 (T19).

**Invariants, at every row:**
1. **Without a journal, the live set is whole:** the original set (every original at its name as
   recorded), or the restored set (the prepared file at `bridge.db`, no live sidecar, every
   original in `<run>/` with its bytes). Never a mix.
2. **Every original recorded present exists exactly once,** live or archived, with its recorded
   size and SHA-256. Rows 12 to 15 move each original by one rename, and `RenameNoReplace` makes
   no copy.
3. **The restored database never stands beside a sidecar it did not write while no journal
   stands.** C5 refuses one before and after its rename, and the finish refuses one.
4. **No recovery takes its direction from the layout.** `installed` finishes; anything else puts
   back.
5. **The journal goes only after the harvest's rewind is durable** (the finish), **or after the
   whole set has been read back** (the put-back).

### 3.6 Why a stop in classification is retried with the old phase

- **Classification writes nothing.** R3, and R4's second reading, only `Lstat`, open for reading,
  hash and (R2) sync: they rename, make and remove nothing. A process death or a power loss there
  leaves every entry and the journal as they were, and the next run reads the same phase and
  classifies again from the start.
- **Its stops write nothing either.** A stop in classification leaves the phase the journal had:
  an entry where none was due, a changed or missing original, an unreadable fact. The operator
  removes the cause, by the refusal's words, and runs the command again.
- **The order, classify then publish `puttingBack` then move, risks nothing.**
  - `forward` and `puttingBack` lead to one direction, so publishing first could change no
    outcome. It would only add a write to every stop.
  - Every move comes after P0's barrier either way.
  - A stop before P0 keeps the phase the forward run reached, which the doctor and the recipe
    read.
- **Why publish `puttingBack` at all.** Each of the put-back's layouts is one the forward swap
  also leaves, since it undoes the swap in reverse: with the prepared copy aside and `db` back,
  the sidecars still archived, the set looks as it does after C3. `puttingBack` tells every reader which direction moved them: the doctor, the
  recipe, and any later version that resumed forward from `forward`. Here both phases put back,
  so it is the record of the direction, held for invariant 4.

### 3.7 Locks during the swap, and why an install and a journal serialize

**What each step holds:**

| Steps | data dir lock | store hold | source lock | marker | config turn |
|---|---|---|---|---|---|
| A3 to A11 | held | held from A4 | | | |
| B0 to B2 | held | held | held from B1 | | |
| B3 | held | held | held | held | held |
| B4 to B7 | held | held | held | the staged open may take it, briefly, where a step is pending | |
| B8 to C2 | held | held | held | held | held |
| C3 to C6 | held | held | held | | held |
| C7 to C9 | held | held | held | | |
| R0 to P6 | held | held | | | |

The order is main's throughout: the data directory's lock, the store's hold, the source folder's,
the install marker's, then `bridge.yaml`'s (`internal/backup/backup.go:544-546`). Every hold is
let go once, at its step.

**The proof, within one data directory.** The restore publishes its journal (C2) while it holds
the install marker's lock it took at B8, and lets it go only once C2's barrier has answered.
Every install (`updater.Install`: `bridge update`, the console's, the auto-installer's) holds
that same lock (`update-state.lock`) from `internal/updater/install.go:500` through its swap. It
asks `InstallOptions.RestoreGuard` (new) after its latch (`:508`) and before `decideUnderLock`
(`:515`), so before it arms the marker (`:528-537`) or swaps (`:557`). One of the two takes the
lock first:

1. **The restore first.** When the install holds the lock, the journal stands, durably. The guard
   refuses: no marker armed, no binary swapped, no `.bak` made.
2. **The install first.** Its guard finds no journal; it arms (`installing`, `PreviousVersion` =
   the version it replaces), swaps and lets go. The restore's final admission then holds the
   lock and reads that marker.
   - The restore runs as the installed program: an install armed over this version refuses with
     `ErrRestoreByPreviousVersion` (`internal/updater/disarm.go:347`). Nothing moved; the
     prepared file is removed.
   - The restore runs as another program, a copy run from elsewhere: the install replaced a
     program this restore is not. The restore's record notes the store change in that install's
     marker, and the journal's creator names the program that runs it, which nothing replaced.
3. **The early check passed, the restore published since** (the install's check before its
   download found nothing). This is case 1 at the inner check.

The lock is one file per data directory, so there is no third order. Across data directories
nothing orders them (§1.4).

**Serve's rollbacks** need no lock of the restore's:
- The crash rollback asks the journal before the marker's lock
  (`cmd/bridge/serve_crashed_install.go:122`, lock at `:243`).
- The early rollback asks it under both locks (`cmd/bridge/serve_refused_install.go:183`).
- The boot rollback runs only after the store has opened (`cmd/bridge/main.go:4180`), which a
  journal refuses.
- All three run in serve, after serve holds `server.lock`, which the restore holds from A3 to its
  end. None runs beside a restore, and none starts while its journal stands.
- The console's install and its rollback run only in serve.

**The package direction.** `internal/manifest` imports `internal/updater`
(`internal/manifest/store.go:31`), so the updater is handed the journal's check as a function and
never imports it. `cmd/bridge` imports both, builds the check once (`restoreGuardFor(dataDir)`),
and sets it on every `InstallOptions` it makes:
- `bridge update` (`cmd/bridge/update.go:181`);
- the console's install (`cmd/bridge/main.go:2350`);
- the auto-installer (`:4763`).

A source test holds every such literal to it.

### 3.8 What a process death and a power loss each keep

- **A process death** (a kill, a crash, the OOM killer, Windows' `TerminateProcess`). Every system
  call that returned stays: a rename that landed stands, and bytes written are seen by the next
  process, synced or not. The layout is the row of §3.5 for the last step that completed, and
  the next command reads exactly that.
- **A power loss where directory sync is promised** (Linux, macOS). What stays is what each
  barrier made durable, and every file's content that was synced:
  - Every rename, record write and removal is followed by its barrier before the next dependent
    step. So at any instant at most one directory operation a later step depends on is not yet
    durable. A staged record's creation and the rename that publishes it count as one: the rename
    needs the file. A power loss therefore leaves the row of the last completed barrier, or the
    row after it (both rows of §3.5, marked †), or a staged name left over, which the next run
    removes (B0, C9, P6).
  - Content goes first: every record is synced before its name is published, every original
    before it moves, the prepared file before its promotion, the harvest's rewrite before its
    rename. No published name can hold unsynced bytes.
- **What the model assumes.** A rename is atomic across its two directories, as ext4, XFS, btrfs
  and APFS journal it. A filesystem that can keep half of a rename between two directories is
  outside every claim here, as it is outside SQLite's.
- **Windows** (B920). Process death as above. Power loss rests on NTFS's own ordering, with no
  claim.
- **A removal not yet synced when the process dies.** A kill between C8's (or P5's) removal and
  its barrier leaves no journal for the next process, though a power loss could still bring it
  back over whatever is written meanwhile. So every opener of the store that finds no journal
  while `restore-originals/` stands syncs `<dataDir>` before it goes on (`OpenStoreAdmitted`,
  one directory sync; serve's admission syncs it already, `internal/updater/disarm.go:490`).
  No write lands on the set before the removal is durable (T59).

## 4. The operator's recipe, and every refusal's words

### 4.1 Where the text goes

**`docs/backup.md`** gains one subsection under "## Restore" (`docs/backup.md:230`), after the
full restore's paragraphs (`:232-292`), with four parts:
- "### Restore the database alone" (§4.2);
- "#### When a restore of the database alone does not finish" (§4.2);
- "#### Running the build that began it" (§5.2);
- "#### Put the originals back by hand" (§5.3).

**Rules for that text:**
- It states completed guarantees only, and names a residual by its backlog id alone.
- Every command is written flags first, `--config` included.

**The words below** are the drafts the implementation copies. `<…>` marks what the command fills
in. A sentence in a command's output is that command's own; where `docs/backup.md` repeats one,
it repeats it verbatim.

### 4.2 `docs/backup.md`, drafted

```text
### Restore the database alone

When the library database is damaged, or you want an earlier library index back while keeping
everything else (paired devices, the TLS certificate, the settings, the console account and the
player), restore the database alone. Stop the bridge service and every other bridge command
first, then run:

    bridge restore --database-only --config /path/to/bridge.yaml /path/to/snapshot

Give the flags before the snapshot: a word after the snapshot is refused, with nothing done.

It restores from a snapshot whose database check reads VERIFIED (`bridge doctor`'s
`backup-verified` line names the newest one), and refuses any other before it asks you to
confirm, with nothing restored: a snapshot from a newer bridge, one whose database failed or did
not finish its check, one still being checked, and one whose record cannot be trusted. The other
files' check is shown and never required. With `--full` after `--database-only`, the database it
prepares is checked with SQLite's `integrity_check` and `foreign_key_check` rather than
`quick_check`.

It restores nothing else: the token store, the TLS pair, `bridge.yaml`, the console account, the
player's files and the library stay as they are. Once the restored database is in place it
rewinds the harvest's sync position, so the next harvest submits the restored library again, and
keeps its credential. Paired apps see the restored database as a new library history and make a
full sync.

The library must have the form the snapshot's database was indexed under: one root or none on
both sides, or several on both with the same folder names, exactly as written. The snapshot's own
`bridge.yaml`, unchanged since it was captured, says which form that was; this is checked against
that file, not against the rows of the snapshot's database. A snapshot without it, or whose roots
have another form, is refused with nothing restored, and the full restore, without
`--database-only`, puts the settings back with the database. A root set through
`BRIDGE_LIBRARY_ROOTS` takes no part in the comparison, and a single root moved elsewhere is
restored, its paths matching the files under the new root or not.

It needs free space beside the database for twice the snapshot's database, and refuses storage
that cannot sync a directory, with nothing restored. It prepares the snapshot's database in a
folder of its own in the data directory before any of your files moves: until then a stop
(Ctrl-C) leaves everything as it was. Once it begins to move files it runs to its end, and Ctrl-C
no longer stops it.

The files it replaces are kept, never deleted: `bridge.db`, and `bridge.db-wal`, `bridge.db-shm`
and `bridge.db-journal` where they were there, move unopened into a folder of their own,
`restore-originals/<run>/` in the data directory, beside `backups/`, with a record of each
(`restore.json`: its name, size and SHA-256). Backups never prune it and nothing the bridge runs
removes it; remove a folder once you no longer need it. `bridge doctor`'s `restore-originals`
line says what they hold. On Windows no directory can be synced, so each of the restore's steps
is atomic but not known to survive a power loss (backlog B920).

#### When a restore of the database alone does not finish

While it moves files, the restore keeps a journal, `bridge.db-restore.json`, beside the
database. While that journal stands the bridge refuses to start, every command refuses to open
the database, `bridge update` refuses to install, and `bridge doctor`'s `restore-originals` line
fails and names the way out. That is one command, with no snapshot, run with every bridge
process stopped:

    bridge restore --database-only --config /path/to/bridge.yaml

It reads no snapshot, so one removed since is no obstacle. It runs only as the build of the
bridge that began the restore, whose version and SHA-256 the journal records: any other refuses,
with nothing moved, and says how to run that one ("Running the build that began it", below). It
asks you to confirm, naming what it found, unless you give `--yes`.

- Where the journal says the restored database was in place, it checks that database and every
  original in its folder, rewinds the harvest's sync position, and removes the journal: the
  restore is finished.
- Otherwise it puts every original back where it was, the database first, each checked by its
  SHA-256, checks the whole set, and removes the journal. Nothing is restored: start the bridge
  on your original files, or restore again.

It stops with the journal kept wherever what it finds is not what the restore recorded, saying
what it moved and where each original is:

- an entry at a name where none was due (a file put there, or a `-wal` beside the restored
  database): move that entry out of the data directory, then run the command again;
- a journal or record it cannot read: put the originals back by hand (below);
- an original that is neither at its name nor in its folder, or one whose content changed:
  neither the command nor the steps below can put the set back whole. Put that file back, at
  its name or in its folder, then run the command again;
- a directory it could not sync: run the command again once the storage answers.

Removing the journal by hand, or running `rm bridge.db*`, is no recovery: either can leave the
bridge on part of a database, or lose the commits its WAL held. `rm bridge.db*` removes the
journal, the prepared copy, the originals still at their names and the lock file every bridge
process holds.

Paired apps that send the library's epoch with their updates make a full sync after a restore.
Apps that send none make one for a cursor from before the restore, but not for one at or after
the restore's time, which a phone whose clock runs ahead can hold (backlog B921, B926).
```

### 4.3 The prompts, the usage refusals and the outputs

**The prompt of a fresh restore.** The description goes to stdout and the question to stderr, as
today (`cmd/bridge/backup.go:541-556`):

```text
Restore the library database alone from <snapshot as given> into <dataDir>?
  Its database's check, as recorded before this question: VERIFIED (<quick|full>, <time>). The restore reads it again once you answer.
  Its other files' check: <STATE>. They are not restored, so their check does not stop this restore.
  The library's form, from the snapshot's bridge.yaml and not from its database's rows: <no root|one root|several roots: <name>, <name>>.
  It moves <bridge.db (<n> bytes)|there is no bridge.db>, <each sidecar there, with its size> into <dataDir>/restore-originals/<run>/, unopened, where they are kept.
  It restores nothing else. Once the database is in place it rewinds the harvest's sync position.
  It needs <n> MB free beside the database; <m> MB are free.
WARNING: stop the bridge service, and every other bridge command, first.
Type 'yes' to continue:
```

Each question line, `Type 'yes' to continue:`, is written to stderr followed by one
space, as today's is (`cmd/bridge/backup.go:550`); the drafts above and below drop it.

**The prompt of a recovery:**

```text
An unfinished restore of the library database stands in <dataDir>: run <run>, of snapshot <snapshot>, begun <startedAt> by bridge <V>. Its journal reads <phase>.
  bridge.db: <where>
  bridge.db-wal: <where>
  bridge.db-shm: <where>
  bridge.db-journal: <where>
<This finishes the restore: the restored database is in place, and every original is in <dataDir>/restore-originals/<run>/ as recorded. It rewinds the harvest's sync position, then removes the journal.
|This puts the original files back where they were, the database first, each checked by its SHA-256, and removes the journal. Nothing is restored.>
It reads no snapshot.
WARNING: stop the bridge service, and every other bridge command, first.
Type 'yes' to continue:
```

`<where>` is one of:
- "at its name, as recorded (<n> bytes)"
- "in the folder, as recorded"
- "the restored database is at its name; the original is in the folder"
- "there was none"

**The usage refusals** (exit 2, nothing read or moved):

```text
restore: give the flags before the snapshot directory; "<operand>" came after it. Nothing was read or restored.
restore: --full is the check of the database a --database-only restore prepares from a snapshot; give it with both.
restore: an unfinished restore of the library database stands (bridge.db-restore.json); it is finished with no snapshot: bridge restore --database-only --config <config>. Nothing was read or moved.
restore: no unfinished restore of the library database stands; give the snapshot to restore from: bridge restore --database-only --config <config> <snapshot>.
restore: <dataDir>/restore-originals/<run> holds only its record: that restore stopped before it moved anything, and the folder can be removed.
```

The last line is printed after the one before it, once for each such folder.

**A fresh restore that finished** (exit 0):

```text
Restored the library database alone from <snapshot as given>.
The files it replaced are kept in <dataDir>/restore-originals/<run>/:
  bridge.db (<n> bytes)
  bridge.db-wal (<n> bytes)
The library's form was checked against the snapshot's bridge.yaml, not against its database's rows.
Its other files' check: <STATE>; they were not restored.
Paired apps will make a full sync. Start the bridge service: bridge start
```

**A recovery that finished** (exit 0):

```text
Finished the restore of the library database from <snapshot>. Its originals are kept in <dataDir>/restore-originals/<run>/.
Start the bridge service: bridge start
```

**A recovery that put back** (exit 0):

```text
Put the original database files back; nothing was restored: bridge.db (<n> bytes), bridge.db-wal (<n> bytes).
Start the bridge service on them (bridge start), or restore again from a snapshot.
```

**A fresh restore that ended by putting back** (exit 1):

```text
restore: <the move that failed and why>. The original files are back where they were, each checked; nothing was restored.
```

**An interrupt received after the record:**

```text
restore: the stop you asked for came once files had begun to move; the restore ran to its end.
```

### 4.4 The journal's own words, serve's and update's

**`manifest.CheckRestoreJournal`** (`internal/manifest/restore_journal.go:61`) changes its words.
They are what every opener of the database prints:

```text
an unfinished restore of the library database stands (bridge.db-restore.json): finish it with `bridge restore --database-only`, run by the bridge build that began it
```

**Serve**, where its store's open answers `ErrRestoreIncomplete` (`cmd/bridge/main.go:4180-4184`),
prints a second line after today's. That line names the build from the journal where it reads,
and leaves it out where it does not:

```text
open manifest store: an unfinished restore of the library database stands (bridge.db-restore.json): finish it with `bridge restore --database-only`, run by the bridge build that began it
Finish it with every bridge process stopped, run by bridge <V> (SHA-256 <D>): bridge restore --database-only --config <config>
```

**`bridge update`'s** words are in §5.1.

### 4.5 The doctor's `restore-originals` line

Both doctors carry the line, from one source, placed after the backup lines. It opens no store,
asks `doctorStoreGate` first (`cmd/bridge/doctor.go:741-752`), and bounds its reads by
`doctorBackupsBound`.

| State | Status | Summary | Hint |
|---|---|---|---|
| the record beside the config refuses the data directory, or this user cannot read it | warn | "not checked: …" (the gate's words) | the gate's |
| neither the journal nor `restore-originals/` stands, by `Lstat` | ok | "no restore of the database alone has kept originals" | — |
| either stands, and the shared hold is refused because a restore holds the store | warn | "a restore of the library database is under way: it holds the database" | "let it end, then run the doctor again" |
| the shared hold is refused otherwise | warn | "not checked: …" | — |
| a journal stands and reads | fail | "an unfinished restore of the library database stands (run <run>, its journal at <phase>, begun by bridge <V>): the bridge will not start until it is finished" | "with every bridge process stopped, run by bridge <V> (SHA-256 <D>): bridge restore --database-only --config <the config the doctor read>" |
| a journal stands and does not read | fail | "an unfinished restore of the library database stands, and its journal cannot be read (<why, no path>)" | "put the originals back by hand: docs/backup.md, 'Put the originals back by hand'" |
| no journal; folders that hold at least one original | ok | "<n> set(s) of a restored database's originals kept in <dataDir>/restore-originals, <bytes> bytes; remove a set once you no longer need it" | — |
| no journal; only folders holding nothing but their record | ok | "no restore of the database alone has kept originals" | — |
| the reads do not answer within the bound | warn | "not checked: the data directory did not answer within <bound>" | — |

**On a managed bridge** (`Deps.Managed`):
- A standing journal still fails the line, by its `Lstat` alone, with no command in the hint,
  since a managed deployment's operator holds the shell: "an unfinished restore of the library
  database stands: the bridge will not start until its operator finishes it".
- Everything else on that line is skipped: "managed bridge: its restores are its operator's".

**The trade, from the sixth disposition:**
- The `Lstat` pair that answers "nothing kept" runs before the shared hold, so a doctor on a data
  directory that never restored makes no lock file.
- Its cost: during B0 to C1 the line answers ok while a restore is preparing.
- That is true: nothing of the original set has moved by then, and the database's own probes say
  "not checked" for the hold the restore takes.

### 4.6 Every refusal: what moved, what remains, and what to do next

| # | Refused at | Words (key sentence) | Moved | Remains | Next safe action |
|---|---|---|---|---|---|
| 1 | A3, `server.lock` held | today's: "…Stop it first, then re-run this command." | nothing | everything | stop that bridge process, run again |
| 2 | A3, no lock can be taken there | today's fallback refusal | nothing | everything | move the data directory to storage that locks |
| 3 | A3 or A11, the admin port answers | today's: "a bridge is answering on …" | nothing | everything | `bridge stop`, run again |
| 4 | A4, `ErrStoreHeld` | today's: "…(a scan, an analyze, a backup, the doctor or another command); nothing was restored" | nothing | everything | let that command end, run again |
| 5 | A4, the lock unavailable (ENOLCK, a filesystem that keeps none) | today's | nothing | everything | storage that grants locks |
| 6 | A8, not a snapshot / busy | today's (exit 2 / exit 1) | nothing | everything | the right folder; run again in a moment |
| 7 | A8 or B1, the database not VERIFIED (each state and reason; a veto in the bundle or beside it) | "the snapshot's database is not a verified recovery point (<STATE>: <reasons>); nothing was restored" | nothing | everything | `bridge backup --verify --config <config> <snapshot>`, or another snapshot |
| 8 | A8 or B1, a newer schema | "the snapshot is of a newer bridge (schema v<n>; this one reads up to v<m>); nothing was restored" | nothing | everything | run that newer bridge, or choose another snapshot |
| 9 | A8, no baseline for the database or for `bridge.yaml` | "the snapshot cannot show …; nothing was restored" | nothing | everything | another snapshot, or the full restore |
| 10 | B3 or B8, the root form changed or unproven | "the snapshot's database was indexed under <form> and this bridge's library is <form>; nothing was restored: the full restore puts the settings back with the database" | nothing (the prepared file removed at B8) | everything | the full restore, or set the roots to that form |
| 11 | B3 or B8, `bridge.yaml` changed | "bridge.yaml changed since this restore read it; nothing was restored; run the command again" | nothing | everything | run again |
| 12 | B3, B5 or B8, the install marker (a veto, a hold, an install armed over this version, the lock past 30 s) | "restore: <the updater's words>; nothing was restored" | nothing; at B8 the prepared file is removed | everything; a record B8 made before a later refusal stays (harmless) | as the updater's words say |
| 13 | B2 or B4, a snapshot changed after its verification | "the snapshot's <file> changed after its verification; nothing was restored" | nothing | everything | another snapshot; `bridge backup --verify` |
| 14 | B5 to B7, a preparation step | "the prepared database could not be made at its <step>: <why>; nothing was restored". The steps: the migration, the epoch, the coverage restart, the checkpoint (busy, or frames left), the read-only check, the read-back | nothing; the stage and the prepared file removed | everything | run again; if it repeats, another snapshot |
| 15 | A10, free space | "the restore needs <n> MB free beside the database and <m> MB are free; nothing was restored" | nothing | everything | free space, run again |
| 16 | A9 or C0, an original this user cannot read | "<name> cannot be read by this user (<errno>): run the command as the user the service runs as; nothing was restored" | nothing | everything; the record from B8 at C0 | run as the service's user |
| 17 | A9 or C0, an original that is no file | "<name> is <a link\|a directory\|…>: the restore moves only files; nothing was restored" | nothing | everything | move it out of the data directory, run again |
| 18 | B0, C1 or C2, an occupied name | "an entry the restore did not make stands at <name>: move it out of the data directory; nothing was moved" | nothing; a record-only folder at C1 | everything | move it out, run again |
| 19 | B6 or C1, no rename that never replaces (`ErrNoReplaceUnsupported`, `EXDEV`) | "this storage has no rename that never replaces, so the restore cannot keep the originals safe; nothing was moved" | nothing | everything | the full restore, or other storage |
| 20 | A barrier, before C2 | "<dir> could not be synced (<why>); nothing was moved" | nothing | everything | storage that syncs; run again |
| 21 | A barrier, C2 to C5 | "<dir> could not be synced (<why>); the restore stopped with its journal kept: <what moved>; <where each original is>. Run `bridge restore --database-only --config <config>` once the storage answers" | what that run moved | the journal; each original exactly once | recover once the storage answers |
| 22 | A barrier, C6 to C8 | "the database is restored, and <dir> could not be synced; the journal is kept. Run `bridge restore --database-only --config <config>` once the storage answers" | the whole swap | the journal at `installed`, or `forward` (†) | recover |
| 23 | A move refused in C3 to C5 | the in-process put-back; §4.3's "ended by putting back" | nothing, once the put-back ends | the original set | read the cause; run again |
| 24 | That put-back stops | "the restore stopped while putting the original files back: <why>; its journal is kept: <where each original is>. Run `bridge restore --database-only --config <config>`" | what it moved | the journal at `forward`, or at `puttingBack` where it got that far | recover, once the cause is removed |
| 25 | R0, a journal or run record that does not read, or a pair that is not one run | "the unfinished restore's <journal\|record> cannot be read (<why>): nothing was moved. Put the originals back by hand: docs/backup.md, 'Put the originals back by hand'" | nothing | everything as found | §5.3 |
| 26 | R1, another build | §5.2's words | nothing | everything as found | run the build that began it (§5.2), or §5.3 |
| 27 | R3, a classification stop (each row of §3.4) | "nothing was moved: <the name and what stands there, against the record>; <where each original is>. <move it out of the data directory and run again \| put <name> back where it was recorded and run again>" | nothing | everything as found | an entry where none was due: move it out. An original missing or changed: put it back; where it is gone for good, nothing in 0.2.5 completes the set (§7) |
| 28 | R3 at `installed`, the finish's check (the live database is not the prepared copy; a sidecar beside it; an archived original missing or changed) | "the restored database is in place, but <what differs>; nothing was moved and the journal is kept. Put <name> back in <dataDir>/restore-originals/<run>/ and run the command again" | nothing | the journal, the harvest's bytes | bring the original back, run again. **Where it is gone for good, there is no supported finish in 0.2.5** (§7) |
| 29 | P1 to P3, a target made since the classification | "an entry was made at <name> while the originals went back: nothing was replaced; the journal is kept at puttingBack: <where each original is>. Move it out and run the command again" | what moved before it | the journal | move it out, run again |
| 30 | P4, the final check | "<name> holds <what> once put back, not what the restore recorded; the journal is kept" | everything returned | the journal | find what changed it, put the recorded bytes back and run again; otherwise as row 27 (§7) |
| 31 | C7, or the finish's rewind | §4.7's words | the whole swap | the journal at `installed`; the harvest's bytes as they were | fix access, or put valid bytes back, offline; run again |
| 32 | The full restore while a journal stands | "restore: an unfinished restore of the library database stands…; nothing was restored. Finish it first: bridge restore --database-only --config <config>" | nothing | everything | recover first |
| 33 | `bridge update`, before its download or under the marker lock | §5.1's words | nothing downloaded or installed | everything | recover first |

### 4.7 The harvest's rewind, and nothing else, on `installed`

**When.** At C7 of a fresh restore, and in a recovery's finish after R2 and its checks, only at
`installed`. Never in a put-back, which leaves `atlas-harvest.json` alone. It runs under the data
directory's lock and the store's exclusive hold: no serve runs, so no harvest writer.

**The file** is `<dataDir>/atlas-harvest.json` (`cmd/bridge/main.go:7700`;
`internal/backup/backup.go:103`):

1. **`Lstat`.**
   - Absent: the barrier on `<dataDir>`, so that the absence the next start reads is durable.
     Done.
   - Not a regular file (a link, a directory): refused.
2. **Read** through `fsutil.OpenAsFile` and `atomicwrite.ReadWithRetryCtx`, at most 1 MiB and one
   byte. A larger file is refused.
3. **Decide without repairing:** `atlasharvest.RewoundState(raw) (out []byte, changed bool, err
   error)`, new and pure.
   - It decodes as `OpenStateStore` decodes (`internal/atlasharvest/state.go:88-123`).
   - **It refuses where the loader would repair:**
     - bytes that do not decode, which the loader holds as an empty `State{}` (`:101-106`) and a
       rewrite would then write over, credential and all;
     - a base the loader would refuse, which it drops with the credential and writes back
       (`holdOnlyACredentialBase`, `:108-120`, `:143-155`).
   - **Otherwise** it sets `ResultCursor` to 0 and `LastSubmitAt` and `LastBookletCheckAt` to the
     zero time.
   - **It keeps** `Token`, `AtlasBaseURL`, `ExpiresAt` and `PendingCovers`, and encodes as
     `persistLocked` does (`:367`).
   - **A state with no credential** (unpaired) and a valid shape is rewound too.
   - **`changed` is false** where all three are zero already.
4. **Unchanged.** The file's content is synced through its own handle, then the barrier on
   `<dataDir>`, since an earlier rewind's rename may not have been durable yet. Done.
5. **Changed.**
   1. The bytes are staged in `<dataDir>` as `.atlas-harvest-restore.tmp-<run>-<8 hex>`, with
      `fsutil.KeepOwner` against `atlas-harvest.json`.
   2. Written and synced.
   3. `atomicwrite.RenameWithRetryUnsynced` over `atlas-harvest.json`.
   4. The barrier on `<dataDir>`.

   It is an atomic replacement whose owner, content and directory entry are each settled before
   the journal goes.
6. **Any refusal or failure** keeps the journal at `installed` and the file's bytes as they were:

```text
restore: the database is restored, and the harvest's state could not be rewound (<why, no path>); the journal is kept. Fix its access (run the command as the user the service runs as), or put valid bytes back with every bridge process stopped (the snapshot's own atlas-harvest.json is one), then run `bridge restore --database-only --config <config>` again.
```

**Why it cannot be skipped.**
- The cursor never rewinds by itself (`internal/atlasharvest/state.go:226-237`).
- A restored database whose rows predate the results already taken in would never fetch those
  results again, silently.
- The rewind is therefore durable before the journal is removed (invariant 5), and a failed one
  keeps the journal.

## 5. Replacing the program, and the recovery by hand

### 5.1 Every route that replaces the program

| Route | Today | This design | What stays open |
|---|---|---|---|
| `bridge update` | asks no journal; downloads, verifies and checks the candidate, then holds the install marker's lock from `internal/updater/install.go:500` through its swap (`:557`) | **Early refusal.** Right after the data directory's check (`cmd/bridge/update.go:90`), before the token store (`:106`) and the release check (`:119`): `manifest.CheckRestoreJournal(manifest.DefaultDBPath(cfg.DataDir))`, then the refusal below, exit 1. Nothing is downloaded, armed or swapped. **Inner refusal:** the guard under the marker's lock (§3.7) | — |
| `bridge update --check` | prints Current, Latest, Notes and Held, and "Update available. Run `bridge update --yes` to install." (`:126-150`) | With a journal standing, it prints its usual lines, then the refusal's first sentence and the remedy, in place of the advice to install; even where the release check fails. It installs nothing; its exit status is as today's | — |
| `scripts/install.sh` upgrading an install | delegates to the installed program's `update --yes --config` (`scripts/install.sh:1445`) | Inherits the refusal: the installer stops, and its output carries the program's words | an installed program older than the guard (§1.4) |
| The console's Install; the auto-installer | `cmd/bridge/main.go:2350`; `internal/updater/updater.go:811-813`, options at `cmd/bridge/main.go:4763` | Run only in serve, after its store has opened (`:4180`), which a journal refuses, and while serve holds `server.lock`, which the restore holds. The guard is set on both anyway, from one source | — |
| The boot, crash and early rollbacks | the boot's after the store's open (`cmd/bridge/main.go:2603-2804`, run at `:4674`); the crash rollback asks the journal before its marker lock (`cmd/bridge/serve_crashed_install.go:122`); the early rollback under both locks (`cmd/bridge/serve_refused_install.go:183`) | Unchanged: serve's alone, never beside a restore (§3.7) | — |
| The console's Roll back | `internal/updater/install.go:684-744`, from `cmd/bridge/main.go:2391` | Unchanged: serve's alone | — |
| A Docker image update (by hand or by an auto-updater) | the new image's serve exits at the store's open, as every start does | Serve's refusal names the build and the command (§4.4). The image that began the restore, run by its digest, recovers (§5.2) | that a newer image can be pulled at all (§1.4) |
| A program replaced by hand (a Windows zip, a copy) | — | as Docker's | (§1.4) |
| Another data directory's `bridge update` replacing a shared program | — | that update asks its own journal | the shared program is replaced; A's remedy names `.bak` (§1.4) |

**`bridge update`'s refusal:**

```text
bridge update: an unfinished restore of the library database stands (bridge.db-restore.json), begun by bridge <V> (SHA-256 <D>); nothing was downloaded or installed.
Finish it first, with every bridge process stopped, run by that build: bridge restore --database-only --config <config>
<the lines of §5.2 that apply>
```

**Its inner refusal**, should a journal appear between the early check and the marker's lock:

```text
bridge update: an unfinished restore of the library database stood by the time this update could install; nothing was installed. <the same two lines>
```

The console's and the auto-installer's answer is `updater.Install`'s error. The guard's error wraps
`manifest.ErrRestoreIncomplete` and adds "; nothing was installed". The console shows it as it
shows any refused install, naming no path.

### 5.2 The exact build: its version, its SHA-256, and the ways to run it

**The recovery runs only as the build that began the restore** (R1):
- `creator.version` is `version.ServerVersion` byte for byte (the third disposition);
- `creator.executableSHA256` is the SHA-256 of the program this process runs (§3.1).

Two builds of one version (a release archive and an image, two development builds stamped alike)
differ in bytes and are refused. An exact version without the bytes would let a different
program act on a journal it may read otherwise.

**The refusal:**

```text
restore: this unfinished restore was begun by bridge <V> (SHA-256 <D>), and this is bridge <V'> (SHA-256 <D'>): only the build that began it finishes it or puts it back. Nothing was moved.
Run that build, with every bridge process stopped and the same --config:
```

**Followed by the lines that apply, in this order:**

1. **A matching `.bak`.** The program's path is `os.Executable()` resolved by
   `filepath.EvalSymlinks` (as `bridge update` resolves it, `cmd/bridge/update.go:166-174`). The
   line is printed only where `<that path>.bak` is a regular file by `Lstat` (a link is never
   named) whose SHA-256 is `<D>`:
   - `  <path>.bak beside this program is that build: <path>.bak restore --database-only --config <config>`
   - On Windows, the line says to copy it to a name ending in `.exe` and run the copy: Windows
     runs a program by its extension.
2. **A published version.** Only where `<V>` has a release's shape, `^[0-9]+\.[0-9]+\.[0-9]+(-rc\.[0-9]+)?$`,
   and is not the source's own unstamped default (`internal/version/version.go:9`):
   - `  if it was release <V>: its archive for this system from https://github.com/acoseac/1-bit-bridge/releases/tag/v<V>, checked against that release's checksums.txt; its program's SHA-256 must be <D>`
   - `  if it ran in Docker: the image ghcr.io/acoseac/1-bit-bridge of version <V>, run by the digest its host pulled (a tag can be pushed again), with the bridge's container stopped and the same volume, settings and environment; its program's SHA-256 must be <D>`

   The image's tags carry no `v` (`.github/workflows/docker.yml:104-119`; `docs/docker.md:107`).
   The image's program is built by the Dockerfile (`Dockerfile:104`), apart from the release
   archive's (`.goreleaser.yaml:94`), so `<D>` says which of the two began the restore.
3. **Any other version, which is a development build.** That covers what `git describe` stamps
   (`Makefile:34`: `v0.2.4-15-gabc1234-dirty`, a bare commit), `dev`, the Dockerfile's own
   default `docker` (`Dockerfile:89`), the source's `0.0.1`, and goreleaser's snapshot `X.Y.Z-next`
   (`.goreleaser.yaml:148`):
   - `  it is a development build, which no release has: run the program you built, if its SHA-256 is <D>`
   - No URL is ever printed for one.
4. **Always:**
   - `  where none of these can be had: put the originals back by hand (docs/backup.md, "Put the originals back by hand")`

The same lines follow `bridge update`'s refusal and its `--check` advice. Serve's line (§4.4) and
the doctor's hint (§4.5) name `<V>` and `<D>`.

**Whichever program the operator runs, the command checks again.** It asks its own version and
SHA-256 again, so a wrong program refuses, with nothing moved.

**`docs/backup.md`, drafted:**

```text
#### Running the build that began it

The journal records the bridge's version and the SHA-256 of its program, and every refusal says
both: only that program finishes the restore or puts it back. Run it with every bridge process
stopped and the same `--config`:

- If the bridge was updated since, `bridge update` kept the previous program beside the current
  one as `<program>.bak`. Check that `<program>.bak version` prints the recorded version and that
  its SHA-256 (`sha256sum`; `shasum -a 256` on macOS; `Get-FileHash -Algorithm SHA256` on
  Windows) is the recorded one, then run
  `<program>.bak restore --database-only --config /path/to/bridge.yaml`. On Windows, copy it to a
  name ending in `.exe` first, and run the copy.
- If it was a release, download that release's archive for your system, check it against the
  release's `checksums.txt`, check the program's SHA-256 against the recorded one, and run it.
- If it ran in Docker, stop the bridge's container and run the image of that version by the
  digest your host pulled (`docker image ls --digests` shows it; a version's tag can be pushed
  again, so never by its tag), with the same volume, settings and environment:
  `docker run --rm -it -v <volume>:/data ghcr.io/acoseac/1-bit-bridge@sha256:<digest> restore --database-only --config /data/bridge.yaml`.
  The image's program and a release archive's are separate builds: the recorded SHA-256 says
  which one began the restore.
- If you built it yourself, run the program you built, if its SHA-256 is the recorded one.

The command checks its own version and SHA-256 again, and refuses with nothing moved where they
differ. Where none of these can be had, put the originals back by hand, below.
```

### 5.3 The recipe by hand

It needs no bridge program. It works across both places by each original's recorded size and
SHA-256, never by where the files happen to be. It survives its own interruption.

**`docs/backup.md`, drafted:**

```text
#### Put the originals back by hand

When the command cannot run (the build that began the restore cannot be had, or a record it needs
does not read), put the originals back by hand. It works however far the restore, or an earlier
attempt at this, got, and you can stop it and start again at any step.

1. Stop the bridge service and every other bridge command. Leave the journal,
   `bridge.db-restore.json`, where it is until step 8: while it stands, nothing opens the
   database.
2. Find the run. The journal names it (`"run"`), and its folder, `restore-originals/<run>/`, holds
   `restore.json`. Read both. Where both read, their `run`, `creator`, `startedAt`, `snapshot`,
   `prepared` and `originals` must be the same: if they differ, stop. If the journal does not
   read, use the folder whose `restore.json` reads and whose `prepared` SHA-256 is that of
   `bridge.db-restore` or of `bridge.db`; if none is, or more than one, stop. If neither file
   reads, stop: these steps can no longer tell an original from anything else.
3. For each of `bridge.db`, `bridge.db-wal`, `bridge.db-shm` and `bridge.db-journal`, write down
   what the record says (there or not; its size and SHA-256), what stands at that name in the data
   directory, and what stands at that name in the run's folder, with each file's size and SHA-256
   (`sha256sum <file>` on Linux, `shasum -a 256 <file>` on macOS,
   `Get-FileHash -Algorithm SHA256 <file>` on Windows). Do the same for `bridge.db-restore`,
   against the record's `prepared`. Stop if any of these is a link, a folder or a file you cannot
   read.
4. Decide each name. Stop if any name fits none of these:
   - recorded there; in the folder with its recorded SHA-256; nothing at its name: it goes back;
   - recorded there; at its name with its recorded SHA-256; not in the folder: it is back already;
   - `bridge.db` alone: in the folder with its recorded SHA-256, and at its name the prepared copy
     (the SHA-256 of `prepared`): the prepared copy goes aside, then the original goes back;
   - recorded not there: nothing at its name and nothing in the folder; or, for `bridge.db` alone,
     the prepared copy at its name, which goes aside.
   Two copies of one original, an original in neither place, a file with another SHA-256, or a
   file where none was recorded: stop. `bridge.db-restore` must be absent or the prepared copy:
   anything else there, stop.
5. If the prepared copy is at `bridge.db`, then `bridge.db-restore` must be absent and no
   `bridge.db-wal`, `bridge.db-shm` or `bridge.db-journal` may stand at its name: otherwise stop.
   Move the copy aside without overwriting anything: `mv -n bridge.db bridge.db-restore` (Linux,
   macOS), or `Move-Item -LiteralPath bridge.db -Destination bridge.db-restore` (Windows, which
   refuses a destination that exists). Check that `bridge.db` is gone and that
   `bridge.db-restore` has the prepared SHA-256, then run `sync` (Linux, macOS).
6. If `bridge.db` goes back: `mv -n restore-originals/<run>/bridge.db bridge.db` (or `Move-Item`),
   check that it is gone from the folder and that `bridge.db` has its recorded SHA-256, then
   `sync`.
7. Each sidecar that goes back, one at a time, the same way, each followed by its check and
   `sync`.
8. Check the whole set: every original recorded there is at its name with its recorded size and
   SHA-256, every one recorded not there is absent, and none is left in the folder. If anything
   differs, stop and keep the journal. Otherwise run `sync`, remove `bridge.db-restore.json`, and
   run `sync` again.
9. Start the bridge. `bridge.db-restore`, and the folder now holding only its `restore.json`, can
   be removed; the next restore removes `bridge.db-restore` itself.

If these steps stop part way, start again at step 1: an original already back reads as back, a
prepared copy already aside reads as aside, and nothing has been overwritten or removed.

These steps only put the originals back. Keeping the restored database instead goes through
`bridge restore --database-only --config …`, run by the build that began the restore: only it
checks the restored database and every original, and rewinds the harvest's sync position, which
keeping it needs. Otherwise put the originals back, then restore again from a snapshot.

On Windows nothing makes these moves durable against a power loss before the journal goes
(backlog B920).
```

**Why the recipe is safe**, each property against its step:
- **Every record matched first** (step 2), the journal and the run record member for member.
  Where the journal does not read, the run is the one whose prepared copy stands at
  `bridge.db-restore` or `bridge.db`, which is true of the journaled run at every row from 11
  to 33, so an earlier run's folder is never taken for it. Where neither record reads, the
  recipe stops.
- **Originals already back are kept** (the second class of step 4). It never moves a file that is
  at its name with its recorded SHA-256, which is what the parked recipe did wrong after a split
  stop.
- **Only a proven prepared copy is moved aside** (step 5): its SHA-256 equal to `prepared`, to a
  free name, with no sidecar beside it.
- **Only missing originals return, without overwriting** (steps 6 and 7): from an entry whose
  SHA-256 is the recorded one, by `mv -n` or `Move-Item`, which refuse a destination that exists,
  and each move checked after it.
- **A stop on unknown, duplicate, linked, unreadable or missing evidence** (steps 3 and 4).
- **Every recorded presence, size, hash and absence is checked** before the journal goes, with
  `sync` before and after its removal (step 8). On Windows no such barrier exists (B920).
- **Its own interruption.** Each step is one move of one file, followed by its check. Every
  layout its own steps leave is a row of step 4's table:
  - after step 5, `bridge.db` is absent and the original is in the folder;
  - after step 6, `bridge.db` is back;
  - part way through step 7, some sidecars are back.

  A power loss before a `sync` can undo the last move, which leaves the layout of the step
  before. A second run classifies again from step 1 and goes on.
- **No keep by hand** exists. Keeping goes through the command's verified `installed` finish and
  its rewind.
- **`rm bridge.db*`** destroys the evidence (§4.2).

T48 walks these exact steps (§6).

## 6. Test plan and the implementation's line caps

### 6.1 How each test is held

**Red at the base.** Each test below is red at `9a6e77a1`. A test that drives a new API runs
there through a names-only shim: the new names keep main's behaviour.
- `RestoreDatabase` returns having done nothing.
- `ClientEpoch` is ignored.
- The install guard is never asked.
- `RewoundState` answers its input.

The predicted first failing assertion is named per test.

**What no red may rest on.** A compile error, a timeout, or an assertion around a read-only
planner establishes no recovery guarantee. Every recovery test runs the mutating path, a planted
name included, and asserts what moved.

**Controls.**
- Each control is one mutation that compiles.
- It runs after the commit it mutates.
- It is predicted in writing before it runs.
- It is restored byte for byte.

**Unaffected comparisons.** Each test names the case it leaves as it was. A control that turns
that case red too has proved too much.

**Seams.** The rules of `.claude/rules/build-ci-tests.md` bind every test here. Among them:
- every seam is process-global behind an atomic pointer;
- a seam is put back only after every goroutine that read it has ended;
- a parked call is let go apart from what it holds;
- a Windows hold uses a handle the test opened (`holdShareNone`'s pattern);
- a cmd/bridge test resolves no config outside its own temp dirs (`isolateConfigEnv`);
- serve and restore tests use a TMPDIR on disk, never tmpfs.

### 6.2 The tests

`backup.RestoreDatabase` is the fresh run, `backup.FinishDatabaseRestore` the recovery, and
`restoreCmd` the command (`cmd/bridge/backup.go:442`). Platforms:
- **all** means Linux, macOS and Windows, the last two on CI's native legs;
- **POSIX** means Linux and macOS.

**The restore and its admission:**

| Test | Entry and fixture | First failing assertion at the base | Control → red | Unaffected | Platform |
|---|---|---|---|---|---|
| T8 `TestADatabaseOnlyRestoreReplacesTheDatabaseAndKeepsTheOriginals` | `RestoreDatabase`. A store with rows; a snapshot through `SnapshotAndVerify`; then more rows, a WAL holding commits the main file lacks, `-shm` and `-journal` bytes, and a damaged page | "the live rows are the snapshot's" | C4's move skipped → "every original is in `<run>/` with its SHA-256" | every other data-dir file and library file byte-identical; the harvest's credential kept | all |
| T9 `TestADatabaseOnlyRestoreTakesOnlyAVerifiedDatabase` | `CheckRestoreSource` and `RestoreDatabase`. PENDING with a live owner; INCOMPLETE, owner gone; FAILED; legacy UNVERIFIED; `other-snapshot`; VERIFIED with a veto in the bundle; VERIFIED with a veto beside it; a stale look (VERIFIED as read before the prompt, vetoed before the folder's lock) | "the PENDING snapshot is refused" | the raw record's state read in place of `readVerdict` → both veto rows and the dead-owner row | T8's VERIFIED restore | all |
| T10 `TestADatabaseVerifiedSnapshotWithFailedFilesIsRestored` | a certificate changed after capture | "restored" | the files' verdict required → refused | T8 | all |
| T11 `TestASnapshotChangedAfterItsVerificationIsRefused` | one byte of the snapshot's database flipped after VERIFIED; separately, one of its `bridge.yaml` | "refused at its baseline" | each baseline comparison dropped → its row | an untouched snapshot restores | all |
| T12 `TestASnapshotFromANewerBridgeIsRefused` | a manifest and database at `LadderTop+1` | "refused before the prompt" | the schema check dropped | `LadderTop` restores | all |
| T13 `TestTheRestoreRefusesWhereTheUpdaterHoldsOrVetoesMigration` | real install markers: a veto, a hold, an install armed over this version, the lock held past a short wait (`updater.SetStateLockWaitForTest`); at the first admission, and armed by a seam between B7 and B8 | "refused, the marker byte-identical, nothing staged" | the final admission's hold skipped → the armed-between row | no marker: restores | all |
| T14 `TestADatabaseOnlyRestoreMeetsAMarkerThenConfigWriterAtEveryStep` | `RestoreDatabase`, beside a writer in a child process that takes `updater.LockState` and then `config.LockFile`. A snapshot one step behind the ladder (the staged open migrates); one at the ladder's top made in another data dir; an armed install marker with nothing recorded | "the crash rollback at the limit refuses after the restore" | (a) the final admission takes `bridge.yaml`'s lock before the marker's → "the writer holding the marker took `bridge.yaml`'s lock within 2 s while the restore waited for the marker" fails, an assertion and no timeout; (b) the final record omitted → both rows' rollback refusal | the same restore with no writer | all |
| T15 `TestAFailureWhilePreparingLeavesEveryOriginal` | one row per step (below) | "the migration's row answers its named error" | (a) **migrate beside live**: the stage at `<dataDir>/bridge.db-restore`, its open keyed on the data dir → the armed marker's bytes change before the final record, and stage sidecars and lock files are left at live names; (b) each row's error dropped at its own site, one site at a time → that row | a preparation that succeeds | all |
| T16 `TestARestoredDatabaseIsANewSyncHistory` | `RestoreDatabase`, then the epoch-aware entry; cursors issued before the restore | "a cursor with the old epoch reads `deltaIncomplete`" | the epoch renewal, or the coverage restart, skipped | a cursor issued after the restore with the new epoch: covered, with its tombstones | all |
| T17 `TestAConfigChangedDuringTheConfirmationRestoresNothing` | `restoreCmd`; `bridge.yaml` edited while the prompt waits | "refused, nothing staged" | the first admission's comparison skipped | an unchanged config restores | all |
| T18 `TestACommandHoldingTheStoreKeepsEitherRestoreOut` | a child holding the store open | "both modes refused before the prompt" | the exclusive hold taken after the look (A8 before A4) → the look reads the snapshot beside a holder, its hook recording a call | no child: the restore reaches its prompt | all |
| T23 `TestTheOriginalsSurviveEveryPruneAndSweep` | `Prune`, `PruneContext`, `ReapOrphans` over a data dir with sets kept | "every set intact" | the archive under `backups/` | a snapshot past retention is pruned as before | all |
| T24 `TestAnEarlierSetOfOriginalsIsKept` | two restores | "two folders" | B0 removing every folder under `restore-originals/` → the first set gone | one restore keeps one folder | all |
| T25 `TestAMissingOrEmptyDatabaseIsRestoredAndItsSidecarsKept` | `bridge.db` absent; 0 bytes; sidecars with no database | "restored, recorded absent / empty" | C0 recording a 0-byte database as absent → its put-back leaves `bridge.db` absent | T8's full set | all |
| T26 `TestTheRootFormIsDecidedFromVerifiedSettings` | refused: one root against two; two of another name; two differing in case; `bridge.yaml` changed after capture; none captured; undecodable; an override on either side deciding nothing. Restored: one root moved. **The capture's flip:** one root changed to two between the database's capture and the settings' (a seam in the capture), both baselines good | "refused"; for the flip, "the prompt and the output say the form was checked against the snapshot's `bridge.yaml`, not its rows" | (a) the form read without its baseline → the changed row; (b) compared without regard to case → the case row; (c) the output claiming the rows agree → the flip row | a stable capture: the same words | all |
| T29 `TestTheRecoveryNeedsNoSourceAndNeverPreparesAgain` | `restoreCmd`, killed after C4 and after C5, the snapshot removed | "a journal plus a snapshot is exit 2; with none, it puts back" | the look made before the journal | a fresh run with its snapshot present runs its look | all |
| T30 `TestThePromptsLookReadsOneSnapshotAndIsBounded` | a hook records each path the look's worker opens or stats; a hanging manifest read; a late answer after the give-up | "only `manifest.json`, the two veto names and the owner lock" | the look listing the folder | a look over a VERIFIED snapshot answers within its bound | all |
| T31 `TestTheLibraryIsNotTouched`, T32 `TestADatabaseOnlyRestoreNeitherReadsNorWritesThePlayersFiles` | `RestoreDatabase` | "byte-identical" | T31: the stage made under the first library root → the library's bytes change; T32: the snapshot's `player-dsd.json` copied in → the player's files change | the data directory's own targets change as T8 says | all |
| T55 `TestTheUsageRefusalsComeBeforeAnythingIsRead` | `restoreCmd`, every row of §2.1; the consent between the two admin probes | "`bridge restore <snapshot> --database-only` is exit 2" | the trailing-operand check dropped → the full restore's look is reached; the second probe dropped; the prompt skipped without `--yes` → the "no" row restores | a correct invocation reaches its prompt | all |
| T56 `TestARestoreStoppedBeforeItsRecordRestoresNothingAndOneAfterItRunsToItsEnd` | `restoreCmd`. A stop at B2's read (`SetRestoreReadHookForTest`), B4's copy, between B5's steps, at B7's hash; a stop after the record | before the record: "refused within `StopWriteBound`, nothing live touched, the stage removed or named"; after it: "ran to its end, and said so" | the command's context passed past the record → the post-record row stops mid-swap | no stop: the restore finishes | all |
| T57 `TestAnOriginalThatCannotBeReadOrIsNoFileIsRefusedBeforeThePrompt` | EACCES, not as root; a link; a directory at `bridge.db-wal` | "refused before the prompt" | A9's look dropped → the refusal comes at C0, after the store-change record, and an armed marker changes | regular, readable originals reach the prompt | POSIX for EACCES; all for the rest |
| T58 `TestTheRestoreNeedsTheSpaceItSays` | the space seam: too little; unreadable | "refused" | a size that cannot be read taken for enough → the unreadable row restores | enough space reaches the prompt | all |

**T15's rows**, each asserting the named error, the four originals byte-identical, no journal, no
`bridge.db-restore`, no `.restore-stage-*`, no stage sidecar or lock anywhere in the data
directory, and an armed install marker byte-identical:
1. the migration (a ladder step's seam fails);
2. the epoch's write;
3. the coverage restart;
4. the checkpoint busy (a reader holds the stage);
5. frames left in the stage's WAL;
6. the read-only check (a page corrupted after the promotion);
7. the read-back (the hash seam);
8. the final admission (`bridge.yaml` changed; an install armed over this version);
9. the marker's record (its write refused once, `atomicwrite.SetMediumForTest`).

**T14's three rendezvous points**, each observed through `updater.SetStateLockWaitingForTest` and
`config.LockWaitedForTest`, each bounded by its own wait:
1. after the first admission's release: the writer takes both locks and lets go;
2. during the staged open of the behind snapshot: the writer holds the marker, the staged open's
   ask waits for it, and the writer takes `bridge.yaml`'s lock, which is free;
3. at the final admission: the writer holds the marker and waits for `bridge.yaml`'s lock, which
   the restore must not hold.

**Interruption, power loss, sharing and taken names:**

| Test | Entry and fixture | First failing assertion at the base | Control → red | Unaffected | Platform |
|---|---|---|---|---|---|
| T19 `TestARestoreStoppedAtEveryStepFollowsItsStateTable` | `restoreCmd` in a child (the test binary run again; its step from an environment variable production never reads; the parked helper's shape, `parked:internal/backup/restore_database_test.go:698-761`), killed by SIGKILL or `TerminateProcess`. A valid original whose WAL holds commits the main file lacks; three layouts (every sidecar, the database alone, no database) | "the child reached C5" | (a) the recovery returns `bridge.db` before P1's aside → the two-stage row stops at "an entry at `bridge.db`" instead of finishing; (b) C4 before C3 → the C3 rows' layouts are not §3.5's | the uninterrupted restore's rows, epoch and harvest | all |
| T20 `TestTheSwapSurvivesAPowerLossAtEveryPoint` | the restore's and the recovery's file operations through one seam (`restoreFS`: rename that never replaces, replace, remove, mkdir, write and sync, barrier), production's functions in production, recording each operation and barrier over a real tree in the test. After each operation, §3.8's model gives the layouts a power loss can leave, each made in a fresh tree, and the real classification, finish and put-back run on each. It also continues after a kill: the recovery, or an opener that writes, runs over the layout the kill left, then a power loss follows | "every layout ends restored, put back, or at a stop that moved nothing, with §3.5's invariants" | each control names its failing layout (below) | the same model with every barrier kept | all; on Windows the rows without a barrier alone, no power-loss claim (B920) |
| T21 `TestASharingViolationMidSwapIsRetriedOrPutBack` | `RestoreDatabase` on Windows. A handle the test opens on a move's source (`bridge.db-wal`) or the phase's destination (the journal), sharing reading and writing and not deleting. Rows: let go after the second try (it lands); held through all five tries (the move refused, every name as it was, then the in-process put-back; for the phase's destination, the phase kept and the run stopped); the command's context cancelled mid-retry (it lands) | "the move met `ERROR_SHARING_VIOLATION` and landed once the handle was let go" | (a) the command's context passed into `RenameNoReplaceCtx` → the cancel-mid-retry row; (b) one try alone → the second-try row; (c) `os.Rename` where a name is taken → T22's row | the same restore with no handle | Windows (CI) |
| T21's root row | `fsutil.SimulateRootForTest(uid, gid)` records each owner change | "the journal, the stage, `restore-originals/`, `<run>/`, the run record, the prepared file and `atlas-harvest.json` take the install's owner" | a directory made with `os.Mkdir` in place of `fsutil.Mkdir` | a run that is not root records no owner change | POSIX |
| T22 `TestAnEntryAtATakenNameStopsTheRestoreAndKeepsTheJournal` | after C4, an entry made at `bridge.db-shm`; in a put-back, an entry made at an original's name the instant before the call (`fsutil.SetBeforeNoReplaceRenameForTest`); **a planted unknown file at `bridge.db-journal` before the recovery command runs with `--yes`**, the mutating path; an original changed in place between P3 and P4 (a seam) | "stopped, the journal kept, the entry byte-identical, zero renames" | `RenameNoReplace` replaced by `os.Rename`; classification skipped for the planted name; P4's check dropped → the journal removed over a changed set | the same with no entry: finishes | all |
| T38 `TestAnUnrelatedDatabaseWhereTheInstallWasDueIsNeverTakenForIt` | killed after C4, then a valid unrelated SQLite file at `bridge.db`; killed after C5, then a `-wal` beside the installed file | "refused, nothing moved" | a live `bridge.db` taken for the installed file without its hash | killed after C5 with nothing planted: puts back | all |
| T44 `TestTheRecoveryRefusesWhatItCannotProve` | another version; the same version with another SHA-256 (the digest seam); a replaced original; each strict-parse refusal: an unknown member, trailing bytes, format 1, a bad run name, a link at the journal, a run record that differs, none | "refused, zero renames" | the SHA-256 comparison dropped → the same-version row; `DisallowUnknownFields` dropped → its row | the build that began it, its records intact: puts back | all |
| T45 `TestAPutBackClassifiesEveryNameBeforeItMovesOne` | the recovery command, `--yes`: one planted layout for each stop row of §3.4 | "zero renames; the journal and every entry byte-identical" | moves made before the classification | each class row puts back | all |
| T46 `TestTheOriginalsAreDurableBeforeTheyMove` | the original's sync failing at C0; C3's barrier failing (`atomicwrite.SetSyncDirForTest`) | "stopped before the next move" | the barrier's error ignored → the next rename happens | barriers that answer: the swap goes on | POSIX |

**T19's rows.**
- **Every row of §3.5 a kill can reach:** 1 to 24 forward; 25 to 34 by the recovery command, run
  in a child killed at each R and P step after stops at rows 15 to 18; and the in-process put-back
  after a refused C4.
- **Per row:**
  - the layout and phase §3.5 says;
  - a real `manifest.OpenStore` on a copy of the data directory, which opens, or answers
    `ErrRestoreIncomplete` having made nothing;
  - the doctor line's status;
  - then the next command's outcome: the original set byte for byte, its WAL's commits seen when
    it opens, or the restored rows, epoch and harvest.
- **The two-stage row:**
  1. Kill at row 17 (C5 renamed, before `installed`).
  2. Run the recovery in a child killed at P:aside (row 29).
  3. Remove the snapshot.
  4. Run the recovery again, and require the original set.
- **Proof that both stops occurred.** Each child writes its step's name to a file from its step
  hook before the kill. The parent requires that name and the row's layout: the prepared copy at
  `bridge.db` after the first stop, and at `bridge.db-restore` after the second.

**T20's controls**, each naming the layout it fails on:
- **C2's barrier dropped:** no journal, `wal` in the archive, `db` live, so an opener opens the
  database without its WAL (invariant 1).
- **C5's barrier dropped:** `installed`, with the prepared copy still at `bridge.db-restore`. The
  finish stops, and nothing puts the set back.
- **C7's barrier dropped:** the journal removed, the harvest not rewound (invariant 5).
- **C6's publication dropped:** past C7 the recovery puts back a restore whose harvest was
  rewound, so rows 20 to 24 do not end restored.
- **P2's and P3's barriers dropped before P5:** the journal removed with `db` in the archive, so
  an opener makes an empty store (invariant 1).
- **R2 dropped**, a kill after C6's rename continued by the recovery: the harvest rewound under a
  phase a power loss took back, then a put-back over a rewound harvest.
- **The opener's sync dropped**, a kill after C8's removal continued by an opener that writes:
  the journal back over a set the opener changed, which nothing can then finish or put back.

**The wire, the update, the harvest, the recipe and the diagnostics:**

| Test | Entry and fixture | First failing assertion at the base | Control → red | Unaffected | Platform |
|---|---|---|---|---|---|
| T42 `TestTheManifestCarriesItsEpochAndADeltaFromAnotherIsIncomplete` | `internal/api`'s real `Handler()`: full, every page, delta; `?epoch=` without `since`; with `since`: no epoch, the current one, an empty one, another | "the full manifest carries `epoch`" | `epoch` read without `q.Has` → the empty-epoch row | no epoch: today's bytes but for `epoch` | all |
| T43 `TestTheDeltaKeepsTodaysAnswerWithoutAnEpochAndHoldsACursorToItsHistoryWithOne` | the epoch-aware entry (`BuildManifest`'s sibling and `Provider.WriteManifest`), with the store's clock seam; rows below | "the current epoch with a cursor one minute past the clock reads `deltaIncomplete`" | (a) the guard made unconditional → the no-epoch skew row; (b) strict `< next` at clock equality → the equal-tick row; (c) equality allowed with `> since` → the freeze-and-delete row; (d) `C <= since` in place of `C < since` → the same-tick reset row | the provably covered equality row; every no-epoch row | all; Windows runs the equal-tick rows on its real clock too |
| T47 `TestTheHarvestRewindNeverRepairs` | `atlasharvest.RewoundState` and the restore's write: absent, unpaired, paired, already rewound, malformed, an invalid base, unreadable, a link, the write refused (`SetMediumForTest`), then the command run again with it let through, which finishes; the barrier failing | "the malformed file is refused and its bytes kept" | the rewind through `OpenStateStore` → the malformed and invalid-base rows (bytes changed); the journal removed after a failed rewind | absent and unpaired | all |
| T40 `TestTheHarvestCursorIsRewoundOnlyOnceTheRestoreIsInstalled` | killed after C6 and after C7; a put-back | "a put-back leaves `atlas-harvest.json` byte-identical" | the rewind moved into preparation; C8 before C7 → under a kill between them, "no journal, the cursor not rewound" | a restore with no harvest file writes none | all |
| T53 `TestTheInstalledFinishChecksEveryArchivedOriginal` | `installed`; after the consent (a seam between R4 and the finish) the archived WAL removed; R2's barrier failing | "refused; the journal and `atlas-harvest.json` byte-identical" | the archive's check omitted → the journal removed and the cursor rewound | the WAL in place: finishes | all |
| T48 `TestTheByHandRecipePutsASplitSetBack` | a walker of §5.3's steps (hashes; `RenameNoReplace` for `mv -n`; the checks; a barrier seam for `sync`). The sequence's split set: the WAL (holding commits only it has) archived, `db` live, `shm` archived, the prepared copy at `bridge.db-restore`, the journal `forward`; and an `installed` layout | "the original set, the WAL's commits seen when it opens" | the parked recipe (every live name aside, everything back from the folder) → the final check fails | interrupted after one return, then run again from step 1: the original set | all |
| T48's pin | `docs/backup.md`'s "Put the originals back by hand" | "each step's words are there (`mv -n`, `Move-Item`, the hash commands, `sync`, the journal removed in step 8 alone)" | the "keep the restored database" paragraph restored | the full restore's text unchanged | all |
| T49 `TestBridgeUpdateRefusesWhileARestoreJournalStands` | `updateCmd`, with the update tests' release seam; a journal standing; `--check` with the release server answering, and failing | "exit 1 and no archive requested" | the early check dropped → an archive requested (the inner check still refuses, the program unchanged) | `--check`: its exit as today, the advice printed, nothing requested | all |
| T50 `TestAnInstallRefusesAJournalThatAppearedBeforeItTookTheMarkersLock` | `bridge update --yes` through cmd/bridge's wiring. The early check passes; the update tests' release server publishes a journal while it serves the archive, so after that check and before the install takes the marker's lock (`internal/updater/install.go:500`); the install then takes it | "the marker, the program and `.bak` unchanged" | the inner guard alone removed → the swap happens | no journal: installs | all |
| T51 `TestTheRemedyNamesTheBuildThatBeganTheRestore` | the recovery's refusal: `.bak` matching, mismatching, absent; the program a link; `.bak` a link; published versions; development versions (`v0.2.4-3-gabc1234-dirty`, `abc1234`, `dev`, `docker`, `0.0.1`, `0.2.5-next`); the same version with other bytes | "the matching `.bak` is named with its command" | the hash comparison skipped → the same-version row; any URL for a development version | a mismatching `.bak` is never named | all; the `.exe` line on Windows |
| T52 `TestAnUpdateOfAnotherDataDirectoryLeavesARemedyThatFinishesTheRestore` | an install for data dir B, then a recovery for data dir A, through the digest seam; one program file shared; A's journal recording its digest | "A's refusal names `<program>.bak`, and the recovery run as it finishes" | the `.bak` line dropped | B's update with no journal in A leaves A as it was | all |
| T34 `TestTheRestoreOriginalsLineSaysWhatIsKeptAndWhatIsUnfinished` | both doctors, each row of §4.5 | per row | the gate asked after the hold → a lock file made in a refused data dir; the managed skip reaching the journal → ok | a data directory that never restored: ok, no lock file made | all |
| T54 `TestServeSaysHowToFinishARestoreJournal` | `runServe` over a standing journal | "exit 1, its second line naming `<V>`, `<D>` and the command" | serve's second line dropped → the words lack the command | no journal: serve starts | all |
| T59 `TestAnOpenerSyncsTheDataDirectoryWhereARestoreKeptOriginals` | `manifest.OpenStoreAdmitted`, after a kill between C8's removal and its barrier, then a command that writes | "the opener synced `<dataDir>` before its first write" (the sync seam records it) | the sync dropped → T20's continued row: the journal back over a set the opener changed | no `restore-originals/`: no sync made | POSIX |

**T43's rows:**
- **No epoch:** skew (`since` one minute ahead), equal tick, a delayed cursor. Each answers
  today's: covered, `> since`.
- **An empty epoch, and another history's:** each answers `deltaIncomplete`, no `deleted`, the
  rows past `since`.
- **The current epoch:**
  - skew: `deltaIncomplete`;
  - equal tick: covered, nothing extra;
  - a delayed cursor with writes since: covered, rows and tombstones from the cursor inclusive.
- **The clock frozen at T above every watermark:**
  1. Take cursor T, injected: the builders stamp `generatedAt` from the wall clock, never from the
     store's clock seam.
  2. Remove a track, so its tombstone is stamped T.
  3. The delta lists the tombstone (or reads `deltaIncomplete`).
- **Provably covered equality:** cursor T and no write at T. Covered, nothing listed.
- **A coverage reset in the same tick:** cursor T, the clock frozen at T above every watermark,
  then a mass removal resets coverage at T. With the current epoch: `deltaIncomplete`. With none:
  covered, as today.
- **An epoch sent while the store's cannot be read:** `deltaIncomplete`.

**Every remaining test the parked attempt numbered:**
- **Rebuilt as they were:** T8 to T13, T16 to T18, T23 to T26, T29 to T32, T34, T38, T40, T42 and
  T46.
- **Changed:** T14, T15, T19, T20, T21, T22, T43, T44 and T45.
- **T33** is T21's root row.
- **T39 is retired**, with the forward resume it tested.
- **T1 to T7, T3b, T5b, T27, T28, T35 to T37 and T41** are PR 2a's, on main.
- **T47 to T59 are new.**

### 6.3 What main already provides, so nothing of it is rebuilt

**Locks and admission:**
- `HoldStoreExclusive` and `HoldLiveStore`;
- `CheckRestoreJournal`;
- `holdDataDirForMutation`, `probeAdminBesideTheLock` and `refuseIfBridgeMayBeRunning`;
- `holdSource` and `CheckRestoreSource`;
- `HoldMarkerForRestore`, `Record` and `Release`;
- `config.LockFile` and `configStillAsRead`.

**Files, reads and verdicts:**
- `RenameNoReplace` and `RenameNoReplaceCtx`, with their Windows retry;
- `RenameWithRetryUnsynced`, `ProbeDurable` and `ReadWithRetryCtx`;
- `readFirst`, `readFileFirst`, `stageCopy` and `stageHashed`;
- `readVerdict`, `vetoedAt` and `probeOwner`;
- `checkSQLite` and `openSnapshotReader`;
- the `backup_epoch` upsert, and `resetDeletionJournalCoverageTx`;
- `transcode.AvailableDiskSpace`;
- `fsutil.Mkdir`, `KeepOwner` and `OpenAsFile`.

**Test seams:**
- `fsutil.SimulateRootForTest`;
- `atomicwrite.SetSyncDirForTest` and `SetMediumForTest`;
- `backup.SetRestoreReadHookForTest`;
- `updater.SetStateLockWaitForTest` and `SetStateLockWaitingForTest`;
- `config.LockWaitedForTest`;
- the install's `holdBeforeDecision` and `holdBeforeSwap`.

**Carried over from the parked branch:**
- its crash helper's shape;
- `fsutil.SetBeforeNoReplaceRenameForTest`;
- `classify` and `putBack`, rebuilt with §1.6's changes.

### 6.4 Line caps

Added lines, comments and blank lines included (`git diff --numstat` on the implementation's
commits). Each cap is a ceiling for its file; the totals bind on their own. A file not listed
gets none.

**Production:**

| File | Cap | What it holds |
|---|---|---|
| `internal/backup/restore_database.go` (new) | 640 | the fresh run: B0 to B8, C0 to C9 |
| `internal/backup/restore_records.go` (new) | 500 | the two records, strict parsing, publication, the phase, the barrier, entry facts, the originals' read and sync, the executable's SHA-256 |
| `internal/backup/restore_putback.go` (new) | 470 | layout, classification, put-back, finish, the recovery's plan |
| `internal/backup/restore_stage.go` (new) | 170 | the stage, B0's leftovers, the copy, the promotion |
| `internal/backup/restore_rootform.go` (new) | 170 | the root form |
| `internal/backup/restore_harvest.go` (new) | 90 | the rewind's durable write |
| `internal/backup/restore_source.go` | 60 | the look's verdicts |
| `internal/backup/backup.go` | 15 | `stageCopy` answers its size and SHA-256 |
| `internal/manifest/restore_prepare.go` (new) | 150 | the staged open, the history's transaction, the checkpoint, the read-back |
| `internal/manifest/store.go` | 50 | the staged open's ask; the opener's sync where `restore-originals/` stands |
| `internal/manifest/migration_disarm.go` | 15 | the staged open's marker |
| `internal/manifest/restore_journal.go` | 12 | its words |
| `internal/manifest/deletion_journal.go` | 70 | the epoch-aware decision |
| `internal/manifest/sync_cursor_epoch.go` (new) | 35 | `ClientEpoch`, the response's epoch |
| `internal/manifest/scanner.go` | 40 | the three builders |
| `internal/manifest/types.go` | 12 | `Epoch` |
| `internal/manifest/provider.go` | 8 | the provider's signature |
| `internal/api/api.go` | 30 | the parameter, `manifestEpoch` |
| `internal/atlasharvest/state.go` | 60 | `RewoundState` |
| `internal/config/rootsof.go` | 30 | `FileLibraryRoots` |
| `internal/updater/install.go` | 25 | `InstallOptions.RestoreGuard` |
| `internal/updater/disarm.go` | 45 | `AskBeforeMigrating` |
| `internal/fsutil/rename_noreplace.go` | 12 | the seam's setter |
| `internal/doctor/doctor.go` | 30 | the line, its place, managed |
| `cmd/bridge/backup.go` | 80 | usage, the journal's branch, dispatch |
| `cmd/bridge/restore_database.go` (new) | 300 | both commands, prompts, outputs |
| `cmd/bridge/restore_remedy.go` (new) | 120 | the exact-build remedy |
| `cmd/bridge/update.go` | 45 | the early refusal, `--check`'s advice, the guard |
| `cmd/bridge/main.go` | 25 | serve's line; the guard on two installs |
| `cmd/bridge/doctor_restore.go` (new) | 150 | the doctor's line |
| `cmd/bridge/doctor.go` | 10 | its wiring |
| **Production total** | **3,420** | 31 files; the total binds below the sum of its rows (3,469) |

**Tests:**

| File | Cap | Tests |
|---|---|---|
| `internal/backup/restore_database_test.go` (new) | 1,500 | T8 to T13, T15 to T18, T22 to T26, T29 to T32, T38, T40, T44 to T46, T53, T56 to T58 |
| `internal/backup/restore_lockorder_test.go` (new) | 260 | T14 |
| `internal/backup/restore_crash_test.go` (new) | 380 | T19 |
| `internal/backup/restore_powerloss_test.go` (new) | 360 | T20 |
| `internal/backup/restore_sharing_windows_test.go` (new) | 140 | T21 |
| `internal/backup/restore_owner_test.go` (new) | 100 | T21's root row |
| `internal/backup/restore_byhand_test.go` (new) | 220 | T48 |
| `internal/atlasharvest/state_rewind_test.go` (new) | 120 | T47 |
| `internal/manifest/sync_cursor_epoch_test.go` (new) | 240 | T43 |
| `internal/manifest/restore_prepare_test.go` (new) | 150 | T16's half, the staged open, T59 |
| `internal/api/manifest_epoch_test.go` (new) | 180 | T42 |
| `internal/updater/install_guard_test.go` (new) | 110 | T50's half |
| `cmd/bridge/restore_database_test.go` (new) | 460 | T29's and T55's command halves, T51, T54 |
| `cmd/bridge/update_restore_test.go` (new) | 240 | T49, T50, T52 |
| `cmd/bridge/doctor_restore_test.go` (new) | 160 | T34 |
| `internal/api/health_features_complete_test.go` | 5 | `manifestEpoch` |
| `cmd/bridge/store_path_pin_test.go` | 12 | the staged path |
| `internal/manifest/golden_wavpack_ape_test.go` | 5 | `epoch` dropped as `generatedAt` is |
| `internal/manifest/format_view_test.go` | 20 | the built and streamed manifests compared with `epoch` |
| `cmd/bridge/install_guard_pin_test.go` (new) | 40 | every `InstallOptions` literal sets the guard |
| **Test total** | **4,700** | 20 files; the total binds below the sum of its rows (4,702) |

**Records:**

| File | Cap |
|---|---|
| `docs/backup.md` | 170 |
| `PROTOCOL.md` | 25 |
| `.claude/rules/cli-serve.md`: the database-only restore's line, condensed | 6 lines (long lines) |
| `.claude/rules/scanner.md`: the store-path and `RenameNoReplace` bullets, and the opener's sync | 6 lines |
| `.claude/rules/wire.md`: the epoch bullet | 4 lines |
| `.claude/rules/config-lifecycle.md`: the install's guard in its B692 bullet, the store-path rule in its B613 bullet | 4 lines |
| `ops/History-rules-cli-serve.md` | 120 |
| `ops/History-rules-scanner.md` | 60 |
| `ops/History-rules-wire.md` | 40 |
| `ops/History-rules-config-lifecycle.md` | 40 |
| `ops/engineering-log/2026-12/<date>-b653-pr-2c--<branch>.md` | 225 |
| **Records total** | **700** |

**Total: 8,820 added lines** over about 62 files. It is the sum of each piece's cost:
- **The parked core, rebuilt on main** (the swap, the put-back, the records, the preparation, the
  root form), plus the commands: about 2,250 production lines, against the parked 2,140, its
  comments the house's density.
- **What the parked attempt never had:**
  - the update's two refusals and the exact-build remedy, about 190 lines;
  - the private stage and its leftovers, about 170;
  - the strict harvest rewind, about 150;
  - the executable's SHA-256 and the run record's binding, about 120;
  - the usage refusals, about 40.
- **The epoch's wire:** about 230 lines, as the parked attempt's.
- **Tests:**
  - the groups the parked attempt left unbuilt, about 1,350 lines: T14, T15's matrix, T19's
    two-stage row, T20 and T21's native legs;
  - the update and remedy tests, about 610;
  - the recipe's walk, about 220;
  - the strict rewind, about 120;
  - and its rebuilt cases, the rest.
- **Records:** the recipe and the build remedy add to the parked attempt's.

**A way to keep each review smaller**, for the decision that admits the implementation (§7):

| PR | Holds | Production | Tests | Records |
|---|---|---|---|---|
| 2c-1 the epoch | §2.9: the manifest's `epoch`, the decision, `manifestEpoch`, `PROTOCOL.md`, with its iOS mirror. It stands alone and changes no restore | 230 | 600 | 90 |
| 2c-2 the update's guard | §5.1 and §5.2's remedy helpers: the guard, the early refusal, `--check`, the executable's SHA-256, and the records' types and strict reader, whose facts its words print. Inert until a journal exists, which only tests write until 2c-3 | 450 | 650 | 110 |
| 2c-3 the restore | everything else | 2,740 | 3,450 | 500 |

### 6.5 What the controls and the native cases cost

**Controls.** About 64 compile-safe controls, listed per test above. Each is a `go test
-overlay` of the mutated file, or a prebuilt test binary run with that test alone, at 20 to
40 s each once the build cache is warm: about 35 minutes. T21's three controls and the Windows
rows run only on a Windows runner.

**Native cases:**
- T19's matrix: about 34 rows, each a stop and a recovery, at 1 to 2 s, so 2 to 3 minutes for
  each system.
- T21: about a minute on Windows.
- T14's child writer: about 10 s.
- T20's model: under a minute; its layouts are tens per step.

**Repeated cases.** T14, T19, T20, T21, T22 and T43 at `-race -count=10`, in four lanes: 25 to 40
minutes.

**The race gate** for the touched packages, at recent measured times: `cmd/bridge` about 1,700 s,
`internal/manifest` about 1,650 s, `internal/backup` about 750 s, `internal/api` about 150 s,
`internal/updater`, `internal/atlasharvest` and `internal/doctor` under 100 s each.

### 6.6 What the implementation runs, and this change does not

- **The gate:** `make fmt vet test build-all` through the build slot, and `-race` on every touched
  package.
- **Vets and builds:** `GOOS=windows` and `GOOS=darwin` `go vet` and `go test -c` of the touched
  packages, and `GOOS=linux GOARCH=386 make vet`.
- **The repeated cases:** T14, T19, T20, T21, T22 and T43 at `-race -count=10`.
- **CI's native legs** on the PR: Linux, macOS and Windows carry T19's and T21's native rows and
  T43's coarse-clock rows. Pushing is the owner's.
- **The v1 protocol's mirror:** `docs/BridgeProtocol.md` byte-identical, the app's DTO with
  `epoch`, and its fixtures, in the iOS repository, as one PR pair.
- **Doc guards:** `make docs-check`, and cmd/bridge's citation and docblock guards after any
  rename.
- **The rules' sizes**, checked before they grow (`scripts/check-doc-budgets.py`), a long form
  moved out by `scripts/doc-split/move_entry.py` where a line will not fit. At `9a6e77a1`,
  `config-lifecycle.md` stands at 99.8% of its budget and CLAUDE.md at 96.4%. An entry moves out
  of `config-lifecycle.md` before its two bullets change.

## 7. Open decisions, unverified claims, follow-ups

**Decisions this design leaves to the owner:**

1. **An original gone for good, or changed, under any phase** stops the command (§4.6, rows 27,
   28 and 30).
   - The command refuses, keeps the journal and moves nothing. The recipe stops on it too.
   - The bridge cannot start until the original is put back where it was recorded, at its name
     or in its folder.
   - This design offers no way past it in 0.2.5. An abandon path that keeps the rest would be a
     new flag, which is a scope increase: decide whether 0.2.5 ships one.
2. **One implementation PR, or the three of §6.4.**
3. **Storage the barrier refuses** (tmpfs, a volatile overlay, a medium it cannot tell) is refused
   by the database-only restore, where the full restore runs.
4. **The full restore's usage:** an operand after its snapshot becomes exit 2 (§2.1). Today it
   runs.

**Claims not verified here:**
- **The app takes a row or tombstone sent twice as it takes one sent once** (§2.9: a
  matching-epoch delta lists from the cursor inclusive). The iOS repository is not on this host;
  the mirror PR confirms it.
- **`mv -n`'s exit status** when its destination exists differs across coreutils releases.
  That is why every move of the recipe is checked after it.
- **A Windows handle that shares reading and writing but not deleting refuses `MoveFileEx`** with
  `ERROR_SHARING_VIOLATION`. That is the build-ci rules' account, not run here.
- **Rename is atomic across two directories** on ext4, XFS, btrfs and APFS, as §3.8 assumes.

**Follow-ups proposed for the backlog**, each by its title alone:
- the full restore keeping its originals too, through this swap, and restarting its coverage;
- `bridge restore --undo <run>`;
- coordinating updates of data directories that share one program.

## 8. The checks on this change

This change adds `ops/plan-b653-database-restore-design.md` alone. Before its commit it ran:
- `python3 scripts/rules-for.py` on the path, which reports no rules file;
- `git diff --check`;
- the one-file diff;
- `make docs-check` with the document staged.

The run of `make docs-check` on the final head is recorded in the report on this change.
