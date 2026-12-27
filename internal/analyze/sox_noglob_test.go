package analyze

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
// neighbour a 1.flac analysed in its place, and Why?.flac was analysed
// together with Why!.flac (backlog B1828). These tests hold --no-glob to every
// name this package gives sox to read, and to nothing else.

// soxReads is each list this package gives a sox that decodes src, beside
// the list as it was before --no-glob, written out.
func soxReads(src string) map[string][2][]string {
	_, md5 := flacMD5DecodeCommand(decoderSox, src, 16)
	return map[string][2][]string{
		"decodeArgs": {decodeArgs(src, 2),
			{src, "-t", "raw", "-e", "float", "-b", "32", "-L", "-c", "2", "-r", "48000", "-"}},
		"nativeRateDecodeArgs": {nativeRateDecodeArgs(src, 2),
			{src, "-t", "raw", "-e", "float", "-b", "32", "-L", "-c", "2", "-"}},
		"flacMD5DecodeCommand": {md5,
			{src, "-t", "raw", "-e", "signed", "-b", "16", "-L", "-"}},
	}
}

func TestSoxTakesEveryFileNameAfterNoGlob(t *testing.T) {
	for name, l := range soxReads("/lib/W?ld [1] */a [1]?*.flac") {
		if want := append([]string{"--no-glob"}, l[1]...); !slices.Equal(l[0], want) {
			t.Errorf("%s gives sox %q, want %q", name, l[0], want)
		}
	}
}

// TestNoGlobIsAllThatIsNewInSoxsArguments guards the decode: for a name
// without a wildcard each list is the one sox was given before, plus the
// option. It passed before the option too.
func TestNoGlobIsAllThatIsNewInSoxsArguments(t *testing.T) {
	for name, l := range soxReads("/lib/Album/01.flac") {
		rest := slices.DeleteFunc(slices.Clone(l[0]), func(a string) bool { return a == "--no-glob" })
		if !slices.Equal(rest, l[1]) {
			t.Errorf("%s without --no-glob = %q, want %q", name, rest, l[1])
		}
	}
}

// TestSoxInfoIsAskedWithoutNoGlob: `sox --i` expands nothing and refuses the
// option, so the channel and duration probes do without it.
func TestSoxInfoIsAskedWithoutNoGlob(t *testing.T) {
	const src = "/lib/a [1]?*.flac"
	argsFile := withRecordingSox(t, []byte("2\n"))
	probeChannels(context.Background(), src)
	got, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	if want := "--i\n-c\n" + src + "\n--i\n-D\n" + src + "\n"; string(got) != want {
		t.Errorf("sox --i was asked with\n%s\nwant\n%s", got, want)
	}
}

// TestTheAnalysisReadsTheFileItIsGivenAndNotItsNeighbour decodes, with the
// real sox, two seconds at 440 Hz whose name matches a neighbour of two
// seconds at 880 Hz: the length and the tone are the named file's, and so is
// the audio its own MD5 is checked against.
func TestTheAnalysisReadsTheFileItIsGivenAndNotItsNeighbour(t *testing.T) {
	for _, tc := range []struct{ name, file, neighbour string }{
		{"brackets", "a [1].flac", "a 1.flac"},
		{"question mark", "Why?.flac", "Why!.flac"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if runtime.GOOS == "windows" && strings.Contains(tc.file, "?") {
				t.Skip("no file name holds a question mark on Windows")
			}
			ctx, dir := context.Background(), t.TempDir()
			src := filepath.Join(dir, tc.file)
			for name, hz := range map[string]int{tc.file: 440, tc.neighbour: 880} {
				// Renamed by Go: sox expands the name it writes to as well.
				if err := os.Rename(synthTone(t, 16, 1, hz), filepath.Join(dir, name)); err != nil {
					t.Fatal(err)
				}
			}
			channels, ok, tool, seconds, priming := probeChannels(ctx, src)
			if tool != decoderSox || !ok {
				t.Fatalf("the decoder is %s (channels known: %v), want sox: ffmpeg expands no name, so it would show nothing", tool, ok)
			}
			rises, last := 0, 0.0
			frames, err := decodeFrames(ctx, src, channels, tool, seconds, priming, func(f []float64) {
				if last < 0 && f[0] >= 0 {
					rises++
				}
				last = f[0]
			})
			if err != nil || frames != 96000 || rises < 878 || rises > 882 {
				t.Errorf("decoded %d frames rising through zero %d times (err %v), want 96000 and 880 (2 s at 440 Hz)", frames, rises, err)
			}
			if got, retryable := verifyFLACAudioMD5(ctx, src, tool); got != AudioMD5Verified {
				t.Errorf("a healthy file's own MD5 reads %q (retryable %v), want %q", got, retryable, AudioMD5Verified)
			}
		})
	}
}
