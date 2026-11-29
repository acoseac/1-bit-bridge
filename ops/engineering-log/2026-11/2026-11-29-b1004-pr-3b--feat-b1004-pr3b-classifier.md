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

The production change since 44756870 is +117 lines net over nine files (+159, -42), within the
+120 the brief set; the test-only fakes (`internal/directmedia/directmediafake`) are +112 beside it.
