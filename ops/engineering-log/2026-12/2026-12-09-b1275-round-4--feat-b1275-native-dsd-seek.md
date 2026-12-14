## 2026-12-09 — B1275, round 4: a seek's refused continuation fails its Start and stops on its entry

Branch `feat/b1275-native-dsd-seek`, from `5be7cfa45b6a34e7bde745a007794002fed0d7d9`, the head the entry
`2026-12-09-b1275-round-3--feat-b1275-native-dsd-seek.md` records. Commits: `94595abc` (the tests, red),
`2cd4b749` (the fix and its rule), and this record's. Every run: Linux amd64, Go 1.27.5, the tags
`ts_omit_webclient,ts_omit_debugeventbus`, `-race`, `-count=1`, TMPDIR on disk. Each prediction was written
before its run, with its test, line and words; every one held as written.

### Premises

Each was read again at the base and held, with these corrections, none of which changed an edit: the test files
that call a seek are 13, not 15 (below); `refuseDecode` is open.go:297, inside the cited :295-303; `skipAtStart`
has its doc from transport.go:1357; check_test.go's seek is at :343, and successor_fault_test.go holds one more,
at :339, a seek that refuses nothing at its continuation. What held: `Backend.Start` returned `s.start`'s answer
as it was (playback/backend.go:1089); a first occurrence's refusal is an `*engine.Unplayable` (session.go:650-653)
and a From's failure a plain error (:654-658); the Details are reported before the DAC opens (:665-688); the
DAC's transport refusal (:695-698); every content refusal of `open` is set on `o.refused` (open.go:166-260); and
`startDone` faults a native session, skips an entry whose error holds an `*Unplayable`, and stops on any other
error (engine transport.go:1326-1355).

### The skip that was

Under a seek's mark, `open` refused content it could not play as it refuses any first occurrence: the
resolver's answer (the file gone), no bytes, the decoder's refusal, the first read's (at its end or not), DSD's
admission and policy, and, once the device was offered, the DAC's transport. Start answered an
`*engine.Unplayable`, and `startDone` skipped the entry. So since B674 a seek on a PCM track whose file was gone
or emptied skipped to the next entry when one followed, the seek answered once that entry started; now
playback stops on that entry. A native or DoP continuation already faulted on its entry (`startDone` asks
`s.native()` first), and this round changes only that fault's words. No existing test pinned the skip:
`git grep -nE 'Seek(Absolute|Relative)\(' -- '*_test.go'` names 13 files, and none of their seeks has a
continuation the real backend refuses (the alsapcm tests seek content that is there, or converted DSD the engine
refuses before any Start; the engine's tests run on its fake; openhome's and cmd/bridge's on stand-ins).

### A seek's refused continuation

Red over the unchanged backend (`94595abc`), as predicted, word for word:
- A, a decoder's refusal, playback_seek_native_test.go:436: `a start from 800 under {Kind:1 RateHz:44100}: player: unplayable: unsupported_layout: sample rate 1411200 Hz is not supported, want a failure that is no refusal`
- B, no bytes, :436: `a start from 800 under {Kind:1 RateHz:44100}: player: unplayable: no_audio_frames: the content is 0 bytes, want a failure that is no refusal`
- C, no frames at 0, :436: `a start from 0 under {Kind:1 RateHz:44100}: player: unplayable: no_audio_frames: the decoder found no audio frames, want a failure that is no refusal`
- E, a declared frame missing at 0, :436: `a start from 0 under {Kind:1 RateHz:44100}: player: unplayable: truncated_or_corrupt: WAVE data ends before declared frame count, want a failure that is no refusal`
- F, DSD the policy does not play, :436: `a start from 800 under {Kind:2 RateHz:2822400}: player: unplayable: dsd_off_by_choice: DSD is off by the DAC's choice or the bridge's default, want a failure that is no refusal`
- D, the file gone, :458: `a start from 800 under {Kind:2 RateHz:2822400} with its file gone: player: unplayable: missing_file: the file is gone, want a failure that is no refusal`
- T, a transport the DAC does not take (the 24-bit replacement on a DAC that takes S16_LE alone), :483: `a transport the DAC does not take, from 800 under a mark of PCM at 48000 Hz: player: unplayable: transport_not_supported: the DAC takes 24-bit PCM at 48000 Hz in none of S24_3LE, S24_LE, S32_LE: alsapcm: card 5 device 0: hw_refine: parameters_not_supported: the hardware does not take S32_LE, 2 channels, 48000 Hz: it offers S16_LE, 2 channels, 44100..384000 Hz, want a failure that is no refusal`
- G, through the engine on the real backend (`TestASeeksContinuationWhoseFileIsGoneStopsOnItsEntry`), playback_seek_paths_test.go:312: `a seek whose continuation's file is gone: <nil>, want backend_error` (the engine had skipped to b)

A to T are rows and subtests of `TestANativeFromTheContentCannotTakeFailsTheStart`. Green throughout: its 19
subtests from before, `TestPlaybackRefusesBeforeAnyContentPlays` (an unmarked Start's refusals, "no frames"
among them), `TestPlaybackRefusesAFromItCannotTakeAsAFailure`, and the engine's `TestASeekWhoseStartFailsStops`
and `TestANativeSeeksFailedStartIsABackendFaultWithNoSkip`.

The fix (`2cd4b749`) sits at one place, `Backend.Start`'s return: under a mark (`req.Seek.Kind != 0`) an
`*engine.Unplayable` the session's start returns, direct or wrapped, is answered as `player backend: the session
could not continue its occurrence from frame <From>: <reason>: <detail>`, a plain error that wraps none; an
unmarked Start answers as before, and `open` is unchanged. The engine's contract comment says so beside Start's
`*Unplayable` and beside the From's sentence. With it every case is green, each logging a plain error:
- A: `a start from 800 under {Kind:1 RateHz:44100}: player backend: the session could not continue its occurrence from frame 800: unsupported_layout: sample rate 1411200 Hz is not supported`
- B: `a start from 800 under {Kind:1 RateHz:44100}: player backend: the session could not continue its occurrence from frame 800: no_audio_frames: the content is 0 bytes`
- C: `a start from 0 under {Kind:1 RateHz:44100}: player backend: the session could not continue its occurrence from frame 0: no_audio_frames: the decoder found no audio frames`
- E: `a start from 0 under {Kind:1 RateHz:44100}: player backend: the session could not continue its occurrence from frame 0: truncated_or_corrupt: WAVE data ends before declared frame count`
- F: `a start from 800 under {Kind:2 RateHz:2822400}: player backend: the session could not continue its occurrence from frame 800: dsd_off_by_choice: DSD is off by the DAC's choice or the bridge's default`
- D: `a start from 800 with its file gone: player backend: the session could not continue its occurrence from frame 800: missing_file: the file is gone`
- T: `a transport the DAC does not take, from 800 under a mark of PCM at 48000 Hz: player backend: the session could not continue its occurrence from frame 800: transport_not_supported: the DAC takes 24-bit PCM at 48000 Hz in none of S24_3LE, S24_LE, S32_LE: alsapcm: card 5 device 0: hw_refine: parameters_not_supported: the hardware does not take S32_LE, 2 channels, 48000 Hz: it offers S16_LE, 2 channels, 44100..384000 Hz`
- G: `a seek whose continuation's file is gone: player: start: backend_error: the backend could not start the session (player backend: the session could not continue its occurrence from frame 132300: missing_file: the file is gone)`

Every words check passed, and so did G's: the stop on a's entry, nothing skipped, the two Starts a's first and
its continuation from frame 132300 under PCM at 44100 Hz (failed with no refusal), one open of the device. The
alsapcm package and every package under internal/player passed whole.

Three controls, each alone on the fix, each restored with the tree clean after, every guard green under all:
- the conversion removed: the eight cases red at their lines in the red run's words, the same lines character for character;
- the conversion wrapping the refusal (`%w`): A to T red at :436, :458 and :483 as `...: player backend: the session could not continue its occurrence from frame <From>: player: unplayable: <reason>: <detail>, want a failure that is no refusal`, and G red at :312 with `<nil>, want backend_error`, the engine finding the wrapped refusal and skipping;
- the conversion keeping no reason or detail: only the words checks red, at :440 five times, :462, :487 and paths :316, each `... could not continue its occurrence from frame <From>, want its words "<reason>: <detail>"` (T's `"transport_not_supported: the DAC takes 24-bit PCM at 48000 Hz in none of "`, G's `(... from frame 132300), want its words "missing_file: the file is gone"`); every no-refusal check, G's stop and its two Starts green.

### Caps

Against the base, lines added plus deleted: internal/player/playback/backend.go 13 (16);
internal/player/engine/backend.go 7 (7); internal/alsapcm/playback_seek_native_test.go 72 (80);
internal/alsapcm/playback_seek_paths_test.go 47 (55); .claude/rules/player.md 2 (2);
ops/History-rules-player.md 2 (4); this record 87 (120); every other path 0 (0). No room move was needed
(player.md is 99,886 bytes).

### Limits

Round 3's limits stand, except F, which is Part F's; its disposition is in Part F's record. One is added:
- A refused continuation stops. A seek whose continuation is refused stops playback on the entry sought and plays no other; since B674, such a seek on a PCM track skipped to the next entry when one followed. A native or DoP continuation already faulted on its entry, and the round changes only that fault's words. A seek can come while the track is still Buffering, before its first audio, so a PCM continuation that fails then ends a cast there. An ordinary start, with no seek, still skips an entry whose file is missing.

The refusal part's gate runs on this record's commit, the refusal part's last; Part F's commits follow it.
