package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"github.com/acoseac/1-bit-bridge/internal/adminauth"
	"github.com/acoseac/1-bit-bridge/internal/alsa"
	"github.com/acoseac/1-bit-bridge/internal/alsactl"
	"github.com/acoseac/1-bit-bridge/internal/alsapcm"
	"github.com/acoseac/1-bit-bridge/internal/player/lan"
	"github.com/acoseac/1-bit-bridge/internal/tsnet"
)

// TestMain lowers the bcrypt work factor for this package's suite, guards
// every open of a PCM node, and returns first when this process was
// re-exec'd as the fpcalc stand-in or as the bridge itself.
//
// `bridge admin reset-password` and the public-mode startup paths hash real
// passwords, and bcrypt's deliberate ~250 ms is multiplied by roughly eight
// under the race detector. Set once, before any test runs.
//
// The shipped cost is unchanged: adminauth.TestShippedHashCostIsUnchanged pins
// it, and TestNoProductionCodeLowersTheHashCost sweeps every non-test file to
// make sure nothing outside a suite calls this.
//
// Past those returns, before any fixture is made, it unsets every BRIDGE_
// variable the process inherited (sweepBridgeEnv): a fixture's config takes
// a shell's BRIDGE_DATA_DIR over its own dataDir, and a restore then writes
// the database of the installation that names (backlog B1181). A dispatch
// above keeps what its parent gave it, a test sets its own with t.Setenv, and
// an opt-in a test reads is kept for it (optIn).
//
// No test here opens /dev/snd or reads the box's own /proc or /sys: the
// pcm-test harness's tests drive a fake device, the output and DAC binding
// commands read trees the tests lay out, and hostTrees, which the outputs
// builders of serve and bridge doctor read the cards through and the
// commands fall back to, is two empty directories here, set before any
// test runs and never again. The guard refuses any open that reaches
// alsapcm.Open, and the watch any read of the host's trees through the
// alsa readers, and the binary fails on either, so a test that would play
// on, or read, the box it runs on (the owner's Pi has a DAC) fails instead.
//
// Nor does a test bind the host's LAN addresses: hostLAN, the interfaces
// serve's OpenHome surface serves, is a box with none here, so a serve test
// that turns the surface on without its own box (playerOpenHome) binds
// nothing. Nor does one ask the host's own DAC nodes: hostDACNodes, which the
// doctor's player-dac line stats and asks faccessat2 of, refuses and records
// here, as the guard records an open, and the binary fails on either.
//
// Nor does a test turn logtail off for real: logtail.Disable lasts the
// process, so the switch a real node's AbandonStart turns (backlog B830) is a
// stand-in here that counts, a test that means to turn it puts one of its own
// in place for its length, and the binary fails on anything else reaching it.
func TestMain(m *testing.M) {
	// The fingerprint stand-in re-execs this binary as fpcalc, and the
	// updater's tests as the bridge itself (runAsBridge). Each must return
	// before the suite starts, or the child runs every test.
	if os.Getenv(fpcalcStandInEnv) != "" {
		os.Exit(runFpcalcStandIn())
	}
	if os.Getenv(runAsBridgeEnv) != "" {
		os.Exit(runAsBridge())
	}
	// A boot of the backup ticker that the restart loop's test kills.
	if os.Getenv(backupBootEnv) != "" {
		os.Exit(runBackupBoot())
	}
	// A verification with a fault in its write, and one whose check does
	// not end, each a process of its own.
	if os.Getenv(verifyFaultEnv) != "" {
		os.Exit(runVerifyWithFault())
	}
	if os.Getenv(stuckCheckEnv) != "" {
		os.Exit(runStuckCheck())
	}
	if err := sweepBridgeEnv(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	adminauth.SetTestHashCost(bcrypt.MinCost)
	trees, treesDir, err := emptyHostTrees()
	if err != nil {
		fmt.Fprintln(os.Stderr, "the empty trees the suite reads for the host's:", err)
		os.Exit(1)
	}
	hostTrees = trees
	hostLAN = func() ([]lan.Interface, error) { return nil, nil }
	hostDACNodes = dacNodeProbe{
		stat:   func(path string) (dacNode, error) { recordNodeOpen(path); return dacNode{}, errSuiteAsksNoNode },
		access: func(path string) error { recordNodeOpen(path); return errSuiteAsksNoNode },
	}
	stopOpens := alsapcm.GuardNodeOpens(recordNodeOpen)
	stopControls := alsactl.GuardNodeOpens(recordNodeOpen)
	stopReads := alsa.WatchHostReads(recordHostRead)
	// No test installs a unit with the host's service manager, starts a
	// bridge detached or opens a browser: one that runs init's launch path
	// stands in for its host (standInForInitHost), and one that reaches it
	// otherwise is refused and recorded.
	initHost = refusingInitHost()
	var logtailTurned atomic.Int32
	restoreLogtail := tsnet.SetLogtailDisableForTest(func() { logtailTurned.Add(1) })
	code := m.Run()
	restoreLogtail()
	stopControls()
	stopReads()
	stopOpens()
	_ = os.RemoveAll(treesDir)
	if n := logtailTurned.Load(); n > 0 {
		fmt.Fprintf(os.Stderr, "the suite turned logtail's switch %d time(s) with no stand-in of a test's own, which no "+
			"test may: logtail.Disable lasts the process\n", n)
		code = 1
	}
	if opened := nodeOpens(); len(opened) > 0 {
		fmt.Fprintf(os.Stderr, "the suite opened PCM nodes, or asked the doctor's probe of them, which no test may: %q\n", opened)
		code = 1
	}
	if asked := initHostAsked(); len(asked) > 0 {
		fmt.Fprintf(os.Stderr, "the suite asked init's host to %q, which no test may: stand in for it (standInForInitHost)\n", asked)
		code = 1
	}
	if read := hostReads(); len(read) > 0 {
		fmt.Fprintf(os.Stderr, "the suite read the host's own trees, which no test may (%d reads); each read's root and where it was asked:\n", len(read))
		for _, r := range read {
			fmt.Fprintln(os.Stderr, r)
		}
		code = 1
	}
	os.Exit(code)
}

// bridgeOptIns holds, from the suite's start, the value of each BRIDGE_
// variable a test of this package reads as its opt-in (the iOS fixtures'
// export, the DSD goldens' rewrite, a volume that folds case), which
// sweepBridgeEnv unsets with every other BRIDGE_ name.
var bridgeOptIns = map[string]string{"BRIDGE_EXPORT_IOS_FIXTURES": "", writeDSDGoldens: "", "BRIDGE_TEST_CASE_INSENSITIVE_DIR": ""}

// sweepBridgeEnv unsets each variable whose name starts with BRIDGE_ as this
// host compares names (hostName), keeping an opt-in's value in bridgeOptIns;
// its error names the variable it could not unset, never its value.
func sweepBridgeEnv() error {
	for _, kv := range os.Environ() {
		name, value, _ := strings.Cut(kv, "=")
		if !strings.HasPrefix(hostName(name), "BRIDGE_") {
			continue
		}
		if _, ok := bridgeOptIns[hostName(name)]; ok {
			bridgeOptIns[hostName(name)] = value
		}
		if err := os.Unsetenv(name); err != nil {
			return fmt.Errorf("the suite could not unset %s, which it inherited: %w", name, err)
		}
	}
	return nil
}

// hostName is name as this host compares environment names: as it is, and
// on Windows, which compares them without regard to case, upper-cased.
func hostName(name string) string {
	if runtime.GOOS == "windows" {
		return strings.ToUpper(name)
	}
	return name
}

// optIn is the value of name, one of bridgeOptIns, for a test of this
// package: what the test set itself, "" included, else what the suite
// inherited. It asks name of the environment either way, once m.Run has
// started, so the test cache keys a run on it.
func optIn(name string) string {
	if v, ok := os.LookupEnv(name); ok {
		return v
	}
	return bridgeOptIns[name]
}

// emptyHostTrees makes the two empty directories the suite reads in place
// of the host's /proc and /sys, in a directory of their own, dir, which
// TestMain removes by the name MkdirTemp gave it.
func emptyHostTrees() (trees outputTrees, dir string, err error) {
	dir, err = os.MkdirTemp("", "bridge-host-trees-")
	if err != nil {
		return outputTrees{}, "", err
	}
	trees = outputTrees{proc: filepath.Join(dir, "proc"), sysfs: filepath.Join(dir, "sys")}
	for _, d := range []string{trees.proc, trees.sysfs} {
		if err := os.Mkdir(d, 0o755); err != nil {
			_ = os.RemoveAll(dir)
			return outputTrees{}, "", err
		}
	}
	return trees, dir, nil
}

// openedNodes are the nodes the guard refused, for TestMain and the tests
// that assert a command opened none; readRoots are the host trees the
// watch refused, each with the stack that asked for it, since a read names
// no test.
var (
	openedNodesMu sync.Mutex
	openedNodes   []string
	readRootsMu   sync.Mutex
	readRoots     []string
)

// recordHostRead is the watch's report: it refuses the read.
func recordHostRead(root string) error {
	readRootsMu.Lock()
	defer readRootsMu.Unlock()
	readRoots = append(readRoots, root+"\n"+string(debug.Stack()))
	return errors.New("this test binary reads no host tree: " + root)
}

// hostReads returns the host trees the watch refused so far.
func hostReads() []string {
	readRootsMu.Lock()
	defer readRootsMu.Unlock()
	return append([]string(nil), readRoots...)
}

// errSuiteAsksNoNode is the suite's answer to the doctor's probe of a DAC
// node (hostDACNodes): no test asks the host's.
var errSuiteAsksNoNode = errors.New("this test binary asks no host's DAC node")

// recordNodeOpen is the guard's report.
func recordNodeOpen(path string) {
	openedNodesMu.Lock()
	defer openedNodesMu.Unlock()
	openedNodes = append(openedNodes, path)
}

// nodeOpens returns the nodes the guard refused so far.
func nodeOpens() []string {
	openedNodesMu.Lock()
	defer openedNodesMu.Unlock()
	return append([]string(nil), openedNodes...)
}
