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

A delayed hand-off is an audible gap of up to the bound. Device loss, an open failure or an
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
