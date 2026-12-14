## 2026-12-09 — B1272: Chord's and Mytek's earlier models are known siblings of the DAC catalog

Branch `feat/b1272-dac-name-guard`, from main `bc7d4d391555d83a90ed05c8fbe392ddfa300d1c` (#1653's
merge). Commits: `40175898`, the tests, red first; `83e1e664`, the ten names in
`profiles.json`; and this record's. Test and data only: no row, key, evidence or schema field
changes, nor the matchers, the lint's rules, the export or its golden, the baseline and its
SHA-256, or `PROTOCOL.md`. Every run: Go 1.27.3.

### Why

The catalog's known siblings (`iosKnownSiblings`) are the models beside a row's that have no row of
their own, and the lint refuses a catalog whose strict keys hand one of them a model row. The list
held no Chord name and four Mytek names (the Brooklyn Bridge II, Brooklyn Bridge, Brooklyn DAC and
Manhattan II), beside four Chord rows (Hugo 2, Mojo 2, Hugo TT 2, Qutest) and the Brooklyn DAC+. No
name of these makers' earlier models reached a row, but the lint did not hold that: the Mojo 2's
token widened to `Mojo`, the Qutest's to `Qute`, or a Chord model's name given a row as a port name
passed it. The export's golden and baseline tests do see such an edit to one of these five rows
(the table below). This adds the lint's own refusal, at load, naming the earlier model the edit
reaches.

### The ten names

Appended after `Macchiato`, in this order, to `iosKnownSiblings` and to the export test's
declarations (`chordEarlierSiblings`, `mytekEarlierSiblings`, after `noMatch("Macchiato")`):
`Chord Hugo`, `Chord Hugo TT`, `Chord Mojo`, `Chord 2Qute`, `Chord QuteEX`, `Chord QuteHD`,
`Chord DAVE`, `Mytek Liberty DAC`, `Mytek Manhattan DAC`, `Mytek Stereo192-DSD DAC`. Each is the
maker's name and the model's, the shape the four Mytek names have, and each model was confirmed on
its maker's own site, read on 2026-12-09:

- Chord, live pages of chordelectronics.co.uk: `/product/hugo` ("Hugo"), `/product/hugo-tt` ("Hugo
  TT"), `/product/mojo` ("Mojo"), `/product/2qute` ("2Qute"), `/product/qute-ex` and
  `/product/qute-hd`, these six in the site's Legacy range (`/product-range/legacy`), and
  `/product/dave` ("DAVE"), which the site still lists, in its Choral range. The QuteEX's and the
  QuteHD's pages are titled "Qute EX" and "Qute HD", and their text writes "QuteEX" and "QuteHD"
  too; the names keep the unspaced form. Each page names a USB input.
- Mytek: mytekdigital.com now redirects to the maker's newer domain, mytek.audio, and none of the
  three is sold, so each was confirmed on an archived snapshot of a mytekdigital.com product page:
  - the Liberty DAC,
    `https://web.archive.org/web/20190823175612/https://mytekdigital.com/hifi/products/liberty-dac/`,
    captured 2019-08-23: titled "Liberty DAC", "Mytek Liberty DAC" in its text, a USB DAC;
  - the Manhattan DAC,
    `https://web.archive.org/web/20150224113659/https://mytekdigital.com/hifi/products/manhattan-dac/`,
    captured 2015-02-24: titled "Manhattan DAC", a USB 2.0 input;
  - the Stereo192-DSD DAC,
    `https://web.archive.org/web/20150224141948/https://mytekdigital.com/hifi/products/stereo-192dsd-dac/`,
    captured 2015-02-24: "Mytek Stereo192-DSD DAC" four times verbatim, the site's menu naming it
    "Stereo 192 DSD DAC FW/USB".

  The maker's live legacy page lists the Liberty DAC and the Stereo192-DSD DAC (there "STEREO192
  DSD DAC"), and not the first Manhattan DAC, which only the archived pages name.

### What it does not assert

What a unit of any of the ten reports to a USB host. None has been seen reported, and a maker's page
shows the product's name, nothing about the product string its unit sends: each name is inferred
from the maker's naming, as the FiiO BTR siblings' were, and the test comments say so. A unit that
reports another string is not covered by its name here.

### What each name now catches

`TestNoKnownSiblingReachesAModelRow` gains six cases: (1) the Mojo 2's token widened to `Mojo`,
reaching `Chord Mojo`; (2) the Hugo TT 2's to `Hugo TT`, reaching `Chord Hugo TT`; (3) the Qutest's
to `Qute`, reaching `Chord 2Qute`; (4) `Chord DAVE` as the Hugo 2's port name; (5) the Brooklyn
DAC+'s token widened to `Mytek`, reaching `Mytek Liberty DAC`; (6) `Mytek Stereo192-DSD DAC` as the
Brooklyn DAC+'s port name. Each edit below was run on a copy of the tree at bc7d4d39 (both
packages) and through the lint on this branch's catalog. "The export tests" are
`TestTheExportIsItsGolden`, `TestTheExportMatchesTheIOSBaseline` (its parity compares a baseline
row's name keys whole, so an added port name fails it as a token edit does) and the two fixture
tests that replay that parity at their first check, `TestAnAdditionIsHeldToItsDeclaration` and
`TestAStrictOnlyRowIsExemptFromTheLiveMatcherAlone`.

| Name | An edit the lint now refuses, naming it | That edit at bc7d4d39 |
|---|---|---|
| `Chord Mojo` | case 1 | the lint silent; the export tests failed |
| `Chord Hugo TT` | case 2 | the lint silent; the export tests failed |
| `Chord 2Qute`, `Chord QuteEX`, `Chord QuteHD` | case 3, a problem for each (the case asserts 2Qute's) | the lint silent; the export tests failed |
| `Chord DAVE` | case 4 | the lint silent; the export tests failed |
| `Chord Hugo` | the name as the Hugo 2's port name (no case) | the lint silent; the export tests failed |
| `Mytek Liberty DAC`, `Mytek Manhattan DAC`, `Mytek Stereo192-DSD DAC` | case 5, a problem for each (the case asserts the Liberty DAC's) | the lint already refused it at load, through the four Mytek names listed then |
| `Mytek Stereo192-DSD DAC` | case 6 | the lint silent; the export tests failed |

The Hugo 2's token widened to `Hugo` now also names `Chord Hugo` and `Chord Hugo TT`, but the lint
refused that edit at bc7d4d39 already, the token lying inside the Hugo TT 2's tokens. On this
branch's catalog each case's edit gives the lint no problem but its sibling ones (1, 1, 3, 1, 7
and 1).

### Red first

Each prediction was written before its run. At `40175898` (the tests, the catalog unchanged):

- `TestNoKnownSiblingReachesAModelRow` failed at its fatal check on the first new case, "the
  embedded database holds no chord.mojo2 row, or not "Chord Mojo" among the known siblings", and
  nothing else;
- `TestTheExportMatchesTheIOSBaseline`: one problem, "the catalog's known siblings are […], the
  baseline's and then the declared ones […]", the second list ending with the ten names;
- `TestAnAddedRowAndEveryOtherRowKeepTheirOwnNames`: ten errors, one per name, "the sibling "…" is
  declared and not among the catalog's known siblings, which its lint keeps off every model row";
- `TestAnAdditionIsHeldToItsDeclaration` and `TestAStrictOnlyRowIsExemptFromTheLiveMatcherAlone`,
  each at its first fatal check ("a fixture row declared past the baseline is refused:", "a
  strict-only fixture row declared past the baseline is refused:"), quoting "the catalog's known
  siblings are".

Every other test passed: 31 in the catalog's package, `TestTheKernelSeedIsThePinnedTags` skipping
without its file, and 6 in the export's, `TestTheExportIsItsGolden` among them. At `83e1e664` both
packages pass: 32 tests in the catalog's, the kernel seed skipping, and 10 in the export's.

### Controls

Each on a branch of its own from `83e1e664`, one commit, predicted in writing before it ran, never
merged:

1. The Mojo 2's tokens made `Mojo`. `TestEveryClaimNamesItsProvenance` alone failed at its load,
   "the embedded database does not parse: dacprofile: profile chord.mojo2: the known sibling "Chord
   Mojo" reaches this model row through the strict matcher, by its token". In both packages every
   test that loads the embedded catalog failed on that error alone: in the catalog's package
   `TestAProfileMatchesByUSBIdentityNeverByName`, `TestASharedReferenceIDNeedsItsProductString`,
   `TestNoTwoProfilesMatchOneIdentity`, `TestAnIOSOnlyRowMatchesNoUnit`,
   `TestTheJrMacaronsRefusalsAreClausesOfTheirOwn`, `TestTheQX13CarriesItsHiddenModeCaveat`,
   `TestTheCapturedModelsAreSeededAsTheirEvidenceSays`, `TestTheKernelSeedNamesTheTagAlsaABIPins`,
   `TestEveryClaimNamesItsProvenance`, `TestNoEmbeddedDoPLineReadsAsAHearing`,
   `TestAnAnalogueControlNeedsItsProvenance`, `TestNoKnownSiblingReachesAModelRow` and
   `TestARowWithNoPatternOrTokenIsMatchedByItsExactPortNameAlone`; in the export's
   `TestTheExportIsItsGolden`, `TestTheExportIsDeterministic`, `TestTheExportMatchesTheIOSBaseline`,
   `TestTheBaselineDecidesWhichIOSLineARowNames` (in its four subtests),
   `TestAnAdditionIsHeldToItsDeclaration`, `TestAnAddedRowAndEveryOtherRowKeepTheirOwnNames`,
   `TestALegacyPatternSharedWithAnAddedRowIsACollision`, `TestEveryStrictOnlyDeclarationHoldsItsRow`
   and `TestAStrictOnlyRowIsExemptFromTheLiveMatcherAlone`. `TestTheKernelSeedIsThePinnedTags`
   skipped before its load, and the tests that never load the catalog passed: 19 in the catalog's
   package and `TestAnUnrecordedRowExportsNoEvidence`.
2. `Chord QuteHD` removed from the catalog's list. The catalog's package passed,
   `TestNoKnownSiblingReachesAModelRow` among it. In the export's,
   `TestTheExportMatchesTheIOSBaseline` (one problem, the catalog's 75 names against the 76
   declared), `TestAnAddedRowAndEveryOtherRowKeepTheirOwnNames` (one error, `Chord QuteHD`) and
   the two fixture tests at their first check failed; the other 6 passed, the golden among them.
3. `Chord Mojo` and `Chord Hugo TT` swapped in the list. The catalog's package passed.
   `TestTheExportMatchesTheIOSBaseline` (the order) and the two fixture tests failed; the other 7
   passed, `TestAnAddedRowAndEveryOtherRowKeepTheirOwnNames` among them, which asks that each name
   is listed, not where.

### The export

`DACCatalog.ios.json` is unchanged, the export holding no sibling: its SHA-256 at bc7d4d39 and at
`83e1e664` is `b982fd8e07492ee4d8b338f63a76900e8fb3984bdbee1873d35e9d1761215958`, and `git diff
--stat` from bc7d4d39 over it and its `testdata` prints nothing. The baseline and its SHA-256
(`a91415f9…`) are unchanged. The catalog lists 76 known siblings: the baseline's 26 and 50 declared
past it.

### Left as it is

The long form of `.claude/rules/dac-catalog.md`'s name-keys entry, in
`ops/History-rules-dac-catalog.md`, counts the catalog's known siblings as 66, describes those past
the baseline as the ones an added row brings, and lists `TestNoKnownSiblingReachesAModelRow`'s cases
up to the Jr. Macaron's. This PR leaves that file alone, its scope being `profiles.json`, the two
test files and this record, so its count and its list now lack the ten names and the six cases. The
entry's line holds as it stands: no known sibling reaches a model row.

### Runs

The gate's runs on the branch's head are in the PR body.
