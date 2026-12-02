## 2026-12-02 — B1004 PR 3b's Lows: the counters' wait, the doctor's dial, the metrics path, a refused bind, the root hint

Branch `fix/b1004-pr3b-lows`, from main a4d77146, which carries #1592 (B1004 PR 3b). Seven
Lows #1592 left open, each read on a4d77146 before it was changed. Commit
40d88020 holds the code and the tests; the commit after it holds this record, the rules
(`.claude/rules/direct-media.md`) and a correction to PR 3b's own entry. A second pass, on the
review of bc384f45, the PR's head then, is under "Since bc384f45", and a third, on the review
of 2bf909ec, under "Since 2bf909ec". Production code: +51 and -7 lines of Go against main,
comments and blank lines aside (`cmd/bridge/doctor_direct_media.go` and its two platform
files, `internal/directmedia/metrics.go`): the first pass +18 and -7, its cap +120/-40; the
second +33 and -6 against bc384f45, its cap +60/-20; the third +7 and -1 against 2bf909ec, its
cap +20/-5.

In the first pass, each red-first run laid main's file in place of the fix's for that run
alone, the committed tree unchanged; each control mutated one file the same way. The later
passes name each run's baseline where they give it: bc384f45's file, main's, or a commit of
the rows alone. Every prediction was written before its run, and every run went as predicted
unless it says otherwise.

### 1. A timed-out wait no longer feeds a counter comparison (`internal/api`)

`fx.do` (`direct_media_test.go`) waits, bounded by `guardWait`, for its request's handler to
end. On a timeout it reported the error and returned, and its caller compared the counters while
that handler could still write: the undercount that had parked #1592 printed in that subtest,
and a count too large in whichever later subtest the late write landed in. The fixture now counts
the requests whose end it did not see (`unseen`, 197 and 211), and `countsFinal` (223) answers
whether every request sent so far was seen to end. Every comparison in `direct_media_linux_test.go`
(the table test, the counters test's cases, its hang-up case and its eight concurrent transfers,
the root-change test) asks it after its last reading, and makes none, saying why, once one was
not. A request not seen to end is never seen later, so the fixture compares no count again: its
handler may write into any later window. The eight transfers' sum is asked once every worker has
returned, so it reads every worker's result. Where every end is seen, every comparison runs as
before.

The hang-up case's own request is not `fx.do`'s and is not counted in `unseen`: it goes to a
server of the subtest's own, whose handler's end the subtest waits for (`within`,
`direct_media_test.go` 587-593). A wait that times out fails the subtest through `t.Fatalf`,
which unwinds through its deferred `hs.Close()` (`direct_media_linux_test.go` 288), and
`httptest.Server.Close` returns only once every request it holds has ended, so the next subtest
begins after that handler's last write and no later reading can take it. Nothing joins an
outstanding `fx.do` handler before a later baseline: its request leaves `unseen` above zero, and
no count is compared again.

The proof, forced. A temporary writer, laid under the whole handler chain for these runs alone
and never committed, beneath the counting writer, held the write that completes one chosen
request's counted body after the transport took it and a flush handed it to the client, past
that request's wait (shortened to 2 s for these runs). It let the write go at a chosen read of
the counters, once that read's document was decoded, and waited for the handler's end, so the
late count landed just after that read:

| Held, and let go at | At main | At the fix |
|---|---|---|
| the counters test's first request (a full GET), at the next subtest's first read | the timeout; "counted 0 as not_migrated, 0 in all; want 8192" in its own subtest; "counted 8392 as not_migrated, 8392 in all; want 200" in the next (a range) | the timeout alone; 13 comparisons not made |
| the table test's first request (row 1, the policy current, a ranged GET of 100 bytes), at the next subtest's first read | the timeout; "counted 0 bytes as not_migrated and 0 in all, for a body of 100"; in the next subtest "counted 8292 bytes as not_migrated and 8292 in all, for a body of 8192" | the timeout alone; 120 comparisons not made |
| one of the eight concurrent transfers, at the sum's read | the timeout; "eight transfers counted 57344, want 65536" | the timeout alone |
| the root-change test's one request, at its own last read | the timeout; "counted 0 as pre_cutoff and 0 as non_r2_source; want the mount's 4096 and none" | the timeout alone |

Controls through the same writer, its first placement: `countsFinal` answering true whatever it
counted, and a timed-out wait counted as seen; each failed as main did, the timeout and both
wrong counts. Unforced, the counting writer adding one byte less than each write took, a byte
missed for good: every comparison of a body failed (the counters test's seven, the table test's
44 served GET subtests, the root-change test) with no timeout, so where every end is seen the
comparisons stand whole.

### 2. A dial the doctor had no resource for leaves the socket unverified (`cmd/bridge`)

`metricsSocketFound` (`doctor_direct_media.go` 107) took every failed dial but a permission
error for a socket that does not serve, so a doctor out of file descriptors failed the line of a
serving bridge. A dial that lacked a resource of the doctor's process or its host now answers as
the permission branch does (112): the socket is taken to serve, and the note leads with the
cause, names the metrics socket, then says whether it serves is therefore not verified ("this
process or its host had no file descriptors to spare for a connection to the metrics socket, so
whether it serves is not verified"; memory or buffer space, or socket handles on Windows, where
those ran out), naming no path, its hint to run bridge doctor again once they are to spare. Which
errors mean a resource is its platform's to say (`dialLacked`): EMFILE and ENFILE for file
descriptors and ENOMEM and ENOBUFS for memory or buffer space off Windows
(`doctor_direct_media_dial_other.go`); on Windows, where the doctor dials the socket too
(`doctor_direct_media_dial_windows.go`), WSAEMFILE and ERROR_TOO_MANY_OPEN_FILES for socket
handles and WSAENOBUFS, ERROR_NOT_ENOUGH_MEMORY and ERROR_OUTOFMEMORY for memory or buffer
space, never `syscall.EMFILE` and its kin, which Go invents on Windows and nothing there returns.
`TestADialTheDoctorHadNoResourceForLeavesTheSocketUnverified` runs it through a stub dial, its
rows its platform's (`dialResourceFailures`, `dialDeniedFailures`, `dialAbsentFailures`). Red
first with main's file: the first pass's three rows (EMFILE, ENFILE, ENOBUFS), each "after 1
dials: serves false, note ""; …"; the second pass's are under "Since bc384f45". Off Windows
its EACCES, ECONNREFUSED and ENOENT rows pass at main and at the fix; a denied dial on
Windows, and that platform's rows, are under "Since 2bf909ec".

### 3. The metrics socket answers 404 to every other spelling of its path (`internal/directmedia`)

`metrics.go` served its one route through an `http.ServeMux`, which cleans a path before the
handler runs and redirects `/v1//metrics` to `/v1/metrics`. The server's handler is now the
route's own, which checks the path as the request sends it (`URL.EscapedPath`, 288) before the
method. `TestTheMetricsSocketServesItsOneRouteToItsPeerAlone` reads each first response through
a client that follows no redirect, for `/v1/other`, `/v1//metrics`, `//v1/metrics`,
`/v1/./metrics`, `/v1%2Fmetrics` and `/v1/metrics/`, and keeps the 405 and `Allow: GET` on the
route. Red first with main's file: "GET /v1//metrics answered 307 first, want 404", and the same
for `//v1/metrics` and `/v1/./metrics`. The prediction named 301; this toolchain's multiplexer
redirects with 307. The other three paths answer 404 at main too. Control: the handler comparing
the decoded `URL.Path`, which `/v1%2Fmetrics` decodes to: "GET /v1%2Fmetrics answered 200 first,
want 404", alone.

### 4. The 2,255-byte measurement is a synthetic document's, and bounds nothing

The rule said the bridge's own body was "measured at 839 bytes sent with its length in an
ordinary state and at 2,255 bytes sent chunked, 2,267 on the wire, in a held state at its
widest". It now says "… 2,267 on the wire, for a synthetic held-state document built for the
measurement: observations of those two documents, never a bound on what serve answers". The
first pass's words, "for a synthetic document wider than any held state serve answers", still
claimed a bound nothing proves: the fixture's counters are at zero, and eleven of them at
2^64 - 1 would add 209 bytes. `TestTheBridgesOwnMetricsDocumentIsReadWholeWithinTheBudget`'s
comment said "and in a held state at its widest (…)" and "the measurement of its state"; it now
says "and for a synthetic held-state document built for the measurement (…, every counter at
zero)", that each body's length and framing is logged as an observation of its document, which
bounds nothing a serve may answer, and that serve never answers the synthetic document whole.
Its subtest "a held state at its widest", whose label the measurement's line prints, is now "a
synthetic held-state document", and its fixture `synthetic`. The doctor's comments say the same:
`metricsReadCap` (`doctor_direct_media.go` 72-77), which read "past the largest document a serve
answers", is a margin over three times the largest body measured and no proven bound, and
`metricsSocketFound`'s measurement (101-106) names the synthetic document and bounds nothing.
PR 3b's entry is corrected alike, in its measurement paragraph under "Since 471f0d17". The
numbers are unchanged: a head of 134 bytes and a body of 839 sent with its length; a head of 141
bytes and a body of 2,255 sent chunked, 2,267 on the wire.

### 5. PR 3b's forced-writer paragraph names no test command

In `ops/engineering-log/2026-11/2026-11-29-b1004-pr-3b--feat-b1004-pr3b-classifier.md`, its
last section, the paragraph of the forced reds began "Red first, forced: at 740b6e6e, a writer
under the whole chain (<the test command it ran through>, never committed) held the write that
completes each counted GET body: it registered …". It now begins "Red first, forced: at
740b6e6e, a temporary writer, laid under the whole handler chain for these runs alone and never
committed, held the write that completes each counted GET body where it sits below the counting
writer, after the transport took it and before it returned to be counted: it registered …". The
controls' paragraph said "each through the overlay with the writer in place"; it now says "each
with that temporary writer in place". That paragraph is this section's whole scope: the entry's
earlier sections, each a separate experiment, are as they were, and its measurement paragraph is
corrected under section 4.

### 6. A bind refused once the instance is recorded (`cmd/bridge`)

No production change. `Listen` (`metrics.go` 94) takes the lock beside the socket's path,
records the instance (118), judges the path, then binds (130); both of PR 3b's occupied-path
fixtures stop at the judgement, before the bind.
`TestABindRefusedOnceTheInstanceIsRecordedKeepsTheRecordAndLetsThePathGo` makes the bind itself
fail after the record, as a user other than root: a short socket path that does not exist, in a
directory of mode 0555 (searchable, not writable), its lock file made there beforehand and
writable, the data dir a directory of its own; the configuration can run, so the start takes the
lock, records, finds the path free and binds. It holds what the code promises there: no socket,
and `Listen` answering that it does not serve (serve's start never says the socket serves); the
bind's warning once, by its errno (permission denied, EACCES) and naming no path; the instance's
record kept; the lock beside the path let go as `Listen` returns (a fresh open takes it); serve's
reading naming the metrics socket among what cannot run; and bridge doctor's line a fail, the
metrics socket not serving. The test passes at main, which already behaves so. Controls,
`metrics.go` mutated for those runs alone, the unmutated baseline green:

| Mutation | Red |
|---|---|
| the lock kept where `Listen` does not serve | the lock alone: "… locked by another open of the file" |
| the record made only after a bind that succeeds | the record: "…/direct-media-instance: no such file or directory" |
| the bind's warning given the path | the warning alone, naming the path |
| the refused bind answering true | alone: "the start said [… the metrics socket serves …] of a socket whose bind was refused" |

The last needed an assertion of its own: `Serving` reads a flag the bind's failure never sets,
so the reading, the lock and the doctor cannot tell a refused bind that answers true from one
that answers false; the test asserts that serve's start does not say the socket serves.

### 7. A mirror-only root run's hint (`cmd/bridge`)

A root run's untrusted state fails the line with the hint "run bridge serve, and this check, as
the bridge's own user, which verifies the state's trust: run as root, bridge doctor verifies the
metrics socket alone". A mirror-only run never asks the socket (`doctorDirectMedia` probes it
only where direct media is on), so the clause after the colon is now added only where
`directMedia.enabled` is on (`doctor_direct_media.go` 297-304).
`TestARootRunOfAMirrorOnlyDoctorClaimsNoMetricsSocket` runs `doctorDirectMedia` over a
mirror-only configuration whose every setting can run (the state directory, the signer's socket
and UID and the capability host; `DirectMediaCannotRun` asserted empty), as UID 0 through
`directMediaDoctorTrust`: the line fails for the root run's untrusted state, and its hint says
to run the check as the bridge's own user and names no metrics socket. Red first with main's
file: the hint above, that assertion alone. `TestTheDirectMediaLineStatesTheState`'s root row,
direct media on, still requires the socket in the hint. Control: the clause dropped with direct
media on too: that row red ("does not say what a run as root verifies"), the mirror-only test
green. The new test's paths are rooted at the working directory's volume (`dmAbs`, lifted from
that test), so it runs on every target.

### Since bc384f45

The review of bc384f45, the PR's head then, asked for seven corrections. Commit ab02ba38 holds
the code and the tests, +33 and -6 lines of production Go, comments and blank lines aside (the
pass's cap +60/-20); the commit after it holds these records and the rules. Every red-first run
and control below was predicted in writing first and went as predicted.

- **The hang-up case: the records alone.** Its request is joined by its own server's
  `hs.Close()` before the next subtest begins (section 1, its last paragraph), so no code
  changed. The PR's description said that later subtests join an outstanding handler before their
  baseline: none does, and a request `fx.do` did not see end leaves `unseen` above zero, so no
  later count is compared.
- **The resource errors, per platform, ENOMEM among them, and the note's own words** (section 2).
  Red first with bc384f45's `doctor_direct_media.go`: the EMFILE, ENFILE and ENOBUFS rows by the
  note and the hint (bc384f45's note opened with the permission note's words, "whether the
  metrics socket serves is not verified: this process could not open a connection to it (too many
  open files)", the kernel's words in the brackets), and both ENOMEM rows, a socket's and a
  connect's, by the verdict, "serves false, note """: bc384f45 took ENOMEM for a socket that does
  not serve. Control, ENOMEM dropped from `dialLacked`: those two rows red, alone. The Windows
  rows (`doctor_direct_media_dial_windows_test.go`, Winsock's and Windows' own errors) compile here
  (`go vet` for Windows) and run only on CI's Windows leg ("Since 2bf909ec" names it). ab02ba38
  had no gate run, so there the Windows rows are cross-compiled only; on 2bf909ec gate run
  46934264325's `test (windows-latest)` (job 143651448764) passed, at the package level (the job
  runs without `-v`, so it names a failing row and never a passing one).
- **The route's order** (`MetricsServer.metrics`, `metrics.go` 287-288). It asks the path before
  the method, so `POST` and `HEAD` of `/v1//metrics` answer 404 and the route's own `POST` and
  `HEAD` 405 with `Allow: GET`; `TestTheMetricsSocketServesItsOneRouteToItsPeerAlone` asserts
  both on the first response, no redirect followed. bc384f45 already answered so. Red first with
  main's file: both `/v1//metrics` requests redirected (307). Control, the method asked before the
  path: "POST /v1//metrics answered 405 first, Allow "GET"; want 404, the path judged before the
  method", and HEAD's, alone. The handler's comment said the old multiplexer would decode an
  escaped `/` onto the route; it answered 404 to `/v1%2Fmetrics` too, and a comparison of the
  decoded `URL.Path` is what would take it for the route.
- **The measurement bounds nothing** (section 4): the rule, the doctor's two comments, the test's
  comment and the label it prints, this entry and PR 3b's.
- **Section 5's scope** is the forced-writer paragraph it changed, as its heading now says.
- **The repeat run** of the named tests, written out under "Since 2bf909ec" (the same three
  commands), as UID 1000. On ab02ba38, the pass's last code commit, each test passed 50 runs of
  50 with no top-level skip, the three packages in 71 s; that run counted each test's top-level
  results alone, its subtests uncounted (the third pass counts them). On 2bf909ec, which changes
  the records alone, the same run passed each test 50 of 50 in 50 s, and the gate there passed:
  `make fmt vet test build-all`, 94 packages ok in 2,132 s, and `make docs-check`.

### Since 2bf909ec

The review of 2bf909ec found a Windows denial read as a socket that does not serve, and asked
for the head's own evidence in this record. Three commits: 5a67cca1 moves the dial test's
rows into the platform files, tests alone, before the fix; aa5435a1 is the fix and its
rule, +7 and -1 lines of production Go, comments and blank lines aside (+18 and -4 with them;
the pass's cap +20/-5); the commit after it changes this record alone.

- **A Windows denial is unverified, never "does not serve"** (`dialDenied`, beside
  `dialLacked`). On Windows Go's `errors.Is` takes `fs.ErrPermission` for `ERROR_ACCESS_DENIED`
  and the invented `EACCES` and `EPERM` alone (`src/syscall/syscall_windows.go` 189-194 in Go
  1.27.3), so a dial that failed with Winsock's `WSAEACCES` fell to "the metrics socket does not
  serve". `dialDenied` takes `fs.ErrPermission` everywhere and, on Windows, `WSAEACCES` too;
  `metricsSocketFound`'s permission case (`doctor_direct_media.go` 110) asks it.
- **The rows, per platform.** The permission, refused and nothing-there rows moved beside the
  resource rows: off Windows `EACCES`, `ECONNREFUSED` and `ENOENT`, as before; on Windows
  `WSAEACCES` and `ERROR_ACCESS_DENIED`, each wrapped as the dial wraps it and each giving the
  permission note and its hint, and `WSAECONNREFUSED` for nothing listening. They show how a
  wrapped errno is classified, not which errno a real denial gives: Microsoft's AF_UNIX
  announcement ("AF_UNIX comes to Windows") says a connecting process needs write permission on
  the socket and names no error for a denial, and Winsock's `connect` reference names
  `WSAEACCES` only for a datagram socket connecting to a broadcast address; no Windows run was
  measured here. For the same reason no Windows row stands for a path with no socket: neither
  source names the error Winsock gives an AF_UNIX connect there, so that row runs off Windows
  only.
- **The red, and where it runs.** The Windows leg is the `cross-platform` job, `test
  (windows-latest)` in `.github/workflows/gate.yml` (638-747), which runs `go vet` and then `go
  test -tags ts_omit_webclient,ts_omit_debugeventbus -timeout 30m ./...` without `-v`: every
  package, `cmd/bridge` among them, its output naming a failing row and never a passing one.
  5a67cca1 (the rows alone) was pushed by itself: gate run 46959155250, job 143741907096, failed
  exactly `TestADialTheDoctorHadNoResourceForLeavesTheSocketUnverified/a_path_this_user_may_not_reach_(WSAEACCES)`,
  at `serve_direct_media_test.go:348`, "after 1 dials: serves false, note "", hint """ (the doctor
  reading the denial as a socket that does not serve), `cmd/bridge` the only failing package; the
  `ERROR_ACCESS_DENIED` row was not among the failures (the job names failing rows only). On 6003db7a (aa5435a1's fix with this log's earlier text),
  gate run 46964278269's `test (windows-latest)` (job 143760671294) passed, `cmd/bridge`
  included, at the package level. Here, on 5a67cca1 and aa5435a1, `GOOS=windows go
  vet ./cmd/bridge/` and `GOOS=windows go test -c -o /dev/null ./cmd/bridge/` exit 0, with and
  without the release tags. Off Windows, a control made `dialDenied` answer false: the `EACCES`
  row red alone, "serves false, note "", hint """, the other seven green.

The repeat run, on aa5435a1 (aa5435a15af4346d961d75c3d707141556799dc0, the last code commit),
as UID 1000, the three commands at once:

```text
go test -tags ts_omit_webclient,ts_omit_debugeventbus -race -count=50 -timeout 60m -v -run '^(TestEachRowOfTheTableIsServedAndCountedInItsClassOnEveryRoute|TestTheCountersCountTheBodyBytesEachTransportTook|TestARootAddedBetweenTheResolutionAndTheOpenChangesNothing)$' ./internal/api/
go test -tags ts_omit_webclient,ts_omit_debugeventbus -race -count=50 -timeout 60m -v -run '^(TestTheMetricsDocumentIsItsGolden|TestTheMetricsSocketServesItsOneRouteToItsPeerAlone|TestTwoStartersOfOneSocketPathLeaveTheWinnerServing|TestAStarterThatFindsThePathsLockHeldLeavesItAsItIs|TestAStaleSocketIsReplacedAndAnythingElseIsLeft|TestAStartRecordsItsInstanceHoldingThePathsLockBeforeItJudgesThePath)$' ./internal/directmedia/
go test -tags ts_omit_webclient,ts_omit_debugeventbus -race -count=50 -timeout 60m -v -run '^(TestABindRefusedOnceTheInstanceIsRecordedKeepsTheRecordAndLetsThePathGo|TestADialTheDoctorHadNoResourceForLeavesTheSocketUnverified|TestARootRunOfAMirrorOnlyDoctorClaimsNoMetricsSocket|TestTheDirectMediaLineStatesTheState|TestTheBridgesOwnMetricsDocumentIsReadWholeWithinTheBudget|TestTheDoctorSaysWhatARecordedInstanceBesideASocketNotMadeIs|TestTheMetricsSocketIsMadeOnlyOnceItsInstanceIsRecordedUnderBothLocks|TestBridgeDoctorTiesTheMetricsSocketToTheServeOfItsDataDir|TestBridgeDoctorReadsTheMetricsSocketWithinItsWireBudget|TestBridgeDoctorReadsTheMetricsSocketAndItsRecordWithinTheirBounds)$' ./cmd/bridge/
```

Each of the 19 tests passed 50 runs of 50, and so did each of their 205 subtests (133, 6 and
66), with no `--- SKIP` line at any depth: the refused-bind test and the unreachable-path
subtest, which skip as root, ran in all 50. The three took 71 s.

### The rules

`.claude/rules/direct-media.md`: the counters' bullet says a test compares them once each
request it compares has ended, and none once a request's end was not seen; the metrics socket's
bullet says its path is checked as sent and before the method, every other path answered 404 as
the first answer whatever its method, and that a bind refused once the instance is recorded
makes no socket, keeps the record and lets the path's lock go; the doctors' bullet says a dial
that lacked a resource of the doctor's process or its host, read by its platform's own errors,
leaves the socket unverified, gives the synthetic document's figures as observations and no
bound, and adds the root hint's socket clause only where direct media is on; and a dial this user
is denied, by its platform's errors (`dialDenied`), is unverified, never a socket that does not
serve. The three new tests are cited.
