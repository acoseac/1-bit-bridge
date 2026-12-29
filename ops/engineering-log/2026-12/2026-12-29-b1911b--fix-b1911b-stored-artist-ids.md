## 2026-12-29 — B1911b: an artist id the old lookup stored wrong is looked up once more

The rule is in `ops/History-rules-enrichment.md`, under "A row's `ArtistMBID`". This settles what
`ops/engineering-log/2026-12/2026-12-27-b1911--fix-b1911-artist-votes.md` left open: the ids themselves, which it leaves
out in the web player alone.

### On c81189f3, which this builds on

Until B1825 the lookup of a performer MusicBrainz did not know went on to the album artist and stored the id it found. A
finished row is as a rule not looked up again, and a repeated lookup that finds nothing leaves the old id in place. So
in a library indexed before B1825 a soprano's track on an album by Karajan still has Karajan's id. The manifest sends
it, and a phone paired today shows Karajan's picture and biography on the soprano's page.

### Settled

- **Once per library, when the enricher has nothing else to do, it looks up the performers of those rows again.** Each
  row is stamped once with the answer: the performer's own id, or none. The same id again writes nothing. Then the scan
  state `stored_artist_ids_v1` marks the library, and no pass begins again.
- **The library itself says which rows, by the web player's own evidence.** A row is on the list where the catalog
  leaves out every vote it gives its id. The list and the catalog call the same functions, and one of them
  (`witnesses.disprove`) decides for both, so a change to the evidence changes both. The catalog makes of the same rows
  what it made of them before.
- **A row is never queued before its answer.** Setting `enriched_at` to 0 would have been less code. But a crash or the
  switch in between would leave the row without an id until its next lookup, its album would be looked up again too, and
  the closed set of functions that may reset `enriched_at` would have a fifth member. `MarkEnriched` moves `indexed_at`,
  so a phone gets the row with its next ordinary sync, and a finished row with no artist id is a valid answer already.
- **A row queued again during its search is not stamped.** The functions that queue a row move no `indexed_at`, so the
  version check of `MarkEnriched` does not see them, and the stamp would take away a retry the owner asked for. A row
  read for this pass (`Store.FinishedTrack`) is therefore asked for its `enriched_at` too, under the lock of the write.
- **A list is thrown away in four cases**: a file waits for its lookup, the look for such files failed, a scan is
  running, or lookups are switched off. A new album of Karajan's own can give him a second id, and then his tracks prove
  nothing any more. A library that changes in the middle of a turn does not end the list: it says whose an id is, and
  that stays true when the track that proved it goes away. A new list costs 1.4 s for 50,000 made-up tracks of which
  10,000 are on it, 0.9 s of that the plain read of the rows. It holds 3.2 MB then, where the catalog's builder holds
  17.4 MB.
- **A stop is no failure, and a failure is no answer.** After the switch or a shutdown the next idle turn goes on, with
  no wait. After a search that failed the row keeps its id, the library stays unmarked, and the next pass begins an hour
  later. That holds for a failure that will repeat too. An ordinary lookup keeps an empty value in its cache after a
  connection closed early, a 404 or a page that is not JSON; the pass as first built took such a row for settled, and
  would have marked a library in which it had corrected nothing. An answer with no list of artists in it is no answer
  either. An ordinary lookup goes on reading it as nobody found, which here would take a right id off. A tag with two
  credits is searched for whole, then by its first: where one of the two answers has no list, only an id from the other
  is an answer, never an empty list and never a refusal.
- **Only HTTP 400 settles a row without an answer, and only beside one.** It refuses the name itself, so one such name
  would keep the pass from ever ending. But a wrong address can answer 400 to everything. So it settles a row only where
  a search of the pass's own had an answer from the same address, in this pass or an earlier one of the process, and
  that address is still the configured one when the list ends: it can be changed while the bridge runs. Accepted with
  that: where every name on the list is refused and the pass has had no answer since the bridge started, the library
  gets no mark, and each pass, one an hour, asks for those names again.
- **One name is asked for once in a pass.** Asked for at each of her tracks, a performer whose search always fails would
  end every pass at her third track, and nobody after her would ever be reached. A further row of a failed name is
  passed over, stays unsettled and counts no failure. What the pass knows of its names outlives a list that is thrown
  away and goes when the pass ends.
- **The pass learns how a search failed from the lookup's own error.** `resolveArtist` is `lookUpArtist` for ordinary
  rows; in the pass the same function returns every failure and passes over the empty value in the cache. So ordinary
  lookups send, keep, return and log what they did. A field on the enricher or a new value in the cache would have tied
  the two together through state, and a second copy of the lookup would have had cache and portrait halves of its own.
- **The corrected row says which id it lost** (`Track.ArtistMBIDWithdrawn`, `artistMBIDWithdrawn` on the wire). The app
  keeps one id for an artist and fills it only while it has none, so a row that merely arrives without one leaves the
  wrong picture there for good. The pass runs once per library, so what it knows is kept by the stamp that corrects the
  row, and goes out with the row in an ordinary delta and in every full manifest. An older app ignores the field, and no
  protocol version, extractor version or schema step goes with it.
- **The field is about the performer the row names.** `MarkEnriched` clears it where it equals the row's own id, letter
  case aside, so no row says both. A file read again unchanged keeps it for the same performer and loses it with
  another, who may be the id's real owner. A row written anew loses it with its artist id, which is accepted: a file
  whose bytes changed, the tracks of an SACD image once a newer extractor reads it again, and a track of a UPnP server
  whose details changed there.
- **A row a fingerprint matched is not looked up.** The fingerprint may have named the artist, and a lookup by name
  could lose a right id. Such a row still counts as evidence, as in the web player.
- **Accepted: a performer who is the album artist under a name the comparison does not match** (a former name, initials)
  loses the right id where the lookup does not find it again. The app then shows no picture, which is better than
  another person's.
- **Also accepted:** a scan that read a row before its correction and writes it after can bring the old id back, as any
  scan could before; the web player leaves it out all the same. A duplicate that is not served keeps its id, since the
  list reads the rows the catalog reads. An id the library proves wrong only after the mark stays on its row. A row left
  without an id counts as missing on the enrichment card, so "Retry missing" asks for it again, and with fingerprinting
  on it is a candidate for a fingerprint, as every such track in a newer library is. A corrected album can move up in
  the web player's "Recently Added", which goes by when its rows were last written.
- **A phone that already has the wrong id keeps it until a later version of the app reads the field.** That half is
  still open. It has to reach back for rows that an older app took without the field.
- **A correction.** B1911's entry says that a file's own artist id is stored as it was tagged. No artist id is read from
  a file at all: the extractors read MusicBrainz's track and album id alone, and an artist id comes from the lookup or
  from a fingerprint. Ids are still compared in one letter case, since each is stored as the service wrote it. The
  comment in `catalog.go` says so now.

### Tests and controls

No test that was there before changed. 44 tests are new: 33 in `enrich`, over a real store, the real list and a local
server in MusicBrainz's place that counts its requests, seven in `manifest`, two in `librarycat` and two in
`cmd/bridge`.

22 were red against c81189f3, with stubs where they would not compile:

- in `enrich` 17, from the row that loses the id (`TestAStoredIDOfTheAlbumArtistsIsTakenOff`) and the one that gets its
  own (`TestAStoredIDIsReplacedByTheAnswer`) to the rows that move during the pass and the list that is thrown away;
- in `librarycat`, `TestWrongArtistIDsListsWhatTheCatalogLeavesOut` in nine cases, each in two orders of the rows;
- in `manifest`, `TestAFinishedTrackIsReadAtItsVersionAlone` and `TestAFinishedReadDoesNotStampARowQueuedAgain`;
- in `cmd/bridge`, `TestWrongArtistIDsReadsTheStore`, and `TestServeLooksStoredArtistIDsUpAgain` over the real serve.

Ten more were red against the pass as first built:

- which failure settles a row: `TestAFailedSearchIsNoAnswer`, `TestACachedFailureDoesNotKeepThePassFromAsking`,
  `TestARefusalAloneSettlesNothing`, `TestARefusalSettlesForItsAddressAlone`, `TestAPerformerIsAskedForOnceInAPass` and
  `TestANewListAsksForNoFailedNameAgain`;
- the id a row lost: `TestACorrectedRowSaysWhichIDItLost`, `TestAnOrdinaryLookupTakesAWithdrawnIDBack`,
  `TestAReadOfAnUnchangedFileKeepsTheWithdrawnID` and `TestARowNeverHasAnIDAndSaysItWasWithdrawn`.

Twelve were written with the code or after it. Four of them fail on the pass as first built too:
`TestASearchWithAListMissingIsNoAnswer`, `TestThePassKeepsNoFailureForOrdinaryLookups`,
`TestAFileReadAgainKeepsTheWithdrawnIDForItsPerformerAlone` and `TestTheWithdrawnIDIsStoredAsUTF8`. The other eight pass
on it, and hold what has to stay so: `TestTheListAndTheCatalogAgree`, `TestFailuresApartEndNoPass`,
`TestAnEarlierAnswerSettlesARefusal`, `TestRefusedNamesEndNoPass`, `TestAnAnswerWithoutAListIsAMissToAnOrdinaryLookup`,
`TestAListOfOtherArtistsNamesNobody`, `TestRowsThatMovedAreNoFailures` and `TestAnotherIDLeavesTheWithdrawnOne`. So do a
tenth case of the list's test and a second one of `TestAScanThrowsTheListAway`.

49 controls, each a change to committed code, are red in the test each was made for. They ran as overlays of `go test`
over all the new tests but the two of `cmd/bridge`, so the tree stayed as committed. The pass and its list:

- the row written without its id before the search: `TestNoAnswerKeepsTheIDForAnotherPass`, and five of the six cases of
  `TestAStopLeavesTheRowsAndThePassGoesOnAfterIt`, the three with the switch among them;
- one doubtful vote enough beside one that counts: the list's test and `TestTheListAndTheCatalogAgree`;
- the mark set although a row had no answer: `TestNoAnswerKeepsTheIDForAnotherPass`;
- the row's version and listed id not checked: `TestARowThatMovedSinceTheListIsNotLookedUp`;
- `enriched_at` not asked at the stamp: `TestARowQueuedAgainDuringItsSearchStaysQueued`;
- the list kept after an ordinary row, or every row taken in one turn: `TestAnOrdinaryRowThrowsTheListAway`, the latter
  also `TestAScanThrowsTheListAway`;
- a row that moved counted as a failure, with no line in the log: `TestRowsThatMovedAreNoFailures`;
- eleven more: the list kept through a scan or a failed look for new files, a name asked for once a track, a
  fingerprint's row looked up, a stamp with the switch off, no hour's wait after a failure, the hour waited after a
  stop, a pass that never gives up, failures counted that did not follow one another, a moved row counted as a failure
  and logged as one, and a sure vote passed over. That last one stayed green at first. The tenth case of the list's test
  is there for it: a credit whose first name may be the album artist's keeps the row off the list.

Which failure settles a row, and the id it lost:

- every failure that will repeat taken for settled: `TestAFailedSearchIsNoAnswer`, in all nine cases;
- the empty value in the cache taken for settled: `TestACachedFailureDoesNotKeepThePassFromAsking`;
- HTTP 400 settling a row with no answer in the pass: `TestARefusalAloneSettlesNothing` and
  `TestARefusalSettlesForItsAddressAlone`;
- a failed name asked for again at each of its tracks: `TestNoAnswerKeepsTheIDForAnotherPass`,
  `TestAPerformerIsAskedForOnceInAPass` and `TestANewListAsksForNoFailedNameAgain`;
- a stamp that does not write the lost id: `TestACorrectedRowSaysWhichIDItLost` and
  `TestAStoredIDOfTheAlbumArtistsIsTakenOff`;
- that id not kept for a file read again: `TestAReadOfAnUnchangedFileKeepsTheWithdrawnID`; or kept whoever the file
  names: `TestAFileReadAgainKeepsTheWithdrawnIDForItsPerformerAlone`;
- that id left beside an equal one of the row's own: `TestARowNeverHasAnIDAndSaysItWasWithdrawn` and
  `TestAnOrdinaryLookupTakesAWithdrawnIDBack`;
- 22 more: one address's answer counted for another, or for the one configured after the search; the answers forgotten
  with the list or with the pass; an id from the cache counted as an answer; the empty value in the cache read as nobody
  found, or written there by the pass; an answer with no list read as nobody found, taken for a failure by an ordinary
  lookup, told to one beside a refusal, ending a search that has another name to ask for, or forgotten once that name
  found nobody or was refused; a refusal counted as a failure; the failed names forgotten with the list, or kept past
  the pass; a further row of such a name settled, or counted as a failure; and the lost id written for cleared rows
  alone, dropped by every stamp, compared by letter case, or stored as it came.
