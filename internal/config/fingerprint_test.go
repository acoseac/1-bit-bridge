package config

import (
	"cmp"
	"os"
	"strings"
	"testing"
	"time"
)

func TestFingerprintEffectiveDefaults(t *testing.T) {
	var zero FingerprintConfig

	if got := zero.EffectiveWorkers(); got != 1 {
		t.Errorf("EffectiveWorkers() = %d, want 1", got)
	}
	if got := zero.EffectiveMaxPerRun(); got != DefaultFingerprintMaxPerRun {
		t.Errorf("EffectiveMaxPerRun() = %d, want %d", got, DefaultFingerprintMaxPerRun)
	}
	if got := zero.EffectiveLength(); got != DefaultFingerprintLengthSeconds*time.Second {
		t.Errorf("EffectiveLength() = %v", got)
	}
	if got := zero.EffectiveSweepInterval(); got != DefaultFingerprintSweepHours*time.Hour {
		t.Errorf("EffectiveSweepInterval() = %v", got)
	}

	set := FingerprintConfig{Workers: 4, MaxPerRun: 50, LengthSeconds: 60, SweepIntervalHours: 12}
	if got := set.EffectiveWorkers(); got != 4 {
		t.Errorf("explicit Workers ignored: %d", got)
	}
	if got := set.EffectiveMaxPerRun(); got != 50 {
		t.Errorf("explicit MaxPerRun ignored: %d", got)
	}
	if got := set.EffectiveLength(); got != 60*time.Second {
		t.Errorf("explicit LengthSeconds ignored: %v", got)
	}
	if got := set.EffectiveSweepInterval(); got != 12*time.Hour {
		t.Errorf("explicit SweepIntervalHours ignored: %v", got)
	}
}

// TestFingerprintWorkersDefaultIsOne is separate from the table above because
// it is a deliberate divergence, not an arbitrary number: upscale and analysis
// both scale their pools with NumCPU, and this one does not.
//
// On a network-backed library each worker pulls whole files through the mount,
// so parallelism multiplies cache pressure by N — on a bounded rclone VFS
// cache that means evicting whatever the operator is actually listening to.
// Operators on local disk raise it themselves.
func TestFingerprintWorkersDefaultIsOne(t *testing.T) {
	if got := (FingerprintConfig{}).EffectiveWorkers(); got != 1 {
		t.Fatalf("default workers = %d, want 1 — see the Workers docblock before changing this", got)
	}
}

// TestResolvedAPIKeyPrefersEnvironment pins the precedence, which matches
// TailscaleConfig.AuthKey: the env var wins so an operator using it never
// finds their key copied into bridge.yaml by a Save().
func TestResolvedAPIKeyPrefersEnvironment(t *testing.T) {
	cfg := FingerprintConfig{APIKey: "from-yaml"}

	if got := cfg.ResolvedAPIKey(); got != "from-yaml" {
		t.Errorf("with no env set, got %q, want the YAML value", got)
	}

	t.Setenv("ACOUSTID_API_KEY", "from-env")
	if got := cfg.ResolvedAPIKey(); got != "from-env" {
		t.Errorf("env must win, got %q", got)
	}

	// Whitespace is trimmed on both paths. A trailing space is easy to
	// introduce (Windows `set VAR=value && ...` captures one) and AcoustID
	// answers a padded key with a bare "invalid API key", which sends you
	// inspecting the key rather than the whitespace around it.
	t.Setenv("ACOUSTID_API_KEY", "  padded-env  ")
	if got := cfg.ResolvedAPIKey(); got != "padded-env" {
		t.Errorf("env key not trimmed: %q", got)
	}

	t.Setenv("ACOUSTID_API_KEY", "")
	padded := FingerprintConfig{APIKey: "  padded-yaml \n"}
	if got := padded.ResolvedAPIKey(); got != "padded-yaml" {
		t.Errorf("yaml key not trimmed: %q", got)
	}

	if got := (FingerprintConfig{}).ResolvedAPIKey(); got != "" {
		t.Errorf("unset must be empty, got %q", got)
	}
}

// clearAcoustIDVariables unsets every variable that sets an AcoustID key, for
// the rest of the test.
func clearAcoustIDVariables(t *testing.T) {
	t.Helper()
	for _, name := range []string{"ACOUSTID_API_KEY", "BRIDGE_FINGERPRINT_API_KEY", "ACOUSTID_USER_KEY", "BRIDGE_FINGERPRINT_USER_KEY"} {
		t.Setenv(name, "")
		os.Unsetenv(name)
	}
}

// TestTheUserKeyIsItsVariablesElseTheFiles: ACOUSTID_USER_KEY wins over the
// setting, and BRIDGE_FINGERPRINT_USER_KEY, which every setting has, over what
// bridge.yaml holds; each is trimmed, blanks alone are no key, and nothing of
// the application key's is the user key (backlog B1972).
func TestTheUserKeyIsItsVariablesElseTheFiles(t *testing.T) {
	const fromTheFile = "fingerprint:\n  userKey: \" from-the-file\\t\"\n"
	for _, c := range []struct {
		name, file string
		vars       map[string]string
		want       string
	}{
		{"nothing set", "", nil, ""},
		{"the file", fromTheFile, nil, "from-the-file"},
		{"the setting's variable over the file", fromTheFile,
			map[string]string{"BRIDGE_FINGERPRINT_USER_KEY": " of-the-setting "}, "of-the-setting"},
		{"AcoustID's variable over the file", fromTheFile,
			map[string]string{"ACOUSTID_USER_KEY": "\tof-acoustid \n"}, "of-acoustid"},
		{"AcoustID's variable over the setting's", fromTheFile,
			map[string]string{"ACOUSTID_USER_KEY": "of-acoustid", "BRIDGE_FINGERPRINT_USER_KEY": "of-the-setting"}, "of-acoustid"},
		{"AcoustID's variable of blanks alone", fromTheFile,
			map[string]string{"ACOUSTID_USER_KEY": " \t"}, "from-the-file"},
		{"the application key's file and variables", "fingerprint:\n  apiKey: an-application-key\n",
			map[string]string{"ACOUSTID_API_KEY": "another", "BRIDGE_FINGERPRINT_API_KEY": "a-third"}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			clearAcoustIDVariables(t)
			for name, value := range c.vars {
				t.Setenv(name, value)
			}
			if got := loadAt(t, envSaveConfig(t, c.file)).Fingerprint.ResolvedUserKey(); got != c.want {
				t.Errorf("the user key is %q, want %q", got, c.want)
			}
		})
	}
}

// TestASaveOfAnotherSettingLeavesTheFilesUserKey: the AcoustID user key
// bridge.yaml holds stays as the file writes it through a save of another
// setting, whichever variable sets the one this process uses (backlog B1972).
func TestASaveOfAnotherSettingLeavesTheFilesUserKey(t *testing.T) {
	for _, variable := range []string{"", "ACOUSTID_USER_KEY", "BRIDGE_FINGERPRINT_USER_KEY"} {
		t.Run(cmp.Or(variable, "no variable"), func(t *testing.T) {
			clearAcoustIDVariables(t)
			if variable != "" {
				t.Setenv(variable, "from-the-environment")
			}
			path := envSaveConfig(t, "fingerprint:\n  userKey: from-the-file\n")
			if err := bootHolder(t, path).Update(path, func(next *Config) error {
				next.LibraryName = "Renamed"
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if got, _ := fileLeaf(t, path, "fingerprint.userKey"); got != "from-the-file" {
				t.Errorf("after a save of another setting the file holds the user key %v, want its own", got)
			}
			if got := loadAt(t, path).LibraryName; got != "Renamed" {
				t.Errorf("the save left the library's name at %q", got)
			}
		})
	}
}

// TestValidateFingerprintShapeOnly pins the boundary between Validate (a pure
// shape predicate) and the startup feature gate.
//
// The load-bearing case is the last one: enabled WITHOUT a key must still
// validate. A host with BRIDGE_FINGERPRINT_ENABLED set and no key has to boot
// — the feature degrades to off with a stderr line, exactly as a missing sox
// does for upscaling. Refusing to start would turn a missing optional
// credential into an outage.
func TestValidateFingerprintShapeOnly(t *testing.T) {
	// A genuinely VALID baseline, matching the shape the other config tests
	// use. Building it from a bare &Config{} would fail Validate on
	// libraryRoots, which would make every "rejected" case below pass for the
	// wrong reason — the classic way a negative test proves nothing.
	base := func() *Config {
		return &Config{
			LibraryRoots:    []string{"/nonexistent"},
			ListenAddress:   ":7788",
			AdminAddress:    "127.0.0.1:7789",
			ScanIntervalSec: 3600,
		}
	}

	t.Run("negative values are rejected", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			mut  func(*Config)
		}{
			{"workers", func(c *Config) { c.Fingerprint.Workers = -1 }},
			{"maxPerRun", func(c *Config) { c.Fingerprint.MaxPerRun = -1 }},
			{"lengthSeconds", func(c *Config) { c.Fingerprint.LengthSeconds = -1 }},
			{"sweepIntervalHours", func(c *Config) { c.Fingerprint.SweepIntervalHours = -1 }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				c := base()
				// Sanity: the baseline itself must validate, or the
				// assertion below would pass regardless of the mutation.
				if err := c.Validate(); err != nil {
					t.Fatalf("baseline config is not valid: %v", err)
				}
				tc.mut(c)
				err := c.Validate()
				if err == nil {
					t.Fatalf("negative %s should be rejected", tc.name)
				}
				if !strings.Contains(err.Error(), "fingerprint."+tc.name) {
					t.Errorf("error should name the offending field, got %v", err)
				}
			})
		}
	})

	t.Run("enabled without an API key still validates", func(t *testing.T) {
		c := base()
		c.Fingerprint.Enabled = true
		c.Fingerprint.APIKey = ""
		if err := c.Validate(); err != nil {
			t.Fatalf("must not refuse to start over a missing optional credential: %v", err)
		}
	})

	t.Run("zero means default, not invalid", func(t *testing.T) {
		c := base()
		c.Fingerprint.Enabled = true
		if err := c.Validate(); err != nil {
			t.Fatalf("all-zero fingerprint config should validate: %v", err)
		}
	})
}
