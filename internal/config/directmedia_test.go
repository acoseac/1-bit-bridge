package config

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

// The direct-media leaves (backlog B1004 PR 3a): set through the
// environment, off by default, and failing closed where a variable does not
// parse.

// directMediaVars is every direct-media leaf and the variable that sets it.
var directMediaVars = map[string]string{
	"directMedia.enabled":         "BRIDGE_DIRECT_MEDIA_ENABLED",
	"directMedia.resolverEnabled": "BRIDGE_DIRECT_MEDIA_RESOLVER_ENABLED",
	"directMedia.libraryRoot":     "BRIDGE_DIRECT_MEDIA_LIBRARY_ROOT",
	"directMedia.stateDir":        "BRIDGE_DIRECT_MEDIA_STATE_DIR",
	"directMedia.metricsSocket":   "BRIDGE_DIRECT_MEDIA_METRICS_SOCKET",
	"directMedia.signerSocket":    "BRIDGE_DIRECT_MEDIA_SIGNER_SOCKET",
	"directMedia.signerUID":       "BRIDGE_DIRECT_MEDIA_SIGNER_UID",
	"directMedia.capabilityHost":  "BRIDGE_DIRECT_MEDIA_CAPABILITY_HOST",
	"mirror.enabled":              "BRIDGE_MIRROR_ENABLED",
	"mirror.uploadHost":           "BRIDGE_MIRROR_UPLOAD_HOST",
}

// clearDirectMediaEnv unsets every direct-media variable for the test, so a
// host that sets one decides nothing here.
func clearDirectMediaEnv(t *testing.T) {
	t.Helper()
	for _, name := range directMediaVars {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
}

// TestTheDirectMediaLeavesAreEnvSettable pins each leaf's variable, which
// the control plane sets: TestEveryConfigLeafIsEnvSettable holds every leaf
// to a binding, and this holds these to their names.
func TestTheDirectMediaLeavesAreEnvSettable(t *testing.T) {
	bound := map[string]string{}
	for _, b := range envBindings() {
		bound[b.YAMLPath] = b.EnvVar
	}
	for path, name := range directMediaVars {
		if got := bound[path]; got != name {
			t.Errorf("%s is set by %q, want %q", path, got, name)
		}
		if !failsClosed(path) {
			t.Errorf("%s does not fail closed", path)
		}
	}
	for path := range bound {
		if failsClosed(path) && directMediaVars[path] == "" {
			t.Errorf("%s fails closed and is not listed here", path)
		}
	}
}

// TestTheDirectMediaLeavesAreOffByDefault: a config that names none of them
// loads with direct media and the mirror off, nothing unable to run.
func TestTheDirectMediaLeavesAreOffByDefault(t *testing.T) {
	clearDirectMediaEnv(t)
	cfg := loadAt(t, envSaveConfig(t, ""))
	if !reflect.DeepEqual(cfg.DirectMedia, DirectMediaConfig{}) || cfg.Mirror != (MirrorConfig{}) {
		t.Errorf("direct media = %+v, mirror %+v, want both off", cfg.DirectMedia, cfg.Mirror)
	}
	if got := cfg.DirectMediaCannotRun(); got != nil {
		t.Errorf("cannot run = %v, want nil", got)
	}
	if got := cfg.DirectMediaResolver(); got != "off" {
		t.Errorf("resolver = %q, want off", got)
	}
	if got := cfg.DirectMediaOwners(); !slices.Equal(got, []int{0}) {
		t.Errorf("owners = %v, want root's alone", got)
	}
}

// TestADirectMediaVariableThatDoesNotParseFailsClosed: each leaf's variable
// that does not parse, white space alone among them, sets the leaf's
// restrictive side (a switch on, the resolver invalid, a string or a UID
// unset) and records its yaml path, which the shape check names; the warning
// names the variable and never its value; and the leaf is in envSet, so a
// console save writes the file's own value for it.
func TestADirectMediaVariableThatDoesNotParseFailsClosed(t *testing.T) {
	for _, c := range []struct {
		path, value string
		check       func(*Config) string
	}{
		{"directMedia.enabled", "yes-please", func(c *Config) string {
			if !c.DirectMedia.Enabled {
				return "enabled reads as off"
			}
			return ""
		}},
		{"directMedia.enabled", " \t ", func(c *Config) string {
			if !c.DirectMedia.Enabled {
				return "enabled reads as off"
			}
			return ""
		}},
		{"directMedia.resolverEnabled", "onn", func(c *Config) string {
			if c.DirectMedia.ResolverEnabled || c.DirectMediaResolver() != "invalid" {
				return "resolver " + c.DirectMediaResolver()
			}
			return ""
		}},
		{"directMedia.resolverEnabled", "  ", func(c *Config) string {
			if c.DirectMediaResolver() != "invalid" {
				return "resolver " + c.DirectMediaResolver()
			}
			return ""
		}},
		{"directMedia.signerUID", "990x", func(c *Config) string {
			if c.DirectMedia.SignerUID != nil || !slices.Equal(c.DirectMediaOwners(), []int{0}) {
				return "the UID or the owners are not root's alone"
			}
			return ""
		}},
		{"directMedia.signerUID", " ", func(c *Config) string {
			if c.DirectMedia.SignerUID != nil {
				return "the UID is set"
			}
			return ""
		}},
		{"directMedia.stateDir", "   ", func(c *Config) string {
			if c.DirectMedia.StateDir != "" {
				return "stateDir " + strconv.Quote(c.DirectMedia.StateDir)
			}
			return ""
		}},
		{"directMedia.capabilityHost", "\t", func(c *Config) string {
			if c.DirectMedia.CapabilityHost != "" {
				return "capabilityHost is set"
			}
			return ""
		}},
		{"mirror.enabled", "maybe", func(c *Config) string {
			if !c.Mirror.Enabled {
				return "the mirror reads as off"
			}
			return ""
		}},
		{"mirror.uploadHost", " \t", func(c *Config) string {
			if c.Mirror.UploadHost != "" {
				return "uploadHost is set"
			}
			return ""
		}},
	} {
		t.Run(c.path+"="+strconv.Quote(c.value), func(t *testing.T) {
			clearDirectMediaEnv(t)
			name := directMediaVars[c.path]
			t.Setenv(name, c.value)
			if c.path != "directMedia.enabled" && c.path != "mirror.enabled" {
				t.Setenv("BRIDGE_DIRECT_MEDIA_ENABLED", "true")
			}
			if c.path == "mirror.uploadHost" {
				t.Setenv("BRIDGE_MIRROR_ENABLED", "true")
			}
			rec := loggingtest.Record(t)
			cfg := loadAt(t, envSaveConfig(t, ""))
			if msg := c.check(cfg); msg != "" {
				t.Errorf("%s: %s", c.path, msg)
			}
			if !slices.Contains(cfg.DirectMediaEnvUnparsed(), c.path) {
				t.Errorf("unparsed = %v, want %s among them", cfg.DirectMediaEnvUnparsed(), c.path)
			}
			cannot := cfg.DirectMediaCannotRun()
			if strings.HasPrefix(c.path, "mirror.") {
				cannot = cfg.MirrorCannotRun()
			}
			if !slices.Contains(cannot, c.path) {
				t.Errorf("cannot run = %v, want %s among them", cannot, c.path)
			}
			if !slices.Contains(cfg.envSet, c.path) {
				t.Errorf("envSet = %v, want %s among them", cfg.envSet, c.path)
			}
			lines := rec.Lines(unparseableDirectMediaEnv)
			if len(lines) != 1 || !strings.Contains(lines[0], "var="+name) {
				t.Errorf("the warning, %d line(s), does not name %s once:\n%s", len(lines), name, strings.Join(lines, "\n"))
			}
			if strings.TrimSpace(c.value) != "" {
				if got := rec.Carrying(c.value); len(got) != 0 {
					t.Errorf("a line carries the value:\n%s", strings.Join(got, "\n"))
				}
			}
		})
	}
}

// TestADirectMediaVariableThatParsesIsTakenAsWritten: the switches, a UID,
// a relative path, which resolves against the config's directory as the
// file's own does, and an absolute one in the host's own form (absTestPath),
// which is cleaned.
func TestADirectMediaVariableThatParsesIsTakenAsWritten(t *testing.T) {
	clearDirectMediaEnv(t)
	sep := string(filepath.Separator)
	t.Setenv("BRIDGE_DIRECT_MEDIA_ENABLED", "true")
	t.Setenv("BRIDGE_DIRECT_MEDIA_RESOLVER_ENABLED", "1")
	t.Setenv("BRIDGE_DIRECT_MEDIA_SIGNER_UID", "990")
	t.Setenv("BRIDGE_DIRECT_MEDIA_STATE_DIR", "state/./x/../dm")
	t.Setenv("BRIDGE_DIRECT_MEDIA_SIGNER_SOCKET", absTestPath()+"run"+sep+sep+"signer"+sep+"tenant.sock")
	path := envSaveConfig(t, "")
	cfg := loadAt(t, path)
	dm := cfg.DirectMedia
	if !dm.Enabled || !dm.ResolverEnabled || dm.SignerUID == nil || *dm.SignerUID != 990 {
		t.Fatalf("direct media = %+v, want the variables' values", dm)
	}
	if want := filepath.Join(filepath.Dir(path), "state", "dm"); dm.StateDir != want {
		t.Errorf("stateDir = %q, want %q, resolved against the config's directory", dm.StateDir, want)
	}
	if want := absTestPath("run", "signer", "tenant.sock"); dm.SignerSocket != want {
		t.Errorf("signerSocket = %q, want %q, cleaned", dm.SignerSocket, want)
	}
	if got := cfg.DirectMediaOwners(); !slices.Equal(got, []int{0, 990}) {
		t.Errorf("owners = %v, want root's and the signer's", got)
	}
	if got := cfg.DirectMediaEnvUnparsed(); len(got) != 0 {
		t.Errorf("unparsed = %v, want none", got)
	}
}

// TestTheDirectMediaShapeCheck is DirectMediaCannotRun over each leaf's
// bounds, hosted and mirror-only: what is required where, and what can never
// run. Every path is in the host's own absolute form (absTestPath), and the
// socket's bound is met from the shortest, the root of the working
// directory's volume ("/" here, a drive's root on Windows), so each case
// runs as written on every host.
func TestTheDirectMediaShapeCheck(t *testing.T) {
	uid := func(n int) *int { return &n }
	lib := absTestPath("srv", "music")
	state, metrics, signer := absTestPath("run", "dm", "state"), absTestPath("run", "dm", "metrics.sock"), absTestPath("run", "signer", "t.sock")
	hosted := DirectMediaConfig{
		Enabled: true, ResolverEnabled: true, LibraryRoot: lib, StateDir: state,
		MetricsSocket: metrics, SignerSocket: signer, SignerUID: uid(990),
		CapabilityHost: "media.example",
	}
	shared := DirectMediaConfig{
		StateDir: state, SignerSocket: signer, SignerUID: uid(990), CapabilityHost: "media.example",
	}
	root := absTestPath()
	long := root + strings.Repeat("s", maxSocketPath+1-len(root))
	if len(long) != maxSocketPath+1 || !filepath.IsAbs(long) {
		t.Fatalf("the socket fixture %q is %d bytes, want an absolute path of %d", long, len(long), maxSocketPath+1)
	}
	for _, c := range []struct {
		name   string
		dm     DirectMediaConfig
		mirror bool
		want   []string
	}{
		{"hosted, every leaf", hosted, false, nil},
		{"mirror-only, the shared leaves", shared, true, nil},
		{"both off", DirectMediaConfig{StateDir: "relative"}, false, nil},
		{"hosted, the resolver off, no signer", DirectMediaConfig{
			Enabled: true, LibraryRoot: lib, StateDir: absTestPath("s"), MetricsSocket: absTestPath("m.sock")}, false, nil},
		{"mirror-only, nothing", DirectMediaConfig{}, true, []string{
			"directMedia.capabilityHost", "directMedia.signerSocket", "directMedia.signerUID", "directMedia.stateDir"}},
		{"hosted, libraryRoot no root", with(hosted, func(d *DirectMediaConfig) { d.LibraryRoot = absTestPath("srv") }), false,
			[]string{"directMedia.libraryRoot"}},
		{"hosted, libraryRoot empty", with(hosted, func(d *DirectMediaConfig) { d.LibraryRoot = "" }), false,
			[]string{"directMedia.libraryRoot"}},
		{"hosted, a socket past sun_path", with(hosted, func(d *DirectMediaConfig) { d.MetricsSocket, d.SignerSocket = long, long }), false,
			[]string{"directMedia.metricsSocket", "directMedia.signerSocket"}},
		{"hosted, a socket at sun_path", with(hosted, func(d *DirectMediaConfig) { d.SignerSocket = long[:maxSocketPath] }), false, nil},
		{"hosted, a relative stateDir", with(hosted, func(d *DirectMediaConfig) { d.StateDir = "state" }), false,
			[]string{"directMedia.stateDir"}},
		{"hosted, signerUID unset", with(hosted, func(d *DirectMediaConfig) { d.SignerUID = nil }), false,
			[]string{"directMedia.signerUID"}},
		{"hosted, signerUID -1", with(hosted, func(d *DirectMediaConfig) { d.SignerUID = uid(-1) }), false,
			[]string{"directMedia.signerUID"}},
		{"hosted, capabilityHost with a port", with(hosted, func(d *DirectMediaConfig) { d.CapabilityHost = "media.example:443" }), false,
			[]string{"directMedia.capabilityHost"}},
		{"hosted, capabilityHost an address", with(hosted, func(d *DirectMediaConfig) { d.CapabilityHost = "192.0.2.1" }), false,
			[]string{"directMedia.capabilityHost"}},
		{"mirror-only, metricsSocket and libraryRoot empty", with(shared, func(d *DirectMediaConfig) { d.MetricsSocket = "" }), true, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			mirror := MirrorConfig{Enabled: c.mirror}
			if c.mirror {
				mirror.UploadHost = "upload.example"
			}
			cfg := &Config{LibraryRoots: []string{lib}, DirectMedia: c.dm, Mirror: mirror}
			if got := cfg.DirectMediaCannotRun(); !slices.Equal(got, c.want) {
				t.Errorf("cannot run = %v, want %v", got, c.want)
			}
		})
	}
	// The upload host: required while the mirror is on, and judged by the
	// mirror's check alone, so one that cannot run leaves the hosted half's
	// policy current; the copy's own subset leaves the hosted half's leaves
	// out.
	for _, c := range []struct {
		name          string
		dm            DirectMediaConfig
		mirror        MirrorConfig
		want, mirrors []string
	}{
		{"mirror-only, no upload host", shared, MirrorConfig{Enabled: true}, nil, []string{"mirror.uploadHost"}},
		{"mirror-only, an upload host with a port", shared, MirrorConfig{Enabled: true, UploadHost: "upload.example:443"},
			nil, []string{"mirror.uploadHost"}},
		{"both off, an upload host that cannot run", DirectMediaConfig{}, MirrorConfig{UploadHost: "upload example"}, nil, nil},
		{"hosted, an upload host that cannot run", hosted, MirrorConfig{UploadHost: "192.0.2.1"}, nil, nil},
		{"hosted and the mirror, an upload host that cannot run", hosted, MirrorConfig{Enabled: true, UploadHost: "192.0.2.1"},
			nil, []string{"mirror.uploadHost"}},
		{"hosted and the mirror, the hosted half's leaves broken",
			with(hosted, func(d *DirectMediaConfig) { d.LibraryRoot, d.MetricsSocket = "", "" }),
			MirrorConfig{Enabled: true, UploadHost: "upload.example"},
			[]string{"directMedia.libraryRoot", "directMedia.metricsSocket"}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := &Config{LibraryRoots: []string{lib}, DirectMedia: c.dm, Mirror: c.mirror}
			if got := cfg.DirectMediaCannotRun(); !slices.Equal(got, c.want) {
				t.Errorf("cannot run = %v, want %v", got, c.want)
			}
			if got := cfg.MirrorCannotRun(); !slices.Equal(got, c.mirrors) {
				t.Errorf("the mirror's cannot run = %v, want %v", got, c.mirrors)
			}
		})
	}
	t.Run("hosted, the resolver off, signerUID past a UID", func(t *testing.T) {
		if strconv.IntSize < 64 {
			t.Skip("an int of 32 bits holds no number past a UID")
		}
		past := int64(maxSignerUID) + 1
		n := int(past)
		dm := with(hosted, func(d *DirectMediaConfig) { d.ResolverEnabled, d.SignerUID = false, &n })
		cfg := &Config{LibraryRoots: []string{lib}, DirectMedia: dm}
		if got := cfg.DirectMediaCannotRun(); !slices.Equal(got, []string{"directMedia.signerUID"}) {
			t.Errorf("cannot run = %v, want signerUID", got)
		}
	})
}

// with is d changed by f.
func with(d DirectMediaConfig, f func(*DirectMediaConfig)) DirectMediaConfig {
	f(&d)
	return d
}

// TestADirectMediaVariableThatDoesNotParseIsNeverSaved: an invalid
// directMedia.enabled or mirror.enabled, then a console save of another
// setting, then a reload: the file holds no directMedia or mirror key, so a
// start without the variable is off, as the file says.
func TestADirectMediaVariableThatDoesNotParseIsNeverSaved(t *testing.T) {
	for _, leaf := range []string{"directMedia.enabled", "mirror.enabled"} {
		t.Run(leaf, func(t *testing.T) {
			clearDirectMediaEnv(t)
			t.Setenv(directMediaVars[leaf], "not-a-bool")
			path := envSaveConfig(t, "")
			rc := bootHolder(t, path)
			if !rc.Load().DirectMedia.Enabled && !rc.Load().Mirror.Enabled {
				t.Fatalf("the invalid %s did not read as on", leaf)
			}
			if err := rc.Update(path, func(next *Config) error {
				next.Library.AllowDelete = !next.Library.AllowDelete
				return nil
			}); err != nil {
				t.Fatalf("save: %v", err)
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			for _, key := range []string{"directMedia", "mirror"} {
				if _, ok := fileLeaf(t, path, key); ok {
					t.Errorf("the save wrote a %s key:\n%s", key, raw)
				}
			}
			if !rc.Load().DirectMedia.Enabled && !rc.Load().Mirror.Enabled {
				t.Errorf("the holder no longer publishes %s on", leaf)
			}
			if got := loadAt(t, path); !slices.Contains(append(got.DirectMediaCannotRun(), got.MirrorCannotRun()...), leaf) {
				t.Errorf("a reload with the variable: cannot run = %v %v, want %s", got.DirectMediaCannotRun(), got.MirrorCannotRun(), leaf)
			}
			clearDirectMediaEnv(t)
			if got := loadAt(t, path); got.DirectMedia.Enabled || got.Mirror.Enabled {
				t.Errorf("a reload without the variable reads direct media %v, mirror %v, want both off", got.DirectMedia.Enabled, got.Mirror.Enabled)
			}
		})
	}
}

// TestAMirrorOnlyEnvironmentLoadCanRun: direct media off, the mirror on and
// only the shared leaves set, by the variables production sets, each path in
// the host's own absolute form: nothing is unable to run, and the resolver
// is off.
func TestAMirrorOnlyEnvironmentLoadCanRun(t *testing.T) {
	clearDirectMediaEnv(t)
	t.Setenv("BRIDGE_MIRROR_ENABLED", "true")
	t.Setenv("BRIDGE_DIRECT_MEDIA_STATE_DIR", absTestPath("run", "dm", "state"))
	t.Setenv("BRIDGE_DIRECT_MEDIA_SIGNER_SOCKET", absTestPath("run", "signer", "t.sock"))
	t.Setenv("BRIDGE_DIRECT_MEDIA_SIGNER_UID", "990")
	t.Setenv("BRIDGE_DIRECT_MEDIA_CAPABILITY_HOST", "media.example")
	t.Setenv("BRIDGE_MIRROR_UPLOAD_HOST", "upload.example")
	cfg := loadAt(t, envSaveConfig(t, ""))
	if cfg.Mirror.UploadHost != "upload.example" {
		t.Errorf("uploadHost = %q, want the variable's", cfg.Mirror.UploadHost)
	}
	if got := cfg.MirrorCannotRun(); got != nil {
		t.Errorf("the mirror's cannot run = %v, want nil", got)
	}
	if cfg.DirectMedia.Enabled || !cfg.Mirror.Enabled {
		t.Fatalf("direct media %v, mirror %v, want off and on", cfg.DirectMedia.Enabled, cfg.Mirror.Enabled)
	}
	if got := cfg.DirectMediaCannotRun(); got != nil {
		t.Errorf("cannot run = %v, want nil", got)
	}
	if got := cfg.DirectMediaResolver(); got != "off" {
		t.Errorf("resolver = %q, want off", got)
	}
}
