## 2026-12-28 — B1834: an update run with sudo leaves the program with the owner it had

The bridge runs as the user `music`, and its program is that user's own at mode 0700, or root's with the group `music`
at 0750. An administrator runs `sudo bridge update`. It says "Installed", and from its next restart the bridge stays
down. The rule is in `.claude/rules/config-lifecycle.md`, beside the entry of #1048, and the reasoning in its long form,
`ops/History-rules-config-lifecycle.md`.

### On 71208d4e, which this builds on

- **The new program took the old one's mode and not its owner.** On macOS and Linux `swapBinary` staged it as whoever
  ran the update, which under sudo is root. A mode that lets the owner or the group alone run the program then shut the
  bridge's user out.
- **Nothing brought the old program back.** The rollback runs in the program, at its start, and that program could not
  start.
- The updater itself sends people to sudo where the program's folder is not writable. The program that the Linux
  installer puts there has mode 0755: it went on working, and its owner changed too.
- The files beside the program have kept their owner since #1048, the install's marker among them.

### Settled

- **One step in `swapBinary`, `keepInstalledOwner`, on the file that is about to become the program.** Both ways of
  staging pass it: the copy that the settings check ran, and the one that the swap makes.
- **After the mode and before the capabilities**, which Linux takes away from a file when its owner changes.
- **Before the swap's start is written.** A refusal leaves the program, an earlier `.bak` and the install's marker as
  they were.
- **Not in `stageForCheck`.** Root still runs that file for the settings check, and its new owner could change it.
- **The rule stays in `internal/fsutil`.** `KeepOwnerOf` is `KeepOwner` for a staged file that is closed by then. It asks
  first who runs, and opens nothing for anybody but root, so an update that is not root's needs nothing it did not need
  before. Root opens the file without following a link and changes its owner through that descriptor, never by path.
- **An owner that cannot be kept refuses the update**, with the cause and what to do: update as the user who owns the
  program, or make the program executable by everybody.
- **One case goes on as before, with a warning in the log**: the change of owner itself is refused, as a file system or
  a container that allows none refuses it, and everybody may run the program. Such an update worked, and still does.
  `ErrOwnerChangeRefused` marks that refusal alone. An old owner that cannot be looked up, a staged path that is a link
  or no regular file, and a staged file whose close fails refuse the update at every mode.
- **"Everybody" is all three execute bits.** 0701 is not it: a member of the file's group is judged by the group's bit.
- **A close that fails after a refused change carries that refusal in words alone.** With `errors.Join` it would match
  `ErrOwnerChangeRefused`, and at 0755 the update would go on over a file that did not close.

### What else is different

Over a program that not everybody may run, on a file system or in a container that allows no change of owner, an update
by root is now refused also where the bridge itself runs as root and could have started the new program. Before, it was
installed. A program whose owner and group are root's already needs no change and is not concerned.

### Known and left open

- A program that an earlier update left root's stays root's, since the owner kept is the one it has. It is given back by
  hand.
- What else of the old program a swap does not carry stays backlog B760's.

### Tests

Ten new tests have 37 cases. No older test changed. A first commit holds the new ones alone, beside a `KeepOwnerOf` that
does nothing, so that they build. On it 35 cases were red, in eight tests:

- `TestASwapAsRootKeepsTheProgramsOwner`, all six: modes 0700, 0750 and 0755, with the settings check's copy and without;
- `TestASwapAsRootKeepsTheProgramsOwnerAcrossVolumes`, all twelve: the same over a staging that has to copy, with
  hardlinks and without. Each case proves that its own path ran;
- `TestASwapAsRootGivesTheOwnerBeforeTheCapabilities`, on Linux alone;
- `TestAnInstallThatCannotKeepTheProgramsOwnerChangesNothing`, all four: a refused change at 0750 and at 0701, with an
  earlier marker and without, through the real `Install`;
- `TestAnInstallGoesOnPastARefusedOwnerWhereEverybodyMayRunTheProgram`, which wants the one warning at 0755;
- `TestOnlyARefusedChangeOfOwnerLetsASwapGoOn`, both: at 0755, an owner that cannot be looked up and a link where the
  staged program was;
- in `internal/fsutil`, `TestKeepOwnerOfGivesAwayTheStagedFile`, both, and
  `TestOnlyARefusedChangeIsErrOwnerChangeRefused`, all seven.

Two held on it what has to stay: `TestKeepOwnerOfOpensNothingForAnOrdinaryUser`, and
`TestTheCandidateKeepsItsOwnerUntilItsSettingsCheckHasEnded`, which looks at the recorded changes from inside the
settings check.

### Controls

Seventeen controls, each one change to a copy of the committed files that go's `-overlay` put in their place, so the tree
never held one. Their red cases were written down by name before the first of them ran. Each ran over every test of
`internal/updater` and `internal/fsutil`. The predicted ones were red, each time, and no other:

- the step left out: the first six tests of the list above, all 26 of their cases;
- the step for the settings check's copy alone: the other way of staging in the first two tests, nine cases;
- the staged file as its own reference: the first two tests, the two through `Install`, and the owner that cannot be
  looked up, 24 cases;
- the program opened in the staged file's place: `TestKeepOwnerOfGivesAwayTheStagedFile`; a link, a folder and nothing at
  the staged path in `internal/fsutil`; and the link in the swap, six cases;
- the step after the capabilities: `TestASwapAsRootGivesTheOwnerBeforeTheCapabilities`;
- the step after the swap's start is written: that test, `TestAnInstallThatCannotKeepTheProgramsOwnerChangesNothing` and
  `TestOnlyARefusedChangeOfOwnerLetsASwapGoOn`, seven cases;
- every refusal ignored: the last two of those three, six cases;
- every refusal final: `TestAnInstallGoesOnPastARefusedOwnerWhereEverybodyMayRunTheProgram`;
- every error let through at 0755: `TestOnlyARefusedChangeOfOwnerLetsASwapGoOn`, both cases;
- the last execute bit asked alone: the two cases of 0701;
- the file opened before the question who runs: `TestKeepOwnerOfOpensNothingForAnOrdinaryUser`;
- the owner given in `stageForCheck` as well: `TestTheCandidateKeepsItsOwnerUntilItsSettingsCheckHasEnded`;
- a link at the staged path followed: the link and the folder in `internal/fsutil`, and the link in the swap;
- the refusal not marked: a refused change in `internal/fsutil`, and the install at 0755;
- a failed look-up of the owner marked as that refusal: the look-up, in `internal/fsutil` and in the swap;
- the close's error joined to the refusal: the close that fails after one;
- the close's error dropped: both cases of a close that fails.

### Checks

On go1.27.5, linux/amd64, with the release tags and `-race`: every test of `internal/updater` (302 pass), of
`internal/fsutil` (117 pass; 4 skip, for want of root or of a volume that folds case) and of `cmd/bridge` (2,030 pass; 9
skip, for want of root, of sox, of such a volume, or of ports handed out in order), the last in parallel processes, each
test once, and the new tests ten times over. No failure and no race. Without `-race`, the other packages whose writers
keep an owner: `internal/adminauth`, `analyze`, `atomicwrite`, `auth`, `backup`, `config`, `manifest`, `tls` and
`transcode`. `go vet ./...` is clean, and so are `go vet` of the two changed packages for macOS, of them and `cmd/bridge`
for Windows, gofmt and `make docs-check`. `make test` and `make build-all` were not run.

### Not verified

A real change of owner. It needs root, which these runs did not have: the tests stand in for root, and record what would
be changed or refuse it. No update was run with sudo, and nothing was run on macOS or on Windows.
