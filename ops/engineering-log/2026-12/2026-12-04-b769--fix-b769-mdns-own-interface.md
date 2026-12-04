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
matches a socket's membership by the group alone and reads `IPV6_MULTICAST_ALL` only for a socket
that holds none, so the option would confine nothing on a listener that joined. A pinned IPv6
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
