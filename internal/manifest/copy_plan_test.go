package manifest

import (
	"bytes"
	"context"
	"image"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestPassesOverIsTheScansOwnRule: what a plan of a copy leaves out of a root is
// what the scan leaves out, by name alone.
func TestPassesOverIsTheScansOwnRule(t *testing.T) {
	root := filepath.Join(t.TempDir(), ".music")
	sc := NewScanner([]string{root}, nil, "")
	nameDataDir(sc, filepath.Join(root, "state"))
	for _, c := range []struct {
		rel  string
		dir  bool
		want bool
	}{
		{".", true, false}, // the root is walked whatever it is called
		{"Album", true, false},
		{"...And Justice for All", true, false},
		{".hidden", true, true},
		{".bridge-upload", true, true},
		{"Album/@eaDir", true, true},
		{"#recycle", true, true},
		{"state", true, true},
		{"state/artwork", true, true},
		{"states", true, false},
		{"Album/01.flac", false, false},
		{"Album/01.flac.optimized-v2-44100-16.flac", false, true},
		{"Album/Song.optimized-Mix.flac", false, false},
		{"Album/.hidden", false, false}, // a file's name is the receiver's to refuse
	} {
		if got := sc.PassesOver(root, filepath.Join(root, filepath.FromSlash(c.rel)), c.dir); got != c.want {
			t.Errorf("%s (folder %v): passed over %v, want %v", c.rel, c.dir, got, c.want)
		}
	}
}

// aPicture is a picture of one colour in the format ext names.
func aPicture(t *testing.T, ext string, shade uint8) []byte {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, 8, 8))
	for i := range img.Pix {
		img.Pix[i] = shade
	}
	var b bytes.Buffer
	var err error
	if ext == ".png" {
		err = png.Encode(&b, img)
	} else {
		err = jpeg.Encode(&b, img, nil)
	}
	if err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// TestFolderCoverIsTheScansCover: over a scan of the same folders, the picture
// it names is the one whose bytes the scan gave the song.
func TestFolderCoverIsTheScansCover(t *testing.T) {
	root, art := t.TempDir(), t.TempDir()
	junk := []byte("GIF89a, and no picture that the scan takes")
	files := map[string][]byte{
		"cover.jpg":                    aPicture(t, ".jpg", 1), // the root's, for a disc folder right below it
		"CD9/song.flac":                nil,
		"own/song.flac":                nil,
		"own/cover.jpg":                aPicture(t, ".jpg", 20),
		"own/folder.jpg":               aPicture(t, ".jpg", 40),
		"spelled/song.flac":            nil,
		"spelled/FOLDER.PNG":           aPicture(t, ".png", 60),
		"second/song.flac":             nil,
		"second/cover.jpg":             junk,
		"second/folder.png":            aPicture(t, ".png", 80),
		"huge/song.flac":               nil,
		"huge/cover.jpg":               append(aPicture(t, ".jpg", 90), make([]byte, maxArtworkBytes)...),
		"huge/folder.jpg":              aPicture(t, ".jpg", 100),
		"set/cover.jpg":                aPicture(t, ".jpg", 120),
		"set/CD1/song.flac":            nil,
		"set/CD2 - Live/song.flac":     nil,
		"set/CD2 - Live/cover.jpg":     aPicture(t, ".jpg", 140),
		"set/Bonus/song.flac":          nil,
		"none/song.flac":               nil,
		"none/front.jpg":               aPicture(t, ".jpg", 160),
		"none/cover.png/not a picture": junk,
	}
	want := map[string]string{
		"CD9/song.flac": "cover.jpg", "own/song.flac": "own/cover.jpg", "spelled/song.flac": "spelled/FOLDER.PNG",
		"second/song.flac": "second/folder.png", "huge/song.flac": "huge/folder.jpg", "set/CD1/song.flac": "set/cover.jpg",
		"set/CD2 - Live/song.flac": "set/CD2 - Live/cover.jpg", "set/Bonus/song.flac": "", "none/song.flac": "",
	}
	for rel, body := range files {
		abs := writeLibraryFile(t, root, rel, body)
		if strings.HasSuffix(rel, ".flac") {
			writeMinimalFLAC(t, abs, 44100, 16, map[string]string{"TITLE": rel})
		}
	}
	store := openTestStore(t)
	sc := NewScanner([]string{root}, store, art)
	scanOnce(t, sc, "the scan")
	for song, cover := range want {
		got, err := sc.FolderCover(filepath.Dir(filepath.Join(root, filepath.FromSlash(song))))
		if err != nil {
			t.Fatal(err)
		}
		full, given := "", ""
		if cover != "" {
			full = filepath.Join(root, filepath.FromSlash(cover))
			if given, err = stampLocalArtworkCached(files[cover], t.TempDir()); err != nil {
				t.Fatal(err)
			}
		}
		if scanned := readTrack(t, store, song).ArtworkMBID; got != full || scanned != given {
			t.Errorf("%s: the cover is %q and the scan gave %q, want %q (%q)", song, got, scanned, cover, given)
		}
	}
	if _, err := sc.FolderCover(filepath.Join(root, "gone")); err == nil {
		t.Error("a folder that cannot be listed has a cover, or none, and no error")
	}
}

// TestFolderCoverNamesOneItCannotRead, which the scan would come back to, and
// takes none out of the data directory.
func TestFolderCoverNamesOneItCannotRead(t *testing.T) {
	if os.Geteuid() <= 0 {
		t.Skip("no file is unreadable here by its mode")
	}
	root := t.TempDir()
	sc := NewScanner([]string{root}, nil, "")
	locked := writeLibraryFile(t, root, "Album/cover.jpg", aPicture(t, ".jpg", 20))
	writeLibraryFile(t, root, "Album/folder.jpg", aPicture(t, ".jpg", 40))
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	if got, err := sc.FolderCover(filepath.Dir(locked)); got != locked || err != nil {
		t.Errorf("the cover is %q (%v), want the one that cannot be read", got, err)
	}

	kept := writeLibraryFile(t, root, "state/cover.jpg", aPicture(t, ".jpg", 60))
	identifyDataDir(t, sc, filepath.Dir(kept))
	album := filepath.Join(root, "Other")
	if err := os.Mkdir(album, 0o755); err != nil {
		t.Fatal(err)
	}
	linkOrSkip(t, kept, filepath.Join(album, "cover.jpg"))
	if got, err := sc.FolderCover(album); got != "" || err != nil {
		t.Errorf("the cover is %q (%v), out of the data directory", got, err)
	}
}

// TestLocalTracksAfterReadsInParts: every row of this bridge's own disks once,
// whatever the parts, a hidden duplicate's and a song's correction with it, and
// none of a neighbour whose name goes on where the folder's ends.
func TestLocalTracksAfterReadsInParts(t *testing.T) {
	ctx, s := context.Background(), openTestStore(t)
	want := []string{"Music/A/1.flac", "Music/A/2.wv", "Music/A0/1.flac", "Music/B/\xffraw.flac", "Music/Z.flac"}
	for i, p := range append([]string{"Music!/x.flac", "Music0/x.flac", "Musica/x.flac", "Archive/x.flac"}, want...) {
		tr := &Track{Path: p, Size: int64(100 + i), ModTime: time.Unix(1, 0)}
		if strings.HasSuffix(p, ".wv") {
			tr.Codec, tr.Correction = "WAVPACK", &CorrectionFile{Path: "Music/A/2.wvc", Size: 7, ModTime: time.Unix(1, 0)}
		}
		if err := s.UpsertTrack(ctx, tr); err != nil {
			t.Fatal(err)
		}
	}
	seedRoutedTrack(t, s, "Music/A/routed.flac")
	if _, err := s.ApplyDupeStamps(ctx, []DupeStamp{{Path: "Music/Z.flac", GroupID: "g", Tier: "same-format", Suppressed: true}}); err != nil {
		t.Fatal(err)
	}
	for _, limit := range []int{1, 2, 5, 100} {
		var got []LocalTrack
		for after := ""; ; after = got[len(got)-1].Path {
			part, err := s.LocalTracksAfter(ctx, "Music", after, limit)
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, part...)
			if len(part) < limit {
				break
			}
		}
		paths := make([]string, len(got))
		for i, tr := range got {
			paths[i] = tr.Path
		}
		if !slices.Equal(paths, want) || got[4].Size != 108 || got[0].Correction != "" || got[0].CorrectionSize != 0 ||
			got[1].Correction != "Music/A/2.wvc" || got[1].CorrectionSize != 7 {
			t.Errorf("in parts of %d: %+v, want %q", limit, got, want)
		}
	}
	all, err := s.LocalTracksAfter(ctx, "", "", 100)
	if err != nil || len(all) != 9 {
		t.Errorf("the whole library is %+v (%v), want nine rows", all, err)
	}
	for _, end := range []any{"Music0", []byte{0}} {
		if plan := explainPlan(t, s, localTracksAfterSQL, "Music/", end, 1000); !strings.Contains(plan, "SEARCH t ") || strings.Contains(plan, "SCAN") || strings.Contains(plan, "TEMP B-TREE") {
			t.Errorf("a part is read as %q, want one range of the paths", plan)
		}
	}
}
