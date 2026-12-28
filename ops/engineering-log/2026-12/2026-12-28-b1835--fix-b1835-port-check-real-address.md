## 2026-12-28 — B1835: the port check asks for the address the bridge will bind

`bridge doctor` and `bridge init` called a port free that the bridge could not bind afterwards. The rule is in
`.claude/rules/cli-serve.md`, after the entry on the ports that init is about to save, and the reasoning in its long
form, `ops/History-rules-cli-serve.md`.

### On 4e5e646c, which this builds on

The check tried the port on 127.0.0.1 and on ::1. The bridge binds the address in its settings, `:7788` as init writes
them.

- **On Linux** a program that holds the port on one other address leaves both of those free. With a listener on
  `127.0.0.2:N`, `bridge doctor` over settings that name `:N` said `[ok] port-api free (:N)` and ended with 0. Seven
  ways of running init, each for a bridge that would bind that port on every address, ended with 0 and asked for the
  service, six of them after they had written the settings and made a certificate.
- **On macOS and Windows** a program that listens on every address does it too, since both let 127.0.0.1 be bound beside
  such a listener. init then says "Done." and the bridge stops at `listen :7788`. That is how the fault was reported,
  and it was not tried here.

### Settled

- **One more try, on the address the settings name**, once neither of the two is held and at least one is free. It is
  the bind that serve makes, spelled as the settings spell it, so it hears what serve would.
- **"In use" goes through the two searches for the port's owner**, as it did from 127.0.0.1. A running bridge holds
  that address itself, and its own port stays ok.
- **Any other error is the old warning**, `:N not bindable`, with that error.
- **127.0.0.1 and ::1 are tried once.** Where the settings name one of them, its first answer counts. So `[::1]:N` on a
  computer without IPv6 is a warning, and not 127.0.0.1's "free".
- **A host name is not tried**, because a check must not wait on a lookup. The port is always the number that is graded,
  never the one in the address.
- **No wildcard in place of an address that names one.** The console is on 127.0.0.1, and a program with its port on
  another address is not in its way. The comment over `checkPort` gave that as the reason to try loopback alone for both
  ports. It now says why that was wrong for the API's.
- **On a rewrite the first pass asks where the run will write** (`addressARewriteBinds`). A rewrite can keep a number
  and change the host. The second pass could not ask, because it forgets the pid file and would refuse the bridge its
  own port.
- **The order is what it was.** A refusal still comes before the settings are saved, before a certificate is made and
  before a service is touched.

### What else is different

- An address in the settings that this computer does not have is a warning on its port's line. It was "free" before.
- Expected on macOS and Windows, from the code and not from a run: beside a running bridge `bridge doctor` says "bound
  by our own bridge (pid N)" for port-api, where it said "free (:7788)" for the same reason as the fault. A bridge that
  runs as another user on macOS gets the warning that the console's port already gets.
- Expected there as well: the new try can bring up the firewall's question a moment before the bridge's first start
  would.

### Known and left open

- A rewrite that swaps the two listeners' ports is still refused while the bridge runs.
- `adminLANAddress`'s own socket is not asked for, and neither is an address that is a host name.
- A second program hidden behind the bridge's own listener is not seen.
- A port can be taken between the check and the start.

### Tests

Thirteen new tests with 134 cases. Eleven were committed before the fix. `TestAddressARewriteBinds` pins a function that
came with it, and `TestAPortNothingHoldsIsFreeOnEveryAddress` was added last. After the review a row for a rewrite that
moves the console to another port joined the seven below, 136 cases with it, and the doctor's two passing cases ask for
the exact answer.

- **The commands, 26 cases, over a port held for real on 127.0.0.2.** Each case first shows that both loopback addresses
  bind beside the holder. On the base 9 were red: the seven of `TestInitRefusesAPortHeldOnAnotherAddress`, and the two
  of `TestDoctorReadsAPortHeldOnAnotherAddress` with another program on the port. The other 17 hold what has to stay:
  `--skip-doctor`, the bridge's own port, a rewrite onto 127.0.0.1, and a port that nothing holds.
- **The two port checks themselves, 97 cases.** They ran on a commit that only added the two fields, unused, and 71 were
  red. Among the 26 green ones are the three of `TestAPortHeldOnEveryAddressIsNotFree`. Its real listener on every
  address is seen on Linux without the fix. The pull request's macOS and Windows jobs run it.
- **Where the addresses come from, 9 cases**, on every platform. Of the five in
  `TestThePortChecksAreHandedTheAddressesTheBridgeBinds` three were red.
- **A port that nothing holds, 2 cases**, bound for real on every platform. The check binds the settings' address right
  after 127.0.0.1 and ::1. If one of its own binds stood in the way of the last on macOS or Windows, every setup there
  would be refused its own free port, and no older test would have shown it. On Linux it is green without the fix too.

36 calls of `checkPort` and `checkChosenPort` in nine older test files now pass an empty address, and one call of
`initPreflightDeps` passes two. What those tests expect is unchanged.

### Controls

Six, each one change to the committed tree and undone after it, with its red cases written down by name before it ran.
Each ran over all of `internal/doctor` and over the tests of `cmd/bridge` that are about init, the doctor, ports, the
menu or a rewrite.

- **No third try**: 67 cases of the package, and nine of the commands, the ones that were red on the base.
- **The third try only where both loopback tries failed**: those, six cases in which one of the two had failed or both
  had, and the older `TestPortCheck_NonAddrInUseErrorWarns`.
- **"In use" from the third try reported at once**: 30 cases of the two searches, and the five in which a command meets
  its own bridge.
- **The install's address kept on a rewrite**: the two that widen, the three that go back to 127.0.0.1, and three cases
  of `TestAddressARewriteBinds`.
- **The wildcard tried for every address**: 23 cases of the package, and the three that go back to 127.0.0.1.
- **The second pass without the final addresses**: the rewrite that moves the API to another port. Without the final
  console address alone, the row added after the review: init saved the settings.

The predicted cases were red each time, and no other, but for one thing in the first run of the first control:
`TestStandInTestsHoldWhenTheStandInIsThisProcess` was red as well. It runs every test that records a stand-in pid once
more in a child process, so the cases of the two searches are among them. It was added to the predictions of the first
three controls, with its child's own red cases, and the first control ran again.

The test added last has a control of its own, over `internal/doctor` alone. With each try's listener left open its two
cases are red, and so is the 127.0.0.1 row of `TestAPortHeldOnOneOtherAddressIsNotFree`, which shows the two loopback
addresses free by the same tries. The first, second, third and fifth control ran again with that test in place, and
their red cases were the same ones.

### Checks

The real program, on Linux, with a port held on 127.0.0.2 by another process:

- a first `bridge init` over it ended with 1, on `[FAIL] port-api :N in use`, and left no file;
- with the port free, init and `bridge doctor` ended with 0;
- with the port held again, `bridge doctor` ended with 1 on that line, and so did init over the settings it had made,
  which stayed as they were;
- `bridge init --yes --force` onto `127.0.0.1:N`, beside the other process, ended with 0.

On go1.27.5, linux/amd64, with the release tags and `-race`: all of `internal/doctor` (215 tests; 3 skip, for want of
root or of sox) and all of `cmd/bridge` (2,063; 9 skip, for want of root, of sox, of a volume that folds case or of
ports handed out in order). `cmd/bridge` ran in eight parts, four side by side, each test once. The new tests ran ten
times over. No failure and no race. `go vet ./...` is clean, and so are `go vet` of the two packages for macOS and
Windows, gofmt and `make docs-check`. `make build-all` builds its six targets.

Not run: anything on macOS or Windows, and `make test`. Of the other packages only the guards that read the whole tree
ran, and the tests that read `README.md` or use the doctor package.
