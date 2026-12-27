# Long form of `.claude/rules/smart-mixes.md`

> Written on 2026-12-05 for `.claude/rules/smart-mixes.md`, which keeps each entry below as one bullet (its bold title plus its own "Don't…" sentences, ending `→ History-rules-smart-mixes.md`). **The entries are still binding.** This file keeps their reasoning, their accepted residuals and their tests. Change an entry here and its bullet in the rules file in the same commit. The `##` below names the rules-file section the entries belong to.

## Smart mixes

- **From Artists You Love, Lift Off and Wind Down are built once for each of the four views a
  client can declare, from the tracks that view takes, and stored as one list whose items name the
  views whose build holds them only where the build of a view that takes the item's path missed
  it** (2026-12-05, backlog B764). The client format gate ran at the response,
  after every cap. An artist is loved by plays of any of its tracks and its deep-cut pool is every
  unplayed track by it, so its `.wv` albums took its three slots, the pool of 200 and the 20 shown,
  and the floor of 9 counted them: a client that declares nothing was sent fewer than its own
  tracks qualify for, a family below 9, or none, and one that declares one gated format lost slots
  to the other's files. The mood bands read tag BPM and ReplayGain ahead of analysis, which a
  WavPack or Monkey's Audio file carries in its APEv2 tags though analysis never decodes one, so
  with analysis on their pool floor, 25 shown and floor of 15 counted gated tracks too.
  **The three families.** `LovedArtistDeepCuts` takes the view after the context and makes its
  three an artist and its pool over the tracks the view takes (`formatViewSQLT` in the eligible
  set, its binds after the week seed's), in the same order. Which artists are loved is not a view's:
  it is read from plays against the whole library, before any view's cut of the candidates. The
  regenerator reads the pool once for each of `smartplaylist.ClientViews()` into
  `Inputs.ArtistDeepCutsByView` (`ArtistDeepCuts` is `formatgate.All()`'s pool, and the pool of a
  view the map lacks), every pool's paths hydrated. `buildInEachView` runs a family's build, the
  code it always was (exclusions and relax, pool floor, caps and floor), once for each view over
  the view's pool less what the view does not take, and stores the family when one view's build
  is, `ExclusionRelaxed` when one view's build was, its items every build's items once each by
  path, renumbered, in the order `shufflePathsByWeek` gives them for the family's seed (the week's
  for the deep cuts, each band's own for the bands). That merge rests on each build already taking
  its items in that family-seeded weekly order, so that a view's items are its own build, in order:
  a family whose builds do not needs a merge of its own.
  **Membership.** Each cached item names the views whose build holds it (`Item.Views`,
  `SmartPlaylistItem.Views`, each a `formatgate.Set.Key`), nil where that is every view that takes
  its path, so every other family's items, and a library with no gated file, store what they
  stored before. `SmartPlaylistItem.ServedTo(view)` is the one reading: the view takes the path
  and, where the item names views, it names this one. The response keeps an item where it holds
  and renumbers the rest, so a view whose own build is below the floor is sent no family.
  **The console's readers.** These three families alone write `Views`, and the console reads
  three shapes apart (`consoleMixItems`, `smartPlaylistItemCount`, `smartMixTracksForView`):
  every flat family but Christmas is counted and listed as `ServedTo(formatgate.All())` keeps it,
  which leaves out only a pick of these three that a narrower view's build alone holds;
  Christmas as the all-formats `season.Pick`, its floor's answer dropped, where a client in
  season is sent the pick of its own view and only above the floor; and Time of Day as its
  distinct paths across the 24 hourly pools, where a client is sent the union of the current
  UTC hour and the two beside it. **Legacy items.** A cache from before the field names no views
  and is served by path, as before, until the next regeneration: a deep-cut cache of four FLACs
  and eight WavPack files sends the zero view its four FLACs, below the floor of 9, until then.
  **The oracle.** The request tests compare each view with a store holding only the tracks that
  view takes. That equality is these fixtures', every play of a FLAC each view takes: plays of a
  file a view does not take can love an artist for that view, which a filtered store cannot.
  **Residuals, accepted.** Every stored pick, one only a narrower view's build holds among them,
  enters the one shared seven-day served history (`recordDiscoveryServed`), so a narrow view's
  pick can keep a track from a wider view the next day though the wider view was never sent it;
  one relaxing view marks the family relaxed, logs the slug, and can stamp its picks again each
  day. Each mood band reads a pool of its own, once a build and only with analysis on (Wind
  Down's `QuietSlowTrackFeatures`, Lift Off's `LoudFastTrackFeatures`): each query orders by path
  and binds its own `LIMIT` of 50,000 rows (`smartPlaylistPoolSafetyLimit`) before the four views'
  filters, so a band that matches more keeps its first 50,000 paths whatever their formats, and
  each view's build reads only those. `energy` and `modalRateHz` describe the
  union. The deep-cut query runs four times a build. The console keeps the stored positions
  (`smartMixTracksForView`, which the player's mix detail and a save read too): the player's mix
  list counts by `smartPlaylistItemCount`, the mix detail hydrates the listed paths in order and
  counts those it cannot resolve, and a save numbers the listed tracks from zero. For these three
  families the per-family regenerate's reply counts the stored union, a pick only a narrower view
  holds included, so it can differ from the console's count. The families
  fed by plays or hearts (Heavy Rotation, Daily Mix's familiar slice, Forgotten, Recently Played,
  Drive Mix, On Repeat, Time of Day, Finish Line, Favorites) still cut before the gate; they hold
  a gated path only once a client that plays one records a play or a heart, and the app plays and
  declares both formats from 2.3 on, so on a bridge a 2.3 app shares with an older one they can be
  thinned. Each needs a view in its SQL, as `LovedArtistDeepCuts` has. **Apart from each mood
  band's own SQL safety limit, 50,000 rows by path before the views' filters, don't cut these
  families' pools, caps or floors over tracks a view does not take; don't decide what a view is
  sent, what the console lists or counts, or what a saved playlist holds from a stored item of
  theirs but through `SmartPlaylistItem.ServedTo`; don't merge through `buildInEachView` a family
  whose builds do not already follow its family-seeded weekly order; and don't put `views` on the
  wire.** The served-history write (`generate.go:522-533`, called at `:155,203`) and a per-family
  regenerate's count (`generate.go:194,228`) use the full generated selection by design, picks held
  only by narrower views included. Tests:
  `TestFromArtistsYouLoveIsBuiltForEachViewFromTheTracksItTakes`,
  `TestLiftOffIsBuiltForEachViewFromTheTracksItTakes`,
  `TestThePoolLimitCasesWavPackFileFallsInsideAPoolOfNine`,
  `TestTheConsoleShowsAFamilyBuiltForEachViewAsServedToEveryFormat`.
- **A mix fed by history chooses among served tracks (a row in `tracks`, no suppressed duplicate)
  before its limit; the cut for a client's formats still comes after it** (2026-12-27, backlog
  B1803). `playback_history` keeps a path until the retention setting removes its plays, by default
  for good: also after its file was renamed, moved or deleted, or after a change of the library
  folders gave every track a new path. The queries a mix takes its paths from counted such a path
  toward their `LIMIT`, the lookup after them dropped it, and nothing refilled the place. Forgotten
  Favorites reads the 50 most played of the old favourites with no lower bound in time: once more
  than 40 of them were gone it was not made, however many live ones qualified. Daily Mix could lose
  its 100 familiar places to the old paths for weeks after a change of the library folders. Heavy
  Rotation's floor loop counted paths that are gone, and could stop at three plays where one play
  as the floor would have filled the mix.
  **The condition.** `servedHistoryPathSQL` is an `EXISTS` over `tracks t` with
  `t.path = h.path AND t.dupe_suppressed = 0`, the two facts `trackFeatureSelect` asks for. Five
  queries ask it before their `LIMIT`: `PlayStatsInWindow` (Heavy Rotation, Daily Mix's familiar
  part), `PlayStatsForgotten`, `RecentDistinctPlays`, `PlayStatsByInterfaceInWindow` (Drive Mix)
  and `OnRepeatCandidates`. Each asks it once for each path, through the primary key of `tracks`: in
  the `HAVING` of the grouped query, after its play counts, or in the `WHERE` around it. The outer
  rows are `h` in all five, because a bare `path` inside the `EXISTS` is `t.path` and lets every
  path through. `PlayStatsInWindow` asks for no play count at `minPlays` 0 and 1, and asks the
  condition there too. No limit, floor, window or order moved.
  **Where it is not asked.** `PlayCountsByHourPath` has no `LIMIT`, and `buildTimeOfDay` looks a
  path up before the path takes one of its hour's places, so one that is gone takes none; its plays
  still count toward the two play floors. `AllPlayedPaths` only takes tracks out of Daily Mix's
  discovery part. `OrderedPlayEvents` measures how long the user listens, and a play of a deleted
  track is a play. `LovedArtistDeepCuts` joins `tracks` itself. `TopTracks`, the console's list of
  the most played, is no mix and keeps a deleted track on purpose. The drop after the lookup
  (`TrackFeaturesForPaths`, `itemsFromPaths`) stays as the second guard: for Time of Day's paths,
  and for a track that went between the two reads. It is not a complete one: a favorite whose row
  was read before the track went puts it back into the shared feature map, so that one build can
  still hold it. That is older than this rule, and the next build drops it.
  **Residuals, accepted.** The plays belong to a path. A renamed file's plays stay with its old
  path, its count under the new one starts with whatever that path already has, and nothing carries
  them over; a track that comes back to its old path counts again with the plays still kept.
  Recently Played and Heavy Rotation also feed Finish Line, Auto Mix's first track and the tracks
  the discovery shelves leave out. With their places refilled these get other tracks, and a long
  track let in can end Finish Line's sum before it has three, so that mix can be missing on a day it
  was made before. The families fed by plays are still cut before the client's format gate, as the
  entry above says. **Don't take a mix's paths from a history aggregation that reaches its limit
  without asking `servedHistoryPathSQL`, in every shape of its text; don't ask it for each play, or
  with a bare `path`, which is `t.path` there and lets every path through; and don't count on the
  drop after the lookup, which refills no place.** Tests:
  `TestHistoryQueriesChooseAmongServedTracks`, `TestATrackThatComesBackCountsWithItsKeptPlays`,
  `TestRegenerate_ForgottenFavoritesIsMadeOfTracksStillInTheLibrary`,
  `TestRegenerate_DailyMixIsFamiliarWithTracksStillInTheLibrary`,
  `TestRegenerate_HeavyRotationFloorCountsTracksStillInTheLibrary`.
