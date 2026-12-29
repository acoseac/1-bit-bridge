## 2026-12-29 — B1997, part 1: Folders opens at once in a large library

A user with 22,000 songs on a Raspberry Pi reported that albums and folders come up slowly in the web player. This is the
folders' half; the albums' half stays open under the same item. The server now keeps the last answers of the folder
browser and gives one again for as long as nothing it was computed from has changed. The first page of Folders is
computed before anybody asks for it. The rule and its reasons are in `ops/History-rules-admin-console.md`,
under "The folder browser gives a kept answer again".

### On 4b341152d, which this builds on

Measured on a Raspberry Pi 400 with a made-up library of 22,000 songs, before this work began:

- the first page of Folders took the server 1,004 ms, at worst 1,452, at every visit. Nothing was kept between two;
- a folder of 400 folders took 364 ms, a folder of 1,500 songs 89 ms;
- in a browser the first row of Folders stood after 1,150 ms, of which the page's own share was about 10 ms;
- two thirds of the time went into the counts behind marks like "Hi-res 3/12" (`EligibleCountsForFolders` and
  `EligibleRollupByPrefix`), the rest into the list of folders and its other counts.

### Settled

- **Each request asks whether a kept answer still holds. No writer has to clear anything.** An answer carries the facts
  it was computed from: the catalog's epoch, the library's watermark, a counter in the store, the upscale target and the
  eligibility options. Reading them takes two small queries. The other way round, every writer would have to know of the
  browser, and one that forgot it would leave a wrong list behind.
- **Age alone was rejected.** Whoever uploads or deletes a song would go on seeing the old list, and a library nobody
  touches would be computed again every half minute. Age is the net for one thing: a `bridge` command run beside the
  server whose write leaves the watermark alone. An answer older than 30 seconds is given once more and computed again
  behind its reader. It leaves the kept ones as it is given, so nobody gets it twice, whatever becomes of the refresh.
- **The facts are read twice, before the computation and before the keeping.** An answer that a write overtook goes to
  whoever asked for it, as it always did, and takes no place among the kept ones.
- **Requests share a computation only where the question and all the facts are equal.** The album catalog lets a request
  join whatever is running and hands it an overtaken answer. That suits a catalog which is given stale on purpose. Here
  somebody who has just deleted a song would be shown it again.
- **A computation belongs to none of its readers.** It goes on when the one who began it leaves, for a minute at most, as
  the catalog's does. Until now a reader who left ended the queries.
- **The store's counter moves for a real change alone.** Every scan writes the time of every folder, and every walk of a
  music server writes every route again. Had those moved it, no answer could have been given again while a scan runs,
  and none after a walk, in a library in which nothing changed. So `UpsertFolder` and `UpsertUPnPRoutingBatch` update
  first, and only what had no row is inserted and counted. `UpsertUPnPRouting` is a batch of one now, so there is one
  such statement and not two.
- **It moves after the commit, never before it**: a reader in between would keep the old answer under the new number. A
  commit that answers with an error counts too, since it can have landed.
- **What a row says about its decoder** (`skipReason`) hangs on the tools of the host, which no fact covers. An answer
  remembers what the check said of each extension in it, and a hit asks again. `transcode.DecodeCheck` reads nothing but
  the extension of a path, and a test holds it to that.
- **An answer with a failed count is for one reader.** It goes out as before, with the count left out, and is not kept. A
  folder without folders in it has no such counts and is kept like any other. An error keeps its status, code and text.
- **The first page is prepared once the catalog is warm, and again after each full scan**, with the question the page
  itself asks. It waits for no scan, since one that fails asks for nothing. Serve's first scan runs beside the warm-up
  and can end before it or after it; after either order the page is ready. The loop that hears of a scan's end only
  passes that on once it has moved the epoch, and the goroutine that warmed the catalog does the work. Serve already
  waited for that one before it closes the store.
- **The bounds** are 16 answers of at most 1 MiB. The one asked for longest ago makes room.
- **Shutdown has a gate of its own for the refreshes** (`WaitForFolderAnswers`). A wait group alone lets one start beside
  the wait.

### What makes a reader see each write

The answer's queries read these columns, and beside them the stored upscale target:

- `tracks`: path, size, time, codec, sample rate, bits, DSD flag and compression. Of the tags they read the sample rate,
  the bits, the codec and the DSD flag, and nothing else;
- `folders`: the path;
- `track_variants`: the song, the copy's id and size, and the time and size of the song it was made from;
- `upnp_track_routing`: the song.

Every function that writes one of them, and how the next request sees it:

| Written by | Seen through |
|---|---|
| `UpsertTrack`, `UpsertTrackBatch`, `MarkEnriched`, `applyReconciledTracks` | the watermark: `indexed_at`, in the same transaction |
| `DeleteTracksBatch`, `DeleteTracksByPrefix`, `IncrementMissingTracksAndDeleteAtThreshold`, and `ClearMissingCounts` for songs | the watermark: the deletion journal, in the same transaction |
| `WipeAllTracks`, `WipeFilesystemTracks`, `RecordFirstIndexedCarryAndWipe`, which take the folders too | the watermark: the journal starts again, in the same transaction |
| `DeleteTrack` | the counter. Its journal entry commits before the row goes |
| `StampExtractorVersionBatch` | nothing to see. It writes the tags without a new time only where the year pass's own record is all that differs, and the browser reads no year |
| `UpsertFolder` for a new folder, `DeleteFolder`, `IncrementMissingFoldersAndDeleteAtThreshold`, and `ClearMissingCounts` for folders | the counter |
| `UpsertVariant`, `DeleteVariant`, `DeleteVariantIfUnchanged` | the watermark: the song's `indexed_at`, in the same transaction |
| `UpdateVariantSidecarPath` | nothing to see. No query of the answer reads where a copy lies |
| `UpsertUPnPRoutingBatch` for a new route, and `UpsertUPnPRouting` through it | the counter. A walk commits its songs first and their routes after them |
| a song's deletion, which takes its copies and its route along | as the deletion |
| `SetUpscaleTarget` | read itself, as one of the facts |

No other package writes these tables. The other updates of `tracks` write nothing that the browser reads: the cover's and
the booklet's version, the duplicate marks, the missing count, and the columns of the fingerprints, the portraits, the
analysis, the failed copies and the sample kind. Some of them move the watermark all the same, and then the kept answers
are computed again for nothing.

### Accepted

- While a scan, the enricher or a converter keeps writing, every write puts all kept answers out of date. A visit then
  costs what it did before, until the writing stops.
- Only a full scan has the page prepared again. After an upload, a deletion or the scan of one folder, the next visitor
  waits once.
- What another process writes without moving the watermark shows after 30 seconds and one visit more.
- A full scan puts every kept answer out of date, also one that finds nothing new, and only the first page is prepared
  again. So each other folder is computed once more after it.
- An answer that is still being computed when serve stops is waited for as the album list is, five seconds at most.

### Measured

A made-up library of 22,000 songs, 2,482 folders and 1,100 finished copies, on an x86 Linux host held to four processors,
without the race detector. Each request went through the console's handler. The tree before and the tree after took turns,
four times each, with ten requests a time. The middle of the four medians, and the worst of the forty, in milliseconds:

| | before | worst | after | worst |
|---|---|---|---|---|
| the first page, first visit once a scan has ended | 102.2 | 114.1 | 0.077 | 0.124 |
| the first page, a second visit | 102.1 | 106.9 | 0.038 | 0.079 |
| the first page, first visit after one song changed | 101.9 | 105.5 | 102.0 | 107.0 |
| a folder of 400 folders, first visit | 74.6 | 81.2 | 74.6 | 78.4 |
| a folder of 400 folders, a second visit | 74.1 | 81.4 | 0.061 | 0.413 |
| a folder of 1,500 songs, first visit | 9.30 | 10.7 | 9.63 | 12.3 |
| a folder of 1,500 songs, a second visit | 9.31 | 12.3 | 0.057 | 0.712 |

In the first row the page had been prepared before the visit, as serve does it after a scan. Sixteen large answers, 1,500
songs in each, are 6.0 MB of text, and the heap grew by 6.1 MB.

A `bridge serve` run by a scratch test prepared the page after its start and again after a scan that found an album: the
visits took 0.68 and 0.62 ms.

### Tests

21 are new: 15 in `internal/admin`, three in `internal/manifest`, three in `cmd/bridge`. No older test changed; the
fixture that closes the store waits for the refreshes first. Each new one has been red:

- 11 of the 15 against a version that keeps nothing and prepares nothing. A second visit cost seven queries, and nine
  readers at once cost 57;
- 14 of the 15 against one that keeps every answer for 30 seconds and asks no facts. In
  `TestEveryWriteShowsInTheVeryNextFolderAnswer` all 13 changes went unseen. `TestTheDecoderCheckReadsTheExtensionAlone`
  was given a decoder check that reads more of a path than its extension;
- `TestUnmarkedWritesMovesWithWhatTheWatermarkDoesNotSee` and `TestDeleteTrackMovesTheCounterToo` without the counter;
- `TestEveryWriterOfTheFolderBrowsersTablesIsKnown`, afterwards, over copies of the package: with a new function that
  updates `folders`, with a new statement in a constant, and with a listed writer that writes nothing any more;
- `TestTheFirstPageOfFoldersIsReadyAfterAStart` with the page prepared once only, and with the scan's end not passed on,
  each in both orders; `TestNothingIsPreparedOnceServeStops` without the check for the stop; and
  `TestServePreparesTheFirstPageOfFoldersAfterEveryFullScan` with a channel in serve that nobody sends to.

`TestAKeptFolderAnswerIsTheComputedOneByteForByte` compares a kept answer with a computed one, headers included. Apart
from it, 84 answers were taken from 4b341152d over a real connection and compared: the first page, folders with both
kinds of children, follow-up pages, odd limits, unknown and malformed paths, the harmonic view, and an empty library.
Each was asked for three times and was the same byte for byte, but for its `Date`.

### Controls

Nine, each one change to a copy of the committed file that go's `-overlay` put in its place, so the tree never held one.
Each ran over the 15 tests of `internal/admin`, and was red in:

- the watermark left out of the facts: six of the 13 changes in `TestEveryWriteShowsInTheVeryNextFolderAnswer`,
  `TestAFolderAnswerOvertakenByAWriteIsNotKept` and `TestARequestAfterAWriteDoesNotJoinTheComputationBeforeIt`;
- the second reading left out: `TestAFolderAnswerOvertakenByAWriteIsNotKept`;
- a computation shared by the question alone: `TestARequestAfterAWriteDoesNotJoinTheComputationBeforeIt`;
- an answer with a failed count kept: `TestAFolderAnswerWithAFailedPartIsNotKept`, for either count;
- the store's counter left out: a new empty folder, an empty folder gone and an upstream song's route, in
  `TestEveryWriteShowsInTheVeryNextFolderAnswer`;
- the decoder not asked again: its two cases in the same test;
- a computation that ends with its reader: `TestEqualFolderQuestionsShareOneComputation`;
- a refresh that may start after shutdown, and a shutdown that does not wait for one:
  `TestShutdownWaitsForTheFolderRefreshAndLetsNoneStart`, both.

### Checks

On Linux with go 1.27.5, all passed:

- each of the 25 packages whose tests link `internal/manifest`, `internal/admin` or `cmd/bridge`, whole and with `-race`.
  In these runs the lookup of the `tailscale` command answered "not installed" for whatever a test had not put there
  itself;
- `go vet` of the tree, and of `internal/manifest`, `internal/admin`, `internal/upnpingest` and `cmd/bridge` for Windows,
  macOS and 32-bit Linux;
- the builds for the six release targets, `gofmt`, and `make docs-check`.

### Not verified

The new times on a Raspberry Pi, and anything in a browser. Nothing was run on macOS or Windows. The packages that link
none of the changed code were not tested again.
