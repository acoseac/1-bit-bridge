## 2026-12-12 — What a full restore checks before its rename, and what its refusal names

Branch `fix/bridge-hardening-r2`, on main `295c9dd4`. Before its rename, a full restore refuses wherever it cannot
safely prepare the live database or a file beside it, then syncs their directory (`atomicwrite.SyncDirectory`; Windows
gives no barrier), refusing where that fails. A failed rename names what was written before it, a damaged database is
warned of once replaced, and a landed seal counts as written. Eleven controls, predicted first, each met. Tests:
`TestThePromotionSyncsTheDirectoryBeforeTheRename`, `TestADirectorySyncThatFailsRenamesNothing`,
`TestAFailedRenameNamesWhatTheRestoreWrote` and `TestTheJournalVerdict`.
