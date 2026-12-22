package manifest

// The bridge's own data directory is never library content: a scan's walks
// enter and index nothing in it, by its name, and the clean-empty guard reads
// a root that holds only the data directory as a root that holds nothing, as
// the watcher's look at a root does. What leads into it by another name is
// indexed, and refused where it is asked for. A track takes no lyrics file,
// cover or correction file that leads into it.

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/lyrics"
)

// nameDataDir gives the scanner the bridge's own data directory, by its name.
func nameDataDir(sc *Scanner, dir string) { sc.SetDataDir(fsutil.DataDir{Dir: dir}) }

// identifyDataDir gives the scanner the bridge's own data directory with its
// identity, as serve does, and returns it.
func identifyDataDir(t *testing.T, sc *Scanner, dir string) fsutil.DataDir {
	t.Helper()
	d, err := fsutil.IdentifyDataDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	sc.SetDataDir(d)
	return d
}

// writeTrackFile writes a file, and the folders above it, that the scan takes
// for a track.
func writeTrackFile(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("not a real track"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// requireIndexed fails unless the store holds the tracks want, and no folder
// in the folder named state.
func requireIndexed(t *testing.T, s *Store, want ...string) {
	t.Helper()
	got, err := s.TrackPaths(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("the index holds %q, want %q", got, want)
	}
	folders, err := s.FolderPaths(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range folders {
		if f == "state" || strings.HasPrefix(f, "state/") || strings.Contains(f, "/state/") || strings.HasSuffix(f, "/state") {
			t.Errorf("the index holds the folder %q", f)
		}
	}
}

// stateInARoot is a library root, music, holding a track, a folder with a
// track, the data directory (state, with tracks of its own) and a link to a
// track in it, and a link to a track outside both.
func stateInARoot(t *testing.T) (root, state string) {
	t.Helper()
	dir := t.TempDir()
	root, state = filepath.Join(dir, "music"), filepath.Join(dir, "music", "state")
	for _, p := range []string{
		filepath.Join(root, "a.flac"),
		filepath.Join(root, "album", "b.flac"),
		filepath.Join(state, "x.flac"),
		filepath.Join(state, "sub", "y.flac"),
		filepath.Join(dir, "elsewhere", "e.flac"),
	} {
		writeTrackFile(t, p)
	}
	linkOrSkip(t, filepath.Join(state, "x.flac"), filepath.Join(root, "to-x.flac"))
	linkOrSkip(t, filepath.Join(state, "sub"), filepath.Join(root, "album", "to-sub"))
	linkOrSkip(t, filepath.Join(dir, "elsewhere", "e.flac"), filepath.Join(root, "to-e.flac"))
	return root, state
}

func TestTheScanIndexesNothingOfTheDataDirectoryInARoot(t *testing.T) {
	scan := func(t *testing.T, root, dataDir string) *Store {
		t.Helper()
		s := openTestStore(t)
		sc := NewScanner([]string{root}, s, "")
		nameDataDir(sc, dataDir)
		if _, err := sc.Scan(context.Background()); err != nil {
			t.Fatal(err)
		}
		return s
	}
	t.Run("by its name", func(t *testing.T) {
		root, state := stateInARoot(t)
		requireIndexed(t, scan(t, root, state), "a.flac", "album/b.flac", "to-e.flac", "to-x.flac")
	})
	t.Run("in a linked root", func(t *testing.T) {
		root, _ := stateInARoot(t)
		link := filepath.Join(t.TempDir(), "library")
		linkOrSkip(t, root, link)
		requireIndexed(t, scan(t, link, filepath.Join(link, "state")), "a.flac", "album/b.flac", "to-e.flac", "to-x.flac")
	})
	// By its name alone: the resolver refuses to serve what is found here.
	t.Run("by another name", func(t *testing.T) {
		root, state := stateInARoot(t)
		link := filepath.Join(t.TempDir(), "state-link")
		linkOrSkip(t, state, link)
		got, err := scan(t, root, link).TrackPaths(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(got, "state/x.flac") {
			t.Errorf("a data directory configured by another name than the root reaches it by is not scanned: the index holds %q", got)
		}
	})
}

func TestASubtreeScanIndexesNothingOfTheDataDirectory(t *testing.T) {
	root, state := stateInARoot(t)
	s := openTestStore(t)
	sc := NewScanner([]string{root}, s, "")
	nameDataDir(sc, state)
	for _, dir := range []string{root, state, filepath.Join(state, "sub"), filepath.Join(root, "album")} {
		if _, err := sc.ScanSubtree(context.Background(), dir); err != nil {
			t.Fatalf("a subtree scan of %s: %v", dir, err)
		}
	}
	requireIndexed(t, s, "a.flac", "album/b.flac", "to-e.flac", "to-x.flac")
}

// requireMissing asserts the tracks the index holds, each with its missing
// count.
func requireMissing(t *testing.T, s *Store, after string, want map[string]int) {
	t.Helper()
	paths, err := s.TrackPaths(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, p := range paths {
		got[p] = missingCountHelper(t, s, p)
	}
	if !maps.Equal(got, want) {
		t.Errorf("after %s the index holds, with their missing counts, %v, want %v", after, got, want)
	}
}

// TestTheDataDirectoryIsNoContent: tracks indexed below the data directory
// before go by the ordinary missing count (three scans, as serve sets it) from
// a root that holds other music, and stay in one that holds nothing else, as
// every row of an emptied root does. A subtree scan of the data directory
// itself neither reads nor counts a row.
func TestTheDataDirectoryIsNoContent(t *testing.T) {
	kept := map[string]int{"a.flac": 0, "album/b.flac": 0, "state/x.flac": 0, "state/sub/y.flac": 0}
	for _, tc := range []struct {
		name    string
		emptied bool // the root is emptied of all but the data directory
		pass    func(sc *Scanner, root, state string) (int, error)
		after   [3]map[string]int
	}{
		{"scans of a root with other music", false,
			func(sc *Scanner, _, _ string) (int, error) { return sc.Scan(context.Background()) },
			[3]map[string]int{
				{"a.flac": 0, "album/b.flac": 0, "state/x.flac": 1, "state/sub/y.flac": 1},
				{"a.flac": 0, "album/b.flac": 0, "state/x.flac": 2, "state/sub/y.flac": 2},
				{"a.flac": 0, "album/b.flac": 0},
			}},
		{"scans of an emptied root", true,
			func(sc *Scanner, _, _ string) (int, error) { return sc.Scan(context.Background()) },
			[3]map[string]int{kept, kept, kept}},
		{"subtree scans of an emptied root", true,
			func(sc *Scanner, root, _ string) (int, error) { return sc.ScanSubtree(context.Background(), root) },
			[3]map[string]int{kept, kept, kept}},
		{"subtree scans of the data directory in an emptied root", true,
			func(sc *Scanner, _, state string) (int, error) { return sc.ScanSubtree(context.Background(), state) },
			[3]map[string]int{kept, kept, kept}},
		{"subtree scans of the data directory beside other music", false,
			func(sc *Scanner, _, state string) (int, error) { return sc.ScanSubtree(context.Background(), state) },
			[3]map[string]int{kept, kept, kept}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "music")
			state := filepath.Join(root, "state")
			for rel := range kept {
				writeTrackFile(t, filepath.Join(root, filepath.FromSlash(rel)))
			}
			s := openTestStore(t)
			if _, err := NewScanner([]string{root}, s, "").Scan(context.Background()); err != nil {
				t.Fatal(err)
			}
			requireMissing(t, s, "a scan given no data directory (the premise)", kept)
			if tc.emptied {
				for _, name := range []string{"a.flac", "album"} {
					if err := os.RemoveAll(filepath.Join(root, name)); err != nil {
						t.Fatal(err)
					}
				}
			}
			sc := NewScanner([]string{root}, s, "")
			sc.SetDeleteThreshold(3)
			nameDataDir(sc, state)
			for i, want := range tc.after {
				if _, err := tc.pass(sc, root, state); err != nil {
					t.Fatal(err)
				}
				requireMissing(t, s, fmt.Sprintf("pass %d", i+1), want)
			}
		})
	}
}

func TestTheGuardSparesARootThatHoldsOnlyTheDataDirectory(t *testing.T) {
	dir := t.TempDir()
	root, state := filepath.Join(dir, "music"), filepath.Join(dir, "music", "state")
	writeTrackFile(t, filepath.Join(root, "a.flac"))
	writeTrackFile(t, filepath.Join(state, "x.flac"))
	s := openTestStore(t)
	sc := NewScanner([]string{root}, s, "")
	nameDataDir(sc, state)
	if _, err := sc.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	requireIndexed(t, s, "a.flac")

	// The root now holds the data directory alone, as an emptied mount point
	// holding nothing would hold nothing.
	if err := os.Remove(filepath.Join(root, "a.flac")); err != nil {
		t.Fatal(err)
	}
	if look := sc.lookAtRoot(context.Background(), root); !look.absent {
		t.Errorf("the watcher's look at a root holding the data directory alone reads %+v, want it held", look)
	}
	if _, err := sc.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	requireIndexed(t, s, "a.flac")
	if _, err := sc.ScanSubtree(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	requireIndexed(t, s, "a.flac")
}

func TestTheScanServesARootInsideTheDataDirectory(t *testing.T) {
	state := t.TempDir()
	root := filepath.Join(state, "music")
	writeTrackFile(t, filepath.Join(state, "x.flac"))
	writeTrackFile(t, filepath.Join(root, "a.flac"))
	writeTrackFile(t, filepath.Join(root, "album", "b.flac"))
	linkOrSkip(t, filepath.Join(state, "x.flac"), filepath.Join(root, "up.flac"))
	linkOrSkip(t, filepath.Join(root, "album", "b.flac"), filepath.Join(root, "near.flac"))
	s := openTestStore(t)
	sc := NewScanner([]string{root}, s, "")
	nameDataDir(sc, state)
	if _, err := sc.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	requireIndexed(t, s, "a.flac", "album/b.flac", "near.flac", "up.flac")
}

func TestTheScanIndexesNothingOfARootThatIsTheDataDirectory(t *testing.T) {
	t.Run("its only root", func(t *testing.T) {
		state := filepath.Join(t.TempDir(), "state")
		writeTrackFile(t, filepath.Join(state, "x.flac"))
		s := openTestStore(t)
		sc := NewScanner([]string{state}, s, "")
		nameDataDir(sc, state)
		if _, err := sc.Scan(context.Background()); err != nil {
			t.Fatal(err)
		}
		if _, err := sc.ScanSubtree(context.Background(), state); err != nil {
			t.Fatal(err)
		}
		requireIndexed(t, s)
	})
	t.Run("one of its roots", func(t *testing.T) {
		dir := t.TempDir()
		state, music := filepath.Join(dir, "state"), filepath.Join(dir, "music")
		writeTrackFile(t, filepath.Join(state, "x.flac"))
		writeTrackFile(t, filepath.Join(music, "a.flac"))
		s := openTestStore(t)
		sc := NewScanner([]string{state, music}, s, "")
		nameDataDir(sc, state)
		if _, err := sc.Scan(context.Background()); err != nil {
			t.Fatal(err)
		}
		requireIndexed(t, s, "music/a.flac")
	})
}

// companionLibrary is a library whose folder In holds a track, a hybrid
// WavPack stream, and a lyrics file, a cover and a correction file that are
// links into the data directory (state), and whose folder Out holds the same
// with links to the same files elsewhere. It returns the fixture, the data
// directory, and the cover elsewhere; every cover and correction file the
// scanner reads is noted in opened.
func companionLibrary(t *testing.T) (f *artFixture, state string, cover []byte, opened func() []string) {
	t.Helper()
	f = newArtFixture(t)
	state, elsewhere := filepath.Join(t.TempDir(), "state"), t.TempDir()
	cover, spec := coverBytes("elsewhere"), hybridSpec()
	for dir, art := range map[string][]byte{state: coverBytes("state"), elsewhere: cover} {
		writeFixtureFile(t, filepath.Join(dir, "words.lrc"), []byte(lrcBody))
		writeFixtureFile(t, filepath.Join(dir, "picture.jpg"), art)
		writeFixtureFile(t, filepath.Join(dir, "c.wvc"), wvcFile(spec))
	}
	for folder, target := range map[string]string{"In": state, "Out": elsewhere} {
		f.flac(t, folder+"/01.flac")
		writeHybrid(t, f, folder+"/02 Song.wv", spec)
		linkOrSkip(t, filepath.Join(target, "words.lrc"), f.path(folder+"/01.lrc"))
		linkOrSkip(t, filepath.Join(target, "picture.jpg"), f.path(folder+"/cover.jpg"))
		linkOrSkip(t, filepath.Join(target, "c.wvc"), f.path(folder+"/02 Song.wvc"))
	}
	var mu sync.Mutex
	var paths []string
	note := func(p string) {
		mu.Lock()
		defer mu.Unlock()
		paths = append(paths, p)
	}
	f.sc.readArt = func(full string, info os.FileInfo) ([]byte, error) {
		note(full)
		return readFolderArt(full, info)
	}
	f.sc.openCorrection = func(abs string) (extractSource, error) {
		note(abs)
		file, _, err := fsutil.OpenAsFile(abs)
		if err != nil {
			return nil, err // never a nil *os.File inside the interface
		}
		return file, nil
	}
	return f, state, cover, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), paths...)
	}
}

// requireCompanions asserts that the tracks in folder took their lyrics
// file, their cover (cover) and the hybrid stream's correction file, or none
// of them.
func requireCompanions(t *testing.T, f *artFixture, folder string, cover []byte, taken bool) {
	t.Helper()
	l, err := f.store.GetLyrics(context.Background(), folder+"/01.flac")
	if err != nil {
		t.Fatal(err)
	}
	if got := l != nil && l.Source == string(lyrics.SourceSidecarLRC); got != taken {
		t.Errorf("%s/01.flac took its lyrics file: %v, want %v", folder, got, taken)
	}
	art, wire, codec, bits, kind := "", "", CodecWavPackLossy, 0, ""
	if taken {
		art, wire, codec, bits, kind = expectedLocalMBID(cover), folder+"/02 Song.wvc", CodecWavPack, 16, SampleFormatInteger
	}
	f.requireArt(t, art, folder+"/01.flac")
	requireCorrection(t, f, folder+"/02 Song.wv", codec, bits, kind, wire)
}

func TestATrackTakesNoCompanionFileFromTheDataDirectory(t *testing.T) {
	rels := []string{"In/01.flac", "In/02 Song.wv", "Out/01.flac", "Out/02 Song.wv"}
	t.Run("a first scan", func(t *testing.T) {
		f, state, cover, opened := companionLibrary(t)
		identifyDataDir(t, f.sc, state)
		f.scan(t, "a scan given the data directory")
		requireCompanions(t, f, "In", nil, false)
		requireCompanions(t, f, "Out", cover, true)
		got := opened()
		for _, rel := range []string{"In/cover.jpg", "In/02 Song.wvc"} {
			if slices.Contains(got, f.path(rel)) {
				t.Errorf("the scan opened %s, which leads into the data directory", rel)
			}
		}
		for _, rel := range []string{"Out/cover.jpg", "Out/02 Song.wvc"} {
			if !slices.Contains(got, f.path(rel)) {
				t.Errorf("the scan did not open %s (opened %q)", rel, got)
			}
		}
		f.requireSettled(t, rels...)
	})
	t.Run("rows written before", func(t *testing.T) {
		f, state, cover, _ := companionLibrary(t)
		f.scan(t, "a scan given no data directory")
		requireCompanions(t, f, "In", coverBytes("state"), true)
		identifyDataDir(t, f.sc, state)
		f.scan(t, "a scan given the data directory")
		requireCompanions(t, f, "In", nil, false)
		requireCompanions(t, f, "Out", cover, true)
		f.requireSettled(t, rels...)
	})
	t.Run("a lookup that fails", func(t *testing.T) {
		f, state, cover, opened := companionLibrary(t)
		answers := identifyDataDir(t, f.sc, state)
		fails := answers
		fails.Stat = func(p string) (os.FileInfo, error) {
			return nil, &os.PathError{Op: "stat", Path: p, Err: fs.ErrPermission}
		}
		f.sc.SetDataDir(fails)
		f.scan(t, "a scan whose lookups fail")
		for _, rel := range []string{"In/01.flac", "Out/01.flac"} {
			if l, err := f.store.GetLyrics(context.Background(), rel); err != nil || l != nil {
				t.Errorf("%s took lyrics (%+v, %v), want none", rel, l, err)
			}
			f.requireArt(t, "", rel)
		}
		if got := opened(); len(got) != 0 {
			t.Errorf("the scan opened %q, which it could not follow", got)
		}
		// Taken for no answer, so the next scan looks again.
		f.sc.SetDataDir(answers)
		f.scan(t, "a scan whose lookups answer")
		requireCompanions(t, f, "In", nil, false)
		requireCompanions(t, f, "Out", cover, true)
		f.requireSettled(t, rels...)

		// Nor does it say a file is gone: a row keeps the lyrics, the cover
		// and the correction file it took.
		f.sc.SetDataDir(fails)
		f.scan(t, "a later scan whose lookups fail")
		requireCompanions(t, f, "Out", cover, true)
	})
	t.Run("links to nothing", func(t *testing.T) {
		f, state, _, _ := companionLibrary(t)
		identifyDataDir(t, f.sc, state)
		for _, rel := range []string{"Out/01.lrc", "Out/cover.jpg", "Out/02 Song.wvc"} {
			if err := os.Remove(f.path(rel)); err != nil {
				t.Fatal(err)
			}
			linkOrSkip(t, filepath.Join(state, "missing"), f.path(rel))
		}
		f.scan(t, "a scan of links to nothing")
		requireCompanions(t, f, "Out", nil, false)
		f.requireSettled(t, rels...)
	})
}

// storedLyrics is a track's whole lyrics row, with the row's own sync time
// (track_lyrics.indexed_at), which every writer that replaces it moves.
type storedLyrics struct {
	LyricsRow
	syncedAt int64
}

// lyricsOf is the stored lyrics row of the track at rel, zero for none.
func lyricsOf(t *testing.T, s *Store, rel string) storedLyrics {
	t.Helper()
	row, err := s.GetLyrics(context.Background(), rel)
	if err != nil {
		t.Fatal(err)
	}
	if row == nil {
		return storedLyrics{}
	}
	l := storedLyrics{LyricsRow: *row}
	if err := s.db.QueryRow(`SELECT indexed_at FROM track_lyrics WHERE source_path = ?`, rel).Scan(&l.syncedAt); err != nil {
		t.Fatal(err)
	}
	return l
}

// TestAFailedLookupLeavesTheStoredLyrics: a track's lyrics came from the file
// beside it, a link, and one scan cannot follow the link. Whether that scan
// reads the track again or not, its lyrics row is as it was, the text and the
// row's own sync time included (a scan that does forgets the file's time), and the rest of the track is written. Once the
// lookup answers, the row is compared with the file again: a text that changed
// meanwhile is read, and a file that is gone takes its row with it.
func TestAFailedLookupLeavesTheStoredLyrics(t *testing.T) {
	const rel, newWords = "Album/01.flac", "[00:01.000]Other words"
	for _, tc := range []struct {
		name    string
		changed bool   // the audio file changed since the first scan
		stale   bool   // an older extractor wrote the track's row
		text    string // a plain text file beside the track, which ranks lower
		tag     string // the audio file's own lyrics, which rank lower too
		left    lyrics.Source
	}{
		{name: "the audio file unchanged, its row current"},
		{name: "the audio file changed", changed: true},
		{name: "an older extractor's row beside a plain text file", stale: true,
			text: "Words in a text file", left: lyrics.SourceSidecarText},
		{name: "an older extractor's row of a file with lyrics of its own", stale: true,
			tag: "Words in the audio file", left: lyrics.SourceTextPlain},
	} {
		for _, then := range []string{"changed", "gone"} {
			t.Run(tc.name+"/then "+then, func(t *testing.T) {
				f := newArtFixture(t)
				f.sc.artDir = "" // nothing but the lyrics sends a later scan back to the file
				dir := t.TempDir()
				state, words, link := filepath.Join(dir, "state"), filepath.Join(dir, "words.lrc"), f.path("Album/01.lrc")
				f.dir(t, "Album")
				write := func(title string) {
					tags := [][2]string{{"TITLE", title}}
					if tc.tag != "" {
						tags = append(tags, [2]string{"LYRICS", tc.tag})
					}
					writeMinimalFLACPairs(t, f.path(rel), 44100, 16, tags)
				}
				title := "Title"
				write(title)
				if tc.text != "" {
					writeFixtureFile(t, f.path("Album/01.txt"), []byte(tc.text))
				}
				writeFixtureFile(t, words, []byte(lrcBody))
				writeFixtureFile(t, filepath.Join(state, "library.bin"), []byte("x"))
				linkOrSkip(t, words, link)
				answers := identifyDataDir(t, f.sc, state)
				f.scan(t, "a first scan")
				// A time no writer gives, so a rewrite shows whatever the clock says.
				if _, err := f.store.db.Exec(`UPDATE track_lyrics SET indexed_at = 7`); err != nil {
					t.Fatal(err)
				}
				before := lyricsOf(t, f.store, rel)
				if before.Source != string(lyrics.SourceSidecarLRC) || before.Body != lrcBody || before.syncedAt != 7 {
					t.Fatalf("premise: the first scan stored %+v", before)
				}

				if tc.changed {
					title = "Another title"
					write(title)
				}
				if tc.stale {
					if _, err := f.store.db.Exec(`UPDATE tracks SET extractor_version = ?`, ExtractorVersion-1); err != nil {
						t.Fatal(err)
					}
				}
				if then == "changed" {
					writeFixtureFile(t, words, []byte(newWords))
				}
				track := f.indexedAts(t, rel)
				fails := answers
				fails.Stat = func(p string) (os.FileInfo, error) {
					return nil, &os.PathError{Op: "stat", Path: p, Err: fs.ErrPermission}
				}
				f.sc.SetDataDir(fails)
				reads := 0
				if tc.changed || tc.stale {
					reads = 1
				}
				if n := f.scan(t, "a scan whose lookup fails"); n != reads {
					t.Errorf("the scan whose lookup failed read %d audio files, want %d", n, reads)
				}
				if reads == 1 {
					before.SourceMTimeNS-- // so that a later scan reads the track again
				}
				if after := lyricsOf(t, f.store, rel); after != before {
					t.Errorf("after a scan whose lookup failed the lyrics row is\n%+v, it was\n%+v", after, before)
				}
				if tr, err := f.store.GetTrack(context.Background(), rel); err != nil || tr.Title != title {
					t.Errorf("the track is %+v (%v), want the title %q", tr, err, title)
				}
				if v := extractorVersionOf(t, f.store, rel); v != ExtractorVersion {
					t.Errorf("the track's extractor version is %d, want %d", v, ExtractorVersion)
				}
				if !tc.changed { // a changed file's track moves its own sync time
					f.requireStill(t, track)
				}

				wantSource, wantBody := lyrics.SourceSidecarLRC, newWords
				if then == "gone" {
					if err := os.Remove(link); err != nil {
						t.Fatal(err)
					}
					wantSource, wantBody = tc.left, tc.text+tc.tag
				}
				f.sc.SetDataDir(answers)
				f.scan(t, "a scan whose lookup answers")
				if l := lyricsOf(t, f.store, rel); l.Source != string(wantSource) || l.Body != wantBody {
					t.Errorf("once the lookup answers the lyrics row is %+v, want %q from %q", l, wantBody, wantSource)
				}
				f.requireSettled(t, rel)
			})
		}
	}
}

// TestAnAudioFileReadWhileALookupFailsIsAskedAboutOnceMore: the audio file
// gains lyrics of its own, which outrank the text file beside it, and the scan
// that reads it cannot follow the text file's link, so the stored text stays.
// The text file never changes. Once the lookup answers, one scan reads the
// audio file again and its own lyrics are the track's.
func TestAnAudioFileReadWhileALookupFailsIsAskedAboutOnceMore(t *testing.T) {
	const rel, own = "Album/01.flac", "Words in the audio file"
	for name, tc := range map[string]struct {
		text string
		at   time.Time
	}{
		"a text file":                         {"Words in a text file", t0},
		"a text file with no words":           {" ", t0},
		"a text file whose time is the epoch": {"Words in a text file", time.Unix(0, 0)},
	} {
		t.Run(name, func(t *testing.T) {
			f := newArtFixture(t)
			f.sc.artDir = "" // nothing but the lyrics sends a later scan back to the file
			dir := t.TempDir()
			state, words := filepath.Join(dir, "state"), filepath.Join(dir, "words.txt")
			f.dir(t, "Album")
			writeMinimalFLACPairs(t, f.path(rel), 44100, 16, [][2]string{{"TITLE", "Title"}})
			writeFixtureFile(t, words, []byte(tc.text))
			if err := os.Chtimes(words, tc.at, tc.at); err != nil {
				t.Fatal(err)
			}
			writeFixtureFile(t, filepath.Join(state, "library.bin"), []byte("x"))
			linkOrSkip(t, words, f.path("Album/01.txt"))
			answers := identifyDataDir(t, f.sc, state)
			f.scan(t, "a first scan")
			before := lyricsOf(t, f.store, rel)
			if !strings.HasPrefix(before.Source, "sidecar") {
				t.Fatalf("premise: the first scan stored %+v", before)
			}

			writeMinimalFLACPairs(t, f.path(rel), 44100, 16, [][2]string{{"TITLE", "Another title"}, {"LYRICS", own}})
			fails := answers
			fails.Stat = func(p string) (os.FileInfo, error) {
				return nil, &os.PathError{Op: "stat", Path: p, Err: fs.ErrPermission}
			}
			f.sc.SetDataDir(fails)
			if n := f.scan(t, "a scan whose lookup fails"); n != 1 {
				t.Errorf("the scan whose lookup failed read %d audio files, want 1", n)
			}
			// One nanosecond, for the scan's comparison alone: GET /v1/lyrics
			// allows two seconds before it calls a document stale.
			before.SourceMTimeNS--
			if after := lyricsOf(t, f.store, rel); after != before {
				t.Errorf("after a scan whose lookup failed the lyrics row is\n%+v, it was\n%+v", after, before)
			}

			f.sc.SetDataDir(answers)
			f.scan(t, "a scan whose lookup answers")
			if l := lyricsOf(t, f.store, rel); l.Source != string(lyrics.SourceTextPlain) || l.Body != own {
				t.Errorf("once the lookup answers the lyrics row is %+v, want %q", l, own)
			}
			f.requireSettled(t, rel)
		})
	}
}

// TestEveryTrackWriterKeepsTheLyricsOfAFolderNotListed: a track whose folder
// was not listed whole leaves the stored lyrics that came from a file beside it
// as they are but for that file's time, whichever of the store's writers takes the track, whether the
// track brings a lower-ranked document or none. Lyrics from anywhere else, and
// a track that has none stored, are written as they are for any track.
func TestEveryTrackWriterKeepsTheLyricsOfAFolderNotListed(t *testing.T) {
	ctx := context.Background()
	document := func(source, name, body string) *extractedLyrics {
		return &extractedLyrics{Format: lyrics.FormatText, Body: body, Source: source, SidecarName: name,
			Tag: lyrics.Tag(lyrics.Doc{Format: lyrics.FormatText, Body: body}), SourceMTimeNS: 5, SourceSize: 6}
	}
	beside := document(string(lyrics.SourceSidecarLRC), "01.lrc", "Words beside the file")
	own := document(string(lyrics.SourceTextPlain), "", "Words in the file")
	for writer, write := range map[string]func(*Store, *Track) error{
		"UpsertTrack":                func(s *Store, tr *Track) error { return s.UpsertTrack(ctx, tr) },
		"UpsertTrackBatch":           func(s *Store, tr *Track) error { return s.UpsertTrackBatch(ctx, []*Track{tr}) },
		"StampExtractorVersionBatch": func(s *Store, tr *Track) error { return s.StampExtractorVersionBatch(ctx, []*Track{tr}) },
	} {
		for _, tc := range []struct {
			name           string
			stored, brings *extractedLyrics
			kept           bool
		}{
			{"lyrics from beside the file, none brought", beside, nil, true},
			{"lyrics from beside the file, the file's own brought", beside, own, true},
			{"a file beside it that held no lyrics, the file's own brought", rejectedSidecarRow(&sidecarStat{name: "01.lrc", size: 9}), own, true},
			{"the file's own lyrics, none brought", own, nil, false},
			{"none stored, the file's own brought", nil, own, false},
		} {
			t.Run(writer+"/"+tc.name, func(t *testing.T) {
				s := openTestStore(t)
				const rel = "Album/01.flac"
				tr := Track{Path: rel, Size: 1, ModTime: t0, lyrics: tc.stored}
				if err := s.UpsertTrack(ctx, &tr); err != nil {
					t.Fatal(err)
				}
				before := lyricsOf(t, s, rel)
				if err := write(s, &Track{Path: rel, Size: 1, ModTime: t0, lyrics: tc.brings, folderNotListed: true}); err != nil {
					t.Fatal(err)
				}
				after := lyricsOf(t, s, rel)
				before.SourceMTimeNS-- // a later scan reads the track again
				if tc.kept && after != before {
					t.Errorf("the lyrics row is\n%+v, it was\n%+v", after, before)
				}
				want := ""
				if tc.brings != nil {
					want = tc.brings.Body
				}
				if !tc.kept && after.Body != want {
					t.Errorf("the lyrics row is %+v, want %q", after, want)
				}
			})
		}
	}
}
