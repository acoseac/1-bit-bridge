## 2026-12-05 — B1181: cmd/bridge's test start unsets the BRIDGE_ variables it inherits

`config.Load` takes every `BRIDGE_*` override over the YAML it reads, so a restore of a fixture given its `--config`
(`TestAFreeLockLetsRestoreProceedOnAnEphemeralAdminPort`) followed an inherited `BRIDGE_DATA_DIR`: that installation
stopped and its locks free, it replaced that database and answered success. The ordinary test start (`TestMain`, past
its five early dispatches) now unsets every inherited name that starts with `BRIDGE_` before any fixture is configured
(`sweepBridgeEnv`). It removes environment entries, nothing more: a value read before it, as package initialization
reads `BRIDGE_DLNA_TRACE` into a boolean in `internal/dlna`, is backlog B1191's. Three child selectors became
`CMDBRIDGE_TEST_` keys; the three opt-ins are held by the sweep and read through `optIn`.

On Linux amd64, Go 1.27.3, every run came from an external launcher that drops inherited `BRIDGE_` names (from
a1c07d0f on, `CMDBRIDGE_TEST_` names too). Its preflight gave an inert child a synthetic backup-helper selector: with
the filter bypassed the child saw it and exited 1 before any package test; filtered, it saw none and exited 0.
`runFixtureChild` filters its child's environment itself before appending the leaf's inputs.
`TestRestoreFixtureEnvironment`'s leaves, each alone, red at 0fa2fce5 and green from 6e179235: `inherited_data_dir`,
the database a restore targets ("decoy database changed", the captured row in D, not A; green, D's bytes, identity and
tree kept and the row back in A); `namespace`, every inherited entry isolated ("effective TLS cert path differs from
fixture"; the rest kept); `retired_fingerprint_key`, the retired dispatch key ("selected leaf marker missing");
`test_owned_child_override`, a test's own `BRIDGE_DATA_DIR` through a run-as-bridge copy's restore (green at both).
`TestOptInPrecedence` pins `optIn`'s order (absent, the held value; set empty, ""; set, the test's), and
`TestIOSBridgeDSDFixturesWithoutProvenance` the export's opt-out, holding a seeded directory as the suite's
destination, failing on any change to its names or bytes. The case-volume test skips with its key unset, fails "names
a directory whose volume keeps case" on ext4 and passed fresh on the root of a vfat volume mounted on ext4: serve
refused, the tree kept and the folder still absent.

The cache's replay is an external experiment: from a cold result, `go test -v -run '^TestExportIOSBridgeDSDFixtures$'
./cmd/bridge` unset twice (the second `(cached)`), then set to a destination holding only its seed, ran fresh and
published both documents, nonempty `dacRecords` and `choiceRecords` and the seed's `bridgeCommit`; the goldens' key
rewrote every golden in scratch and the case-volume key ran past the skip, each fresh after a cached unset run. Eleven
controls on 6e179235: seven failed in Go (the sweep bypassed; only `BRIDGE_DATA_DIR` swept; the prefix folded on Unix;
the retired key as a dispatch alias; the sweep inside the run-as-bridge dispatch; D's database replaced by a same-byte
copy, "decoy database identity changed" alone; the kinds golden's owner not through `optIn`, the removed golden failing
to open) and four failed external checks: unwanted publication (the opt-out given the held destination), missing
publication (the export's owner not through `optIn`), the case test skipped, and a cached replay without publication
(the export's owner reading the held value). On a1c07d0f the opt-out given the held destination fails in Go,
"no-provenance export changed" naming both documents and `fixtures-info.json` after its records were built; `optIn`
reduced to the held value fails "empty local override" and "nonempty local override"; the export's owner reading the
held value replays `(cached)` with nothing published, and publishes with `-count=1`; the other nine went red as before,
each green before and after. The gates ran on the commit that adds this entry; their results are in the PR's body.
