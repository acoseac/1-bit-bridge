## 2026-12-24 — B1669 part 3: a neighbour of the data directory is not taken for it by case

A clean-up of the renditions refuses while a library folder and the variants directory overlap, but for a
data directory inside a library folder that the scan passes over. The exception asked by path whether the
variants directory lies in the data directory, and that comparison folds case where the disk seems to
(`fsutil.IsUnderAny`). On a Linux disk that tells case apart, a link `DATA` to a data directory `data` makes
the disk look as if it folded case. A variants directory that leads into a neighbour `Data` then counted as
lying in `data`, although the scan indexes the neighbour, so an original recording there could be deleted.

The exception now also needs the variants directory to lie in the data directory by identity (`liesIn`)
where the data directory is there. One that is missing keeps the answer it had: it holds nothing to delete.
The rule and its reasons are in `ops/History-rules-jobs.md`.

`TestANeighbourOfTheDataDirectoryIsNotTakenForItByCase` failed on Linux (ext4) without the change: the
question answered "". A disk that folds case skips it. It also asks for a folder of the data directory
itself, which stays excepted.

The other half is a sentence in the README. A clean-up knows only the library folders the settings name, so
a folder taken out of `bridge.yaml` by hand is no longer asked about, before a restart as after it. The
README now says to move one's own recordings out of the renditions directory first.
