## 2026-12-11 — B1009 round 3: a cancelled play at a position opens no decoder again, and a switch's seek word shows only with its publication

From `7ed856cc`. Every run: Linux amd64, Go 1.27.5, tags `ts_omit_webclient,ts_omit_debugeventbus`, TMPDIR on disk.

### Main and the version
- **The merge.** The worktree has no remote, so main is the local `main`, `2edb6bb9`: B1233 PR 1 (`795df416`) and B1049 above `b181e329`. Its qualification version is 70, which B1233 PR 1 took.
  - The merge, `005aa64e`, conflicted in the runbook alone, where both tips added a "Version 70" paragraph at one place. B1233 PR 1's stands as main has it, and this branch's follows it.
- **The version commit, `65203faa`.** It moves `qualificationVersion` to 71 together with the runbook's five current-version lines, and this branch's paragraph to "Version 71".
  - The paragraph's present-tense "the harness admits version N records alone; legacy migration accepts versions 35 through N" is gone, so the paragraph reads as history. The header states that instruction for whatever version is current.
  - `TestQualificationRunbookVersion` passes, and `qualification-version -base 2edb6bb9 -head HEAD` answers OK.

### A: a cancelled play at a position (`af54052c`)
- **The defect.** A context that ended (a Stop, the start's deadline) while the open read the target reached `readAtZero`. There `Seek(ctx, 0)` failed on that context, and the decoder was closed and `decode.Open` run again, only for the next read to fail on the same context.
- **The fix.**
  - The open asks the context before the rewind. An ended one clears `o.from` and `fromErr`, and puts `ctx.Err()` in place of a nil or EOF error, so the existing branch refuses the start for the cancellation.
  - `readAtZero` answers a Seek that failed on an ended context as it is, its decoder kept.
- **The premise the brief named does not hold.** Every container fails `Seek(ctx, 0)` on an ended context by its first statement, but none does it by reading through the content: FLAC rewinds to its data in memory (flac.go:225-233), WAV and AIFF position in memory (pcm_region.go:43-60), and ALAC records the position (alac.go:808-823).
  - So no content read can land a cancellation inside the rewind. Two cases end the context in a read of the content: a FLAC's scan to its 2 s target, cancelled from byte 64 KiB, and a WAV's read at its 2 s target, cancelled from byte 300 KiB.
  - The third case calls `readAtZero` itself on a context that ended after the open's check.
  - A decoder's open is counted by any read of the content's byte 0 after the cancellation: every `decode.Open` reads there first, and no rewind or read at frame 0 does.
- **Not covered by a test:** the carry of `ctx.Err()` over a nil or EOF error. No decoder answers the positioned path with either on an ended context.

### B: the seek word with its publication (`a7bb51fa`)
The fix: `published` drops the seek word with the other final words when a read takes the record before the publication carrying it, so the read finds `running` and no word. `settleOn`'s unpublished branch drops it beside the silence and the handover, so the switch ends `unknown` with no word.

The test: `finalHold` also holds a replace's final record that carries a seek word, here a replace at 200 s of a 180 s track (`seek_out_of_range`). Past the read's wait the record reads `running` with none. Published while the read waits, it reads `done` with the word. With a publisher that ended before publishing, it reads `unknown` with none.

### C and D, record only
- **C.** `another_entry_plays` is given only where another *expected* entry is selected and playing: `slices.Contains(expect, …)`, serve_player_control.go:1685-1686, and the B1009 long form.
  - A foreign selected entry gives `changed` with the engine's reason, as the contract says. Round 2's paused case already gets `seek_unavailable` from the engine.
  - The other `changed` branches carry the engine's reason too, as the contract says: the engine closed (`s == nil`) and a replaced queue (:1688-1692).
- **D.** `readAtZero` returning frames leaves `o.from` and `fromErr` set and `o.first` empty, so the session fails the start with the target's words (session.go:659-662). That is round 2's documented limit A3, not a defect, and no code changed for it.

### Predictions against observed
The predictions were written first.
- **B** matched.
- **A's first red run had two outcomes not predicted, both from the tests' design.**
  - The WAV case held 44 bytes. The backend's `io.NewSectionReader(…, c.Size)` answered EOF past them without reaching the content's ReadAt, so no cancellation came, and the start took round 2's A2 path, refused `truncated_or_corrupt`.
  - A WAV's open reads 12 bytes at byte 0 twice (the sniff, then the RIFF header). So counting 12-byte reads at byte 0 counted WAV opens twice.
- **The corrected tests.** They used a whole 4 s WAV and counted reads of byte 0 after the cancellation, and went red as re-predicted at the base `open.go` (through `-overlay`):
  - case 1 with 2 such reads (one predicted: a FLAC open reads byte 0 twice too);
  - case 2 with 2;
  - case 3 with 2, and its decoder replaced.
  - The refusals were the cancellation's throughout. All three are green with the fix.

### Controls, each on `a7bb51fa`, restored, `git diff --exit-code` clean
- **KA:** `if ctx.Err() == nil {` made `if true {`, and `readAtZero`'s `if ctx.Err() != nil { return 0, err }` removed. All three A cases went red on the second open, the refusal still the cancellation's.
- **KA2:** the second edit alone. Case 3 went red.
- **KB1:** `published`'s `rec.Seek` clearing removed. The case held past the read's wait went red.
- **KB2:** the unpublished branch's `r.Seek` clearing removed. The publisher case went red.

### The cap
The Go lines added from `65203faa` are 149 of 150:

| File | Lines |
|---|---|
| playback_start_at_test.go | 57 |
| open.go | 11 |
| open_internal_test.go | 48 |
| serve_player_control.go | 3 |
| serve_player_publisher_test.go | 30 |

The gates ran on `14dd7bac`, the head this record's commit made, in one session from 08:49 to 09:35, and every step exited 0:
- the pinned gofmt listed nothing;
- `make fmt vet test build-all`: 96 packages `ok`, none `FAIL`, and `make fmt` changed nothing;
- `make vet` for linux/386 and for linux/arm;
- `make docs-check`;
- `qualification-version -base 2edb6bb9 -head HEAD`: OK;
- both native-integration overlay suites under `-race`: every PASS line CI requires present, no SKIP;
- the touched tests of `internal/player/playback`, `internal/alsapcm` and `cmd/bridge` at `-count=20`, then at `-race -count=20`;
- `TestEveryCitedTestNameExists`;
- `git diff --check 2edb6bb9 HEAD`: empty.

The PR body carried these results until round 4 rewrote it for its own head.
