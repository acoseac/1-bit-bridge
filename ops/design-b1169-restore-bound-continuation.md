# B1169: a manifest continuation bound to the bridge that issued it (design)

A design decision for 0.2.5. Pins: `main` 2a83029d (this branch's base), `v0.2.4` 762e53d6 (`ops/deployment-runbook.md:638`; this clone has no `v0.2.4` tag, so its paths were read at that commit), `v0.2.3` 0ddb8c72; a citation without a commit is at `main`. The iOS pin, 410f27f1, could not be read here (no clone, a private repository): every claim about the phone is a premise, marked *(iOS, unread)*. Library paths are synthetic; `fill` is `A/0001.flac` to `A/0999.flac`, sorting before every other path used.

## The hazard

A phone holding `B.flac` walks `?limit=1` on a bridge serving `[M.flac, z.flac]`: `M.flac`, total 2, a cursor. A stopped-service `bridge restore` puts back `[B.flac, z.flac]`; the restarted bridge takes the same token and answers the cursor with `[z.flac]`, no cursor, in every view at v0.2.3, v0.2.4 and `main` (probe `H`; with `fill` at 1,000 a page, `P`). Holding two paths, its total and a normal end, the phone's full-scan subtraction removes `B.flac`, which the bridge serves (§4).

## 1. The rollback floor and its enforcement

**Recommendation: v0.2.4 is the oldest supported mid-walk rollback** and the only release tag supported for one, on two conditions: the walk's effective view is fixed, and no database replacement lies between an outstanding v0.2.4 cursor and its replay. A rollback followed by a cursorless walk is safe on every tag (probe `Q`, page one). Builds of `main` after 762e53d6 are no release; at 2a83029d they answered all 92 probe requests as v0.2.4 did, and are covered only as v0.2.4 is.

| reader | HTTP handoff | cursor parse | refusal | path query |
|---|---|---|---|---|
| v0.2.3 0ddb8c72 | `internal/api/api.go:2585` (`safeQuery`), `:2610-2611` | none: `internal/manifest/scanner.go:4786` passes it on | none | `internal/manifest/store.go:5143`, `path > ?` |
| v0.2.4 762e53d6 | `api.go:2704`, `:2729-2730` | `scanner.go:4971`, `internal/manifest/format_view.go:138-173` (zero view literal `:147`, declared `last` `:151`) | `format_view.go:145`, `:149`; 410 `manifest_cursor_view`, `api.go:2731-2734` | `scanner.go:4978`, `store.go:5463` |
| `main` 2a83029d | `api.go:2711`, `:2736-2737` | as v0.2.4 | as v0.2.4; `api.go:2738-2741` | as v0.2.4 |

**v0.2.3 is excluded**: it compares the whole token with `path > ?`. The pinned view's v0.2.4 cursor `f1.YXBlLHdhdnBhY2sATS5mbGFj`, replayed on a v0.2.3 serving `[T.flac, z.flac]`, gets `[z.flac]` and no cursor, a plausible last page, since `T` sorts before `f` and `z` after (probe `RB`, also with `fill`).

**The way back to v0.2.3, or to v0.2.4 across a replacement**, is safe only once no phone can continue a walk; a restart does not clear a phone's accumulator, which keeps its cursor through transport retries. The operator (1) lets each phone's sync finish, or closes the app, before the swap *(iOS, unread: the walk lives in memory)*; (2) revokes, in the Devices page or with `bridge token revoke`, every token whose phone is unaccounted for, so its next continuation gets 401 and its walk ends before apply *(iOS, unread)*; (3) swaps the binary and starts it; (4) runs a full sync on each phone, which starts cursorless, and re-pairs the revoked ones.

All four automatic and console paths put back `<executable>.bak` (`cmd/bridge/serve_refused_install.go:41-54`):

| path | decision | refuses on | after the proposed release served a page |
|---|---|---|---|
| early | `internal/updater/configcheck.go:488-506` | any `DataDirOpenedBy` (`:501`) | refuses |
| `BootInstallFailed` | `internal/updater/state.go:516-519`, `:626-635`; `cmd/bridge/main.go:2701-2824` | any `DataDirOpenedBy`, the boot veto (`main.go:2715-2723`) | refuses |
| console Roll back | `internal/updater/install.go:684-778` | `DataDirOpenedBy` other than `PreviousVersion` (`state.go:700-710`); nothing where the marker is missing or does not parse (`state.go:298-311`); no version probe | from a new data dir, swaps in any `.bak`, v0.2.3 included |
| crash | `internal/updater/probation.go:229-246`, from `main.go:3924-3936` | a store change (`:238`), another version's opening (`:241`); backup version and settings checked; `PreviousVersion` held to no floor (`SameVersion` is string equality, `configcheck.go:510`) | puts back `PreviousVersion` after `ProbationFailedStarts` failed starts (`:230`) where nothing migrated |

That retires f2bd885b's claim that the crash rollback never reaches v0.2.3. Counterexample: v0.2.4 migrates to schema 62; the operator swaps the binary alone back, the 0.2.4 notes' default way to 0.2.3 (`ops/release-notes-v0.2.4-draft.md:84`); v0.2.3 opens schema 62 without refusing (0ddb8c72 `internal/manifest/store.go:2878-2886`); the proposed release installs over it with `PreviousVersion` 0.2.3, migrates nothing if it adds no step, serves a page, and its failed starts put v0.2.3 back.

**Enforcement** is one predicate that parses a version and admits a release at or above v0.2.4. `CrashRollback` asks it of `PreviousVersion` before any replacement and refuses an unknown or ineligible one with its own recorded reason, beside its backup-version, settings and store-change checks, which stay. The console's Roll back refuses where the marker is missing or does not parse, and otherwise probes `.bak` as the boot path does (`main.go:2888-2907`) and refuses an unknown or ineligible version. This gives up automatic recovery to a runnable older binary: a bridge that crashes on the proposed release stays on it.

**v0.2.4's own cursor across a proposed restore.** A phone takes page one from v0.2.4; the proposed release is installed and restores a same-schema snapshot before the phone returns; v0.2.4 comes back and continues that cursor across the replacement (§3, last row), the phone never meeting the proposed reader. The restore takes the install marker's lock (`internal/backup/backup.go:623-633`) and records `StoreMigratedBy`, and `DataDirOpenedBy` where empty, in one write (`backup.go:807-811`; `internal/updater/disarm.go:316-318`, `:520-536`) before the database's rename (`backup.go:941`), so every automatic path and the console's refuse after it (`probation.go:238`, `state.go:701`). The manual restriction starts at that record, the proposed release's first replacement of a data dir: from then on a swap to v0.2.4 follows the procedure above. No restore journal is proposed: v0.2.4 refuses to open a store beside `<db>-restore.json` (762e53d6 `internal/manifest/restore_journal.go:53-63`), so a permanent one would hold it off the data dir with no command of either version to end it.

## 2. The generation and the decision at receipt

**The generation** is 8 bytes from `crypto/rand`, 16 lowercase hex, drawn by `api.New` beside `startedAt` (`internal/api/api.go:564`). `runServe` opens the store (`cmd/bridge/main.go:4187`), builds the provider over it (`:4336`) and calls `api.New` once (`:4987`, the only call outside tests), and every client listener serves that `*api.Server` through a mux of its own (`:6391-6400`): LAN HTTPS (`:6407-6438`), its HTTP/3 (`:7327-7340`) and the tailnet's (`:7467`). It is one per invocation, not per process, which matters: the launcher's "Start the bridge now" runs `runServe` in-process and returns to its menu (`cmd/bridge/menu.go:407-418`), so a stop, `bridge restore` from another terminal and a start share one PID. The server hands it to `BuildManifestPage` as a new argument (`internal/manifest/provider.go:198`); the one parser, `pagePath`, checks it before the store query, and `pageCursor` writes it. Two invocations collide with probability 2^-64, the chance a stale token passes.

**Scope**: a continuation is honoured only by the invocation that issued it. That covers every database replacement, since each needs a new invocation: `bridge restore` refuses beside serve (the data dir's lock, `cmd/bridge/backup.go:476-484`, and the store's lifetime lock taken exclusively, `:496-507`, which serve holds shared, `internal/manifest/store.go:343`); `dataDir` is read at boot (`main.go:3731`); `bridge init` keeps the data dir and the TLS pair (`cmd/bridge/init.go:477-489`, `cmd/bridge/init_rewrite.go:562`); a rotated certificate is served after a restart (`cmd/bridge/cert.go:243`); a binary rollback restarts. It does not cover live changes within one invocation: scans, deletions, and the console's root add or remove, which wipes and rescans in the serving process (`internal/admin/handlers_api.go:2029-2137`, `:2237-2329`), moving only an in-memory root epoch (`internal/manifest/scanner.go:594`).

**Why not a durable epoch.** `Store.BackupEpoch` changes only when a restore completes: the rename (`internal/backup/backup.go:941`) precedes the deferred mint (`:641-649`), the snapshot is a `VACUUM INTO` copy carrying the live epoch (`:24-26`), and the full restore writes no journal; the journal's admission checks (`internal/manifest/store.go:354`) await B653 PR 2b's database-only restore (`internal/manifest/restore_journal.go:13-20`). A same-lineage snapshot killed between rename and mint so reopens through normal admission under the page-one epoch. A durable binding would need a fresh epoch written into the staged copy and checkpointed out of its WAL before the rename (the mint's checkpoint can come back busy, `internal/manifest/sync_epoch.go:137-146`), recovery for each step within restore's settled lock order, and would still miss a data dir switched by hand. The nonce changes no durability; its cost is that any restart ends walks in progress, up to 50 replacement requests at 50,000 tracks for each phone caught mid-walk.

**What it proves** is membership in a generation alone: it is visible, so a client could put another walk's path behind it. No detection of an edited `last` is promised; `PROTOCOL.md` will say to echo the token unchanged. Proof of issuance would cost what the playlist feed's cursor pays, HMAC-SHA256 cut to 16 bytes under a 32-byte key each `api.Server` draws (`internal/api/playlist_files.go:66`, `:82-88`): 22 characters a token, one MAC a page.

```text
token = "f1." b64u( fence NUL NUL "g1" NUL gen NUL view NUL last )    b64u = base64.RawURLEncoding, strict
fence = "wavpack", or "ape" where view is "wavpack"    gen = 16 lowercase hex    last = the page's last path, non-empty
view  = Key of formatgate.Parse over every X-Bridge-Formats line: "", "ape", "wavpack", "ape,wavpack"
zero         f1.d2F2cGFjawAAZzEAMDAxMTIyMzM0NDU1NjY3NwAATS5mbGFj
ape          f1.d2F2cGFjawAAZzEAMDAxMTIyMzM0NDU1NjY3NwBhcGUATS5mbGFj
wavpack      f1.YXBlAABnMQAwMDExMjIzMzQ0NTU2Njc3AHdhdnBhY2sATS5mbGFj
ape,wavpack  f1.d2F2cGFjawAAZzEAMDAxMTIyMzM0NDU1NjY3NwBhcGUsd2F2cGFjawBNLmZsYWM   (gen 0011223344556677, last M.flac)
```

The view is the canonical effective set (`internal/formatgate/formatgate.go:120-175`, `internal/api/formats.go:21-23`): an omitted header, an empty value and unknown tokens alone are all the zero view (`PROTOCOL.md:495`). The fence is for old readers. v0.2.4 takes what precedes the first NUL as a view's key (`format_view.go:165-171`): in the token's own view it refuses (410 view, probe `R`); in the fence's view, which only a changed declaration reaches, the NUL-led rest is a path sorting first (§3). No path holds NUL, and the scanner refuses neither long nor non-UTF-8 names (`store.go:7457-7459`), so `last` carries the path's bytes.

**A path resembling a token**, `f1.YXBlLHdhdnBhY2sATS5mbGFj.flac`, is a valid track (probe `L`). The proposed reader takes no raw path, so it meets that path only inside a token. v0.2.4's zero view relies on syntax: every walked file has an extension from `internal/manifest/extractors.go:183`, whose `.` is outside base64url.

**Length.** Only the operating system caps an indexed path (console uploads stop at 1,024 bytes, `internal/upload/paths.go:51`). A 3,771-byte path made a 5,086-character token and a 5,101-byte query, which v0.2.4 parsed (probe `LONG`); Linux's 4,095 bytes make about 5,520. No client listener sets `MaxHeaderBytes` (`main.go:6407-6438`, `:7327-7340`), so Go's 1 MiB default holds, as quic-go v0.65.0's does (`http3/server.go:173-177`); today's zero view sends up to three bytes per path byte.

**Receipt**, in order; a refusal is the usual envelope, `{"error":"manifest_cursor_stale","message":"this cursor cannot continue; start again from the first page"}`, under `X-Bridge-Protocol: 2`:

| step | request | answer | today (probes `Q`, `EL`) |
|---|---|---|---|
| 1 | `url.ParseQuery` errs: a bad escape in any key or value, a raw `;`, over 10,000 parameters (Go 1.27.3 `net/url/url.go:958-1011`); a literal `+` stays a `+`, as `safeQuery` keeps it (`internal/api/query.go:38`) | `400 bad_request` | the pair dropped: `cursor=%ZZ` gets page one with its total; 10,001 parameters serve the unpaged manifest |
| 2 | two decoded `cursor` keys (`cursor=…&%63ursor=…`), `cursor` with `since`, `cursor` without a positive integer `limit` | `400 bad_request` | the first wins; `since` ignores it; no `limit` serves the unpaged manifest |
| 3 | `cursor` omitted, or present once and empty | page one, with `folders` and `total` | the same |
| 4 | not a well-formed token (strict base64url that encodes back to itself, six fields, the view's fence, field two empty, `g1`, a 16-hex generation, a canonical view, a non-empty `last`), so every legacy cursor: a raw path, a v0.2.4 `f1.` token | `410 manifest_cursor_stale`, before SQL | v0.2.4 restarts an empty `last` at row one, with no total |
| 5 | a token of another view | `410 manifest_cursor_view`, kept for that alone | 410 view |
| 6 | a token of another generation | `410 manifest_cursor_stale` | none: no generation |
| 7 | otherwise | the view's rows after `last`, a fresh token | the same |

## 3. Both cutover directions

Each row holds the declaration fixed; a cell gives the bytes, the branch and the answer. Probe names are Linux observations; proposed-reader cells are predictions.

| issuer to reader | zero | `ape` | `wavpack` | `wavpack, ape` |
|---|---|---|---|---|
| v0.2.3 to proposed | `M.flac` (v0.2.3 sends a path in every view): step 4, 410 stale | same | same | same |
| v0.2.4, `main` to proposed | `M.flac`: step 4, 410 stale | `f1.YXBlAE0uZmxhYw`: 410 stale | `f1.d2F2cGFjawBNLmZsYWM`: 410 stale | `f1.YXBlLHdhdnBhY2sATS5mbGFj`: 410 stale |
| proposed to v0.2.4, `main` | the fence is a key: `format_view.go:144-145`, 410 view, no SQL (`R`) | key `wavpack`: `:148-149`, 410 view (`R`) | key `ape`: 410 view (`R`) | key `wavpack`: 410 view (`R`) |
| proposed to v0.2.3, excluded | the whole token reaches `path > ?`: 200 `[z.flac]`, short, over `[B,z]` and `[T,z]`; 200 `[]`, empty, over `[B.flac]` (`R`, `CV`) | same | same | same |
| control: uninterrupted, proposed | 200, the next page | same | same | same |
| control: ordinary restart, same database | v0.2.3, v0.2.4, `main`: 200 `[z.flac]` (`RESTART`); proposed: 410 stale | same | same | same |
| control: same-version restore | v0.2.3, v0.2.4, `main`: 200 `[z.flac]` (`H`, two stores); proposed: 410 stale | same | same | same |
| v0.2.4 cursor across install and proposed restore, v0.2.4 back | 200 `[z.flac]` (`H`'s bytes): §1's restriction | same | same | same |

**Changed declarations**, which no row above holds. The proposed reader answers 410 view, and so does v0.2.4 to its own token in another view (`CV`). But v0.2.4's fence view takes a proposed token's NUL-led rest and restarts at row one: over `[A.ape, B.flac]`, page one in `ape` is `A.ape`, total 2, and that token presented with `wavpack` gets 200 `[B.flac]` (`CV`). Appending it, the phone holds two rows against a total of two, the stale `A.ape` among them, which retires f2bd885b's claim that such a restart removes nothing served. So a declaration change must discard the walk and start cursorless. The proposed reader enforces that for its tokens; on an old reader only the client can: the pinned app sends `wavpack, ape` on every page *(iOS, unread)*, and the updated one fixes the view per walk (§5). Changed-view continuation is excluded from every support statement.

## 4. The phone

*(iOS, unread)* An uncancelled full scan, evidence pickup off, persistence succeeding: `BridgeSyncActor.swift:1729-1762` into `1596-1599`, `1615-1617`, `1042-1081` and `1522-1531`, through accumulation, the count against the first page's total, the subtraction, the breaker (floor 100, so one candidate passes) and `modelContext.delete`. The bridge columns were observed with two stores, never through `bridge restore`.

| case | served before, after | stored | total | delivered | final cursor | stoppedEarly | lossy | removed |
|---|---|---|---|---|---|---|---|---|
| restore, v0.2.4 | `[M,z]`, `[B,z]` (with `fill`, 1,000 a page) | `B.flac` | 2 (1001) | M, z (`fill`, M, z) | none | false | false | `B.flac` |
| restore, proposed | as above | `B.flac` | 2 (1001) | page two refused, 410 stale | held | walk ends | n/a | none |
| rollback to v0.2.3, pinned view | v0.2.4 `[M,z]`, v0.2.3 `[T,z]` | `T.flac` | 2 (1001) | M, z (`fill`, M, z) | none | false | false | `T.flac` |
| a reader that decodes, same sets | v0.2.4 `[M,z]`, v0.2.4 `[T,z]` | `T.flac` | 2 (1001) | M, T, z (`fill`, M, T, z) | none | false | false | none: count 3 against 2 (1002 against 1001) |
| changed view on v0.2.4 | `[A.ape, B.flac]` | any | 2 | `A.ape` (`ape`), `B.flac` (`wavpack`) | none | false | false | every stored path but those two; `A.ape` kept unserved |

On a refusal the pinned app exits without endpoint failover, same-page retry or apply, its scanner returning failure *(iOS, unread)*: the walk ends, not the sync. A later ordinary sync may use the old watermark for a delta; only a later full scan necessarily starts cursorless. A count mismatch, a repeated cursor and a transport failure leave by other exits.

## 5. The wire contract and recovery

**Recommendation: a coordinated bump to protocol 2.** `PROTOCOL.md:269` makes the cursor an opaque token, echoed, but `:280` and `:516` promise the zero view its last path, the example at `:330` shows one, the bridge's tests assert it (`internal/manifest/format_view_test.go:211-213`; `internal/manifest/manifest_test.go:760`, `:769`, `:785`; `internal/api/manifest_test.go:178`, `:188`), and `:11` bumps the version for a breaking change; `docs/BridgeProtocol.md` mirrors the file byte for byte (`CONTRIBUTING.md:9-21`). `version.ProtocolVersion` (`internal/version/version.go:39`, held at 1 by `TestProtocolVersionIsOne`) becomes 2, which moves health's `protocolVersion` (`internal/api/api.go:1953`), mDNS `pv` (`internal/mdns/mdns.go:513`) and `X-Bridge-Protocol` on every response (`api.go:2946-2951`). The `/v1/` paths stay, and so does the manifest body's `version: 1` (`internal/manifest/scanner.go:4987`).

The pinned app compares `X-Bridge-Protocol` with 1 before it reads status or body, so it refuses every protocol-2 answer, a 200 included; an absent or unparseable header passes, and its sync probe ignores the body's version *(iOS, unread; `PROTOCOL.md:10` agrees)*. So the release waits for a dual-version app and an older-phone policy. `release-meta.json` carries a literal `protocolVersion` 1 and `minClientVersion` `0.0.0` (`.goreleaser.yaml:59`, no `MIN_CLIENT_VERSION` set at release); it must publish 2 and the dual app's version. v0.2.4's updater never reads `protocolVersion`, refuses an install while a token's recorded `X-Client-Version` (`api.go:2980-2981`) is below `minClientVersion`, and skips a token whose version is missing or not semver (`internal/updater/release_meta.go:37-42`, `install.go:393-395`, `updater.go:1164-1171`, the same lines at 762e53d6). Policy: a known v1-only phone holds the automatic install; a phone with no parseable version does not, and stops syncing with the new bridge, safely, until its app is updated, which the 0.2.5 notes say before the install. A v1 alternative would have to be opt-in, keep the zero view's raw path for legacy apps, which then keep today's hazard, and protect or restrict every exposed client; it meets none of the three.

| client, bridge | fresh page | continuation | refusal |
|---|---|---|---|
| legacy zero-view, v1 | raw path, as today | 200, today's restore hazard | none |
| legacy zero-view, v2 | header 2: refused if it compares, else a token | echoed: 200 within a generation | 410 stale, handling unread |
| pinned declaring, v1 | `f1.` token, as today | as today | 410 view: exits *(iOS, unread)* |
| pinned declaring, v2 | refused on the header, a 200 included *(iOS, unread)* | none | none, nothing applied |
| updated, v1 | chosen by health; view fixed; `startedAt` sampled | header 1 checked first | 410, or `startedAt` changed: one cursorless retry |
| updated, v2 | chosen by health; token | header 2 checked first | 410 stale or view: one cursorless retry |

**The updated app** takes the contract for each walk from a fresh `GET /v1/health` (1 or 2; anything else unsupported), fixes it and the declaration, and requires each page's `X-Bridge-Protocol` to match, an absent one failing, before reading status or appending. A manifest 410 or a switch (1 to 2, 2 to 1, a stripped header on page two) spends the same single immediate cursorless full retry, dropping tracks, folders, metadata, total and progress and asking health again. On v1 it reads health before page one and after the last page, two requests a walk, and discards a walk whose `startedAt` changed: set once per invocation (`api.go:564`), a change on one routed instance proves a restart in between. Equal values prove nothing where a share's endpoints reach different instances or the client failed over, so the check assumes one bridge behind them and one endpoint for samples and pages; a failed sample or a mid-walk failover leaves the walk unverified. On exhaustion, an unverified walk or an unsupported version it persists pending-full for the share, applying nothing and advancing no watermark; a scanner recreated over an existing watermark then starts its next ordinary sync cursorless, the automatic reap breaker on, and clears pending-full once that reconciliation commits. Transport retries of a page and cancellation keep their own paths and spend nothing.

## 6. Implementation steps

A red test fails on its parent as shown; a control passes on both.

| step | entry point | test: parent, then acceptance |
|---|---|---|
| U1 | `CrashRollback`, `internal/updater/probation.go:229-246` | schema 62 left by v0.2.4, v0.2.3's binary alone, proposed install with `PreviousVersion` 0.2.3, a page served, probation armed, `ProbationFailedStarts` failed starts, no migration: parent puts v0.2.3 back; refused, reason recorded. Control: `PreviousVersion` 0.2.4 rolls back |
| U2 | `Updater.Rollback`, `internal/updater/install.go:684-778` | new data dir, no marker, a page served, `.bak` v0.2.3: parent swaps it in; refused. Control: a marker and `.bak` v0.2.4: swapped |
| B1 | `runServe`, `api.New`, `pagePath`, `manifestHandler` | serve over `[M,z]`, page one in each view, stop, `bridge restore` of `[B,z]`, start, replay: parent 200 `[z.flac]` in all four views; 410 stale in all four. Control: then cursorless, 200 `B.flac`, total 2 |
| B1 | same | same-lineage snapshot carrying the page-one epoch, restore killed after the rename (`afterDatabaseCopy`, `internal/backup/backup.go:956-958`) and before the mint, reopened through serve's normal admission: parent 200 `[z.flac]`; the store refuses to open, or 410 stale |
| B1 | same | the launcher's stop, restore and start under one PID: parent 200 `[z.flac]`; 410 stale, then cursorless 200 `B.flac`. Control: a token from the LAN listener continues on HTTP/3 and the tailnet's: 200 |
| B1 | `manifestHandler` | `%ZZ`: parent 200 page one, every view; `x=%ZZ` beside a path, two decoded `cursor` keys: parent 200 `[z.flac]` zero, 410 view declared; `since` with `cursor`, no `limit`, 10,001 parameters: parent 200 unpaged; all 400. A raw path (parent 200 zero, 410 view declared), a v0.2.4 token (parent 200 in its view), an empty `last` (parent 200 page one, no total): 410 stale. Control: one empty `cursor`, page one |
| B1 | `pagePath`, walks | controls: a frozen copy of v0.2.4's `pagePath` fed each token, own view 410 view and fence view restarting (the excluded case); a changed view at the proposed reader, 410 view on parent and child; uninterrupted walks at 1 and 1,000 in each view, `TestEachViewPagesItsOwnRowsAndACursorContinuesOnlyItsView` among them |
| B1 | `PROTOCOL.md`, versions | `TestEverySentErrorCodeIsInTheProtocolTable` red until the stale row; `TestProtocolVersionIsOne` set to 2; the raw-path assertions of §5 become token assertions; a golden of a paginated page (none exists) and its assertion |
| R | `.goreleaser.yaml:59`, the release workflow | the published `release-meta.json` read back: parent `protocolVersion` 1 and `minClientVersion` `0.0.0`; 2 and the dual app's version. Controls at 762e53d6: its updater against that file refuses the install beside a token at a known v1-only version, and installs beside one that reports none (the policy's case) |
| I1 | `BridgeSyncActor.swift:1729-1762` *(unread)* | control: page two refused, `B.flac` kept. A fresh bounded cursorless request with a clean accumulator: parent none; 1 to 2, 2 to 1 and a stripped page-two header discard and retry: parent appends; pending-full outlives a recreated scanner: parent has none |

**PRs.** U (U1, U2) changes no wire and may merge first. B carries `PROTOCOL.md`, the error-table row, the version checks, the golden, the raw-path tests, the wire rule it changes (the format-gate bullet of `.claude/rules/wire.md`, which keeps the zero view's raw path), an `ops/engineering-log/` entry and the 0.2.5 notes' way back (§1's procedure); its iOS companion carries the verbatim `docs/BridgeProtocol.md`, the fixtures and I1, and the two merge together. Release order, whatever the merge order: the dual-version app ships first, then one bridge release holding U and B whose `release-meta.json` carries 2 and that app's version; no build of `main` holding B is deployed to a bridge whose phones run an older app.

## 7. Probe record

Observed on Linux, not on the reference macOS 27.2.1 arm64 host, which no run here reached; f2bd885b's probe ran on the same Linux host. The test function is `Test` followed by `B1169ProbeR2`; nothing of it was kept.

```text
host:    Linux 7.0.0-38 x86_64 (Ubuntu 26.04.1), go1.27.3 linux/amd64, GOTOOLCHAIN=local, GOFLAGS=-mod=readonly, GOMAXPROCS=8; each revision a git archive with a temporary test file in internal/api. fixture: per bridge a fresh store scanned from the files listed (bodies "not a real audio file"), api.New over manifest.NewProvider, manifest rate 0, one tokens.json shared; httptest server; Authorization, Accept-Encoding: identity, X-Bridge-Formats as listed
run:  TMPDIR=<scratch> GOMAXPROCS=8 GOTOOLCHAIN=local go test -count=1 -run 'B1169ProbeR2$' -v ./internal/api/   0ddb8c72 (v0.2.3) exit 0, 4.3 s; 762e53d6 (v0.2.4) exit 0, 4.5 s; 2a83029d (main) exit 0, 4.7 s, its 92 answers v0.2.4's
H     limit=1 on MZ: M.flac, total 2, cursor M.flac | f1.YXBlAE0uZmxhYw | f1.d2F2cGFjawBNLmZsYWM | f1.YXBlLHdhdnBhY2sATS5mbGFj (v0.2.3: M.flac in every view); BZ with it: 200 [z.flac], no cursor
P     limit=1000: fill+M+z gives fill and M.flac, total 1001; fill+B+z with the cursor: 200 [z.flac]. RESTART: a second api.New over MZ's store, the H cursors: 200 [z.flac] (every tag)
RB    f1.YXBlLHdhdnBhY2sATS5mbGFj, "wavpack, ape", on TZ: v0.2.3 200 [z.flac], no cursor (fill: the same); v0.2.4 [T.flac] + f1.YXBlLHdhdnBhY2sAVC5mbGFj, then [z.flac] (fill: [T.flac, z.flac])
CV    [A.ape, B.flac] at v0.2.4: ape page one A.ape, total 2, next f1.YXBlAEEuYXBl; wavpack page one [B.flac], total 1; f1.YXBlAEEuYXBl with wavpack 410 view; fenced ape token with wavpack 200 [B.flac], with ape 410 view; fenced wavpack token with ape 200 [A.ape] + cursor. v0.2.3 (no .ape): fenced tokens 200 []
Q     MZ: cursor= and cursor omitted: page one, total 2; cursor=%ZZ: the same; x=%ZZ, %ZZ=1 or a;b=1 beside cursor=M.flac: the pair dropped, 200 [z.flac] zero, 410 view declared; cursor=M.flac&cursor= and %63ursor=M.flac&cursor=: the first wins; cursor=&cursor=M.flac: page one; no limit, or since: 200 [M.flac, z.flac] unpaged; limit=0, limit=abc: 400; 10,001 parameters: 200 unpaged (every tag). PLUS, zero view over [A B.flac, A+B.flac, z.flac]: cursor=A+B.flac 200 [z.flac]; cursor=A%20B.flac 200 [A+B.flac]
EL    v0.2.4: f1.YXBlLHdhdnBhY2sA ("wavpack, ape") and f1.YXBlAA (ape): 200 [M.flac] + cursor, no total
L     f1.YXBlLHdhdnBhY2sATS5mbGFj.flac before z.flac: page one that path, page two 200 [z.flac], both views (every tag)
R     fenced token in its own view, on BZ and on TZ: 410 view x4 (v0.2.4, main), 200 [z.flac] x4 (v0.2.3); f1.b64u(key NUL M.flac NUL gen) in its view and c2.b64u(gen NUL key NUL M.flac) in the zero view: 200 [z.flac] (every tag); %00g1: 200 [B.flac]
LONG  a 3,771-byte path: zero query 3,816 B; v0.2.4 token 5,047 characters; proposed token 5,086 (query 5,101 B): v0.2.4 410 view, v0.2.3 200 [z.flac]
```

## 8. Recommendation and owner decisions

**Recommendation:** the generation-bound fenced token under protocol 2, the floor enforced in the updater, U then B with its iOS companion, released after the dual-version app. Decided, with reasons: a restart ends walks in progress (restore's durability stays as it is, at a walk per phone caught mid-walk); `manifest_cursor_view` for a view mismatch alone, `manifest_cursor_stale` for every other unusable continuation, `400 bad_request` for an unreadable query (a client acts on the three alike; the codes keep the diagnosis); one immediate cursorless retry, then pending-full (bounded, and no partial walk applied); the header checked before status, and the `startedAt` bracket on v1 (the only signals an old reader gives).

**Owner decisions:**

1. The floor: mid-walk rollback to v0.2.4 alone, under §1's conditions; v0.2.3 only through the procedure, and automatic recovery to it given up.
2. The client rollout: the dual-version app before 0.2.5, `minClientVersion` set to it, and phones that report no version left to stop syncing until updated.
3. Confirmation, at 410f27f1, of every iOS claim marked unread.
