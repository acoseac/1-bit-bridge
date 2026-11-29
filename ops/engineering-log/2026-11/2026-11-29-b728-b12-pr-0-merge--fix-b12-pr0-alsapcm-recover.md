## 2026-11-29 — B728 B12 PR 0: main merged in, and its qualification version is 58

Branch `fix/b12-pr0-alsapcm-recover` (PR #1547), head `6a2c0fa3` before this entry's two
commits; the PR's earlier entries are its three of 2026-11-22
(`ops/engineering-log/2026-11/2026-11-22-b728-b12-pr-0*--fix-b12-pr0-alsapcm-recover.md`). This
entry brings main in and gives PR 0 the qualification version after main's; what PR 0 does is
unchanged.

### The base

Main was resolved once, to `ed64e8f6377a3fb21d34df4269fc0d8ff991a2ce`, where
`qualificationVersion` reads 57 (B990, `9b66c2af`). The merge base was `a14a26db`: main is 38
commits past it and changed 341 paths, the branch 19, five of them both.

### The merge, `4fa53341`

A merge commit whose parents are `6a2c0fa3` and `ed64e8f6` (tree `d1a96591`). Git's merge of the
two (`git merge-tree --write-tree`, git 2.53.0, the same under each `-X diff-algorithm`)
conflicted in two files. Each block is two insertions at one point with no base line changed, and
every insertion is kept byte for byte, in the order set on 2026-11-29:

- `ops/History-rules-output.md`, two blocks. At the end of its section "The ALSA reader, the MPD
  client and `bridge output`": PR 0's long form of the `GET /v1/outputs` MPD-gate entry, moved
  there by `9eef1739`, then B1022's long form of the player checklist (#1569, `8ef04ab3`), the
  order of the two entries' pointers in the merged `.claude/rules/output.md` (lines 44 and 54).
  At the file's end: B1022's section, then PR 0's (`28598c45`), the order the two merged in,
  which is the order the file's sections run.
- `ops/b470-native-qualification.md`, one block at its end: main's "Version 57 covers B990"
  paragraph unchanged, then PR 0's, which the next commit renumbers.

`.claude/rules/output.md` and `ops/plan-b728-dsd-capability-design.md` merged with no conflict.
The merged `output.md` is 94,415 bytes, under its 100,000 (the branch's 96,823, main's 97,540),
so no entry moved.

Each resolution was built two ways that had to agree: the conflicted blob with each block's lines
in their order, and main's file with the branch's insertions put in. The runbook's was built a
third way too, the branch's file with main's paragraph put in before its own. The tree was then
built from merge-tree's with the two files resolved, and proven before the worktree moved: the
336 paths main alone changed are main's blobs, the 14 the branch alone changed are the branch's,
and each of the five both changed is the union of the two sides' changes, a hunk both made alike
(the runbook's five references, 56 to 57) counted once.

### The renumbering, `77a8eeba`

Two guarded changes cannot share a version, and PR 0 merges after B990, so it takes 58:

- `internal/player/qualification/version.go`: `qualificationVersion = 58`.
- The runbook's five current references (lines 3, 252, 341, 389 and 428), which
  `TestQualificationRunbookVersion` requires to name `Version` once each.
- PR 0's paragraph in the runbook takes the merge entries' form, "Version 58 covers B728 B12 PR 0
  merged with version 57's tree (2026-11-29):", then PR 0's body word for word (165 words, the
  first lowercased after the colon), then what the merged tree carries from version 57 (B990's
  two guarded `internal/alsapcm` tests, `playback_convert_test.go` and
  `playback_dsd_policy_round2_test.go`), then the closing sentences every bump's paragraph has.
  Main's "Version 57 covers B990" paragraph is unchanged.
- The plan's B12 row (`ops/plan-b728-dsd-capability-design.md:1753`): "PR 0: 58 (main's 57,
  B990's, and one)".

Nothing else ties to the version: the bumps to 55 (`c6d4726d`), 56 (`04db6164`) and 57
(`9b66c2af`) each changed `version.go`, those five references, a paragraph and a log entry, and no
test, golden or digest names the number. Neither the plan nor `ops/History-rules-output.md` names
B990's version, so PR 0's row is the plan's one change; this PR's entries of 2026-11-22 keep 57,
the version they record.

### Runs

- CI's version gate, `go run -tags ts_omit_webclient,ts_omit_debugeventbus
  ./scripts/qualification-version -base <merge base> -head HEAD`, where the merge base of main and
  the head is `ed64e8f6` itself once main is merged: at `4fa53341`, "guarded code changed without
  qualificationVersion increase (57 -> 57)"; at `77a8eeba`, "qualification version OK".
- Before the slot: `make docs-check` ok; cmd/bridge's source guards
  (`TestNoDocblockNamesAnotherDeclaration`, `TestEveryCitedTestNameExists`, `TestNoBlankKeepers`,
  `TestEveryBackgroundGoroutineDrainsOnCleanup`) ok; the qualification package's tests ok; the
  pinned gofmt (`go run cmd/gofmt -l`, go1.27.3) listed a misformatted probe and not `version.go`.
- One slot session at `77a8eeba` (go1.27.3, the release tags, `TMPDIR` and `GOTMPDIR` under the
  checkout's `.tmp`), 2,405 s, the tree clean after it:
  - `make fmt` rewrote nothing; `make vet` clean, and `go vet ./...` clean for darwin/arm64,
    windows/amd64, linux/386 and linux/arm.
  - `make docs-check` ok; `make check-build-tags` OK; the version gate as above.
  - `go test -race -count=1 ./internal/player/qualification/... ./internal/alsapcm/...
    ./internal/player/playback/...`: ok, qualification 4.1 s, alsapcm 112.5 s, playback 4.7 s.
  - The native-integration overlays, as `gate.yml`'s two steps: `./cmd/bridge` 16 passes and
    `./internal/player/playback` 33, none skipped, every name the workflow checks passing.
  - `make test` (P=4, `-timeout 45m`, `TEST_PKGS='-count=1 ./...'`): ok in 2,146.3 s, 94
    packages and none failed (cmd/bridge 2,028.7 s, internal/manifest 1,626.4 s, internal/admin
    1,432.9 s, internal/backup 659.1 s, internal/alsapcm 118.6 s); `make build-all` built the
    release targets (35.3 s).
- With this entry staged: the citation guard, `TestEveryCitedTestNameExists`, and `make
  docs-check` again.

### What stays open

The residuals are backlog B987, as before.
