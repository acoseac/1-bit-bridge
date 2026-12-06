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
