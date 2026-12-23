## 2026-12-23 — B1651: an upload may go into an album folder whose name starts with dots

Since B1369 a scan walks two shapes of folder whose name starts with a dot: three or more dots and then
something else (`...And Justice for All`), and one dot and then an ASCII digit (`.38 Special`). An
upload into one was still refused: `validateSegment` (`internal/upload/paths.go`) refused a leading dot
on every segment of a path, folder or file, since a leading dot is how staging and trash hide from a
scan. So such an album could be indexed, played and trashed, and not uploaded.

- `ValidateRelPath` gives each segment its role by its place in the path alone. Every segment but the
  last is a folder and is asked `fsutil.HiddenDir`, as a scan asks it. The last is the file and is
  refused for any leading dot, as the trash refuses it (`hiddenTrashPath`), since a scan takes no
  dot-named file. An extension decides nothing (`.38.flac` can be a folder), nor does what is on disk.
  The other checks, their order and every error's words are as they were.
- `IsUnderStaging`, which only the tests ask, judges a path the same way, and now says that it takes a
  file's path.
- The folders `.5.` and `...Album ` stay refused, now by the trailing rule; until now the leading dot
  answered first.
- A data directory of the bridge's named `...state` passes by its name and is refused for what it is
  (`fsutil.ErrInDataDir`), with nothing written.
- `ValidateRelPath`'s docblock counted two calls. There are three: the create, the commit's root guard
  (`commitTargets`) and each file just before its rename (`commitOne`).
- Still refused, since a scan still passes over it: an artist's folder like `.hack`.
- The scan after an upload trimmed the folder's name first (`planScanDirs`). With `.38 Special` beside a
  folder of that name that ends in a no-break space, an upload into the second scanned the first, and
  the new track waited for the next full scan. An older fault, for any folder name; the planner now
  keeps the name as it is.

Red on 7c50fd5e, which this builds on, as predicted: `TestValidateRelPath` for the six accepted paths,
and for the reason of `.5.` and `...Album `; `TestIsUnderStaging`;
`TestAnUploadWritesNothingIntoADataDirectoryNamedLikeAnAlbum`, refused there for its dot;
`TestAnUploadIntoAlbumFoldersWhoseNamesStartWithDotsIsIndexedAndRestored`; and
`TestASessionTakesAlbumFoldersWhoseNamesStartWithDotsAndNoDotNamedFile` beside the albums. Red on the
branch before the planner's change: `TestAnUploadsScanReadsItsOwnFolderNotItsNeighbourWithoutTheSpace`,
which scanned the neighbour and indexed its file instead of the uploaded one. Green before
and after: every other refused name, each now with its exact words; `FuzzValidateRelPath` over its
seeds; `TestCommitRevalidatesPathsFromDisk`; and a session of one dot-named file alone.

Controls, each red as predicted: the blanket refusal back; the file judged by `HiddenDir` too; the
folder's half of the dot check removed, under which a commit moved a file into `.bridge-trash`;
`IsUnderStaging` refusing every leading dot; the trailing rule removed; and `commitOne` using the stored
path unchecked, which moved a file into `.bridge-trash` too, so that check alone refuses a declaration
changed on disk to a hidden folder.

Compared once, not committed: the validator before and after, over 3,986,285 paths (every name of up to
six characters from a small alphabet, random paths, deep and long ones). A path with no folder of the
two shapes answers with the same bytes and the same words. One with such a folder answers as the same
path with that folder's first dot made a letter. Of 579,194 folder names, the 212,203 taken are exactly
those `HiddenDir` lets through and no other check refuses.
