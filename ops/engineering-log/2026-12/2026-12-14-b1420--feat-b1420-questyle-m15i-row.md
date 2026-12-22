## 2026-12-14 — B1420: the Questyle M15i joins the DAC catalog

Branch `feat/b1420-questyle-m15i-row`, from main `396e6dd4e647877fd9a73a1cc5270f4394c17a07` (#1638's merge, committed
2026-12-14). The checkout has no `origin` remote, so the brief's fetch and ancestry check could not run: the branch was
cut from local `main` at that commit, with a clean status. At it: 67 profiles, 31 of them with `ios`, ending with
`fiio.q1markii` at order 31, order 32 free; 81 known siblings, the last `HiBy FC1` (`profiles.json:125`); and the
export's SHA-256 `8c75296c48a5f62a37d031a5387465bb983bc580c3cd0ee2c9cb624f9cf81bec` (`TestTheExportIsItsGolden`'s log).
Over that export neither matcher claimed any M15i spelling (`noMatch`, no live hit). Commits: `4fbffae4`, the row, its
cases and the export; and this record's, with the long forms of two entries of `.claude/rules/dac-catalog.md` brought up
to date in `ops/History-rules-dac-catalog.md` (line 7: the M15i held by its ID; line 13: the two sibling spellings, the
count 83 and the four lint cases). No entry's line changes, nor the matchers, the lint's rules, the schema or the
export's format. Every run: Go 1.27.5, go.mod's, its cached toolchain first on `PATH` with `GOTOOLCHAIN=local`, the tags
`ts_omit_webclient,ts_omit_debugeventbus` and `-count=1`.

### The submission

A schema-2 wizard run created 2026-12-13 at 21:19:41 UTC (app 2.3 (18), iOS 27.2.1); every date drawn from it is
2026-12-13. Its port, `M15i Mobile Headphone Amplifier`, 31 ASCII bytes, no leading or trailing space:

```text
4d 31 35 69 20 4d 6f 62 69 6c 65 20 48 65 61 64
70 68 6f 6e 65 20 41 6d 70 6c 69 66 69 65 72
```

Route `USBAudio`, `reportedAsHeadphones` false, no registry ID; the UID's manufacturer field `Questyle`, its product
field the port name; two channels of two, labelled the port name and ` 1`, ` 2`; at start 176,400 Hz, an IO buffer of
23.220 ms and an output latency of 1.009 ms; no data sources, no hardware voice-call processing, no spatial audio. Its
answers: the Questyle M15i, direct USB-C, bus-powered, no volume control of its own, the iOS slider changing its level,
32 bits, no notes; the gain switch the maker's page shows (STANDARD, HIGH) is consistent with them. The DSD sweep, each
triplet in attempt order, the listening answer the rate's:

| Rate | Carrier negotiated, Hz | Lock proxy | Refused | Listening | iOS volume |
|---|---|---|---|---|---|
| DSD64 | 176400/176400/176400 | T/T/T | F/F/F | `cleanTone` | .55/.55/.55 |
| DSD128 | 352800/352800/352800 | T/T/T | F/F/F | `cleanTone` | .55/.55/.55 |
| DSD256 | 705600/705600/705600 | T/T/T | F/F/F | `cleanTone` | .55/.55/.55 |
| DSD512 | no attempt | — | — | none | — |

All nine carriers matched the request; settle 400, 0 and 0 ms at each rate; no stall or underrun. Each hearing stands on
its own, and no rate is unconfirmed. The skipped-carrier rule, iOS `docs/DACProfilingWizard.md` §6 step 7, as the brief
quotes it (the iOS repository is not on this host):

> A DSD512 the wizard skipped (§2 step C), with no DSD512 attempt, is `failed` as `carrierRefused` only when that submission's PCM results show 1411.2 kHz requested and a different rate negotiated (768 kHz on the FiiO KA17, 2026-11-02, and on the Onix Beta XI2, 2026-11-17); every other unattempted rate stays unrecorded, a missing 1411.2 kHz result or one that failed with no negotiated rate included, because the skip alone proves no refusal.

This run asked 1,411,200 Hz and negotiated 768,000 Hz, so DSD512 is `failed`, `carrierRefused`.

| Probe | Result |
|---|---|
| PCM sweep | exact at 44.1, 48, 88.2, 96, 176.4, 192, 352.8, 384, 705.6 and 768 kHz; 1411.2 kHz negotiated 768 kHz, failed; each at 150 ms settle |
| DSD settle | DSD256 at 705,600 Hz, 150, 250, 400 and 700 ms: each matched, the proxy reached, the tone clean at 0.55, no stall or underrun |
| PCM entry | DSD64 to PCM 44.1 kHz, then PCM 44.1 to 96 kHz: each leg negotiated, the destination matched, clean at 150 ms, 0.55 |
| IO buffer | 40 ms asked twice: 40 ms granted at 44.1 kHz and 1.333 ms at 768 kHz, both rates negotiated |
| Cold start | one counted cold DSD64 activation, +0 ms: 176,400 Hz matched, the proxy reached, the tone clean, the port's UID unchanged, no early end |
| Transition | PCM 44.1 kHz, DSD64, PCM 96 kHz, DSD64: every step negotiated, `noClicks` |

The one warning was the 768 kHz IO grant, rounded to 1.3 ms: the buffer stays on the iOS default. DSD settled within 400
ms, both PCM entries within 150 ms, the cold start needed no wait, no cushion is suggested (no clicks; the cushion is
Chord's), and no hidden mode was reported. Volume is measured `hostSyncedDACGain`: the slider changes the level, and DoP
held with a clean tone below maximum at every heard rate, so the B964 hedge does not apply. The submission stays outside
the repository; its facts reached this branch through its brief, and nothing here or in the row names a person.

### The page, read 2026-12-14

Questyle's own M15i page, `https://www.questyle.com/products/questyle-m15i`, answered 200 at 15:01:47 UTC; its 17
Description and Specification images (`M15i_Production_Introduction__2024_01` to `_18`, no `_17`) and its 10 gallery
images were fetched from 15:02 to 15:03 UTC, each read. Its text:

```text
Equipped with the flagship ESS ES9281AC DAC chip, the M15i supports hardware decoding for PCM up to 768kHz/32Bit and DSD512.
Up to PCM768kHz & DSD512
```

The image titled "Specifications" (`_16`), under "- D/A converting :", its wide colons and its dash written here as
ASCII, and `_09`:

```text
PCM:  PCM: 44.1kHz - 768kHz (16/24/32Bit)
DSD:   DSD64(1Bit 2.8MHz) , DSD128(1Bit 5.6MHz), DSD256(1Bit 11.2MHz)
DSD512(1Bit 22.4MHz)
supporting D/A converting up to PCM768 and DSD512 (M15 supports up to PCM384 and DSD256)
```

The PCM words state 768 kHz and 32 bits, the DSD words DSD512, and neither they nor any other image or text on the page
names DoP or calls a figure native (`_08`: "Dual red indicators represent high-sampling-rate PCM data or DSD audio
data."; the word native appears only in its scripts). So the maker's page, read that day, takes the statement's second
form, "a figure that names no transport", quoting the text's words, which hold no `;`; the retailer fallback was not
taken. Beside it, Questyle's M15 specification page (`https://www.questyle.com/en-ph/pages/m15-specification`, 200 at
15:06:57 UTC: "32kHz – 384kHz (16/24/32Bit)", "DSD256(1Bit 11.2MHz)") and its M15C page
(`https://www.questyle.com/products/questyle-m15c`, 200 at 15:06:58 UTC: "Up to PCM384kHz & DSD256") were read; the
review, the manual and the MFi record the risk table cites answered 403 between 15:06:53 and 15:06:58 UTC, and their
words there are the intake's.

### The row

`questyle.m15i`, named `Questyle M15i`, maker `Questyle`, profile 68 (`profiles.json:3087-3148`), order 32, appended
after the Q1 Mark II. iOS's alone: `match` empty, `native` and the top-level `timing` null, `caveats` empty (no hidden
mode), `dop`'s analogue and raw-maximum lists empty. `ios.portNames` is the observed name verbatim; `ios.legacyPatterns`
and `ios.nameTokens` are each `["M15i"]`, the model's name, which the port name opens with; no excluded token, scope
`model`, no sibling note, no strict-only declaration. From the sweep above, DSD64, DSD128 and DSD256 heard and DSD512
failed `carrierRefused`, each dated 2026-12-13: `heardBitRates` [2822400, 5644800, 11289600], `refusedBitRates`
[22579200], the legacy ceiling DSD256 (11,289,600, `dsd256`), and the DoP claim's source the listening, `wizard
submission 2026-12-13 (app 2.3 (18), iOS 27.2.1)`. The statement is the maker's DSD512, a figure that names no
transport: `statedMaxBitRate` 0 and `statedWithoutDoP {kind: dsd, maxBitRate: 22579200}`, credited by `stated DSD to
DSD512: maker 2026-12-14 (…)`, exported as `{case: dsdWithoutDoPStatement, upTo: dsd512, source: {kind: maker, date:
2026-12-14}}`; it refuses nothing at DSD512, where the measured failure does, a clause of its own. PCM 768,000 Hz at 32
bits, measured and stated; volume `hostSyncedDACGain`, measured; every time null. The provenance is two lines, dop then
ios; the dop line's three clauses are joined by `; `, none inside a clause. The known siblings gain `M15` and `Questyle
M15C` after `HiBy FC1` (`profiles.json:126-127`), 83, `M12` kept, no bare M15C. The M12i's `ios` line (`:2966`) keeps
its finding, now headed "as assessed when this row was added, 2026-12-09", and adds one "as assessed 2026-12-14": the
M15i's own distinct name and row; `M12` guarded, the M12's iOS name unverified; the M15, M15C and M18i still unverified;
and the matcher claim qualified (an exact port name first, then the token `M12i` only where no other row's token lies in
the name, `M12i M15i` ambiguous, and the live matcher only where no earlier row's pattern lies in it). Its keys, values
and evidence are unchanged.

### The keys

`parity` (`main_test.go:879-984` at the base, `:914-1019` at `4fbffae4`) and `namesApart` (`:1193-1286`, `:1228-1321`)
decide them, and both pass both ways. No pattern or token of the 31 earlier rows lies inside the M15i's names, and
`m15i` lies inside none of theirs or of any corpus name: the baseline (`testdata/ios-registry-3145606a.json`) holds no
`m15`. No generic name lies inside them either way (`Headphones` is not inside `M15i Mobile Headphone Amplifier`, whose
`Headphone` has no `s`), and the amplifier suffix the M12i's name shares is no key. Neither frozen list holds an M15i
name. An ordinary model row: the name opens with the model, with no board or chip designation; the M15 shares the
ES9281AC, which gives no shared name, and the UID cannot tell apart two products reporting this name. Over the fresh
export of `4fbffae4`:

| Name | Strict | Live first hit |
|---|---|---|
| `M15i Mobile Headphone Amplifier` (observed), and with one trailing space | exact, model | `questyle.m15i` |
| `m15i mobile headphone amplifier`, `M15I MOBILE HEADPHONE AMPLIFIER`, `Questyle M15i` | token, model | `questyle.m15i` |
| `M15`, `Questyle M15C` (the siblings) | `noMatch` | none |
| `M12i Mobile Headphone Amplifier` (the M12i's) | exact, `questyle.m12i` | `questyle.m12i` |
| `M12i M15i` (hypothetical) | `ambiguous` | `questyle.m12i` (order 29) |
| `M15i Mobile Headphone Amplifier with DAC` (hypothetical, the M15C's certification title) | token, `questyle.m15i` | `questyle.m15i` |

The two hypothetical names were asked through `strictMatch` and `firstHit` (`main_test.go:245-286`) by a test in a
temporary overlay of `main_test.go` outside the checkout, the status empty after; neither was declared. The five
positive names are declared with the row (`additions.names`, `main_test.go:778-782`), the first alone observed; `M15`
and `Questyle M15C` follow `HiBy FC1` in the export test's siblings (`noMatch`, `:813-814`); `strictOnly` is unchanged.
The sibling lint gains four cases (`lint_test.go:1053-1064`) and the by-ID guard the M15i (`dacprofile_test.go:409`).
With the row in, each cut-token case's lint reports `profile questyle.m15i: the name token "M15" is shorter than 4
characters` beside its sibling's hit: `strictHits` has no length filter and `lintSays` searches every problem, so the
length problem masks neither (Control E shows each hit missing with the length problem still there).

### The export

`DACCatalog.ios.json`, written by `ios-export` and never by hand: the row appended at order 32, the first 31 rows and
the top-level keys unchanged, 76 lines added; 32 rows; SHA-256
`073878aa3697e8405e2d5b231c536f956cf235ab2a0fedbb84c1b0d35f105d2f`, the same from the write and from `-check`, which
exited 0 ("the same as a fresh export of the catalog"). `od -c` of the quoted port name at byte 109,699 of
`profiles.json` and 44,206 of the export shows the same 31 characters, no trailing space. The baseline was not touched.
The export test's eleventh declaration (`main_test.go:692-716`) was written by hand before the row existed, from the
submission's facts and the maker's page, never from the `dop` line, `profiles.json` or the export.

### Reds, greens and controls

Each prediction was written down before its run; every outcome came as predicted, Red 3's prediction counting 26 cases
before the new ones where the table holds 27, each passing silently as predicted. `…` is `-count=1 -tags
ts_omit_webclient,ts_omit_debugeventbus`.

1. The ID in the by-ID guard, no row yet (line 409, the doc comment one line longer):
   ```text
   $ go test … -run '^TestAnIOSOnlyRowMatchesNoUnit$' ./internal/player/dacprofile/
   --- FAIL: TestAnIOSOnlyRowMatchesNoUnit (0.00s)
       dacprofile_test.go:411: the embedded database holds no questyle.m15i row
   ```
2. The declaration, its five names and the two siblings (the sibling lists elided here: the 81 names, then the same 81
   and the two new ones):
   ```text
   $ go test … -run '^(TestTheExportMatchesTheIOSBaseline|TestAnAddedRowAndEveryOtherRowKeepTheirOwnNames)$' ./scripts/dac-profiles/ios-export/
   --- FAIL: TestTheExportMatchesTheIOSBaseline (0.01s)
       main_test.go:1059: the catalog's known siblings are ["Mytek Brooklyn Bridge II" … "M12" "HiBy FC1"], the baseline's and then the declared ones ["Mytek Brooklyn Bridge II" … "M12" "HiBy FC1" "M15" "Questyle M15C"]
       main_test.go:1059: the export has 31 rows, the baseline 21 and the declarations 11
   --- FAIL: TestAnAddedRowAndEveryOtherRowKeepTheirOwnNames (0.11s)
       main_test.go:1400: questyle.m15i is declared past the baseline and not in the export
       main_test.go:1404: the sibling "M15" is declared and not among the catalog's known siblings, which its lint keeps off every model row
       main_test.go:1404: the sibling "Questyle M15C" is declared and not among the catalog's known siblings, which its lint keeps off every model row
   ```
3. The four lint cases after the FC1's, no error from any case before them:
   ```text
   $ go test … -run '^TestNoKnownSiblingReachesAModelRow$' ./internal/player/dacprofile/
   --- FAIL: TestNoKnownSiblingReachesAModelRow (0.11s)
       lint_test.go:1069: the embedded database holds no questyle.m15i row, or not "M15" among the known siblings
   ```
4. The row without its export: `go test … ./internal/player/dacprofile/` ok (0.183 s), Reds 1 and 3 and the lint's tests
   among its passes; the three export tests, the other two passing:
   ```text
   $ go test … -run '^(TestTheExportIsItsGolden|TestTheExportMatchesTheIOSBaseline|TestAnAddedRowAndEveryOtherRowKeepTheirOwnNames)$' ./scripts/dac-profiles/ios-export/
   --- FAIL: TestTheExportIsItsGolden (0.02s)
       main_test.go:53: DACCatalog.ios.json: sha256 8c75296c48a5f62a37d031a5387465bb983bc580c3cd0ee2c9cb624f9cf81bec
       main_test.go:55: DACCatalog.ios.json is not a fresh export of the catalog: write it with ios-export
       main_test.go:126: -check on DACCatalog.ios.json: the file is not a fresh export of the catalog: run ios-export without -check to write it, "DACCatalog.ios.json: sha256 8c75296c48a5f62a37d031a5387465bb983bc580c3cd0ee2c9cb624f9cf81bec\n"
       main_test.go:144: a run without -check did not write the fresh export (<nil>)
   ```
   Then the export written and `-check` passing (above); both packages whole with `-v`, ok (0.189 s and 2.742 s: 42
   top-level passes and one skip, `TestTheKernelSeedIsThePinnedTags`, which wants a `-kernel-quirks` file, as at the
   base); `go vet` of the two packages clean for Linux and for Windows; the pinned `gofmt -l` silent on the three Go
   files; and `4fbffae4` committed before the controls.

The controls, each from `4fbffae4` with `git status --porcelain` printing nothing, no export written. A to C edited one
committed file by an exact-once replacement and ran the second red's command; D and E each mapped `lint.go`, through
`-overlay`, to a copy outside the checkout whose `strictHits` tier list (`lint.go:857`) kept one tier, and ran the third
red's. Each ended, whatever happened, with `git checkout HEAD -- <the file>` (exit 0) or the overlay's files deleted,
then `git status --porcelain`, which printed nothing after each, `HEAD` still `4fbffae4`.

A. `profiles.json`, the row's `legacyPatterns` from `["M15i"]` to `["M15"]`: eight failures, and `go test …
   ./internal/player/dacprofile/` ok (0.182 s) beside it (the lint compares no legacy pattern across rows).
   ```text
   --- FAIL: TestTheExportMatchesTheIOSBaseline (0.01s)
       main_test.go:1059: row 32 (questyle.m15i), legacyPatterns: the export's [M15], the declaration's [M15i]
       main_test.go:1059: "M15": the export's first hit is "questyle.m15i", its declared live answer ""
       main_test.go:1059: "Questyle M15C": the export's first hit is "questyle.m15i", its declared live answer ""
   --- FAIL: TestAnAddedRowAndEveryOtherRowKeepTheirOwnNames (0.12s)
       main_test.go:1400: questyle.m15i: its name "M15" is the strict matcher's ""
       main_test.go:1400: the sibling "M15" holds questyle.m15i's legacy pattern "M15", which the live matcher takes it by
       main_test.go:1400: the sibling "M15" is the live matcher's "questyle.m15i"
       main_test.go:1400: the sibling "Questyle M15C" holds questyle.m15i's legacy pattern "M15", which the live matcher takes it by
       main_test.go:1400: the sibling "Questyle M15C" is the live matcher's "questyle.m15i"
   ```
B. `main_test.go`, the declaration's `dsd256` moved from `Heard` to `Failed` (`carrierRefused`, the same date and
   source): one failure, the names test passing.
   ```text
   --- FAIL: TestTheExportMatchesTheIOSBaseline (0.01s)
       main_test.go:1059: row 32 (questyle.m15i), evidence: the export's map[failed:[map[failure:carrierRefused rate:dsd512 source:map[date:2026-12-13 kind:submission]]] heard:[map[rate:dsd64 source:map[date:2026-12-13 kind:submission]] map[rate:dsd128 source:map[date:2026-12-13 kind:submission]] map[rate:dsd256 source:map[date:2026-12-13 kind:submission]]] siblingNote:<nil> statement:map[case:dsdWithoutDoPStatement source:map[date:2026-12-14 kind:maker] upTo:dsd512]], the declaration's map[failed:[map[failure:carrierRefused rate:dsd256 source:map[date:2026-12-13 kind:submission]] map[failure:carrierRefused rate:dsd512 source:map[date:2026-12-13 kind:submission]]] heard:[map[rate:dsd64 source:map[date:2026-12-13 kind:submission]] map[rate:dsd128 source:map[date:2026-12-13 kind:submission]]] siblingNote:<nil> statement:map[case:dsdWithoutDoPStatement source:map[date:2026-12-14 kind:maker] upTo:dsd512]]
   ```
C. `main_test.go`, the declaration's `VolumeTopology` from `hostSyncedDACGain` to `unknown` (the M15i's line, found by
   its ID line, the M12i's being the same text): one failure, the names test passing.
   ```text
   --- FAIL: TestTheExportMatchesTheIOSBaseline (0.01s)
       main_test.go:1059: row 32 (questyle.m15i), volumeTopology: the export's hostSyncedDACGain, the declaration's unknown
   ```
D. The tier list `[]string{"token"}`: 15 failures, the 13 earlier port-name cases and the two new ones, every token case
   passing; the new two:
   ```text
   lint_test.go:1073: the M15's name as the M15i's port name: the lint says [], want a problem saying "\"M15\" reaches this model row through the strict matcher, by its port name"
   lint_test.go:1073: the M15C's name as the M15i's port name: the lint says [], want a problem saying "\"Questyle M15C\" reaches this model row through the strict matcher, by its port name"
   ```
E. The tier list `[]string{"port name"}`: 16 failures, the 14 earlier token cases and the two new ones, every port-name
   case passing; the new two, the length problem still reported:
   ```text
   lint_test.go:1073: the M15i's token cut to M15, which the M15's name holds: the lint says [profile questyle.m15i: the name token "M15" is shorter than 4 characters], want a problem saying "\"M15\" reaches this model row through the strict matcher, by its token"
   lint_test.go:1073: the M15i's token cut to M15, which the M15C's name holds: the lint says [profile questyle.m15i: the name token "M15" is shorter than 4 characters], want a problem saying "\"Questyle M15C\" reaches this model row through the strict matcher, by its token"
   ```

### Runs

On `4fbffae4`, this record and the History lines staged, on Linux amd64 as a non-root user, Go 1.27.5 as above, the
`make` runs through the shared build slot (the gate from 15:33 to 16:13 UTC, the rest just after it):

```text
go env GOROOT                                        -> the go1.27.5 toolchain's root
<that root>/bin/gofmt -l <the three changed Go files> -> nothing listed
make fmt vet test build-all                          -> exit 0 in 2,417 s; go fmt rewrote nothing, the status after it
                                                        the two staged files alone
  make test: go test -p 4 -race -timeout 45m ./...   -> 96 packages ok, none failing, none cached, 16 with no test
                                                        files; cmd/bridge 2,321.1 s, internal/admin 1,807.0 s,
                                                        internal/manifest 1,638.5 s, the catalog's package 3.5 s,
                                                        the export's 48.4 s
  make build-all                                     -> check-build-tags: OK, then the six targets built
make docs-check                                      -> ok, the log checker counting 196 entries
go run ./scripts/dac-profiles/ios-export -check      -> sha256 073878aa…, the same as a fresh export of the catalog
GOOS=windows go vet of the two packages              -> clean
```

Before the gate, with this record staged, the packages that import the catalog (policy, dsdstate, playback, alsapcm,
and cmd/bridge's DSD, policy and DAC tests) passed without `-race`, and cmd/bridge's citation, docblock and
blank-keeper guards passed. After it, a test name nothing defines, planted in the staged entry's working copy, turned
the citation guard red naming this file alone; the entry's bytes were then put back, its staged blob unchanged. This
section was added after the gate and is the only change since; the uncached citation guard and `make docs-check` ran
again on the entry as it stands.

### Residual risk

`M15i` names no maker, and the UID cannot tell two products apart. For any product below whose unit reported a name
holding `M15i`, in order: the row's `hostSyncedDACGain` suppresses the app's low-volume warning, so a unit whose samples
iOS attenuates would miss a warning it is owed; the three heard DoP rates may play as noise there; and the diagnostic
ceiling (DSD256), PCM 768 kHz and the DSD512 statement may not hold, the last two overstating the M15's and the M15C's
published 384 kHz and DSD256 (the two pages above, and the M15i page's own "(M15 supports up to PCM384 and DSD256)"). A
saved DoP grant follows a unit only under the same stored port name and type and an applicable scope, whatever its UID.
The intake's findings, dated 2026-12-14:

| Product | Evidence and remaining risk |
|---|---|
| M12, M12i | The guarded spelling `M12` reaches no row by either matcher; the M12's actual iOS name is unverified. The M12i's observed name reaches its own row, exact. |
| M15 | A [published review](https://audiophilestyle.com/ca/reviews/questyle-m15-portable-dac-headphone-amp-review-r1148/) says to select `M15` on a computer; its Apple name is unverified. `M15` is guarded, `noMatch` by both matchers. If its name held `M15i`, the risks above in that order. |
| M15C | A [manual](https://manuals.plus/m/58a483ba4effe0cacedd60fa816aaf18ecc5033bfcc3e352e948233e151474ee) names `Questyle M15C`, guarded the same way. The [MFi record](https://device.report/questyle/m15c) titled "M15i Mobile Headphone Amplifier with DAC" holds the token, and no captured descriptor establishes that name: the highest-priority uncertainty. Under it the M15C takes this row by token and legacy pattern, with the risks above in that order. |
| M15i Special Edition | Blues Blue and Electro Purple unverified; the edition of the submitted unit is unknown. A unit of either reporting this name, or another holding `M15i`, takes this row, with the risks above. |
| M18i, M18i Max | Selection instructions for the M18i, no confirmed route for either. The risks above if either reports a name holding `M15i`. |
| Other portables | SIGMA, SIGMA Pro, MEX, Qlink-C, NHB15 and CMA18 Portable unverified; no name invented for any. The risks above if one reports a name holding `M15i`. |

An exact port name wins first; a longer name holding `m15i`, folded, takes this row when the M15i is its only token
claimant; two claimants are ambiguous to the strict matcher; and the live matcher's replay takes the first row in order
whose pattern lies in the name. So `M12i M15i` is ambiguous to the strict matcher and the M12i's (order 29) to the live
one, and the M15C's certification title takes this row by token and by legacy pattern, inheriting the profile and the
warning's suppression, while its longer name is an output identity of its own that no grant made on the observed port
reaches.

### The handoff for the iOS re-pin

1. The M12i (#2632, `b8c70a95`) and BTR17 (#2636, `d9b950db`) re-pins have merged on iOS main; B1321IOS takes the FC4
   and the Q1 Mark II together (`bridgeCommit` `12b5632f`). Build B1420's second PR, the M15i re-pin, on B1321IOS once
   it merges: copy the merged export byte for byte, its 31 earlier rows unchanged, and move `sha256`
   (`073878aa3697e8405e2d5b231c536f956cf235ab2a0fedbb84c1b0d35f105d2f`), `bridgeCommit` (this branch's full merge commit
   on main) and `rows` (32) together.
2. `DACProfilePresentation.byID` takes these notes verbatim, in order; the bridge carries the verdict and its provenance
   and exports no note:
   ```text
   DSD over DoP played up to DSD256 in testing on iOS.
   ```
   ```text
   It has no volume control of its own: the iOS slider sets its level, and the DAC applies it itself — iOS does not scale the samples at any volume.
   ```
   `firstConnectEducationCopy`, `recommendedModulatorProfile`, `contributedBy` and `capabilityCaveat` are set explicitly
   nil; the Questyle grouping and the M12i's sibling comment are updated.
3. `DoPEvidenceTests.expected`, transcribed by hand: DSD64, DSD128 and DSD256 heard (submission 2026-12-13); DSD512
   failed, `carrierRefused` (submission 2026-12-13); `dsdWithoutDoPStatement` through DSD512 (maker, 2026-12-14).
4. `DACNameMatcherParityTests`: the observed pair `("M15i Mobile Headphone Amplifier", "questyle.m15i")`, the five
   positive names, and `M15` and `Questyle M15C` in the corpus and `knownSiblings`, `M12` kept; no M15i exception,
   `strictOnlyRows` or `declaredReplays` entry. Test the collisions both ways, the separation from the M12i, the values,
   the sorted Questyle group, the notes and no native-USB advisory. `hostSyncedDACGain` suppresses the low-volume
   warning and keeps the USB 0.9 probe guard (only `.dacOwnsGain` takes the exemption): test the Diagnostics sweep and
   the wizard probes on USB, each blocked at 1.0 and allowed at 0.55, and the wired Headphones route apart.
5. `DoPAdmissionTests.test_theExportAtDSD512`: the M15i in `refused`, pinned apart as `.failed(at: .dsd512)`; 23
   refused, 5 blocked, 4 ask first; the statement alone refuses nothing at equality; the six legacy cross-check
   exceptions remain.
6. Saved permissions on `.usbAudio`, exact model scope: unknown grants lapse; the three heard rates ask again and When
   needed converts until acknowledged; the same name and type with another UID shares the grant; a Stop and an
   unanswered question block until a go-ahead; DSD512 refuses before either, When needed converting and Never refusing;
   the token display name and the wired Headphones route are identities of their own. Test the hypothetical M15C
   certification title, `M15i Mobile Headphone Amplifier with DAC`, apart on USB: the M15i token match, the warning
   suppressed, and a fresh question for the heard rates despite the observed port's grant; keep it out of the observed
   names.
7. `docs/DoPRateCeiling.md`: a §6.25 dated 2026-12-13, its audit row, the risks dated 2026-12-14 and the USB
   permissions; §6.22's outstanding M15i assessment updated, its history kept; §6.23 and §6.24 are the FC4's and the Q1
   Mark II's.
