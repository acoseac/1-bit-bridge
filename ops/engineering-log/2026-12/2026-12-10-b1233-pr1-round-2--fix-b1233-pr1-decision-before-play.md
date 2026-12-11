## 2026-12-10 — B1233 PR 1: a drop or a re-plan ends a Play's wait on b's decision

### What was found beside 79a97034
A drop of b (`dropLocked`) and a reconciliation that revokes an activating b (`dsd_policy.go`) drained b under the session's lock and left it undecided, so a Play waiting on b's decision waited on until the decision itself ended, which an activation check stalled in its refresh of the policy holds back. A paused writer that panicked and whose close failed published its cleanup alone (`cleanedLocked`): the decision, a Resume and the faults built from `releaseErr` carried the cleanup, not the panic. And the producer's last drain (`Finish`) can cut a Play's prefill, which PR 1 might have made more frequent.

### The fix (47bb545e)
`dropLocked` and the reconciliation end b's undecided state beside its drain (`endUndecidedLocked`): the Play goes on at once and finds b drained. Nothing else changed in production; the panic's change was set aside (below).

### Reds and pins (native DSD, 20 of 20 each)
At 53b59f43, the tests alone: a delete and a re-plan of b while a Play waits on its decision, held at its activation check, red at their undecided check (b drained, `undecided` true, `decided` open); green at 47bb545e. The pause leaf, which now holds b's installation and requires b undecided there, and `TestNativeIntegrationInstallationResume`, now in a bubble, green at both.

The panic's two leaves were run in the tree before 53b59f43 and not committed. A writer panic with a failed close before the decision: red at the Play's answer (the cleanup alone, no `ErrPanicked`), as predicted. Its pin, the same panic with the close in flight at the decision, was predicted green and was red: the waking Resume answers the fault's detail (`resumeRefusedLocked`), so the Play carries the panic's words and not its identity, on both sides. That red set the panic's change aside. Overlaid on 47bb545e, the change (the panic's `*alsapcm.Error` joined once, ahead of the cleanup) passed the first leaf 20 of 20, its one fault `backend_failed`, recorded by `openFailed` with the close's words once, and left the pin as it was.

### Controls (at 47bb545e, each restored, the tree clean after each)
Without `dropLocked`'s end: the delete leaf alone, at its undecided check. Without the reconciliation's: the re-plan leaf alone, likewise. With the pause read at the activation's entry: the pause leaf alone, at the held installation (b decided, no step: the adapter's `activate` returns before its step for a paused sink). With the Resume's wait removed and its waiting step kept: the installation-resume test at its first check (steps `waiting`, `resume`) and six of the eight waiting leaves; the release leaf and the judgment-wait leaf, predicted red, stayed green: each reads b's bytes once after the waiting record, which the mutation still writes before its sink call.

### The prefill cut by the last drain, measured
8827b013 (the seam alone) against 47bb545e, 100 runs a leaf a tree under `-race` in alternating blocks of 20, b the queue's last entry (106,304 one-bit frames at 2,822,400 Hz), nothing holding the producer, a run's class `cancelled` where the Play's error holds `write: cancelled`. A Play after b's installation in a pause taken during its decision: 23 cancelled against 11, the rest ok. A Play waiting on b adopted into a pause: 99 cancelled and 1 other against 14 cancelled and 1 other. The rule set before the runs: head's failures at most base's plus max(3, ⌈2√(base+head)⌉), head's others at most base's plus 2. Both leaves hold it: the last drain's cut is B1233 PR 2's.

### Gates
Run on this branch's final head, which holds this entry: the test function under `-json`, the new leaves at `-count=20`, `internal/alsapcm` and `internal/player/playback` (with the overlay) at `-race -count=20`, the qualification checks, the citation guard, docs-check, the pinned gofmt and `make vet test build-all`. Their results are the PR's.
