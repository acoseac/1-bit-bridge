## 2026-12-27 — B1848: an interrupted or failed folder upload is carried on from the page

The upload page tells the operator to choose the same folder again to carry an interrupted upload on. Three faults kept
that from working. Each has a commit of its own, in the order below.

### Both pickers take the same choice again

The pickers answer `change`, and held their last choice until the page was reset. For the choice an input still holds,
WebKit sends `cancel` and no `change`. The review with its Upload button is hidden once the files begin to go up, so
after a stop or a failure nothing on the page moved.

`stageFromInput` copies the files, clears the input and stages the copy. In that order: an input forgets its files when
its value is cleared. `resetUpload` no longer clears the inputs, which are empty by then.

### A folder with files the bridge leaves out resumes

A session holds the files the server took. The pre-flight for duplicates then deletes it and makes a smaller one,
without the tracks the library has. The page compared every file that was chosen with every file of the session, so one
`.log`, one PNG cover or one known track made the two differ for good, and the whole folder went up again beside the
bytes already staged.

- **A session carries the mark of the whole choice it was made from, `pick`.** It is the SHA-256 of `sessionKey` (the
  path, size, modified time and fingerprint of each file) over everything that was chosen. The page takes it before the
  pre-flight leaves anything out and sends it with both creates. The server keeps it in the manifest, gives it back with
  the session and compares it with nothing. It takes 64 lower-case hex digits or no field at all; anything else, an
  empty string too, is a 400 for the whole request. An older bridge passes over the field, in a request and in a
  manifest. A list of the files left out was not kept instead: the mark says as much in 64 characters, and the operator
  was told of them as the session was made.
- **One function says whether a session was made from a choice, `isSessionOfPick`.** Where the session has a mark, the
  two marks are equal. Where it has none, made before this change, its files are compared as they were. The match that
  resumes and the one that explains a changed overwrite box both ask it.
- **A session with nothing staged is passed over.** A Cancel or a failure between the first create and the pre-flight's
  delete leaves a session that still holds the tracks the library has. A resume runs no pre-flight, so it would add each
  of them a second time. The page does not delete such a session: an offset the server could not read is listed as 0,
  and another tab may be sending to it. Discard it and the sweeper take it away.
- **The run keeps every file that was chosen.** The smaller list took their place before the second create had answered,
  so where that create was refused, Upload offered fewer files than were chosen. What the pre-flight leaves is now only
  what the second create declares.
- **The page says what a resumed upload was made without**: how many of the chosen files were left out when it began.
  And where a known track stands beside a file the bridge does not take, the page says that every file the bridge takes
  is in the library already, below the list of the files it refused, and asks for no second session.

### Two files at one path have no identity

The server keeps the first of two files declared at one path, and the page sends the last. The session then records one
file and holds the other's bytes, so such a choice gets no mark. That alone was not enough. The session still recorded
the first file's fingerprint, so that file, chosen by itself, matched it by its files and finished the other's bytes:
the library got `NEW:0123old:4567old:89abold:cdef`. The page before this change did the same. Such a choice now has no
fingerprints either, and whatever is chosen next starts over. A session an older page made that way cannot be told
apart, and stays until it expires.

### A failed upload keeps its session

A stop put its session on the page's list of interrupted uploads. A failure did not, and Try again was offered for one
refusal alone, `root_not_mounted`. After a dropped connection the same files began a second session from zero, and only
a reload found the first.

- **`keepUploadSession` serves a stop and a failure alike.** The session goes on the list at once, and the list is read
  back. Try again is offered after every failure of an upload whose session was made, below the failure's own words. No
  retry mends some of them (uploads switched off, a console signed out), and those words stand above the button.
- **Only a session's own read proves it gone.** A commit into the data directory and a chunk for a file the session does
  not have answer `not_found` too, the session standing. So after a `not_found` from either, the page reads the session
  once (`readUploadSession`). Where that read answers `not_found` as well, the session leaves the list and the run, the
  page says that the upload is no longer on the bridge, and there is no Try again. Any other answer keeps the first
  refusal and the session. A session that a choice matched and that turns out to be gone is no failure: the files go up
  as a new upload.
- **The list is not read back after `root_not_mounted`.** `Manager.List` passes over a root it cannot see without saying
  so. Its answer would take off the list the very session that the volume's return carries on.
- **The words on a changed overwrite box compare the setting.** After the third commit, with two sessions of one choice
  on the bridge and the first of them gone, the page blamed the box, which nobody had changed. The fourth commit puts
  that right.

### Measured

The mark is taken on the page's own thread. For 10,000 files, a key of 2.58 MB, it took 49 ms (the median; 62 ms the
first time), and 10 ms for the 2,000 files a session takes by default, on node v22.22.1.

### Left as it is

- The banner asks for the same folder again over a session with nothing staged too, which no choice carries on. A
  failure before the first chunk has landed also says that what was sent is kept. Try again carries that session on; the
  same files start over, and lose nothing by it.
- After a commit whose answer was lost, the page may list a session the server has removed, until it next reads the list
  or the session. The same folder chosen before the bridge has indexed the files goes up again. The commit then finds
  them there and, unless the overwrite box is ticked, leaves them as they are.
- Any read of the list while a volume is away (a navigation, a Stop, a failure with another code) takes that volume's
  sessions off the page until a read after its return. An answer that named the roots it passed over would let the page
  keep them.
- Of two sessions of one choice, the first of them gone, the second is not carried on: the files go up as a new upload.

### Tests and controls

The tests in `upload_carry_on_test.go` run the shipped page under node against the console's real handlers. The fake
inputs send no `change` for the choice they hold, as WebKit's do not, and forget their files when they are cleared. A
request can be dropped unserved, or served with its answer lost. No browser was used.

- `TestTheSameChoiceAgainIsTakenByBothPickers` and `TestThePickersForgetTheirFilesOnceCopied`.
- `TestAFolderWithFilesTheBridgeLeavesOutIsCarriedOn`: a PNG beside a FLAC, and a known track beside a new one, each
  chosen again on a fresh page. `TestAChangedChoiceStartsOver`: a file added, one taken out, the PNG changed in place at
  its size, the overwrite box, and two files at one path, in the other order and the first of them alone.
- `TestASessionWithNothingStagedIsPassedOver`, `TestARefusedSecondCreateKeepsTheWholeChoice` and
  `TestAChoiceWithNothingNewMakesNoSecondSession`.
- `TestAFailedUploadIsCarriedOnFromThePage`: a chunk answered 500, a chunk whose connection drops, a commit answered
  `not_found` with its session standing, and that with the session's read failing too. Each runs with the list's read
  held and with it failed, and is carried on by Try again and by the same files: sixteen cases.
- `TestAnUploadTheBridgeNoLongerHoldsIsSaidGone`, `TestAGoneSessionBesideAnotherOfItsChoiceIsNoChangedSetting`,
  `TestACommitWhoseAnswerWasLostAddsNothingTwice`, `TestAFailureOfAnUploadThatLostThePageChangesNothing` and
  `TestAVolumeThatWentKeepsItsUploadOnTheList`.
- On the server, `TestCreateKeepsThePickAsItCame`, `TestCreateRefusesAMalformedPick`, `TestUploadSessionCarriesItsPick`
  and `TestUploadCreateRefusesAMalformedPick`.

All seventeen were red on the code before the part they belong to; the cases of theirs that were green there are guards.
The pins of B776 and B797 that held the stop's old words, or `root_not_mounted` as the one code with a retry, hold the
new decision.

Nineteen controls, each one change on a clean tree with its failing tests predicted first, were all red. Each ran the 75
tests of the console's upload files, and the two on the server the tests of `pick` in `internal/upload` as well. One
case was red that had not been predicted: with a server that does not keep the mark, a folder with a file taken out
resumes, since its session is then matched by its files.

- The mark: taken over the files the server accepts; taken after the pre-flight; left out of the second create; not
  asked by the match that explains the overwrite box; sent for two files at one path; left out there with the
  fingerprints kept; any text taken by the server; not kept by the server.
- The rest of the match: a session with nothing staged taken; the smaller list put back as the run's files.
- The failure: its session not listed; a commit's `not_found` taken for proof; the list read back while the volume is
  away; a stale read let ask for another then; the overwrite box blamed whatever the other session's setting is.
- A session that is gone: off the list only while its run owns the page; the line that it is being continued left up; a
  Stop said in place of it.
- The inputs not cleared.
