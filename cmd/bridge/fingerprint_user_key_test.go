package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The AcoustID user key in the commands (backlog B1972): `bridge fingerprint`
// sends it beside the application key, and `bridge doctor` warns while there
// is none, since from 1 January 2027 AcoustID refuses a lookup without one.

// The two keys the cases here hold, so that a key that turns up where it must
// not is known by its own words.
const (
	sentinelAppKey  = "sentinelAppKey4711"
	sentinelUserKey = "sentinelUserKey0815"
)

// noUserKeyLine is the whole of what a lookup run with no user key says.
const noUserKeyLine = "No AcoustID user key: from 1 January 2027 AcoustID refuses lookups without one. " +
	"Copy yours from https://acoustid.org/api-key and set ACOUSTID_USER_KEY or pass --user-key.\n"

// setAcoustIDVariables sets both keys' variables, "" for one the environment
// does not have.
func setAcoustIDVariables(t *testing.T, app, user string) {
	t.Helper()
	for name, v := range map[string]string{"ACOUSTID_API_KEY": app, "ACOUSTID_USER_KEY": user} {
		t.Setenv(name, v)
		if v == "" {
			os.Unsetenv(name)
		}
	}
}

// requireNeitherKey fails where text, which where names, holds either key.
func requireNeitherKey(t *testing.T, where, text string) {
	t.Helper()
	for _, key := range []string{sentinelAppKey, sentinelUserKey} {
		if strings.Contains(text, key) {
			t.Errorf("%s holds %s:\n%s", where, key, text)
		}
	}
}

// TestBridgeFingerprintSendsBothKeys: each key is its flag's, else its
// variable's, trimmed; a run with no user key says so in one line and looks
// up all the same, and what AcoustID answers reaches the report with neither
// key in it.
func TestBridgeFingerprintSendsBothKeys(t *testing.T) {
	installWarmFpcalcStandIn(t)
	for _, c := range []struct {
		name            string
		appVar, userVar string
		args            []string
		user            string // the user key sent, "" for no header
	}{
		{"the variables, padded", " " + sentinelAppKey + " ", sentinelUserKey + "\n", nil, sentinelUserKey},
		{"the flags over the variables", "another-app", "another-user",
			[]string{"--key", sentinelAppKey + " ", "--user-key", " " + sentinelUserKey}, sentinelUserKey},
		{"flags of blanks alone", sentinelAppKey, sentinelUserKey,
			[]string{"--key", " ", "--user-key", " "}, sentinelUserKey},
		{"no user key", sentinelAppKey, "", nil, ""},
		{"a user key's variable of blanks alone", sentinelAppKey, " \t", nil, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			fingerprintSwitchCase{name: c.name}.setUp(t)
			setAcoustIDVariables(t, c.appVar, c.userVar)
			var got http.Header
			f := newLookupRun(t, func(_ int64, w http.ResponseWriter, r *http.Request) {
				got = r.Header.Clone()
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprintf(w, `{"status":"error","error":{"code":6,"message":"no such keys: %s, %s"}}`,
					r.Header.Get("Acoustid-App-Key"), r.Header.Get("Acoustid-User-Key"))
			})
			args := append([]string{"fingerprint"}, c.args...)
			stdout, stderr, code := runCapture(t, append(args, filepath.Join(f.dir, "lookup-1.flac"))...)
			requireTheProbePassed(t, code, stderr)
			if n := f.asked.Load(); code != 0 || n != 1 {
				t.Fatalf("exit %d after %d lookups, want exit 0 after one; stderr:\n%s", code, n, stderr)
			}
			if h := got.Get("Acoustid-App-Key"); h != sentinelAppKey {
				t.Errorf("Acoustid-App-Key = %q, want %q", h, sentinelAppKey)
			}
			if h, there := got["Acoustid-User-Key"]; there != (c.user != "") || got.Get("Acoustid-User-Key") != c.user {
				t.Errorf("Acoustid-User-Key = %q (there %v), want %q", h, there, c.user)
			}
			want := 0
			if c.user == "" {
				want = 1
			}
			if n := strings.Count(stderr, noUserKeyLine); n != want || strings.Count(stderr, "user key") != want {
				t.Errorf("stderr says %d times that there is no user key, want %d:\n%s", n, want, stderr)
			}
			if !strings.Contains(stdout, "no such keys: ") {
				t.Errorf("the report does not say what AcoustID answered:\n%s", stdout)
			}
			requireNeitherKey(t, "the report", stdout)
			requireNeitherKey(t, "stderr", stderr)
		})
	}
}

// TestBridgeFingerprintTakesAKeyOfBlanksForNone: an application key of blanks
// alone, given by the flag or the variable, is no key, and the run ends
// before it probes anything; --no-lookup asks for neither key.
func TestBridgeFingerprintTakesAKeyOfBlanksForNone(t *testing.T) {
	for _, c := range []struct {
		name string
		args []string
	}{
		{"the variable", nil},
		{"the flag over it", []string{"--key", "  "}},
	} {
		t.Run(c.name, func(t *testing.T) {
			fingerprintSwitchCase{name: c.name}.setUp(t)
			setAcoustIDVariables(t, " \t", "")
			code, stderr := fingerprintCLI(t, append(c.args, "missing.flac")...)
			if code != 1 || !strings.Contains(stderr, "No AcoustID key. Pass --key or set ACOUSTID_API_KEY.") {
				t.Errorf("exit %d, want exit 1 for want of a key; stderr:\n%s", code, stderr)
			}
			if strings.Contains(stderr, fingerprintProbed) {
				t.Errorf("the run went on to its probe without a key:\n%s", stderr)
			}
		})
	}
	t.Run("--no-lookup", func(t *testing.T) {
		fingerprintSwitchCase{name: "no lookup"}.setUp(t)
		setAcoustIDVariables(t, "", "")
		code, stderr := fingerprintCLI(t, "--no-lookup", "missing.flac")
		if code != 1 || !strings.Contains(stderr, fingerprintProbed) {
			t.Errorf("exit %d, want the run to reach its probe; stderr:\n%s", code, stderr)
		}
		if strings.Contains(stderr, "No AcoustID") {
			t.Errorf("a run that looks nothing up asks for a key:\n%s", stderr)
		}
	})
}

// TestBridgeDoctorWarnsOfAMissingAcoustIDUserKey drives the command over a
// config, so what is tested includes where the doctor takes the key from: the
// file or ACOUSTID_USER_KEY. No answer holds either key.
func TestBridgeDoctorWarnsOfAMissingAcoustIDUserKey(t *testing.T) {
	installWarmFpcalcStandIn(t)
	const (
		on       = "fingerprint:\n  enabled: true\n"
		noFpcalc = "no fpcalc"
	)
	for _, c := range []struct {
		name            string
		file            string
		appVar, userVar string
		status          string
		says            []string
	}{
		{"fingerprinting off", "", "", "", "ok", []string{"not enabled (fpcalc not required)"}},
		{noFpcalc, on, sentinelAppKey, "", "fail", []string{"fpcalc not found"}},
		{"no application key", on, "", sentinelUserKey, "fail", []string{"no AcoustID API key"}},
		{"no user key", on, sentinelAppKey, "", "warn", []string{
			"no AcoustID user key", "1 January 2027", "https://acoustid.org/api-key", "ACOUSTID_USER_KEY", "fingerprint.userKey",
		}},
		{"a user key's variable of blanks alone", on, sentinelAppKey, " ", "warn", []string{"no AcoustID user key"}},
		{"both variables", on, sentinelAppKey, sentinelUserKey, "ok", []string{"API key configured"}},
		{"both in the file", on + "  apiKey: " + sentinelAppKey + "\n  userKey: " + sentinelUserKey + "\n", "", "", "ok", []string{"API key configured"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			setAcoustIDVariables(t, c.appVar, c.userVar)
			if c.name == noFpcalc {
				t.Setenv("PATH", t.TempDir())
			}
			dir := t.TempDir()
			lib := filepath.Join(dir, "Music")
			if err := os.MkdirAll(lib, 0o755); err != nil {
				t.Fatal(err)
			}
			cfg := writeServeConfig(t, filepath.Join(dir, "bridge.yaml"), lib, filepath.Join(dir, "data"), "127.0.0.1:0", "127.0.0.1:0")
			appendToFile(t, cfg, c.file)
			status, line := runDoctorJSON(t, cfg, "fingerprint-toolchain")
			if status != c.status {
				t.Errorf("the check's status is %q, want %q: %s", status, c.status, line)
			}
			for _, words := range c.says {
				if !strings.Contains(line, words) {
					t.Errorf("the check does not say %q: %s", words, line)
				}
			}
			stdout, stderr, _ := runCapture(t, "doctor", "--config", cfg)
			requireNeitherKey(t, "the check", line)
			requireNeitherKey(t, "the printed report", stdout+stderr)
		})
	}
}
