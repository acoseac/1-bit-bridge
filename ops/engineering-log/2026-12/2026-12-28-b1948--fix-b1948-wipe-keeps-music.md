## 2026-12-28 — B1948: the menu's wipe keeps a music library that lies in the settings folder

An owner keeps music in `~/.config/1-bit-bridge/Music` and names that folder as the library. Later the menu's uninstall
row tells them that the music library is not touched, and `WIPE` deletes it with the settings. The rule is in
`.claude/rules/cli-serve.md`, after the menu's other entry, and the reasoning in its long form,
`ops/History-rules-cli-serve.md`.

### On 7b829ffe, which this builds on

The real program was run on a terminal, over a home of its own:

- `bridge init --yes --library ~/.config/1-bit-bridge/Music --no-service` ended with 0 and said nothing of where that
  folder lies. `bridge library add` took the same folder, and said no more than that it was added.
- `bridge`, its uninstall row and `WIPE` then deleted the recording, and said "config + data dirs removed.". With the
  library named as `~/Albums`, a link to that folder, they did the same.
- The prompt before it said "your music library — this wipe removes only the config dir above; --library paths live
  outside it and are not touched". That was true of most installs, and checked for none.

### Settled

- **The menu compares before it offers, and again once `WIPE` was read**, each time from the settings file as it is then.
  The look for a service (B1831) stays the last thing before the deletion.
- **Both lists of library folders count**, the one in effect and the file's own. `BRIDGE_LIBRARY_ROOTS` replaces the
  second, so either alone can hide the folder that holds the music.
- **The comparison is the one that already guards the bridge's other deletions** (B1658), one library folder at a time.
  Links, spellings and folders that do not resolve are its business, and the menu has no rule of its own.
- **A library folder that holds the settings folder is refused as well**: the settings folder is then a part of the
  library.
- **Settings that do not say where the library is keep everything.** A file that no longer reads is no sign that there is
  no music in the folder.
- **A list entry with no value counts as such settings** (`- `, `- null`). yaml.v3 leaves it out of a list of strings
  and says nothing, so the decoded settings are those of a file that never had it. The menu asks the file a second time,
  for a list of pointers (`namelessRoot`). A `libraryRoots` that is empty, null or absent still names no library, and
  the wipe goes on.
- **The file is read once more behind the comparisons**, and settings other than the ones compared are asked about anew.
  A comparison can last, over a disk that is slow to answer, and the console can add a folder meanwhile.
- **One reason covers an overlap and a comparison that has no answer**, and says so. Another covers settings that cannot
  be read; it names the file, and quotes neither its text nor the decoder's error.
- **The prompt says what was checked**: that the wipe removes the settings folder named above it, and that the library
  folders in the settings lie outside that folder.

### Tests

Five new tests have 29 cases. They run the menu's own row over a home of their own with one recording in it, and type
`WIPE` behind every answer. A first commit holds 23 of them alone. On it 17 were red, each with the recording gone:

- `TestTheWipeIsWithheldWhereTheLibraryCanBeInTheSettingsFolder`, all eleven;
- `TestTheWipeIsWithheldWhereTheSettingsDoNotSayWhereTheLibraryIs`, all five. Two of its files hold a made-up secret,
  and the test first makes sure that the decoder's error would have shown it;
- `TestALibraryNamedBetweenTheOfferAndWIPEIsKept`.

The six cases of `TestTheWipeIsCarriedOutWhereTheLibraryLiesOutside` hold what has to stay, and were green.

A review of the first fix found the entry with no value and the settings that change during a comparison. A commit of
its own holds the six cases for them, and all six were red on that fix: three more files in
`TestTheWipeIsWithheldWhereTheSettingsDoNotSayWhereTheLibraryIs`, and the three of
`TestALibraryNamedDuringTheComparisonIsKept`, whose stand-in for the comparison changes the settings file as it runs.

One older test changed. `TestEveryQuestionIsAskedWithItsOwnSignals` wrote an empty settings file and expected the
question about the wipe, which such a file now withholds. It writes `libraryRoots: []` instead.

### Controls

Ten controls, each one change to a copy of `cmd/bridge/menu.go` that go's `-overlay` put in the file's place, so the tree
never held one. Their red cases were written down by name before the first of them ran. Each ran over the tests of the
menu, its questions and its uninstall row, 231 tests and cases. The predicted ones were red, each time, and no other:

- no check before the offer: the sixteen cases of the first two tests, which then see the offer;
- no check after `WIPE`: the library named between the offer and `WIPE`;
- the folders in effect left out: the one that only the variable names;
- the file's own folders left out: the one that only the file names;
- the paths compared by their text: the link that leads into the settings folder, the link that leads to itself, and the
  link in the settings folder that leads out to the library, over which the wipe has to go on;
- a library folder with no name passed over: that case;
- settings that cannot be read taken for settings with no library: the other four of the second test;
- the decoder's error printed: the two cases with the secret;
- the folder that a linked settings folder leads to removed: that case;
- "service uninstalled." said after the check in place of before it: the case with a service.

Four more, made the same way for the second fix, over the same tests. Their cases were not written down before:

- entries with no value not looked for: the three files that hold one;
- a changed file behind the comparisons taken for the one compared: the two cases that name a library meanwhile;
- a file that is gone by then let pass: that case;
- a changed file refused outright in place of asked about: the same two cases as the second.

### Not seen

A folder that is in the settings folder and in the library through a bind mount, and settings that change between the
last read of them and the deletion. A library that only the service's own environment named, as `BRIDGE_LIBRARY_ROOTS`
in a unit does: the menu sees its own environment, and the unit is gone by then. A library folder on a network disk that
does not answer holds the check up for as long as the disk does.

`scripts/install.sh --uninstall` deletes no settings. It prints the command that would, and now says before it that
music kept in that folder goes with it.

### Checks

The real program again, with the change. Over the library in the settings folder, over the link that leads to it, and
over settings with a key it does not know, the uninstall row printed its reason and ended with 1, and the recording and
the settings were still there. With the library outside, `WIPE` deleted the settings folder and the recording stayed.

On go1.27.5, linux/amd64, with the release tags and `-race`, over the first fix: its tests twenty times over, and every test of
`cmd/bridge` (2,022 pass; 9 skip, for want of root, of sox, of a volume that folds case, or of ports handed out in
order), `internal/config` (374 pass), `internal/fsutil` (114 pass; 4 skip, for want of root or of such a volume),
`internal/integrity` (153 pass) and `internal/packaging` (48 pass). They ran in parallel processes, each test once.
`go vet ./...` is clean, and so are `go vet` of `cmd/bridge` for macOS and Windows, gofmt and `make docs-check`.
`make test` and `make build-all` were not run, and nothing was run on Windows.

The second fix was tested on macOS alone: the tests of the menu, its questions and its uninstall row, `go vet` of
`cmd/bridge`, gofmt, `bash -n scripts/install.sh` and `make docs-check`.
