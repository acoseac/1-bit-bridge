## 2026-12-23 — B1669 part 2: a data directory the disk spells another way is no exception

A clean-up of the renditions refuses while a library folder and the variants directory overlap, but for a
data directory inside a library folder, which the scan passes over by its name. The exception took that
name as the settings spell it. A Mac's disk opens `Café` whether its accent is composed or decomposed, so
the settings can hold one and the disk list the other. The scan then does not know the folder as the data
directory and indexes it, and the exception said that it does not.

On a Mac's disk (APFS), before the change, with the data directory in the other spelling than the disk's,
the question answered "" (no overlap) for each of three layouts: a folder above the data directory
decomposed on disk, the same composed on disk, and the data directory's own name. Now each part of its path
is spelled as the folder above it lists it (`fsutil.Speller`), and the scan's own comparison decides
(`scanPassesOver`). The rule and its reasons are in `ops/History-rules-jobs.md`.

The case asks the scan's comparison itself for the folder as the disk lists it, so the two answers cannot
part. A disk that takes the two spellings for two folders skips it, a Linux one as a rule, so it runs on
the macOS machine of CI.

Negative controls, each alone: the name as the settings spell it (the three layouts fail); a name that
cannot be listed read as the configured one (the case of the folder that refuses to list its names fails);
a name that went missing believed without asking for the folder again (the case of the folder that is back
fails).

Part 3 of B1669 stays open: a folder taken out of the settings file by hand while the bridge still serves
it.
