## 2026-12-04 — B1004 PR 3h: the library hold over a hosted tenant's library on disk, and the export a lapse alone admits

Branch `feat/b1004-pr3h-hosted-hold`, from main `6ab07003`; its brief was drafted at `176996f6`, and
every premise it rests on held again at `6ab07003`. Everything is off by default: with
`directMedia.hostedTenant` off, every byte route answers as at the base, byte for byte (3b's two
goldens and its switch-off pins, untouched and green). The rules are `.claude/rules/direct-media.md`'s,
with a clause each in `wire.md`, `admin-console.md` and `output.md` and a line in `dlna-upnp.md`;
`PROTOCOL.md` gains the hosted case in three cells of its error table and in the `/v1/read` and
`/v1/download` prose; the plan (`ops/plan-b1004-direct-media-bridge.md`) gains §7.7, the standing
condition below.

### The premise, checked at 6ab07003

- `internal/directmedia/classify.go`: `Classify` `:108`, a routed track first `:110`, the mount
  `:119`, and the library hold asked of the eligible class alone, last `:159-161`.
- `internal/directmedia/guard.go`: `Admit` `:89` builds its `State` from the snapshot, the library
  root and the clock alone `:94`, and returns an unheld writer for every class but the eligible one
  `:105`; `bodyHold.admits` asks `Facts.HoldAdmits` on the Reader's clock `:149`; the renewer takes
  the next poll's channel before it reads the snapshot `:161`; the cut `:173`.
- `internal/directmedia/hold.go`: `readHold` `:113`, the snapshot stored `:120`; `judgeHold`'s take
  and keep `:147-198`, a kept snapshot (`left_deleting` `:188`, `version_regressed` `:194`) keeping
  its `CheckedAt`, so its confirmation ages, and a same-epoch file taken later confirming afresh.
- `cmd/bridge/serve_direct_media.go:55`: no reader and no guard while direct media and the mirror
  are off; the guard made under `:84` alone.
- `cmd/bridge/dlna_wiring.go:104`, `startDLNAIfEnabled`, decided by `dlna.ShouldEnableDLNA` `:116`
  and the posture alone; `cmd/bridge/output_loopback.go:67-70`, `ensureStarted`, which serve's boot
  calls and the MPD gate's `OnActive` calls again later (`cmd/bridge/main.go:5097`).
- `internal/api/files.go`: `/v1/read` and `/v1/download` into `serveFile` `:236`, `:242`, `:265`;
  the routing block asks for no variant `:282`, its proxy `:297`; `serveVariant` `:421`.
- `internal/admin/player_audio.go`: `servePlayerBytes(…, download)` `:306`; the rendition id checked
  first `:317`, by `variantIDPermitted`, keyed on a guard's presence
  (`internal/admin/player_direct_media.go:22`); the routing block asks for no variant `:330`;
  `serveRoutedAudio` `:338`, `:530`, admitted with `Request{Routed: true}` `:541`, as the API's
  relay is (`internal/api/upnp_proxy.go:111`).
- The library hold's refusal says "none of its music delivered directly"
  (`internal/api/direct_media.go:106`, `internal/admin/player_direct_media.go:97`).
- The metrics document's bytes by class, `internal/directmedia/metrics.go:362-363`.

### What was built

- **The switch**, `directMedia.hostedTenant` (`BRIDGE_DIRECT_MEDIA_HOSTED_TENANT`), off by default
  and set by the tenant deployment alone: a value that does not parse sets it on, and the shape check
  under it alone asks for `stateDir` (`DirectMediaCannotRun`). Serve's reader starts under it.
- **The classifier's step** (`hostedHold`): under the switch every request but a routed track's is
  judged by the library hold first, before the mount, the marker, the policy and the cutoff.
  Deleting, or held for any reasons but exactly `lapsed`, refuses 403 `library_held`, as a lapse
  alone does to playback; an export under a lapse alone, or under an active hold, is admitted on the
  hold trail's run while confirmed (`Hold.ExportAdmitsAt`), playback under an active hold at its
  epoch; anything else, an export where no run stands included, is 503 `policy_unavailable`. What it
  admits is `local_variant` for a rendition, `not_migrated` with direct media off, and otherwise
  classed by 3b's steps, carrying its epoch or its run (`Decision.Epoch`, `Decision.Since`).
- **The trail** (`Snapshot.HoldTrail{Seq, Since}`, under the Reader's lock): `Seq` rises at every
  poll; a poll whose hold admits no export sets `Since` to 0; a kept snapshot leaves it; a file taken
  begins a run (`Since = Seq`) where none stands, where its epoch is more than one above the trail's
  last taken epoch, a field of its own (a placement and a release no poll saw), or where the previous
  snapshot's confirmation had expired before it (past `ConfirmBound` or its file's `validUntil`).
- **The export rule**: an export body is written only while the snapshot's hold is active or
  lapsed alone and confirmed, on the run it was admitted on, read through `Facts.Snapshot()` at the
  guard's clock; a playback body keeps `Facts.HoldAdmits` at its epoch on the Reader's clock.
- **The guard's two keys**: `GuardConfig.Hosted` and `GuardConfig.HoldOnly`, whose zero values are
  direct media's guard as 3b built it; `Guard.DirectMedia()` (false for none and for a hold-only
  guard) and `Guard.Hosted()`. The early return asks whether the body is held (`Epoch` or `Since`),
  never its class; the cut's line and the deadline refusal's name the class admitted.
- **The intent is the route's**: `/v1/read` passes false and `/v1/download` true into `serveFile`,
  which hands it to `serveVariant`; the console passes its `download`. A routed path carries none:
  neither serves a rendition (`internal/api/files.go:287`, `internal/admin/player_audio.go:330` at
  the head), and both admit with `Request{Routed: true}`, which the classifier answers
  `non_r2_source` before the library hold.
- **The class** `lapsed_export`, with its key in the metrics document's bytes.
- **Serve**: with direct media off, the switch makes a hold-only guard (a poll signal of its own, no
  counters, no learned facts, no metrics socket); the DLNA listener is refused under the switch with
  its reason, said once at Warn; the loopback track route never starts under it, a later activation
  through the MPD gate included.
- **The refusal's words** under the switch drop "delivered directly": "this library is held: the
  bridge serves none of its music" (the console: "plays"); without it they are as before.
- **The doctors** name the switch among what is on, and say of a hosted lapse whether its hold is
  confirmed (a warn) or not, and why (a fail).

### Readings taken where the brief reads two ways

- **Step 8 for an export under a lapse alone.** The cutoff-time decision stays (no cutoff, or one not
  in force yet, is `pre_cutoff`); once it is in force neither the floor's parse nor the client's
  version is asked, and the currency check of step 9 then classes it: `eligible` while the policy is
  current, `lapsed_export` otherwise, an unparseable floor included. The other reading, every export
  past an in-force cutoff `lapsed_export` whatever the policy, would take the eligible exports'
  bytes off the ceilings, the signal the decided default for the class keeps.
- **The new guard field** is `HoldOnly`, not a `DirectMedia` field, so that a zero `GuardConfig` is
  direct media's guard and every existing fixture's literal keeps 3b's answer.
- **An export where no run stands** is refused 503, never admitted unheld; the reader publishes no
  confirmed hold on a broken run, and the classifier's table pins the refusal (`b1aed27d`).
- **The loopback route's later activation** is shown by calling the route's `ensureStarted` again,
  the function the MPD gate's `OnActive` is, beside a real boot of serve with the switch on.

### Rejected alternatives

- **A ring of the polls' holds** in place of the watermark: at a poll every two seconds it holds
  1,800 entries an hour of an export and has something to overflow. The watermark is O(1), updated
  inside `Poll`, so a renewer that ran late misses nothing.
- **A trail of the reasons alone** (the strongest reason seen): a placement and a release between two
  polls leave no state to see, since `judgeHold` takes the forward jump; the epoch gap is what
  catches them (`TestAStrongerHoldPlacedAndClearedBetweenTwoPollsCutsAnExport`, red with the gap
  rule taken out).
- **A hold that depends on the mount**: a file in a second root, or every file where `libraryRoot`
  is empty, would be held or not by a setting; the step comes before the mount
  (`TestAHostedTenantsSecondRootIsHeldWhetherTheLibraryRootIsSetOrEmpty`, red with the mount asked
  first).
- **Refusing an export the classifier cannot class** (no policy taken, or one not current): a
  migrated library whose policy went stale could not be exported, the opposite of what a lapse alone
  is for. Such an export is `lapsed_export`, counted apart and never toward the ceilings.
- **Requiring public mode for the switch** (in `DirectMediaCannotRun`): that couples the switch to
  the posture, and a tenant in the loopback posture would answer 503 everywhere. Nothing enforces
  public mode for a hosted tenant, so the DLNA listener and the loopback route are refused under the
  switch whatever the posture.
- **Reading the hold file's history to explain an epoch gap**: there is none to read. The gap cuts an
  export in flight, failing closed, and the client resumes with a `Range`.

### Measurements

- Production: +363 −142 across 19 non-test Go files (183 code lines, 171 comment lines and 9 blank
  lines added), within the brief's 520-line budget; the tests +1,912 −56 across 17 files at
  `b1aed27d`.
- The rules files after this PR: `direct-media.md` 53,748 bytes, `wire.md` 67,265,
  `admin-console.md` 97,839 (after its own room commit, `322058e2`), `dlna-upnp.md` 92,406,
  `output.md` 97,852.

### Red first, the stand-in and the negative controls

**The reds** (`c771e5f4`): each new case run at the base, through a copy of the base with a
names-only stand-in (the leaf, `Request.Export`, `State.Hosted` and `DirectMedia`, `Decision.Since`,
`Snapshot.HoldTrail`, the guard's keys, the class and the loopback route's field, each read by
nothing), overlaid with `go test -overlay`. Red by their assertions: 14 of `internal/directmedia`'s
15, 3 of `internal/config`'s 4, 4 of `internal/api`'s 5, 4 of `internal/admin`'s 5 and 10 of
`cmd/bridge`'s 11. Green there by design: a routed track never held, a relayed upstream error losing
the bridge's two headers (both surfaces), the home bridge never held by the hosted rules, and the
leaf settable from its variable, which the stand-in itself supplies. `cmd/bridge`'s rendition
alphabet case was red at the base only through its rig's check that serve started a reader under
the switch, which the base never does. Two cases grew after the fix: the console's lapse case asks a
`Range` of each route (`98fec20f`), and the classifier's table gained an export where no run stands
(`b1aed27d`).

**The negative controls**, each a mutation of the head's production files through `go test
-overlay`, nothing tracked edited, its anchor asserted to match exactly once, run against the sets
of new and 3b tests of each package it reaches; every prediction was written to a file before the
first run.

| # | Mutation | Predicted red | Observed |
|---|---|---|---|
| N0 | none | none | none |
| N1 | the export rule replaced by the writer's rule at the hold's epoch | the seven export cases; the rendition-cut, fresh-lapse and per-class export cases (api); the rendition-cut and fresh-lapse cases (admin); the hosted start (cmd/bridge) | as predicted |
| N2 | the trail's epoch-gap rule dropped | the stronger hold placed and cleared; the trail | as predicted |
| N3 | an unknown poll not counted as a break | the trail alone: the unknown-poll export case stays green, the expiry rule breaking its run at the next take | as predicted |
| N3b | N3 and N12 together | the trail; the unknown-poll and lapsed-confirmation export cases | missed the lapsed-confirmation case, then as predicted (below) |
| N4 | the hosted step after 3b's steps | the precedence table, the export classes, the second root; the fresh-lapse, per-class export and unconfirmed cases (api); the fresh-lapse and unconfirmed cases (admin) | as predicted |
| N5 | the intent read from the `Range` header | the fresh-lapse case (api, admin); the hosted start (cmd/bridge) | as predicted |
| N6 | the mount asked before the hosted step | the second root; the precedence table | as predicted |
| N7 | the guard's early return kept for every class but the eligible one | the seven export cases; the rendition-cut case (api, admin) | as predicted |
| N8 | the cut's class written as `eligible` | the fair-use cut's line | as predicted |
| N9 | the switch read as on whenever the mirror is | the home bridge; 3b's mirror-only start | as predicted |
| N10 | the console's alphabet keyed on a guard's presence | the alphabet case (admin, cmd/bridge) | as predicted |
| N11 | the renewer reading the snapshot before it takes the next poll's channel | the two exports renewing apart, a renewer parked between the two | as predicted |
| N12 | the trail's expiry rule dropped | the trail; the lapsed-confirmation export case | missed the lapsed-confirmation case, then as predicted (below) |
| N13 | the DLNA listener's refusal dropped | the DLNA case | as predicted |
| N14 | the loopback route's refusal dropped | the loopback case | as predicted |
| N15 | serve handing the loopback route no switch | the loopback case | as predicted |
| N16 | the doctors' unconfirmed hosted lapse said as confirmed | the direct-media line's table | as predicted |
| N17 | the shape check blind to the switch alone | the fail-closed, never-saved and shape-check cases | as predicted |
| N18 | an export admitted where no run stands | the precedence table | as predicted |

**The miss.** Under N12 and N3b, `TestAnExportWhoseConfirmationLapsedIsCutAndAFreshOneServed`
stayed green: its paused writer resumed past the write deadline its last confirmation had set, and
the fake transport ended that write whenever it came before the renewer's step for the fresh poll,
so the case passed with no expiry rule. The trail case alone pinned the rule. The case now runs on a
transport that enforces no deadline (`369f60dc`), so only the export rule can cut its next piece; run
again over the packages that read it, N12 and N3b turned it red, N1 and N7 gave their predicted reds
again, and N0 left every case green. In production both end such a write, the
transport's deadline only where the renewer has not yet renewed it, the export rule whatever the
order.

**The masking N3 shows**: an unknown poll that does not break the run is still caught at the next
file taken, since the unknown snapshot was never confirmed and the expiry rule begins a new run;
the trail case's step that reads the unknown poll's own trail is what pins the break itself.

### The runs

On go1.27.3 (`GOTOOLCHAIN=go1.27.3`) at `1e1a63ee`, each session through the shared build lock,
`TMPDIR` the worktree's `.tmp` and `GOTMPDIR` unset:

- `make fmt vet test build-all` (`P=8`, `TEST_PKGS='-count=1 ./...'`): exit 0 in 2,173 s; `make fmt`
  changed no file; 94 packages ok and none failed, `cmd/bridge` 2,087 s, `internal/manifest`
  1,656 s and `internal/admin` 1,509 s of their 45 minutes; the six release builds made.
- `go test -race -count=1 -tags ts_omit_webclient,ts_omit_debugeventbus -timeout 45m` over
  `internal/directmedia/...`, `internal/config/...`, `internal/api/...`, `internal/admin/...`,
  `internal/dlna/...` and `cmd/bridge/...`: every package ok, `cmd/bridge` 1,984 s and
  `internal/admin` 1,413 s.
- Each new test, and each test that gained rows, alone at `go test -race -count=50 -run '^Name$'` in
  its package: 38 of them (13 in `internal/directmedia`, 4 in `internal/config`, 5 each in
  `internal/api` and `internal/admin`, 11 in `cmd/bridge`), every one ok; the longest,
  `TestBothDoctorsCarryTheDirectMediaLine`, 156 s for its 50.
- `GOOS=windows go vet ./...` and `GOOS=darwin go vet ./...` clean; `make check-build-tags` OK;
  `make docs-check` ok.
- Before them, `cmd/bridge`'s four source guards (`TestNoDocblockNamesAnotherDeclaration`,
  `TestEveryCitedTestNameExists`, `TestNoBlankKeepers`, `TestEveryBackgroundGoroutineDrainsOnCleanup`)
  and `internal/api`'s protocol guards (`TestEverySentErrorCodeIsInTheProtocolTable`,
  `TestEveryProtocolErrorRowIsSent`, `TestEveryDocumentedEndpointIsRouted`,
  `TestEveryRoutedEndpointIsDocumented`) passed over the records.

### Not in this PR, recorded

- **The control plane's guard**, which holds until PR 3h runs on the tenant fleet with the switch on
  and a fresh, trusted hold file: no hosted library is activated, and capacity is granted only to a
  tenant positively identified as copy-only; no `lapsed` hold is placed on a hosted library, queued
  and retried commands included; `direct_enabled` is written for the operator's allowlisted tenant
  alone; and a deploy check fails on a hosted tenant's switch before PR 3h, on a `lapsed` hosted hold
  file, or on a hosted library activated.
- **The refund drill through PR 3h and the app's gate**, which gates hosted activation: a large start
  revoked at once; Play from a cold app with no remembered 403 must not start through
  `/v1/download`, pre-cache, the lookahead and the overnight sync kept off it; an explicit export of
  a migrated original works with both mints closed; and fair use added mid-export cuts it.
- **The app's half**: its gate, its Mirror-PR copy of `PROTOCOL.md`, and how it learns a hosted
  library's hold (the control plane's status). A served export says nothing of the hold; a response
  header saying it is the alternative recorded beside the app's gate.
- **Fair use's evaluation** of export volume.
- **No deletion at day 60 for a hosted library**; the operator monitors the hosted bytes retained.

### The standing condition of the handoff

After a hosted library's first activation, a rollback to a release before PR 3h, or a serve
without the switch, reopens playback from disk under a hold: with direct media and the mirror off,
serve makes no guard at all. So, with no control-plane code here: after activation, a rollout or
rollback that leaves any serving hosted instance without enforcement is refused. The refund drill,
from a cold app, stays the activation gate. The plan's §7.7 carries the same condition.

**2026-12-04.** A poll judged the last confirmation at its start alone, so one that started inside the
bound and read the hold file past it kept the run, and a paused export went on; `readHold` now reads
the Reader's clock again after the file, a run beginning where either reading fails it. Red at
`669ff743`: `TestAPollBeginsARunWhereTheLastConfirmationFailsBeforeOrAfterItReadsTheHold`'s forward
case, by its trail; its reversal is a pin. `TestAStartWithBothSwitchesOnHoldsARenditionAndServesAnExportUnderALapse`
pins serve's `Hosted:`; the B35 pointer has its three bold sentences again. Controls, each red as
written beforehand: the expiry at the start alone, the forward case; at the later reading alone, the
reversal; that reading before the file's, both on their version; `Hosted:` dropped, the new start alone.
At `5a6868a9`, go1.27.3, build lock: `make fmt vet test build-all` (2,163 s), the race run over both
trees (1,982 s), thirteen tests at `-race -count=50`, both GOOS vets, the tag and docs checks: all clean.
