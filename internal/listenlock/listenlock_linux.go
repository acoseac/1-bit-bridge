package listenlock

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"
)

// What linux/landlock.h has and golang.org/x/sys doesn't.
const (
	// netABI is the first version of Landlock with a rule for a TCP port.
	netABI = 4
	// ruleNetPort is LANDLOCK_RULE_NET_PORT.
	ruleNetPort = 2
	// rulesetSize is how much of the ruleset's attributes the kernel is given:
	// the rights to files and to the network, which is all that Landlock's
	// fourth version knows.
	rulesetSize = 16
)

// netPort is struct landlock_net_port_attr.
type netPort struct{ access, port uint64 }

// kernel is every call the two rounds make.
type kernel struct {
	abi        func() (int, error)
	ruleset    func() (int, error)
	allow      func(ruleset int, port uint16) error
	noNewPrivs func() error
	restrict   func(ruleset int) error
	executable func() (string, error)
	exec       func(path string, args, env []string) error
	socket     func(domain, kind, proto int) (int, error)
	bind       func(fd int, address unix.Sockaddr) error
}

// system is the kernel this process runs on.
var system = kernel{
	abi: func() (int, error) {
		return result(unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION))
	},
	// The ruleset's descriptor is close-on-exec; the kernel makes it so.
	ruleset: func() (int, error) {
		attr := unix.LandlockRulesetAttr{Handled_access_net: unix.LANDLOCK_ACCESS_NET_BIND_TCP}
		return result(unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&attr)), rulesetSize, 0))
	},
	allow: func(ruleset int, port uint16) error {
		rule := netPort{access: unix.LANDLOCK_ACCESS_NET_BIND_TCP, port: uint64(port)}
		_, err := result(unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, uintptr(ruleset), ruleNetPort, uintptr(unsafe.Pointer(&rule)), 0, 0, 0))
		return err
	},
	noNewPrivs: func() error { return unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0) },
	restrict: func(ruleset int) error {
		_, err := result(unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, uintptr(ruleset), 0, 0))
		return err
	},
	executable: os.Executable,
	exec:       unix.Exec,
	socket:     unix.Socket,
	bind:       unix.Bind,
}

// result is what a raw system call came to.
func result(r, _ uintptr, errno unix.Errno) (int, error) {
	if errno != 0 {
		return -1, errno
	}
	return int(r), nil
}

// enforce does the second round where the first has left its mark, else the
// first.
func (k kernel) enforce(ports []uint16, marked bool) error {
	if marked {
		return k.prove()
	}
	return k.lock(ports)
}

// lock is the first round. It has the kernel refuse this thread, and whatever
// comes of it, every TCP port but these, and executes the program once more
// from it: every thread and every child of the second round comes of this one.
// It returns only where that fails.
func (k kernel) lock(ports []uint16) error {
	// For good. After a failure there is only a line left to print.
	runtime.LockOSThread()
	switch abi, err := k.abi(); {
	case errors.Is(err, unix.ENOSYS):
		return refusal("this kernel has no Landlock", "use Linux 6.7 or newer, built with Landlock")
	case errors.Is(err, unix.EOPNOTSUPP):
		return refusal("Landlock is off on this host", "add landlock to the kernel's lsm= list")
	case err != nil:
		return failed("landlock_create_ruleset", err)
	case abi < netABI:
		return refusal("this kernel's Landlock has no rule for a TCP port", "use Linux 6.7 or newer")
	}
	ruleset, err := k.ruleset()
	if err != nil {
		return failed("landlock_create_ruleset", err)
	}
	for _, port := range ports {
		if err := k.allow(ruleset, port); err != nil {
			return failed("landlock_add_rule", err)
		}
	}
	if err := k.noNewPrivs(); err != nil {
		return failed("prctl(PR_SET_NO_NEW_PRIVS)", err)
	}
	if err := k.restrict(ruleset); err != nil {
		return failed("landlock_restrict_self", err)
	}
	path, err := k.program()
	if err == nil {
		err = k.exec(path, os.Args, append(os.Environ(), lockedVar+"="+locked))
	}
	return refusal(fmt.Sprintf("the bridge can't start itself again (%v)", err), "see that it may execute its own program file")
}

// program is the path to execute. The kernel names the process after it, so it
// is the one the program was started by, a link's for instance, wherever
// argv[0] is a path to this same file, and the file's own otherwise. It is
// never /proc/self/exe, which would name the process exe. Where an update has
// put another file there since the start, that one runs, as it would after a
// restart, and it is held as well.
func (k kernel) program() (string, error) {
	self, err := k.executable()
	if err != nil || !strings.Contains(os.Args[0], "/") {
		return self, err
	}
	// A file that can't be looked at is no file, and the same as none.
	started, _ := os.Stat(os.Args[0])
	running, _ := os.Stat(self)
	if os.SameFile(started, running) {
		return os.Args[0], nil
	}
	return self, nil
}

// prove is the second round: it asks for any port at all, and goes on only
// where the kernel refuses that in the way it does for a program that is held.
func (k kernel) prove() error {
	switch made, err := k.bindAny(0); {
	case made && errors.Is(err, unix.EACCES): // held
	case err == nil:
		return refusal("any TCP port can be bound all the same", leaveTheMark)
	default:
		return unproven("TCP", err)
	}
	// Landlock's rule for a TCP port holds for an MPTCP socket on some kernels
	// and not on others, and Go's own listeners take one where they can.
	switch made, err := k.bindAny(unix.IPPROTO_MPTCP); {
	case made && errors.Is(err, unix.EACCES): // held as well
	case !made && (errors.Is(err, unix.ENOPROTOOPT) || errors.Is(err, unix.EPROTONOSUPPORT)): // off, or not there
	case err == nil:
		return refusal("an MPTCP socket gets past the lock", "MPTCP has to be off (sysctl net.mptcp.enabled=0)")
	default:
		return unproven("MPTCP", err)
	}
	return nil
}

// bindAny binds a socket to 127.0.0.1 and port 0, which is any port the kernel
// likes. It says whether the socket was made, and what making or binding it
// came to.
func (k kernel) bindAny(proto int) (made bool, err error) {
	fd, err := k.socket(unix.AF_INET, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, proto)
	if err != nil {
		return false, err
	}
	defer unix.Close(fd)
	return true, k.bind(fd, &unix.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}})
}

// failed is the refusal for a call that the kernel, or what stands before it,
// turned down.
func failed(call string, err error) error {
	return refusal(fmt.Sprintf("%s failed (%v)", call, err), "find what keeps the bridge from it, a container's seccomp profile for one")
}

// unproven is the refusal for an answer that shows neither that the process is
// held nor that it isn't.
func unproven(what string, err error) error {
	return refusal(fmt.Sprintf("the lock can't be proven (%s socket: %v)", what, err), "find the cause of that error")
}
