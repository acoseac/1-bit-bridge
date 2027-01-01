// The console's page /cloud pressed as its owner presses it, on a bridge that runs: the
// page, its scripts and every answer come from that bridge's console over HTTP. A window is
// the tab of the page's own tests, and its clock is moved by hand, so that the page asks
// again as often as the bridge needs to get on.
//
//   node cloud_page_live.mjs <the console's address> way <what approves the code>
//   node cloud_page_live.mjs <the console's address> folder <what adds a library folder>
//   node cloud_page_live.mjs <the console's address> windows <what has the library answer>
//
// prints what came of it as one JSON object.

import http from "node:http";

import { Clock, Tab, faults, rendered, seen } from "../../admin/testdata/console_tab.mjs";

const [, , bridge, scenario, next] = process.argv;

const ask = (url, { method = "GET", headers = {}, text = "" } = {}) => new Promise((resolve, reject) => {
  const from = method === "GET" ? {} : { origin: "http://127.0.0.1:7789" };
  const request = http.request(url, { method, agent: false, headers: { ...headers, ...from } }, (answer) => {
    const parts = [];
    answer.on("data", (part) => parts.push(part));
    answer.on("end", () => resolve({ status: answer.statusCode, headers: answer.headers, text: Buffer.concat(parts).toString() }));
    answer.on("error", reject);
  });
  request.on("error", reject);
  request.end(text);
});

const sources = {};
for (const path of ["/static/app.js", "/static/cloud.js"]) sources[path] = (await ask(bridge + path)).text;

// open opens the page in a window of its own. Its clock goes on only while somebody waits
// there for something: until then it is a window that has not looked again yet.
async function open() {
  let busy = 0;
  const clock = new Clock(Date.UTC(2000, 0, 1)); // the bridge's, in these tests
  const tab = new Tab({
    clock,
    sources,
    url: "/cloud",
    html: (await ask(`${bridge}/cloud`)).text,
    net: async ({ method, path, query, headers, text }) => {
      busy++;
      try { return await ask(`${bridge}${path}?${query}`, { method, headers, text }); } finally { busy--; }
    },
  });

  async function settle() {
    for (let calm = 0; calm < 3;) {
      await new Promise((go) => { setTimeout(go, 1); });
      tab.render();
      calm = busy ? 0 : calm + 1;
    }
  }

  const screen = () => seen(tab.$("main"));

  // until moves the page's clock on until the page has what, for ten seconds of this host's.
  async function until(what, has) {
    await settle();
    for (const last = Date.now() + 10_000; !has();) {
      if (Date.now() > last) throw new Error(`the page does not come to ${what}: ${screen()}`);
      await clock.move(500, settle);
    }
  }

  // offered is the one button that says words, where it is there and can be pressed.
  function offered(words) {
    const found = tab.$("#cloud").querySelectorAll("button").filter((b) => rendered(b) && !b.disabled && b.textContent === words);
    return found.length === 1 ? found[0] : null;
  }

  // press presses it, once it is there, and waits for the answer.
  async function press(words) {
    await until(`the button ${words}`, () => offered(words));
    tab.press(offered(words));
    await settle();
  }

  return { screen, until, offered, press };
}

const MAKE = "See what would be copied";

// way is the whole way, from a sign-out to the end of a copy.
async function way() {
  const page = await open();
  const showed = {};
  await page.press("Sign out");
  await page.press("Sign in");
  await page.until("a code", () => page.screen().includes("This code runs out in"));
  showed.code = page.screen();
  await ask(next);
  await page.press(MAKE);
  await page.until("a plan", () => page.screen().includes("Copy 2 files"));
  showed.plan = page.screen();
  await page.press("Copy 2 files");
  await page.until("the end of the copy", () => page.screen().includes("Copy something else"));
  showed.end = page.screen();
  return { showed };
}

// folder presses for everything on a page that was drawn before a library folder was added.
async function folder() {
  const page = await open();
  await page.until("the choice", () => page.offered(MAKE));
  const showed = { choice: page.screen() };
  await ask(next);
  await page.press(MAKE);
  await page.until("the figures", () => page.offered("Choose something else"));
  showed.plan = page.screen();
  return { showed };
}

// windows has two of them open on one bridge. While the first shows a plan or a copy, somebody
// cancels that in the second and brings another one into the same state there. What is then
// pressed in the first was meant for the one before. Each row is that other one as the bridge
// has it before the press and after, and after the next press on what the first shows then.
async function windows() {
  const second = await open();
  const ON = ["Cancel", "Choose again", "Copy something else"];

  // brings has the second cancel what stands, and bring one of its own into state.
  async function brings(state) {
    for (;;) {
      await second.until("a way on", () => [MAKE, ...ON].some(second.offered));
      if (second.offered(MAKE)) break;
      await second.press(ON.find(second.offered));
    }
    await second.press(MAKE);
    if (state === "making") return;
    await second.press("Copy 1 file");
    if (state === "paused") await second.press("Pause");
  }

  const rows = [];
  for (const [state, button] of [["making", "Cancel"], ["running", "Pause"], ["paused", "Resume"], ["paused", "Cancel"]]) {
    await brings(state);
    const first = await open();
    await first.until(`the button ${button}`, () => first.offered(button));
    await brings(state);
    const stands = async () => {
      const { text } = await ask(`${bridge}/api/cloud-copy/${state === "making" ? "plan" : "copy"}`);
      const { state: is, id, planId, startedAt } = JSON.parse(text);
      return [is, id ?? planId, startedAt ?? ""].join(" ");
    };
    const row = { press: `${button} on ${state}`, before: await stands() };
    await first.press(button);
    Object.assign(row, { after: await stands(), says: first.screen() });
    if (first.offered(button)) await first.press(button);
    rows.push({ ...row, then: await stands() });
    if (state === "making") await ask(next);
  }
  return { rows };
}

console.log(JSON.stringify({ ...await { way, folder, windows }[scenario](), faults }));
