## 2026-12-10 — LOWS30: the session's pause timer checked in the inert-sink row (B1262), three known-sibling spellings and a Chord Hugo case (B1293)

Branch `fix/lows30-pause-timer-siblings`, from main `f40df94938c51bf129c3fd7b982c12f8954da33c` (#1665).
Commits: `8850b520`, B1262 (2) and `qualificationVersion` 69; `764ec6c3`, B1293; this record's, which
also corrects one sentence of B1316's record. Runs: Linux x86_64 (Ubuntu 26.04), Go 1.27.5 by its
toolchain's own `bin` on the path (`GOTOOLCHAIN=go1.27.5` cannot verify it offline here), tags
`ts_omit_webclient,ts_omit_debugeventbus`, TMPDIR the checkout's `.tmp`, on disk.

### Premises

- B1262 (1), (4) and (5) landed with B1255
  (`ops/engineering-log/2026-12/2026-12-08-b1255--fix-b1255-release-during-resume.md`):
  `internal/alsapcm/sink_dsd_hold_test.go:102`, `:108-113`, `:131-137`; `playback_dsd_pause_test.go:41`,
  `:147-189`, `:244-251` at f40df949; `ops/b470-native-qualification.md:1219-1220`. `a03c6a40` is an
  ancestor of the base, subject "B1255: a no-sink release after a Resume keeps its fence (#1655)".
  B1262's backlog entry, not in the repository, lists (1), (2), (4) and (5), no (3); only (2) was open.
- B1262 (2) held: the test's `tm` (`:43`), its `Config.AfterFunc` (`:57`), was read nowhere else, and
  the shared fake (`playback_pause_test.go:212-217`) keeps no duration or stop.
- B1293 (1) was half done by B1301 (77 counted in `ops/History-rules-dac-catalog.md:13`), whose clause
  filed B1272's ten names as siblings an added row brings: they are siblings of five baseline rows
  (`chord.hugo2`, `chord.mojo2`, `chord.hugott2`, `chord.qutest`, `mytek.brooklyn.dac.plus`). (2) and
  (3) held: none of the three spellings was listed, and no case gave a row `Chord Hugo`.
- B1316's sentence (from its round 1) is corrected, both names read against the 3 generic names and the
  29 iOS rows' port names, tokens and excluded tokens. The strict matcher takes a generic name as no row
  (`internal/player/dacprofile/lint.go:851`), then rows whose port name is the name, trimmed, case kept
  (`:860`), then rows holding a token the name holds and none of their excluded tokens, folded (`:861`).
  At f40df949 `profiles.json` gives `fiio.btr17` `nameTokens` `["FIIO BTR17"]`, `excludedTokens` `[]`
  (`:2691-2694`); `jcally.jm98max` `["JM98MAX"]`, `["JM98MAX 2", "JM98MAX2"]` (`:2106-2112`);
  `fiio.qx13` `["QX13"]`, `[]` (`:1926-1929`). Neither is a generic or port name. `FIIO BTR17 QX13`
  holds two rows' tokens, neither excluded: ambiguous. `FIIO BTR17 JM98MAX 2` holds `JM98MAX` too, but
  `jcally.jm98max` excludes `JM98MAX 2`: one hit, `fiio.btr17` (live: `jcally.jm98max`).

### B1262 (2)

`TestPlaybackHoldsAnAligningNativeSinkForALaterPause` gives the session a recorder of its own
(`releaseArms`): each arm's duration and its stop's calls, under a lock, never fired. In the row "before
A's stamp" alone, five checks read one snapshot each, right after the event that orders it, with no
wait, and require the 30 s arms exactly, by their stops, each made under `s.mu` first:

- (i) `pause("A")` shows paused: one, live (`pausedLocked`, `session.go:1464`, `:1487`);
- (ii) the Play shows playing, before B: that one stopped, no other (`unpausedLocked`, `:1524`);
- (iii) `pause("B")` shows paused: two, the first stopped, the second live (`:1464`, b aligning);
- (iv) `installed` received, before any grant: both stopped (`currentLocked`, `producer.go:811`);
- (v) b's release reported: still two, both stopped (that report, `reporter.go:238`, arms nothing).

A failure names its check and lists every arm and its stops. Each check held unmutated, and an overlay
that logged every call site in every row saw only the 30 s arms the Facts predict. `internal/alsapcm` is
guarded, so `qualificationVersion` is 69 (the runbook's five pins and a paragraph).

### B1293

`iosKnownSiblings` gains `Chord Qute EX` and `Chord Qute HD` after `Chord DAVE`, as the QuteEX's and
QuteHD's pages are titled, and `Mytek STEREO192 DSD DAC` after `Mytek Stereo192-DSD DAC`, as the maker's
live legacy page writes it: B1272's reading of 2026-12-09, in its record
(`ops/engineering-log/2026-12/2026-12-09-b1272--feat-b1272-dac-name-guard.md:31-35`, `:49-50`). 80
names, `M12` last, declared after `chordEarlierSiblings`' and `mytekEarlierSiblings`' names: the lint
keeps a declared name off every model row at load, future rows included, and the parity replays it
through both matchers. The clause in `dacprofile.go`, the README, the export test's `declared` doc, the
lint test's doc and the name-keys long form sets B1272's ten and these three apart as siblings of the
baseline's own rows; the long form's test list gains B1272's six cases and the new one, the Hugo's name
as the Hugo 2's port name. The export is unchanged (`6fa60c6a...`); both packages pass.

### Red first

- Commit 1 changes no playback code (its one production line is the qualification version,
  `internal/player/qualification/version.go:4`): its red is its controls. Predicted "every row passes in
  both subtests" (`-race -count=3`): 45 PASS lines. Met; the runbook's pins pass at 69.
- Commit 2, tests first. Predicted: the catalog passes; `TestTheExportMatchesTheIOSBaseline` fails with
  one problem, 77 names against 80; `TestAnAddedRowAndEveryOtherRowKeepTheirOwnNames` with three errors,
  one per name; `TestAnAdditionIsHeldToItsDeclaration` and
  `TestAStrictOnlyRowIsExemptFromTheLiveMatcherAlone` at the first check; six others pass. Met.

### Controls

Each on the commit it follows, predicted in writing first, restored by `git checkout`:

- K1, `producer.go:811` deleted: "fails at (iv), arm 2 live". Met: `[1 0]`, want `[1 1]`.
- K2, `session.go:1524` deleted: "fails at (ii), arm 1 live". Met: `[0]`, want `[1]`.
- K3, `:1487` arming `left+time.Second`: "fails at (i), no 30 s arm". Met: one 31 s arm.
- K4, `:1464` arming only while `s.aligning == nil`: "fails at (iii), one arm, stopped". Met: `[1]`.
- K7, `s.armReleaseLocked(s.b.dsdNow())` after `reporter.go:239` (`reportStep` holds `s.mu` from `:62`
  to `:263`): "fails at (v), three arms, the third live". Met: `[1 1 0]`.
- For each of those, "the other rows pass": met, 10 PASS lines, that row failing in native and dop.
- K5, the three names given as port names to `chord.qutest` (two) and `mytek.brooklyn.dac.plus`: "Every
  test that loads the catalog through `Default` fails, in both packages, on one error. That error names
  the three names, each "by its port name", and no other problem. Tests that never load the catalog
  pass." Met, with one exception: `TestTheKernelSeedIsThePinnedTags` skips before its load (no
  `-kernel-quirks` file, `internal/player/dacprofile/kernel_test.go:489`). dacprofile 13 failures, 19
  passes and 1 skip; ios-export 9 failures and 1 pass; each failure on those three problems alone.
- K6, `lint.go:857`'s key list `[]string{"token"}`: "`TestNoKnownSiblingReachesAModelRow` 12 errors, one
  per port-name case; `TestARowWithNoPatternOrTokenIsMatchedByItsExactPortNameAlone` fails;
  `TestTheIOSNameKeysLint` passes, no fixture sibling being a port name; the export passes". Met: 12
  errors, each "the lint says []"; `AD1` and `AD1 ` found no row; 10 PASS.

### Round 2

- The finding: `arms` kept the arms of exactly 30 s alone and compared their stops, so a release arm
  of another length, or an arm of another length from any site, went unseen. The filter stood because
  the recorder hears every `Config.AfterFunc` arm, not the release alone; but the overlay above, which
  logged every call site in every row, saw no arm in this row but the 30 s release arms, so the check
  now compares every arm the session made with them (`slices.Equal(rel.snapshot(), want)`), and the
  two doc comments say so. Test only: no production line changes.
- K8, after `reporter.go:239`, `s.relDue = s.relDue.Add(-time.Second)` and
  `s.armReleaseLocked(s.b.dsdNow())` (with the `time` import it needs): a live 29 s arm. At
  `91727945`, predicted "both leaves pass" (the hole): met, 15 PASS. On the fix, predicted "fails at
  (v), the 29 s arm listed": met, `[{Duration:30s Stops:1} {Duration:30s Stops:1} {Duration:29s
  Stops:0}]`.
- On the fix, each predicted and met: K1 at (iv), K2 at (ii), K4 at (iii), K7 at (v), and K3 at (i) as
  one 31 s arm where a 30 s arm is expected; that row failing in native and dop alone, 10 PASS each,
  restored by `git checkout -- internal/player/playback/`. K5 and K6 were not run again.
- Repeats on the fix: `-count=50`, 750 PASS lines, each "before A's stamp" leaf 50 of 50; and
  `-race -count=50`, 750. The fix stayed staged, uncommitted, through the controls.

### Still open

The iOS repository's own known-sibling list is that repository's to change: this PR changes neither it
nor the export. B1262's entry has no part (3).

### Runs

The red runs and the controls under Controls ran on `8850b520` and `764ec6c3`, with cmd/bridge's four
source guards and docs-check before each commit. K8 first ran on `91727945`; the controls and repeats
after it ran with the fix staged and uncommitted, and the clean gate on `d14c363b`. The gates are in the
PR's body: no record holds its own commit's runs.
