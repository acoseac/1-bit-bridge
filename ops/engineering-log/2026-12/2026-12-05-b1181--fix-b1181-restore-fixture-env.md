## 2026-12-05 — B1181: cmd/bridge's fixtures meet no inherited BRIDGE_ variable

### The defect and the fix

`config.Load` takes every `BRIDGE_*` override over the YAML it reads, so a test that wrote a config and ran
`restoreCmd --config <fixture> --yes <snapshot>` (`TestAFreeLockLetsRestoreProceedOnAnEphemeralAdminPort`) followed an
inherited `BRIDGE_DATA_DIR`: with that installation stopped and its locks free, the restore replaced its database and
answered success, while `bridge.yaml` went to the fixture's own path. `TestMain` now unsets, past its early dispatches and
before any fixture, every name that starts with `BRIDGE_`, exactly on Unix and upper-cased on Windows, unknown and empty ones
included (`sweepBridgeEnv`). The fingerprint stand-in, the data dir holder and the fresh-process prune select their child by
`CMDBRIDGE_TEST_` keys. The three opt-ins are held at the start and read through `optIn`, which asks the original name once
`m.Run` has started; the export's no-provenance test passes its empty destination itself.

### The proof (Linux amd64, Go 1.27.3), each leaf alone, every run from a launcher that drops inherited BRIDGE_ names

`TestRestoreFixtureEnvironment`, predicted in writing at 0fa2fce5 (the base 2a83029d and the test), then run at 6e179235:
- `inherited_data_dir`: a child test process given only `BRIDGE_DATA_DIR` naming a stopped installation D, and A's config and
  snapshot, prints its marker once the restore answers `Restore complete`. Base: red, first "decoy database changed: 425984
  bytes, 430080 before the restore", then "decoy database identity changed", D changed at `data/bridge.db` and
  `data/server.lock`; a copy of D's database held the captured row and not the decoy, and A's live database lacked the
  captured row. Fix: pass, D's bytes, handle identity and whole tree unchanged, the captured row back in A.
- `namespace`: base red, first "effective TLS cert path differs from fixture", then the key path, the admin address and the
  four injected names present; the two unrelated entries (a value holding `=`, a mixed-case prefix on Unix) kept. Fix: pass.
- `retired_fingerprint_key`: base red, "selected leaf marker missing" (exit 2, the stand-in before `m.Run`). Fix: pass.
- `test_owned_child_override`, a test's own `BRIDGE_DATA_DIR` through a run-as-bridge copy's restore: pass at both.
The launcher's preflight gave it a backup helper's selector and an inert child: filtered, the child saw none; with the
filter bypassed it saw both and failed, before any package test ran.

### The opt-ins and the test cache, on copies of the base and of the fix

A seeded export directory gained both DSD documents and `dacRecords` and `choiceRecords` beside its own field. With that
opt-in naming a directory holding only the seed, `TestIOSBridgeDSDFixturesWithoutProvenance` passed, building 7 DAC and 6
choice records, and left every name, byte and mtime. With one golden of each family removed, `BRIDGE_WRITE_DSD_GOLDENS=1`
wrote both back byte for byte. The case test skips with its variable unset; set to an ext4 directory it ran past the skip
to its case check, which failed there: no volume that folds case could be had, so its passing run is not shown. For each
key, `go test -v -run <its owners> ./cmd/bridge` answered `(cached)` the second time unset, and ran fresh with only the key
set, with its effect (new documents; every golden rewritten from an old mtime, its bytes the same; the case test past its
skip). The base answered alike, but for the records line the fix added.

### Controls on a copy of 6e179235, each row green before and after, the file put back from that commit

All eleven went red as predicted: the sweep bypassed, "decoy database changed"; only `BRIDGE_DATA_DIR` swept, "effective TLS
cert path differs from fixture"; the prefix folded on Unix, the mixed-case entry gone (the Windows half cannot run here); the
retired key taken as a dispatch alias, "selected leaf marker missing"; the sweep inside the run-as-bridge dispatch, the
restore completing into A and the second store lacking the row; D's closed database replaced by a same-byte copy made
beside it, "decoy database identity changed" alone; the no-provenance caller given the held destination, a pass that
published into the primed directory; an owner reading its variable but not through `optIn`, no publication, the kinds
family not regenerated, the case test skipped; the export owner reading the held value without asking its name, the run
with the key set answering `(cached)` with nothing published.

The package and repository gates ran on the commit that adds this entry; their results are in the PR's body. The audit of
the adjacent packages and the follow-up it proposes are in the private run record.
