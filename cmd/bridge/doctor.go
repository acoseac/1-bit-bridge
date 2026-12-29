package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/admin"
	"github.com/acoseac/1-bit-bridge/internal/analyze"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/doctor"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/integrity"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	servertls "github.com/acoseac/1-bit-bridge/internal/tls"
)

// doctorCmd runs the preflight report. Exit codes:
//
//	0  — no fails (warnings allowed)
//	1  — at least one fail
//	2  — usage error
//
// The command reads the config every other subcommand would read (see
// buildDoctorDeps) so the LibraryRoots / ports / pid file are the
// install's own. With no --config, a missing config isn't an error (users
// run `bridge doctor` before `bridge init`, and the platform / ports /
// service-manager checks work without a config). A --config naming a file
// that is not there, or one that does not load, FAILS config-file: an
// "all clear" graded on defaults would answer for a different config than
// the one asked about.
func doctorCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", "", configFlagUsage)
	jsonOut := fs.Bool("json", false, "emit the report as JSON instead of the human-readable table")
	doFix := fs.Bool("fix", false, "best-effort remediation for warn/fail checks that have a known safe fix")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if refuseStrayArgument(fs, "doctor", stderr) {
		return 2
	}
	return runDoctorReport(buildDoctorDeps(*cfgPath), *jsonOut, *doFix, stdout, stderr)
}

// runDoctorReport runs the checks against d, applies --fix, renders the
// table or the JSON envelope, and returns doctorCmd's exit code. It is
// split from the flag parsing so the launcher menu can hand it Deps built
// with pre-setup semantics (buildDoctorDepsFor), which no flag spells.
func runDoctorReport(d doctor.Deps, jsonOut, doFix bool, stdout, stderr io.Writer) int {
	// The CLI is a short-lived foreground process with no signal-wired
	// scope to inherit, so Background is honest here — what actually
	// bounds this run is doctor's own per-subprocess deadline, which is
	// the fix that matters for the CLI: pre-deadline, `bridge doctor` on
	// a host with a wedged network mount hung in lsof with no output.
	ctx := context.Background()
	report := doctor.Run(ctx, d)

	if doFix {
		// Best-effort remediation. The set of safely auto-fixable
		// checks is small (mkdir-class items where the only failure
		// mode is "directory missing"); destructive or
		// security-relevant fixes (port reassignment, service
		// re-install, cert rotation) are NEVER attempted from --fix.
		// Per-check fix outcomes go to STDERR when --json is set so
		// the human-readable progress lines don't contaminate the
		// JSON envelope on stdout (Qodo Bug on PR #78 — without this
		// `bridge doctor --json --fix` emits invalid JSON).
		fixOut := stdout
		if jsonOut {
			fixOut = stderr
		}
		runFixes(fixOut, &report, d)
		// Re-run the checks so the displayed status matches reality, in a
		// new run of the CLI's works on the roots (cliRootProbes, the runner
		// of the run buildDoctorDepsWith gave d): a run keeps every work it
		// has met, so the first one would hand back the probes it made
		// before the fixes (backlog B650FIX). The new run asks again every
		// root whose probe has ended, and joins one still out, keeping the
		// bound it began with. It is taken from cliRootProbes, not from the
		// runner behind d.RootProbes, which a ProbeRun does not expose: the
		// two are one runner only because every caller builds d over
		// cliRootProbes (doctorCmd's buildDoctorDeps, the launcher's row
		// through buildDoctorDepsWith), so Deps carrying a run of another
		// runner would have their second report run on the CLI's works.
		d.RootProbes = cliRootProbes.BeginRun()
		report = doctor.Run(ctx, d)
	}

	if jsonOut {
		if code := writeJSONIndent(stdout, stderr, "doctor", jsonReportEnvelope(report)); code != 0 {
			return code
		}
		// Honour the "exit 1 if any fail" rule even on the JSON
		// path so automation can rely on the exit code without
		// having to jq the report (Qodo Bug post-merge on PR #82).
		// Pre-fix the JSON branch returned 0 unconditionally,
		// silently treating failures as success.
		if report.HasFail() {
			return 1
		}
		return 0
	}
	printReport(stdout, report)
	if report.HasFail() {
		fmt.Fprintln(stdout, "\nfix the fail(s) above and re-run `bridge doctor`, or `bridge init --skip-doctor` to bypass (not recommended).")
		return 1
	}
	fmt.Fprintln(stdout, "\nall clear.")
	return 0
}

// doctorJSONSchemaVersion versions the `bridge doctor --json` envelope so
// orchestrators / CI consumers can branch on shape changes. Bump it only
// when a field is renamed/removed or its meaning changes (additive,
// omitempty-gated fields don't need a bump). Independent of the v1 wire
// protocol — this is a CLI report, not a paired-client surface.
const doctorJSONSchemaVersion = 1

type jsonDoctorCheck struct {
	Name    string `json:"name"`
	Status  string `json:"status"`
	Summary string `json:"summary"`
	Hint    string `json:"hint,omitempty"`
}

// jsonDoctorReport is the wire shape of `bridge doctor --json`. The
// envelope is intentionally simple — self-describing metadata, a flat list
// of checks, plus summary counts — so jq-style scripting and container
// health-probes are one filter away. The per-check fields mirror
// doctor.Check exactly so a future admin-API surface can re-use the same
// shape without translation.
type jsonDoctorReport struct {
	SchemaVersion int               `json:"schemaVersion"`
	GeneratedAt   string            `json:"generatedAt"` // RFC3339, UTC
	Platform      string            `json:"platform"`    // runtime.GOOS
	Arch          string            `json:"arch"`        // runtime.GOARCH
	Checks        []jsonDoctorCheck `json:"checks"`
	OK            int               `json:"ok"`
	Warn          int               `json:"warn"`
	Fail          int               `json:"fail"`
}

func jsonReportEnvelope(r doctor.Report) jsonDoctorReport {
	out := jsonDoctorReport{
		SchemaVersion: doctorJSONSchemaVersion,
		GeneratedAt:   time.Now().UTC().Format(time.RFC3339),
		Platform:      runtime.GOOS,
		Arch:          runtime.GOARCH,
		Checks:        make([]jsonDoctorCheck, 0, len(r.Checks)),
		OK:            r.OKCount(),
		Warn:          r.WarnCount(),
		Fail:          r.FailCount(),
	}
	for _, c := range r.Checks {
		out.Checks = append(out.Checks, jsonDoctorCheck{
			Name:    c.Name,
			Status:  string(c.Status),
			Summary: c.Summary,
			Hint:    c.Hint,
		})
	}
	return out
}

// runFixes attempts safe auto-remediation for the subset of checks
// where we know the fix is mkdir-class (directory missing → create
// it). Anything destructive or security-relevant is OUT of scope;
// the operator stays in the loop for those. Each attempt is reported
// to the operator regardless of outcome.
func runFixes(w io.Writer, r *doctor.Report, d doctor.Deps) {
	fmt.Fprintln(w, "doctor --fix: attempting safe remediations…")
	for _, c := range r.Checks {
		if c.Status == doctor.OK {
			continue
		}
		switch c.Name {
		case "config-dir":
			if d.ConfigDir == "" {
				continue
			}
			// 0o700 to match init.go — the dir holds bridge.yaml
			// (TLS fingerprint, library paths) plus the data
			// subtree (TLS private key, tokens.json, manifest DB).
			// 0o755 would let other host users read the
			// fingerprint and library layout. Windows ignores
			// the mode and relies on per-user-profile NTFS ACLs
			// at %LOCALAPPDATA%.
			if err := os.MkdirAll(d.ConfigDir, 0o700); err != nil {
				fmt.Fprintf(w, "  ✗ %s: mkdir %s: %v\n", c.Name, d.ConfigDir, err)
				continue
			}
			// MkdirAll alone doesn't guarantee the effective mode
			// is 0o700: umask narrows fresh creates and existing-
			// directory mode is preserved. Follow up with an
			// explicit Chmod so the operator-facing "created
			// (0700)" line isn't a lie (CodeRabbit Major
			// post-merge on PR #82). Chmod failure is non-fatal
			// — surface it but keep the ✓ since the dir exists.
			if err := os.Chmod(d.ConfigDir, 0o700); err != nil {
				fmt.Fprintf(w, "  ⚠ %s: created %s but chmod 0700 failed: %v\n", c.Name, d.ConfigDir, err)
				continue
			}
			fmt.Fprintf(w, "  ✓ %s: created %s (0700)\n", c.Name, d.ConfigDir)
		default:
			// No safe auto-fix declared for this check. Skip silently
			// to keep the operator's eye on the fixes we DID attempt.
		}
	}
}

// buildDoctorDeps resolves the doctor.Deps from the environment:
// config (if readable) plus per-OS default dirs. A best-effort
// resolution is fine — doctor's checks handle missing inputs with
// warn-level messages rather than outright failures.
//
// The config is the one every other subcommand reads, found the same
// way: resolveConfigPath's explicit --config, else ./bridge.yaml, else
// the platform config dir's. Doctor used to skip the middle step, and
// the Docker image is where that bit: its WORKDIR is /data and its
// config is /data/bridge.yaml, so `bridge status` and `bridge cert
// info` found the config unaided while a plain `docker exec … bridge
// doctor` graded an install with no config at all. It had no data dir,
// so no server.pid to attribute the bridge's own listeners, and both
// port checks FAILed as "another process owns this port". It had no
// env overrides either (config.Load applies them), so audio-toolchain
// read "not enabled" beside BRIDGE_UPSCALE_ENABLED=true (#984 measured
// both).
//
// resolveConfigPath rather than loadCLIConfig, because loadCLIConfig
// makes two things an error that doctor must report instead: a missing
// config (doctor runs before `bridge init` has written one) and one that
// does not load (a config-file FAIL beside the rest of the report, not an
// exit before it).
//
// cfgPath is bridge doctor's --config as typed, "" for none, and this is the
// one assembly that names it in the command the player checklist's DAC line
// advises (B1022FU): `bridge output dac inspect`, run as printed, resolves a
// config of its own. The launcher's row and the console's doctor name none.
func buildDoctorDeps(cfgPath string) doctor.Deps {
	return buildDoctorDepsRun(context.Background(), cfgPath, cfgPath, false, doctorDACHost(), doctorLogs{host: hostLogs()}, cliRootProbes.BeginRun(), nil)
}

// inContainerFunc is fsutil.InContainer, a seam so a test decides the
// verdict rather than the machine it runs on: a CI runner is not a
// container, and a developer's shell in one is.
var inContainerFunc = fsutil.InContainer

// buildDoctorDepsFor is buildDoctorDeps with one decision exposed: what a
// NAMED path that is not there means. For --config, and for the console,
// which names serve's own config, it is a FAIL, because the caller
// asserted the file exists. absentIsPreSetup makes it the pre-setup state
// instead ("none found", ok) for the one caller that names a path BEFORE
// it is meant to exist: the launcher's doctor row (actDoctor), offered
// only until `bridge init` writes the platform config.
//
// absentIsPreSetup also marks the lookup PreSetup, because that row's user
// is the one about to run `bridge init` there whatever the lookup finds. A
// config there this user cannot read (another user's install, which the
// menu cannot see, so it offers Setup) still gets config-file's warn, and
// config-dir and the port checks grade what Setup's preflight will. Unlike
// buildDoctorDeps, it names no config in the player checklist's advice.
func buildDoctorDepsFor(cfgPath string, absentIsPreSetup bool) doctor.Deps {
	return buildDoctorDepsWith(cfgPath, absentIsPreSetup, doctorDACHost(), doctorLogs{host: hostLogs()})
}

// cliRootProbes is the CLI's works on the library roots (backlog B650): one
// for the process, so the runs one process makes (bridge doctor --fix's two,
// the launcher's doctor row and its Setup's preflight, as often as they run)
// find a root that never answered still out, rather than each leaving a
// goroutine of its own behind. The console's runner keeps one of its own
// (adminDoctorRunnerWith). A test that stands in for a root replaces it, and
// puts it back once every work it held has ended.
var cliRootProbes = doctor.NewRootProbes()

// buildDoctorDepsWith is buildDoctorDepsFor with the hosts two of its lines
// read: dacHost, the player-dac line's (B676), bridge doctor's own process
// beside the running bridge (doctorDACHost) or, for the console's doctor, the
// serving process (servingDACHost, adminDoctorRunnerFor); and logs, which log
// the log-file-size line grades (doctorLogs, backlog B618): bridge doctor's,
// run from a shell, the installed bridge's as `bridge logs` reads it, or the
// console's doctor's, the file whose path the console's export is wired with
// (consoleLogPath), which the export offers its process when present. It is a
// run of the CLI's works on the library roots (cliRootProbes) that no caller
// stops.
func buildDoctorDepsWith(cfgPath string, absentIsPreSetup bool, dacHost dacAccessHost, logs doctorLogs) doctor.Deps {
	return buildDoctorDepsRun(context.Background(), cfgPath, "", absentIsPreSetup, dacHost, logs, cliRootProbes.BeginRun(), nil)
}

// buildDoctorDepsRun is buildDoctorDepsWith as run, a run of a runner's works
// on the library roots, which ctx stops: the console's runner passes its
// request's context and a run of the RootProbes it keeps. The config's load
// is one of those works (loadDoctorConfig), and the Deps carry the run, so
// every check that touches a root waits on the same runner's works. typed is
// the --config the checklist's advice names, "" for none (buildDoctorDeps).
// dm, the console's alone, is the serving process's direct-media line, given
// the config this run loaded, nil where it loaded none, and installed either
// way; nil is bridge doctor's own reading (doctorDirectMedia).
func buildDoctorDepsRun(ctx context.Context, cfgPath, typed string, absentIsPreSetup bool, dacHost dacAccessHost, logs doctorLogs, run *doctor.ProbeRun, dm servingDirectMedia) doctor.Deps {
	lf := logs.choose()
	d := doctor.Deps{
		RootProbes: run,
		// The ports `bridge init` writes, and the addresses it writes them in,
		// which a run that finds no config grades. A config that loads
		// replaces them below. One that was named or found and did not load
		// leaves them here, and the port checks then say "not checked" rather
		// than grade a guess with no pid file behind it (doctor's
		// ungradedConfigPortCheck).
		APIPort:      7788,
		AdminPort:    7789,
		APIAddress:   config.DefaultListenAddress,
		AdminAddress: config.DefaultAdminAddress,
		// The log-file-size line's file (doctorLogs): for bridge doctor the
		// one `bridge logs` reads, its install check, "cannot tell" rule and
		// fallbacks included, and for the console's doctor the file whose
		// path the console's export is wired with (consoleLogPath), which the
		// export offers its process when present and which a process run in
		// the foreground does not write.
		LogPath:       lf.path,
		LogNote:       lf.note,
		LogUnresolved: lf.unresolved,
		// Whether this runs in a container, which skips the two checks
		// whose advice is for a host shell (doctor.Deps.InContainer). It
		// does not depend on the config, so every lookup below carries it.
		InContainer: inContainerFunc(),
	}
	path, found := resolveConfigPath(cfgPath)
	// resolveConfigPath answers "not found" for ANY stat error. That is
	// right for its fallback walk and wrong for a path the caller named,
	// where the reason IS the finding: a typo'd path, or a directory this
	// user cannot traverse (a service-owned 0700 config dir), must not read
	// as "no config yet" and grade defaults behind an "all clear".
	var lookupErr error
	if cfgPath != "" && !found {
		if _, err := os.Stat(path); err != nil {
			lookupErr = err
		} else {
			found = true // it appeared between the two stats
		}
	}
	d.ConfigDir = doctorConfigDir(cfgPath, path, found)
	// The report names the config it graded, or where it looked for one.
	d.ConfigFile = &doctor.ConfigFile{PreSetup: absentIsPreSetup}
	if !found {
		if lookupErr != nil && !(absentIsPreSetup && errors.Is(lookupErr, fs.ErrNotExist)) {
			d.ConfigFile.Path = absOrAsGiven(path)
			d.ConfigFile.LoadErr = lookupErr
		} else {
			for _, p := range configSearchPaths(cfgPath) {
				d.ConfigFile.Tried = append(d.ConfigFile.Tried, absOrAsGiven(p))
			}
		}
		// The pre-init report, which config-file sums up as "none found;
		// the checks below use defaults": the port checks grade the ports
		// `bridge init` writes, and tls-cert grades the pair in the data dir
		// it writes beside the config dir, which init keeps where it finds
		// one and mints where it finds none. Its preflight FAILs a broken
		// pair there, so the report must too, or an "all clear." here is
		// followed by an init that refuses. The launcher's row asks the same
		// whatever its lookup found at the platform path: it previews the
		// Setup wizard's preflight, which grades init's data dir over a
		// config it cannot read (#1023's rule for that row). A named config
		// that is not there, like one this user cannot read, is left without
		// a data dir, and tls-cert says why it was not checked. Until
		// 2026-09-29 no lookup that found nothing set one, and tls-cert
		// warned "no data dir set" on every pre-init run (backlog B61).
		if d.ConfigDir != "" && (d.ConfigFile.LoadErr == nil || absentIsPreSetup) {
			d.DataDir = initDataDirFor(d.ConfigDir)
		}
	}
	// If a config file was found, pull LibraryRoots / ports / dataDir
	// from it so doctor's checks are accurate.
	if found {
		// Made absolute as written (fsutil.AbsAsWritten), never cleaned:
		// the file the OS opens for the name, which serve and every writer
		// open too, where filepath.Abs took a `..` after a link away with
		// the link and graded another file (B506's third round).
		d.ConfigFile.Path = asWrittenOrAsGiven(path)
		// Loaded by its absolute name so a load error spells the path the
		// way the report does (config.Load absolutizes it anyway), as a work
		// of the run's works on the roots, which its validation may wait on
		// (backlog B650).
		cfg, unfinished, err := loadDoctorConfig(ctx, run, d.ConfigFile.Path)
		// One that is there and does not load is REPORTED, never graded
		// as though it were absent. Every command that reads it refuses
		// it, so an "all clear" beside it would describe an install
		// nothing runs. This is reachable from the working directory
		// too: a broken ./bridge.yaml is what gets graded even when the
		// platform config is fine, because it is what `bridge status`
		// and `bridge serve` run from there would read.
		d.ConfigFile.LoadErr = err
		// A load that gave no answer sets nothing the report can trust but
		// the roots the file names, read without touching them, which are
		// what it waits on: library-roots probes them, and names the one
		// that does not answer.
		d.LibraryRoots = unfinished
		if err == nil {
			d.DataDir = cfg.DataDir
			// Whether serve can prepare that data directory, the player on or
			// off (B659): what stands on its path, read by the walk serve's
			// refusal names the entry in its way from; and whether serve
			// refuses it first, as one its record beside the config names
			// that holds neither its database nor its lock file (B651).
			d.DataDirPreparation = doctorDataDir(d.ConfigFile.Path, cfg.DataDir)
			// The config file and that data directory against the library
			// roots, lexically and touching nothing (backlog B884): a line
			// only where one of them lies inside a root.
			d.InstallLayout = doctorInstallLayout(d.ConfigFile.Path, cfg)
			// A public console that answers plain HTTP for a proxy at an address
			// other machines may reach (backlog B1875): a line only there.
			d.ConsoleProxy = doctorConsoleProxy(cfg)
			// An install of this version that awaits its confirmation (backlog
			// B660), from the marker in that data dir, for the CLI and the
			// console alike.
			d.InstallProbation = doctorInstallProbation(cfg.DataDir)
			// Serve's refusal of the roots in effect, a work of each run's own on
			// the roots (backlog B796), placed right after it.
			d.RootTopology = doctorRootTopology(cfg.LibraryRoots)
			// The newest snapshot written and the newest whose database is
			// verified, from their manifests (backlog B653).
			d.Backups = doctorBackups(cfg)
			// The cert pair `bridge serve` would load — an explicit
			// `tlsCertPath` included, which the cert checks used to
			// ignore in favour of the DataDir defaults and so graded a
			// cert nobody serves.
			d.TLSCertPath, d.TLSKeyPath = resolveCertPaths(cfg)
			// The SAN set a mint right now would produce. THE SAME
			// helper serve hands LoadOrGenerateWithOptions and `bridge
			// cert rotate` mints from — the doctor's claim is about
			// what a rotation would cover, so it has to ask the
			// question rotation answers.
			d.CertSANs = func(context.Context) servertls.GenerateOptions {
				return certSANOptions(cfg)
			}
			d.PairingPrimary = func() (string, string) {
				return admin.PairingPrimary(cfg)
			}
			d.LibraryRoots = cfg.LibraryRoots
			// A player box's checklist, from a one-shot outputs builder it
			// closes at once (output_checklist.go). The console's doctor
			// replaces it with the serving process's own
			// (adminDoctorRunner). Its proof of the library's paths reads
			// the indexed tracks from the data dir's database, which it opens
			// only where the record refuses nothing (doctorStoreGate).
			d.OutputChecklist = doctorOutputChecklistTyped(d.ConfigFile.Path, typed, cfg, doctorOutputsSeam)
			// The storage under the data directory of the bridge's own player,
			// from the medium check its strict writer makes (B603), for both
			// the CLI and the console, which reads these Deps too.
			d.PlayerStorage = doctorPlayerStorage(cfg)
			// Whether the process checked may open the player's DAC node for
			// playback (B676): bridge doctor's own, beside the running
			// bridge's groups, or the serving process's, in the console.
			d.PlayerDAC = doctorPlayerDAC(cfg, dacHost)
			// The direct-media settings and state (backlog B1004 PR 3a):
			// bridge doctor's reading taken now, or the console's, the state
			// serve's reader published, beside this run's config.
			if dm != nil {
				d.DirectMedia = dm(cfg)
			} else {
				d.DirectMedia = doctorDirectMedia(cfg)
			}
			// Where the console answers (backlog B989): bridge doctor asks the
			// running bridge, and reads the file and its own environment
			// apart; the console's doctor hands its own process's state
			// (adminDoctorRunnerServing), so it asks nothing here.
			if !logs.console {
				d.ConsoleLAN = doctorConsoleLAN(ctx, d.ConfigFile.Path, cfg)
			}
			d.LibraryWatchEnabled = cfg.LibraryWatch.Enabled
			d.UpscaleEnabled = cfg.Upscale.Enabled
			d.UpscaleTargetBits = cfg.Upscale.EffectiveTargetBits()
			d.DSDRenderEnabled = cfg.Upscale.Enabled && cfg.Upscale.DSDRender.Enabled
			d.AnalysisEnabled = cfg.Analysis.Enabled
			d.FingerprintEnabled = cfg.Fingerprint.Enabled
			// Presence only — the doctor report must never carry a key.
			d.FingerprintHasAPIKey = cfg.Fingerprint.ResolvedAPIKey() != ""
			d.FingerprintHasUserKey = cfg.Fingerprint.ResolvedUserKey() != ""
			// Skips the two checks that are advice for whoever started
			// the process — see doctor.Deps.Managed.
			d.Managed = cfg.Deployment.IsManaged()
			// A public-mode bridge advertises no interface walk, so
			// tls-cert-sans does not ask it for a LAN IPv4 address
			// (doctor.Deps.PublicMode). init's preflight sets it too.
			d.PublicMode = cfg.IsPublic()
			if port, ok := configuredPort(cfg.ListenAddress); ok {
				d.APIPort, d.APIAddress = port, cfg.ListenAddress
			}
			if port, ok := configuredPort(cfg.AdminAddress); ok {
				d.AdminPort, d.AdminAddress = port, cfg.AdminAddress
			}
			// `bridge serve` writes this file while it runs
			// (writeServerPIDFile, keyed off the same DataDir), so on a
			// live install the "is it us?" branch resolves. It is absent
			// when the bridge is stopped, which is the correct time for a
			// bound port to read as someone else's.
			//
			// NOTE: attribution can still fail on a binary granted
			// cap_net_bind_service — dumpable=0 denies port→pid lookup to
			// an unprivileged observer — which is why checkPort degrades
			// to Warn on a live pid and consults /proc/net/tcp on Linux.
			// The in-process caller sidesteps all of that via
			// Deps.OwnedPorts.
			d.OwnPIDFile = filepath.Join(cfg.DataDir, "server.pid")
			// Codec probe for the ALAC/ffmpeg warning. Opened LAZILY, per
			// call, and closed immediately: `bridge doctor` may run while
			// `bridge serve` holds the same DB, and a doctor run must never
			// keep a handle open across the rest of the report. A failure to
			// open is returned, not swallowed — the check treats an error as
			// "don't know" and stays silent rather than guessing.
			// The data dir's own database, by manifest.DefaultDBPath: a store
			// open that migrates records it in the install marker beside it
			// (TestEveryStoreTheBridgeOpensIsItsDataDirsDatabase).
			dbPath := manifest.DefaultDBPath(cfg.DataDir)
			// No probe opens the database of a data directory the record
			// refuses (doctorStoreGate, asked at each probe's call), and the
			// player checklist's proof of the library's paths opens it on the
			// same terms (doctorOutputChecklist).
			cfgFile := d.ConfigFile.Path
			d.LibraryHasCodec = func(ctx context.Context, codec string) (bool, error) {
				if err := doctorStoreGate(cfgFile, cfg.DataDir); err != nil {
					return false, err
				}
				// The stat looks redundant against OpenStore's own error and
				// was flagged as such — it is NOT. `OpenStore` on a missing
				// path SUCCEEDS and CREATES the database (verified), so
				// without this a `bridge doctor` run on a host that has never
				// scanned would leave an empty bridge.db behind and then
				// answer "no ALAC" from a database it had just made. A
				// read-only diagnostic must not have that side effect.
				if _, err := os.Stat(dbPath); err != nil {
					return false, err
				}
				st, err := doctorOpenStore(dbPath)
				if err != nil {
					return false, err
				}
				defer func() { _ = st.Close() }()
				return st.HasTracksWithCodec(ctx, codec)
			}
			// The sidecar-paths probe: the same lazy open + immediate close,
			// for the same reasons, answering from the two directories the
			// sidecars are written to TODAY (the variants dir is a hot
			// setting; the doctor runs against the persisted config, which
			// is what the next boot will use). Left unwired only when the
			// manifest is genuinely ABSENT: a fresh install has no bridge.db
			// until its first scan, and "could not read the sidecar tables"
			// on a bridge that has never scanned would be a warning about
			// nothing — the check's nil branch says "run after the first
			// scan" instead (verified against a just-initialised fixture,
			// where the first draft warned). Any other stat failure — a
			// permission or I/O error on a database that IS there — wires
			// the probe so the check reports it, rather than answering ok
			// about a manifest it could not read (CodeRabbit on #937).
			variantsDir := cfg.Upscale.EffectiveVariantsDir(cfg.DataDir)
			waveformDir := analyze.WaveformDirFor(cfg.DataDir)
			// The SAME threshold `bridge upscale --gc` applies, so the
			// check's "the sweep would refuse this" is the sweep's own
			// answer rather than a second copy of the rule.
			maxDeletePercent := cfg.VariantSweepMaxDeletePercent()
			if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
				d.RelocatedSidecars = func(ctx context.Context) (doctor.RelocatedSidecars, error) {
					if err := doctorStoreGate(cfgFile, cfg.DataDir); err != nil {
						return doctor.RelocatedSidecars{}, err
					}
					return relocatedSidecarCounts(ctx, dbPath, variantsDir, waveformDir)
				}
				// The other direction: files the catalog no longer
				// describes. Same lazy open, same reasons; the walk it
				// adds is bounded — see doctorVariantsIndexBudget.
				d.VariantsIndex = func(ctx context.Context) (doctor.VariantsIndex, error) {
					if err := doctorStoreGate(cfgFile, cfg.DataDir); err != nil {
						return doctor.VariantsIndex{}, err
					}
					return variantsIndexCounts(ctx, dbPath, variantsDir, maxDeletePercent, doctorVariantsIndexBudget)
				}
				// The waveform catalog as the regeneration guard judges it
				// (backlog B652): the same judgment, over the same rows,
				// bounded as the variants walk is.
				d.WaveformRegeneration = func(ctx context.Context) (doctor.WaveformRegeneration, error) {
					if err := doctorStoreGate(cfgFile, cfg.DataDir); err != nil {
						return doctor.WaveformRegeneration{}, err
					}
					return waveformRegenerationReport(ctx, dbPath, waveformDir, doctorVariantsIndexBudget)
				}
				// Names in one folder the app reads as one (backlog B420):
				// the same lazy open, over the indexed paths alone.
				d.NameCollisions = func(ctx context.Context) (doctor.NameCollisions, error) {
					if err := doctorStoreGate(cfgFile, cfg.DataDir); err != nil {
						return doctor.NameCollisions{}, err
					}
					return nameCollisionGroups(ctx, dbPath, doctorNameCollisionGroups)
				}
			}
		}
	}
	// A config the lookup found, or was named, and could not load names no
	// data directory the report can trust, so its data-dir line says it was
	// not checked, and why (B659). A run that finds no config has no such
	// line: there is no config for serve to refuse.
	if d.ConfigFile.LoadErr != nil {
		d.DataDirPreparation = doctorDataDirNotChecked(d.ConfigFile)
	}
	// The console's direct-media line is serve's state, whatever the file
	// says now: a run that loaded no config still carries it.
	if dm != nil && d.DirectMedia == nil {
		d.DirectMedia = dm(nil)
	}
	return d
}

// doctorConfigDir is the directory the config-dir check grades: the one
// holding the config this run resolved, as an absolute path.
//
// That check asks whether the directory can be created and written to,
// and everything that writes there writes BESIDE the config the bridge
// reads. `bridge init` puts bridge.yaml there. The console's settings
// save and `bridge library add` rewrite it through config.Save, which
// stages a temp file in the same directory and renames it over. A
// relative dataDir (`data`, the default) resolves against it. So when
// the config found is ./bridge.yaml, the answer is the working
// directory, not the platform dir. Grading the platform dir would vouch
// for a directory nothing writes to, and checkConfigDir CREATES what it
// is handed, so it would also leave an unused ~/.config/1-bit-bridge
// behind (in the Docker image, /home/bridge/.config/1-bit-bridge beside
// a config at /data).
//
// Absolute because the check prints it and --fix acts on it: the local
// hit comes back from resolveConfigPath as the bare "bridge.yaml", and a
// report reading `config-dir .` does not say where. An explicit --config
// names its directory whether or not the file exists yet. With neither,
// it stays the platform dir, which is where `bridge init` writes and so
// what a pre-init run is checking. When the platform dir cannot be
// resolved either, it is empty and the check warns, rather than grading
// the working directory on behalf of a config that is not there.
func doctorConfigDir(explicit, resolved string, found bool) string {
	if explicit == "" && !found {
		dir, err := defaultConfigDirFn()
		if err != nil {
			return ""
		}
		return dir
	}
	return absOrAsGiven(filepath.Dir(resolved))
}

// absOrAsGiven is p made absolute for the report. It keeps p as given in
// the one case filepath.Abs refuses, an unreadable working directory,
// rather than losing the path entirely.
func absOrAsGiven(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}

// asWrittenOrAsGiven is absOrAsGiven for a config's name that is opened:
// made absolute as written (fsutil.AbsAsWritten), so it names the file the OS
// opens for it.
func asWrittenOrAsGiven(p string) string {
	if abs, err := fsutil.AbsAsWritten(p); err == nil {
		return abs
	}
	return p
}

// loadDoctorConfig is the doctor's load of the config at path (backlog B650):
// its bytes, read once before any work (config.ReadConfigBytes), a read that
// fails answered at once, then loaded as a work of run's runner keyed by those
// bytes (config.LoadBytes), so it validates the bytes it is keyed by, never a
// revision written since (backlog B1172), waited for as a probe of a library
// root is, since its validation of upscale.variantsDir and upscale.tempDir
// resolves each root, and a root whose mount does not answer holds it in the
// kernel with no end, before any check has run. The roots the file names,
// read without touching them (config.LibraryRootsOf), are probed from now,
// beside the load, so a load that does not finish costs the run one bound,
// and the run still names the root that holds it. Where the load gave the run
// no answer, err is a *doctor.UnfinishedLoadError and unfinished is those
// roots; it is nil otherwise.
func loadDoctorConfig(ctx context.Context, run *doctor.ProbeRun, path string) (cfg *config.Config, unfinished []string, err error) {
	data, err := config.ReadConfigBytes(path)
	if err != nil {
		return nil, nil, err
	}
	var roots []string
	if named, rootsErr := config.LibraryRootsOf(path, data); rootsErr == nil {
		roots = named
		run.BeginRoots(roots)
	}
	type loaded struct {
		cfg *config.Config
		err error
	}
	got, wait := doctor.Bounded(ctx, run, doctorConfigKey(path, data), func() loaded {
		cfg, err := config.LoadBytes(path, data)
		return loaded{cfg, err}
	})
	if !wait.Answered() {
		return nil, roots, &doctor.UnfinishedLoadError{Wait: wait}
	}
	return got.cfg, nil, got.err
}

// nestedRootLinkSteps is what serve, bridge scan and the doctors outside a
// managed deployment say to do of err, manifest.CheckNestedRootLinks's refusal
// (backlog B796): the edit it names, in place, and the folder name it keeps or
// changes (compared as the stored keys spell it); or, where that edit would
// give two roots one folder name, no edit but distinct names; and the steps
// around either.
func nestedRootLinkSteps(err error) string {
	after := "; while the volume is not mounted, move any upload that landed in that folder outside both roots, " +
		"keeping it; and before the bridge starts again, check that the volume is mounted there with its tracks"
	var nl *manifest.NestedRootLinkError
	if !errors.As(err, &nl) || nl.Collision != nil {
		return "stop the bridge and choose library roots that each have a folder name of its own, none reached inside " +
			"another through a link or another spelling" + after
	}
	name := "keeping the number of roots and its folder name, " + filepath.Base(nl.Inner)
	if old, now := filepath.Base(nl.Inner), filepath.Base(nl.Replacement); old != now {
		name = "keeping the number of roots; its folder name changes from " + old + " to " + now +
			", and with it every path its tracks are stored under"
	}
	return "stop the bridge, then make that change in place in the library roots in effect (BRIDGE_LIBRARY_ROOTS where " +
		"it is set and not empty, which overrides bridge.yaml), " + name + "; where directMedia.enabled is on and " +
		"directMedia.libraryRoot names that root, set it to match exactly" + after
}

// doctorRootTopology is the nested-root-links line over roots, the roots in
// effect (backlog B796): serve's own check, a work of the run on the roots,
// asked of two roots or more alone; a fail where it refuses them, naming the
// roots and the edit to a reader with a shell, and path-free, referring to the
// operator, to a managed deployment's; a warn saying why where it gave no
// answer, which shows no conflict; nothing where it refuses nothing.
func doctorRootTopology(roots []string) func(context.Context, *doctor.ProbeRun, bool) []doctor.Check {
	return func(ctx context.Context, run *doctor.ProbeRun, managed bool) []doctor.Check {
		if len(roots) < 2 {
			return nil
		}
		wait, err := run.Topology(ctx, roots, manifest.CheckNestedRootLinks)
		c := doctor.Check{Name: "nested-root-links", Status: doctor.Fail}
		switch {
		case !wait.Answered():
			c.Status, c.Summary = doctor.Warn, "not checked: "+wait.Unanswered("the check of the roots' layout")
		case err == nil:
			return nil
		case managed:
			c.Summary = "a library root lies inside another through a link or another spelling, which stops bridge serve from starting"
			c.Hint = "the library roots are this deployment's: ask the deployment's operator to correct them"
		default:
			c.Summary, c.Hint = err.Error(), nestedRootLinkSteps(err)
		}
		return []doctor.Check{c}
	}
}

// doctorConfigKey is the key of the doctor's load of the config at path,
// whose bytes are data, among its runner's works: the path, and a digest of
// what config.Load reads, the bytes and every BRIDGE_ variable (any case: the
// names Windows takes for them). A load out over the file as it was, one a
// root that does not answer holds, is never taken for the file as it is now:
// once the console's operator has removed that root, the next run loads the
// file as edited.
func doctorConfigKey(path string, data []byte) string {
	h := sha256.New()
	h.Write(data)
	env := os.Environ()
	slices.Sort(env)
	for _, kv := range env {
		if strings.HasPrefix(strings.ToUpper(kv), "BRIDGE_") {
			h.Write([]byte{0})
			h.Write([]byte(kv))
		}
	}
	return "config\x00" + path + "\x00" + hex.EncodeToString(h.Sum(nil))
}

// errStoreOfARefusedDataDir and errStoreNotChecked are a store probe's answer
// where the record refuses the data dir whose database it would read
// (doctorStoreGate): it opens nothing, and its line says the store was not
// read, and why: serve refuses that data dir, or this user cannot read its
// record or its identity, which the user the service runs as may.
var (
	errStoreOfARefusedDataDir = errors.New("bridge doctor opens no database in a data directory serve refuses (the data-dir line says why)")
	errStoreNotChecked        = errors.New("bridge doctor opens no database in a data directory whose record or identity this user cannot read (the data-dir line says why)")
)

// doctorStoreGate is whether bridge doctor may open the database of the data
// dir dataDir that the config at cfgFile names: nil where the record beside
// it refuses nothing (dataDirAway), and otherwise why it opens nothing there
// (backlog B741). A data dir the record refuses may hold a database that is
// not this bridge's, one a start or a command made in the bare mount point
// or another data dir's, which a store open migrates; until B741 a refused
// data dir held none, so no probe reached a store there (B727). A config
// with no file ("": one built in memory) has no record, and refuses nothing.
// Asked at each call of a probe that opens the store: the codec probe, the
// sidecar-paths, variants-index, waveform-regeneration and name-collisions
// probes, and the player checklist's proof of the library's paths
// (doctorOutputChecklist).
func doctorStoreGate(cfgFile, dataDir string) error {
	if cfgFile == "" {
		return nil
	}
	switch gone := dataDirAway(cfgFile, dataDir); {
	case gone == nil:
		return nil
	case gone.unreadableHere():
		return errStoreNotChecked
	}
	return errStoreOfARefusedDataDir
}

// relocatedSidecarCounts opens the manifest for one doctor probe and
// counts the rows of each sidecar table recorded outside its current
// directory. Opened per call and closed immediately, like the codec
// probe: `bridge doctor` may run beside a live `bridge serve`.
func relocatedSidecarCounts(ctx context.Context, dbPath, variantsDir, waveformDir string) (doctor.RelocatedSidecars, error) {
	// Still guarded: OpenStore on a missing path CREATES the database,
	// and a read-only diagnostic must not leave one behind if the file
	// vanished between the Deps build and this call.
	if _, err := os.Stat(dbPath); err != nil {
		return doctor.RelocatedSidecars{}, err
	}
	st, err := doctorOpenStore(dbPath)
	if err != nil {
		return doctor.RelocatedSidecars{}, err
	}
	defer func() { _ = st.Close() }()
	out := doctor.RelocatedSidecars{VariantsDir: variantsDir, WaveformDir: waveformDir}
	// Both counters want a trailing separator so `/srv/variants` does not
	// claim `/srv/variants2/...` — the contract their admin caller
	// (countLegacyVariants) already honours.
	sep := string(filepath.Separator)
	out.Variants, out.VariantBytes, err = st.CountVariantsNotUnderPrefix(ctx, filepath.Clean(variantsDir)+sep)
	if err != nil {
		return doctor.RelocatedSidecars{}, err
	}
	out.Waveforms, err = st.CountWaveformsNotUnderPrefix(ctx, filepath.Clean(waveformDir)+sep)
	if err != nil {
		return doctor.RelocatedSidecars{}, err
	}
	return out, nil
}

// doctorVariantsIndexBudget caps how many ENTRIES the variants-index probe
// traverses — directories and ignored files included, not just the sidecar
// files it classifies — before it stops and scopes its answer.
//
// `/api/doctor` is fetched on every settings-page render (the prereq
// chips), not only from the "Run checks" button, so this walk is on a page
// load. Measured on an APFS SSD over a synthetic source-mirrored tree of
// 100,001 files in 111 directories: 110 ms unbounded, 21 ms at this budget
// (19,889 files classified, the rest of the budget spent on directories).
// The number that sets it is the other end — internal/integrity's sweeper
// records ~50 µs per entry on the pathological tier (USB-attached spinning
// rust, NTFS / exFAT), where 20,000 entries is ~1 s and the whole tree
// would be ~5 s.
//
// Truncating loses very little of what the check is for: a catalog that
// lost its index has unreferenced files throughout the tree, so they turn
// up far inside the budget. It is the ALL-CLEAR that gets scoped, and the
// check says so rather than answering for a tree it stopped short of.
const doctorVariantsIndexBudget = 20000

// doctorVariantsIndexSamples is how many orphan names the hint carries.
const doctorVariantsIndexSamples = 5

// variantsIndexCounts compares `track_variants` with the files under the
// variants directory, for the doctor's variants-index check. Opened per
// call and closed immediately, like the codec and sidecar-paths probes:
// `bridge doctor` may run beside a live `bridge serve`.
//
// It reuses integrity.KnownSidecarSet and integrity.TakeSidecarInventory
// — the enumeration `bridge upscale --gc` and the background orphan
// sweeper already walk with — rather than a third walker, so the number
// the doctor reports is the number the sweep would act on. The variants
// sweep and this probe both pass integrity.ConsiderVariantSidecar, so a
// foreign file is in neither count.
func variantsIndexCounts(ctx context.Context, dbPath, variantsDir string, maxOrphanPercent, budget int) (doctor.VariantsIndex, error) {
	if _, err := os.Stat(dbPath); err != nil {
		return doctor.VariantsIndex{}, err
	}
	st, err := doctorOpenStore(dbPath)
	if err != nil {
		return doctor.VariantsIndex{}, err
	}
	defer func() { _ = st.Close() }()
	rows, err := st.AllVariants(ctx)
	if err != nil {
		return doctor.VariantsIndex{}, err
	}
	out := doctor.VariantsIndex{Rows: len(rows), VariantsDir: variantsDir, Budget: budget}
	known := integrity.KnownSidecarSet(variantsDir, integritySnapshotsFromRows(rows))
	inv, err := integrity.TakeSidecarInventory(ctx, variantsDir, known, integrity.SidecarInventoryOptions{
		Consider:       integrity.ConsiderVariantSidecar,
		MaxEntries:     budget,
		MaxOrphanPaths: doctorVariantsIndexSamples,
	})
	if err != nil {
		return doctor.VariantsIndex{}, err
	}
	out.Files, out.Known, out.Orphans = inv.Files, inv.Known, inv.Orphans
	out.Truncated, out.Unreadable, out.UnlistedDirs = inv.Truncated, inv.Unreadable, inv.UnlistedDirs
	// The lower bound is monotone in the walk, so it is sound either way;
	// the full verdict is not, so it is claimed only on a complete walk.
	// The doctor telling an operator that `--gc` REFUSES when it would
	// proceed is the confident-wrong-answer shape this check exists to
	// catch — and it is reachable at the default threshold, not an exotic
	// one (integrity.MassOrphanLowerBound has why).
	out.OrphansExceedRows = integrity.MassOrphanLowerBound(inv.Orphans, len(rows))
	// A truncated walk and a directory the walk could not list are the same
	// fact: the ratio was taken over part of the tree. The lower bound
	// survives both (hiding entries can only lower `orphans`, and `rows` is
	// the whole catalog either way); the ratio survives neither. An entry
	// the walk could not stat is bounded, and MassOrphanRefusalFor weighs
	// it exactly as `--gc` does, so it does not withhold the verdict.
	if !inv.Truncated && inv.UnlistedDirs == 0 {
		out.WouldRefuseGC = integrity.MassOrphanRefusalFor(inv, len(rows), maxOrphanPercent) != ""
	}
	// Whether `--gc` refuses the WALK is sound on a truncated prefix too: a
	// directory this walk could not list is one the whole walk cannot list
	// either.
	out.GCRefusesPartialWalk = integrity.PartialWalkRefusal(inv, len(rows), maxOrphanPercent) != ""
	for _, p := range inv.OrphanPaths {
		// Relative to the directory the summary already names: shorter to
		// read, and a doctor report gets pasted into issues.
		if rel, relErr := filepath.Rel(variantsDir, p); relErr == nil {
			p = rel
		}
		out.OrphanSample = append(out.OrphanSample, p)
	}
	return out, nil
}

// waveformRegenerationReport judges the waveform catalog for the doctor's
// waveform-regeneration check, through integrity.JudgeWaveformCatalog, the
// judgment serve's regeneration guard makes, so the doctor's "refused" is the
// guard's own answer: over the first budget rows, a refusal those rows prove,
// and Undecided where they cannot tell. The stopped curves are those whose
// failures stop them under this binary's build (waveformRegenBuild) and whose
// curve is still proven missing, the first few named library-relative.
// Opened per call and closed immediately, like the other manifest probes:
// `bridge doctor` may run beside a live `bridge serve`.
func waveformRegenerationReport(ctx context.Context, dbPath, waveformDir string, budget int) (doctor.WaveformRegeneration, error) {
	if _, err := os.Stat(dbPath); err != nil {
		return doctor.WaveformRegeneration{}, err
	}
	st, err := doctorOpenStore(dbPath)
	if err != nil {
		return doctor.WaveformRegeneration{}, err
	}
	defer func() { _ = st.Close() }()
	recorded, err := st.RecordedWaveforms(ctx)
	if err != nil {
		return doctor.WaveformRegeneration{}, err
	}
	rows := make([]integrity.WaveformSnapshot, len(recorded))
	for i, w := range recorded {
		rows[i] = integrity.WaveformSnapshot{SourcePath: w.SourcePath, WaveformPath: w.WaveformPath, SizeBytes: w.WaveformSize}
	}
	j := integrity.JudgeWaveformCatalog(ctx, waveformDir, rows, integrity.WaveformJudgeOptions{
		MaxMissingPercent: integrity.WaveformRegenMaxMissingPercent,
		MaxRows:           budget,
	})
	if j.Cancelled {
		return doctor.WaveformRegeneration{}, ctx.Err()
	}
	out := doctor.WaveformRegeneration{
		Rows: j.Rows, Looked: j.Looked, Relocated: j.Relocated,
		Missing: j.Missing, Mismatched: j.Mismatched,
		Refusal: string(j.Refusal), Reason: j.Reason, Undecided: j.Undecided,
		WaveformDir: waveformDir,
	}
	stopped, err := st.StoppedWaveformRegens(ctx, waveformRegenBuild())
	if err != nil {
		return doctor.WaveformRegeneration{}, err
	}
	for _, f := range stopped {
		row, err := st.GetAnalysis(ctx, f.SourcePath)
		if err != nil {
			return doctor.WaveformRegeneration{}, err
		}
		if row == nil || !integrity.DecideWaveform(waveformDir, integrity.WaveformSnapshot{
			SourcePath: row.SourcePath, WaveformPath: row.WaveformPath, SizeBytes: row.WaveformSize,
		}).Regenerates() {
			// Its curve is back (put back, or analysed again by hand): the
			// stop holds nothing.
			continue
		}
		out.Stopped++
		if len(out.StoppedSample) < doctorVariantsIndexSamples {
			out.StoppedSample = append(out.StoppedSample, f.SourcePath)
		}
	}
	return out, nil
}

// doctorNameCollisionGroups is how many groups the name-collisions hint
// names: the bound the variants-index hint puts on its sample. The summary
// counts every group.
const doctorNameCollisionGroups = doctorVariantsIndexSamples

// nameCollisionGroups compares the indexed track paths for names in one
// folder that differ only in case or Unicode composition, for the doctor's
// name-collisions check. Opened per call and closed immediately, like the
// other manifest probes: `bridge doctor` may run beside a live `bridge
// serve`. It reads the manifest and walks no library folder.
//
// TrackPathsLocal, not TrackPaths: a UPnP-routed row's path is made from
// another server's metadata, and nothing on this host is a copy to fix.
//
// Unbounded, unlike the variants-index walk, though `/api/doctor` runs on a
// settings-page render too: it reads rows, not the disk, and a budget would
// miss the scattered pairs it exists to find. Measured on a synthetic
// 100,000-track store (an M-series Mac, go1.26.6): ~28 ms to read the paths,
// ~20 ms to compare them.
func nameCollisionGroups(ctx context.Context, dbPath string, maxGroups int) (doctor.NameCollisions, error) {
	if _, err := os.Stat(dbPath); err != nil {
		return doctor.NameCollisions{}, err
	}
	st, err := doctorOpenStore(dbPath)
	if err != nil {
		return doctor.NameCollisions{}, err
	}
	defer func() { _ = st.Close() }()
	paths, err := st.TrackPathsLocal(ctx)
	if err != nil {
		return doctor.NameCollisions{}, err
	}
	r := manifest.FindNameCollisions(paths, maxGroups)
	out := doctor.NameCollisions{Paths: r.Paths, Groups: r.Groups}
	for _, g := range r.First {
		out.Sample = append(out.Sample, g.Paths)
	}
	return out, nil
}

// splitHostPort is a tiny wrapper around net.SplitHostPort that returns
// ok=false on error so callers can branch cleanly without a separate
// err dance.
//
// Port 0 answers ok=false, which is right for every caller that wants
// an address to DIAL: there is no listener on port 0, and probing it
// would be probing nothing. A caller that wants the port the operator
// CONFIGURED wants configuredPort instead — the two questions differ
// exactly on this value.
func splitHostPort(addr string) (host string, port int, ok bool) {
	if addr == "" {
		return "", 0, false
	}
	h, p, err := splitHostPortRaw(addr)
	if err != nil || p == 0 {
		return "", 0, false
	}
	return h, p, true
}

// configuredPort is the port an address NAMES, with ok reporting only
// whether the address parsed — so a legal `:0` comes back as 0 rather
// than as "no answer".
//
// config.validatePort accepts 0: it is the documented
// OS-picks-an-ephemeral-port mode every `:0` test fixture uses. But
// splitHostPort folds it in with a parse failure, and both Deps
// assemblies seed the DEFAULTS (7788 / 7789) and overwrite them only
// when splitHostPort says ok. So an install on `listenAddress: ":0"`
// was graded on 7788 and 7789 — ports it does not use, which are
// usually free, so the checks passed about listeners this bridge does
// not have, and a re-init aborted if something else held 7789.
// checkPort already has the honest answer for 0 ("no port set", warn,
// non-blocking); it simply never received it.
//
// Every spelling of zero, because validatePort runs Atoi and `"00"` is
// as legal as `"0"` — a text compare against "0" would admit the rest.
func configuredPort(addr string) (port int, ok bool) {
	if addr == "" {
		return 0, false
	}
	_, p, err := splitHostPortRaw(addr)
	if err != nil {
		return 0, false
	}
	return p, true
}

// printReport emits a fixed-width formatted table. Each line is
// [status] name: summary, with hints indented on the next line when
// present. The goal is for the user to paste the output into an issue
// and have enough context to act.
func printReport(w io.Writer, r doctor.Report) {
	fmt.Fprintln(w, "1-bit-bridge preflight:")
	fmt.Fprintln(w)
	for _, c := range r.Checks {
		badge := badgeForStatus(c.Status)
		fmt.Fprintf(w, "  %s %-18s  %s\n", badge, c.Name, c.Summary)
		if c.Hint != "" && c.Status != doctor.OK {
			fmt.Fprintf(w, "    ↳ %s\n", c.Hint)
		}
	}
	fmt.Fprintln(w)
	fmt.Fprintf(w, "  %d ok, %d warn, %d fail\n",
		r.OKCount(), r.WarnCount(), r.FailCount())
}

func badgeForStatus(s doctor.Status) string {
	// On a colour-capable TTY use a glyph + ANSI colour; everywhere
	// else (NO_COLOR, piped, dumb terminal) keep the original
	// fixed-width plaintext badges so existing CI / log scrapers
	// keep parsing. The width matters for column alignment in the
	// printReport %-18s formatter — `colorEnabled() == true` keeps
	// the same visual width by emitting the ANSI escape around a
	// fixed-width plaintext payload.
	if !colorEnabled() {
		switch s {
		case doctor.OK:
			return "[ok]  "
		case doctor.Warn:
			return "[warn]"
		case doctor.Fail:
			return "[FAIL]"
		default:
			return "[?]   "
		}
	}
	switch s {
	case doctor.OK:
		return paint(ansiGreen, "[ok]  ")
	case doctor.Warn:
		return paint(ansiYellow, "[warn]")
	case doctor.Fail:
		return paint(ansiRed, "[FAIL]")
	default:
		return "[?]   "
	}
}

// ensureDoctorClean is a helper consumed by `bridge init` before it
// starts touching the filesystem. Returns the report, and 0 when it has no
// fails, 1 otherwise; printing to the passed writer. Separate from doctorCmd
// so the init path can pre-seed Deps with the values its prompts produced,
// rather than re-reading a config that might not exist yet.
//
// Caller decides the exit action — we just return the code, and the report
// for what the caller prints under it (init's portsThisInitWrites).
//
// Warn does not block — that split is doctor's, not this function's,
// and refusing to initialise a bridge over a lapsed cert would block
// the very run that mints a new one. It is still PRINTED. It was not,
// and the consequence was structural rather than cosmetic: the checks
// whose most important verdicts are warn-only by design — tls-cert's
// not-yet-valid band, tls-cert-sans in full — could be wired into this
// preflight and reach nobody, which is this repo's recorded shape for
// shipping a dead feature with a green suite. A preflight that computes
// a finding and discards it is worse than one that never ran.
//
// Only the warn lines, not the whole table: on a clean host this prints
// nothing at all, so `bridge init`'s first-run output is unchanged
// except on the hosts that have something to say.
func ensureDoctorClean(w io.Writer, d doctor.Deps) (doctor.Report, int) {
	// Background for the same reason as doctorCmd: `bridge init` is a
	// short-lived foreground process, and the per-subprocess deadline
	// inside doctor is what keeps a wedged mount from hanging preflight.
	report := doctor.Run(context.Background(), d)
	if report.HasFail() {
		printReport(w, report)
		return report, 1
	}
	printWarnings(w, report)
	return report, 0
}

// printWarnings emits the warn-level checks in printReport's layout,
// and nothing at all when there are none.
//
// Same badge and hint rendering as the full report on purpose: an
// operator who has seen `bridge doctor` output should not have to learn
// a second format to read the same checks, and the hint is the half
// that says what to do.
func printWarnings(w io.Writer, r doctor.Report) {
	if r.WarnCount() == 0 {
		return
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, "preflight warnings (not blocking — run `bridge doctor` for the full report):")
	for _, c := range r.Checks {
		if c.Status != doctor.Warn {
			continue
		}
		fmt.Fprintf(w, "  %s %-18s  %s\n", badgeForStatus(c.Status), c.Name, c.Summary)
		if c.Hint != "" {
			fmt.Fprintf(w, "    ↳ %s\n", c.Hint)
		}
	}
}

// adminDoctorRunner returns the closure admin.Deps.DoctorRun is wired
// with, so the console runs the SAME checks as `bridge doctor` from the
// SAME Deps assembly. Duplicating buildDoctorDeps in internal/admin would
// give the two surfaces separate notions of what to check, and the one
// that drifts is the one nobody runs from a shell.
//
// ownedPorts are the ports THIS process bound. Passing them lets the
// port checks be answered from knowledge instead of deduced from a bind
// probe — which is not merely faster: in-process the probe can only
// fail, because the port really is in use, by us.
//
// checklist is the player checklist from the serving process's source
// (checklistDoctorChecks), the lines the dashboard shows; nil adds none.
//
// Its player-dac line checks the serving process itself, which is the
// bridge, over hostTrees (servingDACHost); serve hands adminDoctorRunnerFor
// the binding its player started with too. Its log-file-size line reads this
// process's host (hostLogs).
func adminDoctorRunner(cfgPath string, ownedPorts []int, checklist func(context.Context) []doctor.Check) func(context.Context) *admin.DoctorReport {
	return adminDoctorRunnerFor(cfgPath, ownedPorts, checklist, servingDACHost(hostTrees, nil), hostLogs())
}

// adminDoctorRunnerFor is adminDoctorRunner with the hosts two of its lines
// read: the player-dac line's (servingDACHost), the serving process's
// credentials and the binding its player started with, which the line tells
// the config's apart from; and logs, the log-file-size line's (hostLogs in
// production, a test's own elsewhere), on which that line grades the file
// whose path the console's export is wired with (consoleLogPath), which the
// export offers the serving process when present, as the console's doctor,
// which this sets (doctorLogs' console), and never the install check's: a
// process run in the foreground writes no log file, so that file may be an
// earlier launch's.
func adminDoctorRunnerFor(cfgPath string, ownedPorts []int, checklist func(context.Context) []doctor.Check, dacHost dacAccessHost, logs logsHost) func(context.Context) *admin.DoctorReport {
	return adminDoctorRunnerWith(cfgPath, ownedPorts, checklist, dacHost, logs, doctor.NewRootProbes())
}

// adminDoctorRunnerForServing is adminDoctorRunnerFor with the serving
// process's home-network socket and direct-media state, serve's
// (adminDoctorRunnerServing).
func adminDoctorRunnerForServing(cfgPath string, ownedPorts []int, checklist func(context.Context) []doctor.Check, dacHost dacAccessHost, logs logsHost, lan func() (admin.ConsoleLANState, int), dm servingDirectMedia) func(context.Context) *admin.DoctorReport {
	return adminDoctorRunnerServing(cfgPath, ownedPorts, checklist, dacHost, logs, doctor.NewRootProbes(), lan, dm)
}

// adminDoctorRunnerWith is adminDoctorRunnerFor over probes, the runner's
// works on the library roots (backlog B650): made once, with the runner, and
// kept across its runs, whose Deps it rebuilds every time, so a root whose
// mount does not answer holds one goroutine however often the console's
// doctor runs (GET /api/doctor runs on every settings render, unserialised),
// and a later run says it still has not answered rather than asking it again.
// Each run is stopped by its request's context. A test hands it probes whose
// roots it stands in for.
func adminDoctorRunnerWith(cfgPath string, ownedPorts []int, checklist func(context.Context) []doctor.Check, dacHost dacAccessHost, logs logsHost, probes *doctor.RootProbes) func(context.Context) *admin.DoctorReport {
	return adminDoctorRunnerServing(cfgPath, ownedPorts, checklist, dacHost, logs, probes, nil, nil)
}

// adminDoctorRunnerServing is adminDoctorRunnerWith with the serving
// process's home-network socket (backlog B989): lan, when set, is that
// socket's state now and its plan's port, which the console's doctor reports beside what the
// file says now; nil reports nothing of it. dm, when set, is the serving
// process's direct-media line (servingDirectMediaCheck); nil is a reading of
// the console doctor's own, as bridge doctor's.
func adminDoctorRunnerServing(cfgPath string, ownedPorts []int, checklist func(context.Context) []doctor.Check, dacHost dacAccessHost, logs logsHost, probes *doctor.RootProbes, lan func() (admin.ConsoleLANState, int), dm servingDirectMedia) func(context.Context) *admin.DoctorReport {
	return func(ctx context.Context) *admin.DoctorReport {
		d := buildDoctorDepsRun(ctx, cfgPath, "", false, dacHost, doctorLogs{host: logs, console: true}, probes.BeginRun(), dm)
		d.OwnedPorts = ownedPorts
		// The file's facts from what the run's own load set, never a
		// second load, which could wait on a root the run's works bound.
		if lan != nil {
			d.ConsoleLAN = servingConsoleLAN(lan, d)
		}
		// The player checklist from the serving process's own source, the
		// one the dashboard's panel shows, rather than the one-shot outputs
		// builder `bridge doctor` uses: /api/doctor runs on every settings
		// render, and a builder of its own would dial MPD each time.
		d.OutputChecklist = checklist
		rep := doctor.Run(ctx, d)
		out := &admin.DoctorReport{
			Checks: make([]admin.DoctorCheck, 0, len(rep.Checks)),
			OK:     rep.OKCount(),
			Warn:   rep.WarnCount(),
			Fail:   rep.FailCount(),
		}
		for _, c := range rep.Checks {
			out.Checks = append(out.Checks, admin.DoctorCheck{
				Name:    c.Name,
				Status:  string(c.Status),
				Summary: c.Summary,
				Hint:    c.Hint,
			})
		}
		return out
	}
}

// ownedListenPorts returns the TCP ports this serve process binds, for
// doctor.Deps.OwnedPorts.
//
// Derived from the config the running server was started with rather than
// from the listeners themselves: the two agree by construction (runServe
// binds these very addresses and fails to start otherwise), and reaching
// into the live listeners would mean threading them through the admin
// wiring for a diagnostic.
//
// A port that failed to parse is simply omitted — the check then falls
// back to the normal probe path, which is the correct degradation.
func ownedListenPorts(cfg *config.Config) []int {
	if cfg == nil {
		return nil
	}
	var out []int
	for _, addr := range []string{cfg.ListenAddress, cfg.AdminAddress} {
		if _, port, ok := splitHostPort(addr); ok {
			out = append(out, port)
		}
	}
	return out
}
