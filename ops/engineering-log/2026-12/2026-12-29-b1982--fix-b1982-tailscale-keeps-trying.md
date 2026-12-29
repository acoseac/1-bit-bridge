## 2026-12-29 — B1982: the built-in Tailscale keeps trying until it is up

An owner reaches the bridge from outside through the built-in Tailscale (`tailscale.mode: tsnet`). The power comes back,
the bridge starts, and the internet takes ten minutes longer. The node's start had five minutes. Then the bridge closed
the node and never tried again, so it could not be reached from outside until somebody at home restarted it. A first
start whose sign-in link was opened after those five minutes ended the same way. The rule is in
`.claude/rules/cli-serve.md`, after the two on the built-in node, and its reasons are in
`ops/History-rules-cli-serve.md`.

### On 33575fed2, which this builds on

- `bringTsnetUp` gave the start a context of five minutes, and `tsnetFront.run` returned for good once it had failed.
- The log got the sign-in link every five seconds, and one warning or more for each failed attempt.
- Settings showed a red "Error" with "tsnet: Status called before Start" for as long as the node was not up.
- A redacted log download and a bug report kept the sign-in link.

### Settled

- **The start has no limit, and nothing starts the node again.** Upstream tries again by itself for as long as its start
  lives, and only our limit ended that. Measured before the change, with this repository's node against Tailscale's own
  stand-in control server: with the server away for 330 seconds, one uncut start was up 19 seconds after it came back,
  and a link opened after 331 seconds signed the node in at once. New nodes in a loop would each make a new link.
- **The start's context is the front's own**, which ends at every exit of serve. Serve's is still live at an error exit.
- **After five minutes stderr says once that the bridge keeps trying.** What waits for them is joined before the front
  goes on, so the line never comes late.
- **Every error the start returns stays final.** It comes from the setup, and only a person changes that.
- **A sign-in that Tailscale's server holds back for a while is no such error** (HTTP 429, or 503 with a Retry-After).
  Upstream's `Up` returns there, although the node itself waits and tries again, so the bridge waits for the same node
  once more. The first round had left it final. Measured against the stand-in control server, three such answers with a
  Retry-After of three seconds: the code before gave up after 3.1 seconds, this one was up after 9.4, with four sign-ins
  and three calls of `Up`.
- **The log gets a link, and an error of the backend, when they are new, and again after an hour.** One small type,
  `logLimiter`, does both and remembers 64 lines. A node has two of them, since 64 errors would otherwise push the link
  out, and its next print would be written as a new one.
- **Two error lines that differ in a port alone are one.** Only runs of four or more digits are taken for equal, so a
  status code and an IPv4 address keep two lines apart. The digits of a link always count.
- **Settings says "Starting…" while the node is on its way**, and one fixed sentence once its start has failed. Neither
  shows upstream's error, which can hold a path, a key or a link: every signed-in console gets the tile. Both say
  where the log is read and what to choose there, since the download's own choices, warnings of the last hour, leave out
  the link and the reason of a failed start. Those choices stay as they are.
- **A download made to be pasted in public has no sign-in link.** Whoever opens one can add this node to a tailnet of
  their own. The plain download keeps it, since that is where Settings sends the owner.

### Left as it is

- A node that loses its connection once it was up reconnects by itself, as before. The `cli` mode has its own way
  (B1808).
- `bridge tsnet auth` and `status` keep their limits. `auth` prints the link itself, once.
- A start the stop ended keeps its error, so the tile can read as failed in serve's last moments.
- Any address under Tailscale's login host is replaced in a redacted download, the admin page the `cli` mode names too.
- A host that can't resolve names still writes about fifty lines an hour: upstream has 46 name servers of its own to
  ask, and logs each that does not answer.

### Tests

The first round: eighteen new tests, ten in `cmd/bridge/tsnet_keeps_trying_test.go`, six in `internal/tsnet` and two in
`internal/admin`.
`TestTheTailscaleTileSaysOffAfterARestart` has five more rows. The first commit holds them all, with the seams they need
unused. Fourteen of the nineteen were red there, each for its own reason. The other five can't be: two hold back a
notice that was not there, one a lock that was not there, and two the refusals, which were final already.

No older test lost an assertion. Three files pass a new argument, two comments that spoke of minutes speak of days, one
no longer names five minutes as the start's limit, and `TestTheBundleAndTheConsoleSayWhatTheRedactionDrops` asks for the
new sentence in the report's header and on the Diagnostics page.

After the first round three more: `TestAHeldBackSignInIsWaitedFor` and `TestTheHeldBackSignInIsUpstreamsWords` in
`internal/tsnet`, and `TestTheStartingTileNamesTheExportsChoices` in `internal/admin`.
`TestNothingIsSaidOnceTheStopHasBegun` no longer counts on which of two things comes first, and
`TestServeTakesUpANodeThatComesUpLate` no longer counts on what an earlier test left behind.

### Controls

Twenty-one, each one change to the fix as committed, in a copy the build took in the file's place. The red cases were
written down first, and red were exactly those:

| change | what the test then said |
|---|---|
| the limit put back | the node did not come up, after 5m0s |
| the start on `context.Background()` | both exits: serve gave up on its node's start |
| the start on serve's context | the error exit: serve gave up on its node's start |
| the notice not ended with the start | a refusal and a success, each with the notice behind it |
| the notice asks nothing before it is written | written with the stop begun |
| the notice under way not joined | not there when the front goes on |
| every digit compared | 1,000 attempts wrote 1,000 lines |
| a status code folded | "status 500" never written |
| a link's digits folded | the new link never written |
| no bound | the oldest of 65 lines still remembered |
| no hour | nothing written again at the hour |
| one limiter for both | the link written twice, 65 errors between |
| the lock held across the logger's call | a second line waited for the first |
| a panic held back as an error is | written once of three times |
| a held back link not kept as the latest | `AuthURL` answers another link than the one just printed |
| upstream's error shown | the dummy key, path and link in the tile |
| the last start's error not read | a failed start, and both refusals, read as starting |
| the words put into `LastError` | an error where the node is starting |
| the tile asks for `starting` first | "Starting…" for a node that goes off at the restart |
| the redaction's rule left out | the link in the report and the redacted download |
| the report's header does not say it | the sentence missing |

Eight more for the corrections after the first round, on a Mac:

| Change | Red |
| --- | --- |
| a sign-in held back ends the start | the node waited for once, in all three cases |
| the stop not looked at | the stopped start waited for a third time |
| every error waited for | the test run ends in a panic: a refused start goes on |
| other words for the answer | the three cases, and the test that reads upstream's source |
| the page's text without the choices | both tests of the tile |
| the Diagnostics page's period renamed | the new test alone |
| the notice does not ask whether the stop has begun | the notice after the stop |
| the old words of a failed start | the tile after a failed start |

### Checks

On go1.27.5 and node v24.24.0, linux/amd64, with the release tags and `-race`: every test of `internal/tsnet` (142
pass), of `internal/admin` (3,384 pass; 7 skip) and of `cmd/bridge` (5,432 pass; 9 skip), subtests counted, and the
nineteen tests above twenty times over. What skips wants root, a volume that folds case, TCP ports handed out in order,
or CI. No failure and no race. The packages beside them passed without `-race`. `go vet ./...` is clean, and so are
`go vet` of `internal` and `cmd` for Windows and of the three packages for macOS and 32-bit Linux, gofmt and
`make docs-check`. `make test` and `make build-all` were not run.

After the corrections, merged with main at 6bce12477, on a Mac with go 1.27.1: with the race detector,
`internal/tsnet` and `internal/metrics` whole, the 354 tests of `cmd/bridge` and the 45 of `internal/admin` that touch
the node, the sign-in, the tile, the log export or the serve; without it, `internal/admin` whole; `go vet` for Linux,
Windows and macOS, gofmt and `make docs-check`. All pass.

The Settings page was looked at in headless Chromium too, over the real `serve` with a stand-in node. While the node
starts, the tile says "Starting…" in the warning colour, with its words. Left alone, the page follows the node within
half a minute: its name once it is up, or "Error" with the fixed sentence once its start has failed. With `disabled`
saved while it starts, it says "Off after a restart".

### Not verified

- A real tailnet, a real sign-in and a real outage. No test starts a real node or reaches the internet.
- Windows, beyond `go vet` and GitHub's own checks.
