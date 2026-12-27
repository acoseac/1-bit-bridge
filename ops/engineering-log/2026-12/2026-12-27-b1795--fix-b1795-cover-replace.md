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
  answered 500, and the cover can still be deleted and a new one uploaded.
- **A request counts until its change holds the lock.** One that has ended by then changes nothing and is answered 500,
  which the log has at Debug. From there on its end stops nothing (`context.WithoutCancel`), so an upload whose file is
  written gets its row too. The copy does not ask, since the playlist it is for is saved by then.
- **An error from the row's write does not say that no row was written, so the row is read again**, and one that names
  the new hash is a success. The SQLite driver answers with the context's error for a statement it has committed, when
  the context ends while the statement runs (`stmt.go:130-135` of modernc.org/sqlite v1.64.0). No context ends there any
  more, which leaves the errors of the statement's own clean-up.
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
- Where the old bytes cannot be written back either, on a full disk for one, an Error line says that the cover on disk
  and its record may differ. A bridge killed between the two steps leaves them apart as before, and says nothing.
- A file that is there without a row and cannot be read refuses every upload, and a delete, which goes by the row,
  leaves it in place.
- A cover already lost stays lost, since its picture was overwritten. Uploading the picture again repairs it.

### Tests and controls

Three of the tests in `internal/admin/handlers_covers_test.go` need no hook, and ran on 6630f529 first:

- `TestACoverThatCannotBeRecordedLeavesTheOneBeforeIt` has a trigger refuse the row. Its three cases with a cover
  before were red, the file gone and the row still naming it. The case with none before held already.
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
can bring about.

Eight controls, each one fault in a copy of `playlist_covers_files.go` that `go test -overlay` compiled in its place,
ran the cover tests of the three packages, and were red where predicted and nowhere else:

- the request's own context at the row's write: `TestACoverWrittenAsItsRequestEndsIsRecorded`;
- the removal in place of the restore: the three cases with a cover before of
  `TestACoverThatCannotBeRecordedLeavesTheOneBeforeIt`, and the case over a cover of
  `TestACoverWriteThatFailsOnceItLandedIsPutBack`;
- the check of the old bytes skipped: both cases of `TestACoverThatCannotBeReadIsNotReplaced`;
- no lock: all six cases of `TestAChangeOfACoverWaitsForTheOneUnderWay`, and `TestAPrunedCoverWaitsForAnUploadUnderWay`;
- the context asked before the lock and not inside it: the upload and the delete whose request ends while they wait;
- the row not read again: `TestACoverRecordedByAWriteThatAnswersAnErrorIsKept`;
- the copy on the request's context: its case whose request ends;
- a first cover whose row failed left on disk: the case with none before of each of the two tests that have one.

### Checks

On Linux with go1.27.5, `internal/manifest`, `internal/admin` and `internal/api` ran whole under `-race`: 3,994 tests,
fuzz targets' seeds included, of which five skip. Three of those are helper processes that other tests start, one needs
two SACD images, and one a volume that folds case. Each package's test binary was built once, and each of its tests ran
once, over ten processes. `cmd/bridge` ran whole without `-race`: 1,965 tests, of which seven skip. `gofmt` on the
changed files, `go vet` on the four packages for linux/amd64, Windows and linux/386, and `make docs-check` are clean.
`make test` and `make build-all` were not run, and no test ran on Windows or macOS.
