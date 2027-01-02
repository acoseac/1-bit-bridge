//go:build !linux

package listenlock

import (
	"context"
	"net"
	"os"
	"testing"
)

// holdAs is Hold. There is no other kernel to take here.
func holdAs(string) { Hold() }

// reportOn is what this system tells of a process without more ado.
func reportOn(o orders) report {
	return report{Pid: os.Getpid(), Args: os.Args, Env: os.Environ(), Saw: lookAround(o)}
}

// lookAround binds one TCP port that the system chooses.
func lookAround(orders) sight {
	var config net.ListenConfig
	config.SetMultipathTCP(false)
	listener, err := config.Listen(context.Background(), "tcp4", "127.0.0.1:0")
	if err != nil {
		return sight{"tcp 127.0.0.1:0": err.Error()}
	}
	listener.Close()
	return sight{"tcp 127.0.0.1:0": bound}
}

// TestOnlyLinuxHoldsABridge: told to hold itself, a bridge doesn't start on
// another system, with the mark or without.
func TestOnlyLinuxHoldsABridge(t *testing.T) {
	for _, ports := range []string{"20007,21007", "20007", noPort} {
		for _, mark := range [][]string{nil, {lockedVar + "=1"}} {
			start(t, launch{env: append([]string{portsVar + "=" + ports}, mark...)}).
				refused(t, 1, "only Linux", "6.7 or newer")
		}
	}
}
