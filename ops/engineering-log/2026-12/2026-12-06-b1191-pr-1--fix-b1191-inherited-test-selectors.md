## 2026-12-06 — B1191 PR 1: the backup and manifest helper processes take their role as operands

Four helper processes chose themselves from the environment, so an ordinary run of their package's test binary that
inherited an old selector did the helper's work (B1185 is the backup store lock's case). Each now reads `flag.Args()`:
its role first (`backup-store-lock-helper`, `store-lock-helper`, `server-lock-holder`, `hdiutil-helper`), then its
inputs; without the exact role it skips, and operands it does not take fail with a diagnostic before anything is
touched. The busy seal's test no longer doubles as its holder: `TestServerLockHolderProcess` holds server.lock for it.

The proof (7663b450) runs each target as an ordinary run would (`-test.v -test.count=1`, stdin at EOF, a working
directory of its own, the environment without `BRIDGE_` names or `B524_TEST_HOLD_SERVER_LOCK`, then the old keys,
spelled out) beside a clean twin. On Linux amd64, Go 1.27.3, each leaf alone on 7663b450 went red as predicted:
`BRIDGE_BACKUP_STORE_LOCK_HELPER` made `bridge.db-open.lock` in the decoy; with `BRIDGE_BACKUP_STORE_LOCK_OPEN=1`, the
database; with `BRIDGE_BACKUP_STORE_LOCK_MAKE=1`, the directory `missing`, then the database in it;
`BRIDGE_STORE_LOCK_HELPER` with `BRIDGE_STORE_LOCK_PATH` made the database (`open`) or its lock file (`shared`,
`try-exclusive`), and `exclusive` alone `.-open.lock` in the child's working directory; `B524_TEST_HOLD_SERVER_LOCK`
made `server.lock`, the busy seal's test passing with no adoption marker; `BRIDGE_HDIUTIL_HELPER=script` with
`BRIDGE_HDIUTIL_STATE` exited 2 with no operands and, given `-- info -plist`, wrote `calls` ("info -plist") and
`info.count` ("1") and exited 16; `exit16`, `exit1` and `exit2` exited so, and `hang` slept 60 s and exited 0 with no
skip. Every twin passed. On the fix (55041125) each helper target gives its named skip and the binary's PASS, and the
busy seal's test its PASS and the marker logged after its sealed-and-minted check. The Windows leaf, the backup key in
mixed case and no other spelling, skips here.

The owners and the new checks: a shared hold beside `open`, `make`'s database there at readiness, the default
helpers ignoring an inherited `OPEN` (an opener still refused), `MAKE` (no database), `READONLY` (the lock file still
opened for writing) and `RECORD` (its lock still the flock this process's exclusive try meets, run on Linux alone,
where flock and record locks are apart), the status children silent with their exact status, `hang` saying so before
`killedHelper` kills it, within 30 s, and a malformed invocation of each helper refused, an explicitly empty path among
them. `-race -count=3` of the proof and owner tests passed in both packages (backup 180 s, manifest 166 s).

Twenty-three controls on 55041125, predicted first, each red as predicted, restored and green again: the legacy
dispatch in each of the four targets (each poisoned row's first red as above), an environment fallback in the new
holder (`server.lock`), each role suppressed (the owners' handshake, the busy seal's readiness, the status checks),
`hang` silent (30 s), `exit2` through the unknown-mode diagnostic (the silence check), `open` and `make` routed to
`exclusive` (the shared hold refused; the database missing), the busy seal's body cut before its adoption (the
marker), each package's probe pointed at a target no test has (the named result), the inherited `OPEN`, `MAKE`,
`READONLY` and `RECORD` taken again (each polluted default), a malformed invocation that skips (both packages), and an
empty path taken (`.-open.lock` in the working directory).

Native here: Linux amd64. The Darwin scripted-image owner and the Windows leaf compile here; they run on CI.

### Round 2

Two defects, each reproduced on Linux amd64 with Go 1.27.3 before its fix. Under `-cover` a helper child prints its
named verdict and `PASS`, then `coverage: …`, and `requireNamed` wanted `PASS` last: at caaeefe1 both `exclusive`
probes passed plain under `-race` and failed under `-race -cover` at `requireNamed`, each child exiting 0 with its
fixture intact (`coverage: 0.1% of statements` in internal/backup, `0.0%` in internal/manifest). And the scripted
hdiutil recorded a call before asking whether the image helpers make it: on e37454e1, which adds
`TestScriptedHdiutilRefusesMalformedCommands`, all eight rows (`bogus`; `info -plist extra`; attach with `-verify`, an
empty mount point, no image or an empty image; `detach -force` with an empty target or an extra operand) failed first
at `decoy/calls`, holding the row's argv. Seven children exited 2 on the missing plan; `info -plist extra` moved
`info.count` to 1 and exited 0 with a plist.

`namedVerdict` (c1afa7a8) requires exit 0 and, with CRLF read as LF, the target's verdict line followed by `PASS`
alone or by `PASS` and one coverage line; a table in each package holds it to a helper's captured output, plain and
covered, and to the endings it refuses. `scriptedForms` (a6da3cbb) is the three calls `nested_roots_mount_test.go`
makes, matched by arity and literal flags, any nonempty path, before `calls` is opened: `unknown scripted
subcommand` or `invalid scripted <subcommand> operands`, exit 2, and a missing plan names its subcommand.
`TestTheScriptedHdiutilAnswersItsThreeForms` runs attach, info and detach by the mount path, the paths holding spaces.
On a6da3cbb every leaf passes, and both `exclusive` probes and `busy_seal` pass under `-race -cover` too.

Controls, each in a fresh `git archive` export of a6da3cbb, predicted first, all as predicted: the old `PASS` suffix
check in one package's `requireNamed` turned that package's `exclusive` probe red under `-race -cover`, the child's
named SKIP and coverage line in the failure, and left the other package's green; the form check removed turned
`unknown_subcommand` and `info_extra_operand` red first at `decoy/calls`; attach's check bypassed alone turned its
four rows red and detach's its two, each first at `decoy/calls`, the children exiting 2 on the missing plan. The
unmodified export passed every one of those runs. The Darwin scripted-image tests and the Windows leaves compile here
(`go vet` for darwin/arm64 and windows/amd64) and run on CI.
