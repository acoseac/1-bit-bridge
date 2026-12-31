package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/api"
	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/config"
)

// tokenServe is a running serve and what its wiring gave out of its two token
// stores.
type tokenServe struct {
	pairingServe
	install         uploadInstall     // its files, for the CLI beside it
	uploads         *auth.UploadStore // serve's own, open for as long as it runs
	gate, checklist func() []auth.Token
	live            func() ([]string, error)
}

// bootTokenServe boots serve over dir, which may hold what a test left there.
func bootTokenServe(t *testing.T, dir string) tokenServe {
	t.Helper()
	wired := make(chan tokenServe, 1)
	boot := bootPairingServeIn(t, dir, "", func(o *serveOpts) {
		o.tokensWired = func(uploads *auth.UploadStore, gate, checklist func() []auth.Token, live func() ([]string, error)) {
			wired <- tokenServe{uploads: uploads, gate: gate, checklist: checklist, live: live}
		}
	})
	select {
	case s := <-wired:
		data := filepath.Join(dir, "data")
		s.pairingServe = boot
		s.install = uploadInstall{cfg: boot.cfgPath, data: data,
			tokens: filepath.Join(data, tokensFileName), uploads: filepath.Join(data, uploadTokensFileName)}
		return s
	default:
		t.Fatal("serve's console answers, and serve never said where its token stores went")
		return tokenServe{}
	}
}

// console is what the running console answers a GET of path.
func (s tokenServe) console(t *testing.T, path string) string {
	t.Helper()
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Get("http://" + s.admin + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s answered %d (%v): %s", path, resp.StatusCode, err, body)
	}
	return string(body)
}

// listed is each id the running console lists, in its order.
func (s tokenServe) listed(t *testing.T) []string {
	t.Helper()
	var rows []struct{ ID string }
	if err := json.Unmarshal([]byte(s.console(t, "/api/tokens")), &rows); err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	return ids
}

func deviceIDs(tokens []auth.Token) []string {
	ids := make([]string, 0, len(tokens))
	for _, t := range tokens {
		ids = append(ids, t.ID)
	}
	return ids
}

// TestServeStartsOverUploadTokensItCannotRead: a file of them cut short stops
// neither the start nor a device, the Devices page says so, and a repair shows
// in the server that runs.
func TestServeStartsOverUploadTokensItCannotRead(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "data", uploadTokensFileName)
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	_, tok, err := auth.NewUploadStore(file).Make("library-a", "Attic server")
	if err != nil {
		t.Fatal(err)
	}
	whole, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	writeTokenFile(t, file, string(whole[:len(whole)/2]))

	const says = "The tokens that can only add music cannot be read"
	s := bootTokenServe(t, dir)
	mint, phone, _ := s.mintLink(t)
	if got := listStatus(t, pairingPhone(), s.base, phone); got != http.StatusOK {
		t.Errorf("a device's request answers %d beside the damaged file, want 200", got)
	}
	page := s.console(t, "/devices")
	if !strings.Contains(page, says) || !strings.Contains(page, `data-id="`+mint.ID+`"`) {
		t.Errorf("the Devices page does not say that it leaves these tokens out, or lost the device: %s", page)
	}
	if got := s.listed(t); !slices.Equal(got, []string{mint.ID}) {
		t.Errorf("the console lists %v, want the device alone", got)
	}

	writeTokenFile(t, file, string(whole))
	if page = s.console(t, "/devices"); strings.Contains(page, says) || !strings.Contains(page, `data-id="`+tok.ID+`"`) {
		t.Errorf("the file is whole again, and the page of the server that runs does not show it: %s", page)
	}
	if got := s.listed(t); !slices.Equal(got, []string{mint.ID, tok.ID}) {
		t.Errorf("the console lists %v once the file is whole again", got)
	}
}

// TestARunningServeForgetsATokenTheCommandLineRevoked: a revoke shows in serve's
// own store, open since its start, in the console's list, and on the routes that
// take such a token. This bridge receives nothing, which they say to a token they
// know and to no other.
func TestARunningServeForgetsATokenTheCommandLineRevoked(t *testing.T) {
	for _, tc := range []struct {
		name    string
		devices string // what is written over tokens.json once serve runs
	}{
		{"beside whole devices' tokens", ""},
		{"beside a damaged file of the devices' tokens", "{"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			s := bootTokenServe(t, dir)
			mint, phone, _ := s.mintLink(t)
			if tc.devices != "" {
				writeTokenFile(t, s.install.tokens, tc.devices)
			}
			id, raw := s.install.pairUpload(t, "library-a", "Attic server")

			if tok, err := s.uploads.Check(raw); err != nil || tok.ID != id {
				t.Fatalf("serve's store answers (%q, %v) for the token just made, want it", tok.ID, err)
			}
			if got := s.listed(t); !slices.Equal(got, []string{mint.ID, id}) {
				t.Fatalf("the console lists %v, want the device and the token", got)
			}
			client := pairingPhone()
			if got := listStatus(t, client, s.base, raw); got != http.StatusUnauthorized {
				t.Errorf("the token lists the library: %d, want 401", got)
			}
			capacity := func() int {
				var got uploadAnswer
				return receivingServe{servedBridge: servedBridge{stderr: s.stderr}, do: client.Do}.
					ask(t, http.MethodGet, s.base+"/v1/uploads/capacity", raw, "", &got)
			}
			if got := capacity(); got != http.StatusNotFound {
				t.Errorf("a route for uploads answers the token %d, want 404", got)
			}

			if stdout, stderr, code := s.install.bridge(t, "token revoke", id); code != 0 {
				t.Fatalf("bridge token revoke exited %d: %s%s", code, stdout, stderr)
			}
			if got := capacity(); got != http.StatusUnauthorized {
				t.Errorf("a route for uploads answers the revoked token %d, want 401", got)
			}
			if tok, err := s.uploads.Check(raw); !errors.Is(err, auth.ErrNotFound) {
				t.Errorf("serve's store answers (%q, %v) once the token is revoked, want %v", tok.ID, err, auth.ErrNotFound)
			}
			if got := s.listed(t); !slices.Equal(got, []string{mint.ID}) {
				t.Errorf("the console lists %v once the token is revoked", got)
			}
			if tc.devices != "" {
				if left, err := os.ReadFile(s.install.tokens); err != nil || string(left) != tc.devices {
					t.Errorf("the devices' file holds %q (%v), want it as it was left", left, err)
				}
			}
			requireNoRawTokenIn(t, dir, []string{raw, phone}, s.stderr.String())
		})
	}
}

// TestWhatReadsTheDevicesHearsOfNoOtherToken asks each of them for its ids, as
// serve, `bridge update` and `bridge doctor` wire it: the update's gate passes
// over a token that named no app version, so its verdict would not tell. With
// nothing but the other kind there, the retention sweep must find no id at all:
// one id is what lets it delete the registrations of every device not named.
func TestWhatReadsTheDevicesHearsOfNoOtherToken(t *testing.T) {
	for _, tc := range []struct {
		name   string
		device bool
	}{
		{"beside a device", true},
		{"with nothing else there", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := bootTokenServe(t, t.TempDir())
			devices := []string{}
			if tc.device {
				mint, _, _ := s.mintLink(t)
				devices = append(devices, mint.ID)
			}
			id, _ := s.install.pairUpload(t, "library-a", "Attic server")
			if got := s.listed(t); !slices.Equal(got, append(slices.Clone(devices), id)) {
				t.Fatalf("the console lists %v, so this fixture has no such token", got)
			}

			live, err := s.live()
			if err != nil {
				t.Fatal(err)
			}
			lo := api.NewLocalOutputs(api.LocalOutputsConfig{})
			t.Cleanup(lo.Close)
			doctor := doctorChecklistSource(&config.Config{DataDir: s.install.data}, lo, &loopbackAnswer{})
			update := updateTokenSnapshot(s.install.data, io.Discard)
			if update == nil {
				t.Fatal("bridge update has no devices to ask about")
			}
			for _, r := range []struct {
				name string
				ids  []string
			}{
				{"serve's update gate", deviceIDs(s.gate())},
				{"serve's player checklist", deviceIDs(s.checklist())},
				{"the retention sweep", live},
				{"bridge update's gate", deviceIDs(update())},
				{"bridge doctor's player checklist", deviceIDs(doctor.Tokens())},
			} {
				if !slices.Equal(r.ids, devices) {
					t.Errorf("%s reads the ids %v, want the devices' %v", r.name, r.ids, devices)
				}
			}

			// The sweep itself, over the ids serve hands it.
			store := retentionFixture(t)
			seedRegistrations(t, store, append(slices.Clone(devices), "a-device-of-an-unread-list")...)
			sweep := &retentionSweeper{store: store, liveToken: s.live,
				cfg: func() *config.Config { return &config.Config{} }, now: time.Now}
			sweep.sweep(t.Context())
			if got := regCount(t, store); got != 1 {
				t.Errorf("the sweep left %d registrations, want 1: the paired device's, or, with no device to go by, all of them", got)
			}
		})
	}
}
