## 2026-12-31 — B2023, the sending bridge: the copy of what one plan says

A bridge at home can now copy music to its owner's library in 1-bit Cloud. A press on its console starts the copy of the
plan that was looked at. The bridge sends that plan's files batch by batch, waits where the library cannot take more,
goes on after a restart, and can be paused, resumed and cancelled. Six routes under `/api/cloud-copy/copy` start it,
steer it and say what became of each file. The switch is off by default, and the console has no page for it yet.

There were two hazards. The bridge holds a token that adds music to somebody's library, and a file that was sent cannot
be called back from here. And somebody reads "Copied", and deletes the only good copy at home.

### What the copy rests on

- **The press names the plan by a random id.** The time a plan was made can be the same for two, and the number of its row
  is given again by a later database. What goes out is what that plan calls to send, and nothing else.
- **What the library had by a receipt is compared, and never sent**, also where the library has lost it since. Whoever
  pressed was shown that it is there, and by a receipt for bytes that nobody had compared yet.
- **What the next step goes by is on the disk before that step.** The outcomes of a batch and the end of its record are
  one transaction: with two, a crash in between sends the batch again or forgets what became of it.
- **"Copied" keeps the time at which it was said.** The engine writes that time beside the outcome. A run that finds every
  outcome in its record hands it on, so a file that was copied before a crash is not dated after it.
- **A file is judged only while its library folder is there.** A disk that goes away in the middle makes its files
  unreadable, and another one in its place makes them changed. So the folder is looked at once more before either is
  written down. Where it is away, empty or another one, the run ends with its session kept, and the copy pauses and names
  the folder.
- **Nothing of the music is read on the planner's own goroutine.** A read of a share can hang in the kernel for good. A
  press has to end the copy all the same, and a sign-out has to remove its database.
- **`received` is no end.** A library on remote storage can take hours until it has stored a file. It is asked again after
  one to five minutes, and the file at home is read once more before it is called copied.
- **A cancel is on the disk before anything else is done about it.** Then the record goes, and last the session that it
  named is given up by one request. In any other order a crash brings the copy back, or has a later start ask for a
  session that nobody knows any more. Where that one request does not arrive, the library ends the session after a day.

### The repairs that came with it

- **An answer without `X-Bridge-Protocol` is not the library's.** The old code believed a portal's 401 with the right
  body, and ended the sign-in for it. A 404 called the library one that takes no copies.
- **A library that cannot just now is waited for on the session there is.** Such an answer to a commit used to count
  toward the two that make a file `failed`. Now only two commits in a row that settled nothing do, so a library that takes
  one file a commit gets them all.
- **A folder counts as an album's own by the songs that play from this bridge's disks.** An album whose songs partly play
  from another device took pictures along from a folder that was not its own.
- **Each plan has a random id**, which the pages of its files carry. A page from before a sign-out was answered with the
  files of the next plan.

### What was rejected

- **A sync with each commit of the database.** SQLite's `NORMAL` leaves a commit in its log to the system, and `Send`
  needs one that is on the disk. But the walk of a plan makes one commit for each folder. For 200,000 files in 20,000
  folders all writes of a plan took 7.2 and 8.0 seconds with `NORMAL`, and 25.4 and 25.6 with `FULL` (two runs, a
  throwaway test, ext4 on an SSD). A disk with a slower sync pays more for each of those 20,000. So the parts of a plan
  keep `NORMAL`, and the copy's writes and a plan's last word have a connection of their own with `FULL`. One write of the
  copy, for a hundred files, took 1.3 to 2.0 ms there, the longest 19 ms. The folder needs no sync of its own: with the
  first commit of such a connection SQLite syncs it too, as a trace of the system calls showed, also after a restart.
- **Waits of the copy's own.** What a plan and a copy both ask of a disk and of the library has one owner now (`task`).
  Only what comes after an answer that is none differs: a plan gives up after eight, since somebody looks on, and a copy
  waits for a day.
- **Sending a file again whose fate is unknown.** The library is asked first, and only `absent` has it sent.
- **An identity of the library folder that is kept over a restart.** Inode and device numbers change with a mount.

### What the code needed for it

- A read that was given up can still write into its buffer. So each read of a file for the engine goes into a buffer that
  is dropped with it, and is copied from there.
- The engine opened a file through its caller, and the caller went by the path. It now opens below the library folder
  (`os.Root`), and looks for links once the file is open, so none can come in between.
- Whoever pressed is answered in the same step that shows the new state. Before that, a plan that was begun right after a
  cancel left the cancel's page waiting for five seconds.
- A press that ended a request was first logged as a library that cannot be reached.

### How it was checked

The library of the tests is the real receiver over TLS, with a script in front of it for what it does not answer by
itself. One scene has every outcome that needs no fault of the library: a song that is sent in several chunks, one that
is stored late, compared files that are the same, another one or gone, one that changed and one that is away for good. A
copy of it takes 114 steps: the moments before and after each write and each request. The tests end the bridge at each of
them, once more a few steps later, and pause, cancel and sign out at each. Every time the copy has to come to the same
end: no byte sent twice, no session left behind, no file called copied by another word or at another time than the disk
had.

With the race detector they take every 17th of these cases, and every 7th on Windows. All of them together had cost 857
seconds of processor time there, against 318 for all the tests from before.

The bookkeeping alone, in a database of 200,000 files (`TestALargeCopy`): 10,000 were left and 20,000 received, which
the library was asked about three times, and one small file was sent. That took 0.7 seconds and 332 writes, on a file
system in memory. The copy held at most 9.4 MiB more than before it began, 8 of them the two buffers of a chunk.

Each break below was made alone, on a copy built in through `go test -overlay`, and its test failed:

| Break | Test |
|---|---|
| whatever plan is ready is copied | `TestTheConsoleCopiesAPlan` and `TestWhatAPressOnACopyIsRefusedFor` |
| a compared file that is gone there is sent | `TestWhatAWordOfTheLibraryComesTo`, `TestTheBridgeCanDieAnywhereInACopy` and eleven more |
| a recovered outcome is dated anew | `TestAnOutcomeKeepsItsTime` and `TestTheBridgeCanDieAnywhereInACopy` |
| a cancelled copy goes on after a restart | `TestTheBridgeCanDieInACancel` and `TestASessionThatACancelLeavesBehind` |
| a cancel is answered before the disk has it | `TestTheConsoleCancelsACopy`, `TestACancelAtAnyMoment` and four more |
| a file of another group is sent | `TestACopyOfAPlan`, `TestThePagesOfACopy` and four more |
| the outcomes and the end of the record in two steps | `TestTheDiskKeepsEachWord` |
| `received` is called copied | `TestTheDiskKeepsEachWord`, `TestTheBridgeCanDieAnywhereInACopy` and nine more |
| a file is not read again before it is called copied | `TestAFileThatChangesInACopyIsNotCalledCopied` and `TestADiskThatHangsInTheMiddleOfACopy` |
| files are judged while their folder is away | `TestADiskThatHangsInTheMiddleOfACopy` and `TestALibraryFolderThatGoesInTheMiddleOfACopy` |
| the old token after a sign-out | `TestASignOutAtAnyMoment` and two more |
| a new session for `unknown` unasked | `TestTheOneLaterTry`, `TestWhatAWordOfTheLibraryComesTo` and one more |
| a third try | `TestTheOneLaterTry`, `TestWhatAWordOfTheLibraryComesTo` and one more |
| a day without the library ends the copy as finished | `TestADayWithoutAStepForwardPausesTheCopy` and `TestALibraryThatStoresNothingPausesTheCopy` |
| the first `not-available` pauses the copy | `TestALibraryThatCannotJustNowIsWaitedFor` and three more |
| `failed` at the second commit, although it settled a file | `TestALibraryThatBringsInOneFileACommit`, `TestALibraryThatTakesOneFileACommit` and two more |
| a link is sent | `TestAFileThatChangesInACopyIsNotCalledCopied` |
| the copy is written without a sync | `TestWhatCannotBeMadeAgainIsOnTheDisk` |
| a database of version 1 is read | `TestAnotherFileInThePlansPlace` |
| serve hands nothing over | `TestServeGoesOnWithACopyThatItsStopInterrupted` |
| the routes answer on the home-network socket | `TestTheHomeNetworkIsOfferedNoCloudSignIn` |

The break in two steps, `received` called copied by the copy itself, and the missing sync had stayed green at first. The
tests that see them now came from that.

Then a small program broke every changed line of this package, one at a time: 843 breaks. What no test noticed was looked
at one by one. About 50 are left: a second guard beside the first, a return whose work the next step does again, and what
only makes a run shorter.

Three faults came out of these tests while the copy was built. A library folder that was exchanged in the middle of a file
had other files of its batch sent twice. An unknown refusal of the library in a check counted as not reached. And a copy
that was cancelled in its later tries could not be begun again.

### Left open

- What is exchanged before a file is first opened, and keeps its size and its time, goes unseen.
- The day without a step forward is counted from the first wait, and begins anew with a restart.
- Files that are under way at a cancel get no outcome. They count as left, and another copy of the same plan takes them.
- `PROTOCOL.md` has a sender stop with a file that is complete and fails at a second commit. Here that holds once two
  commits in a row have settled nothing.
- Not tried: a library across the internet, or one on remote storage. For Windows and macOS the code was built and vetted
  here, and not run.
