## 2026-12-17 — B1460: a second Questyle M12i run sets PCM entry to 250 ms

Branch `feat/b1460-questyle-m12i-second-run`, started clean on local `main` at
`9fabc5f473a0b71f65c5f1ddd314689cdad1ea1e` (`9fabc5f4`, #1689, the cited base; no remote fetch was available
in this offline checkout, so `origin/main` was not queried). At that base: 68 profiles, 32 with `ios` (32
exported rows), 84 known siblings; `questyle.m12i` is profile 65, `ios.order` 29; `DACCatalog.ios.json` is
45,322 bytes with SHA-256 `a4ef452ba11136561237b6b15295451de16fcdcdcbfa6dd62f39fb395c6a1778`. Implementation
commit: `d0f6119e64fedc86652f5fb417c2b89e337d3c01` (`d0f6119e`, changing only
`internal/player/dacprofile/profiles.json`, `scripts/dac-profiles/ios-export/main_test.go`, and
`scripts/dac-profiles/ios-export/DACCatalog.ios.json`). No rules file or `ops/History-rules-dac-catalog.md`
changes: lines 7 and 13 of `ops/History-rules-dac-catalog.md` bind `questyle.m12i`'s by-ID and sibling
treatment, neither of which moves, and `TestAnIOSOnlyRowMatchesNoUnit` requires top-level `timing` to stay
null, which is untouched. Every Go command ran on Go 1.27.5 (`go.mod`'s toolchain) on Linux x86_64 with
`-tags ts_omit_webclient,ts_omit_debugeventbus`; the focused test runs written with `…` below also passed
`-count=1`, and the export check, static analysis and the full race target did not.

### The two submissions

The original run was created 2026-12-08T22:47:07Z (schema 2, app 2.3 (18), iOS 27.2.1). It created
`questyle.m12i` in bridge #1661 (`f2020395`), re-pinned in iOS #2632: DSD64, DSD128 and DSD256 heard with
3/3 lock proxies at iOS volume 0.55; DSD512 skipped after the PCM sweep's 1411.2 kHz request negotiated
768 kHz; no volume control of its own and the iOS slider changing its level (`hostSyncedDACGain`); every
timing rung clean and all five waits null; Questyle's M12i product page read 2026-12-09
(`PCM: 44.1kHz - 768kHz (16/24/32Bit)` and DSD512 naming no transport).

The verifying run was created **2026-12-17T07:00:23Z** (schema 2, app 2.3 (18), iOS 27.3), on a second unit
and a second host. Its app predates the row, so its absent matched ID does not authorise a new entry.

- Port: `M12i Mobile Headphone Amplifier`, classed as Headphones again, manufacturer `Questyle`, direct USB-C,
  bus-powered. Its 31 ASCII bytes:

  ```text
  4d 31 32 69 20 4d 6f 62 69 6c 65 20 48 65 61 64
  70 68 6f 6e 65 20 41 6d 70 6c 69 66 69 65 72
  ```

- Volume answers: no volume control of its own; the iOS slider changes its level.
- Stated bit depth: 32 bits, agreeing with Questyle's 2026-12-09 figure.
- PCM sweep: exact at 44.1, 48, 88.2, 96, 176.4, 192, 352.8, 384, 705.6 and 768 kHz; 1411.2 kHz negotiated
  768 kHz.
- DoP attempts (all nine matched their carriers and reached the lock proxy; no stall, underrun or carrier
  refusal):

  | Rate | Second listening | Recorded iOS volume |
  |---|---|---:|
  | DSD64, 176.4 kHz carrier | Clean tone, 3/3 at proxy | 0.95 |
  | DSD128, 352.8 kHz carrier | Clean tone, 3/3 at proxy | 0.90000004 |
  | DSD256, 705.6 kHz carrier | Click then tone, 3/3 at proxy | 0.90000004 |
  | DSD512, 1411.2 kHz carrier | No attempt; PCM renegotiated to 768 kHz | — |

  The verdict is heard at DSD64, DSD128 and DSD256 (click then tone is heard); skipped DSD512 is failed as
  `carrierRefused` because the PCM sweep readback establishes the refusal.

- **DSD settle** (705.6 kHz carrier, every rung rate-matched with proxy reached; engine readbacks
  `attempt.settleMillis` matched 150, 250, 400, 700 and 1000 ms):

  | ms | Answer |
  |---:|---|
  | 150 | Click then tone |
  | 250 | Click then tone |
  | 400 | Clean tone |
  | 700 | Click then tone |
  | 1000 | Click then tone |

- **PCM entry** (both steps offered and run, every predecessor negotiated and every destination rate matched;
  engine readbacks matched 150, 250 and 150 ms):

  | Step | 150 ms | 250 ms |
  |---|---|---|
  | DSD64 → PCM 44.1 kHz | Click then tone | Clean tone |
  | PCM 44.1 → 96 kHz | Clean tone | No further rung needed |

- **Other times**:
  - IO buffer: 40 ms requested at both rates; 40 ms granted at 44.1 kHz and 1.333 ms at 768 kHz (preference not
    honoured across rates).
  - Cold start: counted cold DSD64 activation 1.036 s after replug, exact 176.4 kHz carrier, proxy reached and
    clean at +0 ms (`notNeeded`).
  - Transition cushion: PCM 44.1 kHz → DSD64 → PCM 96 kHz → DSD64, no clicks reported,
    `everyStepNegotiated == false`. The recorded aggregate does not identify the unsuccessful leg or its cause;
    no claim is made that the whole sequence negotiated. The cushion is Chord-only.

### Field dispositions and reasoning

| Field | Base value | Second run | Disposition |
|---|---|---|---|
| `id`, `name`, `match`, `native`, top-level `timing`, `caveats` | `questyle.m12i`, `Questyle M12i`, `[]`, `null`, `null`, `[]` | No USB identity; top-level `timing` belongs to bridge player | Unchanged |
| `dop.heardBitRates` | `[2822400, 5644800, 11289600]` | DSD64, DSD128, DSD256 heard again | Unchanged |
| `dop.refusedBitRates` | `[22579200]` | No DSD512 attempt; 1411.2 kHz negotiated 768 kHz | Unchanged |
| `dop.statedMaxBitRate`, `statedWithoutDoP` | `0`, `{"kind":"dsd","maxBitRate":22579200}` | Questyle 2026-12-09 figure names no transport | Unchanged |
| `dop.analogVolumeControls`, `unityAtRawMax`, `dop.source` | `[]`, `[]`, listening 2026-12-08 | First run retains original rate credits | Unchanged |
| `ios.order`, `maker`, `nameScope`, `siblingNote` | `29`, `Questyle`, `model`, `null` | Same model | Unchanged |
| `ios.legacyPatterns`, `nameTokens`, `excludedTokens`, `portNames` | `["M12i"]`, `["M12i"]`, `[]`, `["M12i Mobile Headphone Amplifier"]` | Same 31-byte port name | Unchanged |
| `ios.legacyCeilingBitRate`, `ios.pcm` | `11289600`, `{"maxRateHz":768000,"bitDepth":32}` | Exact to 768 kHz, 32 bits stated | Unchanged |
| `ios.volumeTopology` | `hostSyncedDACGain` | Draft `unknown` (volumes 0.95 / 0.90000004) | Unchanged (`hostSyncedDACGain`) |
| `ios.timing.ioBufferMs` | `null` | 40 ms not honoured at 768 kHz (1.333 ms) | Unchanged (`null`) |
| `ios.timing.dsdResyncMs` | `null` | Clean at 400 ms; clicks at 150, 250, 700, 1000 ms | Unchanged (`null`) |
| `ios.timing.pcmEntryResyncMs` | `null` | 150 ms click / 250 ms clean on DSD64→PCM 44.1; 150 ms clean on PCM 44.1→96 | **Changed to `250`** |
| `ios.timing.coldStartExtraMs` | `null` | Clean at +0 ms (`notNeeded`) | Unchanged (`null`) |
| `ios.timing.transitionCushionMs` | `null` | No clicks, `everyStepNegotiated == false`; Chord-only | Unchanged (`null`) |

#### Why only PCM entry changes

- **PCM entry (`250` ms):** Both PCM-entry transitions share `pcmEntryResyncMs`, which takes the longer
  shortest clean rung: 250 ms (DSD64 → PCM 44.1 kHz clicked at 150 ms and was clean at 250 ms; PCM 44.1 →
  96 kHz was clean at 150 ms). With no DSD profile wait set, PCM's fallback is 150 ms, so the above-default
  250 ms measurement is written (0.25 s, outcome `measured`). The first unit's clean 150 ms entry does not
  justify a shorter wait for the second unit, and the engine readbacks (`attempt.settleMillis`: 150, 250, 150
  ms) confirm the engine actually slept 250 ms rather than merely being asked for it.
- **DSD settle stays `null`:** The shortest clean rung is 400 ms, within the 400 ms default. The clicks at
  700 ms and 1000 ms do not follow the wait — a longer wait did not remove them. They are recorded in the
  provenance without diagnosing their cause.
- **IO buffer, cold start and cushion stay `null`:** The 40 ms IO buffer request was not honoured at 768 kHz
  (1.333 ms granted); the cold start was clean at +0 ms (`notNeeded`); the transition-cushion sequence
  reported no clicks with `everyStepNegotiated == false` (the unsuccessful leg and its cause are unrecorded,
  so no claim is made that the sequence negotiated whole) and the cushion is Chord-only.

#### Volume stays `hostSyncedDACGain`

The two units' volume observations are distinct and do not constitute two independent qualifying volume
determinations:

- The **first unit** (2026-12-08) had 3/3 lock proxies and a hearing at DSD64, DSD128 and DSD256 at iOS
  volume 0.55, with no volume control of its own and the iOS slider changing its level, clearing the
  classification threshold (`hostSyncedDACGain`).
- The **second unit** (2026-12-17) corroborated the stated control answers (no own control, slider changes
  level) and below-maximum listening on a Headphones route (where the USB-only probe guard permits these
  readings), but its attempts ran at iOS volume 0.95 (DSD64) and 0.90000004 (DSD128 and DSD256). The deciding
  predicate requires a heard rate with every recorded attempt on rate, at proxy, and strictly below 0.9 (even
  exactly 0.9 fails), so the second draft fell back to `unknown` (B964's no-DoP note does not apply with a
  DSD256 evidence ceiling).
- Only the first unit clears the threshold; the existing `hostSyncedDACGain` class and its notes stand. Bridge
  #1690 (`23632ea62`, B1420V) changed `questyle.m15i` alone because of its single unit and a possible M15C
  certification title containing `M15i`. `questyle.m12i` has a distinct name and no corresponding identified
  sibling collision.

#### Provenance and source precedent

Following the two-run precedent on `fiio.btr17` (`internal/player/dacprofile/profiles.json:2681-2684`,
`:2717-2719`; B1316):

- The `dop:` provenance line (`profiles.json:2966`) and `dop.source` (`:2929-2932`) are unchanged byte for
  byte: each rate keeps the 2026-12-08 run that first established it, and Questyle's maker statement keeps
  2026-12-09 verbatim.
- The `ios:` provenance line (`profiles.json:2967`) keeps its `wizard submission 2026-12-08 (` head, original
  account, manufacturer evidence, original 0.55 measurement, and the 2026-12-09 and 2026-12-14 sibling
  assessments, replacing only its trailing `and every time null, every timing rung clean` with the account of
  both runs (one printable-ASCII JSON string, no `<`, `>`, `&` or `@`).

### The export

Generated from the repository root with `ios-export` (never hand-edited): 32 rows, 45,321 bytes, SHA-256
`3ddfee88dcbec5555b3e2a93da344bf677501edb98d52a91350082b25b4329e0`. Comparing in memory against the base
export (`a4ef452ba11136561237b6b15295451de16fcdcdcbfa6dd62f39fb395c6a1778`, 45,322 bytes) with only
`questyle.m12i`'s `pcmEntryResyncMs` changed from `null` to `250` matched byte for byte (45,321 bytes, one
byte shorter). Parsed comparison confirmed all top-level keys and all other 31 rows are identical, and only
`timing.pcmEntryResyncMs` on row 29 (`questyle.m12i`) changed. Both the catalog and export copies of the port
name were verified to hold the exact 31 ASCII bytes above; every other catalog row, `dop:`, `dop.source` and
all 84 known siblings were verified unchanged against `9fabc5f4`.

```text
@@ -1721,3 +1721,3 @@
         "dsdResyncMs": null,
-        "pcmEntryResyncMs": null,
+        "pcmEntryResyncMs": 250,
         "coldStartExtraMs": null,
```

### Reds, greens and negative controls

`…` stands for `-count=1 -tags ts_omit_webclient,ts_omit_debugeventbus`. Every prediction was stated before
running and matched verbatim.

#### Base

```text
$ go run -tags ts_omit_webclient,ts_omit_debugeventbus ./scripts/dac-profiles/ios-export -check
scripts/dac-profiles/ios-export/DACCatalog.ios.json: sha256 a4ef452ba11136561237b6b15295451de16fcdcdcbfa6dd62f39fb395c6a1778
the same as a fresh export of the catalog
$ go test … -v -run '^TestTheExportIsItsGolden$' ./scripts/dac-profiles/ios-export/
=== RUN   TestTheExportIsItsGolden
    main_test.go:53: DACCatalog.ios.json: sha256 a4ef452ba11136561237b6b15295451de16fcdcdcbfa6dd62f39fb395c6a1778
--- PASS: TestTheExportIsItsGolden (0.01s)
PASS
$ go test … ./internal/player/dacprofile/ ./scripts/dac-profiles/ios-export/
ok  	github.com/acoseac/1-bit-bridge/internal/player/dacprofile	0.197s
ok  	github.com/acoseac/1-bit-bridge/scripts/dac-profiles/ios-export	2.787s
```

#### Red 1 — declaration before data

Edited `scripts/dac-profiles/ios-export/main_test.go` (hand-written declaration for `questyle.m12i`: added
`Timing: dacprofile.IOSTiming{PCMEntryResyncMs: ptr(250)}` and updated its comment; `gofmt -l` clean).

```text
$ go test … -v -run '^(TestTheExportMatchesTheIOSBaseline|TestAnAddedRowAndEveryOtherRowKeepTheirOwnNames)$' ./scripts/dac-profiles/ios-export/
=== RUN   TestTheExportMatchesTheIOSBaseline
    main_test.go:1085: row 29 (questyle.m12i), timing: the export's map[coldStartExtraMs:<nil> dsdResyncMs:<nil> ioBufferMs:<nil> pcmEntryResyncMs:<nil> transitionCushionMs:<nil>], the declaration's map[coldStartExtraMs:<nil> dsdResyncMs:<nil> ioBufferMs:<nil> pcmEntryResyncMs:250 transitionCushionMs:<nil>]
--- FAIL: TestTheExportMatchesTheIOSBaseline (0.01s)
=== RUN   TestAnAddedRowAndEveryOtherRowKeepTheirOwnNames
--- PASS: TestAnAddedRowAndEveryOtherRowKeepTheirOwnNames (0.13s)
FAIL
FAIL	github.com/acoseac/1-bit-bridge/scripts/dac-profiles/ios-export	0.143s
```

Exit 1. Running the full `./scripts/dac-profiles/ios-export/` package at this stage also propagated that exact
timing discrepancy to the two predicted fixture tests alone (`TestAnAdditionIsHeldToItsDeclaration` at `:1195`
and `TestAStrictOnlyRowIsExemptFromTheLiveMatcherAlone` at `:1571`, with empty names/declaration problem
lists), while `TestTheExportIsItsGolden` and the other 16 passing tests/subtests stayed green.

#### Red 2 — catalog before regenerated export

Edited only `internal/player/dacprofile/profiles.json` lines 2960 and 2967.

```text
$ go test … -v ./internal/player/dacprofile/
--- SKIP: TestTheKernelSeedIsThePinnedTags (0.00s)
ok  	github.com/acoseac/1-bit-bridge/internal/player/dacprofile	0.192s
```

32 catalog tests passed; `TestTheKernelSeedIsThePinnedTags` skipped without its `-kernel-quirks` file, as at
the base.

```text
$ go test … -v -run '^(TestTheExportIsItsGolden|TestTheExportMatchesTheIOSBaseline|TestAnAddedRowAndEveryOtherRowKeepTheirOwnNames)$' ./scripts/dac-profiles/ios-export/
=== RUN   TestTheExportIsItsGolden
    main_test.go:53: DACCatalog.ios.json: sha256 a4ef452ba11136561237b6b15295451de16fcdcdcbfa6dd62f39fb395c6a1778
    main_test.go:55: DACCatalog.ios.json is not a fresh export of the catalog: write it with ios-export
    main_test.go:126: -check on DACCatalog.ios.json: the file is not a fresh export of the catalog: run ios-export without -check to write it, "DACCatalog.ios.json: sha256 a4ef452ba11136561237b6b15295451de16fcdcdcbfa6dd62f39fb395c6a1778\n"
    main_test.go:144: a run without -check did not write the fresh export (<nil>)
--- FAIL: TestTheExportIsItsGolden (0.01s)
=== RUN   TestTheExportMatchesTheIOSBaseline
--- PASS: TestTheExportMatchesTheIOSBaseline (0.01s)
=== RUN   TestAnAddedRowAndEveryOtherRowKeepTheirOwnNames
--- PASS: TestAnAddedRowAndEveryOtherRowKeepTheirOwnNames (0.13s)
FAIL
FAIL	github.com/acoseac/1-bit-bridge/scripts/dac-profiles/ios-export	0.158s
```

Exit 1, three errors in `TestTheExportIsItsGolden` (`:55`, `:126`, `:144`) and log line `:53`.

#### Green — regenerate, verify and commit

```text
$ go run -tags ts_omit_webclient,ts_omit_debugeventbus ./scripts/dac-profiles/ios-export
scripts/dac-profiles/ios-export/DACCatalog.ios.json: written, sha256 3ddfee88dcbec5555b3e2a93da344bf677501edb98d52a91350082b25b4329e0
$ go run -tags ts_omit_webclient,ts_omit_debugeventbus ./scripts/dac-profiles/ios-export -check
scripts/dac-profiles/ios-export/DACCatalog.ios.json: sha256 3ddfee88dcbec5555b3e2a93da344bf677501edb98d52a91350082b25b4329e0
the same as a fresh export of the catalog
$ go test … -v ./internal/player/dacprofile/ ./scripts/dac-profiles/ios-export/
--- SKIP: TestTheKernelSeedIsThePinnedTags (0.00s)
ok  	github.com/acoseac/1-bit-bridge/internal/player/dacprofile	0.200s
ok  	github.com/acoseac/1-bit-bridge/scripts/dac-profiles/ios-export	2.784s
$ go vet -tags ts_omit_webclient,ts_omit_debugeventbus ./internal/player/dacprofile/ ./scripts/dac-profiles/ios-export/
(exit 0)
```

42 top-level tests and 10 subtests passed across the two packages (with `TestTheKernelSeedIsThePinnedTags`
skipped as at base); pinned `gofmt -l scripts/dac-profiles/ios-export/main_test.go` and `git diff --check`
returned empty; `make docs-check` and the three `cmd/bridge` guards passed. Committed as `d0f6119e` before
running either negative control.

#### Negative controls

Each control started at clean committed `d0f6119e` (`git status --porcelain` empty), mutated only line 2960 of
`internal/player/dacprofile/profiles.json` (`git diff -U0` verified `@@ -2960 +2960 @@` alone, no export
regeneration), ran the targeted export test, and immediately restored with
`git checkout HEAD -- internal/player/dacprofile/profiles.json` followed by verifying line 2960 returned to
`250` and `git status --porcelain` was empty.

- **Control A (`250` → `null`):** exit 1, exact Red 1 diagnostic, names test passed, restored clean:

  ```text
  $ go test … -v -run '^(TestTheExportMatchesTheIOSBaseline|TestAnAddedRowAndEveryOtherRowKeepTheirOwnNames)$' ./scripts/dac-profiles/ios-export/
  === RUN   TestTheExportMatchesTheIOSBaseline
      main_test.go:1085: row 29 (questyle.m12i), timing: the export's map[coldStartExtraMs:<nil> dsdResyncMs:<nil> ioBufferMs:<nil> pcmEntryResyncMs:<nil> transitionCushionMs:<nil>], the declaration's map[coldStartExtraMs:<nil> dsdResyncMs:<nil> ioBufferMs:<nil> pcmEntryResyncMs:250 transitionCushionMs:<nil>]
  --- FAIL: TestTheExportMatchesTheIOSBaseline (0.01s)
  === RUN   TestAnAddedRowAndEveryOtherRowKeepTheirOwnNames
  --- PASS: TestAnAddedRowAndEveryOtherRowKeepTheirOwnNames (0.13s)
  FAIL
  FAIL	github.com/acoseac/1-bit-bridge/scripts/dac-profiles/ios-export	0.150s
  ```

- **Control B (`250` → `150`):** exit 1, exact predicted discrepancy (`150` vs `250`), names test passed,
  restored clean:

  ```text
  $ go test … -v -run '^(TestTheExportMatchesTheIOSBaseline|TestAnAddedRowAndEveryOtherRowKeepTheirOwnNames)$' ./scripts/dac-profiles/ios-export/
  === RUN   TestTheExportMatchesTheIOSBaseline
      main_test.go:1085: row 29 (questyle.m12i), timing: the export's map[coldStartExtraMs:<nil> dsdResyncMs:<nil> ioBufferMs:<nil> pcmEntryResyncMs:150 transitionCushionMs:<nil>], the declaration's map[coldStartExtraMs:<nil> dsdResyncMs:<nil> ioBufferMs:<nil> pcmEntryResyncMs:250 transitionCushionMs:<nil>]
  --- FAIL: TestTheExportMatchesTheIOSBaseline (0.01s)
  === RUN   TestAnAddedRowAndEveryOtherRowKeepTheirOwnNames
  --- PASS: TestAnAddedRowAndEveryOtherRowKeepTheirOwnNames (0.13s)
  FAIL
  FAIL	github.com/acoseac/1-bit-bridge/scripts/dac-profiles/ios-export	0.146s
  ```

- **Post-restoration verification:**

  ```text
  $ go run -tags ts_omit_webclient,ts_omit_debugeventbus ./scripts/dac-profiles/ios-export -check
  scripts/dac-profiles/ios-export/DACCatalog.ios.json: sha256 3ddfee88dcbec5555b3e2a93da344bf677501edb98d52a91350082b25b4329e0
  the same as a fresh export of the catalog
  $ go test … -v ./internal/player/dacprofile/ ./scripts/dac-profiles/ios-export/
  --- SKIP: TestTheKernelSeedIsThePinnedTags (0.00s)
  ok  	github.com/acoseac/1-bit-bridge/internal/player/dacprofile	0.203s
  ok  	github.com/acoseac/1-bit-bridge/scripts/dac-profiles/ios-export	2.765s
  ```

  42 top-level tests and 10 subtests passed, `TestTheKernelSeedIsThePinnedTags` skipped, and
  `git status --porcelain` was empty. The final full gate (`make fmt vet test build-all`, `make docs-check`,
  `-check`) runs after committing this record, and its output is recorded in the PR body.

### Residual risk

The dated M12i sibling assessment in `internal/player/dacprofile/profiles.json:2967` stands:

| Model | What is known |
|---|---|
| M12 | Guarded `M12` reaches neither matcher. Its actual reported iOS name remains unverified. |
| M15i | Its observed name is distinct. It has its own row, volume `unknown` since #1690. |
| M15, M15C | `M15` and `Questyle M15C` are guarded. The M15C certification title contains `M15i`. Neither supplies an M12i observation. |
| M18i | No verified iOS name. |

- An unknown sibling taking the M12i row could inherit an incorrect volume class first, then DoP treatment,
  diagnostic ceiling, PCM figures and PCM-entry wait. Identical name and port type share saved permissions; a
  different name containing the token has a separate identity. Strict matching requires an exact port name or
  one surviving token claimant, while the legacy first-hit order takes the first matching pattern (`M12i M15i`
  is ambiguous to the strict matcher and reaches `questyle.m12i` in the legacy first-hit order).
- **A longer global wait yields to the row.** On iOS, the resolver takes a per-DAC override first, then the
  profile's value for the destination, then the global override, then defaults. Before the re-pin, an M12i
  listener with the global override at e.g. 700 ms gets 700 ms everywhere; after the re-pin, PCM entry gets
  the row's 250 ms while DSD still gets 700 ms. A per-DAC override is kept per direction
  (`S/DACResyncOverrides.swift:3-28`): one set for a direction wins that direction only. This is the intended
  precedence order, not a defect.

### Handoff for the iOS re-pin

No iOS changes were made in this bridge PR. iOS file references below are at iOS `797701b4` (`S/` =
`com.acoseac.dsdplayer/`, `T/` = `Tests/com_acoseac_dsdplayerTests/`).

#### 1. Ordering and completeness

Before any iOS edit, read the rules named by `python3 scripts/rules-for.py com.acoseac.dsdplayer/DACProfile.swift`
(at iOS `797701b4`: `.claude/rules/dac-catalog.md`, `dsd-dsp.md`, `playback.md`, `settings-ui.md`). At the
dispatch snapshots, the bridge export has 32 rows and iOS has 29 — they differ by three rows (`hiby.fc4`,
`fiio.q1markii` from B1340, and `questyle.m15i`). The adoption preceding this re-pin must carry all three,
M15i's corrected volume (#1690), FC4's strict-only declarations and sibling tests (#1692), and the Questyle
group assertion at `T/DACProfileTests.swift:2919` (which at `797701b4` expects the M12i alone). Wait for
B1321IOS #2653 to merge, branch from that updated iOS `main`, confirm the iOS pin is byte-identical to the
bridge export immediately before B1460, and compare all rows against the merged B1460 export before predicting
which tests go red. Do not silently introduce an unpresented row or obsolete FC4 keys.

#### 2. Red first

In `T/DACProfileTests.swift:2881-2946` (`test_questyleM12i_carriesTheCatalogValues_andSuppressesTheLowVolumeWarning`),
replace `:2925` with:

```swift
XCTAssertEqual(profile.pcmEntryResyncDelaySeconds, 0.250,
               "PCM after DoP needs 250 ms, the longer PCM-entry wait")
```

Update the obsolete "all five waits nil" comment. Before copying the export, this assertion alone should fail
on the old M12i (actual `nil` vs expected `0.25`). Preserve the other four `nil` assertions, volume, warning,
probe guard, notes and credit.

#### 3. Pin

Copy the merged bridge `DACCatalog.ios.json` byte for byte to `S/DACCatalog.ios.json`. Move
`T/DACCatalogExportPinTests.swift:18-22` together using SHA-256
`3ddfee88dcbec5555b3e2a93da344bf677501edb98d52a91350082b25b4329e0`, the full bridge merge commit SHA, and
exported row count `32` (unchanged from `9fabc5f4`). Never hand-edit a frozen golden or add a
`declaredChanges` exception for row 29.

#### 4. Playback

`S/DACCatalog.swift:337-355` converts `250` to `0.25` s. `S/DACProfile.swift:150-174`, `:387-391` selects it
for DoP → PCM and PCM rate changes (including conversion to PCM). `S/AudioPlayerEngine.swift:9006-9023`,
`:9679-9712` resolves per-DAC override before profile value, then global override and defaults. Without
overrides the M12i gets 250 ms per PCM settle and 400 ms per DSD settle; with a longer global override (e.g.
700 ms) PCM entry gets 250 ms and DSD gets 700 ms; a per-DAC override wins only the direction it is set for
(`S/DACResyncOverrides.swift:3-28` keeps one value per direction). Normal renegotiation has two
settle windows (`S/AudioPlayerEngine.swift:8678-8686`, `:8720`, `:8892`).

#### 5. Presentation

Update the historical comments at `S/DACProfile.swift:1836-1875` to distinguish the two runs. Keep these
existing notes verbatim:

- `DSD over DoP played up to DSD256 in testing on iOS.`
- `It has no volume control of its own: the iOS slider sets its level, and the DAC applies it itself — iOS does not scale the samples at any volume.`

`contributedBy`, `firstConnectEducationCopy`, `recommendedModulatorProfile` and `capabilityCaveat` stay `nil`
(`:1876-1885`). No new presentation entry; B1429's own-control work excludes this row.

#### 6. Evidence, names and admission

No M12i source changes, so `T/DoPEvidenceTests.swift:192-195` stays. No M12i edits to
`T/DACNameMatcherParityTests.swift:39`, `:100-104`, `:210-212`. `T/DoPAdmissionTests.swift:223-262` keeps the
M12i refused at DSD512 for `.failed(at: .dsd512)`. The legacy cross-check gains no exception. Preserve
existing exact-route acknowledgements, blocks, and separate token and USB identities
(`T/DACProfileTests.swift:2957-3079`).

#### 7. Documentation

Update iOS `docs/DoPRateCeiling.md:235` and §6.22 (`:1793-1918`), following the two-run form at `:1305-1318`.
Preserve the original history; add the second unit, measurements, timing decision, volume threshold,
unsuccessful transition aggregate, source convention, current sibling assessment (noting M15i's observed
distinct name and retained uncertainty about other siblings) and the global-override precedence note. No
wizard rule changes.

#### 8. Negative controls on iOS

Run from committed green trees and restore cleanly after every mutation, verifying both status and export
bytes (following iOS `dac-profile-adoption` SKILL and the B1316 re-pin precedent, iOS commit `d9b950db`):

- New export under the previous SHA-256: only `DACCatalogExportPinTests.test_sourceExport_sha256` and
  `test_bundledExport_isTheSourceFile` fail (`T/DACCatalogExportPinTests.swift:28-32`, `:43-47`).
- Restore the verified, previously committed export bytes under the new pin (once the previous export differs
  solely in this value): the same two hash checks and the changed M12i assertion fail. Never hand-edit a
  golden.
- No presentation entry is added; keep `DACCatalogRegistryParityTests.test_everyRowHasAPresentationEntry`
  green (`T/DACCatalogRegistryParityTests.swift:168-173`).

#### 9. Suites and gate on iOS

Add an M12i resolver case beside `DACResyncSplitTests`: with no override, PCM entry is 250 ms and DSD 400 ms;
with a longer global override (700 ms), PCM entry is 250 ms and DSD 700 ms; a per-DAC override set for one
direction wins that direction and leaves the other to the row or the global override. Once `questyle.m12i` has its PCM value set, it leaves
`test_everyRowWithoutAPCMEntryValue_resolvesAsBeforeTheSplit`'s set (`T/DACResyncSplitTests.swift:76-85`);
check the set stays non-empty. Run every `DACProfile*` and `DACCatalog*` suite, `DACResyncSplitTests`,
`DoPRateCeilingTests`, `DSDPlaybackPlanTests`, `DoPEvidenceTests`, matcher, admission, all registry consumers
(including the Room render fixtures), iOS doc checks, `scripts/check-xcode27.sh`, full suite and review gate.
