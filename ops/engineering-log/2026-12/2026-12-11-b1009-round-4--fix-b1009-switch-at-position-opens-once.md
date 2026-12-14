## 2026-12-11 — B1009 round 4: the seek word's test reads its held replace by a retry, and the runbook's rerun instruction moves to its header

From `14dd7bac`. Every run: Linux amd64, Go 1.27.5, TMPDIR on disk. No production file changes in this round.

### Main
The worktree has no remote, so main is the local `main`, `b8c3b7b8` (LOWS32), whose qualification version is 70. Its merge, `190aa0f0`, was clean, and this branch keeps 71.

### A: the seek word's test (`dd9083d2`)
- **The defect, in the test.** `TestASwitchsSeekWordIsReadOnlyWithItsPublication` called the replace synchronously with a 200 ms handler wait, and waited for the held publication only after the answer. On a slow schedule the handler's timer fires before the replace's final evaluation, and `published` answers a record not yet final at once. So "held past the read's wait" could pass with the read's clearing removed, and "made while the read waits" could fail on correct code.
- **The rewrite.** Each case starts the replace on a goroutine with a 20 s handler wait, a real timer a slow run could still let fire inside the case (LOWS36 put the wait past the test's deadline), and waits for the held final publication first.
  - A retry of the same replace then reads it (the same operation and digest, which the control answers through `retried`, `published`'s read). The control also offers an Operation read; the retry was taken, as `TestAFinalRecordIsReadOnlyWithItsPublication`'s retry cases read.
  - Held past the retry's 300 ms wait, the record reads `running` with no seek word.
  - With `awaitPublication` letting the publication go and a 20 s wait, it reads `done` with `seek_out_of_range`.
  - Where the publisher panics at the hold, nothing is read after the hold: the replace's own answer, given once its operation has ended, is `unknown` with no word, and the publisher has ended.
- **Step 0**, the test alone changed: `go test ./cmd/bridge -run 'TestASwitchsSeekWordIsReadOnlyWithItsPublication' -race -count=50` was green, 50 of 50 for each case.
- **Controls**, each on `dd9083d2` at `-race -count=50`, its anchor counted once, restored, the tree clean after, red as predicted in writing:
  - R4-K1, `published`'s clearing of the seek word removed: "held past the read's wait" red 50 of 50 (`seek "seek_out_of_range", want ""`), the other two green 50 of 50.
  - R4-K2, `settleOn`'s unpublished branch's clearing removed: "the publisher ended before it" red 50 of 50, in the same words, the other two green 50 of 50.
- **Correct code** at `-race -count=50`, each case 50 of 50 green: as it stands, at `-cpu 1`, and beside one busy loop per core (16; the one-minute load 16.96 at the end), the loops killed by their PIDs after.

### C: the runbook's rerun instruction
`TestQualificationRunbookVersion`'s "rerun" phrase (`qualification with version N`, exactly one match) took the PR #1356 paragraph's "rerun qualification with version N", a sentence each bump rewrote since #1356 wrote 13; B883's round 2 left the choice to the owner (in the frozen log).
- The header now gives the instruction: "All older evidence must be rerun for the harness, native included: rerun qualification with version 71."
- The #1356 paragraph is in the past tense and names its version, 13, so none of the five phrases matches there.
- The test passes.

### Not in this round, no code changed
- **The cancellation's error substitution** (`open.go` :266-268, refused at :280) stays unpinned. `Backend.open` takes its decoder only from `decode.Open` (open.go :191), which has no registration hook (`decoder.go` :64), so a stub decoder cannot reach the open without a production seam. And no built-in decoder answers `(0, nil)` or `(0, io.EOF)` on an ended context (round 3's record). The refused first occurrence keeps its decoder until the session's teardown closes it (`session.go` :2064).
- **Negative seconds in `StartFrame`** need no guard. `seekFrame(false, …)` returns false for a negative absolute target (`seek.go` :173-190), so PCM answers `seek_out_of_range`. DSD answers `seek_unsupported` at the kind check before it (:211-213). And the engine refuses a negative position first (`transport.go` :294).

### The records
- Round 3's record ended by pointing to the PR body for `14dd7bac`'s gate. This round rewrote the body for its own head, so that record now holds those results itself.
- The B1009 long form in `ops/History-rules-player.md` says how the test reads, and names this record.

### The cap
The Go lines added from `190aa0f0` are 27 of 90, all in `serve_player_publisher_test.go`.

The gates run on the head this record's commit makes; the PR body has their results.
