## 2026-12-29 — B1875: the console's address follows the proxy setting

`bridge init` over an install keeps that install's addresses when its flags name none. A public console comes in two
kinds, though: the bridge ends its TLS itself, or a proxy in front of it does, and a first install gives each kind a
default address of its own. Where a rewrite changes the kind, the console now gets the default of its new kind. And a
public bridge whose console is set to answer plain HTTP for a proxy, at an address other machines may reach, says so
once: in init, at each start and in both doctors. The rules are in `.claude/rules/cli-serve.md` and their reasons in
`ops/History-rules-cli-serve.md`. `docs/deployment/public-vps.md` says how to change from one kind to the other.

### On c81189f3e, which this builds on

`addressesARewriteKeeps` compared public with loopback, and not which side ends the console's TLS. So the console kept
the address of the kind it no longer was, both ways:

- from the bridge's own TLS to a proxy it stayed on `0.0.0.0:7789`, where a first install gets `127.0.0.1:7789`;
- from a proxy to the bridge's own TLS it stayed on `127.0.0.1:7789`, where a first install gets `0.0.0.0:7789`, and
  its own HTTPS address answered on that machine alone.

### Settled

- **One condition, in the branch that keeps the console's address.** The early return above it decides for both
  addresses, so there the API's would be given up as well. It is asked of public runs only: a loopback run writes no
  proxy setting, and a stray `--admin-tls-proxy` must not cost its console the port.
- **The default, and not the old port on the new host.** A run that changes how the console is served gives it the
  address the documentation names, as one that changes between public and loopback does. Either address flag still
  wins, and naming one still resets the other.
- **The order stays.** The addresses are final before the preflight, so it asks for the new one, on its new host even
  where only the host changes, and not for the port left behind. The address and the proxy setting reach the file in
  the one locked save.
- **A line after the save names the new address,** because a proxy, a firewall rule or a bookmark can point at the old
  one. The old one is named by its port, and only where it is an address the bridge would bind: the file it comes from
  has passed no check, and a number past the last port may be something pasted there.
- **One refusal, before anything is written:** the console's default is on the port of the address the API keeps. The
  port checks take the two one after the other and pass both, and the bridge may then not start. It is asked only where
  this rule chose the console's address, since an API and a console on two addresses may share a port on purpose.
  `--skip-doctor` doesn't skip it, and a run that names both addresses goes through. It holds for an install whose file
  names no console address as well.
- **The proxy setting's variable is asked on the way back to the bridge's own TLS.** It wins over the file at each
  start. Where it says a proxy, the console still answers plain HTTP after the rewrite, so it keeps its address and
  doesn't get the one that other machines reach. Where the file names no address, it gets the one for a proxy.
- **The notice asks three settings and looks no name up:** public, the proxy setting, and an `adminAddress` that the
  rule for a loopback install's console would refuse. Its words are fixed and hold no value of the file.
- **It is a line and never a refusal.** A proxy on another machine or in a container needs such an address. No exit code
  changes. `serve --validate-config`, which an update asks before it installs, succeeds as before and says nothing of
  it. A managed bridge's doctors leave the line out, as they leave out install-layout.

### Left as it is

- The API's address, both ways. On the way back to the bridge's own TLS, Let's Encrypt needs the API on port 443. init
  refuses another port as it did, and the guide now says to name both addresses there.
- No update and no start changes a saved file. A bridge that is set up so already gets the notice.
- An install whose console already was on its new kind's default, and on the same port as an API at another address, is
  refused by the port rule too. Naming both goes through.
- Whoever chose such an address on purpose reads one line at each start. No setting silences it.

### Tests

19 new tests with 97 cases, through the real init, serve and both doctors. Before the fix 41 of the first 72 cases were red.
The other 31 hold what has to stay, or that nothing is said. One of them could not be red: it holds the port where only
the host changes, and the preflight finds a port held on 127.0.0.1 whichever address it asks for. So a Linux case holds
the port on another address of the machine, and that one was red.

Six cases came with the fix: a number past the last port as the old address (2), a console that already was on its new
kind's default (2), the notice asked of settings that no bridge loads, and the place of the line in the doctor's
report. No older test changed. The two public defaults are variables now, so that a test can point one at a port it
holds and none depends on the real 7789.

### Controls

Seventeen, each one change to the fix as committed, given to `go test` as an overlay, so the tree was never written.
Each ran over all of the change's cases of its package, with the red ones written down by name first. Red were exactly
those:

- the condition left out: 24 cases;
- the comparison moved into the early return: 25, the four that hold the API's address among them;
- public not asked: the loopback rewrite with the stray flag;
- the loopback rule replaced by a comparison with 127.0.0.1: 9, `localhost`, `127.0.0.2` and `::1` for init, serve and
  the doctors;
- the refusal left out: 6, and skipped with `--skip-doctor`: 4 of them;
- the doctors not wired: 6; serve not wired: 7; init not wired: 6;
- the old port printed whatever its number: 2;
- a line for an address that stays the same: 2;
- the preflight asked for the old address: the Linux case;
- the notice for a bridge in loopback mode: 1;
- a managed bridge's doctors not left out: 1 in `cmd/bridge` and 1 in `internal/doctor`;
- the doctors' line said twice: 5; the line in init's preflight as well: 12.

### After the review

The variable, the file that names no console address, the words of the line after the save (the new address counts from
the bridge's next start, not from the save) and the guide, which now says to leave out `--yes`, are from the review of
the first version. Four more controls: the variable not asked (2 cases red), asked on the way to a proxy as well (1),
the refusal decided by the old address (2), and the variable not asked where the file names no address (2).

### Checks

These are of the first version, before the review. The real program, on Linux, in a folder of its own: a first install with the bridge's own TLS, a rewrite with a proxy
and one back. Each saved the address its kind gets, and each rewrite named the new one once. With the API on another
port than 443, init refused the way back until both addresses were named, and with the API on 7789 as well, the file
unchanged each time. With the console on `0.0.0.0:9000` behind a proxy, init that writes the file, init that keeps it
and `bridge doctor` each said the notice once.

On go1.27.5, linux/amd64, with the release tags and `-race`, each test once: `internal/config` (385 tests),
`internal/doctor` (216; five cases skip, for want of root or of sox), `internal/admin` (1,609; seven cases skip, for
want of a volume that folds case or Unicode forms) and `cmd/bridge` (2,164; nine skip, for want of root, of such a
volume or of ports handed out in order, and one that only CI asks). `cmd/bridge` ran in three sessions of six processes
and `internal/admin` in four processes, since one process no longer ends in time on four cores. The new tests ran
twenty times over. No failure and no race. gofmt, `go vet ./...`, `go vet` of `internal` and `cmd` for Windows and of
the two changed packages for macOS, and `make docs-check` are clean. `make build-all` builds its six targets.

### Not verified

Nothing was run on Windows or macOS, and no real proxy stood in front of a console. `make test`, which is the whole
suite, was not run.
