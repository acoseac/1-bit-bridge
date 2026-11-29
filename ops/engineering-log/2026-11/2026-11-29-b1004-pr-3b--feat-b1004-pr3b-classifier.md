## 2026-11-29 — B1004 PR 3b: one classifier on every byte route, the counters and the metrics socket, and the library hold's cut

Branch `feat/b1004-pr3b-classifier`, from main `e68bb466` (PR 3a's merge `ed64e8f6` and two player
commits after it, which touch none of this PR's files). The second of B1004's bridge PRs
(`ops/plan-b1004-direct-media-bridge.md`, "the plan", cited by section). Everything is off by
default, and with it off every byte route answers byte for byte as before. PR 3a's fact interface
is consumed as written; the Reader's `Config` gained two additive fields. The rules are
`.claude/rules/direct-media.md`'s, with a line in `wire.md` and one in `admin-console.md`;
`PROTOCOL.md` gains three rows of its error table.

### The premise, checked at e68bb466

- `internal/api/files.go`: `/v1/read` `:235` and `/v1/download` `:241` into `serveFile`
  `:264-365`; the routing block `:281-300`, the proxy at `:296`; the one resolution,
  `ResolveChecked`, at `:302`; the open, `fsutil.OpenAsFile`, at `:342`; `http.ServeContent` at
  `:364`; `serveVariant` `:405-604`, its `variant_*` writes at `:407`, `:415`, `:424`, `:465`,
  `:480` and `:593`; `writeResolveError` `:736-755` (`bad_request`, `not_found`, `internal`).
- `internal/admin/player_audio.go`: `variantIDPattern` `:75`, its refusal `:316-319`, which the
  DSD compact tier's id met; `servePlayerBytes` `:305-440` (routing `:329-340`, the resolution
  `:342`, the open `:422`, the serve `:439`); `serveRoutedAudio` `:517-537`, the proxy call `:531`;
  `routedAudioWriter` `:542-579`.
- `internal/api/upnp_proxy.go:95-113`, `proxyUPnP`, its serve at `:104`, copied at
  `internal/upnpproxy/proxy.go:261`.
- `internal/admin/admin.go:2199` serves the metrics registry on the admin listener; the byte
  registrations `:2143-2144`; `Deps.ProxyUPnPAudio` `:417`, `BeginPlaybackSession` `:423`. Nothing
  counted bytes by class.
- `cmd/bridge/main.go:4978`, `api.New`'s chain; the console's deps `:6668` and `:6672`.
- PR 3a's `Facts`, `Snapshot`, `Hold` (its `CheckedAt`, and a generation that moves only on a
  change), `Hold.AdmitsAt` and `ConfirmBound` as its rules file states; `Reader.Run` calls `OnPoll`
  alone (`state.go:439`), and `Poll` calls nothing.
- Beside them: PR 3a's decode takes a `minClientVersion` by its alphabet (`decode.go:259`, "next"
  taken), while the updater reads a malformed floor as none (`updater.go:1154`); Go 1.27.3's
  `http.ServeContent` drops its copy's error (`net/http/fs.go:431`); `/v1/read` and `/v1/download`
  are streaming routes with no write deadline (`route_classification.go:205-206`); the request log
  skips a re-panicked `http.ErrAbortHandler` (`middleware.go:210-304`, the recoverer `:317-341`);
  quic-go v0.65.0's HTTP/3 server recovers a handler's `http.ErrAbortHandler` and resets the stream
  with `ErrCodeInternalError` (`http3/server_conn.go:225-256`), and its response writer's
  `SetWriteDeadline` sets the stream's (`http3/response_writer.go:389`), which one HTTP/3 request
  in a test then showed (`TestAnHTTP3StreamIsCutWhereTheHoldIsPlaced`).

Every premise held.

### What was built

- **The classifier** (`class.go`, `classify.go`): eight classes and three refusals; `Classify` in
  §5.2's order (the rules file), pure; versions compared as the updater compares them;
  `UnusableCutoff`, a cutoff in force whose `minClientVersion` does not parse, which refuses every
  surface 503 and which the doctors say.
- **The facts learned from the signer** (`facts.go`): `Learned`, the publication facts keyed by
  the path below the mount, the size and the mtime, and the rollback fact at the highest version
  named, each standing 600 s, at most 10,000 publication facts, the oldest dropped first; PR 3c
  records them through `RecordPublication`, `ClearPublication` and `RecordRollback`, pinned in the
  rules file.
- **The counters and the counting writer** (`count.go`): an atomic counter a class and a refusal
  under a 128-bit boot ID; the writer counts a GET's 200 or 206 body as each write returned it,
  implements `Unwrap` and `Flush` and no `ReadFrom`, and for an eligible body splits each write
  into pieces of at most 256 KiB, each asked of the library hold first.
- **The guard** (`guard.go`, `poll.go`): `Guard.Admit`, the one call each byte route makes after
  its open and before any header, takes the poll signal's channel and then the snapshot; an
  eligible body's write deadline is set from the library hold's confirmation (the earlier of
  `CheckedAt + ConfirmBound` and `validUntil`) and a renewer extends it at each poll that confirms
  it; a cut counts, logs at Info with no path, tells the route, and aborts the handler.
  `PollSignal` is closed and replaced inside `Poll` once the snapshot is stored.
- **The metrics socket** (`metrics.go`): §6's document and transport, the stale-socket proof, the
  peer check, and `Serving` as its path still naming the socket made; `Config.MetricsServing`
  folds a socket that does not serve into the snapshot's `CannotRun`.
- **The API** (`internal/api/direct_media.go`, `files.go`, `upnp_proxy.go`, `middleware.go`,
  `api.go`): `WithDirectMedia`; admission after the open in `serveFile`, before `ServeContent` in
  `serveVariant`, and around the relay in `proxyUPnP`, which takes an upstream's two error headers
  off while direct media is on; the error-code mark on `/v1/read` and `/v1/download`; the request
  log's record of a cut.
- **The console** (`internal/admin/player_direct_media.go`, `player_audio.go`, `admin.go`,
  `handlers_api.go`): `Deps.DirectMedia`; admission after `openPlayerFile` and around
  `serveRoutedAudio`; `routedAudioWriter` gains `Unwrap`, `Flush` and the strip; the mark on the
  two registrations; a rendition id in `^[a-z0-9-]{1,128}$` while direct media is on.
- **Serve and the doctors** (`cmd/bridge/serve_direct_media.go`, `main.go`,
  `doctor_direct_media.go`): the guard, the counters, the facts' store, the poll signal and the
  metrics socket, made only while direct media is on at serve's start, the socket before the
  reader's first poll, stopped and joined with the watcher; both doctors say a socket that does
  not serve apart from a setting that cannot run, and a cutoff that does not parse; `bridge
  doctor` asks whether a process answers on the socket.
- **`PROTOCOL.md`**: 403 `library_held` (with `X-Onebit-Error-Scope: library`), 403
  `direct_media_required` and 503 `policy_unavailable`, written from `internal/api`'s constants,
  where the error-table guards read them; additive, `ProtocolVersion` stays 1. The app's copy
  follows in its mirror PR.

### Readings taken where the plan and the brief are silent

- **The metrics socket's state reaches the classifier through the snapshot**: a socket that does
  not serve names `directMedia.metricsSocket` in `CannotRun` at each poll, so
  `Snapshot.PolicyCurrentAt`, both doctors and the metrics document see what the classifier sees,
  and PR 3a's types are unchanged.
- **The guard takes the poll signal's channel before it reads the admitting snapshot**, so no
  poll between the two goes unheard by the renewer.
- **The deadline seam takes the budget left**, on the Reader's clock; production adds it to the
  wall clock, and the tests drive expiry and renewal by the injected clock and `Poll`.
- **A write that errs while the rule no longer admits cuts too**, beside a write its deadline
  ended: HTTP/2 resets the stream at the deadline, which the writer reads as another error than a
  timeout.
- **An abort that is not the library hold's keeps the request log as it was**: only a response
  the guard marked cut is recorded on the re-panic.
- **A nil `*Learned` is never put in the classifier's interface**, where it would read as a store.
- **The 503's words name no library hold**: an unknown one is answered as any state the bridge
  cannot vouch for, never with the held message.
- **Deferred**: `serveVariant`'s lookup and freshness made one function the route and
  `/v1/media-url` share is PR 3c's, that route being its second caller. The library hold over a
  hosted tenant's library on disk is a later change.
- **What stays**: a body already handed to the kernel's buffers or a proxy can still arrive after
  the cut; the bound is on the bridge's last write, not the client's last byte.

### Red first, the stand-in and the negative controls

The byte-identity goldens came first (`a43c882f`, the base's code with the two tests and their
goldens alone): `TestTheByteRoutesAnswerAsTheBaseWithDirectMediaOff` (24 cases) and
`TestTheConsolesByteRoutesAnswerAsTheBaseWithDirectMediaOff` (22 cases), `Date` and
`X-Request-Id` compared by presence and form, a multipart boundary by form, everything else byte
for byte, written only with `BRIDGE_WRITE_BYTE_ROUTE_GOLDEN=1`; both pass on that tree and at the
head.

The red-first cases ran against a stand-in for the base's serving, built in place with nothing
tracked edited: `Guard.Admit` a pass-through that classifies, counts and holds nothing. Predicted
in writing before the run, 22 went red and the 7 predicted green stayed green. Red: the guard's
`TestAHoldPlacedMidBodyCutsItAtTheNextBoundedWrite`,
`TestAStalledWriteStartedJustBeforeExpiryEndsAtTheDeadline`,
`TestAHealthyBlockedWriteOutlivesTheConfirmationBoundUnderAnActiveHold`,
`TestTwoBlockedTransfersRenewApartAndAFinishedOneStops`,
`TestAReleaseAdmitsNewBodiesAndRevivesNoneItCut`,
`TestAnEligibleBodyWhoseDeadlineCannotBeSetIsRefused` and
`TestTheCountingWriterCountsOnlyAGetsSuccessfulBody`; the API's
`TestAHeldLibraryRefusesAnEligibleOriginalOnBothRoutes`,
`TestEachRowOfTheTableIsServedAndCountedInItsClassOnEveryRoute`,
`TestTheCountersCountTheBodyBytesEachTransportTook`,
`TestAHoldPlacedMidBodyCutsAPlaybackReadAndADownload`,
`TestAnHTTP3StreamIsCutWhereTheHoldIsPlaced`,
`TestAReplacementBetweenResolutionAndOpenIsJudgedAsTheFileOpened`,
`TestALaterByteRequestIsJudgedAsTheStateStandsWhenItComes`,
`TestACutoffInForceWhoseVersionDoesNotParseRefusesEveryApp` and
`TestARootAddedBetweenTheResolutionAndTheOpenChangesNothing`; the console's
`TestTheConsolesByteRoutesRefuseAnEligibleOriginalOfAHeldLibrary`,
`TestTheConsolesReplacementIsJudgedAsTheFileOpened`, `TestAConsoleBodyIsCutWhereTheHoldIsPlaced`
and `TestTheConsolesBytesAreCountedInTheirClass`; and serve's
`TestADirectMediaStartHoldsItsLibraryAndServesItsMetrics` and
`TestAnOccupiedMetricsSocketPathRefusesTheEligibleClass`. Green, what the base serves too:
`TestAHeldLibraryServesEveryClassButTheEligibleOne`,
`TestTheConsolesByteRoutesServeEveryOtherClassOfAHeldLibrary`,
`TestARequestForARenditionNeverAsksTheRoutingTable`, both goldens,
`TestAMirrorOnlyStartServesEveryByteRouteAsBefore`, and
`TestARelayedUpstreamErrorLosesTheBridgesErrorHeadersWhileDirectMediaIsOn`, whose strip is outside
the guard (its control is below).

Thirty control runs, predicted in writing before they ran, each a mutation of the built code
alone through `go test -overlay`, its anchor asserted to occur once, the tree clean after each;
every one went red as predicted, by name, and the predicted greens stayed green:

| Control | Red |
|---|---|
| the library hold asked once a response, not before each write (three runs) | `TestAHoldPlacedMidBodyCutsItAtTheNextBoundedWrite`, `TestAReleaseAdmitsNewBodiesAndRevivesNoneItCut`, `TestAHoldPlacedMidBodyCutsAPlaybackReadAndADownload`, `TestAnHTTP3StreamIsCutWhereTheHoldIsPlaced`, `TestAConsoleBodyIsCutWhereTheHoldIsPlaced` |
| local variants refused while the library is held (two runs) | `TestAHeldLibraryServesEveryClassButTheEligibleOne`, `TestTheConsolesByteRoutesServeEveryOtherClassOfAHeldLibrary` |
| the routing step after the stat | `TestAHeldLibraryServesEveryClassButTheEligibleOne`, `TestTheCountersCountTheBodyBytesEachTransportTook`, `TestTheByteRoutesAnswerAsTheBaseWithDirectMediaOff`, `TestARequestForARenditionNeverAsksTheRoutingTable` |
| a second resolution of the path | `TestARootAddedBetweenTheResolutionAndTheOpenChangesNothing` |
| the counter before the status check (two runs) | `TestTheCountersCountTheBodyBytesEachTransportTook`, `TestTheCountingWriterCountsOnlyAGetsSuccessfulBody` |
| the mark dropped from `/v1/download` | `TestEveryErrorOfTheByteRoutesCarriesItsCodeWhileDirectMediaIsOn`, `TestAHeldLibraryRefusesAnEligibleOriginalOnBothRoutes` |
| the deadline's renewal removed | `TestAHealthyBlockedWriteOutlivesTheConfirmationBoundUnderAnActiveHold`, `TestTwoBlockedTransfersRenewApartAndAFinishedOneStops` |
| an upstream's two error headers relayed (two runs) | `TestARelayedUpstreamErrorLosesTheBridgesErrorHeadersWhileDirectMediaIsOn`, `TestTheConsolesErrorsCarryTheirCodeWhileDirectMediaIsOn` |
| no policy taken read as not migrated | `TestTheClassifierDecidesEachRowInItsOrder` |
| a cut recorded as a completed download | `TestAHoldPlacedMidBodyCutsAPlaybackReadAndADownload` |
| a cut not recorded | `TestAHoldPlacedMidBodyCutsAPlaybackReadAndADownload` (`TestAnAbortThatIsNotTheHoldsKeepsTodaysRequestLog` green) |
| no cut on a deadline's error | `TestAStalledWriteStartedJustBeforeExpiryEndsAtTheDeadline` |
| admission on the library hold's state alone | `TestAHeldLibraryRefusesAnEligibleOriginalOnBothRoutes` |
| a deadline that cannot be set ignored | `TestAnEligibleBodyWhoseDeadlineCannotBeSetIsRefused` |
| the metrics socket's state ignored | `TestAMetricsSocketThatDoesNotServeMakesNoPolicyCurrent` |
| no poll signal | `TestEachPollFiresItsSignalOnceItsSnapshotIsStored` |
| classified by the resolution's stat | `TestAReplacementBetweenResolutionAndOpenIsJudgedAsTheFileOpened` |
| any socket at the path taken for stale | `TestAStaleSocketIsReplacedAndAnythingElseIsLeft` |
| any peer served | `TestTheMetricsSocketServesItsOneRouteToItsPeerAlone` |
| the mark set with direct media off (two runs) | `TestTheByteRoutesAnswerAsTheBaseWithDirectMediaOff`, `TestTheConsolesByteRoutesAnswerAsTheBaseWithDirectMediaOff` |
| the guard made for a mirror-only start | `TestAMirrorOnlyStartServesEveryByteRouteAsBefore` |
| serve's socket always read as serving | `TestAnOccupiedMetricsSocketPathRefusesTheEligibleClass`, both its cases |
| the doctors' socket line dropped | `TestTheDirectMediaLineStatesTheState` |
| the doctors' cutoff line dropped | `TestTheDirectMediaLineStatesTheState` |

### The plan's §7.3 items this PR lands

- **Variant routing**, its byte-route half: a rendition through `/v1/read` and `/v1/download` with
  a `Range` counts `local_variant` (`TestTheCountersCountTheBodyBytesEachTransportTook`,
  `TestEachRowOfTheTableIsServedAndCountedInItsClassOnEveryRoute`); a request with a variant never
  asks the routing table (`TestARequestForARenditionNeverAsksTheRoutingTable`); the console plays
  the DSD compact tier's rendition (`TestTheConsolesByteRoutesServeEveryOtherClassOfAHeldLibrary`).
  A rendition answered `bridge` `local_variant` with no signer is the resolver's, PR 3c's.
- **The classifier**: §5.3's rows in each column and its refusals in their order
  (`TestTheClassifierDecidesEachRowInItsOrder`,
  `TestEachRowOfTheTableIsServedAndCountedInItsClassOnEveryRoute`); §5.4's later byte requests
  (`TestALaterByteRequestIsJudgedAsTheStateStandsWhenItComes`); §5.8's root change
  (`TestARootAddedBetweenTheResolutionAndTheOpenChangesNothing`).
- **The counters' exactness**, §6.3's list: `TestTheCountersCountTheBodyBytesEachTransportTook`,
  `TestTheCountingWriterCountsOnlyAGetsSuccessfulBody`, `TestTheConsolesBytesAreCountedInTheirClass`.
- **The metrics socket**: the golden document with every key at zero
  (`TestTheMetricsDocumentIsItsGolden`); the allowed UID served and another closed unread
  (`TestTheMetricsSocketServesItsOneRouteToItsPeerAlone`); a stale socket replaced, a regular file
  left as it is, the endpoint closed and the eligible class refused, the socket gone after the
  teardown (`TestAStaleSocketIsReplacedAndAnythingElseIsLeft`,
  `TestAnOccupiedMetricsSocketPathRefusesTheEligibleClass`,
  `TestADirectMediaStartHoldsItsLibraryAndServesItsMetrics`).
- **The wiring**, its byte-route half: a real serve with direct media on, the metrics socket
  answering and gone at serve's return (`TestADirectMediaStartHoldsItsLibraryAndServesItsMetrics`);
  everything off answering every byte route as before, byte for byte, headers included
  (`TestTheByteRoutesAnswerAsTheBaseWithDirectMediaOff`,
  `TestTheConsolesByteRoutesAnswerAsTheBaseWithDirectMediaOff`), and a mirror-only start the same
  (`TestAMirrorOnlyStartServesEveryByteRouteAsBefore`). `/v1/media-url` end to end is PR 3c's.
