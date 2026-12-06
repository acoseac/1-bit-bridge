# B1169: a manifest continuation bound to the bridge that issued it (design)

A design decision for 0.2.5. Pins: `main` 2a83029d (this branch's base), `v0.2.4` 762e53d6 (`ops/deployment-runbook.md:638`; this clone has no `v0.2.4` tag, so its paths were read at that commit), `v0.2.3` 0ddb8c72; a citation without a commit is at `main`. The iOS pin, 410f27f1, could not be read here (no clone): every claim about the phone is a premise, marked *(iOS, unread)*. Library paths are synthetic; `fill` is `A/0001.flac` to `A/0999.flac`.

## The hazard

A phone holding `B.flac` walks `?limit=1` on a bridge serving `[M.flac, z.flac]`: `M.flac`, total 2, a cursor. A stopped-service `bridge restore` puts back `[B.flac, z.flac]`; the restarted bridge takes the same token and answers the cursor with `[z.flac]`, no cursor, in every view at v0.2.3, v0.2.4 and `main` (probe `H`, two stores; `RR`, a real restore). Holding two paths, its total and a normal end, the phone removes `B.flac` (§5).

## 1. The wire contract: protocol 1

**Recommendation: stay at protocol 1.** Health's `protocolVersion`, mDNS `pv`, `X-Bridge-Protocol` and the manifest body's `version` stay 1, and v1's check of the header on presence stays as it is. Each request is in one of three modes:

- **Legacy zero** (no format declared, no opt-in): the cursor stays the raw last path (`PROTOCOL.md:280`, `:516`), and ordinary v1 paging is unchanged. A raw cursor is admitted only if this `runServe` invocation issued it to this bearer token in this view: a registry keeps each token's newest eight per view, each mapped to the bytes of the row it ended on. A raw walk across a replacement, a restart or an upgrade that adds filtering finds no entry: `410 manifest_cursor_stale`.
- **Declared** (`X-Bridge-Formats` names a format): the opaque token of §3, bound to the invocation and the view.
- **Opted-in zero**: a zero-view request carrying `X-Bridge-Cursor: g1` gets the same token, fenced so that v0.2.4 answers 410 view (probe `R`); the proposed reader refuses that token without the opt-in, 410 stale.

The capability is `boundCursor` in health's `features` (`internal/api/api.go:2067`, `PROTOCOL.md:189`). Every page of a bound mode carries the acknowledgement `X-Bridge-Cursor: g1` and `Vary: X-Bridge-Cursor`. An updated app opts in where a fresh health read lists the capability, requires the acknowledgement on every page independently of the version header, and discards a walk whose page lacks it (a proxy stripped it, or the reader changed): no silent downgrade. Without the capability it falls back to v1 paging bracketed by two health reads (§5). Every refusal is HTTP 410 with `{"error":…,"message":…}`, `manifest_cursor_view` kept for a view mismatch alone.

**Not protocol 2.** Under v1 every supported client is protected or restricted (legacy zero by admission, the pin by its declared view's token, the updated app by the acknowledgement), while the pin refuses a header of 2 before status, a 200 included *(iOS, unread; `PROTOCOL.md:10` agrees)*. No supported client needs v2; a later one must first show released-app discovery, pairing and complete walks on both versions.

**The shipped phone after a 410.** On a v1 manifest 410 the pin throws before decoding, drops the partial pages and keeps library, pairing and watermark; a foreground failure shows, a silent one can leave old rows without a banner until an ordinary delta *(iOS, unread)*. Its recovery is a cursorless full scan, a manual rescan the operator asks of each user after a restore. v0.2.4's fixed-view refusal of a proposed token (410 view, no SQL) is that same exit; v0.2.3's literal comparison answers a plausible final 200 instead (§2).

| client, reader | fresh page | continuation | refusal | recovery |
|---|---|---|---|---|
| legacy zero, v0.2.3, v0.2.4 | raw path | continues across a replacement | none in the zero view | §2's procedure |
| legacy zero, proposed | raw path | admitted within the issuing invocation | 410 stale after a restart, restore or upgrade | throws; next full scan *(unread)* |
| pinned declaring, v0.2.4 | `f1.` token | continues across a replacement | 410 view in another view | §2's procedure |
| pinned declaring, proposed | bound token; ignores the acknowledgement | within the invocation | 410 stale or view | throws, keeps the library; manual full rescan |
| updated, old reader | no capability: v1 paging, view fixed | between two health reads | `startedAt` changed: discard | pending-full, one cursorless retry |
| updated, proposed | opt-in, acknowledgement on every page | acknowledgement required | 410 or none: discard | pending-full, one cursorless retry |

The app releases that declare formats, check the header, filter discovery and report `X-Client-Version` are the companion PR's to list *(unread)*; the bridge reads declarations from v0.2.4 (`internal/manifest/format_view.go` is absent at 0ddb8c72).

**Upgrades that add filtering.** v0.2.3 gates no format (0ddb8c72 `internal/manifest/store.go:5133-5150`) and named a routed item by its URL's extension (0ddb8c72 `internal/upnp/walker.go:415-418`). On an unchanged `[A.ape, B.flac]`, `A.ape` routed, a legacy zero walk gets `A.ape`, total 2, from v0.2.3; after an upgrade to v0.2.4 or `main` the zero view serves `B.flac` last, the count passes and the excluded `A.ape` stays. Admission refuses that walk at the proposed reader. The journal reset over gated paths (v61) reaches deltas only.

## 2. Rollback: the floor, data directories and credentials

**Recommendation: v0.2.4 is the oldest supported mid-walk rollback** for fixed views, provided no replacement lies between an outstanding v0.2.4 cursor and its replay. `main` after 762e53d6 answered all 104 probe requests as v0.2.4 did and is covered only as v0.2.4 is. v0.2.3 is excluded: it compares the whole token with `path > ?` (0ddb8c72 `internal/manifest/store.go:5143`), so `f1.YXBlLHdhdnBhY2sATS5mbGFj` over `[T.flac, z.flac]` answers `[z.flac]`, no cursor (probe `RB`).

| path | marker read | vetoes | probe of `.bak` | after the swap, serving |
|---|---|---|---|---|
| early, `cmd/bridge/serve_refused_install.go:108-261` | `config.DataDirOf(configPath)`, `internal/config/refused.go:72` | any `DataDirOpenedBy` (`internal/updater/configcheck.go:501`), journal | version equals `PreviousVersion` | exit 75; the backup, started by the supervisor, serves the config's data dir |
| crash of a refused start, `cmd/bridge/serve_crashed_install.go:563-577` | `DataDirOf(configPath)` | as the crash rollback's | as the crash rollback's | exit 75; the same |
| crash, `internal/updater/probation.go:229-246` | `cfg.DataDir` | store change (`:238`), another opener (`:241`), journal | identity, version, settings | exit 75; `cfg.DataDir` again |
| `BootInstallFailed`, `cmd/bridge/main.go:2701-2824` | `cfg.DataDir` | any `DataDirOpenedBy` (`:2715-2723`) | version (`:2888-2907`) | keeps serving `cfg.DataDir`; the backup runs at the next exit (`:2567-2569`) |
| console Roll back, `internal/updater/install.go:684-778` | the adapter's `cfg.DataDir` (`main.go:4825`) | `DataDirOpenedBy` other than `PreviousVersion` (`internal/updater/state.go:700-710`) | `os.Stat` alone (`install.go:725`) | 204 (`internal/admin/handlers_api.go:4138`); a separate restart serves whatever the config then names |

Each puts back `<executable>.bak` over the resolved executable (`cmd/bridge/serve_refused_install.go:41-54`) and reads only its own directory's `update-state.json`. So serving in B leaves A's armed marker eligible: B's admission records nothing without an armed install there (`internal/updater/configcheck.go:517-529`), the console on B finds an empty marker and swaps any `.bak`, and a start whose data dir is A again acts on A's marker. A full restore records its store change before the rename only where the destination's install is armed (`internal/backup/backup.go:623-633`, `:807-811`, `:941`), at equal schema too; an unarmed restore adds no veto. Confirmation keeps `DataDirOpenedBy` until `.bak` is removed (`internal/updater/probation.go:61-62`, `cmd/bridge/main.go:2693-2698`). Nothing serializes writers of the executable: the marker's lock is per directory (`internal/updater/statelock.go:25-31`).

That retires f2bd885b's claim that the crash rollback never reaches v0.2.3. Counterexample: v0.2.4 migrates to schema 62; the operator swaps the binary alone back, the 0.2.4 notes' default (`ops/release-notes-v0.2.4-draft.md:84`); v0.2.3 opens schema 62 (0ddb8c72 `internal/manifest/store.go:2878-2886`); the proposed release installs over it, migrates nothing, serves a page, and failed starts put v0.2.3 back.

**Enforcement.** Every swap the proposed binary makes asks one predicate of the version it would put back (parsed, at or above v0.2.4) and otherwise refuses, its reason recorded in the resolved directory, beside every existing veto and check. The console also probes `.bak` as the boot does and refuses a missing or unreadable marker. One lock beside the executable serializes the install and every rollback from the backup's probe through the rename, the marker's lock inside it. Automatic recovery to a runnable older binary is given up. Old code and uncertain directory continuity have no enforcer but the operator: one serving process per executable, and the procedure below before any swap to an older binary.

**v0.2.4's own cursor across a proposed restore.** A phone takes page one from v0.2.4; the proposed release is installed and restores a same-schema snapshot before the phone returns; v0.2.4 comes back and continues the cursor (§4, last row), the phone never meeting the proposed reader. With the install armed, the restore's record makes every path above refuse; the manual restriction starts at that record. No restore journal is proposed: v0.2.4 refuses to open a store beside `<db>-restore.json` (762e53d6 `internal/manifest/restore_journal.go:53-63`), and a permanent one would hold it off the data dir with nothing in either version to end it.

**The procedure before a restricted restore, a data dir switch or a version change.** A restart leaves a phone's walk intact, so: (1) end walks, phones finishing or closing the app *(iOS, unread)*; (2) keep the bridge stopped until the final config is chosen; (3) make the change, whose last step may restore credentials: a snapshot carries `tokens.json`, the TLS pair and `bridge.yaml` (`cmd/bridge/backup.go:627-644`), and a restore writes them back, the pair to `tlsCertPath` and `tlsKeyPath` where both are set, else the data dir's (`:1116-1119`); (4) in the final config check its `tokens.json`, the TLS pair it serves and any seeded `demo.tokenSHA256` (`internal/config/config.go:290-298`, which revocation cannot reach: remove it), and revoke every token whose phone is unaccounted for (`bridge token revoke --config`, which writes that data dir's `tokens.json`, `cmd/bridge/token.go:85-98`); (5) confirm with `bridge token list` that only accounted tokens remain, or stay stopped; (6) start, and re-pair as needed, each next full scan cursorless. Probe `RR` shows why (4) follows (3).

## 3. The generation, the token and receipt

**The generation**: 8 bytes from `crypto/rand`, 16 lowercase hex, drawn by `api.New` beside `startedAt` (`internal/api/api.go:564`). `runServe` opens the store (`cmd/bridge/main.go:4187`), builds the provider over it (`:4336`) and calls `api.New` once (`:4987`); every client listener serves that server through a mux of its own (`:6391-6400`, `:6407-6438`, `:7327-7340`, `:7467`), so a token continues on any listener of its invocation. The server passes it to `BuildManifestPage` (`internal/manifest/provider.go:198`), whose one parser checks a token before the store query. One per invocation, not per process: the launcher's "Start the bridge now" runs `runServe` again in one PID (`cmd/bridge/menu.go:407-418`). Any two invocations collide with probability 2^-64. A replacement needs a new invocation: `bridge restore` refuses beside serve (`cmd/bridge/backup.go:476-507`, the store's lock, which serve holds shared, `internal/manifest/store.go:343`), and `dataDir` is read at boot (`main.go:3731`). A restart ends walks in progress, up to 50 replacement requests at 50,000 tracks for each phone caught mid-walk, which beats changing restore's durability: the rename (`internal/backup/backup.go:941`) precedes the deferred epoch mint (`:641-649`), a same-lineage snapshot killed between them reopens normally under the old epoch, and the journal guard every opener asks (`internal/manifest/store.go:354`) has no writer until B653 PR 2b's database-only restore (`internal/manifest/restore_journal.go:13-20`). The nonce proves generation membership only.

**Root changes stay a live-row limitation.** Replacing the only root takes an add, then the removal of the last original (the console refuses that removal first, `internal/admin/handlers_api.go:2210-2214`); each wipes and rescans in the serving process (`:2095`, `:2284`, `:2135-2137`). A walk spanning both goes `[M,z]` to `[B,z]` at equal count and deletes stored `B` under one nonce. The root epoch increments before the mutation lock (`internal/manifest/scanner.go:594-596`), no page read takes either, and the rescan's rows arrive after it returns (`:785-787`), so even a cursorless walk then sees a partial library: binding needs page reads ordered against the wipe and the rescan, which is scan state, not this cursor. Replace a root while phones are idle, then run full syncs.

```text
token = "f1." b64u( fence NUL NUL "g1" NUL gen NUL view NUL last [NUL h8] )   b64u = base64.RawURLEncoding, strict
fence = "wavpack", or "ape" where view is "wavpack"; gen = 16 lowercase hex; last = the path column's bytes, non-empty
view  = Key of formatgate.Parse over every X-Bridge-Formats line: "" (omitted, empty or unknown tokens alone), "ape", "wavpack", "ape,wavpack"
zero (opted in)  f1.d2F2cGFjawAAZzEAMDAxMTIyMzM0NDU1NjY3NwAATS5mbGFj
ape              f1.d2F2cGFjawAAZzEAMDAxMTIyMzM0NDU1NjY3NwBhcGUATS5mbGFj
wavpack          f1.YXBlAABnMQAwMDExMjIzMzQ0NTU2Njc3AHdhdnBhY2sATS5mbGFj
ape,wavpack      f1.d2F2cGFjawAAZzEAMDAxMTIyMzM0NDU1NjY3NwBhcGUsd2F2cGFjawBNLmZsYWM     (gen 0011223344556677, last M.flac)
```

**The token's bytes.** `last` is the `path` column's bytes, which SQLite orders, never `Track.Path`, which the store coerces to UTF-8 (`internal/manifest/store.go:3253-3257`, selected at `:5462`): every tag today repeats page one over `\xff-a.flac` and `\xff-b.flac`, v0.2.4's declared token included (probe `U`); the bound token gives two pages and an end. A raw cursor keeps that limitation, which the registry's map to bytes lifts within its invocation. Requests are bounded end to end: a token stays under 8 KiB, nginx's default request-line buffer; past 5,800 bytes `last` holds that prefix and `h8`, 8 bytes of the path's SHA-256, and the reader resumes at the prefix and skips to the row matching `h8`, 410 stale if none. A routed path (`<prefix>/…`, `internal/upnpingest/ingest.go:959-965`) is a row like any other, and `f1.YXBlLHdhdnBhY2sATS5mbGFj.flac` is paged as a path (probe `L`).

**Receipt.** On the registered route: authenticate (401), validate the query (400), rate-limit requests without `limit` (429), then check the cursor. Today `authed` wraps the limiter (`internal/api/route_classification.go:220`), so an authenticated bare cursor on an exhausted bucket gets 429 (probe `RL`); it will get 400. A 400 is any `url.ParseQuery` error (a bad escape in any key or value, a raw `;`, over 10,000 parameters: Go 1.27.3 `net/url/url.go:958-1011`), two decoded `cursor` keys, or `cursor` with `since` or without a positive integer `limit`; a literal `+` stays one (`internal/api/query.go:38`). Only an omitted or single empty `cursor` starts page one. Then, in order:

| mode | malformed | legacy | another view | another generation |
|---|---|---|---|---|
| legacy zero | a raw cursor this invocation did not issue to the token: 410 stale | a v0.2.3 or v0.2.4 cursor: 410 stale | a declared token: 410 view | an opted-in zero token without the opt-in: 410 stale |
| opted-in zero, declared | not a well-formed token (strict base64url, the fields, the view's fence, `g1`, a 16-hex generation, a canonical view, a non-empty `last`): 410 stale, before SQL; today v0.2.4 restarts an empty `last` without a total (`EL`) | a raw path or a v0.2.4 `f1.` token: 410 stale | 410 view | 410 stale |

## 4. Both cutover directions

Each row holds the declaration fixed; a cell gives the bytes, the branch and the answer. Probes are Linux observations; proposed-reader cells are predictions.

| issuer to reader | zero, legacy | zero, opted in | `ape` | `wavpack` | `wavpack, ape` |
|---|---|---|---|---|---|
| v0.2.3 to proposed | `M.flac` (v0.2.3 sends a path in every view): no entry, 410 stale | not a token: 410 stale | same | same | same |
| v0.2.4, `main` to proposed | `M.flac`: 410 stale | `M.flac`: 410 stale | `f1.YXBlAE0uZmxhYw`: 410 stale | `f1.d2F2cGFjawBNLmZsYWM`: 410 stale | `f1.YXBlLHdhdnBhY2sATS5mbGFj`: 410 stale |
| proposed to v0.2.4, `main` | `M.flac` reaches `path > ?`: continues, today's hazard after a replacement | the fence is a key: `format_view.go:144-145`, 410 view, no SQL (`R`) | key `wavpack`: `:148-149`, 410 view (`R`) | key `ape`: 410 view (`R`) | key `wavpack`: 410 view (`R`) |
| proposed to v0.2.3, excluded | as to v0.2.4 | the whole token reaches `path > ?`: 200 `[z.flac]`, short, over `[B,z]` and `[T,z]`; 200 `[]`, empty, over `[B.flac]` (`R`, `CV`) | same | same | same |
| control: uninterrupted, proposed | 200, the next page | same | same | same | same |
| control: ordinary restart | old readers 200 `[z.flac]` (`RESTART`); proposed 410 stale | same | same | same | same |
| control: same-version restore | old readers 200 `[z.flac]` (`H`; `RR`, v0.2.4 and `main`); proposed 410 stale | same | same | same | same |
| v0.2.4 cursor across install and proposed restore, v0.2.4 back | 200 `[z.flac]` (`H`'s bytes): §2's restriction | same | same | same | same |

**Changed declarations**, which no row above holds. The proposed reader answers 410 view, and so does v0.2.4 to its own token in another view (`CV`). v0.2.4's fence view takes a proposed token's NUL-led rest and restarts at row one: over `[A.ape, B.flac]`, page one in `ape` is `A.ape`, total 2, and that token presented with `wavpack` gets 200 `[B.flac]` (`CV`), so the phone keeps `A.ape` and `B.flac` at equal count with `A.ape` unserved, which retires f2bd885b's claim that such a restart removes nothing served. A declaration change must discard the walk and start cursorless: the proposed reader enforces it for its tokens, the updated app fixes its view per walk, and the pin declares `wavpack, ape` on every page *(iOS, unread)*. Changed-view continuation is excluded from every support statement.

## 5. The phone and the updated app

*(iOS, unread)* An uncancelled full scan, evidence pickup off, persistence succeeding: `BridgeSyncActor.swift:1729-1762` into `1596-1599`, `1615-1617`, `1042-1081` and `1522-1531`: pages accumulate, a count against the first total sets `lossy`, subtraction picks stored rows not delivered, the breaker (floor 100) lets one candidate through, and `modelContext.delete` persists the removal. Bridge columns are observed (two stores, and `RR`); phone columns are those premises. Every cutover refusal maps to the second row.

| case | served before, after | stored | total | delivered | final cursor | stoppedEarly | lossy | removed |
|---|---|---|---|---|---|---|---|---|
| restore, vulnerable reader | `[M,z]`, `[B,z]` (`fill` added at 1,000) | `B` | 2 (1001) | M, z (`fill`, M, z) | none | false | false | `B` |
| restore, proposed, any mode | as above | `B` | 2 (1001) | page two refused, 410 stale | held | thrown | n/a | none; library kept |
| rollback to v0.2.3, pinned view | v0.2.4 `[M,z]`, v0.2.3 `[T,z]` | `T` | 2 (1001) | M, z (`fill`, M, z) | none | false | false | `T` |
| a reader that decodes | v0.2.4 `[M,z]`, v0.2.4 `[T,z]` | `T` | 2 (1001) | M, T, z (`fill`, M, T, z) | none | false | true: 3/2 (1,002/1,001) | none, no reap |
| fence-view switch, v0.2.4 | `[A.ape, B.flac]` | `A.ape`, `B.flac` | 2 | `A.ape` (`ape`), `B.flac` (`wavpack`) | none | false | false | none; `A.ape` kept unserved |
| upgrade adding filtering, legacy zero | v0.2.3 `[A.ape, B.flac]`, then v0.2.4 zero | `A.ape`, `B.flac` | 2 | `A.ape`, `B.flac` | none | false | false | none; excluded `A.ape` kept |

**The updated app** fixes version, mode, route and view per walk and checks each page (status, version header, acknowledgement) before appending. On a declaration change, a supported switch or a manifest 410 it discards tracks, folders, metadata, total and progress, persists pending-full for the share before its one immediate cursorless full retry, and rediscovers through health. On an old reader it brackets the walk with two fresh health reads on one confirmed instance: a changed `startedAt` (`internal/api/api.go:564`) proves a restart there; equal values prove neither identity nor the absence of a collision. A failed sample, unconfirmed routing or an unsupported version leaves pending-full. A scanner recreated over a watermark starts its next ordinary sync full with the automatic reap breaker on, and pending-full clears only once a complete reconciliation commits; transport retries and cancellation spend nothing.

## 6. Implementation

A red test fails on its parent as shown; a control passes on both.

| step | entry point | red test: parent, then required |
|---|---|---|
| U1 | `CrashRollback`, `internal/updater/probation.go:229-246`, and every automatic path | schema 62, v0.2.3's binary alone, proposed install, page served, probation armed, enough failed starts: parent puts v0.2.3 back; a refusal recorded before any swap. Control: v0.2.4 rolls back. Marker in A, serving B, on every automatic path; settings only the backup takes with an opened marker: the early veto hands over to the crash recovery, its floor decision and reason in `DataDirOf`'s directory |
| U2 | `Updater.Rollback`, `internal/updater/install.go:684-778`; the panel's `CanRollback` | missing and malformed markers, and an admissible marker with `PreviousVersion` and `.bak` both v0.2.3: parent swaps; refused. Failed and mismatched probes refused; v0.2.4 swapped (control); panel and action agree. The probe bounded and outside the marker lock, marker and identity checked again under protection through the swap; A paused after its probe while B installs; probation's marker checks apart from probes; `RollbackRefused` written only on a stable mismatch or a floor refusal, no unrelated veto |
| U3 | the install's swap and each rollback | two processes, two data dirs, one executable: parent both swap; the lock serializes them |
| B1 | `runServe`, `api.New`, `pagePath`, `manifestHandler`, the route | request-level replay after a completed restore and one killed after the rename, before the mint (`internal/backup/backup.go:956-958`), reopened normally; launcher re-entry; a directory switch: parent 200 `[z.flac]`, every view and mode; 410 stale, then cursorless 200 `[B.flac]`. Precedence (`RL`, `Q`): a bad bearer 401; on an exhausted bucket a bare cursor, parent 429, 400, an unpaged request 429, paging 200; the 400 cases, parent 200 (zero) or 410 view (declared). `U`: parent repeats page one; two pages and an end. Controls: cross-listener continuation, changed view 410 view, uninterrupted walks at 1 and 1,000 |
| B2 | `PROTOCOL.md`, the error table | control: `TestEverySentErrorCodeIsInTheProtocolTable` with the row; raw first and last pages kept; a deterministic bridge-produced bound-page golden |
| I1 | the app's walk *(unread)* | control: an injected 410 keeps `B.flac`. Red: a fresh bounded cursorless request with clean state after a capability or acknowledgement switch under header 1; page two of a manual rescan refused, then an empty library over enough rows to trip the retry's breaker: rows and pending-full kept despite a successful save; a second refusal, an interrupted retry, a scanner recreated over a watermark. The pin throws on page two at 1 to 2, fails page one at 2 to 1, and passes a stripped v1 page-two header *(unread)* |

**PRs.** U1 to U3 change no wire and merge first, each alone. B1 and B2 pair with the app PR: copy the final whole `PROTOCOL.md` to `docs/BridgeProtocol.md`, set the app's `test_protocolMirrorSHA256` to the copied bytes' SHA-256, update its fixtures and decoder assertions, and compare the final bytes again after every edit. B carries the wire rule it changes (the format-gate bullet of `.claude/rules/wire.md`), the error-table row, version assertions at 1, an `ops/engineering-log/` entry and the 0.2.5 notes' procedure. Release order, whatever the merge order: the first release holding B holds U; the app may ship before or after it, each side falling back.

## 7. Probe record

Linux observations; the reference host, macOS 27.2.1 arm64, was not reached. f2bd885b's probes ran on the same host. The tagged test is `Test` followed by `B1169ProbeR2`; nothing of the probes was kept.

```text
host: Linux 7.0.0-38 x86_64 (Ubuntu 26.04.1), go1.27.3 linux/amd64, GOTOOLCHAIN=local, GOFLAGS=-mod=readonly, GOMAXPROCS=8. Tagged readers: a git archive of each revision with the test file in internal/api; api.New over manifest.NewProvider over a fresh store scanned from the files listed (bodies "not a real audio file"); manifest rate 0 unless stated; one tokens.json; httptest; Authorization, Accept-Encoding: identity, X-Bridge-Formats as listed
run: TMPDIR=<scratch> GOMAXPROCS=8 GOTOOLCHAIN=local go test -count=1 -run 'B1169ProbeR2$' -v ./internal/api/   0ddb8c72 (v0.2.3) exit 0, 4.4 s; 762e53d6 (v0.2.4) exit 0, 4.7 s; 2a83029d (main) exit 0, 5.0 s, its 104 answers v0.2.4's
H   limit=1 on MZ: M.flac, total 2, cursor M.flac | f1.YXBlAE0uZmxhYw | f1.d2F2cGFjawBNLmZsYWM | f1.YXBlLHdhdnBhY2sATS5mbGFj (v0.2.3: M.flac in every view); BZ with it: 200 [z.flac], no cursor. RESTART, a second api.New over MZ's store: 200 [z.flac]. P, limit=1000: fill and M.flac, total 1001; fill+B+z: 200 [z.flac]
RB  f1.YXBlLHdhdnBhY2sATS5mbGFj, "wavpack, ape", on TZ: v0.2.3 200 [z.flac], no cursor (fill: the same); v0.2.4 [T.flac] + f1.YXBlLHdhdnBhY2sAVC5mbGFj, then [z.flac] (fill: [T.flac, z.flac])
CV  [A.ape, B.flac], v0.2.4: ape page one A.ape, total 2, next f1.YXBlAEEuYXBl; wavpack page one [B.flac], total 1; f1.YXBlAEEuYXBl with wavpack 410 view; fenced ape token with wavpack 200 [B.flac], with ape 410 view. v0.2.3 (no .ape): fenced tokens 200 []
Q   MZ: cursor omitted, cursor= or %ZZ: page one, total 2; x=%ZZ, %ZZ=1 or a;b=1 beside cursor=M.flac: pair dropped, 200 [z.flac] zero, 410 view declared; two cursor keys (%63ursor too): the first wins; no limit, or since: 200 unpaged; limit=0 or abc: 400; 10,001 parameters: 200 unpaged; cursor=A+B.flac stays a plus. EL, v0.2.4: f1.YXBlLHdhdnBhY2sA and f1.YXBlAA: 200 [M.flac] + cursor, no total
RL  rate 1/min, burst 1 (every tag): bad bearer 401 unauthorized; unpaged 200, then 429 rate_limited; cursor=M.flac without limit 429 rate_limited; limit=1 200; limit=1&cursor=%ZZ 200 page one
U   [\xff-a.flac, \xff-b.flac], limit=1, every tag, both views: page one "U+FFFD-a.flac", total 2; its cursor (v0.2.4 declared: f1.YXBlLHdhdnBhY2sA77-9LWEuZmxhYw, U+FFFD's bytes) answers "U+FFFD-a.flac" and the same cursor again
L/R f1.YXBlLHdhdnBhY2sATS5mbGFj.flac is paged as a path; the fenced token in its own view on BZ and TZ: 410 view x4 (v0.2.4, main), 200 [z.flac] x4 (v0.2.3); naive f1.b64u(key NUL M.flac NUL gen) and c2. prefixes: 200 [z.flac]; %00g1: 200 [B.flac]. LONG: a 3,771-byte path makes a 5,086-character token, which v0.2.4 parses (410 view)
RR  real binaries from 762e53d6 and 2a83029d (go build -tags ts_omit_webclient,ts_omit_debugeventbus ./cmd/bridge), serve on 127.0.0.1 with every network feature off, scanner.deleteAfterMissingScans 1, manifest rate 0, bridge pair: [B,z], bridge backup, both of its checks passed; [M,z]: page one M.flac, total 2, cursors f1.YXBlLHdhdnBhY2sATS5mbGFj (wavpack, ape) and M.flac (zero); stop; bridge restore --yes; files [B,z]; start: both cursors 200 [z.flac], no cursor; cursorless page one B.flac, total 2 (both binaries; every command exit 0 but one stop a driver fault left unobserved)
RR  v0.2.4: token T2 minted, snapshot S2 taken, T2 revoked: 401; S2 restored: T2 200 again; revoked once more: 401; certificate SHA-256 01bafafa55143c6c throughout
```

## 8. Recommendation

Protocol 1, bound tokens in declared and opted-in zero views, admission for raw walks, and the v0.2.4 floor at every proposed-binary swap under one executable lock, U before or with B. Decided, with reasons: a restart ends walks in progress (durability untouched, at a walk per phone caught mid-walk); `manifest_cursor_view` for a view mismatch alone, `manifest_cursor_stale` for any other unusable continuation, 400 for an unreadable query (one client action, the diagnosis kept); pending-full persisted before one immediate cursorless retry (crash-safe, bounded, no partial apply); the acknowledgement on every page and the `startedAt` bracket on old readers (the only signals each reader gives).

**Owner decisions:**

1. The release support floor: mid-walk rollback to v0.2.4 for fixed views with no replacement crossed; v0.2.3 only after the procedure, automatic recovery to it given up.
2. Client rollout: whether legacy zero apps, protected by admission alone and handed a 410 they may treat otherwise than the pin, stay supported or must update.

Outstanding: confirmation of every iOS claim marked unread, at 410f27f1.

**Fallback:** if a blocking finding remains after this third of at most five revisions, B1169 is rescoped, restore and rollback-floor enforcement split from the continuation contract.
