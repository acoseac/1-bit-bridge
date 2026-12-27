package admin

import (
	"encoding/json"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// logButtonsRun presses "Bug report bundle" and "Download log" with the
// redaction box unticked, as the Diagnostics page opens, then ticked, and
// prints the address each press goes to.
const logButtonsRun = `
const controls = { "logs-level": { value: "warn" }, "logs-since": { value: "1h" }, "logs-redact": { checked: false } };
for (const id of ["logs-bundle", "logs-download"]) {
  controls[id] = { addEventListener: (type, press) => { controls[id][type] = press; } };
}
const went = [];
Object.defineProperty(globalThis, "document", { value: { getElementById: (id) => controls[id] ?? null } });
Object.defineProperty(globalThis, "location", { set: (address) => went.push(address) });
function loadLogStatus() {}
initLogExport();
for (const ticked of [false, true]) {
  controls["logs-redact"].checked = ticked;
  controls["logs-bundle"].click();
  controls["logs-download"].click();
}
console.log(JSON.stringify(went));
`

// TestTheBundleButtonLeavesTheRedactionToTheServer: whatever the box says, the
// bundle's button asks for the bundle and no more, and the server redacts it
// (TestLogBundleIsRedactedWhateverIsAsked), and "Download log" sends the box
// as it stands. The first half is held to the source too, for a host without
// node: no redact of the function's own, and none of the download's query past
// the bundle's button.
func TestTheBundleButtonLeavesTheRedactionToTheServer(t *testing.T) {
	src := readConsoleJS(t, "static/app.js")
	init := stripJSComments(extractJSFunction(t, src, "initLogExport"))
	if _, button, found := strings.Cut(init, `"logs-bundle"`); !found || strings.Contains(init, "redact") || strings.Contains(button, "logExportQuery") {
		t.Errorf("the bundle's button has a choice of its own to send:\n%s", init)
	}
	script := withReachedFunctions(t, logButtonsRun, src, "initLogExport", "logExportQuery")
	requireCarried(t, logButtonsRun, script[len(logButtonsRun):], src)
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; this test executes the shipped console source")
	}
	var went []string
	if out := runScriptUnderNode(t, node, script, nil); json.Unmarshal(out, &went) != nil {
		t.Fatalf("node answered %s", out)
	}
	const bundle, download = "/api/logs/bundle", "/api/logs/export?level=warn&since=1h&redact="
	if want := []string{bundle, download + "false", bundle, download + "true"}; !slices.Equal(went, want) {
		t.Errorf("the buttons go to %q, want %q", went, want)
	}
}

// TestTheDiagnosticsPageSaysWhatItsRedactionBoxCovers: the box's hint names
// the download it is for, and the bundle's says the bundle is always redacted.
func TestTheDiagnosticsPageSaysWhatItsRedactionBoxCovers(t *testing.T) {
	page := strings.Join(strings.Fields(doGet(t, logTestServer(t, ""), "/diagnostics").Body.String()), " ")
	for _, want := range []string{
		`id="logs-redact-hint" hidden> For Download log only.`,
		"It is always redacted, whatever the box above says",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the Diagnostics page does not say %q", want)
		}
	}
}
