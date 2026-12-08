package testverdict

import (
	"errors"
	"strings"
	"testing"
)

// TestNamedVerdictReadsTheEndOfARun: namedVerdict over a helper's captured
// output, plain and covered, and the endings it refuses, a verdict line its
// first ")" does not end, a duplicate and either verdict named for the other
// among them.
func TestNamedVerdictReadsTheEndOfARun(t *testing.T) {
	n, head := "TestHelperProcess", "=== RUN   TestHelperProcess\n    helper_test.go:50: the helper process: run by its tests alone\n"
	run := head + "--- SKIP: " + n + " (0.00s)\n"
	for out, want := range map[string]bool{run + "PASS\n": true, run + "PASS\ncoverage: 0.1% of statements\n": true, strings.ReplaceAll(run+"PASS\n", "\n", "\r\n"): true,
		strings.Replace(run, "SKIP: Test", "SKIP: TestThe", 1) + "PASS\n": false, "=== RUN   " + n + "\nready\n": false, "PASS\n" + run: false,
		run + "ready\nPASS\n": false, run + "PASSED\n": false, run + "PASS\ncoverage: 0.1% of statements\nok\n": false,
		head + "--- SKIP: " + n + " (0.00s\nPASS\n": false, head + "--- SKIP: " + n + " (0.00s) extra\nPASS\n": false,
		head + "--- SKIP: " + n + " (0.00s) extra)\nPASS\n": false, run + "--- SKIP: " + n + " (0.00s)\nPASS\n": false,
		head + "--- PASS: " + n + " (0.00s)\nPASS\n": false} {
		if namedVerdict(out, nil, n, "SKIP") != want || namedVerdict(out, errors.New("exit status 1"), n, "SKIP") ||
			namedVerdict(out, nil, n, "PASS") != strings.Contains(out, "--- PASS: ") {
			t.Errorf("namedVerdict(%q) is not %v, holds with a nonzero exit, or reads SKIP and PASS alike", out, want)
		}
	}
}
