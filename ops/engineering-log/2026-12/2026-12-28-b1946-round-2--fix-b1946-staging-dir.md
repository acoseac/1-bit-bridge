## 2026-12-28 — B1946: a mark of the upload in its library, and one place for a session

The first version of `upload.stagingDir` is recorded in `2026-12-28-b1946--fix-b1946-staging-dir.md`, beside this file.
This is what it let through, and what closes it. The rules are the B1946 lines of `admin-console.md` and
`config-lifecycle.md`, with their long forms.

### What went wrong before

- **A file could land on a bare mount point.** The commit asked B776's guard before each copy, and the guard goes by what
  the index and the folder hold. An empty folder with nothing indexed is what a new library looks like, so it passes. A
  new library's volume went away after the first of three files: the other two were copied to the mount point and reported
  as committed, and their parts were deleted.
- **A copy can end after its disk is gone**, since an open file outlives a lazy unmount. The copy ended well,
  `os.MkdirAll` made the album's folder on the bare mount point, and only the rename failed. From then on that folder had
  content, which the guard takes for the library, and the next file was committed there.
- **A session was looked for again at every step.** The search kept only its root. Each later step looked for the folder
  once more, and took any error but "not there" for the staging folder. Beside a staging folder that could not be read, a
  half-sent upload in the library read as empty and took no further piece. The other way round, a create whose folder went
  before the manifest was in it wrote the manifest into the library, as an upload nobody had asked for.
- **A list left out what it could not read.** The console takes a list for all there is, so an upload in that place could
  no longer be resumed.
- **There were three ways past the settings' check.** The console asked the live config, while its save merges what
  another writer has changed in `bridge.yaml`: a root was added and the renditions moved over an upload folder set
  meanwhile, a rendition was unlinked on the way, and the next start would have refused the file. `bridge library add`,
  `bridge library remove` and `bridge output dac bind` wrote the `BRIDGE_UPLOAD_STAGING_DIR` of their shell into the file,
  which a release from before the setting refuses. And a public bridge starts over a library root that is a link to
  nothing: the folder the start made was what the link led to.
- **A copy whose name was taken deleted the file that had it**, and a copy that had failed was still synced.

### The mark

A create leaves a small file in the root's own `.bridge-upload/`, `.begun-<session>`, that holds the time the session was
created. It says that this folder is the one the upload was begun for. The commit asks for it at its start, after the
guard. Without it the whole commit is refused as the guard refuses (409 `root_not_mounted`), and the session stays. It
asks again for each file, before the copy, and after the copy right before the album's folder is made. That file then
fails, and nothing is made. The words of a refusal can only guess at the reason. The bridge's log has the error that kept
the mark from being read, so a folder it may no longer enter is told from a volume that is away.

- **Why not the number of the device:** it changes with a remount and a restart, and an upload should go on after both.
- **It is written before the manifest and removed after the session**, so no session that can be found is without one. A
  create that fails takes it back.
- **The sweep does not look for a mark's session.** Two roots can be two names of one folder, each with a part of its own
  in the staging folder, and a staging disk that is away looks like an empty one. A mark goes by its age alone, a day after
  the longest life a session has. The time in it counts, since a copy of the library or a restore changes the file's. A
  mark whose age cannot be told stays (`TestAMarkThatCannotBeLookedAtStays`): it was read as one of year 1 at first.
- **A session that lies in the library** has no mark and is asked for none: its parts go away with the volume.

### What the mark does not show

- **That the volume was there when the upload began.** It shows that the library changed since. A new, empty library whose
  disk is away at the create gets its mark on the bare mount point.
- **A disk that goes between the last look and the making of the folder.**
- **A volume nested in the library.** The guard alone covers that one, as before.

### For a bridge without the setting

A commit is the rename it was, and no mark is made or asked for. Three things are different there too. A library that
cannot be read hides no upload of another. An upload's manifest and a chunk's progress go only into a folder that is
there, so a chunk that ends after its upload was discarded is not acknowledged and brings no folder back. And the sweep
leaves a file named as a mark alone until its age, since the setting may have been on before.

### Measured

Red first: 22 new cases and one that got a stricter look at the data directory failed on the first version, each for the
reason above; the 44 others of this change passed. `TestACopyThatFailedIsNotSynced` came with the change itself and fails
on the first version too, with two copies synced. The case of the mark without an age, and the look into the log for what
kept a mark from being read, failed before their own fixes.

Each of these changes, made alone in the finished code, failed the cases that were predicted for it and no other:

| Change | What failed |
|---|---|
| The mark is not asked for after the copy | `TestACopyThatOutlivesItsVolumeMakesNoFolder`: the album's folder is on the bare mount point |
| The mark is not asked for before the copy | `TestNoCopyIsMadeOnABareMountPoint`: three copies are begun, where one may be |
| The commit does not ask at its start | `TestACommitWithoutItsLibraryIsRefusedWhole`, its like at the console, and `TestACommitIsRefusedOnceTheLibrarysStagingFolderIsCleared`: each file fails by itself, and the session is over |
| The sweep removes a mark whose session is not in its root's part | `TestASweepKeepsTheMarkOfASessionItDoesNotFind` in its three states, and `TestAMarkGoesByItsAgeAlone` in three |
| The mark goes with any folder of the session's name | `TestAFolderLeftInTheLibraryTakesNoMarkWithIt`: a live session has lost its mark |
| The session's folder is looked for again | `TestASessionInTheLibraryGoesOnBesideAnUnreadableStagingFolder`, both cases |
| The merged file is not asked for the overlap | `TestARootAddedOverAnUploadFolderSetSinceWipesNothing` and `TestARenditionsMoveOverAnUploadFolderSetSinceIsRefused`: both are taken |
| A writer beside the bridge does not put the file's folder back | `TestACLIWritersSaveKeepsTheUploadFolderTheFileNames` and `TestAWriterKeepsTheUploadFolderTheFileNames`: the shell's folder is in the file |

In the cases of the mark the guard is the scanner's own, over a real index, and the volume goes away by a rename that
leaves an empty folder in its place.

The built bridge was also run on Linux over a library that is a mount of its own (rclone through FUSE), and the mount was
taken away under it:

| When the volume went away | The first version | Now |
|---|---|---|
| 41 of 600 MiB into the second of four files, nothing indexed | the second failed; the third and fourth were committed onto the bare mount point | the second, third and fourth failed; the mount point stayed empty |
| The same with a track in the index | the same | the same, the third and fourth refused by the guard |
| Before the commit of two files, nothing indexed | both were committed onto the bare mount point | 409; with the volume back the same upload landed both |

Once the volume was mounted again and the bridge restarted, the half copy was gone, and the failed files landed when they
were uploaded again.

One option of such a mount does not go well with the mark. With its folder cache set to zero (`--dir-cache-time 0`), rclone
left a file it had just taken out of sight for some seconds, in five of six runs. A commit in that time was refused, its
upload stayed, and a second commit landed it. With the default it did not happen in five runs.

### Moved for the budgets

A second entry of `config-lifecycle.md`, "a DEFAULT splits the halves too", went to its History file word for word, a
pointer in its place.

### Left as it is

- A commit that fails still ends its session.
- An overwrite finished after a crash calls a file failed where the killed commit had landed it and removed its part.
- While any commit copies, stray files wait for the next sweep.
