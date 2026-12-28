## 2026-12-28 — B1821: a compilation from another media server keeps its performers

An owner adds a network media server to the bridge, and it holds a compilation. The server names both artists of every
track: the performer, and "Various Artists" for the album. After the import every track said "Various Artists". From a
server that sends the album's artist first it went the other way: the tracks kept their performers, and the album fell
apart into one for each of them. The rule is in `.claude/rules/dlna-upnp.md`, after the entry on filling artist and
album from the container path, and the reasoning in its long form, `ops/History-rules-dlna-upnp.md`.

### On 096be1f7, which this builds on

- An item may name its artists in several `<upnp:artist>` elements, and only their `role` says which of them is the
  album's. `didlItem.Artist` was one string. Go's XML decoder writes each of the elements into it in turn, so the last
  one stayed, whatever its role.
- `buildTrackAndRouting` wrote that one name into the track's artist and into the album's.
- The bridge's own MediaServer sends the performer first and the album's artist after it, so a bridge that reads another
  bridge showed the fault.

### Settled

- **The roles are read once, where a page is parsed** (`pickArtists`, in `parseDIDL`), and both credits go from there to
  the row.
- **The track's artist** is the names without a role; where there are none, the `Performer`s; and where there are none
  of those either, the last name of a role we don't know, as before. **The album's** is the `AlbumArtist`s. One stands
  in for the other only where the server sent none.
- **Several names of one credit** are joined with `"; "` in the server's order, as the several artists of a file are,
  and the album is grouped by the first of them ("Various Artists" is taken whole). An exact repeat is dropped within
  one credit only: a name may stand in both.
- **No name is split** at a comma or a semicolon, none is taken from `dc:creator`, and no compilation is guessed from a
  name.
- **A library imported before this repairs itself.** The walk compares both fields with the stored row, and the update
  IDs are kept in memory, so the first walk after the update is not skipped and writes the rows whose credits differ.
  There is no migration, and no new scanner or extractor version.
- **Two effects of that are accepted.** A row that is written again is queued for enrichment and loses what
  enrichment had found, the cover and the MusicBrainz IDs, until it is found again, or for good where enrichment is
  switched off or finds no match. And where the artist an album is grouped by changes, it is another album to the app,
  so a heart on it no longer resolves. An album that only gains names after its first keeps its heart.
- **Not in this change:** several genres, creators or cover addresses in one item, of which the last still wins; and a
  server that sends two artists without a role, one of them the album's. Such a track now has both names, where it had
  the last.

### Tests

Five tests are new, and no older one was edited. A first commit holds them beside the two new fields, still empty, so
what was red there was red by a wrong name. On 096be1f7's code:

- `TestParseDIDL_ReadsBothArtistCreditsByRole` was red in 21 of its 25 cases (one of them, a `Performer` in another
  letter case before an unknown role, came in review: without it, a parser that misses that spelling stays green).
  Green were a `Performer` before a name without a role, several unknown roles, an unknown role alone, and no artist at
  all.
- `TestParseDIDL_ReadsBackTheCreditsOurServerWrites`, an item the bridge's own builder writes, was red.
- `TestIngester_Run_ACompilationKeepsItsPerformersAndItsAlbum`, two tracks by two people through a whole walk into a
  real store, was red in both orders of the elements.
- `TestIngester_Run_TheNextWalkRepairsARowWithOneCreditInBothFields` was red. It puts the damage into two stored rows by
  hand, gives all three a cover, and walks again as the bridge does after its update: the two are repaired, queued for
  enrichment and without their covers, the third is as it was, a delta names the two and no deletion, and the walk after
  that writes no track. The server gives the same update ID before and after that update, so the repair needs the new
  start: the same ingester skips such a walk.
- `TestIngester_Run_OneArtistIsTheAlbumsToo` was green, and holds what has to stay.

### Controls

Seven, each one change to the committed code, the files put back after it. Their red cases were written down by name
before the first of them ran, and each ran every test of `internal/upnp` and `internal/upnpingest`. The predicted ones
were red, each time, and no other:

- the last artist taken for the track's, whatever its role and even when it is empty: 16 parser cases (17 with the one
  that came in review), the item from our own builder, the compilation with the performer first, and the old library;
- a `Performer` ahead of a name without a role: the two parser cases with both, and the one with a role of spaces;
- the album's artist left out of the walker's record: the compilation in both orders, and the old library;
- the track's artist written into both fields, as before: the same three;
- the album's artist not compared in `walkFieldsEqual`: the old library, by the row that had the performer in both
  fields, and the older test `TestWalkFieldsEqual_ChangedFieldsDetected`;
- one set of seen names for both credits: the parser case with a name in both;
- the album's artist left empty where the server names none, for `fillFromContainerPath` to fill:
  `TestIngester_Run_OneArtistIsTheAlbumsToo`.

### Not seen

No media server was asked: the pages are the tests' own. How many rows of a real library change was not counted. No test
was run on macOS or Windows.

### Checks

On go1.27.5, linux/amd64, with the release tags:

- with `-race`, every test of `internal/upnp` (180 pass with their cases), `internal/upnpingest` (91), `internal/dlna`
  (1,076; 2 skip, for want of a volume that folds case and of a network namespace the test may set up), `internal/dupes`
  (82) and `internal/librarycat` (93);
- with `-race`, the tests of the `cmd/bridge` files that use the two changed packages (119 pass), the only other package
  that does;
- the five new tests ten times over, with `-race`;
- `go vet ./...`, `go vet ./internal/...` for Windows, gofmt and `make docs-check`, all clean.

`make test` and `make build-all` were not run.
