## 2026-12-04 — B1135: the LAN test box keys a dial's source by both ends of its connection

Branch `fix/b1135-lantest-source-key`, from main bf8082f1. Commit 63565a15 changes
`internal/player/lan/lantest/lantest.go` and the two copies of its source bookkeeping, serve's
console-LAN box (`cmd/bridge/console_lan_serve_test.go`) and the console's
(`internal/admin/console_lan_socket_test.go`), and adds `internal/player/lan/lantest/ledger_test.go`:
test code alone, 170 lines added. The commit after it holds this record, the openhome rules line
on the tests and its long form. No production file changes.

### The defect

`TestIdleSocketsNeverMakeACleanStopForced` (`internal/player/openhome/listener_test.go`) failed CI
now and then, its rerun passing. On a Linux host, `go test -race -count=300 -run
'^TestIdleSocketsNeverMakeACleanStopForced$' ./internal/player/openhome` with the release tags
failed 165 runs of 300 at bf8082f1 (181 s): 161 at `listener_test.go:811`
(`idle connection: 0, read tcp4 127.0.0.1:46884->127.0.0.1:47699: read: connection reset by peer`)
and 4 at `:807` (`dial tcp4 127.0.0.1:51385: connect: connection reset by peer`), the same reset
reaching the second dial before its connect returned.

### The cause

The box recorded each dial's source under the dialling socket's local port alone
(`b.sources[c.LocalAddr().(*net.TCPAddr).Port] = from` in `Dial`), and a listener's `Accept` looked
it up by the accepted connection's remote port (`sourceOf`), which answered at once from any entry
with that port and removed none. Each subtest dials eth0 from 192.168.1.50 and keeps that
connection, then dials eth0b from 10.0.0.9. Linux may give the second connection the first's client
port, the two reaching different listener ports, so their four-tuples differ. Where eth0b's accept
ran before the second `Dial` recorded its source, it found the first dial's entry and took
192.168.1.50, which the surface refused as `source_outside_prefix`, resetting the connection.

Shown on one failing run before any change, with a log line in `Dial` and one in `Accept` handed to
`go test -overlay` (the tree untouched): subtest 49 dialled 127.0.0.1:46884 to eth0's
127.0.0.1:35152 and recorded port 46884 = 192.168.1.50, which eth0's accept took; eth0b's accept on
127.0.0.1:35158, of client 127.0.0.1:46884, then took 192.168.1.50; only after it did the second
dial record port 46884 = 10.0.0.9. The surface logged
`why=source_outside_prefix address=10.0.0.2 from=192.168.1.50`, and the GET at `:811` failed with
`write tcp4 127.0.0.1:46884->127.0.0.1:35158: write: connection reset by peer`.

### The change

- `lantest.Ledger` keeps each source under both ends of its connection, the client's and the
  server's, each a `netip.AddrPort` unmapped (a socket may report its IPv4 peer in the IPv6 form),
  through one key helper, `keyOf`: `Record` keys the dialled connection by its local and remote
  ends, `Take` the accepted one by its remote and local ends, and `Drop` uses its server end.
  `Take` deletes the record it reads, waits up to its caller's bound for a dial that has not
  recorded yet, and answers whether one came. `Drop` forgets the records of a listener that
  closes, each box's listener calling it from its `Close`. `Pending` counts what no accept took.
- Keyed by both ends rather than scoped to each listener, so the keying lives in one helper. A
  record that lands after its listener's close stays: only a connection with the same four-tuple, a
  reused listener port and client port together, could read it.
- lantest's box (`sourceWait`, 10 s, `t.Errorf` in the words it had where no dial came), serve's
  console-LAN box (`serveBox`, 10 s, the zero address) and the console's (`lanBox`, `socketWait`,
  10 s, the zero address) use it, each keeping its own wait and answer. The console box's injected
  accept failure (`failNextAccept`) takes its record, outside `box.mu`, before it closes the
  connection and returns.
- `lantest` is still imported by test files alone; its package comment names its new users.

### The tests

`TestALedgerGivesEachAcceptItsOwnConnectionsSource`, on connections built from fixed addresses
(lantest's own `conn`, so no socket opens and every OS runs it alike), one subtest a case:
`one_client_port_to_two_listeners`, each accept its own source; `a_taken_source_is_gone`, an
immediate take that does not wait finding nothing after a take; `an_IPv4_end_its_peer_reports_mapped`,
the accepted side seeing the client as `::ffff:127.0.0.1` where the dialler reports 127.0.0.1;
`a_closed_listener's_sources_go_with_it`; and `an_accept_before_its_dial's_record_waits_for_it`, the
record made on the take's first miss through the ledger's `missed` hook, with no sleep.
`TestAFailedAcceptLeavesNoSource` (internal/admin): the stand-in's failed accept leaves no record.
It calls the stand-in's `Accept` itself: `http.Server.Serve` closes its listener when an accept
fails, and that close's `Drop` would hide a missing take.

### Controls

Each a `go test -overlay` of one file built from 63565a15's blob, every replacement matched once,
predicted in writing first, the tree clean after.

- `keyOf` keying by the client port alone: `one_client_port_to_two_listeners` red, the other
  subtests green. Its first form left a variable unused and did not build, so it showed nothing; it
  ran again as the same one-line site with that variable still read.
- Both of the base's behaviours back in lantest (keying by the client port alone, a take that keeps
  its entry): the stress command at `-count=100` failed 9 runs, at `:811` and `:807`. It ran beside
  the multi-package race run below, which may explain fewer failures than the base's.
- A take that keeps its entry: `a_taken_source_is_gone` red alone, and
  `TestAFailedAcceptLeavesNoSource` red (`left 1 sources`).
- `keyOf` without `Unmap`: `an_IPv4_end_its_peer_reports_mapped` red alone.
- The console box's failed accept taking nothing: `TestAFailedAcceptLeavesNoSource` red.
- A take that answers at the record's wake without looking again:
  `an_accept_before_its_dial's_record_waits_for_it` red alone.
- A `Drop` that forgets nothing: `a_closed_listener's_sources_go_with_it` red alone.

### Runs

At 63565a15 on a Linux host, go1.27.3, the release tags:

- the stress command at `-count=300`: 300 of 300 passed (342 s, beside the multi-package race run).
- each copy's tests that build its box, `-race`, 20 runs each in lanes of `-count` 7, 7 and 6
  (internal/admin) and 10 and 10 (cmd/bridge), each anchored by name (`^(…)$`): every test passed
  all 20 runs, 580 passes in internal/admin and 300 in cmd/bridge, none failed or skipped (lanes of
  425 to 487 s and 302 to 319 s, beside the race run below). internal/admin's 29, by
  `newLANBox`: `TestAFailedAcceptLeavesNoSource`, `TestAHoldTheKernelRefusesLeavesTheLANSocketClosed`,
  `TestAKeptAliveConnectionIsClosedBeforeTheNewSocketBinds`,
  `TestALANSocketThatFailsLeavesLoopbackServingAndClosesItsConnections`,
  `TestALoopbackBindThatFailsRetiresTheLANSocket`, `TestAPairingQRMintedThroughTheLANSocketIsLoopbacks`,
  `TestAPlanBetweenItsOpeningAndItsFirstAttemptSaysTheBridgeIsStarting`,
  `TestAReadingOfAWithNoNetworkBindsNothing`, `TestAReadingThatFailsAfterTheBindClosesTheLANSocket`,
  `TestAReadingThatFailsBindsNothing`, `TestARetryAfterAFailuresRetirementKeepsItsOwnReason`,
  `TestAShutdownJoinsAFailuresRetirementUnderWay`,
  `TestAShutdownStopsBothSocketsInOneWindowAndBindsNothingAfter`,
  `TestAWindowsTableThatFailsOrMissesARowClosesTheSocketUntilAWholeReading`,
  `TestAnAddressHeldTwiceOnOneInterfaceIsSaidSo`,
  `TestAnAdmissionParkedBetweenItsCheckAndItsCountIsSeenByTheRetirement`,
  `TestAnEventStreamEndsAtItsSocketsRetirement`, `TestEachPolicyFieldRetiresTheSocketWhenItChanges`,
  `TestEachSnapshotReadEndsWithItsRequestsContext`, `TestEveryLANResponseRefusesToBeFramed`,
  `TestNoRequestIsAdmittedOnceARetirementBegins`, `TestNoSocketBindsWhileAFailuresRetirementIsUnderWay`,
  `TestTheLANSocketIsRetiredWhenItsAddressIsRenumbered`,
  `TestTheLANSocketIsRetiredWhenItsAddressMovesToAnotherInterface`,
  `TestTheLANSocketIsRetiredWhenItsMaskNarrows`,
  `TestTheLoopbackGuardsKeepTheirAddressWhileTheLANSocketServes`,
  `TestThePlansLoopTakesNoTickBeforeItsFirstAttempt`, `TestTheRebindTakesAFreshReadingAfterTheWait` and
  `TestTheStateSaysNotListeningFromTheRetirementsFirstSection`; cmd/bridge's 15, by `newServeBox`:
  `TestAHandedConsoleListenerThatIsRefusedRetiresTheLANSocket`,
  `TestALANAddressThatDoesNotBindLeavesTheConsoleOnLoopbackAndSaysSo`,
  `TestALANSocketThatDoesNotBindIsNoFailedStart`, `TestAVariableOverAnEmptyKeyIsBothAndCostsTheRollback`,
  `TestAnEmptyKeyIsReportedAsCostingTheRollback`, `TestBridgeDoctorReadsTheRunningBridgesConsole`,
  `TestRemovingTheKeyLeavesTheVariablesListenerAndTheDoctorSaysSo`,
  `TestServeHoldsItsLANSocketThroughConsolelan`, `TestServeOpensTheConsoleOnItsLANAddress`,
  `TestStatusAndTheRunningInstanceGuardsFindTheBridgeAfterALANFallback`,
  `TestTheConsoleNamesTheBootFilesAddressBesideTheEffectiveOne`,
  `TestTheConsolesFirstReadingFollowsTheResponderStart`,
  `TestTheDoctorReadsTheServingProcesssSourceNotItsOwnEnvironment`,
  `TestTheLibraryCommandsReachTheLiveAPIBesideALANSocket` and
  `TestUnsettingTheVariableMakesTheFilesAddressTheOneServed`.
- `go test -race -count=1 -timeout 45m ./internal/player/lan/... ./internal/player/openhome
  ./internal/admin ./cmd/bridge` (`-p 4`, GOMAXPROCS 8): every package ok, internal/player/lan
  1.0 s, lantest 1.0 s, openhome 38.0 s, internal/admin 1,584.6 s, cmd/bridge 2,039.7 s.
- `go vet` of lantest, internal/admin and cmd/bridge for linux, darwin and windows; `make fmt` (no
  change), `make vet` and `make docs-check`; cmd/bridge's `TestEveryCitedTestNameExists`,
  `TestNoDocblockNamesAnotherDeclaration`, `TestNoBlankKeepers` and
  `TestEveryBackgroundGoroutineDrainsOnCleanup`: clean.
