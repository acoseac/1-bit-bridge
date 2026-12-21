## 2026-12-21 — B1233 PR 2 round 4: the release of a revoked native installation

### The order

A paused session adopts b, a's native successor whose open was under way: the adoption resets `relFired` and stops the no-device timer (`currentLocked`). A Delete of b's entry before b submitted anything has the engine send a replacement Prepare naming c, and `dropLocked` revokes b's sink and marks it drained while it is the current sink. From then on nothing reported the pause's release: the reporter's sink case skips a drained current sink, and its no-device case needs `relFired`, which only `detach` arms again. With the pending Resume refused busy at its open of c, the session stayed paused with b the engine's holder; b's deadline, 30 s and the release's budget, recorded the release unconfirmed, and Play, PlayID, PlayIndex, Next and Previous were refused `release_unconfirmed` until a Stop, the device free or not. Round 3's `resume_refused_deadline` cleared that fence only by injecting `release(b)`.

### D1

`TestNativeIntegrationPausedRevoked`, in `playback/native_integration_test.go` and run through the native-integration overlay: the backend, the real sink over the fake kernel and the real engine, with manual ticks inside `synctest`. b is held at its open's note with the kernel held, the Pause taken and a Play's Resume held at its look; b is let go and installed, its producer held at its first write and its one live deadline taken; then the Delete, b's revocation required under the session's lock before the producer goes on. The rig records every release the engine's events are handed, with its session, origin and source, apart from its log, and holds one naming a source at a gate of its own. Predicted in writing, then at `-race -count=20` on commit 1 (a621f7b5, the test alone), red 20 of 20 as predicted: `revoked_release_reported` at :5659 ("releases []; want {s:1 origin:3 source:2 legacy:false} alone") and :5665 (the Play past b's deadline refused `release_unconfirmed`); `release_after_cleanup` at :5705; `newer_holder_kept` at its Fatalf, :5752, after quiescence, no timeout. Green 20 of 20: `failed_cleanup_unreported`, `not_revoked_unchanged` and `undecided_deletion_unchanged`. Lines are the overlay's, the source's less one.

### The fix

`dropLocked` records the revoked output when it is the current sink at that moment, paused, the pause's release unsent, with the Pause's sequence and origin (`relRevoked`, `relSeq`, `relOrigin`), an undecided output included. The reporter alone consumes it, ahead of the no-device case: once no sink is current, `closing` is zero, an occurrence waits between transports that is neither dropped nor stale, the session is not released, and b's sink is closed, its native life done, its result and its cleanup nil. It then reports `releasedFrom` with that origin and b's occurrence, once (`relSent`). Not while b is current: `closeOutput` marks a sink closed before its close returns, and the producer clears `cur` and publishes `between` only after the close's note. The record clears when stale (a newer Pause, a Resume, a release sent, a fault, a failed cleanup) and at the session's release; `detach` discards a matching one and arms its timed release as before; a dropped or stale `between` keeps it until the next transition; `!s.releasedLocked()` keeps a teardown's final report, whose events take no origin, from sending it. Production: 31 lines added and 4 removed in `session.go`, `reporter.go` and `producer.go`; `native.go` and the engine are untouched.

### Reds and pins

After the fix (1979117484c6) the six leaves pass 20 of 20, beside the engine's `TestPausedNativeInstallationDeleted`, `TestPausedPCMInstallationDeadline` and `TestAResumeAcrossItsPausesDeadline`, each 20 of 20. `newer_holder_kept` holds b's release at its gate until a Resume whose answer is held installs c: c's deadline survives it, the session paused and not released. `not_revoked_unchanged` keeps the sink's own release at its due, and `undecided_deletion_unchanged` the detach's timed release naming no sink.

### Controls

After commit 2, each predicted in writing, one change to `reporter.go` at a time, restored with `git restore --source=HEAD`, D1 20 of 20 green and the tree clean after each. (a) The report removed: commit 1's reds exactly, each 20 of 20. (b) Consumed at the revoke: `release_after_cleanup` at :5699 and :5702, a release while b's close was parked and at its close note, 20 of 20; `newer_holder_kept` at :5752 and `undecided_deletion_unchanged` at :5805 (the detach armed nothing) in 17 runs of 20, the reporter's step after the drop racing the test's next step, as predicted. (c) Naming no sink: :5659 with source 0 and :5665, the engine dropping it beside the Resume that saw b installed, :5705 and :5752, each 20 of 20. (d) The success condition and the fault and cleanup guards bypassed: `failed_cleanup_unreported` at :5736 with b's tuple recorded, 20 of 20, nothing else.

### Corrections

The pause rule in `.claude/rules/player.md` takes the revoked sink's release and its Don't; its sentence on a failed Resume's open, which the long form holds, leaves the line, and the file goes from 99,946 to 99,942 bytes. The long form takes the title and the Don't and holds round 4's paragraph. `resume_refused_deadline` notes that the playback stack now sends the release it injects.

### Version

qualificationVersion stays 72: no guarded file changed (`playback/native.go` untouched), and `scripts/qualification-version` exits 0.

### Gates

On this branch's final head, which holds this entry: D1 and the engine leaves at `-race -count=20`; the playback package at `-race -count=3` and the engine at `-race -count=20`; `TestPlaybackHoldsAnAligningSinkForALaterPause` at `-race -count=20`; the native overlay's three parents with no skip; `scripts/qualification-version`, `TestQualificationRunbookVersion` and `TestQualificationVersionGate`; `make docs-check`; the pinned gofmt; `git diff --check` from the base; `make fmt vet test build-all` after `go clean -testcache`. Their results are the PR's.

### Left open

Four orders go to a follow-up PR: a paused deletion at the installation's seam, a claim outstanding while c opens, a dropped replacement in the empty gap, and a no-device timer already running at the adoption; the fix keeps the conditions they test. A paused live seek is out of scope. `TestPausedPCMInstallationDeadline`'s doc still says an installation the chain no longer holds is taken only with no plan.
