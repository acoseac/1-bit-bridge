package main

// The music of the trial: small songs that a player takes, each of its own
// bytes, with a title and an album.

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"os"
	"path"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"golang.org/x/text/unicode/norm"

	"github.com/acoseac/1-bit-bridge/internal/flactest"
)

// trialTags is what a song says of itself.
type trialTags struct{ title, album string }

// trialKinds are the files that the trial makes, by their endings.
var trialKinds = []string{"flac", "mp3", "m4a", "dsf", "wav"}

// trialSong is a song of that kind with size bytes of its own beside its tags
// and its frames, different ones for each seed.
func trialSong(kind string, tags trialTags, size int, seed uint64) []byte {
	noise := trialNoise(size, seed)
	switch kind {
	case "flac":
		return trialFLAC(tags, noise, int64(seed%30000))
	case "mp3":
		return trialMP3(tags, noise)
	case "m4a":
		return trialM4A(tags, noise)
	case "dsf":
		return trialDSF(tags, noise)
	case "wav":
		return trialWAV(tags, noise)
	}
	panic("no song of the kind " + kind)
}

func trialNoise(size int, seed uint64) []byte {
	var key [32]byte
	binary.LittleEndian.PutUint64(key[:], seed)
	noise := make([]byte, size)
	_, _ = rand.NewChaCha8(key).Read(noise)
	return noise
}

// trialFLAC is a tenth of a second of one value, its tags, and noise in a block
// for applications.
func trialFLAC(tags trialTags, noise []byte, value int64) []byte {
	plain := flactest.Stream(44100, 2, 16, 4410, value)
	const head = 4 + 4 + 34 // the mark, and the first block, which is the last of a plain stream
	var said bytes.Buffer
	word := func(s string) {
		_ = binary.Write(&said, binary.LittleEndian, uint32(len(s)))
		said.WriteString(s)
	}
	word("trial")
	_ = binary.Write(&said, binary.LittleEndian, uint32(3))
	word("TITLE=" + tags.title)
	word("ALBUM=" + tags.album)
	word("ARTIST=The Trial")
	var out bytes.Buffer
	out.Write(plain[:head])
	out.Bytes()[4] &^= 0x80
	block := func(kind byte, body []byte) {
		out.Write([]byte{kind, byte(len(body) >> 16), byte(len(body) >> 8), byte(len(body))})
		out.Write(body)
	}
	for len(noise) > 0 {
		part := noise[:min(len(noise), 1<<23)]
		noise = noise[len(part):]
		block(2, append([]byte("tria"), part...))
	}
	block(4|0x80, said.Bytes())
	out.Write(plain[head:])
	return out.Bytes()
}

// trialID3 is a tag of ID3v2.3, in Latin letters alone.
func trialID3(tags trialTags, noise []byte) []byte {
	var frames bytes.Buffer
	frame := func(id string, body []byte) {
		frames.WriteString(id)
		_ = binary.Write(&frames, binary.BigEndian, uint32(len(body)))
		frames.Write([]byte{0, 0})
		frames.Write(body)
	}
	frame("TIT2", append([]byte{0}, tags.title...))
	frame("TALB", append([]byte{0}, tags.album...))
	frame("TPE1", []byte("\x00The Trial"))
	if len(noise) > 0 {
		frame("PRIV", append([]byte("trial\x00"), noise...))
	}
	n := frames.Len()
	return append([]byte{'I', 'D', '3', 3, 0, 0, byte(n >> 21 & 0x7f), byte(n >> 14 & 0x7f), byte(n >> 7 & 0x7f), byte(n & 0x7f)}, frames.Bytes()...)
}

// trialMP3 is a tag and silent frames of MPEG-1 Layer III, 128 kbit/s at 44.1 kHz.
func trialMP3(tags trialTags, noise []byte) []byte {
	out := trialID3(tags, noise)
	frame := make([]byte, 417)
	copy(frame, []byte{0xff, 0xfb, 0x90, 0x00})
	for range 8 {
		out = append(out, frame...)
	}
	return out
}

// trialBlock is how many bytes of one channel stand together in a DSF file.
const trialBlock = 4096

// trialDSF is the noise as DSD64 in stereo, and a tag behind it.
func trialDSF(tags trialTags, noise []byte) []byte {
	blocks := max(1, (len(noise)+2*trialBlock-1)/(2*trialBlock))
	data := make([]byte, blocks*2*trialBlock)
	copy(data, noise)
	tag := trialID3(tags, nil)
	return slices.Concat(trialDSFHead(int64(blocks), len(tag)), data, tag)
}

// trialDSFHead is what stands in front of the music of a DSF file, which has that
// many blocks for each of its two channels, and a tag of so many bytes behind them.
func trialDSFHead(blocks int64, tag int) []byte {
	var out bytes.Buffer
	le := func(v ...any) {
		for _, one := range v {
			_ = binary.Write(&out, binary.LittleEndian, one)
		}
	}
	music := blocks * 2 * trialBlock
	behind := 28 + 52 + 12 + music
	out.WriteString("DSD ")
	le(uint64(28), uint64(behind+int64(tag)), uint64(behind))
	out.WriteString("fmt ")
	le(uint64(52), uint32(1), uint32(0), uint32(2), uint32(2), uint32(2822400), uint32(1), uint64(blocks*trialBlock*8), uint32(trialBlock), uint32(0))
	out.WriteString("data")
	le(uint64(12 + music))
	return out.Bytes()
}

// trialWAV is the noise as 16 bits at 44.1 kHz in stereo.
func trialWAV(tags trialTags, noise []byte) []byte {
	data := append(noise, make([]byte, (4-len(noise)%4)%4)...)
	return trialRIFF(trialInfo(tags), data)
}

// trialSized is a WAV file of exactly size bytes.
func trialSized(tags trialTags, size int, seed uint64) []byte {
	info := trialInfo(tags)
	return trialRIFF(info, trialNoise(size-len(trialRIFF(info, nil)), seed))
}

// trialInfo is the tags of a WAV file.
func trialInfo(tags trialTags) []byte {
	var info bytes.Buffer
	info.WriteString("INFO")
	word := func(id, s string) {
		s += "\x00"
		if len(s)%2 == 1 {
			s += "\x00"
		}
		info.WriteString(id)
		_ = binary.Write(&info, binary.LittleEndian, uint32(len(s)))
		info.WriteString(s)
	}
	word("INAM", tags.title)
	word("IPRD", tags.album)
	word("IART", "The Trial")
	return info.Bytes()
}

func trialRIFF(info, data []byte) []byte {
	var body bytes.Buffer
	chunk := func(id string, b []byte) {
		body.WriteString(id)
		_ = binary.Write(&body, binary.LittleEndian, uint32(len(b)))
		body.Write(b)
	}
	var form bytes.Buffer
	for _, v := range []any{uint16(1), uint16(2), uint32(44100), uint32(44100 * 4), uint16(4), uint16(16)} {
		_ = binary.Write(&form, binary.LittleEndian, v)
	}
	chunk("fmt ", form.Bytes())
	chunk("LIST", info)
	chunk("data", data)
	out := append([]byte("RIFF"), binary.LittleEndian.AppendUint32(nil, uint32(4+body.Len()))...)
	return append(append(out, "WAVE"...), body.Bytes()...)
}

// trialM4A is a second of silence in AAC, with the noise in a box that a player
// passes over.
func trialM4A(tags trialTags, noise []byte) []byte {
	box := func(kind string, parts ...[]byte) []byte {
		n := 8
		for _, p := range parts {
			n += len(p)
		}
		out := append(binary.BigEndian.AppendUint32(nil, uint32(n)), kind...)
		for _, p := range parts {
			out = append(out, p...)
		}
		return out
	}
	be := func(v ...uint32) (out []byte) {
		for _, one := range v {
			out = binary.BigEndian.AppendUint32(out, one)
		}
		return out
	}
	silence := []byte{0x21, 0x10, 0x04, 0x60, 0x8c, 0x1c}
	const frames, rate = 43, 44100
	matrix := be(1<<16, 0, 0, 0, 1<<16, 0, 0, 0, 1<<30)
	lasts := uint32(frames * 1024)
	kind := box("ftyp", []byte("M4A \x00\x00\x02\x00M4A mp42isom"))
	heard := box("mdat", bytes.Repeat(silence, frames))
	decoder := []byte{0x03, 0x19, 0, 1, 0, 0x04, 0x11, 0x40, 0x15, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0x05, 0x02, 0x12, 0x10, 0x06, 0x01, 0x02}
	entry := box("mp4a", []byte{0, 0, 0, 0, 0, 0, 0, 1}, be(0, 0), []byte{0, 2, 0, 16, 0, 0, 0, 0}, be(rate<<16), box("esds", be(0), decoder))
	table := box("stbl",
		box("stsd", be(0, 1), entry),
		box("stts", be(0, 1, frames, 1024)),
		box("stsc", be(0, 1, 1, frames, 1)),
		box("stsz", be(0, uint32(len(silence)), frames)),
		box("stco", be(0, 1, uint32(len(kind)+8))))
	track := box("trak",
		box("tkhd", be(7, 0, 0, 1, 0, lasts, 0, 0), []byte{0, 0, 0, 0, 1, 0, 0, 0}, matrix, be(0, 0)),
		box("mdia",
			box("mdhd", be(0, 0, 0, rate, lasts), []byte{0x55, 0xc4, 0, 0}),
			box("hdlr", be(0, 0), []byte("soun"), be(0, 0, 0), []byte{0}),
			box("minf", box("smhd", be(0, 0)), box("dinf", box("dref", be(0, 1), box("url ", be(1)))), table)))
	said := func(id, s string) []byte { return box(id, box("data", be(1, 0), []byte(s))) }
	about := box("udta", box("meta", be(0), box("hdlr", be(0, 0), []byte("mdirappl"), be(0, 0), []byte{0}),
		box("ilst", said("\xa9nam", tags.title), said("\xa9alb", tags.album), said("\xa9ART", "The Trial"))))
	film := box("moov", box("mvhd", be(0, 0, 0, rate, lasts, 1<<16), []byte{1, 0, 0, 0}, be(0, 0), matrix, be(0, 0, 0, 0, 0, 0, 2)), track, about)
	return bytes.Join([][]byte{kind, heard, film, box("free", noise)}, nil)
}

// put writes one file into a library folder of either bridge, an hour old, as the
// trial's own doing.
func (r *trialRig) put(root, rel string, data []byte) {
	r.t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		r.t.Fatal(err)
	}
	was := time.Now().Add(-time.Hour)
	if err := os.Chtimes(p, was, was); err != nil {
		r.t.Fatal(err)
	}
}

// retag puts other bytes in a file's place, as a program for tags does: it has
// the time of the change.
func (r *trialRig) retag(p string, data []byte) {
	r.t.Helper()
	if err := os.WriteFile(p, data, 0o644); err != nil {
		r.t.Fatal(err)
	}
	now := time.Now().Add(-time.Minute)
	if err := os.Chtimes(p, now, now); err != nil {
		r.t.Fatal(err)
	}
}

// trialSpoil changes one byte in the middle of a file, which keeps its size and,
// where it is to, its time.
func trialSpoil(t *testing.T, p string, keepTime bool) {
	t.Helper()
	info, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(p, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	one := make([]byte, 1)
	if _, err := f.ReadAt(one, info.Size()/2); err != nil {
		t.Fatal(err)
	}
	one[0] ^= 1
	if _, err := f.WriteAt(one, info.Size()/2); err != nil {
		t.Fatal(err)
	}
	if keepTime {
		if err := os.Chtimes(p, info.ModTime(), info.ModTime()); err != nil {
			t.Fatal(err)
		}
	}
}

// album writes an album of n songs into a library folder of either bridge, one of
// each kind in turn, each with size bytes of its own beside what the kind needs,
// and returns their paths and tags as Library should have them.
func (r *trialRig) album(root, name string, n, size int, seed uint64) map[string]trialTags {
	r.t.Helper()
	songs := map[string]trialTags{}
	for i := range n {
		kind := trialKinds[i%len(trialKinds)]
		tags := trialTags{title: fmt.Sprintf("Song %d of %s", i+1, path.Base(name)), album: path.Base(name)}
		rel := fmt.Sprintf("%s/%02d.%s", name, i+1, kind)
		r.put(root, rel, trialSong(kind, tags, size, seed<<16|uint64(i)))
		songs[trialNamed(rel)] = tags
	}
	return songs
}

// trialNamed is the name that a file has in the library: its path below its
// library folder, composed. A byte that is no UTF-8 is what the console makes of
// it; no library has such a file.
func trialNamed(rel string) string { return string([]rune(norm.NFC.String(rel))) }
