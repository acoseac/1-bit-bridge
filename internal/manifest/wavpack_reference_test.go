package manifest

// The WavPack reference corpus (backlog B767): files the reference encoder
// wrote from synthetic PCM, and the PCM the reference decoder made of them,
// in testdata/b489/reference. Its README records how each file was made and
// what each decode gave; testdata/gen/wavpack_reference_fixtures.py makes
// them. These tests read the committed files alone and run no decoder: each
// file is the bytes the README records, and each saved decode is the source
// it was made from, regenerated here from its formula, or differs from it,
// as the README records. Replaying a decode needs wvunpack.
// extractors_wavpack_ape_test.go and scanner_wavpack_correction_test.go read
// the encoded files as the bridge reads a library's.

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// referenceDir is the corpus's folder, relative to the package.
var referenceDir = filepath.Join("testdata", "b489", "reference")

// The sources' format: 16-bit stereo PCM at 48 kHz, four bytes a frame.
const (
	referenceRate       = 48000
	referenceChannels   = 2
	referenceBits       = 16
	referenceFrameBytes = referenceChannels * referenceBits / 8
)

// referenceSource is one synthetic source: its length in frames and the seed
// of each channel's xorshift32 generator.
type referenceSource struct {
	name        string
	frames      int
	left, right uint32
}

// The two sources: the first, of which the lossless file and the first pair
// are, and the donor, one frame longer, whose own pair is the donor pair and
// whose correction file the swap lays beside the first hybrid file.
var (
	referenceFirst = referenceSource{name: "first", frames: 6000, left: 0x9E3779B9, right: 0x7F4A7C15}
	referenceDonor = referenceSource{name: "donor", frames: 6001, left: 0x85EBCA6B, right: 0xC2B2AE35}
)

// pcm returns the source's PCM, regenerated from its formula as the generator
// wrote it: a channel's sample n is the top 16 bits of its generator's state
// after n + 1 steps from its seed, a signed 16-bit value, and frame n is the
// left sample then the right, each little-endian.
func (s referenceSource) pcm() []byte {
	out := make([]byte, 0, s.frames*referenceFrameBytes)
	l, r := s.left, s.right
	for range s.frames {
		l, r = xorshift32(l), xorshift32(r)
		out = binary.LittleEndian.AppendUint16(out, uint16(l>>16))
		out = binary.LittleEndian.AppendUint16(out, uint16(r>>16))
	}
	return out
}

// xorshift32 is one step of Marsaglia's xorshift32 generator.
func xorshift32(x uint32) uint32 {
	x ^= x << 13
	x ^= x >> 17
	x ^= x << 5
	return x
}

// duration is the source's length in seconds: its frames over its rate, as a
// header that states the frames at 48 kHz gives it.
func (s referenceSource) duration() float64 {
	return float64(s.frames) / referenceRate
}

// referenceSHA256 is the SHA-256 of each file of the corpus but its README,
// as the README records it: the encoded files and the saved decodes.
var referenceSHA256 = map[string]string{
	"first-lossless.wv":      "8997895910034cdde809e374a6679905b8a3878eef2307bc4818f6fdae0f3484",
	"first-hybrid.wv":        "a56884e28fdc64f8e5e7865e0e0eeded3816d5ac54a69a7a18d9a27bd9a9b39b",
	"first-hybrid.wvc":       "1995c125c9fdd769533fb3bc12d8937db109d60a646c0c8ddef2718c98bf13c0",
	"donor-hybrid.wv":        "d4e874a864a92e24f0a19305f06acaa85d8b228bdc03425860299942cee97ebb",
	"donor-hybrid.wvc":       "82182a028a6c398d3913c916da474e830c2d36f4d0933fe120cc494635eb3b06",
	"first.pcm":              "90789ec062003a83293d1eabec0b54dbf314a5897036dd21168a4ac546ae8e57",
	"donor.pcm":              "73889d295ab01be510b1a85314129967cdf7a6d0c94b4339db342149c1bf9e1b",
	"first-hybrid-lossy.pcm": "df40e68e1cd754b7ddb16535db555c724fce3456e01fd60688657662e72ca5c7",
}

// referenceDecode is one decode the README records: the reference decoder's
// flags, the corpus files laid out for it in a folder of their own under the
// names it was handed (a correction file under its .wv's stem), its exit
// status and, where it succeeded, the corpus file holding the PCM it wrote,
// the source that PCM is compared with, and whether it is that source's PCM
// byte for byte (lossless) or differs from it in a sample at least.
type referenceDecode struct {
	name     string
	flags    []string
	files    map[string]string // the name the decoder was handed: the corpus file
	exit     int
	output   string // "" for a decode that failed: nothing of it is saved
	source   referenceSource
	lossless bool
}

// referenceDecodes are the decodes the README records, in its order.
var referenceDecodes = []referenceDecode{
	{name: "the lossless file", files: map[string]string{"first-lossless.wv": "first-lossless.wv"},
		output: "first.pcm", source: referenceFirst, lossless: true},
	{name: "the first pair", files: map[string]string{"first-hybrid.wv": "first-hybrid.wv", "first-hybrid.wvc": "first-hybrid.wvc"},
		output: "first.pcm", source: referenceFirst, lossless: true},
	{name: "the donor pair", files: map[string]string{"donor-hybrid.wv": "donor-hybrid.wv", "donor-hybrid.wvc": "donor-hybrid.wvc"},
		output: "donor.pcm", source: referenceDonor, lossless: true},
	{name: "the first hybrid file, its correction file ignored", flags: []string{"-i"},
		files:  map[string]string{"first-hybrid.wv": "first-hybrid.wv", "first-hybrid.wvc": "first-hybrid.wvc"},
		output: "first-hybrid-lossy.pcm", source: referenceFirst},
	{name: "the first hybrid file beside the donor correction file under its stem",
		files: map[string]string{"first-hybrid.wv": "first-hybrid.wv", "first-hybrid.wvc": "donor-hybrid.wvc"},
		exit:  1, source: referenceFirst},
}

// referenceFile reads the corpus file name.
func referenceFile(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(referenceDir, name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// referenceCorrectionName is the name of the correction file beside the
// corpus file wv: its stem and .wvc, as an encode names the pair.
func referenceCorrectionName(wv string) string {
	return strings.TrimSuffix(wv, ".wv") + ".wvc"
}

// layOutReference writes the corpus file wv into dir under its own name, at
// t0, and the corpus file wvc, unless it is "", beside it under the .wv's
// stem, a minute later; it returns the .wv's path.
func layOutReference(t *testing.T, dir, wv, wvc string) string {
	t.Helper()
	p := filepath.Join(dir, wv)
	writeFixtureFile(t, p, referenceFile(t, wv))
	setMTime(t, p, t0)
	if wvc != "" {
		c := filepath.Join(dir, referenceCorrectionName(wv))
		writeFixtureFile(t, c, referenceFile(t, wvc))
		setMTime(t, c, t0.Add(time.Minute))
	}
	return p
}

// referenceLossless is what a lossless WavPack track of the source s states:
// WAVPACK, 16-bit integer at the sources' rate and channels, not DSD, and the
// source's length.
func referenceLossless(s referenceSource) formatFacts {
	return formatFacts{CodecWavPack, referenceRate, referenceBits, referenceChannels, false, SampleFormatInteger, s.duration()}
}

// referenceLossy is what a hybrid WavPack track of the source s states with
// no correction file it matches: WAVPACK-LOSSY at the sources' rate and
// channels, not DSD, the source's length, and no depth or sample kind.
func referenceLossy(s referenceSource) formatFacts {
	return formatFacts{CodecWavPackLossy, referenceRate, 0, referenceChannels, false, "", s.duration()}
}

// TestTheWavPackReferenceCorpusIsTheBytesItsREADMERecords pins the corpus to
// its record: the folder holds the encoded files, the saved decodes and the
// README, and nothing else; each file's SHA-256 is the one recorded here, on
// a line of the README beside its name; and every file a decode was handed or
// saved is one of them.
func TestTheWavPackReferenceCorpusIsTheBytesItsREADMERecords(t *testing.T) {
	files := slices.Sorted(maps.Keys(referenceSHA256))
	entries, err := os.ReadDir(referenceDir)
	if err != nil {
		t.Fatal(err)
	}
	var listed []string
	for _, e := range entries {
		listed = append(listed, e.Name())
	}
	corpus := append([]string{"README.md"}, files...)
	slices.Sort(corpus)
	if !slices.Equal(listed, corpus) {
		t.Errorf("the corpus holds %q, want %q", listed, corpus)
	}
	readme := strings.Split(string(referenceFile(t, "README.md")), "\n")
	for _, name := range files {
		t.Run(name, func(t *testing.T) {
			want := referenceSHA256[name]
			sum := sha256.Sum256(referenceFile(t, name))
			if got := hex.EncodeToString(sum[:]); got != want {
				t.Errorf("SHA-256 %s, want %s", got, want)
			}
			for _, line := range readme {
				if strings.Contains(line, want) {
					if !strings.Contains(line, "`"+name+"`") {
						t.Errorf("the README gives %s's SHA-256 first on a line that does not name it: %q", name, line)
					}
					return
				}
			}
			t.Errorf("the README records no SHA-256 %s for %s", want, name)
		})
	}
	for _, d := range referenceDecodes {
		for _, file := range d.files {
			if _, ok := referenceSHA256[file]; !ok {
				t.Errorf("%s: its input %s is no file of the corpus", d.name, file)
			}
		}
		if _, ok := referenceSHA256[d.output]; d.output != "" && !ok {
			t.Errorf("%s: its output %s is no file of the corpus", d.name, d.output)
		}
	}
}

// TestTheSavedWavPackDecodesAreTheirSourcesPCM checks each saved decode
// against its source, regenerated here from the source's formula and never
// read from the corpus: a decode the README records as lossless is the
// source's PCM byte for byte, frame for frame; the decode of the first hybrid
// file with its correction file ignored holds the source's frames and differs
// from it in a sample at least. It asks no hash, so a decode that does not
// hold its source fails here whatever the hashes say; the decode that failed
// saved nothing, which the corpus's listing pins.
func TestTheSavedWavPackDecodesAreTheirSourcesPCM(t *testing.T) {
	for _, d := range referenceDecodes {
		if d.exit != 0 {
			continue
		}
		t.Run(d.name, func(t *testing.T) {
			got, err := os.ReadFile(filepath.Join(referenceDir, d.output))
			if err != nil {
				t.Fatal(err)
			}
			want := d.source.pcm()
			if len(got) != len(want) {
				t.Fatalf("%s holds %d bytes, %d frames; the %s source is %d frames", d.output, len(got),
					len(got)/referenceFrameBytes, d.source.name, d.source.frames)
			}
			first, differing := -1, 0
			for i := 0; i < len(got); i += 2 {
				if got[i] != want[i] || got[i+1] != want[i+1] {
					if first < 0 {
						first = i / 2
					}
					differing++
				}
			}
			switch {
			case d.lossless && differing != 0:
				t.Errorf("%s differs from the %s source in %d of its %d samples, the first at frame %d, channel %d: a lossless decode is its source",
					d.output, d.source.name, differing, len(want)/2, first/referenceChannels, first%referenceChannels)
			case !d.lossless && differing == 0:
				t.Errorf("%s is the %s source's PCM: the decode with the correction file ignored is lossy",
					d.output, d.source.name)
			}
		})
	}
}
