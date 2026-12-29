package integrity

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"golang.org/x/text/unicode/norm"
)

// Copies that stand under the layout as it was before every folder had a name
// a FAT32 or exFAT drive takes (2026-12-28, backlog B1829), and copies such a
// drive stored in a folder without the dot at its name's end. The first are
// found and kept while their row does not name the present layout; the second
// are kept, since the bridge reads them by the name it wrote.

// renamedFolder is a folder of a library whose copies went to a folder of its
// own name and go to one of another name now.
type renamedFolder struct{ was, is string }

// tildeFolder is one that every host lets a test make: it ends as a name the
// layout made ends.
var tildeFolder = renamedFolder{"Live~5a33e15d", "Live~5a33e15d~bb51fbb8"}

// renamedFolders are the ones a test can make on this host. Windows makes no
// `A:B`: that is a stream of the file A there.
func renamedFolders() []renamedFolder {
	if runtime.GOOS == "windows" {
		return []renamedFolder{tildeFolder}
	}
	return []renamedFolder{tildeFolder, {"A:B", "A_B~5a33e15d"}}
}

const layoutVariant = "upscaled-v2-176400-24"

// copyIn is the path below dir of the copy of an album's 01.flac, the album's
// folder spelled out by the test.
func copyIn(dir, folder string) string {
	return filepath.Join(dir, "Artist", folder, "01.flac."+layoutVariant+".flac")
}

// copyRow is the row of the copy of `Artist/<folder>/01.flac`, recorded at path.
func copyRow(folder, path string, size int64) VariantSnapshot {
	return VariantSnapshot{SourcePath: "Artist/" + folder + "/01.flac", VariantID: layoutVariant, SidecarPath: path, SizeBytes: size}
}

// writeCopy writes size bytes at path.
func writeCopy(t *testing.T, path string, size int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, bytes.Repeat([]byte("x"), size), 0o644); err != nil {
		t.Fatal(err)
	}
}

// requireLeftovers fails the test unless exactly want, of the files below dir,
// have no row among rows: what every forward sweep would remove.
func requireLeftovers(t *testing.T, dir string, rows []VariantSnapshot, want ...string) {
	t.Helper()
	inv, err := TakeSidecarInventory(context.Background(), dir, KnownSidecarSet(dir, rows),
		SidecarInventoryOptions{Consider: ConsiderVariantSidecar})
	if err != nil {
		t.Fatal(err)
	}
	if inv.Files <= len(want) || !slices.Equal(inv.OrphanPaths, want) {
		t.Errorf("of %d file(s) below %s, a sweep would remove %q, want %q", inv.Files, dir, inv.OrphanPaths, want)
	}
}

// TestATreeMovedUnderThePreviousLayoutIsKnownAndFound: the owner copied the
// whole tree to another drive and pointed the setting at it. The rows name the
// old place. No sweep may take the files for leftovers before a row was adopted,
// and the look answers with the place the file stands at, which every adopter
// writes into the row.
func TestATreeMovedUnderThePreviousLayoutIsKnownAndFound(t *testing.T) {
	for _, f := range renamedFolders() {
		t.Run(f.was, func(t *testing.T) {
			gone, dir := filepath.Join(t.TempDir(), "gone"), t.TempDir()
			row, stands := copyRow(f.was, copyIn(gone, f.was), 1), copyIn(dir, f.was)
			writeCopy(t, stands, 1)
			requireLeftovers(t, dir, []VariantSnapshot{row})

			loc := LocateSidecar(dir, row)
			if loc.Verdict != SidecarRelocated || loc.Canonical != stands {
				t.Fatalf("got %+v, want the copy found at %s", loc, stands)
			}
			row.SidecarPath = loc.Canonical
			if again := LocateSidecar(dir, row); again.Verdict != SidecarPresent {
				t.Errorf("the adopted row reads %+v, want its file present", again)
			}
			requireLeftovers(t, dir, []VariantSnapshot{row})
		})
	}
}

// TestACopyIsLookedForAtEachPlaceInTurn: the recorded path, then the present
// layout's, then the previous one's, and the look goes on only after a file that
// is not there. Whatever else it meets ends it.
func TestACopyIsLookedForAtEachPlaceInTurn(t *testing.T) {
	// What stands at a place: a file of so many bytes, nothing, a folder of the
	// file's name, or a file in the place of the folder above it.
	const absent, folder, above = -1, -2, -3
	const wanted = 10
	for _, tc := range []struct {
		name                        string
		recorded, present, previous int
		verdict                     SidecarVerdict
		at                          string
	}{
		{"the recorded one first", wanted, wanted, wanted, SidecarPresent, ""},
		{"the present layout's before the previous one's", absent, wanted, wanted, SidecarRelocated, "present"},
		{"the previous layout's last", absent, absent, wanted, SidecarRelocated, "previous"},
		{"none", absent, absent, absent, SidecarMissing, "present"},
		{"another size under the present layout", absent, wanted - 1, wanted, SidecarMismatched, "present"},
		{"another size under the previous layout", absent, absent, wanted - 1, SidecarMismatched, "previous"},
		{"a folder under the present layout", absent, folder, wanted, SidecarMismatched, "present"},
		{"a folder under the previous layout", absent, absent, folder, SidecarMismatched, "previous"},
		{"a failed look at the recorded path", above, wanted, wanted, SidecarUnknown, ""},
		{"a failed look under the present layout", absent, above, wanted, SidecarUnknown, "present"},
		{"a failed look under the previous layout", absent, absent, above, SidecarUnknown, "previous"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.verdict == SidecarUnknown && runtime.GOOS == "windows" {
				t.Skip("a path that leads through a file reads as one that is not there on Windows, so the look goes on")
			}
			dir := t.TempDir()
			places := map[string]string{
				"":         "",
				"recorded": copyIn(filepath.Join(t.TempDir(), "gone"), tildeFolder.was),
				"present":  copyIn(dir, tildeFolder.is),
				"previous": copyIn(dir, tildeFolder.was),
			}
			for place, stands := range map[string]int{"recorded": tc.recorded, "present": tc.present, "previous": tc.previous} {
				switch path := places[place]; stands {
				case absent:
				case folder:
					writeCopy(t, filepath.Join(path, "inside"), 1)
				case above:
					writeCopy(t, filepath.Dir(path), 1)
				default:
					writeCopy(t, path, stands)
				}
			}
			loc := LocateSidecar(dir, copyRow(tildeFolder.was, places["recorded"], wanted))
			if loc.Verdict != tc.verdict || loc.Canonical != places[tc.at] || (loc.Err != nil) != (tc.verdict == SidecarUnknown) {
				t.Errorf("got %v at %q (%v), want %v at the %q place, %q", loc.Verdict, loc.Canonical, loc.Err, tc.verdict, tc.at, places[tc.at])
			}
		})
	}
}

// TestTheCopyANewRenderLeftBehindIsALeftover: the row names the present layout's
// path after a render, and the pool leaves the file under the previous one where
// it is. That file is a stray like any other, or no clean-up would ever take it,
// and it does not stand in for the new one once that is gone, although it has its
// size. So it is too once the tree has moved and the row names the old place.
func TestTheCopyANewRenderLeftBehindIsALeftover(t *testing.T) {
	for _, f := range renamedFolders() {
		t.Run(f.was, func(t *testing.T) {
			dir, movedTo := t.TempDir(), t.TempDir()
			row := copyRow(f.was, copyIn(dir, f.is), 1)
			for _, inUse := range []string{dir, movedTo} {
				rendered, left := copyIn(inUse, f.is), copyIn(inUse, f.was)
				writeCopy(t, rendered, 1)
				writeCopy(t, left, 1)
				requireLeftovers(t, inUse, []VariantSnapshot{row}, left)
				if err := os.Remove(rendered); err != nil {
					t.Fatal(err)
				}
				if loc := LocateSidecar(inUse, row); loc.Verdict != SidecarMissing {
					t.Errorf("with the rendered copy gone and the one before it still there: %+v, want missing", loc)
				}
			}
		})
	}
}

// TestTheSweepKeepsACopyInAFolderStoredWithoutItsLastDots: a drive that drops
// the dots and spaces at a folder name's end hands the walk another name than
// the row records, and opens the file under either. The background sweep keeps
// it, and still takes the file no row names.
func TestTheSweepKeepsACopyInAFolderStoredWithoutItsLastDots(t *testing.T) {
	for _, tc := range []struct{ written, stored string }{
		{"R.E.M.", "R.E.M"}, {"Live ", "Live"}, {"Live. .", "Live"},
	} {
		t.Run(tc.written, func(t *testing.T) {
			dir := t.TempDir()
			rows := []VariantSnapshot{copyRow(tc.written, copyIn(dir, tc.written), 1)}
			live, stray := copyIn(dir, tc.stored), copyIn(dir, "Nobody's")
			writeCopy(t, live, 1)
			writeCopy(t, stray, 1)
			ageFixtures(t, dir)
			requireLeftovers(t, dir, rows, stray)

			s := NewOrphanSidecarSweeper(&fakeSidecarLister{rows: rows}, staticDir(dir), time.Hour, sweepPercent)
			s.gracePeriodForTest = time.Nanosecond
			if n := s.tick(context.Background()); n != 1 {
				t.Errorf("the sweep removed %d file(s), want the stray alone", n)
			}
			requireKept(t, live)
			if _, err := os.Stat(stray); !os.IsNotExist(err) {
				t.Errorf("the stray is still there (%v)", err)
			}
		})
	}
}

// TestKnownSidecarKeyDropsTheDotsAndSpacesAtANamesEnd, of every component, and
// nothing else: a name of dots and spaces only stays, `..` among them, and so
// does the empty path.
func TestKnownSidecarKeyDropsTheDotsAndSpacesAtANamesEnd(t *testing.T) {
	key := func(path string) string { return filepath.ToSlash(KnownSidecarKey(filepath.FromSlash(path))) }
	for path, want := range map[string]string{
		"/v/R.E.M./Live. . /01.flac":              "/v/r.e.m/live/01.flac",
		"/v/Live /01.flac":                        "/v/live/01.flac",
		"/v/Live/01.flac. ":                       "/v/live/01.flac",
		"/v/" + norm.NFD.String("É.") + "/1.flac": "/v/é/1.flac",
		"/v/.../01.flac":                          "/v/.../01.flac",
		"/v/. ./   /01.flac":                      "/v/. ./   /01.flac",
		"../R.E.M./01.flac":                       "../r.e.m/01.flac",
		"..":                                      "..",
		"":                                        "",
		"/":                                       "/",
		// Names that differ inside, or at their beginning, stay apart.
		"/v/R.E.M/01.flac":  "/v/r.e.m/01.flac",
		"/v/REM/01.flac":    "/v/rem/01.flac",
		"/v/Live 1/01.flac": "/v/live 1/01.flac",
		"/v/Live1/01.flac":  "/v/live1/01.flac",
		"/v/ .5/01.flac":    "/v/ .5/01.flac",
	} {
		if got := key(path); got != want {
			t.Errorf("the key of %q is %q, want %q", path, got, want)
		}
	}
}
