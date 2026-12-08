## 2026-12-07 — B1209: the repeated seek's case counts both seeks' notes from one mark

Branch `fix/b1209-repeated-seek`, from main `e3281a2e825c870791062388bf03f42e8b954a46`. This clone has
no remote: local `main`, at that commit, stood for main, and the branch was made on it with a clean
status. Commits: `eec44028`, the reproduction; `04ab68ac`, the fix; and this record's. Both changes are
to `internal/player/engine/seek_test.go` alone: no production line, sleep, hook or timeout changes, and
no rule. The fix made the wait count both seeks' notes; its mark still followed the setup, which LOWS27
moves ahead of it ([its entry](2026-12-07-lows27--fix-lows27-test-lows.md)). Every run: Linux amd64,
Go 1.27.3, the tags `ts_omit_webclient,ts_omit_debugeventbus`, `-race`, `-timeout 45m`, TMPDIR on disk.

### The hazard

Two Linux `test -race (rest)` jobs failed `TestARepeatedSeekMovesItsTarget`; both attempt-1 logs were read. On
2026-11-26 run 45907910756 reported the position during the release, after the second seek, at 1,323,000 frames
(30 s) where 40 s was wanted, then the package's failure; on 2026-12-07 run 47743873948 reported that position and
the stale session start, the seeks started from 1,323,000, "want … from the last target, 1764000" ([November
attempt](https://github.com/acoseac/1-bit-bridge/actions/runs/45907910756/attempts/1) · [December attempt](https://github.com/acoseac/1-bit-bridge/actions/runs/47743873948/attempts/1)). The case held the first seek's release, waited
for its snapshot (`Releasing`), took its mark (`appliedMark`), launched the 40-second seek, and waited for
one "seek absolute" note from the mark before it read the position and let the release go. Inferred, as neither
log carries a scheduler trace: the owner publishes a step's snapshot before it notes the step (`sendReplies`: the replies, then the notes), so the
mark could come before the first seek's note, and the wait then took that note for the second seek's.
Read that early, the position was the first seek's target. If the release's answer then reached the owner
before the second seek's command, session 2 started at those same frames, and the case's later wait for
both answers could not change that. That order was read from the code and reproduced here.

### Red first

The unchanged case at the base passed 200 runs of 200 at `GOMAXPROCS=1` (`-count=200 -v`), and 200 of 200
at the host's default, 16: the scheduler alone did not reproduce it.

`eec44028` splits the case into two subtests, `ordinary` and `held`, each on a harness of its own, sharing
the base's checks, its late mark and its one-note wait. Held, a second mark is taken before either seek
and the owner is held at the first seek's note (`holdNote("seek absolute")`). Once the release shows, the
base's late mark is taken while that note is still unrecorded. The hold is let go, one note is waited for
from the earlier mark, and the owner is held at the second seek's admission (`holdNote("admitted seek
absolute")`) before that seek is launched: there it has taken the command and applied nothing. The base's
wait finds the first seek's note and returns without letting the admission hold go. As predicted, `held`
failed at the position, `{Occurrence:1 Frames:1323000 …}, want 40 s`, in one run of one and in 100 of 100;
`ordinary` passed. In 10 of those 100, CI's second message followed: "the seeks started 1 from 1323000,
want 1 from the last target, 1764000". The owner runs the second seek in the step that admits it, before
it takes any other message, so those were runs where the admission hold, let go right after the read, was
let go before the owner reached it, and the release's answer came first.

The stale start alone, on the base's tree with nothing tracked changed: a scratch test added by
`go test -overlay` ran the base's case with the first note held as above and the second seek's caller held
before it submits its seek. It read 1,323,000 frames, let the release go, and recorded session 2 starting
occurrence 1 from 1,323,000 before the caller was let go. The base's assertion then failed with CI's second
message.

### The fix

`04ab68ac` takes one mark before the first seek and waits for both seeks' notes from it
(`waitAppliedTimes("seek absolute", applied, 2)`). In the fresh harness exactly two absolute seeks precede
the read, so it reads what the second seek's step published, with the release still held. The late mark is
gone. The harness notes the owner's replies (`checkHarness`), and the case requires that neither seek has
answered (`repliedSince`) before the release is let go. Both schedules stay. Held keeps both holds, and
its two-note wait lets the admission hold go: a wait missing a note lets go every hold the owner has
reached, and none holds while it waits. Both schedules keep the two command results, the occurrence, the
one release and the one start at 1,764,000 frames, and the seek to 50 s.

That is `.claude/rules/player.md`'s "Player test ordering (B526)" bullet, its B834 sentence: what a step
published is read behind the owner's note of it, counted from one mark taken before the first of a run of
like steps. Its B709 sentence, a mark taken only once the owner has noted the step the test last acted on,
never at that step's snapshot, the fix did not meet: the mark followed the setup, whose last step the case
knew by the 5 s position's snapshot. LOWS27 moves the mark ahead of the setup.

### The control

From `04ab68ac`, predicted in writing: the late mark put back after the release's snapshot, and the read's
wait made a one-note wait from it; the earlier mark, both holds and every assertion as committed (one line
added, one changed). `held` failed at the position, `{Occurrence:1 Frames:1323000 …}, want 40 s`, and the
reply check passed. Restored from `04ab68ac` with the status clean, the same selector passed.

### Runs

On `04ab68ac`: `held` passed in one run of one and in 100 of 100; `ordinary` passed 200 of 200 at
`GOMAXPROCS=1` and 200 of 200 at the default; pinned gofmt listed neither change; `go vet` of the engine
passed; `go test -race -count=3` of the engine passed (86.8 s). The engine's tests compiled for
windows/amd64 and darwin/arm64 with `CGO_ENABLED=0`: compile checks, not run. The gate's results, on the
records commit, are the PR's. Changed lines in the test file: the reproduction 27 (25 added, 2 removed),
the fix 22 (15 and 7), together 41 (36 and 5).
