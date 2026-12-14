## 2026-12-11 — LOWS32: LOWS31's carried Lows

Branch `fix/lows32-carried-lows`, from main `795df41645e118c47183d13d23752e15614d9f93` (#1668). Commits: `c29a91d0`, the
census's comments, test-only; this record's, which corrects three records in place: LOWS31's, B1321's and B1283's. No
production line changes. Runs: Linux x86_64 (Ubuntu 26.04), Go 1.27.5 by its toolchain's own `bin` first on the path with
`GOTOOLCHAIN=local`, tags `ts_omit_webclient,ts_omit_debugeventbus`, TMPDIR on disk.

### Premises

Each read at `795df416`; all five hold.

1. The LOWS31 record (`2026-12-10-lows31--fix-lows31-census-shapes-and-records.md`) names "rows 1-4" at `:35` before the
   five shapes of test rows 1-5 (`cmd/bridge/output_play_events_test.go:827-831`), and again at `:174`, in its Red first
   section, inside the quoted R1 prediction, which is that prediction as written (it listed the same five shapes as "rows
   1-4"); R1's tally (`:174-176`) names the resolver test's rows and both failing groups, its error "rows 1-4", which
   covers only four of the five shape rows that passed; `:196-197` gives `-count=1` to every run it lists, X1
   among them, a `go run` of the export's `-check`, which takes none; `:74-75` says nothing holds the tee to a backend
   interface, where `cmd/bridge/output_play_reservations_test.go:57-60` type-asserts a legacy `playTee` to
   `engine.ReservationBackend` and fails if it opts in (`playTee` declares `OwnsOccurrenceReservations`,
   `output_play_print.go:38`).
2. The B1321 record (`2026-12-10-b1321--feat-b1321-hiby-fc4-row.md`) says at `:104` that the FC4 row's sibling clause
   "reads" as its fence (`:106-108`) quotes it, which is the clause as it read at #1669 (`bc1b7c27`); LOWS31 (#1671) made
   it end "unless another row also matches it" (`internal/player/dacprofile/profiles.json:3024`).
3. The LOWS31 record (`:86-88`, "unretried") and the B1283 record (`2026-12-10-b1283--deps-b1283.md`, `:325-326`, "through
   `QueryRowContext` (`:3488`) it does not retry") say `MarkEnriched`'s update is not retried. B1283's words are there, not
   at `:340`, whose "not retried" is the `missing_count` update's once its `Rows` exist, which stands; so the records this
   change edits are LOWS31's, B1321's and B1283's, beside this one. `MarkEnriched` calls `QueryRowContext(...).Scan` once
   (`internal/manifest/store.go:3488`). In Go 1.27.5's `database/sql/sql.go`, `QueryRowContext` (`:1846-1849`) calls
   `QueryContext`, whose `db.retry` (`:1746-1749`) runs the query's entry, `db.query` (`:1763-1770`: the connection's grab
   and the driver's query, before any `Rows`), up to three times while it answers `driver.ErrBadConn` (`:1579-1589`: with
   `maxBadConnRetries` 2, `:1577`, two attempts on `cachedOrNewConn`, then one on `alwaysNewConn`); `Row.Scan` returns an
   ordinary error, or a `driver.ErrBadConn` past the third attempt, before any row exists (`:3536-3538`), and a row's error
   once `Rows` exist (`:3558-3567`), rerunning nothing.
4. The census's stated limits, `output_play_events_test.go:331-348` (eighteen lines, a plain comment, a blank line before
   `readEngineEventsCensus`'s docblock), say of P9 at `:347-348`, not `:349-350`, "no backend interface is read"; the
   census reads `engine.NativeLifecycle` (C9 below).
5. Every census diagnostic prints its expression with `types.ExprString`: the embed branch (`:250`), the names branch, an
   alias or a definition (`:268`), and `instantiation` (`:284`). Go 1.27.5's `go/types/exprstring.go:217` ("ignore tag",
   in `writeFieldList`, `:195-219`, which the struct case calls, `:135-138`) leaves a field's tag out. The resolver test's
   table is `:821-842`.

### The census

`c29a91d0` changes comments alone. P9 (`:347-348`) now reads "the census reads that interface, and nothing checks that
playTee implements it (silent)"; the block stays eighteen lines, the blank line before `readEngineEventsCensus`'s docblock
kept.

Premise 5 takes the brief's (b), the narrowed guarantee. Its (a), `go/printer` with the file set at the three sites (A1
below: 17 lines in and 6 out over the rows alone, so not under the 15 lines the brief set either), keeps each tag but
changes four existing rows' messages, since `go/printer` prints the embedded interface literal `interface{ M() }` where those rows hold
`types.ExprString`'s `interface{M()}`: "an embedded interface literal" and the three diagnostic rows. `go/format.Node`
prints it the same, and both print a struct field with a tag over several lines (P0). So `instantiation`'s docblock
(`:276-279`) and the resolver test's (`:809-817`) now say the instantiation is named "as types.ExprString prints it, field
tags dropped", where they said "as written"; the embed and names branches, which claimed no form, print through
`types.ExprString` as before.

### The field-tag rows, run and not committed

No commit holds a red test, so the rows were laid over the test file with `go test -overlay`, the tree unchanged. Each
pair parses one probe package and declaration under the field tags `"a"` and `"b"`, and asserts that the two unread
reasons differ and that each shows its own tag: G, a resolved generic whose body cannot be read
(`type A = G[struct{ X int %s }]` beside the unreadable `G`); E, an unresolved embedded base
(`type E interface{ H[struct{ X int %s }] }`); L, an unresolved aliased base (`type A = H[struct{ X int %s }]`).

- N1, over `795df416`'s census: predicted "the fifteen rows pass; each pair fails all three assertions, G both
  `probe.A names G[struct{X int}]: probe.G embeds interface{M()}`, E both `probe.E embeds H[struct{X int}]`, L both
  `probe.A names H[struct{X int}]`; the census test passes". Met.
- A1, N1 with `go/printer` at the three sites: predicted "the pairs pass; four rows fail on their messages alone,
  `interface{ M() }` for `interface{M()}`, the embedded interface literal and the three diagnostic rows; the other eleven
  pass; the census test passes". Met. So (b) was decided before any commit: no commit adds or removes the rows, and K1,
  `types.ExprString` put back at the three sites, has no formatter to undo and is not run.

### Corrections

Each in place, every original quoted as it read at `795df416`, line counts by `git diff --numstat`.

**LOWS31** (`2026-12-10-lows31--fix-lows31-census-shapes-and-records.md`, 18 lines in, 10 out in `b8c3b7b8`, the squash
that brought these edits). `:35`, in:

> probe package per row, and compares the methods, kind and reason `methods` answers over fifteen rows: rows 1-4 (a parenthesized

Now "rows 1-5". `:39` and `:42`, in:

> instantiation as written and the inner reason whole, as `probe.A names (G[int]): probe.G embeds interface{M()}`. (b) The

> instantiation as written before a reason that is not empty, where the embed or the declared type, its parentheses taken off, is an

Now `:39-40` and `:43-45`, "as `types.ExprString` prints it, field tags dropped". `:75`, in:

> it reads as an interface `*events` does not take, and nothing holds the tee to a backend interface.

Now `:77`, "and the census does not check whether the tee implements it": the census reads `engine.NativeLifecycle` (C9),
and the reservations test above checks only that a legacy backend never opts in: its `legacy` subtest
(`cmd/bridge/output_play_reservations_test.go:56-61` at `b8c3b7b8`) passes where the tee does not assert as
`engine.ReservationBackend`, and fails only on one that does and opts in (`:58`); its `opt_in` case (`:31-55`, the check
at `:48-49`) is the forwarding evidence. `:87-88`, in:

> unretried, matches no row replayed with its original bound version after a success, while a call again with the updated `Track`
> can write again.

Now `:89-93`: the statement's one `QueryRowContext(...).Scan`, attempted up to three times while the query's entry answers
`driver.ErrBadConn`, an ordinary error or one past the last attempt reaching `Row.Scan` before any row, a row's error
rerunning nothing, and the replay with the original bound version as it stood. The Red first section, `:174-176`, in:

> R1, the resolver test before (b) and (c), predicted "rows 1-4 pass ...; each of the six type-term rows fails on its unread reason
> ...; the embedded interface literal row passes ...; each of the three diagnostic rows fails, its reason the inner one alone ... so
> 6 + 3 = 9 subtests FAIL and 6 PASS". Met.

Now `:180-184`: the prediction kept as it was written, its "rows 1-4" corrected beside it to rows 1-5, and its tally named,
6 PASS the five shape rows and the embedded interface literal, 9 FAIL the six type terms and the three diagnostic rows, as
that R1 run's log shows. `:196-197`, in:

> B0 (the census at `bc1b7c27`), T0, P1-P9, R1, the green run, K1-K7, M1, M2, X1 and gate.yml's `:589` catalog tests, each a focused
> `go test` or `go run` on this host as above, `-count=1`.

Now `:204-206`: `-count=1` on the `go test` runs, and X1, `go run ./scripts/dac-profiles/ios-export -check`, with none.

**B1321** (`2026-12-10-b1321--feat-b1321-hiby-fc4-row.md`, 7 lines in, 1 out). `:104`, in:

> the catalog, and `namesApart` nothing on the declarations. The `ios` line's clause on the siblings reads:

Now "read, at #1669 (`bc1b7c27`):", the fence as it was, and after it the clause's current words, `:110-114`, taken from
`profiles.json:3024`: the same but its end, "a unit reporting a name that holds HiBy FC4 taking this row unless another row
also matches it;".

**B1283** (`2026-12-10-b1283--deps-b1283.md`, 6 lines in, 3 out). `:325-327`, in:

> (`store.go:3442`) reads first (`storedYearRecordAt`, `:3457`), then makes one mutating statement, an `UPDATE` with `RETURNING` through `QueryRowContext` (`:3488`) it does
> not retry, stores the version it returns in `t.rowVersion` (`:3495`) and calls `noteLibrary` (`:3496`), which may read: that statement, replayed with its original bound
> version, matches no row after a success (`:3417`), while a call again with the updated `Track` uses the new version and can write again.

Now `:325-330`: one `QueryRowContext(...).Scan`, attempted up to three times while the query's entry answers
`driver.ErrBadConn` (`sql.go:1846-1849`, `:1746-1749`, `:1579-1589`), an ordinary error or one past the third attempt
reaching `Row.Scan` before any row exists (`:3536-3538`), a row's error rerunning nothing (`:3558-3567`); the replay with
the original bound version, and a call with the updated `Track`, as they stood. The passage LOWS31's record calls
`:323-327` now runs `:323-330`.

### Controls

On `c29a91d0`, predicted in writing first, the mutation made in the tree, the focused run, then
`git checkout -- cmd/bridge/output_play_events_test.go`, `git diff --exit-code` 0 and the status empty:

- K2, the embed path's prefix dropped (`unread = subUnread` for `unread = instantiation(key+" embeds", m.Type, subUnread)`,
  LOWS31's K6 again): "one row fails by its assertion, "an embedded unreadable instantiation", the inner reason alone where
  `probe.E embeds G[int]: probe.G embeds interface{M()}` is wanted; the other fourteen rows and the census test pass". Met,
  the failure the row comparison's (`:854`).
- K1 is the formatter's control and is not run (above).

### Runs

The focused run is `TestOutputPlaysEventWrapperForwardsEveryEngineCapability` and
`TestTheCensusResolverReadsEachShapeAndNamesWhatItCannot`: B0 at `795df416`, before any change, both passing with every
row; G1 on the edited census, with cmd/bridge's four source guards (`TestNoDocblockNamesAnotherDeclaration`,
`TestEveryCitedTestNameExists`, `TestNoBlankKeepers`, `TestEveryBackgroundGoroutineDrainsOnCleanup`), all passing; K2.
C9 is a scratch test laid over the package with `go test -overlay`, reading the census of the real engine:
`NativeLifecycle` is in it with `ReleaseNative` and `EscalateNative`, read whole, not taken by `*events`, no capability.
N1 and A1 are the overlays above. Each is a `go test` with `-count=1`; P0 is a `go run` of a scratch program printing each
expression through `types.ExprString`, `go/printer` and `go/format.Node`. The gate on this record's commit is in the PR's
body: no record holds its own commit's runs.
