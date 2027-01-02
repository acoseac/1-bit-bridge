package listenlock

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// The tests start this test binary as a service manager starts the bridge, and
// look from outside at what became of it and at what that process could do.
// programVar turns a start of the binary into that program and carries its
// orders; childVar turns one into what the program itself starts.
const (
	programVar = "LISTENLOCK_TEST_PROGRAM"
	childVar   = "LISTENLOCK_TEST_CHILD"
)

// orders is what the test program is to do.
type orders struct {
	// Kernel is the name of one of kernels, in the system's place. Empty is
	// Hold itself, as the bridge calls it.
	Kernel string
	// Rounds is the file that each execution adds itself to, before Hold.
	Rounds string
	// Ports are the TCP ports to bind, on IPv4 and, with IPv6, there as well.
	Ports []int
	IPv6  bool
	// Dial is a TCP port of 127.0.0.1 that the test listens on.
	Dial int
	// Handed says that descriptor 3 was handed over.
	Handed bool
}

// round is one execution of the program, as it was before Hold.
type round struct {
	Pid  int
	Comm string
}

// sight is what a process, or one thread of it, got for each thing it asked
// the kernel for: bound, connected, or the error.
type sight map[string]string

// bound is a sight's word for an address that could be had.
const bound = "bound"

// thread is what one of the program's threads got.
type thread struct {
	ID  int
	Saw sight
}

// child is what a program that the test program started got, and was given.
type child struct {
	Env []string
	Saw sight
}

// report is what the program says of itself once Hold has let it go on.
type report struct {
	Pid  int
	Args []string
	// Comm is the name the process has in ps.
	Comm string
	// Env is the program's own environment, and Given what the kernel keeps of
	// the one that its last execution was given (/proc/<pid>/environ).
	Env, Given []string
	NoNewPrivs string
	// Open are the numbers of its open descriptors.
	Open []string
	// Stdin and Handed are what there was still to read.
	Stdin, Handed string
	Saw           sight
	// MPTCP is what an MPTCP socket got for 127.0.0.1, port 0.
	MPTCP   string
	Threads []thread
	Child   child
}

// TestMain is the test program where the environment asks for it. It looks
// before the flags are read, since the arguments of such a start are the
// test's own.
func TestMain(m *testing.M) {
	switch {
	case os.Getenv(childVar) != "":
		say(child{Env: os.Environ(), Saw: lookAround(ordersIn(childVar))})
	case os.Getenv(programVar) != "":
		o := ordersIn(programVar)
		note(o.Rounds)
		holdAs(o.Kernel)
		say(reportOn(o))
	default:
		os.Exit(m.Run())
	}
	os.Exit(0)
}

// ordersIn reads the orders that one of the two variables carries.
func ordersIn(name string) orders {
	var o orders
	if err := json.Unmarshal([]byte(os.Getenv(name)), &o); err != nil {
		giveUp(err)
	}
	return o
}

// note adds this execution to the file of rounds.
func note(rounds string) {
	file, err := os.OpenFile(rounds, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		giveUp(err)
	}
	err = json.NewEncoder(file).Encode(round{Pid: os.Getpid(), Comm: comm()})
	if err := errors.Join(err, file.Close()); err != nil {
		giveUp(err)
	}
}

// comm is the name this process has in ps; empty on a system without /proc.
func comm() string {
	name, _ := os.ReadFile("/proc/self/comm")
	return strings.TrimSuffix(string(name), "\n")
}

// say prints what the program found out, for the test to read.
func say(found any) {
	if err := json.NewEncoder(os.Stdout).Encode(found); err != nil {
		giveUp(err)
	}
}

// giveUp ends the test program for a fault of its own, with an exit code that
// no test takes for an answer.
func giveUp(err error) {
	fmt.Fprintf(os.Stderr, "the test program: %v\n", err)
	os.Exit(3)
}

// launch is one start of the test program.
type launch struct {
	// path is the file that is executed (the test binary where empty), dir
	// where it starts (a new one where empty), and args the whole argv (path
	// alone where nil).
	path, dir string
	args      []string
	// env is the two names as the test wants them, and whatever else.
	env    []string
	orders orders
	// stdin is what standard input holds, and handed what descriptor 3 does;
	// none is handed over where it is empty.
	stdin, handed string
}

// ended is what a start left behind.
type ended struct {
	pid, code int
	env       []string // what the program was given
	rounds    []round
	stdout    string
	stderr    string
}

// start starts the test program and waits for its end. It goes by
// os.StartProcess and not by os/exec, which gives a program each name of the
// environment only once.
func start(t *testing.T, l launch) ended {
	t.Helper()
	own := t.TempDir()
	if l.dir == "" {
		l.dir = own
	}
	if l.path == "" {
		l.path = testBinary(t)
	}
	if l.args == nil {
		l.args = []string{l.path}
	}
	l.orders.Rounds = filepath.Join(own, "rounds")
	l.orders.Handed = l.handed != ""
	text, err := json.Marshal(l.orders)
	if err != nil {
		t.Fatal(err)
	}
	// The race detector waits a second before such a program ends, otherwise.
	env := []string{programVar + "=" + string(text), "GORACE=atexit_sleep_ms=0", "LISTENLOCK_TEST_EMPTY="}
	if root, ok := os.LookupEnv("SYSTEMROOT"); ok {
		env = append(env, "SYSTEMROOT="+root) // Windows has no sockets without it
	}
	env = append(env, l.env...)

	holding := func(name, text string) *os.File {
		path := filepath.Join(own, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		file, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { file.Close() })
		return file
	}
	files := []*os.File{holding("stdin", l.stdin), holding("stdout", ""), holding("stderr", "")}
	if l.orders.Handed {
		files = append(files, holding("handed", l.handed))
	}
	process, err := os.StartProcess(l.path, l.args, &os.ProcAttr{Dir: l.dir, Env: env, Files: files})
	if err != nil {
		t.Fatalf("starting %s: %v", l.path, err)
	}
	deadline := time.AfterFunc(time.Minute, func() { _ = process.Kill() })
	state, err := process.Wait()
	deadline.Stop()
	if err != nil {
		t.Fatalf("waiting for %s: %v", l.path, err)
	}
	return ended{
		pid:    process.Pid,
		code:   state.ExitCode(),
		env:    env,
		rounds: roundsIn(t, l.orders.Rounds),
		stdout: read(t, filepath.Join(own, "stdout")),
		stderr: read(t, filepath.Join(own, "stderr")),
	}
}

// testBinary is the file this test runs from.
func testBinary(t *testing.T) string {
	t.Helper()
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func read(t *testing.T, path string) string {
	t.Helper()
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

// roundsIn reads the executions that a start noted, in their order.
func roundsIn(t *testing.T, path string) []round {
	t.Helper()
	var rounds []round
	for decoder := json.NewDecoder(strings.NewReader(read(t, path))); ; {
		var next round
		switch err := decoder.Decode(&next); {
		case errors.Is(err, io.EOF):
			return rounds
		case err != nil:
			t.Fatalf("the rounds of the start: %v", err)
		}
		rounds = append(rounds, next)
	}
}

// ran fails the test unless the program went on past Hold after that many
// executions, without a word on stderr, and gives back what it reported.
func (e ended) ran(t *testing.T, rounds int) report {
	t.Helper()
	var r report
	if e.code != 0 || e.stderr != "" || len(e.rounds) != rounds {
		t.Fatalf("exit %d after %d executions, want 0 after %d; stderr: %s", e.code, len(e.rounds), rounds, e.stderr)
	}
	if err := json.Unmarshal([]byte(e.stdout), &r); err != nil {
		t.Fatalf("the program's report %q: %v", e.stdout, err)
	}
	return r
}

// refused fails the test unless the start ended in the one way a refusal has:
// exit 1, one line on stderr that holds each of says, and, after that many
// executions, nothing of what comes behind Hold. It gives back the line.
func (e ended) refused(t *testing.T, rounds int, says ...string) string {
	t.Helper()
	if e.code != 1 || len(e.rounds) != rounds {
		t.Errorf("exit %d after %d executions, want 1 after %d", e.code, len(e.rounds), rounds)
	}
	if e.stdout != "" {
		t.Errorf("the program went on past Hold: %s", e.stdout)
	}
	line, more, whole := strings.Cut(e.stderr, "\n")
	if !whole || more != "" || !strings.HasPrefix(line, "bridge: "+portsVar+" is set, but ") {
		t.Errorf("stderr is %q, want one line of the bridge's that begins with the variable", e.stderr)
	}
	for _, words := range says {
		if !strings.Contains(line, words) {
			t.Errorf("the line doesn't say %q: %s", words, line)
		}
	}
	return line
}

// without is env less every entry of the two names.
func without(env []string) []string {
	return slices.DeleteFunc(slices.Clone(env), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return name == portsVar || name == lockedVar
	})
}
