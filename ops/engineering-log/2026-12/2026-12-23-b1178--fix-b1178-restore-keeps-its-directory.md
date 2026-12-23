## 2026-12-23 — B1178: a restore replaces the database only in the directory it was started on

`bridge restore` notes its data directory's identity before its lock and asks the path again after the
prompt (B1167). The step that puts the snapshot's database in place then worked by path, so a path that
led to another directory by then had the `-wal`, `-shm` and `-journal` there removed. Given that
identity, the step now works through the directory itself, held open. The rule, its reasons and what
stays open are in `ops/History-rules-cli-serve.md`, its section B1178.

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

Every restore in `internal/backup`'s tests, 238 of them, was also run once given the identity of its
database's directory, through an overlay that is not in the tree: 349 of the package's 351 tests passed
and the two that are helper processes skipped, as they do by path.

### Controls

On the committed tree, each predicted before its run, each red where predicted and nowhere else:

- the removals back by path, with no comparison after the settle: the case once the settle has looked;
- no comparison after the hook before the copy: the case before the settle, by its list of steps alone.
  The comparison after the settle still refuses and no file changes, but the settle has asked for a
  database in D2 first;
- the rename back by path, with no comparison before it: the case at the sync;
- the held directory's `-wal` taken for empty: the case during the settle alone, and the table's `-wal`
  that holds a byte;
- no comparison before the epoch: the case once the database is in place;
- the opened directory not checked: the case before it is opened, where D2 was held and the staged copy's
  removal took D2's file of that name;
- the staged copy left among those the restore removes by path: the two cases with such a file in D2,
  which lost it;
- the staged copy not removed on a refusal: the four cases that refuse between that check and the rename;
- no comparison before the rename, which still goes through the held directory: the case at the sync,
  where D2 kept its files and the refusal came only before the epoch, D1's database replaced by then.
