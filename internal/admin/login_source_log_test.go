package admin

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/adminauth"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

// TestAConsoleLoginRefusalLogsItsSourceAndNothingElseOfTheRequest pins the
// console's one line that names a client, and what it names. A failed login,
// and one the limiter refused, are logged at Warn with the source address
// ExtractClientIP gives, which is the limiter's own key (the one address the
// proxy's X-Real-IP and right-most valid X-Forwarded-For name, where
// deployment.adminTLSTerminatedByProxy says a proxy terminates TLS; the
// connection's host otherwise), canonical and without a port, beside the
// username: a security log, the source an operator or fail2ban blocks. Where
// the two headers name two addresses the line has a fixed word in its place,
// which the next test pins.
// B604's second round kept it, as a documented exception to the rule that a
// log line names no client (Codex on the integrated branch asked for that or
// a redaction). Nothing else of the request reaches any line: not the
// password, not the connection's own address and port, not the header's own
// spelling. The last attempt waits out adminauth.RateLimitDelay.
func TestAConsoleLoginRefusalLogsItsSourceAndNothingElseOfTheRequest(t *testing.T) {
	logs := loggingtest.Record(t)
	srv, _, _ := newPublicTestServer(t, "test-password-123")
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	var mu sync.Mutex
	var conns []string
	transport := &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
		if err == nil {
			mu.Lock()
			conns = append(conns, c.LocalAddr().String())
			mu.Unlock()
		}
		return c, err
	}}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport}
	const password = "B604-not-the-password"
	login := func() {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, ts.URL+"/login",
			strings.NewReader(`{"username":"admin","password":"`+password+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "https://bridge.example.com")
		// The proxy's view of the client, in a spelling the line does not keep.
		req.Header.Set("X-Real-IP", "::ffff:203.0.113.7")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("the login answered %d, want 401", resp.StatusCode)
		}
	}
	for i := 0; i < adminauth.RateLimitMaxAttempts; i++ {
		login()
	}
	login() // the limiter's refusal

	counts := map[string]int{}
	for _, rec := range logs.Records() {
		if rec.Message != "admin login failed" && rec.Message != "admin login rate-limited" {
			continue
		}
		counts[rec.Message]++
		attrs := map[string]string{}
		rec.Attrs(func(a slog.Attr) bool {
			attrs[a.Key] = a.Value.String()
			return true
		})
		if rec.Level != slog.LevelWarn || attrs["ip"] != "203.0.113.7" || attrs["username"] != "admin" {
			t.Errorf("%s %q: ip=%q username=%q, want WARN ip=203.0.113.7 username=admin", rec.Level, rec.Message, attrs["ip"], attrs["username"])
		}
	}
	if counts["admin login failed"] != adminauth.RateLimitMaxAttempts || counts["admin login rate-limited"] != 1 {
		t.Errorf("logged %v, want %d failed logins and one the limiter refused", counts, adminauth.RateLimitMaxAttempts)
	}
	mu.Lock()
	seen := append([]string(nil), conns...)
	mu.Unlock()
	if len(seen) == 0 {
		t.Fatal("no connection's address was recorded")
	}
	if got := logs.Carrying(append([]string{password, "::ffff:"}, seen...)...); len(got) != 0 {
		t.Errorf("a line carries the password, the header's own spelling or a connection's address:\n%s", strings.Join(got, "\n"))
	}
}

// TestAConsoleLoginWhoseProxyHeadersNameTwoAddressesLogsNeither: such a login's
// line gives as ip the fixed word it is counted under, and no line at all holds
// either header's address or the connection's host, since none of the three is
// known to be the client's. One login has a wrong password, the other the
// limiter refuses, which waits out adminauth.RateLimitDelay.
func TestAConsoleLoginWhoseProxyHeadersNameTwoAddressesLogsNeither(t *testing.T) {
	logs := loggingtest.Record(t)
	srv, _, limiter := newPublicTestServer(t, signInPassword)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	const realIP, forwardedFor = "198.51.100.10", "203.0.113.7"
	client := clientBehindProxy(ts, realIP, forwardedFor)
	refused := func(which string) {
		t.Helper()
		if got := postLogin(client, ts.URL, "admin", "not the password"); got.err != nil || got.status != http.StatusUnauthorized {
			t.Fatalf("%s = %d %v, want 401", which, got.status, got.err)
		}
	}
	refused("the wrong password")
	useUp(t, limiter, conflictingProxyHeaders, "admin")
	refused("the login past the shared count")

	const source = " ip=" + conflictingProxyHeaders + " username=admin"
	for _, msg := range []string{"admin login failed", "admin login rate-limited"} {
		if got := logs.Lines(msg); len(got) != 1 || !strings.HasPrefix(got[0], "WARN ") || !strings.Contains(got[0], source) {
			t.Errorf("%q was logged as %q, want one line at WARN with%s", msg, got, source)
		}
	}
	host := mustParseURL(t, ts.URL).Hostname()
	if got := logs.Carrying(realIP, forwardedFor, host); len(got) != 0 {
		t.Errorf("a line carries an address of the two headers or the connection's host:\n%s", strings.Join(got, "\n"))
	}
}
