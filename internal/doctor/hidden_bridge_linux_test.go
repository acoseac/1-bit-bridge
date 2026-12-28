//go:build linux

package doctor

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// undumpableChildEnv makes this test binary, run again by one of the tests
// below, the process they record as a capability-bound bridge
// (runUndumpable). Its value is the child's mode: "listen" or "idle".
const undumpableChildEnv = "DOCTOR_TEST_UNDUMPABLE_CHILD"

// undumpableReady opens the line the child prints once it is ready, before
// the port it listens on (0 for none).
const undumpableReady = "undumpable child ready, port "

// startUndumpable runs this test binary again as a process of this user that
// makes itself non-dumpable, as a binary granted cap_net_bind_service runs,
// and listens on a loopback port when listen is set. It returns the child's
// pid and that port (0 when it listens on none).
//
// prctl(PR_SET_DUMPABLE, 0) is what the capability does to the process
// here, measured on dido's kernel: /proc/<pid>/fd becomes root's, mode
// 0500, so its own user gets EACCES listing it, and root without
// CAP_SYS_PTRACE (a container's) lists it and reads none of its links. So
// the bridge the NUC runs can be stood in for without setcap, which no test
// can count on.
//
// The child holds until its stdin reaches EOF: the test's cleanup kills it
// first, and if this binary dies before that, the pipe closes and the child
// exits by itself. It runs a collection before it says it is ready
// (collectBeforeReady).
func startUndumpable(t *testing.T, listen bool) (pid, port int) {
	t.Helper()
	return startUndumpableAs(t, -1, listen)
}

// startUndumpableAs is startUndumpable with the child running as uid, and
// the gid of the same number, which takes root; a negative uid leaves it
// this process's. The child drops to it itself (dropToChildUID).
func startUndumpableAs(t *testing.T, uid int, listen bool) (pid, port int) {
	t.Helper()
	return startUndumpableIn(t, uid, "", listen)
}

// startUndumpableIn is startUndumpableAs with the child in the cgroup whose
// directory is cgroupDir, which it moves itself into before it listens
// (joinChildCgroup); "" leaves it in this process's.
func startUndumpableIn(t *testing.T, uid int, cgroupDir string, listen bool) (pid, port int) {
	t.Helper()
	mode := "idle"
	if listen {
		mode = "listen"
	}
	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$")
	cmd.Env = append(os.Environ(), undumpableChildEnv+"="+mode)
	if uid >= 0 {
		cmd.Env = append(cmd.Env, childUIDEnv+"="+strconv.Itoa(uid))
	}
	if cgroupDir != "" {
		cmd.Env = append(cmd.Env, childCgroupEnv+"="+cgroupDir)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	// The writer is dropped here and still stays open: cmd keeps it
	// (parentIOPipes) and closes it only in Wait, once the child has
	// exited, or on a failed Start. The cleanup below holds cmd, so no
	// finalizer can close it early. internal/proctest's held shells rely
	// on the same thing.
	if _, err := cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	sc := bufio.NewScanner(out)
	for sc.Scan() {
		if p, ok := strings.CutPrefix(sc.Text(), undumpableReady); ok {
			port, err := strconv.Atoi(p)
			if err != nil {
				t.Fatalf("the child's ready line names no port: %q", sc.Text())
			}
			return cmd.Process.Pid, port
		}
	}
	t.Fatalf("the undumpable child exited before it was ready: %s", stderr.String())
	return 0, 0
}

// runUndumpable is the child's side of startUndumpable. It never returns.
//
// The listener is kept alive past the wait, as runListeningChild keeps its
// own: net closes a listener nothing references from a finalizer, so a
// collection while the child waits would otherwise free the port the test
// records as the bridge's, or as the holder's.
func runUndumpable(mode string) {
	joinChildCgroup()
	dropToChildUID()
	if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
		fmt.Fprintln(os.Stderr, "prctl(PR_SET_DUMPABLE, 0):", err)
		os.Exit(1)
	}
	var l net.Listener
	port := 0
	if mode == "listen" {
		var err error
		if l, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		port = l.Addr().(*net.TCPAddr).Port
	}
	collectBeforeReady()
	fmt.Printf("%s%d\n", undumpableReady, port)
	_, _ = io.Copy(io.Discard, os.Stdin)
	runtime.KeepAlive(l)
	os.Exit(0)
}

// TestAnUndumpableChildKeepsItsPortThroughACollection is
// TestAListeningChildKeepsItsPortThroughACollection for the capability-bound
// stand-in, whose listener is the bridge's or the holder's in every test
// here. Until the KeepAlive, only a local nothing read after the port held
// it, so a collection while the child waited would have closed it, and the
// test would have graded a free port.
func TestAnUndumpableChildKeepsItsPortThroughACollection(t *testing.T) {
	if mode := os.Getenv(undumpableChildEnv); mode != "" {
		runUndumpable(mode)
	}
	_, port := startUndumpable(t, true)
	requirePortHeld(t, port)
}

// childUIDEnv makes a child of these tests drop to the uid it names, and the
// gid of the same number, before anything else (dropToChildUID).
const childUIDEnv = "DOCTOR_TEST_CHILD_UID"

// childCgroupEnv makes a child of these tests move itself into the cgroup
// whose directory it names, first of all, while it still has the
// credentials that takes (joinChildCgroup).
const childCgroupEnv = "DOCTOR_TEST_CHILD_CGROUP"

// joinChildCgroup moves this process, a child of these tests, into the
// cgroup childCgroupEnv names, if any, by writing "0" (the writer) into its
// cgroup.procs. It runs before the child listens, so its listener is
// created in that cgroup: the socket keeps the cgroup it was created in.
func joinChildCgroup() {
	dir := os.Getenv(childCgroupEnv)
	if dir == "" {
		return
	}
	if err := os.WriteFile(filepath.Join(dir, "cgroup.procs"), []byte("0"), 0); err != nil {
		fmt.Fprintf(os.Stderr, "join cgroup %s: %v\n", dir, err)
		os.Exit(1)
	}
}

// dropToChildUID drops this process, a child of these tests, to the uid
// childUIDEnv names, if any, and the gid of the same number, with no
// supplementary groups.
//
// The child does it itself, after exec, rather than the parent asking for it
// (SysProcAttr.Credential): Go forks with CLONE_VM (syscall/exec_linux.go
// adds CLONE_VFORK|CLONE_VM unless a user namespace is asked for), so a
// child that changes its credentials before exec does so on the memory it
// still shares with its parent, and the kernel resets that memory's
// dumpable flag, the PARENT's, to fs.suid_dumpable. Measured on dido, where
// it is 2: after one such child the test process read dumpable=2, so root
// without CAP_SYS_PTRACE (a container's) could no longer read its
// descriptors, and the later tests that attribute a port to it failed, only
// when run as root.
func dropToChildUID() {
	v := os.Getenv(childUIDEnv)
	if v == "" {
		return
	}
	uid, err := strconv.Atoi(v)
	if err == nil {
		err = syscall.Setgroups(nil)
	}
	if err == nil {
		err = syscall.Setgid(uid)
	}
	if err == nil {
		err = syscall.Setuid(uid)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "drop to uid %s: %v\n", v, err)
		os.Exit(1)
	}
}

// dumpable is this process's dumpable flag (prctl(PR_GET_DUMPABLE)).
func dumpable(t *testing.T) int {
	t.Helper()
	d, err := unix.PrctlRetInt(unix.PR_GET_DUMPABLE, 0, 0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// hiddenFrom reports whether this user cannot read every one of pid's
// descriptors, as the owner probe reads them: where it can (root holding
// CAP_SYS_PTRACE), the probe answers from them and the census is not asked.
func hiddenFrom(t *testing.T, pid int) bool {
	t.Helper()
	fdDir := filepath.Join("/proc", strconv.Itoa(pid), "fd")
	entries, err := os.ReadDir(fdDir)
	if err != nil {
		return true
	}
	for _, e := range entries {
		if _, err := os.Readlink(filepath.Join(fdDir, e.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return true
		}
	}
	return false
}

// TestPortCheckFailsAPortAHiddenBridgeIsRuledOutOfByItsHolder is row L6 of
// #1028's matrix on the real kernel: the recorded bridge runs with
// dumpable=0, as the NUC's bridge granted cap_net_bind_service does, and
// holds no port of ours, and the port its config was edited to is held by
// another process of the same user (this one). The uid arm answered ok for
// that process's listener, `bridge doctor --config` exited 0, and the
// restart could not bind.
//
// No probe can read the bridge's descriptors, but this process's can be
// read, and it holds every socket listening on the port. An inode names one
// socket, and the bridge shares no listener, so none of them is the
// bridge's, and the port FAILs as another process's.
func TestPortCheckFailsAPortAHiddenBridgeIsRuledOutOfByItsHolder(t *testing.T) {
	if mode := os.Getenv(undumpableChildEnv); mode != "" {
		runUndumpable(mode)
	}
	realProbeUsesTheTestDeadline(t)
	bridge, _ := startUndumpable(t, false)
	port := bindPort(t)
	c := checkPort(t.Context(), "port-test", port, "", writePIDFile(t, bridge))
	if c.Status != Fail {
		t.Fatalf("got %v (%s / %s), want fail", c.Status, c.Summary, c.Hint)
	}
	if !strings.Contains(c.Hint, "stop the process that holds the port") || strings.Contains(c.Hint, "this is expected") {
		t.Errorf("the FAIL must say to stop the holder, and not call the port expected: %s", c.Hint)
	}
	if !hiddenFrom(t, bridge) {
		t.Skip("this user reads the stand-in's descriptors (root with CAP_SYS_PTRACE), so they rule it out, not the census")
	}
	if want := fmt.Sprintf("/proc shows every socket listening on this port held by pid %d", os.Getpid()); !strings.Contains(c.Hint, want) {
		t.Errorf("the hint does not give the census:\n got %s\nwant …%s…", c.Hint, want)
	}
}

// TestPortCheckKeepsAHiddenBridgeOnItsOwnPortOK is row L2 on the real
// kernel, the NUC's ordinary state: the recorded bridge, running with
// dumpable=0, holds the port itself. No probe can read it, no process this
// user can read holds its listener, and the listener runs as this user, so
// the uid arm answers ok, as it has since #640.
func TestPortCheckKeepsAHiddenBridgeOnItsOwnPortOK(t *testing.T) {
	if mode := os.Getenv(undumpableChildEnv); mode != "" {
		runUndumpable(mode)
	}
	realProbeUsesTheTestDeadline(t)
	bridge, port := startUndumpable(t, true)
	c := checkPort(t.Context(), "port-test", port, "", writePIDFile(t, bridge))
	if c.Status != OK {
		t.Fatalf("got %v (%s / %s), want ok", c.Status, c.Summary, c.Hint)
	}
	if !hiddenFrom(t, bridge) {
		t.Skip("this user reads the stand-in's descriptors (root with CAP_SYS_PTRACE), so the probe names it and the uid arm is not asked")
	}
	if want := "in use by a process running as this user"; !strings.HasPrefix(c.Summary, want) {
		t.Errorf("got %q, want the uid arm's %q…", c.Summary, want)
	}
}

// TestChosenPortRefusalOfAPortAHiddenBridgeIsRuledOutOf is L6's facts over
// an install whose config did not load (checkChosenPort). It refused the
// port before; the hint offered stopping the recorded bridge as a way
// through, which frees nothing when that bridge holds none of the port's
// sockets.
func TestChosenPortRefusalOfAPortAHiddenBridgeIsRuledOutOf(t *testing.T) {
	if mode := os.Getenv(undumpableChildEnv); mode != "" {
		runUndumpable(mode)
	}
	realProbeUsesTheTestDeadline(t)
	bridge, _ := startUndumpable(t, false)
	c := checkChosenPort(t.Context(), "port-test", bindPort(t), "", writePIDFile(t, bridge))
	if c.Status != Fail {
		t.Fatalf("got %v (%s / %s), want fail", c.Status, c.Summary, c.Hint)
	}
	if strings.Contains(c.Hint, "stop that bridge and re-run") || !strings.Contains(c.Hint, "stop the process that holds the port") {
		t.Errorf("the bridge holds none of the port's sockets, so stopping it frees nothing: %s", c.Hint)
	}
}

// TestHiddenListenerOfThisUserOnTheKernel is the uid arm itself against the
// kernel's tables: a listener this user created that a process it can read
// holds (this one's) is that process's, and not counted; one held only by a
// process hidden from it (the stand-in's) is counted. The first is what the
// arm answered ok for in row L6.
func TestHiddenListenerOfThisUserOnTheKernel(t *testing.T) {
	if mode := os.Getenv(undumpableChildEnv); mode != "" {
		runUndumpable(mode)
	}
	own := bindPort(t)
	sockets, _, err := listenerSockets(procNetTCPFiles, own)
	if err != nil || len(sockets) != 1 {
		t.Fatalf("the socket tables list %v for this process's listener on :%d (err %v), want one socket", sockets, own, err)
	}
	for s, uid := range sockets {
		if uid != os.Getuid() {
			t.Fatalf("this process's listener %s runs as uid %d in the tables, not this user (%d)", s, uid, os.Getuid())
		}
	}
	if hidden, err := hiddenListenerOfThisUser(own); err != nil || hidden {
		t.Errorf("this process's own listener: hidden %v, err %v; want not hidden, since this user reads its holder", hidden, err)
	}
	bridge, port := startUndumpable(t, true)
	if !hiddenFrom(t, bridge) {
		t.Skip("this user reads the stand-in's descriptors (root with CAP_SYS_PTRACE)")
	}
	if hidden, err := hiddenListenerOfThisUser(port); err != nil || !hidden {
		t.Errorf("the stand-in's listener: hidden %v, err %v; want hidden, since no process this user reads holds it", hidden, err)
	}
}

// TestAHiddenBridgesStatusShowsTheUIDItsListenerCarries pins, on the real
// kernel, the two facts the census's second half rests on, for a process
// with dumpable=0 (the stand-in for a bridge granted cap_net_bind_service):
// its /proc/<pid>/status reads where its descriptors may not, and the fsuid
// there is the uid the socket tables give the listener it created. The
// census rules such a process out of a port whose listeners another uid
// created, so a disagreement here would FAIL the bridge's own port.
func TestAHiddenBridgesStatusShowsTheUIDItsListenerCarries(t *testing.T) {
	if mode := os.Getenv(undumpableChildEnv); mode != "" {
		runUndumpable(mode)
	}
	bridge, port := startUndumpable(t, true)
	uid := pidFSUID("/proc", bridge)
	if uid != os.Getuid() {
		t.Fatalf("pid %d's status shows fsuid %d; want this user's, %d", bridge, uid, os.Getuid())
	}
	sockets, _, err := listenerSockets(procNetTCPFiles, port)
	if err != nil || len(sockets) != 1 {
		t.Fatalf("the socket tables list %v for the stand-in's listener on :%d (err %v), want one socket", sockets, port, err)
	}
	for s, creator := range sockets {
		if creator != uid {
			t.Errorf("the stand-in's listener %s was created by uid %d in the tables; its status shows %d", s, creator, uid)
		}
	}
}

// portCheckChildEnv makes this test binary, run again by
// TestPortCheckFailsAPortAnotherUIDHoldsBesideAHiddenBridge, the doctor run:
// it checks the port its value names against the pid file it names
// ("<port> <pid file>") and prints the Check as JSON.
const portCheckChildEnv = "DOCTOR_TEST_PORT_CHECK_CHILD"

// runPortCheck is the port-check child's side. It never returns.
func runPortCheck(t *testing.T, spec string) {
	dropToChildUID()
	portText, pidFile, ok := strings.Cut(spec, " ")
	port, err := strconv.Atoi(portText)
	if !ok || err != nil {
		fmt.Fprintln(os.Stderr, "bad port-check spec:", spec)
		os.Exit(1)
	}
	// The child is a fresh process, so a probeLimit set in the parent
	// does not reach this checkPort.
	realProbeUsesTheTestDeadline(t)
	if err := json.NewEncoder(os.Stdout).Encode(checkPort(t.Context(), "port-test", port, "", pidFile)); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

// TestPortCheckFailsAPortAnotherUIDHoldsBesideAHiddenBridge is row L7 of
// #1030's matrix on the real kernel: the recorded bridge runs with
// dumpable=0 (the stand-in for a bridge granted cap_net_bind_service), and
// the port its config was edited to is held by a process of ANOTHER user,
// which doctor, run as the bridge's user, cannot read either. Nothing ruled
// the bridge out, the check warned, `bridge doctor --config` exited 0, and
// the restart could not bind.
//
// The listener's row gives the uid that created it, and the bridge's status
// gives the uid it runs as, which differ, so the listener is not the
// bridge's and the port FAILs. It takes root, to run the holder, the bridge
// and doctor as two users that are not this process's; doctor runs as the
// bridge's user, as the runbook says to, so root's own view plays no part.
func TestPortCheckFailsAPortAnotherUIDHoldsBesideAHiddenBridge(t *testing.T) {
	if mode := os.Getenv(undumpableChildEnv); mode != "" {
		runUndumpable(mode)
	}
	if spec := os.Getenv(portCheckChildEnv); spec != "" {
		runPortCheck(t, spec)
	}
	if os.Geteuid() != 0 {
		t.Skip("needs root, to run processes as two users other than this one")
	}
	const bridgeUID, holderUID = 4071, 4072
	before := dumpable(t)
	_, port := startUndumpableAs(t, holderUID, true)
	bridge, _ := startUndumpableAs(t, bridgeUID, false)
	c := checkPortAs(t, bridgeUID, port, bridge)
	if c.Status != Fail {
		t.Fatalf("got %v (%s / %s), want fail", c.Status, c.Summary, c.Hint)
	}
	want := fmt.Sprintf("/proc shows every socket listening on this port created by uid %d, while pid %d runs as uid %d",
		holderUID, bridge, bridgeUID)
	if !strings.Contains(c.Hint, want) || !strings.Contains(c.Hint, "stop the process that holds the port") {
		t.Errorf("the hint does not give the creator, or does not say to stop the holder:\n got %s\nwant …%s…", c.Hint, want)
	}
	if after := dumpable(t); after != before {
		t.Errorf("this process's dumpable flag went from %d to %d while its children took other uids, "+
			"which keeps its descriptors from root without CAP_SYS_PTRACE in every later test (dropToChildUID)", before, after)
	}
}

// checkPortAs runs checkPort in a child of this test binary as uid, and the
// gid of the same number, against a pid file naming bridge, and returns the
// Check it printed. Taking another uid takes root; the child drops to it
// itself (dropToChildUID), so this process's dumpable flag stays as it is.
func checkPortAs(t *testing.T, uid, port, bridge int) Check {
	t.Helper()
	pidFile := filepath.Join(sharedDir(t), "server.pid")
	if err := os.WriteFile(pidFile, []byte(strconv.Itoa(bridge)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	args := []string{"-test.run=^" + t.Name() + "$"}
	// The child's checkPort runs under realProbeUsesTheTestDeadline, which
	// reads t.Deadline(): started without -test.timeout the child has none
	// and keeps the 2s production bound, so a slow lsof on a loaded runner
	// would still degrade its verdict. Hand it this test's time, less a
	// reserve so the child reports its own hang first (the
	// stand_in_pid_test.go pattern; CodeRabbit on #1195).
	if deadline, ok := t.Deadline(); ok {
		if left := time.Until(deadline) - 10*time.Second; left > 0 {
			args = append(args, fmt.Sprintf("-test.timeout=%s", left))
		}
	}
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append(os.Environ(), portCheckChildEnv+"="+strconv.Itoa(port)+" "+pidFile,
		childUIDEnv+"="+strconv.Itoa(uid))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("the doctor run as uid %d: %v\n%s", uid, err, stderr.String())
	}
	var c Check
	if err := json.Unmarshal(out, &c); err != nil {
		t.Fatalf("the doctor run printed %q: %v", out, err)
	}
	return c
}

// sharedDir makes a directory any user can search, for a file a child of
// another uid reads: t.TempDir's parents are 0700 and the test's own.
func sharedDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "doctor-uid-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}
