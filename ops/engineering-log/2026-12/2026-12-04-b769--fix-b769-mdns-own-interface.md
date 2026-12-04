## 2026-12-04 — B769: the mDNS responder answers only the multicast questions arriving on its interface (Linux)

Branch `fix/b769-mdns-own-interface`, from main 5294c3bb, one commit past 1b33ac26 that touches
neither `internal/mdns` nor the rules cited here, so every line cited at 1b33ac26 is the same at
5294c3bb. Commits: ed8100d6 (the responder, its listeners, their tests, and `wire.md`'s quoted
trace) and the commit that adds this record, the rules line beside SSDP's listener in
`.claude/rules/dlna-upnp.md` and its long form in `ops/History-rules-dlna-upnp.md`.

### The defect

Backlog B769, low, bridge 0.2.5. The responder was hashicorp/mdns v1.0.7's server: `rebuildLocked`
built it with `hcmdns.NewServer(&hcmdns.Config{Zone: svc, Iface: adv.iface})`
(`internal/mdns/mdns.go` 307-313; the `server` field at 62). `NewServer` opens both listeners
itself, `net.ListenMulticastUDP` for udp4 and udp6 with `Iface` (the module's `server.go` 65-96),
with no hook on the sockets, and each binds the wildcard address and port 5353. On Linux the
default `IP_MULTICAST_ALL = 1` then hands such a socket the group's datagrams from every
interface where any socket on the host joined the group (avahi joins every interface; so can
docker0, a tunnel, `lo`, or another responder), and the server answered each question it read
(`recv`, `server.go` 116-131; `sendResponse`, 281-299) with its pinned interface's records.
SSDP's listener had the same defect, fixed in B71 (`listenSSDP`).

Replayed once at the base on this host, before any production change, in a test file that was
not committed: an Advertiser pinned to the loopback interface through `advertiseInternal` with a
unique instance name; a helper socket joined to 224.0.0.251 on the LAN interface the bridge picks;
a QU question for the instance's SRV record sent out of that interface at TTL 0 from a socket of
its own. The base answered it, with the instance's SRV record, as it answered the same question
asked on the loopback interface.

### The change

`internal/mdns/responder.go` is the bridge's own responder, written here. hashicorp/mdns stays a
dependency for the zone alone (`NewMDNSService`, whose `Records` answers each question), and
nothing about the records changed. It answers as v1.0.7's server did: a packet that does not
unpack, or carries a nonzero opcode, a nonzero response code or the TC bit, gets nothing; the
records of the questions whose class carries the unicast-response bit go in one message under the
query's ID, the others' in one under ID 0, each a response, authoritative and compressed, sent to
the querier's address from the listener that read the query (v1.0.7's `sendResponse` ignored its
`unicast` argument, and sending multicast answers, RFC 6762 §6, stays out of scope); a message with
no records is not sent. An answer that fails to pack or send is one Warn for the query, "mdns: a
query was not answered", with the error: the over-long instance of #1046 left the library's
`[ERR] mdns: Failed to handle query` line as its one trace, which `wire.md`'s instance bullet now
quotes beside the Warn. A foreign packet is logged nowhere. The responder starts when one family's
listener opens, says of a family that does not, once a build, at Info, and fails as `NewServer`
did when neither opens. Its close closes both listeners and returns once both read loops have
ended; a loop ends on a closed socket and reads again after any other error, as `recv` did.

`listenMDNS` opens each listener, after `listenSSDP`'s pattern. On Linux (`listen_linux.go`) a
pinned IPv4 listener sets `IP_MULTICAST_ALL = 0` in the `ListenConfig`'s Control, before the bind,
then joins through x/net's `JoinGroup`. IPv6 is confined another way: Linux's delivery check
for IPv6 (`inet6_mc_check`, upstream `net/ipv6/mcast.c`; this host holds kernel headers only)
matches a socket's membership by the group alone and reads `IPV6_MULTICAST_ALL` wherever no
membership of the socket is of the datagram's group, a socket that joined another group
included, so the option would confine nothing on a listener that joined the group. A pinned IPv6
listener asks instead for each datagram's arrival interface and destination
(`SetControlMessage(ipv6.FlagInterface|ipv6.FlagDst, true)`), records whether the kernel granted
it, and only then does its read drop a datagram to a multicast destination that arrived on
another interface, or whose report is missing. Control (c) below shows the group-only match on
this host. A kernel that refuses the IPv4 option or the IPv6 report keeps the listener answering
as before, with one Warn naming the family and the interface; the option and the report are the
inner function's parameters (`listenMDNSWith`), so a test can refuse either. An unpinned listener
asks for neither. A unicast question to port 5353 still reaches one wildcard socket whatever
address of the host it was sent to, and is answered as before: the rules line and the docblocks
say "multicast questions arriving on the pinned interface". On other systems the listener is
`net.ListenMulticastUDP(family, iface, group)`, exactly what the library opened there.
`rebuildLocked` builds the responder where it built `NewServer`, with the same zone and
interface, on RFC 6762's groups and port, which the responder takes as parameters; the
build-then-swap order, the rebind loop, `advertisement`, `RecordsFor` and every TXT and name rule
are as they were. Every docblock of `mdns.go` that described the library's server or its
listeners now describes the responder; those about `NewMDNSService` and the zone are unchanged.

### The cases

Every new case runs on a group and port drawn at random (IPv4 in 239.255.71.0/24, IPv6 in
`ff02::b769:0/120`, a port in 20000 to 32767), so none answers or hears the real mDNS group, and
asks by a datagram sent at TTL (hop limit) 0 with loopback on, which the kernel loops back as one
arriving on the interface it was sent out of and transmits nowhere; the querier collects every
reply for a second. On every system, on the loopback interface (`responder_test.go`):
`TestEachQuestionIsAnsweredOnItsOwnPath` (one query with nonzero ID, a QU question for the
instance's TXT record and a QM one for the host's A record: two replies, the TXT alone under the
query's ID, the A alone under ID 0), `TestAQueryTheResponderMustIgnoreGetsNoAnswer` (a well-formed
query answered; a nonzero opcode, a nonzero response code, the TC bit and bytes that do not unpack
answered with nothing), `TestAnAnswerThatCannotPackIsAWarnForEachQuery` (a browse of a zone with a
64-byte instance: no reply, two queries, two Warns carrying `dns: bad rdata`) and
`TestCloseReturnsOnceEveryReadLoopHasEnded` (both loops held at their end through the responder's
`loopEnded` seam: close has not returned while they are held, and returns once they are let go).
On Linux (`responder_linux_test.go`): `TestAListenerIsConfinedToItsInterfaceOrSaysWhyNot`, six
rows of the inner function: a pinned IPv4 listener reads `IP_MULTICAST_ALL = 0`, an unpinned one
1, and one whose option the seam refuses 1, with one Warn naming the family and the interface,
answering a looped-back question; a pinned IPv6 listener checks arrivals, an unpinned one does
not, and one whose report the seam refuses does not, with one Warn, answering.
`TestAResponderAnswersOnlyTheMulticastQuestionsArrivingOnItsInterface`, per family: two
responders on one group, joined on the loopback interface and on the LAN interface the bridge
picks (`dlna.PickLANEligibleInterface`), each with an instance of its own; each question is
answered by its own interface's responder alone. Linux sends no IPv6 multicast out of the
loopback interface (`sendto: network is unreachable`, measured here), so the IPv6 half asks on the
LAN interface alone, and the responder joined on the loopback interface must stay silent to it;
IPv6's rows of the confinement case are pinned to the LAN interface for the same reason. The LAN
interface's joins send a membership report onto its network, as internal/dlna's SSDP tests' do. A
case whose host has no LAN interface, or none holding the family's address (IPv6's link-local),
skips saying so. The existing live tests on the real group are unchanged.

### Controls

Each on ed8100d6, an exact-once edit restored from memory, predicted in writing before it ran.
(a) `multicastAllOff` made a no-op: `TestAListenerIsConfinedToItsInterfaceOrSaysWhyNot/IPv4,_pinned`
went red (`IP_MULTICAST_ALL is 1`), and
`TestAResponderAnswersOnlyTheMulticastQuestionsArrivingOnItsInterface/udp4` red both ways (the
question asked on each interface answered by both responders); every other case green. (b) The
unicast-response bit ignored, every record in one message under ID 0:
`TestEachQuestionIsAnsweredOnItsOwnPath` red (one reply under ID 0 carrying both records); every
other case green. (c) The IPv6 interface check removed (a datagram dropped only when its report
is missing): `TestAResponderAnswersOnlyTheMulticastQuestionsArrivingOnItsInterface/udp6` red (the
LAN's question answered by both responders); every other case green. The tree was clean after
the three.

### Runs

At ed8100d6, with the Makefile's tags and `TMPDIR` under `.tmp/`: `go test -v -count=3
./internal/mdns`, ok in 51.1 s, 204 PASS lines (68 a run) and none skipped, among them
`TestAClientResolvesTheASCIINameThroughTheBridgesResponder`, `TestRebindIgnoresAddressesOffThePinnedInterface`
and `TestRebindFollowsTheInterfaceSource` three times each, on the real group through the new
responder. `go test -v ./cmd/bridge -run 'MDNS|Mdns|mdns|^TestServeOnAHostWhoseNameIsNotASCII$'`
once, ok: eight PASS lines and one skip, `TestServeOnAHostWhoseNameIsNotASCII`'s live query of the
responder, which only CI asks ("only CI asks the responder: on a developer's LAN it would show
nearby phones a bridge that exists only for this run"); its rows that start serve with mDNS on and
off passed. `go vet` with the tags on `./internal/mdns` for linux, darwin and windows, clean, and
`make fmt vet`, clean, rewriting nothing. `make docs-check`, and the source guards
(`TestEveryCitedTestNameExists`, `TestNoDocblockNamesAnotherDeclaration`), ran once this entry was
final.

### Round 2

Commits: 54c226fa (the tests and `listen_linux.go`'s comment) and the commit that adds this
section, the corrections above, the long form's and the rules line at `dlna-upnp.md` 1068's.
Production is unchanged but for that comment.

**A start that fails is a failure.** `startTestResponder` turned any error of `startResponder`
into a skip, so a refusal row whose listener stopped opening ("IPv4, the kernel refuses the
option", "IPv6, the kernel refuses the arrival report") would have ended as SKIP with CI green, as
would the behaviour case, and the close test skipped where it saw fewer than two listeners.
Whether the host can run a case is now asked first and apart from the responder: `joinsAt` joins
a plain socket (`net.ListenMulticastUDP`) to each group on the interface, kept until the test
ends, and skips with its error where one does not join. The Windows skip, `loopbackInterface`,
`lanForTest` and the send in `ask` are as they were. After it, a responder that does not start, or
opens fewer listeners than groups, fails the case by name, and the close test's own skip is gone.

**The unpack row can see an ignored error.** The three bytes of "bytes that do not unpack" decode
to no question, so an `answer` that ignored `Unpack`'s error sent nothing either. The row "an
answerable question before one cut short" packs the browse question and a second one, and drops
the last byte of the second's class: miekg/dns v1.1.73 returns "bad question qclass" there
(`msg.go` 1140-1143) with the first question already decoded (841-853), which the fixture checks
before the rows run (a packet that ends right after a question's name unpacks with no error,
1130-1131). The rows run as subtests.

**The nil arrival report is reached.** No read of a listener whose kernel granted the report
returns a nil control message, so `listener.read`'s drop of one was never run, and without it that
read panics at `cm.Dst`. `TestAnArrivalTheKernelDidNotReportIsNotAnswered` opens a pinned IPv6
listener on the LAN interface through `listenMDNSWith`, with an arrivals seam that says the report
was granted without asking for it, asks the browse question on that interface, and reads the
listener itself: the question's bytes, no error and no sender.

**Each read loop on a gate of its own.** One channel let both read loops go together, so a
`close` that waited for one passed. Each loop now takes a gate in the order it reaches
`loopEnded`; once both are held the first is let go, and once it is back from its gate `close` must
not return for 500 ms; then the second is let go, and `close` returns. Both gates are let go again,
idempotently, as the test ends.

**The records.** IPv6's delivery reads `IPV6_MULTICAST_ALL` wherever none of the socket's
memberships is of the datagram's group, not only for a socket that holds none: corrected in
`listen_linux.go`'s comment, the long form and this entry. Two outgoing settings differ from
`net.ListenMulticastUDP`'s, which turned multicast loopback off on every listener and, on a pinned
one, set its outgoing multicast interface (Go 1.27.3 `net/udpsock_posix.go` 267-294): the Linux
listeners join the group and leave both at the kernel's defaults. Neither changes anything, since
the responder writes only unicast answers, to the querier's address; the long form said an
unpinned listener keeps the options it always had, and now says this. The rebind tests' runs by
name were Linux's; CI runs them on macOS without `-v`, where a skip would not show, which the line
at `dlna-upnp.md` 1068 now says. `answer` returns after a first message that fails to pack or
send, without sending the second, as v1.0.7's `handleQuery` did (`server.go` 238-241): kept, and
said in the long form.

**Controls**, each on 54c226fa, an exact-once edit, predicted in writing before it ran, the tree
clean before and after. A, `listenMDNSWith` returning the refusal as its error (`return l,
refused`): "IPv4, the kernel refuses the option" and "IPv6, the kernel refuses the arrival report"
failed by `startTestResponder`'s "the responder did not start", neither skipped, and every other
case passed. B, `answer` going on with what `Unpack` decoded despite its error: "an answerable
question before one cut short" failed (1 reply, want 0); the other five rows and every other case
passed. C, `cm == nil ||` deleted: `TestAnArrivalTheKernelDidNotReportIsNotAnswered`, run alone,
failed by a nil pointer dereference in `listener.read`, a panic and not a reply; the rest of the
package, run apart, passed. D, the WaitGroup counted once before the loop that starts the read
loops, so `close` returns once either has ended: `TestCloseReturnsOnceEveryReadLoopHasEnded`, run
alone, failed ("close returned while a read loop was still held at its end"), and the
`sync: negative WaitGroup counter` panic its prediction gave that run did not come. Its prediction
for the rest of the package, all green, missed: the first test that closes an Advertiser,
`TestAHostWithNoNameIsAnsweredForByANameOfItsOwn`, panicked (`sync: negative WaitGroup counter`),
the production responder holding a listener per family; the single-group responder tests, run
apart under D, passed.

**Runs** at 54c226fa, with the tags, `TMPDIR` under `.tmp/` and `GOTMPDIR` unset: `go test -v
-count=3 ./internal/mdns`, ok in 58.6 s, 225 PASS lines and none skipped, each refusal row, the
three new or changed cases and `TestAClientResolvesTheASCIINameThroughTheBridgesResponder` and the
two rebind cases three times each; `go test -race -count=1 ./internal/mdns`, ok, 75 PASS lines, no
race; `go vet` on `./internal/mdns` for linux, darwin and windows, clean. `make fmt vet`, `make
docs-check` and the source guards ran with this section in place.

### Round 3

Commits: f6211415 (the two cases) and the commit that adds this section. Production is unchanged.

**A partial start fails the close test by name.** `startTestResponder` registers the responder's
close as a cleanup before it fails a start that opened fewer listeners than groups, and the close
test registered its gates' releases only once it had returned. So a start that opened one listener
of two failed, its cleanup's `close` waited on the read loop it had opened, held at its gate, and
the package ended at `go test`'s timeout as a goroutine dump, the named failure kept only by `-v`.
The gates now hold nothing until their releases are registered (`armed`), so such a start's
cleanup ends its loop and the case fails by name; the releases still run before the cleanup's
close.

**The responder's own IPv6 membership.** `joinsAt` keeps each probe's membership until the test
ends, and a responder socket that holds no membership of the group still takes the group's
datagrams on that interface by `IPV6_MULTICAST_ALL`'s default, so a responder that left out its own
join passed the live browse. Both pinned IPv6 rows of
`TestAListenerIsConfinedToItsInterfaceOrSaysWhyNot`, "IPv6, pinned" and "IPv6, the kernel refuses
the arrival report" (whose listener reads no arrivals but must still join), now leave the group on
the responder's own socket as the case ends, a cleanup registered as the responder starts, so it
runs after the browse and before the socket's close: leaving a group the socket never joined
fails ("cannot assign requested address").

**Red first and the controls**, each predicted in writing, the tree committed and clean before and
after each. On 01014a85 unmodified, both refusal rows and the close test passed by name. E, the
close test's responder given a `listen` that refuses IPv6 and opens IPv4 through `listenMDNS`: at
01014a85, the case run alone under `-timeout 60s` logged its Fatalf ("the responder opened 1
listeners for 2 groups that plain sockets join") and ended 60.1 s in with "panic: test timed out
after 1m0s", no `--- FAIL` line, its stack in the cleanup's `close`; at f6211415 the same edit
failed the case by name with that message in under a second. F, the responder's own IPv6
`JoinGroup` skipped in `listen_linux.go`: at 01014a85 every case passed (75 PASS lines), both
pinned IPv6 browses included, the probe's membership masking the missing join; at f6211415 "IPv6,
pinned" and "IPv6, the kernel refuses the arrival report" failed by the leave's own message, their
browses still answered, and every other case passed (72 PASS lines). The tree was restored and
clean before the runs below.

**Runs** at f6211415, with the tags, `TMPDIR` under `.tmp/` and `GOTMPDIR` unset: `go test -v
-count=3 ./internal/mdns`, ok in 58.6 s, 225 PASS lines and none skipped, each refusal row, "IPv6,
pinned" and the close test three times each; `go test -race -count=1 ./internal/mdns`, ok, 75 PASS
lines, no race; `go vet` on `./internal/mdns` for linux, darwin and windows, clean. `make fmt vet`,
`make docs-check` and the source guards ran with this section in place.
