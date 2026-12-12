## 2026-12-12 — B1004 PR 3c: the code-scanning round

Five code-scanning alerts were open on this pull request at `95536be4`: go/path-injection 199 and
178, and go/log-injection 175, 176 and 177. The aim was to close them with input checks the code
scanner recognises, changing no answer the bridge gives. Each of the three parts stopped before an
edit, so no code changes, this entry is the only commit, and the five alerts stay open. What follows
is what the scanner models, so that the next attempt starts from it.

### Premises

Each read in the code at `95536be4`. The scanner's own flows and its alert list were not read: the
code-scanning API was out of reach here.

- **Alert 199, go/path-injection, `internal/directmedia/resolve.go:118`.** The request body's `path`
  (`internal/api/media_url.go:152`) goes through `ResolveChecked` (`:103`), whose result becomes
  `Ask.Path` (`:122`, or `:127` for a rendition), and `Resolve` stats `a.Path` (`resolve.go:118`).
  `mountPath` cleans a copy of its own and checks that copy against `libraryRoot`
  (`classify.go:306-320`), and `Resolve` returns before the signer is asked when the relative path is
  empty (`resolve.go:89-92`); `a.Path` itself passes no check the scanner models.
- **Alert 178, go/path-injection, `internal/fs/fs.go:402`.** `ResolveChecked` stats `resolveParts`'
  `absAbs` (`:322`, returned at `:333`), built from a path the request names; `internal/api` calls
  `ResolveChecked` at `files.go:110`, `:212`, `:308`, `lyrics.go:56`, `:114`, `media_url.go:103`,
  `upscale.go:298` and `waveform.go:119`. `resolveParts` refuses a NUL and any raw `..` segment
  (`fs.go:215-234`), joins onto the root and checks the prefix (`:321-332`). That check admits a path
  that equals the root or has the root's prefix, and where it equals the root the prefix test is never
  made, so the scanner finds no guard over the stat.
- **Alerts 175, 176 and 177, go/log-injection.** Raised at `internal/api/api.go:3191`, `:3193` and
  `:3195`, which at `95536be4` are a comment, `func logRequestFailed` and `args := make(...)`: the
  three log calls are at `:3200` (`l.Info`), `:3202` (`l.Error`) and `:3204` (`l.Warn`), nine lines
  on. The values come in through `loggedErr` and `extra` from three callers: `writeErrorLog`
  (`:3137`, an `error`), `writeFileErrorLog` (`:3152`, `redactWalkErr(err)`, a `string`,
  `upscale.go:85`, and the client's library path under `"path"`) and `outputs_dsd_choice.go:297`
  (`res.Cause`, an `error`, `:93`). `writeFileErrorLog`'s callers are `files.go:121`, `:128`, `:357`,
  `:395`, `:816`, `upscale.go:309`, `:324`, `:398` and `media_url.go:112`. The code changes none of
  these values; slog's handlers quote a CR or an LF and write its escape (the go/log-injection
  bullet of `.claude/rules/auth-tls.md`), which the scanner does not model.

### The forms chosen

Read in the scanner's query library at the release bundled by the action the code-scanning workflow
pins: its `path/filepath` and `strings` model rows, every barrier and barrier-guard row, the
path-injection and log-injection sanitizers, and the data-flow library's type handling.

- **Part A (`internal/fs`, alert 178) and Part B (`internal/directmedia`, alert 199): a
  `filepath.Rel` result checked for a `..` element, the path rebuilt from the root and that result.
  Not modelled.** The library's `filepath.Rel` entry is a taint step from both arguments to the first
  result. No barrier or barrier-guard row names it and no sanitizer does; the only path-injection
  barrier rows are two `mime/multipart` file-name accessors. Besides those and a router's path
  variables, the sanitizers and guards it models are `strings.HasPrefix(x, ...)` on its true branch,
  `!strings.Contains(x, "..")` (or `"../"`, `"..\\"`), `filepath.IsLocal(x)` on its true branch, a
  regexp match, `strings.ReplaceAll` of `".."` or `"."`, `filepath.Clean("/" + x)` and a numeric or
  boolean value. The chosen code reaches its return and its stat on the false branch of
  `strings.HasPrefix(rel, ".."+string(filepath.Separator))` and of `rel == ".."`, which no guard
  covers, and `filepath.Join` carries taint from every argument, so both stats would still be
  flagged. Both parts stopped before an edit, on a form the models show is not modelled.
- **Part C (`internal/api`, alerts 175, 176 and 177): `strings.ReplaceAll` of `"\n"` and `"\r"` into
  their two-character escapes, through a helper every logged value passes. The form is modelled; the
  helper keeps a path the scanner follows.** The library's log-injection sanitizer is any
  `strings.ReplaceAll` (or `strings.Replace` with a negative count, or a `strings.Replacer`) whose
  replaced string is `"\r"` or `"\n"`; the replacement string does not matter. But the helper returns
  every value that is neither a string nor an error unchanged, and the library's data flow prunes no
  path by a value's type (its type compatibility accepts every pair) and gives each clause of a type
  switch the switch's operand. That pass-through branch therefore carries a string or an error on as
  well, so `loggedErr` and each element of `extra` would still reach the three log calls: the change
  would alter the log output and leave the three alerts open. Part C stopped as the wrong fix for its
  goal, and no other fix was made in its place.

### The one change in output

None. No part landed: no status, body, header, log line or stored state changes.

### Red first

Neither run. R1 was Part A's and R2 Part C's, and each part stopped before its test was written.

### Controls

None: no part completed.

### Runs

- Go 1.27.3 (`GOTOOLCHAIN=go1.27.3`, go.mod's version), `GOOS=linux`, tags
  `ts_omit_webclient,ts_omit_debugeventbus`, `TMPDIR=/home/user/onebit/scratch/b1004p3c/cs/tmp`.
- Before any edit: `git status --short` printed nothing, `git rev-parse HEAD` printed
  `95536be4a8bba189001b4a07072bf787b93c96f1`, the branch was `feat/b1004-pr3c-resolver`,
  `go version` reported go1.27.3 and `go env GOOS` linux. `grep -rn 'logRequestFailed(' internal/`
  found the three callers above, and the scanner's library files were read at its pinned release,
  with nothing of it run.
- The gate on this commit is in the pull request's comment.

### Left open

- Part A: alert 178. `internal/fs/fs.go`, `internal/fs/invalid_name_windows_test.go`, the comment at
  `internal/api/files.go:701-710` and `.claude/rules/auth-tls.md` are unchanged.
- Part B: alert 199. `internal/directmedia/resolve.go` is unchanged.
- Part C: alerts 175, 176 and 177. `internal/api/api.go`, `internal/api/client_abort_test.go` and the
  go/log-injection bullet of `.claude/rules/auth-tls.md` are unchanged. That bullet still says to
  dismiss go/log-injection alerts on its grounds; the owner's decision of 2026-12-11 to close these
  three in code instead has no change behind it yet.
