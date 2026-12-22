## 2026-12-13 — A full restore looks at each of the database's paths before it prepares it

Branch `fix/bridge-hardening-r2`: before a full restore prepares the database in place, it looks at each of the database's paths in order, and refuses, with its cause and nothing replaced, wherever a path cannot be prepared safely or a look fails for any cause but a name that is not there; a name that is not there is passed over. Controls, predicted first, each met. Tests: `TestSettleBeforeOpen`, `TestAnUnreachablePathIsNeverAMissingFile` and `TestAnEmptyJournalIsRemovedBeforeTheRename`.
