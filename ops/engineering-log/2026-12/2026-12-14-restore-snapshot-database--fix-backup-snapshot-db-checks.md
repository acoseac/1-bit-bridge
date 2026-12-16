## 2026-12-14 — A full restore takes the snapshot's database only as its manifest records it

Branch `fix/backup-snapshot-db-checks`: before its first write, a full restore refuses, with its cause, a failure of the
snapshot database's version read or of its stat but `fsutil.NotThere`, and a stat that disagrees with the version's
read, finding a database where that read found none or none where it found one; its staged
copy is refused and removed where it holds no bytes or, where the manifest records a baseline
for it, another size or SHA-256 than that baseline, in that order. The version's open goes through
`atomicwrite.ReadWithRetryCtx`, whose retry `internal/atomicwrite`'s tests cover. Controls from the committed tip, each
predicted before any ran (one prediction corrected first), of the three tests' 13 leaves: the database's checks taken
out (the copy's, the version read's refusal, the agreement, the open's retry), 9 red, the eight refusals and the
token-store case; the stat's absence read as `fs.ErrNotExist`, whole or either half, the unreachable stat's test alone;
no agreement, its row; the version read's failures read as absence, its row, refused by the agreement in other words; no
no-bytes case, the two empty databases; no size case, the two size rows and the token-store case; no SHA-256 case, the
two SHA-256 rows; the refused copy kept, the seven refusals of a copy, for the staging file left. Tests:
`TestRestoreNonNotExistStatErrorPreservesLiveWAL`, refused at its stat by a link loop made once the version's read has
answered, and `TestARestoreTakesTheSnapshotsDatabaseOnlyAsItsManifestRecordsIt`,
`TestARefusedDatabaseTakesTheCopyStagedBeforeItWithIt` and `TestAnUnreachableSnapshotDatabaseIsNotAnAbsentOne`
(`SetStatSnapshotFileForTest`), each refusal held to its words, no first write, the live set unchanged and no staging
file left, and each restore let through held to what it leaves of the live files. Later runs, 20 of 21 as predicted (the
version's read predates the branch, so its hook ran with the database's checks taken out), failed what each control
aimed at: the agreement either way, the hook's removal, each live file kept or replaced, and the stat's loop.
