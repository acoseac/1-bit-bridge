## 2026-11-30 — B1: the tenant bridge's copy route, its two tables and the sync scope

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
- **The CLI.** `bridge mirror drop | pending-deletions | deleted | usage` and `bridge token
  revoke-scope sync --bridge <id>`, each with `--json`, each asking `refuseDataDirAway` first.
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
