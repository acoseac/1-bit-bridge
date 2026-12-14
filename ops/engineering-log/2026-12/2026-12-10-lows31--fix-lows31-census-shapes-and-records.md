## 2026-12-10 — LOWS31: the census's committed shapes and four record corrections

Branch `fix/lows31-census-shapes-and-records`, from main `bc1b7c27069af77a3da7ccafeeda93bb4b16aead` (#1669). Commits: `dd9a26bf`,
the census, test-only; this record's, which corrects four records in place (B1283's, backlog B1319; B1245's; LOWS30's; one line
number of B1321's) and qualifies one provenance sentence of the DAC catalog. No production line changes, and the iOS export's
bytes do not move. Runs: Linux x86_64 (Ubuntu 26.04), Go 1.27.5 by its toolchain's own `bin` first on the path with
`GOTOOLCHAIN=local` (`GOTOOLCHAIN=go1.27.5` cannot verify the toolchain offline here: "checksum database disabled by
GOSUMDB=off"), tags `ts_omit_webclient,ts_omit_debugeventbus`, TMPDIR the checkout's `.tmp`, on disk.

### Premises

- `cmd/bridge/output_play_events_test.go`, 1267 lines: `typeBase` (`:141-154`) strips the three shapes, and no committed test
  exercised them (T0: with all three removed, through an overlay of the test file, the census test passed); `add` is `:93`;
  `methods` runs `:203-270`, not `:272`, its embed switch `:239-259` taking `~T` and unions at `:240` and sending the rest to
  `ref`, whose failure reports the interface unread (`:245-249`); an inner reason passes on unchanged through the embed
  (`:256-258`) and the alias or definition (`:267`); names alone are matched (`:235`, `:351-359`), and the engine's `Released`
  takes a `SessionID` (`internal/player/engine/events.go:44`). `types.ExprString` prints the inner literal as `interface{M()}`,
  which the brief spells with spaces.
- The B1245 record's `:22`, `:65`, `:305` and `:325` read as the brief gives them. At its base, `3551e207`, the wrapper passed a
  release's Pause on (`DeviceReleasedFrom`, `cmd/bridge/output_play_print.go:183-190` there), and the engine, unchanged since
  (`git diff 3551e207 bc1b7c27 -- internal/player/engine/` is empty), refuses a release naming another Pause at
  `transport.go:1711`, B782's check (#1623, `f57f3239`).
- The B1283 record's retry sentence is `:324`, its v1.64.0 cites read as it gives them (`rows.go:157-159`, `:161-163`,
  `rows_go127.go:27-29` among them); "The bridge's order:" stands at `:360`, the order sentence at `:361-367`; `MarkEnriched`'s
  lines are as the brief gives them (`internal/manifest/store.go:3442`).
- The LOWS30 record's K5 line is `:84-88`, its run summary `:118-121`; `git cat-file -e <sha>^{commit}` passed for `8850b520`,
  `764ec6c3`, `91727945` and `d14c363b` (branch `fix/lows30-pause-timer-siblings`), no fetch needed.
- The B1321 record cites `main_test.go:633-657` at `:132`; the `hiby.fc4` element opens at `:634`, has its `ID` at `:650` and
  closes at `:658-659`, `:633` closing `questyle.m12i`'s evidence. `profiles.json:3024` ends its sibling clause "a unit reporting
  a name that holds HiBy FC4 taking this row".

### The census

(a) `TestTheCensusResolverReadsEachShapeAndNamesWhatItCannot` builds an `interfaceResolver` through `add` from source strings, one
probe package per row, and compares the methods, kind and reason `methods` answers over fifteen rows: rows 1-5 (a parenthesized
interface, the aliases of a one- and a two-argument instantiation, an embedded instantiation and an embedded instantiated
constraint), six type terms (`*int`, `[]byte`, `map[string]int`, `chan int`, `struct{}`, `func()`), an embedded interface literal
(unread), and three reasons met through `G[int]`, `G[T any] interface{ interface{ M() } }`, each wanting the outer key, the
instantiation as `types.ExprString` prints it, field tags dropped, and the inner reason whole, as
`probe.A names (G[int]): probe.G embeds interface{M()}`. (b) The
constraint case (`:243`) takes `*ast.StarExpr`, `*ast.ArrayType`, `*ast.MapType`, `*ast.ChanType`, `*ast.StructType` and
`*ast.FuncType` beside `~T` and unions. (c) `instantiation` (`:276-288`) puts the declaration's key, `embeds` or `names`, and the
instantiation as `types.ExprString` prints it, field tags dropped, before a reason that is not empty, where the embed or the
declared type, its parentheses taken off, is an instantiation; the embed (`:260`) and the alias or definition (`:270-271`) ask
it. (d) The comment above `readEngineEventsCensus`
(`:331-348`, eighteen lines, no doc comment) states each limit with its probe's outcome.

The probes ran one at a time on the unmutated tree, every byte restored and `git status --porcelain` empty after each. Silent is
green with a capability unforwarded or an assertion unread; loud is red.

- P1, "methods matched by name alone, an instantiated generic interface's included (the `Released(T)` case above)":
  `type G[T any] interface{ Released(T) }` in a temporary package, `type ProbeReleased = lows31probe.G[string]` in the engine.
  Predicted loud, falsely, one error, "the runtime half has no case for engine.ProbeReleased"; met.
- P2, "a promoted method on `*events` or `playEvents`": `*events` embedding a struct whose `ProbePromoted` it promotes, playback
  asserting `engine.ProbePromotedEvents`, predicted silent, met; `playEvents` promoting `ProbeCap`, which `*events` declares,
  predicted loud, falsely ("playEvents neither forwards engine.ProbeCapEvents (ProbeCap)", beside the true "the runtime half has
  no case"), met.
- P3, "a parenthesized receiver (`receiverName`, `:303-311`)": `func (v (*events)) ProbeParen()` compiles, and with playback
  asserting `engine.ProbeParenEvents`, predicted silent, met; `func (v (*playEvents)) ProbeCap()`, predicted loud, falsely, as
  P2's second, met.
- P4, "an uninstantiated generic interface, or a generic alias naming a type parameter (`type Id[T any] = T`)":
  `type ProbeGeneric[T any] interface{ Released(T) }`, predicted loud, falsely ("no case for engine.ProbeGeneric"), met;
  `type ProbeID[T any] = T` does not compile, as predicted ("cannot use type parameter declared in alias declaration as RHS"), so
  no census meets it; the nearest that does, `type ProbeGAlias[T any] = lows31probe.G[T]`, predicted loud, falsely, met.
- P5, "a dot-imported interface": `type ProbeDotEvents interface{ DotEvents }`, its file dot-importing the temporary package.
  Predicted loud, met: "engine.ProbeDotEvents cannot be read whole (... embeds DotEvents)".
- P6, "a type declared in a cgo file of an imported package (`load`, `:117-119`, reads `GoFiles` only; the engine's own files come
  through `parseGoDir`, `:322`, which this filter does not touch)": `CgoEvents` in a temporary file that imports "C", embedded by
  `ProbeCgoEvents`, run with `CGO_ENABLED=1`. Predicted loud, met: "... internal/lows31probe declares no CgoEvents".
- P7, "build-constrained files read together": `ProbeBuildEvents` in `lows31_probe_linux.go` (`ProbeBuild`, which `*events`
  declares there) and in `lows31_probe_other.go` under `//go:build !linux`, playback asserting it. Predicted silent, met: the
  later file's declaration stands.
- P8, "a parenthesized or composite assertion, or one through an alias type or a generic helper (`readEngineAssertions`, `:379`,
  matches direct selectors only)": `x.((engine.Events))`, `x.(interface{ engine.Events })`, an alias's and a generic helper's, in
  playback. Predicted silent, met; the control, `x.(engine.Events)`, predicted loud, met, naming the probe file's line.
- P9, "`playTee` taking no `engine.NativeLifecycle`": playback asserting `engine.NativeLifecycle` directly. Predicted silent, met:
  it reads as an interface `*events` does not take, and the census does not check whether the tee implements it.

### Corrections

Each in place, every original quoted as it read at `bc1b7c27`, line counts by `git diff --numstat`. **B1283, backlog B1319**
(`2026-12-10-b1283--deps-b1283.md`, 12 lines in, 5 out). The retry boundary, `:324`:

> An attempt that meets one has stepped nothing.

Now `:323-327` at `b181e329`: it holds for `stmt.exec`'s and `stmt.query`'s entry checks; `NextRow` and `ScanColumn` meet theirs after
`stmt.query` has stepped, and nothing is repeated then, `database/sql` retrying the query or exec call's own error
(`sql.go:1579-1589`; `:1676`, `:1746`, `:2653`, `:2797`), never a row error; and `MarkEnriched`'s one mutating statement,
its one `QueryRowContext(...).Scan` (`store.go:3488`), is attempted up to three times while the query's entry answers
`driver.ErrBadConn` (`QueryRowContext` through `QueryContext`'s `db.retry`: `sql.go:1846-1849`, `:1746-1749`), an ordinary
query error or a `driver.ErrBadConn` past the last attempt reaching `Row.Scan` before any row exists (`:3536-3538`), and once
`QueryContext` has returned `Rows` a row's error reruns nothing (`:3558-3567`); replayed with its original bound version, it
matches no row after a success, while a call again with the updated `Track` can write again. Evidence (v1.64.0, Go 1.27.5):
`stmt.go:112-114` before `:158`, `:169` and `:311-313` before `:363`, `:369`;
`Row.Scan` returns a row error as it is (`sql.go:3558-3567`); `markEnrichedSQL` sets `indexed_at` past every row's
(`store.go:3416`) under `WHERE path = ? AND indexed_at = ?` (`:3417`).

The copies, `:305-308`:

> Those bytes stay valid past the next `Scan`, `Next` and `Close`, and past the `Close` that ends `Row.Scan` (`sql.go:3553`); a
> destination scanned again on the next row (`store.go:3139`'s `raw`, among others) is given a new slice, and the last one is left
> as it was.

Now `:305-308`: "the bytes a destination keeps stay valid past `Next` and `Close`, the property verified, not that every value is
a fresh allocation". Evidence: `columnText` and `columnBlob` copy (`conn.go:314-338`, `:285-301`), but a NULL sets nil
(`convert.go:357-362`) and a value of no bytes holds none; `store.go:3139`'s `raw` is a loop's own.

The close order, the sentence at `:361-367` that says less than the code shows:

> Every function that owns a `sql.Tx` and prepares on it defers `Rollback`, then the statement's `Close`, and commits in its body
> (`favorites.go:65-157`, `history.go:29-70`, `dupe_stamps.go:71-159`, `playlist_files_store.go:107-163`,
> `sample_format.go:683-733`, `smartplaylist_queries.go:100-136` and `:254-306`, `store_upnp_routing.go:75-118`, and
> `store.go:3725-3793`, `:3854-3957`, `:3963-3988`, `:7152-7340` and `:7349-7448`): the commit closes the statement before the
> connection goes back, and a return before it closes the statement first, the deferred `Close` running before the deferred
> `Rollback`.

Kept, and followed now (`:370-374`) by both orders of a cancellation and the closed connection: `Tx.awaitDone` rolls back on a
goroutine of its own (`sql.go:1930`, `:2214-2227`), so the deferred `Close` can come first; or its rollback wins `done`
(`:2332-2334`) and, the driver's succeeding, closes the statements before the connection goes back (`:2352-2354`, `:2358`), a
later `Stmt.Close` answering nil (`:2897-2899`); or it loses that race. A commit or a rollback answering `driver.ErrBadConn` skips
`closePrepared` (`:2320-2322`, `:2352-2354`); on a closed connection the statements are finalized already, `conn.Close` finalizing
them (`conn.go:1134-1137`) before `c.db = 0` (`:1148`).

**B1245** (`2026-12-10-b1245--fix-b1245-output-play-installation.md`, 12 lines in, 7 out). `:22`, in:

> Hearing no installation, that engine never set `hasCurrent`, `currentNative` or `holder` (`events.go:134`): none of B782's,
> B1234's or B1255's checks applied there, and its pause deadline and its release ledger followed what the chain's head reported
> (the fallbacks of `native()` and `effectivePauseRelease`) rather than the sink installed last.

Now `:21-26`: B782's check of a release's Pause applied (`transport.go:1711`), none of those needing the holder or the
installation, B1234's and B1255's (`transport.go:1701`, `:1714`; `events.go:143-152`), did. `:65`, in:

> In the tool the release is the plain `Release`, `playTee` taking no `NativeLifecycle`, so the backend makes its own token,
> generation 1 and Immediate (`session.go:1925-1926`), and the engine's ledger token is generation 1 too (`transport.go:678`):
> `onRetiring` takes the cutoff, then holds each event of the report to the prefix the cutoff accepted, as serve's engine does.

And the claim it made for the first commit's forwarding, `:66-67`:

> Not forwarded, the report reached the tool's engine as ordinary events, which crossed into a ledger with no cutoff unbounded
> (`ordinaryRetiring`).

Now `:67-70`: the prefix holds the details, audible and position events, and a fault is recorded whether or not its occurrence is
in it (`internal/player/engine/native.go:225-226`, beside the prefix check `:199-206`), "its fault is recorded either way".
`:305`, in:

> An instantiation, of one argument or more, takes its base's kind: a base interface it reads gives its methods, with no reason; a
> base it cannot read leaves the interface unread, naming the instantiation; a base that is no interface is none when declared,
> and a type term, so a constraint, when embedded; a base constraint is a constraint.

Now `:307-312`: the reason named the instantiation only where `ref` could not resolve the base (the census's `:247`, `:265` at
`bc1b7c27`); where it did, the inner reason stood alone (R1 shows it), until this branch's `instantiation`.

**LOWS30** (`2026-12-10-lows30--fix-lows30-pause-timer-siblings.md`, 9 lines in, 6 out). K5, `:84-88`:

> K5, the three names given as port names to `chord.qutest` (two) and `mytek.brooklyn.dac.plus`: "every test loading the catalog
> through `Default` fails on one error naming the three, each by its port name; `TestTheKernelSeedIsThePinnedTags` skips before
> its load (no `-kernel-quirks` file, `internal/player/dacprofile/kernel_test.go:489`); the rest pass". Met: dacprofile 13
> failures, 19 passes and 1 skip; ios-export 9 failures and 1 pass; each failure on those three problems alone.

Now `:84-89`: the prediction LOWS30's brief gave, verbatim, then "Met, with one exception: `TestTheKernelSeedIsThePinnedTags`
skips before its load". The run summary, `:120-121`:

> The runs above, on `8850b520` and `764ec6c3`, with cmd/bridge's four source guards and docs-check before each commit. This
> commit's gate is in the PR's body: no record holds its own commit's runs.

Now `:121-124`: the two SHAs scoped to the red runs and the first controls; K8 first on `91727945` (the record's own `:104`); the
later controls and repeats with the fix staged and uncommitted (`:111`); the clean gate on `d14c363b`, a clean tree, as its PR
body's gate section shows.

**B1321** (`2026-12-10-b1321--feat-b1321-hiby-fc4-row.md`, 1 line): `:132`'s `main_test.go:633-657` is now `main_test.go:634-659`.
The catalog (`profiles.json:3024`, 1 line): "a unit reporting a name that holds HiBy FC4 taking this row" now ends "unless another
row also matches it", the B1321 record's words (`:235` at `b181e329`). The export test's two matchers, asked through a scratch test laid over
the package with `go test -overlay` before and after (M1, M2), answer alike: `HiBy FC4 JM98MAX 2` is the strict matcher's
`hiby.fc4`, by its token, and the live matcher's `jcally.jm98max`; `HiBy FC4 QX13` the strict matcher's `ambiguous` and the live
matcher's `fiio.qx13`. `-check` printed sha256 `5e6599de95fe2c77d701a3268d69825f06f1997a4c171a422866177098393c43` at `bc1b7c27`
and after (X1).

### Red first

R1, the resolver test before (b) and (c), predicted "rows 1-4 pass ...; each of the six type-term rows fails on its unread reason
...; the embedded interface literal row passes ...; each of the three diagnostic rows fails, its reason the inner one alone ... so
6 + 3 = 9 subtests FAIL and 6 PASS", the prediction as written, whose "rows 1-4" are rows 1-5, the five shapes it lists; its tally
counts the resolver test's subtests, 6 PASS the five shape rows and the embedded interface literal, 9 FAIL the six type terms and
the three diagnostic rows. Met. With (b), (c) and (d) all fifteen passed, beside every `TestOutputPlay*`, the census
test and cmd/bridge's four source guards.

### Controls

On `dd9a26bf`, each predicted in writing first, the resolver and census tests run, then
`git checkout HEAD -- cmd/bridge/output_play_events_test.go` and the status empty:

- K1, the `*ast.ParenExpr` case deleted: "two rows fail", the parenthesized interface and the parenthesized alias of an unreadable
  instantiation, the census test passing; met. The brief's "row 1 fails" missed the second, which parenthesizes too, as the rows'
  shapes showed before the run.
- K2, the `*ast.IndexExpr` case: "six rows fail, every row over a one-argument instantiation", the census test passing; met.
- K3, the `*ast.IndexListExpr` case: "one row fails", the two-argument alias, the census test passing; met.
- K4, `*ast.ArrayType` dropped: "one row fails, "a slice term""; met.
- K5, the alias site's prefix dropped: "two rows fail", the alias and the parenthesized alias; met.
- K6, the embed site's: "one row fails, "an embedded unreadable instantiation""; met.
- K7, the instantiation judged before its parentheses come off: "one row fails", the parenthesized alias; met.

### Runs

B0 (the census at `bc1b7c27`), T0, P1-P9, R1, the green run, K1-K7, M1, M2, X1 and gate.yml's `:589` catalog tests, each a focused
`go test` with `-count=1`, or for X1 a `go run` of the export's `-check`, which takes no `-count`, on this host as above. The gate
on this record's commit is in the PR's body: no record holds its own commit's runs.
