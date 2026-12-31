## 2026-12-31 — B2023, the sending bridge: one batch of files in one upload session

A bridge at home is to copy its owner's music to their library in 1-bit Cloud. The sign-in came first; this is the part
that sends: `Send` in `internal/cloudcopy` takes a small list of files, computes their SHA-256, brings them through one
session of the routes under `/v1/uploads/sessions` and answers one outcome for each. Nothing calls it yet. Choosing the
files, asking for room, keeping the job on disk, waiting for a full library and the page are changes of their own.

The hazard: later changes will tell somebody "Copied", and will delete the only good copy at home on the strength of it.
So `copied` is said of one thing only. The library answered `stored` for exactly this path and size, with the SHA-256
this run computed from its own reading of the file, and after that answer the file at home was still the same one.
Everything else has a name of its own, and what nobody can know is `unknown`.

### How the order was found

- **When is a file still the same?** Size and modification time miss a tag editor that keeps the size and puts the time
  back. The identity (`os.SameFile`) misses a rewrite in place. The system's change time catches both, but Windows gives
  none and FAT keeps it equal to the modification time. So all four are asked, before and after the reading for the
  digest, before a file's first chunk, after its last, and once more at the end of the run.
- **Why at the end, and not with the library's answer?** An earlier draft looked at each file as the answer named it.
  But after a restart every file is read after that answer, one by one, and a file that the commit failed is sent again.
  Where somebody is listening that takes hours, and a file already called copied could change in them. So one look at
  all of them ends every run (`lastLook`), also one that is stopped, before the outcomes are saved.
- **A commit goes on when its sender is gone.** So one without an answer is asked for again on the same session, for as
  long as the caller waits. Sent anew in a second session, the files the first one had brought in would come back as
  `exists`, since the library has a receipt for them from another session, and that word says nothing of their bytes.
- **A session that is not there any more may have ended with an answer that was lost.** The library keeps that answer for
  seven days, so a 404 asks the commit before it is believed.
- **A create whose answer is lost may have left a session behind.** Each create carries a new mark in the field
  `fingerprint`, and only a session with that mark is taken up. Another session of the same token may belong to a copy
  of this bridge's data directory.
- **Four saves, each before the request that rests on it:** the mark before the create, the ids after it, the commit
  before it is asked for the first time, the outcomes before the session is deleted. The bridge can stop anywhere
  between them.
- **After a restart every file is read again** before it is sent on or called copied. The times in the record prove
  nothing about what happened while the bridge was off. A file with another digest than the record's is `changed`, and
  so is one whose digest the record has lost. The first draft called that one copied, on the record's word alone.
- **A second commit's answer replaces what the first one said of a file.** The library can have lost it since.

### What was rejected

- **A digest from the caller, or the record's.** Either would let an old reading vouch for a new file.
- **Going on from the bridge's own offset.** After any interruption only the library knows what it kept.
- **Taking a bare 401 for the end of the sign-in.** A proxy or a captive portal can answer one. It counts with the
  library's own code, `unauthorized`; a refusal without a code came from something in between and is "not reached".
- **Waiting here for a full or a busy library.** The caller knows what else it has to do, so the kind of error and the
  wait the library asked for are handed on.
- **`http.Client`.** It follows redirects unless it is told not to. The engine asks the transport itself, which has no
  such idea.
- **A watch over single bytes of a chunk.** HTTP/2's pings find a dead line, and a slow one is given ten minutes for a
  chunk of 4 MiB.

### What the code needed for it

- A transport may go on reading a request's body after the answer has come. One buffer serves the whole session, so a
  late read would have found the next chunk's bytes in it. The buffer is lent to one request at a time and taken back
  when that is over (`lent`).
- Closing the idle connections leaves the one that a request given up still holds. Each connection is therefore closed
  with the run itself.
- An answer that broke off and one that is no JSON are two things: after the first nobody knows what the library did,
  after the second it did not answer what was asked. `encoding/json` tells them apart only by the kind of its error
  (`unread`).
- `TestEveryConfigWriterTakesTheConfigLock` takes every call named `Save` for a write of `bridge.yaml`, so the caller's
  function is called `SaveRecord`.

### How it was checked

The tests run against the real receiver, `internal/upload`'s manager behind the handlers of `internal/api`, over TLS and
HTTP/2, and the plain cases over HTTP/1.1 too. A proxy in between drops, cuts, holds, repeats and alters what passes.
After every run, whatever was broken, the same things have to be true: a file called copied is in the library as it was
at home at the last look (the DELETE that closes the session comes after it, and there the tests change nothing), every
file is closed, and the token is nowhere but in its header. Where the run was done, its last save says
what it answered, and no session of its own is left. `TestTheBridgeCanDieAnywhere` ends the bridge at every step of a
run, starts it again from the record and compares what was sent. `TestManyThingsGoWrongAtOnce` breaks requests, ends the
bridge and changes the files at home, all at random from fixed seeds, until each batch is done.

Each break below was made alone, on a copy built in through `go test -overlay`, and its test failed:

| Break | Test |
|---|---|
| `stored` is copied, whatever its digest | `TestTwoDigestsThatChangedPlaces`, `TestStoredWithoutADigestIsNotCopied` and `TestEveryOutcome` |
| no look at the file after the commit | `TestAFileThatChangesAtHomeIsNotCopied` and three more |
| that look taken with the answer, not at the end of the run | `TestTheLastLookComesAfterTheLastReading` and `TestAFileThatChangesWhileAnotherIsSentAgain` |
| the files sent again after a lost commit | `TestACommitIsAskedForUntilItAnswers`, `TestACommitThatTakesLong` and five more |
| a session with another mark taken up | `TestTwoSendersWithOneToken` |
| copied after a restart without reading again | `TestWhatIsCopiedIsReadAgainAfterARestart` and three more |
| a record that has lost a digest believed | `TestARecordWithoutADigestProvesNothing` |
| a changed file sent anew on the old one's record | `TestAFileThatChangedWhileTheBridgeWasDown` |
| the sign-in not compared | `TestNothingGoesOutUnderAnotherSignIn` |
| a bare 401 read as signed out | `TestAnAnswerOfSomethingInBetween` |
| the bridge's own offset, not the library's | `TestAnAnswerThatDoesNotCome` and, for a chunk's answer, `TestAFileThatDoesNotMove` |
| the change time not compared | `TestAFileThatChangesAtHomeIsNotCopied` |
| no save before the create, the commit or the delete | `TestTheStepsOfARun` and `TestTheBridgeCanDieAnywhere` |
| a failed save goes on | `TestASaveThatFailsEndsTheRun` |
| a 404 believed at once | `TestASessionThatIsNoLongerThere` |
| one mark for every create | `TestACreateThatEndsAfterTheListing` |
| the first commit's word stands | `TestTheLastCommitHasTheLastWord` |
| a redirect followed | `TestAnAnswerOfSomethingInBetween` |
| the token sent without https | `TestTheTokenGoesOverHTTPSAlone` |
| the buffer not taken back | `TestARequestThatIsOverReadsNothingMore` |
| a word nobody knows is copied | `TestAWordNobodyKnows` |

Then a small program broke `session.go`, `library.go` and `digest.go` in 501 places, one at a time: a condition always
true or never, a bound moved by one, a statement left out. That found what nobody had tested, among it the https address,
the late read of the buffer, the bound of each kind of answer, a list that breaks off, a file nobody closes, a file that
changed before there was a session, and a record with every outcome in it, which was not to be saved again. Twelve are
left that no test notices: errors that the ended context repeats, branches nothing reaches, a second guard beside the
first, answers `PROTOCOL.md` rules out, and a reason of exactly 200 characters.

### Left open

- The engine says "signed out" where the library refuses the token, and leaves the sign-in as it is. The part that calls
  it has to end it.
- On Windows, and on FAT, an edit in place that keeps the size and puts the time back goes unseen.
- A file that changes after its last chunk, while others are still being sent, is brought in as it was. It is `changed`
  here, and its new form comes back as `other`, since a receiver replaces nothing.
- A file that another session of the same token stored in the meantime is `other` too. A check of the library then tells
  its digest.
- Every run that starts from a record reads its files again, so a batch should be small.
- A session that a late create makes, after this bridge has looked for it, stays empty until the library removes it a day
  later.
- Not tried: a library across the internet, Windows, macOS, and a FAT disk.
