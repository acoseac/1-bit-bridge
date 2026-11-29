## 2026-11-29 — B728 B12 PR 3: main merged in, and its qualification version is 59

Branch `feat/b12-pr3-backend-check` (PR #1550), head `da3c1098` before this entry's three
commits; the PR's earlier entries are its two of 2026-11-22 and 2026-11-23
(`ops/engineering-log/2026-11/2026-11-2[23]-b728-b12-pr-3*--feat-b12-pr3-backend-check.md`).
This entry brings main in and gives PR 3 the qualification version after main's; what PR 3
does is unchanged.

### The base

Main was resolved once, to `779749c57f7a06d2fe0670b01e3f5af205142775`, B728 B12 PR 0's squash
(#1547, tree `a29ad0ff`), where `qualificationVersion` reads 58. The merge base was
`13469404`: main is 24 commits past it and changed 202 paths, the branch 40, 24 of them both:
15 alike (PR 0's files, which this branch was built on: its code, its tests and its three
entries, and `version.go` at 58) and 9 apart.

### The merge, `cd730cd2`

A merge commit whose parents are `da3c1098` and `779749c5` (tree `127dc72d`), made without
`git merge`: `git merge-tree --write-tree` (git 2.53.0) gave the tree and four conflicted
files, which were resolved and put into that tree in an index of their own; the tree was
proven, then the worktree moved onto it (`git read-tree -m -u`), `MERGE_HEAD` was written and
`git commit -F` made the commit. Each conflict is at one point where both sides inserted and
no base line changed, but for the plan's row:

- `internal/player/policy/policy.go`, after `decide`: main's `dopKeptOut` (B1043), then this
  branch's `explicitNative`, each byte for byte. The rest of the file merged with no conflict:
  main's B1045 confirmation in `reading.dop`, `decide`'s doc and the auto rows' `keptOut`, and
  this branch's `Plan.Candidate` and the explicit native's case calling `explicitNative`.
- `ops/History-rules-output.md`, two blocks. At the end of "The ALSA reader, the MPD client
  and `bridge output`": the long form of the `GET /v1/outputs` MPD-gate entry both sides added
  (PR 0's), once, then B1022's long form of the player checklist, the order of their pointers
  in the merged `.claude/rules/output.md`. At the file's end: B1022's section, PR 0's once,
  then PR 3's whole, the order they merged in, which is main's file with PR 3's section after
  it. The repository sets no merge attribute for the file, and the checkout that made the
  merge set none of its own (`git check-attr merge` answered unspecified there), so git merged
  it as any other text and showed both blocks. A checkout can set one in its own
  `.git/info/attributes`; one that sets `merge=union` for it keeps both sides' lines with no
  conflict shown, which can repeat a block.
- `ops/b470-native-qualification.md`, at its end: main's "Version 58 covers B728 B12 PR 0
  merged with version 57's tree" paragraph in place of this branch's "Version 57 covers B728
  B12 PR 0 (2026-11-22)", the very lines PR 0's renumbering (`77a8eeba`) replaced with it,
  then PR 3's paragraph as it stood, which the next commit renumbers.
- `ops/plan-b728-dsd-capability-design.md`, the B12 row of the table of the paths each PR
  guards: this branch's text with main's count for PR 0, "PR 0: 58 (main's 57, B990's, and
  one)".

Each resolution was built two ways that had to agree: from the conflicted blob block by block,
and from main's file with the branch's changes put in (the plan's also from the branch's file
with main's put in, every hunk of each side placed by its context, the row apart). The tree was
proven before the worktree moved: the 178 paths main alone changed are main's blobs, the 16
the branch alone changed the branch's, the 15 both changed alike that one blob, the five both
changed that merged clean (`.claude/rules/output.md`, `CLAUDE.md`,
`internal/admin/static/app.js`, `internal/player/playback/dsd_policy.go` and
`internal/player/policy/choice.go`) git's own merge of the two, and the four conflicted files
their resolutions. Against main the result adds to each of the nine the branch's change alone,
and against the branch main's alone, but for the runbook's PR 0 paragraph and the plan's row.
PR 0's guarded production files (`internal/player/playback/native.go`, and
`internal/alsapcm/`'s `device.go`, `device_native.go`, `doc.go`, `sink_dsd.go`,
`sink_dsd_open.go` and `sink_dsd_writer.go`) are main's: `git diff 779749c5 HEAD` over them is
empty. The merged `.claude/rules/output.md` is 95,437 bytes, under its 100,000, and
`CLAUDE.md` 60,895, so no entry moved.

### The policy's merged decision

`decide` keeps each change in an arm of its own. The auto arm asks `dopKeptOut` and plays no
DoP where it keeps DoP out (B1043); the explicit native arm is `explicitNative`, whose
`native_check_required` refusal carries the candidate the DSD check may play (PR 3). Neither
function calls the other: `dopKeptOut` reads the migration's marker and the DAC's DoP
confirmation, `explicitNative` the native facts, the cap and whether the DAC is vouched for,
and B1045's narrowing of a migration's confirmation (`reading.dop`, `Choose`) is DoP's alone.
So no design choice was needed, and each holds where its tests say, all green on the merged
tree: `TestAMigratedAutoWithoutAllowDoPPlaysNoDoP` (`internal/player/policy/optout_test.go:105`:
a migrated `auto` whose `allowDoP` is false or unset plays no DoP, while `allowDoP` true, no
marker and a marker of no mode play it as before), `TestAUsersConfirmationReplacesTheMigrations`
(`migrated_dop_test.go:86`: a user's confirmation replaces the migration's under the same
firmware), and `TestOnlyANativeCheckRequiredRefusalCarriesACandidate` (`candidate_test.go:126`:
a generic board's rate above the cap refuses `native_check_required` with no candidate) beside
`TestTheCandidateIsThePlanACleanAnswerGives`.

### The renumbering, `f97ea442`

Two guarded changes cannot share a version, and PR 3 merges after PR 0, so it takes 59:

- `internal/player/qualification/version.go`: `qualificationVersion = 59`.
- The runbook's five current references (lines 3, 252, 341, 389 and 428), which
  `TestQualificationRunbookVersion` requires to name `Version` once each.
- PR 3's paragraph takes the merge entries' form, "Version 59 covers B728 B12 PR 3 merged with
  version 58's tree (2026-11-29):", then its body as it was but for the note of when its
  candidate test came, then its own statement of what changes for a DAC ("No guarded
  production file changes, and no byte a DAC is given changes."), then what the merged tree
  carries from version 58 (its guarded files as main has them, byte for byte, PR 0's panic
  containment among them), then the closing sentences every bump's paragraph has. Its last
  sentence, on the renumbering this commit makes, went.
- PR 0's paragraph gets back the qualifier its renumbering left out, "No byte a DAC is given
  changes: what does not panic plays as before.", the words of its paragraph of 2026-11-22.
- The plan's B12 row: "PR 3: 59 (main's 58, PR 0's, and one)", and
  `playback_dsd_check_candidate_test.go` among PR 3's guarded tests, which its inventory had
  left out.

Main's paragraphs for 57 and 58 and their other mentions stay as they are, but for that
qualifier. Nothing else ties to the version: no test, golden or digest names the number, no
rules file or `ops/History-rules-output.md` names PR 3's, and this PR's entries of 2026-11-22
and 2026-11-23 keep 58, the version they record.

### Runs

- CI's version gate, as `gate.yml`'s step runs it, the merge base of main and the head being
  `779749c5` itself: at `cd730cd2`, "guarded code changed without qualificationVersion
  increase (58 -> 58)"; at `f97ea442`, "qualification version OK". The guarded paths the head
  changes against main are PR 3's three `internal/alsapcm` tests and `version.go`.
- At `f97ea442`, before this entry: the pinned gofmt (`go run cmd/gofmt -l`, go1.27.3) listed
  a misformatted probe and none of the merged or edited Go files; `make docs-check` ok;
  cmd/bridge's source guards (`TestNoDocblockNamesAnotherDeclaration`,
  `TestEveryCitedTestNameExists`, `TestNoBlankKeepers` and
  `TestEveryBackgroundGoroutineDrainsOnCleanup`) and internal/api's `TestDSDOutputProtocolTokens`
  ok; the qualification package's tests and the policy tests above ok.
- The gate on this entry's own commit, the head of this merge (fmt, vet, the race runs, both
  native-integration suites, `make test` and `make build-all`), is reported with the merge: a
  record cannot hold the runs made on its own commit.

### What stays open

PR 3's residuals are as its long form in `ops/History-rules-output.md` names them.
