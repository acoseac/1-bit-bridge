## 2026-12-21 — B1233 PR 2 round 3: a native installation of a removed occurrence during a pending Resume

### The order

A native activation posts its installation, with its plan, before its first write, so b, activated as a Resume unpauses a's native session (the pause release a minute, a paused at 0 and due 32 s), can reach the owner after a Delete took its entry out of the chain, the Prepare after a naming c and held. Round 2 takes the installation of a removed occurrence only with no plan, so the owner refused b's: the Resume stayed unmarked, and the release of no sink naming a's Pause, decided before the installation and posted after it, was taken, B1255 dropping one only once the pending call has seen an installation. The device read released and a's deadline stopped, and with the Resume begun at 31 s the fence set at 32 s was cleared, so a Next or a PlayID was admitted while b held its node.

### D1

`TestPausedNativeInstallationDeleted`, predicted in writing before any run, at `-json -race -count=20` on commit 1 (43476be6, the test alone) and in an export of main (b98292183a1d) with the file copied alone: main and the head agreed leaf by leaf, their messages and logged looks identical. Red 20 of 20: `resume_answers_late` at :236 and `resume_refused_deadline` at :265, "paused, released true, unconfirmed zero, holder 1 (native true), due -1ns"; `next_between` and `playid_between` at :289, "releasing, released false, unconfirmed zero", the command admitted with no fence. Green 20 of 20: `resume_times_out` and `pending_pause_refused`. The release is main's as much as round 2's, so D1 decided the fix.

### The fix

`handle`'s `evCurrentOccurrence` (`events.go`) also takes the installation of a removed occurrence with a plan while the session's pending call is a Resume, under round 2's bounds: the current session, its ID above `base`, at most `nextOcc` and above the holder's. The installation's body is unchanged: b holds, the Resume is marked installed, so the no-sink release confirms nothing, and b owes its own deadline from the step: 37 s for a Resume begun at 5 s, the Resume then playing on, timing out and releasing, or refused, b fenced at 37 s and a's stopped expiry changing nothing after it; 64 s for b installed at 32 s behind the fence, which stands, a Next or a PlayID refused until b's own release clears it and admitted then. No entry comes back to the chain and no plan is published (`onNativePlan` finds no occurrence to give it to); no field, timer, message or margin is added. A pending Pause takes no such installation, before its answer or after it.

`currentNative` is decided as before b moved, read with b off the chain (`s.native()`): the session's class drives the occurrence budget's reservation at a hand-off (`handOff`), a native release's retiring ledger, its mode and the backend's dispatch (`releaseSession`), and the pause release (`effectivePauseRelease`). Taking the installed occurrence's class, as the assignment did, would make a PCM session native once a native b is taken behind a PCM a. `pcm_predecessor`, on a `nativeRecorder` that opts into the budget, pins the class kept: the hand-off after c charges nothing, and the Next asks the plain Release with nothing retiring.

### Reds and pins

Predicted in writing before commit 1: the four reds and two greens above, and three leaves green at commit 1 and after the fix: `pcm_predecessor` (b refused at commit 1, taken for the release alone after the fix, the class and the calls the same), and two PCM pins, `base_plus_one` (in a seek's session the base refused and base+1 taken, a deadline armed for base+1 alone) and `redundant_expiry_after_fence` (b due at 124 s behind the 62 s fence, its expiry moving neither the fence nor the generation). After the fix (0b52d6a4) all nine leaves pass 20 of 20, beside `TestPausedPCMInstallationDeadline` and `TestAResumeAcrossItsPausesDeadline`, and the whole engine at `-race -count=20`.

### Controls

After commit 2, each predicted in writing, one change to `events.go` at a time on the clean committed head, at the leaves (`-json -race -count=20`), restored with `git restore --source=HEAD`, the tree clean and the head unchanged, the leaves 20 of 20 green after each. (a) The native branch dropped, round 2's nil plan alone: the four commit-1 reds, byte for byte, at :236, :265, :289 and :289, each 20 of 20, nothing else. (b) The removed entry appended to the chain on the acceptance: `held`'s check of a then c with no plan failed at :236, :265, :289 and :289, "3 in the chain", each 20 of 20, nothing else; `pcm_predecessor` passed, its reconciliation dropping the appended entry at c's Prepare.

### Corrections

The rule on installations (`.claude/rules/player.md`) takes a removed occurrence's installation if handed off by its session after its holder, and PCM or during a pending Resume for the release alone, its Don't reworded; the rules file stays 99,946 bytes. The long form takes the title, names a native plan's outside a pending Resume in round 2's paragraph and its left case, and holds round 3's paragraph. A citation of `playback/native.go:298-303` for the pause's deadline names the engine's `native.go:298-303` (`armPauseDeadline`).

### Version

qualificationVersion stays 72: the change is `internal/player/engine` alone, outside the qualification guard (`version_gate.go`), no guarded file changed, and `scripts/qualification-version` exits 0.

### Gates

On this branch's final head, which holds this entry: the leaves and the whole engine at `-race -count=20`; `TestPlaybackHoldsAnAligningSinkForALaterPause` at `-race -count=20`; the native overlay's three parents with no skip; `scripts/qualification-version`, `TestQualificationRunbookVersion` and `TestQualificationVersionGate`; `make docs-check`; the pinned gofmt; `git diff --check` from the base; `make fmt vet test build-all` after `go clean -testcache`. Their results are the PR's.

### Left open

Behind a PCM a, b owes the PCM pause release rather than native's 30 s: its fence comes later where the pause release is longer and earlier where it is shorter, the device never read released early. The order is modeled at the engine's boundary alone: in the backend a deletion before submission revokes a newly installed native output (`dropLocked`), and the reporter sends a no-sink release only with no sink current and no close pending, so no stack order is shown to reach it. `TestPausedPCMInstallationDeadline`'s doc still says an installation the chain no longer holds is taken only with no plan; its file was held unchanged this round.
