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
through the real store, its exits, stdout and stderr). They pass unchanged at the head.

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
level tests predicted to fail and the words predicted in each failure, a command that names its tests required to show
each of them run, and each mutation undone and the tree checked clean after it. Every control's failing tests were
exactly the set predicted, an empty set for the one predicted green. Five failure messages were mispredicted, each in
its words alone: one control served the membership route with the token list's handler, whose array the test failed to
decode before it reached the status the prediction named, and four predictions left out the quotes the test writes
with `%q`.

Two controls found what the guards did not see. A reserved route set inside a bold lead-in, but not at its start,
passed every guard that existed and failed `TestNoReservedRouteIsALiveContract` alone. A struct statewire declares
with no row in the section's shapes failed only `TestTheSharedStateSectionGivesEveryShapesKeys`.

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

**What holds it.** Each new test and golden was run before any declaration or sentence moved, and each test failed for
what it pins: the goldens' new keys unknown to the types, the models' rules unmet (the refusals' former instructions
sending a withdrawn upload and a withdrawn choice again, no reserved route of the ordinary authority taking a query),
and the section's rows and sentences absent; `f50fa7bc`'s test and the PATCH row's check failed against the section and
the row as they were. One new test passed there, as it must: `TestEachNewCounterCarriesAnIntegerAFloatCannot` reads the
goldens' raw values, which held their counters from the start, and four of the controls show it fails where a counter is
one a float64 keeps. Twenty-nine negative controls ran against `262474d6`, each a mutation of one golden value, row,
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
