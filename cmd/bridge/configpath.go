package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/packaging"
)

// defaultConfigDirFn is the platform config-dir lookup, as a var so
// tests can point it at a temp dir. Production never reassigns it.
//
// The seam is not optional convenience: without it these tests read
// whatever is installed on the machine running them, so a developer with
// a real bridge at the platform path sees different results from CI,
// which has none. That is a test whose outcome depends on the
// environment rather than the code. Same shape as renameFunc in
// internal/manifest and commandContext in internal/tailscale.
var defaultConfigDirFn = packaging.DefaultConfigDir

// resolveConfigPath picks which bridge.yaml a command should read, in
// precedence order:
//
//  1. an explicit --config
//  2. ./bridge.yaml, if it exists
//  3. the platform config dir's bridge.yaml
//
// LOCAL BEFORE PLATFORM, and the reason is compatibility rather than
// ergonomics. Every command previously defaulted to the bare relative
// string "bridge.yaml", so today's behaviour is ALWAYS cwd-relative.
// Putting ./bridge.yaml first means no existing invocation changes
// meaning and the platform path is purely an additive fallback. The
// reverse order would silently repoint anyone who runs the CLI from a
// directory holding its own config — a test fixture, a second instance —
// at a different database, which is the kind of change that is only
// noticed after it has done something.
//
// The returned path is not guaranteed to exist: `ok` reports whether a
// file was actually found, so a caller that CREATES the config (init,
// serve --init-if-missing) can use the resolved location while a caller
// that READS it can fail with a message naming everywhere it looked.
func resolveConfigPath(explicit string) (path string, ok bool) {
	if explicit != "" {
		_, err := os.Stat(explicit)
		return explicit, err == nil
	}
	if _, err := os.Stat(defaultConfigPath); err == nil {
		return defaultConfigPath, true
	}
	if dir, err := defaultConfigDirFn(); err == nil && dir != "" {
		platform := filepath.Join(dir, defaultConfigPath)
		if _, err := os.Stat(platform); err == nil {
			return platform, true
		}
		// Nothing found. Return the platform path as the "where it
		// should live" answer — that is what init writes and what an
		// operator following the error should create.
		return platform, false
	}
	return defaultConfigPath, false
}

// refuseStrayArgument says whether fs left an argument unread, naming the first
// in two lines on stderr. flag stops at the first argument that is not a flag and
// leaves it and everything after it unread, so a config path a shell's quoting
// split arrives as --config <the path's head> and a stray tail, and without this
// the command reads the shortened path. Its caller returns 2 before it reads any
// config, but serve without --validate-config, which goes on having said so. It
// is for commands that take flags only: one that takes one word has
// refuseSecondArgument, and one with a scope flag refusePositionalScope.
func refuseStrayArgument(fs *flag.FlagSet, cmd string, stderr io.Writer) bool {
	if fs.NArg() == 0 {
		return false
	}
	fmt.Fprintf(stderr, "%s: unexpected argument %q\n", cmd, fs.Arg(0))
	fmt.Fprintf(stderr, "%s takes flags only. If %q is part of a path, quote the whole path so it arrives as one argument; "+
		"nothing after it was read.\n", cmd, fs.Arg(0))
	return true
}

// refuseSecondArgument is refuseStrayArgument for a command that takes one word,
// what ("token ID"): it says whether fs left more than that one, naming the second
// in two lines on stderr. The word ends the flags, so a flag after it, or a second
// word, goes unread: without this restore SNAPSHOT --config X restores the install
// found without --config, and token revoke A B revokes A alone. Its caller returns
// 2 before it reads any config, and answers a call with no word itself.
func refuseSecondArgument(fs *flag.FlagSet, cmd, what string, stderr io.Writer) bool {
	if fs.NArg() < 2 {
		return false
	}
	fmt.Fprintf(stderr, "%s: unexpected argument %q\n", cmd, fs.Arg(1))
	fmt.Fprintf(stderr, "%s takes one %s, and its flags go before it. If %q is part of a path, quote the whole path so it arrives as one argument; "+
		"nothing was done.\n", cmd, what, fs.Arg(1))
	return true
}

// flagGiven says whether the arguments fs parsed name the flag, an empty value
// included: a script whose variable is unset passes --grant "", which the flag's
// value does not tell from a call that leaves --grant out.
func flagGiven(fs *flag.FlagSet, name string) bool {
	given := false
	fs.Visit(func(f *flag.Flag) { given = given || f.Name == name })
	return given
}

// configSearchPaths lists, in order, every location resolveConfigPath
// would consult for the given explicit value. Used to build a not-found
// error that names them, so "config not found" is actionable instead of
// prompting a hunt.
func configSearchPaths(explicit string) []string {
	if explicit != "" {
		return []string{explicit}
	}
	paths := []string{defaultConfigPath}
	if dir, err := defaultConfigDirFn(); err == nil && dir != "" {
		paths = append(paths, filepath.Join(dir, defaultConfigPath))
	}
	return paths
}

// errConfigNotFound builds the not-found error, naming every path tried.
func errConfigNotFound(explicit string) error {
	tried := configSearchPaths(explicit)
	if len(tried) == 1 {
		return fmt.Errorf("no config at %s", tried[0])
	}
	return fmt.Errorf("no config found; tried: %s", strings.Join(tried, ", "))
}

// loadCLIConfig resolves the path per resolveConfigPath and loads it,
// returning the config and the path it came from (several callers need
// the path afterwards — to Save it back, or to include it in a backup
// set).
//
// The shared replacement for what used to be
// `config.Load(*configPath)` against a hardcoded "bridge.yaml" default
// at ~17 call sites, none of which could find a config installed at the
// platform location unless the operator happened to be standing in the
// right directory.
func loadCLIConfig(explicit string) (*config.Config, string, error) {
	cfg, path, _, err := loadCLIConfigFile(explicit)
	return cfg, path, err
}

// loadCLIConfigFile is loadCLIConfig, and the bytes the config was read
// from (config.LoadFile): a restore compares the config with them before
// its first write (backup.RestoreOptions.ConfigAsRead).
func loadCLIConfigFile(explicit string) (*config.Config, string, []byte, error) {
	path, ok := resolveConfigPath(explicit)
	if !ok {
		return nil, path, nil, errConfigNotFound(explicit)
	}
	cfg, raw, err := config.LoadFile(path)
	if err != nil {
		return nil, path, nil, fmt.Errorf("load %s: %w", path, err)
	}
	return cfg, path, raw, nil
}

// loadServeConfigFile is loadCLIConfigFile for serve's boot read, and the
// file the config's name opened for it, resolved just before the read and
// just after it (config.LoadFileAt): serve tells its live holder that file
// with the bytes, and the holder's console saves write only into it, and
// only over those bytes. A name that did not resolve to one file on both
// sides of any read, a link being repointed, is refused; one that resolved
// on neither side of any read boots with no file, which the holder saves
// nothing into.
func loadServeConfigFile(explicit string) (cfg *config.Config, path string, raw []byte, file config.BootFile, err error) {
	path, ok := resolveConfigPath(explicit)
	if !ok {
		return nil, path, nil, config.BootFile{}, errConfigNotFound(explicit)
	}
	cfg, raw, file, err = config.LoadFileAt(path)
	if err != nil {
		return nil, path, nil, config.BootFile{}, fmt.Errorf("load %s: %w", path, err)
	}
	return cfg, path, raw, file, nil
}
