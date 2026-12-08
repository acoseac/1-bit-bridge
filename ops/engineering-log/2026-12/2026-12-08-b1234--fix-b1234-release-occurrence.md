## 2026-12-08 — B1234: an installation keeps its own sink's release, and an earlier sink's confirms nothing

Branch `fix/b1234-release-occurrence`, from main `b24a8100` (after #1645 and #1646). Commits: `d6da4ce9`, the tests;
`c1e04663` and `647e9a6a`, the fix; `b34e13a1`, a budget move (player.md's ALAC packet-header entry to its long
form, `verify_moves.py` PASS); this record's, with the rule.

### The defect

The backend names the sink a pause's release comes from; the engine dropped that source and matched the release by
its origin, the session's pause, which every sink shares. The producer reports an installation and the reporter,
another goroutine, the release: an adopted native successor's own release reported first was cleared by its native
or class-changing installation, which armed a fresh deadline, and the release, sent once, never came again
(unconfirmed at 32 s, the node closed). A release of another sink, or of none, confirmed the installed one, taken by
a pending Pause whatever sink it named and committed with its answer, or by the paused session: released, with no
deadline, while that sink held its node.

### The fix

A Pause's call carries the source with the release it holds, its answer commits both, and the session keeps it
beside the occurrence installed last (`holder`). A paused session's native or class-changing installation keeps a
confirmed release only when its source is the occurrence installed, else clears it, arms its deadline and marks the
step touched, so its own snapshot says so; the same installation drops a release a pending Pause carries for another
sink or none; a release naming an occurrence installed before the holder is dropped (IDs are minted in hand-off
order; only a seek session's first occurrence reuses one). Production: 49 lines. What was rejected and what is left
alone are in the rule's long form (`ops/History-rules-player.md`).

### Red first

`d6da4ce9` adds ten rows to `TestDeviceReleasedBeforePauseReply`, each sending its Pause's real origin, and
`release_before_current_occurrence` to `TestNativeIntegrationPreparedDSDActivationAcrossPublication`, whose rig now
records a current occurrence once passed on. On main's code, predicted in writing and observed: both "its sink's"
rows ("installed after the release, past its deadline: paused, device released false, unconfirmed true"),
`install_during_pause_reply/{other_source,zero_source}`, `late_A/{pending,paused}`, the snapshot row and the
integration row ("installation lost the adopted sink's confirmed release") failed; the other rows passed. At
`c1e04663` both "its sink's" rows and the integration row passed, the rest as before; at `647e9a6a` all passed.

### Controls

From `647e9a6a`, each predicted in writing, its anchor counted once, both selectors run, its file restored by
`git checkout --`, both green again and the tree clean: the paused branch's own-source exception dropped (both "its
sink's" rows and the integration row failed); the pending call's drop removed (`other_source`, `zero_source`); the
holder check disabled (`late_A/pending`, `late_A/paused`); the Pause's answer committing no source
(`its sink's, during the reply` alone); the step's `touched` removed (the snapshot row alone). Zeroing the source of
every release of origin 0 left every row green: each sends its Pause's real origin.

### Version

None: no path the qualification guards changes (`version_gate.go`: no engine file, and not
`native_integration_test.go`); the version check passed on `b34e13a1`.

### Still open

B1228, B1233 and B1245.

### Runs

Linux amd64, Go 1.27.3, tags `ts_omit_webclient,ts_omit_debugeventbus`, TMPDIR on disk. On `647e9a6a` both
selectors, `internal/player/engine` and the overlay's `internal/player/playback` passed once each; the gate's
results, on this commit, are the PR's.
