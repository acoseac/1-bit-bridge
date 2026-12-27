package transcode

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// soxThatReads builds a SoxInfo whose format list is exactly `formats`, i.e. a
// build that CAN read those and nothing else.
func soxThatReads(formats ...string) SoxInfo {
	return SoxInfo{FormatsKnown: true, HasFLAC: true, Formats: formats}
}

func TestDecodeRouteFor(t *testing.T) {
	stock := soxThatReads("flac", "wav", "aiff", "mp3", "vorbis")
	withMP4 := soxThatReads("flac", "wav", "mp4", "m4a")
	// A hypothetical sox build that CLAIMS a dsf reader: DSD must still
	// never go sox-direct.
	withDSF := soxThatReads("flac", "wav", "dsf")

	cases := []struct {
		name string
		info SoxInfo
		ff   FFmpegInfo
		path string
		want decodeRoute
		why  string
	}{
		{"flac goes direct even with ffmpeg present", stock, ffPresentNoDSD(), "/l/a.flac", routeSoxDirect,
			"the fallback widens coverage; it must never change how a working source is decoded"},
		{"flac goes direct even with DSD decoders present", stock, ffWithDSD(), "/l/a.flac", routeSoxDirect, ""},
		{"alac routes to ffmpeg", stock, ffPresentNoDSD(), "/l/a.m4a", routeFFmpegPipe, ""},
		{"alac without ffmpeg is refused", stock, ffAbsent(), "/l/a.m4a", routeNone,
			"an honest refusal, the pre-fix behaviour"},
		{"a sox build WITH mp4 still goes direct", withMP4, ffPresentNoDSD(), "/l/a.m4a", routeSoxDirect,
			"sox-direct wins whenever sox can read it"},
		{"uppercase extension routes", stock, ffPresentNoDSD(), "/l/A.M4A", routeFFmpegPipe, ""},
		// An extension absent from soxFormatsForExt is CanDecode's OTHER
		// documented fail-open, so it reaches sox and gets sox's own
		// diagnostic. The fallback must not quietly claim it.
		{"an unlisted extension still fails open to sox", stock, ffPresentNoDSD(), "/l/a.wma", routeSoxDirect,
			"CanDecode fails open for extensions its map does not cover; the fallback does not change that"},
		// FormatsKnown=false is CanDecode's documented fail-open: an
		// unparseable `sox --help` must never disable a working install.
		{"unparseable sox help fails open to direct", SoxInfo{}, ffAbsent(), "/l/a.m4a", routeSoxDirect,
			"fail-open is the whole point of FormatsKnown=false"},

		// --- DSD: ffmpeg or nothing, and only with the decoders seen. ---
		{"dsf routes to the DSD pipe when ffmpeg has the decoders", stock, ffWithDSD(), "/l/a.dsf", routeFFmpegDSDPipe, ""},
		{"dff routes to the DSD pipe when ffmpeg has the decoders", stock, ffWithDSD(), "/l/a.dff", routeFFmpegDSDPipe, ""},
		{"uppercase DFF routes", stock, ffWithDSD(), "/l/A.DFF", routeFFmpegDSDPipe, ""},
		{"dsf is refused when ffmpeg lacks the DSD decoders", stock, ffPresentNoDSD(), "/l/a.dsf", routeNone,
			"fail CLOSED: a build without dsd_* fails mid-job after a lane was claimed"},
		{"dsf is refused when ffmpeg is absent", stock, ffAbsent(), "/l/a.dsf", routeNone, ""},
		{"dsf is refused when the probe was unparseable", stock, FFmpegInfo{}, "/l/a.dsf", routeNone,
			"DecodersKnown=false grants nothing — the opposite posture from sox's fail-open"},
		{"dsf never goes sox-direct even when sox lists dsf", withDSF, ffWithDSD(), "/l/a.dsf", routeFFmpegDSDPipe,
			"the DSD chain was measured against ffmpeg's decoder; a sox reader is not a substitute"},
		{"dsf with a sox that lists dsf but no ffmpeg is still refused", withDSF, ffAbsent(), "/l/a.dsf", routeNone,
			"a sox dsf reader must not become a back door into the DSD chain"},
		// The unparseable-sox fail-open must not leak into the DSD class.
		{"unparseable sox help does not open DSD", SoxInfo{}, ffAbsent(), "/l/a.dsf", routeNone,
			"CanDecode's fail-open is for sox-readable shapes; DSD is decided by the ffmpeg probe alone"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := decodeRouteFor(tc.info, tc.ff, tc.path); got != tc.want {
				t.Errorf("decodeRouteFor(%q) = %v, want %v\n%s", tc.path, got, tc.want, tc.why)
			}
		})
	}
}

// ffPresentNoDSD is an ffmpeg whose binaries are on PATH and whose listing
// parsed, but which was built without the DSD decoders.
func ffPresentNoDSD() FFmpegInfo {
	return FFmpegInfo{Path: "/usr/bin/ffmpeg", DecodersKnown: true, Decoders: []string{"aac", "alac", "flac"}}
}

// ffWithDSD is an ffmpeg carrying every decoder the render needs.
func ffWithDSD() FFmpegInfo {
	return FFmpegInfo{Path: "/usr/bin/ffmpeg", DecodersKnown: true,
		Decoders: append([]string{"aac", "alac", "flac", dstDecoderName}, dsdDecoderNames...),
		HasDSD:   true, HasDST: true}
}

// ffAbsent is a host with neither binary.
func ffAbsent() FFmpegInfo {
	return FFmpegInfo{MissingBinaries: []string{"ffmpeg", "ffprobe"}}
}

// TestCanDecodeViaCoversTheFallback pins that the four eligibility call sites
// — all of which funnel through CanDecodeVia — gained ALAC coverage without
// each having to learn about ffmpeg.
func TestCanDecodeViaCoversTheFallback(t *testing.T) {
	stock := func() (SoxInfo, error) { return soxThatReads("flac", "wav"), nil }

	withFFmpeg(t, true)
	if !CanDecodeVia(stock, "/l/a.m4a") {
		t.Error("with ffmpeg present, an ALAC source must be decodable — the gate would " +
			"otherwise refuse work the pipeline can now do")
	}
	withFFmpeg(t, false)
	if CanDecodeVia(stock, "/l/a.m4a") {
		t.Error("without ffmpeg an ALAC source must still be refused honestly")
	}
	// The pre-existing contract is untouched in both directions.
	for _, present := range []bool{true, false} {
		withFFmpeg(t, present)
		if !CanDecodeVia(stock, "/l/a.flac") {
			t.Errorf("ffmpeg=%v: FLAC must stay decodable", present)
		}
	}
}

// withFFmpeg forces the toolchain probe present or absent for one test.
func withFFmpeg(t *testing.T, present bool) {
	t.Helper()
	oldFF, oldFP := ffmpegLookPath, ffprobeLookPath
	resetFFmpegSnapshotForTest()
	t.Cleanup(func() {
		ffmpegLookPath, ffprobeLookPath = oldFF, oldFP
		resetFFmpegSnapshotForTest()
	})
	if present {
		ffmpegLookPath = func() (string, error) { return "/usr/bin/ffmpeg", nil }
		ffprobeLookPath = func() (string, error) { return "/usr/bin/ffprobe", nil }
		return
	}
	ffmpegLookPath = func() (string, error) { return "", errors.New("not found") }
	ffprobeLookPath = func() (string, error) { return "", errors.New("not found") }
}

// TestFFmpegAvailableNeedsBothBinaries — ffprobe is not optional: without it
// the raw pipe cannot be told the source rate, and the completeness guard has
// nothing to compare against.
func TestFFmpegAvailableNeedsBothBinaries(t *testing.T) {
	missing := func() (string, error) { return "", errors.New("nope") }
	present := func() (string, error) { return "/usr/bin/x", nil }
	old1, old2 := ffmpegLookPath, ffprobeLookPath
	t.Cleanup(func() { ffmpegLookPath, ffprobeLookPath = old1, old2 })

	for _, tc := range []struct {
		name   string
		ff, fp func() (string, error)
		want   bool
	}{
		{"both present", present, present, true},
		{"ffmpeg only", present, missing, false},
		{"ffprobe only", missing, present, false},
		{"neither", missing, missing, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ffmpegLookPath, ffprobeLookPath = tc.ff, tc.fp
			if got := FFmpegAvailable(); got != tc.want {
				t.Errorf("FFmpegAvailable() = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestDecodeLengthDisagreesIsTwoSided is the load-bearing one.
//
// A LOWER-than-actual input rate makes the output LONGER, not shorter —
// measured: a 44.1 kHz source described to sox as 22050 produced exactly 2.0x
// the duration. A lower-bound-only guard (which is the natural thing to write,
// and what internal/analyze correctly uses for its own purpose) accepts that
// and commits a half-speed variant. Both bounds are required here.
func TestDecodeLengthDisagreesIsTwoSided(t *testing.T) {
	cases := []struct {
		name             string
		source, produced float64
		want             bool
	}{
		{"exact match", 8.0, 8.0, false},
		{"complete decode, sub-tolerance jitter", 8.0, 7.99, false},
		{"half-truncated faststart m4a (measured 0.488)", 8.0, 3.901, true},
		{"just inside the lower bound", 100, 98.5, false},
		{"just outside the lower bound", 100, 97.5, true},
		// The upper half. Without it these are ACCEPTED.
		{"input rate declared too low doubles the duration", 8.0, 16.0, true},
		{"just outside the upper bound", 100, 102.5, true},
		{"just inside the upper bound", 100, 101.5, false},
		// Unknown on either side is never a rejection.
		{"unknown source duration", 0, 4.0, false},
		{"unknown produced duration", 8.0, 0, false},
		{"both unknown", 0, 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := decodeLengthDisagrees(tc.source, tc.produced); got != tc.want {
				t.Errorf("decodeLengthDisagrees(%v, %v) = %v, want %v", tc.source, tc.produced, got, tc.want)
			}
		})
	}
}

func TestParseProbeDuration(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want float64
	}{
		{"8.000000", 8},
		{" 12.5 \n", 12.5},
		{"N/A", 0},
		{"", 0},
		{"0", 0},
		{"-3", 0},
		{"inf", 0},
		{"NaN", 0},
	} {
		if got := parseProbeDuration(tc.in); got != tc.want {
			t.Errorf("parseProbeDuration(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

// TestSoxArgsFromSharesOneChain pins that the piped route differs from the
// direct one ONLY in its input description — so a sidecar produced through
// ffmpeg is the same transform applied to the same samples.
func TestSoxArgsFromSharesOneChain(t *testing.T) {
	j := JobSpec{
		SourceAbsPath: "/lib/a.m4a", SourceLibraryRel: "a.m4a",
		TargetSampleRate: 176400, TargetBits: 24, Quality: QualityVeryHigh,
		OutputDir: t.TempDir(), Kind: JobKindUpscale,
	}
	direct, directSettings, _, directTmp := j.soxArgsFrom(j.directInput(), "sox")
	piped, pipedSettings, _, pipedTmp := j.soxArgsFrom(
		soxStdinInputArgs(sourceGeometry{SampleRate: 44100, Channels: 2}), "ffmpeg+sox")

	// Compare from the FLAC output marker onward, with each route's own temp
	// path (which carries a fresh per-call token) replaced by a placeholder.
	// Cutting on the first "-b" would find the RAW stream's bit depth on the
	// piped side and compare different things — the bug that first caught this.
	d := chainFromFLACMarker(t, direct, directTmp)
	p := chainFromFLACMarker(t, piped, pipedTmp)
	if !slices.Equal(d, p) {
		t.Errorf("the effects chain must be identical on both routes\ndirect: %q\npiped:  %q", d, p)
	}
	scratch := renderScratchDir(j.TempDir)
	for _, args := range [][]string{direct, piped} {
		if len(args) < 3 || args[0] != "--temp" || args[1] != scratch || args[2] != "-G" {
			t.Errorf("argv head = %v, want --temp %s -G", args, scratch)
		}
	}
	if got := direct[3:5]; !slices.Equal(got, []string{"--no-glob", j.SourceAbsPath}) {
		t.Errorf("direct route input = %q, want --no-glob and the source path", got)
	}
	if !strings.Contains(strings.Join(piped, " "), "-t raw -e float -b 32 -L -r 44100 -c 2 - -b 24") {
		t.Errorf("piped route must describe the headerless stream: %v", piped)
	}
	const wantDirect = `{"resampler":"sox","decoder":"sox","quality":"very-high","rateFlag":"-v","phase":"linear","targetRate":176400,"targetBits":24,"guard":true,"schemaVersion":"v2"}`
	const wantPiped = `{"resampler":"sox","decoder":"ffmpeg+sox","quality":"very-high","rateFlag":"-v","phase":"linear","targetRate":176400,"targetBits":24,"guard":true,"schemaVersion":"v2"}`
	if directSettings != wantDirect {
		t.Errorf("direct settings = %s, want %s", directSettings, wantDirect)
	}
	if pipedSettings != wantPiped {
		t.Errorf("piped settings = %s, want %s", pipedSettings, wantPiped)
	}
	for _, settings := range []string{directSettings, pipedSettings} {
		if strings.Contains(settings, scratch) || strings.Contains(settings, "--temp") {
			t.Errorf("settings names the temp dir: %s", settings)
		}
	}
}

// chainFromFLACMarker returns the argv from `-t flac` onward with tmpPath
// swapped for a stable placeholder, so two routes' chains are comparable
// despite each call minting its own temp token.
func chainFromFLACMarker(t *testing.T, args []string, tmpPath string) []string {
	t.Helper()
	for i := range args {
		if args[i] == "-t" && i+1 < len(args) && args[i+1] == "flac" {
			out := slices.Clone(args[i:])
			for k, v := range out {
				if v == tmpPath {
					out[k] = "<tmp>"
				}
			}
			return out
		}
	}
	t.Fatalf("no `-t flac` in %v", args)
	return nil
}

// TestSettingsRecordTheDecoderThatRan — the settings blob is the forensic
// record of what produced a sidecar, so it must name the decoder the run
// actually used. It comes back FROM RunSox rather than being rebuilt by the
// persist site, which cannot know the route.
func TestSettingsRecordTheDecoderThatRan(t *testing.T) {
	j := JobSpec{SourceAbsPath: "/lib/a.m4a", TargetSampleRate: 176400, TargetBits: 24,
		Quality: QualityVeryHigh, OutputDir: t.TempDir(), Kind: JobKindUpscale}
	_, direct, _, _ := j.soxArgsFrom([]string{j.SourceAbsPath}, routeSoxDirect.String())
	_, piped, _, _ := j.soxArgsFrom(nil, routeFFmpegPipe.String())
	if !strings.Contains(direct, `"decoder":"sox"`) {
		t.Errorf("direct settings must name sox: %s", direct)
	}
	if !strings.Contains(piped, `"decoder":"ffmpeg+sox"`) {
		t.Errorf("piped settings must name the pipe: %s", piped)
	}
}

// TestDecodeClassForExtIsExactlyTheTwoFamilies pins the allowlist directly.
// It is deliberately NOT "route whatever sox refused": the upstream gates
// already exclude lossy, so anything else reaching a refusal is a shape
// neither decoder was chosen for, and handing it to ffmpeg turns an honest
// "sox can't read this" into a mysterious mid-job failure. Two families,
// each with a measured chain behind it, and nothing else.
func TestDecodeClassForExtIsExactlyTheTwoFamilies(t *testing.T) {
	want := map[string]decodeClass{
		".m4a": classMP4, ".mp4": classMP4, ".m4b": classMP4, ".m4p": classMP4,
		".dsf": classDSD, ".dff": classDSD,
	}
	for ext, class := range decodeClassForExt {
		if want[ext] != class {
			t.Errorf("%q is routable as %v but is in neither family — widening this set "+
				"is a deliberate act, not a side effect", ext, class)
		}
	}
	for ext, class := range want {
		if decodeClassForExt[ext] != class {
			t.Errorf("%q must be class %v (got %v)", ext, class, decodeClassForExt[ext])
		}
	}
	if decodeClassOf("/l/a.flac") != classSoxOnly || decodeClassOf("/l/A.DSF") != classDSD {
		t.Error("decodeClassOf must be case-insensitive on the extension and default to sox-only")
	}
}

// TestRunSoxDoesNotProbePerJobForSoxReadableSources pins RunSox's documented
// performance contract — "we don't repeat the probe here so a worker-pool body
// doesn't pay the LookPath cost per iteration".
//
// ProbeSox is a fork+exec (measured 7.9 ms against FFmpegAvailable's 17 µs),
// so probing unconditionally would put 1,338 needless process spawns on an
// auto-optimize backlog of that size. Only the MP4 and DSD families can route
// anywhere but sox-direct; everything else must behave exactly as it did
// before the fallback existed.
func TestRunSoxDoesNotProbePerJobForSoxReadableSources(t *testing.T) {
	for _, tc := range []struct {
		path string
		want bool
	}{
		{"/l/a.flac", false},
		{"/l/a.wav", false},
		{"/l/a.mp3", false},
		{"/l/a.aiff", false},
		{"/l/a.dsf", true},
		{"/l/a.dff", true},
		{"/l/A.DSF", true},
		{"/l/a.m4a", true},
		{"/l/A.M4A", true},
		{"/l/a.mp4", true},
		{"/l/a.m4b", true},
		{"/l/a.m4p", true},
	} {
		if got := needsDecodeRouting(tc.path); got != tc.want {
			t.Errorf("needsDecodeRouting(%q) = %v, want %v — a false here costs a "+
				"fork+exec on every job of that kind", tc.path, got, tc.want)
		}
	}
}
