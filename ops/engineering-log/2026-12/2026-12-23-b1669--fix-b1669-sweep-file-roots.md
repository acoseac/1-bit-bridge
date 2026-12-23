## 2026-12-23 — B1669: the background sweep counts every library folder its settings file names

`2026-12-23-b1658-round-3--fix-b1658-library-in-variants.md` left one way open and measured it: with
`BRIDGE_LIBRARY_ROOTS` set, a folder the console adds inside the variants directory is in the settings
file alone after the next start, and the first tick of the background sweep unlinked both files in it.
Reading the settings file by its name at each question closes that way and leaves a second one. Where the
name is a link, and the link is pointed at another file while the bridge runs, a folder that only the
first file names goes unseen again. So the sweep reads the file its bridge started with, resolves the name
after that read, and refuses wherever it cannot tell which folders the file names. The rule, its reasons,
its cost and its residuals are in `ops/History-rules-jobs.md`.

The second way, through the real serve with the file read by its name: two rows with their files, and in
the variants directory one orphan and a library folder with two originals, which the first file names and
the second leaves out. The tick logged `refused=false unlinked=3`, and of the five files these were gone:

```text
["Artist/Gone/01.flac.upscaled-v2-176400-24.flac" "Recordings/01.flac" "Recordings/02.flac.optimized-v2-44100-16.flac"]
```

A third way was in the order of the looks. The sweep was handed the settings in effect as they were before
it read the file, while the console writes a folder it adds into the file first and publishes the settings
after it. So a folder added once the file's bytes had been taken was in neither list. The sweep itself
shows it over five files of the same kind (`TestTheSweepKeepsAFolderAddedWhileItAsksAgain`): the folder
inside the variants directory is added while its second question, right before the unlinks, reads the file.

```text
the sweep refuses as "", want "libraryRoot"
3 of the 5 files are gone or changed, ["Artist/Gone/01.flac.upscaled-v2-176400-24.flac" "Recordings/01.flac" "Recordings/02.flac.optimized-v2-44100-16.flac"], after the sweep's first tick
```

The settings in effect are therefore the last thing a question looks at. The sweep also went on, though it
is to refuse where the name opens no file, over a settings file that was gone once its bytes had been read
or had a directory in its place by then: its name still resolves, so the answer came without an error.

```text
the error is <nil>, want one that says ["is gone: put it back"]
```

What the work settled besides:

- **A case has to lose the files without the refusal.** Over forty stranded files the mass-orphan check,
  which a tick comes to once it has found no library folder in the way, refuses too and keeps the
  originals by itself. So the cases plant three orphans beside two rows, all past the grace, hold the
  fixture to those numbers (`requireASweepWouldTakeTheOrphans`), and end with the files that a tick took.
- **A name that is gone resolves without an error**, to its own place. Where the name was a link, that is
  not the file the link led to, and the comparison finds it. Where serve was given the file itself, the two
  are the same, so the file is looked for after the read. A link that leads nowhere is an error instead.
  Each has a row of its own in `TestTheSweepsLayoutIsOfTheFileTheBridgeStartedWith`.
- **`fsutil.NotAFile` tells whether a file is there, not `Mode().IsRegular()`.** The two answer alike on
  Linux and macOS. On Windows a settings file that OneDrive keeps on demand is irregular to Go, and every
  tick would have refused over it, saying that it is gone.
- **An empty file is an error.** `libraryLayoutIn` took one for a file that names no folder. The loader
  refuses it before any `--gc` comes that far, and to the sweep it would have hidden every folder that
  only the file named.
- **The file is decoded, not loaded.** One that the next start would refuse for another setting still
  names its folders, and the sweep counts them.
- **A row checks the words that its error leaves out too.** Each answer is searched for nine phrases, so a
  file that does not decode cannot pass with the advice for one that does not read.
- **A streak's start is compared on a clock that the case moves.** A second refusal of one kind keeps the
  start and one of the other kind moves it. The sweeper takes no clock, so
  `TestARefusalOfTheOtherKindIsSaidAtOnce` runs its ticks in a `testing/synctest` bubble, an hour apart.
- **The Jobs card hears of a refusal before the log does**, so a case that reads the reason waits for the
  line once it has seen the card.
- **An ordinary library needs a case too.** With serve's function always answering an error, every case
  with a folder or the file in the way stays green. `TestServeReportsTheOrphanSweepRefusalOnTheJobsCard`,
  which has neither, is what shows that a tick gets past the question.

Twelve controls on the change that closed the first two ways, one at a time, each failing the cases
predicted for it and no other:

- serve's function answers the folders in effect alone, as before the change (each serve case that has the
  folder in the variants directory loses both originals), or always answers an error;
- the name is not compared with the boot's file, is resolved before the read (the row that repoints it
  during the read, alone), or is let by where it does not resolve (the link that leads nowhere, alone);
- the file is read by its name; no error where the boot resolved no file; the folders in effect left out
  beside an error; an empty file taken again;
- the sweep drops the error, or refuses for the file as `libraryRoot`;
- the card's words for the file taken out.

The cases were rewritten after that, so all but the last of these were run again on the finished change,
each failing the cases predicted for it there. Eleven more on the finished change, one at a time, each
failing the cases predicted for it:

- the settings in effect are taken before the read (the added folder is missing from the answer, and the
  sweep takes the three files again), between the read and the resolution of the name (the rows that put
  the file back, or point the name back, as the settings in effect are asked for), or twice (every row, and
  the sweep's case);
- the look at the file is taken out (the three rows where no file is there after the read), or asks only
  whether anything is there (the directory in its place, alone);
- the file's folders are left out beside a name that opens another file or none (the four rows of such a
  name, and the serve case whose first file alone names the folder, which ends as `settingsFile`);
- a boot that resolved no file says nothing of the file it reads; a file that does not decode is to be made
  readable;
- serve hands over the settings as loaded before the question (the case that reads the wiring, alone);
- the latch moves a streak's start at a second refusal of its kind, or keeps it at one of the other kind.
  The latter failed two older cases of a streak's start besides the ones predicted.

Checks on the finished change, all passing: `gofmt`; `go vet` of the module, and of `internal/integrity`
and `cmd/bridge` for Windows and macOS; the tests of `internal/integrity`, `internal/config` and
`cmd/bridge` under the race detector, and of `internal/admin` without it; `make docs-check`.

Parts 2 and 3 of B1669 stay open.
