## 2026-12-16 — B1041 PR 2a: durable ordinary history writer, unserved upload handler, and contract pins

### Scope and posture

B1041 PR 2a builds the durable identified playback-history storage layer, the unserved identified-batch decoder
and admission handler, the mixed `GET /v1/history` feed projection, and the protocol and model pins for resend
scope and receipt expiry. No route is registered for `POST /v1/history/identified-batch`, no capability flag
(`historyEventIds`, `rendererHistory`, `stateLinkV1`) is advertised, no local playback capture is enabled,
`internal/player/` is untouched, `ProtocolVersion` remains `1`, and `internal/api/statewire` remains a leaf
package imported only by tests.

PR 1's engineering log record (`2026-12-15-b1041-pr-1--feat-b1041-pr1-state-contract.md`) was corrected in
place first for its four inaccuracies and line-length wraps.

### Schema v64 and ladder inventory

Migration v64 (`migrateIdentifiedHistoryV64` in `internal/manifest/store.go`) runs inside a single
`BEGIN IMMEDIATE` transaction that stamps `PRAGMA user_version = 64`:

- `playback_history_identified (source_incarnation, history_event_id, history_id, payload_digest, outcome,
  reason)` keyed by `(source_incarnation, history_event_id)` with `UNIQUE INDEX idx_history_identified_row`
  on `history_id`. No foreign-key cascade, no payload copy, and no backfill of pre-upgrade rows.
- `history_sync_state (id INTEGER PRIMARY KEY CHECK (id = 1), counter INTEGER NOT NULL DEFAULT 0)` seeded
  with `(1, 0)` for retry-only FULL-sync commit barriers.

`internal/manifest/ladder_schema_gen.go` was regenerated via `BRIDGE_UPDATE_LADDER_SCHEMA=1` and verified
unset (`TestTheLadderSchemaIsTheLadders`, 293 columns at version 64). `internal/manifest/deezer_pending_test.go`
keeps its `requireV63` assertions while expecting `LadderTop()` for current opens, and
`cmd/bridge/serve_refused_install_r4_test.go` probes `playback_history_identified` for the latest schema.
`TestHistoryV64` pins fresh, v63 upgrade, partial-table/partial-index resume, reopen, and v63 SQL forward
compatibility.

### Dedicated WAL+FULL writer and pinned-driver durability findings

`internal/manifest/history_identified.go` isolates identified history writes onto a lazy, single-connection
`*sql.DB` opened against the same `bridge.db` file under `Store.mu` via `CheckRestoreJournal` ->
`symlinkAtStore` -> `openStoreDB` (pinned in `internal/manifest/store_open_lock_sweep_test.go`). The DSN
sets `mode=rw`, `journal_mode(WAL)`, `busy_timeout(5000)`, `foreign_keys(1)`, `synchronous(FULL)`, and
`wal_autocheckpoint(0)` on the store's private VFS.

Four pinned-driver (`modernc.org/sqlite@v1.64.0`) behaviors shaped the design:

1. **Landed-BEGIN cancellation (`stmt.go:111-145`, `conn.go:1177-1204`)**: `stmt.go` can return `ctx.Err()`
   after SQLite started `BEGIN IMMEDIATE`, and `conn.IsValid()` ignores open-transaction state. `beginImmediateOn`
   unwinds any failed `BEGIN IMMEDIATE` through `immediateTx.Rollback()` (rolling back on `context.Background()`
   or discarding the connection with `driver.ErrBadConn`).
2. **Unchecked auto-checkpoints (`lib/sqlite_g_000000000007fd6b.go:12197-12204`)**: `_sqlite3WalDefaultHook`
   discards checkpoint errors. The dedicated writer disables automatic checkpoints (`wal_autocheckpoint(0)`),
   re-verifies `journal_mode=wal`, `synchronous=2`, and `wal_autocheckpoint=0` on every checkout (discarding
   mismatched connections via `driver.ErrBadConn`), and performs checkpoints only through explicit checked
   `CheckpointDurableHistory` (`PRAGMA wal_checkpoint(TRUNCATE)` requiring zero error, `busy == 0`,
   `log >= 0`, and `checkpointed == log`).
3. **Ignored parent-directory fsync errors (`lib/sqlite_g_0000000000007d00.go:19631-51`)**: `unixSync` ignores
   directory sync errors. After commit or checkpoint, `ensureDurableParentSynced` inspects `s.path` and the
   database's recovery file (`-wal`) via `os.Lstat` and `os.SameFile` (opening no extra DB descriptors that
   could drop POSIX `fcntl` locks) and runs checked `fsutil.SyncParentDir(s.path)` whenever either file is
   created or replaced, caching stat identity only after sync succeeds.
4. **Retry-only FULL barriers and platform scope**: an identical resend with zero new inserts increments
   `history_sync_state.counter` inside the `BEGIN IMMEDIATE` transaction so SQLite syncs a fresh WAL commit
   frame before acknowledging visible evidence. Because only Linux has a proven directory and file durability
   barrier (Windows `fsutil.SyncParentDir` is a no-op and macOS is unproven here), non-Linux hosts return
   `ErrDurableHistoryUnsupported` before opening the dedicated pool or writing anything, while legacy upload
   and feed keep working.

`Store.Close` fences lazy durable opens under `s.durable.mu` and closes both pools; `openConnections` counts
`s.db`, `s.durable.db`, and pending lazy opens so `letGoOfTheHold` retains the cross-process lifetime lock
until every durable transaction or lazy open drains (`TestHistoryWriterIsolation`, `TestHistoryWriterLifetime`).

Atomic insertion shares `insertPlaybackHistorySQL` with `InsertHistoryBatch`, normalizes paths once via
`NormalizeHistoryPath`, hashes all normalized fields (including `producerBinding`, `deviceToken`, exact
`math.Float64bits(DurationUsed)`, and output target) into a `"v1:"` SHA-256 digest, keeps sources independent,
logs conflicts by class only without payload values, and retains retry evidence across `ReapPlaybackHistory`
(`TestHistoryAtomicRetry`, `TestHistoryEvidenceAfterPrune`).

A test-only tracing VFS (`bridgenf_trace`, allocating wrapped `sqlite3_io_methods` in SQLite C memory via
`Xsqlite3_malloc` for `-race`/`checkptr` cleanliness) pins WAL commit-frame sync, refusal of header-only or
main-DB-only sync, >1,000-frame threshold commits with main-DB sync failures armed, explicit checkpoint
ordering (DB write -> DB sync -> recovery-file truncate), four `SIGKILL` crash cuts, and synced-writes-only
disk-image replay across commit and checkpoint cuts (`TestHistoryCommitBarrier`, `TestHistoryCrashCuts`).

### Unserved upload handler, mixed feed, and protocol pins

`internal/api/history_identified.go` implements unexported streaming decode, validation, and storage behind a
narrow local `identifiedHistoryStore` interface returning typed replies with no HTTP error-writer calls,
preserving `TestEveryProtocolErrorRowIsSent` (`413 request_too_large` stays reserved). Refusal precedence is
4 MiB byte cap -> 200-item count on a syntactically valid `events` array (skipping excess tokens without
struct allocation) -> request shape (including lowercase UUID checks on `sourceIncarnation` and
`producerBinding`). `internal/api/history.go` projects `HistoryEventOut.HistoryEventID` into
`historyReadEventDTO.HistoryEventID` (`omitempty`) while keeping `HistoryStore`, legacy `POST /v1/history/batch`,
and ordinary exports/mixes unchanged (`TestIdentifiedPOST`, `TestIdentifiedBounds`, `TestIdentifiedMixed`,
`TestLegacyOverflowAndErrors`, `TestMixedHistoryFeed`).

`PROTOCOL.md` (lines 2652, 2660, 2664, 2670) pins identified upload admission/comparison/retention/platform
refusal, explicit reservation wording replacing `"nothing stores one yet"`, `Operation` resend scope refusal
(`400 bad_request` after conflict, bound scope for generation checks), and 90-day expiry ending receipt
availability alone while keeping intent binding and commit evidence against reapplication (`TestHistoryAdmissionRules`,
`TestTheSectionStatesAnOperationsCategoryGenerationAndItsReset`, `TestResendScope`,
`TestAnExpiredReceiptIsNeverAReceiptlessResend`). A companion iOS mirror PR copying `PROTOCOL.md` verbatim
is required to follow.

### Verification and negative controls

All four mandatory single-line negative controls were run on committed code, confirmed to fail with their
exact predicted diagnostics, reverted, and re-run green:

1. Writer DSN `FULL` -> `NORMAL`: `TestHistoryWriterIsolation` failed with
   `durable history writer synchronous=1, want 2`.
2. Digest equality -> `true`: `TestHistoryAtomicRetry` failed with `changed duration accepted`.
3. Feed ID assignment -> `""`: `TestMixedHistoryFeed` failed with `identified row lost historyEventId`.
4. Duration check `<= 0` -> `< 0`: `TestIdentifiedMixed` failed with `zero needs invalid_duration`.

### Round 2 — post-commit recovery file check

Review of `559e41ce` found that `ensureDurableParentSynced` accepted a missing database recovery file (`-wal`) on both
cached and uncached paths after `tx.Commit()`. Because the durable writer keeps its `journal_mode=wal` connection open
with `wal_autocheckpoint=0`, a missing recovery file after commit means the file was unlinked while the open descriptor
kept writing to an unlinked inode, risking loss of acknowledged history before a checkpoint.

`ensureDurableParentSynced(requireWAL bool)` now takes `true` after `InsertIdentifiedHistoryBatch` commits and `false`
after checked `CheckpointDurableHistory` (`TRUNCATE`). With `requireWAL` true, `os.IsNotExist` on the single `-wal`
`os.Lstat` immediately returns `"durable history recovery file missing"` before either success path runs — syncing
nothing, leaving cached `dbStat`/`walStat` untouched, returning no results, and skipping `afterCommit`. The checkpoint
path, the pre-checkout `-wal` reset, and the open connection are left unchanged: once its recovery file vanishes,
later writes and resends on that connection keep failing closed with the same error until the store is reopened.

- **Reds at `559e41ce`:** `TestHistoryMissingRecoveryFileRefused/cached` (`:496`) and `/uncached` (`:547`) succeeded
  at `559e41ce` instead of returning `"durable history recovery file missing"`;
  `TestHistoryCheckpointAllowsMissingRecoveryFile` stayed green.
- **Negative controls & greens:** reverting the `ensureDurableParentSynced` change re-reddened `/cached` (`:496`) and
  `/uncached` (`:547`); passing `requireWAL = true` on the checkpoint path reddened
  `TestHistoryCheckpointAllowsMissingRecoveryFile` (`:580`). Both restored clean and passed under `-race`.

### Round 3 — replaced or recreated database and recovery files

Review of `55df8c75` found that while post-commit checks refused a missing recovery file (`-wal`), a recovery or
database file present with a changed identity still took the uncached path in `ensureDurableParentSynced`, synced the
parent directory, cached the replacement's identity, and acknowledged the commit or checkpoint. On one writer
connection, a replaced file, a file recreated after checkout (where pre-checkout `Lstat` cleared `walStat`) or after a
missing-file checkpoint, or a write after a refusal/connection discard could all pass while SQLite kept writing to the
unlinked inode.

`checkoutDurableConn` now checks a connection-local SQLite TEMP table (`_bridge_durable_writer_conn` in
`sqlite_temp_master`) after the pragma checks pass, discarding the connection with `"durable history writer connection
marker failed"` on error. A new connection schedules a recovery-file identity reset and marks the parent unsynced while
preserving the cached database-file identity for the `Store`'s life; the pre-checkout missing-file clearing was removed.
`ensureDurableParentSynced` separates observed identities from parent-sync state: it checks any latched refusal first,
keeps single `os.Lstat` calls, refuses changed database (`"durable history database file replaced"`) or recovery
(`"durable history recovery file replaced"`) identities and post-commit missing recovery files (keeping `walStat` on
missing-file checkpoints), latches those refusals on the store until reopen without syncing or mutating cached
identities, records newly observed identities before syncing (retaining them if sync fails), and checks the latch right
after taking `Store.mu` in `InsertIdentifiedHistoryBatch` and `CheckpointDurableHistory` (follow-up `B1457`).

- **Reds at `55df8c75`:** ten of eleven cases in `TestHistoryFileIdentityRefused` and
  `TestHistoryNewWriterConnectionResync` failed at their predicted assertions: `replaced` (`:694`),
  `recreated_after_checkout` (`:734`), `recreated_after_checkpoint` (`:764`), `database_replaced` (`:792`),
  `checkpoint_recovery_file_replaced` (`:808`), `checkpoint_database_replaced` (`:824`), `latched_after_refusal`
  (`:856`), `new_connection_database_replaced` (`:924`), `first_sync_failed_then_replaced` (`:955`), and
  `same_recovery_file` (`:987`); `recreated_recovery_file` passed at `55df8c75` by design.
- **Negative controls & greens:** all seven mutations on committed `9e27a65e` failed on their exact predicted
  assertions — (1) removing changed-identity refusals reddened `replaced`, `database_replaced`, and both checkpoint
  cases (plus the other five refusal cases), (2) restoring pre-checkout clearing reddened `recreated_after_checkout`
  (`:734`), (3) clearing `walStat` on missing-file checkpoints reddened `recreated_after_checkpoint` (`:756`, `:764`),
  (4) disabling the new-connection rule reddened `same_recovery_file` (`:987`) and `recreated_recovery_file` (`:1013`),
  (5) removing the latch reddened `latched_after_refusal` (`:872`), (6) clearing `dbStat` on a new connection reddened
  `new_connection_database_replaced` (`:924`), and (7) caching only after sync reddened
  `first_sync_failed_then_replaced` (`:955`). Each restored clean and passed focused `-race` reruns.

### Round 6 — checkout identity, directory barrier, inactivity sweep, and migration hardening

Round 6 hardens the reserved durable writer's checkout and parent-directory barrier inside
`internal/manifest/history_identified.go` (leaving `Store.db`, migration SQL, `PROTOCOL.md`, and other database
openers unchanged; follow-up `B1457` remains open before any activation):

- **Checkout close fence, pre-acquisition check, provisional identity binding, and pre-mutation check**:
  `checkoutDurableConn` now checks `s.durable.closed` and registers `s.durable.pending` under `s.durable.mu` before
  inspecting paths with `os.Lstat`, so a closed store returns `sql.ErrConnDone` without latching or inspecting a
  replaced path (`TestHistoryWriterLifetime/closed_store_replaced_database_returns_conn_done`). Before calling
  `ensureDurableDB` or `db.Conn`, it checks any latched refusal and established database-file identity (`d.dbStat`),
  refusing a replaced database before opening the pool or acquiring a connection
  (`TestHistoryPreAcquisitionDatabaseCheck`). Across first writes, recycled connections, and failed first
  transactions, it binds provisional database and recovery-file (`-wal`) identities (`provDB`, `provWAL`) from
  pre-open and post-open `os.Lstat` observations, verifies current file identities after the pragma and TEMP-table
  marker checks and before returning the connection for any mutation (refusing and latching an unbound new connection
  whose recovery file is absent), preserves comparison identity across conflict-only batches and missing-file
  checkpoints, and preserves all `"durable history "` refusal messages through `sanitizeDurableErr`
  (`TestHistoryCheckoutIdentityBinding`, `TestHistoryPreMutationCheckoutCheck`).
- **Independent directory barrier after observed recovery-file absence**: `walAbsentSeen` records observed
  recovery-file absence at pre-open checkout, post-marker checkout, and final post-commit/checkpoint inspection
  independently of `synced`. When the recovery file is later present, `ensureDurableParentSynced` requires a fresh
  checked `fsutil.SyncParentDir` even on the same writer connection and retains that obligation across failed sync
  attempts until a sync succeeds with the recovery file present (`TestHistoryDirectoryBarrierAfterAbsence`).
- **Production inactivity proof and closed-DB zero-write check**: `TestDurableHistoryWriterIsUnreachableInProduction`
  walks every non-test `.go` file on disk (regardless of OS suffix or build tags), matching all watched identifiers
  and selectors across every `FuncDecl` and `GenDecl` (including method values, method expressions, package-level
  vars, and direct `Store.durable` accesses in `internal/manifest`). It proves `openDurableHistoryDB` ->
  `ensureDurableDB` -> `checkoutDurableConn` -> `InsertIdentifiedHistoryBatch` / `CheckpointDurableHistory` and
  `handleIdentifiedHistoryBatch` have zero production callers or registrations, direct `Store.durable` access outside
  `history_identified.go` is confined to `Store.Close` (close fence) and `openConnections` (drain accounting), and
  test-only support files carry no production reachability. `TestAnIdentifiedHistoryUploadIsNotRouted` and
  `TestIdentifiedPOST` now compare `playback_history`, `playback_history_identified`, and `history_sync_state.counter`
  before and after a valid authenticated POST on a closed database (no extra descriptor on a live store), keeping
  status, route-registry, and row-count assertions independent.
- **Migration and transaction cleanup coverage**: `TestHistoryV64` now verifies `playback_history_identified`'s exact
  ordered primary key `(source_incarnation, history_event_id)` via `PRAGMA table_info`, `idx_history_identified_row`'s
  uniqueness, non-partial flag, and exact `history_id` column via `PRAGMA index_list`/`PRAGMA index_info`, initial
  singleton `(id = 1, counter = 0)`, explicit empty `HistoryEventID` across every legacy `ListHistory` leg, and the
  `partial-sync-state` upgrade leg. `TestBeginImmediateFailureConnectionHandling` pins `beginImmediateOn` across
  write-lock contention (shortened connection-local `busy_timeout`), pre-`BEGIN` cancellation (failed `ROLLBACK`
  discarding the physical connection via `driver.ErrBadConn`), and landed-`BEGIN` cancellation (successful `ROLLBACK`
  reusing the same physical connection), followed by exported `InsertHistoryBatch`.
- **Negative controls & compatibility**: Every new checkout/barrier decision, the AST inactivity sweep (direct call
  and non-call package-level `var` method expressions), live route registration, v64 schema SQL (non-unique index,
  partial index, wrong index column, swapped PK, extended PK, non-zero initial counter, non-empty legacy
  `HistoryEventID`), and failed-`BEGIN` cleanup restoration were count-asserted and verified red on disposable copies
  of committed code, then restored byte-for-byte and re-run green under `-race`. Downgrade compatibility was also
  measured directly against the base v63 binary and packages (live `OpenStore`, `scan`, `doctor`, `ListHistory`, and
  `InsertHistoryBatch` preserve v64 schema and rows; the v63 snapshot verifier independently refuses v64 snapshots
  with `schema-newer`).
