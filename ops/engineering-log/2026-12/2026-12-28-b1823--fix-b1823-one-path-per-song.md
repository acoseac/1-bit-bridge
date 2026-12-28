## 2026-12-28 — B1823: every song of a made-up folder gets a path of its own

An owner adds a network media server to the bridge. Such a server names its songs and folders but not its files, so the
bridge makes each path up: the folder titles, then `01 - Title.flac`. Two different songs could get the same path: the
first song "Intro" of two albums in one flat folder or genre view, or two albums called "Greatest Hits" side by side.
The path is the song's identity, so one of the two was missing from the library, and the row could show the one and
play the other. The rule is in `.claude/rules/dlna-upnp.md`, after the entry on skip-if-unchanged, and the reasoning in
its long form, `ops/History-rules-dlna-upnp.md`.

### On 64b2db06, which this builds on

- **Each container was walked by itself, and each song written as it came**, under the path its titles made. Of two
  songs with one path, the later one had the row.
- **From the second import on, the row and its route could be of different songs.** The import compares each song with
  the row as it was when the walk began and skips those that are equal, but it always writes the route. With A and B
  listed in that order and B's details stored, A was written, B was skipped, and the route was B's.
- **It never settled.** The next import wrote B's details again, and the one after that A's. Each time the row was sent
  to the app again, was queued for enrichment again, and lost the cover that enrichment had found.

### Settled

- **A folder is its path, not its object ID.** The containers of one parent whose titles come out alike are walked
  together: they are Browsed one after another, their songs go into one list, the list is named and then yielded, and
  their child containers are grouped in the same way. So the order of the listing can't matter, and a song that
  collides with nothing keeps the path it has. Numbered folders ("Album (2)") would have moved every song of the second
  album once, and the app would have lost its hearts, playlists and downloads there.
- **A song keeps the path of the stored row that shows it** (`nameSongs`). The paths are given to the whole folder in
  four steps: by the details of a stored row, by the size alone, the plain path to the first song left, and the lowest
  free number to each of the others. A song that is alone now keeps its number, so a listing that is short for one
  evening moves nothing by itself.
- **The details decide, and not the stored route.** A row that was mixed before this shows A and plays B. A heart was
  given to what could be seen, so A keeps the row and B appears beside it.
- **The walk asks the import through one small interface**, `StoredSongs`, answered from the rows the import has read
  already. There is no query for a single song, and the walker knows no field of a row. The details are one comparable
  value (`walkDetails`), so thousands of equal names are matched through a map, and `walkFieldsEqual` compares the same
  value.
- **While the stored rows can't be read, the import goes on** and leaves out only the songs that share a plain path in
  their folder: named without those rows, two of them could trade places for good. It leaves out one more kind, a song
  whose plain path is a number of another's there ("Intro (2)" beside "Intro"), since that path can be the other's row.
  Such an import removes nothing and stores no update ID, so the next one is not skipped.
- **A song listed twice is one song**: the same name with the same object ID or the same address. With numbers, an
  overlap of two pages would have become a song nobody has. An empty object ID says nothing, and neither does one that
  comes again under another name. A container that its parent lists twice, with one title and one object ID, is walked
  once.
- **The cycle check stays each container's own.** Its ancestors are the containers it was reached through, and the
  others of its folder are none.
- **A folder of several containers gathers no more than the walk can still use.** The walk ends truncated before the
  next of them is Browsed, and none of the folder's songs is yielded, where the songs gathered are more than `MaxItems`
  has left or the child containers more than `MaxContainers` has.

### What else is different

- The songs of a folder of several containers are written once the last of these is read. If one of them fails, none of
  the folder's songs is written, and the walk is repeated as any failed one is.
- An item that is no song, or a repeat, behind the last song that `MaxItems` allows no longer ends the walk as
  truncated: every song was yielded.
- On the first import after the update, one of two songs that had one path keeps the row, and the other is new.

### What stays open

- Two songs whose size and details are all equal can trade places once the server has rebuilt its database, or when a
  listing holds only one of them. They are nearly always copies of one file.
- A song whose tags and size have both changed at the server can change places with another of its name. So can two
  songs of one size, or of a server that sends no sizes, once their tags change.
- A song that is missing from one listing loses its path to a new song of its name in the same listing.
- While the stored rows can't be read, a song that is alone in its folder gets the plain path though its row may have a
  number, and it keeps the plain one from then on. Where the other song of its name was only missing from that listing,
  the two have changed places.
- One stored row that can't be decoded makes all of a server's rows unreadable. If it is of a song that shares its name,
  the import doesn't write it again, so songs of one name stay left out until that row is repaired.
- Two songs of one name and one object ID in a folder count as one.

### Measured

On the Linux host that ran the tests:

- naming one folder of 200,000 songs of one name, each with a stored row, took 0.48 s, and 36 ms for 20,000;
- a walk of 50,000 containers took 2.16 s, and 2.14 s before (medians of five);
- nothing holds a folder's songs while the folders in it are walked. The live heap grew by 0.2 MB over ten levels of
  folders, and by 1.8 MB at each level when the songs were held on purpose.

The four steps were also written a second time, plainly and without a map, and compared with the code over 2,500 random
libraries of six imports each, with songs that come and go, a server that rebuilds its database and tags that change
together. The paths were the same, also with each listing in another order, and a song with details of its own never
moved while it was listed. That test is not committed.

### Tests

22 new tests, which pass 52 times with their cases. No older test was edited. `internal/upnpingest/ingest_names_test.go`
runs whole imports into a real store and asks for each path what its row shows and what its route plays;
`internal/upnp/walker_names_test.go` runs the walk alone. With 64b2db06's two files in the place of the new ones, 17 of
the 22 were red. The other five:

- `TestBrowseFoldersWalk_AnOrdinaryTreeKeepsItsPathsAndOrder` was green, and has to be: its paths were recorded from
  that code;
- so was `TestWalkFieldsEqual_AMissingValueIsNotAZero`;
- `TestBrowseFoldersWalk_OneObjectIDUnderTwoNamesIsNoRepeat` came with the review: that code kept such songs, and the
  first form of this change dropped the second one;
- `TestPlainPathReadsANumberedPathBack` and `TestBrowseFoldersWalk_ANumberIsNeverTheNameOfAnotherSong` use what that
  code doesn't have, so they can't be built there.

### Controls

25 controls, each a change to a copy of one committed file that go's `-overlay` put in its place, so the tree never held
one. What each should turn red was written down before it ran, and each ran every test of the two packages. All of them
turned the named case red:

- always the plain path; the listing's order for the sorted one; the first song given the plain path before any stored
  row is looked at; the stored rows never asked; the numbered ones not in the index, or the index ended at its first
  gap; numbers sorted as text; no step by the size; the size before the details; a size of zero taken for one;
- another song's plain path taken for a number; the duration, or the address, left out of the order;
- an empty object ID taken for a repeat; repeats kept; a container listed twice walked twice;
- each container named by itself; the containers of a folder counted as ancestors; either of the two budgets of such a
  folder left out;
- songs of one name written although the rows could not be read; such rows told as none; a song called like another's
  file written then; the update ID stored by such an import;
- a missing value equal to a zero.

One of them had to be named again. Another song's plain path taken for a number left the case with a real "Intro (2)"
green: without stored rows, every plain path is given before the first number. Only a song that has its path elsewhere
can show it, and `TestBrowseFoldersWalk_ANumberIsNeverTheNameOfAnotherSong` has one.

### Checks

On Linux with go 1.27.5 and the release tags, all passed:

- under `-race`, `internal/upnp` (215 pass with their cases), `internal/upnpingest` (106), `internal/upnpproxy` (23) and
  `internal/dupes` (82), whole;
- `internal/manifest` (4,263 pass; 6 skip: three helper processes, one for want of real SACD images, two for want of a
  volume that folds case) and `internal/dlna` (1,076 pass; 3 skip, for want of such a volume and of a network namespace
  the test may set up), whole;
- the new tests twenty times over under `-race`;
- the tests of `cmd/bridge` that read the tree's sources (684 pass);
- `go vet ./...`, and `go vet` of the two packages for Windows, macOS and 32-bit Linux; gofmt;
  `scripts/qualification-version` and `make docs-check`.

`make test` and `make build-all` were not run.

After the review's correction of repeats, `internal/upnp` (218 pass with their cases) and `internal/upnpingest` (106) ran
again whole on macOS, under `-race`. The new case for one object ID under two names is red with the first form of this
change.

### Not verified

No media server was asked, so what real ones list is not known from this. How the app shows the second song was not
looked at. Nothing was run on Windows.
