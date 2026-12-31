---
paths:
  - "internal/smartplaylist/**"
  - "internal/smartplaylistgen/**"
  - "internal/manifest/smartplaylist*.go"
  - "cmd/bridge/smartplaylists*.go"
  - "internal/admin/handlers_smartplaylists*.go"
  - "internal/api/smartplaylists*.go"
  - "internal/admin/handlers_player_collections*.go"
---
# Smart mixes

The smart-mix generator: the families and the harmonic engine (`internal/smartplaylist`), the regenerator and its inputs (`internal/smartplaylistgen`), the store queries and the `smart_playlist_served` table (`internal/manifest/smartplaylist*.go`), the serve-side regeneration loop (`cmd/bridge/smartplaylists.go`) and the console's regenerate handlers. `/v1/smart-playlists` serves the cache; its wire rules are in `wire.md`, and the Christmas family's window and its pick for each view (`season.Pick`), which that handler and the console's mix views apply, are here.

The record behind each rule is in `ops/engineering-log.md` (backlog B451, 2026-10-18).

## Smart mixes

- **The analyzed pool and the deep-cut pool are a week-seeded window of
  the whole keyed library, not a path prefix** (2026-10-18, backlog B451).
  `AnalyzedTrackFeatures` and `LovedArtistDeepCuts` order by
  `mix_week_hash(weekSeed, path)` — the same FNV-1a as
  `hashSeedPath`, seed bytes big-endian — and only then apply the cap
  (5000 keyed rows; 3 per artist, then 200, both deep-cut cuts made once
  for each view a client can declare, over the tracks that view takes:
  the B764 line below). The seed is the UTC ISO
  week (`SeedFromISOWeek`), passed as `int64(weekSeed)` because
  `database/sql` will not bind a uint64 with the high bit set. The same
  seed is the same window; a different week moves it, and every keyed
  row and every eligible deep cut is reachable across seeds. **Don't
  order either pool by path or by artist before the cap, don't drop the
  per-artist or pool sizes to "fix" the prefix, and don't bind the seed
  as a uint64.** The two hashes are held to one answer by the same table
  of golden vectors in each package (seeds with the high bit set,
  non-ASCII paths), which the manifest test also runs through SQL
  `mix_week_hash`. **Don't change one hash, or one table, without the
  other.** Tests: `TestAnalyzedTrackFeatures_WeekSeedMovesTheWindow`,
  `TestLovedArtistDeepCuts_WeekSeedRotatesArtistsAndTracks`,
  `TestMixWeekHash_MatchesTheEngineGoldenVectors`,
  `TestHashSeedPath_MatchesTheManifestGoldenVectors`.
- **An unknown tempo is a mid-range penalty in the harmonic walk**
  (2026-10-18, backlog B451). `normalizedBPMDistance` used to return 0
  when either BPM was missing, so an untempoed track won every key tie.
  One missing tempo now costs half the known tempo, the same fraction
  Daily Mix discovery already charges (`unknownBPMPenaltyFraction`).
  Both missing stays 0: there is no known tempo to halve. **Don't treat
  a missing BPM as distance 0 against a track that has one.** Test:
  `TestSequenceHarmonic_UnknownBPMDoesNotWinAKeyTie`.
- **A heart the chain cannot place keeps a slot inside the Favorites
  cap** (2026-10-18, backlog B451). A heart with no key, or a mode
  `ToCamelot` rejects, is not a candidate for `sequenceHarmonic`. The
  chain used to be asked for the whole cap, so those hearts were
  appended into a list that was already full. The chain is capped at
  `cap − unkeyed` (or not run when that is 0) and the unkeyed hearts
  fill the reserved tail. When there are more unkeyed hearts than the
  cap, they fill the cap. Keyed hearts still take only what is left.
  **Don't append unkeyed hearts only into leftover room, and don't
  treat a bad mode as keyed.** Tests:
  `TestBuildFavorites_UnkeyedHeartsFitInsideTheCap`,
  `TestBuildFavorites_UnmappedKeyStillFitsInsideTheCap`.
- **Heavy Rotation reads a candidate window the diversity caps can fill,
  then caps** (2026-10-18, backlog B451). The query used to be limited
  to the display cap (50). One artist could fill those rows; the 4/4
  caps then kept fewer than the floor and the mix fell back to that
  uncapped prefix. The read is `heavyRotationCandidateLimit` (5000, the
  query's own ceiling). The fallback to the uncapped list stays for a
  pool that really is one artist. **Don't pass the display cap as that
  query's limit.** Test:
  `TestRegenerate_HeavyRotationCapsSeePastOneArtist`.
- **Finish Line's session average is the newest events in the lookback,
  returned chronological** (2026-10-18, backlog B451).
  `OrderedPlayEvents` takes the newest `LIMIT` rows (`started_at DESC,
  id DESC`) and hands them back `started_at ASC`, which is the order
  the session walk needs. The outer query does not name `id`: SQLite
  will not order by a column the subquery did not expose. **Don't cut
  the event query on the oldest rows.** Test:
  `TestOrderedPlayEvents_KeepsTheNewestWindow`.
- **A time-of-day hour is served only at `MinTimeOfDayHourPlays`**
  (2026-10-18, backlog B451). The floor is 2 in `DefaultOptions`; a
  zero value uses that same 2. The family still turns on from the
  busiest hour (`MinTimeOfDayPlays`, 15). The count is the hour's
  plays, judged before a path is resolved. An hour at the floor is
  served; an hour under it is not stored. **Don't store an hour the
  play count has not met, and don't raise this floor to the family
  gate.** Test: `TestBuildTimeOfDay_ASinglePlayHourIsNotServed`.
- **Discovery shelves skip what they showed on the 7 UTC days before the
  build's own, and the paths on the familiar shelves, unless that would
  hide the family** (2026-10-18, backlog B451). The shelves are Daily
  Mix, Auto Mix, deep cuts, Lift Off and Wind Down. When the cache is
  built, the paths they served are written to `smart_playlist_served`
  (v58: `served_at` UnixNano, `slug`, `path`) and rows older than the
  window are deleted in that same write. The window is whole UTC days,
  the zone of the week seed: a build excludes what was served in
  `[dayStart − 7 days, dayStart)` of its `NowNS`
  (`SmartPlaylistServedOnEarlierDays`), and writing a shelf replaces
  that shelf's rows for the build's own day
  (`ReplaceSmartPlaylistServedToday`), so the settle run 120 s after
  every start, "Regenerate now" and a per-family regenerate (which
  replaces only its own slug's rows) rebuild the day's shelves unchanged
  and leave one run's rows per shelf. **Don't let a same-day run exclude
  what that day already served.** Daily Mix records every track it
  showed; only its discovery slice is filtered, and emptying that slice
  does not relax the family (its minimum is the familiar set). The
  familiar shelves are the items Heavy Rotation, Favorites and Recently
  Played will actually contain — Heavy Rotation's input is the 5000-row
  candidate window, not the shelf. If the filter would leave a family
  under its minimum, that family is built without the filter and one
  Info line names it (`ExclusionRelaxed`). The engine stays pure: it
  reads `Inputs.ServedRecently` and does not log. **Don't lower the
  minimum, don't apply the filter to the familiar shelves or to Daily
  Mix's familiar slice, don't replace a slug's rows from an earlier day
  (prune those by age), and don't put the table on the wire.** Tests:
  `TestDailyDiscoverySkipsAPathServedThisWeek`,
  `TestDiscoverySkipsTheFamiliarShelves`,
  `TestDiscoveryKeepsAFamilyThatTheExclusionWouldHide`,
  `TestSmartPlaylistServed_RecordsAndPrunesPastSevenDays`,
  `TestSmartPlaylistServed_ExclusionStartsAtUTCMidnight`,
  `TestSmartPlaylistServed_ReplaceTouchesOnlyTheRunsUTCDay`,
  `TestRegenerate_SkipsAPathServedThisWeek`,
  `TestRegenerate_SameDayRunsBuildTheSameDiscoveryShelves`,
  `TestRegenerate_SameDayRunsLeaveOneRunOfServedRows`,
  `TestRegenerate_NextDayExcludesThePreviousDaysPicks`,
  `TestRegenerateFamily_ReplacesOnlyItsOwnSlugsRowsForToday`.
- **Daily Mix is first in the default homepage order** (2026-10-18,
  backlog B451). `Generate` stamps `Position` from the slice index, and
  the cache is read `ORDER BY position`. The app's hero is
  `families.first` after per-mix hides and an optional pin; it does not
  rerank. With nothing pinned or hidden, the wire order is the hero, so
  no app change goes with this. Heavy Rotation is the next shelf.
  **Don't put Heavy Rotation back in front of Daily Mix.** Tests:
  `TestGenerate_DefaultOrderLeadsWithDailyMix`,
  `TestGenerate_AllFamiliesInOrder`.
- **The Christmas family is the library's Christmas music by its tags,
  built all year and served from 1 December to 5 January (UTC) alone,
  decided at response time** (2026-11-06, backlog B750). Its candidates
  are every served track, not a pool another family reads, so an unheard,
  unanalyzed album qualifies: `Store.MatchingTrackFeatures` streams
  `trackFeatureSelect`'s rows through a match the regenerator gives it,
  with no text filter or `LIMIT` in the SQL (SQLite's `LIKE` folds ASCII
  case alone and knows no NFKD), and the rows go into `Inputs.Christmas`
  and into `Inputs.Features`, which `signEnergy` reads. A track qualifies
  by `MatchChristmas`, pure, over `christmasFold` (NFKD less its marks,
  lower case, ł ø ß đ æ œ spelled out, punctuation a space, `x-mas` one
  word): a genre segment equal to a Christmas genre or beginning with the
  word `christmas` or `xmas` (split on `; `, `;` `/` `,` `\` and the
  iTunes Store's `:`; `holiday` only paired with a Christmas word), a
  Christmas word of the album (`noel`, `natale`, `craciun` and `kerst`,
  names too, not beside an artist holding the word or after a credit, and
  `natale` not after a birthplace word such as `terre` or `citta`), a
  carol of `christmasTitles` equal to the title less its version suffix
  (what follows the rightmost dash of any style; no title another song
  shares, so no bare `Silent Night`), or one of four title words. The
  artist's name never qualifies a track, and `jul` and `natal` count only
  as a genre segment. The floor is one predicate, `season.MeetsFloor`, the
  owner's rule: 15 tracks from 3 albums or 3 artists. **Each request's
  items are picked at the response from a bounded superset the
  regenerator stores** (rounds 4 and 5 of backlog B489: one selection
  capped at generation could cut away the album or the artist that
  qualified its pool, so a family went to nobody, and could not suit four
  views). The regenerator stores each format on its own
  (`storeChristmas`): the tracks every client is served, then the WavPack
  ones, then the Monkey's Audio ones, each in the season's order, 8 an
  artist before the rest fill in (`ChristmasOrder`), and cut at 100 by
  `season.KeepSpread`, which first moves the first track of each of its
  first three albums and of each of its first three artists to the front:
  up to 300 items, each with its album (`SmartPlaylistItem.Album`, never
  on the wire). `season.Pick`, one pure function of the stored items and
  the view, is each request's selection: the view's formats, those every
  client is served first, then the declared gated formats in turn (so a
  thousand `.wv` files cannot take the cap from the fifteen FLACs an app
  that declares neither can play); before the cap of 100
  (`season.MaxTracks`) the first track of each of the first three albums,
  or failing that of the first three artists, moves to the front, so the
  cap never cuts away a spread those items hold; and the floor is asked of
  the pick, a view below it not sent the family. The regenerator stores
  the family when the pick of one of the four views a client can declare
  clears it, and the console shows the pick of a client that declares
  every format. A blob cached before its items stored their album is
  judged on its artists until the next build, with no fallback on its
  count alone, which would serve what the floor refuses (B750 has shipped
  in no release, so no released bridge holds such a blob, and the family
  is rebuilt daily). The order is seeded by the season's year
  (`season.Year`: 1 to 5 January is the previous December's, and it turns
  on 6 January, a day nothing is served). It is no
  discovery shelf and reads no exclusion. `GET /v1/smart-playlists`
  leaves it out outside `season.InWindow`, read from the server's clock at
  the request (`Server.clockNow`, which the time-of-day hour reads too),
  and counts it toward no `refreshedAt`; the console lists it all year,
  marked `outOfSeason`. **Don't match artist names, don't count a word
  that is a name too without its guards, don't put in the carol table a
  title another song shares, don't filter in SQL before matching, don't
  filter only at generation (a cache built on 5 January would serve it on
  the 6th, and one built in November would miss 1 December), don't
  seed its order by the calendar year, don't let a gated track take the
  cap ahead of one every client is served or one gated format crowd out
  the other, don't pick a view's items anywhere but `season.Pick`, cut a
  view's pick or a format's stored tracks before the spread moves to the
  front, store more than `season.MaxTracks` of a format, judge a blob with
  no albums by its count alone, or put the album on the wire.** Tests:
  `TestMatchChristmasExclusions`,
  `TestEveryChristmasFixtureThroughTheStoresRead`,
  `TestMatchingTrackFeaturesHandsEveryServedRowToItsMatch`,
  `TestRegenerate_AnUnheardUnanalyzedChristmasAlbumMakesTheFamily`,
  `TestBuildChristmasTheFloorBySpread`,
  `TestBuildChristmasTheCapSpreadsAndFills`,
  `TestRegenerate_OneSeasonIsOneOrder`,
  `TestTheSeasonsYearTurnsOnlyAsAWindowCloses`,
  `TestTheChristmasFamilyIsServedOnlyInItsWindow`,
  `TestAChristmasCacheIsServedByTheClockAtTheRequest`,
  `TestTheConsoleMarksTheChristmasMixOutOfSeason`,
  `TestMeetsFloorIsTheOwnersRule`,
  `TestRegenerate_ChristmasStoresWhatEveryClientCanPlayFirst`,
  `TestRegenerate_ChristmasSharesTheGatedRoomBetweenTheFormatsInTurn`,
  `TestTheChristmasFamilyFillsFromWhatEveryViewCanPlayFirst`,
  `TestAViewLeftBelowTheChristmasFloorIsNotSentTheFamily`,
  `TestAChristmasFamilyOfOneArtistOrOneAlbumClearsTheFloorInEveryView`,
  `TestAThousandWavPackFilesLeaveTheAPEViewItsFifteen`,
  `TestAChristmasFamilyCachedWithoutAlbumsIsJudgedOnItsArtists`,
  `TestRegenerate_ChristmasStoresWhatEachViewNeedsToClearTheFloor`,
  `TestEachViewIsPickedItsChristmasItemsAtTheRequest`,
  `TestPickKeepsTheFloorWheneverTheItemsCan`,
  `TestKeepSpreadKeepsBothSpreadsAheadOfTheCut`,
  `TestTheConsoleShowsTheChristmasFamilyAsServedToEveryFormat`.
- **From Artists You Love, Lift Off and Wind Down are built once for each
  of the four views a client can declare, from the tracks that view
  takes, and stored as one list whose items name the views whose build
  holds them only where the build of a view that takes the item's path
  missed it** (2026-12-05, backlog B764). **Apart from each mood band's
  own SQL safety limit, 50,000 rows by path before the views' filters,
  don't cut these families' pools, caps or floors over tracks a view does
  not take; don't decide what a view is sent, what the console lists or
  counts, or what a saved playlist holds from a stored item of theirs but
  through `SmartPlaylistItem.ServedTo`; don't merge through `buildInEachView` a
  family whose builds do not already follow its family-seeded weekly
  order; and don't put `views` on the wire.** → History-rules-smart-mixes.md
- **A mix fed by history chooses among served tracks (a row in `tracks`,
  no suppressed duplicate) before its limit; the cut for a client's
  formats still comes after it** (2026-12-27, backlog B1803). **Don't take
  a mix's paths from a history aggregation that reaches its limit without
  asking `servedHistoryPathSQL`, in every shape of its text; don't ask it
  for each play, or with a bare `path`, which is `t.path` there and lets
  every path through; and don't count on the drop after the lookup, which
  refills no place.** → History-rules-smart-mixes.md
- **Where a stored mix that cannot be read must not pass for an empty one,
  ask `smartMixTracks`, which says so; the console's pages ask
  `smartMixTracksForView`, which shows none** (2026-12-31, backlog B2023:
  the plan of a copy to 1-bit Cloud, `cloudcopy.md`). Test:
  `TestAMixThatCannotBeReadIsNoEmptyMix`.
