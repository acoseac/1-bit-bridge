## 2026-12-10 — B1245: output play forwards the installation to its engine

Branch `fix/b1245-output-play-installation`, BASE `3551e207` (main after #1664). Commits: `bdd69fce`, the tests;
`717f1990`, the fix; this record's, with the History sentence.

### Start checks

`git status --porcelain` printed nothing. `git merge-base --is-ancestor 3551e207 HEAD` exited 0, on main and on the
branch, which stood at main's tip: `git rev-parse main` and `git rev-parse HEAD` both printed
`3551e207c9d2d88e155d1a795cd47199f32461f8`, which is BASE. `go.mod` names `go 1.27.5`. `GOTOOLCHAIN=go1.27.5 go version`
failed offline ("verifying module: checksum database disabled by GOSUMDB=off"); that toolchain from the module cache,
first on `PATH` with `GOTOOLCHAIN=local`, printed `go version go1.27.5 linux/amd64`, and every run below used it.

### The defect

The player's backend asserts each optional capability of the engine's `Events` on the events a session is handed
(`internal/player/playback`). In `bridge output play` those are the harness's wrapper, `playEvents`, which
`playTee.Start` puts over the engine's own (`cmd/bridge/output_play_print.go`), and it took three of the six:
`DetailsEvents`, `ReplanEvents` and `ReleaseOriginEvents`. The installation (`CurrentOccurrenceEvents`, asserted at
`live.go:178`), the native plan (`NativePlanEvents`, `session.go:677` and `reporter.go:91`) and a native release's final
report (`NativeReleaseEvents`, `native.go:612`) never reached the harness's engine. Hearing no installation, that engine
never set `hasCurrent`, `currentNative` or `holder` (`events.go:134`): B782's check of a release's Pause applied there, the wrapper
passing on the Pause a release answers and the engine refusing one that names another Pause (`transport.go:1711`), but none of the
checks that need the holder or the installation, B1234's and B1255's (`transport.go:1701`, `:1714`; `events.go:143-152`), did, and its
pause deadline and its release ledger followed what the chain's head reported (the fallbacks of
`native()` and `effectivePauseRelease`) rather than the sink installed last. Serve's backend reports to its engine
itself (`serve_player.go:566`, `transport.go:654`), and is unchanged.

### The fix

`playEvents` gains three methods, each passing its event on to an engine that takes it, as `Details` does:

- `CurrentOccurrence` prints one line, `session N: <occurrence> installed: its <native DSD|DoP|PCM> sink`, the class
  from the plan it carries (DoP by `playback.TransportDoP`), and nothing of the DAC: playback can report a paused
  sink's own release before that sink's installation, which the engine keeps, so the release lines say whether the
  device is held. DSD the player converts has no plan (`dsd_policy.go:784-785`) and prints PCM, which its sink is.
- `NativePlan` prints nothing: the occurrence's Details, printed already, say it is DSD.
- `Retiring` prints each kind of the final report through the helpers the ordinary events now print with
  (`sayDetails`, `sayAudible`, `sayPosition` with Position's one line a second, `sayFault`), and nothing for the
  cutoff. To an `Events` that takes no `Retiring` it passes on the ordinary events, as the backend sends them to one
  (`finalNativeReport`), the way `DeviceReleasedFrom` falls back to `DeviceReleased`.

None is left out: `playEventsExempt` is empty. Production: one file, 94 lines added and 6 removed.

**`NativePlan`, forwarded.** The engine reads an occurrence's plan in `onNativePlan` (the first one stands), in
`native()` and `effectivePauseRelease` before a session's first installation (after it both read the installation), in
`seekPoint` (`seek.go:137`; the harness has no seek key), and copies it into a release ledger, where nothing reads it.
Forwarded, the harness's engine holds what serve's holds. The case the brief names, a two-entry queue whose first Start
reports its plan and then fails before any installation, the native open refusing the transport, is
`TestOutputPlayFaultsANativeStartThatFailsAsServeDoes` (after `TestNativeStartFailureDoesNotSkip`), decided by
`native()` in `startDone` (`transport.go:1349-1356`):

| the Start reports | serve's engine | the tool's, forwarded | the tool's, not forwarded |
|---|---|---|---|
| its plan alone | the backend's fault in the first entry, no skip, one start | the same | the first entry skipped (`transport_not_supported`), the second started: two starts, no fault |
| its plan, then its Details, the backend's order since B1275 (`session.go:677-687`) | the same | the same | the same as serve's |

The last column is the red run at `bdd69fce` and control K2. With its Details the tool's engine faults without the
plan: the wrapper forwarded Details already, and `native()` falls back to the first occurrence's 1-bit DSD Details. So
B1275 had left this case as serve's for the player's own backend; forwarding the plan makes the outcome independent of
that order, and the engine's state serve's.

**`Retiring`, forwarded, every line kept.** The backend sends a native release's final report through `Retiring` to an
`Events` that takes it, its cutoff first (`finalNativeReport`; `retiringEvents`, `native.go:547-564`). In the tool the
release is the plain `Release`, `playTee` taking no `NativeLifecycle`, so the backend makes its own token, generation 1
and Immediate (`session.go:1925-1926`), and the engine's ledger token is generation 1 too (`transport.go:678`):
`onRetiring` takes the cutoff, then holds each details, audible and position event of the report to the prefix the cutoff accepted, as
serve's engine does, and records a fault whether or not its occurrence is in that prefix (`native.go:225-226`). Not forwarded, the
report reached the tool's engine as ordinary events, whose details, audible and position crossed into a ledger with no cutoff unbounded
(`ordinaryRetiring`); its fault is recorded either way. Each kind prints what its ordinary event prints and the cutoff prints nothing,
so no line goes (`TestOutputPlayPrintsARetiringReportAsItsOrdinaryEvents`).

### What the tool's user sees

(a) to (d) are a trace through the tee, sampled after each step with the tool's own `diff`, on an engine clock the
trace moves: a scratch trace run through a build overlay with this wrapper and with BASE's, never part of the tree, its
stand-in backend sending the orders the B1234 and B1255 records show the player's backend sends. The live loop diffs the
latest snapshot each time one is published (`output_play.go:632-645`), so it can miss a transition between two of these
lines: a release cleared and taken again before it reads prints no second `:257`. `:176`, `:184`, `:249` and `:257`
are `cmd/bridge/output_play_print.go` at BASE; the times are the trace's clock. All five are confirmed.

- (a) Confirmed (`events.go:146-152`). Paused, a's PCM sink's release taken and `:257` printed; b's native sink
  installed, which cleared it (`DeviceReleased` false); b's own release taken and `:257` printed again. At BASE `:257`
  printed once, b's installation lost and its release changing nothing. The deadline: paused at 0 s on a's PCM sink, a
  timer of 3 s (`--pause-release` 1 s, and 2 s); b's native sink installed at 1 s re-armed it for 32 s, so `:249`
  printed at 12:00:33.000. At BASE it printed at 12:00:03.000.
- (b) Confirmed. b's native sink installed while playing, a pause, then a release from a's sink, installed before b's
  (`transport.go:1701`): `:184` printed and no engine line after it, `DeviceReleased` false. At BASE `:184` then
  `:257`. With the Pause held, a's sink's release taken by it, b's native installation (`events.go:143-145`), then the
  Pause's answer: `:184`, paused, and no `:257`. At BASE `:257` with the answer.
- (c) Confirmed. a's PCM sink heard and b's native sink installed, b not yet heard, then a pause: a timer of 32 s,
  nothing at 3 s, and `:257` at 30 s, once b's sink let the DAC go, as playback's own hold does
  (`session.go:1457-1460`). At BASE the engine's deadline followed a's PCM Details, 3 s: `:249` at 12:00:03.000, then
  at 30 s `the unconfirmed release was acknowledged` and `:257`. Playback's hold is unchanged: it follows its own
  `currentNative`, set at each installation whatever the events take (`live.go:160-167`). Converted DSD agrees: its plan
  is nil (`dsd_policy.go:784-785`) and its sink the PCM one (`out.native` is set by the native open alone,
  `native.go:265`), so the engine's class (`m.p != nil`, `events.go:134`) and playback's (`out.native != nil`,
  `live.go:165`) are both PCM.
- (d) Confirmed (`transport.go:676-683`). a's native sink heard and b's PCM sink installed, b not yet heard, then Stop
  with the release held past its 2 s: no ledger, the track let go at the Stop, and no fault. At BASE (`native()` from
  a's DSD Details) a ledger, the track held, and at the deadline `engine: fault recorded: release_unconfirmed in entry
  0, 0 frames in: player: native release unconfirmed` before `:249`. In the other direction, a's PCM sink heard and
  b's native sink installed, that fault line prints now and did not at BASE.
- (e) Confirmed in the engine's state, by `TestOutputPlayDropsANoSinkReleaseAfterAResumesInstallation`, after
  `TestANoSinkReleaseAfterAResumesInstallation`: a's PCM sink installed and heard, b handed off, paused, a Resume of
  that pause held; b's installation through the wrapper, a native and a PCM row, then a no-sink release naming the
  Pause, read behind a's position reported after both and before the Resume answers: paused, `DeviceReleased` false,
  and a `diff` the case makes itself, while Play waits on a goroutine of its own, prints no `:257`; then playing. A
  plain `DeviceReleased` after the same installation is taken. At `bdd69fce` the native and PCM rows read the release
  taken and that `diff` printed `:257`. Of the two lines, `:184` (`session N: the pause let the device go`) is the
  wrapper's, printed before it passes any release on, one the engine then drops included, and `:257` (`engine: paused,
  the device released`) a `diff`'s of a snapshot alone. In this window `--keys` prints `:184` and never `:257`, at BASE
  as now: its loop reads keys and prints snapshots on one goroutine (`output_play.go:632-650`), which a space key's
  `eng.Play` holds until the Resume answers (`:695`), and a Resume that succeeds clears the release before it answers
  (`transport.go:1443`). So the case pins the engine's state, which no line of `--keys` shows here.

The help of `--pause-release` (`output_play.go:152`) says a pause holds the DAC that many seconds, which playback
already did not do at BASE for native DSD and DoP, held 30 s (`session.go:1458-1459`): pre-existing, left alone here.
Nothing here contradicts the tool's help (`output_play.go:93-136`), the nine `TestOutputPlay*` tests of
`output_play_test.go`, `TestOutputPlayForwardsReservations` or `TestPCMTracePins`.

### Red first

`bdd69fce`, the tests on BASE's wrapper, predicted in writing and observed:

```text
=== RUN   TestOutputPlaysEventWrapperForwardsEveryEngineCapability
=== RUN   TestOutputPlaysEventWrapperForwardsEveryEngineCapability/source
    output_play_events_test.go:553: playEvents neither forwards engine.CurrentOccurrenceEvents (CurrentOccurrence) nor exempts it: the backend asserts it on the wrapper, so bridge output play's engine never hears it
    output_play_events_test.go:553: playEvents neither forwards engine.NativePlanEvents (NativePlan) nor exempts it: the backend asserts it on the wrapper, so bridge output play's engine never hears it
    output_play_events_test.go:553: playEvents neither forwards engine.NativeReleaseEvents (Retiring) nor exempts it: the backend asserts it on the wrapper, so bridge output play's engine never hears it
=== RUN   TestOutputPlaysEventWrapperForwardsEveryEngineCapability/runtime
    output_play_events_test.go:573: playEvents takes no engine.NativePlanEvents: what the backend reports through it never reaches bridge output play's engine
    output_play_events_test.go:573: playEvents takes no engine.CurrentOccurrenceEvents: what the backend reports through it never reaches bridge output play's engine
    output_play_events_test.go:573: playEvents takes no engine.NativeReleaseEvents: what the backend reports through it never reaches bridge output play's engine
--- FAIL: TestOutputPlaysEventWrapperForwardsEveryEngineCapability (0.01s)
    --- FAIL: TestOutputPlaysEventWrapperForwardsEveryEngineCapability/source (0.01s)
    --- FAIL: TestOutputPlaysEventWrapperForwardsEveryEngineCapability/runtime (0.00s)
FAIL
FAIL	github.com/acoseac/1-bit-bridge/cmd/bridge	0.025s
FAIL
```

There too `TestOutputPlayPrintsARetiringReportAsItsOrdinaryEvents` failed (no `NativeReleaseEvents`),
`TestOutputPlayForwardsTheInstallationToItsEngine` failed (the wrapper took no `CurrentOccurrenceEvents` and printed no
installation), `TestOutputPlayDropsANoSinkReleaseAfterAResumesInstallation` failed in its three rows (native and PCM:
the release taken and `:257` printed; the plain release: the missing capability alone), and
`TestOutputPlayFaultsANativeStartThatFailsAsServeDoes` failed in the tool's plan-alone row, its other three passing. At
`717f1990` all passed, beside cmd/bridge's four source guards (`TestNoDocblockNamesAnotherDeclaration`,
`TestEveryCitedTestNameExists`, `TestNoBlankKeepers`, `TestEveryBackgroundGoroutineDrainsOnCleanup`) and every
`TestOutputPlay*`; under `-race`, twenty runs each passed.

### Controls

From `717f1990`, each predicted in writing, applied exactly once, the five new tests run, the file put back by
`git checkout --` (a probe file removed), the five green again and `git status --porcelain` empty after each:

- K1, `CurrentOccurrence` deleted. Deleted alone it does not build (`go vet` through an overlay: the `playback` import
  "imported and not used"), so the control took that import with it. Both census halves failed, as did the wiring
  test and the three (e) rows; the rest passed.
- K2, `NativePlan` deleted: both halves, and the tool's plan-alone row of the start test.
- K3, `Retiring` deleted: both halves, and the print test.
- K4, `CurrentOccurrence` printing and forwarding nothing: the runtime half, and the native and PCM (e) rows.
- K5, `Retiring` forwarding and printing nothing: the print test alone, for each of its four kinds.
- K6, `Retiring`'s fallback removed: the runtime half alone (the bare `Events` got no Audible, Position or Fault).
- K7, `Retiring` passing the report on twice: the runtime half alone.
- K8, an exemption of an interface the engine does not have: the source half alone.
- K9, an exemption of `CurrentOccurrenceEvents`: both halves.
- K10, a probe file giving the engine a seventh capability: the source half alone, naming it and its missing runtime
  case.
- K11, a probe file in playback asserting `engine.Events`: the source half alone.
- K12, a probe file in playback asserting `engine.NativeLifecycle`, which `*events` does not take: everything passed.

### Version

None. `git diff --name-only --no-renames 3551e207 HEAD` lists `cmd/bridge/output_play_events_test.go`,
`cmd/bridge/output_play_print.go`, `ops/History-rules-player.md` and this record, none of them a path
`version_gate.go`'s `GuardedPaths` or `guardedPrefixes` names; `qualificationVersion` stays 68.

### Still open

`playTee` embeds `playBackend`, which takes no `engine.NativeLifecycle`, so in the tool `e.be.(NativeLifecycle)` is
false (`transport.go:741`, `native.go:263`): a native release goes through the plain `Release`, the backend making its
own token (generation 1, Immediate, `session.go:1925-1926`). A navigation's release there plays no TrackChange (the
accepted prefix and its tail), `escalateRetiring` escalates nothing, and a release the engine takes for native while
the backend holds no native sink gets no cutoff, so its report crosses the ledger unbounded. Out of scope here, and a
follow-up for the backlog.

### Runs

Linux amd64, Go 1.27.5, tags `ts_omit_webclient,ts_omit_debugeventbus`, TMPDIR on disk. At `717f1990`: the five new
tests and every `TestOutputPlay*` beside cmd/bridge's four source guards; the five with three neighbours under
`-race`, `-count=20`; the controls; the traces. The gate's results, on this record's commit, are the PR's.

### Round 2

On `0ef2b737`, one commit, three corrections.

**The installation line.** It said the installed sink "holds the DAC", which the callback does not establish: playback can
report a paused sink's own release before that sink's installation (`release_before_current_occurrence`,
`native_integration_test.go:4880-4913`: the installation held until the adopted node has closed on its own release and
the owner has taken it), and the engine keeps that release (`events.go:146`). The line and its method's comment now say
the session, the occurrence and the sink installed, native DSD, DoP or PCM; the release lines say whether the device is
held. `TestOutputPlaysInstallationLineSaysOnlyWhatWasInstalled` sends a pause's release naming occurrence 9, then 9's
installation, for a nil, a native DSD and a DoP plan, and wants one installation line naming the session, the
occurrence and the sink, and no `holds the DAC`. Red in its own run before the change:

```text
$ go test -tags ts_omit_webclient,ts_omit_debugeventbus -count=1 -v -run ^TestOutputPlaysInstallationLineSaysOnlyWhatWasInstalled$ ./cmd/bridge/
=== RUN   TestOutputPlaysInstallationLineSaysOnlyWhatWasInstalled
=== RUN   TestOutputPlaysInstallationLineSaysOnlyWhatWasInstalled/pcm
    output_play_events_test.go:757: the installation printed ["12:00:00.000 session 4: occurrence 9 (entry 2, b.dsf) installed: its PCM sink holds the DAC"], want the one line "12:00:00.000 session 4: occurrence 9 (entry 2, b.dsf) installed: its PCM sink"
    output_play_events_test.go:760: after a release its sink made, the installation claims the sink holds the DAC:
        12:00:00.000 session 4: the pause let the device go
        12:00:00.000 session 4: occurrence 9 (entry 2, b.dsf) installed: its PCM sink holds the DAC
=== RUN   TestOutputPlaysInstallationLineSaysOnlyWhatWasInstalled/native_dsd
    output_play_events_test.go:757: the installation printed ["12:00:00.000 session 4: occurrence 9 (entry 2, b.dsf) installed: its native DSD sink holds the DAC"], want the one line "12:00:00.000 session 4: occurrence 9 (entry 2, b.dsf) installed: its native DSD sink"
    output_play_events_test.go:760: after a release its sink made, the installation claims the sink holds the DAC:
        12:00:00.000 session 4: the pause let the device go
        12:00:00.000 session 4: occurrence 9 (entry 2, b.dsf) installed: its native DSD sink holds the DAC
=== RUN   TestOutputPlaysInstallationLineSaysOnlyWhatWasInstalled/dop
    output_play_events_test.go:757: the installation printed ["12:00:00.000 session 4: occurrence 9 (entry 2, b.dsf) installed: its DoP sink holds the DAC"], want the one line "12:00:00.000 session 4: occurrence 9 (entry 2, b.dsf) installed: its DoP sink"
    output_play_events_test.go:760: after a release its sink made, the installation claims the sink holds the DAC:
        12:00:00.000 session 4: the pause let the device go
        12:00:00.000 session 4: occurrence 9 (entry 2, b.dsf) installed: its DoP sink holds the DAC
--- FAIL: TestOutputPlaysInstallationLineSaysOnlyWhatWasInstalled (0.00s)
    --- FAIL: TestOutputPlaysInstallationLineSaysOnlyWhatWasInstalled/pcm (0.00s)
    --- FAIL: TestOutputPlaysInstallationLineSaysOnlyWhatWasInstalled/native_dsd (0.00s)
    --- FAIL: TestOutputPlaysInstallationLineSaysOnlyWhatWasInstalled/dop (0.00s)
FAIL
FAIL	github.com/acoseac/1-bit-bridge/cmd/bridge	0.011s
FAIL
exit=1 elapsed=9.9s
```

Green after it, beside `TestOutputPlayForwardsTheInstallationToItsEngine`, which now wants `installed: its PCM sink` and
no `holds the DAC`.

**The held Resume.** The (e) bullet above and the case's comment now say which line is the wrapper's and which a
`diff`'s, that the case pins the engine's state, and that `--keys` shows only the wrapper's line in that window; (a) to
(d) are labelled a trace sampled after each step.

**The census.** It read an embed only by a name of the engine's own (an `*ast.Ident`), so an interface embedding an
imported one read with no methods, `takenByEvents` was false, and an assertion of it in playback passed as one of an
interface `*events` does not implement; an alias to an imported interface was not read at all. `interfaceResolver` now
follows an embed, an alias and a type defined over another into the package that declares them, the engine or one it
imports, found by `go/build` from the engine's directory and parsed with `go/parser`, CRLF made LF. A type-set term makes
a constraint, which is no capability. What it cannot resolve leaves the interface unread, which fails the source half
with its reason, and an assertion of an unread interface no longer passes as one `*events` does not implement. It
catches the shapes its probes prove and no others (the scope, under the next heading). The
control, one probe that compiles in both trees: in `internal/player/engine`,
`type ProbeStringer interface{ fmt.Stringer }`, a temporary `func (v *events) String() string` and
`var _ ProbeStringer = (*events)(nil)`; in `internal/player/playback`, an assertion of `engine.ProbeStringer`. At
`0ef2b737`, in a detached checkout:

```text
$ go test -tags ts_omit_webclient,ts_omit_debugeventbus -count=1 -v -run ^TestOutputPlaysEventWrapperForwardsEveryEngineCapability$ ./cmd/bridge/
=== RUN   TestOutputPlaysEventWrapperForwardsEveryEngineCapability
=== RUN   TestOutputPlaysEventWrapperForwardsEveryEngineCapability/source
=== RUN   TestOutputPlaysEventWrapperForwardsEveryEngineCapability/runtime
--- PASS: TestOutputPlaysEventWrapperForwardsEveryEngineCapability (0.01s)
    --- PASS: TestOutputPlaysEventWrapperForwardsEveryEngineCapability/source (0.01s)
    --- PASS: TestOutputPlaysEventWrapperForwardsEveryEngineCapability/runtime (0.00s)
PASS
ok  	github.com/acoseac/1-bit-bridge/cmd/bridge	0.025s
exit=0
```

With this commit's census:

```text
$ go test -tags ts_omit_webclient,ts_omit_debugeventbus -count=1 -v -run ^TestOutputPlaysEventWrapperForwardsEveryEngineCapability$ ./cmd/bridge/
=== RUN   TestOutputPlaysEventWrapperForwardsEveryEngineCapability
=== RUN   TestOutputPlaysEventWrapperForwardsEveryEngineCapability/source
    output_play_events_test.go:702: playEvents neither forwards engine.ProbeStringer (String) nor exempts it: the backend asserts it on the wrapper, so bridge output play's engine never hears it
    output_play_events_test.go:702: the runtime half has no case for engine.ProbeStringer
=== RUN   TestOutputPlaysEventWrapperForwardsEveryEngineCapability/runtime
--- FAIL: TestOutputPlaysEventWrapperForwardsEveryEngineCapability (0.03s)
    --- FAIL: TestOutputPlaysEventWrapperForwardsEveryEngineCapability/source (0.03s)
    --- PASS: TestOutputPlaysEventWrapperForwardsEveryEngineCapability/runtime (0.00s)
FAIL
FAIL	github.com/acoseac/1-bit-bridge/cmd/bridge	0.039s
FAIL
exit=1
```

The probe removed, both halves passed, and the status held only this commit's files. Three more probes, predicted and
observed, failed the source half alone, each naming its interface: an alias `= fmt.Stringer` and a type defined as
`fmt.Stringer`, each with the temporary `String` and neither asserted in playback, and an interface embedding an
instantiation, `probeGeneric[int]`, which the census could not read whole then; it now reads it as `probeGeneric`,
whose `Get` `*events` does not declare, and passes it (under the next heading).

The gate reruns K1 from this commit, its mutation `playEvents.CurrentOccurrence` deleted with the `playback` import
only it uses (deleted alone it does not build): both census halves are to fail.

Left to one follow-up: the shapes the census does not cover (examples under the next heading) and `playTee` taking no
`engine.NativeLifecycle`.

Runs as above: the new case red, then green beside every `TestOutputPlay*` and cmd/bridge's four source guards; the
probes. The gate's results, on this commit, are the PR's.

### Round 3

"B1245: the census reads parenthesized types and instantiations", on `96a726a9`; the test file alone changes.

`typeBase` takes a type's parentheses and type arguments off, where the resolver reads a declared type and an embedded
term. A parenthesized type is the type it wraps. An instantiation, of one argument or more, takes its base's kind: a
base interface it reads gives its methods, with no reason; a base it cannot read leaves the interface unread, its reason naming the
instantiation only where `ref` could not resolve the base; where it did, the reason met inside that base stood alone, until LOWS31
(`instantiation`, `dd9a26bf`) named the instantiation there too; a base that is no interface is none when declared, and a type term, so
a constraint, when embedded;
a base constraint is a constraint. A union or a `~` term stays a constraint. The brief's `interface{ (~int | ~int64) }`
is no Go (go/parser: "expected type, found '~'"), so its control parenthesizes the terms: `~(int) | ~(int64)`.

Verdicts, at `96a726a9` then with this commit's census (generic `G1`, `G2`, `Box`, `C` in a temporary package):
- (a) `ProbeParen = (fmt.Stringer)`: passes, dropped; then fails, a capability playback does not take.
- (b) `ProbeG1Alias = b1245probe.G1[int]`: passes, dropped; then fails likewise.
- (c) `ProbeG2Defined b1245probe.G2[int, string]`: passes, dropped; then fails likewise.
- (d) `ProbeEmbedsNamed interface{ ProbeG1Alias; ProbeOwn() }`: passes, dropped; then fails likewise, both methods named.
- `ProbeUnion` and `ProbeParenUnion`: no line at either; read `aConstraint`, no reason.
- `ProbeCount (int)` and `ProbeBoxAlias = b1245probe.Box[int]`: no line at either; read `notInterface`, no reason.
- `ProbeCAlias = b1245probe.C[int]`: no line at either; read `aConstraint`, no reason.
- (f) `ProbeInline interface{ b1245probe.G1[int] }`, alone: fails unread ("embeds b1245probe.G1[int]"); then fails as
  a capability.
- `ProbeParenTerm interface{ (int) }`, an extra, alone: fails unread, a constraint misread; then passes, a constraint.
- The earlier probes again: `ProbeStringer`, the alias and the definition still fail; `probeGeneric[int]` now passes.

Scope: the census catches the shapes this part and the census paragraph above name, which these probes prove, and no
others. Shapes it does not cover include, as examples and not a full list: a constraint's other terms, uninstantiated
generic declarations, files with cgo, matching methods by name, build-constrained files read together, parenthesized
or composite assertions, promoted methods, dot-imports, and assertions through an alias or a helper. They are the
follow-up item's.
