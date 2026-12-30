## 2026-12-30 — B2020: a song goes on through the bridge when the media signer gives no answer (`signer_unavailable`)

With direct delivery on, an app asks `POST /v1/media-url` where a track's bytes are, and the bridge asks its media
signer, a local process on a Unix socket. While that process was down or hung the answer was `503`
`media_unavailable`, and a client never fetches from the bridge for a `503`: the song ended, though the bridge had the
file and `/v1/read` would have served it to the same app. The route now answers `bridge` there, with the reason
`signer_unavailable`. A client takes a reason it does not know for a `bridge` answer, so no app has to change, and the
protocol's version and its feature keys stay as they were.

### A refusal must never turn into a delivery

The measure is the byte route's own decision. The resolver opens the file again as that route does, holds it to the
size and the time its path resolved to, and classifies the request on the byte routes' surface, for the version the app
names, by the state, the facts and the clock as they are then. Only a decision that admits gives the new answer. Every
other end of that second look is the answer of before, `503` `media_unavailable`, never the refusal's own code, which
this route did not promise.

It follows two things alone: a signer that gave not one byte of an answer (nothing at its socket, no listener there, a
connection that ended unread, the exchange's bound passed before a byte was read), and the signer's own `503`
`media_unavailable`, named so by its header and its envelope. Anything else can hide a refusal and is answered as it
was: a socket held by another UID, an answer that is malformed, too large or cut short, a bound that passed once an
answer had begun, and every other answer the signer gave.

What it comes to for the original of a migrated library, its cutoff at a version the app meets:

| Hosted | A publication fact | Cutoff | Policy | Library hold admitting | held | unconfirmed |
|---|---|---|---|---|---|---|
| no | either | ahead | either | bridge | bridge | bridge |
| no | none | in force | current | bridge | 403 | 503 `policy_unavailable` |
| no | none | in force | past its time | 503 `media_unavailable` | 403 | 503 `policy_unavailable` |
| no | there | in force | either | bridge | 403 | 503 `policy_unavailable` |
| yes | none | ahead | either | bridge | 403 | 503 `policy_unavailable` |
| yes | none | in force | current | bridge | 403 | 503 `policy_unavailable` |
| yes | none | in force | past its time | 503 `media_unavailable` | 403 | 503 `policy_unavailable` |
| yes | there | either | either | bridge | 403 | 503 `policy_unavailable` |

The 403 (`library_held`) and the 503 `policy_unavailable` are the first pass's, given before the signer is asked, as
before. For an app below the cutoff's version, or one that names none, the two rows with no fact, the cutoff in force and
a current policy are 503 `media_unavailable` too. The table was written down from the classifier before any code, and
`TestASilentSignersResolveFollowsTheTable` holds the classifier and the resolver to it;
`TestASilentSignersAnswerIsTheByteRoutesOwnDecision` asks both routes in each of its 48 states, as three apps.

### What was rejected, and why

- **The write's failure alone as a silence.** A signer that answers and closes with the request still unread fails the
  bridge's write. Of 200 such exchanges with a request of a mint's size, 176 were `closed_unread` with the signer's
  `403` waiting in the socket, which the new rule would have made a delivery. After a failed write one byte is read: one
  that is there means an answer had begun. `TestAnAnswerGivenBeforeTheRequestWasReadIsNoSilence` pins it.
- **Asking a hanging signer for every song.** Each would cost its listener the exchange's five seconds. After a silence
  the resolver asks nothing for ten seconds about a file the byte route would serve. A song it would not serve is still
  put to the signer, whose answer, of any status, ends the ten seconds; so of two mints at once the one that ends last
  decides. Where that mint decides nothing either, the byte route is asked again, since the state can have moved while
  the signer was silent.
- **The signer's health as the end of a silence.** It says nothing about a mint, so it neither ends one nor starts one,
  and neither does a caller who went away.
- **A line in the log for every song.** An outage is said as it begins and once a mint is answered again, both lines by
  the failure it began with. The signer's own `503` is an answer, and is said each time, as every refused mint is.
- **The refusal of the byte route as the route's own answer**, and **a fact recorded**: a silent signer says nothing
  about the file.

### What it costs

A silent signer cannot give a refusal of its own, `fair_use_refused` among them, and for up to ten seconds after it is
back a request the byte route admits is not put to it either. No rate limit or quota of the bridge's own counts the
bytes the byte routes then serve: what bounds them is the judgement of each fetch as it comes, by the app's version, the
delivery policy and the library hold. They are counted as before, `eligible`, `pre_cutoff` or `publication_pending` in
the metrics document. `PROTOCOL.md` says in the reason's row what a silent signer cannot refuse and what bounds the bytes.

The ten seconds spare the songs that come after a silence. The ones already waiting on the signer each wait out the
exchange's five seconds, and so do those that arrive together when the ten seconds are over.

The accepted plan, `ops/plan-b1004-direct-media-bridge.md`, answers `503` `media_unavailable` for both cases (§2.7,
§5.3). It stays as it was accepted; `PROTOCOL.md`, the rules and this entry say what the code does since.

### The app's half

`PROTOCOL.md` also says now what an app may do when the media host itself cannot be reached ("When the media host cannot
be reached"): for the song a listener waits for, before its first byte, one more question to this route and one fetch
from the bridge, from byte 0. The bridge needs no code for it: it judges that fetch as any other. The app's part is a
change of its own.

### Two readings

- A pending publication is decided before the cutoff, so a publication fact makes the byte route serve while the cutoff
  is in force too, a policy past its time included. The new answer follows it there.
- A dial that times out, and one the kernel refuses at once because the signer's queue of connections is full, are both
  `deadline` with nothing read, so both are a silence.

### How it was checked

The tests came first: 13 failed on the code as it was, by the answer they ask for, and those of what must stay passed
before and after. They drive both routes of the real handler with a fake signer on a real Unix socket, the ten seconds
on a clock only the test moves. `TestTheProtocolsReasonTableIsTheRoutes` failed until `PROTOCOL.md` had the reason's
row: it holds that table of reasons to the code, which no guard did.

The byte read after a failed write is the transport's, so the signer's health check has it too: a signer that answers and
closes with the request unread is `malformed` in the doctors' line where it could be `closed_unread`.

### Negative controls

Each is one edit of the committed code, the tests it had to turn red written down before it ran, and each turned those
red and no other.

| What was broken | Red |
|---|---|
| The second classification left out, a file that is still the one resolved being enough | `TestASilentSignersResolveFollowsTheTable`, `TestASilentSignersAnswerIsTheByteRoutesOwnDecision`, `TestASilentSignerTurnsNoRefusalIntoADelivery` (its seven rows of a decision), `TestAnyAnswerToAMintEndsTheSilence`, `TestWhatIsNeitherAnAnswerNorASilenceLeavesTheMemoryAsItWas`, `TestASongRefusedInASilenceIsJudgedAgain`, `TestRetryAfterIsHeldToItsBounds`, `TestExportIOSMediaURLFixtures` |
| The app's version not handed on by the route | `TestASongGoesOnThroughTheBridgeWhileTheSignerGivesNoAnswer` (after the cutoff), `TestASilentSignersAnswerIsTheByteRoutesOwnDecision`, `TestAfterASilenceNoSongAsksTheSignerForTenSeconds`, `TestEachSignerAnswerIsItsRoutesCode`, `TestExportIOSMediaURLFixtures` |
| A silence that no answer ends | `TestAnyAnswerToAMintEndsTheSilence`, `TestTheMintThatEndsLastDecidesWhetherASilenceStands` (the refusal last) |
| The signer's `fair_use_refused` treated as its own `503` is | `TestEachSignerAnswerIsItsRoutesCode`, `TestTheMintThatEndsLastDecidesWhetherASilenceStands`, `TestTheSignersSilenceIsSaidOnceAndSoIsItsEnd` |
| A bound that passed once an answer had begun taken for a silence | `TestADeadlineOnceAnAnswerHasBegunIsNoSilence` |
| The file not compared on the second look | `TestASilentSignerTurnsNoRefusalIntoADelivery` (another size, another time), `TestASecondStatThatMovedIsRecordedAndClassifiedAgain` (its `503`) |
| No byte read after a failed write | `TestAnAnswerGivenBeforeTheRequestWasReadIsNoSilence`, `TestEachSignerFailureIsItsClosedOutcome` |
| The byte route not asked again where a silence stood before the mint | `TestASongRefusedInASilenceIsJudgedAgain` (the two whose policy is current by then) |
| A caller gone answered from a remembered silence | `TestACallerGoneInASilenceIsAnsweredNothing` |

The first of them found a hole on its first run. `TestExportIOSMediaURLFixtures` held only the fixtures of a `bridge`
answer to their names and stayed green, though its `503 media_unavailable` would have gone to the app's fixtures as a
`200`. It holds every case to the answer it is named for since.
