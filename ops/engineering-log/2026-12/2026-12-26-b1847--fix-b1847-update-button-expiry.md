## 2026-12-26 — B1847: the console's Install button goes into the Updates panel

When a release is found while the Settings page is open, the script makes the Install button
(`renderUpdateTile`, `app.js`). It put the button into the page's first `.panel-head .panel-actions`, which is
the Tailscale panel's. That panel is hidden on a public bridge and, in the default mode, on a host without the
`tailscale` command, so there the button could not be seen. Elsewhere it stood beside Re-mint cert. Those
actions say nothing of the bridge's supervision, so it read "Install & stop" on every bridge, and its question
said that the bridge would not start again by itself. The page loaded again had it in its place, painted by the
server.

- **The button goes into the actions that hold the page's own Check now**
  (`checkBtn?.closest(".panel-actions")`), first in the row, as on the first paint. They carry
  `data-supervised`, so its words and its question are again those of the bridge it stands on. A page without
  Check now gets no button.
- **What starts an install has not changed**: the reader's click, its question, and the two requests after it.
  No template changed.
- The other places where `app.js` takes the first match of a general selector were read against the templates.
  None hits an element of another panel.

### Tests and controls

The node harness of the panel answered the old selector with an element of its own, so it could not see this.
It now holds both panels' actions, the Tailscale panel's first, with `closest`, the children in their order and
`remove`, and a run says whether the bridge is supervised.

`TestTheUpdatesPanelShowsUpdateChecksOff` hands the panel seven frames, on a supervised bridge and on one that is
not. After each it reads which buttons the two panels hold, Install's words, its `data-supervised` and its click
listeners, and that no request was sent. On 6dbc8ba4, which this builds on, the four frames with a release on
offer are red in both runs, and no others.
`TestTheActionsThatHoldCheckNowSayWhetherTheBridgeIsSupervised` holds the harness to the page the server renders.
It is green there too, as it is meant to be.

Each control was one change made on a copy of the tree, over 18 tests of the Updates panel and the Devices page:

- the old selector: the first test, in the same eight frames;
- `data-supervised` taken off the Updates panel's actions in `settings.html`: the second test, in all four cases;
- the button put last in the row, "Install & restart" whatever `data-supervised` says, two listeners on the
  button, or the button left where it is once the release is gone or the checks are off: the first test alone;
- a second button for the same offer, or a request sent as the button is made: the first test and
  `TestACheckNowThatFailsKeepsTheRowsTheLastStatusRendered`.

The page was looked at in headless Chromium 159 too, on a throwaway bridge on loopback, with updates frames handed
to the page's own event stream. The button stood in the Updates panel before Check now, "Install & restart" on a
supervised bridge and "Install & stop" on one that is not, and the page sent nothing but GETs. Install was not
clicked, and that look is not committed.

### Checks

On go1.27.5 and node v24.24.0, linux/amd64, with the release tags: `gofmt -l` lists none of the changed files,
`go vet ./internal/admin` is clean, and `make docs-check` passes. `internal/admin` whole passes without `-race`:
1,434 tests pass, and one skips for want of a volume that opens a folder under another spelling. `make test` and
`make build-all` were not run, and nothing was run on Windows or macOS.
