## 2026-11-29 — B728 B12 PR 3, round 6: the records' wording

Branch `feat/b12-pr3-backend-check` (PR #1550), head `21658ee9` before this round's commits;
the PR's earlier entries are its three of 2026-11-22, 2026-11-23 and 2026-11-29
(`ops/engineering-log/2026-11/2026-11-2[23]-b728-b12-pr-3*--feat-b12-pr3-backend-check.md` and
`ops/engineering-log/2026-11/2026-11-29-b728-b12-pr-3-merge--feat-b12-pr3-backend-check.md`).

### The change

- Wording in the 2026-11-22 entry, the long form in `ops/History-rules-output.md` and one test
  docblock is tightened. What the tests cover is unchanged.
- The merge entry's sentence on the History file's merge attribute now says where it was
  read: the repository sets none, the checkout that made the merge set none of its own, and a
  checkout's own `.git/info/attributes` can set one.
- The plan's row for the candidate names the call that asks again, `explicitNative`, as the
  long form does.

No code, test body, rule or version changes. The comment is in a guarded path, which
version 59 already covers.

### Runs

On the round's final tree, before its last commit:

- The pinned gofmt (`go run cmd/gofmt -l internal/alsapcm/`, go1.27.3) lists nothing.
- `make docs-check` and `make check-build-tags` ok.
- `GOOS=linux go vet -tags ts_omit_webclient,ts_omit_debugeventbus ./internal/alsapcm/` ok.
- cmd/bridge's source guards (`TestNoDocblockNamesAnotherDeclaration`,
  `TestEveryCitedTestNameExists`, `TestNoBlankKeepers` and
  `TestEveryBackgroundGoroutineDrainsOnCleanup`) and internal/api's `TestDSDOutputProtocolTokens`
  ok.
- CI's gate, the version gate among it, runs on the commit.

### What stays open

PR 3's residuals are as its long form in `ops/History-rules-output.md` names them.
