## 2026-12-04 — Lows 23: five Lows from Lows 21, comments, records and a test's failure message

Branch `fix/lows23-records-and-tests`, from main d53f946c. Each item was read at that base before
it changed, and none needed a change of what any production code does. Commits: 5d4e8001 (the
comments and `TestEffectiveKeepZeroVsNegative`'s failure message), 6dac20d9 (the records'
corrections) and the commit that adds this entry. Lines against the base outside the records,
comments and one failure message alone: `internal/config/config.go` 5 added and 3 removed,
`internal/config/config_test.go` 2 and 2, `internal/admin/testdata/list_harness.mjs` 1 added.

### B1035's retention in the config's comments

1. `BackupConfig`'s `Keep` comment said a negative value "disables pruning", and its second
   paragraph that `keep: 0` does not, "use `keep: -1` for that"; the note on `backup.Keep` in the
   config's validation (`validate`, which `Validate` calls) said so too. `pruneHeld`
   (`internal/backup/backup.go` 1401-1415) runs the orphan sweep (`reap`) first whatever the keep
   and skips only the keep-policy at `keep <= 0`, as `backupListTimeout`'s comment
   (`internal/admin/handlers_jobs.go` 43-45) already said, and a verification that cannot take the
   backups folder's lock is followed by no prune (`Finish`, `internal/backup/finish.go` 921-925).
   Both comments now say that a negative value deletes no snapshot by count and that a prune that
   runs still sweeps orphaned folders, and the second paragraph that `keep: 0` does not stop
   deletion by count. `TestEffectiveKeepZeroVsNegative` called -1 the disable sentinel in its
   docblock and its failure message; both call it the keep-policy's now, the docblock adding that
   the orphan sweep still runs.

### The records

2. The B1035 entry and Lows 21's (its item 3) said `verifyCmd` loads the config "for its backups
   folder alone". A path that is no snapshot is refused before the config loads
   (`cmd/bridge/backup.go` 160-164); after recognising the snapshot, `verifyCmd` loads the config
   to check the data directory against the install's record (`refuseDataDirAway`, 172, which
   refuses it for any cause of that record's check, a data directory that is away among them) and
   to find its backups folder (175); it applies no retention. Both entries say so now.
3. The B1023 entry on the Delete through a redraw said its checks "went in first (4f68f4aa, and
   ebe72076 for three more)", and the same paragraph's last sentence that ebe72076 came after the
   fix. Read against the branch's commits: 4f68f4aa before the fix, df088d05 the fix, ebe72076
   after it, which added two checks (`TestAnAlbumsDeleteKeepsItsRequestThroughARedraw`'s count
   from 5 to 7) and strengthened a third (`TestEachAlbumsDeleteKeepsItsOwnRequest`'s check of the
   other album's answer, through a redraw too); no other commit in `f073f0c7..ebe72076` touched
   the bar's harness or its wrappers. The paragraph now gives that order, and keeps the 12 red
   checks in five scenarios with the run against `views.js` at f073f0c7, credited to no commit.
4. The second B1021 PR 3b entry said the check of the moves "passed the merge". The merge,
   2b79efa6, still held the console's rules at 100,319 bytes; eeb7aea6, the commit after it, moved
   the block (98,020 bytes), and its message says the check ran with the merge as its base. The
   entry now says the check passed with the merge as its base, and so does Lows 21's item 13, which
   made the same claim. The first B1021 PR 3b entry holds no such sentence.

### The list harness

5. `manyAlbums` (`internal/admin/testdata/list_harness.mjs`) is set to 45 by the boost cases of an
   artist's albums and of the favorites, and reset nowhere. Nothing carries it from one scenario
   to another: `harnessScenario` (`internal/admin/player_output_bar_test.go` 109) starts a process
   of the JavaScript runtime for each test, naming the scenario by the test's name, and the
   harness runs that one scenario and exits. A comment at its declaration says so; nothing else in
   the rig changed.

### Runs

Every direct `go` invocation on go1.27.3 with `GOPROXY=off`, the release tags, `GOTMPDIR` unset
and a scratch `TMPDIR` under `.tmp` (`make fmt` runs the Makefile's `go fmt ./...`, which takes
no tags: `Makefile` 132); the console's cases with `CI=1`, so that one whose JavaScript runtime
is missing fails rather than skips.

- On 6dac20d9: `go vet` of `./internal/config`, clean; `TestEffectiveKeepZeroVsNegative`, PASS;
  `TestBridgeBackupPrunesByTheConfigsRetention/retention_off` (eight snapshots kept, the orphan
  swept), PASS; `TestAnArtistsAlbumsFrameQueuedBeforeABoostAppendsNothing` and
  `TestTheFavoritesFrameQueuedBeforeABoostAppendsNothing` with `-count=3`, each PASS three times;
  in the shared build lock, `make fmt` (no file rewritten) and `make vet`, clean.
- On this entry as staged, before this line was written: `make docs-check`, clean, counting 107
  entries since the archive (106 at 6dac20d9); cmd/bridge's citation and docblock guards with
  `-count=1`, ok; a test name that does not exist, planted in the entry and staged, turned the
  citation guard red naming this file, and the entry's bytes were put back and staged again. The
  guards' runs on the commit that adds this entry are in the branch's report, a record holding no
  run made on its own commit.
