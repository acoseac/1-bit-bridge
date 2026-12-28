## 2026-12-28 — B1839: turning Tailscale off says so when the built-in node stays on until a restart

Settings answered a change to `disabled` from the mode saved last, not from what the bridge runs. So it could say
"Saved." and "Disabled" while the built-in Tailscale node went on serving the library. The rule is in
`.claude/rules/config-lifecycle.md`, after "When a change cannot take effect, say so", and its reasons are in
`ops/History-rules-config-lifecycle.md`.

### On 99bbc566, which this builds on

`serve` builds one of the two at its start, the `cli` helper or the built-in node (`tsnet`), and never the other. The
console saves the mode as often as it is asked to, and no save starts or replaces either. The first and the last of these
were seen through the real `serve`, the other in the handler and the tile:

- **The node runs; `cli`, then `disabled`.** The second save was answered as live, and the node still answered
  `/v1/health` on its own listener. The owner believed that a door was closed, and it was open.
- **The node runs; `disabled` at once.** The save asked for a restart, but the tile said "Disabled" there too.
- **The helper runs; `tsnet`, then `disabled`.** The second save asked for a restart that was not needed, and the helper
  went on.

### Settled

- **What runs is asked of its owner.** `tailscaleAdminSource` holds both, so it answers from memory. The console gets that
  answer as `Deps.TailscaleRunning`, beside `TailscaleDisable`.
- **A node that is starting, or whose start failed, counts as running.** It is wired until the process ends. So the words
  say that the bridge "may stay reachable" through it, and never that it is on.
- **The helper is stopped after the save is published**, where it was before. A save that is refused stops nothing.
- **A wire left out of `serve` has a reason of its own.** Without that, forgetting to connect the new question would look
  like the built-in node's answer, and no test could tell the two apart.
- **The status says `disablePending`, and `mode` stays the saved one.** Everything that reads `mode` reads what it did.
- **A public bridge shows the tile while an off waits.** It hides it otherwise, but the built-in node works there.

### Left as it is

- Nothing stops the built-in node while the bridge runs.
- "Restart now" stays after the first of the two saves, although the second has undone the reason for it. The page
  remembers a pending restart until one happens, for every setting.
- A change back to the mode that still runs asks for a restart that is not needed.

### Tests

Eight tests have 25 cases: the handler for each of the three states and for a missing wire, a save refused once the
update's own function has run, the status and the question itself, the tile under node, and the real `serve` with a fake
node and with a fake helper. The first commit holds the 17 that compile without the new field and function, and the second
adds those two, unused, with the other eight cases. Before the fix 15 were red, each for the answer, the stop, the status
or the words that were wrong. Ten were green, since they hold what has to stay: the helper turned off directly, the refused
save, three statuses with no off to wait for, four of the tile's, and the question itself, which came with its own commit.

Two older tests changed, no assertion in either. `TestSettingsPatchTailscaleToDisabledFiresHotReload` and
`TestSettingsPatchTailscaleTsnetToDisabledRequiresRestart` now say which backend runs. The first one's comment said that
any change to `disabled` is live, and no longer does.

### Controls

Nine, each one change to the fix as committed, with the red cases written down first. Red were exactly those:

- the decision from the mode saved before: five of the handler's six rows, both with a missing wire, and both runs of
  the real `serve`;
- the helper stopped inside the update, before the save: the refused save, and the three rows in which the helper is
  stopped, by the settings it saw;
- the helper counted as running after its stop: the question itself;
- `TailscaleDisable` not wired in `main.go`: the real `serve` with the helper;
- `disablePending` never set: the two statuses with an off that waits, and the real `serve` with the node;
- "Disabled" before the new branch of the tile: its four rows with `disablePending`;
- `TailscaleRunning` not wired in `main.go`: both runs of the real `serve`, the node's by its reason alone;
- the new branch's error text not escaped: the row with markup in it;
- the public bridge's tile hidden as before: the row in which an off waits there.

### Checks

On go1.27.5 and node v24.24.0, linux/amd64, with the release tags and `-race`: every test of `internal/admin` (1,590 pass;
1 skips) and of `cmd/bridge` (2,053 pass; 7 skip), and the eight new ones ten times over. What skips wants root, a volume
that folds case, or TCP ports handed out in order. No failure and no race. `go vet ./...` is clean, and so are `go vet` of
both packages for Windows and for macOS, gofmt and `make docs-check`. `make test` and `make build-all` were not run.

The Settings page was looked at in headless Chromium too, over the real `serve` with the same stand-ins, on the old files
and on these:

- **The node runs; `cli`, then `disabled`.** The page said "Saved." and the tile "Disabled". Now the page asks for a
  restart and the tile says "Off after a restart". The node's own listener answered `/v1/health` both times.
- **The helper runs; `tsnet`, then `disabled`.** The page asked for a restart. Now it says "Saved." and the tile says
  "Disabled".

In that look the tile changed up to 30 seconds after a save, with the console's status feed. Since then a save of the
mode reads the status again at once, checked by its text alone and not in a browser. That look is not committed.

The review also found an older fault in the tile: the built-in node says it has a certificate and never when it ends,
and the Cert row read "expired NaN days ago (Invalid Date)". It now shows a dash.

### Not verified

No real tailnet: the node and the helper of these tests are stand-ins. A public bridge's tile ran under node, not in a
browser. Nothing was run on Windows or macOS.
