## 2026-12-25 — B871: bridge restore says what is wrong before it asks

`bridge restore` looks at its snapshot before "Type 'yes' to continue:" (`backup.CheckRestoreSource`). In
three cases that look let the question come, or named the wrong thing. No data was at risk, since the
restore itself refuses before it writes, but the person at the terminal was misled. The rule is in
`ops/History-rules-cli-serve.md`, its section B826.

### On 30b50a84, which this builds on

- **A stop was lost.** Ctrl-C came while the look read the manifest, and the read answered all the same:
  the look answered nil and the question came.
- **A newer bridge's snapshot got the question**, and only after "yes" the words "snapshot schema v3 not
  supported (this bridge supports v2)". One whose `files` had changed shape as well was "not a recognized
  snapshot directory", exit 2.
- **A snapshot that could not be read was called no snapshot**, exit 2, with no cause: a folder above it
  that this user may not cross, a manifest this user may not read, an I/O error.

The built bridge showed each of them; the stop came while the manifest was a named pipe that was written to
only afterwards, and the I/O error from a manifest that is a link to `/proc/self/mem`. With the change it
asks nothing in these cases and exits 1, S being the snapshot as it was typed:

- "the restore was stopped while it read the snapshot S, before its prompt: context canceled; nothing was
  restored";
- "the snapshot S was written by a newer bridge (its schema is v3, and this bridge supports up to v2):
  update this bridge first, then restore again; nothing was restored", which the restore itself says too;
- "the snapshot S could not be read: read S/manifest.json: input/output error; nothing was restored".

A missing folder, a plain file, a folder named `manifest.json`, JSON that does not decode and a schema of 0
keep their line and exit 2.

### Settled on the way

- **The version is read alone, from the bytes already read, before the whole decode** (`sourceManifest`,
  which the look and the restore both ask), since a newer schema may have changed any other field.
  `readManifest` stays as it was: the listing, the prune and the orphan sweep read through it, and how
  they take a newer snapshot is another question.
- **What shows that no snapshot is there is a closed list**: `fs.ErrNotExist`, `syscall.ENOTDIR`, and a
  folder in the manifest's place. That folder is asked for with a stat once the read has failed, not by an
  error number, and on the look's worker, so storage that does not answer stays within the look's bound.
  Whatever is not on the list could not be read, exit 1: a link that leads to itself and a name longer than
  the system takes are among it, and were exit 2 before (the built bridge, on Linux).
- **On Windows a plain file on the path answers `ERROR_PATH_NOT_FOUND`**, which Go's `syscall.Errno` counts
  as `fs.ErrNotExist`, so it is still no snapshot. `ERROR_BAD_NETPATH` counts so too, so a share that
  cannot be reached is still called no snapshot there. Both were read in Go 1.27.5's source, not run.
- **A stop is asked for only where the look found nothing wrong**: an error it found says more.

### Tests and controls

`TestTheLookBeforeThePromptSaysAStopAndAFailedRead` asks the look: a stop beside a good and beside a broken
manifest, and an I/O error. `TestRestoreRefusesSchemaMismatch` asks the restore itself, with no look before
it. `TestBridgeRestoreSaysWhatIsWrongBeforeItAsks` asks the command, without and with `--yes`, its restore
replaced by one that counts its calls: none. On 30b50a84 every row is red but the stop beside a broken
manifest and the rows that keep their line. The rows without permission skip for root and on Windows.

Thirteen controls, each one edit of the committed file, given to `go test` through `-overlay` so the tree
stayed as committed, and each red where predicted and nowhere else:

- the new question about a stop taken out: the stop beside a good manifest;
- the stop put before the look's own error: the stop beside a broken manifest;
- the look refusing only a schema of 0 or less, as before: both newer snapshots, at the command;
- the version taken from the whole decode: the newer snapshot of another shape, at the command and in the
  restore;
- the restore's old words for a newer schema: both of the restore's rows;
- the restore's refusals naming where the snapshot resolves: the same two, which give it through a link, and
  the manifest that does not decode in `TestEveryAdmissionRefusalNamesTheSnapshotAsItWasGiven`;
- a failed lookup called no snapshot again: the folder that may not be crossed;
- a failed read called no snapshot again: the manifest that may not be read, and the I/O error;
- the failed read naming where the snapshot resolves: the I/O error;
- `syscall.ENOTDIR` taken out of the list: a plain file, and one above the snapshot;
- the answer of the stat for a folder left unused: the folder named `manifest.json`;
- `fs.ErrNotExist` taken out of the list: the missing folder, and the manifest not there in
  `TestTheLookBeforeThePromptReadsABusyManifestAgain`;
- a manifest that does not decode, or of schema 0, made another failure: broken JSON, `[]`, a version of
  another type, schema 0, the stop beside a broken manifest, and that last test's file that is no manifest.

### Checks

On go1.27.5, linux/amd64, as an ordinary user and with the release tags: `gofmt -l internal cmd` lists
nothing; `go vet ./...` is clean, and so is the vet of the two packages below for Windows and macOS; the
bridge builds for windows/amd64 and darwin/arm64; `make docs-check` passes. Under `-race`, every listed
test once, in shards:

| Package | Tests |
|---|---|
| `internal/backup` | 353 pass, 2 skip |
| `cmd/bridge` | 1,946 pass, 9 skip |

Each skip is a test's own there: a helper process, a case for root, for a volume that folds case or for a
system that hands ports out in sequence, or a tool that is not installed. No test of this change skipped.
Nothing was run on Windows or macOS.
