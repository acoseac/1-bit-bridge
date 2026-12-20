## 2026-12-15 — B1041 PR 1: the shared listening state v1 contract, reserved and not served

Branch `feat/b1041-pr1-state-contract`, from main `80be01660b3ff6dc33322679f24a24ce95165a63`. The first of the
shared listening state's PRs, the bridge's half: the contract frozen in PROTOCOL.md and in types, constants and goldens
that only tests read, with nothing served. A never-linked bridge answers every request as it did at the base, byte for
byte, and no test that existed before changes. Commits: `72c537a9`, what the base serves, pinned before anything else
moved; `f2fa452b`, the contract; `d77a9563`, the path rule's every step held by the goldens, and statewire held to its
leaf; this record's, with a test docblock's wording and the two rules (`wire.md`, `auth-tls.md`); and the linked
playlists' `ETag`, which `playlists.json` pinned and the section did not state, stated and held to that golden. Every
run: Go 1.27.5, go.mod's, its cached toolchain first on `PATH` with `GOTOOLCHAIN=local`, `-count=1`.

### What the base serves, pinned first

`72c537a9` adds the cases that must stay green across the change, each run green at the base before any wiring moved:
`TestTheLegacyHistoryUploadAndFeedKeepTheirBytes` (the ordinary history upload's answer and the feed's bytes),
`TestAnIdentifiedHistoryUploadIsNotRouted`, `TestHealthAdvertisesNoSharedStateKeyInEitherView`,
`TestNoSharedStateRouteIsRegisteredOrServed` (every reserved `/v1` route answers net/http's plain-text `404`),
`TestTheConsoleRegistersNoLinkedRoute` (every `/api/linked/` route the console's catch-all `404`) and
`TestTokenExpireExtendsClearsAndRefusesThroughTheRealStore` (`bridge token expire`'s extension, clear and unknown ID
through the real store, its exits, stdout and stderr). They pass at the head with the six functions unchanged; the
literal list of reserved routes `TestNoSharedStateRouteIsRegisteredOrServed` drives (`sharedStateReservedRoutes`) gained
the sender's read in its query form and a comment saying so. B1041 PR 2a later extended
`TestAnIdentifiedHistoryUploadIsNotRouted`.

### The contract

PROTOCOL.md's "Shared listening state v1 (reserved, not served)" sits before the error table: three capability keys,
none advertised; four authorities; the eight reads and the one write under three prefixes, the sender's two routes and
the identified history upload; sender qualification and the protected writes, each "once it ships"; the identified
upload's outcomes; dispositions; linked data and operations, with the strong `ETag` of a playlists read,
`"<categoryGeneration>.<revision>"`, and of a playlist read,
`"<categoryGeneration>.<contentRevision>.<lifecycleRevision>"`; the limits; and every shape's keys and every string
key's words. The error table gains five rows, each `(reserved; no route sends it)`. The fixture note says where these
goldens are, and the token lifecycle bullets say what an expiry edit answers once sender qualification ships.
`ProtocolVersion` stays 1.

`internal/api/statewire` declares the shapes, the routes, the words and the limits, with thirteen goldens in its
`testdata`. Nothing outside tests imports it. The history feed's event (`historyReadEventDTO`) gains `historyEventId`,
`omitempty`, which nothing stores, so the feed's bytes are the base's. `auth.ErrSenderQualificationRequired` is
declared and returned by nothing; the console's token PATCH and `bridge token expire` each take their setter as a
parameter, the store's `SetExpiry` in production, so a test alone hands them the sentinel: the console answers `403`
`sender_qualification_required`, the `/v1` code as it is beside its kebab-case codes, and the CLI exits 1 naming the
token, each changing nothing. The console's registration and the `/v1` route table are untouched.

### What holds it

The section is read back against statewire: `TestTheSharedStateSectionListsTheReservedRoutes`,
`TestTheSharedStateSectionGivesEveryShapesKeys`, `TestTheSharedStateSectionStatesItsWordsAndLimits`,
`TestTheSharedStateErrorsAreReservedRows` and `TestNoReservedRouteIsALiveContract`, which refuses a reserved route on a
heading line or opening a bold lead-in, the two shapes the routed-endpoint guards read as a live contract;
`TestTheFixtureNoteAndTheTokenRowsNameTheContract` reads the note and the token bullets, and
`TestTheSharedStateSectionStatesThePlaylistsETags` fills the section's two `ETag` templates from `playlists.json`, each
name the golden's `categoryGeneration` or a key of the shape read and each number its decimal, and requires every ETag
the golden pins to be the one template its case fills. Each case of a golden decodes, strictly, to a value built in Go
apart from the file, and that value encodes back to the case's bytes, key for key
(`TestThereAreThirteenGoldens` counts the files), integers past 2^53 included
(`TestTheGoldensHoldIntegersAFloatCannot`). `TestTheLegacyHistoryGoldenIsWhatTheBridgeServes` runs the legacy golden
through the real upload handler. The sentinel is its own error (`TestTheSenderSentinelIsItsOwnError`), no production
code uses it but in an `errors.Is` comparison (`TestNoProductionCodeReturnsTheSenderSentinel`, whose sweep
`TestTheSenderSentinelSweepTellsAComparisonFromAUse` holds to a fixture), and each answer is pinned with the sentinel
as it is and wrapped (`TestATokenExpiryRefusedForSenderQualificationIsItsOwn403`,
`TestTokenExpireSaysWhenTheBearerNeedsSenderQualification`).

### Negative controls

Forty-four controls, each a mutation of one tag, value, key, route row, golden or guard, run with the exact set of top
level tests predicted to fail, nineteen of them with the words predicted in each failure too, a command that names its
tests required to show each of them run, and each mutation undone and the tree checked clean after it. Every control's
failing tests were exactly the set predicted, an empty set for the one predicted green. In five of the nineteen a
predicted message was missed, each in its words alone: one control served the membership route with the token list's
handler, whose array the test failed to decode before it reached the status the prediction named, and four predictions
left out the quotes the test writes with `%q`.

Two controls found what the guards did not see. A reserved route set inside a bold lead-in, but not at its start, was
run with two tests alone: the routed-endpoint guard `TestEveryDocumentedEndpointIsRouted` passed and
`TestNoReservedRouteIsALiveContract` failed. A struct statewire declares with no row in the section's shapes failed only
`TestTheSharedStateSectionGivesEveryShapesKeys`.

One control stayed green, as predicted, and that was a finding. The test's own copy of the upload's path rule, set
back to a trim alone, passed: the identified golden's invalid path was spaces alone, which a trim refuses too, so no
golden told the two rules apart. `d77a9563` made that path a backslash between spaces, empty only once trimmed, read as
a slash and its leading slash dropped, and gave the legacy golden the same path, which the real handler drops. After
it, each of four mutations failed `TestEachResultIsTheRuleForItsEvent`: the rule set back to a trim, the backslash not
read as a slash, the leading slash not dropped, and nothing trimmed.

The same commit adds `TestStatewireIsALeafOnlyTestsImport`: no production file imports statewire, read as the sender
sentinel's sweep reads the tree (983 files at the head, a floor of 100), and statewire's own files import nothing,
declare no `init` and type no value as a map, an interface or `any`, a type parameter's constraint aside. Six controls
failed it: a production file importing statewire, an `init`, an import, a member typed `map[string]any`, the
constraint read as a value, and the floor raised past the tree.

The `ETag` test's controls ran on copies, a prebuilt test binary reading a copy of PROTOCOL.md and of `playlists.json`
from a scratch tree, so no tracked file moved, and each failed with exactly the lines predicted: the list's template
with its two numbers swapped (the summaries' case alone), the sentence removed (no template), the playlist's template
naming the list's `revision` (the three playlist cases and the template that fills none), one golden ETag past its
lifecycle revision (that case alone), and the golden's generation written `4.0` (every case and both templates); the
copies as they were passed.

### Decisions

Every new wire string and its precedent is in the PR body's contract decisions table. In short: the sender's two
routes take the ordinary authority, a bearer and its device as a backup is written today; a caller without a route's
authority is the existing `403` `forbidden`; actions and outcomes are snake_case words, as the error codes are; the
console's expiry refusal keeps the `/v1` code and its words rather than a kebab-case one; the console's and the CLI's
answers are stated in the token lifecycle bullets, where those surfaces are; the confirmation that the hosted bridge
published a link's changes is internal, its contract the types and goldens with no route, its refusal a case of the
state history golden, and its repeated request named a resend; the test's rule for `invalid_path` is the ordinary
upload's normalisation, step for step; and the linked playlists' `ETag` takes the favorites document's form,
`"<epoch>.<revision>"`, with the playlists category's generation where favorites have the backup epoch.

### What this leaves open

- **How a sender reads its own disposition.** A device that sent an event keeps its ordinary bearer and device after a
  sharing generation stops matching, without the owner's enrollment for that link and category, which the linked feed
  requires; the ordinary history feed pages by insertion and misses a later change to an old event, and the sender
  routes have no change cursor. The section places dispositions on `GET /v1/linked/changes?cursor=`, the closest
  reserved read, and how such a device reads its own disposition without linked access or a new route is to be settled
  before this merges. Settled below: a sender reads its own dispositions on its status read.
- **The identified upload's optional start-time stamps** are not declared: no key or type for them was available, so no
  golden pins one present or absent.
- **The rules for a link's baseline and a forced adoption**, which sit beside the limits, are not stated: the section
  states the limits and the receipt's 90 days alone.
- Not stated either: a limit on an operation's body; which answers count as documents for the 16 MiB limit; how a
  client asks for a feed's first page; what a playlist read answers for an id the list does not hold; what a state
  history batch past its limits answers; what a sender route answers for an `X-Client-Version` missing, malformed or
  below the floor; what tells a client that the protected writes' header is required; any field that shows the two
  bridges' heads agree, which the section states as a sentence; and how a client revalidates a playlists read
  (`If-None-Match` and a `304`), the section stating the `ETag` alone.
- The two copies of PROTOCOL.md had drifted before this change (the bridge's at `d0ff1309`, the app's at `7d22e747`).
  The companion PR copies this file whole.

### Budget

Against the base, by additions and deletions, comments included: non-test Go 702 lines over nine files, past its cap
of 650 by 52, for the shapes the section names, each a type of its own with its doc comment, no field dropped to fit;
PROTOCOL.md 168; tests 3,759 lines over seventeen files; the thirteen goldens 634.

### Round 2

Commits: `f50fa7bc`, what the shapes table and the token PATCH row can promise; `262474d6`, a sender's accepted choices,
each operation's category generation and a sender's own dispositions; and this record's, which names the new tests in
`wire.md`'s rule and adds this section. Nothing is served yet: no route, handler, health key or stored value moved, and
`ProtocolVersion` stays 1. Every run as above.

**What the shapes table and the PATCH row promise.** The shapes table gives each shape's keys in two columns by
presence, so it gives the order within each column and cannot give how the two interleave: `EventResult` writes its
optional `historyEventId` between `index` and `outcome`. The section now says so, and
`TestTheShapesTablePromisesTheOrderWithinEachColumnAlone` pins the sentence and shows the interleaving from the golden
and the type. The token PATCH row called its code the exception to the console's kebab-case codes, and the console also
answers a snake_case code (`cross_origin`): the row and the auth rule now speak of that route's own codes, which
`TestTheFixtureNoteAndTheTokenRowsNameTheContract` reads from the handlers' literals.

**A sender's accepted choices.** `SenderStatus` gains an optional `choices`, the whole set the bridge accepted for the
bearer on its device, present only while that set is bound at the current routing generation: a pending bearer's
status carries none, nor does a writer's once another writer has moved the generation, and no earlier generation's set
reads as current. A writer's first choices and a change of them advance the generation; its unchanged choices sent at
the current generation are bound there without advancing it, whether it reconfirms them or resends them. A submission
refused `403` `backup_routing_stale` is discarded, never sent again with another generation, and a change or a
reconfirmation goes only with the user's fresh consent. A protected write refused so keeps its work, reruns the
qualification and is written again at the current generation only where its choice is still enabled, its capture
stamps as they were. Each refusal's message in the goldens gives that instruction. `sender.json` plays two senders whose
choices move each other's generation, each binding its unchanged choices again without advancing it, and a delayed
submission refused, and a bridge without history whose sender chooses the subset it supports.
`TestEachSendersChoicesAreBoundAtTheGenerationTheyStandAt` runs it through the rule, fifteen protected writes admitted
or not on the way; `TestARefusedChoiceIsNotSentAgainWithoutFreshConsent` and
`TestARefusedProtectedWriteIsWrittenAgainOnlyWhereItsChoiceStands` follow each refusal's instruction, where the one
this contract replaces sends a withdrawn choice, or a withdrawn upload, again.

**Each operation's category generation.** An `Operation` carries `categoryGeneration`, the generation its scope's
category had when the action was made, fixed then and the same on every resend. Its `operationId` is checked first,
within the link's generation: other intent bytes are `409` `operation_id_conflict`, and the same bytes are answered from
the receipt kept, pending or committed, whatever category generation they carry, which neither binds the ID again nor
makes pending work current. An ID not seen before whose category generation is not its category's now is `410`
`state_reset`, before an alias is resolved or a revision compared, and writes nothing; the error table's `state_reset`
row names that case. The internal confirmation carries each category's generation (`CategoryGenerations`), one that is
not live refused `generation_changed` before anything else, and `Generations.History` stays the history's clear
generation. `operations.json` pauses and resumes the favorites, and `TestAnOperationIsCheckedByItsIDBeforeItsCategory`
runs it: a favorite made offline before the pause is refused and leaves the favorites as the last commit left them; the
pending and the committed favorite, resent as they were or with their category generation alone changed, are answered
from their receipts, the pending one still pending; other intent bytes under the committed one's ID conflict before the
category is compared; and the first favorite made after the resume commits at the sequence after the last commit.
`TestEachConfirmationIsAnsweredByTheHeadRule` holds the confirmations to the head rule with the category generations in
it, and `TestEachNewCounterCarriesAnIntegerAFloatCannot` finds, for each counter added here, a golden value past 2^53
that a float64 changes.

**A sender's own dispositions**, the question left open above. A sender reads them on its own status read, served
before, during and after a link and held by its ordinary authority, whatever its enrollment: `GET /v1/backup/sender`
takes an optional `cursor` query, the one reserved route of the ordinary authority that takes one. With no query it is
the qualification read and carries no page; `?cursor=` with no value answers the sender's first page of dispositions
(`SenderStatus.dispositions`, a `DispositionPage` of `DispositionChange` entries of kind `disposition` or `reset`), and
a page's `nextCursor` the page after it. The page holds the dispositions of the events its bearer sent from its device
alone, in rising sequence of the sender's own up to a high-water fixed for the read, through a lost enrollment and a
change of generation; once exhausted, its `nextCursor` reads on past that high-water, so a later change to an older
event is read; and a cursor issued to another sender is `403` `forbidden`. An enrolled device still reads dispositions
in `GET /v1/linked/changes?cursor=` under that feed's rules, and the routes' paragraph now gives its paging, high-water
and reset rules as linked state's. `history-state.json` plays the story `TestASendersLateOutcomeReachesItsOwnReadAlone`
runs in a model of one bridge: a sender's queued event pending on its first page; a second sender's events on a page of
their own; a confirmation refused for a moved favorites generation, which changes nothing of the event; the first
sender's enrollment lost, the history paused and resumed, and the event's late `ordinary_only` read from the cursor the
sender held, at a sequence past that page's high-water; an empty read; an erasure, one reset entry; a read with no
cursor; a pending replacement bearer on the same device reading a page of its own; and another sender's cursor
refused. `TestASendersPageKeepsItsOrderAndItsEntriesTheirKind` holds every status read of the goldens to the page's
rules, eleven of them carrying a page; `TestNoReservedRouteIsALiveContract` requires the sender's read to be the one
ordinary route that takes a query, and `TestNoSharedStateRouteIsRegisteredOrServed` drives its query form too, still
net/http's plain `404`.

**What holds it.** Each new test and golden was run before the declarations and sentences it pins moved, and each test
failed for what it pins: the goldens' new keys unknown to the types, the models' rules unmet (the refusals' former
instructions sending a withdrawn upload and a withdrawn choice again, no reserved route of the ordinary authority taking
a query), and the section's rows and sentences absent; `f50fa7bc`'s test and the PATCH row's check failed against the
section and the row as they were. One new test passed there, as it must:
`TestEachNewCounterCarriesAnIntegerAFloatCannot` reads the goldens' raw values, which held their counters from the
start, and four of the controls show it fails where a counter is one a float64 keeps. Twenty-nine negative controls ran
against `262474d6`, each a mutation of one golden value, row,
sentence, struct tag, route or model rule, with the exact set of top level tests predicted to fail and the words
predicted in their failures (in twenty-nine of the thirty commands), a command that names its tests required to show
each of them run, and each mutation undone and the tree checked clean and green after it. Every control failed exactly
the set predicted, with the words predicted. Among them: each new counter moved to a value a float64 keeps; the
operations model comparing no category generation, and answering a kept receipt only at the category's current
generation; the confirmation model comparing the history category alone; the sender model showing choices bound at an
earlier generation as current; the late outcome model binding a cursor to its device alone, which let the replacement
bearer read on from the first sender's cursor; the sender's write route given the query; the sender's read registered
with a live handler, its query form answered `200`; and each new field's tag set to `-`.

**Decisions.** A sender's dispositions are read on the route it already holds, with no new route: its status read takes
an optional `cursor` query whose empty value asks for the first page, a convention of that read alone, and with no query
it stays the qualification read it was. A sender's page rises by a sequence of the sender's own, apart from the linked
feed's. `choices` is optional, absent while no set is bound; a bound set whose every choice is `false` is present. An
unchanged set sent at the current generation binds there without advancing it. `categoryGeneration` is required on
every operation and never refreshed: checked after the `operationId`, so a resend whose answer was lost is answered from
its receipt across a pause and a resume, and before an alias or a revision, so a reset writes nothing. The
confirmation's category generations are a struct of their own, required, with `Generations.History` left the history's
clear generation. The protected write's recovery reconfirms the choices last accepted for the writer, unchanged, with
no fresh consent, while a refused submission of choices is followed by a change or a reconfirmation only with the
user's fresh consent: with no submission refused, the first restores nothing the user withdrew, and without that consent
the second could.

**What this leaves open.**

- **Which code answers a protected write from a writer whose choices are not bound** at the current generation, its
  header current, or for a choice it has disabled: the section says only that none is admitted.
- **A client holding a refused submission of choices and a refused protected write at once**: the write's recovery
  reconfirms the last accepted set without fresh consent, which the refused submission may have meant to change. Which
  recovery comes first is for the owner to settle before sender qualification ships.
- **How long a disposition is kept and how many entries a sender's page holds** are left to a later version of the
  contract, as the section says.

**Budget.** Since `b276d97b`, by additions and deletions, comments included: non-test Go 109 lines (82 added, 27
deleted) over three files of `internal/api/statewire`, inside its cap of 110 and past its aim of 75 by 34, for gofmt's
realignment of the three structs that gain a longer field name, 32 lines (`Operation` 16, `PublicationRequest` 10,
`SenderStatus` 6), and a doc comment on each new type and field; PROTOCOL.md 29, inside its aim of 35; tests 1,767; the
goldens 317. Against the base: non-test Go 757 lines over nine files, past its cap of 650 by 107, 52 before `f50fa7bc`
and 55 since, for the same reasons, no field dropped and no doc cut to fit; PROTOCOL.md 171; tests 5,158 lines over
eighteen files; the thirteen goldens 853.

### Round 3

Commits: `2a69bbcc`, consent where a writer cannot know the choices the bridge accepted for it and after a refused
withdrawal, a stale-bound ID's two generations, and work pending since a category generation that is gone reconciled
before it is reset; `f8d4a747`, three rules of the operations model that no test held, pinned, and a refusal in the
model's commit that no state reached, removed; and this record's, which rewrites `wire.md`'s rule and adds this section.
Nothing is served yet: no route, handler, health key, admission check or stored value moved, the production edits since
`003dd3a9` are comments in `internal/api/statewire` alone, and `ProtocolVersion` stays 1. Every run as above.

**What it supersedes.** The sections above stand as the record up to `003dd3a9`; where they and this section differ,
this section holds.

- "A sender's accepted choices" (lines 149-163) and the decision at `003dd3a9` that the protected write's recovery
  reconfirms the choices last accepted for its writer, unchanged, with no fresh consent (lines 228-231). That decision
  held only where the writer knows the set the bridge accepted last, and a writer whose withdrawal was accepted and
  whose answer was lost does not: the set it was last answered enables what its user withdrew, and reconfirming it
  restores the withdrawn choice and sends the withdrawn work. A writer now reconfirms unasked only where it knows the
  set accepted last with no later submission of its own unanswered or refused, and a refused write's work is written
  anew only where the choices bound now enable it and the work is still eligible. The three refusal messages that gave
  `003dd3a9`'s instructions are replaced.
- "Each operation's category generation" (lines 165-180) and the decision at `003dd3a9` that a resend whose answer was
  lost is answered from its receipt across a pause and a resume (lines 224-226). The same intent bytes are no longer
  answered from whatever receipt is kept: a committed receipt answers with its original `200` once its publication is
  verified, whatever category generation the resend carries; `202` pending answers only while the generation that
  admitted the work is current; and work pending since one that is gone is reconciled with the authority by its
  `operationId` before anything is reset. `operations.json`'s pending favorite, shown never committed, is now `410`
  `state_reset` on both its resends, which `003dd3a9` answered `202` pending. The reset no longer covers an unseen ID
  alone: an ID a `409` `stale` bound without a receipt is reset where the generation it was bound at or the one it
  carries is not current, and the error table's `state_reset` row names that case and the reconciled one beside the
  unseen ID.
- The open question of a refused submission of choices and a refused protected write at once (lines 237-239) is settled
  under Decisions below. The other two open items stand.

**Consent.** The sender qualification paragraph now says that a status `qualified` without `choices` tells a writer
neither the set last accepted for it nor that it may write, and that neither a read, a delayed answer, a choice the
client remembers nor a generation it newly sees is consent. A writer reconfirms its choices without asking only where it
knows the set accepted for it last, with no later submission of its own unanswered or refused; one that cannot know
keeps its work and its unresolved choice, suspends every automatic protected write and submission, shows the user the
destination, what it has shared there and its choices, and submits a set only with the user's fresh explicit consent
against the generation it read, by the same rules if routing moves again. The protected writes' paragraph says a refused
write gives no leave to settle an unanswered or refused submission without the user, and a refused withdrawal holds
every automatic submission and upload until the user consents afresh, even where the writer knows the set accepted last;
consent then given to the withdrawn choice enables only work captured after it, and withdrawn or ineligible work is
never sent. The section speaks of choices with the verb alone, so `confirmation` occurs in it once, in the internal
publication sentence. Both choice refusals in `sender.json` now end "change or reconfirm choices only with the user's
fresh consent", and the protected write's refusal in `errors.json` adds "obtain the user's fresh consent before sending
anything where acceptance is uncertain or a choice was refused".
`TestAWriterUnsureWhichChoicesWereAcceptedSendsNothingWithoutFreshConsent` plays the first case, the bridge's acceptance
modelled apart from what the writer heard: a writer enables history and captures an upload, its withdrawal is accepted
and the answer lost, and another sender's first choices move routing; the upload is refused, the writer reads
`qualified` without `choices`, and following the refusal it sends nothing, counted before any admission, the routing
generation, both bindings and its kept work as they were, until its user's consent to the set without history binds that
set at the generation read, the upload unsent. `TestARefusedWithdrawalHoldsEverySubmissionAndUploadUntilFreshConsent`
plays the second: the withdrawal reaches the bridge after the other sender's choices and is refused, so the writer knows
its set still enables history; it discards the refused submission, keeps the withdrawal and sends nothing until its user
consents afresh to history, when its unchanged set is bound without advancing the generation and an event captured after
the consent alone is sent. `TestARefusedProtectedWriteIsWrittenAgainOnlyWhereItsChoiceStands` keeps the cases where the
writer knows its set, and the status the unsure writer reads is `sender.json`'s first sender's at the generation the
second sender's first choices made.

**Operations.** The operations paragraph states the order once the caller is authorized, the `operationId` first within
the link's generation, before an alias is resolved, a revision compared or a category's generation compared: other bytes
under a bound ID conflict; a committed receipt kept answers with its original `200`, revision and `sequence`, once its
publication is verified; work pending at the generation that admitted it answers `202`; work pending since a generation
that is gone is reconciled by its `operationId` with the authority first, a commit standing and answered as above,
nothing disclosed, reset or committed again while its outcome or publication is uncertain, and only work shown never
committed `410` `state_reset`, which ends its pending path; a `409` `stale` binds the ID to its bytes and its
`categoryGeneration` with no receipt, and its resend, like an unseen ID, is `410` `state_reset` where a generation it is
checked by is not current, the binding as it was and nothing written; and an ID whose committed receipt has expired is
neither unseen nor bound, its origin adopting a fresh baseline and reconciling it by `operationId`. A receipt never goes
back from `committed`, and publication adds no state or field to it. The `Operation` and `Receipt` comments in
`linked.go` say the same. `operations.json` gains a favorite answered `409` `stale` before the pause; once the favorites
are resumed, its resend with the base refreshed and the generation it carried, and the same with that generation alone
changed to the resumed one, are each `410` `state_reset`, and other bytes under its ID conflict first.
`TestAStaleBoundIDIsResetWhereEitherGenerationIsNotCurrent` runs each resend from the same state, its binding, the
document, the changes feed and the outbox unchanged, and before the pause the resend reaches the ordinary rules while
one carrying the resumed generation is reset. `TestPendingWorkWhoseGenerationIsGoneIsReconciledBeforeItIsReset`
reconciles the pending favorite with an authority that never committed it (each resend `410`, the work's admission kept,
its pending path ended and its outbox entry dropped, and `410` again from the same state even while the authority cannot
be asked) and with one that committed it before the pause, the acknowledgement lost (both members answering the original
`200` once publication is verified, the second's record then committed and its outbox entry dropped, and neither
answering, resetting nor committing it while publication is unverified or the authority cannot be asked).
`TestAnExpiredReceiptIsNeverAReceiptlessResend` holds expired receipts out of both receiptless paths.
`TestAnOperationIsCheckedByItsIDBeforeItsCategory` runs the golden through the order and attempts a commit of the
pending favorite at the pause, at the resume and after each resend, each refused with nothing changed, and at the
generation that admitted it, where it commits; `TestAnOperationKeepsItsIntentBytesAndItsReceipt` keys a stale answer's
revision by the ID that drew it and tells the IDs requests sent from the IDs bound.

**The linked head, the sender's query and the publication resend.** `history-state.json`'s enrolled linked read, which
showed the event at 41 though the confirmation from 40 to 41 is refused, is now an empty page at the agreed head of 40
(`its enrolled linked sync shows nothing past the agreed head`), and `TestASendersLateOutcomeReachesItsOwnReadAlone`
seeds that head before the story, checks the read against it, and checks that the confirmation proposes 40 to 41 and
that its refusal leaves 40. One test-local rule, `senderQuery`, decides the sender's query for the page check and the
model's read alike: absent reads no page; one `cursor`, empty or a continuation, reads one; anything else is refused
before a cursor is looked up, never read as absent. `TestASendersQueryIsAbsentOrOneCursor` holds it to those forms.
`PublicationResend`'s comment says an identical resend is acknowledged at the head it confirmed only while the
incarnation, the grant, the authority, the generations and each category's generation still agree, and is otherwise
refused with the published head unmoved.

**Decisions.** The design leaves these recovery details open; this change takes these readings, each in the PR body's
contract decisions table. A writer that cannot establish the set accepted for it last and reads no current `choices`
holds every automatic submission and protected write until fresh explicit consent at the generation it read, however
unchanged it believes its choices, while one that knows its set, with nothing of its own unanswered or refused since,
still reconfirms it unasked without advancing the generation. A refused protected write gives no leave to settle a
choice without the user, a refused withdrawal holds every automatic submission and upload until fresh consent, that
consent enables only work captured after it, and the withdrawn work stays unsent; the order of unrelated work is left
open. A `409` `stale` binds the ID to its bytes and its action's original `categoryGeneration` without a receipt, and
both that generation and the incoming one must be current before the ordinary rules, either mismatch `410` `state_reset`
with the binding unchanged. Work whose admitting generation is gone is reconciled by its durable ID first: a commit
before the pause stands though its acknowledgement was lost, disclosure waits while publication is uncertain, an
unresolved outcome never justifies a reset, and `410` `state_reset` is final for work shown never committed; no receipt
state, field, retention period or error pair is added. The enrolled linked read stays bounded by the agreed durable
head, a sender's pending disposition may come before linked publication, and the sender's query keeps its three forms
with no cursor alphabet defined. Each refusal message says what its instruction now is.

**What holds it.** Every new test and the section's sentence checks were written first and run at `003dd3a9`, compiling
there, with the contract lines, comments and goldens as they stood, the sentence checks before anything else moved.
The models' new rules were written with their tests, so `003dd3a9`'s own operations and history tests were also run
there over copies of `operations.json` carrying the new answers and of `history-state.json` with one query in another
form. `TestPendingWorkWhoseGenerationIsGoneIsReconciledBeforeItIsReset`, its stories built in Go apart from the golden,
passed there, and the controls below hold its rules.
`TestAWriterUnsureWhichChoicesWereAcceptedSendsNothingWithoutFreshConsent` failed with the writer sending, unasked, the
set it was last answered, which enabled history again, and then the withdrawn upload;
`TestARefusedWithdrawalHoldsEverySubmissionAndUploadUntilFreshConsent` failed with one submission and two writes, the
withdrawn upload among them, where the event captured after the consent alone may go.
`TestAnOperationIsCheckedByItsIDBeforeItsCategory` took the stale favorite resent with its generation alone changed by
the ordinary rules, its base the document's revision, where the golden answers `410` `state_reset`: the check compared
the generation the resend carried alone. `operations.json` answered both resends of the pending favorite after the
resume `202` pending (its lines 111 and 117); with each answer replaced by the `410` `state_reset` envelope, built apart
from the golden, the check failed both, answering from the kept receipt, and with a commit of the pending favorite
inserted at the pause, at the resume and after each resend, it took each commit as made and applied it, failing on the
favorites the golden left as they were: nothing compared the admitting generation at commit.
`TestASendersLateOutcomeReachesItsOwnReadAlone` found the enrolled read's high-water and entry at 41, past the agreed
40; `003dd3a9`'s page check took `cursor=&extra=1` as a page and its read took a bare `cursor` as no query, each form
refused by the other check, and `TestASendersQueryIsAbsentOrOneCursor`, over the query as `003dd3a9` read it, took each
malformed form as well formed; and `TestTheSectionStatesASendersAcceptedChoicesAndItsRecovery` and
`TestTheSectionStatesAnOperationsCategoryGenerationAndItsReset` found each new sentence and the reset row absent and
eight superseded phrases present. Thirty-four negative controls ran against `f8d4a747`, each a mutation of one model
rule, golden value or sentence, with the exact set of top level tests predicted to fail and the words predicted in their
failures, each mutation undone from memory and the tree checked clean and green after it. Every control failed exactly
the set predicted, with the words predicted. One prediction was corrected from the code before its run: the outbox a
reconciled commit leaves, mutated to keep the favorite, also holds two playlist operations never committed. One control
shows its rule twice: a stale-bound ID reset whatever its generations fails at the premise of the case that reaches the
ordinary rules before that case's own assertion, and the golden's resend after the merge pins the same rule. Among the
controls: the replaced instructions made to send nothing in either consent case, where each test requires them to fail
as they did; the correction sending for a writer with a submission unanswered or refused, or reconfirming a changed set;
the choice refusal read as leave to send the refused choices again; each half of the stale ID's two-generation check
removed, the reset rebinding the ID, the check moved before the bytes, and a reset whatever the generations; the model's
commit admitting a gone generation; reconciliation ignoring the authority's reachability or the commit's publication,
and a kept committed receipt answered before its publication is verified; a reconciled commit leaving its record pending
or its outbox entry; a reset leaving the pending path open or the outbox entry, and work already reset reconciled again;
the expiry check removed; the stale answer's document and its order moved; the confirmation's heads moved, and the
linked read's, the confirmation's and the refusal's checks each never run; the query rule refusing every continuation,
and each check given a malformed form; the operations paragraph losing what a second stale answer leaves; and the sender
golden's first sender reading another generation.

**What this leaves open.**

- **Which code answers a protected write from a writer whose choices are not bound** at the current generation, as
  `003dd3a9` left it.
- **What a resend is answered while its commit's outcome or publication is uncertain.** The section says nothing is
  disclosed, reset or committed again; naming an answer would add a wire answer, which this change does not, so the
  model holds the resend with no status.
- **What a resend under an expired committed receipt is answered.** The section says it is never applied again and its
  origin adopts a fresh baseline; no status is named.
- **The order of a writer's work unrelated to a refused withdrawal**, which the reading leaves open.
- **The error table's `operation_id_conflict` row** still says "an `operationId` resent with other intent bytes", where
  the operations paragraph now says bound; the reset row is the one error row this change rewrote.
- **How long a disposition is kept and how many entries a sender's page holds**, as `003dd3a9` left it.

**Budget.** Since `003dd3a9`, by additions and deletions, comments included: non-test Go 41 lines (27 added, 14
deleted), comments alone in three files of `internal/api/statewire`: the sender's status, choice and protected-write
comments 14 in `surface.go`, inside their 8 to 14; the operation's and receipt's 23 in `linked.go`, inside 16 to 24; and
the publication resend's 4 in `publication.go`, inside 4 to 6. That is inside this change's cap of 50 and past its aim
of 35 by 6, for the consent and receipt rules documented beside their types. PROTOCOL.md 8, four lines replaced (the
sender qualification, protected writes and operations paragraphs and the reset row), its aim; tests 1,585 lines over six
files; the goldens 49 over four files. Against the base: non-test Go 770 lines over nine files, past its cap of 650 by
120: 52 by `b276d97b`, 55 more by `003dd3a9` and 13 since, whose 41 lines replace comments this PR added; PROTOCOL.md
171, unchanged since `003dd3a9` as its four lines changed replace lines this PR added; tests 6,179 lines over eighteen
files; the thirteen goldens 880. No field was dropped, no guard weakened and no required doc cut to fit.

### Round 4

Commits: `270008b0`, an event published only under an acknowledged publication, the sender's query form, a bound ID's
conflict row and the expire example's order; and this record's, which adds this section, corrects claims above to what
their saved runs show, and states the sender's query and the conflict in `wire.md`'s rule as PROTOCOL.md now does.
Nothing is served yet: no production Go file moved since `9bc550f9`, and `ProtocolVersion` stays 1. Every run as above.

**What it supersedes.** The sections above stand as the record up to `9bc550f9`, the open item on the
`operation_id_conflict` row settled below. Three of their claims about their runs were corrected in place to what the
saved runs show, and one fact added: nineteen of the first forty-four controls predicted their words, not each of them;
the second set of new tests ran before the declarations and sentences each pins moved, after `f50fa7bc` had moved two
others; the third set ran with the contract lines, comments and goldens as at `003dd3a9`, the models' new rules written
with the tests; and `TestPendingWorkWhoseGenerationIsGoneIsReconciledBeforeItIsReset` passed at `003dd3a9`.

**The second sender's event stays pending.** At `9bc550f9`, `history-state.json`'s last read of the second sender
showed its event published, at a high-water of 2, which nothing in the story allows: that event is never delivered and
no publication is acknowledged, the agreed head staying 40. A step before that read recorded it published whatever had
happened. The step is gone, and the read moved to directly after "the refusal alone leaves the event pending", before
the first sender's device loses its enrollment and the history category is paused and resumed, as "the second sender's
next read holds nothing new, its event still pending": `changes` `[]`, `exhausted` `true`, its high-water 1 and the
cursor it read with, the dropped read's cursor gone with it. The story's model
(`TestASendersLateOutcomeReachesItsOwnReadAlone`) now fails a disposition recorded `published` unless an acknowledged
publication covers it, the head a confirmation proposed for its event at or under the agreed one, and fails a step
named for a case the golden does not hold. No delivery or acknowledgement was added to make `published` true.

**The sender's query form.** The dispositions paragraph now says that the query's form is checked before any cursor is
looked up: a query that is not absent, `cursor=` with no value or `cursor=` with one value and no `&` is `400`
`bad_request`, refused before a cursor issued to another sender could be `403` `forbidden`. That is the test-local rule
the fixture check and the model's read share (`senderQuery`), and the read refuses the form before it looks a cursor up.
Cursors stay opaque: no alphabet or encoding is named. `TestTheSectionStatesASendersOwnDispositionRead` pins the
sentence.

**A bound ID's conflict.** The error table's `409` `operation_id_conflict` row now says "other intent bytes under an
`operationId` the bridge has bound", as the operations paragraph does, still marked `(reserved; no route sends it)` and
in its place. `TestTheSectionStatesAnOperationsCategoryGenerationAndItsReset` pins the row, and the error-table guards
stay green.

**The expire example.** The token lifecycle bullet gave `bridge token expire <id> --in <duration>`, and Go's flag
parsing stops at the first argument that is not a flag, so in that order `--in` is never read. A binary built at
`9bc550f9` ran both orders against a temporary config, with an ID no token has and no token minted:
`bridge token expire --config <config> <id> --in 24h` exited 2 with
`expire: must specify either --in <duration> or --clear`, and `bridge token expire --config <config> --in 24h <id>`
exited 1 with `expire: token not found`. The bullet now gives `bridge token expire --in <duration> <id>`. README.md,
`docs/` and `ops/`, this log aside, give no token ID ahead of `--in`, `--clear` or `--config`.

**What holds it.** Each new check ran first at `9bc550f9`, with the test files changed and PROTOCOL.md and the golden
as they were there. `go test ./internal/api/statewire/ -run
'^(TestASendersLateOutcomeReachesItsOwnReadAlone|TestTheStateHistoryGoldenIsItsTypes|TestASendersPageKeepsItsOrderAndItsEntriesTheirKind)$'
-count=1 -v` failed `TestASendersLateOutcomeReachesItsOwnReadAlone` alone, with `f68e0a2c-4b5d-4e6f-b071-8c9d0e1f2a3b is
recorded published for {bearer:b device:d2}, and no acknowledged publication covers it`. `go test ./internal/api/ -run
'^(TestTheSectionStatesASendersOwnDispositionRead|TestTheSectionStatesAnOperationsCategoryGenerationAndItsReset)$'
-count=1 -v` failed both: the first with `the dispositions paragraph does not say "The query's form is checked before
any cursor is looked up: …"`, the second with `0 lines are the row "|    409 | …the bridge has bound; nothing changes
(reserved; no route sends it) |", want one`. The check that every step runs could not fail at `9bc550f9`, where each
step's name was a case's; there, with the case renamed in the golden and the old step kept, the first command failed
`TestASendersLateOutcomeReachesItsOwnReadAlone` with `the step before "the second sender reads on to its event's
publication" never ran: history-state.json has no case of that name`.

Five negative controls ran against `270008b0`, one at a time, each with the exact set of top level tests predicted to
fail and the words predicted, each mutation undone from memory and the tree checked clean and green after it, the first
three over statewire's whole package and the last two over `internal/api`'s eleven section, contract and error-table
tests. Each failed exactly as predicted:

- the dropped step put back under the renamed case, the second sender's event recorded published:
  `TestASendersLateOutcomeReachesItsOwnReadAlone` alone, with `f68e0a2c-4b5d-4e6f-b071-8c9d0e1f2a3b is recorded
  published for {bearer:b device:d2}, and no acknowledged publication covers it`;
- the same step recording the first sender's event, delivered and refused: that test alone, with
  `e57d9f1b-3a4c-4d5e-af60-7b8c9d0e1f2a is recorded published for {bearer:a device:d1}, and no acknowledged publication
  covers it`;
- the dropped step under the old case's name: that test alone, with `the step before "the second sender reads on to its
  event's publication" never ran: history-state.json has no case of that name`;
- the dispositions paragraph without the new sentence: `TestTheSectionStatesASendersOwnDispositionRead` alone, with `the
  dispositions paragraph does not say "The query's form is checked before any cursor is looked up: …"`;
- the conflict row as at `9bc550f9`: `TestTheSectionStatesAnOperationsCategoryGenerationAndItsReset` alone, with `0
  lines are the row "|    409 | …the bridge has bound; nothing changes (reserved; no route sends it) |", want one`, the
  error-table guards green.

**Budget.** Since `9bc550f9`, by additions and deletions, comments included: non-test Go none; PROTOCOL.md 6, three
lines replaced (the dispositions paragraph, the conflict row and the expire example), inside its cap of 8; tests 52
lines over two files, inside 120; the golden 10. Against the base: non-test Go 770 lines over nine files, as at
`9bc550f9`; PROTOCOL.md 171, unchanged, its three lines replacing lines this PR had added or changed; tests 6,195 lines
over eighteen files; the thirteen goldens 878.
