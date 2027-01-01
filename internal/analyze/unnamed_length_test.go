package analyze

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// SoX_ng opens an M4A itself, through ffmpeg, and says 0.000000 for its
// length, where classic sox refuses the file and the ffmpeg path reads the
// length (backlog B1990). These tests hold what the bridge then does: it takes
// the length from ffprobe where that is certainly the length of what sox
// decodes, and leaves it unknown everywhere else, since a length too long
// refuses a whole song.

// standInTool writes a shell script to run in a program's place and returns
// its path and how often it has run.
func standInTool(t *testing.T, script string) (bin string, runs func() int) {
	t.Helper()
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("test uses /bin/sh which isn't available on this platform")
	}
	bin = filepath.Join(t.TempDir(), "tool")
	syscall.ForkLock.RLock() // no child may inherit the file while it is open for writing
	err := os.WriteFile(bin, []byte("#!/bin/sh\necho run >> \"$0.runs\"\n"+script), 0o755)
	syscall.ForkLock.RUnlock()
	if err != nil {
		t.Fatal(err)
	}
	return bin, func() int {
		b, err := os.ReadFile(bin + ".runs")
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
		return strings.Count(string(b), "run\n")
	}
}

// standInSox puts script in sox's place until the test ends.
func standInSox(t *testing.T, script string) (runs func() int) {
	t.Helper()
	bin, runs := standInTool(t, script)
	orig := soxLookPath
	t.Cleanup(func() { soxLookPath = orig })
	soxLookPath = func() (string, error) { return bin, nil }
	return runs
}

// soxNaming is the script of a sox that names two channels and length, and
// decodes nothing.
func soxNaming(length string) string {
	return `case "$2" in -c) echo 2 ;; -D) echo ` + length + ` ;; *) exit 2 ;; esac`
}

// standInFFprobe puts an ffprobe that prints answer and exits with status in
// its place until the test ends, beside an ffmpeg that is only looked for.
func standInFFprobe(t *testing.T, answer string, status int) (runs func() int) {
	t.Helper()
	bin, runs := standInTool(t, fmt.Sprintf("cat <<'END'\n%s\nEND\nexit %d\n", answer, status))
	forceFFmpeg(t, true)
	ffprobeLookPath = func() (string, error) { return bin, nil }
	return runs
}

// TestALengthSoxDoesNotNameIsFFprobesOnlyWhereItIsCertain: ffprobe names six
// channels to sox's two, and a length of the whole file that is never the
// audio's, so an answer that took either shows.
func TestALengthSoxDoesNotNameIsFFprobesOnlyWhereItIsCertain(t *testing.T) {
	const (
		mp4  = "mov,mp4,m4a,3gp,3g2,mj2"
		aac  = `{"codec_name":"aac","channels":6,"start_time":"0.000000","duration":"5.000000"}`
		alac = `{"codec_name":"alac","channels":6,"start_time":"0.000000","duration":"5.000000"}`
	)
	answer := func(format string, streams ...string) string {
		return fmt.Sprintf(`{"programs":[],"streams":[%s],"format":{"format_name":%q,"duration":"441.600000"}}`,
			strings.Join(streams, ","), format)
	}
	for _, tc := range []struct {
		name      string
		answer    string
		status    int
		noTools   bool
		sec       float64
		allowance float64
	}{
		{name: "AAC in an MP4 file", answer: answer(mp4, aac), sec: 5, allowance: aacPrimingAllowance},
		{name: "ALAC in an MP4 file", answer: answer(mp4, alac), sec: 5},
		{name: "a track of which a cut left nothing, so no start", answer: answer(mp4, `{"codec_name":"aac","channels":6,"duration":"5.000000"}`), sec: 5, allowance: aacPrimingAllowance},
		{name: "a file whose format has no name", answer: `{"streams":[` + aac + `],"format":{"duration":"441.600000"}}`},
		{name: "a format whose name only holds mp4 and mov", answer: answer("notmp4,movie", aac)},
		{name: "raw AAC, whose length is a guess", answer: answer("aac", `{"codec_name":"aac","channels":6,"duration":"441.600000"}`)},
		{name: "MP3, whose length is a guess", answer: answer("mp3", `{"codec_name":"mp3","channels":6,"duration":"441.600000"}`)},
		{name: "no audio track in a file of a known length", answer: answer(mp4)},
		{name: "an audio track of no length in a file of a known one", answer: answer(mp4, `{"codec_name":"aac","channels":6}`)},
		{name: "two audio tracks, of which sox decodes either", answer: answer(mp4, aac, alac)},
		{name: "a track that begins 12 s into its length", answer: answer(mp4, `{"codec_name":"aac","channels":6,"start_time":"12.004717","duration":"20.015601"}`)},
		{name: "a clip with more priming than the check forgives", answer: answer(mp4, `{"codec_name":"aac","channels":6,"start_time":"0.117596","duration":"0.360000"}`)},
		{name: "an ffprobe that ends with an error", answer: answer(mp4, aac), status: 1},
		{name: "no ffmpeg tools", answer: answer(mp4, aac), noTools: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			standInSox(t, soxNaming("0.000000"))
			runs, wantRuns := standInFFprobe(t, tc.answer, tc.status), 1
			if tc.noTools {
				forceFFmpeg(t, false)
				wantRuns = 0
			}
			// A real file, which the host's own ffprobe would name a length of.
			channels, ok, tool, sec, allowance := probeChannels(context.Background(), itunesAACPop(t))
			got := curveProbe{channels, ok, tool, sec, allowance}
			if want := (curveProbe{2, true, decoderSox, tc.sec, tc.allowance}); got != want {
				t.Errorf("probeChannels = %+v, want %+v", got, want)
			}
			if got := runs(); got != wantRuns {
				t.Errorf("ffprobe ran %d times, want %d", got, wantRuns)
			}
		})
	}
}

// TestALengthSoxNamesStartsNoFFprobe pins the file most libraries are made of:
// sox answers for it, and nothing else is run.
func TestALengthSoxNamesStartsNoFFprobe(t *testing.T) {
	soxRuns := standInSox(t, soxNaming("5.000000"))
	ffprobeRuns := standInFFprobe(t, `{"streams":[{"codec_name":"aac","channels":6,"duration":"7.000000"}],"format":{"format_name":"mov,mp4,m4a,3gp,3g2,mj2","duration":"7.000000"}}`, 0)
	channels, ok, tool, sec, allowance := probeChannels(context.Background(), itunesAACPop(t))
	if got, want := (curveProbe{channels, ok, tool, sec, allowance}), (curveProbe{2, true, decoderSox, 5, 0}); got != want {
		t.Errorf("probeChannels = %+v, want %+v", got, want)
	}
	if s, f := soxRuns(), ffprobeRuns(); s != 2 || f != 0 {
		t.Errorf("sox ran %d times and ffprobe %d, want 2 and 0", s, f)
	}
}

// TestTheITunesFixturesLengthIsRead asks the real ffprobe for the length a sox
// does not name. iTunes' priming makes this track begin 0.0479 s in, which
// leaves its length certain.
func TestTheITunesFixturesLengthIsRead(t *testing.T) {
	if !ffmpegToolsAvailable() {
		t.Skip("ffmpeg toolchain not installed")
	}
	standInSox(t, soxNaming("0.000000"))
	channels, ok, tool, sec, allowance := probeChannels(context.Background(), itunesAACPop(t))
	if channels != 2 || !ok || tool != decoderSox || math.Abs(sec-0.1161) > 0.0005 || allowance != aacPrimingAllowance {
		t.Errorf("probeChannels(itunes fixture) = (%d, %v, %s, %g, %g), want (2, true, sox, 0.1161, %g)",
			channels, ok, tool, sec, allowance, aacPrimingAllowance)
	}
}

// TestALengthThatIsNotTheAudiosRefusesNoWholeFile analyses whole files of
// which ffprobe names more seconds than sox has to decode. They run where sox
// opens an MP4 file: the ffmpeg path goes by the file's length, and refuses
// the first of them whole.
func TestALengthThatIsNotTheAudiosRefusesNoWholeFile(t *testing.T) {
	if !ffmpegToolsAvailable() {
		t.Skip("ffmpeg toolchain not installed")
	}
	dir := t.TempDir()
	video := filepath.Join(dir, "video.mp4")
	runFFmpeg(t, "-f", "lavfi", "-i", "color=c=black:s=32x32:r=5:d=10", "-f", "lavfi", "-i", "sine=d=5",
		"-c:v", "mpeg4", "-c:a", "aac", "-movflags", "+faststart", video)
	// Of two tracks marked as the default, ffmpeg decodes the one of more
	// channels, and so does a sox that runs it: here the second, of 5 s.
	tracks := filepath.Join(dir, "tracks.m4a")
	runFFmpeg(t, "-f", "lavfi", "-i", "sine=d=10", "-f", "lavfi", "-i", "sine=d=5", "-map", "0", "-map", "1",
		"-c:a", "aac", "-ac:a:0", "2", "-ac:a:1", "6", "-disposition:a", "default", tracks)

	soxOpensMP4(t)
	analyzeClips(t, []shortClip{
		{name: "5 s beside 10 s of video", path: video},
		{name: "5 s beside 10 s of video, cut60", path: cutBytes(t, dir, video, "video-cut60.mp4", 0.6), unreadable: true, truncated: true},
		{name: "a second track of 5 s beside a first of 10 s", path: tracks},
		{name: "a recording that joined a stream of 20 s at 12 s", path: joinedMidway(t, dir)},
	})
}

// joinedMidway makes what a recorder keeps of a live stream it joined at its
// 12th second: the stream's header and the segments sent from then on, which
// still say when they play.
func joinedMidway(t *testing.T, dir string) string {
	t.Helper()
	runFFmpeg(t, "-f", "lavfi", "-i", "sine=d=20", "-c:a", "aac", "-f", "hls", "-hls_time", "4", "-hls_list_size", "0",
		"-hls_segment_type", "fmp4", "-hls_fmp4_init_filename", "init.mp4",
		"-hls_segment_filename", filepath.Join(dir, "segment%d.m4s"), filepath.Join(dir, "live.m3u8"))
	var kept []byte
	for _, name := range []string{"init.mp4", "segment3.m4s", "segment4.m4s"} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		kept = append(kept, b...)
	}
	path := filepath.Join(dir, "joined.m4a")
	if err := os.WriteFile(path, kept, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// soxOpensMP4 keeps the host's sox where it opens an MP4 file, as SoX_ng does.
// Elsewhere it puts one in its place that does so the same way: it names the
// channels and no length, has ffmpeg decode the file, and ends well however
// little of the file was there.
func soxOpensMP4(t *testing.T) {
	t.Helper()
	if _, _, tool, _, _ := probeChannels(context.Background(), itunesAACPop(t)); tool == decoderSox {
		return
	}
	ffmpeg := resolveBin(ffmpegLookPath, "ffmpeg")
	standInSox(t, `case "$1 $2" in
"--i -c") echo 2 ;;
"--i -D") echo 0.000000 ;;
*) '`+ffmpeg+`' -nostdin -loglevel quiet -i "$2" -ac 2 -ar 48000 -f f32le - ;;
esac
exit 0
`)
}
