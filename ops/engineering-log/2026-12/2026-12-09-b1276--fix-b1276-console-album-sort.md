## 2026-12-09 — B1276: the console's Albums list keeps the sort the reader chose

### What was reported

A user's report (2026-12-08): the Albums list sorted by Artist, an album opened, and back by the Albums crumb or the
Albums section link, the list was Recently Added again.

The sort was the URL's alone (`renderAlbums`: `params.get("sort") || "recent"`), and the select wrote the choice into
the current history entry's URL and nowhere else. The Albums section link, and the search field's Escape, push a bare
`/albums`, a fresh entry with no sort: that is the path that lost it. The crumb did not, where the album was opened
from the sorted entry: the album's trail recorded that entry's URL, `/albums?sort=artist`, the crumb carried it, and
`crumbBack` went Back to the entry still holding it (the guard checks of
`TestTheAlbumSortIsKeptWhenTheReaderReturns`, green before the fix and after). A crumb names the bare `/albums` only
where the list it left was a bare entry.

### The rule

- The last sort chosen is kept per browser, in local storage under `bridge-player-album-sort` (`keepAlbumSort` in the
  select's change, `keptAlbumSort`), and is the default wherever the URL names no sort, a genre's or a composer's
  albums included. A sort the URL names wins, and reading one stores nothing. A stored value that is none of the four
  sorts (`ALBUM_SORTS`, the one list the select's options are built from) is ignored.
- Per browser, not a console setting: the sort is how this reader looks at the list, in this browser. A setting would
  be the bridge's, shared by every browser and every person using the console, a server write through the settings
  PATCH and a word on the Settings page, none of which the report asked for; local storage gives each browser its own
  default with no server change.
- The URL is not rewritten. The select writes the choice into its own entry's URL as before; nothing writes a kept
  sort into the URL of an entry that named none. The crumb finds its way Back by the href its trail recorded, which
  `crumbBack` compares with the URL the entry is recorded as holding (`recordURL`, as its route begins): a render that
  rewrote a bare `/albums` would part the two, and the crumb would push a new entry at the list's top in place of
  going Back to its place (`TestTheCrumbStillReturnsToAListDrawnUnderAKeptSort` holds the return).
- A list's place names what it was drawn under that its URL does not say (`variant`, which only the albums pass to
  `renderPagedList`: the kept sort, `""` where the URL names the sort or under Recently Added), and the restore
  requires the same. Before it, a bare `/albums` left at row 150 under one kept sort, another sort chosen on a later
  entry, and Back: the href matched, and the place's offset would have been restored into a list in another order. A
  place an older build saved names none and restores only under Recently Added, where every bare `/albums` was
  drawn. Every other list's place is as it was.
- A choice storage refused (site data blocked, or a browser whose private mode refuses storage) is kept for the
  document's life, and is newer than whatever storage still holds: with the write refused and reads working, the
  stale stored value does not come back.
- The quality and "needs" selects reset the same way (their default is the URL's alone); they are left as they are.

### The page model

`list_harness.mjs` gains local storage beside its session storage: a Map of its own, kept across a reload as the
session store is, with a switch that makes `getItem` throw and one that makes `setItem` throw.

### Red first and the controls

At `5d77f5af` (the tests alone), every check as predicted in writing, by name: `TestAKeptSortThatIsNoSortIsIgnored`
passed (a guard); `TestTheAlbumSortIsKeptWhenTheReaderReturns` failed at the section link's request (`["recent"]`),
its select (`"recent"`) and the genre's request, its premises and crumb guard passing;
`TestTheAlbumSortIsKeptAcrossAReload` at its storage premise (empty) and after the reload (`recent`);
`TestASortInTheURLWinsOverTheKeptOne` at its last check alone; `TestTheAlbumSortWhereStorageRefuses` at its fallback
checks, (a) and (b) each asking `recent`, its guards passing;
`TestAPlaceMeasuredUnderOneKeptSortIsNotRestoredUnderAnother` at its request check (`recent`) and its top-row check
(row 150 restored, the href matching); `TestTheCrumbStillReturnsToAListDrawnUnderAKeptSort` at its request check
alone; `TestAPlaceSavedWithNoVariantIsRestoredOnlyUnderRecentlyAdded` at (b), its request and its top row, (a)
passing. The list harness's other 50 tests passed.

At `d94e790c` all 58 tests of `player_output_list_test.go` and their 16 subtests passed under node, none skipped.
Seven controls on it, each predicted in writing first, each on a branch of its own, all as predicted, check by check:
C1 (the select keeps nothing) failed seven of the eight, all but `TestAKeptSortThatIsNoSortIsIgnored`, the storage
case at (a) (`recent`) and at (b) (`artist`, the stale stored value); C2 (`renderAlbums` reads no kept sort) the
same seven, the reload case at its verdict alone and (b) asking `recent`; C3 (the stored value unvalidated)
`TestAKeptSortThatIsNoSortIsIgnored` alone (`nonsense`); C4 (the restore check without the variant)
`TestAPlaceMeasuredUnderOneKeptSortIsNotRestoredUnderAnother` (Title's row 150 at the top) and
`TestAPlaceSavedWithNoVariantIsRestoredOnlyUnderRecentlyAdded` at (b), each at its top-row check;
C5 (the kept sort before the URL's) `TestASortInTheURLWinsOverTheKeptOne` at its first two checks; C6 (Recently
Added with a variant of its own) `TestAPlaceSavedWithNoVariantIsRestoredOnlyUnderRecentlyAdded` at (a); C7 (storage
read before the choice it refused) `TestTheAlbumSortWhereStorageRefuses` at (b) (`artist`).

### The rules file's budget

`admin-console.md` stood at 99,724 bytes of 100,000. First, in a commit of its own, the Player page writes' entry
(B601) moved its long form to `ops/History-rules-admin-console.md` (`move_entry.py --line 641`; `verify_moves.py`:
PASS). Its pointer keeps the entry's whole rule, its title, and its one Don't sentence. The five entries `--largest`
lists first cannot move into a pointer, and the `/api/stats` entry's pointer would have left two bolded rules behind.
