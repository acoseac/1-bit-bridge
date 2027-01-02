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
  that never ended: that copy is called stopped then.
- **Only whoever began a sign-in reads its code.** Somebody else could approve it first, with an account of their own, and the
  owner's music would go there. The console reads which phone set the sign-in up, and that it waits for the approval there.

### It ends with its pairing

A visitor whose phone is unpaired must not keep the bridge signed in to the visitor's library. The bridge looks at the pairing
when it starts, at each press that has something asked or sent, as soon as this process has ended a pairing, and every 30
seconds, since `bridge token revoke` is another process. A pairing that is gone ends the sign-in as a sign-out does.

An expiry ends the sign-in when this bridge sees it. Extended after it was seen, the sign-in stays over; extended before, it
stays. No other trace of an expiry is kept on the disk.

The look reads `tokens.json` itself (`Store.Paired`). `List` and `Get` pass over a file whose size and date they know, and would
miss an end. They also take a file without a byte for an empty list, and would make an end up. A file that cannot be read
proves nothing, so it ends no sign-in. Meanwhile nothing goes on for that phone: each request to the account service and to
the library waits, each song before it is opened, and each removal of a plan, a copy or their database. Once the file can be
read, all of it goes on from where it was, with no press, and that time is no part of the day after which a copy pauses.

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

### What was rejected

- **Saying that there is no library while the list cannot be read.** The plan and the copy would stop for good, for a reason that
  is not true, and a start would drop what was kept.
- **Having a press wait for the look.** The file can lie on a disk that does not answer. The press is taken, and what would go
  out for it waits.
- **Asking by a `redeem`.** It is answered 410 though the permission stands.
- **Asking the account service by a clock.** A bridge would then call home by itself, whether anybody looks at the page or not.
- **Refusing a phone's plan because of another sign-in's unfinished copy.** The refusal would tell of that copy.

### How it was checked

The tests reach the code from before through an adapter of their own, which gives the new calls to the old ones. All six fail
there: another phone reads the code, the library's address and the files of a plan; the sign-in outlives its pairing; and after
"Stop" the bridge says that it is signed in. Three of the page's tests fail there, and six of the seven on reading the list.
The seventh, that nobody is told of a pairing that could not be ended, was true before.

The first version of the tests claimed more than it showed. Eight of the ten places that wait for the list could be taken out
with every test green, and so could the look before a plan, a start of a copy, a resume and a copy that goes on after a
restart. The code was right, and nothing held it there. `TestACopyWaitsForThePairingsAtAnyMoment` damages the list at each
step of a copy now, and the other places and looks have a case each in `TestPairingStoreReplaced` and
`TestPairingEndsTheSignIn`.

Each break was made alone, in Go through `go test -overlay` and on the page in a copy of the tree, and what it should turn red
was written down first:

| Break | What failed |
|---|---|
| the owner is lost at the `ack` | 196 cases, in all six tests |
| a phone's cancel looks at the plan's name before it asks whose the sign-in is | 86 cases, 31 of them in `TestWhoMayPress`: "no such plan" where it should be the one refusal |
| a phone's code stays in the console's answers | `TestWhoSeesTheCode` |
| the read trusts a file whose size and date it knows | `TestPairedReadsTheFileItself`, and the case of that file in `TestPairingStoreReplaced` |
| a list that cannot be read counts as one without the pairing | 25 cases of `TestPairingStoreReplaced` and every step of `TestACopyWaitsForThePairingsAtAnyMoment` |
| a list that cannot be read is answered as no library | 22 cases of `TestPairingStoreReplaced` and every step of `TestACopyWaitsForThePairingsAtAnyMoment` |
| a file without a byte counts as an empty list | 9 cases of `TestPairingStoreReplaced`, 19 steps of `TestACopyWaitsForThePairingsAtAnyMoment`, and one case each of `TestEachFormOfThePairingsFile` and `TestAPairingsFileThatIsNotThere` |
| the owner is dropped as the ending begins | 24 cases, 10 of them in `TestWhoMayPress` |
| a start does not look at the pairing | 5 cases of `TestPairingEndsTheSignIn` and 2 of `TestPairingStoreReplaced` |
| the question is a `redeem` | 27 cases of `TestStopThenOpen` and 7 in two others |
| a 404 counts as the end | the two cases of a 404 in `TestStopThenOpen` |
| a phone is shown what an earlier sign-in left | 4 cases of `TestWhoMayPress` |
| a sign-out and a list answer without asking again after their wait | the two cases of `TestWhoMayPress` in which the sign-in changes hands meanwhile |
| the store tells nobody that it removed a pairing | `TestTheEndOfAPairingIsTold` and 13 cases of `TestPairingEndsTheSignIn` |
| no look at a plan, at a copy that begins or goes on, at a sign-in (each alone) | 1, 3 and 13 cases of `TestPairingEndsTheSignIn`, and for the sign-in 13 more in two others |
| one of the ten places does not wait (each alone) | from 1 to 35 cases of `TestPairingStoreReplaced` and `TestACopyWaitsForThePairingsAtAnyMoment` |
| the time without a readable list counts for the copy's day | the case of a wait that is longer than a day, in `TestPairingStoreReplaced` |
| a list that can be read again, and lacks the pairing, ends nothing | the case of a `null` and then a list without it, in `TestPairingStoreReplaced`; no test before that case was added |
| the page asks without a sign-in, does not ask when it is shown again, or drops an answer that came beside a press (each alone) | `TestTheCloudPageAsksWhetherThePermissionStands` |
| the page keeps an older code beside a phone's sign-in, or offers no Cancel (each alone) | `TestAPhonesSignInOnTheCloudPage` |
| the new route skips the home network's refusal, or takes any body (each alone) | `TestTheHomeNetworkIsOfferedNoCloudSignIn`, `TestAPressTakesNoOtherBody` |

Two breaks did not do what was foreseen. Without its look at the pairing, a start still has one where a copy goes on, since a
copy asks for its own; with both taken out, those cases fail too. And the console gets the phone's name from the look at a
sign-in, so `TestWhoSeesTheCode` fails without that one.

No browser ran, no phone, and nothing on Windows or macOS but the compiler. The account service was scripted throughout, from
its recorded answers.
