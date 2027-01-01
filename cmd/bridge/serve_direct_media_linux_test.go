//go:build linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/directmedia"
	"github.com/acoseac/1-bit-bridge/internal/doctor"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

// Serve's direct-media state and both doctors over a real state directory,
// the trust check real but for its seam: the bridge's UID is not the test's,
// and the way begins at the fixture's top.

// trustedStateDir makes a state directory the trust check takes, as the
// test's UID with the test's UID among the owners: top and the directory
// mode 0555, each file 0444, written by put. It returns the directory and
// the trust seam.
func trustedStateDir(t *testing.T) (string, directmedia.Trust, func(name string, v any)) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("the trust check's fixtures need writes the kernel refuses to this UID, and root's are never refused")
	}
	base := t.TempDir()
	top := filepath.Join(base, "top")
	dir := filepath.Join(top, "state")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				_ = os.Chmod(p, 0o755)
			}
			return nil
		})
	})
	seal := func(mode os.FileMode) {
		for _, d := range []string{top, dir} {
			if err := os.Chmod(d, mode); err != nil {
				t.Fatal(err)
			}
		}
	}
	seal(0o555)
	put := func(name string, v any) {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		seal(0o755)
		defer seal(0o555)
		tmp := filepath.Join(dir, "."+name+".tmp")
		if err := os.WriteFile(tmp, raw, 0o444); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	bridge := os.Geteuid() + 1_000_000
	return dir, directmedia.Trust{BridgeUID: &bridge, Root: top}, put
}

// holdFileDoc is a library hold file issued now for ten minutes.
func holdFileDoc(version int64, state string, reasons []string, epoch int64) map[string]any {
	now := time.Now().UTC()
	if reasons == nil {
		reasons = []string{}
	}
	return map[string]any{
		"schema": 1, "version": version, "issuedAt": now.Format(time.RFC3339Nano),
		"validUntil":  now.Add(10 * time.Minute).Format(time.RFC3339Nano),
		"libraryHold": map[string]any{"state": state, "reasons": reasons, "epoch": epoch, "since": "2026-11-24T10:00:00Z"},
	}
}

// policyFileDoc is a policy at version, issued now for ten minutes.
func policyFileDoc(version int64) map[string]any {
	now := time.Now().UTC()
	return map[string]any{
		"schema": 1, "version": version, "issuedAt": now.Format(time.RFC3339Nano),
		"validUntil": now.Add(10 * time.Minute).Format(time.RFC3339Nano), "inventoryGeneration": 1,
		"deliveryMode": "direct", "legacyCutoff": nil, "publicationPending": []any{},
	}
}

// setMirrorOnly sets the variables of a copy-only tenant, as its control
// plane does: direct media off, the mirror on, and the shared leaves alone.
func setMirrorOnly(t *testing.T, stateDir string) {
	t.Helper()
	unsetDirectMediaVars(t)
	t.Setenv("BRIDGE_MIRROR_ENABLED", "true")
	t.Setenv("BRIDGE_DIRECT_MEDIA_STATE_DIR", stateDir)
	t.Setenv("BRIDGE_DIRECT_MEDIA_SIGNER_SOCKET", "/run/signer/tenant.sock")
	t.Setenv("BRIDGE_DIRECT_MEDIA_SIGNER_UID", strconv.Itoa(os.Geteuid()))
	t.Setenv("BRIDGE_DIRECT_MEDIA_CAPABILITY_HOST", "media.example")
}

// TestServeReadsTheLibraryHoldOfACopyOnlyTenantBeforeItListens: a real
// environment load with direct media off, the mirror on, a trusted local
// marker and only the shared leaves set: the configuration can run, serve
// reads the state once before its banner (the hold held, the marker local,
// the policy unopened), its watcher takes the next file at its next tick,
// and serve's return has joined the watcher.
func TestServeReadsTheLibraryHoldOfACopyOnlyTenantBeforeItListens(t *testing.T) {
	dir, trust, put := trustedStateDir(t)
	put(directmedia.MarkerFile, map[string]any{"schema": 1, "migration": "local", "since": "2026-11-24T11:00:00Z"})
	put(directmedia.HoldFile, holdFileDoc(1, "held", []string{"fair_use"}, 2))
	setMirrorOnly(t, dir)
	rec := loggingtest.Record(t)
	ticks := make(chan time.Time)
	polled := make(chan *directmedia.Snapshot, 1)
	started := make(chan *directmedia.Reader, 1)
	opts := serveOpts{configPath: writeValidConfig(t), addrOverride: "127.0.0.1:0", tailscaleCLI: noTailscaleCLI(),
		directMedia: directMediaWiring{Trust: trust, Ticks: ticks, OnPoll: func(s *directmedia.Snapshot) { polled <- s },
			Started: func(r *directmedia.Reader) { started <- r }}}
	s := launchServe(t, func(ctx context.Context, stdout, stderr io.Writer) int {
		return runServe(ctx, opts, stdout, stderr)
	})
	var r *directmedia.Reader
	select {
	case r = <-started:
	default:
		t.Fatal("serve listens and never started its direct-media state")
	}
	if r == nil {
		t.Fatal("serve started no reader for a copy-only tenant")
	}
	snap := r.Snapshot()
	if snap.Hold.State != directmedia.HoldHeld || snap.Hold.Epoch != 2 || len(snap.CannotRun) != 0 {
		t.Errorf("before the banner the hold reads %+v, cannot run %v", snap.Hold, snap.CannotRun)
	}
	if snap.Marker.State != directmedia.MigrationLocal || snap.Policy != (directmedia.PolicyReading{State: directmedia.PolicyNone}) {
		t.Errorf("the marker reads %+v and the policy %+v, want local and unopened", snap.Marker, snap.Policy)
	}
	if lines := rec.Lines("direct media: the configuration can run"); len(lines) != 1 || !strings.Contains(lines[0], "mirror=true") {
		t.Errorf("serve's start said\n%s", strings.Join(lines, "\n"))
	}
	put(directmedia.HoldFile, holdFileDoc(2, "active", nil, 3))
	select {
	case ticks <- time.Now():
	case <-time.After(30 * time.Second):
		t.Fatal("serve's watcher took no tick")
	}
	select {
	case snap = <-polled:
	case <-time.After(30 * time.Second):
		t.Fatal("serve's watcher published no poll")
	}
	if snap.Hold.State != directmedia.HoldActive || snap.Hold.Epoch != 3 || r.Snapshot() != snap {
		t.Errorf("after the tick the hold reads %+v", snap.Hold)
	}
	s.stop()
	select {
	case <-s.exited:
	case <-time.After(30 * time.Second):
		t.Fatal("serve did not return after its stop")
	}
	select {
	case ticks <- time.Now():
		t.Error("the watcher still takes ticks once serve has returned")
	default:
	}
}

// TestServeSaysWhichDirectMediaSettingCannotRun: at a real start, with the
// variables set in the process's environment, each setting that cannot run
// is named by its path, never its value: a switch that does not parse, white
// space alone, a UID that does not parse, a socket past sun_path, a library
// root that is none of the roots; the state is then untrusted, and its owner
// root alone.
func TestServeSaysWhichDirectMediaSettingCannotRun(t *testing.T) {
	unsetDirectMediaVars(t)
	t.Setenv("BRIDGE_DIRECT_MEDIA_ENABLED", "zz-not-a-switch")
	t.Setenv("BRIDGE_DIRECT_MEDIA_RESOLVER_ENABLED", "zz-not-either")
	t.Setenv("BRIDGE_DIRECT_MEDIA_STATE_DIR", "   ")
	t.Setenv("BRIDGE_DIRECT_MEDIA_SIGNER_UID", "zz-not-a-uid")
	t.Setenv("BRIDGE_DIRECT_MEDIA_METRICS_SOCKET", "/"+strings.Repeat("m", 120))
	t.Setenv("BRIDGE_DIRECT_MEDIA_LIBRARY_ROOT", "/srv/not-a-root")
	rec := loggingtest.Record(t)
	started := make(chan *directmedia.Reader, 1)
	opts := serveOpts{configPath: writeValidConfig(t), addrOverride: "127.0.0.1:0", tailscaleCLI: noTailscaleCLI(),
		directMedia: directMediaWiring{Started: func(r *directmedia.Reader) { started <- r }}}
	launchServe(t, func(ctx context.Context, stdout, stderr io.Writer) int {
		return runServe(ctx, opts, stdout, stderr)
	})
	r := <-started
	if r == nil {
		t.Fatal("serve started no reader where directMedia.enabled reads as on")
	}
	want := []string{"directMedia.enabled", "directMedia.libraryRoot", "directMedia.metricsSocket",
		"directMedia.resolverEnabled", "directMedia.signerUID", "directMedia.stateDir"}
	s := r.Snapshot()
	if !slices.Equal(s.CannotRun, want) {
		t.Errorf("cannot run = %v, want %v", s.CannotRun, want)
	}
	if s.Marker.State != directmedia.StateUntrusted || s.Marker.Reason != directmedia.ReasonStateDir || !slices.Equal(s.Owners, []int{0}) {
		t.Errorf("the state reads %+v, owners %v; want untrusted (state_dir), root alone", s.Marker, s.Owners)
	}
	lines := rec.Lines("direct media: a configuration that cannot run fails closed")
	if len(lines) != 1 {
		t.Fatalf("serve said %d lines of what cannot run", len(lines))
	}
	for _, path := range want {
		if !strings.Contains(lines[0], path) {
			t.Errorf("serve's line does not name %s: %s", path, lines[0])
		}
	}
	if got := rec.Carrying("zz-not", strings.Repeat("m", 120), "/srv/not-a-root"); len(got) != 0 {
		t.Errorf("a line carries a value:\n%s", strings.Join(got, "\n"))
	}
}

// TestBothDoctorsCarryTheDirectMediaLine: bridge doctor's line is a reading
// it takes now, and the console's is the state serve's own reader published,
// beside the settings serve started with: a file changed since the start
// leaves the console's line serve's, saying the change waits for the next
// start, where bridge doctor reads the file as it is now; so for the mirror
// alone, and for the hosted-tenant hold alone.
func TestBothDoctorsCarryTheDirectMediaLine(t *testing.T) {
	for _, c := range []struct {
		name string
		set  func(t *testing.T, dir string)
		on   string
	}{
		{"the mirror alone", setMirrorOnly, "the mirror on"},
		{"the hosted-tenant hold alone", setHostedOnly, "the hosted-tenant hold on"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, trust, put := trustedStateDir(t)
			put(directmedia.MarkerFile, map[string]any{"schema": 1, "migration": "local", "since": "2026-11-24T11:00:00Z"})
			put(directmedia.HoldFile, holdFileDoc(1, "held", []string{"fair_use"}, 2))
			c.set(t, dir)
			prev := directMediaDoctorTrust
			directMediaDoctorTrust = trust
			t.Cleanup(func() { directMediaDoctorTrust = prev })
			b := startConsoleBridge(t, "", nil, func(o *serveOpts) { o.directMedia = directMediaWiring{Trust: trust} })
			state := c.on + "; the marker reads local; the library is held (fair_use)"
			if l := consoleDoctor(t, b)[directMediaCheckName]; l.Status != doctor.Warn || l.Summary != "serve's reading: "+state {
				t.Errorf("the console's line is %s %q, want warn %q", l.Status, l.Summary, "serve's reading: "+state)
			}
			cfgPath := filepath.Join(filepath.Dir(b.dataDir), "bridge.yaml")
			if cli := bridgeDoctorLine(t, cfgPath); !strings.Contains(cli, "[warn]") || !strings.Contains(cli, "a reading taken now: "+state) {
				t.Errorf("bridge doctor's line is %q, want a warn of a reading taken now", cli)
			}
			appendToFile(t, cfgPath, "directMedia:\n  enabled: true\n")
			l := consoleDoctor(t, b)[directMediaCheckName]
			if !strings.HasPrefix(l.Summary, "serve's reading: "+state) || !strings.Contains(l.Summary, "differ from serve's and take effect at the next start") {
				t.Errorf("after the file changed the console's line is %q, want serve's reading and the change for the next start", l.Summary)
			}
			if cli := bridgeDoctorLine(t, cfgPath); !strings.Contains(cli, "a reading taken now: direct media on (resolver off), "+c.on) {
				t.Errorf("after the file changed bridge doctor's line is %q, want the file's settings now", cli)
			}
		})
	}
}

// TestServeAndBridgeDoctorSayWhetherAMissingHoldIsAsked: over a trusted state
// directory with a marker, a policy and no library hold, serve's start says
// the missing hold once, and bridge doctor reads the same files: at Info and
// as no library hold, with direct media on alone and a policy without a
// cutoff; at Warn and as a hold that cannot be read beside a policy with one,
// and with the mirror or the hosted-tenant hold on.
func TestServeAndBridgeDoctorSayWhetherAMissingHoldIsAsked(t *testing.T) {
	const none = "no library hold; with these settings new requests ask for none; this goes by the files as they are now"
	const unread = "the library hold cannot be read (missing)"
	for _, tc := range []struct {
		name         string
		set          func(cfg *config.Config)
		policy       func(version int64) map[string]any
		level, line  string
		neverTheLine string
		status       doctor.Status
	}{
		{"direct media alone, no cutoff", func(*config.Config) {}, policyFileDoc, "INFO ", none, unread, doctor.OK},
		{"direct media alone, a cutoff in force", func(*config.Config) {}, dmEligiblePolicy, "WARN ", unread, none, doctor.Fail},
		{"the mirror on", func(cfg *config.Config) { cfg.Mirror.Enabled = true }, policyFileDoc, "WARN ", unread, none, doctor.Fail},
		{"the hosted-tenant hold on", func(cfg *config.Config) { cfg.DirectMedia.HostedTenant = true }, policyFileDoc, "WARN ", unread, none, doctor.Fail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, trust, put := trustedStateDir(t)
			put(directmedia.MarkerFile, map[string]any{"schema": 1, "migration": "direct_enabled", "since": "2026-11-24T11:00:00Z"})
			put(directmedia.PolicyFile, tc.policy(7))
			uid, root := os.Geteuid(), t.TempDir()
			cfg := &config.Config{DataDir: t.TempDir(), LibraryRoots: []string{root}, DirectMedia: config.DirectMediaConfig{
				Enabled: true, StateDir: dir, SignerUID: &uid, LibraryRoot: root, MetricsSocket: filepath.Join(shortSocketDir(t), "m.sock")}}
			tc.set(cfg)
			prev := directMediaDoctorTrust
			directMediaDoctorTrust = trust
			t.Cleanup(func() { directMediaDoctorTrust = prev })
			rec := loggingtest.Record(t)
			// Serve runs on while the doctor looks: a stopped one's metrics
			// socket is a failure of its own.
			r, _, stop := startDirectMedia(context.Background(), cfg, directMediaWiring{Trust: trust, MetricsPeer: &uid}, true)
			t.Cleanup(stop)
			if s := r.Snapshot(); s.Policy.Taken == nil || s.Hold.State != directmedia.HoldUnknown || s.Hold.Reason != directmedia.ReasonMissing {
				t.Fatalf("serve read the policy %+v and the hold %+v, want a policy taken and no hold", s.Policy, s.Hold)
			}
			var said []string
			for _, l := range rec.Lines("direct-media state") {
				if strings.Contains(l, "file=library hold ") {
					said = append(said, l)
				}
			}
			if len(said) != 1 || !strings.HasPrefix(said[0], tc.level) || !strings.Contains(said[0], "reason=missing") {
				t.Errorf("serve says of the hold %q, want one line at %s", said, tc.level)
			}
			checks := doctorDirectMedia(cfg)(context.Background())
			if len(checks) != 1 || !strings.Contains(checks[0].Summary, tc.line) || strings.Contains(checks[0].Summary, tc.neverTheLine) {
				t.Errorf("bridge doctor says %+v, want one line with %q", checks, tc.line)
			} else if checks[0].Status != tc.status {
				t.Errorf("bridge doctor's line is %+v, want it at %v", checks[0], tc.status)
			}
		})
	}
}

// setHostedOnly sets the variables of a hosted tenant whose library is held
// whole with direct media off (B1004 PR 3h), as its deployment does: the
// switch and the state directory alone, signerUID the state's owner.
func setHostedOnly(t *testing.T, stateDir string) {
	t.Helper()
	unsetDirectMediaVars(t)
	t.Setenv("BRIDGE_DIRECT_MEDIA_HOSTED_TENANT", "true")
	t.Setenv("BRIDGE_DIRECT_MEDIA_STATE_DIR", stateDir)
	t.Setenv("BRIDGE_DIRECT_MEDIA_SIGNER_UID", strconv.Itoa(os.Geteuid()))
}

// TestTheConsolesLineSaysASwitchTurnedOnSinceTheStartWaitsForTheNext: serve
// started with direct media, the mirror and the hosted-tenant hold off
// starts no reader, and a file that turns the mirror or the hosted-tenant
// hold on since is a warn that it takes effect at the next start.
func TestTheConsolesLineSaysASwitchTurnedOnSinceTheStartWaitsForTheNext(t *testing.T) {
	for _, on := range []string{"mirror:\n  enabled: true\n", "directMedia:\n  hostedTenant: true\n"} {
		t.Run(strings.SplitN(on, ":", 2)[0], func(t *testing.T) {
			unsetDirectMediaVars(t)
			b := startConsoleBridge(t, "", nil)
			if c, ok := consoleDoctor(t, b)[directMediaCheckName]; ok {
				t.Fatalf("with every switch off the console has the line %+v", c)
			}
			appendToFile(t, filepath.Join(filepath.Dir(b.dataDir), "bridge.yaml"), on)
			if c := consoleDoctor(t, b)[directMediaCheckName]; c.Status != doctor.Warn || !strings.Contains(c.Summary, "takes effect at the next start") {
				t.Errorf("the console's line is %s %q, want a warn that the switch takes effect at the next start", c.Status, c.Summary)
			}
		})
	}
}

// bridgeDoctorLine is the direct-media line bridge doctor prints for cfgPath,
// or "" for none.
func bridgeDoctorLine(t *testing.T, cfgPath string) string {
	t.Helper()
	var out, errOut bytes.Buffer
	doctorCmd([]string{"--config", cfgPath}, &out, &errOut)
	for _, l := range strings.Split(out.String(), "\n") {
		if strings.Contains(l, directMediaCheckName) {
			return l
		}
	}
	return ""
}

// TestServePublishesAPolicyBesideASettingThatCannotRunAsNeverCurrent: a real
// environment load where a direct-media setting cannot run (directMedia.enabled
// that does not parse; a libraryRoot that is none of the roots), beside a
// trusted directory, a direct_enabled marker and a valid policy: serve's
// reader takes the policy and publishes it unvouched, never current.
func TestServePublishesAPolicyBesideASettingThatCannotRunAsNeverCurrent(t *testing.T) {
	for _, tc := range []struct {
		name, cannot string
		env          map[string]string
	}{
		{"directMedia.enabled that does not parse", "directMedia.enabled",
			map[string]string{"BRIDGE_DIRECT_MEDIA_ENABLED": "yes-please"}},
		{"a libraryRoot that is none of the roots", "directMedia.libraryRoot",
			map[string]string{"BRIDGE_DIRECT_MEDIA_ENABLED": "true", "BRIDGE_DIRECT_MEDIA_LIBRARY_ROOT": "/srv/not-a-root"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, trust, put := trustedStateDir(t)
			put(directmedia.MarkerFile, map[string]any{"schema": 1, "migration": "direct_enabled", "since": "2026-11-24T11:00:00Z"})
			put(directmedia.PolicyFile, policyFileDoc(7))
			unsetDirectMediaVars(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			t.Setenv("BRIDGE_DIRECT_MEDIA_STATE_DIR", dir)
			t.Setenv("BRIDGE_DIRECT_MEDIA_SIGNER_UID", strconv.Itoa(os.Geteuid()))
			started := make(chan *directmedia.Reader, 1)
			opts := serveOpts{configPath: writeValidConfig(t), addrOverride: "127.0.0.1:0", tailscaleCLI: noTailscaleCLI(),
				directMedia: directMediaWiring{Trust: trust, Started: func(r *directmedia.Reader) { started <- r }}}
			launchServe(t, func(ctx context.Context, stdout, stderr io.Writer) int {
				return runServe(ctx, opts, stdout, stderr)
			})
			r := <-started
			if r == nil {
				t.Fatal("serve started no reader")
			}
			s := r.Snapshot()
			if !slices.Contains(s.CannotRun, tc.cannot) || s.Marker.State != directmedia.MigrationDirectEnabled {
				t.Fatalf("cannot run %v, the marker %+v", s.CannotRun, s.Marker)
			}
			if s.Policy.Taken == nil || s.Policy.Taken.Version != 7 {
				t.Fatalf("the policy taken is %+v, want version 7", s.Policy.Taken)
			}
			if s.Policy.State != directmedia.PolicyUnvouched || s.PolicyCurrentAt(time.Now()) {
				t.Errorf("the policy reads %s, current %v; want unvouched, never current", s.Policy.State, s.PolicyCurrentAt(time.Now()))
			}
		})
	}
}
