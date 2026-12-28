## 2026-12-28 — B1862: a DLNA player is offered only the copies made from the file as it is now

Somebody replaces the files of an album in place with another recording, under the same names. The bridge had made
converted copies of the old files. After the next scan a DLNA player was shown the new title, with the original first
and the old copy after it, and a player that took the copy, because it cannot play DSD for example, played the old
recording under the new title. The rule is in `.claude/rules/dlna-upnp.md`, after the entry on the SACD virtual tracks,
and the reasoning in its long form, `ops/History-rules-dlna-upnp.md`.

### On 8f9be4b9, which this builds on

- The DLNA adapter read every copy the index records and attached it to its track by the path alone. Nothing asked
  whether it was made from the file that is there now. The batches and the coverage bars ask that since B100, and a
  phone's download asks it of the live file.
- It lasted until that copy was rendered again. Clean-up removes the row of a copy that is gone, not of one that is
  stale, and automatic optimizing is off by default.

### Settled

- **One test of freshness, the one that was there** (`renditionFreshSQL`). `Store.FreshVariants` reads `AllVariants`'
  rows, in its order, less the stale ones, and the adapter reads that. `AllVariants` is as it was: the clean-up, the
  deletion, the doctor and the watchers have to see every row.
- **The index decides, and the file route does not look at the file on the disk.** With such a look, a player midway
  through a queue would be stopped as soon as somebody changed the files' tags, before any scan. Until the scan the list
  still names the old recording, and the old copy is what goes with that name.
- **Once the index is rebuilt, a stale copy's URL answers 404**, as any unknown copy's does. The original is never sent
  in its place: the player chose a format and a length.
- **Changed tags make a copy stale as well**, though it sounds the same. A DLNA player then sees the original alone
  until the copy is rendered again. A phone's download forgives a time that moved by two seconds at most with the size
  kept, so there DLNA is the stricter one.
- **Nothing here starts a render**, since the DLNA listener asks for no sign-in.
- **A scan that lands between the rebuild's two reads** can leave a track with a copy of its other version until the
  next rebuild that succeeds. No code was added for it: a title and its file can differ in that window too, as before.

### Measured

The reads of one rebuild over 50,000 tracks and 100,000 copies, one copy in six stale, three times each, on a Linux host
with go1.27.5, GOMAXPROCS 4, no race detector and the database on disk:

| read | time |
|---|---|
| every copy, as before | 96 to 107 ms |
| the 83,333 fresh ones | 130 to 136 ms |
| the tracks, which the same rebuild lists | 520 to 553 ms |

A rebuild has ten seconds. The plan reads the copies in the order of their key and looks up one track by its path for
each. No index was added.

### Tests

Five tests are new. A first commit holds four of them alone. They put an album of two tracks through a real store, the
real scanner and the adapter, and read it as a player does, from the ContentDirectory and the file route. On 8f9be4b9's
code:

- `TestACopyOfAReplacedFileIsNotOffered` was red in its four cases: another size and another time, an earlier time with
  the size kept, a time one second later with the size kept, and another size with the old time put back. Its step
  before the scan, where the old title is still offered with its copy, was green and has to stay so.
- `TestOfTwoCopiesOnlyTheFreshOneIsOffered` was red.
- `TestAFreshCopyIsOfferedAfterItsOriginal` and `TestACopyRenderedAgainIsOfferedAgain` were green, and hold what has to
  stay.

The fifth, `TestFreshVariantsAreAllVariantsLessTheStaleOnes`, came with the reader. It compares whole rows and their
order over six copies of two tracks: three fresh ones, one stale by its time alone, one by its size alone, and one that
carries the other track's stamp.

The ContentDirectory tests' reading of an item (`cdsItem`) has its URLs as well now. No older test had to be given a
copy's stamp.

### Controls

Seven controls, each one change to a copy of a file that go's `-overlay` put in the file's place, so the tree never held
one. Their red cases were written down by name before the first of them ran. Each ran over the new tests and their
neighbours, 158 tests and cases. The predicted ones were red, each time, and no other:

- the adapter back to `AllVariants`: the four cases of `TestACopyOfAReplacedFileIsNotOffered`, and
  `TestOfTwoCopiesOnlyTheFreshOneIsOffered`;
- `FreshVariants` without its WHERE: the same five, and the reader's own test;
- the time alone compared: the case with the old time put back, and the reader's test;
- the size alone compared: the two cases with the size kept, and the reader's test;
- the track's path not compared: the reader's test alone, where the copy with the other track's stamp came back;
- a track's copies in the other order: the reader's test alone;
- a look at the source's file on the disk, added to the adapter: the four cases, each at its step before the scan.

### Not seen

No DLNA player was asked: the tests call the handlers. A player that keeps a stale copy's URL in its queue past the
rebuild gets the 404. No test was run on Windows by hand; on macOS only those named at the end.

### Checks

On go1.27.5, linux/amd64, with the release tags:

- with `-race`, every test of `internal/manifest` (1,693 pass; 4 skip, three of them helpers that other tests start, one
  for want of real SACD images), `internal/dlna` (437 pass; 2 skip, for want of ffprobe and of a network namespace the
  test may set up) and `cmd/bridge` (2,027 pass; 9 skip, for want of root, of sox, of a volume that folds case, or of
  ports handed out in order). They ran in parallel processes, each test once;
- the five new tests ten times over, with `-race`;
- the tests of every other package once, without `-race`;
- `make build-all`, all six targets;
- `go vet ./...`, `go vet` of `cmd/bridge` and `internal/manifest` for Windows, gofmt and `make docs-check`, all clean.

`make test` was not run as one command.

After the review `TestACopyOfAReplacedFileIsNotOffered` also requires the stale copy's record and file to be there still.
With the file removed after the scan, all four of its cases failed. On macOS the tests of copies and variants in
`cmd/bridge` and `internal/manifest` passed, 107 with their cases, without `-race`.
