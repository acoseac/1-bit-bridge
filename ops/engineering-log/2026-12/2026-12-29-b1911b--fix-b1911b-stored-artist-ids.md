## 2026-12-29 — B1911b: an artist id the old lookup stored wrong is looked up once more

The rule is in `ops/History-rules-enrichment.md`, under "A row's `ArtistMBID`". This settles what
`ops/engineering-log/2026-12/2026-12-27-b1911--fix-b1911-artist-votes.md` left open: the ids themselves, which it leaves
out in the web player alone.

### On c81189f3, which this builds on

Until B1825 the lookup of a performer MusicBrainz did not know went on to the album artist and stored the id it found. A
finished row is as a rule not looked up again, and a repeated lookup that finds nothing leaves the old id in place. So in
a library indexed before B1825 a soprano's track on an album by Karajan still has Karajan's id. The manifest sends it,
and a phone paired today shows Karajan's picture and biography on the soprano's page.

### Settled

- **Once per library, when the enricher has nothing else to do, it looks up the performers of those rows again.** Each
  row is stamped once with the answer: the performer's own id, or none. The same id again writes nothing. Then the scan
  state `stored_artist_ids_v1` marks the library, and no pass begins again.
- **The library itself says which rows, by the web player's own evidence.** A row is on the list where the catalog
  leaves out every vote it gives its id. The list and the catalog call the same functions, and one of them
  (`witnesses.disprove`) decides for both, so a change to the evidence changes both. The catalog's output is what it was.
- **A row is never queued before its answer.** Setting `enriched_at` to 0 would have been less code. But a crash or the
  switch in between would leave the row without an id until its next lookup, its album would be looked up again too, and
  the closed set of functions that may reset `enriched_at` would have a fifth member. `MarkEnriched` moves `indexed_at`,
  so a phone gets the row with its next ordinary sync, and a finished row with no artist id is a valid answer already.
- **A row queued again during its search is not stamped.** The functions that queue a row move no `indexed_at`, so the
  version check of `MarkEnriched` does not see them, and the stamp would take away a retry the owner asked for. A row
  read for this pass (`Store.FinishedTrack`) is therefore asked for its `enriched_at` too, under the lock of the write.
- **A list is thrown away wherever the library may have changed**: a file that waits for its lookup, a scan, lookups
  switched off. A new album of Karajan's own can give him a second id, and then his tracks prove nothing any more. A new
  list costs 1.4 s for 50,000 made-up tracks of which 10,000 are on it, 0.9 s of that the plain read of the rows. It
  holds 3.2 MB then, where the catalog's builder holds 17.4 MB.
- **A stop is no failure, and a failure is no answer.** After the switch or a shutdown the next idle turn goes on, with
  no wait. After a failure that may pass, the row keeps its id, the library stays unmarked, and the next pass begins an
  hour later. A failure that will repeat (HTTP 400) settles the row as it is, or one name would keep the pass from
  ending.
- **A row a fingerprint matched is not looked up.** The fingerprint may have named the artist, and a lookup by name
  could lose a right id. Such a row still counts as evidence, as in the web player.
- **Accepted: a performer who is the album artist under a name the comparison does not match** (a former name, initials)
  loses the right id where the lookup does not find it again. The app then shows no picture, which is better than
  another person's.
- **Also accepted:** a scan that read a row before its correction and writes it after can bring the old id back, as any
  scan could before; the web player leaves it out all the same. A duplicate that is not served keeps its id, since the
  list reads the rows the catalog reads. An id the library proves wrong only after the mark stays on its row. A row left
  without an id counts as missing on the enrichment card, so "Retry missing" asks for it again.
- **A phone that already has the wrong id keeps it until the app changes.** That half is still open.
- **A correction.** B1911's entry says that a file's own artist id is stored as it was tagged. No artist id is read from
  a file at all: the extractors read MusicBrainz's track and album id alone, and an artist id comes from the lookup or
  from a fingerprint. Ids are still compared in one letter case, since each is stored as the service wrote it. The
  comment in `catalog.go` says so now.

### Tests and controls

No existing test changed. 24 tests are new. Red against c81189f3, with stubs where they would not compile:

- in `enrich`, over a real store, the real list and a local server in MusicBrainz's place that counts its requests: 17
  tests, from the row that loses the id (`TestAStoredIDOfTheAlbumArtistsIsTakenOff`) and the one that gets its own
  (`TestAStoredIDIsReplacedByTheAnswer`) to the rows that move during the pass and the list that is thrown away;
- in `librarycat`, `TestWrongArtistIDsListsWhatTheCatalogLeavesOut` in nine cases, each in two orders of the rows;
- in `manifest`, `TestAFinishedTrackIsReadAtItsVersionAlone` and `TestAFinishedReadDoesNotStampARowQueuedAgain`;
- in `cmd/bridge`, `TestWrongArtistIDsReadsTheStore`, and `TestServeLooksStoredArtistIDsUpAgain` over the real serve.

Written with the change or after it, since they hold what is already so: `TestTheListAndTheCatalogAgree`,
`TestFailuresApartEndNoPass`, a tenth case of the list's test, and a second one of `TestAScanThrowsTheListAway`.

Eighteen controls, each a change to committed code, are red in the test each was made for. They ran as overlays of
`go test` over all the new tests but the two of `cmd/bridge`, so the tree stayed as committed:

- the row written without its id before the search: `TestNoAnswerKeepsTheIDForAnotherPass`, and five of the six cases of
  `TestAStopLeavesTheRowsAndThePassGoesOnAfterIt`, the three with the switch among them;
- one doubtful vote enough beside one that counts: the list's test and `TestTheListAndTheCatalogAgree`;
- the mark set although a row had no answer: `TestNoAnswerKeepsTheIDForAnotherPass`;
- the row's version and listed id not checked: `TestARowThatMovedSinceTheListIsNotLookedUp`;
- `enriched_at` not asked at the stamp: `TestARowQueuedAgainDuringItsSearchStaysQueued`;
- the list kept after an ordinary row, or every row taken in one turn: `TestAnOrdinaryRowThrowsTheListAway`, the latter
  also `TestAScanThrowsTheListAway`;
- eleven more: the list kept through a scan or a failed look for new files, a name asked for once a track, a
  fingerprint's row looked up, a stamp with the switch off, no hour's wait after a failure, the hour waited after a stop,
  a pass that never gives up, failures counted that did not follow one another, a moved row counted as a failure, and a
  sure vote passed over. That last one stayed green at first. The tenth case of the list's test is there for it: a credit
  whose first name may be the album artist's keeps the row off the list.
