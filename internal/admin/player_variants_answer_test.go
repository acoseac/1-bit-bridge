package admin

import "testing"

// variantAnswerScenarios press the panel's Generate on variantsInPlaceHarness
// and record what the reader is told of each answer (backlog B1857).
const variantAnswerScenarios = `
window.BridgeControls = { setDisabled };
let asked = 0, answer = null;
globalThis.fetch = async () => { asked++; const body = await answer; return { ok: true, status: 202, json: async () => body }; };
const generateOf = (root) => {
  let found = null;
  walk(root, (n) => { if (!found && n.tagName === "button" && n.textContent.startsWith("Generate")) found = n; });
  return found;
};
// A browser sends no click to a disabled button.
const press = async (b) => { if (!b.disabled) b.click(); await settle(); };
const tell = (root, b) => {
  const said = { asked, disabled: b.disabled };
  walk(root, (n) => { if (has(n, "variant-status") && !said.line) Object.assign(said, { line: n.textContent, error: has(n, "variant-status-error") }); });
  return said;
};

const out = { answers: [] };
{
  const root = make(S.on), gen = generateOf(root);
  for (const body of [
    { enqueuedCount: 0, truncated: "queue_full" },
    { enqueuedCount: 2, truncated: "queue_full" },
    { enqueuedCount: 0, truncated: "stopped" },
    { enqueuedCount: 1, truncated: "stopped" },
    { enqueuedCount: 0 },
    { enqueuedCount: 3 },
  ]) {
    answer = body;
    await press(gen);
    out.answers.push(tell(root, gen));
  }
}
// A tray save redraws the panel while the request is out, and finds every track
// covered: the redraw turned the button off, and the cut answer leaves it off.
{
  const root = make(S.carplayOff, { refresh: async () => ({ ...S.on, upscale: cov(2, 2) }) }), gen = generateOf(root);
  let give; asked = 0; answer = new Promise((r) => { give = r; });
  await press(gen);
  await save(builds.find((b) => b.title === "CarPlay-optimized variants"), "optimizeEnabled");
  give({ enqueuedCount: 1, truncated: "queue_full" });
  await settle();
  out.redrawn = tell(root, gen);
}
console.log(JSON.stringify(out));
`

// variantAnswerView is the panel after one answer: the requests made so far,
// the line under the kind and whether it is styled as an error, and whether
// Generate is off.
type variantAnswerView struct {
	Asked    int    `json:"asked"`
	Line     string `json:"line"`
	Error    bool   `json:"error"`
	Disabled bool   `json:"disabled"`
}

// TestThePanelSaysWhatBecameOfABatch: a batch the queue cut, or that found the
// bridge taking nothing, is never "Queued N. They appear as they finish." nor
// "nothing to queue". The six answers come one after another in one panel with
// no redraw between them, so each count shows that the button the last one named
// worked, and each style that the last one's was cleared.
func TestThePanelSaysWhatBecameOfABatch(t *testing.T) {
	var out struct {
		Answers []variantAnswerView `json:"answers"`
		Redrawn variantAnswerView   `json:"redrawn"`
	}
	runVariantScenarios(t, variantAnswerScenarios, &out)
	want := []variantAnswerView{
		{1, "The queue is full, so nothing was added. Try again when some conversions have finished.", true, false},
		{2, "Queued 2. The queue is full now, so the rest did not fit: press the button again when some have finished.", false, false},
		{3, "The bridge is not taking conversions right now.", true, false},
		{4, "Queued 1, then the bridge stopped taking conversions.", false, false},
		{5, "Nothing new to queue here.", false, false},
		{6, "Queued 3. They appear as they finish.", false, true},
	}
	if len(out.Answers) != len(want) {
		t.Fatalf("answers = %+v, want %d of them", out.Answers, len(want))
	}
	for i, w := range want {
		if out.Answers[i] != w {
			t.Errorf("answer %d:\n got %+v\nwant %+v", i+1, out.Answers[i], w)
		}
	}
	redrawn := variantAnswerView{1, "Queued 1. The queue is full now, so the rest did not fit: press the button again when some have finished.", false, true}
	if out.Redrawn != redrawn {
		t.Errorf("a redraw that turned the button off while the request was out:\n got %+v\nwant %+v", out.Redrawn, redrawn)
	}
}
