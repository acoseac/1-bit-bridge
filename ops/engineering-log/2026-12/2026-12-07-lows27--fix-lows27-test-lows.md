## 2026-12-07 — LOWS27: the helper tests tightened, and the B1191 and B1209 records corrected

Branch `fix/lows27-test-lows`, from main `0b5009e8ba1c4d691e65e55074cd3e36cfc73060` (no remote here: local `main`, at
that commit, stood for main; HEAD equal to it, the status clean). Tests and records only. Every run: Linux amd64, Go
1.27.3, `TAGS=ts_omit_webclient,ts_omit_debugeventbus`, TMPDIR on disk, through a launcher that removes every `BRIDGE_`
name and `B524_TEST_HOLD_SERVER_LOCK` and checks a synthetic one does not reach the child. Reds and controls ran `-v
-count=1`, anchored, each leaf seen to run, predicted in writing, each mutation's diff read, restored from its SHA with
the status clean and run again green.

The whole-form bypass, replayed on 0b5009e8, where `TestScriptedHdiutilRefusesMalformedCommands` passed: with the lookup,
the unknown-subcommand refusal and the operand comparison removed (`hdiutil_retry_test.go:485–491`), the state guard and
the I/O kept, the whole table (`-run '^TestScriptedHdiutilRefusesMalformedCommands$'`) exited 1, each leaf red first at
`decoy/calls created`: `unknown_subcommand` ("bogus") exiting 2 on `no plan for scripted bogus`, without the unknown-
subcommand diagnostic; `info_extra_operand` ("info -plist extra"), then `decoy/info.count` "1", exiting 0 with the
seeded plist; `attach_wrong_flag`, `attach_empty_mountpoint`, `attach_missing_image` and `attach_empty_image`, each its
own argv, exiting 2 on the missing attach plan; `detach_empty_target` and `detach_extra_operand` likewise on the detach
plan. Restored, all eight passed. The plan's words are a6da3cbb's; e37454e1's child said the open's error alone.

The path slots. 91f91868 (the proof) gives the valid attach host-absolute paths for `/m` and `/i`, and
`detach_extra_operand` its mount point, and adds six rows, each one slot of a valid command (attach mount point, attach
image, detach target) made `m`/`i` or `-quiet`; each new leaf alone went red as predicted, `decoy/calls` created, then
exit 2 on the missing plan with no `invalid scripted` in the child's output. 2110c3d9 takes a wildcard slot by
`filepath.IsAbs` and a literal by equality, before the first file access: every leaf passes, alone and in the table. The
nonempty wildcard put back alone turned exactly the six new rows red; restored, all fourteen passed. `/dev/disk9` and
the fallback detach by the mount path stay the macOS image owners'.

The verdict line. A scratch probe of the pin's two predicates (byte for byte the same at 12907ccf) took `(0.00s`,
`(0.00s) extra` and `(0.00s) extra)` with exit 0 and a valid `PASS` footer. d9c3b11d moves `RequireNamed` and its
predicate into `internal/testverdict` (standard library alone, its one table beside it) for the four probes; each package
keeps its `ordinaryRun`. The line-ending check alone reverted turned exactly those three rows red, the duplicate verdict
line and each verdict named where the other was asked staying green. Covered footers refused alone, both `exclusive`
probes failed under `-race -cover` at `RequireNamed`, the child's `--- SKIP` line, `PASS` and `coverage: 0.1% of
statements` (backup) or `0.0%` (manifest) in each failure; restored, both passed, as did `busy_seal`. With the tags,
`go list -deps -test` lists the package for both consumers and `go list -deps ./cmd/bridge` does not.

The helper's stderr. Overlays of 2110c3d9's file, each diffed against it, `-run
'^TestHdiutilBusyIsExitStatus16Alone$/^a_process_a_signal_ended$'`: `killedHelper`'s operand made an unknown mode failed
at "the helper ended before it said it hangs" without `unknown mode ["lows27-early-exit"]` or its exit 2; a hang case
writing a stderr line and no readiness failed at the 30 s deadline without that line; one closing its stdout and staying
alive failed at 60 s, an early end, the deadline lost. edc6a3ab reads stderr from a `bytes.Buffer` once `Wait` returns,
in all four failures, and waits past stdout's end within the deadline: the same faults then failed with `exit status 2`
and the unknown-mode line, and at 30.03 s, killed and reaped, with each line. The capture disconnected, the stderr checks
went red again. Both signal-ended owners pass under `-race`.

The repeated seek. 12907ccf takes `applied := h.appliedMark()` after `checkHarness`, before `heardAt`; `mark :=
h.be.mark()` stays after the setup and the release hold (lines 269, 273, 274, 276, 277), and the base passes too. B1209's
late-release-mark, one-note control in `held` failed at `{Occurrence:1 Frames:1323000 …}, want 40 s`; restored, both
leaves passed. On d9c3b11d `-race -count=3 -timeout 45m` passed the helper, verdict and seek tests, the engine's seek
tests and both leaves among them, and `-race -cover -count=3` the four probes. The two corrected entries say what their
commits and runs show. The Darwin and Windows leaves are cross-compiled here, not run; the final gates are the PR's.
