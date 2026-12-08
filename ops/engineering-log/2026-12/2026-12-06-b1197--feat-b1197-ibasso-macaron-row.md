## 2026-12-06 — B1197: the iBasso Jr. Macaron joins the DAC catalog, DoP to DSD128

Branch `feat/b1197-ibasso-macaron-row`, from main `903f63d5934705dd69f38b409218816c39417748`
(#1636's merge, committed 2026-12-06). This clone has no `origin` remote, so `git fetch origin`
could not run: local `main`, at that commit and the newest main on the host, stood for
`origin/main`, and the branch, made at dispatch on it with a clean status, stood for
`git switch -c`. The base checks passed on it: `903f63d5` is `main` itself, both `git diff --quiet`
checks exit 0, and `git grep -inE 'macaron|macchiato'` over the catalog and its scripts exits 1
with no hit. At it: 63 profiles, 27 iOS rows ending with `fosiaudio.md3` at 27, the baseline's 21
rows and 6 declared past it, 65 known siblings; the frozen baseline holds 94 corpus names and 26
known siblings (SHA-256 `a91415f9…`). Commits: `fb40081f`, the row, its cases and the export;
`a36532af`, the refusal test's errors in rate order; `cb90dd9a`, two wordings of the row's `ios`
line, which is not exported; and this record's, with the long forms of two entries of
`.claude/rules/dac-catalog.md` brought up to date in `ops/History-rules-dac-catalog.md` (the
Macaron held by its ID; the known siblings 66; the sibling lint's two new cases). No entry's line
changes, nor the matchers, the lint's rules or the export's format. Every run: Go 1.27.3, the tags
`ts_omit_webclient,ts_omit_debugeventbus`, `-count=1 -timeout 30m` (the gate's `make test`,
`-timeout 45m`).

### The hazard

`Macaron` names no maker. Another DAC whose port reports exactly `Macaron` takes the row's exact
match, a longer name holding it takes its token and its legacy pattern, and nothing in a port's UID
tells them apart when the app matches. Such a DAC would get from this row the volume note's advice
to keep iOS at maximum, which on a DAC whose level follows the iOS slider means full level; a
go-ahead for DoP at DSD64 and DSD128, which a PCM-only DAC that takes the 176.4 or 352.8 kHz
carrier plays as noise; and the Macaron's PCM figures and its 250 ms wait after DoP. The search
below found no other unit reporting the name; the risk stays open for one that does, and the re-pin
keeps the app's low-volume warning.

### The submission

A schema-2 wizard run created 2026-12-06 at 09:40:49 UTC (app 2.3 (18), iOS 27.2.1). Its answers:
iBasso, Jr. Macaron, on USB-C directly, bus-powered, a volume control of its own, the iOS slider
not changing the level, 32 bits stated; its notes empty. Its port: `Macaron`, seven ASCII bytes
(`4d 61 63 61 72 6f 6e`), no space; route USBAudio, not reported as headphones, no
`matchedRegistryProfileID`; channel, output and maximum output counts all 2, labelled `Macaron 1`
and `Macaron 2`; no data sources, spatial audio or hardware voice-call processing; 44,100 Hz at
first, an IO buffer of 23.220 ms and an output latency of 1.043 ms. Its UID begins
`AppleUSBAudioEngine`, with `iBasso` in the manufacturer field and `Macaron` in the product field.
The submission stays outside the repository, its facts reached this branch through its intake, and
nothing here or in the row names a person.

### What was read for this record, 2026-12-06

- The registry on iOS `main`: not readable here. The iOS repository answered 404 to an
  unauthenticated request and no clone is on this host, so iOS main's SHA is unrecorded. The
  registry has been built from this catalog's export since B730 PR 2: at the base neither the
  export nor the frozen baseline (iOS 3145606a) holds either name, and both matchers answer each
  with no row. The re-pin looks it up on iOS main.
- iBasso's own page, `https://ibasso.cn/product/macaron`: not read. That host and its `www` name
  refused the connection on ports 443 and 80, the web archive holds no capture of the page, and
  iBasso's international site has none for the model (`https://ibasso.com/product/macaron/`
  answered 404, and its portable category lists no Jr. model). Its "Macaron Driver & APP" page,
  `https://ibasso.com/macaronappdrv/`, lists iBasso's UAC app and a "Win OS USB-DAC Driver for
  DC-series", and states no PCM or DSD figure. So no maker figure is recorded, and the statement
  falls back to the retailer.
- Headphone Zone's page, `https://www.headphonezone.in/products/ibasso-macaron` (HTTP 200; its
  JSON endpoint answered 429 a minute before): "It supports up to [an emoji] PCM 32bit/384kHz and
  native DSD256, ensuring compatibility with a wide range of high-resolution audio formats."; its
  specification chart, "PCM Support" "Up to 32bit/384kHz" and "DSD Support" "Native DSD256x"; its
  FAQ, "It supports up to PCM 32-bit/384kHz and native DSD256 formats for Hi-Res audio playback.";
  and "Dual Cirrus Logic CS43131" and "it includes two physical buttons to control volume with 100
  adjustment levels". The row quotes "PCM 32bit/384kHz and native DSD256", the fallback the
  intake gave, read again that day and unchanged.
- The public Linux hardware probes (linux-hardware.org): a search for `Macaron` finds one USB
  sound device, its vendor ID Savitech's, the USB bridge chip's maker, whose one probe, of
  2025-10-04, reads iManufacturer `iBasso`, iProduct `Macaron` and no serial: the descriptor the
  submission reported, observed on another unit. A search for `Macchiato` finds none, nor one for
  an iBasso vendor. Of the 51 devices under Savitech's vendor ID, one is named `Macaron` and none
  `Macchiato`; iBasso's others there are its DC line (`iBasso-DC03-Pro`, `iBasso-DC04-Pro`,
  `iBasso-DC-Series`, `IBASSO-DC-Series`).
- The Jr. Macchiato's firmware, from iBasso's "Macchiato Driver & APP" page,
  `https://ibasso.com/macchiatoapp/`: `MacchiatoV1.58.zip` (V1.5.8, listed for Jul 27th, 2026)
  and `Macchiato_V0.65.zip` (V0.65, Oct 20th, 2025), read in memory, nothing run. Each image holds
  two USB string descriptors, `Macchiato` and `iBasso`, and neither holds `Macaron`. So the
  Macchiato's product string is `Macchiato` by its firmware, and its port name `Macchiato` is
  inferred from it, no unit of it seen.
- The Windows driver the Macaron's page links, Savitech's Bravo-HD package of 2024-06-07: its one
  INF binds about 2,000 USB IDs, the Macaron probe's among them, under two descriptions, "Bravo-HD
  USB Audio Device" and "BRAVO-HD Device Control": no model name.
- General web search did not answer from here (one engine's challenge page, another's empty
  results), so nothing beyond these sources was searched for other units reporting `Macaron`.

### The row

`ibasso.jrmacaron`, named `iBasso Jr. Macaron`, maker `iBasso`, the catalog's first iBasso row,
order 28, appended after the MD3. iOS's alone: `match` empty, `native` and the top-level `timing`
null, `caveats` empty (so `hiddenMode` false: no report of a hidden mode), `dop`'s analogue and
raw-maximum lists empty. `ios.portNames`, `ios.legacyPatterns` and `ios.nameTokens` are each
`["Macaron"]`, the observed port verbatim, as the MD3's are its own; no excluded token, scope
`model`, no sibling note. Its two CS43131 chips and the shared driver say nothing of the model.

| Rate, carrier | The submission | Exported |
|---|---|---|
| DSD64, 176.4 kHz | 3 exact, 3 at the lock proxy, none refused, settle 400, 0, 0 ms; click then tone | heard, submission 2026-12-06 |
| DSD128, 352.8 kHz | 3 exact, 3 at the lock proxy, none refused, settle 400, 0, 0 ms; click then tone | heard, submission 2026-12-06 |
| DSD256, 705.6 kHz | 3 refused, `rateMatched` false throughout, no lock, no negotiated rate, no playback or answer | failed `carrierRefused`, submission 2026-12-06 |
| DSD512, 1411.2 kHz | no DSD attempt; the PCM sweep asked 1,411,200 Hz and read back 384,000 Hz, `passed` false | failed `carrierRefused`, submission 2026-12-06 |

All nine DSD attempts ran at iOS volume 0.3 with no under-run and no stall, and listening was
answered once a played rate. So `heardBitRates` [2822400, 5644800], `refusedBitRates` [11289600,
22579200], the legacy ceiling DSD128 (5,644,800, `dsd128`), and the DoP claim's source the
listening, `wizard submission 2026-12-06 (app 2.3 (18), iOS 27.2.1)`. Each refusal has a clause of
its own, worded as the intake gave the line. PCM: 44.1, 48, 88.2, 96, 176.4, 192, 352.8 and
384 kHz exact, and 705.6, 768 and 1411.2 kHz each read back as 384 kHz (settle 0 ms at 44.1 kHz,
150 ms on the other ten probes), so `maxRateHz` 384000; `bitDepth` 32, the submitter's figure,
which the retailer's "PCM 32bit/384kHz" corroborates, no maker depth having been read to outrank
it. The statement is the retailer's native DSD256, a figure that names no DoP (DoP at DSD256 needs
a 705.6 kHz carrier, above the page's PCM figure): `statedMaxBitRate` 0 and `statedWithoutDoP
{kind: dsd, maxBitRate: 11289600}`, credited by `stated DSD to DSD256: retailer 2026-12-06 (…)`,
exported as `{case: dsdWithoutDoPStatement, upTo: dsd256, source: {kind: retailer, date:
2026-12-06}}`. Native DSD grants no DoP on iOS.

### Volume and times

Volume `unknown`. The answers give the DAC a volume control of its own (the retailer's two buttons
with 100 levels) that the iOS slider does not move, which reads as `dacOwnsGain`; but DoP held, at
the lock proxy with the tone heard, at iOS volume 0.3, which suggests iOS leaves the stream alone
below maximum, where `dacOwnsGain` says it scales it, and that is not settled; and
`hostSyncedDACGain` needs a slider that moves the level. So the hedged note and no first-connect
card. The times, in whole milliseconds or null, each with its reason in the `ios` line:

- the IO buffer null: both rates negotiated, and a 40 ms request was given 40 ms at 44.1 kHz and
  2.667 ms at 384 kHz;
- the DSD settle null: DSD128 negotiated 352.8 kHz and reached the lock proxy at volume 0.3 at 150,
  250, 400, 700 and 1000 ms, and every rung clicked;
- the PCM entry 250 ms: DSD64 to PCM 44.1 kHz was not sure at 150 ms and a clean tone at 250 ms,
  PCM 44.1 to 96 kHz clean at 150 ms, every leg before them negotiated and at its target at
  volume 0.3; the lower edge is uncertain;
- the cold start null, undetermined: four cold DSD64 activations 1.01 to 1.05 s after a replug,
  the UID the same, 176.4 kHz exactly and the proxy reached; +0, +300 and +600 ms clicked, +1000 ms
  was not sure, and the run did not end early;
- the transition cushion null: PCM 44.1 kHz, DSD64, PCM 96 kHz and DSD64 negotiated throughout and
  the soft clicks heard were not localized; the draft's 30 ms is the Chord rows' tuning.

### Names, collisions and the sibling

Every name source was read: the catalog's iOS rows, generic names and known siblings; the export's
rows and generic names; the baseline's rows, 94 corpus names, 26 known siblings and 3 generic
names; the export test's declared names and siblings. Each proposed name was compared with each of
them both ways, one string inside the other, A to Z folded and trimmed, as the lint and namesApart
read them. At the base (578 strings, 139 distinct): no hit for either name, the export's 111 name
and key entries and its three generic names among them, and both matchers answer each name with no
row. At the head (593, 142): the Macaron's hits are its own 13 entries, and Macchiato's its own two.

| Input | Strict | Live first hit |
|---|---|---|
| `Macaron` (observed), `Macaron ` | exact, model | `ibasso.jrmacaron` |
| `macaron`, `MACARON`, `iBasso Jr. Macaron` | token, model | `ibasso.jrmacaron` |
| `Macchiato` (inferred) | `noMatch` | none |

The five positive names are declared with the row (`additions.names`), `Macaron` alone observed.
`Macchiato` joins `iosKnownSiblings` and the export test's siblings (`noMatch`, after the FiiO BTR
siblings): the catalog lists 66, the baseline's 26 and 40 declared past it, and the fixture and its
SHA-256 stay as they were. The sibling lint gains two cases, `Macchiato` given the Macaron as a port
name and `Macc` added to its tokens; the by-ID guard holds the Macaron beside the BTR17, the BTR15
and the MD3; and a new test, `TestTheJrMacaronsRefusalsAreClausesOfTheirOwn`, reads the row's `dop`
line through the lint's own clause reader and holds each refusal to a clause of its own, worded as
above: one clause crediting both rates exports the same bytes.

### The export

`DACCatalog.ios.json`, regenerated by `ios-export`: the row appended at order 28, nothing else
changed; 28 rows; SHA-256 `b982fd8e07492ee4d8b338f63a76900e8fb3984bdbee1873d35e9d1761215958`, the
same from the write, from `-check` and from `sha256sum`, which the re-pin copies with this branch's
merge. The export test's seventh `additions` row was written by hand before the row existed, from
the submission's per-rate table and the retailer's page, never from the `dop` line,
`profiles.json` or the export: the full projection with the 250 ms PCM entry, heard DSD64 and
DSD128, failed DSD256 and DSD512 `carrierRefused`, each a submission of 2026-12-06, and the
statement `dsdWithoutDoPStatement` to DSD256, the retailer's of 2026-12-06, apart from DSD512's
failure.

### Reds, greens and controls

Each prediction was written before its run, by test and diagnostic, and every outcome came as
predicted. The diagnostics omit Go's banner and file and line prefixes.

1. The ID in the by-ID guard, no row yet: `TestAnIOSOnlyRowMatchesNoUnit` red with one error, "the
   embedded database holds no ibasso.jrmacaron row". With the two Macchiato cases appended,
   `TestNoKnownSiblingReachesAModelRow` red at its fatal check, "the embedded database holds no
   ibasso.jrmacaron row, or not "Macchiato" among the known siblings".
2. The seventh declaration and the five names, both sibling lists at 65:
   `TestTheExportMatchesTheIOSBaseline` red with one problem, "the export has 27 rows, the
   baseline 21 and the declarations 7".
3. The row appended, `Macchiato` in both sibling lists and, for the run, a second port name:
   `TestEveryClaimNamesItsProvenance` red at the load, the only problem "the embedded database does
   not parse: dacprofile: profile ibasso.jrmacaron: the known sibling "Macchiato" reaches this
   model row through the strict matcher, by its port name"; green without that port. On the
   checked-in export, `TestTheExportIsItsGolden` red: its log "DACCatalog.ios.json: sha256
   2d69a0c38306d8810918ece909c241524013bf0dd44ca851efd6a397bb542ad9", its first error
   "DACCatalog.ios.json is not a fresh export of the catalog: write it with ios-export".
   `ios-export -check` printed the same digest, then "ios-export: the file is not a fresh export of
   the catalog: run ios-export without -check to write it", exit 1.
4. `ios-export`, then `ios-export -check`: "written, sha256 b982fd8e…", then the same digest and
   "the same as a fresh export of the catalog", exit 0. Both packages green, and `fb40081f`
   committed before the controls.

The controls, each from `a36532af` with `git status` clean, exact-once edits inside the Macaron's
row in `profiles.json`, then `profiles.json` and the export checked out from HEAD and `git status`
clean again (`cb90dd9a` later changed only the `ios` line's wording, which no control edits):

1. `Macc` added to the tokens: `TestEveryClaimNamesItsProvenance` red at the load, the only problem
   "the embedded database does not parse: dacprofile: profile ibasso.jrmacaron: the known sibling
   "Macchiato" reaches this model row through the strict matcher, by its token".
2. The legacy pattern widened to `Mac`: the lint's test green (it compares no legacy pattern across
   rows); `ios-export` wrote the widened export (`7dcfb294…`);
   `TestAnAddedRowAndEveryOtherRowKeepTheirOwnNames` red with three problems, "ibasso.jrmacaron: its
   name "Mac" is the strict matcher's """, "the sibling "Macchiato" holds ibasso.jrmacaron's legacy
   pattern "Mac", which the live matcher takes it by" and "the sibling "Macchiato" is the live
   matcher's "ibasso.jrmacaron"" (no other name in any source holds `mac`).
3. DSD512's failure dropped (`22579200` and its `refused DSD512` clause), the statement and the
   declaration kept: the lint's test green; `ios-export` wrote `152a2386…`;
   `TestTheExportMatchesTheIOSBaseline` red with one problem, the statements equal: "row 28 (ibasso.jrmacaron), evidence: the export's map[failed:[map[failure:carrierRefused rate:dsd256 source:map[date:2026-12-06 kind:submission]]] heard:[map[rate:dsd64 source:map[date:2026-12-06 kind:submission]] map[rate:dsd128 source:map[date:2026-12-06 kind:submission]]] siblingNote:<nil> statement:map[case:dsdWithoutDoPStatement source:map[date:2026-12-06 kind:retailer] upTo:dsd256]], the declaration's map[failed:[map[failure:carrierRefused rate:dsd256 source:map[date:2026-12-06 kind:submission]] map[failure:carrierRefused rate:dsd512 source:map[date:2026-12-06 kind:submission]]] heard:[map[rate:dsd64 source:map[date:2026-12-06 kind:submission]] map[rate:dsd128 source:map[date:2026-12-06 kind:submission]]] siblingNote:<nil> statement:map[case:dsdWithoutDoPStatement source:map[date:2026-12-06 kind:retailer] upTo:dsd256]]".
   Beside it `TestTheJrMacaronsRefusalsAreClausesOfTheirOwn` red: "no clause of its own refuses
   DSD512", then "the refusals are 1 clauses of one rate each, want DSD256's and DSD512's: …".
4. The two refusal clauses written as one, `refused DSD256, DSD512: submission 2026-12-06 (…)`,
   beyond the brief's three: the lint's test green; `ios-export -check` printed `b982fd8e…` and
   "the same as a fresh export of the catalog", exit 0; `TestTheExportIsItsGolden` and
   `TestTheExportMatchesTheIOSBaseline` green; `TestTheJrMacaronsRefusalsAreClausesOfTheirOwn` red
   with "the clause "refused DSD256, DSD512: …" refuses 2 rates, not one", "no clause of its own
   refuses DSD256", "no clause of its own refuses DSD512" and "the refusals are 0 clauses of one
   rate each, want DSD256's and DSD512's: map[]". So a combined clause, which the export's bytes
   cannot show, fails the test that reads the line.

### Runs

On `3466a15f`, this record's first commit, in one build-slot session, all on Linux amd64 as a
non-root user:

- `go test` of `./internal/player/dacprofile/`: 32 tests pass, `TestTheKernelSeedIsThePinnedTags`
  skipping without its file; of `./scripts/dac-profiles/ios-export/`: 10 tests and their 10
  subtests pass, the canonical form, the name keys' lint, the deterministic export, the
  declaration's parity and both collision tests among them;
- `bash scripts/dac-profiles/kernel-check.sh`: exit 0; `sound/usb/quirks.c` at v6.12 from GitHub's
  raw host, git blob `c5fd1803…`, 2,373 lines, read outside the tree and deleted, and
  `TestTheKernelSeedIsThePinnedTags` ran with it and passed (39 device-specific DSD facts, 19
  vendor-wide rules); an earlier run that day met one 429, which curl's retry outlasted;
- `go vet` of both packages, natively and with `GOOS=windows`: clean;
- `make fmt vet test build-all`: exit 0 in 2,264 s, nothing rewritten (`git status` clean after
  it); `make test` (`go test -p 4 -race -timeout 45m ./...`, nothing cached): 95 packages ok and
  none failing, 16 with no test files, `cmd/bridge` 2,116.2 s, `internal/manifest` 1,651.8 s,
  `internal/admin` 1,476.1 s, the catalog's package 2.4 s and the export's 27.1 s; `make
  build-all`: the build-tag census OK, then the six targets built.

Before the gate, on the same tree, `cmd/bridge`'s citation, docblock and blank-keeper guards
passed with this entry staged, a ghost test name planted in the staged entry turned the citation
guard red naming this file, the entry's bytes then put back, and `make docs-check` passed, its log
checker counting 129 entries, one more than main's. This section's list and paragraph were added
after the gate and are the only change since; the uncached citation guard and `make docs-check`
run last, on the entry as it stands.

### The notes the iOS re-pin carries

The notes are the presentation entry's, so this PR sets none, and the row names no person. Their
text, verbatim, for the re-pin:

```text
DSD over DoP played up to DSD128 in testing on iOS.
```

```text
It has a volume control of its own that the iOS slider doesn’t move. DoP held lock below iOS maximum, which suggests iOS leaves its stream alone, but that isn’t settled: keep iOS at maximum and use the DAC’s own volume when you want iOS not scaling the samples.
```

The rest of the re-pin, by hand, after the MD3's:

- the export's bytes, their SHA-256 (above), this branch's merge commit and 28 rows, pinned
  together;
- both notes, all four presentation optionals nil, and the low-volume warning kept;
- `Macaron` alone added to the observed names; §5's variants (`Macaron `, `macaron`, `MACARON`,
  `iBasso Jr. Macaron`) and the inferred sibling `Macchiato` tested, with no frozen replay
  override;
- through `DACRouteResolver`, the display name and `Macchiato` replayed on USB and on wired
  headphones (`token` and `noMatch`), and `Macaron` on AirPlay (`notADACPort`);
- the evidence declared by hand, heard DSD64 and DSD128, failed DSD256 and DSD512
  `.carrierRefused` from the submission of 2026-12-06, the statement
  `.dsdWithoutDoPStatement(upTo: .dsd256)`, the retailer's of 2026-12-06, and
  `.failed(at: .dsd512)` asserted in the refused class;
- a saved `noMatch` acknowledgement seeded and tried on USB: after the re-pin DSD64 and DSD128 ask
  again on exact `Macaron`; a fresh exact acknowledgement admits both, leaves DSD256 and DSD512
  refused, and grants neither heard rate on the token route;
- the dated same-name risk (above) in the iOS audit section and its table, and the registry lookup
  of `Macaron` on iOS main, which this host could not make.

### Open questions

1. iBasso's own figures: its page could not be read here. A reading of it settles whether the maker
   states native DSD256, DoP or a depth other than 32 bits, any of which outranks the retailer's.
2. Whether iOS scales the samples below maximum on the Macaron: DoP held at 0.3, which suggests not.
   A DoP run at a lower iOS volume, the DAC's own volume turned down first, settles it.
3. The PCM entry between 150 and 250 ms, and which legs click: a rung at 200 ms and a transition run
   with each leg answered settle them.
4. A Jr. Macchiato's port name: a submission from one settles `Macchiato`.
