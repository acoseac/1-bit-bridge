package admin

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

// variantKeptScenarios run the panel in a page that is drawn again while the
// reader stays on it, on variantsInPlaceHarness (backlog B1857).
//
// The live refresh redraws the whole view each time a conversion has finished.
// A row that held its own answer took it along, so "the queue is full" could
// vanish at once, and a request still out left the new row's Generate on, to
// send the batch again.
//
// Each step writes down what the reader has in front of them: a kind's line,
// its two buttons, and how often the page was drawn and a request was sent
// since the scenario began.
const variantKeptScenarios = `
const { onVariantChange, clearVariantRefresh, wireVariantRefresh } = await import(process.argv[2]);
window.BridgeControls = { setDisabled };

// The pool's event, each one far enough from the last for the throttle.
let clock = 1e12, upscale;
Date.now = () => clock;
window.addEventListener = (type, fn) => { upscale = fn; };
wireVariantRefresh();
const finished = async (settled = false) => { clock += 8000; upscale({ detail: { settled } }); await settle(); };

// The requests sent, each answered when its scenario says so.
let sent;
globalThis.fetch = () => new Promise((resolve) => sent.push(async (body, status = 202) => {
  resolve({ ok: status < 300, status, json: async () => body });
  await settle();
}));

// The page as the router and a view make it: the hook goes, the old view goes
// with its panel, the view reads its numbers (held while a scenario holds
// them), draws its panel and hands over the hook, one function for all views.
let page, route, drawn, held;
const redraw = () => { draw(); };
async function draw() {
  const mine = route = {};
  drawn++;
  clearVariantRefresh();
  for (const old of docRoot.children) docRoot.removeChild(old);
  await held;
  if (route !== mine) return;
  docRoot.appendChild(variantPanel(page.summary, page.scope, redraw,
    { plain: true, refresh: page.refresh, alive: () => route === mine }));
  onVariantChange(redraw);
}
const HALF = { ...S.on, upscale: cov(1, 2), optimize: cov(1, 2) };
const open = async (id, opts) => {
  builds.length = 0;
  page = { scope: { albumIds: [id] }, summary: HALF, ...opts };
  draw();
  await settle();
};
const hold = () => {
  let release;
  held = new Promise((r) => { release = r; });
  return async () => { held = null; release(); await settle(); };
};

const HIRES = "Hi-res upscale", CARPLAY = "CarPlay-optimized";
const part = (title, is) => {
  let row = null, found = null;
  walk(docRoot, (n) => { if (has(n, "variant-kind") && n.textContent.startsWith(title)) row = n; });
  walk(row, (n) => { if (!found && is(n)) found = n; });
  return found;
};
const button = (name, title = HIRES) => part(title, (n) => n.tagName === "button" && n.textContent.startsWith(name));
// A browser sends no click to a disabled button.
const press = async (name, title) => { const b = button(name, title); if (!b.disabled) b.click(); await settle(); };
let steps;
const see = (title = HIRES) => {
  const line = part(title, (n) => has(n, "variant-status"));
  const state = (name) => name + (button(name, title).disabled ? " off" : " on");
  steps.push(line.textContent + (has(line, "variant-status-error") ? " (an error)" : "") + " | " +
    state("Generate") + ", " + state("Delete") + " | drawn " + drawn + ", sent " + sent.length);
};
const CUT = { enqueuedCount: 2, truncated: "queue_full" }, TAKEN = { enqueuedCount: 1 };
const DELETED = { deletedCount: 1, freedBytes: 0 };
// A Delete that ends while its page is up: the numbers read next hold no copy.
const gone = async (i, kind = "upscale") => {
  page.summary = { ...page.summary, [kind]: cov(0, 2) };
  await sent[i](DELETED);
};

const scenarios = {
  // A live refresh of the page the press was made on.
  "a batch the full queue cut": async () => {
    await open("a1"); await press("Generate"); await sent[0](CUT);
    await finished(); see();
  },
  "a request that was refused": async () => {
    await open("a1"); await press("Generate"); await sent[0]({ message: "Not now." }, 503);
    await finished(); see();
  },
  "an answer the button stays off after": async () => {
    await open("a1"); await press("Generate"); await sent[0](TAKEN);
    await finished(); see();
  },
  "a request still out": async () => {
    await open("a1"); await press("Generate");
    await finished(); await press("Generate"); see();
    await sent[0](CUT); see();
  },
  "an answer that lands while the view is fetching": async () => {
    await open("a1"); await press("Generate");
    const read = hold();
    await finished(); await sent[0](CUT); await read(); see();
  },
  "the whole library, whose copies are not this Delete's to remove": async () => {
    await open("", { scope: { path: "" } }); await press("Generate"); await sent[0](CUT); see();
    await press("Delete"); await finished(); see();
  },
  "the pressed button had the focus": async () => {
    await open("a1"); button("Generate").focus(); await press("Generate");
    await finished(); await sent[0](CUT);
    steps.push(document.activeElement === docBody ? "on nothing still" : "taken");
  },

  "a conversion too soon after the last refresh": async () => {
    await open("a1"); await finished();
    clock -= 8000; await finished(); see();
    clock -= 8000; await finished(true); see();
  },

  // The refresh of a queue that has emptied.
  "the queue has emptied": async () => {
    await open("a1"); await press("Generate"); await sent[0](TAKEN);
    await press("Generate", CARPLAY); await sent[1]({ message: "Not now." }, 503);
    await finished(true); see(); see(CARPLAY);
  },
  "the queue has emptied, a request still out": async () => {
    await open("a1"); await press("Generate");
    await finished(true); see();
    await sent[0](CUT); see();
  },
  "the queue empties while the view is fetching": async () => {
    await open("a1"); await press("Generate"); await sent[0](CUT);
    const read = hold();
    await finished(); await finished(true); await read(); see();
  },
  "the queue empties while the view is fetching, which the reader leaves": async () => {
    await open("a1");
    const read = hold();
    await finished(); await finished(true);
    held = null;
    await open("b2"); await read(); see();
  },
  // The view is drawn and its refresh waits for its turn; the next page has a
  // hook of its own by then, the same function.
  "the queue empties while the view is fetching, which the reader leaves as it comes": async () => {
    await open("a1");
    const read = hold();
    await finished(); await finished(true);
    const over = read();
    for (let i = 0; i < 9; i++) await null;
    steps.push(docRoot.children.length + " view drawn, " + drawn + " times");
    await open("b2"); await over; see();
  },

  // A save in the panel's gear.
  "a tray save while a request is out": async () => {
    await open("a1", { summary: { ...HALF, optimizeActive: false }, refresh: async () => HALF });
    await press("Generate"); await save(builds[0], "optimizeEnabled"); see();
    await sent[0](CUT); see();
  },
  "a tray save that has to redraw the page, a request still out": async () => {
    await open("a1", { summary: { ...HALF, optimizeActive: false }, refresh: async () => { throw new Error("boom"); } });
    await press("Generate"); await save(builds[0], "optimizeEnabled"); see();
    await sent[0](CUT); see();
  },

  // Two requests out together. A Delete that ends redraws the page.
  "Generate, then Delete, which ends last": async () => {
    await open("a1"); await press("Generate"); await press("Delete"); see();
    await sent[0](TAKEN); see();
    await gone(1); see();
  },
  "Generate, then Delete, which ends first": async () => {
    await open("a1"); await press("Generate"); await press("Delete");
    await gone(1); see();
    await sent[0](TAKEN); see();
  },
  "Delete, then Generate, which ends last": async () => {
    await open("a1"); await press("Delete"); await press("Generate");
    await gone(0); see();
    await sent[1](TAKEN); see();
  },
  "Delete, then Generate, which ends first": async () => {
    await open("a1"); await press("Delete"); await press("Generate");
    await sent[1](TAKEN); see();
    await gone(0); see();
  },
  "Delete, then Generate, and the Delete is refused": async () => {
    await open("a1"); await press("Delete"); await press("Generate");
    await sent[0]({ message: "Not now." }, 500); see();
    await sent[1](TAKEN); see();
  },
  "Generate of one kind, and Delete of the other, which ends first": async () => {
    await open("a1"); await press("Generate"); await press("Delete", CARPLAY);
    await gone(1, "optimize"); see(); see(CARPLAY);
    await sent[0](CUT); see(); see(CARPLAY);
  },
  "a Delete that left nothing, and a copy made since": async () => {
    await open("a1"); await press("Delete"); await gone(0); see();
    page.summary = HALF;
    await finished(); see();
  },

  // A page the reader has left.
  "another page, and back": async () => {
    await open("a1"); await press("Generate"); await sent[0](CUT);
    await open("b2"); see();
    await open("a1"); see();
  },
  "another page before the answer": async () => {
    await open("a1"); await press("Generate");
    await open("b2"); await sent[0](CUT); see();
    await open("a1"); see();
  },
  "another page and back before the answer": async () => {
    await open("a1"); await press("Generate");
    await open("b2"); await open("a1"); see();
    await sent[0](CUT); see();
  },
  "another page before a Delete ends": async () => {
    await open("a1"); await press("Delete");
    await open("b2"); await sent[0](DELETED); see();
  },
  "another page and back before a Delete ends": async () => {
    await open("a1"); await press("Delete");
    await open("b2"); await open("a1"); await sent[0](DELETED); see();
  },
};

const out = {};
for (const [name, play] of Object.entries(scenarios)) {
  steps = out[name] = []; sent = []; drawn = 0; held = null;
  await play();
}
console.log(JSON.stringify(out));
`

// TestAPressBelongsToItsPageNotToItsRow: what became of a press of Generate or
// Delete stands for as long as the reader stays on the page, whatever redraws
// it, and no longer.
func TestAPressBelongsToItsPageNotToItsRow(t *testing.T) {
	const (
		cut     = "Queued 2. The queue is full now, so the rest did not fit: press the button again when some have finished."
		taken   = "Queued 1. They appear as they finish."
		deleted = "Deleted 1, freed 0 B."
		working = "Working…"
	)
	var got map[string][]string
	runVariantScenarios(t, variantKeptScenarios, &got)
	want := map[string][]string{
		"a batch the full queue cut":           {cut + " | Generate on, Delete on | drawn 2, sent 1"},
		"a request that was refused":           {"Not now. (an error) | Generate on, Delete on | drawn 2, sent 1"},
		"an answer the button stays off after": {taken + " | Generate off, Delete on | drawn 2, sent 1"},
		"a request still out": {
			working + " | Generate off, Delete on | drawn 2, sent 1",
			cut + " | Generate on, Delete on | drawn 2, sent 1",
		},
		"an answer that lands while the view is fetching": {cut + " | Generate on, Delete on | drawn 2, sent 1"},
		"the whole library, whose copies are not this Delete's to remove": {
			cut + " | Generate on, Delete off | drawn 1, sent 1",
			cut + " | Generate on, Delete off | drawn 2, sent 1",
		},
		"the pressed button had the focus": {"on nothing still"},
		"a conversion too soon after the last refresh": {
			" | Generate on, Delete on | drawn 2, sent 0",
			" | Generate on, Delete on | drawn 3, sent 0",
		},

		"the queue has emptied": {
			" | Generate on, Delete on | drawn 2, sent 2",
			" | Generate on, Delete on | drawn 2, sent 2",
		},
		"the queue has emptied, a request still out": {
			working + " | Generate off, Delete on | drawn 2, sent 1",
			cut + " | Generate on, Delete on | drawn 2, sent 1",
		},
		"the queue empties while the view is fetching": {" | Generate on, Delete on | drawn 3, sent 1"},
		"the queue empties while the view is fetching, which the reader leaves": {
			" | Generate on, Delete on | drawn 3, sent 0",
		},
		"the queue empties while the view is fetching, which the reader leaves as it comes": {
			"1 view drawn, 2 times",
			" | Generate on, Delete on | drawn 3, sent 0",
		},

		"a tray save while a request is out": {
			working + " | Generate off, Delete on | drawn 1, sent 1",
			cut + " | Generate on, Delete on | drawn 1, sent 1",
		},
		"a tray save that has to redraw the page, a request still out": {
			working + " | Generate off, Delete on | drawn 2, sent 1",
			cut + " | Generate on, Delete on | drawn 2, sent 1",
		},

		"Generate, then Delete, which ends last": {
			working + " | Generate off, Delete off | drawn 1, sent 2",
			working + " | Generate on, Delete off | drawn 1, sent 2",
			deleted + " | Generate on, Delete off | drawn 2, sent 2",
		},
		"Generate, then Delete, which ends first": {
			deleted + " | Generate off, Delete off | drawn 2, sent 2",
			deleted + " | Generate on, Delete off | drawn 2, sent 2",
		},
		"Delete, then Generate, which ends last": {
			working + " | Generate off, Delete off | drawn 2, sent 2",
			taken + " | Generate off, Delete off | drawn 2, sent 2",
		},
		"Delete, then Generate, which ends first": {
			taken + " | Generate off, Delete off | drawn 1, sent 2",
			taken + " | Generate off, Delete off | drawn 2, sent 2",
		},
		"Delete, then Generate, and the Delete is refused": {
			working + " | Generate off, Delete on | drawn 1, sent 2",
			taken + " | Generate off, Delete on | drawn 1, sent 2",
		},
		"Generate of one kind, and Delete of the other, which ends first": {
			working + " | Generate off, Delete on | drawn 2, sent 2",
			deleted + " | Generate on, Delete off | drawn 2, sent 2",
			cut + " | Generate on, Delete on | drawn 2, sent 2",
			deleted + " | Generate on, Delete off | drawn 2, sent 2",
		},
		"a Delete that left nothing, and a copy made since": {
			deleted + " | Generate on, Delete off | drawn 2, sent 1",
			deleted + " | Generate on, Delete on | drawn 3, sent 1",
		},

		"another page, and back": {
			" | Generate on, Delete on | drawn 2, sent 1",
			" | Generate on, Delete on | drawn 3, sent 1",
		},
		"another page before the answer": {
			" | Generate on, Delete on | drawn 2, sent 1",
			" | Generate on, Delete on | drawn 3, sent 1",
		},
		"another page and back before the answer": {
			" | Generate on, Delete on | drawn 3, sent 1",
			" | Generate on, Delete on | drawn 3, sent 1",
		},
		"another page before a Delete ends":          {" | Generate on, Delete on | drawn 2, sent 1"},
		"another page and back before a Delete ends": {" | Generate on, Delete on | drawn 3, sent 1"},
	}
	if len(got) != len(want) {
		t.Errorf("%d scenarios ran, want %d", len(got), len(want))
	}
	for name, steps := range want {
		t.Run(name, func(t *testing.T) {
			if !slices.Equal(got[name], steps) {
				t.Errorf("the reader has\n got %q\nwant %q", got[name], steps)
			}
		})
	}
}

// TestTheShellRedrawsThePageWithinItsEvent pins what the panel rests on when it
// keeps a press over a redraw: its flag stands only while the call that asks
// for the redraw runs. So the shell routes in the event itself, and route()
// reaches clearVariantRefresh without waiting for anything. Structural, as
// TestThePlayerRouteDropsTheTraySnapshot is.
func TestTheShellRedrawsThePageWithinItsEvent(t *testing.T) {
	boot := stripJSComments(readFile(t, "static/player/boot.js"))
	if !regexp.MustCompile(`addEventListener\("player:rerender",\s*\(\)\s*=>\s*route\(\)\)`).MatchString(boot) {
		t.Error("boot.js does not call route() from its player:rerender listener itself")
	}
	before, _, found := strings.Cut(jsFunctionBodies(boot)["route"], "clearVariantRefresh();")
	if !found {
		t.Fatal("boot.js's route() does not call clearVariantRefresh, so a press would stand on every page")
	}
	if late := regexp.MustCompile(`\bawait\b|\.then\(|setTimeout|queueMicrotask|requestAnimationFrame`).FindString(before); late != "" {
		t.Errorf("boot.js's route() waits (%s) before it calls clearVariantRefresh: the panel's flag is down by then, "+
			"and every redraw drops what became of a press", late)
	}
}
