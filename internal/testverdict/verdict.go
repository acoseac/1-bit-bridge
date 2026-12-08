// Package testverdict reads a helper process's verdict, a test binary run
// again for one target, from what its parent captured (B1191, LOWS27). Like
// net/http/httptest it is imported only by tests, so none of it reaches the
// binary.
package testverdict

import (
	"strings"
	"testing"
)

// RequireNamed fails t, with the run's output, unless the run exited 0 printing
// target's verdict line (verdict SKIP or PASS), then the binary's final PASS
// (namedVerdict).
func RequireNamed(t testing.TB, out string, err error, target, verdict string) {
	t.Helper()
	if !namedVerdict(out, err, target, verdict) {
		t.Errorf("the run of %s = %v, want exit 0, its named %s and the final PASS:\n%s", target, err, verdict, out)
	}
}

// namedVerdict holds where a run exited 0 and its output, CRLF read as LF, ends
// with target's verdict line, the first ")" after its duration's "(" ending the
// line, then PASS alone or PASS and one coverage line.
func namedVerdict(out string, err error, target, verdict string) bool {
	_, rest, found := strings.Cut("\n"+strings.TrimSuffix(strings.ReplaceAll(out, "\r\n", "\n"), "\n"), "\n--- "+verdict+": "+target+" (")
	line, rest, _ := strings.Cut(rest, "\n")
	closed := line != "" && strings.IndexByte(line, ')') == len(line)-1
	cov, covered := strings.CutPrefix(rest, "PASS\ncoverage: ")
	return err == nil && found && closed && (rest == "PASS" || covered && !strings.Contains(cov, "\n"))
}
