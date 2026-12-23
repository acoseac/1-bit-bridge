## 2026-12-23 — B1178: a restore replaces the database only in the directory it was started on

`bridge restore` notes its data directory's identity before its lock and asks the path again after the
prompt (B1167). The step that puts the snapshot's database in place then worked by path, so a path that
led to another directory by then had the `-wal`, `-shm` and `-journal` there removed. Given that
identity, and a database directly in that directory, the step now works through the directory itself,
held open. The rule, its reasons and what stays open are in `ops/History-rules-cli-serve.md`, its
section B1178.

### Red on 3a6bd6ab, which this builds on

Each case repoints the data directory's path, a symbolic link, from D1, the directory the restore was
started on, to D2, at one step of the restore:

- before the directory is opened, D2 holding a file under the staged copy's own name: that file replaced
  D2's database;
- before the settle, D2 holding no database and three closed files under the sidecars' names: the three
  were gone, the rename failed for want of the staged copy, and that copy stayed in D1;
- once the settle had looked, D2 holding a database whose `-wal` held a committed row: that `-wal` (4,152
  bytes) was gone, the row with it, and the rename failed as above;
- during the settle alone, D1 holding such a database: the settle answered for D2's, D1's `-wal` went,
  the snapshot's database replaced D1's, and the restore answered no error;
- at the directory's sync, D2 holding a file as in the first case: it replaced D2's database;
- once the database was in place: the new epoch was written into D2's database, with no error.

Green there and here: each step a case acts at comes once, in its order, while the path is let be; and a
restore given its directory ends as one by path does, over a healthy, a missing and a damaged database.

### Red with the directory held

With those steps going through the held directory, and nothing more, two cases were red:

- a named pipe in the directory's place as it is opened, or a link to one: the open waited for a writer,
  the restore's locks held, until the test let it go after ten seconds;
- a file made under the staged copy's name once the rename had landed: the removal meant for a copy that
  was not renamed in took it.

Green there and here: a file in the directory's place, and nothing there, each refused by the directory's
own name. The cases of a `-journal` that changes between its look and its open, and of the names in the
sync's messages, call functions that were not there, so a control is their red. The comparison of the two
directories can be red on Windows alone, as said below.

### Settled on the way

- **The opened directory is asked for its own identity, once, by a handle opened through it.** The path
  may lead back by then. While the root is open no other directory can take that identity, so every later
  look at the path is compared with the one the restore was given.
- **The two syncs differ.** The one before the rename runs the barrier a test can stand in for, and its
  failure refuses; the one after it runs the platform's own and never fails a rename that has landed, as
  `commitDirEntry`'s, so a test's barrier still hears one sync a restore. `fsutil.FsyncInRoot` serves for
  neither: it opens its name for writing, which a directory refuses.
- **On Windows a look through a root opens the entry**, where `os.Lstat` does not (read in Go 1.27.5's
  source, not run), so another process's hold could refuse a look that never failed before. The
  promotion's looks are asked again, as a read of a held file is (`atomicwrite.ReadWithRetryCtx`).
- **A damaged database in place is still replaced**, whatever its `-wal` holds: one usually lies beside
  it, and a refusal there would leave a database no restore can replace.
- **The directory is opened as `dir/.` on unix**, which the kernel refuses with ENOTDIR before it opens
  what is no directory. Five messages take their name for the directory from that open: the refused open's,
  the sync's two, that of the opened directory's own stat, and that of a `-journal` whose first byte cannot
  be read. Each names it as if `dir` itself had been opened.
- **A `-journal` under another process's lease refuses the restore.** `fsutil.OpenAsFile` opens such a file
  a second time, plainly, and that open would wait on a named pipe put there in between.
- **`fsutil.OpenAsFileIn` stands in `rooted.go`, not beside `OpenAsFile`.** The DSD qualification harness
  opens its evidence with `OpenAsFile`, so a change to `notafile.go` or `notafile_unix.go` asks for a new
  `qualificationVersion`, and all evidence taken before a new one is stale. The harness does not call the
  new open: both files stay as they were, and its two flags stand beside `OpenRoot`.
- **The database's directory and the data directory are compared by `filepath.Dir` on both sides.** A
  share's root, `\\host\share`, which only Windows has, ends in a separator there and not in
  `filepath.Clean`'s answer, so a comparison with that one sends the whole promotion by path. The table of
  such roots runs in CI only, and was vetted here. Its rows and the other table's also hold over a copy of
  Go 1.27.5's Windows `filepath`, run on Linux outside the tree, where a comparison with `filepath.Clean`
  fails the row of `\\host\share` alone.

Every restore in `internal/backup`'s tests, 239 of them, was also run given the identity of its
database's directory, through an overlay that is not in the tree: 352 of the package's 354 tests passed
and the two that are helper processes skipped, as they do by path.

### Controls

Twenty-one, one at a time on the committed tree, each predicted before its run, each red where predicted
and nowhere else, the source restored and compared after each. The first and the third combine two
changes; every other one is one change:

- the removals back by path, with no comparison after the settle: the case once the settle has looked;
- no comparison after the hook before the copy: the case before the settle, by its list of steps alone.
  The comparison after the settle still refuses and no file changes, but the settle has asked for a
  database in D2 first;
- the rename back by path, with no comparison before it: the case at the sync, and the file made under the
  staged copy's name, whose removal that rename no longer ends;
- the held directory's `-wal` taken for empty: the case during the settle alone, and the table's `-wal`
  that holds a byte;
- no comparison before the epoch: the case once the database is in place;
- the opened directory not checked: the case before it is opened, where D2 was held and the staged copy's
  removal took D2's file of that name;
- the staged copy left among those the restore removes by path: the two cases with such a file in D2,
  which lost it;
- the staged copy not removed on a refusal: the four cases that refuse between that check and the rename;
- no comparison before the rename, which still goes through the held directory: the case at the sync,
  where D2 kept its files and the refusal came only before the epoch, D1's database replaced by then;
- the directory opened with `os.OpenRoot` again: the named pipe and the link to one in its place;
- `fsutil.OpenRoot` made `os.OpenRoot(dir)` on unix: the same two, and the four kinds of
  `TestOpenRootRefusesWhatIsNotADirectoryWithoutWaiting`;
- the `-journal` opened with the root's own `Open`, what was opened still checked: the named pipe put
  there, and the file under a lease in `TestOpenAsFileInRefusesAFileUnderALease`;
- the opened `-journal` not compared with the one looked at: another file put there;
- the opened `-journal` not asked whether it is a regular file: the named pipe, refused as a change;
- no last look at the `-journal`'s name: the link to the file looked at, which had another name by then;
- the staged copy's removal left armed after the rename: the file made under its name;
- the sync's two errors given the root's own name: both rows of
  `TestARootsSyncNamesTheDirectoryAsItWasGiven`;
- the refused open's error left with `dir/.`: all four rows of what is in the directory's place, and the
  same four kinds as above;
- an empty name opened like any other: the last check of `TestOpenRootRefusesWhatIsNotADirectoryWithoutWaiting`,
  since its `/.` is the filesystem's root;
- the opened `-journal` left nonblocking: `TestOpenAsFileLeavesTheFileItOpensBlocking`, through a root;
- a `-journal` gone between its look and its open taken for one not there: the row that leaves nothing.

### Checks

On go1.27.5, linux/amd64, as an ordinary user: `gofmt -l internal cmd` lists nothing; `go vet ./...` with
the release tags is clean, and so is the vet of the four packages below for Windows, macOS and 32-bit
Linux (386 and arm); `make build-all` builds every platform; `make docs-check` passes, and so does
`scripts/qualification-version`, the version unchanged. Under `-race`, every listed test once, in shards:

| Package | Tests | Subtests |
|---|---|---|
| `internal/backup` | 352 pass, 2 skip | 21,192 pass, 1 skip |
| `internal/manifest` | 1,618 pass, 4 skip | 2,331 pass, 2 skip |
| `internal/fsutil` | 114 pass, 4 skip | 183 pass |
| `internal/atomicwrite` | 98 pass, 5 skip | 134 pass, 4 skip |

`cmd/bridge`'s tests of restores and backups, without the detector: 119 and their 195 subtests pass. Each
skip is a test's own there: a helper process, a case for Windows, for root, for a volume that folds case or
for mounts an ordinary user may not make there, or a disc image the environment has to name. No test of
this change skipped.
