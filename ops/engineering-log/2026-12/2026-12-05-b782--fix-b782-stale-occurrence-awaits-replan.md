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
