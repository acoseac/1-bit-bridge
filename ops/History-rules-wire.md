# Long form: the entries of `.claude/rules/wire.md`

> The long forms of those entries of `.claude/rules/wire.md` that end `→ History-rules-wire.md`, the first written with its line on 2026-12-26 (backlog B749). **These entries are still binding.** Every other entry of that file is whole there. The record, with the runs and the controls, is in `ops/engineering-log/`.

## The wire contract

- **…and 30 days after the delete the bridge erases what the playlist held, its
  name, its items and both device tokens, and the row stays: its id, its flag,
  both its times, `purged_at` and a digest of the body (v65), so the delete still
  reaches a device that comes back later, and an unchanged copy there still
  revives nothing** (2026-12-26, backlog B749, the owner's decision). Until then
  a deleted playlist kept its name and its tracks for good: nothing in the tree
  removed them. `Store.EraseDeletedPlaylists`, the fourth step of serve's daily
  retention pass, is the one code that does it, always on and with no setting.
  **What stays, and why.** The row has to stay: without it a device that missed
  the delete uploads its copy as a new playlist. `updated_at` is the time of the
  delete (the entry before this one) and orders `deletedIds`, and
  `last_modified_at` is the LWW guard key, so neither moves; the list and its
  `ETag` are the same bytes before and after, and no event is published.
  `device_token` and `deleted_by` go because nothing reads them on an erased row:
  the console lists none, and the mass-delete count looks back 60 seconds.
  **What protects a playlist that is not due** is the statement that writes, not
  the query that finds candidates: `eraseDeletedPlaylist`'s UPDATE holds
  `deleted = 1`, the cutoff and not erased yet, it has to change exactly one row
  before the items are deleted, and anything else rolls the pass back, all in one
  transaction under `Store.mu`. Its test calls that write directly, with a live
  playlist and with one deleted the day before: through the pass, the candidate
  query hides a broken term, as the controls show. The cutoff a caller passes is
  capped at the store's own clock less the window, which is elapsed time: 30
  calendar days are an hour more or less where the clocks changed in between. The
  clock is trusted, as the two window reaps trust it, so one that jumps forward
  erases early.
  **What an erased row is**: `purged_at` set, no name and no items. `purged_at`
  alone does not say it. A version from before v65 opens this database, since the
  ladder skips a step above its own; it compares a PUT with the empty body it
  finds, revives the playlist and leaves both columns set, and a later delete
  then leaves a playlist with content which `purged_at` calls erased. That one is
  listed, restored, compared and erased by its content. What such a version
  revives by itself nothing here prevents: going back to one is not supported.
  **The digest** is 33 bytes: its format's version, then the SHA-256 of that
  byte, the name and, in position order, the six fields `playlistItemWireEqual`
  compares, each text after its length in bytes, so that two bodies never hash
  the same bytes. It answers as `playlistBodyEqual` would. One in a format the
  code does not know matches nothing, so the body sent counts as an edited one: a
  playlist is brought back sooner than an edit is dropped.
  **What the file keeps.** The erase runs on one pinned connection with
  `secure_delete` on, whose own setting is put back on every way out, or the
  connection is discarded. That zeroes what the erase frees, not a copy the
  database made before. The delete is one that makes such a copy: `deleted_by`
  makes the row longer, so its UPDATE moves it and leaves the name in the page's
  free space. `TombstonePlaylist` therefore runs with `secure_delete` too.
  Measured on 40 playlists of 300 tracks, half of them erased, the closed file
  held none of the 20 names (all 20 before the delete was wiped as well) and 69
  of their 6,000 paths, 125 where each had been saved twice (3,953 and 4,305
  with `secure_delete` left off). Those are copies a PUT leaves as it fills and
  replaces pages. A PUT that renames a playlist, and a restore, change the
  length of its row too, so a copy of a name, a former one included, can stay
  the same way until SQLite uses the place again; that was not measured. A
  `VACUUM` rewrites the file without any of them. A PUT is left as it is: it runs
  at every edit of a playlist, and wiping there would not reach the copies made
  before this version. A WAL not checkpointed yet and a snapshot taken before
  hold the content whole.
  **The console** lists a deleted playlist while it has content, and the UPDATE
  that would lift the flag refuses one erased since the list was drawn.
  **Rejected**: deleting the row (above); a setting for the window, which would be
  one more thing to explain and to get wrong; a check of the three terms in the
  candidate query alone; and `purged_at` as the one mark of an erased row.
  **Don't let the erase rest on its candidate query or on a caller's cutoff: the
  UPDATE that writes holds `deleted = 1`, the cutoff and not erased yet, the
  items go only once it has changed exactly one row, and the store caps the
  cutoff at its own clock less `DeletedPlaylistRetention`. Don't move
  `updated_at` or `last_modified_at` at an erase, drop the id from `deletedIds`,
  or publish an event. Don't take `purged_at` alone for an erased row: it is one
  only while it has no name and no items either, since a version from before v65
  revives a playlist and leaves the column set. Don't compare another item field,
  or hash the body another way, without a new version of the digest's format:
  what the stored ones were made from is gone. Don't revive a playlist but
  through `writePlaylist` or `RestorePlaylist`, which clear both columns, and
  never restore an erased one (`ErrPlaylistErased`, 410 `erased`). Don't put a
  name or an id in the pass's log line, or claim more than "erased from the
  database". Don't take `secure_delete` off `TombstonePlaylist`'s UPDATE either:
  it moves the row, and the name it leaves in the page outlasts the erase.**
  `TestADeletedPlaylistIsErasedAtTheWindowAndNotBefore`,
  `TestTheEraseOfOnePlaylistRefusesOneThatIsNotDue`,
  `TestTheEraseGivesItsConnectionBackAsItWas`,
  `TestTheEraseZeroesTheTracksItDeletes`, `TestNoNameOutlivesTheErase`,
  `TestAPutJudgesAnErasedPlaylistAsTheDeletedOneItWas`,
  `TestAPlaylistAnOlderVersionBroughtBackIsNotAnErasedOne`,
  `TestTheDigestAnswersAsPlaylistBodyEqual`, `TestTheDigestsFormatIsPinned`,
  `TestAnErasedPlaylistOnTheWire`,
  `TestAnErasedPlaylistIsNeitherListedNorRestored`,
  `TestSweepErasesAPlaylistDeletedPastTheWindowAndNoOther` and
  `TestSweepSaysWhatCameOfTheErase` pin it.

- **…and a duplicate stamp clears a path's tombstone only where it leaves a
  served row there, and a stamp that changed no row journals, clears and
  announces nothing** (2026-12-27, backlog B1801; the entry on the tombstone a
  served→suppressed transition writes is the one it goes on from). A scan ends
  with the choice between duplicate copies, and `ApplyDupeStamps` stores what
  that choice found for each path. The console can delete a copy in between: the
  row goes, and the deletion leaves a tombstone at its path. The stamp of such a
  copy changed no row, but its clear had no condition and took that tombstone
  away. The bridge's own library was right; a phone that had not synced in
  between was never told of the deletion and kept the track. And a pending
  suppression of a deleted copy journalled nothing, since the journal takes its
  path from the row, and was announced as a change all the same.
  **The stamp's own count of changed rows is read first**, with its error, and
  where it is 0 the row is gone and nothing else is done for that path. **The
  clear asks for the served row itself** (`clearTombstoneIfServedSQL`, which
  `UpsertTrack` uses too). It reads the row as the stamp in the same transaction
  has just written it, so a lift and the clear of a stale stamp work as before;
  after the count it is the second guard. A journal insert announces a change
  only when it wrote a row.
  **Don't clear a tombstone without asking for its served row, or announce a
  change for a stamp that changed nothing.**
  `TestACopyTrashedBeforeItsStampIsClearedStaysDeleted`,
  `TestASuppressionOfATrashedCopyAnnouncesNothing` and
  `TestACopyServedAgainIsSentAndItsDeletionForgotten` pin it.

- **…and where the media signer gives no answer, or its own 503
  `media_unavailable`, the route answers `bridge` with the reason
  `signer_unavailable` if `/v1/read` would serve that app that file at that
  moment, and 503 `media_unavailable` as before if not** (2026-12-30, backlog
  B2020; the entry on `POST /v1/media-url` is the one it goes on from). A
  client never fetches from the bridge for a 503, so a signer that was down or
  hung ended the song, though the bridge had the file and its byte route would
  have served it to the same app.
  **The reason is the bridge's own**, the sixth: the other five are a class's,
  and the signer may name them too, but this one is refused from it. It is
  additive, since a client takes a reason it does not know for a `bridge`
  answer: no protocol version, no feature key.
  **What it promises is what the byte route would do**, so the byte route's own
  decision is asked, as things are at that moment and for the version the app
  named in this request, the file opened again and found the same. Where that
  refuses, the answer is 503 `media_unavailable`, with the signer's bounded
  `Retry-After` where its own 503 led there, never the refusal's code: this
  route did not promise it. The fetch that follows is judged again as it comes,
  like any other. A song that route refuses while a silence stands is put to the
  signer, and judged again where that decides nothing either.
  **No answer means not one byte of one**: nothing at the socket, no listener
  there, a connection that ended unread, a bound that passed with nothing read.
  Anything else may hide a refusal and is answered as it was.
  **What it costs, known and accepted.** A signer that gives no answer cannot
  give the refusals only it can give, `fair_use_refused` among them. After a
  silence the bridge asks it nothing for ten seconds about a file the byte route
  would serve, so that one that hangs costs the songs already waiting on it its
  bound and not every song; for up to ten seconds after the signer is back such a refusal is
  therefore not seen either. No rate limit or quota of the bridge's own counts
  the bytes it then serves: what bounds them is the judgement of each fetch, by
  the app's version, the delivery policy and the library hold. They are counted
  in the metrics document as before.
  **Don't answer it for anything else the signer gave, answer the byte route's
  own refusal in its place, take the reason from the signer, or give the route a
  reason PROTOCOL.md's table does not name.**
  `TestASongGoesOnThroughTheBridgeWhileTheSignerGivesNoAnswer`,
  `TestASilentSignersAnswerIsTheByteRoutesOwnDecision`,
  `TestASilentSignerTurnsNoRefusalIntoADelivery`,
  `TestWhatIsNoSilenceAnswersAsBeforeAndIsNotRemembered`,
  `TestAfterASilenceNoSongAsksTheSignerForTenSeconds`,
  `TestABridgeAnswerTheBridgeCannotTakeRecordsNothing`,
  `TestTheProtocolsReasonTableIsTheRoutes` and `TestExportIOSMediaURLFixtures`
  pin it.

- **…and what the web console saves of a playlist or of the favorites goes into
  what is stored, by a phone's identity, in one read and one write of the store:
  `AddToPlaylist`, `CreatePlaylist` and `SetFavorite`** (2026-12-31, backlog
  B2040; the entries on a playlist's delete and on the favorites' revisions are
  the ones it goes on from). Every phone takes the bridge's copy of these two
  documents. A list that a page sent back would lose, on every device, what the
  page could not show, such as an entry of another source or a song this library
  does not have, and what a phone changed since the page was drawn. So the
  console says what to add or to change, and the store works on what it holds.
  `Store.mu` is what keeps a save whole: no other writer comes between its read
  and its write. The two playlist saves also read inside the transaction that
  writes, and `SetFavorite` reads before its own begins.
  **An add** writes new rows alone, after the highest stored position: a phone's
  positions may have gaps, and they are part of the table's key. A song is in
  the playlist already where an entry without an origin has its `SongKey`, what
  a phone knows a song by: its path without a leading slash, in lower case as
  Swift writes it, an accented letter one letter however it is composed. Nothing
  to add writes nothing, not the stamp and not the last writer. An add that
  writes moves the stamp as a PUT with a base does, so a PUT over an older read
  is a `409` `base_mismatch`, and that phone meets the new songs.
  **A new playlist** is refused where a live one has its name
  (`PlaylistNameTaken`, with that one's id), which is asked in the transaction
  that writes: a phone takes a playlist's name for what the playlist is, and one
  that receives a second of that name can delete its own. The names are compared
  trimmed and in Go, by Unicode's folding, since SQLite's folds ASCII alone. The
  mixes' "Save as playlist" keeps the path it had.
  **The bounds are a phone's PUT's** (`MaxPlaylistItems`,
  `MaxPlaylistBodyBytes`, `MaxFavoriteTracks`, `MaxFavoriteAlbums`,
  `MaxFavoritesBodyBytes`, which `internal/api` takes from here): the next phone
  that changes the document sends the whole of it back. The body is counted at
  the most a phone's encoder writes for it, a slash as two bytes. What does not
  fit is refused whole. Taking a favorite away never is.
  **A song whose path has a backslash in it**, which Linux and macOS allow, is not
  saved: a PUT of either document writes each one as a slash, so after a phone's
  next save the entry would name another song or none. The store does not look
  for one. The console does, before it hands the store a song (`librarySongs`).
  **A favorite goes by a phone's key, not by the table's.** The tables key an
  entry by its exact strings, so a live entry and a removal mark of one song can
  stand side by side in two spellings, and a phone reads a key that is both as
  removed. So a song is a favorite only while no mark of its key stands, in any
  spelling (`FavoritesDocument.Hearts`, which the console's marks and its
  Favorites page read). Making it one takes every such mark away. Taking it away
  takes every live entry of its key, and each leaves a mark in its own spelling,
  in place of one that has that very key. An album goes by the catalog's id for
  it in the same way. An entry with an origin is another source's and is never
  touched.
  **Before it reads, `SetFavorite` deletes the removal marks that are past their
  time**, as a phone's save does and by the same rules
  (`collectFavoriteTombstonesLocked`). A mark counts toward what a phone can send
  as a live entry does, so where no phone saves for months the favorites would
  have stayed full. This clean-up is a write beside the save's own: it commits by
  itself, with a revision and a notice of its own, also where the heart is then
  refused or was so already.
  **It is never a legacy save**, which would hold back the clean-up of removal
  marks for 90 days. And the console is no device that syncs:
  `noteFavoriteDeviceTx` notes none of its writes (`ConsoleDeviceToken`), which
  the full export would list among the devices, and a page that names the last
  writer says "this console".
  **Don't write a playlist back from what a page shows, take an entry of another
  origin for this bridge's song, bring a deleted playlist back, make a second
  live playlist of one name (its ends trimmed, its capitals compared in Go),
  write past what a phone's PUT may hold, save a song whose path has a backslash,
  save a heart as a legacy save, leave a removal mark in another spelling beside a
  new heart or a live entry in another spelling past its removal, read a song that
  is live and marked as removed as a favorite, or note the console as a device
  that syncs.**
  `TestAnAddKeepsEveryStoredEntry`, `TestAnAddOfNothingNewWritesNothing`,
  `TestAnAddsStampIsAlwaysLaterThanTheStoredOne`,
  `TestAnAddBetweenAPhonesReadAndItsPutIsNotLost`,
  `TestTwoAddsAtOnceLoseNothing`,
  `TestAnAddNeverBringsADeletedPlaylistBack`,
  `TestAPlaylistStaysWhatAPhoneCanSendBack`,
  `TestNoSecondPlaylistOfOneNameIsMade`,
  `TestSongKeyIsWhatAPhoneKnowsASongBy`, `TestAHeartGoesByAPhonesIdentity`,
  `TestAnAlbumIsKnownByItsArtistTitleAndYear`,
  `TestAPhonesNextSaveMeetsTheConsolesHeart`,
  `TestTheConsoleIsNoDeviceThatSyncs`,
  `TestTheFavoritesStayWhatAPhoneCanSendBack`,
  `TestAHeartCleansUpTheOldRemovalMarks`,
  `TestAHeartLeavesTheMarksAPhoneMayStillNeed`,
  `TestAPhoneCanSendBackAPlaylistTheConsoleFilled`,
  `TestAPhoneCanSendBackFavoritesTheConsoleFilled`,
  `TestWhatTheConsoleSavedIsTheSameAfterAPhonesPut`,
  `TestAPhonesPutOverAnOldReadMeetsTheConsolesSong` and
  `TestTheConsoleIsNamedWhereItWroteLast` pin it.
