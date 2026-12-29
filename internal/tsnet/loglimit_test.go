package tsnet

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	"tailscale.com/tsnet"
)

// A node that waits for days repeats itself (backlog B1982): upstream prints
// the sign-in link every five seconds, and its backend says of each attempt
// that it failed. Each test drives the two printers a start hands the upstream
// node, and reads what reached the bridge's log.

const (
	// upstreamSignIn is the line upstream prints while the node waits for its
	// sign-in (tsnet.go, printAuthURLLoop).
	upstreamSignIn = "To start this tsnet server, restart with TS_AUTHKEY set, or go to: %s"
	// The two links differ in a run of digits alone, as two ports do: each is a
	// link of its own.
	oneLink     = "https://login.tailscale.com/a/1234567890ab"
	anotherLink = "https://login.tailscale.com/a/2345678901ab"
)

// testClock is the time a loggedNode's limiters read.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) pass(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// loggedNode is a Server that has started a node, the upstream server that
// start configured, the clock its limiters read and every line it logged.
type loggedNode struct {
	*Server
	upstream *tsnet.Server
	clock    *testClock
	said     *loggingtest.Recorder
}

// startLoggedNode starts one. around, when set, wraps the log's handler.
func startLoggedNode(t *testing.T, around func(slog.Handler) slog.Handler) *loggedNode {
	t.Helper()
	n := &loggedNode{
		Server: newFakeNodeServer(t, &fakeNode{}),
		clock:  &testClock{t: time.Date(2026, 12, 28, 8, 0, 0, 0, time.UTC)},
		said:   loggingtest.NewRecorder(),
	}
	h := n.said.Logger().Handler()
	if around != nil {
		h = around(h)
	}
	n.log = slog.New(h)
	n.links.now, n.lines.now = n.clock.now, n.clock.now
	n.newNode = func(ts *tsnet.Server) node {
		n.upstream = ts
		return &fakeNode{}
	}
	if err := n.Start(context.Background()); err != nil {
		t.Fatalf("Start = %v, want nil", err)
	}
	return n
}

// mustHaveWritten fails the test unless the log holds the line text want times.
func (n *loggedNode) mustHaveWritten(t *testing.T, when, text string, want int) {
	t.Helper()
	if got := len(n.said.Lines(text)); got != want {
		t.Errorf("%s the log holds %q %d time(s), want %d", when, text, got, want)
	}
}

// TestASignInLinkIsWrittenOnceAnHour: the link is written when it is new and,
// for somebody who looks later, again once an hour has passed. AuthURL is
// always the link printed last. A line with no link is written every time.
func TestASignInLinkIsWrittenOnceAnHour(t *testing.T) {
	n := startLoggedNode(t, nil)
	line := func(link string) string { return fmt.Sprintf(upstreamSignIn, link) }
	says := func(link string) {
		t.Helper()
		n.upstream.UserLogf(upstreamSignIn, link)
		if got := n.AuthURL(); got != link {
			t.Fatalf("AuthURL = %q right after the node printed %q", got, link)
		}
	}

	for range 1000 {
		says(oneLink)
		n.clock.pass(3 * time.Second)
	}
	n.mustHaveWritten(t, "after 50 minutes", line(oneLink), 1)
	n.clock.pass(10*time.Minute - time.Nanosecond)
	says(oneLink)
	n.mustHaveWritten(t, "just before the hour", line(oneLink), 1)
	n.clock.pass(time.Nanosecond)
	says(oneLink)
	n.mustHaveWritten(t, "at the hour", line(oneLink), 2)

	says(anotherLink)
	n.mustHaveWritten(t, "once the link is new", line(anotherLink), 1)
	says(oneLink)
	n.mustHaveWritten(t, "with the first link back at once", line(oneLink), 2)

	const plain = "tsnet starting with hostname \"1-bit-bridge\""
	for range 3 {
		n.upstream.UserLogf("tsnet starting with hostname %q", "1-bit-bridge")
	}
	n.mustHaveWritten(t, "after three prints", plain, 3)
}

// TestABackendErrorIsWrittenOnceAnHour: lines that differ in a port alone are
// one line, the first as it was printed, and an hour later there is one more.
// Two status codes, and two addresses, stay two lines. A panic or a fatal
// error is written every time.
func TestABackendErrorIsWrittenOnceAnHour(t *testing.T) {
	n := startLoggedNode(t, nil)
	const attempt = "control: dial tcp 192.0.2.7:%d->192.0.2.9:443: connection failed"
	written := func() (lines []string) {
		for _, line := range n.said.All() {
			if strings.Contains(line, "control: dial tcp") {
				lines = append(lines, line)
			}
		}
		return lines
	}
	for port := 40000; port < 41000; port++ {
		n.upstream.Logf(attempt, port)
	}
	if got := written(); len(got) != 1 {
		t.Errorf("1,000 attempts, each from a port of its own, wrote %d lines, want 1", len(got))
	}
	n.mustHaveWritten(t, "after 1,000 attempts", fmt.Sprintf(attempt, 40000), 1)
	n.clock.pass(time.Hour)
	n.upstream.Logf(attempt, 41000)
	if got := written(); len(got) != 2 {
		t.Errorf("an hour later the attempts wrote %d lines, want 2", len(got))
	}
	n.mustHaveWritten(t, "an hour later", fmt.Sprintf(attempt, 41000), 1)

	for _, c := range []struct {
		text string
		want int
	}{
		{"control: register failed: status 401", 1},
		{"control: register failed: status 500", 1},
		{"derp: 192.0.2.10: connection failed", 1},
		{"derp: 192.0.2.11: connection failed", 1},
		{"panic: the backend failed", 3},
		{"fatal error in the backend", 3},
	} {
		for range 3 {
			n.upstream.Logf("%s", c.text)
		}
		n.mustHaveWritten(t, "after three prints", c.text, c.want)
	}
}

// TestTheLogRemembersSixtyFourErrors: the sixty-fifth line takes the place of
// the oldest, which is then written again. The sign-in link is remembered apart
// from them.
func TestTheLogRemembersSixtyFourErrors(t *testing.T) {
	n := startLoggedNode(t, nil)
	fails := func(peer int) { n.upstream.Logf("peer %d failed", peer) }
	n.upstream.UserLogf(upstreamSignIn, oneLink)
	for peer := 1; peer <= 65; peer++ {
		fails(peer)
	}
	fails(65)
	fails(2)
	fails(1)
	n.upstream.UserLogf(upstreamSignIn, oneLink)

	n.mustHaveWritten(t, "after 65 lines and it again,", "peer 65 failed", 1)
	n.mustHaveWritten(t, "after 65 lines and it again,", "peer 2 failed", 1)
	n.mustHaveWritten(t, "after 65 lines and it again,", "peer 1 failed", 2)
	n.mustHaveWritten(t, "after 65 lines and it again,", fmt.Sprintf(upstreamSignIn, oneLink), 1)
}

// TestManyGoroutinesWriteALineOnce: the node prints from many goroutines.
func TestManyGoroutinesWriteALineOnce(t *testing.T) {
	n := startLoggedNode(t, nil)
	var printers sync.WaitGroup
	for range 8 {
		printers.Go(func() {
			for range 200 {
				n.upstream.UserLogf(upstreamSignIn, oneLink)
				for peer := range 20 {
					n.upstream.Logf("peer %d failed", peer)
				}
			}
		})
	}
	printers.Wait()
	n.mustHaveWritten(t, "after eight goroutines", fmt.Sprintf(upstreamSignIn, oneLink), 1)
	for peer := range 20 {
		n.mustHaveWritten(t, "after eight goroutines", fmt.Sprintf("peer %d failed", peer), 1)
	}
}

// onRecord is a handler that calls do once it has handled a record.
type onRecord struct {
	slog.Handler
	do func(slog.Record)
}

func (h onRecord) Handle(ctx context.Context, r slog.Record) error {
	err := h.Handler.Handle(ctx, r)
	h.do(r)
	return err
}

// TestALineIsWrittenOutsideTheLimitersLock: while the log takes one line, the
// node prints another from another goroutine, which must not wait for the first.
func TestALineIsWrittenOutsideTheLimitersLock(t *testing.T) {
	for _, c := range []struct {
		name  string
		first string
		print func(*tsnet.Server, string)
		other string
	}{
		{"a sign-in link", fmt.Sprintf(upstreamSignIn, oneLink),
			func(ts *tsnet.Server, line string) { ts.UserLogf("%s", line) }, fmt.Sprintf(upstreamSignIn, anotherLink)},
		{"a backend error", "peer 1 failed",
			func(ts *tsnet.Server, line string) { ts.Logf("%s", line) }, "peer 2 failed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var n *loggedNode
			printed := make(chan struct{})
			n = startLoggedNode(t, func(h slog.Handler) slog.Handler {
				return onRecord{Handler: h, do: func(r slog.Record) {
					if r.Message != c.first {
						return
					}
					go func() {
						defer close(printed)
						c.print(n.upstream, c.other)
					}()
					select {
					case <-printed:
					case <-time.After(10 * time.Second):
						t.Error("a second line waited for the log to take the first")
					}
				}}
			})
			c.print(n.upstream, c.first)
			<-printed
			n.mustHaveWritten(t, "after both", c.first, 1)
			n.mustHaveWritten(t, "after both", c.other, 1)
		})
	}
}
