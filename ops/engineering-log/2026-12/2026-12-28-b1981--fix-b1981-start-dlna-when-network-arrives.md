## 2026-12-28 — B1981: the media server starts when the network arrives after the bridge

An owner switches the DLNA media server on. The computer boots, and the bridge starts before Wi-Fi or the router has
given it an address. The start of the media server found no usable interface, wrote "DLNA disabled" and was over,
because serve made it once. A minute later the network was there, the console worked, Settings said that the server
was on, and no player saw the library until the bridge was restarted. With `dlna.discovery.enabled` the phone got no
list of players either. The rule is a line in `.claude/rules/dlna-upnp.md`, and the reasoning in its long form,
`ops/History-rules-dlna-upnp.md`.

### On 5bc19778, which this builds on

- `startDLNAIfEnabled` answered with a bool, so "not allowed" and "not yet" looked the same to serve.
- B1820 had the server that runs follow its host. It needs a server that runs.
- The teardown kept the server and the search of the start, so one that came later would never have been stopped.

### Settled

- **One function decides, at every attempt.** It answers running, off, no network yet or did not start. A second look
  at the interfaces beside it would have to know its rules: a host with an IPv6 address alone has an interface and
  still no address to announce, and only the function knows that.
- **What the gate refuses is final.** Public mode and a hosted tenant serve no media over DLNA, so no wait begins for
  them.
- **A miss may repeat without a limit, a failed start ten times in a run.** An address that has just appeared can
  refuse a bind for a moment (Windows shows one before it can be used), and that must not cost the server for the
  whole run. A port that another program holds must not be tried for ever.
- **A named private address is waited for.** Only a named public one was looked for on the interfaces until now. With
  another adapter up, a bind to one that is not there yet would fail ten times and end the tries.
- **A line for a new reason, none for the same one.** The reason is the way out an attempt took, not the text of its
  error. A network that goes back and forth between two reasons writes a line at each change, and one that goes again
  after a failed start writes its own again.
- **One function for what follows a start,** whichever attempt made it: the hosts an OpenHome Insert may name, the
  console's artwork, the search for players, then the health flags.
- **The health flag is read once a response, and set last.** It decides four features, and a server may start between
  two of them. Set before the search, it showed three of the four for a moment.
- **An imported track that nothing here can play is not listed.** The import looks for its network once, so a late
  server has no proxy for the tracks an earlier run imported, and a player told to play one got a 404. One with a file
  of its own at its path stays listed. The same holds for the tracks an import left behind when it was switched off.
- **The server lives on serve's context, the wait on one of its own.** The teardown ends the wait, joins the
  goroutine, and reads only then who owns the server and the search. An attempt under way may finish, and the time to
  say goodbye begins after it.
- **The bind has a limit.** A host name in `dlna.listenAddress` is looked up, and nothing of ours bounded that. Eight
  seconds leave Go's resolver, which gives a name server five, time to ask the next one.
- **A failed start closes its own listener.** `Shutdown` closes only one that `Serve` has taken. When the registration
  failed first, the port stayed taken for the next attempt.

### Tests

Eleven in `cmd/bridge/dlna_late_network_test.go` run the real serve on a stand-in host whose network comes later, and
one in `internal/api/health_late_dlna_test.go` has the server start inside a health response. A test asks for each
attempt and waits until everything that follows it is done; none waits for the clock. Before the fix ten of the eleven
failed, and the one in `internal/api`. The other, a bridge that may serve no media, asserts that nothing is tried and
could not fail.

Each of these was made alone, and turned the case named for it red:

| change | what the test then said |
|---|---|
| no eligible interface is final | the cold start: serve does not try again |
| no URL to dial is final | the cold start: no further attempt is made |
| the teardown stops the first attempt's server | the late stop: one listener still open |
| the OpenHome hosts left out of a late start | the player: an Insert on the second address is refused |
| the console's artwork left out of a late start | the player: an entry without a cover address |
| the named private address not looked for | the named address: a bind is tried |
| the search stopped by a defer of its own | the late stop, and the stop during an attempt: started once, stopped never |
| the search's snapshotter left out | the search: `rendererDiscovery` missing |
| the flag read at each feature | the health response: two of the four features |
| what the gate refuses is tried again | never again: a wait began |
| no limit for failed starts | ten times: serve still tries |
| a line at every miss | the quiet wait: a line too many |
| the goroutine not joined | the stop during an attempt: no goodbye |
| the owner read before the join | the stop during an attempt: one listener still open |
| the time for the goodbye begun before the join | the stop during an attempt: announced, never withdrawn |
| a start that the stop cut short counted as failed | the stop during an attempt: "did not start" |
| the features set although serve had ended | the stop during an attempt: the search was started |
| a failed start's listener left to `Shutdown` | ten times: one listener still open |
| the health flag set before the search | the search: three of the four features as it starts |
| the reason of the last miss kept over a failed start | ten times: a line too few |
| an imported track listed without a proxy | what it can play: a track too many |
| every imported track left out without a proxy | what it can play: the one with a file is missing |

The one for a start that the stop cut short left every test green at first. The stop's test has a row for it since, in
which the attempt fails once serve has been stopped.

### Left as it was

- The import from other media servers is still set up once, at the start.
- Search clients are not opened for an adapter that appears while the server runs.
- Two bridges on one computer with one DLNA port: the second still does not get the port, after its ten attempts.
- A host name in `dlna.listenAddress` whose lookup fails counts as a failed start.

### Not verified

A real boot ahead of the network, a real DHCP lease, and multicast on macOS and Windows: the tests stand in for the
host's interfaces and for the multicast sockets. No test covers the bind's eight seconds, since a test may not replace
the process's resolver.
