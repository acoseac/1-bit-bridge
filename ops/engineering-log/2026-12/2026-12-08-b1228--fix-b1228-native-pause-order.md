## 2026-12-08 — B1228: a pause taken while the next native DSD or DoP sink aligns holds its device to its own due

Branch `fix/b1228-native-pause-order`, from main `462e39b8`, B1234 merged. The clone has no remote: local `main` stood
for main. Commits: `c697cdbe`, the test; `bc9da3f0`, the fix and its unit tests; `28937f4d`, qualification version
64; and this record's, with the rule. Native DSD and DoP only, which share one `DSDSink`.

### The defect

While the producer aligns the next transport's sink with the session's pause, the sink is recorded as `aligning` and
its command runs through `call` with the session's lock let go, so a Play or a Pause meanwhile finds no device. For a
native output `aligning` is the `nativeStream` adapter, which B1227's hand-over, to a PCM sink alone, never matched.
The DSD sink stamps its pause's instant when its first Pause runs, the install's Pause keeps it, the install stops
the session's release for a later pause B, and the writer lets the device go 30 s after the stamp. A B accepted
before the alignment's Pause stamped was released late, 30 s after that Pause ran; one accepted after it ran, the
call not yet returned, early, 30 s after the first pause, A.

### The fix

The session hands the aligning native sink each pause it accepts, under its lock and the sink's (`pausedLocked`), and
`DSDSink.HoldAgain` takes that instant on the sink's clock: a paused sink is restamped, an inert one not yet paused
takes the pause from then (the aligning Pause keeps it), and one that plays, is being activated, releasing or
released is left as it is. The paused writer reads its clock before the pause's instant (`pauseNative`), so a
hand-over before that read is honoured and one after it moves nothing the reading decided. `HoldAgain` touches no
epoch and runs only with no activation, so the activation fences are unchanged. Production: 26 lines, 28 with the
version line. The designs rejected, and why, are in the rule's long form.

### Red first

`c697cdbe` adds `TestPlaybackHoldsAnAligningNativeSinkForALaterPause`, through the engine, the backend and the real
native and DoP sinks over the fake kernel: a, PCM, plays out; b's sink opens into pause A; the producer's call
aligning it is held (`Seams.SinkCall`) before its command or at its answer; a Play and B come before A's stamp, after
it, or with b's writer parked at its clock read at A's due (`FakeKernel.ParkClockReadAfter`), a rig each. b's node
must be open at once and 1 ms before B's due, then closed at it, with one release reported. On main, predicted in
writing and observed, both transports: `before A's stamp` held the node past its due at check 3, `after A's stamp`
closed it at check 2 and `at A's due reading` at check 1, each with 2 closes. With the fix, `TestNativeHoldAgain`
pins which sinks take the hand-over, and `TestNativeHoldAgainUnderPauseZeros` a running sink paused by zeros and
handed it 10 s in: open 30 s and a period after its own Pause, closed 30 s after the hand-over, and nothing but
canonical silence given after the pause, DoP's markers continuing.

### Controls

From `bc9da3f0`, each predicted in writing, its anchor counted once, restored by `git checkout --`, green again and
the tree clean: the clock read moved after the instant's (`at A's due reading` failed at check 1, both transports);
the playing guard widened to every unpaused sink (`before A's stamp` at check 3, both, and the unit `inert`); only an
unpaused sink stamped (`after A's stamp` at check 2 and `at A's due reading` at check 1, both, the unit `paused` and
the silence test, both); the playing guard dropped (the unit `playing` alone); every active sink left alone (the
silence test alone, both).

### Version

At `bc9da3f0` the version check said "guarded code changed without qualificationVersion increase (63 -> 63)".
`28937f4d` sets 64, moves the runbook's five pins and says what version 64 covers; the check then passed, and so did
`TestQualificationRunbookVersion`.

### Still open

B1233.

### Runs

Linux amd64, Go 1.27.3, the tags `ts_omit_webclient,ts_omit_debugeventbus`, TMPDIR on disk. On `bc9da3f0`: the
three new tests passed, and `internal/alsapcm` (162 s) and `internal/player/playback` passed under `-race`; cmd/bridge's
four source guards passed over this record. The gate's results, on this commit, are the PR's.
