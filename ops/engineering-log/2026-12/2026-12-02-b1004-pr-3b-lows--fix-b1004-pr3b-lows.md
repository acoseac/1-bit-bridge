## 2026-12-02 — B1004 PR 3b's Lows: the counters' wait, the doctor's dial, the metrics path, a refused bind, the root hint

Branch `fix/b1004-pr3b-lows`, from main a4d77146, which carries #1592 (B1004 PR 3b). Seven
Lows #1592 left open, each read on a4d77146 before it was changed. Commit
40d88020 holds the code and the tests; the commit after it holds this record, the rules
(`.claude/rules/direct-media.md`) and a correction to PR 3b's own entry. Production code: +18
and -7 lines of Go, comments and blank lines aside (`cmd/bridge/doctor_direct_media.go`,
`internal/directmedia/metrics.go`), within the follow-up's +120/-40.

Each red-first run below laid main's file in place of the fix's for that run alone, the
committed tree unchanged; each control mutated one file the same way. Every prediction was
written before its run, and every run went as predicted unless it says otherwise.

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

`metricsSocketFound` (`doctor_direct_media.go` 105) took every failed dial but a permission
error for a socket that does not serve, so a doctor out of file descriptors failed the line of a
serving bridge. A dial that fails with EMFILE, ENFILE or ENOBUFS (111) now answers as the
permission branch does: the socket is taken to serve, the note says that whether it serves is
not verified, since this process could not open a connection to it, naming the errno's words and
no path, and the hint says to run bridge doctor again once the process and the host have file
descriptors and buffer space to spare. `TestADialTheDoctorHadNoResourceForLeavesTheSocketUnverified`
runs it through a stub dial. Red first with main's file: its three resource rows, each "after 1
dials: serves false, note ""; want one dial, serves true, note "whether the metrics socket serves
is not verified: this process could not open a connection to it (too many open files)"" (ENFILE's
and ENOBUFS's with their own words). Its EACCES, ECONNREFUSED and ENOENT rows pass at main and at
the fix.

### 3. The metrics socket answers 404 to every other spelling of its path (`internal/directmedia`)

`metrics.go` served its one route through an `http.ServeMux`, which cleans a path before the
handler runs and redirects `/v1//metrics` to `/v1/metrics`. The server's handler is now the
route's own, which checks the path as the request sends it (`URL.EscapedPath`, 285) before the
method. `TestTheMetricsSocketServesItsOneRouteToItsPeerAlone` reads each first response through
a client that follows no redirect, for `/v1/other`, `/v1//metrics`, `//v1/metrics`,
`/v1/./metrics`, `/v1%2Fmetrics` and `/v1/metrics/`, and keeps the 405 and `Allow: GET` on the
route. Red first with main's file: "GET /v1//metrics answered 307 first, want 404", and the same
for `//v1/metrics` and `/v1/./metrics`. The prediction named 301; this toolchain's multiplexer
redirects with 307. The other three paths answer 404 at main too. Control: the handler comparing
the decoded `URL.Path`, which `/v1%2Fmetrics` decodes to: "GET /v1%2Fmetrics answered 200 first,
want 404", alone.

### 4. The 2,255-byte measurement is a synthetic document's

The rule said the bridge's own body was "measured at 839 bytes sent with its length in an
ordinary state and at 2,255 bytes sent chunked, 2,267 on the wire, in a held state at its
widest". It now says "… 2,267 on the wire, for a synthetic document wider than any held state
serve answers, which names the metrics socket among what cannot run, where serve makes no
socket". `TestTheBridgesOwnMetricsDocumentIsReadWholeWithinTheBudget`'s comment said "and in a
held state at its widest (…)" and "the measurement of its state"; it now says "and for a
synthetic document wider than any held state serve answers (…)" and "the measurement of its
document", and that the document is no state serve answers: it names the metrics socket among
what cannot run, where serve makes no socket, and the state directory, where serve reads the
library hold unknown. Its subtest "a held state at its widest", whose label the measurement's
line prints, is now "a synthetic document wider than any held state serve answers". The numbers
are unchanged: a head of 134 bytes and a body of 839 sent with its length; a head of 141 bytes
and a body of 2,255 sent chunked, 2,267 on the wire.

### 5. PR 3b's entry names no test command

In `ops/engineering-log/2026-11/2026-11-29-b1004-pr-3b--feat-b1004-pr3b-classifier.md`, its
last section, the paragraph of the forced reds began "Red first, forced: at 740b6e6e, a writer
under the whole chain (<the test command it ran through>, never committed) held the write that
completes each counted GET body: it registered …". It now begins "Red first, forced: at
740b6e6e, a temporary writer, laid under the whole handler chain for these runs alone and never
committed, held the write that completes each counted GET body where it sits below the counting
writer, after the transport took it and before it returned to be counted: it registered …". The
controls' paragraph said "each through the overlay with the writer in place"; it now says "each
with that temporary writer in place". Nothing else in that entry changed.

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
`directMedia.enabled` is on (`doctor_direct_media.go` 296-303).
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

### The rules

`.claude/rules/direct-media.md`: the counters' bullet says a test compares them once each
request it compares has ended, and none once a request's end was not seen; the metrics socket's
bullet says its path is checked as sent, every other spelling answered 404 as the first answer,
and that a bind refused once the instance is recorded makes no socket, keeps the record and lets
the path's lock go; the doctors' bullet says the dial a resource refused leaves the socket
unverified, measures the synthetic document, and adds the root hint's socket clause only where
direct media is on. The three new tests are cited.
