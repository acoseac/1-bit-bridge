## 2026-12-05 — B1166: B764's records set right, its parent's two_days, the views test's raw reads

Branch `fix/b1166-smart-mix-lows`, from main d3564b43; B764 is 5e8b5a54, its parent 940cda58.
Commits: e5291872 (the test) and this entry's, which carries the corrected clauses of
`.claude/rules/wire.md` and `.claude/rules/smart-mixes.md`, their long form in
`ops/History-rules-smart-mixes.md` and one sentence of the B764 entry. Every run: go1.27.3,
linux/amd64, `GOPROXY=off`, `GOFLAGS=-tags=ts_omit_webclient,ts_omit_debugeventbus`, an absolute
`TMPDIR` under `.tmp/`, `GOTMPDIR` unset, 8 of 16 CPUs; each prediction was written before its run.

### Item 5: two_days on B764's parent

A clean detached worktree at 940cda58, with B764's test file (`git show
5e8b5a54:internal/api/smartplaylists_views_test.go`) laid over it by the overlay's `Replace` map,
ran `go test -overlay=<file> -count=1 -v ./internal/api -run
'^TestLiftOffIsBuiltForEachViewFromTheTracksItTakes$/^two_days$/^(intact|one_row_removed)$'`. Both
arms' RUN lines came, and every failure was the predicted one, in this order:
- intact, four: `:431` "Lib/06.ape is not among the paths served before day two, read before any
  request"; `:436` "day one: the APE view is sent true without Lib/06.ape; want it sent"; `:447`
  "Lib/06.ape is cached with views <nil>, want [ape]: the one build that holds it"; `:421` "day
  two: both is sent true with 25 items, Lib/06.ape among them true; want 25 items, Lib/06.ape
  among them false".
- one_row_removed, `:471` alone: "the paths served before day two went from 25 to 25, Lib/06.ape
  among the first false; want exactly Lib/06.ape removed"; its day-two check passed.

The same selector at d3564b43, no overlay: both arms passed.

### Item 6: the views test reads each response twice

`feedOf` looked for a views key in a raw decode that nothing held to the typed one, so a raw read
that found no playlist or no item passed over nothing. `wireItemsOf` decodes each response both
ways, stops the test where they hold different numbers of playlists (before any indexing), fails
it where a playlist holds different numbers of items, reports every item carrying a views key,
null included, by view and path, and fails a read whose playlists hold fewer raw items in all than
its caller's minimum, whichever families are sent. `feedOfAtLeast` takes that minimum: only
two_days/intact's day one asks one, at least one item in each of its two reads (both, then the APE
witness); `feedOf`, so every other caller, the Christmas view tests among them, takes an empty feed.

At e5291872, `TestLiftOffIsBuiltForEachViewFromTheTracksItTakes`,
`TestFromArtistsYouLoveIsBuiltForEachViewFromTheTracksItTakes` and the six tests of
`smartplaylists_christmas_views_test.go` passed: 42 PASS lines, no FAIL or SKIP. A logging overlay,
no assertion changed, showed the empty reads: four_artists' nothing and APE, store and oracle, and
legacy after its build (0 playlists, its four FLACs sent before it), the Christmas omissions (the
one-artist cache without albums in every view, each view left below the floor); intact's day-one
reads each held one playlist, liftOff, of 25 items.

Five API controls and one separate citation-guard control (the gate's paragraph). The five, on
e5291872, each predicted in writing, each target replaced exactly once in a scratch
copy laid over the package, run as item 5's command ending `^intact$`. Each RUN line came; after
each, the overlay was deleted, HEAD was e5291872 with the tree clean, and intact passed again.
- The raw `Playlists` tag unmatched: fatal at `:452`, "view both: 0 playlists read as raw JSON, 1
  typed", nothing after it.
- The raw `Items` tag unmatched: `:452` "view both: playlist liftOff holds 0 items read as raw JSON,
  25 typed" and "view both: the playlists hold 0 items read as raw JSON, want at least 1", the same
  two for APE at `:467`, and the first again for day two's both, which asks no minimum.
- The day-one APE read alone handed `{"playlists":[]}` (three lines inserted above it): no fatal,
  `:470` "view APE: the playlists hold 0 items read as raw JSON, want at least 1" and `:471` "day
  one: the APE view is sent false without Lib/06.ape; want it sent".
- `Views []string` tagged `json:"views,omitempty"` on `smartPlaylistItemDTO`, set from the item: 11
  lines at `:467`, one for each item cached naming ape, "view APE: item Lib/06.ape carries views on
  the wire" among them; none for both, whose items name no views.
- That field tagged `json:"views"` and never set: 75 lines, every item of the three reads, both's
  25 first, "view APE: item Lib/06.ape carries views on the wire" among the APE read's 25.

### Items 1 to 3: the records

Each claim was read in the code at d3564b43. Only From Artists You Love, Lift Off and Wind Down
write membership (`internal/smartplaylist/families.go:845-854`,
`internal/smartplaylistgen/generate.go:622-625`): an item names the views whose build holds it
only where the build of a view that takes its path missed it, and has no `views` key otherwise, so
`SmartPlaylistItem.ServedTo` (`internal/manifest/smartplaylist_queries.go:41-60`) sends a fresh
item every such build holds by its path, as it does a cache from before the field. `wire.md` said
every cached item named its views and went only to a view it names; it now says the fresh case.
The console reads three shapes (`internal/admin/handlers_smartplaylists.go:282-326,379-405`): every
flat family but Christmas through `ServedTo(formatgate.All())`, Christmas through the all-formats
`season.Pick` with its floor's answer dropped, Time of Day as distinct paths over 24 hours; the
client picks Christmas for its own view above the floor and unions the current UTC hour and its
two neighbours (`internal/api/smartplaylists.go:62-64,194,210-238,274-278`). The mix list counts
by `smartPlaylistItemCount` and the mix detail hydrates the listed paths in order, counting the
unresolved (`internal/admin/handlers_player_collections.go:268-274,316-342`). A save numbers from
zero (`handlers_smartplaylists.go:198,218-225`). A per-family regenerate counts (`generate.go:194,223`)
what `generatedItemCount` (`generate.go:213-224`) does: the stored union for the three view-built
families, Time of Day's distinct paths across its hourly pools, and for Christmas the candidates kept
per format, up to `season.MaxTracks` (100) each from the ungated, WavPack and APE groups, so up to
300 (`internal/smartplaylist/families.go:709-724`, `internal/smartplaylist/season/pick.go:5-7`),
while the console makes its own all-formats pick of at most 100; generation's own `season.Pick`
only checks that a view clears the floor before the family is written (`families.go:652,684-691`).
The bands are read once each, only with analysis on
(`generate.go:331-341`), each query ordered by path under its own `LIMIT` of 50,000
(`smartplaylist_queries.go:822-824,841-843,853`) before the four views' filters (`families.go:674-676,824-825,929-946`):
"one 50,000-row SQL ceiling" was false in the History file and in the B764 entry, whose sentence
alone changes. The B764 bullet and its long form now say the membership, `ServedTo` and the
per-band limits, with the pool, cap, floor, merge and wire rules as they were.

### Item 4: B764's unmutated checks

The B764 entry was committed (36f1f008, 00:21:27 UTC) before its head's checks ran, so it holds
none of these. That session's output, in its branch's untracked scratch (`.tmp/_b764/r2_head.out`, written
from 00:21:48; `.tmp/_b764/r2_race.out`, ended 00:45), shows each, every run on go1.27.3 with
`-tags ts_omit_webclient,ts_omit_debugeventbus`. `git diff 36f1f008 5e8b5a54` over the 16 files
B764 changed is empty, and 36f1f008's Go files are 2fb3ef68's.
- `go test -count=3 -v -run '^TestTheConsoleShowsAFamilyBuiltForEachViewAsServedToEveryFormat$'
  ./internal/admin/` (`smartmix_console_pick_test.go:63`), linux/amd64 at 36f1f008: exit 0, 3 PASS,
  0 FAIL. linux/arm64, darwin/arm64 and windows/amd64: unverified.
- `go test -race -count=1 -p 8 -timeout 45m ./internal/smartplaylist/... ./internal/smartplaylistgen
  ./internal/manifest ./internal/api ./internal/admin`, linux/amd64 on 2fb3ef68's tree: all ok
  (manifest 1574.4 s, admin 1423.1 s, api 178.6 s, smartplaylistgen 37.4 s). The three other
  platforms: unverified.
- `go vet` of those five, a package a call, linux/amd64, linux/arm64, darwin/arm64 and
  windows/amd64 at 36f1f008: each clean, exit 0 and no output.
- The pinned `gofmt -l` over the 12 Go files B764 touched, at 36f1f008: none listed.
- cmd/bridge's `TestEveryCitedTestNameExists` and `TestNoDocblockNamesAnotherDeclaration`: ok with
  the tests staged (00:16) and with the four records staged (00:20), and both PASS at 36f1f008.
- `make docs-check`: ok with the records staged (00:20:55), and exit 0 at 36f1f008.

### This branch's gate

Staged over e5291872 with every record, 06:34-06:50 UTC: the pinned `gofmt -l` of the test file
listed nothing, `go vet ./...` was clean, `go test -count=1 -timeout 45m ./...` gave 95 ok and no
FAIL (cmd/bridge 791.0 s), and `go test -race -count=1 -timeout 45m ./internal/api` ok (165.2 s);
`make docs-check` and both guards passed then and with this paragraph, the citation guard red on
a ghost name planted here first, bytes restored. Added (`git diff --numstat d3564b43`): test 52,
wire.md 6, smart-mixes.md 9, History 28, B764 entry 3, this one 115.

### Round 2

From 4565e6b0, anchors read there. The clause "don't read a stored item of theirs but through
`SmartPlaylistItem.ServedTo`" also bound the served-history write and a per-family regenerate's
count, which read the full generated selection by design: the bold sentence now names what it
guards (what a view is sent, what the console lists or counts, what a saved playlist holds), and
the long form those two readers. 3b7c5bf0 reports every key of an item that matches `views` in any
letter case, by its spelling. Controls at 3b7c5bf0, predicted in writing and run as the five were (the
overlay deleted, HEAD clean, intact green after each), lines counted by `carries [Vv]iews on the
wire`: an untagged `Views []string` set from the item, 75 lines "carries Views" (both, APE, both, 25
each), "view APE: item Lib/06.ape carries Views on the wire" among them, where e5291872's test passed;
`json:"views,omitempty"` set, 11 APE lines, Lib/06.ape among them, none for both; `json:"views"`
never set, 75 lines, both's 25 first, "view APE: item Lib/06.ape carries views on the wire" among the
APE read's 25.
Staged at 3b7c5bf0 with every record, 07:50-08:06 UTC: the pinned `gofmt -l` of the test file listed
nothing, `go vet ./...` was clean, `go test -count=1 -timeout 45m ./...` gave 95 ok and no FAIL, `go test
-race -count=1 -timeout 45m ./internal/api` ok (166.0 s), docs-check and both guards ok, and again with these lines. Added over 4565e6b0: test 5, smart-mixes.md 3, History 5, B764 entry 1, this entry 28.
