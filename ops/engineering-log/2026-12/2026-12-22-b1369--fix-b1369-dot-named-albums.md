## 2026-12-22 — B1369: album folders whose names start with dots are indexed, listed and trashed

A walk passed over every folder below its start whose name starts with a dot, from the first scanner
on. So the tracks in `...And Justice for All` or `.38 Special` were in no manifest, with nothing said,
unless a rescan was aimed at the folder itself;
`/v1/list` left the folder out, and the trash refused its paths. `fsutil.HiddenDir` now lets two shapes
of folder name through: three or more dots and then something else, and one dot and then an ASCII
digit. Rejected: a list of known names in place of the dot, since what systems, NAS firmware and sync
tools call their own folders has no end. So `.moneen.` or `.hack SIGN OST` is still missed.

- `manifest.ShouldSkipDir` asks it, and the scans, the clean-empty guard, the watcher, the doctor's
  inotify count, the upscale folder walk and the sidecar walks follow. A dot-named file is never
  indexed. A link of such a name, still not followed, is now reported like any other.
- `/v1/list` asks it before any stat, then leaves out a dot-named entry that resolves to no folder, so
  a link to such an album is listed.
- The trash asks it of a path's folders and judges the last segment by its leading dot: the root
  record beside a trashed `01.flac` is `.01.flac.bridge-root`, one dot and a digit.
- The artwork cache's three walks pass over every dot-named folder, as before: none there mirrors an
  album, and they delete files.
- An upload into such a folder is still refused.

Red on main 36326885, as predicted: `TestShouldSkipDirNamesExactlyTheDetritus`,
`TestScanner_AnAlbumFolderWhoseNameStartsWithDotsIsIndexed`,
`TestScanner_ALinkNamedLikeAnAlbumWhoseNameStartsWithADotIsReported`,
`TestWatcherWatchesAnAlbumFolderWhoseNameStartsWithDots`, `TestSidecarWalksEnterADotNamedAlbumsFolder`,
`TestListShowsAnAlbumFolderWhoseNameStartsWithDots`, its sibling for a link, and the trash's move,
sweep and root record; the predicate's own table against a stub. Green before and after: what the trash
must refuse (`TestTrashRefusesDotNamesThatAreNoAlbumFolder`), the artwork walks, and a listing, a stat
and a ranged read inside the folder.

Controls, each built and red as predicted: the old rule for everything that asks the scanner's, and for
the watcher alone; `/v1/list` by the unresolved type, and with no look at the type; the trash's last
segment judged as a folder, which listed and swept the root record too; the predicate with no look past
the dots; a file judged by the predicate in the scan; the artwork walks by the sidecar walks' rule.
