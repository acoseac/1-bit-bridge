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
  before this merges.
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
