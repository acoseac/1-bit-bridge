## 2026-12-04 — Lows 22: four Lows from B927 and B766, a test and two records

Branch `fix/lows22-tests-and-records`, from main 5294c3bb. Each item was read at that base before
it changed, and none needed a change of production code. Commits: 309dd0ff (the test), e185125a
(the two records' corrections) and the commit that adds this entry. The test's lines against the
base: 5 added and 2 removed, in `internal/backup/restore_reads_test.go` alone.

### B1134: a restore stopped at a read that does not answer (B927)

1. `TestARestoreStoppedAtAReadThatDoesNotAnswerWritesNothing` searched the whole error for
   `.bridge-bak-` (198 at the base). Every error it reads names the read's own path below the
   snapshot, `filepath.Join(snap, name)` (`readStopped`, `internal/backup/restore_source.go`
   377-386), and with it the test's temp dir, so a temp dir whose name holds `.bridge-bak-` failed
   every row that stages nothing, `stage bridge.db` at `opened` among them, though no file was
   made. The case now cuts the error after that path (200), which it already requires (194), and
   in the rest requires, for the staged rows, the staging clause naming the parked stage's file,
   `that read was writing ` and the file with the comma after it (201, 206), and for the others
   no staging clause (201). The line's other condition, a read given up said so, reads the whole
   error as before.
2. Covered at the base: nothing changed, and no control ran. It held that `requireUntouched`
   ignores the staging files, so that nothing checked the parked stage's file was gone once its
   worker had ended; it fails on every staging file but those its caller names
   (`restore_config_turn_test.go` 88-93), and the case calls it naming none once the worker has
   ended (213 at the base, 216 now).

Red first, at 5294c3bb, the case alone, `TMPDIR` a directory under `.tmp` named
`x.bridge-bak-that read was writing y`, which holds `.bridge-bak-` and the clause's words: the
eight rows that stage nothing failed, each by the check at 198 (its message at 199), and the two
staged rows passed; no other check failed. With the change the same run passed all ten. A first
attempt passed whole and was no red: its runner had set `GOTMPDIR`, and Go 1.27.3's `t.TempDir`
makes its directories under `GOTMPDIR` wherever that is set (`src/testing/testing.go` 1575 and
1615), so the case's paths held nothing of that `TMPDIR`; the red above ran with `GOTMPDIR` unset.

Controls, each predicted in writing before it ran, `readStopped` changed in an overlay of
`restore_source.go` over 309dd0ff, the case alone, nothing tracked edited, every one as predicted:

- the staging clause never added: the two staged rows red, by the clause's check and the naming
  check (messages at 202 and 207); the eight others green;
- the clause naming the staging file's directory: the two staged rows red by the naming check
  alone (207), the eight others green;
- the clause added where nothing was staged too: the eight rows that stage nothing red (202), the
  staged rows green.

### B1129: the records of B766's invalid Windows names

3. The B766 entry says the lines of its last section are e9d4d0cd's, and its red-first quote
   reads `files_test.go:925`; at e9d4d0cd that premise check is at 932 (read there), as the
   control's quote in the same section shows. The entry keeps the quote and says now: "Line 925
   is the location the red-first run reported with the old encoding; at `e9d4d0cd` the check is
   at line 932." The run was not made again.
4. The B766 entry's residual (under The rule) and the rule's long form in
   `ops/History-rules-scanner.md` named two causes the guard also takes, a link below the root
   whose target Windows refuses and a filesystem answering errno 123 for another cause, and
   called both "the operator's own broken link, which no client can play under either answer".
   The guard asks only the child's errno and whether the root stats (`ResolveChecked`,
   `internal/fs/fs.go` 406-410), which shows nothing of what the other causes are: both now keep
   that explanation on the link alone and leave the other causes unspecified, as the comment
   above `ResolveChecked` (387-396) does. No line under `.claude/rules/` carries the claim at the
   base (`scanner.md`'s B766 line, 81, holds none of it), so none changed.

### Runs

Every Go command on go1.27.3 with `GOPROXY=off`, the release tags and a scratch `TMPDIR` under
`.tmp`.

- The red first and the run with the change, as above: at the base 8 rows failed and 2 passed,
  with the change all 10 passed.
- On e185125a: the case with `-count=3`, ok, 30 subtests passed (57 s); with `-race -count=5`,
  ok, 50 passed, no race reported (188 s); in the shared build lock, `make fmt` (no file
  rewritten) and `make vet`, clean.
- On this entry, staged before they ran: `make docs-check`, and cmd/bridge's citation and
  docblock guards (`TestEveryCitedTestNameExists`, `TestNoDocblockNamesAnotherDeclaration`) with
  `-count=1`, the citation guard reading this entry once it is tracked. The branch's report
  gives their results: all three passed with this entry staged.
