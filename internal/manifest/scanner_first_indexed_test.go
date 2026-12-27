package manifest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

func TestACaseOnlyRenameKeepsTheFirstIndexedDate(t *testing.T) {
	root, store, sc := scanSeededAlbum(t, reproT1)
	renameAlbumCase(t, root)
	clockAt(store, reproT2)
	scanOnce(t, sc, "renamed")
	if got := firstIndexedTime(t, store, "Artist/album/song.flac"); !got.Equal(reproT1) {
		t.Fatalf("renamed path dated %s, want %s", got, reproT1)
	}
	if old, _ := store.GetTrack(context.Background(), "Artist/Album/song.flac"); old != nil {
		t.Fatal("the old-case row survived the rename")
	}
}

func TestASubtreeScanCopiesACaseOnlyRename(t *testing.T) {
	root, store, sc := scanSeededAlbum(t, reproT1)
	renameAlbumCase(t, root)
	clockAt(store, reproT2)
	if _, err := sc.ScanSubtree(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	if got := firstIndexedTime(t, store, "Artist/album/song.flac"); !got.Equal(reproT1) {
		t.Fatalf("subtree renamed path dated %s, want %s", got, reproT1)
	}
}

func TestAnOutsideFolderMoveInsertsANewFirstIndexedDate(t *testing.T) {
	root, store, sc := scanSeededAlbum(t, reproT1)
	dest := filepath.Join(root, "Artist", "Other")
	if err := os.MkdirAll(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	err := os.Rename(filepath.Join(root, "Artist", "Album", "song.flac"), filepath.Join(dest, "song.flac"))
	if err != nil {
		t.Fatal(err)
	}
	clockAt(store, reproT2)
	scanOnce(t, sc, "moved")
	got := firstIndexedTime(t, store, "Artist/Other/song.flac")
	if !got.Equal(reproT2) {
		t.Fatalf("moved path dated %s, want the scan clock %s", got, reproT2)
	}
	if got.Equal(reproT1) {
		t.Fatal("an outside folder move copied the old date")
	}
}

func TestARootFlipCarriesTheFirstIndexedDateAndAFullScanClearsIt(t *testing.T) {
	root, store, sc := scanSeededAlbum(t, reproT1)
	other := t.TempDir()
	ctx := context.Background()
	if _, err := store.recordFirstIndexedCarry(ctx, false, filepath.Base(root)); err != nil {
		t.Fatal(err)
	}
	seedTrackDirs(t, filepath.Join(root, "Artist", "Late"))
	if err := store.WipeFilesystemTracks(ctx); err != nil {
		t.Fatal(err)
	}
	sc.SetRoots([]string{root, other})
	clockAt(store, reproT2)
	if _, err := sc.ScanSubtree(ctx, root); err != nil {
		t.Fatal(err)
	}
	base := filepath.Base(root)
	kept := base + "/Artist/Album/song.flac"
	late := base + "/Artist/Late/song.flac"
	if got := firstIndexedTime(t, store, kept); !got.Equal(reproT1) {
		t.Fatalf("kept date %s, want %s", got, reproT1)
	}
	if got := firstIndexedTime(t, store, late); !got.Equal(reproT2) {
		t.Fatalf("a file added after the snapshot dated %s, want %s", got, reproT2)
	}
	if carryCount(t, store) == 0 {
		t.Fatal("a subtree scan cleared the carry table")
	}
	scanOnce(t, sc, "full")
	if n := carryCount(t, store); n != 0 {
		t.Fatalf("full scan left %d carry rows", n)
	}
	if got := firstIndexedTime(t, store, kept); !got.Equal(reproT1) {
		t.Fatalf("full scan moved the kept date to %s", got)
	}
}

// The scan after a change of folders sees nothing of a library folder that
// is away, so its dates wait for the scan that sees it again. The rows are
// gone by then, so an empty folder is still no suspected mount failure: it
// may be a new one that is really empty.
func TestAnOfflineFolderKeepsItsDatesThroughAFolderChange(t *testing.T) {
	for _, away := range []struct {
		name string
		take func(t *testing.T, dir string) (back func())
	}{
		{"an empty mount point", emptyFolder},
		{"no mount point", removeFolder},
	} {
		t.Run(away.name, func(t *testing.T) {
			inBothDirections(t, func(t *testing.T, toTwo bool) {
				c := stageFolderChange(t, toTwo)
				back := away.take(t, c.root)
				c.change(t)
				rec := loggingtest.Record(t)
				c.scanAt(t, reproT2, "with the folder away")
				if lines := rec.Failures(msgCleanEmpty); len(lines) != 0 {
					t.Errorf("with the folder away: the scan reported %q", lines)
				}
				requireSaved(t, c.store, "with the folder away", c.key(seededSong))
				back()
				c.requireBack(t, seededSong)
			})
		})
	}
}

// The library can change again while a date a full scan kept still waits.
func TestADateAFullScanKeptGoesThroughALaterFolderChange(t *testing.T) {
	inBothDirections(t, func(t *testing.T, toTwo bool) {
		c := stageFolderChange(t, toTwo)
		back := emptyFolder(t, c.root)
		c.change(t)
		c.scanAt(t, reproT2, "with the folder away")
		c.toTwo = !c.toTwo
		c.change(t)
		c.scanAt(t, reproT2, "with the folder still away")
		requireSaved(t, c.store, "with the folder still away", c.key(seededSong))
		back()
		c.requireBack(t, seededSong)
	})
}

// A folder whose row the database refuses is an errored subtree the walk
// goes into all the same. Its file is moved aside, so the refusal is all the
// scan has to say that the file may be there.
func TestAFolderWhoseRowIsRefusedKeepsItsDatesThroughAFolderChange(t *testing.T) {
	const folder = "Artist/Refused"
	inBothDirections(t, func(t *testing.T, toTwo bool) {
		c := stageFolderChange(t, toTwo, folder)
		back := emptyFolder(t, c.abs(folder))
		c.change(t)
		lift := refuseWrites(t, c.store, `BEFORE INSERT ON folders WHEN NEW.path = '`+c.path(folder)+`'`)
		rec := loggingtest.Record(t)
		c.scanAt(t, reproT2, "with the folder's row refused")
		mustReportOnce(t, rec, msgUpsertFolder)
		c.requireOriginalDates(t, "with the folder's row refused", seededSong)
		requireSaved(t, c.store, "with the folder's row refused", c.key(folder+"/song.flac"))
		lift()
		back()
		c.requireBack(t, seededSong, folder+"/song.flac")
	})
}

// A file the walk saw and the scan wrote no row for keeps its saved date.
func TestAFileTheScanCouldNotReadKeepsItsDateThroughAFolderChange(t *testing.T) {
	const unread = "Artist/Unread/song.flac"
	for _, fail := range []struct {
		name   string
		inject func(t *testing.T, sc *Scanner, file string)
	}{
		{"its read fails", func(t *testing.T, sc *Scanner, file string) {
			injectAudioFault(t, sc, file, "", audioFault{open: syscall.EIO})
		}},
		{"its parse panics", func(_ *testing.T, sc *Scanner, file string) {
			sc.openAudio = func(abs string) (extractSource, error) {
				if filepath.Clean(abs) == filepath.Clean(file) {
					panic("injected")
				}
				return os.Open(abs)
			}
		}},
	} {
		t.Run(fail.name, func(t *testing.T) {
			inBothDirections(t, func(t *testing.T, toTwo bool) {
				c := stageFolderChange(t, toTwo, "Artist/Unread")
				c.change(t)
				fail.inject(t, c.sc, c.abs(unread))
				c.scanAt(t, reproT2, "with one file unread")
				if _, ok := rowTitle(t, c.store, c.path(unread)); ok {
					t.Fatal("the unread file has a row, so the case tests nothing")
				}
				c.requireOriginalDates(t, "with one file unread", seededSong)
				requireSaved(t, c.store, "with one file unread", c.key(unread))
				c.sc.openAudio = nil
				c.requireBack(t, seededSong, unread)
			})
		})
	}
}

// One transaction writes a batch of rows, so a row the database refuses
// costs every row beside it, and the scan still ends well.
func TestABatchTheDatabaseRefusesKeepsItsDates(t *testing.T) {
	c := stageFolderChange(t, true)
	songs := []string{seededSong}
	for i := range scanBatchSize {
		songs = append(songs, fmt.Sprintf("Artist/Album/%03d.flac", i))
	}
	stubTracks(t, c.root, songs[1:]...)
	c.scanAt(t, reproT1, "with a large album")
	c.change(t)

	refused := songs[1]
	lift := refuseWrites(t, c.store, `BEFORE INSERT ON tracks WHEN NEW.path = '`+c.path(refused)+`'`)
	rec := loggingtest.Record(t)
	c.scanAt(t, reproT2, "with one batch refused")
	var lost []string
	for _, song := range songs {
		if _, ok := rowTitle(t, c.store, c.path(song)); !ok {
			lost = append(lost, c.key(song))
		}
	}
	slices.Sort(lost)
	if !slices.Contains(lost, c.key(refused)) || len(lost) == len(songs) {
		t.Fatalf("%d of %d songs have no row, want the refused one's batch and no other", len(lost), len(songs))
	}
	// The added folder's one song is in one of the two batches as well.
	lines := rec.Failures(msgUpsertBatch)
	whole := fmt.Sprintf(" rows=%d ", len(songs)+1-countTracksHelper(t, c.store))
	if len(lines) != 1 || !strings.Contains(lines[0], whole) {
		t.Fatalf("the scan reported %q, want one refused batch of%s", lines, whole)
	}
	if waiting := savedKeys(t, c.store); !slices.Equal(waiting, lost) {
		t.Errorf("with one batch refused: %d dates wait, want those of the %d songs with no row", len(waiting), len(lost))
	}

	lift()
	c.requireBack(t, seededSong, refused)
	var redated int
	if err := c.store.db.QueryRow(`SELECT COUNT(*) FROM tracks WHERE first_indexed_at != ?`, reproT1.UnixNano()).Scan(&redated); err != nil {
		t.Fatal(err)
	}
	if redated != 1 {
		t.Errorf("%d songs lost their dates, want none but the added folder's one", redated-1)
	}
}

// The image staged below, and the tracks a scan reads from it.
const (
	discImage  = "Artist/Disc.iso"
	discFirst  = discImage + "/st/01.dff"
	discSecond = discImage + "/st/02.dff"
)

// stageDiscChange is stageFolderChange with a two-track SACD image in root.
func stageDiscChange(t *testing.T, toTwo bool) *folderChange {
	t.Helper()
	c := stageFolderChange(t, toTwo)
	writeSACDFixture(t, c.abs("Artist"), "Disc.iso", twoFixtureTracks(), sacdFixtureOptions{})
	c.scanAt(t, reproT1, "with the image")
	return c
}

// replaceDisc writes another file over the image, dated at.
func (c *folderChange) replaceDisc(t *testing.T, body []byte, at time.Time) {
	t.Helper()
	if err := os.WriteFile(c.abs(discImage), body, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(c.abs(discImage), at, at); err != nil {
		t.Fatal(err)
	}
}

// oneTrackDisc is a re-rip of the image that has its first track alone.
func oneTrackDisc(t *testing.T) []byte {
	t.Helper()
	return buildSACDImage(t, []sacdFixtureTrack{{startFrame: 0, duration: 150, title: "Only One"}}, sacdFixtureOptions{})
}

// An image whose read did not complete says nothing about its tracks.
func TestAnSACDImageTheScanDidNotReadKeepsItsDates(t *testing.T) {
	for _, tc := range []struct {
		name, line string
		open       func(t *testing.T, abs string, f *os.File) sacdContainer
	}{
		{"its reads fail", msgSACDExpand, func(_ *testing.T, _ string, f *os.File) sacdContainer {
			return failingISO{File: f, faults: sacdProbeFaults(0, syscall.EIO), failed: new(atomic.Int64)}
		}},
		{"it changes while it is read", msgSACDInMotion, func(t *testing.T, abs string, f *os.File) sacdContainer {
			touch := func() {
				later := time.Now().Add(2 * time.Hour)
				if err := os.Chtimes(abs, later, later); err != nil {
					t.Error(err)
				}
			}
			return movingISO{File: f, cut: 1024, move: touch, once: new(sync.Once)}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inBothDirections(t, func(t *testing.T, toTwo bool) {
				c := stageDiscChange(t, toTwo)
				c.change(t)
				installSACDOpener(c.sc, func(abs string, f *os.File) sacdContainer { return tc.open(t, abs, f) })
				rec := loggingtest.Record(t)
				c.scanAt(t, reproT2, "with the image unread")
				if lines := rec.Lines(tc.line); len(lines) != 1 {
					t.Fatalf("the scan logged %q %d times, want once", tc.line, len(lines))
				}
				requireSaved(t, c.store, "with the image unread", c.key(discFirst), c.key(discSecond))
				c.sc.openSACD = nil
				c.requireBack(t, seededSong, discFirst, discSecond)
			})
		})
	}
}

// A read that gave a track says nothing against its date: the track has no
// row because the database refused its batch.
func TestAnSACDTrackWhoseBatchIsRefusedKeepsItsDate(t *testing.T) {
	inBothDirections(t, func(t *testing.T, toTwo bool) {
		c := stageDiscChange(t, toTwo)
		c.change(t)
		lift := refuseWrites(t, c.store, `BEFORE INSERT ON tracks WHEN NEW.path = '`+c.path(discSecond)+`'`)
		rec := loggingtest.Record(t)
		c.scanAt(t, reproT2, "with the batch refused")
		mustReportOnce(t, rec, msgUpsertBatch)
		requireSaved(t, c.store, "with the batch refused", c.key(seededSong), c.key(discFirst), c.key(discSecond))
		lift()
		c.requireBack(t, seededSong, discFirst, discSecond)
	})
}

// A scan does not read an image that has not changed since its rows were
// written, so it cannot say that a track without a row was retired.
func TestAnUnchangedSACDImageSaysNothingAboutItsDates(t *testing.T) {
	inBothDirections(t, func(t *testing.T, toTwo bool) {
		c := stageDiscChange(t, toTwo)
		original, err := os.ReadFile(c.abs(discImage))
		if err != nil {
			t.Fatal(err)
		}
		c.change(t)
		c.replaceDisc(t, oneTrackDisc(t), reproT2)
		clockAt(c.store, reproT2)
		if _, err := c.sc.ScanSubtree(context.Background(), c.abs("Artist")); err != nil {
			t.Fatal(err)
		}
		c.scanAt(t, reproT2, "with the image unchanged")
		requireSaved(t, c.store, "with the image unchanged", c.key(discSecond))
		c.replaceDisc(t, original, reproT3)
		c.requireBack(t, seededSong, discFirst, discSecond)
	})
}

// A read that completed says which tracks the image has. The others were
// retired on purpose, so their dates go. So do those of a deleted image.
func TestTheDatesOfRetiredSACDTracksGo(t *testing.T) {
	noSACD := []byte(strings.Repeat("Z", 2_000_000))
	for _, tc := range []struct {
		name    string
		replace func(t *testing.T, c *folderChange)
		opens   int64
		left    []string
	}{
		{"a shorter re-rip", func(t *testing.T, c *folderChange) {
			c.replaceDisc(t, oneTrackDisc(t), reproT2)
		}, 1, []string{discFirst}},
		{"a file that is no SACD", func(t *testing.T, c *folderChange) {
			c.replaceDisc(t, noSACD, reproT2)
		}, 1, nil},
		{"a file an earlier scan found to be no SACD", func(t *testing.T, c *folderChange) {
			c.replaceDisc(t, noSACD, reproT2)
			if _, err := c.sc.ScanSubtree(context.Background(), c.abs("Artist")); err != nil {
				t.Fatal(err)
			}
		}, 0, nil},
		{"no file at all", func(t *testing.T, c *folderChange) {
			if err := os.Remove(c.abs(discImage)); err != nil {
				t.Fatal(err)
			}
		}, 0, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inBothDirections(t, func(t *testing.T, toTwo bool) {
				c := stageDiscChange(t, toTwo)
				c.change(t)
				tc.replace(t, c)
				requireSaved(t, c.store, "before the full scan", c.key(seededSong), c.key(discFirst), c.key(discSecond))
				opens := countSACDOpens(c.sc)
				c.scanAt(t, reproT2, tc.name)
				if n := opens.Load(); n != tc.opens {
					t.Errorf("the scan opened the image %d times, want %d", n, tc.opens)
				}
				requireSaved(t, c.store, tc.name)
				c.requireOriginalDates(t, tc.name, append(tc.left, seededSong)...)
			})
		})
	}
}

// An add that ended before its full scan, then a change to the added folder
// alone, leave dates of both folders waiting. No scan sees the folder that
// was removed again, so its dates go. Those of the folder that stayed are
// judged as any others are.
func TestTheDatesOfARemovedFolderGo(t *testing.T) {
	const own = "Own/Album/song.flac"
	for _, tc := range []struct {
		name string
		away func(t *testing.T, sc *Scanner, stayed string) (back func())
		wait []string
	}{
		{"the folder that stayed is empty", func(t *testing.T, _ *Scanner, stayed string) func() {
			return emptyFolder(t, stayed)
		}, []string{seededSong, own}},
		{"the folder that stayed is missing", func(t *testing.T, _ *Scanner, stayed string) func() {
			return removeFolder(t, stayed)
		}, []string{seededSong, own}},
		{"the folder that stayed holds an unread file at the same path", func(t *testing.T, sc *Scanner, stayed string) func() {
			injectAudioFault(t, sc, filepath.Join(stayed, filepath.FromSlash(seededSong)), "", audioFault{open: syscall.EIO})
			return func() { sc.openAudio = nil }
		}, []string{seededSong}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			removed, store, sc := scanSeededAlbum(t, reproT1)
			stayed := t.TempDir()
			seedTrackDirs(t, filepath.Join(stayed, "Artist", "Album"), filepath.Join(stayed, "Own", "Album"))
			keys := func(root string, rels ...string) []string {
				var out []string
				for _, rel := range rels {
					out = append(out, filepath.Base(root)+"/"+rel)
				}
				return out
			}

			recordAndWipe(t, store, false, filepath.Base(removed))
			sc.SetRoots([]string{removed, stayed})
			clockAt(store, reproT2)
			if _, err := sc.ScanSubtree(context.Background(), stayed); err != nil {
				t.Fatal(err)
			}
			recordAndWipe(t, store, true, filepath.Base(stayed))
			sc.SetRoots([]string{stayed})
			requireSaved(t, store, "before the scan", append(keys(removed, seededSong), keys(stayed, seededSong, own)...)...)

			back := tc.away(t, sc, stayed)
			clockAt(store, reproT3)
			scanOnce(t, sc, tc.name)
			requireSaved(t, store, tc.name, keys(stayed, tc.wait...)...)

			back()
			scanOnce(t, sc, "once it can be read again")
			for _, rel := range []string{seededSong, own} {
				if got := firstIndexedTime(t, store, rel); !got.Equal(reproT2) {
					t.Errorf("%s is dated %s, want %s", rel, got, reproT2)
				}
			}
			requireSaved(t, store, "once it can be read again")
		})
	}
}

// A media server's track can stand at the path a file is to have. It is not
// the file's row, so the file's date still waits for one.
func TestAMediaServersRowDoesNotSpendAFilesDate(t *testing.T) {
	inBothDirections(t, func(t *testing.T, toTwo bool) {
		c := stageFolderChange(t, toTwo)
		back := emptyFolder(t, c.root)
		c.change(t)
		seedRoutedTrack(t, c.store, c.path(seededSong))
		c.scanAt(t, reproT2, "with a media server's row at the path")
		requireSaved(t, c.store, "with a media server's row at the path", c.key(seededSong))
		if err := c.store.DeleteTrack(context.Background(), c.path(seededSong)); err != nil {
			t.Fatal(err)
		}
		back()
		c.requireBack(t, seededSong)
	})
}

// A subtree scan looks each new file's date up in the table, in the form the
// library has, and leaves the table to the next full scan.
func TestASubtreeScanUsesADateAFullScanKept(t *testing.T) {
	c := stageFolderChange(t, false)
	back := emptyFolder(t, c.root)
	c.change(t)
	c.scanAt(t, reproT2, "with the folder away")
	back()
	clockAt(c.store, reproT3)
	if _, err := c.sc.ScanSubtree(context.Background(), c.root); err != nil {
		t.Fatal(err)
	}
	c.requireOriginalDates(t, "after the subtree scan", seededSong)
	requireSaved(t, c.store, "after the subtree scan", c.key(seededSong))
	c.requireBack(t, seededSong)
}

// The scan is done with its dates in one transaction. One it cannot delete
// leaves them all, and the next full scan asks again.
func TestARefusedDeletionOfASavedDateLeavesThemAll(t *testing.T) {
	const gone = "Artist/Gone/song.flac"
	inBothDirections(t, func(t *testing.T, toTwo bool) {
		c := stageFolderChange(t, toTwo, "Artist/Gone")
		c.change(t)
		if err := os.Remove(c.abs(gone)); err != nil {
			t.Fatal(err)
		}
		lift := refuseWrites(t, c.store, `BEFORE DELETE ON first_indexed_carry WHEN OLD.path_key = '`+c.key(gone)+`'`)
		rec := loggingtest.Record(t)
		c.scanAt(t, reproT2, "with one deletion refused")
		mustReportOnce(t, rec, "first-indexed carry")
		c.requireOriginalDates(t, "with one deletion refused", seededSong)
		requireSaved(t, c.store, "with one deletion refused", c.key(seededSong), c.key(gone))
		lift()
		c.scanAt(t, reproT3, "with nothing refused")
		requireSaved(t, c.store, "with nothing refused")
	})
}

func TestAFolderEmptyOnPurposeLeavesNoSavedDate(t *testing.T) {
	inBothDirections(t, func(t *testing.T, toTwo bool) {
		c := stageFolderChange(t, toTwo)
		c.change(t)
		emptyFolder(t, c.root)
		writeLibraryFile(t, c.root, allowEmptySentinelFilename, nil)
		c.scanAt(t, reproT2, "with the folder empty on purpose")
		requireSaved(t, c.store, "with the folder empty on purpose")
	})
}

// The folder keeps another track, or it would count as empty.
func TestADeletedFileLeavesNoSavedDate(t *testing.T) {
	const kept = "Artist/Kept/song.flac"
	inBothDirections(t, func(t *testing.T, toTwo bool) {
		c := stageFolderChange(t, toTwo, "Artist/Kept")
		c.change(t)
		if err := os.Remove(c.abs(seededSong)); err != nil {
			t.Fatal(err)
		}
		c.scanAt(t, reproT2, "with one file deleted")
		c.requireOriginalDates(t, "with one file deleted", kept)
		requireSaved(t, c.store, "with one file deleted")
	})
}

// A scan that was cancelled, or that ran before the library took the form
// the dates were saved for, is done with none of them, whatever rows it
// wrote. Nor is one that the library changed under: the dates it loaded are
// saved anew by then.
func TestAScanThatSettlesNothingKeepsEverySavedDate(t *testing.T) {
	for _, tc := range []struct {
		name string
		scan func(t *testing.T, c *folderChange)
	}{
		{"cancelled while it reads the files", func(t *testing.T, c *folderChange) {
			c.change(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			c.sc.openAudio = func(abs string) (extractSource, error) {
				cancel()
				return os.Open(abs)
			}
			if _, err := c.sc.Scan(ctx); !errors.Is(err, context.Canceled) {
				t.Fatalf("the scan returned %v, want it cancelled", err)
			}
			c.sc.openAudio = nil
		}},
		{"cancelled once its rows are written", func(t *testing.T, c *folderChange) {
			c.change(t)
			writeLibraryFile(t, c.root, "Artist/Album/list.m3u", []byte("song.flac\n"))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			countPlaylistReads(c.sc, func(string) error { cancel(); return nil })
			if _, err := c.sc.Scan(ctx); err != nil || ctx.Err() == nil {
				t.Fatalf("the scan returned %v with its context %v, want it cancelled past its writes", err, ctx.Err())
			}
			c.sc.readPlaylist = nil
			c.requireOriginalDates(t, "cancelled", seededSong)
		}},
		{"not in the saved form", func(t *testing.T, c *folderChange) {
			roots := c.sc.Roots()
			c.change(t)
			c.sc.SetRoots(roots)
			c.scanAt(t, reproT2, "in the form before the change")
			if n := countTracksHelper(t, c.store); n != len(roots) {
				t.Fatalf("the scan wrote %d rows, want %d", n, len(roots))
			}
			c.setRoots()
		}},
		{"changed back while it reads the files", func(t *testing.T, c *folderChange) {
			c.change(t)
			var once sync.Once
			var err error
			c.sc.openAudio = func(abs string) (extractSource, error) {
				once.Do(func() {
					_, err = c.store.RecordFirstIndexedCarryAndWipe(context.Background(), c.toTwo, filepath.Base(c.root))
				})
				return os.Open(abs)
			}
			c.scanAt(t, reproT2, "changed back meanwhile")
			if err != nil {
				t.Fatal(err)
			}
			c.sc.openAudio = nil
			c.requireOriginalDates(t, "changed back meanwhile", seededSong)
			c.toTwo = !c.toTwo
			c.setRoots()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inBothDirections(t, func(t *testing.T, toTwo bool) {
				c := stageFolderChange(t, toTwo)
				tc.scan(t, c)
				requireSaved(t, c.store, tc.name, c.key(seededSong))
				c.requireBack(t, seededSong)
			})
		})
	}
}
