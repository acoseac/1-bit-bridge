package listenlock

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"golang.org/x/sys/unix"
)

// kernels are what the test program can be told to take in the system's place:
// the system with one of its answers changed. The shipped program has the
// system alone (TestTheShippedProgramAsksTheSystemAlone).
var kernels = []struct {
	name   string
	change func(*kernel)
	// rounds is how many executions there are, until the line or until the
	// program goes on.
	rounds int
	// says is what the line says. Empty is a kernel the bridge starts on.
	says []string
}{
	// The first round: the kernel can't do it, or one of the calls fails.
	{"no Landlock", func(k *kernel) { k.abi = answers(-1, unix.ENOSYS) },
		1, []string{"has no Landlock", "Linux 6.7 or newer"}},
	{"Landlock off", func(k *kernel) { k.abi = answers(-1, unix.EOPNOTSUPP) },
		1, []string{"Landlock is off", "lsm="}},
	{"Landlock too old", func(k *kernel) { k.abi = answers(3, nil) },
		1, []string{"no rule for a TCP port", "Linux 6.7 or newer"}},
	{"Landlock not to be asked", func(k *kernel) { k.abi = answers(-1, unix.EPERM) },
		1, []string{"landlock_create_ruleset", unix.EPERM.Error()}},
	{"no ruleset", func(k *kernel) { k.ruleset = answers(-1, unix.EMFILE) },
		1, []string{"landlock_create_ruleset", unix.EMFILE.Error()}},
	{"no rule for the last port", func(k *kernel) {
		allow, rules := k.allow, 0
		k.allow = func(ruleset int, port uint16) error {
			if rules++; rules == 2 {
				return unix.ENOMEM
			}
			return allow(ruleset, port)
		}
	}, 1, []string{"landlock_add_rule", unix.ENOMEM.Error()}},
	{"no no-new-privileges", func(k *kernel) { k.noNewPrivs = func() error { return unix.EINVAL } },
		1, []string{"PR_SET_NO_NEW_PRIVS", unix.EINVAL.Error()}},
	{"no restriction", func(k *kernel) { k.restrict = func(int) error { return unix.EPERM } },
		1, []string{"landlock_restrict_self", unix.EPERM.Error()}},
	{"no path to itself", func(k *kernel) { k.executable = func() (string, error) { return "", unix.EIO } },
		1, []string{"start itself again", unix.EIO.Error()}},
	{"no execution", func(k *kernel) { k.exec = func(string, []string, []string) error { return unix.E2BIG } },
		1, []string{"start itself again", unix.E2BIG.Error()}},
	{"an execution that comes back", func(k *kernel) { k.exec = func(string, []string, []string) error { return nil } },
		1, []string{"start itself again"}},

	// The second round: the proof. Each answer that isn't one of the contract's
	// proves nothing.
	{"a TCP port that can be bound", answering(0, true, nil),
		2, []string{"any TCP port can be bound", lockedVar}},
	{"no TCP socket", answering(0, false, unix.EMFILE),
		2, []string{"can't be proven", "TCP", unix.EMFILE.Error()}},
	{"a TCP socket that may not be made", answering(0, false, unix.EACCES),
		2, []string{"can't be proven", "TCP", unix.EACCES.Error()}},
	{"a TCP port refused for another reason", answering(0, true, unix.EADDRNOTAVAIL),
		2, []string{"can't be proven", "TCP", unix.EADDRNOTAVAIL.Error()}},
	{"an MPTCP port that can be bound", answering(unix.IPPROTO_MPTCP, true, nil),
		2, []string{"MPTCP has to be off", "net.mptcp.enabled=0"}},
	{"no MPTCP socket for want of descriptors", answering(unix.IPPROTO_MPTCP, false, unix.EMFILE),
		2, []string{"can't be proven", "MPTCP", unix.EMFILE.Error()}},
	{"an MPTCP socket that may not be made", answering(unix.IPPROTO_MPTCP, false, unix.EACCES),
		2, []string{"can't be proven", "MPTCP", unix.EACCES.Error()}},
	{"an MPTCP port refused for another reason", answering(unix.IPPROTO_MPTCP, true, unix.EADDRINUSE),
		2, []string{"can't be proven", "MPTCP", unix.EADDRINUSE.Error()}},
	{"an MPTCP port refused as if MPTCP were off", answering(unix.IPPROTO_MPTCP, true, unix.ENOPROTOOPT),
		2, []string{"can't be proven", "MPTCP", unix.ENOPROTOOPT.Error()}},

	// What the bridge starts on: three answers about MPTCP, and the first
	// Landlock that has the rule.
	{mptcpOff, answering(unix.IPPROTO_MPTCP, false, unix.ENOPROTOOPT), 2, nil},
	{"MPTCP not there", answering(unix.IPPROTO_MPTCP, false, unix.EPROTONOSUPPORT), 2, nil},
	{"MPTCP held as TCP is", answering(unix.IPPROTO_MPTCP, true, unix.EACCES), 2, nil},
	{"Landlock just new enough", func(k *kernel) {
		k.abi = answers(4, nil)
		answering(unix.IPPROTO_MPTCP, false, unix.ENOPROTOOPT)(k)
	}, 2, nil},
}

// mptcpOff is the kernel that answers as a host does that has MPTCP off.
const mptcpOff = "MPTCP off"

// answers is a call that always comes to n and err.
func answers(n int, err error) func() (int, error) {
	return func() (int, error) { return n, err }
}

// answering changes what the proof hears about one kind of socket: whether it
// can be made, and what making it, or binding it, comes to. A plain socket
// stands in for one that can, so that a host without MPTCP has the same cases.
func answering(proto int, made bool, answer error) func(*kernel) {
	return func(k *kernel) {
		socket, bind, asked := k.socket, k.bind, -1
		k.socket = func(domain, kind, p int) (int, error) {
			if p != proto {
				return socket(domain, kind, p)
			}
			if !made {
				return -1, answer
			}
			fd, err := socket(domain, kind, 0)
			asked = fd
			return fd, err
		}
		k.bind = func(fd int, address unix.Sockaddr) error {
			if fd != asked {
				return bind(fd, address)
			}
			asked = -1
			return answer
		}
	}
}

// holdAs is Hold, on the system or on the one of kernels that name says.
func holdAs(name string) {
	if name == "" {
		Hold()
		return
	}
	for _, other := range kernels {
		if other.name == name {
			k := system
			other.change(&k)
			hold(k)
			return
		}
	}
	giveUp(fmt.Errorf("no kernel is called %q", name))
}

// reportOn looks at everything this process can tell of itself, and lets eight
// of its threads and a program it starts look as well.
func reportOn(o orders) report {
	var open []string
	descriptors, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		giveUp(err)
	}
	for _, one := range descriptors {
		open = append(open, one.Name())
	}
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		giveUp(err)
	}
	given, err := os.ReadFile("/proc/self/environ")
	if err != nil {
		giveUp(err)
	}
	_, privileges, _ := strings.Cut(string(status), "NoNewPrivs:\t")
	privileges, _, _ = strings.Cut(privileges, "\n")
	r := report{
		Pid: os.Getpid(), Args: os.Args, Comm: comm(),
		Env: os.Environ(), Given: strings.Split(strings.TrimSuffix(string(given), "\x00"), "\x00"),
		NoNewPrivs: privileges,
		Open:       open,
		Stdin:      rest(os.Stdin),
		Saw:        lookAround(o),
		MPTCP:      bindTo(unix.AF_INET, unix.SOCK_STREAM, unix.IPPROTO_MPTCP, 0),
		Threads:    fromThreads(8, func() sight { return lookAround(o) }),
		Child:      fromChild(o),
	}
	if o.Handed {
		r.Handed = rest(os.NewFile(3, "handed over"))
	}
	return r
}

func rest(file *os.File) string {
	text, err := io.ReadAll(file)
	if err != nil {
		giveUp(err)
	}
	return string(text)
}

// lookAround asks the kernel for everything a held bridge may and may not
// have. Each TCP port is asked for with a plain socket, never with Go's own
// net.Listen, which takes an MPTCP one where there is any.
func lookAround(o orders) sight {
	saw := sight{
		"udp 127.0.0.1:0": bindTo(unix.AF_INET, unix.SOCK_DGRAM, 0, 0),
		"unix":            bindUnix(),
	}
	for _, port := range o.Ports {
		saw[fmt.Sprintf("tcp 127.0.0.1:%d", port)] = bindTo(unix.AF_INET, unix.SOCK_STREAM, 0, port)
		if o.IPv6 {
			saw[fmt.Sprintf("tcp [::1]:%d", port)] = bindTo(unix.AF_INET6, unix.SOCK_STREAM, 0, port)
		}
	}
	if o.Dial != 0 {
		saw["a connection out"] = connectTo(o.Dial)
	}
	return saw
}

// connected is a sight's word for a connection that was made.
const connected = "connected"

// bindTo binds one socket to port on family's loopback address. SO_REUSEADDR
// lets many bind one port at the same time, as long as none of them listens.
func bindTo(family, kind, proto, port int) string {
	var address unix.Sockaddr = &unix.SockaddrInet4{Port: port, Addr: [4]byte{127, 0, 0, 1}}
	if family == unix.AF_INET6 {
		address = &unix.SockaddrInet6{Port: port, Addr: [16]byte{15: 1}}
	}
	return withSocket(family, kind, proto, bound, func(fd int) error {
		if err := unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_REUSEADDR, 1); err != nil {
			return err
		}
		return unix.Bind(fd, address)
	})
}

// unixSockets counts the unix sockets of this process, for their names.
var unixSockets atomic.Int32

// bindUnix listens on a unix socket in the working directory, by a name that
// nobody else there has.
func bindUnix() string {
	return withSocket(unix.AF_UNIX, unix.SOCK_STREAM, 0, bound, func(fd int) error {
		name := fmt.Sprintf("socket-%d-%d", os.Getpid(), unixSockets.Add(1))
		if err := unix.Bind(fd, &unix.SockaddrUnix{Name: name}); err != nil {
			return err
		}
		return unix.Listen(fd, 1)
	})
}

// connectTo connects to a port of 127.0.0.1.
func connectTo(port int) string {
	return withSocket(unix.AF_INET, unix.SOCK_STREAM, 0, connected, func(fd int) error {
		return unix.Connect(fd, &unix.SockaddrInet4{Port: port, Addr: [4]byte{127, 0, 0, 1}})
	})
}

// withSocket makes a socket, uses it, and says done or the name of the error.
func withSocket(family, kind, proto int, done string, use func(fd int) error) string {
	fd, err := unix.Socket(family, kind|unix.SOCK_CLOEXEC, proto)
	if err != nil {
		return "no socket: " + errnoName(err)
	}
	defer unix.Close(fd)
	if err := use(fd); err != nil {
		return errnoName(err)
	}
	return done
}

func errnoName(err error) string {
	var errno unix.Errno
	if !errors.As(err, &errno) {
		return err.Error()
	}
	return unix.ErrnoName(errno)
}

// fromThreads lets n threads look at the same time. Each goroutine holds on to
// its thread, and none looks before all of them stand there, each on a thread
// of its own.
func fromThreads(n int, look func() sight) []thread {
	threads := make([]thread, n)
	var ready, done sync.WaitGroup
	ready.Add(n)
	looking := make(chan struct{})
	for i := range threads {
		done.Go(func() {
			runtime.LockOSThread() // and the thread ends with the goroutine
			threads[i].ID = unix.Gettid()
			ready.Done()
			<-looking
			threads[i].Saw = look()
		})
	}
	ready.Wait()
	ids := map[int]bool{}
	for _, one := range threads {
		ids[one.ID] = true
	}
	if len(ids) != n {
		giveUp(fmt.Errorf("%d goroutines stand on %d threads", n, len(ids)))
	}
	close(looking)
	done.Wait()
	return threads
}

// fromChild lets a program look that this one starts as the bridge starts its
// own, with the environment it has.
func fromChild(o orders) child {
	path, err := os.Executable()
	if err != nil {
		giveUp(err)
	}
	text, err := json.Marshal(o)
	if err != nil {
		giveUp(err)
	}
	cmd := exec.Command(path)
	cmd.Env = append(os.Environ(), childVar+"="+string(text))
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		giveUp(fmt.Errorf("the program's own child: %w", err))
	}
	var c child
	if err := json.Unmarshal(out, &c); err != nil {
		giveUp(err)
	}
	return c
}

// needsLock skips a test on a kernel that can't hold a program to its ports.
func needsLock(t *testing.T) {
	t.Helper()
	if abi, err := system.abi(); err != nil || abi < netABI {
		t.Skipf("this kernel can't hold a program to its TCP ports: Landlock's version is %d (%v), and it takes %d", abi, err, netABI)
	}
}

// underTheLock is what an MPTCP socket gets for 127.0.0.1, port 0, in a
// program that is held. The host's setting wouldn't tell: some kernels hold
// MPTCP to the TCP rule as well.
var underTheLock struct {
	sync.Once
	answer string
}

// mptcpUnderTheLock asks that once, in a program that took MPTCP to be off.
func mptcpUnderTheLock(t *testing.T) string {
	t.Helper()
	underTheLock.Do(func() {
		e := start(t, launch{env: []string{portsVar + "=none"}, orders: orders{Kernel: mptcpOff}})
		underTheLock.answer = e.ran(t, 2).MPTCP
	})
	if underTheLock.answer == "" {
		t.Fatal("no held program could say what an MPTCP socket gets")
	}
	return underTheLock.answer
}

// provable is the kernel that the cases of a held program take. It is the
// system itself, as the bridge has it, unless an MPTCP socket gets past the
// lock here: then no program is held on this host, as the contract has it, and
// the one question is answered as on a host that has MPTCP off.
func provable(t *testing.T) string {
	t.Helper()
	if got := mptcpUnderTheLock(t); got == bound {
		t.Logf("an MPTCP socket can be bound under the lock here, so the program takes the kernel %q", mptcpOff)
		return mptcpOff
	}
	return ""
}

// freePorts draws n TCP ports that nobody has, on either address. They lie
// below the range that the kernel gives ports from by itself, so that no
// connection of somebody else's takes one before the program asks for it.
func freePorts(t *testing.T, n int) []int {
	t.Helper()
	var ports []int
	for range 1000 {
		port := 20000 + rand.IntN(12768)
		if slices.Contains(ports, port) || bindTo(unix.AF_INET, unix.SOCK_STREAM, 0, port) != bound {
			continue
		}
		if hasIPv6() && bindTo(unix.AF_INET6, unix.SOCK_STREAM, 0, port) != bound {
			continue
		}
		if ports = append(ports, port); len(ports) == n {
			return ports
		}
	}
	t.Fatalf("no %d free TCP ports between 20000 and 32767", n)
	return nil
}

func hasIPv6() bool {
	return bindTo(unix.AF_INET6, unix.SOCK_STREAM, 0, 0) == bound
}

// listening is a TCP port of 127.0.0.1 that this test, which isn't held,
// listens on until its end.
func listening(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	return listener.Addr().(*net.TCPAddr).Port
}

// wanted is the sight of a program that may have the ports of free, and no
// other TCP port of o.
func wanted(o orders, free ...int) sight {
	want := sight{"udp 127.0.0.1:0": bound, "unix": bound, "a connection out": connected}
	for _, port := range o.Ports {
		answer := "EACCES"
		if slices.Contains(free, port) {
			answer = bound
		}
		want[fmt.Sprintf("tcp 127.0.0.1:%d", port)] = answer
		if o.IPv6 {
			want[fmt.Sprintf("tcp [::1]:%d", port)] = answer
		}
	}
	return want
}

// sawAlike fails the test unless the program, each of its eight threads and
// the program it started all had that sight.
func (r report) sawAlike(t *testing.T, want sight) {
	t.Helper()
	sights := map[string]sight{"the program": r.Saw, "its child": r.Child.Saw}
	for _, one := range r.Threads {
		sights[fmt.Sprintf("its thread %d", one.ID)] = one.Saw
	}
	if len(sights) != 10 {
		t.Errorf("%d threads looked, want 8 of them: %v", len(sights)-2, slices.Sorted(maps.Keys(sights)))
	}
	for who, got := range sights {
		if !maps.Equal(got, want) {
			t.Errorf("%s got %v, want %v", who, got, want)
		}
	}
}

// TestAHeldBridgeBindsItsPortsAndNoOther is the lock itself: in the program,
// in threads that it starts later, and in what it starts.
func TestAHeldBridgeBindsItsPortsAndNoOther(t *testing.T) {
	needsLock(t)
	ports := freePorts(t, 3)
	o := orders{Kernel: provable(t), Ports: append(ports, 0), IPv6: hasIPv6(), Dial: listening(t)}
	if !o.IPv6 {
		t.Log("this host has no IPv6, so the ports are asked for on IPv4 alone")
	}
	for name, c := range map[string]struct {
		value string
		free  []int
	}{
		"three ports": {fmt.Sprintf("%d,%d,%d", ports[0], ports[1], ports[2]), ports[:3]},
		"two ports":   {fmt.Sprintf("%d,%d", ports[0], ports[1]), ports[:2]},
		"one port":    {fmt.Sprint(ports[2]), ports[2:3]},
		"none":        {noPort, nil},
		"every port":  {"", nil},
	} {
		t.Run(name, func(t *testing.T) {
			// A program that isn't held gets all of it, so what follows is the
			// lock's doing.
			if c.value == "" {
				r := start(t, launch{orders: o}).ran(t, 1)
				r.sawAlike(t, wanted(o, o.Ports...))
				return
			}
			r := start(t, launch{env: []string{portsVar + "=" + c.value}, orders: o}).ran(t, 2)
			r.sawAlike(t, wanted(o, c.free...))
			if kept := without(r.Child.Env); len(kept) != len(r.Child.Env) {
				t.Errorf("the child inherits one of the two names: %q", r.Child.Env)
			}
		})
	}
}

// TestNothingSetIsOneExecution is what Linux can add to
// TestNothingSetChangesNothing: the kernel has the process as it was started.
func TestNothingSetIsOneExecution(t *testing.T) {
	e := start(t, launch{})
	r := e.ran(t, 1)
	if !slices.Equal(r.Env, e.env) || !slices.Equal(r.Given, e.env) {
		t.Errorf("the environment is %q, the kernel keeps %q, want both %q", r.Env, r.Given, e.env)
	}
	if r.Pid != e.pid || r.NoNewPrivs != noNewPrivs(t) {
		t.Errorf("pid %d with NoNewPrivs %s, want %d with %s, as this test has it", r.Pid, r.NoNewPrivs, e.pid, noNewPrivs(t))
	}
}

// noNewPrivs is whether this test, and so what it starts, may gain privileges.
func noNewPrivs(t *testing.T) string {
	t.Helper()
	set, err := unix.PrctlRetInt(unix.PR_GET_NO_NEW_PRIVS, 0, 0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprint(set)
}

// TestTheSecondExecutionLosesNothing: what the bridge was started with reaches
// it as it was, of the two names only the kernel's copy is left, and neither
// round leaves a descriptor of its own open.
func TestTheSecondExecutionLosesNothing(t *testing.T) {
	needsLock(t)
	args := []string{testBinary(t), "serve", "", "two\nlines", "--config", "a file.yaml", "-test.run=none", ""}
	e := start(t, launch{
		args: args,
		// The ports are there twice. The first counts, as it does for everybody
		// who asks for a name.
		env:    []string{portsVar + "=20007,21007", "LISTENLOCK_TEST_OTHER=two\nlines", portsVar + "=" + noPort},
		orders: orders{Kernel: provable(t)},
		stdin:  "nobody has read this\n",
		handed: "handed over by the service manager\n",
	})
	r := e.ran(t, 2)
	own := nameInPs(args[0])
	for _, one := range append(e.rounds, round{r.Pid, r.Comm}) {
		if one.Pid != e.pid || one.Comm != own {
			t.Errorf("pid %d named %q, want %d named %q all along", one.Pid, one.Comm, e.pid, own)
		}
	}
	if !slices.Equal(r.Args, args) {
		t.Errorf("the arguments are %q, want %q", r.Args, args)
	}
	if r.Stdin != "nobody has read this\n" || r.Handed != "handed over by the service manager\n" {
		t.Errorf("standard input has %q left and the descriptor that was handed over %q", r.Stdin, r.Handed)
	}
	if want := without(e.env); !slices.Equal(r.Env, want) {
		t.Errorf("the environment is %q, want %q", r.Env, want)
	}
	given := slices.DeleteFunc(slices.Clone(e.env), func(entry string) bool { return entry == portsVar+"="+noPort })
	if given = append(given, lockedVar+"=1"); !slices.Equal(r.Given, given) {
		t.Errorf("the kernel keeps %q of the environment, want %q", r.Given, given)
	}
	if r.NoNewPrivs != "1" {
		t.Errorf("NoNewPrivs is %s, want 1", r.NoNewPrivs)
	}
	free := start(t, launch{args: args, handed: "handed over as well"}).ran(t, 1)
	if !slices.Equal(r.Open, free.Open) {
		t.Errorf("the descriptors %v are open, want %v as in a program that isn't held", r.Open, free.Open)
	}
}

// nameInPs is how the kernel calls a process that was started by path.
func nameInPs(path string) string {
	name := filepath.Base(path)
	return name[:min(len(name), 15)]
}

// TestTheNameInPsStays: the kernel names a process after the path it is given,
// and the second execution gives it the one the program was started by, where
// argv[0] tells it. A link's name is lost only where argv[0] is a name alone,
// which says nothing of where the link is.
func TestTheNameInPsStays(t *testing.T) {
	needsLock(t)
	binary, dir := testBinary(t), t.TempDir()
	const link = "another-name"
	if err := os.Symlink(binary, filepath.Join(dir, link)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a-file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	own := nameInPs(binary)
	for name, c := range map[string]struct{ path, argv0, started, held string }{
		"its own path":                 {binary, binary, own, own},
		"a link":                       {filepath.Join(dir, link), filepath.Join(dir, link), link, link},
		"a link from where it starts":  {"./" + link, "./" + link, link, link},
		"a link by a name alone":       {filepath.Join(dir, link), link, link, own},
		"its own path by a name alone": {binary, "bridge", own, own},
		"its own path by no name":      {binary, "", own, own},
		"another file's path":          {binary, filepath.Join(dir, "a-file"), own, own},
		"a path where nothing is":      {binary, filepath.Join(dir, "gone"), own, own},
	} {
		t.Run(name, func(t *testing.T) {
			l := launch{path: c.path, dir: dir, args: []string{c.argv0, "serve"}}
			if r := start(t, l).ran(t, 1); r.Comm != c.started {
				t.Errorf("without the variable the name is %q, want %q", r.Comm, c.started)
			}
			l.env, l.orders = []string{portsVar + "=" + noPort}, orders{Kernel: provable(t)}
			r := start(t, l).ran(t, 2)
			if r.Comm != c.held || !slices.Equal(r.Args, l.args) {
				t.Errorf("held, the name is %q and the arguments are %q, want %q and %q", r.Comm, r.Args, c.held, l.args)
			}
		})
	}
}

// TestTheMarkIsNotTakenForTheLock: a start that has the mark and no lock ends,
// whatever the ports say.
func TestTheMarkIsNotTakenForTheLock(t *testing.T) {
	for _, ports := range []string{"20007,21007", noPort} {
		start(t, launch{env: []string{portsVar + "=" + ports, lockedVar + "=1"}}).
			refused(t, 1, "any TCP port can be bound", lockedVar)
	}
}

// TestMPTCPPastTheLockIsNoStart asks the system itself where an MPTCP socket
// gets past the lock. Where none does, a kernel that says so stands in.
func TestMPTCPPastTheLockIsNoStart(t *testing.T) {
	needsLock(t)
	got, kernel := mptcpUnderTheLock(t), ""
	if got != bound {
		kernel = "an MPTCP port that can be bound"
	}
	t.Logf("under the lock an MPTCP socket gets: %s; the program takes the kernel %q", got, kernel)
	e := start(t, launch{env: []string{portsVar + "=20007"}, orders: orders{Kernel: kernel}})
	t.Log(e.refused(t, 2, "MPTCP has to be off", "net.mptcp.enabled=0"))
}

// TestWhatTheKernelRefusesIsAnError asks the system for what it can't do. The
// table below only stands in for such answers.
func TestWhatTheKernelRefusesIsAnError(t *testing.T) {
	needsLock(t)
	if err := system.allow(-1, 20007); !errors.Is(err, unix.EBADF) {
		t.Errorf("a rule for no ruleset: %v, want %v", err, unix.EBADF)
	}
	if err := system.restrict(-1); err == nil {
		t.Error("a restriction to no ruleset is no error")
	}
}

// TestEachAnswerOfTheKernel goes through kernels. What can't be held, or can't
// be proven to be, doesn't start.
func TestEachAnswerOfTheKernel(t *testing.T) {
	for _, other := range kernels {
		t.Run(other.name, func(t *testing.T) {
			k := system
			other.change(&k)
			if abi, err := k.abi(); err == nil && abi >= netABI {
				needsLock(t) // since the calls before the changed one are the system's
			}
			e := start(t, launch{env: []string{portsVar + "=20007,21007"}, orders: orders{Kernel: other.name}})
			if other.says != nil {
				t.Log(e.refused(t, other.rounds, other.says...))
				return
			}
			e.ran(t, other.rounds)
		})
	}
}
