package manifest

// The WavPack reference corpus (backlog B767): files the reference encoder
// wrote from synthetic PCM, and the PCM the reference decoder made of them,
// in testdata/b489/reference. Its README records how each file was made and
// what each decode gave; testdata/gen/wavpack_reference_fixtures.py makes
// them. These tests read the committed files alone and run no decoder: each
// file is the bytes the README records, each decode's row of the README is
// the decode recorded here, each saved decode is the source it was made from,
// regenerated here from its formula, or differs from it, as the README
// records, and the longer source's correction file differs from the first
// stream in its length alone. Replaying a decode needs wvunpack.
// extractors_wavpack_ape_test.go and scanner_wavpack_correction_test.go read
// the encoded files as the bridge reads a library's.

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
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

// The three sources: the first, of which the lossless file and the first pair
// are; the donor, seeds of its own and one frame longer, whose own pair is the
// donor pair; and the longer source, the first source's seeds and one frame
// longer, whose own pair is the longer pair. The two swaps lay the donor's
// and the longer source's correction files beside the first hybrid file.
var (
	referenceFirst  = referenceSource{name: "first", frames: 6000, left: 0x9E3779B9, right: 0x7F4A7C15}
	referenceDonor  = referenceSource{name: "donor", frames: 6001, left: 0x85EBCA6B, right: 0xC2B2AE35}
	referenceLonger = referenceSource{name: "longer", frames: 6001, left: 0x9E3779B9, right: 0x7F4A7C15}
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
	"longer-hybrid.wv":       "cf7314f39315b3004e584ec05fd7cb2df9780ff0d4b9153c5c1c5dc1a5947d69",
	"longer-hybrid.wvc":      "07bbf78aab6eb8c747bb00b4b6ed8c1d37df1c56bec3a31360cbd7e52ba2fc2f",
	"first.pcm":              "90789ec062003a83293d1eabec0b54dbf314a5897036dd21168a4ac546ae8e57",
	"donor.pcm":              "73889d295ab01be510b1a85314129967cdf7a6d0c94b4339db342149c1bf9e1b",
	"longer.pcm":             "9ef151dd42494aa88a3cd327a3a20c68afb08829501dc4784cb8579d8e86c2a0",
	"first-hybrid-lossy.pcm": "df40e68e1cd754b7ddb16535db555c724fce3456e01fd60688657662e72ca5c7",
}

// referenceDecode is one decode the README records: the reference decoder's
// flags; the corpus files laid out for it in a folder of their own under the
// names it was handed (a correction file under its .wv's stem); its exit
// status; and, where it succeeded, the corpus file holding the PCM it wrote,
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

// wv is the .wv the decode was handed, by the name it was handed under.
func (d referenceDecode) wv() string {
	for name := range d.files {
		if strings.HasSuffix(name, ".wv") {
			return name
		}
	}
	return ""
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
	{name: "the longer pair", files: map[string]string{"longer-hybrid.wv": "longer-hybrid.wv", "longer-hybrid.wvc": "longer-hybrid.wvc"},
		output: "longer.pcm", source: referenceLonger, lossless: true},
	{name: "the first hybrid file beside the longer correction file under its stem",
		files: map[string]string{"first-hybrid.wv": "first-hybrid.wv", "first-hybrid.wvc": "longer-hybrid.wvc"},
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

// readmeSection returns the lines of the README's section headed "## " and
// title, up to the next "## " heading, failing the test where it has none.
func readmeSection(t *testing.T, readme, title string) []string {
	t.Helper()
	lines := strings.Split(strings.ReplaceAll(readme, "\r\n", "\n"), "\n")
	for i, line := range lines {
		if line != "## "+title {
			continue
		}
		end := i + 1
		for end < len(lines) && !strings.HasPrefix(lines[end], "## ") {
			end++
		}
		return lines[i+1 : end]
	}
	t.Fatalf("the README has no section %q", title)
	return nil
}

// tableRows returns the trimmed cells of each body row of the Markdown tables
// in lines: every line that opens with "|", but each table's header row and
// its delimiter row.
func tableRows(lines []string) [][]string {
	var rows [][]string
	header := true
	for _, line := range lines {
		if !strings.HasPrefix(line, "|") {
			header = true
			continue
		}
		cells := strings.Split(strings.Trim(strings.TrimSpace(line), "|"), "|")
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		if header {
			header = false
			continue
		}
		if strings.Trim(strings.Join(cells, ""), "-: ") == "" {
			continue
		}
		rows = append(rows, cells)
	}
	return rows
}

// codeSpans returns the text of each code span in a table cell, in order.
func codeSpans(cell string) []string {
	var spans []string
	for {
		open := strings.Index(cell, "`")
		if open < 0 {
			return spans
		}
		end := strings.Index(cell[open+1:], "`")
		if end < 0 {
			return spans
		}
		spans = append(spans, cell[open+1:open+1+end])
		cell = cell[open+1+end+1:]
	}
}

// TestTheWavPackReferenceCorpusIsTheBytesItsREADMERecords pins the corpus to
// its record. The folder holds the encoded files, the saved decodes and the
// README, and nothing else. Each file's SHA-256 is the one recorded here, and
// the README's files table gives it, with the file's length, on that file's
// own row. Each decode's row of the README's decodes table is the decode
// recorded here: its replay command (the decoder's flags, the .wv it was
// handed and the .wav of that .wv's stem), each corpus file it was handed
// under its local name with that file's SHA-256, its exit status, the output
// saved with its SHA-256 or none, and its frames.
func TestTheWavPackReferenceCorpusIsTheBytesItsREADMERecords(t *testing.T) {
	names := slices.Sorted(maps.Keys(referenceSHA256))
	entries, err := os.ReadDir(referenceDir)
	if err != nil {
		t.Fatal(err)
	}
	var listed []string
	for _, e := range entries {
		listed = append(listed, e.Name())
	}
	corpus := append([]string{"README.md"}, names...)
	slices.Sort(corpus)
	if !slices.Equal(listed, corpus) {
		t.Errorf("the corpus holds %q, want %q", listed, corpus)
	}
	readme := string(referenceFile(t, "README.md"))
	t.Run("files", func(t *testing.T) {
		rows := map[string][]string{}
		for _, row := range tableRows(readmeSection(t, readme, "The files")) {
			if spans := codeSpans(row[0]); len(spans) == 1 && len(row) >= 3 {
				if _, twice := rows[spans[0]]; twice {
					t.Errorf("the files table gives %s two rows", spans[0])
				}
				rows[spans[0]] = row
			} else {
				t.Errorf("the files table's row %q names no one file", row)
			}
		}
		if got := slices.Sorted(maps.Keys(rows)); !slices.Equal(got, names) {
			t.Errorf("the files table lists %q, want %q", got, names)
		}
		for _, name := range names {
			t.Run(name, func(t *testing.T) {
				want := referenceSHA256[name]
				b := referenceFile(t, name)
				sum := sha256.Sum256(b)
				if got := hex.EncodeToString(sum[:]); got != want {
					t.Errorf("SHA-256 %s, want %s", got, want)
				}
				row, ok := rows[name]
				if !ok {
					t.Fatalf("the files table has no row for %s", name)
				}
				if got := codeSpans(row[2]); len(got) != 1 || got[0] != want {
					t.Errorf("the files table gives %s the SHA-256 %q, want %s", name, got, want)
				}
				if got := strings.ReplaceAll(row[1], ",", ""); got != strconv.Itoa(len(b)) {
					t.Errorf("the files table gives %s %s bytes, want %d", name, row[1], len(b))
				}
			})
		}
	})
	t.Run("decodes", func(t *testing.T) {
		rows := map[string][]string{}
		for _, row := range tableRows(readmeSection(t, readme, "What each decode gave")) {
			if _, twice := rows[row[0]]; twice {
				t.Errorf("the decodes table gives %q two rows", row[0])
			}
			rows[row[0]] = row
		}
		if len(rows) != len(referenceDecodes) {
			t.Errorf("the decodes table holds %d rows, want %d", len(rows), len(referenceDecodes))
		}
		for _, d := range referenceDecodes {
			t.Run(d.name, func(t *testing.T) {
				row, ok := rows[d.name]
				if !ok || len(row) < 6 {
					t.Fatalf("the decodes table has no row of six cells for %q: %q", d.name, row)
				}
				wv := d.wv()
				replay := append(append([]string{"wvunpack"}, d.flags...), wv, "-o", strings.TrimSuffix(wv, ".wv")+".wav")
				if got := codeSpans(row[1]); len(got) != 1 || !slices.Equal(strings.Fields(got[0]), replay) {
					t.Errorf("replay command %q, want %q", got, strings.Join(replay, " "))
				}
				handed := map[string]string{}
				for _, part := range strings.Split(row[2], ";") {
					spans := codeSpans(part)
					if len(spans) != 3 {
						t.Errorf("handed %q: want a local name, a corpus file and its SHA-256", part)
						continue
					}
					handed[spans[0]] = spans[1]
					if spans[2] != referenceSHA256[spans[1]] {
						t.Errorf("%s handed as %s with the SHA-256 %s, want %s", spans[1], spans[0], spans[2], referenceSHA256[spans[1]])
					}
				}
				if !maps.Equal(handed, d.files) {
					t.Errorf("handed %v, want %v", handed, d.files)
				}
				if got := row[3]; got != strconv.Itoa(d.exit) {
					t.Errorf("exit %s, want %d", got, d.exit)
				}
				switch got := codeSpans(row[4]); {
				case d.output == "" && row[4] != "none saved":
					t.Errorf("saved output %q, want none saved", row[4])
				case d.output != "" && (len(got) != 2 || got[0] != d.output || got[1] != referenceSHA256[d.output]):
					t.Errorf("saved output %q, want %s with the SHA-256 %s", got, d.output, referenceSHA256[d.output])
				}
				wantFrames := ""
				if d.output != "" {
					wantFrames = strconv.Itoa(d.source.frames)
				}
				if got := strings.ReplaceAll(row[5], ",", ""); got != wantFrames {
					t.Errorf("frames %q, want %q", row[5], wantFrames)
				}
			})
		}
	})
}

// TestTheSavedWavPackDecodesAreTheirSourcesPCM checks each saved decode
// against its source, regenerated here from the source's formula and never
// read from the corpus: a decode the README records as lossless is the
// source's PCM byte for byte, frame for frame; the decode of the first hybrid
// file with its correction file ignored holds the source's frames and differs
// from it in a sample at least. It asks no hash, so a decode that does not
// hold its source fails here whatever the hashes say; the decodes that failed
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

// TestTheLongerCorrectionFileDiffersFromTheFirstStreamInItsLengthAlone reads
// what correctionMatches compares for the first hybrid file beside each
// correction file of the corpus. The longer source is the first source and
// one frame more, and its correction file agrees with first-hybrid.wv in all
// of it but the declared total and the end, 6,001 against 6,000 each: the
// swap it makes is refused on its length alone. The donor's correction file
// differs in its opening block's samples too, so its swap tells nothing of the
// length; the first pair's own correction file matches.
func TestTheLongerCorrectionFileDiffersFromTheFirstStreamInItsLengthAlone(t *testing.T) {
	if first, longer := referenceFirst.pcm(), referenceLonger.pcm(); !bytes.Equal(longer[:len(first)], first) {
		t.Fatal("the longer source's first 6,000 frames are not the first source's")
	}
	b := referenceFile(t, "first-hybrid.wv")
	wv, err := readWavPackStream(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	total, known := wv.header.totalSamples()
	if !known || !wv.statesItsLength() || total != uint64(referenceFirst.frames) {
		t.Fatalf("first-hybrid.wv states %d samples (known %v, from its start %v), want %d", total, known, wv.statesItsLength(), referenceFirst.frames)
	}
	correction := func(name string) wvCorrection {
		t.Helper()
		b := referenceFile(t, name)
		c, err := readWavPackCorrection(bytes.NewReader(b), int64(len(b)))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return c
	}
	longer := correction("longer-hybrid.wvc")
	for _, p := range []struct {
		what  string
		holds bool
	}{
		{"its opening block holds a correction bitstream", longer.correctionBits},
		{"a final block ends it", longer.finalFound},
		{"its opening block's index is the stream's", longer.first.blockIndex == wv.header.blockIndex},
		{"its opening block's samples are the stream's", longer.first.blockSamples == wv.header.blockSamples},
		{"its opening block's flags are the stream's", longer.first.flags == wv.header.flags},
	} {
		if !p.holds {
			t.Errorf("longer-hybrid.wvc: not so that %s, so its swap does not test the length alone", p.what)
		}
	}
	if wvcTotal, _ := longer.first.totalSamples(); correctionTotalAgrees(wv.header, longer.first) || wvcTotal != uint64(referenceLonger.frames) {
		t.Errorf("longer-hybrid.wvc states %d samples beside first-hybrid.wv's %d (agreeing %v), want %d, which disagrees",
			wvcTotal, total, correctionTotalAgrees(wv.header, longer.first), referenceLonger.frames)
	}
	if longer.final != uint64(referenceLonger.frames) {
		t.Errorf("longer-hybrid.wvc ends at sample %d, want %d, past first-hybrid.wv's %d", longer.final, referenceLonger.frames, total)
	}
	if correctionMatches(wv, longer) {
		t.Error("longer-hybrid.wvc matches first-hybrid.wv: a stream of another length is taken")
	}
	if donor := correction("donor-hybrid.wvc"); donor.first.blockSamples == wv.header.blockSamples {
		t.Errorf("donor-hybrid.wvc's opening block holds %d samples, the first stream's own: the record says its swap differs there too", donor.first.blockSamples)
	}
	if own := correction("first-hybrid.wvc"); !correctionMatches(wv, own) {
		t.Error("first-hybrid.wvc does not match its own stream")
	}
}
