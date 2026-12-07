## 2026-12-07 — B1183: no variable sets the TLS pair bridge.yaml names

`tlsCertPath` and `tlsKeyPath` were `envExemptPaths`' only entries, and only the completeness test read the map: the
walk derived `BRIDGE_TLS_CERT_PATH` and `BRIDGE_TLS_KEY_PATH`, the loader set each over the file and serve loaded the
pair that won, so a process given another valid pair presented a certificate no paired device pinned. `envBindings` now
binds no exempt path (one map membership check on the dotted path), which the loader, the console save's lookup and
`EnvOverrideDocs` read. The exemption was kept: at the dispatch base, 0b5009e8, no unit template, installer, deploy
script, container file, operator doc or record promised either variable, B1181's fixture was their only tracked use,
`bridge init` keeps the pair the config names, and `ops/settings-apply-semantics.md` makes the pair a file edit only.

On Linux amd64 with Go 1.27.3, every run came from a launcher that drops inherited `BRIDGE_` and `CMDBRIDGE_TEST_`
names (a planted one reached a direct child, none through it). At 844e4e4a, the tests alone, each leaf uncached: with
`configured.crt` and `configured.key` in the file and both variables naming `decoy.crt` and `decoy.key`, the load took
both decoys, the cert's first, while `BRIDGE_ADMIN_ADDRESS` applied; one key in the file beside the other's variable
loaded as a pair, both ways; both paths were exempt and bound; the docs listed both names; with no pair in the file and
`BRIDGE_DATA_DIR` moved, the fields and serve's resolver took the decoys. At fadb7062 the configured paths hold, a
split pair is refused, the resolver gives `server.crt` and `server.key` in the overridden data dir, and B1181's
`namespace` row checks admin first: its 2026-12-05 red, "effective TLS cert path differs from fixture", cannot recur.

Five controls on fadb7062, each restored from it and green again: the guard bypassed (both decoys, admin applied, both
paths exempt and bound, both names in the docs); `adminAddress`'s binding left out beside the guard (completeness names
it missing, the admin witness fails first, both TLS paths hold); `listenAddress`'s docs row made the cert variable's
(count, prefix and admin row pass; the one failure names it); the sweep bypassed (the child's marker, then "effective
admin address differs from fixture" first and all four names reached the suite); only the TLS names let through
("BRIDGE_TLS_CERT_PATH reached the suite", then the key's; admin and both paths hold). Gates: the PR's body.
