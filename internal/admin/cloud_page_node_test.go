package admin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
	"github.com/acoseac/1-bit-bridge/internal/config"
)

// The page "1-bit Cloud" as somebody has it in a browser (backlog B2023): the pages and the
// scripts that this console serves, run whole under node over a scripted bridge
// (testdata/cloud_harness.mjs), one scenario for each test, by its name. A host without node
// skips them, and under CI they fail without it (barNode).

// cloudPagePart is what the harness is given of one request for a page.
type cloudPagePart struct {
	Text    string            `json:"text"`
	Headers map[string]string `json:"headers"`
}

// cloudHarnessPage is a whole page, and what golang.org/x/net/html makes of it.
type cloudHarnessPage struct {
	HTML string `json:"html"`
	Tree string `json:"tree"`
}

// cloudScenario runs the scenario that is named as the calling test, which makes at least
// that many checks. The last of them is of every text that the page showed in it: none says
// "plan", the word that the code has for a choice and what it comes to.
func cloudScenario(t *testing.T, checks int) {
	t.Helper()
	barNode(t) // before the work below, which a host without node does not need
	harnessScenario(t, "cloud_harness.mjs", checks, cloudHarnessInput(t))
}

// cloudHarnessInput writes down what a scenario is given: the pages and the scripts as the
// console serves them, and the shapes of the answers that the page reads.
func cloudHarnessInput(t *testing.T) string {
	t.Helper()
	srv, _, _ := newTestServer(t)
	srv.deps.CloudCopy = cloudcopy.WithoutLock()
	get := func(path string, part bool) cloudPagePart {
		r := loopbackRequest(http.MethodGet, path, testConsoleHost, nil)
		if part {
			r.Header.Set("X-Bridge-Partial", "1")
		}
		rr := serveTo(srv, r)
		if rr.Code != http.StatusOK {
			t.Fatalf("GET %s: %d", path, rr.Code)
		}
		got := cloudPagePart{Text: rr.Body.String(), Headers: map[string]string{}}
		for name := range rr.Header() {
			got.Headers[name] = rr.Header().Get(name)
		}
		return got
	}
	read := func(text string) cloudHarnessPage {
		doc, err := html.Parse(strings.NewReader(text))
		if err != nil {
			t.Fatal(err)
		}
		return cloudHarnessPage{HTML: text, Tree: domTree(t, doc)}
	}
	page := func(path string, folders ...string) cloudHarnessPage {
		var roots []string
		for _, name := range folders {
			roots = append(roots, filepath.Join(t.TempDir(), name))
		}
		srv.deps.Resolver.SetRoots(roots) // none of them is on the disk, which no page asks
		return read(get(path, false).Text)
	}
	// A move inside the console leads to this page and back.
	const other = "/upload"
	named := []string{`<img src=x onerror="document.title='taken'">`, "line one\nline two", "\u202Egnp.cilam\u202C", strings.Repeat("x", 1000), "&lt;b&gt; &amp;amp;"}
	pages := map[string]cloudHarnessPage{
		"two":      page("/cloud", "Music", "Archive"),
		"named":    page("/cloud", named...),
		"one":      page("/cloud", "Music"),
		"none":     page("/cloud"),
		"other":    page(other, "Music"),
		"settings": page("/settings", "Music"),
	}
	// With the line ends that a checkout on Windows gives the templates.
	pages["crlf"] = read(strings.ReplaceAll(strings.ReplaceAll(pages["two"].HTML, "\r\n", "\n"), "\n", "\r\n"))
	srv.deps.CloudCopy, srv.deps.CloudCopyShut = nil, config.CloudCopyOff
	pages["off"] = page("/cloud", "Music")
	srv.deps.CloudCopy, srv.deps.CloudCopyShut = cloudcopy.WithoutLock(), ""
	shapes := map[string]any{}
	for _, t := range []reflect.Type{
		reflect.TypeFor[cloudcopy.Status](), reflect.TypeFor[cloudcopy.PlanStatus](), reflect.TypeFor[cloudcopy.CopyStatus](),
		reflect.TypeFor[cloudcopy.PlanPage](), reflect.TypeFor[cloudcopy.CopyPage](),
		reflect.TypeFor[playerAlbumsResponse](), reflect.TypeFor[playerAlbumDetailResponse](),
		reflect.TypeFor[playerCollectionsResponse](), reflect.TypeFor[playerCollectionDetailResponse](),
	} {
		jsonShape(t, shapes)
	}
	raw, err := json.Marshal(map[string]any{
		"pages":     pages,
		"fragments": map[string]cloudPagePart{"/cloud": get("/cloud", true), "/settings": get("/settings", true), other: get(other, true)},
		"scripts":   map[string]string{"/static/app.js": get("/static/app.js", false).Text, "/static/cloud.js": get("/static/cloud.js", false).Text},
		"other":     other,
		"folders":   named,
		"shapes":    shapes,
		"groups": []string{cloudcopy.GroupToSend, cloudcopy.GroupThere, cloudcopy.GroupSameSize, cloudcopy.GroupOther, cloudcopy.GroupNotLooked,
			cloudcopy.GroupTwoHere, cloudcopy.GroupKind, cloudcopy.GroupName, cloudcopy.GroupTooLarge, cloudcopy.GroupUnreadable, cloudcopy.GroupEmpty,
			cloudcopy.GroupLink, cloudcopy.GroupNotOnDisk, cloudcopy.GroupElsewhere, cloudcopy.GroupUnknown},
		"outcomes": []cloudcopy.Outcome{cloudcopy.OutcomeCopied, cloudcopy.OutcomeReceived, cloudcopy.OutcomeSameSize, cloudcopy.OutcomeOther,
			cloudcopy.OutcomeChanged, cloudcopy.OutcomeGone, cloudcopy.OutcomeDamaged, cloudcopy.OutcomeRefused, cloudcopy.OutcomeFailed,
			cloudcopy.OutcomeUnreadable, cloudcopy.OutcomeUnknown},
	})
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "input.json")
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

// domTree writes a page down as the harness's own parser does (tree in
// testdata/console_tab.mjs): no white space between elements, and the attributes by their
// names.
func domTree(t *testing.T, n *html.Node) string {
	t.Helper()
	var b strings.Builder
	quoted := func(text string) {
		var q bytes.Buffer
		enc := json.NewEncoder(&q)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(text); err != nil {
			t.Fatal(err)
		}
		b.WriteString(strings.TrimSuffix(q.String(), "\n"))
	}
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode && strings.TrimSpace(n.Data) != "" {
			quoted(n.Data)
		}
		if n.Type == html.ElementNode {
			b.WriteString("<" + strings.ToLower(n.Data))
			attrs := slices.Clone(n.Attr)
			slices.SortFunc(attrs, func(x, y html.Attribute) int { return strings.Compare(strings.ToLower(x.Key), strings.ToLower(y.Key)) })
			for _, a := range attrs {
				b.WriteString(" " + strings.ToLower(a.Key) + "=")
				quoted(a.Val)
			}
			b.WriteString(">")
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
		if n.Type == html.ElementNode {
			b.WriteString("</>")
		}
	}
	walk(n)
	return b.String()
}

// jsonShape is how encoding/json writes a t: the kind of a JSON value, "time", a list with
// what its elements are, or the name of a struct, whose members it puts into shapes, each
// with whether an answer may leave it out.
func jsonShape(t reflect.Type, shapes map[string]any) any {
	switch t.Kind() {
	case reflect.Pointer:
		return jsonShape(t.Elem(), shapes)
	case reflect.Slice:
		return []any{jsonShape(t.Elem(), shapes)}
	case reflect.String:
		return "string"
	case reflect.Bool:
		return "boolean"
	case reflect.Struct:
		if t == reflect.TypeFor[time.Time]() {
			return "time"
		}
		if _, known := shapes[t.String()]; !known {
			members := map[string]any{}
			shapes[t.String()] = members // before its members, one of which can be of the same type
			jsonMembers(t, members, shapes)
		}
		return t.String()
	}
	return "number"
}

// jsonMembers puts t's members into members, those of a struct in it that has no name of its
// own among them.
func jsonMembers(t reflect.Type, members, shapes map[string]any) {
	for f := range t.Fields() {
		tag := f.Tag.Get("json")
		name, options, _ := strings.Cut(tag, ",")
		if f.Anonymous && tag == "" {
			jsonMembers(f.Type, members, shapes)
			continue
		}
		members[name] = map[string]any{"of": jsonShape(f.Type, shapes), "optional": strings.Contains(options, "omit")}
	}
}

// TestTheHarnessReadsAPageAsAParserDoes: the harness reads HTML with a small parser of its
// own, and it makes of this console's pages what golang.org/x/net/html does.
func TestTheHarnessReadsAPageAsAParserDoes(t *testing.T) { cloudScenario(t, 11) }

// TestTheCloudPageDrawsEveryStateOfTheSignIn, and the two after it: each state as a page
// that is just opened shows it, which is what one shows that has been open all the while,
// with the bridge's own words, the buttons that do something in it, and the pace at which
// the page asks again.
func TestTheCloudPageDrawsEveryStateOfTheSignIn(t *testing.T) { cloudScenario(t, 83) }

// TestAPhonesSignInOnTheCloudPage: whose it is, in each state of it, and never a code, one of
// the console's own that stood there before it included.
func TestAPhonesSignInOnTheCloudPage(t *testing.T) { cloudScenario(t, 79) }

// TestTheCloudPageDrawsEveryStateOfThePlan: what a plan takes in one line, by how much the
// room is short or that the library does not say, what is compared and not sent, what stays
// behind, and a start only where there is something to do.
func TestTheCloudPageDrawsEveryStateOfThePlan(t *testing.T) { cloudScenario(t, 128) }

// TestTheCloudPageDrawsEveryStateOfTheCopy: how far it is, by bytes, without the files that
// are only on their way; and at its end what became of each file.
func TestTheCloudPageDrawsEveryStateOfTheCopy(t *testing.T) { cloudScenario(t, 111) }

// TestHowMuchRoomIsMissing: as people read a size, and once: beside the figures before a copy,
// and between the bridge's words in one that is paused for it. No sentence of the bridge's has
// the number.
func TestHowMuchRoomIsMissing(t *testing.T) { cloudScenario(t, 13) }

// TestTheWholeWayOnTheCloudPage is the way from "Sign in" to the end of a copy, every line
// of the page at each step, and one request for each press.
func TestTheWholeWayOnTheCloudPage(t *testing.T) { cloudScenario(t, 25) }

// TestTheStartSendsThePlanThatIsDrawn: the press names the plan whose figures stand on the
// screen, also where another sign-in's plan has the same figures by then.
func TestTheStartSendsThePlanThatIsDrawn(t *testing.T) { cloudScenario(t, 13) }

// TestEachPressNamesWhatIsDrawn: Pause, Resume and the two that cancel send the name of the
// copy or the plan that stands on the screen, also where another window has begun the next one
// since, of the same plan too, and the time in that name as the bridge wrote it.
func TestEachPressNamesWhatIsDrawn(t *testing.T) { cloudScenario(t, 18) }

// TestAPlanThatChangedStartsNothing: between the drawing and the press a plan can end, lack
// the room, or give way to another. The page says so in one line and draws what is there.
func TestAPlanThatChangedStartsNothing(t *testing.T) { cloudScenario(t, 17) }

// TestTwoFastPressesSendOneRequest: whatever two presses are made of.
func TestTwoFastPressesSendOneRequest(t *testing.T) { cloudScenario(t, 66) }

// TestAPressWithoutAnAnswerIsFollowedByARead, and never by a second press.
func TestAPressWithoutAnAnswerIsFollowedByARead(t *testing.T) { cloudScenario(t, 27) }

// TestAPlanWhosePressGotNoAnswer shows once a look finds it, whatever state it is in by then.
// The first look can be too early: the page goes on looking, for two minutes, and presses for
// nothing again. What was there before, and a refusal, leave the choice open.
func TestAPlanWhosePressGotNoAnswer(t *testing.T) { cloudScenario(t, 36) }

// TestAListOfFilesNamesItsPlan: in its first request as in the next, and one of another plan
// is thrown away and how things stand read again.
func TestAListOfFilesNamesItsPlan(t *testing.T) { cloudScenario(t, 25) }

// TestAnOlderAnswerNeverReplacesANewerOne: a slow look after a press, two looks, one of an
// earlier choice, and the lists that one chooses from.
func TestAnOlderAnswerNeverReplacesANewerOne(t *testing.T) { cloudScenario(t, 13) }

// TestNamesOnTheCloudPageAreText: of files, folders, songs, a library, a phone, and the reasons
// that another server gives.
func TestNamesOnTheCloudPageAreText(t *testing.T) { cloudScenario(t, 34) }

// TestWhatTheCloudPageDoesNotKnow: states, groups and outcomes of a later release, members
// that an answer leaves out, figures at their ends, and a group of 200,000 files.
func TestWhatTheCloudPageDoesNotKnow(t *testing.T) { cloudScenario(t, 52) }

// TestWhatIsCalledAPlanStaysSo: the page's own words never say "plan", and a file, a folder, an
// album or a library can be called so, or the library have it in a reason.
func TestWhatIsCalledAPlanStaysSo(t *testing.T) { cloudScenario(t, 9) }

// TestChoosingOnTheCloudPage: ticks that outlive a search, and albums in parts.
func TestChoosingOnTheCloudPage(t *testing.T) { cloudScenario(t, 22) }

// TestTheLibraryFoldersOnTheCloudPage, of which one alone needs no list. Where none of them is
// unticked the press is for everything and names none, since the bridge knows which there are
// by then; where one is, it names the others.
func TestTheLibraryFoldersOnTheCloudPage(t *testing.T) { cloudScenario(t, 14) }

// TestTheListsToChooseFrom: what a row says, the next part, one that a scan has moved or that
// could not be read, and a search in the middle of it.
func TestTheListsToChooseFrom(t *testing.T) { cloudScenario(t, 27) }

// TestAnAddressThatNamesAnAlbum, or a playlist: it is chosen at the start, wherever it
// stands in the list, and one that is not there is said.
func TestAnAddressThatNamesAnAlbum(t *testing.T) { cloudScenario(t, 24) }

// TestTheCloudPageAsksAgainByItself: at its two paces where something changes by itself, not
// at rest and not while nobody sees the page.
func TestTheCloudPageAsksAgainByItself(t *testing.T) { cloudScenario(t, 19) }

// TestTheCloudPageAsksWhetherThePermissionStands: once as it is opened and once each time that
// it is shown again, by a bridge that is signed in and no other. Only its end changes what the
// page shows, also where that is heard beside a press.
func TestTheCloudPageAsksWhetherThePermissionStands(t *testing.T) { cloudScenario(t, 29) }

// TestTheCloudPageFollowsAQuestionThatIsOut: where the bridge answers that question before it
// knows, the page reads how things stand, slowly, until the bridge does, and shows an end that
// comes late without anybody touching the page.
func TestTheCloudPageFollowsAQuestionThatIsOut(t *testing.T) { cloudScenario(t, 25) }

// TestLeavingTheCloudPageAndComingBack by the console's own links, which load no page anew:
// one clock and one set of listeners, and nothing drawn into the other page.
func TestLeavingTheCloudPageAndComingBack(t *testing.T) { cloudScenario(t, 24) }

// TestAnAddressThatNamesAPlaceInTheSettings goes to that place, the focus with it, as one comes
// back to it in the console too, and every other address begins at the top of its page. The row
// with the button for a restart, to which the page of the upstream servers sends somebody, stays
// in the window while what stands above it still comes in.
func TestAnAddressThatNamesAPlaceInTheSettings(t *testing.T) { cloudScenario(t, 20) }

// TestACopyThatIsBeingPaused: a pause is done once the bridge says so, and can be taken back
// until then; and what asks first, and in which words.
func TestACopyThatIsBeingPaused(t *testing.T) { cloudScenario(t, 22) }

// TestTheCloudPageWithoutItsBridge: one line says that it doesn't answer, what was drawn
// stays and can't be pressed, and the page tries again.
func TestTheCloudPageWithoutItsBridge(t *testing.T) { cloudScenario(t, 21) }

// TestTheCloudPageOnceTheSessionOrTheSwitchIsGone: nothing is shown and nothing asked any
// more, and the page says why.
func TestTheCloudPageOnceTheSessionOrTheSwitchIsGone(t *testing.T) { cloudScenario(t, 45) }

// TestEveryRefusalOfAPressIsSaid in the bridge's words, beside the button, and followed by a
// look at how things stand.
func TestEveryRefusalOfAPressIsSaid(t *testing.T) { cloudScenario(t, 166) }

// TestTheFocusOnTheCloudPage: a repaint takes it from nobody, and what goes away hands it to
// the heading of what comes next.
func TestTheFocusOnTheCloudPage(t *testing.T) { cloudScenario(t, 27) }

// TestWhatTheCloudPageReadsAloud: every change of a state once, and never a count.
func TestWhatTheCloudPageReadsAloud(t *testing.T) { cloudScenario(t, 29) }
