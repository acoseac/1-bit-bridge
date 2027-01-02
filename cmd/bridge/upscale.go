// `bridge upscale` CLI subcommand: walks the manifest store for
// PCM tracks below the target rate and runs SoX to produce sidecar
// FLACs cached under `upscale.variantsDir` (falling back to
// <dataDir>/transcoded/ when that setting is empty — same resolution
// the serve-side pool uses, via config.UpscaleConfig.EffectiveVariantsDir).
// Records each conversion in `track_variants` so the manifest provider
// can advertise the new variants on the next iOS sync.
//
// Two modes:
//   - default: enqueue every eligible track (or filtered subset
//     via `--filter`), run them through a worker pool, exit.
//   - `--dry-run`: print the candidate list without invoking sox.
//
// Maintenance modes:
//   - `--gc`: symmetric garbage collection. Walks the on-disk
//     variants directory (`upscale.variantsDir` or the default
//     `<dataDir>/transcoded/`) and removes a rendition file no
//     row names, in either layout (forward sweep — orphan file
//     recovery). A foreign file is left. AND
//     walks `track_variants` rows and removes rows whose
//     `sidecar_path` does not exist on disk (reverse sweep — orphan
//     row recovery). The reverse sweep closes the "phantom variant"
//     loop where the bridge advertises a variant in `/v1/manifest`,
//     iOS clients persist the ID, then every play attempt hits
//     `410 Gone` on `/v1/download` because the sidecar was already
//     removed (e.g. by a prior upscale generation pass that
//     replaced v1 with v2 files but didn't migrate the DB rows).
//     See PROJECT CLAUDE.md "DeleteTrack sidecar-cleanup contract".
//
// Feature gate: refuses to run when `cfg.Upscale.Enabled == false`
// — operators must explicitly opt in via bridge.yaml. Sox-on-PATH
// probe runs at startup; missing sox produces a friendly error
// with install hints per OS.

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/albumgain"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/formatgate"
	bridgefs "github.com/acoseac/1-bit-bridge/internal/fs"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/integrity"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/transcode"
)

// gcInterruptedMessage is the stderr line printed when an upscale GC
// pass is cancelled via ctx (Ctrl+C, parent shutdown). Three call sites
// — forward sweep, reverse sweep, and the per-row inner loop.
const gcInterruptedMessage = "GC interrupted"

// transcodeBootstrapResult bundles the prepared state shared by the
// `upscale` and `optimize` CLI subcommands: validated quality preset,
// loaded config, opened manifest store, output directory, and the
// bridgefs resolver. Caller is responsible for `store.Close()` via
// defer.
type transcodeBootstrapResult struct {
	cfg       *config.Config
	store     *manifest.Store
	quality   transcode.Quality
	outputDir string
	resolver  *bridgefs.Resolver
	// tempDir is `upscale.tempDir` — where a DSD render's scratch and a PCM
	// job's -G file live, and what `--gc` purges the first's leftovers from.
	tempDir string
	// library is where the library lies, which `--gc` asks before it
	// removes anything, and libraryNow where the settings, read again, say it
	// lies by then, which it asks right before its first unlink. Both are
	// libraryLayoutIn's.
	library    integrity.LibraryLayout
	libraryNow func() (integrity.LibraryLayout, error)
}

// libraryLayoutOf is where cfg says the library lies.
func libraryLayoutOf(cfg *config.Config) integrity.LibraryLayout {
	return integrity.LibraryLayout{Roots: cfg.LibraryRoots, DataDir: cfg.DataDir}
}

// libraryLayoutIn is libraryLayoutOf with, beside the roots cfg has in effect,
// the ones the settings file at path names itself, each made absolute as the
// loader makes it. BRIDGE_LIBRARY_ROOTS replaces the file's list each time the
// settings load, and a folder the running console adds is served at once and
// written into the file: with the variable set, the file alone names it.
//
// raw is what that file held and err what reading it met. The commands pass
// what loadCLIConfigFile answers, cfg loaded from raw, or nil beside an error.
// sweepLibraryLayout passes an empty cfg, for the file's own folders alone, and
// what its file holds by then, which nothing has loaded: only the list of
// folders is asked for, so it is decoded and not validated. An empty file, or
// one of comments alone, is an error, as it is to the loader, which stops a
// command before it comes here; for the sweep it would hide every root that
// only the file named (backlog B1669).
func libraryLayoutIn(cfg *config.Config, path string, raw []byte, err error) (integrity.LibraryLayout, error) {
	if err != nil {
		return integrity.LibraryLayout{}, err
	}
	layout, file := libraryLayoutOf(cfg), config.Config{}
	if err := config.DecodeFile(raw, &file); err != nil {
		return integrity.LibraryLayout{}, config.ValueFreeYAMLError(err)
	}
	abs, err := filepath.Abs(path)
	for i, root := range file.LibraryRoots {
		file.LibraryRoots[i] = config.ResolvePath(filepath.Dir(abs), root)
	}
	layout.Roots = append(file.LibraryRoots, layout.Roots...)
	return layout, err
}

// sweepLibraryLayout is libraryLayoutIn for serve's orphan sweep, made anew at
// each of its questions: live gives the settings in effect, name is the
// settings' name as serve was given it, boot the file its boot read was of, and
// read what reads a file (config.ReadConfigBytes).
//
// It reads the boot's file, not the one name opens by now, which may leave out
// a folder that the boot's alone names, and resolves name after that read, so
// one look also finds a link repointed during it. A name whose file is gone
// resolves too (config.ResolveFile), so that file is then looked for. live is
// asked last, because the console writes a folder it adds into the file before
// it publishes the settings: one published by then is in the answer, whatever
// the bytes read before it hold.
//
// Every error says what to do, which is never a restart alone: the next bridge
// knows nothing of a folder that the new file leaves out. The folders that can
// be told come with it, the file's where it decodes, so that an overlap with
// one of them is named whatever else is wrong. A boot that could not resolve
// name cannot say which file it read, and the console refuses every save then
// (config.BootUnresolvedError): the file name opens is read for the overlap it
// may show, and the answer is an error all the same.
func sweepLibraryLayout(live func() *config.Config, name string, boot config.BootFile, read func(string) ([]byte, error)) (integrity.LibraryLayout, error) {
	file, known := boot.File()
	if !known {
		file = name
	}
	raw, err := read(file)
	now, nameErr := config.ResolveFile(name)
	info, statErr := os.Stat(now)
	layout, fileErr := libraryLayoutIn(&config.Config{}, name, raw, err)
	switch {
	case err != nil:
		fileErr = fmt.Errorf("the settings file cannot be read (%w): make it readable", err)
	case fileErr != nil:
		fileErr = fmt.Errorf("the settings file is not valid (%w): mend what it holds", fileErr)
	}
	const before = "names every folder that holds recordings of yours before you restart the bridge"
	switch {
	case !known:
		err = fmt.Errorf("this bridge could not tell which file the settings name %q opened when it started: "+
			"make sure the file it opens now %s", name, before)
		if fileErr != nil {
			err = fmt.Errorf("%w; and %w", err, fileErr)
		}
	case nameErr == nil && now != file:
		err = fmt.Errorf("the settings name %q now opens another file than the one this bridge started with, or none: "+
			"point it back, or make sure the new file %s", name, before)
	case fileErr != nil:
		err = fileErr
	case nameErr != nil:
		err = fmt.Errorf("the settings name %q no longer leads to the file this bridge started with (%w): "+
			"point it back, or make sure the new file %s", name, nameErr, before)
	case statErr != nil || fsutil.NotAFile(info.Mode()) != "":
		err = fmt.Errorf("the settings file %q is gone: put it back", file)
	}
	cfg := live()
	layout.Roots, layout.DataDir = append(layout.Roots, cfg.LibraryRoots...), cfg.DataDir
	return layout, err
}

// parseTranscodeArgs parses a transcode-family command's flags and applies the
// positional guard, then the one on --gc with --dry-run, returning false when
// the caller should exit 2.
//
// The two steps live together because they are one step: every command that
// owns a --filter must run the guard IMMEDIATELY after Parse, before it can
// read the flag and act on an empty scope. Two adjacent lines is two chances
// for the next command to copy only the first — which is exactly how these
// four came to be missing the guard `enrichment retry` already had.
func parseTranscodeArgs(fs *flag.FlagSet, cmd string, args []string, stderr io.Writer) bool {
	if err := fs.Parse(args); err != nil {
		return false
	}
	return !refuseFilterPositional(fs, cmd, stderr) && !refuseGCDryRun(fs, cmd, stderr)
}

// refuseGCDryRun says whether fs was given both --gc and --dry-run, refusing the
// pair on stderr. --gc has no preview, and each of the four commands takes it
// before it reads --dry-run, so the pair removed what its operator had asked
// only to see (backlog B1872). It reads the values parsed, so --dry-run=false is
// no conflict, and a command that does not define both flags has none.
func refuseGCDryRun(fs *flag.FlagSet, cmd string, stderr io.Writer) bool {
	for _, name := range []string{"gc", "dry-run"} {
		if f := fs.Lookup(name); f == nil || f.Value.String() != "true" {
			return false
		}
	}
	fmt.Fprintf(stderr, "%s: --gc and --dry-run cannot be used together: --gc has no preview. Nothing was removed.\n", cmd)
	return true
}

// refuseFilterPositional is the fs.NArg() guard for the four transcode-family
// commands whose scope flag is `--filter` and whose EMPTY scope means the
// whole library.
//
// flag.Parse stops at the first non-flag argument, so `bridge render "Kind of
// Blue"` — the form an operator reaches for, and the form each command's own
// docblock all but invites by showing `--filter "Kind of Blue"` a line or two
// above — parses cleanly with --filter still empty. The run then covers every
// eligible track: hours of ffmpeg+2xsox per DSD track, GBs of sidecars, and
// one indexed_at delta row per track to every paired device, with no
// confirmation prompt and nothing on stdout before it starts but
// "Found N candidate track(s)".
//
// PR #856 added exactly this guard to `enrichment retry`; the four --filter
// commands were not swept. TestFilterCommandsRefuseAPositionalScope keeps the
// class closed.
func refuseFilterPositional(fs *flag.FlagSet, cmd string, stderr io.Writer) bool {
	return refusePositionalScope(fs, cmd, "filter", stderr)
}

// refusePositionalScope is refuseFilterPositional generalised over the name of
// the scope flag, because `--filter` was never the whole family.
//
// The same shape reaches `bridge duplicates` and `bridge enrichment misses`,
// whose scope flag is `--path` and whose empty scope is likewise the whole
// library: `bridge duplicates "Miles Davis"` parses with --path empty, and
// StreamTrackDupeRefsUnderPrefix on an empty prefix runs with no WHERE clause
// at all — a full-table stream over a 50k-track library, presented as the
// scoped answer the operator asked for. Read-only, so the cost is a wrong
// answer and wasted I/O rather than data loss, which is why these two were
// still unswept after #856 and #882 each closed a neighbour.
func refusePositionalScope(fs *flag.FlagSet, cmd, scopeFlag string, stderr io.Writer) bool {
	if fs.NArg() == 0 {
		return false
	}
	fmt.Fprintf(stderr, "%s: unexpected argument %q\n", cmd, fs.Arg(0))
	fmt.Fprintln(stderr, "  A scope is given with the flag, not positionally:")
	fmt.Fprintf(stderr, "    bridge %s --%s %q\n", cmd, scopeFlag, fs.Arg(0))
	fmt.Fprintf(stderr, "  Without --%s the run covers the WHOLE library, so this is refused\n", scopeFlag)
	fmt.Fprintln(stderr, "  rather than silently widened.")
	return true
}

// bootstrapTranscodeCmd runs the shared CLI scaffolding both
// `upscaleCmd` and `optimizeCmd` need: config load + upscale feature
// gate + sox precheck (gated on `gcMode`) + quality validation +
// manifest store open + outputDir resolve + bridgefs resolver
// construction. Returns the populated result + 0 on success, or
// `(nil, exitCode)` on any failure (caller `return exitCode`s).
//
// `gcMode == true` skips the sox precheck — GC sweeps only consult
// the DB and the filesystem, no sox required. cmd names the command in a
// refusal of its data dir (refuseDataDirAway).
func bootstrapTranscodeCmd(ctx context.Context, stderr io.Writer, cmd, configPath, qualityFlag string, gcMode bool) (*transcodeBootstrapResult, int) {
	// loadCLIConfigFile, not config.Load — see tokenDataDir for the
	// same fix. This tail is shared by `bridge upscale` and
	// `bridge optimize`, so both were unusable without an explicit
	// --config.
	cfg, cfgPath, raw, err := loadCLIConfigFile(configPath)
	library, err := libraryLayoutIn(cfg, cfgPath, raw, err)
	if err != nil {
		fmt.Fprintf(stderr, "config load: %v\n", err)
		return nil, 2
	}
	// Before the store's open, which would make the data dir and an empty
	// database where its volume is not mounted (backlog B727).
	if refuseDataDirAway(cmd, cfgPath, cfg.DataDir, stderr) {
		return nil, 1
	}

	// Feature flag gate. Disabled bridges refuse to run the CLI
	// even if all the inputs are valid — operators must consciously
	// opt in.
	if !cfg.Upscale.Enabled {
		fmt.Fprint(stderr, "Transcoding is disabled in bridge.yaml.\n"+
			"Set `upscale.enabled: true` and restart `bridge serve`, then re-run this command.\n")
		return nil, 2
	}

	// SoX-on-PATH + FLAC probe. The pure-function part of the feature
	// (manifest queries, GC) doesn't need sox, so we defer this check
	// until just before a conversion would actually fire.
	if !gcMode && !soxCLIReady(ctx, stderr, "the upscaler needs for its internal pipeline") {
		return nil, 1
	}

	q := transcode.Quality(qualityFlag)
	switch q {
	case transcode.QualityVeryHigh, transcode.QualityHigh, transcode.QualityMedium:
	default:
		fmt.Fprintf(stderr, "invalid --quality %q (want very-high|high|medium)\n", qualityFlag)
		return nil, 2
	}

	store, err := manifest.OpenStore(manifest.DefaultDBPath(cfg.DataDir))
	if err != nil {
		fmt.Fprintf(stderr, "open manifest store: %v\n", err)
		return nil, 1
	}
	// Build a Resolver from the config roots. Same routing engine
	// the api uses for /v1/list / /v1/download — handles
	// single-root (rootless paths) AND multi-root (basename-
	// prefixed paths) uniformly. Pre-fix, the CLI had its own
	// hand-rolled basename-stripping helper that silently returned
	// "" for every track in single-root layouts (CodeRabbit
	// second-pass on PR #108).
	return &transcodeBootstrapResult{
		cfg:     cfg,
		store:   store,
		quality: q,
		// Honor `upscale.variantsDir` so the CLI writes sidecars to the
		// SAME location the serve-side pool uses (e.g. a relocated /
		// network-mounted variants dir on a host whose data disk is too
		// small for the full variant set). EffectiveVariantsDir falls
		// through to `<dataDir>/transcoded/` when the field is unset, so
		// installs without the setting are byte-for-byte unchanged. The
		// `--gc` walker shares this outputDir too, so cleanup stays
		// consistent with where conversions actually land.
		outputDir: cfg.Upscale.EffectiveVariantsDir(cfg.DataDir),
		resolver:  bridgefs.New(cfg.LibraryRoots).WithDataDir(fsutil.DataDir{Dir: cfg.DataDir}),
		tempDir:   cfg.Upscale.TempDir,
		library:   library,
		libraryNow: func() (integrity.LibraryLayout, error) {
			return libraryLayoutIn(loadCLIConfigFile(cfgPath))
		},
	}, 0
}

func upscaleCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("upscale", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", configFlagUsage)
	targetRate := fs.String("target-rate", "auto", "output sample rate in Hz, or 'auto' (44.1-family→176400, 48-family→192000)")
	targetBits := fs.Int("target-bits", 24, "output bit depth (16/24/32)")
	quality := fs.String("quality", "very-high", "SoX resampler preset (very-high|high|medium)")
	workers := fs.Int("workers", 0, "concurrent sox processes; 0 = min(NumCPU-1, 4)")
	filter := fs.String("filter", "", "case-sensitive substring filter on track path (empty = all)")
	dryRun := fs.Bool("dry-run", false, "list candidates without converting")
	force := fs.Bool("force", false, "re-convert even if a fresh sidecar already exists")
	gc := fs.Bool("gc", false, "remove orphan rendition files (either layout, no DB row) and leave every other file, AND remove orphan DB rows (rows with no on-disk sidecar); skips conversion. Refuses, whatever the other flags, while a library folder and the variants directory overlap.")
	allowEmpty := fs.Bool("allow-empty", false, "with --gc: proceed even when no variant row references any sidecar (the library really was emptied); refused by default, because an empty catalog makes every rendition on disk look like an orphan")
	allowMassDelete := fs.Bool("allow-mass-delete", false, gcAllowMassDeleteUsage)
	allowMassOrphans := fs.Bool("allow-mass-orphans", false, "with --gc: unlink sidecar files no row references even when there are more of them than the catalog has rows in total (the files really are junk); refused by default, because that shape is a catalog that lost its index, and an unlinked rendition cannot be re-derived from disk")
	allowPartialWalk := fs.Bool("allow-partial-walk", false, gcAllowPartialWalkUsage)
	if !parseTranscodeArgs(fs, "upscale", args, stderr) {
		return 2
	}
	if *targetBits != 16 && *targetBits != 24 && *targetBits != 32 {
		fmt.Fprintf(stderr, "invalid --target-bits %d (want 16/24/32)\n", *targetBits)
		return 2
	}

	r, exitCode := bootstrapTranscodeCmd(ctx, stderr, "upscale", *configPath, *quality, *gc)
	if r == nil {
		return exitCode
	}
	defer r.store.Close()

	if *gc {
		return runGC(ctx, stdout, stderr, r.store, r.outputDir, r.tempDir, gcOptions{
			allowEmpty:       *allowEmpty,
			allowMassDelete:  *allowMassDelete,
			allowMassOrphans: *allowMassOrphans,
			allowPartialWalk: *allowPartialWalk,
			maxDeletePercent: r.cfg.VariantSweepMaxDeletePercent(),
			library:          r.library,
			libraryNow:       r.libraryNow,
		})
	}
	return runUpscaleBatch(ctx, stdout, stderr, r.store, r.cfg, r.resolver, runUpscaleParams{
		targetRateFlag: *targetRate,
		targetBits:     *targetBits,
		quality:        r.quality,
		workers:        effectiveWorkerCount(*workers),
		filter:         *filter,
		dryRun:         *dryRun,
		force:          *force,
		outputDir:      r.outputDir,
		tempDir:        r.tempDir,
	})
}

type runUpscaleParams struct {
	targetRateFlag string
	targetBits     int
	quality        transcode.Quality
	workers        int
	filter         string
	dryRun         bool
	force          bool
	outputDir      string

	// canDecode is this run's transcode.DecodeCheck, which refuses the
	// sources this host cannot decode, through sox or through ffmpeg. It
	// belongs to the run's walk and its goroutine: runUpscaleBatch makes it,
	// over ONE probe of sox (the CLI is a one-shot process, so a TTL cache
	// would buy nothing), and cliAlbumMateSpec drops it. Nil refuses nothing.
	canDecode func(path string) bool

	// Kind discriminates upscale (zero-value / JobKindUpscale,
	// legacy CLI behavior) from optimize (CarPlay-targeted
	// downsample) and pcm (the faithful DSD → PCM rendition).
	// Drives the classifier's eligibility predicate + target-rate
	// resolution + JobSpec.Kind. For optimize and pcm, the global
	// targetRateFlag is ignored (each track's family dictates the
	// target) and targetBits is uniform — 16 for optimize (the
	// CarPlay floor), 24 for pcm.
	kind transcode.JobKind

	// dsdCaps is this run's DSD-render capability, probed ONCE per run
	// like sox (a one-shot process gains nothing from the 30 s TTL
	// the server-side snapshot carries). The ZERO VALUE refuses every
	// DSD source, which is exactly what `bridge upscale` and a
	// `bridge optimize` on a bridge without the feature did before the
	// renditions existed — so those two commands are unchanged unless
	// the operator turned dsdRender on AND ffmpeg can decode.
	dsdCaps transcode.DSDRenderCaps

	// tempDir is upscale.tempDir — where a DSD render stages its Stage A
	// scratch, and sox keeps a PCM job's -G file, an upscale's included.
	// Empty means the OS temp dir. Carried on every spec, so every command
	// passes it and the CLI stages where the server does.
	tempDir string
}

// upscaleCandidate carries the resolved JobSpec plus the
// resumability decision for one track. `needsRun = false` is the
// "already up-to-date sidecar" path; `skipNote` is the human-readable
// reason rendered in dry-run mode.
type upscaleCandidate struct {
	spec     transcode.JobSpec
	needsRun bool
	skipNote string
}

// upscaleSkipCounters tallies the per-track filter outcomes during
// candidate classification. Surfaced verbatim by reportUpscaleSummary.
type upscaleSkipCounters struct {
	notPCM          int
	sourceMissing   int
	alreadyAtTarget int
	// changedSinceScan counts files that changed on disk after the scan
	// that wrote their row: listed as candidates that need no run, since a
	// render would record a version that no longer exists
	// (rendition_stamp.go).
	changedSinceScan int
}

// resolveCLITargetForKind picks the per-track (targetRate, targetBits)
// for the CLI batch path based on `p.kind`. Returns:
//
//	(target, bits, skip=false, 0)     → enqueue this track
//	(0,      0,    skip=true,  0)     → silent skip; counter already
//	                                     bumped by this function
//	(0,      0,    -,          2)     → fatal CLI error; caller returns
//
// Split out of `classifyUpscaleTrack` so the kind branch doesn't
// push the parent function's cognitive complexity over the repo
// gate. SonarCloud go:S3776 enforcer caught the unconsolidated form
// at complexity 19; this helper extraction drops the parent to ~13.
func resolveCLITargetForKind(
	stderr io.Writer,
	t manifest.Track,
	p runUpscaleParams,
	sourceRateHz int,
	counters *upscaleSkipCounters,
) (target, bits int, skip bool, exitCode int) {
	if p.kind == transcode.JobKindPCMRender {
		// DSD-only, and its own family map: 44.1-family → 176400,
		// 48-family → 192000. An off-family rate resolves to 0 —
		// a header we do not trust — and is skipped, not an error.
		r := transcode.TargetRateForPCMRender(sourceRateHz)
		if r <= 0 {
			counters.alreadyAtTarget++
			return 0, 0, true, 0
		}
		return r, 24, false, 0
	}
	if p.kind == transcode.JobKindOptimize {
		sourceBits := 0
		if t.BitsPerSample != nil {
			sourceBits = *t.BitsPerSample
		}
		// A DSD source under caps takes the compact tier at its family
		// rate; the CarPlay floor that gates a PCM source has no meaning
		// for a 1-bit stream, which is why OptimizeEligibleFor is the
		// composite gate rather than OptimizeEligible alone.
		if t.IsDSD != nil && *t.IsDSD {
			// No rate guard: TargetRateForOptimize is total — it falls
			// back to 48000 rather than returning 0 — and an off-family
			// DSD rate was already refused upstream by
			// DSDRenderEligible. A `<= 0` check here would guard a value
			// the function cannot produce (Gemini on PR #865). The pcm
			// arm above is the asymmetric case and keeps its check,
			// because TargetRateForPCMRender genuinely CAN return 0.
			return transcode.TargetRateForOptimize(sourceRateHz), 16, false, 0
		}
		if !transcode.OptimizeEligible(t.Path, t.Codec, sourceRateHz, sourceBits) {
			counters.alreadyAtTarget++
			return 0, 0, true, 0
		}
		r, err := transcode.ResolveTargetRateForOptimize(sourceRateHz)
		if err != nil {
			fmt.Fprintf(stderr, "%s: %v\n", t.Path, err)
			return 0, 0, false, 2
		}
		// `OptimizeEligible` above is the authoritative gate; the
		// resolver always returns a real target now (does NOT
		// re-evaluate "is source at the floor" — a 44.1/24 candidate
		// flows through). Don't reintroduce a `r == 0` skip here.
		return r, 16, false, 0
	}
	r, err := transcode.ResolveTargetRate(p.targetRateFlag, sourceRateHz)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", t.Path, err)
		return 0, 0, false, 2
	}
	if r == 0 {
		counters.alreadyAtTarget++
		return 0, 0, true, 0
	}
	return r, p.targetBits, false, 0
}

// classifyUpscaleTrack evaluates one manifest track against the run
// params and returns either (a) an `upscaleCandidate` for the worker
// pool / dry-run output, (b) a non-nil exitCode for a fatal CLI error
// (e.g. ResolveTargetRate refused the flag), or (c) bumps one of the
// `upscaleSkipCounters` and returns `(nil, 0)` for a silent skip.
//
// Split out of runUpscaleBatch so the inner filter loop reads as a
// linear dispatch rather than an 80-line nested-control block (the
// pre-refactor body tripped SonarCloud go:S3776 with cognitive
// complexity 81).
func classifyUpscaleTrack(
	ctx context.Context,
	stderr io.Writer,
	store *manifest.Store,
	resolver *bridgefs.Resolver,
	t manifest.Track,
	p runUpscaleParams,
	counters *upscaleSkipCounters,
) (*upscaleCandidate, int) {
	if !matchesFilter(t.Path, p.filter) {
		return nil, 0
	}
	trackIsDSD, rejected := classifyDSDShape(t, p, counters)
	if rejected {
		return nil, 0
	}
	// Lossy sources are never upscaled OR optimized (PROTOCOL.md
	// documents the gate as "PCM"; upscaling decoded lossy audio adds
	// no fidelity). Mirrors Coordinator.Submit / EnqueueOne via the
	// shared manifest.IsLossyCodec. Gating here (vs relying on
	// OptimizeEligible below for kind=optimize) also counts lossy
	// under the accurate `notPCM` bucket instead of alreadyAtTarget.
	if manifest.IsLossyCodec(t.Codec) {
		counters.notPCM++
		return nil, 0
	}
	// A WavPack or Monkey's Audio file is never a rendition's source, of
	// any kind (backlog B489): the bridge serves those as they are and
	// decodes nothing of theirs. The server-side gates ask the same
	// predicate; counted under notPCM, the bucket for "this pipeline does
	// not take it". A WavPack DSD file never reaches it: the DSD shape's
	// arms above refuse it, since no rendition gate names its codec.
	if formatgate.Gated(t.Path) {
		counters.notPCM++
		return nil, 0
	}
	// Refuse what this host cannot decode, through sox or through ffmpeg,
	// with the check the server-side gates ask (Coordinator's walks,
	// EnqueueOne, the auto-optimize sweeper).
	// ALAC is the case that matters: lossless, so IsLossyCodec lets it
	// through, and it carries real PCM geometry since PR #440 — so without
	// this it reached a sox with no MP4 demuxer and failed per file.
	// Counted under notPCM: the accurate bucket for "this pipeline cannot
	// take it", the same one DSD and lossy use.
	// A DSD source skips this: classifyDSDShape above has settled it by
	// the run's dsdCaps, which carry ffmpeg's DSD decoders. The route
	// itself is decided (and fail-closed) inside transcode.Run; this
	// check is layering for the PCM path, not the verdict.
	if !trackIsDSD && p.canDecode != nil && !p.canDecode(t.Path) {
		counters.notPCM++
		return nil, 0
	}
	if t.SampleRate == nil || *t.SampleRate <= 0 {
		// No usable rate metadata → can't decide a target; skip
		// silently. The scanner sets this for every PCM file it
		// parses successfully; absence (nil) usually means the
		// extractor failed to identify the format. A non-nil but
		// non-positive rate (0 / negative) is a corrupt or bogus tag:
		// without this guard it reaches OptimizeEligible (which returns
		// true for a PCM source with bits > 16 regardless of rate) and
		// then ResolveTargetRateForOptimize(0), whose "rate must be
		// positive" error propagates exitCode 2 up through
		// runUpscaleBatch and ABORTS the whole optimize run — where
		// every other per-track anomaly is a graceful skip + counter.
		counters.notPCM++
		return nil, 0
	}
	sourceRateHz := int(*t.SampleRate)
	srcBits := 0 // display-only (worker grid signal chain); nil → 0 (unknown)
	if t.BitsPerSample != nil {
		srcBits = *t.BitsPerSample
	}
	target, targetBitsForJob, skip, exitCode := resolveCLITargetForKind(stderr, t, p, sourceRateHz, counters)
	if exitCode != 0 || skip {
		return nil, exitCode
	}
	// Find the absolute path via the canonical resolver —
	// handles single-root (rootless paths) and multi-root
	// (basename-prefixed paths) uniformly. A resolution
	// error here means the manifest row points at a path
	// that's no longer routable (root removed at runtime,
	// renamed off-disk, etc.); treat as missing-source.
	absPath, resolveErr := resolver.Resolve(t.Path)
	if resolveErr != nil {
		counters.sourceMissing++
		return nil, 0
	}
	info, statErr := os.Stat(absPath)
	if statErr != nil {
		counters.sourceMissing++
		return nil, 0
	}
	// The version the rendition records is the ROW's, as every writer's is
	// (rendition_stamp.go): the serve path compares it with the file on
	// disk, and the auto-optimize sweep and the album gain with the row.
	spec := transcode.JobSpec{
		SourceAbsPath:    absPath,
		SourceLibraryRel: t.Path,
		SourceMTimeNS:    t.ModTime.UnixNano(),
		SourceSize:       t.Size,
		SourceSampleRate: sourceRateHz,
		SourceBits:       srcBits,
		TargetSampleRate: target,
		TargetBits:       targetBitsForJob,
		Quality:          p.quality,
		OutputDir:        p.outputDir,
		Kind:             p.kind, // zero-value preserves upscale for legacy callers
		TempDir:          p.tempDir,
	}
	if t.Channels != nil {
		spec.SourceChannels = *t.Channels
	}
	if t.Duration != nil {
		spec.SourceDurationSec = *t.Duration
	}
	if trackIsDSD {
		applyDSDSpecFacts(&spec, t)
	}
	// A file that changed after its last scan is not rendered, `--force`
	// or not: whichever version the rendition recorded, the serve path or
	// the auto-optimize sweep would call it stale. It stays a candidate
	// that needs no run, so the dry run lists it, and so the album gain,
	// which measures an album-mate through this function, still measures
	// it (cliAlbumMateSpec takes the spec whatever needsRun says).
	if !transcode.SourceIsAtRow(info, spec.SourceMTimeNS, spec.SourceSize) {
		counters.changedSinceScan++
		return &upscaleCandidate{spec: spec, skipNote: "changed on disk since the last scan"}, 0
	}
	needsRun, skipNote := upscaleResumeDecision(ctx, store, t.Path, spec, p.force)
	return &upscaleCandidate{spec: spec, needsRun: needsRun, skipNote: skipNote}, 0
}

// upscaleResumeDecision implements the `--force`-aware resumability
// check: if a fresh sidecar already covers this (source, variant) at
// the same source mtime + size, return needsRun=false with a
// dry-run-suitable reason string.
func upscaleResumeDecision(ctx context.Context, store *manifest.Store, trackPath string, spec transcode.JobSpec, force bool) (bool, string) {
	if force {
		return true, ""
	}
	existing, _ := store.GetVariant(ctx, trackPath, spec.VariantID())
	if existing == nil {
		return true, ""
	}
	if existing.SourceMTimeNS != spec.SourceMTimeNS || existing.SourceSize != spec.SourceSize {
		return true, ""
	}
	if _, err := os.Stat(existing.SidecarPath); err != nil {
		return true, ""
	}
	return false, "already up-to-date"
}

// reportUpscaleSummary prints the pre-conversion candidate /
// already-at-target / not-PCM / source-missing counters. Pulled out
// of runUpscaleBatch as the second of the cognitive-complexity
// refactor's helpers — pure I/O over the tally values.
// The `kind` parameter is REQUIRED, not defaulted, and there is
// deliberately no kind-blind wrapper: the first version of this had one
// that hardcoded JobKindUpscale, the single call site kept calling it,
// and `bridge render` went on reporting skipped PCM sources as "non-PCM"
// while the helper's own test passed — the helper was tested, the
// composition never was (CodeRabbit on PR #865). A required parameter
// makes that a compile error instead of a silent wrong word.
func reportUpscaleSummary(stdout io.Writer, totalCandidates, toRun int, counters upscaleSkipCounters, kind transcode.JobKind) {
	fmt.Fprintf(stdout, "Found %d candidate track(s); %d need conversion.\n", totalCandidates, toRun)
	if counters.alreadyAtTarget > 0 {
		fmt.Fprintf(stdout, "Skipped %d track(s) already at or above target rate.\n", counters.alreadyAtTarget)
	}
	if counters.notPCM > 0 {
		shape := "non-PCM"
		if kind == transcode.JobKindPCMRender {
			shape = "non-DSD"
		}
		fmt.Fprintf(stdout, "Skipped %d %s or unparseable track(s).\n", counters.notPCM, shape)
	}
	if counters.sourceMissing > 0 {
		fmt.Fprintf(stdout, "Skipped %d track(s) with missing source files (run `bridge scan` to reconcile).\n", counters.sourceMissing)
	}
	if counters.changedSinceScan > 0 {
		fmt.Fprintf(stdout, "Skipped %d track(s) that changed on disk since the last scan (run `bridge scan`, then this again).\n", counters.changedSinceScan)
	}
}

// printUpscaleDryRun emits the per-candidate "WILL CONVERT" / "SKIP"
// table the operator sees with `--dry-run`. Pure I/O; no side effects
// beyond stdout.
func printUpscaleDryRun(stdout io.Writer, candidates []upscaleCandidate) {
	for _, c := range candidates {
		tag := "WILL CONVERT"
		if !c.needsRun {
			tag = "SKIP (" + c.skipNote + ")"
		}
		fmt.Fprintf(stdout, "  %s  %s → %d/%d FLAC\n", tag, c.spec.SourceLibraryRel, c.spec.TargetBits, c.spec.TargetSampleRate)
	}
}

// runInRoom runs one conversion once room has granted it its room on the
// disk, as serve's pool does: it waits while the conversions beside it hold
// what it needs, and a refusal is its error, as a failed run's is.
func runInRoom(ctx context.Context, room *transcode.DiskRoom, spec transcode.JobSpec) (transcode.RunResult, error) {
	release, err := room.Take(ctx, spec, nil)
	if err != nil {
		return transcode.RunResult{}, err
	}
	defer release()
	return transcode.Run(ctx, spec)
}

// runUpscaleWorker is the body of one sox / DB-upsert goroutine
// spawned by runUpscaleBatch. Drains `jobsCh`, runs sox, persists the
// resulting `track_variants` row, bumps the success / failure
// counters. Cancellation noise (SIGINT) is suppressed so a Ctrl-C run
// doesn't emit one FAIL line per in-flight worker.
func runUpscaleWorker(
	ctx context.Context,
	stderr io.Writer,
	store *manifest.Store,
	room *transcode.DiskRoom,
	jobsCh <-chan upscaleCandidate,
	doneCount, failCount *uint64,
) {
	for c := range jobsCh {
		if !c.needsRun {
			continue
		}
		// Cooperative cancel check before spending sox CPU.
		// exec.CommandContext below is the harder gate
		// (kills an in-flight process), but checking here
		// avoids spawning a sox we'll immediately kill.
		if ctx.Err() != nil {
			return
		}
		// The guard on the variants directory rides the job as the pool
		// would have set it, whoever built the spec (backlog B727).
		if c.spec.OutputGuard == nil {
			c.spec.OutputGuard = renditionOutputGuard{store: store}
		}
		res, err := runInRoom(ctx, room, c.spec)
		if err != nil {
			if ctx.Err() == nil {
				atomic.AddUint64(failCount, 1)
				fmt.Fprintf(stderr, "FAIL %s: %v\n", c.spec.SourceLibraryRel, err)
			}
			continue
		}
		row := manifest.VariantRow{
			SourcePath:    c.spec.SourceLibraryRel,
			VariantID:     c.spec.VariantID(),
			SidecarPath:   c.spec.SidecarPath(),
			Format:        "flac",
			SampleRate:    c.spec.TargetSampleRate,
			BitsPerSample: c.spec.TargetBits,
			SizeBytes:     res.SizeBytes,
			SourceMTimeNS: c.spec.SourceMTimeNS,
			SourceSize:    c.spec.SourceSize,
			SoxSettings:   res.Settings,
			// The DSD-rendition gain facts (nil for every PCM job) — the
			// same two the serve-side pool persists, so a CLI-rendered
			// rendition serves `appliedGainDB` like one the pool made.
			AppliedGainDB: res.AppliedGainDB,
			TruePeakDBTP:  res.TruePeakDBTP,
			PeakProfile:   res.PeakProfile,
			CreatedAt:     transcode.CreatedAtNow(),
		}
		if err := store.UpsertVariant(ctx, row); err != nil {
			// Suppress the failure log + counter increment
			// when the ctx itself is what cancelled the
			// write — mirrors the RunSox-cancelled-by-SIGINT
			// branch above so an operator Ctrl-C run doesn't
			// produce a flood of `context canceled` error
			// lines. Gemini Medium on PR #217.
			if ctx.Err() == nil {
				atomic.AddUint64(failCount, 1)
				fmt.Fprintf(stderr, "FAIL %s (db write): %v\n", c.spec.SourceLibraryRel, err)
				// Best-effort: remove the orphan sidecar so a
				// retry from a clean slate succeeds.
				_ = os.Remove(row.SidecarPath)
			}
			continue
		}
		atomic.AddUint64(doneCount, 1)
	}
}

// runUpscaleBatch is the main per-track loop. Walks every track in
// the manifest store, decides eligibility per the params, dispatches
// eligible jobs to the worker pool, prints progress, returns 0 on
// success / 1 on partial failure. Resumable: a job whose sidecar
// already exists with matching freshness is silently skipped (unless
// `--force`).
//
// `ctx` is honored for clean SIGINT shutdown — a cancellation
// stops dispatching new jobs AND signals running sox processes
// via exec.CommandContext (Gemini bot review on PR #108). Without
// it, Ctrl-C on a 50-track album would block until the largest
// file's sox finished.
//
// Refactored from a single 230-line body (CC 81 vs the 15 limit)
// into a series of single-purpose helpers above
// (`classifyUpscaleTrack` / `upscaleResumeDecision` /
// `reportUpscaleSummary` / `printUpscaleDryRun` /
// `runUpscaleWorker`). Behaviour and exit codes are byte-identical;
// locked by the existing cmd/bridge upscale test suite.
func runUpscaleBatch(ctx context.Context, stdout, stderr io.Writer, store *manifest.Store, cfg *config.Config, resolver *bridgefs.Resolver, p runUpscaleParams) int {
	// One decode check for the whole walk below, over one probe of sox. A
	// probe FAILURE refuses nothing (SnapshotOrOpen) — the documented posture
	// everywhere else.
	// bootstrapTranscodeCmd's soxCLIReady has already run by here, so this
	// is the second fork-exec of sox for the command. A 32-bit upscale
	// asks the encode probe once more, before the walk.
	p.canDecode = transcode.DecodeCheck(transcode.SnapshotOrOpen(func() (transcode.SoxInfo, error) {
		return transcode.ProbeSox(ctx)
	}))
	// A 32-bit target this host's sox cannot write is refused before the
	// walk, once per run. Optimize and the PCM render target 16 and 24.
	// A probe that did not run falls through: soxCLIReady already refused
	// a missing sox, and a cancelled context is not a fact about the host.
	if p.targetBits == 32 && p.kind != transcode.JobKindOptimize && p.kind != transcode.JobKindPCMRender {
		can, perr := transcode.PlanFLAC32(ctx)
		if perr == nil && !can {
			fmt.Fprintln(stderr, transcode.ErrFLAC32Unencodable.Error())
			transcode.ReportFLAC32Refusal(nil, "")
			return 1
		}
	}
	allTracks, err := store.ListTracks(ctx, nil)
	if err != nil {
		fmt.Fprintf(stderr, "list tracks: %v\n", err)
		return 1
	}

	// First pass: build the candidate list. Decoupled from
	// conversion so dry-run can print without spawning workers,
	// and so the count is known upfront for the progress meter.
	candidates := make([]upscaleCandidate, 0, 64)
	var counters upscaleSkipCounters
	for _, t := range allTracks {
		c, exit := classifyUpscaleTrack(ctx, stderr, store, resolver, t, p, &counters)
		if exit != 0 {
			return exit
		}
		if c == nil {
			continue
		}
		candidates = append(candidates, *c)
	}

	totalCandidates := len(candidates)
	toRun := 0
	for _, c := range candidates {
		if c.needsRun {
			toRun++
		}
	}
	reportUpscaleSummary(stdout, totalCandidates, toRun, counters, p.kind)

	if p.dryRun {
		printUpscaleDryRun(stdout, candidates)
		return 0
	}

	if toRun == 0 {
		return 0
	}
	// A variants directory that reads as a volume not mounted while the
	// catalog records renditions in it is refused once, before any job, and
	// every job's own guard asks again as it runs (backlog B727).
	if err := (renditionOutputGuard{store: store}).CheckOutput(ctx, p.outputDir); err != nil {
		fmt.Fprintf(stderr, "Not rendering: %v\n", err)
		return 1
	}

	// The album-level gain, exactly as the serve pool applies it: every DSD
	// render shares its boost with its album. No pool here, so the resolver
	// rides each DSD spec from the producer below.
	albumGains, err := newCLIAlbumGainer(store, resolver, p)
	if err != nil {
		fmt.Fprintf(stderr, "album gain: %v\n", err)
		return 1
	}
	attachAlbumGain(candidates, albumGains)

	// Worker pool. SoX is single-threaded per invocation; we run
	// `workers` parallel sox processes and let the OS scheduler
	// fan them across cores. A bounded channel keeps memory
	// predictable on a 50k-track library.
	jobsCh := make(chan upscaleCandidate, p.workers*2)
	var wg sync.WaitGroup
	var doneCount, failCount uint64
	// One for the whole run, so that each worker counts what the others
	// were granted, and upscale.minFreeBytes stays free.
	room := transcode.NewDiskRoom(transcode.DiskRoomConfig{MinFree: cfg.Upscale.EffectiveMinFreeBytes})

	for i := 0; i < p.workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			runUpscaleWorker(ctx, stderr, store, room, jobsCh, &doneCount, &failCount)
		}()
	}

	startedAt := time.Now()
	// Producer must honor cancellation too — otherwise a SIGINT
	// during dispatch (jobsCh full + workers slow) blocks here
	// until a worker drains a job, defeating prompt shutdown.
producerLoop:
	for _, c := range candidates {
		select {
		case jobsCh <- c:
		case <-ctx.Done():
			break producerLoop
		}
	}
	close(jobsCh)
	wg.Wait()
	elapsed := time.Since(startedAt).Round(time.Millisecond)

	done := atomic.LoadUint64(&doneCount)
	failed := atomic.LoadUint64(&failCount)
	// Cancellation surfaces with its own exit status so scripts
	// can tell "interrupted" apart from "completed cleanly with
	// no failures" — a partial run that returned 0 to the shell
	// would silently look successful even when most candidates
	// never ran (CodeRabbit second-pass on PR #108).
	if ctx.Err() != nil {
		fmt.Fprintf(stdout, "\nInterrupted after %s. Converted %d of %d, failed %d.\n", elapsed, done, toRun, failed)
		return 130 // POSIX convention: 128 + SIGINT(2)
	}
	fmt.Fprintf(stdout, "\nDone in %s. Converted %d, failed %d.\n", elapsed, done, failed)
	if failed > 0 {
		return 1
	}
	return 0
}

// attachAlbumGain gives every DSD candidate the run's album-level gain
// decider. There is no pool here to inject it when a job runs, so it rides the
// spec, as the pool would have set it.
func attachAlbumGain(candidates []upscaleCandidate, g transcode.AlbumGainer) {
	for i := range candidates {
		if candidates[i].spec.SourceIsDSD {
			candidates[i].spec.AlbumGain = g
		}
	}
}

// newCLIAlbumGainer is the CLI's album-level gain decider, the one the serve
// pool applies with the CLI's own album-mate spec (cliAlbumMateSpec).
func newCLIAlbumGainer(store *manifest.Store, resolver *bridgefs.Resolver, p runUpscaleParams) (*albumgain.Resolver, error) {
	return albumgain.New(albumgain.Config{
		Catalog: store,
		Peaks:   store,
		SpecFor: cliAlbumMateSpec(store, resolver, p),
	})
}

// cliAlbumMateSpec measures an album-mate with no recorded peak with the
// spec THIS command would render it with: classifyUpscaleTrack under the
// run's own kind, quality and directories, with the filter and the resume
// check lifted — a mate outside `--filter`, or already rendered, still
// bounds the album. Its source facts are the track row's, the classifier's
// own stamp (rendition_stamp.go), and a mate whose file changed since its
// last scan is measured all the same: the classifier lists it as needing
// no run, and a measurement takes the spec whatever that says.
func cliAlbumMateSpec(store *manifest.Store, resolver *bridgefs.Resolver, p runUpscaleParams) albumgain.SpecFor {
	mate := p
	mate.filter, mate.force, mate.dryRun = "", true, false
	// The workers ask this on goroutines of their own, and the decode check is
	// the walk's. A mate is a DSD source, which is not asked it.
	mate.canDecode = nil
	return func(ctx context.Context, path string, like transcode.JobSpec) (transcode.JobSpec, error) {
		t, err := store.LookupTrack(ctx, path)
		if err != nil {
			return transcode.JobSpec{}, err
		}
		if t == nil {
			return transcode.JobSpec{}, fmt.Errorf("%w: album-mate %s is not in the library", albumgain.ErrMateIneligible, path)
		}
		var ignored upscaleSkipCounters
		c, exit := classifyUpscaleTrack(ctx, io.Discard, store, resolver, *t, mate, &ignored)
		if exit != 0 {
			// The classifier failed (a store read): no verdict on the mate.
			return transcode.JobSpec{}, fmt.Errorf("album-mate %s could not be classified (exit %d)", path, exit)
		}
		if c == nil {
			return transcode.JobSpec{}, fmt.Errorf("%w: album-mate %s is not renderable by this command", albumgain.ErrMateIneligible, path)
		}
		spec := c.spec
		spec.Quality = like.Quality
		return spec, nil
	}
}

// runGCForwardSweep removes every file the inventory classified as an
// orphan that is, asked again just before its unlink, still a file and
// was last modified at least integrity.OrphanGracePeriod before start, the
// instant runGC began, before it listed the catalog (gcReclaimTally.reclaim).
// Returns `(removed, kept, failed, exitCode, renditionsUnlinked)` —
// `exitCode != 0` signals a SIGINT, an inventory it refused, or a directory
// that is no longer the one startDir was taken from, and runGC bails
// immediately, deleting no row. A nil startDir skips that check: callers
// that hand the sweep an inventory and no directory. renditionsUnlinked counts the renditions by name
// (SidecarInventory.OrphanIsRendition) this run's own unlink removed:
// never one whose unlink failed, and never one already gone (ENOENT, a
// success to the exit code), since a volume unmounted between the
// inventory and the unlinks makes every unlink under the mountpoint
// ENOENT. It is what the reverse guard reads as this run having emptied
// the directory (gcCheckOutputDirBeforeReverseSweep; CodeRabbit on
// #1129, backlog B223).
//
// It does NOT walk. The walk happens once, earlier, in
// gcTakeInventory, because the mass-orphan guard has to see the whole
// count before anything is unlinked — the same reason the relocation
// guard is a pre-flight rather than a step inside the reverse sweep. A
// sweep that deleted as it walked could only be guarded by a ratio
// measured from the part of the tree it had already destroyed.
//
// It unlinks each orphan by the path the walk VISITED
// (OrphanWalkedPaths) and names it by the configured one: through a
// variants directory that is a symlink, repointed between the walk and
// the unlinks, the configured spelling reaches a tree the guard never
// counted. An inventory whose two lists do not pair up is refused before
// anything is removed (integrity.SidecarInventory.CheckPaired), never
// indexed past its end nor unlinked by the configured spelling.
func runGCForwardSweep(ctx context.Context, stdout, stderr io.Writer, inv integrity.SidecarInventory, start time.Time, outputDir string, startDir os.FileInfo) (int, int, int, int, int) {
	var (
		tally              gcReclaimTally
		renditionsUnlinked int
	)
	if err := inv.CheckPaired(); err != nil {
		fmt.Fprintf(stderr, "GC forward sweep: refusing to run — %v. Nothing was removed.\n", err)
		return 0, inv.Known, 0, 1, 0
	}
	for i, path := range inv.OrphanPaths {
		// Stop the forward sweep promptly on SIGINT. Without the check,
		// a Ctrl-C mid-sweep would let the GC keep deleting files until
		// it finished the list. CodeRabbit Major on PR #217.
		if ctx.Err() != nil {
			fmt.Fprintln(stderr, gcInterruptedMessage)
			return tally.removed, inv.Known, tally.failed, 1, renditionsUnlinked
		}
		if gcBeforeForwardUnlink != nil {
			gcBeforeForwardUnlink(i)
		}
		if changed := gcDirChanged(outputDir, startDir); changed != "" {
			fmt.Fprintf(stderr, "GC forward sweep: %s\n", gcUnlinkRefusal(changed, outputDir, tally.removed > 0))
			return tally.removed, inv.Known, tally.failed, 1, renditionsUnlinked
		}
		if tally.reclaim(stderr, "", path, inv.OrphanWalkedPaths[i], start) && inv.OrphanIsRendition(i) {
			renditionsUnlinked++
		}
	}
	fmt.Fprintf(stdout, "GC forward sweep: removed %d orphan file(s), kept %d known sidecar(s), left %d recent file(s), %d failure(s).\n",
		tally.removed, inv.Known, tally.recent, tally.failed)
	tally.explainRecent(stdout, "GC forward sweep")
	return tally.removed, inv.Known, tally.failed, 0, renditionsUnlinked
}

// gcReclaimTally counts what a CLI forward sweep (`upscale --gc`'s, and
// `analyze --gc`'s) did with the files its inventory listed for removal,
// by integrity.ReclaimOrphan's outcome: removed (gone already counts, as
// it always has), recent, failed.
type gcReclaimTally struct {
	removed, recent, failed int
}

// reclaim re-checks one listed file by the path the walk visited (walked)
// and removes it unless it is no longer a file or was modified less than
// integrity.OrphanGracePeriod before start (integrity.ReclaimOrphan),
// counts the outcome, and names on stderr, as shown and after prefix, a
// failure or a path it left because it is no longer a file. It reports
// whether this call unlinked the file.
//
// The grace is what makes a `--gc` run safe beside a live bridge (backlog
// B205): the run lists the catalog before anything else, and a render or
// an analysis that renames its file into place and commits its row after
// that listing left the walk an "orphan" to unlink behind its row, and a
// `.tmp` still being written went the same way, failing its job at the
// rename. Both are recent by their mtime, which a stale crash leftover is
// not. The re-check is the background sweep's, so the three forward
// sweeps decide alike: a file rewritten at a listed path after the walk
// is judged by its new mtime, and a link to a directory put there since
// is left alone.
//
// ENOENT is a success: the inventory and the unlink are separate steps,
// so a file another process removed in between is gone, which is the
// outcome asked for. Counting it as a failure would exit 1 and report a
// cron'd --gc as failed for doing its job. `analyze --gc` has always read
// it this way.
func (t *gcReclaimTally) reclaim(stderr io.Writer, prefix, shown, walked string, start time.Time) bool {
	outcome, err := integrity.ReclaimOrphan(walked, start, integrity.OrphanGracePeriod)
	switch outcome {
	case integrity.OrphanUnlinked:
		t.removed++
		return true
	case integrity.OrphanGone:
		t.removed++
	case integrity.OrphanInGrace:
		t.recent++
	case integrity.OrphanNotAFile:
		fmt.Fprintf(stderr, "%sleft %s: no longer a file (a directory, or a link or junction to one, stands there now)\n", prefix, shown)
	case integrity.OrphanUnreadable:
		fmt.Fprintf(stderr, "%sstat %s: %v\n", prefix, shown, err)
		t.failed++
	case integrity.OrphanUnlinkFailed:
		fmt.Fprintf(stderr, "%sremove %s: %v\n", prefix, shown, err)
		t.failed++
	}
	return false
}

// explainRecent says, once per run and only when the sweep left any, why
// the recent files are still there and what removes them.
func (t gcReclaimTally) explainRecent(stdout io.Writer, label string) {
	if t.recent == 0 {
		return
	}
	fmt.Fprintf(stdout, "%s: the %d recent file(s) were modified less than %d minutes before this run started; a running bridge may still be writing them, or recording them in its catalog. A later run removes those that are still orphans then.\n",
		label, t.recent, int(integrity.OrphanGracePeriod/time.Minute))
}

// gcTakeInventory is the forward sweep's read-only half: one walk of
// `outputDir` classifying every rendition file against the known set,
// taken before anything is deleted. The Consider is
// integrity.ConsiderVariantSidecar, the probe's own notion of a
// rendition in either layout, so a foreign file is never a candidate.
//
// The walk is deliberately unbounded (no MaxEntries): the caller is about
// to act on this list, and a truncated inventory would both miss orphans
// and measure the guard's ratio from a slice of the tree.
func gcTakeInventory(ctx context.Context, stderr io.Writer, outputDir string, known map[string]struct{}) (integrity.SidecarInventory, int) {
	inv, err := integrity.TakeSidecarInventory(ctx, outputDir, known, integrity.SidecarInventoryOptions{
		Consider: integrity.ConsiderVariantSidecar,
	})
	if err != nil {
		// Operator-interrupt path: distinguish from a real
		// walk error so the SIGINT case reads cleanly.
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			fmt.Fprintln(stderr, gcInterruptedMessage)
			return integrity.SidecarInventory{}, 1
		}
		fmt.Fprintf(stderr, "walk transcoded dir: %v\n", err)
		return integrity.SidecarInventory{}, 1
	}
	if inv.Unreadable > 0 {
		// Not itself a refusal: an entry the walk could not resolve is
		// absent from the counts, and anything under it is absent from the
		// deletion list. Say so, because the summary or the refusal that
		// follows is then about part of the tree. What the sweep may DECIDE
		// from such a walk is gcRefuseMassOrphans' and
		// gcRefusePartialWalk's, which weigh the two kinds apart.
		//
		// ENTRIES, not directories: Unreadable also counts a link the
		// walk could not stat, which since #969 includes a Windows
		// junction. Naming them directories told the operator to go
		// looking for the wrong thing.
		fmt.Fprintf(stderr, "GC forward sweep: %d entr(y/ies) under %s could not be read; they were neither counted nor removed.\n",
			inv.Unreadable, outputDir)
	}
	return inv, 0
}

// gcRefusePartialWalk refuses a forward sweep's verdict when its walk
// could not list part of the tree (integrity.PartialWalkRefusal), prints
// why under label, and returns 1; 0 when there is nothing to refuse.
// Shared by `upscale --gc` (and `optimize` / `render`, which reach runGC)
// and `analyze --gc`, the two CLI twins of the background sweep's
// partial-walk refusal: until 2026-09-28 both took their mass-orphan
// verdict over the part they could read, so a stranded tree whose larger
// part sat behind a directory this user could not list lost the part it
// could, at exit 0.
//
// The caller decides whether it applies: `--allow-partial-walk` waives it,
// and so does `--allow-mass-orphans`, since this refusal exists only to
// protect the mass-orphan verdict and that flag has set the verdict aside.
// Never `--allow-mass-orphans` as the way PAST it: that would give up the
// whole mass-orphan protection to get past one unreadable directory.
func gcRefusePartialWalk(stderr io.Writer, label, outputDir string, inv integrity.SidecarInventory, rowCount, maxOrphanPercent int) int {
	reason := integrity.PartialWalkRefusal(inv, rowCount, maxOrphanPercent)
	if reason == "" {
		return 0
	}
	fmt.Fprintf(stderr, "%s: refusing to run — %s.\n", label, reason)
	fmt.Fprintln(stderr, "  The mass-orphan check weighs the whole tree, and a directory this walk could not list may hold")
	fmt.Fprintln(stderr, "  any number of files it did not count, so a verdict on the part it saw could let through a tree")
	fmt.Fprintln(stderr, "  the whole would refuse. Nothing was unlinked and no row was removed.")
	fmt.Fprintf(stderr, "  Make every directory under %s listable by the user running this command, which should\n", outputDir)
	fmt.Fprintln(stderr, "  be the one the bridge runs as; root-owned directories left by a run under sudo are the usual cause.")
	fmt.Fprintln(stderr, "  If a verdict over the part it could read is what you want, re-run with --allow-partial-walk;")
	fmt.Fprintln(stderr, "  the mass-orphan check still runs over that part.")
	return 1
}

// gcRefuseMassOrphans is the FORWARD sweep's mass-deletion guard, the
// twin of gcRefuseRelocationInProgress on the file side —
// integrity.MassOrphanRefusal, shared with `analyze --gc`.
//
// gcRefuseEmptyCatalog covers only a catalog that is ENTIRELY empty, and
// the 2026-09-20 aftermath was not: the auto-optimize sweeper had written
// 200 fresh rows over a tree of 10,248 stranded files, so the known set
// was populated, every one of those rows was PRESENT, and both existing
// guards passed while the sweep unlinked 254 GiB. A catalog far smaller
// than the tree it is supposed to describe is the signal neither of them
// can see.
//
// Override, not refusal-forever: there is an operator at the terminal,
// which is the same reason --allow-empty exists and the background
// sweeper gets nothing.
func gcRefuseMassOrphans(stderr io.Writer, outputDir string, inv integrity.SidecarInventory, rowCount int, opts gcOptions) int {
	if opts.allowMassOrphans {
		return 0
	}
	// MassOrphanRefusalFor, not MassOrphanRefusal over the raw counts: an
	// entry the walk could not stat may be one more orphan, and is weighed
	// as one.
	reason := integrity.MassOrphanRefusalFor(inv, rowCount, opts.maxDeletePercent)
	if reason == "" {
		return 0
	}
	fmt.Fprintf(stderr, "GC: refusing to run — %s.\n", reason)
	fmt.Fprintln(stderr, "  A catalog this much smaller than the tree it describes usually means the INDEX was lost,")
	fmt.Fprintln(stderr, "  not that the files are junk: a bridge.db restored from an older snapshot, a --config naming")
	fmt.Fprintln(stderr, "  another install, or a sweep that reaped the rows for this tree after a host move.")
	fmt.Fprintf(stderr, "  The tree is %s.\n", outputDir)
	fmt.Fprintln(stderr, "  Nothing was unlinked and no row was removed. Check `bridge doctor` (variants-index), and if the")
	fmt.Fprintln(stderr, "  rows are recoverable restore them before sweeping — the files here cannot be re-derived from disk.")
	for i, p := range inv.OrphanPaths {
		if i >= gcOrphanExamples {
			break
		}
		fmt.Fprintf(stderr, "    e.g. %s\n", p)
	}
	fmt.Fprintln(stderr, "  If the files really are junk, re-run with --allow-mass-orphans.")
	return 1
}

// gcAllowMassDeleteUsage is `--allow-mass-delete`'s help, one text for the
// three commands whose `--gc` deletes rows (upscale, optimize, render), as
// gcAllowPartialWalkUsage is for its flag. It waives the relocation
// refusal and, since backlog B223, the refusal of a variants directory that
// holds no rendition, the two shapes in which the sidecars may really be
// gone.
const gcAllowMassDeleteUsage = "with --gc: delete rows whose sidecar is missing even when that is more than " +
	"integrity.variantSweepMaxDeletePercent of the catalog while the variants directory still holds sidecar files, " +
	"or while it holds no rendition at all (the sidecars really are gone); refused by default, because the first " +
	"shape is a relocation in progress and the second what an unmounted volume looks like"

// gcAllowPartialWalkUsage is `--allow-partial-walk`'s help, one text for
// the four commands whose `--gc` unlinks sidecar files (upscale, optimize,
// render, analyze), so the flag cannot mean one thing in one of them.
const gcAllowPartialWalkUsage = "with --gc: take the mass-orphan check over the part of the tree the walk could list " +
	"when it could not list all of it (a directory this user cannot read); refused by default, because a directory " +
	"the walk could not list may hide any number of orphans, enough to make the whole tree read as a lost index"

// gcOrphanExamples bounds how many orphan paths a refusal prints. Enough
// for an operator to recognise whether these are their renditions; not so
// many that a 10,000-file refusal scrolls the reason off the screen.
const gcOrphanExamples = 5

// gcSweep names one `--gc` sweep in its empty-catalog refusal: label opens
// the refusal's first line, rowNoun names the rows of its catalog and
// dirNoun the directory it sweeps. Named rather than genericised to
// "database row": a refusal that says "no variant row references any
// sidecar" during a waveform GC sends the operator to the wrong table, at
// the moment they are deciding whether to pass --allow-empty, and which
// catalog is empty is the fact that decision turns on (Gemini on #895).
type gcSweep struct {
	label, rowNoun, dirNoun string
}

// The two `--gc` sweeps with an empty-catalog refusal: `upscale --gc`
// (which `optimize --gc` and `render --gc` reach through runGC) and
// `analyze --gc`.
var (
	upscaleGCSweep = gcSweep{label: "GC forward sweep", rowNoun: "variant row", dirNoun: "variants directory"}
	analyzeGCSweep = gcSweep{label: "analyze --gc", rowNoun: "analysis row", dirNoun: "waveform directory"}
)

// gcRefuseEmptyCatalog is the forward sweeps' empty-catalog refusal: with
// no row naming a sidecar, every file the sweep would remove reads as an
// orphan, so it refuses whenever the walk found one, prints why and
// returns 1; 0 when there is nothing to refuse. The caller waives it for
// --allow-empty. The decision is integrity.EmptyCatalogOrphans, the one
// the background sweep makes, taken from the sweep's own inventory, after
// the walk and before anything is unlinked.
//
// It is the FORWARD sweep's twin of gcCheckOutputDirBeforeReverseSweep,
// and the direction that was missing. The reverse guard refuses to
// mass-delete ROWS when the directory reads empty. Nothing refused to
// mass-delete FILES when the rows read empty — and the forward sweep runs
// FIRST, so by the time the reverse guard fires the sidecars are already
// gone. `bridge upscale --gc` has no `--confirm` gate either (unlike
// `artwork --gc`'s typed phrase), so a single mistyped `--config` is the
// whole distance.
//
// The routes to an empty catalog over a tree of sidecars are ordinary: a
// `--config` naming a different install, a DB restored from a snapshot
// older than the renditions, or a run between a root flip's
// WipeFilesystemTracks and the rescan that refills it.
//
// Unlike the background sweeper, there IS an operator here — someone who
// really did empty their library is standing at the terminal — so this
// one has an override. Intent is expressed by the person who has it, and
// the refusal names the flag, with --allow-mass-orphans beside it when
// massOrphansToo says the mass-orphan check would refuse the same run
// (with no rows, ten files or more are more than the catalog holds), so
// the operator is not refused a second time. It names up to
// gcOrphanExamples of the files, so that operator can see what would go.
//
// Over nothing the sweep would remove — an empty or missing directory,
// empty folders, a file its Consider rejects, the filesystem's lost+found
// — an empty catalog proceeds, as the background sweep's has since #1084.
// Until 2026-09-29 this asked VariantsDirSweepBlockReason whether the
// directory held any entry at all, so each of those needed --allow-empty
// for a run with nothing to do (backlog B65). What the sweep would remove
// is its own Consider's: the variants sweep passes
// ConsiderVariantSidecar, so a `.DS_Store` proceeds, as `analyze --gc`
// does over a file that is not a waveform. A rendition no row names
// still refuses. Until backlog B132 this sweep passed a nil Consider
// and a `.DS_Store` refused here.
func gcRefuseEmptyCatalog(stderr io.Writer, sweep gcSweep, outputDir string, inv integrity.SidecarInventory, known int, massOrphansToo bool) int {
	orphans, unstatted := integrity.EmptyCatalogOrphans(inv, known)
	if orphans == 0 {
		return 0
	}
	weighed := ""
	if unstatted > 0 {
		weighed = fmt.Sprintf(", counting the %d entr(y/ies) the walk could not stat as such files", unstatted)
	}
	fmt.Fprintf(stderr, "%s: refusing to run — no %s references any sidecar, but %q holds %d file(s) this sweep would remove%s.\n",
		sweep.label, sweep.rowNoun, outputDir, orphans, weighed)
	fmt.Fprintln(stderr, "  With no row to match them against, every one of them reads as an orphan. Nothing was unlinked.")
	for i, p := range inv.OrphanPaths {
		if i >= gcOrphanExamples {
			break
		}
		fmt.Fprintf(stderr, "    e.g. %s\n", p)
	}
	fmt.Fprintf(stderr, "  This usually means the wrong config or database: check that --config names the\n"+
		"  install whose %s you meant, and that a scan has run.\n", sweep.dirNoun)
	if massOrphansToo {
		fmt.Fprintln(stderr, "  If the files really are junk, re-run with --allow-empty --allow-mass-orphans: with no rows,")
		fmt.Fprintln(stderr, "  this many files are more than the catalog holds, which the mass-orphan check refuses too.")
		return 1
	}
	fmt.Fprintln(stderr, "  If the files really are junk, re-run with --allow-empty.")
	return 1
}

// gcCheckOutputDirBeforeReverseSweep enforces the "don't mass-delete
// rows on a disappeared transcoded root" guard documented in PR #207.
// Returns 0 on healthy state (proceed) or a non-zero exit code on
// missing / empty / unreadable root with extant rows. Split from
// runGC so the cognitive-complexity refactor reads as a flat
// sequence of guards rather than an inline switch.
//
// The exists-but-empty case (2026-07-21 review M15, prior audit B4's
// unfixed half) shares VariantWatcher's probe: a cleanly-unmounted
// mountpoint reverts to an EMPTY local dir, so an outputDir that
// stats fine but holds zero entries is the same mass-delete hazard
// as a missing one — every per-row sidecar stat would ENOENT.
//
// `forwardRemoved` is what the forward sweep unlinked a moment ago,
// and it is what tells the two apart. On the legacy hash-flat layout
// (`<outputDir>/<hash>-<variantID>.flac`, every sidecar directly
// under the root) the forward sweep can remove the last file, and
// then the directory is empty BECAUSE THIS RUN EMPTIED IT — which is
// explained, and is not evidence of an unmounted volume. Unguarded,
// the refusal fires on a state the run itself created and no re-run
// can clear it: the directory is still empty, so it refuses again
// having removed nothing, and those rows can never be reaped by
// `--gc` at all. The source-mirrored layout hid it for years —
// WalkDir removes no directories, so an emptied subtree still leaves
// dirents behind and the probe reads non-empty.
//
// ONLY the empty case is explained away, deliberately. The forward
// sweep unlinks files and never directories (TakeSidecarInventory
// hands it no directory to remove), so it cannot make outputDir
// itself disappear: a MISSING, unreadable or not-a-directory root
// after a sweep that removed files means something ELSE took it
// mid-run — the mount going away under us, which is exactly the
// hazard. Those still refuse however much this run removed.
//
// That parenthesis is a DEPENDENCY, not an observation. It held only
// once TakeSidecarInventory began resolving its root: unresolved, a
// symlinked variants directory reached the callback as one
// non-directory entry, and with the nil Consider `--gc` passed until
// backlog B132 the forward sweep unlinked the mountpoint alias itself
// — so this guard then refused on a state that same run had just
// created, and no flag reached it. The sweeps now pass
// ConsiderVariantSidecar; the resolve stays, because an unresolved
// root is one entry. If the inventory ever stops resolving, or starts
// handing back a directory, this reasoning goes with it.
//
// `forwardRemoved == 0` keeps the guard whole for the case it was
// written for: the directory read empty and this run did nothing to
// make it so.
//
// Since backlog B223 "empty" is "holds no rendition" (the probe counts
// renditions, not entries), and forwardRemoved counts the RENDITIONS the
// forward sweep's own os.Remove unlinked (runGCForwardSweep's
// renditionsUnlinked), never every file, never one whose unlink failed,
// and never one it found already gone: a volume unmounted between the
// inventory and the unlinks makes every unlink ENOENT, and the listed
// renditions, counted instead, read that as this run's work (CodeRabbit on
// #1129). Until backlog B132 `--gc`'s nil Consider unlinked a .DS_Store
// as an orphan, and a run that removed only that found the directory
// holding no rendition already. The Consider now leaves that file, so
// renditionsUnlinked stays 0 and a .DS_Store left behind does not read
// as this run's work. Read as the run's own work, that count deleted every
// row of an unmounted volume whose mountpoint held a .DS_Store (measured,
// 40 of 40). The
// pre-flight (gcRefuseUnavailableVariantsDir) refuses that directory
// before anything is unlinked; this is the same question asked again
// after the forward sweep, as the watcher asks again before it deletes.
// allowMassDelete (`--allow-mass-delete`) waives the Empty refusal here
// as there: the operator saying every rendition was deleted on purpose,
// the one case the directory alone cannot tell from an unmount. Until
// B223 no flag reached this refusal at all (#941).
//
// start is the directory classification began on (fsutil.DirIdentity).
// The Empty waiver and a directory that looks healthy both apply only
// while the path still names that directory: a volume unmounted onto a
// directory that holds a rendition, or replaced after the forward sweep
// by an empty one this run would otherwise explain, is a different
// directory and the sweep deletes nothing (backlog B224). A path that
// went missing, or that cannot be opened, falls through to the health
// check below, which already words those.
func gcCheckOutputDirBeforeReverseSweep(stderr io.Writer, outputDir string, rowCount, forwardRemoved int, allowMassDelete bool, start os.FileInfo) int {
	if rowCount == 0 {
		// LEGITIMATELY-empty case (no upscales ever generated on
		// this bridge); the forward sweep's walk treats a missing
		// outputDir as an empty inventory, so the guard only
		// protects against mass-delete when there's something to
		// lose.
		return 0
	}
	if changed := integrity.VariantsDirChanged(outputDir, start); changed == integrity.VariantsDirReplaced {
		fmt.Fprintf(stderr, "GC reverse sweep: %s (%q). Nothing further was unlinked and no row was removed.\n", changed, outputDir)
		return 1
	}
	block := integrity.VariantsDirSweepBlock(outputDir)
	if block.Reason == "" {
		return 0
	}
	if block.Empty && (forwardRemoved > 0 || allowMassDelete) {
		return 0
	}
	fmt.Fprintf(stderr, "GC reverse sweep: %s (%q) but %d variant row(s) exist; refusing to delete rows en masse (likely a disconnected mount or filesystem issue — restore access and re-run).\n", block.Reason, outputDir, rowCount)
	if block.Empty {
		fmt.Fprintln(stderr, gcNoRenditionHint)
	}
	return 1
}

// gcNoRenditionHint follows a refusal over a variants directory that holds
// no rendition, whose one way past is the operator's word.
const gcNoRenditionHint = "  An unmounted volume looks exactly like this: the directory under its mountpoint holds no rendition,\n" +
	"  whatever else is in it. If every rendition was deleted on purpose, re-run with --allow-mass-delete."

// gcRefuseUnavailableVariantsDir is the mount-loss guard as a pre-flight
// over the whole gc (backlog B223): the probe the watcher asks before every
// tick, asked before anything is classified or unlinked. Returns 0 to
// proceed, 1 after printing the refusal.
//
// It asked this only after the forward sweep until B223, when the probe
// called a directory holding any entry healthy: over an unmounted volume
// whose mountpoint held a .DS_Store the forward sweep unlinked the
// .DS_Store and the reverse guard read the emptiness as that run's work,
// and over the folders a failed render leaves nothing needed explaining;
// either way the run deleted every row (measured, 40 of 40). The probe
// counts renditions now, and asking it first also keeps a refused run from
// unlinking anything under a mountpoint.
//
// With no rows there is nothing to delete and nothing to refuse (the
// forward sweep's own empty-catalog refusal takes over). allowMassDelete
// waives the one reason the operator can vouch for, a directory that holds
// no rendition; missing, unreadable and not-a-directory still refuse.
func gcRefuseUnavailableVariantsDir(stderr io.Writer, outputDir string, rowCount int, allowMassDelete bool) int {
	if rowCount == 0 {
		return 0
	}
	block := integrity.VariantsDirSweepBlock(outputDir)
	if block.Reason == "" || (block.Empty && allowMassDelete) {
		return 0
	}
	fmt.Fprintf(stderr, "GC: refusing to run — %s (%q) but %d variant row(s) exist; refusing to delete rows en masse (likely a disconnected mount or filesystem issue — restore access and re-run). Nothing was unlinked and no row was removed.\n", block.Reason, outputDir, rowCount)
	if block.Empty {
		fmt.Fprintln(stderr, gcNoRenditionHint)
	}
	return 1
}

// gcRefuseLibraryOverlap reports whether a run must stop because a library
// root and one of trees overlap, and prints why
// (integrity.LibraryLayout.Overlap). An original recording in the variants
// directory has no row, and one whose name has a rendition's shape was
// unlinked as an orphan (backlog B1658). No flag waives it: nothing the sweep
// reads tells such a file from an orphan.
func gcRefuseLibraryOverlap(stderr io.Writer, library integrity.LibraryLayout, trees ...string) bool {
	reason := library.Overlap(trees...)
	if reason != "" {
		fmt.Fprintf(stderr, "GC: refusing to run — %s. No rendition file was unlinked and no row was removed.\n", reason)
	}
	return reason != ""
}

// gcRefuseLibraryOverlapNow is the question right before the first unlink, over
// two layouts: the settings read as the command started, and the settings read
// again, which name a library folder a running bridge's console added while the
// walk went on. Settings that cannot be read again may name one too, so they
// refuse as well.
func gcRefuseLibraryOverlapNow(stderr io.Writer, opts gcOptions, trees ...string) bool {
	if gcRefuseLibraryOverlap(stderr, opts.library, trees...) {
		return true
	}
	if opts.libraryNow == nil {
		return false
	}
	now, err := opts.libraryNow()
	if err != nil {
		fmt.Fprintf(stderr, "GC: refusing to run — cannot read the settings again (%v), so a library folder added since the start would go unseen. No rendition file was unlinked and no row was removed.\n", err)
		return true
	}
	return gcRefuseLibraryOverlap(stderr, now, trees...)
}

// gcRowVerdicts is one classification pass over every track_variants
// row against the variants directory — integrity.LocateSidecar's verdict
// per row, bucketed. Read-only: it stats, it never writes.
//
// Taken ONCE, before the forward sweep, because the relocation guard has
// to be asked before anything is unlinked: a tree copied to a layout the
// probe does not recognise (a flat dump, a `variants/old/...` subtree) is
// all orphans to the forward sweep, which would remove the very files
// that are the guard's evidence and then hand the reverse sweep a tree
// that "holds no sidecars". The forward sweep cannot change a verdict —
// every path LocateSidecar looks at is in its known set — so the reverse
// sweep acts on this same pass rather than stat'ing everything again.
type gcRowVerdicts struct {
	present    int
	relocated  []gcRelocated
	mismatched []gcMismatched
	unknown    []gcUnknown
	missing    []manifest.VariantRow
}

type gcRelocated struct {
	row       manifest.VariantRow
	canonical string
}

type gcMismatched struct {
	row       manifest.VariantRow
	canonical string
}

type gcUnknown struct {
	row manifest.VariantRow
	err error
}

// gcAfterClassifiedRow runs after classifyGCRows has accepted a row. A
// missing row is accepted only once the variants directory is still the
// one the sweep began on. Nil in production. Tests swap that directory
// here, the way the watcher's mount hooks swap it during a tick.
var gcAfterClassifiedRow func(sourcePath string, verdict integrity.SidecarVerdict)

// gcBeforeReverseDirCheck runs after the forward sweep returns and before
// gcCheckOutputDirBeforeReverseSweep. Nil in production. Tests replace the
// directory here, after classification and after the forward sweep has
// counted the renditions it unlinked.
var gcBeforeReverseDirCheck func()

// gcBeforeForwardSweep runs after the inventory guards and before the
// forward sweep unlinks. Nil in production.
var gcBeforeForwardSweep func()

// gcBeforeForwardUnlink runs before each forward-sweep unlink, with the
// orphan's index. Nil in production.
var gcBeforeForwardUnlink func(index int)

// gcDirChanged is "" while dir is still the directory start was taken
// from. A nil start skips the check.
func gcDirChanged(dir string, start os.FileInfo) string {
	if start == nil {
		return ""
	}
	return integrity.VariantsDirChanged(dir, start)
}

// gcUnlinkRefusal is the refusal a forward sweep prints when the directory
// is no longer the one the sweep began on.
func gcUnlinkRefusal(changed, dir string, unlinkedAny bool) string {
	what := "Nothing was unlinked and no row was removed."
	if unlinkedAny {
		what = "Nothing further was unlinked and no row was removed."
	}
	return fmt.Sprintf("%s (%q). %s", changed, dir, what)
}

// classifyGCRows classifies every row against the variants directory
// start was taken from. A row that reads missing is kept only while that
// directory is still there (integrity.VariantsDirChanged, the watcher's
// check): the row that sees the change is not counted missing, and the
// reason comes back so the sweep deletes nothing. "" means every row was
// classified.
func classifyGCRows(outputDir string, rows []manifest.VariantRow, start os.FileInfo) (gcRowVerdicts, string) {
	var v gcRowVerdicts
	for _, r := range rows {
		loc := integrity.LocateSidecar(outputDir, integrity.VariantSnapshot{
			SourcePath: r.SourcePath, VariantID: r.VariantID, SidecarPath: r.SidecarPath, SizeBytes: r.SizeBytes,
		})
		switch loc.Verdict {
		case integrity.SidecarPresent:
			v.present++
		case integrity.SidecarRelocated:
			v.relocated = append(v.relocated, gcRelocated{row: r, canonical: loc.Canonical})
		case integrity.SidecarMismatched:
			v.mismatched = append(v.mismatched, gcMismatched{row: r, canonical: loc.Canonical})
		case integrity.SidecarUnknown:
			v.unknown = append(v.unknown, gcUnknown{row: r, err: loc.Err})
		case integrity.SidecarMissing:
			if changed := integrity.VariantsDirChanged(outputDir, start); changed != "" {
				return v, changed
			}
			v.missing = append(v.missing, r)
		}
		if gcAfterClassifiedRow != nil {
			gcAfterClassifiedRow(r.SourcePath, loc.Verdict)
		}
	}
	return v, ""
}

// gcRefuseRelocationInProgress is the relocation guard as a pre-flight
// over the WHOLE gc — integrity.MassDeleteRefusal, the same decision the
// serve-time watcher makes before it deletes, asked here before either
// sweep has touched anything. Returns 0 to proceed, 1 after printing the
// refusal. --allow-mass-delete skips it.
func gcRefuseRelocationInProgress(stderr io.Writer, outputDir string, verdicts gcRowVerdicts, rowCount int, opts gcOptions) int {
	if opts.allowMassDelete {
		return 0
	}
	reason := integrity.MassDeleteRefusal(outputDir, len(verdicts.missing), rowCount, opts.maxDeletePercent)
	if reason == "" {
		return 0
	}
	fmt.Fprintf(stderr, "GC: refusing to run — %s.\n", reason)
	fmt.Fprintln(stderr, "  This looks like a relocation in progress, not a library whose sidecars were deleted:")
	fmt.Fprintln(stderr, "  rows still name a directory that is not this one, and the files are here but not at their")
	fmt.Fprintln(stderr, "  source-mirrored paths (or the copy has not finished). Nothing was unlinked and no row was")
	fmt.Fprintln(stderr, "  removed. Put the files at their paths, or `bridge variants move --to <dir> --confirm MOVE`, and re-run.")
	fmt.Fprintln(stderr, "  If the sidecars really are gone, re-run with --allow-mass-delete.")
	if n := len(verdicts.relocated); n > 0 {
		fmt.Fprintf(stderr, "  (%d row(s) DO have their file at the canonical path and would be adopted by that run.)\n", n)
	}
	return 1
}

// runGCReverseSweep applies the classification: every row whose sidecar
// is RELOCATED (gone from the recorded path, present at its canonical or
// previous place under outputDir with the recorded size) is adopted, while it
// still names the path the run listed — its sidecar_path rewritten by the
// store's UpdateVariantSidecarPath, which deliberately bumps no indexed_at —
// and every row MISSING at all of them is deleted, while it is still the row
// the run listed (deleteMissingGCRows; the delete bumps indexed_at).
// Returns `(rowsRemoved, rowsKept, rowsFailed, exitCode)`; exitCode is 1
// on SIGINT-during-sweep, 0 otherwise — bot-reviewed cancellation shape
// from PR #217 (ctx cancel during the inner delete surfaces as
// interrupted, real DB fault is logged and counted).
//
// The verdicts come from classifyGCRows, the same integrity.LocateSidecar
// the serve-time VariantWatcher acts on, so the two reapers cannot
// disagree about what a relocated row is; the relocation guard has
// already run over them (gcRefuseRelocationInProgress).
func runGCReverseSweep(ctx context.Context, stdout, stderr io.Writer, store gcVariantStore, verdicts gcRowVerdicts) (int, int, int, int) {
	// Per-row deletes (one transaction per orphan) over a
	// bulk-delete API: `--gc` is operator-initiated and infrequent,
	// orphan counts are typically <100 in practice, and a new bulk
	// path on the Store would duplicate the `indexed_at`-bump
	// machinery the per-row delete already provides. CLAUDE.md "no
	// premature abstractions" — revisit if a future call site
	// proves the volume out.
	//
	// `os.Stat` (NOT `os.Lstat`) inside LocateSidecar, so a symlink
	// pointing at a missing target is correctly treated as a phantom:
	// the bridge's `/v1/download` path opens the file through the
	// symlink and would 410 on a broken target, so the gc should treat
	// that case identically to a directly-missing file. Per Gemini on
	// PR #207.
	rowsKept := verdicts.present
	var rowsRemoved, rowsAdopted, rowsMismatched, rowsChanged, rowsFailed int
	interrupted := func() (int, int, int, int) {
		fmt.Fprintln(stderr, gcInterruptedMessage)
		return rowsRemoved, rowsKept, rowsFailed, 1
	}
	for _, u := range verdicts.unknown {
		// Permission denied, I/O error, etc. — log and keep the row
		// rather than risk a destructive delete on a transient failure.
		// Operator re-runs `--gc` after fixing the environment.
		fmt.Fprintf(stderr, "stat %s: %v\n", u.row.SidecarPath, u.err)
		rowsFailed++
	}
	for _, m := range verdicts.mismatched {
		// A file is there but not the one the row describes — a copy
		// still in flight, most likely. Keep the row; say so. Its own
		// counter, NOT a failure: runGC exits 1 on rowsFailed, and a
		// `--gc` run from cron while a copy lands is a healthy state, not
		// a job the scheduler should report as failed. The watcher keeps
		// Mismatched apart from Failed for the same reason (CodeRabbit on
		// #937).
		fmt.Fprintf(stderr, "keep %s / %s: a sidecar at %s has a different size than the row records; not adopted, not deleted\n",
			m.row.SourcePath, m.row.VariantID, m.canonical)
		rowsMismatched++
	}
	for _, rel := range verdicts.relocated {
		// Stop promptly on SIGINT — same rationale as the forward-walk
		// gate. CodeRabbit Major + Gemini Medium on PR #217.
		if ctx.Err() != nil {
			return interrupted()
		}
		if err := store.UpdateVariantSidecarPath(ctx, rel.row.SourcePath, rel.row.VariantID, rel.row.SidecarPath, rel.canonical); err != nil {
			if errors.Is(err, manifest.ErrVariantChanged) {
				// Counted and said as deleteMissingGCRows does it, and for its reasons.
				fmt.Fprintf(stderr, "keep %s / %s: the row changed after this run listed it (a render or a `bridge variants move` rewrote it); not adopted\n",
					rel.row.SourcePath, rel.row.VariantID)
				rowsChanged++
				continue
			}
			if ctx.Err() != nil {
				return interrupted()
			}
			fmt.Fprintf(stderr, "adopt relocated row %s / %s: %v\n", rel.row.SourcePath, rel.row.VariantID, err)
			rowsFailed++
			continue
		}
		fmt.Fprintf(stdout, "adopted %s → %s\n", rel.row.SidecarPath, rel.canonical)
		rowsAdopted++
	}
	removed, changed, failed, stopped := deleteMissingGCRows(ctx, stderr, store, verdicts.missing)
	rowsRemoved += removed
	rowsFailed += failed
	if stopped {
		return interrupted()
	}
	fmt.Fprintf(stdout, "GC reverse sweep: removed %d orphan row(s), adopted %d relocated row(s), kept %d row(s) with live sidecar, %d row(s) with a mismatched sidecar, %d row(s) changed since this run listed them, %d failure(s).\n",
		rowsRemoved, rowsAdopted, rowsKept, rowsMismatched, rowsChanged+changed, rowsFailed)
	return rowsRemoved, rowsKept, rowsFailed, 0
}

// deleteMissingGCRows deletes the rows the run classified as missing at
// every location, each only while it is still the row the run LISTED
// (Store.DeleteVariantIfUnchanged: the same sidecar path, size and
// created_at, compared in the DELETE itself). It returns how many it
// removed, how many another writer had changed since the listing (kept,
// and named on stderr), how many failed, and whether ctx ended the loop.
//
// The run judges every row as AllVariants listed it, and a live bridge
// writes rows meanwhile: `bridge variants move` gives a row the path of
// its new home, a render rewrites a row whole. Through the unconditional
// DeleteVariant such a row was deleted on a verdict about the row it used
// to be (backlog B250, 2026-10-02): a moved row with its file intact at the
// move's destination, a rendered one with the rendition its render had
// just published. A changed row is not a failure, as a mismatched one is
// not: a `--gc` run from cron beside a move is a healthy state. The next
// run lists it as it is then. The VariantWatcher deletes the same way
// (backlog B204).
//
// Two cancellation shapes get different treatment (CodeRabbit Major
// round-3 on PR #217): a cancelled ctx returns interrupted at once,
// because falling through to the success summary would hide the
// operator's Ctrl-C from the exit code on the last row (the top-of-loop
// gate catches a cancellation only on the next row); a real DB fault is
// logged, counted, and the loop goes on (the legacy degrade policy).
// ErrVariantChanged is a definite answer, never a cancellation: the
// store returns it only for a DELETE that ran, matched nothing and
// committed.
func deleteMissingGCRows(ctx context.Context, stderr io.Writer, store gcVariantStore, missing []manifest.VariantRow) (removed, changed, failed int, interrupted bool) {
	for _, r := range missing {
		if ctx.Err() != nil {
			return removed, changed, failed, true
		}
		err := store.DeleteVariantIfUnchanged(ctx, r)
		switch {
		case err == nil:
			removed++
		case errors.Is(err, manifest.ErrVariantChanged):
			fmt.Fprintf(stderr, "keep %s / %s: the row changed after this run listed it (a render or a `bridge variants move` rewrote it); not deleted\n",
				r.SourcePath, r.VariantID)
			changed++
		case ctx.Err() != nil:
			return removed, changed, failed, true
		default:
			fmt.Fprintf(stderr, "delete orphan row %s / %s: %v\n", r.SourcePath, r.VariantID, err)
			failed++
		}
	}
	return removed, changed, failed, false
}

// gcVariantStore is the store as runGC uses it: the listing every verdict
// of the run is taken from, and the two writes its reverse sweep makes.
// *manifest.Store is the one production implementation. An interface so a
// test can act between the listing and the sweeps, where a live bridge's
// writers act on the same database: a render committing the row of a
// rendition it has just published, a `bridge variants move` rewriting a
// row the run has listed.
type gcVariantStore interface {
	AllVariants(ctx context.Context) ([]manifest.VariantRow, error)
	UpdateVariantSidecarPath(ctx context.Context, sourcePath, variantID, recorded, newSidecarPath string) error
	DeleteVariantIfUnchanged(ctx context.Context, v manifest.VariantRow) error
}

// Both sweeps run unconditionally under `--gc` because they share
// the same semantic: keep the on-disk inventory and the DB-row
// inventory consistent with each other. Splitting into separate
// flags would let operators run them out of order, which is fine
// for the forward sweep but the reverse sweep would re-introduce
// the very mismatch we're fixing.
//
// Refactored from a single 170-line body (CC 36 vs the 15 limit) into
// three helpers (`runGCForwardSweep` / `gcCheckOutputDirBeforeReverseSweep`
// / `runGCReverseSweep`). Behaviour is byte-identical; locked by the
// existing GC test suite.
// gcOptions carries `--gc`'s operator overrides and the configured
// relocation threshold into runGC.
type gcOptions struct {
	// allowEmpty lets the forward sweep proceed when no row references
	// any sidecar while the directory holds files it would remove
	// (--allow-empty; gcRefuseEmptyCatalog).
	allowEmpty bool
	// allowMassDelete lets the reverse sweep delete past the relocation
	// guard (--allow-mass-delete).
	allowMassDelete bool
	// allowMassOrphans lets the FORWARD sweep unlink past the mass-orphan
	// guard (--allow-mass-orphans). A separate flag from allowMassDelete
	// because the two guards answer different questions about different
	// things — rows the catalog can no longer find, versus files the
	// catalog never knew about — and the file half is the one that cannot
	// be undone.
	allowMassOrphans bool
	// allowPartialWalk lets the FORWARD sweep take its mass-orphan
	// verdict over the part of the tree its walk could list
	// (--allow-partial-walk). The check itself still runs over that part;
	// only the refusal of a partial walk is waived (gcRefusePartialWalk).
	allowPartialWalk bool
	// maxDeletePercent is cfg.VariantSweepMaxDeletePercent(), the
	// threshold the serve-time watcher applies and the one BOTH guards
	// read: an operator who raised it to allow a big row reap is saying
	// something about mass deletion, not about one direction of it.
	maxDeletePercent int
	// library is where the library lies by the settings read as the command
	// started (gcRefuseLibraryOverlap), and libraryNow reads them again for
	// the second question (gcRefuseLibraryOverlapNow). No override goes past
	// either. The commands set both; nil, libraryNow adds nothing to library.
	library    integrity.LibraryLayout
	libraryNow func() (integrity.LibraryLayout, error)
}

// runGC performs symmetric garbage collection on the variant store:
//
//  1. **Forward sweep** — walks `<dataDir>/transcoded/` and removes
//     any file that doesn't have a matching row in `track_variants`.
//     Companion to the proactive sidecar deletion in DeleteTrack;
//     catches sidecars that escape the proactive path (interrupted
//     DeleteTrack, manual SQL tampering, restored-from-backup
//     mismatch).
//
//  2. **Reverse sweep** — walks `track_variants` and removes any
//     row whose `sidecar_path` does not exist on disk. Closes the
//     "phantom variant" loop where the bridge advertises a variant
//     in `/v1/manifest`, iOS clients persist the ID and request it
//     on play, then every download attempt hits `410 Gone` because
//     the file was already removed (e.g. an earlier `bridge upscale`
//     pass switched the sidecar naming scheme — v1 64-char-hash to
//     v2 16-char-hash — without cleaning up the v1 DB rows). Without
//     this sweep, iOS clients pay a 410 round-trip on every fresh
//     play even after the stale-variant fallback ships (acoseac/1-bit
//     PR #351) — the next manifest rescan re-pulls the same dead ID
//     and the loop restarts.
//
// It is safe beside a running bridge (backlog B205, B250, 2026-10-02):
// every verdict is taken from one listing, which a live bridge's writers
// overtake, so the forward sweep removes no file modified less than
// integrity.OrphanGracePeriod before the run started (sampled before the
// listing), and the reverse sweep deletes a row only while it is still the
// row the listing returned.
//
// It removes no rendition and no row while a library root and the variants
// directory overlap (gcRefuseLibraryOverlap): asked first, before the scratch
// purge, and again right before the first unlink (gcRefuseLibraryOverlapNow),
// of the tree the walk visited too, because a link can lead elsewhere by then,
// and of the settings read again, because a running bridge can change them.
func runGC(ctx context.Context, stdout, stderr io.Writer, store gcVariantStore, outputDir, tempDir string, opts gcOptions) int {
	if gcRefuseLibraryOverlap(stderr, opts.library, outputDir) {
		return 1
	}
	// Then the DSD-render scratch: the crash-orphan case the render's
	// deferred remove cannot cover. Independent of the sidecar sweeps and
	// bounded to the bridge-owned subdirectory, so it runs whatever they
	// go on to report.
	if n, err := transcode.PurgeStaleRenderScratch(tempDir); err != nil {
		fmt.Fprintf(stderr, "render scratch purge: %v\n", err)
	} else {
		fmt.Fprintf(stdout, "GC render scratch: removed %d stale file(s).\n", n)
	}
	// The instant the forward sweep's grace is measured from, taken BEFORE
	// the listing: a file whose row committed just after it must still read
	// as recent once the classification and the walk are done, which on a
	// large tree over a network mount takes minutes.
	start := time.Now()
	allRows, err := store.AllVariants(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "list variants: %v\n", err)
		return 1
	}
	// The mount-loss guard first, before anything is classified or
	// unlinked: a variants directory that is missing, unreadable or holds
	// no rendition is what an unmounted volume looks like, and a run over
	// it can only delete rows (backlog B223).
	if code := gcRefuseUnavailableVariantsDir(stderr, outputDir, len(allRows), opts.allowMassDelete); code != 0 {
		return code
	}
	// The known set carries every path a row's file may have — the recorded
	// sidecar_path, its canonical and its previous one under outputDir —
	// folded and cleaned (integrity.KnownSidecarSet, shared with the background
	// orphan sweep). The fold is so the forward sweep can't delete a live
	// sidecar over a casing delta between the DB path and the on-disk
	// WalkDir path on a case-insensitive FS (Windows / macOS; mirrors
	// runAnalyzeGC, PR #395). The canonical spelling is so a database
	// copied to a host where the variants dir has a new path — every row
	// still naming the old one — does not read its own byte-identical
	// tree as 10,248 orphans and unlink the lot (2026-09-20).
	known := integrity.KnownSidecarSet(outputDir, integritySnapshotsFromRows(allRows))

	// The directory classification judges, taken from an open handle before
	// the first row. A volume that goes during the classification, or that
	// goes and comes back, is a different directory by the time a later row
	// reads as missing, and the reverse sweep deletes nothing classified
	// against the one that left (backlog B224).
	startDir, err := fsutil.DirIdentity(outputDir)
	if err != nil {
		fmt.Fprintf(stderr, "GC: refusing to run — cannot open variants directory (%q): %v. Nothing was unlinked and no row was removed.\n", outputDir, err)
		return 1
	}

	// Classify every row and ask the relocation guard BEFORE the forward
	// sweep unlinks anything — see gcRowVerdicts for why the order is
	// load-bearing. A change of directory stops the classification where
	// the watcher stops a tick: before the row that saw it is counted
	// missing, and before anything is unlinked.
	verdicts, changed := classifyGCRows(outputDir, allRows, startDir)
	if changed != "" {
		fmt.Fprintf(stderr, "GC: refusing to run — %s (%q). Nothing was unlinked and no row was removed.\n", changed, outputDir)
		return 1
	}
	if code := gcRefuseRelocationInProgress(stderr, outputDir, verdicts, len(allRows), opts); code != 0 {
		return code
	}

	// One walk, before anything is unlinked, so the empty-catalog and
	// mass-orphan guards can see the whole count — the same ordering, and
	// the same reason, as the relocation pre-flight above.
	inv, exitCode := gcTakeInventory(ctx, stderr, outputDir, known)
	if exitCode != 0 {
		return exitCode
	}
	// An empty catalog first, as in the background sweep: the mass-orphan
	// check refuses most of the same trees but none under its floor of
	// ten, and this one says what is actually wrong. Decided from the
	// inventory, so a directory holding nothing this sweep would remove
	// (empty folders, the filesystem's lost+found) is no refusal.
	if !opts.allowEmpty {
		massOrphansToo := !opts.allowMassOrphans &&
			integrity.MassOrphanRefusalFor(inv, len(allRows), opts.maxDeletePercent) != ""
		if code := gcRefuseEmptyCatalog(stderr, upscaleGCSweep, outputDir, inv, len(known), massOrphansToo); code != 0 {
			return code
		}
	}
	if code := gcRefuseMassOrphans(stderr, outputDir, inv, len(allRows), opts); code != 0 {
		return code
	}
	// Then the walk's own completeness: a verdict over part of the tree is
	// no verdict about the tree. After the mass-orphan check, whose advice
	// is the more urgent when the part the walk saw already refuses.
	if !opts.allowPartialWalk && !opts.allowMassOrphans {
		if code := gcRefusePartialWalk(stderr, "GC", outputDir, inv, len(allRows), opts.maxDeletePercent); code != 0 {
			return code
		}
	}

	if gcBeforeForwardSweep != nil {
		gcBeforeForwardSweep()
	}
	if changed := integrity.VariantsDirChanged(outputDir, startDir); changed != "" {
		fmt.Fprintf(stderr, "GC forward sweep: %s\n", gcUnlinkRefusal(changed, outputDir, false))
		return 1
	}
	if gcRefuseLibraryOverlapNow(stderr, opts, outputDir, inv.WalkedRoot) {
		return 1
	}
	_, _, failed, exitCode, renditionsUnlinked := runGCForwardSweep(ctx, stdout, stderr, inv, start, outputDir, startDir)
	if exitCode != 0 {
		return exitCode
	}
	if gcBeforeReverseDirCheck != nil {
		gcBeforeReverseDirCheck()
	}

	// The reverse guard is told how many renditions the forward sweep just
	// unlinked: a variants directory this run emptied of renditions is
	// explained, an unmounted one is not. See
	// gcCheckOutputDirBeforeReverseSweep.
	if exitCode := gcCheckOutputDirBeforeReverseSweep(stderr, outputDir, len(allRows), renditionsUnlinked, opts.allowMassDelete, startDir); exitCode != 0 {
		return exitCode
	}

	_, _, rowsFailed, exitCode := runGCReverseSweep(ctx, stdout, stderr, store, verdicts)
	if exitCode != 0 {
		return exitCode
	}
	if failed > 0 || rowsFailed > 0 {
		return 1
	}
	return 0
}

func matchesFilter(path, filter string) bool {
	if filter == "" {
		return true
	}
	return strings.Contains(path, filter)
}

func effectiveWorkerCount(flagValue int) int {
	if flagValue > 0 {
		return flagValue
	}
	n := runtime.NumCPU() - 1
	if n > 4 {
		n = 4
	}
	if n < 1 {
		n = 1
	}
	return n
}

// printSoxInstallHint surfaces per-OS install one-liners so the
// operator doesn't have to hunt for the right package name. Falls
// back to the generic README pointer when we don't know the OS
// hint by heart.
func printSoxInstallHint(w io.Writer) {
	switch runtime.GOOS {
	case "darwin":
		fmt.Fprint(w, "  brew install sox\n")
	case "linux":
		fmt.Fprint(w, "  Debian/Ubuntu:  sudo apt install sox\n")
		fmt.Fprint(w, "  Fedora:         sudo dnf install sox\n")
		fmt.Fprint(w, "  Arch:           sudo pacman -S sox\n")
	case "windows":
		fmt.Fprint(w, "  choco install sox.portable\n")
		fmt.Fprint(w, "  (or download from https://sourceforge.net/projects/sox/)\n")
	default:
		fmt.Fprint(w, "  Install `sox` via your platform's package manager, or see https://sox.sourceforge.net\n")
	}
}

// printSoxFormatHint surfaces per-OS one-liners for the narrower failure
// where sox IS installed but its build lacks FLAC support — the bridge
// forces `-t flac` for every conversion, so a FLAC-less sox fails at
// runtime. On Debian/Ubuntu FLAC ships in a separate plugin package
// (libsox-fmt-all); Fedora/Arch/brew/choco bundle it, so the fix there is a
// reinstall. Mirror of soxFormatHintForCurrentOS in internal/admin — keep
// the two in sync.
func printSoxFormatHint(w io.Writer) {
	switch runtime.GOOS {
	case "darwin":
		fmt.Fprint(w, "  brew reinstall sox   # the Homebrew bottle includes FLAC\n")
	case "linux":
		fmt.Fprint(w, "  Debian/Ubuntu:  sudo apt install libsox-fmt-all\n")
		fmt.Fprint(w, "  Fedora:         sudo dnf install sox        # bundles FLAC\n")
		fmt.Fprint(w, "  Arch:           sudo pacman -S sox          # bundles FLAC\n")
	case "windows":
		fmt.Fprint(w, "  choco install sox.portable\n")
		fmt.Fprint(w, "  (or download a full build from https://sourceforge.net/projects/sox/)\n")
	default:
		fmt.Fprint(w, "  Reinstall `sox` with FLAC support, or see https://sox.sourceforge.net\n")
	}
}

// soxUsable reports whether sox is usable for an offline-decode feature
// (upscale / analysis), from a probe's answer: present on PATH AND its
// build has FLAC support (the bridge forces `-t flac`, so a FLAC-less sox
// would fail every job at runtime). It takes the answer rather than
// probing, so serve's gates and its boot line judge one CACHED probe
// (soxToolchainCache) without re-forking.
//
// The conservative FormatsKnown gate is the contract: an unparseable
// `sox --help` is treated as FLAC-present, so a help-output reword can
// never disable a working install.
//
// `stderr` may be nil, for callers that only want the verdict — the live
// gates consult this on every request, and a line per consult would be
// the per-minute spam the SSDP send-suppression exists to prevent. The
// ONE boot-time caller passes a writer so an operator who enabled the
// feature without sox still gets told once, and the line says the gate
// is live: a sox installed later is picked up without a restart.
func soxUsable(info transcode.SoxInfo, err error, feature string, stderr io.Writer) bool {
	// "Stays off until", never "disabling": the gate is live, and a line
	// that reads as a demotion sent operators to restart the bridge after
	// installing sox, which it never needed (backlog B45; the console's
	// banners said the same until #1067).
	if err != nil {
		if stderr != nil {
			fmt.Fprintf(stderr, "%s: feature is enabled in bridge.yaml but sox is not available, so it stays off "+
				"until sox is installed (no restart needed): %v\n", feature, err)
		}
		return false
	}
	if info.FormatsKnown && !info.HasFLAC {
		if stderr != nil {
			fmt.Fprintf(stderr, "%s: feature is enabled in bridge.yaml but the installed sox build lacks FLAC support "+
				"(needed for the internal pipeline), so it stays off until a sox with FLAC is installed "+
				"(no restart needed)\n", feature)
		}
		return false
	}
	return true
}

// classifyDSDShape answers the two source-shape questions the DSD
// renditions add to the classifier, in one place so the parent stays
// under the repo's cognitive-complexity gate (that gate is why
// resolveCLITargetForKind was extracted in the first place, and the DSD
// arms put the parent back over it — SonarCloud go:S3776 on PR #865).
//
// Returns (isDSD, rejected). A rejection has already bumped `notPCM` —
// the accurate bucket for "this pipeline cannot take this source" —
// and the caller skips the track silently.
func classifyDSDShape(t manifest.Track, p runUpscaleParams, counters *upscaleSkipCounters) (isDSD, rejected bool) {
	isDSD = t.IsDSD != nil && *t.IsDSD
	// DSD is refused for `upscale` unconditionally — there is no PCM
	// rate to raise on a 1-bit delta-sigma stream — and admitted for
	// `optimize` / `pcm` only under this run's caps. Without the caps
	// (the default, and every pre-rendition bridge) this is
	// byte-for-byte the old unconditional refusal.
	if isDSD && !cliDSDKindAdmits(t, p) {
		counters.notPCM++
		return isDSD, true
	}
	// The inverse: a non-DSD source is never a `pcm` candidate. The
	// faithful tier exists to give a DSD track a PCM form, and a PCM
	// source already has one. Skipped, never an error — a
	// `bridge render --filter <album>` over a mixed folder renders its
	// DSD tracks and passes over the rest, mirroring
	// buildPCMRenderCandidates.
	if !isDSD && p.kind == transcode.JobKindPCMRender {
		counters.notPCM++
		return isDSD, true
	}
	return isDSD, false
}

// applyDSDSpecFacts stamps the render facts the chain and the pool
// consume: the flag that selects the two-stage chain and the DSD variant
// family, the compression tag that budgets a DST decode, and the
// geometry that sizes Stage A scratch and grades the decode's
// completeness when ffprobe reports no duration. Absent values stay
// zero — "unknown", which every consumer falls back from.
func applyDSDSpecFacts(spec *transcode.JobSpec, t manifest.Track) {
	spec.SourceIsDSD = true
	spec.SourceCompression = t.Compression
	if t.Channels != nil {
		spec.SourceChannels = *t.Channels
	}
	if t.Duration != nil {
		spec.SourceDurationSec = *t.Duration
	}
}

// cliDSDKindAdmits answers whether THIS run's kind and caps admit a DSD
// source, delegating to the same transcode predicates the coordinator's
// walks and the auto-optimize sweeper use. Keeping the CLI on those
// functions rather than a local reading is what stops the two answers
// drifting — a source the sweep renders and the CLI refuses (or the
// reverse) is the drift this indirection exists to prevent.
func cliDSDKindAdmits(t manifest.Track, p runUpscaleParams) bool {
	rate := 0
	if t.SampleRate != nil {
		rate = int(*t.SampleRate)
	}
	switch p.kind {
	case transcode.JobKindOptimize:
		return transcode.OptimizeEligibleFor(t.Path, t.Codec, rate, 1, true, t.Compression, p.dsdCaps)
	case transcode.JobKindPCMRender:
		return transcode.PCMRenderEligible(t.Path, t.Codec, true, rate, t.Compression, p.dsdCaps)
	default:
		// `upscale`: never. A 1-bit delta-sigma stream has no PCM rate
		// to raise, which is why EnqueueOne refuses it server-side too.
		return false
	}
}

// ffmpegDSDCLIReady is soxCLIReady's counterpart for the render command:
// the DSD chain decodes through ffmpeg, so a missing binary or a build
// without the decoders must refuse BEFORE the batch walks the library
// rather than failing every job. Returns the caps on success so the run
// probes once (the CLI is one-shot; the server's 30 s snapshot buys it
// nothing) and `dst` rides along, since a build with the dsd_* decoders
// and no `dst` renders plain DSF/DFF perfectly and skips only
// DST-compressed DSDIFF — a warning, never a refusal.
func ffmpegDSDCLIReady(ctx context.Context, stderr io.Writer) (transcode.DSDRenderCaps, bool) {
	info, err := transcode.ProbeFFmpeg(ctx)
	if err != nil {
		if errors.Is(err, transcode.ErrFFmpegMissing) {
			fmt.Fprintf(stderr, "%v\n\nThe DSD → PCM renditions decode through ffmpeg. Install it:\n", err)
			printFFmpegInstallHint(stderr)
		} else {
			fmt.Fprintf(stderr, "ffmpeg precheck: %v\n", err)
		}
		return transcode.DSDRenderCaps{}, false
	}
	if !info.HasDSD {
		fmt.Fprint(stderr, "ffmpeg is installed but this build does not carry all four DSD decoders\n"+
			"(dsd_lsbf, dsd_lsbf_planar, dsd_msbf, dsd_msbf_planar), so no DSD track can be rendered.\n"+
			"Check with `ffmpeg -hide_banner -decoders | grep dsd_`, then reinstall a stock package:\n")
		printFFmpegInstallHint(stderr)
		return transcode.DSDRenderCaps{}, false
	}
	if !info.HasDST {
		fmt.Fprint(stderr, "Note: this ffmpeg has no `dst` decoder, so DST-compressed DSDIFF will be skipped.\n"+
			"Plain DSF / DFF renders normally.\n")
	}
	return transcode.DSDRenderCaps{Enabled: true, DecodeDSD: true, DecodeDST: info.HasDST}, true
}

// printFFmpegInstallHint mirrors printSoxInstallHint. Every stock package
// carries the dsd_* and dst decoders, so the plain package name is the
// whole instruction — there is no ffmpeg equivalent of sox's separate
// FLAC-handler split.
func printFFmpegInstallHint(w io.Writer) {
	switch runtime.GOOS {
	case "darwin":
		fmt.Fprint(w, "  brew install ffmpeg\n")
	case "linux":
		fmt.Fprint(w, "  Debian/Ubuntu:  sudo apt install ffmpeg\n")
		fmt.Fprint(w, "  Fedora:         sudo dnf install ffmpeg\n")
		fmt.Fprint(w, "  Arch:           sudo pacman -S ffmpeg\n")
	case "windows":
		fmt.Fprint(w, "  choco install ffmpeg\n")
	default:
		fmt.Fprint(w, "  Install `ffmpeg` via your platform's package manager, or see https://ffmpeg.org\n")
	}
}

// soxCLIReady is the CLI-side sox preflight shared by `bridge upscale`,
// `bridge optimize`, and `bridge analyze`: it checks sox is present AND its
// build has FLAC support, printing the appropriate install / format hint to
// stderr on failure and returning false so the caller can exit. featureNeed
// completes the sentence "…lacks FLAC support, which <featureNeed>." The
// conservative FormatsKnown gate matches soxUsable. Extracted so the
// per-subcommand call sites stay one line (and keeps analyzeCmd under the
// cognitive-complexity budget).
func soxCLIReady(ctx context.Context, stderr io.Writer, featureNeed string) bool {
	info, err := transcode.ProbeSox(ctx)
	if err != nil {
		if errors.Is(err, transcode.ErrSoxMissing) {
			fmt.Fprintf(stderr, "%v\n\nInstall sox:\n", err)
			printSoxInstallHint(stderr)
		} else {
			fmt.Fprintf(stderr, "sox precheck: %v\n", err)
		}
		return false
	}
	if info.FormatsKnown && !info.HasFLAC {
		fmt.Fprintf(stderr, "sox is installed but its build lacks FLAC support, which %s.\n\nFix:\n", featureNeed)
		printSoxFormatHint(stderr)
		return false
	}
	return true
}
