## 2026-12-05 — B1165: a topology work per list of roots, its stand-in per runner, and B796's test gaps

Branch `fix/b1165-nested-root-lows`, from main 5e8b5a54: B796's merge (940cda58, #1621) and B764
after it, which changed no file here. Commit 1e6f02b5 adds the tests alone; d55aa985 is the fix;
the records commit after it adds this entry and corrects the B796 entry.

### What was wrong

`ProbeRun.Topology` keyed its work by the roots joined on NUL, which a configured root may hold:
`config.Load` cleans each root and refuses only an empty one, before any stat. So `[A,B,C]`,
`[A,B\0C]` and `[A\0B,C]` were one work in a run, and the second and third lists took the first's
answer, never checked. The check was a package variable, `doctorTopologyCheck`, which a test
replaced for the whole process, so a stand-in on one runner answered every runner's runs. Four
tests pinned less than they said: the full root class polled for its probes, named no limit and
had no one-root report; "one root or none" never asked whether the file loaded or what
library-roots said; the remedy's renamed-folder row stopped before its stored-path clause; the
volume-root case skipped on Windows always, keyed its stand-in by `/`, and read no answer of it.

### The fix

`internal/doctor`: `topologyKey` names the work by each root's decimal length in bytes, a colon
and the root's bytes, so every boundary reads back and only equal lists share a work; the kind,
`r.met` and `p.out`, the slots and the waits are as they were. `RootProbes.SetTopologyForTest`
sets, before a runner's first run, the check its runs ask in their caller's place; `Topology`
takes it from the active run's runner. `cmd/bridge`: `doctorRootTopology` passes
`manifest.CheckNestedRootLinks` and `doctorTopologyCheck` is gone; `standInTopology` installs on
its runner, answers a nil answer with that check, and lets go and drains the runner at cleanup.

`TestEachListOfRootsIsATopologyWorkOfItsOwn` writes the three lists as double-quoted YAML scalars
(NUL as `\0`), `BRIDGE_LIBRARY_ROOTS` unset, requires `config.Load`'s exact slices, and asks one
run's `Topology` of each and of a copy of the first: four answered waits, each its own list's
answer, three calls in order. `TestEachRunnersTopologyCheckIsItsOwn` runs the console's doctor over
a link-nested pair on a runner with no stand-in, then over other roots on one whose stand-in
refuses: the first fails by the real check naming `music/usb`, the second by the refusal, and the
stand-in is asked once, of its runner's roots. `TestTheTopologyCheckSaysWhyItGaveNoAnswer`'s "the
root class full" takes the sixteen slots by `BeginRoots` alone, which admits each before it
returns, and requires `could not start` and `16 earlier probes of the library roots` with no call;
then one root on the same runner: config-file ok naming the file, library-roots `1 root(s) not
checked` naming the root, no topology line, no call. Its "one root or none" requires each report's
load, the loopback row's `1 empty root(s)` naming its root and the public row's `none configured
(init will prompt)`, no topology line and no call. `TestTheRemedyFitsTheEditItNames` requires `incoming
to usb, and with it every path its tracks are stored under`.
`TestTheTopologyCheckWalksStrictAncestorsAlone` derives the volume root from the resolved temp
directory (`/` on POSIX, the drive's root on Windows), keys the stand-in by the resolved spellings
the check stats, requires the mirror's stat to answer the root's identity in each row and the
withheld refusal to come once, then makes the descendant link, a junction on Windows, a failure
fatal; its Windows skip is gone.

### Red first (Linux, linux/amd64, go1.27.3)

Predicted in writing before the run. On 1e6f02b5, production 5e8b5a54's:
`TestEachListOfRootsIsATopologyWorkOfItsOwn` failed by assertion, `[A,B\0C]` and `[A\0B,C]` each
answered with `[A,B,C]`'s verdict and one list asked; `TestEachRunnersTopologyCheckIsItsOwn` failed,
the runner with no stand-in failing by the stand-in's refusal, the stand-in asked twice, first of
that runner's roots. Every other changed case passed there, as predicted: it pins what the base does.

### Controls

Twelve on d55aa985, each one mutation by `go test -overlay` from an anchor matched once, each
predicted in writing before any ran, each building, each failing as predicted and in nothing else.
The old NUL join: three failures (two lists answered with the first's verdict, one list asked).
That join prefixed by the count: two (`[A\0B,C]` answered with `[A,B\0C]`'s, two asked). A fresh
key per call: one (four asked). A limit of 15: one (`15 earlier probes`). The `< 2` guard removed:
one, the one-root report's topology row warning `could not start` behind `16 earlier probes` with
no call, while config-file and library-roots passed. The public fixture's mode made invalid: one
(config-file `does not load`). That fixture given one empty root: one (`1 empty root(s)` for `none
configured`). The old process-wide reader and writer: three (the other runner failed by the
stand-in, asked twice, first of the other runner's roots). The stored-path clause deleted: four
(serve, bridge scan, bridge doctor and the console's doctor; the other two rows passed). The walk
visiting the volume root as its own ancestor: one (the withheld row refused, Inner `/`, Outer and
Replacement the mirror). The stand-in's identity map bypassed: three (each row's mirror answered
its own identity). Its withheld refusal bypassed: one (refused 0 times, want 1).

### Gates

On d55aa985 (linux/amd64, go1.27.3, `-tags ts_omit_webclient,ts_omit_debugeventbus`, CPUs 0-7 of
16, GOMAXPROCS 8): pinned `gofmt -l` listed none of the changed Go files and did list a misformatted
probe; `go vet ./...` clean; `go test -count=1 -timeout 45m ./...` ok in 95 packages, 16 with no
tests (cmd/bridge 803 s); `go test -race -count=1 -timeout 45m ./cmd/bridge ./internal/doctor
./internal/manifest` ok (2,023 s, 11 s, 1,585 s); `GOOS=windows GOARCH=amd64 go vet` and `go test
-c` of each of the three, each binary to its own `.tmp/` path, exit 0; every changed case at
`-count=3 -v`, 42 PASS lines, none skipped; cmd/bridge's four source guards; and, with these
records staged, `make docs-check` and `TestEveryCitedTestNameExists|TestNoDocblockNamesAnotherDeclaration`.

### The B796 entry's corrections

It gains 87ca20fe's runs as #1621's merge commit records them; names 84e14c16 as the pre-fix
production code under the red-first run on 68c9988d, and that run's coverage rows as they were
(the public-serve and scan file rows, the distinct `MUSIC` target, the past-bound row, which
matched the old timeout wording); gives `make docs-check` of a1199f38's records, staged and at that
head, as no result recorded (none is in its commits or its entry); and tells the native APFS,
case-folding and junction runs left pending from the strict-ancestry case, which skipped on Windows
always at that head. These records have no red-first run.

### Native runs

No native Windows or macOS run was observed by the engineer. The volume-root case's Windows rows
(the drive's root, a junction) run first in the PR gate's `windows-latest` leg, whose non-verbose
`go test` shows the package's `ok` and no named test's PASS line (`.github/workflows/gate.yml`).
