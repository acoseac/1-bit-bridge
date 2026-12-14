## 2026-12-09 — B1275, round 5: main merged at qualification version 68, and a seek row's release taken before any answer

Branch `feat/b1275-native-dsd-seek`, from `3021919f`, round 4's head (its records
`2026-12-09-b1275-round-4--feat-b1275-native-dsd-seek.md` and
`2026-12-09-b1275-round-4-seek-release--feat-b1275-native-dsd-seek.md`). Commits: `f64b0c7f` (main merged),
`80adda41` (the test's fix), and this record's. Every run: Linux amd64, Go 1.27.5, the tags
`ts_omit_webclient,ts_omit_debugeventbus`, `-race`, TMPDIR on disk. Each prediction was written before its run;
every one held as written.

### Main merged

`f64b0c7f` merges main at `2e5d321d`. Main's B768 took qualification version 67, the number B1275 had written, so
B1275 is version 68: `qualificationVersion` and the runbook's five lines that state the current version (the
patterns of `TestQualificationRunbookVersion`) say 68. The one conflict, the runbook's version paragraphs, keeps
B768's paragraph as main has it and B1275's after it, renumbered 68 and otherwise as it was; the resolution
changed those two files alone (`git show --remerge-diff` names `internal/player/qualification/version.go` and
`ops/b470-native-qualification.md`). With the constant at 68 and those lines at 67,
`TestQualificationRunbookVersion` failed in its five subtests
(`runbook header = [["QualificationVersion is **67**" "67"]]; want one reference to version 68`); with them at 68
it passed. `scripts/qualification-version` against `2e5d321d` passed at `f64b0c7f`
(`qualification version OK: 2e5d321df6f23c4845597a939fd18c13264f7433..HEAD`) and refused `3021919f`, where both
sides say 67 (`guarded code changed without qualificationVersion increase (67 -> 67)`).
`TestQualificationVersionGate`, `TestEveryCitedTestNameExists` and the engine, alsapcm, playback and
qualification packages passed on the merged tree.

### A seek row's release, taken before any answer

`fenced` waits for the Releasing seam's send and fails the test if the command's answer comes first: its first
look takes a release already sent, and its select, where both are in by then, takes either. Since round 4 a
seek that plays releases at once (`ReleaseImmediate`), which needs no DAC time, so a seek could be answered (its
target started, or its cleanup's fault) between the two looks: a rare false failure, nothing heard or played
changing. It could reach forward, forward as DoP, back, relative, the successor's row, the next track's head's
row and the seek whose cleanup fails; not "twice in a row", whose release is held, the Stop row, whose open at
the target is held, or the two Next rows, whose track change waits on DAC time.

`80adda41`: `during` holds the release at the seam (`r.gate`, as "twice in a row" does) until `fenced` has taken
it, then lets it go before it frees the DAC, and at the test's cleanup too. Past the seam come the session's
cancel, its teardown and its acknowledgement (session.go:1950-1956), and the released session's final report
follows its teardown (session.go:2014); an event collected before the release can still arrive after the seam,
and the engine takes it as one in flight (engine/native.go:182, `retireEvent`). So the command's answer comes
after the gate opens, unless the engine's 2 s release deadline (`ReleaseTimeout`, engine/backend.go:15) answers
first: the rig uses the engine's real clock, so a release that takes that long to reach the seam, or a test
goroutine held off that long between `fenced`'s two looks, lets the deadline answer (`release_unconfirmed`). The
gate orders a release that completes normally. The writer's release does not wait for the seam (an immediate
release cancels the writer's wait before it; the native sink's life is its own, native.go:246), so nothing the DAC
is given or plays changes. Test code alone.

### Controls

Each on `80adda41`, restored with `git restore --source=HEAD`, the tree clean after. The control changes `fenced`
alone: it takes the seam's send and puts it back, then gives the command's answer 100 ms, blind to `r.gate`, and
puts any answer back too, so its select finds both in wherever nothing holds the release. The seven rows above,
`-count=20`, 140 runs.
- Control 1, `during` as `80adda41` has it: 140 of 140 passed.
- Control 2, `during` as `f64b0c7f` has it: 69 of 140 failed, 71 passed, all 140 accounted for, 20 a row; each red
  `fenced`'s Fatalf alone, at the row's call into `during` as Go reported it (the control's file, three lines
  below `f64b0c7f`'s); nothing else failed:
  - forward, 9: `playback_seek_native_test.go:689: a seek to 2 s answered <nil> before any release`
  - forward as DoP, 10: `playback_seek_native_test.go:692: a seek to 2 s answered <nil> before any release`
  - back, 10: `playback_seek_native_test.go:695: a seek to 1 s answered <nil> before any release`
  - relative, 9: `playback_seek_native_test.go:698: a seek of -1 s answered <nil> before any release`
  - the successor's row, 9: `playback_seek_native_test.go:775: a seek to 1 s answered <nil> before any release`
  - the next track's head's row, 12: `playback_seek_native_test.go:820: a seek to 1 s answered <nil> before any release`
  - the seek whose cleanup fails, 10:
    `playback_seek_native_test.go:933: a seek whose release's cleanup fails answered player: play: fault: device_error before any release`

### Determinism

On `80adda41`, no control, `-cpu 1` and `-cpu 16`: the seven rows, `-count=100`, 700 of 700 and 700 of 700
passed; the whole test, `-count=20`, 240 of 240 and 240 of 240.

### Records corrected

- Round 4's release record: what the DAC heard of the released run rests on production's order (the release's cancel before the seam) as well as the fake's poll.
- `ops/History-rules-player.md`: a seek's refused continuation skipped to the next entry only on a PCM track, when one followed; a native or DoP continuation already faulted on its entry.
- The Next made while the kernel holds the next track's head is follow-up B1317, in round 4's release record and the History.
- The History's B1275 entry now cites round 3's and round 4's records.
- The same entry says an accepted report would move the position, not the target.

### Caps

Against `f64b0c7f`, lines added plus deleted: internal/alsapcm/playback_seek_native_test.go 10 (12);
round 4's release record 13 (14); ops/History-rules-player.md 4 (4); this record 87 lines (100); every other
path 0 (0). Against main, `f64b0c7f`'s resolution: internal/player/qualification/version.go 2 (2);
ops/b470-native-qualification.md 27 (27).

The gate runs on this record's commit.
