## 2026-12-08 — B1174F7: the dsd-test harness keeps each pause release's origin

From main 824d8c69 (0b5009e8 and two commits that touch none of these files). c9317d17 takes 4489ea21's two test
files, 089e0975 the forwarder (6e2da6fc), 922c3ec9 the version (5a6cc8ab's line and pins); then the records.

### The defect

`lifecycleBackend.Start` makes `lifecycleEvents` the session's Events in every backend-lifecycle and transition run.
It embeds `engine.Events` and adds six methods, none of them `DeviceReleasedFrom`, so it hides
`engine.ReleaseOriginEvents`: the reporter's `releasedFrom` sends the session-only `DeviceReleased`, which the
engine takes for whichever Pause is under way or paused (`onDeviceReleased`), so the harness could credit an earlier
Pause's release to a later one (output play's printer forwards it; serve passes the engine's Events). T3: the
next-pause rows of `TestDeviceReleasedBeforePauseReply` waited on the fake's count of the second Pause, recorded
before its hook stores the origin, and admitted a second origin of 0, whose late release passed by the legacy rule.

### The fix

`lifecycleEvents.DeviceReleasedFrom`: to events that take the origin, the session, the origin and the source
unchanged and once, a source of zero included; to events that take none, one `DeviceReleased`. It credits no action:
`released` stays `NoteReleased`'s. The engine rows read the second origin once its hook has stored it (a channel the
hook closes) and require two distinct, nonzero origins before any release.

### Red first

Each predicted in writing (`-count=1 -v`). At 824d8c69, the second origin left unstored, both next-pause rows
passed: the vacuous green. On c9317d17 `TestLifecycleEventsReleaseOrigin` failed with one line, for events that take
the origin: delivered `[{s:7 origin:0 source:0} {s:7 origin:0 source:0}]`, want `[{s:7 origin:3 source:11} {s:7
origin:5 source:0}]`. The engine rows passed (their production half is on main); unstored as before, both failed,
"pause origins 3 then 0; want two, distinct and nonzero, before any release"; with the hook's close above its store
and the pending row's store held until both origins were read (the old count wait's order, made certain), the
pending row failed alike and the completed one passed.

### Controls

On 922c3ec9, each predicted in writing, its anchor counted once, restored by checkout and green again: the forwarder
removed failed as red first did; the zero source dropped (`ok && source != 0`) delivered the second release as `{s:7
origin:0 source:0}`; the legacy release dropped delivered `[]` to events that take no origin; `NoteReleased`'s
credit removed failed `TestNativeIntegrationDoPBackendLifecycle` under the native overlay and `-race` at 30 s, "the
scenario never reached the DoP pause's release at 30 s; it last saw [pause]"; a zero source credited atop the
forwarder panicked at the second release (session 7, origin 5, source 0), the test's decorator holding no evidence.
A release no sink held sends no note, so only that control shows the forwarder credits none there.

### The version

The harness is guarded: on 089e0975 the version gate answered "guarded code changed without qualificationVersion
increase (60 -> 60)"; on 922c3ec9 it and `TestQualificationRunbookVersion`'s five pins passed. 5a6cc8ab's version 61
never merged, and the harness's reader never compares a report's `BuildSHA` with its build: the parked branch's
runbook (4c6d1fea) says its Version 61 ran no hardware check, so no version-61 record names evidence.

### What stays open

E and C4 are backlog B1233, with three pause-alignment orders open there: V-3's two (a Play before the first
alignment Pause; a Play before a captured rearm runs) and V-4's forced order (a stale Pause restoring an older
deadline after a newer one). F4, the engine's release-source tracking, is B1234.

### Verification

Linux amd64, Go 1.27.3, the standing tags: the pinned gofmt listed none of the four Go files; with the records
staged, `make docs-check` and cmd/bridge's citation and docblock guards passed. This record's own commit's gate is
with its PR.
