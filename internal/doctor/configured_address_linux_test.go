package doctor

import (
	"fmt"
	"net"
	"strconv"
	"testing"
)

// TestAPortHeldOnOneOtherAddressIsNotFree holds a port for real on 127.0.0.2,
// which a Linux host has with nothing set up. 127.0.0.1 and ::1 both bind the
// port beside it. A listener on every address does not, nor does a second one
// on 127.0.0.2, so the port is in use for a bridge set to either of those, and
// free for one set to 127.0.0.1.
func TestAPortHeldOnOneOtherAddressIsNotFree(t *testing.T) {
	port := holdPortBesideLoopback(t)
	held := fail(checkNamePortAPI, fmt.Sprintf(":%d in use", port), anotherProcessOwnsPort)
	free := ok(checkNamePortAPI, fmt.Sprintf("free (:%d)", port))
	for _, tc := range []struct {
		name, host string
		want       Check
	}{
		{"every address", "", held},
		{"every IPv4 address", "0.0.0.0", held},
		{"the address held", "127.0.0.2", held},
		{"127.0.0.1", "127.0.0.1", free},
	} {
		t.Run(tc.name, func(t *testing.T) {
			address := net.JoinHostPort(tc.host, strconv.Itoa(port))
			if c := gradePort(t, Deps{}, checkNamePortAPI, port, address); c != tc.want {
				t.Errorf("%s: got %+v, want %+v", address, c, tc.want)
			}
		})
	}
}

// holdPortBesideLoopback holds a port on 127.0.0.2 for the rest of the test and
// returns it, once 127.0.0.1 and ::1 have both been seen to bind it beside that
// listener (127.0.0.1 alone on a host with no ::1). A draw whose port another
// process holds on one of them is let go, and another made.
func holdPortBesideLoopback(t *testing.T) int {
	t.Helper()
	for range 20 {
		lis, err := net.Listen("tcp", "127.0.0.2:0")
		if err != nil {
			t.Fatal(err)
		}
		port := lis.Addr().(*net.TCPAddr).Port
		v4err := probeBind(net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		v6err := probeBind(net.JoinHostPort("::1", strconv.Itoa(port)))
		if v4err == nil && !IsAddrInUse(v6err) {
			if v6err != nil {
				t.Logf("this host has no ::1 to bind (%v), so 127.0.0.1 alone was shown free", v6err)
			}
			t.Cleanup(func() { _ = lis.Close() })
			return port
		}
		t.Logf("drawing another port than %d: 127.0.0.1 answers %v and ::1 %v", port, v4err, v6err)
		_ = lis.Close()
	}
	t.Fatal("each of 20 ports held on 127.0.0.2 was held on 127.0.0.1 or ::1 as well")
	return 0
}
