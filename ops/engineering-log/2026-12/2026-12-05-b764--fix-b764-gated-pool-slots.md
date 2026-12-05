## 2026-12-05 — B764: From Artists You Love, Lift Off and Wind Down built for each client's formats

Branch `fix/b764-gated-pool-slots`, from main 25a1c970. Commits: cb339316 (the tests, red at the
base), 0b8b2e53 (the fix), 2fb3ef68 (the tests' second pass) and this entry's, with the bullet and
B451's corrected clause in `.claude/rules/smart-mixes.md`, its long form in
`ops/History-rules-smart-mixes.md`, and `wire.md`'s clause and tests. Each prediction preceded its
run; every run: this host, go1.27.3 on linux/amd64, the Makefile's tags, `TMPDIR` under `.tmp/`.

### The defect

The client format gate ran at the response, after every cap: the flat branch of
`buildSmartPlaylistDTO` kept the stored items a view takes (`internal/api/smartplaylists.go`
220-225 at 25a1c970) and dropped a family only when that emptied it (226-228); Christmas alone was
picked for each view (206-218). From Artists You Love: an artist is loved by plays of any of its
tracks (`internal/manifest/smartplaylist_queries.go` 735-745), its pool is every unplayed track by
it with no format term (752-761), and its three an artist (762-772), pool of 200 (773-774), 20
shown (`internal/smartplaylist/families.go` 809-833) and floor of 9 (816-822) all counted gated
rows. Lift Off and Wind Down, with analysis on, read tag BPM and ReplayGain ahead of analysis
(smartplaylist_queries.go 562-576, 794-826), which a WavPack or Monkey's Audio file carries from
its APEv2 tags (`internal/manifest/extractors_wavpack_ape.go` 300-315), so their pool floor, 25
shown and floor of 15 (families.go 855-877) counted gated tracks too. A client that declares
nothing, every app before 2.3, was sent fewer tracks than its own qualify for, a family below its
floor, or none.

### The change

`LovedArtistDeepCuts` takes the view and makes both cuts over its tracks (`formatViewSQLT` in the
eligible set, its binds after the week seed's); the regenerator reads it once for each of
`smartplaylist.ClientViews()`. `buildInEachView` builds the deep cuts (by the week seed) and each
mood band (by its own seed) once for each view, from the view's pool less what it does not take,
each build's code unchanged, and merges the builds by path in the order `shufflePathsByWeek` gives
for the family's seed, each item naming the views whose build holds it (`Views`, nil where that is
every view that takes its path). The response keeps an item where `SmartPlaylistItem.ServedTo` says
so; the console shows such a family as a client that declares every format is sent it. Which
artists are loved stays shared by every view: plays are joined against the whole library first.

### First, the fix and its controls

The red first at cb339316 (the base's code): twelve_artists/nothing was sent 1 item of its 12,
/WavPack 10 and /APE 11 of 20; four_artists/nothing and /APE the four FLACs, where none is due;
pool_limit/nothing 8 FLACs of 9; legacy still four FLACs after the build; Lift Off's nothing 7 of
16, WavPack 17 and APE 15 of 25; two_days: Lib/06.ape not recorded on day one and sent to both on
day two; the console case counted and listed 4 of 2. Every predicted green passed, the six
Christmas view tests among them, through the moved feed. The oracles' sums were captured in that
run, from the oracles' answers at the base's code, and frozen.

Controls at 0b8b2e53, each an overlay. C1 (the view's SQL term and its two binds removed) and C7
(the term moved outside the limited query, its order kept): twelve_artists/nothing (not sent),
/WavPack (20 items, 16 of them the oracle's), /APE (17 items) and pool_limit/nothing (not sent).
C2 (the deep-cut build handed formatgate.All()): twelve_artists nothing, WavPack and APE,
four_artists nothing and APE, pool_limit/nothing and legacy. C3 (each band's build handed
formatgate.All()): Lift Off's nothing, WavPack, APE and two_days. C4 (the response by path alone):
twelve_artists WavPack, APE and both, four_artists nothing and APE, Lift Off's WavPack, APE and
both, legacy (after the build only) and two_days. C5 (the console by path): its new case. C6 (views
on every item): both no_gated_file cases. C9 (only formatgate.All()'s picks recorded): two_days.
C8 (the merged order reversed before renumbering) did not come out as written: pool_limit failed
at the precondition it then had, which read the week's order through `smartplaylist.Generate`,
so through the very merge C8 reversed, and pool_limit/nothing never ran. The work stopped there.
A diagnostic, C8 with that one call removed, then went red as written, pool_limit/nothing by its
frozen sum.

### Then, the proof (2fb3ef68)

The premise is a test of its own, `TestThePoolLimitCasesWavPackFileFallsInsideAPoolOfNine`, in
internal/smartplaylist over `shufflePathsByWeek` alone: Lib/79.wv's index in the week's order of
itself and Lib/00.flac to Lib/08.flac must be 0 to 8, inside a pool of nine. two_days has two arms
over identical fresh day-one stores (16 FLACs, 40 of each gated format). intact asks the served
table at day two's timestamp before any request, then requires 25 items for both on each day,
Lib/06.ape absent for both and sent to the APE view on day one, its cached item naming [ape], and
Lib/06.ape kept from both on day two. one_row_removed replaces Lift Off's day-one row with its
paths but Lib/06.ape (`ReplaceSmartPlaylistServedToday` at the original instant), requires the
served set to have lost exactly that path, and requires both's 25 on day two to hold it. Every
feed read fails on an item carrying a views key. wind_down/nothing holds Wind Down's band, seed
and kind to their own frozen order (16 FLACs at 80 BPM and -4 dB beside 20 of each gated format).
The header bounds the oracle's claim to these fixtures, whose every play is of a FLAC.

Results, each as written beforehand:
- The head unmutated: every case passed, 26 in internal/api, and the premise.
- The base's oracles: a clean detached checkout of 25a1c970 with the new API test file alone
  overlaid, four anchored selections (the eight twelve_artists and four_artists views,
  pool_limit/nothing, Lift Off's four views, wind_down/nothing). All 14 ran and no "the oracle is
  sent" line came, so every frozen sum is the base's own answer. Red, each by "want the oracle's"
  alone: twelve_artists nothing (1 of 12), WavPack (10), APE (11); four_artists nothing and APE (4
  FLACs, want none); pool_limit/nothing (8 of 9); Lift Off's nothing (7 of 16), WavPack (17), APE
  (15); wind_down/nothing (9 FLACs of 16). Green: twelve_artists/both, four_artists WavPack and
  both, Lift Off's both.
- The premise on that checkout, its file alone overlaid: passed; with its lookup changed to a path
  not in the list, it failed, "Lib/79.wv is at -1 of the week's order".
- C8 on 2fb3ef68: the premise passed, and pool_limit/nothing failed by "the oracle is sent true
  with 9 items of sum 255b0eec…", the nine FLACs reversed, view and oracle alike.
- C1 on 2fb3ef68: the premise and the oracle's sum passed, and pool_limit/nothing failed by "sent
  false with 0 items []; want the oracle's, sent true with 9 items".
- Wind Down handed Lift Off's seed offset: wind_down/nothing failed by its oracle's sum alone (the
  16 FLACs in Lift Off's order, sum 98a61f16…), and Lift Off's four views passed.
- two_days on production code: both arms passed. Under C9, intact failed with exactly "Lib/06.ape
  is not among the paths served before day two, read before any request" and "day two: both is
  sent true with 25 items, Lib/06.ape among them true", its day-one checks holding;
  one_row_removed with exactly "the paths served before day two went from 25 to 25, Lib/06.ape
  among the first false", its day two sending both Lib/06.ape.

### Residuals, accepted

Every stored pick, one only a narrower view's build holds among them, enters the one shared
seven-day served history, so a narrow view's pick can keep a track from a wider view the next day
though the wider view was never sent it (two_days is that case); one relaxing view marks the family
relaxed, logs the slug and can stamp its picks again each day. Each mood band's query, read only
with analysis on, orders by path and binds its own LIMIT of 50,000 rows before the four views'
filters. `energy` and `modalRateHz` describe the union. The deep-cut query runs four times a
build. The console keeps the stored positions, which a save reassigns, and counts and lists the
all-formats selection of these three families, while the per-family regenerate's reply counts the stored union: a pick only
a narrower view holds makes the two differ. The families fed by plays or hearts (Heavy Rotation,
Daily Mix's familiar slice, Forgotten, Recently Played, Drive Mix, On Repeat, Time of Day, Finish
Line, Favorites) still cut before the gate: they hold a gated path only once a client that plays
one records a play or a heart, which the app does from 2.3 on, so on a bridge a 2.3 app shares
with an older one they can be thinned. Each needs a view in its SQL, and a family whose builds are
not in its seeded weekly order a merge of its own.
