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
