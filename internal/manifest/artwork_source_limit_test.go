package manifest

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// pngChunk is one chunk of a PNG file, with its length and its checksum.
func pngChunk(kind string, data []byte) []byte {
	body := append([]byte(kind), data...)
	out := binary.BigEndian.AppendUint32(nil, uint32(len(data)))
	return binary.BigEndian.AppendUint32(append(out, body...), crc32.ChecksumIEEE(body))
}

// pngHeader is the start of a PNG file of w by h pixels, as far as
// image.DecodeConfig reads one; no picture follows. bits and colorType are the
// header's own numbers: 0 is grey, 2 colour, 3 a palette, and 4 and 6 are grey
// and colour with transparency.
func pngHeader(w, h int, bits, colorType byte) []byte {
	size := binary.BigEndian.AppendUint32(nil, uint32(w))
	size = binary.BigEndian.AppendUint32(size, uint32(h))
	out := append([]byte("\x89PNG\r\n\x1a\n"), pngChunk("IHDR", append(size, bits, colorType, 0, 0, 0))...)
	if colorType == 3 {
		out = append(out, pngChunk("PLTE", []byte{0, 0, 0, 255, 255, 255})...)
		out = append(out, pngChunk("tRNS", []byte{0})...)
	}
	return out
}

// jpegHeader is the start of a JPEG file of w by h pixels, as far as
// image.DecodeConfig reads one: one channel is grey, three are colour and four
// are CMYK.
func jpegHeader(w, h, channels int) []byte {
	out := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0, 16, 'J', 'F', 'I', 'F', 0, 1, 1, 0, 0, 1, 0, 1, 0, 0}
	out = append(out, 0xFF, 0xC0, 0, byte(8+3*channels), 8)
	out = binary.BigEndian.AppendUint16(out, uint16(h))
	out = binary.BigEndian.AppendUint16(out, uint16(w))
	out = append(out, byte(channels))
	for c := range channels {
		out = append(out, byte(c+1), 0x11, 0)
	}
	return out
}

// TestACoverIsJudgedByTheBytesItsDecodeTakes: a cover is decoded while its
// pixels take at most 192 MB in memory, at eight bytes each where a channel
// has 16 bits, grey too, and at four otherwise. So 24 megapixels are the most
// a picture with 16 bits a channel may have, and 48 stay the most for every
// JPEG and every PNG with 8 bits or fewer, whatever its decode really takes.
func TestACoverIsJudgedByTheBytesItsDecodeTakes(t *testing.T) {
	const wide = 6000
	pngOf := func(bits, colorType byte) func(h int) []byte {
		return func(h int) []byte { return pngHeader(wide, h, bits, colorType) }
	}
	jpegOf := func(channels int) func(h int) []byte {
		return func(h int) []byte { return jpegHeader(wide, h, channels) }
	}
	for _, tc := range []struct {
		name   string
		header func(h int) []byte
		// tallest is the height of the largest picture, 6000 pixels wide, that
		// is decoded.
		tallest int
	}{
		{"a PNG of 16-bit colour", pngOf(16, 2), 4000},
		{"a PNG of 16-bit colour with transparency", pngOf(16, 6), 4000},
		{"a PNG of 16-bit grey", pngOf(16, 0), 4000},
		{"a PNG of 16-bit grey with transparency", pngOf(16, 4), 4000},
		{"a PNG of 8-bit colour", pngOf(8, 2), 8000},
		{"a PNG of 8-bit colour with transparency", pngOf(8, 6), 8000},
		{"a PNG of 8-bit grey", pngOf(8, 0), 8000},
		{"a PNG of 8-bit grey with transparency", pngOf(8, 4), 8000},
		{"a PNG of black and white", pngOf(1, 0), 8000},
		{"a PNG with a palette", pngOf(8, 3), 8000},
		{"a colour JPEG", jpegOf(3), 8000},
		{"a grey JPEG", jpegOf(1), 8000},
		{"a CMYK JPEG", jpegOf(4), 8000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, h := range []int{tc.tallest, tc.tallest + 1} {
				cfg, _, err := image.DecodeConfig(bytes.NewReader(tc.header(h)))
				if err != nil || cfg.Width != wide || cfg.Height != h {
					t.Fatalf("fixture broken: the header reads as %dx%d (%v), want %dx%d", cfg.Width, cfg.Height, err, wide, h)
				}
				if got, want := overSourceCaps(cfg), h > tc.tallest; got != want {
					t.Errorf("%dx%d is too large to decode = %v, want %v", wide, h, got, want)
				}
			}
		})
	}
}

// TestACoversSideIsLimitedToo: a picture of more than 16,000 pixels on one side
// is not decoded, however few it has in all.
func TestACoversSideIsLimitedToo(t *testing.T) {
	for _, tc := range []struct {
		w, h     int
		tooLarge bool
	}{{16000, 1, false}, {1, 16000, false}, {16001, 1, true}, {1, 16001, true}} {
		cfg, _, err := image.DecodeConfig(bytes.NewReader(pngHeader(tc.w, tc.h, 8, 2)))
		if err != nil || cfg.Width != tc.w || cfg.Height != tc.h {
			t.Fatalf("fixture broken: the header reads as %dx%d (%v), want %dx%d", cfg.Width, cfg.Height, err, tc.w, tc.h)
		}
		if got := overSourceCaps(cfg); got != tc.tooLarge {
			t.Errorf("%dx%d is too large to decode = %v, want %v", tc.w, tc.h, got, tc.tooLarge)
		}
	}
}

// TestACoverOf16BitGreyWithATransparentShadeIsScaled: the header of such a PNG
// says grey, and its decode makes four channels of 16 bits, which is why
// 16-bit grey counts eight bytes a pixel. The cover is stored as any other, a
// JPEG of at most 1200 pixels a side.
func TestACoverOf16BitGreyWithATransparentShadeIsScaled(t *testing.T) {
	grey := image.NewGray16(image.Rect(0, 0, 1600, 1200))
	for i := range grey.Pix {
		grey.Pix[i] = byte(i >> 8)
	}
	var plain bytes.Buffer
	if err := png.Encode(&plain, grey); err != nil {
		t.Fatal(err)
	}
	// The shade has a chunk of its own behind the header, which ends with the
	// file's 33rd byte.
	src := slices.Concat(plain.Bytes()[:33], pngChunk("tRNS", []byte{0, 1}), plain.Bytes()[33:])
	cfg, _, err := image.DecodeConfig(bytes.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	decoded, _, err := image.Decode(bytes.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	if _, four := decoded.(*image.NRGBA64); !four || cfg.ColorModel != color.Gray16Model {
		t.Fatalf("fixture broken: the picture decodes to a %T, want four channels behind a grey header", decoded)
	}

	cacheDir := t.TempDir()
	id, ok := stampLocalArtwork(src, cacheDir)
	if !ok {
		t.Fatal("the cover was not stored")
	}
	stored, err := os.ReadFile(filepath.Join(cacheDir, id+"-500.jpg"))
	if err != nil {
		t.Fatal(err)
	}
	if w, h, format := decodeDims(t, stored); w != 1200 || h != 900 || format != "jpeg" {
		t.Errorf("the stored cover is a %s of %dx%d, want a jpeg of 1200x900", format, w, h)
	}
}
