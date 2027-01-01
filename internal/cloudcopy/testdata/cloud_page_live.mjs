// The console's page /cloud pressed as its owner presses it, on a bridge that runs: the
// page, its scripts and every answer come from that bridge's console over HTTP. The tab is
// the one of the page's own tests, and its clock is moved by hand, so that the page asks
// again as often as the bridge needs to get on.
//
//   node cloud_page_live.mjs <the console's address> <what approves the code>
//
// prints what the page showed at each step, as one JSON object.

import http from "node:http";

import { Clock, Tab, faults, rendered, seen } from "../../admin/testdata/console_tab.mjs";

const [, , bridge, approve] = process.argv;
let busy = 0;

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

// press presses the one button that says words, once it is there and can be pressed.
async function press(words) {
  let found = [];
  await until(`the button ${words}`, () => {
    found = tab.$("#cloud").querySelectorAll("button").filter((b) => rendered(b) && !b.disabled && b.textContent === words);
    return found.length === 1;
  });
  tab.press(found[0]);
}

const showed = {};
await press("Sign out");
await press("Sign in");
await until("a code", () => screen().includes("This code runs out in"));
showed.code = screen();
await ask(approve);
await press("Make a plan");
await until("a plan", () => screen().includes("Copy 2 files"));
showed.plan = screen();
await press("Copy 2 files");
await until("the end of the copy", () => screen().includes("Copy something else"));
showed.end = screen();
console.log(JSON.stringify({ showed, faults }));
