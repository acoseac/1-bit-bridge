## 2026-12-15 — B1420V: Questyle M15i volume class unknown

Branch `fix/b1420v-m15i-volume-unknown`, from main `80be01660b3ff6dc33322679f24a24ce95165a63` (#1688's merge, B1420's
row), clean at the start. The catalog row `questyle.m15i` (profile 68, `ios.order` 32) gives its volume class as
`unknown` where B1420 gave `hostSyncedDACGain`. Nothing else about the row changes: its name keys, its evidence, its
PCM and DSD figures and its legacy ceiling are as B1420 left them, and so are the matchers, the lint's rules, the
baseline, the schema and the export's format. Commits: `fab647a8`, the export test's declaration alone, red; and this
record's, with the row and the export. Every run: Go 1.27.5, go.mod's, its cached toolchain first on `PATH` with
`GOTOOLCHAIN=local`, the tags `ts_omit_webclient,ts_omit_debugeventbus` and `-count=1`.

### Why `unknown`

B1420 classed the M15i's volume `hostSyncedDACGain` from one wizard submission, of 2026-12-13: the unit had no volume
control of its own, its iOS slider changed its level, and DoP was heard clean at iOS volume 0.55 at each heard rate.
That class hides the app's low-volume warning, and two things make it unsafe to keep:

- One unit's run cannot settle that iOS gain behaves the same on every unit and route.
- The row's token `M15i` also reaches a name a sibling model may report: the M15C's certification title, `M15i Mobile
  Headphone Amplifier with DAC`, holds it, and B1420's table gives that name to this row, by the token to the strict
  matcher and as the live matcher's first hit. That sibling's volume behaviour is unknown, and the fresh DoP question
  such a name is asked (B1420's handoff, item 6) cannot settle it: a first-use DoP confirmation gives permission to play
  DoP; it says nothing about gain.

`unknown` keeps the warning on, for the M15i and for any other name this row takes.

### The change

| File | Change |
|---|---|
| `internal/player/dacprofile/profiles.json` | the row's `ios.volumeTopology` (`:3135`) from `hostSyncedDACGain` to `unknown`; in its `ios` provenance line (`:3146`), the one clause that derived host-synced gain, rewritten as below; every other clause of both provenance lines as it was |
| `scripts/dac-profiles/ios-export/main_test.go` | the M15i's hand-written declaration: `VolumeTopology` `unknown` (`:707`); its comment (`:693-705`, nine lines become thirteen) loses ", so host-synced", keeps the rest of its list, and gains one sentence after "names no transport." saying why the volume is unknown |
| `scripts/dac-profiles/ios-export/DACCatalog.ios.json` | written by `ios-export`, never by hand: line 1929 alone |

The clause, before and after:

```text
Volume hostSyncedDACGain, measured, no volume control of its own, the slider changing its level and DoP heard clean at iOS volume 0.55.
Volume unknown: the submitted unit had no volume control of its own, its iOS slider changed its level and DoP was heard clean at iOS volume 0.55, but one unit cannot settle the gain behaviour and a sibling's certification title can match this row.
```

### The export

Written after the row changed, from the repository's root, by
`go run -tags ts_omit_webclient,ts_omit_debugeventbus ./scripts/dac-profiles/ios-export`, which reported SHA-256
`a41c7effdb067cb5bf58179bdcaa118a2c81149102e6f4b78f0f3db98f973717`; `-check` then exited 0 with the same digest, "the
same as a fresh export of the catalog". The export at the base
(SHA-256 `073878aa3697e8405e2d5b231c536f956cf235ab2a0fedbb84c1b0d35f105d2f`), with `hostSyncedDACGain` replaced by
`unknown` on its line 1929 alone, in memory, equals it byte for byte: 45,378 bytes, 1,994 lines, 32 rows, the M15i the
32nd; no other row and no top-level key differs, and in the M15i's row `volumeTopology` alone. The baseline
(`testdata/ios-registry-3145606a.json`) was not touched.

### Red first

`…` is `-count=1 -tags ts_omit_webclient,ts_omit_debugeventbus`.

1. At the base, the status clean: `-check` exited 0 (SHA-256 `073878aa…`, the same as a fresh export), and `go test`
   and `go vet` of `./internal/player/dacprofile` and `./scripts/dac-profiles/ios-export` passed.
2. At `fab647a8`, the declaration and its comment alone:
   ```text
   $ go test … ./scripts/dac-profiles/ios-export -run '^TestTheExportMatchesTheIOSBaseline$'
   --- FAIL: TestTheExportMatchesTheIOSBaseline (0.01s)
       main_test.go:1063: row 32 (questyle.m15i), volumeTopology: the export's hostSyncedDACGain, the declaration's unknown
   ```
   The package unfiltered with `-v`: three failures, each on that mismatch alone, and the other seven tests and their
   ten subtests passing:
   ```text
   --- FAIL: TestTheExportMatchesTheIOSBaseline (0.01s)
       main_test.go:1063: row 32 (questyle.m15i), volumeTopology: the export's hostSyncedDACGain, the declaration's unknown
   --- FAIL: TestAnAdditionIsHeldToItsDeclaration (0.01s)
       main_test.go:1173: a fixture row declared past the baseline is refused: ["row 32 (questyle.m15i), volumeTopology: the export's hostSyncedDACGain, the declaration's unknown"]
   --- FAIL: TestAStrictOnlyRowIsExemptFromTheLiveMatcherAlone (0.15s)
       main_test.go:1549: a strict-only fixture row declared past the baseline is refused: ["row 32 (questyle.m15i), volumeTopology: the export's hostSyncedDACGain, the declaration's unknown"], [], []
   ```
3. The row changed and the export written: the filtered test passed; `-check` exited 0; `go test` of the two packages
   was ok and `go vet` of them clean. With `-v`, the catalog's package passed 32 tests, the lint, the canonical form,
   the provenance and the name and sibling checks among them, and skipped one, `TestTheKernelSeedIsThePinnedTags`,
   which wants a `-kernel-quirks` file, as at the base; the export's passed its ten, the golden
   (`TestTheExportIsItsGolden`), the parity and the names and strict-only checks among them.

### The iOS re-pin

This supersedes the volume and hash guidance of B1420's handoff (`2026-12-14-b1420--feat-b1420-questyle-m15i-row.md`,
"The handoff for the iOS re-pin", lines 297 to 331), and nothing else in it; that record stays as it was written.

- Item 1, the hash: the M15i re-pin copies the export as this branch merges it, byte for byte, and moves `sha256` to
  `a41c7effdb067cb5bf58179bdcaa118a2c81149102e6f4b78f0f3db98f973717` in place of `073878aa…`, `bridgeCommit` to this
  branch's full merge commit on main in place of B1420's, and `rows` (32) together. The rest of item 1 stands.
- Item 2, the second note, is withdrawn:
  ```text
  It has no volume control of its own: the iOS slider sets its level, and the DAC applies it itself — iOS does not scale the samples at any volume.
  ```
  It claims where the gain is applied and that iOS does not scale the samples, which one unit cannot settle. This
  record makes no claim about either. The first note stands.
- Item 4: the row now requires the low-volume warning, where `hostSyncedDACGain` suppressed it. Test it required for
  the M15i's observed name, `M15i Mobile Headphone Amplifier`, on USB. The probe-guard tests stand, `unknown` being no
  `.dacOwnsGain` either.
- Item 6: the hypothetical M15C name, `M15i Mobile Headphone Amplifier with DAC`, tested apart on USB, requires the
  low-volume warning too, in place of "the warning suppressed". Its token match, its fresh question for the heard rates
  and its place outside the observed names stand.

### Runs

On Linux amd64 as a non-root user, Go 1.27.5 as above, every multi-package run through the shared build slot. Beside the
runs above: the pinned `gofmt -l` of `main_test.go` listed nothing; and with this record staged, before its commit, the
packages that import the catalog (`internal/player/policy`, `internal/player/dsdstate`, `internal/player/playback` and
`internal/alsapcm`) passed without `-race`, `go vet` of the two packages for Windows was clean, `make docs-check`
passed, and cmd/bridge's citation, docblock and blank-keeper guards passed. The gate on the commit that carries this
record, `make fmt vet test build-all`, runs after it, so its output is in the PR's description, not here.
