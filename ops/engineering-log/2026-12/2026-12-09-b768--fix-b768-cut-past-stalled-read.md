## 2026-12-09 — B768: a cut at a converted join no longer waits on a stalled read

Branch `fix/b768-cut-past-stalled-read`, from main `f2020395`, which holds B1186 and B1255 (qualification version 66);
the clone has no remote, so local `main` stood for main, and none of the lines the work cites had moved since `e1cf9307`.
Commits: `43bce08e` the tests, `8773d8f9` the fix, `7d8e7a97` version 67, `22783f62` the budget move, `4df2b4ce` the
rule; this record.

### The defect and the shape taken

A converted successor whose first bits are in its predecessor's join window is cut by the producer alone, between two of
its steps. The cut's request ended a Write (`wcancel`), but the producer read its converter under the session's life, and
that read ends in a file's `ReadAt`, which nothing wakes: on content that stalls (a mount that hangs) the engine's call
ended at its deadline and the session was released (`backend_timeout`), stopping playback where the deletion should have
skipped the entry. Now the converter's source is `dsdReads`: each read of the decoder runs on a goroutine the session
joins, under its life, into the source's own planes; the producer hands the converter's read the Write's context, so a
cut ends the call at once and leaves the source's read in flight, which the next call waits for and hands on whole. The
source owns the content's closer and closes the decoder and the content once, never under a read (by `Close`, or by its
reader once the read returns); a cut occurrence's budget slot is released only once its retirement and that close have
both happened (`releaseBackend`, `keep`), nothing waiting for the reader under the session's lock. `removeLocked`'s one
caller, an occurrence dropped while it opened, has had no read, so no rig test reaches a pending close there:
`TestAnAbandonedSourceReadIsDeliveredWholeAndClosedOnce`'s release subtest is that site's cover.

Not taken: the converter's whole read on a goroutine of its own (the converter is the producer's alone, and a cut rewinds
it; a read left running on it would race the rewind and leave its delay lines in no known state), and a cut that answers
late at once while the producer reads (the engine would stop playback once the entry is heard, the outcome the defect
is).

### Reds, controls, gates

On `43bce08e` under `-race`: `TestADeletionAtAJoinPastAStalledReadSkipsTheEntry` (both subtests),
`TestAStopAfterACutPastAStalledReadWaitsForThatRead`, `TestALateCutPastAStalledReadPlaysTheReadWhole` and
`TestACutWhoseReadIsParkedKeepsItsSlotUntilItCloses` failed, each on `backend_timeout` named in its message;
`TestAConvertedSourceAnsweringCancelledWithNoCutFailsItsDecode` passed, and so did every other test of `internal/alsapcm`
(434 passed, the 3 hardware skips). On `8773d8f9` the nine targeted tests passed under `-race -count=20`, and the whole of
`internal/alsapcm` and `internal/player/playback` under `-race`.

Eight controls on `8773d8f9`, predicted in writing, the tree clean after each: the read handed the session's life (the four
red on `backend_timeout`); `Close` closing at once under a read (the deletion's and the stop's tests red on b closed under
its read, the slot's on e admitted, the source's close and release subtests red); the reader's goroutine outside `wg` (the
stop's test alone red, the release confirmed under the read); a result left dropped at a call's start (the source's
hand-on subtest red, and its first by the order of its answer; the late cut's test stayed green, where the brief predicted
red: after the refused cut the producer's next read finds the read still in flight and waits for it); the new
`context.Canceled` case removed (the late cut's test alone red, the DAC never given a and b's first 0.25 s); that case
without its read context's end (the cancelling source's test alone red, on its second read); `Close` leaving the close to
the reader when a result is unclaimed (that subtest alone red, nothing closed); retirement releasing the slot as before
(the slot's test alone red, e admitted).

The late cut's test releases the held read and waits for b's content to close at its end before the DAC plays past a: the
engine's taking of its release closes `StartRequest.Released`, which fences the producer's writes, so frames written
after b is heard never reach the DAC. The final gate's results, on this commit, are the PR's. Linux amd64, Go 1.27.5 (the
toolchain `go.mod` requires since `1ef5a1c0`), the tags `ts_omit_webclient,ts_omit_debugeventbus`, TMPDIR on disk.

Not measured: the CPU a goroutine per source read costs on a Pi, and any hardware: no DAC was played.
