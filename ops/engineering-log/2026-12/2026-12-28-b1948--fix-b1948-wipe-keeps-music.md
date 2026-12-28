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
- **One reason covers an overlap and a comparison that has no answer**, and says so. Another covers settings that cannot
  be read; it names the file, and quotes neither its text nor the decoder's error.
- **The prompt says what was checked**: that the wipe removes the settings folder named above it, and that the library
  folders in the settings lie outside that folder.

### Tests

Four new tests have 23 cases. They run the menu's own row over a home of their own with one recording in it, and type
`WIPE` behind every answer. A first commit holds them alone. On it 17 of the cases were red, each with the recording gone:

- `TestTheWipeIsWithheldWhereTheLibraryCanBeInTheSettingsFolder`, all eleven;
- `TestTheWipeIsWithheldWhereTheSettingsDoNotSayWhereTheLibraryIs`, all five. Two of its files hold a made-up secret,
  and the test first makes sure that the decoder's error would have shown it;
- `TestALibraryNamedBetweenTheOfferAndWIPEIsKept`.

The six cases of `TestTheWipeIsCarriedOutWhereTheLibraryLiesOutside` hold what has to stay, and were green.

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

### Not seen

A folder that is in the settings folder and in the library through a bind mount, and settings that change between the
last check and the deletion. A library folder on a network disk that does not answer holds the check up for as long as
the disk does.

### Checks

The real program again, with the change. Over the library in the settings folder, over the link that leads to it, and
over settings with a key it does not know, the uninstall row printed its reason and ended with 1, and the recording and
the settings were still there. With the library outside, `WIPE` deleted the settings folder and the recording stayed.

On go1.27.5, linux/amd64, with the release tags and `-race`: the new tests twenty times over, and every test of
`cmd/bridge` (2,022 pass; 9 skip, for want of root, of sox, of a volume that folds case, or of ports handed out in
order), `internal/config` (374 pass), `internal/fsutil` (114 pass; 4 skip, for want of root or of such a volume),
`internal/integrity` (153 pass) and `internal/packaging` (48 pass). They ran in parallel processes, each test once.
`go vet ./...` is clean, and so are `go vet` of `cmd/bridge` for macOS and Windows, gofmt and `make docs-check`.
`make test` and `make build-all` were not run, and nothing was run on Windows or macOS.
