package upload

import (
	"path"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"
)

// FuzzValidateRelPath fuzzes the newest untrusted-input surface in the
// tree: client-supplied relative paths, arriving over HTTP, that decide
// where bytes land on the operator's disk.
//
// It carries a PROPERTY assertion rather than a bare no-panic check, in
// the shape of FuzzResolveContainment: a path ValidateRelPath ACCEPTS
// must satisfy every invariant the commit path then relies on. The
// property is asymmetric — a rejection is always fine, so only a genuine
// escape fails it.
func FuzzValidateRelPath(f *testing.F) {
	seeds := []string{
		"", ".", "..", "/", "//", "a", "a.flac",
		"Artist/Album/01 Track.flac",
		"Artist/Album/cover.jpg",
		"../etc/passwd.flac",
		"a/../../b.flac",
		"./a.flac",
		"a/./b.flac",
		"/abs/path.flac",
		`C:\Windows\x.flac`,
		`a\b.flac`,
		"con.flac", "CON.flac", "aux.flac", "nul.flac", "lpt1.flac",
		".hidden/a.flac",
		"a/.hidden.flac",
		".bridge-upload/x.flac",
		".bridge-trash/1/x.flac",
		"trailing./a.flac",
		"trailing /a.flac",
		"a\x00b.flac",
		"a\nb.flac",
		"a<b.flac", "a>b.flac", "a:b.flac", `a"b.flac`, "a|b.flac", "a?b.flac", "a*b.flac",
		"Ünïcödé/Ålbüm/01 Träck.flac",
		"日本語/アルバム/01.flac",
		"a/b/c/d/e/f/g/h/i/j/k/l/m/n/o/p/q/r/s/t/u/v/w/x/y/z.flac",
		strings.Repeat("a", 300) + ".flac",
		strings.Repeat("a/", 200) + "x.flac",
		"a.exe", "a.sh", "a", "a.",
		"\xff\xfe.flac",
		// Files whose names start with a dot, refused whatever follows it.
		".38.flac", "a/.38.flac", "...x.flac", "a/...x.flac", "a/._01.flac",
	}
	// And the dot-named folders an upload may go into.
	for _, s := range append(seeds, inDotNamedFolders...) {
		f.Add(s)
	}

	// The two shapes of dot-named folder that are an album's or an artist's,
	// written out here rather than asked of fsutil.HiddenDir, which is what
	// ValidateRelPath asks: three or more dots and then something else, or one
	// dot and then an ASCII digit.
	albumFolder := regexp.MustCompile(`^(\.{3,}[^.]|\.[0-9])`)

	f.Fuzz(func(t *testing.T, rel string) {
		got, err := ValidateRelPath(rel)
		if err != nil {
			// A rejection is always an acceptable answer. The property is
			// only about what gets THROUGH.
			if got != "" {
				t.Fatalf("ValidateRelPath(%q) returned both a path %q and an error %v", rel, got, err)
			}
			return
		}

		// --- properties every ACCEPTED path must satisfy ---

		if got == "" {
			t.Fatalf("accepted %q but returned an empty path", rel)
		}
		if !utf8.ValidString(got) {
			t.Fatalf("accepted %q -> %q which is not valid UTF-8", rel, got)
		}
		if strings.ContainsRune(got, 0) {
			t.Fatalf("accepted %q -> %q which contains NUL", rel, got)
		}
		// A backslash must never survive: on POSIX it is a legal filename
		// character and on Windows filepath.Join would split on it, so the
		// same declared path would mean different things per host.
		if strings.ContainsRune(got, '\\') {
			t.Fatalf("accepted %q -> %q which contains a backslash", rel, got)
		}
		if strings.HasPrefix(got, "/") {
			t.Fatalf("accepted %q -> %q which is absolute", rel, got)
		}
		if got != strings.TrimSpace(got) {
			t.Fatalf("accepted %q -> %q which leading or trailing whitespace would change", rel, got)
		}
		if got != path.Clean(got) {
			t.Fatalf("accepted %q -> %q which is not in clean form (Clean gives %q)",
				rel, got, path.Clean(got))
		}

		// THE containment property: no segment may traverse upward, no
		// folder may be one the scanner skips for its leading dot (which is
		// how staging and trash hide from it — a client that could write
		// there would be writing into the bridge's own working state), and
		// the file's own name may not start with a dot at all.
		segs := strings.Split(got, "/")
		for _, seg := range segs {
			if seg == "" {
				t.Fatalf("accepted %q -> %q with an empty segment", rel, got)
			}
			if seg == "." || seg == ".." {
				t.Fatalf("accepted %q -> %q with a %q segment", rel, got, seg)
			}
		}
		folders, file := segs[:len(segs)-1], segs[len(segs)-1]
		for _, folder := range folders {
			if strings.HasPrefix(folder, ".") && !albumFolder.MatchString(folder) {
				t.Fatalf("accepted %q -> %q with a dot-named folder %q that is no album's", rel, got, folder)
			}
		}
		if strings.HasPrefix(file, ".") {
			t.Fatalf("accepted %q -> %q with a file whose name starts with a dot, %q", rel, got, file)
		}

		// The belt-and-braces staging check must agree: nothing accepted
		// here may be reported as living under staging or trash.
		if IsUnderStaging(got) {
			t.Fatalf("accepted %q -> %q which IsUnderStaging reports as inside staging/trash", rel, got)
		}

		// Only file types the upload path claims to accept get through.
		if accepted, _ := AcceptedExt(got); !accepted {
			t.Fatalf("accepted %q -> %q whose extension %q is not an accepted type",
				rel, got, path.Ext(got))
		}
	})
}

// FuzzAcceptedExt runs the extension classifier over the same untrusted
// string and asserts one property: whatever it classifies as audio, it also
// accepts. The converse does not hold, since a companion file (cover art, a
// booklet, a lyrics file, a cue sheet) is accepted without being audio.
func FuzzAcceptedExt(f *testing.F) {
	for _, s := range []string{"", ".", "a.flac", "a.FLAC", "a.jpg", "a.exe", ".flac", "a.b.c.dsf"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, name string) {
		accepted, isAudio := AcceptedExt(name)
		// An audio file is necessarily an accepted one; the converse does
		// not hold (companion files are accepted and not audio).
		if isAudio && !accepted {
			t.Fatalf("AcceptedExt(%q) = (accepted=false, isAudio=true); an audio file must be accepted", name)
		}
	})
}
