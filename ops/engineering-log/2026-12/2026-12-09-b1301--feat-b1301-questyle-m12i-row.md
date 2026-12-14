## 2026-12-09 — B1301: the Questyle M12i joins the DAC catalog

Branch `feat/b1301-questyle-m12i-row`, from main `e4a14da3e4e0f4e6b5e0b19085ec20da3b5562e3` (#1658's merge,
committed 2026-12-09). The branch was made at dispatch on that commit with a clean status, local `main`
at the same commit, and stood for the brief's `git switch -c`. At it: 64 profiles, 28 of them with
`ios`, ending with `ibasso.jrmacaron` at order 28; 76 known siblings, the last `Mytek Stereo192-DSD DAC`
(`profiles.json:120`); and the export's SHA-256
`b982fd8e07492ee4d8b338f63a76900e8fb3984bdbee1873d35e9d1761215958` (`TestTheExportIsItsGolden`'s log), the
value the iOS pin holds. Commits: `6f12e9a5`, the row, its cases and the export; and this record's,
with the long forms of two entries of `.claude/rules/dac-catalog.md` brought up to date in
`ops/History-rules-dac-catalog.md` (line 7: the M12i held by its ID; line 13: the known siblings 77,
B1272's ten counted and not named, and the sibling lint's two new cases). No entry's line changes, nor
the matchers, the lint's rules or the export's format. Every run: Go 1.27.5, go.mod's, its cached
toolchain first on `PATH` with `GOTOOLCHAIN=local` (`GOTOOLCHAIN=go1.27.5` cannot fetch here), the tags
`ts_omit_webclient,ts_omit_debugeventbus` and `-count=1`.

### The submission

A schema-2 wizard run created 2026-12-08 at 22:47:07 UTC (app 2.3 (18), iOS 27.2.1). Its port:
`M12i Mobile Headphone Amplifier`, 31 bytes (`4d 31 32 69 20 4d 6f 62 69 6c 65 20 48 65 61 64 70 68 6f 6e
65 20 41 6d 70 6c 69 66 69 65 72`), no trailing space; route Headphones (the Macaron's was USBAudio); the
UID's manufacturer field `Questyle`. Its answers: no volume control of its own, the iOS slider changing
its level, 32 bits. DSD64, DSD128 and DSD256 were heard, each reaching the lock proxy on 3 of 3 attempts
at iOS volume 0.55; DSD512 was never attempted, the PCM sweep asking 1411.2 kHz and negotiating 768 kHz,
the highest PCM rate negotiated. Every timing rung was clean. The submission stays outside the
repository; its facts reached this branch through its brief, and nothing here or in the row names a
person.

### The page, read 2026-12-09

Questyle's own M12i page, `https://www.questyle.com/products/questyle-m12i`, answered 200 at 13:40 UTC
(earlier requests for it that day met a rate limit, then a browser check, which the product's `.js` and
its download page also met). Its HTML names no rate: its Description and Specification are eleven
images (`M12i_Production_Introduction__2024_01` to `_12`, no `_05`), each read. The one titled
"Specifications" (`_11`), under "- D/A converting Capability:", reads, its wide colons written here as
ASCII:

```text
PCM: 44.1kHz - 768kHz (16/24/32Bit)
DSD: DSD64(1Bit 2.8MHz) , DSD128(1Bit 5.6MHz), DSD256(1Bit 11.2MHz)
DSD512(1Bit 22.4MHz)
```

and below them "- DAC: ESS Flagship USB DAC ES9281AC". The PCM words state 768 kHz and 32 bits. The DSD
words give DSD512, and neither they nor any other image or text on the page names DoP or calls a figure
native (`_08`: "Dual red indicators represent high-sampling-rate PCM data or DSD audio data.").
So the maker's page, read that day, takes the statement's second form, "a figure that names no
transport"; the quote joins the three lines with spaces and holds no `;`. The retailer fallback was not
taken. Before the page answered, each English-language retailer M12i page found that day met a browser
check or a rate limit, or the retailer had no M12i. The iOS lines this record cites are the brief's: the
iOS repository is not on this host.

### The row

`questyle.m12i`, named `Questyle M12i`, maker `Questyle`, the catalog's first Questyle row, order 29,
appended after the Macaron. iOS's alone: `match` empty, `native` and the top-level `timing` null,
`caveats` empty (no hidden mode), `dop`'s analogue and raw-maximum lists empty. `ios.portNames` is the
observed name verbatim; `ios.legacyPatterns` and `ios.nameTokens` are each `["M12i"]`, the model's name,
which the port name opens with; no excluded token, scope `model`, no sibling note.

| Rate, carrier | The submission | Exported |
|---|---|---|
| DSD64, 176.4 kHz | the tone, the lock proxy on 3 of 3 attempts, iOS volume 0.55 | heard, submission 2026-12-08 |
| DSD128, 352.8 kHz | the same | heard, submission 2026-12-08 |
| DSD256, 705.6 kHz | the same | heard, submission 2026-12-08 |
| DSD512, 1411.2 kHz | no DSD attempt; the PCM sweep asked 1,411,200 Hz and negotiated 768,000 Hz | failed `carrierRefused`, submission 2026-12-08 |

So `heardBitRates` [2822400, 5644800, 11289600], `refusedBitRates` [22579200], the legacy ceiling
DSD256 (11,289,600, `dsd256`), and the DoP claim's source the listening, `wizard submission 2026-12-08
(app 2.3 (18), iOS 27.2.1)`. The statement is the maker's DSD512, a figure that names no transport:
`statedMaxBitRate` 0 and `statedWithoutDoP {kind: dsd, maxBitRate: 22579200}`, credited by
`stated DSD to DSD512: maker 2026-12-09 (…)`, exported as `{case: dsdWithoutDoPStatement, upTo: dsd512,
source: {kind: maker, date: 2026-12-09}}`; it refuses nothing at DSD512, where the failure does. PCM
768,000 Hz at 32 bits, the submitter's figure and the maker's. Volume `hostSyncedDACGain`, measured: no
volume control of its own, the slider changing its level, and DoP held at all three heard rates at iOS
volume 0.55, below maximum. Every time null. The row was added through the catalog's own types and
encoder, so `profiles.json` keeps its canonical form, and the lint passed it before it was written.

### The keys

`namesApart` (`main_test.go:1072-1166` at the base) and `parity` (`:758-863`) decide them. With `M12i`
as the pattern, every check of both passes both ways against every row's names: no legacy pattern of the
28 exported rows lies inside the M12i's names, and `m12i` lies inside none of theirs; no generic name
lies inside them either way (`Headphones` is not inside `M12i Mobile Headphone Amplifier`, whose
`Headphone` has no `s`); and the baseline's `JM12` is the only corpus or sibling name that holds `m12`,
and it holds no `m12i`. So an ordinary model row, not a strict-only one: `strictOnly` is for a row no
legacy pattern can keep apart from a sibling, as `AD1` lies inside `AD1 Pro`, and `M12i` keeps the M12
off this one (Control A shows what `M12` would take).

| Input | Strict | Live first hit |
|---|---|---|
| `M12i Mobile Headphone Amplifier` (observed), and with a trailing space | exact, model | `questyle.m12i` |
| `m12i mobile headphone amplifier`, `M12I MOBILE HEADPHONE AMPLIFIER`, `Questyle M12i` | token, model | `questyle.m12i` |
| `M12` (the sibling) | `noMatch` | none |

The five positive names are declared with the row (`additions.names`), the first alone observed. `M12`
joins `iosKnownSiblings`, last of 77, and the export test's siblings (`noMatch`, after
`mytekEarlierSiblings`); `strictOnly` is unchanged. The sibling lint gains two cases, `M12` given the
M12i as a port name and the M12i's token cut to `M12`, and the by-ID guard holds the M12i beside the
Macaron. With the row in, the token case's lint reports three problems: `M12` shorter than four
characters, and `M12` and `JM12` each reaching the row by its token. The length problem masks nothing
(`strictHits` has no length filter) and no legal token fits inside `M12`, so the case stays.

### The export

`DACCatalog.ios.json`, written by `ios-export` and never by hand: the row appended at order 29, nothing
else changed; 29 rows; SHA-256 `5c58008618cd0dffcc8bdecbbd900b5693a9360c3b8b30576493077ebb9f833a`, the same
from the write and from `-check`, which exited 0. `od -c` of the port name's line shows the 31 bytes in
`profiles.json` and in the export, no trailing space. The export test's eighth declaration was written by
hand before the row existed, from the submission and the maker's page, never from the `dop` line,
`profiles.json` or the export.

### Reds, greens and controls

Each prediction was the brief's, written down before its run; every outcome came as predicted. `…` is
`-count=1 -tags ts_omit_webclient,ts_omit_debugeventbus`.

1. The ID in the by-ID guard, no row yet (line 410, the doc comment one line longer):
   ```text
   $ go test … -run '^TestAnIOSOnlyRowMatchesNoUnit$' ./internal/player/dacprofile/
   --- FAIL: TestAnIOSOnlyRowMatchesNoUnit (0.00s)
       dacprofile_test.go:410: the embedded database holds no questyle.m12i row
   ```
2. The declaration, its five names and the sibling (the two sibling lists elided here: 76 names, then
   the same 76 and `M12`):
   ```text
   $ go test … -run '^(TestTheExportMatchesTheIOSBaseline|TestAnAddedRowAndEveryOtherRowKeepTheirOwnNames)$' ./scripts/dac-profiles/ios-export/
   --- FAIL: TestTheExportMatchesTheIOSBaseline (0.01s)
       main_test.go:935: the catalog's known siblings are ["Mytek Brooklyn Bridge II" … "Mytek Stereo192-DSD DAC"], the baseline's and then the declared ones ["Mytek Brooklyn Bridge II" … "Mytek Stereo192-DSD DAC" "M12"]
       main_test.go:935: the export has 28 rows, the baseline 21 and the declarations 8
   --- FAIL: TestAnAddedRowAndEveryOtherRowKeepTheirOwnNames (0.07s)
       main_test.go:1276: questyle.m12i is declared past the baseline and not in the export
       main_test.go:1280: the sibling "M12" is declared and not among the catalog's known siblings, which its lint keeps off every model row
   ```
3. The M12's two lint cases, no error from any case before them:
   ```text
   $ go test … -run '^TestNoKnownSiblingReachesAModelRow$' ./internal/player/dacprofile/
   --- FAIL: TestNoKnownSiblingReachesAModelRow (0.08s)
       lint_test.go:1043: the embedded database holds no questyle.m12i row, or not "M12" among the known siblings
   ```
4. The row without its export: `go test … ./internal/player/dacprofile/` ok (0.135 s); the three export
   tests, the other two passing:
   ```text
   $ go test … -run '^(TestTheExportIsItsGolden|TestTheExportMatchesTheIOSBaseline|TestAnAddedRowAndEveryOtherRowKeepTheirOwnNames)$' ./scripts/dac-profiles/ios-export/
   --- FAIL: TestTheExportIsItsGolden (0.02s)
       main_test.go:53: DACCatalog.ios.json: sha256 b982fd8e07492ee4d8b338f63a76900e8fb3984bdbee1873d35e9d1761215958
       main_test.go:55: DACCatalog.ios.json is not a fresh export of the catalog: write it with ios-export
       main_test.go:126: -check on DACCatalog.ios.json: the file is not a fresh export of the catalog: run ios-export without -check to write it, "DACCatalog.ios.json: sha256 b982fd8e07492ee4d8b338f63a76900e8fb3984bdbee1873d35e9d1761215958\n"
       main_test.go:144: a run without -check did not write the fresh export (<nil>)
   ```
   Then the export written and `-check` passing (above), both packages whole ok (0.137 s and 1.763 s),
   and `6f12e9a5` committed before the controls.

The controls, each from `6f12e9a5` with `git status --porcelain` printing nothing: one committed file
edited by an exact-once replacement, no export written, the two-test command of the second red run,
then `git checkout HEAD -- <the file>` and `git status --porcelain`, which printed nothing after each.

A. `profiles.json`, the row's `legacyPatterns` from `["M12i"]` to `["M12"]`: seven failures, and
   `go test … ./internal/player/dacprofile/` ok beside it (the lint compares no legacy pattern across
   rows). `JM12` is a baseline sibling, which `namesApart` does not walk, so the parity's replay alone
   reports it.
   ```text
   --- FAIL: TestTheExportMatchesTheIOSBaseline (0.01s)
       main_test.go:935: row 29 (questyle.m12i), legacyPatterns: the export's [M12], the declaration's [M12i]
       main_test.go:935: "JM12": the export's first hit is "questyle.m12i", the baseline's live answer ""
       main_test.go:935: "JM12": the export's first hit is "questyle.m12i", the baseline's live answer ""
       main_test.go:935: "M12": the export's first hit is "questyle.m12i", its declared live answer ""
   --- FAIL: TestAnAddedRowAndEveryOtherRowKeepTheirOwnNames (0.08s)
       main_test.go:1276: questyle.m12i: its name "M12" is the strict matcher's ""
       main_test.go:1276: the sibling "M12" holds questyle.m12i's legacy pattern "M12", which the live matcher takes it by
       main_test.go:1276: the sibling "M12" is the live matcher's "questyle.m12i"
   ```
B. `main_test.go`, the declaration's `dsd256` moved from `Heard` to `Failed` (`carrierRefused`, the same
   source): one failure, the names test passing.
   ```text
   --- FAIL: TestTheExportMatchesTheIOSBaseline (0.01s)
       main_test.go:935: row 29 (questyle.m12i), evidence: the export's map[failed:[map[failure:carrierRefused rate:dsd512 source:map[date:2026-12-08 kind:submission]]] heard:[map[rate:dsd64 source:map[date:2026-12-08 kind:submission]] map[rate:dsd128 source:map[date:2026-12-08 kind:submission]] map[rate:dsd256 source:map[date:2026-12-08 kind:submission]]] siblingNote:<nil> statement:map[case:dsdWithoutDoPStatement source:map[date:2026-12-09 kind:maker] upTo:dsd512]], the declaration's map[failed:[map[failure:carrierRefused rate:dsd256 source:map[date:2026-12-08 kind:submission]] map[failure:carrierRefused rate:dsd512 source:map[date:2026-12-08 kind:submission]]] heard:[map[rate:dsd64 source:map[date:2026-12-08 kind:submission]] map[rate:dsd128 source:map[date:2026-12-08 kind:submission]]] siblingNote:<nil> statement:map[case:dsdWithoutDoPStatement source:map[date:2026-12-09 kind:maker] upTo:dsd512]]
   ```
C. `main_test.go`, the declaration's `VolumeTopology` from `hostSyncedDACGain` to `unknown` (the M12i's
   line, not the AD1's): one failure, the names test passing.
   ```text
   --- FAIL: TestTheExportMatchesTheIOSBaseline (0.01s)
       main_test.go:935: row 29 (questyle.m12i), volumeTopology: the export's hostSyncedDACGain, the declaration's unknown
   ```

### Runs

On `d19f35f1`, this record's first commit, in one build-slot session (13:57 to 14:35 UTC), on Linux
amd64 as a non-root user, Go 1.27.5 as above:

```text
go env GOROOT                                       -> the go1.27.5 toolchain's root
<that root>/bin/gofmt -l <the three changed Go files> -> nothing listed
make fmt vet test build-all                         -> exit 0 in 2,290 s; go fmt rewrote nothing, git status clean after
  make test: go test -p 4 -race -timeout 45m ./...  -> 96 packages ok, none failing, 16 with no test files;
                                                       cmd/bridge 2,193.6 s, internal/admin 1,683.1 s,
                                                       internal/manifest 1,531.0 s, the catalog's package 2.9 s,
                                                       the export's 30.7 s
  make build-all                                    -> check-build-tags: OK, then the six targets built
make docs-check                                     -> ok, the log checker counting 156 entries
go run ./scripts/dac-profiles/ios-export -check     -> sha256 5c580086…, the same as a fresh export of the catalog
GOOS=windows go vet of the two packages             -> clean
```

Before the gate, on the same tree, cmd/bridge's citation, docblock and blank-keeper guards passed with
this entry staged; a ghost test name planted in the staged entry turned the citation guard red naming
this file, and the entry's bytes were then put back. This section was added after the gate and is the
only change since; the uncached citation guard and `make docs-check` ran again on the entry as it
stands.

### Residual risk

`M12i` names no maker. The row's volume mode, `hostSyncedDACGain`, suppresses the app's bit-exactness
warning (iOS `docs/DACProfilingWizard.md:523-536`), so a unit whose level is not the DAC's own, taking
this row, would miss a warning it is owed.

| Model | Its name and this row | If a unit of it took this row |
|---|---|---|
| M12 | Known sibling, last of 77. It reaches no row by either matcher: the declaration's `noMatch` and Red 3's two cases pin this. | n/a |
| M15 | Unverified: no unit seen, port name unknown. | The volume mode, hostSyncedDACGain, is the first value potentially wrong: if the level is not the DAC's own, the app would omit a warning it owes. The DSD ceiling and the PCM figures follow. |
| M15i | Same as the M15 | Same as the M15 |
| M15C | Same as the M15 | Same as the M15 |
| M18i | Same as the M15 | Same as the M15 |

Any port name holding "M12i" takes this row by both matchers.

### The handoff for the iOS re-pin

1. The notes, verbatim; the row names no person and the export carries no note:
   ```text
   DSD over DoP played up to DSD256 in testing on iOS.
   ```
   ```text
   It has no volume control of its own: the iOS slider sets its level, and the DAC applies it itself — iOS does not scale the samples at any volume.
   ```
   The second is the app's measured host-synced draft (iOS `DACProfileSubmissionTests.swift:126`).
2. The pin (iOS `DACCatalogExportPinTests.swift:18-22`): the export copied byte for byte, and all three
   values moved together: `sha256`
   `5c58008618cd0dffcc8bdecbbd900b5693a9360c3b8b30576493077ebb9f833a`, `bridgeCommit` this branch's merge
   commit, `rows` 28 to 29.
3. The evidence, by hand from the row: DSD64, DSD128 and DSD256 heard (submission 2026-12-08); DSD512
   failed, carrier refused (submission 2026-12-08); stated DSD to DSD512 without DoP (maker,
   2026-12-09).
4. The names (iOS `DACNameMatcherParityTests.swift`): `observedNames` (`:19-38`) gains
   `("M12i Mobile Headphone Amplifier", "questyle.m12i")`; `liveMatcherTestNames` (`:42-98`) gains every
   literal name the new case passes, in the Macaron's form (`:91-96`): the port name padded, folded, in
   upper case, and `Questyle M12i`; `knownSiblings` (`:141-196`) gains `M12`. The bridge lists B1272's
   ten Chord and Mytek models before it; the iOS list, which ends at `Macchiato` (`:195`), does not hold
   them yet.
5. DSD512: `DoPAdmissionTests.test_theExportAtDSD512` (`:217-251`) goes to 20 refused, with
   `questyle.m12i` in `refused` (`:223-226`), its reason pinned apart as `.failed(at: .dsd512)`: its
   stated DSD512 refuses nothing at DSD512.
6. The cross-check: `test_legacyCrossCheck_everyRefusalHoldsButSixCells` (`:253-256`) keeps six cells,
   now over 29 rows; the legacy ceiling of DSD256 refuses DSD512, as the failure does.
7. Saved permissions on the headphones route: one `DACProfileTests` case in the Macaron's form
   (`:2459-2610`), each premise read from the code before it is asserted.
   1. A `.headphones` route named `M12i Mobile Headphone Amplifier` resolves to
      `.known(id: "questyle.m12i", tier: .exact, scope: .model)`; its scope is `id:questyle.m12i`,
      `exact`.
   2. Earlier grants lapse: whatever an unknown output on that route could hold before the re-pin no
      longer holds. DSD64, DSD128 and DSD256, each heard, ask again
      (`.dopNotYetAllowed(dacName: "Questyle M12i", .heard)`), and When needed converts until a fresh
      acknowledgement admits all three.
   3. Storage is by identity, not UID: the acknowledgement is kept under the output's identity, the
      port name and type, never the UID. A second unit with another UID, on a new connection, reads it
      back and plays the three heard rates as DoP; nothing else is written.
   4. A saved Stop (`.dopStopped`) blocks a heard rate, and so does an earlier launch's unanswered
      first-use question (`.dopUnanswered`); each names the Questyle M12i, and a go-ahead lifts it.
   5. DSD512 is refused whatever is recorded,
      `.dacEvidenceRefusal(dacName: "Questyle M12i", .failed(at: .dsd512))`, with no lift: the failure
      is read before a Stop or a question; When needed converts and Never refuses; and the statement
      alone refuses nothing there (`catalogRefusal(at: .dsd512, evidence: statementAlone)` is nil).
   6. The display name, `Questyle M12i`, reaches the row at the token tier, under a storage key and a
      scope of its own, and holds no saved record: the exact route's acknowledgement grants nothing
      there.
   7. The same name on a `.usbAudio` route is a different output identity, so a grant made on the
      headphones route does not follow it.
8. The rate-ceiling doc: `DoPRateCeiling.md` gains a §6.22 for the M12i, with a paragraph on saved
   permissions on the headphones route in §6.21's form (`:1652-1669`).

### Open questions

1. A unit of the M15, M15i, M15C or M18i: a submission from one settles its port name, and whether it
   holds `M12i`. Questyle's site lists, beside the M12i, the M18iMax, M15i, M15C, SIGMA and SIGMA Pro,
   and the M15 on pages of its own.
2. The M12's port name: `M12` is the model's name, no unit of it seen. A name holding `M12i` is the one
   this row takes, and `M12` holds none.
