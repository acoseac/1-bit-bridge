# Long form of `.claude/rules/smart-mixes.md`

> Written on 2026-12-05 for `.claude/rules/smart-mixes.md`, which keeps the entry below as one bullet (its bold title plus its own "Don't…" sentences, ending `→ History-rules-smart-mixes.md`). **The entry is still binding.** This file keeps its reasoning, its accepted residuals and its tests. Change the entry here and its bullet in the rules file in the same commit. The `##` below names the rules-file section the entry belongs to.

## Smart mixes

- **From Artists You Love, Lift Off and Wind Down are built once for each of the four views a
  client can declare, from the tracks that view takes, and stored as one list whose items name the
  views they are sent to** (2026-12-05, backlog B764). The client format gate ran at the response,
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
  and renumbers the rest, so a view whose own build is below the floor is sent no family; the
  console shows every family but Christmas as a client that declares every format is sent it
  (`ServedTo(formatgate.All())`). **Legacy items.** A cache from before the field names no views
  and is served by path, as before, until the next regeneration: a deep-cut cache of four FLACs
  and eight WavPack files sends the zero view its four FLACs, below the floor of 9, until then.
  **The oracle.** The request tests compare each view with a store holding only the tracks that
  view takes. That equality is these fixtures', every play of a FLAC each view takes: plays of a
  file a view does not take can love an artist for that view, which a filtered store cannot.
  **Residuals, accepted.** Every stored pick, one only a narrower view's build holds among them,
  enters the one shared seven-day served history (`recordDiscoveryServed`), so a narrow view's
  pick can keep a track from a wider view the next day though the wider view was never sent it;
  one relaxing view marks the family relaxed, logs the slug, and can stamp its picks again each
  day. The mood pools share one 50,000-row SQL ceiling. `energy` and `modalRateHz` describe the
  union. The deep-cut query runs four times a build. The console keeps the stored positions, which
  a save reassigns, and lists the all-formats selection, while the per-family regenerate's reply
  counts the stored union, so a pick only a narrower view holds makes the two differ. The families
  fed by plays or hearts (Heavy Rotation, Daily Mix's familiar slice, Forgotten, Recently Played,
  Drive Mix, On Repeat, Time of Day, Finish Line, Favorites) still cut before the gate; they hold
  a gated path only once a client that plays one records a play or a heart, and the app plays and
  declares both formats from 2.3 on, so on a bridge a 2.3 app shares with an older one they can be
  thinned. Each needs a view in its SQL, as `LovedArtistDeepCuts` has. **Apart from the mood
  bands' SQL safety limit, don't cut these families' pools, caps or floors over tracks a view does
  not take; don't read a stored item of theirs by its path alone; don't merge through
  `buildInEachView` a family whose builds do not already follow its family-seeded weekly order;
  and don't put `views` on the wire.** Tests:
  `TestFromArtistsYouLoveIsBuiltForEachViewFromTheTracksItTakes`,
  `TestLiftOffIsBuiltForEachViewFromTheTracksItTakes`,
  `TestThePoolLimitCasesWavPackFileFallsInsideAPoolOfNine`,
  `TestTheConsoleShowsAFamilyBuiltForEachViewAsServedToEveryFormat`.
