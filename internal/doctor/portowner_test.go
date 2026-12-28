package doctor

import (
	"math"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
)

// withHiddenListener forces the uid arm's answer (hiddenListenerFunc) for a
// test. A host's real answer depends on whether THIS user happens to own a
// listener on the probed port, which flips between platforms and between
// "bound by the test" and "bound by something else" — so the branch has to
// be driven explicitly or the assertion is about the host, not the code.
func withHiddenListener(t *testing.T, owned bool, err error) {
	t.Helper()
	orig := hiddenListenerFunc
	t.Cleanup(func() { hiddenListenerFunc = orig })
	hiddenListenerFunc = func(int) (bool, error) { return owned, err }
}

// withPIDAlive forces pidAliveFunc for a test.
func withPIDAlive(t *testing.T, alive bool) {
	t.Helper()
	orig := pidAliveFunc
	t.Cleanup(func() { pidAliveFunc = orig })
	pidAliveFunc = func(int) bool { return alive }
}

// standInPID is the pid a test records as a bridge of its own choosing, one
// that is not this test process: 4242, or 4243 when the test binary itself
// runs as 4242.
//
// Every such test binds its port in this process, so an owner probe left to
// the host names this process as the port's holder, and a recorded pid equal
// to it reads "bound by our own bridge (pid 4242)": the one answer these
// tests exist to rule out. A freshly booted macOS CI runner hands pids out
// low and in sequence, and two tests that left the probe to the host failed
// there that way on one run (backlog B106). A test that records it still
// forces what the probe says about it (withUnattributedMiss, withOwnerProbe,
// withLsofAnswering, withProcAnswering), so the value is inert and this is
// the second line: TestStandInTestsHoldWhenTheStandInIsThisProcess runs every
// test that reaches it with the stand-in set to the running test binary.
var standInPID = pickStandInPID()

// standInIsSelfEnv makes this test binary, run again by
// TestStandInTestsHoldWhenTheStandInIsThisProcess, record its own pid as the
// stand-in: the collision B106 met by chance, made on every run.
const standInIsSelfEnv = "DOCTOR_TEST_STAND_IN_IS_SELF"

// pickStandInPID is standInPID's value: the running binary's own pid in the
// child run that asks for it, and otherwise 4242 unless that is this
// process.
func pickStandInPID() int {
	if os.Getenv(standInIsSelfEnv) != "" {
		return os.Getpid()
	}
	if os.Getpid() == 4242 {
		return 4243
	}
	return 4242
}

// writePIDFile drops a pidfile holding `pid` and returns its path.
func writePIDFile(t *testing.T, pid int) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "server.pid")
	if err := os.WriteFile(p, []byte(strconv.Itoa(pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// bindPort binds a port for the duration of the test and returns it.
func bindPort(t *testing.T) int {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lis.Close() })
	return lis.Addr().(*net.TCPAddr).Port
}

// withUnattributedMiss forces the owner probe to the miss a capability-bound
// bridge produces: it ran cleanly, did not name the recorded pid, and could
// not rule it out. The tests below record standInPID and hold the port
// themselves, and left to the host the probe answers something else there:
// Windows' listener table names the test process and rules the stand-in
// out, and /proc on Linux rules out a stand-in that is a process of the
// test's own user. Either is a port the recorded bridge demonstrably does
// not hold, which FAILs, and not the arm these tests are about. And where
// the test process is the stand-in, every probe names it as the holder.
func withUnattributedMiss(t *testing.T) {
	t.Helper()
	withOwnerProbe(t, false, ownerSighting{saw: "lsof lists no process listening on this port", blind: "the blind spot"}, nil)
}

// TestPortCheck_LivePIDUnattributableWarns is the fix for the production
// false-FAIL on bridge.ars.md.
//
// The runbook prescribes `setcap cap_net_bind_service=+ep` so a non-root
// service can bind :443. That gives the process dumpable=0, so no
// unprivileged observer can attribute the port to a pid — lsof exits 1
// with no output, which isPIDListeningOnPort correctly reads as "ran,
// matched nothing" → (false, nil). Pre-fix that fell straight through to
// "another process owns this port" against the operator's own healthy
// bridge.
func TestPortCheck_LivePIDUnattributableWarns(t *testing.T) {
	withUnattributedMiss(t)
	withPIDAlive(t, true)
	withHiddenListener(t, false, nil) // can't tell who owns it
	port := bindPort(t)

	c := checkPort(t.Context(), "port-test", port, "", writePIDFile(t, standInPID))
	if c.Status != Warn {
		t.Errorf("bound port, recorded pid alive, owner unattributable: got %v (%s / %s), want warn",
			c.Status, c.Summary, c.Hint)
	}
}

// TestPortCheck_DeadPIDStillFails is the negative control for the test
// above, and the more important of the two: the Warn must be earned by the
// recorded PID being ALIVE, not handed out to every unattributable port.
// A stale pidfile left by a crashed bridge names a dead PID, and a genuine
// conflict on that port has to stay a Fail.
//
// The probe gives the answer it gives above, so liveness is the one thing
// the two tests differ in. Left to the host (until 2026-09-29, backlog
// B106), it failed on a CI run whose test binary was the recorded pid
// (lsof named it as the port's holder: "bound by our own bridge"), and on
// Windows, whose listener table rules the recorded pid out, a check that
// ignored liveness failed this port all the same, so the control could not
// see the regression it exists for.
func TestPortCheck_DeadPIDStillFails(t *testing.T) {
	withUnattributedMiss(t)
	withPIDAlive(t, false)
	withHiddenListener(t, false, nil)
	port := bindPort(t)

	c := checkPort(t.Context(), "port-test", port, "", writePIDFile(t, standInPID))
	if c.Status != Fail {
		t.Errorf("bound port with a STALE pidfile: got %v (%s), want fail — "+
			"the liveness check is what separates 'probably ours' from a real conflict",
			c.Status, c.Summary)
	}
}

// TestPortCheck_LivePIDOwnedByThisUserIsOK pins the upgrade: when the
// last-resort probe CAN say the listener belongs to our uid, that is a
// better answer than the Warn and doctor reports ok.
func TestPortCheck_LivePIDOwnedByThisUserIsOK(t *testing.T) {
	withUnattributedMiss(t)
	withPIDAlive(t, true)
	withHiddenListener(t, true, nil)
	port := bindPort(t)

	c := checkPort(t.Context(), "port-test", port, "", writePIDFile(t, standInPID))
	if c.Status != OK {
		t.Errorf("bound port owned by this user: got %v (%s / %s), want ok", c.Status, c.Summary, c.Hint)
	}
}

// TestPortCheck_OwnerProbeErrorFallsBackToWarn — a mechanism failure in the
// last-resort probe must not be read as a positive match. It lands on the
// same Warn as "asked and got no match".
func TestPortCheck_OwnerProbeErrorFallsBackToWarn(t *testing.T) {
	withUnattributedMiss(t)
	withPIDAlive(t, true)
	withHiddenListener(t, true, os.ErrPermission) // owned=true but errored
	port := bindPort(t)

	c := checkPort(t.Context(), "port-test", port, "", writePIDFile(t, standInPID))
	if c.Status != Warn {
		t.Errorf("owner probe errored: got %v (%s), want warn — an errored probe is not a match",
			c.Status, c.Summary)
	}
}

// TestPIDAlive_SelfAndBounds exercises the REAL platform helper rather than
// the seam, across the assertions that hold on every supported OS: our own
// PID is alive by construction, and the pid-range guards reject values that
// would otherwise truncate into a live process.
//
// The opposite direction — "a reaped child reads dead" — is NOT here,
// because the two implementations do not promise the same thing. On unix
// kill(pid,0) answers ESRCH and the assertion is a kernel contract, so it
// lives in pidalive_notwindows_test.go. On Windows it is neither promised
// nor true: a process object survives as long as ANY handle to it is open,
// so a terminated child stays openable — which doctor_windows.go documents
// as the deliberate fail-soft direction ("erring towards alive costs a
// hint"), and Windows recycles PIDs aggressively on top of that. Asserting
// it there was asserting against the implementation's own contract; it
// failed on windows-latest across four unrelated PRs (#660/#661/#662/#672),
// green on every re-run.
func TestPIDAlive_SelfAndBounds(t *testing.T) {
	if !pidAlive(os.Getpid()) {
		t.Error("pidAlive(self) = false; our own process is alive by construction")
	}
	if pidAlive(0) || pidAlive(-1) {
		t.Error("pidAlive must reject non-positive pids rather than asking the OS about them")
	}

	// Out of range for a pid on any supported platform. This matters most
	// on Windows, where the pid is cast to a DWORD: 4294967297 truncates
	// to 1, a pid that very much exists, so an unbounded cast turns a
	// corrupt pidfile into "alive". readPID parses with strconv.Atoi into
	// an int, so a 64-bit host really can carry this value here; where an
	// int is 32 bits it cannot, and Atoi refuses the pidfile as out of range.
	if pid := int64(math.MaxUint32 + 1); strconv.IntSize == 64 && pidAlive(int(pid)) {
		t.Errorf("pidAlive(%d) = true; a pid past the platform's range must not be truncated into a live one", pid)
	}

	// The EPERM-means-alive branch, which is the one the whole fix leans
	// on: a capability-bound bridge is exactly a live process we may be
	// unable to interrogate. pid 1 (init / launchd) is that case for an
	// unprivileged run — signal 0 returns EPERM while the process plainly
	// exists. Verified reachable here rather than assumed: on this host
	// `p.Signal(syscall.Signal(0))` to pid 1 does return EPERM. Running as
	// root the signal simply succeeds, so the assertion holds either way
	// and needs no skip.
	if runtime.GOOS != "windows" && !pidAlive(1) {
		t.Error("pidAlive(1) = false; a process that exists but cannot be signalled must read as ALIVE, " +
			"or a capability-bound bridge is reported dead and its own port reads as a conflict")
	}
}
