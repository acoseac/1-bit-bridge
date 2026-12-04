## 2026-12-04 — B1135: the LAN test box keys a dial's source by both ends of its connection

Branch `fix/b1135-lantest-source-key`, from main bf8082f1. Commit 63565a15 changes
`internal/player/lan/lantest/lantest.go` and the two copies of its source bookkeeping, serve's
console-LAN box (`cmd/bridge/console_lan_serve_test.go`) and the console's
(`internal/admin/console_lan_socket_test.go`), and adds `internal/player/lan/lantest/ledger_test.go`:
test code alone, 170 lines added. The commit after it holds this record, the openhome rules line
on the tests and its long form. No production file changes.

### The defect

`TestIdleSocketsNeverMakeACleanStopForced` (`internal/player/openhome/listener_test.go`) failed CI
now and then, its rerun passing. On a Linux host,
`go test -tags ts_omit_webclient,ts_omit_debugeventbus -race -count=300 -timeout 45m -run
'^TestIdleSocketsNeverMakeACleanStopForced$' ./internal/player/openhome` failed 165 runs of 300 at
bf8082f1 (181 s): 161 at `listener_test.go:811`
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
`go test` in a copy of `lantest.go` (the tree untouched: `go test -tags ts_omit_webclient,ts_omit_debugeventbus -race
-count=300 -failfast -timeout 45m -overlay <that copy> -run '^TestIdleSocketsNeverMakeACleanStopForced$'
./internal/player/openhome`): subtest 49 dialled 127.0.0.1:46884 to eth0's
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

The ledger's case (`internal/player/lan/lantest/ledger_test.go` at 63565a15; round 2 removed it
with the ledger), on connections built from fixed addresses
(lantest's own `conn`, so no socket opens and every OS runs it alike), one subtest a case:
`one_client_port_to_two_listeners`, each accept its own source; `a_taken_source_is_gone`, an
immediate take that does not wait finding nothing after a take; `an_IPv4_end_its_peer_reports_mapped`,
the accepted side seeing the client as `::ffff:127.0.0.1` where the dialler reports 127.0.0.1;
`a_closed_listener's_sources_go_with_it`; and `an_accept_before_its_dial's_record_waits_for_it`, the
record made on the take's first miss through the ledger's `missed` hook, with no sleep.
The console box's failed-accept case (internal/admin, added by 63565a15; round 2 removed it): the
stand-in's failed accept leaves no record.
It calls the stand-in's `Accept` itself: `http.Server.Serve` closes its listener when an accept
fails, and that close's `Drop` would hide a missing take.

### Controls

Each a `go test -overlay` of one file built from 63565a15's blob, every replacement matched once,
predicted in writing first, the tree clean after: `go test -overlay <the copy> -tags ts_omit_webclient,ts_omit_debugeventbus
-count=1 -v -run <the case>` on its package, and the stress command below.

- `keyOf` keying by the client port alone: `one_client_port_to_two_listeners` red, the other
  subtests green. Its first form left a variable unused and did not build, so it showed nothing; it
  ran again as the same one-line site with that variable still read.
- Both of the base's behaviours back in lantest (keying by the client port alone, a take that keeps
  its entry): `go test -overlay <the copy> -tags ts_omit_webclient,ts_omit_debugeventbus -race -count=100 -timeout 45m -run
  '^TestIdleSocketsNeverMakeACleanStopForced$' ./internal/player/openhome` failed 9 runs, at `:811`
  and `:807`. It ran beside
  the multi-package race run below, which may explain fewer failures than the base's.
- A take that keeps its entry: `a_taken_source_is_gone` red alone, and the console box's
  failed-accept case red (`left 1 sources`).
- `keyOf` without `Unmap`: `an_IPv4_end_its_peer_reports_mapped` red alone.
- The console box's failed accept taking nothing: its failed-accept case red.
- A take that answers at the record's wake without looking again:
  `an_accept_before_its_dial's_record_waits_for_it` red alone.
- A `Drop` that forgets nothing: `a_closed_listener's_sources_go_with_it` red alone.

### Runs

At 63565a15 on a Linux host, go1.27.3, each command as round 1's runner recorded it (with
`GOTOOLCHAIN=go1.27.3`, `GOPROXY=off` and `TMPDIR` under the worktree's `.tmp`):

- `go test -tags ts_omit_webclient,ts_omit_debugeventbus -race -count=300 -timeout 45m -run
  '^TestIdleSocketsNeverMakeACleanStopForced$' ./internal/player/openhome`: 300 of 300 passed (342 s,
  beside the multi-package race run).
- each copy's tests that build its box, 20 runs each in five lanes:
  `go test -tags ts_omit_webclient,ts_omit_debugeventbus -race -count=7 -timeout 45m -v -run '^(…)$' ./internal/admin/`
  twice and once with `-count=6`, and
  `go test -tags ts_omit_webclient,ts_omit_debugeventbus -race -count=10 -timeout 45m -v -run '^(…)$' ./cmd/bridge/`
  twice, each `-run` the alternation of its package's names below: every test passed
  all 20 runs, 580 passes in internal/admin and 300 in cmd/bridge, none failed or skipped (lanes of
  425 to 487 s and 302 to 319 s, beside the race run below). internal/admin's 29, by
  `newLANBox`: the failed-accept case 63565a15 added (removed in round 2),
  `TestAHoldTheKernelRefusesLeavesTheLANSocketClosed`,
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
- `go test -tags ts_omit_webclient,ts_omit_debugeventbus -race -count=1 -timeout 45m -p 4 ./internal/player/lan/...
  ./internal/player/openhome ./internal/admin ./cmd/bridge` (GOMAXPROCS 8): every package ok, internal/player/lan
  1.0 s, lantest 1.0 s, openhome 38.0 s, internal/admin 1,584.6 s, cmd/bridge 2,039.7 s.
- `go vet` of lantest, internal/admin and cmd/bridge for linux, darwin and windows; `make fmt` (no
  change), `make vet` and `make docs-check`; cmd/bridge's `TestEveryCitedTestNameExists`,
  `TestNoDocblockNamesAnotherDeclaration`, `TestNoBlankKeepers` and
  `TestEveryBackgroundGoroutineDrainsOnCleanup`: clean.

### Round 2

Round 2 replaced the ledger: each dial's source travels in its own connection, kept nowhere else.

#### The findings, read at 428f88cf

- A listener's `Close` deferred `Drop(l.real.Addr())`, which deleted every record of a connection to
  that address, so an `Accept` holding its connection, its `Take` not yet run, lost its own source:
  it waited its 10 s, then failed the test (lantest) or stood for the zero address (the console
  boxes).
- A drop by address reached a replacement listener the kernel gave the same loopback port, and a
  record that landed after its listener's `Close` stayed readable at that port.
- `Take` gave up at its deadline and left no trace, so a record that landed after that stayed for a
  later connection with the same four-tuple.
- That four-tuple comes back only after such a failure: the surface resets a connection it refuses
  (`SetLinger(0)`) only once the box's accept has returned it, its take run, so a reused four-tuple
  follows a take that timed out or one that got another dial's record. The 165 failures in 300 were
  the client-port-only box at bf8082f1's.
- Lows: `keyOf` discarded both type assertions; the console box's failed-accept case ignored its
  listen error and `failNextAccept` its dial error; the mapped-address case mapped one end only;
  this entry quoted none of round 1's repeated runs whole (its sections above now give each run's
  flags as round 1's runner recorded them, every repeated race run among them with
  `-timeout 45m`); and the rules line cited one pin where its long form cited two.

#### The change (b81cf829)

- `lantest.WriteSource` writes the source into a connection a box dialled, right after its connect
  and before the dialler gets it back: the marker `lantest-source`, a length byte and
  `netip.Addr.MarshalBinary`'s form. A write that fails closes the connection and fails the dial, so
  no partial header can reach an accept as the start of a request.
- `lantest.ReadSource` reads exactly that header from an accepted connection, not a byte past it,
  under the box's wait as a read deadline it then clears, and answers the source and whether a
  whole header with the marker came; it gives back nothing it read.
- `Box.Dial`, `lanBox.dial` and serve's client dial (`serveBox.client`) write the header;
  `listener.Accept`, `standIn.Accept` and `serveStandIn.Accept` read it from the raw connection
  before they wrap it, each keeping its answer to a missing header: lantest's `Errorf` in its words,
  the console boxes' zero address. The stand-in's injected failed accept closes its connection
  unread, and `failNextAccept` wakes it with a raw connection to its real address, failing its test
  if that dial fails.
- Gone: `Ledger` with `Record`, `Take`, `Drop`, `Pending`, `keyOf` and `unmapped`; the boxes'
  `sources` fields; the drop in each `Close`. lantest's listener keeps its closed flag, which
  `Box.Open` and `Box.Dial` read; the console stand-ins' `Close` is `real.Close()` again, and
  `serveStandIn` lost its `box` field. The package comment names the two helpers. The pipe mode and
  the two probes that dial a closed socket's real address are as they were.
- Removed with the ledger: its case and the console box's failed-accept case, since nothing is kept
  for a failed accept to leave.
- Test code only: 118 Go lines added (`git diff --numstat --no-renames 428f88cf b81cf829`).

#### The tests

`TestEachAcceptReadsItsOwnDialsSource`, its rows over `net.Pipe` but the last:
`an_IPv4_and_an_IPv6_source_on_two_connections_with_the_same_ends` (two streams wrapped to report
the same client and server ends, 127.0.0.1:46884 and 127.0.0.1:35152, carrying 192.168.1.50 and
fd00::50, the second read first: each read gets its own stream's source, which a store keyed by the
ends could not give); `no_header_is_no_source` (nothing written, a 1 ms wait);
`a_header_with_another_marker_is_no_source` (a header complete and valid but for its marker's first
byte); `the_bytes_after_the_header_are_the_reader's`; and
`two_listeners_of_a_box,_the_second_accepted_first` (the box's own `Listen`, `Dial` and accept: two
listeners each dialled from its own source, the second accepted first, each reporting its own
dial's source).

#### Controls

Each a `go test -overlay` of `lantest.go` built from b81cf829's blob with one replacement asserted
to match once, its prediction written before it ran, `git status` clean before and after.

- S, `WriteSource` writing 192.168.1.50 whatever its source
  (`b, _ := from.MarshalBinary()` made `b, _ := netip.MustParseAddr("192.168.1.50").MarshalBinary()`):
  - `go test -overlay <the copy> -tags ts_omit_webclient,ts_omit_debugeventbus -count=1 -v -run
    TestEachAcceptReadsItsOwnDialsSource ./internal/player/lan/lantest/`. Predicted red: the
    same-ends row (its IPv6 stream reads 192.168.1.50), the bytes-after row (192.168.1.50, not
    10.0.0.9) and the two-listeners row (listener 1 reports 192.168.1.50); green: the no-header and
    other-marker rows, which write no header through `WriteSource`. Seen: exactly that.
  - `go test -overlay <the copy> -tags ts_omit_webclient,ts_omit_debugeventbus -race -count=5
    -timeout 45m -run '^TestIdleSocketsNeverMakeACleanStopForced$' ./internal/player/openhome`.
    Predicted red in each run at its first subtest, the second dial from 10.0.0.9 arriving as
    192.168.1.50 and refused, the GET at `listener_test.go:811` failing. Seen: 5 of 5 runs failed at
    subtest 0, `listener_test.go:811: idle connection: 0, read tcp4 127.0.0.1:36680->127.0.0.1:41577:
    read: connection reset by peer`.
- K, `ReadSource` taking a header whatever its marker
  (`err != nil || string(head[:len(marker)]) != marker {` made `err != nil {`):
  `go test -overlay <the copy> -tags ts_omit_webclient,ts_omit_debugeventbus -count=1 -v -run
  TestEachAcceptReadsItsOwnDialsSource ./internal/player/lan/lantest/`. Predicted red: the
  other-marker row alone. Seen: that row alone, reading 192.168.1.50.

#### Runs at b81cf829

On a Linux host, go1.27.3, `GOTOOLCHAIN=go1.27.3`, `GOPROXY=off`, `TMPDIR` under the worktree's
`.tmp`:

- `go test -tags ts_omit_webclient,ts_omit_debugeventbus -race -count=300 -timeout 45m -run '^TestIdleSocketsNeverMakeACleanStopForced$' ./internal/player/openhome`: 300 of 300 passed (327 s).
- `go test -tags ts_omit_webclient,ts_omit_debugeventbus -race -count=5 -timeout 45m -v ./internal/player/openhome`: 122 tests, 609 passes, none skipped, and one failure in one of the five runs,
  `TestTheSurfaceBindsEachServedAddressAndFollowsThem` at `listener_test.go:245`: after the prefix
  change the surface closed 192.168.1.20:58347 and bound its replacement on 192.168.1.20:58347, the
  port the kernel had just freed, and the case tells a socket by its address and port. No accept or
  source takes part in that step, which round 2 leaves as it was; the B898 follow-up entry of
  2026-11-19 records the same flake at the case's `:258`. The same command again: every test 5 of 5,
  610 passes, none skipped (180 s).
- `go test -tags ts_omit_webclient,ts_omit_debugeventbus -race -count=20 -timeout 45m -v ./internal/player/lan/lantest/`: 20 of 20, its five rows passing in each run.
- The copies' tests that build their box, 20 runs each, in five lanes beside the runs above: the
  first command below twice and its `-count=6` form once (internal/admin's 28, round 1's 29 but the
  failed-accept case), and the second twice (cmd/bridge's 15). Every test passed 20 of 20, 560 passes
  in internal/admin and 300 in cmd/bridge, none failed or skipped (lanes of 405 to 466 s and of 282 to
  297 s).
- `go vet -tags ts_omit_webclient,ts_omit_debugeventbus ./internal/player/lan/lantest/ ./internal/player/openhome/ ./internal/admin/
  ./cmd/bridge/`, `make fmt vet` and `make docs-check`, and `go test -tags ts_omit_webclient,ts_omit_debugeventbus ./cmd/bridge -run
  'TestEveryCitedTestNameExists|TestNoDocblockNamesAnotherDeclaration' -count=1` with this entry
  staged: clean.

```text
go test -tags ts_omit_webclient,ts_omit_debugeventbus -race -count=7 -timeout 45m -v -run '^(TestAHoldTheKernelRefusesLeavesTheLANSocketClosed|TestAKeptAliveConnectionIsClosedBeforeTheNewSocketBinds|TestALANSocketThatFailsLeavesLoopbackServingAndClosesItsConnections|TestALoopbackBindThatFailsRetiresTheLANSocket|TestAPairingQRMintedThroughTheLANSocketIsLoopbacks|TestAPlanBetweenItsOpeningAndItsFirstAttemptSaysTheBridgeIsStarting|TestAReadingOfAWithNoNetworkBindsNothing|TestAReadingThatFailsAfterTheBindClosesTheLANSocket|TestAReadingThatFailsBindsNothing|TestARetryAfterAFailuresRetirementKeepsItsOwnReason|TestAShutdownJoinsAFailuresRetirementUnderWay|TestAShutdownStopsBothSocketsInOneWindowAndBindsNothingAfter|TestAWindowsTableThatFailsOrMissesARowClosesTheSocketUntilAWholeReading|TestAnAddressHeldTwiceOnOneInterfaceIsSaidSo|TestAnAdmissionParkedBetweenItsCheckAndItsCountIsSeenByTheRetirement|TestAnEventStreamEndsAtItsSocketsRetirement|TestEachPolicyFieldRetiresTheSocketWhenItChanges|TestEachSnapshotReadEndsWithItsRequestsContext|TestEveryLANResponseRefusesToBeFramed|TestNoRequestIsAdmittedOnceARetirementBegins|TestNoSocketBindsWhileAFailuresRetirementIsUnderWay|TestTheLANSocketIsRetiredWhenItsAddressIsRenumbered|TestTheLANSocketIsRetiredWhenItsAddressMovesToAnotherInterface|TestTheLANSocketIsRetiredWhenItsMaskNarrows|TestTheLoopbackGuardsKeepTheirAddressWhileTheLANSocketServes|TestThePlansLoopTakesNoTickBeforeItsFirstAttempt|TestTheRebindTakesAFreshReadingAfterTheWait|TestTheStateSaysNotListeningFromTheRetirementsFirstSection)$' ./internal/admin/
go test -tags ts_omit_webclient,ts_omit_debugeventbus -race -count=10 -timeout 45m -v -run '^(TestAHandedConsoleListenerThatIsRefusedRetiresTheLANSocket|TestALANAddressThatDoesNotBindLeavesTheConsoleOnLoopbackAndSaysSo|TestALANSocketThatDoesNotBindIsNoFailedStart|TestAVariableOverAnEmptyKeyIsBothAndCostsTheRollback|TestAnEmptyKeyIsReportedAsCostingTheRollback|TestBridgeDoctorReadsTheRunningBridgesConsole|TestRemovingTheKeyLeavesTheVariablesListenerAndTheDoctorSaysSo|TestServeHoldsItsLANSocketThroughConsolelan|TestServeOpensTheConsoleOnItsLANAddress|TestStatusAndTheRunningInstanceGuardsFindTheBridgeAfterALANFallback|TestTheConsoleNamesTheBootFilesAddressBesideTheEffectiveOne|TestTheConsolesFirstReadingFollowsTheResponderStart|TestTheDoctorReadsTheServingProcesssSourceNotItsOwnEnvironment|TestTheLibraryCommandsReachTheLiveAPIBesideALANSocket|TestUnsettingTheVariableMakesTheFilesAddressTheOneServed)$' ./cmd/bridge/
```
