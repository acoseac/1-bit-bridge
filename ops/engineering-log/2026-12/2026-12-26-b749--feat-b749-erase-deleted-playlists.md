## 2026-12-26 — B749: what a deleted playlist held is erased after 30 days

A playlist deleted in the app kept its name and its track list on the bridge for good: `DELETE` sets a flag, and
nothing removed the rest. The owner decided on 2026-12-26 that the content stays 30 days, for the console's
*Recently deleted*, and is then erased, while the bridge keeps what the sync needs, so that the delete still
reaches a device that comes back later.

- **The ladder's step v65** adds `purged_at` and `body_digest` to `playlists`.
- **The erase** is `Store.EraseDeletedPlaylists` (`internal/manifest/retention.go`), the fourth step of serve's
  daily retention pass, always on and with no setting. The name, the items, `device_token` and `deleted_by` go.
  The id, the flag, `updated_at`, `last_modified_at` and a digest of the body stay.
- **A PUT** to an erased playlist is judged as it was before, the digest telling whether the body is the same. An
  unchanged copy on another device brings nothing back; an edit still does.
- **The console** lists the deleted playlists that still have content and says that they stay 30 days. A Restore
  pressed on a list drawn before the pass is answered 410 `erased`, in words the page shows once it is redrawn.
  Until now the page swallowed every restore that was refused.
- **A client sees one difference, in a `409`**: `deletedIds`, the list and its `ETag` are the same bytes before and
  after, and no event is published. The `server` of a `base_mismatch`, the refusal that carries a deleted playlist's
  copy, has an empty name and no items once it is erased. `PROTOCOL.md` changes in words only.

**On an upgrade the first pass**, five minutes after the start, **erases every playlist deleted 30 days before or
earlier**, with no further wait: those were deleted that long ago. Going back to a version from before v65 is not
supported after that.

The rule is in `.claude/rules/wire.md`, after the playlist tombstone's. Its long form, with the reasons, is in
`ops/History-rules-wire.md`.

### Settled on the way

- **Only the PUT, the restore and the console's list needed a change.** The other readers take live rows alone,
  or ids, or, for the mass-delete count, rows deleted within the last 60 seconds, and a backup copies the tables
  whole. A `409` `stale` for a deleted playlist carries no `server`, erased or not, as before.
- **A version from before v65 opens this database.** It can revive an erased playlist and leaves both new columns
  set, so after a later delete and a new upgrade `purged_at` stands beside content. A row therefore counts as
  erased only while it has no name and no items either, in every statement that asks.
- **The clock is trusted**, as the two window reaps beside it trust it: one that jumps forward erases early.
  Neither has a guard against that, and this has none.
- **A connection that does not take its `secure_delete` setting back is discarded, and the erase stands**: it has
  committed by then. One line at Warn says so.
- **What the database file keeps**, measured on 40 playlists of 300 tracks, half of them erased, with the store
  closed: none of the 20 names, and 69 of their 6,000 paths, or 125 where each playlist had been saved twice (3,953
  and 4,305 with `secure_delete` left off). The paths are copies that a PUT leaves as it fills and replaces pages. A
  playlist that was renamed, or restored, before its last delete can leave a copy of a name the same way, a former
  one included; that was not measured. A `VACUUM`, which the console's Compact runs, rewrites the file without them.
  A snapshot taken before the erase holds the content, and the first pass after a restore of it erases that again.
  So every text says "erased from the database" and no more.

### Tests and controls

Each step's test was written before its code. Red before it: the pass left a playlist deleted 31 days ago whole;
an unchanged copy revived an erased playlist, in the store and over HTTP; the console listed an erased one,
restored it with no name and no tracks, and said nothing of a refused restore, the last under node. The erase
itself, the digest and the ladder step had nothing to be red against, so controls hold them.

Each control was one line of the committed code broken in a copy, handed to `go test` with `-overlay`. Each was
red in the test named, and all of these tests are green with nothing broken:

- the cutoff, `deleted = 1` or "not erased yet" out of the UPDATE that writes, or its one-row check loosened:
  `TestTheEraseOfOnePlaylistRefusesOneThatIsNotDue`. `TestADeletedPlaylistIsErasedAtTheWindowAndNotBefore` stays
  green with either of the first two out, since the pass's candidate query hides them, which is why the write is
  tested by itself;
- the store's cap on a caller's cutoff: `TestADeletedPlaylistIsErasedAtTheWindowAndNotBefore`;
- the PUT's digest never matching, or always: `TestAPutJudgesAnErasedPlaylistAsTheDeletedOneItWas` and
  `TestAnErasedPlaylistOnTheWire`; a revive that leaves `purged_at` set: the first of the two;
- `purged_at` alone taken for an erased row by the PUT, and a restore that leaves both columns set:
  `TestAPlaylistAnOlderVersionBroughtBackIsNotAnErasedOne`;
- the erased term out of `RestorePlaylist`: that test and `TestAnErasedPlaylistIsNeitherListedNorRestored`;
- `secure_delete` left off: `TestTheEraseZeroesTheTracksItDeletes`;
- the pass's cutoff in calendar days: `TestSweepSaysWhatCameOfTheErase`, whose 30 days hold a clock change.

### Checks

On Linux with Go 1.27.5: `go vet ./...`, and the five changed packages' vet for Windows, macOS and 32-bit
Linux; `internal/manifest`, `internal/api`, `internal/admin`, `internal/backup` and `cmd/bridge` whole, 6,258
tests with none failed and 16 skipped, each as another test's helper or for what this host lacks (root, a volume
that folds case, `sox`, an SACD image); and the tests of playlists, the ladder and the retention pass under
`-race`, 442 of them.

The console was driven in headless Chromium over a real store, with the erase run behind a page already drawn.
The sentence that names the playlist stays inside the page at nine widths from 320 to 1,280 pixels, with a name
of 132 letters and no place to break it; without the note's `overflow-wrap` the same page is 1,042 pixels wide
at 375.

Not run: `make test` and `make build-all` over the whole repository, and any test on macOS or Windows.

### Round 2, after the reviews

- **The delete wipes what it leaves behind.** `TombstonePlaylist` now runs with `secure_delete` as well: its UPDATE
  makes the row longer, so SQLite moves it, and the name left in the page's free space outlasted the erase. Round 1's
  file held all 20 names of the measurement above. `TestNoNameOutlivesTheErase` reads the closed file.
- **Two Restores at once each say why.** The page keeps the words of both until it is drawn; the second's had
  replaced the first's (`TestTwoRestoresAtOnceBothSayWhy`).
- **No second warning for a connection already discarded**, after a commit and a rollback that both failed; the leg
  of `TestTheEraseGivesItsConnectionBackAsItWas` that has them asks that this one warning is not in the log.
- **The crash tests' check of step v65 fails on half a step**, where it took one new column of the two for none.

With each of the first three changes taken out, its test was red. `internal/manifest`, `internal/api` and
`internal/admin` ran whole on macOS (Go 1.27.5), before the last two tests were written; the pull request's own
checks ran the whole repository afterwards.
