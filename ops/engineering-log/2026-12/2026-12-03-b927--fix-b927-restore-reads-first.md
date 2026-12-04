## 2026-12-03 — B927: a restore reads its whole snapshot before its first write, and gives up on a snapshot that stops answering

Branch `fix/b927-restore-reads-first`, from main 4e936338, two commits past 1de8a147; neither
touches `internal/backup` or `cmd/bridge/backup.go`, so every line cited below at 1de8a147 is
the same at 4e936338. Commits: 6b8c23d1 (the change and its tests), 59aef7a6 (one row of the
stop table), 0ea6c8c7 (this record and the rule: `cli-serve.md`'s line after B826's restore
entry, its long form at the end of `ops/History-rules-cli-serve.md`), a17482c3 (a file a
manifest lists twice, staged once), and the commit that adds that one here.

### The sequence

Backlog B927, pre-existing. `bridge restore` hands its signal context to the restore as
`RestoreOptions.Context` (`cmd/bridge/backup.go` 577). The contract (`player_reservation.go`
33-38, and B826's entry) was that the context stops the wait for the snapshot folder's lock and
nothing after, because a restore stopped between its writes would leave the install half
restored. That reason stands; what it left unstopped was every read of the snapshot.

### The first hazard: reads with no bound, under four locks

At 1de8a147 `RestoreWithOptions` (`internal/backup/backup.go` 571) held the store's lifetime
lock (588), the snapshot folder's (593), the install marker's where it replaces the database
(622) and bridge.yaml's (645), and read the snapshot with no bound and no stop. Before its first
write (`recordRestoredStore`, 733): the migration probe (617, `snapshotUserVersion`,
`restore_store.go` 26, whose reader nothing stops), the database's admission stat (621,
`restore_store.go` 56-61), the console account (676), the player's UUID (686) and its DSD state
(700). After it: the reservation's snapshot half (755, `snapshotReservationFloor`,
`player_reservation.go` 101), each mapped file's stat (795), bridge.yaml (815) and every copy,
the database's included (`copyFile`, 878, `copyFileCtx(context.Background(), …)`). A read
parked in the kernel on a mount that stopped answering never returned: Ctrl-C did nothing, and
only a kill ended the restore, with those locks held until then. `holdSource` gave up on its own
worker (`restore_source.go` 246-293, `awaitSourceWorker` 299); nothing after it did.

### The second hazard: the live WAL went before the database was read

For `bridge.db` the live `-wal` and `-shm` were removed (872-876) before `copyFile` read the
snapshot's database (878). A read that failed there left the live database without the frames
its WAL held, for a source never read whole. The comment at 795-804 refused that order for a
stat error; a read error during the copy still took it.

### The design

Every read of the snapshot now comes before the first write, each on a worker the restore can
give up on (`readFirst`, `restore_source.go`): the probe (only `snapshotUserVersion` on the
worker; the rest of `restoreMigrationHeld` reads the live install and stays where it was), the
admission stat (`statFirst`, its one answer the marker's admission and the copy's), the account,
the UUID, the DSD state and bridge.yaml's bytes (`readFileFirst`), the reservation's snapshot
half, each mapped file's stat, and every copy staged beside its target (`stageCopy`). The
restore waits for a worker until its context ends, then `StopWriteBound` more, as
`awaitSourceWorker` waits but without its watchdog, since a large database read from a slow
mount is legitimate and has no time bound; then it refuses, its error wrapping the context's,
naming the read below the snapshot as it was given, saying nothing was restored, and naming the
staging file a stage was still writing, which the worker removes when its read returns and the
process's end may leave (no sweep of `.bridge-bak-*` exists). The context is asked before each
read begins and right after each answer: a stop seen there refuses alike, whatever the read
answered. A stage reads through an unpaced pacer (`dbFile`), so a stop ends it between two
chunks; the snapshot's own writer, which copies and commits once, keeps its path
(`writeFromHashedWithHook`, whose body is `stageHashed` with the rename it always made).

A stage is a staging file in its target's directory, or, while that directory is not there (a
TLS pair in a new folder), in its nearest ancestor that is, which gives it its owner; the
directory is made at the file's turn as before, and the rename lands on the same filesystem. A
worker only reads: into memory, or into its staging file, handed to the restore as soon as it
is made. A stage handed over is the restore's, removed on any return before its rename (a later
read's give-up or error, the config's refusal, the barrier's, a failed rename); one whose
hand-over loses to a give-up is its worker's to remove. A file a damaged manifest lists twice
is staged once and renamed once: before, it was copied twice; staged twice, its first stage
would be left behind and its second rename would fail once the first had landed.

The writes keep their order: the install marker's record, the seal's completion, the
reservation's live half (the adoption, the floor's read, the jump, the durable raise), the
queue, the UUID, the DSD state, then the loop, where each copy's rename takes the place its copy
had, the marker's release and `dbReplaced` after the database's, the epoch minted as before.
`beforeWrites` runs once the last read has answered; from there the context is not asked again
and the restore runs to its end. The live `-wal` and `-shm` go only once the database's stage
has answered whole. The config is compared before the first stage, since the targets may be
the old config's, and again after the last, so a long stage is covered. The bound for a
floorless snapshot of this bridge (`floorlessSnapshotBound`) moved with its read, after the
barrier check and before the record: its refusal now says "nothing was restored" truly, and
comes ahead of the seal's completion and of a seal's failure.

### The contract's extension and its scope

`RestoreOptions.Context` stops the restore anywhere before its first write: the lock's wait and
every read of the snapshot. It never stops a write. The bound covers a snapshot that stops
answering beside a destination that answers: snapshots live under the data directory by
default, so the two can share a stalled mount, and the config's, the install marker's and the
store's unlocks and every write touch the destination synchronously and are not stopped. The
snapshot folder's unlock stays bounded by `releaseBound`, the folder marked in this process past
it. Three docblocks that said the context stops nothing after the lock now say this
(`cmd/bridge/backup.go`, `restore_store.go`'s `holdRestoreMarker`, `RestoreWithOptions`'s).

### Disk

Before, one staging file existed at a time, the live `-wal` and `-shm` gone before the
database's: the peak beside the live files was the database's copy. Now every stage exists at
once before the first rename, beside the live files and their sidecars: for a snapshot with a
large database the peak is the live database, its WAL and shared memory, and the snapshot's
database staged, with the token store's, the TLS pair's and the harvest's copies (kilobytes).
Nothing checks free space first, then or now; a disk that fills during a stage now refuses with
nothing written, where the copy filled it after the WAL had gone and the files before it were
restored.

### Near-clones, reported and not fixed

- The snapshot's own writer (`captureInto`, `backup.go` 372, `copyFileHashed(ctx, …)`) reads the
  live install's files, not a snapshot's, holding the live store's shared hold (`holdLiveStore`,
  278-282, through the capture) and its ownership of the new snapshot: its context stops only
  the open's sharing-violation wait, never the copy, so a stalled read holds both past a cancel.
- No export of a snapshot reads one in `internal/backup` or `cmd/bridge`.
- The legacy restores (`legacy_restore_test.go`, stand-ins for 0.2.1 and main before 5a0) read
  with `copyFile`, `os.Stat` and `os.ReadFile` and no context, and take no lock: a stall holds
  none.
- The verification (`finish.go` 225 and the check's paced reads) and the prune with its orphan
  sweep (`backup.go` 1584 and 1722's `readManifest`) read under the backups folder's lock on one
  worker each, their callers bounded within `StopWriteBound` of a stop: the worker given up
  keeps the lock until its read returns, the folder marked (`ErrCheckStillRunning`), by design.
- The restore's admission (`restore_source.go`'s `takeSource`, its manifest read under the
  folder's lock) is the same, marked as a restore's hold (B826); `CheckRestoreSource` holds no
  lock past its try.
- `LooksLikeSnapshotDir` (`backup.go` 2090, `bridge backup --verify`'s first look) reads a
  manifest with no bound, before the command takes any lock: a stall hangs it and holds none.
- `copyFile` and `copyFileCtx(context.Background(), …)` have no production caller left; the
  legacy stand-ins and `copyfile_internal_test.go` call them.

### Tests

`restore_reads_test.go` parks one named read through `SetRestoreReadHookForTest` (exported from
a production file, nil in production, for cmd/bridge's child) and runs the restore on a
goroutine under a bound of four `StopWriteBound`. `TestARestoreStoppedAtAReadThatDoesNotAnswerWritesNothing`
parks the probe, the admission stat, the DSD state, the reservation's snapshot half, a mapped
file's stat, the database's stage and the token store's (the database's handed over), cancels,
and requires the stop wrapped, the read named, the parked stage's file named and alone left,
every target, the live database with its seeded `-wal` and `-shm`, the reservation, the queue,
the UUID and the armed install marker's record unchanged, bridge.yaml's and the marker's locks
taken at once, the folder's free and the store's taken by another process while the read is
still parked; then lets the read go and requires nothing changed and no staging file left. Two
rows let the read go before the give-up: bridge.yaml's, the last read, and a stage.
`TestARestoreStoppedOnceItsLastReadHasAnsweredRunsToItsEnd`,
`TestADatabaseThatCannotBeReadLeavesTheLiveOneAndItsSidecars` (the snapshot's `bridge.db` a
directory), `TestARestoreStagesATargetWhoseDirectoryIsNotThereYet`,
`TestAConfigChangedWhileTheDatabaseIsStagedRefusesTheRestore` and
`TestAFloorlessSnapshotOfThisBridgeIsRefusedBeforeTheRestoresRecord` and
`TestAManifestThatListsAFileTwiceRestoresItOnce` cover the rest;
`requireUntouched` now also fails on a staging file left, so the config-turn refusals check it.
cmd/bridge's `TestBridgeRestoreStoppedInItsDatabasesStageSaysWhatItLeaves` runs bridge restore
as a process, its database's stage parked once written, and SIGINTs it: exit 1, the give-up's
words naming the staging file, the data dir unchanged but for that file (lock files aside, made
before the first read). No existing case asserted files written before a source error.

Eight controls, each a `go test -overlay` over the commit's files, predicted before they ran:
the stage committed inside its worker turned the database stage's row red at its check after
the late answer; the sidecars removed before the stage turned the unreadable database's case
red on both; a wait with no context turned every row not let go early red, "the restore did not
give up"; the reservation's read moved after the record turned its row red on the marker's
record; the store's hold kept turned every row red at the other process's take; the check after
each answer dropped turned bridge.yaml's row red (the restore wrote), and the early stage's
row, whose refusal then came at the next read's own check, naming it; the floorless bound run
where it was turned its case red on the marker's record and the seal; the guard for a file
listed twice removed turned its case red at the second rename.

### Round 2

Resumed at 51f56d0d; every line below is cited there. Commits: c0285d0c (the seams alone),
4289ccf7 (the change and its cases), and the commit that adds this section and the cases to the
History's list. `legacy_restore_test.go` 253 is in `restoreBefore5a0`, a frozen copy of the
restore at 71af3f26 that stands in for an older release, not a mirror of the live loop: it is
unchanged.

**A stage whose open returned after the give-up made a staging file.** `stageCopy`
(`backup.go` 1898-1919) opened the snapshot's file through `atomicwrite.ReadWithRetryCtx`
(1905-1910), which asks no context once the open has succeeded (`internal/atomicwrite/read.go`
21-27), then walked the target's ancestors (1913-1915) and called `stageHashed`, whose
`os.CreateTemp` (1842) made a `.bridge-bak-*` and handed its name over (1847-1848), though
`readFirst` might have given the read up already and answered with no staging name
(`restore_source.go` 362-367), its locks let go. The pacer's first chunk check ended the copy
and the deferred removal took the file away (1851-1855), but a process that ended in that
window, as bridge restore does right after the give-up, left a file no answer named. The stage
now asks its context once the open has returned and the walk is done, immediately before
`stageHashed`, and returns the stop, the open file closed by the defer already there: nothing is
created, chowned or renamed past it. What that guarantees is the bound's scope: an open of the
snapshot's file that returns after the stop makes no staging file, beside a destination that
answers; a stall in the destination's own `os.Stat` during the walk, or between `os.CreateTemp`
and the name's hand-over, is outside it.

**The account's refusal came after writes had begun.** "the snapshot changed during the
restore" fired at the account's turn in the write loop (899-901), after `beforeWrites`
(789-792), `recordRestoredStore` (803-807), the seal's completion and every file listed ahead of
the account, though both its inputs were known before the first write: `accountRead` from the
read before the loop (680-690) and `present[AdminAuthFileName]` from the stat loop (764-770).
It is refused now right after the final config check (793-797) and before the record, with
"; nothing was restored" added; the loop's check is gone, a one-line comment there naming where
it went. After the config check and not before `beforeWrites`: `configStillAsRead`'s refusal is
a typed `*configChangedError` its callers match, which an earlier account refusal would mask.
A listed account the snapshot holds at neither its read nor its stat is still skipped
(660-663).

**Two early rows put disk work inside the bound.** The table let the server key's stage go at
`staged`, before its chmod, sync and close, and bridge.yaml's read at `begin`, before the read:
both had to finish within `StopWriteBound` after the stop, or the give-up won on a loaded host.
A third seam point, `answered`, fires in `readFirst`'s worker once the read has returned; both
early rows park there now, so nothing but the hand-over follows their release. The table
requires "which did not answer within" of every read it gave up and its absence from the two
answered early.

The History's list for the rule lacked `TestAManifestThatListsAFileTwiceRestoresItOnce`; it and
this round's cases are in it now.

The seams (`readStep` at "opened" once the stage's open has returned, at "made" in its `created`
wrapper, and at "answered") change nothing else, and the hook's docblock lists every point. At
c0285d0c the new cases ran red by name: the table's row that parks the database's stage at
`opened` ("made a staging file after the stop"), and
`TestAnAccountThatAppearsBetweenItsReadAndItsStatRefusesBeforeAnyWrite` (the old words, then
twelve files of the destination written or removed, the install marker's record among them).
With the change: that row and that case;
`TestAConfigChangeOutranksAnAccountThatAppeared` (the config changed while the account's stat
was parked, and the account appeared: the config's change answers, `config.ErrChangedInTurn`);
`TestAListedAccountTheSnapshotDoesNotHoldIsSkipped` (the restore succeeds, the token store is
restored, the live account keeps its bytes); the box's live account sits in its live set, so
`requireUntouched` checks it.

Four controls, each a `go test -overlay` of the change's `backup.go`, predicted in writing first:
the stage's new context check removed turned the `opened` row red, "made a staging file after
the stop", and no other; the new refusal moved, its words and all, back to the account's turn
in the loop turned the appearing account's case red on twelve destination files and the
marker's record, not on its words; the refusal moved ahead of the final config check turned the
config's case red, the account's words answering; the refusal widened to every listed account
its read missed turned the skipped account's case red. In each the other cases stayed green.

Runs at 4289ccf7: the stop table, `TestARestoreStoppedOnceItsLastReadHasAnsweredRunsToItsEnd`,
the file listed twice and the three account cases, `-race -count=5`, ok in 224.8 s (30 test runs,
50 rows); the stop table `-count=20` without `-race` beside two busy CPU loops, ok in 387.9 s,
all 200 rows, each early row 20 times of 20; the package once beside that load, ok in 372.2 s;
cmd/bridge's CLI case `-count=3`; `make fmt vet` and the windows and darwin vets; `make
docs-check` and the citation guards once this section was in.

Left for the follow-up: a damaged manifest that lists the config file or the console account
twice writes each twice, as the base did; and a stage that `stageHashed` removed, whose
`in.Close()` then stalls, is still named as left behind.
