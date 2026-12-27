## 2026-12-27 — B1806: after a folder is renamed on Linux, changes in its subfolders are still noticed

With the library watcher on (it is off by default), every folder on Linux has an inotify watch of its own. A rename moves
the folders, and the kernel's watches go on following them. fsnotify names an event after the path it recorded when the
watch was added. The rule is in `.claude/rules/scanner.md`, with the watcher's others, and its long form is in
`ops/History-rules-scanner.md`.

### On 3543ab79, which this builds on

`Artist/Album` is watched, and `Artist` is renamed to `Artist Renamed`.

- **A track dropped into `Artist Renamed/Album` was not noticed.** The Create of the new name asked for a watch on each
  folder again, and the kernel answered with the watch it had. fsnotify then kept its old record, path included. So the
  track's event named `Artist/Album`, and the bridge scanned a folder that was no longer there. The track came in with
  the next full scan, up to six hours later by default. That scan left the watch as it was, so the next track waited as
  well, until a restart.
- **A track put straight into the renamed folder was missed in 6 of 20 runs.** Where the new watch was asked for before
  fsnotify's reader had handled the kernel's note that the folder itself moved (`IN_MOVE_SELF`), the answer was the old
  watch, and the reader then removed it.
- **A folder moved out of the library left its subfolders' watches behind**, so a change in them, outside the library,
  still asked for a scan.

### Settled

- **On Linux a Rename releases every watch at and under the name it carries** (`releaseRenamed`), before the Create that
  follows is handled. That Create then watches every folder afresh, under its new path.
- **The order is safe for a move between folders that are watched**, which was read in the source of the fsnotify the
  bridge pins (`go.mod`'s replace, `backend_inotify.go`). The kernel notes that the folder left, then that it came, then
  that it moved itself. That order is the kernel's, and fsnotify's source cannot show it. fsnotify sends the first as the
  Rename and the second as the Create. Its events channel has no buffer, so before the loop has dealt with the Rename its
  reader can neither send the Create nor reach the note behind it. It drops a note for a watch that is gone.
- **The release runs in a goroutine that ends with it, and the loop waits for it, receiving fsnotify's errors but no
  event.** The reader handles `IN_MOVE_SELF` with fsnotify's lock held. Where the folder has been moved out and deleted
  since, the removal of its watch fails, and the reader sends that error with the lock still held. The loop is the only
  receiver, so a loop that made the release itself would wait for that lock for ever.
- **Whether the folder itself is still watched is not asked first.** For a folder moved out the reader may have removed
  that one watch already, and its subfolders' would stay.
- **Nothing else is new**: no field, map, timer, setting or log line, and fsnotify's fork is as it was. macOS keeps an
  account of its own (`accountEvent`), and Windows refuses such a rename while the folders are watched.

### What it costs

The pass over the watches is also made for a renamed file, as when a tag editor saves a song. It was measured with
programs that are not committed, on a real watcher over 20,001 folders and without the race detector. One pass took 0.8 ms
(the middle of 101), and the release of an artist's 20 watches 1.1 ms (the middle of 51).

The same library, with a program that renames files one after the other:

| Files | Speed | Before | Now |
|---|---|---|---|
| 5,000 | 1,000 a second | all noticed | all noticed |
| 10,000 | 2,000 a second | all noticed | all noticed, the last after 5 s |
| 8,000 | as fast as it can | all noticed | all noticed, the last after 8 s |
| 10,000 | as fast as it can | all noticed | 1,323 not noticed |
| 20,000 | as fast as it can | all noticed | 11,339 not noticed |

The kernel keeps 16,384 events for the watcher and drops what comes after, which the bridge logs as an fsnotify error.
What was dropped waits for the next full scan. A library with fewer folders has a shorter pass.

### Left as it was

- **A folder moved into one made or renamed a moment before**, whose own Create still waits. That Create is handled first, and the
  walk it starts is answered with the old watches. No Create of the moved folder ever comes, so once the Rename has been
  handled nothing watches it again. Until a restart, a change in it waits for the next full scan, as before.
- **A library folder nested in the renamed one.** Its watch goes with the rest, and the next check of the roots' own
  watches finds that, looks at it again and holds it. Before, the same check found it by the folder's identity.

### Tests and controls

Six tests are new, with twelve cases. Before each drop they wait until the rename's events have been handled, the scans
these asked for have ended, and the folder is watched under its new path. So the rename's own scan can't bring the track
in.

Three are red on 3543ab79:

- `TestTracksDroppedIntoARenamedFolderAreIndexed`: into an album of the renamed folder, two folders down, and under a
  linked root in 20 of 20 runs; straight into the renamed folder in 6 of 20, a race, which proves nothing where it passes;
- `TestARenameReleasesTheWatchesUnderTheOldName`: as the folder above reports the rename, and for a name with a doubled
  separator, as a root of `/` sends it;
- `TestAFolderMovedOutOfTheLibraryIsNotWatched`.

Three pass there too:

- `TestARenameLeavesTheOtherWatches`: a folder whose name begins with the same letters, and a file renamed over a song;
- `TestTheWatcherHoldsARootNestedInARenamedFolder`;
- `TestTheReleaseOfARenamedFolderEnds`, about the release alone: while fsnotify has an error to send under its lock, and
  once fsnotify has closed.

Nine controls, each one edit of the committed `watcher.go`, taken back once its tests were built, with every case run eight
times. All were red in the cases written down before the run and nowhere else:

- the release left out: all seven cases of the first three tests, the race in 5 of 8;
- the named folder alone released: the same, without the race's;
- what is under it released, but not the folder: both cases of the second test, and the race in 6 of 8;
- names compared without the separator: the folder whose name begins with the same letters;
- the release made on the loop: the loop never came back, and the test gave up at its bound of 20 s;
- the name not cleaned: the doubled separator;
- whether the folder is watched asked first: the folder moved out, and the loop that never came back;
- a closed error channel read again and again: that case;
- the loop not waiting for the end of the release: four cases, in 2 to 7 of 8 runs.

### Checks

On go1.27.5, linux/amd64, with the release tags: `gofmt -l` lists neither Go file, `go vet ./...` is clean, and so is
`go vet ./internal/manifest` for macOS and Windows. The whole of `internal/manifest` passes with the race detector: 1,668
tests, of which four skip (three helper processes, and a test that needs real SACD images). The new tests passed 20 times
over. Nothing was run on macOS or Windows, and no installed bridge was tried.
