## 2026-12-27 — B1858: the Devices page says when a token expires

On the Devices page a token that expires later read "Expires: just now". The cell was given `timeAgo`
(`templates/devices.html`), which says "just now" of every time ahead, on purpose: the times it was written for are
past, and lie ahead only by a clock's step or by rounding. Right after an expiry was set the page's script showed its
date, until the page was loaded again. A token that had expired read "3d ago", which does not say that it is over.

- **`pageDevices` works out the cell's text** (`expiresText`, `handlers_pages.go`) and carries it on the row beside
  `ExpiresAt`, out of the JSON of `/api/tokens`. An expiry ahead reads as its moment in UTC
  ("2027-01-26 00:04:39 UTC"). One that is past reads "expired" and then what `timeAgo` gives ("expired 3d ago"). No
  expiry reads never, as before, and so does a zero time, which the token store does not enforce.
- **The script names the zone of the time it shows** once an expiry is set. That time is still the browser's own, and
  in UTC, as the page shows it when loaded again, it can be another day.
- **When a token expires has not changed**, and neither has `timeAgo`. Its other uses in the templates (a token's
  creation and last use, the last update check, the last full scan) are of times the bridge stamped as they passed.

### Tests and controls

`TestPageDevicesRendersRealExpiry` asked only that the cell not say never, and "just now" met that. It now compares
the cell's whole text for an expiry 30 days ahead, for one 72 hours past and for a zero time, and reads which keys a
row of `/api/tokens` has. `TestAnExpiryJustSetNamesItsZone` runs the page's own Expiry… button under node in New
York's time, over the harness of `TestOneTokenAtATimeEachUnderItsOwnHeading`: the cell has the date and the time as
before and names the zone, and it reads never once the expiry is cleared. On 6dbc8ba4 both tests are red, the first
in all three cases: a zero time read never there too, without the `<em>` a token with no expiry has.

Each control was one change made on a copy of the tree, over 19 tests of the Updates panel and the Devices page:

- `timeAgo .ExpiresAt` back in the cell: the first test, in all three cases;
- no look at whether the expiry is past, or none for a zero time: the first test, in that one case;
- the text put into the JSON: the first test, at the keys, in all three cases;
- no zone named by the script: the second test alone.

The page was looked at in headless Chromium 159 too, on a throwaway bridge on loopback, with the browser in New
York's time. An expiry just set read "1/25/2027, 7:04:39 PM EST", and "2027-01-26 00:04:39 UTC" once the page was
loaded again. At a phone's width that text takes two lines, and the page does not run sideways. That look is not
committed.

### Checks

On go1.27.5 and node v24.24.0, linux/amd64, with the release tags: `gofmt -l` lists none of the changed files,
`go vet ./internal/admin` is clean, and `make docs-check` passes. `internal/admin` whole passes without `-race`:
1,435 tests pass, and one skips for want of a volume that opens a folder under another spelling. `make test` and
`make build-all` were not run, and nothing was run on Windows or macOS.
