## 2026-12-28 — B1820: a media server announces the address its host has now

An owner switches the DLNA media server on and leaves its listener on every address. The bridge starts on one address and
later has another: the router gave it one, the machine moved to another network, or a self-assigned 169.254 address gave
way to a real one. The library answered on the new address within a second or two. The announcements went on naming the
old one, in every NOTIFY and in every answer to a search, until the bridge was restarted, so a player that searched found
a library it could not open. The rule is the first one in `.claude/rules/dlna-upnp.md`, and the reasoning in its long
form, `ops/History-rules-dlna-upnp.md`.

### On 2fda7e57, which this builds on

- `startDLNAIfEnabled` gathered the endpoints once and `registerSSDP` handed them over once. The HTTP listener judged each
  connection by the host's current addresses (B48), so only the announcements stayed behind.
- `SSDPHandle.Update` could do the rest already. The OpenHome player's surface has followed its host through it since B470.

### Settled

- **The wiring reads the host and the server announces it.** The wiring gives the server a function, for a wildcard bind
  alone. A listener pinned to one address is given none and starts no poll: it follows no other lease.
- **One reading, by the functions the start uses.** The interfaces are listed once and the addresses of each read once, and
  the start's own gathering runs over that reading, so the interface picked and the address announced cannot disagree. The
  note that a public address is left out is still said once a start.
- **A reading that failed is not an empty host.** It leaves the last set announced. A host read successfully and found
  without an address has its announcement withdrawn and keeps its registration, so the next address is announced.
- **Every good reading goes to `Update`, an unchanged one too.** It keeps what is unchanged without a datagram, and that is
  how an endpoint whose sockets did not open is tried again, one the start could not open included. Until now such an
  adapter stayed silent until a restart. A comparison of our own beside it would have been a second answer to one question.
- **A failed byebye is no warning.** The address it is sent from is often gone, and the new set is active all the same.
- **One context for the registration and the poll.** Cancelling the poll alone would not stop an `Update` under way, which
  takes only the deadline of its argument: it would announce the new address after the stop had begun. A stop cancels the
  one context, waits for the poll and then withdraws.
- **Thirty seconds.** The repeats come every 14 minutes and a player keeps an entry for 30. One listing of the interfaces is
  cheap, and the OpenHome surface makes one every five seconds.

### Tests

Ten in `cmd/bridge/dlna_address_change_test.go`, through the real wiring on a stand-in host that changes while the server
runs, and five in `internal/dlna/server_address_change_test.go`. A test asks for each reading and waits until it is done;
none waits for the clock. Before the fix eight of the ten failed, since nothing was sent or said, and so did the two of
the five that were there then. The other two of the ten, the unchanged host and the pinned listener, assert silence and
could not.

Each of these was made alone, and turned the case named for it red:

| change | what the test then said |
|---|---|
| the start's endpoints in place of the fresh ones | the move: nothing sent |
| no `Update` for an empty set | empty and back: no byebye |
| a failed listing read as empty | the failed readings: a byebye for the address still held |
| no further try after an endpoint did not open | the retry: the new address never announced |
| the warning at every failure | the retry: two warnings, want one |
| the function given to a pinned listener | the pinned listener: its host is read again |
| the registration on the start's context, which the stop does not cancel | the stop: the new address announced during it |

Dropping the wait for the poll from the stop left every test green at first. `TestAStopDuringAReadingLeavesItUnused` holds
it since.

The clock's own branch was run once outside the tree, with the interval shortened to 50 ms: it drove the readings, and a
stop ended them.

### Left as it was

- A bridge that starts with no usable network keeps the media server off until a restart.
- The bridge's own search for players is not touched.

### Not verified

A real lease change on a live network, and multicast delivery on macOS and Windows. The tests stand in for the host's
interfaces and for the multicast sockets.
