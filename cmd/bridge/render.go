package main

// `bridge render` — the faithful DSD → PCM tier. Third sibling of
// `bridge upscale` and `bridge optimize`: all three invoke
// `runUpscaleBatch` over the same classifier and worker pool, and the
// kind on `runUpscaleParams` switches the eligibility predicate, the
// target resolver and the JobSpec.Kind that drives `VariantID()`.
//
// Eligibility is `transcode.PCMRenderEligible` — DSF / DFF only, on a
// family rate, not an SACD virtual path, and DST-compressed only when
// this ffmpeg carries the `dst` decoder. The target is
// `TargetRateForPCMRender` (44.1-family → 176400, 48-family → 192000) at
// a uniform 24 bits, mirroring `pcm-v2-<rate>-24`.
//
// The COMPACT tier is not here: `optimized-dsd-v2-<44100|48000>-16` is
// built by `bridge optimize`, which admits DSD sources under the same
// `upscale.dsdRender.enabled` flag. One decode recipe, two commands,
// split by which tier the operator wants — the same split the server has
// between the auto-optimize sweep (compact) and the app's on-demand
// request (faithful).
//
// Operator usage:
//   bridge render                        # every eligible DSD track
//   bridge render --filter "Kind of Blue" # path-scoped
//   bridge render --dry-run              # preview without decoding
//   bridge render --gc                   # shares the upscale GC sweep:
//                                          a rendition no row names is
//                                          reclaimed, every family, and
//                                          a foreign file is left

import (
	"context"
	"flag"
	"fmt"
	"io"

	"github.com/acoseac/1-bit-bridge/internal/transcode"
)

func renderCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("render", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", configFlagUsage)
	quality := fs.String("quality", "very-high", "SoX resampler preset (very-high|high|medium)")
	workers := fs.Int("workers", 0, "concurrent render pipelines; 0 = min(NumCPU-1, 4)")
	filter := fs.String("filter", "", "case-sensitive substring filter on track path (empty = all)")
	dryRun := fs.Bool("dry-run", false, "list candidates without rendering")
	force := fs.Bool("force", false, "re-render even if a fresh sidecar already exists")
	gc := fs.Bool("gc", false, "remove orphan rendition files (either layout, no DB row) and leave every other file, AND remove orphan DB rows (rows with no on-disk sidecar); skips rendering. Shares the upscale GC path, which is prefix-agnostic — every variant family is preserved. Refuses, whatever the other flags, while a library folder and the variants directory overlap.")
	allowEmpty := fs.Bool("allow-empty", false, "with --gc: proceed even when no variant row references any sidecar (the library really was emptied); refused by default, because an empty catalog makes every rendition on disk look like an orphan")
	allowMassDelete := fs.Bool("allow-mass-delete", false, gcAllowMassDeleteUsage)
	allowMassOrphans := fs.Bool("allow-mass-orphans", false, "with --gc: unlink sidecar files no row references even when there are more of them than the catalog has rows in total (the files really are junk); refused by default, because that shape is a catalog that lost its index, and an unlinked rendition cannot be re-derived from disk")
	allowPartialWalk := fs.Bool("allow-partial-walk", false, gcAllowPartialWalkUsage)
	if !parseTranscodeArgs(fs, "render", args, stderr) {
		return 2
	}

	// The operator flag is read BEFORE bootstrapTranscodeCmd, which
	// probes sox. On a host with no sox AND the feature off, bootstrap
	// would answer "install sox" — sending the operator to install a
	// toolchain for a feature they never enabled, then telling them it
	// is disabled on the second run. The flag's absence is a
	// CONFIGURATION answer and it is a pure file read, so it comes
	// first. (CI caught this: the refusal test passes on a host with sox
	// and fails on one without — the ordering was only ever visible
	// there.) `bridge optimize` keeps its shipped order deliberately;
	// changing an existing command's exit code on a sox-less host is not
	// this PR's business.
	//
	// A config error falls THROUGH to bootstrap rather than being
	// reported here, so the message and exit code stay in one place.
	if !*gc {
		if cfg, _, err := loadCLIConfig(*configPath); err == nil && !cfg.Upscale.DSDRender.Enabled {
			fmt.Fprint(stderr, "DSD → PCM renditions are disabled in bridge.yaml (`upscale.dsdRender.enabled: false`).\n"+
				"Set `upscale.dsdRender.enabled: true` and re-run. Enabling it also lets the\n"+
				"auto-optimize sweep build the compact DSD tier, which reads every DSD source once.\n")
			return 2
		}
	}

	r, exitCode := bootstrapTranscodeCmd(ctx, stderr, "render", *configPath, *quality, *gc)
	if r == nil {
		return exitCode
	}
	defer r.store.Close()

	if *gc {
		// Prefix-agnostic path-equality against the DB rows, so upscaled-,
		// optimized-, optimized-dsd- and pcm- sidecars are all preserved.
		// Deliberately NOT gated on the feature flag: cleanup must work on
		// a bridge whose operator has just turned the feature off.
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
	// Then the toolchain. Refusing HERE — before the library walk — is
	// the difference between one honest message and one failed job per
	// DSD track.
	caps, ok := ffmpegDSDCLIReady(ctx, stderr)
	if !ok {
		return 1
	}

	return runUpscaleBatch(ctx, stdout, stderr, r.store, r.cfg, r.resolver, runUpscaleParams{
		// targetRateFlag + targetBits are ignored for pcm: the classifier
		// derives both per track from the source's DSD family. Zero
		// values so a future fall-through surfaces as a regression
		// rather than silently rendering at a default.
		targetRateFlag: "",
		targetBits:     0,
		quality:        r.quality,
		workers:        effectiveWorkerCount(*workers),
		filter:         *filter,
		dryRun:         *dryRun,
		force:          *force,
		outputDir:      r.outputDir,
		kind:           transcode.JobKindPCMRender,
		dsdCaps:        caps,
		tempDir:        r.tempDir,
	})
}
