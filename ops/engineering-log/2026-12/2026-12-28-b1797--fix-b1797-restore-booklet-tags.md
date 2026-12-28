## 2026-12-28 — B1797: an album keeps its PDF booklet when its rows are written anew

Rename an album's folder, and the app no longer offers the album's PDF booklet, though the bridge still has it on disk.
Adding a second library folder did that to the whole library at once. The rule is in `ops/History-rules-enrichment.md`,
under "A booklet's tag is a copy on the track's own row".

### On 2fda7e57, which this builds on

- **The tag is a copy.** `tracks.booklet_tag` repeats the release's `booklets.etag`, and the app reads a track that has
  a release id and no tag as "this album has no booklet". A row the scanner writes anew has none: each song of a
  renamed or moved album folder, each song of the library when a second library folder is added or one of two is taken
  away, and a song added to an album, which the next delta carries alone.
- **Nothing wrote it again.** The availability check was the one writer of a tag, and its queue leaves out every
  release already known to have a booklet. So no rescan, no restart and no later check brought it back.

### Settled

- **A step of its own in the harvest worker** (`repairBookletTags`), after the check and before the downloads, whether
  or not a check was due. It reads the releases whose known booklet some track does not advertise and hands each to the
  check's own writer. The scanner, the inserts and the check's queue stay as they are.
- **Its pace.** It does nothing while any scan is running, reads again only once the library's watermark has moved
  since the last repair that ended well, and at most every five minutes, since an enrichment under way moves the
  watermark all the time. Both marks are in memory: a start repairs once, which mends old damage too.
- **It asks `ScanInFlight`, not `IsScanning`**, which leaves out a scan of one folder.
- **A repair that failed, or that a scan cut short, marks its time and not the watermark.** So it is tried again five
  minutes later though nothing in the library has changed.
- **The `+` before `b.release_mbid`.** Without it SQLite's plan is `SCAN b`, `SCAN t`: every track and its tags for
  every booklet. With it, it is `SCAN b`, `SEARCH t USING INDEX idx_tracks_release_mbid`.
- **No lock across the read and the stamps.** Everything that calls either writer is a leg of the one worker, which
  runs its legs one after another on one goroutine.
- **One limit accepted.** A download that meets a 404 withdraws the booklet in two writes. Where the first is refused
  and the second is not, the release still counts as available, and this step shows its tag again until the next
  download pass meets the 404 again.

### Tests

Fifteen new ones. Three were red on 2fda7e57's code, in a commit of their own:
`TestASongAddedToAKnownAlbumGetsItsBooklet`, the whole way from a check to the delta a phone is given;
`TestAStartGivesOldRowsTheirBookletBack`; and `TestAFailedBookletRepairIsTriedAgain`. The other twelve came with the
fix, since their files ask for the new read or the new field, which that code does not have. With the step taken out of
the tick, all eight in `internal/atlasharvest` are red.

Over the real store and its scanner: `TestBookletTagsToRepairFindsEachReleaseOnce`,
`TestBookletTagsToRepairSearchesTheTracks` (the plan), `TestARenamedAlbumGetsItsBookletBack`,
`TestAChangeOfLibraryFoldersGetsTheBookletBack` and `TestASongAddedToAnAlbumGetsItsBooklet`. In the harvest worker also
`TestABookletRepairKeepsItsPace`, `TestABookletRepairWaitsForAScan`, `TestAScanEndsABookletRepair`,
`TestALibraryWithNoWatermarkIsNotRepaired` and `TestAWithdrawnBookletWhoseRecordWasRefused`. In `cmd/bridge`,
`TestTheBookletTagRepairReachesTheStoreAndItsScanner` and `TestServeGivesAKnownBookletBackToItsSong`, the real serve
over a library with an old row.

Two older test files changed, in `internal/atlasharvest`. `booklets_test.go`: its stand-in for the store has the two
methods the worker now needs. `cancel_test.go`: `TestABookletStepStoppedByShutdownReportsNothing` and
`TestABookletStepThatFailsIsStillReported` have three more rows each, the step's two reads and its stamp.

### Controls

Each is one change to the committed code, and each turned the case named for it red. What the change was, and the case:

- the artwork id for the release id, or beside it; only missing tags, not wrong ones:
  `TestBookletTagsToRepairFindsEachReleaseOnce`;
- the `+` left out: `TestBookletTagsToRepairSearchesTheTracks`;
- the step only when the check is due, or with no look at the watermark: `TestASongAddedToAKnownAlbumGetsItsBooklet`;
- `IsScanning` for the guard: `TestTheBookletTagRepairReachesTheStoreAndItsScanner` where serve gives it, and
  `TestABookletRepairWaitsForAScan`, its case of one folder, where the step asks it;
- the watermark marked after a failure, or the time marked only when all ends well:
  `TestAFailedBookletRepairIsTriedAgain`;
- no pause of five minutes: `TestABookletRepairKeepsItsPace`;
- the time marked before the scan is asked about: `TestABookletRepairWaitsForAScan`;
- no question before each stamp, or the watermark marked after a repair cut short: `TestAScanEndsABookletRepair`;
- shutdown's own failure reported: `TestABookletStepStoppedByShutdownReportsNothing`, its three new rows;
- the adapter without its read or its watermark: `TestTheBookletTagRepairReachesTheStoreAndItsScanner`;
- the step never called, or given nothing to read: `TestServeGivesAKnownBookletBackToItsSong`;
- a missing watermark not asked about: `TestALibraryWithNoWatermarkIsNotRepaired`, its second half, added after review.

### Checks

On go1.27.5, linux/amd64, with the release tags. With `-race`: every test of `internal/atlasharvest` (100), the 75 of
`internal/manifest` whose names hold Booklet, FirstIndexed, Rename, Watermark or Delta, the eight of `cmd/bridge` whose
names hold Booklet, Harvest or Atlas, and the fifteen new ones twenty times over: no failure and no race. Without it,
the tests of every package: one failed, `TestShortClips` of `internal/analyze` in its case `itunes-cut60`, as it does
on the same machine with 2fda7e57's code. `go vet ./...`, `go vet` of `internal` and `cmd` for Windows, gofmt,
`make build-all` and `make docs-check` are clean. The whole suite was not run with `-race`.

### Not verified

The app's screen: that it offers the booklet again follows from what the phone is sent, and was not seen on one. The
time the read takes on a small computer with a large library: only its plan is pinned. No test ran on Windows or macOS.
