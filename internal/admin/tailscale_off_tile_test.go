package admin

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
)

// tailscaleTileRun renders the Tailscale tile (renderTailscaleTile) over each
// status it is given, each on a panel of its own, hidden as the page ships it,
// and prints whether the panel shows and the markup of its Status row.
const tailscaleTileRun = `
const input = JSON.parse(await (await import("node:fs/promises")).readFile(process.argv[2], "utf8"));
const shown = [];
for (const status of input.statuses) {
  const panel = new Map(input.ids.map((id) => [id, { innerHTML: "", textContent: "", hidden: true }]));
  globalThis.document = { getElementById: (id) => panel.get(id) ?? null };
  renderTailscaleTile(status);
  const cert = panel.get("tailscale-cert");
  shown.push({ hidden: panel.get("tailscale-panel").hidden, status: panel.get("tailscale-status").innerHTML,
    cert: cert.textContent || cert.innerHTML });
}
console.log(JSON.stringify(shown));
`

// TestTheTailscaleTileSaysOffAfterARestart runs the shipped tile under node
// over statuses as they travel (backlog B1839). With Tailscale turned off while
// the built-in node is wired, it says "Off after a restart" with the status's
// error, or, where there is none, what that means until then: words that hold
// for a node that runs, starts or failed. It says "Disabled" only once nothing
// is wired, and "Inactive" for a cli mode with no program. A public bridge
// hides the tile, but while such a node waits for the restart. A node that isn't
// up yet and that nothing turned off is "Starting…", a warning and no error,
// with what Tailscale may ask of the owner (backlog B1982). An error's markup
// is text. The built-in node says it has a certificate and never when it
// ends, so no status here gives a date, and the Cert row reads none. Each status
// is held to the names the server marshals too, so the tile cannot read one that
// no bridge sends. The Settings form's save of the mode redraws the tile.
func TestTheTailscaleTileSaysOffAfterARestart(t *testing.T) {
	src := readConsoleJS(t, "static/app.js")
	harness := jsStatement(t, src, "const CERT_EXPIRY_WARNING_MS = ") +
		jsStatement(t, src, "const CERT_EXPIRING_SOON_MS = ") + tailscaleTileRun
	script := withReachedFunctions(t, harness, src, "renderTailscaleTile")
	requireCarried(t, harness, script[len(harness):], src)
	page, err := os.ReadFile("templates/settings.html")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, m := range regexp.MustCompile(`id="(tailscale-[a-z-]+)"`).FindAllStringSubmatch(string(page), -1) {
		ids = append(ids, m[1])
	}

	const waits, untilThen = "Off after a restart", "Until then the bridge may stay reachable through its built-in Tailscale node."
	const starts, notYet = "Starting…", "Not connected yet. The bridge keeps trying. If Tailscale asks for a sign-in, " +
		"open the latest link in the bridge's log. To read it, open Diagnostics, Export logs, choose Everything and " +
		"Last 24 hours, leave redaction off and download the log. " +
		"If it asks for approval, approve this device in Tailscale's admin console."
	const failed = "Tailscale didn't start. The reason is in the bridge's log."
	cases := []struct {
		name, status string
		hidden       bool
		text         string // the Status row, as a reader sees it
	}{
		{"off, the node wired",
			`{"mode":"disabled","disablePending":true,"cliAvailable":true,"magicDNSName":"bridge.example.ts.net"}`,
			false, waits + " " + untilThen},
		{"off, the wired node's own status failing",
			`{"mode":"disabled","disablePending":true,"cliAvailable":true,"lastError":"tsnet status: it took too long"}`,
			false, waits + " tsnet status: it took too long"},
		{"off, the node wired, an error with markup in it",
			`{"mode":"disabled","disablePending":true,"cliAvailable":true,"lastError":"tsnet status: <img src=x onerror=alert(1)> & \"more\""}`,
			false, waits + ` tsnet status: <img src=x onerror=alert(1)> & "more"`},
		{"off, nothing wired",
			`{"mode":"disabled","cliAvailable":false,"lastError":"Tailscale integration disabled by operator"}`,
			false, "Disabled Tailscale integration disabled by operator"},
		{"cli, its program not there",
			`{"mode":"cli","cliAvailable":false,"lastError":"tailscale CLI not found"}`,
			false, "Inactive tailscale CLI not found"},
		{"the node in use, its certificate there",
			`{"mode":"tsnet","cliAvailable":true,"magicDNSName":"bridge.example.ts.net","certPresent":true}`,
			false, "HTTPS certs enabled"},
		{"a public bridge, off, nothing wired",
			`{"mode":"disabled","publicMode":true,"cliAvailable":false,"lastError":"Tailscale integration disabled by operator"}`,
			true, ""},
		{"a public bridge, the node in use",
			`{"mode":"tsnet","publicMode":true,"cliAvailable":true,"magicDNSName":"bridge.example.ts.net"}`,
			true, ""},
		{"a public bridge, off, the node wired",
			`{"mode":"disabled","publicMode":true,"disablePending":true,"cliAvailable":true,"certPresent":true}`,
			false, waits + " " + untilThen},
		{"the node not up yet",
			`{"mode":"tsnet","starting":true,"cliAvailable":true}`,
			false, starts + " " + notYet},
		{"the node's start failed",
			`{"mode":"tsnet","cliAvailable":true,"lastError":"` + failed + `"}`,
			false, "Error " + failed},
		{"off, the wired node not up yet",
			`{"mode":"disabled","disablePending":true,"starting":true,"cliAvailable":true}`,
			false, waits + " " + untilThen},
		{"a public bridge, the node not up yet",
			`{"mode":"tsnet","publicMode":true,"starting":true,"cliAvailable":true}`,
			true, ""},
		{"a public bridge, off, the wired node not up yet",
			`{"mode":"disabled","publicMode":true,"disablePending":true,"starting":true,"cliAvailable":true}`,
			false, waits + " " + untilThen},
	}
	statuses := make([]json.RawMessage, 0, len(cases))
	for _, tc := range cases {
		dec := json.NewDecoder(strings.NewReader(tc.status))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&TailscaleStatus{}); err != nil {
			t.Errorf("%s: no bridge sends this status: %v", tc.name, err)
		}
		statuses = append(statuses, json.RawMessage(tc.status))
	}

	var shown []struct {
		Hidden bool   `json:"hidden"`
		Status string `json:"status"`
		Cert   string `json:"cert"`
	}
	raw := runScriptUnderNode(t, barNode(t), script, map[string]any{"ids": ids, "statuses": statuses})
	if err := json.Unmarshal(raw, &shown); err != nil || len(shown) != len(cases) {
		t.Fatalf("node answered %s: %v", raw, err)
	}
	for i, tc := range cases {
		if got := shown[i]; got.Hidden != tc.hidden || pageText(got.Status) != tc.text {
			t.Errorf("%s: the tile is hidden %t and its status reads %q, want %t and %q (its markup: %s)",
				tc.name, got.Hidden, pageText(got.Status), tc.hidden, tc.text, got.Status)
		} else if !tc.hidden && got.Cert != "—" {
			t.Errorf("%s: the Cert row reads %q of a certificate with no date", tc.name, got.Cert)
		} else if strings.HasPrefix(tc.text, starts) && !strings.Contains(got.Status, `<span class="badge warn">`) {
			t.Errorf("%s: its badge is not in the warning colour: %s", tc.name, got.Status)
		}
	}

	settings := stripJSComments(extractJSFunction(t, src, "initSettings"))
	if !strings.Contains(settings, `if (["live", "restart"].includes(r?.fields?.tailscaleMode?.status)) {`) ||
		!strings.Contains(settings, `void API.get("/api/tailscale/status").then(renderTailscaleTile).catch(() => {});`) {
		t.Error("the Settings form's save of tailscaleMode does not redraw the Tailscale tile from a status it reads")
	}
}

// TestTheStartingTileNamesTheExportsChoices: the sign-in link is an info line,
// which the log download's own choices, warnings of the last hour, leave out.
// So the tile says what to choose, in the words the Diagnostics page has.
func TestTheStartingTileNamesTheExportsChoices(t *testing.T) {
	var said string
	for line := range strings.Lines(readConsoleJS(t, "static/app.js")) {
		if strings.Contains(line, "open the latest link in the bridge's log") {
			said += line
		}
	}
	page, err := os.ReadFile("templates/diagnostics.html")
	if err != nil {
		t.Fatal(err)
	}
	for words, control := range map[string]string{
		"Export logs":   "<h2>Export logs</h2>",
		"Everything":    `<option value="all">Everything</option>`,
		"Last 24 hours": `<option value="24h">Last 24 hours</option>`,
		"redaction":     `id="logs-redact"`,
		"download":      "Download log",
	} {
		if !strings.Contains(said, words) {
			t.Errorf("the tile of a node that is starting does not say %q: %q", words, said)
		}
		if !strings.Contains(string(page), control) {
			t.Errorf("the Diagnostics page has no %q, which the tile sends its reader to", control)
		}
	}
}
