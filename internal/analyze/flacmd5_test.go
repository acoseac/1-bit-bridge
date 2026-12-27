package analyze

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
)

// synthFLAC synthesizes a small FLAC via sox (the fixture convention —
// no committed binaries) and skips the test when sox or its FLAC
// support is unavailable.
func synthFLAC(t *testing.T, bits int, channels int) string {
	t.Helper()
	return synthTone(t, bits, channels, 440)
}

// synthTone is synthFLAC's two seconds at a pitch of the caller's.
func synthTone(t *testing.T, bits, channels, hz int) string {
	t.Helper()
	requireSox(t)
	path := filepath.Join(t.TempDir(), "fixture.flac")
	cmd := exec.Command(resolveBin(soxLookPath, "sox"), "-n", "-r", "44100",
		"-c", strconv.Itoa(channels), "-b", strconv.Itoa(bits), path,
		"synth", "2", "sine", strconv.Itoa(hz), "vol", "0.5")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("sox could not synthesize FLAC (no FLAC support?): %v (%s)", err, out)
	}
	return path
}

// streamInfoMD5Offset is the file offset of STREAMINFO's 16-byte audio
// MD5: 4 magic + 4 block header + 18 bytes into the 34-byte body.
const streamInfoMD5Offset = 8 + 18

func TestFLACMD5RoundTripVerifies16Bit(t *testing.T) {
	path := synthFLAC(t, 16, 2)
	got, _ := verifyFLACAudioMD5(context.Background(), path, decoderSox)
	if got != AudioMD5Verified {
		t.Fatalf("state = %q, want %q (sox native-depth decode must hash to STREAMINFO's MD5)",
			got, AudioMD5Verified)
	}
}

func TestFLACMD5RoundTripVerifies24Bit(t *testing.T) {
	path := synthFLAC(t, 24, 2)
	got, _ := verifyFLACAudioMD5(context.Background(), path, decoderSox)
	if got != AudioMD5Verified {
		t.Fatalf("24-bit state = %q, want %q", got, AudioMD5Verified)
	}
}

// Cross-decoder parity: ffmpeg's pinned pcm_sNNle output must hash
// identically to sox's raw signed-LE output — both decode FLAC
// losslessly to the same native-depth byte stream.
func TestFLACMD5FFmpegDecoderParity(t *testing.T) {
	path := synthFLAC(t, 16, 2)
	if !ffmpegToolsAvailable() {
		t.Skip("ffmpeg not installed; skipping decoder-parity check")
	}
	got, _ := verifyFLACAudioMD5(context.Background(), path, decoderFFmpeg)
	if got != AudioMD5Verified {
		t.Fatalf("ffmpeg-path state = %q, want %q", got, AudioMD5Verified)
	}
}

// A corrupted STORED checksum with intact audio is the clean way to
// force a mismatch (corrupting audio bytes makes the decode FAIL, which
// must read as "cannot verify", not "mismatch" — tested below).
func TestFLACMD5CorruptedStoredChecksumReadsMismatch(t *testing.T) {
	path := synthFLAC(t, 16, 2)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	raw[streamInfoMD5Offset] ^= 0xFF
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	got, _ := verifyFLACAudioMD5(context.Background(), path, decoderSox)
	if got != AudioMD5Mismatch {
		t.Fatalf("state = %q, want %q", got, AudioMD5Mismatch)
	}
}

// The zero-MD5 sentinel: an all-zero STREAMINFO checksum means "unset"
// per the FLAC spec (live-capture encoders) — it must read as "cannot
// verify", NEVER as a mismatch.
func TestFLACMD5ZeroSentinelReadsAbsent(t *testing.T) {
	path := synthFLAC(t, 16, 2)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 16; i++ {
		raw[streamInfoMD5Offset+i] = 0
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	got, retryable := verifyFLACAudioMD5(context.Background(), path, decoderSox)
	if got != "" {
		t.Fatalf("state = %q, want \"\" (zeroed checksum is unset, not wrong)", got)
	}
	// And PERMANENTLY unverifiable: a file with no stored checksum has
	// nothing to learn by asking again. Classifying it retryable would
	// spend the whole attempt budget — three full re-analyses — to
	// arrive back here.
	if retryable {
		t.Error("a zeroed checksum must classify as permanent, not retryable")
	}
}

// A decode failure must read as "cannot verify" — a truncated pipe
// hashes differently by construction, and reporting mismatch would flag
// good-but-unreadable files as corrupt.
func TestFLACMD5TruncatedFileReadsAbsentNotMismatch(t *testing.T) {
	path := synthFLAC(t, 16, 2)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw[:len(raw)/2], 0o600); err != nil {
		t.Fatal(err)
	}
	// `retryable` is deliberately not asserted here. Truncation reaches
	// the empty verdict by two different routes depending on the
	// decoder build — a clean exit with too few bytes (permanent) or a
	// non-zero exit (retryable, by the asymmetry argued in
	// verifyFLACAudioMD5's docblock) — and pinning one of them would
	// make this test a sox-version detector. The invariant that matters
	// either way is the one below: never "mismatch".
	if got, _ := verifyFLACAudioMD5(context.Background(), path, decoderSox); got == AudioMD5Mismatch {
		t.Fatal("a truncated decode must never report mismatch")
	}
}

func TestReadFLACStreamInfoRejectsNonFLAC(t *testing.T) {
	path := filepath.Join(t.TempDir(), "not.flac")
	if err := os.WriteFile(path, []byte("definitely not a flac file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readFLACStreamInfo(path); err == nil {
		t.Fatal("expected an error for a non-FLAC file")
	}
}

func TestVerifiableBitDepthTruthTable(t *testing.T) {
	for bits, want := range map[int]bool{
		8: true, 16: true, 24: true, 32: true,
		12: false, 20: false, 0: false, 17: false,
	} {
		if got := verifiableBitDepth(bits); got != want {
			t.Fatalf("verifiableBitDepth(%d) = %v, want %v", bits, got, want)
		}
	}
}
