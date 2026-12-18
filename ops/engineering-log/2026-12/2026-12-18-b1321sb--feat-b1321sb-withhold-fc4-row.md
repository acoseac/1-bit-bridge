## 2026-12-18 — B1321SB: the HiBy FC4 row withheld until its iOS consent design lands

Branch `feat/b1321sb-withhold-fc4-row`, from local `main` at `0ae2287a8651d2610f60b9de2b92b86240a38d35`
(`0ae2287a`, #1693's merge), clean at the start; this checkout holds no `origin/main` and nothing was fetched. Its
catalog files (`internal/player/dacprofile/`, `scripts/dac-profiles/`, `ops/History-rules-dac-catalog.md`) are
`c6043b64`'s (#1694, B1460) byte for byte. The catalog row `hiby.fc4` (B1321, #1669; strict-only since B1448,
#1692; `ios.order` 30) leaves the catalog whole, and the two rows after it each move up one place:
`fiio.q1markii` from `ios.order` 31 to 30 and `questyle.m15i` from 32 to 31, nothing else of either. No other
row, generic name, known sibling or shared reference ID changes, nor the baseline, and no Go code outside tests.
At the base the catalog held 68 profiles, 32 with `ios` (30 of those with an empty match) and 84 known siblings;
now 67, 31 (29) and the same 84.

### Why

The iOS app pins the bridge's export byte for byte, and every export on main since #1669 carries `hiby.fc4`. The
iOS work that row needs, a DoP consent asked per connection, is held for a redesign. Meanwhile the FiiO Q1 Mark II
(#1680, B1340), the Questyle M15i (#1688 and #1690, B1420 and B1420V) and the Questyle M12i's second run (#1694,
B1460) are ready on iOS and cannot ship while the export carries the FC4. With the row withheld, the export is
exactly the one before it with the FC4's object removed, so the iOS re-pin (B1321S) takes those three and nothing
of the FC4. The row returns in one change, with the consent redesign ("Restoring the row", below). Its evidence
stays where it was recorded, in B1321's record (`2026-12-10-b1321--feat-b1321-hiby-fc4-row.md`) and B1448's
(`2026-12-16-b1448--fix-b1448-fc4-exact-name.md`), neither edited here.

The bridge's own player never read the row: it has no USB match, so it matched no unit, and the player reads no
`ios` projection (`TestAnIOSOnlyRowMatchesNoUnit`). Withholding it changes nothing the player does.

### The change

| File | Change |
|---|---|
| `internal/player/dacprofile/profiles.json` | the `hiby.fc4` object removed whole (`:2970-3025` at the base, 56 lines); `fiio.q1markii`'s `ios.order` 31 to 30 (`:2999` now) and `questyle.m15i`'s 32 to 31 (`:3057` now); `iosKnownSiblings` as it was, `HiBy FC1` and `HiBy FC4 with Display` among its 84 names (`:125-126`) |
| `scripts/dac-profiles/ios-export/DACCatalog.ios.json` | written by `ios-export`, never by hand: row 30, the FC4's object (`:1782-1839` at the base, 58 lines), gone, and nothing else |
| `scripts/dac-profiles/ios-export/main_test.go` | in `additions`: the FC4's row declaration and its comment removed, and its `strictOnly` entry, the AD1's and the Q1 Mark II's left; its two exact-name exceptions, `HiBy FC4` and `HiBy FC4 `, now `noMatch` beside `hiby fc4`, `HIBY FC4` and `Hiby FC4` (`:763`); the names' comment and the siblings' (`:720-723`, `:787`); the other ten declared rows as they were, the M12i's 250 ms PCM entry (B1460) among them, and `noMatch("HiBy FC1")` and `noMatch("HiBy FC4 with Display")` kept among the declared siblings (`:803-804`) |
| `internal/player/dacprofile/lint_test.go` | in `TestNoKnownSiblingReachesAModelRow`, B1321's two FC1 cases and B1448's restored-token case removed, the last replaced by a fixture case after the table (`:1075-1098`); in `TestARowWithNoPatternOrTokenIsMatchedByItsExactPortNameAlone`, the `hiby.fc4` entry removed; both doc comments (`:962-969`, `:1108-1113`) |
| `internal/player/dacprofile/dacprofile_test.go` | `hiby.fc4` out of the IDs `TestAnIOSOnlyRowMatchesNoUnit` holds by name (`:408`) and out of its doc comment (`:380-382`) |
| `ops/History-rules-dac-catalog.md` | lines 7, 11 and 13 alone: each fact of the FC4 they stated in the present tense now says from when until when it held and what holds since B1321SB, two rows are declared strict-only, and line 11 names this record; the history stands |

`.claude/rules/dac-catalog.md` does not name the FC4 and stays as it was.

### The lint cases removed, and what holds each rule now

Each removed case pinned a general rule of the lint or the strict matcher on the FC4's row. Of the three removed
from `TestNoKnownSiblingReachesAModelRow`, two are held by a case on another row already in its table, and the
third, whose shape no catalog row has without the FC4, by a fixture; the entry removed from
`TestARowWithNoPatternOrTokenIsMatchedByItsExactPortNameAlone` is held by the Q1 Mark II's entry beside it.

| Removed case (at the base) | The rule | Held now by |
|---|---|---|
| `TestNoKnownSiblingReachesAModelRow`, "the FC1's name as the FC4's port name" (B1321, `lint_test.go:1049-1051`) | a known sibling's name given to a model row as a port name, which the strict matcher takes before any token and no excluded token rules out, is refused | "a Kiwi Ears sibling's name as the AD1's port name" (`:994-996`): the same mutation on the AD1, a row with no legacy pattern and no token, as the FC4's was; and the table's other port-name cases ("a sibling's name as the model's port name" and the rest) |
| `TestNoKnownSiblingReachesAModelRow`, "the FC4 given HiBy FC as a token, which the FC1's name holds" (B1321, `:1052-1054`) | a row with no token given one that a known sibling's name holds is refused, by its token | "the AD1 given its maker's name as a token" (`:997-999`): the AD1, which has no token, given `Kiwi Ears`, which the sibling `Kiwi Ears Coda` holds |
| `TestNoKnownSiblingReachesAModelRow`, "the FC4 given back its old token, HiBy FC4, which the FC4 with Display's name holds" (B1448, `:1067-1069`) | a row whose port name is long enough for a token, with no legacy pattern and no token, beside a known sibling whose longer name opens with that port name, is refused once given its own port name as a token | the fixture case after the table, "a row given its own port name as a token, which a longer sibling's name opening with it holds" (below) |
| `TestARowWithNoPatternOrTokenIsMatchedByItsExactPortNameAlone`, the `hiby.fc4` entry (B1448, `:1113`) | a row with no legacy pattern and no token, its port name long enough for a token, is matched by that port name alone, trimmed and its case kept, and its other cases and a longer name opening with it by no row | the `fiio.q1markii` entry: `FiiO Q1 `, long enough for a token, `FiiO Q1 ` and `FiiO Q1` answered with the row by its port name, and `fiio q1`, `FIIO Q1`, `Fiio Q1` and `FiiO Q1 Mark II` with no row; beside it the `kiwiears.ad1` entry, whose port name, `AD1`, has no trailing space, as the FC4's had none, `AD1 ` with one answered with the row |

The fixture is `iosPair()`'s first row (`fixture.alpha`), given the FC4's shape under names of its own: the port
name `FIXTURE Alpha`, no legacy pattern, no token and no excluded token, and one known sibling, `FIXTURE Alpha with
Display`. It lints clean (a problem then fails the case at once); the strict matcher (`strictHits`) answers
`FIXTURE Alpha` with `fixture.alpha` by its port name and `FIXTURE Alpha with Display` with no row, so the exact
match leaves the sibling out; and given `FIXTURE Alpha` as a token, the lint refuses it. The words it wants differ
from B1448's case in the profile's ID and the sibling's name alone; the problem the lint's sibling check
(`lint.go:839`) writes for it reads:

```text
profile fixture.alpha: the known sibling "FIXTURE Alpha with Display" reaches this model row through the strict matcher, by its token
```

### The export

Written after the catalog changed, from the repository's root, by
`go run -tags ts_omit_webclient,ts_omit_debugeventbus ./scripts/dac-profiles/ios-export`; `-check` then:

```text
scripts/dac-profiles/ios-export/DACCatalog.ios.json: sha256 c011eb1328b57d3205dd2b5385c0d6ef5aa857238b3bdff0600d61adf28a531b
the same as a fresh export of the catalog
```

Its git blob is `4b684cbb5248898eade491e79199d4c2f46d00f8`; it is 44,003 bytes, 1,932 lines and 31 rows. The
export at the base (SHA-256 `3ddfee88dcbec5555b3e2a93da344bf677501edb98d52a91350082b25b4329e0`, 45,321 bytes,
1,990 lines, 32 rows) with its lines 1782-1839 cut, the FC4's object and the comma after it, equals it byte for
byte, and parsed, it equals the base's with row 30 removed: every top-level key, and every other row in its order,
the same. The export carries no order, so the two rows that moved up differ in nothing but their place.

### Restoring the row

The row comes back in one change, with the iOS consent redesign, and that change carries all of the following;
every line number is at `11784bb27` (#1692's merge, B1448).

1. **The row.** `git show 11784bb27:internal/player/dacprofile/profiles.json`, lines 2970-3025: the `hiby.fc4`
   object as B1448 left it (the same bytes at `0ae2287a`). It goes back after the last profile then, where each
   row added past the baseline has gone, and takes the next free `ios.order` after the last row then shipped: 32
   if no row has come since this change. Never 30 or 31, which the iOS re-pin gives the Q1 Mark II and the M15i. Its order is the
   only field that changes, unless the consent redesign changes another. Its place moves neither matcher: it has
   no legacy pattern, so the live matcher, which takes the first row in order, never takes it, and the strict
   matcher answers by one hit whatever the order.
2. **`scripts/dac-profiles/ios-export/main_test.go`.** The row's declaration, the element at `:635-663` (between
   the `}, {` lines at `:634` and `:664`), last among the declared rows, since they follow the export's order; its
   `strictOnly` entry (`:833`); in the names, its two exact-name exceptions (`:784-785`) and the `noMatch` of its
   three other cases (`:786`) in place of this change's `noMatch` of all five, after the names of the row then
   before it; and the names' and the siblings' comments as at `:726-749` and `:796-812`, the FC4's clause where
   its row then stands.
3. **`internal/player/dacprofile/lint_test.go`.** B1321's two cases in `TestNoKnownSiblingReachesAModelRow`
   (`:1049-1054`) and B1448's restored-token case (`:1067-1069`); the `hiby.fc4` entry of
   `TestARowWithNoPatternOrTokenIsMatchedByItsExactPortNameAlone` (`:1113`); and both doc comments, saying again
   what those hold (`:962-967`, `:1093-1098`). The fixture case may stay: it holds the shape whatever the catalog
   holds.
4. **`internal/player/dacprofile/dacprofile_test.go`.** `"hiby.fc4"` back in `TestAnIOSOnlyRowMatchesNoUnit`'s
   list, after `"questyle.m12i"` (`:409`), and in its doc comment (`:380`).
5. **The rest.** `ops/History-rules-dac-catalog.md` lines 7, 11 and 13 saying the FC4's facts in the present
   tense again, from the restoring change on; the export written by `ios-export` and checked with `-check`; and
   the iOS re-pin handed, with the consent design, what B1448's record lists under "The iOS re-pin" for this row:
   its strict-only declaration, its exact names, its other cases, its sibling and the legacy matcher.

### The iOS re-pin

B1321S copies the export as this branch merges it, byte for byte, and moves `sha256` to
`c011eb1328b57d3205dd2b5385c0d6ef5aa857238b3bdff0600d61adf28a531b`, `bridgeCommit` to this branch's full merge
commit on main, and `rows` to 31, together, in place of whichever export iOS pins before it (the one on main
before this change, B1460's, is `3ddfee88…`, 32 rows).

- No row is `hiby.fc4`. The name the FC4's port reported, `HiBy FC4`, with a trailing space and in three other
  cases (`hiby fc4`, `HIBY FC4`, `Hiby FC4`), is declared no row's to either matcher over this export, and the
  parity replays each.
- Whatever iOS declared for `hiby.fc4` from B1321's or B1448's handoff (a strict-only entry, its exact names, its
  other cases, its sibling) has no row to hold now and is iOS's to withdraw.
- The known siblings are never exported. The bridge keeps `HiBy FC1` and `HiBy FC4 with Display` among its 84,
  each declared a name neither matcher answers with a row.

The iOS repository was not read for this record, so nothing here says what iOS pins or declares now.

### Residual risk

- While the row is withheld, a unit reporting `HiBy FC4` is, to the export, an unknown DAC again, as it was before
  B1321; what iOS does with an unknown DAC is iOS's.
- The restoring change must take a new order (step 1). Taking 30 back would move the Q1 Mark II and the M15i
  down a place in every export after it, away from the places iOS pinned them at.

### Runs

On macOS arm64 as a non-root user. `go.mod` asks for Go 1.27.5, and the host holds Go 1.27.3 alone, with
`GOTOOLCHAIN=local` and `GOPROXY=off`, so the whole-module commands stop at once as written: `go vet ./...`,
`go test ./...` and `make fmt vet test build-all` (at its `go fmt ./...`, which rewrote nothing) each answered
`go: go.mod requires go >= 1.27.5 (running go 1.27.3; GOTOOLCHAIN=local)`. Every other `go` command ran on 1.27.3
with `-modfile` naming a copy of `go.mod` under the ignored `.tmp/`, whose `go` line alone says 1.27.3, beside a
byte-for-byte copy of `go.sum`; the tracked `go.mod` and `go.sum` are untouched. Four modules `go.mod` requires
are not in this host's module cache (`golang.org/x/net` v0.63.0, `modernc.org/sqlite` v1.64.0,
`tailscale.com` v1.106.4 and `github.com/quic-go/quic-go` v0.66.0), and nothing was downloaded: with the copy,
`go vet ./...` stopped at them (`module lookup disabled by GOPROXY=off`), and 40 of the module's 113 packages,
counting what their tests import, `cmd/bridge` among them, cannot be built here. Every run took the tags
`ts_omit_webclient,ts_omit_debugeventbus`, and every multi-package run the shared build slot.

- `-check`, before this record was written: exit 0, the SHA-256 above, "the same as a fresh export of the catalog".
- `go test -count=1 -v ./internal/player/dacprofile/ ./scripts/dac-profiles/ios-export/`: the catalog's package
  passed 32 tests, `TestNoKnownSiblingReachesAModelRow`,
  `TestARowWithNoPatternOrTokenIsMatchedByItsExactPortNameAlone` and `TestAnIOSOnlyRowMatchesNoUnit` among them,
  and skipped `TestTheKernelSeedIsThePinnedTags`, which wants a `-kernel-quirks` file, as at the base; the
  export's passed its ten tests and their ten subtests, `TestTheExportIsItsGolden`,
  `TestTheExportMatchesTheIOSBaseline`, `TestAnAddedRowAndEveryOtherRowKeepTheirOwnNames` and
  `TestEveryStrictOnlyDeclarationHoldsItsRow` among them.
- `gofmt -l` of the three test files, 1.27.3's (the pinned 1.27.5 gofmt is not on this host), listed nothing.
- `make docs-check`: ok. Before the first commit it read this entry, untracked then, beside the 206 entries it
  counts, which are the tracked ones; since that commit it counts 207, this one among them.
- `go vet` and `go test -race` over the 73 packages that build here ran on `3649bac0`, this branch's first commit,
  before the negative controls; both are in the section after this one.
- Not run here, for the four modules: `cmd/bridge`'s sweeps, the citation guard (`TestEveryCitedTestNameExists`)
  among them, whose test names this record, the History file and the three test files cite were checked by hand
  against the tree, each a `func` of a tracked test file; and `make test` and `make build-all`. CI's gate on the
  PR, on go.mod's toolchain, is the run of record for them.

### On the commit: the suite and the negative controls

On `3649bac0`, this branch's first commit, which holds every change of the branch outside this record (the commit
after it changes nothing but this record), as under "Runs": Go 1.27.3 with the copied modfile, the release tags and
the shared build slot.

- `go vet` over the 73 packages that build here: exit 0, nothing reported.
- `go test -race -count=1 -p 4 -timeout 45m` over the same 73, in three runs (the 13 under `internal/player/`; the
  37 other packages under `internal/` from `a` to `o`; and the 23 left, the rest of `internal/` and `scripts/`): 72
  packages passed. The 73rd, `scripts/third-party-licenses`, failed one test, `TestRealReleaseGraphEmbeds`, at
  `review_test.go:191`: `release toolchain must be go1.27.5 from go.mod; running go1.27.3`. Its `generate` compares
  the running toolchain with `go.mod`'s (`main.go:240-241`) before it lists any package of the release graph, so
  the failure is this host's toolchain and read nothing of this change; CI runs the test on 1.27.5.

Each control started from that commit with the tree clean, was put back with `git checkout HEAD --` on the files it
changed, and `git status --porcelain` answered nothing after it. Each went red as follows; a line number is the
commit's, but for a test file in the first control, which runs the base's.

1. **The base's tests over this catalog.** The three test files as at `0ae2287a` (`git checkout 0ae2287a8 --`), the
   catalog's package and the export's run whole. `TestAnIOSOnlyRowMatchesNoUnit` (`dacprofile_test.go:411`) and
   `TestARowWithNoPatternOrTokenIsMatchedByItsExactPortNameAlone` (`lint_test.go:1117`): "the embedded database
   holds no hiby.fc4 row"; `TestNoKnownSiblingReachesAModelRow` (`:1074`): the same, "or not "HiBy FC1" among the
   known siblings"; `TestTheExportMatchesTheIOSBaseline` (`main_test.go:1085`): "the export has 31 rows, the
   baseline 21 and the declarations 11"; `TestAnAdditionIsHeldToItsDeclaration` (`:1195`): its fixture row refused,
   "the export has 32 rows, the baseline 21 and the declarations 12";
   `TestAnAddedRowAndEveryOtherRowKeepTheirOwnNames` (`:1426`) and the three subtests of
   `TestALegacyPatternSharedWithAnAddedRowIsACollision` (`:1486`): "hiby.fc4 is declared past the baseline and not
   in the export"; `TestEveryStrictOnlyDeclarationHoldsItsRow` (`:1506`): "hiby.fc4 is declared strict-only and not
   in the export"; and `TestAStrictOnlyRowIsExemptFromTheLiveMatcherAlone` (`:1568`), its fixture row given order
   33, after the 32 rows the base's declarations count: "the iOS rows: 0 hold order 32, and the orders are 1 to 32,
   each once". So the base's tests do not pass over the catalog without the row.
2. **A row given the FC4's port name, for the strict matcher.** `questyle.m15i` given the port name `HiBy FC4`
   beside its own, in `profiles.json` (`:3064`) and in its declaration (`main_test.go:694`), so that only the FC4's
   names could object; `TestTheExportMatchesTheIOSBaseline`, at `main_test.go:1051`: for `HiBy FC4` and
   `HiBy FC4 `, the strict matcher's answer `{"known":{"id":"questyle.m15i","scope":"model","tier":"exact"}}` where
   the declaration's is `{"unknown":"noMatch"}`, and "the strict and live answers differ true, and its declaration
   says they differ false"; and the names the two matchers answer apart, `hiby fc4` and `hiby fc4 ` beside the
   eight permitted (the four corpus names, and the AD1's and the Q1 Mark II's exact port names).
3. **A row given the FC4's port name, for the live matcher.** `questyle.m15i` given the legacy pattern `HiBy FC4`
   beside its own, in `profiles.json` (`:3060`) and in its declaration (`main_test.go:692`); the same test, at
   `:1051`: "the export's first hit is "questyle.m15i", its declared live answer """, for `HiBy FC4`, `HiBy FC4 `,
   `hiby fc4`, `HIBY FC4`, `Hiby FC4` and the known sibling `HiBy FC4 with Display`.
4. **The sibling check kept to port names.** `lint.go:838` given `&& key == "port name"`;
   `TestNoKnownSiblingReachesAModelRow`, at `lint_test.go:1071`: each of its 15 token cases, "the AD1 given its
   maker's name as a token" among them; and at `:1097` the fixture case, the lint saying `[]` where it wants
   `"FIXTURE Alpha with Display" reaches this model row through the strict matcher, by its token`. Its 14
   port-name cases passed.
5. **The sibling check kept to tokens.** `lint.go:838` given `&& key == "token"`; the same test, at `:1071`: each of
   its 14 port-name cases, "a Kiwi Ears sibling's name as the AD1's port name" among them. Its token cases and the
   fixture case passed.
6. **The exact port name folded.** `lint.go:860`'s comparison given A to Z folded
   (`fold(strings.TrimSpace(n)) == fold(strings.TrimSpace(name))`);
   `TestARowWithNoPatternOrTokenIsMatchedByItsExactPortNameAlone`, at `lint_test.go:1145`: `ad1`, `Ad1` and `aD1`
   found the AD1's row, and `fiio q1`, `FIIO Q1` and `Fiio Q1` the Q1 Mark II's, each "by its port name", where it
   wants no row.
7. **The exact port name taken as a prefix.** `lint.go:860`'s comparison given
   `strings.HasPrefix(strings.TrimSpace(name), strings.TrimSpace(n))`; `TestNoKnownSiblingReachesAModelRow` and
   `TestARowWithNoPatternOrTokenIsMatchedByItsExactPortNameAlone`, at `lint_test.go:1064` and `:1115`: the embedded
   catalog no longer parses, "profile kiwiears.ad1: the known sibling "AD1 Pro" reaches this model row through the
   strict matcher, by its port name". So the catalog holds that rule by itself through its known sibling
   `AD1 Pro`, without the FC4's `HiBy FC4 with Display`.
