# B1169: a manifest continuation bound to the bridge that issued it (design)

A design decision for 0.2.5. Pins: bridge `main` 2a83029d (this branch's base), `v0.2.4` 762e53d6 (the deploy ledger's row, `ops/deployment-runbook.md:638`; the tag itself is not in the clone these runs used), `v0.2.3` 0ddb8c72. The iOS pin, 410f27f1, could not be read where this was written (a private repository, no clone), so every claim about the phone is the brief's premise, marked *(unread)*, for the companion PR to confirm at the lines cited. Library paths are synthetic; `fill` is the 999 tracks `A/0001.flac` to `A/0999.flac`, which sort before `B.flac`.

## The hazard

A phone holds `B.flac`. Its full sync reads page one from a bridge serving `[M.flac, z.flac]`; a stopped-service `bridge restore` then puts back `[B.flac, z.flac]`; the restarted bridge, which still takes the phone's token, answers the old cursor with the page after `M.flac`. The phone ends with two distinct paths, the total it was promised and a normal end of paging, and its full-scan subtraction removes its `B.flac` row, which the bridge serves. Observed on the real handler and store (the probe record ends this memo):

| reader | view (header sent) | page 1, before | cursor | page 2, restored |
|---|---|---|---|---|
| v0.2.3 | any (it reads none) | `M.flac`, total 2 | `M.flac` | 200 `z.flac`, no cursor |
| v0.2.4, main | zero (compatibility) | `M.flac`, total 2 | `M.flac` | 200 `z.flac` |
| v0.2.4, main | `ape` (compatibility) | same | `f1.YXBlAE0uZmxhYw` | 200 `z.flac` |
| v0.2.4, main | `wavpack` (compatibility) | same | `f1.d2F2cGFjawBNLmZsYWM` | 200 `z.flac` |
| v0.2.4, main | `wavpack, ape` (the pin sends it on every page) | same | `f1.YXBlLHdhdnBhY2sATS5mbGFj` | 200 `z.flac` |
| all three, `limit=1000` | zero; `wavpack, ape` | `fill` and `M.flac`, total 1001 | `M.flac`; at v0.2.4 and main the pin's view gets `f1.YXBlLHdhdnBhY2sATS5mbGFj` | 200 `z.flac` |

`f1.YXBlLHdhdnBhY2sATS5mbGFj` is `ape,wavpack`, NUL, `M.flac`, so in every row the bytes reaching `WHERE path > ?` are `M.flac`. The rollback example (§3, §4) differs exactly there: what reaches the query is whatever an old reader makes of a proposed token.

## 1. The supported mid-traversal rollback floor

No document commits a rollback range for 0.2.5: the 0.2.4 notes document only 0.2.4 to 0.2.3 (`ops/release-notes-v0.2.4-draft.md:78-85`), and the deploy ledger each deploy's one-step binary swap (`ops/deployment-runbook.md:634-639`). Proposed policy, for the owner's approval:

- **Rollback followed by a fresh traversal** is supported to every tag a documented way back reaches: a cursorless page one is right on every reader (probe `Q`).
- **Rollback while a phone holds a cursor the proposed bridge issued** is supported to **v0.2.4**, the oldest and only supported tag through v0.2.4. Builds of `main` since read the same way (the probe's 42 requests answered alike in status, code, paths, total and cursor).
- **First excluded reader: v0.2.3.** It hands any cursor straight to `path > ?`, so no token can make it refuse, and a proposed token becomes a byte position unrelated to its path (§3). Older tags read alike (v0.1.1 to v0.1.3 through `r.URL.Query()`, v0.1.4 on through `safeQuery`); v0.1.0 has no paging.

| tag | HTTP handoff | parse or pass-through | refusal | path query |
|---|---|---|---|---|
| v0.2.3 | `internal/api/api.go:2585`, `:2610`, `:2611` | `internal/manifest/scanner.go:4786` passes it on | none | `internal/manifest/store.go:5143` |
| v0.2.4 | `internal/api/api.go:2704`, `:2729`, `:2730` | `internal/manifest/scanner.go:4971`, `internal/manifest/format_view.go:138-152` (zero view literal `:147`, declared path `:151`), `:156-173` | `format_view.go:145`, `:149`; `api.go:2731-2733` 410 | `scanner.go:4978`, `store.go:5463` |
| main | `api.go:2711`, `:2736`, `:2737` | as v0.2.4 | as v0.2.4; `api.go:2738-2740` | as v0.2.4 |

Once the proposed bridge has served a page, only one automatic way back remains. The early rollback refuses once the data dir was opened (`internal/updater/configcheck.go:501`), the console's Roll back once a version other than the backup's opened it (`internal/updater/state.go:700-711`), and the crash rollback once the store was migrated or restored (`internal/updater/probation.go:238`; a restore records itself as a store change, `TestARestoreThatWouldMigrateIsRefusedWhileTheInstallAwaitsItsConfirmation`). So the crash rollback alone acts, to the version the install replaced, over a store no migration or restore changed, and never to v0.2.3: an install over 0.2.3 migrates the store from schema 60 before its first page. The exclusion binds the operator's manual swap alone.

## 2. The continuation and the decision at receipt

Every view gets one shape (the four tokens for instance `0011223344556677` and `M.flac`, as the probe emitted them):

```text
token    = "f1." b64u( fence NUL NUL "g1" NUL instance NUL view NUL last )
b64u     = unpadded base64url (base64.RawURLEncoding)
fence    = "wavpack", or "ape" where view is "wavpack"
instance = 16 lowercase hex: 64 random bits serve draws once per process
view     = the request's formatgate key: "", "ape", "wavpack", "ape,wavpack"
last     = the page's last path (no indexed path holds NUL)
zero         f1.d2F2cGFjawAAZzEAMDAxMTIyMzM0NDU1NjY3NwAATS5mbGFj
ape          f1.d2F2cGFjawAAZzEAMDAxMTIyMzM0NDU1NjY3NwBhcGUATS5mbGFj
wavpack      f1.YXBlAABnMQAwMDExMjIzMzQ0NTU2Njc3AHdhdnBhY2sATS5mbGFj
ape,wavpack  f1.d2F2cGFjawAAZzEAMDAxMTIyMzM0NDU1NjY3NwBhcGUsd2F2cGFjawBNLmZsYWM
```

The fence is for old readers. v0.2.4 takes what precedes the first NUL as the view's key (`format_view.go:165`), finds a canonical key that is not the request's, and refuses with 410 in every view (§3). The second NUL begins what v0.2.4 would take as the path, so a replay in the fence's own view restarts at that view's first row instead of continuing after `last`.

**Generation.** It is the serving instance, drawn beside `startedAt` (`internal/api/api.go:564`) by the one `api.New` serve makes (`cmd/bridge/main.go:4987`), which every listener shares (`:6395-6409`, `:7329`). It changes at every serve start and is never stored. A replaced database is served only by a later process: the one restore, `bridge restore` (`cmd/bridge/backup.go:578`), refuses to run beside serve (it holds the data dir's lock serve holds, and the store's lifetime lock exclusively). No replacement is therefore served under an instance a pre-restore cursor carries.

**The backup epoch, rejected.** `Store.BackupEpoch` (`internal/manifest/sync_epoch.go:26`) changes only when a restore completes, so a cursor bound to it needs a fresh identity at promotion, which the pin lacks: the database's rename (`internal/backup/backup.go:941`) precedes the deferred mint (`:646`, `:972`), and the full restore writes no journal (`internal/manifest/restore_journal.go:13-21`), so a same-lineage snapshot interrupted between the two reopens through normal admission under the page-one epoch. The instance needs no identity at promotion, and the deferred mint stays as it is. Its cost: any restart, not only a restore, ends a walk in progress.

**Receipt**, in order:

1. no `cursor` key, or `cursor=`: page one, with `folders` and `total`, as every tag answers.
2. a `cursor` value that does not percent-decode (`?limit=1&cursor=%ZZ`), or a second `cursor` key: `400 bad_request`. Today `url.ParseQuery` drops the pair (`internal/api/query.go:39`) and page one comes back, `total` included.
3. anything that is not a well-formed token (strict base64url that encodes back to itself, six NUL-separated fields, the fence its view's, field 2 empty, field 3 `g1`, a 16-hex instance, a canonical view, a path): `410 manifest_cursor_stale`. Every legacy cursor lands here (a raw path from any tag, a v0.2.4 `f1.` token, whose second field is its path), and so does a decoded but invalid one (`f1.@@`, a bogus key).
4. a token of another view: `410 manifest_cursor_view`, as today.
5. a token of another instance: `410 manifest_cursor_stale`.
6. otherwise, the rows after `last` in the view, with a fresh token.

A refusal is the usual envelope, `{"error":"manifest_cursor_stale","message":"this cursor was made before the bridge's last start; start again from the first page"}`, under the `X-Bridge-Protocol: 1` every response carries (`internal/api/api.go:2943-2948`).

**A path that resembles a cursor.** `f1.YXBlLHdhdnBhY2sATS5mbGFj.flac` is a valid scanned track. The proposed reader never emits or takes a raw path, so it meets that one only as a token's `last`, and nothing rests on path syntax. v0.2.4's zero view does rely on it: the path reads as a path because its `.` is outside base64url (probe `L`), and every walked path ends in an extension the walk gates on (`internal/manifest/extractors.go:183`).

## 3. Both cutover directions

The declaration is held fixed. A cell naming a probe scenario was observed; every cell at the proposed reader is a prediction.

| issuer to reader | zero | `ape` | `wavpack` | `wavpack, ape` |
|---|---|---|---|---|
| v0.2.3 to proposed | `M.flac`: step 3, 410 stale | same | same | same |
| v0.2.4 to proposed | `M.flac`: 410 stale | `f1.YXBlAE0uZmxhYw`: 410 stale | `f1.d2F2cGFjawBNLmZsYWM`: 410 stale | `f1.YXBlLHdhdnBhY2sATS5mbGFj`: 410 stale |
| proposed to v0.2.4, main | the fence is a key, `:145`: 410 view (`R3`) | fence not its key, `:149`: 410 view (`R3`) | same (`R3`) | same (`R3`) |
| proposed to v0.2.3, excluded | literal `f1.d2F2…`: 200 `z.flac` (`R3`) | same | same | same |
| control: uninterrupted, proposed | 200, the next page | same | same | same |
| control: same-version restore, proposed | another instance: 410 stale | same | same | same |
| control: same-version restore, v0.2.4 | 200 `z.flac` (`H`) | same | same | same |
| v0.2.4 cursor held across install, restore on proposed, v0.2.4 back | 200 `z.flac` (`H`'s bytes) | same | same | same |

**Changed-view replay.** The proposed reader answers 410 view. v0.2.4 answers 410 view except in the fence's view, where it takes the NUL-led path and restarts at the view's first row (`R4`: 200 `B.flac`); a restarted walk is delivered every row the reader serves, so nothing served is removed. A v0.2.4 token at the proposed reader is 410 stale in any view.

**The rollback example's bytes.** Naive encodings fail as the brief expects: `f1.` with key, NUL, `M.flac`, NUL, instance is taken in its matching view with `M.flac` NUL `0011223344556677` as the path (`R1`: 200 `z.flac`), and a new prefix is a literal in the zero view (`R2`: 200 `z.flac`). A NUL-led token restarts at every literal reader (`R5`: 200 `B.flac`) but refuses nothing and sends U+0000 through a client nobody here could read; rejected.

**v0.2.4's own cursor**, held when the proposed release is installed, is the one unsafe acceptance on a supported tag, and the phone never meets the proposed reader. Restriction: from the proposed release's first restore of a data dir, rollback to v0.2.4 is not supported. The crash rollback refuses it automatically once the restore is recorded (`probation.go:238`, `TestCrashRollbackDecidesOnTheMarkerAlone`); the console's and the early rollback already refuse once the proposed version has opened the data dir (`TestARollbackIsRefusedOnceTheVersionItRollsBackFromOpenedTheDataDir`); the 0.2.5 notes' way back tells the operator not to swap the binary across such a restore. Against the unattended crash rollback the policy holds by construction: with no restore and no migration, v0.2.4 continues its own cursor rightly and refuses a proposed one. Against the operator it is a documented rule whose residue is the exposure v0.2.4's own same-version restore has today; a restart alone changes nothing at v0.2.4, which keeps no instance. A phone starts again safely as after any refused or failed walk: the walk is dropped before `applyManifest`, and the next full scan asks for page one without a cursor.

## 4. The phone

*(unread)* An uncancelled full scan, evidence pickup off, ordinary distinct tracks, persistence succeeding: `BridgeSyncActor.swift:1729-1762` into `1596-1599`, `1615-1617`, `1042-1081` and `1522-1531`.

| example, reader | served before, after | phone row | total | delivered | final cursor | stoppedEarly | lossy | removal |
|---|---|---|---|---|---|---|---|---|
| restore, v0.2.4 | `fill`+M+z, `fill`+B+z | `B.flac` | 1001 | `fill`, M, z | absent | false | false | {`B.flac`} |
| restore, proposed | same | `B.flac` | 1001 | page 2 refused | token held | walk dropped | n/a | none |
| rollback, naive token, v0.2.4 | proposed `fill`+M+z, snapshot `fill`+B+z | `B.flac` | 1001 | `fill`, M, z | absent | false | false | {`B.flac`} |
| rollback, fenced, v0.2.4 | same | `B.flac` | 1001 | page 2 refused, 410 view | token held | walk dropped | n/a | none |
| rollback, fenced, v0.2.3 | same | `B.flac` | 1001 | `fill`, M, z | absent | false | false | {`B.flac`} |

The breaker, given one candidate, lets it through *(unread)*, so the subtraction decides. A refusal carries `X-Bridge-Protocol: 1`, so the pinned client's equality check passes and it reads the status; its non-200 branch returns before `applyManifest`, with no retry of the same cursor *(unread; the companion PR's control, page two refused and `B.flac` kept, should pass already)*. That ends this walk only; the next sync's full scan starts cursorless at page one. A count mismatch, a repeated cursor and a transport failure leave by other exits.

## 5. The wire contract

`PROTOCOL.md:269` (an opaque token, echoed) is the rule kept. `:280`, `:516` and the example at `:330` promise the zero view its last path and are rewritten: every cursor is an opaque token naming the serving instance, the formats and the page's last path. `410 manifest_cursor_stale` joins the error table beside `manifest_cursor_view` (`:2539`), and `400 bad_request` covers a cursor the query cannot carry. This is wire-visible: the bridge PR carries `PROTOCOL.md`, and the iOS PR its verbatim `docs/BridgeProtocol.md`, any fixture holding a `nextCursor` (no bridge golden or exporter holds one) and the client change.

| client to bridge | fresh page | continuation | after a refusal |
|---|---|---|---|
| pinned to proposed | as today; it already gets an `f1.` token in its view | echoed; 200 within one process | 410: walk dropped, next sync at page one *(unread)* |
| pinned to v0.2.4 | as today | as today | as today (§3's restriction) |
| app declaring nothing to proposed | a token where a path was | echoed, if it keeps `:269` *(unread)* | as pinned |
| updated to proposed | as pinned | as pinned | 410: walk discarded, one cursorless restart |
| updated to v0.2.3, v0.2.4 | as today | as today | a `startedAt` that changed discards the walk |

The updated client reads `/v1/health`'s `startedAt` before page one and after the last page and discards a walk that spans a restart, as every restore does. That covers, for updated phones, what no bridge change reaches: the old readers and a cursor held across an install. `startedAt` is in health at v0.2.3 (`api.go:1464`) and v0.2.4 (`api.go:1550`), so the client selects no contract: one contract, the same fields from every bridge.

`ProtocolVersion` stays 1. The pinned client compares `X-Bridge-Protocol` for equality before it reads status or body, so a bump would refuse every answer of a new bridge, a 200 first page included. Kept at 1, the change is additive under `:269`: the same field, opaque as documented, and one more 410 code on a route that already answers 410.

## 6. Implementation steps, then owner decisions

| step | entry point | red-first test, failing on its parent | acceptance |
|---|---|---|---|
| S1 (lands with S2) | `pageCursor`, `pagePath`, `buildManifestPageGated`, `manifestHandler` | serve over M,z; page one; stop; `bridge restore` of a B,z snapshot holding the token, files set to match; boot; replay. Parent: 200 `z.flac` | 410 stale |
| S1 | same | a same-lineage B,z snapshot carrying the page-one epoch; restore killed after the rename, before the mint (`manifest.SetBeforeEpochMintForTest`); boot through normal admission; replay. Parent: 200 `z.flac` | 410 stale |
| S1 | same | v0.2.4's `pagePath` frozen as a test copy, fed every view's token. Parent: continued | 410 view in each fixed view; the fence's view restarts at row one |
| S1 | `manifestHandler` | `%ZZ`, a second key, `f1.@@`, a raw path, a v0.2.4 token. Parent: 200 each | 400, 400, 410, 410, 410 |
| S1 | `PROTOCOL.md` | the new code sent with no row: `TestEverySentErrorCodeIsInTheProtocolTable` fails | it and `TestEveryProtocolErrorRowIsSent` pass with the row |
| S1 | walks | `TestEachViewPagesItsOwnRowsAndACursorContinuesOnlyItsView`, `TestAPageCursorContinuesOnlyItsOwnView`, at 1 and 1000 (pass on the parent) | every view still paged whole |
| S2 iOS | `BridgeSyncActor.swift:1729-1762` | page two refused, `B.flac` kept (passes already); recovery: one cursorless request, first accumulator discarded (parent: none); `startedAt` changed (parent: `B.flac` removed) | as stated |
| S3 | 0.2.5 notes | none | the way back to 0.2.4 excludes a swap across a 0.2.5 restore |

**Recommendation:** the instance-bound fenced token, S1 and S2 landing together, then S3; floor v0.2.4.

**Owner decisions:**

1. Approve the floor: mid-walk rollback to v0.2.4 alone; v0.2.3 and older for fresh walks only. Its cost: going back to 0.2.3 risks removals on any phone mid-walk, and no operator can see whether one is.
2. Accept that every serve restart ends walks in progress: one more walk per phone caught mid-walk, about fifty pages at 50,000 tracks.
3. Accept the manual residue (rollback to 0.2.4 across a 0.2.5 restore, exposed as 0.2.4's own restore is today), or have 0.2.5's restore leave an entry at `bridge.db-restore.json`, which 0.2.4's opener refuses past, so 0.2.4 stays off that data dir until someone removes it by hand.
4. A new code, `manifest_cursor_stale`, or `manifest_cursor_view` widened to mean any cursor that cannot continue.
5. Have the iOS repository confirm what could not be read here: the opaque echo, the 410 exit before `applyManifest`, and that no shipped app reads a cursor as a path.

## Probe record

Native Linux 7.0.0 x86_64 (amd64), Go 1.27.3, `GOTOOLCHAIN=local`, `GOFLAGS=-mod=readonly`, `GOMAXPROCS=8`; not the reference macOS 27.2.1 arm64 host. Each tag was extracted with `git archive <commit>` into a scratch tree, a temporary `internal/api` package test was added there and run alone, and nothing of it was kept. Its fixture: `api.New` servers over `manifest.NewProvider`, each over a fresh store scanned from files named as listed (bodies `not a real audio file`, indexed as refused rows), the manifest rate limit at 0, all sharing one `tokens.json`; the restored bridge is a second server over the restored set, since the reader reads nothing of the restore. Every request carries the token, `Accept-Encoding: identity` and the header shown.

```text
v0.2.3 0ddb8c725054a3dc7af84cdcc5652527e96f8c92 exit 0; v0.2.4 762e53d6976a3354976eda9f8149af1e5f43cb5e exit 0; main 2a83029de4cc0c4e35a97e769da3b81839385081 exit 0
cmd (in each copy): go test -count=1 -run '^<the probe>$' -v ./internal/api/
H   limit=1, each view: M,z gives M.flac total 2 + cursor; B,z with it gives 200 [z.flac], no cursor (all three)
P   limit=1000, zero and "wavpack, ape": fill+M+z gives 1000 rows to M.flac, total 1001; fill+B+z gives 200 [z.flac] (all three)
Q   cursor omitted, cursor=, cursor=%ZZ: 200 [M.flac] total 2 in both views (all three)
Q   f1.@@, f1.Ym9ndXMATS5mbGFj: zero 200 [z.flac]; "wavpack, ape" 410 manifest_cursor_view (v0.2.4, main), 200 [z.flac] (v0.2.3)
L   zero over f1.YXBlLHdhdnBhY2sATS5mbGFj.flac, z.flac: that path, then 200 [z.flac] (all three)
R1  f1.b64u(key NUL M.flac NUL 0011223344556677) in its view, on B,z: 200 [z.flac] (all three)
R2  c2.b64u(instance NUL view NUL M.flac): zero 200 [z.flac], declared 410 view (v0.2.4, main); 200 [z.flac] everywhere (v0.2.3)
R3  fenced token in its own view, on B,z: 410 manifest_cursor_view in all four (v0.2.4, main); 200 [z.flac] in all four (v0.2.3)
R4  fenced token in the fence's view: 200 [B.flac] + f1 cursor; ape's token in zero: 410 view (v0.2.4, main); 200 [z.flac] (v0.2.3)
R5  cursor=%00g1, zero, on B,z: 200 [B.flac], cursor B.flac (all three)
```
