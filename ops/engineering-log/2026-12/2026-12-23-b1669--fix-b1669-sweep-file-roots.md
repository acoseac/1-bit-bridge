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

What the work settled besides:

- **A case has to lose the files without the refusal.** Over forty stranded files the mass-orphan check,
  which a tick comes to once it has found no library folder in the way, refuses too and keeps the
  originals by itself. So the serve cases plant three orphans beside two rows, all past the grace, hold
  the fixture to those numbers (`requireASweepWouldTakeTheOrphans`), and end at the summary line of a tick
  that goes on, with the files it took.
- **A name that is gone resolves without an error**, to its own place, which is not the file the link led
  to, so the comparison finds it. A link that leads nowhere is an error instead, and has a row of its own
  in `TestTheSweepsLayoutIsOfTheFileTheBridgeStartedWith`.
- **An empty file is an error.** `libraryLayoutIn` took one for a file that names no folder. The loader
  refuses it before any `--gc` comes that far, and to the sweep it would have hidden every folder that
  only the file named.
- **The file is decoded, not loaded.** One that the next start would refuse for another setting still
  names its folders, and the sweep counts them.
- **The Jobs card hears of a refusal before the log does**, so a case that reads the reason waits for the
  line once it has seen the card.
- **An ordinary library needs a case too.** With serve's function always answering an error, every case
  with a folder or the file in the way stays green. `TestServeReportsTheOrphanSweepRefusalOnTheJobsCard`,
  which has neither, is what shows that a tick gets past the question.

Twelve controls on the finished change, one at a time, each failing the cases predicted for it and no
other:

- serve's function answers the folders in effect alone, as before the change (each serve case that has the
  folder in the variants directory loses both originals), or always answers an error;
- the name is not compared with the boot's file, is resolved before the read (the row that repoints it
  during the read, alone), or is let by where it does not resolve (the link that leads nowhere, alone);
- the file is read by its name; no error where the boot resolved no file; the folders in effect left out
  beside an error; an empty file taken again;
- the sweep drops the error, or refuses for the file as `libraryRoot`;
- the card's words for the file taken out.

Parts 2 and 3 of B1669 stay open.
