package admin

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// The jump rail's kinds and its scrub (B1021 PR 3b): ui.js's rail alone,
// under node over testdata/bar_harness.mjs's DOM model, its entries laid out
// by the case (railModel) so a point names the entry under it; a host
// without node skips these cases, and under CI they fail without it.

// TestTheYearRailFollowsThePhonesBands: 16 years make a band each and 17 a
// band each decade, "?" one of its own, the century dropped only where every
// year is in the ten decades ending with this one (an 1874 album puts it on
// every label), no band sized by its count; a key on a decade's band jumps to
// its first year and a finger's height in it picks its year, which the
// callout names; a finger above the rail takes the first decade's first year,
// and below it the last decade's last.
func TestTheYearRailFollowsThePhonesBands(t *testing.T) { barScenario(t, 11) }

// TestTheDateRailNamesItsPeriods: an entry to each period in the list's order,
// labelled short (this month's name, this year's digits, each earlier year,
// ?) and named whole ("This month", "Earlier this year", "Date unknown"),
// counted in its title, each jumping to its period, the callout saying its
// words.
func TestTheDateRailNamesItsPeriods(t *testing.T) { barScenario(t, 5) }

// TestAFingerScrubsTheRail: a finger down on a live letter jumps to it once,
// a drag jumps at each new live letter and never at an empty one, the
// callout naming the letter the list is at beside the rail at the finger's
// height; the lift, the touch's click after it and a cancel jump nothing
// more and hide the callout; a finger on the rail's edge or past it takes
// the letter at its height; a mouse's click is PR 1's, one jump and no
// callout; a callout taller than the room at the first or the last letter
// stays inside the rail's height; and the callout is placed against the rail
// where it stood before the jump moved it.
func TestAFingerScrubsTheRail(t *testing.T) { barScenario(t, 13) }

// TestAScrubIsItsOwnersAlone: a second finger on the rail beside the scrub's
// owner moves nothing; the owner's letter losing the capture to the rail ends
// nothing, the rail losing it ends the scrub and hides the callout; after
// that the owner's moves, its lift and the second finger's click jump
// nothing while a key's click jumps; and a tap's click after a mouse went
// down elsewhere is the tap's, one jump for the tap, the mouse's own click
// after it jumping.
func TestAScrubIsItsOwnersAlone(t *testing.T) { barScenario(t, 7) }

// TestAScrubCrossesTheShortWindowsGrid: in the short window's seven columns a
// drag across two rows jumps at each new live letter by the cell under the
// finger, the grid's empty last cell moves nothing, and a tap on a row's left
// or right edge takes the cell there.
func TestAScrubCrossesTheShortWindowsGrid(t *testing.T) { barScenario(t, 3) }

// TestNoPointerTakesAScrubFromItsOwner: a touch that is not primary, down on
// the idle rail, owns the scrub (its jump, its callout, the capture); a
// primary pen and a primary touch down on it then take nothing, nor do their
// lift, cancel or lost capture end the scrub; the owner's move jumps and its
// lift ends it; and the pen's next down then takes the rail.
func TestNoPointerTakesAScrubFromItsOwner(t *testing.T) { barScenario(t, 5) }

// TestAScrubsLiftOwesItsClickASecondAtMost: after a scrub a mouse went down
// beside, lifted where the browser makes no click, a click 900ms on is the
// tap's and jumps nothing, while one past the second or after a keydown
// jumps; a tap on the short window's empty cell or on an empty letter jumps
// nothing, nor does the click each is handed, and a key's click after them
// jumps. A scrub no other pointer went down beside, its own record taking
// its lift's deadline, owes its click that second and no more; a touch held
// on an empty letter keeps its record through a keydown and a key's click,
// and a second touch's takes no deadline from the owner's lift: the click
// each is then handed jumps nothing.
func TestAScrubsLiftOwesItsClickASecondAtMost(t *testing.T) { barScenario(t, 10) }

// TestTheOwnersPointerDownAgainEndsItsScrubFirst: the scrub's owner down
// again, its end never delivered, ends its scrub as a lift would before it
// takes the entry: on an empty letter the callout hides and the lift is heard
// once, A the only jump, and its lift then adds nothing; down on M, then on
// Z, the lift is heard between their jumps.
func TestTheOwnersPointerDownAgainEndsItsScrubFirst(t *testing.T) { barScenario(t, 3) }

// TestALetterInTwoGroupsIsOneEntryOfTheRail: a list in letter order files under
// # what sorts before A and what sorts after Z, so the bridge sends two groups
// of that letter (backlog B1843). The rail's one # counts the names of both, and
// a click, a tap and a scrub at its top and at its bottom each jump once, to the
// first group.
func TestALetterInTwoGroupsIsOneEntryOfTheRail(t *testing.T) {
	srv, _, _ := newTestServer(t)
	for _, name := range []string{"123", "Bach", "Łukaszewski"} {
		seedTracks(t, srv.deps.Manifest, &manifest.Track{Path: name + "/01.flac", Title: "T", Album: name, AlbumArtist: name,
			Artist: name, Composer: name, Codec: "FLAC", Size: 1000, ModTime: time.Unix(1, 0)})
	}
	var lists []map[string]any
	for _, c := range []struct{ list, items, name string }{
		{"composers", "entries", "name"}, {"artists", "artists", "name"},
		{"albums?sort=title", "albums", "title"}, {"albums?sort=artist", "albums", "title"},
	} {
		page := getFiltered(t, srv, "/api/player/"+c.list, c.items, c.name)
		if want := []playerBucketDTO{{"#", 0, 1}, {"B", 1, 1}, {"#", 2, 1}}; !slices.Equal(page.buckets(t), want) {
			t.Fatalf("premise: %s sends the groups %v, want %v", c.list, page.buckets(t), want)
		}
		lists = append(lists, map[string]any{"list": c.list, "names": page.names, "buckets": page.keys["buckets"]})
	}
	input, err := json.Marshal(lists)
	if err != nil {
		t.Fatal(err)
	}
	harnessScenario(t, "bar_harness.mjs", 4*len(lists), string(input))
}
