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

- A read that was given up can still write into its buffer. So a file is read into a buffer of the copy's own, and what
  the engine gets is copied from there. Such a read ends that go at the copy, and the next one has another buffer.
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
them, once more a few steps later, and pause, cancel and sign out at each. After an end of the bridge and after a pause
the same copy goes on, and has to come to the same end with no byte sent twice; after an end of the bridge no file may be
called copied by another word or at another time than the disk had. After a cancel or a sign-out the next copy begins
anew, and may send a part again that had arrived. There the tests hold that the library hears nothing more of the first
copy than the end of its session, and that the next one brings in what is missing.

With the race detector they take every 17th of these cases, and on Windows every 7th, and besides the first of each kind
of step that this passes over. All of them together had cost 857 seconds of processor time with the race detector,
against 318 for all the tests from before.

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

### Round 2: what the review found

- **A file that was copied before a restart could become "not known", and lose its time.** Where its record held another
  file that was still to be sent, the run never came to read the copied ones once more, and answered without them. Every
  run does that now before it answers, and the file keeps its first time.
- **The library's last word counts, also on the files of an earlier run.** A commit that is asked for again after a
  restart speaks of them once more. That was passed over, and a file stayed "copied" that was gone there by then, or had
  other bytes.
- **What the tidying keeps goes by the copy on the disk.** It went by the one that is shown. So a new copy whose first
  write failed cost the last one its files, and after a restart nothing could be read any more. Which copy is on the disk
  is said now by a write that went through, by the reading at the start and by a sign-out, and by no press.
- **Whether the plan still holds is asked after each wait, and before each file is opened.** Hours can lie between the
  look before a batch and the last of its files: a wait for room, or the files before it. Music went out of a library
  folder that had been taken out of the bridge meanwhile. A file that is being sent goes on to its end.
- **What ended a reading wins over what was found after it.** A disk that hung in the last look left its files
  `unreadable`, and the reason was lost. Now the copy pauses with the folder for its reason, and the next run settles
  these files from the record.
- **"Paused" is a promise about the next start, so it is said once the disk has it.** It was shown at the press, also
  while the write failed or hung, and a restart then went on with the copy. Until the write is through the state is
  `pausing`, whoever paused the copy, and it is tried again as a cancel's is.
- **A close can hang as well.** It was the one call to a disk of the music without a bound, and held up a cancel and a
  sign-out. It has the bound of the others now. Where that gives up before the close has begun, the close goes beside it,
  so that every file is closed, and once.
- **A chunk that arrived without its answer is a step forward.** The day after which a copy pauses had run on through it.

One question had no fault behind it: whether a read that was given up can write into a buffer that somebody reads. Each
ends that go at the copy, and of the 36 that the tests of the package give up none is followed by another read of the same
go. That stayed as it was, and has a test.

Three tests had shown less than they said:

- The links that took a file's place named their target by its whole path, and `os.Root` follows none of these, so that
  check could not have failed. There are others beside them now that name it from where they lie, and every chunk that
  went out has to be the plan's file.
- The database of another version lacked tables as well. It is one now that the bridge made itself, with another number.
- With the race detector no death, pause, cancel or sign-out had come right after a write: none of the steps that it took
  was one. The tests count now at which kind of step the end really came, and fail where one kind had none:

| The ends that came, of the cases taken | the bridge dies | dies again | pause, cancel and sign-out, each |
|---|---|---|---|
| with the race detector | 8 of 8 | 6 of 7 | 8 of 8 |
| the choice for Windows | 17 of 17 | 15 of 16 | 17 of 17 |
| the choice for macOS, and Linux without the detector | 114 of 114 | 107 of 114 | 114 of 114 |

All three were counted on Linux. Where the bridge does not die again, the copy had come to its end before that.

Two tests failed by chance. `TestASignOutRightAfterAPress` did in 2 of 400 runs, since it did not wait for the sign-out
that it asks for. It does now, and did not fail in 2,000. `TestMemoryDoesNotGrowWithAFile` did once, in the last check
with the race detector. It counted garbage too, and the more is live, the more of that the collector lets add up. The
connections that earlier tests have closed stay live for half a minute and more: 171 MiB, when all tests ran in one
process. It looks at what is live now, which grows by 6 to 9 MiB over a file of 1 GiB, and an engine that keeps an eighth
of each chunk is seen.

The breaks of this round, each alone and on a copy as before:

| Break | Test |
|---|---|
| what was copied before a restart is not read again | `TestARestartWithAFileStillToSettle` |
| nor judged anew by the commit | `TestARestartWithAFileStillToSettle`, `TestARestartWithAFileThatWasReceived` and `TestTheBridgeDiesBeforeABatchIsWrittenDown` |
| a word that the library repeats is dated anew | the same three |
| a press says which copy is on the disk | `TestTheCopyOnTheDiskKeepsItsFiles`, `TestAResumeThatTheDiskDoesNotTake` and `TestTheConsolePausesACopy` |
| a write does not say it | the same three and `TestACopyWhoseFirstWriteFailsLeavesTheLastOne` |
| the plan is not asked about after a wait | `TestNoMusicGoesOutOfAFolderThatWasTakenOut` |
| nor by the copy before a file is opened | `TestNoMusicGoesOutOfAFolderThatWasTakenOut`, `TestNoFileIsComparedOutOfAFolderThatWasTakenOut` and `TestAPlanThatDoesNotHoldStopsTheCopy` |
| the engine opens a file unasked | `TestNoFileIsOpenedPastTheCallersWord`, `TestTheStepsOfARun` and two more |
| the library is asked for its room before each file | `TestFoldersThatStayHaveNothingMoreAsked` |
| what ended a reading is lost in the last look | `TestADiskThatHangsInTheLastLook` and `TestAStopInTheLastLook` |
| and after a comparison | `TestAFolderThatIsAwayInTheLastLookOfAComparison` |
| what is found after a stop counts | `TestAStopWhileAFileIsSent` |
| `pausing` is shown as `paused` | `TestAPauseThatTheDiskDoesNotHave`, `TestAPauseAtAnyMoment` and eleven more |
| a close has no bound | `TestACloseThatHangs` and `TestAFileIsClosedBesideACallThatHangs` |
| a close that was given up first never begins | `TestAFileIsClosedOnce` and `TestAFileIsClosedBesideACallThatHangs` |
| a close is made again while it hangs | `TestACloseThatHangs` |
| a chunk that arrived without its answer is no step | `TestAChunkThatArrivedWithoutItsAnswer` and `TestAStepForwardWhoseAnswerIsLost` |
| a run's first look at its session is one | `TestAChunkThatArrivedWithoutItsAnswer` |
| what is opened is not held to what was seen | `TestAFileThatChangesInACopyIsNotCalledCopied` |
| the next go at the copy reads into the same buffer | `TestAReadingThatComesBackLate` |
| no end comes at one kind of step | `TestTheBridgeCanDieAnywhereInACopy`, `TestAPauseAtAnyMoment`, `TestACancelAtAnyMoment` and `TestASignOutAtAnyMoment` |

The reason after a comparison, what is found after a stop, and the close that is made again had stayed green at first.
The small program broke each changed line of this round too. Of the 94 breaks that could be built three are seen by no
test: a write that is spared where another press was faster, a guard beside the end of the reading, and a comparison of
two plans that cannot differ there.

### Round 3: three more that the review found

- **A pause or a cancel that came while the session of the copy before was being ended did not stop the new copy.** A
  cancelled copy can leave the record of its session on the disk, and the start of the next one ends that session first.
  No press cuts that request off, and nobody asked after it whether one had come. So the new copy was written down as
  `running`, and files went out while the console said `pausing` or `cancelling`. It is asked now (`copying.run`), under
  the lock and once a press ends the context again. An order that was replaced writes nothing more, asks the library for
  nothing and waits for nothing, also where the disk is full.
- **A file that the library had lost, and has again, was no step forward after a restart.** Two commits in a row that
  settle nothing make what is left of a batch `failed`. A file with an outcome in the record never counted as settled,
  also where a commit of this run had failed it and a later one stored it. So another file of its batch was given up one
  commit too early. It counts now, and no file counts more than once in a run: a library that loses a file and has it
  again by turns keeps no run going (`source.stands`, `source.settled`).
- **A library folder that was taken out of the bridge, and whose disk had gone too, paused the copy for that disk.** The
  plan does not hold any more then, so no resume helps, and the copy has to end as `stopped`. Where a disk of the music
  fails the copy, it is asked first now whether the plan holds (`copying.blames`): in the copy's own looks at a library
  folder, and where a file is looked at, opened, read or closed. What was settled by then is written down all the same.
  Where the bridge cannot say whether the plan holds, the disk stays the reason.

The tests are `TestAPressWhileTheSessionBeforeIsEnded`, `TestAFileThatTheLibraryLostAndHasAgain`,
`TestALibraryThatLosesAndStoresByTurns` and `TestAFolderThatWasTakenOutWithItsDisk`. An older one needed more than it had:
`TestAFileIsClosedBesideACallThatHangs` makes its copy by hand, and where a disk hangs there the bridge is asked now
whether the plan holds. What it requires is the same.

The breaks of this round, each alone, on a copy as before and with the whole package run on it:

| Break | Test |
|---|---|
| nobody asks whether a press came | `TestAPressWhileTheSessionBeforeIsEnded`, seven of its ten cases |
| it is asked before the session is ended, and not after it | the same seven |
| the order that was replaced says the last word once more | two of them, where a write fails |
| a press cuts the end of the session off | the other three, `TestAPlanRightAfterACancel` and `TestASessionThatACancelLeavesBehind` |
| a file of the record never counts | `TestAFileThatTheLibraryLostAndHasAgain` and `TestALibraryThatLosesAndStoresByTurns` |
| a file counts each time | `TestALibraryThatLosesAndStoresByTurns` |
| a commit that repeats the record is a step | `TestALibraryThatLosesAndStoresByTurns` and `TestARestartWithAFileStillToSettle` |
| the plan is not asked about where a disk hangs, where a file's library folder is away, or in the copy's own looks at one (each alone) | `TestAFolderThatWasTakenOutWithItsDisk` |
| a bridge that cannot say whether the plan holds pauses the copy for that | the same |
| every disk that fails is a folder that was taken out | the same and eight more |
| the plan is asked about after a look that succeeds too | `TestLibraryFoldersChangedInACopy` |

The small program broke each changed line of this round as well: 13 breaks, and the tests see every one.

One thing no test of the package can show: that it is asked for a press once a press ends the context again, and not just
before. Nothing lies between the two at which a test could press. With a step put there for a trial, the press was lost
in each of 50 runs where the question came before, and in none where it came after.

### Left open

- What is exchanged before a file is first opened, and keeps its size and its time, goes unseen.
- The day without a step forward is counted from the first wait, and begins anew with a restart.
- Files that are under way at a cancel get no outcome. They count as left, and another copy of the same plan takes them.
- A session can stay at the library: where the answer to its create never came, where the one request that ends it did not
  arrive, where its record could not be taken off the disk before the copy of another plan was written there, and after a
  sign-out. The library removes it itself once it took no chunk for a day.
- Not tried: a library across the internet, or one on remote storage. For Windows and macOS the code was built and vetted
  here, and not run.
