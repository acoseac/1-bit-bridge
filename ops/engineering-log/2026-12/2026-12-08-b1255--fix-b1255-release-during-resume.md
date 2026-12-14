## 2026-12-08 — B1255: a no-sink release after a Resume's installation, one publication, a pause's fence

Branch `fix/b1255-release-during-resume`, from main `e1cf9307`, which holds B1228 (`62b334c4`) and B1186 after it; the
clone has no remote, so local `main` stood for main. B1186 moved the cited lines of `reporter.go`, `producer.go` and
`session.go`, and the premise held: its new Resume refusal comes before `unpausedLocked`, where nothing installs.
Commits: `b45d7509` the tests and version 66, `cf05c2cc` the fix, `7a240fa4` the runbook, `59504ffc` the rule; this
record.

The defect: the reporter decides a release no sink made under the session's lock and posts it after; a Resume in between
hands its sink over, or unpauses the session for the producer to open one, and that installation reaches the owner
first, still paused, so the device read released under the installed sink until `resumeDone`. The fix: an installation
marks the pending call (`call.installed`), and a paused session's release naming its Pause and no sink is dropped once
that call, a Resume, has seen one; one naming no Pause is taken as before. Since the drop also discards the release that
retired an overdue pause's fence, a Resume's success ends the fence with its pause, which also mends a deadline that
fell during the Resume with no release at all (main: playing, Next refused); a refused Resume leaves it. A paused native
installation publishes only a release it clears. Not taken: the release stored on the Resume's call and settled at its
answer (it would hold back the releases that stand while the pause's deadline fenced a device let go), and a re-check in
the reporter before it posts (the producer's installation can land between that check and the post).

Red first, on `b45d7509` under `-race` at `-count=20`, exactly these failed, 20 of 20:
`TestANoSinkReleaseAfterAResumesInstallation`'s `native` and `pcm`, `TestAResumeAcrossItsPausesDeadline`'s
`the_deadline_and_no_release`, `TestAPausedInstallationPublishesOnlyAReleaseItClears`'s `none_to_clear` and
`TestNativeIntegrationPreparedDSDActivationAcrossPublication`'s `a_no_device_release_after_the_resumes_hand_over`. From
`cf05c2cc` ten controls, predicted in writing, failed as predicted, the tree clean after each: the drop removed; its
condition without `installed`, `source == 0` or `origin != 0`; the publication's `touched` outside its `if` or deleted;
the fence's clear removed or moved ahead of the refusal; B1228's `n.HoldAgain()` dropped (every row of
`TestPlaybackHoldsAnAligningNativeSinkForALaterPause`, both transports); `HoldAgain`'s stamp 5 s early
(`TestNativeHoldAgainUnderPauseZeros` at its new open check).

B1228's Resume window: its records bounded it by A's due against `ActivatePaused`'s registration, but the writer reads
its pending activation once a pass and its clock after that, so the device stays open through the activation only when a
pass reads the clock at or past A's 30 s before the writer takes the activation up and none reads it 30 s or more after
the later pause B before then. The new row pins two ordered runs, B at T+10: an activation 25 s after B finds the node
open, and one 35 s after B finds it closed at B's due and reopens it.

The two test files are under the guarded `internal/alsapcm`, so qualificationVersion is 66; the version check passed
from `e1cf9307`. Linux amd64, Go 1.27.3, the tags `ts_omit_webclient,ts_omit_debugeventbus`, TMPDIR on disk. The final
gate's results, on this commit, are the PR's.
