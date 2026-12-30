package api

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/directmedia"
)

// TestExportIOSOutputFixtures collects independently simulated players into one
// OutputsResponse fixture. Each element comes from the real HTTP handler; a live
// bridge lists only its own player. Export after the manifest package with -p=1.
func TestExportIOSOutputFixtures(t *testing.T) {
	auth := outputsToken(t)
	token, _, err := auth.Mint("fixture")
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeBridgeOutput{enabled: true}
	server := New(&config.Config{LibraryName: "iOS fixtures"}, auth, nil, "fixture-fingerprint").WithBridgeOutput(fake)
	handler := server.Handler()
	document := OutputsResponse{Outputs: []OutputInfo{}}
	records := []map[string]any{}
	for i, name := range []string{"dsd_open", "dsd_released", "dsd_revoked", "pcm_open", "empty_tuples", "no_backend", "dop_open"} {
		f := listedPlayer()
		f.UUID = fmt.Sprintf("7d444840-9dc0-11d1-b245-%012d", i+1)
		f.DSDMode = "native"
		f.DSDPlayback = &OutputDSDPlayback{BootID: "fixture-boot", PolicyGeneration: 9, Reason: "fixture display reason",
			Converted: []OutputDSDConverted{}, Refused: []OutputDSDRefused{}, Warnings: []OutputDSDWarning{}, Tuples: []OutputDSDTuple{
				{Format: "DSD_U32_BE", BitRate: 2822400, Channels: 2, PolicyID: "native-be", Pause: "kernel", TailMS: 10, PrefillMS: 20},
				{Format: "DSD_U32_LE", BitRate: 5644800, Channels: 2, PolicyID: "native-le", Pause: "silence", TailMS: 0, PrefillMS: 0},
				{Format: "DSD_U16_LE", BitRate: 2822400, Channels: 2, PolicyID: "native-16", Pause: "kernel", TailMS: 5, PrefillMS: 10},
			}}
		f.Codecs = append(f.Codecs, "dsf", "dff")
		f.Playback = &OutputPlayback{BootID: "fixture-boot", PolicyGeneration: 8, Session: 41, Occurrence: 51, State: "open", Format: "DSD_U32_BE", RateHz: 88200, LogicalRate: 2822400, Channels: 2, ValidBits: 1, PolicyID: "native-be"}
		// What a seek within a track takes (B674), which this bridge states in
		// every state; no_backend below has none, as a bridge before B674.
		f.TimeSeekPCM, f.TimeSeekDSD = TimeSeekSupported, TimeSeekUnsupported
		switch name {
		case "dsd_open":
			f.State = "playing"
		case "dsd_released":
			f.State = "paused"
			f.Playback.State = "released"
		case "dsd_revoked":
			f.Playback.State = "revoked"
			f.DSDPlayback.Tuples = []OutputDSDTuple{}
			f.DSDPlayback.Reason = "approval_unavailable"
			f.Codecs = listedPlayer().Codecs
		case "pcm_open":
			f.State = "playing"
			f.Playback.Session = 42
			f.Playback.Occurrence = 52
			f.Playback.Format = "S32_LE"
			f.Playback.RateHz = 48000
			f.Playback.LogicalRate = 0
			f.Playback.ValidBits = 24
			f.Playback.PolicyID = ""
		case "empty_tuples":
			f.Playback = nil
			f.DSDPlayback.Tuples = []OutputDSDTuple{}
			f.DSDPlayback.Reason = ""
			f.Codecs = listedPlayer().Codecs
		case "no_backend":
			f.Playback = nil
			f.DSDPlayback = nil
			f.Codecs = listedPlayer().Codecs
			f.State = "unavailable"
			f.Reason = "starting"
			f.TimeSeekPCM, f.TimeSeekDSD = "", ""
		case "dop_open":
			// DoP where native is not played (B470 2d.2), the bound DAC's
			// model and firmware, and a DoP occurrence's observation.
			observed := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
			f.State, f.DSDMode, f.AllowDoP = "playing", "auto", true
			f.DSDPlayback.Model, f.DSDPlayback.BCDDevice = "iFi GO bar", "0123"
			f.DSDPlayback.Tuples = []OutputDSDTuple{
				{Format: "S32_LE", BitRate: 2822400, Channels: 2, PolicyID: "dop-64", Pause: "kernel", TailMS: 10, PrefillMS: 0, Transport: "dop"},
				{Format: "DSD_U32_LE", BitRate: 5644800, Channels: 2, PolicyID: "native-le", Pause: "silence", TailMS: 0, PrefillMS: 0},
				{Format: "S32_LE", BitRate: 11289600, Channels: 2, PolicyID: "dop-256", Pause: "kernel", TailMS: 25, PrefillMS: 10, Transport: "dop"},
			}
			f.Playback.Format, f.Playback.RateHz, f.Playback.PolicyID = "S32_LE", 176400, "dop-64"
			f.Playback.Transport, f.Playback.PackingVersion, f.Playback.ObservedAt = "dop", 1, &observed
		}
		fake.set(f)
		request := httptest.NewRequest(http.MethodGet, "/v1/outputs", nil)
		request.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", name, response.Code, response.Body.String())
		}
		elements := rawElements(t, response.Body.Bytes())
		if len(elements) != 1 {
			t.Fatalf("%s: %d outputs", name, len(elements))
		}
		// Assert every value survived the facts-to-DTO-to-HTTP pipeline,
		// including nonempty revision/reason and the exact transport fields.
		var decoded OutputBridge
		if err := json.Unmarshal(elements[0]["bridge"], &decoded); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(decoded.DSDPlayback, f.DSDPlayback) || !reflect.DeepEqual(decoded.Playback, f.Playback) {
			t.Fatalf("%s: serialized policy or occurrence differs from source facts", name)
		}
		var wantSeek *OutputTimeSeek
		if f.TimeSeekPCM != "" || f.TimeSeekDSD != "" {
			wantSeek = &OutputTimeSeek{PCM: f.TimeSeekPCM, DSD: f.TimeSeekDSD}
		}
		if !reflect.DeepEqual(decoded.TimeSeek, wantSeek) {
			t.Fatalf("%s: serialized timeSeek %+v differs from source facts", name, decoded.TimeSeek)
		}
		var bridge map[string]json.RawMessage
		if err := json.Unmarshal(elements[0]["bridge"], &bridge); err != nil {
			t.Fatal(err)
		}
		if name == "no_backend" {
			for _, key := range []string{"dsdPlayback", "playback"} {
				if _, ok := bridge[key]; ok {
					t.Fatalf("%s unexpectedly present", key)
				}
			}
		} else {
			var cap map[string]json.RawMessage
			if err := json.Unmarshal(bridge["dsdPlayback"], &cap); err != nil {
				t.Fatal(err)
			}
			if string(cap["policyGeneration"]) != "9" {
				t.Fatal("capability generation lost")
			}
			// No record stands behind an owner's qualification since the
			// cutover: neither member is sent (B728 B8).
			for _, key := range []string{"qualificationRevision", "qualifiedOn"} {
				if _, ok := cap[key]; ok {
					t.Fatalf("%s: dsdPlayback carries %s", name, key)
				}
			}
			if name == "empty_tuples" || name == "dsd_revoked" {
				if string(cap["tuples"]) != "[]" {
					t.Fatal("empty tuples must be []")
				}
			} else {
				var tuples []OutputDSDTuple
				if err := json.Unmarshal(cap["tuples"], &tuples); err != nil {
					t.Fatal(err)
				}
				if len(tuples) != 3 || tuples[0].Pause != "kernel" || tuples[1].Pause != "silence" {
					t.Fatal("native tuple coverage lost")
				}
			}
			if name == "empty_tuples" {
				if _, ok := cap["reason"]; ok {
					t.Fatal("empty reason emitted")
				}
				if _, ok := bridge["playback"]; ok {
					t.Fatal("uninstalled playback emitted")
				}
			} else {
				var live map[string]json.RawMessage
				if err := json.Unmarshal(bridge["playback"], &live); err != nil {
					t.Fatal(err)
				}
				for _, key := range []string{"bootId", "policyGeneration", "session", "occurrence", "state", "format", "rateHz", "logicalRate", "channels", "validBits"} {
					if _, ok := live[key]; !ok {
						t.Fatalf("missing %s", key)
					}
				}
				if string(live["policyGeneration"]) != "8" || string(live["state"]) != fmt.Sprintf("%q", f.Playback.State) {
					t.Fatal("observation replaced by capability")
				}
				want := "2822400"
				if name == "pcm_open" {
					want = "0"
					if _, ok := live["policyId"]; ok {
						t.Fatal("PCM policyId emitted")
					}
				}
				if string(live["logicalRate"]) != want {
					t.Fatalf("%s: logicalRate %s", name, live["logicalRate"])
				}
			}
		}
		input, err := json.Marshal(f)
		if err != nil {
			t.Fatal(err)
		}
		records = append(records, map[string]any{"case": name, "document": "dsd_outputs.json", "outputIndex": i, "inputKind": "BridgeOutputFacts JSON", "inputSHA256": fmt.Sprintf("%x", sha256.Sum256(input)), "input": json.RawMessage(input)})
		var rendered OutputsResponse
		if err := json.Unmarshal(response.Body.Bytes(), &rendered); err != nil {
			t.Fatal(err)
		}
		document.Outputs = append(document.Outputs, rendered.Outputs...)
	}
	b, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	// Provenance is built in memory even when publication is disabled.
	metadata, err := json.Marshal(records)
	if err != nil {
		t.Fatal(err)
	}
	if dir := os.Getenv("BRIDGE_EXPORT_IOS_FIXTURES"); dir != "" {
		path := filepath.Join(dir, "fixtures-info.json")
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("run manifest exporter first with -p=1: %v", err)
		}
		var info map[string]json.RawMessage
		if err := json.Unmarshal(data, &info); err != nil {
			t.Fatal(err)
		}
		info["outputRecords"] = metadata
		data, err = json.MarshalIndent(info, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "dsd_outputs.json"), append(b, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(data, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestIOSOutputFixturesWithoutProvenance(t *testing.T) {
	t.Setenv("BRIDGE_EXPORT_IOS_FIXTURES", "")
	t.Setenv("BRIDGE_FIXTURE_COMMIT", "")
	t.Setenv("GIT_DIR", filepath.Join(t.TempDir(), "missing.git"))
	t.Setenv("PATH", t.TempDir())
	TestExportIOSOutputFixtures(t)
}

// renderSignerAnswers is the answers of POST /v1/media-url to a resolve the
// signer is asked for, each a case name and the route's response: set by the
// Linux tests (media_url_linux_test.go), where the signer's transport runs,
// and nil elsewhere.
var renderSignerAnswers func(t *testing.T) map[string]*httptest.ResponseRecorder

// TestExportIOSMediaURLFixtures renders POST /v1/media-url's answers (backlog
// B1004 PR 3c) through Server.Handler(), the shapes the app decodes: each
// bridge reason, every error the route writes with its headers, and, on
// Linux, the direct answer, the signer's refusals and the bridge's reason
// where the signer gives no answer; each is checked here whether or not it is
// exported, and BRIDGE_EXPORT_IOS_FIXTURES writes them as
// media_url_answers.json. The export runs on Linux alone.
func TestExportIOSMediaURLFixtures(t *testing.T) {
	cases := map[string]*httptest.ResponseRecorder{}
	fx := newResolverFixture(t)
	do := func(name, method, body string, set func(*directmedia.Snapshot)) {
		fx.set(set)
		req := httptest.NewRequest(method, "/v1/media-url", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+fx.token)
		rr := httptest.NewRecorder()
		fx.srv.Handler().ServeHTTP(rr, req)
		cases[name] = rr
	}
	marker := func(s *directmedia.Snapshot) { s.Marker = directmedia.MarkerReading{State: directmedia.MigrationLocal} }
	original := `{"path":"` + dmBig + `"}`
	do("bridge not_migrated", http.MethodPost, original, marker)
	do("bridge publication_pending", http.MethodPost, original, func(s *directmedia.Snapshot) {
		s.Policy.Taken.PublicationPending = []directmedia.Representation{{Path: "Artist/Album/01.flac"}}
	})
	do("bridge local_variant", http.MethodPost, `{"path":"`+dmSmall+`","variant":"`+dmVariant+`"}`, nil)
	do("bridge non_r2_source", http.MethodPost, `{"path":"Upstream/ok.flac"}`, nil)
	do("bridge operator_rollback", http.MethodPost, original, func(s *directmedia.Snapshot) { s.Policy.Taken.DeliveryMode = directmedia.DeliveryBridge })
	do("400 bad_request", http.MethodPost, `{"path":"R2/x.flac","tenant":"t"}`, nil)
	do("400 invalid_path", http.MethodPost, `{"path":"Nowhere/x.flac"}`, nil)
	do("400 invalid_variant", http.MethodPost, `{"path":"`+dmBig+`","variant":7}`, nil)
	do("404 not_found", http.MethodPost, `{"path":"R2/Artist/Album/02.flac"}`, nil)
	do("404 variant_not_found", http.MethodPost, `{"path":"`+dmSmall+`","variant":"optimized-v9-1-1"}`, nil)
	do("403 library_held", http.MethodPost, original, heldBy("fair_use"))
	do("503 policy_unavailable", http.MethodPost, original, func(s *directmedia.Snapshot) {
		s.Hold = directmedia.Hold{State: directmedia.HoldUnknown, Reason: directmedia.ReasonMissing}
	})
	do("405 method_not_allowed", http.MethodGet, "", nil)
	if renderSignerAnswers != nil {
		for name, rr := range renderSignerAnswers(t) {
			cases[name] = rr
		}
	}
	fx.srv.WithDirectMedia(nil)
	do("404 direct_media_not_supported", http.MethodPost, original, nil)
	var records []map[string]any
	for _, name := range slices.Sorted(maps.Keys(cases)) {
		rr := cases[name]
		var body map[string]json.RawMessage
		if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		want := []string{"delivery", "reason"}
		switch {
		case rr.Code >= 400:
			want = []string{"error", "message"}
			if code := rr.Header().Get(directmedia.HeaderErrorCode); string(body["error"]) != strconv.Quote(code) {
				t.Errorf("%s: the body's error %s, the header %q", name, body["error"], code)
			}
		case strings.Contains(name, "direct"):
			want = []string{"delivery", "url", "expiresAt", "size", "objectVersion", "etag"}
		}
		// A case is named for its answer: an error's status and code, or a
		// 200's own delivery, a bridge's with its reason.
		answer := strconv.Itoa(rr.Code) + " " + rr.Header().Get(directmedia.HeaderErrorCode)
		if rr.Code == http.StatusOK {
			answer = strings.Trim(string(body["delivery"]), `"`)
			if reason := body["reason"]; reason != nil {
				answer += " " + strings.Trim(string(reason), `"`)
			}
		}
		if answer != name {
			t.Errorf("%s: answered %d %s", name, rr.Code, rr.Body.Bytes())
		}
		if len(body) != len(want) {
			t.Errorf("%s: members %v, want %v", name, slices.Sorted(maps.Keys(body)), want)
		}
		for _, k := range want {
			if body[k] == nil {
				t.Errorf("%s: no %s in %s", name, k, rr.Body.Bytes())
			}
		}
		records = append(records, map[string]any{"case": name, "status": rr.Code, "errorCode": rr.Header().Get(directmedia.HeaderErrorCode),
			"errorScope": rr.Header().Get(directmedia.HeaderErrorScope), "retryAfter": rr.Header().Get("Retry-After"),
			"allow": rr.Header().Get("Allow"), "body": json.RawMessage(rr.Body.Bytes())})
	}
	if dir := os.Getenv("BRIDGE_EXPORT_IOS_FIXTURES"); dir != "" {
		if renderSignerAnswers == nil {
			t.Fatal("export the media-url answers on Linux, where the signer's transport runs")
		}
		b, err := json.MarshalIndent(map[string]any{"answers": records}, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "media_url_answers.json"), append(b, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
	}
}
