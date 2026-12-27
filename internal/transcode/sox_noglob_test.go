package transcode

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// sox expands wildcards in the file names it is given: a [1].flac had its
// neighbour a 1.flac read in its place, and Why?.flac was read together with
// Why!.flac (backlog B1828). The tests here and in sox_noglob_unix_test.go
// hold --no-glob to every file name this package gives sox, and to nothing
// else.

// soxList is one argument list this package gives sox, the file names in it,
// and the list as it was before --no-glob, written out.
type soxList struct {
	name                string
	args, files, before []string
}

// soxLists is every list with a builder of its own, for a job whose source,
// output and temp directories are called dir and whose file is called file.
func soxLists(dir, file string) []soxList {
	j := JobSpec{SourceAbsPath: "/lib/" + dir + "/" + file, SourceLibraryRel: dir + "/" + file, OutputDir: "/out/" + dir,
		TempDir: "/temp/" + dir, TargetSampleRate: 88200, TargetBits: 24, Quality: QualityVeryHigh}
	geo := sourceGeometry{SampleRate: 44100, Channels: 2}
	src, temp := j.SourceAbsPath, renderScratchDir(j.TempDir)
	scratch := temp + "/tok.stageA.sox"
	direct, _, _, out := j.SoxArgs()
	piped, _, _, pipedOut := j.soxArgsFrom(soxStdinInputArgs(geo), routeFFmpegPipe.String())
	return []soxList{
		{"SoxArgs", direct, []string{src, out}, []string{"--temp", temp, "-G", src,
			"-b", "24", "-t", "flac", out, "rate", "-v", "-L", "88200", "dither", "-s"}},
		{"soxArgsFrom, piped", piped, []string{pipedOut}, []string{"--temp", temp, "-G",
			"-t", "raw", "-e", "float", "-b", "32", "-L", "-r", "44100", "-c", "2", "-",
			"-b", "24", "-t", "flac", pipedOut, "rate", "-v", "-L", "88200", "dither", "-s"}},
		{"dsdStageAArgs", j.dsdStageAArgs(geo, temp, scratch), []string{scratch}, []string{"--temp", temp,
			"-t", "raw", "-e", "float", "-b", "32", "-L", "-r", "44100", "-c", "2", "-",
			"-e", "signed", "-b", "32", "-t", "sox", scratch, "rate", "-v", "-L", "88200"}},
		{"dsdStageCArgs", j.dsdStageCArgs(temp, scratch, out, 6), []string{scratch, out}, []string{"--temp", temp, scratch,
			"-b", "24", "-t", "flac", out, "gain", "6.0000", "dither", "-s"}},
	}
}

// checkNoGlob asserts that args holds each of files once, with --no-glob
// directly before it or before the `-t <type>` it follows, and no --no-glob
// beyond those, so none before the `-` of standard input.
func checkNoGlob(t *testing.T, args, files []string) {
	t.Helper()
	for _, f := range files {
		i := slices.Index(args, f)
		if i < 0 || slices.Contains(args[i+1:], f) {
			t.Errorf("%q is not in the list once: %q", f, args)
			continue
		}
		if i > 1 && args[i-2] == "-t" {
			i -= 2
		}
		if i == 0 || args[i-1] != "--no-glob" {
			t.Errorf("sox expands %q, which has no --no-glob before it: %q", f, args)
		}
	}
	if n := len(args) - len(withoutNoGlob(args)); n != len(files) {
		t.Errorf("--no-glob stands %d times, want one for each of the %d file names and none for standard input: %q",
			n, len(files), args)
	}
}

// withoutNoGlob is args as they were before the option.
func withoutNoGlob(args []string) []string {
	return slices.DeleteFunc(slices.Clone(args), func(a string) bool { return a == "--no-glob" })
}

func TestSoxTakesEveryFileNameAfterNoGlob(t *testing.T) {
	for _, l := range soxLists("W?ld [1] *", "a [1]?*.flac") {
		t.Run(l.name, func(t *testing.T) { checkNoGlob(t, l.args, l.files) })
	}
}

// TestNoGlobIsAllThatIsNewInSoxsArguments guards the audio and the cache: for
// names without a wildcard each list is the one sox was given before, plus
// the option, and the settings text stored with a rendition is unchanged to
// the byte. It passed before the option too.
func TestNoGlobIsAllThatIsNewInSoxsArguments(t *testing.T) {
	for _, l := range soxLists("Album", "01.flac") {
		if rest := withoutNoGlob(l.args); !slices.Equal(rest, l.before) {
			t.Errorf("%s without --no-glob = %q, want %q", l.name, rest, l.before)
		}
	}
	_, settings, _, _ := JobSpec{TargetSampleRate: 88200, TargetBits: 24, Quality: QualityVeryHigh}.SoxArgs()
	const want = `{"resampler":"sox","decoder":"sox","quality":"very-high","rateFlag":"-v","phase":"linear","targetRate":88200,"targetBits":24,"guard":true,"schemaVersion":"v2"}`
	if settings != want {
		t.Errorf("settings = %s, want %s", settings, want)
	}
}

// TestRunRendersTheFileItIsGivenAndNotItsNeighbour renders with the real sox
// half a second at 440 Hz whose name matches a neighbour of half a second at
// 880 Hz: the rendition's length and tone are the named file's. The second
// case is FLAC under a DSD file's name, for which a host without ffmpeg finds
// no decoder whatever its sox lists (routeNone), and Run hands sox the real
// path there too. The rendition's own name is plain, so reading it back
// expands nothing.
func TestRunRendersTheFileItIsGivenAndNotItsNeighbour(t *testing.T) {
	requireSox(t)
	withFFmpeg(t, false)
	for _, tc := range []struct{ name, file, neighbour, decoder string }{
		{"brackets", "a [1].flac", "a 1.flac", "sox"},
		{"brackets, no decoder found", "a [1].dsf", "a 1.dsf", "none"},
		{"question mark", "Why?.flac", "Why!.flac", "sox"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if runtime.GOOS == "windows" && strings.Contains(tc.file, "?") {
				t.Skip("no file name holds a question mark on Windows")
			}
			dir, made := t.TempDir(), filepath.Join(t.TempDir(), "made.flac")
			for name, hz := range map[string]string{tc.file: "440", tc.neighbour: "880"} {
				// Renamed by Go: sox expands the name it writes to as well.
				runTool(t, "sox", "-n", "-r", "44100", "-c", "1", "-b", "16", made, "synth", "0.5", "sine", hz)
				if err := os.Rename(made, filepath.Join(dir, name)); err != nil {
					t.Fatal(err)
				}
			}
			spec := stampedAsScanned(pcmUpscaleSpec("Album/01.flac")(filepath.Join(dir, tc.file), t.TempDir(), t.TempDir()))
			res, err := Run(context.Background(), spec)
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if v, _ := ParseSoxSettings(res.Settings); v.Decoder != tc.decoder {
				t.Errorf("Run chose the decoder %q, want %q", v.Decoder, tc.decoder)
			}
			samples, rises := decodeMono(t, spec.SidecarPath()), 0
			for i, v := range samples[1:] {
				if samples[i] < 0 && v >= 0 {
					rises++
				}
			}
			if len(samples) != 96000 || rises < 218 || rises > 222 {
				t.Errorf("the rendition holds %d samples rising through zero %d times, want 96000 and 220 (0.5 s at 440 Hz)",
					len(samples), rises)
			}
		})
	}
}
