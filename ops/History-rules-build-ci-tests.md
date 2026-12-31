# Long form of `.claude/rules/build-ci-tests.md`

> Moved verbatim from `.claude/rules/build-ci-tests.md` on 2026-10-18 so it stops loading with every matching file. **These entries are still binding.** The rules file keeps each one as a single line (its bold title plus its own "Don't…" sentences, ending `→ History-rules-build-ci-tests.md`); this file keeps the reasoning, measurements, rejected alternatives and the full don't-undo list. Change an entry here and its line in the rules file in the same commit. Each `##` below names the rules-file section the entries came from; entries inside a section keep their original order.

## Build, CI, and test discipline

- **SonarCloud's `go:S2077` follows a named const to its concatenation.** A
  query argument stays quiet only as ONE string literal, or as a function
  parameter; a const assembled with `+` is flagged even behind a name. `main`
  carries about 30 open S2077s of exactly that shape, and several comments in
  `internal/manifest` say a named const is enough: they are wrong. Measured on
  #1053 / #1054 (2026-09-27): a two-statement fix built from a shared SELECT
  was flagged, while one literal statement (`freshDSDPeaksSQL`) and helpers that
  take the statement as a parameter (`listRenditionCandidates`,
  `countRenditionCandidates`) were not. **Prefer one literal statement;** when
  a statement must share predicate constants, run it through such a helper.
  SonarCloud is not a required check, but a MEDIUM "vulnerability" on a
  constant query is noise that buries a real one.

- **A test server that redirects to the REQUEST'S OWN path is a BLOCKER for
  SonarCloud's gate.** `http.Redirect(w, r, r.URL.Path, …)` is
  `gosecurity:S5146`, an open redirect, and one such line takes a PR's
  Security Rating on New Code to E, which fails the quality gate (#1091's
  redirect-loop test server; the nine code smells beside it did not). Measured
  in the same file: a bare request path is flagged, while a path appended to a
  prefix (`target+r.URL.Path`, `"/moved"+r.URL.Path`) is not. A loop server
  redirects to a fixed path. It is test code and a false positive by
  construction, and a red gate on a PR still buries a real finding.

- **A new exec site names its binary by an absolute path, or by
  `exec.LookPath`'s absolute answer, never a bare name.** SonarCloud's
  `go:S4036` ("Make sure the PATH variable only contains fixed, unwriteable
  directories") flags `exec.Command("name", …)` as a VULNERABILITY, and one
  on new code takes Security Rating on New Code to B, which fails the gate:
  B201's `runLaunchctl` did (#1130), where `launchctlBin` (`/bin/launchctl`,
  on the sealed system volume) now names it, as `resolveBin` does for the
  audio tools. Moving an old bare call into a new function counts as new.

- **A `needs` entry only makes a job WAIT; something has to READ its
  result.** `gate`'s `needs` listed six jobs and its verification step
  checked five, so with `if: always()` a failing `dsd-measure` produced a
  GREEN gate — in the one job that exists BECAUSE those tests had silently
  never run in CI. The echo was honest (it named five), which is how
  nobody noticed. The verdict now iterates `toJSON(needs)`, because adding
  the sixth name would leave the seventh to be forgotten the same way;
  `skipped` and `cancelled` count as not-passing, and an EMPTY `needs` is
  refused — the `checked == 0` floor, applied to a gate. Verify by
  EXECUTING the extracted `run:` block against each case, not by reading
  it. **This does not cover a job absent from `needs` altogether**, which
  is not waited on and cannot be seen from inside. (#961)

- **A doc comment must be attached to the declaration it names.** Glued —
  no blank line — onto a different one, `go doc Y` prints X's prose and X
  has none. It happens when something is INSERTED between a comment and
  its subject: #840 and #953 each did it to a docblock carrying a live
  invariant, and `advertisedEndpoints`' orphaned paragraph had two
  cross-references still pointing at it. Sixteen across the tree, all
  pre-existing. `TestNoDocblockNamesAnotherDeclaration` flags only where
  the named identifier is DECLARED in the same package and has NO doc of
  its own — both conditions load-bearing, taking 467 raw candidates to 21
  to 16. It reads `ast.CommentGroup.Text()`, so `/* */` and a leading bare
  `//` are seen. **Re-run the control after refactoring a detector**: the
  `doc.Text()` change was verified to find the same sixteen, since that is
  exactly where a guard quietly stops guarding. (#964)

- **…and it reads consts and vars, against a verb list DERIVED from the
  tree** (#989). #964 inspected func and type docs only, against 31
  hand-picked verbs, and a 2026-09-24 census found 36 more: 18 glued onto a
  const or var (`handleBrowse`'s on `maxSOAPBodyBytes`, `VariantWatcher`'s
  43 lines on `stopGrace`), and 28 opening with a verb
  the list lacked ("GetTrack fetches", "Extract reads"). **#964's 5-of-5
  spot check measured PRECISION; nothing measured RECALL**, and the list
  recognised 61% of the openers correctly-attached docs use, which is the
  share of displaced blocks it could see. A closed list in a detector is an
  enumeration, and its reach has to be measured: a verb is now listed when
  five correctly-attached docs open with it or when it opened a real
  misattachment, and `docVerbCoverageFloor` fails below 85% (it reads 90%),
  naming the words to add. Don't trim the list for tidiness. A grouped
  `const ( … )` doc's subject is every member, but a member counts as
  documented only by its OWN spec doc or line comment, which is what lets a
  spec doc displaced inside a documented group be caught. Still unseen: a
  subject that has since grown a second doc of its own. (`_test.go` files
  headed this list until #990, and a doc opening with a name nothing
  declares until #994.)

- **…and test files, against their own census and a floor of their own**
  (#990). The 716 `_test.go` files held eleven more, and #989's list would
  have seen four of them. A test's doc opens "… pins …": 1,033 of their
  2,843 subject-first openers, against 2 of the 4,522 elsewhere, so
  `docVerbs` recognised only 48% of them. `testDocVerbs` is derived by
  #989's rule over the test files ALONE and read only there, beside
  `docVerbs`, so non-test files read exactly as #989 measured them. **A
  coverage floor over two populations is measured per population.** One
  85% floor over both passed with "pins" alone added (88.1% overall) while
  the test files sat at 84.5%: the larger population carried the smaller.
  Names resolve the way the compiler scopes them, keyed by directory,
  package NAME and test-ness. An external `foo_test` file sees only its own
  package, and an internal test file also sees its package's non-test names.
  Both directions were negative-controlled on synthetic shapes, since
  nothing collides across the tree's one external test package. A name an
  internal test file sees in both counts as documented if EITHER declaration
  is: answering from the test scope first let a test fake's undocumented
  method, recorded by bare name like every method, strip the production doc
  from under a test's prose about it (a Gemini consult found it; NC7
  reproduces it). Seeing the package's names has a measured price: 14 test
  docs open by naming the production declaration they test, with a listed
  verb ("loadCLIConfig is …"), and only the no-doc condition keeps them
  quiet. Delete one of those production docs and its test's prose is
  reported; restore the production doc rather than moving the test's. This
  guard's walk skips `.`- and `_`-prefixed files, as the go tool does: an
  emacs `.#name.go` lock is a dangling symlink, and one failed the guard
  with a parse error over a file no build reads. Still unseen: a title-line
  doc (`// Name.`, 29 in test files, none misattached).

- **…and a doc that opens with a name NOTHING declares** (#994). "Declared
  in the same package" left that half unread by design, and #989's census
  had seen three (`expectedTeamID`, `ensurePathExists`, `errITunesNoMatch`).
  Measured before building anything, the class was 25 wide: one rename the
  doc did not follow (`routesToForegroundLane`'s said
  `routesToOptimizeChannel`, which #863 retired) and 24 docs written under a
  name no commit on main ever declared, six of them import keepers
  documented as helpers that never existed. **What makes it precise is that
  an English sentence opens with a capital.** An opener that starts
  lowercase or has a camelCase hump (`identifierShaped`) can only be a name.
  A capitalised one-hump word or an all-caps one can be either, and every
  such opener a listed verb followed was prose, 10 of 10 ("It is",
  "Removal is", "DST is"). Followed by anything but a listed verb, 26 of 31
  identifier-shaped openers were prose (JS and CSS names, config keys,
  brands, "silence …" notes), so the arm reads the verb shape only. **The
  lookup is the DIRECTORY, not the file's scope and not the module**: an
  external `foo_test` file's prose names `foo`'s declarations
  (`LooksLikeSnapshotDir`), while a name only another package declares is
  still reported, because a doc opens with its own subject. Predeclared
  names (`nil`, `error`) and a documented function's own parameters count as
  declared (`namesNothingDeclared`). **A test function's doc is read only
  for a test-shaped name** (`testFuncName`, go test's rule). It states a
  premise, and a premise's subject is often a library or a writer: the first
  test file merged after the census (#991's M4A tests) opened four docs
  "dhowden does …", "iTunes writes …" and "QuickTime writes …", which
  failed #994's CI. Brand, tool and unit names ("iOS", "sox", "dBFS") are
  still identifier-shaped wherever else they open a doc; reword the
  sentence rather than exempt the word. **On a clean tree an arm counts
  zero, so the tree cannot show it still works**: with either arm's report
  deleted, the tree scan PASSED (CodeRabbit, round 2), which is "a helper
  nothing calls" and had been true of the misattachment arm since #964. The
  scan is `scanDocblockSubjects(r, root, wholeTree)`, and
  `TestDocblockScanReportsBothArmsOnAFixture` runs it over a synthetic tree
  with exact findings for both arms. Table tests pin `identifierShaped` and
  `namesNothingDeclared` beside it. (The import-keeper rule this bullet
  carried until #996 has its own bullet now, after the next one.)

- **Measure a new detector over sampled HISTORY, not only the tree it was
  written against** (#994). The undeclared-name arm read 20 of 20 on its
  census tree and then met four false positives in the first test file
  merged after it: one tree is one snapshot of the vocabulary. The detector,
  copied into a standalone program, ran over 18 trees sampled along main's
  first-parent history (`git archive <sha> | tar -x`, April to September,
  minutes). It found 29 distinct hits, and the history had already judged
  most of them: a hit a later commit fixed was real by that fix. That run
  showed which condition each false positive needed and what each would
  cost, one real finding. A census of today's tree says what a detector
  finds now; the history says what it would have found, and how often a
  shape it has never seen turns up. And merge main before pushing a
  tree-wide guard: its verdict depends on code the branch did not write,
  and here that code merged while the census ran.

- **An import keeper is dead code, never documentation, and
  `TestNoBlankKeepers` fails on one** (#996). A keeper is a blank reference
  that only names something: a top-level `var _ = pkg.X`, or `_ = pkg.X` /
  `var _ = pkg.X` in a function. Imports are per FILE, so it does nothing
  when the file uses `pkg` elsewhere and keeps an import nothing needs when
  it does not (one kept `io` in a test file because a helper in another
  file uses `io.EOF`). A top-level `var _ = logger` keeps a package-level
  name Go never reports unused anyway. Delete it, and the import too when
  nothing else in the file uses it. **Three hand sweeps each fixed only
  their own scope** (c062ac95 one, #855 three in cmd/bridge, #994 five);
  #825 added one between two of them, and #996 found fourteen more. Five of
  those were in the statement form no census had counted, and one,
  `var _ = (*manifest.Store)(nil)`, sat under "Statically assert the
  Manifest store has the helpers we need. A missing method here will fail
  the build". A nil conversion checks only that a type exists, and every
  real use makes that check. A keeper's premise decays unseen, too: two
  began as their import's only use and turned redundant as their files
  grew. **The sweep reads the four shapes keepers took, and nothing else**
  (`keeperName`): `N`, `N{}`, `&N{}` and `(*N)(nil)`, where N is an
  unshadowed import selector or, at the top level only, a bare identifier.
  All 24 keepers in 37 sampled history trees took one of them. A general
  "has no effect" classifier came first, and six review rounds each found
  a construct it misread: an operator that can panic, a compile-time
  assertion hidden in an array length, a call through a function pointer
  spelled like a conversion. Syntax cannot tell those apart without the
  type checker, so a keeper spelled any other way goes unseen, which is the
  safe direction; the rule above still applies to it. `(*N)(nil)` keeps one
  ambiguity (a call through a pointer-to-function variable with a nil
  argument), and no such exported variable exists in this module, the
  standard library or any dependency. The statement form reads imports
  only (`_ = cfg` marks a local used; the tree has 23), and a selector
  names an import only where no local of that name is in scope, scoped as
  Go scopes it, from the end of the declaring statement (a whole-function
  approximation missed `_ = path.Join` above `path := …`; CodeRabbit). The
  local form is not read in a file with a dot import, and cgo's `C` is
  never read as an import (its import carries the preamble). Two keepers of
  one package are not each other's use (update.go's pair).
  **An allowance stands on its stated CONDITION, not its path**:
  `allowedKeepers` held internal/tsnet's `var _ = errors.Is` while its doc
  said "Don't remove until typed errors land.", `typedErrorIn` found no
  sentinel, `Error() string` method or error interface there, and the file
  used `errors` nowhere else. Any of those failing is reported, and so is
  an entry whose keeper is gone. Backlog B749's typed errors
  (`tsnet.ErrNoLogsEnvUnreadable`, `tsnet.LogsRequiredError`, 2026-11-09)
  met the condition: the keeper went, and `allowedKeepers` is empty. On a
  clean tree the sweep reports nothing, so `TestBlankKeeperScanOnFixtures`
  pins every shape, refused shape, scope rule, skip rule and allowance state,
  the last with that allowance's shape kept as a fixture
  (`keeperFixtureAllowance`). Measured on 9f49ab2f, before B749 removed the
  keeper and its allowance, and not since: 49 of 51 mutations turned it
  red, and five turned the tree red, one of them (NC18) by mutating the
  real allowance's condition text, which no longer exists. Of the two
  that stayed green, one drops the CRLF normalisation (the scan is
  CRLF-safe without it) and one widens a check that `keep` makes again.

- **A test that sweeps this repo's own files decides from the NAME what it
  opens, before it opens anything** (#993). Emacs locks a file it is editing
  with `.#<name>` beside it. Where it can, the lock is a DANGLING symlink.
  Where it cannot, which is always on Windows (its `filelock.c`), it is a
  REGULAR file holding `user@host.pid:boot`. The symlink fails
  `os.ReadFile`, and the regular file fails `parser.ParseFile` or `node`, so
  a file-type check or tolerating ENOENT each misses one shape. A census
  planted both shapes for eleven extensions in every tracked directory and
  ran the suite. The symlink shape failed **19 tests in four packages** and
  the regular-file shape 6. All were sweeps that picked files by suffix
  alone, among them `TestEveryCitedTestNameExists` and eight tests of the
  console's static JS. `TestNoProductionCodeLowersTheHashCost` reported a
  lock as a production caller of `SetTestHashCost`. Each population takes
  its own rule. A Go sweep skips a name the go tool ignores, `.` or `_`
  (`goToolIgnores`): that file is never compiled, so a test defined in it
  never runs and must not satisfy a citation. `internal/admin`'s static
  sweeps skip `isEditorDetritus` (`.` or `~`) but NOT `_`, because
  `static/[^.]*` embeds a top-level `_x.js` and it ships. The citation guard
  asks git whether a doc is tracked BEFORE opening it; it used to discard an
  untracked doc only after reading it, so an unreadable gitignored doc
  failed the run. It also never opens a doc whose name begins with ".",
  which is what covers a tree with no `.git` (a fixture, or a source
  archive), where there is no tracked set. **No directory rule was
  widened**: the guard reads a tracked doc and a tracked Go file under
  `.github/`, and the go tool's `.`-directory rule would drop both. **Plant
  the census, not one probe.** A grep for `filepath.WalkDir` reached 3 of
  the 14 files; the rest used `os.ReadDir`, `filepath.Walk` or
  `filepath.Glob`, whose `*` matches a leading dot. A probe lock named
  `…_test.go` passed the hash-cost guard for the wrong reason, since that
  guard reads only non-test files. One failure is out of reach of test
  code: Go's fuzz seed-corpus reader fails on a lock inside
  `testdata/fuzz/<Name>/`. (This bullet listed a second until #1006: a
  lock at the top of an embedded directory breaking the BUILD. The
  patterns were the defect, and the next bullet is the rule.)

- **Every wildcard element of a `//go:embed` glob starts with `[^.]`,
  never `*`** (#1006). A
  glob's `*` matches a leading dot (`go doc embed`: "image/*" embeds
  "image/.tempfile"), so `static/*`, `templates/*.html` and `*.tmpl`
  matched an emacs lock beside the file it locks. As a DANGLING symlink
  (macOS, Linux) the lock broke the build of the package and of
  `./cmd/bridge`: `cannot embed irregular file static/.#app.js`. As the
  REGULAR file it is on Windows it was EMBEDDED, and the console served
  its `user@host.pid:boot` at `/static/.%23app.js` with a 200. A Finder
  `.DS_Store` at the top of `static/` shipped the same way.
  `static/[^.]*`, `templates/[^.]*.html` and `[^.]*.tmpl` embed the same
  files as before and refuse the leading dot and nothing else. Two
  tempting alternatives are wrong. The bare `static` is lock-safe too, but
  it drops a top-level `_name`, which ships and which the static sweeps
  above read for that reason. `all:static` embeds the dot files below the
  top level. `TestEveryEmbedPatternRefusesALeadingDot` plants a lock
  beside every file and a `.DS_Store` in every directory of every
  embedding package, through `go list -overlay`, and requires the embedded
  sets to be unchanged. A source file planted the same way must show up in
  the package's `GoFiles`, because an overlay the go command did not read
  leaves the two listings equal and the test green over nothing. It never
  writes the tree, since a real lock would
  break the build of the test itself. An overlay file is always regular,
  and that shape answers for both: the go command asks a file's type only
  after a glob has matched its name. **It lists with `-test`**: plain `go
  list` resolves a test file's embed patterns but neither their files nor
  their errors, and without the flag the probe passed over an unsafe
  test-file embed. **A backup (`app.js~`) is the one kind of detritus
  `isEditorDetritus` names that the embed cannot refuse inside a directory
  a pattern WALKS** (`static/[^.]*` walks `static/player`), because the go
  tool's walk skips only `.` and `_` names. A glob bound to an extension,
  `[^.]*.html`, never matches one. An auto-save, `#app.js#`, is embedded
  too, but neither side of the comparison skips it, so the two agree. So
  `embedDiskProblems` tolerates a backup on the embedded side. Its disk
  side skips a dot-directory, which the embed refuses at every level, and
  walks a `_` one, whose files are the 404 the comparison exists to
  report. An embedded file that is on disk but outside what the FS holds
  is reported as a pattern too wide, never as a stale cache. Until #1006
  `TestEmbeddedStaticTreeMatchesDisk` reported one as "embedded but
  missing from disk (stale build cache?)" while it sat on disk, every time
  emacs saved an asset. `TestEmbeddedTemplatesMatchDisk` and
  `TestEmbeddedUnitTemplatesMatchDisk` pin the other two FSes the same way.

- **A test that sweeps this repo's own files skips a directory below its
  root that holds a `.git` entry: another checkout, which is not this
  tree** (#1007). Claude Code keeps its worktrees of other branches under
  `.claude/worktrees/`, each a whole checkout that git does not track and
  CI never has. With the three the main checkout held, 1,208 of the 1,617
  files the hash-cost guard opened were theirs, and 3,366 of the 4,513 the
  flac-handle guard opened, so a half-written file or a call in progress in
  any of them failed this checkout's run. `sweeptest.IsOtherCheckout` is
  the ONE definition, in a package only tests import: `os.Lstat` of
  `<dir>/.git`, whether a directory, a `gitdir:` file or a symlink,
  dangling or not, and never the root. The five sweeps from the module root
  apply it (the citation, docblock and blank-keeper guards,
  `TestNoProductionCodeLowersTheHashCost` and
  `TestNoLeakyFlacConstructors`), and **a new sweep from the root applies
  it too**. It is not the go tool's rule and does not replace it. #995's
  go.mod rule sees another MODULE, and a checkout git is still writing has
  no go.mod yet (in index order `cmd/` comes before `go.mod`): there a
  nested test satisfied a stale citation, a false pass. The docblock
  guard's `.` rule sees `.claude/` and not a checkout at a plain path,
  which doubled the files it read and failed it. **It drops no tracked
  file**: listing every file each walk opened, before and after, showed
  that, and in a clone it holds by construction, since git will not add a
  file inside another repository. The shapes where git and `os.Lstat`
  disagree (an empty `.git`, a `gitdir:` file pointing nowhere, a `git
  init` inside a tracked directory) exist only in a local checkout. **A
  skip that can drop a whole subtree needs a floor that catches the
  largest one going missing.** The hash-cost floor was `visited == 0`,
  which a walk that lost `internal/` passed, and is `>= 100` now; the flac
  walk had none, and needs 100 files of each kind plus one that imports
  the package, because only importers are judged. **Demonstrate on the
  geometry, not on the report**: of the three failures this was filed
  with, only the work-in-progress one still reproduced on main, since #995
  had closed the false pass for a checkout with a go.mod and #993 the
  locks. A scratch clone holding the same three worktrees at the same
  commits measured all of it, and the main checkout was never written.
  Two of the five still read a `_` directory until #1008, the next bullet.

- **A sweep from the root also skips a directory below the root whose name
  begins with `_`, and decides it from the NAME before listing it**
  (#1008). The go tool ignores one at any depth, so no build compiles it
  and `go test ./...` runs no test in it, and `## Local test fixture`
  tells an operator to put a throwaway helper in exactly one. The
  hash-cost and citation walks read it, and on main a `_reextract/` beat
  them five ways: a helper in mid-edit ("could not parse"), a test there
  satisfying a stale citation (a FALSE PASS), a comment there naming a
  test nothing defines, a test file in mid-edit, and a mode-000 directory
  ("permission denied", both walks). **The last is why the rule answers
  before the listing**: `filepath.Walk` lists a directory before its
  callback can skip it, so the hash-cost walk, the one root sweep still on
  it, moved to `filepath.WalkDir`; and a per-file rule (descend, open no
  Go file below a `_` directory) handles four of the five, which is what
  the unlistable fixture rows pin. **Only the `_` rule is borrowed**: the
  go tool's `.` rule would drop the doc and the Go program git tracks
  under `.github/`. The root stays exempt, so a checkout cloned into `_x`
  is read. It is spelled inline, as the other three root sweeps spell it,
  not in `sweeptest`: a one-line name test below each walk's one root
  exemption. **It drops no tracked file, and here that is a census, not a
  construction**: unlike a file inside another checkout, git would track
  one below a `_` directory, and a doc there would go unread by the
  citation guard. None is tracked, and the files each walk opened, listed
  before and after over a clean tree and over the main checkout, are the
  same 410 and 1,172.

- **A test that fails only where a tool is missing is a finding about the
  product on such hosts, until the code says otherwise.** #1010 saw
  `TestInitRefusesToSaveAPortItNeverGraded` and
  `TestInitDoesNotExcuseAChangedPortWithItsOwnLivePID` fail in the stock
  `golang` image, on main too, and put it down to the container, which
  has no lsof. The tests were right: `bridge init` saved a port another
  process held on every host without lsof (#1021). Before calling a
  failure environmental, read what the missing tool changes in the code.
  A failure message that names a cause is a claim too: "…excused because
  our own recorded pid is alive" was false there, since that pass had
  cleared the pid file. **And a seam forced both ways by two tests pins
  the dependence it controls.** `TestPortCheck_BusyFailsWithoutOwnPID`
  forced `portProbeAvailable` true "so the verdict doesn't depend on
  whether lsof happens to be installed", and a sibling forced it false
  and pinned the warn: one set of facts, two verdicts, both asserted.

- **kill(pid, 0) finds a ZOMBIE, so it cannot tell a test whether a
  process it did not reap has exited: who reaps that one is up to init.**
  `TestServeLeavesNoTailscaleCLIRunning` and
  `TestCancelStopsTheWholeCLIProcessTree` kill a grandchild, the fake CLI
  behind a wrapper shell, and polled kill(pid, 0) for ESRCH. The orphan
  goes to the pid namespace's init, and systemd, launchd and the tini of
  `docker run --init` each reap it within milliseconds, so every host CI
  has passed. In a container run WITHOUT `--init`, PID 1 is the
  container's command, `go test` in the stock golang image, which collects
  only its own children: both tests failed there on dido, as root and as
  uid 1000, with the fake at `State: Z (zombie)`, `PPid: 1`. The previous
  bullet's question came out the other way here: serve had killed the
  CLI, and a zombie runs nothing and holds no files, so it writes nothing,
  which is all the tests guard. Both now ask `internal/proctest.Exited`:
  kill(pid, 0)'s ESRCH, and on Linux a process it still finds reads as
  exited when EVERY task in `/proc/<pid>/task` is Z or X and a second
  listing, taken after those reads, shows no task it did not read. **Not
  `/proc/<pid>/stat` alone**: a process whose leader thread exited while
  another runs reads Z there and in `status` (measured: `Threads: 2`, the
  other task S). Whatever /proc cannot answer reads as running, including
  a /proc numbered for another pid namespace, whose `self` is not this
  process (under `unshare --pid` without `--mount-proc`, pid 1 read
  `/proc/self` as 480456), so /proc can delay an exit and never invent
  one. **A control asked once, straight after `Start`, sees the child
  still being exec'd** (state R, 8 of 8) and passed a mutation that took
  every state but R for exited, so `TestARunningProcessHasNotExited` asks
  over 500 ms, as the callers poll, and on Linux requires /proc's S. Probe
  a child you DO reap by reaping it (`cmd.Wait`, then ESRCH), as doctor's
  `pidAlive` tests do. (#1024)

- **A process a test holds on a release file must end by itself once
  nobody can release it, so hold it with `proctest.HoldUntilReleased`,
  never a hand-rolled loop.** Both tailscale shutdown fakes looped
  `while [ ! -e release ]` on a file in a `t.TempDir`. When the fake
  survived, the defect those tests catch, the test's cleanup created the
  file and t.TempDir's own cleanup, registered earlier and so run next,
  removed the directory straight after. Polling every 20 ms, the fake
  almost never saw it and looped forever, reparented to init: under a
  mutation that let the CLI survive, 23 of 25 fakes stayed on macOS and 6
  of 8 on Linux. A file that exists for microseconds is a signal a poller
  misses; a directory that is gone stays gone. So the hold's wait also
  ends, with status 3 and the fake's work not run, once the release
  file's directory is gone or the test binary that built the script is.
  The second covers a run that dies before its cleanups: a
  `-test.timeout` panic or a SIGINT left a fake on main and none with the
  hold. Neither is true while the test runs, so neither weakens the tests:
  under the mutation both stay red on every host, and with
  `proctest.Exited` made to lie both fail on their "wrote after the
  cancel" check. Three traps met on the way. **Where the hold is what is
  under test, its failure path cannot lean on it**:
  `TestAHeldShellEndsWithItsTestBinary` released its shell and failed,
  and under the control that restored the old loop it left that shell
  looping, the same defect one level down; it now releases and waits.
  **A child that holds a shell must reap it**, or a hold that ends at
  once leaves a zombie that kill(pid, 0) finds on macOS, and the check
  that it holds passed that control. **A harness that means to kill a
  test binary with SIGINT must reset the signal first**: a background job
  of a non-interactive shell starts with SIGINT ignored and Go keeps it
  that way, so `kill -INT` did nothing, and what read as a leak on main
  was a test still running. (#1025)

- **A test that starts a child with `SysProcAttr.Credential` changes
  its OWN dumpable flag on Linux** (#1032). Go forks with
  `CLONE_VFORK|CLONE_VM` (unless a user namespace is asked for), so the
  child's setuid or setgid runs `commit_creds` on memory it still shares
  with the test process, and the kernel resets that memory's dumpable
  flag to `fs.suid_dumpable` (2 on Ubuntu). Root without CAP_SYS_PTRACE (a
  container's) then cannot read the test process's descriptors, and every
  later test that attributes a port to it fails: only as root, only where
  lsof is installed, and never alone (measured on dido: two #1028 tests
  after the first form of #1032's L7 kernel test). **Have the child drop
  to its uid itself, after exec** (`dropToChildUID`), and assert the test
  process's `PR_GET_DUMPABLE` did not move. No production code uses
  `Credential`; one that did would make the BRIDGE non-dumpable the same
  way, hiding it from every same-user owner probe.

- **A test child that holds a listener keeps it reachable past its wait,
  with `runtime.KeepAlive` after the wait** (#1036). net closes a listener
  nothing references from a finalizer, and `runUndumpable` held its
  listener only in a local nothing read after the port, so a collection
  while it waited would have freed the port a test records as the
  bridge's or the holder's (`runListeningChild` had the KeepAlive since
  #1034). **It was latent for a reason the timer hides**: the runtime
  forces a collection two minutes after the last one only once one has
  run, and on Linux the child's startup runs none at the default GOGC
  (macOS's does), so it took a bigger init or a lower GOGC to arm it.
  Both children now collect before they say they are ready
  (`collectBeforeReady`), so a child that drops its listener fails every
  test that uses it at once, on every platform. The rule is not about
  listeners: a file or a conn a child or a test keeps only in a local is
  closed by a collection the same way, and only something that still
  refers to it keeps it open (a `defer` or a `t.Cleanup` that names it, a
  KeepAlive after the wait).

- **Time an event where it HAPPENS, and match interleaved runs by an id.**
  Both errors were made measuring #997. A "serve has returned" marker printed
  from a `t.Cleanup` registered after `drainServeOnCleanup` runs BEFORE the
  drain (LIFO), so it marked the start of teardown. It put a figure into a
  commit message and a docblock that the right marker, printed where `run()`
  returns, then contradicted. And under `-count=N` a late line from one run
  prints during the next, so reading lines by position mixed runs up. Tag
  each line with something unique to its run (its data dir) and match on
  that.

- **A window between two statements is reproduced by PARKING a goroutine in
  it, not by stress.** The analysis pool's count-before-release window passed
  900 idle runs on the dev Mac, failed 9 in 720 under 3× CPU
  oversubscription, and failed on every run once the worker was held inside
  it. When a log line sits in the window, holding it there needs no
  production hook: `logging.Component` resolves `slog.Default` at log time,
  so a test handler that blocks on one message stops the worker right there
  (`loggingtest.ParkOn`, a test-only package both pools share; it was
  `parkOnLog` in `internal/analyze`). **When the window ENDS in a lock
  acquisition, hold that lock instead**: the worker stops exactly there
  whatever it did on the way, and something it stores lock-free just before
  (the transcode pool's worker slot) says when it has arrived. That reaches
  an exit with no log line in it, the transcode pool's success path (#988).
  **A window that ends in a PRINT to serve's own writer is parked by that
  writer**: runServe takes stdout and stderr as `io.Writer`s, so a test's
  writer that holds the first line containing a marker stops serve right
  there (`holdingWriter`, #1009: serve's exit reason, `tsnet close:`,
  `Shutting down`). With none of these, oversubscription is the fallback:
  build with `go test -c -race`, then run about three processes per core.
  Idle stress passing is not evidence the window is absent. (#987)

- **A running SQLite statement is parked from INSIDE it, by a Go collation**
  (#998). `VACUUM` copies an index with an append fast path that compares
  no keys, except an index with a non-BINARY collation, which it rebuilds by
  seeks (SQLite's `insert.c`, `xferOptimization`). `internal/sqlitetest`
  registers such a collation in Go (it lived in `internal/backup/backuptest`
  until the scanner needed it), so a VACUUM of a database `WriteSource`
  wrote calls back mid-copy with its destination file already created, and
  `ParkVacuum` holds it there. The same collation stops ANY statement that
  maintains an index a test created under it: an UPDATE that moves a key,
  an INSERT, a DELETE. The key is compared only against keys already in the
  index, so it needs a second row, and a partial index keeps the statements
  the test does not want to stop out of it. A cancel then reaches the statement only
  through modernc's own `interruptOnDone` goroutine, which has to be
  scheduled before the copy finishes, so `ReleaseUntil` lets comparisons go
  one at a time after a `runtime.Gosched`: a chance for that goroutine, not
  a wait for it (backlog B909, its section below). Measured over 200 runs under
  `-race`: letting them all go at once let the copy finish before the
  cancel landed in 2 runs at `GOMAXPROCS=1`; one at a time without the
  yield, the cancel landed as late as the last comparison. Two traps met on
  the way. A held LOCK is not a park inside the statement: a VACUUM of a
  DELETE-mode source behind `BEGIN EXCLUSIVE` waits before the VACUUM
  starts. (That wait was `Ping`'s `select 1` under `busy_timeout(5000)`,
  and a cancel there came back as `database is locked` 5 s later, until
  B63 took the Ping out and gave the wait to `retryWhileBusy`, which
  answers it as `context.Canceled`: the snapshot bullet under The CLI and
  the serve wiring.) And modernc's `Driver.Open` reads its collation and
  hook lists without a lock, so register in `init`. **A Park's waits give
  up: `Arm`'s 10 s after each begins, for a statement the test itself
  started, and `ArmUntil`'s at the instant it is given.** A statement a
  serve runs is parked with `ArmUntil(t, serveGiveUpTime(t))`, waited for
  with `WaitUnless(t, exited)`, which reports serve's own exit rather than
  a timeout, and let go by a `Disarm` registered after the drain (B63: the
  seed test's `Arm` failed "no statement compared a key within 10s" on a
  Windows leg whose boot took longer, and its release loop's 10 s also
  bounded serve's whole teardown).

- **…and the window between a transaction's last statement and its commit
  is held at a seam of the store's there, and the rollback a stop makes is
  waited for at the driver, until the transaction answers `sql.ErrTxDone`;
  a park inside the last statement reproduces the cancellation instead**
  (2026-11-06, backlog B662). A cancel that reaches a statement parked in
  the collation comes back from it as `ctx.Err()`: modernc's interrupt
  goroutine sees the context end, and the driver then answers `ctx.Err()`
  for the statement, completed or not. So the seed test above, parked in
  its INSERT, was green while serve still exited 1 for a stop after the
  seed's last statement, which database/sql answers at the commit with
  `sql.ErrTxDone` once `Tx.awaitDone`, a goroutine of its own, has rolled
  the transaction back. Holding that window takes a hold in the code
  between the statement and the commit, since no driver call lies between
  them: `SetUpscaleTarget`'s `upscaleTargetBeforeCommit`, a per-store field
  (`SetUpscaleTargetBeforeCommitForTest`, which serve gets through
  `serveOpts.upscaleTargetBeforeCommit`), nil in production. A hold INSIDE
  the driver's last call would not do: database/sql's rollback waits for
  the statement under way (`closemu`), so it cannot fire before that call
  returns. The rollback is waited for where it happens: `sqlitetest`
  installs a rollback hook (`sqlite3_rollback_hook`) on every connection
  in `init` (modernc's `Driver.Open` reads its hook list without a lock),
  and `WatchRollbacks` (`WatchRollbacksUntil` for a serve) counts the
  rollbacks on the connections to one database file, named by its DSN or
  its path. A rollback hook says only that some transaction on the file
  rolled back, so the test then asks the held transaction itself: a
  statement on it answers `sql.ErrTxDone` once its rollback has marked it
  done, and a probe of a transaction still open runs a `SELECT 1`, which
  changes nothing, before the wait goes on past the next rollback. In a
  serve the seed holds the store's writer lock, so no other write
  transaction is open to roll back meanwhile. Only then is the hold let
  go. The rollback's hook fires after its mark, so the commit finds the
  transaction done every time (`TestAServeStoppedAtItsUpscaleSeedsCommitExitsCleanly`,
  red on every run without the fix; with the stop and no wait for the
  rollback, the race is back). `TestARollbackWatchCountsTheRollbacksOnItsFileAlone`,
  `TestWaitPastAnswersTheWorksEndAndGivesUpAtItsInstant` and
  `TestAStopAfterTheUpscaleTargetsLastStatementIsErrTxDoneAtItsCommit`
  pin the watch and the store's half. **Don't stand a park inside the last
  statement in for a stop after it, release the hold before the rollback
  has come (the context's Done is not the rollback: a cancel closes it
  before it cancels the transaction's context database/sql derives from
  it, and a commit made in between lands, backlog B844), or take a
  rollback on the file for the held transaction's without asking the
  transaction.**

- **A test handler that holds a request until the client gives up must
  DRAIN a POST's body first** (#1003). net/http notices a client hanging up
  only once the request body is consumed, so a POST held unread sits out the
  handler's whole bound, and the test measures the timeout rather than the
  cancel. A cancel meant for a response's WRITE step is taken on the body's
  first `Read`, through a wrapping transport: one taken in the handler raced
  the client reading the headers and stopped the fetch instead in about half
  the runs, where the transport form stayed on the write in 50 of 50 under
  `-race` (#1001).

- **…and answers nothing once the client gives up: it aborts the handler
  (`panic(http.ErrAbortHandler)`) rather than return** (2026-10-24, B526).
  A handler that returns has net/http write an empty 200, after the
  client's close_notify made its request context end, and a client in the
  moment between its close_notify and its TCP close takes an answer that
  races that close (`persistConn.roundTrip`: "Use the response"): the
  atlas harvest's `TestATickStoppedByShutdownReportsNothingAndStopsThere`
  then decoded the empty body as EOF and reported `tick_error phase=submit
  error=EOF` for a tick the shutdown stopped (linux `test -race (rest)`).
  An aborted handler writes nothing and the server closes the connection,
  which the client reads as the cancellation it recorded before it hung
  up. The window is TLS's: `tls.Conn.Close` sends close_notify and then
  closes the socket, while over plain TCP the client's close is one step,
  and the server sees the hang-up only once the client can read nothing
  (the held handlers over `httptest.NewServer` in `internal/enrich` and
  `internal/updater` return after it and are not exposed; the rule holds
  for them all the same). **Reproduce it by holding that moment open, not by stress**:
  `racingHangUpClient` (internal/atlasharvest) sends close_notify when the
  request's context ends and takes whatever the server sends before the
  connection ends; against the returning handler it reported EOF twenty
  runs of twenty, against the aborting one never. The production rule did
  not move: `ctxerr.WithoutCancellation` quiets the cancellation alone, and
  quieting every error that came after the loop's context ended would hide
  a store write that failed as the shutdown began. B538's
  `TestSubmitHTTPAnswerAfterShutdown` deliberately answers after the
  hang-up over a real TLS server, using the same racing transport, to pin
  the production HTTP-leg fix; its aborted-connection case still calls
  `panic(http.ErrAbortHandler)`. **Don't let other held test handlers return
  once their client has hung up.**

- **A test whose request gets an answer with no body sends it on a transport
  of its own, never `http.DefaultTransport`** (2026-10-18, backlog B456).
  Every `httptest.Server.Close` calls
  `http.DefaultTransport.CloseIdleConnections`. For an answer with no body (a
  200 with none, a bare status, a 204, a 304, any HEAD) net/http's read loop
  puts the connection in the idle pool BEFORE it hands the response over, so
  a Close another test makes in that window closes the request's connection,
  and the request fails with `net/http: HTTP/1.x transport connection broken:
  http: CloseIdleConnections called`. `TestFetchImage_RejectsEmptyBody` did,
  once, in #1260's `test -race (rest)`, beside the three parallel Deezer tests
  that close servers. An answer with a body is safe: its connection is pooled
  only after the caller has read it. Give the client `srv.Client().Transport`,
  a transport per server that another test's Close never touches. **Reproduce
  it by putting the Close in the window, not by stress**:
  `siblingCloseInTheIdleWindow` (internal/enrich) calls it from an
  `httptrace.ClientTrace.PutIdleConn` hook, which net/http runs on the read
  loop inside the window, and when that took the request's own connection it
  holds the loop until the request has returned. The old client failed 5 of
  5 that way, with CI's message; alone it passed 50 of 50, and its parallel
  group 300 of 300 under 24 CPU hogs. **Don't oversubscribe HTTP tests to hunt
  it**: 36 processes of that group exhausted the ephemeral ports (22,240
  sockets in TIME_WAIT, which other sessions on the Mac share), and every
  failure was `can't assign requested address` or httptest falling back to
  `[::1]`, none of them this one.

- **A test connection recorder that an assertion reads after the client
  returns must record under the lock before it closes the connection**
  (2026-10-20, backlog B461). `newConnRecorder`
  (`internal/atlasharvest/stored_base_test.go`) accepted, read the first
  bytes, `Close()`d, and only then appended to `seen`. The client's TLS
  handshake fails with EOF as soon as Close lands, so the tick can finish
  both legs and the subtest can call `connections()` before the second
  append: CI on Dependabot #1263 failed once with `the harvest client made
  1 connections, want one per due leg (submit, poll)`, and a re-run of the
  same commit passed. The same race can let the shape cases above that
  subtest pass when they should fail: they assert no connection reached
  the recorder, and a connection the client did make can still be
  unrecorded. A 50 ms sleep between Close and the append failed the
  subtest 20 of 20; recording under the lock before Close passed 200 of
  200 under `-race`. Grep of the repo's other test Accept loops found no
  second close-before-record: HTTP handlers (`authRecorder`, `genaSink`)
  record inside the handler before the response returns; `fakeMPD` records
  commands before its deferred Close; `handshakelog` waits on
  `StateClosed` after the line is written.

- **Dependabot's github-actions ecosystem groups `github/codeql-action*`
  so the three CodeQL steps arrive in one PR** (2026-10-20, backlog
  B459). `init` stamps its own version into a config file that
  `autobuild` and `analyze` refuse when the versions differ ("Loaded a
  configuration file for version '4.38.3', but running version
  '4.38.2'"). Without a group, Dependabot treats the three
  `uses:` lines as independent dependencies and opens one PR per step;
  the 4.38.3 batch (#1264 init, #1265 analyze, #1268 autobuild) each
  failed `analyze (go)` alone and was superseded by one combined PR
  (#1278). `.github/dependabot.yml` therefore has a `codeql-action`
  group under the github-actions ecosystem with
  `patterns: ["github/codeql-action*"]`; `update-types` is left unset so
  major, minor and patch all join the same PR (Dependabot's default for
  groups). The three SHAs in `codeql.yml` must still be equal — a hand
  edit can diverge them — and the workflow comment names the group
  instead of telling a maintainer to close singles by hand.

- **A docblock that names a test is a claim, and six of them were false.** Two
  stood in for an invariant nothing pinned at all; one was a false safety claim
  on a security boundary (`managed_controls.go` said a test "walks the registered
  routes so a new one cannot be added without a decision" — no test of that name
  had ever existed). `TestEveryCitedTestNameExists` sweeps the tree for cited
  `Test…` names with no definition. Write the guard or name the test that
  actually covers the invariant; do not leave prose asserting a check that is
  not there.

- **A fixture that omits a live gate describes a different bridge than
  production.** The gate belongs in the BASE fixture with a test overriding it
  both ways, and a fixture that wires a dependency the production path does not
  cannot see that gap at all — `upload.WithReclaimable` had two tests passing the
  option and zero production callers, so every 507 answered
  `reclaimableBytes: 0`. When only the wiring can be wrong, check the wiring.

- **...and once you HAVE committed, `git stash` is a no-op, which is the same
  trap inverted.** `git stash && go test && git stash pop` against a clean tree
  stashes nothing and runs the test against the FIXED build, so the control
  passes for the wrong reason and reports the opposite of the truth — the only
  tell is `pop`'s "No stash entries found", and it comes at the END. Check out
  the pre-fix commit instead (a throwaway `git worktree add <dir> <sha>`, removed
  after), and **assert you are on the old code** — grep the tree for the
  identifier the fix introduced and require zero — rather than assuming the
  stash took. Found on #941, where a "plain file works too" measurement was
  entirely an artifact of this. (Also: `grep -c … && next` exits 1 on zero
  matches and silently ends the chain.)

- **A field deliberately left unsynchronised binds TESTS too.**
  A `discovery.SendFailureLog`'s streak (each discovery client's `sendErrs`,
  the renderer's `sendErrStreak` until 2026-09-28) is only ever touched from
  its own tick loop, so a test calling its `Note` or `Reset` directly must do
  so with no loop live — before `Start`, or after `Stop` (which joins it).
  One that did neither raced under `-race` on CI and was not reproducible
  locally in 26 runs. Adding a mutex would pay production for a test's
  convenience.

- **…and a test that starts the loop decides what the loop's own sends do**
  (2026-09-28). `TestSendMSearchStreakResetsOnRestart` kept that ordering and
  still failed 10 of 200 runs on the dev Mac and 17 of 1,000 on Linux under
  `-race`: `Start` spawns the tick loop, whose first send lost a race with
  `Stop`'s close and took the streak to 1 before the failure the test drove,
  so that one logged nothing. Moving the capture before `Start` is not the
  fix: where a send goes through, the loop's SUCCESS resets the streak, and
  that version passed 5 of 5 on both hosts with `Start`'s reset deleted. The
  per-client `writeMSearch` seam makes the restarted loop's own first send
  fail on every host, and the test asserts that send's Warn; with the reset
  deleted it fails 20 of 20 on both. A test whose subject a live loop also
  moves cannot leave that loop's I/O to the host. The upstream client got
  the same seam and the same restart test
  (`TestUpstreamSendStreakResetsOnRestart`) when it gained the report.

- **Putting back slog's previous default does not put back the `log`
  package, so a capture goes through `loggingtest.SetDefault`** (2026-09-28).
  `slog.SetDefault` points the log package's output at the new handler and
  zeroes its flags, and `slog.SetDefault(prev)` with slog's own default (the
  one every test binary starts with) undoes neither, while that handler
  writes THROUGH the log package. So after the first capture in a binary,
  every later default-logger line went into the finished test's buffer: of
  200 runs of one discovery test, 1 printed its lines (200 after), and a
  failing test's diagnostics are what that swallows. It is also why the
  restart flake above showed no Warn. `SetDefault` puts back the default, the
  output and the flags, **the output and flags AFTER the default**: putting
  back a default whose handler is NOT slog's own points the log package at
  that handler again and zeroes its flags, so the other order ends on that
  handler, and only a test whose prior default is one it set can see it
  (`TestInstallersRestoreTheStandardLogger`, written in a parallel session
  and adopted here; swapped, its two such cases go red and every test over
  slog's own default stays green). `Record`, `ParkOn` and both capture
  helpers in `internal/dlna` use it (`handshaketest`, which redirects the
  log package itself, already put back its output, flags and prefix), and so
  does every capture outside the logging packages' own tests (the sweep
  below). **It refuses a parallel test, and a refusal changes nothing**: it
  calls `t.Setenv` before anything else, so a parallel test (or one with a
  parallel ancestor) panics there, and a later `t.Parallel` panics too. Two
  overlapping captures put back each other's state and leave the default on
  a finished test's handler, and `-race` cannot see it, since slog's default
  is an atomic pointer and the log package locks its output. Gemini on
  #1064 asked for a docblock warning; a rule stated only in prose (the
  `omitempty` time rule) was broken in ten fields before a guard went in, so
  this one is enforced. **And outside the logging packages' own tests, a
  test file may not swap the default by hand** (#1075): twelve files still
  put back only the default (29 references), and after each one's test a
  later test's `slog.Info` and `log.Print` both went into the finished
  test's handler, 0 of 2 lines reaching the output against 2 of 2 run alone
  (14 tests, go1.26.6); 2 of 2 once they went through `SetDefault`.
  `TestNoTestSetsTheDefaultLoggerByHand`
  (cmd/bridge) fails on a TEST file naming `slog.SetDefault` outside
  loggingtest's own tests (which build a prior default by hand, since the
  restore is their subject) or `logging.Init` outside internal/logging:
  through any import name, called or not (a `defer`, a method value), and on
  a dot import of either, whose calls carry no package name to read. `Init`
  counts because it is `slog.SetDefault` behind a once, with no restore; the
  metrics test called it. A test that wants a handler of its own installs it
  with `SetDefault`, never `Init`. **internal/logging's own tests call `Init`
  unqualified, which the scan cannot read**, so there `resetOnce(t)` puts
  back the default, the log package and Init's once, and the package's
  `TestMain` fails the run when a test left any of the four changed: a test
  that calls `Init` without `resetOnce(t)` passes itself and every other
  test, and fails only there.

- **A test helper that opens a store closes it in its own `t.Cleanup`.**
  `openTempStoreForBatch` opened a SQLite store under `t.TempDir()` and
  returned it; each caller was supposed to close it. A test that forgot
  left `bridge.db` open when TempDir's cleanup removed the directory.
  macOS deletes an open file and hides it; Windows fails the run with
  "The process cannot access the file because it is being used by another
  process" (B210, #1172, run 37882497814). The close is registered inside
  the helper, after `TempDir`, so it runs first (cleanups are
  last-registered first). `database/sql`'s `Close` returns nil when the
  DB is already closed, so a second close is harmless; the callers of
  these helpers only ignored that error, and those lines are gone. The
  same close went into `openTempStoreForPool`, `openTempStore` and
  `openBenchStore` (`b.Cleanup`). `TestAStoreHelperClosesBeforeItsTempDirGoes`
  registers its check before the helper and requires
  `sql: database is closed`. A helper that already closed, and one that
  `defer`s `Close` before it returns, were left. An `auth.Store` or
  `adminauth.Store` holds a JSON file it does not keep open and has no
  `Close`.

- **A test that boots a server on a goroutine drains it in a `t.Cleanup`, never
  a `defer cancel()` plus a cancel-and-assert tail.** The tail runs only when
  the body completes: a `t.Fatalf` above it Goexits, the deferred cancel fires,
  and the test returns without waiting. Measured on the failing path — the
  serve goroutine had NOT finished when the test binary exited, while
  `t.TempDir`'s cleanup (registered by the fixture earlier, so running later)
  removes the data dir from under a store still checkpointing, and that removal
  is then what gets reported instead of the assertion that failed. macOS hides
  it, because `RemoveAll` over an open file succeeds silently; it surfaces on
  the Windows leg, or as a leaked server racing the next test.
  `drainServeOnCleanup` is the ONE definition: wait on a channel the goroutine
  CLOSES, never `done` (a failure path may already have consumed the exit code
  — `waitForAdminReady` does), and report with `t.Errorf`, since `FailNow` from
  a cleanup skips the very removals the drain sequences itself against. Three
  such tests, written months apart, and the surviving shape had reached only
  the newest — so `TestEveryBackgroundGoroutineDrainsOnCleanup` pins the
  POPULATION, by AST: a text scan for the marker is satisfied by the comments
  that merely NAME a helper, and one for the old `defer cancel()` shape misses
  the sites that never had one. (#944; extended to the in-process loops, and
  `drainLoopOnCleanup` added beside it, in #945 — where a hand-written list of
  five files missed a sixth site that the shape match found.) **It reads
  every function in the test files, helpers included** (2026-09-28): it read
  Test functions alone, so a launch factored into a helper went unaudited,
  and two such helpers already existed. It wants the drain in the function
  that launches. **A serve test boots through a helper**: `bootServe`
  (main_test.go), which runs a command line, or `startConsoleBridge`
  (served_bridge_test.go), which writes the config, calls `runServe` with
  a `serveOpts` hook no flag carries, and builds the console and phone
  clients. Both start serve through `launchServe`, the one launch and the
  one drain, and with that drain deleted the Test-only guard stayed green.
  SonarCloud's gate fails a PR past 3% duplicated new lines and counts new
  lines that repeat OLD code, and an inline boot block was 16 to 23 lines
  of exactly that.

- **Two things the drain cannot fix by itself, both found converting the loop
  tests (#945).** A **`defer` beats EVERY `t.Cleanup`**, so a fixture that tears
  down with `defer store.Close()` can have no drain ordered behind it — the
  Close runs first, by construction, on the failing path. Measured on the
  smart-playlist test: pre-fix the regenerator was still running against a
  CLOSED SQLite handle (`store already closed when the loop returned = true`);
  as a `t.Cleanup` registered before the drain, false. And **a fixture that
  takes `*testing.T` must be built on the TEST goroutine** — `disabledIngester(t)`
  was called inside the `go func`, so `t.TempDir`, `t.Fatal` and `t.Cleanup` all
  ran off it; `FailNow` from a non-test goroutine is documented misuse (it
  Goexits that goroutine, not the test), and the `store.Close` registration
  landed at whatever moment the goroutine was scheduled, which can be AFTER the
  drain and so invert the very ordering the drain establishes. Neither is
  visible to an AST shape check, so the guard does not claim them.

- **A serve test waits for an EVENT until the test binary's deadline, never
  for a fixed time after a boot or a cancel** (2026-09-29, backlog B63).
  Serve's boot migrates and writes the store and its teardown checkpoints
  and closes it: disk writes with no bound a starved host keeps to. On
  nomos (Windows 11) with 24 writers syncing to its disk and 16 CPU hogs on
  the test's four CPUs, the store close took up to 16.4 s after the grace
  and a boot more than 30 s, and main's bounds failed 12 of 24 runs of the
  three tests CI had failed ("no statement compared a key within 10s" 4 of
  8, "serve never reached the tsnet start within 30s" and "runServe did not
  return" 6 of 8, "serve never reached the tailnet listen within 30s" 2 of
  8). With the waits below none of 24 failed, the seed test taking up to
  74 s.
  `serveGiveUp` (serve_wait_test.go) fires at the test's deadline less
  `serveWaitReserve` (30 s), and every wait on serve in a serve test uses
  it: the boot milestones (`waitForListening`, `waitForAdminReady`,
  `waitForServe`, the tailscale fakes' starts), the exits (`waitServeExit`,
  `waitBoundedServeExit`, `stopLiveServe`) and serve's work (the orphan
  sweep's refusal, the sox gate's sweep and scan). A wait that gives up
  prints serve's goroutines (`serveStacks`), and one on a serve that exits
  first reports its exit code. **The drains give up LATER**
  (`serveDrainGiveUp`, the deadline less 10 s): a drain after a wait that
  gave up still sees serve out once the cleanups after it let go, and with
  one give-up for both it reported a second failure about a serve on its
  way out. **So a hold the test takes on serve is released in a cleanup
  registered AFTER the drain**, or the drain waits on it to the deadline:
  a gate, a held print, a held mint, a sqlitetest Park (its own `Disarm`
  runs after the drain). **And nothing waits BEFORE the drain on what
  only the drain's cancel ends**: the wedge test's cleanup waited for its
  start there, on a start the drain's cancel releases, and every failed
  boot also reported "the released start did not return" (5 of 8). **A
  hang is still caught, at the deadline**: with the tsnet join unbounded,
  the wedge test failed at 60 s under `-timeout 90s`, its report naming
  `tsnetFront.stop`; debug a hang with a shorter `-timeout`. What a test
  pins about serve's pace stays on what serve does before its teardown's
  disk writes, from what it bounds: the drains-together test's order (a
  grace), a give-up's lower bound, and the tsnet join test's "no give-up
  line", asserted only when its start finished unwinding a second or more
  inside the grace (it measures when, and a 1 s start still fails the
  control). **Not converted** (backlog B107): the in-process tests' waits
  (the rescanner, the sweep passes, the album-gain render, sqlitetest's
  `Arm` in internal/backup and internal/manifest), loggingtest's 3 s
  `Park.Wait`, the tsnet front's unit tests, and clients' per-request
  timeouts. **A doctor test that calls the real lsof gives the probe the time
  the test has left** (`probeLimit`, `realProbeUsesTheTestDeadline`) and
  does not race the production 2s bound (backlog B338, 2026-10-12).
  Lengthening `probeTimeout` would hold `bridge doctor` on a wedged mount,
  and the timeout-contract tests leave the default so they still end at 2s.

- **…and past that deadline a wait hands out no event, one already buffered
  included** (2026-11-21, bridge lows 14's round 2). `waitForCount`
  (serve_probation_test.go) scanned the events serve's confirmation had
  buffered and returned the nth before it read its deadline
  (`serveGiveUpTime`), which its `select` alone consulted, so the store
  case's retry loop (`TestAStoreThatDoesNotAnswerIsNotReady`, which passes
  unusable rounds over), once it had fallen behind while rounds queued up,
  went on taking them past the deadline and into the cleanups' reserve. Its
  wait is `awaitCount` now, the deadline an input (`waitForCount` computes
  it, its two-minute fallback for a binary with no deadline included, and
  keeps the `Fatal`), which refuses, naming the kind, the count and the
  events, once the deadline has passed, before it returns an event its scan
  found. `TestAWaitPastItsDeadlineHandsOutNoBufferedRound` queues five
  unusable rounds and asks for each next one with a deadline already past:
  the wait as it was handed out all five, its first refusal the sixth ask's;
  now none, the first ask refused. **Don't return an event a wait's scan
  finds once its deadline has passed: a loop that fell behind while events
  queued up would take them into the cleanups' reserve.** The record:
  `ops/engineering-log/2026-11/2026-11-21-bridge-lows-14--fix-bridge-lows14.md`,
  its round 2.

- **…and a watcher test waits for the watcher's walk, a watch and a row
  the same way** (2026-09-29, backlog B104). The watcher tests slept 100
  or 150 ms for Run's initial walk and gave the row 3 s, and a file created
  before its directory is watched makes no event at all:
  `TestWatcherWatchesARootThatIsALinkToALink` failed that way on the macOS
  CI leg ("…never reached the manifest through the watcher"), and a drop
  with no sleep fails it 10 of 10. On a Linux host starved by a CPU hog
  (one CPU, cgroup weight 1 against 100) the walk ended up to 288 ms after
  Run started, the test failed 11 of 110 runs and the four other watcher
  tests with the same sleep 26 of 50; after, none of 100 and none of 50.
  `startWatcher` returns once `afterInitialWalkHookForTests` says every
  watch is registered (per instance, set before Run, as
  `afterDispatchHookForTests` is), and `watchWaitUntil` waits for a row or
  a folder's watch until the test binary's deadline less
  `watchWaitReserve`, or less half of what is left when that is less: a
  whole reserve under `-timeout 20s` put every give-up in the past, and
  each wait failed at once (CodeRabbit on #1115; B63's serve helpers keep
  the whole reserve). **A wait that can end on a failure event does**:
  the link-chain test stops on a subtree scan outside the root (#1090's
  defect, red in 0.09 s), and the dot-named and linked-root tests read the
  watch list once the walk is done. An absence has no event of its own, so
  `TestWatcherIgnoresDotfiles` drops a track after its dotfiles and waits
  for a scan that indexed the track to return
  (`afterDispatchHookForTests`): that scan listed the dotfiles too. Its
  dotfile was `.DS_Store`, which the scan's extension filter keeps out
  whatever the dot rule says; `._track.flac` (macOS's AppleDouble twin on
  exFAT or SMB) is kept out by the dot alone, and goes red without it.
  That test said until then that a dotfile's event triggers no scan;
  handleEvent filters by operation, not by name, so it always did.

- **A serve test that needs a tool the live gate probes answers the
  probe, never with a process on PATH** (2026-09-29, backlog B105).
  `TestServeProjectionFollowsTheLiveUpscaleGate` opened the upscale gate
  with a stand-in sox, a shell script first on PATH. `ProbeSox` gives
  `sox --help` 2 s, a timed-out probe reads as no sox, and the shared
  cache keeps that 30 s, so under sibling sessions' load the dev Mac
  failed step 1 ("/v1/health says upscaleEnabled=false with the flag at
  true…") in two sessions' gate runs. A stand-in slower than 2 s fails it
  every time, and on a Linux host starved by a CPU hog, under -race, the
  health request that ran the probe took up to 2.08 s. `serveOpts.soxProbe`
  stands in for the probe inside `soxToolchainCache`, the one sox probe
  serve makes (`withUsableSox`), which also puts the test's health check
  on Windows, where no shell script runs. With every `/bin/sh` exec
  delayed 2.2 s, main failed 10 of 10 and the branch none. **Serve's boot
  line reads that probe too**: it probed for itself (`soxFeatureReady`),
  the one consumer the stand-in did not reach, and a second fork at boot
  (`TestServeBootLineReadsTheSharedSoxProbe`). The product's 2 s is not
  the test's to raise.

- **The shared sox probe keeps its last answer through a probe that times
  out, and only its first snapshot waits for a probe** (2026-10-14,
  backlog B142). It ran `sox --help` under its lock on the request path
  whenever its 30 s TTL had run out, and cached a timed-out probe as no
  sox for the TTL: on a host whose sox is only slow to start (a swapping
  host, a PATH wrapper on a slow mount), the live upscale and analysis
  gates closed, `/v1/health` said `upscaleEnabled: false` and every
  manifest page lost its tracks' `variants` for 30 s, and the request that
  ran the probe waited up to 2 s with every concurrent one behind it. Now
  a snapshot after the TTL answers from the cache at once and starts ONE
  background probe (`soxToolchainCache.refresh`), which replaces the
  verdict when it answers; a timeout (`transcode.ErrSoxProbeTimeout`) keeps
  the last answered verdict and logs once per run of timeouts. **A sox
  that is not on PATH, or that runs and fails, is the verdict the moment
  its probe answers; with no verdict yet a timeout is one** (the gates stay
  closed until a probe answers). `ProbeSox` stops waiting for its output
  pipe `soxProbeWaitDelay` (1 s) after its deadline (`exec.Cmd.WaitDelay`):
  a PATH wrapper's child that outlives the killed wrapper held the pipe
  open, so the probe, and the background one with it, waited as long as
  that child lived. The probe stays the one serve makes
  (`soxProbeCallers` names `refresh`). **Don't read a probe that could not
  answer as no sox, and don't probe on the request path once there is a
  verdict** (`TestASoxProbeTimeoutKeepsTheLastAnswer`,
  `TestASnapshotAfterTheTTLDoesNotWaitForTheProbe`,
  `TestASoxThatLeftThePathClosesTheGatesWhenItsProbeAnswers`,
  `TestWithNoAnswerYetATimeoutIsTheVerdict`,
  `TestConcurrentFirstSnapshotsShareOneProbe`,
  `TestProbeSoxTimeoutDoesNotWaitForAChildHoldingItsOutput`).

- **Put a test seam on the instance it serves; where a package-level seam
  must remain, its restore runs after every goroutine that read it has
  FINISHED, and cleanups run last-registered-first** (2026-09-28). The
  first half is the per-SERVER rule under the 2026-09-09 LOUPE entries,
  met a second time. `statFunc`, the reachability probe's `os.Stat` seam,
  was a package variable, and `TestReachabilityProbe_InflightGuardIsPerRoot`
  restored it in a cleanup registered after `hangingStat`'s release, so
  the restore ran FIRST, while the probe goroutine that had read the seam
  was still parked in the stand-in; CI reported the race once and the rerun
  passed. **A released goroutine has not finished**: the release is the
  test's own close, which puts the test before the goroutine and not after
  it, so release-then-restore raced 5 runs in 5, as did release, a 50 ms
  sleep, then restore; only something the goroutine does AFTER its read,
  seen through synchronisation (its delete of its in-flight flag, under
  `c.mu`), orders the read. The first fix waited for exactly that, and
  CodeRabbit found the flaw a wait keeps: past its deadline it still had
  to restore, so it traded the race for a bound. The seam is now
  `reachabilityCache.stat`, set to `os.Stat` by `newReachabilityCache`
  and read by `probeLocked` under `c.mu` into a local the stat goroutine
  calls, so a test's stand-in reaches only its own cache and nothing is
  put back. **A race report is only as good as the detector's history**:
  it keeps four accesses per memory word, and a racing read was reported
  in 10 runs of 10 when two synchronised reads from other goroutines
  followed it, and in 0 of 10 when three did (a 30-line probe, go1.26.6).
  Here the healthy probe's read displaced the hung one's once the sibling
  test's accesses were in the word: 0 of 10 runs after the sibling and 0
  of 3 whole-package runs reported it, against 10 of 10 run alone.
  **Reproduce and negative-control such a race with the one test alone**
  (`-run '^Name$'`). The tree restores about fifty other package-level
  seams in one-line cleanups; they were not audited for this shape.

- **Windows CI catches wall-clock assumptions** — ~15.6 ms granularity means two
  stamps milliseconds apart are not reliably ordered. Assert on counted events,
  and detect "was this rewritten?" by planted CONTENT, never by comparing mtimes
  (two writes in one tick leave them equal, so the check silently passes on the
  platform most likely to break). Normalize CRLF before any `\n`-literal scan of
  a static file — there is no `.gitattributes` pinning `eol`. **A time decoded
  from JSON has no monotonic reading**, so `After` against a local
  `time.Now()` compares wall clocks, which is where the tick bites:
  `TestServeWithoutSoxReportsUpscalingOffOnEverySurface` waited for the Jobs
  card's `lastFinishedAt` to pass the instant of its nudge, a sweep the gate
  refuses finished inside the tick, and the wait ran out on the Windows leg
  (2026-09-28; 6 runs of 6 under a simulated 15.625 ms clock). A serve test
  counts through a `serveOpts` hook instead (`autoOptimizeSwept`). **An mtime
  compare is wrong in BOTH directions** (B52, 2026-09-28): "was it written?"
  FAILS correct code when both writes land in one tick, and "was it NOT
  rewritten?" passes with the guard removed. Five tests held the pattern with
  this rule in front of them (four in internal/auth, the tls reload test).
  They count writes (`inCommitWindow`), read the file back through a fresh
  store, and compare identity (`os.SameFile`): every write here stages a new
  file and renames it, so a rewritten path is another file, which bytes
  cannot tell for a rewrite of the same bytes. **A FAT disk image reproduces
  the class on any Mac**: `hdiutil create -fs MS-DOS` keeps 2 s mtimes, and
  `TMPDIR` on it puts every `t.TempDir()` there.

- **A real timer a test fixture arms outlasts the test binary, unless the
  test is about that timer** (2026-10-23, the pairing fixtures). A pairing
  store expires a request on a real `time.AfterFunc` armed at
  `CreateRequest`, which its injectable clock does not move, so a fixture's
  TTL takes part in every test that creates a request and races the test's
  own round trips: past the TTL, Approve and Decline refuse the request and
  a poll or a stream reads it as expired; past the grace, the row is gone.
  `pairingEventsTestSetup` had 500 ms and a 300 ms grace, and
  `TestPairingApprovalSharedBusRedactsSecrets`, which opens two streams and
  drains one before it approves, failed on a loaded windows-latest runner
  ("Approve: pairing: request not found", CI run 39930976048);
  `pairingTestSetup` defaulted to 100 ms with no test on it about the timer.
  With a second's delay after each create, 11 tests on the two fixtures
  failed on those values and none on `pairingTestTTL`, an hour, past the
  30-minute `-timeout` every test binary here ran under then (45 minutes for
  `make test` since backlog B897, still under the hour). The third time
  the class bit: `internal/admin`'s fixture went to 5 s on PR #104, and
  `TestPairingCreateQueueFull` to a minute on #674. **Don't shorten a shared
  fixture's timer to keep the suite fast: a test about expiry passes a
  short one of its own** (`pairingTestSetupTTL`, or a store of its own; the
  store's timer tests are in `internal/pairing`).
- **A port free on BOTH TCP and UDP cannot come from either allocator, so
  `drawLoopbackTCPAndUDPAddr` binds random numbers from 20000–32767 on both at
  once** (#1026). Windows hands ephemeral ports out IN SEQUENCE, TCP and UDP
  each from a cursor of its own (macOS does the same for TCP; Linux draws both
  at random), so asking an allocator again tests the NEXT number, not another
  one: the old helper's twenty TCP draws were twenty consecutive numbers on
  UDP. CI's Windows runners carry per-protocol WinNAT reservations: 200 UDP
  numbers the TCP cursor still hands out (starting anywhere from 49509 to
  58788) and 200 TCP numbers the UDP cursor still hands out (49698–49897), on
  six of seven VMs sampled. A draw started in front of either block fails
  twenty times with WSAEACCES, reproduced on three runners of three: the shape
  of the one CI failure, twenty refusals in 10 ms. **So "draw UDP first" moves
  the failure to the other block, more draws buy numbers the 200-long block
  still covers, and parsing `netsh … excludedportrange` misses a run of held
  sockets.** Random numbers are independent draws, and 20000–32767 lies below
  every target platform's ephemeral range (Linux 32768, Windows and macOS
  49152), so no allocator can hand the number out before serve binds it:
  30,000 calls on six runners rejected no draw.   A failure names every address
  tried and its error; the old message said only "20 draws", which is why
  finding this took a probe on the runner.

- **A serve test hands serve its listeners, never a closed port's number**
  (2026-10-09, backlog B313). `freeLoopbackPort` and
  `drawLoopbackTCPAndUDPAddr` bind `127.0.0.1:0` (or a drawn number), read
  the port and close. Between that close and serve's own bind another
  listener takes the number, and serve exits `address already in use`.
  Bridge #1166 CI (run 37865927261, `test -race (rest)`) lost
  `TestServeRedeemsThePairingLinksCode` that way on the admin port; the
  same close-then-reuse is what the HTTP/3 tests did with the TCP-and-UDP
  draw. A port serve, a served bridge or a probe will bind stays open
  (`holdLoopback`, `holdLoopbackTCPAndUDP`) and is handed in on
  `serveOpts` (`adminListener`, `lanListener`, `lanPacket`). Serve adopts
  one only when `Addr` is the address the config names (`--addr` for the
  LAN pair); a mismatch is a startup error and the listener stays with
  the caller. Nil is production, which listens itself. `admin.Server.Serve`
  still listens; `ServeListener` is the handed path. `freeLoopbackPort`
  remains for a port that is only written into a config and compared.
  A handed UDP socket is validated before the LAN TCP listen
  (`refuseHandedPacket`): HTTP/3 disabled with a socket handed in, or an
  address that is not the config's, returns 1 while nothing is bound. A
  return after that listen closes the listener this function bound.
  `waitForAdminReady` is GET /healthz, any response, and retries until
  one arrives or serve exits. A dial is not readiness: a handed admin
  listener already accepts before ServeListener. The API port stays a
  dial (`waitForPortAccepting`); it speaks TLS.
  (`TestAHandedListenerCannotBeTakenBeforeServeBinds`,
  `TestAHandedListenerOnAnotherAddressIsAStartupError`,
  `TestARefusedHandedUDPSocketLeavesTheLANPortFree`,
  `TestTheAdminReadinessCheckWaitsUntilServeAdoptsTheListener`.)

  **A shutdown assertion observes the original listener (for example,
  Accept returning net.ErrClosed), never a dial of its released port, and
  checks failed-Start rollback before Stop can mask it** (2026-10-25,
  backlog B547). The MediaServer's none-binds golden dialled its old port
  after Stop: a parallel test could already own it. Its fixture also used
  listen-then-close before Start. The DLNA fixtures now hand Start a live
  listener, and the golden retains that TCPListener and requires Accept to
  return net.ErrClosed before Stop. A wrapper signals after delegating Close
  to the real socket; its wait is bounded, without changing HTTP's Accept
  deadline and making Serve close the socket itself. Serve may still be
  entering on its goroutine when Start returns, and closes it as it observes
  Shutdown. Stop remains as cleanup.
  The production failure path's Shutdown, rather than Stop, owns rollback.
  Refusal-only dial fixtures can use port zero, which no listener can own;
  binding port zero always allocates a nonzero port.

- **A test asserting that a message NAMES A PATH must not substring-match the
  raw path.** `%q` escapes backslashes, so a Windows `C:\Users\…` renders as
  `C:\\Users\\…` and `strings.Contains(out, dir)` fails on that platform
  alone. Accept either rendering — the property is that the path is named, not
  the verb it is named with; pinning `%q` instead would go red on a benign
  change to `%s`. **And a quick follow-up push CANCELS the in-flight platform
  legs**, so a green tick on an older SHA is not evidence Windows ran: #941's
  code commit had its Windows and race legs cancelled by a docs-only push
  twenty minutes later, and the defect surfaced on the leg's first real run. (#941)

- **CI's cost is SQLite under the race detector, not the tests' shape.**
  `modernc.org/sqlite` is pure Go, so every page operation is Go code `-race`
  instruments, and the multiplier is ~48x, not the usual eight: deleting 2,000
  rows through `DeleteTracksBatch` measured **1.43s normally against 69s under
  `-race`**. `internal/manifest` was 1392s of a 25m18s race job; nothing else was
  close. **Before optimising a test, measure which PACKAGE the job is spending
  its time in** — a batch that fixed `internal/adminauth` (297s → 40s, real) was
  first written up as fixing the job, which it does not.

- **…and its WALL CLOCK is one package's SEQUENTIAL runtime, which no number
  of cores touches.** `-p $(nproc)` parallelises across PACKAGES; inside one,
  tests run in a single binary unless they call `t.Parallel()`, and that appears
  in **0 of `internal/manifest`'s 138 test files and 0 of `internal/admin`'s
  131**. Measured 2026-09-21: 895s wall over ~1,970 CPU-seconds — the scheduler
  was packing four cores well and the floor was `manifest` alone at 760s
  (`admin` 668s, `cmd/bridge` 218s, everything else under 140s). So the race job
  is SHARDED BY TEST NAME (`.github/scripts/test-shard.sh`, four legs each for
  those two plus one `rest` leg): **895s → 287s**, near-linear, with
  `cmd/bridge` at 218s the new floor — splitting `rest` further buys nothing.
  The gate's critical path is now `test (windows-latest)` at 353s, so measure
  again before optimising the race job any further. **A self-hosted runner is
  the WORSE answer here**: measured at ~1.85x (the dev Mac runs `manifest` in
  410s against the runner's 760s), it is less than sharding, GitHub's own
  guidance is that self-hosted runners do not belong on a PUBLIC repo (a fork PR
  runs arbitrary code on the machine), and standard hosted runners are free for
  public repos so the extra legs cost nothing billed.

- **A sharded suite's whole risk is a test that runs in NO shard** — every leg
  reports PASS, the gate is green, and nothing in the tree notices. Four guards,
  each of which caught something: the partition is verified as **SET EQUALITY**
  against the full list, never a count (a matching sum is also what you get when
  one name lands in two shards and another in none); `-run` is **ANCHORED**
  `^(A|B)$`, because it matches each `/`-part UNANCHORED and `internal/manifest`
  really has **23 name pairs where one is a prefix of the other** (unanchored
  `TestAnalysisCoverage` selects 2, anchored selects 1); discovery runs under
  **the same `-race`**, because `-race` defines the `race` build tag, so a
  listing taken WITHOUT it describes a different build — and a `//go:build race`
  test would then be in neither the listing nor any shard. Not hypothetical:
  this repo already carries `racefixture_race_test.go`. (It is also strictly
  less work — the non-race listing builds a second binary nothing uses.) And the
  `rest` leg asserts the WORKFLOW MATRIX schedules the exact index set
  `0..n-1` of every group it skips, because checking that the group is merely
  MENTIONED passes when one leg is deleted and 208 tests then run nowhere.
  **Fuzz targets belong in the partition** — without `-fuzz` they run their seed
  corpora as ordinary tests, so dropping `Fuzz*` retires every corpus from CI
  with no red X. The shard COUNT lives in the script
  (`SHARDED=(manifest:4 admin:4)`), never in the matrix: two places that must
  agree about a partition can disagree silently, since a leg passing a different
  count partitions the same names differently.

- **`set -e` does not fire inside an `if` condition, so `[ "$x" -lt N ]` on
  caller input is not a guard.** A non-numeric value makes both halves error,
  the condition evaluate FALSE, and execution carry on — `test-shard.sh manifest
  abc` printed two lines of raw `[: abc: integer expression expected` and then
  failed with "is empty (more shards than tests?)", a confident wrong diagnosis.
  Compare against the admitted STRING set instead, which also disposes of `007`
  (bash `test` reads a leading zero as OCTAL while awk reads decimal, so the
  bounds check and the partition disagree about which shard it is) and of a
  21-digit value (bash rejects it as not an integer at all, so a numeric guard
  could never bound it). Same family as the grep below.

- **A test whose subject is not durability, and which makes thousands of durable
  writes on its way (an engine started thousands of times, each start's
  reservation written through the strict writer), counts the flush of each such
  write's staged file instead of making it, in the step that writes it alone, and
  asserts in that step that the write asked for its flush and that the strict
  writer's directory barrier ran after it** (2026-11-19, backlog B942).
  `TestAdoptionBoundsReservedSpaceAcross4097Restarts`,
  `TestRestoreAdoptsUUIDOnlyAfter8193Starts` and
  `TestLegacyFloorlessSnapshotRestoresAboveTheAdoptionCeiling` check the
  reservation's arithmetic over 20,483 real engine starts a run, each of which
  flushed its staged reservation file: on the Linux test host's ext4, without the race
  detector, the three took 139.6 s with the flushes and 5.0 s counting them, and
  `internal/backup` 477.5 s against 342.7 s, while on windows-latest the package
  had reached its 30-minute cap on the slowest runners. Each numbered start calls
  `stubReservationFlush` before it starts the engine, so the hooks' restores run
  once the engine has stopped, and `requireOneDurableWrite` after its token
  check: exactly one staged reservation file (the engine's `.player-ids-` prefix)
  asked for its flush, and after it the strict writer's barrier of that file's
  directory, which `atomicwrite.WriteBytes`, flushing through the same seam,
  never runs (its barrier is `commitDirEntry`'s). Every other file in the step is
  flushed, and so is everything the test does outside its numbered starts: the
  snapshot, the restore, the adoption, the starts after the loop. A real engine
  start's flush stays in every other `reservationStorage` test that starts one,
  and in the engine's `TestAReservationIsMadeOnlyWithItsDirectoryEntry`; a flush
  that fails, in the restore's failure injection
  (`TestRestoreRequiresTheReservationBarriersBeforeIdentity`, its file case); a
  crash either side of a flush, in `crashRestore`, which still makes each; the
  strict writer's own barriers and checks, in atomicwrite's
  `TestWriteBytesDurable_*` tests. Controls, as `go test -overlay` builds: the
  first start's value one later reds the three at their first start by their token checks, over main's
  test files and over the fix's alike; the strict writer skipping its staged
  file's flush (the rename and every barrier kept), the engine writing its
  reservation through `WriteBytes`, and a start writing it twice each red all
  three by the new check, every token check passing, where main's test files stay
  green. **Don't stand the counter in for a whole test (its snapshot, restore and
  lifecycle writes keep their real flushes), assert a total across its steps,
  count a flush without asking which writer asked for it, or count the flushes of
  a test whose subject is durability.** Record:
  `ops/engineering-log/2026-11/2026-11-19-b942--fix-b942-backup-windows-cap.md`.

- **Size a SQLite-heavy fixture by build tag when the test has no concurrency.**
  The compaction tests seed, delete and vacuum on one goroutine, so `-race` can
  find nothing in them — but the code paths must still RUN there, so shrink the
  fixture rather than skipping the test. The property that needs the full size is
  asserted in the `!race` build, which is exactly what the macOS and Windows legs
  run (`go test ./...`, whole suite, no `-race`, ~3 min). **Gate the
  "does this fixture still reproduce the hazard" assertion on the full size**, or
  it passes vacuously at the small one.

- **`TestEveryCitedTestNameExists` scans `_test.go` COMMENTS too.** It read
  only non-test source, so a docblock in a test file naming a renamed
  sibling was invisible — fifteen were, including a first sentence on the
  fsync contract claiming a property the test beneath it does not pin.
  Test files are parsed with go/parser and only their comment groups are
  scanned (a string literal can spell a test name and is not a citation).
  A historical note naming a removed test is REWORDED rather than exempted,
  and the guard scans its own file, so its examples cannot name one either.
  (#921)

- **…and the TRACKED `.md` docs, with four exemptions and one hard
  constraint.** It read Go only, which is how #945's rename left three stale
  citations in `CLAUDE.md` and the log — the auto-loaded file being the most
  expensive place for a stale guard name. Exempt: `ops/plan-*.md` (a plan
  names coverage it INTENDS — thirty of the forty stale names were in one,
  all correct as written), three metasyntactic `-run` placeholders, one
  test owned by the private conductor repo, and, since B888 (2026-11-18), the
  engineering log's frozen archive, `ops/engineering-log.md`, by that exact
  path: a record written before the freeze names the tests of its day and can
  no longer be reworded, so a test only it cites may be renamed or retired, and
  the scan never opens it. Every file under `ops/engineering-log/` is a doc
  like any other, and the PR that renames a test an entry cites corrects the
  entry. **TRACKED is load-bearing**:
  `ops/*audit*.md` and friends are gitignored and differ per machine, so the
  first draft failed on this one and would have passed on CI and a fresh
  clone — a verdict that depends on untracked local files is not a guard. The
  discriminator is `.git`: absent means a fixture tree with no ignore rules,
  present means git must answer and a failing git is reported, never quietly
  widened back. **Elide the `Test` prefix** (`…ServeDrainsOnCleanup`, or
  `…_FileHandler_…` for an underscore name) when a note must name a test that
  no longer exists: the pattern needs the prefix itself, so the name stays
  readable without claiming to exist. Four stale
  citations were corrected, not exempted — three plain renames and the guard
  name #945 retired — plus one FALSE POSITIVE, a UA string literal that was
  being discussed rather than cited. Keep the two apart: a stale citation is
  repointed or elided, a false positive means the prose should stop spelling a
  token it is only talking about. (#946)

- **…and every name `go test` runs, which is more than `Test` and an
  uppercase letter.** The pattern took only that shape, so no citation of the
  223 tests named `Test_…` (internal/dlna's convention) was ever checked, and
  five names of tests that did not exist were cited, one of them the
  engineering log's record of what guards a DLNA invariant. It is `go help
  testfunc`'s rule now: `Test`, then a letter of any script that is not
  lowercase, a digit, or underscores and a letter or digit. **Measure the
  population a pattern must cover, not the example that prompted it**: 32 of
  the 223 continue in lowercase after the underscore, so "`Test_` then
  uppercase" would have left them unguarded. **A `Test_` citation passes as a prefix only if it stops on
  a word boundary**, ending on an underscore or just before one
  (`…_CDS_Search_` names that family). The prefix rule had been "verifying" a
  fixture FOLDER name quoted in a comment against eighteen unrelated DLNA
  tests. camelCase has no delimiter to check and keeps its leniency. **The
  walk skips a directory below the root that has its own `go.mod`**: another
  module, which `go test ./...` never runs. `.claude/worktrees/` is the case
  that exists. Three leftover worktrees still held the stale citations, so
  the extended guard went red in the main checkout alone, and an old copy's
  tests can satisfy a citation this tree no longer backs, which passes. That
  was the one directory rule #995 added (#1007 added the `.git` rule, for a
  checkout with no go.mod); #993's reason for not borrowing the go tool's
  `.`-directory rule (`.github/`) still holds. (#995)

- **The Dockerfile REQUIRES BuildKit, and its builder `FROM` says so through
  an invalid fallback:**
  `--platform=${BUILDPLATFORM:-this-Dockerfile-requires-BuildKit--build-with-docker-buildx}`.
  BuildKit always sets `BUILDPLATFORM`, so the fallback is inert there
  (measured: amd64 and cross-compiled arm64 binaries byte-identical to the
  bare form's, `--check` clean). The legacy builder — what `docker build`
  falls back to when the buildx plugin is missing, which is the DEFAULT with
  Ubuntu's and Debian's `docker.io` — sets nothing, and the bare form died
  with a platform-regex dump naming neither BuildKit nor buildx. **Never
  replace it with a real default.** Under BuildKit a declared `ARG` default
  does not fill a gap, it REPLACES the automatic value, globally and in a
  stage (`ARG BUILDPLATFORM=linux/s390x` echoes `linux/s390x`; `ARG
  TARGETARCH=bogus` echoes `bogus`), so `ARG BUILDPLATFORM=linux/amd64` puts
  every arm64 host's Go compile under QEMU and a `TARGETARCH` default ships
  one arch's binary in every leg. `:-linux` did build a working image on the
  legacy builder (measured on amd64) and was refused anyway: a second path no
  CI runs, for a builder Docker has deprecated. #451 had already shipped one
  such path — `ARG TARGETOS=linux` "so a non-BuildKit `docker build` still
  builds", dead from the day it landed because the `FROM` failed first. `:?`
  would read better; `:-` is the form every Dockerfile lexer parses. `make
  docker` is `docker buildx build --load` behind a `check-buildx` guard.
  **`docker.yml` runs only on tags and dispatch**, so a Dockerfile PR gets no
  CI build at all: verify on a real daemon under BOTH builders
  (`DOCKER_BUILDKIT=0` forces the legacy one). (#983)

### B544 — developer test TMPDIR (2026-10-26)

- **Developer test targets (`test`, `test-fast`) use a target-specific exported TMPDIR, defaulting to absolute `$(CURDIR)/.tmp` when the caller's environment is unset or empty; keep `.tmp/` in both ignore files.** A non-empty caller value wins. Keep Unix-socket fixtures on short paths or bind by basename from their directory: deep checkouts exceed `sun_path` (B544).

The player refuses volatile storage, so a developer host with `/tmp` on
tmpfs needs test files on disk too. Only `test` and `test-fast` export the
fallback, creating it with quoted `mkdir -p`; a non-empty caller TMPDIR
wins. `.gitignore` and `.dockerignore` exclude `.tmp/`. CI keeps its own
`runner.temp`. A deep checkout can exceed Unix `sun_path` (104/108 bytes):
the socket census confirmed MPD uses short `/tmp/mpd*` directories and
fsutiltest binds a basename after Chdir. Keep those protections.

Proof recorded in `ops/engineering-log.md` under B544/B520: a real
unset-TMPDIR `make test` of config passed under `-race` with Go 1.27.3;
dry runs for unset, empty, caller-set and space-containing values showed
the correct quoted paths. This is a default location, not a claim that
every checkout is on persistent storage.

### B740 — the census skips make test's TMPDIR (2026-11-07)

- **…and the build-site census skips that `.tmp` at the root, by its name (`makeTestTmpDir`), never by the environment's TMPDIR, which a bare `go test` sets elsewhere; `TestTheCensusSkipsTheMakefilesTMPDIR` holds the name to the Makefile's TMPDIR line** (2026-11-07, backlog B740). **Don't rename the Makefile's default or the constant alone, skip a `.tmp` below the root, or skip the environment's TMPDIR.**

The census (`discoverBuildSites`, which `TestBuildTagsAgree`,
`TestRealTreeBuildSiteCensus` and `-check-build-tags` share) reads every
operational file the walk reaches, and it reached `.tmp` while every
package's tests made and removed their temporary files there: it failed
"build site must not be a symlink" on `scripts/install-test`'s link at
`run/user/1000/bus` (an extensionless name, whose mode reads executable on
Unix), and could as well meet a test's stub that runs `go` or a file removed
between the listing and its read. Nothing in `.tmp` is the repository's
(both ignore files exclude it). The skip is decided at the root by the
name, before the directory is listed, as the `_` rule is, and holds for
`-check-build-tags` too: a `make build` beside a running `make test`, or a
`make build-all` after a killed test binary left its trees there, met the
same files. The name is a constant, not the environment's TMPDIR: a bare
`go test` has TMPDIR elsewhere (`/tmp`) and still walks the repository's
`.tmp`, and a skip of the environment's directory passed under
`make test-fast` and failed under a bare run (the record's control C740-3).
Not every dot-directory: `.github` and `.claude` hold sites the census must
read. (This said until 2026-11-13 that the Go-file sweeps skip every name
the go tool ignores, which held for the blank-keeper guard alone of the
four the record named: the citation guard's walks and the hash-cost and
flac-handle guards read `.github` on purpose, and `.tmp` with it, until
B567, below.)
`TestTheCensusSkipsTheMakefilesTMPDIRAtTheRoot` plants in a fixture's
`.tmp`, read from the Makefile, what the suite leaves there, and keeps a
link at the root, in a `.tmp` below it and in a look-alike `.tmp.old`
failing the census. Record: `ops/engineering-log.md`, B740.

### B567 — every sweep from the root skips make test's TMPDIR (2026-11-13)

- **…and so does every other sweep from the root that reads this checkout's files, by `sweeptest.IsMakeTestTmpDir`: the citation guard's walks (`skipsForCitations`, which `productionCalls` shares), the hash-cost guard and the flac-handle guard, which read dot-directories on purpose, while a sweep that skips every name the go tool ignores skips it already; `TestTheSweepsSkipTheDirectoryTheCensusSkips` holds `sweeptest.MakeTestTmpDir` to the census's constant, which the census, a program, cannot share with a package only tests import** (2026-11-13, backlog B567). **Don't give a sweep from the root a check of its own for that directory, rename either copy of its name alone, or skip a `.tmp` below the root or a name that only begins with it.**

B740's record said the Go-file sweeps (the citation guard, the hash-cost,
flac-handle and blank-keeper guards) already skip every name the go tool
ignores, `.tmp` among them, so that the census was the one sweep that read
it. Of the four, only the blank-keeper guard's rule (`moduleDirRule`, over
`goToolIgnores`) did, with the sweeps that share it and the few that skip
every dot-directory of their own. The citation guard's walk
(`scanTestCitationsIn`) and `productionCalls`, both over
`skipsForCitations`, the hash-cost guard (`hashCostDirRule`) and the
flac-handle guard (`flacDirRule`) read `.github` on purpose, and read `.tmp`
with it. While make test ran with its TMPDIR there, every package's tests
kept their temporary trees in it, and the go command its work directories,
so a Go file there changed these sweeps' answers (a test defined there
satisfied a citation this tree does not back, a comment there cited a test
nothing defines, a setter call or a leaky flac call there was reported as
this module's, a file there in mid-edit failed the walk), and a directory
removed between its listing and its own failed the walk outright. A
leftover tree in a worktree's `.tmp` turned the five whole-tree guards built
on them red, and none once they skipped it.

Each of the three predicates skips the root's own `.tmp` by
`sweeptest.IsMakeTestTmpDir`, decided by the name before the walk lists it,
as the census skips it by `makeTestTmpDir`. The three test packages share
that one definition, `sweeptest.MakeTestTmpDir`. The census keeps its own:
it is a program, and sweeptest is imported by tests alone, nor can a test
package reach a program's unexported constant. So
`TestTheSweepsSkipTheDirectoryTheCensusSkips`, beside the census, holds the
two to one name, as `TestTheCensusSkipsTheMakefilesTMPDIR` holds the
census's to the Makefile. Only the root's: a `.tmp` further down, a name
that begins with `.tmp` and the Go program under `.github` are read as
before. A sweep that skips every name the go tool ignores needs nothing: it
never reaches `.tmp`. A directory removed mid-walk is stood in for, never
raced, by `sweeptest.Removal`, a walk that removes its directory at the
moment the walk reaches it, after the directory above it was listed and
before it is listed itself, which each sweep takes through its package's
walk seam (`sweepWalkDir`, `hashCostWalkDir`, `flacWalkDir`).
`TestTheCitationGuardsWalksSkipMakeTestsTMPDIRAtTheRoot`,
`TestTheCitationGuardsWalksFinishWhileMakeTestsTMPDIRChanges`,
`TestHashCostSweepSkipsMakeTestsTMPDIRAtTheRoot`,
`TestHashCostSweepFinishesWhileMakeTestsTMPDIRChanges`,
`TestFlacSweepSkipsMakeTestsTMPDIRAtTheRoot`,
`TestFlacSweepFinishesWhileMakeTestsTMPDIRChanges`, `TestIsMakeTestTmpDir`
and `TestARemovalRemovesWhatTheWalkReaches` pin it. Record:
`ops/engineering-log.md`, B567.

### B520 — self-dial candidate search (2026-10-26)

- **A host-address test must establish self-dialability, not just bindability, without switching to loopback or an unspecified address when the specific-IP branch is its subject.** B520 tries every non-loopback IPv4 candidate with a bounded bind/dial and source-IP check, listing failures when none works; skip locally, fail when `CI` is set. Preserve the logging negative control in the engineering log.

Binding a host address does not prove that it can dial itself. Try every
non-loopback, non-unspecified IPv4 candidate until bind, dial and the
source-IP check succeed, allowing at most 200 ms per candidate and its
share of a two-second network budget. Retain the successful listener and
connection for the silent probe, avoiding a second dial or rebind. If none
works, list every attempted address and its failure; skip locally and fail
when `CI` is present. Loopback or an unspecified address would miss the
specific-IP branch the test is meant to exercise.

`TestAProbeOfASpecificBoundIPIsNotLogged` passed without skipping on
darwin/arm64 with Go 1.27.3. The logging negative control in
`ops/engineering-log.md` adds `&& remote.IP.IsLoopback()` to
`fromThisHost`'s matching-IP return: the test then failed because it logged
the bound-IP probe, and passed after restoration. A separate restricted
run with all four binds denied exercised the local-skip and CI-fatal paths.

### B652 round 4 — a hook off the test's goroutine, the waits' bound, a root's directory on Windows (2026-11-09)

- **A hook that the code under test runs on a goroutine of its own, a pool's worker, never ends the case there: it hands its step's failure to the test's goroutine, which fails the case with it once the work the hook ran in has returned; and every wait on that work, and every stop of it, is bounded by a budget of its own, capped before the binary's deadline** (2026-11-09, backlog B652's round 4). **Don't call `t.Fatal`, `t.FailNow`, `t.Skip` or `t.SkipNow` from a hook another goroutine runs, and don't wait on a pool's job, or stop its pool, without a bound or until the binary's deadline.** → History-rules-build-ci-tests.md

On windows-latest (CI run 42560924562) a sync hook that the analysis pool's
worker runs called `t.Fatal` when its rename of the waveform folder failed.
`t.Fatal` ends the goroutine it is called on: the worker's `processJob`
counted the job nowhere, and `waitForPoolSettled`, bounded by
`t.Deadline()`, waited for a count that could not come until the package's
30-minute timeout, so no test after it in the package ran there. Reproduced
on Linux with the rename made to fail: 122.2 s and 120.4 s, to a
`-timeout 120s` panic. A hook now reports its own step's failure
(`hookFaults`, `repairFixture.fault`) and returns, the repair runs to its
end and closes what it holds, and the case fails with that failure once the
pool has settled (`repairFixture.settled`), before any count is asserted:
the same injection fails each case in about half a second, with the hook's
error. A hook on the test's goroutine keeps `t.Fatal`: the work it is in
unwinds with the goroutine, running its deferred steps. Every wait on the
pool gives up at `poolWaitEnd`, two minutes from its start (a repair there
takes milliseconds) or 10 s before the binary's deadline where that is
sooner, so a job that is never counted fails its own case by name, and
every stop of the pool gives up at the same bound (`stopWithin`). A serve
test's waits keep B63's rule, the binary's deadline less a reserve: what
they wait on has no bound a starved host keeps to, where a pool job's here
is milliseconds. `TestAHookWhoseOwnStepFailsEndsItsCase` pins the three on
every platform: a hook's step that fails on the worker, a job that ends its
goroutine as `t.Fatal` does, and a stop while a job the stop does not end
runs. Its negative controls (the failure kept nowhere, or not asked; either
bound removed) are red there and green on every case whose step succeeds,
which is why the check is there: a case whose step succeeds cannot see the
path that hung.

- **A case that renames or deletes a directory a root from `os.OpenRoot` holds open skips on Windows, by `runtime.GOOS` as its first statement, before any setup, naming why and the backlog id of the coverage it leaves: that root's handle there shares no delete, so Windows refuses that rename while the root is open; a `Root.OpenRoot` sub-root shares delete and needs no skip** (2026-11-09, backlog B652's round 4; round 5's `TestAnOpenRootHoldsItsDirectory`, in `internal/atomicwrite`, pins the refusal on Windows). **Don't decide the skip by the rename's error, after the case's setup, or on another goroutine than the test's.** → History-rules-build-ci-tests.md

Go 1.27.3's `os.OpenRoot` on Windows opens the directory with
`syscall.Open`, whose share mode is `FILE_SHARE_READ | FILE_SHARE_WRITE`;
a rename or a deletion of the directory opens it for delete access, which
Windows refuses while a handle without FILE_SHARE_DELETE is open on it
("The process cannot access the file because it is being used by another
process"). A skip decided by that error would also skip wherever the
rename fails for another reason, hiding a regression there; a skip after
the case's setup leaves the root open first; and a skip from the pool's
worker ends that goroutine alone, as `t.Fatal` did. B652's round 4 skips
six of the repair's cases and atomicwrite's root-rename case so
(`whileTheRootIsOpen`), fsutil's root tests being `!windows` already.
Round 5 pins the refusal itself: `TestAnOpenRootHoldsItsDirectory`
(`internal/atomicwrite`, Windows only) opens a root on an empty directory
and requires a rename and a removal of that directory to fail with a
sharing violation while the root is open, the directory to stand after
both, and the rename to go through once the root is closed, so a Go
release whose `os.OpenRoot` shares delete there turns it red. It holds
for a root `os.OpenRoot` opens, as the repair's is (`Root.OpenRoot`'s
sub-roots share delete).
Records: `ops/engineering-log.md`, 2026-11-09, B652 rounds 4 and 5.

- **A Windows test of a rename another process's handle refuses holds the file itself, through a handle it opens with share mode 0 (`holdShareNone`), requires a rename of the held file to answer `ERROR_SHARING_VIOLATION` before anything else (a rename that lands is put back, the handle closed first, and the case fails), lets the hold go from the updater's observer after a refusal it heard (`SetRenameObserverForTest`), or, where the case holds the file throughout, once the operation has returned and before it reads any file, fails the case on a read that fails (`readBytes`), and sleeps the code's waits for real only once it has let go, its deadlines read on a clock those waits move, each sleep overrunning by a millisecond as a host's does (`realHolds`)** (2026-11-15, backlog B898). **Don't hold a file by anything but a handle the test opened, take a case whose hold was never refused for proof, let a hold go on a timer, read a file the case still holds, or take a read that failed for the file's bytes.** `held_windows_test.go`'s `TestARollbackWaitsOutAHandleThatSharesNoDeletion`, `TestARollbackHeldThroughItsWaitMovesNothing`, `TestAPutBackHeldThroughItsWaitSaysWhereBothFilesAre` and `TestAnInstallWaitsForItsCheckedCandidateBeforeItArms` hold to it.

- **…and a Windows test of a read another process's handle refuses holds the file through a handle that asks to write and shares no reading (one that asks for reading and writing and shares nothing, or, to let a rename of the held file land, one that asks only to write and shares writing and deleting), and requires a read beside it to answer `ERROR_SHARING_VIOLATION`, as its premise before anything else or by an assertion of its own: on CI's runner, its process elevated with SeBackupPrivilege enabled, `os.ReadFile` read past a handle that shares nothing and asks only to read** (2026-11-17, backlog B898FU2). Round 1's probe (PR #1501's first run: windows-latest, Windows 10.0.26100, go1.27.3) found that handle, on NTFS and the same file by its volume serial and file index, refusing an open for reading made without `FILE_FLAG_BACKUP_SEMANTICS`, an open for writing and an open for deleting, each with `ERROR_SHARING_VIOLATION`, on a file of `t.TempDir()`'s and on the harvest state file alike; a handle asking for reading and writing refused `os.ReadFile` at its open; and `os.OpenFile`'s read-write handle with `LockFileEx`'s exclusive lock over every byte refused its read with `ERROR_LOCK_VIOLATION`, which `atomicwrite`'s read retry does not ask again on. Go's read-only open sets `FILE_FLAG_BACKUP_SEMANTICS` (go1.27.3 `src/syscall/syscall_windows.go:414-425`), so the read past the hold is consistent with that open let past a hold that only reads by the enabled privilege: an inference, since the probe varied neither the privilege nor the flag alone. B898 PR 3's real-hold case, whose hold asked only to read, failed its premise in every subtest, as the probe's did, and was removed (58927057); it is back with a hold that asks for both. internal/backup's `TestSnapshotRetriesAHandleHeldAcrossRename` and `TestSnapshotRefusesAReservationStillHeldOrCancelled` hold the file for writing alone, sharing writing and deleting, so that a rename of the held file lands (`internal/backup/sharing_windows_test.go` 89-91 and 170-172), and each shows the read refused: the first by a premise, a read of the file it renamed under the hold answering `ERROR_SHARING_VIOLATION` as soon as the rename lands (104-112), the second by its assertion on the snapshot's error and its retry's waits (185-197). **Don't make a read fail with a handle that asks only to read, or take that handle's refusal of a rename, a delete or an open made without `FILE_FLAG_BACKUP_SEMANTICS` for a read's.** `TestTheHarvestHelperReadsPastAHoldOnTheStateFile`, internal/atlasharvest's `TestTheStateFileIsReadPastAHoldThatSharesNothing` and internal/backup's `TestTheLookBeforeThePromptReadsPastAHoldThatSharesNothing` hold to it. A rename's hold (`holdShareNone`, the entry above) still asks only to read: its own premise requires a rename of the held file to answer `ERROR_SHARING_VIOLATION` before the case goes on, a rename that lands put back, and fails the case otherwise (`internal/updater/held_windows_test.go` 94-103), so a hold a runner let a rename past fails its case, never passes it. Records: `ops/engineering-log.md`, 2026-11-17, B898FU2, and 2026-11-18, its correction.

### B1053 — the kernel files in CI's Actions cache (2026-11-28)

- **The `alsa-abi` and `dac-profiles` jobs keep the kernel files they compare (`asound.h`, `quirks.c`) in this repository's Actions cache, under a key made from the pinned tag, read as the scripts read it (`kernel-files-<tag>-asound.h-v1`, `kernel-files-<tag>-quirks.c-v1`), with no `restore-keys`: the check step hands the script the cached copy only on an exact hit (`cache-hit` true) that holds a non-empty regular file, neither it nor its directory a link, and sets the script's save variable only where `cache-hit` is not true and the directory is no link, actions/cache saving nothing over an exact hit; the script copies what it fetched to that path right after the fetch, a copy actions/cache keeps only when the job succeeds, refuses a path that is a link or is there and is no regular file, and prints its could-not-save line whichever step of the save fails; and only curl's exit 0 with a final 200 is a download, one that fails naming its failure, a 429 that outlasts curl's retries as the host's rate limit** (2026-11-28, backlog B1053: all three of main's downloads of them got a 429 on every retry for about four minutes). **Don't add `restore-keys`, take the copy on a hit that is not exact, holds no file or reaches it through a link, set the save variable on an exact hit or through a linked directory, take a download whose final status is not 200, save a copy the override variable named or one whose fetch failed, save over a link or anything but a regular file, let a step of the save fail without its line, skip the check on a rate limit (a skip reads as a pass), expect a run to mend an exact hit's entry (delete it, or move the key's `-v1` on), or keep either file anywhere but that cache: never in the repository, a build, a release archive, a log or the database.**

Every run of `alsa-abi`, on each leg, and of `dac-profiles` fetched a file
from GitHub's raw host at the tag `internal/alsapcm/uapi.go` pins
(`uapiKernel`): the kernel's `include/uapi/sound/asound.h`, once a leg, and
its `sound/usb/quirks.c`. Main's gate on 762e53d6 (run 46050180223,
2026-11-27) failed its first attempt when all three downloads got HTTP 429 on
every retry of curl's for about four minutes, the job's token sent; the rerun
passed. So a rate limit could fail any run, whatever it changed.

The jobs now keep the files:

- A step reads the tag as the scripts read it (`sed` on `uapi.go`), fails on
  an empty one, and makes the key: `kernel-files-<tag>-asound.h-v1`, which
  both `alsa-abi` legs share, or `kernel-files-<tag>-quirks.c-v1`.
- `actions/cache`, at the SHA every job pins, keeps `${{ runner.temp }}/kernel-files`
  under that key alone. With no `restore-keys`, another tag never restores.
- The check step takes the copy (`ALSA_UAPI_HEADER`,
  `DACPROFILE_KERNEL_QUIRKS`) only where `cache-hit` is `true` and the file
  is a non-empty regular file, neither it nor its directory, `kernel-files`,
  a link: `-f` and `-s` follow a link, so an entry holding `asound.h` as a
  link to the runner's installed header, or restored under a linked
  directory, would compare that header under the pinned tag. An exact hit
  without such a file warns, naming the key, and fetches with no save
  variable: the pinned action saves nothing over an exact hit
  (`src/saveImpl.ts`), so a save there could never be kept. The save
  variable (`ALSA_UAPI_HEADER_SAVE`, `DACPROFILE_KERNEL_QUIRKS_SAVE`) is set
  only where `cache-hit` is not `true` and the directory is no link, a
  linked one warning and fetching. The action leaves `cache-hit` unset on a
  miss and sets it `false` when the entry it restored is another key's
  (`src/restoreImpl.ts` at the pin): both save, the fetched file replacing
  what such a restore left. The directory is `${KERNEL_FILE%/*}`, a
  parameter expansion, so no command but the script sees the token.
- The script copies what it fetched to the save path right after the fetch,
  before the comparison, to a temporary file beside the path that it then
  renames. A path that is a link, dangling or not, or that is there and is
  no regular file, is refused before anything is written, the link tested
  on its own (`-L`: a dangling link fails `-e`, and a link to a regular file
  passes `-f`): `mv -f` into a directory moved the temporary file inside it
  with a status of 0, a save that did not happen, and replaced a link or a
  fifo. Each step (`mkdir -p`, `mktemp`, `cp`, `mv -f`) is in one condition,
  `save_tmp` empty first, so whichever fails prints the could-not-save line,
  the temporary file it made is removed and a file already at the path is
  kept; a directory a successful `mkdir -p` made may remain. Outside that
  condition, `set -e` ended the run at a failed `mkdir -p` or `mktemp` with
  no line. A copy the override variable named is never saved, and each new
  variable, empty, is unset. The action's post step runs on `success()`
  alone (`action.yml` at the pin), so a failed comparison, or a later step
  of the job that fails, caches nothing.
- curl's last HTTP status is read with `-w '%{http_code}'`, its assignment
  guarded so that `set -e` cannot end the script first (`code=$(…) || rc=$?`),
  and only an exit of 0 with a final 200 is a download: `-f` fails a status
  of 400 or more alone, and curl exits 0 after a 204 or a 206, which hold no
  whole file. Anything else enters the one classifier: a 429 says it is the
  host's rate limit after curl's retries and no definitions difference, a
  status of `000` or none (a timeout, a connection failure) says there was
  no HTTP status, and any other gives curl's exit status and the HTTP
  status. The partial file is removed and the run fails. The token's
  handling is unchanged: it reaches curl through the private config file
  alone, and the step's lines before the script are shell builtins.

"Never vendored" reads, for both files: never in the repository, a build, a
release archive, a log or the database. The unmodified files sit only in
this repository's Actions cache, keyed by the tag; a log carries each file's
git blob id and sha256 and what the probe and the test read, as before.

Out of scope, and why: vendoring either file (`player.md`'s pinned-and-checked
rule); a second upstream host; a skip on a rate limit, which would read as a
pass. The pinned action never saves over an exact hit (`src/saveImpl.ts` at
the pin: "Cache hit occurred on the primary key …, not saving cache."), so
an entry that holds no file is mended only by deleting it or by moving the
key's `-v1` on, and the step's warning says so. A cache belongs to the ref
that saved it: a PR reads main's and its own, and main only its own, so
main's first run after a merge may fetch again; the two `alsa-abi` legs can
both miss and fetch, and one save makes the entry they share.

The final-200 check, the two link checks, the exact hit with no save
variable, the save's refusal and its one condition came on 2026-11-28,
before the merge, each shown red first and by a negative control.

Record: `ops/engineering-log/2026-11/2026-11-28-b1053--fix-b1053-kernel-file-cache.md`.

### B1181 — the ordinary test start sweeps the BRIDGE_ variables it inherits (2026-12-05)

- **cmd/bridge's ordinary test start (`TestMain`, past its five early dispatches) unsets every variable whose name starts with BRIDGE_ before any fixture is configured (`sweepBridgeEnv`): exactly on Unix, without regard to case on Windows (`hostName`), unknown and empty ones included, every other entry kept, and a name it cannot unset fails the start, named without its value** (2026-12-05, backlog B1181: `config.Load` takes a `BRIDGE_*` override over the YAML it reads, so a shell's `BRIDGE_DATA_DIR` sent `TestAFreeLockLetsRestoreProceedOnAnEphemeralAdminPort`'s restore, given its fixture's `--config`, to a stopped installation's database, which it replaced, answering success). The sweep removes environment entries and nothing more: a value read before it, as package initialization reads `BRIDGE_DLNA_TRACE` into a boolean in `internal/dlna`, is backlog B1191's. A child the suite starts that runs this ordinary start (the data dir holder, the fresh-process prune, a fixture leaf's child) is swept like any start: its `CMDBRIDGE_TEST_` selector, read once m.Run has begun, survives, and a BRIDGE_ value it inherited, a parent test's `t.Setenv` included, does not. Only the five early dispatches (the fingerprint stand-in, run-as-bridge, backup boot, verification fault, stuck check) return before the sweep and keep what they inherit: `installBridgeCopy` sets `CMDBRIDGE_TEST_RUN_AS_BRIDGE=1` with `t.Setenv` in its test, and the copy, which `TestMain` sends down that branch by that key, keeps the `BRIDGE_DATA_DIR` the test set. The installer's tests give `BRIDGE_INSTALL_TEST_SOURCE=1` to `sh` itself, no test process. The three opt-ins a test reads (`BRIDGE_EXPORT_IOS_FIXTURES`, `BRIDGE_WRITE_DSD_GOLDENS`, `BRIDGE_TEST_CASE_INSENSITIVE_DIR`) are held by the sweep (`bridgeOptIns`) and read through `optIn`, which looks up its owner's canonical key during m.Run, so the test cache keys a run on it, a value the test set itself, "" included, before the held one. The config's place stays `isolateConfigEnv`'s. **Don't give a child's selector a BRIDGE_ name, sweep inside an early dispatch, read a BRIDGE_ variable a test did not set but through `optIn`, or answer an opt-in from what the start held without asking its name during m.Run: the test cache then answers a run with the opt-in set from one without it.** `TestRestoreFixtureEnvironment`'s leaves pin the sweep, each its own part: `inherited_data_dir` the database a restore targets, `namespace` every inherited BRIDGE_ entry gone and every other kept, `retired_fingerprint_key` the retired dispatch key, `test_owned_child_override` a test's own value through a run-as-bridge copy; `TestOptInPrecedence` pins `optIn`'s order and `TestIOSBridgeDSDFixturesWithoutProvenance` the export's opt-out; the cache's replay is an external experiment, in the record: `ops/engineering-log/2026-12/2026-12-05-b1181--fix-b1181-restore-fixture-env.md`.

### B1873 and B1874 — the Windows scripts check what they run (2026-12-27)

- **The Windows scripts `setup-`, `update-` and `rotate-cert-` (`deploy/windows`) check the exit code of every program they run, and setup never replaces a saved setting** (2026-12-27, backlog B1873 and B1874): `$ErrorActionPreference = 'Stop'` does not look at that code, and a script read through a pipe goes on after an error, so each keeps its steps in one function called on its last line and ends a failure with the step's name and `exit 1`. **Don't run a program without its check, put a step outside that function or a character beyond ASCII outside a comment, stop the task before the new program is built, or write over a setting the owner saved.** `deploy/windows/scripts_test.go` runs the real scripts and holds them to it.

After a failed `go build`, update started the old program again and gave the
new version as running, and setup went on to "Done". After a failed
`cert rotate`, rotate asked for every device to be paired again. And setup,
run to update an install, wrote its own folder for converted files over the
one the owner had saved.

Why the scripts are shaped as they are, measured with PowerShell 7.7.1 on
Linux, a script run with `-File` and through a pipe
(`pwsh -NoProfile -Command - < script`):

- Through the pipe PowerShell runs a script statement by statement. After an
  error the next statement runs, and `pwsh` ends with 0 if the last one
  worked. `exit 1` in a function ends the script there with 1, both ways, and
  a `trap` in that function brings PowerShell's own errors to the same end.
- A script cut off on its way through the pipe has run every statement that
  arrived. With its steps at the top level, update stopped the bridge and
  never started it again. With one function called last, nothing runs. The
  call has an empty line before and after it: a last block with none after it
  never runs.
- A here-string loses its empty lines through the pipe, so setup puts them in
  itself.
- Where PowerShell reads its input as Windows-1252, a dash beyond ASCII in a
  string left the whole function unread: nothing ran, and the exit code was
  0. In a comment it does no harm.

What setup does with `bridge.yaml`:

- A saved `upscale.variantsDir` stays, also when `BRIDGE_VARIANTS` names
  another folder. Where none is saved, one is written on a fresh install or
  when that variable is set. The key is looked for among the direct settings
  of the top-level `upscale` block alone, and written at the indentation of
  the block's first setting. A block written on one line with settings in it
  is left as it is, and the script says so.
- A changed text goes to a file beside the config first. Only once the program
  just built loads it (`serve --validate-config`) is the same text written to
  the config's own path, which follows a link; a file moved into its place
  would cut the link.

A failed `cert rotate` can have stopped before, between or after its two
renames, so rotate says neither that the fingerprint changed nor that it did
not, and asks the owner to compare it.

Rejected: `$PSNativeCommandUseErrorActionPreference`, PowerShell's own look at
an exit code. It names the program and not the step ("Program "sh" ended with
non-zero exit code: 3"), and `init`, the settings check, `cert rotate` and
`cert info` are all `bridge.exe`. The scripts also ask for no more than
PowerShell 7, and its first releases do not have it.

Record: `ops/engineering-log/2026-12/2026-12-27-b1873--fix-b1873-windows-scripts.md`.

## B514 — deterministic medium evidence and controls (2026-10-23)

Mount tables, device identities and statfs sequences are explicit fixtures.
Repeated A,B,A and a third-read agreement exercise different outcomes:
inconclusive after the retry bound, and accepted at the last permitted read.
No new test reads the host's proc/sys. A Linux-only adapter assertion is
cross-compiled and vetted on macOS, not claimed to have executed there.
The mode-0 permission fixture skips Windows and root; the ENOENT case remains
runnable on both. Windows returns -1 from os.Geteuid and ignores Mkdir's
POSIX mode bits, so root's skip alone is insufficient. Round 2 audited every
round-1 test addition: only this fixture needed that guard; the engine's
new test already skips Windows because its probe refuses before the medium
check. Its negative control removes only the Windows guard (and unused
runtime import), predicting failures of the two permission assertions on
Windows; cross-compilation on macOS is not evidence of those assertions
running. The nested read-only-overlay and btrfs-device regressions run on
macOS with fixtures, failing before their fixes and passing afterward.
The requested uncommitted tree is preserved using exact file snapshots for
negative controls, never git restore or stash. Each patch applies alone to
the final tree and each predicted failing assertion is named in the scratch
manifest. Compile failures do not count as successful negative controls.
Round 3's TestMediumFollowsASymlinkedUpper uses a real symlink with fixture
mount IDs for ext4 and the target filesystem, and stubbed statfs/mountinfo.
It covers XFS evidence, nested overlay traversal and FUSE classification on
macOS without a real cross-filesystem mount or host proc/sys reads. The old
no-follow behavior fails all three subtests; the following upper reader
passes them. The test calls `mediumOn`, the function Linux's
`platformMedium` calls, so a change to the reader `mediumOn` runs with fails
it (an edit that made `platformMedium` call `mediumFrom` with another reader
would not: keep the one call).
Its check that `mountIDOf` still names the link's mount goes through the
stubbed platform reader, so it shows that the Go wrapper resolves nothing,
not that statx keeps its no-follow flag.
Windows skips only this test's privileged symlink creation.


## B500 — third-party licences in release archives (2026-10-24)

**Every release archive and Docker image carries freshly generated third-party licences from the union of the release builds; missing licences fail the release. Never replace build-derived discovery with the go.mod list or skip the before-hook. Require a licence at each effective module root; include compiled-package ancestry and the pinned Go toolchain notices. Unknown notice suffixes fail; never synthesize module grants. Omit unneeded Tailscale webclient and debugeventbus assets with the release tags in .goreleaser.yaml; keep all builds, deploys and CI tests/vet in step through the repository-wide reviewed-site census in check-build-tags, over every operational file and every non-record Markdown file the walk reaches (records: engineering-log.md, History-*, plan-* and release-notes-* by basename, and every file under ops/engineering-log/). Scan all fence labels except text, plain, plaintext, txt, output, log, diff, patch, json, jsonc, yaml, yml, toml, ini, xml, html, css, sql, go, golang, swift and mermaid; recognize blockquote/list containers and end fences when their containers end, reject backtick openers with backticks in their info, and strip console/session/terminal prompts before comments. The census is the union of build/install/run/test/vet followed after optional flags by a package pattern regardless of executable spelling, unless the verb is in command position (line start; after ;, &, |, ( or !, a VAR=value assignment, or if, then, else, elif, do, while, until, sudo, exec, command, env, time, nohup, nice), where it is the command itself (coreutils install, the shell's test); the executable rule (a case-insensitive Go path or variable before a verb even without a package; includes go.exe, go1.27.3 and gotip); and the tool list (gotestsum, staticcheck and golangci-lint wherever named, its GitHub action included; dlv debug/test/exec after any flags). Match with quotes, backticks, commas and brackets as separators only on the matching copy. Keep original logical lines and multiplicities; review ambiguous matches. Static analysis cannot see a verb computed at run time, a package argument and a verb on different unjoined lines, or a tool not on the list that drives go. Discover with those same tags; refuse YAML null, boolean and numeric tag spellings. Refuse linked web packages and every non-main-module embed outside the exact module@version/package/file allowlist; exercise the real six-target graph in tests. The supplement registry is empty. Docker generates notices with the full go.mod patch toolchain and copies them into its final stage. Pin embedded-asset supplements to exact module versions and re-audit on upgrades or replacements. Discovery refuses vendor trees, a non-default GOFLAGS or workspace, and non-default architecture feature levels.**

`go run ./scripts/third-party-licenses` reads the explicit matrix in
`.goreleaser.yaml`, then runs `go list -mod=readonly -deps -json -tags=<release-tags> ./cmd/bridge`
for each GOOS/GOARCH with CGO disabled, as the release build does. The Go
executable belongs to the running toolchain. Test-only and unused modules
are excluded; modules used on only one platform still enter the union.
The small stdlib configuration reader accepts the current builds stanza
only and refuses unfamiliar settings, exclusions, flags and YAML forms.
Tags must be a block list of unique literal Go tag names; templates, aliases,
flow/scalar forms, blank lists and duplicate keys or values refuse. YAML null
and boolean spellings (1.1 and 1.2, case-insensitively) refuse too; a tag
must start with a letter or underscore, excluding all numeric spellings. Extend
discovery and its tests together before changing that stanza.
Discovery refuses a vendor/ directory at the module root: GoReleaser would
automatically build its sources while -mod=readonly discovers the cache.
Discovery refuses a non-default GOFLAGS or workspace. It reads inherited
`go env GOFLAGS GOWORK GOAMD64 GOARM64`, including persisted `go env -w`
settings, and also refuses non-default architecture feature levels. It
preserves that checked environment for discovery so GoReleaser inherits
the same build settings. Empty values and the defaults (GOWORK=off,
GOAMD64=v1, GOARM64=v8.0) are accepted.

Every entry identifies the original module path/version and its replacement
path/version (without a trailing space for an unversioned local replacement),
but reads files from the replacement's directory. For every compiled package,
collect files from its directory and every ancestor through the module root;
deduplicate by module-relative path and label each file with that path. Never
walk unlinked subtrees. Include full bytes of LICENSE*, LICENCE*, COPYING*,
COPYRIGHT*, NOTICE*, PATENTS* and UNLICENSE* (case-insensitive). Require a
licence-class file at the effective module root; a copied package's nested
licence is additional coverage, never a grant for the rest of the module.
Accept extensionless names, text extensions (.txt, .md, .rst, .markdown,
.html, .htm) and the explicit licence-name suffix allow-list. This includes
.LESSER and .Apache-2.0: these identify licence variants, not source code.
Match the whole dotted suffix so Apache-2.0 is not mistaken for extension .0.
Skip known source extensions such as license_test.go; fail on every other
suffix, naming the file even when another valid licence is present. Extend
the allow-list deliberately. NOTICE or PATENTS alone is not a licence.
Empty files and read failures are errors too.

GoReleaser's builds.tags is authoritative. It sets `ts_omit_webclient` and
`ts_omit_debugeventbus`.
The Makefile GO_TAGS value, Dockerfile build flags, all three deploy scripts,
and every CI test/vet invocation mirror that list. check-build-tags uses the
same fail-closed reader. It scans operational files across the repository
(shell, PowerShell, Python, batch, workflow YAML, Makefiles, Dockerfiles and
extensionless scripts). Markdown scope is every .md file the walk reaches.
Records are excluded by basename wherever they live: engineering-log.md,
History-*, plan-* and release-notes-*; and so is every file under ops/engineering-log/, the
engineering log's entries, by its path (B888, 2026-11-18).
Generated output trees (.git, bin, dist, vendor, node_modules, underscore-prefixed
directories) and nested checkouts are excluded, as before.

Markdown prose stays outside the census. All fences are scanned, including
unknown and unlabelled ones, except these explicit non-executable labels:
text, plain, plaintext, txt, output, log, diff, patch, json, jsonc, yaml, yml,
toml, ini, xml, html, css, sql, go, golang, swift, mermaid. These labels identify
data, output, markup or source examples rather than build commands; Python,
Dockerfile and Make are executable and deliberately absent from the skip list.
The first whitespace-delimited info word is the label, case-insensitively;
an unfamiliar attribute-bearing spelling is scanned. Before fence detection,
strip leading blockquotes and list markers (-, *, +, or 1–9 digits followed by
. or ) and whitespace), repeatedly for nested containers. A backtick opener
with a backtick in its info string is inline code, not a fence (CommonMark
0.31 section 4.5). Closers must have the opener's marker, at least its length,
and no info string. An unterminated fence ends with its container: a
blockquote fence ends on the first line without its quote prefix (including
a blank line); a list-item fence ends on the first non-blank line indented
less than the item's content. Nested containers end independently. Without
a container ending, an unterminated fence runs to EOF. In labels containing
console, session or terminal, strip a leading $, #, % or > prompt and keep the
command before removing full-line # comments: # there is a root prompt.

Join shell/Docker and PowerShell continuations. Match on a copy where quotes,
backticks, commas and brackets are separators. The census is the union of:

- The verb-with-package rule: build, install, run, test or vet followed, after
  optional flags, by a package pattern, whatever precedes the verb. Patterns
  are `.`, paths beginning `./` or `.\`, `all`, `std`, patterns ending `/...`,
  and this module's import path or a path below it. Flag values can span
  normalized tokens, including quoted paths and argv punctuation. This catches
  nested expansions, workflow templates and Python argv with a variable or
  shutil.which call for the executable without parsing those expressions. A
  verb in command position is the command itself and no site: at the start
  of a line, after ;, &, |, ( or !, after a VAR=value assignment, or after
  if, then, else, elif, do, while, until, sudo, exec, command, env, time,
  nohup or nice, it is the coreutils install or the shell's test
  (`sudo install -m 0755 ./bridge /usr/local/bin`, `if test -f ./deploy.env`),
  never an argument of a Go executable (round 8's review).
- The executable rule: a possible Go executable or variable expansion before
  a verb, with optional global flags, even without a package argument. It is
  case-insensitive and accepts go, go.exe, version wrappers such as go1.27.3,
  and gotip, paths and variable suffixes (go${EXE}, go$(EXE)). Its expansion
  grammar covers $X, ${X…}, $(X), $env:X and %X%; it does not parse arbitrary
  nested expressions. The verb-with-package branch covers those expressions
  when the verb and package are visible together.
- The tool list: gotestsum, staticcheck and golangci-lint wherever named
  (golangci/golangci-lint-action, which runs golangci-lint with its govet
  analyzers, included), and dlv with debug, test or exec after any flags
  (dlv --headless debug), including paths and .exe spellings,
  case-insensitively.

Keep the original logical line (whitespace collapsed) for the explicit
reviewedBuildSites comparison, including multiplicities. Ambiguity is a site
requiring review: $(MAKE) vet/test call tagged Make targets; a firewall
command's description, two Docker builds and migration text are reviewed
non-Go matches. New files and additional recognized commands fail until
reviewed. The same union applies to every operational file and every
non-record Markdown file described above.

The static census is not a shell, Python, PowerShell or Make interpreter.
It cannot see a verb computed at run time, a package argument and a verb on
different unjoined lines (unless the executable rule independently finds the
verb), or a tool not on the list that drives go. Commands sourced from
external/generated files outside the scope also need manual review. Extend
discovery with regression cases before adopting a new build form. Go source,
Markdown prose and unfenced Markdown (including indented code blocks) remain
outside this operational census. The untagged Go exceptions remain the notice
generator, temp-directory helper and two printed test instructions.
TestRealTreeBuildSiteCensus prints every in-scope Markdown file, even one with
zero sites, and every discovered site, then requires exact agreement with the
reviewed census. Round 8 has 42 sites and 51 Markdown files (six with sites),
adding three reviewed non-Go sites to round 7's 39; no newly discovered bridge
command needed tags.

The shard script's TEST_FLAGS (one line per suite) are pinned, so they cannot override the explicit
tags. Make's override assignment
prevents command-line or environment drift. make build and build-all run the
check, as does check-go-version, already part of gate.yml. That gate was chosen
to keep docs-check Python-only and to reuse the release-config gate; that job
now installs the pinned Go toolchain for the shared reader.
Make's test, test-fast, vet and run also use GO_TAGS. The notice generator passes
the parsed tags to every target's go list, including fixture builds.

The bridge uses neither Tailscale's web UI nor its event-bus debugger HTTP
surface. The prebuilt UI strips notices from several bundled npm components;
an incomplete offline reconstruction is not a release notice. Omit these
features instead. The six tagged dependency graphs include neither
web-client-prebuilt nor client/web, and no debugger HTMX/CSS/templates.
The two former supplements were removed; tailscale.com itself stays linked
and retains its module notices. Protobuf edition defaults and Tailscale's
first-party metadata, DNS data and resolvconf workaround are the only reviewed
third-party embeds: seven files, keyed by module@version and import path in
reviewedEmbeds. Every target's go list decodes ImportPath and EmbedFiles.
An unknown package, changed module version, any replacement, or a changed
nonempty file set fails before notices are emitted. Main-module and standard
library embeds are outside this dependency census. client/web and the
web-client-prebuilt module/packages are explicitly forbidden even without
embeds. TestRealReleaseGraphEmbeds runs discovery on the real six-target graph,
without an opt-in or fixture substitute, in the default discovery environment
the fixture graph has too (defaultDiscoveryEnv: GOENV off and the defaults
checkEnvironment takes): a developer's GOFLAGS=-mod=readonly, in the shell or
written with go env -w, is a refusal TestDiscoveryEnvironment pins, not a fact
about the graph (B563).

The registry in main.go remains, currently empty, exercised with fixture
components. It pins each supplement to an exact module path and version;
upgrades, local replacements and changed replacement identities/versions
require review when entries exist. Today there are no real supplements.
The separate reviewedEmbeds allowlist is the fail-closed gate for new assets;
a future embedded third-party asset must either be omitted or receive a full
notice review, an explicit embed allowlist entry and any needed supplement. Audit go-list EmbedFiles across all six targets after
upgrades, including compressed JS/CSS and fonts; a module-root licence does
not automatically cover third-party code bundled as assets.

Reproduce only the PATENTS a module or its replacement actually ships; never
supply a missing grant from another source. In particular, x/oauth2 has no
PATENTS. Emit one separate "Go standard library and runtime (go1.x.y)" section
with the release toolchain's GOROOT/LICENSE and GOROOT/PATENTS when present.
Homebrew's Go keeps GOROOT in its keg's libexec and moves LICENSE to the
keg's root, so a notice GOROOT lacks is read there, only from a keg whose
INSTALL_RECEIPT.json is homebrew/core's install of this very Go version
(homebrewKeg), never from a LICENSE that merely sits beside a GOROOT; GOROOT's
own files come first, so an official toolchain's section is unchanged
(B563; TestAHomebrewKegsToolchainLicence lays a keg out on any host).
A missing or empty Go LICENSE fails generation. The section covers the
standard library, runtime and toolchain-vendored code; the module counts
exclude it. Require the running toolchain to match go.mod's go directive,
which release CI's setup-go uses, and label the section with that version.
Module and filename order is sorted, without dates or cache paths.

The before-hook runs after `go mod tidy`, writes the ignored root file
`THIRD_PARTY_LICENSES.md`, and every archive includes it. Weekly dependency
bumps therefore refresh module notices automatically on the next release.
Modules with reviewed embeds instead fail on a version bump until the new
embedded files and their coverage are reviewed and reviewedEmbeds is updated.
The empty supplement registry alone would not detect a newly linked bundle. The generated aggregate stays
untracked; any future supplementary source notices must be checked in. Do not seed dist/
from the hook: GoReleaser requires it empty at that stage. The release
playbook verifies every snapshot archive's notice bytes before removing dist/.

Tests build a local fixture graph through the actual go-list entry point,
including target-specific imports, unused and test-only requirements,
replacements, missing licences, mixed-case filenames, multiple licence
files, nested ancestry and deduplication, COPYRIGHT, LICENCE, rejected source
files, module-owned PATENTS, UNLICENSE, Go toolchain notices and deterministic
ordering. Environment tests cover inherited flags, explicit and automatically
found workspaces, persisted settings and architecture levels. The wiring test
pins the before-hook and the archive file entry. Round-3 fixtures also pin
nested-only root refusal (including replacements), COPYING.LESSER beside
COPYING, HTML and unknown suffix handling, supplementary PATENTS/UNLICENSE,
vendor refusal, embedded notice content and version/replacement rejection.

The Docker builder runs the generator after COPY of the source, on its native
build platform, before the target-specific binary build. Its final stage copies
/src/THIRD_PARTY_LICENSES.md to
/usr/share/doc/1-bit-bridge/THIRD_PARTY_LICENSES.md. Docker's GO_VERSION pins
the complete go.mod version (1.27.3), since the generator requires equality
with runtime.Version(), not merely a compatible major.minor. check-go-version
compares full versions, and check-build-tags requires the generator, final-stage
COPY and full toolchain pin. Release validation compares the image's notice
bytes with a fresh generation, for both published image architectures.


## B653 PR 1 round 8: resolved fixtures and joined verification callers (2026-11-10)

`VerifySnapshot` resolves directories before calling snapshot-path hooks.
Fixtures resolve directories through `fsutil.ResolveLinks` before deriving
hook paths. This fixes the measured macOS `/var` alias. The stopped-write,
staging/rename/sync, veto and late-removal fixtures had compared the resolved
hook argument with the raw temporary directory; the hook never parked or
injected its failure. An unbounded wait for that park could time out the
whole test binary.

An outer verification result precedes its worker's release of the slot and
folder lock. A claim also answers before its hold has finished releasing.
The dead-capture and claimed-snapshot prune cases must drain those holds
before asking a prune to run, and assert that the prune was not skipped.
Skipping for a busy folder is valid production behavior, not a prune error.

For cleanup, release all stalls and cancel, join each outer caller through
a completion channel, then await retained holds before restoring seams or
closing fixtures. Apply this to `VerifySnapshot`, `FinishCapture`, console
jobs and tickers alike. Register this cleanup after the seams it protects:
LIFO runs it first. `ActiveHoldsForTest` counts even a cancellation handoff
with no verification slot or overrun mark; a zero count alone is not a
caller join. `backuptest.AwaitIdle` must follow that join.

Admission hooks receive `*hold`, live in atomic pointers and return unless
the hold is their test's. The admission test observes a failed `TryLock`
through `onAbandonBlocked`, proving contention without matching runtime
stack strings. The production path still acquires the same mutex and runs
no filesystem operation inside admission.

The post-answer release window is pinned by
`TestAnAnsweredVerificationOrClaimCanStillHoldTheFolder`. Keep fixture
creation outside shortened verification deadlines. Tests aimed at a write
stall use `SetStepBoundForTest` for that snapshot and the named steps,
leaving the real check its normal deadline.

## B653 PR 1 round 9: handoff paths, cancellation cleanup and slow-step bounds (2026-11-10)

`SetVerifyHandoffForTest` is the exception to resolved snapshot-path hooks:
its hooks keep the caller's `dir` as passed, because outer expiry may precede
the worker's resolution. The console test passes its once-resolved
`capture.Dir` into the caller and compares that one form in every hook.

Do not pair joined-caller cleanup with a deferred cancel, which runs before
cleanup releases the stalls: put cancellation in the release callback, or
register `t.Cleanup(cancel)` before the joining cleanup. The release callback
releases stalls before cancelling, then the cleanup joins callers and drains
retained holds before restoring seams.

The slow-step case parks until another caller is demonstrably waiting, then
polls `StuckCheckHere` for at least 1.2 s inside an explicit 3 s bound on the
resolved snapshot's veto step. A threshold below that duration must fail the
test.

On Windows, `fsutil.ResolveLinks` uses `GetFinalPathNameByHandle`, with
`EvalSymlinks` as fallback (`internal/fsutil/resolve_windows.go`); no Windows
execution of these fixtures has been verified yet. A fresh INCOMPLETE
publication keeps its `WriteRecorded` expectation on Windows:
`SyncParentDir` returns nil. The `SyncsParentDir` branch in the sibling
recheck test concerns an existing VERIFIED record, not this fresh
publication. These are code-inspection findings, not Windows runtime results.

## B653 PR 1 round 10: production errors and release before cancellation (2026-11-10)

The testing package cancels `t.Context()` before any cleanup runs. A child
of that context therefore cannot enforce release-before-cancel ordering
through cleanup registration. Derive a held caller's context from
`context.Background()` and register `t.Cleanup(cancel)` before
`joinBackupCallers`, whose release callback releases stalls before cancelling.
`TestAStopWithABlockedSyncReturnsWithinItsBound` now follows that rule;
round 9 changed five registrations, but only the four already derived from
`context.Background()` gained the intended failure-path ordering then.
No new cleanup meta-test is required: inspect the parent and registration
order, including the release callback, directly.

The outer-expiration row of
`TestTheTickerSilencesOnlyCancellationWithoutAnotherFailure` takes
`VerifyExpiryErrorForTest(context.Canceled)`, which calls the same
`verifyExpiryError` constructor as production's expiry branch. A hand-built
wrapper cannot pin changes to production's error shape. Its negative control
adds a non-cancellation cause to the shared constructor: the empty-output
assertion must fail. Reverting the extraction alone changes no behavior.

`TestTheTickerReportsAPanickedCheckAtShutdown` drives a real check panic,
with cancellation through `SetAfterCheckForTest` before publication and,
separately, after the worker answer. Both require database and files
INCOMPLETE: aborted on stderr, with no stdout. The no-error table in
`TestTheTickerSilencesOnlyCancelledRecordsAtShutdown` checks both states,
absent and additional reasons, deadlines and aborts, and cancellation alone.
Round 10's controls restored the shared error's bare cancellation and the
old database-only no-error silence separately. The orchestrator ran those
controls and the expiry-constructor control: each turned red, including
the files-only cancellation rows under the database-only control. The full
race runs and prune tests ×30 passed, recorded in `ops/engineering-log.md`.

The wait added in `bc5b95a8` to
`TestAClaimedSnapshotIsKeptFromThePrune` drains the first prune's hold:
`PruneContext` sends its answer before its deferred `h.release` finishes.
The earlier `awaitClean` already drains the claim's folder-lock hold, and
`claimed.Release()` synchronously releases ownership. Round 11 corrects the
second wait's comment; no new behavioral test is needed for that text.

Round 11 removes the shared error join and tests the ticker's verdict-aware
error branch directly. The before-publication panic case requires exactly
`context.Canceled`, so restoring only the join fails even with the ticker
fixed. Restoring only the old ticker error silence fails the aborted,
deadline and FAILED found-verdict rows in
`TestTheTickerReportsFoundVerdictsBesideCancellation`. The record table
adds database PENDING or UNVERIFIED (no-baseline, unknown-record,
other-snapshot) beside cancelled files, and files PENDING or UNVERIFIED
beside a cancelled database. Loosen the database and files restrictions in
`CancelledOnly` independently: each side's rows must fail their stderr
assertions. These round-11 controls and execution remain the orchestrator's
handoff, not measured results from the edit-only worker.

Round 9's handoff exception, deferred-cancel guidance, slow-step bound and
Windows publication notes belong under round 9, not round 8. Their placement
and the round tags in the two rules files are text checks, not behavioral
negative controls. Round 10 has its own rule and History entries, with the
supporting record in `ops/engineering-log.md`.

## B653 PR 1 round 12: backup fixture teardown

Verification answers before its deferred hold release. The CLI fixtures in
backup_verify_test.go and the doctor's command-hint fixture now register
a hold drain immediately after creating the install, before any ticker
cleanup is registered: reverse cleanup order joins the ticker, drains
holds, then removes the temporary install. The legacy verification subtest
drains before the next subtest takes the same lock. The startup recheck
test waits boundedly for its actual prune message on stdout before
cancelling; observing the earlier verdict on stderr and sleeping 200 ms
cannot establish that the prune message was written.

## B849: a verification's answer is not its let-go (2026-11-11)

- **A verification answers before its worker lets go of what it holds (`verifyAndThen`), so a test step that needs the backups folder's lock, this process's slot or the ownership free once a verification has answered (a prune that must run, a lock tried as another process) waits for that worker's end, which `SetOnVerifyEndForTest`'s hook hears last, set just before that verification begins (a worker runs the hook that stood as its verification began, so no earlier worker, which a drain of the holds may have passed before its last step, runs it), never for the answer; a test that relies on that wait holds the worker's unlock from the answer until it waits (`unlockHold`, over `SetOnLockReleaseForTest`), and asks the lock where the end is heard** (2026-11-11, backlog B849 and its second round). **Don't take a verification's answer, or a drain of the holds, for its worker's end, or a prune's nil error for its run: a prune that meets the lock answers `Skipped` with no error and keeps every snapshot, so a test that reads what a prune kept asserts `!Skipped` (backlog B851).**

CI's `test (windows-latest)` failed `TestAnAbandonedCheckKeepsItsHoldsUntilItsCheckerEnds` on both attempts of run 42958279106 (PR #1448's head), each time on one assertion alone: its last prune was "Skipped:true SkippedFor:another verification or prune of these snapshots holds their lock", which is `ErrBackupsBusy`. The brief suspected the abandoned check: that its checker's end, which the test waits for, comes before its holds are let go. It does not. The test waits for that check through `awaitVerificationEnd`, whose `awaitClean` waits for `ActiveHoldsForTest` to reach zero. The worker's `hold.drop` decrements that count last (hold.go:320), once the lock's let-go has ended (hold.go:277, in `hold.release`, or, where that let-go overran `releaseBound`, in `drop`'s own wait for it) and after the slot (verify_lock.go:274-277). A hold given up keeps its mark until that drop, so a prune behind it answers `ErrCheckStillRunning` (backup.go:1041), never `ErrBackupsBusy`.

The holder the prune met was the verification of `older` that the test had just run as another process (line 180 at 6ac2f3e0). Its worker hands over its answer (finish.go:318 at 6ac2f3e0) before its deferred `h.release` (finish.go:308) lets the kernel lock go. A prune tries the lock once (backup.go:1102), and finds it held by an open with no marker beside it, which is `ErrBackupsBusy`. Answering first and letting go after is production's design: verifyAndThen's doc says the worker answers as soon as it can, and only then lets go. Round 8 recorded it ("An outer verification result precedes its worker's release of the slot and folder lock"), pinned it with `TestAnAnsweredVerificationOrClaimCanStillHoldTheFolder`, and drained the two prune cases it found; this test's last prune was a third, left as it was. Production never prunes on a verification's answer: every snapshot's prune runs under the verification's own hold (`Finish`'s `after`), and a later verification in the process queues on the slot, which is let go after the lock, or, where the lock's let-go overran `releaseBound`, while the hold's mark, standing until that let-go ends, refuses it (`ErrCheckStillRunning`).

Why Windows: there `fsutil.SyncsParentDir` is false, so `older`'s recheck records nothing (finish.go:574-588 at 6ac2f3e0). Its worker goes from the check's verdict to its answer with no write between, and its release first waits for the check's goroutine to end (finish.go:551, hold.go:255). That goroutine runs on an OS thread put in background mode (priority_windows.go:20) and has still to close `finished` (finish.go:795). This is the likely reason, not one measured on Windows.

Shown on the original test body in a disposable copy: a one-second delay at the unlock of the verification made as another process failed the test 3 of 3 in CI's words, and the same delay at the abandoned check's own unlock left it green 3 of 3. The fix is the test's. `unlockHold` holds that worker's unlock from its answer on (`SetOnLockReleaseForTest`, armed for the next unlock of the folder's lock) and requires the hold, which shows the window standing open: the verification has answered and its worker holds the lock. It then lets the unlock go and waits for the worker's end through `SetOnVerifyEndForTest`, a new seam that the worker runs last, after `h.drop`, and that is nil in production. That hook asks the folder's lock as another process, and the test requires it free there, where the end happens.

With the hold and the test's old wait (none), the test was red 20 of 20 under `-race` at 5cd2fdb4; with the wait, green 20 of 20. The controls:

- The wait removed: red 10 of 10, in CI's words.
- The end hook run before the release: red 10 of 10, by the lock asked at the end. The prune itself passed in all ten, so the check at the end is what catches it.
- The arm holding nothing: red 2 of 2, at the hold's 30 s bound.
- The end hook removed: red 2 of 2, at the wait's bound.

Rejected:

- Letting go before answering. A worker whose check was given up would then answer only once that check ended (`waitTracked` waits, unbounded, for the steps it gave up), against the bound its caller is answered within.
- `awaitClean`, a poll that every hold in the process must satisfy.
- Moving the prune before the verification made as another process, which hides the window instead of waiting for the worker's end.

Round 2 (the review of round 1). A worker drops its hold, which is all `awaitClean` and `ActiveHoldsForTest` count, before its last step, the end hook. Round 1's worker read the hook in that step, so the worker of an earlier verification of `older` (the test's own `verifiedSnapshot`), past the drain but not yet at that step, could run a hook the test set later for the verification it meant, and the wait could pass on that end. The worker now runs the hook that stood as its verification began (`verifyAndThen` reads it first), and the test sets the hook when it arms, just before the verification it waits for. `TestAVerificationBegunBeforeItsEndHookNeverRunsIt` parks a worker at its last step (`SetAroundVerifyEndForTest`, nil in production), where `ActiveHoldsForTest` is already 0, sets the hook, lets the worker go on and requires that it ran none, then that a verification begun once the hook is set runs it: red 10 of 10 on the hook read at the end (41cc6d50), green with the fix; its control, the hook read at the end again, red 10 of 10. Rejected: an identity handed to the hook (the caller's context), which every call site of the seam would have to carry, for no case the read at the start does not cover. The same round qualified the order of the let-go: where the lock's let-go overruns `releaseBound`, `hold.release` returns with it still under way and the slot goes before it ends; the hold's mark stands until then (`keepMarkUntil`), and `drop`, with the end hook after it, waits for it.

## B886, B887 and B890: the CI timing flakes wait on seams (2026-11-13)

- **…and a request whose wait can find its writer's reply and its own context's end ready together is tested one arm at a time: a one-shot `armPick` (`nativeSeams.arm`), set just before that request, forces its wait alone, each arm asserting the outcome it makes, and the select's own pick (`armAny`) asserting whichever it took; what an arm leaves running (the Locate a Resume answered through its context did not wait for) is awaited on the package's watchdog** (2026-11-13, backlog B887, and B886's second round). `TestNativeResumeCancelsLocate` cancelled a Resume while its reopen's Locate ran, then waited on the sink's `Done` with no bound, the sink's release only in its cleanup. The Resume's wait (`await`) then finds the writer's reply and the context's end ready together. Through the context the Resume revokes the sink (`abandoned`, `revokeFound`), which the round that wrote the test meant ("cancelling an in-flight activation still revokes it so the abandoned caller cannot authorize sound later": `ops/History-rules-player.md`, the native engine hand-off's review round 2), and the sink's writer ends. Through the reply, the held refusal of a paused sink's reopen, nothing revokes the sink: it stays paused and alive, and the wait ran to the package's timeout. At main, with only an `armPick` set to `armReply`, `go test -race -run '^TestNativeResumeCancelsLocate$' -count=1 -timeout 2m ./internal/alsapcm` panicked "test timed out after 2m0s" at that wait. Each arm is now a case of its own: through the context the sink is revoked (`revoked`, read under the sink's lock) and ends with no release from the test; through the reply it is paused and released, its writer alive, until the test's `BeginRelease(Immediate)`; and `armAny`, the select's own pick, asserts whichever of the two it took. The pick is set just before the Resume, since Activate's wait, on a context that never ends, waits on nil channels under `armContext`. Every wait is under the package's watchdog, and a cleanup registered after the sink's own cancels, lets the Locate go and joins the Resume before the sink is released. The control, the reply arm with its release removed, is red 3 of 3, "waited 5s for the sink's end" (`-watchdog 5s`). Which outcome a cancelled Resume should have is the product's question, left open. In B886's second round: through its context a Resume answers from `abandoned` without waiting for its writer, so the Locate it cancelled ends whenever the writer next runs, after the answer as often as not; the test gave it one second from the answer and called a later end "resume context did not cancel locator" (`armContext`, and `armAny` when the select took the context). It now awaits the Locate's end on the package's watchdog (`-watchdog`, a minute), which fails naming what it waited for. At round 1's head, with the test's Locate made to end 1.5 s after the cancel (a writer scheduled late), the context arm failed so 3 of 3, and `armAny` 3 of 3, the select having taken the context each time; the fix passes that forcing 3 of 3. **Don't wait for an outcome one arm alone makes, set the pick before an earlier request's wait, wait on a sink's `Done` with no bound, or time what an arm leaves running with a timer a writer scheduled late outlasts.** `TestNativeResumeCancelsLocate` holds to it.

- **…and a test that waits for a step under the backups folder's lock to be given up gives it up at its gate once the step has reached the park the test waits for (`SetStepGateForTest`), never by a bound counted from its admission (`SetStepBoundForTest`), which a slow host can pass before the step reaches that park; and a check that must answer past a short deadline is parked by its own snapshot's path (`parkCheckOf`, over `SetOnCheckEntryForTest`), never as the first check that comes, until its grace has begun, then let go, its answer awaited, and only then its grace ended (`SetCheckGraceForTest`), every other step that deadline bounds held at its gate** (2026-11-13, backlog B886 and B890, and B886's second round). `TestARecheckThatDidNotEndLeavesTheVetoItMade/past_its_deadline` slept 400 ms at the database's open behind a 150 ms deadline, on the check's thread, which runs at the lowest priority (`PRIO_DARWIN_BG` on macOS), and `runCheck` gives a check whose context has ended half of `StopWriteBound` more before it gives it up: on macOS's CI it gave it up, and the case failed at "the recheck was given up". At main, with `parkCheck` in the sleep's place, it failed there 3 of 3. The check is now parked before it reads anything until its deadline has passed and its grace has begun, then let go, and answers INCOMPLETE (deadline) within a grace the test ends at its end; the record's read, the veto, the write, its INCOMPLETE and the read-back are held at their gates, never fired, so the deadline decides the check's verdict alone, whatever the host's pace. The control, the grace fired at once and the check parked until the verification answers, is red 3 of 3 at "the recheck was given up". `TestTheConsoleReportsCancellationAndEveryWriteHandoff`'s two worker modes bounded the write and the read-back 300 ms from their admission, and the mode's stall is the manifest's sync after the rename (`publishVerdict`); the write's staging fsyncs before its rename, which asks its give-up, so a write given up in its staging renamed nothing and the case never reached its stall ("verification never reached its stall"). At main, with the write parked at its staging, it failed so 3 of 3. The write is now given up at its gate once it has stalled, and the read-back once its hook says it has begun; the control, the write's gate fired while it was parked in its staging and the staging let go after, is red 3 of 3 at the same line. A gate ignores its step's bound and its caller's stop, the seam's restore fires every gate, and a test fires them all (`FireAll`) before it joins its callers. `SetStepBoundForTest`'s five other callers keep their durations. In B886's second round: `parkCheck`'s hook takes no path and parks the first check it sees, whatever its snapshot, so a stray check of another snapshot would take the park and leave the recheck's own check unparked. `SetOnCheckEntryForTest` (nil in production) runs on every check's thread once its priority is lowered, before it reads anything, given the snapshot's resolved path, and `parkCheckOf` parks the first check of one snapshot there and lets every other go by. The case parks its own snapshot's check with it, and first verifies a snapshot of another store, in a backups folder of its own, as another process would: that check must answer with its verdict recorded and the park untouched, and with the global park back the case fails at once, 3 of 3 ("the park of this snapshot's check took a check of another snapshot"). It waits for that verification's worker's end, never its answer, before it installs the seams the worker reads as it lets go (backlog B849): at the answer alone, `-race` reported the install of `SetOnLockReleaseForTest` against the worker's late read. The grace is ended only once the verification has answered: ended while the check is still parked, it gives the check up, and the case fails at "the recheck was given up", 3 of 3. **Don't bound a step a test waits in by a duration from its admission, give a check meant to answer past its deadline a timer's grace or end its grace before its answer, park a check by anything but its snapshot's path, or fire a gate before its step has reached that park.** `TestARecheckThatDidNotEndLeavesTheVetoItMade` and `TestTheConsoleReportsCancellationAndEveryWriteHandoff` hold to it.

## B901: a check its caller stops answers within a grace the test holds (2026-11-14)

- **…and so does a check that must answer once its caller has stopped it: its grace past the stop is held until the verification has answered (`checkGraceOf`, given the path the check is handed, the snapshot resolved), a stop made on the check's own thread holds that thread until the grace has begun, the read-back after it is held at its gate, and the recheck runs on a caller the test joins, under a watchdog; the caller's own expiry, `StopWriteBound` from the stop (`verifyAndThen`), is no grace a test holds, and a test that takes a check given up for its answer keeps the timer's grace. A red control for it waits for the give-up it shows, never for elapsed time** (2026-11-14, backlog B901, and its second round). `TestAnIncompleteNoBarrierRecheckLeavesItsRecordTrusted` stops its recheck at SQLite's open, on the check's own thread, and `runCheck` gives a check whose context has ended half of `StopWriteBound` more before it gives it up: on macOS's CI that thread, at the lowest priority, took longer, and the case got "a step of the verification did not end and was given up, …: its check did not end within its bound (context canceled)" where it expected `ErrRecheckNotRecorded`. The grace is now held until the verification has answered, given the case's `dir`, which `verifiedSnapshot` answers resolved, as `resolveSnapshotIn` resolves the snapshot the check is handed: a spelling through a link to the backups folder, as macOS's `/var` is for `/private/var`, never begins it, and the case then fails at its assertion that the grace began. The open's hook holds the thread after its stop until the grace has begun, so every run answers within it; the read-back after the check is held at its gate, since once the stop has come `runStep` bounds that step by `StopWriteBound` and gives the hold up past it; and the recheck runs on a caller the test joins at its end, its answer awaited under a watchdog that says whether the grace had begun, since a recheck held on the test's own goroutine never reaches the cleanups that let it go. The caller's own expiry is armed when the stop reaches `verifyAndThen`, and abandons the worker before the expiry's callback runs, so no callback keeps it off, and no committed seam holds it: a check's answer and the worker's steps after it slower than `StopWriteBound` from the stop still end the verification as "the verification was left to end on its own 2s after its stop, holding the snapshots' lock until it does: context canceled", which is that bound, not the grace. Round 1's red control held the check 1.5 s after the stop, but `runCheck` arms its timer only when its worker takes the stop: with that worker 900 ms late the check answered first and the control stayed green without the fix, 10 of 10, and its green twin, which kept the caller's expiry, failed there with the worker 2,500 ms late, 10 of 10. The controls now wait on events, in a build whose caller's expiry is a control's gate (`verifyAndThen`'s two `time.After(StopWriteBound)` read the gate, nil keeping the timer): the red one, the grace not held, lets the check go only once the worker answers (`SetVerifyHandoffForTest`'s answer hook: with the check parked, only its give-up lets the worker answer) and requires the check's give-up, red 20 of 20, and 10 of 10 each with the worker 900 and 2,500 ms late; with the grace held the same control, and the committed test with the gate, are green 20 of 20, and 10 of 10 with the worker 2,500 ms late. The same window was in `TestARecheckThatDidNotEndLeavesTheVetoItMade`'s "stopped by its caller", a paced check its caller stops that must answer: held before its files check until the worker answers, its later steps at their gates, it was given up 20 of 20 without its grace and passes 20 of 20 with it. `TestAVetoThatStoodBeforeAVerificationStaysOverTheVERIFIEDItCarries`'s "a retry past its deadline" slept 400 ms at the open behind a 150 ms deadline and dropped its answer's error, so a retry given up passed (main's case, its check held until the worker answered: green 20 of 20, every answer a check given up); it takes B886's arrangement and keeps its answer, a check given up refused, and its control, the grace ended before the check is let go, is red 3 of 3. `TestACancelledVerificationWritesIncomplete` takes a check given up for its answer (`ErrCheckGivenUp` wraps the stop, and a hold given up writes the same INCOMPLETE), so it keeps the timer's grace, which ends the check's share of the caller's expiry at half of it; `TestAStopWithABlockedSyncReturnsWithinItsBound` asserts only that its caller returns within its bound, whichever way. **Don't give a check meant to answer after its caller's stop a timer's grace, hand `checkGraceOf` a path the check does not see, read the caller's expiry ("left to end on its own … after its stop") as the grace's give-up, hold the grace of a check whose test takes its give-up for its answer, call a recheck the test holds on the test's own goroutine, or show a give-up by a hold of elapsed time: hold the check until the worker answers, its later steps at their gates and, in an instrumented build, the caller's expiry gated.** `TestAnIncompleteNoBarrierRecheckLeavesItsRecordTrusted`, `TestARecheckThatDidNotEndLeavesTheVetoItMade` and `TestAVetoThatStoodBeforeAVerificationStaysOverTheVERIFIEDItCarries` hold to it.

## B909: a cancel the park waits for (2026-11-18)

- **…and a test that cancels a statement the park holds, on a database it holds one connection to, cancels it through the Park (`Park.Cancel`), which waits until that connection reports its interrupt (`IsValid`, `sqlite3_is_interrupted`) before anything lets the statement go: the driver answers a statement as cancelled only once a goroutine of its own has run (modernc's `interruptOnDone`), and `ReleaseUntil`'s yield before each release gives that goroutine a chance and no more** (2026-11-18, backlog B909). `TestAParkedWriteIsStoppedByItsCancel`'s UPDATE, which moves one key of an 8-row index, came back with no error on CI's `-race` job (gate run 43808221667). modernc v1.62.0's call watcher marks the call stopped and then calls `sqlite3_interrupt` (`sqlite.go` 113-127), and `stmt.exec` answers the context's error wherever the mark is set as it returns (`stmt.go` 109-114), so a statement is cancelled exactly where that goroutine ran first; with GOMAXPROCS above 1 another processor can take it and be kept off the CPU while the test's lets the last comparisons go. Lanes at nice 10 and GOMAXPROCS 4 beside 16 nice-0 CPU hogs, whose woken threads do not preempt a hog, reproduced it on a loop of the cancelled case over one database (3 of 6,000 updates at main), and in an A/B under that load main's helper left 6 of 24,000 cycles not cancelled, `Cancel` 0 of 24,000. `Cancel` asks the flag from the test's goroutine, never from the comparison, which stays parked and asks its connection nothing, and between sleeps, since the flag announces nothing; `conn.interrupt` takes the connection's mutex (`conn.go` 877-895), which only `Close` takes besides, and a step holds neither it nor anything `Cancel` holds, so the wait cannot deadlock the statement. The connection is found by its database, through a second connection hook (`trackConnection`) that keeps the driver's open connections by the file their DSN names; `Cancel`'s look (`liveConns`) copies what that registry holds for the database into a slice of its own, lets the registry's lock go, which every open takes, and then asks each connection under the lock its `Close` writes the handle under, waiting for it, which a close holds across SQLite's close, a WAL checkpoint and its fsync among it. Asked under the registry's lock (round 1), every open in the process waited behind such a close; a look that read the registry's own slices after letting its lock go would read a list an open's prune compacts in place: it counted twice the connection the prune moved, and since the prune clears the slots it frees (2026-11-19, bridge lows 6) it reads a nil there. `TestCancelsLookWaitsOnAConnectionAndHoldsUpNoOpen` holds a recorded connection's lock until the look waits on it and opens another database meanwhile: red at that open with the registry's lock held across the asks, over the registry's slices at the count (3 for 2) while the prune left its tail and at a nil dereference once it cleared it, and at once with a look that passes a held lock over. A database with more than one connection open is refused before the cancel, so a test on a store's pool (the scanner's cancellation tests, serve's upscale seed) keeps the yield, its assertions holding whether or not the parked statement answered the cancellation, since every write after it runs on the cancelled context. The regression tells the driver of its cancel late, apart from the wait it tests: its UPDATE runs on a context (`toldLate`) whose cancel stands as `Cancel` calls it, its Err `context.Canceled` from then on, and whose Done, the one channel the driver's goroutine watches before it marks the call stopped, closes a second later whatever `Cancel` does; nothing on the UPDATE's way through `ExecContext`, database/sql's code included, reads Err before Done has closed. With `Cancel`'s wait removed it is red 20 of 20, and 120 of 120 under that load, each answer `<nil>` with the context's Err `context.Canceled` and its Done still open; with the wait, green 20 of 20 and 120 of 120. Round 1's regression made its cancel in a hook of the Park that only the wait runs (`awaiting`, still the seam of `TestCancelsWaitEnds`' end cases): with the wait removed no cancel came, so its red, the same `<nil>`, showed nothing of the race. **Don't let a cancelled statement go before its interrupt has landed where its connection can be named, ask the connection from the comparison or under the registry's lock, take the yield for the interrupt, or make a regression's cancel in the wait it tests: with the wait removed no cancel comes, and the `<nil>` shows nothing.** `TestACancelThatReachesTheDriverLateIsWaitedFor`, `TestCancelsWaitEnds` and `TestCancelsLookWaitsOnAConnectionAndHoldsUpNoOpen` pin it.

## B910: a given-up verification's later steps wait at their gates (2026-11-18)

- **…and a step a case needs to end is held at its gate too, and one a case means given up is fired at its gate only once the step has come where the case means it given up, its stall on that step's own seam: once a verification's check is given up, the write of its INCOMPLETE and the read-back after it each have a second from their start (`laterBound`), which windows-latest passed, the write's rename skipped and its record left PENDING; and a read-back parks through `SetReadBackFailureForTest`, never at a count of the manifest's reads (`SetOnManifestReadForTest`), which a step given up before its read would move onto another** (2026-11-18, backlog B910). Its case `whose record was not read back` failed on windows-latest (gate run 43829994608) at its sentence ("it wrote its record; its read-back was given up…") and at the reader, which read PENDING for INCOMPLETE (deadline). After the check's give-up the INCOMPLETE is written in a step of its own (`stepIncomplete`, `finish.go` 625-630), bounded by `laterBound` (`hold.go` 539-545), a second from its start: a staging and fsync slower than that, a slow disk or a goroutine kept off the CPU, gives the step up, its rename, which asks the step's signal first, is skipped, the record stays PENDING and the command says its write did not finish, which agree, so it is no production finding. A delay of 1.5 s at the staging (`SetVerdictWriteFailuresForTest`) in that case alone reproduced both failures on Linux, `over a PENDING` green beside it. Every case now holds the write of INCOMPLETE and the read-back at their gates (`SetStepGateForTest`) and asserts both held (`StepGate.Entered`), fires the write's only once its rename has landed and the barrier after it stalls (`whose write did not finish`) and the read-back's only once it has parked (`whose record was not read back`), runs the command on a goroutine it joins (`backupCmdContext`, `drainLoopOnCleanup`), every wait bounded and an answer before the case's step a failure at once, and reads the record once the rename the command reports has landed. The manifest's three reads, measured, are the record's read, the INCOMPLETE's and the read-back's, in that order where the steps run in turn; a write given up before its goroutine reached its read would have moved the counted stall onto the write. The check keeps its real deadline (`parkChecks`' 300 ms), so the record says deadline; what bounds a slow write now is the verification's caller (`verifyAndThen`), which answers without its worker once the verification's own bound, `watchdogSlack` past its lock wait and its deadline, and `StopWriteBound` more have passed: 21.3 s after the verification began (`VerifyCmdLockWait`'s 15 s, the 300 ms and 4 s, then 2 s), about 20 s after the write began at the check's give-up, 1.3 s in. With the read-back's gate never fired the case is red there, at about 21 s, the command saying the verification was left to end on its own. The ticker's case, `TestTheTickerSaysWhatAGivenUpVerificationsRecordReads`, held neither step, and its barrier stalled the first sync of any path: it failed on windows-latest on 2026-11-23 (`whose INCOMPLETE is not written`) and on 2026-12-03 (`whose write did not finish`, its pass saying its write did not finish and its record read PENDING), each time on a PR that touched no backup code (backlog B1001). Both cases now hold at its gate the read of the record before the check too, beside the write and the read-back (`gateGivenUpSteps`), since past its bound, the deadline and half of `StopWriteBound` from the lock, no check is left to give up; the ticker's case keys its barrier on the record of the snapshot its pass makes under the backups folder (`landedAt`), requires every gate to have held its step, and judges the order at the pass's line of the verification given up (`verdictWriter`), never at the ticker's end, which a write the pass abandoned can reach its barrier before. **Don't leave a step a case needs to end to its bound, or place a stall by counting a seam several steps call.** `TestBridgeBackupVerifySaysWhatAGivenUpVerificationsRecordReads`, since backlog B1001, `TestTheTickerSaysWhatAGivenUpVerificationsRecordReads` and, since backlog B1148, `TestTheDoctorNamesAHoldGivenUpWhileTheBackupsFolderDoesNotAnswer` hold to it.

## Bridge lows 6: a step judged as it stood at the answer (2026-11-19)

- **…and a case that requires its step reached before the command answers judges by what the command's goroutine noted as the command returned, before it closed the answer (`noteReached`, deferred after that close), never by the step's seam as it stands when the case looks, which a worker the verification abandoned can close after the answer; the wait before the step's gate returns at once where the step comes with no answer, since the command answers only once that gate is fired, reads the note wherever the answer is in as it looks, whichever arm its select took, and the case reads it again after its join** (2026-11-19, bridge lows 6). B910's helper, `reachedBeforeTheAnswer`, waited for the step's seam or the command's answer and, where it took the answer, read the seam again: an answer before the step passed wherever the seam had closed by that read, as the seam of a step the verification's abandoned worker reaches after the answer can, and with both closed when it looked Go's `select` took either arm, each of which passed, so the case could not reliably catch what it guards, a verification that answers before its write's step. The command's goroutine now notes the seam its case holds, chosen before the goroutine starts (`landed`, the write's rename; `parked`, the read-back's park), into an `atomic.Bool` as `backupCmdContext` returns, by `noteReached`, which it defers after the close of its answer so that it runs first. The helper takes a `testing.TB` and the note; where the step comes with no answer it returns at once, since the command answers only once the case fires that step's gate after it returns; and wherever the answer is in as it looks it reads the note, never the seam. The case reads the note again after its join, which catches an answer published after the helper took the seam. `TestReachedBeforeTheAnswerJudgesTheStepAsItStoodAtTheAnswer` makes each case's events in turn, the answer through `noteReached` itself as the command's goroutine makes it, never a value of its own, and runs the helper on a goroutine of its own through a `testing.TB` whose `Fatalf` records its message and ends that goroutine, joined within 10 s. The answer then the step was red 20 of 20 over the helper's old body under the new signature, the helper failing nothing where the case wanted "bridge backup --verify answered before the step", and green after; the step then the answer, the step with no answer and the answer with no step green over both. Controls, each predicted first: the note's read replaced by the seam's, red as the old body, 20 of 20; a note that records nothing, red in the step-first case and, in the backup test's two step cases, 3 of 3 at the check after the join ("answered before the write's rename, which came after it"), which the helper alone does not make there, the backup test green with that check removed too; a helper that waits for the answer once the step has come, red at the unit's 10 s join and, in the backup test's two step cases, at about 21.7 s, the verification's caller answering without its worker ("left to end on its own"); and the note read only on the select's answer arm, red in 11 of 20 runs of the answer-then-step case, the select's pick at random. **Don't read a step's seam again to decide whether it came before an answer, take the arm a select took for the order of two closed channels, or wait for the answer before firing the gate it waits on.** `TestReachedBeforeTheAnswerJudgesTheStepAsItStoodAtTheAnswer` and `TestBridgeBackupVerifySaysWhatAGivenUpVerificationsRecordReads` hold to it. The record is in `ops/engineering-log/2026-11/2026-11-19-bridge-lows-6--fix-bridge-lows6-1119.md`.

## Bridge lows 6: the prune clears the slots it frees (2026-11-19)

- **…and the registry the Park finds a statement's connection in (`trackConnection`) clears the slots its prune frees: it compacts each file's list in place with `slices.DeleteFunc`, which zeroes the slots past what it keeps, where a filter into `list[:0]` left a dropped connection's record in the list's array until an append to that file's list wrote over it** (2026-11-19, bridge lows 6). `trackConnection`'s prune (B909's hook) filtered each file's list into its own start (`kept := list[:0]`) and stored the shorter slice, so the slots past it in the same array still held the dropped connections' `*tracked`, each holding its driver connection, closed or interrupted, until an append to that file's list wrote over them, which an open of another file never makes: memory of the test process alone, held as long as the file's list kept anything. `slices.DeleteFunc` asks `gone` of each connection once, in order, as the filter did, and zeroes the slots it frees; the registry's lock and `liveConns`' copy (`slices.Concat` under that lock) are as they were. `TestThePruneClearsTheSlotsItDrops` records two connections to one database through the package's real open path, keeps the first open and closes the second, opens another database, whose prune runs over that list with no append to it, and reads the list's array to its capacity under the registry's lock: the open connection kept alone, and nil past it, the case failing on its own premise where the list has no slot past what it keeps; it removes its files' entries from the registry, under its lock, once its connections have closed. Red 20 of 20 over the old filter ("slot 1, past the list's length, still holds a connection (the closed one: true)"), green after; a prune that drops nothing red there and in `TestOpeningAConnectionWaitsOnNoOtherConnectionsLock`, and one that keeps a fresh copy red at the premise. B909's second round's control of the look, a look that reads the registry's own slices once its lock is let go, now reads the slot the prune cleared and dereferences a nil in `live`, where over the old filter it counted the connection the prune moved twice (3 for 2). **Don't compact a list in place and leave its tail.** `TestThePruneClearsTheSlotsItDrops` pins it. The record is in `ops/engineering-log/2026-11/2026-11-19-bridge-lows-6--fix-bridge-lows6-1119.md`.

## B945: the give-up timed at the gate (2026-11-19)

- **…and a case that holds a verification's steps after its check's give-up at their gates times its bound to the worker's arrival at the first of them, which follows the give-up at once, never to the answer, which a held step leaves to the host; times that arrival where the worker publishes it, the time its gate records on the worker's goroutine before its entry closes (`StepGate.EnteredAt`), never where the test's goroutine observes the entry; and fails at once on an answer before that arrival (`awaitParkedAndGivenUpAt`)** (2026-11-19, backlog B945 and its second round). `TestAGivenUpVerificationReadsItsRecordBack/whose_INCOMPLETE_is_not_written` failed on windows-latest (main's gate run 44479563688, attempt 1) with "recorded false, the record reads PENDING, … its check did not end within its bound (context deadline exceeded)": the write of INCOMPLETE after the check's give-up, whose staging answers the case's injected failure, passed its second (`laterBound`), and `verifyHeld` joins a write's error only where its step answered (`finish.go` 638-643), so the failure went unsaid. It, and `TestAnAbandonedCheckKeepsItsHoldsUntilItsCheckerEnds`, which reads the INCOMPLETE that write lands, now hold the write and the read-back at their gates, as B910's case does, each gate required to have held its step, and the case requires each write's outcome and its read-back (`Write`, `RecordRead`, `ReadErr`). Their helper's bound, the deadline, half of `StopWriteBound` and two seconds, timed the answer: with the write held and its staging stalled 3 s the answer came 4.30 s in, so a write slower than the slack would have failed the case all the same, by its time. It now times the worker's arrival at the write's gate (seen through `StepGate.Entered`, and since the second round timed by `StepGate.EnteredAt`, below), which follows the check's give-up at once and comes after only steps the code bounds, and awaits the answer under its watchdog alone: a check given up 4 s late still fails it there, and an answer with no arrival fails at once. The read of the snapshot's record before the check is left to its bound (1.3 s from the lock at a 300 ms deadline): held at a gate, it would come before the arrival the bound times. Its second round timed the arrival where it happens. The helper had read `time.Since(start)` when the test's goroutine received the gate's entry, at its gate arm or at the answer arm's look at the gate, so a host that kept that goroutine off the CPU past the bound read an arrival in time as late. The gate now records when a hold first comes to it, on the hold's goroutine, inside its entry's `sync.Once` and before the entry closes (`stepGate.at` in `seams.go`, a production file whose change records that time alone and is reached only where a test installed a gate), read only once the entry is closed (`StepGate.EnteredAt`); `Entered` stays a closed broadcast, which the helper and `requireGatesHeld` both read, since a time sent on a channel would hold the worker under its hold's lock. A hold of the test's goroutine before the helper's loop for its bound and a second, each arm forced in turn (the answer unselectable until the gate arm fires, or the outer gate arm disabled), turned the old helper red at 4.30 s while the worker's own time read 1.30 s, and leaves the new one green; a check given up 4 s late still fails it on both arms; and the nil-gate path still times the answer as the test receives it. **Don't time an answer across steps a case holds at their gates, or an arrival by when the test's goroutine saw it.** `TestAGivenUpVerificationReadsItsRecordBack` and `TestAnAbandonedCheckKeepsItsHoldsUntilItsCheckerEnds` hold to it. The record is in `ops/engineering-log/2026-11/2026-11-19-b945--fix-b945-verify-hold-timing.md`.
