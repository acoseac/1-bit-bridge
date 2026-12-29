package transcode

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/acoseac/1-bit-bridge/internal/flactest"
)

// The folders above a copy (2026-12-28, backlog B1829). A copy's folders are
// its source's, and a library on ext4 holds names a FAT32 or exFAT drive
// refuses (`A:B`) or stores under another name (`R.E.M.` as `R.E.M`): every
// render into such an album failed, and the songs were left out after the
// third.

// copyFolder is a folder of a library and the one its copies go to.
type copyFolder struct{ source, want string }

// copyFolders are folder names of a library and where their copies go, as
// literals: a name every drive takes is its own, and any other is made safe and
// ends in `~` and the first eight hex digits of the SHA-256 of the name as the
// library has it. Where a backslash separates folders, no folder holds one.
func copyFolders() []copyFolder {
	folders := []copyFolder{
		{"A:B", "A_B~5a33e15d"},
		{"A*B", "A_B~3ef245a8"},
		{"A?B", "A_B~ff6dac4e"},
		{`A"B`, "A_B~4c47d101"},
		{"A<B", "A_B~019d2bea"},
		{"A>B", "A_B~647fcefd"},
		{"A|B", "A_B~cfb6e883"},
		{"a:b", "a_b~6783a31e"},
		{"Live\tSession", "Live_Session~ab03b58e"},

		{"R.E.M.", "R.E.M~f9f67a3f"},
		{"Live.", "Live~ea72b3dd"},
		{"Live ", "Live~75a6e59f"},
		{"Live. . ", "Live~62c7071c"},
		{"What?. ", "What_~155c5393"},
		{"...", "~ab5df625"},
		{"   ", "~0aad7da7"},

		// A name that ends as a changed one does could be a changed one's,
		// in either case of its digits: some of these drives fold case.
		{"A_B~5a33e15d", "A_B~5a33e15d~33792dc2"},
		{"A_B~5A33E15D", "A_B~5A33E15D~80e81433"},
		{"~5a33e15d", "~5a33e15d~011c19bf"},

		// 255 bytes at most, cut between two runes, the cut's own end trimmed.
		{strings.Repeat("é", 128), strings.Repeat("é", 123) + "~e42dd264"},
		{strings.Repeat("é", 200) + "1", strings.Repeat("é", 123) + "~0bd5e7df"},
		{strings.Repeat("é", 200) + "2", strings.Repeat("é", 123) + "~43e196e3"},
		{"a" + strings.Repeat("é", 200), "a" + strings.Repeat("é", 122) + "~ae4fd966"},
		{strings.Repeat("a", 244) + ". and the rest", strings.Repeat("a", 244) + "~41ddd9b0"},
	}
	for _, clean := range []string{
		"A_B", "Live", "Café Tacvba", " Intro", ".38 Special", "...And Justice for All",
		"A_B~5a33e15", "A_B~5a33e15g", strings.Repeat("é", 127) + "a",
	} {
		folders = append(folders, copyFolder{clean, clean})
	}
	if runtime.GOOS != "windows" {
		folders = append(folders, copyFolder{`A\B`, "A_B~edc09165"})
	}
	return folders
}

// foldersNoDriveKeeps are folders of a library that a test can make on this
// host and whose copies go to a folder of another name. The first ends as a
// name the layout made ends, which every host lets a test make; Windows makes
// no `A:B` (it is a stream of the file A there).
func foldersNoDriveKeeps() []string {
	if runtime.GOOS == "windows" {
		return []string{"Live~5a33e15d"}
	}
	return []string{"Live~5a33e15d", "A:B"}
}

// noDriveKeeps reports whether a FAT32 or exFAT drive refuses a folder or file
// of this name, or stores it under another.
func noDriveKeeps(name string) bool {
	return name == "" || len(name) > 255 || !utf8.ValidString(name) ||
		strings.ContainsAny(name, `:*?"<>|\`) || strings.ContainsFunc(name, func(r rune) bool { return r < ' ' }) ||
		strings.TrimRight(name, ". ") != name
}

// TestEveryFolderOfACopysPathIsOneEveryDriveTakes: the folder at the library's
// top (a root's own name, with more than one root), the ones below it and the
// album's, each checked by itself.
func TestEveryFolderOfACopysPathIsOneEveryDriveTakes(t *testing.T) {
	out := filepath.Join("out", "variants")
	for _, f := range copyFolders() {
		spec := JobSpec{
			SourceLibraryRel: strings.Join([]string{f.source, "Artist", f.source, "Disc 1", f.source, "01.flac"}, "/"),
			OutputDir:        out, TargetSampleRate: 176400, TargetBits: 24, Quality: QualityVeryHigh,
		}
		rel, err := filepath.Rel(out, spec.SidecarPath())
		if err != nil {
			t.Fatal(err)
		}
		got := strings.Split(filepath.ToSlash(rel), "/")
		want := []string{f.want, "Artist", f.want, "Disc 1", f.want, "01.flac." + spec.VariantID() + ".flac"}
		if !slices.Equal(got, want) {
			t.Errorf("a copy below folders named %q goes to %d names, the first %q, want %d, the first %q",
				f.source, len(got), got[0], len(want), want[0])
		}
		if i := slices.IndexFunc(got, noDriveKeeps); i >= 0 {
			t.Errorf("name %d of a copy's path below folders named %q is %q (%d bytes)", i+1, f.source, got[i], len(got[i]))
		}
	}
}

// TestFoldersThatDifferGiveCopiesPlacesThatDiffer, on a drive that folds case
// too: the names a changed one could meet, `A:B` and the name it turns into
// among them.
func TestFoldersThatDifferGiveCopiesPlacesThatDiffer(t *testing.T) {
	const long = "the same beginning, "
	seen := map[string]string{}
	for _, folder := range []string{
		"A:B", "A?B", "A_B", "a:b", "A_B~5a33e15d", "A_B~5A33E15D",
		"Live", "Live.", "Live ",
		strings.Repeat(long, 20) + "one", strings.Repeat(long, 20) + "two",
	} {
		place := strings.ToLower(VariantSidecarPath("out", "Artist/"+folder+"/01.flac", "upscaled-v2-176400-24"))
		if other, taken := seen[place]; taken {
			t.Errorf("the copies of %q and of %q go to one place, %s", other, folder, place)
		}
		seen[place] = folder
	}
}

// TestACopysPathIsAsItWasWhereEveryDriveTakesItsFolders pins as literals what
// the layout gave before it changed a folder's name: a path of clean folders, a
// song at the library's root, and every file name, the ones made safe and the
// cut ones included.
func TestACopysPathIsAsItWasWhereEveryDriveTakesItsFolders(t *testing.T) {
	const id = "upscaled-v2-176400-24"
	for source, want := range map[string]string{
		"01.flac":                            "01.flac." + id + ".flac",
		"Artist/01.flac":                     "Artist/01.flac." + id + ".flac",
		"Music/Artist/Album/CD 1/01.flac":    "Music/Artist/Album/CD 1/01.flac." + id + ".flac",
		"Artist/Album/01. Intro. .flac":      "Artist/Album/01. Intro. .flac." + id + ".flac",
		`Artist/Album/Track: A? "Live".flac`: "Artist/Album/Track_ A_ _Live_.flac~7a013ba6." + id + ".flac",
		"Track: A.flac":                      "Track_ A.flac~b17dd6c0." + id + ".flac",
		"Artist/" + strings.Repeat("x", 300) + ".flac": "Artist/" + strings.Repeat("x", 102) + ".." +
			strings.Repeat("x", 97) + ".flac~64e0e89a." + id + ".flac",
	} {
		// The output directory is the owner's and never changed.
		out := filepath.Join("my: copies.", "variants ")
		if got := VariantSidecarPath(out, source, id); got != filepath.Join(out, filepath.FromSlash(want)) {
			t.Errorf("a copy of %q goes to %q, want %q below %q", source, got, want, out)
		}
	}
}

// TestASongInAFolderTheDriveRefusesIsRendered drives the real pool and the real
// runner. An ordinary drive refuses no folder, so a file stands where the
// album's folder would be under its own name. The copy is published at the
// first go and strikes nothing: three such failures left the song out of every
// later run for 30 days. The row names the song as the library does, and the
// original is not touched.
func TestASongInAFolderTheDriveRefusesIsRendered(t *testing.T) {
	for _, folder := range foldersNoDriveKeeps() {
		t.Run(folder, func(t *testing.T) {
			rendition := flactest.Stream(176400, 2, 24, flactest.Block, 0)
			standInsWriting(t, rendition, "0.023220\n")
			rel := "Artist/" + folder + "/01.flac"
			a := newAnnouncingPool(t, rel)
			spec := sourceFile(t, rel)
			artist := filepath.Join(spec.OutputDir, "Artist")
			if err := os.Mkdir(artist, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(artist, folder), []byte("in the way"), 0o644); err != nil {
				t.Fatal(err)
			}

			var announced []string
			for len(announced) < 3 && !slices.Contains(announced, "done") {
				announced = append(announced, a.run(t, spec, 1)...)
			}
			if !slices.Equal(announced, []string{"done"}) {
				t.Errorf("the jobs announced %q, want the copy published at the first go", announced)
			}
			if suppressed, records := a.strikes(t, rel); suppressed != 0 || records != 0 {
				t.Errorf("%d song(s) left out of later runs, %d strike record(s); want none", suppressed, records)
			}
			row, err := a.store.GetVariant(context.Background(), rel, spec.VariantID())
			if err != nil || row == nil {
				t.Fatalf("no row records the copy: %v, %v", row, err)
			}
			if row.SourcePath != rel || row.SidecarPath != spec.SidecarPath() {
				t.Errorf("the row records %q at %q, want %q at %q", row.SourcePath, row.SidecarPath, rel, spec.SidecarPath())
			}
			if got, err := os.ReadFile(row.SidecarPath); err != nil || !bytes.Equal(got, rendition) {
				t.Errorf("the row's path holds %d bytes (%v), want the copy's %d", len(got), err, len(rendition))
			}
			source, err := os.ReadFile(spec.SourceAbsPath)
			if err != nil || !bytes.Equal(source, make([]byte, missingToolSourceSize)) {
				t.Errorf("the original holds %d bytes (%v), want it as it was", len(source), err)
			}
			if info, err := os.Stat(spec.SourceAbsPath); err != nil || info.ModTime().UnixNano() != missingToolSourceMTime {
				t.Errorf("the original's time is not what it was: %v", err)
			}
		})
	}
}
