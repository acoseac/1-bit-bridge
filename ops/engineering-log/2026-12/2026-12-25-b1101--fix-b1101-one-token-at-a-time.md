## 2026-12-25 — B1101: one new token at a time, each under its own heading

A pairing and a token rotation show what the bridge answers in one dialog (`pair-dialog`, `layout.html`), on the
Devices page and on the dashboard.

- **One function shows a token**, `showPairToken` in `app.js`: Generate and Rotate hand it the answer and a
  heading of their own. It fills the QR, the URL, the token, the fingerprint and the other addresses, sets the
  heading, shows the result step, and opens the dialog unless it is open. The pairing's heading is the one
  `layout.html` renders, and the test reads it there.
- **One mint or rotation is out at a time on the whole page.** `pairTokenOut` is set just before the request
  and cleared in a `finally`. Pair manually, the checklist's Phone line, Generate and Rotate ask it first,
  Rotate before its question. While it is set they say in one sentence that the bridge has not answered yet,
  and do nothing else.
  Approving a device's own pairing request is not one of them: that token goes to the device, never to this
  dialog.
- **The mark is the script's, and the dialog is looked up as the answer comes**: a navigation inside the
  console replaces `<main>`, the dialog in it, and keeps the script. So the page that is up by then shows the
  token. A page without the dialog names the device by its name and its ID and says that rotating its token
  gives a new one: on the Devices page, or, where the home-network socket served the page, from the bridge's own
  machine or over an SSH tunnel to it. No such sentence carries a token.
  A bridge with no address a phone can dial refuses that rotation and says which setting to make, as before.
- What a failure says and what closing the dialog does are as they were. No template and no handler changed.

An earlier form of this change, 217 lines of `app.js`, was set aside for this one: 38 added, 22 removed.

### Tests and controls

`TestOneTokenAtATimeEachUnderItsOwnHeading` runs the shipped `initDevices` and `initStats` under node over pages
of plain objects, eight cases, each in a process of its own, since the mark outlives a page. The answers are the
handlers' own `pairResult`, a different value in every field. On 8ea2ba03, which this builds on, six cases are
red. "each write fails" and "closing the dialog" are green there: they hold what has not changed.

Each control was one change of the committed `app.js`, made on a copy, so the tree stayed as committed. Each was
red in the cases named and in no other:

- the heading set by the rotation alone: "a pairing after a rotation";
- the mark not asked in Generate, asked there before the browser is kept from sending the form, not asked in
  Rotate, or asked after Rotate's question: "a rotation out" and "a pairing out"; not asked by Pair manually and
  the Phone line, or not set by a rotation: "a rotation out" and "the page replaced by the dashboard"; not set by
  a pairing: "a pairing out"; cleared as a page is wired: "the page replaced by the dashboard";
- `showModal()` left out, one field not filled, or the first step left on show: the five cases that show a token
  whole; the result step not shown: those and "closing the dialog"; `showModal()` called on an open dialog too:
  "a pairing after a rotation";
- the mark cleared on success alone, in either write or in both, or set before Rotate's question or before
  Generate has found its form filled in: "each write fails";
- the elements looked up as the page is wired: both cases with a page replaced;
- the check for a missing dialog, the words for the home-network socket, the name or the ID left out, or the
  token put in the sentence: "the page replaced by one without the dialog";
- the reload on every `data-close` button, or on the dialog's `close` event: "closing the dialog".

The console was pressed once in headless Chromium 159 too, its own handler served by the package's test server
and each answer held in the browser until a step let it go: a rotation and a pairing after it, each kind of write
out while other controls are pressed, the dashboard and a page without the dialog entered meanwhile, Escape,
Cancel and Done. The headings, the tokens, the sentences and the reloads were as the cases want them. No write
that fails was pressed there, and that run is not committed.

### Checks

On go1.27.5 and node v24.22.3, linux/amd64, with the release tags: `gofmt -l` lists nothing, `go vet ./...` is
clean and `make docs-check` passes. `internal/admin` whole under `-race`, every listed test once, in shards:
1,433 pass, and one skips for want of a volume that folds letter case. Whole in one process without `-race` it
passes too, and so do all the other packages, `cmd/bridge` among them in shards. Without node the new test skips,
and under `CI` it fails. `make test` and `make build-all` were not run, and nothing was run on Windows or macOS.
