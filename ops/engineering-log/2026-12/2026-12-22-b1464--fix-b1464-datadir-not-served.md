## 2026-12-22 — B1464: the bridge's own data directory is never served as library content

Branch `fix/b1464-datadir-not-served`, from main c6043b64. ba95bc91 to f5688d40 are a first design,
which 0635f3d2 replaces ("Why the disk is asked in so few places"). 4d93ed3b holds the tests written
before it, 395fa0ae and 32bc28c7 two more, and 2086c994 an upload's reason and a cheaper check by
name. 00d77c25 holds the tests of three corrections: 7c3acc61, the stored lyrics of a folder not
listed whole; 9192f780, an upload its first check refuses; 071e9a3b, the case of names on macOS.
304ab7f6 prepares them and changes no behaviour; 2ad5c218 and 2266cb20 complete the first of them.
This record's commits change no code.

### The change

The bridge allows its data directory inside a library root, or as one, with the layout's warning
alone (B884), and it served what lay there as library content. One type now knows the data
directory, `fsutil.DataDir`, and answers two questions about a path.

**By name, everywhere, with no disk.** `Names(root, path)` compares cleaned absolute spellings, case
folded on Windows, and on macOS unless the folder that holds the data directory tells names apart by
case. That folder is asked once (`FoldingIn`), when the directory's identity is read, and case folds
where it cannot tell. `Names` itself cannot fail and cannot wait. What names library content asks
it: the Resolver's `Resolve`, `SplitRoot` and `ResolveChecked`; a listing, the multi-root top level
and a root's own stat; both scan walks, `ScanSubtree` and the listing the library-content readings
share (`listingContent`); the watcher and its budget count; an upload's destinations. The root a
path was reached through decides for a root strictly inside the data directory, which is served by
its own name and refused, with the rest, through the root around it. So no list of such roots is
kept, nothing is built again when the roots change, and the setters stay infallible.

**By identity, only where a file is about to be read or written.** `Check(path, roots)` resolves the
path's links and walks up from there, comparing each folder with the data directory's identity
(`os.SameFile`), to the data directory, to a root or to the volume's top. That catches another
spelling: a link or a junction into the data directory, a root or a data directory configured
through a link, a short name, a trailing dot, another case. It is asked by `ResolveChecked`, after
its stat; by the loopback track route and the player's open, each before the open and after it; by
the DLNA file route for a source, never for a rendition, which the bridge opens by the path it
stored; by an upload's create and commit, staging included, and by each file just before its rename,
each only once the check asked before it has passed (the root guard, the destination's place in its
root); and for a companion file that is itself a link. A lookup that fails is returned as its own
error, never as inside or outside, so each route answers it as it answers any stat that fails. Serve
and `bridge scan` read the identity once, right after the library index is open, and do not start
without it, in a line that names the setting (`dataDir`) and no path; `bridge analyze` and the
transcode commands, which only read the index, give the name alone.

A path in the data directory answers as one that is not there. `/v1/list`, `/v1/stat`, `/v1/read` (a
Range too) and `/v1/download` answer 404 `not_found`, so `PROTOCOL.md` does not change; the loopback
track route the same; the DLNA file route 404; the player `outside_library`. A console upload that
would land there is refused whole, 404 `not_found`, before anything is written, and a destination
that moves there before its rename fails that file alone. A rendition stored in the data directory
is served as before.

The scan passes the data directory over and does not count it as content seen, so a root emptied of
all but the data directory keeps its rows as an emptied mount point does. A row an earlier scan took
from there goes by the ordinary missing count at a scan that starts above it; `ScanSubtree` of a
folder in it returns before it reads or counts a row. There is no migration. The watcher watches
nothing in it, and a root that is the data directory is taken out before the roots are watched, so
nothing says it failed. A track takes no lyrics, cover or correction file from it: a companion file
that is a link there is left out. A row that took one from there is read again at the next scan by
the companion checks of an unchanged track; `ExtractorVersion` is not bumped.

Where the lookup of such a link fails the folder reads as not listed whole, and a name missing from
that listing says nothing about the file: a row keeps the lyrics, the cover and the correction file
it took, and a later scan looks again. The lyrics row stays even where the scan reads the track
again for another reason (its audio file changed, an older extractor wrote its row, its cached cover
is gone): the extraction notes that the folder was not listed whole, and the store's three writers
then leave a row that came from a file beside the track as it is, the rest of the track written as
usual (`writeLyricsRowTx`). They would have deleted it, or replaced it by a lower-ranked document.
They move only the kept file's time, back by one nanosecond, so that the next whole listing sends
one scan back to the track: the scan that kept the row also recorded the audio file as read, and
lyrics of its own that outrank an unchanged text file beside it would never have been looked at
again. The scan compares that time exactly and `GET /v1/lyrics` allows two seconds, so the document
is served meanwhile. A first version set the time to 0 (2266cb20): the endpoint then answered 410
for an unchanged file until the folder was listed whole, and a file dated 1970 was never looked at
again. A
folder whose listing fails altogether, which lost its rows' lyrics so before, takes the same path.
A changed file its extractor refuses does not: its extraction ends before its lyrics, so its row
goes, as it does where the folder lists whole.

Where the data directory is a library root, the layout's warning, both doctors and serve's journal
add that this root serves nothing. The README's paragraph on the bridge's files inside a library
root says the same.

### Why the disk is asked in so few places

The first design asked the disk on every use of a path: the data directory and each folder of the
path, in `Resolve` and `SplitRoot`, in both walks, in the watcher and for each entry of a listing. A
stat of the data directory that failed left nothing refused. A path operation that had never touched
the disk could wait on a mount that stops answering, and with it the DLNA index's build, the
player's queue and a scan in progress. And each repair of that added a case: a bound on every look,
a verdict gone stale once the mount returns, a setter that can fail halfway through a root change.
The check by name has none of these, and the one by identity runs where the disk is read at that
moment anyway.

### What it leaves

- The scan excludes by name alone, companion files that are links apart. Where the library is
  configured through one spelling and the data directory through another, the scan indexes what it
  finds there, as it did, and `ResolveChecked` and the other checks by identity refuse to serve it.
- A listing goes by name too: it shows a link into the data directory, whose content nothing serves,
  and a root that is a link to the data directory still answers `/v1/stat`.
- A root inside the data directory that is itself a link to another place in it is refused, and so
  is one configured through another spelling than the data directory's, but for the path the data
  directory resolves to.
- On macOS the folder that holds the data directory answers for every name on the way to it. Where
  it tells case apart, a folder further up that is spelled in two cases, on a volume that folds
  case, is two spellings, as in the first point. `bridge analyze` and the transcode commands do not
  ask, and fold case: there they leave out a folder whose name differs from the data directory's
  only in case.
- While one companion file that is a link cannot be followed, its folder's rows keep what they took:
  lyrics edited or removed there are read again only once the lookup answers or the link is gone.
- One destination whose folder cannot be looked at refuses an upload's create whole, and its commit,
  where before the change that file alone failed at its commit.
- The doctors' counts of what the watcher would hold include a data directory inside a root.
- On Windows a root reached through a junction is checked up to the volume's top, so a folder above
  it that the bridge may not look at makes its files answer 500.

### Red first

Before the change `/v1/list`, `/v1/stat` and `/v1/read` answered for files in the data directory,
for the same names in another case and for links into it; the scan indexed them; a track took
lyrics, a cover and a correction file from it; the loopback route served a track there; and a
console upload put a file there. The first design's tests recorded that by their assertions, on main
where they need no new API and on this branch's earlier commits where they do. Those of its own type
went with it, and so did the watcher's test for a folder holding a link to a file in the data
directory, since the watcher asks by name; `TestTheDataDirectoryIsNoContent` takes the place of the
one on rows indexed before. The rest keep their outcome but for what the design changed, in the next
paragraph.

4d93ed3b's tests failed on the first design by their assertions: a data directory the disk does not
answer for was not refused; a root inside the data directory was reached through the root around it,
by the Resolver and by an upload, and took no upload before it was made; listings and scans left out
links that only lead there; three subtree scans of the data directory counted and removed its rows;
and a watch budget of five that fits the library was found to need eight. 32bc28c7's failed with the
folder's path in a failed file's reason. `TestAnotherSpellingIsRefusedWhereItIsServed` held before
and after. The tests that need `fsutil.DataDir` came with 0635f3d2, and their reds are the
controls'.

00d77c25's failed on 304ab7f6 by their assertions. A scan whose lookup failed read an unchanged file
again, and left a track with no lyrics, or with the words of a plain text file or of the audio file
itself, as each of the store's three writers did for a track so marked. A create, a commit and a
file that the first check refuses looked at the disk for the data directory 10, 21 and 10 times. A
file in `State` was taken for one in the data directory `state`, and the folder that holds them was
not asked.

### Controls

Forty-five, one at a time, on copies of the committed code (071e9a3b; the kept file's time on
9df4daf3, in the worktree), without `-race`: each anchor
counted before the change, each predicted test red, each file restored and compared byte for byte,
and at the end the copies equal to the archive. The design's nine:

| Changed | Red |
|---|---|
| the identity check called from `resolveParts` | `TestResolveAndScanAskTheDiskNothingMore` |
| the identity check dropped from `ResolveChecked` | `TestAnotherSpellingIsRefusedWhereItIsServed` |
| the stop at a root dropped | the same test's link from one root inside the data directory into another |
| a failed lookup answered as inside | `TestAFailedLookupKeepsItsOwnError` |
| the skipped folder counted as content seen | `TestTheDataDirectoryIsNoContent`, the emptied root |
| `ScanSubtree`'s early return removed | the same test, subtree scans of the data directory |
| an empty data directory given to the budget count | `TestTheWatchBudgetLeavesTheDataDirectoryOut` |
| the loopback route's second check dropped alone | `TestAFileSwappedIntoTheDataDirectoryIsNotServed` |
| the DLNA file route's check applied to a rendition | the rendition case of `TestAnotherSpellingIsRefusedWhereItIsServed` |

Another twenty-nine each drop or bend one check the nine leave: the loopback route's other, the
player's two, the DLNA file route's for a source, the upload's three, the companion file's two,
serve's refusal, each wiring in serve and bridge scan, the check by name in the Resolver, in each
walk, in the listings, in the library-content reading and in the watcher, the layout's words, the
console's answer and its reason, the fold of case, and a root that is the data directory or lies
inside it.

The corrections' seven ran their whole packages, and exactly the tests named beforehand failed (the
kept file's time ran the three tests of the kept lyrics alone):

| Changed | Red |
|---|---|
| the lyrics check's answer in a folder not listed whole dropped | `TestAFailedLookupLeavesTheStoredLyrics`, the audio file unchanged |
| the writers' rule for such a folder dropped | the same test's other three cases, and the rows kept in `TestEveryTrackWriterKeepsTheLyricsOfAFolderNotListed`, for each writer |
| the kept file's time left in place | `TestAnAudioFileReadWhileALookupFailsIsAskedAboutOnceMore`, all three cases, and each case of the two tests above that compares a kept row's time |
| an upload's create asking both checks | `TestAnUploadItsFirstCheckRefusesAsksNothingMore`, the create |
| its commit asking both | the same test, the commit |
| a file asking both just before its rename | the same test, the file whose destination resolves outside its root |
| the folder's answer about case dropped | `TestTheDataDirectorysNamesFoldAsItsFolderDoes`, the folder that tells case apart |

### What it costs

On darwin/arm64 (Apple M3 Pro, APFS, niceness 19, medians of five runs of 0.3 s, a library 13
folders deep), `Resolve` and `SplitRoot` take about 0.3 µs without a data directory, as at main, and
about 1 µs with one, inside the root or beside it. `ResolveChecked` takes 1.2 µs without one and 20
to 21 µs with one; 43 to 48 µs where the library is reached through a link, whose walk ends at the
volume's top. The first design took 23 to 26 µs for each of the three.

### Checks

On go1.27.3, darwin/arm64, with `GOTOOLCHAIN=local`: go.mod pins go1.27.5 and module versions this
host's module cache lacks, so every build and test here took the module set of bc7d4d39, go.mod's
before its last bump, through `-modfile`, and go1.27.3's gofmt stood in for go1.27.5's. `gofmt -l`
over `cmd` and `internal` lists nothing; `go build ./...` and `go vet ./...` are clean, and so is
the eleven touched packages' vet for windows/amd64, darwin/arm64 and linux/amd64. Under `-race
-count=1`, with a service's umask of 022, each package whole, or in shards that ran every listed
test once:

| Package | Tests | Subtests |
|---|---|---|
| `cmd/bridge` (twenty shards) | 1,899 pass, 6 skip | 2,663 pass, 1 skip |
| `internal/admin` (eight shards) | 1,425 pass | 1,372 pass |
| `internal/api` | 839 pass | 619 pass |
| `internal/config` | 373 pass | 1,608 pass |
| `internal/dlna` | 436 pass, 1 skip | 640 pass |
| `internal/doctor` | 200 pass, 3 skip | 457 pass, 2 skip |
| `internal/fs` | 39 pass, 1 skip | 15 pass |
| `internal/fsutil` | 109 pass, 5 skip | 169 pass |
| `internal/manifest` (eight shards) | 1,622 pass, 13 skip | 2,277 pass, 3 skip |
| `internal/player/library` | 32 pass | 3 pass |
| `internal/upload` | 60 pass | 112 pass |

Each skip is a test's own on this host: a case for Windows, for Linux or for root, for a tool that
is not installed, for a volume that keeps two spellings of a name apart, for files the environment
has to name, or for a helper process; and four watcher tests of `internal/manifest` that mount a
disk image, which this host refused to attach, so they did not run against the watcher's change
here. No test this branch adds skipped.

`TestServeRefusesToStartWithoutTheDataDirectorysIdentity` ran on macOS alone, and the two tests that
make a Windows junction were built and not run. No volume here tells names apart by case, so a
folder that does is a test's stand-in, given to the constructor. The rules lines this change calls
for (the check's in `auth-tls.md`, the scan's in `scanner.md`, the stored lyrics' in `lyrics.md`,
the layout's in `cli-serve.md`, with their long forms) are in this branch.
