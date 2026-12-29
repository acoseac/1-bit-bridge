## 2026-12-29 — B1984: after a rename in Tailscale the bridge gets a certificate for the new name

With `tailscale.mode: cli`, the default, renaming the machine or the tailnet in Tailscale could cost up to eleven weeks
of remote access. A Tailscale certificate now counts only while it is valid for the name Tailscale gives: one that
isn't is neither served nor reported, and the bridge asks for a new one in the same check. The rule is in
`.claude/rules/cli-serve.md`, after "A Tailscale check with no usable answer", and its reasons are in
`ops/History-rules-cli-serve.md`.

### On 860ab02d6, which this builds on

The bridge keeps Tailscale's certificate in one file whatever the name is, so that a rename leaves nothing behind. The
first check after a rename found the new name and gave it out, to phones and in the pairing code. It also read the
file, saw more than 14 days left, served it, reported a certificate and asked for none. Nothing compared the two. Every
connection to the new name was refused for a wrong name until the old certificate came within 14 days of its end, and
neither a restart nor "Re-mint cert" helped.

A certificate that had ended had the same fault on a smaller scale. While its renewal was refused it was still reported,
so the bridge gave out a name that it answered with its own certificate.

### Settled

- **One question, asked of every certificate.** `servesName` asks what a client asks, `VerifyHostname`, and whether the
  certificate has ended by now. It leaves the first day out: a small computer without a clock starts in the past, and a
  good certificate must not be thrown away for that.
- **The one in memory is asked first, before the suffix is set.** A renamed machine keeps its tailnet, so the old
  certificate would go on answering for the new name through every early return and a mint that is refused. The bridge's
  own answers until the mint is done, as before a first one.
- **An unfit one on disk is as good as none.** It stays there until the mint overwrites it.
- **A minted one for another name is an error,** like one that can't be read, and an older one that is still valid goes
  on serving.
- **A rename may fall into a mint, which takes up to ten minutes.** The bridge remembers the name in the latest complete
  answer. A check that got an older one installs, reports and prints nothing more and leaves the time of the next check
  alone, however its mint ends. It asks before each change, under the lock the change is made with, and asks there too
  whether Tailscale has been turned off.
- **A new name is reported as it is found, with no certificate yet.** Otherwise the bridge would give out the dead name
  for as long as the mint takes, or until the next check after a mint that was cut off.
- **A new name ends the button's 30 seconds between two mints.** Otherwise a click soon after the old name's mint would
  take the certificate away and ask for none, with the next check a day off.

### Left as it is

- A rename is found at the next daily check, at a restart or with "Re-mint cert". No check was added.
- A late mint for the old name may leave its certificate on disk. The new one serves from memory, and the next start or
  daily check asks for another. If the late one is written just before the new one is read back, that check reports an
  error, and the next daily one puts it right.
- A certificate that ends between two checks is still reported until the second. It is no longer served.
- The built-in node (`tsnet`) asks for its certificate by name already.

### Tests

Nine new tests have 27 cases, through the real `Start`, `RefreshNow` and `Disable` over a scripted Tailscale, on
`testing/synctest`'s clock. Each certificate has an end of its own, which tells which one is served and which one is
reported.

Before the fix 21 cases were red. Six were green, since they hold what has to stay: the five certificates that are valid
for the name, and `Disable` during a click whose mint then succeeds. The stand-in for the mint now gets the name it is
asked for, so one older case, a miss while a scheduled mint runs, takes that name and passes it on. No other older test
changed.

### Controls

Sixteen, each one change to the fix as committed, given to `go test` as an overlay, so the tree was never written, with
the red cases written down first. Red were exactly those:

- the certificate on disk accepted unasked: 11 cases, the start after a rename among them;
- the one in memory not cleared: the four of a rename that leaves no certificate;
- the unfit one from disk recorded with the answer: two of those four, the refused mint beside it and the click whose
  browser goes away;
- the end not asked: both certificates that have ended;
- the minted one accepted unasked: both that name another host;
- the name not asked after the mint: all five late mints, and at each of the four places where it is asked, exactly the
  cases that pass there;
- the 30 seconds kept for a new name: both clicks after a rename;
- the new name not reported as it is found: three of the four of a rename that leaves no certificate;
- the first day asked as well: the certificate whose first day has not come;
- `Disable` not asked with the name: both of its cases;
- a missed check that forgets the name: the click after one;
- the first name of all reported as it is found: the older test of a cancelled check.

Two of the 27 cases came out of the first run of these. The forgotten name had left every case green, and one of the
four places after the mint had no case.

### Checks

On go1.27.5, linux/amd64, with the release tags: `go test -race` of `internal/tls`, `internal/tailscale`,
`internal/admin` and `internal/api` (5,206 pass; seven skip, for want of a volume that folds case or Unicode forms), of
all of `cmd/bridge`, in four parts since one process no longer ends within 45 minutes on four cores (5,485 pass; nine
skip, for want of root, of a volume that folds case, or of TCP ports handed out in sequence, and one that only CI asks),
and of the nine new ones twenty times over. No race. gofmt, `go vet ./...`, `go vet` of `internal` and `cmd` for Windows
and of the two changed packages for macOS, and `make docs-check` are clean. `make test`, which is the whole suite, and
`make build-all` were not run.

The tests ran behind a closed proxy, so that none could reach the internet. Many older ones start serve with its update
check on, and one run of `cmd/bridge` asked GitHub 486 times. `TestProbeBridgeNeverReportsDownOnAMalformedAddress` takes
that proxy's refusal for a stopped bridge. It failed behind it and passes with the proxy left to HTTPS alone.

### Not verified

A real rename in Tailscale and a real certificate for the new name: Tailscale is a stand-in in every one of these tests,
and nothing was run on Windows or macOS.
