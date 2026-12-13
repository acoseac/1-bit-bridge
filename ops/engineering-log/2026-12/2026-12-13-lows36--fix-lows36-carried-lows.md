## 2026-12-13 — LOWS36, B1342 and B1360 for 0.2.5

Branch `fix/lows36-carried-lows`, from main `1ddbf1f0d89ecc07ab76372b6e2afe6dc121ef6f` (#1644), where every cite of the
round was first read. Commits: `d0ba016d`, B1342: a play at a position refused for its cancellation closes its decoder,
with the seek word test's handler wait, a negative-seconds row, the rules line and two record sentences; `95065106`,
B1360: `fiio.q1markii`'s `ios:` line; `bf4377a9`, this record; and a last commit, which brings B1342's tests within the
round's cap and this record up to date (its own heading under **Changes**). One production function changes
(`internal/player/playback/open.go`), three test files, one rules line and its long form, two record sentences, and one
catalog line the binary embeds, whose export is byte for byte as it was. Runs: Linux x86_64 (Ubuntu 26.04), Go 1.27.5 by
its toolchain's own `bin` first on the path with `GOTOOLCHAIN=local`, tags `ts_omit_webclient,ts_omit_debugeventbus`,
TMPDIR under the scratch folder, outside the checkout, `GOTMPDIR` unset.

### Premises

Each read at `1ddbf1f0`, and every outcome below predicted in writing before the first edit. All six hold.

**B1342.**

1. The seek word test's first replace waited on a real timer. `cmd/bridge/serve_player_publisher_test.go:485` gave it
   `handlerWait: 20 * time.Second`; the control's handler takes that as `time.NewTimer(c.handlerWait())`
   (`cmd/bridge/serve_player_control.go:983`) and answers once it fires (`:989-991`), so a run slow enough could let it
   fire inside a case, and a late final evaluation could leave `running` for the final drain. The receives of that
   answer (`:494-495`, `:511`) had no bound. The test's comment already promised "its handler's wait past the test's"
   (`:466`).
2. B1009 round 3's record
   (`ops/engineering-log/2026-12/2026-12-11-b1009-round-3--fix-b1009-switch-at-position-opens-once.md`) holds
   `14dd7bac`'s gate results at `:63-72`, which the amendment at `932deb96` added: at `14dd7bac`, `:63` ended "the PR
   body has their results", and round 4's record says "so that record now holds those results itself"
   (`ops/engineering-log/2026-12/2026-12-11-b1009-round-4--fix-b1009-switch-at-position-opens-once.md:32`). Round 3's
   `:74` read "The PR body carried these results until round 4 rewrote it for its own head.", a claim about what an old
   body held, which nothing here shows. Round 4's `:10` said that its 20 s handler wait meant "the handler's timer never
   fires inside the case", which premise 1 leaves unsupported.
3. `TestStartFrameIsTheSeeksArithmetic` (`internal/player/engine/start_at_test.go:41-64`) had no negative seconds.
   `StartFrame(-1, pcmMinute)` already answers 0 and `seek_out_of_range`: `seekFrame` answers `seconds >= 0` for an
   absolute target (`internal/player/engine/seek.go:184`), false here, and `StartFrame` refuses where it is false
   (`:214-216`). The `seconds -1` row of `TestARefusedPlayAtAPositionChangesNothing` never reaches that arithmetic:
   `PlayIDAt` refuses it first (`internal/player/engine/transport.go:294-297`).
4. A play at a position refused for its cancellation kept its decoder until the session's teardown. Base's `open`
   cleared the failed position (`internal/player/playback/open.go:263`), put the context's error in place of a nil or
   EOF error under an ended context (`:266-268`) and refused through its main switch, the cancellation at `:280-281`;
   neither arm cleared `o.dec`. The refused first occurrence stays in the chain, `dropped`
   (`internal/player/playback/session.go:651-663`), closed only by the teardown's `closeOcc` once Start and the
   session's goroutines have returned (`:2084-2090`). Nothing after the refusal reads its decoder:
   `refuseRevokedLocked`, `readmitDSDLocked` and `makeConverterLocked` skip a refused occurrence, and `opened` reads
   `o.done`. So the opener owns the decoder until it returns, and may close it there. A real WAV open cancelled at its
   target reaches the cancellation arm with a distinct error, never nil or EOF: WAV's `Seek` reads nothing, and the
   region reader answers the context's error after its read (`internal/player/decode/pcm_region.go:105-115`).

**B1360.**

5. `fiio.q1markii`'s `ios:` line (`internal/player/dacprofile/profiles.json:3082`) said "a longer name that holds
   another row's token to that row (the live matcher likewise by that row's legacy pattern)", which neither matcher
   does as a rule. The strict matcher (`strictMatch`, `scripts/dac-profiles/ios-export/main_test.go:254-286`, and the
   lint's twin `strictHits`, `internal/player/dacprofile/lint.go:844-870`) answers no row for a generic name, then the
   rows with a port name equal to the name, both trimmed and the case kept, then the rows holding a token the name
   holds, both folded, less those one of whose excluded tokens it holds; two hits at the first tier with any are
   `ambiguous`. The live matcher (`firstHit`, `main_test.go:243-252`) takes the first row in export order one of whose
   legacy patterns the name holds. LOWS35's record left the line open
   (`ops/engineering-log/2026-12/2026-12-12-lows35--fix-lows35-carried-lows.md:246-249`).
6. The golden, `scripts/dac-profiles/ios-export/DACCatalog.ios.json`, is 43,646 bytes, SHA-256
   `8c75296c48a5f62a37d031a5387465bb983bc580c3cd0ee2c9cb624f9cf81bec`, and `-check` exits 0. The export projects a row's
   fields and its DoP credits (`scripts/dac-profiles/ios-export/main.go:182-220`), and the credits read only the lines
   that begin `dop: ` (`internal/player/dacprofile/lint.go:433-439`), so no `ios:` line reaches it.

### Changes

**`d0ba016d`, B1342.**

- `internal/player/playback/open.go`. The positioned open's failure handling past the rewind moves into an unexported
  helper, `refusePositioned` (`:289-313`), which the call site (`:256-268`) calls once the position is cleared and
  nothing refused the open before it (`:265-266`): base's substitution (`:296-298`) and its main switch's four refusals
  (`:299-312`), in their order, the context asked at the substitution and again at the cancellation arm, as base asked
  it at `:266` and `:280`. The cancellation arm alone also takes the decoder off `o` and closes it, once (`:304-307`);
  the content stays on `o` for the teardown. `readAtZero` is as it was: a decoder it opened and read nothing from is
  `o.dec` when the helper runs, and is the one closed. An ordinary start, and a positioned one that reads at its frame
  or at frame 0, never reach the helper, and the main switch (`:270-286`) is base's. `open`'s doc (`:170-173`) names the
  one exception to what it leaves on `o`. No injection point, package variable or new cleanup path: the teardown's
  `closeOcc` already skips a nil decoder.
- `internal/player/playback/open_internal_test.go`. `TestACancelledPositionKeepsNoDecoder` (`:83-124`) runs the real
  open on a WAV of 4 s of stereo 16-bit frames at 44.1 kHz, at 2 s, through content (`cancelledAtTarget`, `:53-81`) that
  ends the open's context in the read holding its target's first byte, still returning that read's bytes, and counts
  the reads of byte 0 after it and its own closes. It wants the refusal `missing_file` "the open was cancelled: context
  canceled", the target's read made, no read of byte 0 after it, `from` 0 and `fromErr` nil, no first chunk, no decoder
  left on `o`, the content held and unclosed, and then one close of the content by the teardown.
  `TestEachCancelledPositionsRefusalClosesItsDecoderOnce` (`:147-199`) calls the helper with a decoder and a content
  that count their closes (`closeCount`), in six cases: nil, EOF and a wrapped EOF under a cancelled context, each
  refused "context canceled"; a distinct error under it, refused in its own words; nil past a deadline, "context
  deadline exceeded"; and a distinct error whose `Is` ends the context between the helper's two looks
  (`endsAtItsLook`), refused for the cancellation in its own words. Each wants its reason and exact detail, the decoder
  closed once and let go, the content unclosed and held, and after the teardown the content closed once and the decoder
  no second time.
- `cmd/bridge/serve_player_publisher_test.go`. The first replace's `handlerWait` is `time.Duration(1<<63 - 1)`
  (`:486`): `time.NewTimer` takes it, and Go 1.27.5's `when` (`src/time/sleep.go:24-32`) saturates a deadline that
  overflows at `math.MaxInt64`, so the timer never fires within a run. The receive of the answer in the case whose
  publisher ends (`:496-500`) and in the final drain (`:516-521`) each wait in a select beside `serveGiveUp(t)`, failing
  with a diagnostic of its own. The cleanup's reserve, both publication waits (300 ms, and 20 s for the case published
  while the retry waits), the hold, the retry and the final drain are as they were; the comment (`:466`) says the
  handler's wait is past the test's deadline.
- `internal/player/engine/start_at_test.go:51`, the row `{"negative seconds", -1, pcmMinute, 0, ReasonSeekOutOfRange}`,
  and the table's comment (`:38-39`). No arithmetic changes.
- `.claude/rules/player.md:136`, B1009's line: "or keep its decoder past the cancellation's refusal" in its Don't
  sentence, and `TestACancelledPositionKeepsNoDecoder` among its pins; the file is 99,985 bytes of its 100,000, so
  nothing moves. `ops/History-rules-player.md:169`, the line's long form: the same Don't sentence; after round 3's
  cancellation sentence, that the refusal (`refusePositioned`) closes the decoder the open holds then, once,
  readAtZero's where it opened one, the opener's alone until it returns, and leaves the content to the teardown; the two
  tests among its pins; and the seek word test's timing history, which said round 4 put "the handler's own wait past
  the test's": round 4 added the retry, and LOWS36 put the first replace's handler wait past the test's deadline. The
  line on the teardown's order (`player.md:146`) and its long form (`History-rules-player.md:212`) are as they were.
- B1009 round 3's record, `:74`: "Round 4 added these gate results to this record.", its results and dates kept. Round
  4's record, `:10`: its 20 s handler wait kept, and "so the handler's timer never fires inside the case" now "a real
  timer a slow run could still let fire inside the case (LOWS36 put the wait past the test's deadline)"; `:28-29`, that
  round's limits, as they were.

**`95065106`, B1360.**

- `internal/player/dacprofile/profiles.json:3082`, the one line. iOS's strict matcher, "which compares the exact name
  after trimming, its case kept", matches FiiO Q1 to the row "and no other spelling to it", and "no name longer after
  trimming selects this row"; the clause that sent a longer name holding another row's token to that row is now "a
  longer name reaches another row only as that row's keys and each matcher allow". The four misses (fiio q1, FIIO Q1,
  Fiio Q1 and FiiO Q1 Mark II), the collision with another model reporting FiiO Q1 exactly, the submission prefix, the
  evidence, the spelling and the stored trailing space are as they were. The line stays ASCII, with no quotation mark
  or backslash to escape. The file goes from 108,004 bytes, SHA-256
  `bbd0caa375cd83906d55e79acd6084012f916f1fe42c51419b19bfc5fc1ab927`, to 108,053, SHA-256
  `1feb17622f8512480ad5a722c35c0cb66493ca6315eddbd5334986ffd98a558d`.

**`bf4377a9`, this record**, adds this entry's path to the records `ops/History-rules-player.md:169` names.

**The last commit, B1342's tests within the round's cap.** The round caps the tests at +150 net lines from `1ddbf1f0`
(`git diff -w --numstat`, `'*_test.go'`). Measured only after `bf4377a9`, they came to +162, `open_internal_test.go`
+151 of them, against the +105 estimated for it; the lines cited above are `d0ba016d`'s. That file is now +136 and the
tests +147, with no assertion, case or message changed, and the WAV and its target as they were: the content's closer
is a `closeCount` field of `cancelledAtTarget` (`:53-77`) in place of a close counter and a `Close` of its own; the
real open's occurrence takes no reference, which its resolver never reads; `closeCount`'s `Close` and
`endsAtItsLook`'s `Is` are written on one line each; and the table declares its three strings on one line, each row's
error last. `TestACancelledPositionKeepsNoDecoder` is now `:79-116` and
`TestEachCancelledPositionsRefusalClosesItsDecoderOnce` `:133-184`. Production stays +26 of its +40.

### Red first

- `TestACancelledPositionKeepsNoDecoder`, on base's production code with the test alone added. Predicted: FAIL on one
  assertion, the decoder's, every other one passing. Met, one line:
  `open_internal_test.go:113: the refused open still holds its decoder; want it closed and let go` (`:115` once the
  helper test's imports were added).
- The helper extracted, with no disposal yet. Predicted: the real open's test red as before, and each of the helper
  test's six cases red on the disposal's line alone, every reason and detail already right. Met: the real open's line
  at `:115`, and six times
  `open_internal_test.go:188: its decoder closed 0 times, still held true; want once, let go`.
- With the disposal: both tests pass, beside `TestARewindUnderAnEndedContextReopensNothing`.
- Both reds again on the last commit's file, each through an overlay, predicted in writing first. Base's `open.go` at
  `1ddbf1f0` with the test file less the helper's test, `endsAtItsLook` and the two imports only they used: one line,
  `open_internal_test.go:105: the refused open still holds its decoder; want it closed and let go`. The helper with no
  disposal: the real open's line at `:107`, and six times `open_internal_test.go:173`, in the words above. Met.
- The negative-seconds row passed on base's arithmetic, as predicted: a pin of what holds, not a fix.
- The handler wait has no deterministic red: it removes a timing window, which the runs below exercise under the race
  detector, fifty times on every CPU and fifty on one.
- B1360 is text alone: no behaviour moves, and the lint holds the line's source (`lint.go:909-929`), not its truth.

### Controls

Each a temporary change made in an overlay copy of the file, through `go test -overlay`, never in the tracked file; the
tree's state (`git diff HEAD --binary` and `git status`) was hashed before and after each, and never changed. Each was
predicted in writing before any of them ran, and judged by its diagnostic lines.

- K1, base's handling put back at the call site (the substitution, in place of the helper's call), the helper kept.
  Predicted and met: `TestACancelledPositionKeepsNoDecoder` red on the decoder's line alone, the helper's six cases
  green.
- K2, the helper's substitution removed. Predicted and met: nil, EOF, the wrapped EOF and nil past a deadline red on
  the refusal and on the disposal's line, nil and nil past a deadline refused `no_audio_frames` "the decoder gave no
  frames and no error" and the two EOFs `no_audio_frames` "the decoder found no audio frames"; the distinct error, the
  error at the second look and the real open green (its error is `context.Canceled`).
- K3, `seek.go:208`'s `if seconds == 0 {` made `if seconds <= 0 {`. Predicted and met: one line,
  `start_at_test.go:62: negative seconds: StartFrame(-1) = 0, ""; want 0, "seek_out_of_range"`;
  `TestARefusedPlayAtAPositionChangesNothing` green, refused first by the command.
- K4, the seek word's clearing removed from `published` (`serve_player_control.go:1023`). Predicted and met: "held past
  the read's wait" alone red, `serve_player_publisher_test.go:505: seek "seek_out_of_range", want ""`; the two other
  cases, `TestAFinalRecordIsReadOnlyWithItsPublication` and `TestASwitchOutThePublisherNeverPublishedIsUnknown` green.
- K5, the seek word's clearing removed from `settleOn`'s branch for an unpublished outcome (`:894`). Predicted and met:
  "the publisher ended before it" alone red, in the same words; the rest green.
- K6, one more than the round's list: the helper reads its context once, at its start, so its second look is the
  first's answer. Predicted and met: "a distinct error as the context ends" alone red, refused `unreadable` "the read
  failed" and on the disposal's line; the other five cases and the real open green. The second look is load-bearing.
- K1, K2 and K6 again on the last commit's file, predicted in writing first. Met at its lines: K1 at `:107` alone;
  K2's four cases at `:170`, the refusal, and `:173`, the disposal; K6's one case at `:170` and `:173`.

### Export comparison

The golden saved at `1ddbf1f0` and the export regenerated after the catalog's edit are both 43,646 bytes, SHA-256
`8c75296c48a5f62a37d031a5387465bb983bc580c3cd0ee2c9cb624f9cf81bec`, and equal byte for byte, as predicted; `-check` on
the edited catalog says "the same as a fresh export of the catalog". No generated file changed, so `95065106` commits
the catalog's line alone.

### Runs

Every Go command ran as the opening paragraph says.

- The red-first runs and the green:
  `go test -tags ts_omit_webclient,ts_omit_debugeventbus ./internal/player/playback -run '^(TestACancelledPositionKeepsNoDecoder|TestEachCancelledPositionsRefusalClosesItsDecoderOnce)$' -count=1 -v`,
  the base run with the first test alone, the green with `TestARewindUnderAnEndedContextReopensNothing` too.
- The playback package, `go test -tags ts_omit_webclient,ts_omit_debugeventbus ./internal/player/playback -count=1`,
  and again with `-v`: ok, 497 `--- PASS` lines, no failure and no skip. The ALSA package, whose tests drive the
  player's backend, `go test -tags ts_omit_webclient,ts_omit_debugeventbus ./internal/alsapcm -count=1`: ok.
- The negative-seconds row:
  `go test -tags ts_omit_webclient,ts_omit_debugeventbus ./internal/player/engine -run '^(TestStartFrameIsTheSeeksArithmetic|TestARefusedPlayAtAPositionChangesNothing)$' -count=1 -v`:
  ok.
- The seek word test:
  `go test -tags ts_omit_webclient,ts_omit_debugeventbus ./cmd/bridge -run '^TestASwitchsSeekWordIsReadOnlyWithItsPublication$' -race -count=50 -v -timeout 60m`:
  each of the three cases passed 50 times of 50, with no data race, in 142.5 s; and the same with `-cpu=1`: 50 of 50
  each, in 147.8 s. The case whose publisher ends logs the panic its seam raises, recovered.
- The controls:
  `go test -overlay <scratch>/<control>/overlay.json -tags ts_omit_webclient,ts_omit_debugeventbus <package> -run '<its tests>' -count=1 -v -timeout 20m`,
  K1, K2 and K6 over the two new playback tests, K3 over the two engine tests named above, and K4 and K5 over the seek
  word test, `TestAFinalRecordIsReadOnlyWithItsPublication` and `TestASwitchOutThePublisherNeverPublishedIsUnknown`.
  Each exited 1 on its predicted lines.
- The packages whose tests read what changed, each alone, before the first commit: cmd/bridge's guards,
  `go test -tags ts_omit_webclient,ts_omit_debugeventbus ./cmd/bridge -run '^(TestEveryCitedTestNameExists|TestNoDocblockNamesAnotherDeclaration|TestNoBlankKeepers|TestEveryBackgroundGoroutineDrainsOnCleanup)$' -count=1 -v`;
  `./internal/player/library` and `./internal/player/qualification` whole (`open.go` is among the paths
  `TestAChangeOutsideTheDSDBytePathNeedsNoBump` lists as needing no qualification version increase);
  `./internal/player/dsdconv -run '^TestNoConvertedStreamIsServed$'`, which reads the backend's exports, and
  `./internal/player/openhome -run '^TestEveryEngineReasonHasItsFault$'`, which reads `open.go`'s reasons. All passed.
- `"$(go env GOROOT)/bin/gofmt" -l` over the four Go files: nothing. `make docs-check` before the first commit: passed.
- The catalog: `go run -tags ts_omit_webclient,ts_omit_debugeventbus ./scripts/dac-profiles/ios-export`, then the same
  with `-check`; then
  `go test -tags ts_omit_webclient,ts_omit_debugeventbus ./internal/player/dacprofile ./scripts/dac-profiles/ios-export -count=1 -v`:
  both ok, `TestEveryClaimNamesItsProvenance`, `TestARowWithNoPatternOrTokenIsMatchedByItsExactPortNameAlone`,
  `TestTheEmbeddedDatabaseIsWrittenInItsCanonicalForm`, `TestTheExportIsItsGolden`, `TestTheExportIsDeterministic` and
  `TestTheExportMatchesTheIOSBaseline` among the passes; `TestTheKernelSeedIsThePinnedTags` skipped, as it does wherever
  no kernel quirks file is passed to it.
- Before each commit: `python3 scripts/rules-for.py --changed`, and each rules file it names read.
- This record, staged before each of its commits: `make docs-check`, and cmd/bridge's
  `TestEveryCitedTestNameExists` and `TestNoDocblockNamesAnotherDeclaration`.
- The last commit's file, before it: the three playback tests above under `-race`, ok; the playback package with
  `-v` again, ok, 497 `--- PASS` lines, no failure and no skip; the two reds and K1, K2 and K6 through
  `go test -overlay <scratch>/d-<run>/overlay.json -tags ts_omit_webclient,ts_omit_debugeventbus ./internal/player/playback -run '<its tests>' -count=1 -v -timeout 20m`,
  each exiting 1 on its predicted lines, the tree's state hashed before and after each and unchanged; the pinned
  gofmt over the four Go files, nothing; and the caps, `git diff -w --numstat 1ddbf1f0` over the round's pathspecs:
  the tests +147 (`serve_player_publisher_test.go` +10, `start_at_test.go` +1, `open_internal_test.go` +136), the
  production +26 (`open.go` +26, `profiles.json` 0, the export absent).

The gate on the last commit is in the PR's body: no record holds its own commit's runs.

### Left open

- `TestAFinalRecordIsReadOnlyWithItsPublication`'s retry cases (`cmd/bridge/serve_player_publisher_test.go:320-324`)
  still give the first switch-out a real 20 s handler wait, the shape the seek word test had before this round; this
  round leaves that test as it was.
- Round 3's record (`:21`) and round 4's (`:28`) name the substitution of a nil or EOF error as not covered by a test.
  `TestEachCancelledPositionsRefusalClosesItsDecoderOnce` now pins it at the helper, with no seam in production; a real
  open still reaches it only through a decoder that answers nil or EOF under an ended context, which none of the
  built-in ones does (premise 4). Those lines stay the record of their rounds.
- No test reads the `ios:` sentence: the lint holds its source, not its truth.
- The first exact-only row's `ios:` line (`profiles.json:2657`) describes its exact match and its sibling's miss and
  makes no general claim about another row's token; it is as it was.
