## 2026-12-09 — B1275, round 4: a seek that plays releases as a Stop does (limit F)

Branch `feat/b1275-native-dsd-seek`, from F0 `1790853d`, the head the refusal part of round 4 ended on (its
record `2026-12-09-b1275-round-4--feat-b1275-native-dsd-seek.md`; no revert was needed). Commits: `c376a6ce`
(the tests, red), `f836dc9d` (the fix), and this record's. Every run: Linux amd64, Go 1.27.5, the tags
`ts_omit_webclient,ts_omit_debugeventbus`, `-race`, TMPDIR on disk. Each prediction was written before its run;
every one held as written.

### The mechanism

A seek that plays releases its native session through `releaseSession`, which asked a track change for any
intent to play (transport.go:730-733 at `5be7cfa4`), a seek's included (the ledger marks a seek's release,
`seek: o.seek != nil`, :678). A track change plays out what the kernel holds and then the plan's tail
(sink_dsd_writer.go:69), so when the kernel held the next track's gapless head as the seek came, the DAC played
that head, then the tail, then the target. Round 3's record named it a limit:

> A seek made while the kernel holds the next track's head plays that head, then the tail, then the target,
> as a Next plays it before the next track; the engine shows the track sought throughout. This holds for
> uninterrupted native or DoP playback whose track-change release succeeds.

No test caught it: the successor row ("with a successor buffered behind the track") let the DAC play 100 ms of
a 1.5 s track, so the kernel held a's content alone and b's head was still in the sink's ring, which every
release drops. The new row, "with the next track's head in the kernel", plays 1.4 s of a with a and b whole in
the sink, and logs the window: `given 1128960 bytes, played 987840, b from byte 1059112`, so 69,848 bytes of b
(8,731 frames, about 99 ms) were in the kernel and none played. What the DAC heard of the released run is what it
had played when the release began, by production's order and the fake's (lines at `3021919f`): `session.release`
calls each native output's `BeginRelease` under the session's lock (session.go:1918-1931) before the Releasing
seam the test waits on (:1943-1946), and an immediate release cancels the writer's wait there (sink_dsd.go:1038-1046;
`interrupt`, :358-361, cancels the context the writer's wait takes, and a write begun after it starts cancelled,
sink_dsd_writer.go:320-325), so the cancel comes before the test lets the DAC play; and the fake kernel's waiting
poll returns its context's error before it plays, a grant arriving with it (fake_test.go:487-491), `free` moving no
clock (:656-662).

### Red first

Over the unchanged engine (`c376a6ce`), as predicted, word for word, exactly this set:
- `TestANativeSeekPlaysTheTrackHeardFromItsTarget`, native and DoP: `the seek's release asked [1], want a stop's (ReleaseImmediate)`
- `TestASeekBetweenASuccessorsTransportAndItsAudible/a_PCM_track_heard`: `the seek's release asked [1], want [0]`
- `TestASoughtNativeSessionsRetiringPositionCountsFromItsTarget`: `the releases asked [1 1], want the seek's immediate release, then the next's track change`
- `TestNativePlaybackSeeksThroughTheEngine`, the released run carrying the tail, in both channels: forward, forward as DoP, twice in a row, the successor row, the Stop row and the seek whose cleanup fails `... 141120 bytes, want 105840; they first differ at byte 105840: 69 69 69 69 69 69 69 69, want `; back and relative `635040 bytes, want 599760`; the new row `599760 bytes, want 564480`
- the five playing table rows' heard bytes, the DAC hearing all of the first run (e.g. forward `the DAC heard 1059112 bytes; want the 70560 of the first run it had played when the seek came, then all 776872 of the target's`), and the new row's `the DAC heard 2329192 bytes; want the 987840 of the first run it had played when the seek came, nothing from b's head at byte 1059112, then all 1129672 of the target's`

Green: `TestANativeSeekWhilePausedStaysPausedAtItsTarget`, `TestNativeNavigationRelease`,
`TestANativeSeeksUnconfirmedReleaseSaysSo`, `TestANativeSeeksFailedStartIsABackendFaultWithNoSkip`, and the
rows "a Next, released as a track change", "while paused" and "a Next whose release's cleanup fails".

### The fix

`f836dc9d`: inside `if then == IntentPlay`, the cause stays navigation (`ReleaseNavigation`) and the mode becomes
a track change only where the retiring ledger is no seek's (`!s.retiring.seek`). A seek that plays now releases
as a Stop does (`ReleaseImmediate`): what the kernel holds is dropped, the run ends with no tail, and the DAC
hears of it only what it had played. A Next, Previous, PlayID and PlayIndex are track changes as before. The
three packages (engine, alsapcm, playback) pass whole; `TestNativePlaybackSeeksThroughTheEngine` passed 20 of 20
at GOMAXPROCS=1 and 20 of 20 at 16 (240 subtests each), the seek whose cleanup fails answering `fault` with one
open and one start every time.

Alternatives, each with its cost (named B to E after the fix chosen):
- B, cut the successor out before a track-change release: `Sink.Cut` answers false once a frame of the cut is the kernel's, and the head this limit concerns is already there, so it fixes nothing in the window it is for.
- C, a release that plays to the occurrence's end and drops the rest: a new release mode in the native sink (ALSA's DRAIN plays all the kernel holds, never to a frame), production code in the guarded ALSA backend and a qualification version.
- D, refuse a seek while a successor's head is in the kernel: a refusal (`seek_unavailable`) in a track's last 200 ms or so whenever a successor is buffered, in place of the head heard.
- E, keep the track change and say so, as round 3 did: the DAC plays the next track's head and 100 ms of tail before the target while the engine shows the track sought.

### Controls (each alone on `f836dc9d`, the three packages whole, restored with `git checkout --`, the tree clean)

- N1, `if !s.retiring.seek {` → `if true {`: exactly the red run's set in its words (16 failing tests and subtests, 29 failure lines, identical and in order, by script).
- N2, `if !s.retiring.seek {` → `if false {`: `TestNativeNavigationRelease`'s next, previous, seekid and seekindex `DSD navigation did not select TrackChange`; `TestASoughtNativeSessionsRetiringPositionCountsFromItsTarget` `the releases asked [0 0], ...`; "a Next, released as a track change" `the run a Next released, channel N: 105840 bytes, want 141120; they first differ at byte 105840: , want 69 69 69 69 69 69 69 69` and `the DAC played 494632 of the 635752 bytes it was given; a track change plays every one`; "a Next whose release's cleanup fails" the same 105840 and 141120. Every seek row and both paused guards stayed green, and nothing else went red.

### Residuals and limits

- DROP cannot recall what snd-usb-audio has already queued (about 20 ms, `output.md`'s verdict bullet), so a seek within that distance of a track's end can still let that much of the next track's head play.
- A bare stop: a seek asks for no tail of its own, so a DAC that clicks or rings at a bare stop (PROTOCOL.md's `dsdSilence` section names one) does so at a seek too. No hardware check was run.
- A tail the sink had already begun at a track's natural end is cut where the release finds it, as a Stop's is; a test row for that window is follow-up B1308.
- A Next made while the kernel holds the next track's head plays that head, then the tail, then the next track from its start, as it has since native playback began; it is follow-up B1317.

The guarded test file (internal/alsapcm/playback_seek_native_test.go) stays covered by qualification version 67,
and no guarded production file changed (transport.go is no guarded path).

### Caps

Part F's share, against F0: internal/player/engine/transport.go 7 (10);
internal/player/engine/seek_native_test.go 21 (26); internal/alsapcm/playback_seek_native_test.go 124 (130);
.claude/rules/player.md 2 (2); ops/History-rules-player.md 4 (4); this record 78 (100). No room move was needed
(player.md is 99,943 bytes).
