## 2026-12-26 — B1777: the iBasso DC07 Ultra joins the DAC catalog

Branch `feat/b1777-ibasso-dc07-ultra-row`, from main `9c22b6f48bf0d3402af3ce991b81740c2dfd1352` (#1719's merge, where
`origin/main` stood), clean at the start; the checkout has no `origin` remote, so `go.mod`'s module path named the
repository. There: 67 profiles, 31 with `ios`, ending with `questyle.m15i` at order 31; 84 known siblings, the last
`Questyle M15C`; and the export's SHA-256 `c011eb1328b57d3205dd2b5385c0d6ef5aa857238b3bdff0600d61adf28a531b`, over which
neither matcher claimed any of the row's four spellings or its three siblings. Commits: `00d2c75c`, the row, its cases
and the export; and this record's, with two long forms in `ops/History-rules-dac-catalog.md` (line 7: the row held by
its ID; line 13: the siblings, the count 87 and the six lint cases). No line of `.claude/rules/dac-catalog.md` changes,
nor the matchers, the lint's rules, the schema or the export's format. Every Go run: go.mod's 1.27.5
(`GOTOOLCHAIN=go1.27.5`), `GOFLAGS='-p=4 -tags=ts_omit_webclient,ts_omit_debugeventbus'` and `GOMAXPROCS=4`.

### The submission and the page

A wizard run of 2026-12-25 (app 2.3 (18), iOS 27.3), every date drawn from it that day's. It stays outside the
repository; nothing here or in the row names a person or a unit. Its port is `iBasso DC07 Ultra`, 17 ASCII bytes with no
space before or after: `69 42 61 73 73 6f 20 44 43 30 37 20 55 6c 74 72 61`. Route `USBAudio`, `reportedAsHeadphones`
false; the UID's manufacturer field `iBasso`, its product field the port name; two channels, labelled the port name
followed by ` 1` and ` 2`. Its answers: the model entered as `Dc07Ultra`, direct USB-C, bus-powered, a volume control of
its own, the iOS slider not changing the level, 32 bits, no notes.

The DSD sweep: DSD64, DSD128 and DSD256 each negotiated its exact carrier (176,400, 352,800 and 705,600 Hz) on all three
attempts, at the lock proxy on 3/3 and refused on 0/3, every attempt at iOS volume 1, and each rate was answered
`cleanTone`; settle 400, 0 and 0 ms at each, no stall or underrun. Each hearing stands on its own. DSD512 had no attempt
and no answer. The skipped-carrier rule, iOS `docs/DACProfilingWizard.md` §6 step 7, as the brief quotes it:

> A DSD512 the wizard skipped (§2 step C), with no DSD512 attempt, is `failed` as `carrierRefused` only when that submission's PCM results show 1411.2 kHz requested and a different rate negotiated (768 kHz on the FiiO KA17, 2026-11-02, and on the Onix Beta XI2, 2026-11-17); every other unattempted rate stays unrecorded, a missing 1411.2 kHz result or one that failed with no negotiated rate included, because the skip alone proves no refusal.

This run requested 1,411,200 Hz and negotiated 768,000 Hz, so DSD512 is `failed`, `carrierRefused`. The PCM sweep was
exact at 44.1, 48, 88.2, 96, 176.4, 192, 352.8, 384, 705.6 and 768 kHz. DSD256 settled clean at 150, 250, 400 and 700
ms; DSD64 to PCM 44.1 kHz and PCM 44.1 to 96 kHz were clean at 150 ms; a cold DSD64 start was clean at +0 ms; PCM 44.1
kHz, DSD64, PCM 96 kHz, DSD64 gave `noClicks`; and a 40 ms IO buffer request got 40 ms at 44.1 kHz and 1.333 ms at 768
kHz. So every time is null, the buffer on its default, the cushion being reserved for Chord. No hidden mode was
reported. Volume is `dacOwnsGain`, stated by the answers, not measured: every attempt ran at iOS maximum, so nothing
below it splits the answers or shows whether iOS scales the samples there (the Fosi Audio MD3's reasoning,
`profiles.json:2846`).

`https://ibasso.com/product/dc07ultra/` was asked once, on 2026-12-26: HTTP 200, `text/html`, no redirect. Its figures
are inside its images, read that day for the brief and not again here:

```text
PCM: Up to 32bit/768kHz
DSD: Native DSD 512x
UAC 2.0 connects to phones and computers, supporting full decoding of DSD512 and PCM up to 32bit/768 kHz.
When the screen is off or on the home screen, rotate the [knob] to adjust the volume.
```

It names no DoP, and gives UAC 1.0 for Switch and PS5, shown as `UAC1`. Its title writes `DC07Ultra`, its specification
image `iBasso DC07 Ultra`.

### The row and its export

Profile 68, `ibasso.dc07ultra` (`profiles.json:3093-3154`), named `iBasso DC07 Ultra`, maker `iBasso`, order 32. iOS's
alone: `match` empty, `native` and `timing` null, `caveats` empty, so `hiddenMode` exports false. `heardBitRates`
[2822400, 5644800, 11289600] and `refusedBitRates` [22579200], dated 2026-12-25; the legacy ceiling DSD256. The maker's
DSD512, dated 2026-12-26, is native DSD and names no DoP: `statedMaxBitRate` 0 and `statedWithoutDoP {kind: dsd,
maxBitRate: 22579200}`, the Jr. Macaron's form, no native claim for the bridge. PCM 768,000 Hz at 32 bits, measured and
stated. The name carries the maker and model, and no second product was found reporting it: an ordinary model row in the
MD3's form, the name whole as port name, legacy pattern and token, with no excluded token and not strict-only.

The known siblings gain `iBasso-DC-Series`, `IBASSO-DC-Series` and `iBasso DC07 Pro` (`:129-131`), 87 in all, both
spellings of the series name because an exact port name keeps its case (`lint.go:850-870`). The export test's eleventh
declaration (`main_test.go:707-731`), its four names (`:798-801`, the first alone observed) and its siblings
(`:840-842`) were written by hand from the facts above before the row existed. The by-ID guard holds an eighth row
(`dacprofile_test.go:409`), and the sibling lint's table goes from 29 cases to 35 (`lint_test.go:1066-1083`): each new
sibling as the row's port name, and the row's token widened to `iBasso`, which all three hold.

`go run ./scripts/dac-profiles/ios-export` wrote the export, and nothing in it or the baseline was edited by hand: 32
rows, the first 31's bytes and the top-level keys unchanged, 76 lines added; SHA-256
`f12b6413f5a307ba13807a9fe205d1169b6706ff49a808d6f6551d8050b6f53b`, the same from `-check`, both exit 0. `od -c` shows
the port name's 17 characters inside their quotes in `profiles.json` (`:3129`) and in the export (`:1954`).

### Three earlier rows, and a correction

Matcher wording alone changed in three `ios` lines, to say when a longer name holding a row's token takes the row; no
key, value or evidence moved. The Jr. Macaron's (`:2908`) and the M15i's (`:3090`) now say that another unit reporting
the same name would take the row, and a longer name holding it only where the strict matcher finds no exact name and no
other eligible token match, or where no earlier legacy pattern matches. The M12i's assessment of 2026-12-14 (`:2970`)
now says "only where no other eligible row also matches by token after exclusions", since `M12i JM98MAX 2` holds the
JM98MAX's token too, and that row's own exclusion leaves the M12i's alone.

B1420V's entry (`ops/engineering-log/2026-12/2026-12-15-b1420v--fix-b1420v-m15i-volume-unknown.md:104-106`) calls what
its focused runs covered "the packages that import the catalog". They were four packages that import the catalog; others
include `cmd/bridge` and `internal/player/playback/playbacktest`. Its results stand; that entry and B1420's are
untouched.

### The keys

`parity` (`main_test.go:906-1011` at the base, `:942-1047` now) and `namesApart` (`:1220-1314`, `:1256-1350`) pass both
ways: no other row's pattern or token and no generic name lies inside the row's name, it lies inside none of theirs or
of the corpus, and no row reaches any of the three new siblings. `iBasso Jr. Macaron` shares `iBasso` alone, no key of
either. Neither frozen list of the baseline holds a DC07 Ultra name. Asked of the fresh export through `strictMatch` and
`firstHit` (`:245-286`), by a test in a scratch overlay, the status empty after, no hypothetical declared:

| Name | Strict | Live first hit |
|---|---|---|
| `iBasso DC07 Ultra` (observed), and with one trailing space | exact | `ibasso.dc07ultra` |
| `ibasso dc07 ultra`, `IBASSO DC07 ULTRA`, `iBasso DC07 Ultra (longer)` (the last hypothetical) | token | `ibasso.dc07ultra` |
| `iBasso-DC-Series`, `IBASSO-DC-Series`, `iBasso DC07 Pro`, `Macchiato` | `noMatch` | none |
| `Macaron` | exact, `ibasso.jrmacaron` | `ibasso.jrmacaron` |
| `iBasso DC07 Ultra Macaron` (hypothetical) | `ambiguous` | `ibasso.jrmacaron` (order 28) |
| `M12i M15i` (hypothetical) | `ambiguous` | `questyle.m12i` (order 29) |
| `M12i JM98MAX 2` (hypothetical) | token, `questyle.m12i` | `jcally.jm98max` (order 15) |

### Reds and controls

Each prediction was written before its run, and each run matched it and the brief's count. `…` is `-count=1`.

```text
1. the ID in the by-ID guard, no row: 1 failure
$ go test … -run '^TestAnIOSOnlyRowMatchesNoUnit$' ./internal/player/dacprofile/
dacprofile_test.go:411: the embedded database holds no ibasso.dc07ultra row
2. the declaration, its names and siblings: 6 (the sibling lists cut to their ends, :1432 once for each sibling)
$ go test … -run '^(TestTheExportMatchesTheIOSBaseline|TestAnAddedRowAndEveryOtherRowKeepTheirOwnNames)$' ./scripts/dac-profiles/ios-export/
main_test.go:1087: the catalog's known siblings are [… "Questyle M15C"], the baseline's and then the declared ones [… "Questyle M15C" "iBasso-DC-Series" "IBASSO-DC-Series" "iBasso DC07 Pro"]
main_test.go:1087: the export has 31 rows, the baseline 21 and the declarations 11
main_test.go:1428: ibasso.dc07ultra is declared past the baseline and not in the export
main_test.go:1432: the sibling "iBasso-DC-Series" is declared and not among the catalog's known siblings, which its lint keeps off every model row
3. the six lint cases: 1, fatal at the first of them
$ go test … -run '^TestNoKnownSiblingReachesAModelRow$' ./internal/player/dacprofile/
lint_test.go:1088: the embedded database holds no ibasso.dc07ultra row, or not "iBasso-DC-Series" among the known siblings
4. the row without its export: ./internal/player/dacprofile/ ok, and the golden alone of the three export tests, 3 times
$ go test … -run '^(TestTheExportIsItsGolden|TestTheExportMatchesTheIOSBaseline|TestAnAddedRowAndEveryOtherRowKeepTheirOwnNames)$' ./scripts/dac-profiles/ios-export/
main_test.go:55: DACCatalog.ios.json is not a fresh export of the catalog: write it with ios-export
main_test.go:126: -check on DACCatalog.ios.json: the file is not a fresh export of the catalog: run ios-export without -check to write it, …
main_test.go:144: a run without -check did not write the fresh export (<nil>)
```

Each control began at `00d2c75c` with an empty `git status --porcelain` and wrote no export. A to C changed one
committed file once, ran the second red's command and ended with `git checkout HEAD -- <file>`; D to F ran on scratch
overlays, since discarded: D and E with the third red's command, F with the first's. After each, the status was empty
and `HEAD` unchanged.

- **A**, the row's legacy pattern cut to `iBasso` in `profiles.json`: 13, the whole dacprofile package passing beside it
  (the lint compares no legacy pattern across rows). The parity's 4: `row 32 (ibasso.dc07ultra), legacyPatterns: the
  export's [iBasso], the declaration's [iBasso DC07 Ultra]`, and each new sibling's first hit now the row.
  `namesApart`'s 9: the pattern `lies inside ibasso.jrmacaron's name "iBasso Jr. Macaron"`, twice, once from each added
  row's side; `its name "iBasso" is the strict matcher's ""`; and two for each sibling, which holds the pattern and is
  the live matcher's `ibasso.dc07ultra`. The Macaron, earlier in order, still wins its own name.
- **B**, the declaration's `dsd256` moved from `Heard` to `Failed`, `carrierRefused`: 1, the parity's, `row 32
  (ibasso.dc07ultra), evidence: the export's map[failed:[…dsd512…] heard:[…dsd64…dsd128…dsd256…] …], the declaration's
  map[failed:[…dsd256…dsd512…] heard:[…dsd64…dsd128…] …]`; the names test passed.
- **C**, its `VolumeTopology` to `unknown`: 1, the parity's, `row 32 (ibasso.dc07ultra), volumeTopology: the export's
  dacOwnsGain, the declaration's unknown`; the names test passed.
- **D**, `lint.go:857`'s tiers cut to `[]string{"token"}`: 18, the table's 17 port-name cases, the last three wanting
  each new sibling to reach the row `by its port name`, and the fixture's exact port.
- **E**, the tiers cut to `[]string{"port name"}`: 19, the table's 18 token cases, the last three wanting `by its token`
  of each new sibling, and the fixture's token refusal.
- **F**, the loaded row given one placeholder match before the iOS-only rows are chosen: 1, the guard's other branch,
  `ibasso.dc07ultra holds 1 match alternatives (null: false), a native claim false and a timing false: …`.

### Runs

On Linux amd64 as a non-root user. Both packages with `-v`, before the first commit and again after the last restore:
ok, the catalog's 32 tests passing and one skipped (`TestTheKernelSeedIsThePinnedTags`, which wants a `-kernel-quirks`
file), the export's 10 and their 10 subtests. Both with `-race -timeout 45m`: ok, 3.7 s and 45.7 s. `go vet` of both,
and for Windows: clean. Beyond the brief's list, without `-race`: the policy, dsdstate, playback and alsapcm packages,
and cmd/bridge's DSD, DAC and policy tests: ok. With this record and the History lines staged: the pinned `gofmt -l` of
the three test files listed nothing, `make docs-check` was ok, cmd/bridge's citation, docblock and blank-keeper guards
passed, and `-check` gave the hash above; `make docs-check` and the citation guard then ran again on the entry as it
stands. The full gate, `make fmt vet test build-all`, has not run on this branch: it is owed before the merge.

### Residual risk, as found 2026-12-26

| Product or mode | Evidence and remaining risk |
|---|---|
| Older iBasso dongles | Public hardware probes show `iBasso-DC-Series` at 262a:9302 and 262a:187c, and `IBASSO-DC-Series` at 262a:187a. Both spellings are guarded. |
| DC07 Pro | `iBasso DC07 Pro` is the Linux `sound/usb/quirks.c` comment for 2fc6:f0b7. Its iOS port name is unverified; that spelling is guarded. |
| DC07, DC04 Ultra, DC-Elite | No observed iOS names, and none invented. Kernel comments for 0661:0883 and 2fc6:f0b5 identify the latter two products only. |
| Jr. Macaron | `Macaron` takes its own row, and `Macchiato` stays guarded. The kernel's 262a:1a0b Macaron label establishes no new port name. |
| DC07 Ultra in UAC 1.0 | No measurements or observed name. Reusing the same name would show PCM 768 kHz and DSD256, which may overstate what that mode can do. Its PCM, DoP and volume behaviour are unverified. |

The measured rates fit UAC 2.0; no selector position was reported. A shared exact name inherits the row. A longer name
holding the whole token, folded, takes it only as the sole eligible token match after exclusions, with no exact winner;
the live matcher takes the first pattern in order. If the gain of an output that took this row differed, the first risk
is `dacOwnsGain`'s: the USB high-volume probe exemption and the advice to set iOS to maximum. Then the three DoP rates,
possible noise there, and overstated ceilings. A saved DoP grant is shared only under the same stored name and type and
an applicable scope, whatever the UID.

### The handoff for the iOS re-pin

1. After this PR merges, copy the export byte for byte and move `DACCatalogExportPinTests`' `sha256`, full merged
   `bridgeCommit` and `rows` (32) together, the preceding 31 rows preserved.
2. `DACProfilePresentation.byID` takes these notes verbatim, in order; the bridge exports none:
   ```text
   DSD over DoP played up to DSD256 in testing on iOS.
   Set iOS volume to maximum and use the DAC's own volume so iOS does not scale the samples.
   ```
   `firstConnectEducationCopy` takes the MD3's form: `iBasso DC07 Ultra has its own volume control. Set iOS to maximum
   and use the DC07 Ultra's volume so iOS does not scale the samples.` Set `recommendedModulatorProfile`,
   `contributedBy` and `capabilityCaveat` explicitly nil.
3. Hand-transcribe `DoPEvidenceTests.expected`: three hearings and DSD512 `carrierRefused`, dated 2026-12-25;
   `dsdWithoutDoPStatement` through DSD512, maker 2026-12-26.
4. `DACNameMatcherParityTests` gains the observed pair, the four positive spellings, and all three guards in the corpus
   and `knownSiblings`; no new exception, `strictOnlyRows` or `declaredReplays` entry. Check both-way collisions, the
   Macaron's separation, the sorted iBasso group, values, notes and card. Keep the low-volume warning and the
   undismissed card below 0.9. Test the USB Diagnostics and wizard probe exemption at 1.0 with a rejecting counterpart:
   an unmatched USB output and a matched row whose volume is `unknown`, refused at 1.0 and allowed below the threshold.
   Test the wizard's fallback with its own volume answers absent, so that the matched row decides. State the wired
   Headphones expectation on its own (B1316's handoff, items 3 to 5).
5. `DoPAdmissionTests.test_theExportAtDSD512` puts this row in refused, pinned apart as `.failed(at: .dsd512)`: 23
   refused, 5 blocked, 4 ask first. The statement alone refuses nothing at equality; six legacy exceptions remain.
6. Test saved permissions on `.usbAudio`, exact model scope. Unknown grants lapse; the three heard rates ask again, and
   When needed converts until acknowledgement; the same name and type with another UID shares the grant; Stop and
   unanswered block until go-ahead. DSD512 refuses before either, When needed converts and Never refuses. The lowercase
   token route and wired Headphones have separate identities.
7. `docs/DoPRateCeiling.md` gets §6.25 dated 2026-12-25 (B1420's handoff gave the M15i that number: check it is free),
   its audit row, risks dated 2026-12-26 and USB permissions, the UAC 1.0 uncertainty and the probe risk included. Read
   the current adoption procedure before the re-pin and run its red-first cases and both negative controls.
