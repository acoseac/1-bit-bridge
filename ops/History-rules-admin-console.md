# Long form: entries moved from `.claude/rules/admin-console.md`

> Moved verbatim from `.claude/rules/admin-console.md` on 2026-11-16 so it stops loading on its own. **These entries are still binding.** The source keeps each one as a single line ending `→ History-rules-admin-console.md`; change an entry here and its line there in the same commit. Each `##` names the section the entries came from.

## Admin console and the web player

- **A restore puts the file back under the root it was trashed from**
  (2026-10-09, backlog B177). `Restore` mapped the stored manifest path
  through `SplitRoot` of the roots configured now. That path is
  `<basename>/…` with more than one root and the path within the root
  with one, so after a collapse `Music/Artist/Album/01.flac` landed at
  `<surviving>/Music/Artist/Album/01.flac` and still reported restored,
  and after a second root was added a file that lived in a top folder
  named like the root landed one level too high. Trash writes a sidecar
  beside the audio file, `.<name>.bridge-root`, holding the absolute
  root `SplitRoot` returned and the path relative to that root. Restore
  builds the manifest path for the root count in force now from that
  pair and takes the destination from `Resolver.Resolve`. A recorded
  root that `EvalSymlinksOrClean` does not match to a configured root
  answers `ErrRootUnavailable` ("the library root this path belongs to
  is not configured") and the file stays in the trash; a renamed root
  path is that refusal. A record that does not parse, or whose root and
  suffix do not resolve back to themselves, is refused as unreadable.
  An entry with no sidecar was written before the root was recorded.
  When its first segment equals the basename of the root the file sits
  under, restore refuses: that segment is either the old multi-root
  prefix or a real folder of that name, and the entry does not say
  which. The same refusal covers a single-root library whose top folder
  is named exactly like the root. When the first segment equals another
  configured root's basename, the older "different library root" refusal
  stays. Otherwise the whole stored path is the path within the root,
  and it is restored under the root the file sits under, through the
  resolver, in the current layout. List still shows a refused entry.
  The cost is that a trash written before this change under more than
  one root, and one whose path begins with its root's name, is put back
  by hand from `.bridge-trash`. The sidecar's name begins with a dot, so
  List and the sweep's byte count skip it, and a successful restore or
  purge removes it before the empty stamp is pruned. The sidecar path
  that is written or removed is the trash directory joined with the
  relative remainder of the sidecar, and a remainder that leaves the
  trash directory is refused. A recorded root that is not an absolute
  path is an unreadable record. A trash whose record cannot be written
  attempts to move the file back. When that move succeeds, the empty
  stamp directory is removed and the entry fails with the record reason.
  When the move back fails, the file stays in `.bridge-trash`, a warning
  is logged, and the entry fails with a reason that says it is still in
  the trash. That result still carries the spelled path and the folder,
  as a completed trash does, so the handler retires the row and rescans;
  a spelling that could not be read is a full scan. A file that came back
  records neither.
  (`TestRestoreAfterARootCollapsePutsTheFileBackUnderTheSurvivingRoot`,
  `TestRestoreAfterARootIsAddedKeepsAFolderNamedLikeTheRoot`,
  `TestRestoreThroughTheAPIFollowsTheRootTheFileWasTrashedUnder`,
  `TestRestoreRefusesAnEntryWhoseRecordedRootIsGone`,
  `TestRestoreRefusesAnEntryRecordedUnderADifferentRoot`,
  `TestAnOldEntryWhosePathStartsWithTheRootNameIsRefused`,
  `TestAnOldEntryThatNamesNoRootBasenameRestoresUnderTheRootItSitsUnder`,
  `TestATornRootRecordIsRefused`,
  `TestAFailedRootRecordMovesTheFileBackAndRemovesTheStamp`,
  `TestAFailedRootRecordWhoseMoveBackFailsLeavesTheFileInTheTrash`,
  `TestAFileLeftInTheTrashRetiresItsRowAndRescansItsFolder`,
  `TestAnOriginRecordOutsideTheTrashIsNotWritten`,
  `TestAnOriginRecordOutsideTheTrashIsNotRemoved`,
  `TestARecordedRootThatIsNotAbsoluteCannotBeRead`.)

- **`/api/jobs` is guarded in BOTH directions, down to the LEAF.**
  `TestSettingsPrereqsOnlyReadRealJobsFields` walks JS→Go (every `jobs.<field>`
  names a real field) and cannot see a field nobody reads;
  `TestEveryJobsFieldIsRenderedSomewhere` walks Go→JS. #891's stated purpose was
  "a Jobs card" and it touched no template and no JS — the endpoint ran a
  full-table scan every thirty seconds for numbers no pixel consumed, and the DTO
  test passed. **The first version of that guard walked the twelve CONTAINERS
  and was satisfied by `j.lyrics` alone** — so "`lyrics` was the only field with
  zero reads" was true at the only level it looked, and the nine numbers inside
  were as unguarded as `lyrics` had been. Walked recursively it found six more
  leaves marshalled for nobody (`scanner.isScanning`, `scanner.lastFullScan`,
  `enrichment.source` — all read off `/api/stats` instead — plus
  `analysis.intervalSec`, `coverage.totalLocal`, `smartMixes.analysisAssisted`).
  Two mechanisms make the recursive form work, and both are negative-controlled:
  it resolves the JS's local and parameter aliases (`const lyr = j.lyrics`;
  `renderAnalysisCoverage(an.coverage)` → `cov.eligible`), and it strips
  COMMENTS ONLY — most nested reads sit inside `${…}` template interpolations,
  which `stripJSNoise` blanks. Recursion stops at the exported shared types
  (`*JobRunState` and kin), which have other consumers. **A guard that checks
  containers proves nothing about their contents.** One of those stops is
  `*AnalysisSweepState`, and a field added to its `last` breakdown and never
  rendered leaves this guard green (measured on #992), so that breakdown is
  pinned the other way: `TestDescribeAnalysisSweepAccountsForEveryTrack`
  executes the line that renders it. **A leaf the server sends as a KEY
  for the console to word needs its wording pinned too**: the guard proves
  `maintenance.orphanSidecarGCRefusal` is read, not that every value it
  can take has words, so `TestEveryOrphanRefusalKindIsWorded` runs
  `describeOrphanGCRefusal` under node for each
  `integrity.OrphanRefusalKinds()` entry (2026-09-28), and refuses one that
  comes back blank, `undefined` or `null` (what `console.log` prints for a
  case that returns nothing), as its key, as the fallback, or in another
  kind's words. **And a list that stands for every value is pinned to the
  declarations**: `TestEveryOrphanRefusalKindIsListed` reads the integrity
  package's source for every constant of type `OrphanRefusalKind` and
  requires `OrphanRefusalKinds()` to hold exactly those, since a kind the
  list omits is worded by nobody and the wording test passes over it.
  The variant watcher's key (`maintenance.variantIntegrityRefusal`,
  2026-09-29) has the same pair, `TestEveryVariantRefusalKindIsWorded` and
  `TestEveryVariantRefusalKindIsListed`, over the same helpers
  (`requireEveryRefusalKindIsWorded`, `requireEveryKindIsListed`): **a
  third refusing sweep takes both helpers, not copies of them.**

- **The live feed (`GET /api/events`) checks its session (`CheckSession`,
  `auth-tls.md`) right before each named update and each heartbeat, and ends
  with it; a feed opened without a session never looks at one** (2026-12-27,
  backlog B1792). The check stands in `publish`, before the first byte of the
  frame. That is the one writer of a named update: `marshalAndPublish` ends in
  it and `publishPlayer` calls it itself, so the first snapshot and every later
  frame pass it. The heartbeat has a check of its own before its comment, and on
  a quiet bridge, where the byte diff leaves nothing to send, it is the one that
  comes. A check that failed ends the handler by the path a failed write takes:
  no byte after it, and no status, redirect or log line either, since the headers
  are out by then and the store itself says once a flush window that its file
  does not read. **What it promises is that and no more: an update or a heartbeat
  whose check had passed may still arrive**, since the store's lock is let go
  before the write starts. The lock is held over no snapshot, write or flush,
  where one slow reader would hold up every console request.
  What admitted the opening request holds for the feed's whole life.
  `sessionMiddleware` marks the context of a request it let in on a valid
  session (`sessionAdmittedKey`: that fact alone, never the cookie), and
  `feedSession` reads the mark and the cookie once, as the feed opens. With the
  mark, every check asks the store; with the mark and no cookie, or no store to
  ask, every check fails. Without it, as on the loopback and home-network
  consoles, a check looks at nothing. The session check does not read the deployment
  mode again: a feed opened with a session ends with it whatever the mode
  becomes, and one opened without goes on. **Don't make the check after a byte of the frame or in
  `marshalAndPublish` alone, read the deployment mode again, hold the store's
  lock over a snapshot, a write or a flush, send anything after a check that
  failed, or promise more.**
  The page's `EventSource` asks again by itself once the feed has ended, and the
  middleware answers it as any request: 401 without a valid session, 503 while
  the credential file does not read.
  (`TestTheLiveFeedEndsWhenItsBrowserIsSignedOut`,
  `TestTheLiveFeedChecksItsSessionBeforeEachUpdate`,
  `TestTheLiveFeedChecksItsSessionBeforeEachHeartbeat`,
  `TestTheLiveFeedEndsWhenAnotherProcessSignsTheConsolesOut`,
  `TestTheLiveFeedEndsWhenTheCredentialStoreCannotBeRead`,
  `TestTheLiveFeedEndsWithItsSessionWhateverTheModeBecomes`,
  `TestTheLiveFeedGoesOnWhereItsSessionDoes`,
  `TestALiveFeedOpenedWithoutASessionNeverLooksAtOne`,
  `TestTheLiveFeedOpensOnlyWhereThePublicConsoleDoes`,
  `TestALiveFeedOpenedWithASessionCarriesTheWholeSnapshot`,
  `TestTheLiveFeedEndsWithItsBrowserAndWithTheConsole` and
  `TestALiveFeedThatCannotAskAboutItsSessionSendsNothing`. The record is
  `ops/engineering-log/2026-12/2026-12-27-b1792--fix-b1792-live-updates.md`.)

- **The player bar's control routes (B634, `handlers_player_control.go`) refuse where no player is offered (no control wired, a public bridge, a host that is not Linux, a boot plan that lists none) before anything is read, asking neither the player block's Unread nor the managed settings; take one JSON object of at most 8 MiB, at most 20,000 paths of 4,096 bytes, each bound its own refusal; answer a command's record under the publication captured after it; and the event stream sends the player frame only where a player is offered.** The eight routes are GET `now`, `queue` and `operation`, and POST `queue` (a replace: an album or a playlist by its id, expanded on the server, or a list of paths), `queue/append`, `queue/delete`, `transport` and `switch-out`, all under `/api/output/player/`; each refusal says no player is offered here (`player_not_wired`, `player_not_available`, `player_not_supported`, `player_not_offered`), which GET now answers at once, so the bar tells a bridge that offers none from a stream not yet open. A long playlist travels by its id, not as its paths. A command's identity is checked by its shape (a tab of 32 lower-case hexadecimal digits, a count above 0, an epoch); its digest is the route and the command's decoded fields without the identity. A catalog row carries `bridge`, how the bridge's own player plays it (`BridgeWayOf`, the one function a replace's checks run too), while the player runs, and none otherwise. **Don't take the console's lock or bridge.yaml's in a control route, write the config from one, or refuse a Stop over an unreadable player block.** `TestTheControlRoutesRefuseWhereThePlayerCannotRun`, `TestAnUnreadablePlayerBlockStopsNothingTheControlAsks`, `TestTheControlRoutesAreGuardedLikeEveryConsoleWrite`, `TestAControlBodyHasBoundsOfItsOwn`, `TestEveryControlAnswerHasItsStatus`, `TestEachExcludedDeploymentSaysNoPlayerIsOfferedHere` and `TestTheCatalogSaysWhatTheBridgesPlayerPlays` pin it.
- **The player bar's output (B634 PR 2, `static/player/output.js`) is this browser or the bridge's own player: every start of this browser asks one gate (audio.js's `requestStart`, output.js's `gateStart`), which goes on in the browser only where GET now says no player is offered, waits for that answer and for an epoch, refuses beside a bridge that sounds, and starts on a switch-out answered `done` now with `silence` above 0, a play its start defers asking that start's permit again; what playback does by itself asks it too (`continueStart`, `gateContinue`): a track's end and an error's retry on their start's permit, asked again, a skip, a repeat-one replay and a removed row's successor as a start, never displacing the reader's start, each asking when it runs whether this browser still means to play; every play the bar makes is `playEl`'s, marked, and a play with no mark is the browser's own, paused at once and asked of the gate as a fresh start, and one a pause has overtaken asks nothing; a load takes the marks and the protective pauses' count; while no gate is wired every start is refused; a refused continuation, a refused deferred start, a play the browser does not allow and a failure past its retry end the intent, a source the browser cannot use is its error's skip, under repeat one too, and Play over a failed track starts again; a census holds every sound source to the sites it names, each by its count; a barrier's latch ends with its operation; an operation, keyed by its epoch, its tab and its count and stored until its record resolves it, is never sent again, a refusal before admission ending its switch, a request 30 s old unconfirmed and its late answer unread, a stream record without its handover or left-out tracks completed by its read back; only the newest pick moves the output, across a reload too; a document that reads back another's operation takes it stopped; a switch to this browser that a reader's action in this document came after (`readerAction`, never a pause event) takes and starts nothing, and a refused switch to the bridge resumes nothing past one (B1015); a cancelled resume's wait ends the intent, an error's retry during the wait plays only on its admission, a failure past its retry ends the wait, and a source the browser cannot use marks it, its answer settling only whether that source's skip goes on, until a load or the skips' stop; a switch's end settles only what it shows, its moving words and a phase no other operation of the pick, lost or inherited, holds; the queue is read against `queueRev`, a pick by position waiting for it; the position is the anchor's own time and the least `received − X-Bridge-Clock` of the sampling generation's GET now samples.** The output is the bar's menu's choice, kept in session storage (`bridge-player-output`), offered where GET now answers (at once, before the stream's first frame), with an empty strip while nothing is chosen; a box that offers no player says so by GET now's typed refusal, since it sends no frame at all (K1, V6). Round 2 (the gate, the refusals, the picks, the 30 s, the stored operations, the read backs, recovered handovers, positional picks) is marked where it changed round 1. The gate (round 2, R1, V6, V7): every start of this browser asks it, a row's play and an album's or a playlist's Play (`views.js`'s `playOn`, `audio.playQueue`), the Shuffle button (`playQueue` with `shuffle`, one start, refused whole), the bar's Play, Next and Previous (`audio.toggle`, `audio.advance`) and the MediaSession's play, previous and next handlers, which call those (`TestTheHistoryListsTheMediaSessionsStartsAsTheyAreSet` holds this list to the handlers `wireMediaSession` sets); audio.js routes each through `requestStart` to output.js's `gateStart`, which boot.js sets before the bar mounts (`audio.setStartGate`). `TestTheGateGuardReadsWhatAGateCallRunsAtOnce` plants, in a copy of the shipped `audio.js`, an eager argument of a gate call and a start after one, each of which `TestEveryStartOfThisBrowserAsksTheGate` names. With no player offered the start goes on at once; before GET now or a frame has said, or with a player offered and no epoch yet, it waits, the newest start kept, said, and dropped after 10 s with its line, GET now asked again within 5 s while it has not said; beside a bridge whose latest state sounds it is refused with §3.3's line; otherwise it runs the barrier (`take` false), one at a time, the newest start the one its done runs. A pause never waits. A start's later plays, the one deferred to the track's metadata and the retry after an error, ask its permit again (V4): no newer pick, this browser still the output, and no state newer than the barrier's silence, or of another epoch, showing the bridge sounding. The deferred one plays only while this browser means to play and the element is paused: the reader's Play before the metadata is the playback's one start, the metadata then only seeking, and the reader's Pause since cancels it. What playback does by itself (round 3, S1, Q1, Q3, Q7; round 2 had it ask nothing) goes on only through audio.js's `continueStart`, which asks output.js's `gateContinue`, set by boot.js beside the start gate (`audio.setContinueGate`): the next track at a track's end and the retry after a network or decode error go on the permit of the start they continue, asked again, the bar saying that the bridge plays where it no longer holds; a start let go on where no player was offered holds no permit (`null`), and what follows it asks the gate, as does a continuation that starts the element anew, a skip past a source that cannot play, a repeat-one replay (its end paused the element) and a removed row's successor (loaded stopped), each through a barrier of its own beside a silent bridge; a continuation never displaces a start the reader asked for, which supersedes it, while a start the reader asks replaces one; when the gate lets it go on it asks again whether this browser still means to play what it continues (no load since, no pause), and until it runs the browser shows itself stopped. That intent (round 3, S2, Q8) is audio.js's own, since the element cannot say it (load() pauses it with no event, and a track's end pauses it before `ended`): set by a load that means to play and by a play a start or a continuation lets go on, cleared by a load that does not, the reader's pause and the browser's own (any pause of the element but its end's and one a play has overtaken), `suspend`, `clearQueue`, the stop at the queue's end and a restored queue; the retry after an error plays only with it, so a take made stopped and a queue restored at page load play nothing when a Range fetch fails, and ask nothing. A barrier's latch (round 3, S3, Q2, Q9) lives as long as its operation: released first by every end of it (its done however it came, unknown, refused before it ran) and by a newer pick, never by its request's promise, which a half-open connection never settles; a barrier resolved after its answer was lost (read back, or on the stream) starts nothing and asks for Play again, which sends a barrier of its own; one refused for no player lets its start go on, as a start does where no player is offered. No play the bar did not start sounds outside the gate (round 4, T1 to T5): every play the bar makes goes through audio.js's `playEl`, which marks it; a `play` event takes the oldest live mark, each single-use, so a browser's own play queued before a marked call takes that call's mark, and the call's own event is then paused and asked of the gate as the browser's own: nothing the gate did not let sounds, at the cost of one protective pause and one more ask (matching an event to its call would take a model of the element's task queue); a mark goes with its call's promise once that settles if no event took it, and every load takes all, since the load algorithm removes the events they wait for (W1). A play with no mark is the browser's own (a call ending, another app giving the audio focus back): `ownPlay` pauses the element at once, in the handler, and asks the gate as a fresh start with a continuation's priority, so it never takes a reader's place (W5); admitted, it resumes through `playEl` and sets the intent, only where the playback is the same and the reader has done nothing since, which a count of the reader's calls that change what plays (a row's or a queue's play, Next and Previous, Play/Pause, the playing row's removal, Clear, a pick's suspend or take) and of every pause not the bar's own says (W4), never an append, a seek, the level, shuffle or repeat, nor removing a row that is not playing, which leave what it resumes as it is; the protective pause's event is the bar's own and cancels nothing, so an admitted resume goes on at the track's end (W3); while it waits the bar shows it starting, and any counted call ends it and its spinner, the call's own emit saying so (`readerAction` publishes nothing). Removing the row that plays with no playable track after it leaves the queue at no track and the element without its source. The gate takes a drop from whatever asks and calls it on every way that never runs a request (a refusal, a start that replaced it, a pick, the wait's end, the barrier's ends that start nothing), and a continuation's drop ends the intent for its own playback generation (T2, W6); a deferred start its permit refuses ends it too, and one with no permit (a start let go on where no player was offered) asks the gate that holds when its metadata comes (W9, which reopened round 3's K1). A play the browser does not allow (NotAllowedError) ends the intent wherever the bar made it, and says "Press play to start." unless the bar's line says the bridge plays (W8). A play refused for a source the browser cannot use (NotSupportedError, which a browser raises before the metadata, the play still pending) is that source's error's: the bar shows the track stopped, and the skip judges on the intent and the generation, never on `playing`, which a source refused before any play event never showed, moves on under repeat one too (`advanceNow`'s `skip`), and the stop after three in a row ends the intent; a failure past its retry ends it too, so the retry's barrier plays nothing over it. Over a failed track Play is a start through the gate (`toggle`), deciding when it runs: a source it cannot use moves to the next playable track, taking the skip's place behind the barrier (repeat off, it stops at the end), and a network or decode error reloads the track, its automatic retry there again (`TestPlayOverATrackThatFailedForGoodReloadsIt`, `TestPlayOverATrackThatFailedToDecodeForGoodReloadsIt`); the lock screen's Pause is a pause (`pauseNow`), never Play/Pause, so it starts nothing over a failed track. B1005: an explicit Pause, the bar's and the lock screen's (one function, `pauseNow`), and the lock screen's Stop (`clearQueue`) let go of a start the gate holds (output.js's `cancelStarts`, wired beside the start gate): one waiting for the epoch sends no barrier, and one behind the barrier in flight runs nothing on its answer unless a start asked since takes its place, the barrier then ending quietly; the element's pause event, which the browser's own pause fires too, cancels nothing (`TestAnExplicitPauseCancelsAStartWaitingForTheEpoch`, `TestAnExplicitPauseCancelsAStartWaitingOnItsBarrier`, `TestAnExplicitPauseCancelsAPlayThatTookASkipsPlace`, `TestABarrierWhoseStartAPauseLetGoEndsQuietly`, `TestAPlayAfterAnExplicitPauseOutlivesThatPausesEvent`, `TestAStopLetsGoOfAStartWaitingForTheEpoch`, `TestAStopLetsGoOfAStartWaitingOnItsBarrier`), and the browser's own play made after the Pause takes the slot it let go of (`TestTheBrowsersOwnPlayTakesTheSlotAPauseLetGo`). A play with no mark that a pause has overtaken by the time its event comes (the element paused again: the reader's Pause, a stop) asks nothing, so the browser's own resume queued before the Pause plays neither the paused track nor the row the Pause let go of, whether the barrier answers done or refuses for no player, and where the gate would let it go on at once (`TestTheBrowsersOwnResumeAPauseOvertookPlaysNothingOnItsBarriersDone`, `TestTheBrowsersOwnResumeAPauseOvertookPlaysNothingOnANoPlayerRefusal`, `TestTheBrowsersOwnResumeAPauseOvertookAsksNothingWhereNoPlayerIsOffered`); and a pause event a play has overtaken (the element playing again) ends nothing of that play's intent. The Pause shows the bar stopped at once, before the element's pause event, so the Play it then shows is a Play, a positioned handover's wait included (`TestAPauseDuringAHandoversWaitStopsItsSpinner`). A start asked over a paused element supersedes what this browser meant to play there, so a handover's deferred play only seeks and the reader's Play plays once admitted, and a start the gate never runs shows that element stopped (`startDropped`; `TestAReaderPlaySupersedesAHandoversDeferredStart`, `TestARefusedReaderPlayDuringAHandoversWaitShowsItStopped`). A track that plays to its end breaks the streak of unplayable tracks, a repeat-one replay's end too, and a play event does not, since one comes before a source's error (`TestATrackThatPlaysToItsEndBreaksTheFailureStreak`, `TestThreeFailuresInARowStopOnTheThirdThoughEachHadItsPlayEvent`, `TestAFailureAfterARepeatOneReplayStartsANewStreak`). A fetch the user aborted (code 1) fires no pause and is no failure: the Pause still shown pauses, asking the gate nothing, and the Play it shows at once, pressed before that pause event, starts the track it showed once, through the gate (`TestAfterAnAbortTheButtonDoesWhatItShows`, `TestAfterAnAbortThePausePressedShowsPlayAtOnce`). `TestNoSoundSourceOfTheConsoleBypassesTheGate` reads every script under `static/` and the templates' markup for a media element's play, autoplay, an audio or video element, an Audio object, a Web Audio context and a MediaSession handler, each allowed only at the sites it names by function (`playEl`; `init`'s two elements and `engineCanPlay`'s probe, which never plays; `setMediaSession` and `wireMediaSession`, whose eight handlers start only through `toggle` and `advance`), a named site that holds none failing it too (T4, W10); and under CI the harness runs or its cases fail (T5). Round 5: a load takes the protective pauses' count with the marks, since it removes their `pause` events too; the count outlived them, the browser's next real pause was taken for the protective one, and with the intent kept the next removal of the current row started its successor. The census counts each site's finds (`init` 2, `engineCanPlay` 1, the rest 1), a site found another number of times failing it, so a third element in `init` no longer passes. And with no gate wired (a boot that threw after `audio.init()` restored a source) every start fails closed: `requestStart` runs nothing, `continueStart` and `ownPlay` drop, and the play listener hands every play it did not mark to `ownPlay` whatever the gate, where it had taken one for the bar's own. The switch to the bridge (§7.3) reads the browser's handover first (its queue as listed, never a shuffle order, its track, whether it plays and its position in whole seconds, or, already stopped for the bridge, what it held when it stopped), then stops the browser and lets go of its source (`suspend`), which advances the browser's playback generation (M3, P6), and only then sends the replace; picked from an empty bar, the bridge is chosen and nothing is sent. The switch to this browser (§7.4) is the barrier: the browser starts, takes the bridge's queue or resumes its own only on a switch-out answered `done` now with `silence` above 0 and its permit standing (R4: a state accepted since the silence that shows the bridge playing takes the queue stopped, with the line that the bridge plays again), never on a Pause's success, a refusal, a lost answer or a record the stream or a read back delivers; a handover's entry with no track is left out, a selected one giving way to the next kept entry, from its start, and with none after it the queue taken stopped at its first; a refused switch-in judges silence on the latest state accepted, never on its answer's (R4), a hold not silent though nothing sounds included, and resumes through the gate. Only the newest pick moves the output (round 2, R3, V11): each pick takes the next pick generation, a pick of the bridge with nothing in the browser included, and a switch, a barrier or a command sent under an older one changes neither the output, the phase nor the browser, whether it ends done, lost, unknown or refused before admission; a re-pick from unconfirmed supersedes. Session storage keeps with each operation whether a newer pick has superseded it (`stale`), stored as each pick is made, a pick that sends nothing included, so a reload restores a superseded one with a pick no pick there takes, reads it back until it resolves and holds the phase only for the operations no pick superseded (round 3, S4, Q4, Q10). An operation is `{epoch, tab, seq}` (round 2, R7, V3): each document draws a tab identity of its own, its count from 0, and session storage keeps every operation not yet resolved, this document's and those it inherited from an earlier document (a reload, a copy of the tab), each by its key, until its record resolves it, so a second reload reads it back too; `operation_conflict` takes a new identity, its count reset, keeping every operation not yet resolved. An operation is confirmed by its record alone (its answer, the stream's eight, `GET operation`), never by a change of the engine's state, and never sent again. A refusal before it became an operation is terminal (round 2, R2, V2, V8), by the code's structured words: the not-offered words; the body's bounds and shapes (`body_too_large`, `bad_json`, `too_many_tracks`, `bad_track`, `bad_operation`, `bad_generation`, `bad_command`); the catalog's and a playlist's read before admission (`catalog_unavailable`, `internal`); `cross_origin`; and admission's `epoch_changed`, `replayed`, `operation_conflict` and a closed control's `player_not_running`. A switch-in so refused ends on this browser with its line, the browser resumed through the gate only if it played; a switch-out ends on the bridge with its line, or with this browser the output where no player is offered; a barrier starts nothing; any other answer without a record, a network failure and a body that is not JSON leave the operation unconfirmed, for its record. A request unanswered past the bar's 30 s is unconfirmed (round 2, R6, V1, V10): its answer, if it comes, is not read, and nothing after it is acted on. The read back's throttle is one stamp for the whole bar (`READ_BACK_MS`), by design: an operation lost within 2 s of another's read back waits that long for its own. A published record carries no handover and no tracks left out, so a switch-out's, a switch-in's and every edit's but a delete's is completed by its record read back whole, and by nothing else (round 2, R5). A record another document left, read back here, is history whose start is not this document's (round 2, R8, V5, V9): its handover is taken stopped, a switch-in of it refused with nothing changed resumes nothing, and the reader presses Play, which asks the gate; this document's own lost switch-out read back done starts only through the gate (G8). A recovered switch-out that did not finish says how it ended (C1). `operation_gone`, `epoch_changed` and the bounds (the last command of 64 tabs, the counts of 4,096) have their words in the bar and on the Player page. States are ordered by the publisher's revision within an epoch, a publication of revision 0 no state (M5); another epoch is taken only from a stream connection's first frame, a state of it held while the stream reconnects and dropped otherwise (G2, J10), and a held answer's record is processed whatever its revision. The queue is read at an epoch's first state whatever its token, again whenever a state's `queueRev` passes the last read's `readAt`, an older read never winning over a newer frame (G4), and again within 2 s while the queue the bar holds is behind its state, a failed read included (round 2, C4); while it is behind, a pick by position (`command("index")`, a queue row's click) is disabled in the panel, whose key carries `queueRev`, and refused by the output, a removal by its entry's ID staying enabled (round 2, R9, V12). The position (§4.4, M1): the anchor's seconds plus `now − (at + offset)` while the anchor advances and names the entry heard, capped at the track's length; `offset` is the least `received − X-Bridge-Clock` over the GET now samples of the current sampling generation, which a new epoch, a new stream connection, the page shown again (`visibilitychange` to visible, a `pageshow` from the back/forward cache) and a jump of the page's clock past a second each begin, the header the server's clock as it sends the answer (`time.RFC3339Nano`, UTC, `PlayerControl.Clock`), never `received − at`, a capture's time; a sample asked under an earlier connection, epoch or sampling generation is dropped whole, its state and its clock (P7); GET now on load says whether a player is offered, and its sample counts only where its connection and epoch are still current, which before the first frame they are not, so the first sample that counts is the one the epoch's first frame asks for, the anchor's seconds shown, unextrapolated, until one lands; a sample that fails extrapolates nothing and is asked again within 5 s while the box has not said that no player is offered (round 2's V6; round 1's record said this of every failed sample, and said the offset was taken over the epoch and the connection, where the code retried only once `offered` was known and takes it over the sampling generation: C10). app.js hands the stream's lifecycle to the bar, a serial of its own for each open, whether the EventSource reconnected natively (the same object) or a boosted navigation replaced it, and drops what a retired one dispatches (P8). With the bridge chosen the MediaSession's handlers, metadata and state are cleared (R6); shuffle, repeat-one, volume and mute are disabled, each saying why (R10); the bar enables the commands the engine takes, and a hold or the DAC away is a line, never a wiped view (§4.3); below the phone breakpoint the bar draws neither the cover, which the bridge never paints, nor the disabled Mute, so its words keep about 63 px at 375 px (round 2, R10); the queue panel and the output menu close on Escape and on a click outside, and a pick that goes disabled while it holds the focus hands it to the other pick (round 2, C8, C9); the menu closes too as the focus leaves it, for the Output button as for the page, the button's press keeping the focus so that its click closes it once, and the menu, focusable itself, taking the focus of a press on its words (`TestTheOutputMenuTakesTheFocusOfAPressOnItsWords`); the chosen pick carries a check the focus ring lacks, and the Output button claims no popup, its menu being a group of buttons; a row plays, adds and reads its chip by `playFor` (`format.js`: the browser's `play` field or the bridge's `bridge` field, its DSD way named and a converted one never called bit-exact), an album or a playlist going to the bridge by its id (§7.6). The bar's §3.3 promise is said word for word in its menu and on the Player page. Two documents of one tab coordinate nothing beyond R8's rule, and a reload no longer resumes by itself. B1015: what the reader does to playback in this browser is a generation of the output's (`readerGen`), which audio.js's `readerAction` moves for each call of the reader's own (a row's or a queue's play, Play/Pause and its cancel of a resume's wait, Next and Previous, the playing row's removal, Clear, the explicit Pause, a pick's suspend and take) and which a pause event never moves: the reader's Pause moved it as it was pressed, and an interruption changes nothing for a switch. An append, a seek, the level, shuffle and repeat, and removing a row that is not playing, move nothing (`TestASeekOrAnAddWhileASwitchToThisBrowserIsOutstandingLeavesItsHandoverToPlay`). A switch to this browser takes the generation as it is sent, after its pick; where it has moved by the answer, by the read back of a lost answer, or, for a switch an earlier document left, since this document booted (each inherited entry carries the generation at boot, nothing stored), this browser becomes the output and nothing is taken and nothing started (`TestAStopWhileASwitchToThisBrowserIsOutstandingTakesNothing`, `TestAPauseWhileASwitchToThisBrowserIsOutstandingTakesNothing`, `TestARowWhileASwitchToThisBrowserIsOutstandingPlaysAndTakesNothing`, `TestTheSwitchsLateAnswerLeavesThePhaseARowsLostBarrierSet`, `TestTheSwitchsAnswerAfterTheBridgePlaysAgainSaysSoAndTakesNothing`, `TestAStopBeforeTheSwitchsLostAnswerIsReadBackTakesAndStartsNothing`, `TestARowPlayedAfterAReloadStaysWhenTheMoveIsReadBack`); a pause event between the pick and the answer takes nothing from it (`TestAPausesEventAfterThePickOfThisBrowserLetsItsHandoverPlay`), and the take's own count, made after the comparison, voids none of its permit, which ignores the reader's generation and checks the pick's (`gen !== pickGen`), so a later pick voids it (`TestAHandoverPlaysAndGoesOnWithNoReaderActionBetween`). A switch to the bridge takes the generation after the browser's suspend, and its refusal, or its refusal with nothing changed, resumes nothing past an action of the reader's since, the output, the phase and the line moving as before (`TestANextWhileTheSwitchToTheBridgeIsRefusedForNoPlayerStands`, `TestANextWhileTheSwitchToTheBridgeIsRefusedWithNothingChangedStands`). The cancel of a resume's wait ends the intent, so an error's retry after it plays nothing, and an error's retry while the wait stands reloads the source and leaves it to the wait, which plays it once on its admission and nothing on a cancel or a refusal (`TestCancellingAResumeWaitLeavesNothingForItsRetryToPlay`, `TestAnErrorWhileAResumeWaitsPlaysOnlyOnTheResumesAdmission`). Every end of the switch, its answer or read back after a reader's action, an inherited read back, `operation_gone` or an epoch's end, a refusal before admission and a record not done, settles only what the switch shows (`ended`): ownership is decided by the operations, never by the phase's value alone, the phase the switch's while it shows the switch's move (`toBrowser`) or an `unconfirmed` no other operation of the current pick holds, lost here or inherited and unresolved (a lost barrier of an older pick holds nothing), and the line the switch's while it shows the switch's moving words, retired whatever the phase is now, or, with the phase held, its unconfirmed line, the connection's reconnecting words or none; the line becomes `WORDS.bridgeAgain` exactly where main shows it, otherwise empty after a reader's action, and the switch's gone, refused or changed words as on main; a newer start's or operation's line stays, the gate's words for a refused row, a newer barrier's completion words, a newer loss's `WORDS.unconfirmed` until its own read back (`TestAStopAfterARowRetiresTheSwitchsMovingWordsWhenItIsAnswered`, `TestAnInheritedSwitchLeavesTheWarningOfARowLostSinceTheReload`, `TestAnInheritedSwitchLeavesTheWarningOfAnInheritedBarrierStillUnresolved`, `TestAGoneSwitchLeavesTheWarningOfARowLostSinceItWasSent`, `TestASwitchsReadBackClearsItsOwnWarningBesideAnOlderPicksLostBarrier`, `TestTheSwitchsAnswerKeepsTheGatesWordsAsItSettlesThePhase`). A network or decode error past its retry ends a resume's wait with the intent (`resumeWait = null`), so its admission plays nothing (`TestAFailurePastItsRetryEndsAResumeWait`, `TestAFailurePastItsRetryEndsAResumeWaitAfterAStartWithNoPermit`). A source the browser cannot use keeps what the queue does next as before B1015: it marks the waiting resume (`skip`), whose answer then settles only whether that source's skip goes on: admitted, the resume means to play again and plays nothing of the failed source, so the skip's timer goes on to the next track through the gate; refused, it ends the intent, so the timer starts nothing; and a timer that fires first takes the resume's place behind its barrier, which ends the intent, so nothing more is asked or played (`TestASourceTheBrowserCannotUsePlaysNothingOnTheResumesAdmission`, `TestAResumesAdmissionAfterASourceTheBrowserCannotUseLetsItsSkipGoOn`, `TestAResumesRefusalAfterASourceTheBrowserCannotUseStillEndsItsSkip`, `TestASkipTimerBeforeAResumesAnswerPlaysNothingOfTheNextTrack`). Ending the wait there too, as this entry said before the mark, changed what the queue did next in the last three. The mark goes with its track: a load ends a marked wait, so the next track's first network error retries as any first error does, whenever the old barrier answers (`TestTheNextTrackAfterASkipStartedWhileAResumeWaitedRetriesItsFirstError`), and so does the skips' stop, the stop after three unplayable tracks in a row, so a resume admitted after it sets no intent for a removal to start a successor on (`TestAResumeHeldAcrossTheStopAfterThreeUnplayableTracksStartsNothingAfterIt`). A marked wait is no wait the bar shows: no spinner over the failed track, and the bar's Play over it is a start, never the wait's cancel (`TestASourceTheBrowserCannotUseShowsNoSpinnerForTheResumeItLeaves`, `TestTheBarsPlayOverASourceTheBrowserCannotUseIsAStartThoughAResumeWaits`). A Stop before a reload is not seen by the reloaded document's read back, which takes the move paused as before (`TestAStopBeforeAReloadIsNotSeenAndTheMoveComesBackPaused`); that and the rest this leaves open are in B1015's log entry. **Don't start the browser but through the gate, play the element but through `playEl`, let a play with no mark sound, run a start while no gate is wired, keep a protective pause's count past a load or the intent past a refusal, add a sound source the census does not name and count, let playback go on by itself past `continueStart`, retry what this browser did not mean to play, make the lock screen's Pause a Play/Pause, release a barrier's latch on its request's promise, send an operation again, key one by its count alone, let a superseded switch move the output, read an answer past 30 s, complete a switch, or an edit but a delete, from a stream record, start a recovered handover, take a switch's handover or resume over a refused switch-in past a reader's action since it was sent, count a pause event as one, retry at once beside a resume's wait, keep a resume's wait past its retry's failure or its mark past a load or the skips' stop, let a resume's admission play the source that failed, let a switch's end change a phase or a line a newer operation shows or leave its own moving words, take an epoch from an answer, read the queue by its token, or take the clock's offset from a frame's arrival or a capture's `at`.** `TestAStaleCommandRereadsAndNeverReplays`, `TestAPartialReplaceIsShownAsItIs`, `TestAnUnconfirmedOperationClearsOnlyOnItsRecord`, `TestAReloadedTabFindsItsOperation`, `TestTheSwitchToTheBridgeStopsTheBrowserFirst`, `TestTheSwitchToTheBrowserStartsItOnlyOnSilence`, `TestARefusalOrAPausesSuccessIsNotSilence`, `TestAnUnknownSwitchNeverStartsTheBrowser`, `TestARefusalThatChangedNothingLetsTheBrowserPlayOnOnlyBesideSilence`, `TestThePositionCarriesOverForPCM`, `TestTheBarsPositionHoldsThroughARepeatChange`, `TestTheBarsPositionHoldsThroughAQueueUpdate`, `TestTheBarsPositionHoldsAcrossAReconnection`, `TestANewEpochWinsAndAnOldOneIsDropped`, `TestAHoldNeverWipesTheView`, `TestReturningEligibilityShowsTheActualState`, `TestTheBarKeepsTheViewWhileTheBridgeIsUnavailable`, `TestTheBridgesReturnPlaysNothing`, `TestRowsFollowTheChosenOutput`, `TestADSDOnlyAlbumPlaysOnTheBridgeFromAnEmptyBar`, `TestTheBarOffersItsOutputFromEmptySessionStorage`, `TestPickingTheBridgeFromAnEmptyBarSendsNothing`, `TestEveryBrowserStartGoesThroughTheBarrier`, `TestALateAnswerFromBeforeARestartNeverReplacesTheNewEpoch`, `TestAnOperationIsConfirmedByItsRecordNeverByAChange`, `TestTheFirstStateOfAnEpochLeadsToAQueueReadWhateverTheToken`, `TestAnOlderQueueReadNeverWinsOverANewerFrame`, `TestAReloadedTabReadsItsOperationBack`, `TestARecoveredHandoverIsHistory`, `TestARefusedSwitchInReadsNothingChangedFromItsEffect`, `TestAClockSampleIsTheServersClockAtSend`, `TestALateClockSampleIsDropped`, `TestAFailedClockSampleExtrapolatesNothing`, `TestAResetSamplesTheClockAgain`, `TestAClockSampleAskedBeforeAResetIsDropped`, `TestClonedTabsNeverShareAnOperation`, `TestAnOperationConflictTakesANewTabIdentity`, `TestARevisionZeroIsNoState`, `TestTheSwitchReadsTheBrowsersHandoverBeforeItLetsGoOfItsSource`, `TestTheSwitchInvalidatesTheBrowsersPendingFailureProbe`, `TestTheSwitchCancelsTheRestoredPosition`, `TestTheMediaSessionIsClearedWhileTheBridgeIsChosen`, `TestADSDTrackSwitchedToTheBrowser`, `TestTheBarShowsItsEmptyStripWhereThePlayerIsOffered`, `TestTheBarDisablesWhatTheEngineDoesNotDo`, `TestARefusalBeforeAdmissionEndsTheSwitchToTheBridge`, `TestARefusalBeforeAdmissionEndsTheSwitchToThisBrowserAndTheBarrier`, `TestOnlyTheNewestPickMovesTheOutput`, `TestAStartReadsTheLatestStateAccepted`, `TestAStreamRecordWithoutItsWholeRecordIsReadBack`, `TestARequestUnansweredPast30SecondsIsUnconfirmed`, `TestEveryUnresolvedOperationIsKeptUntilItResolves`, `TestACopiedTabTakesTheMoveStoppedAndStartsNothing`, `TestACopiedTabsRecoveredSwitchInStartsNothing`, `TestARecoveredSwitchOutThatDidNotFinishSaysHowItEnded`, `TestAFailedQueueReadIsAskedAgain`, `TestEveryStartOfThisBrowserGoesThroughTheGate`, `TestAStartWaitsToKnowWhetherAPlayerIsOffered`, `TestAStartBeforeTheFirstFrameWaitsForTheEpoch`, `TestADeferredStartAsksItsPermitAgain`, `TestADeferredStartPlaysWhileItsPermitHolds`, `TestAPositionalPickWaitsForTheQueueItNames`, `TestTheMenuAndTheQueueCloseOnEscapeAndOutsideClicks`, `TestAPickThatGoesDisabledHandsItsFocusToTheOtherPick`, `TestASkipPastATrackThatCannotPlayAsksTheGate`, `TestATracksEndAsksItsStartsPermitAgain`, `TestARepeatOneReplayAsksTheGate`, `TestARemovedRowsSuccessorAsksTheGate`, `TestPlaybackLetGoWithNoPlayerOfferedAsksTheGateToGoOn`, `TestAContinuationBehindABarrierStopsForAPause`, `TestAContinuationBehindABarrierStopsForTheBrowsersOwnPause`, `TestAContinuationNeverDisplacesAStartTheReaderAsked`, `TestAContinuationBehindABarrierLeavesAReplacedQueueAlone`, `TestARetryPlaysOnlyWhatThisBrowserMeantToPlay`, `TestARestoredQueuesRetryPlaysNothing`, `TestABarrierLostPastItsDeadlineFreesTheNextStart`, `TestEveryEndOfABarrierFreesTheNextStart`, `TestAReloadKeepsANewerPicksSupersession`, `TestABarrierRefusedForNoPlayerLetsItsStartGoOn`, `TestARefusedContinuationEndsTheIntentToPlay`, `TestTheBrowsersOwnResumeBesideAPlayingBridgeStaysPaused`, `TestTheBrowsersOwnResumeBesideASilentBridgeGoesThroughTheGate`, `TestAPlayMarkLivesOnlyUntilItsEventOrItsSettlement`, `TestTheBrowsersOwnResumeWaitingOnItsGateEndsForTheReader`, `TestAnAdmittedResumeOfTheBrowsersOwnGoesOnAtTheTracksEnd`, `TestTheBrowsersOwnResumeNeverTakesAReadersPlace`, `TestARejectedPlayEndsTheIntentToPlay`, `TestADeferredStartWithNoPermitAsksTheGateThatHoldsWhenItRuns`, `TestADeferredStartWithNoPermitPlaysWhileNoPlayerIsOffered`, `TestALoadClearsTheProtectivePausesCount`, `TestALoadBesideASoundingBridgeLeavesTheBrowserSilent`, `TestAnUnwiredGateRefusesTheBrowsersOwnPlay`, `TestAnUnwiredGateRefusesEveryStart`, `TestAResumeWaitTheReaderCancelsStopsItsSpinner`, `TestRemovingARowThatIsNotPlayingCancelsNoResume`, `TestRemovingTheOnlyRowLeavesNoTrackAndNothingPlaying`, `TestAnAlbumSkipsPastATrackTheBrowserCannotPlay`, `TestTheStopAfterThreeUnplayableTracksStartsNothingMore`, `TestASkipUnderRepeatOneMovesPastTheFailedTrack`, `TestAPlayingHandoverWhoseSourceFailsBeforeItsMetadataSkips`, `TestAHandoverTakenStoppedWhoseSourceFailsStartsNothing`, `TestPlayOverAFailedTrackStartsAgain`, `TestPlayOverATrackThatFailedForGoodReloadsIt`, `TestPlayOverAFailedLastTrackStopsAtTheEnd`, `TestTheLockScreensPauseOverAFailedTrackStaysAPause`, `TestAPlayBeforeAHandoversMetadataIsItsOnlyStart`, `TestAPauseBeforeAHandoversMetadataCancelsItsDeferredStart`, `TestAHandoverWhoseSelectedEntryIsGoneStartsTheNextKeptEntry`, `TestAHandoverWhoseSelectedLastEntryIsGoneIsTakenStopped`, `TestATrackThatFailsForGoodPlaysNothingWhenItsBarrierAnswers`, `TestAContinuationBehindABarrierLeavesATakenQueueAlone`, `TestAnUnwiredGateLetsNoTrackGoOnByItself`, `TestTheOldestMarkGoesToTheFirstPlayEventAndNothingUnaskedSounds`, `TestTheHarnessElementSettlesWhatALoadDrops`, `TestTheOutputMenuClosesAsTheFocusLeavesIt`, `TestTheOutputButtonClaimsNoPopup` and `TestTheStreamsLifecycleReachesTheBar` (under node, where node is installed: under CI they fail without it, a host without node skips them, every node lookup of the player output's tests being `barNode`'s, which `TestEveryNodeLookupOfTheOutputsTestsIsBarNode` holds), and `TestThePlayerFrameIsWiredFromTheStreamToTheBar`, `TestTheBarsPromiseIsSaidWordForWord`, `TestEveryRowDecidesByTheOutputChosen`, `TestEveryStartOfThisBrowserAsksTheGate`, `TestNoSoundSourceOfTheConsoleBypassesTheGate`, `TestThePhoneBarKeepsItsWordsWithTheBridgeChosen`, `TestEveryPlayerControlStateFieldIsRenderedSomewhere`, `TestGETNowSaysTheServersClockAtSend`, `TestTheChosenPickCarriesAMarkTheFocusRingLacks` and `TestFailureAutoAdvanceIsGuarded` on every host pin it; the record is the engineering log's B634 PR 2 entries, round 1's to round 5's, B1005's and B1015's.

- **This browser's shuffle order is edited, never drawn again, while a row of
  its queue is current, and the index that will be current is handed to the draw
  (`reshuffle`); the last queue's index, kept where nothing in a new one could
  play, is no current row (`unstarted`)** (2026-12-26, backlog B1852).
  `playQueueNow`, `take` and
  `restore` (`static/player/audio.js`) drew the order before the new
  `state.index` was set, so the row moved to its front was the one at the last
  queue's index, and in a fresh tab none was: the track chosen stood somewhere
  in the middle, and with repeat off the tracks drawn before it never played.
  `enqueue` and `removeAt` drew a whole new order, so tracks already heard
  played again. An order is a permutation of every index of the queue, the
  rows this browser cannot play among them (`nextPlayableFrom` walks its
  positions), and there is one exactly while shuffle is on and `state.index`
  is not -1. `reshuffle(first)` draws it where a queue is set, where
  shuffle turns on and where an add selects a row at no track, each time with
  the row that will be current first, so that each other one plays once before
  the end. A play in which nothing can play (a playlist's page keeps its Play
  and its Shuffle once its tracks have failed) loads nothing: the last queue's
  song plays on, and the index stays that song's place. It names no row of the
  new queue, even once an add makes the queue long enough to have one there:
  taken for the current row, that one and each before it, in the order or in the
  list, never played. `unstarted` says so from that play until a load makes a
  row current, or the queue is emptied or taken from the bridge. While it holds,
  an order has no row put first, an added row goes anywhere in it, and what
  comes next is the first row that can play (`indexNow`), shuffle on, off or
  switched meanwhile; Play goes on with the last song or, where that failed for
  good, moves on to that row. What the bar shows, a reload, a removal of the row
  there and a switch to the bridge's player still go by the kept index. Once a
  row is current, `addToOrder` puts each added row at a random place after it,
  and `removeFromOrder` takes a removed row out, the rest of the order as it
  was.
  The row playing, removed, gives way to the order's next playable row and,
  past the last of them, to its first, which goes on by itself only under
  repeat "all". Repeat "all" goes round the same order again. The order is not
  saved with the queue, so a reload draws a new one.
  At no track (backlog B1853) `enqueue` selects the first of the rows it adds
  that this browser can play, never an earlier one, by a stopped load: it
  starts nothing, asks no gate and is no action of the reader's
  (`readerAction`), so a switch of output outstanding goes on as it was. The
  page hands its cover over with the rows (`addOn`, `views.js`), since an
  album's rows state none. `letGo` is the one way to no track: for a Stop, for
  an empty queue taken from the bridge's player (this browser's music went on
  under a bar that showed no track), and for the last playable row removed. It
  stops the element and lets its source go, keeps no order, cover or count of
  failures, and tells the lock screen, since the load that lets the source go
  takes the pause's event with it: paused, and no song, while the session is
  this page's. **Don't draw an order with any index but
  the one that will be current, leave a queue without one while shuffle is on
  and the index is not -1, draw one again for a row added or removed while a
  row of this queue is current, take the last queue's kept index for a current
  row, put an added row before the current one, leave an index of the queue out
  of the order, start what an add selects or count the add as the reader's
  action, or leave the element playing, or its song on the lock screen, at no
  track.**
  (`TestAShuffledQueuePlaysEachOfItsTracksOnce`,
  `TestAShuffledQueueTakenFromTheBridgePlaysEachOfItsTracksOnce`,
  `TestAShuffledQueueRestoredAtALoadPlaysEachOfItsTracksOnce`,
  `TestTracksAddedToAShuffledQueueLandAheadOfTheOnePlaying`,
  `TestARowRemovedFromAShuffledQueueLeavesTheRestOfItsOrder`,
  `TestTheLastPlayableRowOfAShuffleOrderRemovedGivesWayToItsFirst`,
  `TestAnAddAfterAPlayOfNothingPlayableIsShuffledToo`,
  `TestTracksAddedAfterAPlayOfNothingAreEachHeardShuffled`,
  `TestTracksAddedAfterAPlayOfNothingAreEachHeardInTheirOrder`,
  `TestTracksAddedAfterAPlayOfNothingAreEachHeardOnceShuffleIsPressedAgain`,
  `TestTracksOfTwoAddsAfterAPlayOfNothingAreEachHeard`,
  `TestAnAddAtNoTrackSelectsItsFirstPlayableRowStopped`,
  `TestAnAddAtNoTrackDrawsItsShuffleOrderFromTheRowSelected`,
  `TestAnAlbumAddedAfterAStopPlaysOnceUnderItsOwnCover`,
  `TestAnEmptyQueueTakenFromTheBridgeLeavesNothingPlaying`,
  `TestAStopTakesItsSongOffTheLockScreen`,
  `TestAnEmptyQueueTakenFromTheBridgeTakesTheSongOffTheLockScreen`,
  `TestAnEmptiedQueueLeavesAnotherHoldersLockScreenAlone`,
  `TestAnAlbumPlayedAfterAStopIsOnTheLockScreen`,
  `TestAnAddAtNoTrackLeavesASwitchToThisBrowserToPlay`.)

- **Never read a track's place but by `placeNow`, play a retry before its seek
  or at the end, or check a cover's `v` by its record** (2026-12-27, backlog
  B1854 and B1844).
  The place. A network or a decode error is answered by giving the element its
  address again (`onError`, `static/player/audio.js`), and that load sets the
  element's place back to 0 and its length to none: a track that failed forty
  minutes in began again, and so did the bar. `kept` holds the place and the
  length across it, where the scrubber could seek. While it stands `placeNow`
  and `durationNow` answer it, to the bar, the saved queue, a switch to the
  bridge's player and the lock screen's relative seeks, and `standAt` moves
  it, so a seek made meanwhile wins; every other load ends it (`loadEl`). The
  reload's metadata seeks there, and only then the play asks its permit
  (`init`). Every start at a place seeks first too (`loadAt`), a queue taken
  from the bridge's player among them and Play over the error's message, which
  goes on from the place the bar shows. A track is retried again only more than
  30 seconds past its last error retried (`_retried`), so a file damaged at one
  place ends with the message.
  Both seeks are `seekTo`'s. A browser's `play()` over an element at its end
  goes back to 0 first, so a track dragged to its end during the reload, or one
  whose reload is shorter than its place, started over. Where the play follows
  by itself the place is a quarter of a second before the end at the latest:
  the track ends by itself, and the next one, repeat one and the gate go their
  ordinary way. Where nothing plays by itself the end stands, and Play there
  starts the track over. Both leave the start to a resume of the browser's own
  that waits on the gate (`resumeWait`): admitted it plays once, from the
  place, and refused it plays nothing.
  In the retry's wait the element is paused and silent while the music is meant
  to go on, so `state.playing` and `state.loading` both stand and the lock
  screen says that it plays: `state.playing` is what the bar shows, never proof
  that the element sounds. The bar's Pause pauses there (`toggle`), and the
  metadata then plays nothing. A start asked there shows the bar stopped at once
  (`requestStart`): were its barrier still out when the metadata comes, the
  Pause left standing would start the track. A switch to the bridge's player
  sends the place, playing (`handover`). The reload paused the element with no
  event, so no stop there has one either: `showStopped` tells the bar and the
  lock screen of such a stop, and of a play that never began (a Stop's `letGo`
  tells them itself). A source the browser cannot use tells the lock screen
  nothing by itself, since the next track usually follows it (`stopAtEnd` where
  none does), and a session this page has given up is left alone.
  The cover. A playlist's or a mix's cover has its picture's hash in its
  address (`coverVersion`, as `v`), so another picture has another address. The
  route (`apiPlayerCollectionCover`) hashes the bytes it serves and compares `v`
  with that: an upload replaces the file and then the record, under no lock a
  reader takes, so the record can name another picture than the one served. The
  picture its address names is kept for a year; another is not kept at all,
  since it would be shown in that one's place once that one was chosen again;
  and an address with no `v` is kept for a day.
  **Don't read the place or the length from the element while a reload is out,
  seek to the very end where the play follows by itself, play from a metadata
  handler while a resume waits on the gate, take `state.playing` to mean that
  the element sounds, end the retry's wait without telling the lock screen, or
  let a browser keep a picture under an address that names another.**
  (`TestARetryGoesOnWhereTheTrackFailed`,
  `TestWhatComesWhileARetryWaitsKeepsTheTracksPlace`,
  `TestNextWhileARetryWaitsLeavesNoPauseToPress`,
  `TestASwitchToTheBridgeWhileARetryWaitsHandsOverItsPlace`,
  `TestARepeatOneReplayBeginsAtItsStartThoughItsSourceFailed`,
  `TestATrackIsRetriedOnceForEachStretchThatPlayed`,
  `TestAnErrorBeforeAPositionedStartsMetadataIsRetriedAsItWas`,
  `TestPlayOverARetrysMessageStartsWhereTheBarStands`,
  `TestAPlaceAtTheVeryEndIsPlayedToItsEndAndNotStartedOver`,
  `TestAResumeDuringPlayOverAnErrorPlaysOnItsOwnAnswerAlone` and
  `TestEveryStopWithNoPauseEventIsToldToTheLockScreen` for the place;
  `TestACollectionSaysWhichPictureItsCoverIs`,
  `TestACoverIsKeptForAYearOnlyAsThePictureItsAddressNames` and
  `TestANewCoverHasAnAddressOfItsOwn` for the cover.)

- **A pairing request reads the endpoint list its QR carries before it takes the console's lock and writes a token, on the request's context, and looks at that context again once it holds the lock: one that ends while its list waits returns before the lock, and one whose context has ended when the handler acquires `Server.mu` performs no credential mutation; neither answers** (2026-11-23, backlog B997, from B989's review, and its second round, from round 1's). Until then the mint (`apiTokensMint`) and the rotation (`apiTokensRotate`) took `Server.mu`, minted or rotated the token (`Auth.Mint`, `Auth.Rotate`), and only then built the QR's alternates through `pairAlternates`, which called the provider (`Deps.Endpoints`, the API's `ReachableEndpoints`) with no context. That provider's Tailscale status read can wait behind another caller's at the API's status cache's lock (`tailscaleStatusMu`), up to its own bound, so a request whose client had left kept the console's lock for that read, the pairing requests behind it waiting on the lock, and had already written a secret nobody was shown. The handlers now read the list first (`pairingEndpoints`, waited for through `endpointsWithin`, as the console's endpoint list is), after their body's checks and before the lock, and hand it to `pairAlternates`, which takes the list, not the provider. A request that ends while the list waits returns before the lock, answering nothing (the handler writes no response and returns no error); the shared read goes on to its end and is cached for every caller. A public bridge, and a listen address with no port, read no list, as `pairAlternates` consulted none there before. Round 2: the handlers then waited for `Server.mu` and wrote with no look at the context, so a request cancelled while it waited behind another pairing write still minted or rotated (a rotation ending the old secret and its code, with nobody shown the new ones), and a request already ended went straight to the write down the paths that read no list (a public bridge, no provider, a listen address with no port). Each handler now looks at its request's context once it holds the lock (taken through `lockPairingWrite`, whose hook, `testPairingWriteWaits`, tells a test the write found the lock held), and returns answering nothing where it has ended. The guarantee is that look's: a request whose context has ended when the handler acquires `Server.mu` performs no credential mutation. After it, `Auth.Mint` and `Auth.Rotate` take their own lock and persist with no context, so a cancellation during that later wait can still precede a write. **Don't read the list under `Server.mu`, after `Auth.Mint` or `Auth.Rotate`, or with no context, hand `pairAlternates` the provider, or write a credential before the look under the lock; and don't promise that every cancelled request writes nothing: `Auth.Mint` and `Auth.Rotate` take their own lock and persist with no context after that look.** `TestAPairingRequestThatEndsWhileItsListWaitsChangesNoCredential` (the mint and the rotation, each with the shared read held: the handler returns at its request's end having answered nothing, no token made or rotated and no code issued, the rotated token's secret and code from before still working, and the read, let go, cached whole for `/v1/health`, asked once), `TestAPairingRequestEndedWhileItWaitsForTheLockWritesNothing` (the case holds the lock, the handler's arrival at it is signalled once its list is read, the request ends there and the lock is let go: nothing answered, no token made or rotated, no code issued), `TestAnEndedPairingRequestOnAPathThatReadsNoListWritesNothing` (an ended request on a public bridge, with no provider and with no listen port, each handler called directly, a provider wired there never asked) and `TestPairAlternatesPublicModeNeverConsultsTheProvider` pin it; with the provider called again with no context the first fails at the handler's return, with the list read after the mint or the rotation it fails at the unchanged credentials, and with the look under the lock removed the second and the third fail there.

- **A panic of the endpoint list's provider has exactly one reporter, decided by one claim: the provider's goroutine claims the answer for the caller as it hands it over, and the waiting caller claims it for the goroutine as it stops waiting at its context's end; whichever comes first decides** (2026-11-23, backlog B997, from B989's review). `endpointsWithin` runs the provider on a goroutine of its own, so a panic there has two possible reporters: the caller, which raises it again as a direct call would, and the goroutine, which logs it where no caller waits for it any more. B989's version logged it only where the context had ended at the recovery, and without its value: a cancellation landing after that look and before the hand-off left the panic neither raised nor logged, and one landing before the recovery while the caller had yet to choose between the answer and the context's end could have it logged and raised both. One `atomic.Bool` both sides compare and swap decides it now: where the goroutine's claim comes first, the caller, still waiting or yet to choose, raises the panic again whichever arm its select takes, and nothing logs it; where the caller's comes first, the goroutine logs it, its value under `panic` beside `stack`, the stack read at the recovery. A list handed over once the context has ended is dropped for the context's error. The wait's steps are seams on the server (`Server.testEndpoints`: the caller's choice, the goroutine just before its claim, and the goroutine's end). **Don't decide the log by the context at the recovery, return from the wait at the context's end without the caller's claim, read the stack anywhere but at the recovery, or log a panic without its value.** `TestAPanicAfterItsRequestEndedIsLoggedWithItsValue`, `TestAPanicWhileItsCallerWaitsIsRaisedAgainAndNotLogged` (which asks the log once the goroutine has ended), `TestACancellationBetweenTheRecoveryAndTheHandOffIsReportedOnce` (the goroutine held before its claim while the request ends) and `TestAPanicReadyBesideTheRequestsEndBeforeTheChoiceIsReportedOnce` (the caller held before its choice while both become ready, sixteen rounds) pin it; the context's look put back at the recovery fails the third and the fourth.

- **A console save of bridge.yaml that is refused or fails answers 500 `save-config` with what to do in words, never the error's text, and logs the error** (2026-10-30, B604, the 0.2.2 logging audit). `writeCfgUpdateErr` (the settings PATCH, the variants dir), the root add and remove and the three UPnP server writes wrote `err.Error()`, which names the config file, the lock beside it or a staged save (`config.BusyError` and its kin), and a console response names no path. `writeSaveConfigErr` answers `saveConfigRefusal`'s fixed message for the class, keeping each refusal's remedy (another writer's lock: try again; no lock manager: mount with local locking or start the lock service; a lock file this user may not open: give it the config file's owner and that owner's read and write, or remove it while nothing writes (B537 item 2); a file changed outside the holder, by the holder's kind since B535 (`changedOutsideRefusal`: changed in the save's own turn, make the change again or restart; removed, put it back, then restart; repointed, restart; not decoding, correct it, then restart; a deployment setting another writer changed, a setting the save changes that another writer changed too (a variable's included), or a merged file the next start would refuse where the one left would not, restart, naming those settings by their yaml paths, never a value; a file that writer left that the next start would refuse, correct it, never restart, since round 2); a boot read that resolved no file: restart once it resolves; a link to no file: point it; anything else: the log says why), and logs the error at Error, where the bridge's own files may be named, but for a file another writer left that would not load (`leftUnloadable`, wrapped or not), whose line carries none: the holder said why once for those bytes, value-free, and refuses every later save with the error it kept (2026-11-21, backlog B974). The status, the code and a `cfgAbort`'s answer are unchanged. The root add's and remove's own 500s for a failed wipe or prefix delete (`wipe-tracks`, `delete-tracks`) still write the store's error, which names no path the audit found, and are left. **Don't write a config save's error text into a console body; add a class to `saveConfigRefusal` with its remedy instead; and don't log the left-unloadable refusal's error again on the console's line, or drop another refusal's.** `TestAConfigSaveRefusalSaysWhatToDoAndNamesNoPath`, `TestAConfigSaveRefusalOfALinkToNothingSaysToFixTheLink`, `TestTheConsolesSavesAnswerARefusalWithoutThePath`, `TestTheUPnPServerSavesAnswerARefusalWithoutThePath`, `TestALeftUnloadableRefusalIsSaidOnceAndTheOthersKeepTheirReasons` and `TestAConsoleSaveBesideALockFileItCannotOpenSaysWhatToDo` pin it.

- **The console's backups read the snapshots' manifests and name no path, and the verification of a snapshot it takes is a job of the server's** (2026-11-09, backlog B653 PR 1; the rules of the verification itself are `backup.md`'s). `POST /api/backups` answers 201 once the capture is written, with `dirName`, `verification` (`PENDING`) and `sensitivity`, where it answered `snapshotDir`, or a 200 with `pruneWarning`, and runs the verification and the prune after it (`backup.FinishCapture`, over the capture whose ownership it holds until the verification has ended, so no prune removes the snapshot while its check waits its turn; at the `keep` the request gave or `EffectiveKeep`) as a job on the server's own context (`verifyInBackground`, `Deps.ScanCtx`), never the request's, joined in `ServeListener`'s drain (`bgBackups`), its verdict and the prune's warning logged by the snapshot's folder name, every verification error (including shutdown) logged with `write` and `recordRead`, first saying verification did not start for the three admission refusals with `WriteNone` (`VerifyResult.NotStarted`); otherwise switching on `Write`: only none/failed say not recorded, not-durable says written, not known durable, unfinished says it did not finish before give-up, unknown says its write outcome is unknown, and recorded/unchanged say the write ended (B653's seventh and eighth rounds). `GET /api/backups` answers each snapshot's two verdicts (`databaseState`, `filesState`, their reason codes, the check's level and time, the files that failed by their names in the bundle, `legacy`) and apart `newest` and `newestVerified`, from `backup.ReadStatus`, and no longer `backupsRoot`; the Jobs card's `newestDatabase`, `newestFiles` and `lastVerifiedAt` come from the same read, cached until the backups folder's modification time moves (`folderStamp`), which a snapshot made or removed moves and every verdict's write, and every veto's making, moves too (`backup`'s `stampChange`), in any process unless give-up skips that stamp; a bundle veto then reaches uncached readers immediately while the card can retain its reading until cache expiry or a folder change; the Settings page's Backups panel draws the list. **Don't verify on the request's context, answer the create before the capture is written, put a path back in a backups body, log a published or unfinished write as not recorded, or let a backups surface run a verification or read the live database.** `TestTheCreateAnswersWithTheSnapshotsNameAndNoPath`, `TestACancelledCreateRequestLeavesTheVerdictToCome`, `TestRepeatedFailedVerificationsThroughTheConsolesCreateStillPrune`, `TestTheDoctorTheAPIAndThePrunerAgreeOnEveryState`, `TestAnUnsyncedVerdictReadsAsNotVerifiedEverywhere`, `TestALeftVerifiedThatCannotBeRecordedReadsAsNotVerifiedEverywhere`, `TestAVerdictWrittenByAnotherCallerShowsOnTheJobsCardAtTheNextPoll`, `TestTheConsoleSaysARecordNotReadBackApartFromItsWrite` `TestTheConsoleSaysAVerdictWasWrittenButNotDurable` and `TestTheConsoleReportsCancellationAndEveryWriteHandoff` pin it.

- **…and a card's LIVE counters follow the gate its badge reads, never
  the pool's existence** (2026-09-29, backlog B113). The analysis pool is
  built on every bridge (#781), and `GET /api/analysis/stats` (the SSE
  `analysis` event, which paints the Jobs card's Queue line) set `pool`
  whenever `Deps.AnalysisPoolStats` was wired, which serve does on every
  bridge: with analysis off the card read "off" beside "0 queued · 0 in
  flight · 4 done · 0 failed (6 workers)" (measured on a real serve after
  four analyses and a switch-off), where the upscale tile leaves its pool
  out by the live gate. `getAnalysisStatsSnapshot` sets `pool` only while
  `enabled`, from the SAME read of `AnalysisActive`, so the two cannot
  disagree within a snapshot (the closure answers whatever the gate
  says); the line reads "—", as the upscale tile's live fields do, and the
  sweeper's lines stay, being the last run's (a pass the gate refuses
  records nothing). **Gate on the live gate, never the flag**: a flag
  switched on over a missing sox is the degraded card, and a handler that
  read `cfg.Analysis.Enabled` put the counters back there
  (`TestTheAnalysisPoolLineFollowsTheGate` moves the two apart;
  `TestServeAnalysisPoolLineFollowsTheLiveGate` boots serve both ways).
  **Residual: a job already RUNNING when the gate closed finishes**, and
  neither tile shows it: one per worker, seconds each (a DSD render
  minutes). A job still QUEUED is dropped since backlog B155 (the
  switch-off bullet under The CLI and the serve wiring); until then a pool
  drained its whole queue whatever the gate said (measured: 37 analyses in
  114 s after a switch-off, each an `indexed_at` bump), which this tile
  hid. **A comment that explains a gate by a pool, a
  sweeper or a card being ABSENT with the feature off describes the code
  before #770 and #781**: the /v1/health gating comment said no
  `upscale.complete` event can arrive because a disabled bridge has no
  pool and no `SetOnJobComplete` (both exist on every bridge; the flag
  goes with the feature because no job can be asked for, and a job
  already rendering at the switch-off still publishes one), `WithUpscaleEnqueuer` said
  it was wired "IFF" the flag and sox, and some thirty more said the same
  in the stats docblocks, the auto-optimize card, its PATCH reason ("the
  upscale pool is absent"), the fingerprint cache and a Settings hint
  ("the Jobs card stays hidden"). `api.AnalysisStats` carried a `pool`
  that nothing ever set and PROTOCOL.md says is not there; it went (no
  byte changed). **Every pool, sweeper and closure beside them exists on
  every bridge, and only the live gates move**: a test that "disables" a
  feature by wiring nothing tests a bridge serve never runs.
  `TestHealthOmitsUpscaleCompleteEventsWhenUpscaleDisabled` wired no
  `WithUpscale` and passed with the flag advertised on the gate's WIRING
  rather than its answer; it wires a gate answering false now and flips it.

- **A phone's bar is one row of its controls over its times' row, both times read-only either side of its 2px rail, its seek hidden, More laying out the rest; and what sits above the bar clears it as it renders** (2026-11-25, backlog B1021; 2026-11-29, CON025). Up to 768px the elapsed and total times are a row of the bar of its own under the controls (`.np-center`'s contents placed by grid areas), at the row's two ends (`justify-content: space-between`), read-only: the rule that hid the scrub row there left a phone the 2px rail alone, with no numbers. Since CON025 the rail stands in that row between the two times (`grid-area: scrub`, its inline margins the times' width), where it stood on the bar's top edge. The seek stays hidden up to 768px, and wider it is as it was, landing at its change alone: the engine of B1021's touch audit fires no change after a touch, so a seek shown under a finger would preview and never land, and the touch seek is an item of its own. The rail, which shows up to 768px and, from 769px, on a coarse pointer's folded row (the entry on a finger's sizes), paints where the track is at every tick and never a seek's preview (`setRail`): a preview the seek began in a wider window (an input with no change after it, which a resize to a phone's width can leave) holds the scrubber until a change, and a rail painted with the scrubber stood still with it while the track played. B1021 gave the words a row of their own up to 480px, beside the output and the queue, the transport a row under them and the times the last, as from 481px to 768px (at 320px the words had shared one row with the transport and rendered 8px wide), and hid the bridge's cover and its Mute up to 640px, their widths the words'. Since CON025 the bar is one row of its controls up to 768px, whatever the pointer: the cover and the words, Play and Next, Output where the bridge's player is offered, and More (`refs.more`, the one control the change adds, its `aria-expanded` the bar's state and its `aria-controls` the bar), over the times' row; what that row has no room for (the toggles, Previous, Stop, the bridge's Queue, this browser's Mute and, up to 640px, the button that opens Now Playing, B1995) waits while More is closed (`.npbar:not(.npbar-more)`), and More, open (`.npbar-more`), lays the bar's own nodes out again by one template, the words beside the extras, the whole transport, then the times, its rows 8px apart, and by one override after it where the window is 500px tall or less and 720px wide or more, its one row holding every control over the times but the button that opens Now Playing (B1995: it would take 52px of the words' 80, and the cover and the words open the same page), so no window height falls between two blocks. There the bridge's ten buttons leave its words the window's width less 640px, 80px at 720 (in the engine of CON025's layout measurements, from 641 to 768 wide); narrower, a short window keeps More's rows: the one row left the bridge's words 1px at 641, and up to 640px its eight buttons ran 14 to 36px over the transport at 320 and 375 wide and left the words' column nothing, the title's link with it. More moves no node and calls nothing but its toggle of the bar's class (`setMore`, run through `keepFocus` since B1995); an empty browser output folds More (the strip, or the bar hidden), and stopping the bridge's player keeps More as it was. In the engine of CON025's layout measurements at 390 by 844 and at 320 by 568 the bar was 133.4px tall in its two rows of controls and is 82.4px in its one, 138.4px with More open (130.4px while its rows stood 4px apart), the empty strip 70px and now 63px. Up to 359px the cover is hidden in both outputs, its width the words' (at 320 the title keeps 76px of its 87px; at 390 it shows whole beside the cover, in 92px with the bridge's player chosen), so a phone from 360px shows the bridge's cover again; the bridge's Shuffle and Mute, disabled while it is chosen, stay hidden up to 640px, More's rows included. At every window measured, from 320 by 480 to 1440 by 900, every action of each output is reachable in the folded row or after one press of More, More reachable folded and open and folding the bar again (this browser's toggles, Previous and Mute after More up to 768px, the bridge's Previous, Stop, Repeat and Queue, and the empty strip's Output in its row). Every button of the bar is 44px square at every width and under every pointer since B1995 (up to 640px, and under a coarse pointer, until then); and up to 640px and under a coarse pointer the words' block (`.np-meta`) is grown to the column and at least 44px tall, the words centred where they stood: CON025's first PR laid the title's link over it (the link's `::after`), its hit area a 44px square at every such window measured where its box had been one line of its words, a one-letter title's 11 by 16px, and since Now Playing the bar's opener covers the block and the cover, the title its words alone wherever the bar is one row (the entry on Now Playing). In this browser the times, the rail and the fetched band are painted at every render as at every tick (`paintBrowserTimes`), so a track change or a switch to this browser shows the new track's at once, not the last one's until the next tick, and a track whose length is not in, or which cannot seek, shows no band. Since CON025 the bar is docked at the window's foot, from where the content begins to the window's right edge, its top edge a line and its shadow cast up over the page (it floated 14px above the foot, rounded, the page scrolling under its gaps), its bottom padding holding the safe area, which its rendered height carries: main's bottom padding is that height and 24px, and the menu and the panel stand 8px above it. The bar's rows are not `--bar-h`'s, so `mount` hands the bar's rendered height to the page (`--np-bar-h`, from a ResizeObserver on the bar), which `--player-bottom-inset` (main's bottom padding), the output menu and the queue panel read, `--bar-h` until it has; the menu and the panel stay within the window above the bar, the queue within half of it where that fits, each scrolling inside (at 568x320 the queue's top sat at -24px and the menu's at -121px); the shell's drawer, open below 1024px with the bar shown, ends above the bar as it renders (on a 568px phone its foot was under the bar); and the A–Z rail fits between where it sticks and the bar (`--az-foot`, the window's foot without one), its letters shrinking to fit (`min-height: 0`), each clipped to its own box so that a tap at a shrunken letter lands on it, so every one is there to tap on a 568px phone (27 of 27 in the engine of B1021's touch audit, against 21 before), and below 1024px it sticks below the shell's top bar (65px), which covered its first letters, and at every width below a list's pinned head (`--az-top`, the entry on a list's place); where the window is short (500px or less, a phone held sideways) its letters take seven columns of four rows, since one column of 27 cannot stand between the top bar and the bar there (7 of 27 reached at 568x320). In the engine of B1021's touch audit, touch adjustment hands a tap on an empty letter's click to the nearest live one, its pointerdown reaching the empty letter itself at the contact point (at 568x320 with three live letters 8 of 24 empty taps jumped), so one capture listener a document records what every pointer went down on (ui.js's `pointerDown`), and a pointer's click (detail above 0) on a live letter jumps only where that pointer went down on that letter or outside the rail, and takes the record; a key's click (detail 0) is its letter's own and leaves it (a rail's own record, cleared by a live letter's click alone, refused a click handed to a live letter after an empty tap that made no click, and a key's click cleared a held touch's). Since the rail's scrub (the entry on the rail's kinds) a touch's or a pen's tap on the rail jumps as it goes down, and its click, the scrub's, jumps nothing: the record holds the pointer's type beside its target, and a mouse's click keeps this rule. **Don't hide a phone's times, show its seek (up to 768px) while the seek lands only at its change, which the engine of B1021's touch audit fires after no touch, or paint the rail with a seek's preview; size the bar's buttons for a finger by width alone, or lay the folded bar out in rows; place what sits above the bar by `--bar-h` alone, or let the drawer, the output menu or the queue panel reach under the bar or past the window; or let the A–Z rail scroll inside itself, stick under the shell's top bar or the list's head, stand in one column a short window cannot hold, jump from a tap that began on an empty letter, or keep where a pointer went down past the next pointerdown.** `TestThePhoneBarShowsItsTimesAndItsWordsButNoSeek`, `TestWhatSitsAboveTheBarClearsItAsItRenders`, `TestTheDrawerAndThePanelsStayClearOfTheBarAndInTheWindow`, `TestTheRailTakesColumnsWhereTheWindowIsShort`, `TestTheBarIsOneRowAndItsMoreLaysOutTheRest`, `TestTheBarsOpenerTakesAFingersSquare`, `TestThePhoneBarKeepsItsWordsWithTheBridgeChosen` and, in the bar's harness, `TestTheBarsMoreLaysItsOwnControlsOutAgain`, `TestTheBarCarriesItsSeekAndBothTimesAndSaysHowTallItIs`, `TestTheSeekLandsOnlyAtItsChange`, `TestTheRailFollowsTheTrackPastAPreview`, `TestATapOnTheRailJumpsOnlyFromTheLetterItBeganOn`, `TestTheRailTakesEveryPointerDownForItsClick` and `TestARenderPaintsThisBrowsersTimesRailAndBandForTheTrackItShows` pin it; what the rules did in a real engine, width by width, while the phone's seek was shown, is the record's evidence from the engine of B1021's touch audit, and the record says what of the bar without it is not measured there yet; the one row's heights and reach are CON025's record's evidence from the engine of its layout measurements, not measured in the engine of B1021's touch audit.

- **In this browser a DSD row says that the bridge's player plays it, by its catalog way, and the album's count line says how many and points to Output** (2026-11-25, backlog B1021). `playFor`'s browser branch adds to `unplayableReason`'s words "the bridge's player plays it" and the way the bridge's player's chip names ("DSD128, native", DoP, "converted to PCM", never bit-exact) for a row whose `bridge.way` is not `none`; a way of none, or no bridge field, keeps the browser's words alone, and with the bridge's player chosen the chips are as they were. A row is playable here exactly where the queue plays it (`resolvePlayable`: its own file this browser's decoder takes, its fresh variant, or an engine-dependent attempt), so the row, the count line and the album's controls agree with what Play does: a universal row whose type the decoder does not take, with no variant, disabled nothing and its Play asked the barrier and played nothing, and a row with no play field read as playable; such a row reads "Not playable in a browser" where `unplayableReason` has no words, so the reason its title names is there. A source this browser confirmed it cannot decode (a decode failure the byte probe confirms) is recorded by its key, the row's path and the variant its play names (format.js's `sourceKey`, captured where `resolvePlayable` chooses the source, never the element's URL, which a retry stamps), in a set the page keeps until it reloads, which `resolvePlayable`, and so the queue's skip, `playFor`, the count line and the album's controls, read; the catalog's `play` stays as it was sent, where `markUnplayable` marked it in place and the queue stored for a reload kept the mark past it, and a DSD row whose one browser variant failed kept its Play; a replacement at the same path and variant stays refused until a reload, and another variant the server offers is a source of its own. The count line (`unplayableNote`) says how many of the rows this browser cannot play the bridge's player plays, "choose it under Output, which says whether it can be chosen now" (the pick can be held while the catalog still describes the row), and points at Download in those rows' menus, at every width, since a phone's rows have the menus too (B2040; until then it named a link in the row, which the page hid up to 640px together with these words). A row's reason chip wraps within 12rem, and up to 640px takes a line of its own under the title, so no page runs sideways and no title is squeezed past what the chip was before. **Don't call a converted row bit-exact, say from the catalog that the bridge's player can be chosen now, name a Download that the rows' menus do not hold, decide a row's playability in this browser but by the queue's own question (`resolvePlayable`), let a source this browser confirmed it cannot decode play again before the page reloads (its row's path and the variant its play names, a replacement at the same path and variant included), key one by anything but those, or leave a row it cannot play without a reason the page renders.** `TestADSDRowSaysWhereItPlays`, `TestTheAlbumsCountLineSaysHowManyPlayWhere`, `TestAnAlbumAsksThisBrowserWhatTheQueuePlays`, `TestAFailedVariantIsThatSourceAlone` and `TestRowsFollowTheChosenOutput` (in the bar's harness) and `TestTheDSDChipWrapsUnderItsTitleOnAPhone` pin it.

- **Where no row of the edition an album shows plays on the output chosen, its Play, Shuffle and Add to queue are disabled, each naming the count line that says why** (2026-11-25, backlog B1021). A Play that could start nothing still asked the bridge for the start's barrier (`gateStart`'s switch-out) before it said "Nothing in this selection can play in a browser"; disabled, it is inert, and one row the queue plays makes the three live again, Play then asking the barrier as every start does. With the bridge's player chosen Shuffle stays off, since it plays its queue in order; the page follows the output in effect, which boot.js redraws the route for (`listen` compares the pick with the player offered, so GET now saying no player is wired redraws the album for this browser, where it stayed drawn for the bridge's player); a row that played here at render and no longer does, its source confirmed undecodable, redraws the open album once (a listener on audio.js's snapshots comparing the rows `playFor` found playable at render, removed before the redraw, and one redraw a failure for the page, `failures`), the page that started the play included, where the album had kept a live Play that asked the barrier again for nothing; playlists, mixes and favorites read the set at their next render and do not redraw live, and `collectionActions` hides rather than disables where nothing plays, both left for the next PR; and on a touch screen the three are 44px square. **Don't leave an album's Play live where no row plays on the output in effect, or once this browser has confirmed its rows' sources undecodable (the page that started the play included), redraw the album on the output's pick alone or more than once a failure, give a control this disables its reason in a title alone, or admit an album's start but through the gate.** `TestAnAlbumNoRowOfWhichPlaysHereOffersNoPlayShuffleOrAdd`, `TestAnOutputSwitchRedrawsAnAlbumsRowsLineAndControls`, `TestAnAlbumRedrawsWhenTheOutputFallsBackToThisBrowser`, `TestAConfirmedDecodeFailureDisablesTheAlbumsHopelessPlay` and `TestADecodeFailureClosesTheAlbumThatStartedIt` (in the bar's harness), `TestAnOutputSwitchRedrawsTheRoute` and `TestAnAlbumsControlsTakeAFingerOnATouchScreen` pin it; since B1023 the rows are those of the edition an album shows, which `TestAnEditionThatPlaysNothingHereSaysWhy` and `TestAnEditionKeepsThePagesFailedSources` pin, and a pick of an edition is no redraw (`TestAPickRepaintsThePageInPlace`).

- **An album whose folders hold the same songs shows one edition at a time: each a folder by the catalog's disc-folder fold, where a song repeats across them, the best the output chosen plays by default, with its own rows, count line, controls and stat line; Delete stays the album's, every file of every edition, its confirmation naming each edition it moves and each it leaves alone** (2026-11-25 and 2026-11-26, backlog B1023 and B1036). The catalog's album is its tags' (`dupes.AlbumIDOf`, the phone's identity), so a DSD rip, a hi-res download and a CD rip of one release were one album of every copy, side by side in the catalog's order (resolved disc, track, path), an untagged DSF row above Disc 1, and Play, Add to queue and Delete took every copy. `views.js`'s `albumEditions` takes a row's folder by the catalog's fold: its path's parent, or that parent's parent where the parent is a disc folder by `dupes.discNumberForFolderName`'s rule (the whole name, cd, disc, disk, vol or volume, each letter as `unicode.ToLower` folds it, so a dotted capital I is an i and the Kelvin sign a k and neither a long s nor a dotless i is one, between Go's white space, `unicode.IsSpace`'s, which holds U+0085 and not U+FEFF, where JavaScript's `\s` and `/i` read each the other way, then a number whose last one or two digits past its zeros are the disc, in a path of three parts or more; `CD0` folds to disc 0, as the catalog's fold does), never `extractors.go`'s folder-art rule, which takes `CD-1` and `Disc 1 - Bonus` and not `Vol 2`; an SACD image's stereo area, `Album.iso/st`, is a folder like any other on both sides, so two rips of one image are told apart by the end of their paths that differs. An album is in editions only where a song repeats across its folders: two rows of two folders with the same resolved disc (its tag, else its disc folder's number, else 1) and the same nonempty name (its title, else its file's name past a leading track number, lowercased, every run of other than letters and digits one space), never a track number, which the scanner takes from a file's name too; so a release kept in sibling folders, a bonus folder and untagged folders whose first files are numbered 1 stay one edition, drawn as before but for their headings. An edition's format is the one most of its rows share (`dsdName` for a DSD row, `formatChip` else, a tie to the better), its words its format and count (`DSD64 · 13`, named `DSD64, 13 tracks`), its folder's name added where another reads the same and the shortest end of its path that tells it apart where the names match too. The picker, a group named by its word Edition between the stat line and the count line, offers the editions in an order the same on every output (DSD by its 1-bit rate, then PCM by depth and rate, then the rest; then more rows; then the folder), and the page opens on the best the output chosen plays, compared term by term: whether any of its rows plays there, the key most of its playing rows share (format.js's `rankFor`, by `playFor` and `resolvePlayable`: on the bridge's player native, DoP, PCM, then converted, which is never bit-exact, a DSD way by its 1-bit rate and PCM by depth, then rate; in this browser its own file before a copy, so an own lossy file before a lossless copy, then the depth and the rate of what plays; where nothing plays, its format's), how many play, how many rows, then the fewer folders, the shorter path and the one that sorts first, both in UTF-8's bytes as Go's are (`dupes.outranks`' tail). One slot (`editionShown`), keyed by the album and the output, holds the edition shown, picked or the default, so a redraw for a variant job or a decode failure keeps it, and another album, a reload, a link opened afresh and a change of output show the default, a change made while no album page is shown too: the output's own subscription (`currentOutput().subscribe`, which `listen` turns into boot.js's redraw) lets the slot go at each change of the output in effect. A pick repaints the head and the Tracks panel in place from the album fetched, the picker kept and only its `aria-pressed` moved, so the pressed option keeps the focus: no request, no `player:rerender` and no `route()`, which would move the focus to the page's title; a mixed album's source names are read once a render, so a pick waits for nothing, and a pick on a page the route has left paints nothing. Play, Shuffle, Add to queue and a row's own Play take the edition shown; on the bridge's player an album in editions is sent as the paths it shows (`{tracks}`: its album's id is every edition's), and so is an album of one edition whose catalog counts tracks its page does not show (its `trackCount` against its rows: the album's rows skip a row deleted or suppressed since the catalog was built, which the id still expands to), an album shown whole by its id. Where the page sends paths, an edition past the control's bounds (20,000 paths of 1 to 4,096 bytes in 8 MiB, a KiB left to the rest of the body) has Play and Add to queue disabled in words that say what to do, the count line named beside them where both apply, since the control's own words send a playlist by its id, which an edition has none of; on every album page a title sends nothing where the list it was drawn in is past them (a source filter's narrower list its own, the bound taken once a list), named by those words, which on an album sent by its id send the reader to Play, its toolbar live; other pages' titles send as they did; and on every page the add to the queue in a row's menu (the row's own Add until B2040) sends nothing where the row's path is past its bound, the menu saying why. The count line, the disabled rule and the stat line are the edition's (its discs, tracks, duration and size, an SACD image's size counted once, its format in the chip, the album's year). Delete is the album's, as before editions: one button made once a render (`deleteButton`), the settings read once, which each pick moves into the repainted row; its request is the album's (`trashing`, one map by album id: the paths asked, the render of the album shown now, which each render of it takes at its start, and an answer kept for that render's Delete), so a redraw (an output switch, a variant job, away and back) builds a Delete that reads Deleting… and is disabled while the request is out, and no second Delete is live beside one under way. The answer (`trashAlbum`, which holds no node) goes only on a Delete made for the files asked, compared as a set (`sameFiles`, the same paths in any order, the paths each Delete was made for kept by its button, `madeFor`): on the album's Delete shown when it lands, found by its id (`album-delete`) and its album, where it was made for them, one made for other files given back (`Delete…`, live), since a redraw while the request is out builds its Delete over the files it shows; else, where the album's render shown then has not built its Delete yet (its settings still out), to the Delete that render builds, if its files are the ones asked; else nowhere, an answer for an album not shown changing nothing on the page or on that album's old Delete; each album's request is its own, and each answer clears only its own; a later render of the album builds a fresh Delete. Until LOWS33 the answer went on whatever Delete was shown, and a Delete built later compared the paths by position, so a redraw over other files said an answer for files it did not hold, and the same files in another order took none. A refusal gives the Delete shown back and is said wherever the reader is, as before, and an answer whose every file failed says so on the Delete, disabled, as before. It moves every file of every edition but routed tracks (said, as before) and an SACD image's, which are no files. Its confirmation names the album and the files and, on an album of two editions or more, each edition whose files it moves, by its name, with how many files it moves of it, whichever edition is shown (an edition's routed rows are no files of it: `FLAC 44.1/16, 2 tracks, Mix: 1 file`), then that they stay recoverable, then each edition it leaves alone, with why (`an SACD image, whose tracks are not files`, `on an upstream server`), and says how many tracks on an upstream it leaves alone, as before; it never says it deletes every edition, which an edition it leaves alone would make false. Until backlog B1036 it said only how many editions held the files (`Move 30 files of 3 editions of "<album>" to the trash?`), so a reader who picked the CD rip and pressed Delete, meaning that rip, moved the DSD rip's files too, and every paired phone lost both editions' rows until a restore and a rescan. An album of one edition keeps its words, and says how many tracks of an SACD image it leaves alone, after the upstream's sentence; the page stays as it was. A Delete of the edition shown, with the reconciliation of its answer, was built and taken out, for a later item. A row's heading disc is its tag, else its disc folder's number, else 1 where any row of its edition has either, on every album page, so no untagged row stands above Disc 1. B1021's failed sources and their one redraw a failure stand as they were: the watcher reads the rows of the edition shown, each paint's, and a pick is no redraw. What stays album-wide or open: the Variants tab, About and the booklet; the album grid, the artist page, search, mixes, playlists and the iOS app; copies within one folder, and copies with no name in common, stay one edition; a folder that repeats no song beside other editions is an edition of its own; a disc tag of 0 reads as untagged, since the wire omits it; and a Delete of the edition shown, whose answer's reconciliation is that later item's. **Don't group an album's editions by anything but the catalog's fold (`dupes.discNumberForFolderName`'s rule, never the folder-art one, its white space and its letters' case Go's) or a song repeated across them by anything but its resolved disc and its name, rank them but through `playFor` and `resolvePlayable`, send a multi-edition album, or one whose catalog counts tracks its page does not show, to the bridge's player by its id or an edition as its folder, let a pick request the album again or redraw the route, remember a pick past a reload or a change of output wherever it is made, draw a picker for one edition, let Delete move less than every file of every edition, or a routed track or an SACD image's, let its confirmation leave out an edition whose files it moves or one it leaves alone, count an edition's files by its rows or say it deletes every edition, make a second Delete a pick or a redraw could leave live beside a request, show an answer on any Delete but one made for the files asked, compared as a set, or send a title's list or a row's path past the bridge's player's bounds from an album page.** `TestAnAlbumOfOneEditionDrawsAsItDid`, `TestAnAlbumsEditionsAreItsFoldersOneShownAtATime`, `TestADiscFolderBelongsToItsEdition`, `TestAnEditionHeadsAnUntaggedRowByItsDisc`, `TestTheDefaultEditionIsTheBestTheOutputPlays`, `TestAnOutputChangeChoosesTheEditionAgain`, `TestPlayShuffleAndAddTakeTheEditionShown`, `TestAnEditionThatPlaysNothingHereSaysWhy`, `TestAnEditionKeepsThePagesFailedSources`, `TestAPickRepaintsThePageInPlace`, `TestAReloadShowsTheDefaultEdition`, `TestAnSACDImageIsAnEditionOfItsOwn`, `TestAnEditionPastTheBridgesBoundsIsRefusedInWords`, `TestAnOutputChangeAwayFromTheAlbumShowsTheDefault`, `TestAnEditionsRowsAreHeldToTheBridgesBounds`, `TestAnAlbumsDeleteMovesEveryEditionsFiles`, `TestAnAlbumsDeleteNamesEachEditionItMoves`, `TestAnAlbumsDeleteKeepsItsRequestThroughARedraw`, `TestAnAlbumsDeleteAnswerIsSaidOnTheDeleteShown`, `TestEachAlbumsDeleteKeepsItsOwnRequest`, `TestAnAlbumTheCatalogCountsMoreOfGoesAsTheRowsItShows` and `TestAnAlbumSentByItsIdHoldsItsRowsToTheBridgesBounds` (in the bar's harness), `TestTheConsoleFoldsDiscFoldersAsTheCatalogDoes`, which holds `testdata/disc-folder-fold-cases.json` to `dupes.Resolve` as the harness's `TestADiscFolderBelongsToItsEdition` holds it to the console's fold, and `TestTheEditionPickerTakesAFinger` pin it.
- **Where no row of an album plays on the output chosen, its Play, Shuffle and Add to queue are disabled, each naming the count line that says why** (2026-11-25, backlog B1021). A Play that could start nothing still asked the bridge for the start's barrier (`gateStart`'s switch-out) before it said "Nothing in this selection can play in a browser"; disabled, it is inert, and one row the queue plays makes the three live again, Play then asking the barrier as every start does. With the bridge's player chosen Shuffle stays off, since it plays its queue in order; the page follows the output in effect, which boot.js redraws the route for (`listen` compares the pick with the player offered, so GET now saying no player is wired redraws the album for this browser, where it stayed drawn for the bridge's player); a row that played here at render and no longer does, its source confirmed undecodable, redraws the open album once (a listener on audio.js's snapshots comparing the rows `playFor` found playable at render, removed before the redraw, and one redraw a failure for the page, `failures`), the page that started the play included, where the album had kept a live Play that asked the barrier again for nothing; playlists, mixes and favorites read the set at their next render and do not redraw live, and `collectionActions` hides rather than disables where nothing plays, both left for a later item; and on a touch screen the three are 44px square. **Don't leave an album's Play live where no row plays on the output in effect, or once this browser has confirmed its rows' sources undecodable (the page that started the play included), redraw the album on the pick alone or more than once a failure, give a control this disables its reason in a title alone, or admit an album's start but through the gate.** `TestAnAlbumNoRowOfWhichPlaysHereOffersNoPlayShuffleOrAdd`, `TestAnOutputSwitchRedrawsAnAlbumsRowsLineAndControls`, `TestAnAlbumRedrawsWhenTheOutputFallsBackToThisBrowser`, `TestAConfirmedDecodeFailureDisablesTheAlbumsHopelessPlay` and `TestADecodeFailureClosesTheAlbumThatStartedIt` (in the bar's harness), `TestAnOutputSwitchRedrawsTheRoute` and `TestAnAlbumsControlsTakeAFingerOnATouchScreen` pin it.

- **The bar shows the cover of what it plays, in both outputs: the bridge's heard entry's from its queue row, and this browser's track's own where its row states one, else its queue's; one painter keeps the image while its URL holds, the square itself no link since Now Playing (the opener over it opens `/now`) and the title the album's link, moving with the album** (2026-11-25, backlog B1021; 2026-11-30, CON025). On a laptop, with the bridge's player playing a DSD64 track, the bar's square was empty while the album page showed the cover. With the bridge's player chosen the bar painted no cover (`paintBridgeTrack` cleared the square), and once this browser took the bridge's queue it painted the queue's one cover (`albumArt`, which `take` leaves), another album's or none. A catalog row (`playerTrackDTO`) carries `artworkMBID` and `artworkVersion`, the album DTO's names, so `coverURL` takes a row as it takes an album; `hydrateByPath` alone fills them (the bridge's queue, a read back's handover and a switch-out's answer, which `hydrateRecord` hydrates), from the album the catalog files the track under (`cat.AlbumByID` of its `albumId`), the cover the album page draws, and there always: `artworkMBID` is a pointer, so an album with no cover is an empty string the row carries, while every other answer (the album detail, a playlist, a mix, favorites) leaves both out as before. With the bridge's player chosen the square shows the heard entry's cover (`coverURL(row, 500)`, the album page's URL, its bytes cached by their version), its title its album's link as this browser's is (until Now Playing the square was linked to the album and named for it), and an empty square until the entry's row is read. In this browser a row that states its cover, an empty one included (a queue taken from the bridge's player, which `take` copies whole and the saved queue keeps across a reload), shows its own, and any other the queue's. One painter serves both (`paintArt`): it replaces the image only when the URL changes, so a render that changes nothing keeps the element; until Now Playing it moved the square's link with the album whatever the image did, since a local cover is named by its bytes and two albums can share one URL, and since then the square holds no link: the opener over it opens `/now`, and the title, drawn at each paint for the track's album, is the album's link; an image that fails to load gives way to the mark and is not asked for again while the bar shows that cover, no cover between included, and once the bar has moved to another, an album's with none included, it is asked for afresh when the bar comes back to it (in the engine of B1021's touch audit, a cover that failed, then another, then the first with its answers back: the first had kept the mark, asked for no more); the failure of an image the bar has moved past changes nothing; with a track and no cover it draws the pages' mark (`.cover-empty`'s ♪, held inside the square by `.np-art`'s position and sized for its box), with the bridge's player chosen the mark too for an entry whose queue row holds no track (the catalog no longer has it), and with no track, or an entry whose row is not read yet, an empty square, as the strip always drew. A handover leaves out the entries the catalog no longer holds (`handoverOf`), so after a switch to this browser the next survivor's own cover shows, the mark for one whose album has none, and an empty strip where none survives, never the queue's cover. Up to 359px the cover is hidden in both outputs, its width the words' (the phone's bar's entry; from B1021 to CON025 the bridge's was hidden up to 640px). **Don't fill a row's cover fields but in `hydrateByPath`, leave out the empty cover an album without one answers there, take a queue's cover over a row's own, rebuild the image on a render that changes nothing, keep a link on the album the bar has moved from, or keep refusing a cover that failed once the bar has moved to another.** Left open: the bar reads the queue again only when `queueRev` moves, so a cover the catalog gains while the same entry plays shows at the next read; this browser's one cover for a queue it builds (an album added to it, a queue added after Stop, favorites) and the lock screen's artwork stay `audio.js`'s. `TestTheBridgesQueueAndItsHandoversCarryEachAlbumsCover` (one track of two carrying the cover, the album's stored version in every answer) and, in the bar's harness, `TestTheBarShowsTheCoverOfTheEntryTheBridgePlays`, `TestACoverThatFailsGivesWayToTheMarkAndOneLeftBehindChangesNothing`, `TestThisBrowserShowsTheCoverOfTheTrackItTookFromTheBridge`, `TestAHandedOverAlbumWithNoCoverKeepsTheMarkAfterAReload` (reloaded over what the take stored), `TestACoverThatFailedIsAskedForAgainOnceTheBarHasShownAnother`, `TestThisBrowserAsksAgainForACoverThatFailedOnceItHasShownAnother`, `TestTheBridgesEntryTheCatalogNoLongerHoldsShowsTheMark` and `TestASwitchToThisBrowserShowsTheCoverOfTheTrackThatSurvives` pin it, with `TestTheBarDrawsNothingToMuteAndTheSectionsSayTheyScroll` for the mark's place and `TestTheBarsOpenerIsOneLinkToNow` for the square with no link and the title the album's.

- **Every button of the bar, on Now Playing too, is 44px at least whatever the pointer and the width, by `.np-btn`'s one floor; wherever a coarse pointer is, at every width, so are the bar's seek, its volume and its opener, over the cover and the words where the bar is one row (on Now Playing the title's album link), its menu's picks and its queue's entries, the player's sections and crumbs, an album's controls and editions and the operator controls, these and the bar's buttons 8px apart side by side and row to row; the bar's padding and gaps, Now Playing's too, keep their pixels whatever the browser's font size; the bar is one row of its controls up to 1219px, and at every width under a coarse pointer (`refs.row`'s one query), a mouse's times and seek under it past 768px, More laying out the rest in rows of the bar's own nodes by one template and one override, a short window's one row from 720px, and from 769px its words' column 104px at least (160px in a short window) and its seek shown, 44px wide; a mouse's three zones from 1220px hold what their controls need, this browser's volume and the bridge's chip from 1310px, the bridge's volume nowhere; the docked bar's format chip keeps its whole text in a box 9em wide, on as many lines as it takes; `.np-expand`, the opener's link again, shows that Now Playing is there, in the one row only where the words keep 120px; the bar's, its panels', the sections' and the crumbs' hover paints wait for a pointer that hovers** (2026-11-25, backlog B1021; 2026-11-29 and 2026-11-30, CON025; 2026-12-29, backlog B1995). The floors were by width (the bar's 44px, a switch's row and the gear up to 640px, the drawer's below 1024px), so a tablet and a touch laptop met a mouse's sizes: by touch at 834×1194 in the engine of B1021's touch audit, 40 and 32px bar buttons 2px apart, 39px picks, 33px queue entries 2px apart with a 26px Remove, 35px sections, 25px crumbs, 32px buttons, 31px selects, 22px switch rows, 21px disclosure rows, 32px gears and 12px radios. The query is `(any-pointer: coarse)`: a touch laptop's main pointer is its touchpad, which `(pointer: coarse)` reads alone. One block in each stylesheet: player.css's for the bar (its buttons 8px apart; their 44px stood there too until B1995 made it every pointer's, below), the output menu's picks, the queue panel's entries, 44px tall and 8px apart since a mis-tap jumps the bridge's queue, each Remove 44px and 8px from its entry, and the sections and crumbs 44px, their words centred by `align-content`, which keeps a crumb's ellipsis; app.css's for `.btn`, `select`, `label.checkbox` and `summary` (44px; a summary's words centred beside its marker), an `<a class="btn">` made an inline-block a min-height grows (the rule on one in running text), the gear 44px, a radio's glyph 24px in a 44px label row, and the Player page's DAC radio, which no label holds and whose row takes no tap, a 44px target itself. The floors main set by width stay, so a fine pointer measures the base's sizes at every width but a phone's text (the entry on a phone's pages) and, since B1995, the bar's buttons; and these floors reach the album page's buttons (`.btn`) and the album grid's toolbar selects (`select`) by class and element. Since CON025 the edition picker's buttons take theirs wherever a coarse pointer is, in one `(any-pointer: coarse)` block with the album's controls, which both keyed on `(pointer: coarse)` until then: in the engine of CON025's layout measurements, a touch laptop simulated, they were 25px tall, and in every coarse run measured they stood 4px apart; they are 44px tall at least and 8px apart now (the album head's entry). The output menu is a column the room above the bar caps, and a pick's floor stands in for a flex item's own minimum, its words' height: in the engine of B1021's touch audit, by touch, a short window squeezed the bridge's pick to 44px and ran its words over the line below it, by up to 72px (at 568 by 320 and 844 by 390, and at 320 by 568 while a long title played), so each child of the menu keeps its height whatever the pointer (`flex-shrink: 0`) and the menu scrolls inside. From 641px B1021 gave a coarse pointer's bar rows: in one row at 834px the bridge's transport needed 316px of the 265px its column had, and in the engine of B1021's touch audit its DSD chip lay over Stop and Repeat, so `.np-center`'s contents became rows of the bar's own (its 560px cap no longer applies), three by one template (the words beside the extras, the transport, the times, with the seek between the times and the rail hidden from 769px, as in one row), and by one override after it, where the window is 500px tall or less (a phone held sideways, a touch laptop's short window), two in two columns, the words beside the transport and the times beside the extras: with the extras beside the words, the volume a pointer that hovers keeps from 769px (240px of extras) laid the cover over Previous at 769 by 390 and 1024 by 390 (in the engine of B1021's touch audit, the hybrid simulated: it gives a touch context `(hover: none)` and a mouse's `(any-pointer: fine)`, so a mouse's context was served the stylesheets with `(any-pointer: coarse)` read as `(any-pointer: fine)`), where the words have 179 and 170px now, simulated; by touch the words had 43 and 34px there, where they have 207 and 198px; and a window height between two blocks (500.5px) had no template. Since CON025 those rows are More's (the entry on a phone's bar), the same template and override, and the folded bar is one row from 769px under a coarse pointer too (under a mouse up to 1219px since B1995): the words, Previous, Play and Next, the bridge's Queue, Output and More, the 2px rail on its top edge where the track is, the times and the seek, the toggles, Stop, Mute, the volume a pointer that hovers keeps but the bridge's, and the chip, waiting for More, which lays them all out in its short window as in its three rows. The row is narrow on a player page, where the bar starts after the Browse band, and from 1024px after the sidebar too, so a tablet's bar can be 556px wide: in the engine of CON025's layout measurements a row that also held the times, the seek and Stop left the bridge's title 4px at 1024 wide, and 34px with a 4px seek at 820. Under a finger at 820 by 1180, 1440 by 900 and 844 by 390, and in both hybrid runs at 1440 and 1024 wide, the folded bar is 68px tall, where it was 143.8px in three rows (118px in two at 844 by 390), and 169px with More open (117px where the window is short), and the bridge's title shows whole, in 189px at 820 and 132px at 1024. The empty strip's rules hold, and what sits above the bar follows its height (`--np-bar-h`). More's rows stand 8px apart in both of its blocks (`row-gap: var(--space-2)`): up to 768px they had stood the folded bar's 2px apart, 4px up to 640px, so two of the extras stood 4px over the transport at 320, 390, 700 and 744 wide, and every pair of the bar's controls is now 8px apart or more in any rows, measured as the larger of their horizontal and vertical gaps, the title's link by its hit area. Up to 768px More's one row for a short window holds only from 720px, and the title's link took a finger's square (the phone's bar's entry) until Now Playing, whose opener takes it since: a player link over the cover and the words wherever the bar is one row, the words' block 44px tall at least and grown to its column, the title its words alone there; on Now Playing the title is the album's link again, its block 44px tall at least under its link's `::after` (the entry on Now Playing). From 769px More's format chip is a box 9em wide whose whole text wraps, each line ending by the extras (`max-width: 9em` and `text-align: end`, under `.npbar-more` alone until B1995 gave the three zones the same box): the extras' auto column takes its whole width first, and on one line the bridge's longest chip, "DSD converted to PCM 176.4/24" (an occurrence the player converts, which it reports at its PCM plan's rate; 194.83px in DejaVu Sans at 11.5px), left `.np-meta`, and the title link's square with it, 0px of a 1024px player page's bar in the engine of CON025's layout measurements with a coarse pointer beside a fine one that hovers, the cover 18.83px over the chip, and in a window 500px tall or less the chip 27.84px over the total time; at 9em (103.5px) it takes two lines, and this browser's longest, "ADPCM 176.4 kHz" (107.41px), takes two as well (the bridge's longest names its rate since, "DSD256 converted to PCM 176.4/24", and takes three there, in a bar no taller). More's words' column is the layout's to keep, never what the extras leave: `minmax(104px, 1fr)` where More takes three rows (the cover's 48px, its 12px gap and the title link's 44px square), and `minmax(160px, 1fr)` where the window is 500px tall or less, where the column holds the times and the seek too (two times past an hour, 47.72px each in DejaVu Sans, their two 8px gaps and a 44px seek: 155.4px). Beside a classic scrollbar (15px, the window's width less the root's client width; a Windows touch laptop has one) a 1024px player page's bar is 541px, the 1024px query still in force, and the column the extras left held the title link's square beside the bridge's chip to 33.5px (42.5px at 769 wide). More's seek is shown, never hidden (no rule in a block whose query names a coarse pointer, any pointer's or the main one's, whatever else it names and in whatever order, hides it or its row with More open; the phone's hiding up to 768px names no pointer and is the phone's), and takes a finger's 44px in width as in height (`min-width: 44px` beside the block's height), enabled wherever its track is seekable, a converted occurrence's shown disabled: at 1024 by 500 beside the bridge's PCM chip it was 40.9px wide, and 25.9px beside a classic scrollbar. A time keeps its words' width (`flex-shrink: 0`): one past an hour (h:mm:ss) shrank to its 3.2em minimum and ran its words over the seek at every width. The bridge's volume, fixed while its player is chosen and so disabled, is not laid out, from 769px under a coarse pointer since CON025 and under any pointer, on Now Playing too, since B1995: with it the words' 104px, the chip's two lines and the bridge's extras needed 516px of the 509px that bar holds beside a classic scrollbar, and a short window's seek found no 44px; its Mute, disabled too, still names the output menu's line. In the engine of B1021's touch audit, by touch, a tap at the centre of each disabled bar control fired no click, before and after, in every context measured. A crumb is 44px wide at least, its words at its middle (a one-letter crumb was 10px), a trail's wrapped rows 8px apart (0px), the volume 44px tall (16px, the hybrid simulated) and, disabled with the bridge's player chosen, dimmed as the seek is (it looked live), and a row of actions' buttons 8px apart, the UPnP page's (6.4px) and a page's or a dialog's `div.row-actions` (a space's 4.3px, its wrapped buttons touching), and from 641px a table cell's adjacent actions, by margins, 8px apart once their column stacks them and 12px side by side (the Paired Devices page's Rotate, Expiry and Revoke 0px apart stacked, a space's 4px side by side), the cell still a table cell whose row's cells end at one border, and a cell of one button or none, the phone's column of them up to 640px and a fine pointer left as they were; the extras' and a queue entry's Remove's 8px stood before. Rows stacked one over another are left: from 769px the player's sections stand 2px apart in their column, and Settings' disclosure row sits on its first switch's row. The hover paints of the bar, its menu and its queue panel, the sections and the crumbs sit in `(hover: hover)` blocks, so a tap's paint does not stick; the tiles', the rows' and the track rows' are left to their items, and app.css's older hover rules (a button's, the gear's, the shell's navigation, the tabs, a table's rows, a card's) stay outside it, the operator pages' and the shell's, which no item of this change took. The empty strip in this browser draws neither Mute nor the volume, and up to 768px the section strip fades at its trailing edge over a 48px spacer, as `.tab-nav` does. Since B1995 (`ops/engineering-log/2026-12/2026-12-29-b1995--fix-b1995-finger-sized-player-buttons.md`) the bar's sizes are one set for every pointer. With a mouse on a wide window a user had found its buttons small (40px, and 32px with a 16px glyph in the extras), Now Playing's the same, and nothing that shows how to open Now Playing. `.np-btn` holds the one 44px floor and `.np-btn-sm` only the smaller glyph; no block restates a floor. The glyphs are 22px, 20px in a small button and 24px on Now Playing, Play's 22 and 28px, and so is the ring of a Play that waits. A mouse's buttons stand 2px apart at least, a finger's 8px, as every pointer's up to 640px. Three zones with such buttons need more width, so they are a mouse's from 1220px, and what they hold decides their columns: the words keep 180px with the cover, the extras never less than they hold, the centre never less than its transport nor more than 560px. The centre leaves the sides `--np-sides`, so the two are equal and the transport stands in the bar's middle wherever there is room; equal at any cost, as they were, they had laid the bridge's chip over the transport's buttons at every mouse's width measured on a player page from 768.5 to 1440px. The centre's floor is `min-content`, which the seek, as wide as its box, adds nothing to, where `max-content` counts the default width of a range input, which is each browser's own. The two bounds were measured on a player page with both columns on the left and a classic scrollbar, beside each output's longest chip: this browser's buttons and chip need 1214.5px and the bridge's six buttons and four extras 1195px, so the zones begin at 1220px; this browser's volume needs 1300.5px and the bridge's chip 1306.5px, so the two come from 1310px. Until then Mute stays, and Now Playing shows both. These widths are px and so are the buttons, so `.npbar`'s own rule sets app.css's spacing scale (`--space-1` to `--space-6`, in rem on the page) to the pixels it has at a 16px root, for the bar, every node in it and Now Playing. With the browser's font set larger the padding and the gaps had grown into the controls' room, and the bar clips what does not fit: at a 32px root it cut 25.6px of this browser's Mute off in a 1220px window and 28.5px of the bridge's at 1310px and, in More's rows at 1024 by 500 with the bridge's player chosen, 16px of Repeat and of More under a finger and 31px on a touch laptop, and Now Playing ran 14px sideways at 320 by 568. The output menu and the queue, the bar's siblings, keep the page's scale. Up to 1219px a mouse has a finger's one row and its More, by one query, `(max-width: 1219px), (any-pointer: coarse)`, the opener's in player.css and `refs.row`'s: it takes in the phone's, so a window zoomed to 768.5px has one row too, where it had met the three zones, under a finger as well. A mouse keeps its seek there: past 768px its times and seek are a row under the buttons and the rail is not drawn, while a finger's seek stays More's, the rail in its stead, since a seek under a finger would preview and never land. The button, `.np-expand`, is the opener's link made again (`link`, so every router takes it as it takes the opener), the first of the extras after the chip, with a glyph of its own (`i-np-expand`, two corner arrows pointing outward, never More's chevron), hidden and shown with the opener. The one row draws it only where the words keep 120px beside the cover on a player page with either output, a touch laptop beside a classic scrollbar being the tightest: from 641 to 768px, from 820 to 1023px and from 1080px. Elsewhere More's rows hold it, but for a short window's from 720px, where it would take 52px of the words' 80 or 160; the cover and the words open the same page there. A layout that hides it while it holds the focus, More's rows in a short window among them, hands the focus to the opener, a state that hides both hands it on as it does the opener's (`keepFocus`), and every condition a layout hides it by is one `mount()` follows. A window widened past the one row folds More. **Don't size the bar's buttons by pointer or width, or the others for a finger by width alone, give a fine pointer alone the others' coarse floor, let the bar's padding or its gaps, Now Playing's included, follow the browser's font size, let a floor squeeze a child of the output menu below its words, lay the folded bar's controls out in rows, build More's rows of anything but the bar's own nodes, let More call audio.js or output.js, put the extras beside the words in a short window from 769px, or every control in one row below 720px, lay More's rows out by two height blocks, let the docked bar's chip pass 9em, take the title's square, lie over a control or lose its text, size More's words' column by what its extras leave, hide a mouse's seek or More's past 768px, draw the rail beside a seek, let More's seek, or a time, shrink below a finger's width or its words, leave a width between two layouts, or paint those hover rules outside `(hover: hover)`.** `TestEveryControlTakesAFingerWhereACoarsePointerIs`, `TestTheOutputMenuScrollsRatherThanSqueezeAPick`, `TestTheBarIsOneRowAndItsMoreLaysOutTheRest`, `TestTheBarsOpenerTakesAFingersSquare`, `TestMoresChipLeavesTheTitleItsSquare`, `TestMoresColumnsKeepTheTitlesSquare`, `TestMoresSeekTakesAFingerBothWays`, `TestTheEditionPickerTakesAFinger`, `TestTheBarAndTheSectionsHoverOnlyForAPointerThatHovers`, `TestTheBarDrawsNothingToMuteAndTheSectionsSayTheyScroll`, `TestTheVolumeTakesAFingerAndLooksDisabledWhileItIs`, `TestTheOpenerCoversTheWordsWhereTheBarIsOneRow` and B1995's `TestEveryButtonOfTheBarIs44PixelsWhateverThePointer`, `TestAMouseKeepsItsSeekWhereverTheBarIsDocked`, `TestEachLayoutOfTheBarDrawsItsOwnControls`, `TestTheThreeZonesGiveTheirControlsTheRoomTheyNeed`, `TestTheBarsRoomIsTheSameAtEveryFontSize`, `TestTheBarHearsEveryChangeOfWhatItDraws` and `TestTheSpriteHoldsTheButtonsOwnGlyph` and, in the bar's harness, `TestTheBarsMoreLaysItsOwnControlsOutAgain` and `TestTheBarsButtonOpensNowPlayingWhereTheOpenerDoes` pin it, B1021's second PR leaving PR 1's `TestThePhoneBarShowsItsTimesAndItsWordsButNoSeek` and `TestAnAlbumsControlsTakeAFingerOnATouchScreen` unchanged and CON025 rewriting both; B1021's sizes in a real engine are its record's evidence from the engine of its touch audit, CON025's its record's evidence from the engine of its layout measurements, and B1995's its record's from two, headless Chrome 159 and WebKit.

- **An album's head has a class of its own (`detail-album`), so its phone layout moves no other head: up to 640px the cover 132px beside the artist, wrapping inside its column, and the stat line, the editions, the count line and the controls across the head, Play its width; its editions one enclosure of separate buttons 8px apart** (2026-11-29, CON025). `renderAlbum` gives its `.detail` the class `detail-album`, and its stat line, its editions and its count line with the controls boxes of their own (`album-stats`, `album-editions`, `album-parts`); `renderArtist` and `renderCollectionDetail` share `.detail` and `.detail-head` with it and get none, so the album's rules move neither the artist's head nor a playlist's, a mix's or the favorites' (in Chromium at 390 and 320 a playlist's art stood 240px above its head, before and after). Up to 640px the album's `.detail` is a grid of a 132px column and the rest (`132px minmax(0, 1fr)`), and its `.detail-head` gives its box away (`display: contents`) so that its children take the grid's cells: the cover in the first column across two rows, the artist and the stat line beside it, and the editions, the count line and the controls across the head, Play the row's width (`flex: 1 1 100%`, 48px tall), Shuffle, Add to queue, the album's heart and its "Add to playlist…" (B2040) and Delete under it, then the booklet. The artist's name wraps inside its column (`overflow-wrap: anywhere`, by the album's class): one word of 24 letters ran a 320px page to 357px, which a phone's browser zooms out to fit; the stat line's words, short tokens beside a format chip, stayed inside the head at 320 and 390, measured, and take no rule. Up to 900px the head had stood in one column, the cover 240px above the facts, a phone's whole first screen, and Play was 71.2px of the controls' 358px at 390 wide (288px at 320); it is 358px of 358 (288 of 288) now. The editions are one enclosure (`.edition-options`, a bordered and rounded box inside the picker's group) of separate buttons, each its own `aria-pressed` button as before, wrapping 8px apart (`gap: var(--space-2)`; 4px in every coarse run measured), 44px tall at least wherever a coarse pointer is (the entry on a finger's sizes), and up to 640px each takes its words' width and a share of what its row leaves (`flex: 1 1 auto`), so a long label takes a row of its own, three lines at 390 as before (equal shares, `1 1 0`, stood two long labels side by side, seven lines each); an album of one edition draws no picker. A pick repaints the stat line, the count line and the controls together (`paint`): Play, Shuffle and Add to queue keep their names, their `aria-describedby` to the count line that says why none plays on the output chosen and their `setDisabled`, and the Delete the head adds once its answer is in (`deleteButton`) goes into the controls' current row, at that answer and at every pick after it. **Don't lay `.detail` out or give `.detail-head`'s box away but by the album's class, let a word of the artist's name run past its column, join the editions into one button, or move Play, Shuffle, Add to queue or their reason out of the box a pick repaints.** `TestTheAlbumsHeadIsItsOwnOnAPhone`, `TestTheEditionPickerTakesAFinger`, `TestAnAlbumsControlsTakeAFingerOnATouchScreen` and, in the bar's harness, `TestTheAlbumsHeadIsItsOwnAndAPickMovesItsDeleteIntoItsRow` pin it; the head's geometry width by width is the record's Chromium evidence.

- **A player link on a page with no player view (the bar's title and opener on an operator page) is the boost router's, which swaps its page in with one history entry, the audio element playing on; with boost off it is the browser's own load; where a player view renders, the router leaves a player link to boot.js and writes the outgoing player's place before it takes a click, whichever listener hears the click first** (2026-11-29, backlog B1061; CON025). On an operator page the bar's title and cover (`a[data-route]`, the album's link, in both outputs) moved the address and nothing else: boot.js's link listener pushed the route while no player view was there to render it, so the page stayed Settings with the album's address, and Back returned the address alone (in the test browser, from Settings swapped in while this browser played, on a laptop and a phone, the title and the cover alike, and the bridge's title). The listener now returns before it prevents the click's default where the page holds no `#player-view`, and app.js's router takes `a[data-route]` beside the nav, `.subnav` and `a[data-boost]`: it returns for a `data-route` link wherever the page holds `#player-view`, whichever listener hears the click first, so on a page with the player view the player's router takes the click, and elsewhere the boost router fetches the page, pushes its one entry and mounts it, the bar and its audio element kept: the album renders, the same element plays on (1.001 s in 1 s), and Back swaps Settings in again; with boost off (`?boost=0`) the router takes nothing and the link is the browser's own load, as is a fetch that fails (the hard-load fallback). A full load in its place was rejected: it tears down the persistent page, so this browser's track stops and its queue comes back paused. The router's own check is the one mechanism: it returns for a link that has `data-route` where the page holds `#player-view` (`a.hasAttribute`, which the list harness's model and the tone router's test anchor implement), and before it takes a forward boost it writes the outgoing player's place (`window.__player.savePlace`, which boot.js hands it), so nothing rests on which of the two listeners hears a click first. Without the check, with the router's listener added first, a player link on a player page was the router's (a fetch of its page and a swap of the player view, boot.js's place and route never run), and an operator link from a scrolled list lost the list's place, Back restoring an older one. **Don't push a route where no route renders, prevent such a click's default in boot.js, let boot.js and the router both push, or let a link's route or the page's place rest on which listener hears the click first.** `TestABarLinkOnAnOperatorPageRendersItsPage` (this browser's title: one entry, the same element playing with no call made of it, Back in one step, the cover holding no link since Now Playing, and a boost that fails loading the page), `TestTheBridgesBarLinkOnAnOperatorPageRendersItsPage` (the bridge's title, nothing sent to its player), `TestABarLinkWithTheBoostRouterOffIsTheBrowsersOwnLoad`, `TestAPlayerLinkOnAPlayerPageIsThePlayersWhicheverListenerComesFirst` and `TestBackFromAnOperatorPageReturnsTheListToItsPlaceWhicheverListenerComesFirst` (the router's listener added first), all in the list harness, and `TestABarLinkWithNoPlayerViewIsLeftToTheBoostRouter` at the source pin it; the first of them also follows an album tile on a player page in a page load's order, asking no page of the server, keeping the player view and pushing one entry. Since Now Playing the cover holds no link, and the opener, a player link to `/now`, takes this path from an operator page (`TestTheBarsOpenerOpensNowFromAnOperatorPage`, both outputs and either listener first).

- **Now Playing is a player route, `/now`, in all three parties of the route contract: its view is its heading, one crumb back to the player page the reader came from (Albums after a cold load or a boost from an operator page, never an operator page) and, while the bar is hidden, Nothing playing; player.css lays the bar's own nodes out as the page, keyed on the name route() gives its view (`#player-view[data-view="now"]` in the body's `:has()`), no folded bar but every rule of the bar's controls holding: the bar fixed in the content well below the head and under the shell's top bar, main's inset and the menu's and the queue's offset plain values of its own, More, the opener and its button not drawn; the opener, a player link to `/now` built once, covers the cover and the words where the bar is one row and the cover alone in the three zones, the title the album's link but where the opener covers it, there its words out of the accessibility tree, and the link one element the renders keep and move with the album; a change of the bar that hides, folds, disables or takes out what holds the focus (each condition player.css hides a control by, a press of More, a repaint of playback or of the bridge's state) leaves it on a control the bar shows and takes, never a disabled one, else on a player page on its heading, the focus of a control an output's switch disables left to `setDisabled` while the switch runs, then given to that control live again or handed on, its claim (`data-refocus`) ending at any landing and cleared where nothing takes it, route() focusing its heading before it tells the bar, and the heading of any page entered from a list's filter or onto one that does not draw the search field, while a redraw at the URL its entry held (an output's switch that lands, a variant job's) leaves a focus its rendering keeps where it is, shown (the bar's, the shell's, a control's `setDisabled` is to give back), and gives the heading any other; the open queue holds the focus, on its first live control or itself, a redraw keeping it on the same action of the same entry, found by its id, while that is live, else on the panel itself, closes as the focus leaves it and hears Escape from what holds it; and the menu and the queue close on a click heard on its way down, the phone's hamburger's too, and at pagehide** (2026-11-30 and 2026-12-01, CON025; 2026-12-29, backlog B1995). Since CON025's first PR the bar was one row, More laying out the rest, but no page showed what plays large with the whole transport under a thumb, and nothing had an address a tablet by the hi-fi could be left on, reloaded or bookmarked. Now Playing is a player route: `/now` is one of `playerRoutes`, a head of `PLAYER_HEADS` and a case of route()'s table, "Now playing", so a bookmark or a reload is a cold load of the player's shell, its seed's section `now`, a boost from an operator page mounts it, and a public bridge asks a reader who has not signed in to sign in first. Its view (`renderNow`) is its heading, a crumb and the words a hidden bar leaves: the crumb is the trail's last entry, the player page the reader came from, which `crumbBack` takes back through history to a list at its place, else Albums (`CRUMB_ROOTS.albums`); Now Playing is no entry of a trail (`currentCrumbEntry` gives none there), so a trail that truncates at a destination it holds keeps the page left last (Albums, Now Playing, an album through its title, Now Playing again: the crumb is the album), and after a boost from an operator page, whose entry carries no trail, the crumb names Albums and the browser's Back returns to that page. The title on Now Playing pushes its album as any player link does, one entry, the album's crumb Albums. route() names the route it renders on the view (`data-view`), never the body: a route, or a boost swapping main's content, takes the name with the view, where a body class would outlive a boost, since no route() runs there. player.css keys every rule of the page on it (`body:has(#player-view[data-view="now"])`): the head one row, the crumb then the heading, 44px tall; the shell's section band, search field and toolbar not drawn; the bar fixed in the content well below the head (the window less the sidebar from 1024px, less the 65px top bar below it), at z-index 20, under the top bar's 30, so its drawer opens over the page; main's bottom inset 0 and the menu's and the queue's offset from the window's foot, plain values on /now's own selectors that go with the key, never read from `--np-bar-h`, which the bar's ResizeObserver writes, so the docked values hold again as soon as the key goes and the observer gives the docked height back as the bar shrinks. The bar's own nodes, one of each, More, the opener and its button not drawn: taller than wide, one column, the cover giving way first (the square its room allows), the title three lines at most, its block a finger's 44px tall under its album link's `::after`, the artist and the album as the row supplies them (this browser's row an artist and an album's id, no album's name; the bridge's track both), the notice and the chip, then up to 768px the times beside the read-only rail and from 769px the seek between them, the transport in one row, Play the largest, and the extras at the foot (the bridge's Queue, Output, this browser's Mute and, where a pointer hovers, its volume); from 769px wider than tall, the cover on the left and the rest on the right; 500px tall or less, the cover small beside the words, the times, then the transport and the extras in one row from 560px wide, which holds the bridge's six buttons and three extras at a finger's floors with their gaps (500px) and the bar's padding, and in two rows below it, since height alone cannot tell a phone held sideways from a short narrow window (this browser's five and two need 356px before Play grows). It is no folded bar, and the bar's rules hold there: the bridge's Shuffle and Mute, disabled, hidden up to 640px; no seek within DSD the bridge's player converts to PCM (B1275), nor up to 768px; the reasons in words by `aria-describedby`; the buttons' 44px, every pointer's since B1995, and a coarse pointer's 8px; the spacing's pixels, whatever the browser's font size (B1995); and no volume while the bridge's player is chosen (B1995). This browser's empty strip is its words and Output, a pick of the bridge's player from it sending nothing, and the bridge's player stopped shows its words, its queue's count, Queue and the commands the engine offers; the page's own Nothing playing shows only while the body holds no bar (`has-player-bar`), so it follows the bar, a bar that GET now reveals after route() included. The opener was the bar's one new node until B1995's button (`.np-expand`, the same link in the extras, which shows that there is such a page: the entry on the bar's sizes): a player link to `/now` (`link()`, so `data-route`) built once in `mount()`, the first of the words' block, over the cover and the words wherever the bar is one row (up to 1219px, 768px until B1995, and at every width under a coarse pointer) and over the 48px cover alone in a fine pointer's three zones, named "Now playing: «title»" ("Now playing" with no track), not drawn on this browser's empty strip or on Now Playing, and drawn whenever the bridge's player is chosen, a track heard or none; boot.js routes it on a player page, the boost router on an operator page (backlog B1061's path), ending what that page runs as any navigation does (the Player page's tone, an upload under way). The cover holds no link; the title is the album's link where the opener does not cover it (the three zones and Now Playing) and its words alone where it does, out of the tab order and the accessibility tree, so the words are no second link there (`window.matchMedia` of the one-row query, followed as it changes). Entering or leaving the page (Back, Forward, the crumb, the title, a nav link) folds More and closes the menu and the queue, every `aria-expanded` with them (`syncNow`, which route() asks and a MutationObserver on main asks for a boost's swap), and the routers leave the focus on the page's heading. #1595's review found the bar's own changes leaving the focus where nothing showed it, the panels outliving the phone's navigation and a pagehide, and the page's styles losing three things the bar had; each was shown in a test first (`ops/engineering-log/2026-11/2026-11-30-con025-pr-2-focus--feat-con025-now.md`). The title's link is one element the renders keep, its `href` and its words moved with the album (`paintTitle`), where every render had built it again, so this browser's timeupdate, a repaint about once a second while it plays, and each state of the bridge's took the focus off it to the body; where the opener covers the title its words are out of the accessibility tree (`aria-hidden`), read once through the opener's name, as this entry said and the code did not do until then, and the bridge's words for no track (Stopped, Nothing playing), which the opener does not name, are read. A change of the bar that can hide, fold or take out the node holding the focus runs through `keepFocus`: the row's match changing (a window resized past 1219px, 768px until B1995, a pointer added), a press of More (B1995: a browser may focus no button a click presses, so the focus could stay on the button that opens Now Playing, which a short window's rows leave out), Now Playing's entry or exit (`syncNow`) and pagehide; a focus left on a node with no box after it (`getClientRects`, empty under the stylesheet's display: none, `[hidden]` and out of the document) goes to the closed panel's own button, else the opener where the title was, or the button that opens the same page (B1995), else More, which holds what the row folds, else Play, else Output, and a focus elsewhere, on a node still shown, or taken by something else meanwhile stays (in the test browser, the album's link focused at 1024px and the window narrowed to 700px: the focus on the body before, on the opener after). route() tells the bar once it has focused its heading, where it told it first, so on a route the bar moves no focus of its own; a boost focuses its page's heading in the task that swaps main's content (`boostSwap` writes main's `innerHTML`, main kept, and `boostFocusMain` follows), before the observer on main hears of it. The click outside the panels is heard on its way down (the capture phase): the phone's hamburger (app.js's `initMobileNav`) stops its own click, and the panels stand at z-index 41, above the top bar's 30, so a queue left open covered the drawer's links (in the test browser at 320x568, 34 entries queued: three of the seven links in the drawer's view hit the queue on Now Playing, and five of six on a docked bar; none since). pagehide docks the bar, so a page the back/forward cache shows again holds no panel open and More folded; the record's two test engines restored no console page from that cache in its runs (the pages are `Cache-Control: no-store`, among the reasons one of them gave), so this holds for a browser that does. On Now Playing, wider than tall from 769px, the cover's box is its column less its gap (`width: auto` beside the margin), where a box the column's width with the margin past it met the words (a gap of 0px at 820, 1024 and 1440px wide; 32px, `--space-6`, since); an album with no cover keeps the cover's square on its mark (`.np-art.cover-empty::after`: `min(100cqw, 100cqh)`, centred, on the cover's ground with its radius and ring, the note as faint as the pages'), where the cover's box, given to the image there, left the note alone in the column; the title's link ring is drawn around its block (`:has(a:focus-visible)`), outside the clip its three lines need; and a window 500px tall or less centres its rows only where they fit (`align-content: safe center` after a plain `center`, for a browser that reads no `safe`), where rows taller than the window began above its top, out of the scroll's reach (22.8px at 844x340, 19.7px at 667x320). A browser row's album, where the row names one, joins its artist under the title, as the bridge's does. #1595's next review found the focus still left where nothing showed it, five ways, each shown in a test first (`ops/engineering-log/2026-11/2026-11-30-con025-pr-2-keyboard--feat-con025-now.md`). The bar follows each condition player.css hides a control of the bar's or Now Playing's by, `(max-width: 768px)`, `(max-width: 640px)`, `(any-pointer: coarse)` and `(hover: hover)`, through `keepFocus`, where it followed the one-row query alone, which a phone turned from 844px to 390px under a finger matches throughout while 768px folds its Queue (to More) and Now Playing's seek (to Play). `keepFocus` gives the focus to no disabled control: a bridge whose queue is empty offers no play (the publisher's `commandsOf`), and a browser's `focus()` on a disabled Play does nothing, so the focus stayed on a More the three zones do not draw; it goes to Output past it since. A control disabled in place was left where it was, the browser's focus fixup and `setDisabled`'s to give back, until the review after that (below). Both subscriptions render through `keepFocus`, so the album's link turned to words by the bridge stopping (another controller's Stop) or by this browser's next track, a row with no album, leaves the focus on what the bar shows, where it fell to the body. The open queue holds the focus: Queue's press moves it into the panel, which covers the button on Now Playing (8px from the window's foot), on its first live control, else the panel itself, which takes it by a tabindex of -1 (an empty queue, or one whose every action a hold disables); a repaint that takes out the entry holding it keeps it inside the open panel, never on the covered button; Escape is heard from the entry or the panel that holds it, the focus back on Queue; the focus leaving the open panel closes it, as the menu's does, asked once the move has landed, so a repaint that takes out the entry holding it closes nothing whether or not the browser tells the panel of it; and the button's own press keeps the focus (its mousedown prevented while the panel is open), so its click closes the panel once. The queue and the menu never stood open together: a press of either is a click outside the other, which the capture-phase listener closes. route() keeps a list filter's focus only through a redraw of its own page (its history entry and its view, as an output's change or a variant job redraws it), so entering any page from a filter, by Back, Forward or a link, focuses that page's heading, where the new view took the filter out and left the focus on the body, or the new list's own filter took it; and it keeps the search field's only while the page draws it, which Now Playing does not; the `/` shortcut likewise leaves the key to a page that does not draw the field. #1595's review after that found three more, each shown in a test first (`ops/engineering-log/2026-11/2026-11-30-con025-pr-2-recovery--feat-con025-now.md`). A redraw of the open queue builds every row again, and `keepFocus` gave the focus to the panel's first live control: with an entry's Remove focused, another controller's append while the queue was read again, every pick by position disabled meanwhile (`queueBehind`), left it on the first entry's Remove, so Enter removed another entry. Each control of a row names its action and its entry's id (`data-action`), and a redraw that takes out the one holding the focus gives it to the same action of the same entry while that is live, else to the panel itself, never to another entry's; opening the queue still focuses its first live control, and a focus on the panel stays there through later redraws. A control the bar disables under the focus counts as gone: on Now Playing a Play the engine no longer takes, another controller having emptied the bridge's queue, kept its box, so `keepFocus` left the focus on the body, where the browser's focus fixup puts it; it goes to Output since, or, where Output has no box, to the page's heading. An output's switch disables the bridge's commands only while it runs, and the focus of a control it disables is left to `setDisabled` (app.js's, through `window.BridgeControls`), which gives it back as the switch ends. On a box that offers no player, the lock screen's Stop empties this browser's queue and the bar hides whole, every control `keepFocus` could choose with it: on Now Playing the page's heading (`#player-title`, outside the view, its tabindex -1) takes the focus, and on no other page until the claim's rule (below). The bar followed `(min-width: 769px)` too until B1995: a window zoomed to a width between 768px and 769px matched neither that nor `(max-width: 768px)`, so a finger's one row from 769px gave way to the three zones, More with it, while no condition the bar followed changed (B1995's one row leaves no such width, and the bar follows `(max-width: 1219px)`, `(max-width: 1309px)` and the two conditions of the button that opens Now Playing in its place); and a main pointer that stops hovering, alone, hides the volume (`(hover: none)`), each with a case of its own. #1595's review after that found one more, shown in a test first through the shipped listener (`ops/engineering-log/2026-12/2026-12-01-con025-pr-2-redraw--feat-con025-now.md`). A switch of the output that lands draws the page again in place (`wireOutput`'s `onOutput`, route()), and route() gave the page's heading the focus wherever it was: on Output, where This browser was picked from its menu and the focus was left while the switch ran; on Play, which `setDisabled` gives back as the switch ends; and on what the reader had moved it to meanwhile. On a redraw at the URL its entry held, the page shown (its entry and its view) at the URL that entry last recorded (`recordedURLs`, which the router writes as it routes and a list's filter as it moves the URL in place, while a sort's or a search's words move it with the route itself), a focus its rendering keeps stays where it is: on an element shown (`getClientRects`) outside the view, the crumb and the toolbar, which route() draws anew, and on the body only where a control holds a focus `setDisabled` is to give back (`data-refocus`). The output's listeners run as boot() registers them, the bar's subscription (`mount`) before the redraw (`wireOutput`), so a switch's end is painted, and Play's focus given back, before route() decides; a redraw before that paint, which the other order or a redraw while the switch runs makes, keeps the body for that control, so the rule holds in either order. A navigation, a focus route() draws anew, one with no box and one under a URL a sort or a search moved go to the heading as before. #1595's review after that found a state no owner bounded, shown in tests first through the shipped modules and app.js's own helper (`ops/engineering-log/2026-12/2026-12-01-con025-pr-2-claim--feat-con025-now.md`): `setDisabled`'s note on a control that held the focus as it was disabled, a claim on the focus, ended at its control's enabling alone, so a focus that had landed elsewhere since and then gone nowhere read as the claim's. On an album page another controller's emptying the queue disabled a focused Play, the bar handed the focus on and the claim stood; the reader moved to the album's crumb link by the keyboard, and a variant job's redraw at the URL the entry held took the link out: route() kept the focus nowhere for Play's claim, and Play, enabled again by an entry queued, took it back. The rule since: the focus stays where the reader put it, and a change moves it only when it takes away what holds it (removes, hides, folds or disables it), once, to the nearest place it leaves standing, each owner deciding for what it took (route() for what it draws anew, the bar for its controls and panels, a list for its filter); a claim stands only while the focus has landed nowhere since. App.js's `endRefocusClaims`, a capture listener on the document beside the helper's publication, ends every claim at a landing (a `focusin` on any element but the body). `keepFocus` reads a standing claim, where the focus is on the body, as the focus it repairs, read before its change runs: left standing while an output's switch disables its control (`switching`, the `toBridge` and `toBrowser` phases, so the `unconfirmed` phase of a switch whose answer was lost ends it, before its record is read back); given to its control where that is live again, as an empty bar's Play is once the queue taken shows it (player.css hides this browser's empty bar's transport, so the enabling's own `focus()` found no box); else handed on by the chain, the claim cleared even where nothing takes it. The chain ends at the page's heading on every player page, the albums' included, where Now Playing's alone took it; an operator page has no player heading, and the focus stays where the browser left it, the claim cleared, so the bridge's Stop, enabled once the player is offered again, takes nothing. Picked through the menu, the focus is Output's throughout and no claim is made. route()'s redraw rule is unchanged, the claim it reads standing by construction; a tray's switch, given its focus back before its `onSaved`, and a failed summary read redrawing the album through `onChanged` (`rerenderView`), is inside what route() draws anew, so the heading takes it, as from an album's tile. Left for later, each a residual: the queue in view on Now Playing without a press, and the bar's Queue opening it (CON025's fourth PR); this browser's own queue, the signal's path and the fixed level's words there (later); the whole window and a Console link (the listening face, CON025's third PR; until then the shell's rail or 65px top bar stands, and the sidebar's Browse entry is the current one); a phone's seek (backlog B1026); larger minimum fonts (backlog B1068). **Don't key Now Playing on a body class or on anything a boost leaves behind, record it onto a trail or make an operator page its crumb, add a control for it past the opener and its button (B1995) or move or copy a node for it, size the bar there by `--np-bar-h` or `--player-bottom-inset`, lower a floor there, leave the menu, the queue or More open across its entry or exit or past pagehide, call audio.js or output.js from it, carry a pick in its address, build the title's link again while it stays one, leave the focus on a node a change of the bar hides, folds or takes out, or on a control it disables but by an output's switch, follow the layout's changes by the one-row query alone, give the focus to a disabled control, repaint the bar, or open or fold More, outside `keepFocus`, leave the focus under the open queue, keep the queue open once the focus has left it, move its focus in a redraw to another entry's control or find its entry by its row, leave a player page's focus in a bar hidden whole, keep a claim past a landing or past its switch's end, keep a list filter's focus past a redraw of its own page or the search field's on a page that does not draw it, move a focus its rendering keeps on a redraw at the URL its entry held or keep one route() draws anew, one with no box or the body but for a control `setDisabled` is to give it back to, or tell that redraw by its history entry alone, take the `/` key there, let route() tell the bar before its heading has the focus, or hear the click outside the panels after what it lands on.** `TestNowIsAPlayerRoute`, `TestNowIsKeyedOnTheViewsName`, `TestNowLaysTheBarOutInTheContentWell`, `TestTheBarsOpenerTakesAFingersSquare`, `TestNowsCoverStandsApartFromTheWordsInLandscape`, `TestNowsCoverlessAlbumKeepsTheCoversSquare` and `TestNowsTitleAndShortWindowShowWhatTheirClipsHid` at the source, `TestTheBarsOpenerIsOneLinkToNow`, `TestTheBarsButtonOpensNowPlayingWhereTheOpenerDoes`, `TestTheAlbumLinkKeepsTheFocusAcrossPlaybackUpdates`, `TestTheFocusLeavesWhatTheBarFoldsOrHides`, `TestTheOpenQueueHoldsTheFocus`, `TestTheOpenQueuesFocusStaysOnItsEntryAcrossARedraw`, `TestADisabledControlHandsItsFocusOn`, `TestNowPlayingsHeadingTakesTheFocusWhenTheBarHides`, `TestTheOneRowTitleIsLeftToTheOpenersName`, `TestABrowserRowsAlbumJoinsItsArtistUnderTheTitle` and `TestTheBarSettlesTheClaimASwitchLeaves` in the bar's harness, and `TestTheBarsOpenerOpensNowOnAPlayerPage`, `TestTheBarsOpenerOpensNowFromAnOperatorPage`, `TestAClickWithAModifierOnALinkToNowIsTheBrowsers`, `TestLeavingNowDocksTheBar`, `TestThePhonesNavigationClosesTheQueueAndTheMenu`, `TestAPageShownAgainFromTheBackForwardCacheHoldsNoOpenPanel`, `TestNowSaysWhatPlaysOnAColdLoad`, `TestEnteringAPageFromAListFilterFocusesItsHeading`, `TestTheSearchShortcutFocusesOnlyAFieldThePageDraws`, `TestAnOutputSwitchKeepsTheFocusWhereItIs`, `TestARedrawGivesTheHeadingAFocusItCannotKeep` and `TestAClaimEndsWhereTheFocusLands` in the list harness pin it; its geometry is the record's evidence from one engine.

- **The bar's reasons are words a finger reaches: the output menu's line of what the bridge's player does not do, which Shuffle, Repeat, Mute, the volume and the seek name while it is chosen; the queue panel's line while its queue is read again, which the entries it disables name; and the DAC's details in the bridge's pick while it plays** (2026-11-25, backlog B1021). A title reaches no finger, and a disabled control takes no focus. The menu's line (`#np-bridge-limits`, `.np-menu-help`) joins `WORDS`' `noShuffle`, `noRepeatOne`, `fixedLevel` and `noSeekDSD`, shown while the bridge's player is offered; `showBridgeControls` sets `aria-describedby` on Shuffle, Repeat, Mute, the volume and the seek while it is chosen and removes it once this browser is the output, beside the titles and `disabled` B634's design keeps. The queue panel's line (`#np-queue-behind`) says `WORDS.queueBehind` at its top while its queue is behind the state's `queueRev`, each entry it disables naming it, and is gone once the queue is read. The bridge's pick holds a line of its own for the DAC (`.np-pick-line`, beside `bridgeLine`'s): "What the DAC is handed:" its format, its channels and the sink's state while the player plays, the words the chip's title keeps (`dacDetails`), since the chip is hidden up to 768px. Rejected: `aria-disabled` with a tap that writes the reason, which changes what the disabled controls' checks read. **Don't give a disabled control of the bar its reason in a title alone, leave a control naming the menu's line once this browser is the output, or write the DAC's details over the pick's line.** `TestTheMenuSaysWhatTheBridgesPlayerDoesNotDoAndItsControlsNameIt`, `TestTheQueuePanelSaysWhyItsEntriesWaitWhileItsQueueIsReadAgain` and `TestTheMenuSaysWhatTheDACIsHandedWhileTheBridgePlays` pin it, `TestTheBarDisablesWhatTheEngineDoesNotDo` unchanged.

- **A withdrawn offer (GET now's typed refusal, or a command's before admission) refuses the bridge's pick whatever the last state says: its line says why, its DAC's line is empty, the menu stays open** (2026-12-04, backlog B1096). output.js's `offered` turns false on GET now's typed refusal (`NOT_OFFERED`'s words) and on a command refused before admission with them, while `canPick()` and `view().pickWhy` read the last accepted state: with the Output menu open the bridge's pick stayed enabled and focused, its line and its DAC's line the stale state's, and `pick("bridge")` went on with a switch the bridge had just said it could not take (seen in a real-browser replay). While `offered` is false, `canPick()` is false and `pickWhy` is `WITHDRAWN`, kept beside `WHY`; `bridgeLine` returns it before its missing-state return, whatever the output, and the DAC's line is empty. A withdrawn offer comes back only with a state `take` accepts, which sets `offered` true again, both then reading the state as before: a frame, or the state a GET now's or a command's answer carries, of a newer revision. An OK GET now sets `offered` true by itself only while it is not known yet (`null`): a GET now asked before the withdrawal can be answered after it, and its state is the withdrawn offer's, which brought the pick back live on that state. Its clock sample stays, since it measures the box's clock, not the offer. The pick's disable stays `setDisabled`'s after C9's line, whose move of the focus to This browser is the only one; no focus call is added. The menu stays open: closing it would hide the focused pick, and a browser drops the focus from a hidden subtree after the next frame; where the focus goes when the strip and its menu go is backlog B1093's. With the bridge chosen, outside `PHASE.unconfirmed`, `pick("bridge")` answers `already` and sends nothing, its menu pick disabled; with an epoch known, `pick("browser")` sends one switch-out with `take: true`, the reader's way back, whose typed refusal makes this browser the output, and before any epoch it answers `no_epoch`, sending nothing. **Don't read a withdrawn offer's last state for the pick, its line or its DAC's line, take a withdrawn offer back on a GET now whose state is not newer, or close the menu on the withdrawal.** `TestAWithdrawnOfferDisablesTheBridgesPickAndSaysWhy`, `TestAWithdrawnOfferSaysWhyWhereTheBridgeWasChosen`, `TestAWithdrawnOfferSendsNoSwitchFromABrowserWithAQueue`, `TestAWithdrawnOfferIsSaidBeforeTheFirstState`, `TestARefusalBeforeAdmissionEndsTheSwitchToTheBridge` and `TestAGetNowAskedBeforeTheWithdrawalLeavesItWithdrawn` pin the withdrawal, `TestAWithdrawnOfferSaysWhyWhereTheBridgeWasChosen` the two picks with the bridge chosen too, and `TestTheOfferBackMakesTheBridgesPickLiveAgain` and `TestAGetNowWithANewerStateBringsTheOfferBack` its way back by a frame and by a GET now's newer state, under node; no case drives a command's answer of a newer revision, or a pick of this browser before any epoch.

- **A phone's text is 15, 14 and 12.5px whatever the pointer; below 1024px the shell's gutter is main's side padding, so the tablet band ends where the content begins; no narrow page runs sideways** (2026-11-25, backlog B1021). Up to 640px, whatever the pointer, the text tokens are `--text-base` 15px, `--text-sm` 14px and `--text-xs` 12.5px (13.5, 12.5 and 11.5px before), a hint's and a button's text `--text-sm` (12px before), a chip `--text-xs` (11.5px), and the intros keep the body's size, so a phone's `.btn` takes 14px text with a mouse too; player.css's metadata sized in rem literals (track and list rows) is left to their items. Below 1024px `--shell-gutter` is 20px, 16px up to 520px, and main's side padding reads it, so the player's band, drawn by the gutter, the rail and 12px, is 204px wide where the content begins at 216px (it was 220px, covering the content's first 4px), and the bar's left edge moves with it. Settings' one column up to 768px and Jobs' cards take `minmax(0, 1fr)`, and Settings' selects are no wider than their column (one's longest option made it 426px, 77 to 147px sideways at 390 to 320px in WebKit); up to 640px the stat cards take one full-width column (one stopped 38px short at 390px), a switch whose row holds its badges keeps its words beside it and takes the badges under them, and the duplicates' tier table scrolls inside its panel (the larger text took it from 7 to 34px sideways at 320px). In WebKit no page of the audit's list runs sideways at 320, 360 or 390px, Settings and Jobs at 320px with a long string in their names too. **Don't shrink a phone's intro below its tokens, pad main below 1024px by another number than `--shell-gutter`, give a narrow one-column grid a bare `1fr`, or let a select, a switch's badges or a table run a phone's page sideways.** `TestAPhonesTextIsReadable`, `TestTheTabletBandEndsWhereTheContentBegins` and `TestNoNarrowGridKeepsAMinContentTrack` pin it.

- **The menu and the player's Browse column each fold to a strip of icons by a
  button of their own: the choice, `data-menu` or `data-sections` = `icons` on
  the root, is this browser's (`bridge-menu`, `bridge-sections`), set by
  layout.html's inline script before the first paint, and holds only at the
  widths where its column is one; the widths are `--sidebar-w`'s and `--nav-w`'s
  alone; a word is clipped, so its link keeps its name; what takes the focus and
  could not be read is not drawn; the home network's line leaves a mark at the
  menu's head; the column fits the window over the bar, its list scrolling
  inside** (2026-12-29, backlog B1998). The menu (`header.sidebar`, 248px) and
  the Browse column (`.player-nav`, 172px) took 480px of a player page with their
  gutters, a third of a 1440px window. Folded they are 64 and 52px, which gives
  the page 184px, 120px or, with both, 304px.

  Only the stored value `icons` folds, any other reads as wide, and wide removes
  the key. The inline script reads each choice in a `try` of its own, so a read
  that fails takes no other choice with it. Where storage refuses the write, the
  choice lasts until the next load (`foldColumn`). In a browser that refuses
  storage whole, reading `sessionStorage` itself throws: `browserOutputEnv` reads
  it in a `try` and hands output.js null, each of whose uses of it stands in a
  `try` too. Read bare, it stopped `boot()` there, with neither column wired and
  the page left empty.

  The page's grid, the grey band, the skip link and the bar's left edge read the
  two tokens, so they move with a fold and nothing else has to; nothing
  animates. The menu's rules stand in app.css under
  `not all and (max-width: 1023px)`, the complement of the shell's one
  breakpoint, since a window zoomed to 1023.5px meets neither that nor
  `(min-width: 1024px)`; the column's stand in player.css from 769px. The drawer
  and the phone's strip keep their words whatever the choice. The bar's layouts
  turn at the window's width, and their bounds were measured beside both columns
  wide, so a folded one only gives the bar room.

  A strip is as wide whatever the browser's font size, so what stands in it has
  its sides in px. The space meter's are in rem while the menu is wide, and in
  the strip they left its bar no width at a font of 32px.

  A word is clipped as `.sr-only` clips. Taken out, its link would have no name,
  and a label in its place would silence the pairing count and a media server's
  status. A control that takes the focus and is only clipped leaves a keyboard
  reader's focus on nothing, so Manage, the theme button, Sign out and the space
  meter's trash button are not drawn while the menu is folded. `#primary-nav a`
  sets a `display` by its id, so the rule that hides Manage names that id too:
  without it Manage stayed on the strip and in the Tab order.

  The version line and the home network's line under it (backlog B989) have no
  room in the strip either. The second says when the console answers on the home
  network, where it asks for no password, and `TurnOff`'s fourth step has the
  operator look for it: with nothing in its place, a folded menu reads as closed
  while the console is open. So where `ConsoleLANLine` is not empty the menu's
  head holds a button with a warning glyph, `.lan-mark`, under the one that folds
  the menu, drawn only while the menu is folded. It stands in the head because
  the menu scrolls as a whole and its foot is often below the window. Its name is
  one for every state of the line, "About your home network: show the menu", and
  `nameColumn` leaves it alone. A press (`showLANLine`) unfolds the menu, scrolls
  the menu alone to the line's first words and gives the line the focus. The step
  says to open the menu "if it is collapsed or shown as icons".

  `nameColumn` alone sets a column's button and its links' titles. The button's
  name and title say what its next press does; there is no `aria-expanded`,
  since nothing is hidden. The titles follow the screen and not the choice: a
  window narrowed past the column's width drops them and a wider one brings them
  back, and a link's own title, a media server's, stays. The function runs after
  a press, at each column's change of width, after `renderSections`, since a
  boosted page brings a new button and new links, and after a `sources` event.
  The press and the widths are listened to once, from `wireGlobal`: from
  `mountShell` the second page would hear a press twice, and fold the column and
  unfold it.

  The Browse column sticks whole from 769px, its button with its list, below the
  shell's top bar where there is one, wide and folded and at every height of the
  window. The list alone had stuck 16px down, under that bar at a tablet's width.
  The column is no taller than the window leaves over the play bar while the page
  is not scrolled, when it stands at `main`'s padding (`--nav-from`, 34px beside
  the menu and 22px below 1024px), lower than where it sticks. Its button keeps
  its place at the top; the list takes the rest and scrolls inside where it must,
  so no number of sections stands in the stylesheet. The column never gets lower
  than 104px, its button and one whole link: at 250px with More open the window
  left it 38px, and no section was whole however far the list was scrolled. The
  play bar starts beside the column, so nothing covers it there. The list's 4px of padding,
  which its margin takes back, keeps its links' focus rings whole inside the
  overflow. The column's bottom margin of -88px lets it stand in `main`'s 96px
  foot; without it a page's very end pushed the column up in a low window, its
  button under the top bar. Rules for low windows alone were tried first: the
  wide column's list stuck by itself, and the folded column stopped with its last
  icon on the window's foot. In both the button went under the top bar or off the
  page, the focus with it.

  The section the reader is in stays inside the part of the list that shows.
  `revealActiveSection` brings it in along the height as it does along the
  phone's strip, only where it is outside, by the list's `scrollTop` and never
  the window's. A page swap builds the list anew, and the bar's height reaches
  the page after the route has looked, so one `ResizeObserver` (`sectionsBox`),
  which `renderSections` moves to each new list, looks again at every change of
  the list's box: the bar growing for More, a fold, a resized window. A list the
  reader has scrolled stays where it is while the current section shows. While the
  page stays the same, a redraw or a change of size, the link with the keyboard's
  focus comes before the current section: a variant job's redraw had scrolled the
  focused link out of the list. A navigation brings in the current one. The
  phone's strip has the same look after a change of its width, where a current
  section past its edge stayed out of sight until then.

  **Don't take a folded link's word out with `display: none` or stand an
  `aria-label` in for it, only clip a control that takes the focus, hide the home
  network's line without its mark, fold the menu but under
  `not all and (max-width: 1023px)` or the column but from 769px, title a folded
  link but in `nameColumn`, register the columns' listeners in `mountShell`, size
  the column by a count of its sections or under a height query, or bring the
  current section in but by the list's scroll.**
  `TestAFoldedColumnsRulesHoldOnlyWhereItIsAColumn`,
  `TestTheBrowseColumnSticksUnderTheShellsTopBar`,
  `TestWhatStandsBesideTheSidebarFlipsWithTheShell`,
  `TestTheFourthStepOpensAMenuShownAsIcons` (internal/consolelan) and, under node
  over the console's own page, inline script and stylesheets,
  `TestTheInlineScriptFoldsEachColumnOnlyForItsStoredChoice`,
  `TestAPressFoldsAColumnAndAnotherUnfoldsIt`,
  `TestAColumnFoldsWhereTheChoiceCannotBeKept`,
  `TestAColumnFoldsWhereTheBrowserGivesNoStorage`,
  `TestAFoldedColumnIsFoldedAgainOnTheNextLoad`,
  `TestEverySectionHasAnIconTheSpriteHolds`,
  `TestAFoldedLinkKeepsItsAccessibleName`,
  `TestNothingThatTakesTheFocusIsOnlyClipped`,
  `TestTheFoldedMenuKeepsAMarkForItsLineOnTheHomeNetwork`,
  `TestAFoldedColumnsLinksCarryTheirWordsAsTitles`,
  `TestAMediaServerThatGoesOfflineInTheFoldedMenu`,
  `TestTheBrowseColumnAfterAPageSwap` and
  `TestTheCurrentSectionStaysInsideTheListInALowWindow` pin it. What a browser
  draws of it, the first paint and what lies over what among it, is the record's
  evidence, from Chrome and, for low windows, WebKit too.

- **A control the server will refuse must not look live, and the panel
  reads the refusal's own predicate** (2026-09-28). With upscaling on and
  `upscale.optimizeEnabled` off, "Generate CarPlay" stayed enabled on the
  album and artist Variants panels and a click answered 503
  `optimize-disabled`: #1060 made the console's submit refuse the kind, and
  the summary the panel reads carried no switch. The summary now carries
  `optimizeActive`, which is `Server.optimizeActive`, the ONE predicate the
  batch submit, the projection endpoint and the summary read (nil reads as
  on, as `Deps.OptimizeActive` always has), so the button is disabled
  exactly where the submit refuses.
  `TestTheVariantSummaryCarriesTheSwitchTheSubmitReads` compares the served
  value with a real submit for every state of the switch, and pins that
  submit BOTH ways (a 202 that reached the coordinator once, or the
  switch's own 503 that reached it never): read as merely "not
  `optimize-disabled`", a submit failing some other way passed as an
  accepted one (#1068). And
  `TestTheVariantPanelDisablesGenerateCarPlayWhereTheSubmitRefusesIt` runs
  the SHIPPED panel under node on the summary the album detail serves,
  kind by kind against the submit, with the switches moved through the
  settings PATCH. **Don't serve the configured `optimizeEnabled` instead**:
  it agrees with the submit only while the gate is wired from the same
  config, and a control that served it went red on the summary test alone.
  The reason sits in the kind's own row with a gear for that one switch (a
  block that stops both kinds stays one note above them), and the panel
  tests `=== false`: an unknown leaves the button live and lets the
  endpoint answer, the folder view's rule, since `/api/library/browse`
  carries no feature state. The #1060 AST sweep counts a call of
  `optimizeActive` as reading the CarPlay switch. A save from either tray
  redraws the panel: the rules file's bullet that begins "A tray
  redraws the page only through its spec's `onSaved`". **The panel-wide note must close
  wherever the upscale gate does**, because `Deps.OptimizeActive` includes
  that gate (the flag and a usable sox: `carPlayOptimizeActiveFn`, under The
  CLI and the serve wiring), and a block the panel-wide note does not
  show falls through to the CarPlay row's "switched off". The summary's
  `soxAvailable` is therefore `Server.soxUsable`, the gate's sox half
  (found, and FLAC when the build's formats are known): with the precheck
  alone a sox without FLAC read as available, and the panel named a switch
  that was on while the hi-res Generate stayed live over a refusal
  (`TestTheVariantSummaryReadsSoxAsTheGateDoes`, and the panel test's
  fourth state).

- **A list keeps the reader's place in its own history entry and is its page's one scroll writer, and its name filter narrows the list in place** (2026-11-26, backlog B1021). Every entry the router pushes carries a `depth`, the current entry's plus one, and a `key` of its own, random and unique across a tab's loads since `history.state` outlives a reload (`pushRoute`); `route()` stamps an entry that has neither, a first load or a boosted navigation's `{ boost: true }`, at depth 0 by `replaceState`, keeping what it holds; and each trail entry records its page's depth and key, which `readTrail` keeps only as an integer and a string. A link inside `#player-crumb` whose href is a trail entry of the current entry with a depth below the current one, and whose entry is recorded as still holding that URL, goes back to it by `history.go` (its depth less the current one) and pushes nothing, popstate routing it; every other crumb pushes as it did: a structural one, a source's root that is no trail entry's URL, an entry recorded before the depths. The record is each entry's latest URL by its key, in the tab's session storage, which a reload keeps and no other tab shares (the latest 200 entries), written wherever an entry's URL moves: as the router routes it, and as a list's filter writes its URL in place, whatever that filter's load then answers. A descendant's trail is a copy taken as it was pushed, and the ancestor's own state cannot be read before going back to it, so a filter edited in place there, by Back and Forward, moves the record and never the trail; where the record holds no entry, or cannot be read or written (a write that fails drops it whole), the crumb pushes. A list's place is `{ href, start, anchor, anchorId, delta, snapshotAt }`: the URL it was drawn for, its window's first offset (0, a jump's or a restored one's), the offset and id of the first row whose bottom is below what is pinned over the list (its rows' `scroll-margin-top`, the one source of that edge), that row's top less the edge, and the catalog's `snapshotAt`. boot.js's one writer (`savePlace`) writes it, or the scroll offset of a page that is no list, only into the entry the page was routed for, only while its view is in the document and only once it has rendered, a list only while its rows stand (it is ready only once one of its loads has put them in, never across a load, after one that failed or one a newer load superseded, and `route()` marks only a page that is no list ready), and drops a write WebKit refuses past its rate of history writes rather than throw it at the navigation after it: just before every navigation from the page (each `pushRoute`, a crumb's `history.go`, any link's click, which is where an operator link's boosted navigation can be caught, since app.js pushes its entry after a fetch and fires no `pagehide`, and `route()`'s start, where an output change and a redraw route the same entry), at `pagehide`, at a list's jump, and at most once per 500 ms while the page scrolls, where every 40px of a fling wrote history before. A list drawn on the URL its place was measured on restores it (`renderPagedList`): from `start`, re-based past 1,000 rows at the page that holds the anchor (`anchor − (anchor − start) mod 60`), through the anchor row and on until the row can stand at its delta or the list ends, in pages of 200 appended at once, the window's rail and total asked of the list's first page where the window starts past it (the server sends them there alone), then one scroll; the row is found by its offset, or by its id among the restored rows where `snapshotAt` differs; a window past the first row offers Back to the top; the sentinel is put back below the rows and armed once they stand (a jump and Back to the top keep their container and paint nothing); and a restore that fails offers Try again, which restores again. Playlists and Smart Mixes, which their endpoints answer whole from their first row whatever the offset, start there whatever start their place names, with no re-base, and find the place's row by its id, else at the index it was measured at in its window. A list's loads, a genre's or a composer's name, a detail page's answer (an album's, an artist's, a playlist's, a smart mix's, a key's tracks') and the router's own restore act only while the route still owns its page, its entry the one shown and its view in the document (`ctx.owns`): a boosted navigation to an operator page pushes its own entry and replaces `<main>` with no route of the player's, so an answer that comes after it pages on, scrolls and retitles nothing; and a list's load or page begins only while its route still owns its page, since a list left in the page while a genre's or a composer's name is looked up would ask under the key the lookup shares and cancel it. A failure paints only where its render was not overtaken (`overtaken`: the generation it was asked under, and its page still the route's), so neither on a page an operator page replaced, which moves no generation, nor over a newer render of the same entry, which a refined search draws on that entry and its view: the album's, the artist's, the favorites', the smart mixes', a playlist's, a smart mix's, a folder's, a key's tracks' and a search's, a list's load and page asking the same before they clear their body (`stale`). An album's source names, once they come, subscribe it to the player, keep its edition in the slot the album pages share and paint only while its page is still its route's; a list's no-match Clear, once its route has moved on, empties and focuses nothing; and an abort that ends an error's body read stays an abort (`errorFrom`), a body that is no JSON keeping the status and the status's words. A list with no place on its URL (a push, a sort, quality, needs or filter change) starts at its top, and `route()`'s own restore of a scroll offset runs only for the pages that are no list. Albums (every grid), Artists, Genres, Composers and Playlists put a head above the list holding its name filter, a search field labelled and placeheld "Filter albums" (the list's noun), its value the URL's `q`: typing commits after the page-top search's 400 ms pause, Enter at once and Escape clearing, and the pause belongs to its list's route and entry, writing and fetching nothing once either has moved on; a change writes `q` into the list's own entry by `replaceState` (no new entry; an empty field removes it), records the entry's new URL, drops its place, retires the rail, Back to the top, the Try again and the Clear of the body it replaces (each acts only while no commit has come since it was drawn, Back to the top drawn with each body), gives the source banner's Show all sources the URL it now holds, draws the count line, the rail and the rows again below the head, the field kept with its focus and caret, scrolls to the list's top only where the reader is past it, and announces the new count; a load the server refused (400, a `q` past its bound) offers no Try again, the field being the way on; a filter that matches nothing says "No albums match “q”", in a heading that wraps anywhere, with a Clear button, never the list's own empty words, and a list opened on one keeps its field. `route()` leaves the focus in the field as it does in the page-top search's, and a redraw gives it to the new field; the keystrokes after the last pause are lost then. The head sticks under what is pinned above it where the window is taller than 500px (the shell's top bar below 1024px), within the popovers' range of the z-index ledger, at a fixed height token (`--list-head-h`) the rail's top (`--az-top`) and the rows' scroll margin read; the field is 44px tall with 16px text wherever any pointer is coarse, by a rule after the field's shared style, whose 0.9rem (14.4px) overrode it at the same specificity while it came first. A list's rows are `content-visibility: visible`: under `.rows`' `auto`, WebKit gave rows just put in no heights yet, and a restored genre list's one scroll clamped to the window's height. The server's `q` is `nameFilter`'s: trimmed, at most 256 bytes (longer is 400 `bad_request`), folded by `librarycat.SortKey`, the fold `Catalog.Search` matches by, an empty fold filtering nothing; it narrows the list after its source and axis filters and before its sort, its buckets and its pages, in storage of the request's own (`namedOnly`), never the cached catalog's slices; a genre list has no rail, filtered or not, since `apiPlayerGenres` says that it goes by track count (B1843, two entries below). What stays open: a place over a rebuilt catalog whose anchor moved past the restored rows lands by its offset; the rows above a re-based window come back by the rail or Back to the top, not by scrolling up; Smart Mixes take no filter; a redraw while typing rebuilds the field from the URL; iOS's zoom into a focused field under 16px is pinned at the source alone, since WebKit here does not reproduce it; a genre's or a composer's name is looked up among the first 200 of its list; a source's root crumb whose URL is a trail entry's goes back to that entry; and Recently Added still orders by the last re-index of an album's oldest track. **Don't push a new entry from a crumb whose page is an ancestor in this tab's history, go back to one that no longer holds the URL its trail recorded, or keep that record in a page's memory alone or write it only with a place; apply a place to another URL, write a place into an entry it was not measured on, while a route is rendering or before a load's rows stand, or let a second writer scroll a list that restored; let an answer page on, scroll, retitle, subscribe or keep an edition for a page its route no longer owns, a failure paint there or over a newer render of its entry, or a list's Clear act there; read an abort that ends an error's body as a failure; restore a window past its first row without its first page's rail, leave a re-based one without a way to its first row, re-base a whole collection or find its row by offset where its id is there, or arm a sentinel the list does not hold; rebuild the filter's field as its filter changes, let a callback of a body the filter replaced act, filter a page rather than the list, keep filtered rows in the catalog's own slices, let a pause outlive its route, or let a later rule override the field's coarse-pointer floor.** `TestTheListsTakeANameFilter`, `TestAFilteredGenreListDrawsNoRail`, `TestAListsHeadPinsBelowWhatIsPinnedAboveIt` and, under node over `testdata/list_harness.mjs`'s page model of the shipped boot.js and views.js, `TestBackReturnsTheAlbumListToItsPlace`, `TestBackReturnsTheArtistAndAxisListsToTheirPlace`, `TestTheCrumbReturnsToTheEntryTheReaderCameFrom`, `TestACrumbOutsideThisTabsHistoryPushesAsBefore`, `TestARailJumpIsTheWindowBackRestores`, `TestAPlaceIsRestoredOnlyOnTheURLItWasMeasuredOn`, `TestAPlaceIsWrittenOnlyIntoItsOwnEntry`, `TestARedrawOfTheSameEntryKeepsTheListsPlace`, `TestBackFromAnOperatorPageReturnsTheListToItsPlace`, `TestALateAnswerTouchesNoOperatorPage`, `TestALateDetailAnswerRetitlesNoOperatorPage`, `TestALateFailurePaintsOnlyThePageThatAsked` and `TestAnAlbumLeftWhileItsSourceNamesAreHeldDoesNothingOnceTheyCome` (app.js's own boost router), `TestTheFilterNarrowsTheListInPlace`, `TestAFilterPauseWritesNothingAfterANavigation`, `TestAListWritesNoPlaceUntilALoadsRowsStand`, `TestAWholeCollectionRestoresFromItsFirstRowByItsRowsID`, `TestACrumbPushesWhereItsEntryNowHoldsAnotherURL`, `TestACrumbReturnsToItsEntryAfterAReload` (a reload: the tab's history and session storage kept, every module evaluated anew), `TestNoCallbackOfAListAFilterReplacedActs`, `TestAListLeftForAnAxisPageAsksNothingWhileItsNameIsHeld`, `TestAFailureOfASupersededRenderLeavesTheNewerResults` and `TestAnAbortedBodyReadStaysAnAbort` pin it; what the rules do in a real engine, context by context, is the record's WebKit evidence.

- **Every album sort has its rail, keyed as the sort orders its rows and drawn by the kind the server names beside its buckets (letters, years, dates); where any pointer is coarse it is a finger's column, which a touch or a pen scrubs** (2026-11-26, backlog B1021). The album list sent buckets for Title and Artist alone, so Recently Added, its default sort, and Year drew no rail, and a library of thousands of albums was reached 60 rows at a time; and the client drew letters alone, so a bucket keyed `2025` would have drawn 27 disabled letters. Each sort's first page now carries its index and its kind, `rail`, both absent where there is none (`playerPageMeta.index`): Title and Artist `letters` as before, as do the artists' and the composers' lists; Year `years`, a bucket a year from 1000 to 9999 and `?` for the rest, which the sort sinks with the undated as the phone's `yearSortValue` does (`yearSortValue`: 12345 led the sort and 74 sorted below 1001 while `?` took both, one key in two runs), each tile keeping its tagged year; Recently Added `dates` (`albumRail`): `this-month` from the first instant of the reader's month, a future album with it so the runs keep the sort's order, `this-year` from the year's (none in January), each earlier year by its year in the reader's zone, and `?` for an `AddedAt` of 0 or less. The zone is the request's `tz`, the minutes `getTimezoneOffset` gives, positive west of UTC (`time.FixedZone("", -tz*60)`), a whole number within 840, UTC when absent and 400 `bad_request` otherwise (`readerZone`), which every albums request sends (`renderAlbums`); the clock is `s.now()`. The client draws one rail (`ui.js`'s `indexRail`) from the buckets by their kind, letters where none is named (a server before the kinds sent no other): letters as PR 1 drew them, two groups of one letter as one entry (B1843, the next entry); years as the phone's index, a band each year where there are at most 16 dated keys, else each decade's run, its years shared out top to bottom by the finger's height in its band (held to its first and last years past its ends), `?` a band of its own, every band an equal share, none sized by its count, and the century on every label unless every year is in the ten decades ending with the current one, one decision for the rail (`’82` and `’80s`, or `1982` and `1980s`), a click or a key on a decade's band jumping to its first year, the newest; dates an entry each, in order, labelled short (this month's three letters, this year's four digits, each earlier year, `?`) and named whole ("This month", "Earlier this year", "2025", "Date unknown"; the years' `?` is "Year unknown"); the nav names its kind ("Jump to letter", "Jump to year", "Jump to date added") and each entry's title counts what is under it. Where any pointer is coarse (a touch laptop's main pointer is its touchpad) the rail is one column at least 44px wide, 8px from the list (12px left a 390px phone's albums one column of tiles), as tall as the room between where it sticks (`--az-top`, the list head's included) and the bar (`--az-foot`), its entries sharing that height (`flex: 1 1 0`), each the column's whole width with no gutter or gap, nothing selecting and no callout of the browser's own under a held finger; a window 500px tall or less keeps PR 1's seven columns as tall as their letters, by the block after the coarse one (a `(min-height: 501px)` block is what `TestTheBarIsOneRowAndItsMoreLaysOutTheRest` refuses: a height between two blocks falls in neither); and `touch-action: none` holds on the rail in every window. The scrub: the first touch's or pen's pointerdown on the rail while no scrub holds it captures its pointer (a touch not primary too, as where another finger rests on the glass), which owns the scrub until its lift, its cancel or the rail's own lost capture (its entry's, as the implicit capture moves to the rail, ends nothing); no other pointer, primary or not, touch or pen, starts or takes over a scrub meanwhile, and only the owner's own pointer going down again, its end never delivered, starts it anew, once it has ended the old gesture as a lift ends one (the callout hidden, `lift` heard where it jumped, no deadline set), so the list hears that lift before the new gesture's first jump; it takes the entry at the contact point (the event's target), then at each move the one `elementFromPoint` gives at the finger held inside the rail's box; the list jumps (`onJump`, told that a finger holds the rail) at each new live bucket, never from an empty letter, and nothing more at the scrub's end; a jump keeps the list's height until its rows land and any scrub that jumped has lifted (its `min-height` with its rows aligned to its start, `align-content: start`, since a grid stretches its rows to fill a `min-height`; and while the finger's hold stands, a flag of its own, `holding`, set as its scrub jumps and cleared only at its lift, a filter's commit and a repaint, its `max-height` too, the rows past it clipped, `overflow: clip`, so the height is fixed both ways, for a key's jump, a mouse's and Back to the top made meanwhile as for the scrub's own; all four let go together at its rows' append while no such hold stands, else at the lift once they are in, which a flag of that jump's load says, `landed`, cleared where it pins and set at its append; the lift, once it has let them go, completes the scroll that height stopped short of the pinned edge while the list's latest load is a jump, whatever made it, whose rows stand and the reader has not scrolled since its landing, which the scroll that landing left says, `jumpY`, cleared as each load begins, and writes the place it reaches), since an emptied list shortened the page and a short window's sticky rail stood 87px lower under the held finger, whose next move read the letter above (F for M at 568x320), as it did again where a jump's rows left the list shorter than the window, its height let go at their first append under a finger still held, and where a key's jump, a mouse's or Back to the top made while a finger held let the height go as their rows landed, and since rows taller than the window, landing under a held finger, grew the list past its kept height, the rail standing back up under the finger, whose next move read a letter below (Z for E in the page model's window 320px tall), each until LOWS33, whose fixed height could itself stop the scroll a jump makes as its rows land short of the pinned edge, where nothing below the list left room, and whose lift let that height go without scrolling, the list left 55px low and its place written there, the lift's own or the one a key's jump made meanwhile wrote as it landed (E in that window with nothing below the list), until the lift completed that scroll; a scrub's jumps write no place as their rows land, and its end (`lift`, heard once it has jumped) writes the last one's once its rows stand, and only while that jump's load is still the list's latest (`heldGen`, taken only where the rail calls with a finger), so a drag's jumps write one place where they wrote one a letter, against WebKit's 100 history writes in 10 seconds (the scroll writer, at most once in 500ms, still writes where their jumps scroll the page: once in a drag from # to Z), while a key's jump, a mouse's and Back to the top write theirs as they land, each ending the suppression of the place's write (`held`) while the finger's hold on the height stays until the lift, and a lift after one of them writes nothing unless it completes that jump's scroll; and the rail asks the list whether it is `live`: once a filter has committed (its rows on their way) or the route has moved on, it takes no scrub, and once the route has moved on it ends one at its next move, its callout hidden; a filter's commit ends the old rail's scrub at once (`retire`: its owner let go, its callout hidden, the finger's capture released and no `lift` heard, since the list ended it), lets the finger's hold go and lets a jump's height go where its rows are in, a jump whose rows are still to come keeping it; and a callout inside the rail (`.az-callout`, `aria-hidden`, no pointer's) says where the list is, in a decade's band the year under the finger, beside the rail at the finger's height, held inside the rail's height so what is pinned above it or the bar below covers none of it (at 568x320 the top bar covered a wrapped callout's first 20px), its words wrapping within the room left of the rail ("Earlier this year" ran 15px past a 568x320 window's edge beside its grid), hidden at the end. A click whose pointer went down on the rail by touch or pen is the scrub's and jumps nothing, and so is the click a scrub's lift makes, whatever pointer went down elsewhere since (`owedUntil`, set at the owner's `pointerup` and cleared at the next pointerdown or keydown, or a second after the lift, where WebKit's tap makes its click within 2ms after its `pointerup`); the record of the owner's own pointer going down, by its id, takes that deadline at its `pointerup` (`until`) and is no record past it or past a keydown, so a scrub's own click more than a second after its lift jumps, while a record that took none (a touch still down, a second finger the rail does not own) stands through a keydown until the next pointerdown or a live entry's click; a mouse's click keeps PR 1's rule, and a key's click jumps and leaves the record. A window restored past the list's first row asks the first page for its rail, its kind with it, and a jump's rows are appended under that jump's generation alone (`listGen`), none once the page is no longer its route's (`ownedGen`, an artist's albums and the favorites too), so neither a rapid scrub nor a boost to an operator page lets a queued frame append to a list it left. What stays open: Recently Added files by `AddedAt`, the earliest `indexed_at` of an album's tracks, which a re-index of every track moves, so such an album shows under this month (ordering by `first_indexed_at` changes the sort and the catalog's projection, an item of its own); the reader's UTC offset is the one at the request, so in a month with a clock change an album indexed within an hour of a boundary may file in the period beside it; a touch laptop (a fine main pointer with a coarse one beside it) is pinned at the source alone, since no WebKit context reports one; a window 500px tall or less has no 44px column; and a finger reads no count, the callout saying an entry's words alone (the audit's item 15 stays open). **Don't draw a rail whose entries are not the sort's keys, weight a band by its count, show the century on some bands and not others, file a year outside 1000-9999 anywhere but `?`, file Recently Added by any calendar but the reader's, jump from an empty entry or twice for one tap, let any pointer but a scrub's owner start, take over or move it, let a scrub's click jump again or stay owed past the next pointerdown or keydown or a second, empty a jump's list without keeping its height until its rows land and any scrub that jumped has lifted, leave a landed jump that height cut short of its edge at that lift, let a scrub's jumps write a place before its lift, let a rail a filter has replaced take a scrub, append a frame to a page its route no longer owns, or size the rail by width alone.** `TestTheAlbumRailFollowsEverySort` (the composers' list and a count-ordered genre list too), `TestTheDateRailFilesByTheReadersCalendar`, `TestTheYearSortFilesYearsItCannotPlaceUnderUnknown`, `TestTheRailTakesAFingerWhereAnyPointerIsCoarse` and, under node, `TestTheYearRailFollowsThePhonesBands`, `TestTheDateRailNamesItsPeriods`, `TestAFingerScrubsTheRail`, `TestAScrubIsItsOwnersAlone`, `TestAScrubCrossesTheShortWindowsGrid`, `TestNoPointerTakesAScrubFromItsOwner`, `TestAScrubsLiftOwesItsClickASecondAtMost`, `TestTheOwnersPointerDownAgainEndsItsScrubFirst` and, over the list's page model, `TestARestoredListKeepsItsRailAndItsKind`, `TestARapidScrubAppendsOnlyTheLastJumpsRows`, `TestAHeldFingerReadsTheRailWhereItsJumpFoundIt`, `TestAHeldFingerKeepsTheJumpsHeightUntilItsLift`, `TestAScrubWritesItsPlaceOnceAtItsLift`, `TestALiftCompletesTheJumpItsHoldCutShort`, `TestTheOldRailTakesNoScrubWhileAFiltersRowsAreHeld` and, through app.js's boost router, `TestAFrameQueuedBeforeABoostAppendsNothing` pin it; what the rules do in a real engine is the record's WebKit and Chromium evidence.

- **The Settings page and the trays never bound the snapshot count, leave it out unless changed or unconfirmed, and refuse a number that is not plain digits; an axis says its order, nobody infers it from its entries** (2026-12-27, backlog B1849, B1843).
  The count: `config.Validate` takes every whole number for `backup.keep`, and a negative one keeps every snapshot. With
  a `min` or a `max` on the page's box, a stored count outside it makes the browser refuse the whole form, whatever was
  changed, and say nothing where another tab is the one shown. What the bridge refuses, the page shows as the save's
  answer. A save leaves
  `backupKeep` out while its text is the box's `defaultValue`: the count the page was drawn with, or the one it last
  saved, which the submit handler puts there. So a save of another setting neither puts an old page's 7 over a -1 set
  since, which turns the deletion of old snapshots on, nor rounds a number past 2^53. In one case the count goes out
  whatever its text: this page has sent a count and does not know whether the file holds it (`keepUnconfirmed`). The
  mark goes up as a save that carries the count is sent, and the latest such save alone (`keepSaves`) settles it. Its
  success moves `defaultValue` and takes the mark down. A 4xx with a code is the bridge's own refusal, given before the
  file is written, and puts the mark back as it was before that save. No answer, a 4xx without a code and a 500 leave it
  up. A tray saves the one field that was changed, so it has nothing to leave out.
  Plain digits: a browser's number box takes `1e3`, of which `parseInt` reads the 1, and a number past 2^53 is rounded.
  Before the form builds its body, `notPlainDigits` looks at its enabled number boxes. One whose text is neither blank,
  nor what the bridge gave it, nor digits with at most a minus before them that JavaScript holds exactly (`wholeNumber`)
  stops the save, with an error that names the box by its label. The count is asked whatever its text while it is
  unconfirmed, since it goes out then. `trayValueOf` refuses the same in a tray, and a box with `validity.badInput`
  too, whose value is "" as a blank one's is: only a box that is really blank asks for its field's default.
  An axis's order: genres go by track count and composers by surname (`librarycat.finishAxis`), and `apiPlayerGenres` and
  `apiPlayerComposers` say which to `serveAxis`, which says it to `narrowAxis`. The entries cannot show it: Łukaszewski
  sorts after Z and is filed under `#`, less than any letter, and counts can happen to fall in letter order. A guess from
  the entries took the composers' index away over one such name, and gave a genre list one. So a list in letter order can
  have two groups of `#`, one before A and one after Z. The server sends both, and the rail draws them as one entry
  (`railEntries`), the first group's with the counts summed, which jumps to the first group wherever in its height a
  finger lands: a decade's entry alone holds several buckets.
  `TestTheSettingsFormTakesWhatTheBridgeTakes`, `TestTheSettingsFormSendsTheSnapshotCountOnlyWhereItChanged`,
  `TestASaveOfAnotherSettingLeavesTheSnapshotCountAsItIs`, `TestACountWhoseSaveIsNotConfirmedIsSentAgain`,
  `TestTheSettingsFormRefusesANumberThatIsNotPlainDigits`, `TestTheBackupsTrayTakesEveryCount`,
  `TestATrayRefusesANumberThatIsNotPlainDigits`, `TestComposersGoByLetterAndGenresByCount` and
  `TestALetterInTwoGroupsIsOneEntryOfTheRail` pin it.

- **A control on the page that offers a managed field is hidden like a
  tray's row, and one that only offers a change waits to know** (2026-09-29,
  backlog B68). On a public-mode bridge whose `deployment.managedSettings`
  listed `fingerprintEnabled` and `duplicatesFilter`, the Jobs page offered
  the fingerprint Enable button and its click answered "Enable failed —
  retry", and the Duplicates page offered the policy radios and a click
  answered an alert, "these settings are managed by the control plane…":
  B35's trays on a control beside them. There are exactly four console
  callers of `PATCH /api/settings` (the Settings form, which hides managed
  fields and drops unoffered keys, the trays, and these two) and the PATCH
  is the only handler that reads the managed set. Both read the trays'
  snapshot (`trayManaged`, kept across page inits). **The Enable button
  waits for it**: `syncFingerprintEnable` shows it only for a switch that is
  off, a managed set that is known and does not name the field
  (`trayManagedKnown`; a card's button on a managed bridge must never
  flash, which a tray's rows in a closed gear can afford), and `initJobs`
  runs it again the moment the snapshot lands, not at the next 10 s poll.
  **The policy radios stay until the set says otherwise**, since they also
  say which policy is in force (`applyDupesPolicyManaged`, first from the
  set an earlier page's snapshot left, so a boosted navigation never shows
  them): the fieldset and the prose about saving one are hidden, the inputs
  disabled, and a line says which policy is set for the bridge, named as its
  radio names it (`dupesPolicyName`). Both handlers send nothing for a
  managed field (`enableFingerprint`, `saveDupesPolicy`), as `saveTrayField`
  does. **A tray blurb that counts switches is written from the rows the
  reader can see**: `spec.blurb` may be a function of the shown fields,
  which `applyTrayManaged` calls whenever the managed set may have changed,
  and the CarPlay pre-generation tray's "All three switches have to be on
  for anything to run" says how many are set for the bridge instead of
  standing beside the two rows a hosted bridge leaves it (`carPlayBlurb`;
  the DSD row is not one of the three).
  `TestTheFingerprintEnableButtonIsOnlyOfferedWhereTheOperatorOwnsTheSwitch`,
  `TestTheDuplicatesPolicyIsOnlyOfferedWhereTheOperatorOwnsIt` and
  `TestTheCarPlayTrayBlurbCountsOnlySwitchesTheReaderCanSee` run the shipped
  functions under node.

- **The variant panel redraws IN PLACE after a tray save** (2026-09-29,
  backlog B68). A save in the panel's gear called `onChanged`, the whole
  route's re-render: after turning PCM upscaling on from the Variants tab,
  `document.activeElement` was `#player-title`, the panel had no gear left
  and the tray's "Saved." was gone (Chrome 152). The panel now takes
  `refresh` (a fresh `variants` block: the album view and the artist view
  fetch their detail again) and `alive` (`gen() === at`, whether the route
  is still the one it was drawn for), and repaints around its gears.
  **Every node the panel owns is built once** and `paint` updates text,
  disabled states and attributes on them; `reconcile` adds and removes only
  the nodes a state needs and never moves one that is already in place,
  because detaching a node takes the focus out of its subtree, and the
  reader is in the tray's switch. **Don't let `reconcile` move a node the
  panel owns that is already in place: detaching a node takes the focus
  out of its subtree.** The gears stay once built (a note, and the
  gear beside it, are `switchNote`; the note's text follows the state and
  the gear outlives it), so the panel's tray answers for the CarPlay switch
  too once generation is on, and a redraw for that field is skipped while
  generation is off. Concurrent redraws end on the newest one's answer
  (`seq`), and a FAILURE a newer redraw has overtaken is left to it, since
  handing over to the route there would re-render it away under the newer
  redraw (a review on #1094); an answer after the route moved on, an
  aborted fetch, and an answer with no summary paint nothing; the newest
  redraw's failed fetch hands over to `onChanged`, whose re-render fetches
  again and shows its own error state; a panel given no `refresh` (the
  folder view has no trays) calls `onChanged` as it always did, and an
  `alive` that is not a function reads as no route check. **Not redrawn in place, still whole-route:
  Delete (the numbers are true when it answers, and the track marks beside
  the panel change with them) and the live refresh
  (`onVariantChange`, every 8 s while a batch runs).**
  `TestAVariantTraySaveRedrawsThePanelInPlace` runs the shipped panel on a
  DOM that models the focus rules (a `reconcile` that rebuilds its children
  is red on the focus lines alone), and
  `TestTheAlbumAndArtistViewsLetTheirVariantPanelRedrawInPlace` the shipped
  views: a panel that can redraw and is never handed the fetch falls back to
  the re-render without a word.

- **What became of a press on that panel belongs to its scope and kind, not
  to its row** (2026-12-27, backlog B1857). The live refresh redraws the page
  as conversions finish, which with a full queue is all the time, and its 8 s
  count from the last refresh, so the first one can come at once. `run` wrote
  the answer into its own row, which that redraw took out of the page: "The
  queue is full now, so the rest did not fit" could vanish at once, and never
  showed where the redraw came while the request was out. Generate was on in
  the new row then, and a second press sent the batch again. `variants.js`
  keeps a press by scope and kind (`presses`): the buttons whose request is
  out, and what the status line says, which is always the answer of the button
  pressed last. A panel built for the same scope and kind takes it over
  (`pressOf`) and shows the answer when it lands. **One rule paints a button,
  every time** (`showPress`): it is off while the numbers say so, while its own
  request is out, and after an answer that leaves nothing to ask for. A tray
  save paints by it too; before, one turned a button on again whose request was
  still out. The old row's state is never copied, since the coverage may have
  changed. After a Delete the fresh numbers alone decide: its answer stays to be
  read, and the button follows what is held.
  The redraws this module asks for carry the presses over: the live refresh,
  the one after a Delete, and the one a tray save falls back to. Each reaches
  `clearVariantRefresh` before its call returns, so a flag around the call
  (`redrawPage`) tells it from every other route, and those drop the presses: a
  link, back or forward, the way back to the same page. **Don't paint a button
  or its answer anywhere but in `showPress`, and don't let `route()` wait before
  `clearVariantRefresh`.** A request whose page the reader has left paints
  nothing, and a Delete that ends then redraws nothing: the page it would redraw
  is the one they are on now.
  The refresh that comes with the queue empty drops an answer that has landed:
  the new numbers are the answer, and "the queue is full" would be false. It
  keeps a request still out. Where that event comes while the view is fetching
  there is no hook, and no event comes after it, so it is remembered until the
  next `clearVariantRefresh`, and `onVariantChange` runs the refresh in a task of
  its own, if its hook is still the current one.
  Why a batch stopped is `truncated` in the console's answer, `queue_full` or,
  for anything else, `stopped`, from `transcode.SubmitResult.Truncated`, which
  both loops set where they end. `/v1` does not carry it, and nothing counts the
  tracks left out, since some of them may be converting for another batch.
  `TestAPressBelongsToItsPageNotToItsRow` and
  `TestThePanelSaysWhatBecameOfABatch` run the shipped panel under node,
  `TestTheShellRedrawsThePageWithinItsEvent` reads the shell, and
  `TestABatchSaysWhatEndedItsLoop` and
  `TestTheConsolesBatchAnswerSaysWhatEndedIt` ask the two loops and the route.

- **Every control that disables itself around a request goes through
  `setDisabled`, which gives focus back** (2026-09-29, backlog B68). The
  Jobs page's "Scan now" read `document.activeElement` as the body while its
  handler had it disabled, and still 4.5 s later once it was enabled again
  (in the test browser), so a keyboard or screen-reader user lost their place after
  every "Scan now", "Retry missing" and the like; `saveTrayField` had given
  focus back for a tray's switch alone. `setDisabled(control, disabled)` in
  app.js is that rule for the 36 sites that disabled a control by a literal
  (app.js's 29 and the player's 7), and the enables that ended them:
  disabling notes on the control (`dataset.refocus`) whether it
  had focus, and enabling gives focus back to a control that had it, unless
  something else took focus meanwhile (`document.body` or nothing has it),
  never to a control that did not (some browsers focus no button on a click), and
  to nothing a redraw replaced. The note is on the control so the enabling
  call, a `finally` or a 4 s timer away, needs no variable carried to it,
  and `saveTrayField` no longer holds a copy of the rule. **The player
  reaches it through `window.BridgeControls`** (app.js is a classic script
  and the modules cannot import it, the `BridgeFeatureTray` handshake), with
  `ui.js`'s `setDisabled` as the forwarding wrapper whose fallback is a plain
  assignment: one implementation, and a page without app.js only loses the
  focus. **Never write `.disabled = true` or `= false`, or the attribute
  forms, outside the helper**: `TestNoConsoleControlDisablesItselfOutsideSetDisabled`
  sweeps app.js and every player module for them (a value computed from state,
  `gen.disabled = !actionable`, is not a request in flight, and the variant
  panel routes even those through the helper because an in-place repaint can
  disable a control the reader is on). `TestSetDisabledGivesFocusBackToAControlThatHadIt`
  and `TestAJobButtonGivesFocusBackAfterItsRequest` run the shipped helper and
  `wireJobButton` under node with the fixup rule modelled in the DOM.
  **Not covered: a control that VANISHES on success** (the fingerprint Enable
  button hides once the switch is on, a Delete re-renders the route), which
  has no control left to give focus to.
  **Its note on the control (`data-refocus`) is a claim that ends at the first
  landing anywhere since (app.js's `endRefocusClaims`, CON025): don't read a
  claim as standing once the focus has landed, or register that listener
  anywhere but once, beside the publication.** (2026-12-01.) The note was
  ended by its own control's enabling alone, so a focus that moved on and
  then went nowhere (a blur, or what held it taken out by a redraw) read as
  the claim's: the enabling took the focus back from nowhere, and route()'s
  redraw kept nowhere for it. A capture listener on the document, registered
  as app.js loads, beside `window.BridgeControls`, in no page's init, deletes
  every `data-refocus` at a `focusin` on any element but the body: a landing,
  the reader's or a script's, where the browser's focus fixup, a removal and
  `blur()` leave the focus on the body and tell nothing. The helper's body is
  as it was. The bar clears a claim of its own as it hands the focus on (Now
  Playing's entry). `TestSetDisabledGivesFocusBackToAControlThatHadIt`'s case
  of a focus moved, then nowhere, pins it, and the test fails where app.js
  registers no such listener; `sharedControlsScript` cuts the listener with
  the helper for the console's harnesses. App.js's three `.disabled =`
  assignments of a computed value (the trash's Empty, the clear phrase's
  submit, the clear button) are no request's, make no claim and are no
  literal the sweep refuses (ops/engineering-log/2026-12/2026-12-01-con025-pr-2-claim--feat-con025-now.md).

- **…and a page that redraws after a save reads what it draws from the
  server, never the page seed** (2026-09-28, backlog B35). The Smart mixes
  page drew its off state from `seed.mixesEnabled`, read once per page load,
  and handed its tray no `onSaved`, so after its own gear saved the switch
  on the page said "Smart mixes are off" beside "Saved.", and the player's
  own navigation back to it said it again, until a reload (seen in a
  browser). The seed is read once per page load and neither a save nor the
  player's navigation reloads it, so **nothing a gear on a player page can
  save belongs in it**. `GET /api/player/mixes` answers `enabled` per
  request, and `managed` when the control plane owns the switch, so the off
  state points at the gear only where the gear can turn it on. The page
  redraws for `smartPlaylistsEnabled` alone, and IN PLACE: toolbar and tray
  are built once per route, the redraw repaints the view and the bar ahead
  of the gear, and is refused once the route has moved on, so the tray and
  its "Saved." survive, as the variant panel's do since 2026-09-29 (its
  bullet, above). **The player also drops the
  trays' shared settings snapshot on every route**
  (`BridgeFeatureTray.invalidate`, from boot.js's `route()`), the drop an
  operator page gets from its page init, which the player never runs: a
  player tray showed a switch as it was at page load, beside a view that
  now reads the server fresh.
  `TestTheSmartMixesPageRedrawsInPlaceAfterItsGearSavesTheSwitch` runs the
  shipped view under node; `TestThePlayerRouteDropsTheTraySnapshot` pins
  the drop structurally, since `route()` cannot run without booting the
  player. **A drop also discards the answer to a request made before it**
  (a review on #1088): `invalidateTraySettings` nulled the promise and
  left the request running, so its answer still became the snapshot, over
  a newer answer or in place of the one the new page waited for, and its
  failure dropped the newer request. In a browser, with the older answer
  held back: the Jobs page's Smart mixes switch rendered off at the next
  tray sync while the server held on. `traySettingsSnapshot` caches an
  answer, and drops a failed request, only while its request is still
  `traySettingsPromise`
  (`TestADroppedTraySnapshotIsNotCachedWhenItsAnswerArrives`).

- **…and so does every other console error body that carried a filesystem error: what failed and what to do, in words that name no path, with the error logged whole at Error** (2026-10-31, B604's second round: a review of the integrated branch, and a sweep of the console's 500s beside its findings). `GET` and `POST /api/backups` (`backupsListRefusal`, `snapshotRefusal`: a permission; a file held busy past the read's retries, asked first, since on Windows its last error is an access denial; a stop; or the log, which keeps a player-identity refusal's advice), `GET /api/cert` (the 404 keeps `bridge cert rotate` and the pairing warning without the path; the 500 is a permission or the log), `POST` and `DELETE /api/roots` (`rootStatRefusal`: no folder there, a permission on the way to it, or the stat's own answer through `fsutil.ErrorWithoutPath`; a file; a relative path the working directory cannot resolve; the two basename refusals name the folders by their names, which the app keys tracks by), the four token writes (`writeTokenStoreFault`: what did not happen, a token not revoked or rotated still working, then a permission or the log) and the compaction's 500. Every one wrote the error's text or the path, and a relative root named the bridge's working directory. A path the console shows in a SUCCESS body stays (the roots); the backups' bodies have named none since B653 (the next bullet), whose create logs the prune's warning (`TestPruneWarningTextSurfacesBothErrors` pins its text). Status and error codes are unchanged. **Don't write a filesystem error's text, or a path a request carried or resolved (but an upload's file by its path in the library, in 409 `upload_incomplete`, B2008), into a console error body; add a class with its remedy.** That one names its file by design: a person can see to a file that could not be added only once it is named, and the path is the one their browser sent, never one of this host; its reason is `pathless`'s. `TestABackupThatFailsAnswersWithoutAPath`, `TestTheCertificateTileAnswersWithoutAPath`, `TestARootTheConsoleRefusesIsRefusedInWords`, `TestATokenWriteThatFailsAnswersWithoutAPath`, `TestACompactionThatFailsAnswersWithoutAPath` and `TestTheConsoleSaysWhatFailedByItsClass` pin it.

- **The Player page's three writes hold the console's lock (`Server.mu`) from their read of the player configuration (`before`) to their answer, and it is not redundant with the holder's** (B601 round 3; a review on #1371 read it as redundant; the OpenHome switch since B612). Each write compares `before` with the clone its `CfgHolder.UpdateChecked` changes (`playerInterruption`: `Withholds(before, next)`) and with its answer's `after` (`writePlayerChange`), and the holder's lock begins only at the update. The three writes are the only writers of `output.player` in the process and each takes it (`lockPlayerWrite`), so `before` is the player configuration the update changes; writers that take no console lock (the variants folder's, the UPnP servers') may still change other fields before the clone. Without it, a DAC choice saved between another write's Load and its clone lifts a withholding `before` still shows, and the play that starts on it is stopped unasked and answered as not interrupted. The OpenHome switch compares nothing for an interruption, and takes the lock for its unchanged answer, which reads `before`: without the lock, a value another write saves beside it can be answered unchanged with nothing saved. **Don't take the lock out of any of the three, or load `before` or the answer's `after` outside it.** `TestTheOpenHomeSwitchWaitsItsTurnBehindAnotherPlayerWrite` holds a DAC choice or the player switch inside its turn and requires the OpenHome switch to wait for the console's lock before it reads `before` (red at once with its lock taken out); `TestAWriteBehindADACChoiceAsksBeforeStoppingThePlayItLetStart` parks a choice of the boot DAC inside its turn and lets it go only once the second write (the switch turning the player off, or a third DAC) waits for the console's lock (`testPlayerWriteWaits`, a per-Server hook told when a write finds the lock held, a wait no fake can see) or, with a lock taken out, has read `before`; each lock taken out alone turns it red.

- **An upload session is aged from its last accepted chunk** (2026-10-09,
  backlog B213). `fileState.UpdatedAt` is stamped on the `.meta` the chunk
  already rewrites; the manifest stays immutable. The idle window is
  `SessionTTL` (default 24h). An absolute cap of seven days, or the
  configured TTL when that is longer, still sweeps a session that keeps
  receiving bytes: uncommitted staged bytes do not outlive the library trash
  window, and a longer idle window the operator set is honoured. A meta
  written before the field existed falls back to that meta file's mtime, then
  to `CreatedAt`. An orphan whose manifest does not parse stays on the
  directory mtime. Trash stays on the stamp directory name. The recorded
  field outranks a touched or back-dated meta mtime, and an idempotent
  resend of a finished file does not move the activity. An empty write to
  a file that is still short does not refresh it either: `io.Copy` of an
  empty reader returns 0 and no error, and that chunk leaves `.meta`
  alone after the digest check and the sync. A zero-length file's first
  empty chunk records the empty digest, which is what completes it.
  (`TestSweepKeepsASessionThatKeepsReceivingChunks`,
  `TestSweepRemovesASessionIdlePastTheTTL`,
  `TestSweepRemovesASessionPastTheAgeCapWhileItIsStillActive`,
  `TestSweepCapFollowsALongerIdleTTL`,
  `TestSweepReadsMetaMtimeWhenNoActivityWasRecorded`,
  `TestSweepTrustsRecordedActivityOverTheMetaMtime`,
  `TestSweepDoesNotRefreshActivityOnAnIdempotentResend`,
  `TestSweepRemovesASessionThatReceivedOnlyEmptyChunks`,
  `TestAZeroLengthFileCompletesOnItsFirstEmptyChunk`.)

- **A stop and a failure keep an upload's session alike, and a choice carries
  on the session made from it, told by its mark** (2026-12-27, backlog B1848).
  This is the long form of one passage of B797's entry, "One upload owns the
  upload page at a time", which stands whole in the rules file but for these
  words. Until then the passage read:

  > navigation each refuse it. Stop is offered from Try again's start, and a
  > stop puts its session on the page's list of interrupted uploads at once,
  > at the list's end so the banner's session, the one Discard it takes, stays
  > the first, then reads the list back (`showUploadStopped`): choosing the
  > same files carries the session on, as the stop's words say, even before
  > that read answers (round 2: the controls came back first, and a pick in
  > between started over in a second session). That list is the console's,
  > kept across a navigation, and has a generation (`resumableReads`, round
  > 3): the page changes the list itself where the server's answer has
  > changed before a read could say so, Stop putting its session on it (in
  > place of the copy the list holds already, if any) and taking off, once
  > answered, a commit's session whatever its files' outcomes and whether or
  > not the run still owns the page, Discard it's, and the one the pre-flight
  > deleted; each change advances the generation and draws the banner again

  **What is kept.** Only a stop put its session on the list then, and Try
  again was offered for `root_not_mounted` alone (B776), so after a dropped
  connection the same files began a second session from zero, and only a
  reload found the first. `keepUploadSession` now serves both. Every failure
  of an upload whose session was made offers Try again, and every failure
  takes away the line that an interrupted upload is being continued
  (`showUploadFailure`). After `root_not_mounted` the list is not read back,
  nor does a stale read that lands then ask for one: `Manager.List` passes
  over a root it cannot see without saying so, and its answer would take off
  the list the session that the volume's return carries on.

  **What proves a session gone.** Its own read alone (`readUploadSession`): a
  chunk for a file the session does not have and a commit into the data
  directory answer `not_found` too, the session standing. After a `not_found`
  from either, the page reads the session once. Where that read answers
  `not_found` as well, the session leaves the list and the run, with no Try
  again. Any other answer, a failed read among them, keeps the refusal and
  the session. A session that a choice matched and that turns out to be gone
  is no failure: the files go up as a new upload.

  **Which session a choice carries on.** A session holds the files the server
  took, and the one the pre-flight makes leaves out the tracks the library
  has. The page compared those with every file that was chosen, so one `.log`,
  one PNG cover or one known track made a folder differ for good, and it went
  up again beside the bytes already staged. A session now carries `pick`, the
  SHA-256 of `sessionKey` over everything that was chosen but the system
  files, which `stageFiles` drops first (`pickMark`). The page takes it before
  the pre-flight leaves anything out and sends it with both creates. The
  server takes 64 lower-case hex digits or no field, an explicit `null`
  counting as none, and answers anything else 400 for the whole request
  (`upload.ErrInvalidPick`). It keeps the mark in the manifest, gives it back
  with the session and never compares it. `isSessionOfPick` answers both the
  match that resumes (`findResumable`, for which the overwrite box must agree
  too) and the one that explains a changed box (`findFilesOnlyMatch`): a
  session with a mark is its own choice's alone, and one made before there was
  a mark is matched by its files, as B176 has it.

  A session whose files all stand at offset 0 is passed over. A Cancel or a
  failure before the pre-flight's delete leaves one that still holds the
  tracks the library has, and a resume runs no pre-flight, so it would add
  each a second time; a new upload loses nothing by it. The page does not
  delete it: an offset the server could not read is listed as 0, and another
  tab may be sending to it. It stays listed for Discard it and the sweeper.

  **Of two files at one path the first is sent**, the one `Manager.Create`
  records; it answers "declared twice" for the second. `transferAll` found its
  files in a map by path, in which the last one stands, so the second one's
  bytes went out under the first one's name and size. A longer one landed in
  the library cut short, with nothing said, and a shorter one kept the page
  sending empty chunks without end, each answered with the offset the server
  held. Such a choice still gets no mark and no fingerprints
  (`attachUploadIdentity`), so whatever is chosen next starts over: no picker
  promises which of the two it lists first, and an identity does not hold the
  order.

  Both pickers hand over a copy of their files and are cleared
  (`stageFromInput`), since WebKit sends `cancel`, not `change`, for the choice
  an input still holds: choosing the same folder again, as the page asks, did
  nothing.

  **Don't read the list back while a root is away, take a chunk's or a
  commit's `not_found` for a session gone, match a session that has a mark by
  its files, take the mark over the files the server took or after the
  pre-flight's drop, leave it out of the second create, let the server compare
  it, carry on a session with nothing staged or delete it from the page, send
  any but the first of two files at one path, give such a choice an identity,
  or let a picker keep its last choice.**
  (`TestAFailedUploadIsCarriedOnFromThePage`,
  `TestAFailureTakesTheContinuingLineAway`,
  `TestAnUploadTheBridgeNoLongerHoldsIsSaidGone`,
  `TestACommitWhoseAnswerWasLostAddsNothingTwice`,
  `TestAFailureOfAnUploadThatLostThePageChangesNothing`,
  `TestAVolumeThatWentKeepsItsUploadOnTheList`,
  `TestAGoneSessionBesideAnotherOfItsChoiceIsNoChangedSetting`,
  `TestAFolderWithFilesTheBridgeLeavesOutIsCarriedOn`,
  `TestAChangedChoiceStartsOver`,
  `TestASessionWithNothingStagedIsPassedOver`,
  `TestARefusedSecondCreateKeepsTheWholeChoice`,
  `TestAChoiceWithNothingNewMakesNoSecondSession`,
  `TestOfTwoFilesAtOnePathTheFirstIsSent`,
  `TestTheSameChoiceAgainIsTakenByBothPickers`,
  `TestThePickersForgetTheirFilesOnceCopied`,
  `TestCreateKeepsThePickAsItCame`, `TestCreateRefusesAMalformedPick`,
  `TestUploadSessionCarriesItsPick` and
  `TestUploadCreateRefusesAMalformedPick` pin it.)

- **With `upload.stagingDir` set, a new session is staged in that folder under
  a hash of its root and leaves a mark in the root's own `.bridge-upload/`
  (`sessionDoc.mark`); its commit asks for the mark at its start and for each
  file, copies the file to a new hidden one there, hashing what it writes and
  reading nothing back, syncs, closes, asks for the mark again, renames the
  copy into place and deletes the part last** (2026-12-28, backlog B1946, two
  rounds). Staging inside the root makes a commit a rename, and makes every
  chunk and every resume a write on the library's disk, cut back to its offset
  and synced there. On a network share, a slow disk or a mounted object store
  that is where an upload's time goes. The setting is off unless an operator
  names a folder. Without it a commit is the rename it was, no mark is made or
  asked for, and no other place is looked at (nor was anything held, until
  B2008, below: every commit holds its session now, `hold`).
  Three things changed for such a bridge too: a root whose folder cannot be
  read hides no session in another (`findSession`), a session's manifest and a
  chunk's progress go only into a folder that is there
  (`atomicwrite.WriteBytesInExisting`), and the sweep leaves a file named as a
  mark alone until its age, since the setting may have been on before.

  **Where a session lives.** In `<stagingDir>/<hex SHA-256 of the configured
  root>/<sid>/`, with the same three kinds of file. `places`
  (`internal/upload/staging.go`) is the one list everything goes by: each
  root's part of the staging folder, then each root's own folder, which holds
  the sessions begun before the setting; those are still found, finished by a
  rename and swept. A session's root is told by where it lies, so a path
  written into a manifest redirects nothing. A place that cannot be read hides
  no session in another: its error is the answer only where the session is in
  none of the rest, and a root that reads as not mounted still answers B776's
  refusal before it. A create makes the root's part and the session's folder
  and never the staging folder itself: where that is gone, its disk is away,
  and making it would fill the bare mount point. It first makes the session's
  folder in the library and takes it back, so that a library the bridge may not
  write to is refused before the transfer, as it is without the setting, and
  not by the commit. A session of a root that is no longer configured is in no
  place: not listed, committed or swept, and counted in the line a start logs
  (`logStaging`), since a root taken out by mistake comes back.

  **A session is looked for once** (round 2). It carries the folder its
  manifest was found in (`sessionDoc.dir`, never written to disk), and every
  later step goes by that one: its progress, a chunk, the guard's question,
  the commit, an abandon and the sweep's ageing. The first version looked for
  the folder again at each step and took any error but "not there" for the
  staging folder. Beside a staging folder that could not be read, a half-sent
  session in the library then read as empty and took no further chunk. A
  create writes the manifest into the folder it has just made, and a chunk its
  progress into the one its session was found in, neither ever making one: a
  folder that is gone is an error. So a create whose folder goes leaves no
  session in the library, and a chunk that ends after its upload was discarded
  is not acknowledged and brings no folder back. A list is no search: a place
  that cannot be read fails it (500, the place named in the log alone), since
  the console takes a list for all there is, and an upload that it leaves out
  can no longer be resumed there.

  **The mark** (round 2). B776's guard goes by what the index and the folder
  hold, so it takes a bare mount point for the library in two states: while
  nothing is indexed, as at the first upload into a new library, and once
  something was written there. The second follows from a copy: an open file
  outlives a lazy unmount, so a copy can end well after its disk is gone, and
  `os.MkdirAll` then makes the album's folder on the bare mount point. So a
  create leaves a small file in the root's own `.bridge-upload/`,
  `.begun-<sid>`, that holds the time the session was created. It is written
  before the manifest, so that no session that can be found is without one,
  and a create that fails takes it back. The commit asks for it
  (`sessionDoc.here`) once at its start, after the guard, and refuses the
  whole commit without it as the guard does (`manifest.ErrRootNotMounted`, 409
  `root_not_mounted`): the session stays, and lands every file once the volume
  is back. It asks again for each file, before the copy, and after the copy
  right before `os.MkdirAll`: that file then fails, and nothing is made. A
  mark outlives a remount and a restart, which a device's number does not. It
  goes with its session, after it. The sweep looks for no mark's session: two
  roots can be two names of one folder, each with sessions in a part of its
  own, and a staging disk that is away looks like an empty one. A mark goes by
  its age alone, a day after the longest life `sessionExpired` gives a session
  (`markLives`), by the time in it and not by its file's, which a copy of the
  library or a restore changes; one whose text is no time goes by its file's,
  and one of which neither can be read, as on a share that fails for a moment,
  stays. A session that lies in the library has no mark and is asked for none.

  Three limits. The mark shows that the library changed after the upload began,
  not that the volume was there when it began: a new, empty library whose disk
  is away at the create gets its mark on the bare mount point. A disk that goes
  between the last look and `os.MkdirAll` is not seen. A volume nested in the
  library is covered by the guard alone, as before.

  **The copy** (`copyIn`, in `commitOne`) stands in the rename's place, under
  the same locks and after the same checks. Each copy asks B776's guard again,
  and then for the mark (`stillThere` since B2008, which an empty file and a
  file that starts over ask too): the commit asked when it began, and a volume
  that goes away between two files would leave the next one on the bare mount
  point, reported as committed and its part deleted, for the scans to read as
  what the library holds. Without the setting the parts go away with the
  volume. The copy goes to a new file (`O_EXCL`) directly under the root's
  `.bridge-upload/`, where no scan looks and where the sweep clears what a
  crash leaves. A file that has that name already is refused and stays. The
  bytes are hashed as they are written, and the copy refused unless its length
  and hash are what the session recorded; nothing is read back from the
  library's disk. Its sync and its close are both asked, since a share can
  report a failed write as late as the close; a copy that failed is closed and
  removed without a sync. It has the staged part's mode, 0644 under the umask.
  The part goes after the rename and the sync of the parent, so a crash
  anywhere leaves the part, or the file in the library, or both, and a second
  commit neither damages nor removes what landed. A copy is long enough for a
  file to come to the path by another way than an upload, so the destination
  is looked at again before the rename, and the upload skipped where a file is
  there, unless it overwrites. The reason of a failure names no path; a
  destination on a mount nested in the library fails as before, and says that
  it is another disk.

  **A commit that runs is left alone.** It can take minutes, so it holds its
  session: an abandon is refused (`ErrCommitRunning`, 409 `commit_in_flight`),
  the sweep passes the session over, and a second commit waits for it and then
  finds no session, or since B2008 adds what this one could not. While any
  commit runs, the sweep leaves every stray file in the roots' own folders, one
  of which may be that commit's copy; they go with the next pass. In the staging
  folder it removes only an expired session of a configured root, in a folder
  named as sessions are: whatever else is there is the operator's.

  **Room.** The declared bytes and the floor must fit on both disks, the
  staging disk asked first. On one disk for both the declared bytes count twice
  and the floor once, since each file stands there twice until its part goes. A
  short staging disk is said in a sentence of its own, with nothing to reclaim:
  an emptied trash frees nothing there.

  Accepted: the commit answers only once the copy is over, so a proxy in front
  of the console may give up first, and the bridge finishes all the same. A
  chunk staged in that folder is taken while its library's volume is away,
  since it writes nothing there; the create and the commit ask (B776). The
  check of the folder is `config-lifecycle.md`'s. Accepted then, and gone
  since B2008 (below): one attempt ended the session, and a file that failed
  was uploaded again; and an overwrite finished after a crash called a file
  failed where the killed commit had landed it and removed its part.

  **Don't write under a file's final name or remove first what it replaces,
  copy a file without asking the guard and for the mark, make a folder in the
  library after a copy without asking for the mark again, take a mark away
  before its session or because its session is not found (it goes by its age),
  claim the mark shows more than that the library changed after the upload
  began, tell a session's root by its manifest, look for a session anywhere but
  in `places`, look again for the folder a session was found in
  (`sessionDoc.dir`) or make it again, let a place that cannot be read hide a
  session in another or a list leave one out, let the sweep or an abandon touch
  a session whose commit runs, remove from that folder anything but an expired
  session of a configured root, or fall back to the library where the folder
  cannot be used.**
  (`TestAnUploadIsPreparedOutsideItsLibrary`,
  `TestAStagedSessionIsFinishedAfterARestart`,
  `TestAStagedSessionsRootIsToldByItsFolder`,
  `TestASessionBegunInTheLibraryIsFinishedThere`,
  `TestASessionOfARemovedRootIsLeftAsItIs`,
  `TestAStartSaysWhereUploadsAreStaged`,
  `TestTheSweepTakesOnlyExpiredSessionsFromTheStagingFolder`,
  `TestAnUploadNeedsRoomOnBothDisks`,
  `TestAPlaceThatCannotBeReadHidesNoSession`,
  `TestAStagingFolderTheBridgeCannotWriteToIsNamed`,
  `TestALibraryTheBridgeCannotWriteToIsToldAtTheCreate`,
  `TestAChunkOfAnAbandonedSessionWritesNothingIntoTheLibrary`,
  `TestNobodySeesAHalfCopiedFile`,
  `TestACopyThatFailsLeavesTheLibraryAsItWas`,
  `TestAStagedFileChangedAfterItsUploadIsNotCopiedIn`,
  `TestAFileIsNotCopiedToWhereItsLibraryWas`,
  `TestAKilledCommitIsFinishedByTheNext`,
  `TestTheSweepLeavesARunningCommitAlone`,
  `TestAnAbandonIsRefusedWhileTheCommitRuns`,
  `TestASecondCommitWaitsForTheFirst`,
  `TestTwoStagedUploadsToOnePathLandOne`,
  `TestChunksGoOnBesideARunningCommit`,
  `TestAFileThatComesDuringTheCopyIsKept`,
  `TestACommitWaitsForItsLibraryToComeBack`,
  `TestNoCopyIsMadeOnABareMountPoint`,
  `TestACopyThatOutlivesItsVolumeMakesNoFolder`,
  `TestACommitWithoutItsLibraryIsRefusedWhole`,
  `TestACommitWithoutItsLibraryIsRefusedAtTheConsole`,
  `TestACommitIsRefusedOnceTheLibrarysStagingFolderIsCleared`,
  `TestTheMarkGoesWithItsSession`,
  `TestASweepKeepsTheMarkOfASessionItDoesNotFind`,
  `TestAFolderLeftInTheLibraryTakesNoMarkWithIt`,
  `TestAMarkGoesByItsAgeAlone`, `TestAMarkThatCannotBeLookedAtStays`,
  `TestASessionInTheLibraryGoesOnBesideAnUnreadableStagingFolder`,
  `TestACreateWhoseFolderGoesMakesNoOther`,
  `TestAChunkOfADiscardedUploadIsNotTaken`,
  `TestAListThatCannotReadAPlaceIsAnError`,
  `TestAListOfUploadsThatMissesAPlaceIsAnErrorAtTheConsole`,
  `TestAFileInACopysWayStays`, `TestACopyThatFailedIsNotSynced`,
  `TestACopyIsNeverAFileThatIsThere` and `TestACommitCrossesRealDisks` pin
  it.)

- **With `upload.libraryLimitFile` set, an upload that would take the library
  over the number in that file is refused at its create and again, whole and
  before its first file, at its commit, which keeps its session; every regular
  file under every configured root counts, trash and files no scan knows
  included, but for each root's own `.bridge-upload`, the data directory and a
  nested root's second time; a count kept for two minutes may only say yes; and
  commits run one at a time, each holding its session** (2026-12-29, backlog
  B2004). Whoever runs a bridge for somebody else could bound the library only
  with a filesystem quota, which reads as a full disk, cannot be set below what
  is there already, and which not every store has. The setting is off unless it
  names a file, and then `checkLimit` and `moved` return at once: nothing is
  read, walked or counted, and no commit waits its turn. (`hold` did too,
  until B2008, below: a commit holds its session whatever is set.)

  **The commit is refused whole.** Until B2008 a commit ended its session
  whatever became of its files, so refusing one file in `commitOne` would have
  thrown away what was an hour on its way. The session would stay now, and such
  a refusal still leave part of an album in a library that has no room for the
  rest. `Commit` asks once, after its other whole refusals and before its first
  file, and leaves the session, its parts and its manifest as they were. A count
  can take minutes, so the root guard and the session's mark are asked again
  after it: a volume that went meanwhile would fail every file. The page shows
  the sentence with Try again, which commits the same session with nothing sent
  twice; its script needed no change for that.

  **What an upload adds** (`growth`): each file's declared size, less the
  regular file it replaces where the session overwrites, and nothing for a file
  that is there already where it does not, since the commit skips that one. So a
  killed commit is finished at an exact fit. An upload that adds nothing is
  taken over the limit or not, whatever the file says.

  **What the library holds** (`countLibrary`) is read from the disk, not from
  the catalog, which knows neither the trash nor the files no scan takes. A root
  is looked at first and the root guard asked after, by a path under it: the
  other way round, a volume that goes in between would pass for a root not made
  yet. Once walked it is looked at again (`fsutil.DirStillIs`), since a volume
  that goes during the walk can leave an empty folder and no error. A root its
  first upload makes holds nothing. Whatever else cannot be read, but for what
  vanished below a root meanwhile, leaves no number: what is missing from a
  count would pass for room. The one exception is a folder that ext4, Windows or
  macOS keeps for itself directly under a root (`volumesOwn`: `lost+found`,
  `System Volume Information`, `.Trashes` and their like) and lets nobody else
  open: a library with a disk of its own holds one, and would take no upload
  ever again. The bridge's own trash that cannot be read still fails the count. The data directory and a nested root are told by
  their identity, not by name as a scan tells the first, since a link can lead
  to either.

  **A kept count may only say yes.** It belongs to its list of roots and grows
  by a commit's whole declared sizes as that commit begins, so no commit makes
  it short. What does not fit by it is counted again before it is refused:
  an emptied trash is room at once, and neither the trash nor a restore has to
  tell anybody. A count that a commit ran or ended beside answers its own
  question and is not kept, since it may have passed a folder before a file
  landed there (`moves`, odd while a commit adds).

  **The answers.** A full library is the 507 of a full disk, in the same words,
  with the room left under the limit, what the upload adds and what the trash of
  every root holds as its numbers. A
  limit or a library that cannot be read is 503 `storage_unavailable` in fixed
  words, the file, the place and the reason in the log. It pauses uploads and
  never stops a start.

  **Left as they are.** A file moved to the trash between a commit's question
  and its rename is there twice, so the library can end over the limit by that
  commit's files, and the next upload that adds bytes is refused. A file moved
  as the library is counted (to the trash, or back) can be missed, and one
  copied in by other means is not in a kept count: room that is not there, for
  two minutes at most. The small
  record beside a trashed file counts, and nothing foresees it. A file the
  library holds under another path is charged at the first create, as the disk
  check charges it. **Don't refuse a file of a commit that has begun, refuse
  from a kept count, keep a count a commit ran beside, take a missing or
  malformed limit file for no limit or for the last one, take a failed walk for
  zero, count a root without asking its guard, tell the data directory by its
  name, put the limit's file or a path in an answer, or read or count anything
  while the setting is off.**
  (`TestWithNoLimitFileNothingIsReadOrCounted`,
  `TestALimitFileThatHoldsNoNumberTakesNoUpload`,
  `TestALimitIsReadAsItsHostWritesIt`,
  `TestALibraryIsFilledToItsLimitAndNotPastIt`,
  `TestWhatCountsTowardsTheLimit`,
  `TestTheDataDirectoryIsLeftOutHoweverItIsReached`,
  `TestALinkIsFollowedAtARootAndNotBelowOne`,
  `TestARootInsideAnotherCountsOnce`,
  `TestALibraryThatCannotBeReadWholeTakesNoUpload`,
  `TestALibraryWhoseVolumeIsAwayIsNoRoomForAnother`,
  `TestWhatIsRemovedAsTheLibraryIsCountedIsNoFault`,
  `TestARootNotMadeYetHoldsNothing`,
  `TestAKeptCountSavesACountOfTheLibrary`,
  `TestALimitLoweredBeforeTheCommitKeepsTheUpload`,
  `TestTwoUploadsThatFitOnlyOneAtATime`,
  `TestACountACommitRanBesideIsNotKept`,
  `TestACommitThatWaitsItsTurnKeepsItsSession`,
  `TestAnOverwriteIsChargedForWhatItAdds`,
  `TestAFileThatIsThereAlreadyCostsNothing`,
  `TestAnEmptiedTrashIsRoomAtOnce`,
  `TestALibraryThatTakesNoMoreSaysSoAtACreateAndAtACommit`,
  `TestTheUploadPageKeepsAnUploadTheLibraryHasNoRoomFor` (under node, where
  node is installed) and cmd/bridge's
  `TestAPublicBridgesFirstUploadIntoARootNotMadeYetIsHeldToTheLibrarysLimit`
  pin it.)

- **A console upload's session ends with the commit after which every file is in
  the library or was skipped for one that is there; any failure keeps it, the
  console answering 409 `upload_incomplete`, and the next commit adds what is
  missing** (2026-12-30, backlog B2008). `Commit` removed the session whatever
  became of its files, and the console answered 200. A share that stumbled as
  the last track of an album came in cost that track: its staged copy went with
  the session, the page forgot the upload, and the person had to send the track
  again.

  **The console's rule alone** (2026-12-31, backlog B2023). The commit of a
  session another bridge began is answered 200 with the state of every file,
  also where one could not be added, and the bridge writes down which file
  arrived. Its sender may delete its own copy on that answer, so it has to hear
  of each file by itself, and a file the bridge brought in has to be told from
  one another program put there. That session too stays until none of its files
  has failed. The rules are `.claude/rules/upload-receiver.md`'s.

  **When a session ends.** `removeSession` runs only where `res.Failed == 0`.
  Until then the manifest, the metas, the parts that have not landed and the
  library's mark stay as they are. No failure is judged a lasting one: a share
  that is back in a minute gives the same error as one that is gone for good.
  The person reads the reason, and an upload that can never land ends with
  Discard it or at its session's age. A commit makes no session younger, but for
  the one that records an empty file as sent (below).

  **What landed is told by its missing part** (`settled`), and nothing is
  written down as a file lands. A part leaves the staging folder only once its
  file is in the library: the rename takes it, or `commitOne` removes it after
  the copy's rename. A session that does not overwrite skips whatever stands at
  the destination, as before. Where one that overwrites finds a part gone
  (`fs.ErrNotExist` alone; any other error fails the file and keeps
  everything), a regular file of the declared size at the destination is the
  one that landed, and is skipped too. With nothing there, or a file of another
  size, neither copy is left, and the file starts over. A part is gone only where
  the file's record lies beside its place, both asked of one open folder
  (`stagedFile`): asked by path, a staging disk that went away and came back
  between the two looks would hide the part and show the record. With the disk
  away the file is incomplete, and nothing passes for landed.

  **A file that starts over** (`startOver`) is one whose part is gone as above,
  or whose staged bytes are not what the session recorded (`errPartChanged`),
  which Try again would otherwise meet for ever. A copy compares them all
  (`copyIn`). A rename reads none, so there the part's length alone is asked:
  one of the right length whose bytes changed on the library's own disk is
  brought in as it is, by the first commit as by any later one. Its meta is written again with
  offset 0, no hash and the time of its last chunk, so the page sends this file
  again and no other. The meta is never removed and gets no new time, since the
  sweep ages the session by it (B213). What is left of the part is cut by the
  next chunk. The library is asked for first (`stillThere`: the root guard, then
  the mark): with its volume away no file that landed is found, and each of them
  would be sent again.

  **An empty file** gets no chunk from the page (`transferAll`), so its commit
  said "incomplete", and would now keep its session for ever. `finishEmpty`
  records it as sent through `writeChunk`, the part of `WriteChunk` after its
  lookup, so that no session is looked for twice (B1946), and asks for the
  library first as above. Its error is that file's failure and no other's.

  **One commit of a session at a time, whatever is set** (`hold`). A session in
  its library's own folder was held only with a limit set, since its commit
  takes an instant. A second one matters now: a person who presses Try again
  after a proxy gave up would run it beside the first, whose end takes the
  records from under it, and it would report files that landed as failed. It
  waits instead, and an abandon and the sweep leave the session alone meanwhile.

  **The answer.** The scan of what was added starts before it, on a 409 too. The
  page takes every success for the end of an upload, in a tab opened before an
  update as well, and every refusal to `showUploadFailure`, which keeps the
  session and offers Try again. So a commit that left a file out has to be a
  refusal, and the script needed corrected comments only. The message says how
  many files were added and how many could not be, and names the first of those
  with its reason; the log has a line for each. No path of this host is in
  either: `pathless` words the reason in both kinds of staging, where an
  ordinary rename answered with the error's own text, and `AssertRootContains`
  quotes no destination.

  **Accepted.** An old file of exactly the declared size reads as landed where
  somebody removed the new one's part by hand. A part that could not be removed
  once it had landed is brought in again by a session that overwrites, the same
  bytes over the same. A file that landed and is deleted before the next commit
  reads as lost and is sent again. So is one that is given another size
  meanwhile, by a tag editor say, where the session overwrites: the uploaded
  file then replaces the edited one. A session none of whose files has an offset
  above 0 is not found by choosing the folder again (`isSessionOfPick`); Try
  again carries it on. **Don't end a session over a failure, judge one lasting,
  answer one with a success, write down that a file landed or tell it by
  anything but its missing part, start a file over for any cause but a part gone
  or changed, without asking for the library, by removing its meta or making it
  younger, run two commits of one session at once, or put a path of the host in
  a reason.** (`TestAFileThatCannotBeAddedKeepsTheUpload`,
  `TestEveryFileThatCouldNotBeAddedIsLogged`,
  `TestARetryIsChargedForWhatIsMissingAlone`,
  `TestAKilledCommitIsFinishedByTheNext`,
  `TestAFileWhoseUploadedCopyIsGoneIsSentAgain`,
  `TestAnUploadedCopyThatCannotBeReadIsNotGone`,
  `TestAFileThatCannotStartOverKeepsItsRecord`,
  `TestADestinationThatCannotBeReadKeepsAnOverwrite`,
  `TestARetryWhoseVolumeGoesStartsNothingOver`,
  `TestAStagingDiskThatGoesLetsNothingPassForLanded`,
  `TestAStagingDiskThatGoesBeforeItsFileIsLookedForIsNoLanding`,
  `TestAnUploadedCopyOfAnotherLengthIsNotBroughtIn`,
  `TestAFileThatStartsOverMakesItsUploadNoYounger`,
  `TestAnEmptyFileIsAddedWithoutAChunk`,
  `TestAnEmptyFileThatCannotBeStagedFailsAlone`,
  `TestAnEmptyFileIsNotFinishedWithItsLibraryAway`,
  `TestOneCommitOfAnUploadRunsAtATimeOnOneDisk`,
  `TestAKeptUploadGoesAtItsAgeOrWithADiscard`,
  `TestACommitThatLeavesAFileOutIsRefusedAndTheNextAddsIt` and, under node,
  where node is installed, `TestAFileACommitLeftOutIsAddedFromThePage` pin it.)

- **A library path is never trimmed** (2026-10-09, backlog B178).
  `validRel` and `splitID` refuse a path or id that `strings.TrimSpace`
  would change, and `ValidateRelPath` refuses the same shape, so an upload
  cannot create a file the trash API cannot name. The refusal is for the
  whole trash request, before any move: one padded path answers 400 and
  leaves every file where it was. `validRel` removes one leading `/` and
  then checks, so `"/ Various/Album/01.flac"` is the padded name
  `" Various/..."`. Checking before the strip let it through, Trash moved
  that file, and `List`'s id failed `splitID`, so Restore and `Purge(nil)`
  could not name it. `ValidateRelPath` refuses a leading `/` as absolute
  and does not strip one, so its padding check stays on the raw string.
  A space inside a segment (`Artist/ Album/01.flac`) is that segment's
  own name. Upload can create it (a segment that ends in a space or a dot
  is what Windows strips, and a leading space inside a segment is kept),
  and trash must still be able to name it. (`TestAPaddedPathDoesNotTrashTheUnpaddedFile`,
  `TestALeadingSlashThenASpaceIsRefused`, `TestValidateRelPath`.)
  `upload.PlanScanDirs` trims nothing either: a folder may end in a no-break
  space, and trimmed it can be its neighbour's name (B1651,
  `TestAnUploadsScanReadsItsOwnFolderNotItsNeighbourWithoutTheSpace`).

- **An upload may name a dot-named folder where a scan walks it ("...And
  Justice for All", ".38 Special") and no other: each folder of its path is
  asked `fsutil.HiddenDir`, and the file its leading dot alone, since a scan
  takes no dot-named file** (2026-12-23, backlog B1651). `validateSegment`
  (`internal/upload/paths.go`) refused a leading dot on every segment, since a
  leading dot is how staging and trash hide from a scan. Since B1369 a scan
  walks two shapes of dot-named folder (three or more dots and then something
  else; one dot and then an ASCII digit), so such an album was indexed, played
  and trashed, and could not be uploaded. `ValidateRelPath` now gives each
  segment its role from its place in the path alone: every segment but the
  last is a folder. An extension says nothing (".38.flac" can be a folder),
  and what is on disk, or what an earlier request declared, can change before
  the commit asks again. A folder is asked the scan's own predicate, so the
  two cannot drift apart: `.bridge-upload` and `.bridge-trash` in any letter
  case, `.hidden`, `..data` and dots alone are refused as before, in the same
  words. The file is asked for its leading dot alone, as the trash asks it
  (`hiddenTrashPath`): one uploaded as ".38.flac" would lie in the library and
  never be a track, and "._01.flac" is no audio. The other checks and their
  order are unchanged, so the folders ".5." and "...Album " are refused by the
  trailing rule. The commit asks twice more, `commitTargets` before the root
  guard and `commitOne` before each rename, and `commitOne`'s answer alone
  stops a stored path changed on disk to `.bridge-trash/…`. `IsUnderStaging`,
  which the fuzz target asks and no production code does, judges a path the
  same way. A data directory named like an album ("...state") passes by its
  name and is refused for what it is (`fsutil.ErrInDataDir`). Still hidden
  from a scan, and so still refused: an artist's folder like ".hack".
  **Don't take a segment's role from anything but its place in the path, ask
  `HiddenDir` of the file, or ask `ValidateRelPath` or `IsUnderStaging` about
  a folder's path alone.** (`TestValidateRelPath`, `TestIsUnderStaging`,
  `FuzzValidateRelPath`, `TestCommitRevalidatesPathsFromDisk`,
  `TestAnUploadWritesNothingIntoADataDirectoryNamedLikeAnAlbum`,
  `TestAnUploadIntoAlbumFoldersWhoseNamesStartWithDotsIsIndexedAndRestored`,
  `TestASessionTakesAlbumFoldersWhoseNamesStartWithDotsAndNoDotNamedFile`.)

- **`/api/stats` is guarded in both directions too, and there "read" means the
  console OR `bridge status`.** Unlike `/api/jobs` this payload has a SECOND
  consumer — `cmd/bridge/status.go` decodes it into a `map[string]any` and
  prints ten fields — so an app.js-only sweep reports seven false positives, and
  a missing KEY there is nil, formats to `""`, and silently drops a line from
  `bridge status` (`TestBridgeStatusOnlyReadsRealStatsFields`, by AST: the
  subject is a string literal, which this repo's comment strippers blank). **A
  `bridge status --json` dump does NOT count as a read** — it passes the whole
  decoded map through verbatim, so it would exonerate every field, which is the
  same as having no guard. Four had no reader at all: `tracksUnreadable` (the
  one query in `readStatsDBPart` run for a single field — a SELECT per snapshot
  for nobody, #947's own addition, now the dashboard's alarm row, hidden at zero
  and pointing at the Jobs list built from the same predicate), plus three
  duplicates now GONE rather than exempted — `startedAt` (`uptimeSec` on the
  same payload), `dbBytes` (an `os.Stat` per snapshot for what
  `/api/diagnostics` serves) and `upnpRoutedTracks` (the COUNT is earned,
  `trackSourceCounts` hands it to `/api/sources`; the scalar was
  `sources.routedTotal` one payload over). **No exemption list, on purpose** —
  it is the frictionless way to put a fifth one back, which is the failure the
  jobs guard exists for. `statsResponse` is FLAT, so the recursion question does
  not arise, and that is ASSERTED rather than assumed so a future NON-SCALAR
  field forces the decision — an allowlist of scalar kinds plus `time.Time`,
  not a list of the shapes to reject, because a map or a slice marshals nested
  leaves exactly as a struct does and `reads` counts every PREFIX of a path.
  The JS root is scoped to ONE function: `applyStats`'s
  parameter is `s` and app.js has seven one-argument functions whose parameter
  is `s`, so an unscoped root is a false PASS. (#948)

- **A resumed upload matches a version of the file** (2026-10-09, backlog
  B176). The console matched a stopped session to a new pick by path and
  size, and sent no whole-file digest, so the check in `WriteChunk`
  (`fd.Digest != ""`) never ran. A file retagged in place, same size,
  kept the staged prefix and took the new bytes for the rest. Each
  chunk's `Content-Digest` matched the bytes in that request, the running
  hash was of the splice, and with nothing declared the commit reported
  `committed`. The bridge then serves that file bit-exact. The session
  records, at create, the client's `File.lastModified` in unix
  milliseconds (`modified`) and a fingerprint, `hex(sha256(head))`
  concatenated with `hex(sha256(tail))` over a 64 KiB window at each end
  (`fingerprint`, 128 hex characters). `sessionKey` is path, size,
  modified and fingerprint, and it returns null when any entry lacks a
  positive modified and a 128-character fingerprint, so a session written
  before those fields, or a pick the browser could not identify, starts
  over. The fingerprint is a 128 KiB read. The owner declined an up-front
  whole-file hash (about 82 MB/s in the page, about 13 s per GB): a new
  session declares no `digest`. A client that does declare one still gets
  the completion check (`digest_mismatch`), and chunk `Content-Digest`
  is unchanged. `modified` (`File.lastModified`) is a separate identity
  field `sessionKey` checks, so an mtime change starts a new session on
  its own. The fingerprint covers the head and the tail: a FLAC tag at
  the head, a DSF or WAV tag at the tail, and an M4A `moov` at either
  end. The residual is a change only in the middle, with the size and
  the mtime preserved: that pick resumes, and with no declared digest the
  splice commits. (`TestASameSizeEditDoesNotResume`,
  `TestUploadSHA256MatchesNode`,
  `TestANewSessionReadsOnlyTheFingerprint`,
  `TestCreateKeepsTheResumeIdentity`,
  `TestASplicedUploadWithADeclaredDigestIsNotCommitted`,
  `TestUploadSessionListsTheResumeIdentity`.)

- **The folder browser gives a kept answer again only while every fact it was
  computed from reads the same (`folder_answers.go`)** (2026-12-29, backlog
  B1997). One answer of `GET /api/library/browse` walks the index up to seven
  times, and none was kept: with 22,000 made-up songs on a Raspberry Pi 400 the
  first page of Folders took a second at every visit, two thirds of it for the
  counts behind marks like "Hi-res 3/12". The console now keeps the last 16
  answers, as the bytes it sends, none of them over 1 MiB, and the one asked for
  longest ago makes room. **The question** (`folderQuestion`) is the key: the
  path, first page or not, folders and songs or one of them, both cursors, the
  clamped limit. **The facts** (`folderFacts`) are read at every request, three
  small reads in place of the walks: the catalog's epoch, `LibraryWatermark`,
  `Store.UnmarkedWrites`, the resolved upscale target, the eligibility options
  and, since B2040, the favorites' revision, which its songs' marks come from (an
  answer that lists no song marks none, so `standsOn` leaves the favorites out
  for it). Where one cannot be read the answer is computed as before and not
  kept. **They are read before the computation and again before the keeping**: a
  write that lands while the index is read leaves an answer nobody may be given
  again. The three marks and the favorites' revision only go up, so two equal
  readings mean that nothing this process wrote came between them.
  **`UnmarkedWrites` counts the commits
  the watermark does not tell of**: a row of `folders` added or removed, a
  song's upstream route added (songs and routes are committed apart), and
  `DeleteTrack`'s row, which goes one commit after its journal entry. It moves
  after the commit: before it, a reader in between would keep the old answer
  under the new number. A scan's update of a folder's time and a walk's update
  of a route are no change and move nothing, or no answer could be given again
  while a scan runs. **The decoder verdicts** behind `skipReason` come from the
  tools on the host, which no fact covers, so an answer remembers the verdict of
  each extension in it and a hit asks for them again; `transcode.DecodeCheck`
  reads nothing else of a path. **A shared computation is keyed by the question and
  the facts**, so that a request made after a write never joins one that began
  before it. It belongs to none of its readers: it goes on when the one who
  started it leaves, for a minute at most. An answer with a failed count goes to
  who asked for it and is not kept. **The clock is the net for another process's
  write alone** (a `bridge` command run beside the server): an answer older than
  30 seconds is given once more and computed again behind its reader. It leaves
  the kept answers as it is given, so nobody gets it twice, whatever becomes of
  the refresh. Serve computes the first page at its start and again
  after each full scan (`keepFolderRootReady`), with the page's own question,
  and waits for no scan, nor for the album list's build beside it. The refreshes have a gate of their own at shutdown
  (`WaitForFolderAnswers`), since a wait group alone lets one start beside the
  wait. **Don't write a table its queries read without moving the watermark or
  `Store.UnmarkedWrites`, let anything reach an answer past its question, its
  facts and its decoder verdicts, keep one whose count failed or that a write
  overtook, or share a computation by its question alone.**
  (`TestAKeptFolderAnswerIsTheComputedOneByteForByte`,
  `TestEveryWriteShowsInTheVeryNextFolderAnswer`,
  `TestAHeartCostsNoPageOfFoldersItsAnswer`,
  `TestAFolderAnswerOvertakenByAWriteIsNotKept`,
  `TestARequestAfterAWriteDoesNotJoinTheComputationBeforeIt`,
  `TestAFolderAnswerWithAFailedPartIsNotKept`,
  `TestAnOldFolderAnswerIsGivenOnceAndRefreshedOnce`,
  `TestTheDecoderCheckReadsTheExtensionAlone`,
  `TestUnmarkedWritesMovesWithWhatTheWatermarkDoesNotSee`, and
  `TestEveryWriterOfTheFolderBrowsersTablesIsKnown`, which fails on a new writer
  of `folders`, `track_variants` or `upnp_track_routing` until it is entered
  there with what makes a reader see it.)
- **…and a card says when its next sweep is due only while its gate is
  open** (2026-09-29, backlog B156). Every sweeper loop runs on every
  bridge whatever its gate says (#781), and `runSweepLoop` arms the next
  pass from the interval alone, so with the features at their defaults the
  analysis, fingerprint and CarPlay cards read "off" beside "Next sweep:
  in 5h", and the smart mixes card, switched off, "Next run: in 23h" (seen
  in a browser on a real serve), each for a pass its gate refuses:
  `runSweepLoop`'s own dormant branch clears the time for that reason.
  `nextSweepWhileOpen` (handlers_jobs.go) leaves a gated card's
  `nextDueAt` out while the card's own gate is closed, read once for the
  snapshot (the analysis, fingerprint and CarPlay `active`, the smart
  mixes' switch), in `/api/jobs` and in the SSE `analysis` frame, which
  paints the same analysis line; the console renders the absence as "—".
  **The gate, never the switch**: a card switched on over a missing tool
  is closed too, since its next pass runs only if the tool is back by
  then, and it turns active, time and all, within a minute of that. The
  recorder keeps the time; only the payload leaves it out. **A card added
  with a next-run field is classified, or the build fails**:
  `TestEveryNextRunOnTheJobsCardsIsClassified` walks the snapshot type for
  every `next*` field and requires `nextSweepPaths` to say whether a closed
  gate withholds it (the scanner's, the backups' and the duplicates' are
  ungated, each with its reason).
  `TestAJobsCardSendsItsNextSweepOnlyWhileItsGateIsOpen` moves each switch
  apart from its gate, and `TestTheJobsCardsSayNoNextSweepWhileTheirGateIsClosed`
  runs the shipped renderJobCards and applyAnalysisStats under node over
  the payloads served.

- **A tray redraws the page only through its spec's `onSaved`, and a page
  redraws only for a switch it draws from** (2026-09-28, CodeRabbit on
  #1068). A feature tray saves one switch and repaints nothing else, so
  after the CarPlay kind's tray said "Saved." the row beside it still said
  "switched off" over a disabled button until the next render.
  `saveTrayField` calls `onSaved(field)` once for a save the server
  answered `live` (with a reason or without), after the snapshot, the
  status line and every other tray have the new value, and outside the
  `try`, so a callback that throws cannot turn a save that landed into
  "Save failed". Never for `restart` or `unchanged`: nothing on the page
  moved, and a redraw that took the tray would take the restart
  instruction in it with it. The variant panel's trays call its own
  redraw (the bullet on the panel's in-place redraw, below): the CarPlay
  kind's tray for its one switch, and the panel-wide tray for
  `upscaleEnabled`, and for `optimizeEnabled` once generation is on:
  while it is off nothing the panel draws depends on the CarPlay switch,
  so a redraw for it would fetch and repaint the same panel for nothing,
  the reason Generate does not redraw either. **Don't make a tray redraw
  by itself, or a page redraw for every field.**
  `TestATrayCallsOnSavedOnlyAfterASaveTheServerAppliedLive` runs the
  shipped `buildFeatureTray` and save under node, and
  `TestAVariantTraySaveRedrawsThePanelWhereTheSwitchChangesIt` the shipped
  panel on the summaries the album detail serves.

- **A full scan that changed nothing keeps the catalog, one that changed
  something builds the next at its end, and once a catalog stands the album
  covers' missing 500 px copies are made one by one** (2026-12-30, backlog
  B1997). A bridge scans at its start and every six hours, and the end of
  each full scan moved the epoch, so the first reader after it waited for
  the whole fold, 4.7 s over 22,000 songs on a Raspberry Pi 400, also where
  the scan had found nothing. A cover nobody had looked at took 272 ms
  there: its 500 px copy was made at the first look, one at a time. **The
  keep** (`standingCatalog`): each catalog carries the store's
  `LibraryWatermark` as read before its build. Where only the epoch moved,
  the mark is read again, and two equal marks mean that no write that moves
  it landed in between: the catalog is stored again under the new epoch, by
  compare-and-swap, so that a build that ended meanwhile wins, and given out
  whatever its age. Read after the fold, the mark would hold the stamp of a
  song the fold had not seen, and the next idle scan would keep a catalog
  without it. Equality and nothing weaker, because a tombstone that is
  cleared or pruned can lower the mark. `builtAt` stays what it was, so the
  refresh after `catalogCacheTTL` still comes: it finds the one thing the
  catalog reads that moves no mark, which upstream server a song comes from.
  A catalog of a later epoch than the one a reader has read was kept or
  built meanwhile and stands as it is: stored again under the earlier one it
  would look out of date to the next warm, which would then build a library
  that has not changed.
  A mark that cannot be read keeps nothing. A delete's retired rows and the
  console's folder scans go by the same question, since what they change
  moves the mark. The mark is read on the reader's own context: one who left
  starts no build and is no fault in the log. **The build ahead**
  (`LibraryScanned`, `KeepCatalogWarm`): the end of a full scan moves the
  epoch and leaves one request at most, and a goroutine beside that loop
  builds through the single flight every reader joins. Beside it, because a
  scan that ends during a build has to move the epoch then, or that build,
  of the library before the scan, is stored as current. A build that was
  overtaken is made again, three in all. A stop waits for the one under way,
  which reads the store, and starts no other. Only a full scan asks: an
  upload moves the epoch once for each folder, and there laziness stays the
  debounce. **The covers** (`RunCoversAhead`): after each warm a worker of
  its own goes over the albums as the Albums page shows them first, and
  makes each missing copy as a request does, the key by `artworkKey` and the
  copy by `resolveArtworkTier` at the page's 500 px, so it is the same file
  under the same single flight. A copy filed under a version tag in place of
  its key would be an orphan to the clean-up. Each key is taken once a pass.
  `manifest.EnsureThumb` says who wrote a copy; `resolveArtworkTier` is also
  content with a small original and with a copy that was there. After a copy
  it wrote the pass rests for as long as that copy took, so that it takes
  about half of one processor and a person waits for one cover at most. A
  new request ends the pass after the cover in hand, and the next one begins
  at the newest albums. It makes none without an artwork and a thumbnail
  path, none while `artwork.cacheMaxBytes` is set, where such copies would
  push out the ones people have looked at, and none while the disk the
  copies go to, which need not be the data folder's, has less room than the
  automatic CarPlay copies leave free on theirs (`EffectiveMinFreeBytes`; the
  bridge has no floor of its own for that disk), a probe that fails counting
  as no room. That disk is asked through the nearest folder that exists
  above the copies' own: `artwork/` can be a link to another disk. **Don't read the store's
  watermark after the fold, compare it by anything but equality, move
  `builtAt` with a catalog that is kept, store one of a later epoch again
  under an earlier one, build ahead for anything but a full scan, make a cover
  ahead in any way but a request's, twice in a pass or without the rest after
  it, or make one under a size cap or where the disk the copies go to has
  little room.**
  `TestAFullScanThatChangedNothingKeepsTheCatalog`,
  `TestAFullScanThatChangedASongMakesANewCatalog`,
  `TestAWatermarkThatCannotBeReadKeepsNoCatalog`,
  `TestAnOldCatalogAfterAnIdleScanIsServedAndRefreshedBehind`,
  `TestACatalogOfALaterEpochStandsAsItIs`,
  `TestASongWrittenDuringABuildIsInTheNextCatalog`,
  `TestABuildThatEndsWhileACatalogIsKeptWins`,
  `TestAReaderWhoLeftStartsNoCatalogBuild` and
  `TestAReaderWhoLeftIsNoFaultInTheLog` pin the keep;
  `TestAFullScanWarmsTheCatalogWithNobodyAsking`,
  `TestAnIdleScansWarmBuildsOnlyForAnOldCatalog`,
  `TestTwoQuickScansCostAtMostTwoBuilds`,
  `TestAScanThatEndsDuringTheStartsBuildIsWarmedToo`,
  `TestAReaderDuringTheWarmJoinsItsBuild`,
  `TestAStopDuringAWarmWaitsForItsBuildAndStartsNone`,
  `TestABuildThatFailsAfterTheStopIsNotLogged`,
  `TestAWarmThatIsAlwaysOvertakenGivesUp` and
  `TestOnlyAFullScanAsksForAWarm` the build ahead;
  `TestAPassMakesTheMissingCopiesOnceInThePagesOrder`,
  `TestAPassRestsForAsLongAsEachCopyTook`,
  `TestAPassCountsAndRestsOnlyForItsOwnCopies`,
  `TestACopyARequestsFlightWroteIsNotThePasss`,
  `TestARequestForTheCoverInHandWaitsForItAndGetsIt`,
  `TestAVersionTagAndItsKeyMakeOneCopyTheCleanUpKeeps`,
  `TestATagTheStoreCannotResolveIsPassedOver`,
  `TestANewAlbumsCoverIsNextAfterTheOneInHand`,
  `TestNoCopyIsMadeAheadWhereNoneMayBe`,
  `TestAStopEndsThePassBetweenTwoCovers`,
  `TestAStopDuringTheLookAtTheDiskMakesNoCopy`, `TestAStopEndsTheRest` and
  `TestCoversAreMadeInTheSizeTheAlbumsPageAsksFor` the covers.

- **The redacted log export and the bug-report bundle keep a `dac` attribute's USB IDs alone: `redactLogLine`'s first rule (`dacTextRe`, `dacJSONRe`) takes a quoted `dac` value as slog's text handler writes it (`dac="vvvv:pppp …"`) and as its JSON handler does (`"dac":"vvvv:pppp …"`), with any spacing around the key and the `=` or the `:`, reads it whole to its own closing quote, escapes included, and keeps `vvvv:pppp`; an unquoted `dac=vvvv:pppp`, and a quoted value that does not begin with the IDs, stay as they are; the bundle's header and the Diagnostics page's text for the redacted export say so** (2026-11-14, B882L; the player's labels are `player.md`'s). Both handlers escape a quote and a backslash in a value, and a product string may hold either (`dacprofile`'s `checkProduct`), so a rule that stopped at the next quote would leave the rest of the product string behind; and the rule runs before `quotedPathRe`, which reads a quoted path to the next quote whatever escapes it, so inside a product string that holds one it would end the value's escaping early. The export without redaction gives the lines as written; the bundle is redacted whatever is asked (B1830). **Don't run another rule before it, read the value to the next quote, take a backslash for anything but an escape, or redact the export the operator asked for unredacted.** `TestTheRedactedExportDropsADACsProductString`, `TestTheBundleDropsADACsProductString`, `TestTheUnredactedExportKeepsADACsProductString`, `TestTheDACRuleReadsTheWholeQuotedValue`, `TestADACLineFixtureIsWhatTheHandlersWrite` and `TestTheBundleAndTheConsoleSayWhatTheRedactionDrops` pin it.

- **A song's actions are in one menu, `songmenu.js`'s one `<dialog>` on the
  body, which the "⋯" at the end of a row opens through its list's one listener;
  a page names songs by their paths, and the bridge takes their words from its
  own library (`librarySongs`); and what a press did is said in one line above
  the bar, an add to the bridge's queue once its operation's record is `done`**
  (2026-12-31, backlog B2040; what a save does to the stored documents is
  `wire.md`'s). A row had "Download", and "Add" beside it only while the bridge's
  player was chosen, which worked and said nothing, so it looked dead.
  **The row** keeps its nine cells, the button in the place of the download
  cell: a plain `<button>` with a character and no listener of its own, since a
  list can hold tens of thousands of rows. Its place among its list's buttons
  says which song it is. A favorite's heart stands in the title's cell
  (`.track-name`) beside the button that plays the song, and is no part of that
  button or of its name. Up to 640px the number, the title, the duration and the
  button are named to their places on the first line: left to the grid's flow,
  what comes after the facts in the row falls under them. The format and the
  file's size share a line there, by the grid's dense flow, since the variant
  marks stand between the two in the row.
  **A song the search found** has the same button. It stands beside the link to
  the song's album (`.row-song`) and never inside it, where a press of it would
  open the album too. The search's answer says of such a song all that a list's
  row says (`searchedTracks`), through the lists' own `hydrateTracks` and joined
  by the exact path: `hydrateTracks` leaves out a song the library serves no row
  of, such as a duplicate it has set aside. That song keeps its place and what the
  index says of it, and has no button. So there can be fewer buttons than hits,
  and the page keeps with each one the hit it was made for: by its place among
  them the last button would save another song.
  **The dialog** is the browser's own, so it has no place in player.css's z-index
  ledger, and it holds the focus, closes on Escape and gives the focus back. It
  stands beside what a view draws again, so a redraw of its page (a variant
  job's, an output's switch) leaves it open, and a change of the address closes
  it. A button that such a redraw took out of the page counts where it last was
  (`at.spot`), so a taller page of the menu, or a smaller window, still moves the
  menu inside the window. While a request of it is out a press of any of its items
  does nothing.
  **An album's "Add to playlist…"** stands after its heart and opens the menu at
  its page of playlists, with no "Back", since nothing is behind it. It adds the
  songs the page shows, which the panel tells the page at each list it draws
  (`showing`): with one of the album's sources chosen, that source's alone, where
  Play, Shuffle and Add to queue take the edition whole. On a wide screen the menu
  opens under the button, as high as the room there and 240px at the least, and
  scrolls: with many playlists it had moved up over Play and Shuffle.
  **The message** is one live region (`.player-say`), made as the player boots,
  since such a region says only what is written into it once it stands. It is
  not the bar's `.np-notice`, which does not go away by itself and hides the
  artist on a phone. An add to the bridge's queue is said from the operation's
  record (`env.added`), with the number it counts, and only where nothing was
  left out: what was left out, refused or broken off keeps the bar's own words,
  and the menu closes over none of them. Under an open dialog the page is inert,
  this line with it, so what is said meanwhile waits and is said as that dialog
  closes: of several an error before a success, otherwise the latest. An answer
  closes the opening it was pressed in and no other, since the menu can be open
  again by then, for another song. A name the bridge refuses is said beside its
  field while that opening stands, and on the line once it is closed.
  **The marks** (`heartMarks`) are read again only after a change of the
  favorites, and stand on every row of the player's answers. A page that cannot
  read them leaves them out. What a save changed the page marks itself, from the bridge's answer:
  `paintHearts` goes by the mark a row has and not by its track's flag, which two
  lists can share, an edition's drawn again among them, so that the second would
  stay without its heart. The page finds a song's rows by `songKey`, its twin of
  `manifest.SongKey`, which lowers each letter by itself: of a whole string
  JavaScript writes a capital sigma at a word's end as the final "ς", where Go
  and the app write "σ". One table is asked of both
  (`internal/manifest/testdata/song-key-cases.json`).
  **A song that plays from another bridge or a media server** is taken like any
  other, since `GET /v1/manifest` gives it to phones under the same path.
  **A song whose path has a backslash in it**, which Linux and macOS allow, is not
  saved: a phone's PUT writes each one as a slash, so after a phone's next save the
  entry would name another song or none. Among others it is left out and counted
  apart (`backslash`), since the words for a song that is gone are untrue of it,
  and alone it is refused, 400 `backslash_in_name`, with what to do. Taking a heart
  off such a path works as for any other.
  **On a demo bridge** the three saves are refused before their bodies are read,
  and the page shows neither playlists nor hearts to press.
  **Don't send a playlist's list back, or a heart as "the other one"; give a row
  a tenth cell, a listener or an icon for the menu, or hide its button at any
  width; put a search hit's button inside its link, or take its song from the
  button's place; put the dialog in what a view draws again, leave it open on
  another address, or let an answer close a menu opened since; say a success for
  a request that failed or was not answered, or in the bar's own notice; mark a
  song but by `Hearts()`, or fail a page whose favorites cannot be read; or let a
  demo bridge save.**
  `TestASongsMenuOffersWhatTheOutputPlays`,
  `TestALongListHasOneMenuAndOneListener`,
  `TestAHeartIsGivenAndTakenFromASongsMenu`,
  `TestANewPlaylistIsNamedAndATakenNameOffered`,
  `TestTheMenuClosesWithItsPage`,
  `TestASavesAnswerFindsThePageAsItIsThen`,
  `TestAnAnswerClosesOnlyTheMenuItWasPressedIn`,
  `TestWhatComesUnderAnOpenMenuIsSaidAsItCloses`,
  `TestANameRefusedOnceItsMenuIsClosedIsSaidOnTheLine`,
  `TestTheMenuStandsBesideItsButtonInsideTheWindow`,
  `TestAMenuLeftOpenKeepsItsButtonsPlace`,
  `TestASongTheSearchFindsHasTheSameMenu`,
  `TestAFoundSongsRowHoldsItsMenuBesideItsLink`,
  `TestWhatAnAddToAPlaylistSays`, `TestAnAlbumsHeartIsItsOwn`,
  `TestAnAlbumsButtonOpensItsPlaylistsAtOnce`,
  `TestWhatIsAddedIsTheEditionShown`, `TestWhatIsAddedIsTheSourceShown`,
  `TestASongsKeyIsTheBridgesOnThePageToo`,
  `TestAHeartIsOnEverySpellingOfItsSong`,
  `TestAnAddToAQueueSaysWhatWentIn`,
  `TestTheMessageStandsForSixSecondsAnErrorUntilDismissed`,
  `TestADemoBridgesMenuSavesNothing` and
  `TestARowsMenuStandsOnItsFirstLineOnAPhone` pin the page;
  `TestEachPlaylistSaveRefusalHasItsWord`,
  `TestASongAPhoneWouldRenameIsNotSaved`,
  `TestAHeartOnASongAPhoneWouldRenameComesOff`,
  `TestEachFavoriteRefusalHasItsWord`,
  `TestADemoBridgeSavesNothing`, `TestARoutedSongGoesWhereAPhoneFindsIt`,
  `TestASongTheSearchFoundIsARowLikeAnyOther`,
  `TestASearchWhoseRowsCannotBeReadKeepsItsHits`,
  `TestAHeartShowsOnEveryListOfThePlayer`,
  `TestTheMarksReadStandUntilTheFavoritesChange` and
  `TestFavoritesThatCannotBeReadMarkNothing` the routes and the marks.

- **Below 1024px, a rail child that is not inside `.sidebar-drawer` is in
  the TOP BAR.** `header.sidebar` is a flex ROW there, and the space meter
  was added as a plain rail child: on a public bridge with uploads enabled
  the bar at 375px held "42 GB free", the live dot, the theme pill and
  Sign out beside the 44px hamburger, so the head shrank to 57px, the mark
  sat under the button and the library name rendered at 0px of its 70.
  The meter's gate is `upload.enabled || upload.minFreeBytes > 0`, NOT the
  deployment mode — which is why the demo tenant, same binary, looked
  fine. The nav, the meter and the foot block now share one wrapper that
  the breakpoint hides and reveals; it is `display: contents` on the
  desktop rail, so that column is unchanged (measured identical against a
  main build), and `TestEverythingBelowTheBrandIsInTheDrawer` pins the
  header to exactly two element children — put a new rail element inside
  the wrapper unless it has a case for the bar. The live dot stays in the
  bar as a SECOND `.conn-badge` inside the brand — dot-only there, hidden
  on the desktop rail — because the foot's `#conn-status` is inside the
  hidden drawer and its `aria-live` region would announce nothing on a
  phone; `applyConnState` updates every `.conn-badge`, so each viewport
  shows exactly one live region. (The first form was a `:has()`-coloured
  pseudo-element; CodeRabbit caught the silent live region.) Verified in a
  browser at 375 / 430 / 1280, dark and light, with and without the
  meter; the Go suite sees only the containment. (#934)
