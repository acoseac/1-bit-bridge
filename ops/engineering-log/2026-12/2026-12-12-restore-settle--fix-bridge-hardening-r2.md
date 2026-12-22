## 2026-12-12 — A full restore prepares the database it replaces

Branch `fix/bridge-hardening-r2`, on main `295c9dd4`: before the snapshot's database is renamed over the one in place,
the restore prepares that one so that what it committed stays recoverable if the rename fails, and goes on only once
nothing it needs is left outside the database file. A database SQLite calls damaged (CORRUPT, NOTADB) is replaced
unprepared, with a warning; any other failure refuses before the rename. Controls, predicted first, each met. Tests
(hooks: `manifest.SetSettleHooksForTest`): `TestARestoreOverAnUnfinishedWriteYieldsTheSnapshot`,
`TestASettleThatFailsLeavesTheOriginalSetByteIdentical`, `TestARefusalNamesOnlyWhatThisRestoreWrote`,
`TestAFailedPromotionKeepsTheOriginalRecoverable` and `TestARestoreOverNoOrADamagedDatabaseRestores`.
