## 2026-12-27 — B1930: an artist's portrait is taken by the artist's name

The rule is in `ops/History-rules-enrichment.md`, under "A portrait is taken by the artist's name".

### On 0e939a3f, which this builds on

Deezer answers a portrait search with up to five artists, and `pickDeezerArtist` took one of them whenever there was
one: an equal name first, then a result whose name held the artist's or was held by it, letter by letter, then the
first, whatever its name. The photograph was stored under the artist's MBID and shown as that artist. Asked of that
code:

- letter by letter, "Air" took "Chairlift" and "Chairlift" took "Air", "John Coltrane" took "John Coltrane Quartet"
  and the other way round, and any artist took a result with no name, since every name holds the empty one;
- by its place, "Nirvana" took "Foo Fighters", "London Symphony Chorus" took "London Symphony Orchestra", and "Кино"
  took "Kino";
- by its place too, an unrelated first result was taken while the artist stood second, where the two spellings of the
  name differ in an accent, an "&" or an apostrophe: "Björk" and "Bjork", "Simon & Garfunkel" and "Simon and
  Garfunkel".

### Settled

- **The passes that accept a MusicBrainz artist by name accept a Deezer one.** They moved out of `pickBestArtist`,
  unchanged, into `indexOfArtist`, which both pickers ask: equal in any letter case, equal once folded, equal then
  without a leading article, each over the whole list before the next. `pickBestArtist` keeps its fourth pass, by
  MusicBrainz's score. Deezer sends no score, so its picker has none.
- **Not word by word.** `acceptFolded` takes "John Coltrane Quartet" for "John Coltrane", and a yes from
  `MayBeOneArtist` is a doubt, not a match.
- **A blank name is refused in the Deezer picker**, not in the shared passes, so that `pickBestArtist` answers a blank
  name as it did. With it refused, no name asked for matches a result that has none.
- **The result taken is the answer, with or without a picture.** One without ends the name's lookup, as it did before.
- **A refused result ends the lookup of that one name** (B761), which only Retry missing reopens. The artist's other
  name, the fingerprint's, is searched then, where another artist's picture used to settle both.
- **Accepted: names that compare equal pass for one another.** Two artists of exactly one name share a portrait,
  "Peter, Paul" can take "Peter Paul", and "A-ha" can take "Ha" where the right name is not among the results, since
  the last pass reads "A" as an article. That is rare, and without that pass "The Carpenters" would not find
  "Carpenters".
- **Accepted: an artist Deezer lists with the initials written out ("Johann Sebastian Bach" for "J.S. Bach"), in
  another alphabet or in translation gets no portrait**, also where the old picker had the right one by the result's
  place. No portrait is better than another artist's.
- **Nothing stored changes.** The bridge never kept the name Deezer answered with, so it cannot tell a wrong portrait
  from a right one, and the portraits it holds stay. There is no migration, no cache change and no new command.

### Tests and controls

Red against 0e939a3f, the rule that took each result read from that code as it ran:

- `TestDeezerSearchArtistRefusesAnotherName` in all 16 cases, ten taken letter by letter and six by their place;
- `TestDeezerSearchArtistTakesTheArtistsName` in four of its nine, by place: the accent, the "&" and the two
  apostrophes;
- `TestDeezerSearchArtistTriesTheStricterNameFirst` in one of its seven: "The Björk" took "Björk", letter by letter,
  with "The Bjork" behind it;
- `TestPickDeezerArtistTakesNothingForABlankName`, by all three rules;
- from the search to the files in the cache, by place: `TestAPortraitIsTakenByTheArtistsName` where the search finds
  another artist alone, and `TestAPortraitIsTakenByTheArtistsSecondName` in both cases.

The other cases were green before too, so they hold what must stay.

Three edits to what was there, green before and after. The switch tests' Deezer answered "Artist" to a search for
"Recovered", which the new rule refuses: it now answers with the name it was asked for.
`TestResolveArtistFetchesPortraitByCanonicalName` and
`TestFetchRecoveredArtistImageSkipsWhenTheMBIDIsNotTheFingerprints` gave their pictures an address with no scheme, so
no picture was ever fetched there: they now look at the picture fetched and the files stored, and the first has an
artist named as the raw tag is beside the right one. `pickBestArtist`'s own tests did not change.

Eleven controls, each one change to the committed files, were red exactly where predicted beforehand. They ran as
`go test` overlays on a copy, each over all of `internal/enrich`'s tests:

- the first result where nothing fits: all 16 refusals and the three whole-way cases;
- `acceptFolded` in place of the equal fold: the two Coltranes, the orchestra's brass, the band's guest and "The
  Björk";
- the folded passes run for a name that folds to nothing: "???" for "!!!", and MusicBrainz's own case;
- the article pass before the folded one: "The Björk" alone. No MusicBrainz case holds that order, so this one holds
  it for both pickers;
- the equal-name pass left out: "!!!", "Björk" behind "Bjork", and two of MusicBrainz's;
- the article pass left out: the Carpenters and the Oscar Peterson Trio in both pickers' tests;
- the raw tag sent in place of the canonical name: `TestResolveArtistFetchesPortraitByCanonicalName`, at the search,
  the picture and the files stored, `TestArtistImageQueryName`, `TestArtistCacheHitUsesCanonicalNameForDeezer`, and
  the tests of the retry accounts, whose tags and names differ in letter case;
- letter by letter put back behind the passes: the ten refusals above;
- no blank guard, a result with no picture passed over, and each pass taking its last match instead of its first: the
  cases written for each.

`pickBestArtist` was compared with its copy at 0e939a3f, by a test that was not kept: over 1,922,544 lists of one and
two candidates from 78 awkward names, and 600,000 random lists, no answer differs. With the article pass moved first,
400 and 5,742 differ.

Not measured: how many portraits of a real library this changes. No request was made to Deezer.
