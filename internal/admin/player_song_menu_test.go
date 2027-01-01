package admin

import (
	"encoding/json"
	"path/filepath"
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
// page's heading where that is gone; a menu opened as another closes stands;
// and a page swapped in over an operator page brings no second menu.
func TestTheMenuClosesWithItsPage(t *testing.T) { menuScenario(t, 9) }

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
// one that fails leaves it as it was.
func TestAnAlbumsHeartIsItsOwn(t *testing.T) { menuScenario(t, 8) }

// TestAnAlbumsButtonOpensItsPlaylistsAtOnce: the button after an album's heart
// says Add to playlist… and opens the list of playlists in one press, with no
// Back, since nothing is behind it. On a wide screen the menu stands under the
// button, not over the ones before it, however many the playlists: it is as high
// as the room there, 240px at the least, and scrolls. It stays inside the window;
// and Escape gives the focus back to the button.
func TestAnAlbumsButtonOpensItsPlaylistsAtOnce(t *testing.T) {
	css := touchRulesOf(cssCommentRe.ReplaceAllString(readFile(t, "static/player.css"), ""))
	for prop, value := range map[string]string{"max-height": "var(--menu-h, 100vh)", "overflow-y": "auto"} {
		if !anyRule(css, ".song-menu-box", prop, value) {
			t.Errorf(".song-menu-box does not set %s: %s", prop, value)
		}
	}
	menuScenario(t, 11)
}

// TestASongsKeyIsTheBridgesOnThePageToo: the page marks songs by the key a
// phone and the bridge know them by. It is held to the table that
// manifest.TestSongKeyIsWhatAPhoneKnowsASongBy reads.
func TestASongsKeyIsTheBridgesOnThePageToo(t *testing.T) {
	table, err := filepath.Abs("../manifest/testdata/song-key-cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []any
	if err := json.Unmarshal([]byte(readFile(t, table)), &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) < 13 {
		t.Fatalf("the table has %d cases, want 13 at the least", len(cases))
	}
	listScenario(t, len(cases), "", "", "", table)
}

// TestAHeartIsOnEverySpellingOfItsSong: two rows of one song, in capitals and in
// small letters, one of its words ending in a sigma: a heart given or taken on
// either is on both, and never on a song whose letters are others.
func TestAHeartIsOnEverySpellingOfItsSong(t *testing.T) { menuScenario(t, 4) }

// TestASongTheSearchFindsHasTheSameMenu: a song of a search has the button of a
// list's row, beside the link to its album and never inside it, and every entry
// of its menu is for that song, also after one the catalog has no row for, which
// has no menu and is drawn as before. A heart set there is on its row at once.
func TestASongTheSearchFindsHasTheSameMenu(t *testing.T) {
	for _, output := range []string{"ThisBrowser", "TheBridge"} {
		t.Run(output, func(t *testing.T) { menuScenario(t, 12) })
	}
}

// TestAnAnswerClosesOnlyTheMenuItWasPressedIn: a menu left with Escape while its
// request is out, another song's opened and an entry pressed there: whichever
// answer comes first, each closes its own menu and no other, and so does one to
// a press outside any menu.
func TestAnAnswerClosesOnlyTheMenuItWasPressedIn(t *testing.T) { menuScenario(t, 6) }

// TestWhatComesUnderAnOpenMenuIsSaidAsItCloses: the page under a menu is inert,
// so what comes meanwhile is said once it closes, for six seconds from then; of
// several, one that comes as it closes among them, an error before a success,
// until it is dismissed, else the latest.
func TestWhatComesUnderAnOpenMenuIsSaidAsItCloses(t *testing.T) { menuScenario(t, 12) }

// TestANameRefusedOnceItsMenuIsClosedIsSaidOnTheLine: the words that stand beside
// the name's field while its menu is open are said on the line once it is
// closed, by an Escape as they come too, and another song's menu stays as it is.
func TestANameRefusedOnceItsMenuIsClosedIsSaidOnTheLine(t *testing.T) { menuScenario(t, 8) }

// TestAHeartTakenAwayLeavesItsSongOnTheFavorites: on the Favorites page the
// song stays where it is, without its heart, so that a second press undoes a
// wrong one, until the page is drawn anew.
func TestAHeartTakenAwayLeavesItsSongOnTheFavorites(t *testing.T) { menuScenario(t, 4) }

// TestWhatIsAddedIsTheEditionShown: an album in editions adds the songs of the
// one that shows, in the order it shows them; and a heart pressed after a pick
// and a pick back is on the list on the screen.
func TestWhatIsAddedIsTheEditionShown(t *testing.T) { menuScenario(t, 3) }

// TestWhatIsAddedIsTheSourceShown: an album whose songs are on two sources adds
// the ones its list shows, one source's or all; its Play and Add to queue take
// it whole, whatever the list shows.
func TestWhatIsAddedIsTheSourceShown(t *testing.T) { menuScenario(t, 5) }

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

// TestAMenuLeftOpenKeepsItsButtonsPlace: a redraw of the page takes the button of
// an open menu away; the menu stands where the button was, and a taller page of
// it, or a smaller window, still moves it inside the window.
func TestAMenuLeftOpenKeepsItsButtonsPlace(t *testing.T) { menuScenario(t, 3) }

// TestCreateStaysWholeBesideItsField holds at the source that the button of the
// New playlist form keeps its width and its one line, "Create" breaking in no
// two, and that the field beside it is what gives way.
func TestCreateStaysWholeBesideItsField(t *testing.T) {
	css := touchRulesOf(cssCommentRe.ReplaceAllString(readFile(t, "static/player.css"), ""))
	for _, w := range [][3]string{
		{".song-menu-form .btn", "flex", "none"},
		{".song-menu-form .btn", "white-space", "nowrap"},
		{".song-menu-form .song-menu-field", "min-width", "0"},
	} {
		if !anyRule(css, w[0], w[1], w[2]) {
			t.Errorf("%s does not set %s: %s", w[0], w[1], w[2])
		}
	}
}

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
// alone, and an album's head has neither a heart nor a button for playlists.
func TestADemoBridgesMenuSavesNothing(t *testing.T) { menuScenario(t, 2) }

// TestTheMenusPlaylistsAreFoundByName: more than ten playlists have a field
// that finds them by a part of their name, whatever its case and its accents;
// none at all leaves no line over nothing; and names that can't be read leave
// "New playlist…".
func TestTheMenusPlaylistsAreFoundByName(t *testing.T) { menuScenario(t, 11) }

// TestTheMessageStandsForSixSecondsAnErrorUntilDismissed: one line, a status
// that stands before its first words: six seconds for what was done, until it
// is dismissed for an error, a new one in the place of the last; and the
// page's own live region does not say it a second time.
func TestTheMessageStandsForSixSecondsAnErrorUntilDismissed(t *testing.T) { menuScenario(t, 7) }
