## 2026-12-20 — B1041 PR 2b: the player's local history, sampled by the backend and owned by the engine, inactive

### Scope and posture

B1041 PR 2b adds the parts of the player's local history that do not need the identified-history writer: the boot
opt-in `output.player.localHistory`, the contract's sentences on an event the bridge's own player records, the
binding a library open hands the player, the backend's samples of what each occurrence was heard for, and the
engine's plays, sealed once and written in order by one worker to a sink the engine is given. Production capture
stays inactive, an explicit `true` included: nothing reads the opt-in, and serve gives its engine no history sink
(`engine.Config.History` is nil), so no play is opened and no worker starts. The writer stays reserved pending
B1457: outside `internal/manifest`, `InsertIdentifiedHistoryBatch` has one production call, at
`internal/api/history_identified.go` line 227, through the `identifiedHistoryStore` interface inside the
unexported `handleIdentifiedHistoryBatch`, which no production code calls, no route serves and capture never
reaches; that chain is the one its inactivity sweep (`TestDurableHistoryWriterIsUnreachableInProduction`)
permits, and the sweep is unchanged. The schema stays v64, `ProtocolVersion` stays `1`, no capability key is
advertised and no route is registered. Every behaviour below is shown through test implementations of the sink and
the engine's seams; none is production evidence of capture.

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
  order, an occurrence's before its successor's Audible and the release's acknowledgement. The teardown sends each
  PCM or converted occurrence's last from one measurement of each sink after its cleanup, once the reporter has
  ended, so it can be an occurrence's first positive sample, with no Audible, and come after its session's fault;
  and a first Write the sink holds can give a positive sample before its occurrence's Audible.
  `TestHistoryCrossings` pins it.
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

### Round 2

Three fixes to the history's order on its dormant path, and seven smaller corrections. Capture stays inactive:
nothing reads the opt-in, serve gives its engine no sink, `InsertIdentifiedHistoryBatch`'s reservation is as it
was, and no served byte or `ProtocolVersion` changes.

- `c6c1fabb`: an occurrence whose crossing its session accepted keeps its play past a Delete. The backend sends an
  Audible and its occurrence's first sample as two callbacks, and a Delete the owner admitted between them made
  `histEligible` refuse the play of an occurrence its own session had heard, so the choice above, that an entry
  removed after it was heard keeps its play, held only for a play already open. `histEligible` now takes an
  occurrence at `stageAudible` in that session, whatever edits followed, and nothing else: a successor deleted too
  late to cut, its Audible refused (`ReasonRemovedAudible`), still makes no play. Both deletion cases of
  `TestHistoryOwnership` hold the release's acknowledgement (`holdReleases`) through the sample, so the session is
  still there to count it.
- `786233c1`: a sample received at or past its session's release deadline is refused. The deadline only posts a
  message, so until the owner took it a late sample still opened and extended plays. `events.Heard` stamps each
  sample on the clock the deadline is on as the backend's callback enters the engine, and `onHeard` refuses one
  stamped at or past the deadline before it touches a play, the carried play's continuation included. The owner's
  time is not the test: a sample received before the deadline that waits in the mailbox past it still counts.
  `TestHistoryReleaseDeadline` pins both halves, the second by holding the owner at its note with the sample
  queued behind it.
- `61f883ae`: a play sealed while an earlier play a seek carries is open is held, with those sealed after it,
  until that play seals, and then follows it to the worker. At a seek's teardown the target's play stays open for
  the session that starts at the target, while a successor first measured at that teardown was sealed and queued
  at once, so the sink received it before the play heard before it. `seal`, the one operation every path that ends
  a play takes, now orders them, whichever path seals the carried play: its session's release, heard again or not,
  a binding that differs, a successor's crossing, or the seek dropped. A held play keeps the place it took at its
  first evidence, so the bound does not grow, and a play opened with every place taken is refused for good, as
  before. `TestHistoryOrder` pins each path with two places; the binding that differs has three, since a and b
  still hold two as the replacement's play opens, which two places would refuse or admit by whether the worker had
  refilled an ID yet.
- `93f790a5`: the backend samples only while the engine keeps a history. `heardLocked` measured each sink before it
  asked whether anything takes the sample; each session now starts with `SessionOptions.History` set while the
  engine's `Config` has a sink, and with it unset the backend neither measures nor calls back, from the first step
  through the release's teardown (`TestHistorySignal`; and `TestHistoryCrossings`' case with the history off, which
  now keeps the bindings production keeps, turns sampling off by the signal alone and counts, both ways, the
  samples and each sink's measurements: 0, 1 and 1 off, 3, 2 and 2 on). `HistoryEvents`' doc now says what the
  backend sends, as the samples' bullet above does. The worker makes no event ID once the drain's end has closed
  admission; the abandonment case joins the held write and the worker before it counts the attempts and the IDs
  left (62 of 64: neither ended play refilled one); and the replaced-file fixture reads a file's identity through
  an open handle, as the library's open does, never by its path, which on Windows names whatever file stands at
  that path when it is compared.
- `f3b54bc8` corrects the worker's comment, which read as if its context's end closed admission: the drain and an
  owner panic both close admission first, and the worker refills an ID until its context ends.
- `b4f6cef5` moves the ALAC edit list's long form from `.claude/rules/player.md` to its History file, its line
  keeping its title and its Don't sentence: the file had 67 bytes of its budget left, and the local history's line
  grows by 51. `verify_moves.py` against the commit before it passes, the one block moved.
- The documents' commit corrects two sentences of this entry, on the samples' order and on what calls
  `InsertIdentifiedHistoryBatch`, and states these rules: the line in `.claude/rules/player.md` adds a sample
  received at or past its release deadline to what is not counted, and its long form the rest.

The first three fixes' tests ran red first, `-count=1 -v`, on the head before each fix: `TestHistoryOwnership`
in its new Delete case alone ("a Delete after the Audible lost its play: the sink has [], want one play of 1 s"),
the too-late successor green; `TestHistoryReleaseDeadline` in its three cases received at or past the deadline
("the plays heard [3] s, want [] s", then "[3] s, want [1] s" twice), the case received before it green; and
`TestHistoryOrder` in all five ("the sink received [Album/b.flac 0.5s Album/a.flac 12s], want [Album/a.flac 12s
Album/b.flac 0.5s]"). The fourth commit's tests were written with its code, and controls 5 to 7 show them red.

Seven controls on `93f790a5`, each a single change predicted in writing first, run with the history tests of its
package under `-race`, restored with git and run again green; each failed exactly the case predicted and nothing
else among them:

1. `histEligible` without the accepted crossing's exception: the Delete case ("a Delete after the Audible lost its
   play").
2. `onHeard` without the deadline's refusal: the three cases at or past the deadline, the one before it green.
3. `seal` holding nothing (its search for a play to wait for made `false && …`): all five `TestHistoryOrder`
   cases, the sink receiving b before a.
4. The deadline judged at the owner's time, `e.clk.Now()` in place of the receipt's stamp: only the case received
   before the deadline and taken after it ("the plays heard [1] s, want [3] s").
5. `heardLocked` without `SessionOptions.History`'s check: only the off case ("history false: 3 samples, and the
   sinks measured 2 and 2 times; want [0 1 1]").
6. The Start without `History`: only `TestHistorySignal` ("with a sink true, the session's History is false").
7. The worker making an ID after its context ended: only the abandonment case ("64 event IDs made ahead after both
   plays ended past the drain, want 62").

Before the documents' commit the history tests of both packages ran green under `-race`; the gate on the head that
carries this section is in the PR's description.

### Round 3

Two fixes, to when a history sample is received and to the fixture of the deadline's refusal cases. Capture stays
inactive: nothing reads the opt-in, serve gives its engine no sink, `InsertIdentifiedHistoryBatch`'s reservation is
as it was, and no served byte or `ProtocolVersion` changes.

- `b12bb202`: a sample read before its release deadline counts ahead of whatever closes the history on that
  deadline. `786233c1` stamped a sample as the backend's callback entered the engine and posted it in a second
  step, so a sample read before the deadline could reach the owner behind the deadline's timer, a Release
  unconfirmed at its context's end or a late `Events.Released`. Each of those closes the history (`releaseDeadline`,
  directly or through `ackAt`), and the sample then found its play sealed and counted nothing. A sample is now
  received at its reading of the clock, made under an engine-wide sender lock that `Heard` holds from that reading
  through its post, and each sender of a message that can close a history at or past its deadline holds the same
  lock across its reading and its post: the deadline's timer, the Release call's answer and `Events.Released`. A
  callback that enters `Heard` before the deadline can wait for the lock until after it, and is then received after
  it and refused. `Heard`'s, `onHeard`'s and the test's docs say so. The lock is a channel of one rather than a
  mutex, so a sender waiting for it is durably blocked as `testing/synctest` counts it. It covers a reading and a
  post alone, the owner never takes it, and `post` still ends its wait when Run ends. Among the calls only a
  Release's answer takes it, since no other call's answer closes a history: `spawn` sends that answer at its
  reading (`stamped`) once the goroutine no longer counts, as B526 requires of every last message.
  `closeHistory`'s other callers need no lock: `acked`, an acknowledgement before the deadline, comes through the
  Release's answer or `Events.Released`, both under it already, and `finish` is the shutdown's end, on the owner.
- `867078cd`: the three refusal cases of `TestHistoryReleaseDeadline` pass the deadline only once it is armed.
  `stopping` waited only for the backend to see the release, which `spawn` starts before the owner arms the
  history's deadline timer. The case's `Skip` could then run first, and the timer, armed at a time already due,
  would fire at once and close the history before the sample came, so the cases could pass without the cutoff. The
  helper now also waits for the owner's note of the Stop, which the owner records in the dispatch step after
  `releaseSession` armed both timers (the call's context's and the history's deadline); a Stop is never parked.
  `TestHistoryOrder`'s wait for a seek's release has the same gap, but nothing moves the clock inside it, so it is
  unchanged.

The receipt's three new cases in `TestHistoryReleaseDeadline`, one per sender, each run in a `testing/synctest`
bubble. After the Stop's note and `synctest.Wait`, a one-shot hook in the fake clock (`catchNow`), taken and
consumed under the clock's mutex and run once that mutex is let go, holds `Heard` right after its reading: the only
reader of that clock left running. The competitor then runs on a goroutine of its own (the deadline's timer
through `Advance`, a Release answering `ErrReleaseUnconfirmed` as its context ends, or a late `Events.Released`
after `Skip`), and a second `synctest.Wait` returns once every other goroutine of the bubble is durably blocked.
Without the lock nothing blocks the competitor's post, so by then the owner has handled it and the competitor has
returned. With the lock, the competitor waits on the lock's channel, its message unhandled and its goroutine not
returned. The same wait reaches either outcome, and no sleep, poll or timeout decides between them. The case
requires that a competitor which returned had its message handled, then lets the sample go, waits for the
competitor's message to be handled and for the competitor to return, and requires the play to have heard 3 s.

Red first at `8770e69b` under `-race`: run alone 20 times, the three new cases failed in every run ("the plays
heard [1] s, want [3] s"), and in one run of the whole test the four cases before them passed; all seven passed in
20 of 20 at `b12bb202` and at `867078cd`. The fixture's baseline at `8770e69b`, with `onHeard`'s refusal removed and
its session lookup kept: the three refusal cases failed in 20 of 20 ("the plays heard [3] s, want [] s", then
"[3] s, want [1] s" twice), so the window was real in the code but not reached in those runs.

Controls on `867078cd`, each predicted in writing first, run `-race -count=20 -v` on `TestHistoryReleaseDeadline`
and restored with git. Each failed exactly what was predicted, in every run, and nothing else:

1. No sender lock (`sendAt` reading and posting without it): the three new cases ("[1] s, want [3] s").
2. The lock in `Heard` and the deadline's timer alone, with the Release's answer and `Events.Released` reading and
   posting without it: the Release's case and `Events.Released`'s, the timer's green. With only the Release's
   answer outside the lock, the Release's case alone failed; with only `Events.Released` outside it, its case
   alone.
3. `onHeard` without the deadline's refusal: the three refusal cases ("[3] s, want [] s", then "[3] s, want [1] s"
   twice), the four others green.

The two commits add 53 lines of production Go and remove 14, and add 91 lines of tests and remove 7. The gate on
the head that carries this section is in the PR's description.
