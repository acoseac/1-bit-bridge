// Package listenlock holds the bridge, and every program it starts, to the TCP
// ports that whoever starts it names in BRIDGE_TCP_LISTEN_PORTS (20007,21007,
// or none for no TCP port at all). It is hardening for a host that several
// services share, and the kernel does the holding: Hold, the first statement
// of main, has Landlock (its network rules, Linux 6.7) refuse this process any
// other TCP port to bind, and executes the program once more, as the same
// process with the same arguments, because the rule holds for one thread and
// what comes of it, and a Go program has several before main begins. That
// second execution finds BRIDGE_TCP_LISTEN_LOCKED=1 beside the ports, proves
// before anything else of the bridge runs that neither a plain TCP socket nor
// an MPTCP one gets a port nobody named, and takes both names out of its
// environment. A bridge that is to be held and can't be doesn't start; one that
// is told nothing runs as if this package weren't there. The proof shows that
// the process is held, not that the ports are these and no others: the mark is
// taken to come from the first execution, since whoever sets a service's
// environment decides on its ports anyway. Binding a TCP port is all that is
// held. Files, connections out, UDP and unix sockets are as they were.
package listenlock
