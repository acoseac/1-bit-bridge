package upload

import (
	"errors"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// inDotNamedFolders are files in folders whose names start with dots and which
// a scan walks, since they are an album's or an artist's (fsutil.HiddenDir):
// three or more dots and then something else, or one dot and then an ASCII
// digit. The last two are one album spelled twice, its accent composed and
// decomposed, written by their code points: an upload keeps the spelling it is
// sent.
var inDotNamedFolders = []string{
	"Metallica/...And Justice for All/01.flac",
	".38 Special/01.flac",
	".5/....Baby/01.flac",
	".38.flac/01.flac",
	"Metallica/...And Justic\u00e9 for All/01.flac",
	"Metallica/...And Justice\u0301 for All/01.flac",
}

func TestValidateRelPath(t *testing.T) {
	const (
		accepted     = ""
		padded       = "leading or trailing whitespace"
		emptySegment = "empty path segment"
		backslash    = "contains a backslash"
		control      = "control character in segment"
		leadingDot   = "segment starts with a dot"
		trailingDot  = "segment ends with a dot or space"
	)
	type relPathCase struct {
		name string
		in   string
		// reason is what the refusal says after ErrInvalidPath's own words,
		// or accepted: the path comes back as it was sent.
		reason string
	}
	cases := []relPathCase{
		// Shapes a real library produces.
		{"simple", "Pink Floyd/Dark Side/01 Speak to Me.flac", accepted},
		{"root level file", "track.flac", accepted},
		{"unicode", "Zdob și Zdub/Ethnomecanica/01 Ливень.flac", accepted},
		{"spaces and punctuation", "AC-DC/Back in Black (Remaster)/01 Hells Bells.flac", accepted},
		{"cover art", "Artist/Album/cover.jpg", accepted},
		{"booklet", "Artist/Album/booklet.pdf", accepted},
		{"lyrics companion", "Artist/Album/01 Song.lrc", accepted},
		{"cue sheet", "Artist/Album/album.cue", accepted},
		{"uppercase extension", "Artist/Album/01 Song.FLAC", accepted},

		// Traversal and absolutes.
		{"parent traversal", "../etc/passwd.flac", `".." segment`},
		{"embedded traversal", "Artist/../../etc/passwd.flac", `".." segment`},
		{"dot segment", "Artist/./Album/x.flac", `"." segment`},
		{"absolute", "/etc/passwd.flac", "absolute"},
		{"drive qualified", "C:/Windows/x.flac", "drive-qualified"},
		{"unc-ish", "//server/share/x.flac", "absolute"},
		{"empty", "", "empty"},
		{"double slash", "Artist//Album/x.flac", emptySegment},
		{"trailing slash", "Artist/Album/", emptySegment},

		// Separator confusion. A backslash is REFUSED rather than
		// interpreted: as a separator it is wrong on POSIX, as a literal it
		// is dangerous on Windows, so the same declared path would mean two
		// different things depending on the host.
		{"backslash traversal", `..\..\Windows\System32\x.flac`, backslash},
		{"backslash in name", `AC\DC/x.flac`, backslash},

		// Bytes that must never reach a filesystem call.
		{"NUL", "Artist/Al\x00bum/x.flac", "contains NUL"},
		{"newline", "Artist/Al\nbum/x.flac", control},
		{"control char", "Artist/Al\x07bum/x.flac", control},

		// Windows-hostile names, refused on every host: a library restored
		// onto Windows must not carry a file that cannot be opened there.
		{"reserved CON", "Artist/Album/CON.flac", `"CON" is a reserved device name`},
		{"reserved NUL basename", "Artist/NUL/x.flac", `"NUL" is a reserved device name`},
		{"reserved COM1", "Artist/Album/COM1.flac", `"COM1" is a reserved device name`},
		{"reserved lowercase", "Artist/Album/con.flac", `"con" is a reserved device name`},
		{"reserved as directory", "CON/Album/x.flac", `"CON" is a reserved device name`},
		{"not reserved — CONCERT", "Artist/CONCERT/x.flac", accepted},
		{"not reserved — COM10", "Artist/Album/COM10.flac", accepted},
		{"trailing dot", "Artist/Album./x.flac", trailingDot},
		{"trailing space", "Artist/Album /x.flac", trailingDot},
		{"leading space", " Various/Album/01.flac", padded},
		{"trailing space on the path", "Artist/01.flac ", padded},
		{"colon", "Artist/Al:bum/x.flac", `':' is not allowed in a filename`},
		{"question mark", "Artist/Album/x?.flac", `'?' is not allowed in a filename`},
		{"pipe", "Artist/Album/x|y.flac", `'|' is not allowed in a filename`},

		// A folder the scanner skips for its leading dot is how staging and
		// trash hide, so a client must never be able to write into one; and a
		// file is never library content once its name starts with a dot.
		{"dot dir", ".bridge-upload/x.flac", leadingDot},
		{"dot dir nested", "Artist/.hidden/x.flac", leadingDot},
		{"dot file", "Artist/Album/.hidden.flac", leadingDot},

		// Extension gate.
		{"executable", "Artist/Album/evil.sh", `".sh" is not an accepted file type`},
		{"archive", "Artist/Album/album.zip", `".zip" is not an accepted file type`},
		{"no extension", "Artist/Album/README", `"" is not an accepted file type`},
		{"png cover is refused, not silently ignored", "Artist/Album/cover.png", `".png" is not an accepted file type`},
	}

	for _, in := range inDotNamedFolders {
		cases = append(cases, relPathCase{"an album's folder: " + in, in, accepted})
	}
	// The other dot-named folders, first in the path and nested. A scan walks
	// the last two, and another rule refuses them.
	for _, folder := range []struct{ name, reason string }{
		{".bridge-upload", leadingDot}, {".Bridge-Upload", leadingDot}, {".BRIDGE-UPLOAD", leadingDot},
		{".bridge-trash", leadingDot}, {".Bridge-Trash", leadingDot}, {".BRIDGE-TRASH", leadingDot},
		{".", `"." segment`}, {"..", `".." segment`},
		{"...", leadingDot}, {"....", leadingDot},
		{"..data", leadingDot}, {"..38", leadingDot},
		{".hidden", leadingDot},
		{".\u0663", leadingDot}, // a digit, but not an ASCII one
		{".5.", trailingDot}, {"...Album ", trailingDot},
	} {
		for _, in := range []string{folder.name + "/01.flac", "Artist/" + folder.name + "/01.flac"} {
			cases = append(cases, relPathCase{"a folder refused: " + in, in, folder.reason})
		}
	}
	// A file is refused for its leading dot whatever follows it, the two
	// shapes of album folder included.
	for _, file := range []string{".38.flac", "...x.flac", "._01.flac"} {
		for _, in := range []string{file, "Artist/Album/" + file} {
			cases = append(cases, relPathCase{"a file refused: " + in, in, leadingDot})
		}
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := ValidateRelPath(c.in)
			if c.reason == accepted {
				if err != nil {
					t.Fatalf("ValidateRelPath(%q) = error %v, want accepted", c.in, err)
				}
				if got != c.in {
					t.Errorf("ValidateRelPath(%+q) = %+q, want the path as it was sent", c.in, got)
				}
				return
			}
			if err == nil {
				t.Fatalf("ValidateRelPath(%q) = %q, want rejected", c.in, got)
			}
			if !errors.Is(err, ErrInvalidPath) {
				t.Errorf("rejection does not wrap ErrInvalidPath: %v", err)
			}
			if want := ErrInvalidPath.Error() + ": " + c.reason; err.Error() != want {
				t.Errorf("ValidateRelPath(%q) is rejected with %q, want %q", c.in, err, want)
			}
		})
	}
}

func TestValidateRelPathLengthCaps(t *testing.T) {
	long := strings.Repeat("a", maxSegmentBytes+1) + ".flac"
	if _, err := ValidateRelPath("Artist/" + long); err == nil {
		t.Error("an over-long segment was accepted")
	}
	deep := strings.Repeat("d/", maxDepth+1) + "x.flac"
	if _, err := ValidateRelPath(deep); err == nil {
		t.Error("an over-deep path was accepted")
	}
	ok := strings.Repeat("a", maxSegmentBytes-len(".flac")) + ".flac"
	if _, err := ValidateRelPath(ok); err != nil {
		t.Errorf("a segment exactly at the cap was rejected: %v", err)
	}
}

// TestAcceptedExtUsesTheScannersOwnAudioSet is the anti-drift pin. The audio
// set is manifest.Ext itself rather than a copy, so this asserts the wiring
// rather than a duplicated list: every extension the scanner will index must be
// uploadable, or a user can upload a file the library then ignores.
func TestAcceptedExtUsesTheScannersOwnAudioSet(t *testing.T) {
	for ext := range manifest.Ext {
		accepted, isAudio := AcceptedExt("x" + ext)
		if !accepted {
			t.Errorf("%s is indexed by the scanner but refused by upload", ext)
		}
		if !isAudio {
			t.Errorf("%s is in manifest.Ext but not reported as audio", ext)
		}
	}
	if _, isAudio := AcceptedExt("cover.jpg"); isAudio {
		t.Error("a companion file reported itself as audio")
	}
}

// TestAWavPackCorrectionFileIsUploadedBesideItsTrack: a hybrid WavPack file is
// lossless only with its correction file (backlog B489), which the scanner
// reads as the row's dependency and never as a track, so an upload takes a
// .wvc as a companion, never as audio, and takes the .wv and the .ape as
// audio (manifest.Ext), whatever their case.
func TestAWavPackCorrectionFileIsUploadedBesideItsTrack(t *testing.T) {
	for _, tc := range []struct {
		name            string
		accepted, audio bool
	}{
		{"01 a.wvc", true, false}, {"01 a.WVC", true, false},
		{"01 a.wv", true, true}, {"01 a.WV", true, true}, {"01 a.ape", true, true},
	} {
		if accepted, audio := AcceptedExt(tc.name); accepted != tc.accepted || audio != tc.audio {
			t.Errorf("AcceptedExt(%q) = (%v, %v), want (%v, %v)", tc.name, accepted, audio, tc.accepted, tc.audio)
		}
	}
}

func TestIsUnderStaging(t *testing.T) {
	for _, p := range []string{
		StagingDirName + "/sid/f.part",
		"Artist/" + StagingDirName + "/x",
		".bridge-trash/2026/x.flac",
		".bridge-upload/x.flac",
		"A/.BRIDGE-TRASH/x.flac",
		"A/.hidden/x.flac",
		"A/.38.flac", // a file, which its leading dot hides whatever follows
	} {
		if !IsUnderStaging(p) {
			t.Errorf("IsUnderStaging(%q) = false, want true", p)
		}
	}
	for _, p := range append([]string{"Artist/Album/01.flac"}, inDotNamedFolders...) {
		if IsUnderStaging(p) {
			t.Errorf("IsUnderStaging(%q) = true, want false", p)
		}
	}
}

// TestPartSuffixIsNotIndexable is the second layer under the dot-directory:
// even a staged file that somehow got walked cannot be enqueued, because
// ".part" is not an extension the scanner extracts.
func TestPartSuffixIsNotIndexable(t *testing.T) {
	if manifest.Ext[PartSuffix] {
		t.Fatalf("%q is in manifest.Ext — a partially uploaded file could be indexed as a track", PartSuffix)
	}
	if accepted, _ := AcceptedExt("abc" + PartSuffix); accepted {
		t.Errorf("%q is an uploadable extension; a client could name a file to survive commit as a part", PartSuffix)
	}
}
