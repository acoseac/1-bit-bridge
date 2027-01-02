## 2027-01-01 — B2059: a sign-in to 1-bit Cloud belongs to whoever began it

Only the bridge's own console could sign it in to its owner's library in 1-bit Cloud. Soon a paired phone will do that from the
app, and several phones can be paired with one bridge, a visitor's among them. So the one sign-in has an owner now: the
console, or one phone by the id of its pairing. No route makes one for a phone yet. The routes to come call what is here and
have nothing left to decide.

### Whose it is

- **`cloud-copy.json` has one more field, `byToken`**, the id of the pairing that began the sign-in, empty for the console. It
  stays through every step, an ending, a forgetting and a restart included, until the place is free and the disk has that. The
  file's version stays 1, since no release has written one. A `byToken` that is not spelled as a pairing's id makes the whole
  file a damaged one. Read as "the console", it would hand a phone's sign-in to whoever stands at the bridge.
- **Every call says who calls (`Caller`).** The console may do everything, and the phone whose sign-in it is the same. Any other
  phone reads that the place is taken, and nothing more. Everything else it asks for gets one refusal, `ErrNotYours`, before
  what it names is looked at: a wrong plan, a missing one and the right one read alike.
- **It is asked again after every wait.** A sign-out waits for the disk and a page of a list for the database, and the sign-in
  can have changed hands by then. Such an answer says nothing of the old one or the new.
- **What an earlier sign-in left is for the console alone.** The plans and the last copy outlive a sign-out on purpose. No
  answer to a phone tells of them, and no refusal either. So a phone's new plan is not refused for a copy of another sign-in
  that never ended: that copy is called stopped then. The disk has that from the transaction that makes the new plan ready.
  With the plan written alone, the next start found the copy paused again and refused the console's next plan for it.
- **Only whoever began a sign-in reads its code.** Somebody else could approve it first, with an account of their own, and the
  owner's music would go there. The console reads which phone set the sign-in up, and that it waits for the approval there.

### It ends with its pairing

A visitor whose phone is unpaired must not keep the bridge signed in to the visitor's library. The bridge looks at the pairing
when it starts, at each press that has something asked or sent, as soon as this process has ended a pairing, and every 30
seconds, since `bridge token revoke` is another process. A pairing that is gone ends the sign-in as a sign-out does.

The service can answer during a look, which is no press. So what the look finds counts for the sign-in as it is by then: one
that the service has refused meanwhile is over, and stays over for that reason. Judged as it was before the look, it became an
ending without a grant, which the next start cannot read.

An expiry ends the sign-in when this bridge sees it. Extended after it was seen, the sign-in stays over; extended before, it
stays. No other trace of an expiry is kept on the disk.

The look reads `tokens.json` itself (`Store.Paired`). `List` and `Get` pass over a file whose size and date they know, and would
miss an end. They also take a file without a byte for an empty list, and would make an end up. A file that cannot be read
proves nothing, so it ends no sign-in. Meanwhile nothing goes on for that phone: each request to the account service and to
the library waits, each song before it is opened, and each removal of a plan, a copy or their database. Once the file can be
read, all of it goes on from where it was, with no press, and that time is no part of the day after which a copy pauses.

A row whose id is not twelve lower-case hexadecimal digits, or whose hash is not 64, makes the list one that cannot be read. A
pairing whose id was cut short is missing under its own name, and the sign-in would end for good. Every version of the store
since the first, of 2026-04-23, has written these two forms and no other. An upload token's id has another one, and is kept in
a file of its own.

A copy that has waited asks whether its plan still holds before it goes on. Somebody can have taken the library folder out of
the bridge meanwhile, and in the middle of a batch nothing else asks for that: the library would have been told to keep songs
of a folder that is no more part of the bridge. It asks after a wait for a look as well, with a list that reads well. Without
a wait it does not ask. One request goes out though the plan holds no more, the one that ends a session whose files are all
settled: it sends nothing, and without its answer the copy could not say what became of them.

An ending goes on all the same, and a pause, a cancel and a sign-out are taken as ever. A file that has just been sent gets its
last look too. That compares its size and its times, nothing goes out, and what has arrived is written down at once.

A `null` counts as a file that cannot be read, though the store writes one itself where the bridge stops and it found no file:
on a bridge that never paired a device, and after the file was deleted by hand. A phone's sign-in that meets a `null` is not
ended by it. It waits, with nothing asked or sent, until a device is paired, which writes a whole list, or until somebody signs
out on the console.

### Hearing of "Stop"

Whoever presses "Stop" for this bridge in the app ends the permission at the account service, and nobody tells the bridge. It
went on saying that it was signed in until it next asked the library for something, which can be weeks. Now its page asks once
when it is opened and once each time it is shown again, and only where the bridge is signed in.

The question is the `ack` that the bridge has sent before, which the service answers 204 for as long as the permission stands.
So an active sign-in keeps its `issue` in the file. One without it stays signed in and is not asked about. Only the 410 `over`
changes anything. Every other answer, and none, changes nothing and is not mentioned on the page.

The answer can take thirty seconds, and the page is answered after ten. The status says then that the question is still out
(`checking`), and the page reads it again every 15 seconds until it does not. That asks nobody else: the service hears one
question, however long its answer takes. A page that did not read on went on showing "signed in" after the permission had ended.

About a phone's sign-in the question waits for a look at its pairing. The last one can be half a minute old, and a phone that
was removed since would have its permission asked about. A pairing that is gone ends the sign-in, with no question.

### What was rejected

- **Saying that there is no library while the list cannot be read.** The plan and the copy would stop for good, for a reason that
  is not true, and a start would drop what was kept.
- **Having a press wait for the look.** The file can lie on a disk that does not answer. The press is taken, and what would go
  out for it waits.
- **Asking by a `redeem`.** It is answered 410 though the permission stands.
- **Asking the account service by a clock.** A bridge would then call home by itself, whether anybody looks at the page or not.
- **Refusing a phone's plan because of another sign-in's unfinished copy.** The refusal would tell of that copy.
- **Having the page's question wait for its answer.** The page gives a request up after 15 seconds, and would never hear it.
- **Asking whether the plan holds before each request.** That is a query of the index for every part of a song.
- **Telling a damaged row by its id and the beginning of its hash.** They are alike until the phone gets a new token.
- **Keeping the record of the session with an earlier sign-in's copy.** Nobody here has the token that could end that session.

### How it was checked

The tests reach the code from before through an adapter of their own, which gives the new calls to the old ones. The first six
fail there: another phone reads the code, the library's address and the files of a plan; the sign-in outlives its pairing; and
after "Stop" the bridge says that it is signed in. Three of the page's tests fail there, and six of the seven on reading the
list. The seventh, that nobody is told of a pairing that could not be ended, was true before.

The first version of the tests claimed more than it showed. Eight of the ten places that wait for the list could be taken out
with every test green, and so could the look before a plan, a start of a copy, a resume and a copy that goes on after a
restart. The code was right, and nothing held it there. `TestACopyWaitsForThePairingsAtAnyMoment` damages the list at each
step of a copy now, and the other places and looks have a case each in `TestPairingStoreReplaced` and
`TestPairingEndsTheSignIn`.

Six faults of the first version, and the order of one refusal, were found by reading it: five of timing, and one of a damage that
no case had. Their cases were committed failing, each before its fix:

| What was wrong | What failed before the fix |
|---|---|
| a late look ended a sign-in that the service had refused meanwhile | 7 of the 9 cases of `TestALateLookGoesByTheSignInAsItIs` |
| an open page never heard an answer that took longer than ten seconds | 6 of the 36 cases of `TestStopThenOpen`, and `TestTheCloudPageFollowsAQuestionThatIsOut` |
| a copy went on after a wait for the list though its plan no longer held | 8 of the 18 cases of `TestAPlanHasToHoldAfterAWaitForThePairings`, and 40 of the 110 steps of `TestAFolderGoesWhileACopyWaitsForThePairings` |
| an earlier sign-in's copy was paused again after a restart | the 5 cases of `TestACopyOfAnEarlierSignInStaysStopped` |
| the service was asked about a phone that was paired no more | 3 cases of `TestStopThenOpen` |
| a list with an id or a hash cut short counted as one without the pairing | 9 forms in `TestEachFormOfThePairingsFile`, and 12 cases of `TestPairingStoreReplaced` |
| another phone's look at the plan waited for the index before it was refused | the case of that in `TestWhoMayPress` |

Each break was made alone, in Go through `go test -overlay` and on the page in a copy of the tree, and what it should turn red
was written down first:

| Break | What failed |
|---|---|
| the owner is lost at the `ack` | 216 cases, in six tests |
| a phone's cancel looks at the plan's name before it asks whose the sign-in is | 92 cases, 31 of them in `TestWhoMayPress`: "no such plan" where it should be the one refusal |
| a phone's code stays in the console's answers | `TestWhoSeesTheCode` |
| the read trusts a file whose size and date it knows | `TestPairedReadsTheFileItself`, and the case of that file in `TestPairingStoreReplaced` |
| a list that cannot be read counts as one without the pairing | 38 cases of `TestPairingStoreReplaced`, one of `TestStopThenOpen` and every step of `TestACopyWaitsForThePairingsAtAnyMoment` |
| a list that cannot be read is answered as no library | 35 cases of `TestPairingStoreReplaced` and every step of `TestACopyWaitsForThePairingsAtAnyMoment` |
| a file without a byte counts as an empty list | 10 cases of `TestPairingStoreReplaced`, 12 steps of `TestACopyWaitsForThePairingsAtAnyMoment`, and one case each of `TestStopThenOpen`, `TestEachFormOfThePairingsFile` and `TestAPairingsFileThatIsNotThere` |
| a row with any id and any hash counts as a whole one | 9 forms in `TestEachFormOfThePairingsFile` and 12 cases of `TestPairingStoreReplaced`; with any id alone 11 of these, with any hash alone the other 10 |
| the owner is dropped as the ending begins | 30 cases, 10 of them in `TestWhoMayPress` |
| a start does not look at the pairing | 5 cases of `TestPairingEndsTheSignIn`, 2 of `TestPairingStoreReplaced` and one of `TestStopThenOpen` |
| a late look goes by the sign-in as it was when the look began | 6 cases of `TestALateLookGoesByTheSignInAsItIs` |
| an answer that ends the sign-in wakes nobody who waits for the list | the case of that in the same test |
| the question is a `redeem` | 35 cases of `TestStopThenOpen` and 11 in two others |
| a 404 counts as the end | the two cases of a 404 in `TestStopThenOpen` |
| the question is asked with no look at the pairing before it | 3 cases of `TestStopThenOpen` |
| the status does not say that the question is out, or whoever asks is told only once it is given up (each alone) | 8 cases of `TestStopThenOpen` |
| an answer that arrived before a sign-out, and is taken up after it, ends the sign-in once more | the two cases of that in `TestStopThenOpen` |
| a phone is shown what an earlier sign-in left | 4 cases of `TestWhoMayPress` |
| a sign-out and a list answer without asking again after their wait | the two cases of `TestWhoMayPress` in which the sign-in changes hands meanwhile |
| another phone's look at the plan reads the index first | the case of that in `TestWhoMayPress` |
| the store tells nobody that it removed a pairing | `TestTheEndOfAPairingIsTold` and 13 cases of `TestPairingEndsTheSignIn` |
| no look at a plan, at a copy that begins or goes on, at a sign-in (each alone) | 1, 3 and 13 cases of `TestPairingEndsTheSignIn`, and for the sign-in 17 more in two others |
| one of the ten places does not wait (each alone) | from 1 to 39 cases of `TestPairingStoreReplaced` and `TestACopyWaitsForThePairingsAtAnyMoment` |
| a copy goes on after a wait without asking whether its plan holds | 8 cases of `TestAPlanHasToHoldAfterAWaitForThePairings` and 40 steps of `TestAFolderGoesWhileACopyWaitsForThePairings` |
| it asks only where the list could not be read | the 4 cases of the first in which the list reads well and a look is under way |
| it asks before each request, without a wait | one case of `TestNoMusicGoesOutOfAFolderThatWasTakenOut` |
| a full library pauses the copy whatever its question for the room heard, or the end of a settled session waits for the plan too (each alone) | 4 cases each of `TestAPlanHasToHoldAfterAWaitForThePairings` |
| the plan that is ready is written without the copy that it stopped, or with the record of that copy's session (each alone) | the 5 cases of `TestACopyOfAnEarlierSignInStaysStopped` |
| the two are written one after the other | the case of that test in which the disk refuses the copy and the bridge starts again |
| the time without a readable list counts for the copy's day | the case of a wait that is longer than a day, in `TestPairingStoreReplaced` |
| a list that can be read again, and lacks the pairing, ends nothing | the case of a `null` and then a list without it, in `TestPairingStoreReplaced`; no test before that case was added |
| the page asks without a sign-in, does not ask when it is shown again, or drops an answer that came beside a press (each alone) | `TestTheCloudPageAsksWhetherThePermissionStands` |
| the page rests though the question is out, passes over the answer that says so, asks the service again, waits long after a look that failed, or has two clocks (each alone) | `TestTheCloudPageFollowsAQuestionThatIsOut` |
| the page keeps an older code beside a phone's sign-in, or offers no Cancel (each alone) | `TestAPhonesSignInOnTheCloudPage` |
| the new route skips the home network's refusal, or takes any body (each alone) | `TestTheHomeNetworkIsOfferedNoCloudSignIn`, `TestAPressTakesNoOtherBody` |

Four breaks did not do what was foreseen. Without its look at the pairing, a start still has one where a copy goes on, since a
copy asks for its own; with both taken out, those cases fail too. The console gets the phone's name from the look at a sign-in,
so `TestWhoSeesTheCode` fails without that one. The page's second clock failed nothing until a check counted them: it shows
only to whoever leaves the page before the next look. And once each wait asked whether the plan holds, the one at the top of a
copy's loop could be left out with every test green. What it still does has a case now: a copy whose library folder went before
the wait is not called stopped while the list cannot be read.

No browser ran, and no phone. The account service was scripted throughout, from its recorded answers. GitHub ran the tests on
macOS and Windows, and each found a fault in a test: one compared a folder by its name, of which macOS has two for its temporary
folder, and one wanted an upload session gone that Windows could not delete yet, since a file of it was still open. They compare
the folder itself now, and what the bridge asked for.

Left for later (backlog B2084), none of which loses a song or sends one anywhere else:

- a list that cannot be read during the pause before a retry still counts toward the day after which a copy pauses;
- while a cancelled copy's clean-up waits for the list, the next start waits with it;
- where the list fails a second time while the plan is looked at after a wait, the one request that waited goes out;
- where the plan stopped holding during a wait and the library refuses the end of a settled session, the copy stops for the
  right reason, but its counts leave out that last batch. The next plan finds those files in the library.
