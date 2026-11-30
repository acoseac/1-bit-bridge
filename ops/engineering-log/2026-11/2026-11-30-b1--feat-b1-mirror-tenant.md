## 2026-11-30 — B1: the tenant bridge's copy route, its tables and the sync scope

Branch `feat/b1-mirror-tenant`, from main `230e2cbf` (B1004 PR 3a merged there as `ed64e8f6`,
#1591). A tenant bridge keeps a home bridge's copy: the home bridge uploads through routes a new
`sync` token reaches, the app asks for a copied file's read capability with its full token, and
the control plane drops copies through the CLI. Off by default (`mirror.enabled`). One half of a
Mirror-PR pair: the app copies `PROTOCOL.md` and decodes `mirror_answers.json`. The rules are
`.claude/rules/mirror.md`'s, with lines in `auth-tls.md` (the scope, the sync code, the pairing
entry's one exception), `wire.md`, `sqlite.md`, `direct-media.md`, `config-lifecycle.md` and
`cli-serve.md`.

### The premise, checked at 230e2cbf

- Tokens had no scope: `auth.Token` is `internal/auth/auth.go:99-126`, and `authed`
  (`internal/api/api.go:2961-2994`) validates at `:2968`, records the client version at
  `:2973-2975` and binds the device at `:2982-2987`, so any valid token reached every authed
  route; `PROTOCOL.md:47` and `:2495` reserved 403 `forbidden` with no route sending it. An older
  binary decodes `tokens.json` into its `Token` (`auth.go:261-265`) and rewrites it whole
  (`:461`). `healthCallerIsAuthenticated` is `api.go:1884` here (`:1871` at `331c7f7d`).
- `POST /v1/pairing/redeem` is `internal/api/route_classification.go:360`, its handler
  `pairing_redeem.go:58`, its body `{code}` at `:24-26`, its rotation `RotateIfHash` at `:84` and
  its answer `{token, tokenId}` at `:30-33`; its codes live in serve's memory (ten minutes,
  `internal/pairingcode/pairingcode.go:44`, issued at `internal/admin/pairing.go:109`).
- The migrations start at `internal/manifest/store.go:454`, never reordered (`:451-453`), v62 at
  `:2759`; the ladder's schema is `TestTheLadderSchemaIsTheLadders`'s, written with
  `BRIDGE_UPDATE_LADDER_SCHEMA=1`.
- 3a's reader starts while `mirror.enabled` is on (`cmd/bridge/serve_direct_media.go:35`,
  `main.go:4199`) and publishes the library hold; its transport is `directmedia.Signer`
  (`internal/directmedia/signer.go:43`) and its fake `directmediatest.Start`.
- `scripts/rules-for.py` named `auth-tls.md` and `config-lifecycle.md` for `auth.go`, `auth-tls.md`
  and `wire.md` for `pairing_redeem.go`, `wire.md` for `route_classification.go`, and
  `enrichment.md`, `jobs.md`, `lyrics.md`, `scanner.md`, `sqlite.md` and `wire.md` for `store.go`.
  The login ticket's rules are `auth-tls.md:368`, the pairing entry's "issues none" `:493`;
  `auth-tls.md` keeps its long forms itself.

### What was built

- **The `sync` scope.** `auth.SyncStore` over `synctokens.json` beside `tokens.json` (0600, each
  token's id, bridge, hash and times; its own lock for each write, staged, synced and renamed;
  another process's write read at the next validation by its file's identity, size and mtime). The
  route registry gives each route its scopes (`routeScopes`, the zero value a full token's), and
  the router's gate (`scopeGate`, `internal/api/scopes.go`) judges them before the handler, so
  before `authed`'s side effects; `auth.Store.Holds` tells a full token on a sync route apart
  without recording anything.
- **The sync code.** `auth.SyncCodes`: one 0600 file a code (`synccode-<sha256 hex>.json`, ten
  minutes, 32 live at most), issued by `bridge pair --scope sync --bridge-id <id> --code-only`
  and redeemed by serve at `POST /v1/mirror/redeem`, which reads, removes and only then judges,
  and answers every refusal with the same 410 `sync_code_invalid`.
- **The tables.** v63 `mirror_objects` (a live digest unique per bridge through a partial index)
  and v64 `mirror_files`, written in `internal/manifest/mirror.go`, each change one
  `BEGIN IMMEDIATE` that asks the library hold's fence first.
- **The copy route.** `internal/mirror` (each body's strict shape, the signer's mirror requests
  and the closed mapping of their answers, the capability checks, the service the handlers call),
  `internal/api/mirror.go` (the six routes, the error header's helper) and serve's wiring
  (`cmd/bridge/serve_mirror.go`).
- **The CLI.** `bridge mirror drop --bridge <id>` (with `--all`, or `--root` and `--path`),
  `pending-deletions`, `deleted` and `usage`, and `bridge token revoke-scope sync --bridge <id>`,
  each with `--json`, each asking `refuseDataDirAway` first: `drop` and `revoke-scope` require
  `--bridge`, and `usage` reports every bridge's totals by default, `--bridge` a filter.
- **The setting.** `mirror.uploadHost` (`BRIDGE_MIRROR_UPLOAD_HOST`), environment only, failing
  closed, required while the copy is on; `config.MirrorCannotRun` names what the copy cannot run
  without.
- **`PROTOCOL.md`.** The Mirror section (the tokens, a copied file and its opaque version, the
  library hold, the errors, how the app loads a copied track and when it falls through), each
  route, the scope's paragraph in place of the reserved 403, and every new code's row.
- **The app's fixture.** `TestExportIOSMirrorFixtures` renders through the router every answer
  the app reads and, with `BRIDGE_EXPORT_IOS_FIXTURES` set, writes `mirror_answers.json`.

### Decided here, and why

- A redemption ends the bridge's other sync tokens in the same write: one home bridge, one live
  secret, so a re-link through a new code leaves no older token reaching the copy.
- The signer's 404 for a reservation (an upload naming its id, a commit, an abort) is 410
  `reservation_gone`, so a home bridge starts the file again instead of asking for an id the
  signer has let go.
- `mirror_objects` is v63 and `mirror_files` v64, the reverse of the item's listing: the files'
  foreign key names the objects.
- `bridge tokens` is `bridge token`, so `bridge tokens revoke-scope sync --bridge <id>` runs as
  the control plane writes it.
- A malformed sync code is the same 410 as every other refusal, never a 400: one answer for
  every code that does not redeem.
- While the copy is off its routes answer 404 before any token is asked for: the route is not
  there, whatever the bearer.
- The status shows the library hold and never refuses for it, since a client learns a hold's
  release there; it asks the signer for its figures only while the hold admits.
- The signer's mirror requests (`POST /v1/mirror/admit`, `commit`, `abort` and `read`,
  `GET /v1/mirror/usage`, on 3a's transport) and their bodies are this PR's proposal, for the
  signer's side to implement.
- `mirror.uploadHost` is a new leaf, so an upload capability is held to a host in a tenant with
  direct media off too.
- A body is bounded at 64 KiB, not 4 KiB: at 4 KiB a path near its 4,096-byte bound, valid by
  the same section, could never be sent (found writing these docs; `PROTOCOL.md` now states the
  root's and the path's bounds beside it).
- The error header's helper (`errorCodes`, `markedForErrorCodes`) takes the names and the shape
  of B1004 PR 3b's, which has not merged, so whichever merges second folds the two into one.

### Red first, and the negative controls

Every new test fails at the base by construction: at `230e2cbf` no sync token, copy route, table
or verb exists, so none of them builds there. What each one tells apart is shown by a negative
control, predicted before it ran, on the committed tree, its mutation an exact-once replacement
restored from memory, the tracked tree clean after each.

- 1a, the scope gate skipped: red as predicted, `TestASyncTokenReachesTheCopysRoutesAlone`,
  `TestAFullTokenIsRefusedOnTheSyncRoutes`, `TestEveryRouteTakesItsScopes`,
  `TestACopyThroughTheRouter`, `TestTheStatusShowsASyncTokenItsOwnBridge`,
  `TestASyncCodeRedeemsOnceOnItsOwnRoute`, `TestServeRedeemsTheSyncCodeTheCLIIssued` and
  `TestATenantWithAHostedLibraryAndAMirror`, and one red not predicted,
  `TestEveryCopyRouteIs503WhileItsSettingsCannotRun`, whose last case is the gate's (a full token
  on upload is 403 while the settings cannot run, judged before the 503); green as predicted,
  `TestEveryFullTokenReachesWhatItReachedBefore`, `TestEveryCopyRouteIs404WhileTheCopyIsOff` and
  `TestAFullCopyFitsTheWriteBucket`.
- 1b, a sync bearer looked up as a full token in `authed` and let through on a full token's
  route: red as predicted, `TestASyncTokenReachesTheCopysRoutesAlone`,
  `TestEveryRouteTakesItsScopes` and `TestServeRedeemsTheSyncCodeTheCLIIssued`.
- 2a, a commit published on `verifying`: red as predicted,
  `TestAVerifyingCommitPublishesNothingAndTheEarlierCopyIsServed` alone.
- 2b, the digest's equality skipped: red as predicted,
  `TestAVerifiedAnswerOfOtherBytesIsAMismatch` alone.
- 3, usage summed over the files joined to their objects: red as predicted,
  `TestUsageCountsEachObjectOnce`, `TestAPublicationTakesAReferenceAndAReplayChangesNoCount`,
  `TestTheStatusShowsASyncTokenItsOwnBridge` and `TestTheMirrorVerbsDropListAndAcknowledge`.
- 4, a capability's host left unchecked: red as predicted,
  `TestAMirrorOnlyTenantHoldsTheSignersAnswersToItsHosts`.
- 5, the body bound back at 4 KiB: red as predicted, `TestABodyAtEveryMembersBoundFitsItsRoute`;
  `TestACopyRouteTakesABodyUpToItsBound` green as predicted, since it holds the route's reader to
  the constant, not to its value.

The runner's first pass of 2a and 2b selected no test (`-run ^(Test)$`) and said ok; both ran
again over every test of the package (`-run ^(.*)$`), with the results above.

### Checks

On go1.27.3 (`GOTOOLCHAIN=go1.27.3` for every make target), in two build-slot sessions:

- `make fmt` rewrote nothing; `make vet`, and `make vet` for linux/386, linux/arm, windows/amd64 and
  darwin/arm64, ok; `make docs-check` and `make check-build-tags` ok; `make build-all` ok (33 s).
- `make test TEST_PKGS='-count=1 ./...'` at `35033eb1`: 94 packages ok, and `cmd/bridge` failed four
  tests (`TestAMigrationWhoseRecordCannotBeWrittenDoesNotRun`,
  `TestALateFirstStartOfTheInstalledVersionCompletesItsInstall`,
  `TestATargetWhoseSettingsAreFixedConfirmsAnInterruptedRollback` and
  `TestALaterCommandOfTheVersionRolledBackRefusesToMigrateOnceThePreviousVersionBoots`): their
  helper `latestSchemaPresent` names the table of the ladder's last step, still v62's, so a store a
  version behind, at v63, held it. `7bbf01df` names v64's `mirror_files`, as the helper's doc asks of
  a new migration, and `scanner.md`'s migration bullet now says so; the four then passed alone.
  The whole suite again at `7bbf01df`: 95 packages ok (cmd/bridge 2,071.2 s of its 45 minutes, manifest 1,654.0 s, admin 1,446.6 s, backup 669.6 s).
- The brief's race run, `go test -tags ts_omit_webclient,ts_omit_debugeventbus -race -count=1
  ./internal/auth/... ./internal/api/... ./internal/manifest/... ./internal/directmedia/...
  ./cmd/bridge/...` (`TMPDIR` and `GOTMPDIR` under `.tmp`), at `7bbf01df`: ok (auth 11.7 s, api
  161.1 s, manifest 1,594.4 s, directmedia 4.0 s, cmd/bridge 1,987.7 s).
- The touched tests at `-race -count=50`, a lane a package, from `35033eb1` (the cmd/bridge lane's
  tests call nothing `7bbf01df` changed): ok (auth 114 s, api 633 s, manifest 866 s, mirror 1,289 s,
  config 5 s, cmd/bridge 964 s).
- `PROTOCOL.md`'s SHA-256: `4ebe80dc00ac3a6d8a51aa493080f7c1f852020a30da08053035674b279817bf`
  (362,497 bytes).

### Follow-ups

- Whichever of this PR and B1004 PR 3b merges second folds `errorCodes` and
  `markedForErrorCodes` into the other's: the merge redeclares them in `internal/api`.
- The signer's side implements the mirror requests this PR proposes, and the fixture both sides
  share gains their cases.
- The app's companion PR copies `PROTOCOL.md` and decodes `mirror_answers.json`.

### Afterwards: the gaps found at `ffacd24e`, and three contracts

A reading of the branch at `ffacd24e` found gaps. Each was shown by a case red at that commit,
predicted before it ran, or refuted with lines; each fix has a negative control on its commit.
v63 and v64 are unreleased, so both changed in place. Commits `b85deab3`, `cb391a0c`,
`35d9803e`, `f7c1e089`, `f732172e`, `eefa6f3f`, `b3188f17` and `216d8483`, and this entry's.

#### Fixed, each red at `ffacd24e` first (lines at `ffacd24e`)

- A redemption spent its code while the library was held (`internal/api/mirror.go:315` took it
  with no look at the hold): `TestARedemptionWhileTheLibraryIsHeldSpendsNoCode`, 200 where 403.
  The hold first (`Service.HoldRefusal`).
- A write was fenced at whatever epoch the hold held when it published
  (`internal/mirror/service.go:66`), so a hold placed and released while a commit was verified
  let it through: `TestACommitAdmittedBeforeAHoldIsRefusedAfterIt`, 200 where 503. The fence
  asks the epoch its request was admitted at.
- A late commit of an object already published moved its file back
  (`internal/manifest/mirror.go:144-145`, `:174`): `TestADelayedCommitOfAnEarlierObjectMovesNoFileBack`,
  200 where 409. A replay changes no row and holds only while the file is at that version of
  that digest.
- A verified object whose publication a fence refused was left at the signer, neither published
  nor listed (`service.go:175-194`): `TestAVerifiedObjectAHoldRefusesIsPublishedByARetry`, 410
  where 200, and `TestAVerifiedObjectADeletingHoldRefusesIsPendingDeletion`, nothing listed. The
  publication is recorded first and settled (below).
- A demo bridge served the copy route (`cmd/bridge/serve_mirror.go:39`):
  `TestADemoBridgeServesNoCopyRoute`.
- An upload host that could not run made a hosted policy unvouched
  (`internal/config/directmedia.go:254`), and a value only the file wrote was taken (`env.go`'s
  `applyEnvOverridesAs`): `TestAnUploadHostThatCannotRunLeavesTheHostedHalfCurrent` and
  `TestAnUploadHostTheFileAloneWritesIsNone`. The mirror's check alone judges it; the
  environment alone sets it; both doctors name the mirror's own leaves.
- A capability's expiry was judged at the time the request went out (`signer.go:231`, `:394`):
  `TestACapabilityThatExpiresWhileTheSignerAnswersIsRefused`, 200 where 503.
- The sync token store could grow past what its reader takes (`synctokens.go:436` against
  `:252`): `TestASyncStoreNeverGrowsPastItsReadersBound`. Its first form passed at the base: the
  seed left room for the mint's record. It was reshaped to cross the bound whatever the room
  (`cb391a0c`), and red then; the store is written compact and refuses a write past the bound,
  and a mint drops the tokens left unredeemed past the code's ten minutes.
- Issuers in processes of their own left more than 32 live codes (`synccode.go:127-133`
  counted before it wrote): `TestIssuersOfTheirOwnNeverHoldMoreThanTheCapBetweenThem`, 47 codes
  from 31 and 16 issuers released together. An issue writes, then counts, and removes its own
  past the cap.
- A string member was decoded with replacements (`shape.go:163`), so two names could be one:
  `TestAStringDecodingWouldReplaceIsRefused`.
- A sync token met 401 on a full token's route while the copy was off (`internal/api/api.go:134`,
  `scopes.go:76`): `TestASyncTokenOfACopyTurnedOffIsRefusedOnEveryOtherRoute`.
- A token minted and not redeemed authenticated (`synctokens.go:172-188`):
  `TestAnUnredeemedSyncTokenAuthenticatesNothing`.
- A code's file was read by a plain open, which waits on a named pipe (`synccode.go:158`):
  `TestANamedPipeAtACodesNameIsNoCodeAndHoldsNothingUp`.
- A store another schema or a damage wrote kept the tokens read before, and a rewrite within its
  timestamp's granularity was not read again (`synctokens.go:213-216`):
  `TestASyncStoreThatDoesNotReadValidatesNothing` and
  `TestASyncStoreRewrittenWithinItsTimestampIsReadAgain`.
- A drop's folder written with its slash dropped nothing (`manifest/mirror.go:338`):
  `TestADropOfAFolderWrittenWithItsSlashDropsWhatIsBelowIt`.
- An empty file was refused (`shape.go:209`, `:240`; `signer.go:327`, `:382`):
  `TestAnEmptyFileIsAFileToCopy`.
- A file below 5 MiB could not be uploaded, and a fresh reservation the bridge refused stayed
  open (`signer.go:220`): `TestAnUploadOfASmallFileTakesAPartOfItsOwnSize` and
  `TestAnAdmissionTheChecksRefuseReleasesItsReservation`.
- Smaller: an object's figures could go below 0 (`TestAnObjectsFiguresHoldTheirSigns`, now
  `CHECK` in v63); a full token listed twice, a live entry before an expired one, was not held
  (`auth.go:721-728`, `TestTheFullStoreHoldsATokenListedTwiceWhileAnEntryIsLive`); the
  `object_committed` message told a commit it could not replay; `PROTOCOL.md` gave the status no
  errors and the routes' common refusals nowhere.

#### Refuted, with lines

- Reads of the copy's tables meeting `SQLITE_BUSY` on a pool connection without the busy wait:
  every connection opens with `busy_timeout(5000)` and WAL from the DSN
  (`internal/manifest/store.go:387`), which modernc applies to each connection (`driver.go:297`,
  `conn.go:168`, `sqlite.go:474`), and in WAL a reader runs beside a `BEGIN IMMEDIATE` writer.
- A request to `//v1/mirror/status` or `/x/../v1/mirror/status` missing the error header: Go's
  server answers an uncleaned path with a 307 to the cleaned one before any handler
  (`net/http/server.go:2761-2768`); a path or a method no route serves is the router's plain 404
  or 405 (`:2776-2780`), as on every `/v1` path, which `PROTOCOL.md` now says.
- `latestSchemaPresent` not updated in `cmd/bridge`: it is
  (`cmd/bridge/serve_refused_install_r4_test.go:42-54`, `7bbf01df`).
- An upload host variable that does not parse falling back unseen:
  `internal/config/directmedia.go:118` records it and `directmedia_test.go:152` pins it; the two
  cases above stand beside it.
- Backup carrying the sync token store: its list is explicit (`internal/backup/backup.go:348-359`)
  and holds neither the store nor a code.
- A code file that cannot be read answering 500, not 410: the login ticket's rule, which a sync
  code follows (`auth-tls.md`'s ticket bullet: such a file is a 500 and stays unspent).

#### Three contracts

- **The status during a hold.** It stays 404 `mirror_not_supported` while the copy is off, the
  hosted routes a client's release path there; with the copy on it is exempt from the hold's
  refusal alone. It reads the hold once its other reads are done, carries `libraryHold.epoch`
  (`null` while unknown) and answers `unknown` for a hold past its file's `validUntil`; a client
  clears a hold it recorded only on an `active` status of the same account.
  `TestTheStatusReadsTheHoldOnceItsUsageCallIsDone` holds the signer's usage call across a hold
  placed (held at epoch 2, no figures) and across one placed and released (active at epoch 5),
  on a tenant with a hosted library whose marker reads `local`, the policy never opened.
- **One live object a digest a bridge**, through v63's partial unique index, and an
  acknowledgement names an object's id: `TestAnOldAcknowledgementNeverRemovesTheLiveObjectOfItsDigest`
  (a file dropped, the same bytes uploaded again, the old acknowledgement delivered twice) and
  `TestTwoFirstCommitsOfOneDigestKeepOneObject` (two object ids, two paths, both commits in
  flight: the second published is pending deletion from its own transaction, and once the store
  is opened again both paths read the first, usage counts it once and the deletions list the
  other's id).
- **An unlink at the tenant.** A redemption gives the bridge's next writer generation, kept past
  a revocation; every copy request carries its token's id and generation and is judged at
  admission, inside the fence and once the signer has answered an upload or a read: 410
  `copy_unlinked`. A read capability handed out is not revoked and serves until its own
  `expiresAt`, 630 s at most. `TestAnUnredeemedCodeLeavesAKeptCopyLinked`,
  `TestAMintPausedAcrossAnUnlinkAndARelinkIsRefused`,
  `TestACommitPausedAcrossAnUnlinkAndARelinkIsRefused` and
  `TestAnUploadPausedAcrossAnUnlinkIsRefusedAndReleased`.

A reply lost after the signer verified is settled: the commit records its publication
(`mirror_publications`, on a connection at `synchronous = FULL`) before it asks the signer, and
where the reservation is gone it asks the signer's record of the object
(`POST /v1/mirror/outcome`); serve settles what a stop left recorded before it listens.
`TestARestartSettlesThePublicationsTheSignerKept` reopens the store over a recorded
publication: published; kept while held and published once released; listed for deletion under
a deleting hold, an unlink, a link made again, or a newer placement of the file.
`TestServeSettlesAPublicationARestartLeftRecorded` does it through a real serve.

#### The budget

At most 450 production lines more. By `git diff --numstat ffacd24e` over production Go (no
`_test.go`, docs or testdata): 657 lines added and 252 removed, 405 net, ten of the added the
generated ladder schema. The net growth is within the 450; the lines added are not, most of
them lines rewritten (the sync token store's writer took the whole file to carry the
generations). Nothing required was cut.

#### Negative controls, predicted and actual

Each on its commit, an exact-once mutation in the working tree, the named tests run with
`-race`, the file put back with `git restore`, the tracked tree clean after each.

- The unredeemed token validating; a damaged store keeping its tokens; the racy stamp trusted;
  the cap counted before the write; a code opened plainly; a full token's later expired entry
  overwriting an earlier live one: red as predicted, each its own case.
- The store's write bound removed: green at `b85deab3`, against the prediction (the case's seed
  left the mint room); after `cb391a0c`, red as predicted (4,194,338 bytes).
- The upload host judged by the hosted check; the file's upload host kept; the doctor leaving
  the mirror's leaves out: red as predicted.
- At `eefa6f3f`, 23 controls, each red as predicted: the code spent before the hold; the fence
  at whatever epoch (`cmp.Or` turned); a late commit taken as a replay; no outcome asked where
  the reservation is gone (the retry, and two cases of the restart's); a deleting hold leaving
  the object unlisted; a later placement fencing nothing (the restart's newer placement);
  the copy route on a demo bridge; the clock read before the signer's answer; a string decoded
  with replacements; a folder's slash kept; an empty file refused; a small file's part size
  refused; a refused fresh reservation kept; a negative count taken; a link judged by its bridge
  alone (the paused mint and commit, and the restart's link made again); the mint and the upload
  not judged again once the signer answers; the hold read before the usage call; no epoch on the
  wire; the copy's routes gated while it is off; the sync store unwired while it is off; nothing
  settled as serve starts; an abort of an object listed for deletion.

The record's `synchronous = FULL` has no control: only a power cut tells it from `NORMAL`.

#### Checks

On go1.27.3, in two build-slot sessions:

- At `18fb203d`: the pinned gofmt and `make fmt` rewrote nothing; `make vet`, and for
  linux/386, linux/arm, windows/amd64 and darwin/arm64, ok; `make docs-check` and
  `make check-build-tags` ok; `make build-all` ok (33 s). `make test TEST_PKGS='-count=1 ./...'`
  (race-enabled, 2,213 s): every package ok but `cmd/bridge`, which failed one test,
  `TestNoDocblockNamesAnotherDeclaration`: a helper the mirror rig gained sat between its
  neighbour's doc comment and its function, which `b3188f17` moved.
- The changed tests at `-race -count=50`, a lane a package: auth 123 s, config 5 s, manifest
  1,498 s, mirror 1,228 s, api 1,415 s, ok; cmd/bridge's lane was stopped unfinished by the
  session's own time limit, and ran in the second session.
- At `216d8483`: `make test` over `cmd/bridge`, `internal/api` and `internal/mirror`, ok
  (1,975.2 s, 178.7 s, 27.0 s); cmd/bridge's changed tests at `-race -count=50`, ok (855.5 s).
- `PROTOCOL.md`'s SHA-256: `2eb83669568bbc065de5003fa45b3e410cec61a5bf2929f6bd64ef59a1b92c94`
  (366,428 bytes), for the app's copy; `mirror_answers.json` gains the media URL's
  `copy_unlinked` and a status of an unknown hold (`216d8483`).

#### What the signer's side owes, outside this repository

An answer to `POST /v1/mirror/outcome` (bridge and object id) for an object whose reservation
ended, `verified` with its size and digest while it keeps the object, `verifying`, `mismatch`,
or 404 `object_not_found`, for as long as the object exists; a deletion of an object id it holds
no object of taken as done; and, if a reservation should be bound to a link's generation, its
own refusal of another generation's commit, since the tenant sends no generation. Objects
committed after a restore's snapshot are the signer's ledger to find, which the tenant cannot.

#### Left for one follow-up

- The usage query's `(?1 = '' OR bridge_id = ?1)` scans every bridge's rows for a sync token:
  bounded by a tenant's few bridges; split statements when a tenant holds many.
- A large `bridge mirror drop` beside serve's commits rests on SQLite's 5 s busy wait: drop in
  batches, or through serve.
- `bridge mirror usage --bridge <id>` for a bridge with nothing copied prints no line: say so.
- A resume of another bridge's reservation is untested: the fixture both sides share holds it.
- A token minted where its code's issue then fails is pruned by the next mint once past the
  code's ten minutes, and authenticates nothing meanwhile: no more is needed.
