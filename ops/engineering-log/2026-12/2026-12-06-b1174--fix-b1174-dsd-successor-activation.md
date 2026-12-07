## 2026-12-06 — B1174: a DSD successor's first activation, an adopted pause's due instant, a release's source and origin

Branch `fix/b1174-dsd-successor-activation`, from main a67c1714 (B1197's DAC catalog row over c7da3aa1,
the reading the work was planned on; it touches no playback, engine or sink file, and every ordering
below was checked again from it). B1186's change (#1635) is not in it. Commits: 4489ea21 the rows alone,
red at a67c1714; 2bb8c723 the first activation; d1e913d8 the adopted PCM sink's due instant; 939db542
the installation's release; 6e2da6fc output dsd-test's release origin; 5a6cc8ab qualificationVersion 61;
7fe1f0f9 the engine's source rows and one preamble for the new rows; 38279c9b a budget move in
`output.md`; 5ad68995 the Resume's two guards made one; the records commit last. These are the items
B782's entry left undone ("Not done, and why", over cb72587d): C4, the first native activation's
ownership, the reachable release before `installed`, and the harness's release origin.

### What a67c1714 did

Measured with the rows of 4489ea21 over a67c1714's production files (Linux amd64, Go 1.27.3, the
native-integration overlay, `-race -count=1 -v`), each predicted in writing before the run:

- A native or DoP successor (DSD64, a positive 400 ms prefill, the production policy over the fixture
  DAC: native under `native`; under `dop` a stereo `S32_LE` carrier of 24 significant bits, a playback
  path with no gain stage whose table and controls read, so the gain reads unity, and a user's DoP
  confirmation on the unit's firmware) had its open held while a Pause holding no device came, was
  adopted paused, and held at its activation check (`Seams.Activating`, the policy read, nothing decided),
  where the test read under the session's lock that its output was current. A set the DAC's choice alone
  changed (`convert`: a re-plan; a DSD64 cap: kept) was published and its reconciliation held; a Play was
  issued. The Play's Resume reached that current output and called `ActivatePaused`: "successor activated
  before policy decision: occurrence 2, transport native-dsd DSD_U32_BE, committed true, bytes on that open
  141120, silence included" (DoP: `S32_LE`, 282,240 bytes), the writer settled with the DAC held: the
  prefill's first 200 ms, the hardware buffer, silence only, on the old node while the decision that may
  refuse it was held. The edge was still the PCM predecessor's (`rememberEdge` runs after the activation
  returns). All four adopted rows (native, DoP, kept and re-planned) failed so.
- Aligned instead (the session paused when the open was adopted, the alignment's Pause answer held at the
  sink-answer gate, a Play then completing with the slot empty, then the answer let go), the producer's
  alignment resumed the inert sink, `nativeStream.Resume`, which is `ActivatePaused`, before its settlement
  and its activation check: the same bytes before the check was reached, in the three aligned rows.
- A PCM successor after PCM (48 kHz, then DSD64 converted at 176.4 kHz), its open held, a Pause at 0
  holding no device (the configured minute), the alignment at 5 s, the device's, the backend's and the
  owner's clocks moved together: "adopted node still open at original pause deadline 1m0s". A diagnostic
  row on the same tree went on: at 62 s the owner read the release unconfirmed, the node still open; at
  65 s the sink let the node go and its one release was confirmed late. With a Play and a later Pause at
  10 s while the alignment's answer was held, the node closed at 65 s, before that pause's 70 s.
- A native successor adopted into a pause released its own node 30 s after its alignment, and the owner
  confirmed that release, while its installation was held before `CurrentOccurrence`; once installed (a
  change of class), the owner had cleared the release and armed a fresh 32 s deadline: "installation lost
  the adopted sink's confirmed release: paused, 1 owner deadlines at 32 s". The engine's rows (7fe1f0f9)
  fail the same way at a67c1714's engine: a release of the installed occurrence's own sink, after the
  Pause and during its reply, read "device released false, unconfirmed true" past the deadline.
- output dsd-test's events decorator took no origin, so the reporter's dispatch fell back to the session's
  release: "lifecycle release lost its Pause origin: events taking it true, delivered [{s:7 origin:0
  source:0} {s:7 origin:0 source:0}]; want [{s:7 origin:3 source:11} {s:7 origin:5 source:0}]". The
  events that take no origin got their one `DeviceReleased` each, then and now.

Green on a67c1714, as predicted: a change of class keeps its own interval from its alignment, installation
delayed 5 s, PCM at the minute: PCM to native closes at 35 s, the owner's deadline 37 s from the Pause;
native to PCM at 65 s, the owner 67 s, each release naming its Pause. And `TestDeviceReleasedBeforePauseReply`,
whose pending row read the second Pause's origin after a count the fake records before the hook stores it.

### The fixes

The first activation (2bb8c723, 5ad68995). A DSD successor's adoption arms its output's decision
(`output.decided`), closed when `activateOutput` returns, which grants the first activation
(`output.granted`) once the permission and the policy checks pass, then reads the pause again in each step
it grants: paused, the sink keeps its pause; playing, a sink left paused (by its alignment, or a session's
pause before the decision) is activated with `ActivatePaused`, else `Activate`; and the edge is remembered
only then. While the decision is to come, a Resume plays the session on and calls no sink (the decision
reads the session unpaused and activates), and so does one after a decision that refused the sink, or
none (the alignment-error branch, which arms nothing): one condition. A Pause waits for the decision,
unlocked (`awaitDecision`), its context, the session's end and the engine's taking its release ending
the wait, then reads the session again. The alignment adopts a paused DSD sink as it is and never resumes
it. `errUnjudged` still goes to `awaitReplan`, which detaches and closes the output before its bounded
wait, and a taken non-leading successor to `unadopt`; no sink call is made under the session's lock.

The first design had the Resume wait for the decision and then activate. It failed the kept rows 3 times
in 80 under `-race`: "write: cancelled (context canceled)" on the Resume's prefill. The producer, its
decision made with the session still paused, installed the sink inert and went on to the short track's
content and its drain, whose `Finish` interrupts the writer and so cancels the activation's prefill under
way, which ends the sink. The producer's own decision activates now, before it writes or drains.

The due instant (d1e913d8). `alsapcm.Sink.PauseFor(left)` pauses with the release due `left` from now, at
once where it is not positive, and on a sink paused already moves its due instant to `left` from now. The
alignment passes what is left of the pause's due instant (`relDue`, on the backend's clock) where PCM
follows PCM (`currentNative` false: the owner keeps the pause's deadline), and adopts only the pause it
aligned for, by its sequence, aligning again for a later one; a change of class keeps the sink's own
interval, as the owner's deadline is re-armed at its installation. The close-failure fence is the sink's
release as it was.

The installation's release (939db542). The owner keeps the occurrence whose sink a confirmed release names
(`relSource`, from `DeviceReleasedFrom`'s source, carried on the Pause's call while its answer is pending
and committed with it), and an installation of that occurrence leaves the release standing; a release of
no sink, or of another, re-arms as before.

The origin (6e2da6fc). `lifecycleEvents.DeviceReleasedFrom` passes each release on with its origin and
source, unchanged, to events that take them, and as `DeviceReleased` to those that do not. The harness's
`released` action is still `NoteReleased`'s.

### Rows and timings on the fixes

The seven activation rows (native and DoP, adopted, kept and re-planned; native aligned, kept and
re-planned; DoP aligned and kept): nothing on the old open, silence included, its edge the PCM's, the
Play's resume answered at the current output, the decision held through the writer's settled wait; kept,
one activation, the old occurrence installed and heard once, two opens; re-planned, the old node closed
unwritten, the fresh occurrence played at 176.4 kHz. The adopted PCM node open at 59.9 s and closed at
60 s, one release confirmed through the owner's 62 s, a Play then playing to the queue's end; with the
later pause, open at 69.9 s, closed at 70 s, its release naming that Pause. The transport-change rows as
on a67c1714. The installation's release kept, no deadline armed, one release. The engine's four source
rows: the own sink's release kept, after the Pause and during its reply; none, or another sink's,
unconfirmed past the deadline.

`TestDeviceReleasedBeforePauseReply` reads the second Pause's origin once its hook has stored it (a
channel the hook closes, under the watchdog) and requires two distinct nonzero origins before any release
is delivered; the second Pause's own release alone confirms it, as before.

`TestNativeIntegrationDoPBackendLifecycle` (cmd/bridge, the overlay) passed on a67c1714's production files
and on the fix, its `-v` output the same; its `released` action is `NoteReleased`'s on both, the
decorator recording nothing of a release.

### Controls

Each predicted in writing before it ran, in a fresh `git archive` copy of the head, one inverse each,
the final tests kept and the overlay regenerated in the copy, run `-race -count=1 -v`; then the copy's
fixed file restored and the same cases run green, none skipped, none raced.

On 7fe1f0f9: the alignment resuming a paused DSD sink again turned the three aligned rows red, "successor
activated before policy decision" (141,120 bytes native, 282,240 DoP), the adopted rows green; the
`PauseFor` branch disabled turned both adoption rows red (open at 60 s; closed at 65 s, short of 70 s), the
transport-change rows green; the class test dropped (`!s.currentNative` made true) turned `native_to_pcm`
red alone (closed at 30 s, short of 65 s); the due instant's move on a paused sink removed turned the later
pause's row red alone (closed at 60 s); the installation's source test removed turned
`release_before_current_occurrence` and the engine's two own-sink rows red; the source not committed with
the Pause's answer turned the during-the-reply row red alone; the decorator's `DeviceReleasedFrom` removed
turned `TestLifecycleEventsReleaseOrigin` red. Unpredicted: the Resume's pending-decision branch removed
stayed green, its second check (a DSD sink with no grant) answering the same way; 5ad68995 made the two
one condition. Two mutations did not build (a sequence left unread, an import left unused) and were
rewritten.

All ten again on 5ad68995: the Resume's condition removed turned the four adopted rows red, the Play's
resume calling `ActivatePaused` (141,120 and 282,240 bytes), the aligned rows green; the sequence check
removed (the later pause adopted on the first one's interval) turned the later pause's row red alone,
"adopted node open false short of its pause's due instant 1m10s" (closed at 60 s); the count-only wait put
back, with the second Pause's hook held before its store, turned the during-the-reply origin row red,
"pause origins 3 then 0; want two, distinct and nonzero, before any release", the after-the-pause row
green; the seven others as on 7fe1f0f9. Every restored copy passed its cases.

### Qualification

`qualificationVersion` 61 (5a6cc8ab): the guarded `playback/native.go`, the `alsapcm` sink and its writer,
and `cmd/bridge/output_dsdtest_backend.go` and its test file changed. The runbook's five pins move to 61
and its paragraph says what the version covers. No byte a DAC is given once a sink activates changes: the
DSD payloads, DoP's marker phase, the packing, the prefill and tail lengths, the retained bits and the
position accounting are as they were; what changes is when a successor's first prefill is written (after
its decision) and when a paused PCM sink lets its node go. `LegacyVersion` stays 35.

### Records and budgets

`output.md`'s B782 bullet says the first activation's rule, the due instant PCM after PCM and the kept
release, and its Don't sentence two more; its History long form says the rest (its claim, origin and
scope paragraphs, and a paragraph of its own). The file stood at 99,894 bytes: 38279c9b moves the ALSA
device-string entry's long form to `ops/History-rules-output.md` (`move_entry.py --line 42`,
`verify_moves.py` PASS, 2,705 bytes). Added Go lines by `git diff --numstat a67c1714...HEAD`: production
153 of 180; tests 347 of 320, 27 over: the engine's four source rows (44 lines) pin the source carried
through a Pause's pending answer, which no integration row reaches.

### What stays open

A Pause's wait for a pending decision is reached by no row: none pauses in the moment between the
decision's read of the pause and its activation. The DSD sink's `Finish` still interrupts a prefill under
way: where the session plays the decision activates before the producer writes or drains, but a sink
installed paused is activated by the Resume that ends the pause, which can still meet the producer's
drain of a short track, as on a67c1714.

### 2026-12-07: what 9296b469 did

From 9296b469 (main still a67c1714 beneath it). Commits: ab9a26be the rows alone, red at 9296b469;
91e73aa2 the open gate armed before `early` frees the DAC; e725689b `pause_during_decision`'s grant once
the prefill waits, and the rig's cleanup frees the DAC; 45ca4bc9 a release of an earlier occurrence's sink
confirms nothing; 036b3ac3 an adopted PCM sink's due instant in its own clock; 48e66100 a sink aligned for
a later pause takes that pause's interval; 1d3e7a4b the decision's hand-off in its last check and a
Resume's reopen; d6576140 a Stop while a Resume waits; 5b54da9e the crossing rows' order; the records
commit last, and the gate's record after it.

Each first red was predicted in writing before it ran (Linux amd64, Go 1.27.3, the overlay regenerated,
`-v -race -count=1`, the rows of ab9a26be over 9296b469's production files):

- `native_to_pcm_opener_order` (the PCM successor let reach its opener before the case arms its gate):
  "PCM successor reached opener before gate was armed", `opener:pcm` recorded before `armed:open`. With
  `early` the rig freed the DAC before Play and armed the gate afterwards; the unforced row won the race.
- `TestDeviceReleasedBeforePauseReply/install_during_pause_reply/{other_source,zero_source}`: "Pause
  reply credited an earlier release to the installed sink: origin 3, paused, released true, unconfirmed
  false past 32 s"; `late_A/{pending,paused}`: "late A release confirmed B", the same values;
  `own_source` (b's own release before its installation) passed.
- `pcm_alignment_delayed_in_writer/first_arm` (the writer's STATUS parked 3 s as it takes the arm):
  "queued PCM alignment extended the pause deadline: open at 1m0s, closed by 1m3s"; `rearm` (the later
  pause's arm queued 3 s behind the paused writer's parked poll): open at 1m10s, closed by 1m13s;
  `before_dispatch` (the sink call held 3 s at its entry): open at 1m0s, closed by 1m3s.
- `class_change_later_pause/pcm_to_native`: "successor released on the cancelled pause: closed by 35s,
  its pause's due 40s"; `native_expiry_in_progress` (the native writer parked once it has read the first
  pause's instant, the later pause's alignment in, then 35.5 s): closed by 36s, due 40s;
  `native_to_pcm`: closed by 1m5s, due 1m10s; one owner deadline each, at 32 s and 62 s. Without the
  later pause the rows closed at 35 s and 65 s, as before.
- `play_at_paused_install/{native,dop}` (the installation held after the decision's last check, then a
  Play): "Play succeeded with the installed successor still paused: continued true, session paused
  false, sink paused true, committed false, bytes on that open 0".
- `play_after_pending_release/available` and `close_crosses_play/available`: "released successor
  answered continued: <nil>"; `/busy`: "busy reopen answered Play successfully: <nil>, playing".
- `installed_paused_short_track_prefill/{native,dop}` (Finish held at its entry until the Play's prefill
  waits on the DAC): "short-track Finish interrupted first prefill: the Play ... device_error ... write:
  cancelled (context canceled)". Both `_finish_first` orders and `pause_during_decision` passed.

Exactly those 15 subtests failed, 72 passed, no data race; the engine's four rows failed and 12 passed.
Nothing went unreproduced.

### 2026-12-07: the fixes

The rig (91e73aa2): with `early`, `start` arms the gate a successor's open is held at (`atOpen`) before
it frees the DAC, and reads the occurrence heard under the session's lock as Play returns (`first`),
which `pausedAtOpen` and the owner's barrier use.

The owner (45ca4bc9) keeps the occurrence `CurrentOccurrence` named last (`holder`). A native or
class-changing installation drops a release a pending Pause carries for another sink or for none, and
a release naming the sink of an occurrence installed before it (IDs grow in play order) confirms
nothing, the Pause's answer pending or the session paused. The installed sink's own early release
stands; a release naming no sink, a legacy peer's, a Pause's origin and a same-class installation are
as they were.

The due instant (036b3ac3): `alsapcm.Sink.PauseFor` turns what is left into an instant of the sink's
clock as the command is sent, which the writer sets whenever it takes the command, through a running
stream's measurement or on a sink paused already, releasing at its next step where it has passed; the
alignment reads what is left as its command is sent, past any wait before the sink call.

The later pause (48e66100): the session keeps the instant it paused (`pausedAt`); a sink aligned again
for a later pause takes that pause's instant and its own class's interval, a PCM sink after native the
PCM interval and a paused DSD sink re-anchored (`DSDSink.PauseFor`); nothing resumes, prefills or moves
a generation, and the native writer lets go of a release it decided on the instant before.

The hand-off (1d3e7a4b): the decision's last read of the pause and its hand-off are one step under the
session's lock, so a Resume after it activates a sink installed paused. A Resume that meets a decision
to come whose sink's pause release has begun (`DSDPosition.Releasing`, set as the writer decides to let
the device go, until a reopen) waits for the decision, then reopens the sink itself and answers
reopened, or the busy refusal with the session paused, never through the producer's `openFailed`; one
that meets it otherwise still plays the session on. `DSDSink.Finish` interrupts an idle wait alone, so
an activation's prefill runs on while it waits.

Two rows' first versions were wrong, not the code. `pause_during_decision` granted 250 ms as the
decision was let go, which the paused sink's polls could use up before the prefill began; on the first
run after 45ca4bc9 it waited to the watchdog and the cleanup waited on the Pause behind it. It grants
once the prefill waits on the DAC, and `openAll` frees the DAC before joining (e725689b). The Stop row's
first version called Stop on the test's goroutine, which waits for the release behind the decision the
row still held, to the 400 s timeout; it stops on a rig goroutine (d6576140). The crossing rows then make
the decision and hold the Resume at its sink call before the close ends (5b54da9e), so the answer read
while a close is under way is pinned.

### 2026-12-07: rows and timings

Opener rows: both pass, twenty runs each under `-race`. Engine: the own sink's release kept through b's
installation, every other source unconfirmed past 32 s. Due instants: open at 59.9 s and 69.9 s, closed
at 60 s and 70 s with the alignment's arm held 3 s in the writer or before the sink call; the class
changes open short of 40 s and 70 s and closed there, the parked writer's release on 5 s let go.
`play_at_paused_install`: the Play's Resume activates the sink, one activation, the queue's end. The
release rows: `ResumeReopened` with `NoteReopened` on the successor, three opens, or the busy refusal
(`engine.ErrDeviceBusy`, the engine paused) and then a reopen; the Stop row answers the Play, the engine
stopped, nothing reopened. The short track: the successor's open given 8 bytes a frame for the whole
prefill, the content's words and the tail, in both orders, the queue's natural end. All 89 subtests pass,
none raced.

### 2026-12-07: controls

Twelve, each predicted in writing before it ran, in a fresh `git archive` of 5b54da9e, one inverse each,
the overlay regenerated in the copy, `-race -count=1 -v` over the whole activation test (and the engine's
for its two), then the copy restored and green (89 subtests; 106 with the engine's).

The late arm (start no longer arms the gate, the order check kept): `native_to_pcm_opener_order` red
alone. The installation keeping another sink's pending release: `install_during_pause_reply/
{other_source,zero_source}` red alone. No source check at delivery: `late_A/{pending,paused}` red alone.
The writer's deadline taken from when it takes the arm: `first_arm` (1m0s, closed by 1m3s) and `rearm`
(1m10s, 1m13s) red, `before_dispatch` green. What is left read before the sink call: `before_dispatch`
red alone. A paused DSD sink adopted as it is: `class_change_later_pause/pcm_to_native` (closed by 35s)
and `native_expiry_in_progress` (36s) red. PCM after native realigned with a plain Pause:
`class_change_later_pause/native_to_pcm` red alone (closed by 1m5s). The fence removed:
`native_expiry_in_progress` red alone. The hand-off after the installation: `play_at_paused_install/
{native,dop}` red ("continued true ... bytes on that open 0"), and `close_crosses_play/{available,busy}`
red at the watchdog, the Resume waiting behind the producer held at its installation. The wait for a
releasing sink removed: `play_after_pending_release/available` ("answered continued") and `/busy`
("answered Play successfully") red, `close_crosses_play/{available,busy}` red at the watchdog (the Resume
answered with no sink call), and, not predicted, `close_crosses_play/stop` red: the Play answered at
once, the decision let go before the Stop was taken reopened the node ("opens 3"); with the wait in
place no Play answer comes before the Stop. Finish interrupting whatever the writer waits in:
`installed_paused_short_track_prefill/{native,dop}` red ("write: cancelled"), the `_finish_first`
orders green. The answer read from `Released` alone: `close_crosses_play/available` red alone ("answered
continued").

### 2026-12-07: gate

On 14633874, the code as it stands and the tree clean, Linux amd64, Go 1.27.3, tags
`ts_omit_webclient,ts_omit_debugeventbus`, through the shared build lock. Three runs of
`go test -race -count=1 -p 4 -timeout 45m` over playback, alsapcm, engine, cmd/bridge and qualification:
cmd/bridge 1993.7 s, 1987.7 s and 1988.4 s, alsapcm about 159 s, engine 29 to 31 s, playback and
qualification under 11 s, all ok; after each, the native-integration tests of playback and cmd/bridge
(`-v -race`, the overlay): 256 PASS lines, none failed or skipped. `go test -count=1 -p 4 -timeout 45m
./...`: 95 ok, none failed (cmd/bridge 828.5 s). `GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go vet` of the
five packages: clean. `make fmt vet test build-all`: fmt rewrote nothing, vet clean, test 95 ok and none
failed under `-race` (cmd/bridge 2109.8 s), the six targets built; `make docs-check` ok; the tree clean
after. `qualification-version -base a67c1714 -head HEAD`: OK. `git diff --check 9296b469...HEAD`: clean.

The final rows over 9296b469's production files, in an archive copy of 14633874: the same subtests red as
before them, but the opener rows, which pass (the rig's fix); the crossing rows red at the watchdog, the
Resume answering with no sink call, and the Stop row red ("opens 3"); the `_finish_first` orders and
`pause_during_decision` green; the engine's four rows red.

### 2026-12-07: qualification, records and budgets

`qualificationVersion` stays 61, this PR's: the guarded `alsapcm` sink and native sink files and
`playback/native.go` changed again, and the runbook's paragraph says what 61 covers. `LegacyVersion`
stays 35. No byte a DAC is given once a sink activates changes: the payloads, DoP's marker phase, the
packing, the prefill and tail lengths, the retained bits and the position accounting are as they were;
what changes is when a successor's first prefill is written and that the producer's `Finish` no longer
cuts it short, and when a paused sink lets its node go. `output.md`'s B782 bullet and its Don't sentence
say the hand-off, the release begun, the later pause's interval and the earlier sink's release; the long
form says the rest. Added Go lines by `git diff --numstat 9296b469...HEAD`: production 99 of 220, tests
399 of 400.

### 2026-12-07: what stays open

Nothing of the findings this change reproduced. A Pause's wait for a pending decision is reached now
(`pause_during_decision`), and `Finish` no longer cuts a prefill short. Left as follow-ups: the
`Unjudged` seam marks three waits (the producer's for a judgment, a Pause's and a Resume's for a
decision); the History wording of the clocks; and the first change's tests, 347 lines against 320.

### 2026-12-07: what 9a43f6b5 did

From 9a43f6b5 (main still a67c1714 beneath it). Commits: 93fd10e2 the rows alone, red at 9a43f6b5;
12467ff5 the forced orders witnessed by what each leaf waits on; 07d846f7 a stale successor's inert sink
withheld from every activation, and the engine's session that finished with a Prepare or Cut under way;
d0282bf5 a Resume answering the reopen its own call made; 7d3f50ae a Play the session plays on with holding
the paused DSD node; 29edb5dd a later pause giving the sink the producer aligns its due as it is accepted;
the records commit, and the gate's record after it.

Each first red was predicted in writing before it ran (Linux amd64, Go 1.27.3, the overlay regenerated at
each edit, `-v -race -count=1`, the rows of 93fd10e2 over 9a43f6b5's production files):

- `replan_after_paused_grant/{native,dop}` (a successor installed paused, granted, handed over and its
  claim clear, the producer held before its first write; its DAC's choice changed to convert, the
  replacement's Prepare held; a Play) and `/{native,dop}_submitted` (the producer held at Finish's entry
  once the owner took Submitted, the engine's Cut held): "stale installed occurrence wrote prefill: bytes
  by open [14400 35280]" (DoP [14400 70560]).
- `resume_before_expiry/decision_held` (the adopted native sink's decision held, a Play at 29.9 s, new
  opens busy, 200 ms more) and `/empty_slot` (the alignment's answer held instead): "continued Play lost
  its held DAC at the old deadline", the node closed at 30 s.
- `resume_before_expiry/after_handoff/{native,pcm}` (the Play's Resume held at its sink call once it had
  read the installed paused sink, the sink's own release crossed at 30 s and 1 min, the close witnessed,
  the call let go): "writer reopened; Play reported continued: <nil>, note false, opens 3";
  `/native_busy` passed (the typed busy refusal, paused, then the reopen).
- `later_pause_before_rearm/{pcm_to_native,native_to_pcm}` (Pause A at 0, the alignment at 5 s its answer
  held, a Play, Pause B at 10 s, the alignment's next command held at its entry, the DAC run through A's
  due): "device closed on A after B was accepted: closed by 35s, B's due 40s" (1m5s and 1m10s).
- `play_at_paused_install/{native,dop}` (the first prefill write parked until the waiter took
  `bresume:enter` and read no byte, then let go alone): "kernel prefill reached; waiter still needs a rig
  or engine wake: bytes by open [14400 141120]" (DoP [14400 282240]), the Play outstanding and neither the
  rig's tick nor the engine's change closed.
- `installed_paused_short_track_prefill/{native,dop}` (Finish held past its entry by the sink's producer
  lock, `HoldProducerForTest`): "DAC freed before Finish established finishing". The `_finish_first`
  orders passed with the new byte comparison: the successor's open against an independent packing of the
  prefill, the pattern's 106304 bits a channel and the tail, DoP's phase included.
- `close_crosses_play/stop` (the backend's Resume held once entered): "Stop issued before Resume entered
  the decision wait".

Fifteen subtests red, 84 passed, no data race. One order was not forced:
`class_change_later_pause/native_expiry_in_progress` with the realignment before the native writer reads
the first pause's instant. That writer, inert, makes no kernel call and reads no seam between the first
pause's kick and that read, so nothing in the rig can hold it there; the case stays the guard it was.

### 2026-12-07: the fixes over 9a43f6b5

The orders (12467ff5): the short-track rows let Finish go and wait for the sink to say it finishes before
the DAC is freed; the Play row takes the kernel's `When` (content on the successor's open) or the Play's
own answer, whichever comes first and once (`playOrBytes`); the Stop row lets the backend's Resume reach
the decision wait and requires the Play superseded and the backend's Resume released before the decision
goes.

The stale grant (07d846f7): a reconciliation that hands off again an installed DSD successor whose own
sink was never activated, its claim clear, withholds that sink (`DSDSink.Withhold`: under the sink's lock,
where the writer decides an activation, `ActivatePaused` refused at its entry and at the writer's fence, one
asked and not yet begun included) and clears its grant. A Resume then plays the session on and calls no
sink; one whose activation was withheld as it went reads the session again and answers continued. The
buffered frames stay for the engine's cut, which answers true and closes the sink unwritten, or its
replacement. Found when the whole test ran: the cut's revocation lets the producer's Finish return at
once, and `dop_submitted` once ended the queue at the first entry, the backend's `Finished` taken before
the replacement's Prepare refusal (`ErrSessionEnding`), so the replacement was never heard. The engine
takes a session that finished with a Prepare or Cut under way as one that took no successor and plays what
follows in a session of its own (`onFinished`).

The reopen (d0282bf5): each sink counts its reopens after a release (`Position.Reopens`, the PCM sink's
existing count; `DSDPosition.Reopens`, the native writer's, counted as it takes the reopened node), and
the Resume compares the count across its own call, where it read the release before the call.

The held node (7d3f50ae): a Play answered continued while the current DSD sink's decision is to come, or
while the producer still aligns a sink (`aligning`, set as the alignment's command is sent, cleared with
`alignDone` closed as it answers), first holds that paused node, inert, until the decision (`output.hold`:
`PauseFor` a day ahead under the sink's lock, false once `Releasing`). Where that release has begun the
close won: the Resume waits for the alignment's answer and the decision and reopens the node itself,
answering the reopen or the typed busy refusal with the session paused. The rows' witness of the close no
longer reads the sink's pause, which a held node keeps: it waits for the node closed or the writer waiting
again past the old deadline and requires the node open.

The later pause (29edb5dd): a Pause accepted with no device while the producer aligns a sink gives that
sink the pause's own due, its instant and that sink's class's interval (`output.pauseFor`), in the step
that accepts it: a DSD sink's `PauseFor` under its lock, and the PCM sink's new `PauseAt`, `PauseFor`'s
command queued with its due fixed as it is sent and answered without waiting for the writer, which takes
queued commands before it decides a paused release. A first version sent `PauseFor` through `call` and
waited for the writer: `pcm_alignment_delayed_in_writer/rearm`, whose writer's poll is parked across the
Pause, hung to the 500 s timeout. The later-pause rows advance the policy clock with the DAC's before the
alignment's held command goes, which they did not.

### 2026-12-07: rows and controls over 29edb5dd

All 99 subtests pass, none raced; the four stale-grant rows twenty runs each under `-race`. Ten controls,
each predicted in writing before it ran, in a fresh `git archive` of 29edb5dd under the scratch space, one
inverse each, the overlay regenerated in the copy, `-race -v` over the whole test, then the copy restored
and green (99 subtests).

The orders as they were (12467ff5's five hunks reverse-applied): `play_at_paused_install/{native,dop}`
("kernel prefill reached"), `installed_paused_short_track_prefill/{native,dop}` ("DAC freed before Finish
established finishing") and `close_crosses_play/stop` ("Stop issued before Resume entered the decision
wait") red, nothing else. The withhold removed: the four `replan_after_paused_grant` rows red ("stale
installed occurrence wrote prefill"), nothing else. The Resume's second read on a withheld activation
removed: green, no committed row forces it. The engine back to `noMore` alone, `-count=20` over the two
`_submitted` rows: 9 of 40 red (6 DoP, 3 native, "stop {Reason:end_of_queue ... Entry:4097}"), 0 of 40
restored. The release read before the call: `after_handoff/{native,pcm}` red ("Play reported continued"),
`native_busy` green. The decided sink not held: `decision_held` red alone; the aligning sink not held:
`empty_slot` red alone, `later_pause_before_rearm/pcm_to_native` green (the Pause's due covers it). The
Pause's due not given: `later_pause_before_rearm/native_to_pcm` red alone ("closed by 1m5s, B's due
1m10s"), `pcm_to_native` green (the Play's hold keeps the node past A and the alignment's own command
sends B's due). Both: `empty_slot` and both `later_pause_before_rearm` rows red, `pcm_to_native` "closed
by 35s, B's due 40s". The adoption's clear of a fired arm with no device removed: green, as predicted: the
row that fires that arm reports the adopted sink's own release either way.

Three rows run in a scratch copy alone, never committed, for what no committed row forces. A Play's sink
call held at its entry once it has read the grant, the judgment made, the call let go: the Play answers
continued, no byte on the successor's open; with the second read removed it answers "device_error ...
native activation fenced". The empty slot whose aligning node its own release let go before the Play, the
reopen free and then busy: the Play waits for the alignment's answer and the decision and answers
reopened, three opens, or the typed busy refusal, paused, then reopened; with that wait removed both fail
waiting for the Resume's wait. A Stop while the Play waits there: the Play superseded, the backend's
Resume "the session's release came first: nothing was opened", the engine stopped, nothing reopened.

### 2026-12-07: gate on bc5570b8

On bc5570b8, the code and records as they stand and the tree clean, Linux amd64, Go 1.27.3, tags
`ts_omit_webclient,ts_omit_debugeventbus`, through the shared build lock. Three runs of
`go test -race -count=1 -p 4 -timeout 45m` over playback, alsapcm, engine, cmd/bridge and qualification:
cmd/bridge 1988.4 s, 1985.7 s and 1987.1 s, alsapcm about 159 s, engine about 30 s, playback and
qualification under 11 s, all ok; after each, the native-integration tests of playback and cmd/bridge
(`-v -race`, the overlay): 267 PASS lines, none failed or skipped, `TestNativeIntegrationDoPBackendLifecycle`
and the other DoP rows among them. `go test -count=1 -p 4 -timeout 45m ./...`: 95 ok, none failed
(cmd/bridge 828.8 s). `GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go vet` of the five packages: clean.
`make fmt vet test build-all`: fmt rewrote nothing, vet clean, test 95 ok and none failed under `-race`
(cmd/bridge 2108.8 s), the six targets built; `make docs-check` ok; the tree clean after.
`qualification-version -base a67c1714 -head HEAD`: OK. `git diff --check 9a43f6b5...HEAD`: clean. The
byte goldens run verbose at bc5570b8 (`TestPCMTracePins`, `TestDoPPhase`, `TestDoPBitTransparent` and the
rest of alsapcm's DoP tests): 73 PASS lines, none failed or skipped.

The diff read whole against 9a43f6b5 leaves one order: a Play that comes before the aligning DSD sink's own
Pause has run holds nothing (`PauseFor` moves a paused sink's instant alone), so that sink's release runs
from its Pause, 30 s, which only a decision held that long after the adoption reaches.

### 2026-12-07: qualification, records and budgets over 9a43f6b5

`qualificationVersion` stays 61, this PR's (`qualification-version -base a67c1714 -head HEAD`: OK), and
`LegacyVersion` 35; the runbook's paragraph on 61 says what it now covers. No byte a DAC is given once a
sink activates changes: a withheld sink never activates, and the held node, the reopen's count and the
Pause's due move no payload, phase, packing, prefill, tail, retained bit or position. `output.md`'s B782
bullet, its Don't sentence and its long form say the withheld grant, the reopen, the held node, the later
pause's due and the engine's finished session. Added Go lines by `git diff --numstat 9a43f6b5...HEAD`:
production 78 of 80, tests 199 of 200.

### 2026-12-07: what stays open over 9a43f6b5

Of the findings reproduced over 9a43f6b5, nothing. No committed row forces a Resume in flight across the
judgment, the empty slot's close won before the Play, a Stop across that wait, or the adoption's clear of
a fired arm with no device: the test budget left one line, and the scratch rows above stand in for the
first three. The earlier order of `native_expiry_in_progress` stays unforced. Left as follow-ups: a
published `DeviceReleased` that went stale; a release naming no source taken where one naming a source is
not; the headings and counts of the 9296b469 record (d6576140 added the Stop row; leaves, parents and the
SHAs tested apart); the History's wording of the clocks; the `Unjudged` seam the three waits share; and
the first change's tests, 347 lines against 320.

### 2026-12-07: what ec32dcb9 did

From ec32dcb9 (main e3281a2e, one commit past a67c1714 that touches no player file). Commits: c4ab845e a
session that finishes with a successor's call under way keeps its pause; 898c460c a withheld successor's
reopen locates and opens nothing; the records commit, and the gate's record after it.

Each first red was predicted before it ran (Linux amd64, Go 1.27.3, the native-integration overlay
regenerated at each edit, `-v -race -count=1`, the new rows over ec32dcb9's production files):

- `TestFinishedWithSuccessorCall/{prepare,cut}` (the engine's fake: a heard and selected, b and c queued, a
  Pause answered; b's Prepare held, or the Cut of b held once its Submitted was taken and its take-back
  asked; then `Finished`, the release's acknowledgement held): "Finished requested play while "paused":
  releasing, selected 4098; want pause at entry 4098"; let go, the acknowledgement started b, the public
  Pause having answered nil. `pause_pending` (the Pause's backend answer outstanding) and `refused_first`
  (b's Prepare refused first, so no successor taken) red the same way, and `play_during_release` at the
  same check, paused before its Play. `resume_pending` (a Resume outstanding: the Play answers nil and b
  starts once) and `playing/{prepare,cut}` green.
- `TestNativeIntegrationPreparedDSDActivationAcrossPublication/withheld_queued_reopen/free` (a granted
  native successor installed paused, its producer held at its first write, its claim clear; its pause's
  release closing the node, held in the close; a Play's first activation asked in the sink, read under
  the sink's lock; then the DAC's choice changed to convert, the replacement's Prepare held): "withheld
  activation attempted reopen: 3 attempts after 2, 3 opens" (the writer located and opened the node, the
  fence after open closed it, the Play continued); `/busy` (every open busy): "withheld Play returned
  device busy true"; `withheld_during_open/busy` (the reopen held in the open, then withheld, then busy):
  the same.
- Three orders of a native successor aligned into a Pause that held no device at 0, its open held there:
  the first alignment Pause held at its entry, a Play with the slot empty, the Pause run, the decision
  held past its due; A's answer held, a Play, a Pause at 10 s, that pause's rearm held at its entry, a
  Play, the rearm run, the decision held past its due; and that rearm held while a Play and a Pause at
  15 s came, run last with its answer held and the DAC run between the two dues. The node closed at 30 s,
  at 40 s (the rearm's due) with the Play answered continued, and at 40 s, short of the later Pause's 45 s.

Eleven red, three green, no race. Every order was forced; none went unreproduced.

On e3281a2e the same public actions: the engine's rows released to stop at a, the queue ended, with a
successor's call under way, and with b's Prepare refused first requested play while paused, as at
ec32dcb9. The two Play orders, replayed on main's rig with a scratch gate before its alignment's state
check: the Play continued, then main's own Resume command activated the inert sink before any decision,
141,120 bytes on its open with the DAC held and the activation check not reached; let play, the node
closed within 500 ms. Main captures no rearm for a later pause.

### 2026-12-07: the fixes over ec32dcb9

The pause a finished session keeps (c4ab845e). `onFinished` releases a session that finished with a
successor's Prepare or Cut under way, or after the backend refused it, to pause (`IntentPause`) where a
Pause answered, or one under way, stands: the next entry selected and paused until a Play starts it; a
Resume under way, or a session that plays, plays it on as 07d846f7 made it.

The withheld reopen (898c460c). The native writer fences a withheld sink's reopen before `Locate` and the
open (`ErrActivationFenced`), and a refused open of a sink withheld while it opened answers the same
fence, a cleanup's failure (`ErrReleaseUnconfirmed`) still first; the Resume's second read (07d846f7)
plays the session on. `AskedForTest` reads under the sink's lock whether an activation of a generation is
asked and not yet answered.

Not committed: the three alignment orders. A change in which the producer's native alignment command
reads, as it runs and under the session's lock, the action accepted last (a Play's hold of the node, or
the due of a Pause accepted since its dispatch, a first pause with none keeping its own instant as a
change of class keeps its own interval) passed all 106 subtests of the activation test in a scratch
tree, the three orders included. Its rows need about 57 test lines with every requirement (a kept set
published with its reconciliation held, competing opens busy, the original open's exact bytes, the later
Pause's one close at its due and one release naming it and the successor), and 46 of the budget's 150
were left. They wait for the next change; so does B1229's set, whose scratch rows over 29edb5dd above
stand as its witnesses, not rerun here.

### 2026-12-07: rows, controls and timings over ec32dcb9

All eight engine rows pass, twenty runs under `-race`; the engine package under `-race` 30.2 s. The three
withheld rows and the four stale-grant rows pass, twenty runs each under `-race`: the Play answers
continued, no open is attempted after the withdrawal (the in-flight one alone), no byte reaches the old
open, silence included, no `NoteReopened`, the take-back succeeds and the replacement is heard; alsapcm
under `-race` 156.6 s.

Five controls, each predicted in writing, in a fresh `git archive` of its fix's commit with one inverse,
the overlay regenerated in the copy, then restored and green under the identical command. The pause's
intent inverted (c4ab845e): `prepare`, `cut`, `pause_pending`, `refused_first` and
`play_during_release` red ("Finished requested play while ..."), the three play-on rows green. The
condition back to `noMore` alone: every row with a call under way red, the playing rows among them
("Finished requested stop ..."), `refused_first` green. The fence before `Locate` removed (898c460c): both
queued rows red ("withheld activation attempted reopen", 3 attempts after 2, the busy one with 2 opens),
`withheld_during_open/busy` green; the recheck on a refused open removed: `withheld_during_open/busy` red
("withheld Play returned device busy"), the queued rows green; both removed: all three red. The four
stale-grant rows green throughout.

Two orders outside this change, witnessed in scratch trees at e3281a2e and at 898c460c, both clocks moved
together (B1227 and B1228): on both trees the PCM successor's node closed when its paused writer, let go
at 60 s after an empty command read, released on its first due, with no reopen; and the native
successor's node stayed open at 39.9 s and 40 s and closed at 45 s, opened twice, no byte before a
decision. The change is no worse than main on either.

The kernel-wake repair of the stalled-prefill row (`playOrBytes`: the kernel's `When` or the Play's answer,
whichever comes first, taken once) is 12467ff5's.

### 2026-12-07: records and budgets over ec32dcb9

`output.md`'s B782 bullet and its Don't sentence say the finished session's pause and the withheld
reopen, the History long form a paragraph of its own; the runbook's paragraph on 61 says the withheld
reopen. `qualificationVersion` stays 61 and `LegacyVersion` 35: the guarded native writer changed, and
no byte a DAC is given once a sink activates changes. Added Go lines by `git diff --numstat
ec32dcb9...HEAD`: production 16 of 50, tests 104 of 150.

### 2026-12-07: gate on f263b8e4

On f263b8e4, the code and records as they stand and the tree clean, Linux amd64, Go 1.27.3, tags
`ts_omit_webclient,ts_omit_debugeventbus`, through the shared build lock. Three runs of
`go test -race -count=1 -p 4 -timeout 45m` over engine, playback and alsapcm: engine 29.3 s, 29.2 s and
30.0 s, playback about 10.3 s, alsapcm 156.8 s, 156.0 s and 156.0 s, all ok; after each, the
native-integration tests of playback and cmd/bridge (`-v -race`, the overlay, cmd/bridge under
`-watchdog 10s`): 270 PASS lines (186 and 84), none failed or skipped, the ten DoP tests the gate names
among them. `go test -count=1 -p 4 -timeout 45m ./...`: 95 ok, none failed (cmd/bridge 828.4 s).
`GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go vet` of the three packages: clean. `make fmt vet test
build-all`: fmt rewrote nothing, vet clean, test 95 ok and none failed under `-race` (cmd/bridge
2104.2 s), the six targets built; `make docs-check` ok; the tree clean after. `qualification-version
-base a67c1714 -head HEAD`, a67c1714 the merge base with e3281a2e: OK. `git diff --check
ec32dcb9...HEAD`: clean. `TestARepeatedSeekMovesItsTarget` passed in every engine run.
