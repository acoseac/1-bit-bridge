## 2026-12-12 — B1004 PR 3c: the code-scanning round, second pass

Five code-scanning alerts were open on this pull request: go/path-injection 178 and 199, and
go/log-injection 175, 176 and 177. By the owner's decision of 2026-12-11 on #1644 they are answered
in code, never dismissed: each flagged value now passes an input check the code scanner recognises,
and no answer the bridge gives changes but one change in log output. Three commits on `65241605`,
one a part: `e4828f7b` (Part A, alert 178), `87aaa443` (Part B, alert 199) and `6ba7e15d` (Part C,
alerts 175, 176 and 177). Whether each alert reads fixed is the code-scanning run's on the pushed
head.

### Premises

Flows not read: the code-scanning API was out of reach here, so neither the alerts' flows nor the
list of open alerts was read. The sites, read in the code at `65241605`:

- **Alert 178, `internal/fs/fs.go:402`.** `ResolveChecked` (`:397`) stats `resolveParts`' answer
  (`:214`), which `:330` checked as `absAbs != ri.abs && !strings.HasPrefix(absAbs, ri.prefix)`
  before the return at `:333`. The root itself reached that return without passing the prefix
  check's true branch, so the return was not dominated by it. `ri.abs` and `ri.prefix` come from the
  configured roots, never from the request.
- **Alert 199, `internal/directmedia/resolve.go:118`.** `Resolve` (`:82`) stats `a.Path`, the answer
  of `ResolveChecked` (`internal/api/media_url.go:103`) put in the `Ask` at `:122`, or at `:127` for
  a rendition. `mountPath` (`classify.go:306`) checks a cleaned copy of it (`:312`) inside another
  function, so `a.Path` itself passed no check the scanner models. The other caller of `Resolve`,
  `media_url.go:99`, asks for a routed track with no path, which the classifier answers before the
  signer is asked: an early return, never the stat.
- **Alerts 175, 176 and 177, the three log calls of `logRequestFailed`** (`internal/api/api.go:3193`;
  the calls at `:3200` `l.Info`, `:3202` `l.Error` and `:3204` `l.Warn`; the alerts name lines nine
  higher, from an older commit). It took `loggedErr` and `extra` as `any` from three callers:
  `writeErrorLog` (`:3137`, an `error`), `writeFileErrorLog` (`:3152`, `redactWalkErr`'s string,
  then the library path under `"path"`) and `outputs_dsd_choice.go:297` (an `error`).
- **What an error reaching those callers is written as.** Go 1.27.3's text handler writes a value of
  kind any by its `AppendText`, else its `MarshalText`, else `%+v`, which asks a `Format` method
  first (`log/slog/text_handler.go:102-126`); the JSON handler writes an error by its `MarshalJSON`,
  else its `Error()` (`log/slog/json_handler.go:128-135`); both resolve a `LogValue` first
  (`log/slog/handler.go:476`). A type check of every package of `./internal/api`'s build from its own
  source (`go list -deps`, the standard library included and `unsafe` alone left out: 386 packages
  for linux, 397 for windows, 407 for darwin), reading each package-level named type's pointer method
  set, promoted methods included, found no type with an `Error` method beside a `Format`,
  `AppendText`, `MarshalText`, `MarshalJSON` or `LogValue` one; its positive control, four such types
  (`Format` on a pointer receiver, the same promoted by embedding, `MarshalText` and `LogValue` on a
  value receiver, `AppendText` alone), found all four. So both handlers write each error these
  callers are given as its `Error()`.
- **The same check over the whole binary's build** (`./cmd/bridge`: 781 packages for linux, 808 for
  windows, 793 for darwin) found three types, all in `tailscale.com` v1.104.5: `setting.RawItem`,
  whose `Error` returns an `error`, is no error; `setting.ErrorText`'s `MarshalText` returns its
  `Error()` bytes (`util/syspolicy/setting/errors.go:61-62`), written the same either way; and
  `tailcfg.RegisterResponseView`, whose `MarshalJSON` would differ, is a view of the control plane's
  registration response, whose `Error` field the module's control client reads as a string
  (`control/controlclient/direct.go:854-855`), while `internal/api` takes nothing of that module's
  but a status snapshot that carries no error (`admin.TailscaleProvider`'s `Status()`).

### The forms chosen

Read in the scanner's query library at the release bundled by the action the code-scanning workflow
pins: the path-injection and log-injection sanitizers and guards, and the `path/filepath` and
`strings` model rows.

- **Part A (`internal/fs`, alert 178): the root case first, then the prefix check, as two
  statements.** `if absAbs == ri.abs { return root, suffix, ri.abs, nil }`, then
  `if !strings.HasPrefix(absAbs, ri.prefix) { return "", "", "", ErrBadPath }` and
  `return root, suffix, absAbs, nil`. It rests on the path-injection guard `strings.HasPrefix(x, …)`,
  which guards `x`, its first argument, in the blocks its true branch dominates: every answer but the
  root leaves on that branch, and the root returns `ri.abs`, the configured root, equal byte for byte
  to `absAbs` there. It admits and refuses what `:330` did, on every OS, and returns the same bytes.
  Of the other guards modelled, `filepath.IsLocal` refuses a reserved name and a `C:` first segment
  on Windows, and `!strings.Contains(x, "..")` a name such as `..foo`, so either would change
  answers. `TestResolveAdmitsANameThatBeginsWithTwoDots` pins what the two statements admit.
- **Part B (`internal/directmedia`, alert 199): `mountPath`'s prefix check, repeated on the value the
  stat reads.** `mountPrefix(libraryRoot)` is the prefix `mountPath` computed, factored out, its
  answers unchanged; `Resolve` copies `a.Path` into `path`, returns `OutcomeUnavailable` unless
  `strings.HasPrefix(path, mountPrefix(st.LibraryRoot))`, and stats `path`. It rests on the same
  guard. It is reached only where the relative path `mountPath` returned is set, so
  `filepath.Clean(a.Path)` has the prefix, and `a.Path`, a `filepath.Abs` result, is clean already:
  it refuses nothing that reaches it.
- **Part C (`internal/api`, alerts 175, 176 and 177): `oneLine`, the `strings.ReplaceAll` of `"\n"`
  and then of `"\r"` into their two-character escapes, over every string the function logs.**
  `logRequestFailed` takes `code`, `loggedErr` and the elements of `extra` as strings alone and logs
  each through `oneLine`, the keys in `extra` included; `status` stays an `int`. Its callers pass
  `err.Error()`, `redactWalkErr`'s string and `res.Cause.Error()`. It rests on the log-injection
  sanitizer, any `strings.ReplaceAll` (or `strings.Replace` with a negative count, or a
  `strings.Replacer`) whose replaced string is `"\r"` or `"\n"`, whatever its replacement. No value
  reaches the log calls' arguments as `any` before `oneLine`, so no branch passes one through.
- **The first pass's forms were not modelled**
  (`ops/engineering-log/2026-12/2026-12-12-b1004-pr-3c-code-scanning--feat-b1004-pr3c-resolver.md`):
  for Parts A and B, a `filepath.Rel` result checked for a `..` element, where `filepath.Rel` is a
  taint step from both arguments and never a barrier; for Part C, a helper that returned every value
  neither a string nor an error unchanged, a branch the data flow follows with a string or an error
  too, since it prunes no path by a value's type.

### The one change in output

A value on the request-failed line that holds a CR or an LF is written with the two-character
escapes `\n` and `\r` in place of the raw characters. Go 1.27.3's text handler quotes a value holding
a raw CR or LF and leaves a backslash unquoted (`log/slog/text_handler.go:148-170`), so
`errors.New("a\nb")` was logged as `err="a\nb"` and is now logged as `err=a\nb`; the JSON handler
writes `"a\\nb"` where it wrote `"a\nb"`. Every other value is written byte for byte as before, and
no status, body, header or stored state changes. `TestARequestFailedLineHoldsNoLineBreak` pins it.

### Red first

- **R1, Part A, at `65241605` with Part A's test alone added.** Predicted, as written: "green.
  `TestResolveAdmitsANameThatBeginsWithTwoDots` passes at the base: `Resolve` of `..foo/x.flac`,
  `a/..b.flac` and `x..y/z.flac` each return `filepath.Join(root, filepath.FromSlash(p))` and a nil
  error, because `resolveParts` refuses a raw segment only when it equals `..` (a name that begins
  with or holds two dots is a name), and the joined path has the root's prefix; `ResolveChecked` of
  each returns that path and a regular file's info; `Resolve("")` and `Resolve("/")` return
  `filepath.Abs(root)`, the root case of `:330`'s `&&`; off Windows,
  `New([]string{"/"}).Resolve("..etc/x")` returns `/..etc/x` (the prefix of root `/` is `/` after
  the TrimSuffix). Every other test S selects is green as well (nothing else changes). This is a
  guard, not red-first; K1 and K2 show it bites." **Result: green, as predicted**: exit 0, 73
  `--- PASS` lines, no `--- FAIL`, and one `--- SKIP`, the Windows-only
  `TestResolveAcceptsFilesystemRootWindows`.
- **R2, Part C, at `87aaa443` with Part C's test alone added.** Predicted, as written, "by assertion
  of `TestARequestFailedLineHoldsNoLineBreak` (each a `t.Errorf`): 1. Call 1 (`writeFileErrorLog`,
  library path `"Artist/A\nB\r.flac"`, error `"read\r\nfailed"`, no middleware): the buffer is one
  line with no other raw CR or LF: green, because slog's text handler quotes a value holding a raw CR
  or LF and writes each as `\r` / `\n` inside the quotes. 2. Call 1: the line holds
  `path=Artist/A\nB\r.flac` (literal backslashes, unquoted): red; the line holds
  `path="Artist/A\nB\r.flac"`, quoted. 3. Call 1: the line holds `err=read\r\nfailed` unquoted: red;
  it holds `err="read\r\nfailed"`. 4. Call 2 (`writeErrorLog`, `errors.New("a\nb")`): the line holds
  `err=a\nb` followed by a space or the line's end: red; it holds `err="a\nb"`. 5. Call 3
  (`writeErrorLog`, `errors.New("plain")`): the line holds `err=plain` followed by a space or the
  line's end: green, unchanged. So exactly three reds (2, 3, 4), each from an assertion; every other
  test S selects green." **Result: as predicted**: exit 1, 73 `--- PASS` lines, one `--- FAIL`
  (`TestARequestFailedLineHoldsNoLineBreak`) and the one Windows-only `--- SKIP`; its three
  `t.Errorf` lines were `client_abort_test.go:175` twice, the `path=` and `err=read…` assertions
  (the line held `err="read\r\nfailed" path="Artist/A\nB\r.flac"`), and `:182`, `err=a\nb` (the line
  held `err="a\nb"`); the one-line check (`:171`) and the `err=plain` check (`:188`) printed nothing.
  No build failure, panic or skip.

### Controls

Each prediction was written, by test and row, before its run; each change was made once, its
anchored test run, the file restored with `git checkout -- <file>` and `git diff --exit-code` clean,
and S green after: 73 `--- PASS` lines at `e4828f7b` and at `87aaa443`, 74 at `6ba7e15d`, and the
one Windows-only `--- SKIP` each time. Every red came from an assertion, never from a build failure,
a panic or a skip.

- **K1, at `e4828f7b`**: the prefix check made
  `!strings.HasPrefix(absAbs, ri.prefix) || strings.Contains(absAbs, "..")`;
  `^TestResolveAdmitsANameThatBeginsWithTwoDots$`. Predicted and observed: seven `t.Errorf` lines,
  `fs_test.go:117` (`Resolve`) and `:121` (`ResolveChecked`) for each of the three names, and `:131`
  for `..etc` under `/`; the root rows green, the root returning before the changed check.
- **K2, at `e4828f7b`**: the root case's return made `return "", "", "", ErrBadPath`;
  `^(TestResolveAdmitsANameThatBeginsWithTwoDots|TestResolveEmptyPathIsRoot)$`. Predicted and
  observed: the root rows alone, `fs_test.go:126` for `""` and `"/"`, and
  `TestResolveEmptyPathIsRoot`'s `t.Fatalf` at `:56`.
- **K3, at `87aaa443`**: the guard's prefix made `mountPrefix(st.LibraryRoot)+"x"`;
  `^(TestADirectAnswerIsRelayedAndItsFactCleared|TestASecondStatThatMovedIsRecordedAndClassifiedAgain|TestOneResolutionIsClassifiedAndSentAsTheFileItResolvedTo)$`.
  The signer is never asked and every resolve is answered 503 `media_unavailable`. Predicted and
  observed: in `TestADirectAnswerIsRelayedAndItsFactCleared`, each of its three rows red on the
  answer (`media_url_linux_test.go:123`) and on the fact left (`:129`), its `Cache-Control` check
  green, then `t.Fatalf` at `:134` (the signer asked 0 times, want 3), so the check of the mint's
  body (`:140`) did not run; in `TestASecondStatThatMovedIsRecordedAndClassifiedAgain`, the direct
  and the bridge answer's rows red on `wantBridge` (`:353`) and the recorded fact (`:359`), the 403,
  400 and 429 rows red on `wantRouteError` (`:355`), and the five rows that expect 503
  `media_unavailable` green; in `TestOneResolutionIsClassifiedAndSentAsTheFileItResolvedTo`,
  `t.Fatalf` at `:501`, so the check of the signer's request (`:505`) did not run.
- **K4, at `6ba7e15d`**: `oneLine`'s `"\r"` replacement dropped;
  `^TestARequestFailedLineHoldsNoLineBreak$`. Predicted and observed: `client_abort_test.go:175`
  twice, the `path=` and `err=read…` assertions, each value then holding a raw CR and written quoted
  (the line held `err="read\r\\nfailed" path="Artist/A\\nB\r.flac"`); `:171`, `:182` and `:188`
  green.
- **K5, at `6ba7e15d`**: `"err", loggedErr` in place of `"err", oneLine(loggedErr)`; the same test.
  Predicted and observed: `client_abort_test.go:175` once, the `err=read…` assertion (the line held
  `err="read\r\nfailed"` beside `path=Artist/A\nB\r.flac`, unquoted), and `:182` (`err="a\nb"`);
  `:171` and `:188` green.

### Runs

- Go 1.27.3 (`GOTOOLCHAIN=go1.27.3`, go.mod's version), `GOOS=linux`, tags
  `ts_omit_webclient,ts_omit_debugeventbus`, `TMPDIR=/home/user/onebit/scratch/b1004p3c/r2/tmp`, in
  `/home/user/onebit/wt-bridge/b1004p3c`.
- S is
  `TestResolve|TestAStatThroughARegularFileFailsWithENOTDIR|TestSetRoots|FuzzResolveContainment|TestARequestFailedLineHoldsNoLineBreak|TestAClientAbort|TestACancelWhileTheRequestIsLiveStaysAServerError|TestADirectAnswerIsRelayedAndItsFactCleared|TestASecondStatThatMovedIsRecordedAndClassifiedAgain|TestOneResolutionIsClassifiedAndSentAsTheFileItResolvedTo|TestEachPathTheRouteCannotResolveIsItsCode`;
  R1, R2 and every run of S:
  `go test -tags ts_omit_webclient,ts_omit_debugeventbus ./internal/fs ./internal/api ./internal/directmedia -run "$S" -count=1 -v`.
- Before each part's commit: S green; the whole of `./internal/fs` and `./internal/api` (Part A),
  `./internal/directmedia` and `./internal/api` (Part B) and `./internal/api` (Part C), each by
  `go test -tags ts_omit_webclient,ts_omit_debugeventbus <packages> -count=1`, green;
  `make docs-check`; and
  `go test -tags ts_omit_webclient,ts_omit_debugeventbus ./cmd/bridge -run '^(TestEveryCitedTestNameExists|TestNoDocblockNamesAnotherDeclaration)$' -count=1`,
  green.
- Each control:
  `go test -tags ts_omit_webclient,ts_omit_debugeventbus <package> -run '<anchored>' -count=1 -v`,
  K1 to K3 on a detached checkout of their part's commit, then S.
- The type check: a program kept in `/home/user/onebit/scratch/b1004p3c/r2` that runs
  `go list -export -deps -tags ts_omit_webclient,ts_omit_debugeventbus` over a pattern and
  type-checks each listed package from its source, its imports read from export data; run at
  `6ba7e15d` (this round's commits declare no type) over `./internal/api` and `./cmd/bridge` for
  linux, windows and darwin, and over its control package.
- The gate on this commit, and the code-scanning result once the head is pushed, go in the pull
  request's comment.

### Left open

None.
