package admin

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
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
// refusedThenAgain uploads a known track beside a new one, whose second create
// the case's rule refuses, runs between, and presses Upload again.
const refusedThenAgain = async (between = () => {}) => {
  newPage();
  await ready();
  await uploadOf([knownFile(), oldFile()]);
  out.shown.refused = shown();
  between();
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
// with two files at one path, or one of the two alone: the session records the
// first of them and was sent the bytes of the last.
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
		{"two files at one path, in the other order", "twins-swapped", ownershipNew, ownershipOld, []string{"declared twice"}, "1 added", true},
		{"the first of two files at one path, alone", "twin-alone", ownershipNew, ownershipOld, nil, "1 added", true},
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
			if refused := got.Shown["refused"]; !refused.ReviewShown || !strings.Contains(refused.Error, "a failure the test made") || !got.Took["again"] {
				t.Fatalf("the refused create shows %+v, want the refusal and Upload", refused)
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
