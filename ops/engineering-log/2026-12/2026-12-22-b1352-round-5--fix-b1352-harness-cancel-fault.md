## 2026-12-22 — B1352 round 5: the refused-Resume cases take their fault from a cancelled activation check

The fifth round on `fix/b1352-harness-cancel-fault`, from dcbbdfe8, where main was merged in (`ops/engineering-log/2026-12/2026-12-22-b1352-merge--fix-b1352-harness-cancel-fault.md`). It repairs tests: no production file changes, and `qualificationVersion` stays 77. Lines are at the branch's head; one given with no file is `cmd/bridge/output_dsdtest_integration_test.go`'s, `playback` is `internal/player/playback` and `alsapcm` is `internal/alsapcm`. The integration tests run on the overlay `scripts/native-integration-overlay.py` writes, which drops the file's build-tag line, so a run reports each line one lower. A helper's failure is cited at its caller's line.

### What was red

`TestNativeIntegrationRefusedResumeSurvivesStop` and both leaves of `TestNativeIntegrationQueuedRefusalSurvivesStop` waited 30 s for a fault at the DoP sink's open, and failed. They got that fault from a Pause that cut the open's prefill. Since B1265, which the merge brought in, such a Pause keeps its run (`keepCutPrefill`, `playback/native.go:401`) and no fault is selected. The product is right; the cases were out of date.

### The new trigger

The DoP sink's check after open, `DSDConfig.Check`, runs at the open and again inside the activation, before a frame is given (`alsapcm/sink_dsd_writer.go:259`). `refuseActivation` (`:2112`) holds that second call at a gate, where `requireHeldActivation` (`:2137`) finds the node open, PREPARED and given nothing, its activation unanswered. The reporter is parked, a Pause is sent, and the engine shows Paused with no fault. Let go, the check asks the run's own and then answers an error that wraps `context.Canceled`. The paused sink keeps its node, `openFailed` (`playback/producer.go:839`) selects the refusal as the open's fault, and the Resume is refused with `ReasonBackend`, the cancellation in its chain.

What the two cases require of the stop, the release, the exit and the report is unchanged, each in its own order, and the queued case still requires `context.Canceled` in the held reply (`:2390`). `refusedResumeWant` (`:2333`) is the new refusal as the run printed it. The 300 ms prefill and the taking back of the DAC's time went with the old trigger, which alone needed them.

### Results

On Linux with Go 1.27.5 and `-race`, the overlay made again for every run:

- At dcbbdfe8 the three leaves failed at "never saw the open's fault selected". The "Native backend integration" step, which CI had not reached, passed: 35 tests.
- With the repair each leaf passed 20 of 20, and the "Real-sink native harness integration" step passed: 30 tests, every name in its loop among them.

Both steps run again on the branch's final head, which holds this entry; their results are the PR's.

### Negative controls

Each was predicted in writing before it ran, made alone on the committed repair, run five times a leaf and restored from HEAD, the tree clean and the leaves green on a new overlay after it. Every run matched its prediction.

| Control | Mutation | Red |
|---|---|---|
| K1 | the teardown does not join the decided refusal (`cmd/bridge/output_dsdtest_backend.go:253`) | both queued leaves at `:2412`: the refusal is gone from the lifecycle's result and from the report, and the run exits 0 with nothing said, or 1 with the release diagnostic alone where the close fails. The other case passes, since its loop returned the refusal itself |
| K2 | `withoutNativeCancellation` loses its `ReasonBackend` case (`cmd/bridge/output_dsdtest_input.go:233`) | all three lose the refusal: the first case at `:2275` and `:2281`, the queued leaves at `:2412`, the release diagnostic kept where the close fails. The filter keeps an error with no cancellation in it, so this shows the cause is one |
| K3 | the check, let go, gives the run's own answer (`:2128`) | the fault is still selected, but it is now the sink's fence against the Pause, "native activation fenced", which is no cancellation: the first case at `:2281`, the queued leaves at `:2391` |

### Not shown

The cancellation is injected. No route a run takes today is shown to refuse a Resume with one: the route an earlier reading found, the Pause's cut (`ops/engineering-log/2026-12/2026-12-11-b1233-fu-round-2--fix-b1233-fu-leafd-pr1fu.md:38`), is the one B1265 closed. So these cases hold the filter's rule, that a backend refusal is kept whatever its cause; they do not show a DAC bringing one about. K3's fault is the gap B1265's record leaves open, a Pause that comes between an activation's request and its admission. No hardware was used.
