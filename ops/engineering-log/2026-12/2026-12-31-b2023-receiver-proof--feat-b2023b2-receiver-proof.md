## 2026-12-31 — B2023, part 3: a library on mounted remote storage can receive music

The receiver of part 2 refuses a library folder that is a mount of remote storage, such as an rclone mount of an object
store, and it was right to. The system's rename that replaces nothing does not work there, and a file that was synced
there is not a stored one: the mount answers every sync with success and uploads the file later. With
`upload.receiverProofFile` such a library can receive all the same. A program outside the bridge asks the storage which
files it holds and writes that down. The bridge calls a file `received` until this document names it, and `stored` from
then on. The setting is off by default, and without it nothing is different.

The hazard is the one of part 2: whoever reads "copied" may delete the only other copy. So on such a library nothing
but the document makes a file `stored`, and every doubt leaves it `received`.

What such a mount does was measured first (rclone v1.76.0 with `--vfs-cache-mode full`, over an object store on the
same machine, 2026-12-30):

| What | Answer |
|---|---|
| `renameat2` with `RENAME_NOREPLACE` | EINVAL with nothing at the target, EEXIST with something there |
| `link` | EPERM |
| `open` with `O_CREAT` and `O_EXCL` where a file is | EEXIST |
| a plain rename over an empty file made just before | works, and the empty file was never uploaded |
| `fsync` of a file or of a folder | success at once, which proves nothing |
| the time of a file that was just written | moved by 38 µs between a look after the sync and one after the rename |
| a time set to the nanosecond before the rename | kept, also after a new mount with an empty cache |
| a file written at its own name | the scanner sees half of it |
| a rename at once after a copy of 2 GB | 0.64 s |
| a rename long after it | 8 s, since the storage copies the file itself |

So a file is first copied into the library's own folder for uploads. Its bytes are compared with what was received as
they are read for that copy; the copy itself is not read back. It is given its time. Then the bridge writes down that
it claims the path, makes an empty file there, which works only where nothing is, marks that as its own, and renames
the copy over it. The rules are in `upload-receiver.md`, and what somebody who runs such a mount has to do is in the
README.

### What was rejected

- **A choice of the way by what the storage answers.** That a mount knows no such rename says nothing of who else
  writes there. What another program puts in the place between the claim and the rename would be replaced. So the
  setting alone chooses, and its condition is that nothing but this bridge writes to the library.
- **An empty file known as the bridge's own by its size, or by the path in the claim's record.** Somebody can have an
  empty file of their own there. The record holds a mark, a time in January 2001 with random nanoseconds, which the
  empty file is given as soon as it is made. One that a stop left between the two has no mark. It stays, the log says
  where it lies, and to the sender it is `exists`.
- **A record written once the empty file is there.** A stop between the two would leave an empty file that nothing
  knows.
- **A time to the nanosecond for the file itself.** The mount has it for as long as it holds the file in its cache.
  Then it asks the storage, which may count in milliseconds or in seconds, and the file would no longer be the one of
  its receipt: never `stored`, and its receipt dropped after a day. The copy is given a whole even second, which any
  storage keeps.
- **The time read from the open file after its sync**, as on a disk. It moved by itself between two looks.
- **The settings asked in place of the receipt.** After a start without the setting a pass would sync the folder, which
  the mount answers with success, and call the file `stored`. How a file is proved is kept with its receipt, in the
  finished list and in the claim's record.
- **A tolerance between the time a file was received and the time the storage got it.** An older object of the same
  name and size would pass within it. A clock that is behind leaves a file `received`, which its operator sees.
- **A document that was listed before this start of the bridge.** With the start the library folders can have come in
  another order, and the document would be about another library. That holds for two minutes more (below).
- **A path that is free again as soon as its file has gone.** The document shows a path, a size and a time. The older
  object can still be at the storage, and would pass for the next upload. The receipt keeps the path for a day.
- **A running total of what waits.** Everything that writes a receipt would have to count, and what was counted twice
  would stay. The database is asked each time, over an index that holds the waiting rows alone. Only the files on their
  way to their place are kept in memory.
- **A list that always begins with the file that has waited longest.** One that the storage never gets would keep every
  later one from being asked about. After two documents that stored none of its files the list goes on behind them.
- **Chunks refused at the limit.** They go to `upload.stagingDir`, which has a reserve of its own.

### What the code needed for it

- Migration v67: the column `proof` of `upload_receipts`, and a partial index over the rows that wait for the document,
  which answers their sum by itself.
- The store's questions about those rows are an interface of their own (`upload.WaitingReceipts`), which the manager
  gets with the setting.
- `library add` and the console's way to add a folder ask the setting's check as well. A folder they add could hold the
  document, and the next start would refuse the settings they had saved.
- A session of another bridge that lies in the library itself, from before the setting, is not there for its token any
  more. Its claims would lie on the mount, whose sync says nothing.
- A session keeps in its manifest how its library was to prove a file as the session began. It can go on after a start
  without the setting, or with another library folder first, and what it brings waits for the document then too.

### How it was checked

The 24 new tests of the upload manager were seen failing first, on the code of part 2 with the setting's field added,
and with the types, methods and hooks that the tests name declared but doing nothing: most with "upload: the library's storage has no rename that replaces nothing", the others at the limit
("the limit without a setting is -1, want 20 GiB", "at first the backlog is <nil>") and at the list, which was not
there. A mount cannot be used in CI. The tests give the receiver's rename, claim, sync and times what stands in for
one, which answers as the table above says.

A 25th test came from reading the finished code again. Two sessions had the same file, the first one had placed it, and
the database lost the receipt. After a start without the setting the commit of the second session read the file, synced
it and called it `stored`, though nothing but the mount had spoken for it. The test was seen failing with that answer,
and then a session kept how its files are proved.

One more reading brought five faults of less weight. Each was seen in a test that failed first:

- The day for which a receipt keeps the path of a file that has gone was counted by the path. A file that one pass had
  missed, and that was back and stored at the next, left its time behind, so what came to the path later could lose its
  receipt at once. The day goes by the receipt now.
- A claim went by the key of the destination's lock, which folds case. Of `Cover.jpg` and `cover.jpg` in one session the
  second was answered `exists` with nothing there. A claim goes by the path as it is written now.
- A pass that was under way as the bridge stopped went on through all of its files, thousands perhaps, with a look at
  the mount for each. Its loops end between two files now.
- A list that somebody took away was not written again before something in it changed. A program that moves it away to
  read it would have waited for ever.
- The list's place in the row, by which it moves on past files that are never confirmed, was set before the list was
  written. A database that did not answer just then, or a write that failed, began the count again or passed files
  over. It is set with the list that was written now.

Then the finished code was broken in one place at a time, and put back:

| Break | Tests that failed |
|---|---|
| a sync makes a file `stored` | 25, `TestAFileOnAMountIsStoredByTheProofAlone` among them |
| the claim is made without `O_EXCL` | 27, since no session is made there any more |
| a commit goes on where its claim found something | `TestWhatHappensAsAFileIsPlaced` |
| the claim is written down once it is made | `TestAClaimIsWrittenDownBeforeAnythingIsMade` and 4 more |
| a file of another size passes | `TestOnlyAProofThatFitsMakesAFileStored` and 1 more |
| a file older than its receipt passes | `TestOnlyAProofThatFitsMakesAFileStored`, `TestAPathThatWaitsIsNotTakenTwice` |
| a list of any age counts | `TestOnlyAProofThatFitsMakesAFileStored`, `TestTheProofsStateIsSaidOnce` |
| an empty file needs no mark | `TestAClaimAStopLeftIsLookedAfter`, `TestSomebodyElsesFileStaysAtAClaimedPath` and 1 more |
| a start brings back no landed claim | `TestWhatAStartBringsBackCounts`, `TestAPathThatWaitsIsNotTakenTwice` |
| a start brings back no finished list | `TestWhatAStartBringsBackCounts` |
| a start leaves the receipts of before the setting | `TestAReceiptThatWaitedForASyncWaitsForTheProof` and 1 more |
| the receipt is not asked how it is proved | `TestAReceiptKeepsHowItIsProved` and 3 more |
| a landed file is received anew | `TestAReceiptTakesItsTimeFromTheClaim` |
| a session forgets how its files are proved | `TestASessionBegunWithTheSettingCallsNothingStoredByASync` |
| what has gone goes by its path | `TestAFileMissedOnceLeavesTheNextOneItsDay` |
| a claim goes by the key of its lock | `TestTwoNamesThatDifferByCaseBothArrive` |
| a pass does not hear that the bridge stops, in each of its three loops | `TestAPassEndsAsTheBridgeStops` |
| a list that is gone is not written again | `TestWhatWaitsIsWrittenDown` |
| a list that was not written moves on all the same | `TestAListThatWasNotWrittenMovesNothingOn` |

Sixteen more breaks, of that session, the setting, the store, the routes, the console and serve's wiring, were each
caught by the test that was written for it.

### What reading it all once more changed

Seven things, each seen in a test that failed first:

- **A document from before a start, or from before another folder came first, could count after it.** `listedAt` may
  be two minutes ahead of this clock, and a document can be renamed into place long after its storage was asked. So
  one counts now only where it was listed more than two minutes after either. One that is further ahead is refused,
  and its time is kept: neither it nor an earlier one counts once the clock has come there. For that the document is
  read at every look, also while nothing waits. The price is that nothing is confirmed in the first two minutes after
  a start.
- **Claims were looked after with the setting alone, and in the first library folder alone.** But a session can still
  commit to any configured folder, and after a start without the setting too. Where the receipt of a file had never
  been written, an older session with the same file read it, synced it and called it `stored`, though the claim said
  that the document has to prove it. Every start goes through every folder now. Where not all of it can be read, or
  anything there still waits, a file that is there is `exists` and is not compared.
- **A file that landed without its receipt was counted nowhere.** With a database that could be read and not written
  every commit went on past the limit, file after file. Such a file keeps the place in the backlog that it was placed
  with until its receipt stands or the file is found to be gone, and its commit places no other. With a library that
  went away right after the rename the claim was lost as well, and both stay now.
- **`encoding/json` takes a member that stands twice, and one in other letters.** A second `files` list that names
  paths alone kept the sizes and the times of the first one, and each of 20 such documents had a file called
  `stored`. `encoding/json/v2`, which Go 1.27 has without an experiment, refuses them. Of 70 spellings of times,
  sizes and names it reads 64 as the old decoder does. The other six are the offset `+24:00`, an hour of one digit, a
  comma before the fraction, two lone surrogates and a byte that is no text, and a document has no use for them.
- **A library folder could be added that kept the next start from coming up.** The proof's path in force was checked,
  and the save wrote the one of the file, which a variable can hide. The console and `library add` ask for both
  before anything is written, the console once more as its save has its turn.
- **Some names can never be confirmed.** A mount writes signs of its own in place of what a key of the storage may not
  hold: U+2421 for a DEL, say, or U+FF0E for a name that is nothing but a dot. A file that has such a sign itself
  stands at the storage under another name. And a path of more than 896 bytes has no room in a key, which has 1,024,
  with 128 kept for what stands before the path. Such files would have waited for ever, and filled the backlog. They
  are refused now, on such a library alone.
- **A demo with the receiver on, whose proof file could not be used, did not start**, though a demo receives nothing.

Then this part was broken as well, one place at a time, on copies of the finished code:

| Break | Tests that failed |
|---|---|
| no two minutes after a start | `TestADocumentFromBeforeCountsNowhere` and 2 more |
| no two minutes after another folder came first | `TestADocumentFromBeforeCountsNowhere` |
| a time that was refused as ahead is forgotten | `TestADocumentOfTheFutureNeverCounts`, `TestTheProofsStateIsSaidOnce` |
| a start without the setting looks after no claim | `TestAClaimCountsAtEveryStart` and 5 more |
| only the first folder is gone through | `TestAClaimCountsAtEveryStart`, `TestASessionBegunWithTheSettingCallsNothingStoredByASync` |
| a claim on the path raises no doubt | `TestAFileAMountShowsLateIsNotCalledStored` |
| a folder of which not all could be read raises none | `TestWhatCannotBeReadAtAStartLeavesADoubt` and 1 more |
| what else waits in the folder raises none | `TestAFileInOtherLettersIsNotCalledStored` |
| the place in the backlog is let go of whatever came of the receipt | `TestAFileWithoutItsReceiptKeepsItsPlaceInTheBacklog` and 4 more |
| a library that goes away behind the rename is not noticed | `TestALibraryThatGoesBehindTheRenameKeepsTheClaim` |
| a commit goes on behind a file without its receipt | `TestACommitGoesNoFurtherThanAFileWithoutItsReceipt` |
| the limit holds back the commit that has a receipt to write | `TestAFileWithoutItsReceiptKeepsItsPlaceInTheBacklog` and 1 more |
| a pass writes no receipt of a session that has not ended | `TestWhatHoldsAPlaceInTheBacklogLetsGoOfIt` |
| a claimed file that may not be read just then is `exists` | `TestALibraryThatGoesBehindTheRenameKeepsTheClaim` |
| members that stand twice are taken, and those in other letters | `TestADocumentThatCanBeReadTwoWaysIsNone`, each time |
| the console does not ask for the file's own path | `TestTheConsoleAsksForTheProofTheFileNames` |
| the console does not ask again as it saves | `TestAProofNamedWhileAnAddWaitsRefusesTheAdd` |
| `library add` does not ask for the file's own path | `TestLibraryAddAsksForTheProofTheFileNames` |
| one sign is let through as a session begins | `TestNamesTheStorageCanNeverConfirm` |
| one sign is let through before a file is placed | `TestANameTheStorageCanNeverConfirmIsNotPlaced` |
| a session tries the rename of a disk in place of a claim | `TestStorageThatKeepsNoClaimIsRefusedAtOnce` |

The first fourteen breaks of the table further up were made again on this code, and each was noticed.

Two tests were mended on the way. The cases of `TestOnlyAProofThatFitsMakesAFileStored` come in no fixed order, and
since the first of these changes every case behind its document of the future was refused for that alone. A break of
what another case is there for was noticed in 11 or 12 of 20 runs. That document comes last now, and each of the same
three breaks was noticed in all 20. And when the doubt that keeps a sync from speaking for a file was taken apart
piece by piece, no test missed the claim on the file's path. It is needed where a mount shows a file only after the
start's look, once its cache has brought it to the storage. `TestAFileAMountShowsLateIsNotCalledStored` asks for it.

Two more faults came out as the finished code was read again, each in a test that failed first:

- A claim that could not be read hid those behind it in its session. Their files had no receipt again after a start, and
  their paths were free for another session. Each record is read for itself now
  (`TestAClaimThatCannotBeReadHidesNoOther`).
- A file the database knows as another session's was answered only once all that waits in its library folder was asked,
  though the answer does not turn on that. On a disk that syncs no folder that is every file ever received there. It is
  answered first now (`TestAKnownFileAsksNothingOfWhatWaits`).

What stays: with `upload.receiverProofFile` and `upload.stagingDir` both taken out, or the second one changed, the
claims are out of sight, so the README says to leave the folder as it is. And a build of `main` from between part 2 and
this one knows nothing of a receipt's proof, and must not be started on the same data again.

Three orders of events were found on reading and are left as they are, since each needs several rare things at once:

- Another folder comes first in the library and the first one comes back, both between two looks at the proof, which
  come once a minute. If the program listed the other folder in that time, its document can speak for a file of the same
  path and size that waits here.
- A session placed its file with the setting and ended, a power cut took the receipt, the bridge starts without the
  setting, and the mount shows the file only after the start's look. A second, older session of the same file can then
  call it `stored` by a sync.
- A claim of a file that landed cannot be looked at after a start, since the mount answers with an error just then.
  Until that session goes on, its bytes do not count in the backlog, which can then pass its limit by as much.

### Left to later changes

- The program that asks the storage and writes the document, and the half that sends music.
- A run of the finished code on a real mount. What is above was measured on one before the code was written.
- Any library folder but the first.
- The iOS app's copy of `PROTOCOL.md`. The app uses none of these routes, and `ProtocolVersion` stays 1.
