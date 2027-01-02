## 2027-01-02 — The bridge can be held to named TCP ports

Where several services share one Linux host, whoever runs them can now tell a bridge which TCP ports it may bind, in
`BRIDGE_TCP_LISTEN_PORTS`, and the kernel holds the bridge and every program it starts to them. A bridge that can't be held
doesn't start. One that is told nothing looks for two names in its environment and is otherwise as before.

### What changed

- `internal/listenlock` is new. `Hold` has Landlock (its network rules, version 4, Linux 6.7) refuse every other TCP port, and
  executes the program once more under the same process id. That second execution proves the lock and goes on.
- `listenlock.Hold()` is the first statement of `main()`. Nothing else of `cmd/bridge` changed.
- `docs/docker.md` names the variable, what it needs, and that a bridge that can't be held doesn't start.

### Six things that are easy to get wrong

- **The lock holds one thread.** A Go program has several before `main` begins. The goroutine is locked to its thread before
  the first call, and the program is executed from that thread, so that all there is afterwards comes of it.
- **The mark of the first round is no proof.** Anybody can write both names into a service's settings. The second round asks the
  kernel for any port at all, and goes on only where it is refused with EACCES.
- **Go listens with MPTCP where the kernel has it, and Landlock's rule doesn't hold for that everywhere.** Under a rule for one
  port, measured on Linux 7.0 (Landlock's version 8), every other port was refused to a TCP socket and none to an MPTCP one. So
  such a socket has to be impossible to make or to bind, or the bridge doesn't start.
- **An error is not an answer.** A socket that can't be made for want of descriptors says nothing about MPTCP. Only ENOPROTOOPT
  and EPROTONOSUPPORT mean that there is none.
- **The kernel names a process after the path it is given.** `/proc/self/exe` would call every bridge `exe` in `ps`. The path is
  `argv[0]` where that is a path to the file that runs, also through a link of another name, and the file's own otherwise.
- **Whatever runs before `Hold` runs twice, and isn't held the first time.** That is Go's own start and the initialisers of 790
  packages. None of them listens, dials, starts a program or sets the environment. Some read: the working directory, the search
  path for one tool, random numbers, files under `/proc`, and debug switches in the environment. One writes: quic-go puts a line
  on stderr where `QUIC_GO_LOG_LEVEL` has a value it doesn't know, and a held bridge has that line twice.

### What a listener does whose port isn't named

Each gets EACCES and does what it did before for a bind that fails. Nothing was changed there.

- The API: serve ends with `listen <address>: … permission denied`, exit 1. The console does the same, with `admin server:`
  before it. `bindRefusalIsTheHosts` takes both for the host's trouble, so such a start doesn't count against a new version,
  unless the backup beside the program has file capabilities that the program lacks.
- The console's home-network socket: serve goes on. The console says that the port isn't permitted and advises one of 1024 or
  more, which doesn't help here.
- The DLNA server: a warning, and another try every 30 seconds, ten in all. Then it stays off until serve starts again.
- The track route for an MPD beside the bridge: tried once, on its first use. The failure is kept until serve starts again.
- The player's surface on the network: tried for each address at every look at the network, with one warning while the error
  stays the same.
- The built-in Tailscale node listens in a network of its own inside the process, which the kernel's rule doesn't see. This is
  read from our side of the code and wasn't measured.
- `bridge doctor`: a warning for each port that isn't named, `:<port> not bindable`, with a hint that speaks of ports below 1024.

### Measured

The real `bridge serve`, with the two ports of its settings named, answered on both, was `bridge` in `ps`, had exactly those two
TCP listeners, and ended with 0 on SIGTERM. With either of the two left out it ended with 1 and the address in its line. The
second execution adds about 15 ms to a start. The host had MPTCP on, so for these runs a filter on that one process answered the
question for an MPTCP socket as a host without it does. As the host was, the bridge ended with 1 and the line that says so.

The same on the real thing, without a filter: in a container with a network of its own and `net.mptcp.enabled=0` there (Linux
7.0, no capabilities, not root), the package's tests passed, and `bridge serve` held to its two ports ran and ended with 0 on
SIGTERM. With one of the two left out, with `none`, with an empty value and with the mark but no lock it ended with 1 and its line.

### Tests

The package's 14 tests on Linux start their own test binary as a service manager starts the bridge, and look at what that process
can do and what it was given: its threads, a child, its arguments, its name, its descriptors. Where MPTCP can be bound under the
lock no start passes the proof, so the test program then takes a kernel whose answer to that one question is "off". Which kernel
it takes is in the orders it reads, and only the tests have any. `TestTheShippedProgramAsksTheSystemAlone` holds the shipped
code to the real one. `TestMPTCPPastTheLockIsNoStart` asks the real one, and expects the refusal where the host has MPTCP on.

`TestTheThreadIsLockedUntilTheExecution` and `TestMainBeginsWithTheListenLock` read the source, since a lock on the wrong thread
can pass a run by luck, and a call in the wrong place shows nowhere else. `TestABadListOfPortsStopsTheProgramBeforeItsSettings`
builds and starts the real program.

Ten controls went red in the cases written down for each before the run: the thread not locked, no second execution, the mark
believed, a rule for port 0, the MPTCP question left out, EMFILE taken for "no MPTCP", the file's own path always, the two names
left in the environment, a bad value taken for none, and no call in `main`. After them a program broke each condition, operand
and statement of the package in turn. The first list showed five gaps, now closed. Of the last list of 157, 130 went red, 13
didn't build, and 14 change nothing that can be seen, such as the unused arguments of a system call.

### Limits

Binding a TCP port is all that is held. The proof shows that the process is held, not to which ports. A release from before this
one doesn't know the variable, so after a rollback to one the bridge runs without the lock.
