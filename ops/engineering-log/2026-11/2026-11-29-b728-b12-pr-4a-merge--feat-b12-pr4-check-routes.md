## 2026-11-29 — B728 B12 PR 4a: main merged in, and its qualification version is 60

Branch `feat/b12-pr4-check-routes` (PR #1564), head `c1e45ce0` before this entry's three
commits; the PR's earlier entries are its four of 2026-11-24
(`ops/engineering-log/2026-11/2026-11-24-b728-b12-pr-4a*--feat-b12-pr4-check-routes.md`).
This entry brings main in and gives PR 4a the qualification version after main's; what PR 4a
does is unchanged.

### The base

Main was recorded once, as `e68bb4663240376890b02901032225ff0276ae46`, B728 B12 PR 3's squash
(#1550, tree `6ea80478`, its parent `779749c5`), where `qualificationVersion` reads 59. This
branch was built on PR 3's branch at `da3c1098`, before that branch merged main. A squash puts
none of a branch's commits on main, so git's own merge base of the two heads is `13469404`, a
main commit PR 3's branch already held, and a merge from there would meet PR 3's whole change
on both sides; the merge was given `da3c1098`, the tree this branch started from, as its base.
Against it main changed 192 paths and the branch 22, 7 of them both: one alike (`version.go` at
59, the branch's own bump from 58 and PR 3's renumbering on main) and six apart. Main has one
commit past the recorded one as this entry is written (`230e2cbf`, #1593), which changes no
guarded path and no path this branch changes, and reads 59.

### The merge, `f5d796ca`

A merge commit (tree `dc39db54`) whose parents are `c1e45ce0`, the first, and `e68bb466` (tree
`6ea80478`), made without `git merge`. `git merge-tree --write-tree --merge-base=da3c1098 c1e45ce0 e68bb466`
(git 2.53.0), its output and exit status written to files and never piped, exited 1 with tree
`061877d2`, which holds the two conflicted files with their markers, and merged with no
conflict the four other files the two sides changed apart: `.claude/rules/output.md`,
`CLAUDE.md`, `internal/alsapcm/playback_dsd_check_test.go` and `ops/History-rules-output.md`.
The two resolutions went into that tree in an index of its own, the tree was proven (the next
section), then the worktree moved onto it (`git read-tree -m -u`), `MERGE_HEAD` was written and
`git commit -F` made the commit. No line of the staged tree begins with seven `<` or seven `>`.
Each file conflicted at two points, each resolved on its own from the side named, no file
taken whole from either side:

- `ops/b470-native-qualification.md`, line 252, the one line both sides changed: main
  renumbered it to 59 in its old wording, and this branch reworded it ("These rules were first
  written at qualificationVersion 4") at the same 59. The branch's wording stands, at 59 until
  the next commit.
- The same file's end: main replaced the base's paragraph for PR 3, "Version 58 covers B728 B12
  PR 3 (2026-11-22)", with "Version 59 covers B728 B12 PR 3 merged with version 58's tree
  (2026-11-29)", and this branch added PR 4a's paragraph after the base's. Main's paragraph
  stands, then PR 4a's as it stood, which the next commit renumbers; the base's went.
- `ops/plan-b728-dsd-capability-design.md`, the paragraph on the candidate a
  `native_check_required` refusal carries (line 512): main's wording, "`explicitNative` asked
  again with vouched true", where this branch had "decide's explicit native (`explicitNative`)
  asked again".
- The same file's B12 row of the table of the paths each PR guards: main's text for PR 0 and
  PR 3, PR 3's `playback_dsd_check_candidate_test.go` included, then this branch's description
  of PR 4a and its cut to PR 4b in place of main's cut to PR 4. The branch's description named
  two of PR 4a's three guarded tests; the resolution names `playback_dsd_check_races_test.go`
  beside them. Its version cell kept "PR 4a: 59", which the next commit renumbers.

### The stack's collapse, proven

The merge was compared with this branch's own change, `da3c1098..c1e45ce0`, path by path:
`git diff --name-status` of main against the merge beside that of `da3c1098` against
`c1e45ce0`, on the merge's tree before the worktree moved, then at the merge commit and at the
renumbering's.

- At the merge, 21 paths differ from main and the branch's own change has 22: the one more is
  `version.go`, which the two sides leave alike at 59.
- The 15 paths the branch alone changed are its blobs and modes, as `c1e45ce0` has them: the two
  new `internal/alsapcm` tests (`playback_dsd_check_answer_test.go`,
  `playback_dsd_check_races_test.go`), `internal/api/outputs_dsd_choice_test.go`, eight files of
  `internal/player/playback` (`backend.go`, `dsd_check.go`, `dsd_check_answer_internal_test.go`,
  `dsd_check_gate_test.go`, `dsd_choice.go`, `dsd_contain.go`, `dsd_view.go`, `tone.go`) and its
  four entries of 2026-11-24.
- The four files both sides changed that merged clean add and remove, against main, exactly the
  lines the branch's change adds and removes, counted as multisets with no headers or offsets:
  `.claude/rules/output.md` (3 added, 2 removed), `CLAUDE.md` (1, 1),
  `internal/alsapcm/playback_dsd_check_test.go` (66, 26) and `ops/History-rules-output.md`
  (35, 7). Main's docblock above `TestAChecksCleanupThatIsNotConfirmedKeepsTheDevice`, 18
  lines since PR 3's last changes shortened it, is the merge's as main has it.
- The 185 paths main alone changed are main's blobs, PR 3's files this branch never changed
  among them: `internal/player/policy/policy.go` and PR 3's entry of 2026-11-22 are main's byte
  for byte.
- The two conflicted files differ from the branch's change by what main already had and the
  resolutions alone: in the runbook, all five references read 59 on main: four carry over
  word for word, and line 252 takes the branch's wording over main's, still at 59 in the merge commit; in the plan, the candidate paragraph is
  main's, so the branch's rewording of it is not in the merge, and the B12 row is the resolution
  above. At the renumbering's head the same comparison adds to these `version.go` at 60, the
  runbook's five references and PR 4a's paragraph, and the row's version cell, and nothing else.
- The merged `.claude/rules/output.md` is 97,560 bytes, under its 100,000, and `CLAUDE.md`
  61,250, under its 64,000; `.claude/rules/player.md`, which this branch does not change, is
  main's 99,642. No entry moved.

### The renumbering, `977c0df6`

Two guarded changes cannot share a version, and PR 4a merges after PR 3, so it takes 60:

- `internal/player/qualification/version.go`: `qualificationVersion = 60`.
- The runbook's five current references (lines 3, 252, 341, 389 and 428), which
  `TestQualificationRunbookVersion` requires to name `Version` once each, line 252 in this
  branch's wording.
- PR 4a's paragraph takes the merge entries' form, "Version 60 covers B728 B12 PR 4a merged with
  version 59's tree (2026-11-29):", then its body as it was, wrapped anew, then its own statement
  of what changes for a DAC as it was ("No guarded production file changes, and no byte a DAC
  is given changes."), then what the merged tree carries from version 59 (its guarded files as
  main has them, byte for byte, the other tests of PR 3's check among them, and
  `playback_dsd_check_test.go`, the one guarded file both sides changed, with main's lines and
  PR 4a's alike), then the closing sentences every bump's paragraph has, at 60. Its last
  sentence, on the renumbering at the merges, went.
- The plan's B12 row: "PR 4a: 60 (main's 59, PR 3's, and one)".

Main's paragraphs for 57, 58 and 59 stay as they are. Nothing else ties to the version: no test,
golden or digest names it (the qualification package's own tests write versions of their own
into scratch trees), no rules file or `ops/History-rules-output.md` names PR 4a's, and this PR's
entries of 2026-11-24 keep 59, the version they record.

### Runs

The first runs at 60, at `977c0df6`, the head before this entry, whose commit adds this file
alone: go1.27.3 (`GOTOOLCHAIN=go1.27.3`), the release tags, `TMPDIR` and `GOTMPDIR` under the
worktree's `.tmp`, in one build slot session from 22:00 to 22:41 UTC, the tree clean before and
after it.

- CI's version gate, as `gate.yml`'s step runs it, the merge base of the recorded main and the
  head being `e68bb466` itself: at `977c0df6`, "qualification version OK"; at the merge
  `f5d796ca`, "guarded code changed without qualificationVersion increase (59 -> 59)", exit 1.
  The guarded paths the head changes against main are PR 4a's three `internal/alsapcm` tests
  and `version.go`.
- `make fmt` (nothing rewritten), `make vet`, `make test` (`-race -p 4 -count=1 ./...`: 2,153 s,
  94 packages ok, none failed; cmd/bridge 2,029 s, internal/manifest 1,626 s, internal/admin
  1,434 s), `make build-all` (44 s), `make docs-check`, `make check-build-tags`, and `go vet
  ./...` for GOOS linux, darwin and windows: each exit 0.
- `go test -race -count=1` over `./internal/player/...` and `./internal/alsapcm/...` with the
  release tags: 18 packages ok (internal/alsapcm 157 s), exit 0.
  `TestTheSlotsBoundKeepsTheRefusalsOrder` passed there and in `make test`, and alone with `-v`
  afterwards, its three cases each PASS, "the bound and the probe's end ready together" among
  them.
- Both native-integration suites as `gate.yml` runs them, under `-race`, the overlay generated
  by `scripts/native-integration-overlay.py` from the committed tree, with `-count=1`: 16
  `TestNativeIntegration` tests in cmd/bridge and 33 in playback passed, `go test` exit 0 for
  each. The lines CI requires by name, and `TestNativeIntegrationSuccessfulCutReplacement`, as the
  two runs printed them:

  ```
  cmd/bridge (ok, 20.198s):
  --- PASS: TestNativeIntegrationDoPProbeRequiresAcknowledgement (0.10s)
  --- PASS: TestNativeIntegrationDoPProbeEvidence (4.49s)
  --- PASS: TestNativeIntegrationDoPProductionRefusals (0.67s)
  --- PASS: TestNativeIntegrationDoPEnvelope (2.60s)
  --- PASS: TestNativeIntegrationDoPBackendLifecycle (1.98s)
  --- PASS: TestNativeIntegrationApprovedNativeDoPNative (1.93s)
  internal/player/playback (ok, 2.981s):
  --- PASS: TestNativeIntegrationDoPThroughEngine (0.20s)
  --- PASS: TestNativeIntegrationDoPRetiring (0.18s)
  --- PASS: TestNativeIntegrationDoPTransitions (0.14s)
  --- PASS: TestNativeIntegrationApprovedDoPConstructor (0.48s)
  --- PASS: TestNativeIntegrationSuccessfulCutReplacement (0.02s)
  ```
- `TestQualificationRunbookVersion`, its five references at 60: ok.

### What stays open

PR 4a's residuals are as its entries of 2026-11-24 and its long form in
`ops/History-rules-output.md` name them.
