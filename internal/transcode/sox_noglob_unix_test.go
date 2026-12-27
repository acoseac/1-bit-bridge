//go:build !windows

package transcode

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// recordingSox makes stand-in tools the whole of PATH: a sox that appends the
// arguments of each run but a --help to a file, one on a line and an empty
// line after the last, then does what the script then does; and an ffmpeg and
// an ffprobe for a 44.1 kHz stereo source. The function returned reads the
// runs back.
func recordingSox(t *testing.T, then string) (runs func() [][]string) {
	t.Helper()
	log := filepath.Join(t.TempDir(), "runs")
	t.Setenv("BRIDGE_TEST_SOX_RUNS", log)
	t.Setenv("PATH", standInTools(t, map[string]string{
		"sox":     standInSoxHelp + `printf '%s\n' "$@" '' >> "$BRIDGE_TEST_SOX_RUNS"` + "\n" + then,
		"ffmpeg":  standInFFmpeg,
		"ffprobe": "#!/bin/sh\nprintf 'sample_rate=44100\\nchannels=2\\nduration=0.023220\\n'\n",
	}))
	resetFFmpegSnapshotForTest()
	t.Cleanup(resetFFmpegSnapshotForTest)
	return func() (all [][]string) {
		b, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		for _, run := range strings.Split(strings.TrimSuffix(string(b), "\n\n"), "\n\n") {
			all = append(all, strings.Split(run, "\n"))
		}
		return all
	}
}

// TestRunStartsSoxWithNoGlobBeforeEachFileName reads what Run really starts,
// since it builds its input itself and not through SoxArgs. Through ffmpeg's
// pipe that input is `-`, before which sox takes the option without a word,
// so only the list shows that it is not there.
func TestRunStartsSoxWithNoGlobBeforeEachFileName(t *testing.T) {
	for name, rel := range map[string]string{
		"direct": "Album [1]?*/a [1]?*.flac", "through the pipe": "Album [1]?*/a [1]?*.m4a",
	} {
		t.Run(name, func(t *testing.T) {
			runs := recordingSox(t, strings.TrimPrefix(standInSoxWrites, standInSoxHelp))
			spec, piped := sourceFile(t, rel), name != "direct"
			if _, err := Run(context.Background(), spec); err != nil {
				t.Fatalf("Run: %v", err)
			}
			got := runs()
			if len(got) != 1 || slices.Contains(got[0], "-") != piped {
				t.Fatalf("Run started sox as %q, want one run, reading standard input = %v", got, piped)
			}
			files := []string{got[0][slices.Index(got[0], "flac")+1]}
			if !piped {
				files = append(files, spec.SourceAbsPath)
			}
			checkNoGlob(t, got[0], files)
		})
	}
}

// TestTheDepthProbeStartsSoxWithNoGlobBeforeEachFileName: the probe's two
// files lie in the system's temp folder, whose name can hold a wildcard.
func TestTheDepthProbeStartsSoxWithNoGlobBeforeEachFileName(t *testing.T) {
	runs := recordingSox(t, "")
	if _, err := CanEncodeFLAC32(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := runs()
	last := got[len(got)-1]
	flac := last[len(last)-1]
	wav := filepath.Join(filepath.Dir(flac), "tiny.wav")
	want := [][]string{
		{"-r", "44100", "-c", "1", "-b", "16", "-n", "--no-glob", wav, "synth", "0.05", "sine", "440"},
		{"--no-glob", wav, "-b", "32", "--no-glob", flac},
	}
	if !slices.EqualFunc(got, want, slices.Equal) {
		t.Errorf("the probe started sox as %q, want %q", got, want)
	}
}

// TestSoxInfoIsAskedWithoutNoGlob: `sox --i` expands nothing and refuses the
// option, so the two readers of a scratch's length do without it.
func TestSoxInfoIsAskedWithoutNoGlob(t *testing.T) {
	runs := recordingSox(t, "")
	const scratch = "/temp [1]?*/tok.stageA.sox"
	soxFileDuration(context.Background(), scratch)
	soxFileSamples(context.Background(), scratch)
	want := [][]string{{"--i", "-D", scratch}, {"--i", "-s", scratch}}
	if got := runs(); !slices.EqualFunc(got, want, slices.Equal) {
		t.Errorf("sox --i was asked as %q, want %q", got, want)
	}
}
