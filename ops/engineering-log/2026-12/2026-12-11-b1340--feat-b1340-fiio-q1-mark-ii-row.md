## 2026-12-11 — B1340: the FiiO Q1 Mark II, an iOS-only row from its wizard submission

Branch `feat/b1340-fiio-q1-mark-ii-row`, on main `7f47eb2aa598eeea0a37974e3f891d743ddbc924` (#1670's merge,
B1009). The brief cites the bridge at `b8c3b7b8` (#1673); main is one commit past it, and #1670 changed no
file of the catalog, its export or their tests, so every line the brief cites stands. At the base: 66
profiles, 30 with `ios`, the last `hiby.fc4` at order 30 (`profiles.json:2967-3028`); 81 known siblings, the
last `HiBy FC1` (`:125`); the export's SHA-256
`5e6599de95fe2c77d701a3268d69825f06f1997a4c171a422866177098393c43`, which `-check` called the same as a fresh
export. Commits: `572c7edf`, the row, the export, the three test files and
`ops/History-rules-dac-catalog.md`'s lines 7, 11 and 13; and this record's. No rules file line, matcher, lint
rule or export format changes, and no known sibling is added. Every run: Go 1.27.5, its cached toolchain first
on `PATH` with `GOTOOLCHAIN=local`, the tags `ts_omit_webclient,ts_omit_debugeventbus` and `-count=1`.

### The submission

A wizard submission of 2026-12-10, created at 21:06:18 UTC (schema 2, app 2.3 (18), an iPhone, iOS 27.2.1).
Its port: `FiiO Q1 `, 8 bytes (`46 69 69 4f 20 51 31 20`), one trailing space, classed Headphones; the UID's
manufacturer field FiiO's company, its product field `FiiO Q1`; direct USB-C, battery-powered. Its answers: a
volume control of its own, which the iOS slider does not move; spec bit depth 32.

- DoP at iOS volume 0.5, 3 attempts per rate: DSD64 (176.4 kHz) and DSD128 (352.8 kHz) each carrier exact and
  at the lock proxy on 3 of 3 attempts, no underrun, a clean tone heard; DSD256 (705.6 kHz) carrier refused on
  3 of 3, the lock proxy never reached, nothing asked; DSD512 never attempted, since the PCM sweep asked
  1411.2 kHz and got 384 kHz.
- PCM exact at every rate from 44.1 to 384 kHz; 705.6, 768 and 1411.2 kHz came back as 384 kHz.
- The IO buffer granted 40 ms at 44.1 kHz and 2.67 ms at 384 kHz. The DSD settle on DSD128 clean at 150, 250,
  400 and 700 ms. PCM after DoP and a PCM rate change (44.1 to 96 kHz) each clean at 150 ms.
- Cold start: DSD64 clean at +0 ms on one cold try, 1.04 s after a replug. The transition (PCM 44.1 kHz,
  DSD64, PCM 96 kHz, DSD64): every step negotiated, no clicks.

The submission stays outside the repository; its facts reached this branch through its brief, and nothing here
or in the row names a person. Its free text is not evidence and is left out.

### The page, read 2026-12-11

FiiO's own page for the model, `https://www.fiio.com/q1mkii`, answered 200 at 15:19:11 UTC, titled "Q1MKII".
It is the Mark II's, not the original Q1's: it heads itself "Q1 Mark II", "Native DSD DAC/Amplifier for
iPhone", and its parameters block "Q1 MK II Parameters", and its text names the Q1 Mark II throughout; the
original Q1 has a page of its own, `/q1`, titled "Q1". Its figures are HTML text, so no image was read:

- DSD: "DSD Support: DSD64/128/256", its parameters block's line (the page's run of spaces and non-breaking
  spaces between the label and the figure written as one space). The words name no transport, so the
  statement's first form, (a1): `statedWithoutDoP {kind: dsd, maxBitRate: 11289600}`, `statedMaxBitRate` 0,
  exported as `dsdWithoutDoPStatement` up to `dsd256`, dated 2026-12-11.
- USB PCM: "The Q1 Mark II can be used as a USB DAC when paired with a computer through a USB cable, decoding
  audio formats up to 384kHz/32 bit PCM." So 384 kHz, the rate the submission measured, and 32 bits, the
  submitter's figure: the `ios` line quotes "decoding audio formats up to 384kHz/32 bit PCM" as FiiO's words
  for USB, the first form of its bit-depth clause.

The quotes are ASCII and hold no `;` or `@`. The page names DoP nowhere. Its headings call the unit a native
DSD DAC ("Native DSD DAC/Amplifier for iPhone"; "Native DSD decoding chips worthy of a flagship" over "it is
capable of decoding up to 384 kHz /32 bit PCM as well as up to DSD256"), and neither heading carries a figure
of its own, while the figure's own words name no transport: so (a1), not (a2); either form exports the same
statement. FiiO's parameters page, `https://www.fiio.com/q1mkii_parameters` (200 at 15:20:37 UTC,
"Q1MKII_parameters"), gives the same figures in its table, "USB DAC | Up to 384kHz/32bit supported" and "DSD
Support | DSD64/128/256", beside "Model | Q1 Mark II/ FQ1222". FiiO's Q1 Mark II FAQ (`/q1mkiifaq`, 200 at
15:20:40 UTC) answers that some players do not play DSD via DoP (its question 7, 2018-05-24) and describes DSD
played on Windows through an ASIO output (its question 4), with no rate for either. No retailer's page was
read.

### The row

`fiio.q1markii`, named `FiiO Q1 Mark II`, maker `FiiO`, order 31, appended after the FC4
(`profiles.json:3027-3084`). iOS's alone: `match` empty, `native` and the top-level `timing` null, `caveats`
empty, `dop`'s analogue and raw-maximum lists empty. `ios.portNames` is `["FiiO Q1 "]`, the observed name with
its one trailing space; `legacyPatterns` and `nameTokens` are empty (under "The keys"); no excluded token,
scope `model`, no sibling note.

| Rate, carrier | The submission | Exported |
|---|---|---|
| DSD64, 176.4 kHz | carrier exact, the lock proxy on 3 of 3 attempts at iOS volume 0.5, a clean tone | heard, submission 2026-12-10 |
| DSD128, 352.8 kHz | the same | heard, submission 2026-12-10 |
| DSD256, 705.6 kHz | carrier refused on 3 of 3, the lock proxy never reached, nothing asked | failed `carrierRefused`, submission 2026-12-10 |
| DSD512, 1411.2 kHz | no DSD attempt; the PCM sweep asked 1,411,200 Hz and negotiated 384,000 Hz | failed `carrierRefused`, submission 2026-12-10 |

So `heardBitRates` [2822400, 5644800] and `refusedBitRates` [11289600, 22579200]; the legacy ceiling DSD128
(5,644,800, `dsd128`: heard at or below it, refused above); the DoP claim's source the listening,
`wizard submission 2026-12-10 (app 2.3 (18), iOS 27.2.1)`. The statement is FiiO's DSD256, which names no
transport: `statedMaxBitRate` 0 and `statedWithoutDoP {kind: dsd, maxBitRate: 11289600}`, credited by
`stated DSD to DSD256: maker 2026-12-11 (…)` and exported as
`{case: dsdWithoutDoPStatement, upTo: dsd256, source: {kind: maker, date: 2026-12-11}}`; DoP at DSD256 would
need a 705.6 kHz carrier, above the 384 kHz the submission measured. PCM 384,000 Hz at 32 bits, the
submitter's figure and FiiO's for USB. Volume `unknown`, the iOS procedure's split: a control of its own that
the slider does not move reads as `dacOwnsGain`, while DoP held with the tone heard at iOS volume 0.5, so iOS
did not scale the samples there. Every time null, each clean at or within its iOS default: the IO buffer on
the iOS default, the DSD settle (150 ms within the 400 ms default), the PCM entry (150 ms within its 150 ms
default), the cold start (+0 ms) and the transition cushion unset. The `dop` and `ios` lines are the brief's
words with its placeholders resolved, checked against the brief's text by a script, the `ios` line's clause on
FiiO's other Q models saying what the sibling check found (under "The keys"). The row went in through the
catalog's own types, lint and encoder, so `profiles.json` keeps its canonical form, and its diff is the FC4's
closing brace's comma and the 58 lines of the row.

### The keys

The row's one key is its port name, `FiiO Q1 ` (the strict matcher trims a name and keeps its case). A legacy
pattern or a token is taken from the name trimmed, `FiiO Q1`, which is long enough for a token, but either
would lie inside every longer name that opens with `FiiO Q1` (`FiiO Q1 Mark II`, and names of FiiO's
Q1-something models if they report in that shape), so the row has neither and is declared strict-only in the
export's test, with its reason, word for word for iOS: "a port name too short for a legacy pattern or a token
that leaves out a longer name opening with it". It is the second such row after the Kiwi Ears AD1. Its six
declared names (`main_test.go:751-753`): `FiiO Q1 ` and `FiiO Q1` the strict matcher's `fiio.q1markii` (exact)
and no row's to the live matcher, the disagreement the declaration permits, each declared an exception;
`fiio q1`, `FIIO Q1`, `Fiio Q1` and `FiiO Q1 Mark II` no row's to either matcher. No other row's legacy
pattern, token or port name lies inside its names, and it has no pattern or token to lie inside theirs.

The sibling check (section 3a of the brief), 15:22 to 15:38 UTC, within its 45 minutes. Each source with what
it showed:

- usb.ids (`http://www.linux-usb.org/usb.ids`, 200 at 15:22:35 UTC, version 2026.11.25): vendor `2972` "FiiO
  Electronics Technology" lists one product, `0007` "X3 2nd gen audio player / DAC"; no Q1 entry anywhere (its
  one `Q1` is another maker's product).
- A public Linux hardware listing, by FiiO's vendor ID `2972` (200 at 15:22:49 UTC) and by the name `FiiO Q1`
  (200 at 15:23:02 UTC): one device named `FiiO Q1`, USB `2972:0035`. Its device page (a 429 at 15:23:17, then
  200 at 15:24:09 UTC): class `01-01-20` (USB Audio Class 2), FiiO Electronics Technology, name `FiiO Q1`,
  probes from 14 computers, 2020-05-24 to 2024-12-19. It names no model.
- Two of those probes' descriptor logs (200 at 15:24:41 and 15:38:19 UTC; probes of 2024-12-19 and
  2020-05-24): `2972:0035`, bcdDevice 1.07, Audio Class 2; a 32-bit PCM altset (392-byte packets), a 16-bit
  PCM altset, a raw-data altset (`bmFormats 0x80000000`, native DSD), a Device Firmware Update interface and a
  vendor-specific interface (class FF, subclass F0). Those are FiiO's figures for the Mark II (384 kHz/32 bit
  PCM, DSD to DSD256 on an XMOS platform, as its page says), not the original Q1's (USB decoding up to 96
  kHz/24 bit on a PCM5102, its page `https://www.fiio.com/q1`, 200 at 15:19:19 UTC). A third probe's log
  answered 429 three times (15:32:18, 15:33:48 and 15:35:18 UTC) and the reading stopped there, so 12
  computers' descriptors are unread.
- The same listing's other FiiO entries (searches by the name `Q1`, the vendor name FiiO and FiiO's sound,
  human-interface and audio devices, 200 between 15:25:08 and 15:26:31 UTC; device pages at 15:26:54 and
  15:27:10 UTC): the Q11 named `Q11` (`2972:0060`, its HID interface, one computer) and the Q15 named `Q15`
  (`2972:0073`, Audio Class 2, two computers); no other `FiiO Q1`, and no Q3, Q5, Q5s or Q7.
- FiiO's USB DAC driver v4.47.0 (2018-08-03), which FiiO's Q1 Mark II FAQ offers for the Q1 Mark II
  (`http://fiio-file.fiio.net/FiiO_USB_DAC_Driver-V4.47.0.zip`, 200 at 15:27:19 UTC; its INF files read in
  memory, nothing run): it binds `USB\VID_2972&PID_0035` as "FiiO Q1", its one Q1 entry, whose settings block
  the vendor-specific class FF, subclass F0 interface, and names others `2972:0036` "FiiO Q3", `2972:0031`
  "FiiO Q5" and `2972:0047` "FiiO Q series".
- FiiO's current USB DAC driver v6.16.0 (2026-06-11,
  `https://fiio-firmware.fiio.net/DAC/FiiO%20USB%20DAC%20driver%20V6.16.0.exe`, 200 at 15:29:10 UTC): its INF
  sits in an LZX cabinet inside its MSIs, which the in-memory reader used here refused, so it is unread.
- FiiO's own pages: the original Q1's (`/q1`, `/q1_parameters` at 15:23:35, `/q1faq` at 15:23:39 UTC, and
  three of its answers): a "Portable headphone amp & DAC", USB decoding up to 96 kHz/24 bit, that works with
  an iPhone through Apple's Camera Connection Kit (its question 1), and no USB name; FiiO's support page
  (`/supports`, 15:28:22 UTC) lists its DAC and headphone amplifiers as the Q15, the Q11, the Q1MKII and the
  Q1; its download center's firmware list (five pages, 15:36:27 to 15:36:49 UTC) holds the Q5, the Q5s, the
  Q7, the Q11 and the Q15, and no Q1 or Q1 Mark II. FiiO's China site refused the connection (`fiio.com.cn`,
  15:28:33 and 15:28:42 UTC), and its driver page on `fiio.com` lists its drivers by script.

The outcome: no hold. No source shows a unit of a model other than the Mark II reporting exactly `FiiO Q1`.
The `FiiO Q1` sighting, `2972:0035` on the hardware listing, names no model, so it is unresolved by the
brief's rule, though everything read ties it to the Mark II: the two descriptors read are the Mark II's
figures, FiiO's driver for the Mark II binds that ID as "FiiO Q1", and the Mark II's own page calls it "the
FiiO Q1" in its USB paragraph ("With a Mac, the FiiO Q1 is automatically recognized"). The names found that
are not exactly `FiiO Q1` (`Q11`, `Q15`, and the driver's `FiiO Q3` and `FiiO Q5`) go in no list; the `ios`
line, the History file's line 11, the table under "Residual risk" and the open questions say what was found.

### The export

`DACCatalog.ios.json`, written by `ios-export` and never by hand: the FC4's closing brace gains its comma and
the row is appended at order 31 (`DACCatalog.ios.json:1844-1916`), nothing else changed; 31 rows,
`fiio.q1markii` last; SHA-256 `8c75296c48a5f62a37d031a5387465bb983bc580c3cd0ee2c9cb624f9cf81bec`, the same
from the write, from `-check`, which exited 0, and from `shasum -a 256`. The declaration in the export's test
(`main_test.go:659-692`, its six names at `:751-753`, its strict-only reason at `:783`) was written by hand
from the submission and the page, never from the catalog or the export.

```text
$ go run -tags ts_omit_webclient,ts_omit_debugeventbus ./scripts/dac-profiles/ios-export
scripts/dac-profiles/ios-export/DACCatalog.ios.json: written, sha256 8c75296c48a5f62a37d031a5387465bb983bc580c3cd0ee2c9cb624f9cf81bec
$ go run -tags ts_omit_webclient,ts_omit_debugeventbus ./scripts/dac-profiles/ios-export -check
scripts/dac-profiles/ios-export/DACCatalog.ios.json: sha256 8c75296c48a5f62a37d031a5387465bb983bc580c3cd0ee2c9cb624f9cf81bec
the same as a fresh export of the catalog
$ shasum -a 256 scripts/dac-profiles/ios-export/DACCatalog.ios.json
8c75296c48a5f62a37d031a5387465bb983bc580c3cd0ee2c9cb624f9cf81bec  scripts/dac-profiles/ios-export/DACCatalog.ios.json
```

### Reds, greens and controls

Each prediction was written down before its run, and every outcome came as predicted, line numbers included.
`…` is `-count=1 -tags ts_omit_webclient,ts_omit_debugeventbus`.

1. Step A: the declaration, its names and its strict-only entry, the by-ID guard and the two-row table of
   `TestARowWithNoPatternOrTokenIsMatchedByItsExactPortNameAlone` in place, no row, the export the base's:
   ```text
   $ go test … -run '^(TestAnIOSOnlyRowMatchesNoUnit|TestARowWithNoPatternOrTokenIsMatchedByItsExactPortNameAlone)$' ./internal/player/dacprofile/
   --- FAIL: TestAnIOSOnlyRowMatchesNoUnit (0.00s)
       dacprofile_test.go:410: the embedded database holds no fiio.q1markii row
   --- FAIL: TestARowWithNoPatternOrTokenIsMatchedByItsExactPortNameAlone (0.00s)
       lint_test.go:1092: the embedded database holds no fiio.q1markii row
   $ go test … ./scripts/dac-profiles/ios-export/
   --- FAIL: TestTheExportMatchesTheIOSBaseline (0.01s)
       main_test.go:1024: the export has 30 rows, the baseline 21 and the declarations 10
   --- FAIL: TestAnAdditionIsHeldToItsDeclaration (0.00s)
       main_test.go:1134: a fixture row declared past the baseline is refused: ["the export has 31 rows, the baseline 21 and the declarations 11"]
   --- FAIL: TestAnAddedRowAndEveryOtherRowKeepTheirOwnNames (0.09s)
       main_test.go:1365: fiio.q1markii is declared past the baseline and not in the export
   --- FAIL: TestALegacyPatternSharedWithAnAddedRowIsACollision (0.55s)
       --- FAIL: TestALegacyPatternSharedWithAnAddedRowIsACollision/its_pattern_a_character_off_the_ZH3's_names (0.09s)
           main_test.go:1425: namesApart says ["fiio.q1markii is declared past the baseline and not in the export"], want nothing
       --- FAIL: TestALegacyPatternSharedWithAnAddedRowIsACollision/the_ZH3's_pattern_a_character_off_its_names (0.09s)
           main_test.go:1425: namesApart says ["fiio.q1markii is declared past the baseline and not in the export"], want nothing
       --- FAIL: TestALegacyPatternSharedWithAnAddedRowIsACollision/an_earlier_row's_pattern_a_character_off_the_ZH3's_port (0.09s)
           main_test.go:1425: namesApart says ["fiio.q1markii is declared past the baseline and not in the export"], want nothing
   --- FAIL: TestEveryStrictOnlyDeclarationHoldsItsRow (0.00s)
       main_test.go:1445: fiio.q1markii is declared strict-only and not in the export
   --- FAIL: TestAStrictOnlyRowIsExemptFromTheLiveMatcherAlone (0.00s)
       main_test.go:1507: the catalog with a row of no legacy pattern and no token lints as [the iOS rows: 0 hold order 31, and the orders are 1 to 31, each once]
   ```
   The other four passed (`-v`): `TestTheExportIsItsGolden`, `TestTheExportIsDeterministic`,
   `TestAnUnrecordedRowExportsNoEvidence` and `TestTheBaselineDecidesWhichIOSLineARowNames`. The strict-only
   fixture sits at order 32 (21 + 10 + 1), so order 31 is empty.
2. Step B: the row in, the export not rewritten. `go test … ./internal/player/dacprofile/` passed, and in the
   export's package only the golden failed:
   ```text
   --- FAIL: TestTheExportIsItsGolden (0.02s)
       main_test.go:53: DACCatalog.ios.json: sha256 5e6599de95fe2c77d701a3268d69825f06f1997a4c171a422866177098393c43
       main_test.go:55: DACCatalog.ios.json is not a fresh export of the catalog: write it with ios-export
       main_test.go:126: -check on DACCatalog.ios.json: the file is not a fresh export of the catalog: run ios-export without -check to write it, "DACCatalog.ios.json: sha256 5e6599de95fe2c77d701a3268d69825f06f1997a4c171a422866177098393c43\n"
       main_test.go:144: a run without -check did not write the fresh export (<nil>)
   ```
3. Step C, the export written (above): both packages ok under `-v`, the catalog's 32 tests passing and one
   skipped, `TestTheKernelSeedIsThePinnedTags`, which needs the kernel's quirks file CI fetches; the export's
   10 tests and 10 subtests passing. `go vet` of both on Linux and for Windows clean, and `572c7edf` committed
   before the controls.

The controls, each from `572c7edf` with `git status --porcelain` printing nothing: the line or lines edited by
number, `git diff -U0` showing them alone, no export written, the named test alone, then
`git checkout HEAD -- <the file>`, its bytes equal to the commit's and the status empty after each. Each
exited 1 with one failing test.

A. `profiles.json:3075`, `pcmEntryResyncMs` null to 250, `TestTheExportMatchesTheIOSBaseline`:
   ```text
   main_test.go:1024: row 31 (fiio.q1markii), timing: the export's map[coldStartExtraMs:<nil> dsdResyncMs:<nil> ioBufferMs:<nil> pcmEntryResyncMs:250 transitionCushionMs:<nil>], the declaration's map[coldStartExtraMs:<nil> dsdResyncMs:<nil> ioBufferMs:<nil> pcmEntryResyncMs:<nil> transitionCushionMs:<nil>]
   ```
B. `main_test.go:684-686`, the declaration's `dsd128` moved from `Heard` to `Failed` (`carrierRefused`, the
   same source), the diff the heard line out and the failed line in, the same test:
   ```text
   main_test.go:1024: row 31 (fiio.q1markii), evidence: the export's map[failed:[map[failure:carrierRefused rate:dsd256 source:map[date:2026-12-10 kind:submission]] map[failure:carrierRefused rate:dsd512 source:map[date:2026-12-10 kind:submission]]] heard:[map[rate:dsd64 source:map[date:2026-12-10 kind:submission]] map[rate:dsd128 source:map[date:2026-12-10 kind:submission]]] siblingNote:<nil> statement:map[case:dsdWithoutDoPStatement source:map[date:2026-12-11 kind:maker] upTo:dsd256]], the declaration's map[failed:[map[failure:carrierRefused rate:dsd128 source:map[date:2026-12-10 kind:submission]] map[failure:carrierRefused rate:dsd256 source:map[date:2026-12-10 kind:submission]] map[failure:carrierRefused rate:dsd512 source:map[date:2026-12-10 kind:submission]]] heard:[map[rate:dsd64 source:map[date:2026-12-10 kind:submission]]] siblingNote:<nil> statement:map[case:dsdWithoutDoPStatement source:map[date:2026-12-11 kind:maker] upTo:dsd256]]
   ```
C. `profiles.json:3071`, `volumeTopology` `unknown` to `dacOwnsGain`, the same test:
   ```text
   main_test.go:1024: row 31 (fiio.q1markii), volumeTopology: the export's dacOwnsGain, the declaration's unknown
   ```
D. `profiles.json:3058`, `legacyPatterns` `[]` to `["FiiO Q1"]` (the line becomes its canonical three),
   `TestEveryStrictOnlyDeclarationHoldsItsRow`:
   ```text
   main_test.go:1445: fiio.q1markii is declared strict-only, and the export gives it the legacy patterns ["FiiO Q1"]
   ```
E. `profiles.json:3063`, `nameTokens` `[]` to `["FiiO Q1"]`, `TestTheExportMatchesTheIOSBaseline`, ten lines:
   ```text
   main_test.go:1024: row 31 (fiio.q1markii), nameKeys: the export's map[excludedTokens:[] portNames:[FiiO Q1 ] scope:model tokens:[FiiO Q1]], the declaration's map[excludedTokens:[] portNames:[FiiO Q1 ] scope:model tokens:[]]
   main_test.go:1024: "fiio q1": the strict matcher over the export's keys answers {"known":{"id":"fiio.q1markii","scope":"model","tier":"token"}}, its declared strict answer {"unknown":"noMatch"}
   main_test.go:1024: "FIIO Q1": the strict matcher over the export's keys answers {"known":{"id":"fiio.q1markii","scope":"model","tier":"token"}}, its declared strict answer {"unknown":"noMatch"}
   main_test.go:1024: "Fiio Q1": the strict matcher over the export's keys answers {"known":{"id":"fiio.q1markii","scope":"model","tier":"token"}}, its declared strict answer {"unknown":"noMatch"}
   main_test.go:1024: "FiiO Q1 Mark II": the strict matcher over the export's keys answers {"known":{"id":"fiio.q1markii","scope":"model","tier":"token"}}, its declared strict answer {"unknown":"noMatch"}
   main_test.go:1024: "fiio q1": the strict and live answers differ true, and its declaration says they differ false
   main_test.go:1024: "FIIO Q1": the strict and live answers differ true, and its declaration says they differ false
   main_test.go:1024: "Fiio Q1": the strict and live answers differ true, and its declaration says they differ false
   main_test.go:1024: "FiiO Q1 Mark II": the strict and live answers differ true, and its declaration says they differ false
   main_test.go:1024: the names the strict and live matchers answer apart are ["ad1" "ad1 " "brooklyn" "brooklyn dac" "fiio q1" "fiio q1 " "fiio q1 mark ii" "ka3" "topping e30"], the four corpus names iOS PR 1 declares and the strict-only rows' exact port names ["ad1" "ad1 " "brooklyn" "brooklyn dac" "fiio q1" "fiio q1 " "ka3" "topping e30"]
   ```

A, C, D and E show the catalog side read, B the declaration side; E shows why the row has no token.

### Runs

On `572c7edf`'s tree, on Linux amd64 as a non-root user, before this record's commit: the runs above; Go
1.27.5's own `gofmt -l` of the three changed Go files, listing nothing; cmd/bridge's citation, docblock and
blank-keeper guards (`TestEveryCitedTestNameExists`, `TestNoDocblockNamesAnotherDeclaration`,
`TestNoBlankKeepers`) passing; `make docs-check` passing; and both matchers asked through a throwaway test
laid over the export's package (`go test -overlay`, never committed), over the export's 31 rows, every answer
as predicted from the code:

```text
"FiiO Q1 ": live "", strict {"known":{"id":"fiio.q1markii","scope":"model","tier":"exact"}}
"FiiO Q1": live "", strict {"known":{"id":"fiio.q1markii","scope":"model","tier":"exact"}}
"fiio q1": live "", strict {"unknown":"noMatch"}
"FIIO Q1": live "", strict {"unknown":"noMatch"}
"Fiio Q1": live "", strict {"unknown":"noMatch"}
"FiiO Q1 Mark II": live "", strict {"unknown":"noMatch"}
"FiiO Q1 QX13": live "fiio.qx13", strict {"known":{"id":"fiio.qx13","scope":"model","tier":"token"}}
```

`FiiO Q1 QX13`, a composite no list declares, is the strict matcher's `fiio.qx13` by its token `QX13` once no
port name equals it, and the live matcher's `fiio.qx13` by its legacy pattern `QX13` (order 12,
`DACCatalog.ios.json:583-584`), the only key of any row inside it: never `fiio.q1markii`. With this entry
staged the three guards passed; a test name that does not exist, planted in it, turned the citation guard red
naming this file, and its bytes were put back and staged again. The gate on this record's commit ran after it,
so its outputs are in the report and the PR's body: a record cannot hold the runs made on its own commit.

### Residual risk

The bridge keeps this record here: it has no rate-ceiling doc, while iOS keeps its own (iOS's
docs/DoPRateCeiling.md). The app's behaviours named here are as the brief gives them at iOS `bd6422de`; the
iOS repository is not on this host.

- `unknown` keeps Signal Path's low-volume warning on the matched Headphones route. The rate probes' volume
  guard applies on USB only (iOS `PlayerService.swift:39978-39985`).
- Only a name that trims to `FiiO Q1`, its case kept, selects `fiio.q1markii`. No name longer once trimmed
  does. The spellings the corpus lists (`fiio q1`, `FIIO Q1`, `Fiio Q1`, `FiiO Q1 Mark II`) reach no row: a
  miss, never another row's values. A longer name reaches another row only as that row's keys and each matcher
  allow. To the strict matcher, a name equal to a generic name, both trimmed and case-folded, gets no row.
  Next are the rows with a port name equal to the name, both trimmed, case kept. Next are the rows holding a
  token the name holds, both case-folded, where the name holds none of that row's excluded tokens, both
  case-folded. One row found at a tier is the answer. Two or more give no row (`ambiguous`). The live matcher
  takes the first row, in the export's order, one of whose legacy patterns the name holds, both case-folded.
  It reads no generic name and no excluded token. `FiiO Q1 QX13` is `fiio.qx13` to both matchers, by its token
  to the strict matcher and by its legacy pattern to the live matcher. `FiiO Q1 JM98MAX 2` is no row to the
  strict matcher, because `JM98MAX 2` is `jcally.jm98max`'s excluded token. To the live matcher it is
  `jcally.jm98max`. `FiiO Q1 QX13 JM98MAX` is `ambiguous` to the strict matcher and `fiio.qx13` to the live
  matcher.
- A maker's name that several products report gets no model row under the iOS procedure (iOS
  `docs/DACProfilingWizard.md:678-690` at `bd6422de`). The sibling check read usb.ids, a public Linux hardware
  listing (its search pages, three device pages and two probes' descriptor logs), FiiO's pages for the Q1 Mark
  II and the original Q1, their FAQs, FiiO's support page and firmware list, and FiiO's USB DAC driver
  v4.47.0. Unread: the other 12 computers' descriptor logs for `2972:0035` (the listing answered 429), the INF
  of FiiO's driver v6.16.0 (an LZX cabinet not opened here) and FiiO's China site (connection refused). The
  unresolved sighting: the listing's `FiiO Q1` at `2972:0035`, on 14 computers, names no model; its two
  descriptors read, FiiO's driver binding that ID as "FiiO Q1" and FiiO's own words tie it to the Mark II, by
  inference and not by name.

| Model | Its name and this row | The values that would be wrong if a unit of it took this row and differed |
|---|---|---|
| Q1, the original | Unverified. No source the sibling check read shows a unit of it reporting `FiiO Q1` exactly; FiiO's pages give it USB decoding up to 96 kHz/24 bit on a PCM5102 and say it works with an iPhone, and name no USB name of it. The Mark II's own product field is `FiiO Q1`, so the original is the likeliest to report `FiiO Q1 ` exactly and take this row; exact names cannot tell the two apart. As `FIIO Q1` it takes no row. | The PCM rate, 384 kHz, and the bit depth, 32; the DoP evidence: DSD64 and DSD128 heard and DSD256 and DSD512 refused, on the Mark II alone, with DSD128 as its legacy ceiling, and the maker's statement; the volume mode, unknown. |
| Q11, Q15 | A public Linux hardware listing, read 2026-12-11, names them `Q11` (`2972:0060`) and `Q15` (`2972:0073`), names that do not hold `FiiO Q1`, so a unit reporting those takes no row by this one; their iOS names unverified. They take this row only by reporting a name that trims to `FiiO Q1`, its case kept; a name longer once trimmed does not take this row (another row's keys may take it, as the residual risk says). | The same values. |
| Q3, Q5s, Q7 and others | FiiO's USB DAC driver v4.47.0 (2018-08-03), read 2026-12-11, names `2972:0036` `FiiO Q3` and `2972:0031` `FiiO Q5`, names it gives those IDs and no unit was seen reporting; no name of the Q5s or the Q7 seen. They take this row only by reporting a name that trims to `FiiO Q1`, its case kept. | The same values. |

### The handoff for the iOS re-pin

This row rides in B1321IOS: one export carrying both the FC4's and this row. It lands after B1301IOS (#2632)
and the BTR17's re-pin (#2636), under their hold. B1321's items 2 to 7 stand as B1321's record gives them;
nothing of them is restated here. The iOS names below are at iOS `bd6422de`, as the brief gives them.

The facts, so the iOS worker needs nothing outside the repository:

- The draft's two notes, in order, verbatim, each `\u{2019}` kept as written, which is how a Swift string
  literal takes it:
  ```text
  DSD over DoP played up to DSD128 in testing on iOS.
  ```
  ```text
  It has a volume control of its own that the iOS slider doesn\u{2019}t move. DoP held lock below iOS maximum, which suggests iOS leaves its stream alone, but that isn\u{2019}t settled: keep iOS at maximum and use the DAC\u{2019}s own volume when you want iOS not scaling the samples.
  ```
- The statement: branch (a1), a DSD figure that names no transport; the case `dsdWithoutDoPStatement`; the
  rate DSD256 (`upTo: .dsd256`); the quote "DSD Support: DSD64/128/256".
- The maker page's date: 2026-12-11.
- The export's SHA-256: `8c75296c48a5f62a37d031a5387465bb983bc580c3cd0ee2c9cb624f9cf81bec`.

1. **Export** (B1321's item 1 becomes): copy it byte for byte. `DACCatalogExportPinTests`: `sha256` =
   `8c75296c48a5f62a37d031a5387465bb983bc580c3cd0ee2c9cb624f9cf81bec`, `bridgeCommit` = this PR's merge,
   `rows` 31.
2. **`DACProfilePresentation.byID`**: `fiio.q1markii` after the FC4's entry, an anonymous entry in the BTR15's
   form (iOS `DACProfile.swift:1627-1680`), with a MARK comment as the MD3's (`:1682-1689`). Notes: the two
   notes above, in order and verbatim. `firstConnectEducationCopy` nil (`.unknown` shows no card).
   `recommendedModulatorProfile` nil. `contributedBy` nil, no credit. `capabilityCaveat` nil.
3. **`DoPEvidenceTests.expected`**:
   `"fiio.q1markii": DoPEvidence(heard: [.dsd64: sub("2026-12-10"), .dsd128: sub("2026-12-10")], failed: [.dsd256: .carrierRefused(sub("2026-12-10")), .dsd512: .carrierRefused(sub("2026-12-10"))], statement: .dsdWithoutDoPStatement(upTo: .dsd256, S(.maker, "2026-12-11")))`.
4. **`DACNameMatcherParityTests`**: observed `FiiO Q1 ` -> `fiio.q1markii`; `strictOnlyRows["fiio.q1markii"]`
   = the reason word for word, "a port name too short for a legacy pattern or a token that leaves out a longer
   name opening with it", and its doc comment (`:124-132`), which describes only names under four characters,
   rewritten; the exception `"fiio q1": (nil, .known(id: "fiio.q1markii", tier: .exact, scope: .model))`, as
   the AD1's; the six declared names in the corpus, as the AD1's cases (`:70-75`): `FiiO Q1 ` and `FiiO Q1`
   the exact match, `fiio q1`, `FIIO Q1`, `Fiio Q1` and `FiiO Q1 Mark II` no row; no `knownSiblings` entry for
   this row.
5. **`DoPAdmissionTests.test_theExportAtDSD512`**: `fiio.q1markii` refused with `.failed(at: .dsd512)`. The
   legacy cross-check is unchanged, since the row has no legacy pattern.
6. **`DACProfileTests`**: its values (every time nil, `.unknown`, no card, no credit, grouped with FiiO);
   `.headphones` `FiiO Q1 ` the exact match, Headphone Safety's id equal to the row's; `FIIO Q1` and
   `FiiO Q1 Mark II` matching no row; DSD64 and DSD128
   `.dopNotYetAllowed(dacName: "FiiO Q1 Mark II", .heard)`; DSD256 and DSD512 refused; the low-volume warning
   shown at iOS volume 0.5.
7. **iOS's docs/DoPRateCeiling.md**: §6.24 after the FC4's §6.23, carrying the residual risk
   above.

### Open questions

1. The original Q1's iOS port name: no unit of it was seen, and a submission from one settles whether it
   reports `FiiO Q1 ` and takes this row.
2. FiiO's other Q models' names on iOS: the Q11 and the Q15 report `Q11` and `Q15` on a public Linux hardware
   listing, and FiiO's driver names `FiiO Q3` and `FiiO Q5`, but no iOS port name of any of them is known, and
   none of the Q5s or the Q7.
3. Whether other Mark II firmware reports `FIIO Q1 ` or `FiiO Q1 Mark II`: the two descriptors read carry
   bcdDevice 1.07 alone.
4. The `FiiO Q1` sighting the check could not tie to a model by name, `2972:0035` on 14 computers, and the
   sources it left unread: 12 of those computers' descriptor logs, the INF of FiiO's driver v6.16.0 and FiiO's
   China site.
