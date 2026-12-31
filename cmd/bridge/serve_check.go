package main

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/acoseac/1-bit-bridge/internal/config"
	bridgefs "github.com/acoseac/1-bit-bridge/internal/fs"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/updater"
	"github.com/acoseac/1-bit-bridge/internal/version"
)

// serveRefusal is a refusal serve makes from its config alone, past Load's
// own: what serve prints, as it always has, and the same without a path or a
// value, for the settings check and the early rollback's record.
type serveRefusal struct {
	printed string
	reason  string
}

// serveConfigRefusal is every refusal serve makes from its config alone, past
// Load's own (the decode, the defaults, the environment, the paths,
// Normalize and Validate), and before it writes anything: two library roots
// sharing a folder name, an upload.stagingDir or an upload.receiverProofFile it
// could not use, and a TLS path variable naming another path than serve's pair.
// runServe asks it right after the load, where the early rollback can still put
// the previous binary back, and the settings check (`bridge serve
// --validate-config`) asks the same, so a candidate's check refuses what its
// serve would. path is the name the config was loaded from
// (loadServeConfigFile's). nil when serve takes the config.
//
// It also asks the Tailscale mode, a second line: Validate refuses a mode it
// does not know at load already (Gemini on PR #249), so this check refuses
// nothing today. It is serve's own check of the mode, which ran after the
// stores had opened until backlog B613 moved it here, before the data dir's
// lock; nothing between here and there depends on the mode.
//
// No variable sets the TLS pair (config's envExemptPaths); before backlog
// B1183 BRIDGE_TLS_CERT_PATH and BRIDGE_TLS_KEY_PATH did, and a pair one of
// them chose would now give way, unsaid, to the data dir's or a new one. So
// one set and not empty must name serve's path (resolveCertPaths), resolved
// as Load resolves the file's (config.ResolvePath, against the directory of
// path made absolute and cleaned) and compared exactly, the cert's first:
// nothing is trimmed, opened or followed.
func serveConfigRefusal(cfg *config.Config, path string) *serveRefusal {
	if err := bridgefs.ValidateRoots(cfg.LibraryRoots); err != nil {
		// The refusal names the roots, which serve prints for the
		// operator; the reason does not.
		return &serveRefusal{printed: "config: " + err.Error(),
			reason: "libraryRoots: two library roots have one folder name, compared case-insensitively; a library of several roots needs a different folder name for each"}
	}
	if _, err := cfg.Tailscale.EffectiveMode(); err != nil {
		return &serveRefusal{printed: "config: " + err.Error(), reason: err.Error()}
	}
	if err := cmp.Or(cfg.CheckUploadStagingDir(), cfg.CheckUploadReceiverProof()); err != nil {
		return &serveRefusal{printed: "config: " + err.Error(), reason: err.Error()}
	}
	// path is absolute here, so Abs only cleans it; were it to fail, a
	// relative value would resolve against "." and be refused.
	abs, _ := filepath.Abs(path)
	cert, key := resolveCertPaths(cfg)
	for _, v := range []struct{ name, want string }{{"BRIDGE_TLS_CERT_PATH", cert}, {"BRIDGE_TLS_KEY_PATH", key}} {
		if got, ok := os.LookupEnv(v.name); ok && got != "" && config.ResolvePath(filepath.Dir(abs), got) != v.want {
			reason := v.name + " differs from the TLS path serve would use. Set tlsCertPath and tlsKeyPath together in bridge.yaml and remove the conflicting variable."
			return &serveRefusal{printed: "config: " + reason, reason: reason}
		}
	}
	return nil
}

// serveRootsRefusal is what serve refuses, on the disk, of the library roots of
// a config it has taken (serveConfigRefusal), as serve prints it: on a loopback
// install each root checkRoots cannot reach, and on any install a root inside
// another through a link (backlog B796). A public serve starts without a root
// it cannot reach, which may be a mount that is not up yet. "" when serve takes
// them. Apart from serveConfigRefusal, since a release's settings check
// (checkServeConfig) is of the settings and not of what is mounted.
func serveRootsRefusal(cfg *config.Config, checkRoots func(*config.Config) []*config.LibraryRootError) string {
	var b strings.Builder
	if !cfg.IsPublic() {
		for _, e := range checkRoots(cfg) {
			fmt.Fprintf(&b, "config: %v\n", e)
		}
	}
	if b.Len() == 0 {
		if err := manifest.CheckNestedRootLinks(cfg.LibraryRoots); err != nil {
			fmt.Fprintf(&b, "config: %v; %s\n", err, nestedRootLinkSteps(err))
		}
	}
	return b.String()
}

// serviceStartRefusal is what bridge init asks of the config at cfgPath right
// before it installs the service on Linux or macOS: that install stops a bridge
// that runs (backlog B1832), so where serve would refuse the config as it is
// now, on its settings or its library roots, it is not made and the bridge goes
// on running. It is the last question, whatever was asked before: a rewrite
// keeps a public install's roots without asking serve's rules of them, and a
// config that is kept can be edited while init asks. It answers serve's own
// lines, "" where serve takes them. The launcher menu asks the same through
// prepareServiceDataDir. It does not ask what serve finds out later on: a
// public install's admin login, which the service's own environment may bring,
// the certificate files, and the settings of the certificate service.
func serviceStartRefusal(cfgPath string) string {
	cfg, path, _, _, err := loadServeConfigFile(cfgPath)
	if err != nil {
		return fmt.Sprintf("config: %v\n", err)
	}
	if refusal := serveConfigRefusal(cfg, path); refusal != nil {
		return refusal.printed + "\n"
	}
	return serveRootsRefusal(cfg, (*config.Config).CheckLibraryRootsAccessible)
}

// checkServeConfig is `bridge serve --validate-config`: the settings check a
// candidate answers before the updater installs it (internal/updater,
// CheckConfig; backlog B613). It loads the config exactly as runServe does
// (resolveConfigPath, the boot read, Load's decode, defaults, environment,
// paths and validation) and asks serveConfigRefusal and, with --addr, the
// override's check, then exits: updater.ConfigCheckValidExit when serve
// would take the config, ConfigCheckRefusedExit when it would refuse it,
// each reason on its own stderr line after updater.ConfigRefusedPrefix,
// naming no path and no value (config.RefusedError's Reasons), and
// ConfigCheckFailedExit when the config cannot be read. It writes nothing,
// opens no store and binds nothing, and it never asks whether a library
// root can be reached (CheckLibraryRootsAccessible): that is the host's
// state at the moment, and the state of the user who runs the check, which
// `sudo bridge update` makes root; never the settings'. It does look whether
// the folder upload.stagingDir names, or the one above it, is there. Only a
// start makes it, proves that serve may write there (upload.PrepareStaging),
// and sees whether a library root, a link to nothing till then, leads to it.
//
// The codes and the prefix are a contract with every updater that runs this
// binary as a candidate, this release's and the earlier ones that have the
// check, so neither changes.
func checkServeConfig(explicit, addrOverride string, stdout, stderr io.Writer) int {
	resolved, found := resolveConfigPath(explicit)
	if abs, err := fsutil.AbsAsWritten(resolved); err == nil {
		resolved = abs
	}
	if !found {
		fmt.Fprintf(stderr, "config check: %v\n", errConfigNotFound(explicit))
		return updater.ConfigCheckFailedExit
	}
	cfg, path, _, _, err := loadServeConfigFile(resolved)
	if err != nil {
		var refused *config.RefusedError
		if !errors.As(err, &refused) {
			fmt.Fprintf(stderr, "config check: %v\n", err)
			return updater.ConfigCheckFailedExit
		}
		return refuseConfig(stderr, refused.Reasons()...)
	}
	if refusal := serveConfigRefusal(cfg, path); refusal != nil {
		return refuseConfig(stderr, refusal.reason)
	}
	if addrOverride != "" {
		if err := config.ValidateBindAddress("--addr", addrOverride); err != nil {
			return refuseConfig(stderr, err.Error())
		}
	}
	fmt.Fprintf(stdout, "config ok: 1-bit-bridge %s loads these settings\n", version.ServerVersion)
	return updater.ConfigCheckValidExit
}

// refuseConfig writes each reason after updater.ConfigRefusedPrefix, one a
// line, and returns the check's refusal.
func refuseConfig(stderr io.Writer, reasons ...string) int {
	if len(reasons) == 0 {
		reasons = []string{"the settings do not load"}
	}
	for _, r := range reasons {
		fmt.Fprintf(stderr, "%s%s\n", updater.ConfigRefusedPrefix, r)
	}
	return updater.ConfigCheckRefusedExit
}
