package admin

import (
	"strings"
	"testing"
)

// The songs' menu (B2040, static/player/songmenu.js): the shipped page under
// node, one scenario of testdata/list_harness.mjs a test.

func menuScenario(t *testing.T, checks int) {
	t.Helper()
	listScenario(t, checks, boostScriptFile(t), sharedControlsScript(t))
}

// TestASongsMenuOffersWhatTheOutputPlays: a row keeps its nine cells, the last
// its menu's button, a plain character named "More for" its song, and a
// favorite's heart stands beside the button that plays the song, no part of
// it. The menu names the song and its artist and offers the queue of the
// output chosen, a playlist, favorites by the row's own flag, and Download. A
// song that output can't play has its queue disabled, for the reason the row
// gives; the focus is on the first item that can be pressed, and Escape gives
// it back to the row's button.
func TestASongsMenuOffersWhatTheOutputPlays(t *testing.T) {
	for _, output := range []string{"ThisBrowser", "TheBridge"} {
		t.Run(output, func(t *testing.T) { menuScenario(t, 29) })
	}
}

// TestALongListHasOneMenuAndOneListener: a playlist of 20,000 songs has one
// listener, on the list, none on a row's button, and one dialog for the whole
// page, which the last row's button opens for that song.
func TestALongListHasOneMenuAndOneListener(t *testing.T) { menuScenario(t, 5) }

// TestAHeartIsGivenAndTakenFromASongsMenu: a second press, and one of another
// button, send nothing while the bridge has not answered. Its answer puts the
// heart on every row of the song, however its path is spelled, without a new
// load, and turns the menu's word; each press says which of the two it wants,
// and one a phone was ahead of says what stands now.
func TestAHeartIsGivenAndTakenFromASongsMenu(t *testing.T) { menuScenario(t, 9) }

// TestANewPlaylistIsNamedAndATakenNameOffered: "New playlist…" stands before
// the playlists, whose names are text and never markup. A name the bridge
// refuses is said beside the field, which stays; one that is taken offers to
// add to the playlist that has it; and a free one makes it, once.
func TestANewPlaylistIsNamedAndATakenNameOffered(t *testing.T) { menuScenario(t, 8) }

// TestTheMenuClosesWithItsPage: a redraw of its page leaves the menu open; a
// change of the page, a press beside it, its Download and a page the browser
// keeps for Back close it. The focus goes back to its button, or to the
// page's heading where that is gone; and a page swapped in over an operator
// page brings no second menu.
func TestTheMenuClosesWithItsPage(t *testing.T) { menuScenario(t, 8) }

// TestASavesAnswerFindsThePageAsItIsThen: a list drawn again while a heart's
// request is out has the heart, one whose rows were read before the save too;
// and on a page left meanwhile what was done is said there.
func TestASavesAnswerFindsThePageAsItIsThen(t *testing.T) { menuScenario(t, 3) }

// TestWhatAnAddToAPlaylistSays: the words of every answer, for one song and
// for an album's; a song that is gone and one whose file name a phone can't
// save are each left out for their own reason; a refusal's words are the
// bridge's own, and an answer that did not come, or is not the bridge's, says
// that nobody knows. What is sent names the songs to add, once, and never the
// playlist's list.
func TestWhatAnAddToAPlaylistSays(t *testing.T) { menuScenario(t, 32) }

// TestAnAlbumsHeartIsItsOwn: the heart in an album's head is the album's, no
// song's, pressed or not in words too, and keeps the focus through its save;
// one that fails leaves it as it was. The menu beside it adds the album's
// songs to a playlist.
func TestAnAlbumsHeartIsItsOwn(t *testing.T) { menuScenario(t, 9) }

// TestAHeartTakenAwayLeavesItsSongOnTheFavorites: on the Favorites page the
// song stays where it is, without its heart, so that a second press undoes a
// wrong one, until the page is drawn anew.
func TestAHeartTakenAwayLeavesItsSongOnTheFavorites(t *testing.T) { menuScenario(t, 4) }

// TestWhatIsAddedIsTheEditionShown: an album in editions adds the songs of the
// one that shows, in the order it shows them; and a heart pressed after a pick
// and a pick back is on the list on the screen.
func TestWhatIsAddedIsTheEditionShown(t *testing.T) { menuScenario(t, 3) }

// TestAnAddToAQueueSaysWhatWentIn: a song's, an album's, a playlist's and a
// mix's add say how many songs went in: this browser's at once, the bridge's
// once the operation's own record is done, also where that is read back after
// an answer that did not come. One left out in part, refused or broken off
// says no success; the bar keeps the words it had for those.
func TestAnAddToAQueueSaysWhatWentIn(t *testing.T) {
	t.Run("ThisBrowser", func(t *testing.T) { menuScenario(t, 5) })
	t.Run("TheBridge", func(t *testing.T) { menuScenario(t, 8) })
}

// TestASongGoesToTheQueueTheMenuNamed: where the output moves under an open
// menu, a press of the queue it named adds to neither and says the queue it is
// now, which the next press adds to.
func TestASongGoesToTheQueueTheMenuNamed(t *testing.T) { menuScenario(t, 3) }

// TestTheMenuStandsBesideItsButtonInsideTheWindow: on a wide screen the menu
// stands beside its button, on the side that has room, and 8px inside the
// window at the least, also once a page of it is taller or the window smaller.
// (A phone's stylesheet puts it along the bottom edge.)
func TestTheMenuStandsBesideItsButtonInsideTheWindow(t *testing.T) { menuScenario(t, 6) }

// TestTheMenuAndItsMessageStandStill holds at the source that neither the menu
// nor the line that says what it did moves as it comes or goes, whatever the
// reader's setting for motion: no rule of theirs has a transition, an
// animation or a transform.
func TestTheMenuAndItsMessageStandStill(t *testing.T) {
	seen := 0
	for _, r := range touchRulesOf(cssCommentRe.ReplaceAllString(readFile(t, "static/player.css"), "")) {
		if !strings.Contains(r.sel, ".song-menu") && !strings.Contains(r.sel, ".player-say") {
			continue
		}
		seen++
		for _, prop := range []string{"transition", "animation", "transform"} {
			if strings.Contains(r.decl, prop) {
				t.Errorf("%s { %s } moves", r.sel, strings.TrimSpace(r.decl))
			}
		}
	}
	if seen < 20 {
		t.Errorf("only %d rules of the menu and its message found: the test has stopped reading them", seen)
	}
}

// TestADemoBridgesMenuSavesNothing: a demo bridge keeps no playlist and no
// favorite of a visitor's, so a song's menu offers its queue and its download
// alone, and an album's head has neither a heart nor a menu.
func TestADemoBridgesMenuSavesNothing(t *testing.T) { menuScenario(t, 2) }

// TestTheMenusPlaylistsAreFoundByName: more than ten playlists have a field
// that finds them by a part of their name, whatever its case and its accents;
// and names that can't be read leave "New playlist…".
func TestTheMenusPlaylistsAreFoundByName(t *testing.T) { menuScenario(t, 10) }

// TestTheMessageStandsForSixSecondsAnErrorUntilDismissed: one line, a status
// that stands before its first words: six seconds for what was done, until it
// is dismissed for an error, a new one in the place of the last; and the
// page's own live region does not say it a second time.
func TestTheMessageStandsForSixSecondsAnErrorUntilDismissed(t *testing.T) { menuScenario(t, 7) }
