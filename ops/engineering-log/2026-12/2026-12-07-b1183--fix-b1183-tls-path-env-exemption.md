## 2026-12-07 — B1183: no variable sets the TLS pair bridge.yaml names

`tlsCertPath` and `tlsKeyPath` were `envExemptPaths`' only entries, and only the completeness test read the map: the
walk derived `BRIDGE_TLS_CERT_PATH` and `BRIDGE_TLS_KEY_PATH`, the loader set each over the file and serve loaded the
pair that won, so a process given another valid pair presented a certificate no paired device pinned. `envBindings` now
binds no exempt path (one map membership check on the dotted path), which the loader, the console save's lookup and
`EnvOverrideDocs` read. The exemption was kept: at the dispatch base, 0b5009e8, no unit template, installer, deploy
script, container file or record promised either variable, B1181's fixture was their only tracked use, `bridge init`
keeps the pair the config names, and `ops/settings-apply-semantics.md` makes the pair a file edit only. But the README
implied both, listing the pair among the settings that name paths and saying that a `BRIDGE_*` variable wins over the
setting it names, and `EnvOverrideDocs`, whose callers are tests, listed both names: a bridge's pair may have been
chosen by one (round 2).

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

### Round 2

Serve went on past a TLS variable it no longer read: with neither key in the file, a bridge whose pair one chose
started on the data dir's pair or minted one, and `bridge serve --validate-config`, the check an updater asks of a
candidate, passed. `serveConfigRefusal`, which serve and that check share, now refuses `BRIDGE_TLS_CERT_PATH`, then
`BRIDGE_TLS_KEY_PATH`, set, not empty and naming another path than `resolveCertPaths` gives, each resolved by
`config.ResolvePath` against the directory of the config's name made absolute and cleaned, as Load resolves the file's
paths, and compared exactly, nothing trimmed, opened or followed. It comes before the data dir's lock: the check says
78, serve exits 2 and an armed install is rolled back (75), the reason naming the variable and no path. The README's
upgrade note, a section of its own since the library-root section lists no steps
(`TestTheReadmeNamesEveryPathSettingLoadResolves`), and `docs/docker.md`'s check the pair as the installed release
can: `cert info` against a fingerprint taken before the edit in the service's own environment, then `doctor`'s
`tls-cert` from 0.2.1 (its pair check passes over a key it cannot read, so it runs as the service's user), or on
0.2.0, whose doctor looks only for the data dir's defaults, a comparison of both files' public keys. The example's
comment ends at "no environment variable sets either.", and the paragraph above and the History long form say what
round 1 overlooked.

At ef919d0f, the tests over 9074885a's code, on Linux amd64 with Go 1.27.3, from round 1's launcher, each leaf alone
and uncached: `TestServeTLSPathEnvironment`'s six refusing leaves got 0 where 78 was wanted, `config ok` on stdout,
and serve then went past its refusals to the roots check a tripwire stands in for: `both_decoys` (no pair in the file,
`BRIDGE_DATA_DIR` moved to a directory not made, both variables naming decoys), `cert_only`, `key_only` (beside an
empty cert variable), `whitespace_decoy` (one space), `yaml_pair_key_differs` (the cert's variable naming the file's
cert) and `linked_absolute_counterpart` (the config's name reached through a link to its directory, the cert's path
spelled through the link's target). The rollback table's TLS row met the tripwire at once. The six passing leaves
passed there already: both variables naming the file's pair, each alone, both empty, both naming the moved data dir's
defaults, and `./pair/../pair/configured.crt` through the link. The doc checks, run in scratch over the two upgrade
notes, the example's comment, this entry's first paragraph and the History long form, failed all five cases.

`cli-serve.md`'s list of `serveConfigRefusal`'s refusals names it, with room made by `move_entry.py --line 86`, which
moved B1035's `bridge backup` line to `ops/History-rules-cli-serve.md` (99,980 to 99,910 bytes, 99,976 with the edit),
and `config-lifecycle.md`'s B1183 line says it (99,979). The controls and gates ran on the commit that holds this
section: the PR's body.
