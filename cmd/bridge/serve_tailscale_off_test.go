package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/metrics"
	servertailscale "github.com/acoseac/1-bit-bridge/internal/tailscale"
	servertls "github.com/acoseac/1-bit-bridge/internal/tls"
)

// Turning Tailscale off in the console of a running serve (backlog B1839).
// serve builds the cli helper or the built-in node once, at its start, while
// the console saves the mode as often as it is asked to. Each test here saves
// the other mode first and then "disabled", so what runs and what was saved
// last are not the same thing, and holds the answer to what runs.

// tailscaleModeSaved is what the console answers to a save of the Tailscale
// mode: how the change is said to take effect, and the save's restart flag.
type tailscaleModeSaved struct {
	Status, Reason string
	Restart        bool
}

// saveTailscaleMode saves mode through the console's settings.
func saveTailscaleMode(t *testing.T, b *consoleBridge, mode string) tailscaleModeSaved {
	t.Helper()
	code, body := patchSettings(t, b, fmt.Sprintf(`{"tailscaleMode":%q}`, mode))
	var answer struct {
		RestartRequired bool `json:"restartRequired"`
		Fields          map[string]struct {
			Status string `json:"status"`
			Reason string `json:"reason"`
		} `json:"fields"`
	}
	if err := json.Unmarshal([]byte(body), &answer); err != nil || code != http.StatusOK {
		t.Fatalf("saving the Tailscale mode %q = %d (%v): %s", mode, code, err, body)
	}
	field := answer.Fields["tailscaleMode"]
	return tailscaleModeSaved{Status: field.Status, Reason: field.Reason, Restart: answer.RestartRequired}
}

// TestTurningTailscaleOffSaysTheBuiltInNodeStaysUntilARestart: serve started
// with its built-in node, and the owner saves cli and then disabled. The node
// goes on answering on the tailnet until a restart, so the second save asks for
// one too and names the node as the reason, and the status says that turning it
// off is still to come.
func TestTurningTailscaleOffSaysTheBuiltInNodeStaysUntilARestart(t *testing.T) {
	t.Cleanup(func() { metrics.RegisterTsnetProvider(nil) })
	node := newFakeTsnetNode()
	node.listen = func() (net.Listener, error) { return net.Listen("tcp", "127.0.0.1:0") }
	// Before serve's drain is registered, so it runs after it: serve closes
	// its node itself, and a listener closed under it ends serve with an error.
	t.Cleanup(node.closeHandedOut)
	b := startConsoleBridge(t, "disableHttp3: true\ntailscale:\n  mode: tsnet\n", nil,
		func(o *serveOpts) { o.tsnetNode = node })
	waitForServe(t, node.listenReturned, "the tailnet listen", b.exited, b.done, b.stderr)
	lis := node.listener()
	if lis == nil {
		t.Fatalf("precondition: the node handed out no listener; stderr=%s", b.stderr.String())
	}
	waitForServe(t, lis.accepted, "the tailnet's server", b.exited, b.done, b.stderr)

	if got := saveTailscaleMode(t, b, "cli"); got.Status != "restart" || !got.Restart {
		t.Errorf("saving cli answered %+v, want a restart", got)
	}
	got := saveTailscaleMode(t, b, "disabled")
	if got.Status != "restart" || !got.Restart {
		t.Errorf("saving disabled answered %+v, want a restart: the built-in node runs until one", got)
	}
	if !strings.Contains(got.Reason, "built-in Tailscale node") {
		t.Errorf("saving disabled gave the reason %q, which does not name the built-in Tailscale node", got.Reason)
	}

	var health map[string]any
	getJSON(t, b.console, "http://"+lis.Addr().String()+"/v1/health", "", &health)
	if closes := node.closeCount(); closes != 0 {
		t.Errorf("the save closed the node %d times, want it left to the restart", closes)
	}
	var tile struct {
		Mode           string `json:"mode"`
		DisablePending bool   `json:"disablePending"`
	}
	getJSON(t, b.console, b.adminBase+"/api/tailscale/status", "", &tile)
	if tile.Mode != "disabled" || !tile.DisablePending {
		t.Errorf("the status is %+v, want the mode disabled and off still to come", tile)
	}
}

// TestTurningTailscaleOffStopsTheCLIHelperThatRuns: serve started with the cli
// helper, and the owner saves tsnet and then disabled. The helper is what runs,
// so the second save stops it at once, with no restart asked for, and a later
// refresh of the status asks the tailscale program nothing more.
func TestTurningTailscaleOffStopsTheCLIHelperThatRuns(t *testing.T) {
	var asked atomic.Int64
	minted := make(chan struct{})
	var mintedOnce sync.Once
	cli := scriptedCLI{
		detect: func(context.Context) (servertailscale.NodeInfo, error) {
			asked.Add(1)
			return fakeNodeInfo(), nil
		},
		mint: func(_ context.Context, certPath, keyPath string) error {
			asked.Add(1)
			defer mintedOnce.Do(func() { close(minted) })
			return servertls.Generate(certPath, keyPath, fakeNodeInfo().MagicDNSName)
		},
	}
	b := startConsoleBridge(t, "disableHttp3: true\ntailscale:\n  mode: cli\n", nil,
		func(o *serveOpts) { o.tailscaleCLI = cli })
	// The start's own pass asks nothing after its mint, so from here on only a
	// refresh does.
	waitForServe(t, minted, "the end of the helper's first mint", b.exited, b.done, b.stderr)
	refresh := func() (more int64) {
		t.Helper()
		before := asked.Load()
		if code, body := postConsoleJSON(t, b, "/api/tailscale/refresh-cert", "{}"); code != http.StatusOK {
			t.Fatalf("a refresh of the status = %d: %s", code, body)
		}
		return asked.Load() - before
	}
	if refresh() == 0 {
		t.Fatal("precondition: a refresh asks the tailscale program nothing while the helper runs")
	}

	if got := saveTailscaleMode(t, b, "tsnet"); got.Status != "restart" || !got.Restart {
		t.Errorf("saving tsnet answered %+v, want a restart", got)
	}
	if got := saveTailscaleMode(t, b, "disabled"); got.Status != "live" || got.Restart {
		t.Errorf("saving disabled answered %+v, want it live: the helper runs, and it stops with the save", got)
	}
	if more := refresh(); more != 0 {
		t.Errorf("a refresh after the helper was turned off asked the tailscale program %d times, want none", more)
	}
}
