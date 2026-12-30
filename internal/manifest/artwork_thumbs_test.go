package manifest

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
)

// writeArtFixture drops an encoded image at path and returns it.
func writeArtFixture(t *testing.T, path string, w, h, quality int) []byte {
	t.Helper()
	data := encodeTestImage(t, w, h, quality)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	return data
}

func TestEnsureThumbDerivesSmallerTier(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "local-abc-500.jpg")
	srcBytes := writeArtFixture(t, src, 1200, 1200, 90)
	dst := filepath.Join(dir, ThumbsDirName, "local-abc-250.jpg")

	if wrote, err := EnsureThumb(src, dst, 250); err != nil || !wrote {
		t.Fatalf("EnsureThumb = %v, %v; want it to say it wrote the thumb", wrote, err)
	}
	out, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("read thumb: %v", err)
	}
	w, h, format := decodeDims(t, out)
	if w != 250 || h != 250 {
		t.Errorf("thumb dims = %dx%d, want 250x250", w, h)
	}
	if format != "jpeg" {
		t.Errorf("thumb format = %q, want jpeg", format)
	}
	// The whole point: the derived tier must be materially smaller.
	if len(out) >= len(srcBytes) {
		t.Errorf("thumb is %d bytes, source %d — derivation saved nothing", len(out), len(srcBytes))
	}
	// The source must be untouched. A writer that rewrote it in place
	// would silently change what /v1/artwork serves to iOS.
	after, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("re-read source: %v", err)
	}
	if len(after) != len(srcBytes) {
		t.Errorf("source was modified: %d bytes, was %d", len(after), len(srcBytes))
	}
}

func TestEnsureThumbNeverUpscales(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "small.jpg")
	writeArtFixture(t, src, 200, 200, 85)
	dst := filepath.Join(dir, ThumbsDirName, "small-500.jpg")

	wrote, err := EnsureThumb(src, dst, 500)
	if wrote || !ErrThumbNotNeeded(err) {
		t.Fatalf("EnsureThumb = %v, %v; want nothing written and errThumbNotNeeded", wrote, err)
	}
	if _, statErr := os.Stat(dst); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("a thumb was written for an already-small source; stat err = %v", statErr)
	}
}

// TestEnsureThumbRederivesWhenSourceIsNewer is the artist-portrait case
// and the reason the freshness check exists at all. Album covers are
// content-keyed (local-<sha256>), so a changed cover is a changed
// filename and its thumb can never go stale. Artist portraits live under
// a fixed `artist-<mbid>.jpg` the enricher OVERWRITES IN PLACE — without
// the mtime comparison a refreshed portrait would serve its old
// thumbnail forever.
func TestEnsureThumbRederivesWhenSourceIsNewer(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "artist-x.jpg")
	writeArtFixture(t, src, 1000, 1000, 90)
	dst := filepath.Join(dir, ThumbsDirName, "artist-x-250.jpg")

	if _, err := EnsureThumb(src, dst, 250); err != nil {
		t.Fatalf("first derive: %v", err)
	}
	first, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("read first thumb: %v", err)
	}

	// A cached thumb that is already fresh must not be re-derived.
	//
	// Detected by CONTENT, not by mtime: two writes inside one coarse
	// clock tick (Windows is ~15.6 ms) leave identical mtimes, so an
	// mtime comparison would silently pass on exactly the platform most
	// likely to break. A sentinel cannot be reproduced by a re-derive.
	sentinel := []byte("sentinel-not-a-real-jpeg")
	if err := os.WriteFile(dst, sentinel, 0o600); err != nil {
		t.Fatalf("plant sentinel: %v", err)
	}
	// Keep the sentinel newer than the source, which is what "fresh"
	// means to EnsureThumb.
	now := time.Now().Add(time.Second)
	if err := os.Chtimes(dst, now, now); err != nil {
		t.Fatalf("chtimes sentinel: %v", err)
	}
	if wrote, err := EnsureThumb(src, dst, 250); err != nil || wrote {
		t.Fatalf("second derive = %v, %v; want a fresh thumb found and nothing written", wrote, err)
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("read thumb: %v", err)
	}
	if !bytes.Equal(got, sentinel) {
		t.Error("a fresh thumb was re-derived instead of reused")
	}
	// Restore the real thumb for the staleness half below.
	if err := os.WriteFile(dst, first, 0o600); err != nil {
		t.Fatalf("restore thumb: %v", err)
	}

	// Now replace the portrait the way the enricher does — same path,
	// different content, newer mtime — and require a re-derive.
	replaced := encodeTestImage(t, 900, 600, 70)
	if err := os.WriteFile(src, replaced, 0o600); err != nil {
		t.Fatalf("replace source: %v", err)
	}
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(src, future, future); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	if wrote, err := EnsureThumb(src, dst, 250); err != nil || !wrote {
		t.Fatalf("re-derive = %v, %v; want it to say it wrote the thumb again", wrote, err)
	}
	second, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("read re-derived thumb: %v", err)
	}
	if string(first) == string(second) {
		t.Error("thumb was not re-derived after the source changed under a fixed key")
	}
	// The replacement is landscape 900x600, so the longest side rules.
	w, h, _ := decodeDims(t, second)
	if w != 250 || h != 166 {
		t.Errorf("re-derived dims = %dx%d, want 250x166 (longest side capped)", w, h)
	}
	if wrote, err := EnsureThumb(src, dst, 250); err != nil || wrote {
		t.Errorf("a source from the future = %v, %v; want its thumb found, not made at every call", wrote, err)
	}
}

// TestAPictureReplacedDuringItsCopyIsCopiedAgain: the new picture takes the
// old one's place once that was read, and the old one's copy, written after it,
// is the younger file: left there it would pass for fresh for good. The times
// are set by hand, since two writes can share one tick of the clock.
func TestAPictureReplacedDuringItsCopyIsCopiedAgain(t *testing.T) {
	old, next := encodeTestImage(t, 1000, 1000, 90), encodeTestImage(t, 900, 600, 70)
	asLong := append(bytes.Clone(next), make([]byte, len(old)-len(next))...)
	read := time.Now().Add(-time.Minute)
	put := func(src string, picture []byte, at time.Time) error {
		return errors.Join(os.WriteFile(src, picture, 0o600), os.Chtimes(src, at, at))
	}
	for name, replace := range map[string]func(src string) error{
		"as long": func(src string) error { return put(src, asLong, read.Add(30*time.Second)) },
		"as old":  func(src string) error { return put(src, next, read) },
		"gone":    os.Remove,
	} {
		src := filepath.Join(t.TempDir(), "artist-x.jpg")
		dst := src + "-250"
		if err := put(src, old, read); err != nil {
			t.Fatal(err)
		}
		prev := atomicwrite.SetRenameFuncForTest(func(from, to string) error {
			if to != dst {
				return os.Rename(from, to)
			}
			return errors.Join(replace(src), os.Rename(from, to))
		})
		wrote, err := EnsureThumb(src, dst, 250)
		atomicwrite.SetRenameFuncForTest(prev)
		_, left := os.Stat(dst)
		if wrote || !errors.Is(err, errThumbSourceReplaced) || !errors.Is(left, os.ErrNotExist) {
			t.Errorf("%s: wrote %v, error %v, the old picture's copy: %v; want it gone and the error to say why", name, wrote, err, left)
		}
		if name == "gone" {
			continue
		}
		for _, want := range []bool{true, false} {
			if wrote, err := EnsureThumb(src, dst, 250); err != nil || wrote != want {
				t.Errorf("%s: the next call wrote a copy: %v, %v; want %v", name, wrote, err, want)
			}
		}
		copied, err := os.ReadFile(dst)
		if err != nil {
			t.Fatal(err)
		}
		if w, h, _ := decodeDims(t, copied); w != 250 || h != 166 {
			t.Errorf("%s: the copy there now is %dx%d, want the new picture's 250x166", name, w, h)
		}
		// The cache's cap evicts by a copy's time, so that is its own.
		if fi, err := os.Stat(dst); err != nil || fi.ModTime().Before(read.Add(45*time.Second)) {
			t.Errorf("%s: the copy has the time of its picture, or an older one: %v, %v", name, fi, err)
		}
	}
}

// TestEnsureThumbDeclinesPassthroughBytes pins the guard against
// scaleLocalArtworkImpl's verbatim paths. A JPEG over the source-
// dimension caps is returned UNCHANGED by the scaler; writing those
// bytes under a `-250` name would make the filename lie exactly the way
// the historical `-500` suffix already does.
func TestEnsureThumbDeclinesPassthroughBytes(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "huge.jpg")
	// Over localArtMaxSourceAxisPx (16000) on the long axis: the scaler
	// refuses to decode and hands the input straight back.
	writeArtFixture(t, src, 16_001, 4, 60)
	dst := filepath.Join(dir, ThumbsDirName, "huge-250.jpg")

	wrote, err := EnsureThumb(src, dst, 250)
	if wrote || !ErrThumbNotNeeded(err) {
		t.Fatalf("EnsureThumb = %v, %v; want nothing written and errThumbNotNeeded", wrote, err)
	}
	if _, statErr := os.Stat(dst); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("passthrough bytes were written as a thumb; stat err = %v", statErr)
	}
}

// TestEnsureThumbWritesEvenWhenTheScaledFileIsLarger pins that the
// decline is DIMENSIONAL, not byte-based. A downscale is not guaranteed
// to shrink a file — a low-detail source re-encoded at q82 can grow —
// and a byte comparison would discard a perfectly good thumbnail and
// serve the oversized source, silently not honouring ?size=.
//
// The fixture forces the awkward case rather than hoping for it: a
// nearly-flat source stored at very low quality (few bytes, many
// pixels), derived at a target whose re-encode is comparable in size.
func TestEnsureThumbWritesEvenWhenTheScaledFileIsLarger(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "flat.jpg")
	source := writeArtFixture(t, src, 400, 400, 5) // tiny bytes, 400 px
	dst := filepath.Join(dir, ThumbsDirName, "flat-250.jpg")

	if _, err := EnsureThumb(src, dst, 250); err != nil {
		t.Fatalf("EnsureThumb: %v", err)
	}
	out, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("read thumb: %v", err)
	}
	// The fixture's own precondition, asserted rather than assumed: if
	// the thumbnail came out SMALLER, the byte-length form this test
	// exists to reject would have written it too, and the test would
	// pass while pinning nothing. A different encoder — or a tweak to
	// the quality constant — could silently put it in that state.
	if len(out) <= len(source) {
		t.Fatalf("fixture no longer reproduces growth: source %d bytes, thumb %d — "+
			"this test cannot distinguish the dimensional check from the byte-length one",
			len(source), len(out))
	}
	w, h, _ := decodeDims(t, out)
	if w != 250 || h != 250 {
		t.Errorf("thumb dims = %dx%d, want 250x250", w, h)
	}
	t.Logf("source %d bytes @400px -> thumb %d bytes @250px (growth is the point)",
		len(source), len(out))
}

func TestEnsureThumbMissingSourceIsAnError(t *testing.T) {
	dir := t.TempDir()
	wrote, err := EnsureThumb(filepath.Join(dir, "nope.jpg"), filepath.Join(dir, "t.jpg"), 250)
	if wrote || err == nil || ErrThumbNotNeeded(err) {
		t.Fatalf("EnsureThumb on a missing source = %v, %v; want a real error", wrote, err)
	}
}
