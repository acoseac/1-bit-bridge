package admin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// An interrupted or failed upload is carried on from the upload page (backlog
// B1848): the page says to choose the same files again, and choosing them has
// to work, while any other choice starts over. The cases run the shipped page
// under node through ownershipRun's rig, whose steps carryOnSteps adds to.
const (
	// carryOnLoosePath is a file the file picker gives: a name and no folder,
	// so it lands at the library's root.
	carryOnLoosePath = "loose.flac"
	// carryOnCoverPath is a file the bridge does not take, beside OLD in its
	// folder.
	carryOnCoverPath = "New Album/cover.png"
	carryOnCover     = "png:0123"
	// carryOnCoverEdited is that file changed in place, its size and its
	// modified time kept.
	carryOnCoverEdited = "PNG:0123"
	// carryOnKnownPath is a track the library holds already at another path,
	// the one newOwnershipRig indexes: the same name and the same size.
	carryOnKnownPath = "New Album/CD2/01.flac"
	carryOnKnown     = "not a real flac"
)

// carryOnInput is what carryOnSteps' cases read of input.carryOn.
var carryOnInput = map[string]any{
	"loosePath": carryOnLoosePath,
	"coverPath": carryOnCoverPath, "cover": carryOnCover, "coverEdited": carryOnCoverEdited,
	"knownPath": carryOnKnownPath, "known": carryOnKnown,
}

// carryOnSteps is this file's cases, added to ownershipRun's own.
const carryOnSteps = `
const looseFile = () => new File([input.old], input.carryOn.loosePath, { lastModified: input.lastModified });
const newFile = () => fileAt(input.path, input.new);
const otherFile = () => fileAt(input.otherPath, input.other);
const coverFile = () => fileAt(input.carryOn.coverPath, input.carryOn.cover);
const editedCover = () => fileAt(input.carryOn.coverPath, input.carryOn.coverEdited);
const knownFile = () => fileAt(input.carryOn.knownPath, input.carryOn.known);
const tickOverwrite = () => {
  el("upload-overwrite").checked = true;
};
// sameChoiceAgain uploads what files answers, chosen with the picker named, and
// stops it while its second chunk is out; then the same files are chosen again
// with the same picker, and Upload pressed.
const sameChoiceAgain = async (picker, files) => {
  newPage();
  await ready();
  await settle(pick(files(), picker), "the pick");
  const run = click("upload-start");
  await reached("put");
  await settle(click("upload-abort"), "Stop");
  await release("put");
  await settle(run, "the upload");
  out.shown.stopped = shown();
  const again = pick(files(), picker);
  out.took.again = again !== null;
  await settle(again, "the same choice again");
  out.shown.chosen = shown();
  const upload = click("upload-start");
  out.took.upload = upload !== null;
  await settle(upload, "the upload of the same choice");
  out.shown.final = shown();
};
// freshPage is the browser loading the page anew: nothing the page held is
// left, and the new one reads its list of interrupted uploads.
const freshPage = async () => {
  page.nav.abort();
  uploadState = null;
  resumableSessions = [];
  Object.assign(resumableReads, { generation: 0, asked: 0, askedIn: 0, believed: 0 });
  resumableDiscarding.clear();
  newPage();
  await ready();
};
// uploadOf chooses files on the page shown and uploads them.
const uploadOf = async (files) => {
  await settle(pick(files), "the pick");
  await settle(click("upload-start"), "the upload");
};
// interruptedThen uploads first, which carryOnInterrupted stops at its second
// chunk; then, on a fresh page, chooses then, runs before, and uploads it, the
// page read while the first chunk of that upload is held.
const interruptedThen = async (first, then, before = () => {}) => {
  newPage();
  await ready();
  await uploadOf(first);
  await freshPage();
  await settle(pick(then), "the pick on the fresh page");
  before();
  const run = click("upload-start");
  await reached("then-put");
  out.shown.under = shown();
  await release("then-put");
  await settle(run, "the upload on the fresh page");
  out.shown.final = shown();
};
// refusedThenAgain uploads files, a known track beside a new one, which the
// case's rule refuses with the review still up, runs between, and presses
// Upload again.
const refusedThenAgain = async (between = () => {}, files = [knownFile(), oldFile()]) => {
  newPage();
  await ready();
  await uploadOf(files);
  out.shown.refused = shown();
  await between();
  const again = click("upload-start");
  out.took.again = again !== null;
  await settle(again, "Upload pressed again");
  out.shown.final = shown();
};
const uploadOnce = async (files) => {
  newPage();
  await ready();
  await uploadOf(files);
  out.shown.final = shown();
};
const oldAlone = () => [oldFile()];
// biggerTwin and smallerTwin are OLD and, at its path, a second file with other
// bytes, longer than OLD or shorter.
const biggerTwin = () => [oldFile(), fileAt(input.path, input.new + input.other)];
const smallerTwin = () => [oldFile(), fileAt(input.path, input.other)];
// cutShortFile is OLD, of which nothing past its second chunk is left to read
// once it is chosen.
const cutShortFile = () => {
  const f = oldFile();
  const sliceOf = f.slice.bind(f);
  f.slice = (from, to) => (from < 16 ? sliceOf(from, to) : new Blob([]));
  return f;
};
// failedThen uploads what files answers, which the case's rule fails, reads the
// page at once, and, where read, once the failure's own read of the list has
// answered; then runs then.
const failedThen = (read, then, files = oldAlone) => async () => {
  newPage();
  await ready();
  const answered = answerParsed("GET /api/upload/sessions", 2);
  await uploadOf(files());
  out.shown.failed = shown();
  if (read && listReadsMade() === 2) {
    await settle(answered, "the failure's read of the list");
    out.shown.read = shown();
  }
  await then();
};
const tryAgain = async () => {
  const retry = click("upload-retry-button");
  out.took.retry = retry !== null;
  await settle(retry, "Try again");
  out.shown.final = shown();
};
const sameFilesAgain = async (files = oldAlone) => {
  await uploadOf(files());
  out.shown.final = shown();
};
const twoFiles = () => [oldFile(), otherFile()];
// goneElsewhere deletes the session of the page's upload as another tab would.
const goneElsewhere = () => rigCall("/__test/abandon?sid=" + encodeURIComponent(uploadState.session.id), "POST");
// lostPage starts a request the case's rule holds, has leave take the page from
// the run that made it, and lets the request go.
const lostPage = async (start, leave) => {
  const run = start();
  if (run === null) throw new Error("the page offered no control to press");
  await reached("held");
  await leave();
  out.shown.before = shown();
  await release("held");
  await settle(run, "the run that lost the page");
  out.shown.final = shown();
};
const navigated = async () => {
  navigate();
  await ready();
};
const uploadThatLosesThePage = (leave) => async () => {
  newPage();
  await ready();
  await settle(pick([oldFile()]), "the pick");
  await lostPage(() => click("upload-start"), leave);
};
Object.assign(steps, {
  "same-folder-again": () => sameChoiceAgain("upload-folder", () => [oldFile()]),
  "same-files-again": () => sameChoiceAgain("upload-files", () => [looseFile()]),
  "cover-again": () => interruptedThen([oldFile(), coverFile()], [coverFile(), oldFile()]),
  "known-again": () => interruptedThen([knownFile(), oldFile()], [knownFile(), oldFile()]),
  "file-added": () => interruptedThen([oldFile(), coverFile()], [oldFile(), coverFile(), otherFile()]),
  "file-removed": () => interruptedThen([oldFile(), coverFile()], [oldFile()]),
  "cover-edited": () => interruptedThen([oldFile(), coverFile()], [oldFile(), editedCover()]),
  "overwrite-changed": () => interruptedThen([oldFile(), coverFile()], [oldFile(), coverFile()], tickOverwrite),
  "twins-swapped": () => interruptedThen([oldFile(), newFile()], [newFile(), oldFile()]),
  "twin-alone": () => interruptedThen([oldFile(), newFile()], [oldFile()]),
  "bigger-twin": () => uploadOnce(biggerTwin()),
  "bigger-twin-try-again": failedThen(false, tryAgain, biggerTwin),
  "smaller-twin": () => uploadOnce(smallerTwin()),
  "smaller-twin-try-again": failedThen(false, tryAgain, smallerTwin),
  "cut-short": () => uploadOnce([cutShortFile()]),
  // A Cancel while the first create's answer is out leaves its session with
  // nothing staged; the same files are then chosen on a fresh page.
  "nothing-staged": async () => {
    newPage();
    await ready();
    await settle(pick([knownFile(), oldFile()]), "the pick");
    const run = click("upload-start");
    await reached("created");
    await settle(click("upload-cancel"), "Cancel");
    await release("created");
    await settle(run, "the cancelled upload");
    await freshPage();
    out.shown.loaded = shown();
    await uploadOf([knownFile(), oldFile()]);
    out.shown.final = shown();
  },
  "second-create-refused": () => refusedThenAgain(),
  "second-create-refused-overwrite": () => refusedThenAgain(tickOverwrite),
  "known-and-cover": () => uploadOnce([knownFile(), coverFile()]),
  "known-alone": () => uploadOnce([knownFile()]),
  "failed-try-again": failedThen(false, tryAgain),
  "failed-same-files": failedThen(false, sameFilesAgain),
  "failed-read-try-again": failedThen(true, tryAgain),
  "failed-read-same-files": failedThen(true, sameFilesAgain),
  "two-files-try-again": failedThen(true, tryAgain, twoFiles),
  "two-files-same-files": failedThen(true, () => sameFilesAgain(twoFiles), twoFiles),
  "gone-try-again": failedThen(true, async () => {
    await goneElsewhere();
    await tryAgain();
  }),
  "gone-try-again-stopped": failedThen(true, async () => {
    await goneElsewhere();
    const run = click("upload-retry-button");
    await reached("read");
    await settle(click("upload-abort"), "Stop");
    await release("read");
    await settle(run, "the stopped Try again");
    out.shown.final = shown();
  }),
  "gone-same-files": failedThen(true, async () => {
    await goneElsewhere();
    await sameFilesAgain();
  }),
  "first-of-two-gone": async () => {
    newPage();
    await ready();
    await rigCall("/__test/abandon?sid=" + encodeURIComponent(resumableSessions[0].id), "POST");
    await settle(pick([oldFile()]), "the pick");
    const run = click("upload-start");
    await reached("put");
    out.shown.under = shown();
    await release("put");
    await settle(run, "the upload");
    out.shown.final = shown();
  },
  "gone-while-sending": async () => {
    newPage();
    await ready();
    await settle(pick([oldFile()]), "the pick");
    const run = click("upload-start");
    await reached("put");
    await goneElsewhere();
    await release("put");
    await settle(run, "the upload");
    out.shown.final = shown();
  },
  "lost-indexed": failedThen(true, async () => {
    await rigCall("/__test/indexed?path=" + encodeURIComponent(input.path), "POST");
    await sameFilesAgain();
  }),
  "failure-after-navigation": uploadThatLosesThePage(navigated),
  "failure-after-cancel": uploadThatLosesThePage(() => settle(click("upload-cancel"), "Cancel")),
  "gone-after-navigation": failedThen(true, async () => {
    await goneElsewhere();
    await lostPage(() => click("upload-retry-button"), navigated);
  }),
  // The volume goes; the page's first read of its list, answered before the
  // session was made, is delivered then; and the volume comes back.
  "away-same-files": async () => {
    const first = answerParsed("GET /api/upload/sessions", 1);
    newPage();
    await reached("load-list");
    await uploadOf([oldFile()]);
    await release("load-list");
    await settle(first, "the page's first read of its list");
    out.shown.failed = shown();
    await back();
    await sameFilesAgain();
  },
  "away-upload-again": () => refusedThenAgain(back, [oldFile()]),
});
`

// TestTheSameChoiceAgainIsTakenByBothPickers: an upload is stopped, and the
// same files are chosen again with the same button, as the page says to. The
// page takes them, and Upload carries the one session on from where it
// stopped. A file input that still holds its last choice sends no change for
// the same one (WebKit sends cancel), so nothing on the page moved: its review,
// with Upload in it, was hidden by then.
func TestTheSameChoiceAgainIsTakenByBothPickers(t *testing.T) {
	script, node := ownershipScript(t)
	for _, tc := range []struct{ name, script, path string }{
		{"the folder picker", "same-folder-again", ownershipPath},
		{"the file picker", "same-files-again", carryOnLoosePath},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newOwnershipRig(t, ownershipRule{Kind: "put", Nth: 2, Hold: "put"})
			got := runOwnershipCase(t, rig, script, node, tc.script)
			if !got.Took["again"] || !got.Shown["chosen"].ReviewShown {
				t.Errorf("the same choice again moved nothing on the page: the input still held it, so it sent no change; the page shows %+v", got.Shown["chosen"])
			}
			if !got.Took["upload"] {
				t.Error("there was no Upload to press for the same choice")
			}
			made := rig.sessionsMade()
			if len(made) != 1 {
				t.Fatalf("the page made the sessions %v, want one: the stopped upload is carried on", made)
			}
			rig.requirePuts(t, made[0], ownershipOld, []ownershipPut{{0, http.StatusOK}, {8, http.StatusOK}, {16, http.StatusOK}, {24, http.StatusOK}})
			rig.requireFile(t, tc.path, ownershipOld)
			requireAdded(t, "in the end", got.Shown["final"], "1 added")
		})
	}
}

// pickerFilesRe is a read of either picker's own files.
var pickerFilesRe = regexp.MustCompile(`(?:filesInput|folderInput)\??\.files|getElementById\("upload-(?:files|folder)"\)\??\.files`)

// TestThePickersForgetTheirFilesOnceCopied pins the shape that does it,
// without node: both pickers' change handlers copy the files, clear the input,
// and only then stage the copy, and nothing else in the page reads an input's
// files, which are gone by then.
func TestThePickersForgetTheirFilesOnceCopied(t *testing.T) {
	src := readConsoleJS(t, "static/app.js")
	wire := uploadJSFunction(t, src, "wireUpload")
	for _, input := range []string{"filesInput", "folderInput"} {
		if want := input + `?.addEventListener("change", () => stageFromInput(` + input + `));`; !strings.Contains(wire, want) {
			t.Errorf("wireUpload has no %s: that picker stages its files with its input still holding them, and the same choice again sends no change", want)
		}
	}
	stage := uploadJSFunction(t, src, "stageFromInput")
	at := 0
	for _, want := range []string{"const picked = collectFromInput(input);", `input.value = "";`, "stageFiles(picked);"} {
		i := strings.Index(stage[at:], want)
		if i < 0 {
			t.Errorf("stageFromInput does not copy the files, clear the input and then stage the copy, in that order: no %s\n%s", want, stage)
			break
		}
		at += i + len(want)
	}
	code := stripJSComments(src)
	if n := strings.Count(code, "input.files"); n != 1 || !strings.Contains(uploadJSFunction(t, src, "collectFromInput"), "input.files") {
		t.Errorf("app.js reads an input's files in %d places, want collectFromInput alone", n)
	}
	if found := pickerFilesRe.FindString(code); found != "" {
		t.Errorf("app.js reads a picker's files itself (%s), after its input may have been cleared", found)
	}
}

// carryOnFailure answers a request with a failure of the server's own, never
// serving it.
func carryOnFailure(kind string, nth int) ownershipRule {
	return ownershipRule{Kind: kind, Nth: nth, Answer: http.StatusInternalServerError,
		AnswerBody: `{"error":"test_failure","message":"a failure the test made"}`}
}

// carryOnInterrupted stops the first upload at its second chunk, and holds the
// first chunk of the next.
var carryOnInterrupted = []ownershipRule{carryOnFailure("put", 2), {Kind: "put", Nth: 3, Hold: "then-put"}}

// carryOnEveryChunk is OLD's four chunks, or NEW's, sent once each.
var carryOnEveryChunk = []ownershipPut{{0, 200}, {8, 200}, {16, 200}, {24, 200}}

// carryOnMark is the pick the page sends for a choice of files, path to bytes:
// the SHA-256 of what sessionKey makes of every one of them.
func carryOnMark(files map[string]string) string {
	hash := func(s string) string {
		sum := sha256.Sum256([]byte(s))
		return hex.EncodeToString(sum[:])
	}
	var parts []string
	for path, body := range files {
		parts = append(parts, fmt.Sprintf("%s\x00%d\x00%d\x00%s%s", path, len(body), ownershipModified, hash(body), hash(body)))
	}
	slices.Sort(parts)
	return hash(strings.Join(parts, "\x01"))
}

// carryOnDeclared is what a create the page sent declared: its pick, nil where
// it sent none, and its files' paths.
func carryOnDeclared(t *testing.T, create ownershipReq) (pick any, paths []string) {
	t.Helper()
	var body struct {
		Pick  any
		Files []struct{ Path string }
	}
	if err := json.Unmarshal(create.Body, &body); err != nil {
		t.Fatalf("the create sent %s: %v", create.Body, err)
	}
	for _, f := range body.Files {
		paths = append(paths, f.Path)
	}
	return body.Pick, paths
}

// TestAFolderWithFilesTheBridgeLeavesOutIsCarriedOn: an upload of a folder that
// holds a file the bridge does not take, or a track the library has already, is
// interrupted after its first chunk, and the same folder is chosen again on a
// fresh page. Its session is carried on from its offset, the page saying that
// one of the files was left out, and that file is never sent. Every create
// carries the mark of the whole folder, the second one, which declares what the
// pre-flight left, among them.
func TestAFolderWithFilesTheBridgeLeavesOutIsCarriedOn(t *testing.T) {
	script, node := ownershipScript(t)
	const resumed = "Continuing the interrupted upload from 8 B. 1 of the files you chose was left out when it began, " +
		"because the bridge does not take them or already had them."
	for _, tc := range []struct {
		name, script, leftOut, body string
		made                        int
	}{
		{"a file the bridge does not take", "cover-again", carryOnCoverPath, carryOnCover, 1},
		// The pre-flight deletes the first session and makes a second.
		{"a track the library has already", "known-again", carryOnKnownPath, carryOnKnown, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newOwnershipRig(t, carryOnInterrupted...)
			got := runOwnershipCase(t, rig, script, node, tc.script)
			mark := carryOnMark(map[string]string{ownershipPath: ownershipOld, tc.leftOut: tc.body})
			for i, create := range rig.of("create", "") {
				if pick, _ := carryOnDeclared(t, create); pick != mark {
					t.Errorf("create %d sent the pick %v, want %s, the mark of the whole folder", i+1, pick, mark)
				}
			}
			made := rig.sessionsMade()
			if len(made) != tc.made {
				t.Errorf("the page made %d sessions, want the first upload's %d: the same folder chosen again carries its session on", len(made), tc.made)
			}
			if len(made) < tc.made {
				t.FailNow()
			}
			sid := made[tc.made-1]
			rig.requirePuts(t, sid, ownershipOld, []ownershipPut{{0, 200}, {8, 500}, {8, 200}, {16, 200}, {24, 200}})
			if all, own := len(rig.of("put", "")), len(rig.of("put", sid)); all != own {
				t.Errorf("the page sent %d chunks to other sessions than the interrupted one", all-own)
			}
			if under := got.Shown["under"]; under.Result != resumed || under.Error != "" {
				t.Errorf("as the folder is carried on the page says %q (error %q), want %q", under.Result, under.Error, resumed)
			}
			requireAdded(t, "in the end", got.Shown["final"], "1 added")
			rig.requireFile(t, ownershipPath, ownershipOld)
			rig.requireFile(t, tc.leftOut, "")
		})
	}
}

// TestAChangedChoiceStartsOver: after an upload interrupted at its second
// chunk, a choice that is not the same one in every file, one the bridge leaves
// out included, or in "Replace files that already exist", never takes its
// session: what is staged is of the choice it was made from. Nor does a choice
// with two files at one path, or one of the two alone: the session is of the
// first of them, and no picker promises which of the two it lists first.
func TestAChangedChoiceStartsOver(t *testing.T) {
	script, node := ownershipScript(t)
	const startingOver = "Starting over rather than resuming"
	skipped := []string{"1 file was skipped:", carryOnCoverPath}
	for _, tc := range []struct {
		name, script string
		first, then  string   // the bytes each upload sends for OLD's path
		says         []string // what the page's error says as the second runs
		added        string
		unmarked     bool // the first create sends no pick
	}{
		{"a file added to the folder", "file-added", ownershipOld, ownershipOld, skipped, "2 added", false},
		{"a file taken out of it", "file-removed", ownershipOld, ownershipOld, nil, "1 added", false},
		{"a file the bridge leaves out changed in place", "cover-edited", ownershipOld, ownershipOld, skipped, "1 added", false},
		{"the overwrite box ticked", "overwrite-changed", ownershipOld, ownershipOld, append([]string{startingOver}, skipped...), "1 added", false},
		{"two files at one path, in the other order", "twins-swapped", ownershipOld, ownershipNew, []string{"declared twice"}, "1 added", true},
		{"the first of two files at one path, alone", "twin-alone", ownershipOld, ownershipOld, nil, "1 added", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newOwnershipRig(t, carryOnInterrupted...)
			got := runOwnershipCase(t, rig, script, node, tc.script)
			if pick, _ := carryOnDeclared(t, rig.of("create", "")[0]); (pick == nil) != tc.unmarked {
				t.Errorf("the first create sent the pick %v, want one: %v", pick, !tc.unmarked)
			}
			made := rig.sessionsMade()
			rig.requirePuts(t, made[0], tc.first, []ownershipPut{{0, 200}, {8, 500}})
			rig.requireFile(t, ownershipPath, tc.then)
			under, final := got.Shown["under"], got.Shown["final"]
			for _, want := range tc.says {
				if !strings.Contains(under.Error, want) {
					t.Errorf("as the second upload runs the page's error says %q, want %q in it", under.Error, want)
				}
			}
			if (tc.says == nil && under.Error != "") || strings.Contains(under.Error, startingOver) != slices.Contains(tc.says, startingOver) {
				t.Errorf("as the second upload runs the page's error says %q, want %q alone", under.Error, tc.says)
			}
			if !strings.Contains(final.Result, tc.added) || final.RetryShown {
				t.Errorf("in the end the page shows %+v, want %q", final, tc.added)
			}
			if len(made) != 2 {
				t.Fatalf("the page made the sessions %q, want two: another choice starts over", made)
			}
			rig.requireFilePuts(t, made[1], rig.fileIDOf(made[1], ownershipPath), tc.then, carryOnEveryChunk)
			rig.requireListed(t, made[0])
		})
	}
}

// TestOfTwoFilesAtOnePathTheFirstIsSent: two files are chosen at one path, as
// two files of one name dropped from two folders are, the second longer than
// the first or shorter. The bridge records the first and says that the path was
// declared twice, and the first is what the page sends it, in a new upload and
// after Try again. The second's bytes, sent under the first one's name and size,
// landed cut short where it was longer, and never came to an end where it was
// shorter.
func TestOfTwoFilesAtOnePathTheFirstIsSent(t *testing.T) {
	script, node := ownershipScript(t)
	for _, second := range []struct{ name, script string }{
		{"the second longer", "bigger-twin"},
		{"the second shorter", "smaller-twin"},
	} {
		for _, sent := range []struct {
			name, script string
			rules        []ownershipRule
			puts         []ownershipPut
			error        string // what the page's error says in the end
		}{
			{"a new upload", "", nil, carryOnEveryChunk, "declared twice"},
			{"after Try again", "-try-again", []ownershipRule{carryOnFailure("put", 2)},
				[]ownershipPut{{0, 200}, {8, 500}, {8, 200}, {16, 200}, {24, 200}}, "declared twice"},
		} {
			t.Run(second.name+"/"+sent.name, func(t *testing.T) {
				rig := newOwnershipRig(t, sent.rules...)
				got := runOwnershipCase(t, rig, script, node, second.script+sent.script)
				rig.requireFile(t, ownershipPath, ownershipOld)
				final := got.Shown["final"]
				if !strings.Contains(final.Result, "1 added") || final.RetryShown {
					t.Errorf("in the end the page shows %+v, want 1 added", final)
				}
				if !strings.Contains(final.Error, sent.error) {
					t.Errorf("in the end the page's error says %q, want %q", final.Error, sent.error)
				}
				made := rig.sessionsMade()
				if len(made) != 1 {
					t.Fatalf("the page made the sessions %q, want one", made)
				}
				rig.requirePuts(t, made[0], ownershipOld, sent.puts)
			})
		}
	}
}

// TestAFileCutShortSinceItWasChosenEndsTheUpload: a file loses its second half
// between the choice and its last chunks. The page says so and offers Try again.
// It sent an empty chunk for good, since the console answers one with the
// offset it already had.
func TestAFileCutShortSinceItWasChosenEndsTheUpload(t *testing.T) {
	script, node := ownershipScript(t)
	rig := newOwnershipRig(t)
	got := runOwnershipCase(t, rig, script, node, "cut-short")
	final := got.Shown["final"]
	if !strings.Contains(final.Error, "is shorter than it was when you chose it") || !final.RetryShown {
		t.Errorf("in the end the page shows %+v, want the shorter file named and Try again offered", final)
	}
	made := rig.sessionsMade()
	if len(made) != 1 {
		t.Fatalf("the page made the sessions %q, want one", made)
	}
	rig.requirePuts(t, made[0], ownershipOld, carryOnEveryChunk[:2])
}

// TestASessionWithNothingStagedIsPassedOver: a Cancel before the pre-flight
// leaves a session that still holds a track the library has, with nothing sent
// to it. The same files chosen again on a fresh page do not take it, since a
// resume runs no pre-flight and would add that track a second time: they start
// over, the pre-flight leaves the track out, and the session stays for Discard
// it or the sweeper.
func TestASessionWithNothingStagedIsPassedOver(t *testing.T) {
	script, node := ownershipScript(t)
	rig := newOwnershipRig(t, ownershipRule{Kind: "create", Nth: 1, HoldAnswer: "created"})
	got := runOwnershipCase(t, rig, script, node, "nothing-staged")
	made := rig.sessionsMade()
	requireOnList(t, "on the fresh page", got.Shown["loaded"], made[0])
	for _, kind := range []string{"read", "put", "commit", "abandon"} {
		if asked := rig.of(kind, made[0]); len(asked) != 0 {
			t.Errorf("the page asked %s of the session with nothing staged %d times, want it left as it is", kind, len(asked))
		}
	}
	rig.requireListed(t, made[0])
	rig.requireFile(t, ownershipPath, ownershipOld)
	rig.requireFile(t, carryOnKnownPath, "")
	requireAdded(t, "in the end", got.Shown["final"], "1 added · 1 already in your library")
}

// TestARefusedSecondCreateKeepsTheWholeChoice: the create after the pre-flight,
// which declares what the library does not have, is refused. The run's files are
// still every file that was chosen, so Upload pressed again declares them all,
// and with "Replace files that already exist" ticked meanwhile sends them all,
// the page no longer saying that one was in the library and left out.
func TestARefusedSecondCreateKeepsTheWholeChoice(t *testing.T) {
	script, node := ownershipScript(t)
	const already = "already in your library"
	for _, tc := range []struct {
		name, script, added, known string
		already                    bool
	}{
		{"Upload again", "second-create-refused", "1 added", "", true},
		{"Upload again, replacing", "second-create-refused-overwrite", "2 added", carryOnKnown, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newOwnershipRig(t, carryOnFailure("create", 2))
			got := runOwnershipCase(t, rig, script, node, tc.script)
			refused := got.Shown["refused"]
			if !refused.ReviewShown || refused.RetryShown || refused.Error != "a failure the test made" || !got.Took["again"] {
				t.Fatalf("the refused create shows %+v, want the refusal alone and Upload: no session was made to keep", refused)
			}
			if refused.ListReads != 2 {
				t.Errorf("the page has read its list %d times once the create was refused, want it read back after the failure", refused.ListReads)
			}
			creates := rig.of("create", "")
			if len(creates) < 3 {
				t.Fatalf("the page made %d creates, want the two of the first upload and the second's", len(creates))
			}
			if _, paths := carryOnDeclared(t, creates[2]); !slices.Equal(paths, []string{carryOnKnownPath, ownershipPath}) {
				t.Errorf("Upload pressed again declared %q, want every file that was chosen", paths)
			}
			final := got.Shown["final"]
			requireAdded(t, "in the end", final, tc.added)
			if strings.Contains(final.Result, already) != tc.already || (final.DupeNote != "") != tc.already {
				t.Errorf("in the end the page says %q, and of the known track %q; left out: %v", final.Result, final.DupeNote, tc.already)
			}
			rig.requireFile(t, ownershipPath, ownershipOld)
			rig.requireFile(t, carryOnKnownPath, tc.known)
		})
	}
}

// TestAChoiceWithNothingNewMakesNoSecondSession: where the pre-flight leaves
// nothing to send, the page says so and asks for no second session, which the
// server would refuse for a file it does not take. The list of the files it
// does not take stays above the line.
func TestAChoiceWithNothingNewMakesNoSecondSession(t *testing.T) {
	script, node := ownershipScript(t)
	for _, tc := range []struct{ name, script, result, skipped string }{
		{"a known track beside a file the bridge does not take", "known-and-cover",
			"Nothing to upload — every file the bridge takes is already in the library.", carryOnCoverPath},
		{"a known track alone", "known-alone",
			"Nothing to upload — every file is already in the library.", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newOwnershipRig(t)
			got := runOwnershipCase(t, rig, script, node, tc.script)
			final := got.Shown["final"]
			if final.Result != tc.result || final.ReviewShown || final.RetryShown {
				t.Errorf("the page shows %+v, want %q alone", final, tc.result)
			}
			if tc.skipped == "" && final.Error != "" || !strings.Contains(final.Error, tc.skipped) {
				t.Errorf("the page's error says %q, want the files it skipped, %q", final.Error, tc.skipped)
			}
			if creates, gone := rig.of("create", ""), rig.of("abandon", ""); len(creates) != 1 || len(gone) != 1 {
				t.Errorf("the page made %d creates and %d deletes, want the one session made and deleted", len(creates), len(gone))
			}
		})
	}
}

// carryOnGone is what the page says of an upload the bridge no longer holds.
const carryOnGone = "That upload is no longer on the bridge: it finished, was discarded or expired. " +
	"Choose the files again to send what is missing."

// carryOnNotFound answers a request with the words the bridge has for a session
// it does not hold, and for two refusals under which the session stands (a
// commit into the data directory, a chunk for a file the session does not have).
func carryOnNotFound(rule ownershipRule) ownershipRule {
	rule.Answer, rule.AnswerBody = http.StatusNotFound, `{"error":"not_found","message":"a refusal the test made"}`
	return rule
}

// requireFailed fails the test unless s shows an upload that failed for why and
// can be carried on: the reason first, Try again beside it, the session sid on
// the page's list for the same files to take, and the pickers live.
func requireFailed(t *testing.T, at string, s ownershipShown, why, sid string) {
	t.Helper()
	want := why + ". What was sent so far is kept: choose Try again, or the same files, to carry on."
	if s.Error != want || !s.RetryShown || s.ReviewShown || s.ProgressShown {
		t.Errorf("%s: the page shows %+v, want %q and Try again", at, s, want)
	}
	requireOnList(t, at, s, sid)
	requireFree(t, at, s)
}

// TestAFailedUploadIsCarriedOnFromThePage: an upload fails part way, for
// whatever reason, and the page keeps its session at once, before its list is
// read back and where that read fails too. Try again and the same files chosen
// again both carry that session on from the offset the bridge holds. A commit
// answered not_found is no proof that the session is gone: the page reads it,
// and keeps it unless that read says so.
func TestAFailedUploadIsCarriedOnFromThePage(t *testing.T) {
	script, node := ownershipScript(t)
	refusedCommit := carryOnNotFound(ownershipRule{Kind: "commit", Nth: 1})
	for _, failure := range []struct {
		name  string
		rules []ownershipRule
		why   string
		kept  string // of the file's bytes, as the banner says
		puts  []ownershipPut
		reads int // of the session, by the page
	}{
		{"a chunk the bridge fails", []ownershipRule{carryOnFailure("put", 2)}, "a failure the test made", "8 B",
			[]ownershipPut{{0, 200}, {8, 500}, {8, 200}, {16, 200}, {24, 200}}, 1},
		// What node's fetch says of a connection that closed with no answer.
		{"a chunk whose connection drops", []ownershipRule{{Kind: "put", Nth: 2, Drop: true}}, "fetch failed", "8 B",
			[]ownershipPut{{0, 200}, {8, 0}, {8, 200}, {16, 200}, {24, 200}}, 1},
		{"a commit answered not_found, its session standing", []ownershipRule{refusedCommit}, "a refusal the test made", "32 B",
			carryOnEveryChunk, 2},
		{"that, and the read of the session fails", []ownershipRule{refusedCommit, carryOnFailure("read", 1)}, "a refusal the test made", "32 B",
			carryOnEveryChunk, 2},
	} {
		for _, list := range []struct {
			name, steps string
			rule        ownershipRule
		}{
			{"the list's read held", "failed-", ownershipRule{Kind: "list", Nth: 2, Hold: "failed-list"}},
			{"the list's read failed", "failed-read-", ownershipFailedList(2)},
		} {
			for _, then := range []struct{ name, steps string }{{"Try again", "try-again"}, {"the same files", "same-files"}} {
				t.Run(failure.name+"/"+list.name+"/"+then.name, func(t *testing.T) {
					rig := newOwnershipRig(t, append([]ownershipRule{list.rule}, failure.rules...)...)
					got := runOwnershipCase(t, rig, script, node, list.steps+then.steps)
					made := rig.sessionsMade()
					failed := got.Shown["failed"]
					requireFailed(t, "once it failed", failed, failure.why, made[0])
					if want := failure.kept + " of 32 B already transferred"; !strings.Contains(failed.BannerText, want) {
						t.Errorf("once it failed the banner says %q, want %q", failed.BannerText, want)
					}
					if read, ok := got.Shown["read"]; ok != (list.steps == "failed-read-") {
						t.Errorf("the page read its list back: %v", ok)
					} else if ok {
						requireFailed(t, "once the list's read failed", read, failure.why, made[0])
					}
					if len(made) != 1 {
						t.Fatalf("the page made the sessions %q, want the failed upload's alone, carried on", made)
					}
					requireAdded(t, "in the end", got.Shown["final"], "1 added")
					rig.requirePuts(t, made[0], ownershipOld, failure.puts)
					if reads := len(rig.of("read", made[0])); reads != failure.reads {
						t.Errorf("the page read its session %d times, want %d", reads, failure.reads)
					}
					rig.requireFile(t, ownershipPath, ownershipOld)
				})
			}
		}
	}
}

// TestAFailureTakesTheContinuingLineAway: an interrupted upload is carried on,
// the page saying from where, and its next chunk fails. The failure and Try
// again are what the page shows then: no line beside them still says that the
// upload is being continued.
func TestAFailureTakesTheContinuingLineAway(t *testing.T) {
	script, node := ownershipScript(t)
	refused := carryOnFailure("put", 1)
	refused.Hold = "put"
	rig := newOwnershipRig(t, refused)
	sid := rig.interruptedSession(t)
	got := runOwnershipCase(t, rig, script, node, "ordinary")
	if during := got.Shown["during"]; during.Result != "Continuing the interrupted upload from 8 B." {
		t.Fatalf("while its chunk is out the page says %q, want that the upload is being continued", during.Result)
	}
	failed := got.Shown["final"]
	requireFailed(t, "once it failed", failed, "a failure the test made", sid)
	if failed.Result != "" {
		t.Errorf("beside its failure the page still says %q", failed.Result)
	}
}

// TestAnUploadTheBridgeNoLongerHoldsIsSaidGone: another tab discards the
// session of an upload that failed, or of one that is sending what an
// interrupted one lacked. The page reads it once more, says that it is gone,
// and that alone: no Try again, nothing on its list, and no line that still
// says it is being continued. The same files chosen again are a new upload.
func TestAnUploadTheBridgeNoLongerHoldsIsSaidGone(t *testing.T) {
	script, node := ownershipScript(t)
	for _, tc := range []struct {
		name, script string
		rules        []ownershipRule
		resumed      bool
		puts         []ownershipPut // what the session was sent
		again        string         // what the same files chosen again report
	}{
		{"before Try again", "gone-try-again", []ownershipRule{carryOnFailure("put", 2)}, false, []ownershipPut{{0, 200}, {8, 500}}, ""},
		// A stop would say that what was sent is kept.
		{"before Try again, stopped as it reads the session", "gone-try-again-stopped",
			[]ownershipRule{carryOnFailure("put", 2), {Kind: "read", Nth: 1, Hold: "read"}}, false, []ownershipPut{{0, 200}, {8, 500}}, ""},
		{"while it sends", "gone-while-sending", []ownershipRule{{Kind: "put", Nth: 1, Hold: "put"}}, true, []ownershipPut{{8, 404}}, ""},
		{"before the same files", "gone-same-files", []ownershipRule{carryOnFailure("put", 2)}, false, []ownershipPut{{0, 200}, {8, 500}}, "1 added"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newOwnershipRig(t, tc.rules...)
			var held []string // the sessions the page had, in order
			if tc.resumed {
				held = append(held, rig.interruptedSession(t))
			}
			got := runOwnershipCase(t, rig, script, node, tc.script)
			held = append(held, rig.sessionsMade()...)
			rig.requirePuts(t, held[0], ownershipOld, tc.puts)
			var gone int
			for _, read := range rig.of("read", held[0]) {
				if read.Status == http.StatusNotFound {
					gone++
				}
			}
			if gone != 1 {
				t.Errorf("the page found the session gone %d times, want once", gone)
			}
			final := got.Shown["final"]
			if tc.again != "" {
				if len(held) != 2 {
					t.Fatalf("the page had the sessions %q, want a new one for the same files", held)
				}
				requireAdded(t, "in the end", final, tc.again)
				rig.requirePuts(t, held[1], ownershipOld, carryOnEveryChunk)
				rig.requireFile(t, ownershipPath, ownershipOld)
				return
			}
			if final.Error != carryOnGone || final.Result != "" || final.RetryShown || final.ReviewShown || final.ProgressShown {
				t.Errorf("the page shows %+v, want %q alone", final, carryOnGone)
			}
			requireOnList(t, "in the end", final)
			requireFree(t, "in the end", final)
			rig.requireFile(t, ownershipPath, "")
		})
	}
}

// TestAGoneSessionBesideAnotherOfItsChoiceIsNoChangedSetting: two sessions of
// one choice are on the page's list, and the one it would carry on is gone by
// the time the page reads it. The files go up as a new upload, and the page
// does not say that "Replace files that already exist" was changed, which is so
// of neither.
func TestAGoneSessionBesideAnotherOfItsChoiceIsNoChangedSetting(t *testing.T) {
	script, node := ownershipScript(t)
	rig := newOwnershipRig(t, ownershipRule{Kind: "put", Nth: 1, Hold: "put"})
	left, other := rig.interruptedSession(t), rig.interruptedSession(t)
	got := runOwnershipCase(t, rig, script, node, "first-of-two-gone")
	reads := rig.of("read", "")
	if len(reads) != 1 || reads[0].Status != http.StatusNotFound {
		t.Fatalf("the page read its sessions as %+v, want one read, of the one that is gone", reads)
	}
	if reads[0].Session == left {
		left = other
	}
	if under := got.Shown["under"]; under.Error != "" || under.Result != "" {
		t.Errorf("as the files go up again the page says %q (result %q), want nothing", under.Error, under.Result)
	}
	made := rig.sessionsMade()
	if len(made) != 1 {
		t.Fatalf("the page made the sessions %q, want one new one", made)
	}
	rig.requirePuts(t, made[0], ownershipOld, carryOnEveryChunk)
	rig.requireListed(t, left)
	requireAdded(t, "in the end", got.Shown["final"], "1 added")
}

// TestACommitWhoseAnswerWasLostAddsNothingTwice: a commit lands and its answer
// is lost, so the page keeps a session the bridge no longer holds, and the same
// files are chosen again. Once the bridge has indexed them, they are found in
// the library and nothing is sent. Before that the upload runs as a new one,
// and the library still holds the file once, as it was.
func TestACommitWhoseAnswerWasLostAddsNothingTwice(t *testing.T) {
	script, node := ownershipScript(t)
	for _, tc := range []struct {
		name, script string
		list         ownershipRule
		indexed      bool
		result       string
		puts         []ownershipPut // what the second session was sent
	}{
		{"once the bridge has indexed the files", "lost-indexed", ownershipFailedList(2), true,
			"Nothing to upload — every file is already in the library.", nil},
		{"before its scan", "failed-same-files", ownershipRule{Kind: "list", Nth: 2, Hold: "failed-list"}, false,
			"1 skipped (already present)", carryOnEveryChunk},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newOwnershipRig(t, ownershipRule{Kind: "commit", Nth: 1, Lost: true}, tc.list)
			if !tc.indexed {
				// A commit's scan ends before it reads anything.
				ended, end := context.WithCancel(context.Background())
				end()
				rig.mu.Lock() // which each request takes before the console has it
				rig.srv.deps.ScanCtx = ended
				rig.mu.Unlock()
			}
			got := runOwnershipCase(t, rig, script, node, tc.script)
			made, final := rig.sessionsMade(), got.Shown["final"]
			requireFailed(t, "once the commit's answer was lost", got.Shown["failed"], "fetch failed", made[0])
			if len(made) != 2 {
				t.Fatalf("the page made the sessions %q, want a new one for the same files, the first being gone", made)
			}
			rig.requirePuts(t, made[0], ownershipOld, carryOnEveryChunk)
			rig.requirePuts(t, made[1], ownershipOld, tc.puts)
			if !strings.Contains(final.Result, tc.result) || final.Error != "" || final.RetryShown {
				t.Errorf("in the end the page shows %+v, want %q", final, tc.result)
			}
			rig.requireFile(t, ownershipPath, ownershipOld)
			folder := filepath.Dir(filepath.Join(rig.root, filepath.FromSlash(ownershipPath)))
			if files, err := os.ReadDir(folder); err != nil || len(files) != 1 {
				t.Errorf("the library's folder holds %v (%v), want the one file", files, err)
			}
		})
	}
}

// TestAFailureOfAnUploadThatLostThePageChangesNothing: a navigation, or Cancel,
// takes the page from an upload while a request of it is out, and that request
// then fails. The page shown since says nothing of it and lists nothing of it,
// and the run asks nothing more. The one thing a run that lost the page still
// does is take off the list a session the bridge itself says it does not hold,
// as a commit does.
func TestAFailureOfAnUploadThatLostThePageChangesNothing(t *testing.T) {
	script, node := ownershipScript(t)
	for _, tc := range []struct {
		name, script string
		rules        []ownershipRule
		reads        int
		listed       bool // a session is on the list until the request fails
	}{
		// The new page's own read of the list fails: it would list the session.
		{"a chunk, after a navigation", "failure-after-navigation",
			[]ownershipRule{carryOnNotFound(ownershipRule{Kind: "put", Nth: 2, Hold: "held"}), ownershipFailedList(2)}, 0, false},
		{"its create, after Cancel", "failure-after-cancel",
			[]ownershipRule{carryOnNotFound(ownershipRule{Kind: "create", Nth: 1, Hold: "held"})}, 0, false},
		{"Try again's read of a session that is gone, after a navigation", "gone-after-navigation",
			[]ownershipRule{carryOnFailure("put", 2), {Kind: "read", Nth: 1, Hold: "held"}, ownershipFailedList(3)}, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newOwnershipRig(t, tc.rules...)
			got := runOwnershipCase(t, rig, script, node, tc.script)
			before, final := got.Shown["before"], got.Shown["final"]
			if (len(before.Listed) > 0) != tc.listed {
				t.Fatalf("before the request failed the page's list holds %q, want a session on it: %v", before.Listed, tc.listed)
			}
			if tc.listed {
				before.Listed, before.BannerShown, before.BannerText = final.Listed, false, ""
				requireOnList(t, "once the bridge said the session is gone", final)
			}
			if final.Error != "" || final.Result != "" || !reflect.DeepEqual(before, final) {
				t.Errorf("the page showed\n%+v before the upload that lost it failed, and\n%+v after", before, final)
			}
			if reads := rig.of("read", ""); len(reads) != tc.reads {
				t.Errorf("the page read a session %d times, want %d: a run that lost the page asks nothing more", len(reads), tc.reads)
			}
		})
	}
}

// TestAVolumeThatWentKeepsItsUploadOnTheList: an upload is refused because its
// library root's volume went. The bridge lists no session of a root that is
// away, so the page does not read its list back, nor lets a read asked before
// ask for one: the session would leave the list, and the same files, chosen
// once the volume is back, would start over against the page's own words.
func TestAVolumeThatWentKeepsItsUploadOnTheList(t *testing.T) {
	script, node := ownershipScript(t)
	t.Run("as it sends a new upload", func(t *testing.T) {
		rig := newOwnershipRig(t, ownershipRule{Kind: "list", Nth: 1, HoldAnswer: "load-list"}, ownershipSecondChunkAway)
		got := runOwnershipCase(t, rig, script, node, "away-same-files")
		made, failed := rig.sessionsMade(), got.Shown["failed"]
		requireOnList(t, "once the volume went", failed, made[0])
		if !strings.Contains(failed.Error, notMountedWords) || !failed.RetryShown || failed.ListReads != 1 {
			t.Errorf("once the volume went the page shows %+v, want the refusal, Try again and its list not read back", failed)
		}
		if len(made) != 1 {
			t.Fatalf("the page made the sessions %q, want the one, carried on once the volume was back", made)
		}
		rig.requirePuts(t, made[0], ownershipOld, []ownershipPut{{0, 200}, {8, 409}, {8, 200}, {16, 200}, {24, 200}})
		requireAdded(t, "in the end", got.Shown["final"], "1 added")
	})
	t.Run("as it reads the session it would carry on", func(t *testing.T) {
		rig := newOwnershipRig(t, ownershipRule{Kind: "read", Nth: 1, Away: true})
		sid := rig.interruptedSession(t)
		got := runOwnershipCase(t, rig, script, node, "away-upload-again")
		refused := got.Shown["refused"]
		requireOnList(t, "once the volume went", refused, sid)
		if !refused.ReviewShown || refused.RetryShown || refused.ListReads != 1 || !got.Took["again"] {
			t.Errorf("once the volume went the page shows %+v, want the refusal, Upload and its list not read back", refused)
		}
		if made := rig.sessionsMade(); len(made) != 0 {
			t.Errorf("the page made the sessions %q, want the one listed carried on once the volume was back", made)
		}
		requireAdded(t, "in the end", got.Shown["final"], "1 added")
	})
}
