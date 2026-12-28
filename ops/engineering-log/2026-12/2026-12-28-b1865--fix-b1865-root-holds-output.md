## 2026-12-28 — B1865: a library folder that holds an output folder is refused before anything changes

A folder that is, or holds, `upscale.variantsDir` or `upscale.tempDir` could be added to the library, and the bridge then
refused its own settings at the next start. The rule is in `.claude/rules/config-lifecycle.md`, behind the one for every
write of `bridge.yaml`, and the reasoning in its long form, `ops/History-rules-config-lifecycle.md`.

### On 71208d4e, which this builds on

The new cases ran there first, alone in a commit of their own. Conversion is off in them. The index is a real one with
one track, its first-indexed date and one converted copy, whose file is there.

- `bridge library add` ended with 0 and said that the folder was added, for the first, the second and the third folder,
  the output folder itself, a link to its parent, and an output folder that did not exist yet. The settings it saved did
  not load: `upscale.variantsDir: must not be under a library root`, or the same for `upscale.tempDir`.
- The console answered 201 for the second and the third folder, and its settings file did not load either.
- Where the library went from one folder to two, the track, the copy's row and the copy's file were gone, both ways.

### Settled

- **One question about the folder being added**, `Config.CheckAddedRoot`, through the predicate `Validate` asks. A load of
  the whole candidate config would find no more: the checks of those two settings are the only ones of `Validate` that
  one more folder can break.
- **A setting that is empty refuses nothing.** Its default lies in the data directory, which the scan leaves out, or in
  the system's temp folder.
- **The command asks in its turn of the file's lock**, where it decides on the wipe.
- **The console asks before its own lock, and again in the save's turn.** The first question spares the scan under way.
  The second is there for an output folder saved while the add waits for the scanner.
- **The second refusal keeps its own answer**, 409 in place of the failed save's 500, and the scan the add had stopped by
  then is made again.
- **The words are fixed**, one text for each setting, the same both ways, with no path in them.

### Tests

Seven new tests have 17 cases, in `cmd/bridge/library_output_folder_test.go` and
`internal/admin/roots_output_folder_test.go`. On 71208d4e 13 were red, each because the folder was accepted. Four hold
what has to stay, and were green: a neighbour whose name only begins the same, and a folder that holds the data directory
while neither setting is set, both ways. No older test changed.

### Controls

Eight, each one change to a copy of a file that go's `-overlay` put in its place, so the tree never held one. Their red
cases were written down by name before the first of them ran. Each ran over the 85 tests of `internal/admin` and the 18 of
`cmd/bridge` that add or remove a library folder, and the two that change `internal/config` over all of that package's
tests as well. The predicted ones were red, each time, and no other:

- the command without its question: its seven refused folders, and the output folder saved after its first read;
- the command's question asked of that first read: the output folder saved after it;
- the console without its first question: the scan under way, which the refused add then stops;
- the console without its second: the output folder saved while the add waits;
- the console with neither: its three refused folders and both of those;
- no compensating scan behind the refusal: the output folder saved while the add waits, at its count of finished scans;
- `CheckAddedRoot` without the temp folder: the `upscale.tempDir` case, both ways;
- the variants folder in effect in place of the setting: the folder that holds the data directory, both ways, and
  `TestTheConsolesDoctorSaysTheLayoutOfARootAddedWhileServeRuns`, which adds the data directory itself with neither
  setting set.

One of the 18, `TestJobCLIsRunAsRootKeepTheInstallOwner`, needs root and was skipped. The tests ran on Linux. An output
folder on a disk that does not answer was not tried.
