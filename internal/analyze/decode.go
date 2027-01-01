package analyze

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// maxAnalysisChannels bounds the channel count probeChannels will trust.
// Music is overwhelmingly mono/stereo; 8 covers 7.1 without letting a
// malformed header drive an absurd per-frame allocation.
const maxAnalysisChannels = 8

// decoderTool selects which external program decodes the source to raw PCM.
// sox is the primary decoder on every host; ffmpeg is the fallback for what
// the host's sox can't read. Classic sox has no AAC handler and refuses every
// .m4a ("no handler for file extension `m4a'"); SoX_ng, which is what Ubuntu
// 26.04's sox package holds, opens one itself, by running ffmpeg. Both
// produce byte-identical little-endian float32 48 kHz interleaved PCM, so the
// streaming reader is decoder-agnostic.
//
// decoderSoxLastResort is sox too, and decodes and is named as sox is. It is a
// value of its own because its refusal says nothing of the file (refusedBy): it
// gets what the host's sox could not probe where there is no ffmpeg to take it.
type decoderTool int

const (
	decoderSox decoderTool = iota
	decoderFFmpeg
	decoderSoxLastResort
)

func (d decoderTool) String() string {
	if d == decoderFFmpeg {
		return "ffmpeg"
	}
	return "sox"
}

// ffmpegLookPath / ffprobeLookPath are the seams tests override to force the
// ffmpeg toolchain present/absent without depending on the host having it
// installed. Production resolves the real binaries on PATH. (Same DI shape as
// renameFunc / commandContext elsewhere — production MUST NOT mutate them.)
var (
	ffmpegLookPath  = func() (string, error) { return exec.LookPath("ffmpeg") }
	ffprobeLookPath = func() (string, error) { return exec.LookPath("ffprobe") }
	soxLookPath     = func() (string, error) { return exec.LookPath("sox") }
)

// ffmpegToolsAvailable reports whether BOTH ffmpeg (decode) and ffprobe
// (channels, codec and length) are on PATH — the fallback needs both. Cheap
// (two PATH stats) and only called when sox could not probe a file or named
// no length for it, so the common all-sox path pays nothing.
func ffmpegToolsAvailable() bool {
	if _, err := ffmpegLookPath(); err != nil {
		return false
	}
	_, err := ffprobeLookPath()
	return err == nil
}

// resolveBin returns the absolute path the seam resolved (so the binary that
// gets EXEC'd is exactly the one the availability check found — no second PATH
// lookup, no check-vs-exec TOCTOU, and the test seam fully controls the binary
// rather than only gating availability). Falls back to the bare name when the
// lookup fails (exec.CommandContext then PATH-resolves it, as before).
func resolveBin(look func() (string, error), fallback string) string {
	if p, err := look(); err == nil && p != "" {
		return p
	}
	return fallback
}

// ffmpegDecodeArgs builds the ffmpeg argv that decodes srcAbs to the SAME
// headerless little-endian float32 48 kHz `channels`-channel PCM on stdout that
// decodeArgs (sox) produces — so streamFloat32LE reads either identically.
//
//   - `-map 0:a:0` takes the first AUDIO stream only: m4a/mp4 frequently embeds
//     a cover image as a video stream, and without the map ffmpeg would try to
//     encode that into the raw-PCM output and fail.
//   - `-f f32le` is the raw little-endian float32 format (codec pcm_f32le) —
//     the exact wire sox emits with `-t raw -e float -b 32 -L`.
//   - `-ac/-ar` pin the source channel count + the 48 kHz analysis target
//     (load-bearing for the BS.1770 K-weighting), matching sox's `-c/-r`.
//   - `-nostdin` so ffmpeg never blocks reading the controlling terminal;
//     `-loglevel error` keeps stderr to real failures for redaction.
//
// NOTE on truncated sources: ffmpeg exits 0 even when it conceals a mid-stream
// decode error, so a truncated-but-openable faststart m4a (moov atom at the
// front — e.g. a partially-uploaded rclone-to-B2 sync) would decode only its
// first N seconds yet exit cleanly. `-xerror` is deliberately NOT used (it
// would also abort on a single concealed bad frame in an otherwise-complete
// file, permanently failing analysis for it). Instead decodeFrames compares the
// decoded length against the ffprobe-reported duration and rejects a materially
// short decode — distinguishing "truncated" (reject, self-heals on re-upload)
// from "glitchy but complete" (accept). See decodedShortOfDuration.
func ffmpegDecodeArgs(srcAbs string, channels int) []string {
	return []string{
		"-nostdin", "-hide_banner", "-loglevel", "error",
		"-i", srcAbs,
		"-map", "0:a:0",
		"-ac", strconv.Itoa(channels), "-ar", "48000",
		"-f", "f32le",
		"-",
	}
}

// ffprobeAudioInfo is what one ffprobe run reports about a source: the first
// audio stream's codec and channel count, the container duration, and the
// length of the audio itself where that is certain, for each decoder.
type ffprobeAudioInfo struct {
	codec      string
	channels   int
	channelsOK bool
	duration   float64
	// firstLength is the first audio stream's own duration, and 0 wherever a
	// whole file could decode to materially less, because a length too long
	// refuses a whole song. It is named only for:
	//   - the MP4 family, whose index states it. ffprobe guesses a raw AAC
	//     or MP3 stream's from the bitrate, 441.6 s for one of 60 s;
	//   - a stream that begins near zero, since the duration can count from
	//     there: a recording that joined a live stream at 12 s names 20 s and
	//     holds 8.
	// The ffmpeg path goes by it whatever stands beside that stream, a second
	// audio stream included: `-map 0:a:0` decodes the first (ffmpegDecodeArgs).
	firstLength float64
	// audioLength is firstLength for a file with one audio stream, and 0 for
	// any other. The sox path goes by it: of several streams, a sox that runs
	// ffmpeg decodes the one ffmpeg prefers, which need not be the first.
	audioLength float64
}

// ffprobeAudio reads the first audio stream's codec_name and channels, the
// container's format=duration and the audio's own length in ONE ffprobe run.
// It replaced three separate runs, three process spawns per file on the
// ffmpeg path (#1205). Each field keeps its old failure contract: a
// channel count outside 1..maxAnalysisChannels, or any probe failure, leaves
// channels (1, false), so the caller decodes mono and skips loudness rather
// than trusting a guess; an empty codec means primingAllowanceFor grants
// nothing; and a duration or an audioLength of 0 means "unknown, skip the
// truncation check", so a probe miss can never block a complete file. A
// firstLength of 0 leaves the ffmpeg path its duration.
func ffprobeAudio(ctx context.Context, srcAbs string) ffprobeAudioInfo {
	info := ffprobeAudioInfo{channels: 1}
	out, err := exec.CommandContext(ctx, resolveBin(ffprobeLookPath, "ffprobe"),
		"-v", "error", "-select_streams", "a",
		"-show_entries", "stream=codec_name,channels,start_time,duration:format=format_name,duration",
		"-of", "json", srcAbs).Output()
	if err != nil {
		return info
	}
	var doc struct {
		Streams []struct {
			CodecName string `json:"codec_name"`
			Channels  int    `json:"channels"`
			StartTime string `json:"start_time"`
			Duration  string `json:"duration"`
		} `json:"streams"`
		Format struct {
			Name     string `json:"format_name"`
			Duration string `json:"duration"`
		} `json:"format"`
	}
	if json.Unmarshal(out, &doc) != nil {
		return info
	}
	info.duration = parseDuration([]byte(doc.Format.Duration))
	if len(doc.Streams) == 0 {
		return info
	}
	first := doc.Streams[0]
	info.codec = strings.TrimSpace(first.CodecName)
	if n := first.Channels; n >= 1 && n <= maxAnalysisChannels {
		info.channels, info.channelsOK = n, true
	}
	format := strings.Split(doc.Format.Name, ",")
	if !slices.Contains(format, "mp4") && !slices.Contains(format, "mov") {
		return info
	}
	// Near zero: where the check would forgive a decode of only what follows
	// the start, as it does the 0.0479 s of priming iTunes' files begin with.
	// A start ffprobe does not name is 0: a cut left it no audio to read.
	length := parseDuration([]byte(first.Duration))
	heard := length - parseDuration([]byte(first.StartTime))
	if decodedShortOfDuration(length, int64(heard*float64(AnalysisSampleRate)), primingAllowanceFor(info.codec)) {
		return info
	}
	// One rule for each decoder, by which stream it decodes: see the fields.
	info.firstLength = length
	if len(doc.Streams) == 1 {
		info.audioLength = length
	}
	return info
}

// parseDuration parses a probe's seconds-as-float stdout, returning 0 for any
// invalid value (parse error, "N/A", non-positive, or non-finite) so the caller
// treats it as "duration unknown, skip the truncation check" rather than
// rejecting. Shared by ffprobeAudio + soxDuration so both probes stay in
// lockstep on the validity rule.
func parseDuration(out []byte) float64 {
	d, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	if err != nil || d <= 0 || math.IsInf(d, 0) || math.IsNaN(d) {
		return 0
	}
	return d
}

// soxDuration reads the source duration (seconds) via `sox --i -D` for the sox
// decode path. 0 is no answer, never a length: the probe failed, or sox named
// 0.000000, as it does for a FLAC whose header states no length and as SoX_ng
// does for whatever it opens by running ffmpeg, every .m4a included.
// probeChannels then asks ffprobe. A duration sox does name matches the
// decoded length where the header carries it: FLAC/WAV/AIFF, and a VBR MP3
// with a Xing header. Of a VBR MP3 without one sox counts the frames, unless
// the file begins at one bitrate: one that opened with 0.7 s of silence was
// reckoned from that, 171.7 s for 60 (SoX_ng 14.7.0.9), and is refused whole.
//
// Resolves sox to its absolute path via resolveBin (the soxLookPath seam) so
// the exec target is fixed rather than PATH-relative — matching how this file
// already resolves ffmpeg/ffprobe and the filepath.IsAbs defense-in-depth used
// for the Tailscale CLI.
func soxDuration(ctx context.Context, srcAbs string) float64 {
	out, err := exec.CommandContext(ctx, resolveBin(soxLookPath, "sox"), "--i", "-D", srcAbs).Output()
	if err != nil {
		return 0
	}
	return parseDuration(out)
}

// minDecodedFraction is the lower bound on (decoded length / probed duration)
// for a decode to be accepted, before a codec's priming allowance. 0.90
// leaves headroom for container-duration rounding and VBR estimate drift on
// a file of ordinary length, and still catches a real truncation: the
// field-reported case decoded about 58% of its declared duration. Apple
// AAC's encoder delay is a constant tens of milliseconds, which is most of
// a sub-second clip, so that gap is aacPrimingAllowance rather than a wider
// ratio.
const minDecodedFraction = 0.90

// aacPrimingAllowance is added to the ratio slack for an AAC decode.
// Apple AAC's container duration counts encoder delay and padding the
// decoder strips. Measured on complete files: 66.1 ms on the 116 ms
// iTunes fixture (2112 samples of priming plus 803 of padding) and 57–68 ms
// on afconvert clips from 0.1 s to 5 s. 80 ms sits above that gap. A 60%
// byte cut of the same files still fails: the probe keeps the container
// duration and the decode is empty or far shorter, a gap of at least 116 ms.
const aacPrimingAllowance = 0.08

// primingAllowanceFor returns aacPrimingAllowance for an AAC stream and 0
// for every other codec, including a probe that named nothing. ALAC shares
// the m4a container and the ffmpeg path and its measured gap is 0, so the
// allowance is the codec name, not the extension and not the decoder.
func primingAllowanceFor(codec string) float64 {
	if strings.EqualFold(codec, "aac") {
		return aacPrimingAllowance
	}
	return 0
}

// decodedShortOfDuration reports whether a clean decode that produced
// totalFrames at AnalysisSampleRate fell short of expectedSec by more than
// the ratio slack plus primingAllowance. primingAllowance is the codec's
// encoder delay and padding (aacPrimingAllowance for AAC, 0 otherwise).
// Returns false when expectedSec <= 0: an unknown duration commits as
// before. Returns true for zero frames against a known duration. A
// shortfall equal to the allowed slack is accepted. A
// glitchy-but-complete file decodes to full length and passes, so a
// mid-stream FLAC glitch that resyncs to EOF is committed — that case is
// why this is a duration check and not stderr matching, which fires the
// same way on a truncated file and a resynced complete one.
func decodedShortOfDuration(expectedSec float64, totalFrames int64, primingAllowance float64) bool {
	if expectedSec <= 0 {
		return false
	}
	// A known duration with nothing decoded is never complete. Under about
	// 88.9 ms the AAC allowance alone covers the whole probed duration, so
	// the ratio would accept an empty decode and store an empty waveform.
	if totalFrames <= 0 {
		return true
	}
	decodedSec := float64(totalFrames) / float64(AnalysisSampleRate)
	allowed := expectedSec*(1-minDecodedFraction) + primingAllowance
	return expectedSec-decodedSec > allowed
}

// decodeCommand returns the binary + argv for the chosen decoder.
func decodeCommand(tool decoderTool, srcAbs string, channels int) (string, []string) {
	if tool == decoderFFmpeg {
		return resolveBin(ffmpegLookPath, "ffmpeg"), ffmpegDecodeArgs(srcAbs, channels)
	}
	return resolveBin(soxLookPath, "sox"), decodeArgs(srcAbs, channels)
}

// soxNoGlob stands directly before the file's name wherever this package has
// sox decode one: internal/transcode's soxNoGlob says why, and why the
// `sox --i` calls do without it.
const soxNoGlob = "--no-glob"

// decodeArgs builds the sox argv that decodes any supported source to
// headerless `channels`-channel 48 kHz little-endian float32 PCM on
// stdout.
//
//   - 48 kHz is the uniform analysis target and is load-bearing for the
//     BS.1770 loudness path: the K-weighting coefficients are the spec's
//     48 kHz values. sox inserts the rate effect automatically when the
//     source differs.
//   - Decoding at the SOURCE channel count (not a mono downmix) is
//     load-bearing for loudness: a mono downmix reads +3..+6 dB vs proper
//     multichannel R128. The peak envelope downmixes to mono separately
//     (downmixFrame), which is fine for a visual waveform.
//   - `-L` forces little-endian so the Go reader is deterministic across
//     architectures (ARM/Pi vs Intel).
//   - No `-G` (gain-guard): float output can't clip, and a guard pass
//     would shrink the displayed envelope.
func decodeArgs(srcAbs string, channels int) []string {
	return []string{
		soxNoGlob, srcAbs,
		"-t", "raw", "-e", "float", "-b", "32", "-L",
		"-c", strconv.Itoa(channels), "-r", "48000",
		"-",
	}
}

// probeChannels reads the source channel count AND picks the decoder for the
// streaming decode that follows. sox is tried first (the primary decoder on
// every host); when sox can't report the layout — as classic sox, which has
// no AAC handler, can't for an .m4a — and the ffmpeg toolchain is present, it
// re-probes via ffprobe and selects ffmpeg for the decode. With no ffmpeg
// toolchain sox is given the file all the same, as decoderSoxLastResort.
//
// Returns (channels, ok, tool, expectedSec, primingAllowance). ok==false
// means the channel count is unknown, so the caller decodes mono and skips
// loudness rather than trusting a guessed layout (a wrong guess would
// silently store a biased ReplayGain). The decision is made here, off the
// cheap probe, so the expensive streaming decode never has to fail and
// retry.
//
// expectedSec is how long the decode should be, and the program that names it
// need not be the one that decodes. On the sox path it is sox `--i -D`, or,
// where sox names no length, ffprobe's for the audio where that is certain
// (audioLength). On the ffmpeg path it is a DSF or uncompressed DFF header
// when that header names a duration. A DSF header that fails Check does not
// name one. Otherwise it is ffprobe `format=duration`, the whole file's, or
// the length of the first audio stream where that is certain and shorter
// (firstLength): a video beside the audio can run twice as long. A whole file
// whose audio begins far from zero, a recording that joined a live stream
// late, has no certain length, so that path still holds it to the file's and
// refuses it. 0 means unknown and the truncation check is skipped.
// primingAllowance belongs to a length ffprobe named: aacPrimingAllowance
// when its codec is AAC. It is 0 with a length sox named, which already
// matches the samples sox decodes, MP3 encoder delay included, and on the sox
// path with no length.
func probeChannels(ctx context.Context, srcAbs string) (int, bool, decoderTool, float64, float64) {
	if out, err := exec.CommandContext(ctx, resolveBin(soxLookPath, "sox"), "--i", "-c", srcAbs).Output(); err == nil {
		if n, perr := strconv.Atoi(strings.TrimSpace(string(out))); perr == nil && n >= 1 && n <= maxAnalysisChannels {
			// Probe the duration off the same cheap pre-decode step so
			// decodeFrames can reject a truncated source (e.g. a FLAC that sox
			// opens via its intact STREAMINFO header, decodes ~half, and exits 0
			// on LOST_SYNC). Unknown → no check (commit as before). sox stays
			// the decoder, and its channel count stands, whoever names it.
			expected, allowance := soxDuration(ctx, srcAbs), 0.0
			if expected == 0 && ffmpegToolsAvailable() {
				if p := ffprobeAudio(ctx, srcAbs); p.audioLength > 0 {
					expected, allowance = p.audioLength, primingAllowanceFor(p.codec)
				}
			}
			return n, true, decoderSox, expected, allowance
		}
		// sox answered but with an unparseable / out-of-range count — fall
		// through to the ffmpeg path (it may still decode cleanly).
	}
	if ffmpegToolsAvailable() {
		// Probe the duration once here (off the same cheap pre-decode step) so
		// decodeFrames can spot a truncated-but-openable source after a clean
		// ffmpeg exit. 0 on probe miss → no truncation check (commit as before).
		p := ffprobeAudio(ctx, srcAbs)
		expected := p.duration
		// The shorter of the two, so that no file is refused which the file's
		// length would let through; a file of no known length keeps its 0.
		if p.firstLength > 0 {
			expected = min(expected, p.firstLength)
		}
		if d, ok := containerDuration(srcAbs); ok {
			expected = d
		}
		// A failed channel probe decodes mono via ffmpeg and skips loudness
		// (same contract as the sox channelsOK=false path): p.channels is 1
		// and p.channelsOK false then.
		return p.channels, p.channelsOK, decoderFFmpeg, expected, primingAllowanceFor(p.codec)
	}
	return 1, false, decoderSoxLastResort, 0, 0
}

// decodeFrames runs sox to decode srcAbs to `channels`-channel 48 kHz
// float PCM, grouping the interleaved stream into frames (one sample per
// channel) and calling onFrame for each, returning the total frame count
// (= per-channel sample count, the value the waveform duration math
// wants). PCM is processed in blocks (never buffered whole), so memory
// stays flat for long tracks.
//
// **The frame slice passed to onFrame is REUSED across calls** — callers
// must read it immediately and not retain it (the loudness meter copies
// into its ring; the peaker downmix reads in place). This mirrors the
// one-allocation budget StreamTracks holds on the read path.
//
// **Process reaping**: the sox process is killed + reaped on any early
// return / panic via the processReleased guard — an undrained stdout
// pipe would otherwise deadlock sox on a full write buffer and leak the
// process (a worker-slot leak in the pool). A non-zero sox exit
// (truncated / corrupt file) returns an error with redacted stderr so
// the caller commits nothing.
//
// **ffmpeg truncation guard**: ffmpeg can exit 0 after concealing a
// mid-stream decode error, so a truncated-but-openable faststart m4a would
// otherwise return (partialFrames, nil). When expectedSec > 0, a decode
// whose shortfall exceeds the ratio slack plus primingAllowance is rejected
// as truncated (decodedShortOfDuration) so nothing is committed and the
// candidate re-flows until fully uploaded. sox is held to it the same way,
// whichever program named the duration (probeChannels). primingAllowance is 0
// except for an AAC length ffprobe named.
func decodeFrames(ctx context.Context, srcAbs string, channels int, tool decoderTool, expectedSec, primingAllowance float64, onFrame func(frame []float64)) (totalFrames int64, err error) {
	if channels < 1 {
		channels = 1
	}
	name, args := decodeCommand(tool, srcAbs, channels)
	return decodeFramesWith(ctx, tool, name, args, srcAbs, channels, expectedSec, primingAllowance, onFrame)
}

// decodeFramesWith is decodeFrames with the decoder argv supplied by the
// caller. It exists for the ONE reader that must not resample —
// TruePeakDBTP measures a file at its native rate — while keeping the
// process-reaping, the redacted stderr and the truncation guard in one
// place. `tool` labels errors; `args` must emit the same headerless
// little-endian float32 stream decodeArgs does.
func decodeFramesWith(ctx context.Context, tool decoderTool, name string, args []string, srcAbs string, channels int, expectedSec, primingAllowance float64, onFrame func(frame []float64)) (totalFrames int64, err error) {
	if channels < 1 {
		channels = 1
	}
	cmd := exec.CommandContext(ctx, name, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return 0, fmt.Errorf("stdout pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return 0, fmt.Errorf("start %s: %w", name, err)
	}
	processReleased := false
	defer func() {
		if !processReleased {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()

	frame := make([]float64, channels)
	fi := 0
	if serr := streamFloat32LE(stdout, func(s float32) {
		frame[fi] = float64(s)
		fi++
		if fi == channels {
			onFrame(frame)
			totalFrames++
			fi = 0
		}
	}); serr != nil {
		return totalFrames, fmt.Errorf("read pcm: %w", serr)
	}
	if werr := cmd.Wait(); werr != nil {
		processReleased = true
		// redactSoxErr strips the absolute path (the privacy-load-bearing part);
		// its sox-prefix trimming is a harmless no-op on ffmpeg stderr.
		//
		// The redaction is also what makes this error SAFE TO PERSIST: the
		// pool records the message as `tracks.analysis_fail_reason` and the
		// console renders it, so an un-redacted stderr would put an absolute
		// library path on a page that promises library-relative ones (the
		// redactSoxErr rule in CLAUDE.md, one layer over).
		err := fmt.Errorf("%s: %w (stderr: %s)",
			tool, werr, redactSoxErr(strings.TrimSpace(stderr.String()), srcAbs))
		// A decoder that ran and exited non-zero reached a VERDICT on bytes
		// it opened. One killed by a signal — the per-job timeout, shutdown,
		// the OOM killer — reached none. See failure.go.
		if decoderReachedAVerdict(werr) {
			return totalFrames, refusedBy(tool, err)
		}
		return totalFrames, err
	}
	processReleased = true
	// A clean exit does NOT guarantee a complete decode: ffmpeg conceals a
	// mid-stream error and exits 0, and sox exits 0 after a FLAC LOST_SYNC even
	// on a truncated file. Reject when the decoded length is materially short of
	// the probed duration so a partial waveform is never committed (it would be
	// keyed to the truncated file's mtime+size and never re-analyzed). A
	// glitchy-but-COMPLETE file decodes to full length and is accepted: a
	// mid-stream FLAC glitch resyncs to EOF and prints the SAME
	// `sox FAIL ... LOST_SYNC` as a real truncation, so stderr matching cannot
	// tell them apart — the decoded-length check can. Unknown duration: no-op.
	//
	// This is the ONE signal that separates a short FILE from a short READ,
	// which is why it carries ErrSourceUnreadable: both decoders exited 0,
	// so nothing else in the failure is a property of the source. The
	// message names both durations because it is what the operator sees —
	// it is persisted as the failure reason and rendered in the console's
	// unreadable list, not just logged.
	if decodedShortOfDuration(expectedSec, totalFrames, primingAllowance) {
		// Three decimal places: one decimal rounds 0.050 and 0.116 both to
		// 0.1 and the message states a contradiction.
		return totalFrames, refusedBy(tool, fmt.Errorf(
			"%s: decoded %.3fs of %.3fs probed — source appears truncated",
			tool, float64(totalFrames)/float64(AnalysisSampleRate), expectedSec))
	}
	return totalFrames, nil
}

// streamFloat32LE reads little-endian float32 samples from r and calls
// fn for each, carrying a frame split across a read boundary via a
// 4-byte buffer. A trailing partial frame (1–3 bytes at EOF) is ignored.
func streamFloat32LE(r io.Reader, fn func(float32)) error {
	buf := make([]byte, 64*1024)
	var carry [4]byte
	rem := 0
	for {
		n, err := r.Read(buf)
		i := 0
		// Complete a carried partial frame from the front of this read.
		if rem > 0 && n > 0 {
			need := 4 - rem
			if n >= need {
				copy(carry[rem:], buf[:need])
				fn(f32LE(carry[:]))
				i = need
				rem = 0
			} else {
				copy(carry[rem:], buf[:n])
				rem += n
				i = n
			}
		}
		for ; i+4 <= n; i += 4 {
			fn(f32LE(buf[i : i+4]))
		}
		if i < n {
			rem = n - i
			copy(carry[:rem], buf[i:n])
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func f32LE(b []byte) float32 {
	return math.Float32frombits(binary.LittleEndian.Uint32(b))
}

// redactSoxErr strips the absolute source path from sox stderr (the
// bridge privacy contract bans surfacing absolute library paths),
// trims sox's leading prefixes, and caps the length. The source path
// is the only host-identifying token a decode-to-stdout invocation
// leaks (there's no output file path). Twin of
// internal/transcode.redactSoxErr — keep in lockstep.
func redactSoxErr(s, srcAbs string) string {
	if srcAbs != "" {
		s = strings.ReplaceAll(s, srcAbs, filepath.Base(srcAbs))
	}
	for _, prefix := range []string{"sox FAIL ", "sox WARN ", "sox: ", "exit status "} {
		if strings.HasPrefix(s, prefix) {
			s = strings.TrimPrefix(s, prefix)
			break
		}
	}
	const maxErrBytes = 4096
	if len(s) > maxErrBytes {
		s = fsutil.TrimPartialTrailingRune(s[:maxErrBytes]) + "…(truncated)"
	}
	return s
}
