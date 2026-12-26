## 2026-12-26 — B1786: the Snowsky Melody joins the DAC catalog

Branch `feat/b1786-snowsky-melody-row`, from main `3242efe2a21eae646ea4e241e51f8de692bfdc7f` (#1725's merge, where
`origin/main` stood), clean at the start; `go.mod`'s module path named the repository. There: 68 profiles, 32 with
`ios`, ending with `ibasso.dc07ultra` at order 32; 87 known siblings, the last `iBasso DC07 Pro`; and the export's
SHA-256 `f12b6413f5a307ba13807a9fe205d1169b6706ff49a808d6f6551d8050b6f53b`, over which neither matcher claimed any of
the row's four spellings or `SNOWSKY TINY B`. Commits: `bee044ea`, the row, its cases and the export; and this record's,
with lines 7 (the row held by its ID) and 13 (the sibling, the count 88, the two lint cases) of
`ops/History-rules-dac-catalog.md`. No line of `.claude/rules/dac-catalog.md` changes, nor the matchers, the lint's
rules, the schema or the export's format. Every Go run: go.mod's 1.27.5 (`GOTOOLCHAIN=go1.27.5`), `GOMAXPROCS=4` and
`GOFLAGS='-p=4 -tags=ts_omit_webclient,ts_omit_debugeventbus'`.

### The submission

One unit in one wizard run of 2026-12-26 (app 2.3 (18), iOS 26.6.2), each of its dates that day's. It stays outside the
repository; nothing here or in the row names a person or a unit. Its port is `SNOWSKY Melody`, 14 ASCII bytes with no
surrounding space: `53 4e 4f 57 53 4b 59 20 4d 65 6c 6f 64 79`. Direct USB-C, bus-powered; iOS reported `Headphones`,
`reportedAsHeadphones` true, the UID's manufacturer field `FIIO`; the port's name with "Treat USB devices as headphones"
off was never seen. Its answers: maker `Fiio`, model `Snowsky Melody`, a volume control of its own, the iOS slider
changing the level, no bit depth. Every DSD attempt ran at iOS volume 0.5, one listening answer a rate: DSD64, at 176.4
kHz, 3/3 at the lock proxy, `cleanTone`; DSD128, at 352.8 kHz, 3/3 at the lock proxy, no underrun, silence; DSD256, its
705.6 kHz carrier refused 3/3; DSD512, no attempt, the PCM sweep requesting 1,411,200 Hz and negotiating 384,000 Hz.

The silence rule, iOS `docs/DACProfilingWizard.md:296-314`, as the brief quotes it (the first sentence's last "is"
stands for "is inconclusive below maximum"):

> The ceiling is inconclusive when `maxDSD` would be `.none` and every silent or noisy row where an attempt played is (a row where none did is no silent row in either direction).

> A route reported as headphones, with the lock proxy passing, keeps the existing warning: the DoP stream reached the HAL and the DAC did not decode it.

> A rate the listener heard is a real ceiling; the run is not labelled inconclusive.

DSD128's volume, below iOS maximum, would alone leave its silence inconclusive. The headphones route with the proxy
passing takes precedence for that row, and DSD64, heard clean at the same volume, sets the ceiling. The slider changes
the level, and all three DSD64 attempts held the proxy below 0.9. So the volume is `hostSyncedDACGain`, measured (the
reasoning of `profiles.json:2971`, with a control of its own), and DSD128 is `failed`, `heardSilence` (the marker of
`:2140`). That the DAC did not decode it is the procedure's classification, not this run's finding.

The skipped-carrier rule, that document's §6 step 7, as the brief quotes it:

> A DSD512 the wizard skipped (§2 step C), with no DSD512 attempt, is `failed` as `carrierRefused` only when that submission's PCM results show 1411.2 kHz requested and a different rate negotiated (768 kHz on the FiiO KA17, 2026-11-02, and on the Onix Beta XI2, 2026-11-17); every other unattempted rate stays unrecorded, a missing 1411.2 kHz result or one that failed with no negotiated rate included, because the skip alone proves no refusal.

So DSD512 is `failed`, `carrierRefused`. PCM passed from 44.1 to 384 kHz; 705.6, 768 and 1411.2 kHz each negotiated 384
kHz. After DSD128 everything was silent at matched rates until a replug, the volume later ranging from 0.45 to 0.55:
DSD64 at five settles from 150 to 1000 ms, each at the lock proxy; PCM 44.1 kHz after DoP at six waits; PCM 44.1 to 96
kHz at six waits. DSD64 was audible before DSD128 and again after the replug, so the run cannot tell a mute in the
device from silence elsewhere in playback, and the cause stays open. Neither silent ladder establishes a wait: the DSD
settle and PCM entry stay null, the reason in the row's provenance. The replug separates the cold start from that
silence: DSD64 gave a click then the tone at +0 ms and a clean tone at +300 ms, one try a value by design (§6 step 5;
iOS `docs/DoPRateCeiling.md:704`), so 300 ms. The IO buffer, granted 40.6 ms at 44.1 kHz and 2.7 ms at 384 kHz, stays on
its default. Clicks were answered "not sure"; the cushion, reserved for Chord, is null; no hidden mode was reported.

### The pages and the siblings

FiiO's two pages were read on 2026-12-26 for the brief, whose quotations these are.
`https://fiio.com/melody_parameters`: "Max supported sampling rate 384K/32bit" and "DSD64/128/256".
`https://fiio.com/newsinfo/1072183.html`: "Dual 43131 DACs support up to PCM 384kHz/32bit DSD256 audio decoding", beside
UAC 1.0 and 2.0 and two volume modes. A third page, `https://www.fiio.com/melody`, read the same day, names the modes
as step sizes ("Mode A", 60 steps, and "Mode B", 120 steps) and lists a 10-band PEQ on the DAC itself. A check apart from that reading, one request for each page on 2026-12-26: HTTP
200, no redirect, the quoted words in both. The DSD figure names no transport, so it takes the BTR15's form
(`profiles.json:2736-2740`, `:2784`); the 32 bits supply the depth the run did not give.

A public USB product table, `usbDeviceConfig.js`, read 2026-12-26, lists `SNOWSKY Melody`, `SNOWSKY TINY A` (its own
row) and `SNOWSKY TINY B`, its iOS name unseen. Walnut and maple are colours of one Melody. No name was invented.

### The row and its export

Profile 69, `snowsky.melody` (`profiles.json:3156-3217`), named `Snowsky Melody`, maker `Snowsky`, order 33. iOS's
alone: `match` empty, `native` and `timing` null, `caveats` empty, so `hiddenMode` exports false. `heardBitRates`
[2822400], `refusedBitRates` [5644800, 11289600, 22579200], the legacy ceiling DSD64; FiiO's DSD256 as
`statedMaxBitRate` 0 and `statedWithoutDoP {kind: dsd, maxBitRate: 11289600}`, no native claim for the bridge; every
date 2026-12-26. PCM 384,000 Hz, measured, at FiiO's 32 bits. The observed name carries the brand and model: an ordinary
model row in the form of the Tiny A, the MD3 and the DC07 Ultra, the name whole as port name, legacy pattern and token,
with no excluded token and not strict-only. `Headphones` is the route's class here, not the generic port name (`:32`).

The known siblings gain `SNOWSKY TINY B` (`:132`), 88 in all. The export test's twelfth declaration
(`main_test.go:732-761`), its four names (`:832-835`, the first alone observed) and its sibling (`:879`) were written by
hand from the facts above before the row existed. The by-ID guard holds a ninth row (`dacprofile_test.go:410`), and the
sibling lint's table goes from 35 cases to 37 (`lint_test.go:1086-1091`): the Tiny B's name as the row's port name, and
the row's token cut to `SNOWSKY`, which that name holds.

`go run ./scripts/dac-profiles/ios-export` wrote the export, and nothing in it or the baseline was edited by hand: 33
rows, the first 32's bytes and the top-level keys unchanged, 78 lines added; SHA-256
`839f89985c47892240880880fff07ac12ff29a5cd74f3cced8dd44c16237f7a6`, the same from `-check`, both exit 0. `od -c` shows
the port name's 14 characters inside their quotes in `profiles.json` (`:3192`) and in the export (`:2030`).

### The keys

`parity` (`main_test.go:942-1047` at the base, `:979-1084` now) and `namesApart` (`:1256-1350`, `:1293-1387`) pass both
ways: no other row's pattern or token and no generic name lies inside the row's name, it lies inside none of theirs or
of the corpus, and no row reaches the Tiny B. The Tiny A shares `SNOWSKY` alone, no key of either. Neither frozen list
of the baseline holds a Melody or Tiny B name. Asked of the fresh export through `strictMatch` and `firstHit`
(`:245-286`), by a test in a scratch overlay, the status empty after, no synthetic name declared:

| Name | Strict | Live first hit |
|---|---|---|
| `SNOWSKY Melody` (observed), and with one trailing space | exact | `snowsky.melody` |
| `snowsky melody`, `SNOWSKY MELODY`, `SNOWSKY Melody (longer)` (the last synthetic) | token | `snowsky.melody` |
| `SNOWSKY TINY B` | `noMatch` | none |
| `SNOWSKY TINY A`; `snowsky tiny a` | exact; token, both `snowsky.tinya` | `snowsky.tinya` |
| `SNOWSKY Melody SNOWSKY TINY A` (synthetic) | `ambiguous` | `snowsky.tinya` (order 13) |
| `M12i M15i` (synthetic) | `ambiguous` | `questyle.m12i` (order 29) |
| `M12i JM98MAX 2` (synthetic) | token, `questyle.m12i` | `jcally.jm98max` (order 15) |

### Reds and controls

Each prediction was written before its run, and each run matched it and the brief's count. `…` is `-count=1`.

```text
1. the ID in the by-ID guard, no row, 1: go test … -run '^TestAnIOSOnlyRowMatchesNoUnit$' ./internal/player/dacprofile/
dacprofile_test.go:412: the embedded database holds no snowsky.melody row
2. the declaration, its names and its sibling, 4 (the sibling lists cut to their ends): go test … -run '^(TestTheExportMatchesTheIOSBaseline|TestAnAddedRowAndEveryOtherRowKeepTheirOwnNames)$' ./scripts/dac-profiles/ios-export/
main_test.go:1124: the catalog's known siblings are [… "iBasso DC07 Pro"], the baseline's and then the declared ones [… "iBasso DC07 Pro" "SNOWSKY TINY B"]
main_test.go:1124: the export has 32 rows, the baseline 21 and the declarations 12
main_test.go:1465: snowsky.melody is declared past the baseline and not in the export
main_test.go:1469: the sibling "SNOWSKY TINY B" is declared and not among the catalog's known siblings, which its lint keeps off every model row
3. the two lint cases, 1, fatal at the first: go test … -run '^TestNoKnownSiblingReachesAModelRow$' ./internal/player/dacprofile/
lint_test.go:1096: the embedded database holds no snowsky.melody row, or not "SNOWSKY TINY B" among the known siblings
4. the row without its export, go test … ./internal/player/dacprofile/ ok, and the golden alone, 3: go test … -run '^(TestTheExportIsItsGolden|TestTheExportMatchesTheIOSBaseline|TestAnAddedRowAndEveryOtherRowKeepTheirOwnNames)$' ./scripts/dac-profiles/ios-export/
main_test.go:55: DACCatalog.ios.json is not a fresh export of the catalog: write it with ios-export
main_test.go:126: -check on DACCatalog.ios.json: the file is not a fresh export of the catalog: run ios-export without -check to write it, …
main_test.go:144: a run without -check did not write the fresh export (<nil>)
```

Each control began at `bee044ea`, clean, and wrote no export. A to C changed one committed file once, ran the second
red's command and ended with `git checkout HEAD -- <file>`; on scratch overlays, D and E ran the third red's, F the
first's and G the second's. After each, `git status --porcelain` was empty and `HEAD` unchanged.

- **A**, the row's legacy pattern cut to `SNOWSKY` in `profiles.json`: 11, the whole dacprofile package passing beside
  it (the lint compares no legacy pattern across rows). The parity's 2: `row 33 (snowsky.melody), legacyPatterns: the
  export's [SNOWSKY], the declaration's [SNOWSKY Melody]`, and the Tiny B's first hit now the row. `namesApart`'s 9: the
  pattern `lies inside snowsky.tinya's name` 6 times, for its port name, pattern, token and three names in the
  baseline's corpus (its lines 381, 581 and 829), the Tiny A, a baseline row, having no pass of its own; `its name
  "SNOWSKY" is the strict matcher's ""`; and 2 for the Tiny B, which holds the pattern and is the live matcher's
  `snowsky.melody`. The Tiny A still wins its own names.
- **B** and **C**, the declared DSD128 failure to `carrierRefused`, and the declared `VolumeTopology` to `unknown`: 1
  each, the parity's, `row 33 (snowsky.melody), evidence: the export's map[failed:[map[failure:heardSilence rate:dsd128
  …] …] …], the declaration's map[failed:[map[failure:carrierRefused rate:dsd128 …] …] …]` and `row 33 (snowsky.melody),
  volumeTopology: the export's hostSyncedDACGain, the declaration's unknown`; the names test passed in both.
- **D**, `lint.go:857`'s tiers cut to `[]string{"token"}`: 19, the table's 18 port-name cases, the last wanting the Tiny
  B to reach the row `by its port name`, and the fixture's exact port.
- **E**, the tiers cut to `[]string{"port name"}`: 20, the table's 19 token cases, the last wanting `by its token`
  beside the token's two collisions with the Tiny A, which the lint still said, and the fixture's token refusal.
- **F**, one placeholder match on the loaded row, before the iOS-only ones are chosen: 1, the other branch
  (`dacprofile_test.go:414`), `snowsky.melody holds 1 match alternatives (null: false), a native claim false and a
  timing false`.
- **G**, the declared 300 ms under `DSDResyncMs`: 1, the parity's, `row 33 (snowsky.melody), timing: the export's
  map[coldStartExtraMs:300 dsdResyncMs:<nil> …], the declaration's map[coldStartExtraMs:<nil> dsdResyncMs:300 …]`; the
  names test passed. The lint bounds all times alike (`lint.go:709-713`), so the declaration alone tells them apart.

### Runs

On Linux amd64 as a non-root user. Both packages with `-v`, before the first commit and again after the last restore:
ok, the catalog's 32 tests passing and one skipped (`TestTheKernelSeedIsThePinnedTags`, which wants a `-kernel-quirks`
file), the export's 10 and their 10 subtests. Both with `-race -timeout 45m`: ok, 3.9 s and 49.5 s. `go vet` of both,
and for Windows: clean. Without `-race`: the policy, dsdstate, playback and alsapcm packages, and cmd/bridge's DSD, DAC
and policy tests: ok. With this record and the History lines staged: the pinned `gofmt -l` of the three test files
listed nothing, `make docs-check` was ok, cmd/bridge's citation, docblock and blank-keeper guards passed, and `-check`
gave the hash above; `make docs-check` and the citation guard then ran again on the entry as it stands. The full gate,
`make fmt vet test build-all`, has not run on this branch: it is owed before the merge.

### Residual risk, as found 2026-12-26

| Product or mode | Evidence and remaining risk |
|---|---|
| Tiny A | `SNOWSKY TINY A`, its own row at order 13: DSD64 and DSD128 heard, PCM 384 kHz at 32 bits, PCM entry 800 ms. Its values stay its own. |
| Tiny B | `SNOWSKY TINY B`, from the public USB product table; no observed iOS name. Neither matcher may give it either Snowsky row. |
| Melody in UAC 1.0 | Nothing measured, port name unknown. Reusing the name may overstate its PCM or DoP; its volume behaviour is unverified. |
| Melody with the headphones classification off | Port name unknown. The reported answers belong to this run. |
| Melody in its other volume mode | The run used one of the two, unknown which. The maker describes them as step sizes, 60 and 120, not as another place where the level is set, so the row keeps `hostSyncedDACGain`; the other mode's gain is unmeasured. A report that contradicts it moves the row to `unknown`, as the M15i's did (B1420V). |
| Melody with its PEQ on | Unmeasured. A DSP that changes the samples turns DoP into noise; the submission reported no such mode, and the row records none. |

The measured rates fit UAC 2.0; no selector position was established. A shared exact name inherits the row. A longer
name holding the whole token, folded, takes it only as the sole eligible token match after exclusions, with no exact
winner; the live matcher takes the first pattern in order. If the gain of an output that took this row differed, the
first risk is the low-volume warning the row suppresses; then possible noise at DSD64, incorrect refusals above it,
overstated PCM figures and an inappropriate cold wait. The USB probe guard remains. A saved DoP grant is shared only
under the same stored name and type and an applicable scope, whatever the UID.

### The handoff for the iOS re-pin

1. After this PR merges, copy the export byte for byte and move `DACCatalogExportPinTests`' `sha256` (the full hash
   above), full merged `bridgeCommit` and `rows` (33) together, the preceding 32 rows preserved. If the app's pin still
   stands at 31 rows, #1725's handoff (order 32) is taken first or in the same re-pin.
2. `DACProfilePresentation.byID` takes these notes verbatim, in order; the bridge exports none. Set
   `firstConnectEducationCopy`, `recommendedModulatorProfile`, `contributedBy` and `capabilityCaveat` explicitly nil.
   ```text
   DSD over DoP played up to DSD64 in testing on iOS.
   Its volume control and the iOS slider are one control, and the DAC applies the level itself — iOS does not scale the samples at any volume.
   ```
   The second is the registry's sentence for this volume class, measured here in one of the DAC's two volume modes (the
   table above).
3. Hand-transcribe `DoPEvidenceTests.expected`: DSD64 heard, DSD128 `heardSilence`, DSD256 and DSD512 `carrierRefused`,
   all submission 2026-12-26; `dsdWithoutDoPStatement` through DSD256, maker 2026-12-26.
4. `DACNameMatcherParityTests` gains the observed pair, the four positive spellings and the Tiny B in the corpus and
   `knownSiblings`; no new exception, `strictOnlyRows` or `declaredReplays` entry. Check both-way collisions, the Tiny
   A's separation, the sorted Snowsky group, values, notes and the 300 ms cold start. Test the absent first-connect card
   and the suppressed low-volume warning separately. On USB, Diagnostics and wizard probes refuse 1.0 and allow 0.5 and
   0.9; include unmatched and `unknown` counterparts and a `dacOwnsGain` exemption control. This topology gives the same
   guard result as no match, so these cases cannot show that the wizard's fallback read this row: the DC07 Ultra's case
   at 1.0 shows the fallback. On wired Headphones the USB-only guard is nil. Check the undismissed Headphone Safety
   advisory on the active matched route, and "Routed as headphones" where available.
5. `DoPAdmissionTests.test_theExportAtDSD512` puts this row in refused, pinned apart as `.failed(at: .dsd512)`: 24
   refused, 5 blocked, 4 ask first after both additions. The maker's figure alone refuses DSD512, so pin the failure's
   precedence; it refuses nothing at equality. Six legacy exceptions remain.
6. Test saved permissions on the observed `.headphones` route, exact model scope. Unknown grants lapse; DSD64 asks
   again, When needed converting until acknowledgement; the same name and type with another UID shares the grant. Stop
   blocks until go-ahead, as does a first-use question open since an earlier launch; one awaiting or open in this launch
   blocks nothing. DSD128, DSD256 and DSD512 refuse by their own failures before either; When needed converts, Never
   refuses. The lowercase token route, the trailing-space name and `.usbAudio`'s are separate identities.
7. `docs/DoPRateCeiling.md` gets the next free section after the DC07 Ultra's, expected §6.26, dated 2026-12-26, its
   audit row, risks and Headphones permissions, the silent sequence with its cause open, the replug, the unknown
   classification-off name and the UAC 1.0 risk included. Read the current adoption procedure before the re-pin and run
   its red-first cases and both negative controls.
