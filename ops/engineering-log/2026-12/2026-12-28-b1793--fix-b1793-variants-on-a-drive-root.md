## 2026-12-28 — B1793: a clean-up keeps the renditions of a folder that links to a whole drive

An owner on Windows keeps the converted copies ("renditions") on a drive of their own: the configured folder is a
junction or a symbolic link to the root of that drive, `D:\`. A clean-up, `bridge upscale --gc` or the background sweep
where it is switched on, took every healthy rendition for an orphan and deleted the ones older than the grace period.
Each had to be made again. The two rules are in `.claude/rules/jobs.md`, after the one on the root that a sidecar walk
resolves, and the reasoning in their long form, `ops/History-rules-jobs.md`.

### On fe4e0864, which this builds on

- **A walk starts where the folder leads and reports each path under the configured folder**, the spelling that the rows
  record. The name was the configured folder and what was left of the path with the walked root cut off as text.
- **A drive's root ends in a separator, and the cut took it along.** `D:\Artist\01.flac…` under `C:\bridge\variants` was
  reported as `C:\bridge\variantsArtist\01.flac…`, which no row records.
- **The mass-orphan check let it pass where every file had its row**: it refuses only more orphans than rows, and there
  were as many.
- **One walk serves them all**: `upscale --gc`, `optimize --gc`, `render --gc`, `analyze --gc`, the background sweep and
  the doctor's `variants-index` line.
- **The background sweep took any `.flac`**, where the three `--gc` of renditions take only a file that is named as one
  (backlog B132). With the names right, the few other recordings on such a drive would have been its only orphans, too
  few for the mass-orphan check.

### Settled

- **The inventory names a path with `fsutil.PathUnder`.** It was `pathUnder`, and names the paths of a library walk
  already, by `filepath.Rel` and a join. There is no second copy of the rule.
- **A path that is not under the walked root ends the walk with an error.** The inventory is then empty, as after any
  other walk error, and no sweep deletes a rendition or scratch it lists. (A `--gc` of renditions has purged the DSD
  render's stale scratch by then, before its walk.) The walked path in its place would read as an orphan again.
- **A file is known by the path the walk visited too**, asked after the one it is reported by (`sidecarIsKnown`). An
  owner whose folder was `D:\old` can put a junction to `D:\` in its place: the rows still record `D:\old\Artist\…`,
  which is where the walk finds the files, and neither the reported name nor the canonical path is that. Every one was
  an orphan, before this change as well. While the background sweep counted any `.flac`, one ordinary recording there
  made more orphans than rows, and it refused; with renditions alone it would have deleted them all. Asking twice can
  only make more files known.
- **The naming is a function of its own**, `reportedSidecarPath`: no test can walk a drive's root, but a test can ask
  the function about one. The walk calls it once, for scratch files and candidates alike.
- **The background sweep takes renditions only**, by the same `ConsiderVariantSidecar` as the others. Its own, wider
  test of a name is gone.
- **What a sweep unlinks is the path it walked**, as before.

### What else is different

- In any variants directory, the background sweep leaves a `.flac` alone that is not named as a rendition. The README
  and two of the sweep's log lines said otherwise, and now say what it takes.
- Its mass-orphan ratio is over renditions alone, as for `--gc`.
- A name costs about 0.3 µs more than the cut did. A walk of 20,000 renditions, as many entries as the doctor looks at,
  took 43 ms on the Linux host that ran the tests, and 34 ms with the old cut in its place.

### Tests

Six new tests. A first commit holds five of them beside the old cut, which it only moves into the new function. The four
that run on Linux were red there:

- `TestAWalkedPathIsReportedUnderTheConfiguredFolder`: the row of a walked root that ends in a separator, `/`. Its three
  other rows hold what was right already;
- `TestAPathOutsideTheWalkedRootIsNotNamed`, all four rows: each path got a name and no error;
- `TestTheInventoryNamesAWalkOfTheWorkingDirectory`, which goes through a whole walk. No test can walk a drive's root,
  so it walks `.`, which the old cut got wrong on every system: `.Artist/…`;
- `TestOrphanSidecarSweeperLeavesAForeignRecordingAlone`: the tick deleted three recordings along with the one orphan.

The fifth, `TestAWalkOfAWholeVolumeIsReportedUnderTheConfiguredFolder`, asks the function for Windows' own spellings of
such a root: a drive's, a volume's by its GUID and a share's. It was compiled here and not run.

The sixth, `TestSidecarInventoryKnowsAFileByThePathItWalked`, came with the review: three renditions recorded in a folder
of a volume, and the variants directory a link to the volume. Before `sidecarIsKnown` it was red, with all four files
listed; now only the one without a row is.

Eight older tests, and the helper that fills their folders, write files named as renditions now, since the sweep takes
no others. Their assertions are as they were. The test of the wider rule went with it.

### Controls

Five controls, each a change to a copy of one committed file that go's `-overlay` put in its place, so the tree never
held one. What they should turn red was written down before the first of them ran. Each ran over the whole of
`internal/integrity` with `-race`. The predicted cases were red, each time, and no other:

- the old cut back in the function: the row with the walked root `/`, the four paths outside the walked root, and the
  walk of `.`;
- the old cut where the walk calls the function, with the function right: the walk of `.` alone;
- the error dropped and the walked path returned in its place: the four paths outside the walked root;
- any `.flac` for the background sweep again: the other recordings;
- the configured folder joined to the whole walked path, without `filepath.Rel`: the other three rows of the first test,
  the four paths outside the walked root, the other recordings, and the older tests of the inventory and the sweeps over
  an absolute folder, those over a linked one among them.

### Checks

On Linux with go 1.27.5 and the release tags, all passed:

- under `-race`, `internal/integrity` and `internal/fsutil` whole (681 pass; 8 skip, for want of root or of a volume
  that folds case or composes names), and the tests of these two and of `cmd/bridge` that match
  `Sidecar|Orphan|Variant|Walk|Junction|PathUnder|GC` (579 pass);
- the four new tests that run here, ten times over under `-race` (120 pass);
- the tests of `cmd/bridge` that read the tree's sources, with those of its `--gc`, sweeps and library (1137 pass), and
  the README's settings test in `internal/config`;
- `go vet ./...`, `go vet ./internal/... ./cmd/...` for Windows, and `go vet` of the three packages for macOS and for
  32-bit Linux; gofmt on the three; `go test -c` of `internal/integrity` for Windows; `scripts/qualification-version`
  and `make docs-check`.

After the review's change, on a Mac with the same go: `internal/integrity` and `internal/fsutil` whole and the tests of
`cmd/bridge` that match `Sidecar|Orphan|Variant|Walk|Junction|GC`, under `-race`, and `go vet` of `internal/integrity`
for Windows.

`make test` and `make build-all` were not run.

Go's own path code for Windows was run on Linux too, as text: its `filepath.Clean`, `Rel` and `Join`, copied from go
1.27.5's sources, under this tree's `PathUnder`. All of 281 questions, over five configured folders and eleven walked
roots, were answered right. With the old cut in its place 150 were not.

### Not verified

Nothing was run on Windows, and no drive's root was walked. CI's Windows check runs the whole of `internal/integrity`,
the new test there among it. What a volume that is mounted in a folder and has no drive letter resolves to was not
measured.
