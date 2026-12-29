package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/admin"
	"github.com/acoseac/1-bit-bridge/internal/metrics"
	"github.com/acoseac/1-bit-bridge/internal/tsnet"
	"tailscale.com/ipn/ipnstate"
	upstreamtsnet "tailscale.com/tsnet"
)

// The embedded node's start has no limit (backlog B1982). It had five
// minutes: a bridge whose internet came back later than that, or whose owner
// opened the sign-in link later, stayed off the tailnet until its next
// restart. Now serve says once, after five minutes, that the node isn't up
// yet, and the start goes on until the node is up, is refused, or serve stops.

// msgTsnetKeepsTrying opens the line serve prints once its node has not come
// up within tsnetStartNotice.
const msgTsnetKeepsTrying = "tsnet: the built-in Tailscale isn't up yet"

// linesOpening is out's lines that begin with prefix.
func linesOpening(out, prefix string) []string {
	var found []string
	for line := range strings.Lines(out) {
		if strings.HasPrefix(line, prefix) {
			found = append(found, line)
		}
	}
	return found
}

// mustSayOnceThatTsnetKeepsTrying fails the test unless out holds that line
// once, and it says what the owner needs: the bridge keeps trying, the home
// network is served, and where a sign-in's link is.
func mustSayOnceThatTsnetKeepsTrying(t *testing.T, out string) {
	t.Helper()
	said := linesOpening(out, msgTsnetKeepsTrying)
	if len(said) != 1 {
		t.Errorf("stderr says %d time(s) that the node isn't up yet, want once; stderr=%q", len(said), out)
		return
	}
	for _, words := range []string{"keeps trying", "LAN listener still active", "sign-in", "in the bridge's log"} {
		if !strings.Contains(said[0], words) {
			t.Errorf("the line %q does not say %q", said[0], words)
		}
	}
}

// timedTsnetNode is a node whose start answers err once takes has passed, or
// the end of its context, in upstream's words.
type timedTsnetNode struct {
	takes    time.Duration
	err      error
	deadline bool // whether the context the start got has a deadline
}

func (n *timedTsnetNode) Start(ctx context.Context) error {
	_, n.deadline = ctx.Deadline()
	select {
	case <-time.After(n.takes):
		return n.err
	case <-ctx.Done():
		return fmt.Errorf("tsnet: bring node up: tsnet.Up: %w", ctx.Err())
	}
}

// TestTheEmbeddedNodesStartHasNoLimit: a node that is up three days after its
// start began is taken up, its start's context has no deadline, and stderr
// holds one line about it, written once the notice's time has passed.
func TestTheEmbeddedNodesStartHasNoLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		node := &timedTsnetNode{takes: 72 * time.Hour}
		stderr := &safeBuffer{}
		began := time.Now()
		up := make(chan bool, 1)
		go func() { up <- bringTsnetUp(ctx, node, tsnetStartNotice, stderr) }()

		time.Sleep(tsnetStartNotice - time.Nanosecond)
		synctest.Wait()
		if s := stderr.String(); s != "" {
			t.Errorf("just before the notice's time stderr holds %q, want nothing", s)
		}
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		mustSayOnceThatTsnetKeepsTrying(t, stderr.String())

		cameUp := <-up
		if took := time.Since(began); !cameUp || took != node.takes {
			t.Errorf("the node came up: %v, after %v, want true after %v", cameUp, took, node.takes)
		}
		if node.deadline {
			t.Error("the context the node's start got has a deadline")
		}
		mustSayOnceThatTsnetKeepsTrying(t, stderr.String())
	})
}

// TestServeTakesUpANodeThatComesUpLate is that in the whole serve: once the
// notice stands on stderr the node comes up, HTTPS is served on it and the
// metrics read it.
func TestServeTakesUpANodeThatComesUpLate(t *testing.T) {
	metrics.RegisterTsnetProvider(nil) // an earlier test's node, which would answer below
	t.Cleanup(func() { metrics.RegisterTsnetProvider(nil) })
	t.Setenv("BRIDGE_UPDATE_CHECK_ENABLED", "false") // serve asks for no release
	serverTLS, clientTLS := loopbackTLSPair(t)
	node := newStatefulTsnetNode()
	online := newGate()
	var limited atomic.Bool
	node.start = func(ctx context.Context) error {
		_, has := ctx.Deadline()
		limited.Store(has)
		select {
		case <-online.ch:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	node.listen = func() (net.Listener, error) { return tls.Listen("tcp", "127.0.0.1:0", serverTLS) }
	// Before serve's drain is registered, so it runs after it: serve closes
	// its node itself, and a listener closed under it ends serve with an error.
	t.Cleanup(node.closeHandedOut)
	cfgPath, _ := tsnetTestConfig{mode: "tsnet"}.write(t, "")
	said := holdPrint(msgTsnetKeepsTrying, alreadyOpen())
	b := launchServe(t, func(ctx context.Context, stdout, stderr io.Writer) int {
		return runServe(ctx, serveOpts{configPath: cfgPath, addrOverride: "127.0.0.1:0", tsnetNode: node,
			tsnetNotice: 50 * time.Millisecond},
			stdout, &holdingWriter{buf: stderr.(*safeBuffer), holds: []*printHold{said}})
	})
	waitForServe(t, said.held, "the line that says its node isn't up yet", b.exited, b.done, b.stderr)
	if state := metrics.TsnetNodeStateSnapshot(); state != 3 {
		t.Errorf("before the node is up the metrics read its state as %d, want 3, no node", state)
	}

	online.open()
	waitForServe(t, node.listenReturned, "the tailnet listen", b.exited, b.done, b.stderr)
	lis := node.listener()
	if lis == nil {
		t.Fatalf("the node handed out no listener; stderr=%s", b.stderr.String())
	}
	waitForServe(t, lis.accepted, "the tailnet's server", b.exited, b.done, b.stderr)
	tailnet := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: clientTLS.RootCAs},
	}}
	t.Cleanup(tailnet.CloseIdleConnections)
	var health map[string]any
	getJSON(t, tailnet, "https://"+lis.Addr().String()+"/v1/health", "", &health)
	if state := metrics.TsnetNodeStateSnapshot(); state != 2 {
		t.Errorf("once the node is up the metrics read its state as %d, want 2, running", state)
	}

	b.stop()
	if code := waitServeExit(t, b.exited, b.done, b.stderr); code != 0 {
		t.Errorf("serve exit code = %d, want 0; stderr=%s", code, b.stderr.String())
	}
	if limited.Load() {
		t.Error("the context the node's start got has a deadline")
	}
	mustSayOnceThatTsnetKeepsTrying(t, b.stderr.String())
	node.mustHaveBeenClosedOnceAfterUse(t)
}

// TestServeStopsANodeThatKeepsTrying: serve ends once the notice stands on
// stderr, with the node still starting, on an ordinary stop and on an error
// exit, where serve's own context is live through the teardown. Either ends
// the start and joins it within the grace, says nothing of a start that
// failed, and serves nothing on the node.
func TestServeStopsANodeThatKeepsTrying(t *testing.T) {
	for _, c := range []struct {
		name  string
		admin func(*testing.T) string // where the console binds
		code  int
	}{
		{name: "an ordinary stop", admin: func(*testing.T) string { return "127.0.0.1:0" }, code: 0},
		{name: "an error exit", admin: takenAddress, code: 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("BRIDGE_UPDATE_CHECK_ENABLED", "false") // serve asks for no release
			node := newFakeTsnetNode()
			release := newGate()
			node.start = func(ctx context.Context) error {
				select {
				case <-ctx.Done():
					return fmt.Errorf("tsnet: bring node up: tsnet.Up: %w", ctx.Err())
				case <-release.ch:
					return errors.New("the test let a start go that nothing had stopped")
				}
			}
			cfgPath, _ := tsnetTestConfig{mode: "tsnet", admin: c.admin(t)}.write(t, "")
			stderr := &safeBuffer{}
			said := holdPrint(msgTsnetKeepsTrying, alreadyOpen())
			out := &holdingWriter{buf: stderr, holds: []*printHold{said}}
			if c.code != 0 {
				// Serve prints its exit reason before its teardown, which this
				// holds until the notice has been said.
				out.holds = append(out.holds, holdPrint(msgAdminServer, said.held))
			}
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan int, 1)
			exited := make(chan struct{})
			go func() {
				defer close(exited)
				done <- runServe(ctx, serveOpts{configPath: cfgPath, addrOverride: "127.0.0.1:0", tsnetNode: node,
					tsnetNotice: 50 * time.Millisecond}, &safeBuffer{}, out)
			}()
			drainServeOnCleanup(t, cancel, exited, done, stderr)
			// Registered after the drain, so it runs before it: a start nothing
			// stopped still ends.
			t.Cleanup(release.open)

			if c.code == 0 {
				waitForServe(t, said.held, "the line that says its node isn't up yet", exited, done, stderr)
				cancel()
			}
			if code := waitServeExit(t, exited, done, stderr); code != c.code {
				t.Errorf("serve exit code = %d, want %d; stderr=%s", code, c.code, stderr.String())
			}
			select {
			case <-node.startReturned:
			default:
				t.Error("serve returned with its node's start still running")
			}
			if n, _ := node.abandonCount(); n != 0 {
				t.Errorf("serve gave up on its node's start %d time(s): it did not end within the grace", n)
			}
			s := stderr.String()
			mustSayOnceThatTsnetKeepsTrying(t, s)
			if failed := linesOpening(s, tsnetStartEndedLine); len(failed) != 0 {
				t.Errorf("a stopped start was said to have failed: %q", failed)
			}
			select {
			case <-node.listenEntered:
				t.Error("serve listened on a node that never came up")
			default:
			}
			node.mustHaveBeenClosedOnceAfterUse(t)
		})
	}
}

// TestNothingIsSaidOnceTheStartHasEnded: a stop, a refusal and a success, each
// a minute after the start began, end the wait for the notice with the start,
// so its time passes later with nothing said.
func TestNothingIsSaidOnceTheStartHasEnded(t *testing.T) {
	refusal := errors.New("tsnet.Up: backend: invalid key: unable to validate API key")
	for _, c := range []struct {
		name   string
		node   *timedTsnetNode
		stop   bool // serve stops a minute after the start began
		up     bool
		stderr string
	}{
		{name: "a stop", node: &timedTsnetNode{takes: 72 * time.Hour}, stop: true},
		{name: "a refusal", node: &timedTsnetNode{takes: time.Minute, err: refusal},
			stderr: tsnetStartEndedLine + refusal.Error() + " (LAN listener still active)\n"},
		{name: "a success", node: &timedTsnetNode{takes: time.Minute}, up: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				if c.stop {
					time.AfterFunc(time.Minute, cancel)
				}
				stderr := &safeBuffer{}
				began := time.Now()
				up := bringTsnetUp(ctx, c.node, tsnetStartNotice, stderr)
				if took := time.Since(began); took != time.Minute {
					t.Errorf("bringTsnetUp returned after %v, want with its start, after a minute", took)
				}
				time.Sleep(2 * tsnetStartNotice)
				synctest.Wait()
				if got := stderr.String(); up != c.up || got != c.stderr {
					t.Errorf("the node came up: %v, stderr %q, want %v and %q", up, got, c.up, c.stderr)
				}
			})
		})
	}
}

// slowWriter is a terminal that takes an hour over each write.
type slowWriter struct{ buf *safeBuffer }

func (w slowWriter) Write(p []byte) (int, error) {
	time.Sleep(time.Hour)
	return w.buf.Write(p)
}

// TestTheNoticeIsWrittenBeforeTheStartsEndIsTold: the node comes up while the
// notice is being written. bringTsnetUp returns once it is written, so none of
// it comes after what serve does next.
func TestTheNoticeIsWrittenBeforeTheStartsEndIsTold(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stderr := &safeBuffer{}
		node := &timedTsnetNode{takes: tsnetStartNotice + time.Minute}
		if !bringTsnetUp(context.Background(), node, tsnetStartNotice, slowWriter{stderr}) {
			t.Error("bringTsnetUp says the node did not come up")
		}
		mustSayOnceThatTsnetKeepsTrying(t, stderr.String())
	})
}

// slowToStop is a node whose start answers an hour after its context ended.
type slowToStop struct{}

func (slowToStop) Start(ctx context.Context) error {
	<-ctx.Done()
	time.Sleep(time.Hour)
	return ctx.Err()
}

// TestNothingIsSaidOnceTheStopHasBegun: the notice's time comes after the stop
// has begun and before the start has answered.
func TestNothingIsSaidOnceTheStopHasBegun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		stderr := &safeBuffer{}
		if bringTsnetUp(ctx, slowToStop{}, tsnetStartNotice, stderr) {
			t.Error("bringTsnetUp says that a stopped start came up")
		}
		if s := stderr.String(); s != "" {
			t.Errorf("with the stop begun stderr holds %q, want nothing", s)
		}
	})
}

// countedTsnetNode is the real node with its starts counted.
type countedTsnetNode struct {
	*tsnet.Server
	starts atomic.Int32
}

func (n *countedTsnetNode) Start(ctx context.Context) error {
	n.starts.Add(1)
	return n.Server.Start(ctx)
}

// TestARefusedStartIsFinal: an error the node's start returns is a person's to
// fix, so serve says it once, starts nothing again and does not say that it
// keeps trying.
func TestARefusedStartIsFinal(t *testing.T) {
	for _, c := range []struct {
		name    string
		answer  error // what the node answers in place of its upstream start
		prepare func(t *testing.T, dataDir string)
		says    string
	}{
		{name: "a refused key", answer: errors.New("tsnet.Up: backend: invalid key: unable to validate API key"),
			says: "invalid key: unable to validate API key"},
		{name: "a tailnet that requires the logs", answer: errors.New("tsnet.Up: backend: " + upstreamLogsRefusal),
			says: "requires Tailscale's logs"},
		{name: "a state file that holds nothing", says: (&tsnet.EmptyStateError{}).Error(),
			prepare: func(t *testing.T, dataDir string) { writeTsnetStateFile(t, dataDir, "") }},
		{name: "a folder that can't be written", says: "create state dir",
			prepare: func(t *testing.T, dataDir string) {
				if err := os.MkdirAll(dataDir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dataDir, "tailscale"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			inheritNoLogsEnv(t, noLogsUnset)
			stopTsnetStarts(t, func(*upstreamtsnet.Server) error { return c.answer })
			cfgPath, dataDir := tsnetTestConfig{mode: "tsnet"}.write(t, "")
			if c.prepare != nil {
				c.prepare(t, dataDir)
			}
			node := &countedTsnetNode{Server: buildTsnetNode(t, cfgPath)}
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				stderr := &safeBuffer{}
				front := startTsnetFront(ctx, node, http.NotFoundHandler(), ":7788", false, tsnetStartNotice, stderr)
				time.Sleep(72 * time.Hour)
				synctest.Wait()
				out := stderr.String()
				if said := linesOpening(out, tsnetStartEndedLine); len(said) != 1 || !strings.Contains(said[0], c.says) {
					t.Errorf("the refusal's lines are %q, want one that says %q", said, c.says)
				}
				if said := linesOpening(out, msgTsnetKeepsTrying); len(said) != 0 {
					t.Errorf("serve says it keeps trying after a refusal: %q", said)
				}
				if n := node.starts.Load(); n != 1 {
					t.Errorf("the node was started %d time(s), want once", n)
				}
				stopWithin(front, time.Second)
			})
		})
	}
}

// statefulTsnetNode is a fakeTsnetNode that answers for its start as the real
// node does: tsnet.ErrNotUp from Status until it is up, the error its start
// ended with from LastStartError, and a status of its own once it is up.
type statefulTsnetNode struct {
	*fakeTsnetNode
	ended     chan struct{} // closed once the start has ended and the node says so
	endedOnce sync.Once

	stateMu sync.Mutex
	up      bool
	failed  error
}

func newStatefulTsnetNode() *statefulTsnetNode {
	return &statefulTsnetNode{fakeTsnetNode: newFakeTsnetNode(), ended: make(chan struct{})}
}

func (n *statefulTsnetNode) Start(ctx context.Context) error {
	err := n.fakeTsnetNode.Start(ctx)
	n.stateMu.Lock()
	n.up, n.failed = err == nil, err
	n.stateMu.Unlock()
	n.endedOnce.Do(func() { close(n.ended) })
	return err
}

func (n *statefulTsnetNode) isUp() bool {
	n.stateMu.Lock()
	defer n.stateMu.Unlock()
	return n.up
}

func (n *statefulTsnetNode) Status(context.Context) (*ipnstate.Status, error) {
	if !n.isUp() {
		return nil, tsnet.ErrNotUp
	}
	return &ipnstate.Status{BackendState: "Running", Self: &ipnstate.PeerStatus{
		HostName: "1-bit-bridge", DNSName: "1-bit-bridge.example.ts.net.", TailscaleIPs: twoTailnetAddrs(),
	}}, nil
}

func (n *statefulTsnetNode) LastStartError() error {
	n.stateMu.Lock()
	defer n.stateMu.Unlock()
	return n.failed
}

func (n *statefulTsnetNode) MetricsState() int {
	if n.isUp() {
		return 2
	}
	return 0
}

// TestTheTileFollowsTheNodesStart: Settings says that the node is starting for
// as long as it is, then what the node says once it is up, or that Tailscale
// didn't start, in fixed words. Tailscale's own error can hold a key, a path or
// a sign-in link, and the tile shows none of it.
func TestTheTileFollowsTheNodesStart(t *testing.T) {
	for _, c := range []struct {
		name  string
		ends  error // what the start answers
		shows admin.TailscaleStatus
	}{
		{name: "it comes up", shows: admin.TailscaleStatus{
			CLIAvailable: true, BackendState: "Running", NodeName: "1-bit-bridge",
			MagicDNSName: "1-bit-bridge.example.ts.net.", TailscaleIPs: []string{"100.64.0.1", "fd7a:115c:a1e0::1"},
		}},
		{name: "it fails",
			ends: errors.New("tsnet: bring node up: tsnet.Up: backend: invalid key: tskey-auth-dummy, " +
				"/srv/bridge-data/tailscale/tailscaled.state, https://login.tailscale.com/a/0123456789abcdef"),
			shows: admin.TailscaleStatus{CLIAvailable: true, LastError: "Tailscale didn't start. " +
				"The reason is in the bridge's log. To read it, open Diagnostics, Export logs, choose Everything and " +
				"a period that goes back to the bridge's start, and download the log. Restart the bridge once it is fixed."}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Cleanup(func() { metrics.RegisterTsnetProvider(nil) })
			t.Setenv("BRIDGE_UPDATE_CHECK_ENABLED", "false") // serve asks for no release
			node := newStatefulTsnetNode()
			answer := newGate()
			node.start = func(ctx context.Context) error {
				select {
				case <-answer.ch:
					return c.ends
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			node.listen = func() (net.Listener, error) { return net.Listen("tcp", "127.0.0.1:0") }
			// Before serve's drain is registered, so it runs after it.
			t.Cleanup(node.closeHandedOut)
			b := startConsoleBridge(t, "disableHttp3: true\nmdns:\n  enabled: false\ntailscale:\n  mode: tsnet\n", nil,
				func(o *serveOpts) { o.tsnetNode = node })
			waitForServe(t, node.startEntered, "its node's start", b.exited, b.done, b.stderr)
			mustShowOfTheNode(t, b, node, admin.TailscaleStatus{CLIAvailable: true, Starting: true})
			answer.open()
			waitForServe(t, node.ended, "the end of its node's start", b.exited, b.done, b.stderr)
			mustShowOfTheNode(t, b, node, c.shows)
		})
	}
}

// mustShowOfTheNode fails the test unless Settings shows want for b's node, in
// tsnetAdminStatus's answer and, with the saved mode, in the console's: those
// fields and no other, starting left out where it is false.
func mustShowOfTheNode(t *testing.T, b *consoleBridge, node tsnetStatusSource, want admin.TailscaleStatus) {
	t.Helper()
	if got := tsnetAdminStatus(t.Context(), node); !reflect.DeepEqual(got, want) {
		t.Errorf("tsnetAdminStatus answers %+v, want %+v", got, want)
	}
	want.Mode = "tsnet"
	raw, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	var answered, wanted map[string]any
	if err := json.Unmarshal(raw, &wanted); err != nil {
		t.Fatal(err)
	}
	getJSON(t, b.console, b.adminBase+"/api/tailscale/status", "", &answered)
	if !reflect.DeepEqual(answered, wanted) {
		t.Errorf("the console answers %v, want %v", answered, wanted)
	}
	if _, there := answered["starting"]; there != want.Starting {
		t.Errorf("the console's answer has a starting key: %v, want %v", there, want.Starting)
	}
}

// TestTheTwoRefusalsKeepTheirWords: a tailnet that requires the logs and a
// state file that holds nothing are said in the bridge's own words, which name
// no path, and never in the fixed sentence of the other failures.
func TestTheTwoRefusalsKeepTheirWords(t *testing.T) {
	for _, refusal := range []error{&tsnet.LogsRequiredError{}, &tsnet.EmptyStateError{}} {
		node := newStatefulTsnetNode()
		node.failed = fmt.Errorf("tsnet: before start: %w", refusal)
		want := admin.TailscaleStatus{CLIAvailable: true, LastError: refusal.Error()}
		if got := tsnetAdminStatus(t.Context(), node); !reflect.DeepEqual(got, want) {
			t.Errorf("after %T tsnetAdminStatus answers %+v, want %+v", refusal, got, want)
		}
	}
}

// TestTsnetAuthStillPrintsTheSignInLink: `bridge tsnet auth` prints the link it
// reads from the node, so a link the log holds once is still on the terminal.
func TestTsnetAuthStillPrintsTheSignInLink(t *testing.T) {
	const link = "https://login.tailscale.com/a/0123456789abcdef"
	inheritNoLogsEnv(t, noLogsUnset)
	cfgPath, _ := tsnetTestConfig{mode: "tsnet"}.write(t, "")
	stdout, stderr := &safeBuffer{}, &safeBuffer{}
	stopTsnetStarts(t, func(ts *upstreamtsnet.Server) error {
		for range 5 {
			ts.UserLogf("To start this tsnet server, restart with TS_AUTHKEY set, or go to: %s", link)
		}
		// The command polls for the link, so the start waits until it is out.
		for until := time.Now().Add(30 * time.Second); time.Now().Before(until); {
			if strings.Contains(stdout.String(), link) {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		return nil
	})
	args := []string{"auth", "--config", cfgPath}
	if code := tsnetCmd(context.Background(), args, strings.NewReader(""), stdout, stderr); code != 1 {
		t.Errorf("tsnet auth exit code = %d, want 1, the test having stopped its start", code)
	}
	for _, out := range []struct{ name, text string }{{"stdout", stdout.String()}, {"the log", stderr.String()}} {
		if n := strings.Count(out.text, link); n != 1 {
			t.Errorf("%s holds the sign-in link %d time(s), want once:\n%s", out.name, n, out.text)
		}
	}
}
