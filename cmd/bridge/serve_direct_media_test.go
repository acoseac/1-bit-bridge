package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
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

// directMediaSnapshot is a reading whose every part can run, for a test to
// change one part of.
func directMediaSnapshot() *directmedia.Snapshot {
	return &directmedia.Snapshot{
		Owners: []int{0, 990},
		Marker: directmedia.MarkerReading{State: directmedia.MigrationDirectEnabled},
		Policy: directmedia.PolicyReading{State: directmedia.PolicyCurrent, Taken: &directmedia.Policy{Version: 42}},
		Hold:   directmedia.Hold{State: directmedia.HoldActive, Epoch: 3},
	}
}

// TestTheDirectMediaLineStatesTheState: the line fails for a setting that
// cannot run, an untrusted state (a root run's in its own words), no policy,
// a stale or unvouched one, a library hold that cannot be read, and any
// state this bridge does not know; warns for a marker not taken, a newest
// policy not taken beside one in force, and a library held or being
// deleted; is ok otherwise; opens with whose reading it is; and says the
// state alone: no summary claims a refusal, and none names the state
// directory's path.
func TestTheDirectMediaLineStatesTheState(t *testing.T) {
	uid := 990
	hosted := &config.Config{DirectMedia: config.DirectMediaConfig{Enabled: true, StateDir: "/run/dm/state", SignerUID: &uid}}
	mirror := &config.Config{Mirror: config.MirrorConfig{Enabled: true}, DirectMedia: config.DirectMediaConfig{StateDir: "/run/dm/state"}}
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
		{"a stale policy", hosted, func(s *directmedia.Snapshot) { s.Policy.State = directmedia.PolicyStale },
			false, doctor.Fail, "policy version 42 is stale"},
		{"an unvouched policy", hosted, func(s *directmedia.Snapshot) { s.Policy.State = directmedia.PolicyUnvouched },
			false, doctor.Fail, "policy version 42 is not current beside a setting that cannot run"},
		{"a newest policy not taken", hosted, func(s *directmedia.Snapshot) {
			s.Policy.State, s.Policy.Reason = directmedia.PolicyInvalid, "version_regressed"
		}, false, doctor.Warn, "the newest policy is not taken (version_regressed); version 42 stays in force"},
		{"a policy of a state this bridge does not know", hosted, func(s *directmedia.Snapshot) { s.Policy.State = "pending" },
			false, doctor.Fail, "the policy reads a state this bridge does not know"},
		{"a hold that cannot be read", mirror, func(s *directmedia.Snapshot) {
			local(s)
			s.Hold = directmedia.Hold{State: directmedia.HoldUnknown, Reason: "stale"}
		}, false, doctor.Fail, "the library hold cannot be read (stale)"},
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
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := directMediaSnapshot()
			if tc.change != nil {
				tc.change(s)
			}
			c := directMediaCheck(tc.cfg, s, tc.root, "a reading taken now: ")
			if c.Name != directMediaCheckName || c.Status != tc.status || !strings.Contains(c.Summary, tc.says) {
				t.Errorf("the line is %s %q, want %s saying %q", c.Status, c.Summary, tc.status, tc.says)
			}
			if !strings.HasPrefix(c.Summary, "a reading taken now: ") {
				t.Errorf("the line %q does not say whose reading it is", c.Summary)
			}
			if (c.Status == doctor.OK) != (c.Hint == "") {
				t.Errorf("a %s line's hint is %q", c.Status, c.Hint)
			}
			if strings.Contains(strings.ToLower(c.Summary), "refus") {
				t.Errorf("the line claims a refusal: %q", c.Summary)
			}
			if strings.Contains(c.Summary+c.Hint, "/run/dm") {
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
