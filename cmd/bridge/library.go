package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/config"
	bridgefs "github.com/acoseac/1-bit-bridge/internal/fs"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// libraryAddFailedFormat is the stderr error template for every
// `bridge library add` failure path (live admin POST, headless mutation,
// scan-trigger). One literal so a future copy edit only happens once.
const libraryAddFailedFormat = "library add: %v\n"

// libraryCmd dispatches `bridge library <add|remove> <path>`. CLI
// front-end for the same library-roots mutation the admin API
// (POST /api/roots / DELETE /api/roots) exposes. The wrapper
// auto-detects whether `bridge serve` is running on the configured
// admin address: if so, the live server's mutation handler runs
// (clean teardown, scan reschedule); if not, the CLI mutates
// bridge.yaml + the manifest store directly so headless Ansible /
// shell-script setups work without spinning up a server first.
func libraryCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return runLibrary(ctx, args, libraryEnv{}, stdout, stderr)
}

// libraryEnv is what a test can stand in for in `bridge library add` and
// `remove`.
type libraryEnv struct {
	// beforeLock, when set, runs between the command's first read of the
	// config and the offline change's turn of bridge.yaml's lock: the window
	// a test lands another writer in.
	beforeLock func()
}

// runLibrary is libraryCmd on env.
func runLibrary(ctx context.Context, args []string, env libraryEnv, stdout, stderr io.Writer) int {
	if len(args) < 1 {
		fmt.Fprintln(stderr, "library: missing subcommand")
		fmt.Fprintln(stderr, "  bridge library add <path>")
		fmt.Fprintln(stderr, "  bridge library remove <path>")
		return 2
	}
	switch args[0] {
	case "add":
		return libraryAddCmd(ctx, args[1:], env, stdout, stderr)
	case "remove":
		return libraryRemoveCmd(ctx, args[1:], env, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "library: unknown subcommand %q\n", args[0])
		return 2
	}
}

func libraryAddCmd(ctx context.Context, args []string, env libraryEnv, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("library add", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", configFlagUsage)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(stderr, "library add: requires exactly one path")
		return 2
	}
	target, err := filepath.Abs(fs.Arg(0))
	if err != nil {
		fmt.Fprintf(stderr, libraryAddFailedFormat, err)
		return 2
	}
	info, err := os.Stat(target)
	if err != nil {
		fmt.Fprintf(stderr, libraryAddFailedFormat, err)
		return 2
	}
	if !info.IsDir() {
		fmt.Fprintf(stderr, "library add: %s is not a directory\n", target)
		return 2
	}

	cfg, resolvedCfgPath, err := loadCLIConfig(*configPath)
	if err != nil {
		fmt.Fprintf(stderr, "library add: config load: %v\n", err)
		return 2
	}
	if refuseDataDirAway("library add", resolvedCfgPath, cfg.DataDir, stderr) {
		return 1
	}
	if running, code := tryLibraryViaAdmin(ctx, cfg, http.MethodPost, target, stdout, stderr); running {
		return code
	}
	if env.beforeLock != nil {
		env.beforeLock()
	}

	// Offline path. Re-validate, mutate config + manifest directly, in one
	// turn of bridge.yaml's lock (config.Edit, backlog B506): the config is
	// read again under it, so what another writer saved since the read above
	// (a console save, another library change) is kept, and every decision
	// below is made on that copy.
	var (
		edited                         *config.Config
		noop, willTransition, changing bool
		carryGen                       int64
		refused                        error
	)
	err = config.Edit(resolvedCfgPath, func(cfg *config.Config) (bool, error) {
		edited = cfg
		if slices.Contains(cfg.LibraryRoots, target) {
			noop = true
			return false, nil
		}
		newList := append(append([]string(nil), cfg.LibraryRoots...), target)
		if err := bridgefs.ValidateRoots(newList); err != nil {
			refused = err
			return false, err
		}
		// Serve's refusal of a root inside another through a link (B796), and
		// of one that holds the uploads' folder or lies in it (B1946), be it the
		// one a variable names here or the file's own, which the save keeps, and
		// of one that holds the receiver's proof document (B2023), of the two alike.
		if err := cmp.Or(manifest.CheckNestedRootLinks(newList), cfg.CheckUploadStagingOverlap(target), cfg.CheckFiledStagingOverlap(target),
			cfg.CheckUploadReceiverProof(target), cfg.CheckFiledReceiverProof(resolvedCfgPath, target)); err != nil {
			refused = err
			return false, err
		}
		// A folder that is, or holds, an output folder of the bridge's own
		// makes a config the next start refuses (B1865).
		if err := cfg.CheckAddedRoot(resolvedCfgPath, target); err != nil {
			refused = err
			return false, err
		}
		willTransition = len(cfg.LibraryRoots) == 1
		if willTransition {
			// 1 → N: stored path form changes from bare "Artist/…" to
			// "<basename>/Artist/…". Wipe so the next scan repopulates
			// in the new form. Same rationale as the admin API path.
			gen, err := wipeManifest(ctx, cfg)
			if err != nil {
				refused = fmt.Errorf("wipe manifest: %w", err)
				return false, refused
			}
			carryGen = gen
		}
		cfg.LibraryRoots = newList
		changing = true
		return true, nil
	})
	switch {
	case refused != nil:
		fmt.Fprintf(stderr, libraryAddFailedFormat, refused)
		return 1
	case err != nil && changing:
		if willTransition {
			retargetAbandonedCarry(ctx, edited, carryGen, false)
		}
		fmt.Fprintf(stderr, "library add: save config: %v\n", err)
		return 1
	case err != nil:
		// The lock, or the read under it.
		fmt.Fprintf(stderr, libraryAddFailedFormat, err)
		return 1
	case noop:
		fmt.Fprintf(stdout, "library add: %s is already configured (no-op)\n", target)
		return 0
	}
	fmt.Fprintf(stdout, "library add: %s added; next start (or `bridge scan`) will index it.\n", target)
	return 0
}

func libraryRemoveCmd(ctx context.Context, args []string, env libraryEnv, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("library remove", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", configFlagUsage)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(stderr, "library remove: requires exactly one path")
		return 2
	}
	target, err := filepath.Abs(fs.Arg(0))
	if err != nil {
		fmt.Fprintf(stderr, "library remove: %v\n", err)
		return 2
	}
	cfg, resolvedCfgPath, err := loadCLIConfig(*configPath)
	if err != nil {
		fmt.Fprintf(stderr, "library remove: config load: %v\n", err)
		return 2
	}
	if refuseDataDirAway("library remove", resolvedCfgPath, cfg.DataDir, stderr) {
		return 1
	}
	if running, code := tryLibraryViaAdmin(ctx, cfg, http.MethodDelete, target, stdout, stderr); running {
		return code
	}
	if env.beforeLock != nil {
		env.beforeLock()
	}

	// Offline path, in one turn of bridge.yaml's lock (config.Edit, backlog
	// B506), as library add's: every decision below is made on the config
	// read again under the lock.
	var (
		removal        offlineRemoval
		noop, changing bool
		refused        error
	)
	defer func() {
		if removal.store != nil {
			removal.store.Close()
		}
	}()
	err = config.Edit(resolvedCfgPath, func(cfg *config.Config) (bool, error) {
		idx := slices.Index(cfg.LibraryRoots, target)
		if idx < 0 {
			noop = true
			return false, nil
		}
		newList := slices.Delete(append([]string(nil), cfg.LibraryRoots...), idx, idx+1)
		if removal, refused = removeRootOffline(ctx, cfg, target, newList); refused != nil {
			return false, refused
		}
		cfg.LibraryRoots = newList
		changing = true
		return true, nil
	})
	switch {
	case refused != nil:
		fmt.Fprintf(stderr, "library remove: %v\n", refused)
		return 1
	case err != nil && changing:
		if removal.collapse {
			removal.store.RetargetFirstIndexedCarry(ctx, removal.carryGen, true)
		}
		fmt.Fprintf(stderr, "library remove: save config: %v\n", err)
		return 1
	case err != nil:
		// The lock, or the read under it.
		fmt.Fprintf(stderr, "library remove: %v\n", err)
		return 1
	case noop:
		fmt.Fprintf(stdout, "library remove: %s is not configured (no-op)\n", target)
		return 0
	}
	fmt.Fprintf(stdout, "library remove: %s removed; manifest cleaned.\n", target)
	return 0
}

// offlineRemoval is what library remove's change to the library index
// left: the store it opened, which the caller closes, whether the removal
// collapses the library to one root, and the generation that collapse's
// wipe recorded.
type offlineRemoval struct {
	store    *manifest.Store
	collapse bool
	carryGen int64
}

// removeRootOffline is library remove's change to the library index for
// taking target out of cfg's roots, leaving newList: it refuses the last
// root, opens the store, and wipes it on a collapse to one root or prunes
// the root's tracks. It answers why it refused, nil when cfg may be saved
// with newList, beside what it left, a store it opened included. Library
// remove runs it under bridge.yaml's lock, on the config read there.
func removeRootOffline(ctx context.Context, cfg *config.Config, target string, newList []string) (offlineRemoval, error) {
	var r offlineRemoval
	if len(newList) == 0 {
		return r, errors.New("refusing to remove the last root (use `bridge init` to reconfigure)")
	}
	r.collapse = len(cfg.LibraryRoots) > 1 && len(newList) == 1
	s, err := openManifestStore(cfg)
	if err != nil {
		return r, fmt.Errorf("open store: %w", err)
	}
	r.store = s

	if r.collapse {
		// Spare UPnP-routed rows: only filesystem tracks change path
		// form on the multi→single flip; the upstream library's
		// lifecycle belongs to the ingest reconcile, not this wipe.
		gen, err := s.RecordFirstIndexedCarryAndWipe(ctx, true, filepath.Base(newList[0]))
		if err != nil {
			return r, fmt.Errorf("wipe manifest: %w", err)
		}
		r.carryGen = gen
	} else {
		// Multi-root → multi-root: the manifest stores rows under
		// "<basename>/Artist/Album/Track". `bridgefs.ValidateRoots`
		// (which the admin API runs at add-time) refuses two roots
		// with the same basename, so once the user gets here every
		// surviving root has a unique basename. Defensive guard
		// anyway: if a hand-edited yaml violated the invariant
		// (e.g. operator bypassed the CLI/admin and edited
		// libraryRoots: directly), pruning by basename would wipe
		// the surviving root's tracks too. Refuse rather than
		// silently corrupt (Gemini High on PR #78).
		// FoldRootBasename, not filepath.Base: the byte-exact compare
		// let /srv/Music and /srv/music through, which is precisely the
		// pair this guard exists to catch. Shared with ValidateRoots and
		// the admin console's twin so all three agree on "same basename".
		basename := filepath.Base(target)
		targetKey := bridgefs.FoldRootBasename(target)
		for _, surviving := range newList {
			if bridgefs.FoldRootBasename(surviving) == targetKey {
				return r, fmt.Errorf("refusing — another configured root (%q) shares the basename %q\n"+
					"  rename the colliding root first; the manifest path namespace can't disambiguate.", surviving, basename)
			}
		}
		if _, err := s.DeleteTracksByPrefix(ctx, basename+"/"); err != nil {
			return r, fmt.Errorf("prune tracks: %w", err)
		}
	}
	return r, nil
}

// tryLibraryViaAdmin probes the loopback admin API. If a bridge is
// running, hand the mutation off to the live server (which already
// handles teardown, manifest mutation, and scan rescheduling) and
// return (true, exitCode). If not, return (false, _) so the caller
// runs the offline path.
//
// Probe: GET /api/stats with a 200 ms timeout. We deliberately
// don't reuse the longer 5 s timeout from `bridge status`: this is
// a "are you up" probe, not a "tell me about yourself" probe.
func tryLibraryViaAdmin(ctx context.Context, cfg *config.Config, method, path string, stdout, stderr io.Writer) (bool, int) {
	addr := cfg.AdminAddress
	if addr == "" {
		addr = config.DefaultAdminAddress
	}
	// Loopback-map so a wildcard admin bind Windows can't dial doesn't push
	// the auto-detect down the offline YAML-mutation path.
	addr = probeLoopbackAddr(addr)
	probeCtx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	probeReq, err := http.NewRequestWithContext(probeCtx, http.MethodGet, "http://"+addr+"/api/stats", nil)
	if err != nil {
		return false, 0
	}
	probeClient := &http.Client{Timeout: 200 * time.Millisecond}
	resp, err := probeClient.Do(probeReq)
	if err != nil {
		// Connection refused = service not running → caller falls
		// through to offline path. Distinguish from "admin is up
		// but unhappy" cases below so we don't trample a live
		// bridge's state.
		if isConnRefused(err) {
			return false, 0
		}
		// Other transport errors (timeout, TLS) — admin is
		// possibly listening but we can't tell. Refuse rather
		// than silently fall through to the offline path which
		// would mutate bridge.yaml + the manifest store while a
		// live process holds it (CodeRabbit Major post-merge on
		// PR #82). Operator gets a clear error and can stop the
		// service explicitly before retrying.
		fmt.Fprintf(stderr, "library: admin probe %s: %v\n", addr, err)
		fmt.Fprintln(stderr, "  refusing offline mutation against a possibly-live bridge.")
		fmt.Fprintln(stderr, "  stop the service first, or use the admin console.")
		return true, 1
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// Admin is bound and answering, just unhappy — same race
		// hazard as above. Refuse rather than fall through.
		fmt.Fprintf(stderr, "library: admin probe returned HTTP %d on /api/stats\n", resp.StatusCode)
		fmt.Fprintln(stderr, "  refusing offline mutation; investigate the live bridge first.")
		return true, 1
	}

	// Service is up. Forward the mutation.
	body, _ := json.Marshal(map[string]string{"path": path})
	mutateCtx, mutateCancel := context.WithTimeout(ctx, 30*time.Second)
	defer mutateCancel()
	req, err := http.NewRequestWithContext(mutateCtx, method, "http://"+addr+"/api/roots", bytes.NewReader(body))
	if err != nil {
		fmt.Fprintf(stderr, "library: build request: %v\n", err)
		return true, 1
	}
	req.Header.Set("Content-Type", "application/json")
	// Separate client with the longer timeout — pre-fix the same
	// 200 ms probe client serviced the mutation, so an add/remove
	// against a running bridge would fail at 200 ms regardless of
	// the 30 s context (Qodo Bug on PR #78). http.Client.Timeout
	// caps the entire request duration independent of the request
	// context.
	mutateClient := &http.Client{Timeout: 30 * time.Second}
	mutResp, err := mutateClient.Do(req)
	if err != nil {
		fmt.Fprintf(stderr, "library: admin mutation: %v\n", err)
		return true, 1
	}
	defer mutResp.Body.Close()
	if mutResp.StatusCode >= 400 {
		respBody, _ := io.ReadAll(mutResp.Body)
		fmt.Fprintf(stderr, "library: admin returned HTTP %d: %s\n", mutResp.StatusCode, strings.TrimSpace(string(respBody)))
		return true, 1
	}
	verb := "added"
	if method == http.MethodDelete {
		verb = "removed"
	}
	fmt.Fprintf(stdout, "library: %s %s via running bridge; scan rescheduled.\n", verb, path)
	return true, 0
}

// wipeManifest opens the manifest store, wipes the filesystem tracks
// (sparing UPnP-routed rows), and closes. Used by the offline library-add
// path on a 1→N transition, where only filesystem rows change path form.
func wipeManifest(ctx context.Context, cfg *config.Config) (int64, error) {
	store, err := openManifestStore(cfg)
	if err != nil {
		return 0, err
	}
	defer store.Close()
	if len(cfg.LibraryRoots) == 0 {
		return 0, fmt.Errorf("first-indexed carry: no library root")
	}
	return store.RecordFirstIndexedCarryAndWipe(ctx, false, filepath.Base(cfg.LibraryRoots[0]))
}

// retargetAbandonedCarry points a generation at the form the library
// still has when the config save after a wipe failed. The next scan
// copies the dates and clears those it can judge. There is no
// compensating scan on this path. An error opening the store is logged
// beside the save error the caller prints; it does not replace that error.
func retargetAbandonedCarry(ctx context.Context, cfg *config.Config, generation int64, toMulti bool) {
	if generation <= 0 {
		return
	}
	store, err := openManifestStore(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "library: retarget saved dates: %v\n", err)
		return
	}
	defer store.Close()
	store.RetargetFirstIndexedCarry(ctx, generation, toMulti)
}

// openManifestStore resolves the manifest DB path the same way
// runServe does and opens the store. Centralised here so library
// add/remove and any future offline manifest mutator share the
// resolution rule.
func openManifestStore(cfg *config.Config) (*manifest.Store, error) {
	dbPath := manifest.DefaultDBPath(cfg.DataDir)
	return manifest.OpenStore(dbPath)
}
