## 2026-12-27 — B1838, B1841 and B1845: three faults of the console's library and web player

Three faults that share no code, one commit each. What the console takes for a rendition's id is in
`.claude/rules/admin-console.md` and `.claude/rules/direct-media.md`.

### On 98c8d3f1, which this builds on

- **B1838: after an upload, a delete or a restore the web player showed the old library for up to five minutes.** It
  reads a cached catalog, which is rebuilt at once only when its epoch moves, and only a full scan moved it. A deleted
  album stayed on the page and its tracks answered 404.
- **B1841: a folder whose name begins or ends with a space opened its neighbour.** With `Live` and `Live ` in one
  place the page of `Live ` showed `Live`, and Generate and Delete renditions acted on `Live`. The console and `/v1`
  trimmed the path they were sent, while the index keeps a name as it stands.
- **B1845: a DSD track's CarPlay copy always answered 400 in the web player**, unless direct media was on.
  `pickPlayableVariant` offers `optimized-dsd-v2-44100-16` before any other rendition, and the console's pattern for an
  id refused that form, also where a playable `pcm-` copy stood beside it.

### Settled

- **The epoch moves once a delete's rows are retired, and after each folder the console scans, before the next one's
  scan begins.** It moves whatever the scan answered: a row a scan removed is not in its count, and a scan that failed
  or was cancelled may have changed rows first. The same holds for a retirement that answers an error. A move costs
  nothing until somebody reads the catalog. The folder scans the file watcher starts move nothing, as before.
- **A catalog whose build began before a move is never kept as the current one.** `rebuildCatalog` reads the epoch
  before it builds, and stores the result under that number and only while the epoch has not moved. A read that joins
  a build under way may still get that build's older list once.
- **No library path is trimmed**: not in the console's browse, projection, Generate, Delete and retry, nor in `/v1`'s
  two submits and its delete. `POST /v1/history/batch` still trims a played path's ends. The trims of a kind, a key,
  an id or a slug stay, and so does that of the renditions' folder, which an operator types on a settings page.
- **Blanks alone name a folder called so, never the whole library.** Only an empty path, or one of slashes and single
  dots alone, keeps what it means at each route.
- **A path that names something and still cleans to the root is refused**, like one that leaves the library: `" /.."`,
  which without the trim would have become the whole library, and `foo/..` with it. `foo/../bar` is still `bar`.
- **On Windows `/v1`'s submit of one track or folder answers blanks alone as a folder that is not there.** Windows
  drops the blanks and dots a path ends in, so the resolver would hand back the library root there, and the submit
  walks what it is handed. This is from Windows' documented path rules, not from a run.
- **`--path` of `bridge enrichment misses` and `retry` forgives no pasted space any more.** It is the one place where a
  person types such a path. With no bridge running the two commands never trimmed it, and a trim would pick the
  neighbour again.
- **The console's pattern takes `optimized-dsd-` and no other new form.** The rule that it refuses this id while direct
  media is off held the old answers still while direct media was built, and gave no reason of its own. What stays: the
  console takes `/v1/media-url`'s wide alphabet with direct media on alone, and a hosted bridge whose library is held
  refuses the copy as it refuses the original (elsewhere direct media serves every local rendition, as before). The id
  is still only a key of that track's rows, and the file must lie in the renditions' folder.

### Tests and controls

Fourteen tests are new. Against 98c8d3f1's code all 15 cases of B1838 were red, 24 of B1841's 40 and 6 of B1845's 9; the
others hold what has to keep working.

- B1838's changes go through their routes, and the epoch is read as each folder's scan begins, at the scanner's own
  barrier. Today's store retires in one transaction and cannot remove rows and then answer an error, so
  `TestARetirementThatFailsStillMovesTheCatalog` removes the row first and then lets the retirement fail.
- `TestADeleteOfRenditionsTakesTheFolderItNamesAlone` asks both delete routes over four tracks whose folders' names
  differ in spaces alone, each with a rendition of its own, and looks at the rows and the files after it. Those folders
  are in the index alone and the renditions' files have plain names, so all its cases run on Windows too. The test that
  makes such folders on disk is `TestASubmitWalksTheFolderItNamesAlone`, which is skipped on Windows, where no folder's
  name can end in a space.
- `TestTheCompactCopyTheConsoleOffersPlays` takes the address the track's row gives and asks it for the bytes, whole and
  in part, with direct media off, on, and under the hosted switch alone.
- Two cases of the console's golden for its byte routes, the compact tier's id asked of a track without that rendition,
  go from 400 to 404. Its own test wrote it, and nothing else in it changed.

Sixteen controls, each one change to a committed file, were red where predicted and in no other test of their part:

- the move after the retirement out: the album still listed before its folder's scan, and after a retirement that failed;
- the move after a scan out, of a delete and a restore or of an upload, and one move at the end of the batch in place of
  one a folder: the restore, the upload, and the epoch read as the second scan begins;
- each of the seven trims back, alone: the folders with outer blanks, and the neighbour's rendition gone;
- the new refusal out of the console or out of `/v1`'s batch: `" /.."` and `foo/..` ask for the whole library;
- the pattern's new part out: the copy's four cases without direct media, the hosted test in both packages, the golden;
- the pattern taking `-dsd` after any kind, or the wide alphabet in every setting: the ids that still answer 400.

A seventeenth, the guard for Windows out, stays green on Linux, where no path can reach it.
`TestASubmitOfBlanksAloneIsNeverTheWholeLibrary` runs on Windows too, in CI.
