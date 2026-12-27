package admin

import (
	"net/http"
	"regexp"
	"strings"
	"testing"
)

// An interrupted or failed upload is carried on from the upload page (backlog
// B1848): the page says to choose the same files again, and choosing them has
// to work. The cases run the shipped page under node through ownershipRun's
// rig, whose steps carryOnSteps adds to.

// carryOnLoosePath is a file the file picker gives: a name and no folder, so
// it lands at the library's root.
const carryOnLoosePath = "loose.flac"

// carryOnInput is what carryOnSteps' cases read of input.carryOn.
var carryOnInput = map[string]any{"loosePath": carryOnLoosePath}

// carryOnSteps is this file's cases, added to ownershipRun's own.
const carryOnSteps = `
const looseFile = () => new File([input.old], input.carryOn.loosePath, { lastModified: input.lastModified });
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
Object.assign(steps, {
  "same-folder-again": () => sameChoiceAgain("upload-folder", () => [oldFile()]),
  "same-files-again": () => sameChoiceAgain("upload-files", () => [looseFile()]),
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
