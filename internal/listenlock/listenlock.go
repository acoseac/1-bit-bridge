package listenlock

import (
	"cmp"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
)

const (
	// portsVar names the TCP ports that may be bound, maxPorts of them at most,
	// or noPort.
	portsVar = "BRIDGE_TCP_LISTEN_PORTS"
	maxPorts = 16
	noPort   = "none"

	// lockedVar is the mark that the first round leaves for the second, and
	// locked its one value. Nobody else has a reason to set it.
	lockedVar = "BRIDGE_TCP_LISTEN_LOCKED"
	locked    = "1"

	leaveTheMark = "leave " + lockedVar + " to the bridge, which sets it itself"
)

// Hold holds this process, and every program it starts, to the TCP ports that
// BRIDGE_TCP_LISTEN_PORTS names, and returns at once where that isn't set. Where
// the process can't be held, Hold ends it, with one line on stderr and exit
// code 1.
//
// It has to be the first statement of main: whatever runs before it runs twice,
// and isn't held the first time.
func Hold() { hold(system) }

// hold is Hold on any kernel. Only a test has another one than the system.
func hold(k kernel) {
	if err := check(k); err != nil {
		fmt.Fprintf(os.Stderr, "bridge: %v\n", err)
		os.Exit(1)
	}
}

// check does the round that the two names ask for. It returns nil where the
// program may go on, and neither name is in its environment then, so that
// nothing it starts inherits one.
func check(k kernel) error {
	value, asked := os.LookupEnv(portsVar)
	mark, marked := os.LookupEnv(lockedVar)
	switch {
	case !asked && !marked:
		return nil
	case !asked:
		return os.Unsetenv(lockedVar) // alone, the mark means nothing
	}
	ports, ok := parse(value)
	if !ok {
		return refusal("its value can't be read", `name one to sixteen TCP ports from 1 to 65535, separated by commas, `+
			`each once and without spaces, signs or leading zeros (20007,21007), or "`+noPort+`" for no TCP port at all`)
	}
	if marked && mark != locked {
		return refusal(lockedVar+" beside it isn't "+locked, leaveTheMark)
	}
	if err := k.enforce(ports, marked); err != nil {
		return err
	}
	return cmp.Or(os.Unsetenv(portsVar), os.Unsetenv(lockedVar))
}

// parse reads the value of portsVar, and says whether it can be read.
func parse(value string) ([]uint16, bool) {
	if value == noPort {
		return nil, true
	}
	var ports []uint16
	for word := range strings.SplitSeq(value, ",") {
		port, err := strconv.ParseUint(word, 10, 16)
		// Written out again it is the same word, or it had leading zeros.
		if err != nil || port == 0 || strconv.FormatUint(port, 10) != word {
			return nil, false
		}
		if len(ports) == maxPorts || slices.Contains(ports, uint16(port)) {
			return nil, false
		}
		ports = append(ports, uint16(port))
	}
	return ports, true
}

// refusal is the one line that a bridge ends with instead of starting: what is
// wrong, and what to do. It never repeats the variable's value.
func refusal(wrong, todo string) error {
	return fmt.Errorf("%[1]s is set, but %[2]s: %[3]s, or start the bridge without %[1]s", portsVar, wrong, todo)
}
