## 2026-12-09 — B1275: the player seeks within native DSD and DoP

Branch `feat/b1275-native-dsd-seek`, from main `a03c6a40f631cd97dd9e1ff448d33721fcf7d36d`. Commits:
`d15e7f20`, the room in `.claude/rules/player.md`; `b1b392a4`, the tests, red over the unchanged code
behind a names-only shim; the change; and this record's. Every run: Linux amd64, Go 1.27.5 (go.mod's),
the tags `ts_omit_webclient,ts_omit_debugeventbus`, TMPDIR on disk.

### The room

`.claude/rules/player.md` stood at 99,991 of its 100,000 bytes at the base. `d15e7f20` moved one entry's
long form out with `scripts/doc-split/move_entry.py --line 143`: the reporter's bullet ("One reporter
goroutine sends a session's events in order, each stage once, and Audible only when the played content
crosses an occurrence's first frame"), its bold prohibition kept whole in the pointer, its long form into
`ops/History-rules-player.md` under "Player backend (B470 PR 4b2)". The file went to 99,221 bytes;
`make docs-check` passed and `verify_moves` proved nothing lost.

### What changed

A seek within a track (`SeekAbsolute`, `SeekRelative`: OpenHome's two seconds-seeks and the console's
`seek`) takes DSD played native or as DoP as it takes PCM: the session that holds the track is released
and, once the release is acknowledged, one starts at the target continuing the occurrence under its ID
(B674's design). DSD the player converts to PCM stays `seek_unsupported`, and the wire word
`timeSeek.dsd` stays `unsupported`, since it covers converted DSD and a client cannot tell the two apart.

- The engine: `ContentKind` and `KindOf` (one bit with codec DSD is native or DoP, codec DSD otherwise
  converted, the rest PCM) and `TimeSeek(kind)`, true for PCM and native DSD; `seekPoint` classifies the
  occurrence sought by its own evidence (its Details, its plan, the transport installed for it), never by
  `session.native()`, which a successor's installation moves before that successor is heard; a native
  target is checked against the length and then rounded down to a whole byte (`frame &^ 7`); the session
  at the target carries the seek's mark (`StartRequest.Seek`); the retiring ledger a seek's release keeps
  takes no report but a fault, its acknowledgement keeps the track heard, and a playing seek whose
  release passes its deadline, or answers `ErrReleaseUnconfirmed` with no fault before it, answers
  `release_unconfirmed`; and the handover's seek from the browser (`seekTo`) carries `IfKind(KindPCM)`,
  a condition `condsHold` takes for no generation, so it still seeks PCM alone.
- The backend: a DSD decoder is positioned only under a mark of DSD at its own rate, at a whole byte
  before its end, its bits counted from From; PCM under a DSD mark, and a seek's continuation the set
  converts (at 0 too, at the open or at its readmission), fail the Start, no converter made; a native or
  DoP first occurrence's Details are reported before Start answers; the reporter's first native position
  counts from From.
- The console: `seekableTrack` by the engine's kinds, so the state's seek and the scrubber follow; the
  handover is as it was (a move to the browser hands over no position within DSD, and a move to the
  bridge seeks PCM alone); the words say the bridge's player does not seek within DSD it converts to PCM.
- PROTOCOL.md's `timeSeek` paragraph: the words and the object stay; the player seeks DSD it plays
  native or as DoP from 0.2.5, the word says `supported` only when it seeks every DSD it plays, and a
  DSD seek reopens the DAC.
- The qualification version moves to 67: the backend's tests under `internal/alsapcm` are guarded paths.

No release mode, tail, prefill, DoP marker or silence byte changed, nothing in `internal/alsapcm`'s
production files or in `dsdconv`, and no Next or Stop report.

### Red first

`b1b392a4` commits the tests over the base's code and a shim of names alone: the engine's kinds, mark,
`KindOf` and `IfKind`, and `dsdTimeSeekWord`, with `TimeSeek` answering PCM alone, `condsHold` comparing
every condition's generation, and the backend as at the base. Predicted in writing before the run, then
run:

- The engine's ten tests failed, as predicted, but one row: `TestASeekBetweenASuccessorsTransportAndItsAudible`'s
  PCM track on its own transport was predicted green and failed on its start's mark (`{0 0}`, want PCM at
  44,100), which only the change sets. Its PCM-heard row failed `seek_unsupported` (the session's transport
  read for the occurrence's), and its converted row passed. `TestConvertedDSDRefusesASeekAndChangesNothing`
  failed on its plan-without-Details rows alone (`seek_unsupported` where `seek_unavailable` is wanted).
  `TestANativeSeeksUnconfirmedReleaseSaysSo`'s three Next rows passed and its three seek rows failed.
- The backend's: `TestNativePlaybackStartsAtItsFromBitExactly` failed on its eleven golden rows (a start
  from byte 1 refused), `TestANativeStartReportsItsDetailsBeforeItAnswers` on its three,
  `TestANativeFromTheContentCannotTakeFailsTheStart` on the three rows that played at the base (DSD
  replaced by PCM, and a continuation the set converts at 0, at the open and at its readmission), and
  `TestNativePlaybackSeeksThroughTheEngine` on its nine seek rows, its two Next rows passing.
- OpenHome's `TestANativeSeekWithinTheTrackIsTheEnginesSeek` answered 803 for native and DoP;
  `TestConvertedSecondsSeek803` passed.
- cmd/bridge's `TestSeekableTrackIsTheEnginesKinds` and `TestTheConsoleSeeksNativeAndDoPAndNotConvertedDSD`
  failed on native and DoP; `TestThePlayersElementSaysWhatASeekTakes` failed too, predicted green, its
  first check now pinning `TimeSeek` per kind; the handover's two tests and `TestAHandoverSeeksPCMAndNotDSD`
  passed, as predicted; `TestEveryCitedTestNameExists` failed on the two renamed tests the rules cite
  (`TestNativeSecondsSeek803`, predicted, and `TestDSDRefusesASeekAndChangesNothing`, not).
- `TestTimeSeekIsInTheProtocol` failed on the paragraph as it was, and the console's
  `TestTheConsoleSaysTheBridgeSeeksAllButConvertedDSD` on its four checks.

### Limits

- The latency is the reopen's: a seek in DSD drains the outgoing run's tail, closes the device, opens it
  again and plays the plan's prefill before the target.
- DSD converted to PCM is not sought, and `timeSeek.dsd` says `unsupported`.
- The console's handover seeks no DSD in either direction: a follow-up item.
