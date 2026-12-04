package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/config"
)

// The two routes that serve the library outside the four byte routes'
// guard, the DLNA listener's file route and the loopback track route, never
// start while the hosted-tenant library hold is on (B1004 PR 3h), whatever
// the posture.

// TestServeStartsNoDLNAListenerWhileTheHostedSwitchIsOn: in the loopback
// posture with dlna.enabled, the MediaServer's real wiring refuses to start
// while the hosted switch is on, said once at Warn with its reason: no
// server, nothing announced.
func TestServeStartsNoDLNAListenerWhileTheHostedSwitchIsOn(t *testing.T) {
	rig := startMediaServerWith(t, func(c *config.Config) { c.DirectMedia.HostedTenant = true }, ":7790", []string{"192.168.1.20"},
		hostIface{"eth0", mediaServerLANFlags, []string{"192.168.1.20/24"}})
	if rig.enabled || rig.lc.server != nil {
		t.Fatalf("the MediaServer started under the hosted switch: %s", strings.Join(rig.log.All(), "\n"))
	}
	if lines := rig.log.Lines("DLNA refused"); len(lines) != 1 || !strings.Contains(lines[0], "directMedia.hostedTenant") {
		t.Errorf("the refusal said %q", lines)
	}
	if listeners, senders, _ := rig.ssdp.OpenSockets(); listeners+senders != 0 {
		t.Errorf("%d SSDP listeners and %d senders are open", listeners, senders)
	}
}

// TestTheLoopbackTrackRouteServesNothingWhileTheHostedSwitchIsOn: with
// output.mpd on at a real start under the hosted switch, serve's boot
// decision leaves the loopback track route unstarted, its base URL empty;
// and a start the gate asks later (its OnActive, a player found after the
// boot) binds nothing either.
func TestTheLoopbackTrackRouteServesNothingWhileTheHostedSwitchIsOn(t *testing.T) {
	root := t.TempDir()
	music, dataDir := filepath.Join(root, "Music"), filepath.Join(root, "data")
	if err := os.MkdirAll(music, 0o755); err != nil {
		t.Fatal(err)
	}
	unsetDirectMediaVars(t)
	t.Setenv("BRIDGE_DIRECT_MEDIA_HOSTED_TENANT", "true")
	t.Setenv("BRIDGE_DIRECT_MEDIA_STATE_DIR", filepath.Join(root, "state"))
	if s := bootLoopbackServe(t, music, dataDir, "  mpd: on\n  loopbackPort: 0\n"); s.base != "" {
		t.Errorf("serve's boot started the loopback route at %s under the hosted switch", s.base)
	}

	route := newOutputLoopback(outputLoopbackWiring{Roots: func() []string { return []string{music} },
		Enabled: func() bool { return true }, Hosted: true})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		route.Stop(ctx)
	})
	for range 2 { // the boot's activation, and a later one
		route.ensureStarted()
		if base, err := route.BaseURL(), route.StartErr(); base != "" || err != nil {
			t.Fatalf("an activation under the hosted switch started the route at %q (%v)", base, err)
		}
	}
}
