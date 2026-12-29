## 2026-12-28 — B1808: a Tailscale check that gets no answer is made again within minutes, not a day later

With `tailscale.mode: cli`, the default, one missed check cost up to a day of remote access. The bridge now asks again
after 30 seconds, then after 1, 2, 4 and 8 minutes, then every 15 minutes until an answer comes, and goes back to once
a day. The rule is in `.claude/rules/cli-serve.md`, before "A cancelled pass is not a failed one", and its reasons are
in `ops/History-rules-cli-serve.md`.

### On 2fda7e57, which this builds on

The bridge asked the host's `tailscale` for its name at its start, once a day after that, and at a press of "Re-mint
cert". A music server reboots and the bridge is up first; or Tailscale restarts while the daily check runs; or the
button is pressed while it is down. The check then failed, or got an answer with no name in it yet. The pass took the
Tailscale name and certificate away, and nothing asked again for up to 24 hours. A phone away from home got the
bridge's own certificate, which it refuses under that name, while the good pair lay on disk.

### Settled

- **Three answers, two schedules.** A check that failed, and one that found the program and no name, are misses. A
  complete answer is settled whatever its mint does afterwards, and so is a host without Tailscale. A tailnet with
  MagicDNS off can't be told from a Tailscale that is still starting, so it is asked every 15 minutes too, one local
  process each time.
- **The answer is recorded where it is known.** Recorded at the end of the pass, a mint that succeeds would hide a
  click that missed while it ran.
- **A miss is recorded last, and a complete answer sets its name once more as it is recorded.** Two checks may overlap.
  Without this, a click could miss and take the name away while a scheduled check reads its pair from disk. That check
  would then record its complete answer, and the next one would be a day off with no name there: the same loss by
  another way. So a miss takes the name away and publishes before it is recorded, and a complete answer sets the name
  and the pair in one step with the wait.
- **After a mint that a leaving client cut off, the loop checks again within 30 seconds, and mints if it has to.** A
  click's mint runs on its request's context. The answer is settled by then, so a tab closed during the first mint
  would have left the bridge without a certificate until the next day. The review of this change found it.
- **A folder for the certificate that can't be made is a settled answer too.** The name was complete, and asking
  Tailscale again would not make the folder.
- **No lock across a call, and no time in which an unconfirmed name stays.** A call that hangs would block the button,
  and a name that no check confirms may be out of date.
- **One goroutine, so a limit on both calls.** The start and the daily check had a goroutine each, so a first mint that
  hung left the daily check running. With one, on `runSweepLoop`, it would end every later check. A check gets 30
  seconds and a mint 10 minutes.
- **`TAILSCALE_BE_CLI=1` goes with both calls.** On macOS the program may be the Tailscale app itself, which decides
  from its surroundings whether to act as a command, and a LaunchAgent gives it neither `TERM` nor `SHLVL`.

### Left as it is

- A Tailscale installed beside a running bridge is found at the next daily check, or after a restart. The console shows
  no Tailscale tile there, and so no button.
- A refused mint is asked for again once a day, or at a click.
- `internal/advertise` asks Tailscale for itself, and the built-in node (`tsnet`) has a start of its own.

### Tests

Ten tests have 35 cases, through the real `Start`, `RefreshNow` and `Disable` over a scripted Tailscale. Eight of the
nine in `cmd/bridge` run on `testing/synctest`'s clock, so a day of waiting takes no time, and a check comes at the
instant its wait ends or not at all. The ninth, on Unix alone, holds a check in its read of the pair, with a named pipe
in the certificate's place. It runs in real time, since a goroutine in a file read doesn't let that clock move.

Before the fix 27 cases were red. Eight were green, since they hold what has to stay: a click whose client leaves in
the daily wait, a host without Tailscale, a refused mint, the four stops, and `Disable` during a click that is then
answered. The 27th, a client that leaves in the mint, was red with the first form of the fix as well. No older test
changed.

### Controls

Eighteen, each one change to the fix as committed, given to `go test` as an overlay, so the tree was never written,
with the red cases written down first. Red were exactly those:

- a day instead of the short wait: 20 cases, the start's three among them;
- the answer with no name not recorded: its two cases at the start, and ten such answers in a row;
- no rearm after a click: four of the button's;
- every click counted as a miss of the loop: three clicks in a short wait, and the log of an equal one;
- no cap: the waits, and both rows of ten;
- a refused mint recorded as a miss: that case, the mint that hangs, and the click that the mint's limit holds back;
- no limit on the check, and none on the mint: the one that hangs, each time;
- the answer recorded at the end of the pass: the click that misses while a mint runs;
- nothing cancelled in `Disable`: its four cases;
- the variable left out of the mint: that call's case;
- the name not set again as the answer is recorded: the check held in its read;
- a miss published after its log line: the click whose line is held up;
- an answer recorded after `Disable`: the click that `Disable` overtakes;
- every miss logged: three of the log's five;
- a click's equal miss not logged: that case;
- an answer with no name forgetting the line before it: that case;
- `passCancelled` asked with the check's own context: 17 cases.

### Checks

On go1.27.5, linux/amd64, with the release tags: `go test -race` of `internal/tailscale`, `internal/tls` and
`internal/advertise` (131 pass), of `cmd/bridge`'s tests on Tailscale, the cadences, the shutdown and `Disable` (57
pass), and of the ten new ones twenty times over. No failure, no skip and no race. gofmt, `go vet ./...`, `go vet` of
`internal` and `cmd` for Windows and of the two packages for macOS, and `make docs-check` are clean.

Without the race detector, every test of `cmd/bridge` (2,084 pass; seven skip, for want of root, of a volume that folds
case, or of TCP ports handed out in sequence), `internal/admin`, `internal/config`, `scripts` and `deploy/windows`: no
failure. `make test`, which is the whole suite with that detector, and `make build-all` were not run.

### Not verified

A real boot, a real restart of Tailscale, and the Mac app started by a LaunchAgent: Tailscale is a stand-in in every
one of these tests, and nothing was run on Windows or macOS.
