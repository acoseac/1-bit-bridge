## 2026-12-01 — Bridge lows 20: a marked resume at the queue's end, and B1015's record on its revisions

### What

Four follow-ups to B1015 (#1567), from main at `12b38fb5`: a resume a source error marked
outlived the stop at the queue's end; a case asserted only where playback ended; the console
fixture B1015's switch cases share published a queue its queue route did not answer and left a
completed barrier out of its records; and B1015's entry gave its runs' figures with no harness
or modules by revision, one total in it wrong. Two other follow-ups, B1004 PR 3b's, stay with
that PR. Production is `audio.js` alone: one line and its comment.

The commits: `b981dff6` (the end-of-queue case, red at main), `4685e58d` (the change, the bar
output rule's line and its long form), `a52e4e43` (the marked Play case's counts), `e5e4f39c`
(the console fixture), then this entry and the corrections to B1015's.

### The stop at the queue's end ends a marked resume

A source the browser cannot use (code 4) marks a resume of the browser's own that waits on its
barrier (`resumeWait.skip`): the resume's answer settles only whether that source's skip goes
on. `load()` and the stop after three unplayable tracks (`handleSourceError`) let go of a marked
wait; `stopAtEnd()` did not. Where the queue's last track fails while the resume's barrier is
held, and no player is offered by the time the skip's timer fires, the skip goes on at once
(`gateStart` runs a start at once while none is offered), finds the queue's end and stops; the
resume's admission after it (`ownPlay`'s `go`: the same wait, playback and action count) sets
the intent again and plays nothing, so a case that asserts the element paused passes over it. A
track added then (`enqueue`, no action of the reader's) and the failed row removed (`removeAt`,
which reads the intent after its own `readerAction`) start the successor: the barrier's answer
carried a publication, so a player is offered again, and the removal sends a barrier and plays.

`stopAtEnd()` now lets go of a marked wait, as `load()` does: 5 lines added and 1 removed, 1 of
them code. The bar output rule's line and its long form say the mark lasts until a load, the
skips' stop or the queue's end.

`TestAResumeHeldAcrossTheSkipsStopAtTheQueuesEndStartsNothingAfterIt`, five checks: a one-track
queue, the resume queued and its barrier held, GET now saying no player is offered, the code-4
error and the skip's timer: stopped on that track, nothing played; the old barrier admitted:
nothing played; 02.flac added and the failed row removed: no barrier sent, no play attempted,
02.flac loaded paused. Red at main's modules (`12b38fb5`), at the removal: a barrier sent and
02.flac played. Red at `10987990`'s, B1015's main, at the admission too, which played the failed
01.flac. Green with the change.

### The marked Play case counts its plays

`TestTheBarsPlayOverASourceTheBrowserCannotUseIsAStartThoughAResumeWaits` asserted where it
ended: track 2 selected, the last play 02.flac, the element playing. A Play that starts at once,
past the gate, ends there too. The case now takes the element's play count before the bar's
Play, requires it unchanged while the resume's barrier is held, then exactly one new attempt,
on 02.flac; its wrapper asks for three checks. It passes at main's modules and the branch's, and
fails at `10987990`'s as B1015 records (the Play cancelled the resume, nothing played).

### The console fixture is one history

The console the switch cases meet (`theConsole`) published, from the switch on, a one-track
queue selecting entry 9 at queueRev 1, `pub`'s default and the value the first document had read
beside an empty queue, while a reload's queue route (`reloaded`'s) and the first document's
(`pageRig`'s) answered `selected: 0, entries: []`; and its publications' records began at its
own first barrier, which ends cancelled, leaving out gatedPlaying's start, a barrier answered
done at revision 4.

Serve's switch-out pauses the player and reads the queue it finds, and changes none
(`runSwitchOut`, `handOver` and `handoverOf` in `cmd/bridge/serve_player_control.go`), so the
queue it hands over was the bridge's before it. The fixture now keeps one queue: its queue
route goes on every connection its routes go on, and every publication takes the length,
selection, token and queueRev from it; queueRev moves to the revision at which its ids change,
here 37, where another controller put 09.flac in it, before the console's own first barrier at
38, and the switch hands it over and changes nothing. `k.playsAgain()`, the bridge playing that
queue again, replaces `k.publish(playing())`, whose state carried `playing()`'s queue, three
entries at queueRev 1, which beside the console's queue route would have taken queueRev back
from 37 to 1. gatedPlaying keeps each record it answered (`r.records`), and the console seeds
them (`k.seed`) before its routes go on, so its publications carry the first completed barrier.

`TestAnInheritedSwitchLeavesTheWarningOfAnInheritedBarrierStillUnresolved` asserts both, its
wrapper asking for twelve checks: the first reload reads the queue its publication selects,
09.flac alone, with the same token and selection, at queueRev 37, past the first document's read
of the empty queue at revision 3, and not behind; and the first record with status done in that
publication is the first document's start, by its tab and count, silence 4. Both pass at main's
modules and the branch's. No verdict moves: with the harness before this change (`a52e4e43`) and
after it, every scenario at the modules of `12b38fb5` (1 failing with each, the end-of-queue
case), `4a7fb4ef` (58 with each), `4eb68e7f` (60), `a353c9f8` (71) and `10987990` (81) fails by
the same names, the older modules lacking what later cases test.

### The controls

Each a mutation of the committed file in the tree, every scenario run (225), the file restored
from the commit and the tree found clean, each prediction written before its run, all at
`e5e4f39c` and all as predicted:

- `stopAtEnd()` keeping the marked wait: the end-of-queue case alone, at its removal.
- `toggle()` letting go of a marked wait and advancing at once on the playback's permit, past
  the gate: the marked Play case alone, at the new check while the barrier is held; the case as
  it stood at `4685e58d`, run under the same mutation, passes its two checks.
- the console's queue route left off: the three-document case alone, at its queue check.
- gatedPlaying's records not seeded: the three-document case alone, at its first-barrier check.
- queueRev kept as the ids change, the token still moving: the three-document case alone, at
  its queue check.

Deleting the new check of the marked Play case, and the first-barrier check of the three-document
case, fails each wrapper on its count (2 checks of 3, 11 of 12).

### B1015's figures on their revisions

B1015's commits hold four module sets (`internal/admin/static/player`, by tree) and six
harnesses (`internal/admin/testdata`):

- modules: `10987990` and `1ae65a01`; `1aa02b06`, `6d972d88`, `a353c9f8` and `03bfb173`;
  `15b29b0a`, `f3438deb`, `ccbbd67b`, `4eb68e7f` and `0ca3cf71`; `4802c532`, `4a7fb4ef`,
  `4e3832c1`, `ba207069` and the merge, `3bedfc23`;
- harnesses: 136 scenarios at `10987990`; 151 from `1ae65a01` to `a353c9f8`, 15 added; 159 at
  `03bfb173` and `15b29b0a`, 8 added; 160 from `f3438deb` to `4eb68e7f`, the three-document
  case added; 165 at `0ca3cf71` and `4802c532`, 5 added and the code-4 case renamed for the mark;
  167 from `4a7fb4ef` to the merge, 2 added.

Its runs name their scenarios by these groups:

- A, the 11 its entry lists first, red at main:
  `TestAStopWhileASwitchToThisBrowserIsOutstandingTakesNothing`,
  `TestAPauseWhileASwitchToThisBrowserIsOutstandingTakesNothing`,
  `TestARowWhileASwitchToThisBrowserIsOutstandingPlaysAndTakesNothing`,
  `TestTheSwitchsLateAnswerLeavesThePhaseARowsLostBarrierSet`,
  `TestTheSwitchsAnswerAfterTheBridgePlaysAgainSaysSoAndTakesNothing`,
  `TestAStopBeforeTheSwitchsLostAnswerIsReadBackTakesAndStartsNothing`,
  `TestARowPlayedAfterAReloadStaysWhenTheMoveIsReadBack`,
  `TestANextWhileTheSwitchToTheBridgeIsRefusedForNoPlayerStands`,
  `TestANextWhileTheSwitchToTheBridgeIsRefusedWithNothingChangedStands`,
  `TestCancellingAResumeWaitLeavesNothingForItsRetryToPlay`,
  `TestAnErrorWhileAResumeWaitsPlaysOnlyOnTheResumesAdmission`; the other 4 of the 15 added are
  pins, green at main.
- B, the 9 the 160-scenario harness added:
  `TestAStopAfterARowRetiresTheSwitchsMovingWordsWhenItIsAnswered`,
  `TestAnInheritedSwitchLeavesTheWarningOfARowLostSinceTheReload`,
  `TestAnInheritedSwitchLeavesTheWarningOfAnInheritedBarrierStillUnresolved` (a row in its third
  document until `0ca3cf71`, the lock screen's Stop since),
  `TestAGoneSwitchLeavesTheWarningOfARowLostSinceItWasSent`,
  `TestASwitchsReadBackClearsItsOwnWarningBesideAnOlderPicksLostBarrier` (the older pick's pin),
  `TestTheSwitchsAnswerKeepsTheGatesWordsAsItSettlesThePhase`,
  `TestAFailurePastItsRetryEndsAResumeWait`,
  `TestAFailurePastItsRetryEndsAResumeWaitAfterAStartWithNoPermit` (the start with no permit),
  and the code-4 case, `TestASourceTheBrowserCannotUsePlaysNothingOnTheResumesAdmission` since
  `0ca3cf71`.
- C, the 7 the 167-scenario harness added:
  `TestAResumesRefusalAfterASourceTheBrowserCannotUseStillEndsItsSkip` (the refusal),
  `TestAResumesAdmissionAfterASourceTheBrowserCannotUseLetsItsSkipGoOn` (the admission after
  the browser's own pause), `TestASkipTimerBeforeAResumesAnswerPlaysNothingOfTheNextTrack` (the
  timer first), `TestTheNextTrackAfterASkipStartedWhileAResumeWaitedRetriesItsFirstError` (the
  next-track retry), `TestAResumeHeldAcrossTheStopAfterThreeUnplayableTracksStartsNothingAfterIt`,
  `TestASourceTheBrowserCannotUseShowsNoSpinnerForTheResumeItLeaves` and
  `TestTheBarsPlayOverASourceTheBrowserCannotUseIsAStartThoughAResumeWaits`.

Each run of its Runs sections, made again on those revisions over every scenario of the
harness, fails by these names and no other, as it printed then:

- `6d972d88`'s harness (151): on its own modules none; on `10987990`'s, A, 11.
- `ccbbd67b`'s harness (160): on its own modules none; on `a353c9f8`'s, B but the older pick's
  pin, 8; on `10987990`'s, A and B but the start with no permit, 19.
- `4e3832c1`'s harness (167): on its own modules none; on `4eb68e7f`'s, the refusal, the
  admission after the browser's own pause and the timer first, 3; on `a353c9f8`'s, B but the
  older pick's pin and C but the refusal and the timer first, 13; on `10987990`'s, A, B but the
  start with no permit, and the admission after the browser's own pause, the case held across
  three unplayable tracks, the spinner case and the Play case, 23.

One total was wrong: at `4e3832c1`, against `4eb68e7f`'s modules, "the 164 others pass and 3 of
the 7 new fail" counts 171; the 160 others, those not among the 7 new, and 4 of the 7 pass, 164
in all. Corrected in place, with each run's harness and modules named by revision.

Its controls, each made again from the mutation its run applied, on the modules of the commit
it ran at, over every scenario of the harness then in the tree, redden what each printed then:

- on `1aa02b06`'s modules (`a353c9f8`'s), the 151 of `1ae65a01`'s harness: the answer's
  comparison removed, A's Stop, Pause, row, late answer and bridge-again cases, 5;
  `recoverSwitchOut`'s, its read back case; `finishInherited`'s, the row after a reload; the
  switch-in refusal's and `resolveSwitchIn`'s, each its Next case; the cancel's `intent =
  false`, the cancel case; the retry's immediate start, the error-while-waiting case; the pause
  listener's advance, `TestAPausesEventAfterThePickOfThisBrowserLetsItsHandoverPlay`;
  `permitFor` reading the generation, `TestAHandoverPlaysAndGoesOnWithNoReaderActionBetween`
  and `TestADeferredStartPlaysWhileItsPermitHolds`; `enqueue` a reader's action,
  `TestASeekOrAnAddWhileASwitchToThisBrowserIsOutstandingLeavesItsHandoverToPlay` and
  `TestRemovingARowThatIsNotPlayingCancelsNoResume`; `take`'s advance before the comparison,
  the pause-event, undisturbed-handover and seek-or-add pins and 14 of main's:
  `TestACopiedTabTakesTheMoveStoppedAndStartsNothing`, `TestADeferredStartAsksItsPermitAgain`,
  `TestADeferredStartPlaysWhileItsPermitHolds`, `TestAHandoverTakenStoppedWhoseSourceFailsStartsNothing`,
  `TestAHandoverWhoseSelectedEntryIsGoneStartsTheNextKeptEntry`,
  `TestAHandoverWhoseSelectedLastEntryIsGoneIsTakenStopped`,
  `TestAPauseBeforeAHandoversMetadataCancelsItsDeferredStart`,
  `TestAPauseDuringAHandoversWaitStopsItsSpinner`,
  `TestAPlayingHandoverWhoseSourceFailsBeforeItsMetadataSkips`,
  `TestAReaderPlaySupersedesAHandoversDeferredStart`,
  `TestARefusedReaderPlayDuringAHandoversWaitShowsItStopped`,
  `TestAStartReadsTheLatestStateAccepted`, `TestOnlyTheNewestPickMovesTheOutput` and
  `TestTheSwitchToTheBrowserStartsItOnlyOnSilence`.
- on `15b29b0a`'s modules (`4eb68e7f`'s), the 159 of its harness: phase equality, the gone case,
  the inherited-and-lost-row case and the late answer, 3; the moving words only with the phase
  held, the Stop-after-a-row case; the line coupled to the phase, that case and the gate's-words
  case; a lost entry of any pick, the older pick's pin; `resumeWait = null` past the retry, both
  failure cases; at code 4, the code-4 case. And over the 160 of `f3438deb`'s, the inherited
  operations holding nothing: the three-document case.
- on `4a7fb4ef`'s modules, the 167 of its harness: the mark as the wait's end, the refusal, the
  admission after the browser's own pause and the timer first; the mark removed, the admission
  after the pause, the code-4 case, the next-track retry, the spinner case and the Play case;
  the stop after three leaving the mark, the case held across it; the load leaving it, the
  next-track retry; the admission playing the failed source, the admission after the pause and
  the code-4 case; the spinner's exclusion, the spinner case; the Play's exclusion, the Play
  case; the inherited operations holding nothing, the rewritten three-document case.

Each claim of "alone" or "no other" in B1015's entry holds over that set; its entry now names
the set.

### Runs

On the pinned toolchain, offline:

- The browser-module scenarios, every one the harness defines: at `b981dff6` 225 run and 1
  fails, the end-of-queue case; at `4685e58d`, `a52e4e43` and `e5e4f39c` 225 run, none failing.
- At `4685e58d`, the console's source guards by name, each passed:
  `TestEveryStartOfThisBrowserAsksTheGate`, `TestTheGateGuardReadsWhatAGateCallRunsAtOnce`,
  `TestNoSoundSourceOfTheConsoleBypassesTheGate`,
  `TestTheHistoryListsTheMediaSessionsStartsAsTheyAreSet`, `TestFailureAutoAdvanceIsGuarded`,
  `TestThePlayerFrameIsWiredFromTheStreamToTheBar`, `TestEveryRowDecidesByTheOutputChosen`,
  `TestEveryPlayerControlStateFieldIsRenderedSomewhere`,
  `TestNoConsoleControlDisablesItselfOutsideSetDisabled` and
  `TestTheBarsPromiseIsSaidWordForWord`, and the guard that holds every test file of the player
  output to one lookup of the program that runs the shipped modules, so that none of them skips
  under CI, beside both resume cases' wrappers.
- At `423e132d`, `cmd/bridge`'s source guards by name, each passed:
  `TestNoDocblockNamesAnotherDeclaration`, `TestEveryCitedTestNameExists`, `TestNoBlankKeepers`
  and `TestEveryBackgroundGoroutineDrainsOnCleanup`.
- At `423e132d`, the full build-and-test target (formatting, the vets, the race-checked suite
  with every package run again uncached, the six release builds and the doc checks) in one
  session holding the build slot: exit 0 in 2,205 s. The formatting step rewrote nothing; the
  race-checked suite ran 94 packages, none failing, 16 more with no tests, `cmd/bridge` in
  2,063 s and `internal/admin` in 1,587 s; in the same session the release-tag vets for
  linux/arm64, darwin/arm64, darwin/amd64, windows/amd64, windows/arm64, linux/arm and
  linux/386, each exit 0; the doc checks counted 98 entries since the archive, this one among
  them.
- After it, `internal/admin` whole without the race detector: 1,352 tests passed, none failed,
  one skipped (`TestAnUploadOfOneFolderUnderTwoSpellingsScansItOnce`: this volume folds no
  case); the three cases this branch touches passed among them.
