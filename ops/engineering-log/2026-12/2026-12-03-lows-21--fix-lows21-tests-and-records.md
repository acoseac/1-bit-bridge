## 2026-12-03 — Lows 21: fourteen Lows from B1035, B1036, B1023 and B1021 PR 3b, tests, comments and records only

Branch `fix/lows21-tests-and-records`, from main 1de8a147. Each item was read at that base
before it changed, and none needed a change of what any production code does. Commits: 855cee16
(the tests), 56fd03cc (the comments), 46ab5af7 and 3f1ff2ab (the records' corrections, the
second taking a script's name off a line the first gave B1035's entry) and the commit that adds
this entry.

Lines against the base: the tests 75 added and 10 removed, the harnesses' fixture included; the
non-test files other than the records, comments alone, 19 changed (`internal/config/config.go`
5 added and 5 removed, `internal/admin/handlers_jobs.go` 5 and 4).

### B1035, the backup's retention

1. `BackupConfig`'s comment (`internal/config/config.go`) named `bridge backup`'s --keep as what
   overrides `keep` and not the console's create request, whose own `keep` does for its snapshot
   (`apiBackupsCreate`, `internal/admin/handlers_backups.go` 255-258); it names both now, and the
   `Keep` field's comment says each snapshot's prune keeps the newest N and what recovery needs
   (`keptByRecovery`, `internal/backup/backup.go` 1405-1439), where it read as a plain maximum.
2. `backupListTimeout`'s comment (`internal/admin/handlers_jobs.go`) said that with
   `backup.keep <= 0` the create path skips the prune, and `getBackupCard`'s that the prune then
   keeps every snapshot. `EffectiveKeep` reads 0 as the default, 7 (`DefaultBackupKeep`), and
   passes a negative value through; the prune runs whatever the retention, its orphan sweep first
   (`pruneHeld`, `internal/backup/backup.go` 1330-1337). Both now say that a negative
   `backup.keep` is the one the prune deletes no snapshot under, and the first that the orphan
   sweep still runs.
3. The B1035 entry: its runs before the fix lost every snapshot but the newest seven and what
   recovery needs (an older FAILED one among them), and its test's eight runs left seven on a
   fixture that held nothing else recovery needs; `--verify` goes to `verifyCmd`, which, after
   recognising the snapshot, loads the config to check the data directory against the install's
   record (`refuseDataDirAway`) and to find its backups folder, and applies no retention; its runs
   name the format and vet checks by what they check; and its rules file's 99.5% stays for 22ce2c11
   (99,490 bytes there) beside 99.7% as merged (99,713 bytes at 9cbcca31, main's commit of B1035),
   each read from the file at that commit.
4. `TestBridgeBackupsKeepOverridesTheConfig` takes `--keep -1` over a `backup.keep` of 3, which
   keeps all eight runs' snapshots, as the flag's help and the usage line say of 0 or less. The
   code agrees: the flag's value is the retention (`retain = *keep`), and the prune's keep-policy
   is off at 0 or less.

### B1036, an album's editions in its Delete

5. `TestAnAlbumOfOneEditionDrawsAsItDid`'s accepted second Delete checks its words ("taken, it
   asks the same words again") and its request ("taken, it sends the album's files once, in its
   order") apart, and its wrapper asks for 24 checks where it asked for 23.
6. The B1036 entry's run record keeps the whole package's result (ok, 386 s) and names no runtime.

### B1023, the album's Delete

7. The entry on the Delete through a redraw said its checks went in first, ebe72076 among them:
   it says now that ebe72076 came after the fix (df088d05), adding two of the checks and
   strengthening a third.
8. `TestEachAlbumsDeleteKeepsItsOwnRequest`'s listener for an unhandled rejection is taken off
   in a `finally` (`process.off`): the scenario registers it, runs its body
   (`eachAlbumsOwnRequest`, as it was but for the list of rejections it is handed) and takes it
   off however the body ends.
9. The four B1023 entries' browser runs, their headings and first sentences, name no engine: a
   headless browser on the iPhone's engine (27.2). The runtime's half did not apply: no B1023
   entry names one at the base, its name having left their run records before B1023 merged
   (4bb2f948), and the one word there that reads as it names a page's element. No file was
   renamed, and no text names the earlier entry by its file's name.
10. The same entry maps its controls: the thirteenth control its change was asked for, the SACD
    case opening on its image, is the eleventh of its twelve (Delete made from the edition shown's
    rows), not the trash test's.
11. `TestTwoTrashesOfOneListMoveEachFileOnce`'s docblock says the second case's stamps are equal,
    as its clock gives both requests one instant, where it said one nanosecond.

### B1021 PR 3b, the console's rail

12. An artist's albums and the favorites each have a boost case beside
    `TestAFrameQueuedBeforeABoostAppendsNothing`, the list's:
    `TestAnArtistsAlbumsFrameQueuedBeforeABoostAppendsNothing` and
    `TestTheFavoritesFrameQueuedBeforeABoostAppendsNothing`, 3 checks each. The list harness's
    fixture (`manyAlbums`) has an artist's detail answer that many of its own albums (three
    otherwise) and the favorites that many albums (a 404 otherwise). Each case sets 45 over a
    library of 20 artists, 70 albums each, opens its page from the artists' list, finds the first
    40 albums in and a frame holding the rest, takes that frame, lets an operator page replace
    the page through app.js's own boost router, then runs the frame: the grid its page left keeps
    40. The History entry is as it was: each of `chunkAppend`'s three callers has a boost case.
13. The second B1021 PR 3b entry says what its rules move did without the two scripts' names:
    the merged file's 100,319 bytes, one entry moved verbatim to History (98,020 bytes left), and
    the check of the moves, with the merge as its base, passing (one block moved).
14. The first B1021 PR 3b entry takes the iOS app's index rules from "an earlier reading of
    them".

### Item 12's controls

Each predicted in a file before it ran, over the committed tests (46ab5af7), its change of
`views.js` made exactly once in the working tree and the file's bytes put back after its run,
the tree clean after each:

- `renderArtist`'s `chunkAppend(…, ownedGen(ctx, gen))` given `gen` alone:
  `TestAnArtistsAlbumsFrameQueuedBeforeABoostAppendsNothing` red on its last check alone, its
  grid at 45 (the held frame appended the other five once let go); the favorites case and the
  list's green.
- `renderFavorites`'s the same: `TestTheFavoritesFrameQueuedBeforeABoostAppendsNothing` red on its
  last check alone, at 45; the other two green.

### Runs

Every Go command on go1.27.3 with `GOPROXY=off`, the release tags and a scratch directory under
`.tmp`; the console's cases with `CI=1`, so that one whose JavaScript runtime is missing fails
rather than skips.

- Before the commits, each changed test once: ok.
- On 46ab5af7, in one session of the shared build lock: formatting (no file rewritten) and the
  static checks, clean; the changed tests and their wrappers under the race detector three times,
  by an anchored selection in `cmd/bridge`, `internal/admin` and `internal/trash`
  (`TestBridgeBackupsKeepOverridesTheConfig`, `TestAnAlbumOfOneEditionDrawsAsItDid`,
  `TestEachAlbumsDeleteKeepsItsOwnRequest`, the three boost cases and
  `TestTwoTrashesOfOneListMoveEachFileOnce`): ok, in 83 s.
- On 46ab5af7, outside it: cmd/bridge's citation and docblock guards, ok; and the whole
  `internal/admin` package once without the race detector, every harness scenario's wrapper
  among its tests: ok, in 397 s.
- On the commit that adds this entry: the docs' check, and cmd/bridge's citation and docblock
  guards with `-count=1`, the citation guard reading this entry once it is tracked.
