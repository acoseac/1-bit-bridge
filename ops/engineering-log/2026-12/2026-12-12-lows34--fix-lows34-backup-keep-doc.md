## 2026-12-12 — LOWS34: the Low carried from B1035

Branch `fix/lows34-backup-keep-doc`, from main `d456d2037a8be3ae03cc2a0ffd1662973d9fa0af` (#1662), whose parent is
`68dc25ee` (#1682), where the round's premises were first read. Commits: `05610e58`, the environment half (the backup
guide and a test row); `3fb959ad`, the console half (the guide alone); this record's. No production line changes, and no
rules or History file. Runs: Linux x86_64 (Ubuntu 26.04), Go 1.27.5 by its toolchain's own `bin` first on the path with
`GOTOOLCHAIN=local`, tags `ts_omit_webclient,ts_omit_debugeventbus`, TMPDIR the checkout's `.tmp` on disk, `GOTMPDIR`
unset.

### Premises

Each read at `d456d203`. `git diff 68dc25ee d456d203` over every file they cite changes `docs/backup.md` alone, one hunk
(`@@ -291,6 +291,74 @@`) below the paragraph at `:205-212`, so every line first read at `68dc25ee` stands at the same
number here. Item 1 holds; items 2 to 5 do not. For their texts, `git cat-file -e f6914e83^{commit}` exited 128: this
clone lacks the carry, so whether a text was already true there is not checked. `git log --format='%h %s' -S"<text>" --
<path>` lists one commit for every text, `90ab0548` (Lows 21, #1606), and its patch adds the text.

1. Holds. `docs/backup.md:205-206` read "Retention is the configuration's `backup.keep`, or `BRIDGE_BACKUP_KEEP` where
   that variable is set, which overrides the file." Load skips an empty value (`internal/config/env.go:258`,
   `v != ""`), and nothing trims a value before it is parsed (`:386-401`). `backup.keep` is a plain `int`
   (`internal/config/config.go:2821`), so the int arm takes it (`env.go:442-448`): `strconv.ParseInt(raw, 10, 64)`
   (`:443`), whose refusal logs `ignoring unparseable integer env var` (`:294`), naming the variable and not its value
   (`say`, `:397-401`), and returns with the field as it was (`:444-447`). Every shipped build is 64-bit
   (`Makefile:43-48`; `.goreleaser.yaml:84-86`, amd64 and arm64), so neither `fv.SetInt` (`env.go:448`) nor a JSON
   `int` is narrower than 64 bits. `apiBackupsCreate` decodes `keep` into a `*int`
   (`internal/admin/handlers_backups.go:222-224`) through `decodeOptionalJSONBody` (`:232`;
   `internal/admin/handlers_token_lifecycle.go:24-34`), which reads a nil body or `io.EOF` as none (`:29`) and answers
   any other decode error with 400 `bad-json` (`:28-33`). The decode runs before the capture (`:242`), and the
   configured retention is replaced only where the pointer is non-nil (`:255-258`); there `0` or less turns the
   keep-policy off and leaves the orphan sweep (`:277-279`; `internal/backup/backup.go:1429`). Neither console button
   sends a body (`internal/admin/static/app.js:5307`, `:6315`), and `API.post` sends `null` for none (`:24`). The
   paragraph said nothing of the create request's `keep`.
2. Does not hold. `internal/config/config.go:2788-2791` names "the console's unless its create request names its own
   keep" (`:2790`), and `:2809-2811` names "bridge backup's --keep, or the console's create request's own keep, where
   given, in its place" (`:2810-2811`). Fixed in `90ab0548`, whose patch adds both; the carry not checked.
3. Does not hold. `internal/admin/handlers_jobs.go:43-45` says that with a negative `backup.keep` the prune deletes no
   snapshot, "its orphan sweep still runs; 0 is the default, 7" (`:44-45`), and `:456-457` says "with a negative
   `backup.keep` (0 is the default, 7) the prune keeps every snapshot". Fixed in `90ab0548`, whose patch adds both
   texts (`its orphan sweep still`, `:44`; `(0 is the default, 7) the prune`, `:456`); the carry not checked.
4. Does not hold on any of its four points, in `ops/engineering-log/2026-11/2026-11-26-b1035--fix-b1035-backup-keep.md`.
   For each, `90ab0548` is the one commit listed, its patch adds the text, and the carry is not checked.
   - `:5` names "what recovery needs (an older FAILED one among them)".
   - `:11` says that `verifyCmd`, after recognising the snapshot, loads the config to check the data directory against
     the install's record and to find its backups folder, and that "it applies no retention".
   - `:50` says "the format and vet checks were clean", and names the files and packages each covered.
   - `:56` gives 99.5% at `22ce2c11` and "99.7% as merged into main".
5. Does not hold. `cmd/bridge/backup_keep_test.go:143` runs `--keep -1` over a `backup.keep` of 3 ("minus one over
   three"), and its docblock names it (`:133`, "and so does --keep -1"). Fixed in `90ab0548`, whose patch adds both; the
   carry not checked. On this branch both stand two lines lower, below the row the environment half adds.

### The changes

`git diff -w --numstat d456d203` over the branch: `docs/backup.md` 15 lines in, 3 out, all inside the retention
paragraph, now `:205-224`; `cmd/bridge/backup_keep_test.go` 3 in, 1 out. Only the sentences changed were rewrapped, and
the paragraph's words on `-1`, `0`, the default, `--keep` and an upgrade from before 0.2.4 stand as they were.

**The environment half**, `05610e58` (the guide 7 lines in, 2 out; the test 3 in, 1 out). The paragraph's first
sentence said the variable, where set, overrides the file. It now says the variable overrides it only where its whole
value is a whole number in decimal, optionally signed, within the signed 64-bit range, so `-1` and `+3` count; that an
empty value is skipped silently; that any other value (white space alone or around a number, a word, a number outside
that range) is logged as a warning naming the variable and sets nothing; and that either way the retention is the
file's `keep`. `TestBridgeBackupPrunesByTheConfigsRetention` gains the row "a variable that is no number leaves the
file's" (`backup.keep` 3, `BRIDGE_BACKUP_KEEP` `seven`, three kept, the report saying `kept 3 most recent`), after "the
variable over the file", and its docblock names it: "and a variable that is no number, seven, leaves the file's 3".

**The console half**, `3fb959ad` (the guide 8 lines in, 1 out). Beside `--keep`, the paragraph says that a console
create request (`POST /api/backups`) whose JSON body gives `keep` as an integer within the signed 64-bit range replaces
the configured retention for that snapshot, `0` or less turning retention off there too; that one with no body, or
whose body leaves `keep` out or gives it as `null`, prunes by the configured retention; and that any other JSON value
for `keep` (a fraction, an exponent form, an integer out of that range, a string) is refused with 400 `bad-json`, and no
snapshot is taken.

### Red first

R1, at `d456d203` with the test edit alone (the row and its docblock, uncommitted), G1's command (Runs). Its
prediction, as written before the edit: "the new row is green. `seven` fails `strconv.ParseInt` (`env.go:443`), so the
int arm warns and returns false (`:444-447`), the field keeps the file's 3, `EffectiveKeep` is 3, eight runs leave 3
and the last run's stdout says `kept 3 most recent`." It gated the half on that row alone; reported apart, and
predicted green, were the other five rows and G1's two other tests. Met: the row passed, the warning (`ignoring
unparseable integer env var`, `var=BRIDGE_BACKUP_KEEP`) printed once in each of its eight runs; apart from it, the five
other rows, the five rows of `TestBridgeBackupsKeepOverridesTheConfig` and
`TestBridgeBackupsHelpSaysKeepOverridesTheConfig` passed. The row pins behaviour the base already has, so it has no red
there: its red is K1's.

### Controls

K1, on `05610e58`. The change, made once: `internal/config/env.go:445-446`, `say(unparseableIntEnv)` and `return false`
inside the int arm's `if err != nil {`, became `fv.SetInt(0)` and `return true`. Its prediction, as written first: "A1's
row red, alone among G1's cases, by its assertions: `eight runs left 7 snapshots [...], want 3: [...]` (0 reads as the
default of 7, and eight runs leave seven) and `the last run's stdout lacks "kept 3 most recent"`. Every other row of the
three tests green: the variable rows hold `2` (over the file's 5) and `-1` (under `--keep 2`), which parse; the rest set
no variable. No panic, timeout or skip." Met: G1's command failed on "a variable that is no number leaves the file's"
alone, by its two assertions (`backup_keep_test.go:120`, seven snapshots left where three are wanted; `:123`, the last
run's report saying `kept 7 most recent`), with every other row and test passing and no panic, timeout or skip. Then
`git checkout -- internal/config/env.go`: `git diff --exit-code` exited 0, and the status was empty.

### Runs

Every Go command on Go 1.27.5 as above, with the tags `ts_omit_webclient,ts_omit_debugeventbus`. Here
`GOTOOLCHAIN=go1.27.5 go version` exits 1, the go command verifying the toolchain module against a checksum database
`GOSUMDB=off` disables, so the cached go1.27.5 toolchain's own `bin` ran first on the path with `GOTOOLCHAIN=local`
(`go version`: `go1.27.5 linux/amd64`), and `go env GOROOT` names that toolchain, whose `bin/gofmt` is the pinned one. G1's command is `go test -tags ts_omit_webclient,ts_omit_debugeventbus
./cmd/bridge -run '^(TestBridgeBackupPrunesByTheConfigsRetention|TestBridgeBackupsKeepOverridesTheConfig|TestBridgeBackupsHelpSaysKeepOverridesTheConfig)$'
-count=1 -v`.

- R1: `d456d203` with the test edit alone; G1's command; passed (above).
- Commit 1's checks, on `d456d203` with both of the environment half's edits, uncommitted:
  `"$(go env GOROOT)/bin/gofmt" -l cmd/bridge/backup_keep_test.go` printed nothing; `go vet -tags
  ts_omit_webclient,ts_omit_debugeventbus ./cmd/bridge` was clean; `go test -tags
  ts_omit_webclient,ts_omit_debugeventbus ./cmd/bridge -run '^TestBridgeBackupPrunesByTheConfigsRetention$' -count=1 -v`
  passed, all six rows; cmd/bridge's four source guards (`TestNoDocblockNamesAnotherDeclaration`,
  `TestEveryCitedTestNameExists`, `TestNoBlankKeepers`, `TestEveryBackgroundGoroutineDrainsOnCleanup`, `-count=1`)
  passed; `python3 scripts/rules-for.py --changed` named the test file's rules files, `backup.md`, `build-ci-tests.md`
  and `cli-serve.md`, and none for the guide.
- K1: `05610e58` with its one mutation; G1's command; failed as predicted (above).
- The guide's claims, on `05610e58` with the console half's edit, uncommitted, no Go file changed: two scratch programs
  in the ignored `.tmp`, each a `go run`. One parsed eighteen values with `strconv.ParseInt(raw, 10, 64)`, as the int
  arm does: it took `3`, `+3`, `-1`, `-0`, `007` and both bounds of the signed 64-bit range, and refused
  `9223372036854775808`, a space, a tab, ` 3`, `3 `, `seven`, `3.0`, `3e0`, `1_000`, `+` and `0x10`. The other decoded
  sixteen bodies into the handler's struct (`Keep *int`) with `json.NewDecoder(...).Decode`, `io.EOF` read as no body:
  an empty body, `{}`, `{"keep":null}` and `{"other":1}` left `keep` nil; `3`, `0`, `-1`, `-0` (as 0) and both bounds
  were taken; `9223372036854775808`, `3.0`, `3.5`, `3e0`, `"3"` and `true` were refused.
- G2 (`go test -tags ts_omit_webclient,ts_omit_debugeventbus ./cmd/bridge -run
  '^(TestEveryCitedTestNameExists|TestNoDocblockNamesAnotherDeclaration)$' -count=1`) and `make docs-check`, on
  `3fb959ad` with this record staged, before its commit: both passed.

The gate on this record's commit is in the PR's body: no record holds its own commit's runs.

### Left open

- B1097FU is not this round's: it goes to a follow-up item of its own, its preflight to be rewritten.
- B1035FU items 2 to 5 get no edit: none holds at `d456d203` (Premises).
- Found while reading and not carried:
  - only `env.go:258` shows that an empty `BRIDGE_BACKUP_KEEP` is skipped; no test does;
  - no test pins the warning for a value of white space;
  - no test pins the console create's `keep` of `null`, of `0`, or of a value refused with 400 `bad-json`;
  - a create with no body already reaches the capture: `internal/admin/console_error_paths_test.go:139` posts through
    `doJSON` with a nil body (`internal/admin/admin_test.go:152-157`) and requires 500 `snapshot-failed`, and no test
    asserts that a no-body create that succeeds prunes by the configured retention.
- The row added here asserts the snapshots kept and the report's words; the warning it causes shows in the run's output
  and no test asserts it, the second point's gap for a word as for white space.
