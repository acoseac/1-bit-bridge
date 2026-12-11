## 2026-12-09 — B1168: the restore docs say what a restore replaces and leaves

### What `docs/backup.md` now holds (paths below `internal/backup/` unless named)

Seven paragraphs after the one on stopping a restore, each checked against the code at base:

- What a restore replaces: each file the manifest lists and the snapshot holds
  (`backup.go:675-691`, `:882-891`; the database, `restore_store.go:57-66`), at targets from
  the configuration read as `bridge restore` starts (`cmd/bridge/backup.go:480`,
  `:1147-1163`), the TLS pair's paths among them; the account signed out
  (`backup.go:694-703`, `:922-931`); the DSD state without the old box's observations
  (`internal/player/dsdstate/restore.go:36-74`); the seal's completion, the floor's marker
  and the queue (`backup.go:842-845`, `player_reservation.go:233-236`, `:270-290`).
- The order and a failure partway: the install marker (`backup.go:641-646`, `:830-834`,
  `restore_store.go:123-133`, `internal/updater/disarm.go:449-460`), the player's steps
  (`backup.go:842-881`), the manifest's order (`:882-984`; the database first, `:338-366`),
  the two refusals that name what was restored (`:1122-1130`, `:1187-1206`).
- The database step (`backup.go`); no copy kept anywhere in `:588-986`; the stages
  (`:772-777`, `:1866-1867`, `:1938-1941`, `internal/config/lock.go:546`, the player's and
  the install marker's writers, `restore_source.go:363-383`) and the prefix's other users
  (`backup.go:2026`, `verify_record.go:541`); the side-file warning (`backup.go:995-1001`).

### Phones after a restore

`GET /v1/manifest?since=` (`internal/api/api.go:2712-2770`, `PROTOCOL.md:266-277`) sends
the tracks whose `indexed_at` passed the cursor, and a delta's deletions are complete only
from the coverage marker in `scan_state` on (`DeltaSinceCovered`, `deltaDeletionFields`,
`internal/manifest`). The last open
of the restored database runs the migrations (`internal/manifest/sync_epoch.go:110-122`), two
of which set or restart the marker (v41's step, `internal/manifest/store.go:2137-2149`; v61's,
`:2728-2737`, `restartCoverageOverGatedPaths`), so a snapshot from an older version can send
a phone to a full sync; the wipe, mass-delete and retention-prune paths write it too. No file
under `docs/` names the app's full sync, so the docs say "a full library sync".

### Gates and scope

This PR changes the docs only. Rounds 1 and 2 ran `make docs-check` and cmd/bridge's citation guard
with this entry staged, later rounds `make docs-check` (Python only); the PR body gives the runs.

### Round 2

Six statements in `docs/backup.md` narrowed to what the code at 6f8cf4b2 backs (paths below
`internal/backup/` unless named): which checks precede the first write and the writes' order
(`backup.go:830-984`, `player_reservation.go:174-219`,
`TestRestoreAdoptionDrawThenFailureKeepsTheAdoptedFloor`),
the floor (`player_reservation.go:159-167`, `:233-236`), `player-dsd.json` (`backup.go:726`,
`internal/player/dsdstate/restore.go:36-40`), when to copy (`cmd/bridge/main.go:7610-7615`,
`cmd/bridge/admin.go:99-132`), a failure in the database step (`backup.go`), a stopped
read's stage (`restore_source.go:377-386`). This round changes the docs only.

### Rounds 3 to 7

Round 3's commit sits on 4eb6efde, round 2's head, and each later round's on the one before. The paragraph on the
database step now says only that the step replaces the database with the snapshot's, and on a failure gives the
effect and what to do: keep the bridge stopped, fix the cause and run the same restore again (the counters' paragraph
covers a refusal for counter room). Round 6 also reworded one item of the Round 2 section and the gate line under
Gates and scope, and round 7 dropped the database step's line range from the Round 1 section. Round 2 dropped a
clause from the TLS sentence and narrowed two passages of this entry. On round 7's tree, on macOS, `make docs-check`
(Python only) and `git diff --check 4eb6efde` passed. No Go file changed.
