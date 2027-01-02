package admin

import (
	"bytes"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/config"
)

// TestTheSettingsPatchRefusesACustomEndpointCarryingACredential drives the
// console's settings PATCH with a custom endpoint carrying a secret in each
// part of a URL that can carry one, in the array form and the textarea
// form (backlog B54). /v1/health publishes the list to any caller and every
// pairing QR carries it, so a list the operator TYPES with such an entry is
// refused whole (400 `validate`, the config and the file untouched), and the
// refusal names the entry by position, scheme and host, never the secret.
// Storing it without the part would store a URL nobody typed: that repair is
// for a list a config already holds (config.ValidateCustomEndpoints). The
// same lists without the secret save, `live`.
func TestTheSettingsPatchRefusesACustomEndpointCarryingACredential(t *testing.T) {
	const secret = "s3cret-Pw"
	for _, tc := range []struct {
		name  string
		typed string // the entry, second in the list
		clean string // the same endpoint without the secret
		text  bool   // sent as customEndpointsText
	}{
		{"a password", "https://user:" + secret + "@bridge.example:7788", "https://bridge.example:7788", false},
		{"a token as the user name", "https://" + secret + "@bridge.example:7788", "https://bridge.example:7788", false},
		{"a query", "https://bridge.example:7788/?token=" + secret, "https://bridge.example:7788/", false},
		{"a fragment, in the textarea", "https://bridge.example:7788/#" + secret, "https://bridge.example:7788/", true},
		{"a password, in the textarea", "https://user:" + secret + "@bridge.example:7788", "https://bridge.example:7788", true},
	} {
		body := func(entry string) map[string]any {
			list := []string{"https://ok.example:7788", entry}
			if tc.text {
				return map[string]any{"customEndpointsText": strings.Join(list, "\n")}
			}
			return map[string]any{"customEndpoints": list}
		}
		t.Run(tc.name, func(t *testing.T) {
			srv, _, cfgPath := newTestServer(t)
			fileBefore, err := os.ReadFile(cfgPath)
			if err != nil {
				t.Fatal(err)
			}
			var refused struct{ Error, Message string }
			code := doJSON(t, srv.Handler(), "PATCH", "/api/settings", body(tc.typed), &refused)
			if code != 400 || refused.Error != "validate" {
				t.Fatalf("PATCH with %q = %d %q, want 400 validate", tc.typed, code, refused.Error)
			}
			if strings.Contains(strings.ToLower(refused.Message), strings.ToLower(secret)) {
				t.Errorf("the refusal carries the secret: %s", refused.Message)
			}
			if !strings.Contains(refused.Message, "customEndpoints[1] (https://bridge.example:7788)") {
				t.Errorf("the refusal does not name the entry by position, scheme and host: %s", refused.Message)
			}
			if got := srv.deps.CfgHolder.Load().CustomEndpoints; len(got) != 0 {
				t.Errorf("stored endpoints = %q after a refused PATCH, want none", got)
			}
			fileAfter, err := os.ReadFile(cfgPath)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(fileBefore, fileAfter) {
				t.Errorf("a refused PATCH rewrote the config file:\n%s", fileAfter)
			}

			// The positive control: the same list, the secret left out.
			var saved settingsPatchResponse
			if code := doJSON(t, srv.Handler(), "PATCH", "/api/settings", body(tc.clean), &saved); code != 200 {
				t.Fatalf("PATCH with %q = %d, want 200", tc.clean, code)
			}
			if got := saved.Fields["customEndpoints"].Status; got != applyLive {
				t.Errorf("status = %q, want %q", got, applyLive)
			}
			want := "https://ok.example:7788\n" + tc.clean
			if got := strings.Join(srv.deps.CfgHolder.Load().CustomEndpoints, "\n"); got != want {
				t.Errorf("stored endpoints = %q, want %q", got, want)
			}
		})
	}
}

// keptEndpoint is the one address in the list of endpointsBridge's bridge.
const keptEndpoint = "https://kept.example:7788"

// endpointsBridge is a bridge whose list holds keptEndpoint and whose control
// plane owns the settings it is given, and the path of its settings file.
func endpointsBridge(t *testing.T, managed ...string) (*Server, string) {
	t.Helper()
	srv, _, cfgPath := newTestServer(t)
	if err := srv.deps.CfgHolder.Update(srv.deps.CfgPath, func(c *config.Config) error {
		c.CustomEndpoints = []string{keptEndpoint}
		c.Deployment.ManagedSettings = managed
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return srv, cfgPath
}

// TestAManagedEndpointListIsRefusedInBothItsForms: the list and its textarea
// form are one setting, so where deployment.managedSettings names the list a
// PATCH of either is refused, alone or with another setting beside it, and
// nothing of it is saved. The page is told both names, and the other setting
// alone is saved.
func TestAManagedEndpointListIsRefusedInBothItsForms(t *testing.T) {
	const other = "https://other.example:7788"
	srv, cfgPath := endpointsBridge(t, "customEndpoints")
	before, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{"the list", map[string]any{"customEndpoints": []string{other}}},
		{"the textarea form", map[string]any{"customEndpointsText": other}},
		{"the textarea form, emptied", map[string]any{"customEndpointsText": ""}},
		{"both", map[string]any{"customEndpoints": []string{other}, "customEndpointsText": other}},
		{"the list beside another setting", map[string]any{"customEndpoints": []string{other}, "libraryName": "Renamed"}},
		{"the textarea form beside another setting", map[string]any{"customEndpointsText": other, "libraryName": "Renamed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var refused struct{ Error, Message string }
			if code := doJSON(t, srv.Handler(), "PATCH", "/api/settings", tc.body, &refused); code != 403 || refused.Error != "managed-setting" {
				t.Errorf("PATCH = %d %q, want 403 managed-setting", code, refused.Error)
			}
			now := srv.deps.CfgHolder.Load()
			if !slices.Equal(now.CustomEndpoints, []string{keptEndpoint}) || now.LibraryName == "Renamed" {
				t.Errorf("the refused request left the endpoints %q and the name %q", now.CustomEndpoints, now.LibraryName)
			}
			if after, err := os.ReadFile(cfgPath); err != nil || !bytes.Equal(before, after) {
				t.Errorf("the refused request changed the settings file (%v):\n%s", err, after)
			}
		})
	}

	var told struct{ ManagedSettings []string }
	if code := doJSON(t, srv.Handler(), "GET", "/api/settings", nil, &told); code != 200 {
		t.Fatalf("GET /api/settings = %d", code)
	}
	if want := []string{"customEndpoints", "customEndpointsText"}; !slices.Equal(told.ManagedSettings, want) {
		t.Errorf("the page is told that %q are managed, want %q", told.ManagedSettings, want)
	}
	if code := doJSON(t, srv.Handler(), "PATCH", "/api/settings", map[string]any{"libraryName": "Renamed"}, nil); code != 200 {
		t.Errorf("PATCH of the other setting alone = %d, want 200", code)
	}
	if got := srv.deps.CfgHolder.Load().LibraryName; got != "Renamed" {
		t.Errorf("the other setting alone is not saved: the name is %q", got)
	}
}

// TestTheSettingsFormSavesTheRestWhereTheEndpointsAreManaged runs the shipped
// form. Where the list is the control plane's its box is hidden and a save
// carries neither of its names, so the library's new name is saved and the list
// stands. A bridge that manages nothing shows the box, and every save carries
// its text.
func TestTheSettingsFormSavesTheRestWhereTheEndpointsAreManaged(t *testing.T) {
	for _, tc := range []struct {
		name    string
		managed []string
		hidden  bool
		sent    any
	}{
		{"managed", []string{"customEndpoints"}, true, nil},
		{"not managed", nil, false, keptEndpoint},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := endpointsBridge(t, tc.managed...)
			saves, _ := settingsFormSaves(t, srv, "libraryName=Renamed, save")
			if len(saves) != 1 || saves[0].How != "saved" {
				t.Fatalf("the form's saves are %+v, want one that is saved", saves)
			}
			if want := (settingsFormBox{Value: keptEndpoint, Placeholder: "https://bridge.example.com:7788", Hidden: tc.hidden}); saves[0].Boxes["customEndpoints"] != want {
				t.Errorf("the box of the endpoints is %+v, want %+v", saves[0].Boxes["customEndpoints"], want)
			}
			if got := saves[0].Sent["customEndpointsText"]; got != tc.sent {
				t.Errorf("the save carries the text %v, want %v", got, tc.sent)
			}
			if got, sent := saves[0].Sent["customEndpoints"]; sent {
				t.Errorf("the save carries the list %v", got)
			}
			now := srv.deps.CfgHolder.Load()
			if now.LibraryName != "Renamed" || !slices.Equal(now.CustomEndpoints, []string{keptEndpoint}) {
				t.Errorf("after the save the name is %q and the endpoints are %q", now.LibraryName, now.CustomEndpoints)
			}
		})
	}
}
