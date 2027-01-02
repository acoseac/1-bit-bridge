## 2027-01-02 — Pairing, the harvest's redirects and the console's pages: four small hardenings

Four changes that stand on their own, a commit each. The protocol's version stays, and a client gets no answer it did not
know before.

### Redeeming a code has an allowance of its own

`POST /v1/pairing/redeem` drew from the per-address allowance of `POST /v1/pairing/requests`, and asked it before it
looked at the code. Now a good code pairs whatever either route has left for its address.

- **The code is taken before the allowance is asked.** The order is the body, the shape, the code. A code that was taken
  goes on.
- **`refuseRedemption` is the one way the route refuses, and only a refusal draws from the allowance**: a body that is
  too long or no JSON, a wrong shape, and a code that is unknown, used or expired, or whose token was revoked, rotated or
  has expired since. With nothing left each of them is the same 429 with `Retry-After: 5`, so a code whose token is gone
  is never answered otherwise than one nobody issued. A 500 is the bridge's own failure. It stays a 500 and takes none.
  The code it was sent with is used up, as before, since a code is taken once: the way on is a new one.
- **The second limiter has the first one's numbers**, five and one more every five seconds. `New` makes it, and one sweep
  covers both, with one stop.
- `POST /v1/pairing/requests` keeps its limiter and its place before the body. The cap on what is pending is the whole
  bridge's, as before. The comments beside the limiter say what it does: it slows an address down.

### A pairing request's own streams end with it

A stream of `GET /v1/pairing/{id}/events` went on until the request's time and its grace were over, also where the client
had deleted the request.

- **A delete that removed the request closes the streams opened on it, by a mark** (`subscribePairing`, `endPairing`).
  Not by topic: a stream of `/v1/events` may name the same topic, alone or beside others, and goes on.
- **Only where `Store.Delete` returned nil.** `ErrNotFound` is also its answer while a request's token is being taken
  back. Nothing is closed there, and the client's answer is the 204 it was.
- **A stream that is being opened at that moment is answered 404.** The handler asks the store for the request before it
  subscribes, and once more after that, for a decision that came in between. Where the second look finds no request any
  more, the answer is the first one's 404, before any header of the stream is out. For that the stream's headers are set
  after it, so the 503 at the limit on streams no longer carries them.
- **The stream ends as it does when its time is over.** What it already holds is sent, then it closes, with no event of
  its own.
- The delete and the handler's own leave can come in either order. Both take the stream out under the broker's lock, and
  only `endPairing` closes a channel, in the section that takes it out.

Looked at first: `Store.Poll` removes no request, since a token is handed over as often as it is asked for. So the first
look needed no exception.

### A harvest that began on https stays there

`authredirect.Guard` drops the token from a hop that leaves https and lets the hop go on, whatever its scheme. That is
its rule for all of its clients, and it stays. The refusal is the harvest's own, in `stayOnHTTPS`, which `Guard` asks
after its own step.

- **What counts is the first request of the chain, not the hop before.** A harvest's base is https wherever it is set, so
  only a test's chain begins on plain http, and that one is left alone.
- **A redirect to another https address is followed**, one in the home network included: a server at home with a valid
  certificate is a normal setup.
- **A policy of one's own replaces net/http's limit on a chain**, so `stayOnHTTPS` sets it again: ten requests. A policy
  that a caller's client has is asked last, and that client is not written to.
- **The refusal names no address.** net/http returns it inside an error that does, so `doCapped` and the booklet's fetch
  hand it back bare. A shutdown and every other error are as they were, and a refused hop is tried again like any other
  failure.
- **A booklet has to hold `%PDF-` within its first 1024 bytes**, where PDF readers look for it, before anything reaches
  the store. Otherwise it is a failed fetch like any other, and the booklet an earlier fetch stored stays. The bytes are
  not read with `io.ReadFull`, whose error for a short file is the one of a transfer that was cut off.
- **A booklet over the cap of 64 MiB leaves the stored one alone too.** It used to be written over it and then removed.
  Now the read itself fails one byte past the cap (`cappedBooklet`), while the store is still reading, and a store that
  cannot read a booklet to its end writes nothing.
- The note at `atlas.harvestBaseUrl` said nothing of redirects, and does now.

### Every page of the console says that no other site may frame it

`renderPageStatus` sends `frame-ancestors 'self'` and `X-Frame-Options: SAMEORIGIN` in every mode now, not in public mode
alone, and with the error pages too. Each is set only where the answer has none yet, since the home-network socket and the
sign-in pages set stricter ones first.

Looked at first: nothing in the repository shows the console in a frame, no page, no desktop menu, no document and no
plugin for another system.

The answer to a rescan of the upstream servers that could not be started has fixed words now, and the log has the error.

### Limits

- A server that leads the harvest from https to plain http on purpose is not followed any more.
- A booklet whose header lies past the first 1024 bytes is refused.
- A page of one's own that showed the console in a frame can't any more.

### Tests

27 new ones with 82 cases. One of them replaces the test of the shared allowance. Four older ones turned round, and the
two of a booklet over the cap, `TestBookletFetchRefusesOversizedPDF` and `TestBookletOversizedPDFRecordsAFetchFailure`,
send one that begins as a PDF and ask for the cap's own error.

Red before the change:

- `TestAGoodPairingCodePairsHoweverManyWereRefused`, `TestEachRefusedRedemptionTakesOne`,
  `TestTheTwoPairingAllowancesAreApart` and `TestARedemptionTheBridgeCannotFinishIsNoRefusal`.
- `TestDeletingAPairingRequestEndsItsOwnStreamsAlone` and `TestAPairingStreamOpenedBesideTheDeleteIsAnswered404`, whose
  two gaps are held open by a step of the handler that only a test sets.
- `TestTheFirstRequestOfAChainSaysWhetherItMayLeaveHTTPS`, `TestATickRedirectedOffHTTPSFailsLikeAnyOther`,
  `TestAHarvestChainEndsWithItsTenthRequest`, `TestACallersRedirectPolicyIsAskedAfterTheHarvestsOwn`,
  `TestARefusedRedirectAfterAShutdownIsTheShutdown`, `TestABookletThatIsNoPDFIsAFailedFetch`,
  `TestABookletOverTheCapLeavesTheStoredOne` at one byte more than the cap, and two that turned round:
  `TestTheDefaultHarvestClientDropsTheTokenLeavingHTTPS` and `TestNoHarvestRequestCarriesItsTokenOntoACleartextHop`. The
  plain server was asked without the token there, and is not asked at all now.
- `TestEveryPageSaysOnceThatNoOtherSiteMayFrameIt`, `TestAPageKeepsWhatItsAnswerAlreadySaysOfFrames`,
  `TestAFailedRescanAnswersInFixedWordsAndIsLogged`, and the two that asked for the headers' absence and turned round:
  `TestRenderPage_LoopbackModeSecurityChromeUnchanged` and the last check of `TestEveryLANResponseRefusesToBeFramed`.

Green before and after: `TestOnePairingCodePresentedTwiceAtOncePairsOnce`,
`TestEachPairingDecisionReachesAnOpenStreamAsBefore`, which compares what a stream gets byte for byte,
`TestADeleteThatRemovesNothingEndsNoPairingStream`, `TestAHarvestRedirectThatStaysOnHTTPSIsFollowed`,
`TestTheOtherFailuresOfAHarvestRequestStayAsTheyWere`,
`TestABookletWhoseHeaderIsWithinItsFirst1024BytesIsStoredWhole`,
`TestABookletThatCannotBeReadToItsEndLeavesTheStoredOne`,
`TestAPairingStreamBeginsWithAnApprovalThatCameBesideItsOpening` and `TestTheSignInPagesMayBeFramedByNobody`.
`TestThePairingSweepCoversBothLimiters` and `TestAPairingStreamsEndAndItsHandlersLeaveComeInEitherOrder` ask for what
came with the change.

Then one wrong line at a time in the finished code, with the tests that had to go red written down first. Each time those
went red, and no other:

- the allowance asked before the code is looked at;
- a code whose token was revoked or rotated left at 410 with nothing left, and the same for one whose token has expired;
- the delete without the close, the close by topic instead of by the mark, the second look left out;
- a hop compared with the one before instead of with the first request, the limit of ten left out, a booklet's first bytes
  not looked at, the cap asked only once the store has written;
- what the second look found not taken over, and a stop of the sweep that doesn't wait for it;
- the framing headers set over the stricter ones.
