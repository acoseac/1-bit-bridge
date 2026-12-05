## 2026-12-05 — B782: a prepared DSD successor's activation across a publication

Branch `fix/b782-stale-occurrence-awaits-replan`, from main 940cda58. Commit c1acbb7f adds
`TestNativeIntegrationPreparedDSDActivationAcrossPublication` alone, with `nativeEngineWith`, which
takes the engine's seams; 4cf3bed1 is the fix in `dsd_policy.go` and `producer.go`, the test also
recording each Prepare's return and the native case's open format; the records commit after it adds
the rule, its own bullet after output.md's take-back entry, and this record.

### The two orderings

A DSD successor prepared behind a PCM track is opened and adopted at the transport boundary, and its
activation reads the policy (`checkDSDActivation`) before it writes. A set the 100 ms monitor
publishes then (a DoP level leaving unity, a change of the PCM rates offered) is judged first or not.
Judged first, reconciliation marks the successor stale and asks the engine for another hand-off, and
the activation takes it back (`errReplanned`): the base handled it. Published and not yet judged,
the base found an unmarked successor whose plan the published set no longer keeps and refused it:
`openFailed` recorded `device_error`, "the device could not be opened for the next transport: the
effective DSD set no longer plays this occurrence's plan", on no occurrence of its own, so the
reporter named the outgoing PCM entry and the engine stopped for the fault on it. Native, DoP and
converted successors reach the check; PCM does not.

### The fix

The activation answers that case with a private result, `errUnjudged`, decided under the session's
lock: a claimed, non-leading successor with no frame written, a computed set that plays its rate, a
re-plan verdict on its own facts (`policy.Reconcile`, the identity its sink opened included) and an
engine that takes `ReplanEvents`. It marks nothing: the refresh's reconciliation marks the successor
stale and asks for the hand-off. `transition` matches the result after its release and revocation
cases, and `awaitReplan` detaches the adopted output (the take-back's cleanup, now `detach`) and
closes it before anything waits, so no Pause, Resume or write finds it. The producer then waits on
its own goroutine (the judged channel, its wake, the release, the session's end, the bound), each
turn serving the cuts asked of it and reading again under the lock: a release ends the wait at the
activation's fence, a fault or a drop goes on to the producer's next step, and the session's DSD
stopped, the bound's end or a judgment that hands nothing off answer the original refusal through
`openFailed`. One bound, `engine.CallTimeout` on `Config.AfterFunc`, armed as the path begins and
stopped on every exit, covers the judgment and the replacement's delivery. Keep, the stale and
dropped take-back, the leading case and a set that withdraws the rate are as before.

### Red first

On c1acbb7f (Linux, the integration overlay, `-count=1 -v`), as predicted before the run: the seven
cases that need the wait failed at it on the base's fault, `{Reason:device_error Detail:the device
could not be opened for the next transport: the effective DSD set no longer plays this occurrence's
plan Occurrence:1 Frames:2400 ... Entry:4097}` and stop `{Reason:fault ...}`, captured with the
refresh held at `Published` (occurrence 1 and entry 4097 are the outgoing PCM's). The withdrawal
before the judgment, the already-stale take-back and the revocation at the activation passed.

### What the cases observe

The rig holds the old successor's activation check (`Seams.Activating`, after its refresh), a
refresh once it has published (`Published`), the producer at its waits (`Unjudged`, and
`ProducerStep`'s wait of the stale occurrence), the replacement's Prepare and the Release short of
the backend, and the fault before the engine hears it; the engine's clock does not move, and the
backend's timers fire only when the test fires them. On the fix: at the wait, its judgment held,
the old successor's node is closed and was given 0 bytes; the replacement plays once at its new
target (88.2 kHz and 24 bits; 176.4 kHz where the plan came back), the old ID opened once and
installed nowhere in the whole run; the native successor's open (DSD_U32_BE at 88.2 kHz, a 400 ms
prefill) is given 0 bytes, and a Pause and a Play through the engine at the wait complete with
nothing opened again; the withdrawal ends on the base's `device_error` with nothing written; a
judgment that keeps the restored plan leaves the old ID stale; the bound's one timer, fired before
or after the judgment, ends the wait on that `device_error`, one arm in all and no
`backend_timeout`; a Stop's taken release fences the wait (`Fenced("activate")`) while its Release
is held; a revocation at the activation keeps `native_revoked` with no wait; a fault recorded at
the wait stops the producer before the engine hears of it.

### The controls

Each predicted in writing, by `go test -overlay` over a scratch copy of the one file it changes,
every anchor counted once, each building, its cases green again without it, the tree clean after:
the base decision back failed `retarget_before_judgment` on the captured `device_error`, the
withdrawal and already-stale cases passing; the playable-target guard removed made the withdrawal
wait with `conversion_not_offered` published; the wait moved before the detach (deferred to its
exit) left the PCM node open at the wait, and the native case's old output unclosed, its sink inert
behind the native fence; the wait inside the activation check, before that fence, left the PCM node
open, and a Pause and a Play there had the old native open given 282,240 bytes, its prefill; a Keep
clearing the stale mark read the restored plan's old ID no longer stale; the bound's select arm
removed stalled both expiry cases past the watchdog; a second bound armed when the wait first finds
the successor stale gave two timers at 2 s; the release arm removed left no fence while the Release
was held; the wait's fault check removed left no exit on the recorded fault. The revocation at the
activation stayed green under that last one, held by `transition`'s revocation case ahead of the
new one, and waited for a hand-off only with that order swapped and the wait's fault and revocation
checks removed too.

### What stays open

A delayed hand-off is an audible gap: two seconds bound the contested hand-off's timer, while the old
node's close and the fresh content's and device's opens can lengthen the silence. Device loss, an open failure or an
unconfirmed release can still stop playback, and the engine's edit protocol, gapless joins,
converter windows, device admission, fault attribution and Play's selection are unchanged. The rule
is a bullet of its own: line 95's entry, changed, would take its long form in
`ops/History-b470-native.md` too.

### Verification

On 4cf3bed1, Linux amd64, Go 1.27.3, tags `ts_omit_webclient,ts_omit_debugeventbus`: pinned gofmt
listed none of the three Go files; `go vet ./...` passed, and so did vet of the playback, engine,
alsapcm and cmd/bridge packages for linux/amd64, linux/arm64, darwin/arm64 and windows/amd64; the
overlay's Windows playback test binary cross-compiled, not run; the new test under `-race -count=3 -v`
passed its ten cases each time (30 PASS lines, none skipped); the playback integration suite
(`^TestNativeIntegration`) passed, 94 PASS lines; `-race -count=1` of playback, alsapcm and engine
passed (9.8 s, 156.6 s, 28.8 s); `go test -count=1 ./...` passed, 95 packages (cmd/bridge 789.6 s).
With the records staged, `make docs-check` and cmd/bridge's `TestEveryCitedTestNameExists` and
`TestNoDocblockNamesAnotherDeclaration` passed.

### Round 2

Over 182d56a6: 2d9dd61a adds the round's tests alone (`TestDeviceReleasedBeforePauseReply`, and sixteen
cases under the integration test, its box reporting a firmware the test sets, its engine pausing for a
minute, its reporter taking test ticks), d87203dc is the fix, 4c4e6ca6 corrects two tests before any
control ran (the NoteOpened row now requires its own judgment to hand the old ID off; a final resume may
answer superseded once the fresh content played out first), and the records commit follows.

What 182d56a6 still did. A firmware-only publication, the plans equal, judged after the detach found no
identity (the detach cleared `o.out`), kept the old ID and faulted the outgoing entry; judged before the
handover, its node's check passed and no output adopted, the same Keep advanced the admission and the
activation installed the sink checked on the old firmware, through a Resume too. A Pause's successful
answer was committed as a pause the sink held after the detach had cleared the current output (no device,
no arm), while a fresh sink played unpaused, or on a drained or closed sink. A fired no-device arm was
acknowledged with the detached node's close parked; a detach reset a pause whose sink had reported its
release and reported it again; the detach cleared the native class, so a pause after a native predecessor
armed the configured minute against the engine's 32 s; the engine dropped a release reported before its
Pause's reply, then found the release overdue; and an arm that panicked under the detach's plain lock left
the session's lock held, so the producer's exit, and the teardown behind it, waited for ever.

The fix (the long form in `ops/History-rules-output.md`): the facts of an occurrence with no output read
the identity of an output registered for it and not closed, else the copy `detach` keeps (`occ.checked`);
the handover settles a successor a judgment kept before any check was registered
(`settleCheckedLocked`, reconciliation's own `verdictLocked`, delivered unlocked); Pause commits a held
pause only on the sink still current and usable, else turns again; `detach` holds its lock through a
`lockHold`, keeps a pause's release sent or armed, arms one for a pause its sink held and counts its close
outstanding (`closing`), which the reporter waits out; the no-device delay is the class `installed` records;
and the engine's Pause call keeps an early release for its own successful reply (`call.released`).

Red first, on 2d9dd61a (Linux amd64, `-count=1 -v`), each as predicted in writing:
`identity_after_detach` stale false, admission repointed, 0 hand-offs, then the outgoing entry's
`device_error` (`b782Refusal`) and `fault` stop; the three before-adoption rows the old ID installed on
firmware 0100; the empty slot paused with no current output and 0 arms; the fresh slot's sink current and
unpaused, no pause command; the drained and closed rows 0 arms; the parked close a release sent and
forwarded with the node open; the early event device released false; the native predecessor 0 arms at 30 s
and 1 at the minute beside 1 engine deadline at 32 s; the reported release a redundant arm and two
releases; the panic probe the lock held, its live order unreached; the provenance's checked row Opened nil;
the engine's own-release row released false at the reply and unconfirmed after `PauseRelease` and
`ReleaseTimeout`. Green there, as predicted: the ten round-1 cases, the eligibility table,
`restored_plan_then_withdrawn`, the provenance's unchecked, live, dropped and stale-then-Keep rows, and the
engine's failed-Pause and other-session rows. `installed_native_deadline` first stalled in `Play`: a native
first occurrence cannot activate with the fake DAC held, so the case frees it and holds the successor's
activation before Play.

On the fix every old open was given 0 bytes, prefill included, the old ID installed nowhere; only the
predecessor and the fresh occurrence installed; one release forwarded and confirmed per pause, two across
the case whose later, independent pause reports its own; the native predecessor's pause armed 30 s and the
engine 32 s, its release confirmed before that deadline fired; the panic left `backend_failed`, the old
node closed unwritten by the teardown, the release confirmed and the workers joined.

Controls on 4c4e6ca6, each predicted in writing, by `go test -overlay` over a scratch copy of the one file
it changes, every anchor counted once, each building, its cases green again without it, the tree clean
after: the detached copy dropped kept the old ID (stale false, 0 hand-offs) and lost the provenance's
identity; the admission's identity in its place invented one for the unchecked row; the pause's three
checks, the fresh slot's turn, the parked close's condition, the early engine event, the class cleared at
the detach, a constant 30 s, the reset at the detach, the plain lock, the discarded stop, the swapped
precedence (one contested arm beside the revocation's fault) and each of the four eligibility guards
turned only their own rows red. The registered-output scan removed failed the NoteOpened row's judgment and,
unpredicted, installed the old ID in the registration row: the settle reads the same registered check. A
first settle control that skipped only its delivery left the stale mark, and its rows stalled to the
watchdog, which shows nothing; the settle returning no decision installed the old ID in the registration
and Resume rows alone. Round 1's expiry-select and release-arm controls had a watchdog as their only
terminal evidence, and its C7b changed three guards at once; round 2's zero-arm assertion isolates the
precedence those three shared.

DoP: the fixture DAC has no model descriptors or readable controls, carries native first-use evidence and
offers `S24_3LE` PCM, so an unknown DAC in `auto` never reaches DoP, which needs a clean, confirmed DoP rate,
an `S32_LE` carrier and verified unity gain; the DoP plan stub of the existing suite bypasses that
admission, and the richer fixture package imports playback. The publication orderings ran native and
converted; DoP shares the native activation fence, and the DoP suite stayed green.

Runs on 4c4e6ca6 (Linux amd64, Go 1.27.3, the standing tags): pinned gofmt listed none of the nine files;
`go vet ./...` and the four targets' vet of playback, engine, alsapcm and cmd/bridge passed; the overlay's
Windows playback test binary cross-compiled, not run; the new test `-race -count=3` passed 78 subtests and
the engine's 9, none skipped; the integration suite 110 PASS lines, the DoP cases among them;
`-race` of playback, alsapcm and engine passed (10.9 s, 157.1 s, 28.9 s); `go test -count=1 ./...` passed,
95 packages (cmd/bridge 789.1 s). With the records staged, `make docs-check` and cmd/bridge's
`TestEveryCitedTestNameExists` and `TestNoDocblockNamesAnotherDeclaration` passed.

### Round 3

Over cb72587d, each item's tests before its fix: c6a71d74 and 3408897e (the Resume), e316856b and 6ceb141d
(the due instant), 92e10479 and 96030430 (the claim), defa37cc and 5733785c (a refused native open whose
close failed), b62a78be and 448cf653 (the release's origin), c13e5164 (a fixture correction, before the
origin's controls ran again), then a8f80635, 6c4e8f4e and 0a90cb81, rows added after the origin's fix (the
owner's, a release with no device, an expired Pause call), e14419bd (a correction of the due-instant rows
the gate's race run found), and the records commit.

What cb72587d still did, each measured on the parent of its fix (Linux amd64, `-count=1 -v`), each as
predicted in writing first:

- A Resume a displaced sink answered committed the resume: with the fresh node busy, Play answered nil and
  the engine read playing (`resume_displaced_with_the_node_busy`); with it free, `ResumeContinued` for the
  displaced output (`resume_displaced_with_the_node_free`). A Resume whose occurrence's open was already
  handed to the producer opened it again and was refused busy on the session's own node, "another process
  has /dev/snd/pcmC5D0p open" (`resume_serves_the_open_handover`).
- A detach 5 s into a pause armed a whole interval: 0 arms for the 55 s left and 1 for a whole minute after
  PCM (`pause_due_across_the_detach_pcm`), 0 for the 25 s left and 1 for a whole 30 s after native DSD
  (`pause_due_across_the_detach_native`); past the due instants (60 s, 30 s) and the engine's (62 s, 32 s)
  each pause read unconfirmed with its node closed. A detach past the due instant armed 1 fresh interval
  and forwarded no release once its close ended (`pause_due_before_the_detach`).
- A settled open's close parked: 1 release forwarded (`a_settled_opens_close_holds_the_release`). An open
  holding the node: 1 forwarded, the adoption moving the pause's sequence from 1 to 2, then 2 forwarded in
  the one pause (`a_release_owed_while_the_open_holds_the_node`; the sequence alone,
  `a_paused_adoption_keeps_its_pause`). A Resume's native open refused at its check, its close failed with no
  panic: 1 release forwarded, then the session's release confirmed, the next Play nil and a third open
  after two (`a_refused_native_open_whose_close_failed`).
- An earlier pause's release, selected and held before it was forwarded, delivered across a Play that
  reopened the node and a second Pause that holds it, confirmed that Pause: "paused, device released true"
  with the node open, during its reply and after it committed (`a_release_during_the_next_pauses_reply`,
  `a_release_after_the_next_pause`). The rows for a release with no device, written after the fix, failed
  alike against the parent's engine and backend files by overlay (`a_no_device_release_during_the_next_pauses_reply`,
  `a_no_device_release_after_the_next_pause`).

Green on the parents, as predicted: every round-1 and round-2 row, the D panic probe now set up through
the pause's own bookkeeping, and the refused native open whose close succeeded
(`a_refused_native_open_closed_cleanly`: one release, the next Play plays the old successor). Unpredicted,
and recorded before any change: the open-holding row's last count read 1 on its first parent run, the test
counting before the sink's own release; it now holds the DAC, grants the minute and waits for the node's
close first, and read 2 as predicted. And the gate's `-race -count=3` run on 0a90cb81 failed the PCM
due-instant row three times of three and the native one once, "0 engine deadlines at 1m2s" (or 32s),
green without `-race`: the rows looked for the engine's deadline as live after the reporter had forwarded
the release due first, which the owner takes and so stops it. e14419bd takes the deadline while it is
live and dispatches it after a barrier behind that release, as round 2's `installed_native_deadline` does;
the three rows then passed `-race -count=3`, still failed on the parent of the due-instant fix as before,
and its two controls turned their rows red again.

The fixes (the long form in `ops/History-rules-output.md`): Resume decides again under the lock after a
successful answer and serves an open it already handed over; the pause records its due instant and a
detach arms what is left; a successor's open holds the release's claim from the decision to open through
its disposition, and a failed native cleanup is recorded before the claim goes, the reporter withholding
the release; the engine carries each Pause call's id in its context and takes a release that names its
Pause for that Pause alone, the backend capturing the origin as it selects the release.

On the fixes: busy refused and paused, then once free a checked fresh reopen, `ResumeReopened`, the fresh
occurrence installed and heard and the queue's end; with the node free `ResumeReopened`; one successor
open served on the second Play. Arms of 55 s and 25 s at the detach, each release accepted by 60 s and 30 s
and the owner confirmed through 62 s and 32 s; past due, no fresh arm and one release once the close ended.
No release while the close or the open held the node, then one, confirmed by the owner; the sequence kept
across the adoption. The failed close: none forwarded, the session's release unconfirmed, the next Play
refused with no third open. Each pause's release counted once by its origin, two origins, two releases;
the second pause overdue at 62 s, a Play refused, and confirmed late by its own release; the owner's rows
measured the two Pauses' origins as calls 3 and 5.

Owner rows, on the fix alone (they use the new event and origin, so the parent cannot build them): the
earlier Pause's tagged release during the next Pause's reply and after it commits, a refused Resume keeping
its pause's origin, and a Pause call past its deadline, which releases its session, whose late releases,
tagged and legacy, move neither that release's fence nor the session after it (coverage).

Controls, each predicted in writing, by `go test -overlay` over a scratch copy of the one file it changes,
every anchor counted once, each building, its rows green again without it, the tree clean after:
accepting a displaced sink's answer (busy answered nil and playing, free answered continued); skipping
only the recognition of the handed open (busy on the second Play, the displaced-free row green); arming
the whole installed interval at a detach (all three due-instant rows); never taking the due-at-once branch
(the past-due row alone); letting the settled open's claim go before its close; taking the open's claim
only at registration; a new pause at a paused adoption (the sequence row alone); a claim stranded on a
clean refusal (0 releases where 1 is owed); the failed cleanup recorded only for a panic (1 forwarded,
then the fence lost); the reporter's cleanup guard removed with the failure recorded and the claim settled
(1 forwarded); the pending Pause's origin match removed (the during-reply rows, playback and owner, sink
and no device); the committed Pause's match removed (the after rows); and pausedBy cleared by a refused
Resume (the owner's failed-Resume row). Reading the origin at forwarding in the sink branch first stayed
green, unpredicted: the rows parked the release inside the events decorator, after the callback had
evaluated its argument. c13e5164 parks it at the sink's release note, before anything is forwarded; the
rows still failed on the parent, and the control then turned both red. The same read in the branch with no
device stays green, as predicted: that callback has no step before its read, and the round adds no hook.

Not done, and why. The delayed PCM alignment's inherited deadline needs the sink's timer (`alsapcm`), the
producer's ownership of a first native activation and a release accepted before a kept installation need
`native.go`'s activation, and the lifecycle decorator's forwarding is `cmd/bridge/output_dsdtest_backend.go`:
each is a path the qualification-version gate guards, whose version file is outside the round's files, so
none was changed, and the decorator keeps the session-only rule. The coverage strengthening at the earlier
rows' assertions was not reached. The leading converted Start's identity interval and the DoP publication
fixture stay residuals.

Runs (Linux amd64, Go 1.27.3, the standing tags): pinned gofmt listed none of the touched files; `go vet
./...` and the four targets' vet of playback, engine, alsapcm and cmd/bridge passed on 0a90cb81; the
overlay's Windows playback test binary cross-compiled on e14419bd, not run; the integration test
`-race -count=3` passed its 41 rows in each of three runs on e14419bd (123, none skipped), and the engine's
7 in each of three on 0a90cb81 (21); the integration suite passed 125 lines on e14419bd, none skipped, the
DoP rows and both withdrawals among them; `-race` of playback, alsapcm and engine passed on 0a90cb81
(9.6 s, 156.6 s, 28.8 s); `go test -count=1 ./...` passed on 0a90cb81, 95 packages (cmd/bridge 788.1 s);
e14419bd changes only the tagged integration test, which neither untagged run builds. With the records
staged, `make docs-check` and cmd/bridge's `TestEveryCitedTestNameExists` and
`TestNoDocblockNamesAnotherDeclaration` passed.

### Round 4

Over 34526a93: 5c5db5e6 adds the rows and a seam with no effect of its own (`Seams.ResumeLooked`, where Resume
has looked for a sink), 91e410e4 fixes F1, 09685d29 fixes F2, and the records commit follows.

F1. A Resume that found no current sink unlocked; the producer could adopt there the successor whose open was
under way, into the pause, and the Resume, reading only `between`, cleared the pause and answered continued with
that sink paused. Red at 34526a93 as predicted (`resume_after_an_adoption_into_its_pause`): "<nil>, continued,
the adopted sink paused 1 times and resumed 0". The fix reads the session again after the look, resuming a sink
made current meanwhile and keeping one that refused for playing out apart (`refused`). Green: one resume, the
successor heard. The other entrance, a draining or stopped sink's refusal, adopts nothing in its window, by line
reading: `s.paused` holds until this Resume clears it after the window, so the producer parks between transports
(producer.go:514-520) and adopts only an open a Resume handed over (511-513). No row.

F2. A refused native open whose close failed records `releaseErr` and leaves the session paused; a second Play
reopened the device. Red at 34526a93 as predicted (`a_second_play_after_a_refused_open_whose_close_failed`, no
Stop): "<nil> (reason ""), 1 opener calls". The fix answers `releaseErr` at Resume's entry, beside the fault:
`backend_error` wrapping `engine.ErrReleaseUnconfirmed`, no opener call. By reading, a released current sink is
never resumed with `releaseErr` set (the guard precedes the read of `s.cur`); a Resume with no `between` and the
producer's own next open need `releaseErr` recorded where the producer opens next, which nothing here reached (a
Resume's refused open leaves the producer parked; the producer's own faults through `openFailed`; at a
transition `FailNextClose` left no `releaseErr` and no fault, and the injected cleanup failure faulted the sink
at its drain): UNVERIFIED, no guard.

F6a: producer.go:540-546 lets go of the open's claim and wakes the reporter before `openFailed` records the
fault, so a fired release can be certified between; after a clean unwind no device is held and no cleanup
failed, which the B782 rule admits, though round 3's brief asked the fault first. No hook reaches it:
UNVERIFIED. F6b: Resume's between path answers an opener's recovered panic as a resumable refusal, where B523's
long form has a Resume answer a panic `faulted`; nothing here panics inside the opener (a scratch
`PanicAtNextClockRead` hit the release): UNVERIFIED. Neither changed.

T1 needs the producer held between publishing `between` and taking `handed`; no seam reaches it and the one hook
is Resume's: not done. T2: a release is one record naming its Pause, and a barrier posts its own marker and
waits for the owner's snapshot to hold it; before, a count could see half a release and an assertion a snapshot
older than the message. L1: `cmp.Compare`. F4 as first stated is unreachable (reporter.go:234, producer.go:514,
755-767, session.go:1768 at 34526a93); its reachable ordering, C4, E and the harness's release origin are
B1174's. A third row, the producer's next open after a failed native close, read `releaseErr` unset against its
prediction and was dropped before the commit.

Runs on 09685d29 (Linux amd64, Go 1.27.3, the standing tags): gofmt and vet clean (playback and engine for the
four targets); the Windows overlay binary cross-compiled, not run; the integration test `-race -count=3` 43 rows
x3 and the engine's 7 x3, none skipped; the suite 127 lines, DoP and both withdrawals passing; `-race` playback
9.6 s, engine 28.6 s; `./...` 95 packages (cmd/bridge 788.0 s). Added over 34526a93: production 28 of 80, tests
113 of 600, rules 1 of 4, History 5 of 12, this section 45 of 45.

### Round 5

Over 4e8d8d5e: 54e6a7fe adds the rows, their controls and a seam with no effect of its own where the producer
has published the occurrence it waits to open (`Seams.Waiting`); then one fix a commit, each turning its own
rows green while the later ones stayed red: 1bdeac2d (A), c4cf47f4 (B), 46c35911 (C), deac73b4 (D), 47a0c32a
(E), and the records commit. Every first red below was predicted in writing and measured on 54e6a7fe, whose
production code is 4e8d8d5e's but for the seam.

A. A live Play, Pause, Play with the producer held once it published the converted DSD64 successor: the first
Play opened once and was answered reopened, the Pause found no sink, a set adding native DSD128 kept DSD64's
plan and packing, and the second Play waited for its judgment while the producer adopted the handed open into
the pause. Red: "<nil>, 2 backend Resumes, 2 opener calls, the handed sink current true, 0 sink resumes". The
fix reads the session again in the step that ends the wait, resuming a sink made current meanwhile without the
look, else deciding the slot afresh. Green: one sink resume before any kernel time, the same output, the
occurrence repointed with its checked identity, the successor heard. The old row seeded an isolated session and
called Resume once, so it never met a live handed open adopted during a wait.

B. A native successor activated and installed, held before its first write; deleting its entry revoked it and
prepared the replacement, its node's close parked and set to fail. With the old sink still current, drained and
closing, the close failed: result, fault and cleanup recorded. Red: "1 replacement opener calls". The fix stops
the producer before it claims anything once a cleanup failed or a fault stands. Control: the same boundary with
a clean close opens the replacement, on both sides.

C. A producer's own native open held at its node's check, a Pause with no sink and none waiting. Reds: the Play
whose look met the refused open before its fault (classification held through a one-shot `Is` on the opener's
error) answered "<nil>, paused false, its release timer stopped true"; after the fault, and a fresh Play beside
both, it answered the fault's words without the unconfirmed release; and a look a Stop's release overtook, its
backend Release held, answered "bresume:continued:<nil>, paused false". The fix reads the release, then the
cleanup, then the fault in the step that decides, at the entry, after the look and after each wait. Green:
`backend_error` wrapping `engine.ErrReleaseUnconfirmed`, `errReleased` for the Stop, the pause and its timer
intact, no opener call, no sink command.

D. The same held open, its pause's release fired and due, the check panicking cleanly (`ErrPanicked`, one clean
close, nothing written, no cleanup recorded). Red with the classification held: "claimed false, closing 0, fault
<nil>, 1 releases". The fix keeps the claim through the classification and records `backend_failed` before the
claim goes. Green: no release through the producer's exit, the owner's `backend_failed`. Control: a due clean
empty pause delivers once, on both sides.

E. The empty-slot and installed-native rows hold a forwarded release before its record. Red: "the released
snapshot with 0 matching records: ready true". The fix makes readiness the snapshot and the complete record of
that Pause's release; the ungated twins pass on both sides. The old readiness let a strict count run before the
record it counts.

Controls, each predicted in writing, on its fix's commit with only that file overlaid at its parent, the tests
intact, each building, red as named and green again, the tree clean: A "0 sink resumes"; B "1 replacement opener
calls"; C on each of its four rows ("paused false", "its release timer stopped true", the fresh Play's fault
words, "bresume:continued:<nil>"); D "claimed false, closing 0, fault <nil>, 1 releases"; E on both gated rows
("ready true", the readiness reverted, the probes kept). Unpredicted: none.

Not done here: one residual stays with backlog B987; C4, the
delayed alignment and the first native activation's ownership, the reachable ordering of an adopted sink's own
release before `installed`, and the harness's release origin stay backlog B1174's.

Runs on 47a0c32a (Linux amd64, Go 1.27.3, the standing tags): pinned gofmt and `go vet ./...` clean, playback
and engine vetted for the four targets; the Windows overlay test binary cross-compiled, not run; the integration
test `-race -count=3` 54 rows x3 (162) and the engine's 7 x3, none skipped; the playback native-integration
suite 138 lines and cmd/bridge's 84, none skipped, the DoP rows and both withdrawals passing; `-race` playback
9.5 s, engine 28.8 s; `./...` 95 packages (cmd/bridge 785.2 s). Added over 4e8d8d5e: backend.go 11 of 16,
producer.go 26 of 75, session.go 62 of 130 (99 of 185), the test 487 of 820, the rules bullet 2,042 of 2,044
bytes (the file 99,894), History 4 of 18, this section 61 of 65.

### Round 6

Over 768b67fe (3984f0dd with main 0dd901b3 merged, no playback, B782 record or qualification file touched): dd368e63
adds a row, a control and the two decisions extracted unchanged, b2f4bc69 repairs B's wait, 91ef8af4 the Stop row's
answer; the test file alone, no production line or seam, nothing cut. The fence map at 768b67fe (every
`^TestNativeIntegration` row of playback, `-race`, the overlay): c4cf47f4 reverted, B's failed close alone red at
its assertion, "1 replacement opener calls", its fault and cleanup both set, so B covers the guard whole; 46c35911
reverted, the three refused-open Plays on a live session's unconfirmed cleanup and the Stop row on the release
taken, `resumeRefusedLocked`'s first arm. No watchdog, timeout or stall; B's old wait, logging its exit flag, opener
delta and held fault at its watchdog, logged nothing, nor in 40 runs on dd368e63.

B's wait asked again only at a record or an engine publication; the producer's exit sets `producerDone` under the
lock and wakes `s.wakeR` alone (producer.go:109-118): an exit after the fault's last record, its delivery held, left
the wait to its watchdog. Moved unchanged into `closeWait`, shared by a `testing/synctest` row (the delivery held at
`held:fault`, a probe finding it blocked with no exit or open, then running `producerExit` and reading under the
lock whether it returned): red on dd368e63 as predicted, "the producer's exit true, the fault's delivery held, and
the wait has not returned". The repair: a failed close waits for `held:fault`, then through `producerDone`, which
reads the flag under the lock before each wait on `s.wakeR` (capacity one, session.go:304) and fails with its
message at the watchdog, the reporter, its other receiver (reporter.go:34), held throughout; a clean close for an
open entered, then the replacement's `opened:`, read in order from the position taken first, a fault first failing
either.

Stop's answer, its record's suffix in errReleased's words, moved unchanged into `b782Released` beside a control in
the decorator's format: the sentinel and `resume:%w` accepted, `errors.New(errReleased.Error())` refused, then
`resume: %w` accepted. Red on dd368e63 as predicted: the impostor accepted. The repair: the decorator publishes the
backend's error first; with the Stop's Release held the row reads the pause, both counts and the Pause's one-minute
arm (the same, neither stopped nor fired, under the fixture's lock), then the error by identity, where round 5 read
the words and no arm. Greens: b2f4bc69 the bubble and both B rows, the impostor still red; 91ef8af4 all five.
Controls by overlay, each predicted, red as named, green restored: the old wait in `closeWait` (the bubble's verdict
again); `r.k.Busy(true)` before the clean close is let go (dd368e63's row passed on a failed open's entry,
b2f4bc69's failed "fault:device_error before opened:3:"); the release stopped under the lock after the genuine
refusal (the arm check, "stopped true", the rest as it was); the impostor substituted at the decorator, a mark
written (b2f4bc69's row passed, 91ef8af4's failed on identity alone). On 91ef8af4 c4cf47f4 reverted turns B's failed
close red at its assertion through the held fault and the exit, 46c35911 the Stop row at its arm check ("<nil>
(released false), paused false, ... stopped true"); the guard cut to its fault turns no row red: `releaseErr` earns
no credit alone. Neither row passes on a Resume between a failed native close's two publications.

Runs on 91ef8af4 (Linux amd64, Go 1.27.3, the standing tags, 8 of 16 CPUs): pinned gofmt, `go vet ./...`, playback
and engine for the four targets, clean; the Windows overlay test binary cross-compiled, not run; `-race` playback
9.8 s, engine 28.7 s; the integration test `-race -count=3` 56 rows x3, the engine's 7 x3; the native suites 140
lines and cmd/bridge's 84, none skipped, the DoP rows and both withdrawals passing; B's failed close
`-race -count=50` quiet, beside eight busy loops pinned with it to CPUs 0-7 (10.1-10.8 s of CPU each) and at
`-cpu 1`, 150 of 150, the stress proof beside CI's one `-race` run a row; `./...` 95 packages ok (cmd/bridge 787.4
s). Not done here: the window in which a failed native close is published in two steps stays open, tracked as B1186;
whether the producer's exit must precede its fault's forwarding predates this round, deferred, nothing showing a
fault lost; B1174 keeps round 5's scope; one residual stays with B987. History's resume paragraph names B1186. Added
over 768b67fe: the test 165 of 230, History 1 of 6, this section 48 of 48; rules unchanged (99,894 bytes).
