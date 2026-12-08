## 2026-12-08 — B1227: a pause taken while the next PCM sink aligns holds its device

Branch `fix/b1227-pcm-pause-order`, from main `824d8c69`, two commits past the brief's `0b5009e8`; neither touched a
file this change cites. The clone has no remote: local `main` stood for main. Commits: `25bc7ce3`, the tests;
`0aa472ef`, the fix; `6be9df5e`, qualification version 61; and this record's, with the rule. ALSA PCM only.

### The defect

While the producer aligns the next transport's sink with the session's pause, that sink is not yet current: the
producer's command runs through `call` with the session's lock let go, and a Play or a Pause meanwhile finds no
device. The writer stamps the release when it runs the Pause the producer sends for the first pause, A, and nothing
else moved it: a Play and a pause B during the call reached no sink, the sink was installed with A's deadline and
the session's own release for B stopped, and the writer, holding, let the device go at A's due, before B's.

### The fix

The session hands the aligning sink each pause it takes with no device, under both locks (`pausedLocked` through
`aligning`, which the producer sets around its call); `Sink.HoldAgain` sets `held` and wakes the writer, which
restarts the sink's own `ReleaseAfter`, never the session's interval (30 s after a native transport), from its next
clock reading. `hold` reads the clock before it takes `held`: a hold given before the take is honoured from a second
reading, one given after it ends the paused wait that follows (`waitContext`), as a command does, and one given
after a first reading that had already decided the release finds the release standing. Production: 35 lines, 37
with the version line. The designs rejected, and why, are in the rule's long form (`ops/History-rules-player.md`).

### Red first

`25bc7ce3` adds `FakeKernel.ParkClockReadAfter`, which parks the first read of the fake's clock at or past a duration
from the clock as it stands (the writer is that clock's one reader), and `TestPlaybackHoldsAnAligningSinkForALaterPause`:
b's sink, of another transport than a's, opened into pause A while the producer's call on its Pause is held
(`OnCommand`), then a Play and B at four points of the writer, a rig each: between A's stamp and the sink's pause
(`as A pauses`), at `hold`'s first read after an empty `next` (`after next()`), in `hold`'s wait (`while waiting`),
and after `hold` took B, a Play and C given before its second reading (`after the take`). b's node must be open at
once and 1 ms before the last pause's due (the fake clock when the session took it, plus the 1 s release), then
closed at it, the sink released; `while waiting` also wants no release reported before then, and one after. On
main's code, predicted in writing and observed, once and in 3 of 3 under `-race`: `as A pauses` and `while waiting`
fail at check 2, `after next()` and `after the take` at check 1, each closed at A's due with 2 closes.

### Controls

From `0aa472ef`, each predicted in writing, its anchor counted once, its file restored by `git checkout --`, the test
green again and the tree clean: the take moved above `hold`'s first reading (`after next()` and `after the take`
failed at check 1, the others passed); `HoldAgain`'s hold and wake set only while the sink is paused (`as A pauses`
failed at check 2, the others passed); the pending hold dropped from `waitContext`'s condition (`after the take`
failed at check 3, "held past its due", the others passed).

### Version

At `0aa472ef` the version check said "guarded code changed without qualificationVersion increase (60 -> 60)".
`6be9df5e` sets 61, moves the runbook's five pins and says what version 61 covers; the check then passed, and so did
`TestQualificationRunbookVersion`.

The merge with main (2026-12-08): main had taken 62 for B1174's F7, skipping 61, so the merge sets 63, moves the
runbook's five pins to 63 and renumbers this change's paragraph there; nothing else in the version's files changes.

### Still open

B1228, B1233 and B1229.

### Runs

Linux amd64, Go 1.27.3, the tags `ts_omit_webclient,ts_omit_debugeventbus`, TMPDIR on disk. On `0aa472ef`: the new
test passed 4 of 4, and 80 of 80 at `-race -count=20`; `internal/alsapcm` (156 s) and `internal/player/playback`
passed under `-race`; cmd/bridge's four source guards passed. The gate's results, on this commit, are the PR's.
