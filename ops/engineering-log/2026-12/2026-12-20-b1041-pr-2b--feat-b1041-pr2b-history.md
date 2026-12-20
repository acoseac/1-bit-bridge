## 2026-12-20 — B1041 PR 2b: the player's local history, sampled by the backend and owned by the engine, inactive

### Scope and posture

B1041 PR 2b adds the parts of the player's local history that do not need the identified-history writer: the boot
opt-in `output.player.localHistory`, the contract's sentences on an event the bridge's own player records, the
binding a library open hands the player, the backend's samples of what each occurrence was heard for, and the
engine's plays, sealed once and written in order by one worker to a sink the engine is given. Production capture
stays inactive, an explicit `true` included: nothing reads the opt-in, and serve gives its engine no history sink
(`engine.Config.History` is nil), so no play is opened and no worker starts. The writer stays reserved pending
B1457: no production file references `InsertIdentifiedHistoryBatch`, and its inactivity sweep
(`TestDurableHistoryWriterIsUnreachableInProduction`) is unchanged. The schema stays v64, `ProtocolVersion` stays
`1`, no capability key is advertised and no route is registered. Every behaviour below is shown through test
implementations of the sink and the engine's seams; none is production evidence of capture.

### What each commit does

- `72001c27`, the opt-in: `PlayerConfig.LocalHistory`, off by default and off for anything but an explicit true; a
  value that does not read leaves the block unread and the player off, naming the setting and quoting no value; a
  block holding the opt-in alone is no empty block, so a save keeps it. The example configuration says it is
  inactive. `TestLocalHistoryOptIn` pins default, true, false, invalid values, clone, save, reload and restart.
- `e2e8f334`, the contract: five physical lines of `PROTOCOL.md` (the feed's attribution, the section's opening, the
  `rendererHistory` row, the writers' transition to protection, the reserved upload's paragraph) and three comment
  lines of `internal/api/history.go`. An uploaded event keeps its uploading device's attribution; an event the
  player records is attributed to the reserved `bridge:engine`, its `deviceId` `6d0a807675ddf5ac` (the first 16 hex
  digits of its SHA-256, as a device token's), its `deviceName` empty, and only where the opt-in is on, which it is
  not in this release. `TestHistoryAdmissionRules` and `TestTheSectionStatesASendersAcceptedChoicesAndItsRecovery`
  pin each sentence and the words each replaces.
- `f2a79dcb`, the binding: the library resolver hands the open the path the index stores, its case kept, and the
  stat of the file that opened (`engine.Binding`, on `playback.Content`), kept by the occurrence apart from its
  content and past its close. `Binding.Same` compares path, file identity, size and mtime, and an unknown file is
  the same as nothing. A stored path that is not its own normalized form binds nothing, and the content opens and
  plays as before. `TestHistoryOpen` pins it.
- `238838a3`, the samples: `engine.HistoryEvents`, an addition to the backend's events as `DetailsEvents` is. A
  sample is a high-water of frames from zero on each sink an occurrence played in, at the sink's logical rate:
  `Played` past the occurrence's start, capped at what it gave the sink but while its Write is under way, where
  `Played` alone bounds it (the fault rule of B903). The reporter takes them in the walk that reports the
  boundaries, from the step's one measurement of each sink, copies them and sends them after the unlock in play
  order: an occurrence's last before its successor's Audible, the fault, Finished and the release's
  acknowledgement. The teardown sends each PCM or converted occurrence's last from one measurement of each sink
  after its cleanup. `TestHistoryCrossings` pins it.
- `b372e85d`, the plays: a play opens at an occurrence's first positive sample on a bound path, from a session not
  closed that may count it (`histEligible`, the crossing's checks), and takes one of 64 places, each an event ID made
  ahead of time. A play's own session alone adds to it, by what its samples rose. A seek carries it: the
  session the seek's target starts continues it on the same file (`Binding.Same`) at the same rate, counted from
  zero again, and seals it otherwise. A play is sealed once, at its session's release acknowledgement, its release
  deadline or the shutdown's end (`closeHistory`, idempotent per session), at its successor's crossing, or where
  the seek that carries it is dropped or its session refused. One worker writes the sealed plays in order, the same
  one again after an error or a panic past a jittered backoff doubling from 100 ms to a minute; `ErrHistoryRefused`
  retires the play and stops capture. The shutdown waits for the worker at most `HistoryDrain` (5 s), then ends its
  context and warns that what it had not written is abandoned, the worker's last line giving the counts; an owner
  panic closes admission and stops the worker.
  `TestHistoryOwnership` and `TestHistoryDrain` pin it.
- `b52d45c1` moves one long form of `.claude/rules/player.md` to its History file to make room, `f10e960c`
  corrects two sentences of PR 1's entry, and `908d764f` states the history in the rules and records it.
- The last commit forwards the samples through `bridge output play`'s event wrapper (`playEvents.Heard`, printing
  nothing), as `TestOutputPlaysEventWrapperForwardsEveryEngineCapability` requires of every capability of the
  engine's Events, with that test's runtime case; the harness's files bind no library path, so its backend sends no
  sample. It also corrects a comment and a case name that had a native occurrence's last sample go with a prefix
  that is not built, and this entry's count of the red run, and condenses three comments of the engine's history
  (its seams, `work` and `drainHistory`), changing no code.

### Choices the change made

- With no place left, or capture stopped by a refusal, a new play is refused, counted and never admitted later; no
  sealed play is evicted.
- A play keeps what its samples counted whatever its Start answered: the ordered Start outcome is not built.
- A faulted play is sealed at its session's release, and a retry of the same entry on the same file starts a new
  play: a faulted play's continuation is not built.
- An entry removed from the queue after it was heard keeps its play, sealed at the release or its successor's
  crossing.
- Neither the reporter nor the owner does storage I/O, entropy or logging on a sample's path: the owner updates
  memory and hands a sealed play to a channel with room for every place, so the send never blocks, and the IDs are
  made at the engine's start and by the worker as it finishes each play. The worker's lines carry counts and
  classes, never a path.

### Not built in this PR

The native and DoP prefix at a native release, without which a native or DoP occurrence's history ends at the
reporter's last sample, its cutoff token and the native Write panic's bound (and the qualification version's move
that change would need); the ordered Start outcome and the first partial Write's case; a maintenance or check hold
ending continuity at its grant; a faulted play's continuation on a plain Play; the remaining seek exits, a late Cut
and a removal after Audible on the native path; the timing comparison with storage blocked; serve's joinable
history lifetime with the store's close after it; the reserved attribution's spoof, display and export checks; and
the test-only tracing and boundary fixtures for the crash evidence. Pending the writer's clearance: the manifest's
row constructor and its call to the writer, serve's caller, activation and checkpoint scheduling, the sweep's
permitted sites, the production cases of the barrier, kill-boundary and serve tests, the control that changes the
reserved attribution, activation wording, and production reds, greens, controls and gate.

### Verification

Each test was written before its code and run `-count=1 -v` against compiling stubs, red on its assertions:
`TestLocalHistoryOptIn` in every case but the unset one, the key not yet a player setting ("lost local history
opt-in"; "want off, naming output.player.localHistory"); the two contract tests on each missing sentence and each
replaced phrase still present; `TestHistoryOpen` ("lost open path: the open bound
"", want the index's "Artist/Album/01 Mixed Case.flac""); `TestHistoryCrossings` in 9 of the 13 cases it had
then ("lost outgoing tail"), green in the other four (a refused Start, no binding, a native occurrence at its
release, an observer that panics at the release), its fourteenth, the history off beside on, added after that run
and never run red; `TestHistoryOwnership` in 5 of its 6 cases ("one play became two", "seek merged replacement"),
the green one asserting that nothing makes a play; and `TestHistoryDrain` in all 6 ("final missing at shutdown").

Three one-line controls on the committed heads, each predicted in writing first, restored with git and rerun green:

1. At `238838a3`, `internal/player/playback/history.go`: `played = min(played, o.written)` made `played = played`
   failed 5 of `TestHistoryCrossings`' 14 cases ("predecessor exceeded accepted frames: occurrence 1 heard 1470000
   frames of the 1452000 it gave its sink"; "the tail once: got ["heard 1 2.05" "heard 2 0.05"], want ["heard 1 2"
   "heard 2 0.05"]").
2. At `b372e85d`, `onHeard`'s delta `smp.Frames - p.last` made `smp.Frames` failed the 4 cases predicted
   ("the play is {… Frames:529200 …}, want {… Frames:176400 …}"; "seek counted twice: the play heard 17.5 s, want
   13 s"; "seek merged replacement"; "the predecessor gained time after its successor's crossing: a heard 5 s and b
   1.25 s, want 5 and 1"), `TestHistoryDrain` green.
3. At `b372e85d`, the session check `p.seg != id` made `p.seg == 0` failed only the stale-sample case predicted
   ("stale token added time: the play heard 22 s, want 10.5 s").

Before the documents' commit, on Linux amd64 under Go 1.27.5: the engine package green under `-race` twice
(about 33 s each), the two engine history tests under `-race -count=5`, and the library, playback, config, api and
statewire packages green; `go vet` green for every package that imports the changed ones. The gate's `make check`
at `908d764f` then failed `TestOutputPlaysEventWrapperForwardsEveryEngineCapability`, whose source half found
`playEvents` neither forwarding nor exempting `engine.HistoryEvents`; the last commit forwards it, and the full gate
ran on that head and is in the PR's description.
