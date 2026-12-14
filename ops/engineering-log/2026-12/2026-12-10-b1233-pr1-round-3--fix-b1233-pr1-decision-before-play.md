## 2026-12-10 — B1233 PR 1: a panicked writer's cleanup keeps its typed cause

### The defect
A paused writer that panics and whose close then fails keeps the panic and the close in its result and the close alone in its cleanup (`sink_dsd_writer.go`). `cleanedLocked` published the cleanup alone, so the decision, a Resume that collects the cleanup and the faults built from `releaseErr` carried the close and not the panic, and a typed close could take the fault's reason: `alsapcm.ReasonOf` reads the first `*alsapcm.Error` it finds.

### The fix (5eac073b)
For a native output whose result's `ReasonOf` is `ReasonPanicked`, `cleanedLocked` joins that panic, the `*alsapcm.Error` read there, once and ahead of the cleanup, unless the cleanup already holds that same value (a close that panicked): `errors.Is` with the pointer, which compares by identity, `*alsapcm.Error` having no `Is` method; never the `ErrPanicked` sentinel, so a writer panic beside a close panic is still added; never the whole result, which holds the close the cleanup holds. Earlier contents of `releaseErr` keep their place, and an earlier typed one still answers `ReasonOf` first.

### Reds and pins (`TestNativeIntegrationPreparedDSDActivationAcrossPublication`, native DSD, `-race`, 20 of 20)
`a_writer_panic_and_a_failed_close_before_the_decision`, its close a typed `ReasonDisconnected` error, wants the Play's answer to wrap the panic, the unconfirmed release and the close, the close's words once, and its `ReasonOf` the panic's: red at 8f67efbd at ended's check (the answer the cleanup alone, the fault `disconnected`), green at 5eac073b (the fault `backend_failed`, recorded by `openFailed`). `a_close_only_panic_at_the_decision`, the close alone panicking at the pause's due, wants that panic once in the Play's answer: green at both.

### Controls (at 5eac073b, each restored, `git diff --exit-code` clean after each)
Each ran `go test -tags ts_omit_webclient,ts_omit_debugeventbus -count=1 -run '^(TestNativeIntegrationPreparedDSDActivationAcrossPublication|TestNativeIntegrationInstallationResume)$' ./internal/player/playback -watchdog=20s` with the native-integration overlay. The cleanup joined alone again: the panic leaf alone, red at ended's check, no `ErrPanicked`. The whole result joined: that leaf alone, red at ended's check, the close's words twice. The cleanup ahead of the panic: that leaf alone, red at its `ReasonOf` check (`disconnected`). The `ErrPanicked` sentinel in place of the value: nothing red, as predicted, since no leaf has a writer panic beside a close panic, the one case the two tell apart.

### Left out
The panic with its close still in flight when the waking Resume reads its refusal: the cleanup is empty there, so the Resume answers the fault's detail (`resumeRefusedLocked`), the panic's words without its typed reason, before this fix and after it. Its leaf, red on both sides, is not in the tree; the residual is its own item. A close that finishes before that read is collected again by the Resume and takes this fix.

### Gates
Run on this branch's final head, which holds this entry: the test function under `-json`, the new leaves at `-count=20`, `internal/alsapcm` and `internal/player/playback` (with the overlay) at `-race -count=20`, the qualification checks, the citation guard, docs-check, the pinned gofmt and `make vet test build-all`. Their results are the PR's.
