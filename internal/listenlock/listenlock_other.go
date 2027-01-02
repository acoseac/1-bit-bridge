//go:build !linux

package listenlock

// kernel is nothing here: no other system has such a lock.
type kernel struct{}

// system is the kernel this process runs on.
var system kernel

// enforce refuses, whatever is asked.
func (kernel) enforce([]uint16, bool) error {
	return refusal("only Linux can hold a program to its TCP ports", "run it on Linux 6.7 or newer")
}
