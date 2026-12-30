## 2026-12-30 — B1997, part 2: the album list and the album covers are ready before anybody looks

In a large library on a small computer the web player's albums came slowly. Two things were made only when somebody
looked, and are made ahead now: the catalog behind every page of the player, and the 500 px copy of each album's cover.
The rules are in `.claude/rules/admin-console.md`: the entry "The catalog is computed, not stored" and the one after it.

### On 737abd43, which this builds on

Measured on a Raspberry Pi 400 with a made-up library of 22,000 songs and 1,900 albums:

- **The album list took 5 ms, but 4.7 s for the first reader after a start and after every full scan.** The end of a
  full scan moved the catalog's epoch, and the next reader waited while the whole library was folded again, also where
  the scan had found nothing. A bridge scans at its start and every six hours.
- **A cover nobody had asked for took 272 ms.** A scan stores one large image for a cover, and its 500 px copy was made
  at the first look, one at a time: 4.6 s for the 24 covers of a first screen. Asked again they took 1 ms.

### Settled

- **A catalog is kept where the store says that nothing changed.** Each carries the store's `LibraryWatermark` as read
  before its build. Where only the epoch moved, a reader reads the mark again. Two equal marks mean that no write that
  moves it landed in between, so the catalog is stored again under the new epoch and given out, whatever its age.
- **A catalog of a later epoch than the reader's stands as it is.** Stored again under the reader's it would go back,
  and the next warm would build a library that has not changed.
- **The first mark is read before the build.** A song written while the fold runs may not be in it. A mark read after
  the fold would hold that song's stamp, and the next idle scan would keep a catalog without the song.
- **The marks are compared for equality, never for "not later".** A tombstone that is cleared or pruned can lower the
  mark. At worst that costs one build nobody needed.
- **A catalog that is kept says when it was built, not when it was kept.** The refresh behind a reader, once a catalog
  is five minutes old, is what finds the one write that moves no mark (the table below). A keep that moved the time
  would put that refresh off from scan to scan.
- **After a full scan that changed something the next catalog is built at once.** `LibraryScanned` moves the epoch and
  leaves one request, and `KeepCatalogWarm` answers it through the single flight that every reader joins. A scan that
  ends during a build still moves the epoch then and there: that build is not kept, and another follows, three at most.
- **An upload, a delete and the file watcher ask for no build.** They come in bursts, an upload once for each folder,
  and every build folds the whole library. Waiting for the next reader stays their debounce.
- **The covers have a worker of their own, `RunCoversAhead`,** asked after each warm. It goes over the albums in the
  order the Albums page shows first. For each it takes the steps a request takes: the key by `artworkKey`, which
  `apiLibraryArtwork` shares now, and the copy by `resolveArtworkTier` at the 500 px the page asks for. So the file, its
  name and the single flight are a request's own. A key is taken once a pass, and one that fails waits for the next.
- **Whoever wrote a copy says so**, in `manifest.EnsureThumb`'s answer. `resolveArtworkTier` is also content with an
  original that is small enough and with a copy that was there, and a caller that joined another's flight wrote nothing.
- **A picture replaced while its copy is made is copied again.** Once the copy is written, `EnsureThumb` looks at the
  picture a second time. If its time or size is another, or it is gone, the copy is removed, the stored picture is
  served and the next request makes the new copy. Left there, the old copy is the younger file and passes for fresh for
  good, and a browser may keep an artist's old portrait for a year as the new one's.
- **The pass yields.** After each copy it wrote it rests for as long as that copy took, its wait for the one decoder
  included. A new request ends the pass after the cover in hand, and the next one begins at the newest albums.
- **It makes none under a size cap** (`artwork.cacheMaxBytes`), where such copies would push out covers people have
  looked at, **and none on a disk with little room**: less than the automatic CarPlay copies leave free on theirs, 5 GiB
  unless set. The disk asked is the one the copies go to, which need not be the data folder's: `artwork/` can be a link.
  The bridge had no floor for it. A probe that fails counts as no room, and all of it is asked before each cover.
- **serve waits for both loops at its stop**, as for every background writer: both read the store. A build under way is
  waited for, and none is begun.
- **A reader who left while the mark was read** starts no build and is no fault in the log. The old code never saw a
  reader's context there.

With part 1 (Folders) in, serve has three workers: the album list, the covers, and the first page of Folders. Folders had
been prepared behind the album list's first build. It has a worker of its own now (`keepFolderRootReady`), since the end
of every full scan puts its kept page out of date, and it would have waited for a build that takes longer.

### What moves the watermark

| What the catalog reads | Who writes it | The mark |
|---|---|---|
| a song's path, tags, size and times | a scan | goes up |
| a song that is gone | a scan, a delete, a folder removed from the library | goes up: the deletion journal takes it in the same transaction |
| whether a song is held back as a duplicate | the duplicate check at a scan's end | goes up when that changes, either way |
| tags filled in later | the enrichment and the reconciliation of stored tags | goes up |
| a cover's version | its own write, for songs whose version differs | goes up |
| which upstream server a song comes from | the upstream ingest | stays |

The last one is found as before: a reader who comes once the catalog is five minutes old gets the old answer and sets
off a build, and the next one has the new. The two other callers that move the epoch, a delete once its rows are retired
and the console's scan of one folder, change nothing that the table does not hold, so they go by the same question.

### Not taken

- **A build at every move of the epoch**: an upload into eight folders would fold the library eight times.
- **The build in the loop that moves the epoch**: a second scan's end would wait behind the first one's build, and that
  build, of the library before the scan, would be stored as current.
- **"Made" read from `resolveArtworkTier`'s answer**: the pass would count, and rest for, covers it did not make.
- **One long pass over the whole catalog**: an album just added would wait a quarter of an hour behind older ones.
- **Keeping the start's build, under its own mark, when a scan overtook it**: that would save a second build where the
  start's scan finds nothing. It is one build at a start, and a reader who comes just then joins it.

### Measured

On an x86-64 Linux host, the bridge held to four of its processors, go1.27.5, no race detector; 22,000 songs, 1,900
albums and 1,688 covers in the sizes a scan stores, 600 to 1,200 px. The median and the worst, in milliseconds:

| | before | after |
|---|---|---|
| the first album list 10 s after the start's own scan (5) | 714 / 718 | 3.5 / 5.3 |
| 10 s after a full scan that found nothing (5) | 707 / 711 | 3.5 / 3.8 |
| 10 s after a full scan that changed one song (5) | 712 / 717 | 3.3 / 3.8 |
| at the very end of such a scan (5) | 681 / 688 | 662 / 675 |
| as soon as the console listens after a start (12, by turns) | 909 / 937 | 891 / 932 |
| 24 covers at once that nobody had asked for (10) | 858 / 1,032 | |
| 24 covers at once after the pass (20) | | 8.1 / 11.9 |
| one cover not made yet (24), on the right while a pass runs | 77 / 112 | 45 / 99 |

- **A whole pass** made 1,688 covers in 141 s with 73 s of processor time, 0.52 of one processor, and left 56 MB. On a
  first start 31 were made while the start's scan ran and the other 1,657 after it, none twice.
- **The first list as the console begins to listen is as slow as before**: it waits for the start's own build.
- **An idle scan with every copy there** cost no build and 0.04 s of processor time in the five seconds after it. With
  the catalog older than five minutes, a reader who asked every 50 ms from the scan's end got it in 2.8 / 3.5 ms (57
  requests), with one build of 646 ms behind them.
- **A stop in the middle of a pass** took 15 ms. The peak memory was 150 MB without a pass, 153 MB before the change,
  and 189 to 201 MB with one. The old peak while covers were made on demand was not measured.
- **A bridge that holds ready copies of its songs counts them again for the first album list after each full scan**
  (`albumCoverageFor`), whatever the scan found, and this does not change that. With a copy of every song, that list
  went from 817 / 820 ms to 169 / 170 ms (3).
- **On a Raspberry Pi 400** (22,000 songs, 1,900 albums; the median, main and then this change): the first album list
  after a scan 4,530 ms and 5.1 ms; one cover nobody had asked for 274 ms and 1.2 ms, made by the pass by then; 24
  covers at once that the pass had not reached 4,549 ms and 3,892 ms; the list as the console begins to listen
  4,659 ms and 4,768 ms, with Folders' first page now prepared beside it. The peak memory was 203 MB and 179 MB.
  A whole pass was not waited for there: by the 272 ms above it takes about a quarter of an hour, with its rests.

### Tests and controls

35 tests are new. Of the first 29, twenty were red on the old behaviour or, for the covers, on a simple loop over the
catalog, and the other nine were each shown red by a change to the code. The next two came with a last reading of the
change, for faults it had brought in itself: a reader who left was logged as an error, and a build that the stop had cut
short as a warning. A review brought three more, each red before its change: `TestACatalogOfALaterEpochStandsAsItIs`,
`TestAPictureReplacedDuringItsCopyIsCopiedAgain` and `TestAPortraitReplacedDuringItsCopyIsServedAsItIsNow`.
The last, `TestAStopDuringTheLookAtTheDiskMakesNoCopy`, came with a second review: a stop during a slow look at the disk
still began one copy.

- `TestASongWrittenDuringABuildIsInTheNextCatalog` writes its song between the fold's end and the catalog's being
  stored, and moves the epoch only later. With the epoch moved at once, its own check throws that build away, and a mark
  read too late goes unseen.
- The covers' tests run on a clock that only the test's copies move, and note each rest instead of waiting it out.
- `TestAVersionTagAndItsKeyMakeOneCopyTheCleanUpKeeps` holds that the clean-up and the pass do not work against each
  other: a copy filed under a version tag would be an orphan, removed and made again for ever.
- `TestServeHasAlbumCoversReadyWithNobodyAsking` runs serve over a library with a cover and asks for nothing.
  `TestServeJoinsItsWorkersAhead` holds that its stop waits for all three workers.

41 changes to the code, made one at a time, were each caught by the tests that hold the point. Among them:

- the first mark read after the build: the song written meanwhile is missing from the next catalog;
- a keep that sets the time of the build to now: the refresh behind an old catalog never comes;
- the pass without its question for a size cap: it makes covers under one;
- a keep without the comparison: a new, a changed and a deleted song are all missed;
- a pass beside the shared flight: two copies are under way at once;
- a pass that takes a version tag for a key, rests for every cover, or goes on past a request or a stop;
- serve without the worker, with a loop nobody waits for, or with a scan's end that only moves the epoch.
