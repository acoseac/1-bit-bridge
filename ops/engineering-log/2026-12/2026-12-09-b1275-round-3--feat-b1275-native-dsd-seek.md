## 2026-12-09 — B1275, round 3: a seek's mark at every From, one mark for the whole-byte test, released runs against the kernel's cut, the console's words

Branch `feat/b1275-native-dsd-seek`, from `6e2ef369b9203ee321671261a8762ede14983d73`, the head the entry
`2026-12-09-b1275--feat-b1275-native-dsd-seek.md` records. Commits: `0d65acb2` (tests) and `44972c51` (fix)
for a seek's mark; `4550f719` (test) and `f203a1c7` (fix) for the whole-byte test; `7a8ca94a` for released
runs; `f4cec6e1` (tests) and `628dc25a` (fix) for the console's words; and this record's. Every run: Linux
amd64, Go 1.27.5, the tags `ts_omit_webclient,ts_omit_debugeventbus`, `-race`, TMPDIR on disk. Each
prediction was written before its run, with its test, line and words; every one held as written.

### Premises

Read again at the base, each as cited: open.go entered its DSD branch only at a From other than 0
(:187-191) and checked PCM's mark by its kind alone, after the switch had judged its rate, at a From other
than 0 (:211-226); every continuation carries its mark, at From 0 too (transport.go:620-624); a From of
another kind or rate fails the Start (backend.go:433-436); a refused command's note follows its reply
(owner.go:621-623, engine.go:1066-1084), and a note's hold blocks only while no wait runs
(harness_test.go:548); `cutFrom` sized a released run from the run it checked
(playback_seek_native_test.go:162); output.html:38 and nowplaying.js:806 as quoted below.

### A seek's mark at every From

Six rows of `TestANativeFromTheContentCannotTakeFailsTheStart`, red over the unchanged open at its `Fatalf`
(:420) as predicted: a mark of another rate at 0 (`a start from 0 under {Kind:2 RateHz:5644800}: <nil>`),
PCM replaced by DSD at 0, DSD replaced by PCM at 0, a PCM mark of another rate at 800 and at 0 (each
started, `<nil>`), and PCM replaced by PCM at 4,000 Hz (`rate_not_supported: 4000 Hz is outside the 8000 to
1536000 Hz the ALSA backend opens`, the switch's refusal before any check of the mark). A guard, PCM at 0
under its own mark, plays: no test started PCM under a PCM mark before. The other thirteen stayed green.

The fix: the DSD branch is entered under any mark (`o.seek.Kind != 0 || o.from != 0`) and positions only at
a From other than 0; PCM's whole mark, kind and rate, is checked right after its format is read, before
its rate is judged, at any From, its error naming the content's rate and the mark's kind and rate (the kind
in words from a two-line map beside `open`: `engine.ContentKind` has no String method, and the engine's
production code stays as it is); the kind check after the switch is gone. Predicted green: all 19
subtests, and the alsapcm and playback packages whole, and so they ran. Four controls, each alone on the
fix: the DSD branch back at a From other than 0 reddened the two rows of DSD content at 0; PCM's mark
checked by its kind alone, the two PCM rows of another rate and the 4,000 Hz row with its old refusal; PCM's
check made at a From other than 0 alone, the two rows of PCM content at 0; PCM's check moved below the
switch, the 4,000 Hz row alone, refused again. Each red was the predicted rows, at :420, in the predicted
words. An empty DSD replacement under a mark is left as it is: open.go's range check (`o.from >= f.Frames`,
0 ≥ 0) fails its Start before `openNativeContent` can judge it.

### One mark for the whole-byte test

`TestARelativeNativeSeekLandsOnAWholeByte` took its mark after the seek refused at the exact end and waited
for one note of an absolute seek from it; that seek's note follows its reply, so it could land after the
mark and be counted for the 796 seek's. The test runs `ordinary` and `held` (as `TestARepeatedSeekMovesItsTarget`
does): `held` holds the refused seek's note until after the late mark, and the 796 seek's admission until
after the read. Over the late mark, `held` failed in 1 run of 1 and 20 of 20, each time `796, a whole byte
down: the position reads {Occurrence:1 Frames:16 RateHz:1 Measured:0001-01-01 00:00:00 +0000 UTC}, want
792`, and `ordinary` passed 20 of 20. The fix counts both absolute seeks from one mark taken before the
refused seek: `held` passed 100 of 100, `ordinary` 200 of 200 at GOMAXPROCS=1 and 200 of 200 at 16. The
control, the late mark and its one-note wait put back in `held` alone, failed `held` on the same assertion
and words, `ordinary` green.

### Released runs against the kernel's cut

`TestNativePlaybackSeeksThroughTheEngine` sized a released run's content from that run, so a release that
wrote content past its cut passed. The stand-in, never committed: the track-change release writes the 64
frames after the cut as content, as a tail write, before the tail (sink_dsd_writer.go's release branch).
Over the old test, with it in place, all 11 rows passed, as predicted. The test now takes the cut
(`markCut`: the bytes the kernel was given, while the writer waits on the DAC with no time granted, at the
end of `heard` and in the successor row before its seek) and expects the prefill, the content up to the
cut, and the tail (`cutFrom`). On that commit, before any clean run, the stand-in failed every run a
track-change release cut, in both channels, at each row's `sameRun` line, as predicted: each run 256 bytes
too long natively and 128 as DoP, first differing where the content past the cut begins (byte 105,840
after 100 ms heard, 599,760 after 1.5 s), the content's own bytes there against the tail's 0x69. "while
paused" (an immediate release) and every run at the target stayed green. Without it, all 11 green.

### The console's words

The Player page's help said the bar seeks within PCM "(not within DSD)"; it says now that the bar seeks
within PCM and within DSD the player plays natively or as DoP, not within DSD it converts to PCM. The
scrubber named the converted-DSD reason on any DSD track the state did not seek, one-bit DSD included; it
names it now only on DSD that is not one-bit (`t.bits !== 1`). Each went red first in its test
(`TestThePlayerPageOffersNoDSDControl`, which reads the help from the template; the harness case of
`TestTheConsoleSaysTheBridgeSeeksAllButConvertedDSD`, run through its Go wrapper and not skipped), in the
predicted words, then green, and red again with its old line put back, alone.

### Corrections to the entry of 2026-12-09

Three of its lines, checked first against the logs of the runs it records, which bear each out: the
797-bit golden's two rows failed from byte 99, since the test tries bytes 0 and n − 1 for a golden under
4,096 bytes; the deadline's seek row stopped at its wait for the release; and control 2's red was the
position sent before the cutoff (45 s), the retiring position after the cutoff (41 s) lying outside the
cutoff's bound with the change or without it.

### Caps

Lines added and removed against the base, each within its cap: open.go 23 (24), nowplaying.js 2 (2),
output.html 2 (2), no other production file; playback_seek_native_test.go 82 (101),
seek_native_test.go 31 (52), bar_harness.mjs 5 (5), player_output_page_test.go 11 (12); player.md 2 (2),
its long form 2 (5); this record 105 (127), the corrections 6 (7).

### Limits

A seek made while the kernel holds the next track's head plays that head, then the tail, then the target,
as a Next plays it before the next track; the engine shows the track sought throughout. This holds for
uninterrupted native or DoP playback whose track-change release succeeds. A seek while paused is different:
it releases at once (`ReleaseImmediate`, transport.go:723; a track change only for a seek that plays on,
:730-733, a paused seek's intent being Pause, :253-254), writes no tail, and plays nothing until Play
(`TestNativePlaybackSeeksThroughTheEngine`'s "while paused", playback_seek_native_test.go:703-736). A
seek's latency is still the reopen's and the prefill's, converted DSD is still not sought, and the
console's handover is as it was.

The gate and the stand-in's last replay run on this record's commit, the round's last.
