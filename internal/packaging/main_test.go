package packaging

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
)

// launchedMarkerEnv, where it is set, says that this run of the test binary is
// the program the Startup launcher started
// (TestTheStartupLauncherStartsABridgeInAFolderBeyondASCII), and names the file
// it writes its arguments to.
const launchedMarkerEnv = "PACKAGING_TEST_LAUNCHED_MARKER"

// TestMain ends such a run before the suite: the launcher waits for nothing it
// starts, so a run that went on would go through every test, the one that
// started it included, and start more of itself.
func TestMain(m *testing.M) {
	if marker, launched := os.LookupEnv(launchedMarkerEnv); launched {
		os.Exit(runLaunched(marker))
	}
	os.Exit(m.Run())
}

// runLaunched writes the arguments the launcher gave this run to marker, one a
// line and whole or not at all, and returns its exit code. A suite that
// inherited the variable has other arguments: it writes nothing and fails,
// where it would otherwise pass with no test run.
func runLaunched(marker string) int {
	if len(os.Args) < 2 || os.Args[1] != "serve" {
		fmt.Fprintf(os.Stderr, "no test runs where %s is set, and the launcher did not start this run: %q\n", launchedMarkerEnv, os.Args)
		return 1
	}
	if err := atomicwrite.WriteBytesInExisting(marker, []byte(strings.Join(os.Args[1:], "\n")), ".launched-"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}
