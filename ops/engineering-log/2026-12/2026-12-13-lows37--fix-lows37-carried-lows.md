## 2026-12-13 — LOWS37: LOWS36's four Lows, B1361, B847 and B842 for 0.2.5

Branch `fix/lows37-carried-lows`, from main `d02cd247b330cd4a838454fbcb915a7ccf8f9481` (the LOWS36 merge), where every
cite of the round was first read. One commit per Low: `25fefc99` L1, `fa6a1e93` L2, `5fb44181` L3, `3217c45d` L4,
`721d0bee` D1, `bd8f795f` D2, `04d3b221` D3, `73e61c0a` R (B847), `dfe3d8ee` H1 and `591a6bae` H3; then this record. L1
to L4 carry LOWS36's four Lows, D1 to D3 are B1361's three items, R is B847, and H1 and H3 are B842's first and third
items (its second is declined, below). Two production files change in their comments alone
(`internal/player/playback/open.go`, `cmd/bridge/main.go`), the console's Settings page in one hint
(`internal/admin/templates/settings.html`), eight test files, two rules lines and one long form, and five places in two
earlier records. No code path changes. Runs: Linux x86_64 (Ubuntu 26.04), Go 1.27.5 by its toolchain's own `bin` first
on the path with `GOTOOLCHAIN=local`, tags `ts_omit_webclient,ts_omit_debugeventbus`, TMPDIR the checkout's `.tmp` as an
absolute path, `GOTMPDIR` unset.

### Premises

Each read at `d02cd247` before the first edit; the probe's outcome after R's edit, and K1's, were predicted in writing
before either ran. All hold.

1. **L1.** A play at a position is positioned only where `engine.StartFrame` gives a frame
   (`internal/player/playback/open.go:239-246`), and `StartFrame` refuses DSD and a frame at or past the end
   (`internal/player/engine/seek.go:211-216`). The DSD branch never asks it (`open.go:198-212`): its decoder is `o.dsd`
   (`:199`), PCM's `o.dec` (`:221`). Where `StartFrame` gives PCM no frame, the open reads frame 0 (`:249-250`), and a
   cancellation there is refused by the main switch (`:280-281`) with `o.dec` still set, the decoder staying until the
   teardown, as a play from its start keeps it. Three texts promised more than that: `open.go:170-173`,
   `.claude/rules/player.md:136` ("or keep its decoder past the cancellation's refusal"), and the same Don't in its long
   form, `ops/History-rules-player.md:169`, whose sentence "since LOWS36 (B1342) that refusal…" covers only a frame that
   failed the open, and holds. `player.md` was 99,985 bytes of its 100,000 (`scripts/check-doc-budgets.py:41`, `:206`).
2. **L2.** `TestACancelledPositionKeepsNoDecoder`'s docblock (`internal/player/playback/open_internal_test.go:79-84`)
   and its message (`:107`) said "closed", while the test reads only `o.dec == nil` (`:106`); the close count is
   `TestEachCancelledPositionsRefusalClosesItsDecoderOnce`'s (`:172-173`).
3. **L3.** The test calls `teardown()` at `:112` and checks the count at `:113-115`. The same teardown runs again as the
   cleanup registered at `:97`, and nothing checked the count then: that run closed nothing only through `closeOcc`'s
   `closed` guard and its clearing of `o.content` (`open.go:394-399`).
4. **L4.** `refusePositioned`'s doc said "err the last read's" (`open.go:290`), but `err` can be a Seek's: the Seek to
   the target fails before any read (`:251-252`), and readAtZero's Seek on an ended context is returned as it is
   (`:354-357`).
5. **D1.** `.claude/rules/build-ci-tests.md:181`, which has no long form, said "every failure of a started stand-in
   quotes its stderr (its first 2 KiB, trimmed)". `warmStderr` trims first
   (`cmd/bridge/fingerprint_fpcalc_timeout_test.go:632`), answers "" when nothing is left (`:633-635`) and cuts at 2,048
   bytes, adding "…" (`:636-639`); `run` appends it (`:474-476`). The LOWS35 record
   (`ops/engineering-log/2026-12/2026-12-12-lows35--fix-lows35-carried-lows.md`) made the claim twice: at `:58-59` in
   its own words, and at `:142-143` in its quote of the text it committed.
6. **D2.** The B1340 record's rows `:319` and `:320`
   (`ops/engineering-log/2026-12/2026-12-11-b1340--feat-b1340-fiio-q1-mark-ii-row.md`) said "only by reporting `FiiO Q1`
   exactly", where the record's own rule (`:293`) is "a name that trims to `FiiO Q1`, its case kept". The record's iOS
   handoff carries that section by reference (`:366-367`).
7. **D3.** The LOWS35 record said "no test, row or export changed" (`:248-249`), and its own `:113-115` list two test
   files as changed.
8. **R (B847): the two writers.** Both `Fprintf` into the writers `runServe` is given. Serve's own goroutine does, for
   one at `cmd/bridge/main.go:7163-7178` and `:7498`. So does the cli-mode Tailscale auto-pilot, the default mode
   (`internal/config/config.go:1268-1272`), built with serve's own stdout and stderr and started at `main.go:4417-4422`,
   from its two goroutines (`cmd/bridge/tailscale.go:193-207`), at `tailscale.go:305`, `:372`, `:413`, `:449`, `:457`,
   `:476-477` and `:486`. The test that raced, the console case of `TestAPortAnotherProcessHoldsIsNotAFailedStart`
   (`cmd/bridge/serve_failed_starts_test.go:178-187`), boots through `refusedInstall.serve`, which handed `runServe` two
   `bytes.Buffer`s (`serve_refused_install_test.go:120-121`) and no `tailscaleCLI`, so the host's own CLI answers
   (`tailscale.go:145-148`). On a host with no `tailscale`, Detect answers no CLI and no error
   (`internal/tailscale/tailscale.go:137-140`), and that branch writes nothing (`tailscale.go:319-328`): Linux stayed
   clean.
9. **R: why the fix goes in the test.** Production hands `runServe` the process's own files (`main.go:2954`; `:2936`,
   the Windows service, after `redirectServiceIO`; `init.go:1379`), and each `*os.File` write takes its descriptor's
   lock (go1.27.5 `src/internal/poll/fd_unix.go:365-366`, `fd_windows.go:850-861`). Serve also takes its stderr for an
   `*os.File` to tell a start by hand from a service (`serve_data_dir_refusal.go:98`, `:170-172`;
   `.claude/rules/cli-serve.md:72`), which a locking writer at runServe's entry would make always false. The tests
   already state the contract (`serve_config_path_test.go:55-57`, `:97-100`), and `launchServe` uses `safeBuffer`
   (`main_test.go:27-44`, `:280-283`): `refusedInstall.serve` was the one that broke it.
10. **R's census.** Before the store's open (`main.go:4194`) the one background writer is the start's watch
    (`serve_probation.go:597-626`), armed at `main.go:4040`, which writes stderr once `timing.serve` (10 minutes in
    production) has passed; nothing else that writes starts before `:4251`, the first `go` statement in `runServe`'s own
    body; and every `newRefusedInstall` arms it (`serve_refused_install_test.go:64-68`).
11. **R has no deterministic red.** A cancelled pass stays quiet only on an error its cancel caused
    (`tailscale.go:298-302`, `:437-440`), and a completed call is applied
    (`TestACompletedTailscaleCallIsAppliedAfterACancel`), so a mint that completed with no pair writes stderr after
    serve's cancel (`:454-459`). Under `-race`, fmt's printer pool orders the writes that share a pool slot (go1.27.5
    `src/fmt/print.go:146`, `:173`, `:214-218`; `src/sync/pool.go:104-110`, `:149-152`). B847's own runs saw the race
    once in three full passes, and in none of 50 runs of the test alone.
12. **H1.** The hint at `internal/admin/templates/settings.html:995` said the prune keeps "the newest whose database is
    verified and the newest that failed its check". `keptByRecovery` (`internal/backup/backup.go:1493-1533`) keeps the
    `keep` newest and, beyond them, the newest whose database is VERIFIED or, while none is, the newest written before
    verification (`internal/backup/verify.go:350-353`); the newest whose database is FAILED or INCOMPLETE; and every
    snapshot that reads PENDING in either verdict, as `docs/backup.md:226-233` states. No test reads the hint:
    `TestSettingsProseDoesNotContradictTheBadge` (`internal/admin/settings_apply_test.go:926-958`) scans hints for
    restart claims alone.
13. **H3.** `cmd/bridge/backup_round12_test.go:117-119` failed where `checkCtx.Err() != nil`. Only `cancelCheck` ends
    that context, and the test held it, deferred (`:106-107`), so the check could not fail. That the caller stays live
    is shown by its answer (`:114`). `context` stays imported (`:29`, `:43`, `:45`, `:162`, `:203`).
14. **B842's last item needs nothing.** Its qualifier is at `docs/backup.md:136`, and the root-run boundary is B841's.

### Changes

**`25fefc99`, L1: only a positioned open lets its decoder go at its refusal.**

- `open.go:170-176` (`:170-173` at `d02cd247`), `open`'s doc from "It owns": "It owns what it opens until it returns,
  and leaves it on o, but for the decoder (o.dec) of a positioned play, PCM at the frame StartFrame gave, refused for
  its cancellation, which refusePositioned closes. One not positioned, DSD (native, DoP or converted: its decoder on
  o.dsd) or PCM StartFrame gave no frame (o.dec), reads as a play from its start and keeps its decoder on o as that play
  does. An ended context reads no frame 0 again."
- `player.md:136` and the Don't of its long form at `History-rules-player.md:169`: "or keep its decoder past the
  cancellation's refusal" is now "or, positioned, keep `o.dec` past the cancellation's refusal". `player.md` is 99,994
  bytes. The long form adds, after "…and leaves the content to the teardown.": "A play at a position the open does not
  position (DSD, decoder on `o.dsd`; PCM `StartFrame` gives no frame, on `o.dec`) reads from its start as such a play
  does, a cancellation there being that play's refusal, its decoder left to the teardown; a positioned one is PCM on
  `o.dec` (LOWS37)."

**`fa6a1e93`, L2.** `TestACancelledPositionKeepsNoDecoder`'s docblock says the refused open "holds no decoder as it
returns (that the refusal closes it, once, is TestEachCancelledPositionsRefusalClosesItsDecoderOnce's count); its
content stays the teardown's, which closes it once", and its message (`open_internal_test.go:114` now) ends "; want it
let go".

**`5fb44181`, L3.** A cleanup registered just before `t.Cleanup(teardown)` (`open_internal_test.go:99-103`), so that it
runs after the teardown's second run, cleanups running last-in, first-out, fails unless the content was closed exactly
once: "after the teardown ran again as a cleanup, the content was closed %d times; want once". The docblock's end reads
"…which closes it once, though it runs again as the test's cleanup." K1 below shows the check bites.

**`3217c45d`, L4.** `refusePositioned`'s doc (`open.go:292-297`) says "err the last seek's or read's", rewrapped in its
six lines.

**`721d0bee`, D1.** `build-ci-tests.md:181`: "quotes its stderr (its first 2 KiB, trimmed)" is now "quotes stderr when
nonempty after trimming, taking at most the first 2 KiB of the trimmed text and appending an ellipsis if truncated"
(78,097 bytes, now 78,186). In the LOWS35 record, the sentence at `:58-59` now says that "`run` appends through
`warmStderr` the stand-in's stderr when nonempty after trimming, taking at most the first 2 KiB of the trimmed text and
appending an ellipsis if truncated", its item rewrapped from `:59` to its end at `:61` (`:59-62` now). Its quote of the
committed text keeps its words, since they are what was committed, and is followed in place by "(LOWS37 corrected that
clause: the failure quotes stderr when nonempty after trimming, taking at most the first 2 KiB of the trimmed text and
appending an ellipsis if truncated)". That paragraph is rewrapped within `d02cd247`'s `:143-146` alone (`:144-149` now):
it runs on past `:146`, and a rewrap of the whole of it would move lines the round leaves alone, so its `:149` is a
short line.

**`bd8f795f`, D2.** In the B1340 record's rows `:319` and `:320`, "only by reporting `FiiO Q1` exactly" is now "only by
reporting a name that trims to `FiiO Q1`, its case kept", the record's own words at `:293`; each row stays one line, and
the handoff's reference (`:366-367`) carries the correction with the section.

**`04d3b221`, D3.** The LOWS35 record's "this round changes none: no test, row or export changed, and no pin moved."
(`:248-249` at `d02cd247`, `:251-252` now) is now "this round changes none of it: its rows, the export and the pin
stayed the same."

D1 and D3 correct the LOWS35 record and D2 corrects the B1340 record: the one edit `CLAUDE.md:135` allows an entry
another PR wrote.

**`73e61c0a`, R (B847): serve's boot helper hands it writers safe for concurrent use.**

- `refusedInstall.serve` hands `runServe` two safeBuffers (`serve_refused_install_test.go:121`,
  `var out, errs safeBuffer`), and its doc (`:108-111`) says "Its writers are safeBuffers: goroutines serve starts write
  them beside it (backlog B847)."
- `runServe`'s doc (`main.go:3641-3649`) ends its paragraph: "stdout and stderr must be safe for concurrent use:
  goroutines runServe starts write them while it does, the cli-mode Tailscale auto-pilot's among them (backlog B847).
  The process's own *os.File streams are."
- The census's six other calls hand `&safeBuffer{}` inline, or `errs := &safeBuffer{}` where `errs` is read:
  `startThatPanics` (`serve_probation_test.go:186-188`), both cases of
  `TestAnErrorExitStaysCountedWhateverItsCallerDoesAfter` (`serve_probation_r2_test.go:200-201`, `:215-216`),
  `TestAStopBeforeAnErrorIsAStop` (`serve_probation_r3_test.go:117-120`),
  `TestAPanicAfterAStopBeforeServesStopBranchStaysCounted` (`serve_teardown_panic_test.go:93-97`) and
  `TestACountThatFailedBeforeItPublishedLeavesItsStartUncounted` (`serve_count_writes_test.go:96-102`).
  `serve_teardown_panic_test.go` and `serve_count_writes_test.go` drop their `bytes` import. Where neither writer was
  read, the `var out, errs bytes.Buffer` line goes with the switch (`serve_probation_test.go`,
  `serve_probation_r2_test.go`'s second case, `serve_teardown_panic_test.go`), so those three files land a line under
  the round's estimate for them (-1, -1 and -2), within its caps.

**`dfe3d8ee`, H1.** `settings.html:995`'s hint reads "When retention is enabled, older snapshots are pruned after each
run. Kept beyond this count: the newest whose database is verified (while none is, the newest snapshot taken before
verification was introduced), the newest whose database verdict is FAILED or INCOMPLETE, and every snapshot whose check
is still to come or under way." Its last clause is `docs/backup.md:230-231`'s words.

**`591a6bae`, H3.** `TestADisprovedNoBarrierRecordCannotAnchorAFreshProcessPrune` makes no context of its own for the
check: `:106-107` and `:117-119` go, `VerifySnapshot` takes `context.Background()` (`backup_round12_test.go:110` now),
and every other assertion stays. The frozen archive records why the assertion was there
(`ops/engineering-log.md:93530-93540`, B653 PR 1's mixed disproof fixture): only the files phase gets an expired
internal context, "VerifySnapshot's caller stays live and awaits the worker", and "Cancelling the caller is not a valid
control fixture". The caller's context is now one nothing ends, and the answer the test requires,
`ErrRecheckNotRecorded` with the database FAILED, shows the call ran to its end. `.claude/rules/backup.md:46` ("awaits
the worker without stopping VerifySnapshot's caller") and `ops/History-rules-cli-serve.md:5126` ("without stopping the
verification caller") stay true.

**This record's commit** adds its path to the records `ops/History-rules-player.md:169` lists.

### Caps

`git diff -w --numstat d02cd247 591a6bae`, net, against the round's caps: `open.go` +3 (+5), `main.go` +3 (+4) and
`settings.html` 0 (+1), production +6 of +10; `open_internal_test.go` +7 (+10), `serve_refused_install_test.go` +1 (+2),
`backup_round12_test.go` -5 (-5), `serve_count_writes_test.go` -1 (-1, its `bytes` gone), `serve_probation_r3_test.go` 0
(0), `serve_probation_test.go` -1 (0), `serve_probation_r2_test.go` -1 (0) and `serve_teardown_panic_test.go` -2 (-1,
its `bytes` gone), tests -2 of +5. The rules files change at `player.md:136`, `History-rules-player.md:169` and
`build-ci-tests.md:181` alone; the B1340 record at `:319-320`, and the LOWS35 record within `:59-61`, `:143-146` and
`:248-249`, each of `d02cd247`'s lines.

### The census, the probe and K1

**The census.** A script listed every call in cmd/bridge's test files that hands serve its writers (each `runServe`, and
each `run` whose command is `serve`) with the two writers it hands, at `d02cd247` and at `591a6bae`; each site below is
cited at the line of its call, at `d02cd247`. There, 18 `runServe` calls handed a `bytes.Buffer`:

- seven that arm the start's watch, which R switches: `serve_refused_install_test.go:121` (R's own),
  `serve_probation_test.go:187`, `serve_probation_r2_test.go:201` and `:216`, `serve_probation_r3_test.go:118`,
  `serve_teardown_panic_test.go:95` and `serve_count_writes_test.go:101`, each writer read through `String()` alone, or
  not at all;
- eleven that never arm it, which keep their buffers: at exit 2 before the data dir's lock (`main.go:3900`),
  `install_layout_test.go:704`, `main_test.go:414` and `:429`, `nested_root_link_test.go:86`, and
  `serve_validate_config_test.go:176` and `:195`; in the crash rollback (`main.go:3938`),
  `serve_crash_rollback_test.go:390`; and at the TLS material (`main.go:4077`) with no install marker,
  `player_round7_test.go:52`, `player_round8_test.go:80`, `player_round10_test.go:52` and
  `player_seal_heal_test.go:120`.

Through `run`, the serves of `runCapture` (`main_test.go:81`) and `strayCall` (`cli_stray_argument_test.go:110`) end
before the lock, and the settings check (`serve_validate_config_test.go:45`) and the flag listing
(`installer_contract_test.go:60`) never reach `runServe`: each keeps its buffers. No site beyond those was found. At
`591a6bae` the seven hand safeBuffers and the rest keep their buffers.

**The probe**, laid into cmd/bridge with `go test -overlay` from the scratch folder and never committed: it builds
`newRefusedInstall(t, "")`, holds the API address (`holdLoopback`), writes it with
`r.writeListeners(t, held.addr, "127.0.0.1:0")`, and calls `r.serve(t, serveOpts{tailscaleCLI: scriptedCLI{…}})`, its
Detect answering `fakeNodeInfo()` and its mint nil with no pair written, so the auto-pilot's load writes stderr even
after serve's cancel (`tailscale.go:454-459`). Each run wants exit 1, serve's `listen <address>: ` line and the
auto-pilot's `load freshly-minted cert` line. Predicted in writing for after R's edit: 20 of 20 pass, each with both
lines, and no `DATA RACE`; before it, no prediction (premise 11), its races counted apart.

- Before R's edit, at `04d3b221`: 20 runs, 20 passed, each with both lines; none reported a race.
- After R's edit: 20 runs, 20 passed, each with both lines; no `DATA RACE`. As predicted.

**K1**, on `591a6bae`, the last code commit, through an overlay copy of `open.go` alone, predicted in writing first:
`closeOcc` without its `if o.closed { return }`, keeping `o.content` (`o.dec, o.first = nil, nil` in place of
`o.dec, o.content, o.first = nil, Content{}, nil`). Predicted: `TestACancelledPositionKeepsNoDecoder` red on L3's
cleanup line alone ("closed 2 times"); `TestEachCancelledPositionsRefusalClosesItsDecoderOnce` and
`TestARewindUnderAnEndedContextReopensNothing` green. Met, one line:
`open_internal_test.go:101: after the teardown ran again as a cleanup, the content was closed 2 times; want once`;
`TestEachCancelledPositionsRefusalClosesItsDecoderOnce`'s six cases and the rewind test passed. `git diff --exit-code`
was clean after it, and `git status --porcelain` empty.

### Runs

Every Go command ran as the opening paragraph says.

- `make docs-check` before L1's, D1's, D2's and D3's commits: ok each time, `player.md` at 100.0% of its budget after
  L1.
- L3's: `go test -tags ts_omit_webclient,ts_omit_debugeventbus ./internal/player/playback -run '^(…)$' -count=1 -v` over
  L3's three tests, `TestACancelledPositionKeepsNoDecoder`, `TestEachCancelledPositionsRefusalClosesItsDecoderOnce` and
  `TestARewindUnderAnEndedContextReopensNothing`: ok.
- The probe, before R's edit and after it: `go test -race -tags ts_omit_webclient,ts_omit_debugeventbus -overlay
  <scratch>/probe-overlay.json -run '^<the probe>$' -count=20 -v -timeout 30m ./cmd/bridge`: ok, in 20.4 s and 20.3 s.
- R's, before its commit: `go vet -tags ts_omit_webclient,ts_omit_debugeventbus ./cmd/bridge`, clean; and
  `go test -race -tags ts_omit_webclient,ts_omit_debugeventbus -count=1 -timeout 30m -run '^(…)$' ./cmd/bridge` over 47
  tests, the census's four and every test that calls a `serve` method, `startThatPanics`, `serveStoppedAtItsPreflight`
  or one of four crash-rollback helpers, with cmd/bridge's four guards, `TestEveryCitedTestNameExists`,
  `TestNoDocblockNamesAnotherDeclaration`, `TestNoBlankKeepers` and `TestEveryBackgroundGoroutineDrainsOnCleanup`: ok,
  in 185.2 s.
- H1's: `go test -tags ts_omit_webclient,ts_omit_debugeventbus ./internal/admin -count=1`: ok, in 407.4 s.
- H3's: `go test -tags ts_omit_webclient,ts_omit_debugeventbus -run
  '^TestADisprovedNoBarrierRecordCannotAnchorAFreshProcessPrune$' -count=1 -v ./cmd/bridge`: ok, its three placements
  passing.
- K1's: `go test -tags ts_omit_webclient,ts_omit_debugeventbus -overlay <scratch>/k1-overlay.json -run '<L3's three
  tests>' -count=1 -v ./internal/player/playback`: exit 1 on its predicted line alone.
- The census script, at `d02cd247` and at `591a6bae`.
- Before each commit: `python3 scripts/rules-for.py --changed`, and each rules file it names read.
- This record, staged before its commit: `make docs-check`, and cmd/bridge's `TestEveryCitedTestNameExists` and
  `TestNoDocblockNamesAnotherDeclaration`.

The gate on this record's commit is in the PR's body: no record holds its own commit's runs.

### Not done and left open

- **B842 item 2 is declined.** The words "disproved" and "damaged" at `internal/doctor/backups_round13_test.go:64` guard
  the wording of the unsynced hint (`internal/doctor/backups.go:111-113`), the property the test is named for
  (`TestTheDoctorReplacesAnUnsyncedRecordWithoutInferringDamage`, `:16`). No branch its fixtures reach prints them,
  which is what a negative check of wording is for. The item closes with this reason unless the owner decides otherwise.
- **B842's last item needs nothing** (premise 14).
- **Found while reading, not carried.** `refusedInstall.serve` and `bootWith` (at `591a6bae`,
  `serve_refused_install_test.go:112-124` and `serve_probation_test.go:155-164`) set no `tailscaleCLI` where their
  caller gives none, so on a host with Tailscale they run its CLI: `tailscale status`
  (`internal/tailscale/tailscale.go:149`), and where the node can mint, `tailscale cert` into the test's data dir.
  `noTailscaleCLI` (`serve_cancel_test.go:807-816`) exists for this. A backlog candidate.
- B847's rerun on macOS, and the open point on LOWS36's G6, are not part of this round.
- R has no red of its own (premise 11): nothing but the census holds a later boot helper to writers safe for concurrent
  use.
