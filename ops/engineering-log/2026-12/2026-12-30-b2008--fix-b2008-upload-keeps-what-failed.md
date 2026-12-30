## 2026-12-30 — B2008: an upload keeps what it could not add to the library

A person sends an album for an hour, and the share stumbles as the bridge brings the last track into the library.
`Manager.Commit` reported that track as failed and removed the whole session, the track's bytes with it, and the console
answered 200. The page forgot the upload, and the track had to be sent again.

A session now ends only with the commit after which every one of its files is in the library or was skipped for one that
is there. A failure keeps it, with all that was sent and has not landed. The console then answers 409
`upload_incomplete`, with the first file it could not add and the reason, and Try again, or the same files chosen again,
adds only what is missing.

### How the next commit knows what landed

Nothing is written down as a file lands. A part leaves the staging folder only once its file is in the library: the
rename takes it, or, for a session staged on another disk, `commitOne` removes it after the copy's rename. So the next
commit looks at the part and at the destination (`settled`):

| The part | At the destination | A session that does not overwrite | A session that overwrites |
|---|---|---|---|
| there, of another length | nothing | starts over | starts over |
| there | nothing | brought in | brought in |
| there | something | skipped, as before | brought in, over it |
| there | nobody can tell | failed, all kept | brought in without a look, as before |
| gone | a file of the declared size | skipped, as before | skipped: it is the one that landed |
| gone | anything else | skipped, as before | starts over |
| gone | nothing | starts over | starts over |
| gone | nobody can tell | failed, all kept | failed, all kept |
| cannot be looked at | nothing | failed, all kept | failed, all kept |

A file starts over as well where its staged bytes are no longer what was uploaded. A session staged on another disk
finds that out as it copies. One in the library's own folder is renamed and reads nothing, so only a part of another
length shows there. Starting over writes the file's record anew, with offset 0 and the time of its last chunk;
the page then sends that one file again. The library is asked for before that, since with its volume away every file that
landed is missing from it.

### What was rejected

- **A record of each file that landed**, in the meta, the manifest or a file of its own. It would be written after the
  rename, so a crash between the two leaves the same question open. The missing part answers it already.
- **Ending the session over a failure that will last.** A share that is back in a minute gives the same error as one that
  is gone for good, and a wrong guess costs the upload. The reason is shown, and Discard it or the session's age ends an
  upload that can never land.
- **A success status with the failures in its body**, as before. The page takes every success for the end of an upload,
  and a tab opened before an update goes on running the old script. Every refusal takes the path that keeps the session
  and offers Try again, in both.
- **Removing a file's record to start it over.** The sweep ages a session by its records, so the upload would change its
  age. A new time in the record would do the same: each try would give a damaged upload another day.
- **Reading the landed file back, to compare it.** On a network share that is the whole file again at each try.
- **Refusing the second of two commits.** A person who presses Try again after a proxy gave up would be told that
  something is wrong with an upload that is about to end well. It waits, as it did for a session staged elsewhere.
- **Trying again without being asked.** Left out on purpose: the reason is on the page, and the person decides.

### What else the code needed

- **An empty file would have kept its session for ever.** The page sends no chunk for one, so its commit answered
  "incomplete", and it never landed. The commit records it as sent now, once, through the part of `WriteChunk` after its
  lookup, and asks for the library first.
- **A session in the library's own folder was not held by its commit**, unless a limit was set. The end of a first commit
  took the records from under a second one, which then reported files that had landed as failed.
- **The reason of a failure can be shown now**, so it names no path of the host. A rename or a folder that failed in the
  library's own staging folder answered with the error's own text, and `AssertRootContains` quoted the destination.
- The 409 names one file. Each file that could not be added is a Warn line in the log, by its path in the library.

### How it was checked

The tests came first and ran on the code as it was. In `internal/upload` 20 of 141 failed: the 13 new ones, and 7 older
ones with what they expect now. At the console three failed in all their nine cases, each because the commit answered 200.
The upload page runs under node against the real handlers, as it is shipped. Its script needed no change but in
comments: the same tests passed before those were corrected.

Two tests came later. `TestAStagingDiskThatGoesLetsNothingPassForLanded` pins an order the code had already: a file's
record is read before its part is looked for. `TestAnEmptyFileIsNotFinishedWithItsLibraryAway` closes a gap that one of
the breaks below found, which no test had noticed.

Each break was made alone, on a copy built in through `go test -overlay`, and turned its test red:

| Break | Test |
|---|---|
| the session removed whatever failed | `TestAFileThatCannotBeAddedKeepsTheUpload` |
| the scan started only with a 200 | `TestACommitThatLeavesAFileOutIsRefusedAndTheNextAddsIt` |
| a commit that left a file out answered with 200 | `TestACommitThatLeavesAFileOutIsRefusedAndTheNextAddsIt` |
| the record of a damaged part left as it was | `TestAStagedFileChangedAfterItsUploadIsNotCopiedIn` |
| the same, from the page | `TestAFileACommitLeftOutIsAddedFromThePage` |
| a file started over without asking for the library | `TestARetryWhoseVolumeGoesStartsNothingOver` |
| the same, asking the guard but not for the upload's mark | `TestARetryWhoseVolumeGoesStartsNothingOver` |
| `hold` does nothing on one disk | `TestOneCommitOfAnUploadRunsAtATimeOnOneDisk` |
| a landed file reported as failed where the session overwrites | `TestAKilledCommitIsFinishedByTheNext` |
| the record read after the look at the part | `TestAStagingDiskThatGoesLetsNothingPassForLanded` |
| any error at the part read as its absence | `TestAnUploadedCopyThatCannotBeReadIsNotGone` |
| a file starts over whatever ended its copy | `TestAFileThatCannotBeAddedKeepsTheUpload` |
| a file that starts over takes the time of its commit | `TestAFileThatStartsOverMakesItsUploadNoYounger` |
| a file starts over by the removal of its record | `TestAFileThatStartsOverMakesItsUploadNoYounger` |
| an empty file waits for a chunk | `TestAnEmptyFileIsAddedWithoutAChunk` |
| an empty file recorded without asking for the library | `TestAnEmptyFileIsNotFinishedWithItsLibraryAway` |
| the text of a rename's or a folder's error shown as it is | `TestACommitThatLeavesAFileOutIsRefusedAndTheNextAddsIt` |
| the containment refusal quotes the destination | `TestAnUploadItsFirstCheckRefusesAsksNothingMore` |
| no line in the log | `TestEveryFileThatCouldNotBeAddedIsLogged` |

### What a review changed

Two gaps that no test had shown. A part of another length was renamed into the library as it was, by a retry as by a
first commit. And a staging disk that went away after a file's record was read, but before its part was looked for, let
an old file of the same length pass for the new one where the session overwrites; the commit then ended the upload.
Reading the record once more was not enough: a disk that is back by then shows it. A part is gone now only where one
open folder has the record and not the part (`stagedFile`). Each test turned red with its part of this taken out:

| Break | Test |
|---|---|
| the length of a part not asked | `TestAnUploadedCopyOfAnotherLengthIsNotBroughtIn` |
| a part taken for gone by its path alone | `TestAStagingDiskThatGoesBeforeItsFileIsLookedForIsNoLanding` |
| the same, with the record read again by its path | `TestAStagingDiskThatGoesBeforeItsFileIsLookedForIsNoLanding`, with the disk back at once |

### Older tests that changed

`TestACopyThatFailsLeavesTheLibraryAsItWas`, `TestAStagedFileChangedAfterItsUploadIsNotCopiedIn` and the case of
`TestAFileThatComesDuringTheCopyIsKept` in which nobody can look at the destination expected the session to be gone. They
expect it to stay, with its mark and its parts, and still no temporary copy. The last row of
`TestAKilledCommitIsFinishedByTheNext` expects "skipped", with the landed bytes untouched.
`TestASplicedUploadWithADeclaredDigestIsNotCommitted` expects 409, and still nothing in the library.
`TestWithNoLimitFileNothingIsReadOrCounted` no longer says, in its name or its text, that no session is held.

In four more only the words of a reason changed. A file that waits for its library says "try again once it is", since
nothing has to be sent again (`TestAFileIsNotCopiedToWhereItsLibraryWas`, `TestNoCopyIsMadeOnABareMountPoint`,
`TestACopyThatOutlivesItsVolumeMakesNoFolder`), and the containment refusal names no path
(`TestAnUploadItsFirstCheckRefusesAsksNothingMore`).

### Left open

- An old file of exactly the declared size reads as landed where somebody removed the new one's part by hand, and the
  session overwrites.
- Where a part could not be removed once it had landed, a session that overwrites copies the same bytes over the same.
- A file that landed and is deleted from the library before the next attempt is sent again. So is one that is given
  another size meanwhile, by a tag editor say, where the session overwrites: the uploaded file then replaces the edited
  one.
- A session none of whose files has an offset above 0 is not found by choosing the same folder again. Try again carries
  it on.
- A part whose bytes changed at the same length, in the library's own folder, is brought in as it is. Comparing it would
  read every file once more at the end of each upload.
- Where the library's volume goes away in the middle of a commit, the page reads its list back and finds no upload on it.
  Try again still carries the upload on once the volume is there. The same files chosen again on that page begin a new
  one; after a reload they do not.
- A file that was sent only in part and whose staged copy is gone still answers each chunk with "start the upload again".
  Discard it ends that upload, as before.
