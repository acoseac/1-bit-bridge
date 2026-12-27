## 2026-12-27 — B1795: a cover upload that fails keeps the cover that was there

A playlist's or a smart mix's own cover is a file at one path, made from its scope and key, and a row that holds the
hash of its bytes. An upload wrote the file, then the row, and nothing held the two together.

### On 6630f529, which this builds on

- **A row that could not be recorded cost the cover that was there.** `uploadCover` wrote the new JPEG over the old one
  and then recorded its hash on the request's context. When that failed, because the page was closed or reloaded or the
  database refused, it removed the file. The old picture was gone, its row still named it, and the bridge went on
  advertising a cover it answered 404 for.
- **Two changes of one cover could interleave**: the file of one upload beside the hash of the other, or a row with no
  file where a delete, or the prune of a deleted playlist, ran between an upload's two steps.
- **A smart mix saved as a playlist copied its cover in the same two steps**, and removed the file when the row failed.
  A new playlist has no cover to lose, so only a test can show it there.

### Settled

- **A cover's file and its row change in one place, under one lock**: `PutPlaylistCover`, `CopyPlaylistCover` and
  `RemovePlaylistCover` in `internal/manifest/playlist_covers_files.go` hold `coverMu` across both. It is taken before
  `s.mu` and never inside it, and it covers neither the reading of a request nor the scaling of a picture. The console
  and the API hold the same `Store`, so they share it.
- **The old bytes are read before anything is written, and put back when anything fails.** They are read through
  `fsutil.OpenAsFile`, up to 16 MiB. A cover that is there and cannot be read is never written over: the upload is
  answered 500. While that cover has its row, it can still be deleted and a new one uploaded.
- **A request counts until its change holds the lock.** One that has ended by then changes nothing and is answered 500,
  which the log has at Debug. From there on its end stops nothing (`context.WithoutCancel`), so an upload whose file is
  written gets its row too. The copy does not ask, since the playlist it is for is saved by then.
- **What follows a playlist's delete does not end with its request.** The clean-up waits for a change of the cover under
  way, and by then the playlist is deleted. On the request's own context the picture and its row stayed when the client
  left meanwhile: a second DELETE is a 404, and a restore showed the cover again, which `PROTOCOL.md` says it does not.
  The warning about many deletes, counted after the clean-up, was lost with it. `deletePlaylist` hands both a context
  that carries the request's values and not its end.
- **An error from a statement on the row does not say that no row was written, so `SetPlaylistCover` reads the row
  again**, in the same hold of `s.mu`, and one that names the new hash is a success. The SQLite driver answers with the
  context's error for a statement it has committed, when the context ends while the statement runs (`stmt.go:130-135` of
  modernc.org/sqlite v1.64.0). No context ends there any more, which leaves the errors of the statement's own clean-up.
- **A cover recorded that way is announced like any other**, `playlists.changed` for another cover of a live playlist.
  Where it was the look at the hash before that failed, nothing is announced, since what changed is not known. Asked one
  step up, in `replaceCover`, the same question kept the cover and told no client of it.
- **Nor does an error from `atomicwrite.WriteBytes` say that the old file is still there.** It returns none once the
  rename has reported success. But a rename that landed and reported a failure is an error where reading the file back
  fails too. So the restore compares what is there with the old bytes, and writes only where they differ.
- **A test holds the one place, so no rule was added.** `TestACoversRowChangesOnlyBesideItsFile` fails when production
  code calls `SetPlaylistCover` or `DeletePlaylistCover` from any other file, and its comment says what to call. The
  order of the steps inside the three methods is held by the tests below.

### What this does not promise

- A read in the middle of a change can get the new picture shortly before a row that fails puts the old one back. A
  change waits there while another writer holds the store, so during a compaction the new picture can stand under the
  old hash for as long as that takes.
- A playlist that is deleted, restored and given a cover, all within one delete request, can still lose that cover, its
  file and its row together.
- `TombstonePlaylist` runs on the request's context, so its statement can answer an error for a delete it has stored.
  Such a delete still never reaches the clean-up. It is answered as a failure and a second one as a 404, so the cover
  keeps its file and its row, and a restore shows it.
- Where the old bytes cannot be written back either, on a full disk for one, an Error line says that the cover on disk
  and its record may differ. A bridge killed between the two steps leaves them apart as before, and says nothing.
- A file that is there without a row and cannot be read refuses every upload until somebody removes it by hand: a
  delete goes by the row and leaves it in place.
- A cover already lost stays lost, since its picture was overwritten. Uploading the picture again repairs it.

### Tests and controls

Three of the tests in `internal/admin/handlers_covers_test.go` ran on 6630f529 first, in a form that needed no hook:

- `TestACoverThatCannotBeRecordedLeavesTheOneBeforeIt` has a trigger refuse the row. Its three cases with a cover
  before were red, the file gone and the row still naming it. The case with none before held already. Since then it also
  counts the files written, so a copy that was never tried is no pass.
- `TestACoverIsLeftAloneOnceItsRequestIsOver` ends a request before its change begins. The upload was red in the same
  way, and the delete held already.
- `TestACoverThatCannotBeReadIsNotReplaced` has a cover its user may not read, and one of over 16 MiB. Both were
  replaced, with 200.

The others need the store's new methods, and most of them one of its two hooks, nil in production: one holds a change
between its file and its row, the other says that a change found the lock held.
`TestAChangeOfACoverWaitsForTheOneUnderWay` holds an upload there and starts, each in a case of its own, another upload,
a delete and a copy, some with a request that ends while they wait, and `TestAPrunedCoverWaitsForAnUploadUnderWay`
deletes the playlist. `TestACoverWrittenAsItsRequestEndsIsRecorded` ends the request there. Beside the new file,
`TestACoverWriteThatFailsOnceItLandedIsPutBack`, `TestACoverRecordedByAWriteThatAnswersAnErrorIsKept`,
`TestACopyWithNoPictureToCopyLeavesTheTargetsCover` and `TestACoversFileThatCannotBeChangedIsSaid` hold what no request
can bring about. A refusal is compared by its own words, not by its status alone, and a row is said to be gone only by a
look that answered no error.

What follows a delete, and the announcement, came last, and their tests ran on the rest without them first. Red were the
delete whose request is over by then (`TestAPrunedCoverWaitsForAnUploadUnderWay`: the picture, its row and the restored
playlist's `imageHash` all there), `TestAMassPlaylistDeleteWarnsThoughItsClientHasGone` (no warning), another cover of a
live playlist (`TestACoverRecordedByAWriteThatFailedIsAnnounced`: announced to nobody), and
`TestACoverRecordedByAWriteThatAnswersAnErrorIsKept`, which asks `SetPlaylistCover` itself since. The covers that
announce nothing held already, and so did the two tests where a look at the row fails,
`TestACoverWhoseRowCannotBeReadAgainIsNotRecorded` and `TestACoverItsRowAlreadyNamesOutlivesAFailedLook`.

Eighteen controls, each one fault in a copy of one file that `go test -overlay` compiled in its place, ran the tests of
covers and of that warning in the three packages, and were red where predicted and nowhere else:

- the request's own context at the row's write: `TestACoverWrittenAsItsRequestEndsIsRecorded`;
- the removal in place of the restore: the three cases with a cover before of
  `TestACoverThatCannotBeRecordedLeavesTheOneBeforeIt`, the case over a cover of
  `TestACoverWriteThatFailsOnceItLandedIsPutBack`, the cover not recorded of
  `TestACoverRecordedByAWriteThatFailedIsAnnounced`, and `TestACoverWhoseRowCannotBeReadAgainIsNotRecorded`;
- the check of the old bytes skipped: both cases of `TestACoverThatCannotBeReadIsNotReplaced`;
- no lock: all six cases of `TestAChangeOfACoverWaitsForTheOneUnderWay`, both of
  `TestAPrunedCoverWaitsForAnUploadUnderWay`, and `TestAMassPlaylistDeleteWarnsThoughItsClientHasGone`;
- the context asked before the lock and not inside it: the upload and the delete whose request ends while they wait;
- the row not read again: `TestACoverRecordedByAWriteThatAnswersAnErrorIsKept`, the four covers recorded in
  `TestACoverRecordedByAWriteThatFailedIsAnnounced`, and `TestACoverItsRowAlreadyNamesOutlivesAFailedLook`, the last
  alone where only the failed look at the hash before does without;
- the second look's own error left out: `TestACoverWhoseRowCannotBeReadAgainIsNotRecorded`;
- in `TestACoverRecordedByAWriteThatFailedIsAnnounced`, nothing announced after an error: another cover of a live
  playlist; every error announced: its four other cases, and `TestACoverItsRowAlreadyNamesOutlivesAFailedLook`; the
  playlist not asked to be live: the one deleted by then;
- the copy on the request's context: its case whose request ends;
- a return before the copy's write: both cases with a copy of `TestAChangeOfACoverWaitsForTheOneUnderWay`, the one of
  `TestACoverThatCannotBeRecordedLeavesTheOneBeforeIt`, and `TestSmartMixSaveAsPlaylistCopiesCover`;
- a first cover whose row failed left on disk: the case with none before of each of the two tests that have one;
- the request's context in the clean-up after a delete: the case whose request is over by then; in the warning's count,
  and a context without the request's values: `TestAMassPlaylistDeleteWarnsThoughItsClientHasGone` for each;
- an error in the look `TestAPrunedCoverWaitsForAnUploadUnderWay` itself takes for the row that is gone: both its cases.

### Checks

On Linux with go1.27.5, `internal/manifest`, `internal/admin` and `internal/api` ran whole under `-race`: 3,998 tests,
fuzz targets' seeds included, of which five skip. Three of those are helper processes that other tests start, one needs
two SACD images, and one a volume that folds case. Each package's test binary was built once, and each of its tests ran
once, over up to 14 processes. `cmd/bridge` ran whole without `-race`: 1,965 tests, of which seven skip. `gofmt` on the
changed files, `go vet` on the four packages for linux/amd64, Windows and linux/386, and `make docs-check` are clean.
`make test` and `make build-all` were not run, and no test ran on Windows or macOS.
