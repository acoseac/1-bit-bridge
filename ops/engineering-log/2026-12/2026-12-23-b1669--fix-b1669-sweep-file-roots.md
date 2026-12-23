## 2026-12-23 — B1669: the background sweep counts the settings file's own library folders

`2026-12-23-b1658-round-3--fix-b1658-library-in-variants.md` left one way open and measured it: with
`BRIDGE_LIBRARY_ROOTS` set, a folder the console adds inside the variants directory is in the settings
file alone after the next start, and the first tick of the background sweep unlinked both files in it.
Serve now gives the sweep what `--gc` asks over, and a tick refuses while the file does not read. The
rule, its reasons and its residuals are in `ops/History-rules-jobs.md`; what the work settled besides:

- **A refusal alone shows nothing.** Through serve, over 2 rows and 40 stranded files, the tick refused
  before the change too, as `massOrphans`, a question it comes to only once it has found no library folder
  in the way. So the cases ask for the kind `libraryRoot` and for the reason, which names the folder or
  the file.
- **An empty file is an error.** `libraryLayoutIn` took one for a file that names no folder. The loader
  refuses it before any `--gc` comes that far, and to the sweep it would have hidden every folder that
  only the file had named.
- **The file is decoded, not loaded.** One that the next start would refuse for another setting still
  names its folders, and the sweep counts them.
- **The Jobs card hears of a refusal before the log does**, so a case that reads the reason waits for the
  line once it has seen the card.
- **An ordinary library needs a case too.** With serve's function always answering an error, the cases of
  a file that does not read stay green, and the planted folder's fail by their reason alone.
  `TestServeReportsTheOrphanSweepRefusalOnTheJobsCard`, which has no folder in the way, is what shows that
  a tick gets past the question.

Five controls, each failing the cases predicted for it: serve's function answering the folders in effect
alone, and one always answering an error; the sweep dropping the error; an empty file taken again; and
the clause about the settings file taken out of the Jobs card's sentence.

Parts 2 and 3 of B1669 stay open.
