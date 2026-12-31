## 2026-12-31 — B2023, the sending bridge: what a copy to 1-bit Cloud would take

A bridge that is signed in to 1-bit Cloud can now say what a copy of its music there would take. Its owner chooses whole
library folders, albums, playlists or live mixes. The bridge lists the files, asks the library which of them it has and
how much room there is, keeps the list, and answers all of it as JSON through four routes of the console under
`/api/cloud-copy/plan`. It reads, and sends no file: the part that sends comes next, and starts from this list.

The hazard was a plan that leaves music out without a word. An unplugged disk can read as an empty folder, and a network
share can lose a folder without any error. Whoever trusts such a plan believes that everything they have is in the cloud.

### What the plan rests on

- **What cannot be looked at stops the plan.** A library folder that is away, empty or exchanged, a folder that cannot
  be listed, a disk that does not answer: each is a reason of its own, and the folder is named. A single song that cannot
  be opened is counted and named, and the plan goes on, since that hides nothing.
- **The walk is held against the index.** That a folder is the same one before and after the walk shows only that nothing
  was exchanged meanwhile. Whether it is the disk the library was read from, and whether its listings are whole, is
  answered by the songs the index has there. One that the walk did not list is looked for. If it is there, the listing
  left things out and the plan stops. If it is not, it is named, and the ready plan says that it is not complete.
- **Two files that claim one name are a conflict of both**, and so are a file and whatever lies in a folder of its name.
  The database finds them over the whole plan, after the walk and before the library is asked for anything. The order of
  a walk would otherwise choose which of two different songs is kept.
- **The library's words are taken for no more than they say.** `stored` and `received` come with a digest, but the plan
  has none of its own to hold against it. So it says "there, not compared yet", and never "copied".
- **A disk of the music is touched by goroutines that nobody waits for.** A call to a share can hang in the kernel, where
  nothing ends it. Each call runs on a goroutine of its own, answers into a channel that has room for it, and changes
  nothing itself. A stop, a cancel and a bound of two minutes end the wait, not the call.
- **A plan holds for one library, one sign-in, one set of library folders and one epoch of the index.** The four are
  compared when it becomes ready and at every reading, so neither a restore nor a changed setting leaves an old one
  standing.

### What was rejected

- **Taking the index for the list of a library folder.** It knows songs alone, while the receiver also takes pictures,
  PDFs and lyrics, and it is as old as the last scan.
- **Going on past a folder that cannot be read, and naming it.** The plan would be ready with a part missing, and nobody
  could say how large that part is.
- **A second copy of the scan's rules** for hidden folders, converted copies and covers. The plan asks the scanner
  (`PassesOver`, `FolderCover`), and tests hold the two to one answer over the same folders.
- **Reading a state that this release does not know as `absent`.** The plan would then send what the library may have
  refused.
- **Asking without end for the folder that the library cannot read.** Its 503 does not say which one it is, so the files
  are asked about in halves, down to one, and a plan has 100 such extra requests at most.
- **One transaction over the listing.** It would stay open for as long as the slowest disk takes.
- **The bound of a disk call on the clock that the tests hold.** It bounds one call, and is no wait between two steps. A
  test that drives the clock would otherwise decide whether a disk has answered.

### What the code needed for it

- `Scanner.RefuseWritesUnder` permits a library folder that is not there, since a first upload makes it. The plan looks
  for itself: the folder is there, can be listed, holds something, and is still the same one.
- `CatalogTrackRowsForPaths` leaves out what is gone or hidden and does not say so. Its answer is held against every
  entry that was asked for.
- The console's pages read a mix whose JSON does not parse as an empty one. `smartMixTracks` says that it does not parse,
  and the pages' answer stays as it was.
- The sign-in's client gave up after 30 seconds and read 64 KiB. The library may count itself before it says how much
  room it has, and it answers for 1,000 files at a time. For it the client has 16 minutes and 8 MiB.
- The library's address had to be https, and nothing was asked of its host. The token goes there now, so the host has to
  be a name on the internet. Its last label has to start with a letter, as in no spelling of an IPv4 address:
  `net.ParseIP` knows neither `127.1` nor `0x7f.1`, and a resolver takes both.
- SQLite's `SUM` fails past 64 bits. The sizes are added in two parts, the billions and the rest.
- The `next` of one group was taken for a place in another, whose list then began somewhere in the middle. The test of
  the pages found it.

### How it was checked

The console's tests put both ends into one process, over TLS: the sending bridge's console, and as the library the real
receiver with its store and its manager. What that receiver does not answer by itself comes from a script in front of it:
a 429 in the middle, a state of a later release, an answer for other files, a redirect. A share that loses a folder and a
disk that hangs come from a seam in the place of the walk. Every plan that becomes ready is read page by page, and its
counts, its sums, its order, and that no file is in two groups are held to what the status says.

In one run of `TestALargeLibrary` here, a plan of 20,000 files took 1.0 seconds. The state was read 921 times meanwhile,
and the longest reading took 0.17 ms. The largest `HeapAlloc` after a collection at a request to the library was 1,092
KiB above the one before the plan. That is what was in use at those moments, and not a peak: nothing was measured between
two requests.

The database alone, with 200,000 files (a throwaway test): adding them in parts of 200 took 3.1 seconds, the conflicts
of names 1.4, which is the longest statement there is, the sums 0.2, and a page in the middle 0.2 ms.

`TestTheAddressOfALibrary` was red before the change in 27 rows. Each break below was made alone, on a copy built in
through `go test -overlay`, and its test failed:

| Break | Test |
|---|---|
| a failed walk taken for an empty folder | `TestAFolderThatCannotBeListedStopsThePlan` and `TestASourceThatIsNotAsItWasStopsThePlan` |
| a refused file left out of the counts | `TestAPlanOfASourceSaysWhereEveryFileOfItGoes` |
| the first of two equal names wins | `TestTwoFilesOfOneName` |
| `stored` taken as copied | `TestEachWordOfTheLibraryHasItsGroup` and `TestAPlanOfASourceSaysWhereEveryFileOfItGoes` |
| the database's transaction held over a request | `TestNothingWaitsForTheLibraryOrADisk`, by a write of another connection |
| a song that the walk did not list taken as gone | `TestAListingThatLeavesMusicOutStopsThePlan` |

Three tests were red on GitHub's Windows and one of them on its macOS, by two of the tests' own looks at the disk. The
wait for the end of the plan's files read each file that it still found, and failed when one went in between: 69 of 150
runs on macOS before, none after. The look at the music took a folder's time from the listing that names it, which
Windows brings up to date late. It asks the folder itself now.

### Left open

- What a listing leaves out is noticed by the songs that the index has there. In a library folder that was never scanned,
  and for a picture or a PDF, there is nothing to hold it against.
- Files with lyrics go along with a whole library folder, and not with albums, playlists and mixes. The answer says so.
- Whether every song of an album plays from another server (`Routed`), so that no folder here counts as the album's, is
  read from the console's cached catalog, which a change of the routes alone does not renew.
- The library's answers are as old as the plan. The part that sends has to ask again, and to compare the grant before
  every request.
- That a plan was cancelled is not kept over a restart: the bridge then shows the one before it, or none.
- A junction on Windows is told from an ordinary folder by code that was built here and not run.
