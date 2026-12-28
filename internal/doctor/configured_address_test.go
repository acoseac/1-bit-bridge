package doctor

import (
	"fmt"
	"net"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// Backlog B1835: the port checks bound a port on 127.0.0.1 and ::1 and called
// it free where both took it, while the bridge binds the address its settings
// name, :7788 as `bridge init` writes them. A program that holds the port on
// every address on macOS or Windows, or on one other address on Linux, lets
// both of those binds through and stops the bridge's.

// bothPortChecks are the two listeners' checks, which climb one ladder.
var bothPortChecks = []string{checkNamePortAPI, checkNamePortAdmin}

// gradePort grades port for the listener check names, whose settings spell its
// address as given, through RunPortChecks, as `bridge init` does.
func gradePort(t *testing.T, d Deps, check string, port int, address string) Check {
	t.Helper()
	api := check == checkNamePortAPI
	if api {
		d.APIPort, d.APIAddress = port, address
	} else {
		d.AdminPort, d.AdminAddress = port, address
	}
	rep := RunPortChecks(t.Context(), d, api, !api)
	if len(rep.Checks) != 1 || rep.Checks[0].Name != check {
		t.Fatalf("RunPortChecks returned %+v, want %s alone", rep.Checks, check)
	}
	return rep.Checks[0]
}

// fakeBinds answers each bind a port check asks for (listenFunc): the errno
// refusals gives the address, wrapped as net.Listen wraps it, or a listener
// where it gives none. It returns the addresses asked, in order, to read once
// the check has answered.
func fakeBinds(t *testing.T, refusals map[string]error) *[]string {
	t.Helper()
	orig := listenFunc
	t.Cleanup(func() { listenFunc = orig })
	var asked []string
	listenFunc = func(network, address string) (net.Listener, error) {
		asked = append(asked, address)
		if errno := refusals[address]; errno != nil {
			return nil, &net.OpError{Op: "listen", Net: network, Err: os.NewSyscallError("bind", errno)}
		}
		return net.Listen(network, "127.0.0.1:0")
	}
	return &asked
}

// TestAPortCheckAsksForTheConfiguredAddress pins what either check asks past
// 127.0.0.1 and ::1: one address, the host the settings name as they spell it
// on the port that is graded, and only where neither of the two is held and
// one of them is free. What that address answers is the port's answer.
func TestAPortCheckAsksForTheConfiguredAddress(t *testing.T) {
	type binds = map[string]error
	held, absent, refused := syscall.EADDRINUSE, addrNotAvailErrno, bindPermissionErrno
	for _, tc := range []struct {
		name    string
		address string
		// refusals are the binds that fail, by address. Every other is free.
		refusals binds
		// third is the address asked past 127.0.0.1 and ::1, empty for none.
		third string
		want  Status
		// errno is the one whose words a warn's hint carries.
		errno error
	}{
		{"every address, held", ":7788", binds{":7788": held}, ":7788", Fail, nil},
		{"every IPv4 address, held", "0.0.0.0:7788", binds{"0.0.0.0:7788": held}, "0.0.0.0:7788", Fail, nil},
		{"every IPv6 address, held", "[::]:7788", binds{"[::]:7788": held}, "[::]:7788", Fail, nil},
		{"one address, held", "192.0.2.1:7788", binds{"192.0.2.1:7788": held}, "192.0.2.1:7788", Fail, nil},
		{"one interface's address, held", "[fe80::1%eth0]:7788", binds{"[fe80::1%eth0]:7788": held}, "[fe80::1%eth0]:7788", Fail, nil},
		{"an address that names another port", ":7999", binds{":7788": held}, ":7788", Fail, nil},
		{"every address, free", ":7788", nil, ":7788", OK, nil},
		{"one the host does not have", "192.0.2.1:7788", binds{"192.0.2.1:7788": absent}, "192.0.2.1:7788", Warn, absent},

		// 127.0.0.1 and ::1 are asked once: where the settings name one of
		// them, its first answer is the port's, and no other address is asked.
		{"127.0.0.1, with every other address held", "127.0.0.1:7788",
			binds{":7788": held, "0.0.0.0:7788": held, "[::]:7788": held, "192.0.2.1:7788": held}, "", OK, nil},
		{"127.0.0.1, refused by a permission", "127.0.0.1:7788", binds{"127.0.0.1:7788": refused}, "", Warn, refused},
		{"::1, free", "[::1]:7788", nil, "", OK, nil},
		{"::1, on a host without IPv6", "[::1]:7788", binds{"[::1]:7788": absent}, "", Warn, absent},

		// Nothing to ask, or nothing left to: the two answer alone, as they
		// did before.
		{"a host name", "localhost:7788", binds{":7788": held, "[::1]:7788": absent}, "", OK, nil},
		{"no address", "", binds{":7788": held, "[::1]:7788": absent}, "", OK, nil},
		{"both refused", ":7788", binds{":7788": held, "127.0.0.1:7788": refused, "[::1]:7788": absent}, "", Warn, refused},
		{"127.0.0.1 held", "192.0.2.1:7788", binds{"127.0.0.1:7788": held}, "", Fail, nil},
		{"::1 held", "192.0.2.1:7788", binds{"[::1]:7788": held}, "", Fail, nil},
	} {
		for _, check := range bothPortChecks {
			t.Run(tc.name+", "+check, func(t *testing.T) {
				asked := fakeBinds(t, tc.refusals)
				c := gradePort(t, Deps{}, check, 7788, tc.address)

				wantAsked := []string{"127.0.0.1:7788", "[::1]:7788"}
				if tc.third != "" {
					wantAsked = append(wantAsked, tc.third)
				}
				if !slices.Equal(*asked, wantAsked) {
					t.Errorf("the check asked for %q, want %q", *asked, wantAsked)
				}

				want := ok(check, "free (:7788)")
				switch tc.want {
				case Fail:
					want = fail(check, ":7788 in use", anotherProcessOwnsPort)
				case Warn:
					want = warn(check, ":7788 not bindable", c.Hint)
					if !strings.Contains(c.Hint, tc.errno.Error()) {
						t.Errorf("the hint does not give the bind's own error, %q: %s", tc.errno, c.Hint)
					}
				}
				if c != want {
					t.Errorf("got %+v, want %+v", c, want)
				}
			})
		}
	}
}

// TestAPortHeldOnTheConfiguredAddressClimbsTheSameLadders: a port held on the
// configured address alone gets from each ladder, word for word, what one held
// on 127.0.0.1 gets there, whatever the owner probe says of the recorded
// bridge: ok where the bridge is what holds it, and today's answer where
// another holds it or nobody can say.
func TestAPortHeldOnTheConfiguredAddressClimbsTheSameLadders(t *testing.T) {
	pidFile := writePIDFile(t, standInPID)
	ours := ok(checkNamePortAPI, fmt.Sprintf("bound by our own bridge (pid %d)", standInPID))
	for _, a := range probeAnswers {
		for _, alive := range []bool{true, false} {
			for _, owned := range []bool{true, false} {
				for _, unknown := range []bool{true, false} {
					t.Run(fmt.Sprintf("%s/alive=%v/owned=%v/unknown=%v", a.name, alive, owned, unknown), func(t *testing.T) {
						withOwnerProbe(t, a.found, a.seen, a.err)
						withPIDAlive(t, alive)
						withHiddenListener(t, owned, nil)
						d := Deps{OwnPIDFile: pidFile, OwnPIDPortsUnknown: unknown}

						fakeBinds(t, map[string]error{"127.0.0.1:7788": syscall.EADDRINUSE})
						want := gradePort(t, d, checkNamePortAPI, 7788, "")
						fakeBinds(t, map[string]error{":7788": syscall.EADDRINUSE})
						got := gradePort(t, d, checkNamePortAPI, 7788, ":7788")
						if got != want {
							t.Errorf("held on the configured address: %+v\nheld on 127.0.0.1:            %+v", got, want)
						}
						if a.found && got != ours {
							t.Errorf("got %+v for the recorded bridge's own port, want %+v", got, ours)
						}
					})
				}
			}
		}
	}
}

// TestAPortHeldOnEveryAddressIsNotFree holds a port for real as the bridge
// does, on every address, and grades it for a bridge that would bind it there.
// With no bridge recorded the holder is another program, and the check fails.
// Where this process is the recorded bridge, the host's own probe says so in
// both ladders. Linux binds neither 127.0.0.1 nor ::1 beside such a listener,
// so it never called the port free; macOS and Windows bind both.
func TestAPortHeldOnEveryAddressIsNotFree(t *testing.T) {
	lis, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer lis.Close()
	port := lis.Addr().(*net.TCPAddr).Port
	pidFile := writePIDFile(t, os.Getpid())
	ours := ok(checkNamePortAPI, fmt.Sprintf("bound by our own bridge (pid %d)", os.Getpid()))
	for _, tc := range []struct {
		name string
		d    Deps
		want Check
	}{
		{"another program", Deps{},
			fail(checkNamePortAPI, fmt.Sprintf(":%d in use", port), anotherProcessOwnsPort)},
		{"the recorded bridge", Deps{OwnPIDFile: pidFile}, ours},
		{"the recorded bridge, its ports unknown", Deps{OwnPIDFile: pidFile, OwnPIDPortsUnknown: true}, ours},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.d.OwnPIDFile != "" {
				if !lsofResolved() && runtime.GOOS != "linux" && runtime.GOOS != "windows" {
					t.Skip("no lsof here and no table to read, so nothing can say who holds the port")
				}
				realProbeUsesTheTestDeadline(t)
			}
			if c := gradePort(t, tc.d, checkNamePortAPI, port, ":"+strconv.Itoa(port)); c != tc.want {
				t.Errorf("got %+v, want %+v", c, tc.want)
			}
		})
	}
}

// TestAPortNothingHoldsIsFreeOnEveryAddress is the other side of a held port,
// for real and on every platform. A check binds 127.0.0.1, then ::1, then the
// address the settings name, and lets each go before the next, so none of them
// stands in the way of the last. If one did, a bridge set as `bridge init` sets
// it would never find its port free. A draw whose port another process takes
// once this test lets it go says nothing, and another is made.
func TestAPortNothingHoldsIsFreeOnEveryAddress(t *testing.T) {
	for _, tc := range []struct{ name, host string }{
		{"every address", ""},
		{"every IPv4 address", "0.0.0.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for range 20 {
				lis, err := net.Listen("tcp", ":0")
				if err != nil {
					t.Fatal(err)
				}
				port := lis.Addr().(*net.TCPAddr).Port
				if err := lis.Close(); err != nil {
					t.Fatal(err)
				}
				c := gradePort(t, Deps{}, checkNamePortAPI, port, net.JoinHostPort(tc.host, strconv.Itoa(port)))
				if c == ok(checkNamePortAPI, fmt.Sprintf("free (:%d)", port)) {
					return
				}
				t.Logf("drawing another port: %+v", c)
			}
			t.Error("none of 20 ports was free, each just let go by this test")
		})
	}
}

// TestAPortNoCheckGradesIsAskedForNowhere: naming an address brings no bind to
// a port the ladder answers before it asks: port 0, one the run leaves, one
// the caller bound, and the defaults that stand in for settings that do not
// load.
func TestAPortNoCheckGradesIsAskedForNowhere(t *testing.T) {
	for _, tc := range []struct {
		name string
		port int
		d    Deps
		says string
	}{
		{"port 0", 0, Deps{}, "no port set"},
		{"one the run leaves", 7788, Deps{AbandonedPorts: []int{7788}}, "not checked: this rewrite moves off :7788"},
		{"one the caller bound", 7788, Deps{OwnedPorts: []int{7788}}, "bound by this bridge (:7788)"},
		{"a default in place of broken settings", 7788,
			Deps{ConfigFile: &ConfigFile{Path: ungradedConfigPath, LoadErr: brokenConfig.err}},
			"not checked: the config that sets this port does not load"},
	} {
		for _, check := range bothPortChecks {
			t.Run(tc.name+", "+check, func(t *testing.T) {
				asked := fakeBinds(t, nil)
				c := gradePort(t, tc.d, check, tc.port, ":"+strconv.Itoa(tc.port))
				if len(*asked) != 0 {
					t.Errorf("the check asked for %q, want no bind", *asked)
				}
				if c.Summary != tc.says {
					t.Errorf("got %s %q, want %q", c.Status, c.Summary, tc.says)
				}
			})
		}
	}
}
