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

### Readings taken where the plan is silent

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

### Since 44756870

- **The body's end is flushed while the library hold still bounds it.** An HTTP/1.1 or HTTP/2
  response writer keeps the last bytes a handler wrote (HTTP/2 up to 4 KiB a stream) until the
  handler returns, so those bytes went to the transport after the guard had joined its renewer and
  lifted the deadline, the library hold never asked about them. `bodyHold.end` now asks the rule,
  flushes through the seam (`WriteDeadline.Flush`, `http.ResponseController`'s) while the renewer
  runs, and only then joins it: a rule that no longer admits cuts the body unflushed, a flush that
  ends on the deadline or fails once the rule no longer admits cuts it, and any other failure is a
  client gone, no cut; a nil flush ends the body whole and its deadline is lifted. The cut's
  `panic(http.ErrAbortHandler)` leaves the route's other deferred calls to run (each route defers
  its file's close before the guard's end), and a panic already under way at the end joins the
  renewer and goes on with its own value. Both error marks forward `FlushError`
  (`internal/api/direct_media.go`, `internal/admin/player_direct_media.go`), so the guard and the
  request log read a flush's error.
- **Where completion is counted**: `recordRequest` (`internal/api/middleware.go`) writes
  `download_complete` and the throughput sample once the handler has returned, for a 200 or 206 of
  2 MiB or more, never for a response marked cut and now never for one whose flush failed
  (`statusWriter.unflushed`, set by its `FlushError`); the class bytes are counted write by write
  in the counting writer, whatever the end.
- **The deadline is an instant**: `Set(at time.Time)`, the earlier of the confirmation's bound and
  the file's `validUntil`, computed once from the snapshot (`holdDeadline`). The duration the seam
  took before was added to a later reading of the clock, so the deadline drifted by the time
  between the two readings. The fixtures that run a real transport take fake facts anchored to the
  wall clock (`directmediafake.NewWallFacts`), whose seam converts the instant
  (`Facts.WallDeadline`); the fake-clock cases stay exact, on a clock that steps 1 ms at each
  reading, with a case where the file's `validUntil` comes first.
- **The mount root itself is inside the mount**: a path equal to `libraryRoot` is classified as
  one below it.
- **`bridge doctor` ties the metrics socket to serve**: it reads the listener's pid by
  `SO_PEERCRED` (`directmedia.PeerPID`) and compares it with the pid the data dir records for its
  running serve; another process's listener is a socket that does not serve. Where the tie cannot
  be made (this user may not connect, the listener's credentials cannot be read, or the data dir
  records no running serve) the line says the socket answers unverified, and an ok becomes a warn
  naming what to run. A doctor run as another UID meets a 0600 socket it may not connect to, which
  the case stands in for by mode 0, a test being unable to change its UID.
- **The metrics socket answers every method but GET 405 with `Allow: GET`**, HEAD included, in its
  handler; the mux had answered HEAD as a GET.
- **A start takes the lock beside the socket's path** (`<socket>.lock`, an flock) before it judges
  and binds the path, and holds it while the socket serves; a start that cannot take it refuses,
  the path left as it is. The two-starter case races its starters, and the window the lock closes,
  a few microseconds between one starter proving the socket stale and removing it, is one a race
  seldom lands in, so a second case holds the lock itself, as the other starter would.

Red first: ten cases, predicted in writing, ran against 44756870's code with the new tests and
went red as predicted, then green: `TestAHoldPlacedWhileTheLastBytesWaitInTheTransportCutsThem`,
`TestAFlushHeldAcrossAConfirmingPollEndsTheBodyWhole` and
`TestAFlushThatFailsWhileTheHoldAdmitsIsNoCut` (no flush came),
`TestAHoldPlacedBeforeTheBodysEndCutsItWithoutAFlush` (the end answered nil),
`TestTheDeadlineIsExactlyTheEarlierOfTheConfirmationsBoundAndValidUntil` (12:00:05.001 for
12:00:05), `TestTheClassifierDecidesEachRowInItsOrder` (the mount itself `non_r2_source`),
`TestTheMetricsSocketServesItsOneRouteToItsPeerAlone` (HEAD 200, POST's `Allow` "GET, HEAD"),
`TestAFlushThatFailsThroughTheChainEndsNoCompletedDownload` (no flush reached the transport),
`TestAConsoleFlushTheDeadlineEndsCutsTheBody` (the handler ended nil) and
`TestBridgeDoctorTiesTheMetricsSocketToTheServeOfItsDataDir` (an unrelated listener called
serving, a socket this user may not connect to called not serving).

The change as real clients see it, and the counts:

- `TestARealClientSeesTheCutAsAnIncompleteResponse`: over HTTP/1.1 and HTTP/2, the writer blocked
  on 16 KiB kernel buffers and the library held, the body ends in an error short of the file, the
  client reading past the hold only what was on its way (64 KiB at most in 26 runs, held under
  256 KiB), the cut said once and the one access record marked cut.
- `TestAnHTTP2TailWaitingForFlowControlIsCutAtTheBodysEnd`: a raw HTTP/2 client grants no
  flow-control credit and asks for an eligible range of 1,000 bytes, which stay in the HTTP/2
  writer's buffer; the headers come as the end flushes, the library is held then, and the flush
  ends at the deadline (its confirmation 3 s old, so 2 s ahead with no poll to extend it): the
  stream is reset with none of the body sent, the cut recorded with its 1,000 bytes and no
  completed download. HTTP/2 resets the stream at the deadline before the handler's flush returns,
  so the case waits for the access record where it is logged (`loggingtest.ParkOn`).
- `TestTheCountersCountTheBodyBytesEachTransportTook`'s hang-up case counts exactly what the
  transport's writes took, summed by a writer beneath the handler.
- `TestEachRowOfTheTableIsServedAndCountedOnTheConsolesRoutes`: the table's nine rows in each of
  its three columns on the console's ranged play, download and HEAD, 81 cases.

Twenty controls, predicted in writing, each a mutation of the committed code alone through
`go test -overlay`, its anchor asserted to occur once, the tree clean after each. Nineteen went red
as predicted, by name, and the predicted greens stayed green; the API mark's went red wider than
predicted. The doctor's pid check first failed to build, a variable left unused (an invalid
control, never a pass), and went red as predicted once it kept it. The cut without its abort first
went red on HTTP/2 alone: on HTTP/1.1 the small buffers kept the transfer past the write deadline,
which still ended the body short, the client reading about 800 KB past the hold with the cut said
once a write; the real-client case's bound and its count of cut lines came from that, and the
control then went red on both transports.

| Control | Red |
|---|---|
| the end's flush after the renewer's stop | `TestAFlushHeldAcrossAConfirmingPollEndsTheBodyWhole` |
| the instant made from a duration added to a later reading of the clock | `TestTheDeadlineIsExactlyTheEarlierOfTheConfirmationsBoundAndValidUntil`, both its cases |
| the mount root's equality out | `TestTheClassifierDecidesEachRowInItsOrder` |
| the doctor's pid check out | `TestBridgeDoctorTiesTheMetricsSocketToTheServeOfItsDataDir`, its other-process case alone |
| no flush at the end (two runs) | the guard's four end cases; `TestAFlushThatFailsThroughTheChainEndsNoCompletedDownload`, `TestAnHTTP2TailWaitingForFlowControlIsCutAtTheBodysEnd` |
| the rule not asked before the flush | `TestAHoldPlacedBeforeTheBodysEndCutsItWithoutAFlush` |
| every failed flush a cut (two runs) | `TestAFlushThatFailsWhileTheHoldAdmitsIsNoCut`; `TestAFlushThatFailsThroughTheChainEndsNoCompletedDownload` |
| the API's mark drops a flush's error | `TestAnHTTP2TailWaitingForFlowControlIsCutAtTheBodysEnd` and, wider than predicted, `TestAFlushThatFailsThroughTheChainEndsNoCompletedDownload`: the mark sits outside the request log, so the error it drops is lost to the log as well as to the guard |
| the console's mark drops a flush's error | `TestAConsoleFlushTheDeadlineEndsCutsTheBody` |
| a failed flush still a completed download | `TestAFlushThatFailsThroughTheChainEndsNoCompletedDownload` |
| no recover at the end | `TestAPanicUnderWayAtTheBodysEndKeepsItsValue` |
| HEAD served by the metrics socket | `TestTheMetricsSocketServesItsOneRouteToItsPeerAlone` |
| a socket this user may not connect to taken for one that does not serve | `TestBridgeDoctorTiesTheMetricsSocketToTheServeOfItsDataDir`, that case alone |
| no running serve recorded taken as verified | `TestBridgeDoctorTiesTheMetricsSocketToTheServeOfItsDataDir`, that case alone |
| each write counted whole, whatever its transport took | `TestTheCountersCountTheBodyBytesEachTransportTook`, its hang-up case (327,680 counted, 294,912 taken) |
| the console held to the cutoff | `TestEachRowOfTheTableIsServedAndCountedOnTheConsolesRoutes`, the six cases of an app below it beside a policy taken |
| a cut that does not abort | `TestARealClientSeesTheCutAsAnIncompleteResponse`, both transports (HTTP/1.1 819,200 bytes past the hold and the cut said 26 times, HTTP/2 the whole file) |
| no lock on the socket's path | `TestAStarterThatFindsThePathsLockHeldLeavesItAsItIs` (`TestTwoStartersOfOneSocketPathLeaveTheWinnerServing` green, as predicted) |

The production change since 44756870 is +117 lines net over nine files (+159, -42), within its
budget; the test-only fakes (`internal/directmedia/directmediafake`) are +112 beside it.

### Since 04204311

- **What an HTTP/3 transport keeps past a flush that answered is stated, and held from both
  sides.** quic-go v0.65.0 returns a stream's write once what remains past the credit its peer
  granted fits the stream's pending frame (`send_stream.go`: `write`, lines 263 to 284;
  `canBufferStreamFrame`, lines 341 to 350, bound by `protocol.MaxPacketBufferSize`, 1,452 bytes,
  `internal/protocol/protocol.go` line 111), the popper waking the writer at the pop that brings
  the remainder within it (`getDataForWriting`, lines 547 to 561), and sends that frame when credit
  arrives, past any deadline. http3 keeps a body under 4,096 bytes until its headers are written
  (`response_writer.go`: `maxSmallResponseSize`, line 33; `Write`, lines 172 to 180), so the body's
  end flush writes all of it (`FlushError`, lines 278 to 284). The library hold therefore bounds the
  bridge's last eligible write and its final flush, and up to 1,452 bytes of stream data per response
  stream, HTTP/3's framing included, may still arrive once that flush has answered: the rule's "What
  stays" says so. `TestAnHTTP3ResponseKeepsNoMoreThanItsStreamsPendingFramePastItsFlush` runs a real
  HTTP/3 client with a fixed stream window of 2,048 bytes: the two response headers that vary, the
  request's id and the date, are pinned, each stream's HEADERS and DATA frames are measured from the
  server's own trace, and the body is sized by asking and correcting until the stream comes to the
  window and 1,452 bytes, a body of 3,332 bytes beside a HEADERS frame of 165, then 1,453, a body of
  3,333 (the HEADERS under the quarter of the window whose reading would grant credit). At 1,452 the
  flush answers and the handler ends uncut; the library is held once its record is logged, and the
  body arrives whole as the client reads, its 3,332 bytes counted. At 1,453, the library held as the
  end's flush begins, after the guard's last admission, the server's STREAM_DATA_BLOCKED names the
  window, no record is logged, and the client's going away ends the response cut. A quic-go upgrade
  is checked by this case: with `canBufferStreamFrame`'s bound one byte wider, in a whole copy of the
  module through an alternate go.mod (`-modfile`, since the go command refuses an overlay of the
  module cache), the 1,453 case went red, its record uncut, while the 1,452 case, and both cases over
  the copy unwidened, stayed green.
- **The end's renewer is joined whatever its flush does.** A panic out of the end's flush, or out
  of its admission, skipped the renewer's stop and join, so the renewer ran on and extended the
  finished response's write deadline at its next confirming poll: over HTTP/1.1 keep-alive, the
  connection's next request; over HTTP/2, a stream the server had released. The stop and the join
  run in a deferred call around the flush (`TestAFlushThatPanicsLetsTheRenewerGo`).
- **A response no body of which reaches the wire is never cut.** The end decided on `status != 0`,
  so a HEAD, a 304 or a 204 the library was held over after its headers was aborted with no body to
  stop. `countingWriter.bodied` decides now (not a HEAD, and a status of 200 or more but 204 and
  304): the end flushes such a response with no hold asked and lifts its deadline, and the counting
  writer asks no hold of its writes, which the transport suppresses (a HEAD's 416 error text), and
  counts none (`TestAResponseWithNoBodyIsNeverCut` at the guard;
  `TestAHeadIsAnsweredWholeWhenTheLibraryIsHeldAfterItsHeaders` through a real client, a HEAD's 200
  and its 416 for a range past the file, the library held after `WriteHeader`).
- **A panic the recoverer takes is no completed download.** The recoverer logs a panic that is not
  an abort and returns, and `recordRequest` then wrote `download_complete` and a throughput sample
  for a 200 or 206 of 2 MiB or more. The recoverer marks the request log's writer unflushed wherever
  that writer is its own, outside its `wroteHeader` branch, so a recovered panic's line and sample go
  with direct media off as well (`TestARecoveredPanicIsNoCompletedDownload`: a transport that panics
  past 2 MiB; one 200 record, the panic logged with its value, no line, the sample count unchanged).
- **bridge doctor ties the metrics socket to its data dir's serve by an instance, never a pid.**
  `server.pid` outlives a kill and a crash, so a process that inherits the pid it records and
  listens at the path was read as serve, and a peer in another pid namespace reads as pid 0. At each
  start serve draws an instance (16 random bytes, hex) and records it in its data dir,
  `direct-media-instance`, 0600, replaced whole (`atomicwrite.WriteBytesInExisting`) before the
  socket binds; the metrics document carries it (`instance`); the doctor asks the socket for its
  document, reads the record, and compares them. The same is verified. Another, or none in the
  document, is a listener that is not this data dir's bridge, a warn. No record leaves it
  unverified, and so does a socket that answers this user no document, as it answers every user but
  root. A dial that fails keeps its fail. A pid of 0 needs nothing of its own, since no pid is read.
  Where this user may not reach the socket's path (a directory it may not search, a stale socket
  nothing listens on), the line says whether the socket serves is not verified, never that it
  answers. `PeerPID` goes, and `PeerUID` is as it was before it
  (`TestBridgeDoctorTiesTheMetricsSocketToTheServeOfItsDataDir`, seven cases;
  `TestADirectMediaStartHoldsItsLibraryAndServesItsMetrics` reads a real start's record and
  document).
- **The tests.** `TestAnHTTP2TailWaitingForFlowControlIsCutAtTheBodysEnd` keeps waiting for the
  server's reset, its `:status` 206 decoded, and loses the hold it placed, which its expired
  confirmation made no part of its cut;
  `TestAnHTTP2TailItsClientResetsIsCutWhereTheLibraryIsHeld` holds the library on a fresh
  confirmation as the headers come and resets the stream from the client, so the hold alone makes
  the failed flush a cut. The real client's HTTP/2 stream window is 64 KiB
  (`http.HTTP2Config.MaxReceiveBufferPerStream`): before it the client read ahead of the test into
  a stream buffer of 4 MiB, and a sleep between its first 64 KiB and the hold let it read 32 to 128
  KiB past the hold at 100 ms, 288 KiB to the whole file at 500 ms, and 0.7 to 1.3 MiB at 2 s (three
  runs each, the case red from 500 ms on); with the window it read 98,304 bytes past the hold at
  every sleep, the window and the one 32 KiB write under way. The console's ordinary disconnect
  (`TestAConsoleFlushThatFailsAsAClientGoneIsNoCut`), its matrix's total counts beside each class's
  (`TestEachRowOfTheTableIsServedAndCountedOnTheConsolesRoutes`), and a held snapshot published
  while a flush waits, held to no cut once that flush answers nil
  (`TestAFlushHeldAcrossAConfirmingPollEndsTheBodyWhole`), are cases too.

Red first: the new cases, predicted in writing, ran against 04204311's code and went red as
predicted, then green. `TestAFlushThatPanicsLetsTheRenewerGo` (the renewer left running);
`TestAResponseWithNoBodyIsNeverCut`'s three cases (each cut, the HEAD's 416 at its write);
`TestAHeadIsAnsweredWholeWhenTheLibraryIsHeldAfterItsHeaders`'s two (no answer, each response
aborted); `TestARecoveredPanicIsNoCompletedDownload` (the line written, a throughput sample
observed); six of `TestBridgeDoctorTiesTheMetricsSocketToTheServeOfItsDataDir`'s seven cases (the
pid's tie, which data dirs recording no pid left unverified, and an unreachable path said as a
socket that answers), its seventh, an instance left with nothing listening, green as predicted;
and `TestARealClientSeesTheCutAsAnIncompleteResponse`'s HTTP/2 case with a sleep of 500 ms before
the hold, green with the window. A sleep of 100 ms left that case green at the base, 128 KiB at
most past the hold, so the sleep was raised to the 500 ms the reading above shows red. Green at the
base, as predicted: the held snapshot during a nil flush, both HTTP/2 tail cases, the console's
disconnect and its matrix's totals.

Fifteen controls, predicted in writing, each a mutation of the committed code alone through
`go test -overlay`, but quic-go's (the alternate go.mod above), its anchor asserted to occur once,
the tree clean after each; every one went red as predicted, by name, and the predicted greens
stayed green:

| Control | Red |
|---|---|
| the renewer's stop and join back after the flush, in sequence | `TestAFlushThatPanicsLetsTheRenewerGo` |
| the doctor compares nothing | `TestBridgeDoctorTiesTheMetricsSocketToTheServeOfItsDataDir`, its other bridge's and no-instance cases |
| the recoverer's mark removed | `TestARecoveredPanicIsNoCompletedDownload` |
| the end's body test back to the status (two runs) | `TestAResponseWithNoBodyIsNeverCut`, its three cases; `TestAHeadIsAnsweredWholeWhenTheLibraryIsHeldAfterItsHeaders`, both |
| the writes' body test removed (two runs) | the HEAD's 416, in both of those tests |
| the hold removed from the HTTP/2 reset case | `TestAnHTTP2TailItsClientResetsIsCutWhereTheLibraryIsHeld` |
| the flush's second ask of the rule removed | `TestAnHTTP2TailItsClientResetsIsCutWhereTheLibraryIsHeld` and the 1,453 bytes of `TestAnHTTP3ResponseKeepsNoMoreThanItsStreamsPendingFramePastItsFlush` (`TestAnHTTP2TailWaitingForFlowControlIsCutAtTheBodysEnd` green) |
| the HTTP/2 window removed, a sleep of 500 ms before the hold | `TestARealClientSeesTheCutAsAnIncompleteResponse`, its HTTP/2 case |
| quic-go's pending frame one byte wider | the 1,453 bytes of `TestAnHTTP3ResponseKeepsNoMoreThanItsStreamsPendingFramePastItsFlush`, its record uncut |
| the rule asked again after a nil flush | `TestAFlushHeldAcrossAConfirmingPollEndsTheBodyWhole` |
| every failed flush a cut, on the console | `TestAConsoleFlushThatFailsAsAClientGoneIsNoCut` |
| the instance kept out of the document | `TestADirectMediaStartHoldsItsLibraryAndServesItsMetrics` |
| an unreachable path said as a socket that answers | `TestBridgeDoctorTiesTheMetricsSocketToTheServeOfItsDataDir`, that case |

The production change since 04204311 is +53 lines net (+117, -64), within its budget, the removal of
`PeerPID` among it; the test-only fakes are as they were.

### Since 0db29489

- **A response no write gave a byte is never cut.** `http.ServeContent` answers a failed
  `If-Unmodified-Since` with a 412 and writes nothing more (`checkPreconditions`), and
  `countingWriter.bodied` counts a GET's 412 as a body, so with the library held once that header
  was written the end asked the rule and cut a response that had none. The end's condition is
  `!bodied() || written == 0`, `written` the bytes the transport took; the method and status checks
  stay for the write path, so a HEAD's 416, its error text suppressed, is still neither cut nor
  counted. `TestAResponseWithNoBodyIsNeverCut` holds a GET's 412 with nothing written and a GET's
  204 beside its HEAD 416; `TestAFailedPreconditionIsAnsweredWholeWhenTheLibraryIsHeldAfterItsHeaders`
  sends a real conditional GET to `/v1/download`, its `If-Unmodified-Since` an hour before the
  file's time, the library held as the 412 is written: the client gets the 412 and, once the
  response's record, held where it is logged, is let go, a body that ends with no byte; one access
  record, not cut; no cut said. It shares its helper with the HEAD case. The two hold timings
  stay apart, both green: a hold placed after a write that succeeded and before `flushed` asks the
  rule cuts the body (`TestAHoldPlacedBeforeTheBodysEndCutsItWithoutAFlush`); one placed after that
  question while the flush waits lets a flush that succeeds end the body whole
  (`TestAFlushHeldAcrossAConfirmingPollEndsTheBodyWhole`).
- **The metrics socket binds only once its instance is recorded, under both locks.** Serve recorded
  its instance before the metrics socket's start, so a write that failed left a socket serving an
  instance the data dir did not hold, and a second starter wrote over the running serve's record
  before it met the socket path's lock. `MetricsConfig.Record` now runs in `Listen` once the lock
  beside the socket's path is held and before the path is judged, ahead of the stale socket's
  removal and the bind; a record that fails makes no socket, said once by its errno (`EEXIST`, which
  `os.Rename` answers where a directory stands at the record's path), and serve goes on, the
  eligible class refused. Serve hands the start the record only where it holds the data dir's lock
  (`startDirectMedia`'s `lockHeld`, runServe's `lockErr == nil`): one that does not records nothing,
  makes no socket and says so, and a metrics socket setting that cannot run records nothing either.
  `TestAStartRecordsItsInstanceHoldingThePathsLockBeforeItJudgesThePath`: the record comes with the
  lock held and a stale socket still at the path; a record that fails leaves that socket, makes none
  and says its errno, naming no path; a start beside a held lock records nothing.
  `TestTheMetricsSocketIsMadeOnlyOnceItsInstanceIsRecordedUnderBothLocks` runs serve's start itself,
  since a second whole serve stops at the data dir's lock before this code: a directory where the
  data dir records its instance (no socket, the start saying why); a second starter of the socket's
  path sharing the data dir (the running start's instance and socket as they were); a second starter
  sharing the data dir beside a socket path of its own, its take of the data dir's lock answered
  held (the running instance kept, no socket at its path, the start saying why).
- **What bridge doctor reports where the instance was recorded and the bind then refused.** The
  start finds the socket's path taken once the record is written, and makes no socket. A regular file
  there answers no dial, so the doctor reads a socket that does not serve, a fail: "the metrics
  socket does not serve, so no policy is current". Another bridge's listener there answers a
  document of its own instance, which the record does not hold, a warn: "the metrics socket answers,
  but its listener is not this data dir's bridge"
  (`TestTheDoctorSaysWhatARecordedInstanceBesideASocketNotMadeIs`; green at 0db29489 as now, both
  recording before the bind).
- **The doctor's read is bounded.** It took the document under any status, read the head unbounded,
  decoded the body's first JSON value and then drained the rest as it closed the body, up to the
  dial's 2 s deadline, and read the record with `os.ReadFile`, which follows a link and waits on a
  named pipe for a writer. It reads the head within 8 KiB (`metricsReadCap`), requires a 200, reads
  the decoded body to one byte past the same cap at most and requires it whole within it, its
  reads on the wire bounded since 471f0d17 (that section), closes the connection undrained on every
  answer, and opens the record read-only, non-blocking and without
  following a link, a regular file alone (`fsutil.OpenLockFileNoFollow`), read within the cap.
  Anything else leaves the socket unverified, a warn, whose hint says what each run verifies: as
  root, the metrics socket; as the bridge's own user, the state's trust, which the root run's
  untrusted state says too. `TestBridgeDoctorReadsTheMetricsSocketAndItsRecordWithinTheirBounds`:
  a 500 carrying the matching instance, an endless body after the matching document, a head past the
  cap, a body past it, and white space taking the matching document one byte past it, each
  unverified; the same document taken to the cap itself, this bridge's; a named pipe, a link to a
  file holding the instance and a record past the cap where the data dir records its instance, each
  unverified. Each case runs the doctor on a goroutine the test drains, under
  `fsutiltest.AwaitPastFIFOs`, which plays the pipe's writer and joins the doctor where it waits.
- **The tests.** The HTTP/3 case's 1,453-byte subtest read the server's third connection's trace,
  so run alone it waited 20 s for a connection that never came and failed; each subtest takes the
  index of its own client's connection before its first request, and the bodies the case derives
  are held to HTTP/3's framing, a DATA frame's 3 bytes beside the HEADERS. The recovered panic's
  case runs with direct media off too. A first version of the helper the HEAD and the
  failed-precondition cases share read the body while the response's record was held, its read's
  error unchecked: the 412, sent chunked once the end flushes it, ended only by the request's 20 s
  bound, and the gate's fifty runs of it took 1,215 s, every one passing. The helper lets the record
  go before it reads the body, which must end with no byte, and the case takes 0.05 s.

Red first: the new cases, predicted in writing, ran against 0db29489's production code through
overlays that name what they call (`MetricsConfig.Record` and `startDirectMedia`'s `lockHeld`, both
unused there, and `metricsReadCap`), and went red as predicted: the guard's GET 412 (cut); the real
conditional GET (unanswered, its abort held where its record is logged, past the case's bound);
`TestAStartRecordsItsInstanceHoldingThePathsLockBeforeItJudgesThePath`'s record that succeeds (no
record made) and record that fails (the socket made); the three cases of
`TestTheMetricsSocketIsMadeOnlyOnceItsInstanceIsRecordedUnderBothLocks` (a socket made past the failed
record, and the running start's instance written over by both second starters); eight of
`TestBridgeDoctorReadsTheMetricsSocketAndItsRecordWithinTheirBounds`'s nine (each read as this
bridge's, the endless body once its 2 s drain ended, and the named pipe still waited on at the
watchdog's 5 s); and the root run's hint. Green at the base, as predicted: the GET's 204, the held
lock's case, both cases of the doctor's report beside a socket not made, and the document taken to
the cap. The HTTP/3 case's second subtest run alone failed with 0db29489's test file, 20 s waiting
for connection 2, and passed with this one.

Fourteen controls, predicted in writing, each a mutation of the committed code alone through
`go test -overlay`, its anchor asserted to occur once, the tree clean after each; every one went
red as predicted, by name, and the predicted greens stayed green:

| Control | Red |
|---|---|
| the end's test back to `bodied()` alone (two packages) | the GET's 412 of `TestAResponseWithNoBodyIsNeverCut`; `TestAFailedPreconditionIsAnsweredWholeWhenTheLibraryIsHeldAfterItsHeaders` |
| the record's failure ignored (two packages) | `TestAStartRecordsItsInstanceHoldingThePathsLockBeforeItJudgesThePath`, its record that fails; `TestTheMetricsSocketIsMadeOnlyOnceItsInstanceIsRecordedUnderBothLocks`, its instance that cannot be recorded |
| the status check removed | `TestBridgeDoctorReadsTheMetricsSocketAndItsRecordWithinTheirBounds`, its 500 |
| `os.ReadFile` back for the record | its named pipe (at the watchdog's 5 s), its link and its record past the cap |
| the data dir's lock not asked | `TestTheMetricsSocketIsMadeOnlyOnceItsInstanceIsRecordedUnderBothLocks`, its second starter of the data dir |
| the record before the path's lock (two packages) | `TestAStartRecordsItsInstanceHoldingThePathsLockBeforeItJudgesThePath`, its record that succeeds and its held lock; `TestTheMetricsSocketIsMadeOnlyOnceItsInstanceIsRecordedUnderBothLocks`, its second starter of the socket's path |
| the record after the path is judged | `TestAStartRecordsItsInstanceHoldingThePathsLockBeforeItJudgesThePath`, both its records |
| the head's cap lifted | `TestBridgeDoctorReadsTheMetricsSocketAndItsRecordWithinTheirBounds`, its head past the cap |
| the body's cap not checked | its endless body, its document a byte past the cap and its record past the cap (its body past the cap stays unverified: cut at the cap, its JSON does not parse) |
| an open that follows a link and waits | its named pipe and its link (its record past the cap stays unverified by the cap) |
| the recoverer's mark removed | `TestARecoveredPanicIsNoCompletedDownload`, direct media on and off |

The production change since 0db29489 is +51 lines net (+95, -44), within its budget; the test-only
fakes are as they were.

### Since 471f0d17

- **The doctor's read of the metrics socket is bounded on the wire.** It read the head through a
  reader over a limit of `metricsReadCap` and then lifted the limit, so the body's reads took bytes
  from the socket past the cap and one byte in the reader's 4 KiB refills, and a chunked body's
  framing, which Go's chunked reader takes from the connection without counting it toward the
  decoded body, let it read on until the dial's 2 s deadline; the decoded body alone was held to the
  cap and one byte. It reads one response against four limits now, every byte its connection's reads
  return counted: the head (the status line, the headers and their blank line) within
  `metricsReadCap` bytes; the body on the wire, its size lines, extensions and CRLFs counted with its
  data, within `metricsReadCap` + 1 bytes more, those the reader took with the head among them
  (`metricsReadCap + 1 - br.Buffered()`, above 0 since the reader's buffer of 4 KiB is smaller than
  the head's cap); the decoded body within `metricsReadCap` bytes, its end inside them; and past any
  of them the listener is unverified, the connection closed undrained. So the connection returns at
  most 2 × `metricsReadCap` + 1 bytes, whatever the listener sends, and a valid document whose framing
  alone takes its body past the budget is unverified. The dial is a parameter of
  `metricsSocketFound`, `net.DialTimeout` from its one caller.
- **The bridge's own document, measured.** The metrics socket's real HTTP/1.1 answer, as the doctor
  read it: in an ordinary state (a migrated library, its policy current, its library hold active,
  nothing counted), a head of 134 bytes and a body of 839 bytes sent with its length; for a document
  built wider than any held state serve answers (sixteen reasons of 64 bytes, every version, generation and epoch at 2^53 - 1, every
  setting named as unable to run, two owners, the publication facts at their 10,000 and a rollback
  fact at the widest an int64 is, the longest reasons and elements, the times to the nanosecond), a
  head of 141 bytes and a body of 2,255 bytes sent chunked in one chunk, 2,267 bytes on the wire. Serve
  never answers that document whole: with the metrics socket's setting unable to run it makes no
  socket, and with the state directory's it reports the hold unknown; each such entry only adds
  bytes, so the document bounds every held state serve can answer. The counters are the members those states leave short: the eleven at 2^64 - 1 would add 209 bytes.
  Either answer fits the budget with room
  (`TestTheBridgesOwnMetricsDocumentIsReadWholeWithinTheBudget`, which requires too that the
  connection's reads return that one response and nothing past it).
- **The tests.** `TestBridgeDoctorReadsTheMetricsSocketWithinItsWireBudget` runs `metricsSocketFound`
  over a scripted connection, each read returning at most one segment of its script, through a dial
  that counts what each read returns, and requires exact counts: a fixed-length body past the cap,
  the head alone in the first read, read to the head and exactly 8,193 bytes; one-byte chunks, and
  chunks with 4,000-byte extensions, both far past the budget, the same; a body whose first 1,000
  bytes come in the head's own read, the same, that first read's count asserted; a head past its cap,
  exactly 8,192; and two chunked responses carrying the same matching document padded to 8,000
  bytes, their size line's extension placing the trailer section's final LF at body wire byte 8,193,
  this bridge's and read whole, and at 8,194, unverified and read to 8,193, every chunk line within
  Go's limits. `TestBridgeDoctorReadsTheMetricsSocketAndItsRecordWithinTheirBounds`, its document
  taken to the cap among its cases, stays green; the targeted runs were made as a user other than
  root, each case shown by name.

Red first: the new cases, predicted in writing, ran against 471f0d17's production code through an
overlay of its doctor file that takes the dial as a parameter and dials through it, its reading
otherwise as it was, and went red as predicted: the fixed-length body read 12,362 bytes against
8,267, the one-byte chunks 53,315 against 8,272, the long extensions 20,203 against 8,272, and the
body begun in the head's read 9,266 against 8,267; the document one framing byte longer was taken
for this bridge's, 8,273 bytes read. Green there, as predicted: the document ending on the budget's
last byte, the head past its cap, both of the bridge's own documents and the document taken to the
cap.

Three controls, predicted in writing, each a mutation of the code alone through `go test -overlay`,
its anchor asserted to occur once, the tree as it was after each; every one went red as predicted,
by name, and the predicted greens stayed green:

| Control | Red |
|---|---|
| the limit lifted past the head, as at 471f0d17 | `TestBridgeDoctorReadsTheMetricsSocketWithinItsWireBudget`: its fixed-length body, both chunked bodies past the budget, its body begun in the head's read and its document one framing byte longer |
| what the reader took with the head left out of the budget | its body begun in the head's read, alone |
| the counter counting nothing, every read forwarded as it came | its seven cases, and both of `TestTheBridgesOwnMetricsDocumentIsReadWholeWithinTheBudget`'s |

The production change since 471f0d17 is +6 and -6 lines of code, net 0, comments aside.

### Since 5d6c3385

Two CI failures at 5d6c3385, each in a test's own fixture, neither in the code under test.

- **The doctor's line on Windows.** `TestTheDirectMediaLineStatesTheState` built its settings from
  `/run/dm/…` paths, which are not absolute on Windows, so the configuration's shape check named
  `directMedia.metricsSocket` among the settings that cannot run, and the subtest whose premise is
  a socket its settings can run read `cannot run: directMedia.metricsSocket`. 740b6e6e roots the
  fixture's paths at the working directory's volume, short enough for `sun_path`, expects the same
  line on every target, and runs the leak check on the fixture's own state directory.
- **The counters read a write early.** The table test (`counted 0 bytes as not_migrated and 0 in
  all, for a body of 8192`) and the counters test's eight concurrent transfers (`eight transfers
  counted 57344, want 65536`) read the counters as soon as `fx.do`'s `io.ReadAll` had ended.
  `countingWriter.Write` adds a write's `n` once the transport's `Write` has returned, and an
  8,192-byte write passes net/http's 2 KiB and 4 KiB buffers straight to the socket, so the client
  can hold the whole body before the write that carried it has returned and been counted.
- **The fix, in the fixture alone.** `fx.do` sends a request id and, its body read and closed,
  waits, bounded by `guardWait`, for that request's own handler to end; `endsEachRequest`, around
  the fixture's handler, closes that request's channel in a defer once `ServeHTTP` has returned or
  panicked, as a cut does. Repeated and concurrent requests each wait for their own. Its docblock
  states the contract the tests read by: each write of a counted body (a GET's 200 or 206) adds
  what the transport accepted as that write returns, an error's `n` included, so a reader
  meanwhile sees a partial sum and a client can hold the whole body before the last write is
  counted; a request's final count, a refusal's included, stands once its handler has returned; a
  metrics document loads each counter apart, so its sum is no one instant's while a transfer runs.
- **The readers, checked against it.** In `internal/api` the four `fx.do`-then-counters reads (the
  table, the counters test's cases and its concurrent case, the root-change case) are ordered by
  that wait; the hang-up case by its own handler's end; the flush-failure case by an in-process
  `ServeHTTP` that has returned; the HTTP/3 tail by its access record, which the request log
  writes once the handler has returned. The guard's own tests read after a synchronous write or
  the writing goroutine's end, the console's after an in-process `ServeHTTP` or `ServeAsync`'s
  end. The metrics document is independent atomic loads, and the doctor decodes its `instance`
  alone. One reader assumes more than the contract: serve's metrics-socket test reads three
  refusals as each client has its answer; `Guard.Admit` counts a refusal before the route writes a
  byte, so the read holds, and the test stays as it is.

Red first, forced: at 740b6e6e, a temporary writer, laid under the whole handler chain for these
runs alone and never committed, held the write that completes each counted GET body where it sits
below the counting writer, after the transport took it and before it returned to be counted: it
registered the hold before the transport's `Write`, flushed the body to the client, and let it go
at the test's next read of the counters, which then waited for the handler's end, or after 300 ms. As predicted in writing, the
table test's 44 served GET subtests failed (`counted 0 bytes as <class> and 0 in all`), with the
counters test's five bodies, its concurrent case (`eight transfers counted 0, want 65536`) and the
root-change case, and nothing else: 5 runs of 5 quiet and 20 of 20 beside 16 busy loops on 16
CPUs, every hold let go by the test's own read. A first such writer, which registered its hold
after the transport's `Write`, let three late counts into the next subtest under load, since that
`Write` puts an 8,192-byte body on the wire itself; the writer above registers first. With the fix
and the same writer, beside the same load, 4 lanes of 50 at `GOMAXPROCS` 4: 200 of 200 of each
test and each subtest, 2,900 holds a lane and no read of the counters meeting one (the first writer
gave the same). Unforced, under that load: 740b6e6e failed the table test 71 times in 200 and the
counters test 32 (its concurrent case 28), each failure a late 8,192-byte count; the fix, none.

Controls, predicted in writing, each with that temporary writer in place, the committed tree
unchanged: the wait removed from `fx.do`, the same reds as at 740b6e6e, 3 runs of 3; every
request registered under one id instead of its own, the sequential cases pass and the counters
test fails 3 of 3 by its concurrent callers' bounded waits (`the handler did not end within 20s`,
reported on the fixture's test), the eight-transfer count itself passing; and eight concurrent
`fx.do` calls with one identified request held inside its write until the test lets it go: the
seven others return with their counts final, the held caller has read its whole body inside
`fx.do` and stays there while held, then returns and its count lands (20 of 20 quiet, 80 of 80
under the load), red 5 of 5 with the wait removed (the held caller returns while held) and 3 of 3
with one id.

The change since 5d6c3385 is test code alone, no production line; main is merged after this entry.
