## 2026-12-29 — B1829: upscaled copies go to folders every drive takes

An owner's bridge runs on Linux, with the music on ext4 and the upscaled copies on a FAT32 or exFAT drive. Such a drive
refuses a folder called `A:B`, so every song of an album in one failed, and after the third failure the bridge left
those songs out for 30 days. It stores a folder called `R.E.M.` as `R.E.M`, and a clean-up then took the live copies in
it for leftovers and deleted them. The rule is in `.claude/rules/jobs.md`, after the entry on
`integrity.KnownSidecarKey`. The reasoning, and what such drives do with a name, is in its long form,
`ops/History-rules-jobs.md`.

### On 7d82be48, which this builds on

- **The song's file name was made safe for such a drive, and the folders above it were not**, because the library's
  filesystem takes them. The drive with the copies is another one. The render failed at its `mkdir`, and
  `bridge variants move` left the same albums behind.
- **A clean-up compares names.** The row named the folder as the bridge had written it, and the walk named it as the
  drive held it. `KnownSidecarKey` took those for two folders, so `bridge upscale --gc`, the background sweep and
  `bridge analyze --gc` unlinked files that still opened by the path their row records.

### Settled

- **One function answers for every drive, without a look at the one in use** (`transcode.VariantSidecarPath`). If it
  asked the drive, one library would have two layouts, and a tree of copies could not go from one drive to another. The
  price is that such a folder gets another name on ext4, APFS and NTFS too, where its own name worked.
- **The changed name ends in a hash of the name as the library has it.** That keeps `A:B`, `A?B` and `a:b` apart, on a
  drive that folds case too. A name that ends in `~` and eight hex digits already is changed as well, or a real folder
  `A_B~5a33e15d` would get the copies of `A:B` beside its own.
- **Copies made before stay where they are.** Each is found by the path its row records, and whether a song has its copy
  is asked of the row, so nothing is rendered again because the canonical path changed. `bridge variants move` to the
  directory in use gives them their new folders, and nothing does that unasked.
- **The layout before is looked at last**, after the recorded path and the canonical one, and only where nothing is at
  either. An owner can copy the whole tree to another drive and point the setting at it. The rows then name the old
  place, and the files stand in the new one, in folders named as before. The clean-ups know that path too, or they would
  delete the files before anybody asked for one.
- **Both end once the row records the new layout.** The song has been rendered since then, and its older file is a
  leftover like any other. Protected for ever, it would never be cleaned up.
- **An adoption writes only over the path it read.** `bridge upscale --gc` judges every row first and adopts at the end.
  A render that ended in between wrote the same path as the adoption. With two layouts the paths differ, and the row
  would have gone back to the older file.
- **The key still has to drop the dots and spaces at a name's end**, though no folder of a new copy has any: a row keeps
  the path it was written with, and a waveform's folders keep the library's names.
- **The strikes stay.** They don't say why a render failed, so clearing them all would bring back songs that are really
  broken. `docs/docker.md` says what to press.

### What else is different

- `LocateSidecar` answers with the path the file stands at, since every adopter writes that path into the row.
- `UpdateVariantSidecarPath` answers `ErrVariantChanged` for a row that is gone too. It was `sql.ErrNoRows`, and no
  caller told the two apart.
- `bridge upscale --gc` names each row it left alone because it had changed, and counts it with the ones its delete
  leaves alone for that reason. The background check counts it the same way. Neither takes it for a failure.
- A row that changes while `bridge variants move` copies its file is an error now. Both files stay, the command ends in
  1, and the next run goes by the row as it is then. Before, the move overwrote what the render had recorded. The row's
  own update could not keep the files: it comes after them, and a render's new copy goes to the very path the old one
  would move to. So the row is read again just before a copy takes its final name.
- `bridge variants move` finds a tree that was moved by hand first, in folders named as the library's. The row is
  pointed at the file it found, and then moved as any other.
- A control character in a folder's name counts as one a drive refuses.

### What stays open

- An older tree that is restored under rows which already name the new paths is rendered again. So is a tree that such a
  drive stored as `R.E.M`, once it is copied to a drive that keeps dots.
- Two folders whose names differ in case alone are one folder on such a drive, as before.
- The folders of the waveforms keep the library's names.
- A folder's name that is not valid UTF-8 is not made safe. A song's file name keeps its control characters, or its copy
  would be looked for at another path.
- A render writes its file a moment before its row. A move that takes the final name in between still lays the old copy
  over the new one.
- A library folder whose own name ends in the hash that another folder's name gives still has its older copies where the
  other folder's new ones go.
- Two first plays of one moved song at the same moment can log a warning that the adoption failed: the second one finds
  the row changed. The song plays.

### Tests

18 new tests, in `internal/transcode/sidecar_folders_test.go`, `internal/integrity/previous_layout_test.go`,
`internal/manifest/update_variant_sidecar_test.go` and `cmd/bridge/variants_folder_names_test.go`. An ordinary drive
refuses no folder, so a file stands in the tree of copies where the folder would be under its own name. No test needs a
mount, root rights, sox or ffmpeg.

Twelve were red before the fix. The other six can't be:

- `TestACopysPathIsAsItWasWhereEveryDriveTakesItsFolders` pins what must not change;
- in `TestATreeMovedUnderThePreviousLayoutIsKnownAndFound`,
  `TestADownloadServesACopyOfATreeMovedUnderTheLayoutBefore` and `TestACopyUnderTheLayoutBeforeIsNotRenderedAgain` the
  copies stand under the layout that was still in use;
- `TestTheWriterTheMoverAndTheChecksNameOnePlaceForACopy` asks three callers that shared one function already;
- `TestUpdateVariantSidecarPathKeepsARowThatNamesAnotherPath` passes a parameter the function did not have.

Of the older tests, `TestUpdateVariantSidecarPathMissingRow` expects the new answer. The others that call the update, or
stand in for the reconciler, follow the new signatures, and the helper `runOneVariantSweep` was split in two, so that a
test can pass a reconciler of its own.

### Controls

15 controls, each a change to a copy of one committed file that go's `-overlay` put in its place, so the tree never held
one. What each should turn red was written down before it ran, and all of them did:

- the folder's name as it is: the layout, the render and the move;
- the hash made from the changed name; a final dot or space let through; a name that ends like a changed one let
  through; no limit of 255 bytes: the layout;
- the layout before not looked at: the moved tree and the download; looked at ahead of the canonical path, or although a
  file of another size stands there: the order of the look;
- the layout before not known to the clean-ups: the moved tree;
- the condition on the recorded path left out of the look, or out of the known set: the leftover of a new render;
- the key with the dots and spaces at a name's end: the three clean-ups;
- the recorded path left out of the update's condition; a changed row counted as a failure by `bridge upscale --gc`, or
  by the background check: the adoption beside a render.

Three more, after the review, each red in its one test: the row not read again before the final name; the tree moved by
hand not looked for; control characters let through.

### Checks

On Linux with go 1.27.5 and the release tags:

- under `-race`, `internal/fsutil`, `internal/transcode` and `internal/integrity` whole: they pass;
- under `-race`, `internal/analyze`: `TestShortClips/itunes-cut60` fails with the sox of the host, which is SoX_ng, and
  fails alike on 7d82be48. Every other test passes;
- under `-race`, `cmd/bridge` whole, in twelve parts with each test in one of them: 2,107 tests, 5,427 pass with their
  cases, and 9 skip, for want of root rights or of a volume that folds case;
- the new tests twenty times over under `-race`: they pass;
- `internal/manifest`, `internal/admin`, `internal/api` and `internal/doctor`, whole: they pass;
- `go vet ./...`, also for 32-bit Linux, and `go vet` of `internal` and `cmd` for Windows and macOS, gofmt,
  `scripts/qualification-version` and `make docs-check`: clean;
- the path arithmetic of the new tests over Go's own Windows path functions, compiled on Linux: it passes, and is red
  with a key that splits a path at `/`, and with a recorded path compared from a `/`;
- `bridge variants move` to the directory in use, by a test that is not committed: two copies went to their new folders,
  the one in a clean folder stayed, and a second run moved nothing.

`make test` and `make build-all` were not run.

After the review's corrections, merged with main at 6bce12477, on a Mac with go 1.27.1:

- under `-race`, `internal/fsutil`, `internal/transcode` and `internal/integrity` whole, and the tests of `cmd/bridge`
  and `internal/manifest` that touch a copy's path, its row, the move or a sweep: they pass;
- `go vet` for Linux, Windows and macOS, gofmt and `make docs-check`: clean.

**On real drives**, a FAT32 and an exFAT image mounted by Linux 7.0, by tests that are not committed. The code before
this change fails every case on both, and this one passes them all.

| Case | Before | Now |
| --- | --- | --- |
| a render into 20 folders, under an artist whose name holds a colon | all 20 refused | all 20 written at the first go |
| `bridge upscale --gc` over copies made before | 2 of 3 live copies deleted on FAT32, 3 of 5 on exFAT | all kept |
| `bridge analyze --gc` over waveforms in `R.E.M.` and `Live.` | both deleted | both kept |
| `bridge variants move` of 11 albums | 6 left behind on FAT32, 5 on exFAT; `R.E.M.` got the copy of `R.E.M` | all moved, each with its own bytes, after a sweep too |

### Not verified

Nothing was run on Windows.
