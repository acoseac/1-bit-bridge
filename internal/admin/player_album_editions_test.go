package admin

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/dupes"
)

// An album's editions (B1023): the album page draws an album whose folders
// hold the same songs one edition at a time, each a folder by the catalog's
// own disc-folder fold. The bar's harness runs the page under node
// (TestAnAlbumsEditionsAreItsFoldersOneShownAtATime and the cases beside
// it); these two hold the console's fold to the catalog's and the picker to
// a finger, on every host.

// discFolderCase is one row of testdata/disc-folder-fold-cases.json: a
// library path, the name of the folder its album is by the catalog's fold,
// and the disc it resolves to untagged. The bar's harness reads the same
// table through the console's fold (TestADiscFolderBelongsToItsEdition).
type discFolderCase struct {
	Path  string `json:"path"`
	Album string `json:"album"`
	Disc  int    `json:"disc"`
}

// TestTheConsoleFoldsDiscFoldersAsTheCatalogDoes holds the table the
// console's fold is checked by to the catalog's own answer: each path,
// untagged, resolves to that disc and to an album named for that folder, so
// the console's port and dupes' mirror of the client read every case alike.
func TestTheConsoleFoldsDiscFoldersAsTheCatalogDoes(t *testing.T) {
	var cases []discFolderCase
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join("testdata", "disc-folder-fold-cases.json"))), &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) < 10 {
		t.Fatalf("only %d cases read: the table has stopped checking anything", len(cases))
	}
	folds := 0
	for _, c := range cases {
		res := dupes.Resolve(dupes.Row{Path: c.Path})
		if res.Disc != c.Disc || res.Album != c.Album {
			t.Errorf("%s: the catalog resolves disc %d of %q, the table says disc %d of %q", c.Path, res.Disc, res.Album, c.Disc, c.Album)
		}
		if parts := strings.Split(c.Path, "/"); len(parts) > 1 && c.Album != parts[len(parts)-2] {
			folds++
		}
	}
	if folds == 0 || folds == len(cases) {
		t.Errorf("%d of %d cases fold: the table must hold folders that fold and folders that do not", folds, len(cases))
	}
}

// TestTheEditionPickerTakesAFinger pins at the source that an album's editions
// are one enclosure of separate targets (CON025): each option a button of its
// own inside one box that draws the enclosure's border (.edition-options),
// the group's word outside it, the options 8px apart wherever they stand, a
// row's or a wrapped one's, and each at least 44px square wherever any
// pointer is coarse, as the album's own controls are
// (TestAnAlbumsControlsTakeAFingerOnATouchScreen); until CON025 they were 4px
// apart, under a (pointer: coarse) floor a touch laptop reads as false.
func TestTheEditionPickerTakesAFinger(t *testing.T) {
	touch := mediaRulesOf(t, "static/player.css", "(any-pointer: coarse)")
	if !anyRule(touch, ".edition-btn", "min-width", "44px") || !anyRule(touch, ".edition-btn", "min-height", "44px") {
		t.Error("wherever any pointer is coarse the edition picker's options are not at least 44px square")
	}
	css := cssCommentRe.ReplaceAllString(readFile(t, "static/player.css"), "")
	for _, b := range cssMediaBlocks(css, "") {
		css = strings.Replace(css, b, "", 1)
	}
	rules := touchRulesOf(css)
	if !anyRule(rules, ".edition-options", "display", "flex") || !anyRule(rules, ".edition-options", "flex-wrap", "wrap") ||
		!anyRule(rules, ".edition-options", "gap", "var(--space-2)") {
		t.Error("the editions are not 8px apart in one wrapping enclosure, a row's and a wrapped one's")
	}
	border := false
	for _, r := range rules {
		if r.selects(".edition-options") && r.sets("border") {
			border = true
		}
	}
	if !border {
		t.Error("the editions' enclosure draws no border: the options read as loose buttons, not one control")
	}
	picker := extractJSFunction(t, stripJSComments(readFile(t, "static/player/views.js")), "editionPicker")
	if !strings.Contains(picker, `el("div", { class: "edition-options" })`) || !strings.Contains(picker, "options.appendChild(ed.button)") {
		t.Error("the picker's options are not each a button of their own inside one enclosure")
	}
}
