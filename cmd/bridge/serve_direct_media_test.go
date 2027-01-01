package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/directmedia"
	"github.com/acoseac/1-bit-bridge/internal/doctor"
)

// Serve's direct-media state and the doctors' line (backlog B1004 PR 3a).

// directMediaVarNames is every direct-media variable.
var directMediaVarNames = []string{
	"BRIDGE_DIRECT_MEDIA_ENABLED", "BRIDGE_DIRECT_MEDIA_RESOLVER_ENABLED", "BRIDGE_DIRECT_MEDIA_LIBRARY_ROOT",
	"BRIDGE_DIRECT_MEDIA_STATE_DIR", "BRIDGE_DIRECT_MEDIA_METRICS_SOCKET", "BRIDGE_DIRECT_MEDIA_SIGNER_SOCKET",
	"BRIDGE_DIRECT_MEDIA_SIGNER_UID", "BRIDGE_DIRECT_MEDIA_CAPABILITY_HOST", "BRIDGE_MIRROR_ENABLED",
	"BRIDGE_DIRECT_MEDIA_HOSTED_TENANT",
}

// unsetDirectMediaVars unsets every direct-media variable for the test, so a
// host that sets one decides nothing here.
func unsetDirectMediaVars(t *testing.T) {
	t.Helper()
	for _, name := range directMediaVarNames {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
}

// TestServeWithDirectMediaOffStartsNoStateAndAnswersAsBefore: with every
// direct-media setting off, serve starts no reader and says nothing of
// direct media, /v1/health names nothing of it, and a byte route's refusal
// carries none of its vocabulary's headers.
func TestServeWithDirectMediaOffStartsNoStateAndAnswersAsBefore(t *testing.T) {
	unsetDirectMediaVars(t)
	started := make(chan *directmedia.Reader, 1)
	opts := serveOpts{configPath: writeValidConfig(t), addrOverride: "127.0.0.1:0", tailscaleCLI: noTailscaleCLI(),
		directMedia: directMediaWiring{Started: func(r *directmedia.Reader) { started <- r }}}
	s := launchServe(t, func(ctx context.Context, stdout, stderr io.Writer) int {
		return runServe(ctx, opts, stdout, stderr)
	})
	select {
	case r := <-started:
		if r != nil {
			t.Fatal("serve started a direct-media reader with every setting off")
		}
	default:
		t.Fatal("serve listens and never decided its direct-media state")
	}
	client := &http.Client{Timeout: 10 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, DisableKeepAlives: true}}
	resp, err := client.Get("https://" + s.addr + "/v1/health")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var health map[string]any
	if resp.StatusCode != 200 || json.Unmarshal(body, &health) != nil {
		t.Fatalf("/v1/health answered %d %s", resp.StatusCode, body)
	}
	if strings.Contains(strings.ToLower(string(body)), "directmedia") {
		t.Errorf("/v1/health names direct media: %s", body)
	}
	resp, err = client.Get("https://" + s.addr + "/v1/download?path=a.flac")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("X-Onebit-Error-Code") != "" || resp.Header.Get("X-Onebit-Error-Scope") != "" {
		t.Errorf("an unauthenticated download answered %d with %v", resp.StatusCode, resp.Header)
	}
	if out := s.stdout.String() + s.stderr.String(); strings.Contains(out, "direct media") {
		t.Errorf("serve says something of direct media:\n%s", out)
	}
}

// dmNow is the fixed clock the direct-media line is asked at.
var dmNow = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

// directMediaSnapshot is a reading published at dmNow whose every part can
// run, its policy and its library hold in time and the hold confirmed then,
// for a test to change one part of.
func directMediaSnapshot() *directmedia.Snapshot {
	return &directmedia.Snapshot{
		PolledAt: dmNow,
		Owners:   []int{0, 990},
		Marker:   directmedia.MarkerReading{State: directmedia.MigrationDirectEnabled},
		Policy: directmedia.PolicyReading{State: directmedia.PolicyCurrent, Taken: &directmedia.Policy{
			Version: 42, IssuedAt: dmNow.Add(-time.Minute), ValidUntil: dmNow.Add(10 * time.Minute)}},
		Hold: directmedia.Hold{State: directmedia.HoldActive, Epoch: 3, CheckedAt: dmNow,
			Version: 1, ValidUntil: dmNow.Add(10 * time.Minute)},
	}
}

// TestTheDirectMediaLineStatesTheState: the line fails for a setting that
// cannot run, an untrusted state (a root run's in its own words), no policy,
// a stale or unvouched one, a library hold that cannot be read (but a
// missing one beside a policy taken with no legacy cutoff, the mirror and
// the hosted-tenant hold off, which is said and is no failure), a hosted
// lapse no poll has confirmed within the bound when asked, and any state
// this bridge does not know; warns for a marker not taken, a newest policy
// not taken beside one in force, and a library held (a hosted lapse said
// confirmed, either side of the bound) or being deleted; is ok otherwise;
// opens with whose reading it is, the hosted-tenant hold among the switches
// on; and says the state alone: no summary claims a refusal, and none names
// the state directory's path.
func TestTheDirectMediaLineStatesTheState(t *testing.T) {
	uid := 990
	abs := dmAbs
	state, music := abs("run", "dm", "state"), abs("srv", "music")
	hosted := &config.Config{DirectMedia: config.DirectMediaConfig{Enabled: true, StateDir: state, SignerUID: &uid}}
	mirror := &config.Config{Mirror: config.MirrorConfig{Enabled: true}, DirectMedia: config.DirectMediaConfig{StateDir: state}}
	hostedAlone := &config.Config{DirectMedia: config.DirectMediaConfig{HostedTenant: true, StateDir: state}}
	hostedBoth := &config.Config{DirectMedia: config.DirectMediaConfig{Enabled: true, HostedTenant: true, StateDir: state, SignerUID: &uid}}
	mirrorBoth := &config.Config{Mirror: config.MirrorConfig{Enabled: true}, DirectMedia: hosted.DirectMedia}
	// noHold takes the library hold's file away, beside a policy taken with
	// c its legacy cutoff, nil for none.
	noHold := func(c *directmedia.Cutoff) func(s *directmedia.Snapshot) {
		return func(s *directmedia.Snapshot) {
			s.Policy.Taken.LegacyCutoff = c
			s.Hold = directmedia.Hold{State: directmedia.HoldUnknown, Reason: directmedia.ReasonMissing}
		}
	}
	lapse := func(checked time.Duration, reasons ...string) func(s *directmedia.Snapshot) {
		return func(s *directmedia.Snapshot) {
			s.Hold = directmedia.Hold{State: directmedia.HoldHeld, Reasons: reasons, Epoch: 4,
				CheckedAt: dmNow.Add(-checked), Version: 2, ValidUntil: dmNow.Add(10 * time.Minute)}
		}
	}
	runs := &config.Config{LibraryRoots: []string{music}, DirectMedia: config.DirectMediaConfig{Enabled: true,
		StateDir: state, SignerUID: &uid, LibraryRoot: music, MetricsSocket: abs("run", "dm", "metrics.sock")}}
	local := func(s *directmedia.Snapshot) { s.Marker = directmedia.MarkerReading{State: directmedia.MigrationLocal} }
	for _, tc := range []struct {
		name   string
		cfg    *config.Config
		change func(s *directmedia.Snapshot)
		root   bool
		status doctor.Status
		says   string
	}{
		{"every part can run", hosted, nil, false, doctor.OK, "policy version 42 current; the library hold active at epoch 3"},
		{"a setting that cannot run", hosted, func(s *directmedia.Snapshot) {
			s.CannotRun = []string{"directMedia.enabled", "directMedia.signerUID"}
		}, false, doctor.Fail, "cannot run: directMedia.enabled, directMedia.signerUID"},
		{"a root run", hosted, func(s *directmedia.Snapshot) {
			s.Marker = directmedia.MarkerReading{State: directmedia.StateUntrusted, Reason: "writable", Element: "way"}
		}, true, doctor.Fail, "this process runs as root"},
		{"a link on the way", hosted, func(s *directmedia.Snapshot) {
			s.Marker = directmedia.MarkerReading{State: directmedia.StateUntrusted, Reason: "link", Element: "way"}
		}, false, doctor.Fail, "the state is untrusted: link at the way"},
		{"a state directory out of reach", hosted, func(s *directmedia.Snapshot) {
			s.Marker = directmedia.MarkerReading{State: directmedia.StateUntrusted, Reason: "state_dir", Element: "directory"}
		}, false, doctor.Fail, "directMedia.stateDir names no directory the bridge can reach"},
		{"a marker whose trust could not be established", hosted, func(s *directmedia.Snapshot) {
			s.Marker = directmedia.MarkerReading{State: directmedia.StateUntrusted, Reason: directmedia.ReasonUninspectable, Element: directmedia.ElementMarker}
		}, false, doctor.Fail, "the state is untrusted: the marker's trust could not be established"},
		{"a marker not taken", hosted, func(s *directmedia.Snapshot) {
			s.Marker = directmedia.MarkerReading{State: directmedia.MigrationDirectEnabled, Reason: "not_json"}
		}, false, doctor.Warn, "the marker is not taken (not_json) and reads as direct_enabled"},
		{"no marker", hosted, func(s *directmedia.Snapshot) {
			s.Marker = directmedia.MarkerReading{State: directmedia.MigrationLocal, Reason: "missing"}
		}, false, doctor.OK, "no marker in the state directory: the library reads as local"},
		{"a marker of a state this bridge does not know", hosted, func(s *directmedia.Snapshot) {
			s.Marker = directmedia.MarkerReading{State: "migrating"}
		}, false, doctor.Fail, "the marker reads a state this bridge does not know"},
		{"a marker of a state this bridge does not know, with a reason", hosted, func(s *directmedia.Snapshot) {
			s.Marker = directmedia.MarkerReading{State: "migrating", Reason: directmedia.ReasonNotJSON}
		}, false, doctor.Fail, "the marker reads a state this bridge does not know"},
		{"no policy taken", hosted, func(s *directmedia.Snapshot) {
			s.Policy = directmedia.PolicyReading{State: directmedia.PolicyNone, Reason: "missing"}
		}, false, doctor.Fail, "no policy taken (missing)"},
		{"a refused file and no policy taken", hosted, func(s *directmedia.Snapshot) {
			s.Policy = directmedia.PolicyReading{State: directmedia.PolicyInvalid, Reason: "writable", Element: "policy"}
		}, false, doctor.Fail, "no policy taken (writable)"},
		{"a stale policy", hosted, func(s *directmedia.Snapshot) {
			s.Policy.State, s.Policy.Taken.ValidUntil = directmedia.PolicyStale, dmNow
		}, false, doctor.Fail, "policy version 42 is stale"},
		{"an unvouched policy", hosted, func(s *directmedia.Snapshot) {
			s.Policy.State, s.CannotRun = directmedia.PolicyUnvouched, []string{"directMedia.libraryRoot"}
		}, false, doctor.Fail, "policy version 42 is not current beside a setting that cannot run"},
		{"a metrics socket that does not serve, the settings able to run it", runs, func(s *directmedia.Snapshot) {
			s.Policy.State, s.CannotRun = directmedia.PolicyUnvouched, []string{"directMedia.metricsSocket"}
		}, false, doctor.Fail, "the metrics socket does not serve, so no policy is current"},
		{"a legacy cutoff in force whose version does not parse", runs, func(s *directmedia.Snapshot) {
			s.Policy.Taken.LegacyCutoff = &directmedia.Cutoff{Since: dmNow.Add(-time.Hour), MinClientVersion: "next"}
		}, false, doctor.Fail, "policy version 42's legacy cutoff is in force with a minClientVersion that does not parse"},
		{"a legacy cutoff not in force whose version does not parse", runs, func(s *directmedia.Snapshot) {
			s.Policy.Taken.LegacyCutoff = &directmedia.Cutoff{Since: dmNow.Add(time.Hour), MinClientVersion: "next"}
		}, false, doctor.OK, "policy version 42 current"},
		{"a policy published current, past its validUntil when asked", hosted, func(s *directmedia.Snapshot) {
			s.Policy.Taken.ValidUntil = dmNow
		}, false, doctor.Fail, "policy version 42 is stale"},
		{"a newest policy not taken", hosted, func(s *directmedia.Snapshot) {
			s.Policy.State, s.Policy.Reason = directmedia.PolicyInvalid, "version_regressed"
		}, false, doctor.Warn, "the newest policy is not taken (version_regressed); version 42 stays in force"},
		{"a newest policy not taken beside one past its validUntil", hosted, func(s *directmedia.Snapshot) {
			s.Policy.State, s.Policy.Reason = directmedia.PolicyInvalid, "version_regressed"
			s.Policy.Taken.ValidUntil = dmNow.Add(-time.Second)
		}, false, doctor.Fail, "the newest policy is not taken (version_regressed), and version 42, the one in force, is stale"},
		{"a newest policy not taken beside one a setting that cannot run leaves unvouched", hosted, func(s *directmedia.Snapshot) {
			s.Policy.State, s.Policy.Reason = directmedia.PolicyInvalid, "version_regressed"
			s.CannotRun = []string{"directMedia.libraryRoot"}
		}, false, doctor.Fail, "the newest policy is not taken (version_regressed), and version 42, the one in force, is not current beside a setting that cannot run"},
		{"a policy of a state this bridge does not know", hosted, func(s *directmedia.Snapshot) { s.Policy.State = "pending" },
			false, doctor.Fail, "the policy reads a state this bridge does not know"},
		{"an active hold no poll has confirmed within the bound when asked", mirror, func(s *directmedia.Snapshot) {
			local(s)
			s.Hold.CheckedAt = dmNow.Add(-directmedia.ConfirmBound - time.Second)
		}, false, doctor.Fail, "the library hold read active at epoch 3 is unconfirmed"},
		{"a hold that cannot be read", mirror, func(s *directmedia.Snapshot) {
			local(s)
			s.Hold = directmedia.Hold{State: directmedia.HoldUnknown, Reason: "stale"}
		}, false, doctor.Fail, "the library hold cannot be read (stale)"},
		{"no library hold, and no cutoff in the policy taken", hosted, noHold(nil), false, doctor.OK,
			"policy version 42 current; no library hold; with these settings new requests ask for none"},
		{"no library hold beside a cutoff in force", hosted, noHold(&directmedia.Cutoff{Since: dmNow.Add(-time.Hour), MinClientVersion: "2.4"}),
			false, doctor.Fail, "the library hold cannot be read (missing)"},
		{"no library hold beside a cutoff that starts later", hosted, noHold(&directmedia.Cutoff{Since: dmNow.Add(time.Hour), MinClientVersion: "2.4"}),
			false, doctor.Fail, "the library hold cannot be read (missing)"},
		{"no library hold, the hosted-tenant hold on beside direct media", hostedBoth, noHold(nil), false, doctor.Fail,
			"the library hold cannot be read (missing)"},
		{"no library hold, the hosted-tenant hold alone", hostedAlone, noHold(nil), false, doctor.Fail,
			"the library hold cannot be read (missing)"},
		{"no library hold, the mirror on beside direct media", mirrorBoth, noHold(nil), false, doctor.Fail,
			"the library hold cannot be read (missing)"},
		{"no library hold, the mirror alone", mirror, noHold(nil), false, doctor.Fail, "the library hold cannot be read (missing)"},
		{"no library hold and no policy taken", hosted, func(s *directmedia.Snapshot) {
			noHold(nil)(s)
			s.Policy = directmedia.PolicyReading{State: directmedia.PolicyNone, Reason: directmedia.ReasonMissing}
		}, false, doctor.Fail, "no policy taken (missing); the library hold cannot be read (missing)"},
		{"no library hold, and a marker that leaves the policy unopened", hosted, func(s *directmedia.Snapshot) {
			noHold(nil)(s)
			local(s)
			s.Policy = directmedia.PolicyReading{State: directmedia.PolicyNone}
		}, false, doctor.Fail, "the marker reads local; the library hold cannot be read (missing)"},
		{"no library hold and a newest policy not taken beside a cutoff in force", hosted, func(s *directmedia.Snapshot) {
			noHold(&directmedia.Cutoff{Since: dmNow.Add(-time.Hour), MinClientVersion: "2.4"})(s)
			s.Policy.State, s.Policy.Reason = directmedia.PolicyInvalid, directmedia.ReasonVersionRegressed
		}, false, doctor.Fail, "version 42 stays in force; the library hold cannot be read (missing)"},
		{"no library hold and a newest policy not taken beside one with no cutoff", hosted, func(s *directmedia.Snapshot) {
			noHold(nil)(s)
			s.Policy.State, s.Policy.Reason = directmedia.PolicyInvalid, directmedia.ReasonVersionRegressed
		}, false, doctor.Warn, "version 42 stays in force; no library hold; with these settings new requests ask for none"},
		{"a stale hold beside a policy with no cutoff", hosted, func(s *directmedia.Snapshot) {
			s.Hold = directmedia.Hold{State: directmedia.HoldUnknown, Reason: directmedia.ReasonStale}
		}, false, doctor.Fail, "the library hold cannot be read (stale)"},
		{"a malformed hold beside a policy with no cutoff", hosted, func(s *directmedia.Snapshot) {
			s.Hold = directmedia.Hold{State: directmedia.HoldUnknown, Reason: directmedia.ReasonNotJSON}
		}, false, doctor.Fail, "the library hold cannot be read (not_json)"},
		{"an untrusted hold beside a policy with no cutoff", hosted, func(s *directmedia.Snapshot) {
			s.Hold = directmedia.Hold{State: directmedia.HoldUnknown, Reason: directmedia.ReasonWritable, Element: directmedia.ElementHold}
		}, false, doctor.Fail, "the library hold cannot be read (writable)"},
		{"a library held", mirror, func(s *directmedia.Snapshot) {
			local(s)
			s.Hold = directmedia.Hold{State: directmedia.HoldHeld, Reasons: []string{"fair_use"}, Epoch: 4}
		}, false, doctor.Warn, "the library is held (fair_use)"},
		{"a library being deleted", mirror, func(s *directmedia.Snapshot) {
			local(s)
			s.Hold = directmedia.Hold{State: directmedia.HoldDeleting, Epoch: 4}
		}, false, doctor.Warn, "the library is being deleted"},
		{"a hold of a state this bridge does not know", mirror, func(s *directmedia.Snapshot) {
			local(s)
			s.Hold = directmedia.Hold{State: "paused"}
		}, false, doctor.Fail, "the library hold reads a state this bridge does not know"},
		{"root alone owns", mirror, func(s *directmedia.Snapshot) {
			local(s)
			s.Owners = []int{0}
		}, false, doctor.OK, "the state's owner is root alone"},
		{"the hosted-tenant hold alone, the policy not read", hostedAlone, nil, false, doctor.OK,
			"a reading taken now: the hosted-tenant hold on; the marker reads direct_enabled; the library hold active at epoch 3"},
		{"a hosted lapse confirmed", hostedAlone, lapse(0, "lapsed"), false, doctor.Warn, "the library is held (lapsed), the hold confirmed"},
		{"a hosted lapse at its confirmation's bound", hostedAlone, lapse(directmedia.ConfirmBound, "lapsed"), false, doctor.Warn,
			"the library is held (lapsed), the hold confirmed"},
		{"a hosted lapse past its confirmation's bound", hostedAlone, lapse(directmedia.ConfirmBound+time.Nanosecond, "lapsed"), false,
			doctor.Fail, "the library is held (lapsed) and unconfirmed: no poll has confirmed it within 5s"},
		{"a hosted lapse past its file's validUntil", hostedAlone, func(s *directmedia.Snapshot) {
			lapse(0, "lapsed")(s)
			s.Hold.ValidUntil = dmNow
		}, false, doctor.Fail, "the library is held (lapsed) and unconfirmed: its file's validUntil has passed"},
		{"a hosted lapse beside fair use", hostedAlone, lapse(time.Minute, "fair_use", "lapsed"), false, doctor.Warn,
			"the library is held (fair_use, lapsed)"},
		{"a lapse with no hosted-tenant hold", mirror, func(s *directmedia.Snapshot) {
			local(s)
			lapse(time.Minute, "lapsed")(s)
		}, false, doctor.Warn, "the library is held (lapsed)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := directMediaSnapshot()
			if tc.change != nil {
				tc.change(s)
			}
			c := directMediaCheck(tc.cfg, s, tc.root, "a reading taken now: ", dmNow)
			if c.Name != directMediaCheckName || c.Status != tc.status || !strings.Contains(c.Summary, tc.says) {
				t.Errorf("the line is %s %q, want %s saying %q", c.Status, c.Summary, tc.status, tc.says)
			}
			if !strings.HasPrefix(c.Summary, "a reading taken now: ") {
				t.Errorf("the line %q does not say whose reading it is", c.Summary)
			}
			if (c.Status == doctor.OK) != (c.Hint == "") {
				t.Errorf("a %s line's hint is %q", c.Status, c.Hint)
			}
			if tc.root && !strings.Contains(c.Hint, "the metrics socket") {
				t.Errorf("a root run's hint %q does not say what a run as root verifies", c.Hint)
			}
			if strings.Contains(strings.ToLower(c.Summary), "refus") {
				t.Errorf("the line claims a refusal: %q", c.Summary)
			}
			if strings.Contains(c.Summary, "confirmed") && !strings.Contains(tc.says, "confirmed") {
				t.Errorf("the line %q speaks of a confirmation its case has no words for", c.Summary)
			}
			if strings.Contains(c.Summary+c.Hint, filepath.Dir(state)) {
				t.Errorf("the line names the state directory's path: %q %q", c.Summary, c.Hint)
			}
			if strings.Contains(c.Summary, "no directory the bridge can reach") != strings.Contains(tc.says, "no directory the bridge can reach") {
				t.Errorf("the line %q says whether the directory can be reached, where the reading says otherwise", c.Summary)
			}
		})
	}
	if got := doctorDirectMedia(&config.Config{})(context.Background()); got != nil {
		t.Errorf("with direct media and the mirror off, the doctor has the line %v", got)
	}
}

// TestOnlyBridgeDoctorsOwnReadingLeavesTheServesPolicyToTheConsole: where a
// missing library hold is no failure, bridge doctor's line adds that it goes
// by the files as they are now and that the console shows what a running
// serve goes by, since its fresh reader can take a policy that serve did not
// (one at a lower version) while an earlier cutoff is in force there; the
// console's line, which is that serve's own reading, adds nothing, and fails
// for the same file while serve holds the earlier cutoff. A missing hold
// that is asked, and a hold that is there, add nothing to either.
func TestOnlyBridgeDoctorsOwnReadingLeavesTheServesPolicyToTheConsole(t *testing.T) {
	const none = "no library hold; with these settings new requests ask for none"
	const clause = none + "; this goes by the files as they are now: what a running serve goes by is on the console's Diagnostics page"
	cfg := &config.Config{DirectMedia: config.DirectMediaConfig{Enabled: true, StateDir: dmAbs("run", "dm", "state")}}
	reading := func(c *directmedia.Cutoff, h directmedia.Hold) *directmedia.Snapshot {
		s := directMediaSnapshot()
		s.Policy.Taken.LegacyCutoff, s.Hold = c, h
		return s
	}
	missing := directmedia.Hold{State: directmedia.HoldUnknown, Reason: directmedia.ReasonMissing}
	console := func(s *directmedia.Snapshot) doctor.Check {
		t.Helper()
		got := servingDirectMediaCheck(cfg, func() *directmedia.Snapshot { return s }, func() time.Time { return dmNow })(cfg)(context.Background())
		if len(got) != 1 {
			t.Fatalf("the console has %d lines, want one", len(got))
		}
		return got[0]
	}
	if c := freshDirectMediaCheck(cfg, reading(nil, missing), false, dmNow); c.Status != doctor.OK || !strings.HasSuffix(c.Summary, clause) {
		t.Errorf("bridge doctor's line is %s %q, want ok ending %q", c.Status, c.Summary, clause)
	}
	if c := console(reading(nil, missing)); c.Status != doctor.OK || !strings.HasSuffix(c.Summary, none) {
		t.Errorf("the console's line is %s %q, want ok ending %q", c.Status, c.Summary, none)
	}
	held := reading(&directmedia.Cutoff{Since: dmNow.Add(-time.Hour), MinClientVersion: "2.4"}, missing)
	held.Policy.State, held.Policy.Reason = directmedia.PolicyInvalid, directmedia.ReasonVersionRegressed
	if c := console(held); c.Status != doctor.Fail || !strings.Contains(c.Summary, "the library hold cannot be read (missing)") {
		t.Errorf("with the earlier cutoff in force in serve the console's line is %s %q, want a fail for the missing hold", c.Status, c.Summary)
	}
	for name, s := range map[string]*directmedia.Snapshot{"a missing hold that is asked": held, "a hold that is there": directMediaSnapshot()} {
		if c := freshDirectMediaCheck(cfg, s, false, dmNow); strings.Contains(c.Summary, "Diagnostics") || strings.Contains(c.Summary, none) {
			t.Errorf("%s: bridge doctor's line is %q", name, c.Summary)
		}
		if c := console(s); strings.Contains(c.Summary, "Diagnostics") || strings.Contains(c.Summary, none) {
			t.Errorf("%s: the console's line is %q", name, c.Summary)
		}
	}
}

// dmAbs is the path of parts, absolute on every target: rooted at the
// working directory's volume ("/" off Windows), and short enough for
// sun_path.
func dmAbs(parts ...string) string {
	root := string(filepath.Separator)
	if wd, err := os.Getwd(); err == nil && filepath.VolumeName(wd) != "" {
		root = filepath.VolumeName(wd) + root
	}
	return filepath.Join(append([]string{root}, parts...)...)
}

// TestARootRunOfAMirrorOnlyDoctorClaimsNoMetricsSocket: bridge doctor run
// as root (UID 0 through its trust seam) over a mirror-only configuration
// whose every setting can run fails the line for the root run's untrusted
// state, and its hint says to run the check as the bridge's own user and
// names no metrics socket, which a mirror-only run never asks; a root run
// with direct media on keeps the socket in its hint
// (TestTheDirectMediaLineStatesTheState's root row).
func TestARootRunOfAMirrorOnlyDoctorClaimsNoMetricsSocket(t *testing.T) {
	root, signer := 0, 990
	cfg := &config.Config{Mirror: config.MirrorConfig{Enabled: true}, DirectMedia: config.DirectMediaConfig{
		StateDir: dmAbs("run", "dm", "state"), SignerSocket: dmAbs("run", "dm", "signer.sock"), SignerUID: &signer,
		CapabilityHost: "media.example"}}
	if cannot := cfg.DirectMediaCannotRun(); cannot != nil {
		t.Fatalf("the mirror-only settings name %v among what cannot run, want none", cannot)
	}
	prev := directMediaDoctorTrust
	directMediaDoctorTrust = directmedia.Trust{BridgeUID: &root}
	t.Cleanup(func() { directMediaDoctorTrust = prev })
	checks := doctorDirectMedia(cfg)(context.Background())
	if len(checks) != 1 || checks[0].Status != doctor.Fail ||
		!strings.Contains(checks[0].Summary, "the state is untrusted: this process runs as root") {
		t.Fatalf("the line is %+v, want a fail for the root run's untrusted state", checks)
	}
	if hint := checks[0].Hint; !strings.Contains(hint, "run bridge serve, and this check, as the bridge's own user") ||
		strings.Contains(hint, "metrics socket") {
		t.Errorf("the hint is %q, want it to say to run the check as the bridge's own user, naming no metrics socket", hint)
	}
}

// dialFailure is a failure a stub dial of the metrics socket answers: the
// call that gave it, its errno, and what the doctor's note says the dial
// lacked ("" for no resource).
type dialFailure struct {
	name   string
	call   string
	errno  syscall.Errno
	lacked string
}

// TestADialTheDoctorHadNoResourceForLeavesTheSocketUnverified: a dial of the
// metrics socket that fails for want of a resource of the doctor's process
// or its host, by the errors its platform gives for it
// (dialResourceFailures: EMFILE, ENFILE, ENOBUFS and ENOMEM off Windows,
// Winsock's and Windows' own there), says first that this process or its
// host had none of it to spare for a connection to the metrics socket, then
// that whether it serves is therefore not verified, naming no path, its hint
// to run the doctor again once there is; a dial this user is denied, by its
// platform's errors (dialDeniedFailures), keeps the permission note and its
// hint; a dial refused, or of nothing there (dialAbsentFailures), is a
// socket that does not serve.
func TestADialTheDoctorHadNoResourceForLeavesTheSocketUnverified(t *testing.T) {
	type row struct {
		dialFailure
		serves     bool
		says, hint string
	}
	var rows []row
	for _, f := range dialResourceFailures {
		rows = append(rows, row{f, true,
			"this process or its host had no " + f.lacked + " to spare for a connection to the metrics socket, so whether it serves is not verified",
			"run bridge doctor again once this process and its host have " + f.lacked + " to spare"})
	}
	for _, f := range dialDeniedFailures {
		rows = append(rows, row{f, true, "whether the metrics socket serves is not verified: this user may not reach its path", asRootAndAsTheBridge})
	}
	for _, f := range dialAbsentFailures {
		rows = append(rows, row{f, false, "", ""})
	}
	for _, c := range rows {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "m.sock")
			dialled := 0
			dial := func(network, address string, _ time.Duration) (net.Conn, error) {
				dialled++
				return nil, &net.OpError{Op: "dial", Net: network, Addr: &net.UnixAddr{Name: address, Net: network},
					Err: os.NewSyscallError(c.call, c.errno)}
			}
			serves, note, hint := metricsSocketFound(path, t.TempDir(), dial)
			if dialled != 1 || serves != c.serves || note != c.says || hint != c.hint {
				t.Fatalf("after %d dials: serves %v, note %q, hint %q; want one dial, serves %v, note %q, hint %q",
					dialled, serves, note, hint, c.serves, c.says, c.hint)
			}
			if strings.Contains(note+hint, path) {
				t.Errorf("the note %q or the hint %q names the socket's path", note, hint)
			}
		})
	}
}

// TestTheConsoleJudgesServesSnapshotAtTheTimeOfAsking: the console's line is
// asked twice of one snapshot serve's reader published, the clock alone
// moved between: ok the first time, and the second time an active library
// hold whose confirmation has lapsed (its file's validUntil two seconds after
// the confirmation, the clock run back behind it, a nanosecond past the
// five-second bound) and a policy past its validUntil are each said, never
// shown healthy; at the bound itself the hold is still confirmed.
func TestTheConsoleJudgesServesSnapshotAtTheTimeOfAsking(t *testing.T) {
	uid := 990
	boot := &config.Config{DirectMedia: config.DirectMediaConfig{Enabled: true, StateDir: "/run/dm/state", SignerUID: &uid}}
	const healthy = "serve's reading: direct media on (resolver off); the marker reads direct_enabled; policy version 42 current; the library hold active at epoch 3"
	for _, tc := range []struct {
		name   string
		change func(s *directmedia.Snapshot)
		then   time.Time
		status doctor.Status
		says   string
	}{
		{"the hold's file expires two seconds after its confirmation", func(s *directmedia.Snapshot) {
			s.Hold.ValidUntil = s.Hold.CheckedAt.Add(2 * time.Second)
		}, dmNow.Add(2 * time.Second), doctor.Fail, "the library hold read active at epoch 3 is unconfirmed: its file's validUntil has passed"},
		{"the clock run back behind the confirmation", nil, dmNow.Add(-time.Second),
			doctor.Fail, "the library hold read active at epoch 3 is unconfirmed: the clock is behind its last confirmation"},
		{"exactly the five-second bound", nil, dmNow.Add(directmedia.ConfirmBound), doctor.OK, healthy},
		{"a nanosecond past the bound", nil, dmNow.Add(directmedia.ConfirmBound + time.Nanosecond),
			doctor.Fail, "the library hold read active at epoch 3 is unconfirmed: no poll has confirmed it within 5s"},
		{"the policy's validUntil reached", func(s *directmedia.Snapshot) {
			s.Policy.Taken.ValidUntil = dmNow.Add(3 * time.Second)
		}, dmNow.Add(3 * time.Second), doctor.Fail, "policy version 42 is stale; the library hold active at epoch 3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := directMediaSnapshot()
			if tc.change != nil {
				tc.change(s)
			}
			published := s
			now := dmNow
			check := servingDirectMediaCheck(boot, func() *directmedia.Snapshot { return published }, func() time.Time { return now })
			first := check(boot)(context.Background())
			if len(first) != 1 || first[0].Status != doctor.OK || first[0].Summary != healthy {
				t.Fatalf("asked at the poll, the line is %+v, want ok %q", first, healthy)
			}
			now = tc.then
			second := check(boot)(context.Background())
			if len(second) != 1 || second[0].Status != tc.status || !strings.Contains(second[0].Summary, tc.says) {
				t.Errorf("asked %v after the poll, the line is %+v, want %s saying %q", tc.then.Sub(dmNow), second, tc.status, tc.says)
			}
		})
	}
}
