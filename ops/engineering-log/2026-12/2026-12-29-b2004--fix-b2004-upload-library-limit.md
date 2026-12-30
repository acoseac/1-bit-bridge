## 2026-12-29 — B2004: a size limit for a library that somebody else hosts (`upload.libraryLimitFile`)

Whoever runs a bridge for another person could bound that library only with a filesystem quota. The bridge cannot tell a
quota from a full disk, a quota cannot be set below what is there already, and not every store has one. Now
`upload.libraryLimitFile` names a file with one number in it, the bytes the library may hold. An upload that would take
the library over it is refused as it is declared, and again before its commit adds the first file. The setting is off
unless it names a file, and then nothing is read, walked, locked or held.

The hazard was the end of a transfer. A person sends an album for an hour and the limit is reached meanwhile. `Commit`
removes its session and answers 200 even where files failed, so the wrong place for the check loses the upload.

### What was rejected

- **A refusal file by file, in `commitOne`.** It ends the session, and what was sent is gone. The question is asked once
  for the whole commit, beside the refusal for a library that is not mounted, which keeps the session.
- **A hook in the trash and in a restore, to keep a running total true.** Each new way to add or remove a file would have
  to remember it. A kept count may only say yes instead: what does not fit by it is counted from the disk before it is
  refused. The price is one walk for each refusal.
- **A count that is only ever kept.** One made while a commit runs may have passed a folder before that commit's file
  landed there, and would be short for two minutes. It answers its own question and is dropped.
- **No limit, or the last good number, for a file that is missing or malformed.** The first opens the library over a typing
  mistake, the second hides it until the next restart. Uploads that add bytes wait, and the log says why.
- **The sizes in the catalog.** They leave out the trash and every file no scan knows, and both take the host's room.
- **The commits' turn as one more key of the lock that sessions take.** Those keys are ids a client sends, so a name of
  the bridge's own among them could be asked for from outside. The turn is a lock of its own.
- **The guard before the look at a root.** A volume that goes in between leaves no folder, and the root would pass for one
  its first upload makes, holding nothing. The look comes first, and a root is looked at again once it is walked.

### Two things the code needed for it

- `Manager.hold` did nothing without a staging folder, so a sweep or an abandon could have taken a session away while its
  commit waited for its turn. With a limit set the commit holds it.
- A scan tells the bridge's data directory by its name alone. Where the library and the data directory are configured
  through two spellings, one of them a link, that would have counted the bridge's own files as the library's. The count
  tells it by its identity, and asks it of the root itself as well.

### How it was checked

The tests in `internal/upload/limit_test.go` were written first and run on code that had the option and called nothing:
16 of 19 failed, the other three being there against refusing too much. A twentieth, red before its fix, came with the
data directory's identity. The console's half runs the real handlers, and the shipped page under node: after a 507 and
after a 503 at the commit the upload is on the page's list, the sentence is shown, and Try again finishes the same
session with nothing sent twice. The page's script needed no change. One test goes through a real serve, into a library
folder its first upload makes.

Each break below was made alone on a copy built in through `go test -overlay`, and turned its test red:

| Break | Test |
|---|---|
| a missing file read as no limit | `TestALimitFileThatHoldsNoNumberTakesNoUpload` |
| the commit's question asked in the loop, file by file | `TestALimitLoweredBeforeTheCommitKeepsTheUpload` |
| commits not one at a time | `TestTwoUploadsThatFitOnlyOneAtATime` |
| a refusal from the kept count | `TestAnEmptiedTrashIsRoomAtOnce` |
| a failed walk read as zero | `TestALibraryThatCannotBeReadWholeTakesNoUpload` |
| a root that is the data directory counted | `TestWhatCountsTowardsTheLimit` |
| the data directory told by its name | `TestTheDataDirectoryIsLeftOutHoweverItIsReached` |
| a data directory that cannot be looked at passed over | `TestTheDataDirectoryIsLeftOutHoweverItIsReached` |
| a count kept that a commit ran beside | `TestACountACommitRanBesideIsNotKept` |
| no hold without a staging folder | `TestACommitThatWaitsItsTurnKeepsItsSession` |
| a root counted without asking its guard | `TestALibraryWhoseVolumeIsAwayIsNoRoomForAnother` |
| no 503 of its own in the console | `TestALibraryThatTakesNoMoreSaysSoAtACreateAndAtACommit` |
| serve hands the manager no file | `TestAPublicBridgesFirstUploadIntoARootNotMadeYetIsHeldToTheLibrarysLimit` |

### What a count costs

A made-up library of 25,000 files in 2,000 folders on ext4: 113 ms for the first count of a process and 111 ms in the
median of fifty more (98 to 142 ms), all with the tree in the kernel's memory (no block came from the disk). A yes from
the kept count takes 12 µs.

Dropping the kernel's caches takes root, so the cold count was timed on trees that nobody had read lately: two of about
17,600 files in 4,061 folders took 372 and 555 ms with 22 MB read from the disk, and 78 ms right after. A spinning disk,
where each folder can cost a seek, was not measured.

### What the review of the pull request changed

- **A library at the root of an ext4 disk could take no upload.** `lost+found` belongs to root there and cannot be listed,
  and what cannot be read fails the count. That folder and its like on Windows and macOS are passed over, directly under a
  root and only where they cannot be opened.
- **A volume that went away as the library was counted cost the upload.** The commit had asked for it before the count,
  failed each file after it, and removed the session. It asks again.
- The room an emptied trash would give was the session's root's alone, while the limit is on every root.
- What an overwrite replaces was looked up by a joined path, so a link on the way could name a file outside the library.
  It is looked up inside the root (`os.Root`), and what a link leads out to replaces nothing.

Each was seen to fail first, and each fix, broken alone again, turned its test red.

### Left open

- What a count is short by for up to two minutes: a file moved as it runs, and one copied in by other means after it.

- Creates that do not fit by the kept count each walk for themselves; there is no shared walk.
- A volume mounted at a folder below a root, and not configured as a root, is unknown to the root guard. While it is away
  its files are missing from the count and read as room.
