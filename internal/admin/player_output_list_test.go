package admin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The player's lists keep the reader's place and take a name filter (B1021
// PR 3a): the shipped boot.js, booting the player as a page does, and
// views.js's lists, under node over testdata/list_harness.mjs's page model,
// case by case, as the bar's cases run (harnessScenario). A host without
// node skips these cases; under CI they fail without it.

// listScenario runs the list harness's scenario named as the calling test
// is, with args after it.
func listScenario(t *testing.T, checks int, args ...string) {
	t.Helper()
	harnessScenario(t, "list_harness.mjs", checks, args...)
}

// TestBackReturnsTheAlbumListToItsPlace: Albums by Recently Added scrolled to
// row 150, a tile opened, Back: the window starts at row 0, rows 0 to 150
// are loaded in pages of 200, and row 150 is the top row again at its delta,
// after one scroll; a place at row 199 with more rows behind it stands once
// the observer has paged on; a place 1,200 rows in comes back with its
// window re-based at its page, and Back to the top reaches row 0, whose list
// pages on past its first 60 rows.
func TestBackReturnsTheAlbumListToItsPlace(t *testing.T) { listScenario(t, 15) }

// TestBackReturnsTheArtistAndAxisListsToTheirPlace: the artists' grid, the
// genres' rows and the playlists, one page, each stand at their top row
// after a row opened and Back.
func TestBackReturnsTheArtistAndAxisListsToTheirPlace(t *testing.T) { listScenario(t, 5) }

// TestTheCrumbReturnsToTheEntryTheReaderCameFrom: the album's Albums crumb
// goes back one entry (history.go(-1), the length unchanged, Forward reaching
// the album) and the list stands at its place; from the artist its byline
// opens, two entries back; and after Back, a filter edited in place and
// Forward, the crumb pushes the URL it names.
func TestTheCrumbReturnsToTheEntryTheReaderCameFrom(t *testing.T) { listScenario(t, 7) }

// TestACrumbOutsideThisTabsHistoryPushesAsBefore: a structural crumb, a trail
// entry an older build recorded with no depth, and a source's root crumb
// that is no trail entry's URL each push, and their lists start at the top.
func TestACrumbOutsideThisTabsHistoryPushesAsBefore(t *testing.T) { listScenario(t, 6) }

// TestARailJumpIsTheWindowBackRestores: a jump to M, a scroll, a row opened,
// Back: the list's first row is M's first, the top row stands where it
// stood, and the restored window keeps its rail, from which A is reached,
// and A's window pages on past its first 60 rows.
func TestARailJumpIsTheWindowBackRestores(t *testing.T) { listScenario(t, 6) }

// TestAPlaceIsRestoredOnlyOnTheURLItWasMeasuredOn: after Back has restored
// the place, a sort change and then a filter change each start the list at
// its top.
func TestAPlaceIsRestoredOnlyOnTheURLItWasMeasuredOn(t *testing.T) { listScenario(t, 3) }

// TestTheQualitySelectOffersAnyPCM (backlog B1277): the albums' quality select
// offers Any PCM, its value anyPCM, the app's raw value, between DSD256+ and
// Hi-Res PCM, and choosing it asks the albums with quality=anyPCM and writes
// it into the list's own entry.
func TestTheQualitySelectOffersAnyPCM(t *testing.T) { listScenario(t, 4) }

// TestTheAlbumSortIsKeptWhenTheReaderReturns (backlog B1276): Artist chosen
// through the select and a tile opened, the album's Albums crumb names the
// sorted entry and goes Back to it, as it did; a tile again and the Albums
// section link, its bare /albums asks sort=artist and its select shows Artist,
// and a genre's albums ask sort=artist too. Until then both asked Recently
// Added.
func TestTheAlbumSortIsKeptWhenTheReaderReturns(t *testing.T) { listScenario(t, 8) }

// TestTheAlbumSortIsKeptAcrossAReload (backlog B1276): Year chosen is kept in
// local storage under bridge-player-album-sort, and a bare /albums loaded
// again in the tab asks sort=year.
func TestTheAlbumSortIsKeptAcrossAReload(t *testing.T) { listScenario(t, 3) }

// TestASortInTheURLWinsOverTheKeptOne (backlog B1276): with Artist kept,
// /albums?sort=title asks Title and its select shows it, and a bare /albums
// after it still asks Artist: reading a URL stores nothing.
func TestASortInTheURLWinsOverTheKeptOne(t *testing.T) { listScenario(t, 3) }

// TestAKeptSortThatIsNoSortIsIgnored (backlog B1276): a stored value that is
// none of the four sorts leaves /albums on Recently Added, its select too.
func TestAKeptSortThatIsNoSortIsIgnored(t *testing.T) { listScenario(t, 2) }

// TestTheAlbumSortWhereStorageRefuses (backlog B1276): with local storage
// refusing both calls the albums draw and a choice asks its sort as before,
// and the section link's bare /albums asks the choice storage refused; with
// the write alone refused, a newer choice wins over the stale value storage
// still holds.
func TestTheAlbumSortWhereStorageRefuses(t *testing.T) { listScenario(t, 5) }

// TestAPlaceMeasuredUnderOneKeptSortIsNotRestoredUnderAnother (backlog B1276):
// a bare /albums drawn under a kept Artist and scrolled to row 150, then Title
// chosen on a later bare /albums: Back to the first asks Title and starts at
// its top, the place measured under Artist not restored.
func TestAPlaceMeasuredUnderOneKeptSortIsNotRestoredUnderAnother(t *testing.T) {
	listScenario(t, 3)
}

// TestTheCrumbStillReturnsToAListDrawnUnderAKeptSort (backlog B1276): a bare
// /albums drawn under a kept Artist and scrolled to row 150, a tile, the
// Albums crumb: Back with no push, row 150 the top row again, Artist asked.
func TestTheCrumbStillReturnsToAListDrawnUnderAKeptSort(t *testing.T) { listScenario(t, 3) }

// TestAPlaceSavedWithNoVariantIsRestoredOnlyUnderRecentlyAdded (backlog
// B1276): a place an older build saved on a bare /albums, which names no kept
// sort, comes back under Recently Added and not once Artist is kept.
func TestAPlaceSavedWithNoVariantIsRestoredOnlyUnderRecentlyAdded(t *testing.T) {
	listScenario(t, 4)
}

// TestAPlaceIsWrittenOnlyIntoItsOwnEntry: a write pending as Back comes lands
// nowhere (the entry Back reaches keeps its own place), and nothing is
// written into an entry while its list is still rendering.
func TestAPlaceIsWrittenOnlyIntoItsOwnEntry(t *testing.T) { listScenario(t, 4) }

// TestARedrawOfTheSameEntryKeepsTheListsPlace: the output's change, which
// routes the same entry again (boot.js's onOutput), right after a scroll
// whose write is still pending, keeps the list's top row where it stood.
func TestARedrawOfTheSameEntryKeepsTheListsPlace(t *testing.T) { listScenario(t, 3) }

// boostPrefix is what app.js's boost router reads at the top level besides
// its functions: its bindings, and the page init and the event stream's
// recycle, which the case needs nothing of (stubs). wireBoostRouter runs as
// app.js's DOMContentLoaded does.
const boostPrefix = `
const BOOST_ENABLED = true;
let pageAbort = null;
const pageLeaving = new EventTarget();
let lastBoostPath = location.pathname;
let boostLiveRegion = null;
let boostGen = 0;
function dispatchPageInit() {}
function recycleEventStream() {}
wireBoostRouter();
`

// TestBackFromAnOperatorPageReturnsTheListToItsPlace: a scrolled list, its
// write still pending, left by an operator link through app.js's own boost
// router (its entry pushed after a fetch, the shell swapped out, no
// pagehide) and Back, which swaps the shell in again: the list stands at its
// place.
func TestBackFromAnOperatorPageReturnsTheListToItsPlace(t *testing.T) {
	listScenario(t, 3, boostScriptFile(t))
}

// TestBackFromAnOperatorPageReturnsTheListToItsPlaceWhicheverListenerComesFirst
// (CON025): the same with app.js's router listening before boot.js's link
// listener, the order nothing but the scripts' load order rules out. The
// router's swap takes the operator link's click and writes the outgoing
// list's place first; until it did, boot.js's listener met the click
// prevented and wrote nothing, and Back restored an older place.
func TestBackFromAnOperatorPageReturnsTheListToItsPlaceWhicheverListenerComesFirst(t *testing.T) {
	listScenario(t, 3, boostScriptFile(t))
}

// TestAPlayerLinkOnAPlayerPageIsThePlayersWhicheverListenerComesFirst
// (CON025): with app.js's router listening before boot.js's link listener, an
// album tile, a player link on a player page, asks the server for no page,
// renders its album in the player view it began in and pushes one entry.
// Until the router left such a link alone where the page holds a player view,
// it took the click, fetched the page and swapped the view in again, and
// boot.js's listener, meeting the click prevented, ran neither its place's
// write nor its route.
func TestAPlayerLinkOnAPlayerPageIsThePlayersWhicheverListenerComesFirst(t *testing.T) {
	listScenario(t, 3, boostScriptFile(t))
}

// boostScriptFile writes app.js's boost router, assembled from the shipped
// app.js, to a file of the test's own for the list harness to run.
func boostScriptFile(t *testing.T) string {
	t.Helper()
	script := withReachedFunctions(t, boostPrefix, readConsoleJS(t, "static/app.js"), "wireBoostRouter")
	for _, fn := range []string{"function wireBoostRouter(", "function boostNavigate(", "function boostSwap(", "function boostIsPlayerPath("} {
		if !strings.Contains(script, fn) {
			t.Fatalf("%s is not in app.js: the case runs nothing of the shipped boost router", fn)
		}
	}
	path := filepath.Join(t.TempDir(), "boost.js")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestABarLinkOnAnOperatorPageRendersItsPage (backlog B1061): this browser
// playing an album, an operator page swapped in through the boost router, and
// the bar's title followed there: it renders the album, pushes one history
// entry, leaves the same audio element playing, neither paused nor loaded
// again, and Back returns to the operator page in one step; and where the
// boost fails, the router loads the page as it always has, pushing nothing.
// Until the fix the address changed and the operator page stayed: boot.js's
// link handler pushed a route that nothing on an operator page renders. The
// album's tile it starts from, a player link on a player page, asks the
// server for no page, renders in the player view it began in and pushes one
// entry (CON025), the listeners in a page load's order. The cover holds no
// link since Now Playing: its opener's case is
// TestTheBarsOpenerOpensNowFromAnOperatorPage.
func TestABarLinkOnAnOperatorPageRendersItsPage(t *testing.T) {
	listScenario(t, 10, boostScriptFile(t))
}

// TestAKeyOfTheCamelotWheelLeavesTheMusicPlaying (backlog B1850): this browser
// playing an album, a key with tracks clicked, or Enter pressed on it, on the
// dashboard's wheel: the boost router swaps /tracks?camelot=8A in, the player
// asks the bridge for that key's tracks and shows them, one history entry is
// added, one Back returns to the dashboard and its wheel, and the same audio
// element plays on with no full page load. Until then the key set
// location.href, a full page load, which ended playback. With boost off
// (?boost=0) no popstate listener could bring the dashboard back, so the key
// is one ordinary page load and nothing is swapped or pushed.
func TestAKeyOfTheCamelotWheelLeavesTheMusicPlaying(t *testing.T) {
	for _, c := range []struct {
		name   string
		checks int
		boost  string
	}{
		{"AClick", 6, "true"},
		{"Enter", 6, "true"},
		{"TheBoostRouterOff", 3, "false"},
	} {
		t.Run(c.name, func(t *testing.T) { listScenario(t, c.checks, wheelScriptFile(t, c.boost)) })
	}
}

// wheelScriptFile writes app.js's boost router, its BOOST_ENABLED as given, and
// its Camelot wheel, assembled from the shipped app.js, to a file for the list
// harness to run. The page's init, at the load and after each swap, is the
// wheel's alone: what else the dashboard's initStats wires is not in the page
// model.
func wheelScriptFile(t *testing.T, boost string) string {
	t.Helper()
	src := readConsoleJS(t, "static/app.js")
	if !strings.Contains(extractJSFunction(t, src, "initStats"), "\n  initCamelotWheel();\n") {
		t.Fatal("the dashboard's initStats does not draw the Camelot wheel, which this script's dispatchPageInit does in its place")
	}
	prefix := jsStatement(t, src, "const CAMELOT_NS = ") + strings.NewReplacer(
		"const BOOST_ENABLED = true;", "const BOOST_ENABLED = "+boost+";",
		"function dispatchPageInit() {}", "function dispatchPageInit() { initCamelotWheel(); }",
	).Replace(boostPrefix) + "dispatchPageInit();\n"
	script := withReachedFunctions(t, prefix, src, "wireBoostRouter", "initCamelotWheel")
	requireCarried(t, prefix, script[len(prefix):], src)
	path := filepath.Join(t.TempDir(), "wheel.js")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestAFolderShowsEveryRowOfItsLevel (backlog B1840): a level of 647 folders
// and 1,204 tracks, which the bridge answers 500 of each at a time: the first
// 500 of each, and under each list Show more with how many of how many it
// shows; the folders' button asks for folders alone and puts them before the
// first track, the tracks' for tracks alone; and at the end every row is there
// once, in order, both buttons gone. Until then the page drew the first 500 of
// each and said nothing of the rest.
func TestAFolderShowsEveryRowOfItsLevel(t *testing.T) { listScenario(t, 7) }

// TestAFoldersTwoListsLoadAtOnce (backlog B1840): both lists' buttons pressed,
// each twice: one request each, neither ending the other, their answers drawn
// in the order they come, each button disabled until its own.
func TestAFoldersTwoListsLoadAtOnce(t *testing.T) { listScenario(t, 4) }

// TestAListWithNothingMoreHasNoButton (backlog B1840): exactly 500 folders and
// 500 tracks, each page full and its cursor given, have no Show more; a level
// of folders alone draws one list; and one with neither keeps its Nothing here
// and draws none.
func TestAListWithNothingMoreHasNoButton(t *testing.T) { listScenario(t, 3) }

// TestAPathGoesOutWholeInEveryRequest (backlog B1840): a folder and rows whose
// names hold a plus, an ampersand, a percent sign, a blank inside and one at
// the end, judged on each request's address as the page wrote it, the
// folder's path and both cursors: the server keeps a plus a plus, so a blank
// written as one would name another path.
func TestAPathGoesOutWholeInEveryRequest(t *testing.T) { listScenario(t, 3) }

// TestAPageThatFailsLeavesItsListAndItsButton (backlog B1840): a further page
// that answers 500 leaves the rows and says so in one line beside the button,
// which is live again with the focus it had; pressed again it brings that page
// and the line goes.
func TestAPageThatFailsLeavesItsListAndItsButton(t *testing.T) {
	listScenario(t, 3, "", sharedControlsScript(t))
}

// TestALateAnswerDrawsNothingOnAFoldersOrAKeysPage (backlog B1840): a folder's
// and a key's page, each with a request whose abort reaches nothing answered
// late, once the page has been drawn again and once an operator page has
// replaced it through app.js's own boost router: the first page, a further
// one, the first of a redraw of a list the reader had opened, which is to ask
// for the rest, and that rest; or a failure in place of a further page and of
// the rest. Nothing is drawn, asked for, scrolled, retitled or hooked to a
// variant job, and the page's next draw is as deep as the reader had it. Until
// then a folder's page asked nothing before it drew its answer, and a key's
// only whether its view was still the page's. A first page's failure is
// TestALateFailurePaintsOnlyThePageThatAsked's.
func TestALateAnswerDrawsNothingOnAFoldersOrAKeysPage(t *testing.T) {
	boost := boostScriptFile(t)
	for _, c := range []struct {
		name   string
		checks int
		args   []string
	}{
		{"AFirstPageAfterARedraw", 4, nil},
		{"AFirstPageAfterAnOperatorPage", 6, []string{boost}},
		{"AnOpenedListsFirstPageAfterARedraw", 4, nil},
		{"AnOpenedListsFirstPageAfterAnOperatorPage", 6, []string{boost}},
		{"AFurtherPageAfterARedraw", 4, nil},
		{"AFurtherPageAfterAnOperatorPage", 4, []string{boost}},
		{"AFailedFurtherPageAfterAnOperatorPage", 4, []string{boost}},
		{"ARememberedRestAfterARedraw", 4, nil},
		{"ARememberedRestAfterAnOperatorPage", 6, []string{boost}},
		{"AFailedRememberedRestAfterARedraw", 4, nil},
	} {
		t.Run(c.name, func(t *testing.T) { listScenario(t, c.checks, c.args...) })
	}
}

// TestTheLastPageHandsOnItsButtonsFocus (backlog B1840): a list's last page
// takes its Show more away, and the focus the button had, which app.js's own
// setDisabled is to give back while the rows load, goes to the first new row,
// a folder's link or a track's row by a tabindex of -1; to the list's last row
// where the page brought none; and nowhere where the reader has moved it
// meanwhile or the button never had it. A page with more after it gives it
// back to the button.
func TestTheLastPageHandsOnItsButtonsFocus(t *testing.T) {
	controls := sharedControlsScript(t)
	for _, name := range []string{
		"ToTheFirstNewFolder", "ToTheFirstNewTrack", "ToTheListsLastRowWhereNoneCame",
		"NotWhereTheReaderMovedOn", "NotWhereTheButtonNeverHadIt", "NotBeforeTheLastPage",
	} {
		t.Run(name, func(t *testing.T) { listScenario(t, 1, "", controls) })
	}
}

// TestAListEndsWhereTheBridgeBringsNothingNew (backlog B1840): names that are
// no UTF-8 are sent with other bytes in their place, so a cursor made of one
// can name a place before all of them and bring the same page for ever: an
// answer whose cursor is the one that was sent ends its list, the rows staying
// and the button gone, in a redraw too, which asks for the rest once; and so
// does an answer with no rows, and one with no cursor whose count says there is
// more, since the server counts the rows apart from the page.
func TestAListEndsWhereTheBridgeBringsNothingNew(t *testing.T) { listScenario(t, 4) }

// TestEachListKeepsItsDepthAndTheReaderTheirPlace (backlog B1840): a level
// whose tracks the reader opened to 1,000 and whose folders not, the reader at
// the 901st track: a variant job's redraw, and Back from another folder, show
// 500 folders and 1,000 tracks again with that track where it stood, the
// tracks past the first page asked for in one request; and with the folders
// opened too, each list comes back at its own depth. Each list's rows lie in a
// list-body, whose rule WebKit needs for that place and the harness's page
// does not.
func TestEachListKeepsItsDepthAndTheReaderTheirPlace(t *testing.T) { listScenario(t, 6) }

// TestAListOpenedPastTheServersBoundComesBackShorter (backlog B1840): the
// bridge answers 2,000 rows at most, so a list opened to 3,000 comes back
// from a redraw with 2,500 and its button, which goes on from there.
func TestAListOpenedPastTheServersBoundComesBackShorter(t *testing.T) { listScenario(t, 4) }

// TestARestThatFailsLeavesTheFirstPageAndItsButton (backlog B1840): both lists
// opened, and a redraw whose rest of the tracks answers 500: the folders come
// back as they were and the tracks' first 500 with their button.
func TestARestThatFailsLeavesTheFirstPageAndItsButton(t *testing.T) { listScenario(t, 3) }

// TestAFolderNamedLikeAKeyHasADepthOfItsOwn (backlog B1840): the folder 8A
// opened to 1,000 tracks, and the key 8A, which opens at its first 500 and,
// opened to its end, leaves the folder's depth as it was.
func TestAFolderNamedLikeAKeyHasADepthOfItsOwn(t *testing.T) { listScenario(t, 3) }

// TestAKeyOfTheWheelShowsEveryTrackOfIt (backlog B1840): a key of 1,204 tracks
// opened from the dashboard's wheel: its page counts 1,204, not the 500 it
// shows, Show more names the key in each request and reaches every track, and
// Back returns to Stats.
func TestAKeyOfTheWheelShowsEveryTrackOfIt(t *testing.T) {
	listScenario(t, 4, wheelScriptFile(t, "true"))
}

// TestTheBarsOpenerOpensNowOnAPlayerPage (CON025): this browser playing, the
// albums scrolled to row 150, the bar's opener renders Now Playing in the
// same player view with one entry, asking no page of the server and nothing
// but reads, the audio element called for nothing, its heading focused and
// its crumb Albums; Back, and its crumb on a second visit, put row 150 back at
// its delta; its title opens the album with one entry and the album's crumb
// stays Albums, and opened from that album its crumb is the album, which goes
// back one entry; and the button that shows how Now Playing opens (B1995) does
// each of these as the opener does.
func TestTheBarsOpenerOpensNowOnAPlayerPage(t *testing.T) {
	byEachLinkToNow(t, 11, boostScriptFile(t))
}

// byEachLinkToNow runs the case's scenario once for each of the bar's links to
// Now Playing: the opener over the cover, and the button in the extras.
func byEachLinkToNow(t *testing.T, checks int, args ...string) {
	t.Helper()
	for _, link := range []string{"TheOpener", "TheButton"} {
		t.Run(link, func(t *testing.T) { listScenario(t, checks, args...) })
	}
}

// TestTheBarsOpenerOpensNowFromAnOperatorPage (CON025): from Stats, the
// bar's opener is the boost router's (backlog B1061's path), rendering Now
// Playing, its view named now, with one entry and nothing sent, this
// browser's element playing on uncalled, its crumb Albums since an operator
// page is never a crumb, and Back returns to Stats in one step; with this
// browser's output and the bridge's, and with the router's listener added
// before boot.js's; and with boost off the click is the browser's own load.
// The button that shows how Now Playing opens (B1995) does the same in each.
func TestTheBarsOpenerOpensNowFromAnOperatorPage(t *testing.T) {
	boost := boostScriptFile(t)
	for _, c := range []struct {
		name   string
		checks int
		args   []string
	}{
		{"ThisBrowser", 7, []string{boost}},
		{"ThisBrowserTheRouterListeningFirst", 7, []string{boost}},
		{"TheBridgesPlayer", 6, []string{boost}},
		{"TheBoostRouterOff", 2, nil},
	} {
		t.Run(c.name, func(t *testing.T) { byEachLinkToNow(t, c.checks, c.args...) })
	}
}

// TestAClickWithAModifierOnALinkToNowIsTheBrowsers (B1995): a click with Cmd,
// Ctrl, Shift or Alt on the bar's opener, or on the button in the extras, is
// the browser's own (a tab, a window), on an operator page and on a player
// page: neither the boost router nor the player's navigation prevents it,
// pushes an entry or asks for a page; a plain click after them opens Now
// Playing.
func TestAClickWithAModifierOnALinkToNowIsTheBrowsers(t *testing.T) {
	byEachLinkToNow(t, 3, boostScriptFile(t))
}

// TestLeavingNowDocksTheBar (CON025): Back, the crumb, the title, a nav link
// to Stats and Forward, each taken from Now Playing with More and the queue
// or the output menu open and the focus inside it, leave no /now key in the
// document (the view's name, never a body class a boost would leave behind),
// fold the bar, close its menu and its queue with every aria-expanded false,
// and leave the focus on the page's heading, outside the bar, no focus moved
// into the bar on the way: route() focuses its heading before it tells the
// bar, and a boost its page's before the bar hears of the swap. The bar's
// height variable, --np-bar-h, is the page's on Now Playing and the docked
// bar's again after each way out, which the bar's ResizeObserver writes as
// the bar shrinks (the page model gives the two heights apart).
func TestLeavingNowDocksTheBar(t *testing.T) { listScenario(t, 25, boostScriptFile(t)) }

// TestEnteringAPageFromAListFilterFocusesItsHeading (CON025): a page entered
// with the focus in a list's name filter, by Forward or Back, has its heading
// focused: an album, Now Playing, the artists (never their own filter), the
// albums, a playlist and a smart mix; the albums drawn again with their filter
// focused keep the focus there, two characters typed into the search from the
// albums keep the caret in the search field on its page, and Forward from the
// search field to Now Playing, which does not draw it, focuses the heading.
// Until then route() left the focus where a filter had held it, which the new
// page's view took out, or which the new list's filter took.
func TestEnteringAPageFromAListFilterFocusesItsHeading(t *testing.T) {
	listScenario(t, 9, boostScriptFile(t))
}

// TestTheSearchShortcutFocusesOnlyAFieldThePageDraws (CON025): / on Now
// Playing, which draws no search field, prevents nothing and leaves the focus
// where it is; on the albums it puts the focus in the search field. Until then
// it took the key on Now Playing and focused the field it does not draw.
func TestTheSearchShortcutFocusesOnlyAFieldThePageDraws(t *testing.T) { listScenario(t, 2) }

// TestLeavingNowAfterAReloadRevealsTheActiveSection (CON025): Now Playing
// loaded afresh, then Back to the genres on a phone's strip of the sections:
// route() reveals the active section once the view is named, so Genres scrolls
// into the strip. Until then it measured the strip player.css hides on Now
// Playing, and a late section stayed off a phone's strip.
func TestLeavingNowAfterAReloadRevealsTheActiveSection(t *testing.T) { listScenario(t, 3) }

// TestAnOutputSwitchKeepsTheFocusWhereItIs (CON025): a switch of the output
// that lands redraws the page in place (wireOutput's onOutput, the shipped
// listener), and a focus its rendering leaves stays: Output's, This browser
// picked from its menu, on Now Playing and on the albums once their filter has
// moved their URL; Play's, the switch started with it focused, which app.js's
// own setDisabled gives back as the switch ends, past a redraw of the page
// while the switch runs too, which stands for the output's listeners run the
// other way round; the console's navigation link the reader moved to
// meanwhile; and Play's again where the bar hands it the focus from the Queue
// the switch takes away. Back from Output focuses the albums' heading. Each
// case also requires the redraw itself (Now Playing's crumb, or the albums'
// toolbar, made anew), since a listener's fault is its own. Until then route()
// gave each of these to the page's heading.
func TestAnOutputSwitchKeepsTheFocusWhereItIs(t *testing.T) {
	boost, controls := boostScriptFile(t), sharedControlsScript(t)
	for _, c := range []struct {
		name   string
		checks int
	}{
		{"OnOutput", 4},
		{"OnAListItsFilterMoved", 1},
		{"OnPlayAsSetDisabledGivesItBack", 2},
		{"OnPlayPastARedrawWhileItRuns", 3},
		{"WhereTheReaderMovedIt", 1},
		{"WhereTheBarHandsItOn", 1},
	} {
		t.Run(c.name, func(t *testing.T) { listScenario(t, c.checks, boost, controls) })
	}
}

// TestARedrawGivesTheHeadingAFocusItCannotKeep (CON025): a redraw of the page
// in place gives its heading a focus it takes out, one with no box and one
// under a URL the redraw moves: Now Playing's crumb as an output's switch
// lands, an album's tile as a variant job draws the albums again, the
// console's navigation link once a stylesheet gives it no box, and Output's
// where a search commits the query typed before the reader moved on.
func TestARedrawGivesTheHeadingAFocusItCannotKeep(t *testing.T) {
	boost, controls := boostScriptFile(t), sharedControlsScript(t)
	for _, c := range []struct {
		name   string
		checks int
	}{
		{"OnNowPlayingsCrumb", 1},
		{"OnAnAlbumTile", 1},
		{"OnALinkTheStylesheetHides", 1},
		{"OnASearchItsQueryMoved", 1},
	} {
		t.Run(c.name, func(t *testing.T) { listScenario(t, c.checks, boost, controls) })
	}
}

// TestAClaimEndsWhereTheFocusLands (CON025): setDisabled's claim on a control
// that held the focus as it was disabled stands only until the focus lands
// anywhere (app.js's endRefocusClaims). On an album page, Play disabled under
// the focus by another controller's emptying the queue hands it to a control
// the bar shows, no claim standing; the reader moved to the album's crumb link
// (by the keyboard: focused, not followed) and a variant job's redraw at the
// URL the entry holds, which takes that link out, gives the page's heading the
// focus, and Play live again takes none. So too with Play's claim made as a
// switch to this browser starts and the reader then on the crumb link: the
// redraw gives the heading the focus, and the switch's landing leaves it
// there. Until then route() kept the focus nowhere for the stale claim, and
// Play's enabling took it back.
func TestAClaimEndsWhereTheFocusLands(t *testing.T) {
	boost, controls := boostScriptFile(t), sharedControlsScript(t)
	for _, c := range []struct {
		name   string
		checks int
	}{{"TheReaderMovedToACrumb", 3}, {"TheReaderMovedWhileASwitchRuns", 2}} {
		t.Run(c.name, func(t *testing.T) { listScenario(t, c.checks, boost, controls) })
	}
}

// TestThePhonesNavigationClosesTheQueueAndTheMenu (CON025): the hamburger
// of app.js's phone navigation (initMobileNav), pressed while Now Playing's
// queue or output menu or a docked bar's queue is open, opens the navigation
// and closes the panel, its aria-expanded false. The hamburger's click stops
// its propagation, and the panels stand above the shell's top bar, so until
// the bar heard the click first a panel left open covered the drawer's links.
func TestThePhonesNavigationClosesTheQueueAndTheMenu(t *testing.T) {
	listScenario(t, 3, navScriptFile(t))
}

// navScriptFile writes app.js's boost router and its phone navigation
// (initMobileNav: the hamburger, whose click stops its propagation),
// assembled from the shipped app.js and wired as a page load wires them, for
// the list harness to run.
func navScriptFile(t *testing.T) string {
	t.Helper()
	script := withReachedFunctions(t, boostPrefix+"initMobileNav();\n", readConsoleJS(t, "static/app.js"), "wireBoostRouter", "initMobileNav")
	for _, s := range []string{"function initMobileNav(", "e.stopPropagation();", "function wireBoostRouter("} {
		if !strings.Contains(script, s) {
			t.Fatalf("%q is not in app.js: the case runs nothing of the shipped navigation", s)
		}
	}
	path := filepath.Join(t.TempDir(), "nav.js")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestAPageShownAgainFromTheBackForwardCacheHoldsNoOpenPanel (CON025): a page
// the browser keeps in its back/forward cache is left with pagehide and shown
// again with pageshow, both persisted, its document and its script as they
// were (no load, route or swap runs, so Back and Forward inside the document,
// and a reload, cannot stand in for it). Shown again it holds no open panel:
// Now Playing's queue and output menu, and a docked bar's queue with More,
// each closed with every aria-expanded false, the focus on what opened it,
// or on More where the row folds the Queue button with it.
func TestAPageShownAgainFromTheBackForwardCacheHoldsNoOpenPanel(t *testing.T) {
	listScenario(t, 6)
}

// TestNowSaysWhatPlaysOnAColdLoad (CON025): /now loaded afresh with nothing
// playing and no player offered says Nothing playing, its crumb Albums; with
// GET now answering after route() the bar hidden then this browser's strip,
// the page's words following the bar; the bridge's player picked from the
// strip sends nothing, its opener drawn; stopped with two queued it shows its
// words, its count, Queue and Play, and its Queue lists them; playing, its
// artist and album; and a reload keeps Now Playing, this browser's saved
// queue paused, its row's artist alone and its album's link.
func TestNowSaysWhatPlaysOnAColdLoad(t *testing.T) { listScenario(t, 11) }

// TestTheBridgesBarLinkOnAnOperatorPageRendersItsPage (backlog B1061): an
// operator page loaded afresh with the bridge's player chosen and playing an
// entry of an album the library holds: the bar's title, its queue row's
// album, renders the album there with one history entry and nothing sent to
// the bridge's player, and Back returns to the operator page in one step.
func TestTheBridgesBarLinkOnAnOperatorPageRendersItsPage(t *testing.T) {
	listScenario(t, 4, boostScriptFile(t))
}

// TestABarLinkWithTheBoostRouterOffIsTheBrowsersOwnLoad (backlog B1061): with
// no boost router (?boost=0), an operator page loaded afresh with this
// browser's queue restored: the bar's title is left to the browser, which
// loads the album's page, and the player pushes no route of its own.
func TestABarLinkWithTheBoostRouterOffIsTheBrowsersOwnLoad(t *testing.T) { listScenario(t, 2) }

// TestABarLinkWithNoPlayerViewIsLeftToTheBoostRouter pins backlog B1061's fix
// at the source, where node is not installed too: boot.js's link handler, on
// a page that holds no player view (an operator page, where route() renders
// nothing), returns before it prevents the click's default, and app.js's
// boost router takes a player link (a[data-route]) beside its nav, so the
// router swaps the target page in with its one history entry or, with boost
// off, the browser loads it.
func TestABarLinkWithNoPlayerViewIsLeftToTheBoostRouter(t *testing.T) {
	links := extractJSFunction(t, stripJSComments(readFile(t, "static/player/boot.js")), "wireLinks")
	yield := strings.Index(links, `if (!document.getElementById("player-view")) return;`)
	prevent := strings.Index(links, "e.preventDefault();")
	if yield < 0 || prevent < 0 || yield > prevent {
		t.Errorf("boot.js's link handler prevents a player link's default on a page with no player view (its yield at %d, its preventDefault at %d)", yield, prevent)
	}
	router := extractJSFunction(t, stripJSComments(readFile(t, "static/app.js")), "wireBoostRouter")
	if !strings.Contains(router, `e.target.closest("#primary-nav a, .subnav a, a[data-boost], a[data-route]")`) {
		t.Error("app.js's boost router does not take a player link (a[data-route]), which boot.js leaves it on a page with no player view")
	}
}

// TestTheFilterNarrowsTheListInPlace: three keystrokes make one request after
// the pause, with q; the same field keeps the focus and its value; q is
// written into the list's own entry; the count line, the rail and the words
// announced are the filtered first page's; Escape clears; a filter matching
// nothing says so, with Clear; a list opened on such a filter keeps its
// field; a genre's grid writes q alone into its URL; a redraw keeps the
// focus in the field; the playlists show the filtered collection; a source's
// banner leads out of the source with the filter kept; and a filter past the
// server's 256 bytes offers no Try again.
func TestTheFilterNarrowsTheListInPlace(t *testing.T) { listScenario(t, 16) }

// TestAFilterPauseWritesNothingAfterANavigation: a keystroke, then a row
// opened inside the pause: the album's URL and entry stay as the navigation
// left them, and no list is asked for.
func TestAFilterPauseWritesNothingAfterANavigation(t *testing.T) { listScenario(t, 2) }

// TestALateAnswerTouchesNoOperatorPage: through app.js's own boost router,
// an operator page replaces a list whose restore is held, and then a genre's
// albums whose name's lookup is held: neither answer, let go after, scrolls
// the operator page after its own scroll, nor retitles it.
func TestALateAnswerTouchesNoOperatorPage(t *testing.T) {
	listScenario(t, 5, boostScriptFile(t))
}

// TestAListWritesNoPlaceUntilALoadsRowsStand: a restore that fails leaves
// the entry's place as it was; its Try again, held at its second page, and a
// row of its first page opened keep that place; a retry that stands restores
// it, and a scroll after it records a new one; and a restore a jump
// superseded, left while the jump's rows are held, keeps its place.
func TestAListWritesNoPlaceUntilALoadsRowsStand(t *testing.T) { listScenario(t, 7) }

// TestAWholeCollectionRestoresFromItsFirstRowByItsRowsID: the playlists,
// 1,300 of them, come back to row 1,200 from their first row, asked for once,
// with no Back to the top; a place an earlier build re-based at 1,200 lands on
// its row and the next place starts at the first row; a playlist gone above
// the place's row is found by its id, and one whose row is gone lands at the
// index it was measured at; and Smart Mixes do the same.
func TestAWholeCollectionRestoresFromItsFirstRowByItsRowsID(t *testing.T) { listScenario(t, 8) }

// TestACrumbPushesWhereItsEntryNowHoldsAnotherURL: after Back, a filter
// that matches nothing (the list at its top, no write pending) and Forward,
// the album's crumb pushes; and so it does after a filter whose answer is
// still held when Forward comes the moment the URL moved.
func TestACrumbPushesWhereItsEntryNowHoldsAnotherURL(t *testing.T) { listScenario(t, 5) }

// TestACrumbReturnsToItsEntryAfterAReload: a reload on the album keeps what
// its crumb needs: the crumb goes back one entry, the list at its place,
// Forward reaching the album; and once the list's filter has moved its URL,
// Forward and a reload, the crumb pushes.
func TestACrumbReturnsToItsEntryAfterAReload(t *testing.T) { listScenario(t, 6) }

// TestNoCallbackOfAListAFilterReplacedActs: while a filter's rows are held,
// a letter of the rail drawn for the old q, the Try again of a restore that
// failed before it, a jump's Back to the top and the Clear of a filter that
// matched nothing ask for nothing (the Clear empties no field), and the
// filtered list stands from its first row, its count announced; a jump in
// that list puts M's first row first and shows its own Back to the top,
// which reaches the list's first row.
func TestNoCallbackOfAListAFilterReplacedActs(t *testing.T) { listScenario(t, 15) }

// TestAListLeftForAnAxisPageAsksNothingWhileItsNameIsHeld: a genre opened
// from the genres' rows, its name held, and the genres' list, still in the
// page, scrolled to its end; and a composer reached by Forward from a
// composers' list whose restore failed, its name held, and that list's Try
// again: neither list asks for anything, and each grid opens once its name
// comes; and the genres filtered to nothing, a genre reached by Forward, its
// name held, the focus on another control: the old Clear leaves the field's
// words and the focus where they were.
func TestAListLeftForAnAxisPageAsksNothingWhileItsNameIsHeld(t *testing.T) { listScenario(t, 11) }

// TestALateFailurePaintsOnlyThePageThatAsked: through app.js's own boost
// router, an album, an artist, a playlist, a smart mix, the smart mixes, the
// favorites, a folder, a key's tracks and a search, each one's request held
// and then answering 500: let go while the page is its route's, it shows the
// error; let go once an operator page has replaced the page, the page's view
// keeps the spinner it had and shows no error.
func TestALateFailurePaintsOnlyThePageThatAsked(t *testing.T) {
	listScenario(t, 18, boostScriptFile(t))
}

// TestAFailureOfASupersededRenderLeavesTheNewerResults: a search refined on
// its own history entry, the first one's request held where its abort
// reaches nothing and then answering 500 once the refined search's results
// stand: they stand still.
func TestAFailureOfASupersededRenderLeavesTheNewerResults(t *testing.T) { listScenario(t, 3) }

// TestAnAbortedBodyReadStaysAnAbort: api.js's getJSON over a 404 whose body
// is still being read when abortReads aborts its request rejects with an
// abort, and over a 404 whose body is no JSON, with no abort, with the
// status and the status's words.
func TestAnAbortedBodyReadStaysAnAbort(t *testing.T) { listScenario(t, 2) }

// TestAnAlbumLeftWhileItsSourceNamesAreHeldDoesNothingOnceTheyCome: through
// app.js's own boost router, an album whose one edition holds this library's
// rows and an upstream's, its heading drawn and its source names held while
// an operator page replaces it: the names, let go after, draw nothing on its
// page, subscribe nothing to the player, and leave another album's edition
// pick as it was.
func TestAnAlbumLeftWhileItsSourceNamesAreHeldDoesNothingOnceTheyCome(t *testing.T) {
	listScenario(t, 5, boostScriptFile(t))
}

// TestALateDetailAnswerRetitlesNoOperatorPage: through app.js's own boost
// router, an operator page replaces an album, an artist, a playlist, a smart
// mix and a key's tracks while each one's answer is held: let go after, none
// retitles or scrolls the operator page.
func TestALateDetailAnswerRetitlesNoOperatorPage(t *testing.T) {
	listScenario(t, 5, boostScriptFile(t))
}

// TestARestoredListKeepsItsRailAndItsKind: a window restored past the list's
// first row draws the rail its first page sends, of the kind it says: by
// Title a jump to M, an album, Back, then the restored rail's jump to Z; by
// Year the decades, from the 1990s to the 1960s; by Recently Added the
// periods, from 2025 to "?"; every albums request carrying the reader's tz.
func TestARestoredListKeepsItsRailAndItsKind(t *testing.T) { listScenario(t, 9) }

// TestARapidScrubAppendsOnlyTheLastJumpsRows: a scrub's jump to M, its first
// rows in and a frame holding the rest of its page, then its jump to Z
// before that frame runs: the list is Z's rows alone, in order.
func TestARapidScrubAppendsOnlyTheLastJumpsRows(t *testing.T) { listScenario(t, 2) }

// TestAHeldFingerReadsTheRailWhereItsJumpFoundIt: in a window 320px tall, its
// rail in seven columns that stand 87px lower while the list is shorter than
// the window, a finger down on M and, M's rows held, moved where it went
// down: the jump kept the list's height, so the move asks for nothing (not
// F, above M), the callout still says M, and once M's rows land and the
// finger lifts the list's height is its own again.
func TestAHeldFingerReadsTheRailWhereItsJumpFoundIt(t *testing.T) { listScenario(t, 3) }

// TestAHeldFingerKeepsTheJumpsHeightUntilItsLift: over sixty albums, Z's two a
// row shorter than the window, a finger down on Z keeps the jump's height once
// its rows land, the rail where the jump found it, so a move where it went
// down asks for nothing (not E); the lift lets the height go, and a lift before
// a letter's rows land leaves it until they do, when all of it goes, the rail
// back up; the pin aligns the rows to the list's start, and that goes with it.
// With Z's one row standing, the rail 87px lower, a finger down on E, whose
// rows are taller than the window, keeps the height fixed as they land, its
// overflow clipped, so the rail stays where the jump found it and a move where
// the finger went down asks for nothing (not Z); a key's jump to Z while a
// finger holds M keeps the height until that finger lifts; a filter's commit
// lets all of a landed jump's pin go, and keeps one whose rows are to come.
func TestAHeldFingerKeepsTheJumpsHeightUntilItsLift(t *testing.T) { listScenario(t, 12) }

// TestAScrubWritesItsPlaceOnceAtItsLift: a drag across every live letter,
// each one's rows in before the next move, writes no place until its lift,
// which writes Z's; a lift before Z's rows land writes nothing then and Z's
// place once they do; a key's jump and a mouse's write theirs as their rows
// land, and so do a key's jump and Back to the top made while a finger holds
// the rail, whose lift then writes nothing; and a lift once the list's route
// has moved on writes nothing.
func TestAScrubWritesItsPlaceOnceAtItsLift(t *testing.T) { listScenario(t, 8) }

// TestALiftCompletesTheJumpItsHoldCutShort: over a hundred albums in a window
// 320px tall with nothing below the list, a jump whose scroll the held height
// stopped short of the edge, a finger's or a key's while one holds, is
// completed at the lift, which writes its place, as the scroll writer does
// after it; a lift before the rows land, one after the reader has scrolled
// since, and one past a jump that reached the edge scroll nothing.
func TestALiftCompletesTheJumpItsHoldCutShort(t *testing.T) { listScenario(t, 6) }

// TestAFrameQueuedBeforeABoostAppendsNothing: through app.js's own boost
// router, a jump's frame holding the rest of its page and an operator page
// replacing the list before it runs: let go after, the frame appends nothing
// to the list its page left.
func TestAFrameQueuedBeforeABoostAppendsNothing(t *testing.T) {
	listScenario(t, 3, boostScriptFile(t))
}

// TestAnArtistsAlbumsFrameQueuedBeforeABoostAppendsNothing: through app.js's
// own boost router, an artist's 45 albums, the first 40 in and a frame holding
// the rest when an operator page replaces the artist's: let go after, the
// frame appends nothing to the grid its page left.
func TestAnArtistsAlbumsFrameQueuedBeforeABoostAppendsNothing(t *testing.T) {
	listScenario(t, 3, boostScriptFile(t))
}

// TestTheFavoritesFrameQueuedBeforeABoostAppendsNothing: the same for the
// favorites' 45 albums.
func TestTheFavoritesFrameQueuedBeforeABoostAppendsNothing(t *testing.T) {
	listScenario(t, 3, boostScriptFile(t))
}

// TestTheOldRailTakesNoScrubWhileAFiltersRowsAreHeld: a finger on the rail
// while a filter commits, its rows held: the commit ends the scrub at once,
// the callout hidden and the finger's capture released, the finger's next
// move asks for nothing, and a new finger on the old rail is not taken (no
// request, no callout, no capture); the filtered list then stands under a
// rail of its own.
func TestTheOldRailTakesNoScrubWhileAFiltersRowsAreHeld(t *testing.T) { listScenario(t, 6) }

// TestARestoreOfAnErasedPlaylistSaysWhy (backlog B749): Recently deleted says
// that a playlist stays there for 30 days, and a Restore pressed on a page
// drawn before the daily pass erased its playlist says so by name, in the
// bridge's sentence, on the page drawn after it and in the live region, also
// where the list then fails to load.
func TestARestoreOfAnErasedPlaylistSaysWhy(t *testing.T) { listScenario(t, 4) }

// TestARestoreAllSaysWhichPlaylistWasErased (backlog B749): Restore all over an
// erased playlist and one still there brings the second back and names the
// first, on a page with nothing left to list, the first to be read after it,
// and on no later one.
func TestARestoreAllSaysWhichPlaylistWasErased(t *testing.T) { listScenario(t, 4) }

// TestTwoRestoresAtOnceBothSayWhy (backlog B749): of two erased playlists whose
// Restore buttons are pressed one after the other, the page drawn after both
// names each, once.
func TestTwoRestoresAtOnceBothSayWhy(t *testing.T) { listScenario(t, 2) }

// TestANewCoverHasAnAddressOfItsOwn (backlog B1844): the own cover of a playlist
// and of a smart mix has its picture's version in the address the tile and the page
// draw and the queue takes from Play, and another picture uploaded from that page
// has another address, there and on the tile, so the browser asks for it.
func TestANewCoverHasAnAddressOfItsOwn(t *testing.T) { listScenario(t, 10) }
