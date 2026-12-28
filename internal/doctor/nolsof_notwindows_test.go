//go:build !windows

package doctor

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// withoutLsof puts the package in the state resolveLsof leaves on a host
// with no lsof: lsofPath empty. That is the resolution itself rather than
// a predicate about it, so a test using it takes the branch such a host
// takes. The stock golang image has no lsof, nor do Debian and Ubuntu
// minimal installs (the package is Priority: standard) or their container
// images. Every CI runner has one, which is why a verdict that depended on
// it was seen only in a container run.
func withoutLsof(t *testing.T) {
	t.Helper()
	orig := lsofPath
	t.Cleanup(func() { lsofPath = orig })
	lsofPath = ""
}

// lsofResolved reports whether this host has an lsof the probe runs, the
// state withoutLsof takes away. Windows answers false: it has its own probe.
func lsofResolved() bool { return lsofPath != "" }

// withProcAnswering forces what the /proc attribution answers
// (procOwnerFunc), which the owner probe asks where no lsof resolved and
// after an lsof miss. A test that records a pid of its own choosing needs
// it: on Linux that pid may be a live process of the test's own user, whose
// descriptors /proc reads and rules out, and the verdict would then be the
// host's rather than the test's.
func withProcAnswering(t *testing.T, found bool, seen ownerSighting, err error) {
	t.Helper()
	orig := procOwnerFunc
	t.Cleanup(func() { procOwnerFunc = orig })
	procOwnerFunc = func(context.Context, int, int) (bool, ownerSighting, error) { return found, seen, err }
}

// procCannotTell is a /proc answer that neither finds the pid nor rules it
// out: its descriptors are hidden from this user, as another user's are, or
// a capability-bound binary's.
var procCannotTell = ownerSighting{saw: "/proc does not let this user read pid 4242's descriptors", blind: "the blind spot"}

// procRulesOut is a /proc answer that rules the pid out: every one of its
// descriptors read, and none a listener on the port.
var procRulesOut = ownerSighting{saw: "/proc shows no descriptor of pid 4242 listening on this port", ruledOut: true}

// TestPortCheckWithoutLsofFailsAPortNoLiveBridgeOfOursHolds.
//
// checkPort used to end in `if !portProbeAvailable() { return warn(…) }`,
// goreview F9's answer to a live bridge the probe could not attribute
// (#429). #640's liveness arm has answered that case since: a recorded pid
// that is alive, and that the probe cannot rule out, gets ok or warn before
// anything falls through. So what
// still reached the fallback was a bound port with no live pid of ours to
// attribute it to. lsof could not change that answer (with no pid it is
// never asked, and a dead pid holds nothing for it to find), yet its
// absence turned the Fail into a warn, and `bridge init` on such a host
// saved a port another process held. Its second port pass clears
// OwnPIDFile and a first install has none: #970's defect, back on every
// host without lsof.
func TestPortCheckWithoutLsofFailsAPortNoLiveBridgeOfOursHolds(t *testing.T) {
	for _, tc := range []struct {
		name    string
		pidFile func(t *testing.T) string
	}{
		// The caller saying no bridge of ours can hold the port: init's
		// second pass, a first install, `bridge doctor` with no config.
		{"no pid file given", func(*testing.T) string { return "" }},
		// A stopped bridge: serve removes its pid file on the way out.
		{"pid file absent", func(t *testing.T) string {
			return filepath.Join(t.TempDir(), "server.pid")
		}},
		// A bridge that stopped without removing it. #640 pinned this
		// one as a Fail, with the probe forced available. What /proc says
		// about the stand-in is forced as the test below forces it: left
		// to the host, on Linux it reads this process's descriptors
		// wherever this process is the stand-in, and names it the port's
		// holder (backlog B106).
		{"recorded pid not running", func(t *testing.T) string {
			withProcAnswering(t, false, procCannotTell, nil)
			withPIDAlive(t, false)
			return writePIDFile(t, standInPID)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withoutLsof(t)
			port := bindPort(t)
			c := checkPort(t.Context(), "port-test", port, "", tc.pidFile(t))
			if c.Status != Fail {
				t.Errorf("bound port, no live pid of ours, no lsof: got %v (%s / %s), want fail",
					c.Status, c.Summary, c.Hint)
			}
		})
	}
}

// TestPortCheckWithoutLsofStillAnswersALiveRecordedPID is the control for
// the test above: taking the fallback out must not make every bound port
// on such a host a Fail. A recorded pid that is alive still reaches #640's
// arm, which answers for a live bridge the probe cannot attribute, with or
// without lsof. What /proc says about the pid is forced, since the stand-in
// may be a readable process of this user on a Linux host: a pid /proc rules
// out is not a bridge the probe cannot attribute, and its port FAILs,
// whoever the listener runs as.
func TestPortCheckWithoutLsofStillAnswersALiveRecordedPID(t *testing.T) {
	for _, tc := range []struct {
		name  string
		proc  ownerSighting
		owned bool
		want  Status
	}{
		{"listener owned by this user", procCannotTell, true, OK},
		{"owner not attributable", procCannotTell, false, Warn},
		{"recorded pid ruled out, listener owned by this user", procRulesOut, true, Fail},
		{"recorded pid ruled out, owner not attributable", procRulesOut, false, Fail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withoutLsof(t)
			withProcAnswering(t, false, tc.proc, nil)
			withPIDAlive(t, true)
			withHiddenListener(t, tc.owned, nil)
			port := bindPort(t)
			c := checkPort(t.Context(), "port-test", port, "", writePIDFile(t, standInPID))
			if c.Status != tc.want {
				t.Errorf("bound port, recorded pid alive, no lsof: got %v (%s / %s), want %v",
					c.Status, c.Summary, c.Hint, tc.want)
			}
		})
	}
}

// TestPortCheckWithoutLsofAttributesALiveBridgeFromProc: on Linux the
// attribution itself does not need lsof. isPIDListeningOnPort reads the
// same kernel tables lsof does (pidListensOnPort), so a live bridge that
// holds its port is named as ours, rather than reaching the liveness arm's
// uid answer, whose wording blames a capability-bound binary for what was
// a missing tool.
func TestPortCheckWithoutLsofAttributesALiveBridgeFromProc(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("attribution without lsof reads /proc, which only Linux has")
	}
	withoutLsof(t)
	c := checkPort(t.Context(), "port-test", bindPort(t), "", writePIDFile(t, os.Getpid()))
	if c.Status != OK || !strings.Contains(c.Summary, "bound by our own bridge") {
		t.Errorf("our own listener, no lsof: got %v (%s), want ok \"bound by our own bridge\"", c.Status, c.Summary)
	}
}

// TestChosenPortWithoutLsofRecognisesTheRecordedBridge is the reported
// case on a Linux host without lsof, which the stock golang image, and
// Debian's and Ubuntu's minimal installs, are. checkChosenPort excuses a
// port only when the recorded bridge is seen listening on it; were seeing
// it to need lsof, the re-init that replaces a broken config would refuse
// the bridge's own port here and go through where lsof is installed.
func TestChosenPortWithoutLsofRecognisesTheRecordedBridge(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("attribution without lsof reads /proc, which only Linux has")
	}
	withoutLsof(t)
	c := checkChosenPort(t.Context(), "port-test", bindPort(t), "", writePIDFile(t, os.Getpid()))
	if c.Status != OK {
		t.Errorf("the recorded bridge holds the port, no lsof: got %v (%s / %s), want ok", c.Status, c.Summary, c.Hint)
	}
}
