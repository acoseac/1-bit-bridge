package config

import (
	"math"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// DirectMediaConfig is direct media delivery's settings (backlog B1004): the
// control plane hands them to a tenant's bridge through the environment
// (BRIDGE_DIRECT_MEDIA_*), never through bridge.yaml, whose KnownFields
// decode refuses a key an older binary does not know, so a key in the file
// would stop a bridge rolled back below this version from starting. Off by
// default: Enabled unset, empty or false leaves the bridge as it was.
//
// A configuration that cannot run fails closed, never off (the plan's §4.9):
// a variable of one of these leaves that does not parse, white space alone
// included, applies its leaf's restrictive side and records the leaf's yaml
// path (DirectMediaCannotRun), never its value.
type DirectMediaConfig struct {
	// Enabled reads the tenant's state directory (internal/directmedia),
	// which the byte routes' guard and counters read once PR 3b lands. A
	// variable that does not parse reads as on.
	Enabled bool `yaml:"enabled,omitempty"`
	// ResolverEnabled is the resolver's switch (POST /v1/media-url and
	// directMediaV1, PR 3c's); with Enabled off it stays off. A variable
	// that does not parse leaves the resolver invalid (DirectMediaResolver),
	// which PR 3c neither serves nor advertises, nor asks the signer for.
	ResolverEnabled bool `yaml:"resolverEnabled,omitempty"`
	// LibraryRoot is the library root that is the media host's mount, one of
	// libraryRoots as resolvePaths writes them.
	LibraryRoot string `yaml:"libraryRoot,omitempty"`
	// StateDir is the directory the control plane writes the migration
	// marker, the policy and the library hold into (internal/directmedia).
	StateDir string `yaml:"stateDir,omitempty"`
	// MetricsSocket is the Unix socket the counters are served on, for root.
	MetricsSocket string `yaml:"metricsSocket,omitempty"`
	// SignerSocket is the tenant's signer's Unix socket.
	SignerSocket string `yaml:"signerSocket,omitempty"`
	// SignerUID is the UID the signer runs as, which the bridge's peer check
	// takes an answer from and the state's trust takes as an owner beside
	// root. A pointer, so unset (root alone owns the state) is told apart
	// from 0, root's UID.
	SignerUID *int `yaml:"signerUID,omitempty"`
	// CapabilityHost is the media host a capability URL must name.
	CapabilityHost string `yaml:"capabilityHost,omitempty"`
}

// MirrorConfig is a tenant that keeps a home bridge's copy (backlog B1, the
// copy route: internal/mirror, the /v1/mirror routes). Set through the
// environment alone, as the direct-media leaves are, and failing closed.
type MirrorConfig struct {
	// Enabled starts the library hold's reader and serves the copy's routes,
	// which need the shared direct-media leaves (the state directory, the
	// signer's socket and UID, the media host) and UploadHost. Off by
	// default; a variable that does not parse reads as on and cannot run.
	Enabled bool `yaml:"enabled,omitempty"`
	// UploadHost is the host an upload capability's URL must name: the
	// upload Worker's, never the media host's. Required while Enabled is on.
	UploadHost string `yaml:"uploadHost,omitempty"`
}

// mirrorLeaves is every setting the copy's routes need: a cannot-run of
// any other leaf (the hosted half's libraryRoot or metricsSocket, or
// directMedia.enabled's own switch) leaves them running.
var mirrorLeaves = []string{
	"directMedia.capabilityHost", "directMedia.signerSocket", "directMedia.signerUID",
	"directMedia.stateDir", "mirror.enabled", "mirror.uploadHost",
}

// MirrorCannotRun is the yaml path of each setting the copy's routes need
// that cannot run, sorted: the shared leaves DirectMediaCannotRun judges, a
// mirror variable that does not parse, and mirror.uploadHost where it names
// no host; nil while the mirror is off or every one of them can run. Never a
// value. The mirror's own leaves are judged here alone, so one that cannot
// run never leaves a hosted policy unvouched.
func (c *Config) MirrorCannotRun() []string {
	if !c.Mirror.Enabled {
		return nil
	}
	var out []string
	for _, p := range append(c.DirectMediaCannotRun(), c.envUnparsed...) {
		if slices.Contains(mirrorLeaves, p) && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	if !hostCanRun(c.Mirror.UploadHost) && !slices.Contains(out, "mirror.uploadHost") {
		out = append(out, "mirror.uploadHost")
	}
	slices.Sort(out)
	return out
}

// unparseableDirectMediaEnv is said, naming the variable and never its
// value, for a direct-media variable that does not parse.
const unparseableDirectMediaEnv = "a direct-media env var that does not parse leaves its setting unable to run"

// maxSocketPath is sun_path's room for a path on Linux, its terminating NUL
// aside: a longer socket path cannot be bound or dialled.
const maxSocketPath = 107

// maxStateDirPath bounds the state directory's path, PATH_MAX less its NUL.
const maxStateDirPath = 4095

// maxSignerUID is the largest UID a process can hold: (uid_t)-1 is no user.
const maxSignerUID = math.MaxUint32 - 1

// failsClosed reports whether a variable for the leaf at path applies its
// restrictive side where it does not parse (the direct-media leaves and the
// mirror's), rather than being ignored as every other variable is.
func failsClosed(path string) bool {
	return strings.HasPrefix(path, "directMedia.") || strings.HasPrefix(path, "mirror.")
}

// applyFailClosed sets the direct-media leaf b names from raw, the value of
// the variable name: as written where it parses, and otherwise to its
// restrictive side (an on switch, the resolver off and invalid, a string or
// a UID unset), its yaml path recorded in envUnparsed. White space alone does
// not parse. It always reports the leaf set, so envSet holds it and a
// console save writes the file's own value for it, never the restrictive
// one (filedEnvValues).
func (c *Config) applyFailClosed(b envBinding, fv reflect.Value, name, raw string, warn bool) bool {
	parsed := strings.TrimSpace(raw) != ""
	switch b.kind {
	case reflect.String:
		if !parsed {
			raw = ""
		}
		fv.SetString(raw)
	case reflect.Bool:
		v, err := strconv.ParseBool(raw)
		if err != nil {
			parsed = false
			v = b.YAMLPath != "directMedia.resolverEnabled"
		}
		fv.SetBool(v)
	case reflect.Pointer:
		et := fv.Type().Elem()
		if et.Kind() != reflect.Int && et.Kind() != reflect.Int64 {
			return false
		}
		n, err := strconv.ParseInt(raw, 10, et.Bits())
		if err != nil {
			parsed = false
			fv.Set(reflect.Zero(fv.Type()))
			break
		}
		ptr := reflect.New(et)
		ptr.Elem().SetInt(n)
		fv.Set(ptr)
	default:
		return false
	}
	if !parsed {
		if !slices.Contains(c.envUnparsed, b.YAMLPath) {
			c.envUnparsed = append(c.envUnparsed, b.YAMLPath)
		}
		if warn {
			validateLogger.Warn(unparseableDirectMediaEnv, "var", name)
		}
	}
	return true
}

// DirectMediaEnvUnparsed is the yaml path of each direct-media leaf a
// BRIDGE_* variable set at the load that made this config to a value that
// does not parse, sorted; never a value.
func (c *Config) DirectMediaEnvUnparsed() []string {
	return slices.Clone(c.envUnparsed)
}

// DirectMediaResolver is the resolver's switch as serve reads it: "on" while
// directMedia.enabled and resolverEnabled are on, "invalid" where the
// resolver's variable does not parse (with enabled on), and "off" otherwise.
func (c *Config) DirectMediaResolver() string {
	switch {
	case !c.DirectMedia.Enabled:
		return "off"
	case slices.Contains(c.envUnparsed, "directMedia.resolverEnabled"):
		return "invalid"
	case c.DirectMedia.ResolverEnabled:
		return "on"
	}
	return "off"
}

// DirectMediaOwners is the UIDs the state directory's trust takes as its
// owners: root's, and directMedia.signerUID's where it is set and can run,
// else root's alone (the plan's §4.4).
func (c *Config) DirectMediaOwners() []int {
	owners := []int{0}
	if uid, ok := c.directMediaSignerUID(); ok && uid != 0 {
		owners = append(owners, uid)
	}
	return owners
}

// directMediaSignerUID is signerUID where it is set, parsed and a UID a
// process can hold.
func (c *Config) directMediaSignerUID() (int, bool) {
	p := c.DirectMedia.SignerUID
	if p == nil || slices.Contains(c.envUnparsed, "directMedia.signerUID") {
		return 0, false
	}
	if *p < 0 || int64(*p) > maxSignerUID {
		return 0, false
	}
	return *p, true
}

// DirectMediaCannotRun is the yaml path of each direct-media leaf that
// cannot run, sorted, never a value; nil while directMedia.enabled and
// mirror.enabled are both off, or where every leaf can run. It is the
// shape check of the plan's §4.9 and of the mirror-only start, and touches
// nothing on disk: a variable that does not parse, but a mirror leaf's
// (MirrorCannotRun's); stateDir empty, relative,
// too long or holding a NUL while either switch is on; libraryRoot empty or
// equal to no library root, and metricsSocket empty, relative or past
// sun_path, while directMedia.enabled is on (a copy-only tenant may leave
// them empty); signerSocket empty, relative or past sun_path, signerUID
// unset, and capabilityHost empty, while the resolver is on or the mirror
// is; and signerUID or capabilityHost set to what no process or host can
// be, whatever else is on. A directory that is not there is the state's to
// say (internal/directmedia), never the config's.
func (c *Config) DirectMediaCannotRun() []string {
	dm := c.DirectMedia
	hosted, mirror := dm.Enabled, c.Mirror.Enabled
	if !hosted && !mirror {
		return nil
	}
	out := slices.DeleteFunc(slices.Clone(c.envUnparsed), func(p string) bool { return strings.HasPrefix(p, "mirror.") })
	add := func(path string) {
		if !slices.Contains(out, path) {
			out = append(out, path)
		}
	}
	if !pathCanRun(dm.StateDir, maxStateDirPath) {
		add("directMedia.stateDir")
	}
	if hosted {
		if dm.LibraryRoot == "" || !slices.Contains(c.LibraryRoots, dm.LibraryRoot) {
			add("directMedia.libraryRoot")
		}
		if !pathCanRun(dm.MetricsSocket, maxSocketPath) {
			add("directMedia.metricsSocket")
		}
	}
	signer := mirror || c.DirectMediaResolver() == "on"
	if signer && !pathCanRun(dm.SignerSocket, maxSocketPath) {
		add("directMedia.signerSocket")
	}
	if _, ok := c.directMediaSignerUID(); !ok && (dm.SignerUID != nil || signer) {
		add("directMedia.signerUID")
	}
	if (dm.CapabilityHost != "" || signer) && !hostCanRun(dm.CapabilityHost) {
		add("directMedia.capabilityHost")
	}
	slices.Sort(out)
	if len(out) == 0 {
		return nil
	}
	return out
}

// pathCanRun reports whether p is an absolute path of at most limit bytes
// holding no NUL.
func pathCanRun(p string, limit int) bool {
	return p != "" && len(p) <= limit && filepath.IsAbs(p) && !strings.ContainsRune(p, 0)
}

// hostCanRun reports whether h is a host name a capability URL can carry, as
// the bridge compares it (ASCII, without regard to case): 1 to 253 bytes of
// dot-separated labels, each 1 to 63 letters, digits and hyphens, neither
// beginning nor ending with a hyphen. A port, a scheme, a path and an IP
// literal cannot run.
func hostCanRun(h string) bool {
	if h == "" || len(h) > 253 {
		return false
	}
	labels := strings.Split(h, ".")
	for _, l := range labels {
		if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return false
		}
		for i := 0; i < len(l); i++ {
			ch := l[i]
			if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '-') {
				return false
			}
		}
	}
	// A name of digits alone in its last label is an IPv4 literal's shape.
	last := labels[len(labels)-1]
	return strings.Trim(last, "0123456789") != ""
}
