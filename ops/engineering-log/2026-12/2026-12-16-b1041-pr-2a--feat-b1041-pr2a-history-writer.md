## 2026-12-16 — B1041 PR 2a: identified history writer on the ordinary pool, unserved upload handler, and v64 schema

### Scope and posture

B1041 PR 2a adds the v64 identified playback-history schema, an inactive identified-history writer on one pinned
connection from the store's ordinary pool, the unserved identified-batch decoder and admission handler, and the
mixed `GET /v1/history` feed projection. `POST /v1/history/identified-batch` remains reserved (`404`) and
unadvertised, no capability key (`historyEventIds`, `rendererHistory`, `stateLinkV1`) is advertised, no local
playback capture is enabled, `ProtocolVersion` remains `1`, and `internal/api/statewire` remains a test-only leaf
package. Activation waits on `B1457`.

### Schema v64 and ladder inventory

Migration v64 (`migrateIdentifiedHistoryV64` in `internal/manifest/store.go`) runs inside a single
`BEGIN IMMEDIATE` transaction that stamps `PRAGMA user_version = 64`:

- `playback_history_identified (source_incarnation, history_event_id, history_id, payload_digest, outcome,
  reason)` keyed by `(source_incarnation, history_event_id)` with unique non-partial index
  `idx_history_identified_row` on `history_id`, no foreign-key cascade, no payload copy, and no backfill of
  pre-upgrade rows.
- `history_sync_state (id INTEGER PRIMARY KEY CHECK (id = 1), counter INTEGER NOT NULL DEFAULT 0)` seeded with
  `(1, 0)` so retry-only batches commit and sync a WAL frame before answering a stored outcome.

`internal/manifest/ladder_schema_gen.go` tracks schema version 64 (`TestTheLadderSchemaIsTheLadders`),
`internal/manifest/deezer_pending_test.go` expects `LadderTop()` for current opens, and
`cmd/bridge/serve_refused_install_r4_test.go` probes `playback_history_identified`. `TestHistoryV64` pins fresh
opens, upgrades from v63 stores with duplicate legacy rows, partial pre-created v64 objects, reopens, ordered PK,
index properties, initial singleton counter, and empty `HistoryEventID` on legacy rows. `ReapPlaybackHistory`
prunes old ordinary rows by `started_at` while retaining retry evidence (`TestHistoryEvidenceAfterPrune`).

### Pinned ordinary-pool writer and durability barrier

`internal/manifest/history_identified.go` uses one pinned `*sql.Conn` from `Store.db` rather than a second SQLite
pool:

1. **Pre-flight refusals**: before touching SQLite, `InsertIdentifiedHistoryBatch` refuses with
   `ErrDurableHistoryUnsupported` when `!fsutil.SyncsParentDir` (as on Windows) and with `ErrDurableHistoryNoLocks`
   when `holdStoreShared` went on without kernel locks because the filesystem definitively answered it keeps none
   (`store_open_lock.go` reads `e.f == nil` under `storeLocks.Mutex` on both the fresh-lock and existing-entry
   arms, covering concurrent opens and hard-linked lock files). Legacy `POST /v1/history/batch` and
   `GET /v1/history` keep working.
2. **Serialization and lock scope**: `Store.identifiedMu` serializes identified writes end to end while `Store.mu`
   is held only across `BEGIN IMMEDIATE` through `COMMIT`/`ROLLBACK` via `beginImmediatePinned` (`keepConn: true`,
   keeping `conn` pinned for outer safety restoration while preserving `beginImmediateOn` and
   `TestBeginImmediateFailureConnectionHandling` for other callers).
3. **Safety raise, readbacks, and restore-or-discard**: before `BEGIN IMMEDIATE`, the writer runs
   `PRAGMA synchronous = FULL` (and `PRAGMA fullfsync = ON` on darwin) and reads back `journal_mode=wal`,
   `synchronous=2` (and `fullfsync=1` on darwin), refusing with nothing written and discarding the connection on
   mismatch. On every exit after raising safety (including cancelled contexts, rollbacks, and post-commit errors),
   it restores `PRAGMA synchronous = NORMAL` (and `PRAGMA fullfsync = OFF` on darwin) under `context.WithoutCancel`
   with readbacks; any restore or readback failure discards the connection via `driver.ErrBadConn` so no pool
   connection keeps `FULL`, and returns an error to the caller when it follows `COMMIT`.
4. **Post-commit barrier**: while still holding the pinned connection after `COMMIT`, the writer checks `-wal` with
   `os.Lstat` (requiring an existing regular file and opening no extra DB, `-wal`, or `-shm` descriptors) and runs
   checked `fsutil.SyncParentDir(s.path)` before reporting success. Retry-only batches increment
   `history_sync_state.counter` inside the `FULL` transaction so identical resends pass the full WAL and directory
   barrier before answering. Conflict-only batches write nothing and skip directory sync.
5. **Pool-wide darwin checkpoints**: `storeURI` includes `_pragma=checkpoint_fullfsync(1)`
   (`TestStoreURICheckpointFullFSync`) so every pool connection's checkpoints sync fully on darwin even while the
   pool default stays `synchronous(NORMAL)`; `storeURI`'s comment notes that identified-history evidence does not
   self-heal. `settle.go` inherits `storeURI`; `migration_pending.go` and `internal/backup/vacuum.go` open read-only
   and cannot checkpoint the live store. SQLite's default auto-checkpoint hook in `modernc.org/sqlite@v1.64.0`
   discards checkpoint errors, so durability relies on the explicit `FULL` commit sync plus checked directory sync,
   never on auto-checkpointing. macOS remains source-checked only and unqualified.

### Unserved upload handler, mixed feed, and verification

`internal/api/history_identified.go` keeps streaming decode, validation, and storage behind a narrow unexported
`identifiedHistoryStore` interface returning typed replies with no HTTP error-writer calls
(`TestEveryProtocolErrorRowIsSent`). Refusal precedence is 4 MiB byte cap, then 200-event count on a syntactically
valid `events` array without overflow allocation, then shape (`sourceIncarnation` and `producerBinding` lowercase
UUIDs). `internal/api/history.go` projects `HistoryEventID` (`omitempty`) onto `GET /v1/history` without altering
legacy upload or feed bytes (`TestIdentifiedPOST`, `TestIdentifiedBounds`, `TestIdentifiedMixed`,
`TestLegacyOverflowAndErrors`, `TestMixedHistoryFeed`, `TestTheLegacyHistoryUploadAndFeedKeepTheirBytes`).

`PROTOCOL.md` (lines 2652, 2660, 2664) states the platform-neutral refusal conditions (no directory barrier or
lockless filesystem), post-write `500` resend safety, exact normalized field comparison, evidence retention after
pruning, and explicit reservation (`TestHistoryAdmissionRules`). A companion iOS PR copying `PROTOCOL.md` verbatim
is required to follow.

Committed tests cover all six `SIGKILL` boundaries via a child re-exec harness confirming marker and signal wait
status (`TestHistoryKillBoundaries`), injected faults across directory sync, `-wal` stat, simulated failed
`COMMIT`, restore failure discard, readback mismatches, boundary cancellations, one-connection-pool cleanup,
no-locks and no-directory-barrier refusals (`TestHistoryFaults`), pool isolation and `Store.Close` lifetime
(`TestHistoryWriterIsolation`, `TestHistoryWriterLifetime`), atomic retry and pruning (`TestHistoryAtomicRetry`,
`TestHistoryEvidenceAfterPrune`), and the single AST inactivity sweep verifying unrouted reachability, zero
production route registration, `internal/manifest` DB open-site parity, and zero production hook assignment
(`TestDurableHistoryWriterIsUnreachableInProduction`, `TestEveryOpenerOfTheLiveDatabaseTakesTheStoreLock`,
`TestAnIdentifiedHistoryUploadIsNotRouted`, `TestHealthAdvertisesNoSharedStateKeyInEitherView`).

### Recorded verification and mutation controls

Narrowing the writer onto one pinned ordinary-pool connection landed in four commits after `e1873337`: `dfee3325`
(pinned writer, barrier, refusals, protocol update, and adapted tests), `688ccad8` (`SIGKILL` boundary, fault,
and DSN tests), `765b2b0f` (rules and engineering log), and `72c1539c` (32-bit `int` overflow fix in
`TestHistoryWriterIsolation` caught by `GOOS=linux GOARCH=386 make vet` at `765b2b0f`). No separate
pre-implementation red-first run log was saved prior to `dfee3325`/`688ccad8`; verification of those commits rests
on the committed tests, Linux syscall tracing, compatibility runs against `main`, and the ten logged production
mutations plus six inactivity-sweep mutations executed against `765b2b0f`, each verified single-anchor and restored
byte-for-byte to its pre-mutation SHA-256 with a green post-restore rerun:

- **Production mutations against `765b2b0f`:**
  1. Setting `PRAGMA synchronous = NORMAL` instead of `FULL` in `raiseIdentifiedSafety` failed
     `TestHistoryAtomicRetry` (`durable history synchronous=1, want 2`).
  2. Disabling the `syncMode != 2` readback check failed
     `TestHistoryFaults/readback_mismatch_refuses_with_nothing_written/wrong_synchronous` (`returned nil`).
  3. Disabling the `journal_mode` readback check failed
     `TestHistoryFaults/readback_mismatch_refuses_with_nothing_written/wrong_journal_mode` (`returned nil`).
  4. Disabling `syncFn(s.path)` in `InsertIdentifiedHistoryBatch` failed
     `TestHistoryFaults/dir_sync_fails_then_resend_passes` (`dir sync failure returned nil`).
  5. Disabling the `history_sync_state` increment on retry-only batches failed `TestHistoryAtomicRetry`
     (`retry-only counter=0->0 rows=1`).
  6. Disabling `if s.holdNoLocks` in `checkIdentifiedReady` failed all three subcases of
     `TestHistoryFaults/no_locks_refusal` (`no-locks insert = <nil>, want ErrDurableHistoryNoLocks`).
  7. Returning `noLock = false` on the existing-entry arm of `holdStoreShared` (`store_open_lock.go`) failed
     `TestHistoryFaults/no_locks_refusal/second_concurrent_opener` and `/hard_link_under_HoldLiveStore`
     (`store.holdNoLocks = false, want true`).
  8. Skipping `PRAGMA synchronous = NORMAL` in `restoreIdentifiedSafety` failed `TestHistoryAtomicRetry`
     (`durable history restore synchronous=2, want 1`).
  9. Setting `keepConn = false` in `beginImmediatePinned` (`store.go`) failed all three subcases of
     `TestHistoryFaults/one_conn_pool_cleanup` (`landed_begin_then_cancel` and `failed_row` read `synchronous=2`;
     `conflicts_only` hit `sql: connection is already closed`).
  10. Splitting the `playback_history_identified` insert into a second transaction failed
      `TestHistoryAtomicRetry/trigger_abort_and_commit_rollback_failure` (`partial leak: rows=2 ev=1`).
- **Inactivity-sweep mutations against `765b2b0f`:** adding a production direct call, function variable, or method
  value referencing `InsertIdentifiedHistoryBatch` failed `TestDurableHistoryWriterIsUnreachableInProduction`
  (`unexpected production reference to dormant history symbol`, total symbol count `28`, want `27`); adding
  `sql.Open` or `openStoreDB` in `internal/manifest/history_identified.go` failed with `unexpected DB open call`;
  assigning `identifiedHooks` in production failed with `production assigns identifiedHooks`.
- **Linux syscall-trace fault injection at `765b2b0f`:** injecting single-call `EIO` on the `-wal` commit `fsync`
  returned `durable history commit failed` with zero identified rows stored and a clean resend; injecting
  single-call `EIO` on the parent-directory `fsync` returned `durable history parent directory sync failed` with
  the commit standing and a resend that incremented `history_sync_state.counter` (`0 -> 1`) and answered
  `ordinary_only`/`not_shared`.

### Test hardening (`a7945ab9`, tests only)

No production code changed after `72c1539c`. On Windows, `fsutil.SyncsParentDir` is `false` and admission checks
the directory barrier before locks, so the shared `TestHistoryFaults/no_locks_refusal` assertion previously failed
on native Windows by receiving `ErrDurableHistoryUnsupported` where `ErrDurableHistoryNoLocks` was expected.

- **Simulated red-first before `a7945ab9`:** temporarily injecting `hasDirBarrier` returning `false` into
  `TestHistoryFaults/no_locks_refusal` on Linux failed all three subcases (`first_opener`,
  `second_concurrent_opener`, `hard_link_under_HoldLiveStore`) with
  `no-locks insert = durable history writer is unsupported on this platform, want ErrDurableHistoryNoLocks` (exit
  `1`). Native Windows execution itself runs in CI's `cross-platform` job rather than on Linux.
- **Test fixes in `a7945ab9`:** `TestHistoryFaults/no_locks_refusal` now pins combined-condition precedence on
  each lockless store (`hasDirBarrier` false expecting `ErrDurableHistoryUnsupported` and zero rows) before
  injecting `hasDirBarrier` true for `ErrDurableHistoryNoLocks` on every platform, while keeping
  `TestHistoryWriterIsolation`'s native unsupported-platform refusal check unchanged;
  `restore_fails_discards_connection/darwin_fullfsync_readback_still_on` runs the real safety restore, counts the
  `restoring=true` `fullfsync` readback (`1`), and asserts the exact error
  `"durable history restore fullfsync=1, want 0"`; all safety-raise readback mismatch and restore-failure cases
  pin physical connection discard through a checked single-slot temporary marker; and `requirePoolNormal`,
  restore-failure replacement checks, and `one_conn_pool_cleanup` share `assertConnPoolPragmas` verifying
  `synchronous=1`, `fullfsync=0`, and `checkpoint_fullfsync=1`.
- **Negative controls against `a7945ab9`** (each single-anchor, restored byte-for-byte, post-restore green):
  1. Swapping `!hasBarrier` and `s.holdNoLocks` in `checkIdentifiedReady` failed all three
     `TestHistoryFaults/no_locks_refusal` subcases (`durable history writer refused: store filesystem keeps no
     locks, want ErrDurableHistoryUnsupported`).
  2. Disabling `if s.holdNoLocks` failed all three `TestHistoryFaults/no_locks_refusal` subcases
     (`no-locks insert = <nil>, want ErrDurableHistoryNoLocks`).
  3. Disabling the `fullfsync` restore readback block in `restoreIdentifiedSafety` failed
     `darwin_fullfsync_readback_still_on` (`err = <nil>, want "durable history restore fullfsync=1, want 0"`).
  4. Skipping `PRAGMA synchronous = NORMAL` in `restoreIdentifiedSafety` failed `darwin_fullfsync_readback_still_on`
     (`err = durable history restore synchronous=2, want 1, want "durable history restore fullfsync=1, want 0"`).
  5. Removing `discardConn()` on `raiseIdentifiedSafety` error failed all three
     `TestHistoryFaults/readback_mismatch_refuses_with_nothing_written` subcases
     (`readback mismatch replacement conn kept original physical connection in pool`).
  6. Dropping `&_pragma=checkpoint_fullfsync(1)` from `storeURI` (`store.go`) failed
     `simulated_darwin_fullfsync_roundtrip`, all three `restore_fails_discards_connection` subcases, and all three
     `one_conn_pool_cleanup` subcases (`checkpoint_fullfsync=0 (err <nil>), want 1`).
