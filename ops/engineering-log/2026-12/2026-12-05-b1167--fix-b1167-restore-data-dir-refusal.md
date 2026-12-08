## 2026-12-05 — B1167: a restore refuses a snapshot config that selects another data dir

Branch `fix/b1167-restore-data-dir-refusal`, from main 4f4e32cc: the test first (b0be718f, tightened
in 8e03c5f7 with the same rows), the fix in 6a185bdf, the test's drain in ec911c05; the second
round's tests and pass-through hooks in 3ea6e33e, its fix in 9610ea62; then the fixtures' isolation
in f3de7d52, main's lock in d1ec5f77, the stop asked at each answer in fa10469e, a seal in fb1ee669,
and in ee2ca561 the probe's wait read once, where used (`probeWait` inlined), beside shorter comments;
then main's merge b37a38d5, B506's line 406f817f, ddAsk's answer 08994026, c0d0107b and 47525075, its
join 2e5ae0da, the probe's hook 15ef8db3 and ab586a5b, and these records.

### What was wrong

`bridge restore` locked the data dir its config selects, held its database and asked, then
installed the snapshot's `bridge.yaml` whatever dir that file selects at the live config's name: a
full restore recorded the store change in an armed install marker, replaced the database and minted
its epoch in the locked dir, a config-only snapshot switched the next start, and "Restore complete"
was followed by a start that opened, or made, a library elsewhere. A link reaching the data dir,
repointed at the prompt, sent the restore's holds and writes to another directory.

### Order, consent and the override

The first round read the data dir's identity by its name before the lock and after it
(`holdDataDirIdentified`), which the second round replaced (below); after the prompt and the second
admin probe a path that no longer leads there refuses before `RestoreWithOptions` makes anything
through it. As the restore's last read, a worker bounded by its context and its wait plus slack
compares the locked spelling and the one the snapshot's bytes select (`config.DataDirIn`) with the
locked directory by identity; the answer is used after the config turn's and the account's last
checks, outside the marker branch, before `recordRestoredStore` and any write. Restoring into the
other dir would exceed what was confirmed, so a mismatch refuses, naming both. Restore reads the
snapshot's config with its own `BRIDGE_DATA_DIR`, and the next start agrees only with the same config
name and value: run restore with the service's setting and keep it for the restart (restore's help
says so). With it cleared, the restored config selects the captured dir, the boundary the test pins.

### Evidence

`TestRestoreEffectiveDataDir`, 18 rows, predicted in writing first. At base 13 failed as predicted,
each `bridge restore = 0, want 1 and no completion`: a database-bearing mismatch replaced the locked
dir's `bridge.db`, removed its `-wal` and `-shm`, recorded `update-state.json` and wrote the config;
the config-only row wrote the config alone, its database unchanged; the repointed link left `bridge.db` and
its lock files in the other dir; the stalled rows "answered 0 before it looked up the data dir". The
five acceptances pass at base and now: the exact spelling, dots with a trailing separator, a symlink,
an omitted key beside its default, and a relative override from another working directory restore
into the locked dir, its library the captured one. This ext4 tells case apart, so `DATA` is a folder
of its own and refuses; a folding volume's alias branch and Windows' junction were vetted, not run.

Controls, each one production diff on the committed fix, then restored and green: the decision
bypassed (every mismatch, the config-only one too, as at base); moved after `recordRestoredStore` (the
exact line, `update-state.json` changed); the post-prompt guard bypassed (the other dir gained
`bridge.db-open.lock` and `update-state.lock`); the lookup made synchronous ("did not answer within
20 s while its lookup was parked", again at ec911c05); the outer error printed (D2 as `../snaps/backups/snap/d2`).

### Gates (linux/amd64, go1.27.3, the release tags, GOTMPDIR unset, half the cores)

The first round's, kept as measured then: `go vet ./...` clean for linux/amd64, linux/arm64,
darwin/arm64 and windows/amd64; the pinned gofmt listed no changed file; the test under
`-race -count=3` 3 of 3 at 6a185bdf and at ec911c05. `-race` over cmd/bridge, internal/backup and
internal/config at 6a185bdf: backup and config ok, cmd/bridge failed the goroutine census (drained
in ec911c05) and the stale-marker row of `TestBridgeRestoreAsksTheMarkerAgainstTheLockBeforeItsPrompt`,
which restored another install's snapshot; `go test ./...` at ec911c05: 94 packages ok, cmd/bridge
that row alone. The second round repairs that fixture; its gates are below.

### Round 2

The first round sampled the name, opened `server.lock` through that name on its own and sampled the
name again, so a D1-D2-D1 retarget left both samples on D1 and the kernel lock on D2; its probes ran
on the command's goroutine, dropped their causes, and the pid was read by the name. Restore then kept
one root on the data dir (`holdRestoreDataDir`, `lockRestoreDataDir`): its identity through a handle
opened in it, the lock file made and opened there (`fsutil.OpenLockFileIn`; as root a private file
given the owner looked up through the root and linked into place, never over another opener's file),
the pid from a regular `server.pid` there (`fsutil.ReadRegularIn`), each probe on a bounded worker
that closes what it opened once its caller has left, and every refusal naming its phase and keeping
its cause. Its observations (withdrawn below): the root held D1's lock; the path was asked once the
lock is taken and after the confirmation, which shows the spelling sampled first; the first store
hold and journal lookup come before the prompt; the captured config's lookup compares the locked and
selected spellings with D1 before the marker's record. A retarget between them, or after the last,
still redirects pathname operations: the separate pathname item, there since 4f4e32cc. The restart
needs the same config name, directory mapping and `BRIDGE_DATA_DIR`.

C1 again at 88e5f933 on the original 18 rows, the final selector error dropped: 6 pass (the five
acceptances, the prompt retarget), 12 fail, 0 skip, as predicted; the config-only row wrote the
config alone, every database-bearing row the database, its sidecars and the marker. At 3ea6e33e
(88e5f933's restore with pass-through hooks), each test run alone, no `BRIDGE_` variable set, 23 of 24
new leaves failed by assertion, none skipped or hung: `…HoldsTheLockOfTheDirectoryItsRootHolds` (D2's
lock held); `…RefusesADataDirThatMovedOnceItsLockWasTaken` (no move said);
`…ReadsTheHoldersPIDInTheDirectoryItsRootHolds`' two (222 or 333 said, the path asked past a lock not
taken); `…AnswersWithinItsBoundWhileAProbeOfItsDataDirIsParked`' six (no answer within 5 s);
`…ClosesEveryRootItOpensOnItsDataDir`' three ("the first probe never opened a root": no `opened` event);
`…SaysWhichProbeOfItsDataDirFailedAndWhy`' four (phase or cause unsaid, a read error said as a move, the
lock file opened past a failed probe, the path asked past a failed lock); `…ReadsNoPIDFromANamedPipe`
(its own 10 s bound, not hung);
`…MakesItsLockFileInItsRootWithTheOwnerItsRootGives` (no `server.lock` in D1);
`…LeavesEveryLockFileItCouldNotGiveAway`' two (no chown refusal said, the published file unlinked);
`…SaysItCannotOpenADataDirItMayNotRead` (no permission error said); and
`TestTheLockedSpellingsCheckSaysAReadErrorApartFromAMove`'s `a read error` (said as a move), its `another
directory` passing (3ea6e33e's `restore_data_dir.go:90-91` already said a move). The create-race retry
(`…OpenLockFileInAsksAgainWhenItsCreateLosesTheRace`) came in 9610ea62. The five changed leaves passed:
`TestBridgeRestoreAsksTheMarkerAgainstTheLockBeforeItsPrompt`'s `a marker beside a lock nobody holds`
(`BRIDGE_DATA_DIR` set to B: A's snapshot then selects B) and `TestRestoreEffectiveDataDir`'s `a relative
D2 from the live config's name` (the name's link required), `a dataDir that does not decode` (its raw
decoder error quotes the sentinel, stderr does not) and the two stalled rows (D1 selected, one late nil).

Controls at 9610ea62 through `go test -overlay` (the tree never edited), 25, each red as predicted:
the lock opened by the path (D2's held, D1's free); the post-lock move ignored (D2's store lock made);
the pid read by the path (222, 333, the pipe's wait); the owner skipped; a refused chown that removes
the published name; the retry suppressed; each probe made synchronous (no answer within 5 s, drained);
the abandoned root left open; the accepted root closed after the lock; a probe error ignored; a path
checked after a failed lock; the cause unwrapped away; a read error said as a move, in the CLI and in
the backup; the marker fixture's override removed (its prerequisite and "= 1"); a link maker making
nothing; the raw decoder error passed through; a late write gated on the nil answer; and C2 to C5 as
in the first round. Native: linux/amd64 ext4, uid 1000, real symlinks and named pipes, a real mode-0
data dir; the owner rows under `SimulateRootInForTest` (4242:4343 asked, no chown made); the retry's
`fs.ErrNotExist` injected, not macOS's; the junction and Windows' privilege skip compile-only
(`GOOS=windows go test -c` of the four packages). A read error said as a move also failed the
permission row (its words replaced), beyond that control's prediction.

Runs at 9610ea62: `-race -count=3 -v` of every touched row, cmd/bridge 201 leaf passes, backup 3,
fsutil 3, config 129 (`TestALockFileMadeAsRootTakesTheConfigsOwner` among them), none failed or
skipped; `go vet ./...` for the four targets and the pinned gofmt clean. Gates at 9610ea62 in an
exact archive, git's view through `GIT_DIR`, `GIT_WORK_TREE` and a private `GIT_INDEX_FILE`: `-race`
over cmd/bridge (2,158 s), internal/backup (798 s) and internal/config (17 s) ok; `go test ./...` 94
packages ok, internal/player/qualification failing `TestQualificationVersionGate` and
`TestAChangeOutsideTheDSDBytePathNeedsNoBump` ("git diff: exit status 128"): those variables reached
the git their own fixtures run, and both pass, 44 rows, on the worktree at 9610ea62 without them.

### Main's lock beside two bounded observations

The root kept on the data dir (9610ea62) is withdrawn (d1ec5f77): restore takes main's pathname lock
again, after the record's check and the preparation, and samples the data dir's identity on a bounded
worker before it; after the confirmation another worker asks whether the spelling still leads to the
sample, before `RestoreWithOptions`; each phase has its own wait (`probeWaits`), and the caller asks
the context as it receives an answer (fa10469e). The rule's words are in the History. The lock is the
path's: what a retarget does to the pathname operations is backlog B1178's, main's synchronous pid
read included. Six forward reversions make `internal/fsutil` main's again (`lock_root.go` and its test
deleted, `notafile_other.go`, `notafile_unix.go`, `owner_unix.go`, `owner_windows.go` restored) and
delete `cmd/bridge/restore_root_unix_test.go`; `git diff 46bb127d` is empty for them, `serve_lock.go`,
the qualification's guarded list, its files and prefixes and its version. Three commits are compared
apart: 4f4e32cc (branch point) for the PR's file list, 46bb127d (main's tip) for those acceptance
diffs, b9df30e0 (this pass's start) for its line budget.

Fixtures first (f3de7d52): each restore fixture clears every inherited `BRIDGE_` variable before it
seeds (`ddScrub`; the marker and both player fixtures too), sets its overrides after, and fails before a
restore, a confirmation or the reload unless the live config selects the fixture's data dir, TLS files
and admin address. `TestARestoreFixtureIgnoresInheritedSelectors` injects a decoy's data dir, TLS paths
and admin listener: after the capture the live D1 loses the captured track and gains the live one, and
neither D1 nor the decoy holds the captured track; after the restore D1, reloaded, holds it and not the
live one, and the decoy's tree is unchanged. Red on mutations at f3de7d52: the scrub removed ("the
restore would write the TLS file <decoy>/tls.crt, outside the fixture", before any restore); the
deletion omitted (D1 "holds the captured track before the restore"); the reload given the decoy ("the
restored config selects the data dir <decoy>/data", before its store opens). Main's fixtures inherit
the same selectors: backlog B1181.

Receipt: `TestRestoreAsksItsStopAsEachObservationAnswers` cancels on the caller as each answer arrives,
with a cause. At d1ec5f77, before the check, both rows failed as predicted: the lock tried once, the
restore entered once, neither the phase nor the cause said; at fa10469e both pass, and bypassing either
phase's check alone fails that phase's row the same way. Timing (`…WhileAnObservationOfItsDataDirIsParked`):
each phase parked, stopped and past a 300 ms wait of its own, refuses within an independent 5 s with
D1's server and store locks free, then is let go, joined and compared again; the later row's healthy
early read takes 600 ms and still arrives. 300 ms for both phases failed it ("answered 1 before its
observation after the confirmation parked"); each observation made synchronous missed the 5 s bound.

Literal paths: a data dir below `lit "q' #$`;&|()` (`lit 'q #$;&()` on Windows, compile-only), quoted
into every fixture config (`ddDataDir`), round-trips through `config.DataDirIn` exactly and restores,
as does a link beside it in its folder; that link repointed at the prompt refuses. Unquoted, the
projection selected `…/lit "q'`; the file link's folder rule applied to directory links refused the
same-folder setups. `ddDirLinkTo` replaces only a link and requires a link to its target (a junction
from PowerShell, paths passed as values, on Windows); its row injects a failed removal, a failed
creation, a directory for a link and a wrong target, each refused, and a config link never made fails.

The config-only row beside an incomplete seal first seeded a seal of a newer version, which the
completion refuses: moving the decision after the completion changed nothing until fb1ee669 seeded the
writer's own bytes; then the exact mismatch printed and `player-initialized` was made. The row with
the snapshot in D1's backups folder beside a stale hold: the admission removes the stale marker (an
inherited effect), and the refusal keeps the database, its `-wal` and `-shm`, the live config, the
seal, the armed `update-state.json` and D2; with that removal suppressed, the marker-removal check
failed.

Controls at fb1ee669 on archive copies, each predicted first: C1 9 pass, 14 fail, 0 skip, the
original 18 rows 6 and 12 as at 88e5f933 (reproduced there the same way, selectors scrubbed: 6, 12, 0;
the 25 controls of 9610ea62 were of the withdrawn root), the new rows 3 and 2; the config-only row
wrote the config alone, the seal row also `player-initialized`, the database rows the database, its
sidecars and the marker. C2 failed 12 rows by `update-state.json` alone, their refusals' words intact. C3:
D2 gained `bridge.db-open.lock` and `update-state.lock` on both retarget rows. C4: no answer within
20 s on both stalled rows. C5: the relative snapshot's row lost its absolute D2. Also red: the malformed
config's raw decoder error, a late write gated on the lookup's nil, and the marker row's override removed.

Runs at fb1ee669 on archive copies, the selectors scrubbed: `-race -count=3 -v` of the touched rows,
cmd/bridge's 51 leaves, internal/backup's 8,303 restore leaves and internal/config's 48, each passed
three times, none skipped; `go vet ./...` clean for the four targets; the four touched packages' tests
compiled for Windows (compile-only); the pinned gofmt clean.

### Round 4

Main at 7aca84ab (#1648, B1251) merged as b37a38d5, `cli-serve.md` alone conflicting (main's file plus
this branch's pointer); `git diff 850ddfec b37a38d5` is empty over the restore files and this entry. On
B1251's room 406f817f gives B506's line, 74, its long form's B1167 clause and withdraws the pointer, which
had no Don't sentence: 65,798 bytes, `make docs-check` clean. Its "across a prompt" (the long form:
"across init's prompts or a restore's prompt") is main's, pre-existing. ddAsk wrote its answer into an
`io.Pipe` before its wait began, only its cleanup closing the pipe; 08994026 moves write and wait into
`ddAnswer`, the 30 s armed at the call. c0d0107b's `TestDDAskBoundsItsAnswerByItsWait`, nobody reading,
failed both leaves at their 5 s watchdog (10.2 s, no `-timeout`): an unread write holds its caller past
any wait. The restore reads right after its prompt (`backup.go:568-570`), so only a return between the
two hangs. 47525075 writes beside the wait, closing the pipe and joining the write at the code or the
wait's end; 2e5ae0da runs ddAsk's restore under its own context, drained on cleanup. The probe's worker
read the package-level hook as it ran: 15ef8db3's `TestARestoreProbeLeftBehindEndsOnTheHookItBeganWith`
failed by "a probe left behind ran its end on the hook stored after it", the four probe tests' 11 leaves
passing; ab586a5b loads it once, before the worker. No part stopped. Each control, committed on a branch
of its own, went as written beforehand: the writer's `go` dropped failed both new leaves at 5 s, ddAsk's
rows passing; an empty read and `return 1` at the prompt failed exactly ddAsk's three of 23 leaves,
"returned 1 without reading its answer"; a plain cleanup in ddAsk had the drain census report it alone;
the end's hook loaded late failed the new probe test alone.

Under `-race`, at 406f817f the four probe tests, `TestRestoreEffectiveDataDir` and
`TestARestoreFixtureIgnoresInheritedSelectors` gave 35 leaves, each passing three times; at ab586a5b,
with the two new tests, 38 leaves, each passing three times; cmd/bridge, internal/backup and
internal/config once, 27,025 leaves, 27,012 passed and 13 skipped by their own conditions (root, a
volume that folds case, sox, Windows, CI, helper processes, this host's port order), none failed; `go
test ./...` 96 packages ok; `go vet ./...` clean for four targets; cmd/bridge's tests built for Windows;
the records commit, Markdown alone, passed `make docs-check` and the guards. The History's "before
anything is made through it" was untrue: between the looks main's lock and the first store hold make and
lock their files through the path; it now says where each lands, and that one root kept through
completion, B1178's, would close these windows.
