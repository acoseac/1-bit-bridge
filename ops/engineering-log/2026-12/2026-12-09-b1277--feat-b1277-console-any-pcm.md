## 2026-12-09 — B1277: an Any PCM choice in the console's Albums quality filter

### What was asked

A user's report (2026-12-08): the console's quality select offered All Qualities, Any DSD, DSD64, DSD128, DSD256+,
Hi-Res PCM, CD Quality and Lossy, and no choice showed every album that is not DSD. Lossless 48/16, a codec name on
neither of `quality.go`'s lists and an empty codec all classify as `unknown`, which no option selected.

### The rule

`anyPCM`, the option `Any PCM`, lists an album that holds a track of known PCM: a track that names a codec and is not
DSD, by its flag or by its name (`librarycat.IsKnownPCM`, folded per track into `Album.AnyPCM`). It is the app's rule,
and the token is the app's raw value.

- Lossy counts, and so does content no tier places (lossless 48/16, `AIFC`, a name on neither list): each names its
  codec and none is DSD. The label is `Any PCM`, beside `Any DSD`, and its Any is what says Lossy is in. Narrowed to
  the lossless tiers, the filter would leave out lossy albums and the untiered ones the report was about.
- A track that names no codec does not count. The catalog reads the codec as
  `COALESCE(json_extract(t.tags_json, '$.codec'), '')` and an absent `isDSD` as 0, and the UPnP ingest stores a routed
  row with an empty codec whenever its extension is `m4a`, `mp4` or one its table does not hold. Nothing in such a row
  says PCM, and its DSD flag is only unset: not classified as DSD is not known to be PCM. Such an album stays under All
  Qualities alone, as an empty codec always has. (The walk takes a routed path's extension from the item's URL first,
  and the ingest reads the flag from its protocolInfo too, so a URL ending otherwise under a DSD protocolInfo gives an
  empty codec with the flag set: a DSD row, under Any DSD.)
- So the mask could not carry the rule: `QualityUnknown` holds the codec-less row beside lossless 48/16 and an
  unrecognised name, which are in. The test is per track, on the codec and the flag, where the catalog folds the row,
  and the album keeps one in-memory verdict. `albumDTO`, the album's `quality` and its JSON are unchanged.
- A DSD codec name with the flag unset (`DSF`, `DFF`, `DST`, `SACDISO`, `WAVPACK-DSD`, a name beginning `DSD`) is not
  PCM either: the app's rule reads the name, so this one does too. The UPnP ingest sets the flag for `dsf` and `dff`,
  but the DSF and DFF extractors stamp the name before they read the file, so a row whose read failed may carry the
  name alone (not traced).
- A mixed album is under Any PCM and under Any DSD, as it is under each tier its tracks reach: the two overlap, and
  an album whose tracks name no codec and carry no DSD flag is under neither, so they are not complements.
- The app's third form, the label `ISO`, reaches no console row, since no producer stamps that codec: a scanned `.iso`
  becomes virtual `DFF` rows with the flag set or no row, and a routed `.iso` has the empty codec above. Nothing is
  written for it.

### The app's twin

The app's PR ships the same rule, its raw value `anyPCM`. There the rule reads the album's label; here it reads each
track's codec and flag. The app reads a routed row's extension where the catalog has no codec, so an album of routed
`m4a` tracks is known PCM there and under neither filter here. Reading the extension in the catalog's fold (a routed
`m4a` or `mp4` row as PCM, a routed `.iso` as unknown) would close that; it is left open.

### Red first, controls and the gate

At `f63698b3`, the tests alone, the targeted race run failed as predicted, by name and line:
`TestPlayerAlbumsAnyPCMIsEveryAlbumWithATrackOfKnownPCM` at its `anyPCM` request (400, `unknown quality filter`), its
premises passing, and `TestTheQualitySelectOffersAnyPCM` at its order check (eight values, no `anyPCM`), nothing after
it run; `TestAnUnknownQualityIsStillRefused` and `TestPlayerAlbumsSortsAndFilters` passed. At `89e3b0a8` those four,
`TestIsKnownPCM`, `TestQualityMask` and `TestClassify` passed, no skip.

Seven controls on `89e3b0a8`, predicted in writing first, all as predicted, line for line: C1 (lossy names refused),
the Any PCM case (Epsilon missing) and `TestIsKnownPCM` (`MP3`, `WAVPACK-LOSSY`); C2 (the flag only outside
`QualityUnknown`), the Any PCM case (Delta missing); C3 (the dominant bucket), the Any PCM case (Eta missing, Zeta
listed, nothing shared with Any DSD); C4 (no option), the harness case at its order check; C5 (`anypcm`), the Any PCM
case (400) and `TestAnUnknownQualityIsStillRefused` (`anypcm` answered 200); C6 (no empty-name test), the Any PCM case
(Zeta listed) and `TestIsKnownPCM` (`""`, `"  "`); C7 (no DSD-name test), `TestIsKnownPCM` (the six names with the
flag unset). Every other case stayed green under each.

At `89e3b0a8` `make fmt vet test build-all` passed (96 packages, none cached), and the list harness's 50 tests and
their 16 subtests passed under node, none skipped.
